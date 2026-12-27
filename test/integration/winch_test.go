package integration

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/remote"
	"github.com/davidklassen/winch/internal/vmtest"
)

// project writes a project to a new directory and returns the directory.
// Its SSH config has the hosts in sshConfig first, and then includes the
// config of the lab's VMs.
func project(t *testing.T, yaml, sshConfig string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"winch.yaml": "name: it\nssh_config: ssh_config\n" + yaml,
		"ssh_config": sshConfig + "Host *\n  Include " + lab.SSHConfig() + "\n",
	}
	for name, text := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func winchCommand(t *testing.T, dir, stdin string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Getenv("WINCH_BIN"), args...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(stdin)
	return cmd
}

// winch runs the winch that make build built, in the project in dir.
func winch(t *testing.T, dir, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return output(t, winchCommand(t, dir, stdin, args...))
}

func output(t *testing.T, cmd *exec.Cmd) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err := cmd.Run()
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return code, out.String(), errOut.String()
}

func check(t *testing.T, code int, stdout, stderr string, wantCode int, wantStdout, wantStderr string) {
	t.Helper()
	if code != wantCode || stdout != wantStdout || stderr != wantStderr {
		t.Errorf("got exit %d\nstdout %q\nstderr %q\nwant exit %d\nstdout %q\nstderr %q",
			code, stdout, stderr, wantCode, wantStdout, wantStderr)
	}
}

