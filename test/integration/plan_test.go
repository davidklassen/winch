package integration

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
)

// didNotStart is the last line of an apply with a host that failed in
// the plan.
const didNotStart = "apply did not start: 1 host failed in the plan\n"

func write(t *testing.T, dir, name, text string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// atTerminal starts winch apply at a terminal and returns what it prints
// up to the question. answer sends the answer and returns the rest of the
// output, without the answer that the terminal shows, and the exit code.
func atTerminal(t *testing.T, dir string, args ...string) (plan string, answer func(string) (string, int)) {
	t.Helper()
	return typedAtTerminal(t, dir, "", args...)
}

// typedAtTerminal is atTerminal with text that a person types before the
// question shows.
func typedAtTerminal(t *testing.T, dir, early string, args ...string) (plan string, answer func(string) (string, int)) {
	t.Helper()
	// TERM=dumb turns off colors and status lines.
	return terminal(t, dir, "dumb", early, args...)
}

func terminal(t *testing.T, dir, term, early string, args ...string) (plan string, answer func(string) (string, int)) {
	t.Helper()
	const script = `import os, pty, sys
pid, fd = pty.fork()
if pid == 0:
    os.execvp(sys.argv[2], sys.argv[2:])
os.write(fd, sys.argv[1].encode())
def copy(until):
    seen = b''
    while until is None or until not in seen:
        try:
            data = os.read(fd, 4096)
        except OSError:
            break
        if not data:
            break
        seen += data
        sys.stdout.buffer.write(data)
        sys.stdout.flush()
copy(b'[y/N] ')
os.write(fd, sys.stdin.readline().encode())
copy(None)
sys.exit(os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1]))
`
	cmd := exec.CommandContext(t.Context(), "python3", append([]string{"-c", script, early, os.Getenv("WINCH_BIN")}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "TERM="+term, "NO_COLOR=")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	out := bufio.NewReader(stdout)
	const question = "Apply these changes? [y/N] "
	var b strings.Builder
	for !strings.HasSuffix(b.String(), question) {
		c, err := out.ReadByte()
		if err != nil {
			t.Fatalf("no question: %q, %v", b.String(), err)
		}
		b.WriteByte(c)
	}
	shown := strings.TrimPrefix(strings.ReplaceAll(b.String(), "\r", ""), early)
	return shown, func(text string) (string, int) {
		t.Helper()
		if _, err := io.WriteString(stdin, text+"\n"); err != nil {
			t.Fatal(err)
		}
		rest, err := io.ReadAll(out)
		if err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the exit code is read below
		got, ok := strings.CutPrefix(strings.ReplaceAll(string(rest), "\r", ""), text+"\n")
		if !ok {
			t.Errorf("the terminal does not show the answer: %q", rest)
		}
		return got, cmd.ProcessState.ExitCode()
	}
}

func TestPlanApply(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "pa")
	host := func(command string) string { return vm.MustRun(t, command) }

	// Plan, Apply, Output, Commands: the plan, apply, and the next plan,
	// with each exit code.
	t.Run("plan, apply, and the next plan", func(t *testing.T) {
		host("printf 'workers=1\\n# end\\n' >/etc/app-extra.conf; touch /etc/app-other")
		dir := project(t, `hosts: {pa: }
vars: {port: 8080}
steps:
  - file: {path: /etc/app-extra.conf, content: "workers=4\n# end\n"}
    name: set the workers
  - recipe: !include recipes/app.yaml
    vars: {user: admin}
  - file: {path: /etc/app-other, mode: "0600"}
`, "")
		write(t, dir, "recipes/app.yaml", `steps:
  - file: {path: /etc/app/app.conf, template: app.conf, owner: !expr vars.user, mode: "0640"}
  - cmd: {command: touch /var/lib/app-init, creates: /var/lib/app-init}
`)
		write(t, dir, "recipes/app.conf", "port={{ vars.port }}\nhost={{ host.name }}\n")
		const plan = `pa
  ~ set the workers
      @@ -1 +1 @@
      -workers=1
      +workers=4
  app
    + file /etc/app/app.conf
        new directory: /etc/app
        owner: admin
        mode: 0640
        @@ -0,0 +1,2 @@
        +port=8080
        +host=pa
    ! cmd touch /var/lib/app-init
  ? file /etc/app-other
      known after cmd touch /var/lib/app-init

1 host: 1 to change, 0 unchanged
`
		const before = "workers=1\n# end\n"
		unchanged := func() {
			t.Helper()
			if got := host("cat /etc/app-extra.conf; ls /etc/app /var/lib/app-init 2>/dev/null || true"); got != before {
				t.Errorf("the host changed: %q", got)
			}
		}
		code, stdout, stderr := winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, plan, "")
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 2, plan, "")
		unchanged()

		// Apply: without a terminal, apply prints the plan and stops.
		code, stdout, stderr = winch(t, dir, "y\n", "apply")
		check(t, code, stdout, stderr, 3, plan, "winch apply: a terminal is required to confirm the plan. Pass --yes to apply without prompting.\n")
		unchanged()

		// Apply: any answer but y and yes changes nothing, and is no error.
		for _, text := range []string{"n", "", "yy", "yes please"} {
			shown, answer := atTerminal(t, dir, "apply")
			if shown != plan+"\nApply these changes? [y/N] " {
				t.Errorf("before the answer: %q", shown)
			}
			rest, code := answer(text)
			if rest != "nothing changed\n" || code != 0 {
				t.Errorf("the answer %q: got %q, exit %d", text, rest, code)
			}
		}
		unchanged()

		const applied = `pa: ~ set the workers
pa: app: + file /etc/app/app.conf
pa: app: ! cmd touch /var/lib/app-init
pa: ~ file /etc/app-other
pa: login test passed

1 host: 1 changed, 0 unchanged
`
		// Apply discards what was typed before the question: the y that
		// a person types while the plan runs approves nothing.
		_, answer := typedAtTerminal(t, dir, "y\n", "apply")
		if rest, code := answer("n"); rest != "nothing changed\n" || code != 0 {
			t.Errorf("y before the question, then n: got %q, exit %d", rest, code)
		}
		unchanged()

		// The answers y and yes approve, in any case and with spaces
		// around them.
		_, answer = typedAtTerminal(t, dir, "n\n", "apply")
		rest, code := answer(" YES ")
		if rest != applied || code != 0 {
			t.Errorf("the answer YES: got %q, exit %d", rest, code)
		}
		got := host("cat /etc/app-extra.conf /etc/app/app.conf; stat -c '%U %G %a' /etc/app /etc/app/app.conf /etc/app-extra.conf /etc/app-other /var/lib/app-init")
		if want := "workers=4\n# end\nport=8080\nhost=pa\nroot root 755\nadmin root 640\nroot root 644\nroot root 600\nroot root 644\n"; got != want {
			t.Errorf("the host has\n%swant\n%s", got, want)
		}

		// Plan: the next plan after apply shows no change. Apply: when
		// the plan has no line, apply asks nothing.
		const same = "1 host: 0 to change, 1 unchanged\n"
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 0, same, "")
		code, stdout, stderr = winch(t, dir, "", "apply")
		check(t, code, stdout, stderr, 0, same, "")

		// Commands: --set gives a value for this run. --yes applies
		// without the question.
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes", "--set", "vars.port=9090", "--hosts", "pa")
		check(t, code, stdout, stderr, 0, `pa
  app
    ~ file /etc/app/app.conf
        @@ -1 +1 @@
        -port=8080
        +port=9090

1 host: 1 to change, 0 unchanged

pa: app: ~ file /etc/app/app.conf
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")

		// Commands: a wrong project exits with 3.
		write(t, dir, "recipes/app.conf", "port={{ vars.port }}\nhost={{ vars.hots }}\n")
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 3, "", "recipes/app.conf:2:9: vars.hots is not set on pa. Set it in vars, or limit the step with hosts.\n")
	})

	// Apply: right before it changes a step, apply checks the step again.
	t.Run("the host changes between the plan and the change", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /etc/b1, content: "one\n"}
  - file: {path: /etc/b2, content: "two\n"}
  - file: {path: /etc/b3, content: "three\n"}
`, "")
		_, answer := atTerminal(t, dir, "apply")
		host("echo one >/etc/b1; echo other >/etc/b2")
		rest, code := answer("y")
		want := "pa: file /etc/b1: already in place\npa: ~ file /etc/b2\npa: + file /etc/b3\npa: login test passed\n\n1 host: 1 changed, 0 unchanged\n"
		if rest != want || code != 0 {
			t.Errorf("got %q, exit %d", rest, code)
		}
		if got := host("cat /etc/b1 /etc/b2 /etc/b3"); got != "one\ntwo\nthree\n" {
			t.Errorf("the files: %q", got)
		}
	})

	// Plan: a command without creates or unless shows runs every time, and a
	// step that reads the host shows known after. Output: a host whose only
	// lines are runs every time counts as unchanged.
	t.Run("runs every time and known after", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /etc/k1, content: "k\n"}
  - cmd: {command: "date >>/var/log/k-runs"}
    name: note the run
  - file: {path: /etc/k2, content: "k\n"}
