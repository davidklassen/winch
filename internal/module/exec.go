package module

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	commandLimit = 10 * time.Minute
	// KillDelay is the time between SIGTERM and SIGKILL for a command that
	// runs too long.
	KillDelay = 10 * time.Second
)

// noResult is the cause of a command that ran longer than limit.
func noResult(limit time.Duration) error {
	return fmt.Errorf("stopped after %s", Seconds(limit))
}

// Seconds formats d in seconds for a message: 600s, 0.3s.
func Seconds(d time.Duration) string {
	return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) + "s"
}

// run runs a command and returns its output. On a failure, the error holds
// the output.
func run(ctx context.Context, name string, args ...string) (string, error) {
	return runLimited(ctx, commandLimit, KillDelay, nil, "", name, args...)
}

// runInput is run with stdin from input.
func runInput(ctx context.Context, env []string, input, name string, args ...string) (string, error) {
	return runLimited(ctx, commandLimit, KillDelay, env, input, name, args...)
}

// runLimited runs a command with the time limit limit. A zero limit is no
// limit.
func runLimited(ctx context.Context, limit, killDelay time.Duration, env []string, input, name string, args ...string) (string, error) {
	if limit > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeoutCause(ctx, limit, noResult(limit))
		defer cancel()
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(cmd.Environ(), env...)
	if input != "" {
		cmd.Stdin = strings.NewReader(input)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := wait(ctx, cmd, killDelay); errors.Is(err, exec.ErrNotFound) {
		return "", fmt.Errorf("%s is missing", name)
	} else if err != nil {
		what := name
		if len(args) > 0 {
			what += " " + args[0]
		}
		return stdout.String(), failure(what, err, stdout.String()+stderr.String())
	}
	return stdout.String(), nil
}

// FirstLine is the first line of s, and " ..." when it has more.
func FirstLine(s string) string {
	first, rest, _ := strings.Cut(strings.TrimSuffix(s, "\n"), "\n")
	if rest != "" {
		return first + " ..."
	}
	return first
}

// outputLimit is the most output that an error shows.
const outputLimit = 64 << 10

func failure(what string, err error, out string) error {
	if out = shownOutput(out); out != "" {
		err = fmt.Errorf("%w: %s", err, out)
	}
	if what == "" {
		return err
	}
	return fmt.Errorf("%s: %w", what, err)
}

// shownOutput is the end of out that an error shows.
func shownOutput(out string) string {
	if len(out) <= outputLimit {
		return strings.TrimSpace(out)
	}
	// A part of a line could show the end of a secret, which the secret
	// filter does not find.
	kept := out[len(out)-outputLimit:]
	if out[len(out)-outputLimit-1] != '\n' {
		_, kept, _ = strings.Cut(kept, "\n")
	}
	return strings.TrimSpace("(output cut to the last 64 KiB)\n" + kept)
}

// Shell runs a command of the project through sh -ec, in / and with stdin
// from /dev/null. On a failure, the error holds the first line of the command
// and the output.
func Shell(ctx context.Context, command string) error {
	if err := ShellLimit(ctx, command, commandLimit, KillDelay); err != nil {
		return fmt.Errorf("%s: %w", FirstLine(command), err)
	}
	return nil
}

// ShellLimit is Shell with the time limit limit, and without the command in
// the error. After the limit, the command gets SIGTERM, and SIGKILL when it
// still runs after killDelay.
func ShellLimit(ctx context.Context, command string, limit, killDelay time.Duration) error {
	return shellLimit(ctx, command, "/", nil, nil, limit, killDelay, "", nil)
}

// runAs is the user that a command runs as, with the IDs of its groups.
type runAs struct {
	user   passwdEntry
	groups []uint32
}

// shellLimit is ShellLimit in dir, with env, and as the user as when it is
// not nil. A key that is not empty is the key of the step that sets limit.
// With stderr, the command's stderr goes there, and an error shows it after
// stdout.
func shellLimit(ctx context.Context, command, dir string, env []string, as *runAs, limit, killDelay time.Duration, key string, stderr *tailBuffer) error {
	out := &tailBuffer{max: outputLimit + 1}
	var errOut io.Writer = out
	if stderr != nil {
		errOut = stderr
	}
	if err := shell(ctx, "-ec", command, dir, env, as, nil, limit, key, killDelay, out, errOut); err != nil {
		shown := string(out.tail())
		if stderr != nil {
			shown += string(stderr.tail())
		}
		return failure("", err, shown)
	}
	return nil
}

// shell runs command in dir, with env added to the environment, and with its
// output in stdout and stderr. With as, it runs as that user, with the user's
// HOME, USER, and LOGNAME. A nil stdin is /dev/null.
//
// sh reads the command from a pipe on fd 3, as every local user can read
// the arguments of a process. A script file does not work for a user other
// than root: the file would have to be readable by that user.
func shell(ctx context.Context, options, command, dir string, env []string, as *runAs, stdin *os.File, limit time.Duration, key string, killDelay time.Duration, stdout, stderr io.Writer) error {
	stop := noResult(limit)
	if key != "" {
		stop = fmt.Errorf("%w; set %s for a longer limit", stop, key)
	}
	ctx, cancel := context.WithTimeoutCause(ctx, limit, stop)
	defer cancel()
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	go func() {
		// A command that ends before it reads the script makes the write
		// fail once r is closed.
		_, _ = io.WriteString(w, command)
		w.Close()
	}()
	cmd := exec.CommandContext(ctx, "sh", options, `eval "$(cat <&3)" 3<&-`)
	cmd.ExtraFiles = []*os.File{r}
	cmd.Dir = dir
	if stdin != nil {
		cmd.Stdin = stdin
	}
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Env = append(cmd.Environ(), env...)
	if as != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: as.user.uid, Gid: as.user.gid, Groups: as.groups}}
		cmd.Env = append(cmd.Env, "HOME="+as.user.home, "USER="+as.user.name, "LOGNAME="+as.user.name)
	}
	return wait(ctx, cmd, killDelay)
}

