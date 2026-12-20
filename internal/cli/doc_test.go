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
			"-h, --help",
		}},
		{"exit-codes", []string{"  0 ", "  1 ", "  2 ", "  3 "}},
		{"project", []string{"!include", "name", "stages", "parallelism", "healthcheck", "stable", "timeout"}},
		{"hosts", []string{"address", "user", "groups", "vars"}},
		{"recipes", []string{"recipe: !include", "handlers", "vars"}},
		{"steps", []string{"name", "hosts", "when", "loop", "on_change", "item", "vars"}},
		{"values", []string{"--set vars.<name>=<value>", "!expr", "!tpl"}},
		{"expressions", []string{"!expr", "!tpl", "vars", "host", "hosts", "item",
			"quote(s)", "pgquote(s)", "mysqlquote(s)", "json(v)"}},
		{"facts", []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
			"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6"}},
		{"handlers", []string{"on_change"}},
		{"secrets", []string{"!secret", "recipients", "~/.config/winch/age.key", "WINCH_AGE_KEY"}},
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
