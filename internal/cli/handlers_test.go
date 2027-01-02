package cli

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/module/modtest"
)

const pendingPath = "/var/lib/winch/projects/test/pending"

const siteRecipe = `steps:
  - file: {path: !tpl "/etc/sites/{{ vars.site }}", content: "s\n"}
    on_change: reload
  - file: {path: !tpl "/etc/sites/{{ vars.site }}.tls", content: "t\n"}
    on_change: reload
  - file: {path: !tpl "/etc/common-{{ vars.site }}", content: "c\n"}
    on_change: restart
handlers:
  check:
    - cmd: {command: check}
  reload:
    - cmd: {command: !tpl "reload {{ vars.site }}"}
`

// Handlers: on_change names a handler of the step's own recipe, or else
// of the project. A handler runs once, however many steps triggered it.
// The plan shows the steps of a handler under its line, and a command
// of a handler has no "runs every time" line. Apply prints one line for
// a handler that ran. Recipes: each use runs its own handlers. Order on
// a host: handlers run in the order they are declared. A handler of a
// recipe runs at the end of that use, and a handler of the project at
// the end of the stage, even when a step inside a recipe triggered it.
func TestHandlers(t *testing.T) {
	inProject(t, map[string]string{"site.yaml": siteRecipe, "winch.yaml": `name: shop
hosts: {web1: }
steps:
  - recipe: !include site.yaml
    vars: {site: shop}
  - recipe: !include site.yaml
    name: Blog
    vars: {site: blog}
  - file: {path: !tpl "/etc/{{ item }}", content: "x\n"}
    loop: [a, b]
    on_change: restart
  - cmd: {command: sync}
    on_change: notify
handlers:
  unused:
    - cmd: {command: unused}
  restart:
    - cmd: {command: restart}
    - file: {path: /etc/restarted, content: "r\n"}
  notify:
    - cmd: {command: notify}
`})
	ev := &events{}
	web1 := ev.host("web1")
	web1.Put("/etc/sites/blog.tls", "t\n")
	web1.Put("/etc/restarted", "r\n")
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	want := `web1
  site
    + file /etc/sites/shop
        @@ -0,0 +1 @@
        +s
    + file /etc/sites/shop.tls
        @@ -0,0 +1 @@
        +t
    + file /etc/common-shop
        @@ -0,0 +1 @@
        +c
    ! handler reload
        ! cmd reload shop
  site: Blog
    + file /etc/sites/blog
        @@ -0,0 +1 @@
        +s
    + file /etc/common-blog
        @@ -0,0 +1 @@
        +c
    ! handler reload
        ! cmd reload blog
  + file /etc/a
      @@ -0,0 +1 @@
      +x
  + file /etc/b
      @@ -0,0 +1 @@
      +x
  ! cmd sync
      runs every time
  ! handler restart
      ! cmd restart
  ! handler notify
      ! cmd notify

1 host: 1 to change, 0 unchanged

web1: site: + file /etc/sites/shop
web1: site: + file /etc/sites/shop.tls
web1: site: + file /etc/common-shop
web1: site: ! handler reload
web1: site: Blog: + file /etc/sites/blog
web1: site: Blog: + file /etc/common-blog
web1: site: Blog: ! handler reload
web1: + file /etc/a
web1: + file /etc/b
web1: ! cmd sync
web1: ! handler restart
web1: ! handler notify
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := strings.Join(ev.list, " "); got != "web1:reload shop web1:reload blog web1:sync web1:restart web1:notify" {
		t.Errorf("the host ran %s", got)
	}
	// Handlers: a cmd without creates or unless triggers its handler
	// each time it runs, and a host whose only lines are handlers that
	// will run counts as to change. No other handler is pending.
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	want = `web1
  ! cmd sync
      runs every time
  ! handler notify
      ! cmd notify

1 host: 1 to change, 0 unchanged

web1: ! cmd sync
web1: ! handler notify
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" || len(ev.list) != 7 {
		t.Errorf("the second run: got %d\n%s\n%s\nthe host ran %v", code, stdout, stderr, ev.list)
	}
}

