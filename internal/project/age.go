package project

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"strings"

	"filippo.io/age"
	"filippo.io/age/plugin"
)

// ErrCannotRead is the error of Decrypt when no age key of the user can
// read the secret.
var ErrCannotRead = errors.New("your age key cannot decrypt the secrets of this project. " +
	"Ask another recipient to run winch secret rekey.")

// NoKeyError is the error of Identities when the file of the age key
// does not exist.
type NoKeyError struct {
	Shown string // the path as messages show it
	Env   bool   // WINCH_AGE_KEY names the file
}

func (e *NoKeyError) Error() string {
	if e.Env {
		return fmt.Sprintf("WINCH_AGE_KEY: open %s: no such file or directory", e.Shown)
	}
	return fmt.Sprintf("there is no age key at %s. Run winch secret init, or set WINCH_AGE_KEY to your key file.", e.Shown)
}

// Identities reads the age keys in the file at path. shown is the path
// as messages show it; it is path itself when WINCH_AGE_KEY names the
// file. ui prompts the user when an age plugin needs input, such as a
// touch of a YubiKey.
func Identities(path, shown string, ui *plugin.ClientUI) ([]age.Identity, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if target, lerr := os.Readlink(path); lerr == nil {
			return nil, fmt.Errorf("the age key %s is a dangling symbolic link to %s", shown, target)
		}
		return nil, &NoKeyError{Shown: shown, Env: shown == path}
	}
	if err != nil {
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err
		}
		return nil, fmt.Errorf("read %s: %w", shown, err)
	}
	var ids []age.Identity
	for i, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var id age.Identity
		if strings.HasPrefix(line, "AGE-PLUGIN-") {
			id, err = plugin.NewIdentity(line, ui)
		} else {
			var list []age.Identity
			list, err = age.ParseIdentities(strings.NewReader(line))
			if err == nil {
				id = list[0]
			}
		}
		if err != nil {
			return nil, fmt.Errorf("%s: line %d is not an age key", shown, i+1)
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("%s has no age key", shown)
	}
	return ids, nil
}

// NewKey makes an age key: a post-quantum key, or with classic an
// X25519 key, which is the kind that age-keygen makes. It returns the
// content of the key file, and the public key.
func NewKey(classic bool) (key, public string, err error) {
	if classic {
		id, err := age.GenerateX25519Identity() //nolint:staticcheck // age cannot mix this kind with post-quantum keys
		if err != nil {
			return "", "", err
		}
		key, public = id.String(), id.Recipient().String()
	} else {
		id, err := age.GenerateHybridIdentity()
		if err != nil {
			return "", "", err
		}
		key, public = id.String(), id.Recipient().String()
	}
	return "# public key: " + public + "\n" + key + "\n", public, nil
}

// PostQuantum reports whether an entry of recipients is a post-quantum
// public key.
func PostQuantum(key string) bool {
	return strings.HasPrefix(key, "age1pq1")
}

// PublicKey returns the public key of an age key. A key of an age plugin
// does not tell its public key.
func PublicKey(id age.Identity) (string, bool) {
	switch id := id.(type) {
	case *age.X25519Identity:
		return id.Recipient().String(), true
	case *age.HybridIdentity:
		return id.Recipient().String(), true
	}
	return "", false
}

var ErrMixedRecipients = errors.New("recipients mixes post-quantum public keys (age1pq1...) with other public keys. " +
	"A value cannot be encrypted for both, so keep one kind.")

// ErrNotEncrypted is the error of Decrypt for a text that is not an age
// file.
var ErrNotEncrypted = errors.New("this !secret is not an encrypted value. Create one with winch secret encrypt.")

// ParseRecipients reads the entries of recipients. It fails when they mix
// post-quantum public keys with another kind.
func ParseRecipients(keys []string, ui *plugin.ClientUI) ([]age.Recipient, error) {
	var out []age.Recipient
	var pq, other bool
	for _, key := range keys {
		var r age.Recipient
		var err error
		switch {
		case strings.ContainsAny(key, "\r\n"):
			return nil, errors.New("recipients: a public key cannot contain a newline")
		case PostQuantum(key):
			r, err = age.ParseHybridRecipient(key)
			pq = true
		default:
			r, err = age.ParseX25519Recipient(key) //nolint:staticcheck // an X25519 key is an age public key too
			if err != nil {
				r, err = plugin.NewRecipient(key, ui)
			}
			other = true
		}
		if err != nil {
			return nil, fmt.Errorf("recipients: %q is not an age public key", key)
		}
		out = append(out, r)
	}
	if pq && other {
		return nil, ErrMixedRecipients
	}
	return out, nil
}

// Encrypt returns text as the text of a !secret: an age file for the
// recipients, in base64.
func Encrypt(text string, to []age.Recipient) (string, error) {
	var b bytes.Buffer
	w, err := age.Encrypt(&b, to...)
	if err == nil {
		_, err = io.WriteString(w, text)
	}
	if err == nil {
		err = w.Close()
	}
	if ee, ok := errors.AsType[*exec.Error](err); ok && errors.Is(ee.Err, exec.ErrNotFound) {
		return "", fmt.Errorf("a public key in recipients requires %s, which was not found in PATH", ee.Name)
	}
	if err != nil {
		return "", fmt.Errorf("encrypt: %w", err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes()), nil
}

// Decrypt returns the plaintext of the text of a !secret. Its error is
// ErrCannotRead when none of the age keys can read the secret.
func Decrypt(file string, ids []age.Identity) (string, error) {
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(file), ""))
	if err == nil {
		_, err = age.ExtractHeader(bytes.NewReader(data))
	}
	if err != nil {
		return "", ErrNotEncrypted
	}
	r, err := age.Decrypt(bytes.NewReader(data), ids...)
	if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
		return "", ErrCannotRead
	}
	var text []byte
	if err == nil {
		text, err = io.ReadAll(r)
	}
	if ee, ok := errors.AsType[*exec.Error](err); ok && errors.Is(ee.Err, exec.ErrNotFound) {
		return "", fmt.Errorf("!secret: your age key requires %s, which was not found in PATH", ee.Name)
	}
	if err != nil {
		return "", fmt.Errorf("!secret: %w", err)
	}
	return string(text), nil
}
