package remote

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/helper"
)

// serve connects a Conn to a helper that runs in the test process.
func serve(t *testing.T, dir string) *Conn {
	t.Helper()
	reqR, reqW := io.Pipe()
	repR, repW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- helper.Serve(dir, reqR, repW)
		repW.Close() //nolint:errcheck // a pipe close does not fail
	}()
	c := newConn(reqW, repR, func() error { return <-done })
	t.Cleanup(c.Close)
	return c
}

func run(t *testing.T, c *Conn, script, stdin string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code, err := c.Run(script, time.Minute, strings.NewReader(stdin), &out, &errOut)
	if err != nil {
		t.Fatalf("%s: %v", script, err)
	}
	return code, out.String(), errOut.String()
}

// Modules: a command runs through sh -e, in /, with a clean environment.
func TestRun(t *testing.T) {
	t.Setenv("WINCH_TEST_LEAK", "1")
	c := serve(t, t.TempDir())
	tests := []struct {
		name, script, stdin string
		code                int
		stdout, stderr      string
	}{
		{name: "sh -e stops at the first failure", script: "echo a; false; echo b", code: 1, stdout: "a\n"},
		{name: "in /", script: "pwd", stdout: "/\n"},
		{name: "the environment", script: `echo "${WINCH_TEST_LEAK:-unset} $HOME $USER $LOGNAME $LC_ALL"; echo "$PATH" | grep -c /usr/sbin`,
			stdout: "unset /root root root C.UTF-8\n1\n"},
		{name: "stdin", script: "cat", stdin: "in\n", stdout: "in\n"},
		{name: "stdout, stderr, and the exit code", script: "echo out; echo err >&2; exit 3", code: 3, stdout: "out\n", stderr: "err\n"},
		{name: "several lines", script: "x=1\necho $x", stdout: "1\n"},
		{name: "an empty script", script: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, stdout, stderr := run(t, c, tt.script, tt.stdin)
			if code != tt.code || stdout != tt.stdout || stderr != tt.stderr {
				t.Errorf("got %d %q %q, want %d %q %q", code, stdout, stderr, tt.code, tt.stdout, tt.stderr)
			}
		})
	}
}

// Security: the script is not an argument of a process on the host.
func TestRunScriptNotInArguments(t *testing.T) {
	c := serve(t, t.TempDir())
	_, stdout, _ := run(t, c, "ps -o args= -p $$; true # MARKER", "")
	if stdout == "" || strings.Contains(stdout, "MARKER") {
		t.Errorf("the arguments of sh are %q", stdout)
	}
}

func waitGone(t *testing.T, pid string) {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(pid))
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Errorf("process %d still runs", n)
}

// Modules: a command that runs longer than its limit gets SIGTERM, with
// the processes it started, and SIGKILL 10 seconds later.
func TestRunLimit(t *testing.T) {
	t.Parallel()
	c := serve(t, t.TempDir())
	tests := []struct {
		script, stdout string
		min, max       time.Duration
	}{
		{script: `trap "echo bye; exit" TERM; sleep 60 & echo $!; wait`, stdout: "bye\n", max: 5 * time.Second},
		{script: `trap "" TERM; echo $$; sleep 60`, min: 10 * time.Second, max: 15 * time.Second},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		start := time.Now()
		_, err := c.Run(tt.script, 300*time.Millisecond, strings.NewReader(""), &out, io.Discard)
		if err == nil || err.Error() != "the command ran longer than its limit of 300ms" {
			t.Errorf("%s: got %v", tt.script, err)
		}
		if d := time.Since(start); d < tt.min || d > tt.max {
			t.Errorf("%s: Run returned after %s", tt.script, d)
		}
		pid, rest, _ := strings.Cut(out.String(), "\n")
		if rest != tt.stdout {
			t.Errorf("%s: after SIGTERM it printed %q, want %q", tt.script, rest, tt.stdout)
		}
		waitGone(t, pid)
	}

	if code, stdout, _ := run(t, c, "echo next", ""); code != 0 || stdout != "next\n" {
		t.Errorf("the next command: got %d %q", code, stdout)
	}
}

