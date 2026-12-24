package integration

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/davidklassen/winch/internal/vmtest"
)

var lab *vmtest.Lab

// releases maps OS to the ID and VERSION_ID of /etc/os-release.
var releases = map[string]string{
	"debian-13":    "debian 13",
	"ubuntu-24.04": "ubuntu 24.04",
	"ubuntu-26.04": "ubuntu 26.04",
}

func TestMain(m *testing.M) {
	os.Exit(run(m))
}

func run(m *testing.M) int {
	if os.Getenv("WINCH_VM_IMAGE") == "" {
		fmt.Println("integration tests skipped: WINCH_VM_IMAGE is not set; run make test-integration")
		return 0
	}
	cfg, err := vmtest.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	dir, err := os.MkdirTemp("", "winch-it-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	lab, err = vmtest.NewLab(context.Background(), dir, cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	code := m.Run()
	if code == 0 {
		os.RemoveAll(dir) //nolint:errcheck // a temporary directory
		return 0
	}
	// Keep the logs, and remove the disk layers of the VMs, which are large.
	disks, _ := filepath.Glob(filepath.Join(dir, "vms", "*", "disk.qcow2"))
	for _, d := range disks {
		os.Remove(d) //nolint:errcheck // only space is lost
	}
	fmt.Fprintf(os.Stderr, "the logs of the VMs are in %s\n", filepath.Join(dir, "vms"))
	return code
}
