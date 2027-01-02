package cli

import (
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

type topic struct {
	name string
	text string
	doc  string
}

var topicGroups = []struct {
	name   string
	topics []topic
}{
	{"project files", []topic{
		{"project", "The project directory and the winch.yaml file", docProject},
		{"hosts", "Hosts, groups, and SSH access", docHosts},
		{"steps", "Steps, conditions, and loops", docSteps},
		{"stages", "Stages, rolling updates, and health checks", docStages},
		{"handlers", "Steps that run after a change, such as a reload", docHandlers},
		{"recipes", "Reusable groups of steps", docRecipes},
	}},
	{"values", []topic{
		{"values", "Variables for hosts, groups, and recipes", docValues},
		{"expressions", "Computed values (!expr) and templates (!tpl)", docExpressions},
		{"facts", "Values that winch gathers from each host", docFacts},
		{"secrets", "Encrypted values in the project", docSecrets},
	}},
	{"running", []topic{
		{"plan", "Output of winch plan", docPlan},
		{"apply", "Output of winch apply, confirmation, and failed steps", docApply},
	}},
}

func runDoc(topic string, mods []*module.Module, stdout io.Writer, stderr *stream) int {
	if topic == "" {
		fmt.Fprint(stdout, intro)
		for _, g := range topicGroups {
			fmt.Fprintf(stdout, "\n%s:\n", g.name)
			for _, t := range g.topics {
				fmt.Fprintf(stdout, "  %-12s %s\n", t.name, t.text)
			}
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
		fmt.Fprint(stdout, "\nRun winch doc <topic> or winch doc <module> for more information.\nFor a single field of a module, run winch doc file.mode.\nRun winch --help for a list of commands.\n")
		return exitOK
	}
	var names []string
	for _, g := range topicGroups {
		for _, t := range g.topics {
			if t.name == topic {
				fmt.Fprint(stdout, t.doc)
				return exitOK
			}
			names = append(names, t.name)
		}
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
				stderr.errorf("winch doc: the %s module has no field %s. Did you mean %s?", name, key, s)
			} else {
				stderr.errorf("winch doc: the %s module has no field %s. Run winch doc %s for a list of fields.", name, key, name)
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
		stderr.errorf("winch doc: unknown topic %q. Did you mean %q?", topic, s)
	} else {
		stderr.errorf("winch doc: unknown topic %q. Run winch doc for a list of topics.", topic)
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
