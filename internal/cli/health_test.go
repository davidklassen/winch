package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module/modtest"
)

const healthProject = `name: shop
hosts: {web1: }
stages:
  - name: base
    steps:
      - file: {path: /etc/base, content: "b\n"}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
        on_change: reload
    healthcheck: {command: check}
  - name: last
    steps:
      - file: {path: /etc/last, content: "l\n"}
handlers:
  reload:
    - cmd: {command: reload}
`

const (
	healthRecord  = `{"stage":"web","recipes":null,"healthcheck":true}`
	pendingHealth = `{"version":1,"pending":[` + healthRecord + `]}`
)

// Order on a host: before the first change of the stage, winch records
// the stage's health check as pending. It runs the check after the steps
// and the handlers of the stage, and removes the record when the check
// passed. Stages: the next stage starts after the check. Output: a
// health check prints one line when it passes, and the plan shows only
// a health check that is pending. Modules: the command runs as the
// command of a step does. Connection: the record is in the state of the
// project.
func TestHealthcheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": healthProject})
		web1 := memHost{Host: modtest.New()}
		var did, records []string
		web1.Fail = func(op string, done bool) error {
			if done {
				did = append(did, op)
			} else if strings.HasPrefix(op, "run ") {
				records = append(records, web1.Text(pendingPath))
			}
			return nil
		}
		hosts := map[string]memHost{"web1": web1}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		plan, applied, _ := strings.Cut(stdout, "\n1 host: 1 to change, 0 unchanged\n\n")
		want := `web1: base: + file /etc/base
web1: web: + file /etc/web
web1: web: ! handler reload
web1: web: health check passed
web1: last: + file /etc/last
web1: login test passed

1 host: 1 changed, 0 unchanged
`
		if code != exitOK || applied != want || stderr != "" || strings.Contains(plan, "health check") {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		wantDid := []string{"snapshot", "write /etc/base", "write " + pendingPath, "write /etc/web", "run reload", "write " + pendingPath,
			"run check", "write " + pendingPath, "write /etc/last", "load sshd", "login", "stop timer"}
		if !slices.Equal(did, wantDid) {
			t.Errorf("the host did:\n%s", strings.Join(did, "\n"))
		}
		wantRecords := []string{`{"version":1,"pending":[{"stage":"web","recipes":null,"handler":"reload"},` + healthRecord + `]}`, pendingHealth}
		if !slices.Equal(records, wantRecords) {
			t.Errorf("the records before each command:\n%s", strings.Join(records, "\n"))
		}
		if got := web1.Text(pendingPath); got != `{"version":1,"pending":[]}` {
			t.Errorf("the records after the run are %s", got)
		}
		if got := web1.Ran[len(web1.Ran)-1]; got != (helper.Command{Script: "check", Limit: time.Minute}) {
			t.Errorf("the command of the health check: %+v", got)
		}

		// A stage that changes nothing on the host runs no health check.
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" || stderr != "" || len(web1.Ran) != 2 {
			t.Errorf("the second run: got %d\n%s\n%s\nthe host ran %v", code, stdout, stderr, web1.Ran)
		}
	})
}

