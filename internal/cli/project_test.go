package cli

import (
	"bytes"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/module"
)

// inProject runs the test in a new folder with the files.
func inProject(t *testing.T, files map[string]string) {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
}

// shop has hosts and stages, and reads every variable that the tests set
// with --set.
const shop = `name: shop
hosts:
  web1: {groups: [web]}
  db1: {groups: [db]}
vars:
  used: !expr '[vars.port, vars.name, vars.empty, vars.x, vars.y, vars.php_version, vars.x1_, keys(host.vars)]'
stages:
  - {name: db, steps: []}
  - {name: web, steps: []}
  - {name: a, steps: []}
  - {name: b, steps: []}
`

// Commands: winch validate loads the project.
func TestValidate(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": shop})
	code, stdout, stderr := run(t, "validate")
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("got %d %q %q", code, stdout, stderr)
	}
	code, _, stderr = run(t, "validate", "--set", "vars.port=80", "--set", "vars.y=[1, 2]")
	if code != 0 || stderr != "" {
		t.Errorf("got %d %q", code, stderr)
	}
}

// Commands: exit code 3 with every load error, each with its file, line,
// and column.
func TestValidateErrors(t *testing.T) {
	inProject(t, map[string]string{
		"winch.yaml": "name: a\nhosts: {h1: }\nvars: {x: 1, ngnix: 2}\nsteps: !include site.yaml\n",
		"site.yaml":  "[]\n",
	})
	checkErrors(t, 3, []errCase{
		{[]string{"validate"}, "winch.yaml:3:8: nothing reads vars.x\n" +
			"winch.yaml:3:14: nothing reads vars.ngnix"},
		{[]string{"validate", "--set", "vars.y=[1"}, "winch validate: --set vars.y=[1: did not find expected ',' or ']'"},
		{[]string{"validate", "--set", "vars.y=a: b: c"}, "winch validate: --set vars.y=a: b: c: mapping values are not allowed in this context"},
		{[]string{"plan"}, "winch.yaml:3:8: nothing reads vars.x\n" +
			"winch.yaml:3:14: nothing reads vars.ngnix"},
	})
	inProject(t, map[string]string{"winch.yaml": "name: a\nsteps:\n  - file: {path: /a}\n"})
	checkErrors(t, 3, []errCase{{[]string{"validate"}, "winch.yaml:3:5: file: not implemented"}})
}

func TestValidateNoProject(t *testing.T) {
	inProject(t, nil)
	checkErrors(t, 3, []errCase{
		{[]string{"validate"}, "winch validate: open winch.yaml: no such file or directory"},
	})
}

func TestValidateNoName(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": "hosts: {}\n"})
	checkErrors(t, 3, []errCase{
		{[]string{"validate"}, "winch.yaml: the project needs a name, such as name: myproject"},
	})
}

// Hosts: plan, apply, and exec on a project without hosts fail; validate
// passes.
func TestNoHosts(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": "name: a\n"})
	checkErrors(t, 3, []errCase{
		{[]string{"plan"}, "winch plan: the project has no hosts"},
		{[]string{"apply"}, "winch apply: the project has no hosts"},
		{[]string{"exec", "web", "--", "ls"}, "winch exec: the project has no hosts"},
	})
	code, _, stderr := run(t, "validate")
	if code != 0 || stderr != "" {
		t.Errorf("got %d %q", code, stderr)
	}
}

// Commands: a name in --hosts or --stages that matches nothing is an error.
func TestSelectErrors(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": shop})
	checkErrors(t, 3, []errCase{
		{[]string{"plan", "--hosts", "web,dbb"}, "winch plan: --hosts dbb matches no host or group; did you mean db1?"},
		{[]string{"apply", "--stages", "wbe"}, "winch apply: --stages wbe matches no stage; did you mean web?"},
		{[]string{"exec", "wbe", "--", "ls"}, "winch exec: hosts wbe matches no host or group; did you mean web?"},
	})
}

// A module of the spec that is not built yet has no reference.
func TestDocModuleNotImplemented(t *testing.T) {
	checkErrors(t, 1, []errCase{
		{[]string{"doc", "file"}, "winch doc: file: not implemented"},
		{[]string{"doc", "file.path"}, "winch doc: file: not implemented"},
	})
}

var probe = &module.Module{
	Name: "probe",
	Doc:  "probe checks a path.\n",
	Fields: []module.Field{
		{Name: "path", Type: module.Text, Required: true, Doc: "the path to check"},
		{Name: "count", Type: module.Int, Doc: "how many times"},
	},
}

// Modules: winch doc <module>[.<key>] shows the reference of a module.
func TestDocModule(t *testing.T) {
	tests := []struct {
		topic string
		want  string
		code  int
	}{
		{"probe", "probe\n\nprobe checks a path.\n\nfields:\n  path   text, required\n         the path to check\n  count  a whole number\n         how many times\n", 0},
		{"probe.count", "probe.count: a whole number\n\nhow many times\n", 0},
		{"probe.cout", "winch doc: probe has no key cout; did you mean count?\n", 3},
		{"probe.x", "winch doc: probe has no key x; run winch doc probe to see the keys\n", 3},
	}
	for _, tt := range tests {
		var out, errOut strings.Builder
		code := runDoc(tt.topic, []*module.Module{probe}, &out, &errOut)
		got := out.String() + errOut.String()
		if code != tt.code || got != tt.want {
			t.Errorf("%s: got %d\n%s\nwant\n%s", tt.topic, code, got, tt.want)
		}
	}
}

// Hosts: spaces around a comma in --hosts are allowed.
func TestHostsSpaces(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": shop})
	if code, _, stderr := run(t, "plan", "--hosts", "web, db1"); code == 3 {
		t.Errorf("got %d %q", code, stderr)
	}
}

// Commands: exec does not check that each value a step reads has one.
func TestExecNoValue(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nsteps:\n  - recipe: {steps: []}\n    when: !expr vars.x == 1\n"})
	if code, _, _ := run(t, "validate"); code != 3 {
		t.Errorf("validate: got %d", code)
	}
	code, _, stderr := run(t, "exec", "h1", "--", "ls")
	if code == 3 {
		t.Errorf("got %d %q", code, stderr)
	}
}

// Secrets in output: a project with a secret shows its plaintext in no
// output of a command.
func TestCanary(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w, err := age.Encrypt(&b, id.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(canary)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	inProject(t, map[string]string{
		"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + id.Recipient().String() + "]\n" +
			"vars:\n  pw: !secret " + base64.StdEncoding.EncodeToString(b.Bytes()) + "\n" +
			"  x: !expr '[int(vars.pw), 1][1]'\n" +
			"stages:\n  - {name: s, steps: [], healthcheck: {command: !tpl '{{ vars.x }}'}}\n",
		"age.key": id.String() + "\n",
	})
	t.Setenv("WINCH_AGE_KEY", "age.key")
	for _, args := range [][]string{{"validate"}, {"plan"}, {"apply", "--yes"}, {"exec", "h1", "--", "true"}} {
		run(t, args...)
	}
	// Every line of output: after the secrets are read, the plaintext of a
	// secret shows as (secret), even where no label marks it.
	_, _, stderr := run(t, "plan", "--hosts", canary)
	if stderr != "winch plan: --hosts (secret) matches no host or group\n" {
		t.Errorf("got %q", stderr)
	}
}