// Apply: a step that is ok when apply checks it again triggers no handler.
// Order on a host: winch records nothing for it.
func TestStepInPlaceTriggersNoHandler(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - steps:
      - cmd: {command: setup, creates: /var/lib/setup}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
        on_change: reload
handlers:
  reload:
    - cmd: {command: reload}
`})
	web1 := memHost{Host: modtest.New()}
	web1.Hook = func(script string) {
		if script == "setup" {
			web1.Put("/etc/web", "w\n")
		}
	}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	plan, applied, _ := strings.Cut(stdout, "\n1 host: 1 to change, 0 unchanged\n\n")
	hasLines(t, "the plan", plan, "    + file /etc/web", "    ! handler reload", "        ! cmd reload")
	if applied != "web1: 1: ! cmd setup\nweb1: web: file /etc/web: already in place\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n" || code != exitOK || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if len(web1.Ran) != 1 || web1.Text(pendingPath) != "(no file)" {
		t.Errorf("the host ran %v, the records are %s", web1.Ran, web1.Text(pendingPath))
	}
}

const nginxProject = `name: shop
hosts: {web1: }
vars: {port: 80}
steps:
  - recipe: !include nginx.yaml
`

const nginxRecipe = `steps:
  - file: {path: /etc/nginx.conf, content: !tpl "listen {{ vars.port }};\n"}
    on_change: reload
handlers:
  reload:
    - cmd: {command: reload}
`

// Order on a host: before a step changes anything, winch records the
// handlers it triggers. A handler that fails stops the host, and its
// record stays. On the next run, the pending handler runs after the
// steps of its recipe, as the project defines it now, and the plan
// shows it. Handlers: a host whose only lines are handlers that will
// run counts as to change, and an error in a handler names the handler.
// Connection: the record is a file in the state of the project.
// Security: only root can read it.
func TestPendingHandler(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": nginxProject, "nginx.yaml": nginxRecipe})
	web1 := memHost{Host: modtest.New()}
	web1.Commands["reload"] = modtest.Result{Code: 1, Output: "bad config\n"}
	hosts := map[string]memHost{"web1": web1}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitFailed || !strings.HasSuffix(stdout, "\nweb1: nginx: + file /etc/nginx.conf\nweb1: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
		stderr != "web1: nginx: handler reload: cmd reload: exit status 1: bad config\nweb1: failed after 1 change\n" {
		t.Errorf("the first run: got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := web1.Text(pendingPath); got != `{"version":1,"pending":[{"stage":"","recipes":["nginx"],"handler":"reload"}]}` {
		t.Errorf("the records are %s", got)
	}
	if f := web1.Files[pendingPath]; f == nil || f.Mode != "0600" || f.Owner != "0" || !slices.Contains(web1.Private, pendingPath) {
		t.Errorf("the file of the records: %+v, private %v", f, web1.Private)
	}
	if got := strings.Join(web1.Log, ", "); got != "write "+pendingPath+", write /etc/nginx.conf" {
		t.Errorf("the host did: %s", got)
	}

	// The step is ok now. Only the pending handler has lines.
	code, stdout, stderr = memRun(t.Context(), t, "plan", options{exitCode: true}, hosts)
	want := `web1
  nginx
    ! handler reload
        ! cmd reload

1 host: 1 to change, 0 unchanged
`
	if code != exitChange || stdout != want || stderr != "" {
		t.Errorf("the plan: got %d\n%s\n%s", code, stdout, stderr)
	}

	// The project is fixed: the step writes a new file, and the handler
	// has a new command. The step runs before the handler.
	inProject(t, map[string]string{"winch.yaml": strings.Replace(nginxProject, "port: 80", "port: 8080", 1),
		"nginx.yaml": strings.Replace(nginxRecipe, "command: reload", "command: restart", 1)})
	var did []string
	web1.Fail = func(op string, done bool) error {
		if done {
			did = append(did, op)
		}
		return nil
	}
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitOK || stderr != "" || !strings.HasSuffix(stdout, "\nweb1: nginx: ~ file /etc/nginx.conf\nweb1: nginx: ! handler reload\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n") {
		t.Errorf("the resume: got %d\n%s\n%s", code, stdout, stderr)
	}
	hasLines(t, "the plan of the resume", stdout, "    ~ file /etc/nginx.conf", "    ! handler reload", "        ! cmd restart")
	// The record is there, so winch does not write it again. It removes
	// the record after the handler.
	if got := strings.Join(did, ", "); got != "snapshot, write /etc/nginx.conf, run restart, write "+pendingPath+", load sshd, login, stop timer" {
		t.Errorf("the host did: %s", got)
	}
	code, stdout, _ = memRun(t.Context(), t, "plan", options{}, hosts)
	if code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" {
		t.Errorf("the plan after the resume: got %d\n%s", code, stdout)
	}
}

const resumeProject = `name: shop
hosts: {web1: }
stages:
  - name: base
    steps:
      - file: {path: /etc/base, content: "b\n"}
        on_change: restart
  - name: web
    steps:
      - recipe: !include nginx.yaml
      - file: {path: /etc/motd, content: "m\n"}
        on_change: restart
      - cmd: {command: migrate, creates: /var/lib/migrated}
        on_change: notify
handlers:
  restart:
    - cmd: {command: restart}
  notify:
    - cmd: {command: notify}
`

const resumeRecipe = `steps:
  - file: {path: /etc/nginx.conf, content: "listen 80;\n"}
    on_change: reload
  - file: {path: /etc/nginx.d, content: "gzip on;\n"}
    on_change: reload
handlers:
  reload:
    - cmd: {command: reload}
`

// Guarantee 4, Order on a host: a run that stops at any point leaves a
// record for each handler whose step changed something, and the next run
// runs the handler. The first run loses the host at each write and each
// command in turn: before the host does it, or right after. After the
// second run, each handler ran after the last change of a step that
// triggers it, and no handler is pending.
func TestResumeAfterEachStop(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": resumeProject, "nginx.yaml": resumeRecipe})
	triggers := map[string][]string{
		"run reload":  {"write /etc/nginx.conf", "write /etc/nginx.d"},
		"run restart": {"write /etc/base", "write /etc/motd"},
		"run notify":  {"run migrate"},
	}
	lost := errors.New("the connection ended")
	resumed := 0 // the second runs whose plan shows a pending handler
	for _, after := range []bool{false, true} {
		for at := 1; ; at++ {
			web1 := memHost{Host: modtest.New()}
			web1.Hook = func(script string) {
				if script == "migrate" {
					web1.Put("/var/lib/migrated", "")
				}
			}
			var did []string
			n := 0
			web1.Fail = func(op string, done bool) error {
				switch {
				case !done:
					n++
					if n > at || n == at && !after {
						return lost
					}
				case n == at:
					did = append(did, op)
					return lost
				default:
					did = append(did, op)
				}
				return nil
			}
			hosts := map[string]memHost{"web1": web1}
			first, _, _ := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
			stopped := len(did)
			web1.Fail = func(op string, done bool) error {
				if done {
					did = append(did, op)
				}
				return nil
			}
			code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
			if code != exitOK || stderr != "" {
				t.Fatalf("stop %d, after %v: the second run: got %d\n%s\n%s", at, after, code, stdout, stderr)
			}
			if plan, _, _ := strings.Cut(stdout, "\n1 host: "); first != exitOK && strings.Contains(plan, "! handler") {
				resumed++
			}
			for handler, changes := range triggers {
				last := -1
				for i, op := range did {
					if slices.Contains(changes, op) {
						last = i
					}
				}
				if last >= 0 && !slices.Contains(did[last:], handler) {
					t.Errorf("stop %d, after %v: no %s after the last change:\n%s\nthe second run:\n%s",
						at, after, handler, strings.Join(did[:stopped], "\n"), strings.Join(did[stopped:], "\n"))
				}
			}
			if code, stdout, _ := memRun(t.Context(), t, "plan", options{}, hosts); code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" {
				t.Errorf("stop %d, after %v: the plan after the second run: got %d\n%s", at, after, code, stdout)
			}
			if first == exitOK {
				// A run without a stop: each handler ran once at each of
				// its places. Both stages trigger restart.
				for handler, want := range map[string]int{"run reload": 1, "run restart": 2, "run notify": 1} {
					if got := len(did) - len(slices.DeleteFunc(slices.Clone(did), func(op string) bool { return op == handler })); got != want {
						t.Errorf("a run without a stop: %d times %s", got, handler)
					}
				}
				break
			}
		}
	}
	if resumed < 10 {
		t.Errorf("%d second runs had a pending handler in the plan", resumed)
	}
}

const goneProject = `name: shop
hosts: {web1: }
stages:
  - name: base
    steps:
      - file: {path: /etc/base, content: "b\n"}
        on_change: restart
  - name: web
    steps:
      - recipe: !include nginx.yaml
handlers:
  restart:
    - cmd: {command: restart}
`

// Order on a host: when the project no longer has the handler, the use
// of its recipe, or its stage, the plan says what is gone, at the top of
// the host's block. Apply removes the record and prints a line. A
// record from before the project had stages counts as a record of a
// stage that is gone. With --stages, a pending handler of a stage that
// the run leaves out stays pending.
func TestPendingHandlerGone(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": goneProject, "nginx.yaml": resumeRecipe})
	web1 := memHost{Host: modtest.New()}
	web1.Put("/etc/base", "b\n")
	web1.Put("/etc/nginx.conf", "listen 80;\n")
	web1.Put("/etc/nginx.d", "gzip on;\n")
	web1.Put(pendingPath, `{"version":1,"pending":[`+
		`{"stage":"web","recipes":["nginx"],"handler":"reload"},`+
		`{"stage":"web","recipes":["nginx"],"handler":"old"},`+
		`{"stage":"db","recipes":null,"handler":"restart"},`+
		`{"stage":"web","recipes":["apache"],"handler":"reload"},`+
		`{"stage":"base","recipes":null,"handler":"restart"},`+
		`{"stage":"","recipes":null,"handler":"restart"}]}`)
	hosts := map[string]memHost{"web1": web1}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web"}}, hosts)
	want := `web1
  handler restart waits for stage base, which is not selected
  ! handler old will not run: it is no longer in the project
  ! handler restart will not run: stage db is no longer in the project
  ! handler reload will not run: recipe apache no longer runs on this host
  ! handler restart will not run: it is no longer in the project
  web
    nginx
      ! handler reload
          ! cmd reload

1 host: 1 to change, 0 unchanged

web1: pending handler old removed
web1: pending handler restart removed
web1: pending handler reload removed
web1: pending handler restart removed
web1: web: nginx: ! handler reload
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if got := web1.Text(pendingPath); got != `{"version":1,"pending":[{"stage":"base","recipes":null,"handler":"restart"}]}` {
		t.Errorf("the records are %s", got)
	}
	// Without --stages, the handler of the stage base runs in its stage.
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	want = `web1
  base
    ! handler restart
        ! cmd restart

1 host: 1 to change, 0 unchanged

web1: base: ! handler restart
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("without --stages: got %d\n%s\n%s", code, stdout, stderr)
	}

	// A host whose only lines are handlers that cannot run is unchanged.
	const old = `{"version":1,"pending":[{"stage":"web","recipes":["nginx"],"handler":"old\u001b[2J"}]}`
	web1.Put(pendingPath, old)
	code, stdout, stderr = memRun(t.Context(), t, "plan", options{exitCode: true}, hosts)
	plan := `web1
  ! handler old?[2J will not run: it is no longer in the project

1 host: 0 to change, 1 unchanged
`
	if code != exitOK || stdout != plan || stderr != "" || web1.Text(pendingPath) != old {
		t.Errorf("the plan of only a handler that is gone: got %d\n%s\n%s", code, stdout, stderr)
	}
	code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitOK || stdout != plan+"\nweb1: pending handler old?[2J removed\n\n1 host: 0 changed, 1 unchanged\n" || stderr != "" {
		t.Errorf("only a handler that is gone: got %d\n%s\n%s", code, stdout, stderr)
	}
	if code, stdout, _ := memRun(t.Context(), t, "plan", options{}, hosts); code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" {
		t.Errorf("the plan after it: got %d\n%s", code, stdout)
	}
}

// Order on a host: with --stages, a pending handler of a stage that the
// run leaves out stays pending. The plan shows a note, which is not a
// change: apply does not ask because of it.
func TestPendingHandlerWaitsForStage(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": goneProject, "nginx.yaml": resumeRecipe})
	web1 := memHost{Host: modtest.New()}
	web1.Put("/etc/base", "b\n")
	const record = `{"version":1,"pending":[{"stage":"web","recipes":["nginx"],"handler":"reload"}]}`
	web1.Put(pendingPath, record)
	hosts := map[string]memHost{"web1": web1}
	want := `web1
  handler reload waits for stage web, which is not selected

1 host: 0 to change, 1 unchanged
`
	for _, cmd := range []string{"plan", "apply"} {
		code, stdout, stderr := memRun(t.Context(), t, cmd, options{exitCode: cmd == "plan", stages: []string{"base"}}, hosts)
		if code != exitOK || stdout != want || stderr != "" || web1.Text(pendingPath) != record {
			t.Errorf("winch %s: got %d\n%s\n%s\nthe records are %s", cmd, code, stdout, stderr, web1.Text(pendingPath))
		}
	}
}

// Failures: only a host with a line planned in a stage that it did not
// start fails with "not started". The line of a pending handler that
// cannot run is in no stage, so web2 does not fail when web1 does, and
// its record stays.
func TestGoneHandlerOnHostThatDoesNotStart(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
stages:
  - name: web
    parallelism: 1
    steps:
      - cmd: {command: setup, creates: /var/lib/setup}
        hosts: web1
`})
	web1, web2 := memHost{Host: modtest.New()}, memHost{Host: modtest.New()}
	web1.Commands["setup"] = modtest.Result{Code: 1}
	const record = `{"version":1,"pending":[{"stage":"web","recipes":null,"handler":"old"}]}`
	web2.Put(pendingPath, record)
	web2.Put("/var/lib/setup", "")
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1, "web2": web2})
	if code != exitFailed || !strings.HasSuffix(stdout, "\n2 hosts: 0 changed, 1 unchanged, 1 failed\n") ||
		strings.Contains(stderr, "web2") || web2.Text(pendingPath) != record {
		t.Errorf("got %d\n%s\n%s\nthe records are %s", code, stdout, stderr, web2.Text(pendingPath))
	}
}

