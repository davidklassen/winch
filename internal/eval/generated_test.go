package eval

import (
	"fmt"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
)

// genVars returns the variables for genExprs. With secrets false, the
// same values have no labels. No plain value contains a text of
// genSecrets, so such a text in the output is a leak.
func genVars(secrets bool) Env {
	label := func(l *Label) *Label {
		if !secrets {
			return nil
		}
		return l
	}
	dsn := &Label{Pieces: []Piece{{Text: "postgres://app:"}, {Text: "s3cret", Secret: true}, {Text: "@db/app"}}}
	vars := map[string]Value{
		"pw":    {v: "hunter2", L: label(SecretLabel())},
		"empty": {v: "", L: label(SecretLabel())},
		"dsn":   {v: "postgres://app:s3cret@db/app", L: label(dsn)},
		"plain": {v: "none"},
		"on":    {v: true},
		"off":   {v: false},
		"i":     {v: 1},
		"cfg":   {v: map[string]any{"user": "app", "pass": "s3cret"}, L: label(&Label{Keys: map[string]*Label{"pass": SecretLabel()}})},
		"list":  {v: []any{"postgres://app:s3cret@db/app", "none", "hunter2"}, L: label(&Label{Elems: []*Label{dsn, nil, SecretLabel()}})},
	}
	return Env{Vars: func(name string) (Value, error) {
		v, ok := vars[name]
		if !ok {
			return Value{}, fmt.Errorf("vars.%s has no value", name)
		}
		return v, nil
	}}
}

var genSecrets = []string{"hunter2", "s3cret"}

// genExprs returns expressions that pick, join, and move values with and
// without secrets.
func genExprs() []string {
	atoms := []string{`vars.pw`, `vars.dsn`, `vars.plain`, `"x"`, `vars.empty`, `vars.cfg.pass`, `vars.cfg.user`,
		`vars.list[0]`, `vars.list[vars.i]`, `vars.list[vars.i + 1]`, `last(vars.list)`, `first(vars.list)`}
	conds := []string{`vars.on`, `vars.off`, `vars.pw == "x"`, `vars.i > 0`, `len(vars.dsn) > 99`}
	var out []string
	two := func(a, b string) {
		out = append(out,
			a+` ?? `+b,
			`vars.cfg.nope ?? `+a,
			`[`+a+`, `+b+`][vars.i]`,
			`[`+a+`, `+b+`][vars.i - 1]`,
			`last([`+a+`, `+b+`])`,
			`first([`+a+`, `+b+`])`,
			a+` + `+b,
			`map([`+a+`, `+b+`], # + "!")[vars.i]`,
			`filter([`+a+`, `+b+`], # != "none")`,
			`filter([`+a+`, `+b+`], len(#) > 4)`,
			`reverse([`+a+`, `+b+`])`,
			`sort([`+a+`, `+b+`])`,
			`concat([`+a+`], [`+b+`])[0]`,
			`join([`+a+`, `+b+`], ",")`,
			`{"k": `+a+`, "j": `+b+`}[vars.on ? "j" : "k"]`,
			`{"k": `+a+`, "j": `+b+`}`,
			`[`+a+`, `+b+`]`,
			`let x = `+a+`; vars.off ? x : `+b,
			`upper(`+a+`) + lower(`+b+`)`,
		)
		for _, c := range conds {
			out = append(out, c+` ? `+a+` : `+b)
		}
	}
	for _, a := range atoms {
		for _, b := range atoms {
			two(a, b)
		}
	}
	// The same forms again, with results of the forms as operands.
	inner := []string{`(vars.off ? vars.dsn : "none")`, `(vars.on ? vars.dsn : "none")`, `[vars.dsn, "none"][vars.i]`,
		`(vars.cfg.nope ?? vars.pw)`, `last([vars.pw, vars.plain])`}
	for _, a := range inner {
		for _, b := range append(inner, `vars.plain`, `vars.pw`) {
			two(a, b)
		}
	}
	return out
}

// shows fails the test when shown, the text that winch would print,
// contains a secret.
func shows(t *testing.T, src, shown string) {
	t.Helper()
	for _, s := range genSecrets {
		if strings.Contains(shown, s) {
			t.Errorf("%s: the output shows %s: %s", src, s, shown)
		}
	}
}

