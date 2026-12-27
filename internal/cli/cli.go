package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/remote"
	"github.com/davidklassen/winch/internal/value"
)

const (
	exitOK = iota
	exitFailed
	exitChange
	exitUsage
	// exec on one host passes the exit code of the command, so an error
	// has the exit code that ssh uses for its own errors.
	exitExec = 255
)

type command struct {
	name string
	args string
	text string
	help string // what --help shows in place of text and more
	tail string // the last line of --help
	more string // the block of the command in winch doc commands
}

const pathHelp = `<path> is the path of a value in winch.yaml, such as vars.db_password;
write a key that has a dot in brackets: hosts["db1.shop.com"].vars.x`

const secretArgs = "init | encrypt | generate | decrypt | rekey"

var commands = []command{
	{name: "plan", args: "[flags]", text: "show what apply will change",
		help: "Show what winch apply would change. The hosts are not changed.",
		tail: "Run winch doc plan for how to read the plan."},
	{name: "apply", args: "[flags]", text: "show the plan, ask to approve it, and change the hosts",
		help: "Show the plan, ask you to confirm it, and change the hosts.",
		tail: "Run winch doc apply for what apply prints and what it does on a failure.",
		more: "apply asks before it changes anything; --yes skips the question (winch doc apply)"},
	{name: "exec", args: "[flags] <hosts> -- <command>", text: "run a command on hosts, with no plan",
		help: `Run a shell command on hosts, as root. Nothing is planned or recorded.

  winch exec web -- systemctl is-active nginx
  winch exec web1 -- cat /etc/ssl/ca.crt > ca.crt
  winch exec db1 -- pg_dump shop | gzip > shop.sql.gz

<hosts> is a list of host and group names, such as web,db1. The
command runs through sh -e, in /.

With one host, exec works like ssh. The output of the command comes
out as it is, the command reads the stdin of winch, and winch exits
with the exit code of the command, or with 255 when it could not run
it. Secrets are not hidden in output that goes to a pipe or a file.

With several hosts, each line of output starts with the host name:

  web1.shop.com: 22:15  up 66 days, 21:21, 3 users, load average: 0.18 0.25 0.30
  db2.shop.com: 22:15  up 66 days, 21:22, 1 user, load average: 0.42 0.61 0.36

winch exits with 1 when the command failed on a host.`,
		more: `exec also works while a plan or an apply runs.
Without a pipe or a file on stdin, the command reads nothing.
With several hosts, the output comes host by host in the order of the
project, and each host gets all of stdin.
A failed command prints web1.shop.com: exit status 3 on stderr.`},
	{name: "validate", args: "[flags]", text: "check the project, without SSH or the age key",
		help: "Check the project for errors. It does not connect to the hosts and\ndoes not need the age key."},
	{name: "fmt", text: "format the project files",
		help: `Format winch.yaml and every file that it includes with !include. winch
prints the name of each file that it changes.

fmt changes the indent to two spaces for each level, with the items of
a list under their key:

  steps:
    - pkg: {name: nginx}

It puts the keys of each step in this order: name, the module or
recipe, vars, hosts, when, loop, on_change. A step written in one line,
such as - {pkg: {name: nginx}, when: ...}, keeps its key order.

It keeps the rest: comments, blank lines, quotes, anchors, the text of
each value, and line ends. A comment line above a key moves with that
key.

Before fmt writes a file, it checks that the file still has the same
values. A second winch fmt changes no file and prints nothing.

fmt needs no age key and no host. It also formats a project in which
winch validate finds an error. When a file is not YAML, or fmt cannot
format it and keep its values, fmt prints the error, changes no file,
and exits with 3.`,
		more: "it rewrites the project files in place: it fixes the indent, puts the keys of\neach step in order, and keeps comments\nrun winch fmt --help for what it changes and what it keeps"},
	{name: "secret", args: secretArgs, text: "manage the project's secrets"},
	{name: "doc", args: "[<topic> | <module>[.<key>]]", text: "show documentation for a topic or a module"},
	{name: "version", text: "show the version"},
}

var secretCommands = []command{
	{name: "secret init", text: "make your age key if you have none, and add your public key to recipients"},
	{name: "secret encrypt", args: "[<path>]", text: "encrypt a value",
		more: "it reads the value from stdin; at a terminal, it asks for the value twice\nwith a path, it writes the !secret line there; without one, it prints it\n" + pathHelp},
	{name: "secret generate", args: "[<path>]", text: "encrypt a random password without printing it",
		more: "with a path, it writes the !secret line there; without one, it prints it\n" + pathHelp},
	{name: "secret decrypt", args: "[<path>]", text: "decrypt the secret at a path, or a !secret line from stdin, and print it",
		more: pathHelp},
	{name: "secret rekey", text: "encrypt all secrets again for the keys in recipients; run it after you change recipients"},
}

