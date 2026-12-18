package secret

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

func newIdentity(t *testing.T) *age.X25519Identity {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// spec: Variables/Secrets
func TestRoundTrip(t *testing.T) {
	id := newIdentity(t)
	rec, err := ParseRecipients([]string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	for _, plain := range []string{"hunter2", "line one\nline two\n", "\x00\xff binary"} {
		text, err := Encrypt(plain, rec)
		if err != nil {
			t.Fatal(err)
		}
		if strings.ContainsAny(text, "\n \t") {
			t.Errorf("ciphertext %q is not one line", text)
		}
		if _, err := base64.StdEncoding.DecodeString(text); err != nil {
			t.Errorf("ciphertext is not base64: %v", err)
		}
		if err := CheckForm(text); err != nil {
			t.Errorf("CheckForm: %v", err)
		}
		got, err := Decrypt(text, []age.Identity{id})
		if err != nil {
			t.Fatal(err)
		}
		if got != plain {
			t.Errorf("Decrypt = %q, want %q", got, plain)
		}
	}
}

// spec: Variables/Secrets
func TestDecryptWrongIdentity(t *testing.T) {
	rec, err := ParseRecipients([]string{newIdentity(t).Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	text, err := Encrypt("hunter2", rec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = Decrypt(text, []age.Identity{newIdentity(t)})
	if err == nil || !errors.Is(err, ErrNotRecipient) {
		t.Errorf("Decrypt with another identity: %v", err)
	}
}

// spec: Variables/Secrets; CLI/Messages
func TestDecryptCutShort(t *testing.T) {
	id := newIdentity(t)
	rec, err := ParseRecipients([]string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	text, err := Encrypt("hunter2", rec)
	if err != nil {
		t.Fatal(err)
	}
	data, err := base64.StdEncoding.DecodeString(text)
	if err != nil {
		t.Fatal(err)
	}
	short := base64.StdEncoding.EncodeToString(data[:40])
	want := "the value is not a whole age file; encrypt the value again with winch secret encrypt"
	if _, err := Decrypt(short, []age.Identity{id}); err == nil || err.Error() != want {
		t.Errorf("Decrypt = %v, want %q", err, want)
	}
	if _, err := Stanzas(short); err == nil || err.Error() != want {
		t.Errorf("Stanzas = %v, want %q", err, want)
	}
}

// spec: Variables/Secrets
func TestRecipients(t *testing.T) {
	two := []string{newIdentity(t).Recipient().String(), newIdentity(t).Recipient().String()}
	rec, err := ParseRecipients(two)
	if err != nil || len(rec) != 2 {
		t.Fatalf("ParseRecipients(two) = %d, %v", len(rec), err)
	}
	// winch doc secrets states these lengths.
	one, err1 := Encrypt("hunter2", rec[:1])
	both, err2 := Encrypt("hunter2", rec)
	if err1 != nil || err2 != nil || len(two[0]) != 62 || len(both)-len(one) != 132 {
		t.Errorf("a public key has %d characters, and a recipient adds %d; want 62 and 132 (%v, %v)", len(two[0]), len(both)-len(one), err1, err2)
	}
	for _, bad := range []string{"age1nope", "", "ssh-ed25519 AAAA"} {
		if _, err := ParseRecipients([]string{bad}); err == nil {
			t.Errorf("ParseRecipients(%q): no error", bad)
		}
	}
	if _, err := Encrypt("x", nil); err == nil {
		t.Error("Encrypt without recipients: no error")
	}
}

// spec: Variables/Secrets (recipients)
func TestPostQuantumRecipients(t *testing.T) {
	var ids []age.Identity
	var pubs []string
	for range 2 {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		pubs = append(pubs, id.Recipient().String())
		if got, want := Scan([]byte("key: "+id.String()+"\n")), []Finding{{5, "an age key"}}; !slices.Equal(got, want) {
			t.Errorf("Scan of a post-quantum key = %v, want %v", got, want)
		}
	}
	if got := PublicKeys(ids); !slices.Equal(got, pubs) {
		t.Errorf("PublicKeys = %v, want %v", got, pubs)
	}
	rec, err := ParseRecipients(pubs)
	if err != nil {
		t.Fatal(err)
	}
	text, err := Encrypt("hunter2", rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		if got, err := Decrypt(text, []age.Identity{id}); err != nil || got != "hunter2" {
			t.Errorf("Decrypt = %q, %v", got, err)
		}
	}
	if n, err := Stanzas(text); err != nil || n != 2 {
		t.Errorf("Stanzas = %d, %v; want 2", n, err)
	}
	// winch doc secrets states these lengths.
	one, err := Encrypt("hunter2", rec[:1])
	if err != nil {
		t.Fatal(err)
	}
	if len(pubs[0]) != 1959 || len(text)-len(one) != 2076 {
		t.Errorf("a public key has %d characters, and a recipient adds %d; want 1959 and 2076", len(pubs[0]), len(text)-len(one))
	}
	if _, err := Decrypt(text, []age.Identity{newIdentity(t)}); !errors.Is(err, ErrNotRecipient) {
		t.Errorf("Decrypt with a classic key: %v", err)
	}

	classic := newIdentity(t).Recipient().String()
	for _, keys := range [][]string{{classic, pubs[0]}, {pubs[0], classic}, {pubs[0], pubs[1], classic}} {
		if _, err := ParseRecipients(keys); !errors.Is(err, ErrMixed) {
			t.Errorf("ParseRecipients of both kinds: %v, want %v", err, ErrMixed)
		}
	}
}

// spec: Variables/Secrets
func TestIdentityRead(t *testing.T) {
	id := newIdentity(t)
	dir := t.TempDir()
	good := filepath.Join(dir, "age.key")
	if err := os.WriteFile(good, []byte("# created: today\n# public key: x\n"+id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bad := filepath.Join(dir, "bad.key")
	if err := os.WriteFile(bad, []byte("not a key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(dir, "missing.key")
	relLink := filepath.Join(dir, "rel.key")
	if err := os.Symlink("volume/age.key", relLink); err != nil {
		t.Fatal(err)
	}
	relDir := filepath.Join(dir, "vol")
	if err := os.Symlink("unmounted", relDir); err != nil {
		t.Fatal(err)
	}
	deep := filepath.Join(relDir, "winch", "age.key")
	liveDir := filepath.Join(dir, "live")
	if err := os.Symlink(t.TempDir(), liveDir); err != nil {
		t.Fatal(err)
	}
	live := filepath.Join(liveDir, "age.key")
	tests := []struct {
		name    string
		id      Identity
		wantErr string
	}{
		{"file", Identity{Path: good}, ""},
		{"file that is not a key", Identity{Path: bad}, bad + " is not an age key file"},
		{"a directory", Identity{Path: dir}, "read the age key " + dir + ": is a directory"},
		{"missing file", Identity{Path: missing}, "no age key at " + missing + "\nset WINCH_AGE_KEY"},
		{"link with a relative missing target", Identity{Path: relLink}, "the age key " + relLink + " links to " + filepath.Join(dir, "volume", "age.key") + ", which does not exist"},
		{"key under a directory link with a relative missing target", Identity{Path: deep}, "the age key " + deep + " is in " + relDir + ", which links to " + filepath.Join(dir, "unmounted") + ", which does not exist"},
		{"missing key under a directory link to a directory", Identity{Path: live}, "no age key at " + live + "\nset WINCH_AGE_KEY"},
		{"no path", Identity{}, "no age key: the home directory is not known; set WINCH_AGE_KEY or WINCH_AGE_IDENTITY_CMD"},
		{"command", Identity{Cmd: "cat age.key", Dir: dir}, ""},
		{"failing command", Identity{Cmd: "echo locked >&2; exit 3"}, "WINCH_AGE_IDENTITY_CMD exited with status 3: echo locked >&2; exit 3: locked"},
		{"failing command without stderr", Identity{Cmd: "exit 3"}, "WINCH_AGE_IDENTITY_CMD exited with status 3: exit 3"},
		{"command that prints no key", Identity{Cmd: "echo not a key"}, "WINCH_AGE_IDENTITY_CMD printed no age key: echo not a key"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ids, err := tt.id.Read(t.Context())
			if tt.wantErr == "" {
				if err != nil || len(ids) != 1 {
					t.Errorf("Read = %d, %v; want one identity", len(ids), err)
				}
				return
			}
			if err == nil || !strings.HasPrefix(err.Error(), tt.wantErr) {
				t.Errorf("Read = %v, want an error that starts with %q", err, tt.wantErr)
			}
		})
	}
}

// spec: Variables/Secrets
func TestCheckForm(t *testing.T) {
	split := base64.StdEncoding.EncodeToString([]byte("age-encryption.org/v1\n-> X25519 abc\n"))
	split = split[:20] + "\n" + split[20:]
	for _, text := range []string{"PLACEHOLDER", "", base64.StdEncoding.EncodeToString([]byte("hello")), "YWdl LWVu", split} {
		if err := CheckForm(text); err == nil {
			t.Errorf("CheckForm(%q): no error", text)
		}
	}
}

// spec: Variables/Secrets
func TestOneLine(t *testing.T) {
	tests := []struct {
		in, want string
		err      bool
	}{
		{"hunter2\n", "hunter2", false},
		{"hunter2\r\n", "hunter2", false},
		{"hunter2", "hunter2", false},
		{"hunter2\n\n", "hunter2\n\n", false},
		{"a\nb\n", "a\nb\n", false},
		{"-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n", "-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----\n", false},
		{"", "", true},
		{"\n", "", true},
	}
	for _, tt := range tests {
		got, err := OneLine(tt.in)
		if (err != nil) != tt.err || got != tt.want {
			t.Errorf("OneLine(%q) = %q, %v; want %q, error %v", tt.in, got, err, tt.want, tt.err)
		}
	}
}

// A child of the command can keep stdout open after the end of ctx.
func TestIdentityReadCanceled(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := (Identity{Cmd: "sleep 30; true"}).Read(ctx); err == nil {
		t.Error("Read after the end of ctx: no error")
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("Read returned after %v", d)
	}
}
