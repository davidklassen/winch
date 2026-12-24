package cli

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/davidklassen/winch/internal/eval"
)

// Every line of output: the filter shows each plaintext of a secret as
// (secret), even when a write splits it.
func TestFilter(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b}
	fmt.Fprint(f, "before abcd\n")
	f.add([]eval.Secret{eval.NewSecret("abc"), eval.NewSecret("abcd"), eval.NewSecret("")})
	fmt.Fprint(f, "x ab")
	fmt.Fprint(f, "cd y abc\nlast ab")
	fmt.Fprint(f, "c")
	f.flush()
	want := "before abcd\nx (secret) y (secret)\nlast (secret)"
	if b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
}

// Every line of output: when a secret of two lines is written in two parts
// at its line end, no part of it shows.
func TestFilterTwoLines(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b}
	f.add([]eval.Secret{eval.NewSecret(canary + "\n" + canary)})
	fmt.Fprint(f, "key: "+canary+"\n")
	if b.String() != "key: " {
		t.Errorf("after the first part: %q", b.String())
	}
	fmt.Fprint(f, canary+"\nend\n")
	f.flush()
	if b.String() != "key: (secret)\nend\n" {
		t.Errorf("got %q", b.String())
	}
}

// A prompt without a line end shows at once, unless its end can be the
// start of a secret.
func TestFilterPrompt(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b}
	f.add([]eval.Secret{eval.NewSecret("hunter2")})
	fmt.Fprint(f, "Continue? ")
	if b.String() != "Continue? " {
		t.Errorf("got %q", b.String())
	}
	fmt.Fprint(f, "hun")
	if b.String() != "Continue? " {
		t.Errorf("got %q", b.String())
	}
	fmt.Fprint(f, "t")
	f.flush()
	if b.String() != "Continue? hunt" {
		t.Errorf("got %q", b.String())
	}
}
