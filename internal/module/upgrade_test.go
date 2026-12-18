package module

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// spec: Modules/upgrade
func TestUpgradeValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"safe", "mode: safe\n", ""},
		{"full", "mode: full\n", ""},
		{"no mode", "{}\n", `t.yaml:1:1: an upgrade step needs mode`},
		{"other mode", "mode: dist\n", `t.yaml:1:7: mode: must be safe or full, not "dist"`},
		{"unknown key", "mode: safe\nautoremove: true\n", `t.yaml:2:1: unknown key "autoremove"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Upgrade{}, tt.yaml, tt.want) })
	}
}

// spec: Modules/upgrade
func TestParseUpgrade(t *testing.T) {
	out := `NOTE: This is only a simulation!
Reading package lists...
The following packages will be REMOVED:
  winch-up-old
Remv winch-up-old [1]
Inst winch-up [1] (2 localhost [all])
Inst winch-up-new (1 localhost [all])
Inst libc6 [2.41-12] (2.41-12+deb13u1 Debian:13.2/stable [arm64]) []
Conf winch-up-new (1 localhost [all])
Conf winch-up (2 localhost [all])
`
	want := []string{"remove winch-up-old", "upgrade winch-up 1 → 2", "install winch-up-new 1", "upgrade libc6 2.41-12 → 2.41-12+deb13u1"}
	if got := parseUpgrade(out); !slices.Equal(got, want) {
		t.Errorf("parseUpgrade =\n%q\nwant\n%q", got, want)
	}
	if got := parseUpgrade("Reading package lists...\n0 upgraded, 0 newly installed, 0 to remove and 1 not upgraded.\n"); got != nil {
		t.Errorf("parseUpgrade of no change = %q, want nil", got)
	}
}

// spec: Modules; CLI (winch exec)
func TestExecCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		want    ExecResult
	}{
		{"an earlier failure does not stop exec", "false\ntrue", ExecResult{}},
		{"output and exit code", "echo a; echo b >&2; exit 3", ExecResult{Output: "a\nb\n", ExitCode: 3}},
		{"runs in / with stdin from /dev/null", "pwd; cat", ExecResult{Output: "/\n"}},
		{"a signal", "echo x; kill -9 $$", ExecResult{Output: "x\n", ExitCode: 137, Signal: 9}},
		{"a background child keeps the output open", "sleep 15 & echo done", ExecResult{Output: "done\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := execLimit(t.Context(), tt.command, commandLimit, time.Second, nil, nil, nil)
			if err != nil || got != tt.want {
				t.Errorf("exec = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

// spec: CLI (winch exec)
func TestExecNoColor(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	got, err := execLimit(t.Context(), "echo $NO_COLOR", commandLimit, time.Second, nil, nil, nil)
	if err != nil || got.Output != "1\n" {
		t.Errorf("exec = %+v, %v, want NO_COLOR=1", got, err)
	}
}

// spec: CLI (winch exec)
func TestExecLongOutput(t *testing.T) {
	t.Parallel()
	const cut = "(output cut to the last 1 MiB)\n"
	xs := func(n int) string { return "head -c " + strconv.Itoa(n) + " /dev/zero | tr '\\0' x" }
	tests := []struct {
		name    string
		command string
		want    string
	}{
		{"1 MiB", xs(1<<20-1) + "; echo", strings.Repeat("x", 1<<20-1) + "\n"},
		{"one byte more", "echo; " + xs(1<<20-1) + "; echo", cut + strings.Repeat("x", 1<<20-1) + "\n"},
		{"the cut drops the rest of its line", "echo first; " + xs(1<<20+100) + "; echo; echo last", cut + "last\n"},
		{"a last line longer than 1 MiB", xs(1<<20 + 100), cut},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := execLimit(t.Context(), tt.command, commandLimit, time.Second, nil, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if got.Output != tt.want {
				t.Errorf("output = %.80q ... (%d bytes), want %.80q ... (%d bytes)", got.Output, len(got.Output), tt.want, len(tt.want))
			}
		})
	}
}

// cancelWhenReady cancels the returned context when the command has created
// the file ready.
func cancelWhenReady(t *testing.T, ready string) context.Context {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	done := make(chan bool, 1)
	t.Cleanup(func() {
		cancel()
		if !<-done {
			t.Error("exec did not become ready")
		}
	})
	go func() {
		seen := false
		defer func() {
			cancel()
			done <- seen
		}()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		for {
			if _, err := os.Stat(ready); err == nil {
				seen = true
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return ctx
}

// spec: CLI (winch exec)
func TestExecInterrupt(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		command string
		delay   time.Duration
		want    ExecResult
	}{
		// Keep execution in the ready shell so SIGINT cannot race a child startup.
		{"SIGINT", ": > $R; while :; do :; done", 5 * time.Second, ExecResult{ExitCode: 130, Signal: 2}},
		{"SIGKILL when SIGINT is ignored", "trap '' INT; : > $R; exec sleep 30", 100 * time.Millisecond, ExecResult{ExitCode: 137, Signal: 9}},
		{"an exit 0 on SIGINT", "trap 'echo bye; exit 0' INT; : > $R; while :; do :; done", 5 * time.Second, ExecResult{Output: "bye\n"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ready := filepath.Join(t.TempDir(), "ready")
			got, err := execLimit(cancelWhenReady(t, ready), "R="+ready+"; "+tt.command, commandLimit, tt.delay, nil, nil, nil)
			if err != nil || got != tt.want {
				t.Errorf("exec = %+v, %v, want %+v", got, err, tt.want)
			}
		})
	}
}

// spec: Modules (time limit)
func TestExecTimeLimitSendsSIGTERM(t *testing.T) {
	t.Parallel()
	_, err := execLimit(t.Context(), "trap 'echo term; exit 1' TERM; sleep 30 & wait", time.Second, time.Second, nil, nil, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "stopped after 1s; set --timeout for a longer limit: term") {
		t.Errorf("error = %v, want SIGTERM at the time limit", err)
	}
}

// spec: Modules (time limit)
func TestExecTimeLimit(t *testing.T) {
	t.Parallel()
	_, err := execLimit(t.Context(), "echo started; sleep 30", time.Second, time.Second, nil, nil, nil)
	if err == nil || !strings.HasSuffix(err.Error(), "stopped after 1s; set --timeout for a longer limit: started") {
		t.Errorf("error = %v, want the time limit with the output", err)
	}
}

// spec: Running a pipeline/Lockout protection (an upgrade whose simulation
// upgrades openssh-server loads sshd)
func TestUpgradesSSHServer(t *testing.T) {
	for _, tt := range []struct {
		name, out string
		want      bool
	}{
		{"upgrade", "Inst openssh-server [1:10.0p1-7] (1:10.0p1-8 Debian:13 [arm64])\n", true},
		{"install", "Inst openssh-server (1:10.0p1-8 Debian:13 [arm64])\n", false},
		{"removal", "Remv openssh-server [1:10.0p1-7]\n", false},
		{"another package", "Inst openssh-sftp-server [1:10.0p1-7] (1:10.0p1-8 Debian:13 [arm64])\n", false},
		{"nothing", "0 upgraded, 0 newly installed, 0 to remove and 0 not upgraded.\n", false},
	} {
		if got := UpgradesSSHServer(parseUpgrade(tt.out)); got != tt.want {
			t.Errorf("%s: UpgradesSSHServer = %t, want %t", tt.name, got, tt.want)
		}
	}
}

// spec: Modules/pkg (the first refresh of winch's index)
func TestCopyLists(t *testing.T) {
	from, to := t.TempDir(), filepath.Join(t.TempDir(), "lists")
	old := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, name := range []string{"deb.debian.org_debian_dists_trixie_InRelease", "deb.debian.org_debian_dists_trixie_main_binary-arm64_Packages.lz4", "lock"} {
		p := filepath.Join(from, name)
		if err := os.WriteFile(p, []byte(name), 0o640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Join(from, "partial"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(from, "partial", "half"), []byte("half"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/srv/repo/Packages", filepath.Join(from, "_srv_repo_._Packages")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(to, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyLists(t.Context(), from, to); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(to)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(to, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, fmt.Sprintf("%s %s %q", e.Name(), info.ModTime().UTC().Format(time.DateTime), data))
	}
	want := []string{
		`deb.debian.org_debian_dists_trixie_InRelease 2026-01-02 03:04:05 "deb.debian.org_debian_dists_trixie_InRelease"`,
		`deb.debian.org_debian_dists_trixie_main_binary-arm64_Packages.lz4 2026-01-02 03:04:05 "deb.debian.org_debian_dists_trixie_main_binary-arm64_Packages.lz4"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("copied lists:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// spec: Modules/pkg (the first refresh of winch's index)
func TestSeedIndex(t *testing.T) {
	write := func(t *testing.T, name string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(filepath.Base(name)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// names are the entries of dir, and of its directories.
	names := func(t *testing.T, dir string) string {
		t.Helper()
		var out []string
		err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
			if p != dir && err == nil {
				out = append(out, strings.TrimPrefix(p, dir+"/"))
			}
			return err
		})
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return strings.Join(out, " ")
	}
	tests := []struct {
		name string
		// setup fills apt's index from and winch's index to.
		setup    func(t *testing.T, from, to string)
		ctx      func(t *testing.T) context.Context
		wantErr  bool
		wantFrom string
		wantTo   string
	}{
		{
			name: "an index that does not exist",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "lock"))
				write(t, filepath.Join(from, "a_Packages"))
			},
			wantFrom: "a_Packages lock",
			wantTo:   "lists lists/a_Packages",
		},
		{
			name: "an index with only a lock and directories, and a copy that an earlier run left",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "lock"))
				write(t, filepath.Join(from, "a_Packages"))
				write(t, filepath.Join(to, "lock"))
				write(t, filepath.Join(to, "partial", "half"))
				write(t, to+".new/a_Packages")
				write(t, to+".new/old_Packages")
			},
			wantFrom: "a_Packages lock",
			wantTo:   "lists lists/a_Packages",
		},
		{
			name: "an index with a list",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "lock"))
				write(t, filepath.Join(from, "a_Packages"))
				write(t, filepath.Join(to, "b_Packages"))
			},
			wantFrom: "a_Packages lock",
			wantTo:   "lists lists/b_Packages",
		},
		{
			name: "an index with only a linked list",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "lock"))
				write(t, filepath.Join(from, "a_Packages"))
				if err := os.MkdirAll(to, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink("/srv/repo/Packages", filepath.Join(to, "_srv_repo_._Packages")); err != nil {
					t.Fatal(err)
				}
			},
			wantFrom: "a_Packages lock",
			wantTo:   "lists lists/_srv_repo_._Packages",
		},
		{
			name: "apt has no lock file",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "a_Packages"))
			},
			wantFrom: "a_Packages",
		},
		{
			name: "a copy that fails",
			setup: func(t *testing.T, from, to string) {
				write(t, filepath.Join(from, "lock"))
				write(t, filepath.Join(from, "a_Packages"))
			},
			ctx: func(t *testing.T) context.Context {
				ctx, cancel := context.WithCancel(t.Context())
				cancel()
				return ctx
			},
			wantErr:  true,
			wantFrom: "a_Packages lock",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			from, to := filepath.Join(dir, "apt"), filepath.Join(dir, "winch", "lists")
			tt.setup(t, from, to)
			ctx := t.Context()
			if tt.ctx != nil {
				ctx = tt.ctx(t)
			}
			if err := seedIndex(ctx, from, to, func(string) {}); (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, want an error: %v", err, tt.wantErr)
			}
			if got := names(t, from); got != tt.wantFrom {
				t.Errorf("apt's index = %q, want %q", got, tt.wantFrom)
			}
			if got := names(t, filepath.Dir(to)); got != tt.wantTo {
				t.Errorf("winch's directory = %q, want %q", got, tt.wantTo)
			}
		})
	}
}

