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

	"github.com/davidklassen/winch/internal/module/modtest"
)

const sshdProject = `name: shop
hosts: {web1: }
steps:
  - file: {path: /etc/motd, content: "hello\n"}
  - file: {path: /etc/ssh/sshd_config, content: "%s\n"}
    on_change: reload
  - cmd: {command: deploy}
handlers:
  reload:
    - cmd: {command: reload app}
`

// sshdHost returns a host with an sshd config, a key of the login user,
// and a file of sudo. It adds each call that the run makes to ops.
func sshdHost(ops *[]string) memHost {
	h := memHost{Host: modtest.New()}
	h.Put(sshdConfig, "Port 22\n")
	h.Put("/home/admin/.ssh/authorized_keys", "ssh-ed25519 AAAA admin\n")
	h.Put("/etc/sudoers.d/admin", "admin ALL=(ALL) NOPASSWD:ALL\n")
	h.Fail = func(op string, done bool) error {
		if done {
			*ops = append(*ops, op)
		}
		return nil
	}
	return h
}

// accessFiles returns the files that a login needs, with their content.
func (m memHost) accessFiles() string {
	var b strings.Builder
	for _, path := range m.Paths() {
		if accessFile(path) {
			fmt.Fprintf(&b, "%s: %q\n", path, m.Text(path))
		}
	}
	return b.String()
}

// Order on a host: before the first change of the run, winch takes the
// snapshot and starts the timer. At the end of the run, it loads sshd's
// config and runs the login test. Access: the timer stops when the login
// works. Output: the login test prints one line when it passes, and the
// line is not a change.
func TestLoginTest(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(sshdProject, "Port 22\\nAllowUsers admin")})
	var ops []string
	web1 := sshdHost(&ops)
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	_, applied, _ := strings.Cut(stdout, "\n1 host: 1 to change, 0 unchanged\n\n")
	want := `web1: + file /etc/motd
web1: ~ file /etc/ssh/sshd_config
web1: ! cmd deploy
web1: ! handler reload
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || applied != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	wantOps := []string{"snapshot", "write /etc/motd", "write " + pendingPath, "write " + sshdConfig, "run deploy", "run reload app",
		"write " + pendingPath, "load sshd", "login", "stop timer"}
	if !slices.Equal(ops, wantOps) {
		t.Errorf("the host did:\n%s", strings.Join(ops, "\n"))
	}
	if got := web1.Text(memSSHD); got != "Port 22\nAllowUsers admin\n" {
		t.Errorf("sshd has loaded %q", got)
	}
	if got := strings.Join(web1.Paths(), " "); strings.Contains(got, memSnapshot) || strings.Contains(got, memTimer) {
		t.Errorf("after the run, the host has %s", got)
	}

	// The next run changes only a command that runs every time. Its
	// files of sshd are those of the snapshot, so it loads nothing.
	ops = nil
	web1.Put(memSSHD, "the config of the first run")
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	if code != exitOK || !strings.HasSuffix(stdout, "\nweb1: ! cmd deploy\nweb1: login test passed\n\n1 host: 0 changed, 1 unchanged\n") || stderr != "" {
		t.Errorf("the second run: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(ops, ", "); got != "snapshot, run deploy, load sshd, login, stop timer" {
		t.Errorf("in the second run, the host did: %s", got)
	}
	if got := web1.Text(memSSHD); got != "the config of the first run" {
		t.Errorf("the second run loaded %q", got)
	}
}

// A run that changes nothing on a host takes no snapshot, starts no
// timer, and runs no login test. A pending record that apply removes
// and a pending health check are no change of the host.
func TestNoChangeNoLoginTest(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - name: web
    steps:
      - file: {path: /etc/motd, content: "hello\n"}
    healthcheck: {command: check}
`})
	var ops []string
	web1 := sshdHost(&ops)
	web1.Put("/etc/motd", "hello\n")
	hosts := map[string]memHost{"web1": web1}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" || stderr != "" || len(ops) != 0 {
		t.Errorf("got %d\n%s\n%s\nthe host did: %v", code, stdout, stderr, ops)
	}
	web1.Put(pendingPath, `{"version":1,"pending":[`+healthRecord+`,{"stage":"old","recipes":null,"handler":"gone"}]}`)
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitOK || !strings.HasSuffix(stdout, "\nweb1: pending handler gone removed\nweb1: web: health check passed\n\n1 host: 0 changed, 1 unchanged\n") || stderr != "" {
		t.Errorf("with pending records: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(ops, ", "); got != "write "+pendingPath+", run check, write "+pendingPath {
		t.Errorf("with pending records, the host did: %s", got)
	}
}

