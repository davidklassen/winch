package project

import (
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/yamlx"
)

func fakeSecret(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "secret", "testdata", "fake_secrets", name))
	if err != nil {
		t.Fatalf("read fake secret: %v", err)
	}
	return strings.TrimSuffix(string(b), "\n")
}

// testKey is an age identity in a file, for tests with secrets.
type testKey struct {
	path string
	id   *age.X25519Identity
}

func newKey(t *testing.T) testKey {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(path, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return testKey{path, id}
}

func (k testKey) encrypt(t *testing.T, plain string) string {
	t.Helper()
	rec, err := secret.ParseRecipients([]string{k.id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	text, err := secret.Encrypt(plain, rec)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// sealFiles replaces each {{secret:<value>}} in the files with !secret and
// the value encrypted for k.
func (k testKey) sealFiles(t *testing.T, files map[string]string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for name, text := range files {
		for {
			i := strings.Index(text, "{{secret:")
			if i < 0 {
				break
			}
			j := strings.Index(text[i:], "}}")
			plain := strings.ReplaceAll(text[i+len("{{secret:"):i+j], `\n`, "\n")
			text = text[:i] + "!secret " + k.encrypt(t, plain) + text[i+j+2:]
		}
		out[name] = text
	}
	return out
}

func (k testKey) keys() Keys {
	return Keys{Identity: secret.Identity{Path: k.path}, Filter: secret.NewFilter()}
}

var secretProject = map[string]string{
	"winch.yaml": `name: acme
inventory: test
recipients: [RECIPIENT]
vars:
  token: {{secret:winch-yaml-token}}
  users: {}
  line: !tpl "user:{{ vars.pw }}"
  has_pw: !expr 'vars.pw != ""'
  short: x
`,
	"inventories/test.yaml": `hosts:
  web1:
    address: 192.0.2.1
    vars:
      pw: {{secret:hunter2}}
groups:
  all:
    vars:
      users:
        alice: {{secret:$6$aaa$alicehash}}
        bob: plain-bob
`,
	"pipelines/site.yaml": stage("      - recipe: r\n"),
}

// loadSecrets loads secretProject with the recipe steps and extra files.
func loadSecrets(t *testing.T, k testKey, steps string, files map[string]string) (*Project, Keys, error) {
	t.Helper()
	all := with(secretProject, files)
	all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1)
	if _, ok := files["recipes/r/recipe.yaml"]; !ok {
		all["recipes/r/recipe.yaml"] = recipe(steps)
	}
	keys := k.keys()
	p, err := Load(t.Context(), writeProject(t, k.sealFiles(t, all)), "", "site", nil, keys)
	return p, keys, err
}

// evalSecret returns the evaluated steps of the recipe on web1.
func evalSecret(t *testing.T, steps string, files map[string]string) ([]Step, Keys, error) {
	t.Helper()
	k := newKey(t)
	p, keys, err := loadSecrets(t, k, steps, files)
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		return nil, keys, err
	}
	var out []Step
	for _, st := range p.Pipeline.Stages[0].Steps[0].Recipe.Steps {
		s, err := st.Eval(env)
		if err != nil {
			return nil, keys, err
		}
		out = append(out, s...)
	}
	return out, keys, nil
}

func shownLines(st Step) string {
	if st.masked == nil {
		return "no shown"
	}
	if st.Shown().Hidden {
		return "hidden"
	}
	var b strings.Builder
	for _, l := range st.Shown().Lines {
		b.WriteString(l.Show)
	}
	return b.String()
}

// spec: Variables/Secrets in output (file diffs)
func TestMaskedContent(t *testing.T) {
	file := func(data string) module.Module { return &module.File{Path: "/f", Data: []byte(data)} }
	lines, ok := secret.Lines([]byte("pw=one\n"), []byte("pw=aaaaaaaa\n"), []byte("pw=zzzzzzzzzzzz\n"))
	if !ok {
		t.Fatal("Lines: not ok")
	}
	tests := []struct {
		name string
		st   Step
		want *string
	}{
		{"no secret", Step{Args: file("plain\n")}, nil},
		{"a secret in the arguments only", Step{Args: file("plain\n"), masked: &Step{Args: file("plain\n")}}, nil},
		{"a secret line", Step{Args: file("pw=one\n"), masked: &Step{Lines: lines}}, new("pw=(secret)\n")},
		{"a hidden content", Step{Args: file("pw=one\n"), masked: &Step{Hidden: true}}, new("(secret)\n")},
		{"binary content", Step{Args: file("a\x00b"), masked: &Step{Lines: lines}}, new("(secret)\n")},
		{"a module without text", Step{Args: &module.Dir{Path: "/d"}, masked: &Step{Lines: lines}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.st.MaskedContent()
			if (got == nil) != (tt.want == nil) || got != nil && *got != *tt.want {
				t.Errorf("MaskedContent = %v, want %v", got, tt.want)
			}
		})
	}
}

// spec: Modules/user and group; Variables/Secrets in output
func TestEvalSecretKeys(t *testing.T) {
	blob := binary.BigEndian.AppendUint32(nil, uint32(len("ssh-ed25519")))
	blob = append(append(blob, "ssh-ed25519"...), make([]byte, 32)...)
	data := base64.StdEncoding.EncodeToString(blob)
	blob[len(blob)-1] = 1
	plain := "no-pty ssh-ed25519 " + base64.StdEncoding.EncodeToString(blob) + " plain"
	secretLine := `environment="TOKEN=abc" ssh-ed25519 ` + data + " deploy"
	tests := []struct {
		name, keys string
		want       []bool
	}{
		{"a secret element", "\n        - !expr vars.ssh_key\n        - " + plain, []bool{true, false}},
		{"a secret list", ` !expr 'split(vars.ssh_keys, "\n")'`, []bool{true, true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps := "  - user:\n      name: deploy\n      authorized_keys:" + tt.keys + "\n"
			files := map[string]string{"winch.yaml": strings.Replace(secretProject["winch.yaml"], "vars:\n", "vars:\n  ssh_key: {{secret:"+secretLine+"}}\n  ssh_keys: {{secret:"+secretLine+`\n`+plain+"}}\n", 1)}
			got, _, err := evalSecret(t, steps, files)
			if err != nil {
				t.Fatal(err)
			}
			if u := got[0].Args.(*module.User); !slices.Equal(u.SecretKeys, tt.want) {
				t.Errorf("secret keys = %v, want %v", u.SecretKeys, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets; Variables/Secrets in output
func TestEvalSecrets(t *testing.T) {
	tests := []struct {
		name string
		step string
		// data is the content for the host, lines the content as shown.
		data, lines string
		main, then  string
	}{
		{name: "content reads a secret", step: "  - file:\n      path: /a\n      content: !tpl \"pw={{ vars.pw }}\\n\"\n",
			data: "pw=hunter2\n", lines: "pw=(secret)\n", main: "/a"},
		{name: "a default that reads a secret is secret", step: "  - file:\n      path: /a\n      content: !tpl \"{{ vars.line }}\\n\"\n",
			data: "user:hunter2\n", lines: "user:(secret)\n", main: "/a"},
		{name: "a derived value that the secret does not change", step: "  - file:\n      path: /a\n      content: !tpl \"set={{ vars.has_pw }}\\n\"\n",
			data: "set=true\n", lines: "set=(secret)\n", main: "/a"},
		{name: "a map value is secret, its key is not", step: "  - file:\n      path: /a\n      template: templates/users.tmpl\n",
			data: "alice:$6$aaa$alicehash\nbob:plain-bob\n", lines: "alice:(secret)\nbob:plain-bob\n", main: "/a"},
		{name: "a secret from winch.yaml", step: "  - file:\n      path: /a\n      content: !expr 'vars.token + \"\\n\"'\n",
			data: "winch-yaml-token\n", lines: "(secret)\n", main: "/a"},
		{name: "upper of a secret", step: "  - file:\n      path: /a\n      content: !expr 'upper(vars.pw) + \"\\n\"'\n",
			data: "HUNTER2\n", lines: "(secret)\n", main: "/a"},
		{name: "a path that reads a secret", step: "  - file:\n      path: !tpl \"/etc/{{ vars.pw }}.conf\"\n      content: x\n",
			data: "x", lines: "", main: "/etc/(secret).conf"},
		{name: "a then that reads a secret", step: "  - file:\n      path: /a\n      content: x\n    then: !tpl \"echo {{ vars.pw }} | chpasswd\"\n",
			data: "x", lines: "", main: "/a", then: "echo (secret) | chpasswd"},
		{name: "a loop over secrets", step: "  - file:\n      path: /a\n      content: !tpl \"{{ item }}\\n\"\n    loop: !expr 'values(vars.users)'\n",
			data: "$6$aaa$alicehash\n", lines: "(secret)\n", main: "/a"},
		{name: "content beside an owner that the placeholders fail", step: "  - file:\n      path: /a\n      owner: !expr vars.pw\n      content: !tpl \"k={{ vars.pw }}\\nplain\\n\"\n",
			data: "k=hunter2\nplain\n", lines: "k=(secret)\nplain\n", main: "/a"},
		{name: "a map with a secret prints as JSON", step: "  - file:\n      path: /a\n      content: !tpl \"{{ vars.users }}\\n\"\n",
			data: "{\"alice\":\"$6$aaa$alicehash\",\"bob\":\"plain-bob\"}\n", lines: "{\"alice\":\"(secret)\",\"bob\":\"plain-bob\"}\n", main: "/a"},
		{name: "no secret", step: "  - file:\n      path: /a\n      content: !tpl \"{{ vars.short }}\\n\"\n",
			data: "x\n", lines: "no shown", main: "/a"},
	}
	files := map[string]string{"recipes/r/templates/users.tmpl": "{{ for u in keys(vars.users) }}{{ u }}:{{ vars.users[u] }}\n{{ end }}"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps, _, err := evalSecret(t, tt.step, files)
			if err != nil {
				t.Fatal(err)
			}
			st := steps[0]
			if got := string(st.Args.(*module.File).Data); got != tt.data {
				t.Errorf("data = %q, want %q", got, tt.data)
			}
			if got := shownLines(st); got != tt.lines {
				t.Errorf("shown lines = %q, want %q", got, tt.lines)
			}
			if got := st.Shown().Args.Main(); got != tt.main {
				t.Errorf("shown main = %q, want %q", got, tt.main)
			}
			if got := st.Shown().Then; got != tt.then {
				t.Errorf("shown then = %q, want %q", got, tt.then)
			}
		})
	}
}

func TestSecretContentFailsWithPlaceholders(t *testing.T) {
	files := map[string]string{
		"recipes/r/recipe.yaml":      "vars:\n  r_m: {hunter2: found}\nsteps:\n  - file:\n      path: !tpl \"/etc/{{ vars.short }}\"\n      template: templates/t.tmpl\n",
		"recipes/r/templates/t.tmpl": "{{ vars.r_m[vars.pw] }}\n",
	}
	steps, _, err := evalSecret(t, "", files)
	if err != nil {
		t.Fatal(err)
	}
	st := steps[0]
	if got := string(st.Args.(*module.File).Data); got != "found\n" {
		t.Errorf("data = %q", got)
	}
	if got := shownLines(st); got != "hidden" {
		t.Errorf("shown lines = %q, want hidden", got)
	}
	if got := st.Shown().Args.Main(); got != "/etc/x" {
		t.Errorf("shown main = %q", got)
	}
}

// spec: Variables/Secrets in output (two evaluations); Templates and expressions/Data
func TestSecretArgNullWithPlaceholders(t *testing.T) {
	files := map[string]string{
		"recipes/r/recipe.yaml": "vars:\n  r_m: {hunter2: \"check %s\"}\nsteps:\n  - file:\n      path: /a\n      content: x\n      validate: !expr 'vars.r_m[vars.pw]'\n",
	}
	steps, _, err := evalSecret(t, "", files)
	if err != nil {
		t.Fatal(err)
	}
	if got := steps[0].Shown().Args.Main(); got != "/a" {
		t.Errorf("shown main = %q, want /a", got)
	}
}

// spec: Variables/Secrets in output (three evaluations, text filter)
func TestSecretFilterValues(t *testing.T) {
	steps, keys, err := evalSecret(t, "  - file:\n      path: /a\n      content: !expr 'upper(vars.pw) + \"\\n\" + vars.line'\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	in := "hunter2 HUNTER2 user:hunter2 $6$aaa$alicehash winch-yaml-token plain-bob"
	if got, want := keys.Filter.Parts([]string{in})[0], "(secret) HUNTER2 user:(secret) (secret) (secret) plain-bob"; got != want {
		t.Errorf("filter: %q, want %q", got, want)
	}
	if got, want := steps[0].HostText(in, steps[0].Parts), "(secret) (secret) user:(secret) $6$aaa$alicehash winch-yaml-token plain-bob"; got != want {
		t.Errorf("step mask: %q, want %q", got, want)
	}
}

// spec: Variables/Secrets in output (text filter)
func TestSecretFilterPlainLines(t *testing.T) {
	k := newKey(t)
	_, keys, err := loadSecrets(t, k, "", map[string]string{
		"recipes/r/recipe.yaml": `vars:
  r_wg: {{secret:[Interface]\nPrivateKey = wg-private-key-1\n[Peer]\nEndpoint = vpn.example.com:51820}}
steps:
  - file:
      path: /etc/peer.conf
      template: templates/peer.tmpl
`,
		"recipes/r/templates/peer.tmpl": "[Peer]\nEndpoint = {{ vars.r_wg }}\n",
		"inventories/test.yaml":         secretProject["inventories/test.yaml"] + "        carol: |\n          [Interface]\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	in := "[Interface]\n[Peer]\nPrivateKey = wg-private-key-1\nEndpoint = vpn.example.com:51820"
	if got, want := keys.Filter.Parts([]string{in})[0], "[Interface]\n[Peer]\n(secret)\n(secret)"; got != want {
		t.Errorf("filter: %q, want %q", got, want)
	}
}

// spec: Variables/Secrets in output (text filter); CLI/Messages
func TestLoadPlainSecretNote(t *testing.T) {
	const step = "steps:\n  - file:\n      path: /etc/admin-staging.env\n      content: \"x\\n\"\n"
	tests := []struct {
		name   string
		recipe string
		files  map[string]string
		want   bool
	}{
		{"no secret in plain text", "vars:\n  r_user: {{secret:hunter3}}\n" + step, nil, false},
		{"a secret in a path", "vars:\n  r_user: {{secret:admin}}\n" + step, nil, true},
		{"two secrets in a path", "vars:\n  r_user: {{secret:admin}}\n  r_env: {{secret:staging}}\n" + step, nil, true},
		{"a secret that the output does not hide", "vars:\n  r_user: {{secret:adm}}\n  r_on: {{secret:true}}\nsteps:\n  - file:\n      path: /etc/adm-true.env\n      content: \"x\\n\"\n", nil, false},
		{"a secret with white space around it", "vars:\n  r_user: {{secret: admin\n}}\n" + step, nil, true},
		{"a secret in a file that a step names", "vars:\n  r_user: {{secret:hunter3}}\nsteps:\n  - file:\n      path: /etc/app.conf\n      template: templates/app.tmpl\n",
			map[string]string{"recipes/r/templates/app.tmpl": "user = hunter3\n"}, true},
		{"the base64 form of a secret in a path", "vars:\n  r_user: {{secret:admin}}\nsteps:\n  - file:\n      path: /etc/YWRtaW4.env\n      content: \"x\\n\"\n", nil, true},
		{"a line of a secret inside a plain line", "vars:\n  r_user: {{secret:[Peer]\nadmin}}\n" + step, nil, true},
		{"a line of a secret that is a plain line", "vars:\n  r_wg: {{secret:[Peer]\nwg-private-key-1}}\nsteps:\n  - file:\n      path: /etc/peer.conf\n      template: templates/peer.tmpl\n",
			map[string]string{"recipes/r/templates/peer.tmpl": "[Peer]\n"}, false},
	}
	const note = "a secret value is also plain text in the project, and output hides that text; remove !secret from a value that is not a secret"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, _, err := loadSecrets(t, newKey(t), "", with(tt.files, map[string]string{"recipes/r/recipe.yaml": tt.recipe}))
			if err != nil {
				t.Fatal(err)
			}
			want := ""
			if tt.want {
				want = note
			}
			if p.Note != want {
				t.Errorf("note = %q, want %q", p.Note, want)
			}
			for _, s := range []string{"r_user", "r_env", "admin", "staging", "hunter3"} {
				if strings.Contains(p.Note, s) {
					t.Errorf("the note holds %q", s)
				}
			}
		})
	}
}

// spec: Variables/Secrets in output (two evaluations); CLI/Errors
func TestSecretErrors(t *testing.T) {
	tests := []struct {
		name  string
		step  string
		files map[string]string
		want  string
	}{
		{name: "expr error that holds the value", step: "  - file:\n      path: /a\n      content: !expr 'string(int(vars.pw))'\n",
			want: `recipes/r/recipe.yaml:4:16: content: invalid operation: int((secret))`},
		{name: "expr error that holds a changed value", step: "  - file:\n      path: /a\n      content: !expr 'string(int(upper(vars.pw)))'\n",
			want: `recipes/r/recipe.yaml:4:16: content: invalid operation: int((secret))`},
		{name: "template error that holds the value", step: "  - file:\n      path: /a\n      template: templates/t.tmpl\n",
			files: map[string]string{"recipes/r/templates/t.tmpl": "{{ int(vars.pw) }}"},
			want:  `invalid operation: int((secret))`},
		{name: "a type error that shows the value", step: "  - file:\n      path: /a\n      content: x\n    when: !expr vars.pw\n",
			want: `recipes/r/recipe.yaml:5:11: when: expected true or false, got the string "(secret)"`},
		{name: "a field error of an expression beside a password from a secret", step: "  - user:\n      name: alice\n      password: !expr vars.users.alice\n      uid: !expr vars.short\n",
			want: `recipes/r/recipe.yaml:5:12: uid: must be a numeric ID, such as "1000"`},
		{name: "a field error of an expression beside a name from a secret", step: "  - user:\n      name: !expr vars.pw\n      comment: !expr '\"a:b\"'\n",
			want: `recipes/r/recipe.yaml:4:16: comment: must not have ":"`},
		{name: "two errors at the position of one expression", step: "  - firewall:\n      allow: !expr '[{\"from\": \"hunterX\"}, {\"from\": vars.pw}]'\n",
			want: `recipes/r/recipe.yaml:3:14: from: "hunterX" is not an IPv4 or IPv6 address or network
recipes/r/recipe.yaml:3:14: from: "(secret)" is not an IPv4 or IPv6 address or network`},
		{name: "an error of two plain fields beside a name from a secret", step: "  - user:\n      name: !expr vars.pw\n      groups: [a]\n      add_groups: [b]\n",
			want: `recipes/r/recipe.yaml:5:19: a user step has at most one of groups and add_groups`},
		{name: "a password from a secret that is not a crypt hash", step: "  - user:\n      name: alice\n      password: !expr vars.pw\n",
			want: `recipes/r/recipe.yaml:4:17: password is not a crypt hash`},
		{name: "an error that the placeholders do not have", step: "  - file:\n      path: /a\n      content: !expr 'vars.pw == \"hunter2\" ? string(int(vars.pw)) : \"ok\"'\n",
			want: `recipes/r/recipe.yaml:4:16: (secret)`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := evalSecret(t, tt.step, tt.files)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), "hunter2") || strings.Contains(err.Error(), "HUNTER2") {
				t.Errorf("the error shows the secret: %v", err)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q, want it to hold %q", err, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets; YAML; Inventory
func TestLoadSecretErrors(t *testing.T) {
	k := newKey(t)
	tests := []struct {
		name  string
		files map[string]string
		set   []string
		want  string
	}{
		{name: "in a step argument", files: map[string]string{"pipelines/site.yaml": stage("      - file:\n          path: /a\n          content: {{secret:x}}\n")},
			want: "pipelines/site.yaml:7:20: content: !secret is allowed only in variable values; put it in a variable"},
		{name: "in a recipe step argument", files: map[string]string{"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: {{secret:x}}\n")},
			want: "recipes/r/recipe.yaml:4:16: content: !secret is allowed only in variable values; put it in a variable"},
		{name: "a plain field error beside a password from a secret", files: map[string]string{"recipes/r/recipe.yaml": recipe("  - user:\n      name: alice\n      password: !expr vars.users.alice\n      comment: \"a:b\"\n")},
			want: `recipes/r/recipe.yaml:5:16: comment: must not have ":"`},
		{name: "a plain field error beside a name from a secret", files: map[string]string{"recipes/r/recipe.yaml": recipe("  - user:\n      name: !expr vars.pw\n      comment: \"a:b\"\n")},
			want: `recipes/r/recipe.yaml:4:16: comment: must not have ":"`},
		{name: "in when", files: map[string]string{"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: x\n    when: {{secret:true}}\n")},
			want: "recipes/r/recipe.yaml:5:11: when: use an expression with the !expr tag"},
		{name: "in a stage", files: map[string]string{"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: {{secret:all}}\n    steps: []\n"},
			want: "pipelines/site.yaml:3:12: hosts: !secret is not allowed here"},
		{name: "in an address", files: map[string]string{"inventories/test.yaml": "hosts:\n  web1:\n    address: {{secret:192.0.2.1}}\n"},
			want: "inventories/test.yaml:3:14: address: !secret is not allowed here"},
		{name: "on a map", files: map[string]string{"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret {a: b}\n"},
			want: "inventories/test.yaml:4:11: the !secret tag needs a string, got a map"},
		{name: "not base64", files: map[string]string{"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret PLACE*HOLDER\n"},
			want: "inventories/test.yaml:4:11: !secret: the value is not base64"},
		{name: "not age", files: map[string]string{"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret aGVsbG8=\n"},
			want: "inventories/test.yaml:4:11: !secret: the value is not an age file"},
		{name: "bad recipient", files: map[string]string{"winch.yaml": "name: acme\ninventory: test\nrecipients: [age1nope]\n"},
			want: "winch.yaml:3:13: recipients: "},
		{name: "set gives a secret", set: []string{"vars.pw=!secret abc"},
			want: "--set vars.pw=!secret abc: takes no !secret values"},
		{name: "wrong identity", files: map[string]string{"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret " + newKey(t).encrypt(t, "x") + "\n"},
			want: "inventories/test.yaml:4:11: the secrets are not encrypted for the age key " + k.path + " yet; a member who can read them must run winch secret rekey"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			all := with(secretProject, map[string]string{"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: x\n")})
			all = with(all, tt.files)
			all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1)
			_, err := Load(t.Context(), writeProject(t, k.sealFiles(t, all)), "", "site", tt.set, k.keys())
			if err == nil || !strings.HasPrefix(err.Error(), tt.want) {
				t.Errorf("error %v, want it to start with %q", err, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets
func TestLoadSecretIdentity(t *testing.T) {
	k := newKey(t)
	all := with(secretProject, map[string]string{"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: x\n")})
	all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1)
	dir := writeProject(t, k.sealFiles(t, all))
	missing := filepath.Join(t.TempDir(), "age.key")
	_, err := Load(t.Context(), dir, "", "site", nil, Keys{Identity: secret.Identity{Path: missing}, Filter: secret.NewFilter()})
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Errorf("Load without the identity: %v, want an error that names %s", err, missing)
	}
	// validate checks the form of each secret and needs no identity.
	if _, err := Validate(dir, "", nil); err != nil {
		t.Errorf("Validate: %v", err)
	}
	// A project without secrets needs no identity.
	plain := writeProject(t, nil)
	if _, err := Load(t.Context(), plain, "", "site", nil, Keys{Identity: secret.Identity{Path: missing}, Filter: secret.NewFilter()}); err != nil {
		t.Errorf("Load of a project without secrets: %v", err)
	}
}

// spec: Variables/Secrets in output (the load warning)
func TestLoadWarnings(t *testing.T) {
	k := newKey(t)
	line := fakeSecret(t, "key_line.txt")
	slack := fakeSecret(t, "slack_bot.txt")
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(line+"\n", 3) + "-----END PRIVATE KEY-----\n"
	files := map[string]string{
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: {{secret:" + strings.ReplaceAll(key, "\n", `\n`) + "}}\n      token: " + fakeSecret(t, "ghp.txt") + "\n      users: {k: \"-----BEGIN PRIVATE KEY-----\\n" + strings.Repeat(line, 3) + "\\n-----END PRIVATE KEY-----\"}\n",
		"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      template: templates/t.tmpl\n  - file:\n      path: /b\n      source: files/k.pem\n" +
			"  - file:\n      path: /c\n      source: files/sub/deeper.key\n  - file:\n      path: /d\n      template: templates/key.tmpl\n      mode: \"0600\"\n"),
		"recipes/r/templates/t.tmpl":     "id {{ vars.short }}\naws " + fakeSecret(t, "aws.txt") + "\nexample " + fakeSecret(t, "aws_example.txt") + "\n",
		"recipes/r/files/k.pem":          key,
		"recipes/r/files/unused.pem":     key,
		"pipelines/other.yaml":           "# " + slack + "\nstages:\n  - {name: a, hosts: all, steps: []}\n",
		"recipes/r/templates/stub.tmpl":  "-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----\n",
		"recipes/r/files/public.pem":     strings.ReplaceAll(key, "PRIVATE", "PUBLIC"),
		"inventories/production.yaml":    "hosts:\n  web1:\n    vars:\n      pw: !secret YWdl\n",
		"recipes/r/templates/note.tmpl":  "nothing\n",
		"recipes/r/files/sub/deeper.key": "x\n" + key,
		"recipes/r/templates/key.tmpl":   "# {{ vars.short }}\n" + key,
	}
	want := []string{
		"inventories/test.yaml:5:14: this looks like a GitHub token; use !secret",
		"inventories/test.yaml:6:19: this looks like a private key; use !secret",
		"pipelines/other.yaml:1:3: this looks like a Slack token; put it in a variable with !secret, and read the variable here",
		"recipes/r/files/k.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
		"recipes/r/files/sub/deeper.key:2:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
		"recipes/r/templates/key.tmpl:2:1: this looks like a private key; put it in a variable with !secret, and read it with .vars",
		"recipes/r/templates/t.tmpl:2:5: this looks like an AWS access key ID; put it in a variable with !secret, and read it with .vars",
		"winch.yaml:10:3: this looks like a Slack token; put it in a variable with !secret, and read the variable here",
	}
	all := with(secretProject, files)
	all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1) + "# " + slack + "\n"
	dir := writeProject(t, k.sealFiles(t, all))
	p, err := Load(t.Context(), dir, "", "site", nil, k.keys())
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, warnings []*yamlx.Error) {
		var got []string
		for _, w := range warnings {
			got = append(got, w.Error())
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s warnings:\n%s\nwant:\n%s", what, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	}
	check("Load", p.Warnings)
	warnings, err := Validate(dir, "test", nil)
	if err != nil {
		t.Fatal(err)
	}
	check("Validate", warnings)
}

// spec: Variables/Secrets in output
func TestLoadSecretFileModeWarning(t *testing.T) {
	const msg = "the file holds a secret and others can read it; set mode"
	base := with(secretProject, map[string]string{
		"winch.yaml":            strings.Replace(secretProject["winch.yaml"], "  users: {}\n", "  users: {}\n  keys: []\n  zones: []\n  cfg: {}\n", 1),
		"inventories/test.yaml": secretProject["inventories/test.yaml"] + "      keys:\n        - name: ddns\n          secret: {{secret:tsig-secret}}\n      cfg:\n        zone:\n          k:\n            inner:\n              secret: {{secret:cfg-secret}}\n",
	})
	loopTemplates := map[string]string{
		"recipes/r/templates/http.conf.tmpl":   "{{ vars.short }}\n",
		"recipes/r/templates/https.conf.tmpl":  "x\n",
		"recipes/r/templates/secret.conf.tmpl": "{{ vars.line }}\n",
	}
	db1 := func(v string) map[string]string {
		return map[string]string{
			"inventories/test.yaml": strings.Replace(base["inventories/test.yaml"], "groups:\n", "  db1:\n    address: 192.0.2.2\n    vars:\n      "+v+"\ngroups:\n", 1),
		}
	}
	peer := db1("dbpw: {{secret:db-secret}}")
	for _, tt := range []struct {
		name, file string
		files      map[string]string
		want       string
	}{
		{"no mode", `content: !tpl "pw={{ vars.pw }}"`, nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"other host's secret", `content: !expr 'match("db1")[0].vars.dbpw'`, peer, "recipes/r/recipe.yaml:2:5: " + msg},
		{"other host's secret with 0600", "content: !expr 'match(\"db1\")[0].vars.dbpw'\n      mode: \"0600\"", peer, ""},
		{"other host's plain variable", `content: !expr 'match("db1")[0].vars.dbpw'`, db1("dbpw: plain"), ""},
		{"inline template reads other host's secret", `content: !tpl '{{ match("db1")[0].vars.dbpw }}'`, peer, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads other hosts' secret", "template: templates/t.tmpl", with(peer, map[string]string{"recipes/r/templates/t.tmpl": "{{ for h in hosts }}{{ h.vars.dbpw }}{{ end }}\n"}), "recipes/r/recipe.yaml:2:5: " + msg},
		{"default reads other host's secret", "content: !expr vars.r_peer\nvars:\n  r_peer: !expr 'match(\"db1\")[0].vars.dbpw'", peer, "recipes/r/recipe.yaml:2:5: " + msg},
		{"loop reads other host's secret", "content: !expr item\n    loop: !expr '[match(\"db1\")[0].vars.dbpw]'", peer, "recipes/r/recipe.yaml:2:5: " + msg},
		{"loop over other hosts reads a secret", "content: !expr item.vars.dbpw\n    loop: !expr 'match(\"db1\")'", peer, "recipes/r/recipe.yaml:2:5: " + msg},
		{"0644", "content: !tpl \"pw={{ vars.pw }}\"\n      mode: \"0644\"", nil, "recipes/r/recipe.yaml:5:13: " + msg},
		{"0604", "content: !tpl \"pw={{ vars.pw }}\"\n      mode: \"0604\"", nil, "recipes/r/recipe.yaml:5:13: " + msg},
		{"0640", "content: !tpl \"pw={{ vars.pw }}\"\n      mode: \"0640\"", nil, ""},
		{"computed mode", "content: !tpl \"pw={{ vars.pw }}\"\n      mode: !expr '\"0644\"'", nil, ""},
		{"no secret", `content: !tpl "x={{ vars.short }}"`, nil, ""},
		{"plain content", `content: "x"`, nil, ""},
		{"secret default", `content: !expr vars.token`, nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"default reads secret", `content: !expr vars.line`, nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ vars.line }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template without secret", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ vars.short }}\n"}, ""},
		{"template reads the keys of a secret map", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for k in keys(vars.users) }}{{ k }}{{ end }}\n"}, ""},
		{"template reads the values of a secret map", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for k in keys(vars.users) }}{{ vars.users[k] }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the values of a secret map with values()", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for v in values(vars.users) }}{{ v }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"inline template reads the keys of a secret map", `content: !tpl "{{ for k in keys(vars.users) }}{{ k }}{{ end }}"`, nil, ""},
		{"template reads the values of a secret map in if", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for k in keys(vars.users) }}{{ if vars.users[k] != \"\" }}x{{ end }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"default reads the values of a secret map", "content: !expr vars.r_vals\nvars:\n  r_vals: !tpl \"{{ for k in keys(vars.users) }}{{ vars.users[k] }}{{ end }}\"", nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"default reads the keys of a secret map", "content: !expr vars.r_names\nvars:\n  r_names: !tpl \"{{ for k in keys(vars.users) }}{{ k }}{{ end }}\"", nil, ""},
		{"template reads the keys of a secret map in a loop", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for name, pw in vars.users }}{{ name }}{{ end }}\n"}, ""},
		{"template reads the values of a secret map in a loop", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for name, pw in vars.users }}{{ pw }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template loops over a secret map", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for pw in vars.users }}{{ pw }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads a plain field of secret elements with an index", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for i, key in vars.keys }}{{ i }}{{ key.name }}{{ end }}\n"}, ""},
		{"template reads the secret field of elements with an index", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for i, key in vars.keys }}{{ key.secret }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the keys of a map of secret elements", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for name, z in vars.cfg }}{{ name }}{{ end }}\n"}, ""},
		{"template reads the secret field of the values of a map", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for name, z in vars.cfg }}{{ z.k }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads a plain field of secret elements", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ key.name }}{{ end }}\n"}, ""},
		{"template reads the secret field of elements", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ key.name }}={{ key.secret }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the secret field of elements by variable", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for k in vars.keys }}{{ k.secret }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads secret elements whole", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ json(key) }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the secret field of elements in a condition", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ if key.secret != \"\" }}x{{ end }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the secret field of elements in else", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ if key.name == \"\" }}{{ else }}{{ key.secret }}{{ end }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the secret field of elements in a nested loop", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ for i in [1] }}{{ key.secret }}{{ end }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads a plain field of elements in a nested loop", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ for i in [1] }}{{ key.name }}{{ end }}{{ end }}\n"}, ""},
		{"template reads a plain field of elements in an inner loop", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for z in vars.zones }}{{ for key in vars.keys }}{{ key.name }}{{ end }}{{ end }}\n"}, ""},
		{"template reads secret elements whole in a nested loop list", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ for v in values(key) }}{{ v }}{{ end }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the secret field of elements by a constant key", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for key in vars.keys }}{{ key[\"secret\"] }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"inline template reads a plain field of secret elements", `content: !tpl "{{ for key in vars.keys }}{{ key.name }}{{ end }}"`, nil, ""},
		{"default reads a plain field of secret elements", "content: !expr vars.r_names\nvars:\n  r_names: !tpl \"{{ for key in vars.keys }}{{ key.name }}{{ end }}\"", nil, ""},
		{"default reads the secret field of elements", "content: !expr vars.r_vals\nvars:\n  r_vals: !tpl \"{{ for key in vars.keys }}{{ key.secret }}{{ end }}\"", nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template reads the elements of a nested value", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for x in values(vars.cfg.zone) }}{{ x.inner.secret }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"template loops over secret map values", "template: templates/t.tmpl", map[string]string{"recipes/r/templates/t.tmpl": "{{ for user in values(vars.users) }}{{ user }}{{ end }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"absent", "absent: true", nil, ""},
		{"loop over secrets", "content: !expr item\n    loop: !expr values(vars.users)", nil, "recipes/r/recipe.yaml:2:5: " + msg},
		{"plain content in loop over secrets", "content: x\n    loop: !expr values(vars.users)", nil, ""},
		{"computed template name in loop over secrets", "template: !tpl \"templates/{{ vars.short }}.tmpl\"\n    loop: !expr values(vars.users)", map[string]string{"recipes/r/templates/t.tmpl": "{{ item }}\n"}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"computed template name in a literal loop", "template: !tpl \"templates/{{ item }}.conf.tmpl\"\n    loop: [http, https]", loopTemplates, ""},
		{"computed template name by expr in a literal loop", "template: !expr '\"templates/\" + item + \".conf.tmpl\"'\n    loop: [http, https]", loopTemplates, ""},
		{"computed template name in a literal loop selects a secret", "template: !tpl \"templates/{{ item }}.conf.tmpl\"\n    loop: [http, secret]", loopTemplates, "recipes/r/recipe.yaml:2:5: " + msg},
		{"computed template name reads a variable", "template: !tpl \"templates/{{ vars.short }}{{ item }}.conf.tmpl\"\n    loop: [http, https]", loopTemplates, ""},
		{"computed template name reads a fact", "template: !tpl \"templates/{{ facts.os.id }}{{ item }}.conf.tmpl\"\n    loop: [http, https]", loopTemplates, ""},
		{"computed template name reads a variable in a branch", "template: !tpl \"templates/{{ if item == \\\"none\\\" }}{{ vars.short }}{{ end }}{{ item }}.conf.tmpl\"\n    loop: [http, https]", loopTemplates, ""},
		{"computed template name in a loop with a computed element", "template: !tpl \"templates/{{ item }}.conf.tmpl\"\n    loop: [http, !expr '\"secret\"']", loopTemplates, ""},
		{"computed template name in a computed loop", "template: !tpl \"templates/zones/{{ item.name }}.zone\"\n    loop: !expr vars.zones", with(loopTemplates, map[string]string{"recipes/r/templates/zones/a.zone": "x\n"}), ""},
		{"computed template name in a computed loop matches a secret", "template: !tpl \"templates/{{ item.name }}.conf.tmpl\"\n    loop: !expr vars.zones", loopTemplates, ""},
		{"computed template name by expr in a computed loop", "template: !expr '\"templates/zones/\" + item.name + \".zone\"'\n    loop: !expr vars.zones", with(loopTemplates, map[string]string{"recipes/r/templates/zones/a.zone": "x\n"}), ""},
		{"computed template name reads the host", "template: !tpl \"templates/{{ host.short }}{{ item }}.conf.tmpl\"\n    loop: [http, https]", loopTemplates, ""},
		{"handler", "content: x\nhandlers:\n  h:\n    - file:\n        path: /etc/h\n        content: !expr vars.token", nil, "recipes/r/recipe.yaml:7:7: " + msg},
		{"recipe step value", "", map[string]string{
			"recipes/r/recipe.yaml": "steps:\n  - file:\n      path: /a\n      content: !expr vars.r_pw\n",
			"pipelines/site.yaml":   stage("      - recipe: r\n        vars: {r_pw: !expr vars.pw}\n"),
		}, "recipes/r/recipe.yaml:2:5: " + msg},
		{"stage step", "content: x", map[string]string{
			"pipelines/site.yaml": stage("      - recipe: r\n      - file:\n          path: /a\n          content: !expr vars.pw\n"),
		}, "pipelines/site.yaml:6:9: " + msg},
		{"stage handler", "content: x", map[string]string{
			"pipelines/site.yaml": stage("      - recipe: r\n") + "    handlers:\n      h:\n        - file:\n            path: /a\n            content: !expr vars.pw\n",
		}, "pipelines/site.yaml:8:11: " + msg},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKey(t)
			all := with(base, with(map[string]string{"recipes/r/recipe.yaml": recipe("  - file:\n      path: /etc/app.conf\n      " + tt.file + "\n")}, tt.files))
			all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1)
			dir := writeProject(t, k.sealFiles(t, all))
			p, err := Load(t.Context(), dir, "", "site", nil, k.keys())
			if err != nil {
				t.Fatal(err)
			}
			if got := warningText(p.Warnings); got != tt.want {
				t.Errorf("Load warnings = %q, want %q", got, tt.want)
			}
			warnings, err := Validate(dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			if got := warningText(warnings); got != tt.want {
				t.Errorf("Validate warnings = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Modules (commands)
func TestLoadSecretCertbotHook(t *testing.T) {
	const msg = "a certbot hook cannot hold a secret: certbot stores its hooks in a file that other users can read; read the secret in the hook from a root-only file that a file step writes"
	for _, tt := range []struct {
		name, hook string
		files      map[string]string
		want       string
	}{
		{"deploy_hook", `deploy_hook: !tpl "curl -u {{ vars.pw }} x"`, nil, "recipes/r/recipe.yaml:6:20: " + msg},
		{"pre_hook", `pre_hook: !expr '"echo " + vars.token'`, nil, "recipes/r/recipe.yaml:6:17: " + msg},
		{"post_hook from a default that reads a secret", `post_hook: !expr '"echo " + vars.line'`, nil, "recipes/r/recipe.yaml:6:18: " + msg},
		{"loop over secrets", "deploy_hook: !expr '\"echo \" + item'\n    loop: !expr values(vars.users)", nil, "recipes/r/recipe.yaml:6:20: " + msg},
		{"stage step", "deploy_hook: x", map[string]string{
			"pipelines/site.yaml": stage("      - recipe: r\n      - certbot:\n          name: b\n          domains: [b.example.com]\n          email: a@example.com\n          deploy_hook: !expr '\"echo \" + vars.pw'\n"),
		}, "pipelines/site.yaml:10:24: " + msg},
		{"no secret", `deploy_hook: !tpl "echo {{ vars.short }}"`, nil, ""},
		{"keys of a secret map", `deploy_hook: !tpl "echo {{ for k in keys(vars.users) }}{{ k }}{{ end }}"`, nil, ""},
		{"plain hook", "deploy_hook: systemctl reload nginx", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			k := newKey(t)
			step := "  - certbot:\n      name: a\n      domains: [a.example.com]\n      email: a@example.com\n      " + tt.hook + "\n"
			all := with(secretProject, with(map[string]string{"recipes/r/recipe.yaml": recipe(step)}, tt.files))
			all["winch.yaml"] = strings.Replace(all["winch.yaml"], "RECIPIENT", k.id.Recipient().String(), 1)
			dir := writeProject(t, k.sealFiles(t, all))
			_, err := Load(t.Context(), dir, "", "site", nil, k.keys())
			if got := errText(err); got != tt.want {
				t.Errorf("Load error = %q, want %q", got, tt.want)
			}
			_, err = Validate(dir, "", nil)
			if got := errText(err); got != tt.want {
				t.Errorf("Validate error = %q, want %q", got, tt.want)
			}
		})
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func warningText(ws []*yamlx.Error) string {
	var out []string
	for _, w := range ws {
		out = append(out, w.Error())
	}
	return strings.Join(out, "\n")
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekey(t *testing.T) {
	oldKey, newKey2 := newKey(t), newKey(t)
	files := oldKey.sealFiles(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients:\n  - NEW # the new key\nvars:\n  token: {{secret:winch-token}}\n",
		"inventories/test.yaml": "# comment\nhosts:\n  web1:\n    vars:\n      pw: &a {{secret:hunter2}}   # trailing\n      list: [{{secret:one}}, \"x\"]\n",
		"recipes/r/recipe.yaml": "vars:\n  r_key: {{secret:line1\\nline2\\n}}\n  r_quoted: !secret \"QUOTED\"\nsteps: []\n",
	})
	quoted := oldKey.encrypt(t, "quoted")
	files["recipes/r/recipe.yaml"] = strings.Replace(files["recipes/r/recipe.yaml"], "QUOTED", quoted, 1)
	files["winch.yaml"] = strings.Replace(files["winch.yaml"], "NEW", newKey2.id.Recipient().String(), 1)
	files["pipelines/site.yaml"] = "stages:\n  - {name: a, hosts: all, steps: []}\n"
	dir := writeProject(t, files)

	n, rewritten, err := Rekey(t.Context(), dir, secret.Identity{Path: oldKey.path})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"inventories/test.yaml", "recipes/r/recipe.yaml", "winch.yaml"}; n != 5 || !slices.Equal(rewritten, want) {
		t.Errorf("Rekey = %d secrets in %v, want 5 in %v", n, rewritten, want)
	}
	plain := map[string][]string{
		"winch.yaml":            {"winch-token"},
		"inventories/test.yaml": {"hunter2", "one"},
		"recipes/r/recipe.yaml": {"line1\nline2\n", "quoted"},
	}
	for name, want := range plain {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		texts := secretTexts(string(data))
		if len(texts) != len(want) {
			t.Fatalf("%s: %d secrets after rekey, want %d:\n%s", name, len(texts), len(want), data)
		}
		for i, text := range texts {
			got, err := secret.Decrypt(text, []age.Identity{newKey2.id})
			if err != nil || got != want[i] {
				t.Errorf("%s: secret %d = %q, %v; want %q for the new key", name, i, got, err, want[i])
			}
			if _, err := secret.Decrypt(text, []age.Identity{oldKey.id}); err == nil {
				t.Errorf("%s: secret %d still decrypts with the old key", name, i)
			}
		}
		// Only the secret texts change.
		old := files[name]
		for _, text := range secretTexts(old) {
			old = strings.Replace(old, text, "S", 1)
		}
		now := string(data)
		for _, text := range texts {
			now = strings.Replace(now, text, "S", 1)
		}
		if now != old {
			t.Errorf("%s changed outside its secrets:\n%s\nwas:\n%s", name, now, old)
		}
	}
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekeyFailsWhole(t *testing.T) {
	k, other := newKey(t), newKey(t)
	files := k.sealFiles(t, map[string]string{
		"winch.yaml":            "name: acme\nrecipients: [" + k.id.Recipient().String() + "]\nvars:\n  token: {{secret:winch-token}}\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret " + other.encrypt(t, "x") + "\n",
	})
	dir := writeProject(t, files)
	_, _, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path})
	if err == nil || err.Error() != "inventories/test.yaml:4:11: the secrets are not encrypted for the age key "+k.path+" yet; a member who can read them must run winch secret rekey" {
		t.Errorf("Rekey = %v", err)
	}
	for name, want := range files {
		if data, _ := os.ReadFile(filepath.Join(dir, name)); string(data) != want {
			t.Errorf("%s changed", name)
		}
	}
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekeyWritesThroughLink(t *testing.T) {
	k, next := newKey(t), newKey(t)
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + next.id.Recipient().String() + "]\n",
		"inventories/test.yaml": "",
		"pipelines/site.yaml":   "stages:\n  - {name: a, hosts: all, steps: []}\n",
		"shared/hosts.yaml":     "hosts:\n  web1:\n    vars:\n      pw: !secret " + k.encrypt(t, "hunter2") + "\n",
	})
	shared := filepath.Join(dir, "shared", "hosts.yaml")
	if err := os.Chmod(shared, 0o640); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"shared/alias.yaml":     "hosts.yaml",
		"inventories/test.yaml": "../shared/alias.yaml",
		"inventories/prod.yaml": "../shared/hosts.yaml",
	}
	if err := os.MkdirAll(filepath.Join(dir, "inventories"), 0o755); err != nil {
		t.Fatal(err)
	}
	for link, target := range links {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Fatal(err)
		}
	}
	if n, files, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path}); err != nil || n != 1 || !slices.Equal(files, []string{"inventories/prod.yaml"}) {
		t.Fatalf("Rekey = %d secrets in %v, %v; want 1 in inventories/prod.yaml", n, files, err)
	}
	for link, target := range links {
		if got, err := os.Readlink(filepath.Join(dir, link)); err != nil || got != target {
			t.Errorf("%s = %q, %v; want a link to %s", link, got, err, target)
		}
	}
	info, err := os.Stat(shared)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("target mode = %v, want 0640", info.Mode().Perm())
	}
	data, err := os.ReadFile(shared)
	if err != nil {
		t.Fatal(err)
	}
	texts := secretTexts(string(data))
	if len(texts) != 1 {
		t.Fatalf("target has %d secrets:\n%s", len(texts), data)
	}
	if got, err := secret.Decrypt(texts[0], []age.Identity{next.id}); err != nil || got != "hunter2" {
		t.Errorf("target secret = %q, %v; want it for the new key", got, err)
	}
}

