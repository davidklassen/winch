// Package yamledit finds a value in the YAML files of a project and
// writes into the file that holds it. Every other byte of the file stays.
//
// A write puts new text in place of the bytes of the old value, or adds
// a line. The result is parsed again: it must be the old tree with the
// one change, and have the same comments. A write that fails this check
// is an error, so a file that this package reads wrong is never written.
package yamledit

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v4"

	"github.com/davidklassen/winch/internal/value"
)

type File struct {
	Path     string // the absolute path
	Display  string // the path as the output shows it
	data     []byte
	doc      *yaml.Node
	root     *yaml.Node // nil for a file without a value
	secrets  []*yaml.Node
	includes []*yaml.Node
}

func (f *File) pos(n *yaml.Node) value.Pos {
	return value.Pos{File: f.Display, Path: f.Path, Line: n.Line, Col: n.Column}
}

func (f *File) errorf(n *yaml.Node, format string, args ...any) error {
	return value.Errorf(f.pos(n), format, args...)
}

// ErrNoProject is the error of Find and Files when the directory has no
// winch.yaml.
var ErrNoProject = errors.New("winch.yaml not found in the current directory")

// reader reads each file of a project once.
type reader struct {
	dir   string
	files map[string]*File
}

func (r *reader) read(path string) (*File, error) {
	if f, ok := r.files[path]; ok {
		return f, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if pe, ok := errors.AsType[*fs.PathError](err); ok {
			err = pe.Err
		}
		return nil, err
	}
	f := &File{Path: path, Display: value.Display(r.dir, path), data: data}
	doc, verr := value.Decode(data, value.Pos{File: f.Display, Path: path})
	if verr != nil {
		return nil, verr
	}
	f.doc = doc
	if len(doc.Content) > 0 {
		f.root = doc.Content[0]
		f.walk(f.root)
	}
	r.files[path] = f
	return f, nil
}

