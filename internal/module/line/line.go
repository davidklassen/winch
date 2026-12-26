// Package line is the line module: it manages one line of a file.
package line

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"regexp/syntax"
	"slices"
	"strconv"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

var Module = &module.Module{
	Name: "line",
	Doc: `Makes sure that one line is in a file, and leaves the rest of the
file alone. Use it for one setting in a config file that a package
installs.

  - line: {path: /etc/ssh/sshd_config, match: '^#?PermitRootLogin', line: PermitRootLogin no}

winch looks for the line that matches the regular expression in match
and replaces it with line. When no line matches, it adds line at the
end of the file. When more than one line matches, the step fails. The
file must exist.

match must also match the new line. Otherwise winch would add the
line again on every run, so this is an error. The syntax is that of
Go regular expressions (RE2).

To remove lines, set absent: true and leave line out. This removes
every line that matches. A file that does not exist is fine then.

You can use several line steps on one file, as long as the match of
one step does not match the line of another. To manage the whole
file, use file.

validate works as in file (winch doc file).
`,
	Main: "path",
	Fields: []module.Field{
		{Name: "path", Type: module.Path, Required: true, Shown: "required", Doc: "the file on the host, as an absolute path"},
		{Name: "match", Type: module.Text, Required: true, Shown: "a regular expression, required", Doc: "finds the line to replace or remove"},
		{Name: "line", Type: module.Line, Shown: "one line of text", Doc: "the line to put in the file"},
		{Name: "absent", Type: module.Bool, Shown: "true or false", Doc: "true removes every line that matches"},
		{Name: "validate", Type: module.Command, Shown: "a command", Doc: "checks the new file (winch doc file)"},
	},
	Check: check,
	Step:  newStep,
}

// compile returns the regular expression of match, which the output shows
// as shown. One that matches an empty line is an error: with absent it would
// remove every empty line.
func compile(match, shown string) (*regexp.Regexp, error) {
	re, err := regexp.Compile(match)
	if err != nil {
		if e, ok := errors.AsType[*syntax.Error](err); ok {
			return nil, fmt.Errorf("match %s is not a regular expression: %s", shown, e.Code)
		}
		return nil, fmt.Errorf("match %s is not a regular expression", shown)
	}
	if re.MatchString("") {
		return nil, fmt.Errorf("match %s matches an empty line", shown)
	}
	return re, nil
}

// rules returns what is wrong with the set of fields that a step gives.
// absent tells whether absent is true.
func rules(line, absent bool) error {
	switch {
	case line && absent:
		return errors.New("set line or absent: true, not both")
	case !line && !absent:
		return errors.New("set line or absent: true")
	}
	return nil
}

func check(v *value.Value) []error {
	var errs []error
	absent := v.Get("absent")
	// An expression gives absent its value only at the plan.
	if absent == nil || !absent.Tagged() {
		if err := rules(v.Get("line") != nil, absent != nil && absent.Bool); err != nil {
			errs = append(errs, value.Errorf(v.Pos, "%v", err))
		}
	}
	if m := v.Get("match"); m != nil && m.Kind == value.String {
		if _, err := compile(m.Str, m.Str); err != nil {
			errs = append(errs, value.Errorf(m.Pos, "%v", err))
		}
	}
	return errs
}

type step struct {
	path     module.Value
	match    module.Value
	re       *regexp.Regexp
	line     module.Value
	pieces   []eval.Piece // the text of line
	absent   bool
	validate module.Value
}

func newStep(f module.Fields) (module.Step, error) {
	s := &step{path: f.Path("path"), match: f.Value("match"), line: f.Value("line"), absent: f.Bool("absent"), validate: f.Value("validate")}
	if err := rules(f.Has("line"), s.absent); err != nil {
		return nil, err
	}
	var err error
	if s.re, err = compile(s.match.Real, s.match.Shown); err != nil {
		return nil, err
	}
	if s.absent {
		return s, nil
	}
	line, _ := f.Get("line")
	s.pieces, _ = line.Pieces()
	if !s.re.MatchString(s.line.Real) {
		return nil, fmt.Errorf("match %s does not match the line %s; winch would add the line on every run", s.match.Shown, s.line.Shown)
	}
	return s, nil
}

