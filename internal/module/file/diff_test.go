package file

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module/modtest"
)

// noHide passes text from the host as it is.
func noHide(s string) string { return s }

func plain(s string) []eval.Piece { return []eval.Piece{{Text: s}} }

// pieces reads text where <...> is a secret part.
func pieces(s string) []eval.Piece {
	var out []eval.Piece
	for s != "" {
		before, rest, found := strings.Cut(s, "<")
		if before != "" {
			out = append(out, eval.Piece{Text: before})
		}
		if !found {
			break
		}
		secret, after, _ := strings.Cut(rest, ">")
		out = append(out, eval.Piece{Text: secret, Secret: true})
		s = after
	}
	return out
}

// write writes a whole file with the content, as a file step does. rec is
// the record that the file has.
func write(t *testing.T, h *modtest.Host, f helper.File, content []eval.Piece, rec *record) error {
	t.Helper()
	for _, p := range content {
		f.Content = append(f.Content, p.Text...)
	}
	var next *record
	if lines, secret := shownLines(content); secret {
		next = newRecord(lines, f.Content)
	}
	return writeRecorded(t.Context(), h, f, shownFile{path: f.Path, owner: f.Owner, group: f.Group}, rec, next)
}

// recordOf returns the record that winch keeps after it wrote content.
func recordOf(t *testing.T, content []eval.Piece) *record {
	t.Helper()
	h := modtest.New()
	if err := write(t, h, helper.File{Path: "/f"}, content, nil); err != nil {
		t.Fatal(err)
	}
	r, err := readRecord(t.Context(), h, "/f")
	if err != nil || r == nil {
		t.Fatalf("no record: %v", err)
	}
	return r
}

// Output: the diff of a step, as git diff without context lines.
func TestDiff(t *testing.T) {
	conf := strings.Repeat("x\n", 11)
	tests := []struct {
		name string
		old  string
		new  string
		want []string
	}{
		{"a changed line", conf + "    listen 80;\ny\n", conf + "    listen 8080;\ny\n",
			[]string{"@@ -12 +12 @@", "-    listen 80;", "+    listen 8080;"}},
		{"a new file", "", "a\nb\n", []string{"@@ -0,0 +1,2 @@", "+a", "+b"}},
		{"an added line", "a\n", "a\nb\n", []string{"@@ -1,0 +2 @@", "+b"}},
		{"removed lines", "a\nb\nc\n", "a\n", []string{"@@ -2,2 +1,0 @@", "-b", "-c"}},
		{"two places", "a\nb\nc\nd\n", "A\nb\nc\nD\n", []string{"@@ -1 +1 @@", "-a", "+A", "@@ -4 +4 @@", "-d", "+D"}},
		{"no line end", "a\nb", "a\nc", []string{"@@ -2 +2 @@", "-b", `\ No newline at end of file`, "+c", `\ No newline at end of file`}},
		{"a line end is added", "a", "a\n", []string{"@@ -1 +1 @@", "-a", `\ No newline at end of file`, "+a"}},
		{"the same", "a\n", "a\n", nil},
		// Output: a line end of CR LF shows as LF.
		{"CR LF", "a\r\n", "b\n", []string{"@@ -1 +1 @@", "-a", "+b"}},
		// Output: content that is not UTF-8 text, or holds a NUL byte, shows
		// as one line.
		{"an old file with a NUL byte", "a\x00b\n", "a\n", []string{"content (binary)"}},
		{"an old file that is not UTF-8", "a\xff\xfe\n", "a\n", []string{"content (binary)"}},
		{"new content that is not UTF-8", "a\n", "\xc3\x28\n", []string{"content (binary)"}},
		{"new content with a NUL byte", "", "a\x00", []string{"content (binary)"}},
	}
	for _, tt := range tests {
		got := planDiff([]byte(tt.old), plain(tt.new), nil, noHide)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}
}

