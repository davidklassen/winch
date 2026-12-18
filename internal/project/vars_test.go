package project

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/expr-lang/expr"
	"go.yaml.in/yaml/v3"

	"github.com/davidklassen/winch/internal/facts"
	"github.com/davidklassen/winch/internal/golden"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/yamlx"
)

var debian13 = facts.Facts{OS: facts.OS{ID: "debian", Version: "13", Codename: "trixie", Arch: "amd64"}}

// onDebian13 returns the facts of debian13 for every host of p.
func onDebian13(p *Project) map[string]HostFacts {
	out := map[string]HostFacts{}
	for _, h := range p.Inventory.Hosts {
		out[h.Name] = HostFacts{Facts: debian13}
	}
	return out
}

var varsProject = map[string]string{
	"winch.yaml": `name: acme
inventory: test
vars:
  mail_server: false
  admins: [root]
  greeting: !tpl "hello {{ host.short }}"
`,
	"inventories/test.yaml": `hosts:
  mail.acme.com:
    address: 192.0.2.10
    vars:
      web_port: 8080
  monitor.acme.com: {}
groups:
  all:
    user: admin
    vars:
      domain: acme.com
  mail:
    hosts: [mail.acme.com]
    user: root
    vars:
      mail_server: true
      web_sites: [a, b]
`,
	"pipelines/site.yaml": `stages:
  - name: web
    hosts: all
    steps:
      - recipe: web
      - file:
          path: /etc/motd
          content: !tpl "{{ vars.greeting }} in {{ host.groups[1] }}\n"
        when: !expr 'len(host.groups) > 1'
  - name: mail
    hosts: mail
    steps:
      - file:
          path: !tpl /etc/mail/{{ item.name }}
          content: !expr item.text
        loop:
          - {name: a, text: "A\n"}
          - name: !expr host.short
            text: !tpl "{{ vars.domain }}\n"
`,
	"recipes/web/recipe.yaml": `vars:
  web_port: 80
  web_sites: []
  web_name: !expr 'vars.mail_server ? vars.domain : host.name'
  web_title: !expr 'upper(vars.web_name)'
steps:
  - file:
      path: !tpl /etc/web/{{ item }}.conf
      template: templates/site.tmpl
    loop: !expr vars.web_sites
  - name: Mail only
    file:
      path: /etc/web/mail
      content: !tpl "{{ vars.web_title }}\n"
    when: !expr vars.mail_server
  - file:
      path: /etc/web/port
      content: !expr 'string(vars.web_port) + " " + facts.os.codename + " " + vars.tools_name + "\n"'
`,
	"recipes/tools/recipe.yaml":       "vars:\n  tools_name: !expr 'vars.web_name + \"-tools\"'\nsteps: []\n",
	"recipes/web/templates/site.tmpl": "server {{ item }} {{ vars.web_port }} {{ join(host.groups, \",\") }}\n",
}

func describeVars(p *Project) string {
	var b strings.Builder
	for _, h := range p.Inventory.Hosts {
		vars, _ := json.Marshal(h.Vars)
		fmt.Fprintf(&b, "host %s user=%s groups=%s vars=%s\n", h.Name, h.User, strings.Join(h.Groups, ","), vars)
	}
	for _, s := range p.Pipeline.Stages {
		var names []string
		for _, h := range s.Targets {
			names = append(names, h.Name)
		}
		fmt.Fprintf(&b, "stage %s targets=%s\n", s.Name, strings.Join(names, ","))
	}
	return b.String()
}

// spec: Variables; Variables/Sources; Inventory; Inventory/Host patterns; Steps; Templates and expressions/When they run; CLI/Errors
func TestLoadVars(t *testing.T) {
	inv := varsProject["inventories/test.yaml"]
	web := varsProject["recipes/web/recipe.yaml"]
	tests := []struct {
		name  string
		files map[string]string
		set   []string
	}{
		{name: "valid"},
		{name: "set", set: []string{"vars.mail_server=true", "vars.admins=[root, david]"}},
		{name: "set-undeclared", set: []string{"vars.mail_sever=true"}},
		{name: "set-not-vars", set: []string{"mail_server=true"}},
		{name: "set-null", set: []string{"vars.mail_server="}},
		{name: "set-tag", set: []string{"vars.mail_server=!expr x"}},
		{name: "undeclared-in-expr", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "vars.web_port) +", "vars.web_prot) +", 1),
		}},
		{name: "undeclared-in-tpl", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "{{ vars.web_title }}", "{{ vars.web_titel }}", 1),
		}},
		{name: "undeclared-in-template-file", files: map[string]string{
			"recipes/web/templates/site.tmpl": "{{ vars.web_prot }}\n",
		}},
		{name: "undeclared-in-inventory", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "web_port: 8080", "web_prot: 8080", 1),
		}},
		{name: "undeclared-in-host-vars", files: map[string]string{
			"winch.yaml": strings.Replace(varsProject["winch.yaml"], "host.short", "host.vars.domian", 1),
		}},
		{name: "read-without-value", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "    vars:\n      domain: acme.com\n", "", 1),
		}},
		{name: "declaration-without-default", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80\n", "web_port: 80\n  web_cert:\n", 1),
		}},
		{name: "null-in-inventory", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "domain: acme.com", "domain:", 1),
		}},
		{name: "two-declarations", files: map[string]string{
			"winch.yaml": varsProject["winch.yaml"] + "  web_port: 81\n",
		}},
		{name: "two-declarations-in-recipes", files: map[string]string{
			"recipes/a/recipe.yaml":   "vars:\n  a_b_x: 1\nsteps: []\n",
			"recipes/a_b/recipe.yaml": "vars:\n  a_b_x: 2\nsteps: []\n",
		}},
		{name: "bad-variable-name", files: map[string]string{
			"winch.yaml": varsProject["winch.yaml"] + "  Bad-Name: 1\n",
		}},
		{name: "recipe-variable-prefix", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80\n", "web_port: 80\n  port: 81\n", 1),
		}},
		{name: "cycle", files: map[string]string{
			"winch.yaml": varsProject["winch.yaml"] + "  a: !expr vars.b\n  b: !tpl '{{ vars.c }}'\n  c: !expr 'vars[\"a\"]'\n",
		}},
		{name: "cycle-through-host-vars", files: map[string]string{
			"winch.yaml": varsProject["winch.yaml"] + "  a: !expr host.vars.a\n",
		}},
		{name: "unknown-name-in-expr", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr var.mail_server", 1),
		}},
		{name: "unknown-host-field", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, ": host.name'", ": host.nmae'", 1),
		}},
		{name: "unknown-host-field-in-template", files: map[string]string{
			"recipes/web/templates/site.tmpl": "{{ host.nmae }} {{ facts.os.idd }}\n",
		}},
		{name: "unknown-fact", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "facts.os.codename", "facts.os.codenam", 1),
		}},
		{name: "item-outside-loop", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "path: /etc/web/port", "path: !expr item", 1),
		}},
		{name: "item-in-when", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: !expr vars.web_sites\n    when: !expr 'item != \"\"'", 1),
		}},
		{name: "item-in-loop", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: !expr '[item]'", 1),
		}},
		{name: "item-in-default", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !expr item", 1),
		}},
		{name: "item-in-template-without-loop", files: map[string]string{
			"recipes/web/recipe.yaml": web + "  - file:\n      path: /etc/web/x\n      template: templates/site.tmpl\n",
		}},
		{name: "when-in-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr '\"web_port\" in vars'", 1),
		}},
		{name: "when-vars-item", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'vars[item] != \"\"'", 1),
		}},
		{name: "when-keys-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'len(keys(vars)) > 0'", 1),
		}},
		{name: "when-in-host-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr '\"domain\" in host.vars'", 1),
		}},
		{name: "when-host-vars-by-name", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'host.vars[\"mail_server\"]'", 1),
		}},
		{name: "when-env", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr '$env.vars.mail_server'", 1),
		}},
		{name: "when-now", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'now().Year() > 2000'", 1),
		}},
		{name: "arg-env", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "content: !expr 'string(vars.web_port)", "content: !expr 'string($env.vars.web_port)", 1),
		}},
		{name: "loop-env", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: !expr $env.vars.web_sites", 1),
		}},
		{name: "default-env", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !expr $env.vars.domain", 1),
		}},
		{name: "when-whole-host", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'json(host) != \"\"'", 1),
		}},
		{name: "to-json", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr 'toJSON(vars.mail_server) != \"\"'", 1),
		}},
		{name: "default-tpl-dot", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ . }}'", 1),
		}},
		{name: "default-tpl-range", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ range vars.web_sites }}x{{ end }}'", 1),
		}},
		{name: "default-tpl-whole-host", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ if host != nil }}{{ host.vars.domain }}{{ end }}'", 1),
		}},
		{name: "loop-keys-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: !expr keys(vars)", 1),
		}},
		{name: "default-len-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !expr len(vars)", 1),
		}},
		{name: "default-tpl-range-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ for x in vars }}x{{ end }}'", 1),
		}},
		{name: "default-tpl-index-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ vars[\"domain\"] }}'", 1),
		}},
		{name: "default-tpl-get-vars", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "web_port: 80", "web_port: !tpl '{{ get(vars, \"domain\") }}'", 1),
		}},
		{name: "arg-vars-item", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "path: !tpl /etc/web/{{ item }}.conf", "path: !expr '\"/etc/web/\" + vars[item]'", 1),
		}},
		{name: "when-untagged", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: vars.mail_server", 1),
		}},
		{name: "when-boolean", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: true", 1),
		}},
		{name: "loop-string", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: vars.web_sites", 1),
		}},
		{name: "loop-map", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "loop: !expr vars.web_sites", "loop: {a: b}", 1),
		}},
		{name: "loop-on-recipe-step", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: all\n    steps:\n      - recipe: web\n        loop: [a]\n",
		}},
		{name: "recipe-step-when", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: all\n    steps:\n      - recipe: web\n        when: !expr vars.mail_server\n",
		}},
		{name: "expr-syntax", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "when: !expr vars.mail_server", "when: !expr vars.mail_server ==", 1),
		}},
		{name: "tpl-syntax", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "{{ vars.web_title }}", "{{ vars.web_title ", 1),
		}},
		{name: "computed-arg-type", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: all\n    steps:\n      - file:\n          path: !expr host.name\n          mode: 0644\n          contnet: x\n",
		}},
		{name: "unknown-host-in-group", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "hosts: [mail.acme.com]", "hosts: [mail.acme.con]", 1),
		}},
		{name: "host-and-group-name", files: map[string]string{
			"inventories/test.yaml": inv + "  monitor.acme.com:\n    hosts: []\n",
		}},
		{name: "group-conflict", files: map[string]string{
			"inventories/test.yaml": inv + "  web:\n    hosts: [mail.acme.com]\n    user: deploy\n    vars:\n      web_sites: [c]\n",
		}},
		{name: "group-same-value", files: map[string]string{
			"inventories/test.yaml": inv + "  web:\n    hosts: [mail.acme.com]\n    vars:\n      web_sites: [a, b]\n",
		}},
		{name: "host-resolves-group-conflict", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "web_port: 8080", "web_port: 8080\n      web_sites: [z]", 1) +
				"  web:\n    hosts: [mail.acme.com]\n    vars:\n      web_sites: [c]\n",
		}},
		{name: "set-resolves-group-conflict", set: []string{"vars.web_sites=[q]"}, files: map[string]string{
			"inventories/test.yaml": inv + "  web:\n    hosts: [mail.acme.com]\n    vars:\n      web_sites: [c]\n",
		}},
		{name: "args-tagged", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: all\n    steps:\n      - file: !expr '{\"path\": \"/x\", \"source\": \"a\"}'\n",
		}},
		{name: "group-beats-all-no-merge", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "domain: acme.com", "domain: acme.com\n      web_sites: [x, y, z]\n      mail_server: {a: 1}", 1) +
				"  web:\n    hosts: [monitor.acme.com]\n    vars:\n      mail_server: {b: 2}\n",
		}},
		{name: "host-user-resolves-group-conflict", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "address: 192.0.2.10", "address: 192.0.2.10\n    user: own", 1) +
				"  web:\n    hosts: [mail.acme.com]\n    user: deploy\n",
		}},
		{name: "group-and-host-order", files: map[string]string{
			"inventories/test.yaml": inv + "  zeta:\n    hosts: [monitor.acme.com, mail.acme.com]\n  alpha:\n    hosts: [mail.acme.com]\n",
			"pipelines/site.yaml":   "stages:\n  - name: web\n    hosts: zeta\n    steps: []\n",
		}},
		{name: "nested-tag-in-inventory", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "web_sites: [a, b]", "web_sites: [a, !expr b]", 1),
		}},
		{name: "nested-tag-in-set", set: []string{"vars.admins=[!tpl x]"}},
		{name: "tpl-item-outside-loop", files: map[string]string{
			"recipes/web/recipe.yaml": strings.Replace(web, "content: !tpl \"{{ vars.web_title }}\\n\"", "content: !tpl \"{{ item }}\"", 1),
		}},
		{name: "unused-recipe-broken", files: map[string]string{
			"recipes/unused/recipe.yaml": "steps:\n  - fiel: {}\n",
		}},
		{name: "tag-in-inventory", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "web_port: 8080", "web_port: !expr 8080", 1),
		}},
		{name: "empty-group", files: map[string]string{
			"inventories/test.yaml": inv + "  empty:\n    hosts: []\n",
			"pipelines/site.yaml":   "stages:\n  - name: web\n    hosts: empty\n    steps: []\n",
		}},
		{name: "unknown-group", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: web\n    hosts: mial\n    steps: []\n",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProject(t, with(varsProject, tt.files))
			p, err := Load(t.Context(), dir, "", "site", tt.set, Keys{})
			got := ""
			if err != nil {
				got = err.Error() + "\n"
			} else {
				got = describeVars(p)
			}
			golden.Assert(t, filepath.Join("testdata", "vars", tt.name+".golden"), []byte(got))
		})
	}
}

