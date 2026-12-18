package integration

import (
	"bytes"
	"encoding/json"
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
		want := "exec-a\n  /\n  0\n  /root C.UTF-8 /usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin\n  0022\n\n"
		if r.Code != 0 || r.Stdout != want {
			t.Errorf("exit %d, stdout %q, want %q", r.Code, r.Stdout, want)
		}
	})

	t.Run("--raw prints the bytes of the command", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "--raw", "exec-a", "--", `printf 'a\tb\033[1m\r\n\001end'; exit 3`)
		if r.Code != 1 || r.Stdout != "a\tb\x1b[1m\r\n\x01end" {
			t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
		}
	})

	t.Run("--raw with two hosts fails", func(t *testing.T) {
		r := lab.Winch(t, dir, "exec", "--raw", "all", "--", "touch /root/raw")
		if r.Code != 3 || r.Stdout != "" || !strings.Contains(r.Stderr, `the host pattern "all" matches 2 hosts`) {
			t.Errorf("exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
		vms[0].MustRun(t, "test ! -e /root/raw")
	})

	t.Run("stdin reaches the command on each host", func(t *testing.T) {
		r := lab.WinchStdin(t, dir, "one\ntwo\n", "exec", "all", "--", "cat - /root/name")
		if r.Code != 0 || r.Stdout != "exec-a\n  one\n  two\n  a\n\nexec-b\n  one\n  two\n  b\n\n" {
			t.Errorf("exit %d, stdout %q", r.Code, r.Stdout)
		}
	})

	t.Run("a terminal as stdin gives /dev/null", func(t *testing.T) {
		r := lab.WinchTerminal(t, dir, []string{"NO_COLOR=1"}, "exec", "exec-a", "--", "cat; echo end")
		if r.Code != 0 || !strings.Contains(r.Stdout, "exec-a\n  end\n") {
			t.Errorf("exit %d, output %q", r.Code, r.Stdout)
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
		if r.Code != 1 || r.Stdout != "" || !strings.Contains(r.Stderr, "stopped after 1s; set --timeout for a longer limit: started") {
			t.Errorf("exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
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
		if out := w.cmd.Stdout.(*bytes.Buffer).String(); code != 1 || out != "exec-int\n  killed by signal 2\n\n" {
			t.Errorf("exit %d, stdout %q", code, out)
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
		if out := w.cmd.Stdout.(*bytes.Buffer).String(); code != 1 || out != "exec-int\n  killed by signal 9\n\n" {
			t.Errorf("exit %d, stdout %q", code, out)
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
