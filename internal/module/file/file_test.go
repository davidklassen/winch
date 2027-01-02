package file

import (
	"testing"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/value"
)

func newTestStep(t *testing.T, kv map[string]any) module.Step {
	t.Helper()
	s, err := Module.NewStep(modtest.Fields(kv), false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// apply checks the step, applies its change, and returns the plan.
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

// Modules, file: the content goes to the host with the owner root and the
// mode 0644. The second check finds nothing to change.
func TestContent(t *testing.T) {
	h := modtest.New()
	kv := map[string]any{"path": "/etc//app/./motd/", "content": "hello\n"}
	if got := apply(t, h, kv); got != "+\nnew directory: /etc/app\n@@ -0,0 +1 @@\n+hello" {
		t.Errorf("a new file: got %q", got)
	}
	f := h.Files["/etc/app/motd"]
	if f == nil || string(f.Content) != "hello\n" || f.Owner != "root" || f.Group != "root" || f.Mode != "0644" {
		t.Fatalf("the file is %+v", f)
	}
	if got := apply(t, h, kv); got != "ok" {
		t.Errorf("the second check: got %q", got)
	}
	// Modules: winch cleans a path.
	if got := newTestStep(t, kv).Path().Real; got != "/etc/app/motd" {
		t.Errorf("the path is %s", got)
	}

	kv["content"] = "bye\n"
	if got := apply(t, h, kv); got != "~\n@@ -1 +1 @@\n-hello\n+bye" || h.Text("/etc/app/motd") != "bye\n" {
		t.Errorf("a change: got %q, the file is %q", got, h.Text("/etc/app/motd"))
	}
	// template and source give the content as content does.
	for _, field := range []string{"template", "source"} {
		if got := apply(t, h, map[string]any{"path": "/etc/app/motd", field: "from " + field + "\n"}); got != "~\n@@ -1 +1 @@\n-"+
			map[string]string{"template": "bye", "source": "from template"}[field]+"\n+from "+field {
			t.Errorf("%s: got %q", field, got)
		}
	}
}

// Modules, file: winch checks the owner, the group, and the mode on every
// run. A name or a number names the owner.
func TestAttributes(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.conf", "a\n")
	h.Files["/etc/app.conf"].Info = helper.Info{Kind: "file", Owner: "app", UID: 1001, Group: "app", GID: 1001, Mode: "0600"}

	if got := apply(t, h, map[string]any{"path": "/etc/app.conf", "content": "a\n", "owner": 1001, "group": "app", "mode": "600"}); got != "ok" {
		t.Errorf("the same owner by number: got %q", got)
	}
	got := apply(t, h, map[string]any{"path": "/etc/app.conf", "content": "a\n"})
	if want := "~\nowner: app -> root\ngroup: app -> root\nmode: 0600 -> 0644"; got != want {
		t.Errorf("the defaults: got %q, want %q", got, want)
	}
	if f := h.Files["/etc/app.conf"]; f.Owner != "root" || f.Group != "root" || f.Mode != "0644" {
		t.Errorf("the file is %+v", f.Info)
	}
	got = apply(t, h, map[string]any{"path": "/etc/new.conf", "content": "a\n", "owner": "app", "mode": "0600"})
	if want := "+\nowner: app\nmode: 0600\n@@ -0,0 +1 @@\n+a"; got != want {
		t.Errorf("a new file with an owner: got %q, want %q", got, want)
	}
}

// Modules, file: without content, the step manages only the owner, group,
// and mode it gives, of a file that exists. Such a step reads the host.
func TestNoContent(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.conf", "a\n")
	h.Files["/etc/app.conf"].Info = helper.Info{Kind: "file", Owner: "app", UID: 1001, Group: "app", GID: 1001, Mode: "0600"}
	kv := map[string]any{"path": "/etc/app.conf", "mode": "0640"}
	if !newTestStep(t, kv).Reads() || newTestStep(t, map[string]any{"path": "/a", "content": ""}).Reads() {
		t.Error("only a step without content reads the host")
	}
	if got := apply(t, h, kv); got != "~\nmode: 0600 -> 0640" {
		t.Errorf("got %q", got)
	}
	if f := h.Files["/etc/app.conf"]; f.Owner != "app" || f.Group != "app" || f.Mode != "0640" || string(f.Content) != "a\n" {
		t.Errorf("the file is %+v", f)
	}
	if got := apply(t, h, kv); got != "ok" {
		t.Errorf("the second check: got %q", got)
	}
	_, err := newTestStep(t, map[string]any{"path": "/etc/none", "mode": "0640"}).Check(t.Context(), h)
	if err == nil || err.Error() != "/etc/none does not exist" {
		t.Errorf("a file that does not exist: got %v", err)
	}
}

// Modules, file: absent: true removes the file.
func TestAbsent(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/old", "a\n")
	kv := map[string]any{"path": "/etc/old", "absent": true}
	if got := apply(t, h, kv); got != "-" || h.Text("/etc/old") != "(no file)" {
		t.Errorf("got %q, the file is %q", got, h.Text("/etc/old"))
	}
	if got := apply(t, h, kv); got != "ok" {
		t.Errorf("the second check: got %q", got)
	}
}

// Modules, file: a path that holds another kind fails the step.
func TestOtherKind(t *testing.T) {
	h := modtest.New()
	for kind, want := range map[string]string{
		"directory": "/etc/x is a directory, not a file",
		"link":      "/etc/x is a symbolic link, not a file",
		"other":     "/etc/x is not a regular file",
	} {
		h.Files["/etc/x"] = &modtest.File{Kind: kind}
		for _, kv := range []map[string]any{
			{"path": "/etc/x", "content": "a"},
			{"path": "/etc/x", "mode": "0600"},
			{"path": "/etc/x", "absent": true},
		} {
			_, err := newTestStep(t, kv).Check(t.Context(), h)
			if err == nil || err.Error() != want {
				t.Errorf("%s, %v: got %v", kind, kv, err)
			}
		}
	}
}

// Modules, file: validate runs with the new file in place. When it fails,
// the old file is back, and the step fails.
func TestValidate(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/nginx.conf", "good\n")
	h.Commands["nginx -t"] = modtest.Result{Code: 1, Output: "nginx: [emerg] unknown directive\nnginx: test failed\n"}
	_, c := modtest.Plan(t, h, newTestStep(t, map[string]any{"path": "/etc/nginx.conf", "content": "bad\n", "validate": "nginx -t"}))
	err := c.Apply(t.Context(), h)
	want := "validate: exit status 1: nginx: [emerg] unknown directive\nnginx: test failed"
	if err == nil || err.Error() != want || h.Text("/etc/nginx.conf") != "good\n" {
		t.Errorf("got %v, the file is %q", err, h.Text("/etc/nginx.conf"))
	}
	if len(h.Ran) != 1 || h.Ran[0].Script != "nginx -t" || h.Ran[0].Limit != module.Limit("") {
		t.Errorf("ran %+v", h.Ran)
	}
}

// Secrets in output: a secret part of the content shows as (secret), and
// the host gets the real value. winch keeps a record of the file, and a
// removed line shows as the record has it.
func TestSecretContent(t *testing.T) {
	h := modtest.New()
	kv := map[string]any{"path": "/etc/app.env", "template": "workers = 2\nKEY=<CANARY-1>\n"}
	if got := apply(t, h, kv); got != "+\n@@ -0,0 +1,2 @@\n+workers = 2\n+KEY=(secret)" {
		t.Errorf("a new file: got %q", got)
	}
	if got := h.Text("/etc/app.env"); got != "workers = 2\nKEY=CANARY-1\n" {
		t.Errorf("the file is %q", got)
	}
	kv["template"] = "workers = 4\nKEY=<CANARY-2>\n"
	want := "~\n@@ -1,2 +1,2 @@\n-workers = 2\n-KEY=(secret)\n+workers = 4\n+KEY=(secret) (secret value changed)"
	if got := apply(t, h, kv); got != want {
		t.Errorf("a changed secret: got %q, want %q", got, want)
	}
	// The file changed on the host: its lines can hold any secret.
	h.Files["/etc/app.env"].Content = []byte("workers = 9\nKEY=other\n")
	want = "~\n@@ -1,2 +1,2 @@\n-" + hidden + "\n-KEY=(secret)\n+workers = 4\n+KEY=(secret) (secret value changed)"
	if got := apply(t, h, kv); got != want {
		t.Errorf("a file that someone changed: got %q, want %q", got, want)
	}
	// Without a secret in the new content, winch deletes the record.
	kv["template"] = "workers = 4\n"
	if got := apply(t, h, kv); got != "~\n@@ -2 +1,0 @@\n-KEY=(secret)" {
		t.Errorf("the secret goes: got %q", got)
	}
	if rec, err := readRecord(t.Context(), h, "/etc/app.env"); rec != nil || err != nil {
		t.Errorf("the record stays: %v %v", rec, err)
	}
	// absent: true deletes the record with the file.
	kv["template"] = "KEY=<CANARY-2>\n"
	apply(t, h, kv)
	apply(t, h, map[string]any{"path": "/etc/app.env", "absent": true})
	if len(h.Files) != 0 {
		t.Errorf("files are left: %v", h.Files)
	}
}

// Modules, file: when only the owner, the group, or the mode differs,
// winch changes them in place. It does not write the content again, and
// validate does not run.
func TestAttributesInPlace(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.conf", "a\n")
	h.Files["/etc/app.conf"].Info = helper.Info{Kind: "file", Owner: "app", UID: 1001, Group: "app", GID: 1001, Mode: "0600"}
	kv := map[string]any{"path": "/etc/app.conf", "content": "a\n", "mode": "0640", "validate": "app -t"}
	if got := apply(t, h, kv); got != "~\nowner: app -> root\ngroup: app -> root\nmode: 0600 -> 0640" {
		t.Errorf("got %q", got)
	}
	if log := h.Log; len(log) != 1 || log[0] != "attributes /etc/app.conf" || len(h.Ran) != 0 {
		t.Errorf("the writes are %q, and %d commands ran", log, len(h.Ran))
	}
	if f := h.Files["/etc/app.conf"]; f.Owner != "root" || f.Group != "root" || f.Mode != "0640" {
		t.Errorf("the file is %+v", f.Info)
	}
	// With other content, the file is written, and validate runs.
	kv["content"] = "b\n"
	apply(t, h, kv)
	if log := h.Log; len(log) != 2 || log[1] != "write /etc/app.conf" || len(h.Ran) != 1 {
		t.Errorf("the writes are %q, and %d commands ran", log, len(h.Ran))
	}
}

// Modules, file: owner and group are a name or a number. A number with
// leading zeros is the user or the group with that number.
func TestIDWithZeros(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/a", "x")
	for _, kv := range []map[string]any{
		{"path": "/etc/a", "content": "x", "owner": "00", "group": "000"},
		{"path": "/etc/a", "owner": "00", "group": "0"},
	} {
		if plan, _ := modtest.Plan(t, h, newTestStep(t, kv)); plan != "ok" {
			t.Errorf("%v on a file of root: got %q", kv, plan)
		}
	}
	h.Files["/etc/a"].Info = helper.Info{Kind: "file", Owner: "app", UID: 1001, Group: "app", GID: 1001, Mode: "0644"}
	kv := map[string]any{"path": "/etc/a", "owner": "01001", "group": "0100"}
	if plan, _ := modtest.Plan(t, h, newTestStep(t, kv)); plan != "~\ngroup: app -> 0100" {
		t.Errorf("%v on a file of 1001: got %q", kv, plan)
	}
	kv = map[string]any{"path": "/etc/a", "owner": "+1001", "group": "+01001"}
	if plan, _ := modtest.Plan(t, h, newTestStep(t, kv)); plan != "ok" {
		t.Errorf("%v on a file of 1001: got %q", kv, plan)
	}
}

// file: the fields that a step cannot have together. From an expression,
// they are a plan error.
func TestStepErrors(t *testing.T) {
	tests := []struct {
		kv   map[string]any
		want string
	}{
		{map[string]any{"path": "/a"}, "the step has only path. Set content, template, source, owner, group, mode, or absent: true."},
		{map[string]any{"path": "/a", "absent": false}, "the step has only path. Set content, template, source, owner, group, mode, or absent: true."},
		{map[string]any{"path": "/a", "absent": true, "content": "a"}, "absent: true cannot be used with content"},
		{map[string]any{"path": "/a", "absent": true, "owner": "app", "group": "app", "mode": "0600"},
			"absent: true cannot be used with owner, group, and mode"},
		{map[string]any{"path": "/a", "absent": true, "source": "a", "validate": "true"}, "absent: true cannot be used with source and validate"},
		{map[string]any{"path": "/a", "mode": "0600", "validate": "true"}, "validate requires content, template, or source"},
		{map[string]any{"path": "/a", "content": "a", "template": "b"}, "content, template, and source are mutually exclusive"},
	}
	for _, tt := range tests {
		_, err := Module.NewStep(modtest.Fields(tt.kv), false)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%v: got %v, want %s", tt.kv, err, tt.want)
		}
	}
	if _, err := Module.NewStep(modtest.Fields(map[string]any{"path": "/a", "absent": false, "content": "a"}), false); err != nil {
		t.Errorf("absent: false with content: got %v", err)
	}
}

// Plan: a later step sees what the change leaves at the path.
func TestAfter(t *testing.T) {
	a := newTestStep(t, map[string]any{"path": "/etc/motd", "content": "a\n", "mode": "0600"})
	b := newTestStep(t, map[string]any{"path": "/etc/motd", "absent": true})
	h := modtest.New()
	if _, c := modtest.Plan(t, h, a); c.After != "file" {
		t.Errorf("after the change: %q", c.After)
	}
	h.Put("/etc/motd", "a\n")
	for _, kv := range []map[string]any{{"content": "a\n", "mode": "0600"}, {"mode": "0600"}} {
		kv["path"] = "/etc/motd"
		if _, c := modtest.Plan(t, h, newTestStep(t, kv)); c.After != "file" {
			t.Errorf("after a change of the mode with %v: %q", kv, c.After)
		}
	}
	if _, c := modtest.Plan(t, h, b); c.After != "" {
		t.Errorf("after the removal: %q", c.After)
	}
	if h.Writes != 0 {
		t.Error("a check wrote to the host")
	}
}

// file: the fields that a step cannot have together are a load error,
// with the file and the line of the step.
func TestLoadCheck(t *testing.T) {
	step := func(kv map[string]*value.Value) *value.Value {
		v := &value.Value{Kind: value.Map, Pos: value.Pos{File: "winch.yaml", Line: 3, Col: 11}}
		for _, k := range []string{"path", "content", "template", "source", "owner", "group", "mode", "validate", "absent"} {
			if kv[k] != nil {
				v.Map = append(v.Map, value.Entry{Key: k, Value: kv[k]})
			}
		}
		return v
	}
	text := &value.Value{Kind: value.String, Str: "a"}
	yes := &value.Value{Kind: value.Bool, Bool: true}
	tests := []struct {
		kv   map[string]*value.Value
		want string
	}{
		{map[string]*value.Value{"path": text, "content": text}, ""},
		{map[string]*value.Value{"path": text, "mode": text}, ""},
		{map[string]*value.Value{"path": text, "absent": yes}, ""},
		{map[string]*value.Value{"path": text, "absent": {Kind: value.Bool}, "content": text}, ""},
		// An expression gives absent its value at the plan.
		{map[string]*value.Value{"path": text, "absent": {Kind: value.Expr, Str: "true"}, "content": text}, ""},
		{map[string]*value.Value{"path": text, "content": text, "source": text}, "content, template, and source are mutually exclusive"},
		{map[string]*value.Value{"path": text}, "the step has only path. Set content, template, source, owner, group, mode, or absent: true."},
		// A step without a path gets only the error for the missing path.
		{map[string]*value.Value{}, ""},
		{map[string]*value.Value{"path": text, "absent": {Kind: value.Bool}}, "the step has only path. Set content, template, source, owner, group, mode, or absent: true."},
		{map[string]*value.Value{"path": text, "absent": {Kind: value.Expr, Str: "true"}}, ""},
		{map[string]*value.Value{"path": text, "absent": yes, "content": text}, "absent: true cannot be used with content"},
		{map[string]*value.Value{"path": text, "absent": yes, "owner": text}, "absent: true cannot be used with owner"},
		{map[string]*value.Value{"path": text, "absent": yes, "group": text}, "absent: true cannot be used with group"},
		{map[string]*value.Value{"path": text, "absent": yes, "mode": text}, "absent: true cannot be used with mode"},
		{map[string]*value.Value{"path": text, "absent": yes, "template": text, "validate": text}, "absent: true cannot be used with template and validate"},
		{map[string]*value.Value{"path": text, "owner": text, "validate": text}, "validate requires content, template, or source"},
	}
	for _, tt := range tests {
		errs := Module.Check(step(tt.kv))
		got := ""
		if len(errs) > 0 {
			got = errs[0].Error()
		}
		want := tt.want
		if want != "" {
			want = "winch.yaml:3:11: " + want
		}
		if got != want || len(errs) > 1 {
			t.Errorf("%v: got %v, want %q", tt.kv, errs, want)
		}
	}
}

// Output: a step that writes content shows its validate command, and
// the topmost directory that apply will create. A new file shows the
// owner, group, and mode that the step sets.
func TestPlanShowsWhatApplyDoes(t *testing.T) {
	h := modtest.New()
	kv := map[string]any{"path": "/etc/app/conf.d/env", "content": "KEY=1\n", "validate": "app --check\napp --lint <x>\n", "owner": "app", "mode": "0600"}
	want := "+\nnew directory: /etc/app\nowner: app\nmode: 0600\nvalidate: app --check\napp --lint (secret)\n@@ -0,0 +1 @@\n+KEY=1"
	if got, _ := modtest.Plan(t, h, newTestStep(t, kv)); got != want {
		t.Errorf("two new directories: got %q, want %q", got, want)
	}
	h.Dirs = append(h.Dirs, "/etc/app")
	if got, _ := modtest.Plan(t, h, newTestStep(t, map[string]any{"path": "/etc/app/conf.d/env", "content": "KEY=1\n"})); got != "+\nnew directory: /etc/app/conf.d\n@@ -0,0 +1 @@\n+KEY=1" {
		t.Errorf("one new directory, no attributes: got %q", got)
	}
	h.Put("/etc/app/conf.d/env", "KEY=1\n")
	if got, _ := modtest.Plan(t, h, newTestStep(t, kv)); got != "~\nowner: root -> app\nmode: 0644 -> 0600" {
		t.Errorf("only attributes change: got %q", got)
	}
	h.Put("/etc/app/conf.d/env", "KEY=0\n")
	if got, _ := modtest.Plan(t, h, newTestStep(t, map[string]any{"path": "/etc/app/conf.d/env", "content": "KEY=1\n", "validate": "app --check"})); got != "~\nvalidate: app --check\n@@ -1 +1 @@\n-KEY=0\n+KEY=1" {
		t.Errorf("a file that exists: got %q", got)
	}
}

// Secrets in output: content with a secret part that has no text holds a
// secret. The rules for removed lines apply, the file gets a record, and
// the part shows as (secret).
func TestEmptySecret(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.env", "a=1\ntoken=tk-12345\n")
	if got := apply(t, h, map[string]any{"path": "/etc/app.env", "content": "a=1\n<>"}); got != "~\n@@ -2 +1,0 @@\n-"+hidden {
		t.Errorf("a secret part without text at the end: got %q", got)
	}
	if _, ok := h.Files[recordPath(h, "/etc/app.env")]; !ok {
		t.Error("the file has no record")
	}
	if got := apply(t, h, map[string]any{"path": "/etc/app.env", "content": "a=1\nKEY=<>\n"}); got != "~\n@@ -1,0 +2 @@\n+KEY=(secret)" {
		t.Errorf("a secret part without text in a line: got %q", got)
	}
}

// Connection: a record that winch cannot read, such as an empty file after a
// power loss, matches no file. The plan and apply work, and the plan
// hides each removed line of the file until winch writes the file again.
func TestEmptyRecord(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app/env", "KEY=old\n")
	h.Put(recordPath(h, "/etc/app/env"), "")
	if got := apply(t, h, map[string]any{"path": "/etc/app/env", "content": "KEY=none\n"}); got != "~\n@@ -1 +1 @@\n-"+hidden+"\n+KEY=none" {
		t.Errorf("content: got %q", got)
	}
	if got := apply(t, h, map[string]any{"path": "/etc/app/env", "content": "KEY=new\n"}); got != "~\n@@ -1 +1 @@\n-KEY=none\n+KEY=new" {
		t.Errorf("after the write: got %q", got)
	}
	h.Put(recordPath(h, "/etc/app/env"), "")
	if got := apply(t, h, map[string]any{"path": "/etc/app/env", "absent": true}); got != "-" || h.Text("/etc/app/env") != "(no file)" {
		t.Errorf("absent: got %q", got)
	}
}
