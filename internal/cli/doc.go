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
	{"commands", "every command and its arguments", docCommands},
	{"flags", "every flag and the commands that take it", docFlags},
	{"exit-codes", "what each exit code means", docExitCodes},
	{"project", "winch.yaml and its keys, and !include", text(docProject)},
	{"stages", "steps in order across hosts, and what a failed host stops", text(docStages)},
	{"hosts", "hosts and groups", text(docHosts)},
	{"steps", "the fields of a step", text(docSteps)},
	{"handlers", "steps that run when a step changed something", text(docHandlers)},
	{"recipes", "steps that you use many times", text(docRecipes)},
	{"values", "where a value is set, and which one wins", text(docValues)},
	{"expressions", "!expr, !tpl, and template files", text(docExpressions)},
	{"facts", "what winch knows about a host", text(docFacts)},
	{"secrets", "encrypted values, the age key, and secrets in output", text(docSecrets)},
	{"plan", "what winch plan prints, and its marks", text(docPlan)},
	{"apply", "the question of winch apply, and what it prints", text(docApply)},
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
	b.WriteString("\nfor the flags of each command, run winch doc flags\n")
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
		if f.more != "" {
			fmt.Fprintf(&b, "  %s\n", strings.ReplaceAll(f.more, "\n", "\n  "))
		}
	}
	fmt.Fprintf(&b, "%-25s  all\n  show the usage of the command\n", "-h, --help")
	b.WriteString(`
A flag goes after the command. Give its value after a space or after =.
  winch plan --hosts web,db1 --set vars.nginx_port=8080
  winch plan --hosts=web,db1
--set can be given more than once, the other flags once.
`)
	return b.String()
}

func docExitCodes() string {
	codes := []struct {
		code int
		text string
	}{
		{exitOK, "success"},
		{exitFailed, "a host failed or could not be reached"},
		{exitChange, "winch plan --exit-code: there is something to change"},
		{exitUsage, "the project or the command line has an error, or apply had no\n     terminal and no --yes"},
	}
	var b strings.Builder
	b.WriteString("exit codes\n\n")
	for _, c := range codes {
		fmt.Fprintf(&b, "  %d  %s\n", c.code, c.text)
	}
	fmt.Fprintf(&b, "\nAfter %d, other hosts may have changed. After %d, no host has changed.\n", exitFailed, exitUsage)
	fmt.Fprintf(&b, "\nWhen two of these are true, winch exits with %d before %d, and with %d\nbefore %d.\n", exitUsage, exitFailed, exitFailed, exitChange)
	fmt.Fprintf(&b, "\nAnswering no to winch apply is not an error: winch exits with %d. When\na host failed in the plan, winch apply does not start, and exits with\n%d. Ctrl-C while winch makes the plan exits with %d too.\n", exitOK, exitFailed, exitFailed)
	fmt.Fprintf(&b, "\nwinch exec on one host exits with the exit code of the command, or\nwith %d when it could not run it, as ssh does.\n", exitExec)
	return b.String()
}

func runDoc(topic string, mods []*module.Module, stdout io.Writer, stderr *filter) int {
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
				stderr.errorf("winch doc: %s has no key %s; did you mean %s?", name, key, s)
			} else {
				stderr.errorf("winch doc: %s has no key %s; run winch doc %s to see the keys", name, key, name)
			}
			return exitUsage
		}
		fmt.Fprintf(stdout, "%s.%s: %s\n\n%s\n", name, key, fieldType(f), f.Doc)
		return exitOK
	}
	if slices.Contains(module.Names, name) {
		stderr.errorf("winch doc: %s: not implemented", name)
		return exitFailed
	}
	if s := value.Suggest(topic, append(names, module.Names...)); s != "" {
		stderr.errorf("winch doc: unknown topic %s; did you mean %s?", topic, s)
	} else {
		stderr.errorf("winch doc: unknown topic %s; run winch doc to see the topics", topic)
	}
	return exitUsage
}

func fieldType(f *module.Field) string {
	if f.Shown != "" {
		return f.Shown
	}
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
