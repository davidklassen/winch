package eval

import (
	"fmt"
	"slices"
	"strings"

	"github.com/expr-lang/expr/ast"

	template "github.com/davidklassen/expr-template"

	"github.com/davidklassen/winch/internal/value"
)

var hostFields = []string{"name", "address", "groups", "vars", "facts"}

var factNames = []string{"os.id", "os.version", "os.codename", "os.arch", "reboot_required",
	"ssh.ed25519", "ssh.ecdsa", "ssh.rsa", "net.ipv4", "net.ipv6"}

// analysis finds what an expression reads, and which of its reads are errors.
type analysis struct {
	uses *Uses
	errs []error
	off  int // the offset of the expression in a template
}

// scope records which names stand for a host.
type scope struct {
	hostNames []string // loop variables of {{ for }} actions that range over hosts
	hostPtr   bool     // # in the current predicate is a host
}

func (a *analysis) errorf(n ast.Node, msg string) {
	a.errs = append(a.errs, &Error{Off: a.off + n.Location().From, Msg: msg})
}

func (a *analysis) nodes(nodes []template.Node, hostNames []string) {
	for _, n := range nodes {
		switch n := n.(type) {
		case *template.ActionNode:
			a.expr(n.Expr, hostNames)
		case *template.IfNode:
			a.expr(n.Cond, hostNames)
			a.nodes(n.Body, hostNames)
			a.nodes(n.ElseBody, hostNames)
		case *template.ForNode:
			a.expr(n.Collection, hostNames)
			body := hostNames
			if hostList(n.Collection.Program.Node()) {
				body = append(slices.Clone(hostNames), n.Elem)
			}
			a.nodes(n.Body, body)
		}
	}
}

func (a *analysis) expr(e *template.Expr, hostNames []string) {
	a.off = e.Location().From
	a.walk(e.Program.Node(), &scope{hostNames: hostNames})
}

func (a *analysis) walk(n ast.Node, s *scope) {
	if s == nil {
		s = &scope{}
	}
	switch n := n.(type) {
	case *ast.IdentifierNode:
		switch n.Value {
		case "vars":
			a.errorf(n, "vars can be read only by name, such as vars.port")
		case "host":
			a.uses.Host = true
		case "hosts":
			a.uses.Hosts = true
		case "item":
			a.uses.Item = append(a.uses.Item, a.off+n.Location().From)
		}
		return
	case *ast.MemberNode:
		// A key that is computed can be "facts".
		if _, ok := n.Property.(*ast.IntegerNode); !ok {
			_, ok := n.Property.(*ast.StringNode)
			a.uses.Facts = a.uses.Facts || !ok
		}
		var props []string
		var base ast.Node = n
		for {
			m, ok := base.(*ast.MemberNode)
			if !ok {
				break
			}
			p, ok := m.Property.(*ast.StringNode)
			if !ok {
				break
			}
			props = append([]string{p.Value}, props...)
			base = m.Node
		}
		if len(props) == 0 {
			break
		}
		a.uses.Facts = a.uses.Facts || slices.Contains(props, "facts")
		if id, ok := base.(*ast.IdentifierNode); ok && id.Value == "vars" {
			a.uses.Vars = append(a.uses.Vars, Read{Name: props[0], Off: a.off + base.Location().From})
			return
		}
		if isHost(base, s) {
			if !slices.Contains(hostFields, props[0]) {
				if f := value.Suggest(props[0], hostFields); f != "" {
					a.errorf(base, "unknown field "+props[0]+" of host; did you mean "+f+"?")
				} else {
					a.errorf(base, "unknown field "+props[0]+" of host; the fields are name, address, groups, vars, and facts")
				}
			}
			if props[0] == "vars" {
				a.uses.AnyHostVars = true
			}
			switch {
			case props[0] == "vars" && len(props) > 1:
				a.uses.HostVars = append(a.uses.HostVars, Read{Name: props[1], Off: a.off + base.Location().From})
			case props[0] == "vars":
				a.uses.AllHostVars = true
			case props[0] == "facts":
				a.fact(base, props[1:])
			}
		}
		a.walk(base, s)
		return
	case *ast.CallNode:
		if id, ok := n.Callee.(*ast.IdentifierNode); ok && (id.Value == "quote" || id.Value == "pgquote" || id.Value == "mysqlquote") &&
			len(n.Arguments) == 1 {
			if what, typ := literal(n.Arguments[0]); what != "" && typ != "text" {
				a.errorf(id, id.Value+" needs text, not "+what)
			}
		}
	case *ast.BinaryNode:
		switch n.Operator {
		case "==", "!=", "<", "<=", ">", ">=":
			a.compareFact(n.Left, n.Right, s)
			a.compareFact(n.Right, n.Left, s)
		}
	case *ast.BuiltinNode:
		if len(n.Arguments) == 2 {
			if p, ok := n.Arguments[1].(*ast.PredicateNode); ok {
				a.walk(n.Arguments[0], s)
				a.walk(p.Node, &scope{hostNames: s.hostNames, hostPtr: hostList(n.Arguments[0])})
				return
			}
		}
	}
	for _, c := range children(n) {
		a.walk(c, s)
	}
}

