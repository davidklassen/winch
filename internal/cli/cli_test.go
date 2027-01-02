package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/remote"
)

// canary is the plaintext of every secret of the test projects. No output
// of a test may show it.
const canary = "CANARY-7f3a"

func run(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runIn(t, "", args...)
}

func runIn(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	noHelpers := func() (map[string]remote.Helper, error) { return nil, nil }
	code = Run(t.Context(), args, strings.NewReader(stdin), &out, &errOut, "v0.6.0", noHelpers)
	for _, s := range []string{out.String(), errOut.String()} {
		if strings.Contains(s, canary) {
			t.Errorf("shows a secret: %s", s)
		}
	}
	return code, out.String(), errOut.String()
}

type errCase struct {
	args   []string
	stderr string
}

func checkErrors(t *testing.T, code int, cases []errCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			gotCode, stdout, stderr := run(t, c.args...)
			if gotCode != code {
				t.Errorf("exit code %d, want %d", gotCode, code)
			}
			if stdout != "" {
				t.Errorf("stdout %q, want nothing", stdout)
			}
			if stderr != c.stderr+"\n" {
				t.Errorf("stderr\n got %q\nwant %q", stderr, c.stderr+"\n")
			}
		})
	}
}

// Connection: a winch built with go install has no helpers. plan, apply,
// and exec fail and point to the install script.
func TestNoHelpers(t *testing.T) {
	const noHelper = "this winch was built with go install and cannot connect to hosts. Install winch with: curl -fsSL https://winchstack.app/install.sh | sh"
	inProject(t, map[string]string{"winch.yaml": shop})
	checkErrors(t, 1, []errCase{
		{[]string{"plan"}, "winch plan: " + noHelper},
		{[]string{"plan", "--hosts", "web,db1", "--stages", "web", "--set", "vars.port=80", "--set", "vars.name=a=b", "--set", "vars.empty=", "--user", "root", "--exit-code"}, "winch plan: " + noHelper},
		{[]string{"apply"}, "winch apply: " + noHelper},
		{[]string{"apply", "--yes", "--hosts", "web", "--stages", "db,web", "--set", "vars.php_version=\"8.0\"", "--user", "root"}, "winch apply: " + noHelper},
		{[]string{"exec", "web", "--", "uptime"}, "winch exec: " + noHelper},
		{[]string{"exec", "--timeout", "30s", "--user", "root", "web,db1", "--", "ls", "-l", "--yes", "--help", "-h"}, "winch exec: " + noHelper},
		{[]string{"exec", "web", "--timeout", "10m", "--", "ls"}, "winch exec: " + noHelper},
		{[]string{"exec", "web", "--timeout", "1h30m", "--", "ls"}, "winch exec: " + noHelper},
		{[]string{"exec", "web", "--timeout", "1000h", "--", "ls"}, "winch exec: " + noHelper},
		{[]string{"exec", "--timeout=90s", "--user=root", "web", "--", "uptime"}, "winch exec: " + noHelper},
		{[]string{"plan", "--hosts=web", "--stages=a,b", "--set=vars.x=1", "--user=root"}, "winch plan: " + noHelper},
		{[]string{"plan", "--user=--x"}, "winch plan: " + noHelper},
		{[]string{"plan", "--set", "vars.x1_=1"}, "winch plan: " + noHelper},
		{[]string{"exec", "web", "--", "--", "ls"}, "winch exec: " + noHelper},
	})
}

