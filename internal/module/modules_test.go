package module

import (
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/davidklassen/winch/internal/yamlx"
)

func validate(t *testing.T, m Module, src, want string) {
	t.Helper()
	n, err := yamlx.Parse("t.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	if err := yamlx.Decode(n, m); err != nil {
		got = err.Error()
	}
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

// spec: Modules/pkg
func TestPkgValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"one", "name: nginx\n", ""},
		{"list", "name: [rspamd, valkey-server, libc6, g++, python3.13]\n", ""},
		{"recommends", "name: postfix\nrecommends: false\n", ""},
		{"absent", "name: exim4\nabsent: true\n", ""},
		{"purge", "name: exim4\nabsent: true\npurge: true\n", ""},
		{"no name", "absent: true\n", `t.yaml:1:1: a pkg step needs name`},
		{"empty list", "name: []\n", `t.yaml:1:7: name: needs at least one package`},
		{"upper case", "name: Nginx\n", `t.yaml:1:7: name: "Nginx" is not a package name`},
		{"version", "name: [curl, nginx=1.2]\n", `t.yaml:1:7: name: "nginx=1.2" is not a package name`},
		{"shell characters", "name: \"nginx; reboot\"\n", `t.yaml:1:7: name: "nginx; reboot" is not a package name`},
		{"deb file", "name: /var/cache/headscale/headscale_0.29.8_linux_arm64.deb\n", `t.yaml:1:7: name: "/var/cache/headscale/headscale_0.29.8_linux_arm64.deb" is not a package name; install a .deb file with a cmd step: apt-get install -y <path>, with an unless`},
		{"deb file name", "name: headscale.deb\n", `t.yaml:1:7: name: "headscale.deb" is not a package name; install a .deb file with a cmd step: apt-get install -y <path>, with an unless`},
		{"trailing dash", "name: [curl, exim4-]\n", `t.yaml:1:7: name: "exim4-" ends in "-", which apt reads as a removal; use absent: true`},
		{"repeated name", "name: [curl, nginx, curl]\n", `t.yaml:1:7: name: curl is in the list twice`},
		{"purge without absent", "name: exim4\npurge: true\n", `t.yaml:2:8: purge: needs absent: true`},
		{"recommends with absent", "name: exim4\nabsent: true\nrecommends: false\n", `t.yaml:3:13: recommends: not with absent: true`},
		{"unknown key", "name: x\nrecomends: false\n", `t.yaml:2:1: unknown key "recomends"; did you mean "recommends"?`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Pkg{}, tt.yaml, tt.want) })
	}
}

