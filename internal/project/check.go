package project

import (
	"slices"
	"strings"

	"github.com/davidklassen/winch/internal/value"
)

// checker finds, for each host, the reads of variables that have no value
// and the cycles between values.
type checker struct {
	p     *Project
	steps bool // report the reads of a step that have no value
	errs  []error
	done  map[binding]bool
	stack []frame
	// A read is checked once for each use of its recipe and for each host,
	// but has one error on a host, or one cycle error.
	failed map[failure]bool
}

type failure struct {
	pos  value.Pos
	host string
}

type frame struct {
	b    binding
	name string
}

func check(p *Project, stepReads bool) []error {
	c := &checker{p: p, steps: stepReads, done: map[binding]bool{}, failed: map[failure]bool{}}
	vs := p.Values(nil)
	for _, h := range p.Hosts {
		s := vs.Host(h)
		triggered := map[*Handler]bool{}
		for _, st := range p.Stages {
			c.stepList(st.Steps, s, triggered)
			if st.Healthcheck != nil && st.Healthcheck.Command != nil && runs(st.Steps, h) {
				c.reads(p.readsOf(st.Healthcheck.Command), s, c.steps)
			}
		}
		c.handlers(p.Handlers, s, triggered)
		c.values(p.sets, s)
		c.values(p.Vars, s)
		for _, g := range p.Groups {
			if slices.Contains(h.Groups, g.Name) {
				c.values(g.Vars, s)
			}
		}
		c.values(h.Vars, s)
	}
	return c.errs
}

// values follows the reads of each value, so that a cycle that no step
// reads is found too.
func (c *checker) values(es []value.Entry, s *Scope) {
	for _, e := range es {
		c.value(binding{e.Value, s}, e.Key, false)
	}
}

func (c *checker) value(b binding, name string, missing bool) {
	if c.done[b] {
		return
	}
	c.done[b] = true
	c.stack = append(c.stack, frame{b, name})
	c.reads(c.p.readsOf(b.v), b.s, missing)
	c.stack = c.stack[:len(c.stack)-1]
}

// runs tells whether a step of steps runs on the host by its hosts.
func runs(steps []*Step, h *Host) bool {
	return slices.ContainsFunc(steps, func(st *Step) bool { return st.hostSet == nil || st.hostSet[h.Name] })
}

func (c *checker) stepList(steps []*Step, s *Scope, triggered map[*Handler]bool) {
	for _, st := range steps {
		if st.hostSet != nil && !st.hostSet[s.host.Name] {
			continue
		}
		c.reads(st.reads, s, c.steps)
		if st.OnChange != nil {
			triggered[st.OnChange] = true
		}
		if st.Recipe != nil {
			use, t := s.Use(st), map[*Handler]bool{}
			c.stepList(st.Recipe.Steps, use, t)
			c.handlers(st.Recipe.Handlers, use, t)
			c.values(st.Vars, s)
			c.values(st.Recipe.Vars, use)
		}
	}
}

func (c *checker) handlers(hs []*Handler, s *Scope, triggered map[*Handler]bool) {
	for _, h := range hs {
		if triggered[h] {
			c.stepList(h.Steps, s, triggered)
		}
	}
}

func (c *checker) reads(rs []read, s *Scope, missing bool) {
	for _, r := range rs {
		ls := s
		if r.host {
			ls = s.root()
		}
		b, ok := ls.lookup(r.name)
		if !ok && r.host {
			continue
		}
		if !ok {
			if f := (failure{r.pos, s.host.Name}); missing && !c.failed[f] {
				c.failed[f] = true
				c.errs = append(c.errs, value.Errorf(r.pos,
					"vars.%s has no value on %s; set it in vars, or limit the step with hosts",
					r.name, s.host.Name))
			}
			continue
		}
		if i := slices.IndexFunc(c.stack, func(f frame) bool { return f.b == b }); i >= 0 {
			if c.failed[failure{pos: r.pos}] {
				continue
			}
			c.failed[failure{pos: r.pos}] = true
			var names []string
			for _, f := range c.stack[i:] {
				names = append(names, "vars."+f.name)
			}
			if len(names) == 1 {
				c.errs = append(c.errs, value.Errorf(r.pos, "vars.%s reads itself", r.name))
			} else {
				c.errs = append(c.errs, value.Errorf(r.pos, "vars.%s reads itself: %s, vars.%s",
					r.name, strings.Join(names, ", "), r.name))
			}
			continue
		}
		c.value(b, r.name, missing)
	}
}
