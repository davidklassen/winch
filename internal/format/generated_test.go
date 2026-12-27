package format

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v4"
)

// gnode is a value of a generated file. A file renders in two layouts:
// with any indent and key order that YAML allows, and as fmt writes it.
// The two have the same lines in everything that fmt keeps.
type gnode struct {
	kind kind

	// A leaf is written as these lines.
	lead  string   // the space before first
	first string   // the text in the line of the key or the dash
	more  []gline  // the lines that follow
	inc   int      // the indent mark of a block scalar, or 0
	block []string // the lines of a block scalar, without its indent

	entries []gentry // of a mapping, a list, or a step
	after   []string // comment lines after the last entry
}

type kind int

const (
	leaf kind = iota // a value that is not a block map or a block list
	mapping
	list
	step // a mapping that is a step
)

// gline is a line at off columns right of its key or dash.
type gline struct {
	off  int
	text string
}

type gentry struct {
	above   []string // comment lines and blank lines above the entry
	key     string
	tail    string // what follows the key or the dash of a map or a list
	compact bool   // the value starts in the line of the dash
	value   *gnode
}

type gen struct {
	rng     *rand.Rand
	id      int
	anchors []string
	inStep  int
}

func (g *gen) n(k int) int { return g.rng.IntN(k) }

func (g *gen) next() int {
	g.id++
	return g.id
}

func (g *gen) comment() string {
	return fmt.Sprintf("# c%d ✓", g.next())
}

func (g *gen) above(blank bool) []string {
	var a []string
	for g.n(4) == 0 {
		if blank && g.n(3) == 0 {
			a = append(a, "")
		} else {
			a = append(a, g.comment())
		}
	}
	return a
}

func (g *gen) leaf() *gnode {
	id := g.next()
	n := &gnode{kind: leaf, lead: " "}
	switch g.n(17) {
	case 0:
	case 1:
		n.first = fmt.Sprintf("v%d", id)
	case 2:
		n.first = "8080"
		n.lead = "\t"
	case 3:
		n.first = fmt.Sprintf(`"q%d: # no"`, id)
		n.lead = "   "
	case 4:
		n.first = `'it''s'  ` + g.comment()
	case 5:
		n.first = fmt.Sprintf("héllo ✓ 日本 %d", id)
	case 6:
		n.first = fmt.Sprintf("!expr 'vars.x%d + 1' %s", id, g.comment())
	case 7:
		n.first = "!tpl '{{ vars.a }}'"
	case 8:
		n.first = "!secret YWdlLWVuY3J5cHRpb24="
	case 9:
		n.first = "{a: 1, b: [x, 'y']}"
	case 10:
		n.first = "[a,"
		n.more = []gline{{1 + g.n(4), "b,  " + g.comment()}, {1 + g.n(4), g.comment()}, {g.n(4), "{c: d,"}, {g.n(4), "e: f}]"}}
	case 11:
		n.first = fmt.Sprintf(`"one%d`, id)
		n.more = []gline{{1 + g.n(4), "# no comment"}, {0, ""}, {1 + g.n(4), `end\"" ` + g.comment()}}
	case 12:
		n.first = "'one"
		n.more = []gline{{1 + g.n(4), "two''"}, {1 + g.n(4), "three'"}}
	case 13:
		n.first = fmt.Sprintf("plain %d", id)
		n.more = []gline{{1 + g.n(4), "more:text"}, {1 + g.n(4), "end"}}
	case 14, 15:
		header := []string{"|", ">", "|-", "|+", ">+", "|2", ">1-", "!tpl |", "| " + g.comment()}[g.n(9)]
		if g.inStep > 0 {
			// A blank line after the text is part of it, so in the two
			// layouts of a step it would follow different keys. TestFile
			// has a step with such a text.
			header = strings.ReplaceAll(header, "+", "")
		}
		n.first = header
		if header[1:] == "2" || header[1:] == "1-" {
			n.inc = int(header[1] - '0')
			n.block = append(n.block, " lead")
		} else {
			n.block = append(n.block, fmt.Sprintf("line%d", id))
		}
		for _, l := range []string{"  deeper", "", "# no comment", "\ttab", "   ", "end"} {
			if g.n(2) == 0 {
				n.block = append(n.block, l)
			}
		}
		n.block = append(n.block, "last")
		if strings.Contains(header, "+") {
			n.block = append(n.block, slices.Repeat([]string{""}, g.n(3))...)
		}
	default:
		switch {
		case len(g.anchors) > 0 && g.n(2) == 0:
			n.first = "*" + g.anchors[g.n(len(g.anchors))]
		case g.inStep == 0:
			// fmt refuses a step where an alias would move above its
			// anchor (TestFileErrors), so a step gets no anchor.
			name := fmt.Sprintf("a%d", id)
			n.first = "&" + name + " anchored"
			g.anchors = append(g.anchors, name)
		}
	}
	return n
}

