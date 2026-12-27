package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/eval"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/value"
)

var probe = &module.Module{
	Name: "probe",
	Doc:  "checks the loading of a module",
	Main: "path",
	Fields: []module.Field{
		{Name: "path", Type: module.Text, Required: true},
		{Name: "count", Type: module.Int},
		{Name: "tags", Type: module.Texts},
		{Name: "on", Type: module.Bool},
		{Name: "wait", Type: module.Duration},
		{Name: "source", Type: module.File},
		{Name: "template", Type: module.Template},
		{Name: "extra", Type: module.Any},
	},
	Check: func(v *value.Value) []error {
		if c := v.Get("count"); c != nil && c.Kind == value.Int && c.Int > 10 {
			return []error{value.Errorf(c.Pos, "count %d is above 10", c.Int)}
		}
		return nil
	},
}

var modules = []*module.Module{probe}

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func load(t *testing.T, files map[string]string, sets ...string) (*Project, []string) {
	t.Helper()
	dir := write(t, files)
	var entries []value.Entry
	for _, s := range sets {
		name, text, _ := strings.Cut(s, "=")
		v, err := value.Parse(text, value.Pos{File: "--set vars." + name})
		if err != nil {
			t.Fatal(err)
		}
		entries = append(entries, value.Entry{Key: name, Value: v})
	}
	p, errs := Load(t.Context(), dir, entries, modules, true)
	var msgs []string
	for _, err := range errs {
		msgs = append(msgs, err.Error())
	}
	noCanary(t, msgs...)
	return p, msgs
}

func mustLoad(t *testing.T, files map[string]string, sets ...string) *Project {
	t.Helper()
	p, errs := load(t, files, sets...)
	if len(errs) > 0 {
		t.Fatalf("load errors:\n%s", strings.Join(errs, "\n"))
	}
	return p
}

