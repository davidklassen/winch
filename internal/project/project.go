// Package project loads a project: winch.yaml and the files it points to.
package project

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

// Project is winch.yaml with the files it includes.
type Project struct {
	Name       string
	Dir        string // the absolute path of the directory of winch.yaml
	SSHConfig  string // an absolute path, or ""
	Recipients []string
	Hosts      []*Host
	Groups     []*Group
	Vars       []value.Entry
	Stages     []*Stage
	Handlers   []*Handler
	Secrets    []*value.Value
	// PeerFacts is true when one expression reads facts and one uses
	// hosts. The run then reads the facts of every host.
	PeerFacts bool

	sets    []value.Entry // from --set
	exprs   map[*value.Value]*eval.Expr
	tpls    map[*value.Value]*eval.Template
	reads   map[*value.Value][]read      // the reads of each !expr and !tpl
	secrets map[*value.Value]eval.Secret // the plaintext of each !secret, once read
}

// Host is a server that winch manages.
type Host struct {
	Name    string
	Address string
	User    string
	Groups  []string
	Vars    []value.Entry
}

type Group struct {
	Name string
	Vars []value.Entry
}

// Stage is a list of steps that every host finishes before any host
// starts the next stage.
type Stage struct {
	Name string
	// Title is what messages show for the stage: its name, or else its
	// number. It is "" in a project without stages.
	Title       string
	Steps       []*Step
	Parallelism int // 0 when the stage has none
	Healthcheck *Healthcheck
}

type Healthcheck struct {
	Command *value.Value // text or !tpl
	Stable  time.Duration
	Timeout time.Duration
	// StableText and TimeoutText are the two times as the project writes
	// them, for messages.
	StableText, TimeoutText string
}

// A Handler is a list of steps that runs after a step that names it in
// on_change changes something.
type Handler struct {
	Name  string
	Pos   value.Pos
	Steps []*Step
}

// A Recipe is a recipe file. The steps that include the same file share
// one Recipe; Step.Vars holds the values of each use.
type Recipe struct {
	Pos      value.Pos
	Vars     []value.Entry // the defaults
	Steps    []*Step
	Handlers []*Handler
	reads    map[string]bool // the names that the recipe reads
	unknown  bool            // a read in the recipe can name any value
}

// Step is a module step or a recipe step.
type Step struct {
	Pos      value.Pos
	Name     *value.Value
	Hosts    []string // nil for all hosts
	When     *value.Value
	Loop     *value.Value
	OnChange *Handler
	Module   *module.Module
	Fields   map[string]*value.Value
	// Files maps each File or Template field to its absolute path, and
	// Templates maps each Template field to its parsed file. A field whose
	// path is an !expr or a !tpl has no entry in either map.
	Files     map[string]string
	Templates map[string]*eval.Template
	Recipe    *Recipe
	Vars      []value.Entry // the values for this use of the recipe

	hostSet map[string]bool
	reads   []read // the reads of the fields, in the scope of the step
}

// On reports whether the hosts of the step include h.
func (s *Step) On(h *Host) bool {
	return s.hostSet == nil || s.hostSet[h.Name]
}

// read is a read of vars.<name>.
type read struct {
	name string
	pos  value.Pos
	// host is set for a read through host.vars or the vars of an element of
	// hosts. Such a read of a name that has no value gives nil, so it is
	// not an error.
	host bool
}

type loader struct {
	p       *Project
	modules []*module.Module
	errs    []error
	files   map[string]*eval.Template // template files by path
	// A file included twice is loaded once and shared.
	recipes   map[*value.Value]*Recipe
	varLists  map[*value.Value][]value.Entry
	stepLists map[*value.Value][]*Step
	fileErrs  map[string]bool
	allReads  map[string]bool // every name read anywhere
	allVars   bool            // something reads the vars of a host not by name
	facts     bool            // an expression reads facts
	allHosts  bool            // an expression uses hosts
	recipe    *Recipe         // the recipe whose scope the values being read are in
	handlers  []*Handler      // the handlers of the recipe being read
	inHandler bool            // the steps being read are the steps of a handler
	item      bool            // the values being read can read item
	unread    []error         // the values that nothing reads
}