// wait runs cmd in its own process group. When ctx ends, the group gets
// SIGTERM after a time limit and SIGINT after a cancel, as from a Ctrl-C in a
// terminal. It gets SIGKILL when it still has a process after killDelay.
// After a cancel, the exit of cmd is the result.
func wait(ctx context.Context, cmd *exec.Cmd, killDelay time.Duration) error {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	var timedOut bool
	cmd.Cancel = func() error {
		timedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
		sig := syscall.SIGINT
		if timedOut {
			sig = syscall.SIGTERM
		}
		group := -cmd.Process.Pid
		_ = syscall.Kill(group, sig)
		for end := time.Now().Add(killDelay); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
			if errors.Is(syscall.Kill(group, 0), syscall.ESRCH) {
				return nil
			}
		}
		return syscall.Kill(group, syscall.SIGKILL)
	}
	// A daemon that the command starts can keep the output open.
	cmd.WaitDelay = killDelay
	err := cmd.Run()
	if timedOut {
		return context.Cause(ctx)
	}
	// Run fails also when the command succeeded: when a child process keeps
	// the output open, or when the command exits 0 after a cancel.
	if cmd.ProcessState != nil && cmd.ProcessState.Success() {
		return nil
	}
	return err
}

// tailBuffer keeps the last max bytes written to it. It trims only at twice
// max, so a long output is not copied at each write. A caller that keeps one
// byte more than it shows tells a cut output by its length.
type tailBuffer struct {
	b   []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.b = append(t.b, p...)
	if len(t.b) > 2*t.max {
		t.b = append(t.b[:0], t.tail()...)
	}
	return len(p), nil
}

// tail returns the last max bytes.
func (t *tailBuffer) tail() []byte {
	if over := len(t.b) - t.max; over > 0 {
		return t.b[over:]
	}
	return t.b
}

// ExecResult is the result of a command of winch exec.
type ExecResult struct {
	Output   string `json:"output"`
	ExitCode int    `json:"exit_code"`
	// Signal is the signal that ended the command, or 0.
	Signal int `json:"signal,omitempty"`
}

// Exec runs a command of winch exec through sh -c, with the time limit
// limit. A zero limit is the limit of every host command. A nil stdin is
// /dev/null. With stdout and stderr, the output goes there while the command
// runs. Without them, the result holds the last 1 MiB of both.
func Exec(ctx context.Context, command string, limit time.Duration, stdin *os.File, stdout, stderr io.Writer) (ExecResult, error) {
	return execLimit(ctx, command, cmp.Or(limit, commandLimit), KillDelay, stdin, stdout, stderr)
}

// execLimit is Exec with the kill delay killDelay. Exit codes and signals are
// results; the time limit is an error.
func execLimit(ctx context.Context, command string, limit, killDelay time.Duration, stdin *os.File, stdout, stderr io.Writer) (ExecResult, error) {
	const shown = 1 << 20
	out := &tailBuffer{max: shown + 1}
	if stdout == nil {
		stdout, stderr = out, out
	}
	err := shell(ctx, "-c", command, "/", []string{"NO_COLOR=1"}, nil, stdin, limit, "--timeout", killDelay, stdout, stderr)
	tail := string(out.tail())
	if err != nil && !errors.As(err, new(*exec.ExitError)) {
		return ExecResult{}, failure(command, err, tail)
	}
	res := ExecResult{Output: tail}
	if len(tail) > shown {
		_, kept, _ := strings.Cut(tail, "\n")
		res.Output = "(output cut to the last 1 MiB)\n" + kept
	}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		res.ExitCode = exit.ExitCode()
		if ws := exit.Sys().(syscall.WaitStatus); ws.Signaled() {
			res.Signal = int(ws.Signal())
			res.ExitCode = 128 + res.Signal
		}
	}
	return res, nil
}
