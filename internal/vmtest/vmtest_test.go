package vmtest

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func TestSavedName(t *testing.T) {
	base := savedInputs{Image: "aa", Seed: "seed", QEMU: "QEMU emulator version 10.2.0", Flags: "-smp 2 -m 1G"}
	name := savedName("debian-13-arm64-1G-8G", base)
	if name != savedName("debian-13-arm64-1G-8G", base) {
		t.Fatal("equal inputs give two names")
	}
	if !strings.HasPrefix(name, "saved-debian-13-arm64-1G-8G-") {
		t.Errorf("name = %q, want the prefix saved-debian-13-arm64-1G-8G-", name)
	}
	for _, c := range []struct {
		name string
		edit func(*savedInputs)
	}{
		{"image", func(in *savedInputs) { in.Image = "ab" }},
		{"seed", func(in *savedInputs) { in.Seed = "seed2" }},
		{"QEMU version", func(in *savedInputs) { in.QEMU = "QEMU emulator version 10.2.1" }},
		{"flags", func(in *savedInputs) { in.Flags = "-smp 2 -m 2G" }},
		// Text that moves from one input to the next changes the name.
		{"a boundary", func(in *savedInputs) { in.Seed, in.QEMU = "seedQ", "EMU emulator version 10.2.0" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := base
			c.edit(&in)
			if got := savedName("debian-13-arm64-1G-8G", in); got == name {
				t.Errorf("a changed %s keeps the name %s", c.name, name)
			}
		})
	}
	if savedName("debian-13-amd64-1G-8G", base) == name {
		t.Error("another platform keeps the name")
	}
}

func fakeBin(t *testing.T, scripts map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, script := range scripts {
		writeScript(t, filepath.Join(dir, name), "#!/bin/sh\n"+script+"\n")
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	return dir
}

// writeScript writes an executable file. A child that forks while the file
// is open for writing holds the file open until its exec, and an exec of the
// file in that time fails with ETXTBSY (Go issue 22315). The fork lock keeps
// forks out while the file is open.
func writeScript(t *testing.T, path, script string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestSavedNameOfConfig(t *testing.T) {
	fakeBin(t, map[string]string{"qemu-system-x86_64": "echo 'QEMU emulator version 10.2.0'; echo 'Copyright'"})
	dir := t.TempDir()
	image, other := filepath.Join(dir, "image.qcow2"), filepath.Join(dir, "other.qcow2")
	for path, content := range map[string]string{image: "image", other: "other"} {
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	base := Config{OS: "debian-13", Image: image, Arch: "amd64", Mem: "1G", Disk: "8G"}
	want, err := savedNameOf(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	if prefix := "saved-debian-13-amd64-1G-8G-"; !strings.HasPrefix(want, prefix) {
		t.Errorf("name = %s, want the prefix %s", want, prefix)
	}
	for _, c := range []struct {
		name string
		edit func(*Config)
		same bool
	}{
		// Building a saved VM removes the other saved VMs of its platform,
		// which a lab of another size may still use.
		{name: "memory", edit: func(cfg *Config) { cfg.Mem = "4G" }},
		{name: "disk", edit: func(cfg *Config) { cfg.Disk = "16G" }},
		{name: "OS", edit: func(cfg *Config) { cfg.OS = "ubuntu-24.04" }},
		{name: "image", edit: func(cfg *Config) { cfg.Image = other }},
		// The network is not part of the saved machine.
		{name: "online", edit: func(cfg *Config) { cfg.Online = true }, same: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := base
			c.edit(&cfg)
			got, err := savedNameOf(t.Context(), cfg)
			if err != nil {
				t.Fatal(err)
			}
			if c.same && got != want {
				t.Errorf("a changed %s gives %s, want %s", c.name, got, want)
			}
			if !c.same && got == want {
				t.Errorf("a changed %s keeps the name %s", c.name, want)
			}
		})
	}
	t.Run("QEMU version", func(t *testing.T) {
		fakeBin(t, map[string]string{"qemu-system-x86_64": "echo 'QEMU emulator version 10.2.1'"})
		if got, err := savedNameOf(t.Context(), base); err != nil || got == want {
			t.Errorf("a new QEMU gives %s, %v; want a name other than %s", got, err, want)
		}
	})
}

func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	base := map[string]string{
		"WINCH_VM_OS": "debian-13", "WINCH_VM_IMAGE": "/c/image.qcow2",
		"WINCH_VM_ARCH": "arm64", "WINCH_VM_CACHE": "/c", "WINCH_VM_ONLINE": "",
		"WINCH_VM_MEM": "1G", "WINCH_VM_DISK": "8G",
	}
	for k, v := range base {
		if e, ok := env[k]; ok {
			v = e
		}
		t.Setenv(k, v)
	}
}

func TestFromEnv(t *testing.T) {
	setEnv(t, nil)
	cfg, err := FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	want := Config{OS: "debian-13", Image: "/c/image.qcow2", Arch: "arm64", Cache: "/c", Mem: "1G", Disk: "8G"}
	if fmt.Sprint(cfg) != fmt.Sprint(want) {
		t.Errorf("FromEnv = %+v, want %+v", cfg, want)
	}
}

func TestFromEnvValues(t *testing.T) {
	for _, c := range []struct {
		name    string
		env     map[string]string
		check   func(Config) bool
		wantErr string
	}{
		{name: "online", env: map[string]string{"WINCH_VM_ONLINE": "1"}, check: func(c Config) bool { return c.Online }},
		{name: "online yes", env: map[string]string{"WINCH_VM_ONLINE": "yes"}, wantErr: "ONLINE=yes"},
		{name: "online 0", env: map[string]string{"WINCH_VM_ONLINE": "0"}, wantErr: "ONLINE=0"},
		{name: "megabytes", env: map[string]string{"WINCH_VM_MEM": "4096M"}, check: func(c Config) bool { return c.Mem == "4096M" }},
		{name: "memory without a unit", env: map[string]string{"WINCH_VM_MEM": "1024"}, wantErr: "MEM=1024"},
		{name: "disk in terabytes", env: map[string]string{"WINCH_VM_DISK": "1T"}, wantErr: "DISK=1T"},
		{name: "a path in the disk", env: map[string]string{"WINCH_VM_DISK": "../8G"}, wantErr: "DISK=../8G"},
		{name: "no disk", env: map[string]string{"WINCH_VM_DISK": ""}, wantErr: "WINCH_VM_DISK"},
		{name: "no OS", env: map[string]string{"WINCH_VM_OS": ""}, wantErr: "WINCH_VM_OS"},
	} {
		t.Run(c.name, func(t *testing.T) {
			setEnv(t, c.env)
			cfg, err := FromEnv()
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Errorf("FromEnv = %v, want an error with %q", err, c.wantErr)
				}
				return
			}
			if err != nil || !c.check(cfg) {
				t.Errorf("FromEnv = %+v, %v", cfg, err)
			}
		})
	}
}

