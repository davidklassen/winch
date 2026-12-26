// Package file is the file module: it manages one file on a host.
package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

var Module = &module.Module{
	Name: "file",
	Doc: `Manages a file on the host: its content, owner, group, and mode.

  - file: {path: /etc/nginx/nginx.conf, template: nginx.conf, validate: nginx -t}
  - file: {path: /etc/app/env, content: !tpl "KEY={{ vars.api_key }}\n", owner: app, mode: "0600"}
  - file: {path: /etc/nginx/conf.d/default.conf, absent: true}

Give the content with content, template, or source. winch writes it
as it is and creates the parent directories when they are missing.
Without owner, group, and mode, the file belongs to root and has the
mode 0644.

Without content, the step sets only the owner, group, and mode that
you give. The file must exist.

Put the mode in quotes. YAML reads 0644 without quotes as the number
644.

validate

validate is a command that checks the new file, such as nginx -t.
winch puts the new file in place and runs the command. When the
command fails, winch puts the old file back and the step fails. The
command does not run when only the owner, group, or mode changes.

Symbolic links

winch does not write through a symbolic link that sits in a directory
that a user other than root can write. The step fails.

Secrets

The plan shows a secret in the content as (secret) (winch doc secrets).
`,
	Main: "path",
	Fields: []module.Field{
		{Name: "path", Type: module.Path, Required: true, Shown: "required", Doc: "the file on the host, as an absolute path"},
		{Name: "content", Type: module.Text, Shown: "text", Doc: "the content of the file"},
		{Name: "template", Type: module.Template, Shown: "a path in the project", Doc: "a template file; its result is the content"},
		{Name: "source", Type: module.File, Shown: "a path in the project", Doc: "a file that is copied as it is"},
		{Name: "owner", Type: module.ID, Shown: "a user name or ID", Doc: "Default: root, when the step gives the content."},
		{Name: "group", Type: module.ID, Shown: "a group name or ID", Doc: "Default: root, when the step gives the content."},
		{Name: "mode", Type: module.Mode, Shown: `a mode in quotes, such as "0644"`, Doc: `Default: "0644", when the step gives the content.`},
		{Name: "validate", Type: module.Command, Shown: "a command", Doc: "checks the new file; see above"},
		{Name: "absent", Type: module.Bool, Shown: "true or false", Doc: "true removes the file"},
	},
	Check: check,
	Step:  newStep,
}

var sources = []string{"content", "template", "source"}

// settings are the fields that say what the step does with the file.
var settings = append(slices.Clone(sources), "owner", "group", "mode", "validate", "absent")

// rules returns what is wrong with the set of fields that a step gives.
// absent tells whether absent is true, and plain whether it is false and
// no expression: such a step gives nothing with it.
func rules(has func(string) bool, absent, plain bool) error {
	var given, content []string
	for _, name := range settings {
		if !has(name) || name == "absent" && plain {
			continue
		}
		given = append(given, name)
		if slices.Contains(sources, name) {
			content = append(content, name)
		}
	}
	switch {
	case len(given) == 0:
		return errors.New("the step has only a path; set content, template, source, owner, group, mode, or absent: true")
	case len(content) > 1:
		return fmt.Errorf("set only one of %s", value.And(sources))
	case absent && len(given) > 1:
		given = slices.DeleteFunc(given, func(name string) bool { return name == "absent" })
		return fmt.Errorf("absent: true cannot be used with %s", value.And(given))
	case has("validate") && len(content) == 0:
		return errors.New("validate needs content, template, or source")
	}
	return nil
}

func check(v *value.Value) []error {
	absent := v.Get("absent")
	isBool := absent != nil && absent.Kind == value.Bool
	err := rules(func(name string) bool { return v.Get(name) != nil }, isBool && absent.Bool, isBool && !absent.Bool)
	if err != nil {
		return []error{value.Errorf(v.Pos, "%v", err)}
	}
	return nil
}

type step struct {
	path     module.Value
	content  []eval.Piece // nil when the step gives no content
	owner    module.Value // "" when the step gives none
	group    module.Value
	mode     module.Value
	validate module.Value
	absent   bool
}

func newStep(f module.Fields) (module.Step, error) {
	if err := rules(f.Has, f.Bool("absent"), !f.Bool("absent")); err != nil {
		return nil, err
	}
	s := &step{path: f.Path("path"), owner: f.Value("owner"), group: f.Value("group"), mode: f.Value("mode"),
		validate: f.Value("validate"), absent: f.Bool("absent")}
	if s.mode.Real != "" {
		n, _ := strconv.ParseUint(s.mode.Real, 8, 32)
		s.mode.Real = fmt.Sprintf("%04o", n)
		if mode, _ := f.Get("mode"); !mode.L.HasSecret() {
			s.mode.Shown = s.mode.Real
		}
	}
	for _, name := range sources {
		if v, ok := f.Get(name); ok {
			s.content, _ = v.Pieces()
		}
	}
	return s, nil
}

func (s *step) Path() string { return s.path.Real }

func (s *step) Conflict(module.Step) string {
	return "manages " + s.path.Shown + " too"
}

func (s *step) Runs() bool { return false }

func (s *step) Reads() bool {
	return s.content == nil && !s.absent
}

