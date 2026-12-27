package format

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/value"
)

// lines joins the lines of a test file.
func lines(l ...string) string {
	return strings.Join(l, "\n") + "\n"
}

func TestFile(t *testing.T) {
	tests := []struct {
		name string
		role Role
		in   string
		want string
	}{
		// fmt: two spaces for each level, and the items of a list are
		// indented under their key.
		{"indent", Project,
			lines(
				"name: shop",
				"hosts:",
				"    web1:",
				"            groups: [web]",
				"steps:",
				"- pkg: {name: nginx}",
				"- file:",
				"     path: /etc/motd",
				"     content: hi",
			),
			lines(
				"name: shop",
				"hosts:",
				"  web1:",
				"    groups: [web]",
				"steps:",
				"  - pkg: {name: nginx}",
				"  - file:",
				"      path: /etc/motd",
				"      content: hi",
			)},
		// fmt: the indent of a file whose first key is indented, of a
		// map after a dash, and of lists in lists.
		{"indent of a file that starts with spaces", Other,
			lines(
				"   a:",
				"    - b",
				"    -   c: 1",
				"        d: 2",
				"    -",
				"       e: 3",
				"    - - f",
				"      -    - g",
			),
			lines(
				"a:",
				"  - b",
				"  - c: 1",
				"    d: 2",
				"  -",
				"    e: 3",
				"  - - f",
				"    - - g",
			)},
		// fmt: the order of the keys of a step.
		{"order", Steps,
			lines(
				"- on_change: reload",
				"  file: {path: /etc/app.conf}",
				"  name: Site config",
			),
			lines(
				"- name: Site config",
				"  file: {path: /etc/app.conf}",
				"  on_change: reload",
			)},
		{"order of every key", Steps,
			lines(
				"- on_change: reload",
				"  loop: [a, b]",
				"  when: !expr vars.x",
				"  hosts: web",
				"  vars: {a: 1}",
				"  recipe: !include r.yaml",
				"  name: all",
			),
			lines(
				"- name: all",
				"  recipe: !include r.yaml",
				"  vars: {a: 1}",
				"  hosts: web",
				"  when: !expr vars.x",
				"  loop: [a, b]",
				"  on_change: reload",
			)},
		{"order with values over several lines", Steps,
			lines(
				"- when: !expr >-",
				"    vars.a and",
				"    vars.b",
				"  cmd:",
				"    command: |",
				"      echo a",
				"",
				"      # not a comment",
				"      echo b",
				"    creates: /x",
				"  name: \"two",
				"    lines\"",
				"- pkg: {name: curl}",
			),
			lines(
				"- name: \"two",
				"    lines\"",
				"  cmd:",
				"    command: |",
				"      echo a",
				"",
				"      # not a comment",
				"      echo b",
				"    creates: /x",
				"  when: !expr >-",
				"    vars.a and",
				"    vars.b",
				"- pkg: {name: curl}",
			)},
		{"order with a text that keeps its blank lines", Steps,
			lines(
				"- cmd: |+",
				"    echo",
				"",
				"  name: x",
				"- on_change: y",
				"  cmd: |+",
				"    echo",
				"",
				"- pkg: z",
			),
			lines(
				"- name: x",
				"  cmd: |+",
				"    echo",
				"",
				"- cmd: |+",
				"    echo",
				"",
				"  on_change: y",
				"- pkg: z",
			)},
		{"order where the list item starts in its own line", Steps,
			lines(
				"-",
				"  # the handler",
				"  on_change: reload",
				"  pkg: {name: nginx}",
			),
			lines(
				"-",
				"  pkg: {name: nginx}",
				"  # the handler",
				"  on_change: reload",
			)},
		// fmt: a step written in one line keeps its key order.
		{"step in one line", Steps,
			lines("- {when: !expr vars.x, pkg: {name: nginx}}"),
			lines("- {when: !expr vars.x, pkg: {name: nginx}}")},
		// fmt: a comment line above a key moves with that key.
		{"comment above a key", Steps,
			lines(
				"# the site",
				"- on_change: reload",
				"  # the config",
				"  # of the site",
				"  file: {path: /etc/app.conf} # here",
				"",
				"  # shown in the plan",
				"  name: Site config",
				"",
				"# the next step",
				"- pkg: {name: curl}",
			),
			lines(
				"# the site",
				"",
				"# shown in the plan",
				"- name: Site config",
				"  # the config",
				"  # of the site",
				"  file: {path: /etc/app.conf} # here",
				"  on_change: reload",
				"",
				"# the next step",
				"- pkg: {name: curl}",
			)},
		// fmt, rule 3: a comment stays above the same key, also with
		// less indent than the key or with a blank line below it. A
		// deeper comment belongs to the value above it.
		{"comments between the keys of a step", Steps,
			lines(
				"- when: x",
				"#  hosts: web",
				"  pkg:",
				"    name: y",
				"    # after y",
				"  # about z",
				"",
				"  on_change: z",
				"  name: n",
				"- - x: 1",
			),
			lines(
				"- name: n",
				"#  hosts: web",
				"  pkg:",
				"    name: y",
				"    # after y",
				"  when: x",
				"  # about z",
				"",
				"  on_change: z",
				"- - x: 1",
			)},
		{"comments move with the indent", Other,
			lines(
				"# top",
				"a:",
				"    # above b",
				"    b:",
				"        - x",
				"        # above y",
				"        - y",
				"        # after the list",
				"    # after b",
				"# above c",
				"c: 1",
			),
			lines(
				"# top",
				"a:",
				"  # above b",
				"  b:",
				"    - x",
				"    # above y",
				"    - y",
				"    # after the list",
				"  # after b",
				"# above c",
				"c: 1",
			)},
		// fmt: it keeps comments, blank lines, quotes, anchors, and the
		// text of each value.
		{"keeps the rest", Project,
			lines(
				"vars:",
				"    a: &a 'quoted'   # one",
				"",
				"    b: *a",
				"    c:   \"x\\ty\"",
				"    d: [1,",
				"         2]",
				"    e: plain",
				"       text",
				"    f: |2",
				"        two more",
				"      text",
				"    g: >+",
				"          folded",
				"",
				"    h: !tpl '{{ vars.a }}'",
				"    i: !secret YWdl",
				"    on_change: not a step",
				"    name: not a step",
			),
			lines(
				"vars:",
				"  a: &a 'quoted'   # one",
				"",
				"  b: *a",
				"  c:   \"x\\ty\"",
				"  d: [1,",
				"       2]",
				"  e: plain",
				"     text",
				"  f: |2",
				"      two more",
				"    text",
				"  g: >+",
				"    folded",
				"",
				"  h: !tpl '{{ vars.a }}'",
				"  i: !secret YWdl",
				"  on_change: not a step",
				"  name: not a step",
			)},
		// Project, Stages, Handlers, Recipes: where the lists of steps
		// are.
		{"steps of a project", Project,
			lines(
				"steps:",
				"  - when: true",
				"    recipe:",
				"      vars: {when: 1, name: 2}",
				"      steps:",
				"        - on_change: a",
				"          pkg: {name: x}",
				"      handlers:",
				"        a:",
				"          - hosts: web",
				"            cmd: {command: x}",
				"handlers:",
				"  b:",
				"    - loop: [1]",
				"      name: n",
				"      cmd: {command: y}",
			),
			lines(
				"steps:",
				"  - recipe:",
				"      vars: {when: 1, name: 2}",
				"      steps:",
				"        - pkg: {name: x}",
				"          on_change: a",
				"      handlers:",
				"        a:",
				"          - cmd: {command: x}",
				"            hosts: web",
				"    when: true",
				"handlers:",
				"  b:",
				"    - name: n",
				"      cmd: {command: y}",
				"      loop: [1]",
			)},
		{"steps of a stage", Project,
			lines(
				"stages:",
				"  - steps:",
				"      - hosts: web",
				"        pkg: {name: x}",
				"    name: web",
			),
			lines(
				"stages:",
				"  - steps:",
				"      - pkg: {name: x}",
				"        hosts: web",
				"    name: web",
			)},
		{"steps of a recipe file", Recipe,
			lines("steps:", "  - when: true", "    pkg: {name: x}"),
			lines("steps:", "  - pkg: {name: x}", "    when: true")},
		{"handlers file", Handlers,
			lines("reload:", "  - when: true", "    pkg: {name: x}"),
			lines("reload:", "  - pkg: {name: x}", "    when: true")},
		{"one step in a file", Step,
			lines("when: true", "pkg: {name: x}"),
			lines("pkg: {name: x}", "when: true")},
		{"a list that is not of steps", Other,
			lines("- when: true", "  pkg: {name: x}"),
			lines("- when: true", "  pkg: {name: x}")},
		// YAML: fmt formats what validate refuses.
		{"two documents, a duplicate key, a merge key", Other,
			lines("a:", "    b: 1", "    b: 2", "    <<: {c: 3}", "---", "- d:", "  - e", "..."),
			lines("a:", "  b: 1", "  b: 2", "  <<: {c: 3}", "---", "- d:", "    - e", "...")},
		// fmt: a comment after a list in the column of its key stays
		// after the same list item.
		{"comment after a list in the column of its key", Other,
			lines("a:", "  b:", "  - x", "  # after x", "c: 1"),
			lines("a:", "  b:", "    - x", "    # after x", "c: 1")},
		// fmt, rule 2: a file with nothing to format.
		{"empty file", Project, "", ""},
		{"only a comment", Project, "# nothing\n", "# nothing\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, err := File([]byte(tt.in), tt.role)
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Errorf("got\n%s\nwant\n%s", got, tt.want)
			}
			again, _, err := File(got, tt.role)
			if err != nil || string(again) != string(got) {
				t.Errorf("the second run changes the file: %v\n%s", err, again)
			}
		})
	}
}

