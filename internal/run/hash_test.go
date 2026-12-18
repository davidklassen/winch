package run_test

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/cryptotest"

	"filippo.io/age"

	"github.com/davidklassen/winch/internal/fakehost"
	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/protocol"
	"github.com/davidklassen/winch/internal/run"
	"github.com/davidklassen/winch/internal/secret"
	"github.com/davidklassen/winch/internal/vmtest"
)

var hashFiles = map[string]string{
	"winch.yaml": "name: acme\ninventory: test\n",
	"inventories/test.yaml": `hosts:
  web1:
    vars:
      greeting: hello
  web2:
    vars:
      greeting: hi
`,
	"pipelines/site.yaml": `stages:
  - name: base
    hosts: all
    steps:
      - file:
          path: /etc/motd
          content: !tpl "{{ vars.greeting }}\n"
          validate: "true"
        then: echo done
      - dir:
          path: /srv/old
          absent: true
      - cmd:
          command: make
          creates: /srv/built
      - dir:
          path: /srv/www
          replace: true
      - recipe: app
  - name: extra
    hosts: all
    parallelism: 2
    health:
      command: check
      stable: 1
      timeout: 10
    steps:
      - file:
          path: /etc/issue
          content: "x\n"
`,
	"recipes/app/templates/app.tmpl": "{{ \"\" }}a\n",
	"recipes/app/recipe.yaml": `steps:
  - file:
      path: /etc/app.conf
      template: templates/app.tmpl
    notify: reload
handlers:
  reload:
    - service:
        name: app
        reloaded: true
`,
}

// removeOld is the check result of the dir absent step of hashFiles.
func removeOld(files int) module.Result {
	return module.Result{Status: module.Change, Action: module.Remove,
		Changes: []string{"remove its content: " + map[int]string{2: "2 files", 3: "3 files"}[files] + ", 1 directory"}}
}

// replaceWWW is the check result of the dir replace step of hashFiles.
func replaceWWW(files int) module.Result {
	return module.Result{Status: module.Change, Action: module.Create,
		Changes: []string{"remove the directory: " + map[int]string{2: "2 files", 3: "3 files"}[files], "owner root, group root, mode 0755"}}
}

// planHash plans the project of files on hosts that setup prepares.
func planHash(t *testing.T, files map[string]string, setup func(h *fakehost.Hosts)) *run.Plan {
	t.Helper()
	p := loadWeb1(t, files)
	h := fakehost.New()
	for _, host := range []string{"web1", "web2"} {
		h.SetResult(host, "/srv/old", removeOld(2))
		h.SetResult(host, "/srv/www", replaceWWW(2))
	}
	if setup != nil {
		setup(h)
	}
	return run.MakePlan(context.Background(), p, h.Connector(), run.Options{})
}

// edit returns hashFiles with old replaced by new in file.
func edit(t *testing.T, file, old, new string) map[string]string {
	t.Helper()
	files := maps.Clone(hashFiles)
	if !strings.Contains(files[file], old) {
		t.Fatalf("%s has no %q", file, old)
	}
	files[file] = strings.Replace(files[file], old, new, 1)
	return files
}

// spec: Running a pipeline/Plan
func TestHashStable(t *testing.T) {
	a := planHash(t, hashFiles, nil)
	b := planHash(t, hashFiles, nil)
	if !regexp.MustCompile(`^[0-9a-f]{16}$`).MatchString(a.Hash()) {
		t.Errorf("hash %q is not 16 hex characters", a.Hash())
	}
	if a.Hash() != b.Hash() {
		t.Errorf("two plans of the same state: %s and %s", a.Hash(), b.Hash())
	}
	if len(a.HashInput()) == 0 {
		t.Error("the hash input is empty")
	}
}

var filesRe = regexp.MustCompile(`,"files":\{[^}]*\}`)

// withoutFiles returns the hash input of p without the SHA-256 of the project
// files, so that a test sees what the evaluated plan adds.
func withoutFiles(p *run.Plan) string {
	return filesRe.ReplaceAllString(string(p.HashInput()), "")
}

