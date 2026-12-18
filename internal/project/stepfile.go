package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	tpl "github.com/davidklassen/expr-template"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/yamlx"
)

// fileArgs are the arguments of each module that name a file of the project.
var fileArgs = map[string][]string{
	"file": {"template", "source"},
	"repo": {"key"},
	"unit": {"source"},
}

// stepFile is a file that a step names or can name, read at load.
type stepFile struct {
	data       []byte
	executable bool
	// asTemplate is true when a template argument can name the file. Then
	// tmpl is its template, or err says why it does not parse. reported is
	// true when the load returned err.
	asTemplate bool
	tmpl       *template
	err        error
	reported   bool
}

// stepFiles are the files that the steps name or can name, by path: from the
// project directory, or absolute. Nothing adds a file after load.
type stepFiles struct {
	dir    string
	byPath map[string]*stepFile
}

// stepPath returns the path of name, which a step in the file from names:
// from the project directory, or absolute.
func stepPath(from, name string) string {
	if filepath.IsAbs(name) {
		return filepath.Clean(name)
	}
	return filepath.Join(filepath.Dir(from), name)
}

func readRegular(path string) ([]byte, bool, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, false, err
	}
	if info.IsDir() {
		return nil, false, syscall.EISDIR
	}
	if !info.Mode().IsRegular() {
		return nil, false, errors.New("not a regular file")
	}
	data, err := os.ReadFile(path)
	return data, info.Mode()&0o111 != 0, err
}

// read reads the file at path once. It returns nil for a file that it cannot
// read; get reports the cause.
func (s *stepFiles) read(path string) *stepFile {
	if f, ok := s.byPath[path]; ok {
		return f
	}
	data, executable, err := readRegular(projectPath(s.dir, path))
	if err != nil {
		return nil
	}
	f := &stepFile{data: data, executable: executable}
	s.byPath[path] = f
	return f
}

// file returns the file name that the step names, as read at load. A step
// gets only a file that its own arguments can name.
func (st *Step) file(name string, asTemplate bool) (*stepFile, error) {
	s, from := st.files, st.Pos.File
	path := stepPath(from, name)
	if st.named[path] {
		return s.byPath[path], nil
	}
	_, _, err := readRegular(projectPath(s.dir, path))
	switch {
	case err == nil:
		return nil, fmt.Errorf("winch did not read %s at load; a computed name gives only files below the directory that its text starts with, such as files/ for !tpl 'files/{{ item }}'", path)
	case errors.Is(err, fs.ErrNotExist) && !filepath.IsAbs(name):
		// Before a path started at the directory of its file, winch added
		// this directory.
		moved := filepath.Join("files", name)
		if asTemplate {
			moved = filepath.Join("templates", name)
		}
		if _, _, err := readRegular(projectPath(s.dir, stepPath(from, moved))); err == nil {
			return nil, fmt.Errorf("%s does not exist; write %s, a path from the directory of %s", path, moved, from)
		}
	}
	return nil, readError(path, err)
}

func readError(file string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("%s does not exist", file)
	case errors.Is(err, syscall.EISDIR):
		return fmt.Errorf("%s is a directory", file)
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		err = pe.Err
	}
	return fmt.Errorf("read %s: %w", file, err)
}

// named returns the paths of the files that the argument value v of st can
// name. exact is true when v or a literal loop names each one. Any other
// computed name can name the files that fit its text, below the directory that
// the text before the first {{ names. Every name fits an !expr.
func (l *loader) named(st Step, v *yamlx.Node) (paths []string, exact bool) {
	from := st.Pos.File
	if v.Tag == "" {
		if name, _ := v.Value.(string); name != "" {
			paths = []string{stepPath(from, name)}
		}
		return paths, true
	}
	if st.args == nil || st.args.computed[v] == nil {
		return nil, false
	}
	c := st.args.computed[v]
	if st.loop != nil && !c.data {
		if names, ok := loopNames(st.loop, c); ok {
			for _, name := range names {
				paths = append(paths, stepPath(from, name))
			}
			return paths, true
		}
	}
	var prefix string
	fits := regexp.MustCompile("")
	if c.tmpl != nil {
		fits = c.tmpl.namePattern()
		if nodes := c.tmpl.t.Nodes(); len(nodes) > 0 {
			if text, ok := nodes[0].(*tpl.TextNode); ok {
				prefix = text.Text[:strings.LastIndex(text.Text, "/")+1]
			}
		}
	}
	dir := stepPath(from, prefix)
	// WalkDir does not follow a link at its root.
	root, err := filepath.EvalSymlinks(projectPath(l.dir, dir))
	if err != nil {
		return nil, false
	}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil && d != nil && d.IsDir():
			return fs.SkipDir
		case err != nil || d.IsDir():
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err == nil && fits.MatchString(prefix+rel) {
			paths = append(paths, filepath.Join(dir, rel))
		}
		return nil
	})
	return paths, false
}