// Order on a host: a use of a recipe whose "when" is false on the host,
// or whose "hosts" leaves the host out, no longer runs on this host, so
// its pending handler cannot run.
func TestPendingHandlerOfSkippedRecipe(t *testing.T) {
	web1 := memHost{Host: modtest.New()}
	hosts := map[string]memHost{"web1": web1, "web2": {Host: modtest.New()}}
	for _, key := range []string{"when: !expr vars.port == 443", "hosts: web2"} {
		inProject(t, map[string]string{"nginx.yaml": nginxRecipe, "winch.yaml": `name: shop
hosts: {web1: , web2: }
vars: {port: 80}
steps:
  - recipe: !include nginx.yaml
    ` + key + "\n"})
		web1.Put(pendingPath, `{"version":1,"pending":[{"stage":"","recipes":["nginx"],"handler":"reload"}]}`)
		code, stdout, stderr := memRun(t.Context(), t, "plan", options{}, hosts)
		want := "web1\n  ! handler reload will not run: recipe nginx no longer runs on this host\n\n"
		if code != exitOK || !strings.HasPrefix(stdout, want) || stderr != "" {
			t.Errorf("%s: got %d\n%s\n%s", key, code, stdout, stderr)
		}
	}
}

// Order on a host: when winch cannot write the record of a handler, the
// step fails before it changes anything.
func TestRecordWriteFails(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": nginxProject, "nginx.yaml": nginxRecipe})
	web1 := memHost{Host: modtest.New()}
	web1.Fail = func(op string, _ bool) error {
		if op == "write "+pendingPath {
			return errors.New("no space left on device")
		}
		return nil
	}
	code, _, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	if code != exitFailed || stderr != "web1: nginx: file /etc/nginx.conf: write "+pendingPath+": no space left on device\nweb1: failed, no changes\n" ||
		web1.Text("/etc/nginx.conf") != "(no file)" {
		t.Errorf("got %d\n%s\nthe file is %s", code, stderr, web1.Text("/etc/nginx.conf"))
	}
}