// secretTexts returns the base64 texts after !secret in a file, in order.
func secretTexts(s string) []string {
	var out []string
	for {
		i := strings.Index(s, "!secret ")
		if i < 0 {
			return out
		}
		s = strings.TrimLeft(s[i+len("!secret "):], `"`)
		end := strings.IndexAny(s, "\" ,]\n")
		out = append(out, s[:end])
		s = s[end:]
	}
}

// spec: YAML (anchors and aliases); Variables/Secrets
func TestSecretAlias(t *testing.T) {
	k := newKey(t)
	text := k.encrypt(t, "hunter2")
	files := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + k.id.Recipient().String() + "]\nvars:\n  users: {}\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: &pw !secret " + text + "\ngroups:\n  all:\n    vars:\n      users:\n        alice: *pw\n",
		"pipelines/site.yaml":   stage("      - file:\n          path: /a\n          content: !tpl \"{{ vars.pw }} {{ vars.users.alice }}\\n\"\n"),
	}
	dir := writeProject(t, files)
	if _, err := Validate(dir, "", nil); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	p, err := Load(t.Context(), dir, "", "site", nil, k.keys())
	if err != nil {
		t.Fatal(err)
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		t.Fatal(err)
	}
	steps, err := p.Pipeline.Stages[0].Steps[0].Eval(env)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(steps[0].Args.(*module.File).Data); got != "hunter2 hunter2\n" {
		t.Errorf("data = %q", got)
	}
	if got := shownLines(steps[0]); got != "(secret) (secret)\n" {
		t.Errorf("shown = %q", got)
	}
}

