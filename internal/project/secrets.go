package project

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"filippo.io/age"
	"filippo.io/age/plugin"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/value"
)

// AgeKey returns the path of the age key, and the path as messages show it.
// env is the value of WINCH_AGE_KEY.
func AgeKey(env, home string) (path, shown string) {
	if env != "" {
		return env, env
	}
	return filepath.Join(home, ".config", "winch", "age.key"), "~/.config/winch/age.key"
}

// ReadSecrets decrypts the secrets of the project with the age key in the
// file at path. shown is the path as messages show it; it is path itself
// when WINCH_AGE_KEY names the file. ui prompts the user when an age
// plugin needs input, such as a touch of a YubiKey. ReadSecrets checks ctx
// before each secret.
func (p *Project) ReadSecrets(ctx context.Context, path, shown string, ui *plugin.ClientUI) error {
	if len(p.Secrets) == 0 {
		return nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if target, lerr := os.Readlink(path); lerr == nil {
			return fmt.Errorf("the age key %s links to %s, which does not exist", shown, target)
		}
	}
	if errors.Is(err, fs.ErrNotExist) && shown == path {
		pe, _ := errors.AsType[*fs.PathError](err)
		return fmt.Errorf("WINCH_AGE_KEY: open %s: %w", path, pe.Err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the project has secrets, but there is no age key at %s; run winch secret init, or set WINCH_AGE_KEY to your key file", shown)
	}
	if err != nil {
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err
		}
		return fmt.Errorf("read %s: %w", shown, err)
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
			return fmt.Errorf("%s: line %d is not an age key", shown, i+1)
		}
		ids = append(ids, id)
	}
	if len(ids) == 0 {
		return fmt.Errorf("%s has no age key", shown)
	}

	secrets := map[*value.Value]eval.Secret{}
	texts := map[string]eval.Secret{} // by the age file, so that each is decrypted once
	for _, v := range p.Secrets {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := strings.Join(strings.Fields(v.Str), "")
		if text, ok := texts[file]; ok {
			secrets[v] = text
			continue
		}
		data, err := base64.StdEncoding.DecodeString(file)
		if err != nil {
			return value.Errorf(v.Pos, "this !secret is not an encrypted value; make one with winch secret encrypt")
		}
		r, err := age.Decrypt(bytes.NewReader(data), ids...)
		if _, ok := errors.AsType[*age.NoIdentityMatchError](err); ok {
			return errors.New("your age key cannot read the secrets of this project; " +
				"ask someone who can read them to run winch secret rekey")
		}
		var text []byte
		if err == nil {
			text, err = io.ReadAll(r)
		}
		if ee, ok := errors.AsType[*exec.Error](err); ok && errors.Is(ee.Err, exec.ErrNotFound) {
			return value.Errorf(v.Pos, "!secret: your age key needs %s, which is not in PATH", ee.Name)
		}
		if err != nil {
			return value.Errorf(v.Pos, "!secret: %v", err)
		}
		secrets[v] = eval.NewSecret(string(text))
		texts[file] = secrets[v]
	}
	p.secrets = secrets
	return nil
}

// Plaintexts returns the secrets that ReadSecrets decrypted. It returns
// nil before ReadSecrets.
func (p *Project) Plaintexts() []eval.Secret {
	var out []eval.Secret
	for _, v := range p.Secrets {
		if s, ok := p.secrets[v]; ok {
			out = append(out, s)
		}
	}
	return out
}

// publicKey reports whether s is an age public key or the recipient of
// an age plugin.
func publicKey(s string) bool {
	if strings.ContainsAny(s, "\r\n") {
		return false
	}
	if _, err := age.ParseHybridRecipient(s); err == nil {
		return true
	}
	if _, err := age.ParseX25519Recipient(s); err == nil { //nolint:staticcheck // an X25519 key is an age public key too
		return true
	}
	_, _, err := plugin.ParseRecipient(s)
	return err == nil
}

// ageFile reports whether text is base64 that starts with the header of
// an age file.
func ageFile(text string) bool {
	data, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(text), ""))
	if err != nil {
		return false
	}
	_, err = age.ExtractHeader(bytes.NewReader(data))
	return err == nil
}
