package value

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

// Load reads the YAML file at path, and the files that it includes. The
// output shows each path relative to root.
func Load(ctx context.Context, path, root string) (*Value, []error) {
	l := &loader{ctx: ctx, root: root, files: map[string]*Value{}}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, []error{fmt.Errorf("load %s: %w", path, err)}
	}
	v, err := l.file(abs)
	if ctx.Err() != nil {
		return nil, []error{ctx.Err()}
	}
	if err != nil {
		return nil, []error{fmt.Errorf("open %s: %w", Display(l.root, abs), err)}
	}
	errs := make([]error, len(l.errs))
	for i, e := range l.errs {
		errs[i] = e
	}
	return v, errs
}

// Parse reads data as YAML, such as the value of --set. It allows no tags.
// Its error has no position, because the caller shows the data.
func Parse(data string, pos Pos) (*Value, error) {
	l := &loader{noTags: true}
	f := &source{path: pos.Path, display: pos.File, lines: strings.Split(data, "\n")}
	v := l.parse([]byte(data), f)
	if len(l.errs) > 0 {
		return nil, errors.New(l.errs[0].Msg)
	}
	return v, nil
}

type loader struct {
	ctx    context.Context // stops the reading of files
	root   string
	noTags bool
	stack  []string          // the files that are being read, for !include cycles
	files  map[string]*Value // the files that are read, by path
	errs   []*Error
}

type source struct {
	path    string
	display string
	lines   []string
	aliases []*yaml.Node // the aliases that are being read, for cycles
}

// Display returns a path as the output shows it: relative to the root
// of the project.
func Display(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return rel
	}
	return path
}

func (l *loader) errorf(f *source, n *yaml.Node, format string, args ...any) {
	pos := Pos{File: f.display, Path: f.path, Line: n.Line, Col: n.Column}
	l.errs = append(l.errs, Errorf(pos, format, args...))
}

func (l *loader) file(path string) (*Value, error) {
	if err := l.ctx.Err(); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err
		}
		return nil, err
	}
	f := &source{path: path, display: Display(l.root, path), lines: strings.Split(string(data), "\n")}
	l.stack = append(l.stack, path)
	defer func() { l.stack = l.stack[:len(l.stack)-1] }()
	v := l.parse(data, f)
	l.files[path] = v
	return v, nil
}

func (l *loader) parse(data []byte, f *source) *Value {
	doc, err := Decode(data, Pos{File: f.display, Path: f.path})
	if err != nil {
		l.errs = append(l.errs, err)
	}
	if doc == nil {
		return &Value{Pos: err.Pos}
	}
	if len(doc.Content) == 0 {
		return &Value{Pos: Pos{File: f.display, Path: f.path, Line: 1, Col: 1}}
	}
	return l.node(doc.Content[0], f)
}

// Decode reads the YAML document of a file. pos names the file. With a
// second document in the file, it returns the first one and an error.
func Decode(data []byte, pos Pos) (*yaml.Node, *Error) {
	var doc yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(data))
	err := dec.Decode(&doc)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	if err != nil {
		msg := err.Error()
		if le, ok := errors.AsType[*yaml.LoadError](err); ok {
			pos.Line, pos.Col, msg = le.Mark.Line, le.Mark.Column, le.Message
			lines := strings.Split(string(data), "\n")
			if pos.Line >= 1 && pos.Line <= len(lines) {
				line := lines[pos.Line-1]
				indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
				if strings.Contains(indent, "\t") {
					msg = "tabs are not allowed for indentation in YAML. Use spaces."
				}
			}
		}
		return nil, Errorf(pos, "%s", msg)
	}
	var next yaml.Node
	if dec.Decode(&next) == nil {
		pos.Line, pos.Col = next.Line, next.Column
		return &doc, Errorf(pos, "a file can contain only one YAML document")
	}
	return &doc, nil
}

