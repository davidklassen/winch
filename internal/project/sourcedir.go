package project

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/yamlx"
)

// sourceEntry is a file or a directory in the source directory of a dir
// step, by its path there.
type sourceEntry struct {
	rel string
	dir bool
}

// sourceEntries returns the files and directories in the directory root, at
// any depth, in name order. A directory comes before its entries. It skips an
// entry whose name fits a pattern of exclude, and follows symbolic links.
// root is a path from the project directory dir, or absolute.
func sourceEntries(dir, root string, exclude []string) ([]sourceEntry, error) {
	top, err := os.Stat(projectPath(dir, root))
	if err != nil {
		return nil, readError(root, err)
	}
	if !top.IsDir() {
		return nil, fmt.Errorf("%s is a file, not a directory", root)
	}
	var out []sourceEntry
	excluded := false
	var walk func(rel string, above []fs.FileInfo) error
	walk = func(rel string, above []fs.FileInfo) error {
		entries, err := os.ReadDir(projectPath(dir, filepath.Join(root, rel)))
		if err != nil {
			return readError(filepath.Join(root, rel), err)
		}
		for _, en := range entries {
			sub := filepath.Join(rel, en.Name())
			name := filepath.Join(root, sub)
			if slices.ContainsFunc(exclude, func(pattern string) bool {
				ok, _ := path.Match(pattern, en.Name())
				return ok
			}) {
				excluded = true
				continue
			}
			if strings.ContainsFunc(en.Name(), unicode.IsControl) {
				return fmt.Errorf("the name of %q has a control character", name)
			}
			info, err := os.Stat(projectPath(dir, name))
			if err != nil {
				return readError(name, err)
			}
			switch {
			case info.IsDir():
				if slices.ContainsFunc(above, func(a fs.FileInfo) bool { return os.SameFile(a, info) }) {
					return fmt.Errorf("%s holds itself through a symbolic link", name)
				}
				out = append(out, sourceEntry{sub, true})
				if err := walk(sub, append(above, info)); err != nil {
					return err
				}
			case info.Mode().IsRegular():
				out = append(out, sourceEntry{sub, false})
			default:
				return fmt.Errorf("%s is not a regular file or a directory", name)
			}
		}
		return nil
	}
	if err := walk("", []fs.FileInfo{top}); err != nil {
		return nil, err
	}
	switch {
	case len(out) == 0 && excluded:
		return nil, fmt.Errorf("exclude skips every entry of %s", root)
	case len(out) == 0:
		return nil, fmt.Errorf("%s is empty", root)
	}
	return out, nil
}

// readSourceDir reads the files in the source directory of the dir step st
// with the arguments n, when the name of the directory and exclude are
// static. exclude are the patterns of a static exclude.
func (l *loader) readSourceDir(st *Step, n *yamlx.Node, exclude []string) error {
	p := find(n, []string{"source"})
	if p == nil {
		return nil
	}
	names, static := staticNames(st, p.Value)
	if ex := find(n, []string{"exclude"}); ex != nil && findTag(ex.Value) != nil {
		static = false
	}
	if !static {
		return nil
	}
	st.sources = map[string][]sourceEntry{}
	for _, name := range names {
		root := stepPath(st.Pos.File, name)
		entries, err := sourceEntries(l.stepFiles.dir, root, exclude)
		if err != nil {
			return yamlx.Errorf(p.Value.Pos, "source: %v", err)
		}
		st.sources[root] = entries
		for _, en := range entries {
			if en.dir {
				continue
			}
			path := stepPath(st.Pos.File, filepath.Join(name, en.rel))
			f := l.stepFiles.read(path)
			if f == nil {
				if _, _, err := st.file(nil, "source", filepath.Join(name, en.rel)); err != nil {
					return yamlx.Errorf(p.Value.Pos, "source: %v", err)
				}
				continue
			}
			f.inDir = true
			st.named[path] = true
		}
	}
	return nil
}

// sourceSteps returns the steps of s, a dir step with source that st gives
// for the host of e: the dir step of the path, then a step for each entry of
// the source directory.
func (st Step) sourceSteps(e *Env, s Step) ([]Step, error) {
	d := s.Args.(*module.Dir)
	root := stepPath(st.Pos.File, d.Source)
	entries, ok := st.sources[root]
	if !ok {
		var err error
		if entries, err = sourceEntries(st.files.dir, root, d.Exclude); err != nil {
			return nil, yamlx.Errorf(d.SourcePos, "source: %v", err)
		}
	}
	files := make([]*stepFile, len(entries))
	for i, en := range entries {
		if en.dir {
			continue
		}
		var err error
		if files[i], _, err = st.file(e, "source", filepath.Join(d.Source, en.rel)); err != nil {
			return nil, yamlx.Errorf(d.SourcePos, "source: %v", err)
		}
	}
	modules := func(d *module.Dir) []module.Module {
		top := *d
		top.Source, top.Exclude, top.Sourced = "", nil, true
		if d.Purge {
			top.KeepPatterns = slices.Concat(d.KeepPatterns, d.Exclude)
		}
		out := []module.Module{&top}
		for i, en := range entries {
			p := path.Join(d.Path, filepath.ToSlash(en.rel))
			if en.dir {
				sub := top
				sub.Path = p
				out = append(out, &sub)
				continue
			}
			f := &module.File{Path: p, Data: files[i].data, Owner: d.Owner, Group: d.Group, Sourced: true}
			if files[i].executable {
				f.Mode = "0755"
			}
			out = append(out, f)
		}
		return out
	}
	real := modules(d)
	var shown []module.Module
	if s.masked != nil {
		shown = modules(s.masked.Args.(*module.Dir))
	}
	out := make([]Step, len(real))
	for i, m := range real {
		c := s
		c.Args = m
		if _, ok := m.(*module.File); ok {
			c.Module = "file"
		}
		if shown != nil {
			sh := *s.masked
			sh.Args, sh.Module = shown[i], c.Module
			c.masked = &sh
		}
		out[i] = c
	}
	tree := out[0]
	for i := range out {
		out[i].Tree = &tree
	}
	return out, nil
}
