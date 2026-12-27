package cli

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/davidklassen/winch/internal/project"
)

// progress prints the lines of a run, and says what each busy host does
// now: in status lines under the output at a terminal, and else in a line
// for a host that is at one step for 30 seconds.
type progress struct {
	mu             sync.Mutex
	stdout, stderr *filter
	hosts          []*project.Host
	busy           map[string]*busyHost
	now            func() time.Time
	term           bool // status lines
	// size returns the width and the height of the terminal.
	size  func() (int, int)
	drawn int // the status lines on the terminal
	ticks int
	done  chan struct{}
	wg    sync.WaitGroup
}

type busyHost struct {
	what  string // as the output shows it
	since time.Time
	said  int // the lines of still running that the step has printed
	// last is the last line that the command of the step printed, and
	// rest the start of the line after it.
	last, rest []byte
}

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

const stillRunning = 30 * time.Second

func newProgress(stdout, stderr *filter, hosts []*project.Host) *progress {
	p := &progress{stdout: stdout, stderr: stderr, hosts: hosts, busy: map[string]*busyHost{}, now: time.Now}
	p.term = statusLines(isTerminal(stdout.w), isTerminal(stderr.w))
	p.size = func() (int, int) {
		w, h, err := term.GetSize(int(stderr.w.(*os.File).Fd()))
		// A terminal can have no size, such as one that a program made.
		if err != nil || w <= 0 || h <= 0 {
			return 80, 24
		}
		return w, h
	}
	return p
}

func statusLines(stdout, stderr bool) bool {
	return stdout && stderr && os.Getenv("TERM") != "dumb"
}

func (p *progress) start() {
	every := time.Second
	if p.term {
		every = 100 * time.Millisecond
	}
	p.done = make(chan struct{})
	p.wg.Go(func() {
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-p.done:
				return
			case <-t.C:
				p.tick()
			}
		}
	})
}

func (p *progress) stop() {
	close(p.done)
	p.wg.Wait()
}

// at says what a host does now. The host is not busy when what is "":
// its status line goes at once, so that none stays when the run ends.
func (p *progress) at(host, what string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if what == "" {
		delete(p.busy, host)
		p.erase()
		p.draw()
		return
	}
	p.busy[host] = &busyHost{what: clean(p.stderr.hide(what)), since: p.now()}
}

// output returns the writer for the output of the commands of a host,
// after the secret filter.
func (p *progress) output(host string) io.Writer {
	return &hostOutput{p: p, host: host}
}

type hostOutput struct {
	p    *progress
	host string
}

func (o *hostOutput) Write(text []byte) (int, error) {
	o.p.mu.Lock()
	defer o.p.mu.Unlock()
	b := o.p.busy[o.host]
	if b == nil || len(text) == 0 {
		return len(text), nil
	}
	b.rest = append(b.rest, text...)
	for {
		line, rest, ok := bytes.Cut(b.rest, []byte("\n"))
		if !ok {
			break
		}
		if line = bytes.TrimSuffix(line, []byte("\r")); len(line) > 0 {
			b.last = line
		}
		b.rest = rest
	}
	// A command can print a long text without a line end.
	if len(b.rest) > 2*outputLimit {
		b.rest = append(b.rest[:0], b.rest[len(b.rest)-outputLimit:]...)
	}
	return len(text), nil
}

func (b *busyHost) line() string {
	text := b.last
	if len(b.rest) > 0 {
		text = b.rest[max(0, len(b.rest)-outputLimit):]
	}
	return clean(string(text))
}

// print prints lines on w, above the status lines.
func (p *progress) print(w *filter, lines *styled) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.erase()
	w.print(lines)
	p.draw()
}

func (p *progress) fail(host string, err error) {
	p.print(p.stderr, new(styled).add(red, hostLine(p.stderr, host, err.Error())).add(0, "\n"))
}

func (p *progress) tick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.term {
		p.erase()
		p.draw()
		p.ticks++
		return
	}
	for _, h := range p.hosts {
		b := p.busy[h.Name]
		if b == nil {
			continue
		}
		n := int(p.now().Sub(b.since) / stillRunning)
		if n <= b.said {
			continue
		}
		b.said = n
		text := fmt.Sprintf("%s: still running (%ds)", b.what, n*int(stillRunning/time.Second))
		if last := b.line(); last != "" {
			text += ": " + last
		}
		fmt.Fprintln(p.stderr, hostLine(p.stderr, h.Name, text))
	}
}

func (p *progress) erase() {
	if p.drawn == 0 {
		return
	}
	fmt.Fprintf(p.stderr.w, "\x1b[%dA\x1b[J", p.drawn) //nolint:errcheck // the terminal
	p.drawn = 0
}

// draw prints the status lines under the output: one for each busy host,
// on at most half the height of the terminal. The lines do not pass the
// secret filter again: it would replace a short secret in the codes for
// the terminal. The filters hold back only whole lines, so the status
// lines start at the start of a line.
func (p *progress) draw() {
	if !p.term {
		return
	}
	width, height := p.size()
	var busy []*project.Host
	for _, h := range p.hosts {
		if p.busy[h.Name] != nil {
			busy = append(busy, h)
		}
	}
	most := max(height/2, 1)
	more := 0
	if len(busy) > most {
		more = len(busy) - most + 1
		busy = busy[:most-1]
	}
	frame := spinner[p.ticks%len(spinner)]
	var b strings.Builder
	for _, h := range busy {
		st := p.busy[h.Name]
		sec := int(p.now().Sub(st.since) / time.Second)
		head, last := statusLine(fmt.Sprintf("%c %s: ", frame, p.stderr.hide(h.Name)), oneColumn.Replace(st.what),
			fmt.Sprintf(" (%d:%02d)", sec/60, sec%60), oneColumn.Replace(st.line()), width)
		b.WriteString(head)
		switch {
		case last != "" && p.stderr.color:
			fmt.Fprintf(&b, "  \x1b[%dm%s\x1b[m", dim, last)
		case last != "":
			b.WriteString("  " + last)
		}
		b.WriteByte('\n')
	}
	if more > 0 {
		fmt.Fprintf(&b, "and %d more hosts\n", more)
	}
	if b.Len() == 0 {
		return
	}
	// The terminal cuts a line that is wider than winch counts, such as
	// one with wide characters. A line that wraps would stay after erase.
	io.WriteString(p.stderr.w, "\x1b[?7l"+b.String()+"\x1b[?7h") //nolint:errcheck // the terminal
	p.drawn = strings.Count(b.String(), "\n")
}

// oneColumn makes a tab one column wide, as statusLine counts it.
var oneColumn = strings.NewReplacer("\t", " ")

// statusLine returns a status line that fits the width, in two parts:
// the host with its step and time, and the line of the command. A line
// that is longer loses the end of the line of the command first, and
// then the end of the step.
func statusLine(host, what, elapsed, last string, width int) (string, string) {
	head := host + what + elapsed
	room := width - utf8.RuneCountInString(head)
	switch fixed := utf8.RuneCountInString(host + elapsed); {
	case room >= 0 && last == "":
		return head, ""
	case room >= 0:
		return head, cut(last, room-2)
	case width > fixed:
		return host + cut(what, width-fixed) + elapsed, ""
	}
	return cut(head, width), ""
}

// cut returns s when it has at most n characters, and else its start
// with … at the end, n characters in all.
func cut(s string, n int) string {
	r := []rune(s)
	switch {
	case len(r) <= n:
		return s
	case n <= 0:
		return ""
	}
	return string(r[:n-1]) + "…"
}
