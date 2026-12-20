package cli

import (
	"strings"
	"testing"
)

// winch doc without a topic lists the topics.
func TestDocIndex(t *testing.T) {
	code, stdout, stderr := run(t, "doc")
	if code != 0 || stderr != "" {
		t.Fatalf("got %d, stderr %q", code, stderr)
	}
	for _, topic := range []string{"commands", "flags", "exit-codes", "project", "hosts", "recipes",
		"steps", "values", "expressions", "facts", "handlers", "secrets"} {
		if !strings.Contains(stdout, "  "+topic+" ") {
			t.Errorf("index has no topic %s:\n%s", topic, stdout)
		}
	}
}

// The topics name every command, flag, and exit code of the spec.
func TestDocTopics(t *testing.T) {
	tests := []struct {
		topic string
		has   []string
	}{
		{"commands", []string{
			"winch plan", "winch apply", "winch exec [flags] <hosts> -- <command>",
			"winch validate", "winch fmt", "winch secret init",
			"show the plan, ask to approve it, and change the hosts",
			"winch secret encrypt [<path>]", "winch secret generate [<path>]",
			"winch secret decrypt [<path>]", "winch secret rekey",
			"winch doc [<topic> | <module>[.<key>]]", "winch version",
			`hosts["db1.shop.com"].vars`,
		}},
		{"flags", []string{
			"--hosts <names>", "--stages <names>", "--set vars.<name>=<value>",
			"--user <name>", "--yes", "--exit-code", "--timeout <duration>",
			"-h, --help", "plan, apply, validate", "--hosts=web",
		}},
		{"exit-codes", []string{"  0 ", "  1 ", "  2 ", "  3 ", "3, 1, 2, 0"}},
		{"project", []string{"!include", "name is required", "A relative path in a project file", "stages",
			"parallelism", "healthcheck", "stable", "timeout", "YAML 1.2", "merge keys", "1h30m", `"." "_"`, "shorter than timeout", "A key cannot have a"}},
		{"hosts", []string{"address", "user", "groups", "web,db1", "matches nothing is", "without hosts", "Spaces around a comma", "the same name", "A group in groups that no host is in"}},
		{"recipes", []string{"recipe: !include", "handlers", "defaults", "more than once", "even on one host"}},
		{"steps", []string{"name", "hosts", "when", "loop", "on_change", "item", "loop: []",
			"one module or one recipe", "with the values of the recipe or project"}},
		{"values", []string{"six places", "--set vars.<name>=<value>", "list of maps", "vars[item]",
			"has no value on", "nothing reads", "cycle", "limit the step with hosts", "give it one, or remove it", "template: !tpl", "also covers a step with when", "can read any value"}},
		{"expressions", []string{"!expr", "!tpl", "vars", "host", "hosts", "item", "nil", "quote",
			"pgquote(s)", "mysqlquote(s)", "NO_BACKSLASH_ESCAPES", "json", "now()", "$env", "map[a:x b:1]", "values and toPairs use the same", "did you mean vars?"}},
		{"facts", []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
			"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6", "load error", "groups, vars, and facts", "host.facts.os.version == 13", "even hosts outside --hosts"}},
		{"handlers", []string{"on_change", "of the project", "declared", "A step of a module can have"}},
		{"secrets", []string{"!secret", "recipients", "~/.config/winch/age.key", "WINCH_AGE_KEY",
			"age-plugin-yubikey", "(secret)", "the project has secrets, and there is no age key", "so its error is not shown", "ask a member to run winch secret rekey",
			"--touch-policy cached", "a touch for each secret", "is an age file", "including a key of an age",
			"So is a map key computed from"}},
	}
	for _, tt := range tests {
		t.Run(tt.topic, func(t *testing.T) {
			code, stdout, stderr := run(t, "doc", tt.topic)
			if code != 0 || stderr != "" {
				t.Fatalf("got %d, stderr %q", code, stderr)
			}
			for _, s := range tt.has {
				if !strings.Contains(stdout, s) {
					t.Errorf("topic has no %q", s)
				}
			}
		})
	}
}

func TestDocUnknownTopic(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"doc", "foo"}, "winch doc: unknown topic foo; run winch doc to see the topics"},
		{[]string{"doc", "flag"}, "winch doc: unknown topic flag; did you mean flags?"},
	})
}

// The descriptions in the commands topic start in one column.
func TestDocCommandsColumn(t *testing.T) {
	_, stdout, _ := run(t, "doc", "commands")
	cols := map[int]bool{}
	for line := range strings.SplitSeq(stdout, "\n") {
		if !strings.HasPrefix(line, "  winch ") {
			continue
		}
		form := strings.Index(line[2:], "  ") + 2
		cols[form+len(line[form:])-len(strings.TrimLeft(line[form:], " "))] = true
	}
	if len(cols) != 1 {
		t.Errorf("descriptions start in columns %v:\n%s", cols, stdout)
	}
}
