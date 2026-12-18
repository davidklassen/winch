package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/vmtest"
)

// spec: Modules/file, dir, link (dir with source)
func TestDirSource(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "dirsource")
	vm.MustRun(t, `mkdir -p /opt/app/conf.d /opt/app/cache /opt/app/old/deep &&
touch /opt/app/stray /opt/app/conf.d/stray.conf /opt/app/conf.d/keep.db /opt/app/conf.d/host.tmp /opt/app/cache/data /opt/app/old/deep/f`)
	dir := vmtest.WriteProject(t, map[string]string{
		"infra/winch.yaml":            "name: dirsource\ninventory: test\n",
		"infra/inventories/test.yaml": "hosts:\n  dirsource: {}\n",
		"infra/pipelines/site.yaml": `stages:
  - name: app
    hosts: all
    steps:
      - dir:
          path: /opt/app
          source: ../../app
          owner: admin
          mode: "0750"
          purge: true
          keep: ["*.db"]
          exclude: [cache, "*.tmp"]
`,
		"app/app.conf":        "name = app\n",
		"app/bin/run":         "#!/bin/sh\necho run\n",
		"app/conf.d/a.conf":   "a = 1\n",
		"app/conf.d/b.conf":   "b = 1\n",
		"app/conf.d/skip.tmp": "skip\n",
		"app/cache/x":         "x\n",
	})
	if err := os.Chmod(filepath.Join(dir, "app", "bin", "run"), 0o755); err != nil {
		t.Fatal(err)
	}
	infra := filepath.Join(dir, "infra")
	state := `cd /opt/app && find . | sort | while read -r f; do stat -c '%n %F %U %G %a' "$f"; done`
	t.Run("apply deploys the directory and purges at each depth", func(t *testing.T) {
		r := lab.Winch(t, infra, "plan", "site")
		for _, want := range []string{
			"    ~ dir /opt/app\n        owner root → admin\n        mode 0755 → 0750\n        remove directory /opt/app/old: 1 file, 1 directory\n        remove file /opt/app/stray\n",
			"    + file /opt/app/app.conf\n        owner admin, group root, mode 0644\n        @@ -0,0 +1,1 @@\n        +name = app\n",
			"    + dir /opt/app/bin\n        owner admin, group root, mode 0750\n",
			"    + file /opt/app/bin/run\n        owner admin, group root, mode 0755\n",
			"    ~ dir /opt/app/conf.d\n        owner root → admin\n        mode 0755 → 0750\n        remove file /opt/app/conf.d/stray.conf\n",
		} {
			if r.Code != 0 || !strings.Contains(r.Stdout, want) {
				t.Fatalf("plan: exit %d, stdout %q, stderr %q, want %q", r.Code, r.Stdout, r.Stderr, want)
			}
		}
		r = lab.Winch(t, infra, "apply", "site", "--yes")
		if r.Code != 0 {
			t.Fatalf("apply: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
		want := `. directory admin root 750
./app.conf regular file admin root 644
./bin directory admin root 750
./bin/run regular file admin root 755
./cache directory root root 755
./cache/data regular empty file root root 644
./conf.d directory admin root 750
./conf.d/a.conf regular file admin root 644
./conf.d/b.conf regular file admin root 644
./conf.d/host.tmp regular empty file root root 644
./conf.d/keep.db regular empty file root root 644
`
		if got := vm.MustRun(t, state); got != want {
			t.Errorf("after the apply:\n%s\nwant:\n%s", got, want)
		}
		if got := vm.MustRun(t, "cat /opt/app/app.conf /opt/app/bin/run /opt/app/conf.d/a.conf /opt/app/conf.d/b.conf"); got != "name = app\n#!/bin/sh\necho run\na = 1\nb = 1\n" {
			t.Errorf("content = %q", got)
		}
		r = lab.Winch(t, infra, "plan", "site")
		if r.Code != 0 || !unchanged(r.Stdout, 1) {
			t.Errorf("second plan: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
	})
	t.Run("a changed file and a removed file are the only changes", func(t *testing.T) {
		if err := os.WriteFile(filepath.Join(dir, "app", "conf.d", "a.conf"), []byte("a = 2\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(filepath.Join(dir, "app", "conf.d", "b.conf")); err != nil {
			t.Fatal(err)
		}
		r := lab.Winch(t, infra, "plan", "site")
		want := `dirsource
  app
    ~ dir /opt/app/conf.d
        remove file /opt/app/conf.d/b.conf
    ~ file /opt/app/conf.d/a.conf
        @@ -1,1 +1,1 @@
        -a = 1
        +a = 2

1 host: 1 to change, 0 unchanged, 0 unknown
`
		if got, _, _ := strings.Cut(r.Stdout, "plan "); r.Code != 0 || got != want {
			t.Fatalf("plan: exit %d, stdout %q, stderr %q, want %q", r.Code, r.Stdout, r.Stderr, want)
		}
		r = lab.Winch(t, infra, "apply", "site", "--yes")
		if r.Code != 0 || !strings.Contains(r.Stdout, "dirsource: app: ~ dir /opt/app/conf.d\ndirsource: app: ~ file /opt/app/conf.d/a.conf\n") || strings.Count(r.Stdout, "dirsource: app: ") != 2 {
			t.Fatalf("apply: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
		if got := vm.MustRun(t, "cat /opt/app/conf.d/a.conf; ls /opt/app/conf.d"); got != "a = 2\na.conf\nhost.tmp\nkeep.db\n" {
			t.Errorf("after the apply: %q", got)
		}
		r = lab.Winch(t, infra, "plan", "site")
		if r.Code != 0 || !unchanged(r.Stdout, 1) {
			t.Errorf("last plan: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
	})
	t.Run("a path of another kind fails the check, and the removal on the host fixes it", func(t *testing.T) {
		if err := os.Remove(filepath.Join(dir, "app", "app.conf")); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "app", "app.conf"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app", "app.conf", "main"), []byte("main\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r := lab.Winch(t, infra, "plan", "site")
		if want := "dir /opt/app/app.conf: /opt/app/app.conf is a file; a dir step with source does not replace it: remove it on the host\n"; r.Code == 0 || !strings.Contains(r.Stderr, want) {
			t.Fatalf("plan with a directory for a file: exit %d, stdout %q, stderr %q, want %q", r.Code, r.Stdout, r.Stderr, want)
		}
		vm.MustRun(t, "rm /opt/app/app.conf")
		if err := os.RemoveAll(filepath.Join(dir, "app", "bin")); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "app", "bin"), []byte("bin\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		r = lab.Winch(t, infra, "plan", "site")
		if want := "file /opt/app/bin: /opt/app/bin is a directory with 1 file; a dir step with source does not replace it: remove it on the host\n"; r.Code == 0 || !strings.Contains(r.Stderr, want) {
			t.Fatalf("plan with a file for a directory: exit %d, stdout %q, stderr %q, want %q", r.Code, r.Stdout, r.Stderr, want)
		}
		vm.MustRun(t, "rm -r /opt/app/bin")
		r = lab.Winch(t, infra, "apply", "site", "--yes")
		if r.Code != 0 {
			t.Fatalf("apply: exit %d, stdout %q, stderr %q", r.Code, r.Stdout, r.Stderr)
		}
		if got := vm.MustRun(t, "cat /opt/app/app.conf/main /opt/app/bin"); got != "main\nbin\n" {
			t.Errorf("after the apply: %q", got)
		}
	})
}
