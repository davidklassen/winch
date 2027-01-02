package plan

import (
	"path/filepath"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/value"
)

// Resolve returns the steps of the stages that run on a host, in order.
// The list has a place for each handler that can run: one that a step
// names in on_change, or one that is pending. It has a place for the
// health check of a stage when a step of the stage runs on the host,
// or when the check is pending. Resolve evaluates the expressions of
// the steps, so the facts of the hosts must have been read.
//
// Resolve also fills pending: the handlers and health checks that are
// due, a note for each record whose stage this run leaves out, and the
// records whose handler or health check cannot run.
func Resolve(s *project.Scope, h *project.Host, p *project.Project, stages []*project.Stage, pending *Pending) ([]*Step, []error) {
	r := &resolver{host: h, pending: pending}
	var steps []*Step
	for _, st := range stages {
		r.stage = st
		r.project = r.handlers(p.Handlers, nil)
		in := r.list(s, st.Steps, nil, r.project)
		in = append(in, r.places(s, p.Handlers, nil, r.project)...)
		steps = append(steps, in...)
		if hs := r.health(s, len(in) > 0); hs != nil {
			steps = append(steps, hs)
		}
	}
	for _, rec := range pending.records {
		// A record comes from the host, so its names pass through Hide.
		name := healthTitle
		if !rec.Healthcheck {
			name = "handler " + pending.host.Hide(rec.Handler)
		}
		titled := func(st *project.Stage) bool { return st.Title == rec.Stage }
		if slices.ContainsFunc(p.Stages, titled) && !slices.ContainsFunc(stages, titled) {
			pending.waits = append(pending.waits, name+" waits for stage "+pending.host.Hide(rec.Stage)+", which this run leaves out")
		} else if why := r.gone(rec, p.Stages); why != "" {
			pending.gone = append(pending.gone, gone{Record: rec, name: name, why: why})
		}
	}
	return steps, r.errs
}

type resolver struct {
	host    *project.Host
	stage   *project.Stage
	pending *Pending
	errs    []error
	project map[*project.Handler]*Handler // the handlers of the project in the stage
	uses    []Record                      // the uses of recipes on the host
	// known are the handlers of these uses and of the stages, and the
	// health checks of the stages.
	known []*Handler
}

// gone returns the reason why the handler or the health check of a
// record cannot run: its stage is gone, its recipe no longer runs on
// the host, or the handler or the health check itself is gone. It
// returns "" for one that can run.
func (r *resolver) gone(rec Record, all []*project.Stage) string {
	titled := func(st *project.Stage) bool { return st.Title == rec.Stage }
	if !slices.ContainsFunc(all, titled) {
		// A record of a project without stages has no stage to name.
		if rec.Stage == "" {
			return "it is no longer in the project"
		}
		return "stage " + r.pending.host.Hide(rec.Stage) + " is no longer in the project"
	}
	if slices.ContainsFunc(r.known, func(hd *Handler) bool { return hd.record.equal(rec) }) {
		return ""
	}
	if rec.Healthcheck {
		return "stage " + r.pending.host.Hide(rec.Stage) + " no longer has a health check"
	}
	for i, name := range rec.Recipes {
		use := Record{Stage: rec.Stage, Recipes: rec.Recipes[:i+1]}
		if !slices.ContainsFunc(r.uses, use.equal) {
			return "recipe " + r.pending.host.Hide(name) + " no longer runs on this host"
		}
	}
	return "it is no longer in the project"
}

func names(blocks []*Block) []string {
	var out []string
	for _, b := range blocks {
		out = append(out, b.Name)
	}
	return out
}

// handlers returns the handlers of a use of a recipe, or of the project
// in the stage.
func (r *resolver) handlers(list []*project.Handler, blocks []*Block) map[*project.Handler]*Handler {
	hs := map[*project.Handler]*Handler{}
	for _, ph := range list {
		hd := &Handler{record: Record{Stage: r.stage.Title, Recipes: names(blocks), Handler: ph.Name},
			block: &Block{Name: "handler " + ph.Name, Handler: true}}
		hs[ph] = hd
		r.known = append(r.known, hd)
	}
	return hs
}

// health returns the place of the stage's health check, or nil when the
// check does not run on the host: the stage has no step there (runs is
// false) and the check is not pending.
func (r *resolver) health(s *project.Scope, runs bool) *Step {
	hc := r.stage.Healthcheck
	if hc == nil {
		return nil
	}
	hd := &Handler{record: Record{Stage: r.stage.Title, Healthcheck: true}}
	r.known = append(r.known, hd)
	if r.pending.has(hd.record) {
		r.pending.due = append(r.pending.due, hd)
	} else if !runs {
		return nil
	}
	v, err := s.Eval(hc.Command, nil)
	if err == nil {
		err = checkType(&module.Field{Name: "command", Type: module.Command}, v, hc.Command.Pos)
	}
	if err != nil {
		r.errs = append(r.errs, prefixed(r.stage, nil, healthTitle, err))
		return nil
	}
	hd.command, _ = v.Reveal().(string)
	hd.shown = strings.Split(strings.TrimRight(v.String(), "\n"), "\n")
	return &Step{Stage: r.stage, Title: healthTitle, Handler: hd}
}