func TestParseForwards(t *testing.T) {
	got, err := ParseForwards("udp:1194,tcp:8080")
	if want := []Forward{{Proto: "udp", Guest: 1194}, {Proto: "tcp", Guest: 8080}}; err != nil || !slices.Equal(got, want) {
		t.Errorf("ParseForwards = %v, %v; want %v", got, err, want)
	}
	for _, s := range []string{"1194", "sctp:1194", "udp:0", "udp:65536", "udp:1194,"} {
		if _, err := ParseForwards(s); err == nil || !strings.Contains(err.Error(), "FORWARD="+s+":") {
			t.Errorf("ParseForwards(%q) = %v, want an error that names it", s, err)
		}
	}
}

func TestRemoveOthers(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"saved-debian-13-arm64-1G-8G-a", "saved-debian-13-arm64-1G-8G-b", "saved-debian-13-arm64-2G-8G-a", "snapshot-debian-13-arm64-1G-8G-a", "tmp-saved-1"} {
		if err := os.Mkdir(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := removeOthers(dir, "saved-debian-13-arm64-1G-8G-", filepath.Join(dir, "saved-debian-13-arm64-1G-8G-b")); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		got = append(got, e.Name())
	}
	if want := "saved-debian-13-arm64-1G-8G-b saved-debian-13-arm64-2G-8G-a snapshot-debian-13-arm64-1G-8G-a tmp-saved-1"; strings.Join(got, " ") != want {
		t.Errorf("entries = %v, want %s", got, want)
	}
}