// spec: Variables/Secrets (winch secret rekey); Inventory
func TestRekeyKeepsEqualValuesEqual(t *testing.T) {
	k := newKey(t)
	text := k.encrypt(t, "hunter2")
	inv := "hosts:\n  web1: {}\ngroups:\n  a:\n    hosts: [web1]\n    vars:\n      pw: !secret " + text + "\n  b:\n    hosts: [web1]\n    vars:\n      pw: !secret " + text + "\n"
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + k.id.Recipient().String() + "]\n",
		"inventories/test.yaml": inv,
		"pipelines/site.yaml":   readsPipeline("pw"),
	})
	if _, err := Load(t.Context(), dir, "", "site", nil, k.keys()); err != nil {
		t.Fatalf("Load before rekey: %v", err)
	}
	if _, _, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path}); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(t.Context(), dir, "", "site", nil, k.keys()); err != nil {
		t.Errorf("Load after rekey: %v", err)
	}
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekeyTaggedNodeOnly(t *testing.T) {
	k, next, other := newKey(t), newKey(t), newKey(t)
	// The old texts have two recipients, the new ones one: each new text is
	// shorter than the old.
	recs, err := secret.ParseRecipients([]string{k.id.Recipient().String(), other.id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	var c, d string
	for p, plain := range map[*string]string{&c: "hunter2", &d: "other"} {
		if *p, err = secret.Encrypt(plain, recs); err != nil {
			t.Fatal(err)
		}
	}
	e := strings.Repeat("é", 2*len(c))
	// An item is "!" and the plaintext for a secret, else the plain value.
	tests := []struct {
		name, list string
		want       []string
	}{
		{"plain copy before the secret", "[C, !secret C]", []string{c, "!hunter2"}},
		{"quoted values", `["C", !secret "C"]`, []string{c, "!hunter2"}},
		{"wide characters before", "[E, C, !secret C]", []string{e, c, "!hunter2"}},
		{"two secrets", "[!secret C, !secret D]", []string{"!hunter2", "!other"}},
		{"two equal secrets and a copy", "[!secret C, C, !secret C]", []string{"!hunter2", c, "!hunter2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			list := strings.NewReplacer("C", c, "D", d, "E", e).Replace(tt.list)
			dir := writeProject(t, map[string]string{
				"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + next.id.Recipient().String() + "]\n",
				"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      list: " + list + "\n",
				"pipelines/site.yaml":   "stages:\n  - {name: a, hosts: all, steps: []}\n",
			})
			if _, _, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path}); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "inventories", "test.yaml"))
			if err != nil {
				t.Fatal(err)
			}
			n, err := yamlx.Parse("test.yaml", data)
			if err != nil {
				t.Fatal(err)
			}
			items := find(n, []string{"hosts", "web1", "vars", "list"}).Value.Items
			if len(items) != len(tt.want) {
				t.Fatalf("list after rekey:\n%s", data)
			}
			for i, item := range items {
				text, _ := item.Value.(string)
				got := text
				if item.Tag == "!secret" {
					plain, err := secret.Decrypt(text, []age.Identity{next.id})
					if err != nil {
						t.Errorf("item %d does not decrypt with the new key: %v", i, err)
					}
					got = "!" + plain
				}
				if got != tt.want[i] {
					t.Errorf("item %d = %q, want %q", i, got, tt.want[i])
				}
			}
		})
	}
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekeyLineBreakInString(t *testing.T) {
	k, next := newKey(t), newKey(t)
	// YAML counts U+2028 as a line break, so the tag is on line 3 for yaml
	// and the file has only two lines.
	inv := "hosts:\n  web1:\n    vars:\n      a: \"x\u2028\"\n      pw: !secret " + k.encrypt(t, "hunter2") + "\n"
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + next.id.Recipient().String() + "]\n",
		"inventories/test.yaml": inv,
		"pipelines/site.yaml":   "stages:\n  - {name: a, hosts: all, steps: []}\n",
	})
	if _, _, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path}); err == nil {
		t.Error("Rekey succeeded, want an error")
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "inventories", "test.yaml")); string(data) != inv {
		t.Error("inventories/test.yaml changed")
	}
}

