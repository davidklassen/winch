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
	Recipes []string `json:"recipes"` // the use of the recipe, the outer one first
	Handler string   `json:"handler"`
}

func (r Record) equal(o Record) bool {
	return r.Stage == o.Stage && r.Handler == o.Handler && slices.Equal(r.Recipes, o.Recipes)
}

type recordFile struct {
	Version  int      `json:"version"`
	Handlers []Record `json:"handlers"`
}

// Pending are the records of the handlers that earlier runs left pending
// on a host. Resolve finds the handlers of the records.
type Pending struct {
	host    module.Host
	path    string
	records []Record
	due     []*Handler // the handlers of the records that can run
	// waits are the notes of the plan for the records of the stages that
	// the run leaves out.
	waits []string
	// gone are the records of the handlers that cannot run, each with
	// the line that the plan shows for it.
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
	// A newer record can have another form, so the version is read
	// first.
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
	data, _ := json.Marshal(recordFile{Version: recordVersion, Handlers: p.records}) //nolint:errchkjson // text only
	_, _, err := p.host.Write(ctx, helper.File{Path: p.path, Content: data, Owner: "0", Group: "0", Mode: "0600", Private: true})
	if err != nil {
		return fmt.Errorf("write %s: %w", p.path, err)
	}
	return nil
}