// Order on a host: the first change of a stage can be a step or a
// handler. A command that runs every time counts, as it does for a
// handler. A stage in which only another host changes runs no check on
// this host.
func TestHealthcheckAfterAChange(t *testing.T) {
	tests := []struct {
		name, steps, record string
		runs                []string
	}{
		{"a command that runs every time", "      - cmd: {command: deploy}\n", "", []string{"deploy", "check"}},
		{"a pending handler", "      - file: {path: /etc/web, content: \"w\\n\"}\n        on_change: reload\n",
			`{"version":1,"pending":[{"stage":"web","recipes":null,"handler":"reload"}]}`, []string{"reload", "check"}},
		{"a step that is in place", "      - file: {path: /etc/web, content: \"w\\n\"}\n        on_change: reload\n", "", nil},
		{"a step of another host", "      - cmd: {command: deploy}\n        hosts: web2\n", "", nil},
	}
	for _, tt := range tests {
		synctest.Test(t, func(t *testing.T) {
			inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {web1: , web2: }\nstages:\n  - name: web\n    steps:\n" + tt.steps +
				"    healthcheck: {command: check}\nhandlers:\n  reload:\n    - cmd: {command: reload}\n"})
			web1 := memHost{Host: modtest.New()}
			web1.Put("/etc/web", "w\n")
			if tt.record != "" {
				web1.Put(pendingPath, tt.record)
			}
			code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true, hosts: []string{"web1"}}, map[string]memHost{"web1": web1})
			var ran []string
			for _, c := range web1.Ran {
				ran = append(ran, c.Script)
			}
			if code != exitOK || stderr != "" || !slices.Equal(ran, tt.runs) || strings.Contains(stdout, "web1: web: health check passed\n") != (tt.runs != nil) {
				t.Errorf("%s: got %d\n%s\n%s\nthe host ran %v", tt.name, code, stdout, stderr, ran)
			}
		})
	}
}

// checkHost returns a host on which each run of the command "check"
// ends as the next result says, and every run after them as then says.
// starts gets the time of each run, counted from the first one.
func checkHost(results []modtest.Result, then modtest.Result, starts *[]time.Duration) memHost {
	h := memHost{Host: modtest.New()}
	var first time.Time
	h.Hook = func(script string) {
		if script != "check" {
			return
		}
		if first.IsZero() {
			first = time.Now()
		}
		h.Commands["check"] = then
		if n := len(*starts); n < len(results) {
			h.Commands["check"] = results[n]
		}
		*starts = append(*starts, time.Since(first))
	}
	return h
}

// Stages: healthcheck runs its command once a second until it passes,
// and then for the time in stable more. A failure starts the wait again.
// When the check has not passed after timeout, the host fails. An exit
// code of 126 or 127 fails it at once. Failures, Output: the error names
// the health check, and the output of the command follows it.
func TestHealthcheckWaits(t *testing.T) {
	up, down := modtest.Result{}, modtest.Result{Code: 1, Output: "down\n"}
	tests := []struct {
		name, fields string
		results      []modtest.Result
		then         modtest.Result
		runs         int
		wantErr      string
	}{
		{"it passes at once", "", nil, up, 1, ""},
		{"it fails twice", "", []modtest.Result{down, down}, up, 3, ""},
		{"stable", ", stable: 3s", nil, up, 4, ""},
		{"a failure starts the wait again", ", stable: 3s", []modtest.Result{up, up, down}, up, 7, ""},
		{"timeout", ", timeout: 5s", nil, down, 5, "did not pass within 5s: exit status 1: down"},
		{"the default timeout", "", nil, down, 60, "did not pass within 60s: exit status 1: down"},
		{"never stable", ", stable: 2s, timeout: 1m30s", []modtest.Result{up, up, down, up}, down, 90, "did not pass within 1m30s: exit status 1: down"},
		{"it passes too late", ", stable: 3s, timeout: 5s", []modtest.Result{down, down, down}, up, 5, "passed, but not for 3s within 5s"},
		{"the shell cannot find the command", "", []modtest.Result{{Code: 127, Output: "sh: 1: curll: not found\n"}}, up, 1, "exit status 127: sh: 1: curll: not found"},
		{"the shell cannot run the command", "", []modtest.Result{down, {Code: 126, Output: "sh: 1: /etc/motd: Permission denied\n"}}, up, 2, "exit status 126: sh: 1: /etc/motd: Permission denied"},
		// The error shows the last run that ended, not the run that the
		// end of timeout stops.
		{"the timeout stops a run after a failure", ", timeout: 5s", []modtest.Result{down, {Err: helper.ErrLimit, Output: "waiting\n"}}, up, 2, "did not pass within 5s: exit status 1: down"},
		{"the timeout stops a run after a pass", ", stable: 3s, timeout: 5s", []modtest.Result{up, {Err: helper.ErrLimit, Output: "waiting\n"}}, up, 2, "passed, but not for 3s within 5s"},
		{"the command never ends", ", timeout: 5s", []modtest.Result{{Err: helper.ErrLimit, Output: "waiting\n"}}, up, 1, "did not pass within 5s: the command did not finish"},
	}
	for _, tt := range tests {
		synctest.Test(t, func(t *testing.T) {
			inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {web1: }\nstages:\n  - name: web\n    steps:\n" +
				"      - cmd: {command: deploy, creates: /var/lib/deployed}\n    healthcheck: {command: check" + tt.fields + "}\n"})
			var starts []time.Duration
			web1 := checkHost(tt.results, tt.then, &starts)
			code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
			wantCode, wantOut, wantErr := exitOK, "\nweb1: web: ! cmd deploy\nweb1: web: health check passed\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n", ""
			wantRecord := `{"version":1,"pending":[]}`
			if tt.wantErr != "" {
				wantCode, wantOut = exitFailed, "\nweb1: web: ! cmd deploy\nweb1: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n"
				wantErr = "web1: web: health check: " + tt.wantErr + "\nweb1: failed after 1 change\n"
				wantRecord = pendingHealth
			}
			if code != wantCode || !strings.HasSuffix(stdout, wantOut) || stderr != wantErr {
				t.Errorf("%s: got %d\n%s\n%s", tt.name, code, stdout, stderr)
			}
			if got := web1.Text(pendingPath); got != wantRecord {
				t.Errorf("%s: the records are %s", tt.name, got)
			}
			if len(starts) != tt.runs {
				t.Fatalf("%s: the check ran %d times, want %d", tt.name, len(starts), tt.runs)
			}
			for i, at := range starts {
				if at != time.Duration(i)*time.Second {
					t.Errorf("%s: run %d started after %s", tt.name, i, at)
				}
			}
		})
	}
}

