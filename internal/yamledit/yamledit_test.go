package yamledit

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// age stands for the base64 of an age file.
const age = "YWdlLWVuY3J5cHRpb24ub3JnL3YxCg=="

func project(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, "proj", name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "proj")
}

// Secrets: the value at the path is replaced. When only the last key is
// missing, it is added. The file keeps its comments and layout.
func TestSetSecret(t *testing.T) {
	tests := []struct {
		name string
		keys []string
		in   string
		want string
	}{
		{"replace a plain value", []string{"vars", "pw"},
			"name: a\nvars:\n  pw: old\n  port: 80\n",
			"name: a\nvars:\n  pw: !secret " + age + "\n  port: 80\n"},
		{"replace a secret, keep the comment", []string{"vars", "pw"},
			"# top\nvars:\n\n  pw:   !secret b2xk   # the database\n\n  port: 80 # http\n",
			"# top\nvars:\n\n  pw:   !secret " + age + "   # the database\n\n  port: 80 # http\n"},
		{"replace a double quoted value", []string{"vars", "pw"},
			"vars:\n  pw: \"a # \\\" b\" # c\n",
			"vars:\n  pw: !secret " + age + " # c\n"},
		{"replace a single quoted value", []string{"vars", "pw"},
			"vars:\n  pw: 'it''s # x' # c\nsteps: []\n",
			"vars:\n  pw: !secret " + age + " # c\nsteps: []\n"},
		{"replace a block scalar", []string{"vars", "cert"},
			"vars:\n  cert: |\n    line 1\n\n    line 2\n\n  # after\n  port: 80\n",
			"vars:\n  cert: !secret " + age + "\n\n  # after\n  port: 80\n"},
		{"replace a block scalar with an indent in its header", []string{"vars", "cert"},
			"vars:\n  cert: |2-\n      line 1\n    line 2\nsteps: []\n",
			"vars:\n  cert: !secret " + age + "\nsteps: []\n"},
		{"replace a plain value of two lines", []string{"vars", "pw"},
			"vars:\n  pw: one\n    two # c\n  port: 80\n",
			"vars:\n  pw: !secret " + age + " # c\n  port: 80\n"},
		{"replace a value without text", []string{"vars", "pw"},
			"vars:\n  pw:\n  port: 80\n",
			"vars:\n  pw: !secret " + age + "\n  port: 80\n"},
		{"replace an alias", []string{"vars", "pw"},
			"vars:\n  a: &x one\n  pw: *x\n",
			"vars:\n  a: &x one\n  pw: !secret " + age + "\n"},
		{"replace in a file with CR LF", []string{"vars", "pw"},
			"vars:\r\n  pw: old\r\n  port: 80\r\n",
			"vars:\r\n  pw: !secret " + age + "\r\n  port: 80\r\n"},
		{"a key in brackets", []string{"hosts", "db1.shop.com", "vars", "x"},
			"hosts:\n  \"db1.shop.com\":\n    vars:\n      x: 1\n  db2.shop.com: {}\n",
			"hosts:\n  \"db1.shop.com\":\n    vars:\n      x: !secret " + age + "\n  db2.shop.com: {}\n"},
		{"add the last key", []string{"vars", "pw"},
			"vars:\n  port: 80 # http\n\n# the steps\nsteps: []\n",
			"vars:\n  port: 80 # http\n  pw: !secret " + age + "\n\n# the steps\nsteps: []\n"},
		{"add after a nested map", []string{"vars", "pw"},
			"vars:\n  env:\n    A: 1\n    B: |\n      text\n\n  # end\nsteps: []\n",
			"vars:\n  env:\n    A: 1\n    B: |\n      text\n  pw: !secret " + age + "\n\n  # end\nsteps: []\n"},
		{"add at the end of a file without a line end", []string{"vars", "env", "KEY"},
			"vars:\n  env:\n    A: 1",
			"vars:\n  env:\n    A: 1\n    KEY: !secret " + age + "\n"},
		{"add the first key of a key without a value", []string{"vars", "pw"},
			"vars: # shared\nname: a\n",
			"vars: # shared\n  pw: !secret " + age + "\nname: a\n"},
		{"add the first key at the end of a file without a line end", []string{"hosts", "web1", "vars", "pw"},
			"hosts:\r\n  web1:\r\n    vars:",
			"hosts:\r\n  web1:\r\n    vars:\r\n      pw: !secret " + age + "\r\n"},
		{"add the first key of {}", []string{"vars", "pw"},
			"vars: {} # none\n\n# the name\nname: a\n",
			"vars: # none\n  pw: !secret " + age + "\n\n# the name\nname: a\n"},
		{"add a key that needs quotes", []string{"vars", "env", "a: b"},
			"vars:\n  env:\n    A: 1\n",
			"vars:\n  env:\n    A: 1\n    \"a: b\": !secret " + age + "\n"},
		{"add in a file with CR LF", []string{"vars", "pw"},
			"vars:\r\n  port: 80\r\nsteps: []\r\n",
			"vars:\r\n  port: 80\r\n  pw: !secret " + age + "\r\nsteps: []\r\n"},
		{"add to a map in a list of vars", []string{"vars", "pw"},
			"vars:\n  - a: 1\n  - b: 2\n    c: 3\nsteps: []\n",
			"vars:\n  - a: 1\n  - b: 2\n    c: 3\n    pw: !secret " + age + "\nsteps: []\n"},
		{"the last map of a list of vars that sets the value", []string{"vars", "pw"},
			"vars:\n  - pw: 1\n  - pw: 2\n    c: 3\n  - d: 4\n",
			"vars:\n  - pw: 1\n  - pw: !secret " + age + "\n    c: 3\n  - d: 4\n"},
		{"a list of vars of a host", []string{"hosts", "h1", "vars", "env", "K"},
			"hosts:\n  h1:\n    vars:\n      - env:\n          K: 1\n      - other: 2\n",
			"hosts:\n  h1:\n    vars:\n      - env:\n          K: !secret " + age + "\n      - other: 2\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := project(t, map[string]string{"winch.yaml": tt.in})
			target, err := Find(dir, tt.keys)
			if err != nil {
				t.Fatal(err)
			}
			got, err := target.SetSecret(age)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
			if target.File.Display != "winch.yaml" {
				t.Errorf("file %s", target.File.Display)
			}
		})
	}
}