const hosts = `name: shop
hosts:
  web1.shop.com: {groups: [web]}
  db1.shop.com:  {groups: [db]}
  mail.shop.com: {groups: [mail, web]}
`

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		sets  []string
		want  []string
	}{
		// Steps: when runs before loop; only a step with loop reads item.
		{"item in a var", map[string]string{"winch.yaml": "name: a\nvars: {a: !expr item}\nsteps:\n  - probe: {path: !expr vars.a}\n"},
			nil, []string{"winch.yaml:2:17: item can be read only in the name and the module of a step with loop"}},
		{"item in when", map[string]string{"winch.yaml": "name: a\nsteps:\n  - probe: {path: x}\n    loop: [1]\n    when: !expr item == 1\n"},
			nil, []string{"winch.yaml:5:17: item can be read only in the name and the module of a step with loop"}},
		{"item without loop", map[string]string{"winch.yaml": "name: a\nsteps:\n  - probe: {path: !expr item}\n"},
			nil, []string{"winch.yaml:3:25: item can be read only in the name and the module of a step with loop"}},
		// YAML: a file that does not load gives only its own errors.
		{"include fails", map[string]string{"winch.yaml": "name: a\nsteps: !include nope.yaml\n"},
			nil, []string{"winch.yaml:2:8: open nope.yaml: no such file or directory"}},
		{"syntax error", map[string]string{"winch.yaml": "name: a\n\tbad\n"},
			nil, []string{"winch.yaml:2:1: a tab indents this line; YAML indents with spaces"}},
		// Steps
		{"step name", map[string]string{"winch.yaml": "name: a\nsteps:\n  - probe: {path: x}\n    name: [a]\n"},
			nil, []string{"winch.yaml:4:11: name must be text, not a list"}},
		// Values
		{"cycle through host.vars", map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nvars: {a: !expr host.vars.a}\nsteps:\n  - probe: {path: !expr vars.a}\n"},
			nil, []string{"winch.yaml:3:17: vars.a reads itself"}},
		// Project
		{"no name", map[string]string{"winch.yaml": "hosts: {a: }\n"},
			nil, []string{"winch.yaml: the project needs a name, such as name: myproject"}},
		{"name is not text", map[string]string{"winch.yaml": "name: [a]\n"},
			nil, []string{"winch.yaml:1:7: name must be text, not a list"}},
		{"unknown key", map[string]string{"winch.yaml": "name: a\nnam: b\n"},
			nil, []string{"winch.yaml:2:1: unknown key nam; did you mean name?"}},
		{"steps and stages", map[string]string{"winch.yaml": "name: a\nsteps: []\nstages: []\n"},
			nil, []string{"winch.yaml:3:1: a project has steps or stages, not both"}},
		{"stage", map[string]string{"winch.yaml": "name: a\nstages:\n  - {parallelism: 0, healthcheck: {stable: -5s, timeout: 0s}}\n  - {steps: [], healthcheck: {command: x, timeout: 10}}\n  - {steps: [], healthcheck: {command: x, timeout: -3s}}\n"},
			nil, []string{
				"winch.yaml:3:5: a stage needs steps",
				"winch.yaml:3:19: parallelism must be 1 or more, not 0",
				"winch.yaml:3:35: a healthcheck needs command",
				"winch.yaml:3:44: stable must be 0 or more, not -5s",
				"winch.yaml:3:58: timeout must be more than 0, not 0s",
				"winch.yaml:4:52: timeout must be a duration, such as 90s, not the number 10",
				"winch.yaml:5:52: timeout must be more than 0, not -3s",
			}},

		// Hosts
		{"host key", map[string]string{"winch.yaml": "name: a\nhosts:\n  web1: {addrss: x}\n"},
			nil, []string{"winch.yaml:3:10: unknown key addrss; did you mean address?"}},
		{"group with no host", map[string]string{"winch.yaml": hosts + "groups:\n  wbe: {vars: {x: 1}}\n"},
			nil, []string{"winch.yaml:7:3: no host is in group wbe; did you mean web?"}},
		{"step hosts", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    hosts: web,dbb\n"},
			nil, []string{"winch.yaml:8:12: hosts dbb matches no host or group; did you mean db?"}},

		// Steps
		{"no module", map[string]string{"winch.yaml": hosts + "steps:\n  - name: x\n"},
			nil, []string{"winch.yaml:7:5: the step has no module or recipe"}},
		{"two modules", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    recipe: {steps: []}\n"},
			nil, []string{"winch.yaml:7:5: a step has one module or recipe, not probe and recipe"}},
		{"module of the spec", map[string]string{"winch.yaml": hosts + "steps:\n  - pkg: {name: nginx}\n"},
			nil, []string{"winch.yaml:7:5: pkg: not implemented"}},
		{"unknown module", map[string]string{"winch.yaml": hosts + "steps:\n  - prob: {path: /a}\n"},
			nil, []string{"winch.yaml:7:5: unknown key prob; did you mean probe?"}},
		{"recipe step keys", map[string]string{"winch.yaml": hosts + "steps:\n  - recipe: {steps: []}\n    loop: [1]\n    on_change: x\n"},
			nil, []string{"winch.yaml:8:5: a recipe step cannot have loop", "winch.yaml:9:5: a recipe step cannot have on_change"}},
		{"vars on a module step", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    vars: {x: 1}\n"},
			nil, []string{"winch.yaml:8:5: vars is only for a recipe step"}},
		{"when", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    when: true\n"},
			nil, []string{"winch.yaml:8:11: when must be an !expr, not true"}},
		{"loop", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    loop: 3\n"},
			nil, []string{"winch.yaml:8:11: loop must be a list or an !expr, not the number 3"}},

		// Modules
		{"field key", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {pth: /a}\n"},
			nil, []string{"winch.yaml:7:13: unknown key pth; did you mean path?", "winch.yaml:7:12: a probe step needs path"}},
		{"field types", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: 1, count: x, tags: [a, 2], on: yes, wait: 1x}\n"},
			nil, []string{
				"winch.yaml:7:19: path must be text, not the number 1",
				"winch.yaml:7:29: count must be a whole number, not the text \"x\"",
				"winch.yaml:7:42: tags must be text or a list of text values, not the number 2",
				"winch.yaml:7:50: on must be true or false, not the text \"yes\"",
				"winch.yaml:7:61: wait must be a duration, such as 90s, not the text \"1x\"",
			}},
		{"module check", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a, count: 11}\n"},
			nil, []string{"winch.yaml:7:30: count 11 is above 10"}},
		{"module is not a map", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: /a\n"},
			nil, []string{"winch.yaml:7:12: probe must be a map of its fields, such as probe: {path: ...}, not the text \"/a\""}},
		{"template file missing", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a, template: x.conf}\n"},
			nil, []string{"winch.yaml:7:33: open x.conf: no such file or directory"}},
		{"template file error", map[string]string{
			"winch.yaml":      hosts + "steps: !include site/steps.yaml\n",
			"site/steps.yaml": "- probe: {path: /a, template: ../t/x.conf}\n",
			"t/x.conf":        "a\nb {{ host.facts.os.idd }}\nc {{ vars.port }}\n"},
			nil, []string{
				"t/x.conf:2:6: unknown fact os.idd; did you mean os.id?",
			}},

		// Values
		{"no value", map[string]string{
			"winch.yaml":         hosts + "vars: {pg: 1}\nsteps:\n  - recipe: !include recipes/nginx.yaml\n    hosts: db\n",
			"recipes/nginx.yaml": "steps:\n  - probe:\n      path: /a\n      count: !expr vars.pg + vars.nginx_port\n"},
			nil, []string{"recipes/nginx.yaml:4:30: vars.nginx_port has no value on db1.shop.com; set it in vars, or limit the step with hosts"}},
		{"nothing reads", map[string]string{
			"winch.yaml": hosts + "vars: {ngnix_port: 8080}\nsteps:\n  - probe: {path: !tpl '/{{ vars.nginx_port ?? 1 }}'}\n"},
			nil, []string{
				"winch.yaml:6:8: nothing reads vars.ngnix_port; did you mean nginx_port?",
				"winch.yaml:8:29: vars.nginx_port has no value on web1.shop.com; set it in vars, or limit the step with hosts",
				"winch.yaml:8:29: vars.nginx_port has no value on db1.shop.com; set it in vars, or limit the step with hosts",
				"winch.yaml:8:29: vars.nginx_port has no value on mail.shop.com; set it in vars, or limit the step with hosts",
			}},
		{"nothing reads a default", map[string]string{
			"winch.yaml": hosts + "steps:\n  - recipe: !include r.yaml\n    vars: {b: 1}\n",
			"r.yaml":     "vars: {a: 1}\nsteps: []\n"},
			nil, []string{"r.yaml:1:8: nothing reads vars.a", "winch.yaml:8:12: nothing reads vars.b"}},
		{"nothing reads --set", map[string]string{"winch.yaml": "name: a\n"},
			[]string{"ngnix=1"}, []string{"nothing reads --set vars.ngnix"}},
		{"cycle", map[string]string{
			"winch.yaml": "name: a\nhosts: {h1: }\nvars:\n  a: !expr vars.b\n  b: !expr vars.a\nsteps:\n  - probe: {path: !expr vars.a}\n"},
			nil, []string{"winch.yaml:5:12: vars.a reads itself: vars.a, vars.b, vars.a"}},
		{"cycle that no step reads", map[string]string{
			"winch.yaml": "name: a\nhosts: {h1: , h2: }\nvars:\n  a: !expr vars.b\n  b: !expr vars.a\n"},
			nil, []string{"winch.yaml:5:12: vars.a reads itself: vars.a, vars.b, vars.a"}},
		{"cycle in a recipe that no step reads", map[string]string{
			"winch.yaml": "name: a\nhosts: {h1: }\nsteps:\n  - recipe: !include r.yaml\n",
			"r.yaml":     "vars: {a: !expr vars.a}\nsteps: []\n"},
			nil, []string{"r.yaml:1:17: vars.a reads itself"}},
		{"vars file included twice", map[string]string{
			"winch.yaml":  "name: a\nhosts:\n  h1: {vars: !include common.yaml}\n  h2: {vars: !include common.yaml}\n",
			"common.yaml": "a: !expr '1 +'\nc: 2\n"},
			nil, []string{"common.yaml:1:13: unexpected token EOF (1:3)\n | 1 +\n | ..^"}},
		{"vars file included twice, unread", map[string]string{
			"winch.yaml":  "name: a\nhosts:\n  h1: {vars: !include common.yaml}\n  h2: {vars: !include common.yaml}\nsteps:\n  - probe: {path: !expr vars.a}\n",
			"common.yaml": "a: 1\nc: 2\n"},
			nil, []string{"common.yaml:2:1: nothing reads vars.c; did you mean a?"}},
		{"steps file included twice", map[string]string{
			"winch.yaml": "name: a\nhosts: {h1: }\nstages:\n  - {name: x, steps: !include s.yaml}\n  - {name: y, steps: !include s.yaml}\n",
			"s.yaml":     "- probe: {path: !expr '1 +'}\n- probe: {path: /a, count: 11}\n"},
			nil, []string{"s.yaml:1:26: unexpected token EOF (1:3)\n | 1 +\n | ..^", "s.yaml:2:28: count 11 is above 10"}},
		{"template file used twice", map[string]string{
			"winch.yaml": hosts + "steps:\n  - probe: {path: /a, template: t.conf}\n  - probe: {path: /b, template: t.conf}\n",
			"t.conf":     "{{ host.facts.os.idd }}\n"},
			nil, []string{"t.conf:1:4: unknown fact os.idd; did you mean os.id?"}},
		{"recipe with an error used twice", map[string]string{
			"winch.yaml": hosts + "steps:\n  - recipe: !include r.yaml\n  - recipe: !include r.yaml\n",
			"r.yaml":     "steps:\n  - probe: {path: /a, count: 11}\n"},
			nil, []string{"r.yaml:2:30: count 11 is above 10"}},
		{"recipe without a value used twice", map[string]string{
			"winch.yaml": "name: a\nhosts: {h1: }\nsteps:\n  - recipe: !include r.yaml\n  - recipe: !include r.yaml\n",
			"r.yaml":     "steps:\n  - probe: {path: !expr vars.x}\n"},
			nil, []string{"r.yaml:2:25: vars.x has no value on h1; set it in vars, or limit the step with hosts"}},
		{"variable name", map[string]string{"winch.yaml": "name: a\nvars: {Port: 1, 1x: 2}\n"},
			nil, []string{
				"winch.yaml:2:8: vars.Port: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit",
				"winch.yaml:2:17: vars.1x: a variable name can only contain lowercase letters, digits, and _, and cannot start with a digit",
			}},
		{"read by name only", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: !expr 'vars[host.name]'}\n"},
			nil, []string{"winch.yaml:7:26: vars can be read only by name, such as vars.port"}},
		{"expression syntax", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: !expr 'host.name +'}\n"},
			nil, []string{"winch.yaml:7:36: unexpected token EOF (1:11)\n | host.name +\n | ..........^"}},

		{"no value with when", map[string]string{
			"winch.yaml": hosts + "steps:\n  - probe: {path: !expr vars.x}\n    when: !expr '\"db\" in host.groups'\ngroups: {db: {vars: {x: 1}}}\n"},
			nil, []string{
				"winch.yaml:7:25: vars.x has no value on web1.shop.com; set it in vars, or limit the step with hosts",
				"winch.yaml:7:25: vars.x has no value on mail.shop.com; set it in vars, or limit the step with hosts",
			}},
		{"null value", map[string]string{"winch.yaml": "name: a\nvars:\n  port:\nsteps:\n  - probe: {path: !expr vars.port}\n"},
			nil, []string{"winch.yaml:3:3: vars.port has no value; give it one, or remove it"}},
		{"null default", map[string]string{
			"winch.yaml": "name: a\nsteps:\n  - recipe: !include r.yaml\n",
			"r.yaml":     "vars: {port: }\nsteps:\n  - probe: {path: !expr vars.port}\n"},
			nil, []string{"r.yaml:1:8: vars.port has no value; give it one, or remove it"}},
		{"syntax error hides nothing reads", map[string]string{
			"winch.yaml": "name: a\nvars: {port: 1}\nsteps:\n  - probe: {path: !expr 'vars.port +'}\n"},
			nil, []string{"winch.yaml:4:36: unexpected token EOF (1:11)\n | vars.port +\n | ..........^"}},
		{"template syntax error hides nothing reads", map[string]string{
			"winch.yaml": "name: a\nvars: {port: 1}\nsteps:\n  - probe: {path: /a, template: t}\n",
			"t":          "{{ vars.port }\n"},
			nil, []string{"t:1:1: unclosed action (template:1:1)\n | {{ vars.port }\n | ^"}},

		{"null value and a read", map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nvars:\n  port:\n  x: 1\nsteps:\n  - probe: {path: !expr vars.port}\n"},
			nil, []string{"winch.yaml:4:3: vars.port has no value; give it one, or remove it"}},
		// Hosts
		{"group without host", map[string]string{"winch.yaml": "name: a\nhosts: {h1: {groups: [web]}}\ngroups: {wbe: {vars: {x: 1}}}\n"},
			nil, []string{"winch.yaml:3:10: no host is in group wbe; did you mean web?"}},
		// Handlers
		{"handler not a list", map[string]string{"winch.yaml": "name: a\nhandlers:\n  r: {probe: {path: /a}}\n"},
			nil, []string{"winch.yaml:3:6: handler r must be a list of steps, not a map"}},
		// Steps
		{"unknown step key", map[string]string{"winch.yaml": "name: a\nsteps:\n  - copy: {path: /a}\n"},
			nil, []string{"winch.yaml:3:5: unknown key copy; run winch doc to see the modules, and winch doc steps to see the other keys of a step"}},
		{"step hosts list", map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nsteps:\n  - probe: {path: /a}\n    hosts: [h1]\n"},
			nil, []string{"winch.yaml:5:12: hosts must be text, such as web,db1, not a list"}},
		// Values
		{"vars entry", map[string]string{"winch.yaml": "name: a\nvars: [a]\n"},
			nil, []string{"winch.yaml:2:8: an entry of vars must be a map, not the text \"a\""}},
		// YAML
		{"unknown key list", map[string]string{"winch.yaml": "name: a\nhosts: {h1: {x: 1}}\n"},
			nil, []string{"winch.yaml:2:14: unknown key x; the keys are address, groups, user, and vars"}},

		// Project, Hosts: names
		{"empty name", map[string]string{"winch.yaml": "name: \"\"\n"},
			nil, []string{"winch.yaml:1:7: the project needs a name, such as name: myproject"}},
		{"name with /", map[string]string{"winch.yaml": "name: a/b\n"},
			nil, []string{"winch.yaml:1:7: name \"a/b\" has \"/\"; a project name can only contain letters, digits, \".\", \"_\", and \"-\""}},
		{"name with a space", map[string]string{"winch.yaml": "name: x y\n"},
			nil, []string{"winch.yaml:1:7: name \"x y\" has a space; a project name can only contain letters, digits, \".\", \"_\", and \"-\""}},
		{"name with a tab", map[string]string{"winch.yaml": "name: \"x\\ty\"\n"},
			nil, []string{"winch.yaml:1:7: name \"x\\ty\" has \"\\t\"; a project name can only contain letters, digits, \".\", \"_\", and \"-\""}},
		{"name with .", map[string]string{"winch.yaml": "name: .a\n"},
			nil, []string{"winch.yaml:1:7: name .a starts with \".\""}},
		{"host name", map[string]string{"winch.yaml": "name: a\nhosts:\n  'web 1': {groups: ['a,b']}\n"},
			nil, []string{
				"winch.yaml:3:3: host \"web 1\" has a space; a host name cannot contain spaces, commas, or control characters",
				"winch.yaml:3:22: group \"a,b\" has a comma; a group name cannot contain spaces, commas, or control characters",
			}},
		{"host and group", map[string]string{"winch.yaml": "name: a\nhosts:\n  web: {groups: [web]}\n"},
			nil, []string{"winch.yaml:3:18: web is a host and a group"}},
		{"stage names", map[string]string{"winch.yaml": "name: a\nstages:\n  - name: web\n    steps: []\n  - name: web\n    steps: []\n  - name: a b\n    steps: []\n"},
			nil, []string{
				"winch.yaml:5:11: two stages have the name web, first at line 3",
				"winch.yaml:7:11: stage \"a b\" has a space; a stage name cannot contain spaces, commas, or control characters",
			}},

		// Stages: healthcheck
		{"stable not shorter", map[string]string{"winch.yaml": "name: a\nstages:\n  - steps: []\n    healthcheck: {command: x, stable: 60s}\n"},
			nil, []string{"winch.yaml:4:39: stable 60s is not shorter than timeout 60s"}},
		{"healthcheck reads", map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nstages:\n  - steps: [{probe: {path: /a}}]\n    healthcheck: {command: !tpl 'nc {{ vars.port }}'}\n"},
			nil, []string{"winch.yaml:5:40: vars.port has no value on h1; set it in vars, or limit the step with hosts"}},

		// Secrets: validate checks them without the age key.
		{"not a public key", map[string]string{"winch.yaml": "name: a\nrecipients: [notakey]\n"},
			nil, []string{"winch.yaml:2:14: notakey is not an age public key"}},
		{"not an age file", map[string]string{"winch.yaml": "name: a\nvars: {pw: !secret abc}\nsteps:\n  - probe: {path: !expr vars.pw}\n"},
			nil, []string{"winch.yaml:2:12: this !secret is not an encrypted value; make one with winch secret encrypt"}},
		{"age file with a bad header", map[string]string{"winch.yaml": "name: a\nvars: {pw: !secret YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IFgyNTUxOSBiYWQKLS0tCg==}\nsteps:\n  - probe: {path: !expr vars.pw}\n"},
			nil, []string{"winch.yaml:2:12: this !secret is not an encrypted value; make one with winch secret encrypt"}},

		// Facts
		{"unknown fact", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    when: !expr host.facts.os.versoin == \"13\"\n"},
			nil, []string{"winch.yaml:8:17: unknown fact os.versoin; did you mean os.version?"}},

		{"unknown fact and an unread value", map[string]string{"winch.yaml": hosts + "vars: {a: 1}\nsteps:\n  - probe: {path: !expr vars.b}\n    when: !expr host.facts.os.idd == \"debian\"\n"},
			nil, []string{"winch.yaml:9:17: unknown fact os.idd; did you mean os.id?"}},
		{"bad !secret and an unread value", map[string]string{"winch.yaml": hosts + "vars: {a: 1, pw: !secret abc}\nsteps:\n  - probe: {path: !expr vars.b}\n"},
			nil, []string{"winch.yaml:6:18: this !secret is not an encrypted value; make one with winch secret encrypt"}},

		// Handlers
		{"no handler", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    on_change: relaod\nhandlers:\n  reload:\n    - probe: {path: /b}\n"},
			nil, []string{"winch.yaml:8:16: no handler relaod; did you mean reload?"}},
		{"recipe handler", map[string]string{
			"winch.yaml": hosts + "steps:\n  - recipe: !include r.yaml\n  - probe: {path: /a}\n    on_change: reload\n",
			"r.yaml":     "steps:\n  - probe: {path: /a}\n    on_change: reload\nhandlers:\n  reload: [{probe: {path: /b}}]\n"},
			nil, []string{"winch.yaml:9:16: no handler reload"}},
		{"on_change with a tag", map[string]string{"winch.yaml": hosts + "vars: {h: reload}\nsteps:\n  - probe: {path: /a}\n    on_change: !expr vars.h\n" +
			"  - probe: {path: /b}\n    on_change: !tpl \"{{ vars.h }}\"\nhandlers:\n  reload:\n    - probe: {path: /c}\n"},
			nil, []string{"winch.yaml:9:16: on_change must be the name of a handler, not an !expr",
				"winch.yaml:11:16: on_change must be the name of a handler, not a !tpl"}},
		{"handlers", map[string]string{"winch.yaml": hosts + "steps: []\nhandlers:\n  Re-load:\n    - probe: {path: /a}\n  empty: []\n" +
			"  deploy:\n    - recipe: {steps: []}\n    - probe: {path: /b}\n      on_change: deploy\n"},
			nil, []string{"winch.yaml:8:3: handler Re-load: a handler name can only contain lowercase letters, digits, and _, and cannot start with a digit",
				"winch.yaml:10:10: handler empty needs at least one step",
				"winch.yaml:12:7: a step of a handler cannot use a recipe",
				"winch.yaml:14:7: a step of a handler cannot have on_change"}},

		// Secrets
		{"recipients", map[string]string{"winch.yaml": "name: a\nrecipients: age1abc\n"},
			nil, []string{"winch.yaml:2:13: recipients must be a list of text values, not the text \"age1abc\""}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, got := load(t, tt.files, tt.sets...)
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("errors\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}
		})
	}
}