// Stages: timeout limits the whole wait, so a command of the health
// check runs at most until the timeout ends.
func TestHealthcheckCommandLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": "name: shop\nhosts: {web1: }\nstages:\n  - steps:\n" +
			"      - cmd: {command: deploy}\n    healthcheck: {command: check, timeout: 10s}\n"})
		var starts []time.Duration
		web1 := checkHost([]modtest.Result{{Code: 1}, {Code: 1}}, modtest.Result{}, &starts)
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
		if code != exitOK || !strings.HasSuffix(stdout, "\nweb1: 1: ! cmd deploy\nweb1: 1: health check passed\nweb1: login test passed\n\n1 host: 0 changed, 1 unchanged\n") || stderr != "" {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		var limits []time.Duration
		for _, c := range web1.Ran[1:] {
			limits = append(limits, c.Limit)
		}
		if !slices.Equal(limits, []time.Duration{10 * time.Second, 9 * time.Second, 8 * time.Second}) {
			t.Errorf("the limits of the commands are %v", limits)
		}
	})
}

// Failures: a failed health check fails the host, and the run stops
// after the stage. Order on a host: the record stays, the plan of the
// next run shows the pending health check, and apply runs it after its
// stage even when no step changes.
func TestPendingHealthcheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": healthProject})
		web1 := memHost{Host: modtest.New()}
		web1.Commands["check"] = modtest.Result{Code: 127, Output: "sh: 1: check: not found\n"}
		hosts := map[string]memHost{"web1": web1}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitFailed || !strings.HasSuffix(stdout, "\nweb1: web: ! handler reload\nweb1: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") ||
			stderr != "web1: web: health check: exit status 127: sh: 1: check: not found\nweb1: failed after 3 changes\n" {
			t.Errorf("the first run: got %d\n%s\n%s", code, stdout, stderr)
		}
		if web1.Text(pendingPath) != pendingHealth || web1.Text("/etc/last") != "(no file)" {
			t.Errorf("the records are %s, and /etc/last is %s", web1.Text(pendingPath), web1.Text("/etc/last"))
		}

		code, stdout, stderr = memRun(t.Context(), t, "plan", options{exitCode: true}, hosts)
		plan := `web1
  web
    ! health check
        check
  last
    + file /etc/last
        @@ -0,0 +1 @@
        +l

1 host: 1 to change, 0 unchanged
`
		if code != exitChange || stdout != plan || stderr != "" {
			t.Errorf("the plan: got %d\n%s\n%s", code, stdout, stderr)
		}

		delete(web1.Commands, "check")
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitOK || stdout != plan+"\nweb1: web: health check passed\nweb1: last: + file /etc/last\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n" || stderr != "" {
			t.Errorf("the resume: got %d\n%s\n%s", code, stdout, stderr)
		}
		if code, stdout, _ := memRun(t.Context(), t, "plan", options{}, hosts); code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" {
			t.Errorf("the plan after the resume: got %d\n%s", code, stdout)
		}
	})
}

