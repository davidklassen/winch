package remote

import (
	"bufio"
	"bytes"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/helper"
)

// grace is the time between SIGTERM and SIGKILL in the tests. The helper
// on a host has 10 seconds.
const grace = 2 * time.Second

// noHide passes the text of an error as it is.
func noHide(s string) string { return s }

// serve connects a Conn to a helper that runs in the test process.
func serve(t *testing.T, dir string) *Conn {
	t.Helper()
	reqR, reqW := io.Pipe()
	repR, repW := io.Pipe()
	done := make(chan error, 1)
	go func() {
		done <- helper.Serve(dir, grace, reqR, repW)
		repW.Close() //nolint:errcheck // a pipe close does not fail
	}()
	c := newConn(reqW, repR, noHide, func() error { return <-done })
	t.Cleanup(c.Close)
	return c
}

func run(t *testing.T, c *Conn, script, stdin string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code, err := c.Run(t.Context(), script, time.Minute, strings.NewReader(stdin), &out, &errOut)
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
// its process group, and SIGKILL after the time of grace.
func TestRunLimit(t *testing.T) {
	t.Parallel()
	c := serve(t, t.TempDir())
	tests := []struct {
		script, stdout string
		min, max       time.Duration
	}{
		{script: `trap "echo bye; exit" TERM; sleep 60 & echo $!; wait`, stdout: "bye\n", max: 5 * time.Second},
		{script: `trap "" TERM; echo $$; sleep 60`, min: grace, max: grace + 5*time.Second},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		start := time.Now()
		_, err := c.Run(t.Context(), tt.script, 300*time.Millisecond, strings.NewReader(""), &out, io.Discard)
		if !errors.Is(err, helper.ErrLimit) {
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
// left running goes on, and winch waits at most the time of grace for its
// output.
func TestRunLeavesProcess(t *testing.T) {
	t.Parallel()
	c := serve(t, t.TempDir())
	tests := []struct {
		script   string
		min, max time.Duration
	}{
		{script: "sleep 30 >/dev/null 2>&1 & echo $!", max: 5 * time.Second},
		{script: "sleep 30 & echo $!", min: grace - time.Second/10, max: grace + 5*time.Second},
	}
	for _, tt := range tests {
		var out bytes.Buffer
		start := time.Now()
		code, err := c.Run(t.Context(), tt.script, 300*time.Millisecond, strings.NewReader(""), &out, io.Discard)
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

// Modules: SIGKILL comes only to the processes of the group that still run
// after the time of grace. A process whose output goes elsewhere has that
// time too.
func TestRunLimitCleanup(t *testing.T) {
	c := serve(t, t.TempDir())
	file := filepath.Join(t.TempDir(), "clean")
	script := `(trap "sleep 1; echo clean >` + file + `; exit" TERM; sleep 60 & wait) >/dev/null 2>&1 &
wait`
	_, err := c.Run(t.Context(), script, 300*time.Millisecond, strings.NewReader(""), io.Discard, io.Discard)
	if !errors.Is(err, helper.ErrLimit) {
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
		done <- helper.Serve(dir, grace, reqR, repW)
		repW.Close() //nolint:errcheck // a pipe close does not fail
	}()
	c := newConn(reqW, repR, noHide, func() error { return <-done })
	t.Cleanup(c.Close)
	var out bytes.Buffer
	start := time.Now()
	code, err := c.Run(t.Context(), "wc -c", time.Minute, io.LimitReader(&endless{}, 4<<20), &out, io.Discard)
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
	go c.Run(t.Context(), "echo $$; sleep 60", time.Minute, &stdin, pw, io.Discard) //nolint:errcheck // the connection ends under it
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
	_, err := c.Run(t.Context(), "kill -9 $$", time.Minute, strings.NewReader(""), io.Discard, io.Discard)
	if err == nil || err.Error() != "the command was killed by signal 9" {
		t.Errorf("got %v", err)
	}
}

// A command does not outlive its connection.
func TestRunConnectionEnds(t *testing.T) {
	c := serve(t, t.TempDir())
	pr, pw := io.Pipe()
	go c.Run(t.Context(), "sleep 60 & echo $!; wait", time.Minute, strings.NewReader(""), pw, io.Discard) //nolint:errcheck // the connection ends under it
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
	code, err := c.Run(t.Context(), "echo done", time.Minute, pr, &out, io.Discard)
	if err != nil || code != 0 || out.String() != "done\n" {
		t.Errorf("got %d %v %q", code, err, out.String())
	}
}

// Connection: one run at a time per host. The error names the run that
// holds the host, the process of its helper, and the command that ends it.
func TestLock(t *testing.T) {
	dir := t.TempDir()
	first := serve(t, dir)
	if err := first.Lock(t.Context(), "winch apply by alice"); err != nil {
		t.Fatal(err)
	}
	second := serve(t, dir)
	err := second.Lock(t.Context(), "winch plan by bob")
	want := fmt.Sprintf("winch apply by alice is running on this host; if it is gone, run sudo kill %d on the host", os.Getpid())
	if err == nil || err.Error() != want {
		t.Errorf("the second run: got %v, want %s", err, want)
	}
	first.Close()
	if err := serve(t, dir).Lock(t.Context(), "winch plan by bob"); err != nil {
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
	if err := first.Lock(t.Context(), "first"); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	go first.Run(t.Context(), `trap "sleep 1; exit" TERM; echo $$; sleep 60 & wait`, time.Minute, strings.NewReader(""), pw, io.Discard) //nolint:errcheck // the connection ends under it
	pid, err := bufio.NewReader(pr).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	go io.Copy(io.Discard, pr) //nolint:errcheck // a pipe
	go first.Close()
	for serve(t, dir).Lock(t.Context(), "second") != nil {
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
			go func() { errs <- c.Lock(t.Context(), name) }()
		}
		first, second := <-errs, <-errs
		if first == nil {
			first = second
		}
		if first == nil || !strings.HasPrefix(first.Error(), "a is running on this host") && !strings.HasPrefix(first.Error(), "b is running on this host") {
			t.Fatalf("got %v, %v", first, second)
		}
	}
}

// Modules, file: the helper describes a path, reads a file, writes one
// with its mode and its missing parent directories, and removes one.
func TestFiles(t *testing.T) {
	c := serve(t, t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "a", "b", "motd")

	info, err := c.Stat(t.Context(), path)
	if err != nil || info.Kind != "" {
		t.Errorf("a missing path: got %+v, %v", info, err)
	}
	if _, err := c.Write(t.Context(), helper.File{Path: path, Content: []byte("hello\n"), Mode: "0640"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	info, err = c.Stat(t.Context(), path)
	if err != nil || info.Kind != "file" || info.Mode != "0640" || info.UID != os.Getuid() {
		t.Errorf("the new file: got %+v, %v", info, err)
	}
	if parent, err := os.Stat(filepath.Dir(path)); err != nil || parent.Mode().Perm() != 0o755 {
		t.Errorf("the parent directory: got %v, %v", parent, err)
	}
	if got, err := c.Read(t.Context(), path); err != nil || string(got) != "hello\n" {
		t.Errorf("read: got %q, %v", got, err)
	}
	if info, err := c.Stat(t.Context(), dir); err != nil || info.Kind != "directory" {
		t.Errorf("a directory: got %+v, %v", info, err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if info, err := c.Stat(t.Context(), link); err != nil || info.Kind != "link" {
		t.Errorf("a link: got %+v, %v", info, err)
	}

	// Without content, only the mode that the step gives changes.
	if _, err := c.Write(t.Context(), helper.File{Path: path, Attrs: true, Mode: "0600"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	info, _ = c.Stat(t.Context(), path)
	if got, _ := c.Read(t.Context(), path); info.Mode != "0600" || string(got) != "hello\n" {
		t.Errorf("after a change of the mode: got %+v, %q", info, got)
	}
	if _, err := c.Write(t.Context(), helper.File{Path: path, Attrs: true, Owner: "no-such-user"}, io.Discard); !errors.Is(err, helper.ErrNoUser) {
		t.Errorf("an unknown owner: got %v", err)
	}
	if _, err := c.Write(t.Context(), helper.File{Path: path, Attrs: true, Group: "no-such-group"}, io.Discard); !errors.Is(err, helper.ErrNoGroup) {
		t.Errorf("an unknown group: got %v", err)
	}

	// No error names a path: the path can hold a secret.
	_, err = c.Write(t.Context(), helper.File{Path: filepath.Join(path, "x"), Content: []byte("x")}, io.Discard)
	if err == nil || err.Error() != "not a directory" {
		t.Errorf("a write under a file: got %v", err)
	}

	if err := c.Remove(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	if info, err := c.Stat(t.Context(), path); err != nil || info.Kind != "" {
		t.Errorf("after remove: got %+v, %v", info, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(path)); len(left) != 0 {
		t.Errorf("files are left: %v", left)
	}
}

// Modules, file: validate runs with the new file in place. When it fails,
// the old file is back.
func TestWriteValidate(t *testing.T) {
	c := serve(t, t.TempDir())
	dir := t.TempDir()
	path := filepath.Join(dir, "conf")
	write := func(content, validate string) (int, string, error) {
		var out bytes.Buffer
		code, err := c.Write(t.Context(), helper.File{Path: path, Content: []byte(content), Mode: "0644",
			Validate: validate, Limit: time.Minute}, &out)
		return code, out.String(), err
	}
	read := func() string {
		data, err := os.ReadFile(path)
		if errors.Is(err, os.ErrNotExist) {
			return "(no file)"
		}
		return string(data)
	}

	code, out, err := write("one\n", "cat "+path+"; exit 3")
	if err != nil || code != 3 || out != "one\n" || read() != "(no file)" {
		t.Errorf("a new file that fails: got %d %q %v, the file is %q", code, out, err, read())
	}
	// An error of the write is not an error of validate.
	_, err = c.Write(t.Context(), helper.File{Path: path, Owner: "no-such-user", Validate: "true", Limit: time.Minute}, io.Discard)
	if _, validate := errors.AsType[*helper.ValidateError](err); !errors.Is(err, helper.ErrNoUser) || validate {
		t.Errorf("an unknown owner: got %v, of validate: %v", err, validate)
	}
	code, out, err = write("one\n", "grep -q one "+path)
	if err != nil || code != 0 || out != "" || read() != "one\n" {
		t.Errorf("a new file that passes: got %d %q %v, the file is %q", code, out, err, read())
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, err = write("two\n", "grep -q one "+path)
	if info, _ := os.Stat(path); err != nil || code != 1 || read() != "one\n" || info.Mode().Perm() != 0o600 {
		t.Errorf("a change that fails: got %d %v, the file is %q", code, err, read())
	}
	code, _, err = write("two\n", "grep -q two "+path)
	if err != nil || code != 0 || read() != "two\n" {
		t.Errorf("a change that passes: got %d %v, the file is %q", code, err, read())
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("files are left: %v", left)
	}
	// A command that the limit stops fails too.
	var out2 bytes.Buffer
	_, err = c.Write(t.Context(), helper.File{Path: path, Content: []byte("three\n"), Mode: "0644", Validate: "sleep 30", Limit: 100 * time.Millisecond}, &out2)
	if _, validate := errors.AsType[*helper.ValidateError](err); !errors.Is(err, helper.ErrLimit) || !validate || read() != "two\n" {
		t.Errorf("a command that runs too long: got %v, of validate: %v, the file is %q", err, validate, read())
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Errorf("files are left: %v", left)
	}
}

// file: with validate, the path holds the old file or the new one at
// every moment.
func TestWriteValidateKeepsPath(t *testing.T) {
	c := serve(t, t.TempDir())
	path := filepath.Join(t.TempDir(), "conf")
	if err := os.WriteFile(path, []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	missing := make(chan bool)
	go func() {
		for {
			select {
			case <-stop:
				missing <- false
				return
			default:
			}
			if _, err := os.Stat(path); err != nil {
				missing <- true
				return
			}
		}
	}()
	for i := range 300 {
		validate := "true"
		if i%2 == 1 {
			validate = "false"
		}
		if _, err := c.Write(t.Context(), helper.File{Path: path, Content: []byte("new\n"), Mode: "0644", Validate: validate, Limit: time.Minute}, io.Discard); err != nil {
			t.Fatal(err)
		}
	}
	close(stop)
	if <-missing {
		t.Error("the path held no file at some moment")
	}
}

// file: when validate fails for a new file, the file is gone, and a
// directory that the step created stays.
func TestWriteValidateKeepsDirs(t *testing.T) {
	c := serve(t, t.TempDir())
	dir := t.TempDir()
	code, err := c.Write(t.Context(), helper.File{Path: filepath.Join(dir, "a", "b", "conf"), Content: []byte("x"), Mode: "0644", Validate: "false", Limit: time.Minute}, io.Discard)
	if err != nil || code != 1 {
		t.Fatalf("got %d %v", code, err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, "a", "b")); left == nil || len(left) != 0 {
		t.Errorf("left in the new directory: %v", left)
	}
}

// file: a request for the attributes creates no directory.
func TestAttrsCreateNoDir(t *testing.T) {
	c := serve(t, t.TempDir())
	dir := t.TempDir()
	// A change of the directory shows a directory that was there for a
	// moment.
	before, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Write(t.Context(), helper.File{Path: filepath.Join(dir, "a", "b", "conf"), Attrs: true, Mode: "0600"}, io.Discard)
	if err == nil || err.Error() != "no such file or directory" {
		t.Errorf("got %v", err)
	}
	after, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 || !after.ModTime().Equal(before.ModTime()) {
		t.Errorf("the directory changed: %v, %v then %v", left, before.ModTime(), after.ModTime())
	}
}

// file: new directories belong to the user of the helper, with its group
// and the mode 0755, also below a directory that gives its group to what
// is created in it. Security: the directories of a private file have the
// mode 0700.
func TestNewDirs(t *testing.T) {
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	other := slices.IndexFunc(groups, func(g int) bool { return g != os.Getegid() })
	if other < 0 {
		t.Skip("the test needs a user with two groups")
	}
	c := serve(t, t.TempDir())
	dir := t.TempDir()
	if err := os.Chown(dir, -1, groups[other]); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o775|os.ModeSetgid); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		file helper.File
		mode os.FileMode
	}{
		{helper.File{Path: filepath.Join(dir, "a", "b", "conf"), Content: []byte("x"), Mode: "0644"}, 0o755},
		{helper.File{Path: filepath.Join(dir, "v", "w", "conf"), Content: []byte("x"), Mode: "0644", Validate: "true", Limit: time.Minute}, 0o755},
		{helper.File{Path: filepath.Join(dir, "p", "q", "conf"), Content: []byte("x"), Mode: "0600", Private: true}, 0o700},
	} {
		if _, err := c.Write(t.Context(), tt.file, io.Discard); err != nil {
			t.Fatal(err)
		}
		for d := filepath.Dir(tt.file.Path); d != dir; d = filepath.Dir(d) {
			fi, err := os.Stat(d)
			if err != nil {
				t.Fatal(err)
			}
			st := fi.Sys().(*syscall.Stat_t)
			if int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() || fi.Mode() != os.ModeDir|tt.mode {
				t.Errorf("%s: owner %d, group %d, mode %v; want %d, %d, %v", d, st.Uid, st.Gid, fi.Mode(), os.Geteuid(), os.Getegid(), os.ModeDir|tt.mode)
			}
		}
	}
}

// file: a step without a mode keeps the mode of the file, also the
// setuid bit, which a change of the owner clears.
func TestAttrsKeepMode(t *testing.T) {
	c := serve(t, t.TempDir())
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o755|os.ModeSetuid); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Write(t.Context(), helper.File{Path: path, Attrs: true, Owner: strconv.Itoa(os.Getuid())}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if info, err := c.Stat(t.Context(), path); err != nil || info.Mode != "4755" {
		t.Errorf("got %+v, %v", info, err)
	}
}

// Security: winch does not follow a symbolic link in a directory that a
// user other than root owns. The directories of the test belong to such
// a user.
func TestLinkInUserDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("the test needs a user other than root")
	}
	c := serve(t, t.TempDir())
	dir, target := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(target, "passwd"), []byte("root\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "conf")); err != nil {
		t.Fatal(err)
	}
	const want = "the path goes through a symbolic link that a user other than root can change"
	bad := func(what string, err error) {
		t.Helper()
		if err == nil || err.Error() != want {
			t.Errorf("%s: got %v", what, err)
		}
	}
	for _, path := range []string{filepath.Join(dir, "conf", "passwd"), filepath.Join(dir, "conf", "new", "deep", "passwd"), filepath.Join(dir, "conf", "sub", "..", "passwd")} {
		_, err := c.Stat(t.Context(), path)
		bad("stat", err)
		_, err = c.Read(t.Context(), path)
		bad("read", err)
		_, err = c.Write(t.Context(), helper.File{Path: path, Content: []byte("x"), Mode: "0644"}, io.Discard)
		bad("write", err)
		_, err = c.Write(t.Context(), helper.File{Path: path, Content: []byte("x"), Mode: "0644", Validate: "true", Limit: time.Minute}, io.Discard)
		bad("write with validate", err)
		_, err = c.Write(t.Context(), helper.File{Path: path, Attrs: true, Mode: "0600"}, io.Discard)
		bad("attributes", err)
		bad("remove", c.Remove(t.Context(), path))
	}
	// The directory of a command is a path that winch walks too.
	for _, d := range []string{filepath.Join(dir, "conf"), filepath.Join(dir, "conf", "."), filepath.Join(dir, "conf", "sub")} {
		_, err := c.Command(t.Context(), helper.Command{Script: "touch made", Limit: time.Minute, Dir: d}, io.Discard)
		bad("a command in "+d, err)
	}
	if left, _ := os.ReadDir(target); len(left) != 1 {
		t.Errorf("the target of the link has %v", left)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "passwd")); string(got) != "root\n" {
		t.Errorf("the file behind the link: %q", got)
	}
	if info, _ := os.Stat(filepath.Join(target, "passwd")); info.Mode().Perm() != 0o644 {
		t.Errorf("the mode of the file behind the link: %v", info.Mode())
	}

	// A link as the last part: winch reads no file through it.
	last := filepath.Join(dir, "last")
	if err := os.Symlink(filepath.Join(target, "passwd"), last); err != nil {
		t.Fatal(err)
	}
	if info, err := c.Stat(t.Context(), last); err != nil || info.Kind != "link" {
		t.Errorf("stat of a link: got %+v, %v", info, err)
	}
	if _, err := c.Read(t.Context(), last); err == nil || err.Error() != "not a file" {
		t.Errorf("read of a link: got %v", err)
	}
	if _, err := c.Write(t.Context(), helper.File{Path: last, Attrs: true, Mode: "0600"}, io.Discard); err == nil || err.Error() != "not a file" {
		t.Errorf("attributes of a link: got %v", err)
	}
	// A write puts a file in the place of the link.
	if _, err := c.Write(t.Context(), helper.File{Path: last, Content: []byte("x"), Mode: "0644"}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(target, "passwd")); string(got) != "root\n" {
		t.Errorf("the file behind the link after a write: %q", got)
	}
}

// Modules, cmd: dir runs the command in that directory.
func TestCommandDir(t *testing.T) {
	c := serve(t, t.TempDir())
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	code, err := c.Command(t.Context(), helper.Command{Script: "pwd", Limit: time.Minute, Dir: dir}, &out)
	if err != nil || code != 0 || out.String() != dir+"\n" {
		t.Errorf("got %d %q %v", code, out.String(), err)
	}
	_, err = c.Command(t.Context(), helper.Command{Script: "true", Limit: time.Minute, User: "no-such-user"}, &out)
	if !errors.Is(err, helper.ErrNoUser) {
		t.Errorf("an unknown user: got %v", err)
	}
	_, err = c.Command(t.Context(), helper.Command{Script: "true", Limit: time.Minute, Dir: filepath.Join(dir, "none")}, &out)
	if !errors.Is(err, helper.ErrNoDir) {
		t.Errorf("a directory that does not exist: got %v", err)
	}
}

// Output: the output of the command of a step is its stdout and stderr
// together, in the order the command wrote them.
func TestCommandOutputOrder(t *testing.T) {
	c := serve(t, t.TempDir())
	var want strings.Builder
	for i := range 300 {
		fmt.Fprintf(&want, "out %d\nerr %d\n", i, i)
	}
	const script = "i=0; while [ $i -lt 300 ]; do echo out $i; echo err $i >&2; i=$((i+1)); done"
	var out bytes.Buffer
	code, err := c.Command(t.Context(), helper.Command{Script: script, Limit: time.Minute}, &out)
	if err != nil || code != 0 || out.String() != want.String() {
		t.Errorf("a command: got %d %v, %d bytes in another order", code, err, out.Len())
	}
	out.Reset()
	path := filepath.Join(t.TempDir(), "f")
	code, err = c.Write(t.Context(), helper.File{Path: path, Content: []byte("a"), Owner: strconv.Itoa(os.Getuid()), Group: strconv.Itoa(os.Getgid()), Mode: "0644", Validate: script, Limit: time.Minute}, &out)
	if err != nil || code != 0 || out.String() != want.String() {
		t.Errorf("validate: got %d %v, %d bytes in another order", code, err, out.Len())
	}
}

// Failures: after the connection to a host has ended, Lost says why.
func TestLost(t *testing.T) {
	reqR, reqW := io.Pipe()
	repR, repW := io.Pipe()
	go io.Copy(io.Discard, reqR) //nolint:errcheck // a pipe
	gone := fmt.Errorf("%w: ssh: connect to host web1 port 22: Connection timed out", ErrUnreachable)
	c := newConn(reqW, repR, noHide, func() error { return gone })
	if err := c.Lost(); err != nil {
		t.Errorf("before the end: got %v", err)
	}
	repW.Close() //nolint:errcheck // a pipe
	if _, err := c.Stat(t.Context(), "/etc/motd"); !errors.Is(err, gone) {
		t.Errorf("a request: got %v", err)
	}
	if err := c.Lost(); !errors.Is(err, gone) {
		t.Errorf("after the end: got %v", err)
	}
}

// Messages: an error of the system shows without the name of the system
// call.
func TestSystemErrors(t *testing.T) {
	c := serve(t, t.TempDir())
	file := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// A path below a file does not exist.
	if info, err := c.Stat(t.Context(), file+"/x"); err != nil || info.Kind != "" {
		t.Errorf("a path under a file: got %+v, %v", info, err)
	}
	if _, err := c.Read(t.Context(), file+"/x"); err == nil || err.Error() != "no such file or directory" {
		t.Errorf("a read under a file: got %v", err)
	}
	if err := c.Remove(t.Context(), file+"/x"); err == nil || err.Error() != "no such file or directory" {
		t.Errorf("a remove under a file: got %v", err)
	}
	if os.Getuid() == 0 {
		return // root can enter every directory
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0); err != nil {
		t.Fatal(err)
	}
	_, err := c.Command(t.Context(), helper.Command{Script: "true", Limit: time.Minute, Dir: dir}, io.Discard)
	if err == nil || err.Error() != "start the command: permission denied" {
		t.Errorf("a directory that the user cannot enter: got %v", err)
	}
}

// Failures: when the helper is ended while a command runs, the error of
// the command says so. It does not name the limit.
func TestRunEnded(t *testing.T) {
	c := serve(t, t.TempDir())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := c.Run(t.Context(), "echo started >&2; sleep 60", time.Minute, strings.NewReader(""), io.Discard, writerFunc(func() { close(started) }))
		done <- err
	}()
	<-started
	// SIGTERM ends the requests of the helper in the same way.
	c.end()
	if err := <-done; !errors.Is(err, helper.ErrEnded) {
		t.Errorf("got %v", err)
	}
}

// writerFunc calls the function for each write that has text.
type writerFunc func()

func (w writerFunc) Write(p []byte) (int, error) {
	if len(p) > 0 {
		w()
	}
	return len(p), nil
}

// Secrets in output: the filter runs on an error of ssh and of the host,
// before winch cuts the text.
func TestErrorsPassHide(t *testing.T) {
	hide := strings.NewReplacer("hunter2", "(secret)", "denied", "(secret)", "tail ", "(secret)").Replace
	dir := t.TempDir()
	if err := serve(t, dir).Lock(t.Context(), "winch apply of hunter2"); err != nil {
		t.Fatal(err)
	}
	second := serve(t, dir)
	second.hide = hide
	err := second.Lock(t.Context(), "winch plan")
	want := fmt.Sprintf("winch apply of (secret) is running on this host; if it is gone, run sudo kill %d on the host", os.Getpid())
	if err == nil || err.Error() != want {
		t.Errorf("an error of the host: got %v, want %s", err, want)
	}
	// The error of a validate command that did not end by itself.
	var replies bytes.Buffer
	if err := gob.NewEncoder(&replies).Encode(helper.Reply{Done: true, Validate: true, Err: "start the command: hunter2"}); err != nil {
		t.Fatal(err)
	}
	c := newConn(nopCloser{io.Discard}, &replies, hide, func() error { return nil })
	_, err = c.Write(t.Context(), helper.File{Path: "/etc/motd"}, io.Discard)
	if v, ok := errors.AsType[*helper.ValidateError](err); !ok || v.Err.Error() != "start the command: (secret)" {
		t.Errorf("an error of validate: got %v", err)
	}

	// ssh is a program that fails as ssh does.
	bin := t.TempDir()
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	for script, want := range map[string]string{
		"echo 'ssh: connect to host hunter2 port 22: Connection refused' >&2; exit 255": "unreachable: ssh: connect to host (secret) port 22: Connection refused",
		// winch reads the kind of the error from the text of ssh, not from
		// the text after the filter. The filter runs before the trim.
		"echo 'web1: Permission denied (publickey).' >&2; exit 255": "unreachable: web1: Permission (secret) (publickey); if your key has a passphrase, run ssh-add",
		"echo 'bad key tail ' >&2; exit 255":                        "unreachable: bad key (secret)",
		"echo 'sudo: hunter2' >&2; exit 1":                          "sudo: (secret)",
		"echo " + strings.Repeat("x", 195) + "hunter2":              "the login did not run winch's command: " + strings.Repeat("x", 195) + "(secr",
	} {
		if err := os.WriteFile(filepath.Join(bin, "ssh"), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		_, err := Dial(t.Context(), Target{Name: "web1", Address: "web1"}, nil, hide, func() {})
		if err == nil || err.Error() != want {
			t.Errorf("%s: got %v, want %s", script, err, want)
		}
	}
}

type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
