package integration

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/vmtest"
)

const (
	itConf = "/etc/ssh/sshd_config.d/99-it.conf"
	// winchState counts the snapshot and the lock of the timer in
	// winch's state on the host.
	winchState = "ls /var/lib/winch | grep -c -E 'snapshot|timer' || true"
	atRest     = "0\n"
	// noTimer passes when the timer has ended.
	noTimer = "test ! -e /var/lib/winch/snapshot && test ! -e /var/lib/winch/timer"
	// itFiles counts the files of the tests in the directory of sshd.
	itFiles = "ls /etc/ssh/sshd_config.d/ | grep -c -- -it.conf || true"
	// accessState lists what a login of admin needs.
	accessState = "stat -c '%U %G %a' /home/admin; find /home/admin/.ssh /etc/sudoers.d /etc/pam.d /etc/ssh /etc/nologin -exec stat -c '%U %G %a %n' {} + 2>&1; " +
		"cat /home/admin/.ssh/authorized_keys /etc/pam.d/sshd | sha256sum"
)

// eventually runs the command on the VM until it exits with 0. It fails
// the test after the limit.
func eventually(t *testing.T, vm *vmtest.VM, limit time.Duration, command string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), limit)
	defer cancel()
	var last string
	for {
		r, err := vm.Run(ctx, command)
		if err == nil && r.Code == 0 {
			return
		}
		if err == nil {
			last = r.Stderr
		}
		select {
		case <-ctx.Done():
			t.Fatalf("%s did not pass within %s: %v %s", command, limit, err, last)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// start starts winch apply for the steps in the background.
func start(t *testing.T, dir, steps string) (*exec.Cmd, *strings.Builder, *strings.Builder) {
	t.Helper()
	write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\n"+steps)
	cmd := winchCommand(t, dir, "", "apply", "--yes")
	var stdout, stderr strings.Builder
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cmd.Process.Kill() //nolint:errcheck // the test has ended winch
		cmd.Wait()         //nolint:errcheck // see above
	})
	return cmd, &stdout, &stderr
}

func exitCode(err error) int {
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		return exit.ExitCode()
	}
	if err != nil {
		return -1
	}
	return 0
}

