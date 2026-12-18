package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/fakehost"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/protocol"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/vmtest"
)

func runProject(t *testing.T) string {
	return vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n  web2: {}\ngroups:\n  none:\n    hosts: []\n",
	})
}

// spec: Inventory; CLI
func TestEmptyInventory(t *testing.T) {
	tests := []struct {
		name      string
		inventory string
		want      string
	}{
		{"empty hosts", "hosts: {}\n", "inventories/test.yaml:1:8: inventory test has no hosts\n"},
		{"an empty file", "", "inventories/test.yaml:1:1: inventory test has no hosts\n"},
		{"a comment-only file", "# no hosts yet\n", "inventories/test.yaml:1:1: inventory test has no hosts\n"},
		{"an empty group", "groups:\n  mail:\n    hosts: []\n", "inventories/test.yaml:1:1: inventory test has no hosts\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := vmtest.WriteProject(t, map[string]string{
				"winch.yaml":            "name: acme\ninventory: test\n",
				"inventories/test.yaml": tt.inventory,
				"pipelines/site.yaml":   motd,
			})
			for _, args := range [][]string{
				{"plan", "site"},
				{"apply", "site", "--yes"},
				{"run", "all", "pkg", "name=htop", "--yes"},
				{"exec", "all", "--", "uptime"},
			} {
				h := fakehost.New()
				r := winch(t, dir, h, false, "", args...)
				if r.code != exitInvalid || r.err != tt.want {
					t.Errorf("winch %s: exit %d, stderr %q, want %q", strings.Join(args, " "), r.code, r.err, tt.want)
				}
				if len(h.Connects) != 0 {
					t.Errorf("winch %s: winch contacted a host", strings.Join(args, " "))
				}
			}
			if r := winch(t, dir, fakehost.New(), false, "", "validate"); r.code != exitOK {
				t.Errorf("winch validate: exit %d, stderr %q", r.code, r.err)
			}
		})
	}
}

