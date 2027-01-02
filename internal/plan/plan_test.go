package plan

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/module/cmd"
	"github.com/davidklassen/winch/internal/module/file"
	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/project"
)

var modules = []*module.Module{file.Module, cmd.Module}

const hosts = "name: test\nhosts:\n  web1: {groups: [web]}\n  db1: {groups: [db]}\n"

var facts = map[string]map[string]any{
	"web1": {"os": map[string]any{"id": "debian", "version": "13"}},
	"db1":  {"os": map[string]any{"id": "ubuntu", "version": "24.04"}},
}

// load writes files into a new directory and loads the project.
// winch.yaml is the hosts constant followed by yaml.
func load(t *testing.T, yaml string, files map[string]string) *project.Project {
	t.Helper()
	dir := t.TempDir()
	if files == nil {
		files = map[string]string{}
	}
	files["winch.yaml"] = hosts + yaml
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p, errs := project.Load(t.Context(), dir, nil, modules, true)
	if len(errs) > 0 {
		t.Fatalf("load: %v", errs)
	}
	return p
}

// resolve returns the steps of all stages for the first host of the
// project, and the texts of the errors.
func resolve(t *testing.T, yaml string, files map[string]string) ([]*Step, []string) {
	t.Helper()
	_, steps, texts := resolveStages(t, yaml, files)
	return steps, texts
}

func resolveStages(t *testing.T, yaml string, files map[string]string) ([]*project.Stage, []*Step, []string) {
	t.Helper()
	p := load(t, yaml, files)
	scope := p.Values(facts).Host(p.Hosts[0])
	var texts []string
	steps, errs := Resolve(scope, p.Hosts[0], p, p.Stages, &Pending{})
	for _, err := range errs {
		texts = append(texts, err.Error())
	}
	return p.Stages, steps, texts
}

func mustResolve(t *testing.T, yaml string, files map[string]string) []*Step {
	t.Helper()
	steps, errs := resolve(t, yaml, files)
	if len(errs) > 0 {
		t.Fatalf("resolve: %v", errs)
	}
	return steps
}

// run makes the plan of the steps and returns its text with its errors.
func run(h module.Host, steps []*Step) (*Plan, string) {
	pending, err := ReadPending(context.Background(), h)
	if err != nil {
		return nil, "error: " + err.Error() + "\n"
	}
	p := Check(context.Background(), h, steps, pending, func(*Step) {})
	var b strings.Builder
	p.Text(func(indent, name string) { b.WriteString(indent + name + "\n") }, func(indent string, l Line) {
		b.WriteString(indent + string(l.Mark) + " " + l.Step.Title + "\n")
		if l.Every {
			b.WriteString(indent + "    runs every time\n")
		}
		for _, u := range slices.Concat(l.Under, l.Diff) {
			b.WriteString(indent + "    " + u + "\n")
		}
	})
	text := b.String()
	for _, err := range p.Errs {
		text += "error: " + err.Error() + "\n"
	}
	return p, text
}

func want(t *testing.T, what, got, want string) {
	t.Helper()
	if got != want {
		t.Errorf("%s:\n--- got\n%s--- want\n%s", what, got, want)
	}
}

// applied formats a line of apply as winch prints it, without the name
// of the host in front.
func applied(s *Step, c *module.Change) string {
	if c == nil {
		return s.Prefix() + s.Title + ": already in place\n"
	}
	return s.Prefix() + string(c.Mark) + " " + s.Title + "\n"
}

// apply applies the stage of the first step of the plan. It returns the lines
// of output, with the error as the last line, and the number of changes.
func apply(p *Plan, h module.Host) (string, int) {
	var b strings.Builder
	var stage *project.Stage
	if len(p.steps) > 0 {
		stage = p.steps[0].Stage
	}
	n, err := p.Apply(context.Background(), h, stage, func(context.Context) error { return nil }, func(*Step) {}, func(s *Step, c *module.Change) {
		b.WriteString(applied(s, c))
	})
	if err != nil {
		b.WriteString("error: " + err.Error() + "\n")
	}
	return b.String(), n
}

// Steps: the plan shows the name of a step, or else its module and its
// main value. hosts limits a step to hosts, and a false when skips it
// without evaluating its other fields.
func TestSteps(t *testing.T) {
	steps := mustResolve(t, `vars: {motd: hello}
steps:
  - file: {path: /etc/motd, content: !tpl "{{ vars.motd }}\n"}
  - file: {path: /etc/issue, content: "x\n"}
    name: the login banner
  - cmd: {command: "echo one\necho two"}
  - file: {path: /etc/db, content: a}
    hosts: db
  - file: {path: /etc/web, content: a}
    hosts: web,db1
  - file: {path: !expr 1 / 0, content: a}
    when: !expr host.facts.os.id == "ubuntu"
  - file: {path: /etc/hostname, content: !tpl "{{ host.name }}\n"}
    when: !expr host.facts.os.version == "13"
`, nil)
	var got []string
	for _, s := range steps {
		got = append(got, s.Title)
	}
	wantTitles := "file /etc/motd|the login banner|cmd echo one|file /etc/web|file /etc/hostname"
	if strings.Join(got, "|") != wantTitles {
		t.Errorf("got %q", got)
	}
}

// Steps: loop runs the step once per element, as item. loop: [] runs
// nothing.
func TestLoop(t *testing.T) {
	steps := mustResolve(t, `vars: {users: [alice, bob]}
steps:
  - file: {path: !tpl "/home/{{ item }}/.hushlogin", content: ""}
    loop: !expr vars.users
    name: !tpl "hush {{ item }}"
  - file: {path: !tpl "/srv/{{ item.name }}", content: !expr item.text}
    loop: [{name: a, text: x}]
  - cmd: {command: "true"}
    loop: []
`, nil)
	var got []string
	for _, s := range steps {
		got = append(got, s.Title+"="+s.Path().Real)
	}
	if strings.Join(got, "|") != "hush alice=/home/alice/.hushlogin|hush bob=/home/bob/.hushlogin|file /srv/a=/srv/a" {
		t.Errorf("got %q", got)
	}
}

