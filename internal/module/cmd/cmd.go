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
	Text: "run a shell command",
	Doc: `Runs a shell command on the host.

  - cmd: {command: "createdb app", unless: "psql -lqt | cut -d'|' -f1 | grep -qw app", user: postgres}
  - cmd: {command: "make install", dir: /usr/local/src/app, creates: /usr/local/bin/app}

A command runs on every apply, unless you tell winch how to check
that it is not needed:

  creates   a path. The command runs only when the path does not
            exist. winch does not create the path; the command should.
  unless    a second command. The main command runs only when this
            one fails.

A step has creates or unless, not both.

winch plan runs the unless command to see whether the main command
would run. So the unless command must not change anything.

The plan shows a command that will run with !. It cannot show what
the command will change (winch doc plan).

The command runs through sh -e, as root, in /. Set user and dir to
change that. It gets no input and a small environment: PATH with the
sbin directories, HOME, USER, LOGNAME, and LC_ALL=C.UTF-8. When the
command fails, the step fails and winch prints its output.
`,
	Main: "command",
	Fields: []module.Field{
		{Name: "command", Type: module.Command, Required: true, Shown: "required", Doc: "the shell script to run"},
		{Name: "creates", Type: module.Path, Shown: "a path", Doc: "run the command only when this path does not exist"},
		{Name: "unless", Type: module.Command, Shown: "a command", Doc: "run the main command only when this one fails"},
		{Name: "user", Type: module.Text, Shown: "a user name", Doc: "the user that runs command and unless. Default: root."},
		{Name: "dir", Type: module.Path, Shown: "a path", Doc: "the directory to run in. Default: /."},
		{Name: "timeout", Type: module.Duration, Shown: "a duration, such as 90s", Doc: "stop command or unless after this time. Default: 10m."},
	},
	Check: check,
	Step:  newStep,
}

func check(v *value.Value) []error {
	if v.Get("creates") != nil && v.Get("unless") != nil {
		return []error{value.Errorf(v.Pos, "set creates or unless, not both")}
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
		return nil, fmt.Errorf("timeout must be more than 0, not %s", s.limit)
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
		return fmt.Errorf("user %s does not exist on the host", s.user.Shown)
	case errors.Is(err, helper.ErrNoDir):
		return fmt.Errorf("the directory %s does not exist", s.dir.Shown)
	case errors.Is(err, helper.ErrNotDir):
		return fmt.Errorf("%s is not a directory", s.dir.Shown)
	case errors.Is(err, helper.ErrLink):
		return fmt.Errorf("dir %s: %w", s.dir.Shown, err)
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
