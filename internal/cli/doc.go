package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

var topics = []struct {
	name string
	text string
	doc  func() string
}{
	{"commands", "the commands of winch", docCommands},
	{"flags", "the flags of the commands", docFlags},
	{"exit-codes", "the exit codes of winch", docExitCodes},
	{"project", "winch.yaml, !include, and stages", text(docProject)},
	{"hosts", "hosts, groups, and the names that select hosts", text(docHosts)},
	{"recipes", "recipes and their uses", text(docRecipes)},
	{"steps", "the fields of a step, when, and loop", text(docSteps)},
	{"values", "vars: where a value is set, and which one wins", text(docValues)},
	{"expressions", "!expr, !tpl, and template files", text(docExpressions)},
	{"facts", "the facts of a host", text(docFacts)},
	{"handlers", "handlers and on_change", text(docHandlers)},
	{"secrets", "!secret, recipients, and the age key", text(docSecrets)},
}

func text(s string) func() string {
	return func() string { return s }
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

func runDoc(topic string, mods []*module.Module, stdout, stderr io.Writer) int {
	if topic == "" {
		fmt.Fprint(stdout, "topics:\n")
		for _, t := range topics {
			fmt.Fprintf(stdout, "  %-12s %s\n", t.name, t.text)
		}
		if len(mods) > 0 {
			fmt.Fprint(stdout, "\nmodules:\n")
			for _, m := range mods {
				fmt.Fprintf(stdout, "  %s\n", m.Name)
			}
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
	name, key, hasKey := strings.Cut(topic, ".")
	for _, m := range mods {
		if m.Name != name {
			continue
		}
		if !hasKey {
			fmt.Fprint(stdout, docModule(m))
			return exitOK
		}
		f := m.Field(key)
		if f == nil {
			var keys []string
			for _, f := range m.Fields {
				keys = append(keys, f.Name)
			}
			if s := value.Suggest(key, keys); s != "" {
				fmt.Fprintf(stderr, "winch doc: %s has no key %s; did you mean %s?\n", name, key, s)
			} else {
				fmt.Fprintf(stderr, "winch doc: %s has no key %s; run winch doc %s to see the keys\n", name, key, name)
			}
			return exitUsage
		}
		fmt.Fprintf(stdout, "%s.%s: %s\n\n%s\n", name, key, fieldType(f), f.Doc)
		return exitOK
	}
	if slices.Contains(module.Names, name) {
		fmt.Fprintf(stderr, "winch doc: %s: not implemented\n", name)
		return exitFailed
	}
	if s := value.Suggest(topic, append(names, module.Names...)); s != "" {
		fmt.Fprintf(stderr, "winch doc: unknown topic %s; did you mean %s?\n", topic, s)
	} else {
		fmt.Fprintf(stderr, "winch doc: unknown topic %s; run winch doc to see the topics\n", topic)
	}
	return exitUsage
}

func fieldType(f *module.Field) string {
	if f.Required {
		return f.Type.String() + ", required"
	}
	return f.Type.String()
}

func docModule(m *module.Module) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n%s\nfields:\n", m.Name, m.Doc)
	width := 0
	for _, f := range m.Fields {
		width = max(width, len(f.Name))
	}
	for _, f := range m.Fields {
		fmt.Fprintf(&b, "  %-*s  %s\n  %*s  %s\n", width, f.Name, fieldType(&f), width, "", f.Doc)
	}
	return b.String()
}
