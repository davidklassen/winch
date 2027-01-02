package cli

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/synctest"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module/modtest"
)

// Secrets in output: the filter does not run on winch's own words. A word
// of winch that equals a secret prints as it is.
func TestOwnWordsPassNoFilter(t *testing.T) {
	withSecret(t, "file", "steps:\n  - file: {path: /etc/motd, content: \"hello\\n\"}\n    when: !expr 'vars.pw != \"\"'\n")
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"h1": {modtest.New()}})
	want := `h1
  + file /etc/motd
      @@ -0,0 +1 @@
      +hello

1 host: 1 to change, 0 unchanged

h1: + file /etc/motd
h1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets in output: a value of the project shows by its label, so a
// value that is written in plain shows as it is, even when a secret has
// the same text.
func TestPlainValuePassesNoFilter(t *testing.T) {
	withSecret(t, "hunter2", "steps:\n  - cmd: {command: echo hunter2}\n    when: !expr 'vars.pw != \"\"'\n")
	h := modtest.New()
	h.Commands["echo hunter2"] = modtest.Result{Code: 1, Output: "boom\n"}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"h1": {h}})
	wantOut := `h1
  ! cmd echo hunter2
      runs every time

1 host: 0 to change, 1 unchanged

h1: login test passed

1 host: 0 changed, 0 unchanged, 1 failed
`
	wantErr := "h1: cmd echo hunter2: exit status 1: boom\nh1: failed, no changes\n"
	if code != exitFailed || stdout != wantOut || stderr != wantErr {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// secretSteps are steps that use the secret vars.pw in every place that
// a step prints.
var secretSteps = []string{
	`file: {path: /etc/app.env, content: !tpl "USER=app\nKEY={{ vars.pw }}\n", mode: "0600"}`,
	`file: {path: !tpl "/etc/{{ vars.pw }}.conf", content: "a\n", owner: !expr vars.pw, group: !tpl "g{{ vars.pw }}"}`,
	`file: {path: !tpl "/etc/missing-{{ vars.pw }}", mode: "0600"}`,
	`file: {path: /etc/motd, content: "hello\n", validate: !tpl "check {{ vars.pw }}"}`,
	`file: {path: !tpl "/etc/old-{{ vars.pw }}", absent: true}`,
	`cmd: {command: !tpl "deploy {{ vars.pw }}"}`,
	`cmd: {command: !tpl "init {{ vars.pw }}\nsecond line", creates: !tpl "/var/lib/{{ vars.pw }}", user: !expr vars.pw, dir: !tpl "/srv/{{ vars.pw }}", timeout: 5s}`,
	`cmd: {command: reload, unless: !tpl "test {{ vars.pw }}", dir: !tpl "/srv/{{ vars.pw }}"}`,
	"cmd: {command: \"true\"}\n  name: !tpl \"use {{ vars.pw }}\"",
	`cmd: {command: !expr 'vars.pw + 1'}`,
	"cmd: {command: !tpl \"echo {{ item }}\"}\n  loop: !expr '[vars.pw, \"b\"]'",
	"recipe:\n    steps:\n      - cmd: {command: !tpl \"in {{ vars.pw }}\"}\n      - file: {path: !tpl \"/etc/in-{{ vars.pw }}\", mode: \"0600\"}\n  name: !tpl \"site {{ vars.pw }}\"",
	`cmd: {command: plain, timeout: !expr vars.pw}`,
	`file: {path: /etc/t, template: !tpl "{{ vars.pw }}.conf", mode: !expr vars.pw}`,
	`file: {path: /etc/s, source: !tpl "files/{{ vars.pw }}", owner: !expr '[vars.pw]'}`,
	`file: {path: !tpl "/etc/gone-{{ vars.pw }}", absent: !expr 'vars.pw != ""'}`,
	`cmd: {command: plain}`,
	"file: {path: /etc/app.env, content: !tpl \"USER=web\\nKEY={{ vars.pw }}\\n\"}\n  on_change: reload",
	"cmd: {command: !tpl \"deploy {{ vars.pw }}\", creates: !tpl \"/var/lib/{{ vars.pw }}\"}\n  on_change: restart",
	"recipe:\n    steps:\n      - file: {path: !tpl \"/etc/site-{{ vars.pw }}\", content: \"s\\n\"}\n        on_change: check\n" +
		"    handlers:\n      check:\n        - cmd: {command: !tpl \"test {{ vars.pw }}\"}\n  name: !tpl \"site {{ vars.pw }}\"",
}

// secretHandlers are handlers of the project that use the secret vars.pw.
const secretHandlers = `handlers:
  reload:
    - cmd: {command: !tpl "in {{ vars.pw }}"}
      name: !tpl "reload {{ vars.pw }}"
    - file: {path: /etc/reloaded, content: !expr vars.pw}
  restart:
    - cmd: {command: !tpl "init {{ vars.pw }}\nsecond line", unless: !tpl "test {{ vars.pw }}", user: !expr vars.pw}