// Order on a host, Output: a host whose only line is a pending health
// check counts as to change, and apply asks because of it. The line of
// a check that passed has no mark, so it is not a change of apply.
func TestOnlyPendingHealthcheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": healthProject})
		web1 := memHost{Host: modtest.New()}
		for path, text := range map[string]string{"/etc/base": "b\n", "/etc/web": "w\n", "/etc/last": "l\n", pendingPath: pendingHealth} {
			web1.Put(path, text)
		}
		hosts := map[string]memHost{"web1": web1}
		const plan = "web1\n  web\n    ! health check\n        check\n\n1 host: 1 to change, 0 unchanged\n"
		code, stdout, stderr := memRun(t.Context(), t, "plan", options{exitCode: true}, hosts)
		if code != exitChange || stdout != plan || stderr != "" {
			t.Errorf("the plan: got %d\n%s\n%s", code, stdout, stderr)
		}
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{}, hosts)
		if code != exitUsage || stdout != plan || !strings.Contains(stderr, "a terminal is required to confirm the plan") {
			t.Errorf("apply without --yes: got %d\n%s\n%s", code, stdout, stderr)
		}
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		if code != exitOK || stdout != plan+"\nweb1: web: health check passed\n\n1 host: 0 changed, 1 unchanged\n" || stderr != "" {
			t.Errorf("apply: got %d\n%s\n%s", code, stdout, stderr)
		}
	})
}

// Guarantee 4, Order on a host: a run that stops at any point after a
// change in the stage leaves the record of the health check, and the
// next run does the check. The first run loses the host at each write
// and each command in turn: before the host does it, or right after.
// After the second run, the check passed after the last change of the
// stage, and nothing is pending.
func TestHealthcheckAfterEachStop(t *testing.T) {
	changes := []string{"write /etc/web", "run reload"}
	lost := errors.New("the connection ended")
	resumed := 0 // the second runs whose plan shows the pending health check
	for _, after := range []bool{false, true} {
		for at, finished := 1, false; !finished; at++ {
			synctest.Test(t, func(t *testing.T) {
				inProject(t, map[string]string{"winch.yaml": healthProject})
				web1 := memHost{Host: modtest.New()}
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
				if plan, _, _ := strings.Cut(stdout, "\n1 host: "); first != exitOK && strings.Contains(plan, "! health check\n") {
					resumed++
				}
				last := -1
				for i, op := range did {
					if slices.Contains(changes, op) {
						last = i
					}
				}
				if last >= 0 && !slices.Contains(did[last:], "run check") {
					t.Errorf("stop %d, after %v: no check after the last change:\n%s\nthe second run:\n%s",
						at, after, strings.Join(did[:stopped], "\n"), strings.Join(did[stopped:], "\n"))
				}
				if code, stdout, _ := memRun(t.Context(), t, "plan", options{}, hosts); code != exitOK || stdout != "1 host: 0 to change, 1 unchanged\n" {
					t.Errorf("stop %d, after %v: the plan after the second run: got %d\n%s", at, after, code, stdout)
				}
				finished = first == exitOK
			})
		}
	}
	if resumed < 6 {
		t.Errorf("%d second runs had a pending health check in the plan", resumed)
	}
}

