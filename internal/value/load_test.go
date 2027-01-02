package value

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// write creates files in a new directory and returns it.
func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, files map[string]string) (*Value, []string) {
	t.Helper()
	dir := write(t, files)
	v, errs := Load(t.Context(), filepath.Join(dir, "winch.yaml"), dir)
	var msgs []string
	for _, err := range errs {
		msgs = append(msgs, err.Error())
	}
	return v, msgs
}

// YAML: the load errors, each with its file, line, and column.
func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"duplicate key", map[string]string{"winch.yaml": "a: 1\nb: 2\na: 3\n"},
			[]string{"winch.yaml:3:1: duplicate key a, first defined at line 1"}},
		{"two documents", map[string]string{"winch.yaml": "a: 1\n---\nb: 2\n"},
			[]string{"winch.yaml:2:1: a file can contain only one YAML document"}},
		{"key with a tag", map[string]string{"winch.yaml": "vars: {!expr x: a}\n"},
			[]string{"winch.yaml:1:8: the tag !expr is not allowed on the key x"}},
		{"key not text", map[string]string{"winch.yaml": "{[a]: 1}\n"},
			[]string{"winch.yaml:1:2: a key must be a string, not a list"}},
		{"includes itself", map[string]string{"winch.yaml": "a: !include winch.yaml\n"},
			[]string{"winch.yaml:1:4: !include winch.yaml includes itself"}},
		{"merge key", map[string]string{"winch.yaml": "x: &a {k: 1}\ny:\n  <<: *a\n"},
			[]string{"winch.yaml:3:3: merge keys (<<) are not supported"}},
		{"syntax", map[string]string{"winch.yaml": "a: [1\n"},
			[]string{"winch.yaml:2:1: did not find expected ',' or ']'"}},
		{"tab", map[string]string{"winch.yaml": "a:\n\tb: 1\n"},
			[]string{"winch.yaml:2:1: tabs are not allowed for indentation in YAML. Use spaces."}},
		{"tab after a space", map[string]string{"winch.yaml": "a:\n \tb: 1\n"},
			[]string{"winch.yaml:2:2: tabs are not allowed for indentation in YAML. Use spaces."}},
		{"tab in a list", map[string]string{"winch.yaml": "a:\n  - x\n\t- y\n"},
			[]string{"winch.yaml:3:1: tabs are not allowed for indentation in YAML. Use spaces."}},
		{"tab in a block text", map[string]string{"winch.yaml": "a: |\n\tx\n"},
			[]string{"winch.yaml:2:1: tabs are not allowed for indentation in YAML. Use spaces."}},
		{"unknown tag", map[string]string{"winch.yaml": "a: !foo x\n"},
			[]string{"winch.yaml:1:4: unknown tag !foo. Valid tags are !include, !expr, !tpl, and !secret."}},
		{"tag on a map", map[string]string{"winch.yaml": "a: !expr {x: 1}\n"},
			[]string{"winch.yaml:1:4: !expr cannot be used on a map"}},
		{"file included twice", map[string]string{
			"winch.yaml": "a: !include x.yaml\nb: !include x.yaml\n",
			"x.yaml":     "[1\n"},
			[]string{"x.yaml:2:1: did not find expected ',' or ']'"}},
		{"include missing", map[string]string{"winch.yaml": "steps: !include site.yaml\n"},
			[]string{"winch.yaml:1:8: open site.yaml: no such file or directory"}},
		{"include cycle", map[string]string{
			"winch.yaml": "steps: !include a/x.yaml\n",
			"a/x.yaml":   "- !include ../winch.yaml\n"},
			[]string{"a/x.yaml:1:3: !include ../winch.yaml includes itself: winch.yaml, a/x.yaml, winch.yaml"}},
		{"error in an included file", map[string]string{
			"winch.yaml": "steps: !include site.yaml\n",
			"site.yaml":  "- a: 1\n  a: 2\n"},
			[]string{"site.yaml:2:3: duplicate key a, first defined at line 1"}},
		{"large number", map[string]string{"winch.yaml": "a: 99999999999999999999\n"},
			[]string{"winch.yaml:1:4: number 99999999999999999999 is too large"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := load(t, tt.files)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("errors\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// YAML: YAML 1.2, where only true and false are booleans.
func TestScalars(t *testing.T) {
	v, errs := load(t, map[string]string{"winch.yaml": `
yes: yes
no: off
t: true
f: false
caps: True
n: null
tilde: ~
empty:
int: 42
neg: -7
octal: 0644
o: 0o644
hex: 0xff
float: 1.5
exp: 1e3
inf: .inf
quoted: "42"
single: 'true'
str: !!str 12
text: hello world
version: 8.0
`})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	tests := []struct {
		key  string
		kind Kind
		want any
	}{
		{"yes", String, "yes"}, {"no", String, "off"}, {"t", Bool, true}, {"f", Bool, false},
		{"caps", String, "True"}, {"n", Null, nil}, {"tilde", Null, nil}, {"empty", Null, nil},
		{"int", Int, 42}, {"neg", Int, -7}, {"octal", Int, 644}, {"o", Int, 0o644},
		{"hex", Int, 255}, {"float", Float, 1.5}, {"exp", Float, 1000.0},
		{"inf", Float, math.Inf(1)}, {"quoted", String, "42"}, {"single", String, "true"},
		{"str", String, "12"}, {"text", String, "hello world"}, {"version", Float, 8.0},
	}
	for _, tt := range tests {
		x := v.Get(tt.key)
		if x == nil {
			t.Errorf("%s: missing", tt.key)
			continue
		}
		if x.Kind != tt.kind {
			t.Errorf("%s: kind %v, want %v", tt.key, x.Kind, tt.kind)
			continue
		}
		var got any
		switch x.Kind {
		case Bool:
			got = x.Bool
		case Int:
			got = x.Int
		case Float:
			got = x.Float
		case String:
			got = x.Str
		}
		if got != tt.want {
			t.Errorf("%s: %v, want %v", tt.key, got, tt.want)
		}
	}
}

// Project: !include stands for the content of a file, relative to the file
// that it is written in. YAML: anchors and aliases are allowed.
func TestInclude(t *testing.T) {
	v, errs := load(t, map[string]string{
		"winch.yaml":      "steps: !include site/steps.yaml\nbase: &b {k: 1}\ncopy: *b\n",
		"site/steps.yaml": "- recipe: !include ../recipes/x.yaml\n",
		"recipes/x.yaml":  "vars: {a: !expr vars.b + 1, t: !tpl 'x {{ y }}'}\n",
	})
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	r := v.Get("steps").List[0].Get("recipe")
	if r.Pos.File != "recipes/x.yaml" || r.Pos.Line != 1 || r.Pos.Col != 1 {
		t.Errorf("recipe at %v", r.Pos)
	}
	a := r.Get("vars").Get("a")
	if a.Kind != Expr || a.Str != "vars.b + 1" || a.Pos.Col != 11 || a.TextCol != 17 {
		t.Errorf("a = %+v", a)
	}
	tp := r.Get("vars").Get("t")
	if tp.Kind != Tpl || tp.Str != "x {{ y }}" || tp.TextCol != 38 {
		t.Errorf("t = %+v", tp)
	}
	if c := v.Get("copy"); c.Kind != Map || c.Get("k").Int != 1 {
		t.Errorf("copy = %+v", c)
	}
}

// Commands: the value of --set is read as YAML.
func TestParse(t *testing.T) {
	v, err := Parse("[1, two]", Pos{File: "--set"})
	if err != nil || v.Kind != List || v.List[1].Str != "two" {
		t.Errorf("got %+v, %v", v, err)
	}
	if _, err := Parse("!secret abc", Pos{File: "--set"}); err == nil ||
		err.Error() != "a --set value cannot have a tag" {
		t.Errorf("got %v", err)
	}
}

// Apply: Ctrl-C while winch reads the files stops the run.
func TestLoadStopped(t *testing.T) {
	dir := write(t, map[string]string{"winch.yaml": "a: !include b.yaml\n", "b.yaml": "1\n"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, errs := Load(ctx, filepath.Join(dir, "winch.yaml"), dir); len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Errorf("got %v", errs)
	}
}
