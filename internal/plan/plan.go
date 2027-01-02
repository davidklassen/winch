// Package plan works out what the steps of a project will change on a
// host, and applies those changes.
package plan

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/value"
)

// Step is a step of a module, or the place where a handler or a health
// check runs.
type Step struct {
	Stage  *project.Stage
	Blocks []*Block // the enclosing recipes and handlers, outermost first
	Title  string   // the name of the step, or its module and main value
	Module string
	Pos    value.Pos
	module.Step
	OnChange *Handler // the handler that the step triggers, or nil
	// Handler is the handler or the health check that runs at this
	// place. Such a step has no module.
	Handler *Handler
	in      *Handler // the handler that the step belongs to, or nil
}

// Block is a use of a recipe, or a handler.
type Block struct {
	Name    string
	Handler bool
}

// Handler is a handler of one use of a recipe, or of the project in one
// stage. The health check of a stage is a Handler too: winch records it
// before a change and runs it at its place, like a handler. It has a
// command and no steps.
type Handler struct {
	Steps  []*Step
	record Record
	block  *Block
	named  bool // a step that runs on the host has it as on_change
	// command is the command of a health check, with the real values of
	// its secrets. shown are its lines as the plan shows them.
	command string
	shown   []string
}

const healthTitle = "health check"

// Health reports whether the step is the place of a health check.
func (s *Step) Health() bool { return s.Handler != nil && s.Handler.record.Healthcheck }

func (hd *Handler) ofProject() bool { return len(hd.record.Recipes) == 0 }

// prefix returns the stage and the names of the recipes and handlers, each
// followed by ": ". Lines of apply, errors, and progress start with it.
func prefix(stage *project.Stage, blocks []*Block) string {
	var b strings.Builder
	if stage.Title != "" {
		b.WriteString(stage.Title + ": ")
	}
	for _, r := range blocks {
		b.WriteString(r.Name + ": ")
	}
	return b.String()
}

func (s *Step) Prefix() string { return prefix(s.Stage, s.Blocks) }

func prefixed(stage *project.Stage, blocks []*Block, title string, err error) error {
	if title != "" {
		title += ": "
	}
	return fmt.Errorf("%s%s%w", prefix(stage, blocks), title, err)
}

// Line is a line of the plan of a host: a step that is not ok, a handler
// or a health check that will run, a pending one that cannot run, or a
// note. The step of the last two has only a title.
type Line struct {
	Step  *Step
	Mark  byte // +, ~, -, ?, or !; 0 for a note
	Under []string
	Diff  []string // the diff of the change, under the other lines
	// Every marks a command that runs every time. The plan says so under
	// it. A command of a handler runs with its handler, and is not marked.
	Every bool
}

type Plan struct {
	Lines []Line
	Errs  []error

	steps   []*Step
	pending *Pending
	planned map[*Step]bool // the steps that have a line
	// due are the handlers that will run in apply: the pending ones, and
	// then the ones that a step of apply triggers.
	due map[*Handler]bool
}

// planHost is the host as the plan sees it: the real host, with what the
// earlier steps of the plan leave at their paths, and the directories
// that they create for a file. It writes nothing.
type planHost struct {
	module.Host
	// kinds maps the path of a step to the kind of file that the step
	// leaves there, or "" when it removes the file.
	kinds map[string]string
}

func (h *planHost) Stat(ctx context.Context, path string) (helper.Info, error) {
	if kind, ok := h.kinds[path]; ok {
		return helper.Info{Kind: kind}, nil
	}
	info, err := h.Host.Stat(ctx, path)
	if err != nil || info.Kind != "" {
		return info, err
	}
	for p, kind := range h.kinds {
		if kind != "" && strings.HasPrefix(p, path+"/") {
			return helper.Info{Kind: "directory"}, nil
		}
	}
	return info, nil
}

var errWrite = errors.New("the plan writes nothing on a host")

func (h *planHost) Write(context.Context, helper.File) (int, string, error) { return 0, "", errWrite }

func (h *planHost) Remove(context.Context, string) error { return errWrite }

type checker struct {
	ctx  context.Context
	p    *Plan
	view *planHost
	at   func(*Step)
	// The first step of each path.
	first map[string]*Step
	// The last step that runs a program whose effect the plan cannot see,
	// and the last step that has a change.
	after, changed string
	// The handlers that the plan says will run.
	due map[*Handler]bool
}

// Check reads the host and returns the plan of the steps. It writes
// nothing on the host. It calls at with each step before it checks it.
func Check(ctx context.Context, h module.Host, steps []*Step, pending *Pending, at func(*Step)) *Plan {
	p := &Plan{steps: steps, pending: pending, planned: map[*Step]bool{}, due: map[*Handler]bool{}}
	for _, note := range pending.waits {
		p.Lines = append(p.Lines, Line{Step: &Step{Title: note}})
	}
	for _, g := range pending.gone {
		p.Lines = append(p.Lines, Line{Step: &Step{Title: g.name + " will not run: " + g.why}, Mark: '!'})
	}
	for _, hd := range pending.due {
		p.due[hd] = true
	}
	c := &checker{ctx: ctx, p: p, view: &planHost{Host: h, kinds: map[string]string{}}, at: at,
		first: map[string]*Step{}, due: maps.Clone(p.due)}
	c.list(steps)
	return p
}

