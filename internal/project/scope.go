package project

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

// Values evaluates the values of the project with the facts of its hosts.
type Values struct {
	p      *Project
	facts  map[string]map[string]any // by host name
	unread map[string]error          // why the facts of a host cannot be read
	scopes map[*Host]*Scope
	hosts  map[hostKey]eval.Value
	all    map[bool]eval.Value // hosts, with and without their vars
}

type hostKey struct {
	h        *Host
	withVars bool
}

func (p *Project) Values(facts map[string]map[string]any) *Values {
	return &Values{p: p, facts: facts, scopes: map[*Host]*Scope{},
		hosts: map[hostKey]eval.Value{}, all: map[bool]eval.Value{}}
}

// Unread records that the facts of a host cannot be read. An expression
// that reads the facts of hosts then fails.
func (vs *Values) Unread(host string, err error) {
	if vs.unread == nil {
		vs.unread = map[string]error{}
	}
	vs.unread[host] = err
}

// unreadFacts returns an error when an expression reads facts that winch
// could not read: the facts of h, or the facts of any host when the
// expression can get another host from hosts, a variable, or item.
func (vs *Values) unreadFacts(uses *eval.Uses, h *Host, pos value.Pos) error {
	if !uses.Facts {
		return nil
	}
	if err := vs.unread[h.Name]; err != nil {
		return value.Errorf(pos, "gather the facts of %s: %v", h.Name, err)
	}
	if !vs.p.PeerFacts || !uses.Hosts && len(uses.Vars) == 0 && !uses.AnyHostVars && len(uses.Item) == 0 {
		return nil
	}
	for _, h := range vs.p.Hosts {
		if err := vs.unread[h.Name]; err != nil {
			return value.Errorf(pos, "gather the facts of %s: %v", h.Name, err)
		}
	}
	return nil
}

// Host returns the scope of h outside any recipe.
func (vs *Values) Host(h *Host) *Scope {
	s, ok := vs.scopes[h]
	if !ok {
		s = &Scope{vs: vs, host: h, memo: map[*value.Value]eval.Value{}}
		vs.scopes[h] = s
	}
	return s
}

// Scope is where a value is evaluated: a host, and a use of a recipe.
type Scope struct {
	vs     *Values
	host   *Host
	parent *Scope // where the vars of the recipe step are evaluated
	step   *Step  // the recipe step of this use, nil outside a recipe
	memo   map[*value.Value]eval.Value
	busy   []*value.Value
}

// Use returns the scope inside the recipe that the step uses.
func (s *Scope) Use(step *Step) *Scope {
	return &Scope{vs: s.vs, host: s.host, parent: s, step: step, memo: map[*value.Value]eval.Value{}}
}

func (s *Scope) root() *Scope {
	for s.parent != nil {
		s = s.parent
	}
	return s
}

// binding is the value that a name has in a scope, and the scope to
// evaluate it in.
type binding struct {
	v *value.Value
	s *Scope
}

func last(entries []value.Entry, name string) *value.Value {
	for _, entrie := range slices.Backward(entries) {
		if entrie.Key == name {
			return entrie.Value
		}
	}
	return nil
}

// lookup finds the value of a variable. The first of these wins: --set,
// the vars of the recipe step, the host, its groups, the project, the
// defaults of the recipe.
func (s *Scope) lookup(name string) (binding, bool) {
	if v := last(s.vs.p.sets, name); v != nil {
		return binding{v, s.root()}, true
	}
	if s.step != nil {
		if v := last(s.step.Vars, name); v != nil {
			return binding{v, s.parent}, true
		}
	}
	if v := s.hostValue(name); v != nil {
		return binding{v, s.root()}, true
	}
	if s.step != nil {
		if v := last(s.step.Recipe.Vars, name); v != nil {
			return binding{v, s}, true
		}
	}
	return binding{}, false
}

// hostValue returns the value of a name from the host, its groups, or
// the project.
func (s *Scope) hostValue(name string) *value.Value {
	if v := last(s.host.Vars, name); v != nil {
		return v
	}
	for _, g := range slices.Backward(s.host.Groups) {
		for _, group := range s.vs.p.Groups {
			if group.Name == g {
				if v := last(group.Vars, name); v != nil {
					return v
				}
			}
		}
	}
	return last(s.vs.p.Vars, name)
}