// spec: Variables/Secrets (winch secret rekey, the load warning); Project layout
func TestInventoryInWinchYAML(t *testing.T) {
	k, next := newKey(t), newKey(t)
	dir := writeProject(t, map[string]string{
		"winch.yaml": "name: acme\ninventory: prod\nrecipients: [" + next.id.Recipient().String() + "]\n" +
			"inventories:\n  prod:\n    hosts:\n      web1:\n        vars:\n          pw: !secret " + k.encrypt(t, "hunter2") + "\n          token: " + fakeSecret(t, "ghp.txt") + "\n",
		"inventories/test.yaml": "",
		"pipelines/site.yaml":   readsPipeline("pw", "token"),
	})
	n, files, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path})
	if err != nil || n != 1 || !slices.Equal(files, []string{"winch.yaml"}) {
		t.Errorf("Rekey = %d in %v, %v; want the secret of winch.yaml", n, files, err)
	}
	warnings, err := Validate(dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0].Pos.File != "winch.yaml" {
		t.Errorf("warnings = %v, want one in winch.yaml", warnings)
	}
}

// spec: Variables/Secrets; CLI (winch validate)
func TestValidateChecksSecretForm(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret YWdl\n",
		"pipelines/site.yaml":   "stages:\n  - {name: a, hosts: all, steps: []}\n",
	})
	if _, err := Validate(dir, "", nil); err == nil || err.Error() != "inventories/test.yaml:4:11: !secret: the value is not an age file" {
		t.Errorf("Validate = %q", err)
	}
}