// fakeVM returns a VM whose ssh is the script. The script gets the arguments
// of ssh: -o, ConnectTimeout=5, the name, and the remote command. A sudo in
// the same directory runs its arguments.
func fakeVM(t *testing.T, ssh string) *VM {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeScript(t, filepath.Join(dir, "bin", "ssh"), "#!/bin/sh\nPATH="+dir+"/bin:$PATH\n"+ssh+"\n")
	writeScript(t, filepath.Join(dir, "bin", "sudo"), "#!/bin/sh\nexec \"$@\"\n")
	return &VM{Name: "demo", lab: &Lab{dir: dir}, dir: dir}
}

func TestRun(t *testing.T) {
	vm := fakeVM(t, `eval "$4"`)
	r, err := vm.Run(t.Context(), `printf 'a\r\n\n b \001'; printf 'e\n\n' >&2; exit 3`)
	if err != nil {
		t.Fatal(err)
	}
	if want := (Result{Stdout: "a\r\n\n b \001", Stderr: "e\n\n", Code: 3}); r != want {
		t.Errorf("Run = %#v, want %#v", r, want)
	}
	r, err = vm.Run(t.Context(), "echo \"it's $(id -u)\" | tr a-z A-Z")
	if err != nil || r.Stdout != "IT'S "+fmt.Sprint(os.Getuid())+"\n" || r.Code != 0 {
		t.Errorf("Run = %#v, %v; want the quoted command to run", r, err)
	}
}

func TestWaitBoot(t *testing.T) {
	// cloud-init gives its errors only with --long, and the output must not
	// go to /dev/null.
	report := `case "$4" in *">/dev/null"*) ;; *--long*) echo 'errors: boom' ;; esac; `
	for _, c := range []struct {
		name string
		ssh  string
		// want holds the parts of the error; none means success.
		want []string
		// wait is the time between two runs of ssh.
		wait time.Duration
		// The fake clock of a synctest bubble stops while ssh runs, so
		// the time limit cannot end a running ssh.
		realClock bool
	}{
		{name: "done", ssh: "exit 0"},
		{name: "ssh fails first", ssh: `[ -e "$0.ran" ] && exit 0; touch "$0.ran"; echo 'ssh: connect to host 127.0.0.1 port 2201: Connection refused' >&2; exit 255`, wait: 2 * time.Second},
		{name: "error", ssh: report + "exit 1", want: []string{"cloud-init failed", "errors: boom"}},
		{name: "recoverable error", ssh: report + "exit 2", want: []string{"cloud-init failed", "errors: boom"}},
		{name: "time limit", ssh: "exec sleep 30", want: []string{"did not start", "deadline exceeded"}, realClock: true},
	} {
		test := func(t *testing.T) {
			vm := fakeVM(t, c.ssh)
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			start := time.Now()
			err := vm.waitBoot(ctx)
			if elapsed := time.Since(start); !c.realClock && elapsed != c.wait {
				t.Errorf("waitBoot took %s, want %s", elapsed, c.wait)
			}
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("waitBoot = %v, want nil", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("waitBoot = nil, want an error with %q", c.want)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("waitBoot = %v, want %q in it", err, w)
				}
			}
		}
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if c.realClock {
				test(t)
				return
			}
			synctest.Test(t, test)
		})
	}
}

func TestWatchdog(t *testing.T) {
	for _, c := range []struct {
		name string
		stop bool
	}{
		{name: "the test process ends", stop: false},
		{name: "stop", stop: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			qemu := exec.Command("sleep", "30")
			if err := qemu.Start(); err != nil {
				t.Fatal(err)
			}
			exited := make(chan struct{})
			go func() {
				qemu.Wait() //nolint:errcheck // the test kills it
				close(exited)
			}()
			defer func() {
				qemu.Process.Kill() //nolint:errcheck // it may have exited
				<-exited
			}()
			d, err := startWatchdog(qemu.Process.Pid)
			if err != nil {
				t.Fatal(err)
			}
			if c.stop {
				d.stop()
			} else {
				// The kernel closes the pipe when the test process ends.
				d.w.Close()        //nolint:errcheck // the test reads the effect
				defer d.cmd.Wait() //nolint:errcheck // the watchdog exits after its kill
			}
			select {
			case <-exited:
				if c.stop {
					t.Error("the watchdog killed the process after stop")
				}
			case <-time.After(2 * time.Second):
				if !c.stop {
					t.Error("the process runs 2s after the pipe closed")
				}
			}
		})
	}
}

