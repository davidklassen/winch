package project

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// includeStep is a pipeline whose one step writes the result of an
// expression.
func includeStep(expr string) string {
	return stage("      - file:\n          path: /a\n          content: !expr '" + expr + "'\n")
}

// spec: YAML; Variables/Sources
func TestInclude(t *testing.T) {
	abs := filepath.Join(t.TempDir(), "abs.txt")
	if err := os.WriteFile(abs, []byte("absolute\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	manifest := `{"name": "shop", "port": 8080, "ratio": 0.5, "big": 1e3, "id": 12345678901234567890, "tags": ["a", "b"], "nested": {"on": true, "none": null}, "text": "\ud83d\ude00\/"}` + "\n"
	tests := []struct {
		name    string
		files   map[string]string
		outside map[string]string
		want    string
	}{
		{name: "a JSON file gives a map", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include app/manifest.json\n",
			"app/manifest.json":   manifest,
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name + " " + string(vars.app_manifest.port + 1) + " " + type(vars.app_manifest.port) + " " + type(vars.app_manifest.ratio) + " " + type(vars.app_manifest.big) + " " + type(vars.app_manifest.id) + " " + vars.app_manifest.tags[1] + " " + string(vars.app_manifest.nested.on) + " " + string(vars.app_manifest.nested.none == nil) + " " + vars.app_manifest.text`),
		}, want: "shop 8081 int float float float b true true 😀/"},
		{name: "a JSON file with tabs and a list at the top", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  ports: !include ports.json\n",
			"ports.json":          "[\n\t80,\n\t443\n]\n",
			"pipelines/site.yaml": includeStep(`string(vars.ports[1])`),
		}, want: "443"},
		{name: "a JSON file with one number", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  workers: !include workers.json\n",
			"workers.json":        "4\n",
			"pipelines/site.yaml": includeStep(`string(vars.workers + 1)`),
		}, want: "5"},
		{name: "a YAML file gives data", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include data/users.yaml\n  groups: !include data/groups.yml\n",
			"data/users.yaml":     "- name: alice\n  uid: 1001\n",
			"data/groups.yml":     "admins: [alice]\n",
			"pipelines/site.yaml": includeStep(`vars.users[0].name + " " + string(vars.users[0].uid) + " " + vars.groups.admins[0]`),
		}, want: "alice 1001 alice"},
		{name: "a text file gives a string", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  version: !include VERSION\n  page: !include site/index.html\n",
			"VERSION":             "1.2.3\n",
			"site/index.html":     "<p>{{ not a template }}</p>\n",
			"pipelines/site.yaml": includeStep(`vars.version + vars.page`),
		}, want: "1.2.3\n<p>{{ not a template }}</p>\n"},
		{name: "a file without an extension that holds JSON is text", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  raw: !include manifest\n",
			"manifest":            `{"a": 1}`,
			"pipelines/site.yaml": includeStep(`vars.raw`),
		}, want: `{"a": 1}`},
		{name: "below a key and in a list", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app:\n    manifest: !include m.json\n    notes: [!include a.txt, b]\n",
			"m.json":              `{"name": "shop"}`,
			"a.txt":               "a",
			"pipelines/site.yaml": includeStep(`vars.app.manifest.name + vars.app.notes[0] + vars.app.notes[1]`),
		}, want: "shopab"},
		{name: "an alias of an included value", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  one: &m !include m.json\n  two: *m\n",
			"m.json":              `{"name": "shop"}`,
			"pipelines/site.yaml": includeStep(`vars.one.name + vars.two.name`),
		}, want: "shopshop"},
		{name: "a default of a recipe, from the directory of the recipe", files: map[string]string{
			"recipes/app/recipe.yaml":         "vars:\n  app_manifest: !include files/manifest.json\nsteps:\n  - file:\n      path: /a\n      content: !expr vars.app_manifest.name\n",
			"recipes/app/files/manifest.json": `{"name": "shop"}`,
			"pipelines/site.yaml":             stage("      - recipe: app\n"),
		}, want: "shop"},
		{name: "a default of a recipe in winch.yaml, from the project directory", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nrecipes:\n  app:\n    vars:\n      app_manifest: !include app/manifest.json\n    steps:\n      - file:\n          path: /a\n          content: !expr vars.app_manifest.name\n",
			"app/manifest.json":   `{"name": "shop"}`,
			"pipelines/site.yaml": stage("      - recipe: app\n"),
		}, want: "shop"},
		{name: "the vars of a host, from the directory of the inventory", files: map[string]string{
			"inventories/test.yaml":          "hosts:\n  web1:\n    vars:\n      manifest: !include data/manifest.json\n",
			"inventories/data/manifest.json": `{"name": "shop"}`,
			"pipelines/site.yaml":            includeStep(`vars.manifest.name`),
		}, want: "shop"},
		{name: "the vars of a group", files: map[string]string{
			"inventories/test.yaml": "hosts:\n  web1: {}\ngroups:\n  all:\n    vars:\n      motd: !include motd.txt\n",
			"inventories/motd.txt":  "hello\n",
			"pipelines/site.yaml":   includeStep(`vars.motd`),
		}, want: "hello\n"},
		{name: "the vars of an inventory in winch.yaml", files: map[string]string{
			"winch.yaml":            "name: acme\ninventories:\n  test:\n    hosts:\n      web1:\n        vars:\n          motd: !include motd.txt\n",
			"inventories/test.yaml": "",
			"motd.txt":              "hello\n",
			"pipelines/site.yaml":   includeStep(`vars.motd`),
		}, want: "hello\n"},
		{name: "a file outside the project", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include ../app/manifest.json\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name`),
		}, outside: map[string]string{"app/manifest.json": `{"name": "shop"}`}, want: "shop"},
		{name: "an absolute path", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  text: !include " + abs + "\n",
			"pipelines/site.yaml": includeStep(`vars.text`),
		}, want: "absolute\n"},
		{name: "a default reads an included value", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include m.json\n  app_name: !expr vars.app_manifest.name\n",
			"m.json":              `{"name": "shop"}`,
			"pipelines/site.yaml": includeStep(`vars.app_name`),
		}, want: "shop"},

		{name: "a missing file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include app/manifest.json\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name`),
		}, want: "load error: winch.yaml:4:17: !include: app/manifest.json does not exist"},
		{name: "a missing file in an inventory", files: map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      manifest: !include m.json\n",
			"pipelines/site.yaml":   includeStep(`vars.manifest.name`),
		}, want: "load error: inventories/test.yaml:4:17: !include: inventories/m.json does not exist"},
		{name: "a directory", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include app\n",
			"app/manifest.json":   `{}`,
			"pipelines/site.yaml": includeStep(`vars.app_manifest`),
		}, want: "load error: winch.yaml:4:17: !include: app is a directory"},
		{name: "a broken JSON file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include app/manifest.json\n",
			"app/manifest.json":   "{\n  \"name\": \"shop\",\n}\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name`),
		}, want: "load error: app/manifest.json:3:1: invalid character '}' looking for beginning of object key string"},
		{name: "a JSON file that ends early", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include m.json\n",
			"m.json":              "{\"name\":\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name`),
		}, want: "load error: m.json:2:1: the JSON ends before the value is complete"},
		{name: "an empty JSON file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include m.json\n",
			"m.json":              "\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest.name`),
		}, want: "load error: m.json:2:1: the JSON ends before the value is complete"},
		{name: "a JSON file with two values", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  app_manifest: !include m.json\n",
			"m.json":              "{}\n{}\n",
			"pipelines/site.yaml": includeStep(`vars.app_manifest`),
		}, want: "load error: m.json:2:1: a JSON file holds one value"},
		{name: "a broken YAML file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yaml\n",
			"users.yaml":          "a: [1\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: users.yaml:1:1: did not find expected ',' or ']'"},
		{name: "a secret in the file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yaml\n",
			"users.yaml":          "alice:\n  password: !secret YWJj\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: users.yaml:2:13: !secret is not allowed in a file that !include reads"},
		{name: "an expression in the file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yml\n",
			"users.yml":           "- !expr host.name\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: users.yml:1:3: !expr is not allowed in a file that !include reads"},
		{name: "a template in the file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yaml\n",
			"users.yaml":          "a: !tpl '{{ host.name }}'\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: users.yaml:1:4: !tpl is not allowed in a file that !include reads"},
		{name: "an include in the file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yaml\n",
			"users.yaml":          "a: !include users.yaml\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: users.yaml:1:4: !include is not allowed in a file that !include reads"},
		{name: "an empty YAML file", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  users: !include users.yaml\n",
			"users.yaml":          "# nothing\n",
			"pipelines/site.yaml": includeStep(`vars.users`),
		}, want: "load error: winch.yaml:4:3: vars.users: null is not a value; give it a default, or remove it"},
		{name: "a JSON null in an inventory", files: map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      manifest: !include m.json\n",
			"inventories/m.json":    "null\n",
			"pipelines/site.yaml":   includeStep(`vars.manifest`),
		}, want: "load error: inventories/test.yaml:4:17: vars.manifest: null is not a value"},
		{name: "a text file that is not UTF-8", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  logo: !include logo.png\n",
			"logo.png":            "\x89PNG\xff\x00",
			"pipelines/site.yaml": includeStep(`vars.logo`),
		}, want: "load error: winch.yaml:4:9: !include: logo.png is not UTF-8 text"},
		{name: "on a map", files: map[string]string{
			"winch.yaml":          "name: acme\ninventory: test\nvars:\n  x: !include {a: b}\n",
			"pipelines/site.yaml": includeStep(`vars.x`),
		}, want: "load error: winch.yaml:4:6: the !include tag needs a string, got a map"},

		{name: "in the arguments of a step", files: map[string]string{
			"motd.txt":            "hello\n",
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          content: !include ../motd.txt\n"),
		}, want: "load error: pipelines/site.yaml:7:20: !include works only in the value of a default, or of a variable in an inventory"},
		{name: "on the arguments of a step", files: map[string]string{
			"pipelines/site.yaml": stage("      - file: !include ../args.yaml\n"),
		}, want: "load error: pipelines/site.yaml:5:15: !include works only in the value of a default, or of a variable in an inventory"},
		{name: "in the vars of a recipe step", files: map[string]string{
			"motd.txt":                "hello\n",
			"recipes/app/recipe.yaml": recipe("  - file:\n      path: /a\n      content: !expr vars.app_motd\n"),
			"pipelines/site.yaml":     stage("      - recipe: app\n        vars:\n          app_motd: !include ../motd.txt\n"),
		}, want: "load error: pipelines/site.yaml:7:21: !include works only in the value of a default, or of a variable in an inventory"},
		{name: "in when", files: map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          content: x\n        when: !include ../x.txt\n"),
		}, want: "load error: pipelines/site.yaml:8:15: when: use an expression with the !expr tag, such as when: !expr vars.mail_server"},
		{name: "in loop", files: map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: !tpl '/{{ item }}'\n          content: x\n        loop: [!include ../x.txt]\n"),
		}, want: "load error: pipelines/site.yaml:8:16: !include works only in the value of a default, or of a variable in an inventory"},
		{name: "in then", files: map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          content: x\n        then: !include ../x.txt\n"),
		}, want: "load error: pipelines/site.yaml:8:15: !include works only in the value of a default, or of a variable in an inventory"},
		{name: "in the project name", files: map[string]string{
			"winch.yaml": "name: !include name.txt\ninventory: test\n",
		}, want: "load error: winch.yaml:1:7: name: !include is not allowed here"},
		{name: "in an address", files: map[string]string{
			"inventories/test.yaml": "hosts:\n  web1:\n    address: !include a.txt\n",
		}, want: "load error: inventories/test.yaml:3:14: address: !include is not allowed here"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProject(t, tt.files)
			for name, content := range tt.outside {
				writeOutside(t, dir, name, content)
			}
			if got := stepData(t, dir); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// spec: Variables/Sources
func TestIncludeSet(t *testing.T) {
	dir := writeProject(t, map[string]string{
		"winch.yaml":          "name: acme\ninventory: test\nvars:\n  x: a\n",
		"f":                   "text\n",
		"pipelines/site.yaml": includeStep(`vars.x`),
	})
	_, err := Load(t.Context(), dir, "", "site", []string{"vars.x=!include f"}, Keys{})
	if want := "--set vars.x=!include f: takes no !include values"; err == nil || err.Error() != want {
		t.Errorf("got %v, want %s", err, want)
	}
}

// spec: Running a pipeline/Plan; Variables/Secrets
func TestIncludeSumsAndScan(t *testing.T) {
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(fakeSecret(t, "key_line.txt")+"\n", 3) + "-----END PRIVATE KEY-----\n"
	files := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nvars:\n  app_manifest: !include app/manifest.json\n  users: !include users.yaml\n",
		"app/manifest.json":     `{"name": "shop", "port": 8080, "ratio": 0.5}`,
		"users.yaml":            "alice: 1.10\n",
		"inventories/test.yaml": "hosts:\n  web1:\n    vars:\n      tls_key: !include ../tls/key.pem\n",
		"tls/key.pem":           key,
		"pipelines/site.yaml":   includeStep(`vars.app_manifest.name + vars.tls_key + string(vars.users.alice)`),
	}
	dir := writeProject(t, files)
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"tls/key.pem:1:1: this looks like a private key; put it in a variable with !secret",
		`users.yaml:1:8: vars.users: YAML reads 1.10 as 1.1; quote it: "1.10"`,
	}
	var got []string
	for _, w := range p.Warnings {
		got = append(got, w.Error())
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	validate, err := Validate(dir, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	for _, w := range validate {
		got = append(got, w.Error())
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings of validate:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sums := p.Sums()
	for _, file := range []string{"app/manifest.json", "users.yaml", "tls/key.pem"} {
		if sums[file] == "" {
			t.Errorf("the sums have no %s: %v", file, sums)
		}
	}
	before := sums["app/manifest.json"]
	if err := os.WriteFile(filepath.Join(dir, "app/manifest.json"), []byte(`{"name": "store"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	p, err = Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	if after := p.Sums()["app/manifest.json"]; after == before {
		t.Errorf("an edit of the included file keeps its sum %s", after)
	}
}
