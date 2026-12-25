package vmtest

import (
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// manage_etc_hosts: Ubuntu resolves the host name only through DNS, which
// an offline VM does not reach, so each lookup of it takes 10 s. /etc/hosts
// answers at once.
//
// The drop-in of systemd-networkd-wait-online: offline, the VM gets no
// gateway and no DNS from DHCP. Netplan makes each boot wait 2 minutes for
// them before sshd starts, unless a router advertisement gives them; in CI,
// none does. The drop-in sorts after netplan's, so its ExecStart replaces
// netplan's. It waits for an IPv4 address: cloud-init reads the seed over
// IPv4 next. It is not in /etc/systemd/system, which winch tests change.
//
// primary_group: Ubuntu has a group admin, so useradd cannot create the
// user's own group. cloud-init creates a missing group that groups lists,
// but not a missing primary group.
//
// The wait for IPv6: the VM is saved when cloud-init is done. An address
// from a router advertisement is tentative for a second or two, and a VM
// that is saved in that time starts each test with a default route and no
// address to send from.
//
// The removal of 50-landscape-sysinfo: on Ubuntu, every SSH login runs
// landscape-sysinfo when its cache is older than a minute. It takes seconds
// of CPU, so the first login after a minute without logins can miss the
// deadline of a test.
const userData = `#cloud-config
manage_etc_hosts: true
write_files:
  - path: /usr/local/lib/systemd/system/systemd-networkd-wait-online.service.d/99-winch.conf
    content: |
      [Service]
      ExecStart=
      ExecStart=/usr/lib/systemd/systemd-networkd-wait-online --any --ipv4 -o degraded
users:
  - name: admin
    primary_group: admin
    groups: [admin]
    no_user_group: true
    sudo: ALL=(ALL) NOPASSWD:ALL
    shell: /bin/bash
    ssh_authorized_keys: [%[1]q]
ssh_pwauth: false
runcmd:
  - systemctl disable --now $(systemctl list-unit-files --no-legend 'apt-*.timer' | cut -d' ' -f1)
  - systemctl stop 'apt-*.service'
  - rm -f /etc/update-motd.d/50-landscape-sysinfo
  - timeout 60 sh -c 'until ip -6 route show default | grep -q . && ! ip -6 addr show tentative | grep -q .; do sleep 0.2; done'
`

const metaData = "instance-id: base\nlocal-hostname: base\n"

// Without a network-config, cloud-init asks the seed server for one, 11
// times on each boot.
const networkConfig = `version: 2
ethernets:
  net0:
    match:
      name: "e*"
    dhcp4: true
    dhcp6: true
`

var (
	//go:embed testdata/fake_secrets/key
	privateKey []byte
	//go:embed testdata/fake_secrets/key.pub
	publicKey string
)

func seedUserData() string {
	return fmt.Sprintf(userData, strings.TrimSpace(publicKey))
}

func seedHandler() http.Handler {
	seed := map[string]string{
		"/seed/meta-data":      metaData,
		"/seed/user-data":      seedUserData(),
		"/seed/vendor-data":    "",
		"/seed/network-config": networkConfig,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		content, ok := seed[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, content) //nolint:errcheck // the guest asks again
	})
}

type savedInputs struct {
	Image, Seed, QEMU, Flags string
}

func savedName(platform string, in savedInputs) string {
	h := sha256.New()
	// Each part is hashed with its length, so text cannot shift from one part
	// into the next.
	for _, p := range []string{in.Image, in.Seed, in.QEMU, in.Flags} {
		fmt.Fprintf(h, "%d:%s", len(p), p)
	}
	return "saved-" + platform + "-" + hex.EncodeToString(h.Sum(nil))[:12]
}

// platform names the saved VMs of one system and size. A build removes the
// other saved VMs of its platform, so labs of other sizes keep theirs.
func platform(cfg Config) string {
	return cfg.OS + "-" + cfg.Arch + "-" + cfg.Mem + "-" + cfg.Disk
}