// Access: when the login fails, winch puts the whole snapshot back,
// loads sshd, tests the login again, and stops the timer. When sshd -t
// rejects the config, winch does not load it, the host fails with sshd's
// message, and winch goes on as after a failed login. Output: a line
// says that winch put the access files back, and the host counts as
// failed.
func TestLoginFails(t *testing.T) {
	tests := []struct {
		name, config string
		// then runs in place of the command deploy.
		then    func(memHost)
		wantErr string
		// wantOps are the calls at the end of the run that did not fail.
		wantOps string
	}{
		{name: "a config that refuses the login user", config: "DenyUsers admin",
			wantErr: "web1: login test: admin@web1: Permission denied (publickey).\n",
			wantOps: "load sshd, put back, login, stop timer"},
		{name: "a config that sshd -t rejects", config: "Bad yes",
			wantErr: "web1: sshd -t: exit status 255: /etc/ssh/sshd_config: line 1: Bad configuration option: Bad\n",
			wantOps: "put back, login, stop timer"},
		// sshd runs with a config of the run that refuses the login: the
		// files alone are not enough, winch loads sshd after it puts
		// them back.
		{name: "a reload of a config that refuses, then a config that sshd -t rejects", config: "DenyUsers admin",
			then: func(h memHost) {
				h.load() //nolint:errcheck // the config is valid
				h.Put(sshdConfig, "Bad yes\n")
			},
			wantErr: "web1: sshd -t: exit status 255: /etc/ssh/sshd_config: line 1: Bad configuration option: Bad\n",
			wantOps: "put back, login, stop timer"},
		{name: "a broken file of sudo", config: "Port 22",
			then:    func(h memHost) { h.Put("/etc/sudoers.d/deploy", "broken\n") },
			wantErr: "web1: login test: sudo: a password is required\n",
			wantOps: "load sshd, put back, login, stop timer"},
		{name: "another key for the login user", config: "Port 22",
			then:    func(h memHost) { h.Put("/home/admin/.ssh/authorized_keys", "ssh-ed25519 BBBB other\n") },
			wantErr: "web1: login test: admin@web1: Permission denied (publickey).\n",
			wantOps: "load sshd, put back, login, stop timer"},
		// SSH port: the test uses the port of the SSH config.
		{name: "sshd left the port", config: "Port 2222",
			wantErr: "web1: sshd no longer listens on port 22, which your SSH config uses.\n  List both ports in sshd's config for one run, then change the port in your SSH config.\n",
			wantOps: "load sshd, put back, login, stop timer"},
		// The snapshot does not hold what this command breaks.
		{name: "a login that still fails", config: "Port 22",
			then:    func(h memHost) { h.Put("/etc/passwd", "broken\n") },
			wantErr: "web1: the login still fails after winch put the access files back: admin@web1: Permission denied (publickey).\n",
			wantOps: "load sshd, put back, stop timer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(sshdProject, tt.config)})
			var ops []string
			web1 := sshdHost(&ops)
			before := web1.accessFiles()
			if tt.then != nil {
				web1.Hook = func(script string) {
					if script == "deploy" {
						tt.then(web1)
					}
				}
			}
			code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
			wantOut := "\nweb1: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n"
			if code != exitFailed || !strings.HasSuffix(stdout, wantOut) || !strings.HasPrefix(stderr, tt.wantErr+"web1: failed after ") {
				t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
			}
			if _, after, _ := strings.Cut(strings.Join(ops, ", "), "run deploy, "); strings.TrimPrefix(after, "run reload app, write "+pendingPath+", ") != tt.wantOps {
				t.Errorf("at the end of the run, the host did: %s", strings.Join(ops, ", "))
			}
			if got := web1.accessFiles(); got != before {
				t.Errorf("the access files are:\n%s\nwant:\n%s", got, before)
			}
			if got := web1.Text(memSSHD); got != "Port 22\n" {
				t.Errorf("sshd has loaded %q", got)
			}
			if _, fired := web1.Files[memFired]; fired {
				t.Errorf("the timer fired")
			}
			if got := strings.Join(web1.Paths(), " "); strings.Contains(got, memSnapshot) || strings.Contains(got, memTimer) {
				t.Errorf("after the run, the host has %s", got)
			}
			// What the snapshot does not hold stays.
			if web1.Text("/etc/motd") != "hello\n" {
				t.Errorf("/etc/motd is %q", web1.Text("/etc/motd"))
			}
		})
	}
}

