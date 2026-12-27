// Package modtest provides a fake host for the tests of modules. The host
// keeps its files in memory.
package modtest

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
)

type File struct {
	helper.Info
	Content []byte
}

type Host struct {
	Files map[string]*File
	// Commands maps a script to its exit code and output. A script that is
	// not in the map exits with 0.
	Commands map[string]Result
	// Dirs are the directories of the host. A directory that holds a file
	// exists too. New fills Dirs with the usual directories of a system.
	Dirs     []string
	Ran      []helper.Command
	Writes   int
	Log      []string // each write and remove with its path, in order
	Private  []string // the paths of the writes that set Private
	WriteErr error    // when set, every Write outside the state directory fails with it
	// Hook, when set, is called before a command runs.
	Hook func(script string)
	// Fail, when set, is called before and after each Write, Remove, and Run.
	// op is the operation with its path or script, such as "write /etc/motd".
	// done is true in the second call. Its error fails the call.
	Fail func(op string, done bool) error
}

type Result struct {
	Code   int
	Output string
	Stderr string
	Err    error
}

func New() *Host {
	return &Host{
		Files: map[string]*File{}, Commands: map[string]Result{},
		Dirs: []string{"/etc", "/home", "/opt", "/srv", "/tmp", "/usr", "/usr/bin", "/usr/local", "/usr/local/bin", "/var", "/var/lib"},
	}
}

// Put adds a file that root owns, with mode 0644.
func (h *Host) Put(path, content string) {
	h.Files[path] = &File{
		Kind: "file", Owner: "root", Group: "root", Mode: "0644",
		Content: []byte(content),
	}
}

// Text returns the content of a file, or "(no file)".
func (h *Host) Text(path string) string {
	f, ok := h.Files[path]
	if !ok {
		return "(no file)"
	}
	return string(f.Content)
}

// Paths returns the sorted paths of the files outside the state directory.
func (h *Host) Paths() []string {
	var out []string
	for _, p := range slices.Sorted(maps.Keys(h.Files)) {
		if !strings.HasPrefix(p, h.StateDir()) {
			out = append(out, p)
		}
	}
	return out
}

func (h *Host) Stat(_ context.Context, path string) (helper.Info, error) {
	if f, ok := h.Files[path]; ok {
		return f.Info, nil
	}
	if slices.Contains(h.Dirs, path) {
		return helper.Info{Kind: "directory"}, nil
	}
	for p := range h.Files {
		if strings.HasPrefix(p, path+"/") {
			return helper.Info{Kind: "directory"}, nil
		}
	}
	return helper.Info{}, nil
}

func (h *Host) Read(_ context.Context, path string) ([]byte, error) {
	f, ok := h.Files[path]
	if !ok {
		return nil, errors.New("no such file or directory")
	}
	return f.Content, nil
}

// fail calls do between the two calls of Fail.
func (h *Host) fail(op string, do func() error) error {
	if h.Fail == nil {
		return do()
	}
	if err := h.Fail(op, false); err != nil {
		return err
	}
	if err := do(); err != nil {
		return err
	}
	return h.Fail(op, true)
}

func (h *Host) Write(_ context.Context, f helper.File) (code int, output string, err error) {
	err = h.fail("write "+f.Path, func() error {
		code, output, err = h.write(f)
		return err
	})
	return code, output, err
}

func (h *Host) write(f helper.File) (int, string, error) {
	// WriteErr fails only the files of steps. The records in the state
	// directory are still written.
	if h.WriteErr != nil && !strings.HasPrefix(f.Path, h.StateDir()) {
		return 0, "", h.WriteErr
	}
	h.Writes++
	if f.Private {
		h.Private = append(h.Private, f.Path)
	}
	if f.Attrs {
		h.Log = append(h.Log, "attributes "+f.Path)
	} else {
		h.Log = append(h.Log, "write "+f.Path)
	}
	old, had := h.Files[f.Path]
	w := &File{Kind: "file", Owner: f.Owner, Group: f.Group, Mode: f.Mode, Content: f.Content}
	if f.Attrs {
		if !had {
			return 0, "", errors.New("no such file or directory")
		}
		w = &File{Info: old.Info, Content: old.Content}
		if f.Owner != "" {
			w.Owner = f.Owner
		}
		if f.Group != "" {
			w.Group = f.Group
		}
		if f.Mode != "" {
			w.Mode = f.Mode
		}
	}
	h.Files[f.Path] = w
	if f.Validate == "" {
		return 0, "", nil
	}
	h.Ran = append(h.Ran, helper.Command{Script: f.Validate, Limit: f.Limit})
	r := h.Commands[f.Validate]
	if r.Code != 0 || r.Err != nil {
		delete(h.Files, f.Path)
		if had {
			h.Files[f.Path] = old
		}
	}
	if r.Err != nil {
		return 0, r.Output, &helper.ValidateError{Err: r.Err}
	}
	return r.Code, r.Output, nil
}

func (h *Host) Remove(_ context.Context, path string) error {
	return h.fail("remove "+path, func() error {
		if _, ok := h.Files[path]; !ok {
			return errors.New("no such file or directory")
		}
		delete(h.Files, path)
		h.Log = append(h.Log, "remove "+path)
		return nil
	})
}

func (h *Host) Run(_ context.Context, c helper.Command) (code int, output string, err error) {
	err = h.fail("run "+c.Script, func() error {
		if h.Hook != nil {
			h.Hook(c.Script)
		}
		h.Ran = append(h.Ran, c)
		r := h.Commands[c.Script]
		code, output = r.Code, r.Output
		return r.Err
	})
	return code, output, err
}

func (h *Host) RunStderr(_ context.Context, c helper.Command) (int, string, error) {
	if h.Hook != nil {
		h.Hook(c.Script)
	}
	h.Ran = append(h.Ran, c)
	r := h.Commands[c.Script]
	return r.Code, r.Stderr, r.Err
}

func (h *Host) StateDir() string {
	return "/var/lib/winch/projects/test"
}

func (h *Host) Hide(text string) string { return text }

// Fields returns the fields of a step. In a text value, the part between
// < and > is a secret.
func Fields(kv map[string]any) map[string]eval.Value {
	f := map[string]eval.Value{}
	for k, v := range kv {
		s, ok := v.(string)
		if !ok || !strings.Contains(s, "<") {
			f[k] = eval.NewValue(v, nil)
			continue
		}
		var ps []eval.Piece
		for s != "" {
			before, rest, found := strings.Cut(s, "<")
			if before != "" {
				ps = append(ps, eval.Piece{Text: before})
			}
			if !found {
				break
			}
			secret, after, _ := strings.Cut(rest, ">")
			ps = append(ps, eval.Piece{Text: secret, Secret: true})
			s = after
		}
		var plain strings.Builder
		for _, p := range ps {
			plain.WriteString(p.Text)
		}
		f[k] = eval.NewValue(plain.String(), &eval.Label{Pieces: ps})
	}
	return f
}

// Plan checks a step and returns its mark, the lines under it, and its
// diff, joined by newlines. It returns "ok" when the step changes nothing.
func Plan(t *testing.T, h module.Host, s module.Step) (string, *module.Change) {
	t.Helper()
	c, err := s.Check(t.Context(), h)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if c == nil {
		return "ok", nil
	}
	return strings.Join(slices.Concat([]string{string(c.Mark)}, c.Under, c.Diff), "\n"), c
}
