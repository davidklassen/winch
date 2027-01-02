package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/remote"
)

// memRun runs winch plan or winch apply for the project in the
// current directory, on in-memory hosts. A host without an entry in
// hosts is unreachable.
func memRun(ctx context.Context, t *testing.T, name string, o options, hosts map[string]memHost) (code int, stdout, stderr string) {
	t.Helper()
	return memRunTo(ctx, t, name, o, hosts, io.Discard)
}

// memRunTo is like memRun, but also copies stderr to w as winch writes it.
func memRunTo(ctx context.Context, t *testing.T, name string, o options, hosts map[string]memHost, w io.Writer) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	fout, ferr := &stream{Writer: &out}, &stream{Writer: io.MultiWriter(&errOut, w)}
	p, selected, stages, code := checkProject(ctx, name, o, ferr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	var all []*hostRun
	for _, h := range selected {
		r := &hostRun{host: h}
		if m, ok := hosts[h.Name]; ok {
			r.conn = m
		} else {
			r.fail(ctx, fmt.Errorf("%w: ssh: connect to host %s port 22: Connection timed out", remote.ErrUnreachable, h.Name))
		}
		all = append(all, r)
	}
	code = planHosts(ctx, name, p, all, selected, stages, o, strings.NewReader(""), newProgress(fout, ferr, selected), func() {})
	return code, out.String(), errOut.String()
}

// events is what the hosts of a run did, in order.
type events struct {
	mu   sync.Mutex
	list []string
}

// host returns a new host that adds each command it runs to the events.
func (e *events) host(name string) memHost {
	h := modtest.New()
	h.Hook = func(script string) {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.list = append(e.list, name+":"+script)
	}
	return memHost{Host: h}
}

func hasLines(t *testing.T, what, got string, want ...string) {
	t.Helper()
	for _, l := range want {
		if !strings.Contains("\n"+got, "\n"+l+"\n") {
			t.Errorf("%s has no line %q:\n%s", what, l, got)
		}
	}
}

const twoStages = `name: shop
hosts: {web1: , web2: }
stages:
  - steps:
      - file: {path: /etc/base, content: "b\n"}
      - cmd: {command: setup, creates: /var/lib/setup}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
        hosts: web1
      - cmd: {command: reload}
`

// Stages: the next stage starts when the previous one has finished on all
// its hosts. Output: the plan and the lines of apply show the stage.
func TestApplyStages(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": twoStages})
	ev := &events{}
	hosts := map[string]memHost{
		"web1": ev.host("web1"),
		"web2": ev.host("web2"),
	}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	plan, applied, _ := strings.Cut(stdout, "\n2 hosts: 2 to change, 0 unchanged\n\n")
	wantPlan := `web1
  1
    + file /etc/base
        @@ -0,0 +1 @@
        +b
    ! cmd setup
  web
    + file /etc/web
        @@ -0,0 +1 @@
        +w
    ! cmd reload
        runs every time

web2
  1
    + file /etc/base
        @@ -0,0 +1 @@
        +b
    ! cmd setup
  web
    ! cmd reload
        runs every time
`
	if plan != wantPlan {
		t.Errorf("the plan:\n%s\nwant:\n%s", plan, wantPlan)
	}
	hasLines(t, "stdout", applied, "web1: 1: + file /etc/base", "web1: 1: ! cmd setup", "web1: web: + file /etc/web", "web1: web: ! cmd reload",
		"web2: 1: + file /etc/base", "web2: 1: ! cmd setup", "web2: web: ! cmd reload")
	if !strings.HasSuffix(applied, "\nweb1: login test passed\nweb2: login test passed\n\n2 hosts: 2 changed, 0 unchanged\n") || strings.Count(applied, "\n") != 11 {
		t.Errorf("stdout after the plan:\n%s", applied)
	}
	if code != exitOK || stderr != "" {
		t.Errorf("got %d, stderr %q", code, stderr)
	}
	// No host starts the stage web before both hosts finished the first.
	slices.Sort(ev.list[:2])
	slices.Sort(ev.list[2:])
	if got := strings.Join(ev.list, " "); got != "web1:setup web2:setup web1:reload web2:reload" {
		t.Errorf("the hosts ran %s", got)
	}
	if hosts["web2"].Text("/etc/web") != "(no file)" {
		t.Errorf("web2 has /etc/web")
	}
}

