package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/davidklassen/winch/internal/format"
	"github.com/davidklassen/winch/internal/value"
)

// runFmt formats winch.yaml in the current folder and the files that it
// includes. It writes no file when one of them has an error.
func runFmt(ctx context.Context, stdout, stderr *stream) int {
	root, err := filepath.Abs(".")
	if err != nil {
		stderr.errorf("winch fmt: %v", err)
		return exitFailed
	}
	type file struct {
		path string
		role format.Role
	}
	winchYAML := filepath.Join(root, "winch.yaml")
	queue := []file{{path: winchYAML, role: format.Project}}
	seen := map[file]bool{}
	before := map[string][]byte{}
	after := map[string][]byte{}
	failed := map[string]bool{}
	for len(queue) > 0 && ctx.Err() == nil {
		f := queue[0]
		queue = queue[1:]
		// A file that is included as two things is formatted as both.
		if seen[f] || failed[f.path] {
			continue
		}
		seen[f] = true
		name := value.Display(root, f.path)
		data, ok := after[f.path]
		if !ok {
			data, err = os.ReadFile(f.path)
			if err != nil {
				// fmt skips an !include that it cannot read; validate
				// reports it.
				if f.path != winchYAML {
					continue
				}
				if pe, ok := errors.AsType[*fs.PathError](err); ok {
					err = pe.Err
				}
				stderr.errorf("winch fmt: open %s: %v", name, err)
				return exitUsage
			}
			before[f.path] = data
		}
		out, includes, err := format.File(data, f.role)
		if err != nil {
			if e, ok := errors.AsType[*value.Error](err); ok {
				e.Pos.File = name
			}
			stderr.errorf("%v", err)
			failed[f.path] = true
			continue
		}
		after[f.path] = out
		for _, inc := range includes {
			queue = append(queue, file{path: value.Pos{Path: f.path}.Join(inc.Path), role: inc.Role})
		}
	}
	if err := ctx.Err(); err != nil {
		stderr.errorf("winch fmt: %v", err)
		return exitFailed
	}
	if len(failed) > 0 {
		return exitUsage
	}

	paths := map[string]string{} // the changed files, by the name that winch prints
	for path, data := range after {
		if !bytes.Equal(data, before[path]) {
			paths[value.Display(root, path)] = path
		}
	}
	for _, name := range slices.Sorted(maps.Keys(paths)) {
		// The file keeps its mode: WriteFile uses the mode only for a
		// new file.
		if err := os.WriteFile(paths[name], after[paths[name]], 0o644); err != nil {
			if pe, ok := errors.AsType[*fs.PathError](err); ok {
				err = pe.Err
			}
			stderr.errorf("winch fmt: write %s: %v", name, err)
			return exitFailed
		}
		fmt.Fprintln(stdout, name)
	}
	return exitOK
}