// spec: CLI (winch run)
func TestRun(t *testing.T) {
	dir := runProject(t)
	h := fakehost.New()
	r := winch(t, dir, h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi", "--yes")
	if r.code != exitOK || !strings.HasPrefix(r.out, "web1\n  run\n    + file /etc/motd\n") || !strings.Contains(r.out, "web1: run: + file /etc/motd\n") {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	if c, _ := h.File("web1", "/etc/motd"); c != "hi" {
		t.Errorf("web1 /etc/motd = %q", c)
	}
	if _, ok := h.File("web2", "/etc/motd"); ok {
		t.Error("run changed a host outside the pattern")
	}
	r = winch(t, dir, h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi")
	if r.code != exitOK || !strings.Contains(r.out, "1 host: 0 to change, 1 unchanged, 0 unknown\n") {
		t.Errorf("second run: exit %d, stdout %q", r.code, r.out)
	}
	r = winch(t, dir, h, false, "", "run", "all", "pkg", "name=[htop,curl]", "--yes")
	if r.code != exitOK || strings.Count(r.out, ": run: + pkg htop, curl\n") != 2 {
		t.Errorf("run on all: exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	r = winch(t, dir, h, false, "", "run", "web2", "file", "path=/etc/n", `content="0644"`, "--yes")
	if c, _ := h.File("web2", "/etc/n"); r.code != exitOK || c != "0644" {
		t.Errorf("a quoted number: exit %d, content %q, stderr %q", r.code, c, r.err)
	}
}

// spec: Running a pipeline/Apply ("Ad hoc commands")
func TestRunKeepsRecords(t *testing.T) {
	dir := runProject(t)
	h := fakehost.New()
	h.SetFile("web1", "/etc/motd", "hi")
	then := protocol.Then{Pipeline: "run", Stage: "web", Module: "file", Mains: mains("/etc/aliases")}
	gate := protocol.Check{Pipeline: "run", Stage: "web"}
	h.SetThen("web1", then)
	h.Pend("web1", gate)
	r := winch(t, dir, h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi", "--yes")
	if r.code != exitOK || r.err != "" {
		t.Errorf("exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	if len(h.ThenOf("web1")) != 1 || len(h.ChecksOf("web1")) != 1 {
		t.Errorf("records after run: %v %v, want both", h.ThenOf("web1"), h.ChecksOf("web1"))
	}
}

// spec: CLI (winch run); CLI/Errors
func TestRunArgs(t *testing.T) {
	dir := runProject(t)
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no module", []string{"web1"}, "winch run: needs a host pattern and a module"},
		{"no key", []string{"web1", "pkg", "htop"}, "winch run: htop: an argument is key=value, such as name=htop"},
		{"empty key", []string{"web1", "pkg", "=htop"}, "winch run: =htop: an argument is key=value, such as name=htop"},
		{"a key twice", []string{"web1", "pkg", "name=a", "name=b"}, "winch run: name=b: name is given twice"},
		{"unknown module", []string{"web1", "pkgg", "name=htop"}, `winch run: unknown module "pkgg"; did you mean "pkg"?`},
		{"a step field", []string{"web1", "when", "x=1"}, `winch run: unknown module "when"`},
		{"unknown key", []string{"web1", "pkg", "nam=htop"}, `winch run: nam=htop: unknown key "nam"; did you mean "name"?`},
		{"missing key", []string{"web1", "pkg"}, `winch run: pkg: a pkg step needs name`},
		{"a map", []string{"web1", "file", "path=/x", "content={a: b}"}, `winch run: content={a: b}: YAML reads a map; quote it: 'content="{a: b}"'`},
		{"a comment", []string{"web1", "file", "path=/x", "content=a #b"}, `winch run: content=a #b: YAML drops the comment; quote it: 'content="a #b"'`},
		{"a number with other text", []string{"web1", "file", "path=/x", "content=x", "mode=0644"}, `winch run: mode=0644: YAML reads 0644 as 644; quote it: 'mode="0644"'`},
		{"null", []string{"web1", "file", "path=/x", "content="}, "winch run: content=: null is not a value"},
		{"a tag", []string{"web1", "file", "path=/x", "content=!tpl x"}, "winch run: content=!tpl x: takes no !tpl values"},
		{"a wrong type", []string{"web1", "pkg", "name=htop", "recommends=yes"}, `winch run: recommends=yes: recommends: expected true or false, got the string "yes"`},
		{"template", []string{"web1", "file", "path=/x", "template=a.tmpl"}, "winch run: template=a.tmpl: works only in a file of the project"},
		{"source", []string{"web1", "file", "path=/x", "source=a"}, "winch run: source=a: works only in a file of the project"},
		{"assert", []string{"all", "assert", "command=systemctl is-active nginx", "message=down"}, `winch run: unknown module "assert"`},
		{"a service step without an action", []string{"web1", "service", "name=nginx"}, "winch run: service: a service step needs running, enabled, reloaded, or restarted"},
		{"unit source", []string{"web1", "unit", "name=app.service", "source=app.service"}, "winch run: source=app.service: works only in a file of the project"},
		{"dir source", []string{"web1", "dir", "path=/x", "source=a"}, "winch run: source=a: works only in a file of the project"},
		{"unknown host", []string{"web9", "pkg", "name=htop"}, `winch run: unknown host or group "web9" in inventories/test.yaml; did you mean "web1"?`},
		{"no host", []string{"none", "pkg", "name=htop"}, `winch run: the host pattern "none" matches no host in inventories/test.yaml`},
		{"a YAML error", []string{"web1", "file", "path=/x", "content=[a"}, `winch run: content=[a: YAML reads [ at the start as the start of a list; quote it: 'content="[a"'`},
		{"an alias", []string{"web1", "file", "path=/x", "content=*x"}, `winch run: content=*x: YAML reads * at the start as an alias; quote it: 'content="*x"'`},
		{"an alias", []string{"web1", "file", "path=/x", "content=*x"}, `; quote it: 'content="*x"'`},
		{"a reserved character", []string{"web1", "file", "path=/x", "content=@x"}, `; quote it: 'content="@x"'`},
		{"a bad hash", []string{"web1", "pkg", "name=htop", "--check", "xyz"}, "a plan hash has 16 hex characters"},
		{"--hosts", []string{"web1", "pkg", "name=htop", "--hosts", "web1"}, "winch run: unknown flag --hosts"},
		{"--set", []string{"web1", "pkg", "name=htop", "--set", "vars.x=1"}, "winch run: unknown flag --set"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := fakehost.New()
			r := winch(t, dir, h, false, "", append([]string{"run"}, tt.args...)...)
			if r.code != exitInvalid || !strings.Contains(r.err, tt.want) {
				t.Errorf("exit %d, stderr %q, want %q", r.code, r.err, tt.want)
			}
			if len(h.Connects) != 0 {
				t.Error("winch contacted a host")
			}
			_, fix, ok := strings.Cut(r.err, "; quote it: ")
			if !ok {
				return
			}
			fix, _, _ = strings.Cut(fix, "\n")
			out, err := exec.Command("sh", "-c", `printf '%s\000' `+fix).Output()
			if err != nil {
				t.Fatalf("sh -c %q: %v", fix, err)
			}
			words := strings.Split(strings.TrimSuffix(string(out), "\000"), "\000")
			if len(words) != 1 {
				t.Fatalf("the fix %s gives the words %q", fix, words)
			}
			args := slices.Clone(tt.args)
			args[len(args)-1] = words[0]
			r = winch(t, dir, h, false, "", append([]string{"run"}, args...)...)
			if r.code == exitInvalid {
				t.Errorf("the fix %s: stderr %q", fix, r.err)
			}
		})
	}
}

// spec: CLI/Prompts; Running a pipeline/Apply (--check)
func TestRunConfirm(t *testing.T) {
	dir := runProject(t)
	args := []string{"run", "web1", "file", "path=/etc/motd", "content=hi there", "--inventory", "test", "--user", "web1=deploy"}
	h := fakehost.New()
	r := winch(t, dir, h, false, "", args...)
	hash := planHash(t, r.out)
	want := "To apply, run: winch run web1 file path=/etc/motd 'content=hi there' --inventory test --user web1=deploy --check " + hash + "\n"
	if r.code != exitConfirm || !strings.HasSuffix(r.out, want) || h.Applies != 0 {
		t.Errorf("exit %d, applies %d, stdout %q, want suffix %q", r.code, h.Applies, r.out, want)
	}
	r = winch(t, dir, h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi there", "--check", "0badc0de0badc0de")
	if r.code != exitHash || h.Applies != 0 {
		t.Errorf("a stale hash: exit %d, applies %d", r.code, h.Applies)
	}
	r = winch(t, dir, h, false, "", append(args, "--check", hash)...)
	if c, _ := h.File("web1", "/etc/motd"); r.code != exitOK || c != "hi there" || h.Users["web1"] != "deploy" {
		t.Errorf("--check: exit %d, content %q, user %q, stderr %q", r.code, c, h.Users["web1"], r.err)
	}
	// spec: Remote execution/Sessions; CLI/JSON output (summary)
	h = fakehost.New()
	r = winch(t, dir, h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi", "--json")
	lines := jsonLines(t, r.out)
	command := "winch run web1 file path=/etc/motd content=hi --json --check " + lines[len(lines)-1]["hash"].(string)
	if r.code != exitConfirm || lines[len(lines)-1]["command"] != command {
		t.Errorf("--json: exit %d, summary %v", r.code, lines[len(lines)-1])
	}
	h = fakehost.New()
	r = winch(t, dir, h, true, "", "run", "web1", "file", "path=/etc/motd", "content=hi", "--batch", "--yes")
	if r.code != exitOK || !slices.Equal(h.Batch, []bool{true}) {
		t.Errorf("--batch: exit %d, batch %v", r.code, h.Batch)
	}
}

// spec: Modules/service and unit (restarted and reloaded in winch run)
func TestRunRestarted(t *testing.T) {
	dir := runProject(t)
	for _, action := range []string{"restart", "reload"} {
		h := fakehost.New()
		r := winch(t, dir, h, false, "", "run", "web1", "service", "name=nginx", action+"ed=true", "--yes")
		if r.code != exitOK || !slices.Equal(h.Log["web1"], []string{"nginx " + action, "access"}) {
			t.Errorf("%sed: exit %d, log %q, stderr %q", action, r.code, h.Log["web1"], r.err)
		}
	}
}

// spec: CLI/JSON output
func TestRunJSON(t *testing.T) {
	h := fakehost.New()
	r := winch(t, runProject(t), h, false, "", "run", "web1", "file", "path=/etc/motd", "content=hi", "--yes", "--json")
	var got []string
	for _, l := range jsonLines(t, r.out) {
		e := l["type"].(string)
		if a, ok := l["address"]; ok {
			e += " " + a.(string) + " " + l["stage"].(string)
		}
		got = append(got, e)
	}
	want := []string{"version", "planned web1:run#1 run", "host", "applied web1:run#1 run", "host", "summary"}
	if r.code != exitOK || !slices.Equal(got, want) {
		t.Errorf("exit %d, events %q, want %q", r.code, got, want)
	}
}

// spec: CLI (winch exec); CLI/Output; CLI/Exit codes
func TestExec(t *testing.T) {
	dir := runProject(t)
	tests := []struct {
		name    string
		results map[string]module.ExecResult
		down    string
		fail    string
		close   string
		want    string
		wantErr string
		code    int
	}{
		{name: "the same output shares a block",
			results: map[string]module.ExecResult{"web1": {Output: "same\n"}, "web2": {Output: "same\n"}},
			want:    "web1, web2 (2 hosts)\n  same\n\n"},
		{name: "other output, a non-zero exit",
			results: map[string]module.ExecResult{"web1": {Output: "a\nb"}, "web2": {Output: "a\nb", ExitCode: 3}},
			want:    "web1\n  a\n  b\n\nweb2\n  a\n  b\n  exit status 3\n\n", code: exitFailed},
		{name: "no output and a signal",
			results: map[string]module.ExecResult{"web1": {}, "web2": {ExitCode: 137, Signal: 9}},
			want:    "web1\n\nweb2\n  killed by signal 9\n\n", code: exitFailed},
		{name: "control characters",
			results: map[string]module.ExecResult{"web1": {Output: "a\x1b[31mb\tc\n"}, "web2": {Output: "a\x1b[31mb\tc\n"}},
			want:    "web1, web2 (2 hosts)\n  a?[31mb\tc\n\n"},
		{name: "an unreachable host",
			results: map[string]module.ExecResult{"web1": {Output: "up\n"}}, down: "web2",
			want: "web1\n  up\n\n", wantErr: "web2: ssh: connect to host", code: exitUnreachable},
		{name: "a failed host",
			results: map[string]module.ExecResult{"web1": {Output: "up\n"}}, fail: "web2",
			want: "web1\n  up\n\n", wantErr: "web2: the session ended without an error message\n", code: exitFailed},
		{name: "a failed close keeps the output",
			results: map[string]module.ExecResult{"web1": {Output: "up\n"}, "web2": {Output: "up\n"}}, close: "web2",
			want: "web1, web2 (2 hosts)\n  up\n\n", wantErr: "web2: the session ended without an error message (ssh: exit status 255)\n", code: exitFailed},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := fakehost.New()
			for host, res := range tt.results {
				h.SetExec(host, res)
			}
			if tt.down != "" {
				h.SetUnreachable(tt.down)
			}
			if tt.fail != "" {
				h.FailExec(tt.fail)
			}
			if tt.close != "" {
				h.FailClose(tt.close)
			}
			r := winch(t, dir, h, false, "", "exec", "all", "--", "echo", "same")
			if r.code != tt.code || r.out != tt.want || !strings.Contains(r.err, tt.wantErr) || tt.wantErr == "" && r.err != "" {
				t.Errorf("exit %d, stdout %q, stderr %q, want exit %d, stdout %q", r.code, r.out, r.err, tt.code, tt.want)
			}
			if !slices.Equal(h.Log["web1"], []string{"exec echo same"}) {
				t.Errorf("web1 ran %q", h.Log["web1"])
			}
			if h.Open != 0 {
				t.Errorf("%d sessions stay open", h.Open)
			}
		})
	}
}

// spec: CLI/JSON output (exec)
func TestExecJSON(t *testing.T) {
	h := fakehost.New()
	h.SetExec("web1", module.ExecResult{Output: "up\n"})
	h.SetExec("web2", module.ExecResult{Output: "x\n", ExitCode: 137, Signal: 9})
	r := winch(t, runProject(t), h, false, "", "exec", "all", "--json", "--", "uptime")
	lines := jsonLines(t, r.out)
	if r.code != exitFailed || len(lines) != 4 {
		t.Fatalf("exit %d, stdout %q", r.code, r.out)
	}
	for i, want := range []map[string]any{
		{"type": "version"},
		{"type": "exec", "host": "web1", "output": "up\n", "exit_code": 0.0},
		{"type": "exec", "host": "web2", "output": "x\n", "exit_code": 137.0},
		{"type": "summary", "exit_code": 1.0},
	} {
		for k, v := range want {
			if lines[i][k] != v {
				t.Errorf("line %d: %s = %v, want %v", i+1, k, lines[i][k], v)
			}
		}
	}
	h = fakehost.New()
	h.SetUnreachable("web2")
	r = winch(t, runProject(t), h, false, "", "exec", "all", "--json", "--", "uptime")
	lines = jsonLines(t, r.out)
	if r.code != exitUnreachable || len(lines) != 4 || lines[2]["type"] != "host" || lines[2]["phase"] != "exec" || lines[2]["status"] != "unreachable" || r.err != "" {
		t.Errorf("unreachable: exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
}

// spec: CLI (winch exec runs no step)
func TestExecVarWithoutValue(t *testing.T) {
	dir := writeProject(t, strings.Replace(motd, `"hello\n"`, "!expr vars.release", 1))
	h := fakehost.New()
	h.SetExec("web1", module.ExecResult{Output: "up\n"})
	r := winch(t, dir, h, false, "", "exec", "web1", "--", "uptime")
	if r.code != exitOK || r.out != "up\n" || r.err != "" {
		t.Errorf("exec: exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
	r = winch(t, dir, fakehost.New(), false, "", "plan", "site")
	if r.code != exitInvalid || !strings.Contains(r.err, `pipelines/site.yaml:7:20: vars.release has no value: set it in the inventory, or give it a default`) {
		t.Errorf("plan: exit %d, stderr %q", r.code, r.err)
	}

	identity, id := newIdentity(t)
	dir = secretProject(t, id)
	setPassword(t, dir, encrypt(t, dir, "hunter2"))
	pipeline := strings.Replace(secretPipeline, "| chpasswd", "{{ vars.release }} | chpasswd", 1)
	if err := os.WriteFile(filepath.Join(dir, "pipelines/site.yaml"), []byte(pipeline), 0o644); err != nil {
		t.Fatal(err)
	}
	h = fakehost.New()
	h.SetExec("web1", module.ExecResult{Output: "pw=hunter2\n"})
	r = winchWith(t, dir, "", identity, "", h, false, "", "exec", "web1", "--", "cat", "/etc/pw")
	if r.code != exitOK || r.out != "pw=(secret)\n" {
		t.Errorf("exec with a secret: exit %d, stdout %q, stderr %q", r.code, r.out, r.err)
	}
}

// spec: Variables (a variable without a value)
func TestVarOfOtherPipeline(t *testing.T) {
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n",
		"pipelines/site.yaml":   strings.Replace(motd, `"hello\n"`, "!expr vars.release", 1),
		"pipelines/db.yaml":     motd,
	})
	r := winch(t, dir, fakehost.New(), false, "", "run", "web1", "pkg", "name=htop", "--yes")
	if r.code != exitOK || r.err != "" {
		t.Errorf("run: exit %d, stderr %q", r.code, r.err)
	}
	r = winch(t, dir, fakehost.New(), false, "", "plan", "db")
	if r.code != exitOK || r.err != "" {
		t.Errorf("plan db: exit %d, stderr %q", r.code, r.err)
	}
	for _, args := range [][]string{{"plan", "site"}, {"validate"}} {
		r = winch(t, dir, fakehost.New(), false, "", args...)
		if r.code != exitInvalid || !strings.Contains(r.err, `pipelines/site.yaml:7:20: vars.release has no value: set it in the inventory, or give it a default`) {
			t.Errorf("%s: exit %d, stderr %q", args[0], r.code, r.err)
		}
	}
}

// spec: CLI (winch exec)
func TestExecArgs(t *testing.T) {
	dir := runProject(t)
	usage := "winch exec: put the command after --, such as winch exec all -- uptime"
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"no --", []string{"all", "uptime"}, usage},
		{"nothing after --", []string{"all", "--"}, usage},
		{"no pattern", []string{"--", "uptime"}, "winch exec: needs one host pattern before --"},
		{"two patterns", []string{"web1", "web2", "--", "uptime"}, "winch exec: needs one host pattern before --"},
		{"--yes", []string{"all", "--yes", "--", "uptime"}, "winch exec: unknown flag --yes"},
		{"no host", []string{"none", "--", "uptime"}, `winch exec: the host pattern "none" matches no host in inventories/test.yaml`},
		{"--timeout 0", []string{"all", "--timeout", "0", "--", "uptime"}, "winch exec: --timeout: 0 is below 1 second"},
		{"--timeout 1.5", []string{"all", "--timeout=1.5", "--", "uptime"}, "winch exec: --timeout: 1.5 is not whole seconds"},
		{"an empty --timeout", []string{"all", "--timeout=", "--", "uptime"}, "winch exec: --timeout is empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := fakehost.New()
			r := winch(t, dir, h, false, "", append([]string{"exec"}, tt.args...)...)
			if r.code != exitInvalid || !strings.Contains(r.err, tt.want) || len(h.Connects) != 0 {
				t.Errorf("exit %d, stderr %q, want %q", r.code, r.err, tt.want)
			}
		})
	}
	h := fakehost.New()
	r := winch(t, dir, h, true, "", "exec", "--batch", "web1", "--", "ls", "-la", "--json")
	if r.code != exitOK || !slices.Equal(h.Log["web1"], []string{"exec ls -la --json"}) || !slices.Equal(h.Batch, []bool{true}) {
		t.Errorf("exit %d, log %q, batch %v, stderr %q", r.code, h.Log["web1"], h.Batch, r.err)
	}
	h = fakehost.New()
	r = winch(t, dir, h, false, "", "exec", "web1", "--timeout", "3600", "--", "pg_dump", "app")
	if r.code != exitOK || !slices.Equal(h.Log["web1"], []string{"exec pg_dump app (timeout 3600s)"}) {
		t.Errorf("exit %d, log %q, stderr %q", r.code, h.Log["web1"], r.err)
	}
}

// spec: CLI/JSON output (diagnostic)
func TestRunJSONDiagnostic(t *testing.T) {
	r := winch(t, runProject(t), fakehost.New(), false, "", "run", "web1", "pkg", "nam=htop", "--json")
	lines := jsonLines(t, r.out)
	d := lines[1]
	if r.code != exitInvalid || d["type"] != "diagnostic" || d["file"] != nil || d["line"] != nil ||
		d["message"] != `nam=htop: unknown key "nam"; did you mean "name"?` {
		t.Errorf("exit %d, diagnostic %v", r.code, d)
	}
}

// spec: Variables/Secrets in output (winch exec)
func TestExecSecret(t *testing.T) {
	identity, id := newIdentity(t)
	dir := secretProject(t, id)
	setPassword(t, dir, encrypt(t, dir, "hunter2"))
	for _, json := range []bool{false, true} {
		h := fakehost.New()
		h.SetExec("web1", module.ExecResult{Output: "pw=hunter2\n"})
		args := []string{"exec", "web1", "--", "cat", "/etc/pw"}
		if json {
			args = []string{"exec", "web1", "--json", "--", "cat", "/etc/pw"}
		}
		r := winchWith(t, dir, "", identity, "", h, false, "", args...)
		if r.code != exitOK || strings.Contains(r.out, "hunter2") || !strings.Contains(r.out, "pw=(secret)") {
			t.Errorf("json %v: exit %d, stdout %q, stderr %q", json, r.code, r.out, r.err)
		}
	}
	setPassword(t, dir, encrypt(t, dir, "first-line\nsecond-line\n"))
	// The base64 of the exact value, with its last newline.
	h := fakehost.New()
	h.SetExec("web1", module.ExecResult{Output: "key=Zmlyc3QtbGluZQpzZWNvbmQtbGluZQo=\n"})
	for _, json := range []bool{false, true} {
		args := []string{"exec", "web1", "--", "base64", "/etc/pw"}
		if json {
			args = []string{"exec", "web1", "--json", "--", "base64", "/etc/pw"}
		}
		r := winchWith(t, dir, "", identity, "", h, false, "", args...)
		if r.code != exitOK || !strings.Contains(r.out, "key=(secret)=") {
			t.Errorf("base64, json %v: exit %d, stdout %q, stderr %q", json, r.code, r.out, r.err)
		}
	}
	r := winch(t, dir, fakehost.New(), false, "", "exec", "web1", "--", "uptime")
	if r.code != exitInvalid || !strings.Contains(r.err, "no age key") {
		t.Errorf("without an identity: exit %d, stderr %q", r.code, r.err)
	}
}

// spec: Running a pipeline/Lockout protection (the plan warns when sshd loads
// a changed config without confirm_access)
func TestPlanSSHDWarning(t *testing.T) {
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n",
		"pipelines/site.yaml": `stages:
  - name: base
    hosts: all
    steps:
      - file:
          path: /etc/ssh/sshd_config
          content: "UsePAM no\n"
        then: systemctl restart ssh
`,
	})
	const warning = "sshd loads a changed config without an access check; reload it in a service handler with confirm_access: true"
	r := winch(t, dir, fakehost.New(), false, "", "plan", "site")
	if want := "pipelines/site.yaml:5:9: warning: " + warning + "\n"; r.code != exitOK || !strings.Contains(r.err, want) {
		t.Errorf("exit %d, stderr %q, want %q", r.code, r.err, want)
	}
	r = winch(t, dir, fakehost.New(), false, "", "plan", "site", "--json")
	if !slices.ContainsFunc(jsonLines(t, r.out), func(l map[string]any) bool {
		return l["type"] == "diagnostic" && l["message"] == warning && l["line"] == 5.0
	}) {
		t.Errorf("no diagnostic in %q", r.out)
	}
}

// spec: CLI/Messages ("A line has one prefix")
func TestRunArgWarning(t *testing.T) {
	r := winch(t, runProject(t), fakehost.New(), false, "", "run", "web1", "dir", "path=/x", `mode="0644"`)
	want := `winch run: mode="0644": warning: mode: owner, group, and others can read the directory but not enter it; use "0755"` + "\n"
	if !strings.Contains(r.err, want) {
		t.Errorf("stderr %q, want %q", r.err, want)
	}
}

// winchExec runs winch exec with the stdin in.
func winchExec(t *testing.T, dir, identity string, h *fakehost.Hosts, in io.Reader, env Env, args ...string) result {
	t.Helper()
	var out, errOut bytes.Buffer
	env.Dir, env.In, env.Out, env.Err = dir, in, &out, &errOut
	env.Connect, env.AgeKey, env.Filter, env.Now = h.ConnectorFor, identity, secret.NewFilter(), fixedNow
	done := make(chan int, 1)
	go func() { done <- Main(context.Background(), append([]string{"exec"}, args...), env) }()
	select {
	case code := <-done:
		return result{code, out.String(), errOut.String()}
	case <-time.After(10 * time.Second):
		t.Fatal("winch exec did not end")
		return result{}
	}
}

// spec: CLI (winch exec on one host)
func TestExecOneHost(t *testing.T) {
	dir := runProject(t)
	long := "a\xff\x1b[31mb\r\n\x00" + strings.Repeat("x", 1<<20) + "\nend"
	tests := []struct {
		name    string
		res     module.ExecResult
		stderr  string
		env     Env
		down    bool
		want    string
		wantErr string
		code    int
	}{
		{name: "the bytes of the command, more than 1 MiB", res: module.ExecResult{Output: long}, want: long},
		{name: "no output"},
		{name: "stderr goes to stderr", res: module.ExecResult{Output: "data\n"}, stderr: "warn\xff\n", want: "data\n", wantErr: "warn\xff\n"},
		{name: "a non-zero exit", res: module.ExecResult{Output: "a\nb", ExitCode: 3}, want: "a\nb", wantErr: "exit status 3\n", code: exitFailed},
		{name: "a signal", res: module.ExecResult{ExitCode: 137, Signal: 9}, wantErr: "killed by signal 9\n", code: exitFailed},
		{name: "a control character on a terminal", res: module.ExecResult{Output: "a\x1b[31mb\tc\xff\r\nd\n"}, stderr: "\x07e\n",
			env: Env{OutTerminal: true, ErrTerminal: true}, want: "a?[31mb\tc\xff\nd\n", wantErr: "?e\n"},
		{name: "stderr is a terminal, stdout is not", res: module.ExecResult{Output: "a\x1b[31mb\n"}, stderr: "\x07e\n",
			env: Env{ErrTerminal: true}, want: "a\x1b[31mb\n", wantErr: "?e\n"},
		{name: "an unreachable host", down: true, wantErr: "web1: ssh: connect to host", code: exitUnreachable},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := fakehost.New()
			h.ExecPart = protocol.StdinPart
			h.SetExec("web1", tt.res)
			h.SetExecStderr("web1", tt.stderr)
			if tt.down {
				h.SetUnreachable("web1")
			}
			r := winchExec(t, dir, "", h, strings.NewReader(""), tt.env, "web1", "--", "cat", "/srv/f")
			if tt.down {
				// The rest of the line is the text of ssh.
				r.err = r.err[:min(len(r.err), len(tt.wantErr))]
			}
			if r.code != tt.code || r.out != tt.want || r.err != tt.wantErr {
				t.Errorf("exit %d, stdout %.80q (%d bytes), stderr %q, want exit %d, stdout %.80q (%d bytes), stderr %q",
					r.code, r.out, len(r.out), r.err, tt.code, tt.want, len(tt.want), tt.wantErr)
			}
			if h.Open != 0 {
				t.Errorf("%d sessions stay open", h.Open)
			}
		})
	}
}

