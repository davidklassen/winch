package cli

import (
	"os"
	"testing"
)

func readFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// fmt: winch fmt formats winch.yaml and every file that it includes, and
// prints the name of each file that it changes. Rule 2: the second run
// changes no file and prints nothing.
func TestFmt(t *testing.T) {
	inProject(t, map[string]string{
		"winch.yaml": "name: shop\nsteps:\n- recipe: !include recipes/nginx.yaml\n" +
			"- when: true\n  recipe: !include recipes/nginx.yaml\n- !include step.yaml\nhandlers: !include handlers.yaml\n",
		"recipes/nginx.yaml":  "vars: !include ../vars.yaml\nsteps: !include steps.yaml\n",
		"recipes/steps.yaml":  "- on_change: reload\n  pkg: {name: nginx}\n",
		"vars.yaml":           "on_change: 1\nname: 2\n",
		"step.yaml":           "hosts: web\ncmd: {command: uptime}\n",
		"handlers.yaml":       "reload:\n    - service: {name: nginx, reloaded: true}\n",
		"recipes/unused.yaml": "a:\n    b: 1\n",
	})
	code, stdout, stderr := run(t, "fmt")
	if code != 0 || stderr != "" {
		t.Fatalf("got %d, stderr %q", code, stderr)
	}
	if want := "handlers.yaml\nrecipes/steps.yaml\nstep.yaml\nwinch.yaml\n"; stdout != want {
		t.Errorf("stdout %q, want %q", stdout, want)
	}
	for name, want := range map[string]string{
		"winch.yaml": "name: shop\nsteps:\n  - recipe: !include recipes/nginx.yaml\n" +
			"  - recipe: !include recipes/nginx.yaml\n    when: true\n  - !include step.yaml\nhandlers: !include handlers.yaml\n",
		"recipes/nginx.yaml":  "vars: !include ../vars.yaml\nsteps: !include steps.yaml\n",
		"recipes/steps.yaml":  "- pkg: {name: nginx}\n  on_change: reload\n",
		"vars.yaml":           "on_change: 1\nname: 2\n",
		"step.yaml":           "cmd: {command: uptime}\nhosts: web\n",
		"handlers.yaml":       "reload:\n  - service: {name: nginx, reloaded: true}\n",
		"recipes/unused.yaml": "a:\n    b: 1\n",
	} {
		if got := readFile(t, name); got != want {
			t.Errorf("%s:\n%s\nwant\n%s", name, got, want)
		}
	}
	code, stdout, stderr = run(t, "fmt")
	if code != 0 || stdout != "" || stderr != "" {
		t.Errorf("second run: got %d %q %q", code, stdout, stderr)
	}
}

// fmt: it needs no age key, and formats a project with an error that
// validate reports.
func TestFmtProjectWithErrors(t *testing.T) {
	inProject(t, map[string]string{
		"winch.yaml": "hosts: {h1: {vars: {p: !secret YWdl}}}\nunknown:\n    - a\nvars: !include none.yaml\nsteps: [1]\nstages: []\n",
	})
	t.Setenv("WINCH_AGE_KEY", "none.key")
	if code, _, _ := run(t, "validate"); code != 3 {
		t.Fatalf("validate exits with %d, want 3", code)
	}
	code, stdout, stderr := run(t, "fmt")
	if code != 0 || stdout != "winch.yaml\n" || stderr != "" {
		t.Errorf("got %d %q %q", code, stdout, stderr)
	}
	want := "hosts: {h1: {vars: {p: !secret YWdl}}}\nunknown:\n  - a\nvars: !include none.yaml\nsteps: [1]\nstages: []\n"
	if got := readFile(t, "winch.yaml"); got != want {
		t.Errorf("winch.yaml:\n%s\nwant\n%s", got, want)
	}
}

// fmt, rule 4: when a file is not YAML or cannot be formatted, winch
// prints the errors, changes no file, and exits with 3.
func TestFmtAllOrNothing(t *testing.T) {
	files := map[string]string{
		"winch.yaml": "name: shop\nvars:\n    a: !include a.yaml\n    b: !include b.yaml\n    c: !include c.yaml\nsteps: !include a.yaml\n",
		"a.yaml":     "x: [1\n",
		"b.yaml":     "x:\n    y: 1\n",
		"c.yaml":     "x:\n  ? y\n  : 1\n",
	}
	inProject(t, files)
	checkErrors(t, 3, []errCase{{[]string{"fmt"},
		"a.yaml:2:1: did not find expected ',' or ']'\nc.yaml:2:3: fmt cannot format a key written with ?"}})
	for name, want := range files {
		if got := readFile(t, name); got != want {
			t.Errorf("%s changed:\n%s", name, got)
		}
	}
}

// Commands: exit code 3 when the project is wrong.
func TestFmtNoProject(t *testing.T) {
	inProject(t, nil)
	checkErrors(t, 3, []errCase{
		{[]string{"fmt"}, "winch fmt: open winch.yaml: no such file or directory"},
	})
}