// spec: Variables/Secrets in output (two evaluations); Variables
func TestSecretPlaces(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{name: "a list in the inventory", files: map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: x\n      users: {list: [{{secret:first-secret}}, plain]}\n",
			"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: !tpl \"{{ vars.users.list[0] }} {{ vars.users.list[1] }}\\n\"\n"),
		}, want: "(secret) plain\n"},
		{name: "a recipe default", files: map[string]string{
			"recipes/r/recipe.yaml": "vars:\n  r_key: {{secret:recipe-secret}}\nsteps:\n  - file:\n      path: /a\n      content: !tpl \"k={{ vars.r_key }}\\n\"\n",
		}, want: "k=(secret)\n"},
		{name: "a loop whose length depends on a secret", files: map[string]string{
			"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: !tpl \"{{ item }}\\n\"\n    loop: !expr 'split(vars.pw, \"t\")'\n"),
		}, want: "(secret)\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			steps, _, err := evalSecret(t, "", tt.files)
			if err != nil {
				t.Fatal(err)
			}
			if got := shownLines(steps[0]); got != tt.want {
				t.Errorf("shown = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets in output (two evaluations: a failed placeholder
// evaluation shows the whole argument)
func TestSecretArgumentFailsWithPlaceholders(t *testing.T) {
	files := map[string]string{
		"recipes/r/recipe.yaml": "vars:\n  r_m: {hunter2: found}\nsteps:\n  - file:\n      path: !tpl \"/etc/{{ vars.r_m[vars.pw] }}\"\n      content: x\n",
	}
	steps, _, err := evalSecret(t, "", files)
	if err != nil {
		t.Fatal(err)
	}
	if got := steps[0].Args.Main(); got != "/etc/found" {
		t.Errorf("path = %q", got)
	}
	if got := steps[0].Shown().Args.Main(); got != "(secret)" {
		t.Errorf("shown main = %q, want (secret)", got)
	}
}

// spec: Variables/Secrets in output (two evaluations); CLI/Errors
func TestSecretDefaultError(t *testing.T) {
	files := map[string]string{
		"recipes/r/recipe.yaml": "vars:\n  r_n: !expr 'string(int(vars.pw))'\nsteps:\n  - file:\n      path: /a\n      content: !expr vars.r_n\n",
	}
	_, _, err := evalSecret(t, "", files)
	if err == nil || strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), `vars.r_n: invalid operation: int((secret))`) {
		t.Errorf("error = %v", err)
	}
}