// evalAll returns the evaluated module steps of every host, stage by stage.
func evalAll(t *testing.T, p *Project) string {
	t.Helper()
	var b strings.Builder
	envs := map[string]*Env{}
	for _, h := range p.Inventory.Hosts {
		env, err := p.Start(h, debian13, onDebian13(p))
		if err != nil {
			fmt.Fprintf(&b, "%s: %v\n", h.Name, err)
			continue
		}
		envs[h.Name] = env
	}
	for _, s := range p.Pipeline.Stages {
		for _, h := range s.Targets {
			env := envs[h.Name]
			if env == nil {
				continue
			}
			fmt.Fprintf(&b, "%s %s\n", h.Name, s.Name)
			for _, st := range s.Steps {
				todo := []Step{st}
				if st.Recipe != nil {
					ok, err := st.Runs(env)
					if err != nil {
						fmt.Fprintf(&b, "  error: %v\n", err)
						continue
					}
					if !ok {
						fmt.Fprintf(&b, "  recipe %s skipped\n", st.Recipe.Name)
						continue
					}
					todo = st.Recipe.Steps
				}
				for _, rs := range todo {
					steps, err := rs.Eval(env)
					if err != nil {
						fmt.Fprintf(&b, "  error: %v\n", err)
						continue
					}
					if steps == nil {
						fmt.Fprintf(&b, "  skipped at %s\n", rs.Pos)
					}
					for _, es := range steps {
						describeStep(&b, "  ", es)
					}
				}
			}
		}
	}
	return b.String()
}

// spec: Variables
func TestNumberTextWarning(t *testing.T) {
	read := "      - file:\n          path: /x\n          content: !expr 'string(vars.php_version)'\n"
	sources := []struct {
		name  string
		files map[string]string
		line  string
		col   int
	}{
		{"default", map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  php_version: V\n",
			"pipelines/site.yaml": stage(read),
		}, "winch.yaml:4:", 16},
		{"recipe default", map[string]string{
			"recipes/php/recipe.yaml": "vars:\n  php_version: V\nsteps:\n" + strings.ReplaceAll(read, "      - ", "  - "),
			"pipelines/site.yaml":     stage("      - recipe: php\n"),
		}, "recipes/php/recipe.yaml:2:", 16},
		{"recipe step", map[string]string{
			"recipes/php/recipe.yaml": "vars:\n  php_version: \"7\"\nsteps:\n" + strings.ReplaceAll(read, "      - ", "  - "),
			"pipelines/site.yaml":     stage("      - recipe: php\n        vars:\n          php_version: V\n"),
		}, "pipelines/site.yaml:7:", 24},
		{"group", map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    address: 192.0.2.1\ngroups:\n  all:\n    vars:\n      php_version: V\n",
			"pipelines/site.yaml":   stage(read),
		}, "inventories/test.yaml:7:", 20},
		{"host", map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    address: 192.0.2.1\n    vars:\n      php_version: V\n",
			"pipelines/site.yaml":   stage(read),
		}, "inventories/test.yaml:5:", 20},
	}
	values := []struct {
		value string
		col   int
		want  string
	}{
		{"8.0", 0, `vars.php_version: YAML reads 8.0 as 8; quote it: "8.0"`},
		{"3.10", 0, `vars.php_version: YAML reads 3.10 as 3.1; quote it: "3.10"`},
		{"1e3", 0, `vars.php_version: YAML reads 1e3 as 1000; quote it: "1e3"`},
		{"0123", 0, `vars.php_version: YAML reads 0123 as 123; quote it: "0123"`},
		{"[8, 1.10]", 4, `vars.php_version: YAML reads 1.10 as 1.1; quote it: "1.10"`},
		{"[&x 8.0, *x]", 1, `vars.php_version: YAML reads 8.0 as 8; quote it: "8.0"`},
		{"8", 0, ""},
		{"8.5", 0, ""},
		{".inf", 0, ""},
		{"[.nan, -.inf]", 0, ""},
		{"true", 0, ""},
		{`"60"`, 0, ""},
		{`"8.0"`, 0, ""},
	}
	for _, s := range sources {
		for _, v := range values {
			t.Run(s.name+"/"+v.value, func(t *testing.T) {
				files := maps.Clone(s.files)
				for name, content := range files {
					files[name] = strings.ReplaceAll(content, "php_version: V", "php_version: "+v.value)
				}
				dir := writeProject(t, files)
				p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
				if err != nil {
					t.Fatal(err)
				}
				warnings, err := Validate(dir, "", nil)
				if err != nil {
					t.Fatal(err)
				}
				want := ""
				if v.want != "" {
					want = fmt.Sprintf("%s%d: %s", s.line, s.col+v.col, v.want)
				}
				for what, ws := range map[string][]*yamlx.Error{"Load": p.Warnings, "Validate": warnings} {
					var got string
					if len(ws) > 0 {
						got = ws[0].Error()
					}
					if len(ws) > 1 || got != want {
						t.Errorf("%s warnings = %v, want %q", what, ws, want)
					}
				}
			})
		}
	}
}

