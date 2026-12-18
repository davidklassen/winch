package module

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

// Touch is a path that a checked step changes. Tree is set when the step
// removes or replaces what is at the path, so a restore needs its content.
type Touch struct {
	Path string
	Tree bool
}

// Touches returns the paths that a checked step changes. Check sets what it
// needs: the entries that purge removes, and the home of the keys of a user.
func Touches(m Module) []Touch {
	switch m := m.(type) {
	case *File, *Link, *Line:
		return []Touch{{m.Main(), true}}
	case *Dir:
		if m.Absent {
			return []Touch{{m.Path, true}}
		}
		// A recursive owner change reaches the whole tree.
		out := []Touch{{m.Path, m.Recurse}}
		for _, r := range m.removed {
			out = append(out, Touch{r, true})
		}
		return out
	case *User:
		var out []Touch
		if m.mkHome != "" {
			out = append(out, Touch{m.mkHome, false})
		}
		if m.keys {
			out = append(out, Touch{path.Join(m.keyHome, ".ssh"), false}, Touch{path.Join(m.keyHome, ".ssh", "authorized_keys"), true})
		}
		return out
	case *Firewall:
		var out []Touch
		for _, p := range firewallPaths {
			out = append(out, Touch{p, true})
		}
		return out
	case *Cmd:
		var out []Touch
		for _, p := range m.Changes {
			out = append(out, Touch{p, true})
		}
		return out
	case *Unit:
		out := []Touch{{m.Path(), true}}
		for _, l := range m.links {
			out = append(out, Touch{l, true})
		}
		return out
	case Writer:
		if r, ok := m.(*Repo); ok && r.Absent {
			return []Touch{{r.SourcePath(), true}, {r.keyPath(), true}}
		}
		var out []Touch
		for _, p := range m.Writes() {
			out = append(out, Touch{p, true})
		}
		return out
	}
	return nil
}