// Load loads the project in dir. sets are the values of --set. With
// stepReads, it checks that each value a step reads has a value.
func Load(ctx context.Context, dir string, sets []value.Entry, modules []*module.Module, stepReads bool) (*Project, []error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return nil, []error{err}
	}
	root, errs := value.Load(ctx, filepath.Join(dir, "winch.yaml"), dir)
	p := &Project{Dir: dir, sets: sets, exprs: map[*value.Value]*eval.Expr{},
		tpls: map[*value.Value]*eval.Template{}, reads: map[*value.Value][]read{}}
	l := &loader{p: p, modules: modules, errs: errs, files: map[string]*eval.Template{}, recipes: map[*value.Value]*Recipe{},
		varLists: map[*value.Value][]value.Entry{}, stepLists: map[*value.Value][]*Step{},
		fileErrs: map[string]bool{}, allReads: map[string]bool{}}
	if len(errs) == 0 {
		l.project(root)
		if len(l.errs) == 0 {
			l.unreadProject()
			l.errs = append(l.errs, l.unread...)
			l.errs = append(l.errs, check(p, stepReads)...)
		}
	}
	return p, l.errs
}

func (l *loader) errorf(pos value.Pos, format string, args ...any) {
	l.errs = append(l.errs, value.Errorf(pos, format, args...))
}

// fields reports whether v is a map. It adds an error for each key that
// is not in keys.
func (l *loader) fields(v *value.Value, what string, keys ...string) bool {
	if v.Kind != value.Map {
		l.errorf(v.Pos, "%s must be a map, not %s", what, v.Describe())
		return false
	}
	for _, e := range v.Map {
		if !slices.Contains(keys, e.Key) {
			l.errs = append(l.errs, value.Unknown(e.KeyPos, e.Key, keys))
		}
	}
	return true
}

func (l *loader) text(v *value.Value, what string) string {
	if v.Kind != value.String {
		l.errorf(v.Pos, "%s must be a string, not %s", what, v.Describe())
	}
	return v.Str
}

func (l *loader) texts(v *value.Value, what string) []string {
	if v.Kind != value.List {
		l.errorf(v.Pos, "%s must be a list of strings, not %s", what, v.Describe())
		return nil
	}
	var out []string
	for _, x := range v.List {
		out = append(out, l.text(x, what))
	}
	return out
}

func (l *loader) duration(v *value.Value, what string) (time.Duration, bool) {
	d, err := time.ParseDuration(v.Str)
	if v.Kind != value.String || err != nil {
		l.errorf(v.Pos, "%s must be a duration, such as 90s, not %s", what, v.Describe())
		return 0, false
	}
	if d < 0 {
		// A timeout of zero is an error too.
		rule := "at least 0"
		if what == "timeout" {
			rule = "greater than 0"
		}
		l.errorf(v.Pos, "%s must be %s, not %s", what, rule, v.Str)
		return 0, false
	}
	return d, true
}

func (l *loader) project(v *value.Value) {
	p := l.p
	pos := v.Pos
	pos.Line, pos.Col = 0, 0
	if v.Kind == value.Null {
		v = &value.Value{Pos: v.Pos, Kind: value.Map}
	}
	if !l.fields(v, "winch.yaml", "name", "hosts", "groups", "vars", "steps", "stages",
		"handlers", "recipients", "ssh_config") {
		return
	}
	switch n := v.Get("name"); {
	case n == nil:
		l.errorf(pos, "the project needs a name, such as name: myproject")
	case n.Kind == value.String && n.Str == "":
		l.errorf(n.Pos, "the project needs a name, such as name: myproject")
	default:
		p.Name = l.text(n, "name")
		if n.Kind == value.String {
			l.projectName(n.Pos, p.Name)
		}
	}
	if x := v.Get("ssh_config"); x != nil {
		p.SSHConfig = x.Pos.Join(l.text(x, "ssh_config"))
	}
	if x := v.Get("recipients"); x != nil {
		p.Recipients = l.texts(x, "recipients")
		if x.Kind == value.List {
			var first *value.Value
			mixed := false
			for _, r := range x.List {
				if r.Kind != value.String {
					continue
				}
				switch {
				case !publicKey(r.Str):
					l.errorf(r.Pos, "%q is not an age public key", r.Str)
				case first == nil:
					first = r
				case PostQuantum(r.Str) != PostQuantum(first.Str) && !mixed:
					mixed = true
					l.errorf(r.Pos, "%v", ErrMixedRecipients)
				}
			}
		}
	}
	if x := v.Get("hosts"); x != nil {
		l.hosts(x)
	}
	if x := v.Get("groups"); x != nil {
		l.groups(x)
	}
	if x := v.Get("vars"); x != nil {
		p.Vars = l.vars(x)
	}
	if x := v.Get("handlers"); x != nil {
		p.Handlers = l.handlerList(x)
	}
	steps, stages := v.Get("steps"), v.Get("stages")
	switch {
	case steps != nil && stages != nil:
		var pos value.Pos
		for _, e := range v.Map {
			if e.Key == "steps" || e.Key == "stages" {
				pos = e.KeyPos
			}
		}
		l.errorf(pos, "a project has steps or stages, not both")
	case stages != nil:
		if stages.Kind != value.List {
			l.errorf(stages.Pos, "stages must be a list, not %s", stages.Describe())
			break
		}
		seen := map[string]int{}
		for _, s := range stages.List {
			st := l.stage(s)
			if st == nil {
				continue
			}
			p.Stages = append(p.Stages, st)
			if st.Title = st.Name; st.Name == "" {
				st.Title = strconv.Itoa(len(p.Stages))
			}
			if n := s.Get("name"); n != nil && n.Kind == value.String {
				if line, ok := seen[st.Name]; ok {
					l.errorf(n.Pos, "duplicate stage name %q, first defined at line %d", st.Name, line)
				}
				seen[st.Name] = n.Pos.Line
			}
		}
	default:
		st := &Stage{}
		if steps != nil {
			st.Steps = l.steps(steps)
		}
		p.Stages = []*Stage{st}
	}
}