// Var returns the value of vars.<name>.
func (s *Scope) Var(name string) (eval.Value, error) {
	b, ok := s.lookup(name)
	if !ok {
		return eval.Value{}, fmt.Errorf("vars.%s is not set on %s", name, s.host.Name)
	}
	if v, ok := b.s.memo[b.v]; ok {
		return v, nil
	}
	if slices.Contains(b.s.busy, b.v) {
		return eval.Value{}, value.Errorf(b.v.Pos, "vars.%s refers to itself", name)
	}
	b.s.busy = append(b.s.busy, b.v)
	v, err := b.s.Eval(b.v, nil)
	b.s.busy = b.s.busy[:len(b.s.busy)-1]
	if err != nil {
		return eval.Value{}, err
	}
	b.s.memo[b.v] = v
	return v, nil
}

func (s *Scope) env(item *eval.Value) eval.Env {
	return eval.Env{
		Vars:  s.Var,
		Host:  func(withVars bool) (eval.Value, error) { return s.vs.host(s.host, withVars) },
		Hosts: s.vs.allHosts,
		Item:  item,
	}
}

// Eval evaluates a value of the project. item is the element of the
// loop, or nil.
func (s *Scope) Eval(v *value.Value, item *eval.Value) (eval.Value, error) {
	switch v.Kind {
	case value.Null:
		return eval.Value{}, nil
	case value.Bool:
		return eval.NewValue(v.Bool, nil), nil
	case value.Int:
		return eval.NewValue(v.Int, nil), nil
	case value.Float:
		return eval.NewValue(v.Float, nil), nil
	case value.String:
		return eval.NewValue(v.Str, nil), nil
	case value.Secret:
		text, ok := s.vs.p.secrets[v]
		if !ok {
			return eval.Value{}, value.Errorf(v.Pos, "the secrets of the project have not been decrypted")
		}
		return eval.NewValue(text.Reveal(), eval.SecretLabel()), nil
	case value.List:
		list := make([]any, len(v.List))
		l := &eval.Label{}
		for i, x := range v.List {
			e, err := s.Eval(x, item)
			if err != nil {
				return eval.Value{}, err
			}
			list[i] = e.Reveal()
			l.Elems = append(l.Elems, e.L)
		}
		return eval.NewValue(list, eval.Clean(l)), nil
	case value.Map:
		m := make(map[string]any, len(v.Map))
		l := &eval.Label{Keys: map[string]*eval.Label{}}
		for _, en := range v.Map {
			e, err := s.Eval(en.Value, item)
			if err != nil {
				return eval.Value{}, err
			}
			m[en.Key] = e.Reveal()
			l.Keys[en.Key] = e.L
		}
		return eval.NewValue(m, eval.Clean(l)), nil
	}

	var r eval.Value
	var err error
	if v.Kind == value.Expr {
		x := s.vs.p.exprs[v]
		if err := s.vs.unreadFacts(&x.Uses, s.host, v.Pos); err != nil {
			return eval.Value{}, err
		}
		r, err = x.Eval(s.env(item))
	} else {
		t := s.vs.p.tpls[v]
		if err := s.vs.unreadFacts(&t.Uses, s.host, v.Pos); err != nil {
			return eval.Value{}, err
		}
		r, err = t.Exec(s.env(item))
	}
	if err != nil {
		return eval.Value{}, exprError(v, err)
	}
	return r, nil
}

// host returns the value of host for an expression.
func (vs *Values) host(h *Host, withVars bool) (eval.Value, error) {
	if v, ok := vs.hosts[hostKey{h, withVars}]; ok {
		return v, nil
	}
	s := vs.Host(h)
	vars := map[string]any{}
	varsLabel := &eval.Label{Keys: map[string]*eval.Label{}}
	var names []string
	if withVars {
		for _, es := range [][]value.Entry{vs.p.Vars, h.Vars, vs.p.sets} {
			for _, e := range es {
				names = append(names, e.Key)
			}
		}
		for _, g := range vs.p.Groups {
			if slices.Contains(h.Groups, g.Name) {
				for _, e := range g.Vars {
					names = append(names, e.Key)
				}
			}
		}
	}
	for _, name := range names {
		v, err := s.Var(name)
		if err != nil {
			return eval.Value{}, err
		}
		vars[name] = v.Reveal()
		varsLabel.Keys[name] = v.L
	}
	groups := make([]any, len(h.Groups))
	for i, g := range h.Groups {
		groups[i] = g
	}
	var facts any
	if f, ok := vs.facts[h.Name]; ok {
		facts = f
	}
	v := eval.NewValue(
		map[string]any{"name": h.Name, "address": h.Address, "groups": groups, "vars": vars, "facts": facts},
		eval.Clean(&eval.Label{Keys: map[string]*eval.Label{"vars": varsLabel}}))
	vs.hosts[hostKey{h, withVars}] = v
	return v, nil
}

