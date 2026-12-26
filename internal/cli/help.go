package cli

import (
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
	b.WriteString("\nflags:\n")
	for _, f := range flags {
		fmt.Fprintf(&b, "  %-25s  %s\n", strings.TrimSpace(f.name+" "+f.arg), strings.Join(f.cmds, ", "))
	}
	fmt.Fprintf(&b, "  %-25s  all\n", "-h, --help")
	b.WriteString("\nrun winch <command> --help to see the flags of a command\n")
	b.WriteString("run winch doc for the documentation\n")
	return b.String()
}

func secretHelp(secret command) string {
	var b strings.Builder
	fmt.Fprintf(&b, "usage: winch secret %s\n\n%s\n\ncommands:\n", secret.args, secret.text)
	for _, c := range secretCommands {
		fmt.Fprintf(&b, "  %-10s %s\n", strings.TrimPrefix(c.name, "secret "), c.text)
	}
	b.WriteString("\nrun winch secret <command> --help to see the arguments of a command\n")
	return b.String()
}

func commandHelp(cmd command) string {
	var b strings.Builder
	switch {
	case cmd.help != "":
		fmt.Fprintf(&b, "%s\n\n%s\n", cmd.usage(), cmd.help)
	case cmd.more != "":
		fmt.Fprintf(&b, "%s\n\n%s\n%s\n", cmd.usage(), cmd.text, cmd.more)
	default:
		fmt.Fprintf(&b, "%s\n\n%s\n", cmd.usage(), cmd.text)
	}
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
