package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
)

// Output: the hosts print one after the other, in the order of the
// project's hosts. A host whose turn has not come holds back its lines
// until the hosts before it are done.
func TestHostWriterWaitsForStart(t *testing.T) {
	var out bytes.Buffer
	first := &hostWriter{w: &out, prefix: "a: "}
	second := &hostWriter{w: &out, prefix: "b: "}
	first.start()
	io.WriteString(second, "1\n2") //nolint:errcheck // a buffer
	io.WriteString(first, "1\n")   //nolint:errcheck // a buffer
	if out.String() != "a: 1\n" {
		t.Errorf("before the second host starts: %q", out.String())
	}
	io.WriteString(first, "2") //nolint:errcheck // a buffer
	first.end()
	second.start()
	io.WriteString(second, "\n3\n") //nolint:errcheck // a buffer
	second.end()
	if want := "a: 1\na: 2\nb: 1\nb: 2\nb: 3\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

// Output: CR LF shows as LF. Then control characters except the tab, and
// Unicode format characters, show as ?.
func TestHostWriterControlCharacters(t *testing.T) {
	var out bytes.Buffer
	h := &hostWriter{w: &out, prefix: "  "}
	h.start()
	io.WriteString(h, "red \x1b[31m\x07\r\na\tb \u009b2J é\x7f\x00\nc\rd\u202e\ufeff\n") //nolint:errcheck // a buffer
	h.end()
	if want := "  red ?[31m?\n  a\tb ?2J é??\n  c?d??\n"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }
func (failWriter) Close() error              { return nil }

type closeBuffer struct {
	bytes.Buffer
	closed bool
}

func (b *closeBuffer) Close() error {
	b.closed = true
	return nil
}

// Output: on one host, text that goes to a pipe or a file passes byte for
// byte.
func TestHostWriterRaw(t *testing.T) {
	var out bytes.Buffer
	h := &hostWriter{w: &out, raw: true}
	io.WriteString(h, "a\r\n\x1b[31m\x00b") //nolint:errcheck // a buffer
	h.end()
	if want := "a\r\n\x1b[31m\x00b"; out.String() != want {
		t.Errorf("got %q, want %q", out.String(), want)
	}
}

// Output: the command reads winch's stdin when that is a pipe or a file.
func TestPiped(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close() //nolint:errcheck // a test pipe
	defer w.Close() //nolint:errcheck // a test pipe
	file, err := os.Open("hosts_test.go")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close() //nolint:errcheck // opened for reading
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer null.Close() //nolint:errcheck // opened for reading
	if !piped(r) || !piped(file) || piped(null) {
		t.Errorf("a pipe: %v, a file: %v, /dev/null: %v", piped(r), piped(file), piped(null))
	}
}

// Output: each of several hosts gets all of stdin.
func TestBroadcast(t *testing.T) {
	var a, b closeBuffer
	broadcast(strings.NewReader("input"), []io.WriteCloser{&a, failWriter{}, &b})
	if a.String() != "input" || b.String() != "input" || !a.closed || !b.closed {
		t.Errorf("got %q %v, %q %v", a.String(), a.closed, b.String(), b.closed)
	}
}