func (l *loader) hosts(v *value.Value) {
	if v.Kind != value.Map {
		l.errorf(v.Pos, "hosts must be a map, not %s", v.Describe())
		return
	}
	var groups []*value.Value
	defer func() {
		for _, g := range groups {
			if slices.ContainsFunc(l.p.Hosts, func(h *Host) bool { return h.Name == g.Str }) {
				l.errorf(g.Pos, "group %q has the same name as a host", g.Str)
			}
		}
	}()
	for _, e := range v.Map {
		h := &Host{Name: e.Key, Address: e.Key}
		l.p.Hosts = append(l.p.Hosts, h)
		l.name(e.KeyPos, "host", e.Key)
		x := e.Value
		if x.Kind == value.Null || !l.fields(x, "a host", "address", "user", "groups", "vars") {
			continue
		}
		if a := x.Get("address"); a != nil {
			h.Address = l.text(a, "address")
		}
		if u := x.Get("user"); u != nil {
			h.User = l.text(u, "user")
		}
		if g := x.Get("groups"); g != nil {
			h.Groups = l.texts(g, "groups")
			if g.Kind == value.List {
				for _, n := range g.List {
					if n.Kind == value.String {
						l.name(n.Pos, "group", n.Str)
						groups = append(groups, n)
					}
				}
			}
		}
		if vs := x.Get("vars"); vs != nil {
			h.Vars = l.vars(vs)
		}
	}
}

func (l *loader) groupNames() []string {
	var names []string
	for _, h := range l.p.Hosts {
		for _, g := range h.Groups {
			if !slices.Contains(names, g) {
				names = append(names, g)
			}
		}
	}
	return names
}

func (l *loader) groups(v *value.Value) {
	if v.Kind != value.Map {
		l.errorf(v.Pos, "groups must be a map, not %s", v.Describe())
		return
	}
	names := l.groupNames()
	for _, e := range v.Map {
		if !slices.Contains(names, e.Key) {
			if s := value.Suggest(e.Key, names); s != "" {
				l.errorf(e.KeyPos, "no host is in group %q. Did you mean %q?", e.Key, s)
			} else {
				l.errorf(e.KeyPos, "no host is in group %q", e.Key)
			}
		}
		g := &Group{Name: e.Key}
		l.p.Groups = append(l.p.Groups, g)
		if l.fields(e.Value, "a group", "vars") {
			if vs := e.Value.Get("vars"); vs != nil {
				g.Vars = l.vars(vs)
			}
		}
	}
}

// vars reads a map of values, or a list of maps, into entries in order.
func (l *loader) vars(v *value.Value) []value.Entry {
	if out, ok := l.varLists[v]; ok {
		return out
	}
	out := l.varList(v)
	l.varLists[v] = out
	return out
}

func (l *loader) varList(v *value.Value) []value.Entry {
	maps := []*value.Value{v}
	if v.Kind == value.List {
		maps = v.List
	}
	var out []value.Entry
	for _, m := range maps {
		if m.Kind != value.Map && v.Kind == value.List {
			l.errorf(m.Pos, "an entry of vars must be a map, not %s", m.Describe())
			continue
		}
		if m.Kind != value.Map {
			l.errorf(m.Pos, "vars must be a map or a list of maps, not %s", m.Describe())
			continue
		}
		for _, e := range m.Map {
			if err := CheckName(e.Key); err != nil {
				l.errorf(e.KeyPos, "vars.%s: %v", e.Key, err)
				continue
			}
			if e.Value.Kind == value.Null {
				l.errorf(e.KeyPos, "vars.%s has no value. Give it a value, or remove it.", e.Key)
				continue
			}
			l.compile(e.Value, nil)
			out = append(out, e)
		}
	}
	return out
}

