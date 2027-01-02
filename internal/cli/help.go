package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

const intro = `winch is a server configuration tool. It describes the desired state
of your servers in declarative YAML and provides commands to manage
that state.
`

func mainHelp() string {
	var b strings.Builder
	b.WriteString("usage: winch <command> [flags] [arguments]\n\n")
	b.WriteString(intro + "\n  winch validate\n  winch plan\n  winch apply\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-10s %s\n", c.name, c.text)
	}
	b.WriteString(`
Flags go after the command. A flag and its value are separated by a
space or by =:

  winch plan --hosts web,db1 --set vars.nginx_port=8080
  winch plan --hosts=web,db1

--set can be repeated. Any other flag can be given only once. Every
command accepts -h and --help.

exit codes:
`)
	fmt.Fprintf(&b, "  %d  Success\n", exitOK)
	fmt.Fprintf(&b, "  %d  At least one host failed or was unreachable\n", exitFailed)
	fmt.Fprintf(&b, "  %d  Usage error: the command line or the project is invalid, or\n     winch apply was run non-interactively without --yes\n", exitUsage)
	fmt.Fprintf(&b, "\nIf winch exits with code %d, no host was changed. If it exits with\ncode %d, some hosts may have been changed.\n", exitUsage, exitFailed)
	b.WriteString("\nRun winch <command> --help for more information about a command.\nRun winch doc for a list of documentation topics.\n")
	return b.String()
}

func secretHelp(secret command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: winch secret %s\n\n%s\n\ncommands:\n", secret.args, secret.help)
	for _, c := range secretCommands {
		fmt.Fprintf(&b, "  %-10s %s\n", strings.TrimPrefix(c.name, "secret "), c.text)
	}
	b.WriteString("\nRun winch secret <command> --help for more information about a command.\n")
	return b.String()
}

func commandHelp(cmd command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\n", cmd.usage(), cmp.Or(cmd.help, cmd.text))
	header := "\nflags:\n"
	for _, f := range flags {
		if !slices.Contains(f.cmds, cmd.name) {
			continue
		}
		b.WriteString(header)
		header = ""
		fmt.Fprintf(&b, "  %-25s  %s\n", strings.TrimSpace(f.name+" "+f.arg), f.text)
		if f.more != "" {
			fmt.Fprintf(&b, "      %s\n", strings.ReplaceAll(f.more, "\n", "\n      "))
		}
	}
	if cmd.tail != "" {
		fmt.Fprintf(&b, "\n%s\n", cmd.tail)
	}
	return b.String()
}