// spec: Variables/Secrets (winch secret rekey)
func TestRekeyEveryInventory(t *testing.T) {
	k, next := newKey(t), newKey(t)
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + next.id.Recipient().String() + "]\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret " + k.encrypt(t, "test-pw") + "\n",
		"inventories/prod.yml":  "hosts:\n  web2:\n    vars:\n      pw: !secret " + k.encrypt(t, "prod-pw") + "\n",
		"pipelines/site.yaml":   "stages:\n  - {name: a, hosts: all, steps: []}\n",
	})
	n, files, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path})
	if want := []string{"inventories/prod.yml", "inventories/test.yaml"}; err != nil || n != 2 || !slices.Equal(files, want) {
		t.Fatalf("Rekey = %d secrets in %v, %v; want 2 in %v", n, files, err, want)
	}
	for name, plain := range map[string]string{"inventories/prod.yml": "prod-pw", "inventories/test.yaml": "test-pw"} {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		texts := secretTexts(string(data))
		if len(texts) != 1 {
			t.Fatalf("%s has %d secrets:\n%s", name, len(texts), data)
		}
		if got, err := secret.Decrypt(texts[0], []age.Identity{next.id}); err != nil || got != plain {
			t.Errorf("%s: secret = %q, %v; want %q for the new key", name, got, err, plain)
		}
	}
}

// spec: Variables/Secrets in output (the load warning); CLI (--inventory)
func TestLoadWarningInventoryFlag(t *testing.T) {
	inventory := "hosts:\n  web1:\n    vars:\n      token: " + fakeSecret(t, "ghp.txt") + "\n"
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\n",
		"inventories/prod.yaml": inventory,
		"pipelines/site.yaml":   readsPipeline("token"),
	})
	want := "inventories/prod.yaml:4:14: this looks like a GitHub token; use !secret"
	warnings, err := Validate(dir, "prod", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(warnings) != 1 || warnings[0].Error() != want {
		t.Errorf("Validate warnings = %v, want [%s]", warnings, want)
	}
	p, err := Load(t.Context(), dir, "prod", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Warnings) != 1 || p.Warnings[0].Error() != want {
		t.Errorf("Load warnings = %v, want [%s]", p.Warnings, want)
	}
}

// spec: Variables/Secrets in output (the load warning)
func TestLoadWarningInventoryOnce(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      token: " + fakeSecret(t, "ghp.txt") + "\n",
		"pipelines/site.yaml":   readsPipeline("token"),
	})
	if err := os.Symlink("test.yaml", filepath.Join(dir, "inventories", "link.yaml")); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"test", "link"} {
		warnings, err := Validate(dir, file, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(warnings) != 1 {
			t.Errorf("--inventory %s: warnings = %v, want one", file, warnings)
		}
	}
}

// spec: Variables/Secrets (winch secret init)
func TestAddRecipient(t *testing.T) {
	const a = "age1qyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqszqgpqyqs3290gq"
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	key := id.Recipient().String()
	tests := []struct {
		name, cfg, want string
	}{
		{"a list at column 1", "name: acme\nrecipients:\n- " + a + "\n", "name: acme\nrecipients:\n- " + a + "\n- " + key + "\n"},
		{"no final newline", "name: acme\nrecipients:\n  - " + a, "name: acme\nrecipients:\n  - " + a + "\n  - " + key + "\n"},
		{"an anchored list", "name: acme\nrecipients: &r\n  - " + a + "\n", "name: acme\nrecipients: &r\n  - " + a + "\n  - " + key + "\n"},
		{"an alias item", "name: acme\nvars:\n  alice: &a " + a + "\nrecipients:\n  - *a\n", ""},
		{"an item of two lines", "name: acme\nrecipients:\n  - >-\n    " + a + "\n", ""},
		{"a flow list", "name: acme\nrecipients: [" + a + "]\n", ""},
		{"an empty flow list", "name: acme # the project\nrecipients: []\n\n# Variables.\nvars: {}\n", "name: acme # the project\nrecipients:\n  - " + key + "\n\n# Variables.\nvars: {}\n"},
		{"an empty flow list with a comment", "name: acme\nrecipients: [ ] # the team\nvars: {}\n", "name: acme\nrecipients: # the team\n  - " + key + "\nvars: {}\n"},
		{"an empty flow list, no final newline", "name: acme\nrecipients: []", "name: acme\nrecipients:\n  - " + key + "\n"},
		{"an indented empty flow list", "  name: acme\n  recipients: []\n", "  name: acme\n  recipients:\n    - " + key + "\n"},
		{"an empty flow list on its own line", "name: acme\nrecipients:\n  []\n", "name: acme\nrecipients:\n\n  - " + key + "\n"},
		{"an empty flow list of two lines", "name: acme\nrecipients: [\n]\n", ""},
		{"an anchored empty flow list", "name: acme\nrecipients: &r []\n", ""},
		{"a flow map", "{name: acme}\n", ""},
		{"a document end", "name: acme\n...\n", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "winch.yaml")
			if err := os.WriteFile(path, []byte(tt.cfg), 0o644); err != nil {
				t.Fatal(err)
			}
			edit, err := AddRecipient(dir, key)
			if got, _ := os.ReadFile(path); string(got) != tt.cfg {
				t.Fatalf("AddRecipient wrote winch.yaml: %q", got)
			}
			if tt.want == "" {
				if err == nil || !strings.Contains(err.Error(), "cannot add the public key to recipients in winch.yaml; add it by hand") {
					t.Errorf("err %v; want an error", err)
				}
				return
			}
			if err != nil || edit == nil {
				t.Fatalf("edit %v, err %v", edit, err)
			}
			if err := edit.Write(); err != nil {
				t.Fatal(err)
			}
			if got, _ := os.ReadFile(path); string(got) != tt.want {
				t.Errorf("winch.yaml %q; want %q", got, tt.want)
			}
		})
	}
	t.Run("no project file", func(t *testing.T) {
		_, err := AddRecipient(t.TempDir(), key)
		if want := "winch.yaml does not exist; run winch in the project directory"; err == nil || err.Error() != want {
			t.Errorf("err %v; want %q", err, want)
		}
	})
	t.Run("a link", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "winch.yaml")
		if err := os.WriteFile(target, []byte("name: acme\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "winch.yaml")); err != nil {
			t.Fatal(err)
		}
		edit, err := AddRecipient(dir, key)
		if err != nil {
			t.Fatal(err)
		}
		if err := edit.Write(); err != nil {
			t.Fatal(err)
		}
		if got, _ := os.ReadFile(target); string(got) != "name: acme\nrecipients:\n  - "+key+"\n" {
			t.Errorf("target %q", got)
		}
		if info, err := os.Lstat(filepath.Join(dir, "winch.yaml")); err != nil || info.Mode()&os.ModeSymlink == 0 {
			t.Errorf("winch.yaml is no longer a link: %v", err)
		}
	})
}