// allHosts returns the value of hosts for an expression.
func (vs *Values) allHosts(withVars bool) (eval.Value, error) {
	if v, ok := vs.all[withVars]; ok {
		return v, nil
	}
	list := make([]any, len(vs.p.Hosts))
	l := &eval.Label{}
	for i, h := range vs.p.Hosts {
		v, err := vs.host(h, withVars)
		if err != nil {
			return eval.Value{}, err
		}
		list[i] = v.Reveal()
		l.Elems = append(l.Elems, v.L)
	}
	v := eval.NewValue(list, eval.Clean(l))
	vs.all[withVars] = v
	return v, nil
}

// When evaluates the when of a step. A step without when runs.
func (s *Scope) When(step *Step) (bool, error) {
	if step.When == nil {
		return true, nil
	}
	v, err := s.Eval(step.When, nil)
	if err != nil {
		return false, err
	}
	b, ok := v.Reveal().(bool)
	if !ok {
		return false, value.Errorf(step.When.Pos, "when must evaluate to true or false, not %s", eval.Describe(v))
	}
	return b, nil
}

// Loop evaluates the loop of a step. It returns nil for a step without loop.
func (s *Scope) Loop(step *Step) ([]eval.Value, error) {
	if step.Loop == nil {
		return nil, nil
	}
	v, err := s.Eval(step.Loop, nil)
	if err != nil {
		return nil, err
	}
	items, ok := v.Elems()
	if !ok {
		return nil, value.Errorf(step.Loop.Pos, "loop must evaluate to a list, not %s", eval.Describe(v))
	}
	return items, nil
}

// Content returns the content of a File or a Template field of a step:
// the file as it is, or the result of the template. item is the element
// of the loop, or nil.
func (s *Scope) Content(step *Step, field string, item *eval.Value) (eval.Value, error) {
	v := step.Fields[field]
	path, shown := step.Files[field], v.Str
	// fail returns an error of the file. When the path comes from a secret,
	// the error would show the path, so fail replaces it.
	fail := func(err error) (eval.Value, error) { return eval.Value{}, err }
	if v.Tagged() {
		// The path is known only now.
		pv, err := s.Eval(v, item)
		if err != nil {
			return eval.Value{}, err
		}
		text, ok := pv.Reveal().(string)
		if !ok {
			return eval.Value{}, value.Errorf(v.Pos, "%s must be a path to a file, not %s", field, eval.Describe(pv))
		}
		path, shown = v.Pos.Join(text), pv.String()
		if pv.L.HasSecret() {
			fail = func(error) (eval.Value, error) {
				return eval.Value{}, value.Errorf(v.Pos, "%s", eval.SecretError)
			}
		}
	}
	t := step.Templates[field]
	if t == nil {
		data, err := os.ReadFile(path)
		if err != nil {
			if pe, ok := errors.AsType[*fs.PathError](err); ok {
				err = pe.Err
			}
			return fail(value.Errorf(v.Pos, "open %s: %v", shown, err))
		}
		if step.Module.Field(field).Type != module.Template {
			return eval.NewValue(string(data), nil), nil
		}
		var errs []error
		if t, errs = eval.ParseTemplate(string(data)); len(errs) > 0 {
			return fail(s.fileError(path, string(data), errs[0]))
		}
		for _, r := range t.Vars {
			if _, ok := s.lookup(r.Name); !ok {
				return fail(s.fileError(path, t.Text(),
					&eval.Error{Off: r.Off, Msg: fmt.Sprintf("vars.%s is not set on %s", r.Name, s.host.Name)}))
			}
		}
	}
	if err := s.vs.unreadFacts(&t.Uses, s.host, v.Pos); err != nil {
		return eval.Value{}, err
	}
	r, err := t.Exec(s.env(item))
	if err != nil {
		return fail(s.fileError(path, t.Text(), err))
	}
	return r, nil
}

// fileError adds the line and column in the template file to err.
func (s *Scope) fileError(path, text string, err error) error {
	e, ok := errors.AsType[*eval.Error](err)
	if !ok {
		return err
	}
	line, col := eval.Position(text, e.Off)
	return value.Errorf(value.Pos{File: value.Display(s.vs.p.Dir, path), Path: path, Line: line, Col: col}, "%s", e.Msg)
}