// Order on a host: the load of sshd and the login test still run after
// a failed step, a failed health check, and Ctrl-C. Failures: the error of the login test comes
// after the error that stopped the host.
func TestLoginTestAfterAStop(t *testing.T) {
	project := `name: shop
hosts: {web1: }
stages:
  - name: web
    steps:
      - file: {path: /etc/ssh/sshd_config, content: "DenyUsers admin\n"}
      - cmd: {command: deploy}
    healthcheck: {command: check, timeout: 1s}
`
	tests := []struct {
		name    string
		stop    func(memHost, context.CancelFunc)
		wantErr string
	}{
		{"a failed step", func(h memHost, _ context.CancelFunc) { h.Commands["deploy"] = modtest.Result{Code: 1} },
			"web1: web: cmd deploy: exit status 1\nweb1: login test: admin@web1: Permission denied (publickey).\nweb1: failed after 1 change\n"},
		{"a failed health check", func(h memHost, _ context.CancelFunc) { h.Commands["check"] = modtest.Result{Code: 127} },
			"web1: web: health check: exit status 127\nweb1: login test: admin@web1: Permission denied (publickey).\nweb1: failed after 1 change\n"},
		{"Ctrl-C", func(h memHost, cancel context.CancelFunc) {
			h.Commands["deploy"] = modtest.Result{Err: errors.New("interrupted")}
			h.Hook = func(string) { cancel() }
		}, "web1: interrupted\nweb1: login test: admin@web1: Permission denied (publickey).\nweb1: interrupted after 1 change\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			inProject(t, map[string]string{"winch.yaml": project})
			var ops []string
			web1 := sshdHost(&ops)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			tt.stop(web1, cancel)
			code, stdout, stderr := memRun(ctx, t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
			if code != exitFailed || !strings.HasSuffix(stdout, "\nweb1: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") || stderr != tt.wantErr {
				t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
			}
			if !strings.HasSuffix(strings.Join(ops, ", "), ", load sshd, put back, login, stop timer") {
				t.Errorf("the host did: %s", strings.Join(ops, ", "))
			}
			if web1.Text(sshdConfig) != "Port 22\n" {
				t.Errorf("sshd's config is %q", web1.Text(sshdConfig))
			}
		})
	}
}

// Access: a run that stops at any point between "the snapshot is
// complete" and "the timer stopped", by a failed call, by Ctrl-C, or by
// a dead session. After each: the timer has stopped and the access
// files passed the login test, or the timer still runs and puts the
// snapshot back. Either way, a login works.
func TestStopAtEachPoint(t *testing.T) {
	for _, config := range []string{"Port 22\\nAllowUsers admin", "DenyUsers admin", "Bad yes", "Port 2222"} {
		inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(sshdProject, config)})
		var all []string
		memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": sshdHost(&all)})
		if len(all) < 8 || all[0] != "snapshot" || all[len(all)-1] != "stop timer" {
			t.Fatalf("%s: the host did: %v", config, all)
		}
		for at := 1; at < len(all); at++ {
			for _, stop := range []string{"fail", "ctrl-c", "die"} {
				t.Run(fmt.Sprintf("%s: %s before %q", config, stop, all[at]), func(t *testing.T) {
					var ops []string
					web1 := sshdHost(&ops)
					before := web1.accessFiles()
					ctx, cancel := context.WithCancel(t.Context())
					n := 0
					web1.Fail = func(op string, done bool) error {
						if done {
							ops = append(ops, op)
							return nil
						}
						if n++; n != at+1 {
							return nil
						}
						switch stop {
						case "fail":
							return errors.New("boom")
						case "ctrl-c":
							cancel()
							return nil
						}
						web1.die()
						return errDead
					}
					memRun(ctx, t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
					cancel()
					// The end of the run closes the connection, and a timer that
					// still runs then fires.
					_, fired := web1.Files[memFired]
					if stopped := slices.Contains(ops, "stop timer"); stopped == fired {
						t.Errorf("the timer stopped: %v, the timer fired: %v. The host did: %v", stopped, fired, ops)
					}
					if fired && web1.accessFiles() != before {
						t.Errorf("after the timer, the access files are:\n%s", web1.accessFiles())
					}
					if _, loaded := web1.Files[memSSHD]; loaded && web1.Text(memSSHD) != web1.Text(sshdConfig) {
						t.Errorf("sshd has loaded %q, and its config is %q", web1.Text(memSSHD), web1.Text(sshdConfig))
					}
					delete(web1.Files, memDead)
					web1.Fail = nil
					if err := web1.Login(t.Context()); err != nil {
						t.Errorf("the login fails: %v. The host did: %v", err, ops)
					}
					if got := strings.Join(web1.Paths(), " "); strings.Contains(got, memSnapshot) || strings.Contains(got, memTimer) {
						t.Errorf("the host has %s", got)
					}
				})
			}
		}
	}
}