func TestExec(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "exec")
	vm.MustRun(t, "sed -i '1i umask 077' /home/admin/.bashrc")
	dir := project(t, "hosts: {exec: }\n", "")

	// Output: on one host, the stdout and stderr of the command pass as
	// they are, and winch exits with the exit code of the command.
	t.Run("stdout, stderr, and the exit code", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "echo out; echo err >&2; exit 3")
		check(t, code, stdout, stderr, 3, "out\n", "err\n")
	})

	// Output: into a pipe, the stdout of the command passes byte for byte.
	t.Run("a binary file", func(t *testing.T) {
		sum := vm.MustRun(t, `{ head -c 300000 /dev/urandom; printf 'a\r\n\033[31mlast'; } >/tmp/binary; sha256sum </tmp/binary`)
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "cat /tmp/binary")
		if got := fmt.Sprintf("%x  -\n", sha256.Sum256([]byte(stdout))); code != 0 || got != sum || stderr != "" {
			t.Errorf("got exit %d, %d bytes with the hash %s, stderr %q; want the hash %s", code, len(stdout), got, stderr, sum)
		}
	})

	// Output: at a terminal, control characters show as ?, and the command
	// reads /dev/null.
	t.Run("a terminal", func(t *testing.T) {
		cmd := exec.CommandContext(t.Context(), "python3", "-c", "import pty, sys; pty.spawn(sys.argv[1:])",
			os.Getenv("WINCH_BIN"), "exec", "exec", "--", `cat; printf 'a\033[31mb\n'; printf 'c\033[0md\n' >&2`)
		cmd.Dir = dir
		out, err := cmd.Output()
		// stdout and stderr share the terminal, so either line can come first.
		got := strings.ReplaceAll(string(out), "\r", "")
		if err != nil || got != "a?[31mb\nc?[0md\n" && got != "c?[0md\na?[31mb\n" {
			t.Errorf("got %q, %v", got, err)
		}
	})

	// Modules: the command runs through sh -e as root, in /, with umask
	// 022, and with nothing from the login in its environment.
	t.Run("sh -e as root in /", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "id", "-un;", "pwd; echo ${SSH_CONNECTION:-clean} ${SUDO_USER:-clean}; umask; locale charmap; echo $USER $LOGNAME; false; echo no")
		check(t, code, stdout, stderr, 1, "root\n/\nclean clean\n0022\nUTF-8\nroot root\n", "")
	})

	// Output: on one host, winch exits with 255 after an error.
	t.Run("a command that a signal ends", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "kill -9 $$")
		check(t, code, stdout, stderr, 255, "", "exec: the command was killed by signal 9\n")
	})

	// Modules: a command has ended when its shell has ended.
	t.Run("a command that leaves a process", func(t *testing.T) {
		start := time.Now()
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "sleep 300 >/dev/null 2>&1 & echo started")
		check(t, code, stdout, stderr, 0, "started\n", "")
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("winch waited %s", d)
		}
		vm.MustRun(t, "pkill -x sleep")
	})

	// Order on a host: SIGHUP acts as Ctrl-C. Modules: winch then stops the
	// command, even when the command has not read all of a large stdin.
	t.Run("SIGHUP", func(t *testing.T) {
		cmd, stderr := startWinch(t, dir, strings.Repeat("x", 1<<20), "exec", "exec", "--", "echo started; sleep 1234")
		if err := cmd.Process.Signal(syscall.SIGHUP); err != nil {
			t.Fatal(err)
		}
		err := cmd.Wait()
		if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 255 || stderr.String() != "exec: interrupted\n" {
			t.Errorf("got %v, stderr %q", err, stderr.String())
		}
		if out := vm.MustRun(t, "sleep 1; pgrep -x sleep || echo stopped"); out != "stopped\n" {
			t.Errorf("the command still runs: %s", out)
		}
	})

	// Output: the command reads winch's stdin when that is a pipe or a
	// file, and /dev/null when it is a socket. winch does not wait for the
	// end of its stdin when the command has ended.
	t.Run("stdin", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "one\ntwo\n", "exec", "exec", "--", "cat")
		check(t, code, stdout, stderr, 0, "one\ntwo\n", "")

		cmd := winchCommand(t, dir, "", "exec", "exec", "--", "echo done")
		cmd.Stdin = nil
		open, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		defer open.Close() //nolint:errcheck // a test pipe
		if out, err := cmd.Output(); err != nil || string(out) != "done\n" {
			t.Errorf("stdin stays open: got %q, %v", out, err)
		}

		pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		if err != nil {
			t.Fatal(err)
		}
		socket, peer := os.NewFile(uintptr(pair[0]), "socket"), os.NewFile(uintptr(pair[1]), "peer")
		defer socket.Close() //nolint:errcheck // a test socket
		defer peer.Close()   //nolint:errcheck // a test socket
		cmd = winchCommand(t, dir, "", "exec", "--timeout", "20s", "exec", "--", "cat; echo done")
		cmd.Stdin = socket
		if out, err := cmd.Output(); err != nil || string(out) != "done\n" {
			t.Errorf("stdin is a socket: got %q, %v", out, err)
		}
	})

	// Modules, Commands: --timeout is the limit of the command. A command
	// that runs longer gets SIGTERM, with its process group. A process
	// that left the group goes on.
	t.Run("--timeout", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "--timeout", "2s", "exec", "--",
			`trap "echo bye; exit" TERM; setsid sleep 4321 >/dev/null 2>&1 & sleep 1234 & wait`)
		check(t, code, stdout, stderr, 255, "bye\n", "exec: the command timed out after 2s\n")
		if got := vm.MustRun(t, "pgrep -x -a sleep; pkill -x sleep"); !strings.HasSuffix(got, " sleep 4321\n") || strings.Count(got, "\n") != 1 {
			t.Errorf("the processes that still run: %q", got)
		}
	})

	// Secrets in output: on one host, a stream that goes to a pipe or a file
	// passes byte for byte. At a terminal, and on several hosts, the value of
	// a secret shows as (secret), even when it has several lines.
	t.Run("secrets", func(t *testing.T) {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			t.Fatal(err)
		}
		const secret = "first-CANARY\nsecond-CANARY"
		var b bytes.Buffer
		w, err := age.Encrypt(&b, id.Recipient())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(secret)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		dir := project(t, "hosts: {exec: , again: }\nrecipients: ["+id.Recipient().String()+"]\n"+
			"vars:\n  pw: !secret "+base64.StdEncoding.EncodeToString(b.Bytes())+"\n"+
			"steps:\n  - recipe: {steps: []}\n    when: !expr vars.pw == \"\"\n", fmt.Sprintf("Host again\n  HostName 127.0.0.1\n  Port %d\n", vm.HostPort("tcp", 22)))
		if err := os.WriteFile(filepath.Join(dir, "age.key"), []byte(id.String()+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		const text = "a " + secret + " b\n"
		run := func(name string, args ...string) (int, string, string) {
			cmd := exec.CommandContext(t.Context(), name, args...)
			cmd.Dir = dir
			// Under pty.spawn the terminal would echo the stdin into the output.
			if name != "python3" {
				cmd.Stdin = strings.NewReader(text)
			}
			cmd.Env = append(os.Environ(), "WINCH_AGE_KEY=age.key", "WINCH_BIN="+os.Getenv("WINCH_BIN"))
			return output(t, cmd)
		}
		code, stdout, stderr := run(os.Getenv("WINCH_BIN"), "exec", "exec", "--", "tee /tmp/secret /dev/stderr")
		check(t, code, stdout, stderr, 0, text, text)

		code, stdout, stderr = run(os.Getenv("WINCH_BIN"), "exec", "exec,again", "--", "cat /tmp/secret; cat /tmp/secret >&2; exit 3")
		check(t, code, stdout, stderr, 1, "exec: a (secret) b\nagain: a (secret) b\n",
			"exec: a (secret) b\nexec: exit status 3\nagain: a (secret) b\nagain: exit status 3\n")

		const pty = "import pty, sys; pty.spawn(sys.argv[1:])"
		code, stdout, _ = run("python3", "-c", pty, os.Getenv("WINCH_BIN"), "exec", "exec", "--", "cat /tmp/secret")
		check(t, code, strings.ReplaceAll(stdout, "\r", ""), "", 0, "a (secret) b\n", "")

		code, stdout, _ = run("python3", "-c", pty, "sh", "-c", `"$WINCH_BIN" exec exec -- 'cat /tmp/secret; cat /tmp/secret >&2' >copy`)
		check(t, code, strings.ReplaceAll(stdout, "\r", ""), "", 0, "a (secret) b\n", "")
		if copied, err := os.ReadFile(filepath.Join(dir, "copy")); err != nil || string(copied) != text {
			t.Errorf("the copy: %q, %v", copied, err)
		}
	})

	helperFiles := func() string {
		return vm.MustRun(t, "cd /var/lib/winch/bin && sha256sum * && stat -c %i *")
	}

	// Connection: winch sends the helper when the host has no copy with
	// the right hash.
	t.Run("the helper is sent once", func(t *testing.T) {
		before := helperFiles()
		sum, _, _ := strings.Cut(before, " ")
		if !strings.HasPrefix(before, sum+"  "+sum+"\n") {
			t.Fatalf("the helper does not have its hash as its name: %s", before)
		}
		winch(t, dir, "", "exec", "exec", "--", "true")
		if after := helperFiles(); after != before {
			t.Errorf("the helper changed without a reason:\n%s%s", before, after)
		}
		vm.MustRun(t, "echo damaged >/var/lib/winch/bin/"+sum)
		code, stdout, stderr := winch(t, dir, "", "exec", "exec", "--", "echo ok")
		check(t, code, stdout, stderr, 0, "ok\n", "")
		if after := helperFiles(); !strings.HasPrefix(after, sum+"  "+sum+"\n") {
			t.Errorf("the damaged helper is still there: %s", after)
		}
	})

	// Connection: a helper that no run used for 7 days is deleted.
	t.Run("old helpers", func(t *testing.T) {
		vm.MustRun(t, "cd /var/lib/winch/bin && touch -d '8 days ago' old * && touch -d '6 days ago' recent")
		winch(t, dir, "", "exec", "exec", "--", "true")
		out := vm.MustRun(t, "cd /var/lib/winch/bin && ls | grep -c . && (ls old recent 2>&1; rm recent)")
		if out != "2\nls: cannot access 'old': No such file or directory\nrecent\n" {
			t.Errorf("after the run, the helpers are: %s", out)
		}
	})

	// Security: winch's files in /var/lib/winch are readable by root only.
	t.Run("the state is for root only", func(t *testing.T) {
		winch(t, dir, "", "plan")
		out := vm.MustRun(t, "ls /var/lib/winch && find /var/lib/winch ! -user root -o -perm /077")
		if out != "bin\nlock\n" {
			t.Errorf("the files, and those that others can read: %s", out)
		}
	})
}