// Guarantees, Access, Order on a host, Output: a run that breaks the
// login puts the access files back. Each case writes sshd's config with
// a file step, or breaks the login with a cmd step where a file step
// cannot do it. After each, the next login works, and no snapshot and
// no timer is left.
func TestLoginTest(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "login")
	dir := project(t, "", "")
	apply := func(steps string) (int, string, string) {
		t.Helper()
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {login: }\n"+steps)
		return winch(t, dir, "", "apply", "--yes")
	}
	file := func(content string) string {
		return "steps:\n  - file: {path: " + itConf + ", content: \"" + content + "\"}\n"
	}
	const putBack = "\nlogin: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n"
	const denied = "login: login test: admin@127.0.0.1: Permission denied (publickey).\nlogin: failed after 1 change\n"
	// rest checks the host after a run that put the access files back.
	rest := func(name string) {
		t.Helper()
		if got := vm.MustRun(t, itFiles+"; "+winchState); got != "0\n"+atRest {
			t.Errorf("%s: after the run, the host has %q", name, got)
		}
	}
	before := vm.MustRun(t, accessState)

	t.Run("a login that works", func(t *testing.T) {
		code, stdout, stderr := apply(file("MaxAuthTries 5\\n"))
		if code != 0 || !strings.HasSuffix(stdout, "\nlogin: + file "+itConf+"\nlogin: login test passed\n\n1 host: 1 changed, 0 unchanged\n") || stderr != "" {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		if got := vm.MustRun(t, "cat "+itConf+"; "+winchState); got != "MaxAuthTries 5\n"+atRest {
			t.Errorf("after the run, the host has %q", got)
		}
		// A run that changes nothing takes no snapshot and runs no test.
		code, stdout, stderr = apply(file("MaxAuthTries 5\\n"))
		check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
		vm.MustRun(t, "rm "+itConf)
	})

	t.Run("a config that refuses the login user", func(t *testing.T) {
		code, stdout, stderr := apply(file("DenyUsers admin\\n"))
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file "+itConf+putBack) || stderr != denied {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a config that refuses")
	})

	t.Run("a config with a syntax error", func(t *testing.T) {
		code, stdout, stderr := apply(file("Bogus yes\\n"))
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file "+itConf+putBack) ||
			!strings.HasPrefix(stderr, "login: sshd -t: exit status 255: "+itConf+": line 1: Bad configuration option: Bogus") ||
			!strings.HasSuffix(stderr, "\nlogin: failed after 1 change\n") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a syntax error")
	})

	// sshd runs with a config of this run when winch finds the syntax
	// error, so the files alone are not enough: winch loads sshd after
	// it puts them back.
	t.Run("a handler loads a config that refuses, then a syntax error", func(t *testing.T) {
		code, stdout, stderr := apply(`steps:
  - recipe:
      steps:
        - file: {path: ` + itConf + `, content: "DenyUsers admin\n"}
          on_change: reload
      handlers:
        reload:
          - cmd:
              command: |
                old=$(stat -c '%i %y' /run/sshd.pid)
                systemctl reload ssh.service
                # sshd writes the file again when it has read the config.
                while [ "$(stat -c '%i %y' /run/sshd.pid 2>/dev/null || echo "$old")" = "$old" ]; do sleep 0.1; done
  - file: {path: /etc/ssh/sshd_config.d/98-it.conf, content: "Bogus yes\n"}
`)
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file /etc/ssh/sshd_config.d/98-it.conf"+putBack) ||
			!strings.HasPrefix(stderr, "login: sshd -t: exit status 255: /etc/ssh/sshd_config.d/98-it.conf: line 1: Bad configuration option: Bogus") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a handler and a syntax error")
	})

	t.Run("a rule of sudo that asks for a password", func(t *testing.T) {
		code, stdout, stderr := apply("steps:\n  - file: {path: /etc/sudoers.d/zz-it, content: \"admin ALL=(ALL) ALL\\n\", mode: \"0440\"}\n")
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file /etc/sudoers.d/zz-it"+putBack) ||
			!strings.HasPrefix(stderr, "login: login test: sudo: ") || !strings.HasSuffix(stderr, "\nlogin: failed after 1 change\n") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a rule of sudo")
	})

	// winch runs its helper through sudo and a shell. A sudo that lets
	// the shell start no program passes "sudo -n true".
	t.Run("a sudo that runs no second program", func(t *testing.T) {
		code, stdout, stderr := apply("steps:\n  - file: {path: /etc/sudoers.d/zz-it, content: \"Defaults noexec\\n\", mode: \"0440\"}\n")
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file /etc/sudoers.d/zz-it"+putBack) ||
			!strings.HasPrefix(stderr, "login: login test: ") || !strings.HasSuffix(stderr, "\nlogin: failed after 1 change\n") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a sudo without exec")
	})

	// Snapshot: the unit files of sshd, /etc/default/ssh, and
	// /var/lib/pam are in it.
	t.Run("the unit files and the state of PAM", func(t *testing.T) {
		const state = "cat /etc/default/ssh | sha256sum; ls -A /var/lib/pam /etc/systemd/system | grep -c -E '^it$|^ssh.socket$' || true"
		before := vm.MustRun(t, state)
		code, stdout, stderr := apply(`steps:
  - file: {path: /etc/default/ssh, content: "SSHD_OPTS=\n"}
  - file: {path: /etc/systemd/system/ssh.socket, content: "[Socket]\nListenStream=2200\n"}
  - cmd: {command: touch /var/lib/pam/it, creates: /var/lib/pam/it}
  - file: {path: ` + itConf + `, content: "DenyUsers admin\n"}
`)
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file "+itConf+putBack) || !strings.HasSuffix(stderr, "\nlogin: failed after 4 changes\n") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("the unit files")
		if got := vm.MustRun(t, state); got != before {
			t.Errorf("after the run, the host has %q, want %q", got, before)
		}
		if lab.OS() == "debian-13" {
			return
		}
		// Where ssh.socket listens, its unit file alone moves the port.
		code, stdout, stderr = apply("steps:\n  - file: {path: /etc/systemd/system/ssh.socket, content: \"[Socket]\\nListenStream=2200\\n\"}\n")
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file /etc/systemd/system/ssh.socket"+putBack) || !strings.HasPrefix(stderr, "login: login test: ") {
			t.Errorf("the unit file of the socket: got exit %d\n%s\n%s", code, stdout, stderr)
		}
		if got := vm.MustRun(t, state); got != before {
			t.Errorf("after the unit file of the socket, the host has %q, want %q", got, before)
		}
	})

	t.Run("a broken file in sudoers.d", func(t *testing.T) {
		code, stdout, stderr := apply("steps:\n  - file: {path: /etc/sudoers.d/zz-it, content: \"admin ALL=(\\n\", mode: \"0440\"}\n")
		// A sudo that skips a file with a syntax error still works.
		if code == 0 && strings.HasSuffix(stdout, "\nlogin: login test passed\n\n1 host: 1 changed, 0 unchanged\n") {
			vm.MustRun(t, "rm /etc/sudoers.d/zz-it")
			return
		}
		if code != 1 || !strings.HasSuffix(stdout, "\nlogin: + file /etc/sudoers.d/zz-it"+putBack) ||
			!strings.HasPrefix(stderr, "login: login test: ") || !strings.HasSuffix(stderr, "\nlogin: failed after 1 change\n") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		rest("a broken file of sudo")
	})

	for name, command := range map[string]string{
		"a home directory that others can write": "chmod 0777 /home/admin",
		"a home directory of another owner":      "chown nobody /home/admin",
		"keys that are gone":                     "rm -r /home/admin/.ssh",
		"another key":                            "echo ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIJ7s9fZ8y0wY2iZ0QeFhN0sXkq0N3y3o4m2o3m1Vd0aB other >/home/admin/.ssh/authorized_keys",
		"a module of PAM that does not exist":    "sed -i '1i account required pam_it_missing.so' /etc/pam.d/sshd",
		"no logins":                              "echo closed >/etc/nologin",
	} {
		t.Run(name, func(t *testing.T) {
			code, stdout, stderr := apply("steps:\n  - cmd: {command: \"" + command + "\"}\n")
			if code != 1 || !strings.HasSuffix(stdout, "\nlogin: ! cmd "+command+putBack) ||
				!strings.HasPrefix(stderr, "login: login test: ") || !strings.HasSuffix(stderr, "\nlogin: failed, no changes\n") {
				t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
			}
			rest(name)
		})
	}
	if got := vm.MustRun(t, accessState); got != before {
		t.Errorf("after the runs, the access files are:\n%s\nwant:\n%s", got, before)
	}

	// The snapshot does not hold the shell of the login user. The command
	// sets it back when winch has stopped the timer, so that the test
	// can go on.
	t.Run("a login that still fails", func(t *testing.T) {
		code, stdout, stderr := apply(`steps:
  - cmd:
      command: |
        chsh -s /usr/sbin/nologin admin
        setsid sh -c 'while [ -e /var/lib/winch/snapshot ]; do sleep 0.2; done; chsh -s /bin/bash admin' >/dev/null 2>&1 &
      unless: test -e /tmp/never
`)
		wantErr := "login: the login still fails after winch put the access files back: ssh logged in, but the host did not run winch's command. Output: This account is currently not available.\nlogin: failed after 1 change\n"
		if code != 1 || !strings.HasSuffix(stdout, putBack) || stderr != wantErr {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		eventually(t, vm, time.Minute, noTimer+" && getent passwd admin | grep -q bash")
	})
}