// readsPipeline returns a pipeline with a step that reads the variables
// names.
func readsPipeline(names ...string) string {
	content := ""
	for _, n := range names {
		content += "{{ vars." + n + " }}"
	}
	return "stages:\n  - name: a\n    hosts: all\n    steps:\n      - file:\n          path: /a\n          content: !tpl \"" + content + "\"\n          mode: \"0600\"\n"
}

// spec: Project layout; CLI (winch fmt, winch secret init, winch secret rekey, winch secret generate)
func TestWinchYML(t *testing.T) {
	k, next := newKey(t), newKey(t)
	write := func(t *testing.T, cfg string) string {
		return writeProject(t, map[string]string{
			"winch.yaml":            "",
			"winch.yml":             cfg,
			"inventories/test.yaml": "",
			"pipelines/site.yaml":   readsPipeline("pw"),
		})
	}
	read := func(t *testing.T, dir string) string {
		data, err := os.ReadFile(filepath.Join(dir, "winch.yml"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	inv := "inventories:\n  test:\n    hosts:\n      web1:\n"
	t.Run("fmt", func(t *testing.T) {
		dir := write(t, "name: acme\nvars:\n    pw: x\n"+inv)
		if files, err := Format(dir); err != nil || !slices.Equal(files, []string{"winch.yml"}) {
			t.Errorf("Format = %v, %v; want [winch.yml]", files, err)
		}
		if got, want := read(t, dir), "name: acme\nvars:\n  pw: x\n"+inv; got != want {
			t.Errorf("winch.yml:\n%s\nwant\n%s", got, want)
		}
	})
	t.Run("validate", func(t *testing.T) {
		dir := write(t, "name: acme\nvars:\n  pw: x\n"+inv)
		if _, err := Validate(dir, "", nil); err != nil {
			t.Errorf("Validate: %v", err)
		}
	})
	t.Run("add recipient with both files", func(t *testing.T) {
		dir := write(t, "name: acme\n"+inv)
		if err := os.WriteFile(filepath.Join(dir, "winch.yaml"), []byte("name: acme\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		_, err := AddRecipient(dir, k.id.Recipient().String())
		if want := "the project file is both winch.yaml and winch.yml; keep one of the two"; err == nil || err.Error() != want {
			t.Errorf("err %v; want %q", err, want)
		}
	})
	t.Run("add recipient", func(t *testing.T) {
		dir := write(t, "name: acme\n"+inv)
		edit, err := AddRecipient(dir, k.id.Recipient().String())
		if err != nil || edit == nil {
			t.Fatalf("AddRecipient = %v, %v", edit, err)
		}
		if err := edit.Write(); err != nil {
			t.Fatal(err)
		}
		if got := read(t, dir); !strings.Contains(got, "recipients:\n  - "+k.id.Recipient().String()) {
			t.Errorf("winch.yml:\n%s", got)
		}
	})
	t.Run("rekey", func(t *testing.T) {
		dir := write(t, "name: acme\nrecipients: ["+next.id.Recipient().String()+"]\nvars:\n  pw: !secret "+k.encrypt(t, "hunter2")+"\n"+inv)
		if n, files, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path}); err != nil || n != 1 || !slices.Equal(files, []string{"winch.yml"}) {
			t.Errorf("Rekey = %d, %v, %v; want 1 in [winch.yml]", n, files, err)
		}
		texts := secretTexts(read(t, dir))
		if len(texts) != 1 {
			t.Fatalf("%d secrets in winch.yml", len(texts))
		}
		if got, err := secret.Decrypt(texts[0], []age.Identity{next.id}); err != nil || got != "hunter2" {
			t.Errorf("secret = %q, %v; want hunter2 for the new key", got, err)
		}
	})
	t.Run("generate", func(t *testing.T) {
		dir := write(t, "name: acme\nrecipients: ["+k.id.Recipient().String()+"]\n"+inv)
		if line, err := writeSecret(dir, "inventories.test.groups.all.vars.pw"); err != nil || line != "added inventories.test.groups.all.vars.pw in winch.yml" {
			t.Errorf("writeSecret = %q, %v", line, err)
		}
		if got := read(t, dir); len(secretTexts(got)) != 1 {
			t.Errorf("winch.yml:\n%s", got)
		}
	})
	t.Run("generate at the top", func(t *testing.T) {
		dir := write(t, "name: acme\nrecipients: ["+k.id.Recipient().String()+"]\nhosts:\n  web1:\n")
		if line, err := writeSecret(dir, "groups.all.vars.pw"); err != nil || line != "added groups.all.vars.pw in winch.yml" {
			t.Errorf("writeSecret = %q, %v", line, err)
		}
		if got := read(t, dir); len(secretTexts(got)) != 1 {
			t.Errorf("winch.yml:\n%s", got)
		}
	})
}

// spec: Variables/Secrets (winch validate warns about the recipients)
func TestValidateWarnsOldRecipients(t *testing.T) {
	tests := []struct {
		name              string
		encrypted, listed int
		want              string
	}{
		{"a member joined", 2, 3, "this secret is encrypted for 2 public keys; winch.yaml lists 3; a member who can read it must run winch secret rekey"},
		{"one recipient", 1, 2, "this secret is encrypted for 1 public key; winch.yaml lists 2; a member who can read it must run winch secret rekey"},
		{"a member left", 3, 1, "this secret is encrypted for 3 public keys; winch.yaml lists 1; a member who can read it must run winch secret rekey"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var keys []testKey
			var pubs []string
			for range max(tt.encrypted, tt.listed) {
				k := newKey(t)
				keys = append(keys, k)
				pubs = append(pubs, k.id.Recipient().String())
			}
			rec, err := secret.ParseRecipients(pubs[:tt.encrypted])
			if err != nil {
				t.Fatal(err)
			}
			text, err := secret.Encrypt("hunter2", rec)
			if err != nil {
				t.Fatal(err)
			}
			dir := writeProject(t, map[string]string{
				"winch.yaml":            "name: acme\ninventory: test\nrecipients:\n  - " + strings.Join(pubs[:tt.listed], "\n  - ") + "\n",
				"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      pw: !secret " + text + "\n",
				"pipelines/site.yaml":   readsPipeline("pw"),
			})
			warnings, err := Validate(dir, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			want := "inventories/test.yaml:4:11: " + tt.want
			if len(warnings) != 1 || warnings[0].Error() != want {
				t.Errorf("warnings = %v, want %q", warnings, want)
			}
			if _, _, err := Rekey(t.Context(), dir, secret.Identity{Path: keys[0].path}); err != nil {
				t.Fatal(err)
			}
			if warnings, err := Validate(dir, "", nil); err != nil || len(warnings) != 0 {
				t.Errorf("after rekey: warnings = %v, %v", warnings, err)
			}
		})
	}
}

// spec: Variables/Secrets in output; CLI/Output (a command of several lines)
func TestSecretCommandOfSeveralLines(t *testing.T) {
	files := map[string]string{
		"recipes/r/recipe.yaml": `steps:
  - cmd:
      command: !tpl "curl -H t:{{ vars.pw }}\nrm -rf /srv/x\nnotify {{ vars.pw }}"
    then: !tpl "a {{ vars.pw }}\nrm -rf /srv/y\nb {{ vars.pw }}"
  - file:
      path: /a
      content: x
      validate: !tpl "c {{ vars.pw }}\nrm -rf /srv/z\nd {{ vars.pw }}"
`,
	}
	steps, _, err := evalSecret(t, "", files)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, got, want string }{
		{"command", steps[0].Shown().Args.Main(), "curl -H t:(secret)\nrm -rf /srv/x\nnotify (secret)"},
		{"then", steps[0].Shown().Then, "a (secret)\nrm -rf /srv/y\nb (secret)"},
		{"validate", steps[1].Shown().Args.(*module.File).ValidateCommand(), "c (secret)\nrm -rf /srv/z\nd (secret)"},
	} {
		if c.got != c.want {
			t.Errorf("shown %s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

// spec: Variables/Secrets in output (two evaluations: a failed placeholder
// evaluation shows the whole argument)
func TestSecretValidateFailsWithPlaceholders(t *testing.T) {
	files := map[string]string{
		// A placeholder gives a list, which is not a command.
		"recipes/r/recipe.yaml": "steps:\n  - file:\n      path: /a\n      content: x\n      validate: !expr 'vars.pw == \"hunter2\" ? \"check h\" : [1]'\n",
	}
	steps, _, err := evalSecret(t, "", files)
	if err != nil {
		t.Fatal(err)
	}
	if got := steps[0].Args.(*module.File).ValidateCommand(); got != "check h" {
		t.Errorf("validate = %q", got)
	}
	if got := steps[0].Shown().Args.(*module.File).ValidateCommand(); got != "(secret)" {
		t.Errorf("shown validate = %q, want (secret)", got)
	}
}

// spec: Variables/Secrets in output (three evaluations); Modules/user
func TestSecretPassword(t *testing.T) {
	steps, _, err := evalSecret(t, "  - user:\n      name: alice\n      password: !expr vars.users.alice\n      comment: Alice\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	u := steps[0].Shown().Args.(*module.User)
	if u.Password != "(secret)" || u.Comment != "Alice" {
		t.Errorf("shown password %q, comment %q; want (secret), Alice", u.Password, u.Comment)
	}
}

// spec: Variables/Secrets in output (three evaluations)
func TestSecretPlainFieldBesideFailedCheck(t *testing.T) {
	// The placeholder is not a valid user name.
	steps, _, err := evalSecret(t, "  - cmd:\n      command: make\n      user: !expr vars.pw\n      dir: /srv/app\n", nil)
	if err != nil {
		t.Fatal(err)
	}
	st := steps[0]
	for _, c := range []struct{ name, got, want string }{
		{"command", st.Shown().Args.Main(), "make"},
		{"user", st.Shown().Args.(*module.Cmd).User, "(secret)"},
		{"dir", st.Shown().Args.(*module.Cmd).Dir, "/srv/app"},
	} {
		if c.got != c.want {
			t.Errorf("shown %s = %q, want %q", c.name, c.got, c.want)
		}
	}
}

// spec: Modules (commands)
func TestEvalCertbotHookSecret(t *testing.T) {
	const msg = "a certbot hook cannot hold a secret: certbot stores its hooks in a file that other users can read; read the secret in the hook from a root-only file that a file step writes"
	mail := map[string]string{"winch.yaml": strings.Replace(secretProject["winch.yaml"], "vars:\n", "vars:\n  mail: {{secret:ops@acme.com}}\n", 1)}
	for _, tt := range []struct {
		name, email, hook string
		files             map[string]string
		want              string
	}{
		{"deploy_hook from match", "a@example.com", `deploy_hook: !expr '"curl -u " + match("web1")[0].vars.pw'`, nil, "recipes/r/recipe.yaml:6:20: " + msg},
		{"pre_hook from match", "a@example.com", `pre_hook: !expr '"echo " + match("web1")[0].vars.pw'`, nil, "recipes/r/recipe.yaml:6:17: " + msg},
		{"a hook from match and a secret email", "!expr vars.mail", `post_hook: !expr '"echo " + match("web1")[0].vars.pw'`, mail, "recipes/r/recipe.yaml:6:18: " + msg},
		{"a plain hook and a secret email", "!expr vars.mail", "deploy_hook: systemctl reload nginx", mail, ""},
		{"a plain field of a map with a secret", "a@example.com", `post_hook: !expr '"echo " + match("web1")[0].vars.users.bob'`, nil, ""},
		{"no secret", "a@example.com", `deploy_hook: !expr '"echo " + match("web1")[0].vars.short'`, nil, ""},
		{"plain arguments", "a@example.com", "deploy_hook: systemctl reload nginx", nil, ""},
		{"a hook that fails with a placeholder", "a@example.com", `deploy_hook: !expr 'match("web1")[0].vars.pw != "hunter2" ? string(int(match("web1")[0].vars.pw)) : "echo ok"'`, nil, "recipes/r/recipe.yaml:6:20: " + msg},
		{"an email that fails with a placeholder", `!expr 'match("web1")[0].vars.pw != "hunter2" ? string(int(match("web1")[0].vars.pw)) : "a@example.com"'`, "deploy_hook: echo x", nil, ""},
		{"a loop over hosts", "a@example.com", "deploy_hook: !expr '\"echo \" + item.vars.pw'\n    loop: !expr 'match(\"web1\")'", nil, "recipes/r/recipe.yaml:6:20: " + msg},
		{"a plain hook in a loop over hosts", "a@example.com", "deploy_hook: echo x\n    loop: !expr 'match(\"web1\")'", nil, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			step := "  - certbot:\n      name: a\n      domains: [a.example.com]\n      email: " + tt.email + "\n      " + tt.hook + "\n"
			_, _, err := evalSecret(t, step, tt.files)
			if got := errText(err); got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Modules/repo (a source file that holds a secret fails the plan)
func TestEvalRepoSecret(t *testing.T) {
	const msg = "a repo step cannot hold a secret: every user of the host can read /etc/apt/sources.list.d/app.sources"
	const urlFix = "; for a user name and password, put them in /etc/apt/auth.conf.d/app.conf with mode 0600"
	repo := func(url, suite, components string) string {
		return "  - repo:\n      name: app\n      url: " + url + "\n      suite: " + suite + "\n      components: " + components + "\n"
	}
	const plain = "https://apt.example.com/debian"
	for _, tt := range []struct {
		name, step, want string
	}{
		{"secret in the url path", repo(`!tpl "https://apt.example.com/{{ vars.pw }}/debian"`, "trixie", "[main]"), "recipes/r/recipe.yaml:4:12: url: " + msg + urlFix},
		{"a default that reads a secret", repo(`!tpl "https://apt.example.com/{{ vars.line }}"`, "trixie", "[main]"), "recipes/r/recipe.yaml:4:12: url: " + msg + urlFix},
		{"a secret of a host from match", repo(`!expr '"https://apt.example.com/" + match("web1")[0].vars.pw'`, "trixie", "[main]"), "recipes/r/recipe.yaml:4:12: url: " + msg + urlFix},
		{"a loop over secrets", repo(`!tpl "https://apt.example.com/{{ item }}"`, "trixie", "[main]") + "    loop: !expr values(vars.users)\n", "recipes/r/recipe.yaml:4:12: url: " + msg + urlFix},
		{"suite", repo(plain, "!expr vars.pw", "[main]"), "recipes/r/recipe.yaml:5:14: suite: " + msg},
		{"a suite that fails with a placeholder", repo(plain, `!expr 'vars.pw == "hunter2" ? "trixie" : string(int(vars.pw))'`, "[main]"), "recipes/r/recipe.yaml:5:14: suite: " + msg},
		{"components", repo(plain, "trixie", "!expr '[vars.pw]'"), "recipes/r/recipe.yaml:6:19: components: " + msg},
		{"a plain field of a map with a secret", repo(`!tpl "https://apt.example.com/{{ vars.users.bob }}"`, "trixie", "[main]"), ""},
		{"a plain url in a loop over secrets", repo(plain, "trixie", "[main]") + "    loop: !expr values(vars.users)\n", ""},
		{"no secret", repo(`!tpl "https://apt.example.com/{{ vars.short }}"`, "trixie", "[main]"), ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := evalSecret(t, tt.step, nil)
			got := ""
			if err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Errorf("error = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets in output (the load warning); CLI/Messages
func TestScanProjectFix(t *testing.T) {
	tok := fakeSecret(t, "ghp.txt")
	vars := "use !secret"
	step := "put it in a variable with !secret, and read the variable here"
	inv := "move it into vars with !secret"
	files := map[string]string{
		"winch.yaml": "name: acme\nvars:\n  a: " + tok + "\nhosts:\n  web1:\n    vars:\n      b: " + tok + "\n" +
			"inventories:\n  prod:\n    groups:\n      all:\n        vars:\n          c: " + tok + "\n" +
			"recipes:\n  r:\n    vars:\n      r_d: " + tok + "\n    steps:\n      - file:\n          path: /a\n          content: " + tok + "\n",
		"inventories/test.yaml":   "hosts:\n  web1:\n    address: " + tok + "\ngroups:\n  web:\n    vars:\n      e: " + tok + "\n",
		"recipes/app/recipe.yaml": "vars:\n  app_f: " + tok + "\nsteps:\n  - file:\n      path: /a\n      content: " + tok + "\n",
		"recipes/app/files/b.txt": tok + "\n",
	}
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
	got, _, err := scanProject(dir, "winch.yaml", &stepFiles{byPath: map[string]*stepFile{"recipes/app/files/b.txt": {data: []byte(files["recipes/app/files/b.txt"])}}}, func([]byte) {})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"inventories/test.yaml:3:14: this looks like a GitHub token; " + inv,
		"inventories/test.yaml:7:10: this looks like a GitHub token; " + vars,
		"recipes/app/files/b.txt:1:1: this looks like a GitHub token; put it in a variable with !secret, and use template in place of source to read it with .vars",
		"recipes/app/recipe.yaml:2:10: this looks like a GitHub token; " + vars,
		"recipes/app/recipe.yaml:6:16: this looks like a GitHub token; " + step,
		"winch.yaml:3:6: this looks like a GitHub token; " + vars,
		"winch.yaml:7:10: this looks like a GitHub token; " + vars,
		"winch.yaml:13:14: this looks like a GitHub token; " + vars,
		"winch.yaml:17:12: this looks like a GitHub token; " + vars,
		"winch.yaml:21:20: this looks like a GitHub token; " + step,
	}
	var lines []string
	for _, w := range got {
		lines = append(lines, w.Error())
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

// spec: Variables/Secrets (winch secret rekey); CLI/Messages
func TestRekeyCannotReadOnce(t *testing.T) {
	k, other := newKey(t), newKey(t)
	dir := writeProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: a\nrecipients: [" + k.id.Recipient().String() + "]\n",
		"inventories/test.yaml": "",
		"inventories/a.yaml":    "hosts:\n  web1:\n    vars:\n      pw: !secret " + other.encrypt(t, "x") + "\n",
		"inventories/b.yaml":    "hosts:\n  web2:\n    vars:\n      pw: !secret " + other.encrypt(t, "y") + "\n",
	})
	_, _, err := Rekey(t.Context(), dir, secret.Identity{Path: k.path})
	want := "inventories/a.yaml:4:11: the secrets are not encrypted for the age key " + k.path + " yet; a member who can read them must run winch secret rekey"
	if err == nil || err.Error() != want {
		t.Errorf("Rekey = %v, want %q", err, want)
	}
}

// spec: Running a pipeline/Plan ("the content of each project file that the run loads")
func TestScanProjectLinkedDir(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"recipes/app/recipe.yaml":   "steps:\n  - file:\n      path: /a\n      template: templates/app.tmpl\n  - file:\n      path: /b\n      source: files/app.txt\n",
		"shared/templates/app.tmpl": "a\n",
		"shared/files/app.txt":      "b\n",
	})
	for _, sub := range []string{"templates", "files"} {
		if err := os.Symlink(filepath.Join("..", "..", "shared", sub), filepath.Join(dir, "recipes", "app", sub)); err != nil {
			t.Fatal(err)
		}
	}
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	sums := p.Sums()
	for _, file := range []string{"recipes/app/templates/app.tmpl", "recipes/app/files/app.txt"} {
		if sums[file] == "" {
			t.Errorf("no SHA-256 of %s: %v", file, sums)
		}
	}
}

// spec: Variables/Secrets in output (three evaluations, text filter)
func TestSecretStepMaskNames(t *testing.T) {
	const name = `!expr 'trimPrefix(vars.pw, "hun")'`
	for _, tt := range []struct{ name, steps, in string }{
		{"file owner", "  - file:\n      path: /a\n      content: x\n      owner: " + name + "\n", "user ter2"},
		{"dir group", "  - dir:\n      path: /a\n      group: " + name + "\n", "group ter2"},
		{"download owner", "  - download:\n      url: https://example.com/a\n      sha256: " + strings.Repeat("a", 64) + "\n      path: /a\n      owner: " + name + "\n", "user ter2"},
		{"user groups", "  - user:\n      name: app\n      groups: [" + name + "]\n", "group ter2"},
		{"user name", "  - user:\n      name: !expr 'upper(trimPrefix(vars.pw, \"hun\"))'\n", "user TER2"},
		{"cmd dir", "  - cmd:\n      command: make\n      user: " + name + "\n      dir: !expr '\"/srv/\" + trimPrefix(vars.pw, \"hun\")'\n", "user ter2, dir /srv/ter2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			steps, keys, err := evalSecret(t, tt.steps, nil)
			if err != nil {
				t.Fatal(err)
			}
			// The values that do not come from the secret stay.
			in := tt.in + ", /a app make root"
			want := strings.NewReplacer("ter2", secret.Mark, "TER2", secret.Mark).Replace(in)
			if got := steps[0].HostText(in, steps[0].Parts); got != want {
				t.Errorf("step mask: %q, want %q", got, want)
			}
			if got := keys.Filter.Parts([]string{in})[0]; got != in {
				t.Errorf("filter: %q, want %q", got, in)
			}
		})
	}
}