// Commands: --stages plans only these stages, in project order. A stage
// keeps its number.
func TestStagesFlag(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - name: base
    steps: [{file: {path: /etc/base, content: "b\n"}}]
  - steps: [{file: {path: /etc/two, content: "2\n"}}]
  - name: web
    steps: [{file: {path: /etc/web, content: "w\n"}}]
  - steps: [{file: {path: /etc/four, content: "4\n"}}]
`})
	web1 := memHost{Host: modtest.New()}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web", "base"}}, map[string]memHost{"web1": web1})
	want := `web1
  base
    + file /etc/base
        @@ -0,0 +1 @@
        +b
  web
    + file /etc/web
        @@ -0,0 +1 @@
        +w

1 host: 1 to change, 0 unchanged

web1: base: + file /etc/base
web1: web: + file /etc/web
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(web1.Paths(), " "); got != "/etc/base /etc/web" {
		t.Errorf("the files are %s", got)
	}
	// Without the flag, a stage without a name shows its number.
	_, stdout, _ = memRun(t.Context(), t, "plan", options{}, map[string]memHost{"web1": web1})
	hasLines(t, "the plan", stdout, "  2", "    + file /etc/two", "  4", "    + file /etc/four")
}

// Apply: apply starts only when no host failed in the plan. It prints the
// plan and the errors, asks nothing, and changes nothing.
func TestApplyDoesNotStart(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: , db1: }
steps:
  - file: {path: /etc/motd, content: "hello\n"}
  - file: {path: /etc/app.conf, mode: "0600"}
    hosts: web2
`})
	web1, web2 := memHost{Host: modtest.New()}, memHost{Host: modtest.New()}
	hosts := map[string]memHost{"web1": web1, "web2": web2}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	wantOut := `web1
  + file /etc/motd
      @@ -0,0 +1 @@
      +hello

3 hosts: 1 to change, 0 unchanged, 2 failed
`
	wantErr := `web2: file /etc/app.conf: /etc/app.conf does not exist
db1: unreachable: ssh: connect to host db1 port 22: Connection timed out

apply did not start: 2 hosts failed in the plan
`
	if code != exitFailed || stdout != wantOut || stderr != wantErr {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if len(web1.Paths()) != 0 || len(web2.Paths()) != 0 {
		t.Errorf("the hosts have the files %v %v", web1.Paths(), web2.Paths())
	}

	// winch plan prints the same plan, without the last line.
	code, stdout, stderr = memRun(t.Context(), t, "plan", options{}, hosts)
	if code != exitFailed || stdout != wantOut || stderr != strings.TrimSuffix(wantErr, "apply did not start: 2 hosts failed in the plan\n") {
		t.Errorf("plan: got %d\n%s\n%s", code, stdout, stderr)
	}

	code, _, stderr = memRun(t.Context(), t, "apply", options{yes: true, hosts: []string{"web1", "db1"}}, hosts)
	if code != exitFailed || !strings.HasSuffix(stderr, "\n\napply did not start: 1 host failed in the plan\n") {
		t.Errorf("one host: got %d\n%s", code, stderr)
	}

	// Without the hosts that failed, apply starts.
	code, _, stderr = memRun(t.Context(), t, "apply", options{yes: true, hosts: []string{"web1"}}, hosts)
	if code != exitOK || stderr != "" || web1.Text("/etc/motd") != "hello\n" {
		t.Errorf("--hosts web1: got %d %q", code, stderr)
	}
}

// Apply: Ctrl-C while winch makes the plan stops plan and apply. winch
// prints no plan and no line for a host.
func TestCtrlCInPlan(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {web1: , web2: , db1: }\nsteps:\n  - cmd: {command: setup, unless: test -e /done}\n"})
	for name, want := range map[string]string{"plan": "interrupted\n", "apply": "interrupted, nothing changed\n"} {
		ctx, cancel := context.WithCancel(t.Context())
		// Ctrl-C comes while the plan runs unless on web1. db1 is
		// unreachable.
		web1 := memHost{Host: modtest.New()}
		web1.Commands["test -e /done"] = modtest.Result{Code: 1}
		hosts := map[string]memHost{"web1": web1, "web2": {Host: modtest.New()}}
		web1.Hook = func(string) { cancel() }
		code, stdout, stderr := memRun(ctx, t, name, options{yes: true}, hosts)
		if code != exitFailed || stdout != "" || stderr != want {
			t.Errorf("winch %s: got %d %q %q", name, code, stdout, stderr)
		}
		for _, h := range hosts {
			if slices.ContainsFunc(h.Ran, func(c helper.Command) bool { return c.Script == "setup" }) {
				t.Errorf("winch %s ran setup", name)
			}
		}
		cancel()
	}
}

const failing = `name: shop
hosts: {web1: , web2: , web3: , web4: , web5: }
stages:
  - name: base
    steps:
      - cmd: {command: setup, creates: /var/lib/setup}
        hosts: web1,web2,web3
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
        hosts: web1,web2
      - cmd: {command: reload}
        hosts: web1,web2,web3
  - name: last
    steps:
      - file: {path: /etc/last, content: "l\n"}
        hosts: web4