func TestBoot(t *testing.T) {
	usernet := `  Protocol[State]    FD  Source Address  Port   Dest. Address  Port RecvQ SendQ\r\n  UDP[HOST_FORWARD]   14       127.0.0.1 56635       10.0.2.15  1194     0     0\r\n  TCP[HOST_FORWARD]   12       127.0.0.1 56633       10.0.2.15    22     0     0\r\n`
	// The fake QEMU exits when a command is not the expected one.
	greet := `expect() { read cmd; case "$cmd" in *"$1"*) ;; *) exit 1 ;; esac; }
echo '{"QMP": {}}'; expect qmp_capabilities; echo '{"return": {}}'; expect 'info usernet'
`
	for _, c := range []struct {
		name string
		qemu string
		// want holds the parts of the error; none means success.
		want []string
	}{
		{name: "forward", qemu: greet + fmt.Sprintf(`printf '%%s\n' '{"return": "%s"}'`, usernet)},
		{name: "no forward", qemu: greet + `echo '{"return": ""}'`, want: []string{"vm demo", "no SSH forward"}},
		{name: "only a UDP forward of port 22", qemu: greet + `printf '%s\n' '{"return": "  UDP[HOST_FORWARD]   14       127.0.0.1 56635       10.0.2.15    22     0     0\r\n"}'`,
			want: []string{"vm demo", "no SSH forward"}},
		{name: "QEMU fails", qemu: "echo boom >&2; exit 1", want: []string{"vm demo", "boom"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			bin := fakeBin(t, map[string]string{
				"qemu-img":           `printf '%s\n' "$@" > "$0.args"`,
				"qemu-system-x86_64": `printf '%s\n' "$@" > "$0.args"` + "\n" + c.qemu + "\nexec sleep 30",
			})
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, "hosts"), 0o755); err != nil {
				t.Fatal(err)
			}
			l := &Lab{dir: dir, cfg: Config{Arch: "amd64", Mem: "2G", Disk: "16G"}}
			vm, err := l.boot(t.Context(), "demo", filepath.Join(dir, "vms", "demo"), "base.qcow2", "user,id=net0,hostfwd=udp:127.0.0.1:0-:1194", "")
			if vm != nil {
				defer vm.Stop()
			}
			if img, _ := os.ReadFile(filepath.Join(bin, "qemu-img.args")); !bytes.HasSuffix(img, []byte("\nbase.qcow2\n"+filepath.Join(dir, "vms", "demo", "disk.qcow2")+"\n16G\n")) {
				t.Errorf("qemu-img arguments %q, want the backing file, the disk, and the size 16G last", img)
			}
			args, _ := os.ReadFile(filepath.Join(bin, "qemu-system-x86_64.args"))
			for _, w := range []string{
				"\n-qmp\nstdio\n", "\n-m\n2G\n", "\n-netdev\nuser,id=net0,hostfwd=udp:127.0.0.1:0-:1194\n",
				"\n-drive\nif=virtio,format=qcow2,cache=unsafe,file=" + filepath.Join(dir, "vms", "demo", "disk.qcow2") + "\n",
				"\n-serial\nfile:" + filepath.Join(dir, "vms", "demo", "console.log") + "\n",
			} {
				if !bytes.Contains(args, []byte(w)) {
					t.Errorf("QEMU arguments %q, want %q in them", args, w)
				}
			}
			if len(c.want) == 0 {
				if err != nil {
					t.Fatalf("boot = %v, want nil", err)
				}
				conf, _ := os.ReadFile(filepath.Join(dir, "hosts", "demo.conf"))
				if want := "Host demo\n  HostName 127.0.0.1\n  Port 56633\n"; string(conf) != want {
					t.Errorf("host config = %q, want %q", conf, want)
				}
				want := []Forward{{"tcp", 22, 56633}, {"udp", 1194, 56635}}
				if !slices.Equal(vm.Forwards(), want) {
					t.Errorf("forwards = %v, want %v", vm.Forwards(), want)
				}
				vm.Stop()
				if _, err := os.Stat(filepath.Join(dir, "hosts", "demo.conf")); !os.IsNotExist(err) {
					t.Errorf("the host config is there after Stop: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("boot = nil, want an error with %q", c.want)
			}
			for _, w := range c.want {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("boot = %v, want %q in it", err, w)
				}
			}
		})
	}
}