// Secrets: through an !include, the path goes on in that file, and winch
// writes there. In a vars that is a list of maps, the path means the last
// map that sets the value, and a value that no map sets goes into the
// last map.
func TestSetSecretThroughInclude(t *testing.T) {
	files := map[string]string{
		"winch.yaml":     "name: a\nvars:\n  - !include ../common.yaml\n  - !include local.yaml\nhosts: !include hosts.yaml\n",
		"../common.yaml": "# shared\nenvfiles:\n  conva:\n    KEY: old # rotate in March\n",
		"local.yaml":     "domain: staging.shop.com\n",
		"hosts.yaml":     "h1:\n  vars: !include h1/vars.yaml\n",
		"h1/vars.yaml":   "a: 1\n",
	}
	tests := []struct {
		keys    []string
		file    string
		missing bool
		want    string
	}{
		{[]string{"vars", "envfiles", "conva", "KEY"}, "../common.yaml", false,
			"# shared\nenvfiles:\n  conva:\n    KEY: !secret " + age + " # rotate in March\n"},
		{[]string{"vars", "envfiles", "conva", "NEW"}, "../common.yaml", true,
			"# shared\nenvfiles:\n  conva:\n    KEY: old # rotate in March\n    NEW: !secret " + age + "\n"},
		{[]string{"vars", "domain"}, "local.yaml", false, "domain: !secret " + age + "\n"},
		{[]string{"vars", "pw"}, "local.yaml", true, "domain: staging.shop.com\npw: !secret " + age + "\n"},
		{[]string{"hosts", "h1", "vars", "a"}, "h1/vars.yaml", false, "a: !secret " + age + "\n"},
	}
	for _, tt := range tests {
		t.Run(strings.Join(tt.keys, "."), func(t *testing.T) {
			dir := project(t, files)
			target, err := Find(dir, tt.keys)
			if err != nil {
				t.Fatal(err)
			}
			if target.File.Display != tt.file || target.Missing() != tt.missing {
				t.Errorf("file %s, missing %v", target.File.Display, target.Missing())
			}
			got, err := target.SetSecret(age)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
		})
	}
}

