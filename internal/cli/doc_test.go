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
	for _, topic := range []string{"commands", "flags", "exit-codes", "project", "stages", "hosts", "recipes",
		"steps", "values", "expressions", "facts", "handlers", "secrets", "plan", "apply"} {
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
			"winch validate", "winch secret init",
			"show the plan, ask to approve it, and change the hosts",
			"winch secret encrypt [<path>]", "winch secret generate [<path>]",
			"winch secret decrypt [<path>]", "winch secret rekey",
			"winch doc [<topic> | <module>[.<key>]]", "winch version",
			`hosts["db1.shop.com"].vars`, "while a plan or an apply runs",
			"a pipe or a file", "all of stdin", "exit status 3", "--yes", "winch doc apply",
		}},
		{"flags", []string{
			"--hosts <names>", "--stages <names>", "--set vars.<name>=<value>",
			"--user <name>", "--yes", "--exit-code", "--timeout <duration>",
			"-h, --help",
		}},
		{"exit-codes", []string{"  0 ", "  1 ", "  2 ", "  3 ", "with 255", "Answering no", "3 before 1", "does not start", "Ctrl-C"}},
		{"plan", []string{"  +  ", "  ~  ", "  -  ", "  ?  ", "  !  ", "known after", "runs every time",
			"3 hosts: 2 to change, 1 unchanged", "1 failed", "--exit-code", "! handler reload", "can be wrong",
			"will not run: it is no longer in the project", "stage web is no longer in the project", "recipe nginx no longer runs on this host", "counts as unchanged", "waits for stage web", "does not change", "manage the same file",
			"by stage", "interrupted", "still running (30s)", "connecting", "sending the helper", "NO_COLOR", "TERM=dumb", "status line"}},
		{"apply", []string{"Apply these changes? [y/N]", "y or yes", "nothing changed", "--yes", "terminal",
			"already in place", "checks", "64 KiB", "failed after 2 changes", "failed, no changes",
			"unreachable", "interrupted", "3 hosts: 1 changed, 2 unchanged", "at the same time",
			"apply did not start: 2 hosts failed in the plan", "--hosts", "not started", "interrupted, nothing changed", "names the stage",
			"still running (60s): CC main.o", "! handler reload", "the next run runs it", "handlers that are pending", "pending handler reload removed"}},
		{"file", []string{"content", "template", "source", "owner", "group", "mode", "validate", "absent", "0644", "Symbolic links"}},
		{"cmd", []string{"command", "creates", "unless", "user", "dir", "timeout", "every apply", "sh -e", "10m"}},
		{"project", []string{"!include", "name", "stages", "winch doc stages"}},
		{"stages", []string{"parallelism", "A name cannot be a number", "--stages web", "its number", "before any host starts the next",
			"not started: web1.shop.com failed in stage web", "no new host starts", "steps or stages, not both"}},
		{"hosts", []string{"address", "user", "groups", "vars", "--user", "amd64 or arm64",
			"sh, coreutils, and gzip", "sudo without a password", "/var/lib/winch",
			"ssh asks no questions", "ssh-add", "45 seconds", "ControlMaster", "exec works at any time", "a login that runs commands"}},
		{"recipes", []string{"recipe: !include", "handlers", "vars", "at the end of that use"}},
		{"steps", []string{"name", "hosts", "when", "loop", "on_change", "item", "vars", "the handler runs once"}},
		{"values", []string{"--set vars.<name>=<value>", "!expr", "!tpl"}},
		{"expressions", []string{"!expr", "!tpl", "vars", "host", "hosts", "item",
			"quote(s)", "pgquote(s)", "mysqlquote(s)", "json(v)"}},
		{"facts", []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
			"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6"}},
		{"handlers", []string{"on_change", "runs once", "recipe is done", "at the end of the stage", "order they are written",
			"safe to run twice", "must follow a change", "no longer in the project", "--stages", "cannot use a recipe",
			"daemon-reload before", "waits for stage web, which this run leaves out", "no longer runs on this host", "winch exec", "so does its handler"}},
		{"secrets", []string{"!secret", "recipients", "~/.config/winch/age.key", "WINCH_AGE_KEY",
			"(secret value changed)", "(line hidden: may hold a secret)", "/var/lib/winch", "base64", "(secret)",
			"what a host sends back", "the old lines of a file"}},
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

// winch doc stages does not show healthcheck while a project with it
// fails with not implemented.
func TestDocStagesWithoutHealthcheck(t *testing.T) {
	if strings.Contains(docStages, "healthcheck") {
		t.Errorf("winch doc stages shows healthcheck")
	}
}