// NewDirs returns the directories that the checked step m creates without
// content: the missing directories above its paths, and the missing path of a
// dir step. Other steps can write into them.
func NewDirs(m Module) ([]string, error) {
	touches := Touches(m)
	d, isDir := m.(*Dir)
	isDir = isDir && !d.Absent
	var out []string
	for _, t := range touches {
		dir, missing, err := openParent(t.Path)
		if err != nil {
			return nil, err
		}
		_, err = dir.Lstat(path.Base(t.Path))
		dir.Close()
		if isDir && t.Path == d.Path && (len(missing) > 0 || errors.Is(err, fs.ErrNotExist)) {
			missing = append(missing, t.Path)
		}
		for _, p := range missing {
			own := slices.ContainsFunc(touches, func(t Touch) bool { return t.Path == p })
			if (!own || isDir && p == d.Path) && !slices.Contains(out, p) {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// Login is the login user of a session, as Guard needs it.
type Login struct{ entry passwdEntry }

// LookupLogin returns the login user with the ID uid, or nil when the
// accounts do not know it.
func LookupLogin(uid uint32) (*Login, error) {
	u, err := user.LookupId(strconv.FormatUint(uint64(uid), 10))
	if errors.As(err, new(user.UnknownUserIdError)) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Login{passwdEntry{name: u.Username, uid: uid, home: u.HomeDir}}, nil
}

func (l *Login) Name() string { return l.entry.name }

// Guard returns the plan line of a step whose change can lock out the login
// user: it changes the PAM rules, the firewall rules, the user's home,
// ~/.ssh, a path in ~/.ssh, or the sudo rules of a login user other than
// root. It returns "" for another step. An unknown login user has no keys or
// sudo rules to guard.
func Guard(touches []Touch, login *Login) string {
	for _, t := range touches {
		if pamPath(t.Path) {
			return "changes the PAM rules, which every login reads"
		}
		if t.Path == firewallFile {
			return "changes the firewall rules, which the login passes"
		}
	}
	if login == nil {
		return ""
	}
	u := login.entry
	ssh := path.Join(u.home, ".ssh")
	for _, t := range touches {
		if t.Path == u.home || t.Path == ssh || strings.HasPrefix(t.Path, ssh+"/") || strings.HasPrefix(ssh, t.Path+"/") && t.Tree {
			return "changes the keys of the login user " + u.name
		}
	}
	if u.uid == 0 {
		return ""
	}
	for _, t := range touches {
		if sudoersPath(t.Path) {
			return "changes the sudo rules, which the login user " + u.name + " needs"
		}
	}
	return ""
}

const (
	sudoersDir = "/etc/sudoers.d"
	pamDir     = "/etc/pam.d"
)

func pamPath(p string) bool { return p == pamDir || strings.HasPrefix(p, pamDir+"/") }

func sudoersPath(p string) bool {
	return p == "/etc/sudoers" || p == sudoersDir || strings.HasPrefix(p, sudoersDir+"/")
}

// Saved is the state of a path before a step changed it. A restore removes a
// Missing path, puts back the owner, group, and mode of a Dir, or replaces
// the path with the tree in the tar file Archive. The rollback store sets
// Untested on a Missing path whose change an earlier run left with no access
// check.
type Saved struct {
	Path     string `json:"path"`
	Missing  bool   `json:"missing,omitempty"`
	Untested bool   `json:"untested,omitempty"`
	Dir      *Attrs `json:"dir,omitempty"`
	Archive  string `json:"archive,omitempty"`
}

type Attrs struct {
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
	Mode uint32 `json:"mode"`
}

// Save keeps the state of the path of t. A path below a missing directory
// saves the top missing directory, so a restore removes what the step
// created. An existing directory without Tree saves its attributes; another
// path saves a tar file at archive with the path and its tree.
func Save(t Touch, archive string) (Saved, error) {
	s, err := save(t, archive)
	if err != nil {
		return Saved{}, fmt.Errorf("keep the old state of %s for the rollback: %w", t.Path, err)
	}
	return s, nil
}

func save(t Touch, archive string) (Saved, error) {
	dir, missing, err := openParent(t.Path)
	if err != nil {
		return Saved{}, err
	}
	defer dir.Close()
	if len(missing) > 0 {
		return Saved{Path: missing[0], Missing: true}, nil
	}
	name := path.Base(t.Path)
	fi, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return Saved{Path: t.Path, Missing: true}, nil
	}
	if err != nil {
		return Saved{}, err
	}
	if fi.IsDir() && !t.Tree {
		st := fi.Sys().(*syscall.Stat_t)
		return Saved{Path: t.Path, Dir: &Attrs{int(st.Uid), int(st.Gid), uint32(st.Mode) & 0o7777}}, nil
	}
	f, err := os.OpenFile(archive, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return Saved{}, err
	}
	tw := tar.NewWriter(f)
	err = addTree(tw, dir, name, name, fi)
	if err == nil {
		err = tw.Close()
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(archive)
		return Saved{}, err
	}
	return Saved{Path: t.Path, Archive: archive}, nil
}

// addTree writes the entry name of dir, with fi, to tw as rel, and the
// entries below a directory. It never follows a symbolic link.
func addTree(tw *tar.Writer, dir *os.Root, name, rel string, fi fs.FileInfo) error {
	st := fi.Sys().(*syscall.Stat_t)
	h := &tar.Header{Name: rel, Mode: int64(st.Mode & 0o7777), Uid: int(st.Uid), Gid: int(st.Gid), ModTime: fi.ModTime(), Format: tar.FormatPAX}
	switch {
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := dir.Readlink(name)
		if err != nil {
			return err
		}
		h.Typeflag, h.Linkname = tar.TypeSymlink, target
		return tw.WriteHeader(h)
	case fi.Mode().IsRegular():
		f, err := openSame(dir, name, fi)
		if err != nil {
			return err
		}
		defer f.Close()
		h.Typeflag, h.Size = tar.TypeReg, fi.Size()
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		_, err = io.Copy(tw, f)
		return err
	case fi.IsDir():
		h.Typeflag = tar.TypeDir
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		sub, err := openRoot(dir, name, fi)
		if err != nil {
			return err
		}
		defer sub.Close()
		d, err := sub.Open(".")
		if err != nil {
			return err
		}
		names, err := d.Readdirnames(-1)
		d.Close()
		if err != nil {
			return err
		}
		slices.Sort(names)
		for _, n := range names {
			info, err := sub.Lstat(n)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if err := addTree(tw, sub, n, rel+"/"+n, info); err != nil {
				return err
			}
		}
		return nil
	}
	return fmt.Errorf("%s is %s; the rollback keeps only files, directories, and symbolic links", path.Join(dir.Name(), name), kind(fi))
}

// Restore puts back the saved paths in reverse order, runs systemctl
// daemon-reload when it put back a path in /etc/systemd, restarts an active
// ssh.socket when it put back sshd's config, and loads the firewall again
// when it put back its file. It restores every
// path it can and returns the errors.
func Restore(ctx context.Context, saved []Saved) error {
	var errs []error
	for _, s := range slices.Backward(saved) {
		if err := restore(s); err != nil {
			errs = append(errs, fmt.Errorf("put back %s: %w", s.Path, err))
		}
	}
	l, err := afterRestore(ctx, saved)
	if err != nil {
		errs = append(errs, err)
	}
	if l.reload {
		if _, err := run(ctx, "systemctl", "daemon-reload"); err != nil {
			errs = append(errs, err)
		}
	}
	if l.socket {
		if err := restartSSHSocket(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if l.firewall {
		if err := loadFirewall(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// loads are the commands that a restore runs after it puts back the paths.
type loads struct {
	reload, socket, firewall bool
}

func afterRestore(ctx context.Context, saved []Saved) (loads, error) {
	var l loads
	var err error
	if slices.ContainsFunc(saved, func(s Saved) bool { return SSHDConfig(s.Path) }) {
		l.socket, err = sshSocketUp(ctx)
	}
	l.reload = reloads(saved) || l.socket
	l.firewall = loadsFirewall(saved)
	return l, err
}

// AfterRestore returns the commands that Restore runs after it puts back
// saved, as plan lines.
func AfterRestore(ctx context.Context, saved []Saved) ([]string, error) {
	l, err := afterRestore(ctx, saved)
	var out []string
	if l.reload {
		out = append(out, "daemon-reload")
	}
	if l.socket {
		out = append(out, SSHSocketRestart)
	}
	if l.firewall {
		out = append(out, "load the firewall rules")
	}
	return out, err
}

func restore(s Saved) error {
	dir, missing, err := openParent(s.Path)
	if err != nil {
		return err
	}
	defer dir.Close()
	name := path.Base(s.Path)
	if s.Missing {
		if len(missing) > 0 {
			return nil
		}
		return dir.RemoveAll(name)
	}
	if len(missing) > 0 {
		sub, err := mkdirs(dir, missing)
		if err != nil {
			return err
		}
		defer sub.Close()
		dir = sub
	}
	if s.Dir != nil {
		return restoreDir(dir, name, *s.Dir)
	}
	return extract(dir, name, s.Archive)
}

// RemoveEmptyDir removes the directory p when it is empty. It reports whether
// p is gone, also when it was gone before.
func RemoveEmptyDir(p string) (bool, error) {
	dir, missing, err := openParent(p)
	if err != nil {
		return false, err
	}
	defer dir.Close()
	if len(missing) > 0 {
		return true, nil
	}
	name := path.Base(p)
	fi, err := dir.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || !fi.IsDir() {
		return false, err
	}
	err = dir.Remove(name)
	// Linux reports ENOTEMPTY, other systems also EEXIST.
	if errors.Is(err, syscall.ENOTEMPTY) || errors.Is(err, syscall.EEXIST) {
		return false, nil
	}
	return err == nil, err
}

// restoreDir puts back the owner, group, and mode of the directory name.
func restoreDir(dir *os.Root, name string, a Attrs) error {
	fi, err := dir.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.IsDir():
		sub, err := openRoot(dir, name, fi)
		if err != nil {
			return err
		}
		defer sub.Close()
		return setRootAttrs(sub, a.UID, a.GID, a.Mode)
	default:
		if err := dir.RemoveAll(name); err != nil {
			return err
		}
	}
	sub, err := mkdir(dir, name, a.UID, a.GID, a.Mode)
	if err != nil {
		return err
	}
	return sub.Close()
}

// extract unpacks the tree in the tar file archive under a temporary name in
// dir, and then moves it to name.
func extract(dir *os.Root, name, archive string) error {
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	tmp := ".winch-" + rand.Text()
	defer dir.RemoveAll(tmp) //nolint:errcheck // after the rename, nothing is left to remove
	tr := tar.NewReader(f)
	var dirs []*tar.Header
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		h.Name = tmp + strings.TrimPrefix(h.Name, name)
		if err := extractEntry(dir, h, tr); err != nil {
			return err
		}
		if h.Typeflag == tar.TypeDir {
			dirs = append(dirs, h)
		}
	}
	for _, h := range slices.Backward(dirs) {
		if err := dir.Chown(h.Name, h.Uid, h.Gid); err != nil {
			return err
		}
		if err := dir.Chmod(h.Name, fileMode(uint32(h.Mode))); err != nil {
			return err
		}
		if err := dir.Chtimes(h.Name, h.ModTime, h.ModTime); err != nil {
			return err
		}
	}
	fi, err := dir.Lstat(name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case fi.IsDir() || len(dirs) > 0:
		if err := dir.RemoveAll(name); err != nil {
			return err
		}
	}
	return dir.Rename(tmp, name)
}

func extractEntry(dir *os.Root, h *tar.Header, r io.Reader) error {
	switch h.Typeflag {
	case tar.TypeDir:
		return dir.Mkdir(h.Name, 0o700)
	case tar.TypeSymlink:
		if err := dir.Symlink(h.Linkname, h.Name); err != nil {
			return err
		}
		return dir.Lchown(h.Name, h.Uid, h.Gid)
	case tar.TypeReg:
		err := writeFile(dir, h.Name, r, h.Uid, h.Gid, uint32(h.Mode), nil)
		if err != nil {
			return err
		}
		return dir.Chtimes(h.Name, h.ModTime, h.ModTime)
	}
	return fmt.Errorf("%s has the unknown entry type %q", h.Name, h.Typeflag)
}

// reloads reports whether systemd must read its unit files again after a
// restore of saved.
func reloads(saved []Saved) bool {
	return slices.ContainsFunc(saved, func(s Saved) bool { return strings.HasPrefix(s.Path, "/etc/systemd/") })
}

// SSHSocket reports whether a step that changes touches needs a restart of
// ssh.socket: it changes sshd's config, and ssh.socket is active. The
// sshd-socket-generator writes the Port and ListenAddress of sshd's config
// into ssh.socket at daemon-reload. A socket that failed, for example on a
// port that another program holds, counts as active.
func SSHSocket(ctx context.Context, touches []Touch) (bool, error) {
	if !slices.ContainsFunc(touches, func(t Touch) bool { return SSHDConfig(t.Path) }) {
		return false, nil
	}
	return sshSocketUp(ctx)
}

// SSHSocketRestart is the plan line of a change of sshd's config that
// restarts ssh.socket, and with it sshd, under the access check.
const SSHSocketRestart = "restart ssh.socket"

// SSHSocketNote returns the plan line of a checked change of sshd's config
// that restarts ssh.socket.
func SSHSocketNote(m Module, res Result) string {
	if sameListen(m, res) {
		return "restarts ssh.socket, which winch connects to"
	}
	return "changes the ports of ssh.socket, which winch connects to"
}

// sameListen reports whether a change keeps the lines of a file that set the
// ports. A change with an unknown old or new content can change them.
func sameListen(m Module, res Result) bool {
	var lines []string
	switch m := m.(type) {
	case *File:
		if m.Absent || m.fromHost() || !sshdFile(m.Path) {
			return false
		}
		// The check shows no old content when the content stays.
		if res.Old == nil && res.OldReason == "" {
			return true
		}
		// A replaced link or directory shows an empty old content.
		if res.Action == Modify && res.Old != nil && *res.Old == "" {
			return false
		}
		lines = m.Listens
		if m.Data != nil {
			lines = listens(string(m.Data))
		}
	case *Line:
		if !sshdFile(m.Path) {
			return false
		}
		text, _ := m.Text()
		lines = listens(string(text))
	default:
		return false
	}
	return res.Old != nil && slices.Equal(listens(*res.Old), lines)
}

// listens returns the Port, ListenAddress, and Include lines of sshd's
// config, with their words split as sshd splits them. An Include can bring
// in a Port.
func listens(config string) []string {
	var out []string
	for line := range strings.Lines(config) {
		words := strings.Fields(strings.ReplaceAll(line, "=", " "))
		if len(words) > 0 && slices.ContainsFunc([]string{"Port", "ListenAddress", "Include"}, func(k string) bool { return strings.EqualFold(words[0], k) }) {
			out = append(out, strings.ToLower(words[0])+" "+strings.Join(words[1:], " "))
		}
	}
	return out
}

func sshSocketUp(ctx context.Context) (bool, error) {
	u, err := showUnit(ctx, "ssh.socket")
	if err != nil {
		return false, err
	}
	return u.up() || u.active == "failed", nil
}

// RestartSSHSocket makes ssh.socket listen as sshd's config says.
func RestartSSHSocket(ctx context.Context) error {
	if _, err := run(ctx, "systemctl", "daemon-reload"); err != nil {
		return err
	}
	return restartSSHSocket(ctx)
}

func restartSSHSocket(ctx context.Context) error {
	// A restart of ssh.socket starts ssh.service twice. A few restarts in a
	// row, such as a change and its rollback, reach the start limit of
	// ssh.service, 5 starts in 10 seconds. Then ssh.socket fails and closes
	// every port. reset-failed resets the counter.
	if _, err := run(ctx, "systemctl", "reset-failed", "ssh.service", "ssh.socket"); err != nil {
		return err
	}
	_, err := run(ctx, "systemctl", "restart", "ssh.socket")
	return err
}

// SSHDConfig reports whether p is sshd's config: a file of sshd, or a unit
// file or drop-in of ssh.service or ssh.socket.
func SSHDConfig(p string) bool {
	rest, ok := strings.CutPrefix(p, unitDir+"/")
	if !ok {
		return sshdFile(p)
	}
	unit, _, _ := strings.Cut(rest, "/")
	return SSHPair(strings.TrimSuffix(unit, ".d")) != ""
}

// sshdFile reports whether p is sshd_config, sshd_config.d, or a file in it.
func sshdFile(p string) bool {
	return p == "/etc/ssh/sshd_config" || p == "/etc/ssh/sshd_config.d" || strings.HasPrefix(p, "/etc/ssh/sshd_config.d/")
}