// spec: Modules/file, dir, link
func TestDirValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"path", "path: /var/www\n", ""},
		{"all fields", "path: /var/www\nowner: www-data\ngroup: www-data\nmode: \"2750\"\n", ""},
		{"absent", "path: /var/www\nabsent: true\n", ""},
		{"no path", "mode: \"0755\"\n", `t.yaml:1:1: a dir step needs path`},
		{"relative path", "path: var/www\n", `t.yaml:1:7: path: must be an absolute path`},
		{"unclean path", "path: /var/www/\n", `t.yaml:1:7: path: must be a clean path, such as "/var/www"`},
		{"root", "path: /\n", `t.yaml:1:7: path: must not be /`},
		{"bad mode", "path: /x\nmode: \"755\"\n", ""},
		{"not octal", "path: /x\nmode: \"0855\"\n", `t.yaml:2:7: mode: must be an octal mode such as "0755"`},
		{"mode and absent", "path: /x\nmode: \"0755\"\nabsent: true\n", `t.yaml:2:7: mode: not with absent: true`},
		{"owner and absent", "path: /x\nowner: root\nabsent: true\n", `t.yaml:2:8: owner: not with absent: true`},
		{"names with digits", "path: /x\nowner: user1\ngroup: \"g2\"\n", ""},
		{"numeric IDs", "path: /x\nowner: 999\ngroup: 999\n", ""},
		{"quoted numeric IDs", "path: /x\nowner: \"999\"\ngroup: \"50\"\n", ""},
		{"owner ID too large", "path: /x\nowner: \"4294967296\"\n", `t.yaml:2:8: owner: an ID must be below 4294967295`},
		{"group ID too large", "path: /x\ngroup: 4294967295\n", `t.yaml:2:8: group: an ID must be below 4294967295`},
		{"purge", "path: /x\npurge: true\n", ""},
		{"keep globs", "path: /x\npurge: true\nkeep: ['*.db', 'map[0-9].?b']\n", ""},
		{"invalid keep glob", "path: /x\npurge: true\nkeep: ['[']\n", `t.yaml:3:7: keep: invalid glob pattern "[": syntax error in pattern`},
		{"keep and absent", "path: /x\nabsent: true\nkeep: ['*.db']\n", `t.yaml:3:7: keep: not with absent: true`},
		{"keep with a slash", "path: /x\npurge: true\nkeep: ['sub/*.db']\n", `t.yaml:3:7: keep: pattern "sub/*.db" has a /; keep matches names in the directory`},
		{"empty keep pattern", "path: /x\npurge: true\nkeep: ['']\n", `t.yaml:3:7: keep: a pattern is empty`},
		{"keep without purge", "path: /x\nkeep: ['*.db']\n", `t.yaml:2:7: keep: needs purge: true`},
		{"empty keep without purge", "path: /x\nkeep: []\n", `t.yaml:2:7: keep: needs purge: true`},
		{"empty keep and absent", "path: /x\nabsent: true\nkeep: []\n", `t.yaml:3:7: keep: not with absent: true`},
		{"empty keep", "path: /x\npurge: true\nkeep: []\n", ""},
		{"keep scalar", "path: /x\npurge: true\nkeep: '*.db'\n", `t.yaml:3:7: keep: expected a list, got the string "*.db"`},
		{"purge with attributes", "path: /x\nowner: www-data\nrecurse: true\npurge: true\n", ""},
		{"purge and absent", "path: /x\nabsent: true\npurge: true\n", `t.yaml:3:8: purge: not with absent: true`},
		{"replace", "path: /x\nreplace: true\n", ""},
		{"replace and absent", "path: /x\nabsent: true\nreplace: true\n", `t.yaml:3:10: replace: not with absent: true`},
		{"recurse", "path: /x\nowner: www-data\nrecurse: true\n", ""},
		{"recurse and absent", "path: /x\nabsent: true\nrecurse: true\n", `t.yaml:3:10: recurse: not with absent: true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Dir{}, tt.yaml, tt.want) })
	}
}

// spec: Modules/file, dir, link
func TestLinkValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"absolute target", "path: /etc/nginx/sites-enabled/a\ntarget: /etc/nginx/sites-available/a\n", ""},
		{"relative target", "path: /etc/a\ntarget: ../b\n", ""},
		{"absent", "path: /etc/a\nabsent: true\n", ""},
		{"no path", "target: /b\n", `t.yaml:1:1: a link step needs path`},
		{"relative path", "path: a\ntarget: /b\n", `t.yaml:1:7: path: must be an absolute path`},
		{"no target", "path: /a\n", `t.yaml:1:1: a link step needs target, or absent: true`},
		{"empty target", "path: /a\ntarget: \"\"\n", `t.yaml:2:9: target: is empty`},
		{"trailing slash target", "path: /a\ntarget: /etc/nginx/\n", `t.yaml:2:9: target: must be a clean path, such as "/etc/nginx"`},
		{"dot target", "path: /a\ntarget: ./x\n", `t.yaml:2:9: target: must be a clean path, such as "x"`},
		{"double slash target", "path: /a\ntarget: a//b\n", `t.yaml:2:9: target: must be a clean path, such as "a/b"`},
		{"leading dot dot targets", "path: /a\ntarget: ../../lib/x\n", ""},
		{"dot dot only target", "path: /a\ntarget: ../..\n", ""},
		{"control character in target", "path: /a\ntarget: \"/b\\tc\"\n", `t.yaml:2:9: target: has a control character`},
		{"control character in path", "path: \"/a\\nb\"\ntarget: /b\n", `t.yaml:1:7: path: has a control character`},
		{"dot dot after a part", "path: /a\ntarget: a/../b\n", `t.yaml:2:9: target: ".." after another part is not allowed; write the target without it`},
		{"dot dot after leading dot dot", "path: /a\ntarget: ../a/../b\n", `t.yaml:2:9: target: ".." after another part is not allowed; write the target without it`},
		{"dot dot in absolute target", "path: /a\ntarget: /etc/../b\n", `t.yaml:2:9: target: ".." after another part is not allowed; write the target without it`},
		{"dot then dot dot target", "path: /a\ntarget: ./../x\n", `t.yaml:2:9: target: must be a clean path, such as "../x"`},
		{"name that starts with dot dot", "path: /a\ntarget: a/..b\n", ""},
		{"dot dot after a double slash", "path: /a\ntarget: a//../b\n", `t.yaml:2:9: target: ".." after another part is not allowed; write the target without it`},
		{"trailing dot dot", "path: /a\ntarget: a/..\n", `t.yaml:2:9: target: ".." after another part is not allowed; write the target without it`},
		{"target and absent", "path: /a\ntarget: /b\nabsent: true\n", `t.yaml:2:9: target: not with absent: true`},
		{"validate", "path: /a\ntarget: /b\nvalidate: nginx -t\n", ""},
		{"validate and absent", "path: /a\nabsent: true\nvalidate: nginx -t\n", `t.yaml:3:11: validate: not with absent: true`},
		{"empty validate", "path: /a\ntarget: /b\nvalidate: \"\"\n", `t.yaml:3:11: validate: is empty`},
		{"replace", "path: /a\ntarget: /b\nreplace: true\n", ""},
		{"replace and absent", "path: /a\nabsent: true\nreplace: true\n", `t.yaml:3:10: replace: not with absent: true`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Link{}, tt.yaml, tt.want) })
	}
}

// spec: Modules/service and unit
func TestServiceValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"running", "name: nginx\nrunning: true\n", ""},
		{"enabled", "name: nginx.service\nenabled: false\n", ""},
		{"timer", "name: certbot.timer\nrunning: true\nenabled: true\n", ""},
		{"no name", "running: true\n", `t.yaml:1:1: a service step needs name`},
		{"empty name", "name: \"\"\nrunning: true\n", `t.yaml:1:7: name: "" is not a unit name`},
		{"glob", "name: \"ssh*\"\nrunning: false\n", `t.yaml:1:7: name: "ssh*" is not a unit name`},
		{"shell characters", "name: \"a b;$(id)\"\nrunning: true\n", `t.yaml:1:7: name: "a b;$(id)" is not a unit name`},
		{"escaped instance", "name: \"winch@a\\\\x20b\"\nrunning: true\n", ""},
		{"instance", "name: getty@tty1.service\nrunning: true\n", ""},
		{"instance without suffix", "name: getty@tty1\nrunning: true\n", ""},
		{"two ats", "name: a@b@c\nrunning: true\n", ""},
		{"no instance", "name: nginx@\nrunning: true\n", `t.yaml:1:7: name: "nginx@" needs an instance name after "@"`},
		{"template", "name: getty@.service\nenabled: true\n", `t.yaml:1:7: name: "getty@.service" needs an instance name after "@"`},
		{"nothing before at", "name: \"@foo\"\nrunning: true\n", `t.yaml:1:7: name: "@foo" needs a name before "@"`},
		{"only a suffix", "name: .timer\nrunning: true\n", `t.yaml:1:7: name: ".timer" needs a name before the type`},
		{"unknown suffix", "name: \"a@.bar\"\nrunning: true\n", ""},
		{"longest", "name: " + strings.Repeat("a", 247) + "\nrunning: true\n", ""},
		{"too long", "name: " + strings.Repeat("a", 248) + "\nrunning: true\n", `t.yaml:1:7: name: has 256 characters with .service added; a unit name has at most 255`},
		{"longest with suffix", "name: " + strings.Repeat("a", 249) + ".timer\nrunning: true\n", ""},
		{"too long with suffix", "name: " + strings.Repeat("a", 250) + ".timer\nrunning: true\n", `t.yaml:1:7: name: has 256 characters; a unit name has at most 255`},
		{"too long with unknown suffix", "name: " + strings.Repeat("a", 244) + ".bar\nrunning: true\n", `t.yaml:1:7: name: has 256 characters with .service added; a unit name has at most 255`},
		{"nothing to do", "name: nginx\n", `t.yaml:1:1: a service step needs running or enabled`},
		{"restarted", "name: nginx\nrestarted: true\n", ""},
		{"reloaded", "name: nginx\nreloaded: true\n", ""},
		{"reloaded and restarted", "name: nginx\nreloaded: true\nrestarted: true\n", `t.yaml:3:12: a service step has at most one of reloaded and restarted`},
		{"reloaded with running", "name: nginx\nreloaded: true\nrunning: true\n", `t.yaml:3:10: running: not with reloaded: true`},
		{"restarted with enabled", "name: nginx\nrestarted: true\nenabled: true\n", `t.yaml:3:10: enabled: not with restarted: true`},
		{"restarted false", "name: nginx\nrestarted: false\n", `t.yaml:1:1: a service step needs running or enabled`},
		{"yes", "name: nginx\nrunning: yes\n", `t.yaml:2:10: running: expected true or false, got the string "yes"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Service{}, tt.yaml, tt.want) })
	}
}

