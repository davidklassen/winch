package cli

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"os/user"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/term"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/plan"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/remote"
)

// conn is what a run needs from the connection to a host. Tests use a fake.
type conn interface {
	module.Host
	Lost() error
	Close()
	Snapshot(ctx context.Context) error
	// PendingLogin reports whether an earlier run left a snapshot.
	PendingLogin() bool
	// Resume starts a timer for the snapshot of an earlier run.
	Resume(ctx context.Context) error
	LoadSSHD(ctx context.Context) error
	// Login logs in over a new connection.
	Login(ctx context.Context) error
	PutBack(ctx context.Context) (port int, err error)
	StopTimer(ctx context.Context) error
}

type hostRun struct {
	host     *project.Host
	conn     conn // nil when winch could not connect
	facts    helper.Facts
	steps    []*plan.Step
	pending  *plan.Pending
	plan     *plan.Plan
	planErrs []error
	// err is the error that ended the run on the host. The plan shows it
	// in place of planErrs.
	err     error
	changes int
	started int // the number of stages that the host started in apply
	// protected means that the run took a snapshot on the host.
	protected bool
	// timer means that a timer runs on the host: the login test has
	// not ended.
	timer atomic.Bool
}

var (
	errInterrupted = errors.New("interrupted")
	errNotStarted  = errors.New("not started")
)

type secondInterruptKey struct{}

// withSecondInterrupt returns a context with the channel that closes
// at the second Ctrl-C.
func withSecondInterrupt(ctx context.Context, again <-chan struct{}) context.Context {
	return context.WithValue(ctx, secondInterruptKey{}, again)
}

// Interrupts returns a context that ends at the first Ctrl-C, SIGTERM,
// or SIGHUP. At the second one, winch apply ends at once.
func Interrupts(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	again := make(chan struct{})
	signals := make(chan os.Signal, 2)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	go func() {
		<-signals
		cancel()
		<-signals
		close(again)
	}()
	return withSecondInterrupt(ctx, again), cancel
}

func (r *hostRun) fail(ctx context.Context, err error) {
	if ctx.Err() != nil {
		err = errInterrupted
	}
	r.err = err
}

// failed returns how the host failed: failed, unreachable, not started,
// or interrupted. It is "" for a host that did not fail.
func (r *hostRun) failed() string {
	switch {
	case r.err == nil && len(r.planErrs) == 0:
		return ""
	case errors.Is(r.err, errInterrupted):
		return "interrupted"
	case errors.Is(r.err, remote.ErrUnreachable):
		return "unreachable"
	case errors.Is(r.err, errNotStarted):
		return "not started"
	}
	return "failed"
}

// pendingLogin reports whether an earlier run left a snapshot on the
// host, so its login test is pending.
func (r *hostRun) pendingLogin() bool {
	return r.conn != nil && r.conn.PendingLogin()
}

func (r *hostRun) close() {
	if r.conn != nil {
		r.conn.Close()
	}
}

const outputLimit = 64 << 10

type tail struct {
	buf []byte
	cut bool
}

func (t *tail) Write(p []byte) (int, error) {
	t.buf = append(t.buf, p...)
	if len(t.buf) > 2*outputLimit {
		// Keep one byte more than the limit, to see whether the cut is at
		// the start of a line.
		t.buf = append(t.buf[:0], t.buf[len(t.buf)-outputLimit-1:]...)
		t.cut = true
	}
	return len(p), nil
}

// text returns the last 64 KiB of the output, cleaned for printing. When the
// output was cut, the text begins at a line start if the last 64 KiB hold one.
func (t *tail) text() string {
	text, mark := t.buf, ""
	if len(text) > outputLimit {
		before := text[len(text)-outputLimit-1]
		text, mark = text[len(text)-outputLimit:], "(output truncated to the last 64 KiB)\n"
		if i := bytes.IndexByte(text, '\n'); before != '\n' && i >= 0 && i+1 < len(text) {
			text = text[i+1:]
		}
	}
	return mark + clean(strings.ReplaceAll(string(text), "\r\n", "\n"))
}

type connHost struct {
	*remote.Conn
	target remote.Target
	state  string
	texts  []string  // the values of the secrets
	last   io.Writer // gets the output of each command, for the progress
	login  string    // the value that the login test reads on the host
	// pending means that an earlier run left a snapshot, which has no
	// timer.
	pending bool
}