// Secrets in output: removed lines, and the note of a changed secret.
func TestDiffSecrets(t *testing.T) {
	written := pieces("workers = 2\nAPI_KEY=<old-key>\nmode = fast\n")
	tests := []struct {
		name string
		old  string
		rec  *record
		new  []eval.Piece
		want []string
	}{
		// Only the secret of a line changes: the removed line fits the new
		// line, and the added line has the note.
		{"a changed secret, no record", "API_KEY=old-key\n", nil, pieces("API_KEY=<new-key>\n"),
			[]string{"@@ -1 +1 @@", "-API_KEY=(secret)", "+API_KEY=(secret) (secret value changed)"}},
		// Rule 1: the file matches the hash, so the lines of the record show.
		{"the file matches its record", "workers = 2\nAPI_KEY=old-key\nmode = fast\n", recordOf(t, written),
			pieces("workers = 4\nAPI_KEY=<new-key>\n"),
			[]string{"@@ -1,3 +1,2 @@", "-workers = 2", "-API_KEY=(secret)", "-mode = fast", "+workers = 4", "+API_KEY=(secret) (secret value changed)"}},
		// Rule 1 also when the new content has no secret.
		{"the file matches its record, and the secret goes", "workers = 2\nAPI_KEY=old-key\nmode = fast\n", recordOf(t, written),
			pieces("workers = 2\nmode = fast\n"),
			[]string{"@@ -2 +1,0 @@", "-API_KEY=(secret)"}},
		// Rule 2 and 3: someone changed the file, so its lines can hold any
		// secret. A line shows only as a new line that it fits.
		{"the file differs from its record", "workers = 9\nAPI_KEY=other\nDEBUG=hunter2\n", recordOf(t, written),
			pieces("workers = 4\nAPI_KEY=<new-key>\n"),
			[]string{"@@ -1,3 +1,2 @@", "-" + hidden, "-API_KEY=(secret)", "-" + hidden, "+workers = 4", "+API_KEY=(secret) (secret value changed)"}},
		{"no record, a line that fits none", "PASSWORD=hunter2\nuser = app\n", nil, pieces("user = app\nTOKEN=<t>\n"),
			[]string{"@@ -1 +0,0 @@", "-" + hidden, "@@ -2,0 +2 @@", "+TOKEN=(secret)"}},
		// A removed line that equals a new plain line shows as that line.
		{"no record, a line that equals a new line", "A\nB\nB2\n", nil, pieces("B\nB2\nA\nK=<s>\n"),
			[]string{"@@ -1 +0,0 @@", "-A", "@@ -3,0 +3,2 @@", "+A", "+K=(secret)"}},
		// A new line that is only a secret fits no line.
		{"a line that is only a secret", "anything\n", nil, pieces("<s>\n"),
			[]string{"@@ -1 +1 @@", "-" + hidden, "+(secret)"}},
		// Rule 2: a new line that is a secret and white space fits no line,
		// so no old line shows as it, and the new line has no note.
		{"a line that is white space and a secret", "  name: prod\n  port: 80\n", nil, pieces("  <s>\n"),
			[]string{"@@ -1,2 +1 @@", "-" + hidden, "-" + hidden, "+  (secret)"}},
		{"a line that is a secret between white space", "\tname: prod \n", nil, pieces("\t<s> \n"),
			[]string{"@@ -1 +1 @@", "-" + hidden, "+\t(secret) "}},
		// The note also shows when the line moves past a line that stays.
		{"a line moves and its secret changes", "K=old\nx\n", nil, pieces("x\nK=<new>\n"),
			[]string{"@@ -1 +0,0 @@", "-K=(secret)", "@@ -2,0 +2 @@", "+K=(secret) (secret value changed)"}},
		{"a line moves and its secret stays", "K=same\nx\n", nil, pieces("x\nK=<same>\n"),
			[]string{"@@ -1 +0,0 @@", "-K=(secret)", "@@ -2,0 +2 @@", "+K=(secret)"}},
		{"a line moves, with a record", "K=old\nx\n", recordOf(t, pieces("K=<old>\nx\n")), pieces("x\nK=<new>\n"),
			[]string{"@@ -1 +0,0 @@", "-K=(secret)", "@@ -2,0 +2 @@", "+K=(secret) (secret value changed)"}},
		{"a secret stays next to one that changes", "K=a\nK=b\n", nil, pieces("K=<a>\nK=<c>\n"),
			[]string{"@@ -2 +2 @@", "-K=(secret)", "+K=(secret) (secret value changed)"}},
		{"a secret of two lines", "a\n", nil, pieces("<one\ntwo>\n"),
			[]string{"@@ -1 +1,2 @@", "-" + hidden, "+(secret)", "+(secret)"}},
		{"secrets inside a line", "url=http://u:p@h/db\n", nil, pieces("url=http://<u>:<p2>@h/db\n"),
			[]string{"@@ -1 +1 @@", "-url=http://(secret):(secret)@h/db", "+url=http://(secret):(secret)@h/db (secret value changed)"}},
		{"plain parts differ", "url=http://u:p@other/db\n", nil, pieces("url=http://<u>:<p>@h/db\n"),
			[]string{"@@ -1 +1 @@", "-" + hidden, "+url=http://(secret):(secret)@h/db"}},
		// A record that does not match, and new content without a secret.
		{"a record, new content without a secret", "a\nb\n", recordOf(t, written), pieces("a\nc\n"),
			[]string{"@@ -2 +2 @@", "-" + hidden, "+c"}},
	}
	for _, tt := range tests {
		got := planDiff([]byte(tt.old), tt.new, tt.rec, noHide)
		if !slices.Equal(got, tt.want) {
			t.Errorf("%s:\n got %q\nwant %q", tt.name, got, tt.want)
		}
	}
}

