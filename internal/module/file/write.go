package file

import (
	"context"
	"errors"
	"fmt"
	"path"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
)

// newDir returns the topmost directory above the path of a step that
// does not exist, with its secrets hidden, or "" when the directory of
// the path exists.
func newDir(ctx context.Context, h module.Host, p module.Value) (string, error) {
	found := ""
	dir, shown := path.Dir(p.Real), path.Dir(p.Shown)
	for ; dir != "/"; dir, shown = path.Dir(dir), path.Dir(shown) {
		info, err := module.Stat(ctx, h, module.Value{Real: dir, Shown: shown})
		if err != nil {
			return "", err
		}
		if info.Kind != "" && info.Kind != "directory" && info.Kind != "link" {
			return "", fmt.Errorf("write %s: %s is not a directory", p.Shown, shown)
		}
		if info.Kind != "" {
			break
		}
		found = shown
	}
	return found, nil
}

// shownFile are the values of a file that a step writes, as an error
// shows them.
type shownFile struct {
	path, owner, group string
}

// writeFile writes a file. The error of a Validate command that failed has
// the output of the command.
func writeFile(ctx context.Context, h module.Host, f helper.File, shown shownFile) error {
	code, output, err := h.Write(ctx, f)
	v, validate := errors.AsType[*helper.ValidateError](err)
	switch {
	case validate:
		return module.CommandError("validate", 0, output, module.LimitError(v.Err, ""))
	case errors.Is(err, helper.ErrNoUser):
		return fmt.Errorf("no user %s on the host", shown.owner)
	case errors.Is(err, helper.ErrNoGroup):
		return fmt.Errorf("no group %s on the host", shown.group)
	case err != nil:
		return fmt.Errorf("write %s: %w", shown.path, err)
	}
	return module.CommandError("validate", code, output, nil)
}

// writeRecorded writes a file, and its record before it: when winch stops
// between the two, the file has a record that does not match it, and the
// plan hides its lines. rec is the record that the file has, and next the
// one that it gets. Either can be nil.
func writeRecorded(ctx context.Context, h module.Host, f helper.File, shown shownFile, rec, next *record) error {
	if next != nil {
		if err := writeRecord(ctx, h, f.Path, next); err != nil {
			return err
		}
	}
	err := writeFile(ctx, h, f, shown)
	switch {
	case err == nil && next == nil && rec != nil:
		return deleteRecord(ctx, h, f.Path)
	case err == nil || next == nil:
	// The file is the old one, so it gets its record back. The first
	// error is the one to show.
	case rec != nil:
		writeRecord(ctx, h, f.Path, rec) //nolint:errcheck // see above
	default:
		deleteRecord(ctx, h, f.Path) //nolint:errcheck // see above
	}
	return err
}

func remove(ctx context.Context, h module.Host, p module.Value) error {
	if err := h.Remove(ctx, p.Real); err != nil {
		return fmt.Errorf("remove %s: %w", p.Shown, err)
	}
	return nil
}
