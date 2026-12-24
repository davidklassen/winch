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
	var out, errOut bytes.Buffer
	noHelpers := func() (map[string]remote.Helper, error) { return nil, nil }
	code = Run(t.Context(), args, strings.NewReader(""), &out, &errOut, "v0.6.0", noHelpers)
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

// Commands: every command and form that the spec names. The commands
// that this version does not implement yet fail with exit code 1.
func TestNotImplemented(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": shop})
	checkErrors(t, 1, []errCase{
		{[]string{"fmt"}, "winch fmt: not implemented"},
		{[]string{"secret", "init"}, "winch secret init: not implemented"},
		{[]string{"secret", "encrypt"}, "winch secret encrypt: not implemented"},
		{[]string{"secret", "encrypt", "vars.envfiles.conva.DEEPGRAM_API_KEY"}, "winch secret encrypt: not implemented"},
		{[]string{"secret", "generate", `hosts["db1.shop.com"].vars.x`}, "winch secret generate: not implemented"},
		{[]string{"secret", "generate"}, "winch secret generate: not implemented"},
		{[]string{"secret", "decrypt", `["a.b"]["c"].d`}, "winch secret decrypt: not implemented"},
		{[]string{"secret", "decrypt"}, "winch secret decrypt: not implemented"},
		{[]string{"secret", "rekey"}, "winch secret rekey: not implemented"},
	})
}

// Connection: a winch built with go install has no helpers. plan, apply,
// and exec fail and point to the install script.
func TestNoHelpers(t *testing.T) {
	const noHelper = "a winch built with go install cannot connect to hosts; install winch with curl -fsSL https://winchstack.app/install.sh | sh"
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
		{[]string{"foo"}, "winch: unknown command foo; run winch --help to see the commands"},
		{[]string{"plann"}, "winch: unknown command plann; did you mean plan?"},
		{[]string{"secrte", "init"}, "winch: unknown command secrte; did you mean secret?"},
		{[]string{"--hosts", "web", "plan"}, "winch: --hosts goes after the command, such as winch plan --hosts web"},
		{[]string{"--yes", "apply"}, "winch: --yes goes after the command, such as winch apply --yes"},
		{[]string{"--yes", "plan"}, "winch: --yes is only for apply"},
		{[]string{"--hosts", "web"}, "winch: --hosts goes after the command"},
		{[]string{"--foo"}, "winch: unknown flag --foo; run winch --help to see the flags"},
		{[]string{"-v"}, "winch: unknown flag -v; run winch --help to see the flags"},

		{[]string{"plan", "--host", "web"}, "winch plan: unknown flag --host; did you mean --hosts?"},
		{[]string{"plan", "-hosts", "web"}, "winch plan: unknown flag -hosts; did you mean --hosts?"},
		{[]string{"plan", "--foo"}, "winch plan: unknown flag --foo; run winch plan --help to see the flags"},
		{[]string{"plan", "-x"}, "winch plan: unknown flag -x; run winch plan --help to see the flags"},
		{[]string{"plan", "--foo=1"}, "winch plan: unknown flag --foo; run winch plan --help to see the flags"},
		{[]string{"plan", "--host=web"}, "winch plan: unknown flag --host; did you mean --hosts?"},
		{[]string{"apply", "--yes=true"}, "winch apply: --yes takes no value"},
		{[]string{"plan", "--exit-code="}, "winch plan: --exit-code takes no value"},
		{[]string{"plan", "--yes=true"}, "winch plan: --yes is only for apply"},
		{[]string{"fmt", "--foo"}, "winch fmt: unknown flag --foo; fmt takes no flags"},
		{[]string{"secret", "encrypt", "-x"}, "winch secret encrypt: unknown flag -x; secret encrypt takes no flags"},
		{[]string{"plan", "--"}, "winch plan: unexpected argument --; usage: winch plan [flags]"},
		{[]string{"plan", "--", "x"}, "winch plan: unexpected argument --; usage: winch plan [flags]"},
		{[]string{"plan", "--yes"}, "winch plan: --yes is only for apply"},
		{[]string{"apply", "--exit-code"}, "winch apply: --exit-code is only for plan"},
		{[]string{"plan", "--timeout", "5"}, "winch plan: --timeout is only for exec"},
		{[]string{"validate", "--hosts", "web"}, "winch validate: --hosts is only for plan and apply"},
		{[]string{"validate", "--user", "root"}, "winch validate: --user is only for plan, apply, and exec"},
		{[]string{"fmt", "--set", "vars.x=1"}, "winch fmt: --set is only for plan, apply, and validate"},
		{[]string{"exec", "web", "--set", "vars.x=1", "--", "ls"}, "winch exec: --set is only for plan, apply, and validate"},
		{[]string{"exec", "--hosts", "web", "web", "--", "ls"}, "winch exec: --hosts is only for plan and apply"},
		{[]string{"secret", "encrypt", "--yes"}, "winch secret encrypt: --yes is only for apply"},
		{[]string{"version", "--user", "root"}, "winch version: --user is only for plan, apply, and exec"},

		{[]string{"plan", "extra"}, "winch plan: unexpected argument extra; usage: winch plan [flags]"},
		{[]string{"apply", "--yes", "web"}, "winch apply: unexpected argument web; usage: winch apply [flags]"},
		{[]string{"validate", "x"}, "winch validate: unexpected argument x; usage: winch validate [flags]"},
		{[]string{"fmt", "winch.yaml"}, "winch fmt: unexpected argument winch.yaml; usage: winch fmt"},
		{[]string{"version", "extra"}, "winch version: unexpected argument extra; usage: winch version"},
		{[]string{"doc", "commands", "flags"}, "winch doc: unexpected argument flags; usage: winch doc [<topic> | <module>[.<key>]]"},
	})
}

