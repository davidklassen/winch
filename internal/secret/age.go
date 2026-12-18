// Package secret encrypts secrets with age and keeps them out of the output:
// the masks of the placeholder evaluations, the masked diff, and the text
// filter.
package secret

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
)

// ErrMixed is the error for classic and post-quantum public keys in one
// list. age refuses to encrypt for both kinds.
var ErrMixed = errors.New("a project uses classic age keys or post-quantum age keys, not both; run winch doc secrets")

func ParseRecipients(keys []string) ([]age.Recipient, error) {
	var out []age.Recipient
	var first bool
	for i, k := range keys {
		rec, err := age.ParseRecipients(strings.NewReader(k))
		if err != nil {
			return nil, fmt.Errorf("%q is not an age public key", k)
		}
		if len(rec) != 1 {
			return nil, fmt.Errorf("%q is not one age public key", k)
		}
		_, pq := rec[0].(*age.HybridRecipient)
		if i == 0 {
			first = pq
		}
		if pq != first {
			return nil, ErrMixed
		}
		out = append(out, rec...)
	}
	return out, nil
}

// Encrypt returns plain encrypted for the recipients, as base64 on one line.
func Encrypt(plain string, recipients []age.Recipient) (string, error) {
	if len(recipients) == 0 {
		return "", errors.New("no recipients")
	}
	var b bytes.Buffer
	w, err := age.Encrypt(&b, recipients...)
	if err != nil {
		return "", err
	}
	if _, err := io.WriteString(w, plain); err != nil {
		return "", err
	}
	if err := w.Close(); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

const passwordChars = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// Password returns a random password of 32 letters and digits.
func Password() string {
	var out []byte
	b := make([]byte, 1)
	for len(out) < 32 {
		rand.Read(b)
		// Without the bytes above the last full set of characters, each
		// character is equally likely.
		if int(b[0]) < 256-256%len(passwordChars) {
			out = append(out, passwordChars[int(b[0])%len(passwordChars)])
		}
	}
	return string(out)
}

// Identity is the source of the age key: the stdout of Cmd when Cmd is not
// empty, else the file Path.
type Identity struct {
	Path string
	// Cmd runs through sh -c in Dir.
	Cmd, Dir string
}

// String names the source after "the age key" in a message.
func (id Identity) String() string {
	if id.Cmd != "" {
		return "from WINCH_AGE_IDENTITY_CMD"
	}
	return id.Path
}

const noKeyHelp = "set WINCH_AGE_KEY to a key file, or WINCH_AGE_IDENTITY_CMD to a command that prints a key\n" +
	"to make a key, run winch secret init; then a member who can read the secrets runs winch secret rekey"

// Read reads the identities from the source.
func (id Identity) Read(ctx context.Context) ([]age.Identity, error) {
	var data []byte
	if id.Cmd == "" {
		if id.Path == "" {
			return nil, errors.New("no age key: the home directory is not known; set WINCH_AGE_KEY or WINCH_AGE_IDENTITY_CMD")
		}
		var err error
		data, err = os.ReadFile(id.Path)
		if errors.Is(err, fs.ErrNotExist) {
			if err := danglingLink(id.Path); err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("no age key at %s\n%s", id.Path, noKeyHelp)
		}
		if err != nil {
			if pe, ok := errors.AsType[*fs.PathError](err); ok {
				err = pe.Err
			}
			return nil, fmt.Errorf("read the age key %s: %w", id.Path, err)
		}
	} else {
		cmd := exec.CommandContext(ctx, "sh", "-c", id.Cmd)
		cmd.Dir = id.Dir
		// A child of sh can keep stdout open after ctx ends.
		cmd.WaitDelay = time.Second
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		var err error
		if data, err = cmd.Output(); err != nil {
			msg := err.Error()
			if ee, ok := errors.AsType[*exec.ExitError](err); ok && ee.Exited() {
				msg = fmt.Sprintf("exited with status %d", ee.ExitCode())
			}
			msg = fmt.Sprintf("WINCH_AGE_IDENTITY_CMD %s: %s", msg, id.Cmd)
			if out := strings.TrimSpace(stderr.String()); out != "" {
				msg += ": " + out
			}
			return nil, errors.New(msg)
		}
	}
	ids, err := age.ParseIdentities(bytes.NewReader(data))
	if err != nil {
		if id.Cmd != "" {
			return nil, fmt.Errorf("WINCH_AGE_IDENTITY_CMD printed no age key: %s", id.Cmd)
		}
		return nil, fmt.Errorf("%s is not an age key file", id.Path)
	}
	return ids, nil
}

// danglingLink returns an error when the first part of path that exists is
// a symbolic link to a missing target. The target can be on a volume that is
// not mounted.
func danglingLink(path string) error {
	p := path
	for {
		_, err := os.Lstat(p)
		if err == nil {
			break
		}
		if !errors.Is(err, fs.ErrNotExist) || filepath.Dir(p) == p {
			return nil
		}
		p = filepath.Dir(p)
	}
	target, err := os.Readlink(p)
	if err != nil {
		return nil
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(p), target)
	}
	if p == path {
		return fmt.Errorf("the age key %s links to %s, which does not exist", path, target)
	}
	return fmt.Errorf("the age key %s is in %s, which links to %s, which does not exist", path, p, target)
}

