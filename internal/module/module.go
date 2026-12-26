// Package module defines what each module provides to the rest of winch.
// Each module is its own package and exports its Module.
package module

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/value"
)

// Names are the modules of winch, in the order of the reference.
var Names = []string{"pkg", "repo", "upgrade", "debconf", "file", "dir", "link", "line",
	"download", "service", "user", "group", "hostname", "timezone", "firewall", "certbot",
	"reboot", "cmd"}

type Type int

const (
	Text     Type = iota
	Bool          // true or false
	Int           // a whole number
	Duration      // such as 90s or 1h30m
	Texts         // text or a list of text values
	File          // the path of a file of the project
	Template      // the path of a template file
	Any           // any value, which the module checks
	ID            // the name or the number of a user or a group
	Mode          // the mode of a file, as text of octal digits
	Path          // a path of a host
	Command       // a script for sh -e
	Line          // text without a line end
)

var typeNames = []string{"text", "true or false", "a whole number", "a duration, such as 90s",
	"text or a list of text values", "the path of a file", "the path of a template file", "any value",
	"a name, or a number from 0 to 4294967294", `a mode in quotes, such as "0644"`,
	"a path that starts with /", "a command", "one line of text"}

func (t Type) String() string {
	return typeNames[t]
}

// maxID is the largest number of a user or a group: the one above it
// means "no change" to the system.
const maxID = 1<<32 - 2

// Fits tells whether x, the real value of a field, has the type.
func (t Type) Fits(x any) bool {
	s, text := x.(string)
	switch t {
	case Text:
		return text
	case Bool:
		_, ok := x.(bool)
		return ok
	case Int:
		_, ok := x.(int)
		return ok
	case Duration:
		d, err := time.ParseDuration(s)
		return text && err == nil && d >= 0
	case Texts:
		list, ok := x.([]any)
		return text || ok && !slices.ContainsFunc(list, func(e any) bool { _, text := e.(string); return !text })
	case ID:
		n, number := x.(int)
		if text {
			// The host reads text of digits as a number.
			var err error
			if n, err = strconv.Atoi(s); err != nil {
				return true
			}
		}
		return (text || number) && n >= 0 && n <= maxID
	case Mode:
		return text && IsMode(s)
	case Path:
		return text && strings.HasPrefix(s, "/")
	case Command:
		return text && s != ""
	case Line:
		return text && !strings.Contains(s, "\n")
	}
	return true
}

// Field is a key of a step of the module.
type Field struct {
	// Shown is what the reference shows for the type of the field, with
	// "required" in it for a required field. Default: the name of the
	// type.
	Shown    string
	Name     string
	Type     Type
	Required bool
	Doc      string
}

type Module struct {
	Name   string
	Doc    string // the reference, without the fields
	Fields []Field
	// Main is the field that the plan shows after the name of the module.
	Main string
	// Check returns the load errors of a step beyond the types of its
	// fields. v is the map of the module in the step.
	Check func(v *value.Value) []error
	// Step returns the step for the fields of one host, after their
	// expressions ran. Its error is a plan error. NewStep calls it.
	Step func(f Fields) (Step, error)
}

// Fields are the fields of a step with their values. The value of a File
// or a Template field is the content of the file.
type Fields struct {
	values map[string]eval.Value
	module *Module
	named  bool
	// undeclared is the first name that the module read and did not
	// declare.
	undeclared *string
}

// NewStep returns the step for the values of the fields of one host. A
// module that reads a field that it did not declare is an error: the
// name is a typo, and the field would always be empty. named tells
// whether the step has a name.
func (m *Module) NewStep(values map[string]eval.Value, named bool) (Step, error) {
	var undeclared string
	s, err := m.Step(Fields{values: values, module: m, named: named, undeclared: &undeclared})
	if undeclared != "" {
		return nil, fmt.Errorf("the module %s reads the field %s, which it does not declare", m.Name, undeclared)
	}
	return s, err
}

