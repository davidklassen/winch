package cli

import (
	"strings"
	"testing"
)

// Commands: winch doc without a topic lists the topics.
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

// Commands: winch doc <topic> shows the topic. Each topic has the
// commands, flags, messages, and terms listed here.
func TestDocTopics(t *testing.T) {
	tests := []struct {
		topic string
		has   []string
	}{
		{"commands", []string{
			"winch plan", "winch apply", "winch exec [flags] <hosts> -- <command>",
			"winch validate", "winch secret init",
			"show the plan, ask you to confirm it, and change the hosts",
			"winch secret encrypt [<path>]", "winch secret generate [<path>]",
			"winch secret decrypt [<path>]", "winch secret rekey",
			"winch doc [<topic> | <module>[.<field>]]", "winch version",
			`'hosts["db1.shop.com"].vars.db_password'`, "does not wait for a plan or an apply",
			"no newline", "26 letters and digits", "every file that has a secret", "winch doc secrets",
			"a pipe or a file", "all of stdin", "exit status 3", "winch doc flags",
		}},
		{"flags", []string{
			"--hosts <names>", "--stages <names>", "--set vars.<name>=<value>",
			"--user <name>", "--yes", "--exit-code", "--timeout <duration>",
			"-h, --help",
		}},
		{"exit-codes", []string{"  0 ", "  1 ", "  2 ", "  3 ", "with 255", "Answering no", "exits with 1, not 2", "does not start", "Ctrl-C"}},
		{"plan", []string{"  +  ", "  ~  ", "  -  ", "  ?  ", "  !  ", "known after", "runs every time",
			"3 hosts: 2 to change, 1 unchanged", "1 failed", "--exit-code", "! handler reload", "can be wrong",
			"will not run: it is no longer in the project", `counts its host as "to change"`, "waits for stage web", "does not change", "manage the same file",
			"by stage", "interrupted", "still running (30s)", "connecting", "sending the helper", "NO_COLOR", "TERM=dumb", "status line"}},
		{"apply", []string{"Apply these changes? [y/N]", "y or yes", "nothing changed", "When the plan shows no step", "winch then exits with 1", "not started means", "--yes", "terminal",
			"already in place", "checks", "64 KiB", "failed after 2 changes", "failed, no changes",
			"unreachable", "interrupted", "3 hosts: 1 changed, 2 unchanged", "at the same time",
			"apply did not start: 2 hosts failed in the plan", "--hosts", "not started", "interrupted, nothing changed", "names the stage",
			"still running (60s): CC main.o", "! handler reload", "the next winch apply runs the handler", "handlers that are pending", "pending handler reload removed"}},
		{"file", []string{"3 or 4 octal digits in quotes", "content", "template", "source", "owner", "group", "mode", "validate", "absent", "0644", "Symbolic links"}},
		{"cmd", []string{"command", "creates", "unless", "user", "dir", "timeout", "every apply", "sh -e", "10m"}},
		{"project", []string{"!include", "name", "stages", "winch doc stages"}},
		{"stages", []string{"parallelism", "A name cannot be a number", "--stages web", "its number", "before any host starts the next",
			"not started: web1.shop.com failed in stage web", "no new host starts", "steps or stages, not both",
			"healthcheck: {command: curl -sf http://localhost/, stable: 10s}", "stable ", "timeout ", "60s", "exit status 127", "The plan does not show the check", "stable included",
			"web1.shop.com: web: health check passed", "! health check", "health check: did not pass within 60s: exit status 7", "stage web no longer has a health check", "passed, but not for 10s within 60s",
			"health check waits for stage web", "pending health check removed"}},
		{"hosts", []string{"address", "user", "groups", "vars", "--user", "amd64 (x86_64) or arm64 (aarch64)",
			"sh, coreutils, and gzip", "sudo without a password", "/var/lib/winch",
			"ssh asks no questions", "ssh-add", "45 seconds", "ControlMaster", "exec works at any time", "a login that runs commands",
			"health checks that are still pending"}},
		{"recipes", []string{"recipe: !include", "handlers", "vars", "when the recipe is done", "site: blog"}},
		{"steps", []string{"name", "hosts", "when", "loop", "on_change", "item", "vars", "the handler runs once"}},
		{"values", []string{"--set vars.<name>=<value>", "!expr", "!tpl"}},
		{"expressions", []string{"!expr", "!tpl", "vars", "host", "hosts", "item",
			"quote(s)", "pgquote(s)", "mysqlquote(s)", "json(v)"}},
		{"facts", []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
			"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6"}},
		{"handlers", []string{"on_change", "runs once", "recipe is done", "at the end of the stage", "order they are written",
			"safe to run twice", "must follow a change", "no longer in the project", "--stages", "cannot use a recipe",
			"daemon-reload before", "waits for stage web, which this run leaves out", "no longer runs on this host", "winch exec", "so does its handler"}},
		{"secrets", []string{"make your age key and add its", "!secret", "recipients", "~/.config/winch/age.key", "WINCH_AGE_KEY",
			"(secret value changed)", "(line hidden: may hold a secret)", "/var/lib/winch", "base64", "(secret)",
			"in the output of commands", "winch secret generate vars.db_password", "winch secret decrypt vars.db_password",
			"winch secret rekey", "replaced vars.smtp_password in ../common.yaml", "If the last key is not in the", "a map in braces",
			"the last map that sets", "your age key cannot read the secrets of this project", "comments and its layout"}},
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
