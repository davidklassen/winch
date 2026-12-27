// Package format formats a YAML file of a project. It changes the indent
// and the order of the keys of a step, and keeps the rest of each line.
package format

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"

	"github.com/davidklassen/winch/internal/value"
)

// Role is what a file, or a value in it, holds in the project.
type Role int

const (
	Other Role = iota
	Project
	Stages
	Stage
	Steps
	Step
	Recipe
	Handlers
)

var keyRoles = map[Role]map[string]Role{
	Project: {"steps": Steps, "stages": Stages, "handlers": Handlers},
	Stage:   {"steps": Steps},
	Step:    {"recipe": Recipe},
	Recipe:  {"steps": Steps, "handlers": Handlers},
}

var itemRoles = map[Role]Role{Stages: Stage, Steps: Step}

// Include is the path of an !include as it is written, and what the file
// holds.
type Include struct {
	Path string
	Role Role
}

const bom = "\ufeff"

// File formats the YAML in data. It returns the files that data includes.
// The error is a *value.Error with the line and the column in data.
func File(data []byte, role Role) ([]byte, []Include, error) {
	src := strings.TrimPrefix(string(data), bom)
	mark := data[:len(data)-len(src)]
	text, ends := split(src)
	docs, err := parse(src)
	if err != nil {
		return nil, nil, value.SyntaxError(err, value.Pos{}, text)
	}
	if len(docs) == 0 {
		return data, nil, nil
	}
	var found scan
	found.node(docs[0], role)

	l, err := newLayout(text, docs)
	if err != nil {
		return nil, nil, err
	}
	moved, err := l.reorder(found.steps)
	if err != nil {
		return nil, nil, err
	}
	if moved {
		docs, err := parse(join(l.text, ends))
		if err != nil {
			return nil, nil, errValues()
		}
		if l, err = newLayout(l.text, docs); err != nil {
			return nil, nil, err
		}
	}
	text, err = l.indent()
	if err != nil {
		return nil, nil, err
	}
	out := join(text, ends)
	if out == src {
		return data, found.includes, nil
	}
	after, err := parse(out)
	if err != nil || values(after) != values(docs) {
		return nil, nil, errValues()
	}
	return append(slices.Clone(mark), out...), found.includes, nil
}

func errValues() error {
	return value.Errorf(value.Pos{}, "fmt cannot format this file and keep its values")
}

func parse(src string) ([]*yaml.Node, error) {
	dec := yaml.NewDecoder(strings.NewReader(src))
	var docs []*yaml.Node
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, err
		}
		docs = append(docs, &doc)
	}
}

// values writes the values of docs as text. Two files with the same text
// decode to the same values: the order of the keys of a map does not
// count.
func values(docs []*yaml.Node) string {
	var b strings.Builder
	for _, d := range docs {
		writeValue(&b, d)
	}
	return b.String()
}

func writeValue(b *strings.Builder, n *yaml.Node) {
	fmt.Fprintf(b, "%d %d %q %q %q(", n.Kind, n.Style, n.Tag, n.Anchor, n.Value)
	if n.Kind == yaml.MappingNode {
		var pairs []string
		for i := 0; i+1 < len(n.Content); i += 2 {
			var p strings.Builder
			writeValue(&p, n.Content[i])
			writeValue(&p, n.Content[i+1])
			pairs = append(pairs, p.String())
		}
		slices.Sort(pairs)
		b.WriteString(strings.Join(pairs, ""))
	} else {
		for _, c := range n.Content {
			writeValue(b, c)
		}
	}
	b.WriteString(")")
}

var lineEnds = []string{"\r\n", "\n", "\r", "\u0085", "\u2028", "\u2029"}

// split cuts src into lines and their line ends, where the YAML parser
// starts a new line.
func split(src string) (text, ends []string) {
	start := 0
	for i := 0; i < len(src); i++ {
		for _, end := range lineEnds {
			if strings.HasPrefix(src[i:], end) {
				text = append(text, src[start:i])
				ends = append(ends, end)
				i += len(end) - 1
				start = i + 1
				break
			}
		}
	}
	if start < len(src) {
		text = append(text, src[start:])
		ends = append(ends, "")
	}
	return text, ends
}

