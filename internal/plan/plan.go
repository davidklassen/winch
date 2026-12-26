// Package plan finds what the steps of a project change on a host, and
// changes it.
package plan

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/davidklassen/winch/internal/helper"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

type Step struct {
	Recipes []*Recipe // the recipes around the step, the outer one first
	Title   string    // the name of the step, or its module and main value
	Module  string
	Pos     value.Pos
	module.Step
}

type Recipe struct {
	Name string
}

// prefix returns the names of the recipes as a line of output starts
// with them.
func prefix(recipes []*Recipe) string {
	var b strings.Builder
	for _, r := range recipes {
		b.WriteString(r.Name + ": ")
	}
	return b.String()
}

// prefixed puts the recipes and the title of a step before its error.
func prefixed(recipes []*Recipe, title string, err error) error {
	if title != "" {
		title += ": "
	}
	return fmt.Errorf("%s%s%w", prefix(recipes), title, err)
}

// Line is a line of the plan of a host: a step that is not ok.
type Line struct {
	Recipes []*Recipe
	Mark    byte // +, ~, -, ?, or !
	Title   string
	Under   []string
	Every   bool // a command that runs every time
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
// nothing on the host.
func Check(ctx context.Context, h module.Host, steps []*Step) *Plan {
	p := &Plan{steps: steps, planned: map[*Step]bool{}}
	view := &planHost{Host: h, files: map[string]*module.Written{}}
	// The last step that runs a program whose effect the plan cannot see,
	// and the last step that has a change.
	after, changed := "", ""
steps:
	for i, s := range steps {
		fail := func(err error) {
			p.Errs = append(p.Errs, prefixed(s.Recipes, s.Title, err))
		}
		add := func(mark byte, under []string, every bool) {
			p.Lines = append(p.Lines, Line{Recipes: s.Recipes, Mark: mark, Title: s.Title, Under: under, Every: every})
			p.planned[s] = true
		}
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
			add('?', []string{"known after " + after}, false)
			continue
		}
		if s.Runs() && changed != "" {
			add('?', []string{"known after " + changed}, false)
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
		add(c.Mark, c.Under, c.Every)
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

// Text returns the lines of the plan as the block of a host shows them,
// under the name of the host. These can hold text from the host: show
// makes one line of a title, and under makes the lines under a step.
func (p *Plan) Text(show func(string) string, under func([]string) []string) string {
	var b strings.Builder
	var open []*Recipe
	for _, l := range p.Lines {
		same := 0
		for same < len(open) && same < len(l.Recipes) && open[same] == l.Recipes[same] {
			same++
		}
		for i, r := range l.Recipes[same:] {
			fmt.Fprintf(&b, "%s%s\n", strings.Repeat("  ", same+i+1), show(r.Name))
		}
		open = l.Recipes
		indent := strings.Repeat("  ", len(open)+1)
		fmt.Fprintf(&b, "%s%c %s\n", indent, l.Mark, show(l.Title))
		for _, u := range under(l.Under) {
			fmt.Fprintf(&b, "%s    %s\n", indent, u)
		}
	}
	return b.String()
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

// Apply runs the steps on the host. Right before each change, it checks
// the step again. It calls line for each line of output, and returns the
// number of changes and the error that stopped the host.
func (p *Plan) Apply(ctx context.Context, h module.Host, line func(string)) (int, error) {
	changes := 0
	for _, s := range p.steps {
		c, err := s.Check(ctx, h)
		if err == nil && c != nil {
			err = c.Apply(ctx, h)
		}
		if err != nil {
			return changes, prefixed(s.Recipes, s.Title, err)
		}
		switch {
		case c != nil:
			line(fmt.Sprintf("%s%c %s", prefix(s.Recipes), c.Mark, s.Title))
			if !c.Every {
				changes++
			}
		case p.planned[s]:
			line(prefix(s.Recipes) + s.Title + ": already in place")
		}
	}
	return changes, nil
}