// Init returns the public key of the identity. When the source is a file and
// no file is there, it makes a new key and returns it in made; WriteKey
// writes it.
func (id Identity) Init(ctx context.Context) (key string, made *age.X25519Identity, err error) {
	if id.Cmd == "" && id.Path != "" {
		if _, err := os.Lstat(id.Path); errors.Is(err, fs.ErrNotExist) {
			if err := danglingLink(id.Path); err != nil {
				return "", nil, err
			}
			made, err := age.GenerateX25519Identity()
			if err != nil {
				return "", nil, fmt.Errorf("make the age key: %w", err)
			}
			return made.Recipient().String(), made, nil
		}
	}
	ids, err := id.Read(ctx)
	if err != nil {
		return "", nil, err
	}
	if len(ids) != 1 {
		return "", nil, fmt.Errorf("the age key %s holds %d keys; winch needs one", id, len(ids))
	}
	if keys := PublicKeys(ids); len(keys) == 1 {
		return keys[0], nil, nil
	}
	return "", nil, fmt.Errorf("the age key %s has no public key", id)
}

// PublicKeys returns the public keys of the identities that have one.
func PublicKeys(ids []age.Identity) []string {
	var out []string
	for _, id := range ids {
		switch i := id.(type) {
		case *age.X25519Identity:
			out = append(out, i.Recipient().String())
		case *age.HybridIdentity:
			out = append(out, i.Recipient().String())
		}
	}
	return out
}

// WriteKey writes k to the file Path in the format of age-keygen. It fails
// when the file exists.
func (id Identity) WriteKey(k *age.X25519Identity) error {
	if err := os.MkdirAll(filepath.Dir(id.Path), 0o700); err != nil {
		return fmt.Errorf("make the age key: %w", err)
	}
	f, err := os.OpenFile(id.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("make the age key: %w", err)
	}
	_, err = fmt.Fprintf(f, "# created: %s\n# public key: %s\n%s\n", time.Now().Format(time.RFC3339), k.Recipient(), k)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(id.Path)
		return fmt.Errorf("make the age key: %w", err)
	}
	return nil
}

const ageHeader = "age-encryption.org/v1\n"

// ErrNotRecipient is the error of Decrypt when no identity can decrypt.
var ErrNotRecipient = errors.New("the value is not encrypted for the age key")

var errBroken = errors.New("the value is not a whole age file; encrypt the value again with winch secret encrypt")

// CheckForm checks that text is base64 of an age file.
func CheckForm(text string) error {
	_, err := decode(text)
	return err
}

func decode(text string) ([]byte, error) {
	data, err := base64.StdEncoding.Strict().DecodeString(text)
	// The decoder skips line breaks; a !secret value is one line.
	if err != nil || text == "" || strings.ContainsAny(text, "\r\n") {
		return nil, errors.New("the value is not base64")
	}
	if !bytes.HasPrefix(data, []byte(ageHeader)) {
		return nil, errors.New("the value is not an age file")
	}
	return data, nil
}

// Decrypt returns the plaintext of text, base64 of an age file.
func Decrypt(text string, ids []age.Identity) (string, error) {
	data, err := decode(text)
	if err != nil {
		return "", err
	}
	r, err := age.Decrypt(bytes.NewReader(data), ids...)
	if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
		return "", ErrNotRecipient
	}
	if err != nil {
		return "", errBroken
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return "", errBroken
	}
	return string(plain), nil
}

// Stanzas returns the number of recipients that text, base64 of an age file,
// is encrypted for. It needs no identity.
func Stanzas(text string) (int, error) {
	data, err := decode(text)
	if err != nil {
		return 0, err
	}
	var c stanzaCounter
	if _, err := age.Decrypt(bytes.NewReader(data), &c); !errors.Is(err, age.ErrIncorrectIdentity) {
		return 0, errBroken
	}
	return c.n, nil
}

// stanzaCounter is an identity that counts the stanzas and unwraps none.
type stanzaCounter struct{ n int }

func (c *stanzaCounter) Unwrap(stanzas []*age.Stanza) ([]byte, error) {
	c.n = len(stanzas)
	return nil, age.ErrIncorrectIdentity
}

// OneLine returns the value for winch secret encrypt: a value with no line
// break before its end loses its trailing newline.
func OneLine(value string) (string, error) {
	v, ok := strings.CutSuffix(value, "\n")
	v = strings.TrimSuffix(v, "\r")
	if !ok || strings.Contains(v, "\n") {
		v = value
	}
	if v == "" {
		return "", errors.New("the value is empty")
	}
	return v, nil
}
