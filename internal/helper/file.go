package helper

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Info is what is at a path. A link is not followed.
type Info struct {
	Kind         string // "" when nothing is there, or file, directory, link, or other
	Owner, Group string // the names, or the numbers when they have no name
	UID, GID     int
	Mode         string // four octal digits, such as 0644
}

// File is a file to write. With Attrs, the content stays, and only the
// Owner, Group, and Mode that are not empty are set.
type File struct {
	Path         string
	Content      []byte
	Attrs        bool
	Owner, Group string // a name or a number
	Mode         string // octal digits
	// Validate is a command that runs with the new file in place. When it
	// fails, the helper restores the old file.
	Validate string
	Limit    time.Duration
	// Private creates the missing directories of the path with mode 0700
	// instead of 0755.
	Private bool
}

// winch shows these errors together with the value of the step's field.
// The helper's own error texts never contain a value from a request,
// because the value can be a secret.
var (
	ErrNoUser  = errors.New("the host has no such user")
	ErrNoGroup = errors.New("the host has no such group")
	ErrNoDir   = errors.New("the directory does not exist")
	ErrNotDir  = errors.New("not a directory")
	ErrLimit   = errors.New("timed out")
	ErrEnded   = errors.New("stopped because the winch helper on the host was killed")
	ErrLink    = errors.New("the path contains a symbolic link that a non-root user can change")
	// ErrInterrupted is the error of a command that a Cancel request
	// stopped.
	ErrInterrupted = errors.New("interrupted")
)

var (
	errDangling = errors.New("dangling symbolic link in the path")
	errChanged  = errors.New("the path changed while it was being read")
)

// known lists the errors that a reply carries as their index in this
// slice. New ones go at the end.
var known = []error{nil, ErrNoUser, ErrNoGroup, ErrNoDir, ErrNotDir, ErrLimit, ErrLink, ErrEnded, ErrInterrupted}

func (r *Reply) fail(err error) {
	if err == nil {
		return
	}
	r.Err = err.Error()
	r.Known = max(0, slices.IndexFunc(known, func(k error) bool { return k != nil && errors.Is(err, k) }))
}

// ValidateError is the error of a Validate command that could not start
// or did not exit on its own.
type ValidateError struct {
	Err error
}

func (e *ValidateError) Error() string { return "validate: " + e.Err.Error() }

func (e *ValidateError) Unwrap() error { return e.Err }

func (r *Reply) Error() error {
	if r.Err == "" {
		return nil
	}
	err := errors.New(r.Err)
	if r.Known > 0 && r.Known < len(known) {
		err = known[r.Known]
	}
	if r.Validate {
		return &ValidateError{Err: err}
	}
	return err
}

// cause returns the error without the path of the request.
func cause(err error) error {
	if e, ok := errors.AsType[*fs.PathError](err); ok {
		return e.Err
	}
	if e, ok := errors.AsType[*os.LinkError](err); ok {
		return e.Err
	}
	return err
}

// parent is the open directory that holds a path, and the name of the
// path in that directory. The requests work on the open directory, so
// that a user of the host cannot swap a directory of the path for a
// symbolic link in between.
type parent struct {
	dir   *os.Root // nil when the directory does not exist
	name  string
	below bool // the path is below a file
}

func (p *parent) close() {
	if p.dir != nil {
		p.dir.Close()
	}
}

func split(path string) []string {
	return strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
}

// rootOnly reports whether only root can create a name in the directory.
func rootOnly(dir *os.File) (bool, error) {
	fi, err := dir.Stat()
	if err != nil {
		return false, cause(err)
	}
	return fi.Sys().(*syscall.Stat_t).Uid == 0 && fi.Mode().Perm()&0o022 == 0, nil
}

// openParent opens the directory that holds path. The directory part of
// path must be clean. It follows a symbolic link only when the link is in
// a directory that only root can write. When dirMode is not 0, it creates
// the missing directories with that mode, owned by root.
func openParent(path string, dirMode uint32) (*parent, error) {
	dir, name := filepath.Split(path)
	if name == "" {
		name = "."
	}
	p := &parent{name: name}
	parts := split(dir)
	// parts[:must] come from the target of a symbolic link, so they
	// have to exist.
	must := 0
	for range 40 {
		target, err := p.walk(parts, must, dirMode)
		if err != nil {
			p.close()
			return nil, err
		}
		if target == nil {
			return p, nil
		}
		parts, must = target.parts, target.must
	}
	p.close()
	return nil, errors.New("too many levels of symbolic links")
}

// link is the path that the walk continues with after it meets a symbolic link.
type link struct {
	parts []string
	must  int
}