`, "")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, `pa
  + file /etc/k1
      @@ -0,0 +1 @@
      +k
  ! note the run
      runs every time
      date >>/var/log/k-runs
  + file /etc/k2
      @@ -0,0 +1 @@
      +k

1 host: 1 to change, 0 unchanged

pa: + file /etc/k1
pa: ! note the run
pa: + file /etc/k2
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")
		const every = "pa\n  ! note the run\n      runs every time\n      date >>/var/log/k-runs\n\n1 host: 0 to change, 1 unchanged\n"
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 0, every, "")
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, every+"\npa: ! note the run\npa: login test passed\n\n1 host: 0 changed, 1 unchanged\n", "")
		if got := host("wc -l </var/log/k-runs"); got != "2\n" {
			t.Errorf("the command ran %s times, want 2", strings.TrimSpace(got))
		}

		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: "true", unless: "test -e /etc/k1"}
    name: before
  - cmd: {command: "date >>/var/log/k-runs"}
    name: note the run
  - file: {path: /etc/k1, mode: "0644"}
  - file: {path: /etc/k2, owner: root}
  - cmd: {command: "true", creates: /etc/k1}
  - cmd: {command: "true", unless: "test -e /etc/k1"}
`)
		// A command that runs every time causes no known after: the steps
		// after it show as the host is now, and here they are ok.
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 0, every, "")

		// A cmd with creates that will run causes known after.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: "true", creates: /etc/k-none}
    name: build
  - file: {path: /etc/k1, mode: "0644"}
  - file: {path: /etc/k2, owner: root}
  - cmd: {command: "true", creates: /etc/k1}
  - cmd: {command: "true", unless: "test -e /etc/k1"}
  - file: {path: /etc/k2-new, content: "k\n"}
`)
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 2, `pa
  ! build
      true
  ? file /etc/k1
      known after build
  ? file /etc/k2
      known after build
  ? cmd true
      known after build
  ? cmd true
      known after build
  + file /etc/k2-new
      @@ -0,0 +1 @@
      +k

1 host: 1 to change, 0 unchanged
`, "")
	})

	// Output: the error of a failed step has the output of its command.
	// Order on a host: a failed step stops the host.
	t.Run("a failed step", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /etc/c1, content: "c\n"}
  - recipe: !include tools.yaml
  - file: {path: /etc/c2, content: "c\n"}
`, "")
		write(t, dir, "tools.yaml", "steps:\n  - cmd: {command: \"echo out; echo err >&2; printf 'a\\\\033[1mb\\\\r\\\\n'; exit 3\", creates: /etc/none}\n    name: build\n")
		const plan = `pa
  + file /etc/c1
      @@ -0,0 +1 @@
      +c
  tools
    ! build
        echo out; echo err >&2; printf 'a\033[1mb\r\n'; exit 3
  + file /etc/c2
      @@ -0,0 +1 @@
      +c

1 host: 1 to change, 0 unchanged
`
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 1, plan+"\npa: + file /etc/c1\npa: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n",
			"pa: tools: build: exit status 3: out\n  err\n  a?[1mb\npa: failed after 1 change\n")
		if got := host("ls /etc/c1 /etc/c2 2>/dev/null || true"); got != "/etc/c1\n" {
			t.Errorf("the files: %q", got)
		}

		// Output: output over 64 KiB is cut to its last 64 KiB. A first line
		// says so, and the cut falls at the start of a line.
		write(t, dir, "tools.yaml", "steps:\n  - cmd: {command: \"seq 100001 120000; exit 1\"}\n    name: build\n")
		code, _, stderr = winch(t, dir, "", "apply", "--yes")
		const start = "pa: tools: build: exit status 1: (output truncated to the last 64 KiB)\n  "
		// 9362 lines of 7 bytes fit in 64 KiB.
		var want strings.Builder
		for i := 120000 - 9362 + 1; i <= 120000; i++ {
			fmt.Fprintf(&want, "%d\n  ", i)
		}
		if got, ok := strings.CutPrefix(stderr, start); code != 1 || !ok || got != strings.TrimSuffix(want.String(), "  ")+"pa: failed, no changes\n" {
			t.Errorf("got exit %d, %d bytes of stderr: %.100q ... %q", code, len(stderr), stderr, stderr[max(0, len(stderr)-60):])
		}

		// Plan: the plan finds every error of a host, and a host with an
		// error has no block.
		write(t, dir, "tools.yaml", "steps:\n  - file: {path: /etc/none, mode: \"0600\"}\n  - file: {path: /etc, content: a}\n  - file: {path: /etc/c1, content: a}\n")
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n",
			"pa: tools: file /etc/none: /etc/none does not exist\npa: tools: file /etc: /etc is a directory, not a file\n"+
				"pa: tools: file /etc/c1: /etc/c1 is already managed by the file step at winch.yaml:5:5\n\n"+didNotStart)
	})

	// Modules: validate runs with the new file in place. When it fails,
	// winch puts the old file back.
	t.Run("validate", func(t *testing.T) {
		host("echo old >/etc/v.conf; chown admin:adm /etc/v.conf; chmod 640 /etc/v.conf")
		dir := project(t, `hosts: {pa: }
vars: {check: "echo checked $(cat /etc/v.conf); grep -q old /etc/v.conf"}
steps:
  - file: {path: /etc/v.conf, content: "new\n", validate: !expr vars.check}
`, "")
		code, _, stderr := winch(t, dir, "", "apply", "--yes")
		if want := "pa: file /etc/v.conf: validate: exit status 1: checked new\npa: failed, no changes\n"; code != 1 || stderr != want {
			t.Errorf("got exit %d, stderr %q", code, stderr)
		}
		if got := host("cat /etc/v.conf; stat -c '%U %G %a' /etc/v.conf; ls -A /etc | grep -c '^\\.\\?v\\.conf'"); got != "old\nadmin adm 640\n1\n" {
			t.Errorf("the old file is not back: %q", got)
		}
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes", "--set", "vars.check=grep -q new /etc/v.conf")
		if code != 0 || stderr != "" || !strings.HasSuffix(stdout, "\npa: ~ file /etc/v.conf\npa: login test passed\n\n1 host: 1 changed, 0 unchanged\n") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if got := host("cat /etc/v.conf; stat -c '%U %G %a' /etc/v.conf; ls -A /etc | grep -c '^\\.\\?v\\.conf'"); got != "new\nroot root 644\n1\n" {
			t.Errorf("the new file: %q", got)
		}

		// A new file that fails validate is removed again.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: /etc/v-new/v.conf, content: "new\n", validate: "false"}
`)
		code, _, stderr = winch(t, dir, "", "apply", "--yes")
		if want := "pa: file /etc/v-new/v.conf: validate: exit status 1\npa: failed, no changes\n"; code != 1 || stderr != want {
			t.Errorf("got exit %d, stderr %q", code, stderr)
		}
		// The directory that the step created stays.
		if got := host("ls -A /etc/v-new | wc -l"); got != "0\n" {
			t.Errorf("the directory has %s files", got)
		}
		// A step without content creates no directory.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: /etc/v-none/sub/v.conf, mode: "0600"}
