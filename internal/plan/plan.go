// Package plan finds what the steps of a project change on a host, and
// changes it.
package plan

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/value"
)

type Step struct {
	Stage   *project.Stage
	Recipes []*Recipe // the recipes around the step, the outer one first
	Title   string    // the name of the step, or its module and main value
	Module  string
	Pos     value.Pos
	module.Step
}

type Recipe struct {
	Name string
}

// prefix returns the stage and the names of the recipes as a line of
// output starts with them: a line of apply, an error, and the progress.
func prefix(stage *project.Stage, recipes []*Recipe) string {
	var b strings.Builder
	if stage.Title != "" {
		b.WriteString(stage.Title + ": ")
	}
	for _, r := range recipes {
		b.WriteString(r.Name + ": ")
	}
	return b.String()
}

func (s *Step) Prefix() string { return prefix(s.Stage, s.Recipes) }

func prefixed(stage *project.Stage, recipes []*Recipe, title string, err error) error {
	if title != "" {
		title += ": "
	}
	return fmt.Errorf("%s%s%w", prefix(stage, recipes), title, err)
}

// Line is a line of the plan of a host: a step that is not ok.
type Line struct {
	Step  *Step
	Mark  byte // +, ~, -, ?, or !
	Under []string
	Diff  []string // the diff of the change, under the other lines
	Every bool     // a command that runs every time
}

type Plan struct {
	Lines []Line
	Errs  []error

	steps   []*Step
	planned map[*Step]bool // the steps that have a line
}

// planHost is the host as the plan sees it: the real host, with the files
// as the earlier steps of the plan leave them, and the directories that
// they create for a file. It writes nothing.
type planHost struct {
	module.Host
	files map[string]*module.Written
}

func (h *planHost) Stat(ctx context.Context, path string) (helper.Info, error) {
	if f, ok := h.files[path]; ok {
		return f.Info, nil
	}
	info, err := h.Host.Stat(ctx, path)
	if err != nil || info.Kind != "" {
		return info, err
	}
	for p, f := range h.files {
		if f.Kind != "" && strings.HasPrefix(p, path+"/") {
			return helper.Info{Kind: "directory"}, nil
		}
	}
	return info, nil
}

func (h *planHost) Read(ctx context.Context, path string) ([]byte, error) {
	if f, ok := h.files[path]; ok {
		return f.Content, nil
	}
	return h.Host.Read(ctx, path)
}

var errWrite = errors.New("the plan writes nothing on a host")

func (h *planHost) Write(context.Context, helper.File) (int, string, error) { return 0, "", errWrite }

func (h *planHost) Remove(context.Context, string) error { return errWrite }

// Check reads the host and returns the plan of the steps. It writes
// nothing on the host. It calls at with each step before it checks it.
func Check(ctx context.Context, h module.Host, steps []*Step, at func(*Step)) *Plan {
	p := &Plan{steps: steps, planned: map[*Step]bool{}}
	view := &planHost{Host: h, files: map[string]*module.Written{}}
	// The last step that runs a program whose effect the plan cannot see,
	// and the last step that has a change.
	after, changed := "", ""
steps:
	for i, s := range steps {
		fail := func(err error) {
			p.Errs = append(p.Errs, prefixed(s.Stage, s.Recipes, s.Title, err))
		}
		add := func(l Line) {
			l.Step = s
			p.Lines = append(p.Lines, l)
			p.planned[s] = true
		}
		at(s)
		for _, o := range steps[:i] {
			if s.Path() == "" || o.Path() != s.Path() {
				continue
			}
			if why := s.Conflict(o.Step); why != "" {
				fail(fmt.Errorf("the %s step at %s %s", o.Module, o.Pos, why))
				continue steps
			}
		}
		if s.Reads() && after != "" {
			add(Line{Mark: '?', Under: []string{"known after " + after}})
			continue
		}
		if s.Runs() && changed != "" {
			add(Line{Mark: '?', Under: []string{"known after " + changed}})
			after = s.Title
			continue
		}
		c, err := s.Check(ctx, view)
		if err != nil {
			fail(err)
			continue
		}
		if c == nil {
			continue
		}
		add(Line{Mark: c.Mark, Under: c.Under, Diff: c.Diff, Every: c.Every})
		if c.After != nil {
			view.files[s.Path()] = c.After
		}
		if c.Runs && !c.Every {
			after = s.Title
		}
		if !c.Every {
			changed = s.Title
		}
	}
	return p
}

// Text gives the lines of the plan as the block of a host shows them,
// under the name of the host: it calls name for each stage and recipe,
// and line for each line, with their indents.
func (p *Plan) Text(name func(indent, name string), line func(indent string, l Line)) {
	var open []*Recipe
	var stage *project.Stage
	for _, l := range p.Lines {
		s := l.Step
		depth := 1
		if s.Stage.Title != "" {
			depth = 2
			if s.Stage != stage {
				name("  ", s.Stage.Title)
				stage, open = s.Stage, nil
			}
		}
		same := 0
		for same < len(open) && same < len(s.Recipes) && open[same] == s.Recipes[same] {
			same++
		}
		for i, r := range s.Recipes[same:] {
			name(strings.Repeat("  ", same+i+depth), r.Name)
		}
		open = s.Recipes
		line(strings.Repeat("  ", len(open)+depth), l)
	}
}

// Changes tells whether the plan has a line that is a change: any line
// but a command that runs every time.
func (p *Plan) Changes() bool {
	for _, l := range p.Lines {
		if !l.Every {
			return true
		}
	}
	return false
}

func (p *Plan) LinesIn(stages []*project.Stage) bool {
	return slices.ContainsFunc(p.Lines, func(l Line) bool { return slices.Contains(stages, l.Step.Stage) })
}

// Apply runs the steps of a stage on the host. Right before each change,
// it checks the step again. It calls at with each step before it checks
// it, and line for each line of output: the step and its change, or nil
// for a planned step that is already in place. It returns the number of
// changes and the error that stopped the host.
func (p *Plan) Apply(ctx context.Context, h module.Host, stage *project.Stage, at func(*Step), line func(*Step, *module.Change)) (int, error) {
	changes := 0
	for _, s := range p.steps {
		if s.Stage != stage {
			continue
		}
		at(s)
		c, err := s.Check(ctx, h)
		if err == nil && c != nil {
			err = c.Apply(ctx, h)
		}
		if err != nil {
			return changes, prefixed(s.Stage, s.Recipes, s.Title, err)
		}
		if c != nil || p.planned[s] {
			line(s, c)
		}
		if c != nil && !c.Every {
			changes++
		}
	}
	return changes, nil
}