// spec: Modules/pkg
func TestParseDpkg(t *testing.T) {
	out := "bash\tamd64\tii \t5.2\nexim4\tamd64\trc \t4.98\nheld\tamd64\thi \t1\nheldrc\tamd64\thc \t1\npurged\tamd64\tun \t\n" +
		"libc6\tamd64\tii \t2.41\nlibc6\ti386\trc \t2.40\nlibfoo\tamd64\trc \t1\nlibfoo\tall\tii \t1\nheld2\tamd64\thi \t1\nheld2\ti386\trc \t1\n" +
		"nginx\tamd64\tiF \t1.26.3-3\nlibbar\tall\tii \t2\nlibbar\tamd64\tiU \t3\n" +
		"libz\tamd64\trc \t1\nlibz\ti386\tii \t1\nwine32\ti386\tii \t9\nlibheld\tamd64\tii \t1\nlibheld\ti386\thi \t1\nlibhalf\ti386\tiF \t4\n" +
		"heldnone\t\thn \t\n"
	got, err := parseDpkg(out, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]dpkgPkg{"bash": {state: installed}, "exim4": {state: configFiles},
		"held": {state: installed, held: true}, "heldrc": {state: configFiles, held: true}, "purged": {state: notInstalled},
		"libc6": {state: installed}, "libfoo": {state: installed}, "held2": {state: installed, held: true},
		"nginx": {half: 'F', version: "1.26.3-3"}, "libbar": {state: installed, half: 'U', version: "3"},
		"libz": {state: configFiles}, "libz:i386": {state: installed}, "wine32": {state: notInstalled}, "wine32:i386": {state: installed},
		"libheld": {state: installed}, "libheld:i386": {state: installed, held: true},
		"libhalf": {state: notInstalled}, "libhalf:i386": {half: 'F', version: "4"},
		"heldnone": {held: true}}
	for name, w := range want {
		if got[name] != w {
			t.Errorf("%s = %+v, want %+v", name, got[name], w)
		}
	}
	if got["apache2"] != (dpkgPkg{}) {
		t.Errorf("an unknown package = %+v, want not installed", got["apache2"])
	}
}

