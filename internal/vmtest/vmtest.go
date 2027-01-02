// Package vmtest starts Debian and Ubuntu VMs in QEMU for integration tests.
// Each VM starts from a saved VM in the cache: a machine that booted once
// with the cloud-init seed and was saved with its memory and disk. A Lab
// holds the SSH key and an ssh wrapper that reads the lab's SSH config, so
// the tests reach each VM by its name.
package vmtest

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type Config struct {
	// OS names the release of the image, such as debian-13.
	OS     string
	Image  string
	Arch   string
	Cache  string
	Online bool
	// Mem and Disk are sizes, such as 1G and 8G.
	Mem, Disk string
}

// Forward forwards a port on 127.0.0.1 of the host to a port of the VM. Start
// ignores Host: the kernel picks a free port, and Forwards returns it.
type Forward struct {
	// Proto is tcp or udp.
	Proto       string
	Guest, Host int
}

func FromEnv() (Config, error) {
	cfg := Config{
		OS:     os.Getenv("WINCH_VM_OS"),
		Image:  os.Getenv("WINCH_VM_IMAGE"),
		Arch:   os.Getenv("WINCH_VM_ARCH"),
		Cache:  os.Getenv("WINCH_VM_CACHE"),
		Online: os.Getenv("WINCH_VM_ONLINE") == "1",
		Mem:    os.Getenv("WINCH_VM_MEM"),
		Disk:   os.Getenv("WINCH_VM_DISK"),
	}
	if cfg.OS == "" || cfg.Image == "" || cfg.Arch == "" || cfg.Cache == "" || cfg.Mem == "" || cfg.Disk == "" {
		return Config{}, errors.New("WINCH_VM_OS, WINCH_VM_IMAGE, WINCH_VM_ARCH, WINCH_VM_CACHE, WINCH_VM_MEM, or WINCH_VM_DISK is not set; run make test-integration")
	}
	if v := os.Getenv("WINCH_VM_ONLINE"); v != "" && v != "1" {
		return Config{}, fmt.Errorf("ONLINE=%s: use ONLINE=1 or no ONLINE", v)
	}
	for _, size := range []struct{ name, value string }{{"MEM", cfg.Mem}, {"DISK", cfg.Disk}} {
		if !sizeRE.MatchString(size.value) {
			return Config{}, fmt.Errorf("%s=%s: use a size such as 4G or 512M", size.name, size.value)
		}
	}
	return cfg, nil
}

// ParseForwards parses the forwards of FORWARD, such as udp:1194,tcp:8080.
func ParseForwards(s string) ([]Forward, error) {
	var forwards []Forward
	for f := range strings.SplitSeq(s, ",") {
		proto, port, _ := strings.Cut(f, ":")
		guest, err := strconv.Atoi(port)
		if proto != "tcp" && proto != "udp" || err != nil || guest < 1 || guest > 65535 {
			return nil, fmt.Errorf("FORWARD=%s: use tcp:<port> or udp:<port>, separated by commas", s)
		}
		forwards = append(forwards, Forward{Proto: proto, Guest: guest})
	}
	return forwards, nil
}

var sizeRE = regexp.MustCompile(`^[1-9][0-9]*[MG]$`)

// Lab is the directory with the SSH files of the VMs, and the saved VM.
type Lab struct {
	dir   string
	cfg   Config
	saved string
}

// NewLab prepares dir: the SSH key, the SSH config, and the ssh wrapper. It
// builds the saved VM when the cache has none for its inputs.
func NewLab(ctx context.Context, dir string, cfg Config) (*Lab, error) {
	for _, d := range []string{"bin", "hosts", "vms"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o755); err != nil {
			return nil, err
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "key"), privateKey, 0o600); err != nil {
		return nil, err
	}
	config := fmt.Sprintf(`Include %[1]s/hosts/*.conf
Host *
  User admin
  IdentityFile %[1]s/key
  IdentitiesOnly yes
  StrictHostKeyChecking no
  UserKnownHostsFile /dev/null
  LogLevel ERROR
`, dir)
	if err := os.WriteFile(filepath.Join(dir, "ssh_config"), []byte(config), 0o644); err != nil {
		return nil, err
	}
	wrapper := fmt.Sprintf("#!/bin/sh\nexec /usr/bin/ssh -F %s/ssh_config \"$@\"\n", dir)
	if err := os.WriteFile(filepath.Join(dir, "bin", "ssh"), []byte(wrapper), 0o755); err != nil {
		return nil, err
	}
	l := &Lab{
		dir: dir,
		cfg: cfg,
	}
	if err := l.ensureSaved(ctx); err != nil {
		return nil, fmt.Errorf("saved VM: %w", err)
	}
	return l, nil
}