func (l *loader) node(n *yaml.Node, f *source) *Value {
	v := &Value{Pos: Pos{File: f.display, Path: f.path, Line: n.Line, Col: n.Column}}
	tag := n.Tag
	if n.Style&yaml.TaggedStyle == 0 {
		tag = ""
	}
	if strings.HasPrefix(tag, "!") && !strings.HasPrefix(tag, "!!") && l.noTags {
		l.errorf(f, n, "a --set value cannot have a tag")
		return v
	}

	switch n.Kind {
	case yaml.AliasNode:
		if slices.Contains(f.aliases, n.Alias) {
			l.errorf(f, n, "alias *%s refers to itself", n.Value)
			return v
		}
		f.aliases = append(f.aliases, n.Alias)
		defer func() { f.aliases = f.aliases[:len(f.aliases)-1] }()
		return l.node(n.Alias, f)

	case yaml.SequenceNode:
		if tag != "" && tag != "!!seq" {
			l.errorf(f, n, "%s cannot be used on a list", tag)
			return v
		}
		v.Kind = List
		v.List = []*Value{}
		for _, c := range n.Content {
			v.List = append(v.List, l.node(c, f))
		}
		return v

	case yaml.MappingNode:
		if tag != "" && tag != "!!map" {
			l.errorf(f, n, "%s cannot be used on a map", tag)
			return v
		}
		v.Kind = Map
		seen := map[string]int{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode {
				l.errorf(f, k, "a key must be a string, not %s", map[yaml.Kind]string{
					yaml.SequenceNode: "a list", yaml.MappingNode: "a map", yaml.AliasNode: "an alias"}[k.Kind])
				continue
			}
			if k.Tag == "!!merge" {
				l.errorf(f, k, "merge keys (<<) are not supported")
				continue
			}
			if k.Style&yaml.TaggedStyle != 0 {
				l.errorf(f, k, "the tag %s is not allowed on the key %s", k.Tag, k.Value)
				continue
			}
			if line, ok := seen[k.Value]; ok {
				l.errorf(f, k, "duplicate key %s, first defined at line %d", k.Value, line)
				continue
			}
			seen[k.Value] = k.Line
			v.Map = append(v.Map, Entry{
				Key:    k.Value,
				KeyPos: Pos{File: f.display, Path: f.path, Line: k.Line, Col: k.Column},
				Value:  l.node(n.Content[i+1], f),
			})
		}
		return v
	}

	switch tag {
	case "!include":
		return l.include(n, f)
	case "!expr", "!tpl", "!secret":
		v.Kind = map[string]Kind{"!expr": Expr, "!tpl": Tpl, "!secret": Secret}[tag]
		v.Str = n.Value
		v.TextCol = textCol(n, f)
		return v
	case "!!str":
		v.Kind = String
		v.Str = n.Value
		return v
	case "", "!!int", "!!float", "!!bool", "!!null":
	default:
		l.errorf(f, n, "unknown tag %s. Valid tags are !include, !expr, !tpl, and !secret.", tag)
		return v
	}
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		v.Kind = String
		v.Str = n.Value
		return v
	}
	if err := resolve(v, n.Value); err != nil {
		l.errorf(f, n, "%v", err)
	}
	return v
}

func (l *loader) include(n *yaml.Node, f *source) *Value {
	if n.Value == "" {
		l.errorf(f, n, "!include requires a path")
		return &Value{}
	}
	path := Pos{Path: f.path}.Join(n.Value)
	for i, p := range l.stack {
		if p == path {
			if i == len(l.stack)-1 {
				l.errorf(f, n, "!include %s includes itself", n.Value)
				return &Value{}
			}
			var chain []string
			for _, s := range l.stack[i:] {
				chain = append(chain, Display(l.root, s))
			}
			l.errorf(f, n, "!include %s includes itself: %s, %s", n.Value,
				strings.Join(chain, ", "), Display(l.root, path))
			return &Value{}
		}
	}
	if v, ok := l.files[path]; ok {
		return v
	}
	v, err := l.file(path)
	if err != nil {
		l.errorf(f, n, "open %s: %v", n.Value, err)
		return &Value{}
	}
	return v
}

// textCol returns the column where the text of a one-line tagged scalar
// starts, after the tag and an opening quote.
func textCol(n *yaml.Node, f *source) int {
	if strings.Contains(n.Value, "\n") || n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 ||
		n.Line < 1 || n.Line > len(f.lines) {
		return 0
	}
	line := []rune(f.lines[n.Line-1])
	i := n.Column - 1
	for i < len(line) && line[i] != ' ' && line[i] != '\t' {
		i++
	}
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	if n.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
		i++
	}
	return i + 1
}

var (
	intRe   = regexp.MustCompile(`^[-+]?[0-9]+$`)
	octRe   = regexp.MustCompile(`^0o[0-7]+$`)
	hexRe   = regexp.MustCompile(`^0x[0-9a-fA-F]+$`)
	floatRe = regexp.MustCompile(`^[-+]?(\.[0-9]+|[0-9]+(\.[0-9]*)?)([eE][-+]?[0-9]+)?$`)
	infRe   = regexp.MustCompile(`^[-+]?\.(inf|Inf|INF)$`)
	nanRe   = regexp.MustCompile(`^\.(nan|NaN|NAN)$`)
)

// resolve sets the kind of a plain scalar by the core schema of YAML 1.2, in
// which only true and false are booleans.
func resolve(v *Value, s string) error {
	switch s {
	case "", "~", "null", "Null", "NULL":
		v.Kind = Null
		return nil
	case "true", "false":
		v.Kind, v.Bool = Bool, s == "true"
		return nil
	}
	var err error
	var i int64
	switch {
	case intRe.MatchString(s):
		i, err = strconv.ParseInt(s, 10, 0)
	case octRe.MatchString(s):
		i, err = strconv.ParseInt(s[2:], 8, 0)
	case hexRe.MatchString(s):
		i, err = strconv.ParseInt(s[2:], 16, 0)
	case floatRe.MatchString(s):
		v.Kind = Float
		v.Float, err = strconv.ParseFloat(s, 64)
		return err
	case infRe.MatchString(s):
		v.Kind, v.Float = Float, math.Inf(1)
		if s[0] == '-' {
			v.Float = math.Inf(-1)
		}
		return nil
	case nanRe.MatchString(s):
		v.Kind, v.Float = Float, math.NaN()
		return nil
	default:
		v.Kind, v.Str = String, s
		return nil
	}
	if err != nil {
		return fmt.Errorf("number %s is too large", s)
	}
	v.Kind, v.Int = Int, int(i)
	return nil
}
