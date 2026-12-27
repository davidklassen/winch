package cmd

import (
	"slices"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/modtest"
)

func newTestStep(t *testing.T, kv map[string]any) module.Step {
	t.Helper()
	s, err := Module.NewStep(modtest.Fields(kv), false)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// Modules, cmd: without creates or unless, the command runs every time,
// as root, in /, with the limit of 10 minutes.
func TestEveryTime(t *testing.T) {
	h := modtest.New()
	s := newTestStep(t, map[string]any{"command": "systemctl reload app"})
	plan, c := modtest.Plan(t, h, s)
	if plan != "!\nruns every time" || !c.Every || !c.Runs || s.Reads() || s.Path().Real != "" {
		t.Errorf("got %q, %+v", plan, c)
	}
	if len(h.Ran) != 0 {
		t.Errorf("the check ran %v", h.Ran)
	}
	if err := c.Apply(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	if want := []helper.Command{{Script: "systemctl reload app", Limit: 10 * time.Minute}}; !slices.Equal(h.Ran, want) {
		t.Errorf("ran %+v", h.Ran)
	}
}

// Modules, cmd: creates: the step is ok when the path exists.
func TestCreates(t *testing.T) {
	h := modtest.New()
	s := newTestStep(t, map[string]any{"command": "make install", "creates": "/usr/local/bin//app"})
	plan, c := modtest.Plan(t, h, s)
	if plan != "!" || c.Every || !c.Runs || !s.Reads() {
		t.Errorf("got %q, %+v", plan, c)
	}
	h.Files["/usr/local/bin/app"] = &modtest.File{Kind: "directory"}
	if plan, _ := modtest.Plan(t, h, s); plan != "ok" {
		t.Errorf("the path exists: got %q", plan)
	}
}

// Modules, cmd: unless: the step is ok when the command exits 0. user,
// dir, and timeout apply to the command and to unless.
func TestUnless(t *testing.T) {
	h := modtest.New()
	h.Commands["psql -c check"] = modtest.Result{Code: 1}
	s := newTestStep(t, map[string]any{"command": "createdb app", "unless": "psql -c check", "user": "postgres", "dir": "/var/lib/../lib/postgresql", "timeout": "90s"})
	plan, c := modtest.Plan(t, h, s)
	if plan != "!\nuser: postgres\ndir: /var/lib/postgresql" || c.Every || !s.Reads() {
		t.Errorf("got %q, %+v", plan, c)
	}
	if err := c.Apply(t.Context(), h); err != nil {
		t.Fatal(err)
	}
	want := []helper.Command{
		{Script: "psql -c check", Limit: 90 * time.Second, User: "postgres", Dir: "/var/lib/postgresql"},
		{Script: "createdb app", Limit: 90 * time.Second, User: "postgres", Dir: "/var/lib/postgresql"},
	}
	if !slices.Equal(h.Ran, want) {
		t.Errorf("ran %+v", h.Ran)
	}
	h.Commands["psql -c check"] = modtest.Result{}
	if plan, _ := modtest.Plan(t, h, s); plan != "ok" {
		t.Errorf("unless exits 0: got %q", plan)
	}
	h.Commands["psql -c check"] = modtest.Result{Err: helper.ErrLimit, Output: "out\n", Stderr: "waiting\n"}
	if _, err := s.Check(t.Context(), h); err == nil || err.Error() != "unless: the command ran longer than its limit of 90s: waiting" {
		t.Errorf("unless is stopped: got %v", err)
	}
	h.Commands["psql -c check"] = modtest.Result{Err: helper.ErrNotDir}
	if _, err := s.Check(t.Context(), h); err == nil || err.Error() != "unless: /var/lib/postgresql is not a directory" {
		t.Errorf("dir is a file: got %v", err)
	}
}

// cmd: when unless cannot start because its user or its dir does not
// exist yet, the plan shows the command as one that will run. An earlier
// step can create them. At apply, the command then fails the step.
func TestUnlessCannotStart(t *testing.T) {
	for cause, want := range map[error]string{
		helper.ErrNoDir:  "the directory /srv/app does not exist",
		helper.ErrNoUser: "no user app on the host",
	} {
		h := modtest.New()
		h.Commands["test -f done"] = modtest.Result{Err: cause}
		h.Commands["make install"] = modtest.Result{Err: cause}
		s := newTestStep(t, map[string]any{"command": "make install", "unless": "test -f done", "user": "app", "dir": "/srv/app"})
		plan, c := modtest.Plan(t, h, s)
		if plan != "!\nuser: app\ndir: /srv/app" || c.Every || !c.Runs {
			t.Fatalf("%v: got %q, %+v", cause, plan, c)
		}
		if err := c.Apply(t.Context(), h); err == nil || err.Error() != want {
			t.Errorf("%v: apply: got %v", cause, err)
		}
	}
}

// Security: a dir with a symbolic link that winch does not follow fails
// the step, in the plan when the step has unless.
func TestDirLink(t *testing.T) {
	const want = "dir /srv/app/conf: the path goes through a symbolic link that a user other than root can change"
	h := modtest.New()
	h.Commands["test -f done"] = modtest.Result{Err: helper.ErrLink}
	h.Commands["touch made"] = modtest.Result{Err: helper.ErrLink}
	s := newTestStep(t, map[string]any{"command": "touch made", "unless": "test -f done", "dir": "/srv/app/conf"})
	if _, err := s.Check(t.Context(), h); err == nil || err.Error() != "unless: "+want {
		t.Errorf("the plan: got %v", err)
	}
	_, c := modtest.Plan(t, h, newTestStep(t, map[string]any{"command": "touch made", "dir": "/srv/app/conf"}))
	if err := c.Apply(t.Context(), h); err == nil || err.Error() != want {
		t.Errorf("apply: got %v", err)
	}
}

// Output: the error of a failed command has its exit status and its
// output.
func TestFails(t *testing.T) {
	h := modtest.New()
	h.Commands["nginx -t"] = modtest.Result{Code: 1, Output: "nginx: [emerg] unknown directive\nnginx: test failed\n"}
	_, c := modtest.Plan(t, h, newTestStep(t, map[string]any{"command": "nginx -t"}))
	err := c.Apply(t.Context(), h)
	if err == nil || err.Error() != "exit status 1: nginx: [emerg] unknown directive\nnginx: test failed" {
		t.Errorf("got %v", err)
	}
	h.Commands["nginx -t"] = modtest.Result{Code: 3}
	if err := c.Apply(t.Context(), h); err == nil || err.Error() != "exit status 3" {
		t.Errorf("no output: got %v", err)
	}
	h.Commands["nginx -t"] = modtest.Result{Err: helper.ErrLimit, Output: "x\n"}
	if err := c.Apply(t.Context(), h); err == nil || err.Error() != "the command ran longer than its limit of 10m: x" {
		t.Errorf("stopped: got %v", err)
	}
}

// Modules: the errors of the fields of a step.
func TestStepErrors(t *testing.T) {
	tests := []struct {
		kv   map[string]any
		want string
	}{
		{map[string]any{"command": "a", "timeout": "0s"}, "timeout must be more than 0"},
	}
	for _, tt := range tests {
		_, err := Module.NewStep(modtest.Fields(tt.kv), false)
		if err == nil || err.Error() != tt.want {
			t.Errorf("%v: got %v, want %s", tt.kv, err, tt.want)
		}
	}
}

// Output: a cmd that will run shows the whole command when the command
// has several lines or the step has a name, with its user and dir.
func TestWholeCommand(t *testing.T) {
	two := map[string]any{"command": "true\nrm -rf /srv/<x>\n", "user": "deploy", "dir": "/srv"}
	tests := []struct {
		kv    map[string]any
		named bool
		want  string
	}{
		{two, false, "!\nruns every time\nuser: deploy\ndir: /srv\ntrue\nrm -rf /srv/(secret)"},
		{map[string]any{"command": "make install"}, false, "!\nruns every time"},
		{map[string]any{"command": "make install"}, true, "!\nruns every time\nmake install"},
		{map[string]any{"command": "make install", "creates": "/usr/bin/app"}, true, "!\nmake install"},
	}
	for _, tt := range tests {
		s, err := Module.NewStep(modtest.Fields(tt.kv), tt.named)
		if err != nil {
			t.Fatal(err)
		}
		if plan, _ := modtest.Plan(t, modtest.New(), s); plan != tt.want {
			t.Errorf("%v, named %v: got %q, want %q", tt.kv, tt.named, plan, tt.want)
		}
	}
}

// Output: an unless that did not exit with 0 and wrote to stderr shows
// that output under the step. Its stdout does not show.
func TestUnlessStderr(t *testing.T) {
	kv := map[string]any{"command": "createdb app", "unless": "psql -lqt | grep -qw app"}
	for _, tt := range []struct {
		result modtest.Result
		want   string
	}{
		{modtest.Result{Code: 1, Output: "list\n", Stderr: "psql: error: no role\n  hint\n"}, "!\nunless:\npsql: error: no role\n  hint"},
		{modtest.Result{Code: 1, Output: "list\n"}, "!"},
		{modtest.Result{Code: 0, Stderr: "warning\n"}, "ok"},
	} {
		h := modtest.New()
		h.Commands["psql -lqt | grep -qw app"] = tt.result
		if plan, _ := modtest.Plan(t, h, newTestStep(t, kv)); plan != tt.want {
			t.Errorf("%+v: got %q, want %q", tt.result, plan, tt.want)
		}
	}
}
