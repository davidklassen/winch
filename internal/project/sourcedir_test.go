package project

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/module"
)

// dirSteps returns a line for each step that the first step of the recipe r
// gives on web1, or the error.
func dirSteps(t *testing.T, dir string) string {
	t.Helper()
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		return "load error: " + err.Error()
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		return "error: " + err.Error()
	}
	steps, err := p.Pipeline.Stages[0].Steps[0].Recipe.Steps[0].Eval(env.For(&p.Pipeline.Stages[0].Steps[0]))
	if err != nil {
		return "error: " + err.Error()
	}
	var out []string
	for _, s := range steps {
		if data, err := json.Marshal(s.Args); err != nil || !strings.Contains(string(data), `"sourced":true`) {
			out = append(out, fmt.Sprintf("not marked as a step of a source directory: %s %v", data, err))
		}
		switch a := s.Args.(type) {
		case *module.Dir:
			l := fmt.Sprintf("%s %s owner=%s group=%s mode=%s", s.Module, a.Path, a.Owner, a.Group, a.Mode)
			if a.Purge {
				l += " purge"
			}
			if a.KeepPatterns != nil {
				l += " keep=" + strings.Join(a.KeepPatterns, ",")
			}
			out = append(out, l)
		case *module.File:
			out = append(out, fmt.Sprintf("%s %s owner=%s group=%s mode=%s %q", s.Module, a.Path, a.Owner, a.Group, a.Mode, a.Data))
		}
	}
	return strings.Join(out, "\n")
}

func sourceProject(step string, files map[string]string) map[string]string {
	return with(map[string]string{
		"pipelines/site.yaml":   stage("      - recipe: r\n"),
		"recipes/r/recipe.yaml": recipe("  - dir:\n      path: /opt/app\n" + step),
	}, files)
}

var siteFiles = map[string]string{
	"recipes/r/site/index.html":     "index\n",
	"recipes/r/site/css/main.css":   "css\n",
	"recipes/r/site/css/old.bak":    "bak\n",
	"recipes/r/site/cache/tmp.html": "tmp\n",
	"recipes/r/site/bin/deep/run":   "#!/bin/sh\n",
}

