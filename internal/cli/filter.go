package cli

import (
	"cmp"
	"io"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
)

// filter writes to w and replaces each plaintext of a secret with (secret).
// It writes text at once, except for an end that can be the start of a
// secret: it holds that back until the next write or flush. So a write that
// splits a secret, even at a line end inside it, shows no part of it.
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
		// The line ends at the end of a secret are not part of it: a
		// command can print the secret without them, and the output keeps
		// them.
		t := strings.TrimRight(s.Reveal(), "\r\n")
		if t != "" && !slices.Contains(*f.texts, t) {
			*f.texts = append(*f.texts, t)
		}
	}
	slices.SortFunc(*f.texts, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
}

// hide returns s with each plaintext replaced. Text that winch then
// changes, such as with an indent, passes hide first: a plaintext of
// several lines is not found after the change.
func (f *filter) hide(s string) string {
	var b strings.Builder
	h := &filter{w: &b, texts: f.texts}
	_ = h.write(s, false)
	return b.String()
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

// write writes s with each plaintext replaced. When hold is true, it holds
// back the end of s that can be the start of a longer plaintext.
func (f *filter) write(s string, hold bool) error {
	var texts []string
	if f.texts != nil {
		texts = *f.texts
	}
	var out strings.Builder
	f.held = ""
	// starts returns the end of the longest plaintext that starts at i,
	// or i. partial tells that the text ends inside a plaintext that can
	// start there.
	starts := func(i int) (end int, partial bool) {
		end = i
		for _, t := range texts {
			rest := s[i:]
			if strings.HasPrefix(rest, t) {
				end = max(end, i+len(t))
			} else if len(rest) < len(t) && strings.HasPrefix(t, rest) {
				partial = true
			}
		}
		return end, partial
	}
	for i := 0; i < len(s); {
		end, partial := starts(i)
		// Plaintexts that overlap show as one: no part of either shows.
		for j := i + 1; j < end; j++ {
			e, p := starts(j)
			end, partial = max(end, e), partial || p
		}
		if hold && partial {
			f.held = s[i:]
			break
		}
		if end > i {
			out.WriteString("(secret)")
			i = end
			continue
		}
		out.WriteByte(s[i])
		i++
	}
	_, err := io.WriteString(f.w, out.String())
	return err
}