// Secrets: the file keeps its comments and layout, even when a line
// ends with another character than a line feed. The parser counts those
// lines too.
func TestSetSecretLineBreaks(t *testing.T) {
	for _, br := range []string{"\r", "\r\n", "\u0085", "\u2028", "\u2029"} {
		in := "vars:\n  a: \"x" + br + "  y\"\n  pw: old\n"
		dir := project(t, map[string]string{"winch.yaml": in})
		target, err := Find(dir, []string{"vars", "pw"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := target.SetSecret(age)
		if want := strings.Replace(in, "old", "!secret "+age, 1); err != nil || string(got) != want {
			t.Errorf("%q: got %q, %v", br, got, err)
		}
	}
}

// Secrets: a value that is a whole file is replaced in that file. The
// end mark of the document stays.
func TestSetSecretWholeFile(t *testing.T) {
	for in, want := range map[string]string{
		"old\n":                     "!secret " + age + "\n",
		"# a key\none\n two\n...\n": "# a key\n!secret " + age + "\n...\n",
		"--- |\n  text\n...\n":      "--- !secret " + age + "\n...\n",
	} {
		dir := project(t, map[string]string{"winch.yaml": "vars:\n  x: !include x.yaml\n", "x.yaml": in})
		target, err := Find(dir, []string{"vars", "x"})
		if err != nil {
			t.Fatal(err)
		}
		got, err := target.SetSecret(age)
		if err != nil || string(got) != want || target.File.Display != "x.yaml" {
			t.Errorf("%q: got %q, %v", in, got, err)
		}
	}
}

// Secrets: a missing key that is not the last one is an error. A flow map
// on the path is an error that says to write it as a block map. A file
// that winch cannot write and keep is an error.
func TestFindErrors(t *testing.T) {
	tests := []struct {
		keys []string
		in   string
		want string
	}{
		{[]string{"vars", "env", "KEY"}, "name: a\nvars:\n  port: 80\n",
			"winch.yaml:3:3: vars has no key env. Only the last key of a path is created, so add env to vars first."},
		{[]string{"vars", "pw"}, "name: a\n",
			"winch.yaml:1:1: winch.yaml has no key vars. Only the last key of a path is created, so add vars to winch.yaml first."},
		{[]string{"hosts", "web1", "vars", "x"}, "hosts:\n  web1:\nname: a\n",
			"winch.yaml:2:3: hosts.web1 has no key vars. Only the last key of a path is created, so add vars to hosts.web1 first."},
		{[]string{"hosts", "db1", "shop", "com", "vars", "x"}, "hosts:\n  db1.shop.com:\n",
			`winch.yaml:2:3: hosts has the key db1.shop.com. Did you mean 'hosts["db1.shop.com"].vars.x'?`},
		{[]string{"vars", "a", "b"}, "vars:\n  a.b: 1\n",
			`winch.yaml:2:3: vars has the key a.b. Did you mean 'vars["a.b"]'?`},
		{[]string{"vars", "env", "KEY"}, "vars:\n  env: {KEY: x}\n",
			"winch.yaml:2:8: vars.env is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"vars", "pw"}, "vars: {pw: x}\n",
			"winch.yaml:1:7: vars is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"vars", "pw"}, "{vars: {pw: x}}\n",
			"winch.yaml:1:1: winch.yaml is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"vars", "pw"}, "vars:\n  - {a: 1}\n",
			"winch.yaml:2:5: vars is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"vars", "port", "x"}, "vars:\n  port: 80\n",
			"winch.yaml:2:9: vars.port is not a map"},
		{[]string{"steps", "cmd"}, "steps:\n  - cmd: {command: x}\n",
			"winch.yaml:2:3: steps is a list, and a path cannot select an entry of a list"},
		{[]string{"vars", "pw"}, "vars: !include missing.yaml\n",
			"winch.yaml:1:7: open missing.yaml: no such file or directory"},
		{[]string{"vars", "pw"}, "vars: !include winch.yaml\n",
			"winch.yaml:1:7: !include winch.yaml includes itself"},
		{[]string{"vars", "pw"}, "vars:\n  pw: 1\n  pw: 2\n",
			"winch.yaml:3:3: duplicate key pw, first defined at line 2"},
		{[]string{"vars", "pw"}, "vars:\n  pw: [1\n",
			"winch.yaml:3:1: did not find expected ',' or ']'"},
		{[]string{"vars", "pw"}, "",
			"winch.yaml: the file is empty"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			dir := project(t, map[string]string{"winch.yaml": tt.in})
			_, err := Find(dir, tt.keys)
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v\nwant %s", err, tt.want)
			}
		})
	}
}

