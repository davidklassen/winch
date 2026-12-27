package eval

import (
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

// Value is a value with its secret parts marked. The value is nil, a bool,
// an int, a float64, a string, a []any, or a map[string]any. Printed, it
// shows each secret part as (secret); Reveal gives the real value.
type Value struct {
	v any
	L *Label // nil when no part is secret
}

// NewValue returns v with the secret parts that l marks.
func NewValue(v any, l *Label) Value { return Value{v: v, L: l} }

// Reveal returns the real value, with its secrets. Only the code that sends
// it to a host, or that evaluates with it, calls Reveal.
func (v Value) Reveal() any { return v.v }

// GoString gives the same text as String, so that %#v shows no secret.
func (v Value) GoString() string { return v.String() }

// Format prints String for every verb, so that no verb shows a secret.
func (v Value) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, v.String()) }

// Secret is the plaintext of a secret. Printed, it shows (secret); Reveal
// gives the text.
type Secret struct{ text string }

func NewSecret(text string) Secret { return Secret{text} }

func (s Secret) Reveal() string { return s.text }

// String gives (secret), as GoString, Error, and Format do, so that no
// print of a Secret shows the plaintext.
func (s Secret) String() string { return "(secret)" }

func (s Secret) GoString() string { return "(secret)" }

// Error gives (secret), for a Secret that ends up in an error.
func (s Secret) Error() string { return "(secret)" }

func (s Secret) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "(secret)") }

// Label marks the secret parts of a value.
type Label struct {
	Secret bool              // the whole value is secret
	Keys   map[string]*Label // the entries of a map
	Elems  []*Label          // the elements of a list
	Each   *Label            // every element or entry that Keys or Elems do not name
	Pieces []Piece           // the text of a string, when part of it is secret
}

// Piece is a run of text that is either plain or secret.
type Piece struct {
	Text   string
	Secret bool
}

func (p Piece) Format(f fmt.State, _ rune) {
	if p.Secret {
		_, _ = io.WriteString(f, "(secret)")
		return
	}
	_, _ = io.WriteString(f, p.Text)
}

func SecretLabel() *Label { return &Label{Secret: true} }

// HasSecret reports whether any part of the value is secret. A nil
// label has no secret.
func (l *Label) HasSecret() bool {
	if l == nil {
		return false
	}
	if l.Secret || l.Each.HasSecret() {
		return true
	}
	for _, p := range l.Pieces {
		if p.Secret {
			return true
		}
	}
	for _, k := range l.Keys {
		if k.HasSecret() {
			return true
		}
	}
	return slices.ContainsFunc(l.Elems, (*Label).HasSecret)
}

// pieces splits the text of a value into plain and secret pieces.
// l.Pieces was made for one text, but an expression such as a ? b : c
// can give the label of b to the value of c. When l.Pieces does not
// join to text, the whole text is one piece, secret if l has a secret.
// So the returned pieces always join to text.
func (l *Label) pieces(text string) []Piece {
	if l != nil && l.Pieces != nil && join(l.Pieces) == text {
		return l.Pieces
	}
	return []Piece{{Text: text, Secret: l.HasSecret()}}
}

// whole returns a label that makes the whole value secret when any
// part of it is, or else nil.
func (l *Label) whole() *Label {
	if l.HasSecret() {
		return SecretLabel()
	}
	return nil
}

// key returns the label of the entry of a map with the key k.
func (l *Label) key(k string) *Label {
	if l == nil || l.Secret || l.Pieces != nil {
		return l.whole()
	}
	if x, ok := l.Keys[k]; ok {
		return x
	}
	return l.Each
}

// index returns the label of the element i of a list.
func (l *Label) index(i int) *Label {
	if l == nil || l.Secret || l.Pieces != nil {
		return l.whole()
	}
	if i >= 0 && i < len(l.Elems) {
		return l.Elems[i]
	}
	return l.Each
}

// elem returns a label that covers every element or entry.
func (l *Label) elem() *Label {
	if l == nil || l.Secret || l.Pieces != nil {
		return l.whole()
	}
	u := l.Each
	for _, x := range l.Elems {
		u = union(u, x)
	}
	for _, x := range l.Keys {
		u = union(u, x)
	}
	return u
}

// union returns a label that covers both a and b.
func union(a, b *Label) *Label {
	switch {
	case !a.HasSecret():
		return b
	case !b.HasSecret():
		return a
	case a.Secret || b.Secret || a.Pieces != nil || b.Pieces != nil:
		return SecretLabel()
	}
	u := &Label{Each: union(a.Each, b.Each)}
	if a.Keys != nil || b.Keys != nil {
		u.Keys = map[string]*Label{}
		for k := range a.Keys {
			u.Keys[k] = union(a.key(k), b.key(k))
		}
		for k := range b.Keys {
			u.Keys[k] = union(a.key(k), b.key(k))
		}
	}
	for i := range max(len(a.Elems), len(b.Elems)) {
		u.Elems = append(u.Elems, union(a.index(i), b.index(i)))
	}
	return u
}

// String returns the value with (secret) for each secret part.
func (v Value) String() string {
	var b strings.Builder
	render(&b, v.v, v.L)
	return b.String()
}

func render(b *strings.Builder, v any, l *Label) {
	switch {
	case l != nil && l.Secret:
		b.WriteString("(secret)")
		return
	case l != nil && l.Pieces != nil:
		for _, p := range l.pieces(fmt.Sprint(v)) {
			if p.Secret {
				b.WriteString("(secret)")
			} else {
				b.WriteString(p.Text)
			}
		}
		return
	}
	switch v := v.(type) {
	case nil:
		b.WriteString("null")
	case []any:
		b.WriteString("[")
		for i, x := range v {
			if i > 0 {
				b.WriteString(", ")
			}
			render(b, x, l.index(i))
		}
		b.WriteString("]")
	case map[string]any:
		b.WriteString("{")
		for i, k := range slices.Sorted(maps.Keys(v)) {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(k + ": ")
			render(b, v[k], l.key(k))
		}
		b.WriteString("}")
	default:
		fmt.Fprint(b, v)
	}
}

// Elems returns the elements of a list with their labels.
func (v Value) Elems() ([]Value, bool) {
	list, ok := v.v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]Value, len(list))
	for i, x := range list {
		out[i] = Value{v: x, L: v.L.index(i)}
	}
	return out, true
}

func (v Value) Pieces() ([]Piece, bool) {
	s, ok := v.v.(string)
	if !ok {
		return nil, false
	}
	return v.L.pieces(s), true
}
