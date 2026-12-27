package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/cmd"
	"github.com/davidklassen/winch/internal/module/file"
	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/plan"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/remote"
)

// planned returns the run of a host after the plan. Each step is a file
// step for a path, a cmd step that runs every time for "!", or an error
// for a text that starts with "error:".
func planned(t *testing.T, name string, steps ...string) *hostRun {
	t.Helper()
	r := &hostRun{host: &project.Host{Name: name}}
	recipes := []*plan.Recipe{{Name: "app"}}
	for _, s := range steps {
		var st module.Step
		var err error
		switch {
		case strings.HasPrefix(s, "error:"):
			r.errs = append(r.errs, errors.New(strings.TrimPrefix(s, "error:")))
			continue
		case s == "!":
			st, err = cmd.Module.NewStep(modtest.Fields(map[string]any{"command": "reload"}), false)
		default:
			st, err = file.Module.NewStep(modtest.Fields(map[string]any{"path": s, "content": "a\n"}), false)
		}
		if err != nil {
			t.Fatal(err)
		}
		// The title can hold text from the host, such as a fact.
		title := "file " + s + "\x1b[2J\u202e"
		if s == "!" {
			title = "cmd reload"
		}
		r.steps = append(r.steps, &plan.Step{Recipes: recipes, Title: title, Step: st})
	}
	h := modtest.New()
	h.Put("/etc/same", "a\n")
	// The owner of a file is text from the host.
	h.Put("/etc/owned", "a\n")
	h.Files["/etc/owned"].Owner = "app\x07\nx"
	r.plan = plan.Check(t.Context(), h, r.steps)
	return r
}

// Output: the plan prints one block per host, in host order. A host
// without a line has no block, and a host with an error has no block. The
// errors print after the blocks. A host counts once: as failed, else as
// to change, else as unchanged. A host whose only lines are runs every
// time is unchanged.
func TestPrintPlan(t *testing.T) {
	unreachable := &hostRun{host: &project.Host{Name: "db1"}}
	unreachable.fail(t.Context(), fmt.Errorf("%w: ssh: connect to host db1 port 22: Connection timed out", remote.ErrUnreachable))
	runs := []*hostRun{
		planned(t, "web1", "/etc/a", "/etc/same", "/etc/owned"),
		planned(t, "web2", "/etc/same"),
		planned(t, "web3", "/etc/b", "error:app: file /etc/c: /etc/c is a directory, not a file", "error:cmd x: exit status 1: one\ntwo\x1b[1m"),
		unreachable,
		planned(t, "web4", "!"),
	}
	var out, errOut bytes.Buffer
	printPlan(&filter{w: &out}, &filter{w: &errOut}, runs)
	// In text from a host, a control character and a Unicode format
	// character show as ?.
	wantOut := `web1
  app
    + file /etc/a?[2J?
        @@ -0,0 +1 @@
        +a
    ~ file /etc/owned?[2J?
        owner: app??x -> root

web4
  app
    ! cmd reload
        runs every time

5 hosts: 1 to change, 2 unchanged, 2 failed
`
	wantErr := `web3: app: file /etc/c: /etc/c is a directory, not a file
web3: cmd x: exit status 1: one
  two?[1m
db1: unreachable: ssh: connect to host db1 port 22: Connection timed out

`
	if out.String() != wantOut {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.String(), wantOut)
	}
	if errOut.String() != wantErr {
		t.Errorf("stderr:\n%s\nwant:\n%s", errOut.String(), wantErr)
	}

	// The failed part shows only when a host failed.
	out.Reset()
	errOut.Reset()
	printPlan(&filter{w: &out}, &filter{w: &errOut}, []*hostRun{planned(t, "web1", "/etc/same")})
	if out.String() != "1 host: 0 to change, 1 unchanged\n" || errOut.String() != "" {
		t.Errorf("got %q %q", out.String(), errOut.String())
	}
}