// Secrets: a file that winch cannot write and keep is an error that
// changes nothing.
func TestSetSecretErrors(t *testing.T) {
	tests := []struct {
		keys []string
		in   string
		want string
	}{
		{[]string{"vars", "env"}, "vars:\n  env:\n    A: 1\n",
			"winch.yaml:3:5: vars.env is a map. Give the path to one value in it."},
		{[]string{"vars", "list"}, "vars:\n  list: [1, 2]\n",
			"winch.yaml:2:9: vars.list is a list, and a list cannot be encrypted"},
		{[]string{"vars", "pw"}, "vars:\n  pw: &p old\n  other: *p\n",
			"winch.yaml:2:7: vars.pw has the anchor &p, so an alias may refer to its value. Remove the anchor before you encrypt it."},
		{[]string{"vars", "pw"}, "vars:\n  pw: | # the cert\n    text\n",
			"winch.yaml:2:7: cannot replace vars.pw without rewriting the rest of the file. Write the value on one line."},
		{[]string{"vars", "pw"}, "vars:\n  pw: \"two\n  lines\"\n",
			"winch.yaml:2:7: cannot replace vars.pw without rewriting the rest of the file. Write the value on one line."},
		{[]string{"vars", "env", "KEY"}, "base: &b\n  KEY: 1\nvars:\n  env: *b\n",
			"winch.yaml:4:8: vars.env is the alias *b, and a value cannot be written through an alias"},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			dir := project(t, map[string]string{"winch.yaml": tt.in})
			target, err := Find(dir, tt.keys)
			if err == nil {
				_, err = target.SetSecret(age)
			}
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v\nwant %s", err, tt.want)
			}
		})
	}
}

// Secrets: decrypt reads the secret at the path, even through an alias.
func TestSecret(t *testing.T) {
	dir := project(t, map[string]string{"winch.yaml": "vars:\n  pw: &p !secret |\n    YWdl\n    LWVu\n  copy: *p\n  port: 80\n  env: {K: !secret YWdl}\n"})
	for _, tt := range []struct {
		keys []string
		want string
		err  string
	}{
		{[]string{"vars", "pw"}, "YWdl\nLWVu\n", ""},
		{[]string{"vars", "copy"}, "YWdl\nLWVu\n", ""},
		{[]string{"vars", "env", "K"}, "", "winch.yaml:7:8: vars.env is a map in flow style ({...}). Write each key on its own line, and run the command again."},
		{[]string{"vars", "port"}, "", "winch.yaml:6:9: vars.port is not a !secret"},
		{[]string{"vars", "none"}, "", "winch.yaml:2:3: vars has no key none"},
	} {
		target, err := Find(dir, tt.keys)
		var got string
		if err == nil {
			got, _, err = target.Secret()
		}
		if got != tt.want || fmt.Sprint(err) != cmp.Or(tt.err, "<nil>") {
			t.Errorf("%v: got %q, %v", tt.keys, got, err)
		}
	}
}

// Secrets: init adds a public key to recipients, in a flow list, in a
// block list, through an !include, and when the key is missing.
func TestAppend(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		file  string
		texts []string
		want  string
	}{
		{"a flow list", map[string]string{"winch.yaml": "name: a\nrecipients: [age1a, \"age1]b\"] # team\nsteps: []\n"},
			"winch.yaml", []string{"age1a", "age1]b"}, "name: a\nrecipients: [age1a, \"age1]b\", age1new] # team\nsteps: []\n"},
		{"an empty flow list", map[string]string{"winch.yaml": "recipients: []\n"},
			"winch.yaml", nil, "recipients: [age1new]\n"},
		{"a block list", map[string]string{"winch.yaml": "recipients:\n  - age1a # alice\n  - age1b\n\nsteps: []\n"},
			"winch.yaml", []string{"age1a", "age1b"}, "recipients:\n  - age1a # alice\n  - age1b\n  - age1new\n\nsteps: []\n"},
		{"a block list without an indent", map[string]string{"winch.yaml": "recipients:\n- age1a\nsteps: []\n"},
			"winch.yaml", []string{"age1a"}, "recipients:\n- age1a\n- age1new\nsteps: []\n"},
		{"no recipients", map[string]string{"winch.yaml": "name: a\nsteps:\n  - cmd: {command: x}\n"},
			"winch.yaml", nil, "name: a\nsteps:\n  - cmd: {command: x}\nrecipients:\n  - age1new\n"},
		{"an include", map[string]string{"winch.yaml": "recipients: !include keys.yaml\n", "keys.yaml": "- age1a\n"},
			"keys.yaml", []string{"age1a"}, "- age1a\n- age1new\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := project(t, tt.files)
			target, err := Find(dir, []string{"recipients"})
			if err != nil {
				t.Fatal(err)
			}
			texts, err := target.Texts()
			if err != nil || fmt.Sprint(texts) != fmt.Sprint(tt.texts) {
				t.Errorf("texts %v, %v", texts, err)
			}
			got, err := target.Append("age1new")
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want || target.File.Display != tt.file {
				t.Errorf("got %s\n%s\nwant\n%s", target.File.Display, got, tt.want)
			}
		})
	}
	dir := project(t, map[string]string{"winch.yaml": "recipients: age1a\n"})
	target, err := Find(dir, []string{"recipients"})
	if err != nil {
		t.Fatal(err)
	}
	const want = "winch.yaml:1:13: recipients is not a list"
	if _, err := target.Texts(); err == nil || err.Error() != want {
		t.Errorf("texts: %v", err)
	}
	if _, err := target.Append("age1new"); err == nil || err.Error() != want {
		t.Errorf("append: %v", err)
	}
}