// Steps: a when that returns no boolean, or a loop that returns no list,
// fails the host. Plan: the plan finds every error.
func TestResolveErrors(t *testing.T) {
	_, errs := resolve(t, `vars: {n: 3}
steps:
  - file: {path: /etc/a, content: a}
    when: !expr vars.n
  - cmd: {command: "true"}
    loop: !expr vars.n
  - file: {path: !expr vars.n, content: a, mode: !expr vars.n}
  - file: {path: !expr '"etc/b"', content: a}
    name: relative
  - cmd: {command: !expr '""', creates: !expr '"x"', dir: !expr '"y"'}
  - file: {path: /etc/f, content: a, owner: !expr 4294967295, group: !expr '"-1"', validate: !expr '""'}
  - file: {path: /etc/g, absent: !expr 1 == 1, content: a}
  - recipe: !include recipes/app.yaml
  - file: {path: /etc/c, source: files/none}
  - cmd: {command: "true", timeout: !expr '"soon"', unless: !tpl ""}
`, map[string]string{"recipes/app.yaml": "steps:\n  - file: {path: /etc/d, absent: !expr 1 == 1, mode: \"0600\"}\n"})
	wantErrs := []string{
		"file /etc/a: winch.yaml:8:11: when must evaluate to true or false, not 3",
		"cmd true: winch.yaml:10:11: loop must evaluate to a list, not 3",
		"file: winch.yaml:11:18: path must be an absolute path, not 3",
		`file: winch.yaml:11:50: mode must be a quoted string of 3 or 4 octal digits, such as "0644", not 3`,
		`relative: winch.yaml:12:18: path must be an absolute path, not "etc/b"`,
		`cmd: winch.yaml:14:20: command is empty`,
		`cmd: winch.yaml:14:41: creates must be an absolute path, not "x"`,
		`cmd: winch.yaml:14:59: dir must be an absolute path, not "y"`,
		"file /etc/f: winch.yaml:15:45: owner must be a name or a numeric ID from 0 to 4294967294, not 4294967295",
		`file /etc/f: winch.yaml:15:70: group must be a name or a numeric ID from 0 to 4294967294, not "-1"`,
		`file /etc/f: winch.yaml:15:94: validate is empty`,
		"file /etc/g: absent: true cannot be used with content",
		"app: file /etc/d: absent: true cannot be used with mode",
		"file /etc/c: winch.yaml:18:34: open files/none: no such file or directory",
		`cmd true: winch.yaml:19:61: unless is empty`,
		`cmd true: winch.yaml:19:37: timeout must be a duration, such as 90s, not "soon"`,
	}
	if strings.Join(errs, "\n") != strings.Join(wantErrs, "\n") {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(errs, "\n"), strings.Join(wantErrs, "\n"))
	}
}

// Recipes: a recipe step runs the steps of its recipe, each time a step
// uses it. Steps: its when and vars see the values where the step is
// written.
func TestRecipes(t *testing.T) {
	steps := mustResolve(t, `vars: {domain: shop.com, on: true}
steps:
  - recipe: !include recipes/site.yaml
    vars: {site: !tpl "www.{{ vars.domain }}"}
  - recipe: !include recipes/site.yaml
    vars: {site: blog, port: 8080}
    name: !tpl "Blog of {{ vars.domain }}"
  - recipe: !include recipes/site.yaml
    vars: {site: off}
    when: !expr '!vars.on'
  - recipe: {steps: [{cmd: {command: reload}}]}
`, map[string]string{
		"recipes/site.yaml":  "vars: {port: 80}\nsteps:\n  - file: {path: !tpl '/etc/sites/{{ vars.site }}', template: site.conf}\n  - recipe: !include inner.yaml\n    vars: {site: !expr vars.site}\n",
		"recipes/site.conf":  "listen {{ vars.port }};\n",
		"recipes/inner.yaml": "steps:\n  - cmd: {command: !tpl 'check {{ vars.site }}'}\n",
	})
	h := modtest.New()
	_, text := run(h, steps)
	want(t, "the plan", text, `  site
    + file /etc/sites/www.shop.com
        new directory: /etc/sites
        @@ -0,0 +1 @@
        +listen 80;
    inner
      ! cmd check www.shop.com
          runs every time
  site: Blog of shop.com
    + file /etc/sites/blog
        @@ -0,0 +1 @@
        +listen 8080;
    inner
      ! cmd check blog
          runs every time
  recipe
    ! cmd reload
        runs every time
`)
}

// Plan: the result of each step. A step that is ok has no line. Output:
// the block of a host.
func TestPlan(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/same, content: "same\n"}
  - file: {path: /etc/nginx.conf, content: "listen 8080;\n"}
  - file: {path: /etc/new, content: "a\n", mode: "0600"}
  - file: {path: /etc/old, absent: true}
  - cmd: {command: "make install", creates: /usr/bin/app}
  - cmd: {command: "nginx -s reload"}
`, nil)
	h := modtest.New()
	h.Put("/etc/same", "same\n")
	h.Put("/etc/nginx.conf", "listen 80;\n")
	h.Put("/etc/old", "x\n")
	h.Put("/usr/bin/app", "")
	p, text := run(h, steps)
	want(t, "the plan", text, `  ~ file /etc/nginx.conf
      @@ -1 +1 @@
      -listen 80;
      +listen 8080;
  + file /etc/new
      mode: 0600
      @@ -0,0 +1 @@
      +a
  - file /etc/old
  ! cmd nginx -s reload
      runs every time
