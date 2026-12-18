package project

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/module"
)

// writeOutside writes a file next to the project directory dir, and
// returns its absolute path.
func writeOutside(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(filepath.Dir(dir), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// stepData returns the content of the first step of the recipe r on web1, or
// the error.
func stepData(t *testing.T, dir string) string {
	t.Helper()
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		return "load error: " + err.Error()
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		return "error: " + err.Error()
	}
	st := p.Pipeline.Stages[0].Steps[0]
	if st.Recipe != nil {
		st = st.Recipe.Steps[0]
	}
	steps, err := st.Eval(env)
	if err != nil {
		return "error: " + err.Error()
	}
	var out []string
	for _, s := range steps {
		switch a := s.Args.(type) {
		case *module.File:
			out = append(out, string(a.Data))
		case *module.Unit:
			out = append(out, string(a.Data))
		case *module.Repo:
			out = append(out, string(a.KeyData))
		}
	}
	return strings.Join(out, "")
}

// spec: Recipes (template and source)
func TestStepPath(t *testing.T) {
	inRecipe := func(step string) map[string]string {
		return map[string]string{
			"pipelines/site.yaml":   stage("      - recipe: r\n"),
			"recipes/r/recipe.yaml": recipe(step),
		}
	}
	file := func(arg string) string { return "  - file:\n      path: /a\n      " + arg + "\n" }
	tests := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"source next to the recipe file", with(inRecipe(file("source: app.conf")), map[string]string{"recipes/r/app.conf": "next\n"}), "next\n"},
		{"source in a subdirectory", with(inRecipe(file("source: files/sub/app.conf")), map[string]string{"recipes/r/files/sub/app.conf": "sub\n"}), "sub\n"},
		{"source outside the project", inRecipe(file("source: ../../../app/app.conf")), "outside\n"},
		{"source with an absolute path", inRecipe(file("source: ABS")), "outside\n"},
		{"source in another directory of the project", with(inRecipe(file("source: ../../shared/app.conf")), map[string]string{"shared/app.conf": "shared\n"}), "shared\n"},
		{"template next to the recipe file", with(inRecipe(file("template: app.tmpl")), map[string]string{"recipes/r/app.tmpl": "{{ host.name }}\n"}), "web1\n"},
		{"template in a subdirectory", with(inRecipe(file("template: templates/app.tmpl")), map[string]string{"recipes/r/templates/app.tmpl": "{{ host.name }}\n"}), "web1\n"},
		{"template outside the project", inRecipe(file("template: ../../../app/app.tmpl")), "on web1\n"},
		{"template with an absolute path", inRecipe(file("template: ABSTMPL")), "on web1\n"},
		{"unit source next to the recipe file", with(inRecipe("  - unit:\n      name: app.service\n      source: app.service\n"), map[string]string{"recipes/r/app.service": "[Service]\n"}), "[Service]\n"},
		{"source of a step in a stage", map[string]string{
			"pipelines/site.yaml":      stage("      - file:\n          path: /a\n          source: files/app.conf\n"),
			"pipelines/files/app.conf": "stage\n",
		}, "stage\n"},
		{"template of a step in a stage", map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          template: ../shared/app.tmpl\n"),
			"shared/app.tmpl":     "{{ host.name }}\n",
		}, "web1\n"},
		{"source of a recipe in winch.yaml", map[string]string{
			"winch.yaml":          base["winch.yaml"] + "recipes:\n  r:\n    steps:\n      - file:\n          path: /a\n          source: conf/app.conf\n",
			"pipelines/site.yaml": stage("      - recipe: r\n"),
			"conf/app.conf":       "one file\n",
		}, "one file\n"},
		{"template of a recipe in winch.yaml", map[string]string{
			"winch.yaml":          base["winch.yaml"] + "recipes:\n  r:\n    steps:\n      - file:\n          path: /a\n          template: app.tmpl\n",
			"pipelines/site.yaml": stage("      - recipe: r\n"),
			"app.tmpl":            "{{ host.name }}\n",
		}, "web1\n"},
		{"unit source of a step in a stage", map[string]string{
			"pipelines/site.yaml":   stage("      - unit:\n          name: app.service\n          source: app.service\n"),
			"pipelines/app.service": "[Service]\n",
		}, "[Service]\n"},
		{"repo key of a step in a stage, outside the project", map[string]string{
			"pipelines/site.yaml": stage(repoStep("      ", "../../app/vendor.asc")),
		}, "KEY"},
		{"repo key with an absolute path", inRecipe(repoStep("  ", "ABSKEY")), "KEY"},
		{"computed repo key outside the project", inRecipe(repoStep("  ", "!tpl '../../../app/{{ \"vendor\" }}.asc'")), "KEY"},
		{"template by an expression next to a file that is no template", with(inRecipe(file("template: !expr vars.name")), map[string]string{
			"winch.yaml":                   base["winch.yaml"] + "vars:\n  name: templates/app.tmpl\n",
			"recipes/r/templates/app.tmpl": "{{ host.name }}\n",
			"recipes/r/files/alerts.yml":   "{{ $labels.instance }} {{ if\n",
		}), "web1\n"},
		{"computed template names a file that is no template", with(inRecipe(file("template: !tpl 'templates/{{ vars.name }}'")), map[string]string{
			"winch.yaml":                   base["winch.yaml"] + "vars:\n  name: bad.tmpl\n",
			"recipes/r/templates/bad.tmpl": "{{ if true }}\n",
		}), "error: recipes/r/templates/bad.tmpl:1:1: unclosed if\n | {{ if true }}\n | ^"},
		{"computed name gives a file that only another step can name", with(inRecipe("  - file:\n      path: /a\n      template: !tpl 'b/{{ vars.name }}'\n  - file:\n      path: /b\n      template: a/secret.tmpl\n"), map[string]string{
			"winch.yaml":              base["winch.yaml"] + "vars:\n  name: ../a/secret.tmpl\n",
			"recipes/r/a/secret.tmpl": "x\n",
			"recipes/r/b/ok.tmpl":     "x\n",
		}), "error: recipes/r/recipe.yaml:4:17: template: winch did not read recipes/r/a/secret.tmpl at load; a computed name gives only files below the directory that its text starts with, such as files/ for !tpl 'files/{{ item }}'"},
		{"computed name of a file in files/ of the old layout", with(inRecipe("  - file:\n      path: /a\n      source: !tpl '{{ vars.name }}.conf'\n"), map[string]string{
			"winch.yaml":               base["winch.yaml"] + "vars:\n  name: app\n",
			"recipes/r/files/app.conf": "x\n",
		}), "error: recipes/r/recipe.yaml:4:15: source: recipes/r/app.conf does not exist; write files/app.conf, a path from the directory of recipes/r/recipe.yaml"},
		{"a tilde is not the home directory", inRecipe(file("source: ~/app.conf")), "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/~/app.conf does not exist"},
		{"computed source in a literal loop", with(inRecipe("  - file:\n      path: !tpl /{{ item }}\n      source: !tpl 'files/{{ item }}.conf'\n    loop: [a, b]\n"), map[string]string{
			"recipes/r/files/a.conf": "A\n", "recipes/r/files/b.conf": "B\n",
		}), "A\nB\n"},
		{"computed source outside the project", inRecipe("  - file:\n      path: /a\n      source: !tpl '../../../app/{{ host.name }}.conf'\n"), "for web1\n"},
		{"computed template without a loop", with(inRecipe("  - file:\n      path: /a\n      template: !tpl 'templates/{{ host.name }}.tmpl'\n"), map[string]string{
			"recipes/r/templates/web1.tmpl": "{{ host.name }}!\n",
		}), "web1!\n"},
		{"computed name leaves its directory", with(inRecipe("  - file:\n      path: /a\n      source: !tpl 'files/{{ vars.up }}/app.conf'\n"), map[string]string{
			"winch.yaml":         base["winch.yaml"] + "vars:\n  up: ..\n",
			"recipes/r/app.conf": "x\n",
		}), "error: recipes/r/recipe.yaml:4:15: source: winch did not read recipes/r/app.conf at load; a computed name gives only files below the directory that its text starts with, such as files/ for !tpl 'files/{{ item }}'"},
		{"computed source by an expression", with(inRecipe(file("source: !expr vars.name")), map[string]string{
			"winch.yaml":               base["winch.yaml"] + "vars:\n  name: files/app.conf\n",
			"recipes/r/files/app.conf": "by expr\n",
		}), "by expr\n"},
		{"computed template by an expression", with(inRecipe(file("template: !expr vars.name")), map[string]string{
			"winch.yaml":                   base["winch.yaml"] + "vars:\n  name: templates/app.tmpl\n",
			"recipes/r/templates/app.tmpl": "{{ host.name }}\n",
		}), "web1\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{"inventories/test.yaml": "hosts:\n  web1: {}\n"}
			for k, v := range tt.files {
				files[k] = v
			}
			dir := writeProject(t, files)
			abs := writeOutside(t, dir, "app/app.conf", "outside\n")
			absTmpl := writeOutside(t, dir, "app/app.tmpl", "on {{ host.name }}\n")
			writeOutside(t, dir, "app/web1.conf", "for web1\n")
			key, err := os.ReadFile(filepath.Join("..", "module", "testdata", "key.asc"))
			if err != nil {
				t.Fatal(err)
			}
			absKey := writeOutside(t, dir, "app/vendor.asc", string(key))
			if tt.want == "KEY" {
				tt.want = string(key)
			}
			for _, name := range []string{"recipes/r/recipe.yaml"} {
				path := filepath.Join(dir, name)
				data, err := os.ReadFile(path)
				if err != nil {
					continue
				}
				text := strings.NewReplacer("ABSKEY", absKey, "ABSTMPL", absTmpl, "ABS", abs).Replace(string(data))
				if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if got := stepData(t, dir); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Recipes (template and source)
func TestStepPathMoved(t *testing.T) {
	tests := []struct {
		name, step, want string
	}{
		{"source", "  - file:\n      path: /a\n      source: app.conf\n", "recipes/r/recipe.yaml:4:15: source: recipes/r/app.conf does not exist; write files/app.conf, a path from the directory of recipes/r/recipe.yaml"},
		{"template", "  - file:\n      path: /a\n      template: sub/app.tmpl\n", "recipes/r/recipe.yaml:4:17: template: recipes/r/sub/app.tmpl does not exist; write templates/sub/app.tmpl, a path from the directory of recipes/r/recipe.yaml"},
		{"unit source", "  - unit:\n      name: app.service\n      source: app.service\n", "recipes/r/recipe.yaml:4:15: source: recipes/r/app.service does not exist; write files/app.service, a path from the directory of recipes/r/recipe.yaml"},
		{"repo key", repoStep("  ", "a.asc"), "recipes/r/recipe.yaml:7:12: key: recipes/r/a.asc does not exist; write files/a.asc, a path from the directory of recipes/r/recipe.yaml"},
		{"no file in files", "  - file:\n      path: /a\n      source: other.conf\n", "recipes/r/recipe.yaml:4:15: source: recipes/r/other.conf does not exist"},
		{"source does not look in templates", "  - file:\n      path: /a\n      source: sub/app.tmpl\n", "recipes/r/recipe.yaml:4:15: source: recipes/r/sub/app.tmpl does not exist"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProject(t, map[string]string{
				"pipelines/site.yaml":              stage("      - recipe: r\n"),
				"recipes/r/recipe.yaml":            recipe(tt.step),
				"recipes/r/files/app.conf":         "x\n",
				"recipes/r/files/app.service":      "[Service]\n",
				"recipes/r/files/a.asc":            "x\n",
				"recipes/r/templates/sub/app.tmpl": "x\n",
			})
			_, err := Load(t.Context(), dir, "", "site", nil, Keys{})
			if err == nil || err.Error() != tt.want {
				t.Errorf("got %v, want %s", err, tt.want)
			}
		})
	}
}

// spec: Recipes (computed template names)
func TestStepPathReadsOnlyNamedFiles(t *testing.T) {
	const broken = "{{ if true }}\n"
	all := []string{"recipes/r/templates/ok.tmpl", "recipes/r/templates/web1.tmpl", "recipes/r/templates/sub/broken.conf", "recipes/r/other/x.tmpl"}
	tests := []struct {
		name, step string
		// reads are the files of all that winch reads.
		reads   []string
		wantErr string
	}{
		{"a literal name", "  - file:\n      path: /a\n      template: templates/ok.tmpl\n", all[:1], ""},
		{"a literal name of the broken file", "  - file:\n      path: /a\n      template: templates/sub/broken.conf\n", nil, "recipes/r/templates/sub/broken.conf:1:1: unclosed if"},
		{"a literal loop", "  - file:\n      path: !tpl /{{ item }}\n      template: !tpl 'templates/{{ item }}.tmpl'\n    loop: [ok]\n", all[:1], ""},
		{"a literal loop by an expression", "  - file:\n      path: !tpl /{{ item }}\n      template: !expr '\"templates/\" + item + \".tmpl\"'\n    loop: [ok, web1]\n", all[:2], ""},
		{"a literal loop names the broken file", "  - file:\n      path: !tpl /{{ item }}\n      template: !tpl 'templates/sub/{{ item }}.conf'\n    loop: [broken]\n", nil, "recipes/r/templates/sub/broken.conf:1:1: unclosed if"},
		{"a computed name", "  - file:\n      path: /a\n      template: !tpl 'templates/{{ host.name }}.tmpl'\n", all[:2], ""},
		{"a computed name that the broken file fits", "  - file:\n      path: /a\n      template: !tpl 'templates/{{ host.name }}.conf'\n", all[2:3], ""},
		{"a computed name in a computed loop", "  - file:\n      path: !tpl /{{ item }}\n      template: !tpl 'templates/sub/{{ item }}'\n    loop: !expr '[\"x\"]'\n", all[2:3], ""},
		{"a computed source that the broken file fits", "  - file:\n      path: /a\n      source: !tpl 'templates/{{ host.name }}.conf'\n", all[2:3], ""},
		{"a computed name without a directory", "  - file:\n      path: /a\n      template: !tpl '{{ host.name }}.tmpl'\n", []string{all[0], all[1], all[3]}, ""},
		{"a computed name with text after the directory", "  - file:\n      path: /a\n      source: !tpl 'templates/w{{ vars.x }}.tmpl'\n", all[1:2], ""},
		{"a literal loop and a variable", "  - file:\n      path: !tpl /{{ item }}\n      source: !tpl 'templates/{{ item }}{{ vars.x }}.tmpl'\n    loop: [ok]\n", all[:2], ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := map[string]string{
				"winch.yaml":            base["winch.yaml"] + "vars:\n  x: \"\"\n",
				"pipelines/site.yaml":   stage("      - recipe: r\n"),
				"recipes/r/recipe.yaml": recipe(tt.step),
			}
			for _, name := range all {
				files[name] = broken
			}
			files[all[0]], files[all[1]], files[all[3]] = "ok\n", "ok\n", "ok\n"
			p, err := Load(t.Context(), writeProject(t, files), "", "site", nil, Keys{})
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Errorf("Load: %v, want an error with %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, name := range all {
				if p.Sums()[name] != "" {
					got = append(got, name)
				}
			}
			if !slices.Equal(got, tt.reads) {
				t.Errorf("winch reads %v, want %v", got, tt.reads)
			}
		})
	}
}