func (h *connHost) PendingLogin() bool { return h.pending }

func (h *connHost) Resume(ctx context.Context) error {
	h.login, h.pending = rand.Text(), false
	return h.Conn.Resume(ctx, h.login)
}

func (h *connHost) Snapshot(ctx context.Context) error {
	h.login = rand.Text()
	return h.Conn.Snapshot(ctx, h.login)
}

func (h *connHost) Login(ctx context.Context) error {
	return remote.Login(ctx, h.target, helper.LoginFile(helper.Dir), h.login, h.Hide)
}

func (h *connHost) StateDir() string { return h.state }

func (h *connHost) Hide(text string) string { return hide(h.texts, text) }

// output runs a command, and returns its output with the secrets hidden.
// The filter runs before the cut, so that no cut shows a part of a secret.
func (h *connHost) output(run func(io.Writer) (int, error)) (int, string, error) {
	out := &tail{}
	f := &filter{w: io.MultiWriter(out, h.last), texts: h.texts}
	code, err := run(f)
	f.flush()
	return code, out.text(), err
}

func (h *connHost) Write(ctx context.Context, f helper.File) (int, string, error) {
	return h.output(func(w io.Writer) (int, error) { return h.Conn.Write(ctx, f, w) })
}

func (h *connHost) Run(ctx context.Context, c helper.Command) (int, string, error) {
	return h.output(func(w io.Writer) (int, error) { return h.Command(ctx, c, w) })
}

func (h *connHost) RunStderr(ctx context.Context, c helper.Command) (int, string, error) {
	return h.output(func(w io.Writer) (int, error) { return h.Stderr(ctx, c, w) })
}

func factsMap(f helper.Facts) map[string]any {
	return map[string]any{
		"os":              map[string]any{"id": f.OS.ID, "version": f.OS.Version, "codename": f.OS.Codename, "arch": f.OS.Arch},
		"reboot_required": f.RebootRequired,
		"ssh":             map[string]any{"ed25519": f.SSH.Ed25519, "ecdsa": f.SSH.ECDSA, "rsa": f.SSH.RSA},
		"net":             map[string]any{"ipv4": f.Net.IPv4, "ipv6": f.Net.IPv6},
	}
}

// hostLine returns text prefixed with the host name. When text has several
// lines, the lines after the first are indented by two spaces. text can hold a
// project value or output from the host, so hostLine cleans it.
func hostLine(host, text string) string {
	return host + ": " + strings.ReplaceAll(clean(text), "\n", "\n  ")
}

func printPlan(stdout, stderr *stream, runs []*hostRun) {
	// A title or a line under a step must stay on one line, so a newline
	// in it shows as ?.
	one := func(s string) string {
		return strings.ReplaceAll(clean(s), "\n", "?")
	}
	change, unchanged, failed := 0, 0, 0
	for _, r := range runs {
		pending := r.pendingLogin()
		switch {
		case r.failed() != "":
			failed++
			continue
		case pending || r.plan.Changes():
			change++
		default:
			unchanged++
		}
		if len(r.plan.Lines) == 0 && !pending {
			continue
		}
		var b strings.Builder
		b.WriteString(stdout.paint(bold, r.host.Name) + "\n")
		if pending {
			b.WriteString("  " + stdout.paint(markColors['!'], "!") + " login test\n      an earlier run did not finish\n")
		}
		r.plan.Text(func(indent, name string) {
			b.WriteString(indent + stdout.paint(bold, one(name)) + "\n")
		}, func(indent string, l plan.Line) {
			if l.Mark == 0 {
				b.WriteString(indent + one(l.Step.Title) + "\n")
				return
			}
			b.WriteString(indent + stdout.paint(markColors[l.Mark], string(l.Mark)) + " " + one(l.Step.Title) + "\n")
			if l.Every {
				b.WriteString(indent + "    runs every time\n")
			}
			for _, u := range l.Under {
				b.WriteString(indent + "    " + one(u) + "\n")
			}
			for _, d := range l.Diff {
				// markColors has no color for a line of context.
				b.WriteString(indent + "    " + stdout.paint(markColors[(d + " ")[0]], one(d)) + "\n")
			}
		})
		fmt.Fprintln(stdout, b.String())
	}
	for _, r := range runs {
		errs := r.planErrs
		if r.err != nil {
			errs = []error{r.err}
		}
		for _, err := range errs {
			stderr.errorf("%s", hostLine(r.host.Name, err.Error()))
		}
	}
	if failed > 0 {
		fmt.Fprintln(stderr)
	}
	fmt.Fprintf(stdout, "%s: %d to change, %d unchanged%s\n", count(len(runs)), change, unchanged, failedPart(failed))
}