// spec: CLI (winch exec on one host); Variables/Secrets in output
func TestExecOneHostSecret(t *testing.T) {
	identity, id := newIdentity(t)
	dir := secretProject(t, id)
	setPassword(t, dir, encrypt(t, dir, "hunter2"))
	for _, part := range []int{0, 1, 3, 5} {
		h := fakehost.New()
		h.ExecPart = part
		h.SetExec("web1", module.ExecResult{Output: "pw=hunter2\nhunter2 hunter2"})
		h.SetExecStderr("web1", "bad password hunter2\n")
		r := winchExec(t, dir, identity, h, strings.NewReader(""), Env{}, "web1", "--", "cat", "/etc/pw")
		if r.code != exitOK || r.out != "pw=(secret)\n(secret) (secret)" || r.err != "bad password (secret)\n" {
			t.Errorf("parts of %d bytes: exit %d, stdout %q, stderr %q", part, r.code, r.out, r.err)
		}
	}
}

// spec: CLI (winch exec, stdin)
func TestExecStdin(t *testing.T) {
	dir := runProject(t)
	in := "select 1;\n\xff\x00" + strings.Repeat("0123456789abcdef", 10<<10)
	read := fmt.Sprintf("exec psql (stdin %q)", in)
	for _, tt := range []struct {
		name string
		args []string
		down string
		want map[string]string
	}{
		{name: "one host", args: []string{"web1", "--", "psql"}, want: map[string]string{"web1": read}},
		{name: "two hosts", args: []string{"all", "--", "psql"}, want: map[string]string{"web1": read, "web2": read}},
		{name: "--json", args: []string{"web1", "--json", "--", "psql"}, want: map[string]string{"web1": read}},
		{name: "one of two hosts is unreachable", args: []string{"all", "--", "psql"}, down: "web1", want: map[string]string{"web2": read}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			h := fakehost.New()
			h.ExecReads = true
			if tt.down != "" {
				h.SetUnreachable(tt.down)
			}
			r := winchExec(t, dir, "", h, strings.NewReader(in), Env{}, tt.args...)
			for _, host := range []string{"web1", "web2"} {
				if got := strings.Join(h.Log[host], "\n"); got != tt.want[host] {
					t.Errorf("%s ran %.80q (%d bytes), want %.80q (%d bytes); exit %d, stderr %q", host, got, len(got), tt.want[host], len(tt.want[host]), r.code, r.err)
				}
			}
		})
	}
}