func join(text, ends []string) string {
	var b strings.Builder
	for i, t := range text {
		b.WriteString(t)
		b.WriteString(ends[i])
	}
	return b.String()
}

// scan finds the steps and the includes of a file.
type scan struct {
	steps    []*yaml.Node // the steps written as a block, outer before inner
	includes []Include
}

func (r *scan) node(n *yaml.Node, role Role) {
	switch n.Kind {
	case yaml.DocumentNode:
		for _, c := range n.Content {
			r.node(c, role)
		}
	case yaml.ScalarNode:
		if n.Tag == "!include" && n.Value != "" {
			r.includes = append(r.includes, Include{n.Value, role})
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			r.node(c, itemRoles[role])
		}
	case yaml.MappingNode:
		if role == Step && n.Style&yaml.FlowStyle == 0 {
			r.steps = append(r.steps, n)
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			child := Steps
			if role != Handlers {
				child = keyRoles[role][n.Content[i].Value]
			}
			r.node(n.Content[i+1], child)
		}
	}
}

// level is the column of the keys of a block map or of the dashes of a
// block list: in the file, and as fmt writes it.
type level struct {
	old, new int
}

// entry is a key or a dash that starts an entry of a block map or list.
// old is its byte in the line.
type entry struct {
	level
	dash bool
}

const (
	notScalar = iota
	scalarText
	scalarTail // blank lines that the block scalar does not keep
)

// layout is what each line of a file holds.
type layout struct {
	text    []string
	entries [][]entry // the entries that start in the line, outer first
	levels  [][]level // for a line with entries: the levels down to its last entry
	scalar  []byte    // for a line of a block scalar: scalarText or scalarTail
	shift   []int     // for a line of a block scalar: the change of its indent
	err     error
}

func newLayout(text []string, docs []*yaml.Node) (*layout, error) {
	l := &layout{
		text:    text,
		entries: make([][]entry, len(text)),
		levels:  make([][]level, len(text)),
		scalar:  make([]byte, len(text)),
		shift:   make([]int, len(text)),
	}
	for _, d := range docs {
		for _, c := range d.Content {
			l.node(c, 0, nil)
		}
	}
	return l, l.err
}

// lineError is the error for a line whose keys and dashes fmt cannot
// place.
func lineError(line int, text string) error {
	pos := value.Pos{Line: line + 1, Col: indentOf(text) + 1}
	if strings.HasPrefix(strings.TrimLeft(text, " "), "?") {
		return value.Errorf(pos, "fmt cannot format a key written with ?")
	}
	return value.Errorf(pos, "fmt cannot format this line")
}

func (l *layout) fail(line int) {
	if l.err == nil {
		l.err = lineError(line, l.text[line])
	}
}

// offset returns the byte of the column col in line.
func offset(line string, col int) int {
	for i := range line {
		if col == 0 {
			return i
		}
		col--
	}
	return len(line)
}

func indentOf(line string) int {
	return len(line) - len(strings.TrimLeft(line, " "))
}

// node records the entries of the block n, whose keys or dashes fmt
// writes at the column col. chain holds the levels around n.
func (l *layout) node(n *yaml.Node, col int, chain []level) {
	block := n.Style&yaml.FlowStyle == 0
	switch {
	case n.Kind == yaml.MappingNode && block:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			line := k.Line - 1
			inner := l.enter(line, offset(l.text[line], k.Column-1), col, false, chain)
			l.node(n.Content[i+1], col+2, inner)
		}
	case n.Kind == yaml.SequenceNode && block:
		for _, c := range n.Content {
			line, at := l.dash(c)
			if at < 0 {
				l.fail(c.Line - 1)
				return
			}
			l.node(c, col+2, l.enter(line, at, col, true, chain))
		}
	case n.Kind == yaml.ScalarNode && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		l.block(n, chain)
	}
}