// Project: a project with every part loads without errors.
func TestLoad(t *testing.T) {
	p := mustLoad(t, map[string]string{
		"winch.yaml": hosts + `groups:
  web: {vars: {workers: 8}}
vars:
  - !include common.yaml
  - {domain: shop.com}
recipients: [age1ql3z7hjy54pw3hyww5ayyfg7zqgvc7w3j2elw8zmrj2kg5sfn9aqmcac8p]
ssh_config: ssh/config
stages:
  - steps: !include site.yaml
  - name: web
    steps: []
    parallelism: 1
    healthcheck: {command: curl -sf http://localhost/, stable: 10s}
handlers:
  reload: [{probe: {path: /reload}}]
`,
		"common.yaml": "domain: example.com\nworkers: 2\n",
		"site.yaml": `- probe: {path: !tpl '/srv/{{ vars.domain }}', count: !expr vars.workers, template: t/a.conf, source: files/x}
  on_change: reload
  hosts: web
- recipe: !include recipes/nginx.yaml
  vars: {port: 8080}
  when: !expr host.name != ""
`,
		"t/a.conf":           "{{ vars.domain }}\n",
		"recipes/nginx.yaml": "vars: {port: 80}\nsteps:\n  - probe: {path: !tpl '/{{ vars.port }}', source: x.conf}\n",
	})
	if p.Name != "shop" || len(p.Hosts) != 3 || len(p.Stages) != 2 || p.Stages[1].Name != "web" {
		t.Fatalf("project %+v", p)
	}
	st := p.Stages[1]
	if st.Parallelism != 1 || st.Healthcheck.Command.Str != "curl -sf http://localhost/" ||
		st.Healthcheck.Stable.String() != "10s" || st.Healthcheck.Timeout.String() != "1m0s" {
		t.Errorf("stage %+v %+v", st, st.Healthcheck)
	}
	step := p.Stages[0].Steps[0]
	if step.Files["template"] != filepath.Join(p.Dir, "t/a.conf") || step.Files["source"] != filepath.Join(p.Dir, "files/x") {
		t.Errorf("files %v", step.Files)
	}
	if step.OnChange == nil || step.OnChange.Name != "reload" {
		t.Errorf("on_change %+v", step.OnChange)
	}
	r := p.Stages[0].Steps[1].Recipe.Steps[0]
	if r.Files["source"] != filepath.Join(p.Dir, "recipes/x.conf") {
		t.Errorf("recipe files %v", r.Files)
	}
	if p.SSHConfig != filepath.Join(p.Dir, "ssh/config") {
		t.Errorf("ssh_config %s", p.SSHConfig)
	}
	if p.Hosts[0].Address != "web1.shop.com" {
		t.Errorf("address %s", p.Hosts[0].Address)
	}
}

