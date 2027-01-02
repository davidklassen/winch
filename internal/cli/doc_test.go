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
	for _, topic := range []string{"project", "stages", "hosts", "recipes",
		"steps", "values", "expressions", "facts", "handlers", "secrets", "plan", "apply"} {
		if !strings.Contains(stdout, "  "+topic+" ") {
			t.Errorf("index has no topic %s:\n%s", topic, stdout)
		}
	}
}

// Commands: winch doc <topic> shows the topic. Each topic has the
// names and the lines of winch's output listed here.
func TestDocTopics(t *testing.T) {
	tests := []struct {
		topic string
		has   []string
	}{
		{"plan", []string{"  +  ", "  ~  ", "  -  ", "  ?  ", "  !  ", "! login test", "known after", "runs every time",
			"3 hosts: 2 to change, 1 unchanged", "1 failed", "--exit-code", "! handler reload",
			"will not run: it is no longer in the project", "waits for stage web, which is not selected",
			"interrupted", "still running (30s)", "connecting", "sending the helper", "NO_COLOR", "TERM=dumb"}},
		{"apply", []string{"Apply these changes? [y/N]", "nothing changed", "--yes",
			"already in place", "failed after 2 changes", "failed, no changes",
			"unreachable", "interrupted", "3 hosts: 1 changed, 2 unchanged",
			"apply did not start: 2 hosts failed in the plan", "--hosts", "not started",
			"still running (60s): CC main.o", "! handler reload", "pending handler reload removed",
			"web1.shop.com: login test passed", "web1.shop.com: put the access files back", "web1.shop.com: login test: ",
			"the login still fails after winch put the access files back: ",
			"sshd no longer listens on port 22, which your SSH config uses.\n    List both ports in sshd's config for one run, then change the port in your SSH config.",
			"! login test", "not started: web1.shop.com failed in the login test", "interrupted again: the timer puts the access files back on web1.shop.com"}},
		{"file", []string{"content", "template", "source", "owner", "group", "mode", "validate", "absent"}},
		{"cmd", []string{"command", "creates", "unless", "user", "dir", "timeout"}},
		{"project", []string{"!include", "name", "hosts", "groups", "vars", "steps", "stages", "handlers", "recipients", "ssh_config"}},
		{"stages", []string{"parallelism", "--stages", "healthcheck", "stable", "timeout",
			"not started: web1.shop.com failed in stage web",
			"web1.shop.com: web: health check passed", "! health check", "health check: did not pass within 60s: exit status 7",
			"stage web no longer has a health check", "passed, but not for 10s within 60s",
			"health check waits for stage web, which is not selected", "pending health check removed"}},
		{"hosts", []string{"address", "user", "groups", "vars", "--user", "--hosts", "ssh_config", "/var/lib/winch", "login test"}},
		{"recipes", []string{"recipe: !include", "handlers", "vars"}},
		{"steps", []string{"name", "hosts", "when", "loop", "on_change", "item", "vars"}},
		{"values", []string{"--set vars.<name>=<value>", "!expr", "!tpl"}},
		{"expressions", []string{"!expr", "!tpl", "vars", "host", "hosts", "item",
			"quote(s)", "pgquote(s)", "mysqlquote(s)", "json(v)"}},
		{"facts", []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
			"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6"}},
		{"handlers", []string{"on_change", "--stages", "winch exec", "! handler reload",
			"will not run: it is no longer in the project", "waits for stage web, which is not selected",
			"no longer runs on this host"}},
		{"secrets", []string{"!secret", "recipients", "~/.config/winch/age.key", "WINCH_AGE_KEY",
			"(secret value changed)", "(line hidden: may contain a secret)", "/var/lib/winch", "(secret)",
			"winch secret init", "winch secret encrypt vars.db_password",
			"winch secret generate vars.db_password", "winch secret decrypt vars.db_password",
			"winch secret rekey", "replaced vars.smtp_password in ../common.yaml",
			"the error is hidden because the expression references a secret"}},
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
		{[]string{"doc", "foo"}, "winch doc: unknown topic \"foo\". Run winch doc for a list of topics."},
		{[]string{"doc", "fact"}, "winch doc: unknown topic \"fact\". Did you mean \"facts\"?"},
	})
}