// places returns, for the end of a recipe or a stage, the place of each
// of its handlers that can run, in the order they are declared.
func (r *resolver) places(s *project.Scope, list []*project.Handler, blocks []*Block, hs map[*project.Handler]*Handler) []*Step {
	var out []*Step
	for _, ph := range list {
		hd := hs[ph]
		if r.pending.has(hd.record) {
			r.pending.due = append(r.pending.due, hd)
		} else if !hd.named {
			continue
		}
		hd.Steps = r.list(s, ph.Steps, append(slices.Clip(blocks), hd.block), nil)
		for _, st := range hd.Steps {
			st.in = hd
		}
		out = append(out, &Step{Stage: r.stage, Blocks: blocks, Title: hd.block.Name, Handler: hd})
	}
	return out
}

// list returns the steps of a list that run on the host. hs are the
// handlers that the steps can name besides those of the project.
func (r *resolver) list(s *project.Scope, steps []*project.Step, blocks []*Block, hs map[*project.Handler]*Handler) []*Step {
	var out []*Step
	for _, st := range steps {
		if !st.On(r.host) {
			continue
		}
		fail := func(title string, errs ...error) {
			for _, err := range errs {
				r.errs = append(r.errs, prefixed(r.stage, blocks, title, err))
			}
		}
		// The title of a step that fails before its fields have values.
		title := ""
		switch {
		case st.Recipe != nil:
			title = recipeName(st)
			if st.Name != nil && !st.Name.Tagged() {
				title += ": " + st.Name.Str
			}
		case st.Name != nil && !st.Name.Tagged():
			title = st.Name.Str
		default:
			title = st.Module.Name
			if v := st.Fields[st.Module.Main]; v != nil && v.Kind == value.String {
				title += " " + firstLine(v.Str)
			}
		}
		run, err := s.When(st)
		if err != nil {
			fail(title, err)
			continue
		}
		if !run {
			continue
		}
		if st.Recipe != nil {
			name := recipeName(st)
			if st.Name != nil {
				given, err := stepName(s, st, nil, "")
				if err != nil {
					fail(title, err)
					continue
				}
				name += ": " + given
			}
			inner := append(slices.Clip(blocks), &Block{Name: name})
			use, own := s.Use(st), r.handlers(st.Recipe.Handlers, inner)
			r.uses = append(r.uses, Record{Stage: r.stage.Title, Recipes: names(inner)})
			out = append(out, r.list(use, st.Recipe.Steps, inner, own)...)
			out = append(out, r.places(use, st.Recipe.Handlers, inner, own)...)
			continue
		}
		items := []*eval.Value{nil}
		if st.Loop != nil {
			list, err := s.Loop(st)
			if err != nil {
				fail(title, err)
				continue
			}
			items = nil
			for i := range list {
				items = append(items, &list[i])
			}
		}
		for _, item := range items {
			step, title, errs := r.step(s, st, item)
			if len(errs) > 0 {
				fail(title, errs...)
				continue
			}
			step.Stage, step.Blocks = r.stage, blocks
			if st.OnChange != nil {
				if step.OnChange = hs[st.OnChange]; step.OnChange == nil {
					step.OnChange = r.project[st.OnChange]
				}
				step.OnChange.named = true
			}
			out = append(out, step)
		}
	}
	return out
}

// recipeName returns the file name of the recipe without its directory and
// extension, or "recipe" for a recipe that is written inline in its step.
func recipeName(st *project.Step) string {
	if st.Recipe.Pos.Path == st.Pos.Path {
		return "recipe"
	}
	base := filepath.Base(st.Recipe.Pos.Path)
	return strings.TrimSuffix(base, filepath.Ext(base))
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// stepName returns the name of a step, or title when it has none.
func stepName(s *project.Scope, st *project.Step, item *eval.Value, title string) (string, error) {
	if st.Name == nil {
		return title, nil
	}
	v, err := s.Eval(st.Name, item)
	if err != nil {
		return title, err
	}
	if _, ok := v.Reveal().(string); !ok {
		return title, value.Errorf(st.Name.Pos, "name must be text, not %s", eval.Describe(v))
	}
	return firstLine(v.String()), nil
}

// step evaluates the fields of a step. It returns the title of the
// step even when it fails, for the error message.
func (r *resolver) step(s *project.Scope, st *project.Step, item *eval.Value) (*Step, string, []error) {
	m := st.Module
	fields := map[string]eval.Value{}
	var errs []error
	for _, f := range m.Fields {
		v := st.Fields[f.Name]
		if v == nil {
			continue
		}
		var ev eval.Value
		var err error
		if f.Type == module.File || f.Type == module.Template {
			ev, err = s.Content(st, f.Name, item)
		} else if ev, err = s.Eval(v, item); err == nil {
			err = checkType(&f, ev, v.Pos)
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		fields[f.Name] = ev
	}
	title := m.Name
	if v, ok := fields[m.Main]; ok {
		title += " " + firstLine(v.String())
	}
	title, err := stepName(s, st, item, title)
	if err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return nil, title, errs
	}
	ms, err := m.NewStep(fields, st.Name != nil)
	if err != nil {
		return nil, title, []error{err}
	}
	return &Step{Title: title, Module: m.Name, Pos: st.Pos, Step: ms}, title, nil
}

func checkType(f *module.Field, v eval.Value, pos value.Pos) error {
	switch {
	case f.Type == module.Command && v.Reveal() == "" && !v.L.HasSecret():
		return value.Errorf(pos, "%s is empty", f.Name)
	case !f.Type.Fits(v.Reveal()):
		return value.Errorf(pos, "%s must be %s, not %s", f.Name, f.Type, eval.Describe(v))
	}
	return nil
}