// name checks the name of a host, a group, or a stage.
func (l *loader) name(pos value.Pos, what, name string) {
	for _, r := range name {
		if r == ',' || unicode.IsSpace(r) || unicode.In(r, unicode.Cc, unicode.Cf) {
			l.errorf(pos, "%s name %q contains %s. Spaces, commas, and control characters are not allowed.", what, name, charName(r))
			return
		}
	}
}

// charName names a character for a message, so that a space or a
// control character can be seen.
func charName(r rune) string {
	switch r {
	case ' ':
		return "a space"
	case ',':
		return "a comma"
	}
	return strconv.Quote(string(r))
}

func (l *loader) projectName(pos value.Pos, name string) {
	if strings.HasPrefix(name, ".") {
		l.errorf(pos, `name %q cannot start with "."`, name)
		return
	}
	for _, r := range name {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("._-", r) {
			l.errorf(pos, `name %q contains %s. A project name can only contain letters, digits, ".", "_", and "-".`,
				name, charName(r))
			return
		}
	}
}

func CheckName(name string) error {
	ok := name != "" && (name[0] < '0' || name[0] > '9')
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			ok = false
		}
	}
	if !ok {
		return errors.New("a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit")
	}
	return nil
}

// Names splits a comma-separated list of names, such as "web, db1".
func Names(text string) ([]string, error) {
	names := strings.Split(text, ",")
	for i := range names {
		names[i] = strings.TrimSpace(names[i])
	}
	if slices.Contains(names, "") {
		return nil, fmt.Errorf("%q has an empty name", text)
	}
	return names, nil
}

// compile compiles the !expr and !tpl values in v, and collects the
// !secret values. It adds the reads to step, when it is not nil.
func (l *loader) compile(v *value.Value, step *Step) {
	var uses *eval.Uses
	var errs []error
	switch v.Kind {
	case value.List:
		for _, x := range v.List {
			l.compile(x, step)
		}
		return
	case value.Map:
		for _, e := range v.Map {
			l.compile(e.Value, step)
		}
		return
	case value.Secret:
		l.p.Secrets = append(l.p.Secrets, v)
		if !ageFile(v.Str) {
			l.errorf(v.Pos, "this !secret is not an encrypted value. Create one with winch secret encrypt.")
		}
		return
	case value.Expr:
		var e *eval.Expr
		e, errs = eval.Compile(v.Str)
		if e != nil {
			l.p.exprs[v] = e
			uses = &e.Uses
		}
	case value.Tpl:
		var t *eval.Template
		t, errs = eval.ParseTemplate(v.Str)
		if t != nil {
			l.p.tpls[v] = t
			uses = &t.Uses
		}
	default:
		return
	}
	for _, err := range errs {
		l.errs = append(l.errs, exprError(v, err))
	}
	if uses == nil {
		return
	}
	var rs []read
	for _, r := range uses.Vars {
		rs = append(rs, read{name: r.Name, pos: exprPos(v, r.Off)})
	}
	for _, r := range uses.HostVars {
		rs = append(rs, read{name: r.Name, pos: exprPos(v, r.Off), host: true})
	}
	if len(uses.Item) > 0 && !l.item {
		l.errorf(exprPos(v, uses.Item[0]), "%s", itemError)
	}
	l.p.reads[v] = rs
	l.use(uses, rs, step)
}

// use records the reads of an expression or a template.
func (l *loader) use(uses *eval.Uses, rs []read, step *Step) {
	for _, r := range rs {
		l.allReads[r.name] = true
		if l.recipe != nil && !r.host {
			l.recipe.reads[r.name] = true
		}
	}
	l.allVars = l.allVars || uses.AllHostVars
	l.facts, l.allHosts = l.facts || uses.Facts, l.allHosts || uses.Hosts
	l.p.PeerFacts = l.facts && l.allHosts
	if step != nil {
		step.reads = append(step.reads, rs...)
	}
}

// exprPos returns the position of an offset in a !expr or a !tpl.
func exprPos(v *value.Value, off int) value.Pos {
	pos := v.Pos
	if v.TextCol > 0 {
		pos.Col = v.TextCol + off
	}
	return pos
}

const itemError = "item is available only in the name and the module fields of a step with loop"

func exprError(v *value.Value, err error) error {
	if e, ok := errors.AsType[*eval.Error](err); ok {
		return &value.Error{Pos: exprPos(v, e.Off), Msg: e.Msg}
	}
	return err
}

