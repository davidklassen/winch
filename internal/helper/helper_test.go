package helper

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Facts: os.id, os.version, and os.codename. The helper reads
// them from /etc/os-release.
func TestOSRelease(t *testing.T) {
	tests := []struct {
		text                  string
		id, version, codename string
	}{
		{"PRETTY_NAME=\"Debian GNU/Linux 13 (trixie)\"\nNAME=\"Debian GNU/Linux\"\nVERSION_ID=\"13\"\nVERSION=\"13 (trixie)\"\nVERSION_CODENAME=trixie\nDEBIAN_VERSION_FULL=13.2\nID=debian\n",
			"debian", "13", "trixie"},
		{"NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nVERSION_CODENAME=noble\nID=ubuntu\nID_LIKE=debian\nUBUNTU_CODENAME=noble\n",
			"ubuntu", "24.04", "noble"},
		{"# a comment\n\nID='debian'\n", "debian", "", ""},
	}
	for _, tt := range tests {
		id, version, codename := osRelease(tt.text)
		if id != tt.id || version != tt.version || codename != tt.codename {
			t.Errorf("got %q %q %q, want %q %q %q", id, version, codename, tt.id, tt.version, tt.codename)
		}
	}
}

// Connection: a helper that no run used for 7 days is deleted.
func TestSweep(t *testing.T) {
	bin := t.TempDir()
	now := time.Now()
	ages := map[string]time.Duration{
		"self":   30 * 24 * time.Hour,
		"old":    7*24*time.Hour + time.Minute,
		"recent": 7*24*time.Hour - time.Minute,
	}
	for name, age := range ages {
		path := filepath.Join(bin, name)
		if err := os.WriteFile(path, nil, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, now.Add(-age), now.Add(-age)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Sweep(filepath.Join(bin, "self"), now); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "old")); err == nil {
		t.Error("the helper that no run used for 7 days is still there")
	}
	if _, err := os.Stat(filepath.Join(bin, "recent")); err != nil {
		t.Error(err)
	}
	// A sweep 7 days later deletes the helper that the first run used, and
	// keeps the helper that runs the sweep.
	if err := Sweep(filepath.Join(bin, "recent"), now.Add(7*24*time.Hour+time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "self")); err == nil {
		t.Error("the helper that the first run used is still there, 7 days later")
	}
	if err := Sweep(filepath.Join(bin, "recent"), now.Add(15*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(bin, "recent")); err != nil {
		t.Error(err)
	}
}

// A reply carries a known error as a number, so the caller finds it
// whatever its text is.
func TestReplyError(t *testing.T) {
	for _, err := range []error{ErrNoUser, ErrNoGroup, ErrNoDir, ErrNotDir, ErrLimit, ErrLink} {
		var r Reply
		r.fail(err)
		if r.Known == 0 || r.Err != err.Error() {
			t.Errorf("%v: the reply has %d %q", err, r.Known, r.Err)
		}
		r.Err = "other words"
		if got := r.Error(); !errors.Is(got, err) {
			t.Errorf("%v: got %v", err, got)
		}
	}
	var r Reply
	r.fail(nil)
	if r.Error() != nil {
		t.Errorf("no error: got %v", r.Error())
	}
	r.fail(fmt.Errorf("start the command: %w", os.ErrPermission))
	if got := r.Error(); r.Known != 0 || got == nil || got.Error() != "start the command: permission denied" {
		t.Errorf("another error: got %d %v", r.Known, got)
	}
	// A number that this winch does not know.
	r.Known = 99
	if got := r.Error(); got == nil || got.Error() != "start the command: permission denied" {
		t.Errorf("an unknown number: got %v", got)
	}
}
