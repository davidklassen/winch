package cli

import (
	"bytes"
	"fmt"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/module/modtest"
	"github.com/davidklassen/winch/internal/project"
)

// testProgress returns a progress that writes stdout and stderr to one
// buffer, as a terminal shows them, with a clock that the test moves.
func testProgress(names ...string) (*progress, *bytes.Buffer, *time.Time) {
	var buf bytes.Buffer
	var hosts []*project.Host
	for _, n := range names {
		hosts = append(hosts, &project.Host{Name: n})
	}
	p := newProgress(&stream{Writer: &buf}, &stream{Writer: &buf}, hosts)
	now := time.Unix(1000, 0)
	p.now = func() time.Time { return now }
	return p, &buf, &now
}

// Output: without a terminal, a host that is at one step for 30 seconds
// prints a line, and again every 30 seconds. The last line that the
// command printed follows. No other line shows progress.
func TestStillRunning(t *testing.T) {
	p, buf, now := testProgress("db1.shop.com", "app1.shop.com")
	step := func(d time.Duration, want string) {
		t.Helper()
		*now = now.Add(d)
		p.tick()
		if buf.String() != want {
			t.Errorf("got %q, want %q", buf.String(), want)
		}
		buf.Reset()
	}
	p.at("db1.shop.com", "postgres: pkg postgresql")
	step(29*time.Second, "")
	io.WriteString(p.output("db1.shop.com"), "Reading package lists...\nUnpacking postgresql-17 (17.2-1) ...\n") //nolint:errcheck // a buffer
	p.at("app1.shop.com", "sending the helper")
	step(time.Second, "db1.shop.com: postgres: pkg postgresql: still running (30s): Unpacking postgresql-17 (17.2-1) ...\n")
	step(time.Second, "")
	step(27*time.Second, "")
	step(2*time.Second, "db1.shop.com: postgres: pkg postgresql: still running (60s): Unpacking postgresql-17 (17.2-1) ...\n"+
		"app1.shop.com: sending the helper: still running (30s)\n")
	// A new step restarts the time, and has no command output yet.
	p.at("db1.shop.com", "postgres: file /etc/pg_hba.conf")
	p.at("app1.shop.com", "")
	step(29*time.Second, "")
	step(time.Second, "db1.shop.com: postgres: file /etc/pg_hba.conf: still running (30s)\n")
	// The next step has the same title. Its time starts again.
	p.at("db1.shop.com", "postgres: file /etc/pg_hba.conf")
	step(29*time.Second, "")
	step(time.Second, "db1.shop.com: postgres: file /etc/pg_hba.conf: still running (30s)\n")
	p.at("db1.shop.com", "")
	step(time.Hour, "")
	// A result line prints unchanged.
	p.print(p.stdout, "db1.shop.com: postgres: + pkg postgresql\n")
	step(0, "db1.shop.com: postgres: + pkg postgresql\n")
}

// Order on a host: after the line of the second Ctrl-C, winch prints
// nothing more.
func TestNoLineAfterTheEnd(t *testing.T) {
	p, buf, now := testProgress("db1.shop.com")
	p.at("db1.shop.com", "postgres: pkg postgresql")
	p.end("interrupted again\n")
	*now = now.Add(time.Minute)
	p.tick()
	p.print(p.stdout, "db1.shop.com: login test passed\n")
	if got := buf.String(); got != "interrupted again\n" {
		t.Errorf("got %q", got)
	}
}

// Output: the "still running" line ends with the last line that the
// command printed. Text from a host is cleaned, and a secret in it
// shows as (secret).
func TestLastLine(t *testing.T) {
	for _, tt := range []struct {
		writes []string
		want   string
	}{
		{[]string{"one\r\ntwo\r\n"}, "two"},
		{[]string{"one\n", "tw", "o"}, "two"},
		{[]string{"one\n\n\n"}, "one"},
		{[]string{"a\x1b[1mb\u202e\n"}, "a?[1mb?"},
		{[]string{"token " + canary[:3], canary[3:] + "\n"}, "token (secret)"},
		{[]string{"10%\r20%\r30%"}, "10%?20%?30%"},
	} {
		p, buf, now := testProgress("web1")
		p.at("web1", "cmd deploy")
		h := &connHost{texts: []string{canary}, last: p.output("web1")}
		h.output(func(w io.Writer) (int, error) { //nolint:errcheck // the function returns nil
			for _, s := range tt.writes {
				io.WriteString(w, s) //nolint:errcheck // a buffer
			}
			return 0, nil
		})
		*now = now.Add(30 * time.Second)
		p.tick()
		if want := "web1: cmd deploy: still running (30s): " + tt.want + "\n"; buf.String() != want {
			t.Errorf("%q: got %q, want %q", tt.writes, buf.String(), want)
		}
	}
}