// spec: Modules/pkg
func TestOthersHalfDone(t *testing.T) {
	pkgs, _ := parseDpkg("bash\tamd64\tii \t5.2\nnginx\tamd64\tiF \t1.26\nlibfoo\tall\tiU \t1\nlibbar\tamd64\tiHR\t1\nlibbaz\tamd64\tit \t1\nlibqux\tamd64\tiW \t1\n", "amd64")
	tests := []struct {
		name  string
		names []string
		want  string
	}{
		{"all named", []string{"nginx", "libfoo", "libbar", "libbaz", "libqux"}, ""},
		{"half configured", []string{"libfoo", "libbar", "libbaz", "libqux"}, "nginx is half configured: its configuration failed; fix the cause, then run dpkg --configure -a"},
		{"unpacked", []string{"nginx", "libbar", "libbaz", "libqux"}, "libfoo is unpacked: its configuration did not run; fix the cause, then run dpkg --configure -a"},
		{"half installed", []string{"nginx", "libfoo", "libbaz", "libqux"}, "libbar is half installed: its installation failed; fix the cause, then run apt-get install --reinstall libbar"},
		{"triggers pending", []string{"nginx", "libfoo", "libbar", "libqux"}, "libbaz is triggered: its trigger processing did not run; fix the cause, then run dpkg --configure -a"},
		{"triggers awaited", []string{"nginx", "libfoo", "libbar", "libbaz"}, "libqux is awaiting triggers: the trigger processing of another package did not run; fix the cause, then run dpkg --configure -a"},
		{"several, by name", []string{"bash", "libbaz", "libqux"}, "libbar is half installed: its installation failed; fix the cause, then run apt-get install --reinstall libbar\n" +
			"libfoo is unpacked: its configuration did not run; fix the cause, then run dpkg --configure -a\n" +
			"nginx is half configured: its configuration failed; fix the cause, then run dpkg --configure -a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ""
			if err := othersHalfDone(pkgs, tt.names); err != nil {
				got = err.Error()
			}
			if got != tt.want {
				t.Errorf("err = %q, want %q", got, tt.want)
			}
		})
	}
}