// Modules: a command has ended when its shell has ended. A process that it
// left running goes on, and winch waits at most 10 seconds for its output.
func TestRunLeavesProcess(t *testing.T) {
	t.Parallel()
	c := serve(t, t.TempDir())
	tests := []struct {
		script   string
		min, max time.Duration
	}{
		{script: "sleep 30 >/dev/null 2>&1 & echo $!", max: 5 * time.Second},
		{script: "sleep 30 & echo $!", min: 9 * time.Second, max: 15 * time.Second},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		start := time.Now()
		code, err := c.Run(tt.script, 300*time.Millisecond, strings.NewReader(""), &out, io.Discard)
		if code != 0 || err != nil {
			t.Errorf("%s: got %d, %v", tt.script, code, err)
		}
		if d := time.Since(start); d < tt.min || d > tt.max {
			t.Errorf("%s: Run returned after %s", tt.script, d)
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(out.String()))
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Errorf("%s: the process that it left does not run: %v", tt.script, err)
		}
	}
}

// Modules: SIGKILL comes only to the processes that still run 10 seconds
// after SIGTERM. A process whose output goes elsewhere has that time too.
func TestRunLimitCleanup(t *testing.T) {
	c := serve(t, t.TempDir())
	file := filepath.Join(t.TempDir(), "clean")
	script := `(trap "sleep 1; echo clean >` + file + `; exit" TERM; sleep 60 & wait) >/dev/null 2>&1 &
wait`
	_, err := c.Run(script, 300*time.Millisecond, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || err.Error() != "the command ran longer than its limit of 300ms" {
		t.Errorf("got %v", err)
	}
	if text, _ := os.ReadFile(file); string(text) != "clean\n" {
		t.Errorf("the process did not end its cleanup: the file has %q", text)
	}
}

// link returns a pipe that delays every write by d, as a network does.
func link(d time.Duration) (io.Reader, io.WriteCloser) {
	r, w := io.Pipe()
	l := &delayed{d: d, writes: make(chan func(), 1<<10)}
	go func() {
		for write := range l.writes {
			write()
		}
		w.Close() //nolint:errcheck // a pipe close does not fail
	}()
	l.w = w
	return r, l
}

type delayed struct {
	d      time.Duration
	w      io.Writer
	writes chan func()
}

func (l *delayed) Write(p []byte) (int, error) {
	at, b := time.Now().Add(l.d), bytes.Clone(p)
	l.writes <- func() {
		time.Sleep(time.Until(at))
		l.w.Write(b) //nolint:errcheck // a pipe
	}
	return len(p), nil
}

func (l *delayed) Close() error {
	close(l.writes)
	return nil
}

// Modules: winch does not wait for an Ack after each stdin chunk. With
// one round trip per chunk, these 4 MB take 6 seconds.
func TestRunStdinSpeed(t *testing.T) {
	reqR, reqW := link(25 * time.Millisecond)
	repR, repW := link(25 * time.Millisecond)
	done := make(chan error, 1)
	dir := t.TempDir()
	go func() {
		done <- helper.Serve(dir, reqR, repW)
		repW.Close() //nolint:errcheck // a pipe close does not fail
	}()
	c := newConn(reqW, repR, func() error { return <-done })
	t.Cleanup(c.Close)
	var out bytes.Buffer
	start := time.Now()
	code, err := c.Run("wc -c", time.Minute, io.LimitReader(&endless{}, 4<<20), &out, io.Discard)
	if err != nil || code != 0 || strings.TrimSpace(out.String()) != "4194304" {
		t.Fatalf("got %d, %v, %q", code, err, out.String())
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("4 MB of stdin took %v", took.Round(time.Millisecond))
	}
}

type endless struct{ read atomic.Int64 }

func (e *endless) Read(p []byte) (int, error) {
	e.read.Add(int64(len(p)))
	return len(p), nil
}

// Modules: a command that does not read its stdin stops when the
// connection ends, and the helper does not keep the unread stdin.
func TestRunUnreadStdin(t *testing.T) {
	c := serve(t, t.TempDir())
	var stdin endless
	pr, pw := io.Pipe()
	go c.Run("echo $$; sleep 60", time.Minute, &stdin, pw, io.Discard) //nolint:errcheck // the connection ends under it
	pid, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, pr) //nolint:errcheck // a pipe
	time.Sleep(500 * time.Millisecond)
	go c.Close()
	waitGone(t, pid)
	if n := stdin.read.Load(); n > 2<<20 {
		t.Errorf("winch read %d bytes of stdin that the command did not read", n)
	}
}