func (r *reader) project() (*File, error) {
	f, err := r.read(filepath.Join(r.dir, "winch.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNoProject
	}
	if _, ok := errors.AsType[*value.Error](err); err != nil && !ok {
		return nil, fmt.Errorf("open winch.yaml: %w", err)
	}
	return f, err
}

// include reads the file that the !include at n names.
func (r *reader) include(f *File, n *yaml.Node) (*File, error) {
	if n.Value == "" {
		return nil, f.errorf(n, "!include requires a path")
	}
	inc, err := r.read(f.pos(n).Join(n.Value))
	if _, ok := errors.AsType[*value.Error](err); err != nil && !ok {
		return nil, f.errorf(n, "open %s: %v", n.Value, err)
	}
	return inc, err
}

func isInclude(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Style&yaml.TaggedStyle != 0 && n.Tag == "!include"
}

func isSecret(n *yaml.Node) bool {
	return n.Kind == yaml.ScalarNode && n.Style&yaml.TaggedStyle != 0 && n.Tag == "!secret"
}

// Target is the place of a path in the files of a project.
type Target struct {
	File   *File      // the file that holds the value, or gets it
	path   string     // the path, for messages
	at     string     // the path of the map that holds the last key
	m      *yaml.Node // the map that holds the last key
	name   string     // the last key
	value  *yaml.Node // nil when the last key is missing
	holder *yaml.Node // the key of m, when m has no key yet
	alias  error      // set when the path goes through an alias
}

// cursor is a node on the way down a path.
type cursor struct {
	f     *File
	n     *yaml.Node
	chain []string // the files that include f, and f
	alias error
}

// Find follows keys from winch.yaml in dir down to a value, for a write.
// The last key can be missing.
func Find(dir string, keys []string) (*Target, error) {
	return find(dir, keys, true)
}

// Read is Find for a caller that only reads the value.
func Read(dir string, keys []string) (*Target, error) {
	return find(dir, keys, false)
}

func find(dir string, keys []string, write bool) (*Target, error) {
	r := &reader{dir: dir, files: map[string]*File{}}
	f, err := r.project()
	if err != nil {
		return nil, err
	}
	if f.root == nil {
		return nil, value.Errorf(value.Pos{File: f.Display}, "the file is empty")
	}
	cur := cursor{f: f, n: f.root, chain: []string{f.Path}}
	t := &Target{path: pathText(keys)}
	var holder, held *yaml.Node // the last key that the path passed, and its value
	noKey := func(f *File, n *yaml.Node, at, key string) error {
		if write {
			return f.errorf(n, "%s has no key %s. Only the last key of a path is created, so add %s to %s first.", at, key, key, at)
		}
		return f.errorf(n, "%s has no key %s", at, key)
	}
	for i, key := range keys {
		at := pathText(keys[:i])
		if at == "" {
			at = f.Display
		}
		if cur, err = r.resolve(cur, at); err != nil {
			return nil, err
		}
		if cur.n.Kind == yaml.SequenceNode && isVars(keys[:i]) && len(cur.n.Content) > 0 {
			if cur, err = r.lastMap(cur, at, key); err != nil {
				return nil, err
			}
		}
		// A key without a value, and {}, are a map without keys.
		empty := cur.n.Tag == "!!null" && cur.n.Value == "" || cur.n.Kind == yaml.MappingNode && len(cur.n.Content) == 0
		switch {
		case empty && cur.n == held && i == len(keys)-1:
			t.File, t.m, t.name, t.at, t.alias, t.holder = cur.f, cur.n, key, at, cur.alias, holder
			return t, nil
		case empty && cur.n == held:
			// The parser gives a missing value the position of the next
			// token, so the error points at the key.
			return nil, noKey(cur.f, holder, at, key)
		case empty:
			return nil, noKey(cur.f, cur.n, at, key)
		case cur.n.Kind == yaml.SequenceNode:
			return nil, cur.f.errorf(cur.n, "%s is a list, and a path cannot select an entry of a list", at)
		case cur.n.Kind != yaml.MappingNode:
			return nil, cur.f.errorf(cur.n, "%s is not a map", at)
		case cur.n.Style&yaml.FlowStyle != 0:
			return nil, cur.f.errorf(cur.n, "%s is a map in flow style ({...}). Write each key on its own line, and run the command again.", at)
		}
		k, v, err := lookup(cur.f, cur.n, key)
		if err != nil {
			return nil, err
		}
		t.File, t.m, t.name, t.at, t.alias = cur.f, cur.n, key, at, cur.alias
		for j := i + 2; k == nil && j <= len(keys); j++ {
			dotted := strings.Join(keys[i:j], ".")
			if has, _, _ := lookup(cur.f, cur.n, dotted); has != nil {
				fixed := slices.Concat(keys[:i], []string{dotted}, keys[j:])
				return nil, cur.f.errorf(has, "%s has the key %s. Did you mean '%s'?", at, dotted, pathText(fixed))
			}
		}
		if k == nil && i < len(keys)-1 {
			return nil, noKey(cur.f, cur.n, at, key)
		}
		if k == nil {
			return t, nil
		}
		cur.n, holder, held = v, k, v
	}
	for isInclude(cur.n) {
		if cur, err = r.enter(cur); err != nil {
			return nil, err
		}
		t.File = cur.f
	}
	t.value = cur.n
	return t, nil
}

// isVars reports whether keys name the vars of the project, of a host,
// or of a group.
func isVars(keys []string) bool {
	switch len(keys) {
	case 1:
		return keys[0] == "vars"
	case 3:
		return (keys[0] == "hosts" || keys[0] == "groups") && keys[2] == "vars"
	}
	return false
}

// enter moves the cursor from an !include to the file that it names.
func (r *reader) enter(cur cursor) (cursor, error) {
	inc, err := r.include(cur.f, cur.n)
	if err != nil {
		return cur, err
	}
	if slices.Contains(cur.chain, inc.Path) {
		return cur, cur.f.errorf(cur.n, "!include %s includes itself", cur.n.Value)
	}
	if inc.root == nil {
		return cur, value.Errorf(value.Pos{File: inc.Display}, "the file is empty")
	}
	return cursor{f: inc, n: inc.root, chain: append(slices.Clone(cur.chain), inc.Path), alias: cur.alias}, nil
}

// resolve follows the includes and the aliases at the cursor. at names
// the place for messages.
func (r *reader) resolve(cur cursor, at string) (cursor, error) {
	for {
		switch {
		case isInclude(cur.n):
			var err error
			if cur, err = r.enter(cur); err != nil {
				return cur, err
			}
		case cur.n.Kind == yaml.AliasNode:
			if cur.alias == nil {
				cur.alias = cur.f.errorf(cur.n, "%s is the alias *%s, and a value cannot be written through an alias", at, cur.n.Value)
			}
			cur.n = cur.n.Alias
		default:
			return cur, nil
		}
	}
}

// lastMap returns the last map of a vars list that has key, or else the
// last entry of the list.
func (r *reader) lastMap(list cursor, at, key string) (cursor, error) {
	var last cursor
	for i, item := range slices.Backward(list.n.Content) {
		cur := list
		cur.n = item
		cur, err := r.resolve(cur, at)
		if err != nil {
			return cur, err
		}
		if i == len(list.n.Content)-1 {
			last = cur
		}
		if cur.n.Kind != yaml.MappingNode {
			continue
		}
		if k, _, _ := lookup(cur.f, cur.n, key); k != nil {
			return cur, nil
		}
	}
	return last, nil
}

func lookup(f *File, m *yaml.Node, key string) (k, v *yaml.Node, err error) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if c := m.Content[i]; c.Kind == yaml.ScalarNode && c.Value == key {
			if k != nil {
				return nil, nil, f.errorf(c, "duplicate key %s, first defined at line %d", key, k.Line)
			}
			k, v = c, m.Content[i+1]
		}
	}
	return k, v, nil
}

var plainKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]*$`)

// pathText writes keys as a path, such as hosts["db1.shop.com"].vars.x.
func pathText(keys []string) string {
	var b strings.Builder
	for i, k := range keys {
		switch {
		case !plainKey.MatchString(k):
			b.WriteString(`["` + k + `"]`)
		case i > 0:
			b.WriteString("." + k)
		default:
			b.WriteString(k)
		}
	}
	return b.String()
}

// Missing reports whether the last key of the path is not in the file.
func (t *Target) Missing() bool {
	return t.value == nil
}

func (t *Target) missing() error {
	return t.File.errorf(t.m, "%s has no key %s", t.at, t.name)
}

// Secret returns the text of the !secret at the path, and where it is.
func (t *Target) Secret() (string, value.Pos, error) {
	if t.value == nil {
		return "", value.Pos{}, t.missing()
	}
	n := t.value
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if !isSecret(n) {
		return "", value.Pos{}, t.File.errorf(t.value, "%s is not a !secret", t.path)
	}
	return n.Value, t.File.pos(t.value), nil
}

// Path returns the path as messages show it.
func (t *Target) Path() string {
	return t.path
}

// Writable returns the error of SetSecret that does not depend on the
// secret, so that a caller can know it before it asks for the value.
func (t *Target) Writable() error {
	f, n := t.File, t.value
	switch {
	case t.alias != nil:
		return t.alias
	case n == nil:
	case n.Kind == yaml.MappingNode:
		return f.errorf(n, "%s is a map. Give the path to one value in it.", t.path)
	case n.Kind == yaml.SequenceNode:
		return f.errorf(n, "%s is a list, and a list cannot be encrypted", t.path)
	case n.Kind != yaml.AliasNode && n.Anchor != "":
		return f.errorf(n, "%s has the anchor &%s, so an alias may refer to its value. Remove the anchor before you encrypt it.", t.path, n.Anchor)
	}
	return nil
}

// SetSecret returns the content of the file with the !secret at the
// path, in place of the value there or as a new key. text is the age
// file in base64.
func (t *Target) SetSecret(text string) ([]byte, error) {
	f, n := t.File, t.value
	if err := t.Writable(); err != nil {
		return nil, err
	}
	written := "!secret " + text
	if n == nil {
		secret := &yaml.Node{Kind: yaml.ScalarNode, Style: yaml.TaggedStyle, Tag: "!secret", Value: text}
		return f.addKey(t.m, t.holder, t.name, " "+written, secret)
	}
	start := f.offset(n)
	if start > 0 && f.data[start-1] == ':' {
		written = " " + written
	}
	n.Kind, n.Style, n.Tag, n.Value, n.Alias = yaml.ScalarNode, yaml.TaggedStyle, "!secret", text, nil
	out := f.replace(start, written)
	if out == nil {
		return nil, f.errorf(n, "cannot replace %s without rewriting the rest of the file. Write the value on one line.", t.path)
	}
	return out, nil
}

// replace returns the content of the file with written in place of the
// value that starts at start. It does not know where the value ends: it
// tries the places where a value can end, the nearest first, and takes
// the first where the file passes the check. A value of several lines
// ends before the first line that has no more indent than its own. It
// returns nil when no place passes.
func (f *File) replace(start int, written string) []byte {
	d := f.data
	line := bytes.LastIndexByte(d[:start], '\n') + 1
	indent := len(d[line:start]) - len(bytes.TrimLeft(d[line:start], " "))
	for at := start; ; {
		eol := len(d)
		if i := bytes.IndexByte(d[at:], '\n'); i >= 0 {
			eol = at + i
		}
		var ends []int
		for i := at; i < eol; i++ {
			comment := d[i] == '#' && i > start && (d[i-1] == ' ' || d[i-1] == '\t')
			if comment || strings.IndexByte(",]}", d[i]) >= 0 {
				ends = append(ends, start+len(bytes.TrimRight(d[start:i], " \t")))
			}
		}
		ends = append(ends, start+len(bytes.TrimRight(d[start:eol], " \t\r")))
		for _, end := range ends {
			if out := slices.Concat(d[:start], []byte(written), d[end:]); f.check(out) {
				return out
			}
		}
		for {
			if eol == len(d) {
				return nil
			}
			at = eol + 1
			rest := bytes.TrimLeft(d[at:], " ")
			if len(rest) > 0 && rest[0] != '\n' && rest[0] != '\r' {
				if len(d)-at-len(rest) <= indent {
					return nil
				}
				break
			}
			// A blank line can be inside a value.
			if eol = len(d); bytes.IndexByte(d[at:], '\n') >= 0 {
				eol = at + bytes.IndexByte(d[at:], '\n')
			}
		}
	}
}

// Texts returns the entries of the list at the path. A missing key has
// none.
func (t *Target) Texts() ([]string, error) {
	if t.value == nil {
		return nil, nil
	}
	list, err := t.list()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, c := range list.Content {
		for c.Kind == yaml.AliasNode {
			c = c.Alias
		}
		if c.Kind != yaml.ScalarNode {
			return nil, t.File.errorf(c, "an entry of %s is not a string", t.path)
		}
		out = append(out, c.Value)
	}
	return out, nil
}

func (t *Target) list() (*yaml.Node, error) {
	n := t.value
	for n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind != yaml.SequenceNode {
		return nil, t.File.errorf(t.value, "%s is not a list", t.path)
	}
	return n, nil
}

// Append returns the content of the file with text as the last entry of
// the list at the path. A missing key gets a list of this one entry.
func (t *Target) Append(text string) ([]byte, error) {
	f := t.File
	if t.alias != nil {
		return nil, t.alias
	}
	item := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: text}
	if t.value == nil {
		indent := strings.Repeat(" ", t.m.Content[0].Column-1)
		list := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: []*yaml.Node{item}}
		return f.addKey(t.m, nil, t.name, f.eol()+indent+"  - "+text, list)
	}
	if t.value.Kind == yaml.AliasNode {
		return nil, f.errorf(t.value, "%s is the alias *%s, and a value cannot be written through an alias", t.path, t.value.Value)
	}
	list, err := t.list()
	if err != nil {
		return nil, err
	}
	fail := f.errorf(list, "cannot add to %s without rewriting the rest of the file. Add %s by hand.", t.path, text)
	if list.Style&yaml.FlowStyle == 0 {
		last := list.Content[len(list.Content)-1]
		list.Content = append(list.Content, item)
		out := f.addLine(last.Line, list.Column-1, "- "+text)
		if out == nil {
			return nil, fail
		}
		return out, nil
	}
	if len(list.Content) > 0 {
		text = ", " + text
	}
	list.Content = append(list.Content, item)
	for at := f.offset(list); at < len(f.data); at++ {
		if f.data[at] != ']' {
			continue
		}
		if out := slices.Concat(f.data[:at], []byte(text), f.data[at:]); f.check(out) {
			return out, nil
		}
	}
	return nil, fail
}

// addKey returns the content of the file with a new last key in the
// block map m. text is what follows the colon of the key, and n the node
// of the value. For a map without keys, holder is the key that has the
// map as its value.
func (f *File) addKey(m, holder *yaml.Node, key, text string, n *yaml.Node) ([]byte, error) {
	written := key
	if !plainKey.MatchString(key) || slices.Contains([]string{"true", "false", "null"}, strings.ToLower(key)) {
		written = strconv.Quote(key)
	}
	last, indent := holder, 0
	if holder != nil {
		indent = holder.Column + 1
		if m.Kind == yaml.MappingNode {
			// Remove {}, so that the map can be a block map.
			at := f.offset(m)
			end := at + bytes.IndexByte(f.data[at:], '}') + 1
			f.data = slices.Concat(bytes.TrimRight(f.data[:at], " \t"), f.data[end:])
		}
		m.Kind, m.Tag, m.Style = yaml.MappingNode, "!!map", 0
	} else {
		last, indent = m.Content[len(m.Content)-2], m.Content[0].Column-1
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, n)
	out := f.addLine(last.Line, indent, written+":"+text)
	if out == nil {
		return nil, f.errorf(last, "cannot add the key %s without rewriting the rest of the file. Add it by hand.", key)
	}
	return out, nil
}

// addLine returns the content of the file with text as a new line at
// the given indent. It tries the place below the line after, then below
// each line that follows, and takes the first where the file passes the
// check. The search stops where a line with less indent ends the map or
// the list. It returns nil when no place passes.
func (f *File) addLine(after, indent int, text string) []byte {
	add := strings.Repeat(" ", indent) + text + f.eol()
	lines := bytes.SplitAfter(f.data, []byte("\n"))
	at := 0
	for _, l := range lines[:after] {
		at += len(l)
	}
	for i := after; ; i++ {
		// A new line before a line with more indent changes what that
		// line belongs to, so such a place cannot pass.
		last, less, fits := i == len(lines), false, true
		if !last {
			body := bytes.TrimLeft(lines[i], " ")
			isText := len(bytes.TrimSpace(body)) > 0 && body[0] != '#'
			less = isText && len(lines[i])-len(body) < indent
			fits = !isText || len(lines[i])-len(body) <= indent
		}
		if fits {
			if at > 0 && f.data[at-1] != '\n' {
				add = f.eol() + add
			}
			if out := slices.Concat(f.data[:at], []byte(add), f.data[at:]); f.check(out) {
				return out
			}
		}
		if last || less {
			return nil
		}
		at += len(lines[i])
	}
}

func (f *File) eol() string {
	if i := bytes.IndexByte(f.data, '\n'); i > 0 && f.data[i-1] == '\r' {
		return "\r\n"
	}
	return "\n"
}

// check reports whether data is the tree of the file as it is now, with
// the comments of the file.
func (f *File) check(data []byte) bool {
	doc, err := value.Decode(data, value.Pos{})
	if err != nil {
		return false
	}
	return same(f.doc, doc) && slices.Equal(comments(f.doc, nil), comments(doc, nil))
}

func same(a, b *yaml.Node) bool {
	if a.Kind != b.Kind || a.Tag != b.Tag || a.Value != b.Value || a.Anchor != b.Anchor || len(a.Content) != len(b.Content) {
		return false
	}
	for i := range a.Content {
		if !same(a.Content[i], b.Content[i]) {
			return false
		}
	}
	return true
}

// comments returns the comment lines below n, sorted. The parser can
// give a comment to another node after a write, so the order says
// nothing.
func comments(n *yaml.Node, out []string) []string {
	for _, c := range []string{n.HeadComment, n.LineComment, n.FootComment} {
		for line := range strings.SplitSeq(c, "\n") {
			// The parser keeps a blank line between two comments.
			if line != "" {
				out = append(out, line)
			}
		}
	}
	for _, c := range n.Content {
		out = comments(c, out)
	}
	if n.Kind == yaml.DocumentNode {
		slices.Sort(out)
	}
	return out
}

// offset returns where n starts in the file. The parser counts a column
// in characters, and ends a line at each of the line breaks of YAML 1.1.
func (f *File) offset(n *yaml.Node) int {
	at := 0
	for line := 1; line < n.Line && at < len(f.data); {
		r, size := utf8.DecodeRune(f.data[at:])
		at += size
		switch r {
		case '\r':
			if at < len(f.data) && f.data[at] == '\n' {
				at++
			}
			line++
		case '\n', '\u0085', '\u2028', '\u2029':
			line++
		}
	}
	for range n.Column - 1 {
		_, size := utf8.DecodeRune(f.data[at:])
		at += size
	}
	return at
}

// Files reads winch.yaml in dir and every file that it includes, each
// once, in the order of the includes.
func Files(dir string) ([]*File, error) {
	r := &reader{dir: dir, files: map[string]*File{}}
	f, err := r.project()
	if err != nil {
		return nil, err
	}
	files := []*File{f}
	for i := 0; i < len(files); i++ {
		f := files[i]
		for _, n := range f.includes {
			inc, err := r.include(f, n)
			if err != nil {
				return nil, err
			}
			if !slices.Contains(files, inc) {
				files = append(files, inc)
			}
		}
	}
	return files, nil
}

// walk collects the secrets of the file, and its includes.
func (f *File) walk(n *yaml.Node) {
	switch {
	case isSecret(n):
		f.secrets = append(f.secrets, n)
	case isInclude(n):
		f.includes = append(f.includes, n)
	}
	for _, c := range n.Content {
		f.walk(c)
	}
}

// Secret is a !secret in a file.
type Secret struct {
	Text string
	Pos  value.Pos
}

// Secrets returns each !secret in the file, in order.
func (f *File) Secrets() []Secret {
	var out []Secret
	for _, n := range f.secrets {
		out = append(out, Secret{Text: n.Value, Pos: f.pos(n)})
	}
	return out
}

// SetSecrets returns the content of the file with texts in place of the
// texts of its secrets, in the order of Secrets.
func (f *File) SetSecrets(texts []string) ([]byte, error) {
	// From the last one, so that a secret keeps its place in the file
	// until its turn.
	for i, n := range slices.Backward(f.secrets) {
		at := f.offset(n)
		start := at + bytes.Index(f.data[at:], []byte("!secret"))
		n.Value = texts[i]
		out := f.replace(start, "!secret "+texts[i])
		if out == nil {
			return nil, f.errorf(n, "cannot replace this !secret without rewriting the rest of the file. Write it on one line.")
		}
		f.data = out
	}
	return f.data, nil
}

// Write writes new content to the file. When winch is interrupted, the
// file is the old one or the new one, never a part of one.
func (f *File) Write(data []byte) error {
	// A rename would put a file in place of a symbolic link.
	file, err := filepath.EvalSymlinks(f.Path)
	var info fs.FileInfo
	if err == nil {
		info, err = os.Stat(file)
	}
	var tmp *os.File
	if err == nil {
		tmp, err = os.CreateTemp(filepath.Dir(file), ".winch-*")
	}
	if err == nil {
		defer func() { _ = os.Remove(tmp.Name()) }()
		_, err = tmp.Write(data)
		if err == nil {
			err = tmp.Chmod(info.Mode().Perm())
		}
		if err == nil {
			err = tmp.Sync()
		}
		if cerr := tmp.Close(); err == nil {
			err = cerr
		}
		if err == nil {
			err = os.Rename(tmp.Name(), file)
		}
	}
	// The path of the temporary file is no help in a message.
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok {
		err = le.Err
	}
	if err != nil {
		return fmt.Errorf("write %s: %w", f.Display, err)
	}
	return nil
}