`)
	// Plan: the plan writes nothing on the host.
	if h.Writes != 0 || len(h.Ran) != 0 || h.Text("/etc/old") != "x\n" {
		t.Errorf("the plan changed the host: %d writes, ran %v", h.Writes, h.Ran)
	}
	if !p.Changes() {
		t.Error("the plan has changes")
	}

	// Output: a change is a line with a mark, except a command that runs
	// every time.
	out, n := apply(p, h)
	want(t, "apply", out, "~ file /etc/nginx.conf\n+ file /etc/new\n- file /etc/old\n! cmd nginx -s reload\n")
	if n != 3 {
		t.Errorf("%d changes, want 3", n)
	}

	// Plan: the next plan after apply shows no change, except the steps
	// that run every time.
	p, text = run(h, steps)
	want(t, "the next plan", text, "  ! cmd nginx -s reload\n      runs every time\n")
	if p.Changes() {
		t.Error("a command that runs every time is not a change")
	}
}

// Plan: a step that reads the host shows known after when an earlier step
// runs a program and is not ok. Every other step shows its new value.
func TestKnownAfter(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/app.conf, mode: "0644"}
  - cmd: {command: "make install", creates: /usr/bin/app}
    name: install the app
  - file: {path: /etc/app.env, mode: "0600"}
  - file: {path: /etc/app.conf.d, mode: "0700"}
  - cmd: {command: "app init", unless: "app status"}
  - cmd: {command: "app migrate", creates: /var/lib/app/db}
  - file: {path: /etc/motd, content: "hi\n"}
  - cmd: {command: "app reload"}
`, nil)
	h := modtest.New()
	h.Put("/etc/app.conf", "a=1\n")
	h.Put("/etc/app.env", "")
	h.Put("/etc/app.conf.d", "")
	p, text := run(h, steps)
	want(t, "a new host", text, `  ! install the app
      make install
  ? file /etc/app.env
      known after install the app
  ? file /etc/app.conf.d
      known after install the app
  ? cmd app init
      known after install the app
  ? cmd app migrate
      known after install the app
  + file /etc/motd
      @@ -0,0 +1 @@
      +hi
  ! cmd app reload
      runs every time
`)
	if len(h.Ran) != 0 {
		t.Errorf("the plan ran %v", h.Ran)
	}
	if !p.Changes() {
		t.Error("the plan has changes")
	}

	// Once the install step is ok, it causes no known after. The steps
	// after it show their own results.
	h.Put("/usr/bin/app", "")
	h.Commands["app status"] = modtest.Result{Code: 3}
	h.Put("/etc/motd", "hi\n")
	_, text = run(h, steps)
	want(t, "the app is installed", text, `  ~ file /etc/app.env
      mode: 0644 -> 0600
  ~ file /etc/app.conf.d
      mode: 0644 -> 0700
  ? cmd app init
      known after file /etc/app.conf.d
  ? cmd app migrate
      known after cmd app init
  ! cmd app reload
      runs every time
`)
}

// Plan: a command that runs every time causes no known after: the plan
// shows the steps after it as the host is now. A cmd with creates or
// unless that will run still does.
func TestEveryTimeIsNotKnownAfter(t *testing.T) {
	steps := mustResolve(t, `steps:
  - cmd: {command: "pg_ctlcluster 17 main reload"}
  - file: {path: /etc/pg_hba.conf, mode: "0600"}
  - file: {path: /etc/pg.conf, mode: "0640"}
  - cmd: {command: "make", creates: /usr/bin/app}
`, nil)
	h := modtest.New()
	h.Put("/etc/pg_hba.conf", "")
	h.Files["/etc/pg_hba.conf"].Mode = "0600"
	h.Put("/etc/pg.conf", "")
	h.Files["/etc/pg.conf"].Mode = "0640"
	h.Put("/usr/bin/app", "")
	p, text := run(h, steps)
	want(t, "the files have their modes", text, "  ! cmd pg_ctlcluster 17 main reload\n      runs every time\n")
	if p.Changes() {
		t.Error("the host is not unchanged")
	}

	h.Put("/etc/pg_hba.conf", "")
	h.Put("/etc/pg.conf", "")
	delete(h.Files, "/usr/bin/app")
	steps = append(steps, mustResolve(t, `steps:
  - file: {path: /etc/app.conf, mode: "0644"}
`, nil)...)
	h.Put("/etc/app.conf", "")
	_, text = run(h, steps)
	want(t, "the files have other modes", text, `  ! cmd pg_ctlcluster 17 main reload
      runs every time
  ~ file /etc/pg_hba.conf
      mode: 0644 -> 0600
  ~ file /etc/pg.conf
      mode: 0644 -> 0640
  ! cmd make
  ? file /etc/app.conf
      known after cmd make
`)
}

// Plan: two steps of a host that manage the same path are a plan error
// that names both.
func TestSamePath(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/motd, content: a}
  - file: {path: /etc//motd, absent: true}
    name: remove the motd
  - file: {path: /etc/motd, mode: "0600"}
  - file: {path: !tpl "/etc/{{ item }}", content: a}
    loop: [x, x]
`, nil)
	_, text := run(modtest.New(), steps)
	want(t, "the plan", text, `  + file /etc/motd
      @@ -0,0 +1 @@
      +a
      \ No newline at end of file
  + file /etc/x
      @@ -0,0 +1 @@
      +a
      \ No newline at end of file
error: remove the motd: /etc/motd is already managed by the file step at winch.yaml:6:5
error: file /etc/motd: /etc/motd is already managed by the file step at winch.yaml:6:5
error: file /etc/x: /etc/x is already managed by the file step at winch.yaml:10:5
`)
}

// Plan: the plan checks every step of a host, even after a check
// failed. A later step sees what an earlier step will leave at its path.
func TestPlanErrorsAndCopy(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/dir, content: a}
  - file: {path: /etc/none, mode: "0600"}
  - file: {path: /usr/bin/app, content: "#!/bin/sh\n", mode: "0755"}
  - cmd: {command: "make install", creates: /usr/bin/app}
  - file: {path: /etc/old, absent: true}
  - cmd: {command: "touch /etc/old", creates: /etc/old}
`, nil)
	h := modtest.New()
	h.Files["/etc/dir"] = &modtest.File{Kind: "directory"}
	h.Put("/etc/old", "")
	_, text := run(h, steps)
	want(t, "the plan", text, `  + file /usr/bin/app
      mode: 0755
      @@ -0,0 +1 @@
      +#!/bin/sh
  - file /etc/old
  ! cmd touch /etc/old
error: file /etc/dir: /etc/dir is a directory, not a file
error: file /etc/none: /etc/none does not exist
`)
}

