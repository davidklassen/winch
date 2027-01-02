// Package file is the file module: it manages one file on a host.
package file

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

var Module = &module.Module{
	Name: "file",
	Text: "Manage a file's content, owner, group, and mode",
	Doc: `Manages a file on the host: its content, owner, group, and mode.

  - file: {path: /etc/nginx/nginx.conf, template: nginx.conf, validate: nginx -t}
  - file: {path: /etc/app/env, content: !tpl "KEY={{ vars.api_key }}\n", owner: app, mode: "0600"}
  - file: {path: /etc/nginx/conf.d/default.conf, absent: true}

The content of the file comes from the content, template, or source
field. The three are mutually exclusive. The content is written
verbatim, and no trailing newline is added. Missing parent
directories are created. If omitted, the owner and group default to
root and the mode to 0644, including for a file that already exists.

If none of the three is set, the content is not managed: only the
owner, group, and mode that the step specifies are set, and the file
must already exist.

A relative path in template or source is resolved relative to the
YAML file that contains the step. A template file is rendered, and
the result is written to the file. See winch doc expressions.

The mode has 3 or 4 octal digits: "644" is the same as "0644". It
must be quoted, because YAML parses an unquoted 0644 as the number
644.

validate

A command that checks the new file, such as nginx -t. It runs with
the new file already in place. If it exits with a non-zero status,
the old file is restored and the step fails. The command is not run
when the content is unchanged and only the owner, group, or mode
changes.

Symbolic links

A symbolic link in a directory of the path is followed only if the
link is in a directory that only root can write to. Otherwise the
step fails. The step also fails if the path itself is a symbolic
link.

Secrets

A secret in the content is masked in the plan: it is shown as
(secret). See winch doc secrets.
`,
	Main: "path",
	Fields: []module.Field{
		{Name: "path", Type: module.Path, Required: true, Shown: "absolute path, required", Doc: "The file to manage."},
		{Name: "content", Type: module.Text, Shown: "string", Doc: "The content of the file."},
		{Name: "template", Type: module.Template, Shown: "local path", Doc: "A template file, rendered to the content of the file."},
		{Name: "source", Type: module.File, Shown: "local path", Doc: "A file that is copied to the host verbatim."},
		{Name: "owner", Type: module.ID, Shown: "user name or UID", Doc: "The owner of the file. Defaults to root when the content is managed."},
		{Name: "group", Type: module.ID, Shown: "group name or GID", Doc: "The group of the file. Defaults to root when the content is managed."},
		{Name: "mode", Type: module.Mode, Shown: `quoted octal string, such as "0644"`, Doc: `The mode of the file. Defaults to "0644" when the content is managed.`},
		{Name: "validate", Type: module.Command, Shown: "command", Doc: "A command to check the new file. If it fails, the old file is restored."},
		{Name: "absent", Type: module.Bool, Shown: "boolean", Doc: "If true, the file is removed. Only path can be set with it."},
	},
	Check: check,
	Step:  newStep,
}

var sources = []string{"content", "template", "source"}

// settings are the fields that say what the step does with the file.
var settings = append(slices.Clone(sources), "owner", "group", "mode", "validate", "absent")

// rules returns the error for a set of fields that a step cannot have.
// absent is true when the absent field is true, and plain when it is a
// literal false; a literal false counts as not set.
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
	case len(given) == 0 && !has("path"):
		return nil
	case len(given) == 0:
		return errors.New("the step has only path. Set content, template, source, owner, group, mode, or absent: true.")
	case len(content) > 1:
		return fmt.Errorf("%s are mutually exclusive", value.And(sources))
	case absent && len(given) > 1:
		given = slices.DeleteFunc(given, func(name string) bool { return name == "absent" })
		return fmt.Errorf("absent: true cannot be used with %s", value.And(given))
	case has("validate") && len(content) == 0:
		return errors.New("validate requires content, template, or source")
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

func (s *step) Path() module.Value { return s.path }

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

// same reports whether given, the owner or group of a step, is the user or
// group with this name and ID. The host reads a string of digits as an ID.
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

func read(ctx context.Context, h module.Host, p module.Value) ([]byte, error) {
	content, err := h.Read(ctx, p.Real)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.Shown, err)
	}
	return content, nil
}

func (s *step) Check(ctx context.Context, h module.Host) (*module.Change, error) {
	info, err := module.Stat(ctx, h, s.path)
	switch {
	case err != nil:
		return nil, err
	case info.Kind == "directory":
		return nil, fmt.Errorf("%s is a directory, not a file", s.path.Shown)
	case info.Kind == "link":
		return nil, fmt.Errorf("%s is a symbolic link, not a file", s.path.Shown)
	case info.Kind != "" && info.Kind != "file":
		return nil, fmt.Errorf("%s is not a regular file", s.path.Shown)
	}
	owner, group, mode := s.owner, s.group, s.mode
	if s.content != nil {
		owner, group, mode = or(owner, "root"), or(group, "root"), or(mode, "0644")
	}
	shown := shownFile{path: s.path.Shown, owner: owner.Shown, group: group.Shown}
	setAttrs := func(ctx context.Context, h module.Host) error {
		return writeFile(ctx, h, helper.File{Path: s.path.Real, Attrs: true, Owner: owner.Real, Group: group.Real, Mode: mode.Real}, shown)
	}
	switch {
	case s.absent && info.Kind == "":
		return nil, nil
	case s.absent:
		rec, err := readRecord(ctx, h, s.path.Real)
		if err != nil {
			return nil, err
		}
		return &module.Change{Mark: '-', Apply: func(ctx context.Context, h module.Host) error {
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
		return &module.Change{Mark: '~', Under: under, After: "file", Apply: setAttrs}, nil
	}

	var plain bytes.Buffer
	for _, p := range s.content {
		plain.WriteString(p.Text)
	}
	var next *record
	if lines, secret := shownLines(s.content); secret {
		next = newRecord(lines, plain.Bytes())
	}
	c := &module.Change{Mark: '+', After: "file"}
	var old []byte
	if info.Kind == "" {
		dir, err := newDir(ctx, h, s.path)
		if err != nil {
			return nil, err
		}
		if dir != "" {
			c.Under = append(c.Under, "new directory: "+dir)
		}
		// A new file shows only the owner, group, and mode that the step
		// sets, not the defaults.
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
		if old, err = read(ctx, h, s.path); err != nil {
			return nil, err
		}
		c.Mark = '~'
		c.Under = attrs(info, owner, group, mode)
		if bytes.Equal(old, plain.Bytes()) {
			if c.Under == nil {
				return nil, nil
			}
			// The content stays, so validate has nothing to check.
			c.Apply = setAttrs
			return c, nil
		}
	}
	rec, err := readRecord(ctx, h, s.path.Real)
	if err != nil {
		return nil, err
	}
	if s.validate.Real != "" {
		c.Under = append(c.Under, strings.Split("validate: "+strings.TrimRight(s.validate.Shown, "\n"), "\n")...)
	}
	c.Diff = planDiff(old, s.content, rec, h.Hide)
	file := helper.File{Path: s.path.Real, Content: plain.Bytes(), Owner: owner.Real, Group: group.Real, Mode: mode.Real,
		Validate: s.validate.Real, Limit: module.Limit("")}
	c.Apply = func(ctx context.Context, h module.Host) error {
		return writeRecorded(ctx, h, file, shown, rec, next)
	}
	return c, nil
}
