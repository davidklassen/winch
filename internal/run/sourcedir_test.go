package run_test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/fakehost"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/protocol"
	"github.com/davidklassen/winch/internal/run"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/vmtest"
)

func sourceDirProject(t *testing.T, files map[string]string) (string, *project.Project) {
	t.Helper()
	all := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n",
		"pipelines/site.yaml": steps(`      - dir:
          path: /opt/app
          source: ../site
          purge: true
        then: reload app
`),
		"site/index.html":    "index\n",
		"site/css/main.css":  "css\n",
		"site/css/print.css": "print\n",
	}
	for name, content := range files {
		all[name] = content
	}
	dir := vmtest.WriteProject(t, all)
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{})
	if err != nil {
		t.Fatal(err)
	}
	return dir, p
}

// spec: Modules/file, dir, link (dir with source); Running a pipeline/Plan
func TestDirSourcePlan(t *testing.T) {
	_, p := sourceDirProject(t, nil)
	h := fakehost.New()
	h.SetFile("web1", "/opt/app/css/main.css", "old\n")
	h.SetFile("web1", "/opt/app/css/print.css", "print\n")
	plan := run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
	var out, errOut bytes.Buffer
	plan.Write(plain(&out), plain(&errOut))
	want := `web1
  s
    ~ file /opt/app/css/main.css
        @@ -1,1 +1,1 @@
        -old
        +css
    + file /opt/app/index.html
        owner root, group root, mode 0644
        @@ -0,0 +1,1 @@
        +index
        then: reload app

1 host: 1 to change, 0 unchanged, 0 unknown
`
	got, _, _ := strings.Cut(out.String(), "plan ")
	if got != want || errOut.Len() != 0 {
		t.Errorf("plan:\n%s\nstderr:\n%s\nwant:\n%s", got, errOut.String(), want)
	}
	wantKeep := map[string][]string{
		"web1 /opt/app":     {"/opt/app/css", "/opt/app/css/main.css", "/opt/app/css/print.css", "/opt/app/index.html"},
		"web1 /opt/app/css": {"/opt/app/css/main.css", "/opt/app/css/print.css"},
	}
	if !reflect.DeepEqual(h.DirKeep, wantKeep) {
		t.Errorf("purged directories with their kept paths = %q, want %q", h.DirKeep, wantKeep)
	}
	var addrs []string
	for _, pl := range plan.Stages[0].Hosts[0].Steps {
		addrs = append(addrs, pl.Address)
	}
	if want := []string{"s#1[0]", "s#1[1]", "s#1[2]", "s#1[3]", "s#1[4]"}; !slices.Equal(addrs, want) {
		t.Errorf("addresses = %q, want %q", addrs, want)
	}
}