// listens reports whether a socket of the VM listens on the port.
func listens(t *testing.T, vm *vmtest.VM, port string) bool {
	t.Helper()
	return vm.MustRun(t, "ss -Hltn 'sport = :"+port+"' | wc -l") != "0\n"
}

// SSH port, Access: the test uses the port of the SSH config. A changed
// Port fails the test, and the error says why. winch loads sshd's
// config so that the port of the config is the port that is open: with
// an active ssh.socket, systemd listens on it. Ubuntu has such a
// socket, and the test also runs without it.
func TestSSHPort(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "port")
	dir := project(t, "", "")
	apply := func(content string) (int, string, string) {
		t.Helper()
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {port: }\nsteps:\n  - file: {path: "+itConf+", content: \""+content+"\"}\n")
		return winch(t, dir, "", "apply", "--yes")
	}
	ports := func(socket string) {
		t.Helper()
		if got := strings.TrimSpace(vm.MustRun(t, "systemctl is-active ssh.socket || true")); got != socket {
			t.Fatalf("ssh.socket is %s, want %s", got, socket)
		}
		code, stdout, stderr := apply("Port 2222\\n")
		wantErr := "port: sshd no longer listens on port 22, which your SSH config uses.\n  List both ports in sshd's config for one run, then change the port in your SSH config.\nport: failed after 1 change\n"
		if code != 1 || !strings.HasSuffix(stdout, "\nport: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") || stderr != wantErr {
			t.Errorf("ssh.socket %s: got exit %d\n%s\n%s", socket, code, stdout, stderr)
		}
		if got := vm.MustRun(t, itFiles+"; "+winchState); got != "0\n"+atRest {
			t.Errorf("ssh.socket %s: after the run, the host has %q", socket, got)
		}
		if listens(t, vm, "2222") || !listens(t, vm, "22") {
			t.Errorf("ssh.socket %s: after the run, the host listens on:\n%s", socket, vm.MustRun(t, "ss -Hltn"))
		}
		// Both ports for one run.
		code, stdout, stderr = apply("Port 22\\nPort 2222\\n")
		if code != 0 || !strings.HasSuffix(stdout, "\nport: login test passed\n\n1 host: 1 changed, 0 unchanged\n") || stderr != "" {
			t.Errorf("ssh.socket %s: both ports: got exit %d\n%s\n%s", socket, code, stdout, stderr)
		}
		if !listens(t, vm, "2222") || !listens(t, vm, "22") {
			t.Errorf("ssh.socket %s: with both ports, the host listens on:\n%s", socket, vm.MustRun(t, "ss -Hltn"))
		}
		// The port of the login stays, and the login fails for another
		// reason: the error is the error of ssh.
		code, stdout, stderr = apply("Port 22\\nDenyUsers admin\\n")
		if code != 1 || stderr != "port: login test: admin@127.0.0.1: Permission denied (publickey).\nport: failed after 1 change\n" {
			t.Errorf("ssh.socket %s: a port less and a refused user: got exit %d\n%s\n%s", socket, code, stdout, stderr)
		}
		// A run that removes the file loads sshd again.
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {port: }\nsteps:\n  - file: {path: "+itConf+", absent: true}\n")
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		if code != 0 || !strings.HasSuffix(stdout, "\nport: login test passed\n\n1 host: 1 changed, 0 unchanged\n") || stderr != "" || listens(t, vm, "2222") {
			t.Errorf("ssh.socket %s: the file removed: got exit %d\n%s\n%s", socket, code, stdout, stderr)
		}
	}
	if lab.OS() == "debian-13" {
		ports("inactive")
		return
	}
	ports("active")
	// The socket is active and not enabled.
	vm.MustRun(t, "systemctl disable ssh.socket")
	ports("active")
	vm.MustRun(t, "systemctl enable ssh.socket")
	// sshd without the socket. The stop ends the sshd that holds the port
	// of the socket.
	vm.MustRun(t, "systemctl disable --now ssh.socket && systemctl stop ssh.service && systemctl enable --now ssh.service")
	eventually(t, vm, time.Minute, "systemctl is-active ssh.service")
	ports("inactive")
}