`

// Failures: a host that fails in apply does not stop the other hosts of its
// stage. A host that failed in a stage stops the run after that stage: the next
// stage starts nowhere, and each host with a line planned in a later stage
// fails with "not started". Output: a host that changed something in an earlier
// stage prints "not started after 1 change".
func TestFailedStageStopsRun(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": failing})
	ev := &events{}
	hosts := map[string]memHost{}
	for _, name := range []string{"web1", "web2", "web3", "web4", "web5"} {
		hosts[name] = ev.host(name)
	}
	hosts["web1"].Commands["setup"] = modtest.Result{Code: 1, Output: "boom\n"}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	_, applied, _ := strings.Cut(stdout, "\n5 hosts: 4 to change, 1 unchanged\n\n")
	slices.Sort(ev.list)
	if got := strings.Join(ev.list, " "); got != "web1:setup web2:setup web3:setup" {
		t.Errorf("the hosts ran %s", got)
	}
	hasLines(t, "stdout", applied, "web2: base: ! cmd setup", "web3: base: ! cmd setup")
	if !strings.HasSuffix(applied, "\nweb1: login test passed\nweb2: login test passed\nweb3: login test passed\n\n5 hosts: 0 changed, 1 unchanged, 4 failed\n") || strings.Count(applied, "\n") != 7 {
		t.Errorf("stdout after the plan:\n%s", applied)
	}
	// web3 has only a command that runs every time in the stage web, and
	// web4 has a line only in the stage last.
	wantErr := `web1: base: cmd setup: exit status 1: boom
web2: not started: web1 failed in stage base
web3: not started: web1 failed in stage base
web4: not started: web1 failed in stage base
web1: failed, no changes
web2: not started after 1 change
web3: not started after 1 change
web4: not started
`
	if code != exitFailed || stderr != wantErr {
		t.Errorf("got %d, stderr:\n%s\nwant:\n%s", code, stderr, wantErr)
	}
	for name, h := range hosts {
		if len(h.Paths()) != 0 {
			t.Errorf("%s has the files %v", name, h.Paths())
		}
	}
}

const rolling = `name: shop
hosts: {web1: , web2: , web3: , web4: , web5: }
stages:
  - name: web
    parallelism: %d
    steps:
      - cmd: {command: deploy, creates: /var/lib/deployed}
        hosts: web1,web2,web3,web4
`

// waitFor closes done when the text has been written to it.
type waitFor struct {
	text string
	seen []byte
	done chan struct{}
}

func (w *waitFor) Write(p []byte) (int, error) {
	w.seen = append(w.seen, p...)
	if w.done != nil && bytes.Contains(w.seen, []byte(w.text)) {
		close(w.done)
		w.done = nil
	}
	return len(p), nil
}

// Failures: with parallelism, a host that fails in apply stops new hosts
// of the stage from starting. Running hosts finish the stage. The first
// hosts of the stage, as many as parallelism, always start.
func TestParallelismAfterFailure(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(rolling, 2)})
	for range 100 {
		ev := &events{}
		hosts := map[string]memHost{}
		for _, name := range []string{"web1", "web2", "web3", "web4", "web5"} {
			hosts[name] = ev.host(name)
		}
		// web1 fails immediately. web2 is in its command until winch has
		// printed the error of web1.
		hosts["web1"].Commands["deploy"] = modtest.Result{Code: 1}
		failed := make(chan struct{})
		run2 := hosts["web2"].Hook
		hosts["web2"].Hook = func(script string) { <-failed; run2(script) }
		code, stdout, stderr := memRunTo(t.Context(), t, "apply", options{yes: true}, hosts,
			&waitFor{text: "web1: web: cmd deploy: exit status 1\n", done: failed})
		slices.Sort(ev.list)
		if got := strings.Join(ev.list, " "); got != "web1:deploy web2:deploy" {
			t.Fatalf("the hosts ran %s", got)
		}
		// web5 has no line in the stage.
		wantErr := `web1: web: cmd deploy: exit status 1