// Commands: a wrong command line exits 3 and says what is wrong.
func TestCommandLineErrors(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"foo"}, "winch: unknown command \"foo\". Run winch --help for usage."},
		{[]string{"fmt"}, "winch: unknown command \"fmt\". Run winch --help for usage."},
		{[]string{"plann"}, "winch: unknown command \"plann\". Did you mean \"plan\"?"},
		{[]string{"secrte", "init"}, "winch: unknown command \"secrte\". Did you mean \"secret\"?"},
		{[]string{"--hosts", "web", "plan"}, "winch: --hosts must come after the command. For example: winch plan --hosts web"},
		{[]string{"--yes", "apply"}, "winch: --yes must come after the command. For example: winch apply --yes"},
		{[]string{"--yes", "plan"}, "winch: --yes is only for apply"},
		{[]string{"--hosts", "web"}, "winch: --hosts must come after the command"},
		{[]string{"--foo"}, "winch: unknown flag --foo. Run winch --help for usage."},
		{[]string{"-v"}, "winch: unknown flag -v. Run winch --help for usage."},

		{[]string{"plan", "--host", "web"}, "winch plan: unknown flag --host. Did you mean --hosts?"},
		{[]string{"plan", "-hosts", "web"}, "winch plan: unknown flag -hosts. Did you mean --hosts?"},
		{[]string{"plan", "--foo"}, "winch plan: unknown flag --foo. Run winch plan --help for usage."},
		{[]string{"plan", "-x"}, "winch plan: unknown flag -x. Run winch plan --help for usage."},
		{[]string{"plan", "--foo=1"}, "winch plan: unknown flag --foo. Run winch plan --help for usage."},
		{[]string{"plan", "--host=web"}, "winch plan: unknown flag --host. Did you mean --hosts?"},
		{[]string{"apply", "--yes=true"}, "winch apply: --yes takes no value"},
		{[]string{"plan", "--exit-code="}, "winch plan: --exit-code takes no value"},
		{[]string{"plan", "--yes=true"}, "winch plan: --yes is only for apply"},
		{[]string{"version", "--foo"}, "winch version: unknown flag --foo. winch version takes no flags."},
		{[]string{"secret", "encrypt", "-x"}, "winch secret encrypt: unknown flag -x. winch secret encrypt takes no flags."},
		{[]string{"plan", "--"}, "winch plan: unexpected argument \"--\". Run winch plan --help for usage."},
		{[]string{"plan", "--", "x"}, "winch plan: unexpected argument \"--\". Run winch plan --help for usage."},
		{[]string{"plan", "--yes"}, "winch plan: --yes is only for apply"},
		{[]string{"apply", "--exit-code"}, "winch apply: --exit-code is only for plan"},
		{[]string{"plan", "--timeout", "5"}, "winch plan: --timeout is only for exec"},
		{[]string{"validate", "--hosts", "web"}, "winch validate: --hosts is only for plan and apply"},
		{[]string{"validate", "--user", "root"}, "winch validate: --user is only for plan, apply, and exec"},
		{[]string{"exec", "web", "--set", "vars.x=1", "--", "ls"}, "winch exec: --set is only for plan, apply, and validate"},
		{[]string{"exec", "--hosts", "web", "web", "--", "ls"}, "winch exec: --hosts is only for plan and apply"},
		{[]string{"secret", "encrypt", "--yes"}, "winch secret encrypt: --yes is only for apply"},
		{[]string{"version", "--user", "root"}, "winch version: --user is only for plan, apply, and exec"},

		{[]string{"plan", "extra"}, "winch plan: unexpected argument \"extra\". Run winch plan --help for usage."},
		{[]string{"apply", "--yes", "web"}, "winch apply: unexpected argument \"web\". Run winch apply --help for usage."},
		{[]string{"validate", "x"}, "winch validate: unexpected argument \"x\". Run winch validate --help for usage."},
		{[]string{"version", "extra"}, "winch version: unexpected argument \"extra\". Run winch version --help for usage."},
		{[]string{"doc", "hosts", "steps"}, "winch doc: unexpected argument \"steps\". Run winch doc --help for usage."},
	})
}