// Named tells whether the step has a name: then its title does not show
// the main field.
func (f Fields) Named() bool { return f.named }

func (f Fields) Get(name string) (eval.Value, bool) {
	if f.module.Field(name) == nil && *f.undeclared == "" {
		*f.undeclared = name
	}
	v, ok := f.values[name]
	return v, ok
}

// Text returns the real text of a field, or "" when the step has no such
// field.
func (f Fields) Text(name string) string {
	v, _ := f.Get(name)
	s, _ := v.Reveal().(string)
	return s
}

// Value is the text of a field: the real one for the host, and the one
// that the output shows, with (secret) for each secret part.
type Value struct {
	Real, Shown string
}

// Value returns a field that is text or a number. Both texts are "" when
// the step has no such field.
func (f Fields) Value(name string) Value {
	v, ok := f.Get(name)
	if !ok {
		return Value{}
	}
	return Value{Real: fmt.Sprint(v.Reveal()), Shown: v.String()}
}

// Path returns a field of the type Path in its clean form.
func (f Fields) Path(name string) Value {
	v := f.Value(name)
	if v.Real == "" {
		return v
	}
	v.Real = path.Clean(v.Real)
	// A path that starts with a secret shows as it is.
	if strings.HasPrefix(v.Shown, "/") {
		v.Shown = path.Clean(v.Shown)
	}
	return v
}

func (f Fields) Bool(name string) bool {
	v, _ := f.Get(name)
	b, _ := v.Reveal().(bool)
	return b
}

func (f Fields) Has(name string) bool {
	_, ok := f.Get(name)
	return ok
}

type Step interface {
	// Path is the path that the step manages, or "".
	Path() string
	// Conflict says why this step and other, which manages the same path,
	// cannot both be in the plan of a host. The text follows the name of
	// other, such as "manages /etc/motd too". It is "" when both can.
	Conflict(other Step) string
	// Reads tells whether the result of the step depends on what is on
	// the host before it.
	Reads() bool
	// Runs tells whether the check of the step runs a command on the
	// host. The plan cannot run it on a host that an earlier step changes.
	Runs() bool
	// Check reads the host and returns what the step will change, or nil
	// when there is nothing to change.
	Check(ctx context.Context, h Host) (*Change, error)
}

type Change struct {
	Mark  byte     // +, ~, -, or !
	Under []string // the lines under the step in the plan
	Every bool     // a command that runs every time
	Runs  bool     // runs a program whose effect winch cannot see
	// After is the file that the change leaves at its Path, with Kind ""
	// when it removes the file. Later steps of the plan see it.
	After *Written
	Apply func(ctx context.Context, h Host) error
}

type Written struct {
	helper.Info
	Content []byte
}

// Host is what a step does on a host. The plan gives a step a Host that
// writes nothing. No error of a Host names a value of the request: the
// step adds the value with its secrets hidden.
type Host interface {
	Stat(ctx context.Context, path string) (helper.Info, error)
	Read(ctx context.Context, path string) ([]byte, error)
	// Write returns the exit code and the output of the Validate command.
	// Its error is a *ValidateError when that command did not end by
	// itself.
	Write(ctx context.Context, f helper.File) (code int, output string, err error)
	Remove(ctx context.Context, path string) error
	// Run returns the exit code of the command and its output, stdout and
	// stderr together.
	Run(ctx context.Context, c helper.Command) (code int, output string, err error)
	// RunStderr runs a command and returns only what it wrote to stderr.
	RunStderr(ctx context.Context, c helper.Command) (code int, stderr string, err error)
	// StateDir is where winch keeps the records of the project on the host.
	StateDir() string
}

// ValidateError is the error of a Validate command that did not end by
// itself.
type ValidateError struct {
	Err error
}

func (e *ValidateError) Error() string { return "validate: " + e.Err.Error() }

func (e *ValidateError) Unwrap() error { return e.Err }

