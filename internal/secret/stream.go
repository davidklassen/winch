package secret

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"
)

const (
	// streamLine is the most that a Stream holds of a line without its end.
	streamLine = 64 << 10
	// streamTail is what a Stream holds of the end of such a line: the start
	// of a token that is not complete yet stays in it.
	streamTail = 4 << 10
)

// Stream filters output that arrives in parts, and writes it to w while it
// arrives. It writes whole lines: the text after the last newline waits for
// its newline, for the Close, or for streamLine bytes. A value, a token, or a
// key block that starts in one part and ends in a later one is one match, as
// in Filter.Parts. Bytes that are not UTF-8 pass as they are.
type Stream struct {
	f *Filter
	w io.Writer
	// terminal replaces each control character with "?", as PrintableLines
	// does.
	terminal bool
	// held is the text that waits.
	held []byte
	// inKey is true when the written text ends inside a private key block.
	inKey bool
	// inMark is true when the written text ends inside a match, in the line
	// of its Mark.
	inMark bool
}

func (f *Filter) Stream(w io.Writer, terminal bool) *Stream {
	return &Stream{f: f, w: w, terminal: terminal}
}

func (s *Stream) Write(p []byte) (int, error) {
	s.held = append(s.held, p...)
	if err := s.flush(false); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close writes the text that waits.
func (s *Stream) Close() error { return s.flush(true) }

func (s *Stream) flush(all bool) error {
	// Nothing passes yet, and the next part brings the same text again.
	if !all && len(s.held) <= streamLine && bytes.IndexByte(s.held, '\n') < 0 {
		return nil
	}
	text := string(s.held)
	marked, set := s.f.mark(text)
	cut := len(text)
	if !all {
		cut = strings.LastIndexByte(text, '\n') + 1
		if len(text)-cut > streamLine {
			cut = len(text) - streamTail
		}
		cut = min(cut, len(text)-s.f.started(text))
		// A key header or footer that the cut splits would start or end no
		// block.
		edges := append(keyBegin.FindAllStringIndex(text, -1), keyEnd.FindAllStringIndex(text, -1)...)
		for moved := true; moved; {
			moved = false
			// A match that the cut splits would show its end with the next
			// part.
			for cut > 0 && cut < len(text) && marked[cut-1] && marked[cut] {
				cut--
			}
			for _, m := range edges {
				if m[0] < cut && cut < m[1] {
					cut, moved = m[0], true
				}
			}
		}
	}
	text, marked = text[:cut], marked[:cut]
	if s.inKey && s.inMark {
		// keyBlocks leaves the white space at the start of a line, and text
		// starts in the middle of one.
		set(0, len(text)-len(strings.TrimLeft(text, " \t")))
	}
	s.inKey = keyBlocks(text, s.inKey, set)
	out := split(text, marked, []string{text})[0]
	if cut > 0 {
		if s.inMark && marked[0] {
			out = strings.TrimPrefix(out, Mark)
		}
		s.inMark = marked[cut-1] && text[cut-1] != '\n'
	}
	if s.terminal {
		out = printableBytes(out)
	}
	s.held = s.held[:copy(s.held, s.held[cut:])]
	if out == "" {
		return nil
	}
	_, err := io.WriteString(s.w, out)
	return err
}

// started returns the length of the longest end of text that is the start of
// a value, and not all of it: more text can complete the value.
func (f *Filter) started(text string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	longest := 0
	for v := range f.values {
		for n := min(len(v)-1, len(text)); n > longest; n-- {
			if strings.HasSuffix(text, v[:n]) {
				longest = n
			}
		}
	}
	return longest
}

// printableBytes is PrintableLines for text that is not all UTF-8: a byte
// that is no UTF-8 stays.
func printableBytes(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r != '\n' && Unprintable(r) {
			b.WriteByte('?')
		} else {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}