func (l *loader) stage(v *value.Value) *Stage {
	if !l.fields(v, "a stage", "name", "steps", "parallelism", "healthcheck") {
		return nil
	}
	st := &Stage{}
	if n := v.Get("name"); n != nil {
		st.Name = l.text(n, "name")
		if n.Kind == value.String {
			l.name(n.Pos, "stage", st.Name)
			if strings.Trim(st.Name, "0123456789") == "" {
				l.errorf(n.Pos, "stage name %q cannot be a number", st.Name)
			}
		}
	}
	if s := v.Get("steps"); s != nil {
		st.Steps = l.steps(s)
	} else {
		l.errorf(v.Pos, "a stage needs steps")
	}
	if x := v.Get("parallelism"); x != nil {
		switch {
		case x.Kind != value.Int:
			l.errorf(x.Pos, "parallelism must be an integer, not %s", x.Describe())
		case x.Int < 1:
			l.errorf(x.Pos, "parallelism must be at least 1, not %d", x.Int)
		default:
			st.Parallelism = x.Int
		}
	}
	if x := v.Get("healthcheck"); x != nil && l.fields(x, "healthcheck", "command", "stable", "timeout") {
		hc := &Healthcheck{Timeout: 60 * time.Second, StableText: "0s", TimeoutText: "60s"}
		st.Healthcheck = hc
		if c := x.Get("command"); c != nil {
			hc.Command = c
			switch {
			case c.Kind != value.String && c.Kind != value.Tpl:
				l.errorf(c.Pos, "command must be a string or a !tpl, not %s", c.Describe())
			case c.Kind == value.String && c.Str == "":
				l.errorf(c.Pos, "command is empty")
			}
			l.compile(c, nil)
		} else {
			l.errorf(x.Pos, "a healthcheck needs command")
		}
		stableOK, timeoutOK := true, true
		s := x.Get("stable")
		if s != nil {
			hc.StableText = s.Str
			hc.Stable, stableOK = l.duration(s, "stable")
		}
		if t := x.Get("timeout"); t != nil {
			hc.TimeoutText = t.Str
			if hc.Timeout, timeoutOK = l.duration(t, "timeout"); timeoutOK && hc.Timeout == 0 {
				l.errorf(t.Pos, "timeout must be greater than 0, not %s", t.Str)
				timeoutOK = false
			}
		}
		if s != nil && stableOK && timeoutOK && hc.Stable >= hc.Timeout {
			l.errorf(s.Pos, "stable must be shorter than timeout (%[2]s), not %[1]s", s.Str, hc.TimeoutText)
		}
	}
	return st
}

// handlerList reads the handlers of a recipe or of the project.
func (l *loader) handlerList(v *value.Value) []*Handler {
	if v.Kind != value.Map {
		l.errorf(v.Pos, "handlers must be a map, not %s", v.Describe())
		return nil
	}
	var hs []*Handler
	for _, e := range v.Map {
		if CheckName(e.Key) != nil {
			l.errorf(e.KeyPos, "handler %s: a handler name can only contain lowercase letters, digits, and _, and cannot start with a digit", e.Key)
		}
		h := &Handler{Name: e.Key, Pos: e.KeyPos}
		hs = append(hs, h)
		if e.Value.Kind != value.List {
			l.errorf(e.Value.Pos, "handler %s must be a list of steps, not %s", e.Key, e.Value.Describe())
			continue
		}
		if len(e.Value.List) == 0 {
			l.errorf(e.Value.Pos, "handler %s must have at least one step", e.Key)
		}
		l.inHandler = true
		h.Steps = l.steps(e.Value)
		l.inHandler = false
	}
	return hs
}

func (l *loader) steps(v *value.Value) []*Step {
	if steps, ok := l.stepLists[v]; ok {
		return steps
	}
	steps := l.stepList(v)
	l.stepLists[v] = steps
	return steps
}

func (l *loader) stepList(v *value.Value) []*Step {
	if v.Kind != value.List {
		l.errorf(v.Pos, "steps must be a list, not %s", v.Describe())
		return nil
	}
	var steps []*Step
	for _, x := range v.List {
		if s := l.step(x); s != nil {
			steps = append(steps, s)
		}
	}
	return steps
}

var stepFields = []string{"name", "hosts", "when", "loop", "on_change", "vars"}