// Run runs winch with args, the command line without the program name.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, version string, helpers func() (map[string]remote.Helper, error)) int {
	out := &stream{Writer: stdout, color: colors(isTerminal(stdout))}
	errOut := &stream{Writer: stderr, color: colors(isTerminal(stderr))}
	return runCommand(ctx, args, stdin, out, errOut, version, helpers)
}

func runCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr *stream, version string, loadHelpers func() (map[string]remote.Helper, error)) int {
	if len(args) == 0 {
		stderr.errorf("winch: missing command; usage: winch <command> [flags] [arguments]")
		return exitUsage
	}
	if isHelp(args[0]) {
		fmt.Fprint(stdout, mainHelp())
		return exitOK
	}
	cmd, args, err := findCommand(commands, args, "winch")
	if err != nil {
		stderr.errorf("winch: %v", err)
		return exitUsage
	}
	if cmd.name == "secret" {
		if len(args) == 0 {
			stderr.errorf("winch secret: missing command; usage: winch secret %s", cmd.args)
			return exitUsage
		}
		if isHelp(args[0]) {
			fmt.Fprint(stdout, secretHelp(cmd))
			return exitOK
		}
		cmd, args, err = findCommand(secretCommands, args, "winch secret")
		if err != nil {
			stderr.errorf("winch secret: %v", err)
			return exitUsage
		}
	}

	// Only exec takes --: what follows it is the command, not flags.
	dash := -1
	if cmd.name == "exec" {
		dash = slices.Index(args, "--")
	}
	var cmdline []string
	if dash >= 0 {
		args, cmdline = args[:dash], args[dash+1:]
	}
	if slices.ContainsFunc(args, isHelp) {
		fmt.Fprint(stdout, commandHelp(cmd))
		return exitOK
	}

	o, err := parse(cmd, args, dash >= 0, cmdline)
	if err != nil {
		stderr.errorf("winch %s: %v", cmd.name, err)
		return exitUsage
	}

	switch cmd.name {
	case "version":
		fmt.Fprintf(stdout, "winch version %s\n", version)
		return exitOK
	case "doc":
		return runDoc(o.topic, modules, stdout, stderr)
	case "validate":
		_, code := loadProject(ctx, cmd.name, o, stderr)
		return code
	case "fmt":
		return runFmt(ctx, stdout, stderr)
	case "plan", "apply", "exec":
		p, hosts, code := checkProject(ctx, cmd.name, o, stderr)
		if code != exitOK {
			return code
		}
		helpers, err := loadHelpers()
		if err != nil {
			stderr.errorf("winch %s: %v", cmd.name, err)
			return exitFailed
		}
		if len(helpers) == 0 {
			stderr.errorf("winch %s: a winch built with go install cannot connect to hosts; install winch with curl -fsSL https://winchstack.app/install.sh | sh", cmd.name)
			return exitFailed
		}
		if cmd.name == "exec" {
			return runExec(ctx, p, hosts, o, stdin, stdout, stderr, helpers)
		}
		for _, err := range p.Unbuilt {
			stderr.errorf("%v", err)
		}
		if len(p.Unbuilt) > 0 {
			return exitUsage
		}
		return runPlan(ctx, cmd.name, p, hosts, o, stdin, stdout, stderr, helpers)
	}
	stderr.errorf("winch %s: not implemented", cmd.name)
	return exitFailed
}

// loadProject loads the project in the current folder.
func loadProject(ctx context.Context, name string, o options, stderr *stream) (*project.Project, int) {
	var sets []value.Entry
	for _, s := range o.set {
		v, err := value.Parse(s.value, value.Pos{File: "--set vars." + s.name})
		if err != nil {
			stderr.errorf("winch %s: --set vars.%s=%s: %v", name, s.name, s.value, err)
			return nil, exitUsage
		}
		sets = append(sets, value.Entry{Key: s.name, Value: v})
	}
	p, errs := project.Load(ctx, ".", sets, modules, name != "exec")
	for _, err := range errs {
		if _, ok := errors.AsType[*value.Error](err); ok {
			stderr.errorf("%v", err)
		} else {
			stderr.errorf("winch %s: %v", name, err)
		}
	}
	if len(errs) > 0 {
		return nil, exitUsage
	}
	return p, exitOK
}