// Order on a host, Output: a step fails because the session ends, and
// winch learns that the session is gone when it loads sshd. The host
// has its error, and winch prints no second one. The timer puts the
// snapshot back.
func TestSessionEndsAfterAFailedStep(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
steps:
  - file: {path: /etc/ssh/sshd_config, content: "DenyUsers admin\n"}
  - cmd: {command: deploy}
`})
	var ops []string
	web1 := sshdHost(&ops)
	web1.Commands["deploy"] = modtest.Result{Err: errors.New("stopped because the winch helper on the host was killed")}
	record := web1.Fail
	web1.Fail = func(op string, done bool) error {
		if op == "load sshd" {
			web1.die()
			return errDead
		}
		return record(op, done)
	}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	wantErr := "web1: cmd deploy: stopped because the winch helper on the host was killed\nweb1: failed after 1 change\n"
	if code != exitFailed || !strings.HasSuffix(stdout, "\nweb1: ~ file /etc/ssh/sshd_config\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") || stderr != wantErr {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if _, fired := web1.Files[memFired]; !fired || web1.Text(sshdConfig) != "Port 22\n" {
		t.Errorf("the timer fired: %v, and sshd's config is %q", fired, web1.Text(sshdConfig))
	}
}

// Order on a host: Ctrl-C stops the host between two steps that run no
// command: no more steps.
func TestCtrlCBetweenSteps(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
steps:
  - file: {path: /etc/one, content: "1\n"}
  - file: {path: /etc/two, content: "2\n"}
`})
	var ops []string
	web1 := sshdHost(&ops)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	record := web1.Fail
	web1.Fail = func(op string, done bool) error {
		if op == "write /etc/one" && done {
			cancel()
		}
		return record(op, done)
	}
	code, stdout, stderr := memRun(ctx, t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	if code != exitFailed || !strings.HasSuffix(stdout, "\nweb1: + file /etc/one\nweb1: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
		stderr != "web1: interrupted\nweb1: interrupted after 1 change\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if web1.Text("/etc/two") != "(no file)" {
		t.Errorf("/etc/two is %q", web1.Text("/etc/two"))
	}
}

// leftSnapshot makes the host as a run leaves it that changed sshd's
// config to config and then lost the host and its timer.
func leftSnapshot(t *testing.T, h memHost, config string) {
	t.Helper()
	if err := h.Snapshot(t.Context()); err != nil {
		t.Fatal(err)
	}
	delete(h.Files, memTimer)
	h.Put(sshdConfig, config)
}

