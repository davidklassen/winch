package project

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"
)

// Secrets: a secret is a value encrypted with age for every public key
// in recipients. Each of their age keys reads it, and no other key.
func TestEncryptDecrypt(t *testing.T) {
	var ids []age.Identity
	var keys []string
	for range 2 {
		key, public, err := NewKey(false)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "age.key")
		if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
			t.Fatal(err)
		}
		list, err := Identities(path, "age.key", nil)
		if err != nil || len(list) != 1 {
			t.Fatalf("got %v, %v", list, err)
		}
		if got, ok := PublicKey(list[0]); !ok || got != public || !publicKey(public) {
			t.Errorf("public key %q, want %q", got, public)
		}
		ids = append(ids, list[0])
		keys = append(keys, public)
	}
	other, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}

	to, err := ParseRecipients(keys, nil)
	if err != nil {
		t.Fatal(err)
	}
	file, err := Encrypt(canary, to)
	if err != nil {
		t.Fatal(err)
	}
	noCanary(t, file)
	if !ageFile(file) || strings.ContainsAny(file, " \n") {
		t.Errorf("not an age file on one line: %q", file)
	}
	for _, id := range ids {
		if got, err := Decrypt(file, []age.Identity{id}); err != nil || got != canary {
			t.Errorf("got %v", err)
		}
	}
	// A secret that the file wraps over lines.
	if got, err := Decrypt(file[:20]+"\n  "+file[20:]+"\n", ids); err != nil || got != canary {
		t.Errorf("got %v", err)
	}
	_, err = Decrypt(file, []age.Identity{other})
	if !errors.Is(err, ErrCannotRead) {
		t.Errorf("got %v", err)
	}
	noCanary(t, errText(err))
	for text, want := range map[string]string{
		"not base64!": "this !secret is not an encrypted value. Create one with winch secret encrypt.",
		"aGVsbG8=":    "this !secret is not an encrypted value. Create one with winch secret encrypt.",
	} {
		if _, err := Decrypt(text, ids); errText(err) != want {
			t.Errorf("%s: got %v", text, err)
		}
	}
}

// Secrets: each entry of recipients is an age public key. age cannot
// encrypt one file for a post-quantum public key and another kind.
func TestParseRecipients(t *testing.T) {
	_, public, err := NewKey(false)
	if err != nil {
		t.Fatal(err)
	}
	const classic = "age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p"
	for _, tt := range []struct {
		keys []string
		want string
	}{
		{[]string{public}, ""},
		{[]string{classic}, ""},
		{[]string{"age1test1q2w3e4r5t6y7u8i9o0p"}, "recipients: \"age1test1q2w3e4r5t6y7u8i9o0p\" is not an age public key"},
		{[]string{public, "alice"}, "recipients: \"alice\" is not an age public key"},
		{[]string{public, classic},
			"recipients mixes post-quantum public keys (age1pq1...) with other public keys. A value cannot be encrypted for both, so keep one kind."},
	} {
		if _, err := ParseRecipients(tt.keys, nil); errText(err) != tt.want {
			t.Errorf("%v: got %v", tt.keys, err)
		}
	}
}

// Secrets: the errors of the age key file.
func TestIdentitiesErrors(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := os.Symlink("gone", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing")
	for _, tt := range []struct {
		path, shown, want string
	}{
		{missing, "~/.config/winch/age.key", "there is no age key at ~/.config/winch/age.key. Run winch secret init, or set WINCH_AGE_KEY to your key file."},
		{missing, missing, "WINCH_AGE_KEY: open " + missing + ": no such file or directory"},
		{filepath.Join(dir, "link"), "key", "the age key key is a dangling symbolic link to gone"},
		{write("empty", "# nothing\n\n"), "key", "key has no age key"},
		{write("bad", "# a key\nhello\n"), "key", "key: line 2 is not an age key"},
		{dir, "key", "read key: is a directory"},
	} {
		_, err := Identities(tt.path, tt.shown, nil)
		if errText(err) != tt.want {
			t.Errorf("%s: got %v", tt.path, err)
		}
		if _, ok := errors.AsType[*NoKeyError](err); ok != (tt.path == missing) {
			t.Errorf("%s: NoKeyError %v", tt.path, ok)
		}
	}
}