const goneHealthProject = `name: shop
hosts: {web1: }
stages:
  - name: base
    steps:
      - file: {path: /etc/base, content: "b\n"}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
    healthcheck: {command: check}
`

// Order on a host, Commands: a pending health check follows the rules
// of a pending handler. When its stage is gone, or the stage has no
// health check any more, the plan says so, and apply removes the
// record. With --stages, the health check of a stage that the run
// leaves out stays pending, and the plan shows a note.
func TestPendingHealthcheckGone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": goneHealthProject})
		web1 := memHost{Host: modtest.New()}
		web1.Put("/etc/base", "b\n")
		web1.Put("/etc/web", "w\n")
		web1.Put(pendingPath, `{"version":1,"pending":[`+healthRecord+`,`+
			`{"stage":"db","recipes":null,"healthcheck":true},{"stage":"base","recipes":null,"healthcheck":true}]}`)
		hosts := map[string]memHost{"web1": web1}
		plan := `web1
  health check waits for stage web, which is not selected
  ! health check will not run: stage db is no longer in the project
  ! health check will not run: stage base no longer has a health check

1 host: 0 to change, 1 unchanged
`
		code, stdout, stderr := memRun(t.Context(), t, "plan", options{exitCode: true, stages: []string{"base"}}, hosts)
		if code != exitOK || stdout != plan || stderr != "" {
			t.Errorf("the plan: got %d\n%s\n%s", code, stdout, stderr)
		}
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"base"}}, hosts)
		if code != exitOK || stdout != plan+"\nweb1: pending health check removed\nweb1: pending health check removed\n\n1 host: 0 changed, 1 unchanged\n" || stderr != "" {
			t.Errorf("apply: got %d\n%s\n%s", code, stdout, stderr)
		}
		if web1.Text(pendingPath) != pendingHealth || len(web1.Ran) != 0 {
			t.Errorf("the records are %s, and the host ran %v", web1.Text(pendingPath), web1.Ran)
		}

		// The note is not a change: apply does not ask because of it.
		note := "web1\n  health check waits for stage web, which is not selected\n\n1 host: 0 to change, 1 unchanged\n"
		code, stdout, stderr = memRun(t.Context(), t, "apply", options{stages: []string{"base"}}, hosts)
		if code != exitOK || stdout != note || stderr != "" {
			t.Errorf("apply with only the note: got %d\n%s\n%s", code, stdout, stderr)
		}

		code, stdout, stderr = memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web"}}, hosts)
		if code != exitOK || !strings.HasSuffix(stdout, "\nweb1: web: health check passed\n\n1 host: 0 changed, 1 unchanged\n") || stderr != "" || len(web1.Ran) != 1 {
			t.Errorf("apply of the stage: got %d\n%s\n%s", code, stdout, stderr)
		}
	})
}

const rollingHealth = `name: shop
hosts: {web1: , web2: , web3: }
stages:
  - name: web
    parallelism: 1
    steps:
      - cmd: {command: deploy, creates: /var/lib/deployed}
    healthcheck: {command: check, timeout: 3s}
  - name: last
    steps:
      - cmd: {command: finish, creates: /var/lib/finished}
`