// hostsYAML has the VMs one and two, a host that refuses the connection,
// a host that accepts it and sends nothing, and more names for the VM one.
const hostsYAML = `hosts:
  two: {groups: [vms]}
  down: {}
  one: {groups: [vms]}
  byaddress: {address: 127.0.0.1}
  nosudo: {address: 127.0.0.1, user: nosudo}
  -V: {groups: [option]}
  shared: {address: 127.0.0.1}
  silent: {}
  strict: {}
  locked: {groups: [alone]}
`

func TestExecHosts(t *testing.T) {
	t.Parallel()
	one, two := lab.StartVM(t, "one"), lab.StartVM(t, "two")
	one.MustRun(t, "echo 1 >/etc/number")
	two.MustRun(t, "echo 2 >/etc/number")
	// A port that accepts connections and sends nothing.
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close() //nolint:errcheck // a test listener
	silent := listener.Addr().(*net.TCPAddr).Port
	keys := t.TempDir()
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "passphrase", "-f", keys+"/locked").CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v: %s", err, out)
	}
	dir := project(t, hostsYAML, fmt.Sprintf(`Host strict
  StrictHostKeyChecking yes
  UserKnownHostsFile %[3]s/known_hosts
Host locked
  IdentityFile %[3]s/locked
  IdentityAgent none
Host down
  HostName 127.0.0.1
  Port 1
Host silent
  HostName 127.0.0.1
  Port %[2]d
Host byaddress nosudo shared strict locked
  HostName 127.0.0.1
  Port %[1]d
Host shared
  ControlMaster auto
  ControlPath ~/.ssh/%%C
  LocalForward %[2]d 127.0.0.1:22
  ExitOnForwardFailure yes
  RemoteCommand echo wrong
`, one.HostPort("tcp", 22), silent, keys))

	// Output: on several hosts, every line starts with the host, and the
	// hosts print in the order of hosts. Failures: an unreachable host is a
	// failed host, and does not stop the other hosts.
	t.Run("several hosts in the order of hosts", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "one,down,two", "--", "cat /etc/number; echo err >&2")
		if code != 1 || stdout != "two: 2\none: 1\n" {
			t.Errorf("got exit %d, stdout %q", code, stdout)
		}
		if !strings.HasPrefix(stderr, "two: err\ndown: unreachable: ") || !strings.HasSuffix(stderr, "\none: err\n") || strings.Count(stderr, "\n") != 3 {
			t.Errorf("stderr %q", stderr)
		}
	})

	// Output: each host gets all of stdin.
	t.Run("a group, and stdin for every host", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "in\n", "exec", "vms", "--", "cat - /etc/number; [ $(cat /etc/number) = 1 ]")
		check(t, code, stdout, stderr, 1, "two: in\ntwo: 2\none: in\none: 1\n", "two: exit status 1\n")
	})

	// Output: the first host prints while its command runs.
	t.Run("the first host prints while it runs", func(t *testing.T) {
		cmd, _ := startWinch(t, dir, "", "exec", "vms", "--", "echo started; sleep 3")
		start := time.Now()
		if err := cmd.Wait(); err != nil || time.Since(start) < 2*time.Second {
			t.Errorf("winch ended after %s: %v", time.Since(start), err)
		}
	})

	// Output: exec on a group with one host prints as on one host, with
	// no host prefix.
	t.Run("a group with one host", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "--user", "admin", "alone", "--", "cat /etc/number")
		check(t, code, stdout, stderr, 0, "1\n", "")
	})

	// Connection: ssh asks no question, and the error names the fix.
	t.Run("an unknown host key", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "strict", "--", "true")
		fix, ok := strings.CutPrefix(strings.TrimSpace(stderr), "strict: unreachable: ssh does not know the host key; accept it with ")
		if code != 255 || stdout != "" || !ok {
			t.Fatalf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		// The fix makes ssh ask a person about the host key. accept-new
		// answers for the test.
		if out, err := exec.Command("sh", "-c", fix+" -o StrictHostKeyChecking=accept-new true").CombinedOutput(); err != nil {
			t.Fatalf("%s: %v: %s", fix, err, out)
		}
		code, stdout, stderr = winch(t, dir, "", "exec", "strict", "--", "cat /etc/number")
		check(t, code, stdout, stderr, 0, "1\n", "")
	})

	// Connection: a key that needs a passphrase makes the host unreachable,
	// and the error names the fix.
	t.Run("a key that needs a passphrase", func(t *testing.T) {
		one.MustRun(t, "useradd -m locked")
		code, stdout, stderr := winch(t, dir, "", "exec", "--user", "locked", "locked", "--", "true")
		if code != 255 || stdout != "" || !strings.HasPrefix(stderr, "locked: unreachable: ") || !strings.HasSuffix(stderr, "Permission denied (publickey); if your key has a passphrase, run ssh-add\n") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	// Hosts: winch connects to the address, with the settings that the SSH
	// config has for the name.
	t.Run("address", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "byaddress", "--", "cat /etc/number")
		check(t, code, stdout, stderr, 0, "1\n", "")
	})

	// A host name that starts with - is not an option of ssh. As an option,
	// -V makes ssh print its version and exit with 0.
	t.Run("a name like an option", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "option", "--", "true")
		if code != 255 || stdout != "" || !strings.HasPrefix(stderr, "-V: unreachable: ") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	// Connection: winch's connection is its own and carries only winch's
	// command, whatever the SSH config says.
	t.Run("SSH config with a shared connection and a forwarding", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "shared", "--", "cat /etc/number")
		check(t, code, stdout, stderr, 0, "1\n", "")
	})

	// Connection: a host that accepts the connection and sends nothing is
	// unreachable. ssh gives up after its ConnectTimeout of 15 seconds.
	t.Run("a host that sends nothing", func(t *testing.T) {
		start := time.Now()
		code, stdout, stderr := winch(t, dir, "", "exec", "silent", "--", "true")
		if code != 255 || stdout != "" || !strings.HasPrefix(stderr, "silent: unreachable") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if d := time.Since(start); d < 14*time.Second || d > 25*time.Second {
			t.Errorf("winch waited %s", d)
		}
	})

	one.MustRun(t, `useradd -m -s /bin/bash nosudo
install -d -m 700 -o nosudo -g nosudo /home/nosudo/.ssh
install -m 600 -o nosudo -g nosudo /home/admin/.ssh/authorized_keys /home/nosudo/.ssh/
install -d -m 700 /root/.ssh
install -m 600 /home/admin/.ssh/authorized_keys /root/.ssh/`)

	// Connection: a login user that is not root needs sudo, and sudo must
	// not ask for a password.
	t.Run("user without sudo", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "exec", "nosudo", "--", "true")
		if code != 255 || stdout != "" || !strings.HasPrefix(stderr, "nosudo: the user nosudo cannot use sudo without a password: sudo") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		code, stdout, stderr = winch(t, dir, "", "plan", "--hosts", "nosudo")
		if code != 1 || stdout != "1 host: 0 to change, 0 unchanged, 1 failed\n" || !strings.HasPrefix(stderr, "nosudo: the user nosudo cannot use sudo") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})

	// Connection: text that the login prints before winch's command runs
	// is skipped. When winch's command does not run, the host fails, and
	// the error shows what the login printed.
	t.Run("a login that prints text", func(t *testing.T) {
		for _, print := range []string{"echo Welcome", "printf Welcome", `head -c 1000000 /dev/zero | tr "\0" x`} {
			one.MustRun(t, "cat >/root/.bashrc <<'EOF'\n"+print+"\nEOF")
			code, stdout, stderr := winch(t, dir, "", "exec", "--user", "root", "nosudo", "--", "echo ok")
			check(t, code, stdout, stderr, 0, "ok\n", "")
		}
		one.MustRun(t, "rm /root/.bashrc && chsh -s /usr/sbin/nologin nosudo")
		code, stdout, stderr := winch(t, dir, "", "exec", "nosudo", "--", "true")
		check(t, code, stdout, stderr, 255, "", "nosudo: ssh logged in, but the host did not run winch's command; it printed: This account is currently not available.\n")
		one.MustRun(t, "chsh -s /bin/bash nosudo")
	})

	// Commands: --user is the login user for all hosts. Connection: root
	// needs no sudo. Without sudo, the error for another user shows what the
	// host printed.
	t.Run("a host without sudo", func(t *testing.T) {
		one.MustRun(t, "mv /usr/bin/sudo /usr/bin/sudo.off")
		code, stdout, stderr := winch(t, dir, "", "exec", "--user", "root", "nosudo", "--", "id -un")
		check(t, code, stdout, stderr, 0, "root\n", "")
		code, _, stderr = winch(t, dir, "", "exec", "nosudo", "--", "true")
		if code != 255 || !strings.HasPrefix(stderr, "nosudo: the user nosudo cannot use sudo without a password: ") || !strings.Contains(stderr, "not found") {
			t.Errorf("got exit %d, stderr %q", code, stderr)
		}
	})
}