func (l *Lab) Online() bool {
	return l.cfg.Online
}

func (l *Lab) OS() string {
	return l.cfg.OS
}

// SSHConfig returns the path of the SSH config that knows every VM.
func (l *Lab) SSHConfig() string {
	return filepath.Join(l.dir, "ssh_config")
}

// writeHost writes the SSH config file of a host through a rename, so a
// parallel ssh never reads half of it.
func (l *Lab) writeHost(name, conf string) error {
	path := filepath.Join(l.dir, "hosts", name+".conf")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, []byte(conf), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func (l *Lab) ssh() string {
	return filepath.Join(l.dir, "bin", "ssh")
}

type VM struct {
	Name     string
	lab      *Lab
	dir      string
	qmp      *qmp
	cmd      *exec.Cmd
	exited   chan struct{}
	watch    *watchdog
	forwards []Forward
}

// Start starts a VM from the saved VM on its own disk layer, with forwards
// in addition to the SSH forward, and sets the VM's clock once SSH works.
func (l *Lab) Start(ctx context.Context, name string, forwards ...Forward) (_ *VM, err error) {
	vm, err := l.boot(ctx, name, filepath.Join(l.dir, "vms", name), filepath.Join(l.saved, "disk.qcow2"),
		netdev(l.cfg.Online, forwards, 0), filepath.Join(l.saved, "state"))
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			vm.Stop()
		}
	}()
	if err := vm.waitRunning(ctx); err != nil {
		return nil, err
	}
	// QEMU writes QMP events to stdout. A full pipe can block QEMU.
	go io.Copy(io.Discard, vm.qmp.r) //nolint:errcheck // the copy ends when QEMU exits
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		if err = vm.setClock(wait); err == nil {
			return vm, nil
		}
		select {
		case <-wait.Done():
			return nil, fmt.Errorf("vm %s does not answer: %w", name, err)
		case <-vm.exited:
			log, _ := os.ReadFile(filepath.Join(vm.dir, "qemu.log"))
			return nil, fmt.Errorf("qemu for vm %s exited: %s", name, log)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// setClock sets the VM's clock to the host's time: the saved VM holds the
// time of its build. The VM asks for the time once the SSH session runs, so
// the setup of the session does not delay it.
func (vm *VM) setClock(ctx context.Context) error {
	cmd := exec.CommandContext(ctx, vm.lab.ssh(), "-o", "ConnectTimeout=5", vm.Name,
		"sudo sh -c "+quote(`echo ready; read t; date -u -s "@$t" >/dev/null`))
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		return err
	}
	if _, err := bufio.NewReader(stdout).ReadString('\n'); err == nil {
		now := time.Now()
		fmt.Fprintf(stdin, "%d.%09d\n", now.Unix(), now.Nanosecond())
	}
	stdin.Close() //nolint:errcheck // Wait reports a broken session
	if err := cmd.Wait(); err != nil {
		return fmt.Errorf("set the clock: %w: %s", err, stderr.String())
	}
	return nil
}

const seedAddr = "10.0.2.100"

// netdev returns the user network of a VM. The forwards bind port 0, so the
// kernel picks free ports. With a seed port, the guest reaches the seed
// server at seedAddr. Offline, restrict=on cuts the VM off from every
// address except that guestfwd.
func netdev(online bool, forwards []Forward, seedPort int) string {
	var s strings.Builder
	s.WriteString("user,id=net0,hostfwd=tcp:127.0.0.1:0-:22")
	for _, f := range forwards {
		fmt.Fprintf(&s, ",hostfwd=%s:127.0.0.1:0-:%d", f.Proto, f.Guest)
	}
	if seedPort != 0 {
		fmt.Fprintf(&s, ",guestfwd=tcp:%s:80-cmd:nc 127.0.0.1 %d", seedAddr, seedPort)
	}
	if !online {
		s.WriteString(",restrict=on")
	}
	return s.String()
}

