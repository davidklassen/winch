package project

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/ast"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/vm"

	"github.com/davidklassen/winch/internal/facts"
	"github.com/davidklassen/winch/internal/yamlx"
)

type Recipe struct {
	Name    string
	Require []Require
	Steps   []Step
	// Handlers are in declared order.
	Handlers []*Handler
	reads    []varRead
}

// Handler is a handler of a recipe, or of a stage with Recipe nil.
type Handler struct {
	Name     string
	Recipe   *Recipe
	Pipeline string
	Stage    string
	Steps    []Step
	Pos      yamlx.Pos
}

// ConfirmsAccess reports whether a step or a handler step of the recipe has
// confirm_access.
func (r *Recipe) ConfirmsAccess() bool {
	return slices.ContainsFunc(r.Steps, confirms) || slices.ContainsFunc(r.Handlers, (*Handler).ConfirmsAccess)
}

// ConfirmsAccess reports whether a step of the handler has confirm_access.
func (h *Handler) ConfirmsAccess() bool { return slices.ContainsFunc(h.Steps, confirms) }

func confirms(st Step) bool { return st.ConfirmAccess }

// Owner is the name of the recipe or the stage of the handler.
func (h *Handler) Owner() string {
	if h.Recipe == nil {
		return h.Stage
	}
	return h.Recipe.Name
}

// FullName is <recipe>.<handler>, or <stage>.<handler>.
func (h *Handler) FullName() string { return h.Owner() + "." + h.Name }

// Record names the handler in the pending handlers on a host. A handler of a
// stage is <pipeline>\t<stage>\t<handler>: neither a stage name nor a handler
// name holds a tab.
func (h *Handler) Record() string {
	if h.Recipe == nil {
		return h.Pipeline + "\t" + h.Stage + "\t" + h.Name
	}
	return h.FullName()
}

// ParseRecord returns the recipe, or the pipeline and the stage, and the
// handler of a record that Record returns.
func ParseRecord(record string) (recipe, pipeline, stage, handler string) {
	if f := strings.Split(record, "\t"); len(f) == 3 {
		return "", f[0], f[1], f[2]
	}
	recipe, handler, _ = strings.Cut(record, ".")
	return recipe, "", "", handler
}

// Require is one requirement of a recipe: an expression on facts.
type Require struct {
	Text    string
	Pos     yamlx.Pos
	program *vm.Program
}

type requireEnv struct {
	Facts facts.Facts `expr:"facts"`
}

type recipeFile struct {
	Require  []*yamlx.Node `yaml:"require" type:"list of expressions" line:"conditions on facts" doc:"Conditions on facts, each an !expr. Every host where the recipe runs in the pipeline meets all of them, or it fails at plan. They see only facts."`
	Vars     *yamlx.Node   `yaml:"vars" type:"map" line:"defaults of the recipe's own variables" doc:"Defaults of the recipe's own variables. Their names start with the recipe name and _."`
	Steps    []*yamlx.Node `yaml:"steps,required" type:"list of steps" line:"module steps, in order" doc:"Module steps, in order. A recipe cannot run another recipe."`
	Handlers *yamlx.Node   `yaml:"handlers" type:"map of lists of steps" line:"steps that run after a change" doc:"Steps that run after a change. They run after the last step of the recipe, when a step notified them. Run winch doc handlers."`
}

func (*recipeFile) Noun() string { return "a recipe" }

// errReported is the error of a step that uses a recipe whose recipe.yaml
// failed to load. That error was reported once.
var errReported = errors.New("the recipe failed to load")

// readRecipes reads every recipe and adds its defaults.
func (l *loader) readRecipes() error {
	var errs []error
	for _, p := range l.layout.recipes {
		name := p.name
		l.recipes[name] = nil
		dir := "recipes/" + name
		switch {
		case varNameRe.MatchString(name):
		case p.node != nil:
			errs = append(errs, yamlx.Errorf(p.pos, "recipe %q: a recipe name has only lowercase letters, digits, and _", name))
			continue
		default:
			errs = append(errs, fmt.Errorf("%s: a recipe name has only lowercase letters, digits, and _", dir))
			continue
		}
		n, err := p.parse(l.dir)
		if errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, fmt.Errorf("%s/ has no recipe.yaml", dir))
			continue
		}
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var rf recipeFile
		if err := yamlx.Decode(n, &rf); err != nil {
			errs = append(errs, err)
			continue
		}
		errs = append(errs, l.declare(rf.Vars, name)...)
		l.files[name] = &rf
	}
	return errors.Join(errs...)
}