// Order on a host: Ctrl-C stops the command of a step, and the load of
// sshd and the login test still run.
func TestCtrlCKeepsLoginTest(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "ctrlc")
	dir := project(t, "", "")
	cmd, stdout, stderr := start(t, dir, "hosts: {ctrlc: }\nsteps:\n  - file: {path: "+itConf+", content: \"MaxAuthTries 5\\n\"}\n"+
		"  - cmd: {command: \"touch /tmp/started; sleep 1234\"}\n")
	eventually(t, vm, time.Minute, "test -e /tmp/started")
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	code := exitCode(cmd.Wait())
	if code != 1 || !strings.HasSuffix(stdout.String(), "\nctrlc: + file "+itConf+"\nctrlc: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
		stderr.String() != "ctrlc: interrupted\nctrlc: interrupted after 1 change\n" {
		t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; cat "+itConf+"; "+winchState); got != "0\nMaxAuthTries 5\n"+atRest {
		t.Errorf("after Ctrl-C, the host has %q", got)
	}
}

// Order on a host: a second Ctrl-C, SIGTERM, or SIGHUP ends winch at
// once, while the login test runs. winch names the host, and the timer
// puts the access files back.
func TestSecondCtrlC(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "again")
	dir := project(t, "", "")
	vm.MustRun(t, holdSystemctl)
	for _, second := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		vm.MustRun(t, "rm -f /tmp/started; echo daemon-reload >/tmp/hold")
		cmd, stdout, stderr := start(t, dir, "hosts: {again: }\nsteps:\n  - file: {path: "+itConf+", content: \"MaxAuthTries 5\\n\"}\n"+
			"  - cmd: {command: \"touch /tmp/started; sleep 1234\"}\n")
		eventually(t, vm, time.Minute, "test -e /tmp/started")
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		eventually(t, vm, time.Minute, "test -e /tmp/held")
		if err := cmd.Process.Signal(second); err != nil {
			t.Fatal(err)
		}
		begin := time.Now()
		code := exitCode(cmd.Wait())
		if code != 1 || time.Since(begin) > 5*time.Second || strings.Contains(stdout.String(), "1 host: 0 changed") ||
			!strings.HasSuffix(stderr.String(), "again: interrupted\ninterrupted again: the timer puts the access files back on again\n") {
			t.Errorf("%v: got exit %d after %s\n%s\n%s", second, code, time.Since(begin), stdout, stderr)
		}
		vm.MustRun(t, "rm /tmp/hold /tmp/held")
		eventually(t, vm, time.Minute, noTimer)
		if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; "+itFiles); got != "0\n0\n" {
			t.Errorf("%v: after the timer, the host has %q", second, got)
		}
	}
}