`)
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", "pa: file /etc/v-none/sub/v.conf: /etc/v-none/sub/v.conf does not exist\n\n"+didNotStart)
		if got := host("ls -d /etc/v-none 2>/dev/null || echo none"); got != "none\n" {
			t.Errorf("the directory: %q", got)
		}
	})

	// Modules: file and cmd, with each field.
	t.Run("modules", func(t *testing.T) {
		host("install -d -o admin /tmp/m-dir; touch /etc/m-old; ln -s /etc/m-old /etc/m-link")
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /etc/m//./one/, source: files/one.bin, owner: 1000, group: adm, mode: "640"}
  - file: {path: /etc/m-old, absent: true}
  - file: {path: /etc/m-gone, absent: true}
  - cmd: {command: "{ id -un; pwd; echo $HOME $USER $LOGNAME; } >m-ran", user: admin, dir: /tmp/m-dir, creates: /tmp/m-dir/m-ran}
  - cmd: {command: "touch /tmp/m-dir/m-unless", user: admin, dir: /tmp/m-dir, unless: "test $(id -un) = admin && test -e m-unless"}
`, "")
		write(t, dir, "files/one.bin", "{{ not a template }}\r\nlast")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, `pa
  + file /etc/m//./one/
      new directory: /etc/m
      owner: 1000
      group: adm
      mode: 0640
      @@ -0,0 +1,2 @@
      +{{ not a template }}
      +last
      \ No newline at end of file
  - file /etc/m-old
  ! cmd { id -un; pwd; echo $HOME $USER $LOGNAME; } >m-ran
      user: admin
      dir: /tmp/m-dir
  ? cmd touch /tmp/m-dir/m-unless
      known after cmd { id -un; pwd; echo $HOME $USER $LOGNAME; } >m-ran

1 host: 1 to change, 0 unchanged

pa: + file /etc/m//./one/
pa: - file /etc/m-old
pa: ! cmd { id -un; pwd; echo $HOME $USER $LOGNAME; } >m-ran
pa: ! cmd touch /tmp/m-dir/m-unless
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")
		got := host("cat /etc/m/one; echo; cat /tmp/m-dir/m-ran; stat -c '%U %G %a' /etc/m/one /tmp/m-dir/m-ran /tmp/m-dir/m-unless; ls /etc/m-old /etc/m-link 2>&1 | cat")
		want := "{{ not a template }}\r\nlast\nadmin\n/tmp/m-dir\n/home/admin admin admin\nadmin adm 640\nadmin admin 644\nadmin admin 644\nls: cannot access '/etc/m-old': No such file or directory\n/etc/m-link\n"
		if got != want {
			t.Errorf("the host has\n%q\nwant\n%q", got, want)
		}
		code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
		check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")

		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: /etc/m-link, content: a}
  - file: {path: /etc/m/one, owner: nobody-here}
  - cmd: {command: "true", user: nobody-here}
  - cmd: {command: "true", dir: /etc/m-none}
  - cmd: {command: "sleep 60", timeout: 1s}
    name: slow
`)
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", "pa: file /etc/m-link: /etc/m-link is a symbolic link, not a file\n\n")
		host("rm /etc/m-link")
		code, _, stderr = winch(t, dir, "", "apply", "--yes")
		if want := "pa: file /etc/m/one: user \"nobody-here\" does not exist on the host\npa: failed after 1 change\n"; code != 1 || stderr != want {
			t.Errorf("got exit %d, stderr %q", code, stderr)
		}
		for _, tt := range []struct{ hosts, want string }{
			{"3", "pa: cmd true: user \"nobody-here\" does not exist on the host\npa: failed, no changes\n"},
			{"4", "pa: cmd true: cannot change to directory /etc/m-none: no such file or directory\npa: failed, no changes\n"},
			{"5", "pa: slow: timed out after 1s\npa: failed, no changes\n"},
		} {
			lines := strings.SplitAfter(`name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: "true", user: nobody-here}
  - cmd: {command: "true", dir: /etc/m-none}
  - cmd: {command: "sleep 60", timeout: 1s}
    name: slow
`, "\n")
			keep := map[string][]int{"3": {4}, "4": {5}, "5": {6, 7}}[tt.hosts]
			text := strings.Join(lines[:4], "")
			for _, i := range keep {
				text += lines[i]
			}
			write(t, dir, "winch.yaml", text)
			code, _, stderr = winch(t, dir, "", "apply", "--yes")
			if code != 1 || stderr != tt.want {
				t.Errorf("got exit %d, stderr %q, want %q", code, stderr, tt.want)
			}
		}
	})

	// file: what a step changes and what it leaves.
	t.Run("file", func(t *testing.T) {
		host(`install -m 4755 /bin/true /usr/local/bin/f-tool
echo same >/etc/f-same.conf; ln /etc/f-same.conf /etc/f-same.link
install -d -m 2775 -g staff /srv/f-sg
echo old >/etc/f-kill.conf`)
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /usr/local/bin/f-tool, owner: admin}
  - file: {path: /etc/f-same.conf, content: "same\n", mode: "0600", group: adm, validate: touch /tmp/f-validated}
  - file: {path: /srv/f-sg/a/b/new.conf, content: "x\n"}
  - file: {path: /etc/hosts/x, absent: true}
  - cmd: {command: touch /tmp/f-created, creates: /etc/hosts/x}
`, "")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, `pa
  ~ file /usr/local/bin/f-tool
      owner: root -> admin
  ~ file /etc/f-same.conf
      group: root -> adm
      mode: 0644 -> 0600
  + file /srv/f-sg/a/b/new.conf
      new directory: /srv/f-sg/a
      @@ -0,0 +1 @@
      +x
  ! cmd touch /tmp/f-created

1 host: 1 to change, 0 unchanged

pa: ~ file /usr/local/bin/f-tool
pa: ~ file /etc/f-same.conf
pa: + file /srv/f-sg/a/b/new.conf
pa: ! cmd touch /tmp/f-created
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")
		// A step without content changes only the fields it sets. The mode
		// stays, even the setuid bit, which chown clears.
		if got := host("stat -c '%U %G %a' /usr/local/bin/f-tool"); got != "admin root 4755\n" {
			t.Errorf("the file without content: %q", got)
		}
		// Only the group and the mode differ, so winch changes them in place.
		// The hard link still points to the file, and validate does not run.
		if got := host("stat -c '%G %a %h' /etc/f-same.conf /etc/f-same.link; ls /tmp/f-validated 2>/dev/null || echo no validate"); got != "adm 600 2\nadm 600 2\nno validate\n" {
			t.Errorf("the file with the same content: %q", got)
		}
		// New directories belong to root and have the mode 0755, even below
		// a setgid directory.
		if got := host("stat -c '%U %G %a' /srv/f-sg/a /srv/f-sg/a/b /srv/f-sg/a/b/new.conf"); got != "root root 755\nroot root 755\nroot root 644\n" {
			t.Errorf("the new directories: %q", got)
		}
		// A path below a file does not exist, so creates runs the command.
		host("test -e /tmp/f-created")

		// validate: when the helper is killed while validate runs, the
		// path holds the old file or the new one.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: /etc/f-kill.conf, content: "new\n", validate: "touch /tmp/f-validating; sleep 300"}
`)
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		host("until test -e /tmp/f-validating; do sleep 0.1; done; cat /proc/$(pgrep -f '^/var/lib/winch/bin/[^ ]+ serve ' | head -n 1)/comm >/dev/null; pkill -KILL -f '^/var/lib/winch/bin/[^ ]+ serve '")
		cmd.Wait() //nolint:errcheck // the exit code is read below
		if code := cmd.ProcessState.ExitCode(); code != 1 {
			t.Errorf("after the helper was killed: exit %d", code)
		}
		if got := host("cat /etc/f-kill.conf"); got != "new\n" {
			t.Errorf("after the helper was killed, the file is %q", got)
		}
		host("pkill -x sleep || true")
		// The new file stays in place, and the next plan shows what it
		// finds.
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
	})

	// Output: the plan shows what apply will run or create for a step, and
	// a recipe by the name of its file and the name of its step.
	t.Run("what apply runs and creates", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - cmd: {command: "touch /tmp/w-made", unless: "echo list; echo 'w-psql: no role root' >&2; exit 2"}
  - recipe: !include recipes/site.yaml
    name: Shop site
  - recipe: !include recipes/site.yaml
    vars: {dir: w-two}
  - cmd: {command: "true\nrm -rf /srv/w-x\n", user: admin, dir: /srv}
  - cmd: {command: "true"}
    name: a name
`, "")
		write(t, dir, "recipes/site.yaml", `vars: {dir: w-one}
steps:
  - file: {path: !tpl "/etc/{{ vars.dir }}/conf.d/env", content: "KEY=1\n", validate: "true", owner: admin, mode: "0600"}
  - file: {path: !tpl "/etc/{{ vars.dir }}/conf.d/plain", content: "a\n"}
`)
		const files = `pa
  ! cmd touch /tmp/w-made
      unless:
      w-psql: no role root
  site: Shop site
    + file /etc/w-one/conf.d/env
        new directory: /etc/w-one
        owner: admin
        mode: 0600
        validate: true
        @@ -0,0 +1 @@
        +KEY=1
    + file /etc/w-one/conf.d/plain
        @@ -0,0 +1 @@
        +a
  site
    + file /etc/w-two/conf.d/env
        new directory: /etc/w-two
        owner: admin
        mode: 0600
        validate: true
        @@ -0,0 +1 @@
        +KEY=1
    + file /etc/w-two/conf.d/plain
        @@ -0,0 +1 @@
        +a
  ! cmd true
      runs every time
      user: admin
      dir: /srv
      true
      rm -rf /srv/w-x
  ! a name
      runs every time
      true
`
		code, stdout, stderr := winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, files+"\n1 host: 1 to change, 0 unchanged\n", "")
		// An error names a recipe as the plan does.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - recipe: !include recipes/site.yaml
    name: Shop site
  - recipe: !include recipes/site.yaml
    vars: {dir: w-two}
`)
		write(t, dir, "recipes/site.yaml", `vars: {dir: w-one}
steps:
  - file: {path: !tpl "/etc/{{ vars.dir }}/none", mode: "0600"}
`)
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", `pa: site: Shop site: file /etc/w-one/none: /etc/w-one/none does not exist
pa: site: file /etc/w-two/none: /etc/w-two/none does not exist

