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

// planned returns a host's run as it is after the plan. Each element of steps
// is a path, which makes a file step; "!", which makes a cmd step that runs
// every time; or text that starts with "error:", which makes a plan error.
func planned(t *testing.T, name string, steps ...string) *hostRun {
	t.Helper()
	r := &hostRun{host: &project.Host{Name: name}}
	blocks := []*plan.Block{{Name: "app"}}
	for _, s := range steps {
		var st module.Step
		var err error
		switch {
		case strings.HasPrefix(s, "error:"):
			r.planErrs = append(r.planErrs, errors.New(strings.TrimPrefix(s, "error:")))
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
		r.steps = append(r.steps, &plan.Step{Stage: &project.Stage{}, Blocks: blocks, Title: title, Step: st})
	}
	h := modtest.New()
	h.Put("/etc/same", "a\n")
	// The owner of a file is text from the host.
	h.Put("/etc/owned", "a\n")
	h.Files["/etc/owned"].Owner = "app\x07\nx"
	r.plan = plan.Check(t.Context(), h, r.steps, &plan.Pending{}, func(*plan.Step) {})
	return r
}

// Output: the plan prints one block per host, in host order. A host
// without a line has no block, and a host with an error has no block. The
// errors print after the blocks. A host counts once: as failed, else as
// to change, else as unchanged. A host whose only lines are "runs every
// time" is unchanged.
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
	printPlan(&stream{Writer: &out}, &stream{Writer: &errOut}, runs)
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
	printPlan(&stream{Writer: &out}, &stream{Writer: &errOut}, []*hostRun{planned(t, "web1", "/etc/same")})
	if out.String() != "1 host: 0 to change, 1 unchanged\n" || errOut.String() != "" {
		t.Errorf("got %q %q", out.String(), errOut.String())
	}
}