// Order on a host: a terminal sends the signal of Ctrl-C to every
// process of winch's process group. The sessions stay open: the login
// test runs, no host reports a lost connection, and no timer puts files
// back. The same for the connection of the login test.
func TestCtrlCAtATerminal(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "group")
	dir := project(t, "", "")
	// group starts winch apply as the leader of a new process group.
	group := func(steps string) (*exec.Cmd, *strings.Builder, *strings.Builder) {
		t.Helper()
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {group: }\nsteps:\n"+steps)
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // the group has ended
			cmd.Wait()                                      //nolint:errcheck // see above
		})
		return cmd, &stdout, &stderr
	}
	const file = "  - file: {path: " + itConf + ", content: \"MaxAuthTries %d\\n\"}\n"

	cmd, stdout, stderr := group(fmt.Sprintf(file, 5) + "  - cmd: {command: \"touch /tmp/started; sleep 1234\"}\n")
	eventually(t, vm, time.Minute, "test -e /tmp/started")
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	code := exitCode(cmd.Wait())
	if code != 1 || !strings.HasSuffix(stdout.String(), "\ngroup: + file "+itConf+"\ngroup: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
		stderr.String() != "group: interrupted\ngroup: interrupted after 1 change\n" {
		t.Errorf("Ctrl-C in a step: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; cat "+itConf+"; "+winchState); got != "0\nMaxAuthTries 5\n"+atRest {
		t.Errorf("Ctrl-C in a step: the host has %q", got)
	}

	// This cat holds the command of the login test.
	vm.MustRun(t, `cat >/usr/local/bin/cat <<'EOF'
#!/bin/sh
if [ "$1" = /var/lib/winch/snapshot/login ] && [ -e /tmp/hold ]; then
	touch /tmp/held
	while [ -e /tmp/hold ]; do sleep 0.2; done
fi
exec /bin/cat "$@"
EOF
chmod +x /usr/local/bin/cat; touch /tmp/hold`)
	cmd, stdout, stderr = group(fmt.Sprintf(file, 6))
	eventually(t, vm, time.Minute, "test -e /tmp/held")
	if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	vm.MustRun(t, "rm /tmp/hold /tmp/held")
	code = exitCode(cmd.Wait())
	if code != 0 || !strings.HasSuffix(stdout.String(), "\ngroup: ~ file "+itConf+"\ngroup: login test passed\n\n1 host: 1 changed, 0 unchanged\n") || stderr.String() != "" {
		t.Errorf("Ctrl-C in the login test: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "/bin/cat "+itConf+"; "+winchState); got != "MaxAuthTries 6\n"+atRest {
		t.Errorf("Ctrl-C in the login test: the host has %q", got)
	}
}

// refused waits until sshd refuses the login of the test.
func refused(t *testing.T, vm *vmtest.VM) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for {
		r, err := vm.Run(ctx, "true")
		if err != nil {
			t.Fatalf("sshd did not refuse the login: %v", err)
		}
		if r.Code == 255 && strings.Contains(r.Stderr, "Permission denied") {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
}

const lockedOut = `steps:
  - file: {path: ` + itConf + `, content: "DenyUsers admin\n"}
  - cmd: {command: "systemctl reload ssh.service; sleep 1234"}
`

// Timer, Guarantees: sshd refuses every login when winch is killed
// between two steps. The timer puts the snapshot back and loads sshd.
func TestTimerWhenWinchIsKilled(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "killed")
	dir := project(t, "", "")
	cmd, _, _ := start(t, dir, "hosts: {killed: }\n"+lockedOut)
	refused(t, vm)
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait() //nolint:errcheck // the test killed winch
	// The next run finds the host as the snapshot holds it. Until the
	// helper of the killed run has stopped its command, it holds the
	// lock, and sshd refuses the login.
	var code int
	var stdout, stderr string
	for limit := time.Now().Add(time.Minute); time.Now().Before(limit); time.Sleep(200 * time.Millisecond) {
		code, stdout, stderr = winch(t, dir, "", "plan")
		// The timer restarts ssh.socket where the host uses it, and a
		// login that comes in at that moment is cut.
		if !strings.Contains(stderr, "another run holds the lock") && !strings.Contains(stderr, "Permission denied") &&
			!strings.Contains(stderr, "unreachable") {
			break
		}
	}
	if code != 0 || !strings.HasPrefix(stdout, "killed\n  + file "+itConf+"\n") || stderr != "" {
		t.Errorf("the next run: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; "+itFiles+"; "+winchState); got != "0\n0\n"+atRest {
		t.Errorf("after the timer, the host has %q", got)
	}
}

// Timer, Connection: the network is cut between two steps, while sshd
// refuses every login. winch's helper stays on the host. The timer gets
// no sign of life, ends the helper, puts the snapshot back, and loads
// sshd.
func TestTimerWhenTheNetworkIsCut(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "cut")
	dir := project(t, "", "")
	cmd, _, stderr := start(t, dir, "hosts: {cut: }\n"+lockedOut)
	refused(t, vm)
	if err := vm.SetLink(false); err != nil {
		t.Fatal(err)
	}
	code := exitCode(cmd.Wait())
	if err := vm.SetLink(true); err != nil {
		t.Fatal(err)
	}
	if code != 1 || !strings.HasSuffix(stderr.String(), "cut: unreachable\ncut: unreachable after 1 change\n") {
		t.Errorf("got exit %d\n%s", code, stderr)
	}
	eventually(t, vm, 5*time.Minute, noTimer)
	if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; "+itFiles); got != "0\n0\n" {
		t.Errorf("after the timer, the host has %q", got)
	}
}

// Timer: winch hangs between two steps, while sshd refuses every login.
// The session lives, and winch does not move the deadline. When the
// deadline has passed, the timer ends winch's helper, puts the snapshot
// back, and loads sshd.
func TestTimerWhenWinchHangs(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "hangs")
	dir := project(t, "", "")
	cmd, _, stderr := start(t, dir, "hosts: {hangs: }\n"+lockedOut)
	refused(t, vm)
	if err := cmd.Process.Signal(syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	// The login works again only when the timer has loaded sshd.
	eventually(t, vm, 5*time.Minute, noTimer)
	if got := vm.MustRun(t, "pgrep -f '^sleep 1234' | wc -l; "+itFiles); got != "0\n0\n" {
		t.Errorf("after the timer, the host has %q", got)
	}
	if err := cmd.Process.Signal(syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if code := exitCode(cmd.Wait()); code != 1 || !strings.HasSuffix(stderr.String(), "\nhangs: failed after 1 change\n") {
		t.Errorf("got exit %d\n%s", code, stderr)
	}
}

// holdSystemctl installs a systemctl that waits before the command in
// /tmp/hold.
const holdSystemctl = `cat >/usr/local/sbin/systemctl <<'EOF'
#!/bin/sh
if [ "$*" = "$(cat /tmp/hold 2>/dev/null)" ]; then
	touch /tmp/held
	while [ -e /tmp/hold ]; do sleep 0.2; done
fi
exec /usr/bin/systemctl "$@"
EOF
chmod +x /usr/local/sbin/systemctl`

// Access: winch is killed between any two commands of the load of sshd.
// The helper ends the load, and the timer puts the snapshot back and
// loads sshd again: the port of the run is closed.
func TestKilledInLoadOfSSHD(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "load")
	dir := project(t, "", "")
	vm.MustRun(t, holdSystemctl)
	commands := []string{"daemon-reload", "is-enabled --quiet ssh.socket", "reload ssh.service", "is-active --quiet ssh.service"}
	if lab.OS() != "debian-13" {
		// With ssh.socket, the load has other commands.
		commands = []string{"daemon-reload", "is-enabled --quiet ssh.socket", "reset-failed ssh.service ssh.socket", "restart ssh.socket",
			"reload ssh.service", "is-active --quiet ssh.socket"}
	}
	for _, command := range commands {
		vm.MustRun(t, "echo '"+command+"' >/tmp/hold")
		cmd, _, _ := start(t, dir, "hosts: {load: }\nsteps:\n  - file: {path: "+itConf+", content: \"Port 22\\nPort 2222\\n\"}\n")
		eventually(t, vm, time.Minute, "test -e /tmp/held")
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the test killed winch
		vm.MustRun(t, "rm /tmp/hold /tmp/held")
		eventually(t, vm, time.Minute, noTimer)
		if got := vm.MustRun(t, itFiles); got != "0\n" || listens(t, vm, "2222") || !listens(t, vm, "22") {
			t.Errorf("killed before %s: the host has %q and listens on:\n%s", command, got, vm.MustRun(t, "ss -Hltn"))
		}
	}
}

// Access: after winch puts the snapshot back, sshd runs, also when a
// config of the run left ssh.service or ssh.socket failed or stopped.
// The proof is that the next login works.
func TestSSHDRunsAfterPutBack(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "runs")
	dir := project(t, "", "")
	const restarts = `hosts: {runs: }
steps:
  - recipe:
      steps:
        - file: {path: ` + itConf + `, content: "Bogus yes\n"}
          on_change: restart
      handlers:
        restart:
          - cmd: {command: "systemctl restart ssh.service || true"}
`
	// healthy checks the host after the put back. Its own login shows
	// that sshd runs.
	healthy := func(name string) {
		t.Helper()
		if got := vm.MustRun(t, itFiles+"; "+winchState+"; systemctl is-failed ssh.service ssh.socket | grep -c '^failed$' || true"); got != "0\n0\n0\n" {
			t.Errorf("%s: after the run, the host has %q", name, got)
		}
	}
	const putBack = "\nruns: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n"

	t.Run("a handler restarts sshd with a syntax error", func(t *testing.T) {
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\n"+restarts)
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		if code != 1 || !strings.HasSuffix(stdout, "\nruns: recipe: ! handler restart"+putBack) || !strings.HasPrefix(stderr, "runs: sshd -t: ") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		healthy("a handler")
	})

	// sshd is down while the command of the last step runs, so the test
	// reads winch's output to see that the handler has run.
	t.Run("winch is killed after the handler", func(t *testing.T) {
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\n"+restarts+"  - cmd: {command: sleep 1234}\n")
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			if lines.Text() == "runs: recipe: ! handler restart" {
				break
			}
		}
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the test killed winch
		eventually(t, vm, 2*time.Minute, noTimer)
		healthy("killed after the handler")
	})

	// sshd -t accepts this config, and sshd cannot start with it. Where
	// ssh.socket listens, systemd binds the address anyway.
	t.Run("an address that the host does not have", func(t *testing.T) {
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {runs: }\nsteps:\n  - file: {path: "+itConf+", content: \"ListenAddress 192.0.2.1\\n\"}\n")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		if code != 1 || !strings.HasSuffix(stdout, "\nruns: + file "+itConf+putBack) {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		healthy("an address")
	})

	t.Run("a port that another program holds", func(t *testing.T) {
		if lab.OS() == "debian-13" {
			t.Skip("ssh.socket is not in use")
		}
		vm.MustRun(t, "setsid python3 -m http.server 2222 >/dev/null 2>&1 & until ss -Hltn 'sport = :2222' | grep -q .; do sleep 0.2; done")
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {runs: }\nsteps:\n  - file: {path: "+itConf+", content: \"Port 22\\nPort 2222\\n\"}\n")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		if code != 1 || !strings.HasSuffix(stdout, "\nruns: + file "+itConf+putBack) || !strings.HasPrefix(stderr, "runs: systemctl restart ssh.socket: ") {
			t.Errorf("got exit %d\n%s\n%s", code, stdout, stderr)
		}
		healthy("a port in use")
		if got := strings.TrimSpace(vm.MustRun(t, "systemctl is-active ssh.socket || true")); got != "active" {
			t.Errorf("ssh.socket is %s", got)
		}
	})
}