func (p *parent) walk(parts []string, must int, dirMode uint32) (*link, error) {
	cur, err := os.OpenRoot("/")
	if err != nil {
		return nil, cause(err)
	}
	keep := false
	defer func() {
		if !keep {
			cur.Close()
		}
	}()
	for i, part := range parts {
		fi, err := cur.Lstat(part)
		created := false
		if errors.Is(err, fs.ErrNotExist) {
			switch {
			case i < must:
				return nil, errDangling
			case dirMode == 0:
				return nil, nil
			}
			if err := cur.Mkdir(part, 0o700); err != nil {
				return nil, cause(err)
			}
			created = true
			fi, err = cur.Lstat(part)
		}
		if err != nil {
			return nil, cause(err)
		}
		here, err := cur.Open(".")
		if err != nil {
			return nil, cause(err)
		}
		safe, err := rootOnly(here)
		here.Close()
		if err != nil {
			return nil, err
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0 && !safe:
			return nil, ErrLink
		case fi.Mode()&fs.ModeSymlink != 0:
			target, err := cur.Readlink(part)
			if err != nil {
				return nil, cause(err)
			}
			if !filepath.IsAbs(target) {
				target = "/" + strings.Join(parts[:i], "/") + "/" + target
			}
			to := split(filepath.Clean(target))
			return &link{parts: append(to, parts[i+1:]...), must: len(to)}, nil
		case !fi.IsDir() && dirMode == 0:
			// A path below a file does not exist.
			p.below = true
			return nil, nil
		case !fi.IsDir():
			return nil, syscall.ENOTDIR
		}
		next, err := cur.OpenRoot(part)
		if err != nil {
			return nil, cause(err)
		}
		d, err := next.Open(".")
		if err == nil {
			var opened fs.FileInfo
			if opened, err = d.Stat(); err == nil && !os.SameFile(fi, opened) {
				err = errChanged
			}
			// A user of the host can put a directory of their own in the
			// place of the new one. They cannot make one that root owns.
			if err == nil && created && int(opened.Sys().(*syscall.Stat_t).Uid) != os.Geteuid() {
				err = errChanged
			}
			if err == nil && created {
				// A new directory inherits the group of a parent that has the
				// setgid bit, so the helper sets its own user and group,
				// which are root.
				if err = d.Chown(os.Geteuid(), os.Getegid()); err == nil {
					err = syscall.Fchmod(int(d.Fd()), dirMode)
				}
			}
			d.Close()
		}
		if err != nil {
			next.Close()
			return nil, cause(err)
		}
		cur.Close()
		cur = next
	}
	keep = true
	p.dir = cur
	return nil, nil
}

func describe(fi fs.FileInfo) Info {
	st := fi.Sys().(*syscall.Stat_t)
	info := Info{Kind: "other", UID: int(st.Uid), GID: int(st.Gid), Mode: fmt.Sprintf("%04o", st.Mode&0o7777)}
	switch {
	case fi.Mode().IsRegular():
		info.Kind = "file"
	case fi.IsDir():
		info.Kind = "directory"
	case fi.Mode()&fs.ModeSymlink != 0:
		info.Kind = "link"
	}
	info.Owner, info.Group = strconv.Itoa(info.UID), strconv.Itoa(info.GID)
	if u, err := user.LookupId(info.Owner); err == nil {
		info.Owner = u.Username
	}
	if g, err := user.LookupGroupId(info.Group); err == nil {
		info.Group = g.Name
	}
	return info
}

// openDir opens the working directory of a command. It follows symbolic
// links by the rule of openParent.
func openDir(path string) (*os.File, error) {
	p, err := openParent(path+"/.", 0)
	if err != nil {
		return nil, err
	}
	defer p.close()
	switch {
	case p.below:
		return nil, ErrNotDir
	case p.dir == nil:
		return nil, ErrNoDir
	}
	d, err := p.dir.Open(".")
	return d, cause(err)
}

func stat(path string) (Info, error) {
	p, err := openParent(path, 0)
	if err != nil || p.dir == nil {
		return Info{}, err
	}
	defer p.close()
	fi, err := p.dir.Lstat(p.name)
	if errors.Is(err, fs.ErrNotExist) {
		return Info{}, nil
	}
	if err != nil {
		return Info{}, cause(err)
	}
	return describe(fi), nil
}

// open opens the regular file p.name in p.dir. It does not follow
// a symbolic link.
func (p *parent) open() (*os.File, error) {
	if p.dir == nil {
		return nil, syscall.ENOENT
	}
	fi, err := p.dir.Lstat(p.name)
	if err != nil {
		return nil, cause(err)
	}
	if !fi.Mode().IsRegular() {
		return nil, errors.New("not a regular file")
	}
	// A pipe that took the place of the file must not block the helper.
	f, err := p.dir.OpenFile(p.name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, cause(err)
	}
	if opened, err := f.Stat(); err != nil || !os.SameFile(fi, opened) {
		f.Close()
		return nil, errChanged
	}
	return f, nil
}

func read(path string) ([]byte, error) {
	p, err := openParent(path, 0)
	if err != nil {
		return nil, err
	}
	defer p.close()
	f, err := p.open()
	if err != nil {
		return nil, err
	}
	defer f.Close()
	content, err := io.ReadAll(f)
	return content, cause(err)
}