func (l *loader) step(v *value.Value) *Step {
	if v.Kind != value.Map {
		l.errorf(v.Pos, "a step must be a map, not %s", v.Describe())
		return nil
	}
	s := &Step{Pos: v.Pos}
	var kinds []string
	var kindEntry value.Entry
	for _, e := range v.Map {
		if slices.Contains(stepFields, e.Key) {
			continue
		}
		if e.Key == "recipe" || l.module(e.Key) != nil {
			kinds = append(kinds, e.Key)
			kindEntry = e
			continue
		}
		if slices.Contains(module.Names, e.Key) {
			l.errorf(e.KeyPos, "%s: not implemented", e.Key)
			return nil
		}
		keys := append(append([]string{"recipe"}, stepFields...), module.Names...)
		for _, m := range l.modules {
			if !slices.Contains(keys, m.Name) {
				keys = append(keys, m.Name)
			}
		}
		if s := value.Suggest(e.Key, keys); s != "" {
			l.errorf(e.KeyPos, "unknown key %s. Did you mean %s?", e.Key, s)
		} else {
			l.errorf(e.KeyPos, "unknown key %s. Run winch doc for a list of modules, and winch doc steps for "+
				"the other keys of a step.", e.Key)
		}
		return nil
	}
	switch len(kinds) {
	case 0:
		l.errorf(v.Pos, "the step has no module or recipe")
		return nil
	case 1:
	default:
		l.errorf(v.Pos, "a step can have only one module or recipe, not %s", strings.Join(kinds, " and "))
		return nil
	}

	if n := v.Get("name"); n != nil {
		s.Name = n
		if !n.Tagged() {
			l.text(n, "name")
		}
		l.item = v.Get("loop") != nil
		l.compile(n, s)
		l.item = false
	}
	if h := v.Get("hosts"); h != nil {
		l.stepHosts(s, h)
	}
	if w := v.Get("when"); w != nil {
		if w.Kind != value.Expr {
			l.errorf(w.Pos, "when must be an !expr, not %s", w.Describe())
		}
		s.When = w
		l.compile(w, s)
	}

	if l.inHandler {
		for _, e := range v.Map {
			switch e.Key {
			case "recipe":
				l.errorf(e.KeyPos, "recipe is not allowed in a handler")
				return nil
			case "on_change":
				l.errorf(e.KeyPos, "on_change is not allowed in a handler")
				return nil
			}
		}
	}
	if kindEntry.Key == "recipe" {
		for _, e := range v.Map {
			if e.Key == "loop" || e.Key == "on_change" {
				l.errorf(e.KeyPos, "%s is not allowed in a recipe step", e.Key)
			}
		}
		if vs := v.Get("vars"); vs != nil {
			s.Vars = l.vars(vs)
		}
		s.Recipe = l.recipeFile(kindEntry.Value)
		if s.Recipe != nil && !s.Recipe.unknown {
			for _, e := range s.Vars {
				l.unreadIn(e, s.Recipe.reads)
			}
		}
		return s
	}

	if e := slices.IndexFunc(v.Map, func(e value.Entry) bool { return e.Key == "vars" }); e >= 0 {
		l.errorf(v.Map[e].KeyPos, "vars is allowed only in a recipe step")
	}
	if x := v.Get("loop"); x != nil {
		if x.Kind != value.List && x.Kind != value.Expr {
			l.errorf(x.Pos, "loop must be a list or an !expr, not %s", x.Describe())
		}
		s.Loop = x
		l.compile(x, s)
	}
	if x := v.Get("on_change"); x != nil {
		l.onChange(s, x)
	}
	l.item = s.Loop != nil
	l.moduleFields(s, l.module(kindEntry.Key), kindEntry.Value)
	l.item = false
	return s
}

// readsOf returns the reads in the !expr and !tpl values in v.
func (p *Project) readsOf(v *value.Value) []read {
	rs := p.reads[v]
	for _, x := range v.List {
		rs = append(rs, p.readsOf(x)...)
	}
	for _, e := range v.Map {
		rs = append(rs, p.readsOf(e.Value)...)
	}
	return rs
}

func (l *loader) module(name string) *module.Module {
	for _, m := range l.modules {
		if m.Name == name {
			return m
		}
	}
	return nil
}

func (l *loader) stepHosts(s *Step, v *value.Value) {
	if v.Kind != value.String {
		l.errorf(v.Pos, "hosts must be a comma-separated list of names, such as web,db1, not %s", v.Describe())
		return
	}
	names, err := Names(v.Str)
	if err != nil {
		l.errorf(v.Pos, "hosts %v", err)
		return
	}
	hosts, err := l.p.Select(names)
	if err != nil {
		l.errorf(v.Pos, "hosts %v", err)
		return
	}
	s.Hosts = names
	s.hostSet = map[string]bool{}
	for _, h := range hosts {
		s.hostSet[h.Name] = true
	}
}

func (l *loader) onChange(s *Step, v *value.Value) {
	if v.Kind != value.String {
		l.errorf(v.Pos, "on_change must be the name of a handler, not %s", v.Describe())
		return
	}
	var names []string
	for _, hs := range [][]*Handler{l.handlers, l.p.Handlers} {
		for _, h := range hs {
			if h.Name == v.Str {
				s.OnChange = h
				return
			}
			names = append(names, h.Name)
		}
	}
	if sug := value.Suggest(v.Str, names); sug != "" {
		l.errorf(v.Pos, "unknown handler %q. Did you mean %q?", v.Str, sug)
	} else {
		l.errorf(v.Pos, "unknown handler %q", v.Str)
	}
}

