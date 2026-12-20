package cli

import (
	"cmp"
	"io"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
)

// filter writes to w with each plaintext of a secret as (secret). It writes
// text at once, except for an end that can be the start of a secret: it
// holds that back until the next write or flush, so that a write that
// splits a secret, even at a line end in it, does not show a part.
type filter struct {
	w     io.Writer
	texts *[]string // the plaintexts, longest first, shared by stdout and stderr
	held  string
}

// add adds the plaintexts of secrets to the filter.
func (f *filter) add(secrets []eval.Secret) {
	if f.texts == nil {
		f.texts = new([]string)
	}
	for _, s := range secrets {
		if s.Reveal() != "" {
			*f.texts = append(*f.texts, s.Reveal())
		}
	}
	slices.SortFunc(*f.texts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
}

func (f *filter) Write(p []byte) (int, error) {
	if err := f.write(f.held+string(p), true); err != nil {
		return 0, err
	}
	return len(p), nil
}

// flush writes the text that it holds back.
func (f *filter) flush() {
	_ = f.write(f.held, false)
}

// write writes s with each plaintext replaced. When hold is true, it keeps
// back the end of s from the first place where the rest of s is the start
// of a longer plaintext.
func (f *filter) write(s string, hold bool) error {
	var texts []string
	if f.texts != nil {
		texts = *f.texts
	}
	var out strings.Builder
	f.held = ""
	for i := 0; i < len(s); {
		rest := s[i:]
		if hold && slices.ContainsFunc(texts, func(t string) bool {
			return len(rest) < len(t) && strings.HasPrefix(t, rest)
		}) {
			f.held = rest
			break
		}
		if j := slices.IndexFunc(texts, func(t string) bool { return strings.HasPrefix(rest, t) }); j >= 0 {
			out.WriteString("(secret)")
			i += len(texts[j])
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	_, err := io.WriteString(f.w, out.String())
	return err
}