// spec: Modules/pkg
func TestOthersHalfDoneNamesTheArchitecture(t *testing.T) {
	pkgs, _ := parseDpkg("libc6\tamd64\tii \t2.41\nlibc6\ti386\tiH \t2.41\n", "amd64")
	err := othersHalfDone(pkgs, []string{"libc6"})
	want := "libc6:i386 is half installed: its installation failed; fix the cause, then run apt-get install --reinstall libc6:i386"
	if err == nil || err.Error() != want {
		t.Errorf("err = %v, want %q", err, want)
	}
}

// spec: Modules/service and unit
func TestParseShow(t *testing.T) {
	got, err := parseShow("Id=nginx.service\nLoadState=loaded\nActiveState=activating\nSubState=auto-restart\nUnitFileState=enabled\nNeedDaemonReload=yes\nDropInPaths=\nTriggeredBy=nginx.socket nginx.path\n")
	want := unitState{id: "nginx.service", load: "loaded", active: "activating", sub: "auto-restart", file: "enabled", reload: true, triggeredBy: []string{"nginx.socket", "nginx.path"}}
	if !reflect.DeepEqual(got, want) || err != nil {
		t.Errorf("got %+v, %v; want %+v", got, err, want)
	}
}

// spec: Modules/service and unit
func TestParseShowBadOutput(t *testing.T) {
	for _, tc := range []struct{ name, out, want string }{
		{"empty", "", "no output"},
		{"junk line", "Id=nginx.service\nLoadState=loaded\nActiveState=active\nFailed to get properties: Access denied\n", `unexpected line "Failed to get properties: Access denied"`},
		{"no Id", "LoadState=loaded\nActiveState=active\n", "no Id line"},
		{"no LoadState", "Id=nginx.service\nActiveState=active\n", "no LoadState line"},
		{"no ActiveState", "Id=nginx.service\nLoadState=loaded\n", "no ActiveState line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseShow(tc.out); err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// spec: Modules/pkg
func TestParseDpkgBadOutput(t *testing.T) {
	for _, tc := range []struct{ name, out, want string }{
		{"empty", "", "no packages in the output"},
		{"junk line", "bash\tamd64\tii \t5.2\ndpkg-query: warning: something\n", `unexpected line "dpkg-query: warning: something"`},
		{"no version", "bash\tamd64\tii \t5.2\nnginx\tamd64\tii \n", `unexpected line "nginx\tamd64\tii "`},
		{"short status", "bash\tamd64\ti\t5.2\n", `unexpected line "bash\tamd64\ti\t5.2"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := parseDpkg(tc.out, "amd64"); err == nil || err.Error() != tc.want {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

// spec: Modules/service and unit
func TestSectionKeys(t *testing.T) {
	type keys = map[string][]string
	for _, tc := range []struct {
		name  string
		units []string
		want  keys
	}{
		{"no section", []string{"[Service]\nExecStart=/bin/true\n"}, keys{}},
		{"WantedBy", []string{"[Install]\nWantedBy=multi-user.target\n"}, keys{"WantedBy": {"multi-user.target"}}},
		{"Alias with spaces", []string{"[Install]\n  Alias = app2.service\n"}, keys{"Alias": {"app2.service"}}},
		{"Also adds its words", []string{"[Install]\nAlso=a.service b.socket\nAlso=c.service\n"}, keys{"Also": {"a.service", "b.socket", "c.service"}}},
		{"key in another section", []string{"[Unit]\nWantedBy=multi-user.target\n[Install]\n"}, keys{}},
		{"comment", []string{"[Install]\n#WantedBy=multi-user.target\n;RequiredBy=a.target\n"}, keys{}},
		{"empty value clears", []string{"[Install]\nUpheldBy=a.target\nUpheldBy=\n"}, keys{}},
		{"a drop-in adds a key", []string{"[Service]\n", "[Install]\nWantedBy=a.target\n"}, keys{"WantedBy": {"a.target"}}},
		{"a drop-in keeps a key", []string{"[Install]\nWantedBy=a.target\n", "[Service]\nNice=5\n"}, keys{"WantedBy": {"a.target"}}},
		{"a drop-in clears a key", []string{"[Install]\nWantedBy=a.target\n", "[Install]\nWantedBy=\n"}, keys{}},
		{"value after an empty one", []string{"[Install]\nRequiredBy=\nRequiredBy=a.target\n"}, keys{"RequiredBy": {"a.target"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var files [][]byte
			for _, u := range tc.units {
				files = append(files, []byte(u))
			}
			if got := sectionKeys(files, "Install"); !maps.EqualFunc(got, tc.want, slices.Equal[[]string]) {
				t.Errorf("sectionKeys = %v, want %v", got, tc.want)
			}
		})
	}
}

// spec: Modules/service and unit
func TestFailedConditions(t *testing.T) {
	for _, tc := range []struct {
		name, out string
		want      []string
	}{
		{"one", "a.service: ConditionPathExists=/ succeeded.\na.service: ConditionPathExists=/x failed.\nConditions failed.\n", []string{"ConditionPathExists=/x"}},
		{"negated", "a.service: ConditionPathExists=!/ failed.\nConditions failed.\n", []string{"ConditionPathExists=!/"}},
		{"a failed trigger before a failed plain condition", "a.service: ConditionPathExists=|/x failed.\na.service: ConditionPathExists=/y failed.\nConditions failed.\n", []string{"ConditionPathExists=/y"}},
		{"all triggers failed", "a.service: ConditionPathExists=|!/ failed.\na.service: ConditionPathExists=|/x failed.\nConditions failed.\n", []string{"ConditionPathExists=|!/", "ConditionPathExists=|/x"}},
		{"an assert", "a.service: AssertPathExists=/x failed.\nAsserts failed.\n", nil},
		{"another unit", "b.service: ConditionPathExists=/x failed.\n", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := failedConditions("a.service", tc.out); !slices.Equal(got, tc.want) {
				t.Errorf("failedConditions = %q, want %q", got, tc.want)
			}
		})
	}
}

// spec: Modules/file, dir, link
func TestTreeCheck(t *testing.T) {
	tests := []struct {
		name    string
		tree    tree
		replace bool
		want    string
		wantErr string
	}{
		{"file", tree{}, true, "remove file /srv/k", ""},
		{"empty directory", tree{dir: true}, true, "remove directory /srv/k: 0 files, 0 directories", ""},
		{"one of each", tree{dir: true, files: 1, dirs: 1}, true, "remove directory /srv/k: 1 file, 1 directory", ""},
		{"many", tree{dir: true, files: 40000, dirs: 12}, true, "remove directory /srv/k: 40000 files, 12 directories", ""},
		{"file without replace", tree{}, false, "", "/srv/k is a file; add replace: true to remove it"},
		{"empty directory without replace", tree{dir: true}, false, "", "/srv/k is an empty directory; add replace: true to remove it"},
		{"files without replace", tree{dir: true, files: 3}, false, "", "/srv/k is a directory with 3 files; add replace: true to remove it"},
		{"directories without replace", tree{dir: true, dirs: 1}, false, "", "/srv/k is a directory with 1 directory; add replace: true to remove it"},
		{"both without replace", tree{dir: true, files: 1, dirs: 2}, false, "", "/srv/k is a directory with 1 file and 2 directories; add replace: true to remove it"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.tree.check("/srv/k", tt.replace, false)
			gotErr := ""
			if err != nil {
				gotErr = err.Error()
			}
			if got != tt.want || gotErr != tt.wantErr {
				t.Errorf("got %q, %q; want %q, %q", got, gotErr, tt.want, tt.wantErr)
			}
		})
	}
	want := "/srv/k is a directory with 3 files; a dir step with source does not replace it: remove it on the host"
	if _, err := (tree{dir: true, files: 3}).check("/srv/k", false, true); err == nil || err.Error() != want {
		t.Errorf("a step of a source directory: got %v, want %s", err, want)
	}
}

// spec: Modules/service and unit
func TestUnitValidate(t *testing.T) {
	tests := []struct {
		name string
		yaml string
		want string
	}{
		{"service", "name: app.service\nsource: app.service\n", ""},
		{"template", "name: app@.service\nsource: app@.service\n", ""},
		{"timer", "name: app.timer\nsource: timers/app.timer\n", ""},
		{"escaped name", "name: \"app\\\\x2dweb.service\"\nsource: a\n", ""},
		{"no type", "name: app\nsource: a\n", `t.yaml:1:7: name: "app" needs a unit type, such as .service or .timer`},
		{"unknown type", "name: app.conf\nsource: a\n", `t.yaml:1:7: name: "app.conf" needs a unit type, such as .service or .timer`},
		{"at without type", "name: app@\nsource: a\n", `t.yaml:1:7: name: "app@" needs a unit type, such as .service or .timer`},
		{"instance without type", "name: app@one\nsource: a\n", `t.yaml:1:7: name: "app@one" needs a unit type, such as .service or .timer`},
		{"scope", "name: app.scope\nsource: a\n", `t.yaml:1:7: name: systemd does not load a .scope unit from a file`},
		{"device", "name: app.device\nsource: a\n", `t.yaml:1:7: name: systemd does not load a .device unit from a file`},
		{"longest", "name: " + strings.Repeat("a", 247) + ".service\nsource: a\n", ""},
		{"empty source", "name: app.service\nsource: \"\"\n", `t.yaml:2:9: source: is empty`},
		{"nothing before at", "name: \"@app.service\"\nsource: a\n", `t.yaml:1:7: name: "@app.service" needs a name before "@"`},
		{"instance", "name: app@one.service\nsource: a\n", `t.yaml:1:7: name: "app@one.service" is an instance; write the template "app@.service", and put instance settings in a drop-in`},
		{"only a type", "name: .service\nsource: a\n", `t.yaml:1:7: name: ".service" needs a name before the type`},
		{"slash", "name: a/b.service\nsource: a\n", `t.yaml:1:7: name: "a/b.service" is not a unit name`},
		{"too long", "name: " + strings.Repeat("a", 248) + ".service\nsource: a\n", `t.yaml:1:7: name: has 256 characters; a unit name has at most 255`},
		{"no source", "name: app.service\n", `t.yaml:1:1: a unit step needs content or source`},
		{"content", "name: app.service\ncontent: \"\"\n", ""},
		{"content and source", "name: app.service\ncontent: a\nsource: a\n", `t.yaml:2:10: a unit step has at most one of content and source`},
		{"absent", "name: app.service\nabsent: true\n", ""},
		{"absent template", "name: app@.service\nabsent: true\n", ""},
		{"absent with source", "name: app.service\nsource: a\nabsent: true\n", `t.yaml:2:9: source: not with absent: true`},
		{"absent with content", "name: app.service\ncontent: a\nabsent: true\n", `t.yaml:2:10: content: not with absent: true`},
		{"absent instance", "name: app@one.service\nabsent: true\n", `t.yaml:1:7: name: "app@one.service" is an instance; write the template "app@.service", and put instance settings in a drop-in`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { validate(t, &Unit{}, tt.yaml, tt.want) })
	}
}

// spec: Remote execution/Helper (a check sends only the hash of the content)
func TestUnitWithoutContent(t *testing.T) {
	u := &Unit{Name: "app.service", Data: []byte("[Service]\n")}
	got := u.WithoutContent().(*Unit)
	if got.Data != nil || got.DataSHA256 != sha(u.Data) || got.Name != u.Name {
		t.Errorf("WithoutContent = %+v", got)
	}
	if u.Data == nil {
		t.Error("WithoutContent changed the step")
	}
}

// spec: CLI/Messages (a missing key is "a <module> step needs <key>")
func TestModuleNouns(t *testing.T) {
	for _, name := range Names() {
		m, _ := New(name)
		n, ok := m.(interface{ Noun() string })
		want := "a " + name + " step"
		if name == "upgrade" {
			want = "an " + name + " step"
		}
		if !ok || n.Noun() != want {
			t.Errorf("%s has no Noun %q", name, want)
		}
	}
}

type said struct {
	Silent
	notes, warns []string
}

func (s *said) Note(text string) { s.notes = append(s.notes, text) }

func (s *said) Warn(text string) { s.warns = append(s.warns, text) }

// fakeCommand puts a command name on PATH that prints out.
func fakeCommand(t *testing.T, name, out string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\ncat <<'EOF'\n" + out + "\nEOF\n"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
}