// Stages: with parallelism, the next host starts when one has finished
// the stage, and the health check is a part of the stage. Failures: a
// host whose health check fails stops new hosts of the stage from
// starting, and the next stage starts nowhere.
func TestHealthcheckWithParallelism(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": rollingHealth})
		ev := &events{}
		hosts := map[string]memHost{"web1": ev.host("web1"), "web2": ev.host("web2"), "web3": ev.host("web3")}
		code, _, stderr := memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web"}}, hosts)
		if got := strings.Join(ev.list, " "); code != exitOK || stderr != "" || got != "web1:deploy web1:check web2:deploy web2:check web3:deploy web3:check" {
			t.Errorf("got %d\n%s\nthe hosts ran %s", code, stderr, got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": rollingHealth})
		ev := &events{}
		hosts := map[string]memHost{"web1": ev.host("web1"), "web2": ev.host("web2"), "web3": ev.host("web3")}
		hosts["web2"].Commands["check"] = modtest.Result{Code: 1, Output: "down\n"}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, hosts)
		wantErr := `web2: web: health check: did not pass within 3s: exit status 1: down
web1: not started: web2 failed in stage web
web3: not started: web2 failed in stage web
web1: not started after 1 change
web2: failed after 1 change
web3: not started
`
		if code != exitFailed || stderr != wantErr || !strings.HasSuffix(stdout, "\nweb1: web: health check passed\nweb2: web: ! cmd deploy\nweb1: login test passed\nweb2: login test passed\n\n3 hosts: 0 changed, 0 unchanged, 3 failed\n") {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		if got := strings.Join(ev.list, " "); got != "web1:deploy web1:check web2:deploy web2:check web2:check web2:check" {
			t.Errorf("the hosts ran %s", got)
		}
	})
}

// Stages: with parallelism, the hosts with a pending health check of
// the stage start first, then the rest, each in host order.
func TestPendingHealthcheckStartsFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": rollingHealth})
		ev := &events{}
		hosts := map[string]memHost{"web1": ev.host("web1"), "web2": ev.host("web2"), "web3": ev.host("web3")}
		hosts["web2"].Commands["check"] = modtest.Result{Code: 1, Output: "down\n"}
		if code, _, _ := memRun(t.Context(), t, "apply", options{yes: true}, hosts); code != exitFailed || hosts["web2"].Text(pendingPath) != pendingHealth {
			t.Fatalf("the first run: got %d, the records of web2 are %s", code, hosts["web2"].Text(pendingPath))
		}
		delete(hosts["web2"].Commands, "check")
		ev.list = nil
		code, _, stderr := memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web"}}, hosts)
		if got := strings.Join(ev.list, " "); code != exitOK || stderr != "" || got != "web2:deploy web2:check web1:deploy web1:check web3:deploy web3:check" {
			t.Errorf("got %d\n%s\nthe hosts ran %s", code, stderr, got)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": strings.Replace(rollingHealth, "web3: }", "web3: , web4: }", 1)})
		ev := &events{}
		hosts := map[string]memHost{"web1": ev.host("web1"), "web2": ev.host("web2"), "web3": ev.host("web3"), "web4": ev.host("web4")}
		hosts["web2"].Put(pendingPath, pendingHealth)
		hosts["web4"].Put(pendingPath, pendingHealth)
		code, _, stderr := memRun(t.Context(), t, "apply", options{yes: true, stages: []string{"web"}}, hosts)
		want := "web2:deploy web2:check web4:deploy web4:check web1:deploy web1:check web3:deploy web3:check"
		if got := strings.Join(ev.list, " "); code != exitOK || stderr != "" || got != want {
			t.Errorf("got %d\n%s\nthe hosts ran %s", code, stderr, got)
		}
	})
}

// Order on a host: Ctrl-C stops the host while it waits for the health
// check. The record stays.
func TestCtrlCInHealthcheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": healthProject})
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var starts []time.Duration
		web1 := checkHost(nil, modtest.Result{Code: 1}, &starts)
		check := web1.Hook
		web1.Hook = func(script string) {
			check(script)
			if len(starts) == 3 {
				cancel()
			}
		}
		code, _, stderr := memRun(ctx, t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
		if code != exitFailed || stderr != "web1: interrupted\nweb1: interrupted after 3 changes\n" || len(starts) != 3 || web1.Text(pendingPath) != pendingHealth {
			t.Errorf("got %d\n%s\nthe check ran %d times, the records are %s", code, stderr, len(starts), web1.Text(pendingPath))
		}
	})
}