// A command that a signal ended fails with a message of winch.
func TestRunSignal(t *testing.T) {
	c := serve(t, t.TempDir())
	_, err := c.Run("kill -9 $$", time.Minute, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || err.Error() != "the command was killed by signal 9" {
		t.Errorf("got %v", err)
	}
}

// A command does not outlive its connection.
func TestRunConnectionEnds(t *testing.T) {
	c := serve(t, t.TempDir())
	pr, pw := io.Pipe()
	go c.Run("sleep 60 & echo $!; wait", time.Minute, strings.NewReader(""), pw, io.Discard) //nolint:errcheck // the connection ends under it
	buf := make([]byte, 32)
	n, err := pr.Read(buf)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	waitGone(t, string(buf[:n]))
}

// A command that ends before its stdin does not wait for the stdin.
func TestRunOpenStdin(t *testing.T) {
	c := serve(t, t.TempDir())
	pr, pw := io.Pipe()
	defer pw.Close() //nolint:errcheck // a pipe close does not fail
	var out bytes.Buffer
	code, err := c.Run("echo done", time.Minute, pr, &out, io.Discard)
	if err != nil || code != 0 || out.String() != "done\n" {
		t.Errorf("got %d %v %q", code, err, out.String())
	}
}

// Connection: one run at a time per host. The error names the run that
// holds the host, the process of its helper, and the command that ends it.
func TestLock(t *testing.T) {
	dir := t.TempDir()
	first := serve(t, dir)
	if err := first.Lock("winch apply by alice"); err != nil {
		t.Fatal(err)
	}
	second := serve(t, dir)
	err := second.Lock("winch plan by bob")
	want := fmt.Sprintf("another run holds the host: winch apply by alice (helper process %[1]d); if that run is gone, end it with sudo kill %[1]d on the host", os.Getpid())
	if err == nil || err.Error() != want {
		t.Errorf("the second run: got %v, want %s", err, want)
	}
	first.Close()
	if err := serve(t, dir).Lock("winch plan by bob"); err != nil {
		t.Errorf("after the first run ended: %v", err)
	}
	// Security: winch's files are readable by root only.
	info, err := os.Stat(filepath.Join(dir, "lock"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("the mode of the lock is %o", info.Mode().Perm())
	}
}

// Hosts: ssh connects to the address as it is written, also with a % in it.
func TestAddressWithPercent(t *testing.T) {
	args := append([]string{"-G"}, sshArgs(Target{Name: "web1", Address: "a%b.example"}, "true")...)
	out, err := exec.Command("ssh", args...).CombinedOutput()
	if err != nil || !strings.Contains(string(out), "\nhostname a%b.example\n") {
		t.Errorf("ssh -G: %v\n%s", err, out)
	}
}

// Connection: when the helper ends, the command that it runs stops before
// the next run can take the host.
func TestLockOutlivesCommand(t *testing.T) {
	dir := t.TempDir()
	first := serve(t, dir)
	if err := first.Lock("first"); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	go first.Run(`trap "sleep 1; exit" TERM; echo $$; sleep 60 & wait`, time.Minute, strings.NewReader(""), pw, io.Discard) //nolint:errcheck // the connection ends under it
	pid, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, pr) //nolint:errcheck // a pipe
	go first.Close()
	for serve(t, dir).Lock("second") != nil {
		time.Sleep(10 * time.Millisecond)
	}
	if n, _ := strconv.Atoi(strings.TrimSpace(pid)); !errors.Is(syscall.Kill(n, 0), syscall.ESRCH) {
		t.Errorf("the second run has the host, and the command of the first still runs")
	}
}

// Connection: of two runs that start together, one fails and names the
// other.
func TestLockRace(t *testing.T) {
	for range 300 {
		dir := t.TempDir()
		errs := make(chan error)
		for _, name := range []string{"a", "b"} {
			c := serve(t, dir)
			go func() { errs <- c.Lock(name) }()
		}
		first, second := <-errs, <-errs
		if first == nil {
			first = second
		}
		if first == nil || !strings.Contains(first.Error(), "the host: a (helper") && !strings.Contains(first.Error(), "the host: b (helper") {
			t.Fatalf("got %v, %v", first, second)
		}
	}
}