// Secrets in output: two runs that differ only in the values of secrets,
// old and new, print the same diff.
func TestDiffHidesSecretValues(t *testing.T) {
	var outputs []string
	for _, v := range [][2]string{{"hunter2", "s3cret"}, {"q9", "a much longer value = x"}} {
		oldValue, newValue := v[0], v[1]
		written := pieces("user = app\nPASSWORD=<" + oldValue + ">\nend\n")
		next := pieces("user = web\nPASSWORD=<" + newValue + ">\n")
		old := "user = app\nPASSWORD=" + oldValue + "\nend\n"
		for _, rec := range []*record{nil, recordOf(t, written)} {
			got := strings.Join(planDiff([]byte(old), next, rec, noHide), "\n")
			if strings.Contains(got, oldValue) || strings.Contains(got, newValue) {
				t.Errorf("the diff shows a secret:\n%s", got)
			}
			outputs = append(outputs, got)
		}
	}
	if outputs[0] != outputs[2] || outputs[1] != outputs[3] {
		t.Errorf("the diffs differ:\n%s", strings.Join(outputs, "\n---\n"))
	}
}

// Secrets in output: winch keeps a record of a file that it wrote with a
// secret, and deletes it when it writes the file without one.
func TestWriteRecord(t *testing.T) {
	h := modtest.New()
	f := helper.File{Path: "/etc/app.env", Owner: "root", Group: "root", Mode: "0600"}
	if err := write(t, h, f, pieces("KEY=<CANARY>\nplain\n"), nil); err != nil {
		t.Fatal(err)
	}
	if got := h.Text("/etc/app.env"); got != "KEY=CANARY\nplain\n" {
		t.Errorf("the file is %q", got)
	}
	rec, err := readRecord(t.Context(), h, "/etc/app.env")
	if err != nil || rec == nil {
		t.Fatalf("no record: %v", err)
	}
	if !slices.Equal(rec.Lines, []string{"KEY=(secret)", "plain"}) {
		t.Errorf("the lines of the record are %q", rec.Lines)
	}
	path := recordPath(h, "/etc/app.env")
	// Security: winch's files are readable by root only.
	if file := h.Files[path]; file.Mode != "0600" || strings.Contains(string(file.Content), "CANARY") {
		t.Errorf("the record has mode %s and content %s", file.Mode, file.Content)
	}
	if !strings.HasPrefix(path, "/var/lib/winch/projects/test/secrets/") {
		t.Errorf("the record is at %q", path)
	}
	// Its new directories are for root only too. Those of the file are
	// not.
	if !slices.Equal(h.Private, []string{path}) {
		t.Errorf("the writes with private directories are %q", h.Private)
	}
	// Guarantee 3: the record is on the host before the file. When winch
	// stops between the two, the record does not match the file, and the
	// plan hides the lines of the file.
	if want := []string{"write " + path, "write /etc/app.env"}; !slices.Equal(h.Log, want) {
		t.Errorf("the writes are %q", h.Log)
	}

	// Connection: a record that a newer winch wrote fails the host.
	newer, _ := json.Marshal(record{Version: 2})
	saved := h.Files[path].Content
	h.Files[path].Content = newer
	if _, err := readRecord(t.Context(), h, "/etc/app.env"); err == nil || err.Error() != path+" was written by a newer winch; upgrade winch" {
		t.Errorf("a newer record: got %v", err)
	}
	h.Files[path].Content = saved

	// The record goes after the file is written without the secret.
	h.Log = nil
	if err := write(t, h, f, pieces("plain\n"), rec); err != nil {
		t.Fatal(err)
	}
	if rec, err := readRecord(t.Context(), h, "/etc/app.env"); err != nil || rec != nil {
		t.Errorf("the record stays: %v %v", rec, err)
	}
	if want := []string{"write /etc/app.env", "remove " + path}; !slices.Equal(h.Log, want) {
		t.Errorf("the writes are %q", h.Log)
	}
}