// Connection: a record that a newer winch wrote fails the host. Order on
// a host: a pending record that winch cannot read fails the host in the
// plan.
func TestPendingRecordFile(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": nginxProject, "nginx.yaml": nginxRecipe})
	web1 := memHost{Host: modtest.New()}
	web1.Put("/etc/nginx.conf", "listen 80;\n")
	hosts := map[string]memHost{"web1": web1}
	web1.Put(pendingPath, `{"version":2,"pending":[{"stage":"","recipes":["nginx"],"handler":"reload","at":"end"}]}`)
	for _, cmd := range []string{"plan", "apply"} {
		code, stdout, stderr := memRun(t.Context(), t, cmd, options{yes: true}, hosts)
		wantErr := "web1: " + pendingPath + " was written by a newer version of winch. Upgrade winch.\n\n"
		if cmd == "apply" {
			wantErr += "apply did not start: 1 host failed in the plan\n"
		}
		if code != exitFailed || stdout != "1 host: 0 to change, 0 unchanged, 1 failed\n" || stderr != wantErr {
			t.Errorf("winch %s, a newer record: got %d\n%s\n%s", cmd, code, stdout, stderr)
		}
	}
	// A newer record can have a different format.
	web1.Put(pendingPath, `{"version":2,"pending":{"reload":{}}}`)
	if code, _, stderr := memRun(t.Context(), t, "plan", options{}, hosts); code != exitFailed || !strings.Contains(stderr, "Upgrade winch.") {
		t.Errorf("a newer record in another form: got %d\n%s", code, stderr)
	}
	for _, text := range []string{"", "{\"version\":1,\"pending\":[{\"stage\"", "hello\n", `{"version":1,"pending":{}}`} {
		web1.Put(pendingPath, text)
		code, stdout, stderr := memRun(t.Context(), t, "plan", options{}, hosts)
		wantErr := "web1: cannot parse " + pendingPath + ". Delete it to continue. Its pending handlers and health checks will be lost.\n\n"
		if code != exitFailed || stdout != "1 host: 0 to change, 0 unchanged, 1 failed\n" || stderr != wantErr {
			t.Errorf("the record %q: got %d\n%s\n%s", text, code, stdout, stderr)
		}
	}
}

