package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"filippo.io/age"
	"filippo.io/age/plugin"

	"github.com/davidklassen/winch/internal/project"
)

// newKey makes an age key in a new file. It returns the path of the file
// and the public key.
func newKey(t *testing.T) (path, public string) {
	t.Helper()
	return newKeyOf(t, true)
}

func newKeyOf(t *testing.T, classic bool) (path, public string) {
	t.Helper()
	key, public, err := project.NewKey(classic)
	if err != nil {
		t.Fatal(err)
	}
	path = filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	return path, public
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// decrypted returns what winch secret decrypt prints for the path, with
// the age key in the file key.
func decrypted(t *testing.T, key, path string) string {
	t.Helper()
	t.Setenv("WINCH_AGE_KEY", key)
	code, stdout, stderr := run(t, "secret", "decrypt", path)
	if code != 0 || stderr != "" {
		t.Errorf("decrypt %s: exit %d, %s", path, code, stderr)
	}
	return stdout
}

var secretRe = regexp.MustCompile(`!secret [A-Za-z0-9+/=]+`)

// layout returns the text of a file with each secret taken out.
func layout(text string) string {
	return secretRe.ReplaceAllString(text, "!secret X")
}

// Secrets: winch secret init makes the age key, when there is none, and
// adds its public key to recipients.
func TestSecretInit(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("WINCH_AGE_KEY", "")
	inProject(t, map[string]string{"winch.yaml": "name: a # the project\n"})

	code, stdout, stderr := run(t, "secret", "init")
	if code != 0 || stderr != "" || stdout != "generated the age key ~/.config/winch/age.key\nadded your public key to recipients in winch.yaml\n" {
		t.Fatalf("got %d\n%s\n%s", code, stdout, stderr)
	}
	keyFile := filepath.Join(home, ".config", "winch", "age.key")
	ids, err := project.Identities(keyFile, "age.key", nil)
	if err != nil || len(ids) != 1 {
		t.Fatalf("got %v, %v", ids, err)
	}
	public, _ := project.PublicKey(ids[0])
	if got, want := readFile(t, "winch.yaml"), "name: a # the project\nrecipients:\n  - "+public+"\n"; got != want {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", got, want)
	}
	if info, _ := os.Stat(keyFile); info.Mode().Perm() != 0o600 {
		t.Errorf("the key file has the mode %v", info.Mode())
	}
	if info, _ := os.Stat(filepath.Dir(keyFile)); info.Mode().Perm() != 0o700 {
		t.Errorf("the directory of the key has the mode %v", info.Mode())
	}
	if code, _, stderr := run(t, "validate"); code != 0 {
		t.Errorf("validate: %s", stderr)
	}

	if !strings.HasPrefix(public, "age1") || strings.HasPrefix(public, "age1pq1") {
		t.Errorf("the new key is not an X25519 key: %s", public)
	}

	// A second run changes nothing.
	key, yaml := readFile(t, keyFile), readFile(t, "winch.yaml")
	code, stdout, stderr = run(t, "secret", "init")
	if code != 0 || stdout != "using the existing age key ~/.config/winch/age.key\n" || stderr != "" || readFile(t, keyFile) != key || readFile(t, "winch.yaml") != yaml {
		t.Errorf("the second run: got %d\n%s\n%s", code, stdout, stderr)
	}

	// The key stays, and its public key goes into another project.
	_, other := newKey(t)
	inProject(t, map[string]string{"winch.yaml": "name: b\nrecipients: [" + other + "] # the team\n"})
	code, stdout, stderr = run(t, "secret", "init")
	if code != 0 || stderr != "" || stdout != "using the existing age key ~/.config/winch/age.key\nadded your public key to recipients in winch.yaml\n"+
		"ask another recipient to run winch secret rekey, so that your key can decrypt the existing secrets\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if got, want := readFile(t, "winch.yaml"), "name: b\nrecipients: ["+other+", "+public+"] # the team\n"; got != want || readFile(t, keyFile) != key {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", got, want)
	}
}

