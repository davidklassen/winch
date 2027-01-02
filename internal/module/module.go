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
var Names = []string{"pkg", "repo", "upgrade", "debconf", "file", "dir", "link", "download",
	"service", "user", "group", "hostname", "timezone", "firewall", "certbot", "reboot", "cmd"}

type Type int

const (
	Text Type = iota
	Bool
	Int
	Duration // such as 90s or 1h30m
	Texts    // text or a list of text values
	File     // the path of a file of the project
	Template // the path of a template file
	Any      // any value, which the module checks
	ID       // the name or the number of a user or a group
	Mode     // the mode of a file, as text of octal digits
	Path     // an absolute path on the host
	Command  // a script for sh -e
)

var typeNames = []string{"a string", "true or false", "an integer", "a duration, such as 90s",
	"a string or a list of strings", "a path to a file", "a path to a template file", "any value",
	"a name or a numeric ID from 0 to 4294967294", `a quoted string of 3 or 4 octal digits, such as "0644"`,
	"an absolute path", "a string"}

func (t Type) String() string {
	return typeNames[t]
}

// maxID is the largest user or group ID. The next one, 1<<32-1, is the -1
// that chown takes as "do not change".
const maxID = 1<<32 - 2

var modeRe = regexp.MustCompile(`^[0-7]{3,4}$`)

// Fits reports whether x, the value of a field with its secrets revealed,
// has the type t.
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
			// The host reads a string of digits as an ID, so the string has
			// the limits of a number.
			var err error
			if n, err = strconv.Atoi(s); err != nil {
				return true
			}
		}
		return (text || number) && n >= 0 && n <= maxID
	case Mode:
		return text && modeRe.MatchString(s)
	case Path:
		return text && strings.HasPrefix(s, "/")
	case Command:
		return text && s != ""
	}
	return true
}

// Field is a key that a step of the module can set.
type Field struct {
	// Shown is what the reference shows as the type of the field,
	// including "required" for a required field. When it is empty, the
	// reference shows the name of the type.
	Shown    string
	Name     string
	Type     Type
	Required bool
	Doc      string
}

type Module struct {
	Name   string
	Text   string // one line for the list of modules in winch doc
	Doc    string // the reference, without the fields
	Fields []Field
	// Main is the field that the plan shows after the name of the module.
	Main string
	// Check returns the load errors of a step that the types of its fields
	// do not catch. v is the map under the module's key in the step.
	Check func(v *value.Value) []error
	// Step returns the step for the fields of one host, after their
	// expressions ran. Its error is a plan error. Call NewStep, not Step.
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

// NewStep returns the step for the field values of one host. It is an
// error when the module reads a field that it did not declare: the name
// is a typo in the module, and the field would always be empty. named
// reports whether the step has a name.
func (m *Module) NewStep(values map[string]eval.Value, named bool) (Step, error) {
	var undeclared string
	s, err := m.Step(Fields{values: values, module: m, named: named, undeclared: &undeclared})
	if undeclared != "" {
		return nil, fmt.Errorf("the module %s reads the field %s, which it does not declare", m.Name, undeclared)
	}
	return s, err
}

// Named reports whether the step has a name. The title of a named step
// does not show the main field.
func (f Fields) Named() bool { return f.named }

func (f Fields) Get(name string) (eval.Value, bool) {
	if f.module.Field(name) == nil && *f.undeclared == "" {
		*f.undeclared = name
	}
	v, ok := f.values[name]
	return v, ok
}

// Text returns the text of a field with its secrets revealed, or "" when
// the step does not set the field.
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
	// When the path starts with a secret, the shown path starts with
	// (secret) and is shown as it is.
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
	// Path is the path that the step manages, or the zero Value.
	Path() Value
	// Reads reports whether the result of the step depends on what is on
	// the host before the step runs.
	Reads() bool
	// Runs reports whether Check runs a command on the host. The plan
	// cannot run such a check on a host that an earlier step changes.
	Runs() bool
	// Check reads the host and returns what the step will change, or nil
	// when there is nothing to change.
	Check(ctx context.Context, h Host) (*Change, error)
}

type Change struct {
	Mark  byte     // +, ~, -, or !
	Under []string // the lines under the step in the plan
	Diff  []string // the diff of the change, which the plan shows under them
	Every bool     // a command that runs every time
	Runs  bool     // runs a program whose effect winch cannot see
	// After is the kind of file that the change leaves at the Path of
	// its step, as helper.Info.Kind names it: "" when the change removes
	// the file. The plan uses it to check the later steps.
	After string
	Apply func(ctx context.Context, h Host) error
}

// Host is the set of operations that a step can do on a host. The plan
// gives a step a Host that writes nothing. The errors of a Host never
// contain a value from the request, so the step adds the value itself,
// with its secrets hidden.
type Host interface {
	Stat(ctx context.Context, path string) (helper.Info, error)
	Read(ctx context.Context, path string) ([]byte, error)
	// Write returns the exit code and the output of the Validate command.
	// Its error is a *helper.ValidateError when that command could not
	// start or did not exit on its own.
	Write(ctx context.Context, f helper.File) (code int, output string, err error)
	Remove(ctx context.Context, path string) error
	// Run returns the exit code of the command and its output, stdout and
	// stderr together.
	Run(ctx context.Context, c helper.Command) (code int, output string, err error)
	// RunStderr runs a command and returns only what it wrote to stderr.
	RunStderr(ctx context.Context, c helper.Command) (code int, stderr string, err error)
	// StateDir is where winch keeps the records of the project on the host.
	StateDir() string
	// Hide returns text from the host as the output shows it, with
	// (secret) in place of each secret of the project.
	Hide(text string) string
}

func Stat(ctx context.Context, h Host, p Value) (helper.Info, error) {
	info, err := h.Stat(ctx, p.Real)
	if err != nil {
		return info, fmt.Errorf("read %s: %w", p.Shown, err)
	}
	return info, nil
}

// LimitError adds the limit to the error of a command that timed out.
// limit is the text that the output shows, with its secrets hidden, or
// "" for defaultLimit.
func LimitError(err error, limit string) error {
	if limit == "" {
		limit = defaultLimit
	}
	if errors.Is(err, helper.ErrLimit) {
		return fmt.Errorf("%w after %s", err, limit)
	}
	return err
}

// CommandError returns the error of a failed command, or nil. The error
// is err when the command did not exit on its own, and the exit status
// when that is not 0. The output of the command follows it. what names
// the command and can be "".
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

// defaultLimit is the time limit of a command whose step sets none, in
// the format that the user writes.
const defaultLimit = "10m"

// Limit returns the limit of a command: the text that the step gives, or
// defaultLimit for "". It drops the parse error because the type of the
// field has already checked the text.
func Limit(text string) time.Duration {
	if text == "" {
		text = defaultLimit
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