// spec: Running a pipeline/Plan; Modules/file, dir, link
func TestHashChanges(t *testing.T) {
	basePlan := planHash(t, hashFiles, nil)
	base := basePlan.Hash()
	tests := []struct {
		name  string
		files func(t *testing.T) map[string]string
		setup func(h *fakehost.Hosts)
		// text is set when only the text of a project file changes.
		text bool
	}{
		{name: "content on the host", setup: func(h *fakehost.Hosts) { h.SetFile("web1", "/etc/motd", "old\n") }},
		{name: "a step argument", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", `content: "x\n"`, `content: "y\n"`)
		}},
		{name: "a validate command", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", `validate: "true"`, `validate: "/bin/true"`)
		}},
		{name: "a then command", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "then: echo done", "then: echo ok")
		}},
		{name: "a handler step", files: func(t *testing.T) map[string]string {
			return edit(t, "recipes/app/recipe.yaml", "reloaded: true", "restarted: true")
		}},
		{name: "a cmd whose creates exists", setup: func(h *fakehost.Hosts) { h.SetFile("web1", "/srv/built", "") }},
		{name: "a pending handler", setup: func(h *fakehost.Hosts) { h.SetPending("web1", "app.reload") }},
		{name: "a pending then", setup: func(h *fakehost.Hosts) {
			h.SetThen("web2", protocol.Then{Pipeline: "site", Stage: "extra"})
		}},
		{name: "the stage order", files: func(t *testing.T) map[string]string {
			files := maps.Clone(hashFiles)
			pl := files["pipelines/site.yaml"]
			i := strings.Index(pl, "  - name: extra")
			files["pipelines/site.yaml"] = "stages:\n" + pl[i:] + pl[len("stages:\n"):i]
			return files
		}},
		{name: "the values of two hosts swapped", files: func(t *testing.T) map[string]string {
			files := maps.Clone(hashFiles)
			files["inventories/test.yaml"] = "hosts:\n  web1:\n    vars:\n      greeting: hi\n  web2:\n    vars:\n      greeting: hello\n"
			return files
		}},
		{name: "the counts of dir absent", setup: func(h *fakehost.Hosts) { h.SetResult("web2", "/srv/old", removeOld(3)) }},
		{name: "the counts of replace", setup: func(h *fakehost.Hosts) { h.SetResult("web2", "/srv/www", replaceWWW(3)) }},
		{name: "a failed host", setup: func(h *fakehost.Hosts) { h.FailCheck("web2 /etc/issue") }},
		{name: "parallelism", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "parallelism: 2", "parallelism: 1")
		}},
		{name: "the health command", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "command: check", "command: check2")
		}},
		{name: "the health stable time", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "stable: 1", "stable: 2")
		}},
		{name: "the health timeout", files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "timeout: 10", "timeout: 11")
		}},
		{name: "another address", files: func(t *testing.T) map[string]string {
			return edit(t, "inventories/test.yaml", "web1:\n", "web1:\n    address: 192.0.2.10\n")
		}},
		{name: "another user", files: func(t *testing.T) map[string]string {
			return edit(t, "inventories/test.yaml", "web1:\n", "web1:\n    user: deploy\n")
		}},
		{name: "another project name", files: func(t *testing.T) map[string]string {
			return edit(t, "winch.yaml", "name: acme", "name: acme2")
		}},
		{name: "a comment in winch.yaml", text: true, files: func(t *testing.T) map[string]string {
			return edit(t, "winch.yaml", "name: acme\n", "name: acme # the shop\n")
		}},
		{name: "a comment in the inventory", text: true, files: func(t *testing.T) map[string]string {
			return edit(t, "inventories/test.yaml", "hosts:\n", "# web hosts\nhosts:\n")
		}},
		{name: "a comment in a pipeline", text: true, files: func(t *testing.T) map[string]string {
			return edit(t, "pipelines/site.yaml", "stages:\n", "# site\nstages:\n")
		}},
		{name: "a comment in a recipe", text: true, files: func(t *testing.T) map[string]string {
			return edit(t, "recipes/app/recipe.yaml", "steps:\n", "# app\nsteps:\n")
		}},
		{name: "a template", text: true, files: func(t *testing.T) map[string]string {
			return edit(t, "recipes/app/templates/app.tmpl", "{{ \"\" }}", "{{ \"\" + \"\" }}")
		}},
		{name: "another login user from the ssh config", setup: func(h *fakehost.Hosts) {
			h.SetDestination("web1", protocol.Destination{User: "admin", HostName: "web1", Port: "22"})
		}},
		{name: "another host name from the ssh config", setup: func(h *fakehost.Hosts) {
			h.SetDestination("web1", protocol.Destination{HostName: "192.0.2.10", Port: "22"})
		}},
		{name: "another port from the ssh config", setup: func(h *fakehost.Hosts) {
			h.SetDestination("web1", protocol.Destination{HostName: "web1", Port: "2222"})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			files := hashFiles
			if tt.files != nil {
				files = tt.files(t)
			}
			p := planHash(t, files, tt.setup)
			if got := p.Hash(); got == base {
				t.Errorf("hash %s did not change", got)
			}
			if !tt.text && withoutFiles(p) == withoutFiles(basePlan) {
				t.Errorf("only the project files changed the hash input:\n%s", p.HashInput())
			}
		})
	}
}

