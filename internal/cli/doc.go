package cli

import (
	"fmt"
	"io"
	"strings"
)

var topics = []struct {
	name string
	text string
	doc  func() string
}{
	{"commands", "the commands of winch", docCommands},
	{"flags", "the flags of the commands", docFlags},
	{"exit-codes", "the exit codes of winch", docExitCodes},
}

func docCommands() string {
	var rows []command
	for _, c := range commands {
		switch c.name {
		case "secret":
			rows = append(rows, secretCommands...)
		default:
			rows = append(rows, c)
		}
	}
	width := 0
	for _, c := range rows {
		width = max(width, len(commandForm(c)))
	}

	var b, more strings.Builder
	b.WriteString("commands\n\n")
	for _, c := range rows {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, commandForm(c), c.text)
		if c.more != "" {
			fmt.Fprintf(&more, "\nwinch %s\n  %s\n", c.name, strings.ReplaceAll(c.more, "\n", "\n  "))
		}
	}
	b.WriteString(more.String())
	b.WriteString("\nthe flags of each command: winch doc flags\n")
	return b.String()
}

func commandForm(c command) string {
	return strings.TrimSpace("winch " + c.name + " " + c.args)
}

func docFlags() string {
	var b strings.Builder
	b.WriteString("flags\n\n")
	for _, f := range flags {
		fmt.Fprintf(&b, "%-25s  %s\n  %s\n", strings.TrimSpace(f.name+" "+f.arg), strings.Join(f.cmds, ", "), f.text)
	}
	fmt.Fprintf(&b, "%-25s  all\n  show the usage of the command\n", "-h, --help")
	b.WriteString(`
a flag goes after the command; its value follows it, or comes after =:
  winch plan --hosts web,db1 --set vars.nginx_port=8080
  winch plan --hosts=web,db1
a flag on a command that does not take it is an error
--set can be given more than once; the other flags once
a variable name has only lowercase letters, digits, and _, and does not
start with a digit
a name in --hosts or --stages that matches nothing is an error
`)
	return b.String()
}

func docExitCodes() string {
	codes := []struct {
		code int
		text string
	}{
		{exitOK, "success"},
		{exitFailed, "a host failed or was unreachable"},
		{exitChange, "plan --exit-code: the plan has a change"},
		{exitUsage, "the project or the command line is wrong, or apply has no terminal and no --yes; nothing changed"},
	}
	var b strings.Builder
	b.WriteString("exit codes\n\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "  %d  %s\n", c.code, c.text)
	}
	fmt.Fprintf(&b, "\nwhen more than one applies, the first of %d, %d, %d, %d wins\n", exitUsage, exitFailed, exitChange, exitOK)
	return b.String()
}

func runDoc(topic string, stdout, stderr io.Writer) int {
	if topic == "" {
		fmt.Fprint(stdout, "topics:\n")
		for _, t := range topics {
			fmt.Fprintf(stdout, "  %-12s %s\n", t.name, t.text)
		}
		return exitOK
	}
	var names []string
	for _, t := range topics {
		if t.name == topic {
			fmt.Fprint(stdout, t.doc())
			return exitOK
		}
		names = append(names, t.name)
	}
	if s := suggest(topic, names); s != "" {
		fmt.Fprintf(stderr, "winch doc: unknown topic %s; did you mean %s?\n", topic, s)
	} else {
		fmt.Fprintf(stderr, "winch doc: unknown topic %s; run winch doc to see the topics\n", topic)
	}
	return exitUsage
}
