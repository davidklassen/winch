package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/yamlx"
)

// fileArgs are the arguments of each module that name a file of the project.
var fileArgs = map[string][]string{
	"file": {"template", "source"},
	"repo": {"key"},
	"unit": {"source"},
}

// stepFile is a file that a step or an !include names.
type stepFile struct {
	data       []byte
	executable bool
	// inDir is true when the source directory of a dir step holds the file.
	inDir bool
	// asTemplate is true when a template argument names the file. Then tmpl
	// is its template, or err says why it does not parse. reported is true
	// when the load returned err.
	asTemplate bool
	tmpl       *template
	err        error
	reported   bool
	reads      []varRead
	// included is true when an !include names the file.
	included bool
}

// stepFiles are the files with a static name and the files of each !include,
// by path: from the project directory, or absolute. Nothing adds a file after
// load.
type stepFiles struct {
	dir    string
	byPath map[string]*stepFile
}

// planFiles are the files with a dynamic name that the steps of one host
// name, by path, and the warnings about them.
type planFiles struct {
	byPath   map[string]*stepFile
	warnings []*yamlx.Error
}

// PlanFiles returns the SHA-256 of each file with a dynamic name that the
// steps of the host named, by path, and the warnings about these files.
func (e *Env) PlanFiles() (map[string]string, []*yamlx.Error) {
	sums := map[string]string{}
	for path, f := range e.files.byPath {
		sum := sha256.Sum256(f.data)
		sums[path] = hex.EncodeToString(sum[:])
	}
	return sums, e.files.warnings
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
// read; file reports the cause.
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

// file returns the file name that the argument arg of the step names. A file
// with a static name comes from the load. The plan reads a file with a
// dynamic name once for the host of e, and dynamic is true. e is nil at load,
// where only a file that the load could not read comes here.
func (st *Step) file(e *Env, arg, name string) (f *stepFile, dynamic bool, err error) {
	s, from := st.files, st.Pos.File
	path := stepPath(from, name)
	if st.named[path] {
		return s.byPath[path], false, nil
	}
	if e != nil {
		f = e.files.byPath[path]
	}
	if f == nil {
		f = &stepFile{}
		f.data, f.executable, err = readRegular(projectPath(s.dir, path))
		if errors.Is(err, fs.ErrNotExist) && !filepath.IsAbs(name) {
			// Before a path started at the directory of its file, winch
			// added this directory.
			moved := filepath.Join("files", name)
			if arg == "template" {
				moved = filepath.Join("templates", name)
			}
			if _, _, movedErr := readRegular(projectPath(s.dir, stepPath(from, moved))); movedErr == nil {
				return nil, false, fmt.Errorf("%s does not exist; write %s, a path from the directory of %s", path, moved, from)
			}
		}
		if err != nil {
			return nil, false, readError(path, err)
		}
		if e != nil {
			e.files.byPath[path] = f
			// The load scanned a file that also has a static name.
			if s.byPath[path] == nil {
				kind := "source"
				switch {
				case arg == "template":
					kind = "template"
				case st.Module == "dir":
					kind = "source directory"
				}
				e.files.warnings = append(e.files.warnings, scanFile(path, kind, f.data)...)
			}
		}
	}
	if arg == "template" && !f.asTemplate {
		f.asTemplate = true
		f.tmpl, f.err = parseTemplate(path, f.data, scope{reads: new([]varRead), reach: new(reach)})
	}
	return f, e != nil, nil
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

// staticNames returns the names of the argument value v of st when the name
// is static: a literal, or a computed name with a literal loop that reads
// only item.
func staticNames(st *Step, v *yamlx.Node) ([]string, bool) {
	if v.Tag == "" {
		if name, _ := v.Value.(string); name != "" {
			return []string{name}, true
		}
		return nil, true
	}
	if st.args == nil || st.args.computed[v] == nil || st.loop == nil {
		return nil, false
	}
	if c := st.args.computed[v]; !c.data {
		return loopNames(st.loop, c)
	}
	return nil, false
}

// readFiles reads the files with a static name that the arguments n of st
// name, and parses those of template.
func (l *loader) readFiles(st *Step, n *yamlx.Node) error {
	st.named = map[string]bool{}
	var errs []error
	noMode := st.Module == "file" && find(n, []string{"mode"}) == nil
	for _, p := range n.Pairs {
		if !slices.Contains(fileArgs[st.Module], p.Key) {
			continue
		}
		names, static := staticNames(st, p.Value)
		if !static && p.Key == "template" {
			// The load does not know what a template with a dynamic name
			// reads.
			l.dynamicTemplate = true
			l.reach.all = true
		}
		for _, name := range names {
			path := stepPath(st.Pos.File, name)
			f := l.stepFiles.read(path)
			if f == nil {
				// fileData reports a literal name.
				if p.Value.Tag != "" {
					if _, _, err := st.file(nil, p.Key, name); err != nil {
						errs = append(errs, yamlx.Errorf(p.Value.Pos, "%s: %v", p.Key, err))
					}
				}
				continue
			}
			st.named[path] = true
			switch p.Key {
			case "source":
				if noMode && f.executable {
					l.warnings = append(l.warnings, yamlx.Errorf(p.Value.Pos, executableSource, path))
				}
			case "template":
				if !f.asTemplate {
					f.asTemplate = true
					f.tmpl, f.err = parseTemplate(path, f.data, scope{reads: &f.reads, reach: &l.reach})
				}
				l.reads = append(l.reads, f.reads...)
				if f.err != nil && !f.reported {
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

const executableSource = `source: %s is executable, but the step has no mode, so the host file gets 0644; set mode: "0755"`

// fileData sets the data of a file, unit, or repo step from its arguments m,
// and the template of a file step. It returns the warnings of a repo key with
// a static name. e is the data of the host at plan, and nil at load. For a
// file with a dynamic name, it makes the checks of the load, and adds the
// warnings to e.
func (st *Step) fileData(e *Env, m module.Module) ([]*yamlx.Error, error) {
	switch a := m.(type) {
	case *module.File:
		st.tmpl = nil
		switch {
		case a.Content != nil:
			a.Data = []byte(*a.Content)
		case a.Source != "":
			f, dynamic, err := st.file(e, "source", a.Source)
			if err != nil {
				return nil, yamlx.Errorf(a.SourcePos, "source: %v", err)
			}
			a.Data = f.data
			if dynamic && f.executable && find(st.args.node, []string{"mode"}) == nil {
				e.files.warnings = append(e.files.warnings, yamlx.Errorf(a.SourcePos, executableSource, stepPath(st.Pos.File, a.Source)))
			}
		case a.Template != "":
			f, dynamic, err := st.file(e, "template", a.Template)
			if err != nil {
				return nil, yamlx.Errorf(a.TemplatePos, "template: %v", err)
			}
			// The load returns the error of a template once, in readFiles.
			if f.err != nil && e != nil {
				return nil, f.err
			}
			if f.tmpl != nil && f.tmpl.item && st.loop == nil {
				return nil, yamlx.Errorf(a.TemplatePos, "template: %s reads item; %s", stepPath(st.Pos.File, a.Template), itemOutsideLoop)
			}
			st.tmpl = f.tmpl
			if dynamic {
				if err := st.dynamicTemplate(e, a, f.tmpl); err != nil {
					return nil, err
				}
			}
		}
	case *module.Unit:
		switch {
		case a.Content != nil:
			a.Data = []byte(*a.Content)
		case a.Source != "":
			f, _, err := st.file(e, "source", a.Source)
			if err != nil {
				return nil, yamlx.Errorf(a.SourcePos, "source: %v", err)
			}
			a.Data = f.data
		}
	case *module.Repo:
		var warnings []string
		var err error
		var dynamic bool
		pos, prefix := a.KeyPos, "key: "
		switch {
		case a.KeyContent != nil:
			pos, prefix = a.KeyContentPos, ""
			warnings, err = a.SetKey("key_content", []byte(*a.KeyContent), time.Now())
		case a.Key != "":
			var f *stepFile
			if f, dynamic, err = st.file(e, "key", a.Key); err == nil {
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
		if dynamic {
			e.files.warnings = append(e.files.warnings, out...)
			return nil, nil
		}
		return out, nil
	}
	return nil, nil
}

// dynamicTemplate makes the checks of the load for t, the template with a
// dynamic name of the file step st with the arguments a, on the host of e:
// the match() patterns, a value for each variable that t reads, and the
// warning for a secret in a file that others can read. It evaluates the
// defaults that t reads.
func (st *Step) dynamicTemplate(e *Env, a *module.File, t *template) error {
	p := e.others.p
	if err := errors.Join(matchErrors(p.Inventory, t.matches)...); err != nil {
		return err
	}
	if err := p.evalDefaults(e, t.reads, a.TemplatePos); err != nil {
		return err
	}
	if e.parent != nil {
		if err := p.evalDefaults(e.parent, p.unchanged(e, e.step), a.TemplatePos); err != nil {
			return err
		}
	}
	// The load warned when the loop of the step reads a secret.
	if st.open != nil && slices.ContainsFunc(st.open.reads, p.secretRead) {
		return nil
	}
	values := slices.Concat(t.values, t.peerReads)
	if open := openContent(*st, a, st.args.node, values); open != nil && slices.ContainsFunc(values, p.secretRead) {
		e.files.warnings = append(e.files.warnings, yamlx.Errorf(open.pos, "%s", secretOpen))
	}
	return nil
}

// stepTemplates returns the templates with a static name that steps name, in
// the order of their files.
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
