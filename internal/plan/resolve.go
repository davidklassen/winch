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

// Resolve returns the steps of a stage that run on a host, in order. It
// runs the expressions of the steps, so the facts of the hosts must be
// read.
func Resolve(s *project.Scope, h *project.Host, stage *project.Stage) ([]*Step, []error) {
	r := &resolver{host: h, stage: stage}
	r.list(s, stage.Steps, nil)
	return r.steps, r.errs
}

type resolver struct {
	host  *project.Host
	stage *project.Stage
	steps []*Step
	errs  []error
}

func (r *resolver) list(s *project.Scope, steps []*project.Step, recipes []*Recipe) {
	for _, st := range steps {
		if !st.On(r.host) {
			continue
		}
		fail := func(title string, errs ...error) {
			for _, err := range errs {
				r.errs = append(r.errs, prefixed(r.stage, recipes, title, err))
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
			r.list(s.Use(st), st.Recipe.Steps, append(slices.Clip(recipes), &Recipe{Name: name}))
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
			step.Stage, step.Recipes = r.stage, recipes
			r.steps = append(r.steps, step)
		}
	}
}

// recipeName returns the name of the file of the recipe, without its
// directory and its extension. A recipe that is written in the file of
// its step has no file of its own.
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

// step gives the fields of a step their values. It returns the
// title of the step also when it fails.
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

// checkType checks the value of a field against the type of the field.
func checkType(f *module.Field, v eval.Value, pos value.Pos) error {
	if !f.Type.Fits(v.Reveal()) {
		return value.Errorf(pos, "%s must be %s, not %s", f.Name, f.Type, eval.Describe(v))
	}
	return nil
}
