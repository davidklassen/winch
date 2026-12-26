package module

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
)

// Hidden shows in place of a removed line that can hold a secret.
const Hidden = "(line hidden: may hold a secret)"

const noNewline = `\ No newline at end of file`

type line []eval.Piece

func lines(content []eval.Piece) []line {
	var out []line
	var cur line
	for _, p := range content {
		// A secret part without text is a part of the line around it.
		if p.Text == "" && p.Secret {
			cur = append(cur, p)
		}
		for part := range strings.SplitAfterSeq(p.Text, "\n") {
			if part == "" {
				continue
			}
			cur = append(cur, eval.Piece{Text: part, Secret: p.Secret})
			if strings.HasSuffix(part, "\n") {
				out = append(out, cur)
				cur = nil
			}
		}
	}
	if cur.real() != "" {
		out = append(out, cur)
	}
	return out
}

func hasSecret(content []eval.Piece) bool {
	return slices.ContainsFunc(content, func(p eval.Piece) bool { return p.Secret })
}

func (l line) real() string {
	var b strings.Builder
	for _, p := range l {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (l line) secret() bool {
	return slices.ContainsFunc(l, func(p eval.Piece) bool { return p.Secret })
}

func trimEnd(s string) string {
	return strings.TrimSuffix(strings.TrimSuffix(s, "\n"), "\r")
}

func (l line) shown() string {
	var b strings.Builder
	for i, p := range l {
		switch {
		case p.Secret:
			b.WriteString("(secret)")
		case i == len(l)-1:
			b.WriteString(trimEnd(p.Text))
		default:
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// fits tells whether old can be this line with other values of its
// secrets: the plain parts are equal, and a secret part matches any text.
// A line that is only a secret, or a secret and white space, fits no line.
func (l line) fits(old string) bool {
	var plain []string // the plain parts between the secret parts
	cur, only := "", true
	for _, p := range l {
		if p.Secret {
			plain = append(plain, cur)
			cur = ""
			continue
		}
		cur += p.Text
	}
	plain = append(plain, cur)
	for _, s := range plain {
		only = only && strings.TrimSpace(s) == ""
	}
	if len(plain) == 1 {
		return old == plain[0]
	}
	first, last := plain[0], plain[len(plain)-1]
	if only || len(old) < len(first)+len(last) || !strings.HasPrefix(old, first) || !strings.HasSuffix(old, last) {
		return false
	}
	old = old[len(first) : len(old)-len(last)]
	for _, s := range plain[1 : len(plain)-1] {
		i := strings.Index(old, s)
		if i < 0 {
			return false
		}
		old = old[i+len(s):]
	}
	return true
}

// Lines returns the lines of content as the plan shows them, and whether
// one of them holds a secret.
func Lines(content []eval.Piece) (shown []string, secret bool) {
	for _, l := range lines(content) {
		shown = append(shown, l.shown())
	}
	return shown, hasSecret(content)
}

func binary(content []byte) bool {
	return !utf8.Valid(content) || bytes.IndexByte(content, 0) >= 0
}

// Diff returns the lines that the plan shows for a change of the content
// of a file from old to content. rec is the record of the file, or nil.
func Diff(old []byte, content []eval.Piece, rec *Record) []string {
	a := slices.Collect(strings.Lines(string(old)))
	newLines := lines(content)
	b := make([]string, len(newLines))
	for i, l := range newLines {
		b[i] = l.real()
	}
	if binary(old) || binary([]byte(strings.Join(b, ""))) {
		return []string{"content (binary)"}
	}
	// A removed line can hold a secret that winch does not know.
	guarded := rec != nil || hasSecret(content)
	written := rec.Matches(old)
	removed := func(i int) string {
		switch {
		case !guarded:
			return trimEnd(a[i])
		case written:
			return rec.Lines[i]
		}
		for _, l := range newLines {
			if l.fits(a[i]) {
				return l.shown()
			}
		}
		return Hidden
	}

	ops := diff(a, b)
	// The removed lines, by the text that the plan shows for them: an
	// added line with a secret that looks like one of them, and is not
	// one of them, has another secret.
	gone := map[string][]string{}
	i := 0
	for _, op := range ops {
		if op == '-' {
			gone[removed(i)] = append(gone[removed(i)], a[i])
		}
		if op != '+' {
			i++
		}
	}

	var out []string
	i, j := 0, 0
	for k := 0; k < len(ops); {
		if ops[k] == ' ' {
			i, j, k = i+1, j+1, k+1
			continue
		}
		var minus, plus []string
		i0, j0 := i, j
		for ; k < len(ops) && ops[k] != ' '; k++ {
			if ops[k] == '-' {
				minus = append(minus, "-"+removed(i))
				if !strings.HasSuffix(a[i], "\n") {
					minus = append(minus, noNewline)
				}
				i++
				continue
			}
			text := newLines[j].shown()
			if olds := gone[text]; newLines[j].secret() && len(olds) > 0 && !slices.Contains(olds, b[j]) {
				text += " (secret value changed)"
			}
			plus = append(plus, "+"+text)
			if !strings.HasSuffix(b[j], "\n") {
				plus = append(plus, noNewline)
			}
			j++
		}
		out = append(out, fmt.Sprintf("@@ -%s +%s @@", span(i0, i-i0), span(j0, j-j0)))
		out = append(out, minus...)
		out = append(out, plus...)
	}
	return out
}

// span writes the lines of one side of a hunk as git diff does. start is
// the number of lines before the hunk.
func span(start, count int) string {
	switch count {
	case 0:
		return fmt.Sprintf("%d,0", start)
	case 1:
		return fmt.Sprint(start + 1)
	}
	return fmt.Sprintf("%d,%d", start+1, count)
}

// diff returns how a turns into b: for each step, ' ' keeps a line, '-'
// removes a line of a, and '+' adds a line of b. It is the algorithm of
// Myers, with the removed lines of a change before the added ones.
func diff(a, b []string) []byte {
	pre := 0
	for pre < len(a) && pre < len(b) && a[pre] == b[pre] {
		pre++
	}
	post := 0
	for post < len(a)-pre && post < len(b)-pre && a[len(a)-1-post] == b[len(b)-1-post] {
		post++
	}
	a, b = a[pre:len(a)-post], b[pre:len(b)-post]

	n, m := len(a), len(b)
	// v[off+k] is the furthest line of a on diagonal k.
	off := n + m + 1
	v := make([]int, 2*off+1)
	// trace[d] is v before round d, from diagonal -d to d: the part that
	// the round reads.
	var trace [][]int
	// down tells whether the path to diagonal k at round d comes from
	// diagonal k+1, by a line of b. at(k) is v on diagonal k.
	down := func(at func(int) int, d, k int) bool {
		return k == -d || (k != d && at(k-1) < at(k+1))
	}
	cur := func(k int) int { return v[off+k] }
search:
	for d := 0; d <= n+m; d++ {
		trace = append(trace, slices.Clone(v[off-d:off+d+1]))
		for k := -d; k <= d; k += 2 {
			var x int
			if down(cur, d, k) {
				x = v[off+k+1]
			} else {
				x = v[off+k-1] + 1
			}
			y := x - k
			for x < n && y < m && a[x] == b[y] {
				x, y = x+1, y+1
			}
			v[off+k] = x
			if x >= n && y >= m {
				break search
			}
		}
	}

	var mid []byte
	x, y := n, m
	for d, v := range slices.Backward(trace) {
		at := func(k int) int { return v[d+k] }
		k := x - y
		prevK := k - 1
		if down(at, d, k) {
			prevK = k + 1
		}
		prevX, prevY := 0, 0
		if d > 0 {
			prevX = at(prevK)
			prevY = prevX - prevK
		}
		for x > prevX && y > prevY {
			mid = append(mid, ' ')
			x, y = x-1, y-1
		}
		if d > 0 && x == prevX {
			mid = append(mid, '+')
		} else if d > 0 {
			mid = append(mid, '-')
		}
		x, y = prevX, prevY
	}
	slices.Reverse(mid)

	ops := slices.Repeat([]byte{' '}, pre)
	ops = append(ops, mid...)
	return append(ops, slices.Repeat([]byte{' '}, post)...)
}

// Write writes a file, and its record before it: when winch stops between
// the two, the file has a record that does not match it, and the plan
// hides its lines. rec is the record that the file has, and next the one
// that it gets. Either can be nil.
func Write(ctx context.Context, h Host, f helper.File, shown Shown, rec, next *Record) error {
	if next != nil && next != rec {
		if err := writeRecord(ctx, h, f.Path, next); err != nil {
			return err
		}
	}
	code, output, err := h.Write(ctx, f)
	if v, ok := errors.AsType[*ValidateError](err); ok {
		err = CommandError("validate", 0, output, LimitError(v.Err, ""))
	} else if err = WriteError(shown, err); err == nil {
		err = CommandError("validate", code, output, nil)
	}
	switch {
	case err == nil && next == nil && rec != nil:
		return deleteRecord(ctx, h, f.Path)
	case err == nil || next == nil || next == rec:
	// The file is the old one, so it gets its record back. The first
	// error is the one to show.
	case rec != nil:
		writeRecord(ctx, h, f.Path, rec) //nolint:errcheck // see above
	default:
		deleteRecord(ctx, h, f.Path) //nolint:errcheck // see above
	}
	return err
}

// Delete removes a file and its record. rec is the record that the file
// has, or nil.
func Delete(ctx context.Context, h Host, path Value, rec *Record) error {
	if err := Remove(ctx, h, path); err != nil || rec == nil {
		return err
	}
	return deleteRecord(ctx, h, path.Real)
}
