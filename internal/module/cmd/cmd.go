// Package cmd is the cmd module: it runs a command.
package cmd

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/davidklassen/winch/internal/value"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
)

var Module = &module.Module{
	Name: "cmd",
	Text: "Run a shell command",
	Doc: `Runs a command on the host through a shell (sh -e).

  - cmd: {command: "createdb app", unless: "psql -lqt | cut -d'|' -f1 | grep -qw app", user: postgres}
  - cmd: {command: "make install", dir: /usr/local/src/app, creates: /usr/local/bin/app}

A command is not idempotent by itself: it runs on every apply. To run
it only when it is needed, set creates or unless:

  creates   A path. The command is not run if the path exists. winch
            does not create the path. The command must create it.
  unless    A test command. The main command is not run if the test
            command exits with status 0.

The creates and unless fields are mutually exclusive.

winch plan runs the unless command to determine whether the main
command would run, so the unless command must have no side effects.

In the plan, a command that would run is marked with !. The plan
cannot show what the command would change. See winch doc plan.

The command is passed to sh -e, so a script stops at the first
command that fails. By default it runs as root with / as the working
directory. Set user and dir to change that. Stdin is empty. The
command runs in a minimal environment: PATH, which includes the sbin
directories, HOME, USER, LOGNAME, and LC_ALL=C.UTF-8. If the command
exits with a non-zero status, the step fails and the output of the
command is printed. A command that is still running after the
timeout is killed, and the step fails.
`,
	Main: "command",
	Fields: []module.Field{
		{Name: "command", Type: module.Command, Required: true, Shown: "command, required", Doc: "The command to run. Can be a shell script of several lines."},
		{Name: "creates", Type: module.Path, Shown: "absolute path", Doc: "A path that the command creates. If it exists, the command is not run."},
		{Name: "unless", Type: module.Command, Shown: "command", Doc: "A test command. If it exits with status 0, the main command is not run."},
		{Name: "user", Type: module.Text, Shown: "user name", Doc: "The user to run command and unless as. Defaults to root."},
		{Name: "dir", Type: module.Path, Shown: "absolute path", Doc: "The working directory of command and unless. Defaults to /."},
		{Name: "timeout", Type: module.Duration, Shown: "duration, such as 90s", Doc: "The maximum time that command or unless can run. Defaults to 10m."},
	},
	Check: check,
	Step:  newStep,
}

func check(v *value.Value) []error {
	if v.Get("creates") != nil && v.Get("unless") != nil {
		return []error{value.Errorf(v.Pos, "creates and unless are mutually exclusive")}
	}
	return nil
}

type step struct {
	command helper.Command
	creates module.Value
	unless  string
	user    module.Value
	dir     module.Value
	limit   string // the limit with its secrets hidden, or "" for the default
	// whole is the command as the plan shows it under the step, when the
	// title of the step does not show all of it.
	whole []string
}

func newStep(f module.Fields) (module.Step, error) {
	s := &step{creates: f.Path("creates"), unless: f.Text("unless"), user: f.Value("user"), dir: f.Path("dir"), limit: f.Value("timeout").Shown}
	s.command = helper.Command{Script: f.Text("command"), Limit: module.Limit(f.Text("timeout")), User: s.user.Real, Dir: s.dir.Real}
	if s.command.Limit <= 0 {
		return nil, fmt.Errorf("timeout must be greater than 0, not %s", s.limit)
	}
	lines := strings.Split(strings.TrimRight(f.Value("command").Shown, "\n"), "\n")
	if f.Named() || len(lines) > 1 {
		s.whole = lines
	}
	return s, nil
}

func (s *step) Path() module.Value { return module.Value{} }

func (s *step) Reads() bool {
	return s.creates.Real != "" || s.unless != ""
}

func (s *step) Runs() bool { return s.unless != "" }

// starts reports whether err means that a command could not start because
// its user or its directory does not exist.
func starts(err error) bool {
	return errors.Is(err, helper.ErrNoUser) || errors.Is(err, helper.ErrNoDir)
}

// explain adds the values of the step to the error of a command, with
// their secrets hidden.
func (s *step) explain(err error) error {
	switch {
	case errors.Is(err, helper.ErrNoUser):
		return fmt.Errorf("user %q does not exist on the host", s.user.Shown)
	case errors.Is(err, helper.ErrNoDir):
		return fmt.Errorf("cannot change to directory %s: no such file or directory", s.dir.Shown)
	case errors.Is(err, helper.ErrNotDir):
		return fmt.Errorf("cannot change to directory %s: not a directory", s.dir.Shown)
	case errors.Is(err, helper.ErrLink):
		return fmt.Errorf("cannot change to directory %s: %w", s.dir.Shown, err)
	}
	return module.LimitError(err, s.limit)
}

func (s *step) Check(ctx context.Context, h module.Host) (*module.Change, error) {
	if s.creates.Real != "" {
		info, err := module.Stat(ctx, h, s.creates)
		if err != nil || info.Kind != "" {
			return nil, err
		}
	}
	failed := "" // what an unless that failed wrote to stderr
	if s.unless != "" {
		unless := s.command
		unless.Script = s.unless
		code, stderr, err := h.RunStderr(ctx, unless)
		// An unless that cannot start because its user or directory is
		// missing is not an error. An earlier step can create them, so the
		// plan shows that the command will run.
		if err != nil && !starts(err) {
			return nil, module.CommandError("unless", code, stderr, s.explain(err))
		}
		if err == nil && code == 0 {
			return nil, nil
		}
		failed = strings.TrimRight(stderr, "\n")
	}
	c := &module.Change{Mark: '!', Runs: true, Every: !s.Reads(), Apply: func(ctx context.Context, h module.Host) error {
		code, output, err := h.Run(ctx, s.command)
		return module.CommandError("", code, output, s.explain(err))
	}}
	if s.user.Shown != "" {
		c.Under = append(c.Under, "user: "+s.user.Shown)
	}
	if s.dir.Shown != "" {
		c.Under = append(c.Under, "dir: "+s.dir.Shown)
	}
	c.Under = append(c.Under, s.whole...)
	if failed != "" {
		c.Under = append(c.Under, "unless:")
		c.Under = append(c.Under, strings.Split(failed, "\n")...)
	}
	return c, nil
}