web3: not started: web1 failed in stage web
web4: not started: web1 failed in stage web
web1: failed, no changes
web3: not started
web4: not started
`
		if code != exitFailed || stderr != wantErr {
			t.Fatalf("got %d, stderr:\n%s\nwant:\n%s", code, stderr, wantErr)
		}
		if !strings.HasSuffix(stdout, "\nweb2: web: ! cmd deploy\nweb1: login test passed\nweb2: login test passed\n\n5 hosts: 1 changed, 1 unchanged, 3 failed\n") {
			t.Fatalf("stdout:\n%s", stdout)
		}
	}
}

// Stages: with parallelism, at most that many hosts are in the stage at
// one time, and hosts start in host order. Without it, a stage changes
// all its hosts at once.
func TestParallelism(t *testing.T) {
	for _, tt := range []struct {
		yaml string
		want int
	}{
		{fmt.Sprintf(rolling, 1), 1},
		{fmt.Sprintf(rolling, 2), 2},
		{strings.Replace(rolling, "    parallelism: %d\n", "", 1), 4},
	} {
		inProject(t, map[string]string{"winch.yaml": tt.yaml})
		// Each host waits in its command until tt.want hosts have started,
		// so that many are in the stage at one time.
		var mu sync.Mutex
		enough := sync.NewCond(&mu)
		busy, most := 0, 0
		var order []string
		hosts := map[string]memHost{}
		for _, name := range []string{"web1", "web2", "web3", "web4", "web5"} {
			hosts[name] = memHost{Host: modtest.New()}
			hosts[name].Hook = func(string) {
				mu.Lock()
				busy++
				most = max(most, busy)
				order = append(order, name)
				enough.Broadcast()
				for len(order) < tt.want {
					enough.Wait()
				}
				busy--
				mu.Unlock()
			}
		}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitOK || stderr != "" || !strings.HasSuffix(stdout, "\n\n5 hosts: 4 changed, 1 unchanged\n") {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		if most != tt.want {
			t.Errorf("%d hosts changed at a time, want %d", most, tt.want)
		}
		if tt.want == 1 && strings.Join(order, " ") != "web1 web2 web3 web4" {
			t.Errorf("the hosts started in the order %v", order)
		}
	}
}

// Order on a host: after Ctrl-C no host and no stage starts. A host that
// waits for its turn or for the next stage fails with "interrupted".
func TestCtrlCInApply(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(rolling, 1) + `  - name: last
    steps:
      - cmd: {command: restart}
        hosts: web5
`})
	ctx, cancel := context.WithCancel(t.Context())
	hosts := map[string]memHost{}
	for _, name := range []string{"web1", "web2", "web3", "web4", "web5"} {
		hosts[name] = memHost{Host: modtest.New()}
	}
	// Ctrl-C comes while web2 runs its command.
	hosts["web2"].Commands["deploy"] = modtest.Result{Err: errors.New("the connection ended")}
	hosts["web2"].Hook = func(string) { cancel() }
	code, stdout, stderr := memRun(ctx, t, "apply", options{yes: true}, hosts)
	wantErr := `web2: interrupted
web3: interrupted
web4: interrupted
web5: interrupted
web2: interrupted, no changes
web3: interrupted, no changes
web4: interrupted, no changes
web5: interrupted, no changes
`
	if code != exitFailed || stderr != wantErr {
		t.Errorf("got %d, stderr:\n%s\nwant:\n%s", code, stderr, wantErr)
	}
	if !strings.HasSuffix(stdout, "\nweb1: web: ! cmd deploy\nweb1: login test passed\nweb2: login test passed\n\n5 hosts: 1 changed, 0 unchanged, 4 failed\n") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if len(hosts["web3"].Ran)+len(hosts["web5"].Ran) != 0 {
		t.Errorf("a host started after Ctrl-C")
	}
}

// Failures: a host that fails in apply does not stop the other hosts of
// its stage. Without parallelism, every host starts, even when the first
// one fails immediately.
func TestFailedHostWithoutParallelism(t *testing.T) {
	var names []string
	hosts := map[string]memHost{}
	for i := range 300 {
		name := fmt.Sprintf("web%03d", i)
		names = append(names, name+": ")
		hosts[name] = memHost{Host: modtest.New()}
	}
	hosts["web000"].Commands["deploy"] = modtest.Result{Code: 1}
	inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {" + strings.Join(names, ", ") + "}\nstages:\n" +
		"  - name: web\n    steps:\n      - cmd: {command: deploy, creates: /var/lib/deployed}\n"})
	for range 10 {
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitFailed || stderr != "web000: web: cmd deploy: exit status 1\nweb000: failed, no changes\n" ||
			!strings.HasSuffix(stdout, "\n300 hosts: 299 changed, 0 unchanged, 1 failed\n") {
			t.Fatalf("got %d, stderr:\n%s", code, stderr)
		}
	}
}