// spec: Plan (plan hash); Variables/Secrets in output (the load warning)
func TestStepPathSumsAndScan(t *testing.T) {
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(fakeSecret(t, "key_line.txt")+"\n", 3) + "-----END PRIVATE KEY-----\n"
	abs := filepath.Join(t.TempDir(), "abs.pem")
	if err := os.WriteFile(abs, []byte(key), 0o644); err != nil {
		t.Fatal(err)
	}
	dir := writeProject(t, map[string]string{
		"pipelines/site.yaml": stage("      - recipe: r\n"),
		"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      source: ../../../app/id.pem\n" +
			"  - file:\n      path: /abs\n      source: " + abs + "\n" +
			"  - file:\n      path: /b\n      template: ../../../app/key.tmpl\n      mode: \"0600\"\n" +
			"  - file:\n      path: !tpl /{{ item }}\n      source: !tpl 'files/{{ item }}.pem'\n    loop: !expr '[\"a\"]'\n"),
		"recipes/r/files/a.pem":      key,
		"recipes/r/files/unused.txt": key,
		"recipes/r/unused.pem":       key,
	})
	writeOutside(t, dir, "app/id.pem", key)
	writeOutside(t, dir, "app/key.tmpl", "# {{ host.name }}\n"+key)
	writeOutside(t, dir, "app/unused.pem", key)
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"../app/id.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
		"../app/key.tmpl:2:1: this looks like a private key; put it in a variable with !secret, and read it with .vars",
		abs + ":1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
		"recipes/r/files/a.pem:1:1: this looks like a private key; put it in a variable with !secret, and use template in place of source to read it with .vars",
	}
	var got []string
	for _, w := range p.Warnings {
		got = append(got, w.Error())
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("warnings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	sums := p.Sums()
	for _, file := range []string{"../app/id.pem", "../app/key.tmpl", abs, "recipes/r/files/a.pem", "recipes/r/recipe.yaml"} {
		if sums[file] == "" {
			t.Errorf("the sums have no %s: %v", file, sums)
		}
	}
	for _, file := range []string{"../app/unused.pem", "recipes/r/files/unused.txt", "recipes/r/unused.pem"} {
		if sums[file] != "" {
			t.Errorf("the sums have %s, which no step names", file)
		}
	}
	before := sums["../app/id.pem"]
	writeOutside(t, dir, "app/id.pem", "changed\n")
	p, err = Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	if after := p.Sums()["../app/id.pem"]; after == before {
		t.Errorf("an edit of the outside file keeps its sum %s", after)
	}
}

// spec: Recipes (template and source); Templates and expressions/Functions (match)
func TestStepPathTemplateMatch(t *testing.T) {
	const want = `shared/t.tmpl:1:4: match("nosuch"): unknown host or group "nosuch" in inventories/test.yaml`
	tests := []struct {
		name  string
		files map[string]string
	}{
		{"a step in a stage", map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          template: ../shared/t.tmpl\n"),
		}},
		{"a handler step of a stage", map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          content: x\n        notify: reload\n") +
				"    handlers:\n      reload:\n        - file:\n            path: /b\n            template: ../shared/t.tmpl\n",
		}},
		{"a handler step of a recipe", map[string]string{
			"pipelines/site.yaml":   stage("      - recipe: r\n"),
			"recipes/r/recipe.yaml": recipe("  - file:\n      path: /a\n      content: x\n    notify: reload\n") + "handlers:\n  reload:\n    - file:\n        path: /b\n        template: ../../shared/t.tmpl\n",
		}},
		{"two steps in a stage", map[string]string{
			"pipelines/site.yaml": stage("      - file:\n          path: /a\n          template: ../shared/t.tmpl\n      - file:\n          path: /b\n          template: ../shared/t.tmpl\n"),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.files["shared/t.tmpl"] = "{{ match(\"nosuch\")[0].name }}\n"
			_, err := Load(t.Context(), writeProject(t, tt.files), "", "site", nil, Keys{})
			if err == nil || strings.Count(err.Error(), want) != 1 {
				t.Errorf("Load: %v, want one error with %s", err, want)
			}
		})
	}
}