// compareFact checks that a fact is compared with a literal of its type.
func (a *analysis) compareFact(f, lit ast.Node, s *scope) {
	var props []string
	base := f
	for {
		m, ok := base.(*ast.MemberNode)
		if !ok {
			break
		}
		p, ok := m.Property.(*ast.StringNode)
		if !ok {
			return
		}
		props = append([]string{p.Value}, props...)
		base = m.Node
	}
	if len(props) < 2 || props[0] != "facts" || !isHost(base, s) {
		return
	}
	fact := strings.Join(props[1:], ".")
	if !slices.Contains(factNames, fact) {
		return
	}
	typ := "text"
	if fact == "reboot_required" {
		typ = "true or false"
	}
	if what, litType := literal(lit); what != "" && litType != typ {
		a.errorf(base, "the fact "+fact+" is "+typ+", so it cannot be compared with "+what)
	}
}

// literal describes a literal of text, a number, or true or false, and
// gives its type. It gives "" for any other node.
func literal(n ast.Node) (what, typ string) {
	switch l := n.(type) {
	case *ast.IntegerNode:
		return fmt.Sprintf("the number %d", l.Value), "number"
	case *ast.FloatNode:
		return fmt.Sprintf("the number %v", l.Value), "number"
	case *ast.StringNode:
		return fmt.Sprintf("the text %q", l.Value), "text"
	case *ast.BoolNode:
		return fmt.Sprint(l.Value), "true or false"
	}
	return "", ""
}

// fact checks the names after .facts. A name after a fact, such as os.id.x,
// fails at run time with expr's own error.
func (a *analysis) fact(n ast.Node, names []string) {
	for i := range names {
		fact := strings.Join(names[:i+1], ".")
		if slices.Contains(factNames, fact) {
			return
		}
		if !slices.ContainsFunc(factNames, func(f string) bool { return strings.HasPrefix(f, fact+".") }) {
			if s := value.Suggest(fact, factNames); s != "" {
				a.errorf(n, "unknown fact "+fact+"; did you mean "+s+"?")
			} else {
				a.errorf(n, "unknown fact "+fact+"; the facts are "+value.And(factNames))
			}
			return
		}
	}
}

// isHost reports whether n is a host: host, an element of hosts, or a
// variable or # that iterates over hosts.
func isHost(n ast.Node, s *scope) bool {
	switch n := n.(type) {
	case *ast.IdentifierNode:
		return n.Value == "host" || slices.Contains(s.hostNames, n.Value)
	case *ast.PointerNode:
		return n.Name == "" && s.hostPtr
	case *ast.ChainNode:
		return isHost(n.Node, s)
	case *ast.MemberNode:
		_, named := n.Property.(*ast.StringNode)
		return !named && hostList(n.Node)
	case *ast.BuiltinNode:
		switch n.Name {
		case "first", "last", "find", "findLast":
			return len(n.Arguments) > 0 && hostList(n.Arguments[0])
		}
	}
	return false
}