func (c *checker) add(s *Step, l Line) {
	l.Step = s
	c.p.Lines = append(c.p.Lines, l)
	c.p.planned[s] = true
	if s.OnChange != nil {
		c.due[s.OnChange] = true
	}
}

func (c *checker) list(steps []*Step) {
	for _, s := range steps {
		switch {
		case s.Handler == nil:
			c.at(s)
			c.step(s)
		case c.due[s.Handler]:
			c.at(s)
			c.add(s, Line{Mark: '!', Under: s.Handler.shown})
			c.list(s.Handler.Steps)
		}
	}
}

func (c *checker) step(s *Step) {
	fail := func(err error) {
		c.p.Errs = append(c.p.Errs, prefixed(s.Stage, s.Blocks, s.Title, err))
	}
	path := s.Path()
	if path.Real != "" {
		if o, ok := c.first[path.Real]; ok {
			// A handler of the project has a place at the end of each
			// stage, so one of its steps appears once per stage. These
			// are not two steps that manage one path: after the first
			// one, the path is as the step wants it.
			if s.in == nil || !s.in.ofProject() || o.in == s.in || o.Pos != s.Pos {
				fail(fmt.Errorf("%s is already managed by the %s step at %s", path.Shown, o.Module, o.Pos))
			}
			return
		}
		c.first[path.Real] = s
	}
	if s.Reads() && c.after != "" {
		c.add(s, Line{Mark: '?', Under: []string{"known after " + c.after}})
		return
	}
	if s.Runs() && c.changed != "" {
		c.add(s, Line{Mark: '?', Under: []string{"known after " + c.changed}})
		c.after = s.Title
		return
	}
	ch, err := s.Check(c.ctx, c.view)
	if err != nil {
		fail(err)
		return
	}
	if ch == nil {
		return
	}
	c.add(s, Line{Mark: ch.Mark, Under: ch.Under, Diff: ch.Diff, Every: ch.Every && s.in == nil})
	if path.Real != "" {
		c.view.kinds[path.Real] = ch.After
	}
	if ch.Runs && !ch.Every {
		c.after = s.Title
	}
	if !ch.Every {
		c.changed = s.Title
	}
}

// Text walks the plan as a host's block shows it, without the host
// name. It calls name for each stage and recipe heading and
// line for each line of the plan, each with its indent.
func (p *Plan) Text(name func(indent, name string), line func(indent string, l Line)) {
	var open []*Block
	var stage *project.Stage
	// The steps of a handler get one more level of indent than the steps
	// of a recipe, so that they sit under the line of the handler like the
	// lines under a step.
	indent := func(blocks []*Block, depth int) string {
		for _, b := range blocks {
			depth++
			if b.Handler {
				depth++
			}
		}
		return strings.Repeat("  ", depth)
	}
	for _, l := range p.Lines {
		s := l.Step
		if s.Stage == nil {
			line("  ", l)
			continue
		}
		depth := 1
		if s.Stage.Title != "" {
			depth = 2
			if s.Stage != stage {
				name("  ", s.Stage.Title)
				stage, open = s.Stage, nil
			}
		}
		same := 0
		for same < len(open) && same < len(s.Blocks) && open[same] == s.Blocks[same] {
			same++
		}
		for i := same; i < len(s.Blocks); i++ {
			name(indent(s.Blocks[:i], depth), s.Blocks[i].Name)
		}
		open = s.Blocks
		line(indent(open, depth), l)
		if s.Handler != nil && s.Handler.block != nil {
			// The line of a handler is also the heading of its block, so
			// name is not called for it.
			open = append(slices.Clip(open), s.Handler.block)
		}
	}
}

// Changes reports whether the plan has a change. Every line is one,
// except a command that runs every time, a handler or a health check
// that cannot run, or a note.
func (p *Plan) Changes() bool {
	for _, l := range p.Lines {
		if !l.Every && l.Step.Stage != nil {
			return true
		}
	}
	return false
}

// Work reports whether apply has something to do: the plan has a line
// that is not a note.
func (p *Plan) Work() bool {
	return slices.ContainsFunc(p.Lines, func(l Line) bool { return l.Mark != 0 })
}

func (p *Plan) LinesIn(stages []*project.Stage) bool {
	return slices.ContainsFunc(p.Lines, func(l Line) bool { return slices.Contains(stages, l.Step.Stage) })
}

type applier struct {
	ctx     context.Context
	p       *Plan
	h       module.Host
	before  func(context.Context) error
	health  *Handler // the health check of the stage, or nil
	changes int
}

