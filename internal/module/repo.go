package module

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/yamlx"
)

type Repo struct {
	Name       string        `yaml:"name,required" json:"name" line:"file name in /etc/apt" doc:"File name in /etc/apt, of the source file and of the key file."`
	URL        string        `yaml:"url" json:"url,omitempty" line:"required without absent; no user or password" doc:"Required without absent. Without a user or a password."`
	URLPos     yamlx.Pos     `json:"-"`
	Suite      string        `yaml:"suite" json:"suite,omitempty" line:"required without absent; such as trixie" doc:"Required without absent. Such as trixie. A flat suite ends in /."`
	SuitePos   yamlx.Pos     `json:"-"`
	Components yamlx.Strings `yaml:"components" json:"components,omitempty" line:"such as main" doc:"Such as main. They are required, except for a flat suite, which has none."`
	Key        string        `yaml:"key" json:"-" line:"path of the key file" doc:"Path of the key file, relative to the directory of the file that holds the step, or absolute. The file holds an ASCII-armored OpenPGP public key. Download the vendor's key once and keep it in the project. A step has at most one of key and key_content."`
	KeyPos     yamlx.Pos     `json:"-"`
	KeyContent *string       `yaml:"key_content" json:"-" line:"key text, in place of key" doc:"Key text, in place of key: an ASCII-armored OpenPGP public key. A step has at most one of key and key_content."`
	// KeyContentPos is the position of key_content.
	KeyContentPos yamlx.Pos `json:"-"`
	// KeyData is key_content, or the content of the key file.
	KeyData []byte `json:"key_data,omitempty"`
	Absent  bool   `yaml:"absent" json:"absent,omitempty" line:"remove the source and its key" doc:"Remove the source file and the key file. The check fails when the source file holds an entry that is not one deb entry, so the step never removes another source. The next pkg step that installs a package refreshes the index."`
	// Removed are the paths that earlier steps of the host remove. The
	// controller sets them.
	Removed []string `json:"removed,omitempty"`

	// Check sets these for Apply.
	writes  []repoFile
	refresh bool
	removes []*File
}

func (*Repo) Noun() string { return "a repo step" }

// repoFile is a file that Apply writes, with what Check found at its path.
type repoFile struct {
	path    string
	content []byte
	// old is the content of the file, and fi its info, or nil when there is
	// no file.
	old []byte
	fi  fs.FileInfo
}

const (
	sourcesDir = "/etc/apt/sources.list.d"
	keyringDir = "/etc/apt/keyrings"
	// planned holds the copy of apt's sources with the sources and keys that
	// the repo steps of the run change.
	planned      = aptDir + "/sources"
	plannedList  = planned + "/sources.list"
	plannedParts = planned + "/sources.list.d"
	plannedKeys  = planned + "/keyrings"
)

func (r *Repo) Main() string { return r.Name }

var sourceNameRe = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