// spec: Modules/file, dir, link (dir with source); Running a pipeline/Apply
func TestDirSourceApply(t *testing.T) {
	dir, p := sourceDirProject(t, nil)
	h := fakehost.New()
	plan := run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
	var out, errOut bytes.Buffer
	if !run.Apply(context.Background(), plan, h.Connector(), run.Text(plain(&out), plain(&errOut))).OK() {
		t.Fatalf("apply failed: %s", errOut.String())
	}
	want := `web1: s: + file /opt/app/css/main.css
web1: s: + file /opt/app/css/print.css
web1: s: + file /opt/app/index.html
web1: access check after the run passed
`
	if got, _, _ := strings.Cut(out.String(), "\n\n"); got+"\n" != want {
		t.Errorf("apply:\n%s\nwant:\n%s", out.String(), want)
	}
	if want := []string{"command reload app", "access"}; !slices.Equal(h.Log["web1"], want) {
		t.Errorf("web1 ran %q, want %q", h.Log["web1"], want)
	}
	for path, content := range map[string]string{"/opt/app/index.html": "index\n", "/opt/app/css/main.css": "css\n", "/opt/app/css/print.css": "print\n"} {
		if got, _ := h.File("web1", path); got != content {
			t.Errorf("%s = %q, want %q", path, got, content)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "site", "css", "main.css"), []byte("new\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{})
	if err != nil {
		t.Fatal(err)
	}
	again := run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
	out.Reset()
	again.Write(plain(&out), plain(&errOut))
	want = `web1
  s
    ~ file /opt/app/css/main.css
        @@ -1,1 +1,1 @@
        -css
        +new
        then: reload app

1 host: 1 to change, 0 unchanged, 0 unknown
`
	if got, _, _ := strings.Cut(out.String(), "plan "); got != want {
		t.Errorf("second plan:\n%s\nwant:\n%s", got, want)
	}
}

// spec: Steps; CLI/Output (progress)
func TestDirSourceFailedThenLabel(t *testing.T) {
	_, p := sourceDirProject(t, nil)
	h := fakehost.New()
	h.FailCommand("web1", "reload app")
	plan := run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
	var out, errOut bytes.Buffer
	if run.Apply(context.Background(), plan, h.Connector(), run.Text(plain(&out), plain(&errOut))).OK() {
		t.Fatal("apply succeeded with a failing then")
	}
	if got, want := errOut.String(), "web1: s: failed: dir /opt/app: then: reload app: exit status 1\n"; got != want {
		t.Errorf("stderr = %q, want %q", got, want)
	}
	want := []protocol.Then{{Pipeline: "site", Stage: "s", Module: "dir", Mains: mains("/opt/app")}}
	if got := h.ThenOf("web1"); !reflect.DeepEqual(got, want) {
		t.Errorf("then records = %+v, want %+v", got, want)
	}
}

// spec: Running a pipeline/Plan (two steps for one path)
func TestDirSourceSamePath(t *testing.T) {
	_, p := sourceDirProject(t, map[string]string{
		"pipelines/site.yaml": steps(`      - dir:
          path: /opt/app
          source: ../site
      - file:
          path: /opt/app/index.html
          content: other
`),
	})
	plan := run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
	want := "s: file /opt/app/index.html: the path /opt/app/index.html is also in s#1[4] file /opt/app/index.html, with other arguments; use one step"
	if err := plan.Failed["web1"]; err == nil || err.Error() != want {
		t.Errorf("error = %v, want %s", err, want)
	}
}

// spec: Variables/Secrets in output
func TestDirSourceSecretPath(t *testing.T) {
	identity, recipient := ageKey(t)
	text, err := secret.Encrypt("hunter2", []age.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + recipient.String() + "]\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      token: !secret " + text + "\n",
		"pipelines/site.yaml":   steps("      - dir:\n          path: !tpl '/srv/{{ vars.token }}'\n          source: site\n"),
		"pipelines/site/css/a":  "a\n",
	})
	filter := secret.NewFilter()
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{Identity: secret.Identity{Path: identity}, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	h := fakehost.New()
	h.RemoveDir("web1", "/srv/hunter2/css")
	plan := run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
	var out, errOut bytes.Buffer
	plan.Write(plain(&out), plain(&errOut))
	for _, want := range []string{"    + dir /srv/(secret)/css\n", "    + file /srv/(secret)/css/a\n"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("the plan lacks %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String()+errOut.String(), "hunter2") {
		t.Errorf("the plan shows the secret:\n%s%s", out.String(), errOut.String())
	}
	if _, ok := h.File("web1", "/srv/hunter2/css/a"); ok {
		t.Fatal("the plan wrote a file")
	}
	if !run.Apply(context.Background(), plan, h.Connector(), run.Text(plain(&out), plain(&errOut))).OK() {
		t.Fatalf("apply: %s", errOut.String())
	}
	if got, _ := h.File("web1", "/srv/hunter2/css/a"); got != "a\n" {
		t.Errorf("the file on the host = %q", got)
	}
}

// spec: Handlers; Modules/file, dir, link (dir with source)
func TestDirSourceInHandler(t *testing.T) {
	p := loadWeb1(t, map[string]string{
		"pipelines/site.yaml": "stages:\n  - name: s\n    hosts: all\n    steps:\n      - file:\n          path: /etc/a\n          content: a\n        notify: deploy\n" +
			"    handlers:\n      deploy:\n        - dir:\n            path: /opt/app\n            source: site\n",
		"pipelines/site/a.txt": "a\n",
	})
	plan := run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
	if err := plan.Failed["web1"]; err != nil {
		t.Fatal(err)
	}
	var addrs []string
	for _, pl := range plan.Stages[0].Hosts[0].Steps {
		if pl.Handler != nil {
			for _, hs := range pl.Handler.Steps {
				addrs = append(addrs, hs.Address)
			}
		}
	}
	if want := []string{"s.deploy#1[0]", "s.deploy#1[1]"}; !slices.Equal(addrs, want) {
		t.Errorf("addresses = %q, want %q", addrs, want)
	}
}

// spec: Running a pipeline/Plan (two steps for one path)
func TestDirSourceSameStep(t *testing.T) {
	_, p := sourceDirProject(t, map[string]string{
		"pipelines/site.yaml": steps(`      - dir:
          path: /opt/app
          source: ../site
      - file:
          path: /opt/app/index.html
          source: ../site/index.html
      - dir:
          path: /opt/app/css
`),
	})
	plan := run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
	if err := plan.Failed["web1"]; err != nil {
		t.Errorf("steps with the arguments of a step of the source directory: %v", err)
	}
}
