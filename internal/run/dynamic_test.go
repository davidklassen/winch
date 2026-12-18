package run_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/fakehost"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/run"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/vmtest"
)

func fakeKey(t *testing.T) string {
	t.Helper()
	line, err := os.ReadFile(filepath.Join("..", "secret", "testdata", "fake_secrets", "key_line.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(strings.TrimSpace(string(line))+"\n", 3) + "-----END PRIVATE KEY-----\n"
}

// planIn loads the project in dir and plans the pipeline site.
func planIn(t *testing.T, dir string) (*project.Project, *run.Plan) {
	t.Helper()
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{})
	if err != nil {
		t.Fatal(err)
	}
	return p, run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
}

func warningsOf(plan *run.Plan) string {
	var out []string
	for _, w := range plan.Warnings {
		out = append(out, w.Error())
	}
	return strings.Join(out, "\n")
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// spec: Recipes (static and dynamic names); Plan (plan hash)
func TestDynamicNameReadsOneFile(t *testing.T) {
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml": `name: acme
vars:
  k: conf/app.conf
inventories:
  test:
    hosts:
      web1: {}
pipelines:
  site:
    stages:
      - name: base
        hosts: all
        steps:
          - recipe: app
recipes:
  app:
    steps:
      - file:
          path: /etc/app.conf
          source: !expr vars.k
`,
		"conf/app.conf": "a\n",
		".git/index":    "1\n",
		".git/id.pem":   fakeKey(t),
	})
	p, plan := planIn(t, dir)
	for name, err := range plan.Failed {
		t.Fatalf("host %s: %v", name, err)
	}
	if len(p.Warnings) != 0 || len(plan.Warnings) != 0 {
		t.Errorf("warnings: %v %v", p.Warnings, plan.Warnings)
	}
	input := string(plan.HashInput())
	if strings.Contains(input, ".git") {
		t.Errorf("the hash covers a file in .git:\n%s", input)
	}
	if !strings.Contains(input, `"conf/app.conf":`) {
		t.Errorf("the hash does not cover conf/app.conf:\n%s", input)
	}
	base := plan.Hash()
	write(t, filepath.Join(dir, ".git", "index"), "2\n")
	if _, again := planIn(t, dir); again.Hash() != base {
		t.Errorf("an edit in .git changes the hash: %s, then %s", base, again.Hash())
	}
}

// spec: Recipes (static and dynamic names); Plan (plan hash)
func TestDynamicNameHash(t *testing.T) {
	tests := []struct {
		name, step, file string
	}{
		{"source", "source: !tpl '{{ vars.dir }}/app.conf'", "app.conf"},
		{"template", "template: !tpl '{{ vars.dir }}/app.tmpl'", "app.tmpl"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := vmtest.WriteProject(t, map[string]string{
				"infra/winch.yaml":              "name: acme\ninventory: test\nvars:\n  dir: ../../../app\n",
				"infra/inventories/test.yaml":   "hosts:\n  web1: {}\n",
				"infra/pipelines/site.yaml":     steps("      - recipe: app\n"),
				"infra/recipes/app/recipe.yaml": "steps:\n  - file:\n      path: /etc/app.conf\n      " + tt.step + "\n",
				"app/" + tt.file:                "a\n",
			})
			_, plan := planIn(t, filepath.Join(dir, "infra"))
			for name, err := range plan.Failed {
				t.Fatalf("host %s: %v", name, err)
			}
			if input := string(plan.HashInput()); !strings.Contains(input, `"../app/`+tt.file+`":`) {
				t.Errorf("the hash does not cover the file:\n%s", input)
			}
			// The content of the step changes too, so the hash input shows
			// that the file itself is in the hash.
			base := plan.Hash()
			write(t, filepath.Join(dir, "app", tt.file), "b\n")
			if _, again := planIn(t, filepath.Join(dir, "infra")); again.Hash() == base {
				t.Errorf("an edit of the file keeps the hash %s", base)
			}
		})
	}
}

// spec: Recipes (static and dynamic names)
func TestDynamicTemplateFailsItsHost(t *testing.T) {
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":                      "name: acme\ninventory: test\n",
		"inventories/test.yaml":           "hosts:\n  web1: {}\n  web2: {}\n",
		"pipelines/site.yaml":             steps("      - recipe: app\n"),
		"recipes/app/recipe.yaml":         "steps:\n  - file:\n      path: /etc/app.conf\n      template: !tpl 'templates/{{ host.name }}.tmpl'\n",
		"recipes/app/templates/web1.tmpl": "{{ if true }}\n",
		"recipes/app/templates/web2.tmpl": "{{ host.name }}\n",
	})
	if _, err := project.Validate(dir, "", nil); err != nil {
		t.Fatalf("validate: %v", err)
	}
	_, plan := planIn(t, dir)
	if err := plan.Failed["web1"]; err == nil || !strings.Contains(err.Error(), "recipes/app/templates/web1.tmpl:1:1: unclosed if") {
		t.Errorf("web1: %v, want the parse error of its template", err)
	}
	if err := plan.Failed["web2"]; err != nil {
		t.Errorf("web2: %v", err)
	}
}

// spec: Recipes (static and dynamic names); Variables/Secrets in output (the load warning)
func TestDynamicFileWarnings(t *testing.T) {
	key := fakeKey(t)
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n  web2: {}\n",
		"pipelines/site.yaml":   steps("      - recipe: app\n"),
		"recipes/app/recipe.yaml": `vars:
  app_dir: files
steps:
  - file:
      path: /etc/id.pem
      source: !tpl '{{ vars.app_dir }}/id.pem'
  - file:
      path: /usr/local/bin/tool
      source: !tpl '{{ vars.app_dir }}/tool'
  - file:
      path: /etc/key.conf
      template: !tpl '{{ vars.app_dir }}/key.tmpl'
      mode: "0600"
  - file:
      path: /etc/plain.conf
      template: !tpl '{{ vars.app_dir }}/plain.tmpl'
  - file:
      path: /usr/local/bin/tool2
      source: !tpl '{{ vars.app_dir }}/tool'
      mode: "0755"
  - file:
      path: /etc/static.pem
      source: files/both.pem
  - file:
      path: /etc/both.pem
      source: !tpl '{{ vars.app_dir }}/both.pem'
  - file:
      path: /etc/host.pem
      source: !tpl '{{ vars.app_dir }}/{{ host.name }}.pem'
`,
		"recipes/app/files/both.pem":   key,
		"recipes/app/files/web1.pem":   "x\n",
		"recipes/app/files/web2.pem":   key,
		"recipes/app/files/id.pem":     key,
		"recipes/app/files/tool":       "#!/bin/sh\n",
		"recipes/app/files/key.tmpl":   "# {{ host.name }}\n" + key,
		"recipes/app/files/plain.tmpl": "{{ host.name }}\n",
		"recipes/app/files/unused.pem": key,
	})
	if err := os.Chmod(filepath.Join(dir, "recipes/app/files/tool"), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{})
	if err != nil {
		t.Fatal(err)
	}
	const both = "recipes/app/files/both.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars"
	if len(p.Warnings) != 1 || p.Warnings[0].Error() != both {
		t.Errorf("load warnings: %v, want %s", p.Warnings, both)
	}
	plan := run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
	for name, err := range plan.Failed {
		t.Fatalf("host %s: %v", name, err)
	}
	input := string(plan.HashInput())
	for _, file := range []string{"web1.pem", "web2.pem", "both.pem", "id.pem"} {
		if !strings.Contains(input, `"recipes/app/files/`+file+`":`) {
			t.Errorf("the hash does not cover %s:\n%s", file, input)
		}
	}
	want := strings.Join([]string{
		"recipes/app/files/id.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
		`recipes/app/recipe.yaml:9:15: source: recipes/app/files/tool is executable, but the step has no mode, so the host file gets 0644; set mode: "0755"`,
		"recipes/app/files/key.tmpl:2:1: this looks like a private key; put it in a variable with !secret, and read it with .vars",
		"recipes/app/files/web2.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
	}, "\n")
	if got := warningsOf(plan); got != want {
		t.Errorf("plan warnings:\n%s\nwant:\n%s", got, want)
	}
}

// spec: Recipes (static and dynamic names); Variables/Secrets in output (the load warning)
func TestDynamicTemplateSecretMode(t *testing.T) {
	const msg = "the file holds a secret and others can read it; set mode"
	identity, recipient := ageKey(t)
	text, err := secret.Encrypt("hunter2", []age.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, step, tmpl, want string
		// load is the warning of the load.
		load string
	}{
		{name: "the loop reads a secret, so the load warns", step: "    loop: !expr '[vars.token]'\n", tmpl: "{{ vars.token }}\n", load: "recipes/app/recipe.yaml:2:5: " + msg},
		{name: "a secret of another host", tmpl: "{{ match(\"web2\")[0].vars.token }}\n", want: "recipes/app/recipe.yaml:2:5: " + msg},
		{name: "no mode", tmpl: "{{ vars.token }}\n", want: "recipes/app/recipe.yaml:2:5: " + msg},
		{name: "0644", step: "      mode: \"0644\"\n", tmpl: "{{ vars.token }}\n", want: "recipes/app/recipe.yaml:5:13: " + msg},
		{name: "0600", step: "      mode: \"0600\"\n", tmpl: "{{ vars.token }}\n"},
		{name: "a default that reads the secret", tmpl: "{{ vars.line }}\n", want: "recipes/app/recipe.yaml:2:5: " + msg},
		{name: "no secret", tmpl: "{{ vars.plain }}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := vmtest.WriteProject(t, map[string]string{
				"winch.yaml":                   "name: acme\ninventory: test\nrecipients: [" + recipient.String() + "]\nvars:\n  plain: x\n  line: !tpl 'token {{ vars.token }}'\n",
				"inventories/test.yaml":        "hosts:\n  web1: {}\n  web2: {}\ngroups:\n  all:\n    vars:\n      token: !secret " + text + "\n",
				"pipelines/site.yaml":          steps("      - recipe: app\n"),
				"recipes/app/recipe.yaml":      "steps:\n  - file:\n      path: /etc/app.conf\n      template: !tpl 'templates/{{ vars.plain }}.tmpl'\n" + tt.step,
				"recipes/app/templates/x.tmpl": tt.tmpl,
			})
			p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{Identity: secret.Identity{Path: identity}, Filter: secret.NewFilter()})
			if err != nil {
				t.Fatal(err)
			}
			var load []string
			for _, w := range p.Warnings {
				load = append(load, w.Error())
			}
			if got := strings.Join(load, "\n"); got != tt.load {
				t.Errorf("load warnings:\n%s\nwant:\n%s", got, tt.load)
			}
			plan := run.MakePlan(t.Context(), p, fakehost.New().Connector(), run.Options{})
			if len(plan.Failed) > 0 {
				t.Fatalf("plan failed: %v", plan.Failed)
			}
			if got := warningsOf(plan); got != tt.want {
				t.Errorf("plan warnings:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// spec: Variables/Secrets in output (text filter)
func TestDynamicFileWarningMasksSecretName(t *testing.T) {
	identity, recipient := ageKey(t)
	text, err := secret.Encrypt("hunter2", []age.Recipient{recipient})
	if err != nil {
		t.Fatal(err)
	}
	dir := vmtest.WriteProject(t, map[string]string{
		"winch.yaml":                "name: acme\ninventory: test\nrecipients: [" + recipient.String() + "]\n",
		"inventories/test.yaml":     "hosts:\n  web1:\n    vars:\n      token: !secret " + text + "\n",
		"pipelines/site.yaml":       steps("      - recipe: app\n"),
		"recipes/app/recipe.yaml":   "steps:\n  - file:\n      path: /usr/local/bin/tool\n      source: !tpl 'files/{{ vars.token }}'\n",
		"recipes/app/files/hunter2": fakeKey(t),
	})
	if err := os.Chmod(filepath.Join(dir, "recipes/app/files/hunter2"), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := project.Load(t.Context(), dir, "", "site", nil, project.Keys{Identity: secret.Identity{Path: identity}, Filter: secret.NewFilter()})
	if err != nil {
		t.Fatal(err)
	}
	plan := run.MakePlan(t.Context(), p, fakehost.New().Connector(), run.Options{})
	if len(plan.Failed) > 0 {
		t.Fatalf("plan failed: %v", plan.Failed)
	}
	const want = "recipes/app/files/(secret):1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars\n" +
		`recipes/app/recipe.yaml:4:15: source: recipes/app/files/(secret) is executable, but the step has no mode, so the host file gets 0644; set mode: "0755"`
	if got := warningsOf(plan); got != want {
		t.Errorf("plan warnings:\n%s\nwant:\n%s", got, want)
	}
}