// Apply: right before it changes a step, apply checks the step again. When
// the host changed since the plan, apply does what the step says and
// prints the real change. A step that is ok by then prints already in
// place.
func TestApplyChecksAgain(t *testing.T) {
	steps := mustResolve(t, `steps:
  - recipe: !include app.yaml
  - file: {path: /etc/b, content: "b\n"}
  - file: {path: /etc/c, content: "c\n"}
  - cmd: {command: "app init", creates: /var/lib/app}
`, map[string]string{"app.yaml": "steps:\n  - file: {path: /etc/a, content: \"a\\n\"}\n"})
	h := modtest.New()
	h.Put("/etc/b", "b\n")
	p, text := run(h, steps)
	want(t, "the plan", text, `  app
    + file /etc/a
        @@ -0,0 +1 @@
        +a
  + file /etc/c
      @@ -0,0 +1 @@
      +c
  ! cmd app init
`)
	// Between the plan and the change: someone writes /etc/a as the step
	// wants it, changes /etc/b, writes another /etc/c, and makes
	// /var/lib/app.
	h.Put("/etc/a", "a\n")
	h.Put("/etc/b", "other\n")
	h.Put("/etc/c", "other\n")
	h.Put("/var/lib/app", "")
	out, n := apply(p, h)
	want(t, "apply", out, "app: file /etc/a: already in place\n~ file /etc/b\n~ file /etc/c\ncmd app init: already in place\n")
	if n != 2 || h.Text("/etc/b") != "b\n" || h.Text("/etc/c") != "c\n" || len(h.Ran) != 0 {
		t.Errorf("%d changes, /etc/b is %q, /etc/c is %q, ran %v", n, h.Text("/etc/b"), h.Text("/etc/c"), h.Ran)
	}
}

// Order on a host: the steps run in order, and a failed step stops the
// host. Output: the error has the recipe, the step, and the output of
// the command.
func TestApplyStops(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/a, content: "a\n"}
  - recipe: !include nginx.yaml
  - file: {path: /etc/b, content: "b\n"}
`, map[string]string{"nginx.yaml": "steps:\n  - cmd: {command: reload}\n  - cmd: {command: nginx -t}\n  - file: {path: /etc/n, content: n}\n"})
	h := modtest.New()
	h.Commands["nginx -t"] = modtest.Result{Code: 1, Output: "nginx: [emerg] unknown directive\nnginx: test failed\n"}
	p, _ := run(h, steps)
	out, n := apply(p, h)
	want(t, "apply", out, "+ file /etc/a\nnginx: ! cmd reload\nerror: nginx: cmd nginx -t: exit status 1: nginx: [emerg] unknown directive\nnginx: test failed\n")
	if n != 1 || strings.Join(h.Paths(), " ") != "/etc/a" {
		t.Errorf("%d changes, the files are %v", n, h.Paths())
	}
	// A step whose check fails at apply stops the host too.
	steps = mustResolve(t, "steps:\n  - file: {path: /etc/a, content: a}\n  - file: {path: /etc/b, content: b}\n", nil)
	h = modtest.New()
	p, _ = run(h, steps)
	h.Files["/etc/a"] = &modtest.File{Kind: "directory"}
	out, _ = apply(p, h)
	want(t, "apply", out, "error: file /etc/a: /etc/a is a directory, not a file\n")
}

// Values: when the path of a template is a !tpl, the reads of the file
// are checked at plan.
func TestTemplatePath(t *testing.T) {
	_, errs := resolve(t, `vars: {site: shop, x: 1}
steps:
  - file: {path: /etc/a, template: !tpl "sites/{{ vars.site }}.conf"}
  - file: {path: /etc/b, template: !tpl "sites/{{ vars.site }}.txt"}
  - file: {path: /etc/c, template: !tpl "sites/broken.conf"}
`, map[string]string{
		"sites/shop.conf":   "a\nport {{ vars.port }}\n",
		"sites/broken.conf": "a {{ vars.x +\n",
	})
	wantErrs := []string{
		"file /etc/a: sites/shop.conf:2:9: vars.port is not set on web1",
		"file /etc/b: winch.yaml:8:36: open sites/shop.txt: no such file or directory",
	}
	if len(errs) != 3 || strings.Join(errs[:2], "\n") != strings.Join(wantErrs, "\n") || !strings.HasPrefix(errs[2], "file /etc/c: sites/broken.conf:1:") {
		t.Errorf("got\n%s", strings.Join(errs, "\n"))
	}
}

// Facts: when the facts of one host cannot be read, each expression
// that reads the facts of other hosts fails, whether it reads hosts
// directly or through a variable. A step that reads only host.facts or
// the names of hosts still resolves.
func TestPeerFacts(t *testing.T) {
	p := load(t, `vars: {dbs: !expr hosts}
steps:
  - file: {path: /etc/peers, content: !expr 'join(map(hosts, .facts.os.id), ",")'}
  - file: {path: /etc/self, content: !expr host.facts.os.id}
  - file: {path: /etc/names, content: !expr 'join(map(hosts, .name), ",")'}
  - file: {path: /etc/db, content: !expr 'vars.dbs[0].facts.os.id'}