// Commands: a flag without a value, with a malformed value, or given
// twice is an error.
func TestFlagValues(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"plan", "--hosts"}, "winch plan: --hosts requires a value"},
		{[]string{"plan", "--hosts", ""}, "winch plan: --hosts requires a value"},
		{[]string{"plan", "--hosts", "web,,db1"}, "winch plan: --hosts \"web,,db1\" has an empty name"},
		{[]string{"plan", "--hosts", "web,"}, "winch plan: --hosts \"web,\" has an empty name"},
		{[]string{"apply", "--stages", ",web"}, "winch apply: --stages \",web\" has an empty name"},
		{[]string{"plan", "--stages"}, "winch plan: --stages requires a value"},
		{[]string{"plan", "--hosts", "web", "--hosts", "db1"}, "winch plan: --hosts cannot be repeated"},
		{[]string{"apply", "--yes", "--yes"}, "winch apply: --yes cannot be repeated"},
		{[]string{"plan", "--user"}, "winch plan: --user requires a value"},
		{[]string{"apply", "--user", "--yes"}, "winch apply: --user requires a value"},
		{[]string{"plan", "--hosts", "--exit-code"}, "winch plan: --hosts requires a value"},
		{[]string{"plan", "--user", ""}, "winch plan: --user requires a value"},

		{[]string{"plan", "--set"}, "winch plan: --set requires a value"},
		{[]string{"plan", "--set", "port=80"}, "winch plan: --set must be vars.<name>=<value>, not \"port=80\""},
		{[]string{"plan", "--set", "vars.port"}, "winch plan: --set must be vars.<name>=<value>, not \"vars.port\""},
		{[]string{"plan", "--set", "vars.=80"}, "winch plan: --set must be vars.<name>=<value>, not \"vars.=80\""},
		{[]string{"plan", "--set", "vars.Port=80"}, "winch plan: --set vars.Port=80: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--set", "vars.a.b=1"}, "winch plan: --set vars.a.b=1: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--set", "vars.1x=1"}, "winch plan: --set vars.1x=1: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--hosts="}, "winch plan: --hosts requires a value"},
		{[]string{"plan", "--hosts=web", "--hosts", "db"}, "winch plan: --hosts cannot be repeated"},
		{[]string{"plan", "--hosts=web,,db"}, "winch plan: --hosts \"web,,db\" has an empty name"},
		{[]string{"plan", "--set=port=1"}, "winch plan: --set must be vars.<name>=<value>, not \"port=1\""},

		{[]string{"exec", "--timeout"}, "winch exec: --timeout requires a value"},
		{[]string{"exec", "--timeout", "600", "web", "--", "ls"}, "winch exec: --timeout must be a duration, such as 90s or 10m, not \"600\""},
		{[]string{"exec", "--timeout", "abc", "web", "--", "ls"}, "winch exec: --timeout must be a duration, such as 90s or 10m, not \"abc\""},
		{[]string{"exec", "--timeout", "0s", "web", "--", "ls"}, "winch exec: --timeout must be greater than 0, not \"0s\""},
		{[]string{"exec", "--timeout", "0", "web", "--", "ls"}, "winch exec: --timeout must be greater than 0, not \"0\""},
		{[]string{"exec", "--timeout", "-5m", "web", "--", "ls"}, "winch exec: --timeout must be greater than 0, not \"-5m\""},
		{[]string{"exec", "--timeout", "1.5", "web", "--", "ls"}, "winch exec: --timeout must be a duration, such as 90s or 10m, not \"1.5\""},
		{[]string{"exec", "--timeout", "99999999999h", "web", "--", "ls"}, "winch exec: --timeout must be a duration, such as 90s or 10m, not \"99999999999h\""},
		{[]string{"exec", "--timeout=0s", "web", "--", "ls"}, "winch exec: --timeout must be greater than 0, not \"0s\""},
	})
}

// Commands: winch exec takes <hosts> -- <command>. Anything else is an error.
func TestExecForm(t *testing.T) {
	usage := ". Run winch exec --help for usage."
	checkErrors(t, 3, []errCase{
		{[]string{"exec"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "--", "uptime"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "", "--", "uptime"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "web"}, "winch exec: missing -- before the command. For example: winch exec web -- uptime"},
		{[]string{"exec", "web,db1", "uptime"}, "winch exec: missing -- before the command. For example: winch exec web,db1 -- uptime"},
		{[]string{"exec", "--user", "root", "web"}, "winch exec: missing -- before the command. For example: winch exec web -- uptime"},
		{[]string{"exec", "web", "--"}, "winch exec: missing <command> after --" + usage},
		{[]string{"exec", "web", "--", ""}, "winch exec: missing <command> after --" + usage},
		{[]string{"exec", "web", "db1", "--", "uptime"}, "winch exec: unexpected argument \"db1\"" + usage},
		{[]string{"exec", "web,,db1", "--", "uptime"}, "winch exec: <hosts> \"web,,db1\" has an empty name"},
	})
}

