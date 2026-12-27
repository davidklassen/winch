package plan

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"slices"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
)

const recordVersion = 1

// Record names a handler that a step triggered and that did not run yet.
type Record struct {
	Stage   string   `json:"stage"`   // the title of the stage
	Recipes []string `json:"recipes"` // the enclosing uses of recipes, outermost first
	Handler string   `json:"handler"`
}

func (r Record) equal(o Record) bool {
	return r.Stage == o.Stage && r.Handler == o.Handler && slices.Equal(r.Recipes, o.Recipes)
}

type recordFile struct {
	Version  int      `json:"version"`
	Handlers []Record `json:"handlers"`
}

// Pending holds the handler records that earlier runs left on a host.
// Resolve fills due, waits, and gone.
type Pending struct {
	host    module.Host
	path    string
	records []Record
	due     []*Handler // the handlers of the records that can run
	// waits holds one plan note for each record whose stage this
	// run leaves out.
	waits []string
	// gone holds the records whose handler cannot run, each with the
	// reason that the plan shows.
	gone []gone
}

type gone struct {
	Record
	name string // the handler, as the output shows it
	why  string // what is gone
}

func ReadPending(ctx context.Context, h module.Host) (*Pending, error) {
	p := &Pending{host: h, path: path.Join(h.StateDir(), "handlers")}
	shown := module.Value{Real: p.path, Shown: p.path}
	info, err := module.Stat(ctx, h, shown)
	if err != nil {
		return nil, err
	}
	if info.Kind == "" {
		return p, nil
	}
	data, err := h.Read(ctx, p.path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", p.path, err)
	}
	// A newer winch may write a different format, so check the version
	// before parsing the rest.
	var v struct {
		Version int `json:"version"`
	}
	if json.Unmarshal(data, &v) == nil && v.Version > recordVersion {
		return nil, fmt.Errorf("%s was written by a newer winch; upgrade winch", p.path)
	}
	var f recordFile
	if json.Unmarshal(data, &f) != nil {
		return nil, fmt.Errorf("winch cannot read %s; delete it to go on (its pending handlers are lost)", p.path)
	}
	p.records = f.Handlers
	return p, nil
}

func (p *Pending) has(r Record) bool {
	return slices.ContainsFunc(p.records, r.equal)
}

func (p *Pending) write(ctx context.Context) error {
	data, _ := json.Marshal(recordFile{Version: recordVersion, Handlers: p.records}) //nolint:errchkjson // strings and an int cannot fail
	_, _, err := p.host.Write(ctx, helper.File{Path: p.path, Content: data, Owner: "0", Group: "0", Mode: "0600", Private: true})
	if err != nil {
		return fmt.Errorf("write %s: %w", p.path, err)
	}
	return nil
}