// Stages: command can be !tpl. Templates and expressions: an error in it
// fails the host in the plan, and the error names the health check.
// Secrets in output: the record of the health check holds no value of
// the project.
func TestHealthcheckCommandTemplate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		withSecret(t, canary, `  port: 8080
stages:
  - name: web
    steps:
      - cmd: {command: deploy}
    healthcheck: {command: !tpl "probe {{ vars.pw }} {{ vars.port }}"}
`)
		h1 := memHost{Host: modtest.New()}
		h1.Commands["probe "+canary+" 8080"] = modtest.Result{Code: 127, Output: "sh: 1: probe: not found\n"}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"h1": h1})
		if code != exitFailed || stderr != "h1: web: health check: exit status 127: sh: 1: probe: not found\nh1: failed, no changes\n" || strings.Contains(stdout+stderr, canary) {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		if got := h1.Ran[len(h1.Ran)-1].Script; got != "probe "+canary+" 8080" {
			t.Errorf("the host ran %q", got)
		}
		if h1.Text(pendingPath) != pendingHealth {
			t.Errorf("the records are %s", h1.Text(pendingPath))
		}
		// Order on a host: the plan shows the command under the line
		// of a pending health check. Secrets in output: a secret in it
		// shows as (secret).
		code, stdout, stderr = memRun(t.Context(), t, "plan", options{}, map[string]memHost{"h1": h1})
		want := "h1\n  web\n    ! cmd deploy\n        runs every time\n    ! health check\n        probe (secret) 8080\n\n1 host: 1 to change, 0 unchanged\n"
		if code != exitOK || stdout != want || stderr != "" {
			t.Errorf("the plan: got %d\n%s\n%s", code, stdout, stderr)
		}
	})
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
vars: {port: http}
stages:
  - name: web
    steps:
      - cmd: {command: deploy}
        hosts: web1
    healthcheck: {command: !tpl "probe {{ vars.port + 1 }}"}
`})
	hosts := map[string]memHost{"web1": {Host: modtest.New()}, "web2": {Host: modtest.New()}}
	code, stdout, stderr := memRun(t.Context(), t, "plan", options{}, hosts)
	if code != exitFailed || stdout != "2 hosts: 0 to change, 1 unchanged, 1 failed\n" || !strings.HasPrefix(stderr, "web1: web: health check: winch.yaml:9:53: invalid operation: string + int") ||
		strings.Contains(stderr, "web2") {
		t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
	}
}

// Output: the progress shows the health check while winch waits for it.
func TestHealthcheckProgress(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": strings.Replace(healthProject, "command: check", "command: check, timeout: 45s", 1)})
		var out, errOut bytes.Buffer
		stdout, stderr := &stream{Writer: &out}, &stream{Writer: &errOut}
		p, selected, stages, code := checkProject(t.Context(), "apply", options{}, stderr)
		if code != exitOK {
			t.Fatalf("load: exit %d: %s", code, errOut.String())
		}
		pr := newProgress(stdout, stderr, selected)
		var starts []time.Duration
		web1 := checkHost(nil, modtest.Result{Code: 1, Output: "down\n"}, &starts)
		check := web1.Hook
		web1.Hook = func(script string) {
			check(script)
			pr.tick()
		}
		planHosts(t.Context(), "apply", p, []*hostRun{{host: selected[0], conn: web1}}, selected, stages, options{yes: true}, strings.NewReader(""), pr, func() {})
		want := "web1: web: health check: still running (30s)\nweb1: web: health check: did not pass within 45s: exit status 1: down\nweb1: failed after 3 changes\n"
		if errOut.String() != want {
			t.Errorf("got %q", errOut.String())
		}
	})
}

// Modules: the command of a health check is not empty, as the command
// of a step. A literal value is checked at load, and the result of a
// template in the plan.
func TestHealthcheckEmptyCommand(t *testing.T) {
	const project = "name: shop\nhosts: {web1: }\nvars: {probe: \"\"}\nstages:\n  - name: web\n" +
		"    steps:\n      - cmd: {command: deploy}\n    healthcheck: {command: %s}\n"
	inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(project, `"", stable: !tpl "{{ vars.probe }}"`)})
	checkErrors(t, 3, []errCase{{[]string{"validate"}, "winch.yaml:8:28: command is empty\nwinch.yaml:8:40: stable must be a duration, such as 90s, not a !tpl"}})
	inProject(t, map[string]string{"winch.yaml": fmt.Sprintf(project, `!tpl "{{ vars.probe }}"`)})
	code, _, stderr := memRun(t.Context(), t, "plan", options{}, map[string]memHost{"web1": {Host: modtest.New()}})
	if code != exitFailed || stderr != "web1: web: health check: winch.yaml:8:28: command is empty\n\n" {
		t.Errorf("got %d\n%s", code, stderr)
	}
}

// Secrets in output: an error of the command's template that reads a
// secret shows no text of the error.
func TestHealthcheckTemplateErrorWithSecret(t *testing.T) {
	withSecret(t, canary, `stages:
  - name: web
    steps:
      - cmd: {command: deploy}
    healthcheck: {command: !tpl "probe {{ int(vars.pw) }}"}
