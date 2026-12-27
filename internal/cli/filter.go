package cli

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
)

// filter writes text from a host to w with each secret value replaced
// by (secret). It passes text through at once, except when the text ends
// in what may be the start of a secret. Then it holds back the line with
// that start until the next Write or flush. A secret that is split
// across writes is still hidden, even when the split is at a newline
// inside it, and w never gets part of a line that can still change.
type filter struct {
	w     io.Writer
	texts []string // the values of the secrets
	held  string
}

func secretTexts(secrets []eval.Secret) []string {
	var texts []string
	for _, s := range secrets {
		// Trailing newlines are not part of the value to look for: a
		// command can print the secret without them. When it prints them,
		// they stay in the output.
		if t := strings.TrimRight(s.Reveal(), "\r\n"); t != "" {
			texts = append(texts, t)
		}
	}
	return texts
}

// hide returns text with each secret value replaced by (secret). Call
// it before winch changes the text, for example with an indent: a secret
// that spans lines no longer matches after the change.
func hide(texts []string, s string) string {
	var b strings.Builder
	_ = (&filter{w: &b, texts: texts}).write(s, false)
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

// write writes s with each secret value replaced. With hold, it holds
// back the last line of s if s ends in what may be the start of a value.
func (f *filter) write(s string, hold bool) error {
	f.held = ""
	// starts returns the end of the longest value that starts at i, or i.
	// partial reports whether s ends inside a value that may start at i.
	starts := func(i int) (end int, partial bool) {
		end = i
		for _, t := range f.texts {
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
	// The start of the last line in s and in out.
	lineIn, lineOut := 0, 0
	for i := 0; i < len(s); {
		end, partial := starts(i)
		// Values that overlap show as one: no part of either shows.
		for j := i + 1; j < end; j++ {
			e, p := starts(j)
			end, partial = max(end, e), partial || p
		}
		if hold && partial {
			f.held = s[lineIn:]
			out = out[:lineOut]
			break
		}
		if end > i {
			out = append(out, "(secret)"...)
			i = end
			continue
		}
		out = append(out, s[i])
		i++
		if s[i-1] == '\n' {
			lineIn, lineOut = i, len(out)
		}
	}
	_, err := f.w.Write(out)
	return err
}

// stream is stdout or stderr of winch.
type stream struct {
	io.Writer
	color bool
}

// The colors are SGR codes.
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
var markColors = map[byte]int{'+': green, '-': red, '~': yellow, '!': cyan, '@': cyan}

func colors(terminal bool) bool {
	return terminal && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// paint returns text in a color, when the stream has colors. The color 0
// is no color.
func (s *stream) paint(color int, text string) string {
	if !s.color || color == 0 || text == "" {
		return text
	}
	return fmt.Sprintf("\x1b[%dm%s\x1b[m", color, text)
}

func (s *stream) errorf(format string, a ...any) {
	fmt.Fprintln(s, s.paint(red, fmt.Sprintf(format, a...)))
}
