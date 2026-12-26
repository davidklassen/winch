package eval

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// testEnv has the plain variables port and users, the secret variable
// password, and the variable cfg with a secret part.
func testEnv() Env {
	vars := map[string]Value{
		"port":     {v: 8080},
		"name":     {v: "app"},
		"password": {v: "hunter2", L: SecretLabel()},
		"canary":   {v: canary, L: SecretLabel()},
		"pin":      {v: "4711", L: SecretLabel()},
		"users":    {v: []any{"alice", "bob"}},
		"cfg": {v: map[string]any{"user": "app", "pass": "s3cret"},
			L: &Label{Keys: map[string]*Label{"pass": SecretLabel()}}},
		"url": {v: "postgres://app:s3cret@db", L: &Label{Pieces: []Piece{
			{Text: "postgres://app:"}, {Text: "s3cret", Secret: true}, {Text: "@db"}}}},
	}
	host := func(name string, groups ...any) map[string]any {
		return map[string]any{"name": name, "address": name, "groups": groups,
			"vars":  map[string]any{"db_password": "pw-" + name},
			"facts": map[string]any{"os": map[string]any{"id": "debian", "version": "13"}}}
	}
	hostLabel := &Label{Keys: map[string]*Label{"vars": {Keys: map[string]*Label{"db_password": SecretLabel()}}}}
	return Env{
		Vars: func(name string) (Value, error) {
			v, ok := vars[name]
			if !ok {
				return Value{}, fmt.Errorf("vars.%s has no value", name)
			}
			return v, nil
		},
		Host: func(bool) (Value, error) {
			return Value{v: host("web1", "web"), L: hostLabel}, nil
		},
		Hosts: func(bool) (Value, error) {
			return Value{v: []any{host("web1", "web"), host("db1", "db"), host("web2", "web")},
				L: &Label{Each: hostLabel}}, nil
		},
	}
}