const erase1 = "\x1b[1A\x1b[J"

// status returns status lines as winch draws them, with the terminal's
// line wrap turned off.
func status(lines string) string {
	return "\x1b[?7l" + lines + "\x1b[?7h"
}

// Output: at a terminal, each busy host has one status line under the
// output. The time is how long the host has been at that step. Nothing of
// the status lines stays when the run ends.
func TestStatusLines(t *testing.T) {
	p, buf, now := testProgress("web1.shop.com", "db1.shop.com", "app1.shop.com")
	p.term, p.size = true, func() (int, int) { return 100, 24 }
	p.stderr.color = true
	step := func(d time.Duration, want string) {
		t.Helper()
		*now = now.Add(d)
		p.tick()
		if buf.String() != want {
			t.Errorf("got %q, want %q", buf.String(), want)
		}
		buf.Reset()
	}
	p.at("app1.shop.com", "connecting")
	step(time.Second, status("⠋ app1.shop.com: connecting (0:01)\n"))
	p.at("db1.shop.com", "postgres: pkg postgresql")
	io.WriteString(p.output("db1.shop.com"), "Unpacking postgresql-17 (17.2-1) ...\n") //nolint:errcheck // a buffer
	// The hosts show in host order.
	const db1 = "db1.shop.com: postgres: pkg postgresql (2:09)  \x1b[2mUnpacking postgresql-17 (17.2-1) ...\x1b[m\n"
	step(129*time.Second, erase1+status("⠙ "+db1+"⠙ app1.shop.com: connecting (2:10)\n"))
	// A line of output prints above the status lines.
	p.print(p.stdout, "web1.shop.com: nginx: ~ file /etc/nginx/nginx.conf\n")
	step(0, "\x1b[2A\x1b[J"+"web1.shop.com: nginx: ~ file /etc/nginx/nginx.conf\n"+
		status("⠹ "+db1+"⠹ app1.shop.com: connecting (2:10)\n")+
		"\x1b[2A\x1b[J"+status("⠹ "+db1+"⠹ app1.shop.com: connecting (2:10)\n"))
	// A host's status line disappears when the host is done.
	p.at("db1.shop.com", "")
	p.at("app1.shop.com", "")
	step(time.Second, "\x1b[2A\x1b[J"+status("⠸ app1.shop.com: connecting (2:10)\n")+erase1)
	step(time.Second, "")
	p.at("app1.shop.com", "sending the helper")
	step(61*time.Second, status("⠴ app1.shop.com: sending the helper (1:01)\n"))
	p.at("app1.shop.com", "")
	if buf.String() != erase1 {
		t.Errorf("after the run: got %q", buf.String())
	}
}

// Output: a status line longer than the terminal is cut and ends with …:
// first the line of the command, then the step.
func TestStatusLineCut(t *testing.T) {
	const cmd = "Unpacking postgresql-17 (17.2-1) ..."
	for _, tt := range []struct {
		width int
		want  string
	}{
		// The line has 76 characters.
		{76, "⠋ db1: postgres: pkg postgresql (2:10)  " + cmd},
		{75, "⠋ db1: postgres: pkg postgresql (2:10)  Unpacking postgresql-17 (17.2-1) .…"},
		{50, "⠋ db1: postgres: pkg postgresql (2:10)  Unpacking…"},
		{41, "⠋ db1: postgres: pkg postgresql (2:10)  …"},
		{40, "⠋ db1: postgres: pkg postgresql (2:10)"},
		{38, "⠋ db1: postgres: pkg postgresql (2:10)"},
		{37, "⠋ db1: postgres: pkg postgres… (2:10)"},
		{20, "⠋ db1: postg… (2:10)"},
		{15, "⠋ db1: … (2:10)"},
		{10, "⠋ db1: po…"},
		{3, "⠋ …"},
	} {
		p, buf, now := testProgress("db1")
		p.term, p.size = true, func() (int, int) { return tt.width, 24 }
		p.at("db1", "postgres: pkg postgresql")
		io.WriteString(p.output("db1"), cmd+"\n") //nolint:errcheck // a buffer
		*now = now.Add(130 * time.Second)
		p.tick()
		got := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(buf.String(), "\x1b[?7l"), "\x1b[?7h"), "\n")
		if got != tt.want {
			t.Errorf("width %d: got %q, want %q", tt.width, got, tt.want)
		}
		if n := len([]rune(got)); n > tt.width {
			t.Errorf("width %d: the line has %d characters", tt.width, n)
		}
	}
}

