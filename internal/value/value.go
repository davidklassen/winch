// Package value reads the YAML files of a project into a tree of values that
// know their file, line, and column.
package value

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
)

// Pos is a position in a file of the project.
type Pos struct {
	File string // the path as the output shows it
	Path string // the absolute path
	Line int
	Col  int
}

func (p Pos) String() string {
	if p.Line == 0 {
		return p.File
	}
	return fmt.Sprintf("%s:%d:%d", p.File, p.Line, p.Col)
}

// Join returns path, relative to the folder of the file, as an absolute
// path.
func (p Pos) Join(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(filepath.Dir(p.Path), path)
}

// Kind is the kind of a value.
type Kind int

// The kinds of values.
const (
	Null Kind = iota
	Bool
	Int
	Float
	String
	List
	Map
	Expr   // !expr: Str holds the expression
	Tpl    // !tpl: Str holds the template
	Secret // !secret: Str holds the age file in base64
)

var kindNames = []string{"null", "a boolean", "a number", "a number", "text", "a list", "a map",
	"an !expr", "a !tpl", "a !secret"}

func (k Kind) String() string {
	return kindNames[k]
}

// Value is a YAML value with its tags resolved and its !include files read.
type Value struct {
	Pos   Pos
	Kind  Kind
	Bool  bool
	Int   int
	Float float64
	Str   string
	// TextCol is the column where the text of a one-line !expr or !tpl
	// starts, and 0 when the text spans lines.
	TextCol int
	List    []*Value
	Map     []Entry
}

// Entry is a key of a map and its value.
type Entry struct {
	Key    string
	KeyPos Pos
	Value  *Value
}

// Get returns the value of key in a map, or nil.
func (v *Value) Get(key string) *Value {
	for _, e := range v.Map {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

// Tagged tells whether the value is an !expr, a !tpl, or a !secret, whose
// type is known only when it is evaluated.
func (v *Value) Tagged() bool {
	return v.Kind == Expr || v.Kind == Tpl || v.Kind == Secret
}

// Describe names the value for a message, such as the number 3.
func (v *Value) Describe() string {
	switch v.Kind {
	case Bool:
		return fmt.Sprint(v.Bool)
	case Int:
		return fmt.Sprintf("the number %d", v.Int)
	case Float:
		return fmt.Sprintf("the number %v", v.Float)
	case String:
		return fmt.Sprintf("the text %q", v.Str)
	}
	return v.Kind.String()
}

// Error is a load error at a position.
type Error struct {
	Pos Pos
	Msg string
}

func (e *Error) Error() string {
	return e.Pos.String() + ": " + e.Msg
}

// Errorf returns an Error at pos.
func Errorf(pos Pos, format string, args ...any) *Error {
	return &Error{Pos: pos, Msg: fmt.Sprintf(format, args...)}
}

// Suggest returns the candidate closest to name, or "" when none is close.
// Close means at most a third of the letters differ, or one in a short name.
func Suggest(name string, candidates []string) string {
	best, bestDist := "", max(1, len(name)/3)+1
	for _, c := range candidates {
		if d := distance(name, c); d < bestDist {
			best, bestDist = c, d
		}
	}
	return best
}

// distance is the number of letters to insert, delete, replace, or swap with
// their neighbor to turn a into b.
func distance(a, b string) int {
	d := make([][]int, len(a)+1)
	for i := range d {
		d[i] = make([]int, len(b)+1)
		d[i][0] = i
	}
	for j := range d[0] {
		d[0][j] = j
	}
	for i := 1; i <= len(a); i++ {
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			d[i][j] = min(d[i-1][j]+1, d[i][j-1]+1, d[i-1][j-1]+cost)
			if i > 1 && j > 1 && a[i-1] == b[j-2] && a[i-2] == b[j-1] {
				d[i][j] = min(d[i][j], d[i-2][j-2]+1)
			}
		}
	}
	return d[len(a)][len(b)]
}

// Unknown returns the error for a key that is not one of keys.
func Unknown(pos Pos, key string, keys []string) *Error {
	if s := Suggest(key, keys); s != "" {
		return Errorf(pos, "unknown key %s; did you mean %s?", key, s)
	}
	return Errorf(pos, "unknown key %s; the keys are %s", key, And(slices.Sorted(slices.Values(keys))))
}

// And writes names as a list: "a", "a and b", "a, b, and c".
func And(names []string) string {
	if len(names) < 3 {
		return strings.Join(names, " and ")
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
}