// Access, Pending login test: a run ends with its snapshot on the host
// and no timer. winch plan shows the pending login test and changes
// nothing. winch apply runs the test before the first step: a login
// that works keeps the files, a login that fails puts them back.
func TestPendingLoginTest(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "pending")
	dir := project(t, "", "")
	file := func(config string) string {
		return "hosts: {pending: }\nsteps:\n  - file: {path: " + itConf + ", content: \"" + config + "\\n\"}\n"
	}
	// leave runs apply for the config, and kills the timer and winch
	// while a later step runs.
	leave := func(config string) {
		t.Helper()
		cmd, _, _ := start(t, dir, file(config)+"  - cmd: {command: sleep 1234}\n")
		eventually(t, vm, time.Minute, "pgrep -f '^sleep 1234'")
		vm.MustRun(t, "pkill -KILL -f ' timer [0-9]+$'")
		if err := cmd.Process.Kill(); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the test killed winch
		eventually(t, vm, time.Minute, "! pgrep -f '^sleep 1234' && ! pgrep -f '^/var/lib/winch/bin/'")
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\n"+file(config))
	}
	const state = accessState + "; cat " + itConf + "; find /var/lib/winch/snapshot | sort | sha256sum"

	// sshd has loaded the config, as after a reboot.
	leave("AllowUsers admin")
	vm.MustRun(t, "systemctl reload ssh.service && echo 'ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIPendingPendingPendingPendingPendingPendingPend by-hand' >> /home/admin/.ssh/authorized_keys")
	before := vm.MustRun(t, state)
	code, stdout, stderr := winch(t, dir, "", "plan", "--exit-code")
	if code != 2 || stdout != "pending\n  ! login test\n      an earlier run did not finish\n\n1 host: 1 to change, 0 unchanged\n" || stderr != "" {
		t.Errorf("plan: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, state); got != before {
		t.Errorf("plan changed the host:\n%s\nbefore:\n%s", got, before)
	}
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	if code != 0 || !strings.HasSuffix(stdout, "\n\npending: login test passed\n\n1 host: 0 changed, 1 unchanged\n") || stderr != "" {
		t.Errorf("apply: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "grep -c by-hand /home/admin/.ssh/authorized_keys; cat "+itConf+"; "+winchState); got != "1\nAllowUsers admin\n"+atRest {
		t.Errorf("after a login that works, the host has %q", got)
	}

	// sshd has not loaded this config.
	leave("DenyUsers admin")
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	if code != 1 || !strings.HasSuffix(stdout, "\n\npending: put the access files back\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
		!strings.HasPrefix(stderr, "pending: login test: ") || !strings.HasSuffix(stderr, "\npending: failed, no changes\n") {
		t.Errorf("a login that fails: got exit %d\n%s\n%s", code, stdout, stderr)
	}
	if got := vm.MustRun(t, "cat "+itConf+"; "+winchState); got != "AllowUsers admin\n"+atRest {
		t.Errorf("after a login that fails, the host has %q", got)
	}

	// The timer starts before the load: winch is killed after sshd has
	// loaded a port that the earlier run wrote, and before the login.
	// The test keeps port 22 to see the host while winch is held.
	const ports = `Port 22\nPort 2222`
	leave(ports)
	last := "is-active --quiet ssh.service"
	if lab.OS() != "debian-13" {
		last = "is-active --quiet ssh.socket"
	}
	vm.MustRun(t, holdSystemctl+"\necho '"+last+"' >/tmp/hold")
	cmd, _, _ := start(t, dir, file(ports))
	eventually(t, vm, time.Minute, "test -e /tmp/held")
	if !listens(t, vm, "2222") {
		t.Errorf("sshd has not loaded the port:\n%s", vm.MustRun(t, "ss -Hltn"))
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait() //nolint:errcheck // the test killed winch
	vm.MustRun(t, "rm /tmp/hold /tmp/held")
	eventually(t, vm, time.Minute, noTimer)
	if got := vm.MustRun(t, "cat "+itConf); got != "AllowUsers admin\n" || listens(t, vm, "2222") || !listens(t, vm, "22") {
		t.Errorf("after the timer, the config is %q and the host listens on:\n%s", got, vm.MustRun(t, "ss -Hltn"))
	}
}
