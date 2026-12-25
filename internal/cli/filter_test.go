package cli

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"strings"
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

// Every line of output: no secret shows, and the result does not depend on
// how the writes split the text.
func FuzzFilter(f *testing.F) {
	f.Add("abc", "abcd", "x abcd y abc\nlast abc", uint64(1))
	f.Add("a\nb", "b", "a\nb a\n", uint64(2))
	f.Add("aab", "ab", "aaab", uint64(3))
	f.Fuzz(func(t *testing.T, a, b, text string, seed uint64) {
		// A secret made of these characters also occurs in (secret).
		if strings.ContainsAny(a+b, "(secret)") {
			t.Skip()
		}
		secrets := []eval.Secret{eval.NewSecret(a), eval.NewSecret(b)}
		var whole, split bytes.Buffer
		w := &filter{w: &whole}
		w.add(secrets)
		fmt.Fprint(w, text)
		w.flush()
		s := &filter{w: &split}
		s.add(secrets)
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
			if secret != "" && strings.Contains(split.String(), secret) {
				t.Fatalf("got %q, which contains %q", split.String(), secret)
			}
		}
	})
}