// checkProject loads the project and checks the names that select its
// hosts and stages. It returns the hosts that the command selects.
func checkProject(ctx context.Context, name string, o options, stderr *stream) (*project.Project, []*project.Host, int) {
	p, code := loadProject(ctx, name, o, stderr)
	if code != exitOK {
		return nil, nil, code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		stderr.errorf("winch %s: %v", name, err)
		return nil, nil, exitFailed
	}
	path, shown := project.AgeKey(os.Getenv("WINCH_AGE_KEY"), home)
	if err := p.ReadSecrets(ctx, path, shown, nil); err != nil {
		if _, ok := errors.AsType[*value.Error](err); ok {
			stderr.errorf("%v", err)
		} else {
			stderr.errorf("winch %s: %v", name, err)
		}
		return nil, nil, exitFailed
	}
	if len(p.Hosts) == 0 {
		stderr.errorf("winch %s: the project has no hosts", name)
		return nil, nil, exitUsage
	}
	hosts := p.Hosts
	if o.hosts != nil {
		if hosts, err = p.Select(o.hosts); err != nil {
			flag := "--hosts"
			if name == "exec" {
				flag = "hosts"
			}
			stderr.errorf("winch %s: %s %v", name, flag, err)
			return nil, nil, exitUsage
		}
	}
	if o.stages != nil {
		if p.Stages, err = p.SelectStages(o.stages); err != nil {
			stderr.errorf("winch %s: --stages %v", name, err)
			return nil, nil, exitUsage
		}
	}
	return p, hosts, exitOK
}

func isHelp(arg string) bool {
	return arg == "-h" || arg == "--help"
}

// findCommand finds the command that args start with. prefix is the command
// line before it, used in the suggested fix.
func findCommand(cmds []command, args []string, prefix string) (command, []string, error) {
	name := args[0]
	var names []string
	for _, c := range cmds {
		short := strings.TrimPrefix(c.name, "secret ")
		if short == name {
			return c, args[1:], nil
		}
		names = append(names, short)
	}
	if strings.HasPrefix(name, "-") {
		return command{}, nil, flagBeforeCommand(args, prefix)
	}
	if s := value.Suggest(name, names); s != "" {
		return command{}, nil, fmt.Errorf("unknown command %s; did you mean %s?", name, s)
	}
	return command{}, nil, fmt.Errorf("unknown command %s; run %s --help to see the commands", name, prefix)
}

// flagBeforeCommand is the error for a flag in the place of a command.
func flagBeforeCommand(args []string, prefix string) error {
	name := args[0]
	f, ok := findFlag(name)
	switch {
	case !ok && prefix == "winch":
		return fmt.Errorf("unknown flag %s; run winch --help to see the flags", name)
	case !ok:
		return fmt.Errorf("unknown flag %s; usage: winch secret %s", name, secretArgs)
	case prefix != "winch":
		return fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
	}
	v := f.arg
	rest := args[1:]
	if f.arg != "" && len(rest) > 0 && !slices.ContainsFunc(commands, func(c command) bool { return c.name == rest[0] }) {
		v, rest = rest[0], rest[1:]
	}
	if len(rest) == 0 || !slices.ContainsFunc(commands, func(c command) bool { return c.name == rest[0] }) {
		return fmt.Errorf("%s goes after the command", name)
	}
	if !slices.Contains(f.cmds, rest[0]) {
		return fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
	}
	return fmt.Errorf("%s goes after the command, such as %s", name,
		strings.TrimSpace("winch "+rest[0]+" "+name+" "+v))
}

// options is a checked command line.
type options struct {
	hosts    []string
	stages   []string
	set      []setting
	user     string
	yes      bool
	exitCode bool
	timeout  time.Duration
	path     []string
	topic    string
	command  []string
}

func (c command) usage() string {
	return strings.TrimSpace("usage: winch " + c.name + " " + c.args)
}

// parse checks the flags and arguments of cmd. hasDash tells whether exec
// had a --, and cmdline is what followed it.
func parse(cmd command, args []string, hasDash bool, cmdline []string) (options, error) {
	usage := cmd.usage()
	o, pos, err := parseFlags(cmd, args)
	if err != nil {
		return o, err
	}

	if cmd.name == "exec" {
		switch {
		case len(pos) == 0 || pos[0] == "":
			return o, fmt.Errorf("missing <hosts>; %s", usage)
		case !hasDash:
			return o, fmt.Errorf("missing --; put the command after it, such as winch exec %s -- uptime", pos[0])
		case len(pos) > 1:
			return o, fmt.Errorf("unexpected argument %s; %s", pos[1], usage)
		case strings.Join(cmdline, "") == "":
			return o, fmt.Errorf("missing <command> after --; %s", usage)
		}
		o.hosts, err = project.Names(pos[0])
		if err != nil {
			return o, fmt.Errorf("hosts %w", err)
		}
		o.command = cmdline
		return o, nil
	}

	limit := 0
	switch cmd.name {
	case "secret encrypt", "secret generate", "secret decrypt", "doc":
		limit = 1
	}
	if len(pos) > limit {
		return o, fmt.Errorf("unexpected argument %s; %s", pos[limit], usage)
	}
	if len(pos) == 0 {
		return o, nil
	}
	if cmd.name == "doc" {
		o.topic = pos[0]
		return o, nil
	}
	o.path, err = parsePath(pos[0])
	return o, err
}