`, nil)
	vs := p.Values(map[string]map[string]any{"web1": facts["web1"]})
	vs.Unread("db1", errors.New("unreachable: ssh: connect to host db1 port 22: Connection timed out"))
	steps, errs := Resolve(vs.Host(p.Hosts[0]), p.Hosts[0], p, p.Stages, &Pending{})
	const unread = ": gather the facts of db1: unreachable: ssh: connect to host db1 port 22: Connection timed out"
	if len(errs) != 2 || errs[0].Error() != "file /etc/peers: winch.yaml:7:39"+unread || errs[1].Error() != "file /etc/db: winch.yaml:10:36"+unread {
		t.Errorf("got %v", errs)
	}
	if len(steps) != 2 {
		t.Errorf("%d steps, want 2", len(steps))
	}
}

// withSecret loads a project whose vars.pw is the secret hunter2. yaml is
// the steps of the project.
func withSecret(t *testing.T, yaml string) []*Step {
	t.Helper()
	steps, errs := withSecretErrs(t, yaml)
	if len(errs) > 0 {
		t.Fatalf("resolve: %v", errs)
	}
	return steps
}

func withSecretErrs(t *testing.T, yaml string) ([]*Step, []string) {
	t.Helper()
	return withSecretFiles(t, yaml, nil)
}

func withSecretFiles(t *testing.T, yaml string, files map[string]string) ([]*Step, []string) {
	t.Helper()
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	w, err := age.Encrypt(&b, id.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, "hunter2"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	p := load(t, "recipients: ["+id.Recipient().String()+"]\nvars: {pw: !secret "+base64.StdEncoding.EncodeToString(b.Bytes())+"}\nsteps:\n"+yaml, files)
	key := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(key, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := p.ReadSecrets(t.Context(), key, key, nil); err != nil {
		t.Fatal(err)
	}
	steps, errs := Resolve(p.Values(facts).Host(p.Hosts[0]), p.Hosts[0], p, p.Stages, &Pending{})
	var texts []string
	for _, err := range errs {
		texts = append(texts, err.Error())
	}
	return steps, texts
}

// Secrets in output: every secret part of a printed value shows as
// (secret). Each field of each module gets a value that is computed
// from a secret, so a filter that only searches the output for the
// secret values of the project would miss it. No line of the plan, no
// line of apply, and no error shows the value.
func TestSecretFields(t *testing.T) {
	const (
		file = `  - file:
      path: !tpl "/etc/{{ upper(vars.pw) }}/a"
      content: !tpl "k={{ upper(vars.pw) }}\n"
      owner: !expr upper(vars.pw)
      group: !expr 'lower(vars.pw) + "g"'
      mode: !expr 'vars.pw != "" ? "0751" : "0644"'
      validate: !tpl "check {{ upper(vars.pw) }}"
`
		attrs = `  - file:
      path: !tpl "/etc/{{ upper(vars.pw) }}/a"
      owner: !expr 'len(vars.pw) * 143'
      group: !expr upper(vars.pw)
      mode: !expr 'vars.pw != "" ? "0751" : "0644"'
`
		absent = `  - file: {path: !tpl "/etc/{{ upper(vars.pw) }}/a", absent: true}
`
		cmd = `  - cmd:
      command: !tpl "run {{ upper(vars.pw) }}"
      unless: !tpl "test {{ upper(vars.pw) }}"
      user: !expr upper(vars.pw)
      dir: !tpl "/srv/{{ upper(vars.pw) }}/"
      timeout: !expr 'vars.pw != "" ? "7s" : "8s"'
`
	)
	// The values of the fields. No output may contain them.
	secrets := []string{"hunter2", "HUNTER2", "0751", "1001", "7s"}
	dir := &modtest.File{Kind: "directory"}
	app := helper.Info{Kind: "file", Owner: "app", UID: 5, Group: "app", GID: 5, Mode: "0600"}
	tests := []struct {
		name  string
		yaml  string
		setup func(h *modtest.Host)
		want  string
	}{
		{"a new file", file, func(*modtest.Host) {}, `  + file /etc/(secret)/a
      new directory: /etc/(secret)
      owner: (secret)
      group: (secret)
      mode: (secret)
      validate: check (secret)
      @@ -0,0 +1 @@
      +k=(secret)
+ file /etc/(secret)/a
`},
		{"a file with other attributes and content", file, func(h *modtest.Host) {
			h.Put("/etc/HUNTER2/a", "k=old\n")
			h.Files["/etc/HUNTER2/a"].Info = app
		}, `  ~ file /etc/(secret)/a
      owner: app -> (secret)
      group: app -> (secret)
      mode: 0600 -> (secret)
      validate: check (secret)
      @@ -1 +1 @@
      -k=(secret)
      +k=(secret) (secret value changed)
~ file /etc/(secret)/a
`},
		{"a file with other attributes", attrs, func(h *modtest.Host) {
			h.Put("/etc/HUNTER2/a", "k=HUNTER2\n")
			h.Files["/etc/HUNTER2/a"].Info = app
		}, `  ~ file /etc/(secret)/a
      owner: app -> (secret)
      group: app -> (secret)
      mode: 0600 -> (secret)
~ file /etc/(secret)/a
`},
		{"a file that is a directory", file, func(h *modtest.Host) { h.Files["/etc/HUNTER2/a"] = dir },
			"error: file /etc/(secret)/a: /etc/(secret)/a is a directory, not a file\n"},
		{"attributes of a file that does not exist", attrs, func(*modtest.Host) {},
			"error: file /etc/(secret)/a: /etc/(secret)/a does not exist\n"},
		{"an unknown owner", file, func(h *modtest.Host) { h.WriteErr = helper.ErrNoUser }, `  + file /etc/(secret)/a
      new directory: /etc/(secret)
      owner: (secret)
      group: (secret)
      mode: (secret)
      validate: check (secret)
      @@ -0,0 +1 @@
      +k=(secret)
error: file /etc/(secret)/a: user "(secret)" does not exist on the host
`},
		{"an unknown group", attrs, func(h *modtest.Host) {
			h.Put("/etc/HUNTER2/a", "")
			h.WriteErr = helper.ErrNoGroup
		}, `  ~ file /etc/(secret)/a
      owner: root -> (secret)
      group: root -> (secret)
      mode: 0644 -> (secret)