// Access, Pending login test: a snapshot with no timer running is the
// pending login test of an earlier run. winch plan changes nothing and
// shows it, and the host counts as to change. Apply loads sshd's config
// and runs the login test before the first step of the host, with both
// results as at the end of a run.
func TestPendingLoginTest(t *testing.T) {
	const project = `name: shop
hosts: {web1: , web2: }
steps:
  - file: {path: /etc/motd, content: "hello\n"}
`
	inProject(t, map[string]string{"winch.yaml": project})
	var ops, ops2 []string
	web1, web2 := sshdHost(&ops), sshdHost(&ops2)
	web1.Put("/etc/motd", "hello\n")
	leftSnapshot(t, web1, "Port 22\nAllowUsers admin\n")
	web1.Put("/home/admin/.ssh/authorized_keys", "ssh-ed25519 AAAA admin\nssh-ed25519 CCCC by hand\n")
	hosts := map[string]memHost{"web1": web1, "web2": web2}
	before := web1.accessFiles() + strings.Join(web1.Paths(), " ")
	ops = nil

	const plan = `web1
  ! login test
      an earlier run did not finish

web2
  + file /etc/motd
      @@ -0,0 +1 @@
      +hello

2 hosts: 2 to change, 0 unchanged
`
	code, stdout, stderr := memRun(t.Context(), t, "plan", options{exitCode: true}, hosts)
	if code != exitChange || stdout != plan || stderr != "" {
		t.Errorf("plan: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := web1.accessFiles() + strings.Join(web1.Paths(), " "); got != before || len(ops) != 0 {
		t.Errorf("plan changed the host: %v\n%s", ops, got)
	}

	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	want := plan + `
web1: login test passed
web2: + file /etc/motd
web2: login test passed

2 hosts: 1 changed, 1 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("apply: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(ops, ", "); got != "resume, load sshd, login, stop timer" {
		t.Errorf("the host did: %s", got)
	}
	if got := web1.Text(memSSHD); got != "Port 22\nAllowUsers admin\n" {
		t.Errorf("sshd has loaded %q", got)
	}
	if got := web1.accessFiles(); !strings.Contains(got, "by hand") || !strings.Contains(got, "AllowUsers") {
		t.Errorf("the files did not stay:\n%s", got)
	}
	if got := strings.Join(web1.Paths(), " "); strings.Contains(got, memSnapshot) || strings.Contains(got, memTimer) {
		t.Errorf("after the run, the host has %s", got)
	}

	// The config refuses the login, and sshd has not loaded it. No
	// stage starts after a host failed.
	delete(web2.Files, "/etc/motd")
	leftSnapshot(t, web1, "DenyUsers admin\n")
	ops, ops2 = nil, nil
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	_, applied, _ := strings.Cut(stdout, "\n2 hosts: 2 to change, 0 unchanged\n\n")
	wantErr := `web1: login test: admin@web1: Permission denied (publickey).
web2: not started: web1 failed in the login test
web1: failed, no changes
web2: not started
`
	if code != exitFailed || applied != "web1: put the access files back\n\n2 hosts: 0 changed, 0 unchanged, 2 failed\n" || stderr != wantErr {
		t.Errorf("a login that fails: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(ops, ", "); got != "resume, load sshd, put back, login, stop timer" || len(ops2) != 0 {
		t.Errorf("the hosts did: %s; %v", got, ops2)
	}
	if got := web1.Text(sshdConfig); got != "Port 22\nAllowUsers admin\n" {
		t.Errorf("the config is %q", got)
	}
	if got := strings.Join(web1.Paths(), " "); strings.Contains(got, memSnapshot) || strings.Contains(got, memTimer) {
		t.Errorf("after the failed test, the host has %s", got)
	}

	// --hosts leaves the host out: its test stays pending.
	leftSnapshot(t, web1, "Port 22\n")
	ops = nil
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true, hosts: []string{"web2"}}, hosts)
	if code != exitOK || stderr != "" || len(ops) != 0 || !web1.PendingLogin() {
		t.Errorf("with --hosts web2: got %d\n%s\n%s\n%v", code, stdout, stderr, ops)
	}
}

// Order on a host: a second Ctrl-C ends winch at once. winch names the
// hosts whose login test has not ended, where the timer puts the access
// files back, and exits with code 1. When no host has a snapshot, it
// prints no such line.
func TestSecondCtrlC(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
steps:
  - file: {path: /etc/one, content: "1\n"}
  - file: {path: /etc/two, content: "2\n"}
`})
	var ops1, ops2 []string
	web1, web2 := sshdHost(&ops1), sshdHost(&ops2)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	again, hold := make(chan struct{}), make(chan struct{})
	defer close(hold)
	// The first Ctrl-C comes when both hosts have made a change, and
	// the second one in the login test of web1, after that of web2.
	var wrote sync.WaitGroup
	wrote.Add(2)
	tested := make(chan struct{})
	hook := func(record func(string, bool) error, first bool) func(string, bool) error {
		return func(op string, done bool) error {
			switch {
			case op == "write /etc/one" && done:
				wrote.Done()
				wrote.Wait()
				cancel()
			case op == "stop timer" && done && !first:
				close(tested)
			case op == "login" && !done && first:
				<-tested
				close(again)
				<-hold
			}
			return record(op, done)
		}
	}
	web1.Fail, web2.Fail = hook(web1.Fail, true), hook(web2.Fail, false)
	code, stdout, stderr := memRun(withSecondInterrupt(ctx, again), t, "apply", options{yes: true}, map[string]memHost{"web1": web1, "web2": web2})
	_, applied, _ := strings.Cut(stdout, "\n2 hosts: 2 to change, 0 unchanged\n\n")
	if code != exitFailed || !strings.Contains(applied, "web1: + file /etc/one\n") || strings.Contains(applied, "hosts:") ||
		!strings.HasSuffix(stderr, "\ninterrupted again: the timer puts the access files back on web1\n") {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}

	// A host whose snapshot is being made can have a timer, and so can
	// a host that is asked to start the timer of a pending login test.
	for _, op := range []string{"snapshot", "resume"} {
		var ops []string
		web3 := sshdHost(&ops)
		if op == "resume" {
			leftSnapshot(t, web3, "Port 22\n")
		}
		again := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		record := web3.Fail
		web3.Fail = func(name string, done bool) error {
			if name == op && !done {
				cancel()
				close(again)
				<-hold
			}
			return record(name, done)
		}
		code, _, stderr = memRun(withSecondInterrupt(ctx, again), t, "apply", options{yes: true, hosts: []string{"web1"}}, map[string]memHost{"web1": web3})
		if code != exitFailed || stderr != "interrupted again: the timer puts the access files back on web1\n" {
			t.Errorf("in %s: got %d\n%s", op, code, stderr)
		}
	}

	// No host has a snapshot: the run has only a health check to do.
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - name: web
    steps:
      - file: {path: /etc/motd, content: "hello\n"}
    healthcheck: {command: check}
