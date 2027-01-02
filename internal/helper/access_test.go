package helper

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// tree writes files below root. A name that ends in / is a directory, and a
// content that starts with -> is the target of a symbolic link.
func tree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		var err error
		switch target, link := strings.CutPrefix(content, "->"); {
		case strings.HasSuffix(name, "/"):
			err = os.MkdirAll(path, 0o755)
		case link:
			err = os.Symlink(target, path)
		default:
			err = os.WriteFile(path, []byte(content), 0o644)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}

// list returns each path below root with its mode and content, sorted.
func list(t *testing.T, root string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		text := ""
		switch kind(info.Mode()) {
		case "f":
			content, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			text = string(content)
		case "l":
			if text, err = os.Readlink(path); err != nil {
				return err
			}
		}
		b.WriteString(rel + " " + info.Mode().String() + " " + text + "\n")
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// host makes a directory with the files that a login needs, and returns
// the state directory, the paths of the snapshot, and the home directory.
func host(t *testing.T) (dir string, paths []string, home string) {
	t.Helper()
	root := t.TempDir()
	tree(t, root, map[string]string{
		"state/":                    "",
		"etc/ssh/sshd_config":       "Port 22\n",
		"etc/ssh/key":               "secret\n",
		"etc/ssh/conf.d/10.conf":    "UsePAM yes\n",
		"etc/ssh/moduli":            "->sshd_config",
		"etc/sudoers":               "root ALL=(ALL:ALL) ALL\n",
		"etc/pam.d/sshd":            "auth\n",
		"home/.ssh/authorized_keys": "ssh-ed25519 AAAA\n",
	})
	if err := os.Chmod(filepath.Join(root, "etc/ssh/key"), 0o600); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(root, "home")
	if err := os.Chmod(home, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{"etc/ssh", "home/.ssh", "etc/sudoers", "etc/pam.d", "etc/nologin", "etc/ssh.service.d"} {
		paths = append(paths, filepath.Join(root, p))
	}
	return filepath.Join(root, "state"), paths, home
}

// Access: the snapshot copies each path, and a path that does not exist is
// in it as absent. Putting the snapshot back deletes it. The snapshot
// holds the owner and mode of the login user's home directory. Order on a
// host: winch loads sshd when sshd's files differ from the snapshot.
func TestSnapshot(t *testing.T) {
	dir, paths, home := host(t)
	root := filepath.Dir(dir)
	before := list(t, filepath.Join(root, "etc")) + list(t, home)
	if err := takeSnapshot(dir, paths, home, "k7"); err != nil {
		t.Fatal(err)
	}
	s, err := readSnapshot(dir)
	if err != nil || s == nil {
		t.Fatalf("read the snapshot: %v, %v", s, err)
	}
	if differs, err := s.differs(dir, paths); err != nil || differs {
		t.Errorf("right after the snapshot, the paths differ: %v, %v", differs, err)
	}
	if got := text(t, LoginFile(dir)); got != "k7\n" {
		t.Errorf("the value for the login test is %q", got)
	}
	if info, err := os.Stat(snapshotDir(dir)); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("the snapshot directory: %v, %v", info, err)
	}
	pam, err := os.Stat(paths[3])
	if err != nil {
		t.Fatal(err)
	}

	// Each change alone makes sshd's files differ from the snapshot.
	ssh := paths[0]
	changes := []struct {
		name   string
		change func() error
	}{
		{"a changed file", func() error { return os.WriteFile(filepath.Join(ssh, "sshd_config"), []byte("Port 23\n"), 0o644) }},
		{"a changed mode", func() error { return os.Chmod(filepath.Join(ssh, "key"), 0o644) }},
		{"a removed file", func() error { return os.Remove(filepath.Join(ssh, "conf.d/10.conf")) }},
		{"a new file", func() error { return os.WriteFile(filepath.Join(ssh, "conf.d/20.conf"), nil, 0o644) }},
		{"a new link", func() error { return os.Symlink("key", filepath.Join(ssh, "moduli.new")) }},
		{"a new path", func() error { return os.Mkdir(paths[5], 0o755) }},
		{"a file in place of a directory", func() error {
			if err := os.RemoveAll(ssh); err != nil {
				return err
			}
			return os.WriteFile(ssh, nil, 0o644)
		}},
	}
	for _, c := range changes {
		name := c.name
		if err := c.change(); err != nil {
			t.Fatal(err)
		}
		if differs, err := s.differs(dir, []string{ssh, paths[5]}); err != nil || !differs {
			t.Errorf("%s: sshd's files differ: %v, %v", name, differs, err)
		}
		if err := s.putBack(dir); err != nil {
			t.Fatal(err)
		}
		if differs, err := s.differs(dir, paths); err != nil || differs {
			t.Errorf("%s: after the snapshot is back, the paths differ: %v, %v", name, differs, err)
		}
	}
	// A change outside sshd's files does not.
	tree(t, root, map[string]string{"etc/nologin": "closed\n", "home/.ssh/authorized_keys": "other\n"})
	if err := os.Chmod(home, 0o777); err != nil {
		t.Fatal(err)
	}
	if differs, err := s.differs(dir, []string{ssh, paths[5]}); err != nil || differs {
		t.Errorf("a change of another path: sshd's files differ: %v, %v", differs, err)
	}
	if err := s.putBack(dir); err != nil {
		t.Fatal(err)
	}
	if got := list(t, filepath.Join(root, "etc")) + list(t, home); got != before {
		t.Errorf("after the snapshot is back:\n%s\nwant:\n%s", got, before)
	}
	// A path that did not change is not written again.
	if now, err := os.Stat(paths[3]); err != nil || !os.SameFile(pam, now) {
		t.Errorf("the directory that did not change was replaced: %v", err)
	}
}

// Connection: a record that a newer winch wrote fails the host.
func TestSnapshotOfNewerWinch(t *testing.T) {
	dir := t.TempDir()
	tree(t, dir, map[string]string{"snapshot/paths": `{"version":2}`})
	_, err := readSnapshot(dir)
	if want := filepath.Join(dir, "snapshot/paths") + " was written by a newer version of winch. Upgrade winch."; err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}

// timerHost takes a snapshot, changes sshd's config, and starts a timer
// with the deadline. It returns the pipe of the helper, the config, and
// what the timer did: "kill" and "load", and at its end "done".
func timerHost(t *testing.T, deadline time.Duration) (dir string, pipe *os.File, config string, did chan string) {
	t.Helper()
	dir, paths, home := host(t)
	if err := takeSnapshot(dir, paths, home, "k7"); err != nil {
		t.Fatal(err)
	}
	config = filepath.Join(paths[0], "sshd_config")
	if err := os.WriteFile(config, []byte("DenyUsers admin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	did = make(chan string, 10)
	go func() {
		defer r.Close()
		kill := func(force bool) {
			if force {
				did <- "kill -9"
			} else {
				did <- "kill"
			}
		}
		if err := RunTimer(dir, r, deadline, kill, func() { did <- "load" }); err != nil {
			did <- err.Error()
		}
		did <- "done"
	}()
	return dir, w, config, did
}

func text(t *testing.T, path string) string {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func gone(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Lstat(path); err == nil {
		t.Errorf("%s is still there", path)
	}
}

// Access: when the login works, the timer stops. It puts nothing back.
func TestTimerStops(t *testing.T) {
	dir, pipe, config, did := timerHost(t, time.Minute)
	tm := &timer{pipe: pipe}
	tm.alive()
	if _, err := pipe.Write([]byte{timerStop}); err != nil {
		t.Fatal(err)
	}
	if got := <-did; got != "done" {
		t.Errorf("the timer did %q", got)
	}
	if got := text(t, config); got != "DenyUsers admin\n" {
		t.Errorf("the config is %q", got)
	}
	gone(t, snapshotDir(dir))
}

// Access: if the session dies, the timer puts the snapshot back and
// loads sshd.
func TestTimerFiresWhenTheHelperEnds(t *testing.T) {
	dir, pipe, config, did := timerHost(t, time.Minute)
	pipe.Close()
	if got := <-did + " " + <-did; got != "load done" {
		t.Errorf("the timer did %q", got)
	}
	if got := text(t, config); got != "Port 22\n" {
		t.Errorf("the config is %q", got)
	}
	gone(t, snapshotDir(dir))
}

// Access: while the session lives, winch keeps moving the deadline. When
// the deadline passes, the timer ends the helper first, and puts the
// snapshot back when the helper is gone: after the timer fired, winch
// changes nothing more.
func TestTimerDeadline(t *testing.T) {
	const deadline = 2 * time.Second
	dir, pipe, config, did := timerHost(t, deadline)
	tm := &timer{pipe: pipe}
	start := time.Now()
	for time.Since(start) < 2*deadline {
		tm.alive()
		select {
		case got := <-did:
			t.Fatalf("the timer did %q while the helper sent signs of life", got)
		case <-time.After(deadline / 10):
		}
	}
	last := time.Now()
	if got := <-did; got != "kill" || time.Since(last) < deadline/2 {
		t.Fatalf("the timer did %q, %s after the last sign of life", got, time.Since(last))
	}
	// The helper is still there: it stops its command first.
	select {
	case got := <-did:
		t.Fatalf("the timer did %q while the helper was still there", got)
	case <-time.After(deadline / 4):
	}
	// A helper that has not ended after the deadline once more is
	// killed.
	if got := <-did; got != "kill -9" {
		t.Fatalf("the timer did %q", got)
	}
	if got := text(t, config); got != "DenyUsers admin\n" {
		t.Errorf("before the helper is gone, the config is %q", got)
	}
	pipe.Close()
	if got := <-did + " " + <-did; got != "load done" {
		t.Errorf("the timer did %q", got)
	}
	if got := text(t, config); got != "Port 22\n" {
		t.Errorf("the config is %q", got)
	}
	gone(t, snapshotDir(dir))
}

// Access: a new run waits while the timer of an earlier run is still
// running. Pending login test: a snapshot that a timer left stays as
// it is.
func TestWaitTimer(t *testing.T) {
	dir, paths, home := host(t)
	if err := takeSnapshot(dir, paths, home, "k7"); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(paths[0], "sshd_config")
	if err := os.WriteFile(config, []byte("DenyUsers admin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The timer holds this lock while it runs.
	lock, err := os.OpenFile(timerLock(dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	type result struct {
		pending bool
		err     error
	}
	done := make(chan result, 1)
	go func() {
		pending, err := waitTimer(dir)
		done <- result{pending, err}
	}()
	select {
	case r := <-done:
		t.Fatalf("the run did not wait for the timer: %v", r.err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	if r := <-done; r.err != nil || !r.pending {
		t.Fatalf("a snapshot without a timer: pending %v, %v", r.pending, r.err)
	}
	if got := text(t, config); got != "DenyUsers admin\n" {
		t.Errorf("the config is %q", got)
	}
	if s, err := readSnapshot(dir); s == nil || err != nil {
		t.Errorf("the snapshot: %v, %v", s, err)
	}
	if err := endTimer(dir); err != nil {
		t.Fatal(err)
	}
	if pending, err := waitTimer(dir); pending || err != nil {
		t.Errorf("without a snapshot: pending %v, %v", pending, err)
	}
}

// Access: winch puts the whole snapshot back. A path that cannot be put
// back does not keep the others from it, and sshd is loaded.
func TestPutBackGoesOn(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to every directory")
	}
	dir, paths, home := host(t)
	if err := takeSnapshot(dir, paths, home, "k7"); err != nil {
		t.Fatal(err)
	}
	etc := filepath.Dir(paths[0])
	tree(t, filepath.Dir(etc), map[string]string{"etc/ssh/sshd_config": "DenyUsers admin\n", "home/.ssh/authorized_keys": "other\n"})
	if err := os.Chmod(etc, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(etc, 0o755) //nolint:errcheck // the test directory is deleted
	loads := 0
	if _, err := restore(dir, func() { loads++ }); err == nil {
		t.Error("no error for a path that cannot be put back")
	}
	if got := text(t, filepath.Join(home, ".ssh/authorized_keys")); got != "ssh-ed25519 AAAA\n" || loads != 1 {
		t.Errorf("the keys are %q, and sshd was loaded %d times", got, loads)
	}
}

// Access: the snapshot is complete when it has its list of paths. What
// a timer left of a snapshot without the list does not block the next
// one.
func TestSnapshotOverARest(t *testing.T) {
	dir, paths, home := host(t)
	tree(t, dir, map[string]string{"snapshot/0/sshd_config": "old\n"})
	if found, err := restore(dir, func() { t.Error("sshd was loaded") }); found || err != nil {
		t.Fatalf("a snapshot without its list: found %v, %v", found, err)
	}
	if err := takeSnapshot(dir, paths, home, "k7"); err != nil {
		t.Fatal(err)
	}
	if got := text(t, filepath.Join(snapshotDir(dir), "0/sshd_config")); got != "Port 22\n" {
		t.Errorf("the copy of the config is %q", got)
	}
	// The end of a timer takes the list away first.
	if err := os.Chmod(filepath.Join(snapshotDir(dir), "0"), 0o500); err != nil {
		t.Fatal(err)
	}
	err := endTimer(dir)
	os.Chmod(filepath.Join(snapshotDir(dir), "0"), 0o700) //nolint:errcheck // the test directory is deleted
	if os.Getuid() != 0 && err == nil {
		t.Error("no error for a copy that cannot be deleted")
	}
	if s, err := readSnapshot(dir); s != nil || err != nil {
		t.Errorf("after the end of the timer: %v, %v", s, err)
	}
}

// Access, Timer: a timer that cannot start leaves no snapshot. A timer
// that cannot be stopped fails the host, and leaves no snapshot that a
// later run puts back.
func TestTimerFails(t *testing.T) {
	dir, paths, home := host(t)
	if _, err := protect(dir, filepath.Join(dir, "no-such-program"), paths, home, "k7"); err == nil {
		t.Error("no error for a timer that cannot start")
	}
	gone(t, snapshotDir(dir))
	gone(t, timerLock(dir))

	// This timer exits at once.
	self, err := exec.LookPath("true")
	if err != nil {
		t.Fatal(err)
	}
	tm, err := protect(dir, self, paths, home, "k7")
	if err != nil {
		t.Fatal(err)
	}
	tm.cmd.Process.Wait() //nolint:errcheck // the test only waits for the end
	if err := stopTimer(dir, tm); err == nil || !strings.HasPrefix(err.Error(), "stop the timer: ") {
		t.Errorf("a timer that is gone: %v", err)
	}
	gone(t, snapshotDir(dir))
	gone(t, timerLock(dir))
}