// hashSecretProject loads a project whose pipeline reads the secret pw, with
// the recipe app, the other files extra, and the --set flags set. It also
// returns the filter that knows the secret.
func hashSecretProject(t *testing.T, value, pipeline, recipe string, extra map[string]string, set []string) (*project.Project, *secret.Filter) {
	t.Helper()
	return secretsProject(t, map[string]string{"pw": value}, pipeline, recipe, extra, set)
}

// secretsProject is hashSecretProject with the secret variables secrets.
func secretsProject(t *testing.T, secrets map[string]string, pipeline, recipe string, extra map[string]string, set []string) (*project.Project, *secret.Filter) {
	t.Helper()
	id, err := age.GenerateX25519Identity()
	if err != nil {
		t.Fatal(err)
	}
	identity := filepath.Join(t.TempDir(), "age.key")
	if err := os.WriteFile(identity, []byte(id.String()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rec, err := secret.ParseRecipients([]string{id.Recipient().String()})
	if err != nil {
		t.Fatal(err)
	}
	inv := "hosts:\n  web1:\n    vars:\n"
	for _, name := range slices.Sorted(maps.Keys(secrets)) {
		text, err := secret.Encrypt(secrets[name], rec)
		if err != nil {
			t.Fatal(err)
		}
		inv += "      " + name + ": !secret " + text + "\n"
	}
	files := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\nrecipients: [" + id.Recipient().String() + "]\n",
		"inventories/test.yaml": inv,
		"pipelines/site.yaml":   pipeline,
	}
	if recipe != "" {
		files["recipes/app/recipe.yaml"] = recipe
	}
	maps.Copy(files, extra)
	filter := secret.NewFilter()
	p, err := project.Load(t.Context(), vmtest.WriteProject(t, files), "", "site", set, project.Keys{Identity: secret.Identity{Path: identity}, Filter: filter})
	if err != nil {
		t.Fatal(err)
	}
	return p, filter
}

const stage = "stages:\n  - name: base\n    hosts: all\n    steps:\n"

// spec: Running a pipeline/Plan; Variables/Secrets in output
func TestHashSecret(t *testing.T) {
	tests := []struct{ name, pipeline, recipe string }{
		{name: "every argument", pipeline: stage + `      - file:
          path: !tpl "/etc/{{ vars.pw }}.key"
          content: !tpl "password {{ vars.pw }}\n"
          owner: !tpl "u{{ vars.pw }}"
        then: !tpl "passwd {{ vars.pw }}"
`},
		{name: "then only", pipeline: stage + `      - file:
          path: /etc/pw
          content: "x\n"
        then: !tpl "passwd {{ vars.pw }}"
`},
		{name: "owner only", pipeline: stage + `      - file:
          path: /etc/pw
          content: "x\n"
          owner: !tpl "u{{ vars.pw }}"
`},
		{name: "content only", pipeline: stage + `      - file:
          path: /etc/pw
          content: !tpl "password {{ vars.pw }}\n"
`},
		{name: "a loop item", pipeline: stage + `      - file:
          path: !tpl "/etc/{{ item }}"
          content: "x\n"
        loop: !expr '[vars.pw]'
`},
		{name: "a handler step", pipeline: stage + "      - recipe: app\n", recipe: `steps:
  - file:
      path: /etc/app.conf
      content: "a\n"
    notify: reload
handlers:
  reload:
    - service:
        name: !tpl "app-{{ vars.pw }}"
        reloaded: true
`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			plan := func(value string) *run.Plan {
				p, _ := hashSecretProject(t, value, tt.pipeline, tt.recipe, nil, nil)
				return run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{})
			}
			for _, short := range []bool{false, true} {
				old, new := "hunter2", "hunter3"
				if short {
					old, new = "h2", "h3"
				}
				a, b := plan(old), plan(new)
				if a.Hash() == b.Hash() {
					t.Errorf("a new secret value %q did not change the hash", new)
				}
				if a.Hash() == plan(old).Hash() {
					t.Error("a new ciphertext of the same value did not change the hash")
				}
				for _, p := range []*run.Plan{a, b} {
					if len(p.Failed) > 0 {
						t.Fatalf("the plan failed: %v", p.Failed)
					}
				}
			}
		})
	}
}