// Secrets: rekey encrypts every secret in every file of the project
// again. Each file keeps its comments and layout.
func TestSetSecrets(t *testing.T) {
	dir := project(t, map[string]string{
		"winch.yaml": "name: a # the name\nvars:\n  - !include ../common.yaml\n  - pw: !secret b25l # one\n    flow: {a: !secret dHdv, b: [!secret \"dGhyZWU=\", x]}\n" +
			"    block: !secret |\n      Zm91\n      cg==\n\n    anchor: &s !secret Zml2ZQ==\n    alias: *s\n    next: !secret\n      c2l4\n" +
			"steps:\n  - recipe: !include recipes/app.yaml\n  - recipe: !include recipes/app.yaml\n",
		"../common.yaml":   "key: !secret 'c2l4'\n",
		"recipes/app.yaml": "steps:\n  - file: {path: /etc/app, content: !secret c2V2ZW4=}\n",
	})
	files, err := Files(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		file    string
		secrets []string
		out     string
	}{
		{"winch.yaml", []string{"b25l", "dHdv", "dGhyZWU=", "Zm91\ncg==\n", "Zml2ZQ==", "c2l4"},
			"name: a # the name\nvars:\n  - !include ../common.yaml\n  - pw: !secret NEW0 # one\n    flow: {a: !secret NEW1, b: [!secret NEW2, x]}\n" +
				"    block: !secret NEW3\n\n    anchor: &s !secret NEW4\n    alias: *s\n    next: !secret NEW5\n" +
				"steps:\n  - recipe: !include recipes/app.yaml\n  - recipe: !include recipes/app.yaml\n"},
		{"../common.yaml", []string{"c2l4"}, "key: !secret NEW0\n"},
		{"recipes/app.yaml", []string{"c2V2ZW4="}, "steps:\n  - file: {path: /etc/app, content: !secret NEW0}\n"},
	}
	if len(files) != len(want) {
		t.Fatalf("%d files", len(files))
	}
	for i, f := range files {
		var secrets []string
		for _, s := range f.Secrets() {
			secrets = append(secrets, s.Text)
		}
		if f.Display != want[i].file || fmt.Sprintf("%q", secrets) != fmt.Sprintf("%q", want[i].secrets) {
			t.Errorf("%s: %q", f.Display, secrets)
		}
		ages := make([]string, len(secrets))
		for j := range ages {
			ages[j] = fmt.Sprintf("NEW%d", j)
		}
		got, err := f.SetSecrets(ages)
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want[i].out {
			t.Errorf("%s: got\n%s\nwant\n%s", f.Display, got, want[i].out)
		}
	}
}