func (g *gen) node(depth int) *gnode {
	switch {
	case depth >= 4 || g.n(3) == 0:
		return g.leaf()
	case g.n(2) == 0:
		return g.mapping(depth)
	}
	n := &gnode{kind: list}
	for range 1 + g.n(4) {
		n.entries = append(n.entries, g.entry("", g.node(depth+1)))
	}
	n.after = g.after()
	return n
}

func (g *gen) after() []string {
	if g.n(5) == 0 {
		return []string{g.comment()}
	}
	return nil
}

func (g *gen) mapping(depth int) *gnode {
	n := &gnode{kind: mapping}
	keys := []string{"name", "on_change", "when", "vars", `"quoted key"`, "ключ", "steps"}
	g.rng.Shuffle(len(keys), func(i, j int) { keys[i], keys[j] = keys[j], keys[i] })
	for i := range 1 + g.n(4) {
		key := keys[i]
		if g.n(2) == 0 {
			key = fmt.Sprintf("k%d", g.next())
		}
		n.entries = append(n.entries, g.entry(key, g.node(depth+1)))
	}
	n.after = g.after()
	return n
}

// entry makes the entry of a map, or with no key, of a list.
func (g *gen) entry(key string, v *gnode) gentry {
	e := gentry{above: g.above(true), key: key, value: v}
	if v.kind == leaf {
		return e
	}
	if key == "" && g.n(3) != 0 {
		e.compact = true
		if v.kind != step {
			v.entries[0].above = nil
		}
		return e
	}
	switch g.n(6) {
	case 0:
		e.tail = " " + g.comment()
	case 1:
		e.tail = map[kind]string{mapping: " !!map", step: " !!map", list: " !!seq"}[v.kind]
	case 2:
		if g.inStep == 0 {
			name := fmt.Sprintf("a%d", g.next())
			e.tail = " &" + name
			g.anchors = append(g.anchors, name)
		}
	}
	return e
}

func (g *gen) steps(depth int) *gnode {
	n := &gnode{kind: list}
	for range 1 + g.n(3) {
		n.entries = append(n.entries, g.entry("", g.step(depth+1)))
	}
	return n
}

// step makes a step with its keys in the order of fmt.
func (g *gen) step(depth int) *gnode {
	g.inStep++
	defer func() { g.inStep-- }()
	n := &gnode{kind: step}
	add := func(key string, v *gnode) {
		n.entries = append(n.entries, gentry{above: g.above(false), key: key, value: v})
	}
	if g.n(2) == 0 {
		add("name", g.leaf())
	}
	if depth < 3 && g.n(5) == 0 {
		recipe := &gnode{kind: mapping}
		recipe.entries = append(recipe.entries, g.entry("steps", g.steps(depth+1)))
		if g.n(2) == 0 {
			handlers := &gnode{kind: mapping}
			handlers.entries = append(handlers.entries, g.entry("reload", g.steps(depth+1)))
			recipe.entries = append(recipe.entries, g.entry("handlers", handlers))
		}
		add("recipe", recipe)
	} else {
		add([]string{"pkg", "file", "cmd", "typo"}[g.n(4)], g.node(depth+1))
	}
	if g.n(3) == 0 {
		add("vars", g.mapping(depth+1))
	}
	for _, key := range []string{"hosts", "when", "loop", "on_change"} {
		if g.n(2) == 0 {
			add(key, g.node(3))
		}
	}
	n.after = g.after()
	return n
}

