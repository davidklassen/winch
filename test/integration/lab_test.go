package integration

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/vmtest"
)

func TestLab(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "lab")

	// This runs first: a VM that was saved while its IPv6 address was
	// tentative has the address ready about a second after it starts.
	t.Run("the IPv6 address is ready when the VM starts", func(t *testing.T) {
		out := vm.MustRun(t, "ip -6 -o addr show tentative; ip -6 route get 2001:db8::1 | grep -o 'src [^ ]*'")
		if !strings.HasPrefix(out, "src ") || strings.HasPrefix(out, "src fe80:") {
			t.Errorf("got %q, want only the source address of the default route", out)
		}
	})

	t.Run("the VM runs the system of OS and ARCH", func(t *testing.T) {
		out := vm.MustRun(t, ". /etc/os-release && echo $ID $VERSION_ID && uname -s")
		if want := releases[lab.OS()] + "\nLinux\n"; out != want {
			t.Errorf("the VM runs %q, want %q", out, want)
		}
		arch := vm.MustRun(t, "dpkg --print-architecture")
		machine := strings.TrimSpace(vm.MustRun(t, "uname -m"))
		want := map[string]string{"x86_64": "amd64\n", "aarch64": "arm64\n"}[machine]
		if arch != want {
			t.Errorf("dpkg --print-architecture = %q, uname -m = %s", arch, machine)
		}
	})

	t.Run("the clock is the time of the host", func(t *testing.T) {
		out := vm.MustRun(t, "date +%s.%N")
		sec, err := strconv.ParseFloat(strings.TrimSpace(out), 64)
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(time.Unix(0, int64(sec*1e9))).Abs(); d > 2*time.Second {
			t.Errorf("the VM's clock is %s away from the host's", d)
		}
	})

	t.Run("the apt timers are disabled, and no apt run is active", func(t *testing.T) {
		out := vm.MustRun(t, "systemctl list-unit-files --no-legend 'apt-*.timer' | awk '{print $2}' | sort -u; systemctl list-units --no-legend --state=active,activating 'apt-*'; true")
		if out != "disabled\n" {
			t.Errorf("the states of the apt timers, and the active apt units: %q, want %q", out, "disabled\n")
		}
	})

	t.Run("the VM resolves its own host name at once", func(t *testing.T) {
		out := vm.MustRun(t, `python3 -c 'import socket, time; t = time.monotonic(); socket.getfqdn(); print(time.monotonic() - t)'`)
		sec, err := strconv.ParseFloat(strings.TrimSpace(out), 64)
		if err != nil {
			t.Fatal(err)
		}
		if sec > 5 {
			t.Errorf("the lookup of the host name takes %.1fs", sec)
		}
	})

	t.Run("Run keeps stdout, stderr, and the exit code apart", func(t *testing.T) {
		r, err := vm.Run(t.Context(), `printf 'a\r\n\n b \001'; printf 'e\n\n' >&2; id -un >&2; exit 3`)
		if err != nil {
			t.Fatal(err)
		}
		if want := (vmtest.Result{Stdout: "a\r\n\n b \001", Stderr: "e\n\nroot\n", Code: 3}); r != want {
			t.Errorf("Run = %#v, want %#v", r, want)
		}
	})

	if lab.Online() {
		t.Run("online, the VM reaches the internet", func(t *testing.T) {
			vm.MustRun(t, "curl -fsS -m 30 -o /dev/null http://deb.debian.org/debian/")
		})
		return
	}
	t.Run("offline, the VM has no internet", func(t *testing.T) {
		// curl exits 6 when it cannot resolve the name, 7 when it cannot
		// connect, and 28 on the timeout.
		for _, url := range []string{"http://deb.debian.org/debian/", "http://151.101.2.132/"} {
			r, err := vm.Run(t.Context(), "curl -s -m 5 -o /dev/null "+url)
			if err != nil {
				t.Fatal(err)
			}
			if r.Code != 6 && r.Code != 7 && r.Code != 28 {
				t.Errorf("curl %s: exit %d, want 6, 7, or 28", url, r.Code)
			}
		}
	})
}

func TestLabFreeze(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "labfreeze")
	if err := vm.Freeze(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if r, err := vm.Run(ctx, "true"); err != nil || r.Code != 255 {
		t.Errorf("Run on a frozen VM = %#v, %v; want the code 255 of ssh", r, err)
	}
	if err := vm.Thaw(); err != nil {
		t.Fatal(err)
	}
	vm.MustRun(t, "true")
}

func TestLabForward(t *testing.T) {
	t.Parallel()
	vm := lab.StartVM(t, "labforward", vmtest.Forward{Proto: "udp", Guest: 1194})
	port := vm.HostPort("udp", 1194)
	if port == 0 {
		t.Fatalf("no forward of UDP port 1194 in %v", vm.Forwards())
	}
	got := make(chan string, 1)
	go func() {
		r, err := vm.Run(t.Context(), `python3 -c 'import socket; s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM); s.bind(("", 1194)); s.settimeout(30); print(s.recv(100).decode())'`)
		if err != nil {
			r.Stdout = err.Error()
		}
		got <- r.Stdout
	}()
	conn, err := net.Dial("udp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck // a UDP close has nothing to flush
	// Packets sent before the VM listens are lost.
	for {
		if _, err := conn.Write([]byte("hello")); err != nil {
			t.Fatal(err)
		}
		select {
		case out := <-got:
			if out != "hello\n" {
				t.Errorf("the VM got %q, want hello", out)
			}
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
}