// Secrets in output: labels never change a value. Each expression
// returns the same value when its variables have secret labels and
// when the same texts are plain, and its output shows no secret.
func TestSecretsDoNotChangeValue(t *testing.T) {
	for _, src := range genExprs() {
		x, errs := Compile(src)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", src, errs)
		}
		got, err := x.Eval(genVars(true))
		want, wantErr := x.Eval(genVars(false))
		if (err == nil) != (wantErr == nil) {
			t.Errorf("%s: error %v with secrets, %v without", src, err, wantErr)
			continue
		}
		if err != nil {
			shows(t, src, err.Error())
			continue
		}
		if !reflect.DeepEqual(got.Reveal(), want.Reveal()) {
			t.Errorf("%s: the value with secrets differs from the value without", src)
		}
		shows(t, src, got.String())
		if ps, ok := got.Pieces(); ok && join(ps) != got.Reveal() {
			t.Errorf("%s: the pieces are not the value", src)
		}
		if list, ok := got.Elems(); ok {
			for _, e := range list {
				shows(t, src, e.String())
			}
		}
	}
}

// Secrets in output: labels never change the text of a template. The
// text that goes to the host is the text that the template returns
// when all values are plain.
func TestSecretsDoNotChangeText(t *testing.T) {
	var texts []string
	for _, src := range genExprs() {
		texts = append(texts, `A={{ `+src+` }}`+"\n")
	}
	atoms := []string{`vars.pw`, `vars.dsn`, `vars.plain`, `vars.empty`, `vars.list[vars.i]`, `(vars.off ? vars.dsn : "none")`}
	conds := []string{`vars.on`, `vars.off`, `vars.pw == "x"`, `vars.pw != "x"`}
	for _, a := range atoms {
		for _, b := range atoms {
			for _, c := range conds {
				texts = append(texts, `A={{ if `+c+` }}{{ `+a+` }}{{ else }}{{ `+b+` }}{{ end }};`)
			}
			texts = append(texts,
				`{{ for x in [`+a+`, `+b+`] }}A={{ x }};{{ end }}`,
				`{{ for k, x in {"a": `+a+`, "b": `+b+`} }}{{ k }}={{ x }};{{ end }}`,
				`{{ for x in vars.list }}{{ if x != `+a+` }}{{ x }}{{ else }}{{ `+b+` }}{{ end }};{{ end }}`,
			)
		}
	}
	for _, text := range texts {
		tp, errs := ParseTemplate(text)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", text, errs)
		}
		got, err := tp.Exec(genVars(true))
		want, wantErr := tp.Exec(genVars(false))
		if (err == nil) != (wantErr == nil) {
			t.Errorf("%s: error %v with secrets, %v without", text, err, wantErr)
			continue
		}
		if err != nil {
			shows(t, text, err.Error())
			continue
		}
		if got.Reveal() != want.Reveal() {
			t.Errorf("%s: the text with secrets is %q, without %q", text, got.Reveal(), want.Reveal())
		}
		shows(t, text, got.String())
		if ps, _ := got.Pieces(); join(ps) != got.Reveal() {
			t.Errorf("%s: the pieces are not the text", text)
		}
	}
}

// genWorld returns the variables with one of two sets of secret texts.
// The plain values are the same in both.
func genWorld(other bool) Env {
	pw, pass := "hunter2", "s3cret"
	if other {
		pw, pass = "tr0ub4dor&3", "0ther-pass,x"
	}
	dsn := &Label{Pieces: []Piece{{Text: "postgres://app:"}, {Text: pass, Secret: true}, {Text: "@db/app"}}}
	vars := map[string]Value{
		"pw":    {v: pw, L: SecretLabel()},
		"dsn":   {v: "postgres://app:" + pass + "@db/app", L: dsn},
		"plain": {v: "none"},
		"on":    {v: true},
		"off":   {v: false},
		"i":     {v: 1},
		"cfg":   {v: map[string]any{"user": "app", "pass": pass}, L: &Label{Keys: map[string]*Label{"pass": SecretLabel()}}},
		"list":  {v: []any{"postgres://app:" + pass + "@db/app", "none", pw}, L: &Label{Elems: []*Label{dsn, nil, SecretLabel()}}},
	}
	return Env{Vars: func(name string) (Value, error) {
		v, ok := vars[name]
		if !ok {
			return Value{}, fmt.Errorf("vars.%s has no value", name)
		}
		return v, nil
	}}
}

// gen makes expressions of every kind of value from a fixed seed.
type gen struct {
	r   *rand.Rand
	ptr int // the number of enclosing predicates; inside one, # is text
}

func (g *gen) pick(forms ...func() string) string { return forms[g.r.IntN(len(forms))]() }