// recipeFile reads the map of a recipe.
func (l *loader) recipeFile(v *value.Value) *Recipe {
	if r, ok := l.recipes[v]; ok {
		return r
	}
	if !l.fields(v, "a recipe", "vars", "steps", "handlers") {
		l.recipes[v] = nil
		return nil
	}
	r := &Recipe{Pos: v.Pos, reads: map[string]bool{}}
	l.recipes[v] = r
	oldRecipe, oldHandlers := l.recipe, l.handlers
	l.recipe, l.handlers = r, nil
	defer func() { l.recipe, l.handlers = oldRecipe, oldHandlers }()
	if x := v.Get("vars"); x != nil {
		r.Vars = l.vars(x)
	}
	if x := v.Get("handlers"); x != nil {
		r.Handlers = l.handlerList(x)
	}
	l.handlers = r.Handlers
	if x := v.Get("steps"); x != nil {
		r.Steps = l.steps(x)
	} else {
		l.errorf(v.Pos, "a recipe needs steps")
	}
	if !r.unknown {
		for _, e := range r.Vars {
			l.unreadIn(e, r.reads)
		}
	}
	return r
}

func (l *loader) moduleFields(s *Step, m *module.Module, v *value.Value) {
	if v.Kind == value.Null {
		v = &value.Value{Pos: v.Pos, Kind: value.Map}
	}
	s.Module = m
	s.Fields = map[string]*value.Value{}
	s.Files = map[string]string{}
	s.Templates = map[string]*eval.Template{}
	if v.Kind != value.Map {
		l.errorf(v.Pos, "%s must be a map of its fields, such as %s: {%s: ...}, not %s", m.Name, m.Name, m.Main, v.Describe())
		return
	}
	var names []string
	for _, f := range m.Fields {
		names = append(names, f.Name)
	}
	for _, e := range v.Map {
		f := m.Field(e.Key)
		if f == nil {
			l.errs = append(l.errs, value.Unknown(e.KeyPos, e.Key, names))
			continue
		}
		s.Fields[e.Key] = e.Value
		l.compile(e.Value, s)
		switch {
		case !e.Value.Tagged():
			l.fieldType(s, f, e.Value)
		case f.Type == module.Template:
			// The file is known only at plan, so its reads can name any
			// value that the step sees, and the facts of hosts.
			if l.recipe != nil {
				l.recipe.unknown = true
			}
			l.allVars = true
			l.facts, l.allHosts, l.p.PeerFacts = true, true, true
		}
	}
	for _, f := range m.Fields {
		if f.Required && s.Fields[f.Name] == nil {
			l.errorf(v.Pos, "a %s step needs %s", m.Name, f.Name)
		}
	}
	if m.Check != nil {
		l.errs = append(l.errs, m.Check(v)...)
	}
}

func (l *loader) fieldType(s *Step, f *module.Field, v *value.Value) {
	bad := func(x *value.Value) {
		l.errorf(x.Pos, "%s must be %s, not %s", f.Name, f.Type, x.Describe())
	}
	switch f.Type {
	case module.Duration:
		l.duration(v, f.Name)
	case module.Texts:
		switch v.Kind {
		case value.String:
		case value.List:
			for _, x := range v.List {
				if x.Kind != value.String && !x.Tagged() {
					bad(x)
				}
			}
		default:
			bad(v)
		}
	case module.File, module.Template:
		if v.Kind != value.String {
			bad(v)
			return
		}
		path := v.Pos.Join(v.Str)
		s.Files[f.Name] = path
		if f.Type == module.Template {
			l.templateFile(s, f.Name, v, path)
		}
	default:
		var x any
		switch v.Kind {
		case value.String:
			x = v.Str
		case value.Int:
			x = v.Int
		case value.Bool:
			x = v.Bool
		}
		switch {
		case f.Type == module.Command && x == "":
			l.errorf(v.Pos, "%s is empty", f.Name)
		case !f.Type.Fits(x):
			bad(v)
		}
	}
}

