package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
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
	// exec on one host exits with the exit code of the command, so an
	// error of winch itself uses 255, as ssh does.
	exitExec = 255
)

type command struct {
	name string
	args string
	text string
	help string // what --help shows in place of text
	tail string // the last line of --help
}

const secretArgs = "init | encrypt | generate | decrypt | rekey"

var commands = []command{
	{name: "plan", args: "[flags]", text: "show what apply would change",
		help: "Show what winch apply would change. The hosts are not changed.",
		tail: "Run winch doc plan for how to read the plan."},
	{name: "apply", args: "[flags]", text: "show the plan, ask you to confirm it, and change the hosts",
		help: "Show the plan, ask you to confirm it, and change the hosts.",
		tail: "Run winch doc apply for what apply prints and what happens when a step fails."},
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

winch exits with 1 when the command failed on a host.`},
	{name: "validate", args: "[flags]", text: "check the project, without SSH or the age key",
		help: "Check the project for errors. It does not connect to the hosts and\ndoes not need the age key."},
	{name: "secret", args: secretArgs, text: "manage the project's secrets", help: "Manage the secrets of the project."},
	{name: "doc", args: "[<topic> | <module>[.<field>]]", text: "show documentation for a topic or a module",
		help: `Show the documentation of a topic, of a module, or of one field of a
module. Without an argument, list the topics and the modules.

  winch doc handlers
  winch doc file
  winch doc file.mode`},
	{name: "version", text: "show the version", help: "Show the version."},
}

var secretCommands = []command{
	{name: "secret init", text: "make your age key and add its public key to recipients",
		help: `Make your age key and add its public key to recipients in winch.yaml.

Your age key is the file ~/.config/winch/age.key, or the file that
WINCH_AGE_KEY names. When the file exists, winch keeps it and only
adds its public key.

A new key cannot read the secrets that the project already has. Ask
someone who can read them to run winch secret rekey.`},
	{name: "secret encrypt", args: "[<path>]", text: "encrypt a value",
		help: `Encrypt a value and write it into the project as a !secret.

  winch secret encrypt vars.db_password
  winch secret encrypt vars.tls_key < tls.key
  winch secret encrypt 'hosts["db1.shop.com"].vars.db_password'

winch reads the value from stdin. At a terminal, it asks for the value
twice and does not show what you type. From a pipe or a file, winch
removes the newline at the end of a one-line value.

<path> is the keys that lead to the value, from the top of winch.yaml,
joined by dots. A key that has a dot goes in brackets and quotes, as
in the last example. winch replaces the value at the path. If the last
key is not there yet, winch adds it. The rest of the file stays as it
is, and winch prints which file it changed.

Without a path, winch prints the !secret line and writes nothing.`,
		tail: "Run winch doc secrets for more about paths."},
	{name: "secret generate", args: "[<path>]", text: "encrypt a random password without printing it",
		help: `Make a random password, encrypt it, and write it into the project as
a !secret. The password is not printed.

  winch secret generate vars.db_password
  winch secret generate 'hosts["db1.shop.com"].vars.db_password'

The password has 26 letters and digits. To see it, run winch secret
decrypt with the same path.

<path> works as in winch secret encrypt. Without a path, winch prints
the !secret line and writes nothing.`},
	{name: "secret decrypt", args: "[<path>]", text: "print a secret",
		help: `Print the value of a secret.

  winch secret decrypt vars.db_password
  winch secret decrypt 'hosts["db1.shop.com"].vars.db_password'
  echo '!secret YWdlLWVuY3J5cHRpb24ub3Jn...' | winch secret decrypt

<path> is the keys that lead to the secret, from the top of
winch.yaml, joined by dots. A key that has a dot goes in brackets and
quotes. Without a path, winch reads a !secret line from stdin, such
as the line that winch secret encrypt prints.

winch prints the value exactly as it is, with no newline after it, so
you can pipe it or write it to a file.`},
	{name: "secret rekey", text: "encrypt all secrets again for the keys in recipients",
		help: `Encrypt every secret of the project again, for the public keys that
are in recipients now.

Run it after you add or remove a public key in recipients. Your own
age key must be able to read the secrets. winch rewrites each file
that has a secret, winch.yaml and the files that it includes, and
changes only the secrets.`},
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
	case "plan", "apply", "exec":
		p, hosts, stages, code := checkProject(ctx, cmd.name, o, stderr)
		if code != exitOK {
			return code
		}
		helpers, err := loadHelpers()
		if err != nil {
			stderr.errorf("winch %s: %v", cmd.name, err)
			return exitFailed
		}
		if len(helpers) == 0 {
			stderr.errorf("winch %s: this winch was built with go install and cannot connect to hosts; install winch with curl -fsSL https://winchstack.app/install.sh | sh", cmd.name)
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
		return runPlan(ctx, cmd.name, p, hosts, stages, o, stdin, stdout, stderr, helpers)
	}
	return runSecret(ctx, cmd, o, stdin, stdout, stderr)
}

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
		_, located := errors.AsType[*value.Error](err)
		switch {
		case located:
			stderr.errorf("%v", err)
		case errors.Is(err, fs.ErrNotExist):
			stderr.errorf("winch %s: no winch.yaml in the current directory", name)
		default:
			stderr.errorf("winch %s: %v", name, err)
		}
	}
	if len(errs) > 0 {
		return nil, exitUsage
	}
	return p, exitOK
}

// checkProject loads the project and decrypts its secrets. It returns
// the hosts and the stages that the command line selects.
func checkProject(ctx context.Context, name string, o options, stderr *stream) (*project.Project, []*project.Host, []*project.Stage, int) {
	p, code := loadProject(ctx, name, o, stderr)
	if code != exitOK {
		return nil, nil, nil, code
	}
	home, err := os.UserHomeDir()
	if err != nil {
		stderr.errorf("winch %s: %v", name, err)
		return nil, nil, nil, exitFailed
	}
	path, shown := project.AgeKey(os.Getenv("WINCH_AGE_KEY"), home)
	if err := p.ReadSecrets(ctx, path, shown, pluginUI(stderr)); err != nil {
		if _, ok := errors.AsType[*value.Error](err); ok {
			stderr.errorf("%v", err)
		} else {
			stderr.errorf("winch %s: %v", name, err)
		}
		return nil, nil, nil, exitFailed
	}
	if len(p.Hosts) == 0 {
		stderr.errorf("winch %s: the project has no hosts", name)
		return nil, nil, nil, exitUsage
	}
	hosts := p.Hosts
	if o.hosts != nil {
		if hosts, err = p.Select(o.hosts); err != nil {
			flag := "--hosts"
			if name == "exec" {
				flag = "hosts"
			}
			stderr.errorf("winch %s: %s %v", name, flag, err)
			return nil, nil, nil, exitUsage
		}
	}
	stages := p.Stages
	if o.stages != nil {
		if stages, err = p.SelectStages(o.stages); err != nil {
			stderr.errorf("winch %s: --stages %v", name, err)
			return nil, nil, nil, exitUsage
		}
	}
	return p, hosts, stages, exitOK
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

// flagBeforeCommand returns the error for a flag that comes before the command.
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

// options is the parsed command line.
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

// parse parses the flags and arguments of cmd. hasDash reports whether
// the command line of exec had a --, and cmdline is what followed it.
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