// Secrets: the age key is the file that WINCH_AGE_KEY names. init makes
// the key there. Without a winch.yaml, it makes no key.
func TestSecretInitKeyFile(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	keyFile := filepath.Join(t.TempDir(), "keys", "my.key")
	t.Setenv("WINCH_AGE_KEY", keyFile)
	inProject(t, map[string]string{"other.yaml": ""})
	code, stdout, stderr := run(t, "secret", "init")
	if code != exitUsage || stdout != "" || stderr != "winch secret init: winch.yaml not found in the current directory\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(keyFile); err == nil {
		t.Errorf("init made a key without a project")
	}

	inProject(t, map[string]string{"winch.yaml": "name: a\nrecipients: !include keys.yaml\n", "keys.yaml": "# the team\n[]\n"})
	code, stdout, stderr = run(t, "secret", "init")
	if code != 0 || stderr != "" || stdout != "generated the age key "+keyFile+"\nadded your public key to recipients in keys.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	ids, err := project.Identities(keyFile, keyFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	public, _ := project.PublicKey(ids[0])
	if got := readFile(t, "keys.yaml"); got != "# the team\n["+public+"]\n" {
		t.Errorf("keys.yaml:\n%s", got)
	}

	// A key file that winch cannot read is not replaced.
	if err := os.WriteFile(keyFile, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr = run(t, "secret", "init")
	if code != exitFailed || stdout != "" || stderr != "winch secret init: "+keyFile+": line 1 is not an age key\n" || readFile(t, keyFile) != "hello\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// secretProject is a project of two files with secrets for alice. It
// returns the key files of alice and bob.
func secretProject(t *testing.T, plain map[string]string) (alice, bob string) {
	t.Helper()
	alice, alicePublic := newKey(t)
	bob, bobPublic := newKey(t)
	t.Setenv("WINCH_AGE_KEY", alice)
	to, err := project.ParseRecipients([]string{alicePublic}, nil)
	if err != nil {
		t.Fatal(err)
	}
	enc := func(name string) string {
		file, err := project.Encrypt(plain[name], to)
		if err != nil {
			t.Fatal(err)
		}
		return "!secret " + file
	}
	inProject(t, map[string]string{
		"proj/winch.yaml": "name: shop # the shop\nrecipients:\n  - " + alicePublic + " # alice\n  - " + bobPublic + "\n\n" +
			"hosts:\n  db1.shop.com:\n    vars:\n      port: 5432\n      pw: " + enc("pw") + " # the database\n" +
			"vars:\n  - !include ../common.yaml\n  - domain: staging.shop.com\n    api: {key: " + enc("api") + "}\n",
		"common.yaml": "# shared by staging and prod\nenvfiles:\n  conva:\n    # rotate in March\n    DEEPGRAM_API_KEY: " + enc("deepgram") + "\n    OTHER: plain\n",
	})
	t.Chdir("proj")
	return alice, bob
}

// Secrets: winch secret encrypt encrypts a value from a pipe. Without a
// path, it prints the !secret line. A one-line value loses its trailing
// newline. winch secret decrypt prints the plaintext of a !secret line
// on stdin.
func TestSecretEncryptPrints(t *testing.T) {
	alice, bob := secretProject(t, map[string]string{})
	for in, want := range map[string]string{
		"hunter2\n":        "hunter2",
		"hunter2":          "hunter2",
		"hunter2\r\n":      "hunter2",
		"two\r\nlines\r\n": "two\r\nlines\r\n",
		"two\nlines\n":     "two\nlines\n",
		"two\nlines":       "two\nlines",
		"  spaces \t\n":    "  spaces \t",
		"-----BEGIN\n\n\n": "-----BEGIN\n\n\n",
	} {
		yaml := readFile(t, "winch.yaml")
		code, line, stderr := runIn(t, in, "secret", "encrypt")
		if code != 0 || stderr != "" || !regexp.MustCompile(`^!secret [A-Za-z0-9+/=]+\n$`).MatchString(line) {
			t.Fatalf("%q: got %d\n%s\n%s", in, code, line, stderr)
		}
		if readFile(t, "winch.yaml") != yaml {
			t.Errorf("encrypt without a path wrote winch.yaml")
		}
		for _, key := range []string{alice, bob} {
			t.Setenv("WINCH_AGE_KEY", key)
			for _, stdin := range []string{line, "  " + strings.TrimSpace(line), strings.Replace(line, " ", "\n", 1)} {
				code, got, stderr := runIn(t, stdin, "secret", "decrypt")
				if code != 0 || stderr != "" || got != want {
					t.Errorf("%q: decrypt: got %d %q\n%s", in, code, got, stderr)
				}
			}
		}
	}
}

// Secrets: with a path, encrypt replaces the value there, or adds the
// last key. The path goes through an !include, and the output names the
// file. The file keeps its comments and layout. winch secret decrypt
// prints the plaintext of the secret at the path.
func TestSecretEncryptPath(t *testing.T) {
	alice, bob := secretProject(t, map[string]string{"pw": "old pw", "api": "old api", "deepgram": "old deepgram"})
	yaml, common := readFile(t, "winch.yaml"), readFile(t, "../common.yaml")
	if got := decrypted(t, alice, "vars.envfiles.conva.DEEPGRAM_API_KEY"); got != "old deepgram" {
		t.Errorf("got %q", got)
	}

	code, stdout, stderr := runIn(t, "new deepgram\n", "secret", "encrypt", "vars.envfiles.conva.DEEPGRAM_API_KEY")
	if code != 0 || stderr != "" || stdout != "replaced vars.envfiles.conva.DEEPGRAM_API_KEY in ../common.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := readFile(t, "../common.yaml"); got == common || layout(got) != layout(common) || readFile(t, "winch.yaml") != yaml {
		t.Errorf("../common.yaml:\n%s", got)
	}
	for _, key := range []string{alice, bob} {
		if got := decrypted(t, key, "vars.envfiles.conva.DEEPGRAM_API_KEY"); got != "new deepgram" {
			t.Errorf("got %q", got)
		}
	}

	code, stdout, stderr = runIn(t, "new pw", "secret", "encrypt", `hosts["db1.shop.com"].vars.pw`)
	if code != 0 || stderr != "" || stdout != "replaced hosts[\"db1.shop.com\"].vars.pw in winch.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = runIn(t, "new token", "secret", "encrypt", `hosts["db1.shop.com"].vars.token`)
	if code != 0 || stderr != "" || stdout != "added hosts[\"db1.shop.com\"].vars.token to winch.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	got := readFile(t, "winch.yaml")
	want := strings.Replace(layout(yaml), "!secret X # the database\n", "!secret X # the database\n      token: !secret X\n", 1)
	if layout(got) != want {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", layout(got), want)
	}
	if a, b := decrypted(t, bob, `hosts["db1.shop.com"].vars.pw`), decrypted(t, bob, `hosts["db1.shop.com"].vars.token`); a != "new pw" || b != "new token" {
		t.Errorf("got %q, %q", a, b)
	}
}

