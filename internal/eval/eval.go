// Package eval compiles and runs the expressions and templates of a project,
// and marks the secret parts of each result.
package eval

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/expr-lang/expr"
	"github.com/expr-lang/expr/file"
	"github.com/expr-lang/expr/types"
	"github.com/expr-lang/expr/vm"

	template "github.com/davidklassen/expr-template"
)

// Error is an error at an offset in runes in the text of an expression
// or a template.
type Error struct {
	Off int
	Msg string
}

func (e *Error) Error() string {
	return e.Msg
}

// Env is what an expression sees.
type Env struct {
	Vars func(name string) (Value, error)
	// Host and Hosts give the vars of the hosts only when withVars is true.
	Host  func(withVars bool) (Value, error)
	Hosts func(withVars bool) (Value, error)
	Item  *Value // nil outside a loop
}

var options = []expr.Option{
	expr.Env(types.Map{
		"vars":  types.TypeOf(map[string]any{}),
		"host":  types.TypeOf(map[string]any{}),
		"hosts": types.TypeOf([]any{}),
		"item":  types.Any,
	}),
	expr.Optimize(false),
	expr.DisableBuiltin("now"),
	expr.DisableBuiltin("$env"),
	expr.Function("keys", func(args ...any) (any, error) {
		m, err := mapArg("keys", args[0])
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(m))
		for _, k := range slices.Sorted(maps.Keys(m)) {
			out = append(out, k)
		}
		return out, nil
	}),
	expr.Function("values", func(args ...any) (any, error) {
		m, err := mapArg("values", args[0])
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(m))
		for _, k := range slices.Sorted(maps.Keys(m)) {
			out = append(out, m[k])
		}
		return out, nil
	}),
	expr.Function("toPairs", func(args ...any) (any, error) {
		m, err := mapArg("toPairs", args[0])
		if err != nil {
			return nil, err
		}
		out := make([]any, 0, len(m))
		for _, k := range slices.Sorted(maps.Keys(m)) {
			out = append(out, []any{k, m[k]})
		}
		return out, nil
	}),
	expr.Function("quote", func(args ...any) (any, error) {
		s, ok := args[0].(string)
		if !ok {
			return nil, &Error{Msg: fmt.Sprintf("quote expects a string, not %s", describe(args[0]))}
		}
		return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'", nil
	}),
	expr.Function("pgquote", func(args ...any) (any, error) {
		s, ok := args[0].(string)
		if !ok {
			return nil, &Error{Msg: fmt.Sprintf("pgquote expects a string, not %s", describe(args[0]))}
		}
		return "E'" + strings.NewReplacer("'", "''", `\`, `\\`).Replace(s) + "'", nil
	}),
	expr.Function("mysqlquote", func(args ...any) (any, error) {
		s, ok := args[0].(string)
		if !ok {
			return nil, &Error{Msg: fmt.Sprintf("mysqlquote expects a string, not %s", describe(args[0]))}
		}
		return "'" + strings.NewReplacer("'", "''", `\`, `\\`).Replace(s) + "'", nil
	}),
	expr.Function("json", func(args ...any) (any, error) {
		var b strings.Builder
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(args[0]); err != nil {
			return nil, fmt.Errorf("json: %w", err)
		}
		return strings.TrimSuffix(b.String(), "\n"), nil
	}),
}

func mapArg(name string, v any) (map[string]any, error) {
	m, ok := v.(map[string]any)
	if !ok {
		return nil, &Error{Msg: fmt.Sprintf("%s expects a map, not %s", name, describe(v))}
	}
	return m, nil
}

// Expr is a compiled !expr.
type Expr struct {
	prog *vm.Program
	Uses
}

// Uses is what an expression or a template reads.
type Uses struct {
	Vars        []Read // reads of vars.<name>
	HostVars    []Read // reads of .vars.<name> of host or hosts
	AnyHostVars bool   // reads the vars of host or hosts, by name or not
	AllHostVars bool   // reads the vars of host or hosts, not by name
	Host        bool   // reads host
	Hosts       bool   // reads hosts
	Facts       bool   // reads facts
	Item        []int  // the offsets of the reads of item
}

// Read is a read of vars.<name> at an offset in runes.
type Read struct {
	Name string
	Off  int
}

// Compile compiles an expression and checks what it reads.
func Compile(src string) (*Expr, []error) {
	prog, err := expr.Compile(src, options...)
	if err != nil {
		return nil, []error{exprError(err, 0)}
	}
	e := &Expr{prog: prog}
	a := &analysis{uses: &e.Uses}
	a.walk(prog.Node(), nil)
	return e, a.errs
}

const SecretError = "the error is hidden because the expression references a secret"

// hide returns err as an *Error. When the expression or template reads
// a secret, the message can contain the secret or reveal which branch
// ran, so hide replaces it with SecretError.
func hide(err error, secret bool) error {
	e, ok := errors.AsType[*Error](err)
	if !ok {
		e = &Error{Msg: err.Error()}
	}
	if secret {
		return &Error{Off: e.Off, Msg: SecretError}
	}
	return e
}

// exprError converts an error of expr into an *Error. off is the offset
// of the expression in its text. The message is expr's, with its position
// and its lines of the expression. An error that one of winch's functions
// returned keeps its own message.
func exprError(err error, off int) *Error {
	fe, ok := errors.AsType[*file.Error](err)
	if !ok {
		return &Error{Off: off, Msg: err.Error()}
	}
	if own, ok := errors.AsType[*Error](fe.Prev); ok {
		return &Error{Off: off + fe.From, Msg: own.Msg}
	}
	return &Error{Off: off + fe.From, Msg: fe.Error()}
}

// Template is a compiled !tpl or template file.
type Template struct {
	t    *template.Template
	text string
	Uses
}

// ParseTemplate compiles a template and checks what it reads. The offset of
// an error counts from the start of text.
func ParseTemplate(text string) (*Template, []error) {
	t, err := template.New("template", options...).Parse(text)
	if err != nil {
		if te, ok := errors.AsType[*template.Error](err); ok {
			return nil, []error{&Error{Off: offset(text, te.Line, te.Column), Msg: te.Error()}}
		}
		return nil, []error{err}
	}
	tp := &Template{t: t, text: text}
	a := &analysis{uses: &tp.Uses}
	a.nodes(t.Nodes(), nil)
	return tp, a.errs
}

// offset returns the offset in runes of a line and column, from 1.
func offset(text string, line, col int) int {
	off := 0
	for i, l := range strings.SplitAfter(text, "\n") {
		if i == line-1 {
			return off + col - 1
		}
		off += len([]rune(l))
	}
	return off
}

// Position returns the line and column, from 1, of an offset in runes.
func Position(text string, off int) (line, col int) {
	line, col = 1, 1
	for i, r := range []rune(text) {
		if i == off {
			break
		}
		col++
		if r == '\n' {
			line, col = line+1, 1
		}
	}
	return line, col
}

// env returns the names that a program sees, and their labels.
func (u *Uses) env(e Env) (map[string]any, map[string]*Label, error) {
	vars := map[string]any{}
	varsLabel := &Label{Keys: map[string]*Label{}}
	for _, r := range u.Vars {
		v, err := e.Vars(r.Name)
		if err != nil {
			return nil, nil, err
		}
		vars[r.Name] = v.v
		varsLabel.Keys[r.Name] = v.L
	}
	env := map[string]any{"vars": vars, "host": map[string]any{}, "hosts": []any{}, "item": nil}
	labels := map[string]*Label{"vars": varsLabel}
	if u.Host {
		host, err := e.Host(u.AnyHostVars)
		if err != nil {
			return nil, nil, err
		}
		env["host"], labels["host"] = host.v, host.L
	}
	if u.Hosts {
		hosts, err := e.Hosts(u.AnyHostVars)
		if err != nil {
			return nil, nil, err
		}
		env["hosts"], labels["hosts"] = hosts.v, hosts.L
	}
	if e.Item != nil {
		env["item"], labels["item"] = e.Item.v, e.Item.L
	}
	return env, labels, nil
}

func (x *Expr) Eval(e Env) (Value, error) {
	env, labels, err := x.env(e)
	if err != nil {
		return Value{}, err
	}
	l := (&labeler{names: labels}).label(x.prog.Node())
	v, err := expr.Run(x.prog, env)
	if err != nil {
		err = exprError(err, 0)
	} else {
		v, err = normalize(v)
	}
	if err != nil {
		return Value{}, hide(err, (&labeler{names: labels}).readsSecret(x.prog.Node()))
	}
	return Value{v: v, L: l}, nil
}

func (t *Template) Exec(e Env) (Value, error) {
	env, labels, err := t.env(e)
	if err != nil {
		return Value{}, err
	}
	var pieces []Piece
	if err := t.exec(&pieces, t.t.Nodes(), env, labels); err != nil {
		return Value{}, hide(err, t.readsSecret(t.t.Nodes(), &labeler{names: labels}))
	}
	v := Value{v: join(pieces)}
	if slices.ContainsFunc(pieces, func(p Piece) bool { return p.Secret }) {
		v.L = &Label{Pieces: pieces}
	}
	return v, nil
}

// readsSecret reports whether any expression of the nodes reads a value
// that has a secret part.
func (t *Template) readsSecret(nodes []template.Node, lb *labeler) bool {
	for _, n := range nodes {
		switch n := n.(type) {
		case *template.ActionNode:
			if lb.readsSecret(n.Expr.Program.Node()) {
				return true
			}
		case *template.IfNode:
			if lb.readsSecret(n.Cond.Program.Node()) || t.readsSecret(n.Body, lb) || t.readsSecret(n.ElseBody, lb) {
				return true
			}
		case *template.ForNode:
			if lb.readsSecret(n.Collection.Program.Node()) || t.readsSecret(n.Body, lb) {
				return true
			}
		}
	}
	return false
}

func (t *Template) exec(out *[]Piece, nodes []template.Node, env map[string]any, labels map[string]*Label) error {
	for _, n := range nodes {
		switch n := n.(type) {
		case *template.TextNode:
			*out = append(*out, Piece{Text: n.Text})
		case *template.ActionNode:
			l := (&labeler{names: labels}).label(n.Expr.Program.Node())
			v, err := expr.Run(n.Expr.Program, env)
			if err != nil {
				return exprError(err, n.Expr.Location().From)
			}
			sprint(out, v, l)
		case *template.IfNode:
			l := (&labeler{names: labels}).label(n.Cond.Program.Node())
			v, err := expr.Run(n.Cond.Program, env)
			if err != nil {
				return exprError(err, n.Cond.Location().From)
			}
			cond, ok := v.(bool)
			if !ok {
				return &Error{Off: n.Cond.Location().From,
					Msg: fmt.Sprintf("if expects true or false, not %s", Describe(Value{v: v, L: l}))}
			}
			body := n.ElseBody
			if cond {
				body = n.Body
			}
			if err := t.block(out, body, env, labels, l.HasSecret()); err != nil {
				return err
			}
		case *template.ForNode:
			if err := t.loop(out, n, env, labels); err != nil {
				return err
			}
		}
	}
	return nil
}

// sprint appends v as fmt.Sprint prints it. Each secret part of v becomes
// a separate secret piece.
func sprint(out *[]Piece, v any, l *Label) {
	switch {
	case !l.HasSecret():
		*out = append(*out, Piece{Text: fmt.Sprint(v)})
		return
	case l.Secret || l.Pieces != nil:
		*out = append(*out, l.pieces(fmt.Sprint(v))...)
		return
	}
	switch x := v.(type) {
	case []any:
		*out = append(*out, Piece{Text: "["})
		for i, e := range x {
			if i > 0 {
				*out = append(*out, Piece{Text: " "})
			}
			sprint(out, e, l.index(i))
		}
		*out = append(*out, Piece{Text: "]"})
	case map[string]any:
		*out = append(*out, Piece{Text: "map["})
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if i > 0 {
				*out = append(*out, Piece{Text: " "})
			}
			*out = append(*out, Piece{Text: k + ":"})
			sprint(out, x[k], l.key(k))
		}
		*out = append(*out, Piece{Text: "]"})
	default:
		*out = append(*out, Piece{Text: fmt.Sprint(v), Secret: true})
	}
}

// block runs nodes. When secret, their whole output is one secret piece.
func (t *Template) block(out *[]Piece, nodes []template.Node, env map[string]any, labels map[string]*Label, secret bool) error {
	var body []Piece
	if err := t.exec(&body, nodes, env, labels); err != nil {
		return err
	}
	appendBody(out, body, secret)
	return nil
}

func appendBody(out *[]Piece, body []Piece, secret bool) {
	if secret {
		body = []Piece{{Text: join(body), Secret: true}}
	}
	*out = append(*out, body...)
}

func join(pieces []Piece) string {
	var b strings.Builder
	for _, p := range pieces {
		b.WriteString(p.Text)
	}
	return b.String()
}

func (t *Template) loop(out *[]Piece, n *template.ForNode, env map[string]any, labels map[string]*Label) error {
	at := n.Collection.Location().From
	l := (&labeler{names: labels}).label(n.Collection.Program.Node())
	v, err := expr.Run(n.Collection.Program, env)
	if err != nil {
		return exprError(err, at)
	}
	var body []Piece
	loopEnv, loopLabels := maps.Clone(env), maps.Clone(labels)
	run := func(k any, kl *Label, x any, xl *Label) error {
		if n.Key != "" {
			loopEnv[n.Key], loopLabels[n.Key] = k, kl
		}
		loopEnv[n.Elem], loopLabels[n.Elem] = x, xl
		return t.exec(&body, n.Body, loopEnv, loopLabels)
	}
	switch c := v.(type) {
	case []any:
		for i, x := range c {
			if err := run(i, nil, x, l.index(i)); err != nil {
				return err
			}
		}
	case map[string]any:
		for _, k := range slices.Sorted(maps.Keys(c)) {
			if err := run(k, nil, c[k], l.key(k)); err != nil {
				return err
			}
		}
	default:
		rv := reflect.ValueOf(v)
		if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
			return &Error{Off: at, Msg: fmt.Sprintf("for expects a list or a map, not %s", Describe(Value{v: v, L: l}))}
		}
		for i := range rv.Len() {
			if err := run(i, nil, rv.Index(i).Interface(), l.elem()); err != nil {
				return err
			}
		}
	}
	appendBody(out, body, l != nil && (l.Secret || l.Pieces != nil))
	return nil
}

// describe names a value for a message, such as 3.
func describe(v any) string {
	switch v := v.(type) {
	case nil:
		return "nil"
	case string:
		return fmt.Sprintf("%q", v)
	case int, int64, float64:
		return fmt.Sprint(v)
	case bool:
		return fmt.Sprint(v)
	}
	switch reflect.ValueOf(v).Kind() {
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Map:
		return "a map"
	}
	return fmt.Sprintf("%v", v)
}

// Describe names a value for a message. A value with a secret part is
// "a secret value".
func Describe(v Value) string {
	if v.L.HasSecret() {
		return "a secret value"
	}
	return describe(v.v)
}

// normalize turns the result of expr into the types of Value.
func normalize(v any) (any, error) {
	switch x := v.(type) {
	case nil, bool, int, float64, string:
		return v, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			n, err := normalize(e)
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			n, err := normalize(e)
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return int(rv.Int()), nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return int(rv.Uint()), nil
	case reflect.Float32:
		return rv.Float(), nil
	case reflect.Slice, reflect.Array:
		out := make([]any, rv.Len())
		for i := range rv.Len() {
			n, err := normalize(rv.Index(i).Interface())
			if err != nil {
				return nil, err
			}
			out[i] = n
		}
		return out, nil
	case reflect.Map:
		out := map[string]any{}
		for it := rv.MapRange(); it.Next(); {
			k, ok := it.Key().Interface().(string)
			if !ok {
				return nil, fmt.Errorf("a map key must be a string, not %s", describe(it.Key().Interface()))
			}
			n, err := normalize(it.Value().Interface())
			if err != nil {
				return nil, err
			}
			out[k] = n
		}
		return out, nil
	}
	return nil, errors.New("the result must be a string, a number, true or false, null, a list, or a map")
}

func (t *Template) Text() string {
	return t.text
}