func savedNameOf(ctx context.Context, cfg Config) (string, error) {
	f, err := os.Open(cfg.Image)
	if err != nil {
		return "", fmt.Errorf("vm image: %w (run make vm-image)", err)
	}
	defer f.Close() //nolint:errcheck // read only
	image := sha256.New()
	if _, err := io.Copy(image, f); err != nil {
		return "", err
	}
	// The network is host-side: it is not part of the saved machine.
	args, err := qemuArgs(cfg.Arch, cfg.Mem, "DISK", "DIR", "NET")
	if err != nil {
		return "", err
	}
	version, err := exec.CommandContext(ctx, args[0], "--version").Output()
	if err != nil {
		return "", fmt.Errorf("%s --version: %w", args[0], err)
	}
	return savedName(platform(cfg), savedInputs{
		Image: hex.EncodeToString(image.Sum(nil)),
		Seed:  metaData + seedUserData() + networkConfig,
		QEMU:  strings.SplitN(string(version), "\n", 2)[0],
		Flags: strings.Join(args, "\n"),
	}), nil
}

func (l *Lab) ensureSaved(ctx context.Context) error {
	name, err := savedNameOf(ctx, l.cfg)
	if err != nil {
		return err
	}
	l.saved = filepath.Join(l.cfg.Cache, name)
	if _, err := os.Stat(l.saved); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	fmt.Fprintf(os.Stderr, "vmtest: building the saved VM %s\n", name)
	return l.buildSaved(ctx)
}

func (l *Lab) buildSaved(ctx context.Context) error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: seedHandler(), ReadHeaderTimeout: 10 * time.Second}
	go srv.Serve(ln) //nolint:errcheck // Serve returns when Close closes the server
	// Each guest connection holds an nc process until Close ends it.
	defer srv.Close() //nolint:errcheck // the seed is no longer needed
	tmp, err := os.MkdirTemp(l.cfg.Cache, "tmp-saved-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp) //nolint:errcheck // a temporary directory
	vm, err := l.boot(ctx, "base", tmp, l.cfg.Image, netdev(true, nil, ln.Addr().(*net.TCPAddr).Port), "")
	if err != nil {
		return err
	}
	defer vm.Stop()
	if err := vm.waitBoot(ctx); err != nil {
		return err
	}
	if err := vm.save(ctx, filepath.Join(tmp, "state")); err != nil {
		return err
	}
	// QEMU must have exited before the rename.
	vm.Stop()
	if err := os.Rename(tmp, l.saved); err != nil {
		// Another process has built the saved VM first.
		if _, serr := os.Stat(l.saved); serr == nil {
			return nil
		}
		return err
	}
	return removeOthers(l.cfg.Cache, "saved-"+platform(l.cfg)+"-", l.saved)
}

// save stops the VM, writes its machine state to path with a migration, and
// quits QEMU. A migration of a running VM crashes QEMU with HVF.
func (vm *VM) save(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	if err := vm.qmp.call("stop", nil, nil); err != nil {
		return err
	}
	if err := vm.qmp.call("migrate", map[string]string{"uri": "file:" + path}, nil); err != nil {
		return err
	}
	for {
		var st struct {
			Status    string
			ErrorDesc string `json:"error-desc"`
		}
		if err := vm.qmp.call("query-migrate", nil, &st); err != nil {
			return err
		}
		switch st.Status {
		case "completed":
			// QEMU on Linux can close the connection before it answers quit.
			err := vm.qmp.call("quit", nil, nil)
			select {
			case <-vm.exited:
				return nil
			case <-ctx.Done():
				return errors.Join(err, fmt.Errorf("quit QEMU: %w", ctx.Err()))
			}
		case "failed", "cancelled":
			return fmt.Errorf("save the VM: %s %s", st.Status, st.ErrorDesc)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("save the VM: %w", ctx.Err())
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func removeOthers(dir, prefix, keep string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		path := filepath.Join(dir, e.Name())
		if strings.HasPrefix(e.Name(), prefix) && path != keep {
			if err := os.RemoveAll(path); err != nil {
				return err
			}
		}
	}
	return nil
}
