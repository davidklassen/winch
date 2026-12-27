package line

import (
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/file"
	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/value"
)

const sshd = "/etc/ssh/sshd_config"

func newTestStep(t *testing.T, kv map[string]any) module.Step {
	t.Helper()
	if kv["path"] == nil {
		kv["path"] = sshd
	}
	s, err := Module.NewStep(modtest.Fields(kv), false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func apply(t *testing.T, h *modtest.Host, kv map[string]any) string {
	t.Helper()
	plan, c := modtest.Plan(t, h, newTestStep(t, kv))
	if c != nil {
		if err := c.Apply(t.Context(), h); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
	return plan
}

// Modules, line: the step is ok when match finds one line and it equals
// line. Otherwise the line that match finds is replaced, or line is added
// at the end. More than one line fails the step.
func TestLine(t *testing.T) {
	kv := map[string]any{"match": "^#?PermitRootLogin", "line": "PermitRootLogin no"}
	tests := []struct {
		name, old, plan, text string
	}{
		{"one line that equals", "Port 22\nPermitRootLogin no\n", "ok", "Port 22\nPermitRootLogin no\n"},
		{"one line that differs", "Port 22\n#PermitRootLogin yes\nX11 no\n",
			"~\n@@ -2 +2 @@\n-#PermitRootLogin yes\n+PermitRootLogin no", "Port 22\nPermitRootLogin no\nX11 no\n"},
		{"no line", "Port 22\n", "~\n@@ -1,0 +2 @@\n+PermitRootLogin no", "Port 22\nPermitRootLogin no\n"},
		{"no line, and no line end", "Port 22", "~\n@@ -1 +1,2 @@\n-Port 22\n\\ No newline at end of file\n+Port 22\n+PermitRootLogin no",
			"Port 22\nPermitRootLogin no\n"},
		{"an empty file", "", "~\n@@ -0,0 +1 @@\n+PermitRootLogin no", "PermitRootLogin no\n"},
	}
	for _, tt := range tests {
		h := modtest.New()
		h.Put(sshd, tt.old)
		h.Files[sshd].Info = helper.Info{Kind: "file", Owner: "root", Group: "adm", UID: 0, GID: 4, Mode: "0640"}
		if got := apply(t, h, kv); got != tt.plan || h.Text(sshd) != tt.text {
			t.Errorf("%s: got %q, the file is %q", tt.name, got, h.Text(sshd))
		}
		if got := apply(t, h, kv); got != "ok" {
			t.Errorf("%s: the second check: got %q", tt.name, got)
		}
		// The file keeps its owner, group, and mode.
		if f := h.Files[sshd]; f.Mode != "0640" || (tt.plan != "ok" && (f.Owner != "0" || f.Group != "4")) {
			t.Errorf("%s: the file is %+v", tt.name, f.Info)
		}
	}

	h := modtest.New()
	h.Put(sshd, "PermitRootLogin yes\n#PermitRootLogin no\n")
	_, err := newTestStep(t, kv).Check(t.Context(), h)
	if err == nil || err.Error() != "match ^#?PermitRootLogin matches 2 lines in /etc/ssh/sshd_config" {
		t.Errorf("two lines: got %v", err)
	}
	if !newTestStep(t, kv).Reads() {
		t.Error("a line step reads the host")
	}
}

// Modules, line: absent: true removes the lines that match finds.
func TestAbsent(t *testing.T) {
	h := modtest.New()
	h.Put(sshd, "a\nUseDNS yes\nb\nUseDNS no\n")
	kv := map[string]any{"match": "^UseDNS", "absent": true}
	if got := apply(t, h, kv); got != "~\n@@ -2 +1,0 @@\n-UseDNS yes\n@@ -4 +2,0 @@\n-UseDNS no" || h.Text(sshd) != "a\nb\n" {
		t.Errorf("got %q, the file is %q", got, h.Text(sshd))
	}
	if got := apply(t, h, kv); got != "ok" {
		t.Errorf("the second check: got %q", got)
	}
}

// Modules, line: a file that does not exist, or a path of another kind,
// fails the step. With absent, a missing file is ok.
func TestNoFile(t *testing.T) {
	h := modtest.New()
	s := newTestStep(t, map[string]any{"match": "^a", "line": "a"})
	if _, err := s.Check(t.Context(), h); err == nil || err.Error() != "/etc/ssh/sshd_config does not exist" {
		t.Errorf("got %v", err)
	}
	if plan, _ := modtest.Plan(t, h, newTestStep(t, map[string]any{"match": "^a", "absent": true})); plan != "ok" {
		t.Errorf("absent: got %q", plan)
	}
	h.Files[sshd] = &module.Written{Kind: "directory"}
	if _, err := s.Check(t.Context(), h); err == nil || err.Error() != "/etc/ssh/sshd_config is a directory, not a file" {
		t.Errorf("got %v", err)
	}
}

// Modules, line: a line that its own match does not match is a plan error.
func TestStepErrors(t *testing.T) {
	tests := []struct {
		kv   map[string]any
		want string
	}{
		{map[string]any{"path": "/a", "match": "^Port ", "line": "port 22"}, "match ^Port  does not match the line port 22; winch would add the line on every run"},
		{map[string]any{"path": "/a", "match": "^KEY=", "line": "key=<CANARY>"}, "match ^KEY= does not match the line key=(secret); winch would add the line on every run"},
		{map[string]any{"path": "/a", "match": "^Port"}, "set line or absent: true"},
		{map[string]any{"path": "/a", "match": "^Port", "absent": false}, "set line or absent: true"},
		{map[string]any{"path": "/a", "match": "^Port", "line": "Port 22", "absent": true}, "set line or absent: true, not both"},
		{map[string]any{"path": "/a", "match": "^<K>EY=", "line": "key=<CANARY>"}, "match ^(secret)EY= does not match the line key=(secret); winch would add the line on every run"},
		{map[string]any{"path": "/a", "match": "^[<a>", "line": "a"}, "match ^[(secret) is not a regular expression: missing closing ]"},
		{map[string]any{"path": "/a", "match": "^[a", "line": "a"}, "match ^[a is not a regular expression: missing closing ]"},
		{map[string]any{"path": "/a", "match": "^#?", "line": "a"}, "match ^#? matches an empty line"},
	}
	for _, tt := range tests {
		_, err := Module.NewStep(modtest.Fields(tt.kv), false)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%v: got %v, want %s", tt.kv, err, tt.want)
		}
	}
}

// Modules, line: a match that matches an empty line is a load error. So is a
// step with line and absent: true, or with neither.
func TestLoadCheck(t *testing.T) {
	pos := value.Pos{File: "winch.yaml", Line: 3, Col: 9}
	step := func(kv map[string]*value.Value) *value.Value {
		v := &value.Value{Kind: value.Map, Pos: value.Pos{File: "winch.yaml", Line: 3, Col: 3}}
		for _, k := range []string{"path", "match", "line", "absent"} {
			if kv[k] != nil {
				v.Map = append(v.Map, value.Entry{Key: k, Value: kv[k]})
			}
		}
		return v
	}
	text := func(s string) *value.Value { return &value.Value{Kind: value.String, Str: s, Pos: pos} }
	yes := &value.Value{Kind: value.Bool, Bool: true}
	tests := []struct {
		kv   map[string]*value.Value
		want string
	}{
		{map[string]*value.Value{"match": text(`^\s*$`), "line": text("a")}, `winch.yaml:3:9: match ^\s*$ matches an empty line`},
		{map[string]*value.Value{"match": text("("), "line": text("a")}, "winch.yaml:3:9: match ( is not a regular expression: missing closing )"},
		{map[string]*value.Value{"match": text("^Port"), "line": text("Port 22")}, ""},
		{map[string]*value.Value{"match": text("^Port"), "absent": yes}, ""},
		{map[string]*value.Value{"match": text("^Port"), "line": text("Port 22"), "absent": {Kind: value.Bool}}, ""},
		// The result of an expression is checked at plan.
		{map[string]*value.Value{"match": {Kind: value.Expr, Str: `"^"`}, "line": text("a")}, ""},
		{map[string]*value.Value{"match": text("^Port"), "line": text("a"), "absent": {Kind: value.Expr, Str: "true"}}, ""},
		{map[string]*value.Value{"match": text("^Port"), "absent": {Kind: value.Expr, Str: "true"}}, ""},
		{map[string]*value.Value{"match": text("^Port"), "line": text("Port 22"), "absent": yes}, "winch.yaml:3:3: set line or absent: true, not both"},
		{map[string]*value.Value{"match": text("^Port")}, "winch.yaml:3:3: set line or absent: true"},
		{map[string]*value.Value{"match": text("^Port"), "absent": {Kind: value.Bool}}, "winch.yaml:3:3: set line or absent: true"},
	}
	for _, tt := range tests {
		errs := Module.Check(step(tt.kv))
		got := ""
		if len(errs) > 0 {
			got = errs[0].Error()
		}
		if got != tt.want || len(errs) > 1 {
			t.Errorf("%v: got %v, want %q", tt.kv, errs, tt.want)
		}
	}
}

// Plan: several line steps on one file are allowed, unless the match of
// one matches the line of another. A line step and a step of another module
// on one file are not.
func TestConflict(t *testing.T) {
	port := newTestStep(t, map[string]any{"match": "^#?Port ", "line": "Port 22"})
	root := newTestStep(t, map[string]any{"match": "^#?PermitRootLogin", "line": "PermitRootLogin no"})
	any22 := newTestStep(t, map[string]any{"match": "22$", "line": "ListenPort 22"})
	noPort := newTestStep(t, map[string]any{"match": "^Port", "absent": true})
	if got := port.Conflict(root); got != "" {
		t.Errorf("two settings: got %q", got)
	}
	if got := any22.Conflict(port); got != "has a line that the match of this step matches" {
		t.Errorf("got %q", got)
	}
	if got := port.Conflict(any22); got != "has a match that matches the line of this step" {
		t.Errorf("got %q", got)
	}
	if got := noPort.Conflict(port); got != "has a line that the match of this step matches" {
		t.Errorf("absent: got %q", got)
	}
	if got := root.Conflict(other{}); got != "manages /etc/ssh/sshd_config too" {
		t.Errorf("another module: got %q", got)
	}
}

type other struct{ module.Step }

// Modules, line: validate works as for file. Secrets in output: a secret
// in line shows as (secret), and its old line as the new line that it fits.
func TestValidateAndSecret(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.env", "A=1\nKEY=old\n")
	h.Commands["app check"] = modtest.Result{Code: 1, Output: "bad\n"}
	kv := map[string]any{"path": "/etc/app.env", "match": "^KEY=", "line": "KEY=<CANARY>", "validate": "app check"}
	plan, c := modtest.Plan(t, h, newTestStep(t, kv))
	if want := "~\nvalidate: app check\n@@ -2 +2 @@\n-KEY=(secret)\n+KEY=(secret) (secret value changed)"; plan != want {
		t.Errorf("got %q, want %q", plan, want)
	}
	if c.After == nil || string(c.After.Content) != "A=1\nKEY=CANARY\n" {
		t.Errorf("after the change: %+v", c.After)
	}
	if err := c.Apply(t.Context(), h); err == nil || err.Error() != "validate: exit status 1: bad" || h.Text("/etc/app.env") != "A=1\nKEY=old\n" {
		t.Errorf("got %v, the file is %q", err, h.Text("/etc/app.env"))
	}
	delete(h.Commands, "app check")
	if err := c.Apply(t.Context(), h); err != nil || h.Text("/etc/app.env") != "A=1\nKEY=CANARY\n" {
		t.Errorf("got %v, the file is %q", err, h.Text("/etc/app.env"))
	}
}

// line: a line ends at \n, and a \r before it is part of the line. A
// last line without a line end gets one only before a line that winch
// adds.
func TestLineEnds(t *testing.T) {
	tests := []struct {
		name, old string
		kv        map[string]any
		want      string
	}{
		{"CR LF: $ does not match before \\r", "Port 22\r\nUser a\r\n", map[string]any{"match": "^Port 22$", "line": "Port 22"}, "Port 22\r\nUser a\r\nPort 22\n"},
		{"CR LF: a line that is replaced", "Port 22\r\nUser a\r\n", map[string]any{"match": "^Port", "line": "Port 2222"}, "Port 2222\nUser a\r\n"},
		{"no line end: another line is replaced", "a=1\nlast", map[string]any{"match": "^a=", "line": "a=2"}, "a=2\nlast"},
		{"no line end: the last line is replaced", "a=1\nlast", map[string]any{"match": "^last", "line": "last=1"}, "a=1\nlast=1"},
		{"no line end: a line is added", "a=1\nlast", map[string]any{"match": "^b=", "line": "b=1"}, "a=1\nlast\nb=1\n"},
		{"no line end: a line is removed", "a=1\nlast", map[string]any{"match": "^a=", "absent": true}, "last"},
	}
	for _, tt := range tests {
		h := modtest.New()
		h.Put("/etc/f", tt.old)
		tt.kv["path"] = "/etc/f"
		_, c := modtest.Plan(t, h, newTestStep(t, tt.kv))
		if c == nil {
			t.Errorf("%s: no change", tt.name)
			continue
		}
		if err := c.Apply(t.Context(), h); err != nil {
			t.Fatal(err)
		}
		if got := h.Text("/etc/f"); got != tt.want {
			t.Errorf("%s: the file is %q, want %q", tt.name, got, tt.want)
		}
	}
}

// Secrets in output: a line step reads and writes no record. Its removed
// line shows as the new line that it matches, or as the hidden line.
func TestNoRecord(t *testing.T) {
	const env = "/etc/app.env"
	h := modtest.New()
	h.Put(env, "debug=0\nAPI_KEY=old\n")
	kv := map[string]any{"path": env, "match": "^API_KEY=", "line": "API_KEY=<CANARY>"}
	if got := apply(t, h, kv); got != "~\n@@ -2 +2 @@\n-API_KEY=(secret)\n+API_KEY=(secret) (secret value changed)" {
		t.Errorf("the line it matches: got %q", got)
	}
	if got := apply(t, h, map[string]any{"path": env, "match": "^(debug|token)=", "line": "token=<CANARY>"}); got != "~\n@@ -1 +1 @@\n-"+file.Hidden+"\n+token=(secret)" {
		t.Errorf("a line it does not match: got %q", got)
	}
	for _, l := range h.Log {
		if l != "write "+env {
			t.Errorf("the step wrote %s", l)
		}
	}
}

// hiding is a host whose filter knows the secret hunter2.
type hiding struct{ *modtest.Host }

func (hiding) Hide(s string) string { return strings.ReplaceAll(s, "hunter2", "(secret)") }

// Secrets in output: the filter runs on the old lines of a file when
// they become lines of a diff. The line of the step shows by its label.
func TestDiffFiltersOldLines(t *testing.T) {
	h := hiding{modtest.New()}
	h.Put(sshd, "Port 22\nBanner hunter2\n")
	step := newTestStep(t, map[string]any{"match": "^Banner", "line": "Banner hunter2!"})
	if got, _ := modtest.Plan(t, h, step); got != "~\n@@ -2 +2 @@\n-Banner (secret)\n+Banner hunter2!" {
		t.Errorf("got %q", got)
	}
}