// spec: CLI (winch exec, stdin)
func TestPassStdin(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); w.Close() })
	file, err := os.Create(filepath.Join(t.TempDir(), "in.sql"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { file.Close() })
	for _, tt := range []struct {
		name string
		f    *os.File
		want bool
	}{
		{"a pipe", r, true},
		{"a regular file", file, true},
		{"/dev/null", devNull(t), false},
		{"a socket", socket(t), false},
	} {
		if got := passStdin(tt.f); got != tt.want {
			t.Errorf("%s: passStdin = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// spec: CLI (winch exec, stdin)
func TestExecStdinNotPassed(t *testing.T) {
	dir := runProject(t)
	_, terminal := vmtest.OpenPTY(t)
	for _, tt := range []struct {
		name string
		in   *os.File
	}{
		{"a terminal", terminal},
		{"/dev/null", devNull(t)},
		{"a socket", socket(t)},
	} {
		h := fakehost.New()
		h.ExecReads = true
		r := winchExec(t, dir, "", h, tt.in, Env{}, "web1", "--", "psql")
		if want := []string{"exec psql (no stdin)"}; r.code != exitOK || !slices.Equal(h.Log["web1"], want) {
			t.Errorf("%s: exit %d, web1 ran %q, want %q; stderr %q", tt.name, r.code, h.Log["web1"], want, r.err)
		}
	}
}

func devNull(t *testing.T) *os.File {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return f
}

// socket returns one end of a socket pair whose other end stays open.
func socket(t *testing.T) *os.File {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		t.Fatal(err)
	}
	syscall.CloseOnExec(fds[0])
	syscall.CloseOnExec(fds[1])
	a, b := os.NewFile(uintptr(fds[0]), "a"), os.NewFile(uintptr(fds[1]), "b")
	t.Cleanup(func() { a.Close(); b.Close() })
	return a
}

// spec: CLI (winch exec, stdin)
func TestExecStdinNeverEnds(t *testing.T) {
	dir := runProject(t)
	for _, args := range [][]string{{"web1", "--", "uptime"}, {"all", "--", "uptime"}, {"all", "--json", "--", "uptime"}} {
		in, w := io.Pipe()
		t.Cleanup(func() { w.Close() })
		go w.Write([]byte(strings.Repeat("x", 1<<20))) //nolint:errcheck // nothing reads all of it
		h := fakehost.New()
		h.SetExec("web1", module.ExecResult{Output: "up\n"})
		r := winchExec(t, dir, "", h, in, Env{}, args...)
		if r.code != exitOK || !strings.Contains(r.out, "up") || h.Open != 0 {
			t.Errorf("winch exec %s: exit %d, stdout %q, stderr %q, %d sessions open", strings.Join(args, " "), r.code, r.out, r.err, h.Open)
		}
	}
}

// spec: CLI (winch exec)
func TestDocExecForms(t *testing.T) {
	forms := []string{
		"winch exec web1 -- cat /etc/ssl/ca.crt > ca.crt",
		"winch exec db1 -- psql < fix.sql",
		"winch exec db1 -- pg_dump app | gzip > app.sql.gz",
		"Your shell handles <, >, and |, so the files are on the machine that runs winch.",
		"When stdin is a pipe or a regular file, the command on each host reads it.",
		"For any other stdin, such as a terminal, /dev/null, or a socket, the command reads /dev/null.",
	}
	for _, args := range [][]string{{"exec", "--help"}, {"doc", "remote"}} {
		r := winch(t, t.TempDir(), fakehost.New(), false, "", args...)
		out := strings.Join(strings.Fields(r.out), " ")
		for _, want := range forms {
			if !strings.Contains(out, want) {
				t.Errorf("winch %s lacks %q:\n%s", strings.Join(args, " "), want, r.out)
			}
		}
	}
}
