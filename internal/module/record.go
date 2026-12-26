package module

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"strings"

	"github.com/davidklassen/winch/internal/helper"
)

const recordVersion = 1

// Record is what winch remembers of a file that it wrote with a secret:
// each line as the plan showed it, and a hash of the real content.
type Record struct {
	Version int      `json:"version"`
	Hash    string   `json:"hash"`
	Lines   []string `json:"lines"`
}

func hash(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

// NewRecord returns the record of a file with the content. lines are the
// lines of the content as the plan shows them.
func NewRecord(lines []string, content []byte) *Record {
	return &Record{Version: recordVersion, Hash: hash(content), Lines: lines}
}

// Matches tells whether the file with the content old is the one that the
// record describes.
func (r *Record) Matches(old []byte) bool {
	if r == nil || r.Hash != hash(old) {
		return false
	}
	n := 0
	for range strings.Lines(string(old)) {
		n++
	}
	return len(r.Lines) == n
}

func RecordPath(h Host, file string) string {
	return path.Join(h.StateDir(), "secrets", hash([]byte(file)))
}

// RecordFile returns the file that holds the record, or the file that is
// not there when r is nil.
func RecordFile(r *Record) *Written {
	if r == nil {
		return &Written{}
	}
	data, _ := json.Marshal(r) //nolint:errchkjson // a record always encodes
	return &Written{Kind: "file", Owner: "root", Group: "root", Mode: "0600", Content: data}
}

// ReadRecord returns the record of a file, or nil when it has none.
func ReadRecord(ctx context.Context, h Host, file string) (*Record, error) {
	p := RecordPath(h, file)
	path := Value{Real: p, Shown: p}
	info, err := Stat(ctx, h, path)
	if err != nil || info.Kind == "" {
		return nil, err
	}
	data, err := Read(ctx, h, path)
	if err != nil {
		return nil, err
	}
	var r Record
	// A power loss can leave a record without its content. It matches no
	// file, so the plan hides the removed lines of its file.
	if err := json.Unmarshal(data, &r); err != nil {
		return &Record{}, nil
	}
	if r.Version > recordVersion {
		return nil, fmt.Errorf("%s was written by a newer winch; upgrade winch", p)
	}
	return &r, nil
}

func deleteRecord(ctx context.Context, h Host, file string) error {
	p := RecordPath(h, file)
	return Remove(ctx, h, Value{Real: p, Shown: p})
}

func writeRecord(ctx context.Context, h Host, file string, r *Record) error {
	p := RecordPath(h, file)
	_, _, err := h.Write(ctx, helper.File{Path: p, Content: RecordFile(r).Content, Owner: "0", Group: "0", Mode: "0600", Private: true})
	return WriteError(Shown{Path: p}, err)
}
