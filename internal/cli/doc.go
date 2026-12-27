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
	{"stages", "steps that all hosts finish before the next ones start; health checks", text(docStages)},
	{"hosts", "hosts and groups", text(docHosts)},
	{"steps", "the fields of a step", text(docSteps)},
	{"handlers", "steps that run after a change, such as a reload", text(docHandlers)},
	{"recipes", "a group of steps that you can use many times", text(docRecipes)},
	{"values", "where a variable is set, and which value wins", text(docValues)},
	{"expressions", "!expr, !tpl, and template files", text(docExpressions)},
	{"facts", "what winch knows about a host", text(docFacts)},
	{"secrets", "encrypted values, the age key, and secrets in output", text(docSecrets)},
	{"plan", "how to read the output of winch plan", text(docPlan)},
	{"apply", "what winch apply asks and prints, and what a failed step stops", text(docApply)},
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

	var b strings.Builder
	b.WriteString("commands\n\n")
	for _, c := range rows {
		fmt.Fprintf(&b, "  %-*s  %s\n", width, commandForm(c), c.text)
	}
	b.WriteString(docCommandsMore)
	return b.String()
}

const docCommandsMore = `
Run winch <command> --help for the flags and examples of a command,
and winch doc flags for all flags.

winch exec
  With several hosts, winch prints the output host by host, in the
  order of the project. Each host gets all of stdin. When the command
  fails on a host, winch prints a line such as
  "web1.shop.com: exit status 3" on stderr.
  The command reads stdin only from a pipe or a file. At a terminal it
  gets no input.
  exec does not wait for a plan or an apply that runs on the host.

winch secret encrypt, generate, decrypt
  <path> is the keys that lead to a value, from the top of winch.yaml,
  joined by dots, such as vars.db_password. A key that has a dot goes
  in brackets and quotes. Put the path in single quotes then:
    winch secret decrypt 'hosts["db1.shop.com"].vars.db_password'
  Run winch doc secrets for more about paths and about what winch
  writes.
  Without a path, encrypt and generate print the !secret line and
  write nothing, and decrypt reads a !secret line from stdin.
  encrypt reads the value from stdin. At a terminal, it asks for the
  value twice and does not show what you type.
  generate makes a password of 26 letters and digits.
  decrypt prints the value exactly as it is, with no newline after it.

winch secret rekey
  rekey rewrites every file that has a secret: winch.yaml and the
  files that it includes. When it cannot read a secret, it changes no
  file. When you interrupt it while it writes, run it again.
`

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
	fmt.Fprintf(&b, "\nAfter %d, no host has changed. After %d, other hosts may have changed.\n", exitUsage, exitFailed)
	fmt.Fprintf(&b, "\nwinch plan --exit-code exits with %d, not %d, when a host failed.\n", exitFailed, exitChange)
	fmt.Fprintf(&b, "\nAnswering no to winch apply is not an error: winch exits with %d. When\na host failed in the plan, winch apply does not start, and exits with\n%d. After Ctrl-C during the plan or the apply, winch exits with %d.\n", exitOK, exitFailed, exitFailed)
	fmt.Fprintf(&b, "\nwinch exec on one host exits with the exit code of the command, or\nwith %d when it could not run it, as ssh does.\n", exitExec)
	return b.String()
}

func runDoc(topic string, mods []*module.Module, stdout io.Writer, stderr *stream) int {
	if topic == "" {
		fmt.Fprint(stdout, "topics:\n")
		for _, t := range topics {
			fmt.Fprintf(stdout, "  %-12s %s\n", t.name, t.text)
		}
		if len(mods) > 0 {
			fmt.Fprint(stdout, "\nmodules:\n")
			width := 0
			for _, m := range mods {
				width = max(width, len(m.Name))
			}
			for _, m := range mods {
				fmt.Fprintf(stdout, "  %-*s   %s\n", width, m.Name, m.Text)
			}
		}
		fmt.Fprint(stdout, "\nRun winch doc <topic> or winch doc <module>. winch doc file.mode shows\none field of a module.\n")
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
				stderr.errorf("winch doc: %s has no field %s; did you mean %s?", name, key, s)
			} else {
				stderr.errorf("winch doc: %s has no field %s; run winch doc %s to see the fields", name, key, name)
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
