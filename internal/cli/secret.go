package cli

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"filippo.io/age"
	"filippo.io/age/plugin"
	"golang.org/x/term"

	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/value"
	"github.com/davidklassen/winch/internal/yamledit"
)

// pluginUI shows the messages of an age plugin on stderr, and asks for
// what the plugin needs, such as a PIN, at the terminal.
func pluginUI(stderr io.Writer) *plugin.ClientUI {
	show := func(format string, v ...any) {
		fmt.Fprintf(stderr, format+"\n", v...)
	}
	return plugin.NewTerminalUI(show, show)
}

type secretRun struct {
	name   string // the command, such as secret init
	dir    string // the directory of the project
	ui     *plugin.ClientUI
	stdout *stream
	stderr *stream
}

// fail prints err and returns the exit code: exitUsage when the project
// is wrong or missing, exitFailed for any other error, such as a secret
// that the age key cannot read.
func (r *secretRun) fail(err error) int {
	if _, ok := errors.AsType[*value.Error](err); ok {
		r.stderr.errorf("%v", err)
		return exitUsage
	}
	if de, ok := errors.AsType[*decryptError](err); ok {
		r.stderr.errorf("%v", de.err)
		return exitFailed
	}
	if errors.Is(err, context.Canceled) {
		err = errInterrupted
	}
	r.stderr.errorf("winch %s: %v", r.name, err)
	if errors.Is(err, yamledit.ErrNoProject) {
		return exitUsage
	}
	return exitFailed
}

// usage prints an error of the command line or of the project.
func (r *secretRun) usage(err error) int {
	r.stderr.errorf("winch %s: %v", r.name, err)
	return exitUsage
}

func runSecret(ctx context.Context, cmd command, o options, stdin io.Reader, stdout, stderr *stream) int {
	r := &secretRun{name: cmd.name, ui: pluginUI(stderr), stdout: stdout, stderr: stderr}
	var err error
	if r.dir, err = filepath.Abs("."); err != nil {
		return r.fail(err)
	}
	switch cmd.name {
	case "secret init":
		return r.init()
	case "secret decrypt":
		return r.decrypt(ctx, o, stdin)
	case "secret rekey":
		return r.rekey(ctx)
	}
	return r.encrypt(ctx, o, stdin)
}

func (r *secretRun) identities() ([]age.Identity, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	path, shown := project.AgeKey(os.Getenv("WINCH_AGE_KEY"), home)
	return project.Identities(path, shown, r.ui)
}

func (r *secretRun) init() int {
	recipients, err := yamledit.Find(r.dir, []string{"recipients"})
	if err != nil {
		return r.fail(err)
	}
	have, err := recipients.Texts()
	if err != nil {
		return r.fail(err)
	}
	if _, err := project.ParseRecipients(have, r.ui); err != nil {
		return r.usage(err)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return r.fail(err)
	}
	path, shown := project.AgeKey(os.Getenv("WINCH_AGE_KEY"), home)
	ids, err := project.Identities(path, shown, r.ui)
	if _, ok := errors.AsType[*project.NoKeyError](err); ok {
		// age cannot encrypt for a post-quantum key and a key of another
		// kind, so the new key is of the kind that recipients has.
		var key string
		if key, _, err = project.NewKey(!slices.ContainsFunc(have, project.PostQuantum)); err == nil {
			err = writeKey(path, key)
		}
		if err != nil {
			return r.fail(fmt.Errorf("write the age key %s: %w", shown, err))
		}
		fmt.Fprintf(r.stdout, "generated the age key %s\n", shown)
		ids, err = project.Identities(path, shown, r.ui)
	} else if err == nil {
		fmt.Fprintf(r.stdout, "using the existing age key %s\n", shown)
	}
	if err != nil {
		return r.fail(err)
	}
	var missing []string
	for _, id := range ids {
		public, ok := project.PublicKey(id)
		if !ok {
			return r.fail(fmt.Errorf("cannot read the public key of an age plugin key. Add the public key to recipients in %s by hand.",
				recipients.File.Display))
		}
		if !slices.Contains(have, public) {
			missing = append(missing, public)
		}
	}
	if _, err := project.ParseRecipients(append(have, missing...), r.ui); err != nil {
		return r.usage(err)
	}
	for i, public := range missing {
		// Each write needs the file as it is now.
		if i > 0 {
			if recipients, err = yamledit.Find(r.dir, []string{"recipients"}); err != nil {
				return r.fail(err)
			}
		}
		data, err := recipients.Append(public)
		if err == nil {
			err = recipients.File.Write(data)
		}
		if err != nil {
			return r.fail(err)
		}
		fmt.Fprintf(r.stdout, "added your public key to recipients in %s\n", recipients.File.Display)
	}
	if len(missing) > 0 && len(have) > 0 {
		fmt.Fprintln(r.stdout, "ask another recipient to run winch secret rekey, so that your key can decrypt the existing secrets")
	}
	return exitOK
}