// hostList reports whether n is a list of hosts: hosts, a slice of it,
// or a builtin such as filter that returns elements of it.
func hostList(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.IdentifierNode:
		return n.Value == "hosts"
	case *ast.ChainNode:
		return hostList(n.Node)
	case *ast.SliceNode:
		return hostList(n.Node)
	case *ast.BuiltinNode:
		switch n.Name {
		case "filter", "sortBy", "take", "reverse", "uniq", "sort":
			return len(n.Arguments) > 0 && hostList(n.Arguments[0])
		}
	}
	return false
}

func children(n ast.Node) []ast.Node {
	var c []ast.Node
	switch n := n.(type) {
	case *ast.UnaryNode:
		c = []ast.Node{n.Node}
	case *ast.BinaryNode:
		c = []ast.Node{n.Left, n.Right}
	case *ast.ChainNode:
		c = []ast.Node{n.Node}
	case *ast.MemberNode:
		c = []ast.Node{n.Node, n.Property}
	case *ast.SliceNode:
		c = []ast.Node{n.Node, n.From, n.To}
	case *ast.CallNode:
		c = append([]ast.Node{n.Callee}, n.Arguments...)
	case *ast.BuiltinNode:
		c = n.Arguments
	case *ast.PredicateNode:
		c = []ast.Node{n.Node}
	case *ast.VariableDeclaratorNode:
		c = []ast.Node{n.Value, n.Expr}
	case *ast.SequenceNode:
		c = n.Nodes
	case *ast.ConditionalNode:
		c = []ast.Node{n.Cond, n.Exp1, n.Exp2}
	case *ast.ArrayNode:
		c = n.Nodes
	case *ast.MapNode:
		c = n.Pairs
	case *ast.PairNode:
		c = []ast.Node{n.Key, n.Value}
	}
	return slices.DeleteFunc(slices.Clone(c), func(n ast.Node) bool { return n == nil })
}

// labeler computes the label of an expression's result from the labels of the
// names it reads. A result that is computed from a secret is secret as a whole.
// A result that only selects parts of a value, such as vars.cfg.user or
// filter(vars.list, ...), keeps the labels of those parts.
type labeler struct {
	names map[string]*Label
	ptr   []*Label
}

func (lb *labeler) label(n ast.Node) *Label {
	switch n := n.(type) {
	case nil, *ast.NilNode, *ast.IntegerNode, *ast.FloatNode, *ast.BoolNode, *ast.StringNode,
		*ast.BytesNode, *ast.ConstantNode:
		return nil
	case *ast.IdentifierNode:
		return lb.names[n.Value]
	case *ast.PointerNode:
		if n.Name == "" && len(lb.ptr) > 0 {
			return lb.ptr[len(lb.ptr)-1]
		}
		return nil
	case *ast.ChainNode:
		return lb.label(n.Node)
	case *ast.MemberNode:
		base := lb.label(n.Node)
		switch p := n.Property.(type) {
		case *ast.StringNode:
			return base.key(p.Value)
		case *ast.IntegerNode:
			if p.Value >= 0 {
				return base.index(p.Value)
			}
		}
		if lb.label(n.Property).HasSecret() {
			return SecretLabel()
		}
		return base.elem()
	case *ast.SliceNode:
		if lb.label(n.From).HasSecret() || lb.label(n.To).HasSecret() {
			return SecretLabel()
		}
		return each(lb.label(n.Node))
	case *ast.ConditionalNode:
		if lb.label(n.Cond).HasSecret() {
			return SecretLabel()
		}
		return union(lb.label(n.Exp1), lb.label(n.Exp2))
	case *ast.VariableDeclaratorNode:
		old, had := lb.names[n.Name]
		lb.names[n.Name] = lb.label(n.Value)
		l := lb.label(n.Expr)
		if had {
			lb.names[n.Name] = old
		} else {
			delete(lb.names, n.Name)
		}
		return l
	case *ast.SequenceNode:
		var l *Label
		for _, x := range n.Nodes {
			l = lb.label(x)
		}
		return l
	case *ast.ArrayNode:
		l := &Label{}
		for _, x := range n.Nodes {
			l.Elems = append(l.Elems, lb.label(x))
		}
		return Clean(l)
	case *ast.MapNode:
		l := &Label{Keys: map[string]*Label{}}
		for _, p := range n.Pairs {
			pair := p.(*ast.PairNode)
			if lb.label(pair.Key).HasSecret() {
				return SecretLabel()
			}
			if k, ok := pair.Key.(*ast.StringNode); ok {
				// A map can have one key twice.
				l.Keys[k.Value] = union(l.Keys[k.Value], lb.label(pair.Value))
			} else {
				l.Each = union(l.Each, lb.label(pair.Value))
			}
		}
		// A computed key can equal one of the literal keys.
		for k := range l.Keys {
			l.Keys[k] = union(l.Keys[k], l.Each)
		}
		return Clean(l)
	case *ast.BinaryNode:
		if n.Operator == "??" {
			return union(lb.label(n.Left), lb.label(n.Right))
		}
	case *ast.BuiltinNode:
		return lb.builtin(n)
	case *ast.CallNode:
		if l, ok := lb.mapFunc(n); ok {
			return l
		}
	}
	for _, c := range children(n) {
		if lb.label(c).HasSecret() {
			return SecretLabel()
		}
	}
	return nil
}