// Plan: a step of a handler shows "known after", like any other step.
func TestKnownAfterInHandler(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
steps:
  - cmd: {command: install, creates: /usr/bin/app}
    on_change: setup
handlers:
  setup:
    - file: {path: /etc/app.conf, mode: "0600"}
    - cmd: {command: init, unless: test -e /var/lib/app}
    - file: {path: /etc/app.env, content: "A=1\n"}
`})
	web1 := memHost{Host: modtest.New()}
	web1.Put("/etc/app.env", "A=1\n")
	code, stdout, stderr := memRun(t.Context(), t, "plan", options{}, map[string]memHost{"web1": web1})
	want := `web1
  ! cmd install
  ! handler setup
      ? file /etc/app.conf
          known after cmd install
      ? cmd init
          known after cmd install

1 host: 1 to change, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Order on a host: Ctrl-C stops the host: no more steps and no handlers.
// The pending record stays, and the next run runs the handler.
func TestCtrlCBeforeHandler(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
steps:
  - file: {path: /etc/app.conf, content: "a\n"}
    on_change: reload
  - cmd: {command: migrate, creates: /var/lib/migrated}
handlers:
  reload:
    - cmd: {command: reload}
`})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Ctrl-C comes while the host runs migrate.
	web1 := memHost{Host: modtest.New()}
	web1.Commands["migrate"] = modtest.Result{Err: errors.New("the connection ended")}
	web1.Hook = func(string) {
		web1.Put("/var/lib/migrated", "")
		cancel()
	}
	hosts := map[string]memHost{"web1": web1}
	code, _, stderr := memRun(ctx, t, "apply", options{yes: true}, hosts)
	if code != exitFailed || stderr != "web1: interrupted\nweb1: interrupted after 1 change\n" || len(web1.Ran) != 1 {
		t.Errorf("got %d\n%s\nthe host ran %v", code, stderr, web1.Ran)
	}
	if got := web1.Text(pendingPath); got != `{"version":1,"pending":[{"stage":"","recipes":null,"handler":"reload"}]}` {
		t.Errorf("the records are %s", got)
	}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
	if code != exitOK || stderr != "" || !strings.HasSuffix(stdout, "\nweb1: ! handler reload\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n") || len(web1.Ran) != 2 {
		t.Errorf("the next run: got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Secrets in output: a handler prints by the same rules as a step.
func TestSecretInHandler(t *testing.T) {
	withSecret(t, canary, `steps:
  - file: {path: /etc/app.env, content: !tpl "KEY={{ vars.pw }}\n"}
    on_change: reload
handlers:
  reload:
    - cmd: {command: !tpl "reload {{ vars.pw }}"}
`)
	h1 := memHost{Host: modtest.New()}
	h1.Commands["reload "+canary] = modtest.Result{Code: 1, Output: "no\n"}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"h1": h1})
	want := `h1
  + file /etc/app.env
      @@ -0,0 +1 @@
      +KEY=(secret)
  ! handler reload
      ! cmd reload (secret)

1 host: 1 to change, 0 unchanged

h1: + file /etc/app.env
h1: login test passed

1 host: 0 changed, 0 unchanged, 1 failed
`
	if code != exitFailed || stdout != want || stderr != "h1: handler reload: cmd reload (secret): exit status 1: no\nh1: failed after 1 change\n" {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
	if strings.Contains(h1.Text(pendingPath), canary) {
		t.Errorf("the records hold the secret: %s", h1.Text(pendingPath))
	}
}

// Order on a host: a handler of the project runs at the end of each
// stage that triggers it. Its file step at both places is one step, so
// the Plan error for two steps that manage the same path does not apply.
func TestHandlerWithFileInTwoStages(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - name: base
    steps:
      - file: {path: /etc/base, content: "b\n"}
        on_change: restart
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
        on_change: restart
handlers:
  restart:
    - file: {path: /etc/stamp, content: "s\n"}
    - cmd: {command: restart}
`})
	web1 := memHost{Host: modtest.New()}
	code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
	want := `web1
  base
    + file /etc/base
        @@ -0,0 +1 @@
        +b
    ! handler restart
        + file /etc/stamp
            @@ -0,0 +1 @@
            +s
        ! cmd restart
  web
    + file /etc/web
        @@ -0,0 +1 @@
        +w
    ! handler restart
        ! cmd restart

1 host: 1 to change, 0 unchanged

web1: base: + file /etc/base
web1: base: ! handler restart
web1: web: + file /etc/web
web1: web: ! handler restart
web1: login test passed

1 host: 1 changed, 0 unchanged
`
	if code != exitOK || stdout != want || stderr != "" || len(web1.Ran) != 2 {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}