func (g *gen) project() *gnode {
	n := &gnode{kind: mapping}
	n.entries = append(n.entries, g.entry("name", g.leaf()), g.entry("vars", g.mapping(1)))
	if g.n(2) == 0 {
		n.entries = append(n.entries, g.entry("steps", g.steps(1)))
	} else {
		stages := &gnode{kind: list}
		for range 1 + g.n(2) {
			stage := &gnode{kind: mapping}
			stage.entries = append(stage.entries, g.entry("name", g.leaf()), g.entry("steps", g.steps(2)))
			stages.entries = append(stages.entries, g.entry("", stage))
		}
		n.entries = append(n.entries, g.entry("stages", stages))
	}
	handlers := &gnode{kind: mapping}
	handlers.entries = append(handlers.entries, g.entry("reload", g.steps(1)))
	n.entries = append(n.entries, g.entry("handlers", handlers))
	return n
}

// render writes a gnode as lines. Without rng, it writes them as fmt does.
type render struct {
	rng   *rand.Rand
	lines []string
}

func (r *render) line(col int, text string) {
	if text != "" {
		text = strings.Repeat(" ", col) + text
	}
	r.lines = append(r.lines, text)
}

// collection writes a map or a list at col. A compact one starts after
// head, the line of the dash that holds it.
func (r *render) collection(n *gnode, col int, head string, compact bool) {
	entries := n.entries
	if n.kind == step && r.rng != nil {
		entries = slices.Clone(entries)
		r.rng.Shuffle(len(entries), func(i, j int) { entries[i], entries[j] = entries[j], entries[i] })
		// A comment above the first key of a compact step is a comment
		// above the step, so only the first key of fmt can have one.
		if compact && len(entries[0].above) > 0 {
			i := slices.IndexFunc(entries, func(e gentry) bool { return e.key == n.entries[0].key })
			entries[0], entries[i] = entries[i], entries[0]
		}
	}
	for i, e := range entries {
		pre := strings.Repeat(" ", col)
		aboveCol := col
		if i == 0 && compact {
			pre = head
			aboveCol = len(head) - len(strings.TrimLeft(head, " "))
		}
		for _, a := range e.above {
			r.line(aboveCol, a)
		}
		mark := e.key + ":"
		if e.key == "" {
			mark = "-"
		}
		r.entry(pre+mark, col, e)
	}
	for _, a := range n.after {
		r.line(col, a)
	}
}

func (r *render) entry(line string, col int, e gentry) {
	v := e.value
	switch {
	case v.kind == leaf:
		if v.first != "" {
			line += v.lead + v.first
		}
		r.lines = append(r.lines, line)
		for _, m := range v.more {
			r.line(col+m.off, m.text)
		}
		indent := col + v.inc
		if v.inc == 0 {
			indent = col + 2
			if r.rng != nil {
				indent = col + 1 + r.rng.IntN(5)
			}
		}
		for _, b := range v.block {
			r.line(indent, b)
		}
	case e.compact:
		space := 1
		if r.rng != nil {
			space = 1 + r.rng.IntN(3)
		}
		r.collection(v, col+1+space, line+strings.Repeat(" ", space), true)
	default:
		r.lines = append(r.lines, line+e.tail)
		width := 2
		if r.rng != nil {
			width = 1 + r.rng.IntN(4)
			// A list can start in the column of its key.
			if e.key != "" && v.kind == list && len(v.after) == 0 && r.rng.IntN(3) == 0 {
				width = 0
			}
		}
		r.collection(v, col+width, "", false)
	}
}

// file makes a project file from seed: as it could be written, and as
// fmt must write it.
func file(seed uint64) (messy, formatted string) {
	g := &gen{rng: rand.New(rand.NewPCG(seed, 1))}
	root := g.project()
	// A comment after a list that starts in the column of its key
	// moves with the list: it can belong to either. TestFile has this
	// case.
	var drop func(n *gnode)
	drop = func(n *gnode) {
		for _, e := range n.entries {
			drop(e.value)
		}
		if len(n.entries) > 0 && n.entries[len(n.entries)-1].value.kind == list {
			n.after = nil
		}
	}
	drop(root)
	var top []string
	if g.n(3) == 0 {
		top = append(top, g.comment(), "")
	}
	if g.n(4) == 0 {
		top = append(top, "--- "+g.comment())
	}
	eol := []string{"\n", "\n", "\r\n"}[g.n(3)]
	last := []string{eol, eol, ""}[g.n(3)]
	if last == "" {
		// A text that is the last line of the file has no line end in
		// it, so it cannot move.
		root.entries = append(root.entries, g.entry("end", &gnode{kind: leaf, lead: " ", first: "true"}))
	}
	col := []int{0, 0, 3}[g.n(3)]
	text := func(r *render, col int) string {
		r.lines = slices.Clone(top)
		r.collection(root, col, "", false)
		return strings.Join(r.lines, eol) + last
	}
	return text(&render{rng: g.rng}, col), text(&render{}, 0)
}

