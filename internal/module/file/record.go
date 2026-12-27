package file

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
)

const recordVersion = 1

// record is what winch remembers of a file that it wrote with a secret:
// each line as the plan showed it, and a hash of the real content.
type record struct {
	Version int      `json:"version"`
	Hash    string   `json:"hash"`
	Lines   []string `json:"lines"`
}

func hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// newRecord returns the record of a file with the content. lines are the
// lines of the content as the plan shows them.
func newRecord(lines []string, content []byte) *record {
	return &record{Version: recordVersion, Hash: hash(content), Lines: lines}
}

// matches tells whether the file with the content old is the one that the
// record describes.
func (r *record) matches(old []byte) bool {
	if r == nil || r.Hash != hash(old) {
		return false
	}
	n := 0
	for range strings.Lines(string(old)) {
		n++
	}
	return len(r.Lines) == n
}

func recordPath(h module.Host, file string) string {
	return path.Join(h.StateDir(), "secrets", hash([]byte(file)))
}

// readRecord returns the record of a file, or nil when it has none.
func readRecord(ctx context.Context, h module.Host, file string) (*record, error) {
	p := recordPath(h, file)
	path := module.Value{Real: p, Shown: p}
	info, err := module.Stat(ctx, h, path)
	if err != nil || info.Kind == "" {
		return nil, err
	}
	data, err := read(ctx, h, path)
	if err != nil {
		return nil, err
	}
	var r record
	// A power loss can leave a record without its content. It matches no
	// file, so the plan hides the removed lines of its file.
	if err := json.Unmarshal(data, &r); err != nil {
		return &record{}, nil
	}
	if r.Version > recordVersion {
		return nil, fmt.Errorf("%s was written by a newer winch; upgrade winch", p)
	}
	return &r, nil
}

func deleteRecord(ctx context.Context, h module.Host, file string) error {
	p := recordPath(h, file)
	return remove(ctx, h, module.Value{Real: p, Shown: p})
}

func writeRecord(ctx context.Context, h module.Host, file string, r *record) error {
	p := recordPath(h, file)
	data, _ := json.Marshal(r) //nolint:errchkjson // a record always encodes
	return writeFile(ctx, h, helper.File{Path: p, Content: data, Owner: "0", Group: "0", Mode: "0600", Private: true}, shownFile{path: p})
}