// fmt: it keeps line ends, and a file without a last line end.
func TestFileLineEnds(t *testing.T) {
	in := "a:\r\n    b: 1\r\n    c: |\n        text\r\n\r\nsteps:\n- when: x\r\n  pkg: y"
	want := "a:\r\n  b: 1\r\n  c: |\n    text\r\n\r\nsteps:\n  - pkg: y\r\n    when: x"
	got, _, err := File([]byte(in), Project)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// fmt: it keeps a byte order mark.
func TestFileByteOrderMark(t *testing.T) {
	got, _, err := File([]byte("\ufeffa:\n    b: 1\n"), Other)
	if want := "\ufeffa:\n  b: 1\n"; err != nil || string(got) != want {
		t.Errorf("got %q %v, want %q", got, err, want)
	}
}

// Project: every file that a file includes, and what it holds.
func TestFileIncludes(t *testing.T) {
	in := lines(
		"vars: !include vars.yaml",
		"steps:",
		"  - recipe: !include recipes/nginx.yaml",
		"  - !include step.yaml",
		"  - file: {path: /a, content: !include text.yaml}",
		"stages: !include stages.yaml",
		"handlers: !include handlers.yaml",
	)
	want := []Include{
		{"vars.yaml", Other}, {"recipes/nginx.yaml", Recipe}, {"step.yaml", Step},
		{"text.yaml", Other}, {"stages.yaml", Stages}, {"handlers.yaml", Handlers},
	}
	_, got, err := File([]byte(in), Project)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	_, got, err = File([]byte("- steps: !include a.yaml\n"), Stages)
	if want := []Include{{"a.yaml", Steps}}; err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %v %v, want %v", got, err, want)
	}
}

// fmt, rule 4: a file that is not YAML, and a file that fmt cannot format.
func TestFileErrors(t *testing.T) {
	tests := []struct{ in, want string }{
		{"a: [1\nb: 2\n", "f.yaml:2:2: did not find expected ',' or ']'"},
		{"a:\n\tb: 1\n", "f.yaml:2:1: a tab indents this line; YAML indents with spaces"},
		{"a:\n    ? b\n    : c\n", "f.yaml:2:5: fmt cannot format a key written with ?"},
		{"- pkg: &a {name: x}\n  name: *a\n", "f.yaml:1:3: fmt cannot put name above pkg: the alias *a would stand above its anchor"},
		{"- when: true\n  cmd: |\n    echo", "f.yaml: fmt cannot format this file and keep its values"},
	}
	for _, tt := range tests {
		_, _, err := File([]byte(tt.in), Steps)
		if e, ok := errors.AsType[*value.Error](err); ok {
			e.Pos.File = "f.yaml"
		}
		if err == nil || err.Error() != tt.want {
			t.Errorf("%q: got %v, want %s", tt.in, err, tt.want)
		}
	}
}