func TestPlanConnects(t *testing.T) {
	t.Parallel()
	vm, peer := lab.StartVM(t, "plan"), lab.StartVM(t, "peer")
	dir := project(t, "hosts: {plan: , peer: }\n", "")
	state := func(vm *vmtest.VM) string {
		return vm.MustRun(t, "ls /var/lib/winch 2>/dev/null || true")
	}
	conn, err := remote.Dial(t.Context(), remote.Target{Name: "plan", Address: "plan", Config: lab.SSHConfig()}, helpers(t), func(s string) string { return s }, func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	// Facts: each fact, compared with what the system says.
	t.Run("facts", func(t *testing.T) {
		facts, err := conn.Facts(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		got := fmt.Sprintf("%s %s %s %s\n%v\n%s\n%s\n%s\n%s\n%s\n", facts.OS.ID, facts.OS.Version, facts.OS.Codename, facts.OS.Arch,
			facts.RebootRequired, facts.SSH.Ed25519, facts.SSH.ECDSA, facts.SSH.RSA, facts.Net.IPv4, facts.Net.IPv6)
		want := vm.MustRun(t, `. /etc/os-release
echo $ID $VERSION_ID $VERSION_CODENAME $(dpkg --print-architecture)
echo false
for type in ed25519 ecdsa rsa; do
	echo $(cut -d' ' -f1,2 /etc/ssh/ssh_host_${type}_key.pub 2>/dev/null)
done
ip -4 route get 192.0.2.1 2>/dev/null | sed -n 's/.* src \([^ ]*\).*/\1/p' | grep . || echo
ip -6 route get 2001:db8::1 2>/dev/null | sed -n 's/.* src \([^ ]*\).*/\1/p' | grep . || echo`)
		if got != want {
			t.Errorf("the facts are\n%swant\n%s", got, want)
		}
		if facts.OS.ID == "" || facts.SSH.Ed25519 == "" || facts.Net.IPv4 == "" {
			t.Errorf("a fact that every VM has is empty:\n%s", got)
		}
		vm.MustRun(t, "touch /var/run/reboot-required")
		if facts, err = conn.Facts(t.Context()); err != nil || !facts.RebootRequired {
			t.Errorf("with /var/run/reboot-required: reboot_required is %v, %v", facts.RebootRequired, err)
		}
	})

	// Connection: plan and apply connect to the hosts they select, and each
	// run holds its hosts.
	t.Run("plan and apply connect", func(t *testing.T) {
		code, stdout, stderr := winch(t, dir, "", "plan", "--hosts", "plan")
		check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
		if got := state(vm) + state(peer); got != "bin\nlock\n" {
			t.Errorf("the state of the two hosts: %q", got)
		}
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, "2 hosts: 0 to change, 2 unchanged\n", "")
		if got := state(peer); got != "bin\nlock\n" {
			t.Errorf("the state of the second host: %q", got)
		}
	})

	// Connection: one run at a time per host. Failures: a failed host does
	// not stop the other hosts.
	t.Run("another run holds the host", func(t *testing.T) {
		peer.MustRun(t, "rm -r /var/lib/winch")
		if err := conn.Lock(t.Context(), "the run of a test\x1b[31m"); err != nil {
			t.Fatal(err)
		}
		code, stdout, stderr := winch(t, dir, "", "plan")
		held := regexp.MustCompile(`^plan: another winch is running on this host: the run of a test\?\[31m; if that run has ended, run sudo kill (\d+) on the host\n\n$`).FindStringSubmatch(stderr)
		if code != 1 || stdout != "2 hosts: 0 to change, 1 unchanged, 1 failed\n" || held == nil {
			t.Fatalf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if got := state(peer); got != "bin\nlock\n" {
			t.Errorf("the state of the other host: %q", got)
		}
		// Killing the helper of the other run also stops the command it runs.
		go conn.Run(t.Context(), "sleep 1234", time.Minute, strings.NewReader(""), io.Discard, io.Discard) //nolint:errcheck // the test kills the helper while this runs
		vm.MustRun(t, "until pgrep -x sleep; do sleep 0.1; done; kill "+held[1])
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, "2 hosts: 0 to change, 2 unchanged\n", "")
		if out := vm.MustRun(t, "pgrep -x sleep || echo stopped"); out != "stopped\n" {
			t.Errorf("the command still runs: %s", out)
		}
	})

	// Facts: a host whose facts cannot be read fails.
	t.Run("facts that cannot be read", func(t *testing.T) {
		vm.MustRun(t, "mv /etc/os-release /etc/os-release.off")
		code, stdout, stderr := winch(t, dir, "", "plan")
		const failed = "2 hosts: 0 to change, 1 unchanged, 1 failed\n"
		check(t, code, stdout, stderr, 1, failed, "plan: open /etc/os-release: no such file or directory\n\n")
		vm.MustRun(t, "grep -v '^ID=' /etc/os-release.off >/etc/os-release")
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 1, failed, "plan: /etc/os-release has no ID\n\n")
		vm.MustRun(t, "mv /etc/os-release.off /etc/os-release")
	})

	// Facts: when an expression reads .facts of hosts, winch reads the facts
	// of every host, but the run holds only the hosts of --hosts.
	t.Run("the facts of hosts outside --hosts", func(t *testing.T) {
		peer.MustRun(t, "rm -r /var/lib/winch")
		code, stdout, stderr := winch(t, dir, "", "plan", "--hosts", "plan")
		check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
		if got := state(peer); got != "" {
			t.Errorf("without a read of the facts of hosts, the other host has: %q", got)
		}
		dir := project(t, "hosts: {plan: , peer: , down: }\nvars:\n  peers: !expr map(hosts, .facts.net.ipv4)\n"+
			"steps:\n  - recipe: {steps: []}\n    when: !expr vars.peers[0] == \"\"\n", "Host down\n  HostName 127.0.0.1\n  Port 1\n")
		code, stdout, stderr = winch(t, dir, "", "plan", "--hosts", "plan")
		if code != 1 || stdout != "1 host: 0 to change, 0 unchanged, 1 failed\n" || !strings.HasPrefix(stderr, "plan: recipe: winch.yaml:5:10: read the facts of down: unreachable: ") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if got := state(peer); got != "bin\n" {
			t.Errorf("with a read of the facts of hosts, the other host has: %q", got)
		}
	})
}