// qemuArgs returns the QEMU command of a VM. The disk is a throwaway layer,
// so cache=unsafe loses nothing that matters.
func qemuArgs(arch, mem, disk, dir, netdev string) ([]string, error) {
	common := []string{
		"-smp", "2", "-m", mem,
		"-drive", "if=virtio,format=qcow2,cache=unsafe,file=" + disk,
		"-netdev", netdev,
		"-device", "virtio-net-pci,netdev=net0",
		"-smbios", "type=1,serial=ds=nocloud;s=http://" + seedAddr + "/seed/",
		"-display", "none", "-monitor", "none",
		"-serial", "file:" + filepath.Join(dir, "console.log"),
		"-qmp", "stdio",
	}
	switch arch {
	case "arm64":
		bin, err := exec.LookPath("qemu-system-aarch64")
		if err != nil {
			return nil, err
		}
		firmware := filepath.Join(filepath.Dir(bin), "..", "share", "qemu", "edk2-aarch64-code.fd")
		return append([]string{bin, "-machine", "virt", "-accel", "hvf", "-cpu", "host",
			"-drive", "if=pflash,format=raw,readonly=on,file=" + firmware}, common...), nil
	case "amd64":
		bin, err := exec.LookPath("qemu-system-x86_64")
		if err != nil {
			return nil, err
		}
		accel, cpu := "tcg", "max"
		if runtime.GOOS == "linux" && runtime.GOARCH == "amd64" {
			accel, cpu = "kvm", "host"
		}
		return append([]string{bin, "-machine", "q35", "-accel", accel, "-cpu", cpu}, common...), nil
	}
	return nil, fmt.Errorf("unknown architecture %q", arch)
}

// boot starts QEMU on a new disk layer over backing, with its files in dir.
// With state, the VM loads that saved machine; without, it boots.
func (l *Lab) boot(ctx context.Context, name, dir, backing, netdev, state string) (_ *VM, err error) {
	vm := &VM{Name: name, lab: l, dir: dir}
	defer func() {
		if err != nil {
			vm.Stop()
		}
	}()
	if err := os.MkdirAll(vm.dir, 0o755); err != nil {
		return nil, err
	}
	disk := filepath.Join(vm.dir, "disk.qcow2")
	if out, err := exec.CommandContext(ctx, "qemu-img", "create", "-q", "-f", "qcow2", "-F", "qcow2", "-b", backing, disk, l.cfg.Disk).CombinedOutput(); err != nil {
		return nil, fmt.Errorf("qemu-img: %w: %s", err, out)
	}
	args, err := qemuArgs(l.cfg.Arch, l.cfg.Mem, disk, vm.dir, netdev)
	if err != nil {
		return nil, err
	}
	if state != "" {
		args = append(args, "-incoming", "file:"+state)
	}
	logPath := filepath.Join(vm.dir, "qemu.log")
	qemuLog, err := os.Create(logPath)
	if err != nil {
		return nil, err
	}
	defer qemuLog.Close()
	vm.cmd = exec.Command(args[0], args[1:]...)
	vm.cmd.Stderr = qemuLog
	stdin, err := vm.cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := vm.cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := vm.cmd.Start(); err != nil {
		return nil, fmt.Errorf("start qemu: %w", err)
	}
	vm.exited = make(chan struct{})
	go func() {
		vm.cmd.Wait() //nolint:errcheck // Stop kills qemu; wait only notices the exit
		close(vm.exited)
	}()
	if vm.watch, err = startWatchdog(vm.cmd.Process.Pid); err != nil {
		return nil, err
	}
	vm.qmp = &qmp{w: stdin, r: bufio.NewReader(stdout)}
	if _, err := vm.qmp.r.ReadString('\n'); err != nil {
		// QEMU closes stdout when it exits.
		<-vm.exited
		log, _ := os.ReadFile(logPath)
		return nil, fmt.Errorf("vm %s: qmp greeting: %w: %s", name, err, log)
	}
	if err := vm.qmp.call("qmp_capabilities", nil, nil); err != nil {
		return nil, fmt.Errorf("vm %s: %w", name, err)
	}
	if vm.forwards, err = vm.qmp.forwards(); err != nil {
		return nil, fmt.Errorf("vm %s: %w", name, err)
	}
	if err := l.writeHost(name, fmt.Sprintf("Host %s\n  HostName 127.0.0.1\n  Port %d\n", name, vm.HostPort("tcp", 22))); err != nil {
		return nil, err
	}
	return vm, nil
}

// Forwards returns the VM's forwards, sorted by protocol and guest port.
func (vm *VM) Forwards() []Forward {
	return vm.forwards
}

// HostPort returns the host port that forwards to the guest port, or 0.
func (vm *VM) HostPort(proto string, guest int) int {
	for _, f := range vm.forwards {
		if f.Proto == proto && f.Guest == guest {
			return f.Host
		}
	}
	return 0
}