// Commands: the form of each flag value.
func TestFlagValues(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"plan", "--hosts"}, "winch plan: --hosts needs a value"},
		{[]string{"plan", "--hosts", ""}, "winch plan: --hosts needs a value"},
		{[]string{"plan", "--hosts", "web,,db1"}, "winch plan: --hosts web,,db1 has an empty name"},
		{[]string{"plan", "--hosts", "web,"}, "winch plan: --hosts web, has an empty name"},
		{[]string{"apply", "--stages", ",web"}, "winch apply: --stages ,web has an empty name"},
		{[]string{"plan", "--stages"}, "winch plan: --stages needs a value"},
		{[]string{"plan", "--hosts", "web", "--hosts", "db1"}, "winch plan: --hosts is given twice"},
		{[]string{"apply", "--yes", "--yes"}, "winch apply: --yes is given twice"},
		{[]string{"plan", "--user"}, "winch plan: --user needs a value"},
		{[]string{"apply", "--user", "--yes"}, "winch apply: --user needs a value"},
		{[]string{"plan", "--hosts", "--exit-code"}, "winch plan: --hosts needs a value"},
		{[]string{"plan", "--user", ""}, "winch plan: --user needs a value"},

		{[]string{"plan", "--set"}, "winch plan: --set needs a value"},
		{[]string{"plan", "--set", "port=80"}, "winch plan: --set port=80 is not of the form vars.<name>=<value>"},
		{[]string{"plan", "--set", "vars.port"}, "winch plan: --set vars.port is not of the form vars.<name>=<value>"},
		{[]string{"plan", "--set", "vars.=80"}, "winch plan: --set vars.=80 is not of the form vars.<name>=<value>"},
		{[]string{"plan", "--set", "vars.Port=80"}, "winch plan: --set vars.Port=80: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--set", "vars.a.b=1"}, "winch plan: --set vars.a.b=1: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--set", "vars.1x=1"}, "winch plan: --set vars.1x=1: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit"},
		{[]string{"plan", "--hosts="}, "winch plan: --hosts needs a value"},
		{[]string{"plan", "--hosts=web", "--hosts", "db"}, "winch plan: --hosts is given twice"},
		{[]string{"plan", "--hosts=web,,db"}, "winch plan: --hosts web,,db has an empty name"},
		{[]string{"plan", "--set=port=1"}, "winch plan: --set port=1 is not of the form vars.<name>=<value>"},

		{[]string{"exec", "--timeout"}, "winch exec: --timeout needs a value"},
		{[]string{"exec", "--timeout", "600", "web", "--", "ls"}, "winch exec: --timeout 600 is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "abc", "web", "--", "ls"}, "winch exec: --timeout abc is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "0s", "web", "--", "ls"}, "winch exec: --timeout 0s is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "0", "web", "--", "ls"}, "winch exec: --timeout 0 is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "-5m", "web", "--", "ls"}, "winch exec: --timeout -5m is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "1.5", "web", "--", "ls"}, "winch exec: --timeout 1.5 is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout", "99999999999h", "web", "--", "ls"}, "winch exec: --timeout 99999999999h is not a duration above zero, such as 90s or 10m"},
		{[]string{"exec", "--timeout=0s", "web", "--", "ls"}, "winch exec: --timeout 0s is not a duration above zero, such as 90s or 10m"},
	})
}

