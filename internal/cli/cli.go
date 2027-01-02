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
	tail string // what --help shows after the flags
}

const secretArgs = "init | encrypt | generate | decrypt | rekey"

var commands = []command{
	{name: "plan", args: "[flags]", text: "Show the changes that apply would make",
		help: "Show the changes that winch apply would make, without making any\nchanges on the hosts.",
		tail: `If winch plan is interrupted with Ctrl-C, it exits with code 1.

Run winch doc plan for details on the output.`},
	{name: "apply", args: "[flags]", text: "Apply the changes to the hosts",
		help: "Make the changes that winch plan shows. The plan is printed first,\nand you are prompted for confirmation before anything is changed.",
		tail: `winch apply exits with code 0 if you answer no at the confirmation
prompt. It exits with code 1 if a host fails during the plan, and
nothing is applied then. If winch apply is interrupted with Ctrl-C,
it exits with code 1.

Run winch doc apply for details on the output and on failed steps.`},
	{name: "exec", args: "[flags] <hosts> -- <command>", text: "Run a command on one or more hosts",
		help: `Run a shell command on one or more hosts, as root. The command is not
part of a plan, and winch keeps no record of it.

  winch exec web -- systemctl is-active nginx
  winch exec web1 -- cat /etc/ssl/ca.crt > ca.crt
  winch exec db1 -- pg_dump shop | gzip > shop.sql.gz

<hosts> is a comma-separated list of host and group names, such as
web,db1. The command is run through sh -e, with / as the working
directory. It runs on all hosts in parallel.

Standard input is passed to the command only when it is a pipe or a
file. When stdin is a terminal, the stdin of the command is empty.

With a single host, winch exec behaves like ssh: the command reads
standard input, and winch exits with the exit status of the command,
or with code 255 if an error occurred. Output that is redirected to a
pipe or a file is written verbatim, and secrets in it are not masked.

With multiple hosts, standard input is copied to every host. The
output is printed one host at a time, in the order the hosts are
listed under the hosts key in winch.yaml, and each line is prefixed
with the host name:

  web1.shop.com: 22:15  up 66 days, 21:21, 3 users, load average: 0.18 0.25 0.30
  db2.shop.com: 22:15  up 66 days, 21:22, 1 user, load average: 0.42 0.61 0.36

If the command fails on a host, a line such as
"web1.shop.com: exit status 3" is printed to stderr, and winch exits
with code 1.

winch exec does not take the lock on a host, so it can run while a
plan or an apply is running on that host.`},
	{name: "validate", args: "[flags]", text: "Check whether the project is valid",
		help: "Check whether the project is valid, without connecting to any host.\nThe age key is not required."},
	{name: "secret", args: secretArgs, text: "Manage the secrets of the project", help: "Manage the secrets of the project."},
	{name: "doc", args: "[<topic> | <module>[.<field>]]", text: "Show documentation for a topic or a module",
		help: `Show documentation for a topic, a module, or one field of a module.
Without arguments, the topics and the modules are listed.

  winch doc handlers
  winch doc file
  winch doc file.mode`},
	{name: "version", text: "Show the version of winch", help: "Show the version of winch."},
}

var secretCommands = []command{
	{name: "secret init", text: "Generate your age key and add it as a recipient",
		help: `Generate your age key and add its public key to recipients in
winch.yaml.

The key is written to ~/.config/winch/age.key, or to the file named
by WINCH_AGE_KEY. If the key file already exists, it is not
overwritten, and only its public key is added.

A new key cannot decrypt the secrets that are already in the project.
Ask an existing recipient to run winch secret rekey.`},
	{name: "secret encrypt", args: "[<path>]", text: "Encrypt a value",
		help: `Encrypt a value and store it in winch.yaml as a !secret.

  winch secret encrypt vars.db_password
  winch secret encrypt vars.tls_key < tls.key
  winch secret encrypt 'hosts["db1.shop.com"].vars.db_password'

The value is read from standard input. When stdin is a terminal, you
are prompted for it; input is hidden, and you enter it twice to
confirm. A trailing newline is stripped from single-line input.

<path> is a dot-separated list of keys, starting at the top level of
winch.yaml, such as vars.db_password. A key that contains a dot must
be written in brackets and double quotes, as in the last example. Put
the whole path in single quotes so that the shell passes it
unchanged.

If <path> is omitted, the !secret line is printed and no file is
changed.`,
		tail: "Run winch doc secrets for details."},
	{name: "secret generate", args: "[<path>]", text: "Generate a random password and encrypt it",
		help: `Generate a random password, encrypt it, and store it in winch.yaml as
a !secret.

  winch secret generate vars.db_password
  winch secret generate 'hosts["db1.shop.com"].vars.db_password'

The password is 26 characters long, uppercase letters and digits, and
is not printed. To view it, run winch secret decrypt with the same
path.

<path> is a dot-separated list of keys, starting at the top level of
winch.yaml, such as vars.db_password. A key that contains a dot must
be written in brackets and double quotes, as in the last example. Put
the whole path in single quotes so that the shell passes it
unchanged.

If <path> is omitted, the !secret line is printed and no file is
changed.`,
		tail: "Run winch doc secrets for details."},
	{name: "secret decrypt", args: "[<path>]", text: "Decrypt a secret and print it",
		help: `Decrypt a secret and print its value.

  winch secret decrypt vars.db_password
  winch secret decrypt 'hosts["db1.shop.com"].vars.db_password'
  echo '!secret YWdlLWVuY3J5cHRpb24ub3Jn...' | winch secret decrypt

The value is printed verbatim, with no trailing newline, so that it
can be piped to another command or redirected to a file.

<path> is a dot-separated list of keys, starting at the top level of
winch.yaml, such as vars.db_password. A key that contains a dot must
be written in brackets and double quotes, as in the second example.
Put the whole path in single quotes so that the shell passes it
unchanged.

If <path> is omitted, a !secret line is read from standard input,
such as the line printed by winch secret encrypt.`,
		tail: "Run winch doc secrets for details."},
	{name: "secret rekey", text: "Re-encrypt all secrets for the current recipients",
		help: `Re-encrypt every secret in the project for the current recipients.

Run it after adding or removing a recipient. Your age key must be
able to decrypt the secrets. The secrets are re-encrypted in place,
in winch.yaml and in the files it includes. Nothing else in those
files is changed.

If a secret cannot be decrypted, no file is changed. If winch secret
rekey is interrupted while writing, run it again.`},
}

