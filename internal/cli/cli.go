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
	more string
}

const pathHelp = `<path> is the path of a value in winch.yaml, such as vars.db_password;
write a key that has a dot in brackets: hosts["db1.shop.com"].vars.x`

const secretArgs = "init | encrypt | generate | decrypt | rekey"

var commands = []command{
	{name: "plan", args: "[flags]", text: "show what apply will change"},
	{name: "apply", args: "[flags]", text: "show the plan, ask to approve it, and change the hosts"},
	{name: "exec", args: "[flags] <hosts> -- <command>", text: "run a command on hosts, with no plan",
		more: `<hosts> is a list of group and host names, such as web,db1
everything after -- is the command; it runs on each host through sh -e as root, in /
exec also works while a plan or an apply runs on the host

on one host, exec works as ssh does:
    winch exec web1 -- cat /etc/ssl/ca.crt > ca.crt
    winch exec db1 -- psql < fix.sql
    winch exec db1 -- pg_dump shop | gzip > shop.sql.gz
the command's stdout and stderr pass as they are, with no host name
output into a pipe or a file is exact, and secrets in it are not hidden
the command reads winch's stdin when that is a pipe or a file, and /dev/null otherwise
exec exits with the exit code of the command, or with 255 after an error, such as an unreachable host

on several hosts, every line of output starts with the host:
    web1.shop.com: 22:15  up 66 days, 21:21, 3 users, load average: 0.18 0.25 0.30
    db2.shop.com: 22:15  up 66 days, 21:22, 1 user, load average: 0.42 0.61 0.36
the hosts print one after the other, in the order of the project; each gets all of stdin
a command that fails prints web1.shop.com: exit status 3 on stderr, and winch exits with 1`},
	{name: "validate", args: "[flags]", text: "check the project, without SSH or the age key"},
	{name: "fmt", text: "format the project files",
		more: "it rewrites the project files in place: it fixes the indent, puts the keys of\neach step in order, and keeps comments"},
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
	texts := new([]string)
	out, errOut := &filter{w: stdout, texts: texts}, &filter{w: stderr, texts: texts}
	defer out.flush()
	defer errOut.flush()
	return runCommand(ctx, args, stdin, out, errOut, version, helpers)
}

func runCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr *filter, version string, loadHelpers func() (map[string]remote.Helper, error)) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, "winch: missing command; usage: winch <command> [flags] [arguments]")
		return exitUsage
	}
	if isHelp(args[0]) {
		fmt.Fprint(stdout, mainHelp())
		return exitOK
	}
	cmd, args, err := findCommand(commands, args, "winch")
	if err != nil {
		fmt.Fprintf(stderr, "winch: %v\n", err)
		return exitUsage
	}
	if cmd.name == "secret" {
		if len(args) == 0 {
			fmt.Fprintf(stderr, "winch secret: missing command; usage: winch secret %s\n", cmd.args)
			return exitUsage
		}
		if isHelp(args[0]) {
			fmt.Fprint(stdout, secretHelp(cmd))
			return exitOK
		}
		cmd, args, err = findCommand(secretCommands, args, "winch secret")
		if err != nil {
			fmt.Fprintf(stderr, "winch secret: %v\n", err)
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
		fmt.Fprintf(stderr, "winch %s: %v\n", cmd.name, err)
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
	case "plan", "apply", "exec":
		p, hosts, code := checkProject(ctx, cmd.name, o, stderr)
		if code != exitOK {
			return code
		}
		helpers, err := loadHelpers()
		if err != nil {
			fmt.Fprintf(stderr, "winch %s: %v\n", cmd.name, err)
			return exitFailed
		}
		if len(helpers) == 0 {
			fmt.Fprintf(stderr, "winch %s: a winch built with go install cannot connect to hosts; install winch with curl -fsSL https://winchstack.app/install.sh | sh\n", cmd.name)
			return exitFailed
		}
		if cmd.name == "exec" {
			return runExec(ctx, p, hosts, o, stdin, stdout, stderr, helpers)
		}
		connect(ctx, cmd.name, p, hosts, o, stderr, helpers)
	}
	fmt.Fprintf(stderr, "winch %s: not implemented\n", cmd.name)
	return exitFailed
}

// loadProject loads the project in the current folder.
func loadProject(ctx context.Context, name string, o options, stderr io.Writer) (*project.Project, int) {
	var sets []value.Entry
	for _, s := range o.set {
		v, err := value.Parse(s.value, value.Pos{File: "--set vars." + s.name})
		if err != nil {
			fmt.Fprintf(stderr, "winch %s: --set vars.%s=%s: %v\n", name, s.name, s.value, err)
			return nil, exitUsage
		}
		sets = append(sets, value.Entry{Key: s.name, Value: v})
	}
	p, errs := project.Load(ctx, ".", sets, modules, name != "exec")
	for _, err := range errs {
		if _, ok := errors.AsType[*value.Error](err); ok {
			fmt.Fprintln(stderr, err)
		} else {
			fmt.Fprintf(stderr, "winch %s: %v\n", name, err)
		}
	}
	if len(errs) > 0 {
		return nil, exitUsage
	}
	return p, exitOK
}

// checkProject loads the project and checks the names that select its
// hosts and stages. It returns the hosts that the command selects.
func checkProject(ctx context.Context, name string, o options, stderr *filter) (*project.Project, []*project.Host, int) {
	p, code := loadProject(ctx, name, o, stderr)
	if code != exitOK {
		return nil, nil, code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "winch %s: %v\n", name, err)
		return nil, nil, exitFailed
	}
	path, shown := project.AgeKey(os.Getenv("WINCH_AGE_KEY"), home)
	if err := p.ReadSecrets(ctx, path, shown, nil); err != nil {
		if _, ok := errors.AsType[*value.Error](err); ok {
			fmt.Fprintln(stderr, err)
		} else {
			fmt.Fprintf(stderr, "winch %s: %v\n", name, err)
		}
		return nil, nil, exitFailed
	}
	stderr.add(p.Plaintexts())
	if len(p.Hosts) == 0 {
		fmt.Fprintf(stderr, "winch %s: the project has no hosts\n", name)
		return nil, nil, exitUsage
	}
	hosts := p.Hosts
	if o.hosts != nil {
		if hosts, err = p.Select(o.hosts); err != nil {
			flag := "--hosts"
			if name == "exec" {
				flag = "hosts"
			}
			fmt.Fprintf(stderr, "winch %s: %s %v\n", name, flag, err)
			return nil, nil, exitUsage
		}
	}
	if o.stages != nil {
		if _, err := p.SelectStages(o.stages); err != nil {
			fmt.Fprintf(stderr, "winch %s: --stages %v\n", name, err)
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
