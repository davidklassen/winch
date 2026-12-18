package integration

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/vmtest"
)

// spec: CLI (winch exec); CLI/JSON output; CLI/Exit codes; Modules (the command environment)
func TestExec(t *testing.T) {
	t.Parallel()
	vms := []*vmtest.VM{lab.StartVM(t, "exec-a"), lab.StartVM(t, "exec-b")}
	vms[0].MustRun(t, "echo a > /root/name")
	vms[1].MustRun(t, "echo b > /root/name")
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: demo\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  exec-a: {}\n  exec-b: {}\n",
	})

	t.Run("equal output shares a block", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "all", "--", "echo", "same")
		if r.Code != 0 || r.Stdout != "exec-a, exec-b (2 hosts)\n  same\n\n" {
			t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
		}
	})

	t.Run("other output shows a block per host", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "all", "--", "cat /root/name")
		if r.Code != 0 || r.Stdout != "exec-a\n  a\n\nexec-b\n  b\n\n" {
			t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
		}
	})

	t.Run("a non-zero exit shows its status and exits 1", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "all", "--", "grep -q a /root/name || exit 3")
		if r.Code != 1 || r.Stdout != "exec-a\n\nexec-b\n  exit status 3\n\n" {
			t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
		}
	})

	t.Run("the command runs as every host command runs", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "exec-a", "--", `pwd; id -u; echo "$HOME $LC_ALL $PATH"; umask; cat`)
		want := "/\n0\n/root C.UTF-8 /usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n0022\n"
		if r.Code != 0 || r.Stdout != want {
			t.Errorf("exit %d, stdout %q, want %q", r.Code, r.Stdout, want)
		}
	})

	t.Run("--json gives one exec event per host", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "all", "--json", "--", "cat /root/name; exit 2")
		var types []string
		outputs := map[string]string{}
		for line := range strings.Lines(r.Stdout) {
			var ev struct {
				Type     string `json:"type"`
				Host     string `json:"host"`
				Output   string `json:"output"`
				ExitCode *int   `json:"exit_code"`
			}
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				t.Fatalf("line %q: %v", line, err)
			}
			types = append(types, ev.Type)
			if ev.Type == "exec" && ev.ExitCode != nil && *ev.ExitCode == 2 {
				outputs[ev.Host] = ev.Output
			}
		}
		if r.Code != 1 || strings.Join(types, " ") != "version exec exec summary" || outputs["exec-a"] != "a\n" || outputs["exec-b"] != "b\n" {
			t.Errorf("exit %d, events %q, outputs %q", r.Code, types, outputs)
		}
	})

	t.Run("--timeout stops the command at its limit", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "exec-a", "--timeout", "1", "--", "echo started; sleep 30")
		if r.Code != 1 || r.Stdout != "started\n" || !strings.Contains(r.Stderr, "stopped after 1s; set --timeout for a longer limit\n") {
			t.Errorf("exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
		r = lab.Winch(t, dir, "exec", "all", "--timeout", "1", "--", "echo started; sleep 30")
		if r.Code != 1 || r.Stdout != "" || strings.Count(r.Stderr, "stopped after 1s; set --timeout for a longer limit: started") != 2 {
			t.Errorf("two hosts: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
	})

	t.Run("one host gives the bytes of the command", func(t *testing.T) {
		// Without ":", no bytes look like a password in a URL to the secret filter.
		hash := strings.Fields(vms[0].MustRun(t, "tr -d : < /dev/urandom | head -c 2097152 > /root/blob; sha256sum /root/blob"))[0]
		r := lab.Winch(t, dir, "exec", "exec-a", "--", "cat /root/blob; echo warn >&2")
		if got := fmt.Sprintf("%x", sha256.Sum256([]byte(r.Stdout))); r.Code != 0 || got != hash || !strings.HasSuffix(r.Stderr, "warn\n") {
			t.Errorf("exit %d, stdout has %d bytes with the hash %s, want %s; stderr %q", r.Code, len(r.Stdout), got, hash, r.Stderr)
		}
	})

	t.Run("one host reads a script on stdin", func(t *testing.T) {
		script := "echo from-script\ncat /root/name\necho warn >&2\nexit 4\n"
		r := lab.WinchStdin(t, dir, strings.NewReader(script), "exec", "exec-b", "--", "sh")
		if r.Code != 1 || r.Stdout != "from-script\nb\n" || !strings.HasSuffix(r.Stderr, "warn\nexit status 4\n") {
			t.Errorf("exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
	})

	t.Run("one host reads 1 MiB of stdin and gives it back", func(t *testing.T) {
		in := strings.Repeat("0123456789abcde\n", 1<<16)
		r := lab.WinchStdin(t, dir, strings.NewReader(in), "exec", "exec-a", "--", "cat")
		if r.Code != 0 || r.Stdout != in {
			t.Errorf("exit %d, stdout has %d bytes, want the %d bytes of stdin; stderr %q", r.Code, len(r.Stdout), len(in), r.Stderr)
		}
	})

	t.Run("each host reads all of stdin", func(t *testing.T) {
		in := strings.Repeat("0123456789abcde\n", 1<<16)
		r := lab.WinchStdin(t, dir, strings.NewReader(in), "exec", "all", "--", "sha256sum; cat /root/name")
		sum := fmt.Sprintf("%x  -", sha256.Sum256([]byte(in)))
		if want := "exec-a\n  " + sum + "\n  a\n\nexec-b\n  " + sum + "\n  b\n\n"; r.Code != 0 || r.Stdout != want {
			t.Errorf("exit %d, stdout %q, want %q", r.Code, r.Stdout, want)
		}
	})

	t.Run("only a pipe or a file on stdin reaches the command", func(t *testing.T) {
		null, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		defer null.Close()
		path := t.TempDir() + "/in"
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		for _, tt := range []struct {
			name string
			in   io.Reader
			want string
		}{
			{"/dev/null", null, "character special file\n"},
			{"a pipe", strings.NewReader("data"), "fifo\n"},
			{"a regular file", file, "fifo\n"},
		} {
			r := lab.WinchStdin(t, dir, tt.in, "exec", "exec-a", "--", "stat -L -c %F /dev/stdin")
			if r.Code != 0 || r.Stdout != tt.want {
				t.Errorf("%s: exit %d, stdout %q, want %q; stderr %q", tt.name, r.Code, r.Stdout, tt.want, r.Stderr)
			}
		}
	})

	t.Run("a command that reads nothing ends while stdin stays open", func(t *testing.T) {
		in, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		defer w.Close()
		for _, pattern := range []string{"exec-a", "all"} {
			began := time.Now()
			r := lab.WinchStdin(t, dir, in, "exec", pattern, "--", "echo up")
			if r.Code != 0 || !strings.Contains(r.Stdout, "up\n") || time.Since(began) > 30*time.Second {
				t.Errorf("%s: exit %d after %s, stdout %q, stderr %q", pattern, r.Code, time.Since(began), r.Stdout, r.Stderr)
			}
		}
	})
}

// spec: CLI (winch exec); Modules (time limit)
func TestExecInterrupt(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "exec-int")
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: demo\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  exec-int: {}\n",
	})
	// start runs command with winch exec and waits until the command creates
	// /root/started.
	start := func(t *testing.T, command string) *winchProcess {
		t.Helper()
		vm.MustRun(t, "rm -f /root/started")
		w := startWinch(t, dir, "exec", "all", "--", command)
		vm.MustRun(t, "timeout 60 sh -c 'until [ -e /root/started ]; do sleep 0.2; done'")
		return w
	}
	freed := func(t *testing.T) {
		t.Helper()
		if r := lab.Winch(t, dir, "exec", "all", "--", "true"); r.Code != 0 {
			t.Errorf("the next exec: exit %d, stderr %q", r.Code, r.Stderr)
		}
	}

	t.Run("Ctrl-C sends SIGINT and frees the lock", func(t *testing.T) {
		w := start(t, "touch /root/started; sleep 300")
		began := time.Now()
		w.signal(t, syscall.SIGINT)
		code := w.wait(t)
		if took := time.Since(began); took > 5*time.Second {
			t.Errorf("winch ended after %s", took)
		}
		if out := w.cmd.Stdout.(*bytes.Buffer).String(); code != 1 || out != "" || !strings.HasSuffix(w.stderr.String(), "killed by signal 2\n") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, w.stderr.String())
		}
		freed(t)
	})

	t.Run("a command that ignores SIGINT gets SIGKILL after 10 seconds", func(t *testing.T) {
		w := start(t, "trap '' INT; touch /root/started; sleep 300")
		began := time.Now()
		w.signal(t, syscall.SIGINT)
		code := w.wait(t)
		if took := time.Since(began); took < 10*time.Second || took > 20*time.Second {
			t.Errorf("winch ended after %s, want 10s", took)
		}
		if out := w.cmd.Stdout.(*bytes.Buffer).String(); code != 1 || out != "" || !strings.HasSuffix(w.stderr.String(), "killed by signal 9\n") {
			t.Errorf("exit %d, stdout %q, stderr %q", code, out, w.stderr.String())
		}
		freed(t)
	})

	t.Run("a broken session stops the command", func(t *testing.T) {
		w := start(t, "touch /root/started; sleep 300")
		if err := syscall.Kill(-w.cmd.Process.Pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		<-w.done
		vm.MustRun(t, "timeout 10 sh -c 'while pgrep -x sleep >/dev/null || pgrep -f ^/var/lib/winch/bin/ >/dev/null; do sleep 0.2; done'")
		freed(t)
	})
}