`})
	var ops []string
	web4 := sshdHost(&ops)
	web4.Put("/etc/motd", "hello\n")
	web4.Put(pendingPath, `{"version":1,"pending":[`+healthRecord+`]}`)
	again = make(chan struct{})
	ctx4, cancel4 := context.WithCancel(t.Context())
	defer cancel4()
	web4.Hook = func(script string) {
		if script == "check" {
			cancel4()
			close(again)
			<-hold
		}
	}
	code, _, stderr = memRun(withSecondInterrupt(ctx4, again), t, "apply", options{yes: true}, map[string]memHost{"web1": web4})
	if code != exitFailed || stderr != "" {
		t.Errorf("without a snapshot: got %d\n%s", code, stderr)
	}
}

// cancelAt is a writer that calls cancel when text is written to it.
type cancelAt struct {
	io.Writer
	text   string
	cancel func()
}

func (c cancelAt) Write(p []byte) (int, error) {
	if strings.Contains(string(p), c.text) {
		c.cancel()
	}
	return c.Writer.Write(p)
}

// Order on a host: after Ctrl-C no pending login test starts. Ctrl-C
// comes right after the plan prints.
func TestCtrlCBeforeThePendingLoginTest(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {web1: }\nsteps:\n  - file: {path: /etc/motd, content: \"hello\\n\"}\n"})
	var ops []string
	web1 := sshdHost(&ops)
	leftSnapshot(t, web1, "Port 22\nAllowUsers admin\n")
	ops = nil
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var out, errOut bytes.Buffer
	stdout, stderr := &stream{Writer: cancelAt{&out, "1 host: 1 to change", cancel}}, &stream{Writer: &errOut}
	p, hosts, stages, code := checkProject(ctx, "apply", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	code = planHosts(ctx, "apply", p, []*hostRun{{host: hosts[0], conn: web1}}, hosts, stages, options{yes: true}, strings.NewReader(""),
		newProgress(stdout, stderr, hosts), func() {})
	if code != exitFailed || errOut.String() != "web1: interrupted\nweb1: interrupted, no changes\n" || len(ops) != 0 || !web1.PendingLogin() {
		t.Errorf("got %d\n%s\n%s\nthe host did: %v", code, out.String(), errOut.String(), ops)
	}
}