func failedPart(failed int) string {
	if failed == 0 {
		return ""
	}
	return fmt.Sprintf(", %d failed", failed)
}

func count(n int) string {
	if n == 1 {
		return "1 host"
	}
	return fmt.Sprintf("%d hosts", n)
}

func printApplied(stdout, stderr *stream, runs []*hostRun) {
	changed, unchanged, failed := 0, 0, 0
	for _, r := range runs {
		text := r.failed()
		switch {
		case text == "" && r.changes > 0:
			changed++
		case text == "":
			unchanged++
		default:
			failed++
			switch {
			case r.changes == 0 && (text == "unreachable" || text == "not started"):
			case r.changes == 0:
				text += ", no changes"
			case r.changes == 1:
				text += " after 1 change"
			default:
				text += fmt.Sprintf(" after %d changes", r.changes)
			}
			fmt.Fprintln(stderr, r.host.Name+": "+text)
		}
	}
	fmt.Fprintf(stdout, "\n%s: %d changed, %d unchanged%s\n", count(len(runs)), changed, unchanged, failedPart(failed))
}

func ask(ctx context.Context, stdin io.Reader, stderr io.Writer) bool {
	if f, ok := stdin.(*os.File); ok {
		discardInput(f)
	}
	fmt.Fprint(stderr, "\nApply these changes? [y/N] ")
	answer := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(stdin).ReadString('\n')
		answer <- line
	}()
	select {
	case <-ctx.Done():
		// The terminal shows ^C and no line end.
		fmt.Fprintln(stderr)
		return false
	case line := <-answer:
		line, ok := strings.CutSuffix(line, "\n")
		line = strings.ToLower(strings.TrimSpace(line))
		return ok && (line == "y" || line == "yes")
	}
}