// Apply runs the steps of one stage on the host, then the handlers that
// are due in it, and then its health check when that is due. It checks
// each step again right before it changes it. It calls before ahead of
// each change of the host, at before it checks a step, and line for
// each line of output. line gets the step and its change. The change
// is nil for a planned step that is already in place, and for a health
// check that passed.
//
// Apply first removes the records of the pending handlers and health
// checks that cannot run. It calls line with a nil change for each of
// them; the step of such a line has only a title.
//
// Apply returns the number of changes and the error that stopped the host.
func (p *Plan) Apply(ctx context.Context, h module.Host, stage *project.Stage, before func(context.Context) error, at func(*Step), line func(*Step, *module.Change)) (int, error) {
	if gone := p.pending.gone; len(gone) > 0 {
		for _, g := range gone {
			p.pending.records = slices.DeleteFunc(p.pending.records, g.equal)
		}
		if err := p.pending.write(ctx); err != nil {
			return 0, err
		}
		p.pending.gone = nil
		for _, g := range gone {
			line(&Step{Title: "pending " + g.name + " removed"}, nil)
		}
	}
	a := &applier{ctx: ctx, p: p, h: h, before: before}
	for _, s := range p.steps {
		if s.Stage == stage && s.Health() {
			a.health = s.Handler
		}
	}
	for _, s := range p.steps {
		if s.Stage != stage || s.Handler != nil && !p.due[s.Handler] {
			continue
		}
		at(s)
		var c *module.Change
		if hd := s.Handler; hd != nil {
			for _, hs := range hd.Steps {
				at(hs)
				if _, err := a.step(hs); err != nil {
					return a.changes, err
				}
			}
			var err error
			if s.Health() {
				err = a.wait(stage.Healthcheck, hd.command)
			} else {
				c = &module.Change{Mark: '!'}
			}
			if err == nil {
				err = a.ran(hd)
			}
			if err != nil {
				return a.changes, prefixed(s.Stage, s.Blocks, s.Title, err)
			}
		} else {
			var err error
			if c, err = a.step(s); err != nil {
				return a.changes, err
			}
		}
		if c != nil || p.planned[s] || s.Health() {
			line(s, c)
		}
		if c != nil && !c.Every {
			a.changes++
		}
	}
	return a.changes, nil
}

// step checks a module step again and applies its change, after it
// records the handler that the step triggers and the health check of
// the stage. It returns a nil change when the step is already in place.
func (a *applier) step(s *Step) (*module.Change, error) {
	// A step without a command does not see Ctrl-C.
	if err := a.ctx.Err(); err != nil {
		return nil, err
	}
	c, err := s.Check(a.ctx, a.h)
	if err == nil && c != nil {
		err = a.before(a.ctx)
	}
	if err == nil && c != nil {
		err = a.trigger(s.OnChange, a.health)
	}
	if err == nil && c != nil {
		err = c.Apply(a.ctx, a.h)
	}
	if err != nil {
		return nil, prefixed(s.Stage, s.Blocks, s.Title, err)
	}
	return c, nil
}

// trigger records handlers and health checks as pending, before the
// change of the step that triggers them. It skips a nil one.
func (a *applier) trigger(hds ...*Handler) error {
	write := false
	for _, hd := range hds {
		if hd == nil {
			continue
		}
		a.p.due[hd] = true
		if !a.p.pending.has(hd.record) {
			a.p.pending.records = append(a.p.pending.records, hd.record)
			write = true
		}
	}
	if !write {
		return nil
	}
	return a.p.pending.write(a.ctx)
}

// wait runs the command of a health check, with one second between
// the end of a run and the start of the next. It returns when the
// command has passed for the time in stable, at once when the shell
// cannot run the command, and with an error when the timeout ends. The
// timeout also stops a run of the command. The error then shows the
// last run that ended.
func (a *applier) wait(hc *project.Healthcheck, command string) error {
	deadline := time.Now().Add(hc.Timeout)
	var passing time.Time // when the command first passed after its last failure
	// last says how the last run ended.
	last := errors.New("the command did not finish")
	late := func() error {
		if last == nil {
			return fmt.Errorf("passed, but not for %s within %s", hc.StableText, hc.TimeoutText)
		}
		return fmt.Errorf("did not pass within %s: %w", hc.TimeoutText, last)
	}
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return late()
		}
		code, output, err := a.h.Run(a.ctx, helper.Command{Script: command, Limit: left})
		now := time.Now()
		switch {
		case errors.Is(err, helper.ErrLimit):
			return late()
		case err != nil || code == 126 || code == 127:
			return module.CommandError("", code, output, err)
		case code != 0:
			passing, last = time.Time{}, module.CommandError("", code, output, nil)
		default:
			last = nil
			if passing.IsZero() {
				passing = now
			}
		}
		if !passing.IsZero() && now.Sub(passing) >= hc.Stable {
			return nil
		}
		select {
		case <-a.ctx.Done():
			return a.ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// ran removes the record of a handler that ran, or of a health check
// that passed. Two uses of a recipe with the same name share a record:
// it stays until the handlers of both ran.
func (a *applier) ran(hd *Handler) error {
	delete(a.p.due, hd)
	for o := range a.p.due {
		if o.record.equal(hd.record) {
			return nil
		}
	}
	a.p.pending.records = slices.DeleteFunc(a.p.pending.records, hd.record.equal)
	return a.p.pending.write(a.ctx)
}
