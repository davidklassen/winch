package cli

import (
	"bytes"
	"cmp"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
)

// filter writes to w and replaces each plaintext of a secret with (secret).
// It writes text at once, except for a line with an end that can be the
// start of a secret: it holds that line back until the next write or
// flush. So a write that splits a secret, even at a line end inside it,
// shows no part of it, and w never has a part of a line that may change.
type filter struct {
	w     io.Writer
	texts *[]string // the plaintexts, longest first, shared by stdout and stderr
	held  styled
	color bool
}

// styled is text in parts with colors. The filter replaces the secrets
// in the whole text, and then adds the colors.
type styled struct {
	text  string
	color []byte // the color of each byte of text, or 0
}

// The colors are the numbers that a terminal knows them by.
const (
	bold   = 1
	dim    = 2
	red    = 31
	green  = 32
	yellow = 33
	cyan   = 36
)

// markColors are the colors of the marks, and of the lines of a diff
// that start with them.
var markColors = map[byte]byte{'+': green, '-': red, '~': yellow, '!': cyan, '@': cyan}

func (t *styled) add(color byte, s string) *styled {
	t.text += s
	t.color = append(t.color, bytes.Repeat([]byte{color}, len(s))...)
	return t
}

func colors(terminal bool) bool {
	return terminal && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

func (f *filter) print(t *styled) {
	_ = f.write(styled{f.held.text + t.text, slices.Concat(f.held.color, t.color)}, true)
}

func (f *filter) errorf(format string, a ...any) {
	f.print(new(styled).add(red, fmt.Sprintf(format, a...)).add(0, "\n"))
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
	_ = h.write(*new(styled).add(0, s), false)
	return b.String()
}

func (f *filter) Write(p []byte) (int, error) {
	f.held.add(0, string(p))
	if err := f.write(f.held, true); err != nil {
		return 0, err
	}
	return len(p), nil
}

// flush writes the text that it holds back.
func (f *filter) flush() {
	_ = f.write(f.held, false)
}

// write writes t with each plaintext replaced. When hold is true, it
// holds back the last line of t when its end can be the start of a longer
// plaintext.
func (f *filter) write(t styled, hold bool) error {
	var texts []string
	if f.texts != nil {
		texts = *f.texts
	}
	s := t.text
	f.held = styled{}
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
	var out []byte
	color := byte(0)
	emit := func(c byte, text string) {
		if f.color && c != color {
			if color != 0 {
				out = append(out, "\x1b[m"...)
			}
			if c != 0 {
				out = fmt.Appendf(out, "\x1b[%dm", c)
			}
			color = c
		}
		out = append(out, text...)
	}
	// The start of the last line in s and in out, and its color there.
	lineIn, lineOut, lineColor := 0, 0, color
	for i := 0; i < len(s); {
		end, partial := starts(i)
		// Plaintexts that overlap show as one: no part of either shows.
		for j := i + 1; j < end; j++ {
			e, p := starts(j)
			end, partial = max(end, e), partial || p
		}
		if hold && partial {
			f.held = styled{s[lineIn:], t.color[lineIn:]}
			out, color = out[:lineOut], lineColor
			break
		}
		if end > i {
			emit(t.color[i], "(secret)")
			i = end
			continue
		}
		emit(t.color[i], s[i:i+1])
		i++
		if s[i-1] == '\n' {
			lineIn, lineOut, lineColor = i, len(out), color
		}
	}
	emit(0, "")
	_, err := f.w.Write(out)
	return err
}