// Secrets: a winch secret command with a wrong argument or a malformed
// path is an error.
func TestSecretForm(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"secret"}, "winch secret: missing command. Run winch secret --help for usage."},
		{[]string{"secret", "foo"}, "winch secret: unknown command \"foo\". Run winch secret --help for usage."},
		{[]string{"secret", "encryp"}, "winch secret: unknown command \"encryp\". Did you mean \"encrypt\"?"},
		{[]string{"secret", "--yes"}, "winch secret: --yes is only for apply"},
		{[]string{"secret", "--hosts"}, "winch secret: --hosts is only for plan and apply"},
		{[]string{"secret", "--x"}, "winch secret: unknown flag --x. Run winch secret --help for usage."},
		{[]string{"secret", "decrypt", `vars.["a.b"]`}, `winch secret decrypt: path vars.["a.b"] has a dot before [`},
		{[]string{"secret", "init", "x"}, "winch secret init: unexpected argument \"x\". Run winch secret init --help for usage."},
		{[]string{"secret", "rekey", "x"}, "winch secret rekey: unexpected argument \"x\". Run winch secret rekey --help for usage."},
		{[]string{"secret", "encrypt", "vars.a", "vars.b"}, "winch secret encrypt: unexpected argument \"vars.b\". Run winch secret encrypt --help for usage."},
		{[]string{"secret", "decrypt", "vars..x"}, "winch secret decrypt: path vars..x has an empty key"},
		{[]string{"secret", "decrypt", ".x"}, "winch secret decrypt: path .x has an empty key"},
		{[]string{"secret", "decrypt", "x."}, "winch secret decrypt: path x. has an empty key"},
		{[]string{"secret", "decrypt", `x[""]`}, `winch secret decrypt: path x[""] has an empty key`},
		{[]string{"secret", "generate", "hosts[db1].x"}, `winch secret generate: path hosts[db1].x: a key in brackets must be written as ["<key>"]`},
		{[]string{"secret", "generate", `hosts["db1.x`}, `winch secret generate: path hosts["db1.x: a key in brackets must be written as ["<key>"]`},
		{[]string{"secret", "generate", `hosts["db1"]x`}, `winch secret generate: path hosts["db1"]x: a key in brackets must be written as ["<key>"]`},
		{[]string{"secret", "generate", `hosts]x`}, `winch secret generate: path hosts]x: a key in brackets must be written as ["<key>"]`},
	})
}

// Commands: winch version shows the version.
func TestVersion(t *testing.T) {
	code, stdout, stderr := run(t, "version")
	if code != 0 || stdout != "winch version v0.6.0\n" || stderr != "" {
		t.Errorf("got %d %q %q", code, stdout, stderr)
	}
}

// Commands: -h and --help show the usage of the command.
func TestHelp(t *testing.T) {
	tests := []struct {
		args   []string
		golden string
	}{
		{[]string{"--help"}, "winch.golden"},
		{[]string{"plan", "--help"}, "plan.golden"},
		{[]string{"-h"}, "winch.golden"},
		{[]string{"plan", "-h"}, "plan.golden"},
		{[]string{"secret", "-h"}, "secret.golden"},
		{[]string{"secret", "encrypt", "-h"}, "secret-encrypt.golden"},
		{[]string{"exec", "web", "-h", "--", "ls"}, "exec.golden"},
		{[]string{"validate", "--help"}, "validate.golden"},
		{[]string{"plan", "--foo", "--help"}, "plan.golden"},
		{[]string{"apply", "--help"}, "apply.golden"},
		{[]string{"exec", "--help"}, "exec.golden"},
		{[]string{"exec", "web", "--help", "--", "ls"}, "exec.golden"},
		{[]string{"validate", "--help"}, "validate.golden"},
		{[]string{"secret", "--help"}, "secret.golden"},
		{[]string{"secret", "init", "--help"}, "secret-init.golden"},
		{[]string{"secret", "encrypt", "--help"}, "secret-encrypt.golden"},
		{[]string{"secret", "generate", "--help"}, "secret-generate.golden"},
		{[]string{"secret", "decrypt", "--help"}, "secret-decrypt.golden"},
		{[]string{"secret", "rekey", "--help"}, "secret-rekey.golden"},
		{[]string{"doc", "--help"}, "doc.golden"},
		{[]string{"version", "--help"}, "version.golden"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.args, " "), func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join("testdata", "help", tt.golden))
			if err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := run(t, tt.args...)
			if code != 0 || stderr != "" {
				t.Errorf("got %d, stderr %q", code, stderr)
			}
			if stdout != string(want) {
				t.Errorf("stdout\n%s\nwant\n%s", stdout, want)
			}
		})
	}
}

// Commands: winch without a command is an error with exit code 3.
func TestNoCommand(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{nil, "winch: missing command. Run winch --help for usage."},
	})
}
