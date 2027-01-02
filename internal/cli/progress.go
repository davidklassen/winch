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

// progress prints the lines of a run and shows what each busy host is
// doing. At a terminal it draws status lines below the output. Otherwise
// it prints a line for each 30 seconds that a host spends on one step.
type progress struct {
	mu             sync.Mutex
	stdout, stderr *stream
	hosts          []*project.Host
	busy           map[string]*busyHost
	now            func() time.Time
	term           bool // draw status lines
	ended          bool // winch ends at once, and prints nothing more
	// size returns the width and the height of the terminal.
	size  func() (int, int)
	drawn int // the number of status lines on the terminal
	ticks int
	done  chan struct{}
	wg    sync.WaitGroup
}

type busyHost struct {
	what  string // what the host is doing, cleaned for printing
	since time.Time
	said  int // how many "still running" lines the step has printed
	// last is the last line that the command of the step printed, and
	// rest the start of the line after it.
	last, rest []byte
}

var spinner = []rune("⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏")

const stillRunning = 30 * time.Second

func newProgress(stdout, stderr *stream, hosts []*project.Host) *progress {
	p := &progress{stdout: stdout, stderr: stderr, hosts: hosts, busy: map[string]*busyHost{}, now: time.Now}
	p.term = statusLines(isTerminal(stdout.Writer), isTerminal(stderr.Writer))
	p.size = func() (int, int) {
		w, h, err := term.GetSize(int(stderr.Writer.(*os.File).Fd()))
		// A terminal can report no size, for example a pty that
		// a program opened.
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

// at records what a host is doing. An empty what means that the host
// is idle: its status line is erased at once, so that none is left when
// the run ends.
func (p *progress) at(host, what string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if what == "" {
		delete(p.busy, host)
		p.erase()
		p.draw()
		return
	}
	p.busy[host] = &busyHost{what: clean(what), since: p.now()}
}

// output returns the writer that gets the command output of a host
// after the secret filter. It keeps the last line for the status line.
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

// end prints the line on stderr. Nothing prints after it.
func (p *progress) end(line string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.erase()
	fmt.Fprint(p.stderr, line)
	p.term, p.ended = false, true
}

// print prints lines on w, above the status lines.
func (p *progress) print(w io.Writer, lines string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		return
	}
	p.erase()
	fmt.Fprint(w, lines)
	p.draw()
}

func (p *progress) fail(host string, err error) {
	p.print(p.stderr, p.stderr.paint(red, hostLine(host, err.Error()))+"\n")
}

func (p *progress) tick() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.ended {
		return
	}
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
		fmt.Fprintln(p.stderr, hostLine(h.Name, text))
	}
}

func (p *progress) erase() {
	if p.drawn == 0 {
		return
	}
	fmt.Fprintf(p.stderr, "\x1b[%dA\x1b[J", p.drawn)
	p.drawn = 0
}

// draw prints the status lines under the output: one for each busy host,
// on at most half the height of the terminal.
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
		head, last := statusLine(fmt.Sprintf("%c %s: ", frame, h.Name), oneColumn.Replace(st.what),
			fmt.Sprintf(" (%d:%02d)", sec/60, sec%60), oneColumn.Replace(st.line()), width)
		b.WriteString(head)
		if last != "" {
			b.WriteString("  " + p.stderr.paint(dim, last))
		}
		b.WriteByte('\n')
	}
	if more > 0 {
		fmt.Fprintf(&b, "and %d more hosts\n", more)
	}
	if b.Len() == 0 {
		return
	}
	// Autowrap is off while the status lines print, so the terminal cuts
	// a line that is wider than winch counted, such as one with wide
	// characters. A line that wrapped would stay on the screen after erase.
	io.WriteString(p.stderr, "\x1b[?7l"+b.String()+"\x1b[?7h") //nolint:errcheck // a write to the terminal
	p.drawn = strings.Count(b.String(), "\n")
}

// oneColumn makes a tab one column wide, as statusLine counts it.
var oneColumn = strings.NewReplacer("\t", " ")

// statusLine returns a status line that fits width, in two parts: the
// host with its step and elapsed time, and the last line that the command
// printed. When the line is too long, the output of the command is cut
// first, and then the step.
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

// cut shortens s to at most n characters. A shortened s ends in ….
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