// spec: Variables/Sources
func TestSetValues(t *testing.T) {
	tests := []struct {
		set     string
		want    any
		wantErr string
	}{
		{set: "Hello # world", wantErr: `--set vars.domain=Hello # world: YAML drops the comment; quote it: --set 'vars.domain="Hello # world"'`},
		{set: "[a, b] # c", wantErr: `--set vars.domain=[a, b] # c: YAML drops the comment; quote it: --set 'vars.domain="[a, b] # c"'`},
		{set: "8.0", wantErr: `--set vars.domain=8.0: YAML reads 8.0 as 8; quote it: --set 'vars.domain="8.0"'`},
		{set: "1.10", wantErr: `--set vars.domain=1.10: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain="1.10"'`},
		{set: "0123", wantErr: `--set vars.domain=0123: YAML reads 0123 as 123; quote it: --set 'vars.domain="0123"'`},
		{set: "[1, 1.10]", wantErr: `--set vars.domain=[1, 1.10]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[1, "1.10"]'`},
		{set: "[1,\n 1.10]", wantErr: "--set vars.domain=[1,\n 1.10]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[1,\n \"1.10\"]'"},
		{set: "[1.10, 1.10]", wantErr: `--set vars.domain=[1.10, 1.10]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=["1.10", "1.10"]'`},
		{set: "[{a: 1.10}, {b: 08}]", wantErr: `--set vars.domain=[{a: 1.10}, {b: 08}]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[{a: "1.10"}, {b: "08"}]'`},
		{set: "[&a 1.10, *a]", wantErr: `--set vars.domain=[&a 1.10, *a]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[&a "1.10", *a]'`},
		{set: "99999999999999999999", wantErr: `--set vars.domain=99999999999999999999: the integer 99999999999999999999 is out of range (-9223372036854775808 to 9223372036854775807); quote it: --set 'vars.domain="99999999999999999999"'`},
		{set: "!foo", wantErr: `--set vars.domain=!foo: unknown tag; quote it: --set 'vars.domain="!foo"'`},
		{set: "[é, 1.10]", wantErr: `--set vars.domain=[é, 1.10]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[é, "1.10"]'`},
		{set: "a: b", wantErr: `--set vars.domain=a: b: YAML reads a map; quote it: --set 'vars.domain="a: b"'`},
		{set: `"8.0" # x`, wantErr: `--set vars.domain="8.0" # x: YAML drops the comment; quote it: --set 'vars.domain="\"8.0\" # x"'`},
		{set: "it's # x", wantErr: `--set vars.domain=it's # x: YAML drops the comment; quote it: --set 'vars.domain="it'\''s # x"'`},
		{set: "#tag", wantErr: `--set vars.domain=#tag: YAML reads null; quote it: --set 'vars.domain="#tag"'`},
		{set: "null", wantErr: `--set vars.domain=null: YAML reads null; quote it: --set 'vars.domain="null"'`},
		{set: "Hello\nWorld", wantErr: "--set vars.domain=Hello\nWorld: YAML changes the text; quote it: --set 'vars.domain=\"Hello\\nWorld\"'"},
		{set: "|", wantErr: `--set vars.domain=|: YAML changes the text; quote it: --set 'vars.domain="|"'`},
		{set: "-", wantErr: `--set vars.domain=-: YAML changes the text; quote it: --set 'vars.domain="-"'`},
		{set: "Hello ", wantErr: `--set vars.domain=Hello : YAML changes the text; quote it: --set 'vars.domain="Hello "'`},
		{set: "[{a: 1.10}]", wantErr: `--set vars.domain=[{a: 1.10}]: YAML reads 1.10 as 1.1; quote it: --set 'vars.domain=[{a: "1.10"}]'`},
		{set: "0x1F", wantErr: `--set vars.domain=0x1F: YAML reads 0x1F as 31; quote it: --set 'vars.domain="0x1F"'`},
		{set: "1e3", wantErr: `--set vars.domain=1e3: YAML reads 1e3 as 1000; quote it: --set 'vars.domain="1e3"'`},
		{set: "+5", wantErr: `--set vars.domain=+5: YAML reads +5 as 5; quote it: --set 'vars.domain="+5"'`},
		{set: `"Hello\nWorld"`, want: "Hello\nWorld"},
		{set: `"-"`, want: "-"},
		{set: "false", want: false},
		{set: `"Hello # world"`, want: "Hello # world"},
		{set: `"8.0"`, want: "8.0"},
		{set: `'1.10'`, want: "1.10"},
		{set: `"0123"`, want: "0123"},
		{set: `"a: b"`, want: "a: b"},
		{set: "Hello#world", want: "Hello#world"},
		{set: "8", want: 8},
		{set: "-3", want: -3},
		{set: "1.5", want: 1.5},
		{set: "-.inf", want: math.Inf(-1)},
		{set: "true", want: true},
		{set: "[a, 2]", want: []any{"a", 2}},
	}
	for _, tt := range tests {
		t.Run(tt.set, func(t *testing.T) {
			p, err := Load(t.Context(), writeProject(t, varsProject), "", "site", []string{"vars.domain=" + tt.set}, Keys{})
			if tt.wantErr != "" {
				if err == nil || err.Error() != tt.wantErr {
					t.Fatalf("error %v, want %q", err, tt.wantErr)
				}
				_, fix, _ := strings.Cut(tt.wantErr, "; quote it: ")
				args := shellWords(t, fix)
				if len(args) != 2 || args[0] != "--set" {
					t.Fatalf("the fix gives the words %q", args)
				}
				if _, err := Load(t.Context(), writeProject(t, varsProject), "", "site", []string{args[1]}, Keys{}); err != nil {
					t.Errorf("the fix: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := p.Inventory.Hosts[0].Vars["domain"]; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("value %#v, want %#v", got, tt.want)
			}
		})
	}
}

// shellWords returns the words that sh makes of line.
func shellWords(t *testing.T, line string) []string {
	t.Helper()
	out, err := exec.Command("sh", "-c", `printf '%s\000' `+line).Output()
	if err != nil {
		t.Fatalf("sh -c %q: %v", line, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\000"), "\000")
}

// spec: Templates and expressions/Data; Variables; Variables/Sources; Steps; Inventory
func TestEval(t *testing.T) {
	tests := []struct {
		name  string
		set   []string
		files map[string]string
	}{
		{name: "two-hosts"},
		{name: "set", set: []string{"vars.web_sites=[x]", "vars.web_port=9000"}},
		{name: "expr-snippet", files: map[string]string{
			"pipelines/site.yaml": strings.Replace(varsProject["pipelines/site.yaml"], "'len(host.groups) > 1'", "'host.groups[1] == \"mail\"'", 1),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, err := Load(t.Context(), writeProject(t, with(varsProject, tt.files)), "", "site", tt.set, Keys{})
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, filepath.Join("testdata", "eval", tt.name+".golden"), []byte(evalAll(t, p)))
		})
	}
}

// evalOne loads a project with one stage step and returns the content of the
// first evaluated step on host web1, or the error.
func evalOne(t *testing.T, vars, step string, files map[string]string) string {
	t.Helper()
	all := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nvars:\n" + vars,
		"inventories/test.yaml": "hosts:\n  web1:\n    address: 192.0.2.1\n",
		"pipelines/site.yaml":   stage("      - recipe: r\n"),
		"recipes/r/recipe.yaml": recipe(step),
	}
	for k, v := range files {
		all[k] = v
	}
	p, err := Load(t.Context(), writeProject(t, all), "", "site", nil, Keys{})
	if err != nil {
		return "load error: " + err.Error()
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		return "error: " + err.Error()
	}
	steps, err := p.Pipeline.Stages[0].Steps[0].Recipe.Steps[0].Eval(env)
	if err != nil {
		return "error: " + err.Error()
	}
	if len(steps) == 0 {
		return "no steps"
	}
	switch a := steps[0].Args.(type) {
	case *module.File:
		return string(a.Data)
	case *module.Unit:
		return string(a.Data)
	}
	return "no error"
}

const valueVars = `  early: !expr 'vars.late + 1'
  late: 2
  f: 8.0
  f2: 8.5
  i: 80
  b: true
  l: [a, b]
  ports: [22, 25]
  m: {k: v, a: 1}
  s: "yes"
  nothing: !expr vars.m.nope
`

// spec: Templates and expressions/Data; Templates and expressions/Functions; Variables
func TestValues(t *testing.T) {
	tests := []struct {
		name string
		text string
		want string
	}{
		{"float", "{{ vars.f }} {{ vars.f2 }}", "8 8.5"},
		{"int and bool", "{{ vars.i }} {{ vars.b }}", "80 true"},
		{"list and map", "{{ vars.l }} {{ vars.m }}", `["a","b"] {"a":1,"k":"v"}`},
		{"join", "{{ join(vars.l, \", \") }}|{{ join(map(vars.ports, string(#)), \",\") }}", "a, b|22,25"},
		{"has", "{{ \"a\" in vars.l }} {{ \"z\" in vars.l }} {{ 22 in vars.ports }}", "true false true"},
		{"host groups", "{{ host.groups }}", `["all"]`},
		{"host vars", "{{ host.vars.i }} {{ host.address }}", "80 192.0.2.1"},
		{"has keeps types", "{{ \"22\" in vars.ports }}", "false"},
		{"facts", "{{ facts.os.id }} {{ facts.os.version }} {{ facts.os.codename }} {{ facts.os.arch }}", "debian 13 trixie amd64"},
		{"missing key", "{{ vars.m.nope }}", "error: recipes/r/templates/t.tmpl:1:4: the expression gave null\n | {{ vars.m.nope }}\n | ...^"},
		{"variable without a value", "{{ vars.nothing }}", "error: recipes/r/templates/t.tmpl:1:4: the expression gave null\n | {{ vars.nothing }}\n | ...^"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, valueVars, "  - file:\n      path: /a\n      template: templates/t.tmpl\n",
				map[string]string{"recipes/r/templates/t.tmpl": tt.text})
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Templates and expressions/Functions
func TestQuote(t *testing.T) {
	values := []string{"", "a b", "it's", "''", "x; echo pwned", "a\nb", "$HOME $(id) `id`", `\ "`}
	for _, v := range values {
		vars := "  v: " + strconv.Quote(v) + "\n"
		for kind, content := range map[string]string{
			"tpl":  `!tpl "printf %s {{ quote(vars.v) }}"`,
			"expr": `!expr '"printf %s " + quote(vars.v)'`,
		} {
			t.Run(fmt.Sprintf("%s %q", kind, v), func(t *testing.T) {
				cmd := evalOne(t, vars, "  - file:\n      path: /a\n      content: "+content+"\n", nil)
				if strings.HasPrefix(cmd, "error: ") || strings.HasPrefix(cmd, "load error: ") {
					t.Fatal(cmd)
				}
				out, err := exec.Command("sh", "-c", cmd).Output()
				if err != nil {
					t.Fatalf("sh -c %q: %v", cmd, err)
				}
				if string(out) != v {
					t.Errorf("sh -c %q\ngot  %q\nwant %q", cmd, out, v)
				}
			})
		}
	}
}

// spec: CLI/Messages; Templates and expressions
func TestExprTypeError(t *testing.T) {
	got := evalOne(t, "  port: 80\n", "  - file:\n      path: /a\n      content: !expr vars.port\n", nil)
	want := "error: recipes/r/recipe.yaml:4:16: content: expected a string, got the integer 80; use string(...) in the expression to make it a string"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := evalOne(t, "  port: 80\n", "  - file:\n      path: /a\n      content: !expr string(vars.port)\n", nil); got != "80" {
		t.Errorf("the fix gives %q", got)
	}
	got = evalOne(t, "  minutes: 2\n", "  - cmd:\n      command: x\n      timeout: !expr vars.minutes * 60 / 2\n", nil)
	want = "error: recipes/r/recipe.yaml:4:16: timeout: expected an integer, got the number 60; use int(...) in the expression to make it an integer"
	if got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := evalOne(t, "  minutes: 2\n", "  - cmd:\n      command: x\n      timeout: !expr int(vars.minutes * 60 / 2)\n", nil); got != "no error" {
		t.Errorf("the fix gives %q", got)
	}
}

// spec: CLI/Messages; Templates and expressions
func TestHabitHints(t *testing.T) {
	tests := []struct {
		name, step string
		files      map[string]string
		want       string
		// fix is the step that follows the hint, with fixVars and
		// fixFiles.
		fix      string
		fixVars  string
		fixFiles map[string]string
	}{
		{
			name: "now in a template",
			step: "  - file:\n      path: /a\n      content: !tpl \"{{ now }}\"\n",
			want: "load error: recipes/r/recipe.yaml:4:16: now() is not allowed\n | {{ now }}\n | ...^",
		},
		{
			name: "now without a call",
			step: "  - file:\n      path: /a\n      content: !expr 'string(now)'\n",
			want: "load error: recipes/r/recipe.yaml:4:16: now() is not allowed\n | string(now)\n | .......^",
		},
		{
			name: "toJSON in a template",
			step: "  - file:\n      path: /a\n      content: !tpl \"{{ toJSON(vars.m) }}\"\n",
			want: "load error: recipes/r/recipe.yaml:4:16: unknown name \"toJSON\"; use json\n | {{ toJSON(vars.m) }}\n | ...^",
		},
		{
			name: "colon that is not after a map key",
			step: "  - file:\n      path: /a\n      content: !expr 'vars.a : 1'\n",
			want: "load error: recipes/r/recipe.yaml:4:16: unexpected token Operator(\":\")\n | vars.a : 1\n | .......^",
		},
		{
			name: "map literal with a non-ASCII key",
			step: "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, {größe: .a}))'\n",
			want: "load error: recipes/r/recipe.yaml:4:16: unexpected token Operator(\":\"); put a map in parentheses: map(list, ({key: .x}))\n | json(map(vars.l, {größe: .a}))\n | .......................^",
			fix:  "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, ({größe: .a})))'\n",
		},
		{
			name: "map literal with a backtick key",
			step: "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, {`k`: .a}))'\n",
			want: "load error: recipes/r/recipe.yaml:4:16: unexpected token Operator(\":\"); put a map in parentheses: map(list, ({key: .x}))\n | json(map(vars.l, {`k`: .a}))\n | .....................^",
			fix:  "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, ({`k`: .a})))'\n",
		},
		{
			name: "map literal in a predicate",
			step: "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, {name: .a}))'\n",
			want: "load error: recipes/r/recipe.yaml:4:16: unexpected token Operator(\":\"); put a map in parentheses: map(list, ({key: .x}))\n | json(map(vars.l, {name: .a}))\n | ......................^",
			fix:  "  - file:\n      path: /a\n      content: !expr 'json(map(vars.l, ({name: .a})))'\n",
		},
	}
	const vars = "  m: {b: 1}\n  l: [{a: x}]\n"
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := evalOne(t, vars, tt.step, tt.files); got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			if tt.fix == "" && tt.fixFiles == nil {
				return
			}
			step := tt.fix
			if step == "" {
				step = tt.step
			}
			if got := evalOne(t, vars+tt.fixVars, step, tt.fixFiles); strings.Contains(got, "error: ") {
				t.Errorf("the fix gives %q", got)
			}
		})
	}
}

// spec: Templates and expressions/Functions
func TestSQLQuote(t *testing.T) {
	tests := []struct{ value, want string }{
		{"", "''"},
		{"secret", "'secret'"},
		{"it's", "'it''s'"},
		{`a\b`, `'a\\b'`},
		{`\'`, `'\\'''`},
		{"a\nb", "'a\nb'"},
	}
	for _, tt := range tests {
		vars := "  v: " + strconv.Quote(tt.value) + "\n"
		for kind, content := range map[string]string{
			"tpl":  `!tpl "{{ sqlquote(vars.v) }}"`,
			"expr": `!expr sqlquote(vars.v)`,
		} {
			t.Run(fmt.Sprintf("%s %q", kind, tt.value), func(t *testing.T) {
				got := evalOne(t, vars, "  - file:\n      path: /a\n      content: "+content+"\n", nil)
				if got != tt.want {
					t.Errorf("got  %q\nwant %q", got, tt.want)
				}
			})
		}
	}
}

// spec: Templates and expressions/Functions
func TestJSON(t *testing.T) {
	tests := []struct{ value, want string }{
		{`""`, `""`},
		{`plain`, `"plain"`},
		{`'say "hi"'`, `"say \"hi\""`},
		{`'a\b'`, `"a\\b"`},
		{`"a\nb\r\tc"`, `"a\nb\r\tc"`},
		{`"\x01\x1f\x7f\u0085"`, `"\u0001\u001f\u007f\u0085"`},
		{`"\u2028\u2029"`, `"\u2028\u2029"`},
		{`"\uFFFE\uFFFF"`, `"\ufffe\uffff"`},
		{`grüße 日本`, `"grüße 日本"`},
		{`"<a&b> it's / ok"`, `"<a&b> it's / ok"`},
		{`80`, `80`},
		{`8.5`, `8.5`},
		{`true`, `true`},
		{`[a, 1, "x\"y", [], {}]`, `["a",1,"x\"y",[],{}]`},
		{`{b: [1, 2], a: {"k\n": "v\\"}, "ü": null}`, `{"a":{"k\n":"v\\"},"b":[1,2],"ü":null}`},
	}
	for _, tt := range tests {
		vars := "  v: " + tt.value + "\n"
		var want any
		if err := yaml.Unmarshal([]byte(tt.value), &want); err != nil {
			t.Fatal(err)
		}
		for kind, content := range map[string]string{
			"tpl":  `!tpl "{{ json(vars.v) }}"`,
			"expr": `!expr json(vars.v)`,
		} {
			t.Run(fmt.Sprintf("%s %s", kind, tt.value), func(t *testing.T) {
				got := evalOne(t, vars, "  - file:\n      path: /a\n      content: "+content+"\n", nil)
				if got != tt.want {
					t.Fatalf("got  %s\nwant %s", got, tt.want)
				}
				var fromJSON, fromYAML any
				if err := json.Unmarshal([]byte(got), &fromJSON); err != nil {
					t.Fatalf("not JSON: %v", err)
				}
				if err := yaml.Unmarshal([]byte(got), &fromYAML); err != nil {
					t.Fatalf("not YAML: %v", err)
				}
				if !reflect.DeepEqual(fromYAML, want) {
					t.Errorf("YAML reads %#v, want %#v", fromYAML, want)
				}
			})
		}
	}
}

// spec: Templates and expressions/Functions
func TestGet(t *testing.T) {
	const vars = "  peers:\n    - {name: a}\n    - {name: b, endpoint: \"192.0.2.2:51820\"}\n  l: [a]\n"
	tests := []struct{ name, text, want string }{
		{"optional key", `{{ for peer in vars.peers }}{{ peer.name }}{{ if get(peer, "endpoint") != nil }} {{ get(peer, "endpoint") }}{{ end }};{{ end }}`, "a;b 192.0.2.2:51820;"},
		{"missing key prints null", `{{ for peer in vars.peers }}{{ get(peer, "endpoint") }}{{ end }}`,
			"error: recipes/r/recipe.yaml:4:16: content: the expression gave null\n | {{ for peer in vars.peers }}{{ get(peer, \"endpoint\") }}{{ end }}\n | ...............................^"},
		{"not a map", `{{ get(vars.l, "endpoint") }}`,
			"error: recipes/r/recipe.yaml:4:16: content: get: a list takes a number, got the string \"endpoint\"\n | {{ get(vars.l, \"endpoint\") }}\n | ...^"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, vars, "  - file:\n      path: /a\n      content: !tpl '"+tt.text+"'\n", nil)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Templates and expressions/When they run
func TestGetTypedValueLoadError(t *testing.T) {
	for _, text := range []string{`get(host, "name")`, `get(facts, "os")`, `get(facts.os, "id")`} {
		t.Run(text, func(t *testing.T) {
			got := evalOne(t, valueVars, "  - file:\n      path: /a\n      content: !expr '"+strings.ReplaceAll(text, "'", "''")+"'\n", nil)
			if !strings.HasPrefix(got, "load error: ") || strings.Contains(got, "a read of vars") {
				t.Errorf("got %q, want a load error about the type", got)
			}
		})
	}
}

// spec: Templates and expressions; Templates and expressions/Data
func TestExprValues(t *testing.T) {
	tests := []struct {
		name string
		expr string
		want string
	}{
		{"keys are sorted", `join(keys(vars.m), ",")`, "a,k"},
		{"values follow the keys", `join(map(values(vars.m), string(#)), ",")`, "1,v"},
		{"missing key is nil", `vars.m.nope == nil ? "nil" : "set"`, "nil"},
		{"pairs follow the keys", `join(map(toPairs(vars.m), #[0] + "=" + string(#[1])), ",")`, "a=1,k=v"},
		{"no value is nil", `vars.nothing == nil ? "nil" : "set"`, "nil"},
		{"types", `string(vars.i + 1) + string(vars.f2) + string(vars.b)`, "818.5true"},
		{"host", `host.name + " " + host.short + " " + host.address + " " + join(host.groups, ",") + " " + string(host.vars.i)`, "web1 web1 192.0.2.1 all 80"},
		{"defaults in dependency order", `string(vars.early)`, "3"},
		{"facts", `facts.os.id + " " + facts.os.version + " " + facts.os.codename + " " + facts.os.arch`, "debian 13 trixie amd64"},
		{"join of numbers", `join(vars.ports, ", ")`, "22, 25"},
		{"join of strings and numbers", `join(["a", vars.i, vars.f2], " ")`, "a 80 8.5"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, valueVars, "  - file:\n      path: /a\n      content: !expr '"+strings.ReplaceAll(tt.expr, "'", "''")+"'\n", nil)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Templates and expressions/When they run; Steps; Modules/file, dir, link
func TestEvalErrors(t *testing.T) {
	tests := []struct {
		name  string
		vars  string
		step  string
		files map[string]string
		want  string
	}{
		{name: "when is a string", step: "  - file:\n      path: /a\n      content: x\n    when: !expr vars.s\n",
			want: `error: recipes/r/recipe.yaml:5:11: when: expected true or false, got the string "yes"`},
		{name: "when is false", step: "  - file:\n      path: /a\n      content: !expr 1 + vars.s\n    when: !expr vars.s == \"no\"\n",
			want: "no steps"},
		{name: "loop is nil", step: "  - file:\n      path: /a\n      content: x\n    loop: !expr vars.m.nope\n",
			want: "error: recipes/r/recipe.yaml:5:11: loop: expected a list, got null"},
		{name: "loop is a map", step: "  - file:\n      path: /a\n      content: x\n    loop: !expr vars.m\n",
			want: "error: recipes/r/recipe.yaml:5:11: loop: expected a list, got a map"},
		{name: "empty loop", step: "  - file:\n      path: /a\n      content: x\n    loop: []\n",
			want: "no steps"},
		{name: "path not absolute", step: "  - file:\n      path: !tpl '{{ vars.s }}'\n      content: x\n",
			want: "error: recipes/r/recipe.yaml:3:13: path: must be an absolute path"},
		{name: "path not clean", step: "  - file:\n      path: !tpl '/etc/{{ vars.s }}/'\n      content: x\n",
			want: `error: recipes/r/recipe.yaml:3:13: path: must be a clean path, such as "/etc/yes"`},
		{name: "control character in a computed path", step: "  - file:\n      path: !tpl \"/etc/{{ vars.s }}\\n\"\n      content: x\n",
			want: "error: recipes/r/recipe.yaml:3:13: path: has a control character"},
		{name: "content not a string", step: "  - file:\n      path: /a\n      content: !expr vars.l\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: expected a string, got a list"},
		{name: "expression fails", step: "  - file:\n      path: /a\n      content: !expr 1 + vars.s\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: + cannot take a number and a string\n | 1 + vars.s\n | ..^"},
		{name: "quote of a number", step: "  - file:\n      path: /a\n      content: !expr quote(vars.i)\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: quote: the integer 80 is not a string\n | quote(vars.i)\n | ^"},
		{name: "sqlquote of a number", step: "  - file:\n      path: /a\n      content: !expr sqlquote(vars.i)\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: sqlquote: the integer 80 is not a string\n | sqlquote(vars.i)\n | ^"},
		{name: "join of a map", step: "  - file:\n      path: /a\n      content: !expr 'join([\"a\", 1, vars.m], \",\")'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: join: the element at index 2 is a map\n | join([\"a\", 1, vars.m], \",\")\n | ^"},
		{name: "get of a map with a number", step: "  - file:\n      path: /a\n      content: !expr 'get(vars.m, 1)'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: get: a map takes a string, got the integer 1\n | get(vars.m, 1)\n | ^"},
		{name: "get of a typed list with a string", step: "  - file:\n      path: /a\n      content: !expr 'get(host.groups, vars.s)'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: get: a list takes a number, got the string \"yes\"\n | get(host.groups, vars.s)\n | ^"},
		{name: "get of a map literal with a number", step: "  - file:\n      path: /a\n      content: !expr 'get({\"a\": 1}, vars.i)'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: get: a map takes a string, got the integer 80\n | get({\"a\": 1}, vars.i)\n | ^"},
		{name: "join of a boolean", step: "  - file:\n      path: /a\n      content: !expr 'join([true], \",\")'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: join: the element at index 0 is the boolean true\n | join([true], \",\")\n | ^"},
		{name: "join with a number separator", step: "  - file:\n      path: /a\n      content: !expr 'join(vars.l, vars.i)'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: join: the separator must be a string, got the integer 80\n | join(vars.l, vars.i)\n | ^"},
		{name: "join with a constant number separator", step: "  - file:\n      path: /a\n      content: !expr 'join(vars.l, 1)'\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: join: the separator must be a string, got the integer 1\n | join(vars.l, 1)\n | ^"},
		{name: "json of infinity", vars: "  inf: .inf\n", step: "  - file:\n      path: /a\n      content: !expr json(vars.inf)\n",
			want: "error: recipes/r/recipe.yaml:4:16: content: json: unsupported value: +Inf\n | json(vars.inf)\n | ^"},
		{name: "default fails", vars: "  bad: !expr 1 + vars.s\n", step: "  - file:\n      path: /a\n      content: !expr vars.bad\n",
			want: "error: winch.yaml:15:8: vars.bad: + cannot take a number and a string\n | 1 + vars.s\n | ..^"},
		{name: "when fails before a default", vars: "  bad: !expr 1 + vars.s\n", step: "  - file:\n      path: /a\n      content: !expr vars.bad\n    when: !expr 'vars.l[5] == \"x\"'\n",
			want: "error: recipes/r/recipe.yaml:5:11: when: index out of range: 5 (array length is 2)\n | vars.l[5] == \"x\"\n | ......^"},
		{name: "computed template", step: "  - file:\n      path: /a\n      template: !tpl 'templates/{{ vars.s }}.tmpl'\n",
			files: map[string]string{"recipes/r/templates/yes.tmpl": "{{ vars.i }}"},
			want:  "80"},
		{name: "missing computed template", step: "  - file:\n      path: /a\n      template: !tpl 'templates/{{ vars.i }}.tmpl'\n",
			files: map[string]string{"recipes/r/templates/yes.tmpl": "x"},
			want:  "error: recipes/r/recipe.yaml:4:17: template: recipes/r/templates/80.tmpl does not exist"},
		{name: "computed source", step: "  - file:\n      path: /a\n      source: !expr item\n    loop: [files/a.txt]\n",
			files: map[string]string{"recipes/r/files/a.txt": "A\n"},
			want:  "A\n"},
		{name: "missing computed source", step: "  - file:\n      path: /a\n      source: !tpl 'files/{{ vars.s }}'\n",
			want: "error: recipes/r/recipe.yaml:4:15: source: recipes/r/files/yes does not exist"},
		{name: "missing template beside a computed path", step: "  - file:\n      path: !tpl /etc/{{ vars.s }}\n      template: templates/htp.conf\n",
			want: "load error: recipes/r/recipe.yaml:4:17: template: recipes/r/templates/htp.conf does not exist"},
		{name: "missing source beside a computed path", step: "  - file:\n      path: !tpl /etc/{{ vars.s }}\n      source: files/nothere.txt\n",
			want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/files/nothere.txt does not exist"},
		{name: "missing unit source beside a computed name", step: "  - unit:\n      name: !tpl '{{ vars.s }}.service'\n      source: files/nothere.service\n",
			want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/files/nothere.service does not exist"},
		{name: "template reads item beside a computed path", step: "  - file:\n      path: !tpl /etc/{{ vars.s }}\n      template: templates/t.tmpl\n",
			files: map[string]string{"recipes/r/templates/t.tmpl": "{{ item }}"},
			want:  "load error: recipes/r/recipe.yaml:4:17: template: recipes/r/templates/t.tmpl reads item; item is defined only in a step with loop"},
		{name: "computed unit content", step: "  - unit:\n      name: a.service\n      content: !tpl '{{ vars.s }}'\n",
			want: "yes"},
		{name: "computed unit source", step: "  - unit:\n      name: !tpl '{{ vars.s }}.service'\n      source: files/a.service\n",
			files: map[string]string{"recipes/r/files/a.service": "[Unit]\n"},
			want:  "[Unit]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, valueVars+tt.vars, tt.step, tt.files)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Templates and expressions/Data
func TestArgNull(t *testing.T) {
	tests := []struct {
		name string
		step string
		want string
	}{
		{name: "service running", step: "  - service:\n      name: app\n      enabled: true\n      running: !expr vars.m.runing\n",
			want: "error: recipes/r/recipe.yaml:5:16: running: null is not a value"},
		{name: "pointer", step: "  - file:\n      path: /a\n      content: x\n      validate: !expr vars.nothing\n",
			want: "error: recipes/r/recipe.yaml:5:17: validate: null is not a value"},
		{name: "string", step: "  - file:\n      path: !expr vars.nothing\n      content: x\n",
			want: "error: recipes/r/recipe.yaml:3:13: path: null is not a value"},
		{name: "list", step: "  - user:\n      name: a\n      authorized_keys: !expr vars.nothing\n",
			want: "error: recipes/r/recipe.yaml:4:24: authorized_keys: null is not a value"},
		{name: "list element", step: "  - pkg:\n      name: [a, !expr vars.nothing]\n",
			want: "error: recipes/r/recipe.yaml:3:17: name: null is not a value"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, valueVars, tt.step, nil)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Templates and expressions/Data
func TestTemplateNull(t *testing.T) {
	const vars = "  nm: {k: null, d: {j: null}}\n  nl: [a, null]\n"
	tests := []struct {
		name string
		text string
		// want is the content, or the error without the position.
		want string
		// col is the column of the error in the template file.
		col int
	}{
		{"depth 0", "{{ for x in vars.nl }}{{ x }}{{ end }}", "the expression gave null", 26},
		{"depth 1", "{{ vars.nm.k }}", "the expression gave null", 4},
		{"depth 1 list", "{{ vars.nl[1] }}", "the expression gave null", 4},
		{"depth 2", "{{ vars.nm.d.j }}", "the expression gave null", 4},
		{"join", "{{ join(vars.nl, \",\") }}", "join: the element at index 1 is null", 4},
		{"condition", "{{ if vars.nm.k != nil }}set{{ else }}null{{ end }}", "null", 0},
	}
	for _, tt := range tests {
		t.Run(tt.name+" file", func(t *testing.T) {
			got := evalOne(t, vars, "  - file:\n      path: /a\n      template: templates/t.tmpl\n",
				map[string]string{"recipes/r/templates/t.tmpl": tt.text})
			want := tt.want
			if tt.col > 0 {
				want = fmt.Sprintf("error: recipes/r/templates/t.tmpl:1:%d: %s\n | %s\n | %s^", tt.col, tt.want, tt.text, strings.Repeat(".", tt.col-1))
			}
			if got != want {
				t.Errorf("got  %q\nwant %q", got, want)
			}
		})
		t.Run(tt.name+" tpl", func(t *testing.T) {
			got := evalOne(t, vars, "  - file:\n      path: /a\n      content: !tpl '"+tt.text+"'\n", nil)
			want := tt.want
			if tt.col > 0 {
				want = fmt.Sprintf("error: recipes/r/recipe.yaml:4:16: content: %s\n | %s\n | %s^", tt.want, tt.text, strings.Repeat(".", tt.col-1))
			}
			if got != want {
				t.Errorf("got  %q\nwant %q", got, want)
			}
		})
	}
}

// spec: Steps
func TestLoopNull(t *testing.T) {
	tests := []struct {
		name string
		loop string
		want string
	}{
		{"literal", "[a, null]", "error: recipes/r/recipe.yaml:5:15: loop: element 2 is null"},
		{"expression", "!expr vars.nl", "error: recipes/r/recipe.yaml:5:11: loop: element 2 is null"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := evalOne(t, "  nl: [a, null]\n", "  - file:\n      path: !tpl '/srv/{{ item }}'\n      content: x\n    loop: "+tt.loop+"\n", nil)
			if got != tt.want {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: Recipes (require); CLI/Messages
func TestRecipeCheckShowsTheFactsItReads(t *testing.T) {
	const host = `the host has os.id "debian", os.version "13", os.codename "trixie"`
	for text, want := range map[string]string{
		`facts.os.id == "ubuntu"`:  host,
		`facts.os.arch == "arm64"`: host + `, os.arch "amd64"`,
		`facts.reboot_required`:    host + ", reboot_required false",
	} {
		n, err := yamlx.Parse("r.yaml", []byte("!expr '"+text+"'\n"))
		if err != nil {
			t.Fatal(err)
		}
		req, err := compileRequire(n)
		if err != nil {
			t.Fatal(err)
		}
		r := &Recipe{Name: "r", Require: []Require{req}}
		if err := r.Check(debian13); err == nil || !strings.HasSuffix(err.Error(), "; "+want) {
			t.Errorf("%s: error = %v, want it to end with %q", text, err, want)
		}
	}
}

// spec: Variables ("unless when skips the recipe step there"); Running a pipeline/Plan
func TestStartRecipeWhen(t *testing.T) {
	files := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nvars:\n  on: false\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n  web2:\n    vars:\n      on: true\n",
		"pipelines/site.yaml": `stages:
  - name: web
    hosts: all
    steps:
      - recipe: r
        when: !expr vars.on
`,
		"recipes/r/recipe.yaml": "require:\n  - !expr 'facts.os.id == \"ubuntu\"'\nsteps: []\n",
	}
	p, err := Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range p.Inventory.Hosts {
		_, err := p.Start(h, debian13, onDebian13(p))
		got = append(got, fmt.Sprintf("%s: %v", h.Name, err))
	}
	want := []string{
		"web1: <nil>",
		`web2: recipes/r/recipe.yaml:2:5: recipe r requires facts.os.id == "ubuntu"; the host has os.id "debian", os.version "13", os.codename "trixie"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	files["recipes/r/recipe.yaml"] = "steps:\n  - file:\n      path: /x\n      content: !expr vars.r_x\n"
	files["inventories/test.yaml"] = "hosts:\n  web1: {}\n  web2:\n    vars:\n      on: true\n  web3:\n    vars:\n      on: true\n      r_x: a\n"
	p, err = Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 2} {
		if _, err := p.Start(p.Inventory.Hosts[i], debian13, onDebian13(p)); err != nil {
			t.Errorf("%s: %v", p.Inventory.Hosts[i].Name, err)
		}
	}
	_, err = p.Start(p.Inventory.Hosts[1], debian13, onDebian13(p))
	if want := `recipes/r/recipe.yaml:2:5: vars.r_x has no value on host web2; set it in the inventory for this host, or give it a default`; err == nil || err.Error() != want {
		t.Errorf("web2: got %v, want %s", err, want)
	}
}

// spec: Variables ("A host evaluates only the defaults that it uses")
func TestStartOnlyRunningDefaults(t *testing.T) {
	files := map[string]string{
		"winch.yaml": "name: acme\ninventory: test\nvars:\n  site_title: !expr 'upper(vars.tools_a)'\n",
		"inventories/test.yaml": `hosts:
  web1: {}
  mail1:
    vars:
      postfix_domain: acme.com
`,
		"recipes/web/recipe.yaml":         "vars:\n  web_name: !expr host.name\nsteps:\n  - file:\n      path: !expr '\"/etc/motd-\" + vars.tools_suffix'\n      template: templates/motd.tmpl\n",
		"recipes/web/templates/motd.tmpl": "{{ vars.tools_motd }} {{ vars.site_title }} {{ vars.web_name }}\n",
		"recipes/tools/recipe.yaml":       "vars:\n  tools_motd: !tpl \"hi {{ host.name }}\"\n  tools_path: !expr '\"/etc/\" + host.name'\n  tools_a: !expr 'vars.tools_name + \"!\"'\n  tools_name: !expr host.name\n  tools_on: true\n  tools_list: [a]\n  tools_suffix: x\nsteps: []\n",
		"recipes/postfix/recipe.yaml":     "vars:\n  postfix_mailname: !tpl \"mail.{{ vars.postfix_domain }}\"\nsteps:\n  - file:\n      path: /etc/mailname\n      content: !expr vars.postfix_mailname\n",
	}
	want := map[string]string{
		"web1":  `{"site_title":"WEB1!","tools_a":"web1!","tools_list":["a"],"tools_motd":"hi web1","tools_name":"web1","tools_on":true,"tools_path":"/etc/web1","tools_suffix":"x","web_name":"web1"}`,
		"mail1": `{"postfix_domain":"acme.com","postfix_mailname":"mail.acme.com","site_title":"MAIL1!","tools_a":"mail1!","tools_list":["a"],"tools_motd":"hi mail1","tools_name":"mail1","tools_on":true,"tools_path":"/etc/mail1","tools_suffix":"x","web_name":"mail1"}`,
	}
	tests := []struct {
		name     string
		pipeline string
	}{
		{name: "hosts", pipeline: `stages:
  - name: web
    hosts: all
    steps:
      - recipe: web
        when: !expr vars.tools_on
      - file:
          path: !expr 'vars.tools_path + "/" + item'
          content: ""
        loop: !expr vars.tools_list
  - name: mail
    hosts: mail1
    steps:
      - recipe: postfix
`},
		{name: "when", pipeline: `stages:
  - name: web
    hosts: all
    steps:
      - recipe: web
        when: !expr vars.tools_on
      - file:
          path: !expr 'vars.tools_path + "/" + item'
          content: ""
        loop: !expr vars.tools_list
  - name: mail
    hosts: all
    steps:
      - recipe: postfix
        when: !expr 'host.name == "mail1"'
      - file:
          path: /etc/mailname
          content: !expr vars.postfix_mailname
        when: !expr 'host.name == "mail1"'
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files["pipelines/site.yaml"] = tt.pipeline
			p, err := Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range p.Inventory.Hosts {
				env, err := p.Start(h, debian13, onDebian13(p))
				if err != nil {
					t.Errorf("%s: %v", h.Name, err)
					continue
				}
				got, _ := json.Marshal(env.vars[0])
				if string(got) != want[h.Name] {
					t.Errorf("%s: got  %s\nwant %s", h.Name, got, want[h.Name])
				}
			}
		})
	}
}

// spec: Variables ("A host evaluates only the defaults that it uses: the defaults that the `when` of each step reads, the defaults that the steps which run on it read, and the defaults that those read.")
func TestStartUsedDefaults(t *testing.T) {
	base := map[string]string{
		"winch.yaml": "name: acme\ninventory: test\nvars:\n  admins: []\n  first_admin: !expr 'vars.admins[0]'\n",
		"inventories/test.yaml": `hosts:
  web1:
    vars:
      nginx_tls: true
      nginx_domains: [example.com]
  web2: {}
`,
		"pipelines/site.yaml":            stage("      - recipe: nginx\n"),
		"recipes/nginx/templates/a.tmpl": "{{ vars.nginx_a }}\n",
		"recipes/nginx/templates/b.tmpl": "{{ vars.nginx_b }}\n",
	}
	const recipeVars = `vars:
  nginx_tls: false
  nginx_domains: []
  nginx_cert_path: !expr '"/etc/letsencrypt/live/" + vars.nginx_domains[0] + "/fullchain.pem"'
  nginx_first: !expr 'vars.nginx_domains[0]'
  nginx_a: a
  nginx_b: b
`
	const tlsStep = `  - name: TLS config
    file:
      path: /etc/nginx/tls.conf
      content: !tpl "ssl_certificate {{ vars.nginx_cert_path }};\n"
    when: !expr vars.nginx_tls
`
	tests := []struct {
		name  string
		steps string
		files map[string]string
		want  map[string]string
	}{
		{name: "when", steps: tlsStep, want: map[string]string{
			"web1": `{"nginx_cert_path":"/etc/letsencrypt/live/example.com/fullchain.pem","nginx_domains":["example.com"],"nginx_tls":true}`,
			"web2": `{"nginx_tls":false}`,
		}},
		{name: "template", steps: tlsStep + "  - file:\n      path: /etc/a\n      template: templates/a.tmpl\n", want: map[string]string{
			"web1": `{"nginx_a":"a","nginx_cert_path":"/etc/letsencrypt/live/example.com/fullchain.pem","nginx_domains":["example.com"],"nginx_tls":true}`,
			"web2": `{"nginx_a":"a","nginx_tls":false}`,
		}},
		{name: "skipped-template", steps: tlsStep + "  - file:\n      path: /etc/nginx/tls2.conf\n      template: templates/tls.tmpl\n    when: !expr vars.nginx_tls\n",
			files: map[string]string{"recipes/nginx/templates/tls.tmpl": "{{ vars.nginx_cert_path }}\n"}, want: map[string]string{
				"web1": `{"nginx_cert_path":"/etc/letsencrypt/live/example.com/fullchain.pem","nginx_domains":["example.com"],"nginx_tls":true}`,
				"web2": `{"nginx_tls":false}`,
			}},
		{name: "template with a dynamic name", steps: tlsStep + "  - file:\n      path: /etc/a\n      template: !tpl 'templates/{{ host.short }}.tmpl'\n", want: map[string]string{
			"web1": `{"nginx_cert_path":"/etc/letsencrypt/live/example.com/fullchain.pem","nginx_domains":["example.com"],"nginx_tls":true}`,
			"web2": `{"nginx_tls":false}`,
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := with(base, tt.files)
			files["recipes/nginx/recipe.yaml"] = recipeVars + "steps:\n" + tt.steps
			p, err := Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
			if err != nil {
				t.Fatal(err)
			}
			for _, h := range p.Inventory.Hosts {
				env, err := p.Start(h, debian13, onDebian13(p))
				if err != nil {
					t.Errorf("%s: %v", h.Name, err)
					continue
				}
				got, _ := json.Marshal(env.vars[0])
				if string(got) != tt.want[h.Name] {
					t.Errorf("%s: got  %s\nwant %s", h.Name, got, tt.want[h.Name])
				}
				steps, err := p.Pipeline.Stages[0].Steps[0].Recipe.Steps[0].Eval(env)
				var data []string
				for _, s := range steps {
					data = append(data, string(s.Args.(*module.File).Data))
				}
				var want []string
				if h.Name == "web1" {
					want = []string{"ssl_certificate /etc/letsencrypt/live/example.com/fullchain.pem;\n"}
				}
				if err != nil || !slices.Equal(data, want) {
					t.Errorf("%s: TLS config: got %q, %v; want %q", h.Name, data, err, want)
				}
			}
		})
	}
}

var readsProject = map[string]string{
	"winch.yaml":            "name: acme\ninventory: test\nvars:\n  port: 80\n",
	"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      domain: a.com\n      key: k1\n  web2: {}\n",
	"inventories/prod.yaml": "hosts:\n  web9:\n    vars:\n      relay: r.com\n",
	"pipelines/site.yaml":   "stages:\n  - name: a\n    hosts: web1\n    steps:\n      - recipe: r\n",
	"recipes/r/recipe.yaml": `steps:
  - file:
      path: /etc/domain
      content: !expr 'vars.domain + ":" + string(vars.port)'
  - file:
      path: /etc/relay
      content: !expr vars.relay
    when: !expr 'host.name == "web9"'
  - file:
      path: /etc/peers
      content: !expr 'join(map(match("all"), string(.vars.key)), ",")'
`,
}

// spec: Variables
func TestReadsDeclare(t *testing.T) {
	r := readsProject["recipes/r/recipe.yaml"]
	inv := readsProject["inventories/test.yaml"]
	tests := []struct {
		name  string
		files map[string]string
		set   []string
		want  string
	}{
		{name: "reads without declarations"},
		{name: "an unread inventory value", files: map[string]string{
			"inventories/test.yaml": inv + "groups:\n  all:\n    vars:\n      domian: b.com\n",
		}, want: `inventories/test.yaml:10:7: vars.domian is set but nothing reads it; did you mean "domain"?`},
		{name: "a misspelled read", files: map[string]string{
			"recipes/r/recipe.yaml": strings.Replace(r, "vars.domain +", "vars.domian +", 1),
		}, want: `recipes/r/recipe.yaml:4:16: vars.domian has no value: set it in the inventory, or give it a default; did you mean "domain"?`},
		{name: "a misspelled read in a template", files: map[string]string{
			"recipes/r/recipe.yaml":      r + "  - file:\n      path: /etc/t\n      template: templates/t.tmpl\n",
			"recipes/r/templates/t.tmpl": "x {{ vars.domian }}\n",
		}, want: `recipes/r/templates/t.tmpl:1:11: vars.domian has no value: set it in the inventory, or give it a default; did you mean "domain"?`},
		{name: "an unread value of a recipe step", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: a\n    hosts: web1\n    steps:\n      - recipe: r\n        vars:\n          domian: x\n",
		}, want: `pipelines/site.yaml:7:11: vars.domian is set but nothing reads it; did you mean "domain"?`},
		{name: "an unread --set value", set: []string{"vars.domian=x"},
			want: `--set vars.domian=x: vars.domian is set but nothing reads it; did you mean "domain"?`},
		{name: "a declaration without a default", files: map[string]string{
			"winch.yaml": "name: acme\ninventory: test\nvars:\n  port: 80\n  domain:\n",
		}, want: `winch.yaml:5:3: vars.domain: null is not a value; give it a default, or remove it`},
		{name: "whole vars in a step", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/w\n      content: !tpl '{{ if vars != nil }}{{ vars.domain }}{{ end }}'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "vars[item] in a step", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: !expr '\"/etc/\" + vars[item]'\n      content: x\n    loop: [domain]\n",
		}, want: `recipes/r/recipe.yaml:13:13: a read of vars names the variable, such as vars.nginx_port`},
		{name: "whole host in a step", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/w\n      content: !tpl '{{ if host != nil }}{{ host.name }}{{ end }}'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "reads of peers in a template", files: map[string]string{
			"inventories/test.yaml":      strings.Replace(inv, "key: k1", "key: k1\n      role: a\n      zone: b\n      rack: c", 1),
			"recipes/r/recipe.yaml":      r + "  - file:\n      path: /etc/t\n      template: templates/t.tmpl\n",
			"recipes/r/templates/t.tmpl": "{{ for peer in vars.peers }}{{ peer.vars.role }}{{ end }}{{ vars.peers[0].vars.zone }}{{ get(vars.peers[0].vars, \"rack\") }}\n",
			"pipelines/site.yaml":        "stages:\n  - name: a\n    hosts: web1\n    steps:\n      - recipe: r\n        vars:\n          peers: !expr match(\"all\")\n",
		}},
		{name: "a peer read under filter of match", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      peer_key: p1", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/p\n      content: !expr 'join(map(filter(match(\"all\"), .name != host.name), .vars.peer_key), \",\")'\n",
		}},
		{name: "a misspelled peer read under filter of match", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      peer_key: p1", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/p\n      content: !expr 'join(map(filter(match(\"all\"), .name != host.name), .vars.peer_kye), \",\")'\n",
		}, want: `recipes/r/recipe.yaml:14:16: vars.peer_kye has no value: set it in the inventory, or give it a default; did you mean "peer_key"?`},
		{name: "keys of a peer's vars", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'join(map(match(\"all\"), join(keys(.vars), \" \")), \",\")'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "get of a peer's vars by a computed key", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'join(map(match(\"all\"), string(get(.vars, item))), \",\")'\n    loop: [key]\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "a peer's whole vars", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'string(match(\"all\")[0].vars)'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "get of the key vars of a peer", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'join(keys(get(match(\"all\")[0], \"vars\")), \",\")'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "get of a peer's vars by name", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      peer_key: p1", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'join(map(match(\"all\"), string(get(.vars, \"peer_key\"))), \",\")'\n",
		}},
		{name: "get of a peer's optional vars by name", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      peer_key: p1", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'string(get(match(\"all\")[0]?.vars, \"peer_key\"))'\n",
		}},
		{name: "a misspelled get of a peer's vars", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      peer_key: p1", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'join(map(match(\"all\"), string(get(.vars, \"peer_kye\"))), \",\")'\n",
		}, want: `recipes/r/recipe.yaml:14:16: vars.peer_kye has no value: set it in the inventory, or give it a default; did you mean "peer_key"?`},
		{name: "a variable named vars", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      vars: {a: 1}", 1),
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'string(vars.vars) + string(vars.vars.a)'\n",
		}},
		{name: "get of the own vars by name", files: map[string]string{
			"recipes/r/recipe.yaml": r + "  - file:\n      path: /etc/k\n      content: !expr 'string(get(vars, \"key\"))'\n",
		}, want: `recipes/r/recipe.yaml:14:16: a read of vars names the variable, such as vars.nginx_port`},
		{name: "a value name with upper case", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      Port: 1", 1),
			"recipes/r/recipe.yaml": strings.Replace(r, "string(vars.port)", "string(vars.Port)", 1),
		}, want: `inventories/test.yaml:6:7: "Port" is not a variable name; a variable name has only lowercase letters, digits, and _`},
		{name: "a --set name with upper case", set: []string{"vars.Port=1"}, files: map[string]string{
			"recipes/r/recipe.yaml": strings.Replace(r, "string(vars.port)", "string(vars.Port)", 1),
		}, want: `--set vars.Port=1: "Port" is not a variable name; a variable name has only lowercase letters, digits, and _`},
		{name: "a value read only in a broken pipeline that does not run", files: map[string]string{
			"inventories/test.yaml": strings.Replace(inv, "key: k1", "key: k1\n      relay2: x", 1),
			"pipelines/other.yaml":  "bogus: 1\nstages:\n  - name: a\n    hosts: all\n    steps:\n      - file:\n          path: /x\n          content: !expr vars.relay2\n",
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := maps.Clone(readsProject)
			maps.Copy(files, tt.files)
			_, err := Load(t.Context(), writeProject(t, files), "", "site", tt.set, Keys{})
			switch {
			case tt.want == "" && err != nil:
				t.Fatalf("load error: %v", err)
			case tt.want != "" && (err == nil || !strings.HasPrefix(err.Error(), tt.want)):
				t.Fatalf("got  %v\nwant %s", err, tt.want)
			}
		})
	}
}

// spec: Variables ("A variable without a default needs a value on each host where a step ... reads it")
func TestReadsNeedValue(t *testing.T) {
	tests := []struct {
		name, pipeline string
		want           []string
	}{
		{"both hosts read", "stages:\n  - name: a\n    hosts: all\n    steps:\n      - recipe: r\n",
			[]string{"web1: <nil>", `web2: recipes/r/recipe.yaml:2:5: vars.domain has no value on host web2; set it in the inventory for this host, or give it a default`}},
		{"one host reads", "stages:\n  - name: a\n    hosts: web1\n    steps:\n      - recipe: r\n",
			[]string{"web1: <nil>", "web2: <nil>"}},
		{"when skips the recipe", "stages:\n  - name: a\n    hosts: all\n    steps:\n      - recipe: r\n        when: !expr 'host.name == \"web1\"'\n",
			[]string{"web1: <nil>", "web2: <nil>"}},
		{"a when reads", "stages:\n  - name: a\n    hosts: all\n    steps:\n      - file:\n          path: /x\n          content: x\n        when: !expr vars.domain != \"\"\n",
			[]string{"web1: <nil>", `web2: pipelines/site.yaml:8:15: vars.domain has no value on host web2; set it in the inventory for this host, or give it a default`}},
		{"a default reads", "stages:\n  - name: a\n    hosts: all\n    steps:\n      - file:\n          path: /x\n          content: !expr vars.url\n",
			[]string{"web1: <nil>", `web2: pipelines/site.yaml:5:9: vars.domain has no value on host web2; set it in the inventory for this host, or give it a default`}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := maps.Clone(readsProject)
			files["winch.yaml"] += "  url: !tpl 'https://{{ vars.domain }}'\n"
			files["pipelines/site.yaml"] = tt.pipeline
			p, err := Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, h := range p.Inventory.Hosts {
				_, err := p.Start(h, debian13, onDebian13(p))
				got = append(got, fmt.Sprintf("%s: %v", h.Name, err))
			}
			if !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

// spec: CLI/Messages
func TestExprTypeMessage(t *testing.T) {
	tests := []struct{ src, want string }{
		{"facts.os.version == 13", `facts.os.version is a string; compare it with a string, such as "13"`},
		{"24.04 <= facts.os.version", `facts.os.version is a string; compare it with a string, such as "24.04"`},
		{`facts.reboot_required != "yes"`, "facts.reboot_required is a boolean; compare it with true or false"},
		{"facts.os.version == -13", `facts.os.version is a string; compare it with a string, such as "-13"`},
		{"facts.os.version + 1", "+ cannot take a string and a number"},
	}
	for _, tt := range tests {
		_, err := expr.Compile(tt.src, exprOptions...)
		if err == nil {
			t.Fatalf("%s: no error", tt.src)
		}
		if got := exprMessage(err, tt.src, exprNames); !strings.HasPrefix(got, tt.want+"\n") {
			t.Errorf("%s:\ngot  %s\nwant %s", tt.src, got, tt.want)
		}
	}
	// A variable has its type only when the expression runs.
	const src = "vars.v < 13"
	prog, err := expr.Compile(src, exprOptions...)
	if err != nil {
		t.Fatal(err)
	}
	_, err = expr.Run(prog, exprEnv{Vars: map[string]any{"v": "12"}, Read: func(v any) (any, error) { return v, nil }})
	want := `vars.v is a string; compare it with a string, such as "13"`
	if got := exprMessage(err, src, exprNames); !strings.HasPrefix(got, want+"\n") {
		t.Errorf("%s:\ngot  %s\nwant %s", src, got, want)
	}
}

// spec: CLI/Messages
func TestDescribeValueKinds(t *testing.T) {
	if got := describeValue(func(string) ([]any, error) { return nil, nil }); got != "a function" {
		t.Errorf("a function: got %s", got)
	}
	if got := describeValue(facts.OS{}); got != "a set of fields" {
		t.Errorf("a struct: got %s", got)
	}
}

// spec: Variables (a variable without a value)
func TestPipelineReads(t *testing.T) {
	step := func(content string) string {
		return "hosts: all\nsteps:\n  - file:\n      path: /etc/x\n      " + content + "\n"
	}
	const recipeStep = "hosts: all\nsteps:\n  - recipe: r\n"
	tmpl := []string{"pipelines/templates/t.tmpl:1:9: vars.release"}
	tests := []struct {
		name                  string
		files                 map[string]string
		site, other, validate []string
	}{
		{name: "a step of the other pipeline", files: map[string]string{
			"pipelines/other.yaml": step("content: !expr vars.release"),
		}, other: []string{"pipelines/other.yaml:5:16: vars.release"}, validate: []string{"pipelines/other.yaml:5:16: vars.release"}},
		{name: "a recipe of the other pipeline", files: map[string]string{
			"pipelines/other.yaml":  recipeStep,
			"recipes/r/recipe.yaml": "vars:\n  r_url: !expr vars.domain\nsteps:\n  - file:\n      path: /etc/r\n      content: !expr vars.release + vars.r_url\n",
		}, other: []string{"recipes/r/recipe.yaml:2:10: vars.domain", "recipes/r/recipe.yaml:6:16: vars.release"},
			validate: []string{"recipes/r/recipe.yaml:2:10: vars.domain", "recipes/r/recipe.yaml:6:16: vars.release"}},
		{name: "a recipe of no pipeline", files: map[string]string{
			"recipes/r/recipe.yaml": "steps:\n  - file:\n      path: /etc/r\n      content: !expr vars.release\n",
		}, validate: []string{"recipes/r/recipe.yaml:4:16: vars.release"}},
		{name: "a default that a default of the pipeline reads", files: map[string]string{
			"winch.yaml":            base["winch.yaml"] + "vars:\n  url: !expr vars.part\n  part: !expr vars.domain\n  unread: !expr vars.release\n",
			"pipelines/site.yaml":   step("content: !expr vars.url"),
			"pipelines/other.yaml":  recipeStep,
			"recipes/r/recipe.yaml": "vars:\n  r_url: !expr vars.zone\nsteps:\n  - file:\n      path: /etc/r\n      content: !expr vars.unread\n",
		}, site: []string{"winch.yaml:5:9: vars.domain"}, other: []string{"winch.yaml:6:11: vars.release"},
			validate: []string{"winch.yaml:5:9: vars.domain", "winch.yaml:6:11: vars.release", "recipes/r/recipe.yaml:2:10: vars.zone"}},
		{name: "a default of a recipe that the pipeline does not use", files: map[string]string{
			"pipelines/site.yaml":   step("content: !expr vars.r_url"),
			"recipes/r/recipe.yaml": "vars:\n  r_url: !expr vars.domain\nsteps:\n  - file:\n      path: /etc/r\n      content: !expr vars.release\n",
		}, site: []string{"recipes/r/recipe.yaml:2:10: vars.domain"},
			validate: []string{"recipes/r/recipe.yaml:2:10: vars.domain", "recipes/r/recipe.yaml:6:16: vars.release"}},
		{name: "a template of two pipelines", files: map[string]string{
			"pipelines/site.yaml":        step("template: templates/t.tmpl"),
			"pipelines/other.yaml":       step("template: templates/t.tmpl"),
			"pipelines/templates/t.tmpl": "{{ vars.release }}\n",
		}, site: tmpl, other: tmpl, validate: tmpl},
		{name: "a template of a recipe and a pipeline", files: map[string]string{
			"pipelines/site.yaml":        step("template: templates/t.tmpl"),
			"pipelines/templates/t.tmpl": "{{ vars.release }}\n",
			"recipes/r/recipe.yaml":      "steps:\n  - file:\n      path: /etc/r\n      template: ../../pipelines/templates/t.tmpl\n",
		}, site: tmpl, validate: tmpl},
		{name: "handlers, and a recipe in the second stage", files: map[string]string{
			"pipelines/site.yaml": "stages:\n  - name: a\n    hosts: all\n    handlers:\n      reload:\n        - file:\n            path: /etc/h\n            content: !expr vars.release\n" +
				"    steps:\n      - file:\n          path: /etc/x\n          content: x\n        notify: reload\n  - name: b\n    hosts: all\n    steps:\n      - recipe: r\n",
			"recipes/r/recipe.yaml": "handlers:\n  reload:\n    - file:\n        path: /etc/rh\n        content: !expr vars.domain\nsteps:\n  - file:\n      path: /etc/r\n      content: r\n    notify: reload\n",
		}, site: []string{"recipes/r/recipe.yaml:5:18: vars.domain", "pipelines/site.yaml:8:22: vars.release"},
			validate: []string{"recipes/r/recipe.yaml:5:18: vars.domain", "pipelines/site.yaml:8:22: vars.release"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProject(t, tt.files)
			check := func(what string, err error, want []string) {
				t.Helper()
				var got []string
				for line := range strings.SplitSeq(errText(err), "\n") {
					if read, ok := strings.CutSuffix(line, " has no value: set it in the inventory, or give it a default"); ok {
						got = append(got, read)
					}
				}
				if !slices.Equal(got, want) || (err != nil) != (want != nil) {
					t.Errorf("%s: got %v, want the reads %q", what, err, want)
				}
			}
			_, err := Load(t.Context(), dir, "", "site", nil, Keys{})
			check("site", err, tt.site)
			if tt.files["pipelines/other.yaml"] != "" {
				_, err = Load(t.Context(), dir, "", "other", nil, Keys{})
				check("other", err, tt.other)
			}
			_, err = LoadCommand(t.Context(), dir, "", Keys{}, Command{Name: "run", Pattern: "web1", Module: "pkg", Args: []string{"name=htop"}})
			check("run", err, nil)
			_, err = Validate(dir, "", nil)
			check("validate", err, tt.validate)
		})
	}
}