func (s *step) Path() string { return s.path.Real }

func (s *step) Reads() bool { return true }

func (s *step) Runs() bool { return false }

func (s *step) Conflict(other module.Step) string {
	o, ok := other.(*step)
	switch {
	case !ok:
		return "manages " + s.path.Shown + " too"
	case !o.absent && s.re.MatchString(o.line.Real):
		return "has a line that the match of this step matches"
	case !s.absent && o.re.MatchString(s.line.Real):
		return "has a match that matches the line of this step"
	}
	return ""
}

func (s *step) Check(ctx context.Context, h module.Host) (*module.Change, error) {
	info, err := module.Stat(ctx, h, s.path)
	if err != nil {
		return nil, err
	}
	switch info.Kind {
	case "file":
	case "":
		if s.absent {
			return nil, nil
		}
		return nil, fmt.Errorf("%s does not exist", s.path.Shown)
	case "directory":
		return nil, fmt.Errorf("%s is a directory, not a file", s.path.Shown)
	case "link":
		return nil, fmt.Errorf("%s is a symbolic link, not a file", s.path.Shown)
	default:
		return nil, fmt.Errorf("%s is not a file", s.path.Shown)
	}
	old, err := module.Read(ctx, h, s.path)
	if err != nil {
		return nil, err
	}
	lines := slices.Collect(strings.Lines(string(old)))
	var found []int
	for i, l := range lines {
		if s.re.MatchString(strings.TrimSuffix(l, "\n")) {
			found = append(found, i)
		}
	}
	switch {
	case s.absent && len(found) == 0:
		return nil, nil
	case !s.absent && len(found) > 1:
		return nil, fmt.Errorf("match %s matches %d lines in %s", s.match.Shown, len(found), s.path.Shown)
	case !s.absent && len(found) == 1 && strings.TrimSuffix(lines[found[0]], "\n") == s.line.Real:
		return nil, nil
	}
	var content []eval.Piece
	keep := func(i int) {
		content = append(content, eval.Piece{Text: lines[i]})
	}
	// end is the line end of the line: the one of the line that it
	// replaces.
	own := func(end string) {
		content = append(content, s.pieces...)
		content = append(content, eval.Piece{Text: end})
	}
	for i := range lines {
		switch {
		case !slices.Contains(found, i):
			keep(i)
		case !s.absent && strings.HasSuffix(lines[i], "\n"):
			own("\n")
		case !s.absent:
			own("")
		}
	}
	if !s.absent && len(found) == 0 {
		if len(lines) > 0 && !strings.HasSuffix(lines[len(lines)-1], "\n") {
			content = append(content, eval.Piece{Text: "\n"})
		}
		own("\n")
	}
	var plain strings.Builder
	for _, p := range content {
		plain.WriteString(p.Text)
	}

	// The file keeps its owner, group, and mode.
	file := helper.File{Path: s.path.Real, Content: []byte(plain.String()), Owner: strconv.Itoa(info.UID), Group: strconv.Itoa(info.GID),
		Mode: info.Mode, Validate: s.validate.Real, Limit: module.Limit("")}
	var under []string
	if s.validate.Real != "" {
		under = module.Labeled("validate", s.validate.Shown)
	}
	return &module.Change{
		Mark:  '~',
		Under: append(under, module.Diff(old, content, nil)...),
		After: &module.Written{Info: info, Content: file.Content},
		Apply: func(ctx context.Context, h module.Host) error {
			return module.Write(ctx, h, file, module.Shown{Path: s.path.Shown}, nil, nil)
		},
	}, nil
}