// Secrets: the errors of a path. Each one changes nothing and shows no
// secret.
func TestSecretPathErrors(t *testing.T) {
	alice, bob := secretProject(t, map[string]string{"pw": canary, "api": canary, "deepgram": canary})
	yaml, common := readFile(t, "winch.yaml"), readFile(t, "../common.yaml")
	for _, tt := range []struct {
		args   []string
		code   int
		stderr string
	}{
		{[]string{"encrypt", "vars.api.key"}, exitUsage, "winch.yaml:14:10: vars.api is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"generate", "vars.api.key"}, exitUsage, "winch.yaml:14:10: vars.api is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"decrypt", "vars.api.key"}, exitUsage, "winch.yaml:14:10: vars.api is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"encrypt", "vars.envfiles.prod.KEY"}, exitUsage, "../common.yaml:3:3: vars.envfiles has no key prod. Only the last key of a path is created, so add prod to vars.envfiles first."},
		{[]string{"encrypt", "vars.envfiles"}, exitUsage, "../common.yaml:3:3: vars.envfiles is a map. Give the path to one value in it."},
		{[]string{"decrypt", "vars.domain"}, exitUsage, "winch.yaml:13:13: vars.domain is not a !secret"},
		{[]string{"decrypt", "vars.none"}, exitUsage, "winch.yaml:13:5: vars has no key none"},
		{[]string{"decrypt", `hosts["db2.shop.com"].vars.pw`}, exitUsage, "winch.yaml:7:3: hosts has no key db2.shop.com"},
	} {
		code, stdout, stderr := runIn(t, canary+"\n", append([]string{"secret"}, tt.args...)...)
		if code != tt.code || stdout != "" || stderr != tt.stderr+"\n" {
			t.Errorf("%v: got %d\n%s\n%s", tt.args, code, stdout, stderr)
		}
	}

	// bob is in recipients, but the secrets are not encrypted for him yet.
	t.Setenv("WINCH_AGE_KEY", bob)
	const cannot = "your age key cannot decrypt the secrets of this project. Ask another recipient to run winch secret rekey.\n"
	code, stdout, stderr := run(t, "secret", "decrypt", "vars.envfiles.conva.DEEPGRAM_API_KEY")
	if code != exitFailed || stdout != "" || stderr != "winch secret decrypt: "+cannot {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = run(t, "secret", "rekey")
	if code != exitFailed || stdout != "" || stderr != "winch secret rekey: "+cannot {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}

	t.Setenv("HOME", t.TempDir())
	t.Setenv("WINCH_AGE_KEY", "")
	const noKey = "there is no age key at ~/.config/winch/age.key. Run winch secret init, or set WINCH_AGE_KEY to your key file.\n"
	for _, args := range [][]string{{"decrypt", "vars.envfiles.conva.DEEPGRAM_API_KEY"}, {"decrypt"}, {"rekey"}} {
		code, stdout, stderr := runIn(t, "!secret YWdl\n", append([]string{"secret"}, args...)...)
		if code != exitFailed || stdout != "" || stderr != "winch secret "+args[0]+": "+noKey {
			t.Errorf("%v: got %d\n%s\n%s", args, code, stdout, stderr)
		}
	}

	t.Setenv("WINCH_AGE_KEY", alice)
	const noLine = "winch secret decrypt: expected a !secret line on stdin. Give a path, or pipe in a line that starts with !secret.\n"
	const noValue = "winch secret decrypt: this !secret is not an encrypted value. Create one with winch secret encrypt.\n"
	for _, tt := range []struct {
		in     string
		code   int
		stderr string
	}{
		{"", exitUsage, noLine},
		{canary + "\n", exitUsage, noLine},
		{"!secretYWdl", exitUsage, noLine},
		{"pw: !secret YWdl\n", exitUsage, noLine},
		{"!secret " + canary, exitFailed, noValue},
		{"!secret YWdl\n!secret ", exitFailed, noValue},
	} {
		code, stdout, stderr := runIn(t, tt.in, "secret", "decrypt")
		if code != tt.code || stdout != "" || stderr != tt.stderr {
			t.Errorf("%q: got %d\n%s\n%s", tt.in, code, stdout, stderr)
		}
	}
	if readFile(t, "winch.yaml") != yaml || readFile(t, "../common.yaml") != common {
		t.Errorf("an error changed a file")
	}
}

// Secrets: encrypt and generate need the public keys of recipients.
func TestSecretRecipientsErrors(t *testing.T) {
	_, public := newKeyOf(t, false)
	const classic = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	for _, tt := range []struct {
		yaml, want string
	}{
		{"name: a\nvars:\n  pw: x\n", "the project has no recipients. Run winch secret init."},
		{"name: a\nrecipients: []\nvars:\n  pw: x\n", "the project has no recipients. Run winch secret init."},
		{"name: a\nrecipients: [alice]\nvars:\n  pw: x\n", "recipients: \"alice\" is not an age public key"},
		{"name: a\nrecipients: [" + public + ", " + classic + "]\nvars:\n  pw: x\n",
			"recipients mixes post-quantum public keys (age1pq1...) with other public keys. A value cannot be encrypted for both, so keep one kind."},
	} {
		inProject(t, map[string]string{"winch.yaml": tt.yaml})
		for _, args := range [][]string{{"encrypt"}, {"encrypt", "vars.pw"}, {"generate"}, {"generate", "vars.pw"}} {
			code, stdout, stderr := runIn(t, canary, append([]string{"secret"}, args...)...)
			if code != exitUsage || stdout != "" || stderr != "winch secret "+args[0]+": "+tt.want+"\n" || readFile(t, "winch.yaml") != tt.yaml {
				t.Errorf("%v: got %d\n%s\n%s", args, code, stdout, stderr)
			}
		}
	}
	inProject(t, map[string]string{"winch.yaml": "name: a\nrecipients: alice\n"})
	code, _, stderr := runIn(t, canary, "secret", "encrypt")
	if code != exitUsage || stderr != "winch.yaml:2:13: recipients is not a list\n" {
		t.Errorf("got %d\n%s", code, stderr)
	}
	inProject(t, map[string]string{"other.yaml": ""})
	for _, args := range [][]string{{"encrypt"}, {"encrypt", "vars.pw"}, {"generate"}, {"decrypt", "vars.pw"}, {"rekey"}, {"init"}} {
		code, stdout, stderr := runIn(t, canary, append([]string{"secret"}, args...)...)
		if code != exitUsage || stdout != "" || stderr != "winch secret "+args[0]+": winch.yaml not found in the current directory\n" {
			t.Errorf("%v: got %d\n%s\n%s", args, code, stdout, stderr)
		}
	}
}

// Secrets: winch secret generate encrypts a random password without
// printing it.
func TestSecretGenerate(t *testing.T) {
	alice, bob := secretProject(t, map[string]string{"pw": "old"})
	var seen []string
	for range 2 {
		code, line, stderr := run(t, "secret", "generate")
		if code != 0 || stderr != "" || !strings.HasPrefix(line, "!secret ") {
			t.Fatalf("got %d\n%s\n%s", code, line, stderr)
		}
		_, password, _ := runIn(t, line, "secret", "decrypt")
		if len(password) < 20 || strings.ContainsAny(password, " \n") || strings.Contains(line, password) {
			t.Errorf("a password of %d characters", len(password))
		}
		seen = append(seen, password)
	}
	if seen[0] == seen[1] {
		t.Errorf("two runs made the same password")
	}

	yaml := readFile(t, "winch.yaml")
	code, stdout, stderr := run(t, "secret", "generate", `hosts["db1.shop.com"].vars.pw`)
	if code != 0 || stderr != "" || stdout != "replaced hosts[\"db1.shop.com\"].vars.pw in winch.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = run(t, "secret", "generate", "vars.session_key")
	if code != 0 || stderr != "" || stdout != "added vars.session_key to winch.yaml\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	got := readFile(t, "winch.yaml")
	if want := layout(yaml) + "    session_key: !secret X\n"; layout(got) != want {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", layout(got), want)
	}
	for _, key := range []string{alice, bob} {
		pw, session := decrypted(t, key, `hosts["db1.shop.com"].vars.pw`), decrypted(t, key, "vars.session_key")
		if len(pw) < 20 || len(session) < 20 || pw == session || strings.Contains(got, pw) {
			t.Errorf("passwords of %d and %d characters", len(pw), len(session))
		}
	}
}

// Secrets: winch secret rekey encrypts every secret in every file of the
// project again, for the current recipients. Each file keeps its
// comments and layout.
func TestSecretRekey(t *testing.T) {
	plain := map[string]string{"pw": "the pw", "api": "the api\nkey\n", "deepgram": "the deepgram"}
	alice, bob := secretProject(t, plain)
	paths := map[string]string{"pw": `hosts["db1.shop.com"].vars.pw`, "deepgram": "vars.envfiles.conva.DEEPGRAM_API_KEY"}
	yaml, common := readFile(t, "winch.yaml"), readFile(t, "../common.yaml")

	code, stdout, stderr := run(t, "secret", "rekey")
	if code != 0 || stderr != "" || stdout != "re-encrypted 2 secrets in winch.yaml\nre-encrypted 1 secret in ../common.yaml\n" {
		t.Fatalf("got %d\n%s\n%s", code, stdout, stderr)
	}
	newYAML, newCommon := readFile(t, "winch.yaml"), readFile(t, "../common.yaml")
	if layout(newYAML) != layout(yaml) || layout(newCommon) != layout(common) {
		t.Errorf("the layout changed:\n%s\n%s", newYAML, newCommon)
	}
	old := secretRe.FindAllString(yaml+common, -1)
	for i, s := range secretRe.FindAllString(newYAML+newCommon, -1) {
		if s == old[i] {
			t.Errorf("secret %d is the same text", i)
		}
	}
	for _, key := range []string{alice, bob} {
		for name, path := range paths {
			if got := decrypted(t, key, path); got != plain[name] {
				t.Errorf("%s: got %q", path, got)
			}
		}
	}
	// The secret in the flow map has no path, so the test reads it from
	// the file.
	api := strings.TrimSuffix(secretRe.FindAllString(newYAML, -1)[1], "}")
	if code, got, _ := runIn(t, api, "secret", "decrypt"); code != 0 || got != plain["api"] {
		t.Errorf("api: got %d %q", code, got)
	}

	// Without bob in recipients, a rekey takes the secrets from him.
	withoutBob := regexp.MustCompile(`(?m)^  - age1[a-z0-9]+\n`).ReplaceAllString(newYAML, "")
	if withoutBob == newYAML {
		t.Fatal("bob is not in the file")
	}
	if err := os.WriteFile("winch.yaml", []byte(withoutBob), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("WINCH_AGE_KEY", alice)
	if code, _, stderr := run(t, "secret", "rekey"); code != 0 {
		t.Fatalf("got %d\n%s", code, stderr)
	}
	t.Setenv("WINCH_AGE_KEY", bob)
	for _, path := range paths {
		if code, stdout, _ := run(t, "secret", "decrypt", path); code != exitFailed || stdout != "" {
			t.Errorf("%s: bob still reads it", path)
		}
	}
}

// Secrets: a rekey that cannot read one secret writes no file. A project
// without secrets has nothing to do.
func TestSecretRekeyWritesAllOrNothing(t *testing.T) {
	_, _ = secretProject(t, map[string]string{"pw": canary, "api": canary, "deepgram": canary})
	// The secret of the second file is damaged.
	common := readFile(t, "../common.yaml")
	at := strings.Index(common, "!secret ") + 60
	damaged := common[:at] + "AAAA" + common[at+4:]
	if err := os.WriteFile("../common.yaml", []byte(damaged), 0o644); err != nil {
		t.Fatal(err)
	}
	yaml := readFile(t, "winch.yaml")
	code, stdout, stderr := run(t, "secret", "rekey")
	if code != exitUsage || stdout != "" || !strings.HasPrefix(stderr, "../common.yaml:5:23: ") {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if readFile(t, "winch.yaml") != yaml || readFile(t, "../common.yaml") != damaged {
		t.Errorf("a failed rekey wrote a file")
	}
}

// syncBuffer is a buffer that the test reads while winch writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// encryptAtTerminal runs winch secret encrypt with a terminal as stdin,
// and types each answer when its prompt shows. It returns what the
// terminal showed.
func encryptAtTerminal(t *testing.T, answers []string, args ...string) (code int, stdout, stderr, shown string) {
	t.Helper()
	master, tty := openPTY(t)
	var screen syncBuffer
	read := make(chan struct{})
	go func() {
		_, _ = io.Copy(&screen, master)
		close(read)
	}()
	var out bytes.Buffer
	errOut := &promptWriter{prompts: make(chan string, 8)}
	done := make(chan int)
	go func() {
		done <- Run(t.Context(), append([]string{"secret", "encrypt"}, args...), tty, &out, errOut, "v0.6.0", nil)
	}()
	for _, a := range answers {
		select {
		case <-errOut.prompts:
		case code = <-done:
			t.Fatalf("winch ended before the prompt: exit %d\n%s", code, errOut.String())
		}
		waitEchoOff(t, master)
		if _, err := master.WriteString(a); err != nil {
			t.Fatal(err)
		}
	}
	code = <-done
	tty.Close()
	master.Close()
	<-read
	return code, out.String(), errOut.String(), screen.String()
}

// waitEchoOff waits until winch has turned off the echo of the terminal.
// winch prints the prompt first.
func waitEchoOff(t *testing.T, master *os.File) {
	t.Helper()
	for start := time.Now(); !echoOff(master); time.Sleep(time.Millisecond) {
		if time.Since(start) > 10*time.Second {
			t.Fatal("the terminal still shows input")
		}
	}
}

// promptWriter tells the test when winch has printed a prompt.
type promptWriter struct {
	syncBuffer
	prompts chan string
}

func (w *promptWriter) Write(p []byte) (int, error) {
	n, err := w.syncBuffer.Write(p)
	if bytes.HasSuffix(p, []byte(": ")) {
		w.prompts <- string(p)
	}
	return n, err
}

// Secrets: at a terminal, encrypt asks twice without showing the input,
// and fails when the answers differ.
func TestSecretEncryptAtTerminal(t *testing.T) {
	alice, _ := secretProject(t, map[string]string{"pw": "old"})
	const path = `hosts["db1.shop.com"].vars.pw`

	code, stdout, stderr, shown := encryptAtTerminal(t, []string{"typed Value_1\n", "typed Value_1\n"}, path)
	if code != 0 || stdout != "replaced "+path+" in winch.yaml\n" || stderr != "Value: \nConfirm value: \n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if strings.Contains(shown, "typed") {
		t.Errorf("the terminal showed the input: %q", shown)
	}
	if got := decrypted(t, alice, path); got != "typed Value_1" {
		t.Errorf("got %q", got)
	}

	yaml := readFile(t, "winch.yaml")
	code, stdout, stderr, shown = encryptAtTerminal(t, []string{canary + "\n", canary + "x\n"}, path)
	if code != exitFailed || stdout != "" || stderr != "Value: \nConfirm value: \nwinch secret encrypt: the values do not match\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if strings.Contains(shown, canary) || readFile(t, "winch.yaml") != yaml {
		t.Errorf("the terminal showed the input, or the file changed: %q", shown)
	}

	// Ctrl-C at a prompt ends winch, and the terminal shows input again.
	ctx, cancel := context.WithCancel(t.Context())
	master, tty := openPTY(t)
	errOut := &promptWriter{prompts: make(chan string, 8)}
	done := make(chan int)
	go func() { done <- Run(ctx, []string{"secret", "encrypt"}, tty, io.Discard, errOut, "v0.6.0", nil) }()
	<-errOut.prompts
	waitEchoOff(t, master)
	cancel()
	if code := <-done; code != exitFailed || errOut.String() != "Value: \nwinch secret encrypt: interrupted\n" {
		t.Errorf("got %d\n%s", code, errOut.String())
	}
	if _, err := master.WriteString("echo\n"); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	if n, _ := master.Read(buf); !strings.HasPrefix(string(buf[:n]), "echo") {
		t.Errorf("the terminal does not show input after Ctrl-C: %q", buf[:n])
	}
}

// pluginKey builds the age plugin of the tests and puts it in PATH. It
// returns a key file of the plugin, and its public key.
func pluginKey(t *testing.T) (keyFile, public string) {
	t.Helper()
	dir := t.TempDir()
	build := exec.Command("go", "build", "-o", filepath.Join(dir, "age-plugin-test"), "./testdata/age-plugin-test")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build the plugin: %v\n%s", err, out)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	id, err := age.GenerateX25519Identity() //nolint:staticcheck // the test plugin wraps an X25519 key
	if err != nil {
		t.Fatal(err)
	}
	keyFile = filepath.Join(dir, "age.key")
	if err := os.WriteFile(keyFile, []byte(plugin.EncodeIdentity("test", []byte(id.String()))+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return keyFile, plugin.EncodeRecipient("test", []byte(id.Recipient().String()))
}

// Secrets: any age key works, including a key of an age plugin. The
// plugin shows its messages on stderr.
func TestSecretPluginKey(t *testing.T) {
	keyFile, public := pluginKey(t)
	t.Setenv("WINCH_AGE_KEY", keyFile)
	inProject(t, map[string]string{
		"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + public + "]\nvars:\n  pw: x\n  other: y # a comment\n" +
			"steps:\n  - cmd: {command: !tpl 'echo {{ vars.pw }} {{ vars.other }}'}\n",
	})
	for _, path := range []string{"vars.pw", "vars.other"} {
		if code, _, stderr := runIn(t, "for the plugin", "secret", "encrypt", path); code != 0 || stderr != "" {
			t.Fatalf("encrypt: got %d\n%s", code, stderr)
		}
	}
	code, stdout, stderr := run(t, "secret", "decrypt", "vars.pw")
	if code != 0 || stdout != "for the plugin" || stderr != "test plugin: touch the key\n" {
		t.Errorf("decrypt: got %d\n%s\n%s", code, stdout, stderr)
	}
	yaml := readFile(t, "winch.yaml")
	code, stdout, stderr = run(t, "secret", "rekey")
	if code != 0 || stdout != "re-encrypted 2 secrets in winch.yaml\n" || stderr != strings.Repeat("test plugin: touch the key\n", 2) {
		t.Errorf("rekey: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := readFile(t, "winch.yaml"); got == yaml || layout(got) != layout(yaml) {
		t.Errorf("winch.yaml:\n%s", got)
	}
	if code, stdout, _ := run(t, "secret", "decrypt", "vars.other"); code != 0 || stdout != "for the plugin" {
		t.Errorf("decrypt after the rekey: got %d", code)
	}

	// plan reads the secrets with the key of the plugin too.
	code, _, stderr = run(t, "plan")
	if code != exitFailed || !strings.HasSuffix(stderr, "winch plan: this winch was built with go install and cannot connect to hosts. "+
		"Install winch with: curl -fsSL https://winchstack.app/install.sh | sh\n") {
		t.Errorf("plan: got %d\n%s", code, stderr)
	}

	// init cannot know the public key of such a key.
	yaml = readFile(t, "winch.yaml")
	code, stdout, stderr = run(t, "secret", "init")
	if code != exitFailed || stdout != "using the existing age key "+keyFile+"\n" || readFile(t, "winch.yaml") != yaml ||
		stderr != "winch secret init: cannot read the public key of an age plugin key. Add the public key to recipients in winch.yaml by hand.\n" {
		t.Errorf("init: got %d\n%s\n%s", code, stdout, stderr)
	}

	// Without the plugin in PATH, the error names it.
	t.Setenv("PATH", t.TempDir())
	code, stdout, stderr = run(t, "secret", "decrypt", "vars.pw")
	if code != exitFailed || stdout != "" || stderr != "winch.yaml:5:7: !secret: your age key requires age-plugin-test, which was not found in PATH\n" {
		t.Errorf("decrypt without the plugin: got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets: winch reads only the files on the path. A file with an error
// that the path does not pass stops validate and rekey, but not encrypt
// and decrypt.
func TestSecretReadsOnlyThePath(t *testing.T) {
	key, public := newKey(t)
	t.Setenv("WINCH_AGE_KEY", key)
	inProject(t, map[string]string{
		"winch.yaml": "name: a\nrecipients: [" + public + "]\nvars: !include vars.yaml\nsteps: !include steps.yaml\n",
		"vars.yaml":  "pw: old\n",
		"steps.yaml": "- cmd: [\n",
	})
	if code, _, _ := run(t, "validate"); code != exitUsage {
		t.Errorf("validate: got %d", code)
	}
	code, stdout, stderr := runIn(t, "new", "secret", "encrypt", "vars.pw")
	if code != 0 || stdout != "replaced vars.pw in vars.yaml\n" || stderr != "" {
		t.Errorf("encrypt: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := decrypted(t, key, "vars.pw"); got != "new" {
		t.Errorf("got %q", got)
	}
	code, stdout, stderr = run(t, "secret", "rekey")
	if code != exitUsage || stdout != "" || !strings.HasPrefix(stderr, "steps.yaml:2:1: ") {
		t.Errorf("rekey: got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets: init makes an X25519 key, or a post-quantum key when
// recipients has post-quantum public keys. After a rekey, the new member
// reads the secrets. A key that exists and is of the other kind is not
// added.
func TestSecretInitFitsRecipients(t *testing.T) {
	for _, classic := range []bool{true, false} {
		oldKey, oldPublic := newKeyOf(t, classic)
		inProject(t, map[string]string{"winch.yaml": "name: a\nrecipients:\n  - " + oldPublic + "\nvars:\n  pw: x\n"})
		t.Setenv("WINCH_AGE_KEY", oldKey)
		if code, _, stderr := runIn(t, "the value", "secret", "encrypt", "vars.pw"); code != 0 {
			t.Fatalf("encrypt: %s", stderr)
		}

		memberKey := filepath.Join(t.TempDir(), "new.key")
		t.Setenv("WINCH_AGE_KEY", memberKey)
		code, stdout, stderr := run(t, "secret", "init")
		if code != 0 || stderr != "" || stdout != "generated the age key "+memberKey+"\nadded your public key to recipients in winch.yaml\n"+
			"ask another recipient to run winch secret rekey, so that your key can decrypt the existing secrets\n" {
			t.Fatalf("init: %d\n%s\n%s", code, stdout, stderr)
		}
		if got := strings.Contains(readFile(t, memberKey), "\nAGE-SECRET-KEY-PQ-"); got == classic {
			t.Errorf("classic %v: the new key is of the other kind", classic)
		}
		t.Setenv("WINCH_AGE_KEY", oldKey)
		if code, _, stderr := run(t, "secret", "rekey"); code != 0 {
			t.Fatalf("rekey after init: %s", stderr)
		}
		if got := decrypted(t, memberKey, "vars.pw"); got != "the value" {
			t.Errorf("the new member reads %q", got)
		}

		other, _ := newKeyOf(t, !classic)
		before := readFile(t, "winch.yaml")
		t.Setenv("WINCH_AGE_KEY", other)
		code, stdout, stderr = run(t, "secret", "init")
		if code != exitUsage || stdout != "using the existing age key "+other+"\n" || readFile(t, "winch.yaml") != before ||
			stderr != "winch secret init: recipients mixes post-quantum public keys (age1pq1...) with other public keys. A value cannot be encrypted for both, so keep one kind.\n" {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
	}
}

// Secrets: a project whose recipients have public keys of both kinds
// fails at load.
func TestValidateMixedRecipients(t *testing.T) {
	_, classic := newKeyOf(t, true)
	_, pq := newKeyOf(t, false)
	inProject(t, map[string]string{"winch.yaml": "name: a\nrecipients:\n  - " + classic + "\n  - " + pq + "\n"})
	code, stdout, stderr := run(t, "validate")
	if code != exitUsage || stdout != "" || stderr != "winch.yaml:4:5: recipients mixes post-quantum public keys (age1pq1...) with other public keys. A value cannot be encrypted for both, so keep one kind.\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets: an empty value is an error, and nothing is written.
func TestSecretEncryptEmpty(t *testing.T) {
	secretProject(t, map[string]string{"pw": "old"})
	before := readFile(t, "winch.yaml")
	for _, in := range []string{"", "\n", "\r\n"} {
		for _, args := range [][]string{{"secret", "encrypt"}, {"secret", "encrypt", `hosts["db1.shop.com"].vars.pw`}} {
			code, stdout, stderr := runIn(t, in, args...)
			if code != exitFailed || stdout != "" || stderr != "winch secret encrypt: the value is empty\n" || readFile(t, "winch.yaml") != before {
				t.Errorf("%q: got %d\n%s\n%s", in, code, stdout, stderr)
			}
		}
	}
	code, stdout, stderr, _ := encryptAtTerminal(t, []string{"\n", "\n"}, "vars.new")
	if code != exitFailed || stdout != "" || !strings.HasSuffix(stderr, "winch secret encrypt: the value is empty\n") {
		t.Errorf("at a terminal: got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets: rekey in a project without secrets says so.
func TestSecretRekeyNoSecrets(t *testing.T) {
	key, public := newKey(t)
	t.Setenv("WINCH_AGE_KEY", key)
	inProject(t, map[string]string{"winch.yaml": "name: a\nrecipients: [" + public + "]\n"})
	code, stdout, stderr := run(t, "secret", "rekey")
	if code != 0 || stdout != "the project has no secrets\n" || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Commands: a secret that the age key cannot decrypt has the same exit
// code in winch secret decrypt and in winch plan.
func TestSecretDecryptExitCode(t *testing.T) {
	key, public := newKey(t)
	t.Setenv("WINCH_AGE_KEY", key)
	to, err := project.ParseRecipients([]string{public}, nil)
	if err != nil {
		t.Fatal(err)
	}
	file, err := project.Encrypt("the value", to)
	if err != nil {
		t.Fatal(err)
	}
	data, _ := base64.StdEncoding.DecodeString(file)
	broken := base64.StdEncoding.EncodeToString(data[:len(data)-4])
	inProject(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nrecipients: [" + public + "]\nvars:\n  pw: !secret " + broken + "\n" +
		"steps:\n  - cmd: {command: !tpl 'echo {{ vars.pw }}'}\n"})
	code, stdout, stderr := run(t, "secret", "decrypt", "vars.pw")
	if code != exitFailed || stdout != "" || !strings.HasPrefix(stderr, "winch.yaml:5:7: !secret: ") {
		t.Errorf("decrypt: got %d\n%s\n%s", code, stdout, stderr)
	}
	planCode, _, planErr := run(t, "plan")
	if planCode != code || planErr != stderr {
		t.Errorf("plan: got %d\n%s", planCode, planErr)
	}
	code, _, stderr = run(t, "secret", "rekey")
	if code != exitFailed || !strings.HasPrefix(stderr, "winch.yaml:5:7: !secret: ") {
		t.Errorf("rekey: got %d\n%s", code, stderr)
	}
}

// Secrets: the first secret of a vars without a value, and the errors
// that show what to type.
func TestSecretFirstOfAPlace(t *testing.T) {
	key, public := newKey(t)
	t.Setenv("WINCH_AGE_KEY", key)
	head := "name: a\nrecipients: [" + public + "]\n"
	inProject(t, map[string]string{"winch.yaml": head + "hosts:\n  db1.shop.com:\n    vars: {} # none yet\n  web1:\nvars: # shared\n"})
	for path, want := range map[string]string{
		"vars.db_password":                 "added vars.db_password to winch.yaml\n",
		`hosts["db1.shop.com"].vars.token`: "added hosts[\"db1.shop.com\"].vars.token to winch.yaml\n",
	} {
		code, stdout, stderr := run(t, "secret", "generate", path)
		if code != 0 || stdout != want || stderr != "" {
			t.Errorf("%s: got %d\n%s\n%s", path, code, stdout, stderr)
		}
	}
	want := head + "hosts:\n  db1.shop.com:\n    vars: # none yet\n      token: !secret X\n  web1:\nvars: # shared\n  db_password: !secret X\n"
	if got := layout(readFile(t, "winch.yaml")); got != want {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", got, want)
	}
	if got := decrypted(t, key, "vars.db_password"); len(got) != 26 {
		t.Errorf("the password has %d characters", len(got))
	}
	for path, want := range map[string]string{
		"hosts.web1.vars.x":         "winch.yaml:7:3: hosts.web1 has no key vars. Only the last key of a path is created, so add vars to hosts.web1 first.\n",
		"hosts.db1.shop.com.vars.x": "winch.yaml:4:3: hosts has the key db1.shop.com. Did you mean 'hosts[\"db1.shop.com\"].vars.x'?\n",
	} {
		code, stdout, stderr := run(t, "secret", "generate", path)
		if code != exitUsage || stdout != "" || stderr != want {
			t.Errorf("%s: got %d\n%s\n%s", path, code, stdout, stderr)
		}
	}
}

// Ctrl-C ends a command that waits for stdin at a terminal. No section
// of the spec says this for a secret command.
func TestSecretDecryptInterrupted(t *testing.T) {
	key, _ := newKey(t)
	t.Setenv("WINCH_AGE_KEY", key)
	_, tty := openPTY(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var errOut bytes.Buffer
	code := Run(ctx, []string{"secret", "decrypt"}, tty, io.Discard, &errOut, "v0.6.0", nil)
	if code != exitFailed || errOut.String() != "winch secret decrypt: interrupted\n" {
		t.Errorf("got %d\n%s", code, errOut.String())
	}
}

// Secrets: encrypt does not ask for a value that it cannot write.
func TestSecretEncryptChecksThePathFirst(t *testing.T) {
	secretProject(t, map[string]string{"pw": "old"})
	code, stdout, stderr, _ := encryptAtTerminal(t, nil, "vars.envfiles")
	if code != exitUsage || stdout != "" || stderr != "../common.yaml:3:3: vars.envfiles is a map. Give the path to one value in it.\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}
