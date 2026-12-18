package module

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
)

// tree is a file, or a directory with its content, at the path of a step of
// another kind.
type tree struct {
	dir         bool
	files, dirs int
}

// check returns the plan line that removes t, or the error of a step without
// replace: true.
func (t tree) check(p string, replace, sourced bool) (string, error) {
	if !replace {
		return "", fmt.Errorf("%s is %s; %s", p, t, replaceFix(sourced))
	}
	if !t.dir {
		return "remove file " + p, nil
	}
	return "remove directory " + p + ": " + t.counts(), nil
}

// replaceFix is the fix for a path of another kind. sourced is true for a
// step of a source directory, which cannot have replace.
func replaceFix(sourced bool) string {
	if sourced {
		return "a dir step with source does not replace it: remove it on the host"
	}
	return "add replace: true to remove it"
}

func (t tree) counts() string {
	return count(t.files, "file", "files") + ", " + count(t.dirs, "directory", "directories")
}

func (t tree) String() string {
	if !t.dir {
		return "a file"
	}
	var parts []string
	if t.files > 0 {
		parts = append(parts, count(t.files, "file", "files"))
	}
	if t.dirs > 0 {
		parts = append(parts, count(t.dirs, "directory", "directories"))
	}
	if len(parts) == 0 {
		return "an empty directory"
	}
	return "a directory with " + strings.Join(parts, " and ")
}

func count(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

// checkReplace checks the file or directory fi at name in dir, which a step
// of another kind replaces, and returns the plan line that removes it. p is
// the path of name in the step.
func checkReplace(dir *os.Root, name, p string, fi fs.FileInfo, replace, sourced bool) (string, error) {
	t, err := walkTree(dir, name, p, fi)
	if err != nil {
		return "", err
	}
	return t.check(p, replace, sourced)
}

// walkTree counts the file or directory fi at name in dir with its content.
// It fails on a mount point or a flag that stops the removal. p is the path
// of name in the step.
func walkTree(dir *os.Root, name, p string, fi fs.FileInfo) (tree, error) {
	if err := noMount(dir, name, fi, p); err != nil {
		return tree{}, err
	}
	if err := noFlags(dir, name, fi, p); err != nil || !fi.IsDir() {
		return tree{}, err
	}
	return countEntries(dir, name, fi, p, -1, -1)
}

// countEntries counts the entries that walkOwners visits, and fails on a
// flag that stops a change of one.
func countEntries(dir *os.Root, name string, fi fs.FileInfo, p string, uid, gid int) (tree, error) {
	t := tree{dir: true}
	err := walkOwners(dir, name, fi, uid, gid, func(sub *os.Root, name, rel string, info fs.FileInfo) error {
		if info.IsDir() {
			t.dirs++
		} else {
			t.files++
		}
		return noFlags(sub, name, info, path.Join(p, rel))
	})
	return t, err
}

// noFlags fails when the file or directory fi at name in dir has the immutable
// or append-only flag. Apply cannot change or remove it.
func noFlags(dir *os.Root, name string, fi fs.FileInfo, p string) error {
	if !fi.Mode().IsRegular() && !fi.IsDir() {
		return nil
	}
	f, err := openSame(dir, name, fi)
	if err != nil {
		return err
	}
	defer f.Close()
	flags, err := inodeFlags(f)
	switch {
	case err != nil:
		return fmt.Errorf("read the flags of %s: %w", p, err)
	case flags&fsImmutableFl != 0:
		return fmt.Errorf("%s is immutable; chattr -i removes the flag", p)
	case flags&fsAppendFl != 0:
		return fmt.Errorf("%s is append-only; chattr -a removes the flag", p)
	}
	return nil
}

// noFlagsAt fails when one of the files at paths has the immutable or
// append-only flag. It skips a file that does not exist.
func noFlagsAt(paths ...string) error {
	for _, p := range paths {
		dir, missing, err := openParent(p)
		if err != nil {
			return err
		}
		fi, ok, err := lstat(dir, path.Base(p), missing)
		if ok {
			err = noFlags(dir, path.Base(p), fi, p)
		}
		dir.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// The inode flags of chattr +a and +i.
const (
	fsImmutableFl = 0x10
	fsAppendFl    = 0x20
)