`

// secretHost returns a host for the steps of secretSteps. rng chooses
// which files it has, and how its commands and its writes end. Some
// paths hold the secret, but no file content and no command output does.
func secretHost(rng *rand.Rand, pw string) memHost {
	h := modtest.New()
	for _, f := range [][2]string{
		{"/etc/app.env", "USER=root\nKEY=old\nMODE=fast\n"}, {"/etc/" + pw + ".conf", "b\n"}, {"/etc/missing-" + pw, "x\n"},
		{"/etc/motd", "bye\n"}, {"/etc/old-" + pw, "x\n"}, {"/etc/gone-" + pw, "x\n"},
		{"/var/lib/" + pw, ""}, {"/etc/in-" + pw, ""},
	} {
		if rng.IntN(4) > 0 {
			h.Put(f[0], f[1])
			h.Files[f[0]].Owner = "admin"
		}
	}
	results := []modtest.Result{
		{}, {}, {}, {Code: 1}, {Code: 3, Output: "boom\nmore\n", Stderr: "warn\ntwice\n"}, {Err: helper.ErrLimit}, {Err: helper.ErrNoUser},
		{Err: helper.ErrNoDir}, {Err: helper.ErrNotDir}, {Err: helper.ErrLink}, {Err: errors.New("the winch helper on the host exited unexpectedly. Run the command again.")},
	}
	for _, script := range []string{"check " + pw, "deploy " + pw, "init " + pw + "\nsecond line", "reload", "test " + pw,
		"true", "echo " + pw, "echo b", "in " + pw, "plain", "probe " + pw} {
		h.Commands[script] = results[rng.IntN(len(results))]
	}
	h.WriteErr = []error{nil, nil, nil, helper.ErrNoUser, helper.ErrNoGroup, errors.New("read-only file system")}[rng.IntN(6)]
	return memHost{Host: h}
}

// Secrets in output: two projects that differ only in the values of
// their secrets print the same bytes, in the plan, in apply, and in the
// errors of steps that fail. The hosts print no secret, so the filter
// has nothing to hide: a message that winch builds from the real value
// of a secret shows in the output and fails the test.
func TestOutputIsTheSameForEachSecretValue(t *testing.T) {
	// The wait for a health check that fails takes no real time.
	synctest.Test(t, outputIsTheSameForEachSecretValue)
}

func outputIsTheSameForEachSecretValue(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WINCH_AGE_KEY", "age.key")
	secrets := []string{canary, "another Value_92"}
	encrypted := []string{encrypt(t, id, secrets[0]), encrypt(t, id, secrets[1])}
	failed := 0  // the runs with a host that failed in apply
	handled := 0 // the runs with a handler in the plan, in a line of apply, or in an error
	checked := 0 // the runs with a health check in the plan, in a line of apply, or in an error
	for seed := range uint64(300) {
		var outputs []string
		var stages string
		for i, pw := range secrets {
			// The same choices for each secret.
			rng := rand.New(rand.NewPCG(seed, 0))
			var b strings.Builder
			for stage := range 1 + rng.IntN(2) {
				// One host at a time, so that apply prints its lines in
				// a fixed order.
				b.WriteString("  - parallelism: 1\n")
				if rng.IntN(2) == 0 {
					fmt.Fprintf(&b, "    name: s%d\n", stage)
				}
				b.WriteString("    steps:\n      - cmd: {command: \"true\", creates: /etc}\n        when: !expr 'vars.pw != \"\"'\n")
				for range rng.IntN(4) {
					step := secretSteps[rng.IntN(len(secretSteps))]
					b.WriteString("      - " + strings.ReplaceAll(step, "\n", "\n      ") + "\n")
				}
				if rng.IntN(2) == 0 {
					b.WriteString("    healthcheck: {command: !tpl \"probe {{ vars.pw }}\", timeout: 3s}\n")
				}
			}
			stages = b.String()
			inProject(t, map[string]string{"age.key": id.String() + "\n", "winch.yaml": "name: a\nhosts: {h1: , h2: , h3: }\n" +
				"recipients: [" + id.Recipient().String() + "]\nvars:\n  pw: " + encrypted[i] + "\n" + secretHandlers + "stages:\n" + stages})
			hosts := map[string]memHost{}
			for _, name := range []string{"h1", "h2", "h3"} {
				if h := secretHost(rng, pw); rng.IntN(30) > 0 {
					hosts[name] = h
				}
			}
			var all strings.Builder
			for _, cmd := range []string{"plan", "apply", "plan"} {
				code, stdout, stderr := memRun(t.Context(), t, cmd, options{yes: cmd == "apply"}, hosts)
				fmt.Fprintf(&all, "winch %s: exit %d\n%s\n%s\n", cmd, code, stdout, stderr)
			}
			if strings.Contains(all.String(), pw) {
				t.Fatalf("seed %d: the output shows the secret:\n%s\n%s", seed, stages, all.String())
			}
			outputs = append(outputs, all.String())
		}
		if strings.Contains(outputs[0], ": failed") {
			failed++
		}
		if strings.Contains(outputs[0], "handler ") {
			handled++
		}
		if strings.Contains(outputs[0], "health check") {
			checked++
		}
		if outputs[0] != outputs[1] {
			t.Fatalf("seed %d: the output depends on the value of the secret:\n%s\n%s\nwith the other value:\n%s", seed, stages, outputs[0], outputs[1])
		}
	}
	// The generator must keep making runs that reach apply and fail there.
	if failed < 60 {
		t.Errorf("a host failed in apply in %d runs of 300", failed)
	}
	if handled < 30 {
		t.Errorf("the output has a handler in %d runs of 300", handled)
	}
	if checked < 30 {
		t.Errorf("the output has a health check in %d runs of 300", checked)
	}
}