error: file /etc/(secret)/a: group "(secret)" does not exist on the host
`},
		{"a write that fails", file, func(h *modtest.Host) {
			h.Put("/etc/HUNTER2/a", "k=HUNTER2\n")
			h.Files["/etc/HUNTER2/a"].Info = helper.Info{Kind: "file", Owner: "HUNTER2", Group: "hunter2g", Mode: "0751"}
			h.Files["/etc/HUNTER2/a"].Content = []byte("\n")
			h.WriteErr = errors.New("read-only file system")
		}, `  ~ file /etc/(secret)/a
      validate: check (secret)
      @@ -1 +1 @@
      -(line hidden: may contain a secret)
      +k=(secret)
error: file /etc/(secret)/a: write /etc/(secret)/a: read-only file system
`},
		{"validate fails", file, func(h *modtest.Host) {
			h.Put("/etc/HUNTER2/a", "k=HUNTER2\n")
			h.Files["/etc/HUNTER2/a"].Info = helper.Info{Kind: "file", Owner: "HUNTER2", Group: "hunter2g", Mode: "0751"}
			h.Files["/etc/HUNTER2/a"].Content = []byte("x\n")
			h.Commands["check HUNTER2"] = modtest.Result{Err: helper.ErrLimit}
		}, `  ~ file /etc/(secret)/a
      validate: check (secret)
      @@ -1 +1 @@
      -(line hidden: may contain a secret)
      +k=(secret)
error: file /etc/(secret)/a: validate: timed out after 10m
`},
		{"a file to remove", absent, func(h *modtest.Host) { h.Put("/etc/HUNTER2/a", "") },
			"  - file /etc/(secret)/a\n- file /etc/(secret)/a\n"},
		{"two steps on one path", file + absent, func(*modtest.Host) {}, `  + file /etc/(secret)/a
      new directory: /etc/(secret)
      owner: (secret)
      group: (secret)
      mode: (secret)
      validate: check (secret)
      @@ -0,0 +1 @@
      +k=(secret)
error: file /etc/(secret)/a: /etc/(secret)/a is already managed by the file step at winch.yaml:8:5
`},
		{"a command", cmd, func(h *modtest.Host) { h.Commands["test HUNTER2"] = modtest.Result{Code: 1} },
			"  ! cmd run (secret)\n      user: (secret)\n      dir: /srv/(secret)\n! cmd run (secret)\n"},
		{"creates", strings.Replace(cmd, `unless: !tpl "test {{ upper(vars.pw) }}"`, `creates: !tpl "/srv/{{ upper(vars.pw) }}/./done"`, 1), func(*modtest.Host) {},
			"  ! cmd run (secret)\n      user: (secret)\n      dir: /srv/(secret)\n! cmd run (secret)\n"},
		{"unless runs too long", cmd, func(h *modtest.Host) { h.Commands["test HUNTER2"] = modtest.Result{Err: helper.ErrLimit} },
			"error: cmd run (secret): unless: timed out after (secret)\n"},
		{"dir is a file", cmd, func(h *modtest.Host) { h.Commands["test HUNTER2"] = modtest.Result{Err: helper.ErrNotDir} },
			"error: cmd run (secret): unless: cannot change to directory /srv/(secret): not a directory\n"},
		{"no user at apply", cmd, func(h *modtest.Host) {
			h.Commands["test HUNTER2"] = modtest.Result{Err: helper.ErrNoUser}
			h.Commands["run HUNTER2"] = modtest.Result{Err: helper.ErrNoUser}
		}, "  ! cmd run (secret)\n      user: (secret)\n      dir: /srv/(secret)\nerror: cmd run (secret): user \"(secret)\" does not exist on the host\n"},
		{"no dir at apply", cmd, func(h *modtest.Host) {
			h.Commands["test HUNTER2"] = modtest.Result{Err: helper.ErrNoDir}
			h.Commands["run HUNTER2"] = modtest.Result{Err: helper.ErrNoDir}
		}, "  ! cmd run (secret)\n      user: (secret)\n      dir: /srv/(secret)\nerror: cmd run (secret): cannot change to directory /srv/(secret): no such file or directory\n"},
		{"the command runs too long", cmd, func(h *modtest.Host) {
			h.Commands["test HUNTER2"] = modtest.Result{Code: 1}
			h.Commands["run HUNTER2"] = modtest.Result{Err: helper.ErrLimit}
		}, "  ! cmd run (secret)\n      user: (secret)\n      dir: /srv/(secret)\nerror: cmd run (secret): timed out after (secret)\n"},
	}
	for _, tt := range tests {
		h := modtest.New()
		tt.setup(h)
		p, text := run(h, withSecret(t, tt.yaml))
		if len(p.Errs) == 0 {
			out, _ := apply(p, h)
			text += out
		}
		want(t, tt.name, text, tt.want)
		for _, secret := range secrets {
			if strings.Contains(text, secret) {
				t.Errorf("%s: the output shows %s", tt.name, secret)
			}
		}
	}

	// The errors of the fields themselves.
	for yaml, wantErr := range map[string]string{
		`  - file: {path: !expr vars.pw, content: a}`:                                                "file: winch.yaml:8:18: path must be an absolute path, not a secret value",
		`  - cmd: {command: !tpl "run {{ vars.pw }}", timeout: !expr 'vars.pw != "" ? "0s" : "1s"'}`: "cmd run (secret): timeout must be greater than 0, not (secret)",
	} {
		_, errs := withSecretErrs(t, yaml+"\n")
		if len(errs) != 1 || errs[0] != wantErr {
			t.Errorf("%s: got %q, want %s", yaml, errs, wantErr)
		}
	}
}

// Output: the plan leaves out a directory that an earlier step of the
// host creates. A recipe shows as the name of its file and the name of
// its step, in errors too.
func TestCreatesOnceAndRecipeName(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/app/conf.d/a, content: "a\n"}
  - file: {path: /etc/app/conf.d/b, content: "b\n"}
  - file: {path: /etc/app/keys/c, content: "c\n"}
  - recipe: !include recipes/site.yaml
    name: Shop site
  - recipe: {steps: [{file: {path: /etc/none2, mode: "0600"}}]}
    name: In place
`, map[string]string{"recipes/site.yaml": "steps:\n  - file: {path: /etc/none, mode: \"0600\"}\n"})
	_, text := run(modtest.New(), steps)
	want(t, "the plan", text, `  + file /etc/app/conf.d/a
      new directory: /etc/app
      @@ -0,0 +1 @@
      +a
  + file /etc/app/conf.d/b
      @@ -0,0 +1 @@
      +b
  + file /etc/app/keys/c
      new directory: /etc/app/keys
      @@ -0,0 +1 @@
      +c
error: site: Shop site: file /etc/none: /etc/none does not exist
error: recipe: In place: file /etc/none2: /etc/none2 does not exist
`)
}