// loadRecipes loads the recipes that readRecipes read. A recipe that fails
// stays nil in l.recipes.
func (l *loader) loadRecipes() error {
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(l.files)) {
		rf := l.files[name]
		r := &Recipe{Name: name}
		start := len(l.reads)
		var rerrs []error
		for _, rn := range rf.Require {
			req, err := compileRequire(rn)
			rerrs = append(rerrs, err)
			r.Require = append(r.Require, req)
		}
		for _, sn := range rf.Steps {
			st, err := l.loadStep(sn, r, plainStep)
			rerrs = append(rerrs, err)
			r.Steps = append(r.Steps, st)
		}
		var err error
		r.Handlers, err = l.loadHandlers(rf.Handlers, r)
		rerrs = append(rerrs, err)
		if err := errors.Join(rerrs...); err != nil {
			errs = append(errs, err)
			continue
		}
		r.reads = slices.Clone(l.reads[start:])
		l.recipes[name] = r
	}
	return errors.Join(errs...)
}

// loadHandlers loads the handlers of r, or of a stage when r is nil, from n,
// a map of names to lists of steps.
func (l *loader) loadHandlers(n *yamlx.Node, r *Recipe) ([]*Handler, error) {
	if n == nil || n.Kind == yamlx.Null {
		return nil, nil
	}
	if n.Kind != yamlx.Map {
		return nil, yamlx.Errorf(n.Pos, "handlers: expected a map, got %s", yamlx.Describe(n))
	}
	var out []*Handler
	var errs []error
	for _, p := range n.Pairs {
		switch {
		case !varNameRe.MatchString(p.Key):
			errs = append(errs, yamlx.Errorf(p.KeyPos, "handler %q: a handler name has only lowercase letters, digits, and _", p.Key))
			continue
		case p.Value.Kind != yamlx.List:
			errs = append(errs, yamlx.Errorf(p.Value.Pos, "handler %q: expected a list of steps, got %s", p.Key, yamlx.Describe(p.Value)))
			continue
		case len(p.Value.Items) == 0:
			errs = append(errs, yamlx.Errorf(p.Value.Pos, "handler %q: a handler needs at least one step", p.Key))
			continue
		}
		h := &Handler{Name: p.Key, Recipe: r, Pos: p.KeyPos}
		for _, sn := range p.Value.Items {
			st, err := l.loadStep(sn, r, handlerStep)
			errs = append(errs, err)
			h.Steps = append(h.Steps, st)
		}
		out = append(out, h)
	}
	return out, errors.Join(errs...)
}

func (l *loader) recipe(name string, pos yamlx.Pos) (*Recipe, error) {
	r, ok := l.recipes[name]
	switch {
	case !ok:
		return nil, yamlx.Errorf(pos, "unknown recipe %q%s", name, yamlx.Suggest(name, slices.Sorted(maps.Keys(l.recipes))))
	case r == nil:
		return nil, errReported
	}
	return r, nil
}

// loopNames returns the value of c for each item of loop, when the loop is a
// literal list.
func loopNames(loop *value, c *computed) ([]string, bool) {
	if loop.computed != nil {
		return nil, false
	}
	var out []string
	for _, item := range loop.node.Items {
		name, err := c.evalItem(yamlx.Value(item))
		s, ok := name.(string)
		if err != nil || !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func compileRequire(n *yamlx.Node) (Require, error) {
	text, ok := n.Value.(string)
	if n.Tag != "!expr" || !ok {
		return Require{}, yamlx.Errorf(n.Pos, `require: an item is an expression with the !expr tag, such as !expr 'facts.os.id == "debian"'`)
	}
	prog, err := expr.Compile(text, expr.Env(requireEnv{}), expr.AsBool(), expr.Optimize(false))
	if err != nil {
		return Require{}, yamlx.Errorf(n.Pos, "require: %s", exprMessage(err, text, []string{"facts"}))
	}
	check := &exprCheck{named: map[ast.Node]bool{}, where: func(loc file.Location) (yamlx.Pos, string) {
		return n.Pos, (&file.Error{Location: loc}).Bind(prog.Source()).Snippet
	}}
	ast.Walk(new(prog.Node()), check)
	if len(check.errs) > 0 {
		return Require{}, yamlx.Errorf(n.Pos, "require: %s", check.errs[0].Msg)
	}
	return Require{Text: text, Pos: n.Pos, program: prog}, nil
}

// Check returns an error for the first requirement that the facts do not meet.
func (r *Recipe) Check(f facts.Facts) error {
	for _, req := range r.Require {
		out, err := expr.Run(req.program, requireEnv{Facts: f})
		if err != nil {
			return yamlx.Errorf(req.Pos, "require: %s", exprMessage(err, req.Text, []string{"facts"}))
		}
		if ok, _ := out.(bool); !ok {
			has := fmt.Sprintf("os.id %q, os.version %q, os.codename %q", f.OS.ID, f.OS.Version, f.OS.Codename)
			if strings.Contains(req.Text, "os.arch") {
				has += fmt.Sprintf(", os.arch %q", f.OS.Arch)
			}
			if strings.Contains(req.Text, "facts.reboot_required") {
				has += fmt.Sprintf(", reboot_required %t", f.RebootRequired)
			}
			return yamlx.Errorf(req.Pos, "recipe %s requires %s; the host has %s", r.Name, req.Text, has)
		}
	}
	return nil
}