// Output: before the last line, apply prints one line on stderr for each
// failed host, in host order. A host that failed counts as failed, also
// when steps changed on it before the failure.
func TestPrintApplied(t *testing.T) {
	errs := map[string][]error{"failed": {errors.New("exit status 1")}, "unreachable": {remote.ErrUnreachable}, "interrupted": {errInterrupted}}
	run := func(name, failed string, changes int) *hostRun {
		return &hostRun{host: &project.Host{Name: name}, errs: errs[failed], changes: changes}
	}
	var out, errOut bytes.Buffer
	printApplied(&filter{w: &out}, &filter{w: &errOut}, []*hostRun{
		run("web1", "failed", 2),
		run("web2", "failed", 0),
		run("web3", "failed", 1),
		run("db1", "unreachable", 0),
		run("db2", "unreachable", 2),
		run("app1", "", 3),
		run("app2", "interrupted", 3),
		run("app3", "interrupted", 0),
		run("app4", "", 0),
	})
	wantErr := `web1: failed after 2 changes
web2: failed, no changes
web3: failed after 1 change
db1: unreachable
db2: unreachable after 2 changes
app2: interrupted after 3 changes
app3: interrupted, no changes
`
	if errOut.String() != wantErr {
		t.Errorf("stderr:\n%s\nwant:\n%s", errOut.String(), wantErr)
	}
	if out.String() != "\n9 hosts: 1 changed, 1 unchanged, 7 failed\n" {
		t.Errorf("stdout: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	printApplied(&filter{w: &out}, &filter{w: &errOut}, []*hostRun{run("web1", "", 1)})
	if out.String() != "\n1 host: 1 changed, 0 unchanged\n" || errOut.String() != "" {
		t.Errorf("got %q %q", out.String(), errOut.String())
	}
}

// Output: the output of a failed command is up to the last 64 KiB. Longer
// output starts with (output cut to the last 64 KiB). The secret filter
// runs before the cut. Text from a host is cleaned.
func TestOutput(t *testing.T) {
	texts := []string{canary}
	h := &connHost{texts: &texts}
	output := func(parts ...string) string {
		_, out, _ := h.output(func(w io.Writer) (int, error) {
			for _, p := range parts {
				if _, err := io.WriteString(w, p); err != nil {
					return 0, err
				}
			}
			return 0, nil
		})
		return out
	}
	if got := output("one\r\ntwo\x1b[1m\tthree\u200b\n", "pw="+canary[:4], canary[4:]+"\n"); got != "one\ntwo?[1m\tthree?\npw=(secret)\n" {
		t.Errorf("got %q", got)
	}
	exact := strings.Repeat("0123456789abcde\n", 4096)
	if got := output(exact); got != exact {
		t.Errorf("64 KiB of output is cut: %d bytes", len(got))
	}
	// The cut starts in the middle of a secret: the filter ran before it.
	long := "x" + canary + strings.Repeat("y", outputLimit-4)
	want := "(output cut to the last 64 KiB)\n" + "ret)" + strings.Repeat("y", outputLimit-4)
	if got := output(long[:5], long[5:60000], long[60000:]); got != want {
		t.Errorf("got %d bytes, starts %q", len(got), got[:min(len(got), 50)])
	}
	big := strings.Repeat("z", 3*outputLimit) + "end\n"
	if got := output(big[:outputLimit], big[outputLimit:]); len(got) != len("(output cut to the last 64 KiB)\n")+outputLimit || !strings.HasSuffix(got, "zend\n") {
		t.Errorf("got %d bytes", len(got))
	}
	// After the cut, the text starts at the start of a line.
	line := "0123456789\n"
	for _, n := range []int{outputLimit/len(line) + 1, 3 * outputLimit / len(line), 10 * outputLimit / len(line)} {
		got := output(strings.Repeat(line, n))
		rest, ok := strings.CutPrefix(got, "(output cut to the last 64 KiB)\n")
		if !ok || len(rest) > outputLimit || len(rest) < outputLimit-len(line) || strings.ReplaceAll(rest, line, "") != "" {
			t.Errorf("%d lines: got %d bytes, starts %q, ends %q", n, len(got), got[:min(len(got), 50)], got[max(0, len(got)-20):])
		}
	}
	// A cut at the start of a line keeps that line.
	exactLine := strings.Repeat("x", outputLimit-1) + "\n"
	if got := output("first\n" + exactLine); got != "(output cut to the last 64 KiB)\n"+exactLine {
		t.Errorf("a cut at a line start: got %d bytes, starts %q", len(got), got[:min(len(got), 50)])
	}
}

// Secrets in output: the filter runs before winch cleans or indents a
// text, so a secret with a line end or a control character in it does
// not show in part.
func TestHostLineHidesSecrets(t *testing.T) {
	texts := []string{"top\nsecret", "bell\x07value", "tab\tvalue\r\nend"}
	for _, text := range texts {
		var out bytes.Buffer
		f := &filter{w: &out, texts: &texts}
		hostLine(f, "web1", "cmd x: exit status 1: key="+text+"\nmore")
		f.flush()
		if got := out.String(); got != "web1: cmd x: exit status 1: key=(secret)\n  more\n" {
			t.Errorf("%q: got %q", text, got)
		}
	}
	// The lines of the plan pass the filter in the same order.
	r := planned(t, "web1", "/etc/a")
	r.steps[0].Title = "file /etc/bell\x07value"
	r.plan = plan.Check(t.Context(), modtest.New(), r.steps)
	var out bytes.Buffer
	printPlan(&filter{w: &out, texts: &texts}, &filter{w: io.Discard, texts: &texts}, []*hostRun{r})
	if got := out.String(); !strings.Contains(got, "    + file /etc/(secret)\n") {
		t.Errorf("the plan: got %q", got)
	}
}

// Apply: the answers y and yes approve, in any case and with spaces
// around them. Any other answer, the end of the input, or Ctrl-C does
// not.
func TestAsk(t *testing.T) {
	for answer, want := range map[string]bool{
		"y\n": true, "yes\n": true, "y\r\n": true, "Y\n": true, "YES\n": true, "Yes\n": true, " y \n": true, "\tyEs  \r\n": true,
		"\n": false, "n\n": false, "yes please\n": false, "": false, "ye": false, "yy\n": false, "y e s\n": false, " \n": false, "y": false,
	} {
		var errOut bytes.Buffer
		got := ask(t.Context(), strings.NewReader(answer), &filter{w: &errOut})
		if got != want {
			t.Errorf("answer %q: got %v", answer, got)
		}
		if !strings.HasPrefix(errOut.String(), "\nApply these changes? [y/N] ") {
			t.Errorf("the question is %q", errOut.String())
		}
	}
	// Ctrl-C: the terminal shows ^C and no line end, so winch prints one.
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	r, w := io.Pipe()
	defer w.Close() //nolint:errcheck // a pipe
	var errOut bytes.Buffer
	if ask(ctx, r, &filter{w: &errOut}) || errOut.String() != "\nApply these changes? [y/N] \n" {
		t.Errorf("Ctrl-C: got %q", errOut.String())
	}
}

// Steps, Stages: winch loads stages and on_change, and plan and apply
// cannot run them yet.
func TestPlanNotImplemented(t *testing.T) {
	helpers := func() (map[string]remote.Helper, error) {
		return map[string]remote.Helper{"amd64": {}, "arm64": {}}, nil
	}
	tests := []struct{ yaml, want string }{
		{"stages:\n  - {name: web, steps: []}\n", "winch.yaml:3:1: stages: not implemented\n"},
		{"steps:\n  - cmd: {command: a}\n    on_change: reload\n  - recipe:\n      steps:\n        - cmd: {command: b}\n          on_change: restart\n      handlers: {restart: [{cmd: {command: c}}]}\nhandlers: {reload: [{cmd: {command: c}}]}\n",
			"winch.yaml:5:16: on_change: not implemented\nwinch.yaml:9:22: on_change: not implemented\n"},
	}
	for _, tt := range tests {
		inProject(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\n" + tt.yaml})
		for _, cmd := range []string{"plan", "apply"} {
			var out, errOut bytes.Buffer
			code := Run(t.Context(), []string{cmd}, strings.NewReader(""), &out, &errOut, "v0.6.0", helpers)
			if code != 3 || out.String() != "" || errOut.String() != tt.want {
				t.Errorf("winch %s: got %d %q %q", cmd, code, out.String(), errOut.String())
			}
		}
		if code, _, stderr := run(t, "validate"); code != 0 {
			t.Errorf("validate: got %d %q", code, stderr)
		}
	}
}

// planOf loads the project of the folder as winch plan does, and returns
// the plan of its host on h as stdout shows it, with the filter of stderr.
func planOf(t *testing.T, h *modtest.Host) (string, *filter) {
	t.Helper()
	var out, errOut bytes.Buffer
	texts := new([]string)
	stdout, stderr := &filter{w: &out, texts: texts}, &filter{w: &errOut, texts: texts}
	p, hosts, code := checkProject(t.Context(), "plan", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	r := &hostRun{host: hosts[0]}
	var errs []error
	r.steps, errs = plan.Resolve(p.Values(map[string]map[string]any{"h1": {}}).Host(r.host), r.host, p.Stages[0].Steps)
	if len(errs) > 0 {
		t.Fatalf("resolve: %v", errs)
	}
	r.plan = plan.Check(t.Context(), h, r.steps)
	printPlan(stdout, stderr, []*hostRun{r})
	stdout.flush()
	stderr.flush()
	if errOut.Len() > 0 {
		t.Fatalf("stderr: %s", errOut.String())
	}
	return out.String(), stderr
}

// Secrets in output: the filter knows only the values of the project's
// secrets. A value that an expression computed from a secret shows as
// (secret) where its step prints it, and as itself everywhere else.
func TestFilterKnowsOnlyProjectSecrets(t *testing.T) {
	withSecret(t, canary, `steps:
  - file: {path: /etc/a, owner: !expr 'vars.pw != "" ? "root" : "app"', group: !expr 'vars.pw != "" ? "root" : "app"'}
  - file: {path: /etc/b, owner: root}
  - cmd: {command: "echo root"}
`)
	h := modtest.New()
	for _, path := range []string{"/etc/a", "/etc/b"} {
		h.Put(path, "a\n")
		h.Files[path].Owner, h.Files[path].Group = "admin", "adm"
	}
	got, stderr := planOf(t, h)
	want := `h1
  ~ file /etc/a
      owner: admin -> (secret)
      group: adm -> (secret)
  ~ file /etc/b
      owner: admin -> root
  ! cmd echo root
      runs every time

1 host: 1 to change, 0 unchanged
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if len(*stderr.texts) != 1 || (*stderr.texts)[0] != canary {
		t.Errorf("the filter knows %d texts", len(*stderr.texts))
	}
	var out bytes.Buffer
	w := &filter{w: &out, texts: stderr.texts}
	hostLine(w, "h1", "cmd echo root: exit status 1: the user is root, not "+canary)
	w.flush()
	if got := out.String(); got != "h1: cmd echo root: exit status 1: the user is root, not (secret)\n" {
		t.Errorf("the output of a command: %q", got)
	}
}

// memHost is a host of a run in memory.
type memHost struct{ *modtest.Host }

func (memHost) Lost() error { return nil }

func (memHost) Close() {}

// Apply: winch apply --yes prints the plan and applies it. A host that
// fails stops, the other hosts go on, and the exit code is 1.
func TestApplyOnTwoHosts(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
steps:
  - file: {path: /etc/app.conf, content: "port 80\n", validate: app -t}
  - file: {path: /etc/motd, content: "hello\n"}
`})
	var out, errOut bytes.Buffer
	stdout, stderr := &filter{w: &out}, &filter{w: &errOut}
	p, hosts, code := checkProject(t.Context(), "apply", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	web1, web2 := modtest.New(), modtest.New()
	web1.Put("/etc/app.conf", "port 80\n")
	web2.Commands["app -t"] = modtest.Result{Code: 1, Output: "bad\n"}
	all := []*hostRun{{host: hosts[0], conn: memHost{web1}}, {host: hosts[1], conn: memHost{web2}}}

	code = planHosts(t.Context(), "apply", p, all, hosts, options{yes: true}, strings.NewReader(""), stdout, stderr)
	stdout.flush()
	stderr.flush()
	wantOut := `web1
  + file /etc/motd
      @@ -0,0 +1 @@
      +hello

web2
  + file /etc/app.conf
      validate: app -t
      @@ -0,0 +1 @@
      +port 80
  + file /etc/motd
      @@ -0,0 +1 @@
      +hello

2 hosts: 2 to change, 0 unchanged

web1: + file /etc/motd

2 hosts: 1 changed, 0 unchanged, 1 failed
`
	wantErr := `web2: file /etc/app.conf: validate: exit status 1: bad
web2: failed, no changes
`
	if code != exitFailed {
		t.Errorf("the exit code is %d", code)
	}
	if out.String() != wantOut {
		t.Errorf("stdout:\n%s\nwant:\n%s", out.String(), wantOut)
	}
	if errOut.String() != wantErr {
		t.Errorf("stderr:\n%s\nwant:\n%s", errOut.String(), wantErr)
	}
	if got := web2.Paths(); web1.Text("/etc/motd") != "hello\n" || len(got) != 0 {
		t.Errorf("/etc/motd of web1 is %q, web2 has the files %q", web1.Text("/etc/motd"), got)
	}
}