// Output: nothing of the status lines stays when the run ends. A tab in
// the line of a command shows as a space, so that the line has the width
// that winch counts, and the terminal wraps no status line.
func TestStatusLineIsOneLine(t *testing.T) {
	p, buf, _ := testProgress("web1")
	p.term, p.size = true, func() (int, int) { return 33, 24 }
	p.at("web1", "cmd du\t-s")
	io.WriteString(p.output("web1"), "4.0K\t/a\t/b\t/c\t/d\n") //nolint:errcheck // a buffer
	p.tick()
	if want := status("⠋ web1: cmd du -s (0:00)  4.0K /…\n"); buf.String() != want {
		t.Errorf("got %q, want %q", buf.String(), want)
	}
}

// Output: the status lines fill at most half the height of the terminal.
// The hosts that do not fit show as "and 7 more hosts".
func TestStatusLinesHalfTheTerminal(t *testing.T) {
	var names []string
	for i := range 10 {
		names = append(names, fmt.Sprintf("web%d", i))
	}
	for _, tt := range []struct {
		busy, height int
		want         string
	}{
		{10, 20, "web0|web1|web2|web3|web4|web5|web6|web7|web8|web9"},
		{10, 19, "web0|web1|web2|web3|web4|web5|web6|web7|and 2 more hosts"},
		{10, 6, "web0|web1|and 8 more hosts"},
		{4, 6, "web0|web1|and 2 more hosts"},
		{3, 6, "web0|web1|web2"},
		{3, 4, "web0|and 2 more hosts"},
		{2, 2, "and 2 more hosts"},
		{2, 4, "web0|web1"},
		{9, 16, "web0|web1|web2|web3|web4|web5|web6|and 2 more hosts"},
	} {
		p, buf, _ := testProgress(names...)
		p.term, p.size = true, func() (int, int) { return 80, tt.height }
		for _, n := range names[:tt.busy] {
			p.at(n, "connecting")
		}
		p.tick()
		var got []string
		for l := range strings.Lines(strings.TrimSuffix(strings.TrimPrefix(buf.String(), "\x1b[?7l"), "\x1b[?7h")) {
			l = strings.TrimSuffix(l, "\n")
			if name, _, ok := strings.Cut(l, ": connecting"); ok {
				_, l, _ = strings.Cut(name, " ")
			}
			got = append(got, l)
		}
		if strings.Join(got, "|") != tt.want {
			t.Errorf("%d busy hosts, height %d: got %q", tt.busy, tt.height, got)
		}
	}
}

// Output: NO_COLOR, when it is set and not empty, turns colors off.
// TERM=dumb turns off colors and status lines.
func TestColorsAndTerminals(t *testing.T) {
	for _, tt := range []struct {
		noColor, term string
		colors, lines bool
	}{
		{"", "xterm-256color", true, true},
		{"1", "xterm-256color", false, true},
		{"0", "xterm", false, true},
		{"", "dumb", false, false},
		{"", "", true, true},
	} {
		t.Setenv("NO_COLOR", tt.noColor)
		t.Setenv("TERM", tt.term)
		if got := colors(true); got != tt.colors {
			t.Errorf("NO_COLOR=%q TERM=%q: colors are %v", tt.noColor, tt.term, got)
		}
		if got := statusLines(true, true); got != tt.lines {
			t.Errorf("NO_COLOR=%q TERM=%q: status lines are %v", tt.noColor, tt.term, got)
		}
		if colors(false) || statusLines(true, false) || statusLines(false, true) {
			t.Errorf("a stream that is no terminal has colors or status lines")
		}
	}
}