// readFiles reads the files that the arguments n of st can name, and parses
// those of template. A file that does not parse is a load error when the
// step names it exactly. For any other file, the step fails at plan when it
// names the file: such a file can be no template at all.
func (l *loader) readFiles(st *Step, n *yamlx.Node) error {
	st.named = map[string]bool{}
	var errs []error
	noMode := st.Module == "file" && !slices.ContainsFunc(n.Pairs, func(p yamlx.Pair) bool { return p.Key == "mode" })
	for _, p := range n.Pairs {
		if !slices.Contains(fileArgs[st.Module], p.Key) {
			continue
		}
		paths, exact := l.named(*st, p.Value)
		for _, path := range paths {
			f := l.stepFiles.read(path)
			if f == nil {
				continue
			}
			st.named[path] = true
			switch p.Key {
			case "source":
				if exact && noMode && f.executable {
					l.warnings = append(l.warnings, yamlx.Errorf(p.Value.Pos, `source: %s is executable, but the step has no mode, so the host file gets 0644; set mode: "0755"`, path))
				}
			case "template":
				if !f.asTemplate {
					f.asTemplate = true
					f.tmpl, f.err = parseTemplate(path, f.data, scope{reads: &l.reads, reach: &l.reach})
				}
				if f.err != nil && exact && !f.reported {
					f.reported = true
					errs = append(errs, f.err)
				}
				if f.tmpl != nil {
					st.tmpls = append(st.tmpls, f.tmpl)
				}
			}
		}
	}
	return errors.Join(errs...)
}

// fileData sets the data of a file, unit, or repo step from its arguments m,
// and the template of a file step. It returns the warnings of a repo key.
// atLoad is false at plan.
func (st *Step) fileData(m module.Module, atLoad bool) ([]*yamlx.Error, error) {
	switch a := m.(type) {
	case *module.File:
		st.tmpl = nil
		switch {
		case a.Content != nil:
			a.Data = []byte(*a.Content)
		case a.Source != "":
			f, err := st.file(a.Source, false)
			if err != nil {
				return nil, yamlx.Errorf(a.SourcePos, "source: %v", err)
			}
			a.Data = f.data
		case a.Template != "":
			f, err := st.file(a.Template, true)
			if err != nil {
				return nil, yamlx.Errorf(a.TemplatePos, "template: %v", err)
			}
			// The load returns the error of a template once, in readFiles.
			if f.err != nil && !atLoad {
				return nil, f.err
			}
			if f.tmpl != nil && f.tmpl.item && st.loop == nil {
				return nil, yamlx.Errorf(a.TemplatePos, "template: %s reads item; %s", stepPath(st.Pos.File, a.Template), itemOutsideLoop)
			}
			st.tmpl = f.tmpl
		}
	case *module.Unit:
		switch {
		case a.Content != nil:
			a.Data = []byte(*a.Content)
		case a.Source != "":
			f, err := st.file(a.Source, false)
			if err != nil {
				return nil, yamlx.Errorf(a.SourcePos, "source: %v", err)
			}
			a.Data = f.data
		}
	case *module.Repo:
		var warnings []string
		var err error
		pos, prefix := a.KeyPos, "key: "
		switch {
		case a.KeyContent != nil:
			pos, prefix = a.KeyContentPos, ""
			warnings, err = a.SetKey("key_content", []byte(*a.KeyContent), time.Now())
		case a.Key != "":
			var f *stepFile
			if f, err = st.file(a.Key, false); err == nil {
				warnings, err = a.SetKey(stepPath(st.Pos.File, a.Key), f.data, time.Now())
			}
		}
		if err != nil {
			return nil, yamlx.Errorf(pos, "%s%v", prefix, err)
		}
		var out []*yamlx.Error
		for _, w := range warnings {
			out = append(out, yamlx.Errorf(pos, "%s%s", prefix, w))
		}
		return out, nil
	}
	return nil, nil
}

// stepTemplates returns the templates that steps can name, in the order of
// their files.
func stepTemplates(steps []Step) []*template {
	var out []*template
	for _, st := range steps {
		for _, t := range st.tmpls {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	slices.SortFunc(out, func(a, b *template) int { return strings.Compare(a.file, b.file) })
	return out
}
