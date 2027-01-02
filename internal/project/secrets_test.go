package project

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
	"filippo.io/age/plugin"

	"github.com/davidklassen/winch/internal/eval"
)

// canary is the plaintext of every secret of the test projects. No output
// and no error of a test may show it.
const canary = "CANARY-7f3a"

// noCanary fails the test when a text that winch would show holds the
// plaintext of a secret.
func noCanary(t *testing.T, texts ...string) {
	t.Helper()
	for _, s := range texts {
		if strings.Contains(s, canary) {
			t.Errorf("shows a secret: %s", s)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// noLeak returns a function that passes on the result of an evaluation
// and fails the test when its shown text or its error holds the canary.
func noLeak(t *testing.T) func(eval.Value, error) (eval.Value, error) {
	return func(v eval.Value, err error) (eval.Value, error) {
		t.Helper()
		noCanary(t, v.String(), fmt.Sprint(v), errText(err))
		return v, err
	}
}

func readSecrets(t *testing.T, p *Project, path, shown string) error {
	t.Helper()
	err := p.ReadSecrets(t.Context(), path, shown, nil)
	noCanary(t, errText(err))
	return err
}

// encrypt returns the canary as a !secret for r.
func encrypt(t *testing.T, r age.Recipient) string {
	t.Helper()
	var b bytes.Buffer
	w, err := age.Encrypt(&b, r)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte(canary)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func keyFile(t *testing.T, id *age.HybridIdentity) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(path, []byte("# a key\n"+id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// Secrets: the age key reads the secrets of the project.
func TestReadSecrets(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + id.Recipient().String() + "]\n" +
		"vars: {pw: !secret " + encrypt(t, id.Recipient()) + "}\n" +
		"steps:\n  - probe: {path: !tpl 'pass={{ vars.pw }}'}\n"})
	if len(p.Secrets) != 1 {
		t.Fatalf("secrets %v", p.Secrets)
	}
	s := p.Values(nil).Host(p.Hosts[0])
	if _, err := s.Var("pw"); err == nil {
		t.Errorf("a secret is read before ReadSecrets")
	}
	if err := readSecrets(t, p, keyFile(t, id), "age.key"); err != nil {
		t.Fatal(err)
	}
	v, err := noLeak(t)(p.Values(nil).Host(p.Hosts[0]).Eval(p.Stages[0].Steps[0].Fields["path"], nil))
	if err != nil {
		t.Fatal(err)
	}
	if v.String() != "pass=(secret)" || v.Reveal() != "pass="+canary {
		t.Errorf("got %q %q", v.String(), v.Reveal())
	}
}

// Apply: Ctrl-C stops the reading of the secrets, because an age plugin
// can wait a long time for a touch of a YubiKey.
func TestReadSecretsStopped(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + id.Recipient().String() + "]\n" +
		"vars: {pw: !secret " + encrypt(t, id.Recipient()) + "}\n" +
		"steps:\n  - probe: {path: !expr vars.pw}\n"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := p.ReadSecrets(ctx, keyFile(t, id), "age.key", nil); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// Secrets in output: a printed map shows its secret parts as (secret), and
// a map with a key computed from a secret is secret as a whole.
func TestPrintSecretMap(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + id.Recipient().String() + "]\n" +
		"vars:\n  pw: !secret " + encrypt(t, id.Recipient()) + "\n" +
		"  db: !expr '{\"user\": \"app\", \"pass\": vars.pw}'\n  m: !expr '{(vars.pw): 1}'\n" +
		"steps:\n  - probe: {path: !tpl '{{ vars.db }} {{ vars.m }}'}\n"})
	if err := readSecrets(t, p, keyFile(t, id), "age.key"); err != nil {
		t.Fatal(err)
	}
	v, err := noLeak(t)(p.Values(nil).Host(p.Hosts[0]).Eval(p.Stages[0].Steps[0].Fields["path"], nil))
	if err != nil {
		t.Fatal(err)
	}
	if v.String() != "map[pass:(secret) user:app] (secret)" || v.Reveal() != "map[pass:"+canary+" user:app] map["+canary+":1]" {
		t.Errorf("got %q %q", v.String(), v.Reveal())
	}
}

// damaged returns the canary as a !secret for r, with the last byte of
// the age file changed.
func damaged(t *testing.T, r age.Recipient) string {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(encrypt(t, r))
	if err != nil {
		t.Fatal(err)
	}
	data[len(data)-1] ^= 1
	return base64.StdEncoding.EncodeToString(data)
}

// Secrets: the errors for a missing key and for a key that cannot read
// the secrets.
func TestReadSecretsErrors(t *testing.T) {
	id, _ := age.GenerateHybridIdentity()
	other, _ := age.GenerateHybridIdentity()
	files := map[string]string{"winch.yaml": "name: a\nvars: {pw: !secret " + encrypt(t, id.Recipient()) + "}\n" +
		"steps:\n  - probe: {path: !expr vars.pw}\n"}
	p := mustLoad(t, files)
	err := readSecrets(t, p, filepath.Join(t.TempDir(), "age.key"), "~/.config/winch/age.key")
	want := "the project has secrets, but there is no age key at ~/.config/winch/age.key. Run winch secret init, or set WINCH_AGE_KEY to your key file."
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
	missing := filepath.Join(t.TempDir(), "my.key")
	err = readSecrets(t, p, missing, missing)
	want = "WINCH_AGE_KEY: open " + missing + ": no such file or directory"
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
	link := filepath.Join(t.TempDir(), "age.key")
	if err := os.Symlink("/nonexistent/key", link); err != nil {
		t.Fatal(err)
	}
	err = readSecrets(t, p, link, "~/.config/winch/age.key")
	want = "the age key ~/.config/winch/age.key is a dangling symbolic link to /nonexistent/key"
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
	err = readSecrets(t, p, keyFile(t, other), "age.key")
	want = "your age key cannot decrypt the secrets of this project. Ask another recipient to run winch secret rekey."
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
	bad := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(bad, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := readSecrets(t, p, bad, "age.key"); err == nil || err.Error() != "age.key: line 1 is not an age key" {
		t.Errorf("got %v", err)
	}

	for _, tt := range []struct{ name, secret, want string }{
		{"damaged", damaged(t, id.Recipient()), "winch.yaml:2:12: !secret: failed to decrypt and authenticate payload chunk, file may be corrupted or tampered with"},
	} {
		q := mustLoad(t, map[string]string{"winch.yaml": "name: a\nvars: {pw: !secret " + tt.secret + "}\nsteps:\n  - probe: {path: !expr vars.pw}\n"})
		if err := readSecrets(t, q, keyFile(t, id), "age.key"); err == nil || err.Error() != tt.want {
			t.Errorf("%s: got %v", tt.name, err)
		}
	}
	t.Setenv("PATH", t.TempDir())
	pluginKey := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(pluginKey, []byte(plugin.EncodeIdentity("winchtest", []byte{1, 2, 3})+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	q := mustLoad(t, files)
	if err := readSecrets(t, q, pluginKey, "age.key"); err == nil ||
		err.Error() != "winch.yaml:2:12: !secret: your age key requires age-plugin-winchtest, which was not found in PATH" {
		t.Errorf("plugin: got %v", err)
	}

	none := mustLoad(t, map[string]string{"winch.yaml": "name: a\n"})
	if err := readSecrets(t, none, "/nonexistent", "x"); err != nil {
		t.Errorf("a project without secrets needs no key: %v", err)
	}
}

// Secrets: the age key is the file ~/.config/winch/age.key, or the file
// that WINCH_AGE_KEY names.
func TestAgeKey(t *testing.T) {
	path, shown := AgeKey("", "/home/u")
	if path != "/home/u/.config/winch/age.key" || shown != "~/.config/winch/age.key" {
		t.Errorf("got %s %s", path, shown)
	}
	path, shown = AgeKey("/dev/fd/3", "/home/u")
	if path != "/dev/fd/3" || shown != "/dev/fd/3" {
		t.Errorf("got %s %s", path, shown)
	}
}

// Secrets in output: each step fails or prints in a way that reads the
// secret. No shown text and no error holds the plaintext.
func TestCanary(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	fields := []string{
		`!expr 'int(vars.pw)'`,
		`!expr '[int(vars.pw), 1][1]'`,
		`!expr '{"a": int(vars.pw), "b": 1}.b'`,
		`!expr 'let x = int(vars.pw); 1'`,
		`!expr 'duration(vars.pw)'`,
		`!expr 'vars.pw + 1'`,
		`!expr 'vars.pw[100]'`,
		`!expr 'vars.db.pass * 2'`,
		`!expr 'len(filter([1], int(vars.pw) == #))'`,
		`!expr 'false ? 1 : int(vars.db.pass)'`,
		`!expr 'vars.db'`,
		`!expr 'vars.m'`,
		`!expr 'host.vars.pw'`,
		`!expr 'map(hosts, int(.vars.pw))'`,
		`!tpl '{{ [int(vars.pw), 1][1] }}'`,
		`!tpl '{{ vars.db }} {{ vars.m }} {{ [vars.pw] }}'`,
		`!tpl '{{ if vars.pw }}x{{ end }}'`,
		`!tpl '{{ for x in vars.pw }}{{ end }}'`,
		`!tpl '{{ for k, v in vars.db }}{{ int(v) }}{{ end }}'`,
	}
	var steps strings.Builder
	for _, f := range fields {
		steps.WriteString("  - probe: {path: /a, extra: " + f + "}\n")
	}
	steps.WriteString("  - probe: {path: /a}\n    when: !expr vars.pw\n")
	steps.WriteString("  - probe: {path: /a}\n    loop: !expr vars.pw\n")
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + id.Recipient().String() + "]\n" +
		"vars:\n  pw: !secret " + encrypt(t, id.Recipient()) + "\n" +
		"  db: !expr '{\"user\": \"app\", \"pass\": vars.pw}'\n  m: !expr '{(vars.pw): 1}'\n" +
		"steps:\n" + steps.String()})
	if err := readSecrets(t, p, keyFile(t, id), "age.key"); err != nil {
		t.Fatal(err)
	}
	s := p.Values(nil).Host(p.Hosts[0])
	for _, st := range p.Stages[0].Steps {
		if x := st.Fields["extra"]; x != nil {
			_, _ = noLeak(t)(s.Eval(x, nil))
		}
		_, err := s.When(st)
		noCanary(t, errText(err))
		items, err := s.Loop(st)
		noCanary(t, errText(err), fmt.Sprint(items))
	}
}