func remove(path string) error {
	p, err := openParent(path, 0)
	if err != nil {
		return err
	}
	defer p.close()
	if p.dir == nil {
		return syscall.ENOENT
	}
	return cause(p.dir.Remove(p.name))
}

// userID returns the number of a user, given as a name or a number, or -1
// for "".
func userID(name string) (int, error) {
	if name == "" {
		return -1, nil
	}
	if id, err := strconv.Atoi(name); err == nil {
		return id, nil
	}
	u, err := user.Lookup(name)
	if err != nil {
		return 0, ErrNoUser
	}
	return strconv.Atoi(u.Uid)
}

func groupID(name string) (int, error) {
	if name == "" {
		return -1, nil
	}
	if id, err := strconv.Atoi(name); err == nil {
		return id, nil
	}
	g, err := user.LookupGroup(name)
	if err != nil {
		return 0, ErrNoGroup
	}
	return strconv.Atoi(g.Gid)
}

// setAttrs sets the owner, group, and mode of the open file to the ones
// that f names. An empty field of f leaves that attribute as it is.
func setAttrs(file *os.File, f File) error {
	uid, err := userID(f.Owner)
	if err != nil {
		return err
	}
	gid, err := groupID(f.Group)
	if err != nil {
		return err
	}
	fi, err := file.Stat()
	if err != nil {
		return cause(err)
	}
	mode := uint64(fi.Sys().(*syscall.Stat_t).Mode & 0o7777)
	if f.Mode != "" {
		if mode, err = strconv.ParseUint(f.Mode, 8, 12); err != nil {
			return fmt.Errorf("mode must be an octal number up to 7777")
		}
	}
	if uid >= 0 || gid >= 0 {
		if err := file.Chown(uid, gid); err != nil {
			return cause(err)
		}
	}
	// chown clears the setuid bits, so the mode comes last.
	return syscall.Fchmod(int(file.Fd()), uint32(mode))
}

// place writes the new file to f.Path. When f has a Validate command,
// place returns finish, and the caller must call it with the result of
// the command. finish keeps the new file when the command passed, and
// restores what was there before when it failed.
func place(f File) (finish func(passed bool) error, err error) {
	dirMode := uint32(0o755)
	switch {
	case f.Attrs:
		dirMode = 0
	case f.Private:
		dirMode = 0o700
	}
	p, err := openParent(f.Path, dirMode)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (func(bool) error, error) {
		p.close()
		return nil, cause(err)
	}
	if f.Attrs {
		file, err := p.open()
		if err != nil {
			return fail(err)
		}
		defer file.Close()
		if err := setAttrs(file, f); err != nil {
			return fail(err)
		}
		p.close()
		return nil, nil
	}
	tmp := "." + p.name + ".winch-" + rand.Text()
	file, err := p.dir.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fail(err)
	}
	_, err = file.Write(f.Content)
	if err == nil {
		err = setAttrs(file, f)
	}
	// Without the sync, a file that was renamed into place can be empty
	// after a power loss.
	if err == nil {
		err = file.Sync()
	}
	if cerr := file.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		p.dir.Remove(tmp) //nolint:errcheck // the write failed
		return fail(err)
	}
	if f.Validate == "" {
		if err := p.dir.Rename(tmp, p.name); err != nil {
			p.dir.Remove(tmp) //nolint:errcheck // the first error is returned
			return fail(err)
		}
		p.close()
		return nil, nil
	}

	// The old file gets a hard link, so that the path always holds the old
	// file or the new one.
	old, had := tmp+".old", true
	if err := p.dir.Link(p.name, old); errors.Is(err, fs.ErrNotExist) {
		had = false
	} else if err != nil {
		p.dir.Remove(tmp) //nolint:errcheck // the first error is returned
		return fail(err)
	}
	if err := p.dir.Rename(tmp, p.name); err != nil {
		p.dir.Remove(tmp) //nolint:errcheck // the first error is returned
		if had {
			p.dir.Remove(old) //nolint:errcheck // the first error is returned
		}
		return fail(err)
	}
	return func(passed bool) error {
		defer p.close()
		if passed && had {
			return cause(p.dir.Remove(old))
		}
		if passed {
			return nil
		}
		var err error
		if had {
			err = p.dir.Rename(old, p.name)
		} else {
			err = p.dir.Remove(p.name)
		}
		if err != nil {
			return fmt.Errorf("restore the old file: %w", cause(err))
		}
		return nil
	}, nil
}

func credential(name string) (*syscall.Credential, string, error) {
	u, err := user.Lookup(name)
	if err != nil {
		return nil, "", ErrNoUser
	}
	uid, _ := strconv.ParseUint(u.Uid, 10, 32)
	gid, _ := strconv.ParseUint(u.Gid, 10, 32)
	ids, err := u.GroupIds()
	if err != nil {
		return nil, "", err
	}
	c := &syscall.Credential{Uid: uint32(uid), Gid: uint32(gid)}
	for _, id := range ids {
		g, _ := strconv.ParseUint(id, 10, 32)
		c.Groups = append(c.Groups, uint32(g))
	}
	return c, u.HomeDir, nil
}