// Guarantee 3: winch stops after the record of a file with a new secret
// is on the host, and before the file is. The next plan, with the secret
// removed from the project, shows no secret of the file.
func TestStopBetweenRecordAndFile(t *testing.T) {
	for _, old := range []string{"", "KEY=first\n"} {
		h := modtest.New()
		var rec *record
		if old != "" {
			if err := write(t, h, helper.File{Path: "/etc/app.env"}, pieces("KEY=<first>\n"), nil); err != nil {
				t.Fatal(err)
			}
			rec, _ = readRecord(t.Context(), h, "/etc/app.env")
		}
		// The new record is written, and then the file with the new secret,
		// but winch does not see the end of that write.
		content := pieces("KEY=<second>\nTOKEN=<third>\n")
		lines, _ := shownLines(content)
		next := newRecord(lines, []byte("KEY=second\nTOKEN=third\n"))
		for name, file := range map[string]string{"the old file": old, "the new file": "KEY=second\nTOKEN=third\n"} {
			data, _ := json.Marshal(next)
			h.Put(recordPath(h, "/etc/app.env"), string(data))
			got, err := readRecord(t.Context(), h, "/etc/app.env")
			if err != nil {
				t.Fatal(err)
			}
			diff := strings.Join(planDiff([]byte(file), plain("KEY=none\n"), got, noHide), "\n")
			for _, secret := range []string{"first", "second", "third"} {
				if strings.Contains(diff, secret) {
					t.Errorf("%s, had a record: %v: the diff shows %s:\n%s", name, rec != nil, secret, diff)
				}
			}
		}
	}
}