`)
		// An unless that only exits with 1 shows nothing.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: "touch /tmp/w-quiet", unless: "echo list; exit 1"}
`)
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, "pa\n  ! cmd touch /tmp/w-quiet\n\n1 host: 1 to change, 0 unchanged\n", "")
	})

	// cmd: when unless cannot start because its user or its dir does not
	// exist yet, the plan shows the command as one that will run.
	t.Run("unless before its dir exists", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - cmd: {command: mkdir -p /srv/u-app}
  - cmd: {command: touch ran, dir: /srv/u-app, unless: test -e ran}
`, "")
		code, stdout, stderr := winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, `pa
  ! cmd mkdir -p /srv/u-app
      runs every time
  ! cmd touch ran
      dir: /srv/u-app

1 host: 1 to change, 0 unchanged

pa: ! cmd mkdir -p /srv/u-app
pa: ! cmd touch ran
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")
		host("test -e /srv/u-app/ran")
		// The same for a user. At apply, a user that still does not exist
		// fails the step.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: touch /tmp/u-ghost, user: u-ghost, unless: "false"}
    name: as a user that does not exist
`)
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 1, "pa\n  ! as a user that does not exist\n      user: u-ghost\n      touch /tmp/u-ghost\n\n1 host: 1 to change, 0 unchanged\n\npa: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n",
			"pa: as a user that does not exist: user \"u-ghost\" does not exist on the host\npa: failed, no changes\n")
		// At apply, a dir that still does not exist fails the step.
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - cmd: {command: touch ran, dir: /srv/u-none, unless: test -e ran}
`)
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 1, "pa\n  ! cmd touch ran\n      dir: /srv/u-none\n\n1 host: 1 to change, 0 unchanged\n\npa: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n",
			"pa: cmd touch ran: cannot change to directory /srv/u-none: no such file or directory\npa: failed, no changes\n")
	})

	// Security: as root, winch does not follow a symbolic link in a
	// directory that a user other than root owns or can write.
	t.Run("symbolic links", func(t *testing.T) {
		host(`install -d -o admin /srv/l-app /srv/l-app/sub
ln -s /etc /srv/l-app/conf
ln -s /etc/hostname /srv/l-app/last
install -d -m 775 -g adm /srv/l-group; ln -s /etc /srv/l-group/conf
install -d /srv/l-root /srv/l-target; ln -s /srv/l-target /srv/l-root/followed; ln -s ../l-target /srv/l-root/relative
ln -s /srv/l-nowhere /srv/l-root/dangling
echo keep >/srv/l-target/old`)
		before := host("ls -A /etc | sort; cat /etc/hostname; stat -c '%a %U' /etc/hostname")
		steps := func(steps string) (int, string, string) {
			t.Helper()
			dir := project(t, "hosts: {pa: }\nsteps:\n"+steps, "")
			return winch(t, dir, "", "apply", "--yes")
		}
		const refused = "the path contains a symbolic link that a non-root user can change"
		for _, tt := range []struct{ step, want string }{
			{`file: {path: /srv/l-app/conf/l-new, content: "x\n"}`, "file /srv/l-app/conf/l-new: read /srv/l-app/conf/l-new: " + refused},
			{`file: {path: /srv/l-app/conf/l-dir/deep/l-new, content: "x\n"}`, "file /srv/l-app/conf/l-dir/deep/l-new: read /srv/l-app/conf/l-dir/deep/l-new: " + refused},
			{`file: {path: /srv/l-app/conf/hostname, content: "x\n", validate: "true"}`, "file /srv/l-app/conf/hostname: read /srv/l-app/conf/hostname: " + refused},
			{`file: {path: /srv/l-app/conf/hostname, mode: "0600", owner: admin}`, "file /srv/l-app/conf/hostname: read /srv/l-app/conf/hostname: " + refused},
			{`file: {path: /srv/l-app/conf/hostname, absent: true}`, "file /srv/l-app/conf/hostname: read /srv/l-app/conf/hostname: " + refused},
			{`cmd: {command: "true", creates: /srv/l-app/conf/hostname}`, "cmd true: read /srv/l-app/conf/hostname: " + refused},
			{`file: {path: /srv/l-group/conf/hostname, absent: true}`, "file /srv/l-group/conf/hostname: read /srv/l-group/conf/hostname: " + refused},
			// The dir of a command, and of its unless.
			{`cmd: {command: "touch l-made", dir: /srv/l-app/conf, unless: "touch l-unless; false"}`, "cmd touch l-made: unless: cannot change to directory /srv/l-app/conf: " + refused},
			{`cmd: {command: "touch l-made", dir: /srv/l-app/conf/default, creates: /srv/l-none}`, "cmd touch l-made: cannot change to directory /srv/l-app/conf/default: " + refused},
			// The link is the last part of the path.
			{`file: {path: /srv/l-app/last, content: "x\n"}`, "file /srv/l-app/last: /srv/l-app/last is a symbolic link, not a file"},
			{`file: {path: /srv/l-app/last, mode: "0600"}`, "file /srv/l-app/last: /srv/l-app/last is a symbolic link, not a file"},
			{`file: {path: /srv/l-app/last, absent: true}`, "file /srv/l-app/last: /srv/l-app/last is a symbolic link, not a file"},
			// A dangling link in the middle of the path fails in the plan.
			{`file: {path: /srv/l-root/dangling/new, content: "x\n"}`, "file /srv/l-root/dangling/new: read /srv/l-root/dangling/new: dangling symbolic link in the path"},
		} {
			code, stdout, stderr := steps("  - " + tt.step + "\n")
			if strings.Contains(tt.step, "creates: /srv/l-none") {
				// Only apply runs the command of this step.
				check(t, code, stdout, stderr, 1, "pa\n  ! cmd touch l-made\n      dir: /srv/l-app/conf/default\n\n1 host: 1 to change, 0 unchanged\n\npa: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n",
					"pa: "+tt.want+"\npa: failed, no changes\n")
				continue
			}
			check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", "pa: "+tt.want+"\n\n"+didNotStart)
		}
		if got := host("ls -A /etc | sort; cat /etc/hostname; stat -c '%a %U' /etc/hostname"); got != before {
			t.Errorf("/etc changed:\n%s\nbefore:\n%s", got, before)
		}
		if got := host("ls -A /srv/l-app /srv/l-root /srv | grep -c nowhere || true"); got != "0\n" {
			t.Errorf("the target of the link that points nowhere: %q", got)
		}

		// The user puts the link in place after the plan: apply fails the
		// step.
		host("install -d -o admin /srv/l-app/late")
		dir := project(t, "hosts: {pa: }\nsteps:\n  - file: {path: /srv/l-app/late/l-new, content: \"x\\n\"}\n", "")
		_, answer := atTerminal(t, dir, "apply")
		host("rmdir /srv/l-app/late; ln -s /etc /srv/l-app/late")
		rest, code := answer("y")
		if want := "pa: file /srv/l-app/late/l-new: read /srv/l-app/late/l-new: " + refused + "\npa: failed, no changes\n\n1 host: 0 changed, 0 unchanged, 1 failed\n"; rest != want || code != 1 {
			t.Errorf("a link after the plan: got %q, exit %d", rest, code)
		}
		if got := host("ls -A /etc | sort; cat /etc/hostname; stat -c '%a %U' /etc/hostname"); got != before {
			t.Errorf("/etc changed:\n%s\nbefore:\n%s", got, before)
		}

		// A link in a directory that only root can write is followed.
		code, stdout, stderr := steps(`  - file: {path: /srv/l-root/followed/new/f, content: "x\n", validate: "test -e /srv/l-target/new/f"}
  - file: {path: /srv/l-root/relative/old, absent: true}
  - cmd: {command: touch /tmp/l-ran, creates: /srv/l-root/followed/new/f}
`)
		if code != 0 || stderr != "" || !strings.HasSuffix(stdout, "\npa: + file /srv/l-root/followed/new/f\npa: - file /srv/l-root/relative/old\npa: login test passed\n\n1 host: 1 changed, 0 unchanged\n") {
			t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
		if got := host("cat /srv/l-target/new/f; ls /srv/l-target /tmp/l-ran 2>&1 | cat"); got != "x\nnew\nls: cannot access '/tmp/l-ran': No such file or directory\n/srv/l-target:\n" && got != "x\nls: cannot access '/tmp/l-ran': No such file or directory\n/srv/l-target:\nnew\n" {
			t.Errorf("behind the link: %q", got)
		}
	})

	// Output: in text from a host, a control character shows as ?, even in
	// the title of a step.
	t.Run("text from the host in a title", func(t *testing.T) {
		host(`cp /etc/os-release /etc/os-release.keep; sed -i '/^VERSION_CODENAME=/d' /etc/os-release; printf 'VERSION_CODENAME=tr\033[2Jix\n' >>/etc/os-release`)
		defer host("cat /etc/os-release.keep >/etc/os-release; rm /etc/os-release.keep")
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: !tpl "/etc/t-{{ host.facts.os.codename }}", content: "x\n"}
  - file: {path: !tpl "/etc/t-{{ host.facts.os.codename }}/x", mode: "0600"}
`, "")
		code, stdout, stderr := winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n",
			"pa: file /etc/t-tr?[2Jix/x: /etc/t-tr?[2Jix/x does not exist\n\n")
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: !tpl "/etc/t-{{ host.facts.os.codename }}", content: "x\n"}
`)
		code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
		check(t, code, stdout, stderr, 0, `pa
  + file /etc/t-tr?[2Jix
      @@ -0,0 +1 @@
      +x

1 host: 1 to change, 0 unchanged

pa: + file /etc/t-tr?[2Jix
pa: login test passed

1 host: 1 changed, 0 unchanged
`, "")
		// Output: content that is not UTF-8 text shows as one line.
		host(`printf 'a\000b\377\376' >/etc/t-binary`)
		write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {pa: }
steps:
  - file: {path: /etc/t-binary, content: "text\n"}
`)
		code, stdout, stderr = winch(t, dir, "", "plan")
		check(t, code, stdout, stderr, 0, "pa\n  ~ file /etc/t-binary\n      content (binary)\n\n1 host: 1 to change, 0 unchanged\n", "")
	})

	// Order on a host: Ctrl-C stops the host.
	t.Run("Ctrl-C", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - file: {path: /etc/i1, content: "i\n"}
  - cmd: {command: "touch /tmp/i-started; sleep 300"}
  - file: {path: /etc/i2, content: "i\n"}
`, "")
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		host("until test -e /tmp/i-started; do sleep 0.1; done")
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the exit code is read below
		if code := cmd.ProcessState.ExitCode(); code != 1 || stderr.String() != "pa: interrupted\npa: interrupted after 1 change\n" {
			t.Errorf("got exit %d, stderr %q", code, stderr.String())
		}
		// The helper stops the command when it sees the connection end.
		if got := host("ls /etc/i1 /etc/i2 2>/dev/null; while pgrep -x sleep >/dev/null; do sleep 0.1; done; echo stopped"); got != "/etc/i1\nstopped\n" {
			t.Errorf("the host: %q", got)
		}
	})

	// Apply: Ctrl-C while winch makes the plan. winch prints no plan and
	// no line for a host.
	t.Run("Ctrl-C in the plan", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - cmd: {command: "true", unless: "touch /tmp/j-started; sleep 300"}
  - file: {path: /etc/j1, content: "j\n"}
`, "")
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		host("until test -e /tmp/j-started; do sleep 0.1; done")
		if err := cmd.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		cmd.Wait() //nolint:errcheck // the exit code is read below
		check(t, cmd.ProcessState.ExitCode(), stdout.String(), stderr.String(), 1, "", "interrupted, nothing changed\n")
		if got := host("ls /etc/j1 2>/dev/null; while pgrep -x sleep >/dev/null; do sleep 0.1; done; echo stopped"); got != "stopped\n" {
			t.Errorf("the host: %q", got)
		}
	})

	// Someone ends the helper while a command of a step runs.
	t.Run("the helper is ended", func(t *testing.T) {
		dir := project(t, `hosts: {pa: }
steps:
  - cmd: {command: "touch /tmp/e-started; sleep 300"}
    name: wait
`, "")
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		host("until test -e /tmp/e-started; do sleep 0.1; done; kill $(cut -d' ' -f1 /var/lib/winch/lock)")
		cmd.Wait() //nolint:errcheck // the exit code is read below
		if code := cmd.ProcessState.ExitCode(); code != 1 || stderr.String() != "pa: wait: stopped because the winch helper on the host was killed\npa: failed, no changes\n" {
			t.Errorf("got exit %d, stderr %q", code, stderr.String())
		}
	})
}

// secret returns text encrypted for the identity, in the form of a
// !secret value in a project file.
func secret(t *testing.T, id *age.HybridIdentity, text string) string {
	t.Helper()
	var b bytes.Buffer
	w, err := age.Encrypt(&b, id.Recipient())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(w, text); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return "!secret " + base64.StdEncoding.EncodeToString(b.Bytes())
}

// Secrets in output: a file with a secret, its removed lines, and the
// record of the file on the host.
func TestApplySecrets(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "sec")
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	const first, second = "CANARY-first", "CANARY-second"
	dir := project(t, "", "")
	if err := os.WriteFile(filepath.Join(dir, "age.key"), []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	apply := func(key, steps string) (int, string, string) {
		t.Helper()
		vars := ""
		if strings.Contains(steps, "vars.key") {
			vars = "vars:\n  key: " + secret(t, id, key) + "\n"
		}
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {sec: }\nrecipients: ["+id.Recipient().String()+"]\n"+
			vars+"steps:\n"+steps)
		cmd := winchCommand(t, dir, "", "apply", "--yes")
		cmd.Env = append(os.Environ(), "WINCH_AGE_KEY=age.key")
		code, stdout, stderr := output(t, cmd)
		if strings.Contains(strings.ToUpper(stdout+stderr), "CANARY") {
			t.Errorf("the output shows a secret:\n%s%s", stdout, stderr)
		}
		return code, stdout, stderr
	}
	const applied = "\n1 host: 1 to change, 0 unchanged\n\nsec: ~ file /etc/app.env\nsec: login test passed\n\n1 host: 1 changed, 0 unchanged\n"
	file := func(content string) string {
		return "  - file: {path: /etc/app.env, mode: \"0600\", content: !tpl \"" + content + "\"}\n"
	}
	const records = "/var/lib/winch/projects/it/secrets"

	code, stdout, stderr := apply(first, file(`USER=app\nAPI_KEY={{ vars.key }}\nMODE=fast\n`))
	check(t, code, stdout, stderr, 0, `sec
  + file /etc/app.env
      mode: 0600
      @@ -0,0 +1,3 @@
      +USER=app
      +API_KEY=(secret)
      +MODE=fast

1 host: 1 to change, 0 unchanged

sec: + file /etc/app.env
sec: login test passed

1 host: 1 changed, 0 unchanged
`, "")
	if got := vm.MustRun(t, "cat /etc/app.env; stat -c '%U %a' "+records+"/*; ls "+records+" | wc -l; grep -c CANARY "+records+"/* || true"); got != "USER=app\nAPI_KEY="+first+"\nMODE=fast\nroot 600\n1\n0\n" {
		t.Errorf("the file and its record: %q", got)
	}

	// The file matches its record: the removed lines come from the record.
	code, stdout, stderr = apply(second, file(`USER=app\nAPI_KEY={{ vars.key }}\nMODE=slow\n`))
	check(t, code, stdout, stderr, 0, `sec
  ~ file /etc/app.env
      @@ -2,2 +2,2 @@
      -API_KEY=(secret)
      -MODE=fast
      +API_KEY=(secret) (secret value changed)
      +MODE=slow
`+applied, "")

	// Someone changed the file: a removed line shows as the new line it
	// fits, or is hidden.
	vm.MustRun(t, "printf 'USER=root\\nAPI_KEY=by-hand\\nMODE=slow\\nTOKEN=abc\\n' >/etc/app.env")
	code, stdout, stderr = apply(second, file(`USER=app\nAPI_KEY={{ vars.key }}\nMODE=slow\n`))
	check(t, code, stdout, stderr, 0, `sec
  ~ file /etc/app.env
      @@ -1,2 +1,2 @@
      -(line hidden: may contain a secret)
      -API_KEY=(secret)
      +USER=app
      +API_KEY=(secret) (secret value changed)
      @@ -4 +3,0 @@
      -(line hidden: may contain a secret)
`+applied, "")

	// Secrets in output: a secret part of the name of a step, and a
	// secret in the output of a command, show as (secret).
	code, _, stderr = apply(second, "  - cmd: {command: !tpl \"echo key={{ vars.key }}; echo $((1+1)); exit 1\"}\n")
	if want := "sec: cmd echo key=(secret); echo $((1+1)); exit 1: exit status 1: key=(secret)\n  2\nsec: failed, no changes\n"; code != 1 || stderr != want {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	// An error of an expression that reads a secret shows no text.
	code, stdout, stderr = apply(second, "  - cmd: {command: !expr \"vars.key + 1\"}\n")
	check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n",
		"sec: cmd: winch.yaml:8:36: the error is hidden because the expression references a secret\n\n"+didNotStart)

	// A value computed from a secret is secret in every message.
	code, stdout, stderr = apply(second, "  - file: {path: !expr '\"/etc/\" + lower(vars.key)', mode: \"0600\"}\n")
	check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", "sec: file (secret): (secret) does not exist\n\n"+didNotStart)

	// A module prints a value with its secret parts as (secret), even after
	// winch cleans the path. The filter cannot do this job: the clean path
	// no longer holds the value of the secret.
	code, stdout, stderr = apply("CANARY-dir/", "  - file: {path: !tpl \"/etc/{{ vars.key }}\", mode: \"0600\"}\n"+
		"  - cmd: {command: \"true\", unless: \"true\", dir: !tpl \"/etc/{{ vars.key }}\"}\n    name: in a directory\n"+
		"  - cmd: {command: \"true\", creates: !tpl \"/etc/hostname/{{ vars.key }}\", user: !expr upper(vars.key)}\n    name: as a user\n")
	check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n",
		"sec: file /etc/(secret): /etc/(secret) does not exist\n\n"+didNotStart)
	code, _, stderr = apply("CANARY-dir/", "  - cmd: {command: \"true\", unless: \"true\", dir: !tpl \"/etc/{{ vars.key }}\"}\n    name: in a directory\n")
	if want := "sec: in a directory: cannot change to directory /etc/(secret): no such file or directory\nsec: failed, no changes\n"; code != 1 || stderr != want {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = apply("CANARY-dir/", "  - cmd: {command: \"true\", user: !expr upper(vars.key)}\n    name: as a user\n")
	if want := "sec: as a user: user \"(secret)\" does not exist on the host\nsec: failed, no changes\n"; code != 1 || stderr != want {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	code, _, stderr = apply("CANARY-dir/", "  - file: {path: /etc/app-owned, content: a, owner: !expr upper(vars.key), group: !tpl \"g{{ upper(vars.key) }}\"}\n")
	if want := "sec: file /etc/app-owned: user \"(secret)\" does not exist on the host\nsec: failed, no changes\n"; code != 1 || stderr != want {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}

	// The filter knows only the values of the project's secrets, and not
	// a value that an expression computed from one. So the word root
	// still shows on a step that gives it as plain text, and in the
	// output of a command.
	vm.MustRun(t, "echo a >/etc/app-root; chown admin:adm /etc/app-root; echo a >/etc/app-plain; chown admin /etc/app-plain")
	code, stdout, stderr = apply("CANARY-any", "  - file: {path: /etc/app-root, owner: !expr 'vars.key != \"\" ? \"root\" : \"app\"', group: !expr 'vars.key != \"\" ? \"root\" : \"app\"'}\n"+
		"  - file: {path: /etc/app-plain, owner: root}\n"+
		"  - cmd: {command: \"echo the user is root; exit 1\"}\n    name: fail\n")
	check(t, code, stdout, stderr, 1, `sec
  ~ file /etc/app-root
      owner: admin -> (secret)
      group: adm -> (secret)
  ~ file /etc/app-plain
      owner: admin -> root
  ! fail
      runs every time
      echo the user is root; exit 1

1 host: 1 to change, 0 unchanged

sec: ~ file /etc/app-root
sec: ~ file /etc/app-plain
`+"sec: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n", "sec: fail: exit status 1: the user is root\nsec: failed after 2 changes\n")

	// The filter runs only on text from the host. A value that is written in
	// plain shows as it is, even when a secret has the same text. The output
	// of the command shows the secret as (secret).
	const when = "    when: !expr 'vars.key != \"\"'\n"
	code, _, stderr = apply("hunter2", "  - cmd: {command: \"echo hunter2; exit 1\"}\n"+when)
	if want := "sec: cmd echo hunter2; exit 1: exit status 1: (secret)\nsec: failed, no changes\n"; code != 1 || stderr != want {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	// The filter also runs on the old lines of a file that a diff shows.
	vm.MustRun(t, "printf 'user=app\\npass=hunter2\\n' >/etc/app-old")
	code, stdout, stderr = apply("hunter2", "  - file: {path: /etc/app-old, content: \"user=app\\n\"}\n"+when)
	check(t, code, stdout, stderr, 0, `sec
  ~ file /etc/app-old
      @@ -2 +1,0 @@
      -pass=(secret)

1 host: 1 to change, 0 unchanged

sec: ~ file /etc/app-old
sec: login test passed

1 host: 1 changed, 0 unchanged
`, "")

	// Security: the records of a project are in a directory that only
	// root can read.
	if got := vm.MustRun(t, "stat -c '%U %a' /var/lib/winch /var/lib/winch/projects /var/lib/winch/projects/it "+records); got != "root 700\nroot 700\nroot 700\nroot 700\n" {
		t.Errorf("the directories of the records: %q", got)
	}

	// Connection: a record that a newer winch wrote fails the host.
	vm.MustRun(t, "rm "+records+"/*; rm /etc/app.env")
	if code, _, stderr := apply(second, file(`USER=app\nAPI_KEY={{ vars.key }}\nMODE=slow\n`)); code != 0 || stderr != "" {
		t.Fatalf("got exit %d, stderr %q", code, stderr)
	}
	record := strings.TrimSpace(vm.MustRun(t, "ls "+records+"/*"))
	vm.MustRun(t, "cp "+record+" /tmp/record; echo '{\"version\": 2, \"hash\": \"x\"}' >"+record)
	code, stdout, stderr = apply(second, file(`USER=app\n`))
	check(t, code, stdout, stderr, 1, "1 host: 0 to change, 0 unchanged, 1 failed\n", "sec: file /etc/app.env: "+record+" was written by a newer version of winch. Upgrade winch.\n\n"+didNotStart)
	vm.MustRun(t, "cp /tmp/record "+record)

	// A file without a secret has no record. Its removed lines come from
	// the record that it had.
	code, stdout, stderr = apply(second, file(`USER=app\n`))
	check(t, code, stdout, stderr, 0, `sec
  ~ file /etc/app.env
      @@ -2,2 +1,0 @@
      -API_KEY=(secret)
      -MODE=slow
`+applied, "")
	if got := vm.MustRun(t, "cat /etc/app.env; ls "+records); got != "USER=app\n" {
		t.Errorf("the file and the records: %q", got)
	}

	// What winch knows about the secrets of a value does not change the
	// value that goes to the host.
	const picks = `vars:
  use_db: false
  dsn: !tpl "postgres://app:{{ vars.key }}@db/app"
`
	run := func(name, key, body string, args ...string) (int, string, string) {
		t.Helper()
		write(t, dir, "winch.yaml", "name: "+name+"\nssh_config: ssh_config\nhosts: {sec: }\nrecipients: ["+id.Recipient().String()+"]\n"+
			strings.Replace(body, "vars:\n", "vars:\n  key: "+secret(t, id, key)+"\n", 1))
		cmd := winchCommand(t, dir, "", args...)
		cmd.Env = append(os.Environ(), "WINCH_AGE_KEY=age.key")
		code, stdout, stderr := output(t, cmd)
		if strings.Contains(strings.ToUpper(stdout+stderr), "CANARY") {
			t.Errorf("the output shows a secret:\n%s%s", stdout, stderr)
		}
		return code, stdout, stderr
	}
	if code, _, stderr := run("it", first, picks+`steps:
  - file: {path: /etc/app-dsn1, content: !tpl "DSN={{ vars.use_db ? vars.dsn : 'none' }}\n"}
  - file: {path: /etc/app-dsn2, content: !expr 'vars.use_db ? vars.dsn : "none"'}
  - file: {path: /etc/app-dsn3, content: !expr 'last([vars.dsn, "none"])'}
  - file: {path: /etc/app-dsn4, content: !tpl "{{ for x in [vars.dsn, 'none'] }}{{ x }};{{ end }}"}
`, "apply", "--yes"); code != 0 || stderr != "" {
		t.Fatalf("got exit %d, stderr %q", code, stderr)
	}
	if got := vm.MustRun(t, "cat /etc/app-dsn1; cat /etc/app-dsn2 /etc/app-dsn3 /etc/app-dsn4"); got != "DSN=none\nnonenonepostgres://app:"+first+"@db/app;none;" {
		t.Errorf("the files: %q", got)
	}

	// Apply: when the plan has no line, apply ends and writes nothing on the
	// host, not even the record of a file that holds a secret and is ok.
	const env = "vars:\nsteps:\n  - file: {path: /etc/app-ok.env, content: !tpl \"API_KEY={{ vars.key }}\\n\"}\n"
	vm.MustRun(t, "rm -f "+records+"/*; printf 'API_KEY="+first+"\\n' >/etc/app-ok.env")
	code, stdout, stderr = run("it", first, env, "apply")
	check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
	if got := vm.MustRun(t, "ls "+records+" | wc -l"); got != "0\n" {
		t.Errorf("after apply, the host has %s records", got)
	}

	// Connection: the state of a project is in /var/lib/winch/projects, so a
	// project can have the name of another file of winch, such as lock.
	for _, name := range []string{"lock", "bin"} {
		vm.MustRun(t, "rm /etc/app-ok.env")
		if code, _, stderr := run(name, first, env, "apply", "--yes"); code != 0 || stderr != "" {
			t.Errorf("the project %s: got exit %d, stderr %q", name, code, stderr)
		}
		if got := vm.MustRun(t, "ls /var/lib/winch/projects/"+name+"/secrets | wc -l; test -f /var/lib/winch/lock && ls /var/lib/winch/bin | wc -l"); got != "1\n1\n" {
			t.Errorf("the project %s: the state is %q", name, got)
		}
	}
}

// Failures: a host that fails in apply does not stop the other hosts of
// its stage. Facts: a host that cannot be read fails the hosts whose
// expressions read the facts of hosts.
func TestApplyHosts(t *testing.T) {
	t.Parallel()
	east, west := lab.StartVM(t, "east"), lab.StartVM(t, "west")
	const down = "Host down\n  HostName 127.0.0.1\n  Port 1\n"
	dir := project(t, `hosts: {east: , west: , down: }
steps:
  - file: {path: /etc/h1, content: !tpl "{{ host.name }} on {{ host.facts.os.id }}\n"}
  - cmd: {command: "echo broken; exit 1", creates: /etc/none}
    hosts: west
    name: break
  - file: {path: /etc/h2, content: "x\n"}
`, down)
	code, stdout, stderr := winch(t, dir, "", "apply", "--yes", "--hosts", "east,west")
	id := strings.Fields(releases[os.Getenv("WINCH_VM_OS")])[0]
	plan := fmt.Sprintf(`east
  + file /etc/h1
      @@ -0,0 +1 @@
      +east on %[1]s
  + file /etc/h2
      @@ -0,0 +1 @@
      +x

west
  + file /etc/h1
      @@ -0,0 +1 @@
      +west on %[1]s
  ! break
      echo broken; exit 1
  + file /etc/h2
      @@ -0,0 +1 @@
      +x

`, id)
	// The hosts run at the same time, so their lines mix.
	rest, ok := strings.CutPrefix(stdout, plan+"2 hosts: 2 to change, 0 unchanged\n\n")
	lines := strings.SplitAfter(rest, "\n")
	slices.Sort(lines[:min(len(lines), 3)])
	if got := strings.Join(lines, ""); !ok || got != "east: + file /etc/h1\neast: + file /etc/h2\nwest: + file /etc/h1\neast: login test passed\nwest: login test passed\n\n2 hosts: 1 changed, 0 unchanged, 1 failed\n" {
		t.Errorf("stdout:\n%s", stdout)
	}
	if code != 1 || stderr != "west: break: exit status 1: broken\nwest: failed after 1 change\n" {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	if got := east.MustRun(t, "cat /etc/h1 /etc/h2") + west.MustRun(t, "cat /etc/h1; ls /etc/h2 2>/dev/null || true"); got != "east on "+id+"\nx\nwest on "+id+"\n" {
		t.Errorf("the hosts have %q", got)
	}

	// An unreachable host is a failed host, and the plan shows the others.
	code, stdout, stderr = winch(t, dir, "", "plan")
	unreachable := regexp.MustCompile(`^down: unreachable: ssh: [^\n]+\n\n$`)
	if code != 1 || stdout != "west\n  ! break\n      echo broken; exit 1\n  + file /etc/h2\n      @@ -0,0 +1 @@\n      +x\n\n3 hosts: 1 to change, 1 unchanged, 1 failed\n" || !unreachable.MatchString(stderr) {
		t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	// Apply: apply starts only when no host failed in the plan.
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	notStarted := regexp.MustCompile(`^down: unreachable: ssh: [^\n]+\n\napply did not start: 1 host failed in the plan\n$`)
	if code != 1 || !strings.HasSuffix(stdout, "\n3 hosts: 1 to change, 1 unchanged, 1 failed\n") || !notStarted.MatchString(stderr) {
		t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	if got := west.MustRun(t, "ls /etc/h2 2>/dev/null || true"); got != "" {
		t.Errorf("apply changed west: %q", got)
	}

	write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {east: , west: , down: }
steps:
  - file: {path: /etc/h3, content: !tpl "{{ host.name }}\n"}
  - file: {path: /etc/peers, content: !expr 'join(map(hosts, .facts.os.id), " ")'}
    hosts: east
`)
	code, stdout, stderr = winch(t, dir, "", "plan", "--hosts", "east,west")
	facts := regexp.MustCompile(`^east: file /etc/peers: winch\.yaml:6:39: gather the facts of down: unreachable: ssh: [^\n]+\n\n$`)
	if code != 1 || stdout != "west\n  + file /etc/h3\n      @@ -0,0 +1 @@\n      +west\n\n2 hosts: 1 to change, 0 unchanged, 1 failed\n" || !facts.MatchString(stderr) {
		t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
}