// decode reads YAML as the values of Go, and as the text, tag, and anchor
// of each node.
func decode(t *testing.T, data string) (values []any, nodes []string) {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader([]byte(data)))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("%v:\n%s", err, data)
		}
		// A file with a duplicate key has no values of Go. Its nodes are
		// still compared.
		var v any
		if err := doc.Decode(&v); err != nil {
			v = nil
		}
		values = append(values, v)
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			nodes = append(nodes, fmt.Sprintf("%d %d %q %q %q", n.Kind, n.Style, n.Tag, n.Anchor, n.Value))
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&doc)
	}
	slices.Sort(nodes)
	return values, nodes
}

// fmt, what always holds: a generated file gets the indent and the key
// order of fmt, and keeps the rest of each line (rules 1 and 3). The
// formatted file does not change again (rule 2).
func TestGenerated(t *testing.T) {
	for seed := range uint64(1000) {
		messy, want := file(seed)
		got, _, err := File([]byte(messy), Project)
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, messy)
		}
		if string(got) != want {
			t.Fatalf("seed %d:\n%s\ngot\n%s\nwant\n%s", seed, messy, got, want)
		}
		values, nodes := decode(t, messy)
		gotValues, gotNodes := decode(t, string(got))
		if !reflect.DeepEqual(values, gotValues) || !slices.Equal(nodes, gotNodes) {
			t.Fatalf("seed %d: the values differ\n%s\ngot\n%s", seed, messy, got)
		}
		again, _, err := File(got, Project)
		if err != nil || string(again) != want {
			t.Fatalf("seed %d: the second run changes the file: %v\n%s\ngot\n%s", seed, err, want, again)
		}
	}
}

// fmt, what always holds: for any file, fmt fails, or the three rules
// hold.
func FuzzFile(f *testing.F) {
	for seed := range uint64(30) {
		messy, _ := file(seed)
		f.Add(messy, uint8(Project))
	}
	f.Add("- on_change: a\n  # c\n  name: b\n", uint8(Steps))
	f.Add("a:\n- |+\n   x\n\n- [b,\n c]\n--- >2\n   y\n", uint8(Other))
	f.Fuzz(func(t *testing.T, in string, role uint8) {
		role %= uint8(Handlers) + 1
		got, _, err := File([]byte(in), Role(role))
		if err != nil {
			return
		}
		values, nodes := decode(t, in)
		gotValues, gotNodes := decode(t, string(got))
		if !reflect.DeepEqual(values, gotValues) || !slices.Equal(nodes, gotNodes) {
			t.Fatalf("the values differ\n%q\ngot\n%q", in, got)
		}
		again, _, err := File(got, Role(role))
		if err != nil || !bytes.Equal(again, got) {
			t.Fatalf("the second run changes the file: %v\n%q\ngot\n%q\nthen\n%q", err, in, got, again)
		}
		// Each comment line and each blank line keeps its text. A line
		// that starts with # in a text is in the lists of both files.
		trivia := func(data string) (comments []string, blank int) {
			data = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u0085", "\n", "\u2028", "\n", "\u2029", "\n").Replace(data)
			for l := range strings.SplitSeq(data, "\n") {
				if s := strings.TrimLeft(l, " "); strings.HasPrefix(s, "#") {
					comments = append(comments, s)
				} else if strings.Trim(l, " \t") == "" {
					blank++
				}
			}
			slices.Sort(comments)
			return comments, blank
		}
		comments, blank := trivia(in)
		gotComments, gotBlank := trivia(string(got))
		if !slices.Equal(comments, gotComments) || blank != gotBlank {
			t.Fatalf("comments or blank lines differ\n%q\ngot\n%q", in, got)
		}
	})
}