// spec: Modules/file, dir, link (dir with source)
func TestDirSource(t *testing.T) {
	all := strings.Join([]string{
		`dir /opt/app owner= group= mode=`,
		`dir /opt/app/bin owner= group= mode=`,
		`dir /opt/app/bin/deep owner= group= mode=`,
		`file /opt/app/bin/deep/run owner= group= mode=0755 "#!/bin/sh\n"`,
		`dir /opt/app/cache owner= group= mode=`,
		`file /opt/app/cache/tmp.html owner= group= mode= "tmp\n"`,
		`dir /opt/app/css owner= group= mode=`,
		`file /opt/app/css/main.css owner= group= mode= "css\n"`,
		`file /opt/app/css/old.bak owner= group= mode= "bak\n"`,
		`file /opt/app/index.html owner= group= mode= "index\n"`,
	}, "\n")
	tests := []struct {
		name  string
		step  string
		files map[string]string
		setup func(t *testing.T, dir string)
		want  string
	}{
		{name: "files at two depths, and an execute bit", step: "      source: site\n", files: siteFiles, want: all},
		{name: "owner, group, and mode", step: "      source: site\n      owner: www-data\n      group: adm\n      mode: \"0750\"\n      exclude: [bin, cache]\n", files: siteFiles, want: strings.Join([]string{
			`dir /opt/app owner=www-data group=adm mode=0750`,
			`dir /opt/app/css owner=www-data group=adm mode=0750`,
			`file /opt/app/css/main.css owner=www-data group=adm mode= "css\n"`,
			`file /opt/app/css/old.bak owner=www-data group=adm mode= "bak\n"`,
			`file /opt/app/index.html owner=www-data group=adm mode= "index\n"`,
		}, "\n")},
		{name: "a literal loop", step: "      source: !tpl 'sites/{{ item }}'\n    loop: [a, b]\n", files: map[string]string{"recipes/r/sites/a/a.txt": "a\n", "recipes/r/sites/b/sub/b.txt": "b\n"}, want: strings.Join([]string{
			`dir /opt/app owner= group= mode=`,
			`file /opt/app/a.txt owner= group= mode= "a\n"`,
			`dir /opt/app owner= group= mode=`,
			`dir /opt/app/sub owner= group= mode=`,
			`file /opt/app/sub/b.txt owner= group= mode= "b\n"`,
		}, "\n")},
		{name: "a literal loop with a missing directory fails the load", step: "      source: !tpl 'sites/{{ item }}'\n    loop: [a, b]\n", files: map[string]string{"recipes/r/sites/a/a.txt": "a\n"},
			want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/sites/b does not exist"},
		{name: "an empty source", step: "      source: ''\n      purge: true\n",
			want: "load error: recipes/r/recipe.yaml:4:15: source: is empty"},
		{name: "a computed source that is empty", step: "      source: !tpl '{{ \"\" }}'\n      purge: true\n",
			want: "error: recipes/r/recipe.yaml:4:15: source: is empty"},
		{name: "a name with a control character", step: "      source: site\n", setup: func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(dir, "recipes", "r", "site"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "recipes", "r", "site", "a\tb"), nil, 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: `load error: recipes/r/recipe.yaml:4:15: source: the name of "recipes/r/site/a\tb" has a control character`},
		{name: "exclude skips a file and a directory", step: "      source: site\n      exclude: ['*.bak', cache]\n", files: siteFiles, want: strings.Join([]string{
			`dir /opt/app owner= group= mode=`,
			`dir /opt/app/bin owner= group= mode=`,
			`dir /opt/app/bin/deep owner= group= mode=`,
			`file /opt/app/bin/deep/run owner= group= mode=0755 "#!/bin/sh\n"`,
			`dir /opt/app/css owner= group= mode=`,
			`file /opt/app/css/main.css owner= group= mode= "css\n"`,
			`file /opt/app/index.html owner= group= mode= "index\n"`,
		}, "\n")},
		{name: "purge on each directory keeps keep and exclude", step: "      source: site\n      purge: true\n      keep: ['*.db']\n      exclude: ['*.bak', cache, bin]\n", files: siteFiles, want: strings.Join([]string{
			`dir /opt/app owner= group= mode= purge keep=*.db,*.bak,cache,bin`,
			`dir /opt/app/css owner= group= mode= purge keep=*.db,*.bak,cache,bin`,
			`file /opt/app/css/main.css owner= group= mode= "css\n"`,
			`file /opt/app/index.html owner= group= mode= "index\n"`,
		}, "\n")},
		{name: "a directory outside the project", step: "      source: ../../../site\n", setup: func(t *testing.T, dir string) {
			writeOutside(t, dir, "site/a/b.txt", "b\n")
		}, want: "dir /opt/app owner= group= mode=\ndir /opt/app/a owner= group= mode=\nfile /opt/app/a/b.txt owner= group= mode= \"b\\n\""},
		{name: "a link to a directory and a link to a file", step: "      source: site\n", files: map[string]string{"recipes/r/real/x.txt": "x\n"}, setup: func(t *testing.T, dir string) {
			site := filepath.Join(dir, "recipes", "r", "site")
			if err := os.Mkdir(site, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../real", filepath.Join(site, "sub")); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink("../real/x.txt", filepath.Join(site, "y.txt")); err != nil {
				t.Fatal(err)
			}
		}, want: "dir /opt/app owner= group= mode=\ndir /opt/app/sub owner= group= mode=\nfile /opt/app/sub/x.txt owner= group= mode= \"x\\n\"\nfile /opt/app/y.txt owner= group= mode= \"x\\n\""},
		{name: "a computed name", step: "      source: !tpl 'sites/{{ host.name }}'\n", files: map[string]string{"recipes/r/sites/web1/a.txt": "a\n"},
			want: "dir /opt/app owner= group= mode=\nfile /opt/app/a.txt owner= group= mode= \"a\\n\""},
		{name: "a computed exclude", step: "      source: site/css\n      exclude: [!tpl '*.{{ \"bak\" }}']\n", files: siteFiles,
			want: "dir /opt/app owner= group= mode=\nfile /opt/app/main.css owner= group= mode= \"css\\n\""},
		{name: "an empty directory in the source directory", step: "      source: site\n", files: map[string]string{"recipes/r/site/a.txt": "a\n"}, setup: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "recipes", "r", "site", "logs"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: "dir /opt/app owner= group= mode=\nfile /opt/app/a.txt owner= group= mode= \"a\\n\"\ndir /opt/app/logs owner= group= mode="},
		{name: "a missing directory fails the load", step: "      source: site\n",
			want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/site does not exist"},
		{name: "a file fails the load", step: "      source: site\n", files: map[string]string{"recipes/r/site": "x\n"},
			want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/site is a file, not a directory"},
		{name: "an empty directory fails the load", step: "      source: site\n", setup: func(t *testing.T, dir string) {
			if err := os.Mkdir(filepath.Join(dir, "recipes", "r", "site"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/site is empty"},
		{name: "an exclude that skips everything fails the load", step: "      source: site/css\n      exclude: ['*']\n", files: siteFiles,
			want: "load error: recipes/r/recipe.yaml:4:15: source: exclude skips every entry of recipes/r/site/css"},
		{name: "a missing directory with a computed name fails the plan", step: "      source: !tpl 'sites/{{ host.name }}'\n", files: map[string]string{"recipes/r/sites/web2/a.txt": "a\n"},
			want: "error: recipes/r/recipe.yaml:4:15: source: recipes/r/sites/web1 does not exist"},
		{name: "a link to a directory above it", step: "      source: site\n", files: map[string]string{"recipes/r/site/a.txt": "a\n"}, setup: func(t *testing.T, dir string) {
			if err := os.Symlink("..", filepath.Join(dir, "recipes", "r", "site", "up")); err != nil {
				t.Fatal(err)
			}
		}, want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/site/up/site holds itself through a symbolic link"},
		{name: "a broken link", step: "      source: site\n", files: map[string]string{"recipes/r/site/a.txt": "a\n"}, setup: func(t *testing.T, dir string) {
			if err := os.Symlink("gone", filepath.Join(dir, "recipes", "r", "site", "l")); err != nil {
				t.Fatal(err)
			}
		}, want: "load error: recipes/r/recipe.yaml:4:15: source: recipes/r/site/l does not exist"},
		{name: "source with absent", step: "      source: site\n      absent: true\n", files: siteFiles,
			want: "load error: recipes/r/recipe.yaml:4:15: source: not with absent: true"},
		{name: "source with recurse", step: "      source: site\n      recurse: true\n", files: siteFiles,
			want: "load error: recipes/r/recipe.yaml:5:16: recurse: not with source"},
		{name: "source with replace", step: "      source: site\n      replace: true\n", files: siteFiles,
			want: "load error: recipes/r/recipe.yaml:5:16: replace: not with source"},
		{name: "exclude without source", step: "      exclude: ['*.bak']\n",
			want: "load error: recipes/r/recipe.yaml:4:16: exclude: needs source"},
		{name: "an exclude pattern with a slash", step: "      source: site\n      exclude: ['css/*.bak']\n", files: siteFiles,
			want: `load error: recipes/r/recipe.yaml:5:16: exclude: pattern "css/*.bak" has a /; exclude matches names in the source directory`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := writeProject(t, sourceProject(tt.step, tt.files))
			if tt.files["recipes/r/site/bin/deep/run"] != "" {
				if err := os.Chmod(filepath.Join(dir, "recipes", "r", "site", "bin", "deep", "run"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if tt.setup != nil {
				tt.setup(t, dir)
			}
			if got := dirSteps(t, dir); got != tt.want {
				t.Errorf("got:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}

// spec: Running a pipeline/Plan (plan hash); Variables/Secrets (the scan for
// plain secrets)
func TestDirSourceSumsAndScan(t *testing.T) {
	key := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat(fakeSecret(t, "key_line.txt")+"\n", 3) + "-----END PRIVATE KEY-----\n"
	dir := writeProject(t, sourceProject("      source: site\n      exclude: [skipped]\n", map[string]string{
		"recipes/r/site/a.txt":       "a\n",
		"recipes/r/site/sub/id":      key,
		"recipes/r/site/skipped/id":  key,
		"recipes/r/site/skipped/big": "x\n",
	}))
	p, err := Load(t.Context(), dir, "", "site", nil, Keys{})
	if err != nil {
		t.Fatal(err)
	}
	sums := p.Sums()
	for _, f := range []string{"recipes/r/site/a.txt", "recipes/r/site/sub/id"} {
		if sums[f] == "" {
			t.Errorf("the sums lack %s", f)
		}
	}
	for f := range sums {
		if strings.Contains(f, "skipped") {
			t.Errorf("the sums hold the excluded file %s", f)
		}
	}
	const hint = "this looks like a private key; put it in a variable with !secret, add the file to exclude, and write it with a file step with template"
	var warned []string
	for _, w := range p.Warnings {
		warned = append(warned, w.Error())
	}
	if want := []string{"recipes/r/site/sub/id:1:1: " + hint}; !slices.Equal(warned, want) {
		t.Errorf("warnings %q, want %q", warned, want)
	}

	dir = writeProject(t, sourceProject("      source: !tpl 'sites/{{ host.name }}'\n", map[string]string{"recipes/r/sites/web1/id": key}))
	if p, err = Load(t.Context(), dir, "", "site", nil, Keys{}); err != nil {
		t.Fatal(err)
	}
	env, err := p.Start(p.Inventory.Hosts[0], debian13, onDebian13(p))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pipeline.Stages[0].Steps[0].Recipe.Steps[0].Eval(env.For(&p.Pipeline.Stages[0].Steps[0])); err != nil {
		t.Fatal(err)
	}
	warned = nil
	_, warnings := env.PlanFiles()
	for _, w := range warnings {
		warned = append(warned, w.Error())
	}
	if want := []string{"recipes/r/sites/web1/id:1:1: " + hint}; !slices.Equal(warned, want) {
		t.Errorf("warnings of a computed name %q, want %q", warned, want)
	}
}