// Secrets in output: an error of a template whose path reads a secret
// shows the position of the step, and no path.
func TestSecretTemplatePath(t *testing.T) {
	_, errs := withSecretFiles(t, `  - file: {path: /etc/a, template: !tpl "sites/{{ vars.pw }}.conf"}
  - file: {path: /etc/b, template: !tpl "sites/{{ vars.pw }}.txt"}
  - file: {path: /etc/c, source: !tpl "sites/{{ vars.pw }}.bin"}
`, map[string]string{"sites/hunter2.conf": "a\nport {{ vars.port }}\n"})
	want(t, "the errors", strings.Join(errs, "\n"), `file /etc/a: winch.yaml:8:36: the error is hidden because the expression references a secret
file /etc/b: winch.yaml:9:36: the error is hidden because the expression references a secret
file /etc/c: winch.yaml:10:34: the error is hidden because the expression references a secret`)
}

// Plan: a step that the plan cannot check is a plan error, even after
// a command that will run. A file step without content on a file that
// exists shows known after.
func TestCannotCheckAfterCommand(t *testing.T) {
	h := modtest.New()
	h.Files["/etc/resolv.conf"] = &modtest.File{Kind: "link"}
	h.Put("/etc/hostname", "web1\n")
	h.Put("/etc/there.conf", "")
	_, text := run(h, mustResolve(t, `steps:
  - cmd: {command: clear, creates: /var/cleared}
  - file: {path: /etc/resolv.conf, content: "nameserver 1.1.1.1\n"}
  - file: {path: /etc/hostname/x, content: "x\n"}
  - file: {path: /etc/there.conf, mode: "0600"}
`, nil))
	want(t, "the plan", text, `  ! cmd clear
  ? file /etc/there.conf
      known after cmd clear
error: file /etc/resolv.conf: /etc/resolv.conf is a symbolic link, not a file
error: file /etc/hostname/x: write /etc/hostname/x: /etc/hostname is not a directory
`)
}

// The plan knows the directories that an earlier file step will create,
// so a later cmd step whose creates names one of them is ok.
func TestViewHoldsNewDirs(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /opt/app/etc/conf, content: "x\n"}
  - cmd: {command: make dirs, creates: /opt/app/etc}
`, nil)
	_, text := run(modtest.New(), steps)
	want(t, "the plan", text, `  + file /opt/app/etc/conf
      new directory: /opt/app
      @@ -0,0 +1 @@
      +x
`)
}

// Plan, known after: a cmd with unless shows known after when an earlier
// step of the host has a change. A cmd with only creates does not.
func TestUnlessAfterChange(t *testing.T) {
	steps := mustResolve(t, `steps:
  - file: {path: /etc/app.conf, absent: true}
  - cmd: {command: "app --init", unless: "test -e /etc/app.conf"}
  - cmd: {command: "app --make", creates: /etc/app.conf}
  - file: {path: /etc/app.d, mode: "0600"}
`, nil)
	h := modtest.New()
	h.Put("/etc/app.d", "")
	h.Commands["test -e /etc/app.conf"] = modtest.Result{Code: 1}
	_, text := run(h, steps)
	want(t, "no earlier change", text, `  ! cmd app --init
  ? cmd app --make
      known after cmd app --init
  ? file /etc/app.d
      known after cmd app --init
`)
	h.Put("/etc/app.conf", "x\n")
	h.Ran = nil
	_, text = run(h, steps)
	want(t, "an earlier change", text, `  - file /etc/app.conf
  ? cmd app --init
      known after file /etc/app.conf
  ? cmd app --make
      known after cmd app --init
  ? file /etc/app.d
      known after cmd app --init
`)
	if len(h.Ran) != 0 {
		t.Errorf("the plan ran %v", h.Ran)
	}
}

const staged = `stages:
  - steps:
      - cmd: {command: "make install", creates: /usr/bin/app}
      - file: {path: /etc/a, content: "a\n"}
  - name: web
    steps:
      - recipe: !include nginx.yaml
      - file: {path: /etc/app.conf, mode: "0600"}
      - cmd: {command: reload}
  - steps:
      - file: {path: /etc/c, content: "c\n"}
`

var stagedFiles = map[string]string{"nginx.yaml": "steps:\n  - file: {path: /etc/nginx.conf, content: \"n\\n\"}\n"}

// Output: the block of a host shows the stage, when the project has
// stages, then the recipe, then each step. Stages: messages show the
// name of a stage, or else its number. Plan: a step that reads the
// host shows known after when an earlier step of the host, even one in
// an earlier stage, runs a program and is not ok.
func TestStagesInPlan(t *testing.T) {
	stages, steps, _ := resolveStages(t, staged, stagedFiles)
	h := modtest.New()
	h.Put("/etc/app.conf", "port 81\n")
	p, text := run(h, steps)
	want(t, "the plan", text, `  1
    ! cmd make install
    + file /etc/a
        @@ -0,0 +1 @@
        +a
  web
    nginx
      + file /etc/nginx.conf
          @@ -0,0 +1 @@
          +n
    ? file /etc/app.conf
        known after cmd make install
    ! cmd reload
        runs every time
  3
    + file /etc/c
        @@ -0,0 +1 @@
        +c