// spec: Running a pipeline/Plan ("the content of each project file that the run loads")
func TestHashSecretSelects(t *testing.T) {
	recipe := `vars:
  app_m: {hunter2: "port=80\n"}
steps:
  - file:
      path: /etc/app.conf
      content: !expr 'vars.app_m[vars.pw]'
`
	plan := func(recipe string) *run.Plan {
		// The same key and ciphertext in both projects.
		cryptotest.SetGlobalRandom(t, 1)
		proj, _ := hashSecretProject(t, "hunter2", stage+"      - recipe: app\n", recipe, nil, nil)
		p := run.MakePlan(context.Background(), proj, fakehost.New().Connector(), run.Options{})
		if len(p.Failed) > 0 {
			t.Fatalf("the plan failed: %v", p.Failed)
		}
		return p
	}
	a := plan(recipe)
	if b := plan(recipe); a.Hash() != b.Hash() {
		t.Fatalf("two plans of the same project: %s and %s", a.Hash(), b.Hash())
	}
	if b := plan(strings.Replace(recipe, "port=80", "port=81", 1)); a.Hash() == b.Hash() {
		t.Error("an edit of the data that a secret selects did not change the hash")
	}
}

// spec: Running a pipeline/Plan ("the --set values")
func TestHashSet(t *testing.T) {
	// The value of v enters the hash only through the --set values.
	recipe := `steps:
  - file:
      path: /etc/app.conf
      content: !expr vars.pw
    when: !expr 'vars.v != ""'
`
	plan := func(set string) *run.Plan {
		cryptotest.SetGlobalRandom(t, 1)
		proj, _ := hashSecretProject(t, "hunter2", stage+"      - recipe: app\n", recipe, nil, []string{set})
		p := run.MakePlan(context.Background(), proj, fakehost.New().Connector(), run.Options{})
		if len(p.Failed) > 0 {
			t.Fatalf("the plan failed: %v", p.Failed)
		}
		return p
	}
	a := plan("vars.v=a")
	if b := plan("vars.v=a"); a.Hash() != b.Hash() {
		t.Fatalf("two plans of the same project: %s and %s", a.Hash(), b.Hash())
	}
	if b := plan("vars.v=b"); a.Hash() == b.Hash() {
		t.Errorf("another --set value did not change the hash:\n%s", b.HashInput())
	}
}

// spec: Running a pipeline/Plan
func TestHashOldContent(t *testing.T) {
	plan := func(old string) string {
		return planHash(t, hashFiles, func(h *fakehost.Hosts) { h.SetFile("web1", "/etc/motd", old) }).Hash()
	}
	if plan("old1\n") == plan("old2\n") {
		t.Error("the old content of a changed file did not change the hash")
	}
}

// handlerFilesWith returns the files of a recipe whose file step is ok on
// both hosts. Its notify and its handler steps never run in the plan.
func handlerFilesWith(t *testing.T, notify, action string) map[string]string {
	t.Helper()
	files := maps.Clone(hashFiles)
	files["recipes/app/recipe.yaml"] = `steps:
  - file:
      path: /etc/app.conf
      content: "a\n"
    notify: ` + notify + `
handlers:
  reload:
    - service:
        name: app
        ` + action + `: true
  restart:
    - service:
        name: app
        restarted: true
`
	return files
}

// spec: Running a pipeline/Plan ("the hash covers the evaluated steps")
func TestHashSteps(t *testing.T) {
	present := func(h *fakehost.Hosts) {
		h.SetFile("web1", "/etc/app.conf", "a\n")
		h.SetFile("web2", "/etc/app.conf", "a\n")
	}
	base := withoutFiles(planHash(t, handlerFilesWith(t, "reload", "reloaded"), present))
	if got := withoutFiles(planHash(t, handlerFilesWith(t, "restart", "reloaded"), present)); got == base {
		t.Error("a new notify of a step without a change did not change the hash")
	}
	if got := withoutFiles(planHash(t, handlerFilesWith(t, "reload", "restarted"), present)); got == base {
		t.Error("a new step of a handler that does not run did not change the hash")
	}
}

