package cli

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

func mainHelp() string {
	var b strings.Builder
	b.WriteString("usage: winch <command> [flags] [arguments]\n\n")
	b.WriteString("winch configures Linux servers over SSH\n\ncommands:\n")
	for _, c := range commands {
		fmt.Fprintf(&b, "  %-10s %s\n", c.name, c.text)
	}
	b.WriteString("\nRun winch <command> --help for the flags of a command, and winch doc\nfor the documentation.\n")
	return b.String()
}

func secretHelp(secret command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: winch secret %s\n\n%s\n\ncommands:\n", secret.args, secret.help)
	for _, c := range secretCommands {
		fmt.Fprintf(&b, "  %-10s %s\n", strings.TrimPrefix(c.name, "secret "), c.text)
	}
	b.WriteString("\nRun winch secret <command> --help for the arguments and examples of a\ncommand.\n")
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
	}
	if cmd.tail != "" {
		fmt.Fprintf(&b, "\n%s\n", cmd.tail)
	}
	return b.String()
}