func Stat(ctx context.Context, h Host, p Value) (helper.Info, error) {
	info, err := h.Stat(ctx, p.Real)
	if err != nil {
		return info, fmt.Errorf("read %s: %w", p.Shown, err)
	}
	return info, nil
}

func Read(ctx context.Context, h Host, p Value) ([]byte, error) {
	content, err := h.Read(ctx, p.Real)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.Shown, err)
	}
	return content, nil
}

// NewDir returns the topmost directory above the path of a step that
// does not exist, with its secrets hidden, or "" when the directory of
// the path exists.
func NewDir(ctx context.Context, h Host, p Value) (string, error) {
	found := ""
	dir, shown := path.Dir(p.Real), path.Dir(p.Shown)
	for ; dir != "/"; dir, shown = path.Dir(dir), path.Dir(shown) {
		info, err := Stat(ctx, h, Value{Real: dir, Shown: shown})
		if err != nil {
			return "", err
		}
		if info.Kind != "" && info.Kind != "directory" && info.Kind != "link" {
			return "", fmt.Errorf("write %s: %s is not a directory", p.Shown, shown)
		}
		if info.Kind != "" {
			break
		}
		found = shown
	}
	return found, nil
}

// Labeled returns the lines that the plan shows for a value of a step
// under a label, such as "validate: nginx -t". The later lines of the
// value follow as they are.
func Labeled(label, shown string) []string {
	lines := strings.Split(strings.TrimRight(shown, "\n"), "\n")
	lines[0] = label + ": " + lines[0]
	return lines
}

func Remove(ctx context.Context, h Host, p Value) error {
	if err := h.Remove(ctx, p.Real); err != nil {
		return fmt.Errorf("remove %s: %w", p.Shown, err)
	}
	return nil
}

// LimitError adds the limit, with its secrets hidden, to the error of a
// command that ran longer. limit is "" for DefaultLimit.
func LimitError(err error, limit string) error {
	if limit == "" {
		limit = DefaultLimit
	}
	if errors.Is(err, helper.ErrLimit) {
		return fmt.Errorf("%w of %s", err, limit)
	}
	return err
}

// Shown are the values of a file that a step writes, as an error shows
// them.
type Shown struct {
	Path, Owner, Group string
}

func WriteError(s Shown, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, helper.ErrNoUser):
		return fmt.Errorf("no user %s on the host", s.Owner)
	case errors.Is(err, helper.ErrNoGroup):
		return fmt.Errorf("no group %s on the host", s.Group)
	}
	return fmt.Errorf("write %s: %w", s.Path, err)
}

var modeRe = regexp.MustCompile(`^[0-7]{3,4}$`)

// IsMode tells whether s is the mode of a file: 3 or 4 octal digits.
func IsMode(s string) bool {
	return modeRe.MatchString(s)
}

// CommandError returns the error of a command that failed: err when it
// did not end by itself, or else its exit code when that is not 0. The
// output of the command follows. what names the command, or is "".
func CommandError(what string, code int, output string, err error) error {
	var msg string
	switch {
	case err != nil:
		msg = err.Error()
	case code != 0:
		msg = fmt.Sprintf("exit status %d", code)
	default:
		return nil
	}
	if what != "" {
		msg = what + ": " + msg
	}
	if output = strings.TrimRight(output, "\n"); output != "" {
		msg += ": " + output
	}
	return errors.New(msg)
}

// DefaultLimit is the time after which a command is stopped, when the
// step sets no other, as the user writes it.
const DefaultLimit = "10m"

// Limit returns the limit of a command: the text that the step gives, or
// DefaultLimit for "". The type of the field has checked the text.
func Limit(text string) time.Duration {
	if text == "" {
		text = DefaultLimit
	}
	d, _ := time.ParseDuration(text)
	return d
}

// Field returns the field with the name, or nil.
func (m *Module) Field(name string) *Field {
	for i := range m.Fields {
		if m.Fields[i].Name == name {
			return &m.Fields[i]
		}
	}
	return nil
}