func (g *gen) atom(atoms ...string) string {
	if g.ptr > 0 && g.r.IntN(3) == 0 {
		return "#"
	}
	return atoms[g.r.IntN(len(atoms))]
}

// pred returns a predicate over a text.
func (g *gen) pred(kind func(int) string, d int) string {
	g.ptr++
	defer func() { g.ptr-- }()
	return kind(d)
}

func (g *gen) text(d int) string {
	if d <= 0 {
		return g.atom(`vars.pw`, `vars.dsn`, `vars.plain`, `"x"`, `"a"`, `"k"`, `"a,b"`, `vars.cfg.pass`, `vars.cfg.user`, `vars.list[0]`, `vars.list[vars.i]`, `vars.list[2]`)
	}
	d--
	return g.pick(
		func() string { return g.text(0) },
		func() string { return "(" + g.text(d) + " + " + g.text(d) + ")" },
		func() string { return "upper(" + g.text(d) + ")" },
		func() string { return "trim(" + g.text(d) + ")" },
		func() string { return "(" + g.truth(d) + " ? " + g.text(d) + " : " + g.text(d) + ")" },
		func() string { return "(" + g.text(d) + " ?? " + g.text(d) + ")" },
		func() string { return g.list(d) + "[" + g.number(d) + "]" },
		func() string { return "first(" + g.list(d) + ")" },
		func() string { return "last(" + g.list(d) + ")" },
		func() string { return g.table(d) + ".k" },
		func() string { return g.table(d) + `["a"]` },
		func() string { return g.table(d) + "[" + g.text(d) + "]" },
		func() string { return "join(" + g.list(d) + `, ",")` },
		func() string { return "string(" + g.number(d) + ")" },
		func() string { return "string(" + g.truth(d) + ")" },
		func() string { return "toJSON(" + g.table(d) + ")" },
		func() string { return "toJSON(" + g.list(d) + ")" },
		func() string { return "(let x = " + g.text(d) + "; x + " + g.text(d) + ")" },
		func() string { return "(let x = " + g.list(d) + "; x[0] + " + g.text(d) + ")" },
		func() string { return "reduce(" + g.list(d) + `, #acc + #, "")` },
		func() string { return "reduce(" + g.list(d) + `, #acc + ` + g.text(d) + `, "")` },
		func() string { return "reduce(" + g.list(d) + `, # + "!")` },
		func() string { return "find(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "findLast(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "(" + g.text(d) + " | lower())" },
		func() string { return "toBase64(" + g.text(d) + ")" },
		func() string { return "replace(" + g.text(d) + `, "a", ` + g.text(d) + ")" },
		func() string { return "keys(" + g.table(d) + ")[0]" },
		func() string { return "values(" + g.table(d) + ")[0]" },
		func() string { return "toPairs(" + g.table(d) + ")[0][" + g.number(0) + "]" },
		func() string { return "type(" + g.text(d) + ")" },
	)
}

func (g *gen) list(d int) string {
	if d <= 0 {
		return g.pick(func() string { return "vars.list" }, func() string { return "[" + g.text(0) + ", " + g.text(0) + "]" })
	}
	d--
	return g.pick(
		func() string { return "[" + g.text(d) + ", " + g.text(d) + "]" },
		func() string { return "map(" + g.list(d) + ", " + g.pred(g.text, d) + ")" },
		func() string { return "filter(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "reverse(" + g.list(d) + ")" },
		func() string { return "sort(" + g.list(d) + ")" },
		func() string { return "sortBy(" + g.list(d) + ", " + g.pred(g.text, d) + ")" },
		func() string { return "concat(" + g.list(d) + ", " + g.list(d) + ")" },
		func() string { return "keys(" + g.table(d) + ")" },
		func() string { return "values(" + g.table(d) + ")" },
		func() string { return "split(" + g.text(d) + `, ",")` },
		func() string { return g.list(d) + "[" + g.number(d) + ":]" },
		func() string { return "take(" + g.list(d) + ", " + g.number(d) + ")" },
		func() string { return "uniq(" + g.list(d) + ")" },
		func() string { return "flatten([" + g.list(d) + ", " + g.list(d) + "])" },
		func() string { return "(" + g.truth(d) + " ? " + g.list(d) + " : " + g.list(d) + ")" },
		func() string { return "(let x = " + g.text(d) + "; [x, " + g.text(d) + "])" },
		func() string { return "reduce(" + g.list(d) + ", #acc + [#], [])" },
	)
}

func (g *gen) table(d int) string {
	if d <= 0 {
		return g.pick(func() string { return "vars.cfg" }, func() string { return `{"k": ` + g.text(0) + `, "a": ` + g.text(0) + `}` })
	}
	d--
	return g.pick(
		func() string { return `{"k": ` + g.text(d) + `, "a": ` + g.text(d) + `}` },
		func() string { return `{"a": ` + g.text(d) + `, "a": ` + g.text(d) + `, "k": "x"}` },
		func() string { return `{"k": "x", "a": ` + g.text(d) + `, (` + g.text(d) + `): ` + g.text(d) + `}` },
		func() string { return `{(` + g.text(d) + `): ` + g.text(d) + `, "a": ` + g.text(d) + `, "k": "y"}` },
		func() string { return `fromPairs([["k", ` + g.text(d) + `], ["a", ` + g.text(d) + `]])` },
		func() string { return `fromPairs([[` + g.text(d) + `, ` + g.text(d) + `], ["a", "x"]])` },
		func() string { return "(" + g.truth(d) + " ? " + g.table(d) + " : " + g.table(d) + ")" },
		func() string { return "groupBy(" + g.list(d) + ", " + g.pred(g.text, d) + ")" },
	)
}

func (g *gen) truth(d int) string {
	if d <= 0 {
		return g.pick(func() string { return "vars.on" }, func() string { return "vars.off" },
			func() string { return g.text(0) + ` == "none"` }, func() string { return "len(" + g.text(0) + ") > 6" })
	}
	d--
	return g.pick(
		func() string { return "(" + g.text(d) + " == " + g.text(d) + ")" },
		func() string { return "(" + g.text(d) + " in " + g.list(d) + ")" },
		func() string { return "(" + g.text(d) + " in " + g.table(d) + ")" },
		func() string { return "(" + g.text(d) + ` contains "e")` },
		func() string { return "(" + g.text(d) + " startsWith " + g.text(d) + ")" },
		func() string { return "all(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "any(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "(not " + g.truth(d) + ")" },
		func() string { return "(" + g.truth(d) + " and " + g.truth(d) + ")" },
		func() string { return "(" + g.truth(d) + " or " + g.truth(d) + ")" },
		func() string { return "(" + g.number(d) + " > 0)" },
	)
}

func (g *gen) number(d int) string {
	if d <= 0 {
		return g.pick(func() string { return "vars.i" }, func() string { return "0" })
	}
	d--
	return g.pick(
		func() string { return "len(" + g.text(d) + ")" },
		func() string { return "len(" + g.list(d) + ")" },
		func() string { return "count(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "findIndex(" + g.list(d) + ", " + g.pred(g.truth, d) + ")" },
		func() string { return "(" + g.truth(d) + " ? 0 : 1)" },
		func() string { return "(" + g.number(d) + " + " + g.number(d) + ")" },
	)
}

// Secrets in output: every part of a result that depends on a secret
// is labeled. Each generated expression runs with two sets of secret
// texts. Its output must be the same for both, so nothing in the
// output comes from a secret.
func TestShownHoldsNoSecret(t *testing.T) {
	g := &gen{r: rand.New(rand.NewPCG(1, 2))}
	kinds := []func(int) string{g.text, g.list, g.table, g.truth, g.number}
	ran := 0
	for i := range 20000 {
		src := kinds[i%len(kinds)](1 + i%3)
		for _, text := range []string{src, "A={{ " + src + " }};{{ if " + g.truth(1) + " }}{{ " + g.text(1) + " }}{{ end }}{{ for x in " + g.list(1) + " }}{{ x }},{{ end }}"} {
			var a, b Value
			var errA, errB error
			if text == src {
				x, errs := Compile(src)
				if len(errs) > 0 {
					continue
				}
				a, errA = x.Eval(genWorld(false))
				b, errB = x.Eval(genWorld(true))
			} else {
				tp, errs := ParseTemplate(text)
				if len(errs) > 0 {
					continue
				}
				a, errA = tp.Exec(genWorld(false))
				b, errB = tp.Exec(genWorld(true))
			}
			switch {
			case errA != nil && errB != nil:
				if errA.Error() != errB.Error() {
					t.Errorf("%s: the error shows a secret: %v, %v", text, errA, errB)
				}
			case errA == nil && errB == nil:
				ran++
				if a.String() != b.String() {
					t.Errorf("%s: the output shows a secret:\n%s\n%s", text, a.String(), b.String())
				}
			}
		}
		if t.Failed() {
			return
		}
	}
	if ran < 10000 {
		t.Errorf("only %d expressions ran", ran)
	}
}