// spec: Running a pipeline/Plan ("the order of the stages")
func TestHashStageOrderDisjointHosts(t *testing.T) {
	migrate := "  - name: migrate\n    hosts: web1\n    steps:\n      - file:\n          path: /etc/migrate\n          content: \"m\\n\"\n"
	deploy := "  - name: deploy\n    hosts: web2\n    steps:\n      - file:\n          path: /etc/deploy\n          content: \"d\\n\"\n"
	plan := func(pipeline string) string {
		files := maps.Clone(hashFiles)
		files["pipelines/site.yaml"] = pipeline
		files["inventories/test.yaml"] = "hosts:\n  web1: {}\n  web2: {}\n"
		return planHash(t, files, nil).Hash()
	}
	if a, b := plan("stages:\n"+migrate+deploy), plan("stages:\n"+deploy+migrate); a == b {
		t.Errorf("two swapped stages on disjoint hosts give one hash %s", a)
	}
}

// spec: Running a pipeline/Plan; Modules/cmd
func TestHashUnlessStderr(t *testing.T) {
	files := map[string]string{
		"winch.yaml":            "name: acme\ninventory: test\n",
		"inventories/test.yaml": "hosts:\n  web1: {}\n",
		"pipelines/site.yaml":   "stages:\n  - name: base\n    hosts: all\n    steps:\n      - cmd:\n          command: app start\n          unless: curl -fsS http://localhost:8080/health\n",
	}
	plan := func(stderr string) string {
		h := fakehost.New()
		h.FailCommandWith("web1", "curl -fsS http://localhost:8080/health", stderr)
		return run.MakePlan(context.Background(), loadWeb1(t, files), h.Connector(), run.Options{}).Hash()
	}
	if a, b := plan("curl: (7) Failed to connect after 0 ms"), plan("curl: (7) Failed to connect after 1 ms"); a != b {
		t.Errorf("the stderr of a failed unless changed the hash: %s and %s", a, b)
	}
}

// spec: Running a pipeline/Plan
func TestHashOutsideFile(t *testing.T) {
	hash := func(tmpl string) string {
		dir := vmtest.WriteProject(t, map[string]string{
			"infra/winch.yaml":              "name: acme\ninventory: test\n",
			"infra/inventories/test.yaml":   "hosts:\n  web1: {}\n",
			"infra/pipelines/site.yaml":     steps("      - recipe: app\n"),
			"infra/recipes/app/recipe.yaml": "steps:\n  - file:\n      path: /etc/app.conf\n      template: ../../../app/app.tmpl\n",
			"app/app.tmpl":                  tmpl,
		})
		p, err := project.Load(t.Context(), filepath.Join(dir, "infra"), "", "site", nil, project.Keys{})
		if err != nil {
			t.Fatal(err)
		}
		return run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{}).Hash()
	}
	base := hash("{{ \"\" }}a\n")
	if again := hash("{{ \"\" }}a\n"); again != base {
		t.Errorf("two plans of the same state: %s and %s", base, again)
	}
	if got := hash("{{ \"\" + \"\" }}a\n"); got == base {
		t.Errorf("an edit of a template outside the project keeps the hash %s", got)
	}
}

// spec: Running a pipeline/Plan; Variables/Sources
func TestHashInclude(t *testing.T) {
	hash := func(manifest string) string {
		dir := vmtest.WriteProject(t, map[string]string{
			"infra/winch.yaml":            "name: acme\ninventory: test\nvars:\n  app_manifest: !include ../app/manifest.json\n",
			"infra/inventories/test.yaml": "hosts:\n  web1: {}\n",
			"infra/pipelines/site.yaml":   steps("      - file:\n          path: /etc/app.name\n          content: !expr vars.app_manifest.name\n"),
			"app/manifest.json":           manifest,
		})
		p, err := project.Load(t.Context(), filepath.Join(dir, "infra"), "", "site", nil, project.Keys{})
		if err != nil {
			t.Fatal(err)
		}
		return run.MakePlan(context.Background(), p, fakehost.New().Connector(), run.Options{}).Hash()
	}
	base := hash(`{"name": "shop"}`)
	if again := hash(`{"name": "shop"}`); again != base {
		t.Errorf("two plans of the same state: %s and %s", base, again)
	}
	if got := hash(`{"name": "shop", "unused": 1}`); got == base {
		t.Errorf("an edit of an included file keeps the hash %s", got)
	}
}