func (l *layout) enter(line, at, col int, dash bool, chain []level) []level {
	lv := level{old: at, new: col}
	l.entries[line] = append(l.entries[line], entry{lv, dash})
	// Each line keeps its chain, so append must copy.
	chain = append(slices.Clip(chain), lv)
	l.levels[line] = chain
	return chain
}

// dash finds the dash of the list item n. The parser gives the place of
// the item, not of its dash.
func (l *layout) dash(n *yaml.Node) (line, at int) {
	line = n.Line - 1
	t := l.text[line]
	before := strings.TrimRight(t[:offset(t, n.Column-1)], " \t")
	if strings.HasSuffix(before, "-") {
		return line, len(before) - 1
	}
	// The item starts in a line below its dash. Only comments and blank
	// lines can stand between the two.
	for line--; line >= 0; line-- {
		t = l.text[line]
		i := indentOf(t)
		if i == len(t) || t[i] == '#' {
			continue
		}
		at = -1
		for i < len(t) && t[i] == '-' && (i+1 == len(t) || t[i+1] == ' ' || t[i+1] == '\t') {
			at = i
			i += 1 + len(t[i+1:]) - len(strings.TrimLeft(t[i+1:], " \t"))
		}
		return line, at
	}
	return 0, -1
}

// block marks the lines of the block scalar n.
func (l *layout) block(n *yaml.Node, chain []level) {
	// The header follows the tag and the anchor of the scalar, which can
	// stand in lines above it.
	line := n.Line - 1
	rest := l.text[line][offset(l.text[line], n.Column-1):]
	for {
		rest = strings.TrimLeft(rest, " \t")
		if rest == "" || rest[0] == '#' {
			line++
			if line == len(l.text) {
				l.fail(n.Line - 1)
				return
			}
			rest = l.text[line]
			continue
		}
		if rest[0] != '&' && rest[0] != '!' {
			break
		}
		if i := strings.IndexAny(rest, " \t"); i >= 0 {
			rest = rest[i:]
		} else {
			rest = ""
		}
	}
	if rest[0] != '|' && rest[0] != '>' {
		l.fail(line)
		return
	}
	mark, keep := 0, false
	header, _, _ := strings.Cut(strings.ReplaceAll(rest[1:], "\t", " "), " ")
	for _, c := range header {
		if c >= '1' && c <= '9' {
			mark = int(c - '0')
		}
		keep = keep || c == '+'
	}

	// The text is indented by the indent mark, or else as its first line
	// is. It ends before the first line with less indent.
	parent := level{old: -1, new: -1}
	if len(chain) > 0 {
		parent = chain[len(chain)-1]
	}
	first := line + 1
	indent := max(parent.old, 0) + mark
	if mark == 0 {
		indent = parent.old + 1
		for _, t := range l.text[first:] {
			indent = max(indent, indentOf(t))
			if strings.Trim(t, " ") != "" {
				break
			}
		}
	}
	end := first
	hasText := false
	for end < len(l.text) && (strings.Trim(l.text[end], " ") == "" || indentOf(l.text[end]) >= indent) {
		hasText = hasText || strings.Trim(l.text[end], " ") != ""
		end++
	}
	// Without an indent mark, the text gets the indent of one level.
	shift := parent.new - parent.old
	if mark == 0 && hasText && len(chain) > 0 {
		shift = parent.new + 2 - indent
	}
	tail := end
	for !keep && tail > first && strings.Trim(l.text[tail-1], " ") == "" && len(l.text[tail-1]) <= indent {
		tail--
	}
	for i := first; i < end; i++ {
		l.shift[i] = shift
		l.scalar[i] = scalarText
		if i >= tail {
			l.scalar[i] = scalarTail
		}
	}
}

func spaces(n int) string {
	return strings.Repeat(" ", n)
}