// writeKey writes a new age key file. It does not replace a file.
func writeKey(path, key string) error {
	strip := func(err error) error {
		if pe, ok := errors.AsType[*os.PathError](err); ok {
			return pe.Err
		}
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return strip(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return strip(err)
	}
	_, err = f.WriteString(key)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return strip(err)
}

func (r *secretRun) recipients() ([]age.Recipient, int) {
	target, err := yamledit.Find(r.dir, []string{"recipients"})
	if err != nil {
		return nil, r.fail(err)
	}
	keys, err := target.Texts()
	if err != nil {
		return nil, r.fail(err)
	}
	if len(keys) == 0 {
		return nil, r.usage(errors.New("the project has no recipients. Run winch secret init."))
	}
	to, err := project.ParseRecipients(keys, r.ui)
	if err != nil {
		return nil, r.usage(err)
	}
	return to, exitOK
}

// encrypt runs winch secret encrypt and winch secret generate.
func (r *secretRun) encrypt(ctx context.Context, o options, stdin io.Reader) int {
	to, code := r.recipients()
	if code != exitOK {
		return code
	}
	var target *yamledit.Target
	if o.path != nil {
		var err error
		if target, err = yamledit.Find(r.dir, o.path); err == nil {
			err = target.Writable()
		}
		if err != nil {
			return r.fail(err)
		}
	}
	text := rand.Text()
	if r.name == "secret encrypt" {
		var err error
		if text, err = readValue(ctx, stdin, r.stderr); err != nil {
			return r.fail(err)
		}
	}
	file, err := project.Encrypt(text, to)
	if err != nil {
		return r.fail(err)
	}
	if target == nil {
		fmt.Fprintf(r.stdout, "!secret %s\n", file)
		return exitOK
	}
	data, err := target.SetSecret(file)
	if err == nil {
		err = target.File.Write(data)
	}
	if err != nil {
		return r.fail(err)
	}
	if target.Missing() {
		fmt.Fprintf(r.stdout, "added %s to %s\n", target.Path(), target.File.Display)
	} else {
		fmt.Fprintf(r.stdout, "replaced %s in %s\n", target.Path(), target.File.Display)
	}
	return exitOK
}

var errEmptyValue = errors.New("the value is empty")

// readValue reads the value to encrypt: all of a pipe or a file, or two
// equal answers at a terminal, which does not show them.
func readValue(ctx context.Context, stdin io.Reader, stderr io.Writer) (string, error) {
	f, ok := stdin.(*os.File)
	if !ok || !term.IsTerminal(int(f.Fd())) {
		text, err := readAll(ctx, stdin)
		if err != nil {
			return "", err
		}
		if strings.Count(text, "\n") == 1 && strings.HasSuffix(text, "\n") {
			text = strings.TrimSuffix(strings.TrimSuffix(text, "\n"), "\r")
		}
		if text == "" {
			return "", errEmptyValue
		}
		return text, nil
	}
	first, err := readHidden(ctx, f, stderr, "Value: ")
	if err != nil {
		return "", err
	}
	second, err := readHidden(ctx, f, stderr, "Confirm value: ")
	if err != nil {
		return "", err
	}
	if first != second {
		return "", errors.New("the values do not match")
	}
	if first == "" {
		return "", errEmptyValue
	}
	return first, nil
}

// readAll reads stdin to its end, or until Ctrl-C.
func readAll(ctx context.Context, stdin io.Reader) (string, error) {
	type result struct {
		data []byte
		err  error
	}
	done := make(chan result, 1)
	go func() {
		data, err := io.ReadAll(stdin)
		done <- result{data, err}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case r := <-done:
		if r.err != nil {
			return "", fmt.Errorf("read stdin: %w", r.err)
		}
		return string(r.data), nil
	}
}

// readHidden asks for one line at the terminal and does not show it.
func readHidden(ctx context.Context, tty *os.File, stderr io.Writer, prompt string) (string, error) {
	fd := int(tty.Fd())
	state, err := term.GetState(fd)
	if err != nil {
		return "", fmt.Errorf("read the terminal: %w", err)
	}
	fmt.Fprint(stderr, prompt)
	type answer struct {
		text []byte
		err  error
	}
	done := make(chan answer, 1)
	go func() {
		text, err := term.ReadPassword(fd)
		done <- answer{text, err}
	}()
	select {
	case <-ctx.Done():
		// The read goes on, so the terminal would stay without echo.
		_ = term.Restore(fd, state)
		fmt.Fprintln(stderr)
		return "", ctx.Err()
	case a := <-done:
		fmt.Fprintln(stderr)
		if a.err != nil {
			return "", fmt.Errorf("read the terminal: %w", a.err)
		}
		return string(a.text), nil
	}
}

func (r *secretRun) decrypt(ctx context.Context, o options, stdin io.Reader) int {
	var file string
	var pos value.Pos
	if o.path != nil {
		target, err := yamledit.Read(r.dir, o.path)
		if err == nil {
			file, pos, err = target.Secret()
		}
		if err != nil {
			return r.fail(err)
		}
	} else {
		text, err := readAll(ctx, stdin)
		if err != nil {
			return r.fail(err)
		}
		rest, ok := strings.CutPrefix(strings.TrimSpace(text), "!secret")
		if !ok || strings.TrimLeft(rest, " \t\r\n") == rest {
			return r.usage(errors.New("expected a !secret line on stdin. Give a path, or pipe in a line that starts with !secret."))
		}
		file = rest
	}
	ids, err := r.identities()
	if err != nil {
		return r.fail(err)
	}
	text, err := project.Decrypt(file, ids)
	if err != nil {
		return r.fail(at(pos, err))
	}
	fmt.Fprint(r.stdout, text)
	return exitOK
}

// decryptError is an error of Decrypt with the position of the secret.
// The project is not wrong, so fail returns exitFailed for it.
type decryptError struct{ err error }

func (e *decryptError) Error() string { return e.err.Error() }

// at puts the position of a secret before an error of Decrypt.
// ErrCannotRead gets no position, because it is not about one secret.
func at(pos value.Pos, err error) error {
	if pos.File == "" || errors.Is(err, project.ErrCannotRead) {
		return err
	}
	if errors.Is(err, project.ErrNotEncrypted) {
		return value.Errorf(pos, "%v", err)
	}
	return &decryptError{value.Errorf(pos, "%v", err)}
}

func (r *secretRun) rekey(ctx context.Context) int {
	files, err := yamledit.Files(r.dir)
	if err != nil {
		return r.fail(err)
	}
	if !slices.ContainsFunc(files, func(f *yamledit.File) bool { return len(f.Secrets()) > 0 }) {
		fmt.Fprintln(r.stdout, "the project has no secrets")
		return exitOK
	}
	to, code := r.recipients()
	if code != exitOK {
		return code
	}
	ids, err := r.identities()
	if err != nil {
		return r.fail(err)
	}
	// A secret that cannot be read must leave every file as it was, so
	// all content is made before the first write.
	content := make([][]byte, len(files))
	for i, f := range files {
		secrets := f.Secrets()
		if len(secrets) == 0 {
			continue
		}
		files := make([]string, len(secrets))
		for j, s := range secrets {
			if err := ctx.Err(); err != nil {
				return r.fail(err)
			}
			plain, err := project.Decrypt(s.Text, ids)
			if err != nil {
				return r.fail(at(s.Pos, err))
			}
			if files[j], err = project.Encrypt(plain, to); err != nil {
				return r.fail(err)
			}
		}
		if content[i], err = f.SetSecrets(files); err != nil {
			return r.fail(err)
		}
	}
	for i, f := range files {
		if content[i] == nil {
			continue
		}
		if err := f.Write(content[i]); err != nil {
			return r.fail(err)
		}
		what := "1 secret"
		if n := len(f.Secrets()); n != 1 {
			what = fmt.Sprintf("%d secrets", n)
		}
		fmt.Fprintf(r.stdout, "re-encrypted %s in %s\n", what, f.Display)
	}
	return exitOK
}