func (l *loader) templateFile(s *Step, field string, v *value.Value, path string) {
	t, ok := l.files[path]
	if !ok && !l.fileErrs[path] {
		data, err := os.ReadFile(path)
		if err != nil {
			if pe, ok := errors.AsType[*fs.PathError](err); ok {
				err = pe.Err
			}
			l.errorf(v.Pos, "open %s: %v", v.Str, err)
			l.fileErrs[path] = true
			return
		}
		var errs []error
		t, errs = eval.ParseTemplate(string(data))
		for _, err := range errs {
			l.errs = append(l.errs, l.filePosError(path, string(data), err))
		}
		if t == nil {
			l.fileErrs[path] = true
			return
		}
		l.files[path] = t
	}
	if t == nil {
		return
	}
	s.Templates[field] = t
	var rs []read
	for _, r := range t.Vars {
		rs = append(rs, read{name: r.Name, pos: l.filePos(path, t.Text(), r.Off)})
	}
	for _, r := range t.HostVars {
		rs = append(rs, read{name: r.Name, pos: l.filePos(path, t.Text(), r.Off), host: true})
	}
	if len(t.Item) > 0 && !l.item {
		l.errorf(l.filePos(path, t.Text(), t.Item[0]), "%s", itemError)
	}
	l.use(&t.Uses, rs, s)
}

func (l *loader) filePos(path, text string, off int) value.Pos {
	line, col := eval.Position(text, off)
	return value.Pos{File: value.Display(l.p.Dir, path), Path: path, Line: line, Col: col}
}

func (l *loader) filePosError(path, text string, err error) error {
	if e, ok := errors.AsType[*eval.Error](err); ok {
		return &value.Error{Pos: l.filePos(path, text, e.Off), Msg: e.Msg}
	}
	return fmt.Errorf("%s: %w", path, err)
}

// unreadIn adds a "nothing reads" error for e when its name is not in reads.
func (l *loader) unreadIn(e value.Entry, reads map[string]bool) {
	if !reads[e.Key] {
		l.unread = append(l.unread, &value.Error{Pos: e.KeyPos, Msg: nothingReads(e.Key, "vars."+e.Key, reads)})
	}
}

func nothingReads(name, what string, reads map[string]bool) string {
	names := slices.Sorted(maps.Keys(reads))
	if s := value.Suggest(name, names); s != "" {
		return fmt.Sprintf("%s is unused. Did you mean %s?", what, s)
	}
	return what + " is unused"
}

// unreadProject reports the values of the project, its groups and hosts, and
// --set that nothing reads. A read of a host's vars as a whole can read
// any of these values.
func (l *loader) unreadProject() {
	if l.allVars {
		return
	}
	entries := l.p.Vars
	for _, g := range l.p.Groups {
		entries = append(entries, g.Vars...)
	}
	for _, h := range l.p.Hosts {
		entries = append(entries, h.Vars...)
	}
	seen := map[*value.Value]bool{} // the entries of a vars file included twice
	for _, e := range entries {
		if !seen[e.Value] {
			seen[e.Value] = true
			l.unreadIn(e, l.allReads)
		}
	}
	for _, e := range l.p.sets {
		if !l.allReads[e.Key] {
			l.unread = append(l.unread, errors.New(nothingReads(e.Key, "--set vars."+e.Key, l.allReads)))
		}
	}
}

// Select returns the hosts that the names match, in the order of hosts.
// The error names the first name that matches nothing.
func (p *Project) Select(names []string) ([]*Host, error) {
	var out []*Host
	matched := map[string]bool{}
	for _, h := range p.Hosts {
		hit := false
		for _, n := range names {
			if n == h.Name || slices.Contains(h.Groups, n) {
				matched[n], hit = true, true
			}
		}
		if hit {
			out = append(out, h)
		}
	}
	for _, n := range names {
		if matched[n] {
			continue
		}
		var all []string
		for _, h := range p.Hosts {
			all = append(all, h.Name)
			all = append(all, h.Groups...)
		}
		if s := value.Suggest(n, all); s != "" {
			return nil, fmt.Errorf("%q matches no host or group. Did you mean %q?", n, s)
		}
		return nil, fmt.Errorf("%q matches no host or group", n)
	}
	return out, nil
}

// SelectStages returns the stages with the names, in project order.
func (p *Project) SelectStages(names []string) ([]*Stage, error) {
	var all []string
	for _, st := range p.Stages {
		if st.Name != "" {
			all = append(all, st.Name)
		}
	}
	for _, n := range names {
		if slices.Contains(all, n) {
			continue
		}
		switch s := value.Suggest(n, all); {
		case s != "":
			return nil, fmt.Errorf("%q matches no stage. Did you mean %q?", n, s)
		case p.Stages[0].Title == "":
			return nil, fmt.Errorf("%q matches no stage. The project has no stages.", n)
		case len(all) == 0:
			return nil, fmt.Errorf("%q matches no stage. No stage has a name.", n)
		default:
			return nil, fmt.Errorf("%q matches no stage. The stages are %s.", n, value.And(all))
		}
	}
	var out []*Stage
	for _, st := range p.Stages {
		if slices.Contains(names, st.Name) {
			out = append(out, st)
		}
	}
	return out, nil
}