// Output: before the last line, apply prints one line on stderr for each
// failed host, in host order. A host that failed counts as failed, even
// when steps changed on it before the failure.
func TestPrintApplied(t *testing.T) {
	errs := map[string]error{"failed": errors.New("exit status 1"), "unreachable": remote.ErrUnreachable, "interrupted": errInterrupted}
	run := func(name, failed string, changes int) *hostRun {
		return &hostRun{host: &project.Host{Name: name}, err: errs[failed], changes: changes}
	}
	var out, errOut bytes.Buffer
	printApplied(&stream{Writer: &out}, &stream{Writer: &errOut}, []*hostRun{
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
	printApplied(&stream{Writer: &out}, &stream{Writer: &errOut}, []*hostRun{run("web1", "", 1)})
	if out.String() != "\n1 host: 1 changed, 0 unchanged\n" || errOut.String() != "" {
		t.Errorf("got %q %q", out.String(), errOut.String())
	}
}

// Output: the output of a failed command is up to the last 64 KiB. Longer
// output starts with (output truncated to the last 64 KiB). The secret filter
// runs before the cut. Text from a host is cleaned.
func TestOutput(t *testing.T) {
	h := &connHost{texts: []string{canary}, last: io.Discard}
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
	want := "(output truncated to the last 64 KiB)\n" + "ret)" + strings.Repeat("y", outputLimit-4)
	if got := output(long[:5], long[5:60000], long[60000:]); got != want {
		t.Errorf("got %d bytes, starts %q", len(got), got[:min(len(got), 50)])
	}
	big := strings.Repeat("z", 3*outputLimit) + "end\n"
	if got := output(big[:outputLimit], big[outputLimit:]); len(got) != len("(output truncated to the last 64 KiB)\n")+outputLimit || !strings.HasSuffix(got, "zend\n") {
		t.Errorf("got %d bytes", len(got))
	}
	// After the cut, the text starts at the start of a line.
	line := "0123456789\n"
	for _, n := range []int{outputLimit/len(line) + 1, 3 * outputLimit / len(line), 10 * outputLimit / len(line)} {
		got := output(strings.Repeat(line, n))
		rest, ok := strings.CutPrefix(got, "(output truncated to the last 64 KiB)\n")
		if !ok || len(rest) > outputLimit || len(rest) < outputLimit-len(line) || strings.ReplaceAll(rest, line, "") != "" {
			t.Errorf("%d lines: got %d bytes, starts %q, ends %q", n, len(got), got[:min(len(got), 50)], got[max(0, len(got)-20):])
		}
	}
	// A cut at the start of a line keeps that line.
	exactLine := strings.Repeat("x", outputLimit-1) + "\n"
	if got := output("first\n" + exactLine); got != "(output truncated to the last 64 KiB)\n"+exactLine {
		t.Errorf("a cut at a line start: got %d bytes, starts %q", len(got), got[:min(len(got), 50)])
	}
}

// Secrets in output: the filter runs on text from the host before winch
// cleans or indents it, so a secret with a line end or a control
// character in it does not show in part.
func TestFilterRunsBeforeCleaning(t *testing.T) {
	texts := []string{"top\nsecret", "bell\x07value", "tab\tvalue\r\nend"}
	h := &connHost{texts: texts, last: io.Discard}
	for _, text := range texts {
		_, out, _ := h.output(func(w io.Writer) (int, error) {
			return io.WriteString(w, "key="+text+"\r\nmore\x07\n")
		})
		if got := hostLine("web1", "cmd x: exit status 1: "+strings.TrimRight(out, "\n")); got != "web1: cmd x: exit status 1: key=(secret)\n  more?" {
			t.Errorf("the output of a command, %q: got %q", text, got)
		}
		if got := hostLine("web1", "file /etc/motd: read /etc/motd: "+h.Hide("key="+text+"\nmore\x07")); got != "web1: file /etc/motd: read /etc/motd: key=(secret)\n  more?" {
			t.Errorf("the text of a file, %q: got %q", text, got)
		}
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
		got := ask(t.Context(), strings.NewReader(answer), &errOut)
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
	if ask(ctx, r, &errOut) || errOut.String() != "\nApply these changes? [y/N] \n" {
		t.Errorf("Ctrl-C: got %q", errOut.String())
	}
}

// planOf loads the project in the current directory as winch plan does.
// It returns the plan of the project's first host, checked against h, as
// stdout shows it, and the secret values that the filter looks for.
func planOf(t *testing.T, h *modtest.Host) (string, []string) {
	t.Helper()
	var out, errOut bytes.Buffer
	stdout, stderr := &stream{Writer: &out}, &stream{Writer: &errOut}
	p, hosts, stages, code := checkProject(t.Context(), "plan", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	r := &hostRun{host: hosts[0]}
	var errs []error
	r.steps, errs = plan.Resolve(p.Values(map[string]map[string]any{"h1": {}}).Host(r.host), r.host, p, stages, &plan.Pending{})
	if len(errs) > 0 {
		t.Fatalf("resolve: %v", errs)
	}
	r.plan = plan.Check(t.Context(), h, r.steps, &plan.Pending{}, func(*plan.Step) {})
	printPlan(stdout, stderr, []*hostRun{r})
	if errOut.Len() > 0 {
		t.Fatalf("stderr: %s", errOut.String())
	}
	return out.String(), secretTexts(p.Plaintexts())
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
	got, texts := planOf(t, h)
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
	if len(texts) != 1 || texts[0] != canary {
		t.Errorf("the filter knows %d texts", len(texts))
	}
	if got := hide(texts, "the user is root, not "+canary+"\n"); got != "the user is root, not (secret)\n" {
		t.Errorf("the output of a command: %q", got)
	}
}

// memHost is a host in memory. It keeps what the access protection
// needs as files of the host: the snapshot, a mark while the timer runs,
// and the config that sshd has loaded.
type memHost struct{ *modtest.Host }

const (
	memSnapshot = "/var/lib/winch/snapshot"
	memTimer    = "/var/lib/winch/timer"
	memDead     = "/var/lib/winch/dead"
	memFired    = "/var/lib/winch/fired"
	memSSHD     = "/run/sshd"
	sshdConfig  = "/etc/ssh/sshd_config"
)

var errDead = fmt.Errorf("%w: ssh: connect to host port 22: Connection timed out", remote.ErrUnreachable)

// die ends the session of the host: every later call fails.
func (m memHost) die() {
	m.Put(memDead, "")
	m.Fail = func(string, bool) error { return errDead }
}

func (m memHost) Lost() error {
	if _, dead := m.Files[memDead]; dead {
		return errDead
	}
	return nil
}

// Close ends the session. A timer that still runs then fires.
func (m memHost) Close() {
	if _, running := m.Files[memTimer]; running {
		m.fire()
	}
}

// accessFile reports whether the snapshot holds the path.
func accessFile(path string) bool {
	for _, dir := range []string{"/etc/ssh/", "/etc/sudoers.d/", "/etc/pam.d/", "/home/admin/.ssh/"} {
		if strings.HasPrefix(path, dir) {
			return true
		}
	}
	return false
}

// op calls do between the two calls of Fail, as the host does for a
// write. It fails on a host whose session is dead.
func (m memHost) op(name string, do func() error) error {
	if err := m.Lost(); err != nil {
		return err
	}
	if m.Fail == nil {
		return do()
	}
	if err := m.Fail(name, false); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return m.Fail(name, true)
}

func (m memHost) Snapshot(context.Context) error {
	return m.op("snapshot", func() error {
		for path, f := range m.Files {
			if accessFile(path) {
				m.Files[memSnapshot+path] = f
			}
		}
		m.Put(memSnapshot, "")
		m.Put(memTimer, "")
		return nil
	})
}

// PendingLogin reports whether an earlier run left a snapshot.
func (m memHost) PendingLogin() bool {
	_, snapshot := m.Files[memSnapshot]
	_, timer := m.Files[memTimer]
	return snapshot && !timer
}

func (m memHost) Resume(context.Context) error {
	return m.op("resume", func() error {
		m.Put(memTimer, "")
		return nil
	})
}

// sshdFilesChanged reports whether a file in /etc/ssh differs from the
// snapshot.
func (m memHost) sshdFilesChanged() bool {
	for path, f := range m.Files {
		if strings.HasPrefix(path, "/etc/ssh/") && m.Files[memSnapshot+path] != f {
			return true
		}
		if rest, ok := strings.CutPrefix(path, memSnapshot); ok && strings.HasPrefix(rest, "/etc/ssh/") && m.Files[rest] == nil {
			return true
		}
	}
	return false
}

// load makes sshd run with the config on disk. sshd -t rejects a config
// with the word Bad.
func (m memHost) load() error {
	if strings.Contains(m.Text(sshdConfig), "Bad") {
		return errors.New("sshd -t: exit status 255: /etc/ssh/sshd_config: line 1: Bad configuration option: Bad")
	}
	m.Put(memSSHD, m.Text(sshdConfig))
	return nil
}

func (m memHost) LoadSSHD(context.Context) error {
	return m.op("load sshd", func() error {
		if !m.sshdFilesChanged() {
			return nil
		}
		return m.load()
	})
}

// Login fails when the config that sshd has loaded denies the user or
// has another port, when the keys of the login user or /etc/passwd do
// not name admin, and when a file in /etc/sudoers.d is broken.
func (m memHost) Login(context.Context) error {
	return m.op("login", func() error {
		denied := errors.New("admin@web1: Permission denied (publickey).")
		switch loaded := m.Text(memSSHD); {
		case strings.Contains(loaded, "DenyUsers"):
			return denied
		case strings.Contains(loaded, "Port 2222"):
			return errors.New("ssh: connect to host web1 port 22: Connection refused")
		}
		for _, path := range []string{"/home/admin/.ssh/authorized_keys", "/etc/passwd"} {
			if f, ok := m.Files[path]; ok && !strings.Contains(string(f.Content), "admin") {
				return denied
			}
		}
		for path, f := range m.Files {
			if strings.HasPrefix(path, "/etc/sudoers.d/") && strings.Contains(string(f.Content), "broken") {
				return errors.New("sudo: a password is required")
			}
		}
		return nil
	})
}

// restore is what PutBack and a timer that fires do.
func (m memHost) restore() {
	for path := range m.Files {
		if accessFile(path) {
			delete(m.Files, path)
		}
	}
	for path, f := range m.Files {
		if rest, ok := strings.CutPrefix(path, memSnapshot); ok && rest != "" {
			m.Files[rest] = f
		}
	}
	m.load() //nolint:errcheck // the login test judges the result
}

func (m memHost) PutBack(context.Context) (port int, err error) {
	err = m.op("put back", func() error {
		if strings.Contains(m.Text(memSSHD), "Port 2222") {
			port = 22
		}
		m.restore()
		return nil
	})
	return port, err
}

func (m memHost) deleteSnapshot() {
	for path := range m.Files {
		if strings.HasPrefix(path, memSnapshot) || path == memTimer {
			delete(m.Files, path)
		}
	}
}

func (m memHost) StopTimer(context.Context) error {
	return m.op("stop timer", func() error {
		m.deleteSnapshot()
		return nil
	})
}

// fire is what the timer does when the session of the host has ended.
func (m memHost) fire() {
	m.restore()
	m.deleteSnapshot()
	m.Put(memFired, "")
}

// Apply: winch apply --yes prints the plan and applies it. Failures: a
// host that fails stops, and the other hosts go on. Commands: the exit
// code is 1.
func TestApplyOnTwoHosts(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
steps:
  - file: {path: /etc/app.conf, content: "port 80\n", validate: app -t}
  - file: {path: /etc/motd, content: "hello\n"}
`})
	web1, web2 := modtest.New(), modtest.New()
	web1.Put("/etc/app.conf", "port 80\n")
	web2.Commands["app -t"] = modtest.Result{Code: 1, Output: "bad\n"}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": {web1}, "web2": {web2}})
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
web1: login test passed
web2: login test passed

2 hosts: 1 changed, 0 unchanged, 1 failed
`
	wantErr := `web2: file /etc/app.conf: validate: exit status 1: bad
web2: failed, no changes
`
	if code != exitFailed {
		t.Errorf("the exit code is %d", code)
	}
	if stdout != wantOut {
		t.Errorf("stdout:\n%s\nwant:\n%s", stdout, wantOut)
	}
	if stderr != wantErr {
		t.Errorf("stderr:\n%s\nwant:\n%s", stderr, wantErr)
	}
	if got := web2.Paths(); web1.Text("/etc/motd") != "hello\n" || len(got) != 0 {
		t.Errorf("/etc/motd of web1 is %q, web2 has the files %q", web1.Text("/etc/motd"), got)
	}
}