// Output: the colors follow git diff. Host, stage, and recipe names in
// the plan are bold, and errors red. A secret shows as (secret) in a line
// with colors too.
func TestColors(t *testing.T) {
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("WINCH_AGE_KEY", "age.key")
	inProject(t, map[string]string{"age.key": id.String() + "\n", "winch.yaml": `name: shop
hosts: {web1: , web2: }
recipients: [` + id.Recipient().String() + `]
vars:
  pw: ` + encrypt(t, id, canary) + `
stages:
  - name: web
    steps:
      - recipe: !include nginx.yaml
      - file: {path: /etc/old, absent: true}
      - cmd: {command: reload}
      - cmd: {command: deploy, creates: /done}
        hosts: web1
      - cmd: {command: !tpl "echo {{ vars.pw }}"}
        hosts: web2
`, "nginx.yaml": "steps:\n  - file: {path: /etc/nginx.conf, content: \"listen 8080;\\n\"}\n"})
	var out, errOut bytes.Buffer
	stdout, stderr := &stream{Writer: &out, color: true}, &stream{Writer: &errOut, color: true}
	p, hosts, stages, code := checkProject(t.Context(), "apply", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	web1, web2 := memHost{Host: modtest.New()}, memHost{Host: modtest.New()}
	for _, h := range []memHost{web1, web2} {
		h.Put("/etc/nginx.conf", "listen 80;\n")
		h.Put("/etc/old", "")
	}
	web1.Commands["deploy"] = modtest.Result{Code: 1, Output: "no\nline two\n"}
	web2.Commands["echo "+canary] = modtest.Result{Code: 1}
	all := []*hostRun{{host: hosts[0], conn: web1}, {host: hosts[1], conn: web2}}
	planHosts(t.Context(), "apply", p, all, hosts, stages, options{yes: true}, strings.NewReader(""), newProgress(stdout, stderr, hosts), func() {})
	const b, g, r, y, c, x = "\x1b[1m", "\x1b[32m", "\x1b[31m", "\x1b[33m", "\x1b[36m", "\x1b[m"
	wantPlan := b + "web1" + x + `
  ` + b + "web" + x + `
    ` + b + "nginx" + x + `
      ` + y + "~" + x + ` file /etc/nginx.conf
          ` + c + "@@ -1 +1 @@" + x + `
          ` + r + "-listen 80;" + x + `
          ` + g + "+listen 8080;" + x + `
    ` + r + "-" + x + ` file /etc/old
    ` + c + "!" + x + ` cmd reload
        runs every time
    ` + c + "!" + x + ` cmd deploy

`
	if !strings.HasPrefix(out.String(), wantPlan) {
		t.Errorf("the plan:\n%q\nwant:\n%q", out.String(), wantPlan)
	}
	hasLines(t, "stdout", out.String(),
		"web1: web: nginx: "+y+"~"+x+" file /etc/nginx.conf",
		"web1: web: "+r+"-"+x+" file /etc/old",
		"web1: web: "+c+"!"+x+" cmd reload",
		"    "+c+"!"+x+" cmd echo (secret)",
		"2 hosts: 2 to change, 0 unchanged",
		"2 hosts: 0 changed, 0 unchanged, 2 failed")
	if strings.Contains(out.String()+errOut.String(), canary) {
		t.Errorf("shows a secret:\n%s\n%s", out.String(), errOut.String())
	}
	hasLines(t, "stderr", errOut.String(), r+"web1: web: cmd deploy: exit status 1: no", "  line two"+x,
		r+"web2: web: cmd echo (secret): exit status 1"+x, "web1: failed after 2 changes", "web2: failed after 2 changes")

	// A command-line error or a project error is red too.
	errOut.Reset()
	stderr.errorf("winch plan: --stages %s matches no stage", "wbe")
	if errOut.String() != r+"winch plan: --stages wbe matches no stage"+x+"\n" {
		t.Errorf("got %q", errOut.String())
	}
}

// colorRun runs winch apply on one host in memory, and returns stdout and
// stderr.
func colorRun(t *testing.T, color bool) (string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	stdout, stderr := &stream{Writer: &out, color: color}, &stream{Writer: &errOut, color: color}
	p, hosts, stages, code := checkProject(t.Context(), "apply", options{}, stderr)
	if code != exitOK {
		t.Fatalf("load: exit %d: %s", code, errOut.String())
	}
	web1 := memHost{Host: modtest.New()}
	web1.Put("/etc/nginx.conf", "listen 80;\n")
	web1.Commands["deploy"] = modtest.Result{Code: 1, Output: "no\n"}
	all := []*hostRun{{host: hosts[0], conn: web1}}
	planHosts(t.Context(), "apply", p, all, hosts, stages, options{yes: true}, strings.NewReader(""), newProgress(stdout, stderr, hosts), func() {})
	return out.String(), errOut.String()
}

// Output: a line under a step that is not part of the diff has no color,
// even when it starts with + or -.
func TestLinesUnderAStepWithoutColor(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
steps:
  - cmd: {command: "+x\n-y\n@z", creates: /x}
  - file: {path: /etc/nginx.conf, content: "b\n", validate: "+v"}
`})
	out, _ := colorRun(t, true)
	const g, r, y, c, x = "\x1b[32m", "\x1b[31m", "\x1b[33m", "\x1b[36m", "\x1b[m"
	want := "\x1b[1mweb1" + x + `
  ` + c + "!" + x + ` cmd +x
      +x
      -y
      @z
  ` + y + "~" + x + ` file /etc/nginx.conf
      validate: +v
      ` + c + "@@ -1 +1 @@" + x + `
      ` + r + "-listen 80;" + x + `
      ` + g + "+b" + x + `

`
	if !strings.HasPrefix(out, want) {
		t.Errorf("the plan:\n%q\nwant:\n%q", out, want)
	}
}

// Output: the text is the same at a terminal and in a pipe. A terminal
// adds only colors.
func TestColorsChangeNoText(t *testing.T) {
	inProject(t, map[string]string{"winch.yaml": `name: shop
hosts: {web1: }
stages:
  - name: web
    steps:
      - recipe: !include nginx.yaml
      - file: {path: /etc/motd, content: "hello\n"}
      - cmd: {command: deploy, creates: /done}
`, "nginx.yaml": "steps:\n  - file: {path: /etc/nginx.conf, content: \"listen 8080;\\n\"}\n"})
	codes := regexp.MustCompile(`\x1b\[[0-9]*m`)
	plainOut, plainErr := colorRun(t, false)
	out, errOut := colorRun(t, true)
	if !strings.Contains(out, "\x1b[1m") || !strings.Contains(errOut, "\x1b[31m") {
		t.Errorf("the output has no colors")
	}
	if got := codes.ReplaceAllString(out, ""); got != plainOut {
		t.Errorf("stdout with colors:\n%s\nwithout:\n%s", got, plainOut)
	}
	if got := codes.ReplaceAllString(errOut, ""); got != plainErr {
		t.Errorf("stderr with colors:\n%s\nwithout:\n%s", got, plainErr)
	}
}

// Output: the text is the same at a terminal and in a pipe. A terminal
// adds only the status lines.
func TestStatusLinesChangeNoText(t *testing.T) {
	status := regexp.MustCompile(`(?s)\x1b\[\?7l.*?\x1b\[\?7h|\x1b\[\d+A\x1b\[J`)
	var pipe string
	for _, term := range []bool{false, true} {
		p, buf, _ := testProgress("web1", "web2")
		p.term, p.size = term, func() (int, int) { return 80, 24 }
		p.at("web2", "connecting")
		p.print(p.stdout, "web1: + cmd echo a\n")
		p.tick()
		p.print(p.stdout, "web1: + file /etc/motd\n")
		p.at("web2", "")
		p.tick()
		got := status.ReplaceAllString(buf.String(), "")
		if want := "web1: + cmd echo a\nweb1: + file /etc/motd\n"; got != want {
			t.Errorf("status lines %v: got %q, want %q", term, got, want)
		}
		if !term {
			pipe = buf.String()
		} else if buf.String() == pipe {
			t.Errorf("the terminal has no status lines: %q", pipe)
		}
	}
}