`)
	for from, lines := range []bool{true, true, true, false} {
		if got := p.LinesIn(stages[from:]); got != lines {
			t.Errorf("LinesIn(stages[%d:]) is %v", from, got)
		}
	}
	stages, steps, _ = resolveStages(t, "stages:\n  - steps: [{file: {path: /etc/a, content: a}}]\n  - steps: []\n  - steps: [{cmd: {command: reload}}]\n  - steps: []\n", nil)
	p, _ = run(modtest.New(), steps)
	if !p.LinesIn(stages[1:]) || !p.LinesIn(stages[2:]) || p.LinesIn(stages[3:]) || p.LinesIn(stages[1:2]) {
		t.Errorf("LinesIn: got %v %v %v", p.LinesIn(stages[1:]), p.LinesIn(stages[2:]), p.LinesIn(stages[3:]))
	}
}

// Plan: two steps on one host that manage the same path are a plan error, even
// when they are in two stages. The error starts with the stage.
func TestSamePathInTwoStages(t *testing.T) {
	steps := mustResolve(t, "stages:\n  - steps: [{file: {path: /etc/a, content: a}}]\n  - name: web\n    steps: [{file: {path: /etc/a, content: b}}]\n", nil)
	_, text := run(modtest.New(), steps)
	want(t, "the plan", text, `  1
    + file /etc/a
        @@ -0,0 +1 @@
        +a
        \ No newline at end of file
error: web: file /etc/a: /etc/a is already managed by the file step at winch.yaml:6:13
`)
}

// Order on a host: for each stage, the steps in order. Output: the lines
// of apply and the errors show the stage.
func TestApplyStage(t *testing.T) {
	stages, steps, _ := resolveStages(t, staged, stagedFiles)
	h := modtest.New()
	h.Put("/etc/app.conf", "port 81\n")
	h.Commands["reload"] = modtest.Result{Code: 1, Output: "no pid\n"}
	p, _ := run(h, steps)
	stage := func(i int) (string, int) {
		var b strings.Builder
		n, err := p.Apply(context.Background(), h, stages[i], func(context.Context) error { return nil }, func(*Step) {}, func(s *Step, c *module.Change) {
			b.WriteString(applied(s, c))
		})
		if err != nil {
			b.WriteString("error: " + err.Error() + "\n")
		}
		return b.String(), n
	}
	out, n := stage(0)
	want(t, "stage 1", out, "1: ! cmd make install\n1: + file /etc/a\n")
	if n != 2 || strings.Join(h.Paths(), " ") != "/etc/a /etc/app.conf" {
		t.Errorf("%d changes, the files are %v", n, h.Paths())
	}
	out, n = stage(1)
	want(t, "stage web", out, "web: nginx: + file /etc/nginx.conf\nweb: ~ file /etc/app.conf\nerror: web: cmd reload: exit status 1: no pid\n")
	if n != 2 || h.Text("/etc/c") != "(no file)" {
		t.Errorf("%d changes, /etc/c is %q", n, h.Text("/etc/c"))
	}
	out, n = stage(2)
	want(t, "stage 3", out, "3: + file /etc/c\n")
	if n != 1 {
		t.Errorf("%d changes", n)
	}
}

// Output: progress names the step that a host is at, in the plan and in apply.
func TestStepsOfProgress(t *testing.T) {
	stages, steps, _ := resolveStages(t, staged, stagedFiles)
	h := modtest.New()
	h.Put("/etc/app.conf", "port 81\n")
	var at []string
	add := func(s *Step) { at = append(at, s.Prefix()+s.Title) }
	p := Check(context.Background(), h, steps, &Pending{}, add)
	all := "1: cmd make install|1: file /etc/a|web: nginx: file /etc/nginx.conf|web: file /etc/app.conf|web: cmd reload|3: file /etc/c"
	if got := strings.Join(at, "|"); got != all {
		t.Errorf("the plan: got %s", got)
	}
	at = nil
	if _, err := p.Apply(context.Background(), h, stages[1], func(context.Context) error { return nil }, add, func(*Step, *module.Change) {}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(at, "|"); got != "web: nginx: file /etc/nginx.conf|web: file /etc/app.conf|web: cmd reload" {
		t.Errorf("apply: got %s", got)
	}
}

// Output: progress names the handler that a host is at, and the step
// inside it. Handlers: an error in a handler names the handler.
func TestHandlerInProgress(t *testing.T) {
	stages, steps, _ := resolveStages(t, "stages:\n  - name: web\n    steps:\n      - recipe: !include nginx.yaml\n", map[string]string{
		"nginx.yaml": "steps:\n  - file: {path: /etc/nginx.conf, content: \"n\\n\"}\n    on_change: reload\nhandlers:\n  reload:\n    - cmd: {command: reload}\n    - cmd: {command: check}\n"})
	h := modtest.New()
	h.Commands["check"] = modtest.Result{Code: 1}
	var at []string
	add := func(s *Step) { at = append(at, s.Prefix()+s.Title) }
	pending, err := ReadPending(context.Background(), h)
	if err != nil {
		t.Fatal(err)
	}
	p := Check(context.Background(), h, steps, pending, add)
	const all = "web: nginx: file /etc/nginx.conf|web: nginx: handler reload|web: nginx: handler reload: cmd reload|web: nginx: handler reload: cmd check"
	if got := strings.Join(at, "|"); got != all {
		t.Errorf("the plan: got %s", got)
	}
	at = nil
	_, err = p.Apply(context.Background(), h, stages[0], func(context.Context) error { return nil }, add, func(*Step, *module.Change) {})
	if err == nil || err.Error() != "web: nginx: handler reload: cmd check: exit status 1" {
		t.Errorf("apply: got %v", err)
	}
	if got := strings.Join(at, "|"); got != all {
		t.Errorf("apply: got %s", got)
	}
}