func (vm *VM) waitRunning(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for {
		var st struct{ Status string }
		if err := vm.qmp.call("query-status", nil, &st); err != nil {
			return fmt.Errorf("vm %s: %w", vm.Name, err)
		}
		// The saved VM holds a stopped machine.
		if st.Status == "paused" {
			if err := vm.qmp.call("cont", nil, nil); err != nil {
				return fmt.Errorf("vm %s: %w", vm.Name, err)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("vm %s did not load the saved VM: %w (status %s)", vm.Name, ctx.Err(), st.Status)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func (vm *VM) waitBoot(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	for {
		// ssh exits with 255 until sshd runs.
		r, err := vm.Run(ctx, "cloud-init status --wait --long")
		if err == nil && r.Code == 0 {
			return nil
		}
		if err == nil && r.Code != 255 {
			return fmt.Errorf("vm %s: cloud-init failed: exit %d: %s%s", vm.Name, r.Code, r.Stdout, r.Stderr)
		}
		select {
		case <-ctx.Done():
			log, _ := os.ReadFile(filepath.Join(vm.dir, "console.log"))
			return fmt.Errorf("vm %s did not start: %w\n%s", vm.Name, ctx.Err(), tail(string(log), 30))
		case <-vm.exited:
			log, _ := os.ReadFile(filepath.Join(vm.dir, "qemu.log"))
			return fmt.Errorf("qemu for vm %s exited: %s", vm.Name, log)
		case <-time.After(2 * time.Second):
		}
	}
}

func tail(s string, n int) string {
	lines := strings.Split(s, "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}

type Result struct {
	Stdout, Stderr string
	Code           int
}

// Run runs a shell command as root on the VM over ssh. Run returns an error
// when ssh could not start or the context ended. ssh exits with 255 when
// the connection fails.
func (vm *VM) Run(ctx context.Context, command string) (Result, error) {
	cmd := exec.CommandContext(ctx, vm.lab.ssh(), "-o", "ConnectTimeout=5", vm.Name, "sudo sh -c "+quote(command))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	r := Result{Stdout: stdout.String(), Stderr: stderr.String()}
	if exit, ok := errors.AsType[*exec.ExitError](err); ok {
		r.Code, err = exit.ExitCode(), nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if err != nil {
		return r, fmt.Errorf("vm %s: %s: %w", vm.Name, command, err)
	}
	return r, nil
}

// Freeze stops the QEMU process with SIGSTOP: the VM acts as a host that
// hangs. Nothing runs in the guest, so its timers do not fire, and its
// connections stay open.
func (vm *VM) Freeze() error {
	return vm.cmd.Process.Signal(syscall.SIGSTOP)
}

func (vm *VM) Thaw() error {
	return vm.cmd.Process.Signal(syscall.SIGCONT)
}

// SetLink plugs the network cable of the VM in or out. Without the link,
// the VM runs, and nothing reaches it or leaves it.
func (vm *VM) SetLink(up bool) error {
	// Nothing reads the answer: the lab discards what QEMU sends after
	// the start.
	_, err := fmt.Fprintf(vm.qmp.w, `{"execute":"set_link","arguments":{"name":"net0","up":%t}}`+"\n", up)
	return err
}

// Stop ends the VM. Its files stay in the lab directory.
func (vm *VM) Stop() {
	if vm.watch != nil {
		vm.watch.stop()
		vm.watch = nil
	}
	if vm.exited != nil {
		vm.cmd.Process.Kill() //nolint:errcheck // the VM may have exited
		<-vm.exited
	}
	os.Remove(filepath.Join(vm.lab.dir, "hosts", vm.Name+".conf")) //nolint:errcheck // a failed boot wrote none
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// watchdog kills a process when the test process ends without calling
// stop, for example at the time limit of go test. It reads a pipe whose
// only write end the test process holds, which the kernel closes when the
// test process ends.
type watchdog struct {
	cmd *exec.Cmd
	w   *os.File
}

func startWatchdog(pid int) (*watchdog, error) {
	r, w, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	cmd := exec.Command("sh", "-c", `read _ || kill -9 "$1"`, "sh", strconv.Itoa(pid))
	cmd.Stdin = r
	if err := cmd.Start(); err != nil {
		w.Close()
		return nil, fmt.Errorf("start watchdog: %w", err)
	}
	return &watchdog{cmd: cmd, w: w}, nil
}

// stop ends the watchdog and leaves the process running.
func (d *watchdog) stop() {
	d.w.Write([]byte("\n")) //nolint:errcheck // Stop kills the process next
	d.w.Close()
	d.cmd.Wait() //nolint:errcheck // the watchdog exits 0
}