// Templates and expressions; Secrets in output: each secret part of a
// value shows as (secret).
func TestExpr(t *testing.T) {
	tests := []struct {
		src  string
		want string
	}{
		{`vars.port + 1`, "8081"},
		{`vars.name`, "app"},
		{`vars.password`, "(secret)"},
		{`upper(vars.password)`, "(secret)"},
		{`len(vars.password) > 20`, "(secret)"},
		{`vars.password == "hunter2"`, "(secret)"},
		{`vars.password != "" ? "a" : "b"`, "(secret)"},
		{`vars.port > 0 ? vars.name : "b"`, "app"},
		{`[vars.name, vars.password]`, "[app, (secret)]"},
		{`{"u": vars.name, "p": vars.password}`, "{p: (secret), u: app}"},
		{`{(vars.password): 1}`, "(secret)"},
		{`vars.cfg`, "{pass: (secret), user: app}"},
		{`vars.cfg.user`, "app"},
		{`vars.cfg.pass`, "(secret)"},
		{`vars.cfg["us" + "er"]`, "(secret)"},
		{`values(vars.cfg)`, "[(secret), (secret)]"},
		{`vars.url`, "postgres://app:(secret)@db"},
		{`vars.url[0:4]`, "(secret)"},
		{`vars.users[0]`, "alice"},
		{`let p = vars.password; p + "x"`, "(secret)"},
		{`quote("it's")`, `'it'\''s'`},
		{`pgquote("it's")`, `E'it''s'`},
		{`mysqlquote("it's")`, `'it''s'`},
		{`json({"a": [1, "x"]})`, `{"a":[1,"x"]}`},
		{`json(vars.cfg)`, "(secret)"},
		{`host.name`, "web1"},
		{`host.facts.os.version == "13"`, "true"},
		{`map(filter(hosts, "web" in .groups && .name != host.name), .name)`, "[web2]"},
		{`filter(hosts, .name == "db1")`, "[{address: db1, facts: {os: {id: debian, version: 13}}, groups: [db], name: db1, vars: {db_password: (secret)}}]"},
		{`map(hosts, .vars.db_password)`, "[(secret), (secret), (secret)]"},
		{`filter(hosts, .vars.db_password == "x")`, "(secret)"},
		{`count(hosts, "web" in .groups)`, "2"},
		{`first(hosts).name`, "web1"},
		{`vars.cfg.missing ?? "default"`, "default"},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			e, errs := Compile(tt.src)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			v, err := e.Eval(testEnv())
			if err != nil {
				t.Fatal(err)
			}
			if got := v.String(); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

// Secrets in output: the real value goes to the host.
func TestExprRealValue(t *testing.T) {
	e, _ := Compile(`[vars.name, upper(vars.password)]`)
	v, err := e.Eval(testEnv())
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(v.v) != "[app HUNTER2]" {
		t.Errorf("got %v", v.v)
	}
}

func TestTemplate(t *testing.T) {
	tests := []struct {
		text string
		want string
		real string
	}{
		{"port {{ vars.port }}", "port 8080", "port 8080"},
		{"pass={{ vars.password }};", "pass=(secret);", "pass=hunter2;"},
		{"{{ vars.url }}/x", "postgres://app:(secret)@db/x", "postgres://app:s3cret@db/x"},
		{"{{ if vars.password == \"x\" }}yes{{ else }}no{{ end }}!", "(secret)!", "no!"},
		{"{{ if vars.port == 8080 }}yes{{ end }}", "yes", "yes"},
		{"{{ for u in vars.users }}{{ u }},{{ end }}", "alice,bob,", "alice,bob,"},
		{"{{ for k, v in vars.cfg }}{{ k }}={{ v }} {{ end }}", "pass=(secret) user=app ", "pass=s3cret user=app "},
		{"{{ for h in filter(hosts, \"web\" in .groups) }}{{ h.name }} {{ end }}", "web1 web2 ", "web1 web2 "},
		{"{{ quote(vars.password) }}", "(secret)", "'hunter2'"},
		{"{{ 1.5 }} {{ true }}", "1.5 true", "1.5 true"},
		{"port={{ vars.cfg.prot }}", "port=<nil>", "port=<nil>"},
		{"peers={{ vars.users }}", "peers=[alice bob]", "peers=[alice bob]"},
		{"{{ [vars.password, 1] }}", "[(secret) 1]", "[hunter2 1]"},
		{"{{ vars.cfg }}", "map[pass:(secret) user:app]", "map[pass:s3cret user:app]"},
		{"{{ [vars.url, [vars.cfg]] }}", "[postgres://app:(secret)@db [map[pass:(secret) user:app]]]",
			"[postgres://app:s3cret@db [map[pass:s3cret user:app]]]"},
		{"{{ {(vars.password): 1} }}", "(secret)", "map[hunter2:1]"},
	}
	for _, tt := range tests {
		t.Run(tt.text, func(t *testing.T) {
			tp, errs := ParseTemplate(tt.text)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			v, err := tp.Exec(testEnv())
			if err != nil {
				t.Fatal(err)
			}
			if got := v.String(); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
			if v.v != tt.real {
				t.Errorf("real value %q, want %q", v.v, tt.real)
			}
		})
	}
}

func TestTemplateErrors(t *testing.T) {
	tests := []struct {
		text string
		want string
		off  int
	}{
		{"{{ if vars.port }}x{{ end }}", "if needs true or false, not the number 8080", 6},
		{"{{ for x in vars.port }}{{ end }}", "for needs a list or a map, not the number 8080", 12},
	}
	for _, tt := range tests {
		tp, errs := ParseTemplate(tt.text)
		if len(errs) > 0 {
			t.Fatal(errs)
		}
		_, err := tp.Exec(testEnv())
		e, ok := errors.AsType[*Error](err)
		if !ok || e.Msg != tt.want || e.Off != tt.off {
			t.Errorf("%s: got %#v, want %q at %d", tt.text, err, tt.want, tt.off)
		}
	}
}

// Templates and expressions: keys, values, and toPairs are sorted by key;
// json does not escape HTML.
func TestFunctions(t *testing.T) {
	tests := []struct {
		src  string
		want string
	}{
		{`join(keys({"b": 1, "a": 2, "c": 3, "d": 4, "e": 5}), ",")`, "a,b,c,d,e"},
		{`join(values({"b": "1", "a": "2", "c": "3", "d": "4", "e": "5"}), ",")`, "2,1,3,4,5"},
		{`toPairs({"b": 1, "a": 2, "c": 3, "d": 4, "e": 5})`, "[[a, 2], [b, 1], [c, 3], [d, 4], [e, 5]]"},
		{`keys(vars.cfg)`, "[pass, user]"},
		{`json("<a&b>")`, `"<a&b>"`},
		{`pgquote("a'b\\c")`, `E'a''b\\c'`},
		{`mysqlquote("a'b\\c")`, `'a''b\\c'`},
		{`mysqlquote("\\' OR 1=1 --")`, `'\\'' OR 1=1 --'`},
	}
	for _, tt := range tests {
		x, errs := Compile(tt.src)
		if len(errs) > 0 {
			t.Fatalf("%s: %v", tt.src, errs)
		}
		for range 20 {
			v, err := x.Eval(testEnv())
			if err != nil {
				t.Fatalf("%s: %v", tt.src, err)
			}
			if got := v.String(); got != tt.want {
				t.Fatalf("%s: got %s, want %s", tt.src, got, tt.want)
			}
		}
	}
}

// messages.md rule 9: a result of another type, such as a date, is an
// error that names no Go type.
func TestResultType(t *testing.T) {
	x, errs := Compile(`date("2024-01-02")`)
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	_, err := x.Eval(testEnv())
	want := "the result is not text, a number, true or false, null, a list, or a map"
	if err == nil || err.Error() != want {
		t.Errorf("got %v", err)
	}
}

// messages.md rule 6: an unknown name has "did you mean".
func TestUnknownName(t *testing.T) {
	_, errs := Compile(`var.x`)
	if len(errs) != 1 || errs[0].Error() != "unknown name var; did you mean vars?" {
		t.Errorf("got %v", errs)
	}
	_, errs = Compile(`foo + 1`)
	if len(errs) != 1 || errs[0].Error() != "unknown name foo; the names are vars, host, hosts, and item" {
		t.Errorf("got %v", errs)
	}
	_, errs = Compile(`sqlquote("x")`)
	if len(errs) != 1 || !strings.HasPrefix(errs[0].Error(), "unknown name sqlquote") {
		t.Errorf("got %v", errs)
	}
	_, errs = ParseTemplate(`x {{ hots.name }}`)
	if len(errs) != 1 || errs[0].Error() != "unknown name hots; did you mean hosts?" {
		t.Errorf("got %v", errs)
	}
}

const canary = "CANARY-7f3a"

// Secrets in output: the error path of each construct. When an expression or
// a template reads a secret, any error it gives is the same fixed text.
func TestSecretErrorPaths(t *testing.T) {
	tests := []string{
		`vars.canary.x`,
		`vars.canary?.x`,
		`vars.canary[0:2] * 2`,
		`int(vars.canary)`,
		`vars.canary + 1`,
		`-vars.canary`,
		`vars.canary[100]`,
		`vars.canary[int(vars.canary):]`,
		`nil ?? int(vars.canary)`,
		`vars.canary == "x" ? 1 : int("a")`,
		`let x = vars.canary; int(x)`,
		`[int(vars.canary)]`,
		`{"a": int(vars.canary)}`,
		`{(vars.canary): int("a")}`,
		`filter([1], int(vars.canary) == #)`,
		`map([1], int(vars.canary))`,
		`all([1], int(vars.canary) > 0)`,
		`first([int(vars.canary)])`,
		`len([int(vars.canary)])`,
		`sortBy([1], int(vars.canary))`,
		`groupBy([float(vars.pin)], #)`,
		`keys(vars.canary)`,
		`values(vars.canary)`,
		`toPairs(vars.canary)`,
		`quote(vars.cfg)`,
		`int(host.vars.db_password)`,
		`map(hosts, int(.vars.db_password))`,
		"{{ int(vars.canary) }}",
		"{{ if vars.canary }}x{{ end }}",
		"{{ for x in vars.canary }}{{ end }}",
		"{{ if vars.canary == \"x\" }}{{ else }}{{ int(\"a\") }}{{ end }}",
		"{{ for k, v in vars.cfg }}{{ int(\"a\") }}{{ end }}",
		"{{ for a in [\"C\", \"D\"] }}{{ if vars.canary[0:1] == a }}{{ int(a) }}{{ end }}{{ end }}",
		"{{ vars.canary }}{{ int(\"a\") }}",
		"{{ for c in vars.url }}x{{ end }}",
	}
	for _, src := range tests {
		var err error
		if strings.Contains(src, "{{") {
			tp, errs := ParseTemplate(src)
			if len(errs) > 0 {
				t.Fatalf("%s: %v", src, errs)
			}
			_, err = tp.Exec(testEnv())
		} else {
			x, errs := Compile(src)
			if len(errs) > 0 {
				t.Fatalf("%s: %v", src, errs)
			}
			_, err = x.Eval(testEnv())
		}
		e, ok := errors.AsType[*Error](err)
		if !ok || e.Msg != SecretError || strings.Contains(err.Error(), canary) || strings.Contains(err.Error(), "4711") {
			t.Errorf("%s: got %v", src, err)
		}
	}
}

// Secrets in output: an error shows no secret value.
func TestSecretErrors(t *testing.T) {
	tests := []struct {
		src  string
		tpl  bool
		want string
	}{
		{`int(vars.password)`, false, SecretError},
		{`duration(vars.password)`, false, SecretError},
		{`vars.users[int(vars.password)]`, false, SecretError},
		{"{{ int(vars.password) }}", true, SecretError},
		{`[int(vars.password), 1][1]`, false, SecretError},
		{`{"a": int(vars.password), "b": 1}.b`, false, SecretError},
		{`let x = int(vars.password); 1`, false, SecretError},
		{"{{ [int(vars.password), 1][1] }}", true, SecretError},
		{`[int(vars.url), 1][1]`, false, SecretError},
		{"{{ for x in [vars.password] }}{{ [int(x), 1][1] }}{{ end }}", true, SecretError},
		{`false ? 1 : [int(vars.password), 1][1]`, false, SecretError},
		{`len(filter([1], int(vars.password) == #))`, false, SecretError},
		{`[int(vars.cfg.pass), 1][1]`, false, SecretError},
		{`let c = vars.cfg; [int(c.pass), 1][1]`, false, SecretError},
		{`[int(host.vars.db_password), 1][1]`, false, SecretError},
		{`len(map(hosts, int(.vars.db_password)))`, false, SecretError},
		{`{"a": 1}[vars.password] + int(vars.password)`, false, SecretError},
		{`[vars.users[int(vars.password)], 1][1]`, false, SecretError},
		{"{{ if [int(vars.password), true][1] }}x{{ end }}", true, SecretError},
		{"{{ for x in [int(vars.password), 1][1:] }}{{ x }}{{ end }}", true, SecretError},
		{"{{ for k, v in vars.cfg }}{{ [int(v), 1][1] }}{{ end }}", true, SecretError},
		{`[int(vars.cfg.user), 1][1]`, false, "cannot make a number from app\n  [int(vars.cfg.user), 1][1]\n   ^"},
		{`[int(host.name), 1][1]`, false, "cannot make a number from web1\n  [int(host.name), 1][1]\n   ^"},
		{"{{ if vars.password }}x{{ end }}", true, SecretError},
		{"{{ for x in vars.password }}{{ end }}", true, SecretError},
		{`quote(vars.users)`, false, "quote needs text, not a list"},
	}
	for _, tt := range tests {
		var err error
		if tt.tpl {
			tp, errs := ParseTemplate(tt.src)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			_, err = tp.Exec(testEnv())
		} else {
			x, errs := Compile(tt.src)
			if len(errs) > 0 {
				t.Fatal(errs)
			}
			_, err = x.Eval(testEnv())
		}
		if err == nil || err.Error() != tt.want {
			t.Errorf("%s: got %v, want %q", tt.src, err, tt.want)
		}
	}
}

// Templates and expressions: what an expression reads, and the reads that
// are load errors.
func TestUses(t *testing.T) {
	tests := []struct {
		src      string
		vars     []string
		hostVars []string
		hosts    bool
		facts    bool
		errs     []string
	}{
		{src: `vars.a + vars.b_2`, vars: []string{"a@0", "b_2@9"}},
		{src: `vars.users[item].name`, facts: true, vars: []string{"users@0"}},
		{src: `vars[item]`, facts: true, errs: []string{"0: vars can be read only by name, such as vars.port"}},
		{src: `keys(vars)`, errs: []string{"5: vars can be read only by name, such as vars.port"}},
		{src: `host.vars.x`, hostVars: []string{"x"}},
		{src: `host.facts.os.id`, facts: true},
		{src: `host.facts.os`, facts: true},
		{src: `host.facts.os.versoin`, facts: true, errs: []string{"0: unknown fact os.versoin; did you mean os.version?"}},
		{src: `host.facts.kernel`, facts: true, errs: []string{"0: unknown fact kernel; the facts are os.id, os.version, os.codename, os.arch, reboot_required, ssh.ed25519, ssh.ecdsa, ssh.rsa, net.ipv4, and net.ipv6"}},
		{src: `filter(hosts, .facts.os.id == "debian")`, hosts: true, facts: true},
		{src: `map(hosts, .facts.net.ipv5)`, hosts: true, facts: true,
			errs: []string{"11: unknown fact net.ipv5; did you mean net.ipv4?"}},
		{src: `hosts[0].facts.reboot_required`, hosts: true, facts: true},
		{src: `map(hosts, .vars.role)`, hosts: true, hostVars: []string{"role"}},
		{src: `map(hosts, .name)`, hosts: true},
		{src: `vars.cfg.facts.foo`, vars: []string{"cfg@0"}, facts: true},
		// Facts: an unknown field of host, and a fact compared with a
		// value of another type.
		{src: `quote(1)`, errs: []string{"0: quote needs text, not the number 1"}},
		{src: `pgquote(true)`, errs: []string{"0: pgquote needs text, not true"}},
		{src: `mysqlquote(1.5)`, errs: []string{"0: mysqlquote needs text, not the number 1.5"}},
		{src: `host.nam`, errs: []string{"0: unknown field nam of host; did you mean name?"}},
		{src: `map(hosts, .addrss)`, hosts: true,
			errs: []string{"11: unknown field addrss of host; did you mean address?"}},
		{src: `host.facts.os.version == 13`, facts: true,
			errs: []string{"0: the fact os.version is text, so it cannot be compared with the number 13"}},
		{src: `13 < host.facts.os.version`, facts: true,
			errs: []string{"5: the fact os.version is text, so it cannot be compared with the number 13"}},
		{src: `host.facts.reboot_required == "yes"`, facts: true,
			errs: []string{"0: the fact reboot_required is true or false, so it cannot be compared with the text \"yes\""}},
		{src: `host.facts.os.version == "13"`, facts: true},
	}
	for _, tt := range tests {
		t.Run(tt.src, func(t *testing.T) {
			e, errs := Compile(tt.src)
			var got []string
			for _, err := range errs {
				e, _ := errors.AsType[*Error](err)
				got = append(got, fmt.Sprintf("%d: %s", e.Off, e.Msg))
			}
			if strings.Join(got, "\n") != strings.Join(tt.errs, "\n") {
				t.Fatalf("errors %q, want %q", got, tt.errs)
			}
			if e == nil {
				return
			}
			var vars []string
			for _, r := range e.Vars {
				vars = append(vars, fmt.Sprintf("%s@%d", r.Name, r.Off))
			}
			var hostVars []string
			for _, r := range e.HostVars {
				hostVars = append(hostVars, r.Name)
			}
			if !slices.Equal(vars, tt.vars) || !slices.Equal(hostVars, tt.hostVars) ||
				e.Hosts != tt.hosts || e.Facts != tt.facts {
				t.Errorf("got %v %v %v %v", vars, hostVars, e.Hosts, e.Facts)
			}
		})
	}
}

// Templates and expressions: expr's now() and $env are not available.
func TestCompileErrors(t *testing.T) {
	for _, src := range []string{`now()`, `$env`, `foo + 1`} {
		if _, errs := Compile(src); len(errs) == 0 {
			t.Errorf("%s: no error", src)
		}
	}
}

func TestTemplateUses(t *testing.T) {
	tp, errs := ParseTemplate("a {{ vars.x }}\n{{ for h in hosts }}{{ h.facts.os.idd }}{{ end }}")
	if len(errs) != 1 {
		t.Fatalf("errors %v", errs)
	}
	if e, _ := errors.AsType[*Error](errs[0]); e.Msg != "unknown fact os.idd; did you mean os.id?" || e.Off != 38 {
		t.Errorf("got %v at %d", e.Msg, e.Off)
	}
	if len(tp.Vars) != 1 || !tp.Hosts || !tp.Facts {
		t.Errorf("uses %+v", tp.Uses)
	}
}

func TestPosition(t *testing.T) {
	line, col := Position("ab\ncd", 4)
	if line != 2 || col != 2 {
		t.Errorf("got %d:%d", line, col)
	}
	if off := offset("ab\ncd", 2, 2); off != 4 {
		t.Errorf("got %d", off)
	}
}

// An error of the type check or of the run of an expression is in plain
// words, with the line of the expression and a ^ under the position. A
// syntax error keeps the text of the library.
func TestPlainErrors(t *testing.T) {
	tests := []struct {
		src  string
		tpl  bool
		want string
	}{
		{`vars.port + vars.name`, false, "cannot use + on a number and text"},
		{`vars.name > vars.port`, false, "cannot use > on text and a number"},
		{`-vars.name`, false, "cannot use - on text"},
		{`"a" + 1`, false, "cannot use + on text and a number"},
		{`1 + true`, false, "cannot use + on a number and true or false"},
		{`vars.port % 0`, false, "division by zero"},
		{`vars.users[5]`, false, "the list has 2 elements, so it has no element 5"},
		{`vars.cfg.none.x`, false, "cannot read x of a missing value"},
		{`vars.name.x`, false, "cannot read x of text"},
		{`vars.port[0]`, false, "cannot read 0 of a number"},
		{`vars.users[vars.name]`, false, "cannot read app of a list"},
		{`vars.cfg.none + 1`, false, "cannot use + on a missing value and a number"},
		{`int(vars.name)`, false, "cannot make a number from app"},
		{`1..vars.name`, false, "cannot make a number from text"},
		{`not vars.port`, false, "needs true or false, not a number"},
		{`vars.port ? 1 : 2`, false, "needs true or false, not a number"},
		{`split(vars.port, ",")`, false, "needs text, not a number"},
		{`len(vars.port)`, false, "len cannot take a number"},
		{`upper(1)`, false, "upper needs text, not a number"},
		{`vars.name in vars.port`, false, "cannot use in on a number"},
		{`"a" matches vars.name + "["`, false, "[ is not a regular expression: missing closing ]"},
		{`vars.name matches "["`, false, "[ is not a regular expression: missing closing ]"},
		{`date(vars.name)`, false, "app is not a date"},
		{`duration(vars.name)`, false, "app is not a duration"},
		{`fromJSON("{")`, false, "the text is not JSON"},
		{`sum(vars.port)`, false, "the expression cannot run with these values"},
		{"line one\n{{ vars.port + vars.name }}\n", true, "cannot use + on a number and text"},
		{"{{ if vars.port + vars.name }}x{{ end }}", true, "cannot use + on a number and text"},
		{"{{ for x in vars.port + vars.name }}x{{ end }}", true, "cannot use + on a number and text"},
	}
	for _, tt := range tests {
		var err error
		var errs []error
		src := tt.src
		if tt.tpl {
			var tp *Template
			if tp, errs = ParseTemplate(tt.src); len(errs) == 0 {
				_, err = tp.Exec(testEnv())
			}
		} else {
			var x *Expr
			if x, errs = Compile(tt.src); len(errs) == 0 {
				_, err = x.Eval(testEnv())
			}
		}
		if len(errs) > 0 {
			err = errs[0]
		}
		e, ok := errors.AsType[*Error](err)
		if !ok {
			t.Errorf("%s: got %v", tt.src, err)
			continue
		}
		line, col := Position(src, e.Off)
		want := tt.want + "\n  " + strings.Split(src, "\n")[line-1] + "\n  " + strings.Repeat(" ", col-1) + "^"
		if e.Msg != want {
			t.Errorf("%s: got\n%s\nwant\n%s", tt.src, e.Msg, want)
		}
	}

	// The position is the one of the library.
	x, _ := Compile("vars.port +\n  vars.name.x")
	_, err := x.Eval(testEnv())
	if want := "cannot read x of text\n    vars.name.x\n              ^"; err == nil || err.Error() != want {
		t.Errorf("got\n%v\nwant\n%s", err, want)
	}
	// A syntax error keeps the text of the library, without the expression.
	for _, src := range []string{`vars.port +`, `nil.x`, `foo(1)`} {
		_, errs := Compile(src)
		if len(errs) == 0 || strings.Contains(errs[0].Error(), "\n") {
			t.Errorf("%s: got %v", src, errs)
		}
	}
	// An error of winch has no line of the expression.
	_, errs := Compile(`quote(vars.users)`)
	if len(errs) != 0 {
		t.Fatal(errs)
	}
}