// readsSecret reports whether n reads a value that has a secret part. A
// path such as vars.cfg.user counts by the value it reads, not by vars.
func (lb *labeler) readsSecret(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.IdentifierNode:
		return lb.names[n.Value].HasSecret()
	case *ast.MemberNode:
		if lb.label(n).HasSecret() {
			return true
		}
		var base ast.Node = n
		for m, ok := n, true; ok; m, ok = base.(*ast.MemberNode) {
			if lb.readsSecret(m.Property) {
				return true
			}
			base = m.Node
		}
		_, root := base.(*ast.IdentifierNode)
		return !root && lb.readsSecret(base)
	}
	return slices.ContainsFunc(children(n), lb.readsSecret)
}

func (lb *labeler) builtin(n *ast.BuiltinNode) *Label {
	if len(n.Arguments) == 0 {
		return nil
	}
	coll := lb.label(n.Arguments[0])
	if coll != nil && (coll.Secret || coll.Pieces != nil) {
		return SecretLabel()
	}
	if len(n.Arguments) == 2 {
		if p, ok := n.Arguments[1].(*ast.PredicateNode); ok {
			lb.ptr = append(lb.ptr, coll.elem())
			pl := lb.label(p.Node)
			lb.ptr = lb.ptr[:len(lb.ptr)-1]
			switch n.Name {
			case "filter", "find", "findLast":
				if pl.HasSecret() {
					return SecretLabel()
				}
				if n.Name == "filter" {
					return each(coll)
				}
				return coll.elem()
			case "map":
				return Clean(&Label{Each: pl})
			case "all", "any", "none", "one", "count", "findIndex", "findLastIndex":
				return pl.whole()
			}
			return union(coll.elem(), pl).whole()
		}
	}
	switch n.Name {
	case "first", "last":
		if len(n.Arguments) == 1 {
			return coll.elem()
		}
	}
	for _, a := range n.Arguments {
		if lb.label(a).HasSecret() {
			return SecretLabel()
		}
	}
	return nil
}

// mapFunc returns the label of keys, values, or toPairs of a map. The keys
// of a map are secret only when the whole map is.
func (lb *labeler) mapFunc(n *ast.CallNode) (*Label, bool) {
	id, ok := n.Callee.(*ast.IdentifierNode)
	if !ok || len(n.Arguments) != 1 {
		return nil, false
	}
	m := lb.label(n.Arguments[0])
	if m != nil && (m.Secret || m.Pieces != nil) {
		return m.whole(), true
	}
	var v *Label
	if m != nil {
		v = m.Each
		for _, l := range m.Keys {
			v = union(v, l)
		}
	}
	switch id.Value {
	case "keys":
		return nil, true
	case "values":
		return Clean(&Label{Each: v}), true
	case "toPairs":
		return Clean(&Label{Each: Clean(&Label{Elems: []*Label{nil, v}})}), true
	}
	return nil, false
}

// each returns the label of a list whose elements come from l, such as
// a slice or a filter of it.
func each(l *Label) *Label {
	if l == nil || l.Secret || l.Pieces != nil {
		return l.whole()
	}
	return Clean(&Label{Each: l.elem()})
}

// Clean returns nil for a label with no secret part.
func Clean(l *Label) *Label {
	if !l.HasSecret() {
		return nil
	}
	return l
}