// attrs returns the lines of the plan for the owner, group, and mode that
// differ from the ones of the file. An empty value is not checked.
func attrs(info helper.Info, owner, group, mode module.Value) []string {
	var out []string
	if owner.Real != "" && !same(owner.Real, info.Owner, info.UID) {
		out = append(out, fmt.Sprintf("owner: %s -> %s", info.Owner, owner.Shown))
	}
	if group.Real != "" && !same(group.Real, info.Group, info.GID) {
		out = append(out, fmt.Sprintf("group: %s -> %s", info.Group, group.Shown))
	}
	if mode.Real != "" && mode.Real != info.Mode {
		out = append(out, fmt.Sprintf("mode: %s -> %s", info.Mode, mode.Shown))
	}
	return out
}

// same tells whether the owner or group that a step gives is the one with
// the name and the number. The host reads text of digits as a number.
func same(given, name string, id int) bool {
	if n, err := strconv.Atoi(given); err == nil {
		return n == id
	}
	return given == name
}

func or(v module.Value, text string) module.Value {
	if v.Real == "" {
		return module.Value{Real: text, Shown: text}
	}
	return v
}

// StatFile returns what is at the path of a step: a file, or nothing.
// Any other kind is an error.
func StatFile(ctx context.Context, h module.Host, p module.Value) (helper.Info, error) {
	info, err := module.Stat(ctx, h, p)
	switch {
	case err != nil || info.Kind == "" || info.Kind == "file":
		return info, err
	case info.Kind == "directory":
		return info, fmt.Errorf("%s is a directory, not a file", p.Shown)
	case info.Kind == "link":
		return info, fmt.Errorf("%s is a symbolic link, not a file", p.Shown)
	}
	return info, fmt.Errorf("%s is not a file", p.Shown)
}

func (s *step) Check(ctx context.Context, h module.Host) (*module.Change, error) {
	info, err := StatFile(ctx, h, s.path)
	if err != nil {
		return nil, err
	}
	owner, group, mode := s.owner, s.group, s.mode
	if s.content != nil {
		owner, group, mode = or(owner, "root"), or(group, "root"), or(mode, "0644")
	}
	shown := Shown{Path: s.path.Shown, Owner: owner.Shown, Group: group.Shown}
	// setAttrs changes the owner, the group, and the mode in place.
	setAttrs := func(ctx context.Context, h module.Host) error {
		return Write(ctx, h, helper.File{Path: s.path.Real, Attrs: true, Owner: owner.Real, Group: group.Real, Mode: mode.Real}, shown)
	}
	switch {
	case s.absent && info.Kind == "":
		return nil, nil
	case s.absent:
		rec, err := readRecord(ctx, h, s.path.Real)
		if err != nil {
			return nil, err
		}
		return &module.Change{Mark: '-', After: &module.Written{}, Apply: func(ctx context.Context, h module.Host) error {
			if err := remove(ctx, h, s.path); err != nil || rec == nil {
				return err
			}
			return deleteRecord(ctx, h, s.path.Real)
		}}, nil
	case s.content == nil && info.Kind == "":
		return nil, fmt.Errorf("%s does not exist", s.path.Shown)
	case s.content == nil:
		under := attrs(info, owner, group, mode)
		if under == nil {
			return nil, nil
		}
		return &module.Change{Mark: '~', Under: under, Apply: setAttrs}, nil
	}

	var plain bytes.Buffer
	for _, p := range s.content {
		plain.WriteString(p.Text)
	}
	after := &module.Written{
		Kind: "file", Owner: owner.Real, Group: group.Real, Mode: mode.Real,
		Content: plain.Bytes(),
	}
	var next *Record
	if lines, secret := shownLines(s.content); secret {
		next = newRecord(lines, after.Content)
	}
	c := &module.Change{Mark: '+', After: after}
	var old []byte
	if info.Kind == "" {
		dir, err := newDir(ctx, h, s.path)
		if err != nil {
			return nil, err
		}
		if dir != "" {
			c.Under = append(c.Under, "new directory: "+dir)
		}
		// A new file shows the owner, group, and mode that the step gives.
		if s.owner.Real != "" {
			c.Under = append(c.Under, "owner: "+s.owner.Shown)
		}
		if s.group.Real != "" {
			c.Under = append(c.Under, "group: "+s.group.Shown)
		}
		if s.mode.Real != "" {
			c.Under = append(c.Under, "mode: "+s.mode.Shown)
		}
	} else {
		if old, err = module.Read(ctx, h, s.path); err != nil {
			return nil, err
		}
		c.Mark = '~'
		c.Under = attrs(info, owner, group, mode)
		if bytes.Equal(old, after.Content) {
			if c.Under == nil {
				return nil, nil
			}
			// The content stays, so validate has nothing to check.
			c.After, c.Apply = nil, setAttrs
			return c, nil
		}
	}
	rec, err := readRecord(ctx, h, s.path.Real)
	if err != nil {
		return nil, err
	}
	if s.validate.Real != "" {
		c.Under = append(c.Under, module.Labeled("validate", s.validate.Shown)...)
	}
	c.Under = append(c.Under, Diff(old, s.content, rec)...)
	file := helper.File{Path: s.path.Real, Content: after.Content, Owner: owner.Real, Group: group.Real, Mode: mode.Real,
		Validate: s.validate.Real, Limit: module.Limit("")}
	c.Apply = func(ctx context.Context, h module.Host) error {
		return writeRecorded(ctx, h, file, shown, rec, next)
	}
	return c, nil
}