// Run runs winch with args, the command line without the program name.
func Run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, version string, helpers func() (map[string]remote.Helper, error)) int {
	out := &stream{Writer: stdout, color: colors(isTerminal(stdout))}
	errOut := &stream{Writer: stderr, color: colors(isTerminal(stderr))}
	return runCommand(ctx, args, stdin, out, errOut, version, helpers)
}

func runCommand(ctx context.Context, args []string, stdin io.Reader, stdout, stderr *stream, version string, loadHelpers func() (map[string]remote.Helper, error)) int {
	if len(args) == 0 {
		stderr.errorf("winch: missing command. Run winch --help for usage.")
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
			stderr.errorf("winch secret: missing command. Run winch secret --help for usage.")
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
			stderr.errorf("winch %s: this winch was built with go install and cannot connect to hosts. Install winch with: curl -fsSL https://winchstack.app/install.sh | sh", cmd.name)
			return exitFailed
		}
		if cmd.name == "exec" {
			return runExec(ctx, p, hosts, o, stdin, stdout, stderr, helpers)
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
			stderr.errorf("winch %s: winch.yaml not found in the current directory", name)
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
				flag = "<hosts>"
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
		return command{}, nil, fmt.Errorf("unknown command %q. Did you mean %q?", name, s)
	}
	return command{}, nil, fmt.Errorf("unknown command %q. Run %s --help for usage.", name, prefix)
}

// flagBeforeCommand returns the error for a flag that comes before the command.
func flagBeforeCommand(args []string, prefix string) error {
	name := args[0]
	f, ok := findFlag(name)
	switch {
	case !ok && prefix == "winch":
		return fmt.Errorf("unknown flag %s. Run winch --help for usage.", name)
	case !ok:
		return fmt.Errorf("unknown flag %s. Run winch secret --help for usage.", name)
	case prefix != "winch":
		return fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
	}
	v := f.arg
	rest := args[1:]
	if f.arg != "" && len(rest) > 0 && !slices.ContainsFunc(commands, func(c command) bool { return c.name == rest[0] }) {
		v, rest = rest[0], rest[1:]
	}
	if len(rest) == 0 || !slices.ContainsFunc(commands, func(c command) bool { return c.name == rest[0] }) {
		return fmt.Errorf("%s must come after the command", name)
	}
	if !slices.Contains(f.cmds, rest[0]) {
		return fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
	}
	return fmt.Errorf("%s must come after the command. For example: %s", name,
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
	o, pos, err := parseFlags(cmd, args)
	if err != nil {
		return o, err
	}

	if cmd.name == "exec" {
		switch {
		case len(pos) == 0 || pos[0] == "":
			return o, errors.New("missing <hosts>. Run winch exec --help for usage.")
		case !hasDash:
			return o, fmt.Errorf("missing -- before the command. For example: winch exec %s -- uptime", pos[0])
		case len(pos) > 1:
			return o, fmt.Errorf("unexpected argument %q. Run winch exec --help for usage.", pos[1])
		case strings.Join(cmdline, "") == "":
			return o, errors.New("missing <command> after --. Run winch exec --help for usage.")
		}
		o.hosts, err = project.Names(pos[0])
		if err != nil {
			return o, fmt.Errorf("<hosts> %w", err)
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
		return o, fmt.Errorf("unexpected argument %q. Run winch %s --help for usage.", pos[limit], cmd.name)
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
