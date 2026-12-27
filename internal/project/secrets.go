package project

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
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
// file at path. shown and ui are those of Identities. ReadSecrets checks
// ctx before each secret.
func (p *Project) ReadSecrets(ctx context.Context, path, shown string, ui *plugin.ClientUI) error {
	if len(p.Secrets) == 0 {
		return nil
	}
	ids, err := Identities(path, shown, ui)
	if nk, ok := errors.AsType[*NoKeyError](err); ok && !nk.Env {
		return fmt.Errorf("the project has secrets, but %w", err)
	}
	if err != nil {
		return err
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
		text, err := Decrypt(file, ids)
		if errors.Is(err, ErrCannotRead) {
			return err
		}
		if err != nil {
			return value.Errorf(v.Pos, "%v", err)
		}
		secrets[v] = eval.NewSecret(text)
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
	_, err := ParseRecipients([]string{s}, nil)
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
