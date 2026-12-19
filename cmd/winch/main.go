package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"runtime/debug"
	"slices"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/davidklassen/winch/internal/cli"
	"github.com/davidklassen/winch/internal/color"
	"github.com/davidklassen/winch/internal/helperbin"
	"github.com/davidklassen/winch/internal/progress"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/protocol"
	"github.com/davidklassen/winch/internal/run"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/session"
)

func main() {
	filter := secret.NewFilter()
	display := progress.New(os.Stderr, filter.Parts, cli.StatusLines(cli.IsTerminal(os.Stdout), cli.IsTerminal(os.Stderr), os.Getenv),
		func() int { return cli.TerminalWidth(os.Stderr) }, time.Now)
	stdout, errOut := display.Writer(os.Stdout), display.Writer(os.Stderr)
	stderr := color.NewWriter(errOut, filter.Parts, false)
	// The first Ctrl-C ends ctx: no new step starts, and exec commands stop.
	// The second ends the sessions.
	ctx, stop := context.WithCancel(context.Background())
	sessions, kill := context.WithCancel(context.Background())
	// Other commands run no steps, so a Ctrl-C ends them at once. A third
	// Ctrl-C ends winch. A cancelled CI job sends SIGTERM, and a closed
	// terminal SIGHUP: both act as Ctrl-C.
	var asking atomic.Bool
	if len(os.Args) > 1 && slices.Contains([]string{"plan", "apply", "run", "exec"}, os.Args[1]) {
		handleInterrupts(interruptLine(os.Args[1]), stderr, &asking, stop, kill)
	}
	// Without a home directory and the WINCH_AGE_ variables, only a project
	// with secrets fails: it cannot read the age key.
	home, _ := os.UserHomeDir()
	// A binary that go build makes holds its build info.
	info, _ := debug.ReadBuildInfo()
	end := display.Start()
	code := cli.Main(ctx, os.Args[1:], cli.Env{
		Dir:         ".",
		In:          os.Stdin,
		Out:         stdout,
		Err:         errOut,
		Terminal:    cli.IsTerminal(os.Stdin) && cli.IsTerminal(os.Stderr),
		Asking:      &asking,
		OutTerminal: cli.IsTerminal(os.Stdout),
		ErrTerminal: cli.IsTerminal(os.Stderr),
		ColorOut:    cli.UseColor(cli.IsTerminal(os.Stdout), os.Getenv),
		ColorErr:    cli.UseColor(cli.IsTerminal(os.Stderr), os.Getenv),
		Connect: func(sshConfig string, batch bool, note func(run.Note)) run.Connect {
			return connect(sessions, stderr, display, sshConfig, batch, note)
		},
		Progress:  display,
		Home:      home,
		AgeKey:    os.Getenv("WINCH_AGE_KEY"),
		AgeCmd:    os.Getenv("WINCH_AGE_IDENTITY_CMD"),
		Filter:    filter,
		Version:   info.Main.Version,
		NoHelpers: !helperbin.Embedded(),
	})
	end()
	os.Exit(code)
}

// connect opens sessions that live until sessions ends, not until the
// context of the run ends: a session finishes its running step after the
// first Ctrl-C.
func connect(sessions context.Context, stderr *color.Writer, display *progress.Display, sshConfig string, batch bool, note func(run.Note)) run.Connect {
	hello := protocol.Hello{Run: rand.Text()[:8], Started: time.Now().UTC()}
	if u, err := user.Current(); err == nil {
		hello.User = u.Username
	}
	hello.Machine, _ = os.Hostname()
	bins := helperbin.Binaries()
	resolve := func(ctx context.Context, h project.Host) (run.Route, error) {
		hostName, port, jump, err := session.Resolve(ctx, session.Config{Host: h.Name, Address: h.Address, User: h.User, SSHConfig: sshConfig, Batch: batch})
		if err != nil {
			return run.Route{}, err
		}
		return run.Route{HostName: hostName, Port: port, Jump: jump}, nil
	}
	open := func(_ context.Context, proj string, h project.Host, want *protocol.Destination) (run.Conn, error) {
		hello := hello
		hello.Project = proj
		s, err := session.Open(sessions, session.Config{
			Host:      h.Name,
			Address:   h.Address,
			User:      h.User,
			SSHConfig: sshConfig,
			Binaries:  bins,
			Hello:     hello,
			Progress:  stderr,
			Status:    func(text string) bool { return display.Show(h.Name, text) },
			Note:      func(text string, warning bool) { note(run.Note{Host: h.Name, Text: text, Warning: warning}) },
			Hold:      display.Hold,
			Batch:     batch,
			Want:      want,
		})
		if err != nil {
			return nil, err
		}
		return s, nil
	}
	return run.Connect{Resolve: resolve, Open: open}
}

func handleInterrupts(msg string, stderr io.Writer, asking *atomic.Bool, stop, kill func()) {
	interrupts := make(chan os.Signal, 2)
	signal.Notify(interrupts, os.Interrupt, syscall.SIGTERM)
	// Notify turns on a SIGHUP that nohup ignores.
	if !signal.Ignored(syscall.SIGHUP) {
		signal.Notify(interrupts, syscall.SIGHUP)
	}
	go func() {
		<-interrupts
		// At the question no step runs, and the answer is no.
		if !asking.Load() {
			fmt.Fprintln(stderr, msg)
		}
		stop()
		<-interrupts
		signal.Stop(interrupts)
		kill()
	}()
}

func interruptLine(command string) string {
	what := "the running steps finish"
	switch command {
	case "plan":
		what = "the running checks finish"
	case "exec":
		what = "the commands stop"
	}
	return "winch " + command + ": interrupted, and " + what + "; press Ctrl-C again to end the sessions"
}
