package cli

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/eval"
)

// Secrets in output: the filter shows each value of a secret as
// (secret), even when a write splits it.
func TestFilter(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret("abc"), eval.NewSecret("abcd"), eval.NewSecret("")})}
	fmt.Fprint(f, "x ab")
	fmt.Fprint(f, "cd y abc\nlast ab")
	fmt.Fprint(f, "c")
	f.flush()
	want := "x (secret) y (secret)\nlast (secret)"
	if b.String() != want {
		t.Errorf("got %q, want %q", b.String(), want)
	}
}

// Secrets in output: a two-line secret that arrives in two writes, split
// at its line end, does not show, not even in part.
func TestFilterTwoLines(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret(canary + "\n" + canary)})}
	fmt.Fprint(f, "key: "+canary+"\n")
	// The filter holds back the whole line, because the next write can
	// still turn part of it into (secret).
	if b.String() != "" {
		t.Errorf("after the first part: %q", b.String())
	}
	fmt.Fprint(f, canary+"\nend\n")
	f.flush()
	if b.String() != "key: (secret)\nend\n" {
		t.Errorf("got %q", b.String())
	}
}

// A prompt without a line end shows immediately, unless its end can be
// the start of a secret.
func TestFilterPrompt(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret("hunter2")})}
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

// Secrets in output: no secret shows, and the result does not depend on
// how the writes split the text.
func FuzzFilter(f *testing.F) {
	f.Add("abc", "abcd", "x abcd y abc\nlast abc", uint64(1))
	f.Add("a\nb", "b", "a\nb a\n", uint64(2))
	f.Add("aab", "ab", "aaab", uint64(3))
	f.Add("\n", "ab\n", "x\nab\n", uint64(4))
	f.Fuzz(func(t *testing.T, a, b, text string, seed uint64) {
		// Skip a secret that shares a character with (secret): the check
		// below could find it in the mark itself.
		if strings.ContainsAny(a+b, "(secret)") {
			t.Skip()
		}
		secrets := []eval.Secret{eval.NewSecret(a), eval.NewSecret(b)}
		var whole, split bytes.Buffer
		w := &filter{w: &whole, texts: secretTexts(secrets)}
		fmt.Fprint(w, text)
		w.flush()
		s := &filter{w: &split, texts: secretTexts(secrets)}
		rng := rand.New(rand.NewPCG(seed, 0))
		for rest := text; rest != ""; {
			n := 1 + rng.IntN(len(rest))
			fmt.Fprint(s, rest[:n])
			rest = rest[n:]
		}
		s.flush()

		if whole.String() != split.String() {
			t.Fatalf("got %q in one write, %q in several", whole.String(), split.String())
		}
		for _, secret := range []string{a, b} {
			// The filter does not match the line ends at the end of a secret.
			secret = strings.TrimRight(secret, "\r\n")
			if secret != "" && strings.Contains(split.String(), secret) {
				t.Fatalf("got %q, which contains %q", split.String(), secret)
			}
		}
	})
}

// Secrets in output: when two secrets overlap in the output, no part of
// either shows, even when a write splits them.
func TestFilterOverlap(t *testing.T) {
	for _, parts := range [][]string{{"x abcdef y\n"}, {"x abcd", "ef y\n"}, {"x abc", "def y\n"}, {"x a", "bcde", "f y\n"}} {
		var b bytes.Buffer
		f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret("abcd"), eval.NewSecret("cdef")})}
		for _, p := range parts {
			fmt.Fprint(f, p)
		}
		f.flush()
		if b.String() != "x (secret) y\n" {
			t.Errorf("%q: got %q", parts, b.String())
		}
	}
}

// Secrets in output: a secret of several lines that a command prints
// without its last line end does not show.
func TestFilterNoLastLineEnd(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret("-----BEGIN-----\n" + canary + "\n-----END-----\n")})}
	fmt.Fprint(f, "key: -----BEGIN-----\n"+canary+"\n-----END-----")
	f.flush()
	if b.String() != "key: (secret)" {
		t.Errorf("got %q", b.String())
	}
}

// Secrets in output: the line ends at the end of a secret stay in the
// output.
func TestFilterKeepsLineEnd(t *testing.T) {
	var b bytes.Buffer
	f := &filter{w: &b, texts: secretTexts([]eval.Secret{eval.NewSecret(canary + "\n")})}
	fmt.Fprint(f, "password: "+canary+"\nnext line\n")
	f.flush()
	if b.String() != "password: (secret)\nnext line\n" {
		t.Errorf("got %q", b.String())
	}
}
