package helper

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Deadline is how long the timer waits for a sign of life from winch
// before it puts the snapshot back. winch sends one every AliveEvery. A
// connection that stalls for less than the 45 seconds after which a host
// is unreachable delays a sign by that time, so the deadline is longer
// than both together.
const (
	Deadline   = 90 * time.Second
	AliveEvery = 10 * time.Second
)

// sshdFiles are the paths whose change makes winch load sshd's config.
var sshdFiles = []string{
	"/etc/ssh", "/etc/default/ssh",
	"/etc/systemd/system/ssh.service", "/etc/systemd/system/ssh.service.d",
	"/etc/systemd/system/ssh.socket", "/etc/systemd/system/ssh.socket.d",
}

// accessPaths returns the paths that a login needs. home is the home
// directory of the login user.
func accessPaths(home string) []string {
	return slices.Concat(sshdFiles, []string{
		filepath.Join(home, ".ssh"),
		"/etc/sudoers", "/etc/sudoers.d",
		"/etc/pam.d", "/var/lib/pam",
		"/etc/nologin", "/etc/hosts.allow", "/etc/hosts.deny",
		"/etc/security",
	})
}

const snapshotVersion = 1

// snapshot describes the copies in the snapshot directory. The copy of
// Paths[i] has the name i. A path that did not exist has no copy.
type snapshot struct {
	Version int      `json:"version"`
	Paths   []string `json:"paths"`
	// Home is the home directory of the login user, with its owner and
	// mode.
	Home string      `json:"home"`
	UID  int         `json:"uid"`
	GID  int         `json:"gid"`
	Mode fs.FileMode `json:"mode"`
}

func snapshotDir(dir string) string { return filepath.Join(dir, "snapshot") }

func owner(info fs.FileInfo) (uid, gid int) {
	st := info.Sys().(*syscall.Stat_t)
	return int(st.Uid), int(st.Gid)
}

// attrs are the mode bits that a copy keeps.
const attrs = fs.ModePerm | fs.ModeSetuid | fs.ModeSetgid | fs.ModeSticky

// kind returns d for a directory, l for a symbolic link, f for a file,
// and "" for anything else, which a snapshot does not hold.
func kind(mode fs.FileMode) string {
	switch {
	case mode.IsDir():
		return "d"
	case mode&fs.ModeSymlink != 0:
		return "l"
	case mode.IsRegular():
		return "f"
	}
	return ""
}