// indent returns the lines with the indent of fmt.
func (l *layout) indent() ([]string, error) {
	// next[i] is the first line from i on with an entry.
	next := make([]int, len(l.text)+1)
	next[len(l.text)] = -1
	for i := len(l.text) - 1; i >= 0; i-- {
		next[i] = next[i+1]
		if len(l.entries[i]) > 0 {
			next[i] = i
		}
	}

	out := slices.Clone(l.text)
	prev := -1 // the last line with an entry
	for i, t := range l.text {
		es := l.entries[i]
		switch {
		case len(es) > 0:
			// The line starts with its entries: dashes, and then at most
			// one key.
			if strings.Trim(t[:es[0].old], " ") != "" {
				return nil, lineError(i, t)
			}
			for j := 1; j < len(es); j++ {
				if !es[j-1].dash || es[j].old < es[j-1].old+2 || strings.Trim(t[es[j-1].old+1:es[j].old], " \t") != "" {
					return nil, lineError(i, t)
				}
			}
			out[i] = spaces(es[0].new) + strings.Repeat("- ", len(es)-1) + t[es[len(es)-1].old:]
			prev = i
		case l.scalar[i] != notScalar:
			// A line of only spaces keeps a space, because the parser
			// counts such a line at the end of the file.
			if n := indentOf(t); t != "" {
				out[i] = spaces(max(n+l.shift[i], min(n, 1))) + t[n:]
			}
		case strings.Trim(t, " \t") == "":
		case t[0] == '%' || strings.HasPrefix(t, "---") || strings.HasPrefix(t, "..."):
			prev = -1
		default:
			n := indentOf(t)
			if nx := next[i]; t[n] == '#' && nx >= 0 && n == indentOf(l.text[nx]) {
				// A comment above an entry moves with it.
				out[i] = spaces(l.entries[nx][0].new) + t[n:]
			} else if prev >= 0 {
				// Any other line moves with the deepest level that it
				// is in.
				for _, lv := range slices.Backward(l.levels[prev]) {
					if lv.old <= n {
						out[i] = spaces(n+lv.new-lv.old) + t[n:]
						break
					}
				}
			}
		}
	}
	return out, nil
}

var keyRank = map[string]int{"name": 0, "vars": 2, "hosts": 3, "when": 4, "loop": 5, "on_change": 6}

// move is a new order for the keys of one step.
type move struct {
	order []int // the keys in their new order
	lines []int // the line of each key
	start []int // the first line that moves with each key
	end   int   // the last line of the step
	col   int   // the column of the keys
}

// reorder puts the keys of each step in the order of fmt. It reports
// whether it moved a line; the layout is then out of date.
func (l *layout) reorder(steps []*yaml.Node) (bool, error) {
	var moves []move
	for _, n := range steps {
		m, ok, err := l.findMove(n)
		if err != nil {
			return false, err
		}
		if ok {
			moves = append(moves, m)
		}
	}
	// A step in a step moves first, so that the lines of the outer step
	// are still where its move says.
	for _, m := range slices.Backward(moves) {
		l.moveKeys(m)
	}
	return len(moves) > 0, nil
}

// walk calls f for n and every node in it.
func walk(n *yaml.Node, f func(*yaml.Node)) {
	f(n)
	for _, c := range n.Content {
		walk(c, f)
	}
}