// spec: CLI/Output (progress of a refresh)
func TestRefreshProgress(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "apt-get"), []byte("#!/bin/sh\nexec sleep 6\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	var said []string
	if err := aptUpdate(t.Context(), func(text string) { said = append(said, text) }); err != nil {
		t.Fatal(err)
	}
	if want := []string{"package index refresh: still running (5s)"}; !slices.Equal(said, want) {
		t.Errorf("progress = %q, want %q", said, want)
	}
}

// spec: CLI/Output (progress of a refresh)
func TestSayAfter(t *testing.T) {
	t.Run("a slow call", func(t *testing.T) {
		said := make(chan string, 1)
		stop := sayAfter(time.Millisecond, "package index refresh: still running (5s)", func(text string) { said <- text })
		defer stop()
		select {
		case got := <-said:
			if got != "package index refresh: still running (5s)" {
				t.Errorf("progress = %q", got)
			}
		case <-time.After(5 * time.Second):
			t.Error("no progress line")
		}
	})
	t.Run("stop waits for a progress line that started", func(t *testing.T) {
		started, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
		stop := sayAfter(time.Millisecond, "slow", func(string) {
			close(started)
			<-release
		})
		<-started
		go func() {
			stop()
			close(stopped)
		}()
		select {
		case <-stopped:
			t.Error("stop returned while progress ran")
		case <-time.After(50 * time.Millisecond):
		}
		close(release)
		<-stopped
	})
	t.Run("a fast call", func(t *testing.T) {
		var said []string
		stop := sayAfter(time.Hour, "late", func(text string) { said = append(said, text) })
		stop()
		if len(said) > 0 {
			t.Errorf("progress = %q, want none", said)
		}
	})
}

// spec: CLI (winch exec on one host; stdin)
func TestExecStreamAndStdin(t *testing.T) {
	t.Parallel()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	if _, err := w.WriteString("in\xff\n"); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	began := time.Now()
	// The command ends while its stdin stays open.
	got, err := execLimit(t.Context(), "head -n 1; head -c 2097152 /dev/zero; echo warn >&2; exit 2", commandLimit, 10*time.Second, r, &stdout, &stderr)
	want := append([]byte("in\xff\n"), make([]byte, 2<<20)...)
	if err != nil || got != (ExecResult{ExitCode: 2}) || !bytes.Equal(stdout.Bytes(), want) || stderr.String() != "warn\n" {
		t.Errorf("exec = %+v, %v, stdout %.20q (%d bytes), stderr %q", got, err, stdout.Bytes(), stdout.Len(), stderr.String())
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("exec took %s", took)
	}
}