// hasSpace reports whether s has white space or a control character.
func hasSpace(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

const spaceMsg = "has white space or a control character"

func (r *Repo) Validate() error {
	if r.Absent {
		return absentTakesNone(arg{"url", r.URLPos.Line > 0}, arg{"suite", r.SuitePos.Line > 0}, arg{"components", r.Components != nil}, arg{"key", r.KeyPos.Line > 0}, arg{"key_content", r.KeyContent != nil})
	}
	switch {
	case r.URLPos.Line == 0:
		return &yamlx.FieldError{Msg: "a repo step needs url"}
	case r.SuitePos.Line == 0:
		return &yamlx.FieldError{Msg: "a repo step needs suite"}
	}
	if u, err := parseHTTPURL(r.URL); err == nil && u.User != nil {
		return &yamlx.FieldError{Field: "url", Msg: fmt.Sprintf("holds a user name or password, and every user of the host can read the source file; put them in /etc/apt/auth.conf.d/%s.conf with mode 0600", r.Name)}
	}
	flat := strings.HasSuffix(r.Suite, "/")
	switch {
	case flat && len(r.Components) > 0:
		return &yamlx.FieldError{Field: "components", Msg: `a flat suite, which ends in "/", has no components`}
	case !flat && len(r.Components) == 0:
		return &yamlx.FieldError{Field: "suite", Msg: `needs components, such as [main]; only a flat suite, which ends in "/", has none`}
	}
	if r.KeyPos.Line > 0 && r.KeyContent != nil {
		return &yamlx.FieldError{At: "key_content", Msg: "a repo step has at most one of key and key_content"}
	}
	return nil
}

func (r *Repo) CheckField(key string) error {
	switch key {
	case "name":
		if !sourceNameRe.MatchString(r.Name) {
			return &yamlx.FieldError{Field: "name", Msg: fmt.Sprintf(`%q is not a source name; a name has letters, digits, _, -, and ., and does not start with .`, r.Name)}
		}
	case "url":
		if hasSpace(r.URL) {
			return &yamlx.FieldError{Field: "url", Msg: spaceMsg}
		}
		_, err := parseHTTPURL(r.URL)
		return err
	case "suite":
		if r.Suite == "" {
			return &yamlx.FieldError{Field: "suite", Msg: "is empty"}
		}
		if hasSpace(r.Suite) {
			return &yamlx.FieldError{Field: "suite", Msg: spaceMsg}
		}
	case "components":
		for i, c := range r.Components {
			switch {
			case c == "":
				return &yamlx.FieldError{Field: "components", Msg: fmt.Sprintf("element %d is empty", i+1)}
			case hasSpace(c):
				return &yamlx.FieldError{Field: "components", Msg: fmt.Sprintf("element %d %s", i+1, spaceMsg)}
			}
		}
	}
	return nil
}

// SetKey sets the key data to data, the content of the key file name. data
// must be ASCII-armored OpenPGP public keys, and at least one key must be able
// to sign at now. It returns a warning for each key that cannot sign, each key
// that stops signing within 30 days, and each key that apt rejects for its
// algorithm or hash.
func (r *Repo) SetKey(name string, data []byte, now time.Time) ([]string, error) {
	keys, err := parsePGPKeys(data)
	if errors.Is(err, errNotArmored) {
		return nil, fmt.Errorf("%s %w; give the key as ASCII armor, as gpg --armor --export prints it", name, err)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w; get the current key of the vendor", name, err)
	}
	var dead, warnings []string
	for _, k := range keys {
		var weak []string
		if k.weak != "" {
			weak = append(weak, fmt.Sprintf("the key %s %s", k.fingerprint, k.weak))
		}
		for _, s := range k.subkeys {
			if s.weak != "" {
				weak = append(weak, fmt.Sprintf("the signing subkey %s of the key %s %s", s.fingerprint, k.fingerprint, s.weak))
			}
		}
		signer, until, ok := lastSigner(k)
		switch {
		case !ok && len(weak) > 0:
			dead = append(dead, strings.Join(weak, "; "))
		case !ok:
			msg := fmt.Sprintf("the key %s has no key or subkey that can sign", k.fingerprint)
			dead = append(dead, msg)
			warnings = append(warnings, name+": "+msg)
		case until.IsZero():
		case !now.Before(until):
			msg := fmt.Sprintf("%s expired on %s", signer, until.Format(time.DateOnly))
			dead = append(dead, msg)
			warnings = append(warnings, name+": "+msg)
		case until.Sub(now) < 30*24*time.Hour:
			warnings = append(warnings, fmt.Sprintf("%s: %s expires on %s", name, signer, until.Format(time.DateOnly)))
		}
		for _, w := range weak {
			warnings = append(warnings, name+": "+w)
		}
	}
	if len(dead) == len(keys) {
		return nil, fmt.Errorf("%s: %s; get the current key of the vendor", name, strings.Join(dead, "; "))
	}
	r.KeyData = data
	return warnings, nil
}

// lastSigner returns the part of k that can sign longest, for a message, and
// when it stops, or zero for never. The primary key's expiry ends every
// subkey. A weak primary key also ends its subkeys, because it makes their
// binding signatures. ok is false when no part of k that apt accepts can sign.
func lastSigner(k pgpKey) (signer string, until time.Time, ok bool) {
	if k.weak != "" {
		return "", time.Time{}, false
	}
	var last *pgpSubkey
	if !k.signs {
		for i, s := range k.subkeys {
			if s.weak != "" {
				continue
			}
			if last == nil || !last.expires.IsZero() && (s.expires.IsZero() || s.expires.After(last.expires)) {
				last = &k.subkeys[i]
			}
		}
		if last == nil {
			return "", time.Time{}, false
		}
		until = last.expires
	}
	if !k.expires.IsZero() && (until.IsZero() || k.expires.Before(until)) {
		last, until = nil, k.expires
	}
	if last != nil {
		return fmt.Sprintf("the signing subkey %s of the key %s", last.fingerprint, k.fingerprint), until, true
	}
	return "the key " + k.fingerprint, until, true
}

// Source names the step's source: two steps with the same Source write the same
// apt entry.
func (r *Repo) Source() string { return uriKey(r.URL) + " " + r.Suite }

func (r *Repo) SourcePath() string { return sourcesDir + "/" + r.Name + ".sources" }
func (r *Repo) keyPath() string    { return keyringDir + "/" + r.Name + ".asc" }

// source returns the content of the source file, with the key file key.
func (r *Repo) source(key string) []byte {
	var b strings.Builder
	fmt.Fprintf(&b, "Types: deb\nURIs: %s\nSuites: %s\n", r.URL, r.Suite)
	if len(r.Components) > 0 {
		fmt.Fprintf(&b, "Components: %s\n", strings.Join(r.Components, " "))
	}
	if r.KeyData != nil {
		fmt.Fprintf(&b, "Signed-By: %s\n", key)
	}
	return []byte(b.String())
}

func (r *Repo) Check(ctx context.Context, st *State, say Say) (Result, error) {
	if r.Absent {
		return r.checkAbsent(ctx, st, say)
	}
	if err := r.checkOthers(); err != nil {
		return Result{}, err
	}
	var changes []string
	if r.KeyData != nil {
		f, lines, err := checkRepoFile(r.keyPath(), r.KeyData)
		if err != nil {
			return Result{}, err
		}
		if f.fi == nil || string(f.old) != string(f.content) {
			kl, err := keyFileChanges(r.keyPath(), f.old, r.KeyData)
			if err != nil {
				return Result{}, err
			}
			lines = append(lines, kl...)
			r.refresh = true
		}
		changes = append(changes, lines...)
		if len(lines) > 0 {
			r.writes = append(r.writes, f)
		}
	}
	f, lines, err := checkRepoFile(r.SourcePath(), r.source(r.keyPath()))
	if err != nil {
		return Result{}, err
	}
	if err := r.checkOwnFile(f.old); err != nil {
		return Result{}, err
	}
	action := Modify
	switch {
	case f.fi == nil:
		action = Create
		r.refresh = true
	case string(f.old) != string(f.content):
		lines = append(sourceChanges(r.SourcePath(), f.old, f.content), lines...)
		r.refresh = true
	}
	changes = append(changes, lines...)
	if len(lines) > 0 {
		r.writes = append(r.writes, f)
	}
	if len(changes) == 0 {
		return Result{Status: OK}, nil
	}
	if r.refresh {
		changes = append(changes, "refresh the index of source "+r.Name)
		if err := r.plan(st); err != nil {
			return Result{}, fmt.Errorf("plan the sources: %w", err)
		}
		st.IndexFresh, st.Refreshed, st.Sources = false, false, true
	}
	return Result{Status: Change, Action: action, Changes: changes}, nil
}

// plan writes the source and the key of the step into the planned sources,
// or removes them for a step with absent.
// The first repo step of the run that changes one copies apt's sources there
// first. Each drops the copies of the sources that an earlier step removes.
func (r *Repo) plan(st *State) error {
	if !st.Sources {
		if err := os.RemoveAll(planned); err != nil {
			return err
		}
		if err := os.MkdirAll(plannedParts, 0o700); err != nil {
			return err
		}
	}
	parts, err := sourceParts()
	if err != nil {
		return err
	}
	for _, p := range append([]string{"/etc/apt/sources.list"}, parts...) {
		dst := path.Join(plannedParts, path.Base(p))
		if p == "/etc/apt/sources.list" {
			dst = plannedList
		}
		if r.removed(p) {
			if err := os.Remove(dst); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			continue
		}
		if st.Sources {
			continue
		}
		if fi, err := os.Stat(p); err != nil || !fi.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if err := os.WriteFile(dst, data, 0o600); err != nil {
			return err
		}
	}
	key := path.Join(plannedKeys, r.Name+".asc")
	if r.Absent {
		for _, p := range []string{path.Join(plannedParts, r.Name+".sources"), key} {
			if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		return nil
	}
	if r.KeyData != nil {
		if err := os.MkdirAll(plannedKeys, 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(key, r.KeyData, 0o600); err != nil {
			return err
		}
	}
	return os.WriteFile(path.Join(plannedParts, r.Name+".sources"), r.source(key), 0o600)
}

// sourceParts returns the files in sources.list.d that apt reads by their
// names.
func sourceParts() ([]string, error) {
	entries, err := os.ReadDir(sourcesDir)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	var parts []string
	for _, e := range entries {
		n := e.Name()
		if sourceNameRe.MatchString(n) && (strings.HasSuffix(n, ".list") || strings.HasSuffix(n, ".sources")) {
			parts = append(parts, path.Join(sourcesDir, n))
		}
	}
	return parts, nil
}

// keyFileChanges describes how the key file p changes from old, nil when there
// is no file, to new.
func keyFileChanges(p string, old, new []byte) ([]string, error) {
	newKeys, err := parsePGPKeys(new)
	if err != nil {
		return nil, fmt.Errorf("the key: %w", err)
	}
	var lines []string
	var oldKeys []pgpKey
	if old != nil {
		oldKeys, err = parsePGPKeys(old)
		if err != nil {
			lines = append(lines, "replace "+p+": "+err.Error())
		}
	}
	for _, o := range oldKeys {
		if !slices.ContainsFunc(newKeys, func(k pgpKey) bool { return k.fingerprint == o.fingerprint }) {
			lines = append(lines, "remove key "+keyText(o))
		}
	}
	for _, k := range newKeys {
		i := slices.IndexFunc(oldKeys, func(o pgpKey) bool { return o.fingerprint == k.fingerprint })
		switch {
		case i < 0:
			lines = append(lines, "add key "+keyText(k))
		case oldKeys[i].data != k.data:
			lines = append(lines, "update key "+k.fingerprint+" (same key, new content)")
		}
	}
	if len(lines) == 0 {
		lines = append(lines, "rewrite "+p)
	}
	return lines, nil
}

func keyText(k pgpKey) string {
	if k.userID == "" {
		return k.fingerprint
	}
	return k.fingerprint + " " + secret.Printable(k.userID)
}

// checkOthers fails when another sources file of apt lists the source.
func (r *Repo) checkOthers() error {
	parts, err := sourceParts()
	if err != nil {
		return err
	}
	for _, f := range append([]string{"/etc/apt/sources.list"}, parts...) {
		if f == r.SourcePath() || r.removed(f) {
			continue
		}
		fi, err := os.Stat(f)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			continue
		}
		data, err := os.ReadFile(f)
		if err != nil {
			return err
		}
		for _, s := range parseSources(f, data) {
			if s.has(r.URL, r.Suite) {
				return fmt.Errorf("the source %s %s is also in %s; remove it there", r.URL, r.Suite, f)
			}
		}
	}
	return nil
}

// checkRepoFile reads the file at p, which must hold content, owned by root
// with mode 0644. The lines are the missing parents and the new file, or the
// owner and mode changes. A file that must change fails with the immutable or
// append-only flag.
func checkRepoFile(p string, content []byte) (repoFile, []string, error) {
	f := repoFile{path: p, content: content}
	dir, missing, err := openParent(p)
	if err != nil {
		return f, nil, err
	}
	defer dir.Close()
	fi, ok, err := lstat(dir, path.Base(p), missing)
	if err != nil {
		return f, nil, err
	}
	if !ok {
		return f, append(parentChanges(missing), "create file "+p+" ("+attrLine("root", "root", 0o644)+")"), nil
	}
	if !fi.Mode().IsRegular() {
		return f, nil, fmt.Errorf("%s is %s, not a file", p, kind(fi))
	}
	file, err := openSame(dir, path.Base(p), fi)
	if err != nil {
		return f, nil, err
	}
	defer file.Close()
	if f.old, err = io.ReadAll(io.LimitReader(file, maxDiff+1)); err != nil {
		return f, nil, err
	}
	// Apply puts the old content back when the refresh fails.
	if len(f.old) > maxDiff {
		return f, nil, fmt.Errorf("%s is larger than 1 MiB", p)
	}
	f.fi = fi
	lines, err := prefixed(p, fi, "root", "root", 0o644)
	if err != nil || len(lines) == 0 && string(f.old) == string(content) {
		return f, lines, err
	}
	return f, lines, noFlags(dir, path.Base(p), fi, p)
}

// sourceFields are the fields of a source file that winch writes.
var sourceFields = []string{"Types", "URIs", "Suites", "Components", "Signed-By"}

// sourceChanges describes how the source file p changes from old to new: per
// field when old is one stanza of the fields that winch writes, else as a
// rewrite with a diff line for each field that goes or changes.
func sourceChanges(p string, old, new []byte) []string {
	rewrite := func() []string {
		return append([]string{"rewrite " + p}, fieldDiff(string(old), string(new))...)
	}
	o, n := stanzas(string(old)), stanzas(string(new))[0]
	if len(o) != 1 {
		return rewrite()
	}
	for k := range o[0] {
		if !slices.ContainsFunc(sourceFields, func(f string) bool { return strings.EqualFold(f, k) }) {
			return rewrite()
		}
	}
	var lines []string
	for _, field := range sourceFields {
		k := strings.ToLower(field)
		a, b := strings.Join(strings.Fields(o[0][k]), " "), strings.Join(strings.Fields(n[k]), " ")
		if a == b {
			continue
		}
		lines = append(lines, fmt.Sprintf("%s: %s %s → %s", p, field, orNone(a), orNone(b)))
	}
	if len(lines) == 0 {
		return rewrite()
	}
	return lines
}

// debField is a field of deb822 text: its name in lower case, its value, and
// its lines as the text has them.
type debField struct {
	key, value string
	lines      []string
}

func debFields(data string) []debField {
	var out []debField
	open := false
	for line := range strings.SplitSeq(data, "\n") {
		switch {
		case strings.HasPrefix(line, "#"):
		case strings.TrimSpace(line) == "":
			open = false
		case line[0] == ' ' || line[0] == '\t':
			if open {
				f := &out[len(out)-1]
				f.value += " " + strings.TrimSpace(line)
				f.lines = append(f.lines, line)
			}
		default:
			if k, v, ok := strings.Cut(line, ":"); ok {
				out = append(out, debField{strings.ToLower(strings.TrimSpace(k)), strings.TrimSpace(v), []string{line}})
				open = true
			}
		}
	}
	return out
}

// fieldDiff returns a "-" line for each line of a field of old that new does
// not have or gives another value, and a "+" line for each field of new that
// old does not have with that value. White space in a value does not count.
func fieldDiff(old, new string) []string {
	news, byKey := debFields(new), map[string]debField{}
	for _, f := range news {
		byKey[f.key] = f
	}
	same := func(f debField) bool {
		n, ok := byKey[f.key]
		return ok && slices.Equal(strings.Fields(f.value), strings.Fields(n.value))
	}
	olds := debFields(old)
	has := map[string]bool{}
	for _, f := range olds {
		if same(f) {
			has[f.key] = true
		}
	}
	var lines []string
	for _, f := range olds {
		if same(f) {
			continue
		}
		for _, l := range f.lines {
			lines = append(lines, "-"+l)
		}
		if n, ok := byKey[f.key]; ok && !has[f.key] {
			lines = append(lines, "+"+n.lines[0])
			has[f.key] = true
		}
	}
	for _, f := range news {
		if !has[f.key] {
			lines = append(lines, "+"+f.lines[0])
		}
	}
	return lines
}

func orNone(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

// checkAbsent finds the source file and the key file to remove. The next
// install refreshes the index without the source.
func (r *Repo) checkAbsent(ctx context.Context, st *State, say Say) (Result, error) {
	var changes []string
	for _, p := range []string{r.SourcePath(), r.keyPath()} {
		f := &File{Path: p, Absent: true}
		res, err := f.Check(ctx, st, say)
		if err != nil {
			return Result{}, err
		}
		if res.Status == OK {
			continue
		}
		if p == r.SourcePath() {
			src, _, err := checkRepoFile(p, nil)
			if err != nil {
				return Result{}, err
			}
			if err := r.checkOwnFile(src.old); err != nil {
				return Result{}, err
			}
		}
		r.removes = append(r.removes, f)
		changes = append(changes, "remove "+p)
	}
	if changes == nil {
		return Result{Status: OK}, nil
	}
	if err := r.plan(st); err != nil {
		return Result{}, fmt.Errorf("plan the sources: %w", err)
	}
	st.IndexFresh, st.Refreshed, st.Sources = false, false, true
	return Result{Status: Change, Action: Remove, Changes: changes}, nil
}

// Apply writes the files that Check found different and refreshes the index
// of the source. When the refresh fails, it puts the old files back.
func (r *Repo) Apply(ctx context.Context, say Say) error {
	for _, f := range r.removes {
		if err := f.Apply(ctx, say); err != nil {
			return err
		}
	}
	for i, f := range r.writes {
		if err := writeRoot(f.path, f.content, 0, 0, 0o644); err != nil {
			return undo(r.writes[:i], err)
		}
	}
	if !r.refresh {
		return nil
	}
	if err := waitIndexLock(ctx, say.Progress); err != nil {
		return undo(r.writes, err)
	}
	if err := r.update(ctx, say.Progress); err != nil {
		return undo(r.writes, fmt.Errorf("refresh the index of source %s: %w; the old files are back", r.Name, err))
	}
	return nil
}

// update refreshes the index of this source only.
func (r *Repo) update(ctx context.Context, progress func(string)) error {
	return aptUpdate(ctx, progress, slices.Concat([]string{"-o", "Dir::Etc::SourceList=" + r.SourcePath(), "-o", "Dir::Etc::SourceParts=-",
		"-o", "APT::Get::List-Cleanup=0"}, noBinaryCache)...)
}

// undo puts the files back as Check found them, the last first.
func undo(files []repoFile, err error) error {
	errs := []error{err}
	for i := len(files) - 1; i >= 0; i-- {
		errs = append(errs, files[i].restore())
	}
	return errors.Join(errs...)
}

// restore puts the file back as Check found it.
func (f repoFile) restore() error {
	if f.fi == nil {
		err := os.Remove(f.path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	st := f.fi.Sys().(*syscall.Stat_t)
	return writeRoot(f.path, f.old, int(st.Uid), int(st.Gid), uint32(st.Mode)&0o7777)
}

// writeRoot writes content to the file p through a rename, and creates its
// missing parents.
func writeRoot(p string, content []byte, uid, gid int, mode uint32) error {
	dir, missing, err := openParent(p)
	if err != nil {
		return err
	}
	defer dir.Close()
	if len(missing) > 0 {
		sub, err := mkdirs(dir, missing)
		if err != nil {
			return err
		}
		defer sub.Close()
		dir = sub
	}
	err = writeFile(dir, path.Base(p), bytes.NewReader(content), uid, gid, mode, nil)
	return pathError("write", p, err)
}

// removed reports whether an earlier step removes p or a parent of p.
func (r *Repo) removed(p string) bool {
	for _, d := range r.Removed {
		if p == d || below(p, d) {
			return true
		}
	}
	return false
}

// checkOwnFile fails when old, the content of the source file, holds more
// than one entry or an entry that is not deb. One deb entry is the step's
// source, perhaps with an old URI or suite. For a step with absent, the first
// deb entry is its source.
func (r *Repo) checkOwnFile(old []byte) error {
	if r.removed(r.SourcePath()) {
		return nil
	}
	var entries, keys []string
	for _, st := range stanzas(string(old)) {
		for _, t := range strings.Fields(st["types"]) {
			for _, u := range strings.Fields(st["uris"]) {
				for _, s := range strings.Fields(st["suites"]) {
					if k := t + " " + uriKey(u) + " " + s; !slices.Contains(keys, k) {
						keys = append(keys, k)
						entries = append(entries, t+" "+u+" "+s)
					}
				}
			}
		}
	}
	if len(keys) == 1 && strings.HasPrefix(keys[0], "deb ") {
		return nil
	}
	own := "deb " + r.Source()
	if r.Absent {
		if i := slices.IndexFunc(keys, func(k string) bool { return strings.HasPrefix(k, "deb ") }); i >= 0 {
			own = keys[i]
		}
	}
	for i, k := range keys {
		if k != own {
			return r.otherEntry(entries[i])
		}
	}
	return nil
}

func (r *Repo) otherEntry(e string) error {
	return fmt.Errorf("%s holds %s, which is not this step's source; move it to another file", r.SourcePath(), e)
}