// Secrets: what a file must keep when winch writes into it. Each generated
// file has comments, blank lines, quotes, block scalars, anchors, and
// long lines around the value. After the write, every byte outside the
// value is the same.
func TestGeneratedFilesKeepTheirBytes(t *testing.T) {
	// Each value is the text after "key:", and the text that stays when
	// winch replaces the value.
	values := [][2]string{
		{" plain", ""}, {" plain text  # comment", "  # comment"}, {"   'single ''quoted'' # x'", ""},
		{" \"double \\\" # quoted\" #c", " #c"}, {" !secret b2xk", ""}, {" !secret \"b2xk\"\t# c", "\t# c"},
		{" |\n{in}  first\n{in}\n{in}    more: # text\n{in}  last", ""}, {" >-\n{in}  folded\n{in}  text", ""},
		{" |+\n{in}  keep\n", "\n"}, {"", ""}, {" 8080", ""}, {" one\n{in}   two\n{in}  three # c", " # c"},
		{" " + strings.Repeat("long ", 400) + "end", ""}, {" \"two\n{in}  lines\"", ""}, {" 'two\n\n{in}  lines'", ""},
		{" ünïcödé \"text\" # ü", " # ü"}, {" |1\n{in}  indent\n{in} here # no comment", ""},
	}
	// Each filler is lines that can stand between two keys of a map.
	fillers := []string{
		"", "\n", "{in}# a comment\n", "\n{in}# after a blank line\n\n", "{in}k{n}: v # c\n", "{in}k{n}: &a{n} [1, 2]\n{in}r{n}: *a{n}\n",
		"{in}k{n}:\n{in}  - a\n{in}  - b: 1\n{in}    c: |\n{in}      text\n{in}  # in the list\n", "{in}k{n}: {a: 1, b: \"}\"}\n",
		"{in}k{n}: |\n{in}  block\n\n{in}  # text\n", "{in}k{n}: \"" + strings.Repeat("x", 300) + "\"\n", "{in}\"k{n}\": 'q'\n",
		"{in}k{n}:\n{in}  deep:\n{in}    deeper: 1\n", " # a comment with another indent\n", "{in}k{n}: !tpl '{{ vars.x }}'\n",
	}
	for seed := range uint64(1000) {
		rng := rand.New(rand.NewPCG(seed, 15))
		n := 0
		fill := func(indent string) string {
			var b strings.Builder
			for range rng.IntN(4) {
				n++
				f := strings.ReplaceAll(fillers[rng.IntN(len(fillers))], "{in}", indent)
				b.WriteString(strings.ReplaceAll(f, "{n}", fmt.Sprint(n)))
			}
			return b.String()
		}
		indent := []string{"  ", "    "}[rng.IntN(2)]
		val := values[rng.IntN(len(values))]
		old, rest := strings.ReplaceAll(val[0], "{in}", indent), strings.ReplaceAll(val[1], "{in}", indent)
		before := "# head\nname: a\n" + fill("") + "vars:\n" + indent + "first: 1\n" + fill(indent) + indent + "pw:"
		after := "\n" + fill(indent)
		// The map ends here, so a new key goes before this text.
		end := []string{"", "\n# foot\n", "steps: []\n", "\nsteps:\n  - cmd: {command: x}\n"}[rng.IntN(4)]

		src := before + old + after + end
		dir := project(t, map[string]string{"winch.yaml": src})
		target, err := Find(dir, []string{"vars", "pw"})
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, src)
		}
		got, err := target.SetSecret(age)
		lead := cmp.Or(old[:len(old)-len(strings.TrimLeft(old, " "))], " ")
		if want := before + lead + "!secret " + age + rest + after + end; err != nil || string(got) != want {
			t.Fatalf("seed %d: replace: %v\n%s\ngot\n%s\nwant\n%s", seed, err, src, got, want)
		}

		target, err = Find(dir, []string{"vars", "new"})
		if err != nil {
			t.Fatalf("seed %d: %v\n%s", seed, err, src)
		}
		got, err = target.SetSecret(age)
		line := indent + "new: !secret " + age + "\n"
		if err != nil || !strings.Contains(string(got), line) || strings.Replace(string(got), line, "", 1) != src {
			t.Fatalf("seed %d: add: %v\n%s\ngot\n%s", seed, err, src, got)
		}
		again := project(t, map[string]string{"winch.yaml": string(got)})
		if target, err = Find(again, []string{"vars", "new"}); err != nil || target.Missing() {
			t.Fatalf("seed %d: the new key is not in vars: %v\n%s", seed, err, got)
		}
	}
}

// Secrets: a write keeps the mode of the file, follows a symbolic link, and
// leaves no other file.
func TestWrite(t *testing.T) {
	dir := project(t, map[string]string{"real.yaml": "vars:\n  pw: old\n"})
	path, link := filepath.Join(dir, "real.yaml"), filepath.Join(dir, "winch.yaml")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real.yaml", link); err != nil {
		t.Fatal(err)
	}
	target, err := Find(dir, []string{"vars", "pw"})
	if err != nil {
		t.Fatal(err)
	}
	if err := target.File.Write([]byte("new\n")); err != nil {
		t.Fatal(err)
	}
	data, _ := os.ReadFile(path)
	info, _ := os.Stat(path)
	to, _ := os.Readlink(link)
	entries, _ := os.ReadDir(dir)
	if string(data) != "new\n" || info.Mode().Perm() != 0o600 || to != "real.yaml" || len(entries) != 2 {
		t.Errorf("got %q, %v, link %q, %d files", data, info.Mode(), to, len(entries))
	}
}