// Stages: a project without stages is one stage. The stage has no name
// and no title.
func TestOneStage(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nsteps:\n  - probe: {path: /a}\n"})
	if len(p.Stages) != 1 || len(p.Stages[0].Steps) != 1 || p.Stages[0].Name != "" || p.Stages[0].Title != "" {
		t.Errorf("stages %+v", p.Stages)
	}
}

// Hosts: a host, group, or stage name has no Unicode format characters.
func TestNameFormatCharacter(t *testing.T) {
	_, got := load(t, map[string]string{"winch.yaml": "name: a\nhosts:\n  \"web\u200b1\": {groups: [\"w\u202eb\"]}\nstages:\n  - name: \"a\u00adb\"\n    steps: []\n"})
	want := []string{
		`winch.yaml:3:3: host "web\u200b1" has "\u200b"; a host name cannot contain spaces, commas, or control characters`,
		`winch.yaml:3:22: group "w\u202eb" has "\u202e"; a group name cannot contain spaces, commas, or control characters`,
		`winch.yaml:5:11: stage "a\u00adb" has "\u00ad"; a stage name cannot contain spaces, commas, or control characters`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

// Stages: a stage name cannot be a number, because messages show a stage
// without a name by its number.
func TestStageNameNumber(t *testing.T) {
	_, got := load(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - {name: \"2\", steps: []}\n  - {steps: []}\n  - {name: \"007\", steps: []}\n  - {name: v2, steps: []}\n"})
	want := []string{
		`winch.yaml:3:12: stage "2": the name of a stage cannot be a number`,
		`winch.yaml:5:12: stage "007": the name of a stage cannot be a number`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("got\n%s", strings.Join(got, "\n"))
	}
}

// Stages: messages show the name of a stage, or else its number.
func TestStageTitle(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - {steps: []}\n  - {name: web, steps: []}\n  - {steps: []}\n"})
	var got []string
	for _, st := range p.Stages {
		got = append(got, st.Title)
	}
	if strings.Join(got, " ") != "1 web 3" {
		t.Errorf("got %q", got)
	}
	st, err := p.SelectStages([]string{"web"})
	if err != nil || len(st) != 1 || st[0].Title != "web" {
		t.Errorf("got %+v %v", st, err)
	}
	// A project with one stage that has no name shows its number.
	p = mustLoad(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - {steps: []}\n"})
	if p.Stages[0].Title != "1" {
		t.Errorf("got %q", p.Stages[0].Title)
	}
	if len(p.Unbuilt) != 0 {
		t.Errorf("unbuilt %v", p.Unbuilt)
	}
}

// Stages: winch loads a healthcheck, and plan and apply cannot run it yet.
func TestHealthcheckNotBuilt(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - steps: []\n    healthcheck: {command: x}\n  - {steps: [], healthcheck: {command: y}}\n"})
	var got []string
	for _, err := range p.Unbuilt {
		got = append(got, err.Error())
	}
	want := "winch.yaml:4:5: healthcheck: not implemented|winch.yaml:5:17: healthcheck: not implemented"
	if strings.Join(got, "|") != want {
		t.Errorf("got %q", got)
	}
}

// Hosts: names in --hosts and in a step's hosts.
func TestSelect(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": hosts})
	tests := []struct {
		names string
		want  string
		err   string
	}{
		{"web", "web1.shop.com,mail.shop.com", ""},
		{"mail.shop.com,db", "db1.shop.com,mail.shop.com", ""},
		{"web,mail", "web1.shop.com,mail.shop.com", ""},
		{"wbe", "", "wbe matches no host or group; did you mean web?"},
		{"xyz", "", "xyz matches no host or group"},
	}
	for _, tt := range tests {
		hs, err := p.Select(strings.Split(tt.names, ","))
		var names []string
		for _, h := range hs {
			names = append(names, h.Name)
		}
		if strings.Join(names, ",") != tt.want || (err == nil) != (tt.err == "") || err != nil && err.Error() != tt.err {
			t.Errorf("%s: got %v, %v", tt.names, names, err)
		}
	}
}

// Commands: --stages takes stages by name, in project order. A name that
// matches no stage is an error.
func TestSelectStages(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - {name: db, steps: []}\n  - {steps: []}\n  - {name: web, steps: []}\n"})
	st, err := p.SelectStages([]string{"web", "db"})
	if err != nil || len(st) != 2 || st[0].Name != "db" || st[1].Name != "web" {
		t.Errorf("got %v, %v", st, err)
	}
	if _, err := p.SelectStages([]string{"wbe"}); err == nil || err.Error() != "wbe matches no stage; did you mean web?" {
		t.Errorf("got %v", err)
	}
	if _, err := p.SelectStages([]string{"x"}); err == nil || err.Error() != "x matches no stage; the stages are db and web" {
		t.Errorf("got %v", err)
	}
}

// Commands: a name in --stages that matches no stage is an error.
func TestSelectStagesWithoutStages(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nsteps: []\n"})
	if _, err := p.SelectStages([]string{"x"}); err == nil || err.Error() != "x matches no stage; the project has no stages" {
		t.Errorf("got %v", err)
	}
	p = mustLoad(t, map[string]string{"winch.yaml": "name: a\nstages:\n  - {steps: []}\n"})
	if _, err := p.SelectStages([]string{"x"}); err == nil || err.Error() != "x matches no stage; no stage has a name" {
		t.Errorf("got %v", err)
	}
}

func evalString(t *testing.T, s *Scope, src string) string {
	t.Helper()
	v := &value.Value{Kind: value.Expr, Str: src}
	x, errs := eval.Compile(src)
	if len(errs) > 0 {
		t.Fatalf("%s: %v", src, errs)
	}
	s.vs.p.exprs[v] = x
	r, err := noLeak(t)(s.Eval(v, nil))
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return r.String()
}

// Values: the six places, closest wins.
func TestValues(t *testing.T) {
	p := mustLoad(t, map[string]string{
		"winch.yaml": `name: a
hosts:
  h1: {groups: [g1, g2], vars: {at_host: host}}
  h2: {groups: [g2, g1]}
  h3: {}
groups:
  g1: {vars: {at_group: g1}}
  g2: {vars: {at_group: g2}}
vars:
  - {at_project: project, at_group: project, at_host: project, at_step: project, at_set: project}
  - {at_project: later}
steps:
  - recipe: !include r.yaml
    vars: {at_step: step, at_set: step, base: !expr vars.at_project}
  - recipe: !include r.yaml
    vars: {at_step: second, base: x}
  - probe: {path: !expr vars.at_host}
`,
		"r.yaml": "vars: {at_default: default, at_project: default, derived: !tpl '{{ vars.at_step }}-{{ vars.base }}'}\n" +
			"steps:\n  - probe: {path: !tpl '{{ vars.at_default }}{{ vars.at_project }}{{ vars.at_group }}{{ vars.at_host }}{{ vars.at_step }}{{ vars.at_set }}{{ vars.derived }}'}\n",
	}, "at_set=set")
	vs := p.Values(nil)
	steps := p.Stages[0].Steps
	tests := []struct {
		host string
		step int
		name string
		want string
	}{
		{"h1", 0, "at_default", "default"},
		{"h1", 0, "at_project", "later"},
		{"h1", 0, "at_group", "g2"},
		{"h2", 0, "at_group", "g1"},
		{"h3", 0, "at_group", "project"},
		{"h1", 0, "at_host", "host"},
		{"h2", 0, "at_host", "project"},
		{"h1", 0, "at_step", "step"},
		{"h1", 1, "at_step", "second"},
		{"h1", 0, "at_set", "set"},
		{"h1", 0, "derived", "step-later"},
		{"h1", 1, "derived", "second-x"},
	}
	for _, tt := range tests {
		h, _ := p.Select([]string{tt.host})
		s := vs.Host(h[0]).Use(steps[tt.step])
		v, err := s.Var(tt.name)
		if err != nil {
			t.Errorf("%s %s: %v", tt.host, tt.name, err)
			continue
		}
		if v.String() != tt.want {
			t.Errorf("%s step %d %s = %s, want %s", tt.host, tt.step, tt.name, v.String(), tt.want)
		}
	}
	h, _ := p.Select([]string{"h1"})
	if _, err := vs.Host(h[0]).Var("at_default"); err == nil {
		t.Errorf("a default is seen outside its recipe")
	}
	if got := evalString(t, vs.Host(h[0]), "host.vars.at_host + host.vars.at_set"); got != "hostset" {
		t.Errorf("host.vars: %s", got)
	}
}

// Templates and expressions: host, hosts, and facts given as input.
func TestHostsAndFacts(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": hosts + "vars: {x: !expr host.facts.os.id}\nsteps:\n  - probe: {path: !expr vars.x}\n"})
	facts := map[string]map[string]any{
		"web1.shop.com": {"os": map[string]any{"id": "debian", "version": "13"}},
		"db1.shop.com":  {"os": map[string]any{"id": "ubuntu", "version": "24.04"}},
	}
	vs := p.Values(facts)
	s := vs.Host(p.Hosts[0])
	if got := evalString(t, s, "vars.x"); got != "debian" {
		t.Errorf("got %s", got)
	}
	if got := evalString(t, s, `map(filter(hosts, "web" in .groups && .name != host.name), .name)`); got != "[mail.shop.com]" {
		t.Errorf("got %s", got)
	}
	if got := evalString(t, s, `map(hosts, .facts?.os?.id)`); got != "[debian, ubuntu, null]" {
		t.Errorf("got %s", got)
	}
	if got := evalString(t, s, `host.address + " " + join(host.groups, ",")`); got != "web1.shop.com web" {
		t.Errorf("got %s", got)
	}
}

// Steps: when and loop.
func TestWhenLoop(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nvars: {n: 2, items: [a, b]}\nsteps:\n" +
		"  - probe: {path: /a}\n    when: !expr vars.n > 1\n    loop: !expr vars.items\n" +
		"  - probe: {path: !tpl '/{{ item }}'}\n    when: !expr vars.n\n    loop: [x, !expr vars.n]\n" +
		"  - probe: {path: /a}\n    loop: !expr vars.n\n"})
	s := p.Values(nil).Host(p.Hosts[0])
	steps := p.Stages[0].Steps
	if ok, err := s.When(steps[0]); !ok || err != nil {
		t.Errorf("when: %v %v", ok, err)
	}
	items, err := s.Loop(steps[0])
	if err != nil || len(items) != 2 || items[1].Reveal() != "b" {
		t.Errorf("loop: %v %v", items, err)
	}
	if _, err := s.When(steps[1]); err == nil || err.Error() != "winch.yaml:9:11: when returns the number 2, not true or false" {
		t.Errorf("when: %v", err)
	}
	items, err = s.Loop(steps[1])
	if err != nil || len(items) != 2 || items[1].Reveal() != 2 {
		t.Errorf("loop: %v %v", items, err)
	}
	v, err := noLeak(t)(s.Eval(steps[1].Fields["path"], &items[0]))
	if err != nil || v.Reveal() != "/x" {
		t.Errorf("item: %v %v", v, err)
	}
	if _, err := s.Loop(steps[2]); err == nil || err.Error() != "winch.yaml:12:11: loop returns the number 2, not a list" {
		t.Errorf("loop: %v", err)
	}
	if ok, err := s.When(steps[2]); !ok || err != nil {
		t.Errorf("no when: %v %v", ok, err)
	}
}

// Templates and expressions: a template prints nil as expr-template
// does; an error in an expression has its position.
func TestEvalErrors(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nhosts: {h1: }\nvars: {m: {}}\nsteps:\n  - probe: {path: !tpl 'a{{ vars.m.x }}', extra: !expr 'vars.m.x.y + 1'}\n"})
	s := p.Values(nil).Host(p.Hosts[0])
	step := p.Stages[0].Steps[0]
	if v, err := noLeak(t)(s.Eval(step.Fields["path"], nil)); err != nil || v.Reveal() != "a<nil>" {
		t.Errorf("got %v %v", v, err)
	}
	if _, err := noLeak(t)(s.Eval(step.Fields["extra"], nil)); err == nil || !strings.HasPrefix(err.Error(), "winch.yaml:5:") {
		t.Errorf("got %v", err)
	}
}

// Templates and expressions: a template file sees the values of its step.
func TestTemplateFile(t *testing.T) {
	id, _ := age.GenerateHybridIdentity()
	p := mustLoad(t, map[string]string{
		"winch.yaml": "name: a\nhosts: {h1: }\nvars: {pw: !secret " + encrypt(t, id.Recipient()) + "}\nsteps:\n  - probe: {path: /a, template: t.conf}\n",
		"t.conf":     "user=app\npass={{ vars.pw }}\n",
	})
	p.secrets = map[*value.Value]eval.Secret{p.Vars[0].Value: eval.NewSecret(canary)}
	s := p.Values(nil).Host(p.Hosts[0])
	v, err := noLeak(t)(s.Content(p.Stages[0].Steps[0], "template", nil))
	if err != nil {
		t.Fatal(err)
	}
	if v.String() != "user=app\npass=(secret)\n" || v.Reveal() != "user=app\npass="+canary+"\n" {
		t.Errorf("got %q, %q", v.String(), v.Reveal())
	}
}

// Project: an absolute path stays as it is.
func TestAbsolutePath(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": "name: a\nssh_config: /etc/ssh/winch_config\n"})
	if p.SSHConfig != "/etc/ssh/winch_config" {
		t.Errorf("ssh_config %s", p.SSHConfig)
	}
}

// Handlers: a step of a recipe names a handler of its own recipe, or else
// of the project.
func TestOnChangeInRecipe(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": `name: a
steps:
  - recipe:
      steps:
        - probe: {path: x}
          on_change: a
        - probe: {path: x}
          on_change: c
      handlers:
        a:
          - probe: {path: y}
handlers:
  a:
    - probe: {path: z}
  c:
    - probe: {path: z}
`})
	r := p.Stages[0].Steps[0].Recipe
	if r.Steps[0].OnChange != r.Handlers[0] || r.Steps[1].OnChange != p.Handlers[1] {
		t.Errorf("on_change of the steps of the recipe: %v %v", r.Steps[0].OnChange, r.Steps[1].OnChange)
	}
}

// Steps: the fields of a step with loop read item.
func TestItem(t *testing.T) {
	mustLoad(t, map[string]string{"winch.yaml": `name: a
steps:
  - probe: {path: !expr item, template: t.tpl}
    name: !tpl 'probe {{ item }}'
    loop: [a, b]
`, "t.tpl": "{{ item }}\n"})
	_, errs := load(t, map[string]string{"winch.yaml": `name: a
steps:
  - probe: {path: x, template: t.tpl}
`, "t.tpl": "x\n{{ item }}\n"})
	want := []string{"t.tpl:2:4: item can be read only in the name and the module of a step with loop"}
	if !slices.Equal(errs, want) {
		t.Errorf("errors %q, want %q", errs, want)
	}
}

// Values: when an expression reads host.vars as a whole or by a computed
// key, winch reports no variable as unread.
func TestHostVarsRead(t *testing.T) {
	for _, src := range []string{"host.vars", "host.vars[item]", "map(hosts, .vars)"} {
		mustLoad(t, map[string]string{"winch.yaml": `name: a
hosts:
  h1: {vars: {q: 1}}
steps:
  - probe: {path: x, extra: !expr '` + src + `'}
    loop: [q]
`})
	}
}

// Values: a !tpl template path loads, and hides "nothing reads" for the
// values it can see.
func TestTemplatePath(t *testing.T) {
	mustLoad(t, map[string]string{"winch.yaml": `name: a
vars: {site: x}
steps:
  - probe: {path: /a, template: !tpl 'sites/{{ item }}.conf'}
    loop: [a, b]
  - recipe: !include r.yaml
    vars: {b: 1}
`, "r.yaml": `vars: {a: 1}
steps:
  - probe: {path: /a, template: !tpl 'x/{{ item }}'}
    loop: [a]
`})
}

// Hosts: spaces around a comma in a step's hosts are allowed.
func TestStepHostsSpaces(t *testing.T) {
	p := mustLoad(t, map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    hosts: web1.shop.com, db\n"})
	if got := len(p.Stages[0].Steps[0].hostSet); got != 2 {
		t.Errorf("hosts %d", got)
	}
}

// Commands: exec does not check that each variable a step reads has a value.
func TestLoadForExec(t *testing.T) {
	dir := write(t, map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: !expr vars.x}\n"})
	if _, errs := Load(t.Context(), dir, nil, modules, false); len(errs) > 0 {
		t.Errorf("errors %v", errs)
	}
}

// Apply: Ctrl-C while winch loads the project stops the run.
func TestLoadStopped(t *testing.T) {
	dir := write(t, map[string]string{"winch.yaml": "name: a\nsteps: !include s.yaml\n", "s.yaml": "[]\n"})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, errs := Load(ctx, dir, nil, modules, true); len(errs) != 1 || !errors.Is(errs[0], context.Canceled) {
		t.Errorf("got %v", errs)
	}
}

// Facts: when one expression of the project reads facts and one uses
// hosts, winch reads the facts of every host.
func TestPeerFacts(t *testing.T) {
	tests := []struct {
		name  string
		files map[string]string
		want  bool
	}{
		{"the facts of the host itself", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a}\n    when: !expr host.facts.os.id == \"debian\"\n"}, false},
		{"hosts without facts", map[string]string{"winch.yaml": hosts + "steps:\n  - probe:\n      path: !expr hosts[0].name\n"}, false},
		{"a value", map[string]string{"winch.yaml": hosts + "vars:\n  peers: !expr map(hosts, .facts.net.ipv4)\nsteps:\n  - probe:\n      path: !expr vars.peers[0]\n"}, true},
		{"a template file", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a, template: t.conf}\n",
			"t.conf": "{{ for h in hosts }}{{ h.facts.ssh.ed25519 }}{{ end }}\n"}, true},
		{"a value of a host that reads its own facts", map[string]string{"winch.yaml": hosts + "vars:\n  os: !expr host.facts.os.id\nsteps:\n  - probe:\n      path: !expr map(hosts, .vars.os)[0]\n"}, true},
		{"the vars of hosts without facts", map[string]string{"winch.yaml": hosts + "vars:\n  os: debian\nsteps:\n  - probe:\n      path: !expr map(hosts, .vars.os)[0]\n"}, false},
		{"a template file whose path is computed", map[string]string{"winch.yaml": hosts + "steps:\n  - probe: {path: /a, template: !tpl \"{{ host.name }}.conf\"}\n"}, true},
		{"a variable that holds hosts", map[string]string{"winch.yaml": hosts + "steps:\n  - probe:\n      path: !expr let hs = hosts; hs[0].facts.os.id\n"}, true},
		{"a variable that holds a host", map[string]string{"winch.yaml": hosts + "steps:\n  - probe:\n      path: !expr let h = hosts[0]; h.facts.os.id\n"}, true},
		{"a value that holds hosts", map[string]string{"winch.yaml": hosts + "vars:\n  dbs: !expr 'filter(hosts, \"db\" in .groups)'\nsteps:\n  - probe:\n      path: !expr vars.dbs[0].facts.os.id\n"}, true},
		{"find", map[string]string{"winch.yaml": hosts + "vars:\n  db: !expr 'find(hosts, \"db\" in .groups)'\nsteps:\n  - probe:\n      path: !expr vars.db.facts.os.id\n"}, true},
		{"reduce", map[string]string{"winch.yaml": hosts + "vars:\n  db: !expr 'reduce(hosts, #, hosts[0])'\nsteps:\n  - probe:\n      path: !expr vars.db.facts.os.id\n"}, true},
		{"a variable that holds a value", map[string]string{"winch.yaml": hosts + "vars:\n  dbs: !expr 'filter(hosts, \"db\" in .groups)'\nsteps:\n  - probe:\n      path: !expr let d = vars.dbs[0]; d.facts.os.id\n"}, true},
		{"a value that is hosts", map[string]string{"winch.yaml": hosts + "vars:\n  all: !expr hosts\nsteps:\n  - probe:\n      path: !expr vars.all[0].facts.os.id\n"}, true},
		{"a key that is computed", map[string]string{"winch.yaml": hosts + "vars:\n  k: facts\nsteps:\n  - probe:\n      path: !expr hosts[0][vars.k].os.id\n"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if p := mustLoad(t, tt.files); p.PeerFacts != tt.want {
				t.Errorf("PeerFacts = %v, want %v", p.PeerFacts, tt.want)
			}
		})
	}
}