`)
	code, _, stderr := memRun(t.Context(), t, "plan", options{}, map[string]memHost{"h1": {Host: modtest.New()}})
	if code != exitFailed || stderr != "h1: web: health check: winch.yaml:10:43: the error is hidden because the expression references a secret\n\n" {
		t.Errorf("got %d\n%s", code, stderr)
	}
}

// Failures: a host whose only line in a later stage is a pending health
// check has a line planned there, so it fails with "not started" when
// another host fails first.
func TestPendingHealthcheckNotStarted(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: , web2: }
stages:
  - name: base
    steps:
      - cmd: {command: setup, creates: /var/lib/setup}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
    healthcheck: {command: check}
`})
	web1, web2 := memHost{Host: modtest.New()}, memHost{Host: modtest.New()}
	web1.Commands["setup"] = modtest.Result{Code: 1}
	web1.Put("/etc/web", "w\n")
	web2.Put("/var/lib/setup", "")
	web2.Put("/etc/web", "w\n")
	web2.Put(pendingPath, pendingHealth)
	code, _, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1, "web2": web2})
	want := "web1: base: cmd setup: exit status 1\nweb2: not started: web1 failed in stage base\nweb1: failed, no changes\nweb2: not started\n"
	if code != exitFailed || stderr != want || len(web2.Ran) != 0 || web2.Text(pendingPath) != pendingHealth {
		t.Errorf("got %d\n%s\nthe records are %s", code, stderr, web2.Text(pendingPath))
	}
}

// Apply, Order on a host: a step that is ok in the plan and changes in
// apply is a change of its stage. winch records the health check before
// the change and runs it.
func TestHealthcheckAfterAnUnplannedChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - steps:
      - cmd: {command: setup, creates: /var/lib/setup}
  - name: web
    steps:
      - file: {path: /etc/web, content: "w\n"}
    healthcheck: {command: check}
`})
		web1 := memHost{Host: modtest.New()}
		web1.Put("/etc/web", "w\n")
		var did []string
		web1.Hook = func(script string) {
			if script == "setup" {
				web1.Put("/etc/web", "old\n")
			}
		}
		web1.Fail = func(op string, done bool) error {
			if done {
				did = append(did, op)
			}
			return nil
		}
		code, stdout, stderr := memRun(t.Context(), t, "apply", options{yes: true}, map[string]memHost{"web1": web1})
		want := "web1\n  1\n    ! cmd setup\n\n1 host: 1 to change, 0 unchanged\n\n" +
			"web1: 1: ! cmd setup\nweb1: web: ~ file /etc/web\nweb1: web: health check passed\nweb1: login test passed\n\n1 host: 1 changed, 0 unchanged\n"
		if code != exitOK || stdout != want || stderr != "" {
			t.Errorf("got %d\n%s\n%s", code, stdout, stderr)
		}
		if got := strings.Join(did, ", "); got != "snapshot, run setup, write "+pendingPath+", write /etc/web, run check, write "+pendingPath+", load sshd, login, stop timer" {
			t.Errorf("the host did: %s", got)
		}
	})
}
