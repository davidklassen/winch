package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/remote"
)

func target(p *project.Project, h *project.Host, o options) remote.Target {
	t := remote.Target{Name: h.Name, Address: h.Address, User: h.User, Config: p.SSHConfig}
	if o.user != "" {
		t.User = o.user
	}
	return t
}

// single returns the writer for one output stream of exec on one host. A
// terminal gets the text cleaned and with the secrets hidden, like all text
// from a host. A pipe or a file gets the bytes of the command, and no secret is
// hidden. /dev/null is a character device, so it counts as a terminal.
func single(w *stream) *hostWriter {
	return &hostWriter{w: w, raw: fileMode(w.Writer)&os.ModeCharDevice == 0}
}

// piped reports whether r is a pipe or a file.
func piped(r io.Reader) bool {
	mode := fileMode(r)
	return mode&os.ModeNamedPipe != 0 || mode.IsRegular()
}

// fileMode returns os.ModeIrregular when f is not an open file.
func fileMode(f any) os.FileMode {
	if file, ok := f.(*os.File); ok {
		if info, err := file.Stat(); err == nil {
			return info.Mode()
		}
	}
	return os.ModeIrregular
}

// clean replaces each control character except tab and newline, and
// each Unicode format character, with ?.
func clean(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.In(r, unicode.Cc, unicode.Cf) && r != '\t' && r != '\n' {
			return '?'
		}
		return r
	}, s)
}

// hostWriter writes the text from one host line by line, each line after
// a prefix. It keeps the lines until start, so that hosts print in order.
// A raw hostWriter passes the text as it comes.
type hostWriter struct {
	mu     sync.Mutex
	w      io.Writer
	prefix string
	raw    bool
	lines  []byte // the lines that wait for start
	rest   []byte // the start of a line that has not ended
	live   bool
}

func (h *hostWriter) Write(p []byte) (int, error) {
	if h.raw {
		return h.w.Write(p)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.rest = append(h.rest, p...)
	for {
		line, rest, ok := bytes.Cut(h.rest, []byte("\n"))
		if !ok {
			break
		}
		h.lines = fmt.Appendf(h.lines, "%s%s\n", h.prefix, clean(strings.TrimSuffix(string(line), "\r")))
		h.rest = rest
	}
	return len(p), h.flush()
}

func (h *hostWriter) flush() error {
	if !h.live {
		return nil
	}
	_, err := h.w.Write(h.lines)
	h.lines = h.lines[:0]
	return err
}

func (h *hostWriter) start() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.live = true
	h.flush() //nolint:errcheck // the next write reports a broken output
}

// end writes a last line that has no line end.
func (h *hostWriter) end() {
	if len(h.rest) > 0 {
		h.Write([]byte("\n")) //nolint:errcheck // the output ends here
	}
}

// broadcast copies stdin to every writer. A writer that fails gets no more.
func broadcast(stdin io.Reader, ws []io.WriteCloser) {
	buf := make([]byte, 32<<10)
	for {
		n, err := stdin.Read(buf)
		for i, w := range ws {
			if w == nil {
				continue
			}
			if _, werr := w.Write(buf[:n]); werr != nil {
				ws[i] = nil
			}
		}
		if err != nil {
			break
		}
	}
	for _, w := range ws {
		if w != nil {
			w.Close() //nolint:errcheck // the command ended, or sees the end of its stdin
		}
	}
}

// runExec runs the command on all hosts in parallel. With one host, the
// output passes through as the command wrote it. With several hosts,
// every line starts with the host name, and the hosts print in the order
// of the project.
func runExec(ctx context.Context, p *project.Project, hosts []*project.Host, o options, stdin io.Reader, stdout, stderr *stream, helpers map[string]remote.Helper) int {
	type result struct {
		out, errOut *hostWriter
		done        chan struct{}
		code        int
		err         error
	}
	texts := secretTexts(p.Plaintexts())
	hideErr := func(s string) string { return hide(texts, s) }
	if !piped(stdin) {
		stdin = strings.NewReader("")
	}
	results := make([]*result, len(hosts))
	inputs := make([]io.WriteCloser, len(hosts))
	for i, h := range hosts {
		r := &result{
			out:    &hostWriter{w: stdout, prefix: h.Name + ": "},
			errOut: &hostWriter{w: stderr, prefix: h.Name + ": "},
			done:   make(chan struct{}),
		}
		if len(hosts) == 1 {
			r.out, r.errOut = single(stdout), single(stderr)
		}
		results[i] = r
		input, w := io.Pipe()
		inputs[i] = w
		go func() {
			defer close(r.done)
			defer input.Close() //nolint:errcheck // a pipe close does not fail
			// The filter runs before the prefix is added, so that it finds a
			// secret that spans lines.
			out, errOut := &filter{w: r.out, texts: texts}, &filter{w: r.errOut, texts: texts}
			if r.out.raw {
				out.texts = nil
			}
			if r.errOut.raw {
				errOut.texts = nil
			}
			r.code, r.err = execHost(ctx, target(p, h, o), helpers, hideErr, strings.Join(o.command, " "), o.timeout, input, out, errOut)
			out.flush()
			errOut.flush()
		}()
	}
	go broadcast(stdin, inputs)

	code := exitOK
	for i, h := range hosts {
		r := results[i]
		r.out.start()
		r.errOut.start()
		<-r.done
		r.out.end()
		r.errOut.end()
		if len(hosts) == 1 && r.err == nil {
			return r.code
		}
		if r.err == nil && r.code != 0 {
			r.err = fmt.Errorf("exit status %d", r.code)
		}
		if r.err != nil {
			fmt.Fprintln(&hostWriter{w: stderr, prefix: h.Name + ": ", live: true}, r.err)
			code = exitFailed
			if len(hosts) == 1 {
				code = exitExec
			}
		}
	}
	return code
}

func execHost(ctx context.Context, t remote.Target, helpers map[string]remote.Helper, hide func(string) string, script string, limit time.Duration, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	c, err := remote.Dial(ctx, t, helpers, hide, func() {})
	if err != nil {
		return 0, err
	}
	defer c.Close()
	code, err := c.Run(ctx, script, limit, stdin, stdout, stderr)
	if errors.Is(err, helper.ErrLimit) {
		// 10m, not 10m0s.
		text := limit.String()
		if strings.HasSuffix(text, "m0s") {
			text = strings.TrimSuffix(text, "0s")
		}
		if strings.HasSuffix(text, "h0m") {
			text = strings.TrimSuffix(text, "0m")
		}
		err = fmt.Errorf("%w after %s", err, text)
	}
	return code, err
}