func isTerminal(f any) bool {
	file, ok := f.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// connect dials all hosts in parallel, locks the selected ones, and reads the
// facts of each. It returns one hostRun per host, in the order of hosts.
// The connections last until dial is cancelled.
func connect(ctx, dial context.Context, name string, p *project.Project, hosts, selected []*project.Host, o options, helpers map[string]remote.Helper, pr *progress) []*hostRun {
	who, _ := os.Hostname()
	if u, err := user.Current(); err == nil {
		who = u.Username + "@" + who
	}
	lock := fmt.Sprintf("winch %s of project %s, started by %s at %s", name, p.Name, who,
		time.Now().UTC().Format("2006-01-02 15:04:05 UTC"))
	state := path.Join(helper.Dir, "projects", p.Name)
	texts := secretTexts(p.Plaintexts())

	all := make([]*hostRun, len(hosts))
	var wg sync.WaitGroup
	for i, h := range hosts {
		r := &hostRun{host: h}
		all[i] = r
		wg.Go(func() {
			pr.at(h.Name, "connecting")
			defer pr.at(h.Name, "")
			t := target(p, h, o)
			c, err := remote.Dial(dial, t, helpers, func(s string) string { return hide(texts, s) }, func() { pr.at(h.Name, "sending the helper") })
			if err != nil {
				r.fail(ctx, err)
				return
			}
			ch := &connHost{Conn: c, target: t, state: state, texts: texts, last: pr.output(h.Name)}
			r.conn = ch
			// A host outside --hosts is read only for its facts, so it
			// is not locked.
			if slices.Contains(selected, h) {
				ch.pending, err = c.Lock(ctx, lock)
			}
			if err == nil {
				r.facts, err = c.Facts(ctx)
			}
			if err != nil {
				r.fail(ctx, err)
			}
		})
	}
	wg.Wait()
	return all
}

// makePlans makes the plan of each host of runs. all are the hosts whose
// facts the expressions can read.
func makePlans(ctx context.Context, p *project.Project, stages []*project.Stage, all, runs []*hostRun, pr *progress) {
	facts := map[string]map[string]any{}
	for _, r := range all {
		if r.failed() == "" {
			facts[r.host.Name] = factsMap(r.facts)
		}
	}
	vs := p.Values(facts)
	for _, r := range all {
		if r.err != nil {
			vs.Unread(r.host.Name, r.err)
		}
	}
	var wg sync.WaitGroup
	for _, r := range runs {
		if r.failed() != "" {
			continue
		}
		wg.Go(func() {
			var err error
			if r.pending, err = plan.ReadPending(ctx, r.conn); err != nil {
				r.fail(ctx, err)
			}
		})
	}
	wg.Wait()
	// ready is fixed before Resolve, so a host gets a plan even when
	// Resolve reports errors for it.
	ready := slices.DeleteFunc(slices.Clone(runs), func(r *hostRun) bool { return r.failed() != "" })
	// Resolve runs for one host at a time, because the hosts share the
	// values of the project.
	for _, r := range ready {
		r.steps, r.planErrs = plan.Resolve(vs.Host(r.host), r.host, p, stages, r.pending)
	}
	for _, r := range ready {
		wg.Go(func() {
			r.plan = plan.Check(ctx, r.conn, r.steps, r.pending, func(s *plan.Step) { pr.at(r.host.Name, s.Prefix()+s.Title) })
			pr.at(r.host.Name, "")
			r.planErrs = append(r.planErrs, r.plan.Errs...)
			// When the connection is lost, every step fails with the same error,
			// so the host shows that error once.
			if lost := r.conn.Lost(); lost != nil {
				r.fail(ctx, lost)
			}
		})
	}
	wg.Wait()
}

// approved reports whether apply may go on after the plan: --yes was
// given, or the user answered yes. Without --yes and without a terminal
// to ask in, it returns exitUsage.
func approved(ctx context.Context, o options, stdin io.Reader, stdout, stderr *stream) (bool, int) {
	if o.yes {
		fmt.Fprintln(stdout)
		return true, exitOK
	}
	if !isTerminal(stdin) || !isTerminal(stderr.Writer) {
		stderr.errorf("winch apply: a terminal is required to confirm the plan. Pass --yes to apply without prompting.")
		return false, exitUsage
	}
	if !ask(ctx, stdin, stderr) {
		fmt.Fprintln(stdout, "nothing changed")
		return false, exitOK
	}
	return true, exitOK
}

// applyStages applies the plans stage by stage. A stage starts when the
// stage before it has finished on all hosts, and no host failed.
func applyStages(ctx context.Context, stages []*project.Stage, runs []*hostRun, pr *progress) {
	for _, st := range stages {
		applyStage(ctx, st, runs, pr)
		at := slices.IndexFunc(runs, func(r *hostRun) bool { return r.failed() != "" })
		if at < 0 && ctx.Err() == nil {
			continue
		}
		// No host failed, so Ctrl-C stopped the run. When a host failed and
		// Ctrl-C came too, fail reports interrupted.
		err := errInterrupted
		if at >= 0 {
			err = fmt.Errorf("%w: %s failed in stage %s", errNotStarted, runs[at].host.Name, st.Title)
		}
		for _, r := range runs {
			if r.failed() == "" && r.plan.LinesIn(stages[r.started:]) {
				r.fail(ctx, err)
				pr.fail(r.host.Name, r.err)
			}
		}
		return
	}
}

// applyStage applies one stage to the hosts, on at most st.Parallelism
// hosts at a time. The hosts with a pending health check of the stage
// come first, then the rest, each in host order. The first
// st.Parallelism hosts always start. A later host does not start once a
// host has failed. A Parallelism of 0 means all hosts.
func applyStage(ctx context.Context, st *project.Stage, runs []*hostRun, pr *progress) {
	var pending, rest []*hostRun
	for _, r := range runs {
		if r.pending.Health(st) {
			pending = append(pending, r)
		} else {
			rest = append(rest, r)
		}
	}
	runs = slices.Concat(pending, rest)
	first := cmp.Or(st.Parallelism, len(runs))
	free := make(chan struct{}, first)
	var failed atomic.Bool
	var wg sync.WaitGroup
	for i, r := range runs {
		free <- struct{}{}
		if i >= first && failed.Load() || ctx.Err() != nil {
			break
		}
		r.started++
		wg.Go(func() {
			defer func() { <-free }()
			applyHost(ctx, st, r, pr)
			if r.err != nil {
				failed.Store(true)
				pr.fail(r.host.Name, r.err)
			}
		})
	}
	wg.Wait()
}

func applyHost(ctx context.Context, st *project.Stage, r *hostRun, pr *progress) {
	name := r.host.Name
	changes, err := r.plan.Apply(ctx, r.conn, st, r.protect, func(s *plan.Step) { pr.at(name, s.Prefix()+s.Title) },
		func(s *plan.Step, c *module.Change) { pr.print(pr.stdout, applyLine(pr.stdout, name, s, c)) })
	pr.at(name, "")
	r.changes += changes
	if lost := r.conn.Lost(); lost != nil {
		err = lost
	}
	if err != nil {
		r.fail(ctx, err)
	}
}

// protect takes the snapshot and starts the timer, before the first
// change of the run on the host.
func (r *hostRun) protect(ctx context.Context) error {
	if r.protected {
		return nil
	}
	// The timer can run from the start of the request on.
	r.timer.Store(true)
	if err := r.conn.Snapshot(ctx); err != nil {
		r.timer.Store(false)
		return fmt.Errorf("copy the access files: %w", err)
	}
	r.protected = true
	return nil
}

// testLogins ends the run on each host that changed something, also on
// a host that a failed step or Ctrl-C stopped. On a host whose
// connection is lost, the timer puts the snapshot back. With pending,
// it ends the earlier run on each host where that run left a snapshot.
// The hosts run in parallel, and their lines print in host order.
func testLogins(ctx context.Context, runs []*hostRun, pr *progress, pending bool) {
	ctx = context.WithoutCancel(ctx)
	type result struct {
		line string
		err  error
	}
	results := make([]result, len(runs))
	var wg sync.WaitGroup
	for i, r := range runs {
		if r.conn.Lost() != nil || pending != r.pendingLogin() || !pending && !r.protected {
			continue
		}
		wg.Go(func() {
			if pending {
				r.timer.Store(true)
				if err := r.conn.Resume(ctx); err != nil {
					r.timer.Store(false)
					results[i].err = err
					return
				}
			}
			results[i].line, results[i].err = r.testLogin(ctx)
			r.timer.Store(false)
		})
	}
	wg.Wait()
	for i, r := range runs {
		if line := results[i].line; line != "" {
			pr.print(pr.stdout, r.host.Name+": "+line+"\n")
		}
		err := results[i].err
		if err == nil {
			continue
		}
		if lost := r.conn.Lost(); lost != nil {
			// A step that failed because the session ended has said so.
			if r.err != nil {
				continue
			}
			err = lost
		}
		pr.fail(r.host.Name, err)
		if r.err == nil {
			r.err = err
		}
	}
}

// testLogin loads sshd's config when its files changed, and logs in
// over a new connection. When sshd rejects the config or the login
// fails, it puts the snapshot back, loads sshd, and logs in once more.
// Then it stops the timer. It returns the line that apply prints.
func (r *hostRun) testLogin(ctx context.Context) (string, error) {
	c := r.conn
	err := c.LoadSSHD(ctx)
	loaded := err == nil
	if loaded {
		if err = c.Login(ctx); err != nil {
			err = fmt.Errorf("login test: %w", err)
		}
	}
	if err == nil {
		if err := c.StopTimer(ctx); err != nil {
			return "", err
		}
		return "login test passed", nil
	}
	port, back := c.PutBack(ctx)
	if back != nil {
		return "", fmt.Errorf("%w\ncannot put the access files back: %w. Keep your open sessions to the host.", err, back)
	}
	if again := c.Login(ctx); again != nil {
		err = fmt.Errorf("the login still fails after winch put the access files back: %w", again)
	} else if loaded && port != 0 {
		err = fmt.Errorf("sshd no longer listens on port %d, which your SSH config uses.\nList both ports in sshd's config for one run, then change the port in your SSH config.", port)
	}
	c.StopTimer(ctx) //nolint:errcheck // the host has its error
	return "put the access files back", err
}

// applyLine returns the line that apply prints for a step: its mark and
// title, or "already in place" when c is nil. A step without a stage
// stands for a pending record that apply removed; its line is the title
// alone.
func applyLine(stdout *stream, host string, s *plan.Step, c *module.Change) string {
	if s.Stage == nil {
		return host + ": " + clean(s.Title) + "\n"
	}
	line := host + ": " + clean(s.Prefix())
	if s.Health() {
		return line + clean(s.Title) + " passed\n"
	}
	if c == nil {
		return line + clean(s.Title) + ": already in place\n"
	}
	return line + stdout.paint(markColors[c.Mark], string(c.Mark)) + " " + clean(s.Title) + "\n"
}

func runPlan(ctx context.Context, name string, p *project.Project, selected []*project.Host, stages []*project.Stage, o options, stdin io.Reader, stdout, stderr *stream, helpers map[string]remote.Helper) int {
	// When an expression reads the facts of other hosts, winch connects
	// to every host of the project, not only to the selected ones.
	hosts := selected
	if p.PeerFacts {
		hosts = p.Hosts
	}
	pr := newProgress(stdout, stderr, hosts)
	pr.start()
	defer pr.stop()
	// Ctrl-C ends the connections until apply starts. From then on it
	// stops the commands, and the login test uses the connections.
	dial, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	stop := context.AfterFunc(ctx, end)
	all := connect(ctx, dial, name, p, hosts, selected, o, helpers, pr)
	return planHosts(ctx, name, p, all, selected, stages, o, stdin, pr, func() { stop() })
}

// planHosts makes and prints the plans of the selected hosts, and applies them
// for winch apply. all holds every host that connect dialed. It calls keep
// before apply changes a host: from then on, Ctrl-C must not end the
// connections.
func planHosts(ctx context.Context, name string, p *project.Project, all []*hostRun, selected []*project.Host, stages []*project.Stage, o options, stdin io.Reader, pr *progress, keep func()) int {
	stdout, stderr := pr.stdout, pr.stderr
	var runs []*hostRun
	for _, r := range all {
		if slices.Contains(selected, r.host) {
			runs = append(runs, r)
		} else {
			r.close()
		}
	}
	// After a second Ctrl-C winch does not wait for the hosts.
	wait := true
	defer func() {
		for _, r := range runs {
			if wait {
				r.close()
			}
		}
	}()

	makePlans(ctx, p, stages, all, runs, pr)
	if ctx.Err() != nil {
		if name == "apply" {
			stderr.errorf("interrupted, nothing changed")
		} else {
			stderr.errorf("interrupted")
		}
		return exitFailed
	}
	printPlan(stdout, stderr, runs)

	failed, lines, changes := 0, false, false
	for _, r := range runs {
		if r.failed() != "" {
			failed++
			continue
		}
		lines = lines || r.plan.Work() || r.pendingLogin()
		changes = changes || r.plan.Changes() || r.pendingLogin()
	}
	switch {
	case failed > 0:
		if name == "apply" {
			stderr.errorf("apply did not start: %s failed in the plan", count(failed))
		}
		return exitFailed
	case name == "plan" && o.exitCode && changes:
		return exitChange
	case name == "plan" || !lines:
		return exitOK
	}
	if ok, code := approved(ctx, o, stdin, stdout, stderr); !ok {
		return code
	}

	keep()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if ctx.Err() == nil {
			testLogins(ctx, runs, pr, true)
		}
		if at := slices.IndexFunc(runs, func(r *hostRun) bool { return r.failed() != "" }); at >= 0 {
			for _, r := range runs {
				if r.failed() == "" && r.plan.Work() {
					r.fail(ctx, fmt.Errorf("%w: %s failed in the login test", errNotStarted, runs[at].host.Name))
					pr.fail(r.host.Name, r.err)
				}
			}
		} else {
			applyStages(ctx, stages, runs, pr)
		}
		testLogins(ctx, runs, pr, false)
	}()
	again, _ := ctx.Value(secondInterruptKey{}).(<-chan struct{})
	select {
	case <-done:
	case <-again:
		// The sessions end with winch, and the timers fire.
		var names []string
		for _, r := range runs {
			if r.timer.Load() {
				names = append(names, r.host.Name)
			}
		}
		line := ""
		if len(names) > 0 {
			line = stderr.paint(red, "interrupted again: the timer puts the access files back on "+strings.Join(names, ", ")) + "\n"
		}
		pr.end(line)
		wait = false
		return exitFailed
	}
	printApplied(stdout, stderr, runs)
	if slices.ContainsFunc(runs, func(r *hostRun) bool { return r.failed() != "" }) {
		return exitFailed
	}
	return exitOK
}