func helpers(t *testing.T) map[string]remote.Helper {
	t.Helper()
	h, err := remote.Helpers()
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// startWinch starts winch with a command that prints "started", and waits
// for that line.
func startWinch(t *testing.T, dir, stdin string, args ...string) (*exec.Cmd, *bytes.Buffer) {
	t.Helper()
	cmd := winchCommand(t, dir, stdin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('d'); !strings.HasSuffix(line, "started") {
		t.Fatalf("the output starts with %q: %v", line, err)
	}
	return cmd, &stderr
}

// Connection: a host that stops answering is unreachable after 45 seconds.
func TestExecFrozenHost(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "frozen")
	dir := project(t, "hosts: {frozen: }\n", "")
	cmd, stderr := startWinch(t, dir, "", "exec", "frozen", "--", "echo started; sleep 1234")
	if err := vm.Freeze(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	err := cmd.Wait()
	if err := vm.Thaw(); err != nil {
		t.Fatal(err)
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); !ok || exit.ExitCode() != 255 || !strings.HasPrefix(stderr.String(), "frozen: unreachable") {
		t.Errorf("got %v, stderr %q", err, stderr.String())
	}
	if d := time.Since(start); d < 30*time.Second || d > 70*time.Second {
		t.Errorf("winch waited %s for the host", d)
	}
}
