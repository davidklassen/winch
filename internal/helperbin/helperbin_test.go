package helperbin

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"debug/elf"
	"encoding/hex"
	"io"
	"testing"
)

// spec: Remote execution/Helper; Remote execution/Facts
func TestBinariesMatchArch(t *testing.T) {
	machines := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}
	bins := Binaries()
	if len(bins) != len(machines) || !Embedded() {
		t.Fatalf("%d helpers, embedded %t; want %d", len(bins), Embedded(), len(machines))
	}
	for _, b := range bins {
		r, err := gzip.NewReader(bytes.NewReader(b.Gzip))
		if err != nil {
			t.Fatalf("%s: %v", b.Arch, err)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("%s: %v", b.Arch, err)
		}
		if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != b.SHA256 {
			t.Errorf("helper %s has the hash %x, want %s", b.Arch, sum, b.SHA256)
		}
		f, err := elf.NewFile(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", b.Arch, err)
		}
		if want := machines[b.Arch]; f.Machine != want {
			t.Errorf("helper %s is built for %s, want %s", b.Arch, f.Machine, want)
		}
	}
}