// copyTree copies the file, the symbolic link, or the directory at src
// to dst, with owner, mode, and modification time. It follows no link,
// and it syncs each file: a copy that a power loss cut short must not
// be put back.
func copyTree(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	uid, gid := owner(info)
	switch kind(info.Mode()) {
	case "l":
		target, err := os.Readlink(src)
		if err != nil {
			return err
		}
		if err := os.Symlink(target, dst); err != nil {
			return err
		}
		return os.Lchown(dst, uid, gid)
	case "d":
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
		entries, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if err := copyTree(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
	case "f":
		in, err := os.OpenFile(src, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		_, err = out.ReadFrom(in)
		if err == nil {
			err = out.Sync()
		}
		if cerr := out.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	default:
		return nil
	}
	if err := os.Lchown(dst, uid, gid); err != nil {
		return err
	}
	if err := os.Chmod(dst, info.Mode()&attrs); err != nil {
		return err
	}
	return os.Chtimes(dst, time.Time{}, info.ModTime())
}

// sameTree reports whether a and b hold the same files, links, and
// directories, with the same content, owner, and mode. Two paths that
// do not exist are the same.
func sameTree(a, b string) (bool, error) {
	ai, aerr := os.Lstat(a)
	bi, berr := os.Lstat(b)
	for _, err := range []error{aerr, berr} {
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return false, err
		}
	}
	if aerr != nil || berr != nil {
		return aerr != nil && berr != nil, nil
	}
	auid, agid := owner(ai)
	buid, bgid := owner(bi)
	if kind(ai.Mode()) != kind(bi.Mode()) || auid != buid || agid != bgid {
		return false, nil
	}
	switch kind(ai.Mode()) {
	case "l":
		at, err := os.Readlink(a)
		if err != nil {
			return false, err
		}
		bt, err := os.Readlink(b)
		return at == bt, err
	case "f":
		if ai.Mode()&attrs != bi.Mode()&attrs || ai.Size() != bi.Size() {
			return false, nil
		}
		ac, err := os.ReadFile(a)
		if err != nil {
			return false, err
		}
		bc, err := os.ReadFile(b)
		return bytes.Equal(ac, bc), err
	case "d":
		if ai.Mode()&attrs != bi.Mode()&attrs {
			return false, nil
		}
		an, err := names(a)
		if err != nil {
			return false, err
		}
		bn, err := names(b)
		if err != nil || !slices.Equal(an, bn) {
			return false, err
		}
		for _, name := range an {
			if same, err := sameTree(filepath.Join(a, name), filepath.Join(b, name)); err != nil || !same {
				return false, err
			}
		}
	}
	return true, nil
}

// names returns the sorted names of the entries of a directory that a
// snapshot holds.
func names(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if kind(e.Type()) != "" {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// takeSnapshot copies the paths into the snapshot directory of dir. The
// directory appears only when every copy is complete.
func takeSnapshot(dir string, paths []string, home, value string) error {
	snap := snapshotDir(dir)
	tmp := snap + ".tmp"
	if err := os.RemoveAll(tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	for i, p := range paths {
		if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := copyTree(p, filepath.Join(tmp, strconv.Itoa(i))); err != nil {
			return err
		}
	}
	s := snapshot{Version: snapshotVersion, Paths: paths, Home: home}
	info, err := os.Stat(home)
	if err != nil {
		return err
	}
	s.UID, s.GID = owner(info)
	s.Mode = info.Mode() & attrs
	data, _ := json.Marshal(s) //nolint:errchkjson // strings and numbers cannot fail
	f, err := os.OpenFile(filepath.Join(tmp, "paths"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(tmp, "login"), []byte(value+"\n"), 0o600); err != nil {
		return err
	}
	// A timer that was killed can leave a snapshot directory without its
	// list of paths.
	if err := os.RemoveAll(snap); err != nil {
		return err
	}
	return os.Rename(tmp, snap)
}

// readSnapshot returns nil when dir has no snapshot.
func readSnapshot(dir string) (*snapshot, error) {
	file := filepath.Join(snapshotDir(dir), "paths")
	data, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s snapshot
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("cannot parse %s. Delete %s to continue. The access files of the earlier run will not be put back.", file, snapshotDir(dir))
	}
	if s.Version > snapshotVersion {
		return nil, fmt.Errorf("%s was written by a newer version of winch. Upgrade winch.", file)
	}
	return &s, nil
}

// differs reports whether one of the paths in among is not as the
// snapshot holds it.
func (s *snapshot) differs(dir string, among []string) (bool, error) {
	for i, p := range s.Paths {
		if !slices.Contains(among, p) {
			continue
		}
		same, err := sameTree(filepath.Join(snapshotDir(dir), strconv.Itoa(i)), p)
		if err != nil || !same {
			return !same, err
		}
	}
	return false, nil
}

// putBack makes every path of the snapshot as the snapshot holds it. A
// path that cannot be put back does not keep the others from it.
func (s *snapshot) putBack(dir string) error {
	var errs []error
	for i, p := range s.Paths {
		errs = append(errs, replace(filepath.Join(snapshotDir(dir), strconv.Itoa(i)), p))
	}
	errs = append(errs, os.Chown(s.Home, s.UID, s.GID), os.Chmod(s.Home, s.Mode))
	return errors.Join(errs...)
}

// replace makes the path p as the copy held. Without a copy, it deletes
// p. A path that changed gets a new copy beside it, which then takes
// its place.
func replace(held, p string) error {
	same, err := sameTree(held, p)
	if err != nil || same {
		return err
	}
	fresh, old := p+".winch-new", p+".winch-old"
	if err := errors.Join(os.RemoveAll(fresh), os.RemoveAll(old)); err != nil {
		return err
	}
	_, err = os.Lstat(held)
	absent := errors.Is(err, fs.ErrNotExist)
	if !absent {
		if err := copyTree(held, fresh); err != nil {
			return err
		}
	}
	if err := os.Rename(p, old); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if !absent {
		if err := os.Rename(fresh, p); err != nil {
			return err
		}
	}
	return os.RemoveAll(old)
}

// loadLimit is the time limit of each command of the load.
const loadLimit = time.Minute

// script runs a script as a command of a step runs, and returns its exit
// code and output.
func script(ctx context.Context, grace time.Duration, text string) (int, string, error) {
	var output []byte
	done := make(chan Reply, 1)
	var running sync.WaitGroup
	_, err := start(ctx, Command{Script: text, Limit: loadLimit, Merge: true}, grace, func(r Reply) {
		output = append(output, r.Stdout...)
		if r.Done {
			done <- r
		}
	}, &running)
	if err != nil {
		return 0, "", err
	}
	r := <-done
	return r.Code, string(output), r.Error()
}

// privsepDir makes the directory that sshd -t and sshd -T fail without.
// systemd removes it when ssh.service stops, and makes it when the
// service starts.
func privsepDir() {
	os.Mkdir("/run/sshd", 0o755) //nolint:errcheck // it exists, or sshd says what is wrong
}

// sshdSettings returns the values of a keyword in sshd's config, as
// sshd reads the files on disk. It returns none when sshd rejects them.
func sshdSettings(ctx context.Context, grace time.Duration, keyword string) []string {
	privsepDir()
	code, output, err := script(ctx, grace, "sshd -T")
	if err != nil || code != 0 {
		return nil
	}
	var values []string
	for line := range strings.Lines(output) {
		if v, ok := strings.CutPrefix(strings.TrimSpace(line), keyword+" "); ok {
			values = append(values, v)
		}
	}
	return values
}

func sshdPorts(ctx context.Context, grace time.Duration) []int {
	var ports []int
	for _, v := range sshdSettings(ctx, grace, "port") {
		if port, err := strconv.Atoi(v); err == nil {
			ports = append(ports, port)
		}
	}
	return ports
}

// reloadWait is how long loadSSHD waits for sshd after a reload.
const reloadWait = 30 * time.Second

// loadSSHD makes systemd and sshd read sshd's config from disk. It
// returns when sshd listens with it, or after reloadWait. It loads
// nothing when sshd -t rejects the config.
func loadSSHD(ctx context.Context, grace time.Duration) error {
	run := func(text string) error {
		code, output, err := script(ctx, grace, text)
		if err == nil && code == 0 {
			return nil
		}
		msg := fmt.Sprintf("%s: exit status %d", text, code)
		if err != nil {
			msg = text + ": " + err.Error()
		}
		if output = strings.TrimRight(output, "\n"); output != "" {
			msg += ": " + output
		}
		return errors.New(msg)
	}
	privsepDir()
	if err := run("sshd -t"); err != nil {
		return err
	}
	if err := run("systemctl daemon-reload"); err != nil {
		return err
	}
	is := func(state, unit string) bool {
		code, _, err := script(ctx, grace, "systemctl is-"+state+" --quiet "+unit)
		return err == nil && code == 0
	}
	// The host uses the unit that must run after the load.
	unit := "ssh.service"
	enabled := is("enabled", "ssh.socket")
	if enabled || is("active", "ssh.socket") {
		unit = "ssh.socket"
		// The restart of the socket starts ssh.service again. systemd
		// allows a unit five starts in ten seconds, and then fails both
		// units: nothing listens any more. A run that loads sshd twice,
		// and the next run, reach that limit. The reset clears the count.
		if err := run("systemctl reset-failed ssh.service ssh.socket"); err != nil {
			return err
		}
		// A socket that is enabled stops ssh.service when it stops.
		// Without that, systemd refuses to start the socket while the
		// service runs.
		if !enabled {
			if err := run("systemctl stop ssh.service"); err != nil {
				return err
			}
		}
		if err := run("systemctl restart ssh.socket"); err != nil {
			return err
		}
	}
	// The reload returns when systemd has sent the signal. sshd then
	// deletes its PID file, starts anew with the config on disk, listens,
	// and writes the PID file again. Until then, a login reaches the old
	// config or no sshd at all.
	pidFile := strings.Join(sshdSettings(ctx, grace, "pidfile"), "")
	before, _ := os.Stat(pidFile)
	// A unit that does not run cannot reload: sshd reads the files when
	// it starts.
	if err := run("systemctl reload ssh.service"); err != nil && is("active", "ssh.service") {
		return err
	}
	limit := time.Now().Add(reloadWait)
	for n := 1; pidFile != "" && pidFile != "none" && time.Now().Before(limit); n++ {
		now, err := os.Stat(pidFile)
		if err == nil && (before == nil || !os.SameFile(before, now) || !before.ModTime().Equal(now.ModTime())) {
			break
		}
		// An sshd that cannot start with the config writes no PID file.
		if n%50 == 0 && !is("active", "ssh.service") {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
	// After the load sshd runs. A config of the run can have left the
	// unit failed or stopped.
	if is("active", unit) {
		return nil
	}
	if err := run("systemctl reset-failed ssh.service"); err != nil {
		return err
	}
	return run("systemctl start " + unit)
}

// restore puts the snapshot of dir back and calls load, which loads
// what reads the files. It reports whether dir has a snapshot.
func restore(dir string, load func()) (bool, error) {
	s, err := readSnapshot(dir)
	if s == nil {
		return false, err
	}
	err = s.putBack(dir)
	load()
	return true, err
}

// loads lists what winch loads, each with the paths whose change makes
// the load due at the end of a run.
var loads = []struct {
	files []string
	load  func(ctx context.Context, grace time.Duration) error
}{
	{sshdFiles, loadSSHD},
}

// LoadAll returns a function that loads everything after the snapshot
// is back. An error of a load is ignored: the files are back, and the
// login test shows whether the login works.
func LoadAll(ctx context.Context, grace time.Duration) func() {
	return func() {
		for _, l := range loads {
			l.load(ctx, grace) //nolint:errcheck // see above
		}
	}
}

// protect copies the files that a login needs, and starts the timer.
// value is what the login test reads.
func protect(dir, self string, paths []string, home, value string) (*timer, error) {
	if err := takeSnapshot(dir, paths, home, value); err != nil {
		return nil, err
	}
	tm, err := startTimer(dir, self)
	if err != nil {
		// A snapshot without a timer stays until a later run puts it
		// back, and that undoes the changes made in between.
		return nil, errors.Join(err, endTimer(dir))
	}
	return tm, nil
}

// stopTimer ends the timer. A timer that is gone cannot delete the
// snapshot, so stopTimer does it: the login works with the files as
// they are.
func stopTimer(dir string, tm *timer) error {
	err := tm.stop()
	if err != nil {
		err = errors.Join(err, endTimer(dir))
	}
	return err
}

// LoginFile is the file with the value that the login test reads.
func LoginFile(dir string) string { return filepath.Join(snapshotDir(dir), "login") }

// loadChanged loads what reads the files that differ from the snapshot.
func (s Server) loadChanged(ctx context.Context) error {
	snap, err := readSnapshot(s.Dir)
	if err != nil || snap == nil {
		return err
	}
	for _, l := range loads {
		differs, err := snap.differs(s.Dir, l.files)
		if err != nil {
			return err
		}
		if differs {
			if err := l.load(ctx, s.Grace); err != nil {
				return err
			}
		}
	}
	return nil
}

// undo puts the snapshot back and loads everything. It returns the
// port of the login when sshd's config did not have it before that, or
// 0.
func (s Server) undo(ctx context.Context) (int, error) {
	ports := sshdPorts(ctx, s.Grace)
	_, err := restore(s.Dir, LoadAll(ctx, s.Grace))
	if err != nil || ports == nil || slices.Contains(ports, s.Port) {
		return 0, err
	}
	return s.Port, nil
}

// The bytes that the helper writes to the timer.
const (
	timerAlive = 'a'
	timerStop  = 's'
)

// RunTimer is the timer of a run. It reads from in, the pipe that the
// helper holds. It ends without a change when the helper tells it to
// stop. When the helper sends no sign of life before the deadline, the
// timer calls kill, which ends the helper, and after the deadline once
// more it calls kill with force. When the pipe closes, the
// helper is gone: the timer puts the snapshot back and calls load, which
// loads sshd. In both cases it deletes the snapshot.
func RunTimer(dir string, in *os.File, deadline time.Duration, kill func(force bool), load func()) error {
	buf := make([]byte, 1)
	limit := time.Now().Add(deadline)
	killed := false
	for {
		if err := in.SetReadDeadline(limit); err != nil {
			return err
		}
		_, err := in.Read(buf)
		switch {
		case errors.Is(err, os.ErrDeadlineExceeded) && !killed:
			kill(false)
			killed = true
			limit = time.Now().Add(deadline)
		case errors.Is(err, os.ErrDeadlineExceeded):
			kill(true)
			// No deadline: the pipe closes when the helper has ended.
			limit = time.Time{}
		case err == nil && buf[0] == timerAlive:
			if !killed {
				limit = time.Now().Add(deadline)
			}
		case err == nil:
			return endTimer(dir)
		default:
			if _, err := restore(dir, load); err != nil {
				return err
			}
			return endTimer(dir)
		}
	}
}

// timer is the helper's end of a running timer.
type timer struct {
	pipe *os.File
	cmd  *exec.Cmd
}

// timerLock is the file that a timer keeps locked while it runs.
func timerLock(dir string) string { return filepath.Join(dir, "timer") }

// endTimer deletes the snapshot and the lock of the timer. The list of
// paths goes first: without it, what is left is no snapshot. A run that
// waits for the lock has the file open, and gets the lock when the timer
// exits.
func endTimer(dir string) error {
	if err := os.Remove(filepath.Join(snapshotDir(dir), "paths")); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := os.RemoveAll(snapshotDir(dir)); err != nil {
		return err
	}
	if err := os.Remove(timerLock(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// startTimer starts the program self as the timer of the snapshot in
// dir. The timer runs in its own session, so it outlives the helper and
// the login. It gets the pipe and the locked file as files 3 and 4.
func startTimer(dir, self string) (*timer, error) {
	lock, err := os.OpenFile(timerLock(dir), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock the timer: %w", err)
	}
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd := exec.Command(self, "timer", strconv.Itoa(os.Getpid()))
	cmd.Dir = "/"
	cmd.ExtraFiles = []*os.File{r, lock}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		w.Close()
		return nil, fmt.Errorf("start the timer: %w", err)
	}
	return &timer{pipe: w, cmd: cmd}, nil
}

// alive moves the deadline of the timer.
func (t *timer) alive() {
	t.pipe.Write([]byte{timerAlive}) //nolint:errcheck // a timer that is gone has fired
}

// stop ends the timer, which deletes the snapshot.
func (t *timer) stop() error {
	if _, err := t.pipe.Write([]byte{timerStop}); err != nil {
		return fmt.Errorf("stop the timer: %w", err)
	}
	t.pipe.Close()
	if err := t.cmd.Wait(); err != nil {
		return fmt.Errorf("stop the timer: %w", err)
	}
	return nil
}

// waitTimer waits while the timer of an earlier run is running. It
// reports whether a snapshot is left: the timer did not finish, and the
// login test of that run is pending.
func waitTimer(dir string) (bool, error) {
	lock, err := os.Open(timerLock(dir))
	if err == nil {
		defer lock.Close()
		err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	s, err := readSnapshot(dir)
	return s != nil, err
}

// resume starts a timer for the snapshot that an earlier run left, and
// writes the value that the login test reads.
func resume(dir, self, value string) (*timer, error) {
	if err := os.WriteFile(LoginFile(dir), []byte(value+"\n"), 0o600); err != nil {
		return nil, err
	}
	return startTimer(dir, self)
}