// Stages, Failures, Output: a run of stages on two hosts, with
// parallelism, a failure, --stages, colors, and progress.
func TestStages(t *testing.T) {
	t.Parallel()
	s1, s2 := lab.StartVM(t, "s1"), lab.StartVM(t, "s2")
	const stages = `hosts: {s1: , s2: }
stages:
  - name: base
    steps:
      - file: {path: /etc/s-base, content: "b\n"}
  - parallelism: 1
    steps:
      - cmd: {command: "date +%s%N >/tmp/s-start; sleep 2; date +%s%N >/tmp/s-end", creates: /tmp/s-end}
        name: deploy
  - name: last
    steps:
      - file: {path: /etc/s-last, content: "l\n"}
`
	dir := project(t, stages, "")
	block := func(host string) string {
		return host + `
  base
    + file /etc/s-base
        @@ -0,0 +1 @@
        +b
  2
    ! deploy
        date +%s%N >/tmp/s-start; sleep 2; date +%s%N >/tmp/s-end
  last
    + file /etc/s-last
        @@ -0,0 +1 @@
        +l

`
	}
	const plan = "2 hosts: 2 to change, 0 unchanged\n"
	code, stdout, stderr := winch(t, dir, "", "plan")
	check(t, code, stdout, stderr, 0, block("s1")+block("s2")+plan, "")

	// Commands: --stages plans only these stages. A name that matches no
	// stage is an error.
	code, stdout, stderr = winch(t, dir, "", "plan", "--stages", "lsat")
	check(t, code, stdout, stderr, 3, "", "winch plan: --stages \"lsat\" matches no stage. Did you mean \"last\"?\n")
	code, stdout, stderr = winch(t, dir, "", "plan", "--stages", "last", "--hosts", "s2")
	check(t, code, stdout, stderr, 0, "s2\n  last\n    + file /etc/s-last\n        @@ -0,0 +1 @@\n        +l\n\n1 host: 1 to change, 0 unchanged\n", "")

	// Stages: every host finishes a stage before any host starts the
	// next one. With parallelism 1, s2 starts when s1 has finished.
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	rest, ok := strings.CutPrefix(stdout, block("s1")+block("s2")+plan+"\n")
	lines := strings.SplitAfter(rest, "\n")
	if len(lines) == 11 {
		slices.Sort(lines[:2])
		slices.Sort(lines[4:6])
	}
	if got := strings.Join(lines, ""); !ok || got != "s1: base: + file /etc/s-base\ns2: base: + file /etc/s-base\ns1: 2: ! deploy\ns2: 2: ! deploy\n"+
		"s1: last: + file /etc/s-last\ns2: last: + file /etc/s-last\ns1: login test passed\ns2: login test passed\n\n2 hosts: 2 changed, 0 unchanged\n" {
		t.Errorf("stdout:\n%s", stdout)
	}
	if code != 0 || stderr != "" {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	// The clocks of the two VMs can differ by less than a second. The
	// command sleeps 2 seconds, so a parallel run still fails.
	end, errEnd := strconv.ParseInt(strings.TrimSpace(s1.MustRun(t, "cat /tmp/s-end")), 10, 64)
	start, errStart := strconv.ParseInt(strings.TrimSpace(s2.MustRun(t, "cat /tmp/s-start")), 10, 64)
	if errEnd != nil || errStart != nil || end-start > int64(time.Second) {
		t.Errorf("s1 ended at %d, and s2 started at %d (%v, %v)", end, start, errEnd, errStart)
	}
	code, stdout, stderr = winch(t, dir, "", "plan", "--exit-code")
	check(t, code, stdout, stderr, 0, "2 hosts: 0 to change, 2 unchanged\n", "")

	// Failures: a host that failed in a stage stops the run after that
	// stage. With parallelism, no new host starts.
	write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {s1: , s2: }
stages:
  - name: base
    steps:
      - file: {path: /etc/s-base2, content: "b\n"}
        hosts: s2
  - name: roll
    parallelism: 1
    steps:
      - cmd: {command: "echo no space left; exit 3", creates: /tmp/s-none}
        name: deploy
        hosts: s1
  - name: last
    steps:
      - file: {path: /etc/s-last2, content: "l\n"}
`)
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	if !strings.HasSuffix(stdout, "\n2 hosts: 2 to change, 0 unchanged\n\ns2: base: + file /etc/s-base2\ns1: login test passed\ns2: login test passed\n\n2 hosts: 0 changed, 0 unchanged, 2 failed\n") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if code != 1 || stderr != "s1: roll: deploy: exit status 3: no space left\ns2: not started: s1 failed in stage roll\ns1: failed, no changes\ns2: not started after 1 change\n" {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	if got := s1.MustRun(t, "ls /etc/s-last2 2>/dev/null || true") + s2.MustRun(t, "ls /etc/s-base2 /etc/s-last2 2>/dev/null || true"); got != "/etc/s-base2\n" {
		t.Errorf("the hosts have %q", got)
	}

	// Output: a host that is at one step for 30 seconds prints a line,
	// with the last line that the command printed.
	write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {s1: , s2: }
stages:
  - name: slow
    steps:
      - cmd: {command: "echo one; echo copying files; sleep 32", creates: /tmp/s-slow}
        name: copy
        hosts: s1
`)
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	if code != 0 || stderr != "s1: slow: copy: still running (30s): copying files\n" {
		t.Errorf("got exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}

	// Output: at a terminal, the plan has colors, and each busy host has
	// a status line. Nothing of the status lines stays when the run ends.
	write(t, dir, "winch.yaml", `name: it
ssh_config: ssh_config
hosts: {s1: , s2: }
stages:
  - name: web
    steps:
      - file: {path: /etc/s-color, content: "c\n"}
        hosts: s1
      - cmd: {command: "echo unpacking; sleep 2", creates: /tmp/s-color}
        name: install
        hosts: s1
`)
	shown, answer := terminal(t, dir, "xterm-256color", "", "apply")
	const bold, green, cyan, off = "\x1b[1m", "\x1b[32m", "\x1b[36m", "\x1b[m"
	wantPlan := bold + "s1" + off + "\n  " + bold + "web" + off + "\n    " + green + "+" + off + " file /etc/s-color\n        " +
		cyan + "@@ -0,0 +1 @@" + off + "\n        " + green + "+c" + off + "\n    " + cyan + "!" + off + " install\n        echo unpacking; sleep 2\n\n" +
		"2 hosts: 1 to change, 1 unchanged\n\nApply these changes? [y/N] "
	if !strings.HasSuffix(shown, wantPlan) {
		t.Errorf("the plan at a terminal: %q", shown)
	}
	status := regexp.MustCompile(`\x1b\[[12]A\x1b\[J$`)
	// A fast plan ends before the first status line.
	if before := strings.TrimSuffix(shown, wantPlan); before != "" && !status.MatchString(before) {
		t.Errorf("before the plan at a terminal: %q", before)
	}
	rest, code = answer("y")
	if code != 0 || !strings.Contains(rest, "s1: web: "+green+"+"+off+" file /etc/s-color\n") ||
		!strings.Contains(rest, " s1: web: install (0:01)  \x1b[2munpacking"+off+"\n") ||
		!strings.HasSuffix(rest, "\x1b[1A\x1b[Js1: login test passed\n\n2 hosts: 1 changed, 1 unchanged\n") {
		t.Errorf("apply at a terminal: exit %d, %q", code, rest)
	}
}

// Order on a host, Connection, Security: winch records a pending handler
// in the state of the project on the host, in a file that only root can
// read. A run that is killed before the handler ran leaves the record, and
// the next run runs the handler.
func TestHandlers(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "hd")
	const handler = `handlers:
  reload:
    - cmd: {command: "date >>/tmp/hd-reloaded"}
`
	dir := project(t, `hosts: {hd: }
steps:
  - file: {path: /etc/hd.conf, content: "a\n"}
    on_change: reload
  - cmd: {command: "touch /tmp/hd-started; sleep 300", creates: /tmp/hd-done}
`+handler, "")
	cmd := winchCommand(t, dir, "", "apply", "--yes")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	vm.MustRun(t, "until test -e /tmp/hd-started; do sleep 0.1; done")
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	cmd.Wait() //nolint:errcheck // winch was killed
	// The helper stops the command and ends when it sees the connection
	// end.
	got := vm.MustRun(t, "while pgrep -x sleep >/dev/null || pgrep -f '^/var/lib/winch/bin/' >/dev/null; do sleep 0.1; done; "+
		"stat -c '%U %a' /var/lib/winch/projects /var/lib/winch/projects/it/pending; cat /var/lib/winch/projects/it/pending; ls /tmp/hd-reloaded 2>&1 || true")
	if got != "root 700\nroot 600\n"+`{"version":1,"pending":[{"stage":"","recipes":null,"handler":"reload"}]}`+"ls: cannot access '/tmp/hd-reloaded': No such file or directory\n" {
		t.Errorf("the host after the kill: %q", got)
	}

	write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {hd: }\nsteps:\n  - file: {path: /etc/hd.conf, content: \"a\\n\"}\n    on_change: reload\n"+handler)
	const plan = `hd
  ! handler reload
      ! cmd date >>/tmp/hd-reloaded

1 host: 1 to change, 0 unchanged
`
	code, stdout, stderr := winch(t, dir, "", "plan", "--exit-code")
	check(t, code, stdout, stderr, 2, plan, "")
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	check(t, code, stdout, stderr, 0, plan+"\nhd: ! handler reload\nhd: login test passed\n\n1 host: 1 changed, 0 unchanged\n", "")
	if got := vm.MustRun(t, "wc -l </tmp/hd-reloaded"); strings.TrimSpace(got) != "1" {
		t.Errorf("the handler ran %s times", got)
	}
	code, stdout, stderr = winch(t, dir, "", "apply", "--yes")
	check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
	if got := vm.MustRun(t, "wc -l </tmp/hd-reloaded"); strings.TrimSpace(got) != "1" {
		t.Errorf("after the next run, the handler ran %s times", got)
	}
}

// Stages, Order on a host, Modules, Secrets in output: the health check
// of a stage on a real host. Its command runs as the command of a step
// does, once a second, until it has passed for the time in stable. A
// check that failed stays in the state of the project on the host, and
// the next run does it. The output of the command passes the secret
// filter.
func TestHealthcheck(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "hc")
	id, err := age.GenerateHybridIdentity()
	if err != nil {
		t.Fatal(err)
	}
	dir := project(t, "", "")
	if err := os.WriteFile(filepath.Join(dir, "age.key"), []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token := secret(t, id, "CANARY-token")
	run := func(healthcheck string, args ...string) (int, string, string) {
		t.Helper()
		vars := ""
		if strings.Contains(healthcheck, "vars.token") {
			vars = "vars:\n  token: " + token + "\n"
		}
		write(t, dir, "winch.yaml", "name: it\nssh_config: ssh_config\nhosts: {hc: }\nrecipients: ["+id.Recipient().String()+"]\n"+
			vars+"stages:\n  - name: web\n    steps:\n      - file: {path: /etc/hc.conf, content: \"a\\n\"}\n"+
			"    healthcheck: "+healthcheck+"\n")
		cmd := winchCommand(t, dir, "", args...)
		cmd.Env = append(os.Environ(), "WINCH_AGE_KEY=age.key")
		code, stdout, stderr := output(t, cmd)
		if strings.Contains(stdout+stderr, "CANARY") {
			t.Errorf("the output shows a secret:\n%s%s", stdout, stderr)
		}
		return code, stdout, stderr
	}
	const records = "cat /var/lib/winch/projects/it/pending"
	const pending = `{"version":1,"pending":[{"stage":"web","recipes":null,"healthcheck":true}]}`

	// The shell cannot find the command: the host fails at once.
	code, stdout, stderr := run(`{command: !tpl "hc-probe {{ vars.token }}"}`, "apply", "--yes")
	if !strings.HasSuffix(stdout, "\nhc: web: + file /etc/hc.conf\nhc: login test passed\n\n1 host: 0 changed, 0 unchanged, 1 failed\n") {
		t.Errorf("stdout:\n%s", stdout)
	}
	if code != 1 || stderr != "hc: web: health check: exit status 127: /dev/fd/3: 1: hc-probe: not found\nhc: failed after 1 change\n" {
		t.Errorf("got exit %d, stderr %q", code, stderr)
	}
	if got := vm.MustRun(t, records); got != pending {
		t.Errorf("the records after the failure: %q", got)
	}

	plan := func(command string) string {
		return "hc\n  web\n    ! health check\n        " + command + "\n\n1 host: 1 to change, 0 unchanged\n"
	}
	const failing = "echo refused (secret); echo $(id -u):$(pwd):$HOME >>/tmp/hc-runs; false"
	const passing = "n=$(cat /tmp/hc-n 2>/dev/null || echo 0); echo $((n+1)) >/tmp/hc-n; test $n -ge 2"
	const fails = `{command: !tpl "echo refused {{ vars.token }}; echo $(id -u):$(pwd):$HOME >>/tmp/hc-runs; false", timeout: 3s}`
	code, stdout, stderr = run(fails, "plan", "--exit-code")
	check(t, code, stdout, stderr, 2, plan(failing), "")

	// The check has not passed after timeout. The command printed the
	// secret.
	code, stdout, stderr = run(fails, "apply", "--yes")
	check(t, code, stdout, stderr, 1, plan(failing)+"\n\n1 host: 0 changed, 0 unchanged, 1 failed\n",
		"hc: web: health check: did not pass within 3s: exit status 1: refused (secret)\nhc: failed, no changes\n")
	if got := vm.MustRun(t, "sort -u /tmp/hc-runs; wc -l </tmp/hc-runs"); got != "0:/:/root\n2\n" && got != "0:/:/root\n3\n" {
		t.Errorf("the runs of the command: %q", got)
	}
	if got := vm.MustRun(t, records); got != pending {
		t.Errorf("the records after the timeout: %q", got)
	}

	// The command fails twice and then passes. winch runs it for the
	// time in stable more.
	const passes = `{command: "` + passing + `", stable: 2s}`
	code, stdout, stderr = run(passes, "apply", "--yes")
	check(t, code, stdout, stderr, 0, plan(passing)+"\nhc: web: health check passed\n\n1 host: 0 changed, 1 unchanged\n", "")
	// A slow connection can make two runs more than two seconds apart.
	if got := vm.MustRun(t, "cat /tmp/hc-n; "+records); got != "5\n"+`{"version":1,"pending":[]}` && got != "4\n"+`{"version":1,"pending":[]}` {
		t.Errorf("the runs of the command and the records: %q", got)
	}
	code, stdout, stderr = run(passes, "apply", "--yes")
	check(t, code, stdout, stderr, 0, "1 host: 0 to change, 1 unchanged\n", "")
}