// Modules, file: when validate fails, the step fails with the output of
// the command, and the record is as it was.
func TestWriteValidateFails(t *testing.T) {
	h := modtest.New()
	h.Put("/etc/app.conf", "old\n")
	h.Commands["app -t"] = modtest.Result{Code: 2, Output: "bad line 1\nmore\n"}
	err := write(t, h, helper.File{Path: "/etc/app.conf", Validate: "app -t"}, pieces("KEY=<s>\n"), nil)
	if err == nil || err.Error() != "validate: exit status 2: bad line 1\nmore" {
		t.Errorf("got %v", err)
	}
	if rec, _ := readRecord(t.Context(), h, "/etc/app.conf"); rec != nil || h.Text("/etc/app.conf") != "old\n" {
		t.Errorf("the file is %q, the record %v", h.Text("/etc/app.conf"), rec)
	}
	// A file that has a record keeps it.
	h = modtest.New()
	h.Commands["app -t"] = modtest.Result{Code: 2}
	if err := write(t, h, helper.File{Path: "/etc/app.conf"}, pieces("KEY=<old>\n"), nil); err != nil {
		t.Fatal(err)
	}
	rec, _ := readRecord(t.Context(), h, "/etc/app.conf")
	if err := write(t, h, helper.File{Path: "/etc/app.conf", Validate: "app -t"}, pieces("KEY=<new>\nmore\n"), rec); err == nil {
		t.Error("validate passed")
	}
	if got, _ := readRecord(t.Context(), h, "/etc/app.conf"); got == nil || !got.matches([]byte("KEY=old\n")) {
		t.Errorf("the record after a failed validate: %+v", got)
	}
	// A command that did not end by itself.
	h.Commands["app -t"] = modtest.Result{Err: helper.ErrLimit, Output: "waiting\n"}
	err = write(t, h, helper.File{Path: "/etc/app.conf", Validate: "app -t"}, pieces("KEY=1\n"), nil)
	if err == nil || err.Error() != "validate: the command ran longer than its limit of 10m: waiting" {
		t.Errorf("got %v", err)
	}
	// An error of the write is not an error of validate. Its message
	// shows the values of the step as the plan shows them.
	shown := shownFile{path: "/etc/(secret)", owner: "(secret)", group: "g(secret)"}
	file := helper.File{Path: "/etc/hunter2", Owner: "hunter3", Group: "ghunter4", Validate: "app -t"}
	for cause, want := range map[error]string{
		helper.ErrNoUser:                "no user (secret) on the host",
		helper.ErrNoGroup:               "no group g(secret) on the host",
		errors.New("permission denied"): "write /etc/(secret): permission denied",
	} {
		h.WriteErr = cause
		err = writeFile(t.Context(), h, file, shown)
		if err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}

// hiding is a host whose filter knows the secret hunter2.
type hiding struct{ *modtest.Host }

func (hiding) Hide(s string) string { return strings.ReplaceAll(s, "hunter2", "(secret)") }

// Secrets in output: the filter runs on the old lines of a file when
// they become lines of a diff, also on the lines of a record. winch
// compares the real content. A new line shows by its label, also when a
// secret has the same text.
func TestDiffFiltersOldLines(t *testing.T) {
	hide := hiding{}.Hide
	got := planDiff([]byte("user=app\npass=hunter2\nhunter2\n"), plain("user=app\npass=hunter2\nend\nhunter2 \n"), nil, hide)
	if want := []string{"@@ -3 +3,2 @@", "-(secret)", "+end", "+hunter2 "}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	written := pieces("KEY=<k>\nold hunter2\n")
	got = planDiff([]byte("KEY=k\nold hunter2\n"), pieces("KEY=<k>\n"), recordOf(t, written), hide)
	if want := []string{"@@ -2 +1,0 @@", "-old (secret)"}; !slices.Equal(got, want) {
		t.Errorf("with a record: got %q, want %q", got, want)
	}

	h := hiding{modtest.New()}
	h.Put("/etc/app.conf", "pass=hunter2\nport 80\n")
	kv := map[string]any{"path": "/etc/app.conf", "content": "pass=hunter2\nport 80\n"}
	if got, _ := modtest.Plan(t, h, newTestStep(t, kv)); got != "ok" {
		t.Errorf("the same content: got %q", got)
	}
	kv["content"] = "pass=hunter2\nport 8080\nhunter2\n"
	h.Put("/etc/app.conf", "pass=hunter2 \nport 80\n")
	if got, _ := modtest.Plan(t, h, newTestStep(t, kv)); got != "~\n@@ -1,2 +1,3 @@\n-pass=(secret) \n-port 80\n+pass=hunter2\n+port 8080\n+hunter2" {
		t.Errorf("a change: got %q", got)
	}
}