// findMove returns the move that puts the keys of the step n in order,
// when they are not.
func (l *layout) findMove(n *yaml.Node) (move, bool, error) {
	count := len(n.Content) / 2
	m := move{order: make([]int, count), lines: make([]int, count), start: make([]int, count)}
	rank := func(i int) int {
		k := n.Content[2*i]
		if r, ok := keyRank[k.Value]; ok && k.Kind == yaml.ScalarNode {
			return r
		}
		return 1
	}
	for i := range count {
		m.order[i] = i
		m.lines[i] = n.Content[2*i].Line - 1
	}
	slices.SortStableFunc(m.order, func(a, b int) int { return rank(a) - rank(b) })
	if slices.IsSorted(m.order) {
		return m, false, nil
	}

	// The first key can follow a dash. Every other key starts its line.
	es := l.entries[m.lines[0]]
	if len(es) == 0 || es[len(es)-1].dash {
		return m, false, nil
	}
	m.col = es[len(es)-1].old
	m.start[0] = m.lines[0]
	for len(es) == 1 && m.start[0] > 0 && l.between(m.start[0]-1, m.col) {
		m.start[0]--
	}
	for i := 1; i < count; i++ {
		line := m.lines[i]
		es := l.entries[line]
		if line <= m.lines[i-1] || len(es) != 1 || es[0].old != m.col || indentOf(l.text[line]) != m.col {
			return m, false, nil
		}
		// The comments and blank lines above a key move with it.
		m.start[i] = line
		for m.start[i]-1 > m.lines[i-1] && l.between(m.start[i]-1, m.col) {
			m.start[i]--
		}
	}

	// The step ends before the next entry that is not in it. The
	// comments and blank lines above that entry are not in the step.
	last := m.lines[count-1]
	depth := len(l.levels[last])
	m.end = len(l.text) - 1
	for i := last + 1; i < len(l.text); i++ {
		t := l.text[i]
		marker := l.scalar[i] == notScalar && (strings.HasPrefix(t, "---") || strings.HasPrefix(t, "..."))
		// A line can start several entries. Its first one counts.
		if marker || len(l.entries[i]) > 0 && len(l.levels[i])-len(l.entries[i]) < depth {
			m.end = i - 1
			break
		}
	}
	for m.end > last && l.between(m.end, m.col) {
		m.end--
	}

	// An alias must stay below its anchor.
	anchors := map[string]int{}
	for i := range count {
		for _, c := range n.Content[2*i : 2*i+2] {
			walk(c, func(c *yaml.Node) {
				if _, ok := anchors[c.Anchor]; !ok && c.Anchor != "" {
					anchors[c.Anchor] = i
				}
			})
		}
	}
	var err error
	for pos, i := range m.order {
		walk(n.Content[2*i+1], func(c *yaml.Node) {
			j, ok := anchors[c.Value]
			if c.Kind == yaml.AliasNode && ok && j < i && slices.Index(m.order, j) > pos && err == nil {
				first := n.Content[0]
				err = value.Errorf(value.Pos{Line: first.Line, Col: first.Column},
					"fmt cannot put %s above %s: the alias *%s would stand above its anchor",
					n.Content[2*i].Value, n.Content[2*j].Value, c.Value)
			}
		})
	}
	return m, err == nil, err
}

func (l *layout) comment(line int) bool {
	return l.scalar[line] == notScalar && strings.HasPrefix(strings.TrimLeft(l.text[line], " "), "#")
}

// between tells whether the line stands between two keys at col: a blank
// line, or a comment that is not deeper than the keys. A deeper comment
// belongs to the value above it.
func (l *layout) between(line, col int) bool {
	t := l.text[line]
	return l.scalar[line] != scalarText && strings.Trim(t, " \t") == "" ||
		l.comment(line) && indentOf(t) <= col
}

func (l *layout) moveKeys(m move) {
	// head is the indent of the first key, or the dash before it.
	head := l.text[m.lines[0]][:m.col]
	var out []string
	for pos, i := range m.order {
		end := m.end
		if i+1 < len(m.start) {
			end = m.start[i+1] - 1
		}
		lines := slices.Clone(l.text[m.start[i] : end+1])
		key := m.lines[i] - m.start[i]
		rest := lines[key][m.col:]
		lines[key] = spaces(m.col) + rest
		if pos == 0 {
			lines[key] = head + rest
			// A comment cannot follow the dash, so the comments above the
			// first key go above the dash.
			if strings.Trim(head, " ") != "" {
				for c := range key {
					if n := indentOf(lines[c]); n > indentOf(head) && n < len(lines[c]) {
						lines[c] = lines[c][n-indentOf(head):]
					}
				}
			}
		}
		out = append(out, lines...)
	}
	copy(l.text[m.start[0]:], out)
}
