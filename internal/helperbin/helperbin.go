// Package helperbin holds the helper binaries that winch sends to hosts.
// make builds them into bin/ before it builds winch. A build without make,
// such as go install, holds none.
package helperbin

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"io/fs"
	"strings"
)

//go:embed bin
var files embed.FS

type Binary struct {
	Arch string
	Gzip []byte
	// SHA256 is the hash of the unpacked helper.
	SHA256 string
}

func New(arch string, data []byte) Binary {
	var z bytes.Buffer
	w := gzip.NewWriter(&z)
	_, _ = w.Write(data)
	_ = w.Close()
	h := sha256.Sum256(data)
	return Binary{Arch: arch, Gzip: z.Bytes(), SHA256: hex.EncodeToString(h[:])}
}

// Binaries returns the helpers in the binary, none in a build without make.
func Binaries() []Binary {
	var bins []Binary
	for _, arch := range []string{"amd64", "arm64"} {
		data, err := files.ReadFile("bin/helper-linux-" + arch + ".gz")
		if err != nil {
			continue
		}
		sum, err := files.ReadFile("bin/helper-linux-" + arch + ".sha256")
		if err != nil {
			continue
		}
		hash, _, _ := strings.Cut(string(sum), " ")
		bins = append(bins, Binary{Arch: arch, Gzip: data, SHA256: hash})
	}
	return bins
}

// Embedded reports whether the binary holds helpers, without reading them.
func Embedded() bool {
	names, _ := fs.Glob(files, "bin/helper-linux-*.gz")
	return len(names) > 0
}