// Connection: the form winch exec <hosts> -- <command>.
func TestExecForm(t *testing.T) {
	usage := "; usage: winch exec [flags] <hosts> -- <command>"
	checkErrors(t, 3, []errCase{
		{[]string{"exec"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "--", "uptime"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "", "--", "uptime"}, "winch exec: missing <hosts>" + usage},
		{[]string{"exec", "web"}, "winch exec: missing --; put the command after it, such as winch exec web -- uptime"},
		{[]string{"exec", "web,db1", "uptime"}, "winch exec: missing --; put the command after it, such as winch exec web,db1 -- uptime"},
		{[]string{"exec", "--user", "root", "web"}, "winch exec: missing --; put the command after it, such as winch exec web -- uptime"},
		{[]string{"exec", "web", "--"}, "winch exec: missing <command> after --" + usage},
		{[]string{"exec", "web", "--", ""}, "winch exec: missing <command> after --" + usage},
		{[]string{"exec", "web", "db1", "--", "uptime"}, "winch exec: unexpected argument db1" + usage},
		{[]string{"exec", "web,,db1", "--", "uptime"}, "winch exec: hosts web,,db1 has an empty name"},
	})
}

// Secrets: the forms of the winch secret commands and their paths.
func TestSecretForm(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{[]string{"secret"}, "winch secret: missing command; usage: winch secret init | encrypt | generate | decrypt | rekey"},
		{[]string{"secret", "foo"}, "winch secret: unknown command foo; run winch secret --help to see the commands"},
		{[]string{"secret", "encryp"}, "winch secret: unknown command encryp; did you mean encrypt?"},
		{[]string{"secret", "--yes"}, "winch secret: --yes is only for apply"},
		{[]string{"secret", "--hosts"}, "winch secret: --hosts is only for plan and apply"},
		{[]string{"secret", "--x"}, "winch secret: unknown flag --x; usage: winch secret init | encrypt | generate | decrypt | rekey"},
		{[]string{"secret", "decrypt", `vars.["a.b"]`}, `winch secret decrypt: path vars.["a.b"] has a dot before [`},
		{[]string{"secret", "init", "x"}, "winch secret init: unexpected argument x; usage: winch secret init"},
		{[]string{"secret", "rekey", "x"}, "winch secret rekey: unexpected argument x; usage: winch secret rekey"},
		{[]string{"secret", "encrypt", "vars.a", "vars.b"}, "winch secret encrypt: unexpected argument vars.b; usage: winch secret encrypt [<path>]"},
		{[]string{"secret", "decrypt", "vars..x"}, "winch secret decrypt: path vars..x has an empty key"},
		{[]string{"secret", "decrypt", ".x"}, "winch secret decrypt: path .x has an empty key"},
		{[]string{"secret", "decrypt", "x."}, "winch secret decrypt: path x. has an empty key"},
		{[]string{"secret", "decrypt", `x[""]`}, `winch secret decrypt: path x[""] has an empty key`},
		{[]string{"secret", "generate", "hosts[db1].x"}, `winch secret generate: path hosts[db1].x has a bracket that is not ["<key>"]`},
		{[]string{"secret", "generate", `hosts["db1.x`}, `winch secret generate: path hosts["db1.x has a bracket that is not ["<key>"]`},
		{[]string{"secret", "generate", `hosts["db1"]x`}, `winch secret generate: path hosts["db1"]x has a bracket that is not ["<key>"]`},
		{[]string{"secret", "generate", `hosts]x`}, `winch secret generate: path hosts]x has a bracket that is not ["<key>"]`},
	})
}

// Commands: winch version shows the version.
func TestVersion(t *testing.T) {
	code, stdout, stderr := run(t, "version")
	if code != 0 || stdout != "winch version v0.6.0\n" || stderr != "" {
		t.Errorf("got %d %q %q", code, stdout, stderr)
	}
}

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
		{[]string{"fmt", "--help"}, "fmt.golden"},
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

func TestNoCommand(t *testing.T) {
	checkErrors(t, 3, []errCase{
		{nil, "winch: missing command; usage: winch <command> [flags] [arguments]"},
	})
}
