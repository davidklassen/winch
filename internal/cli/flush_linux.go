package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// discardInput discards what was typed at the terminal f and not read
// yet. It does nothing when f is not a terminal.
func discardInput(f *os.File) {
	unix.IoctlSetInt(int(f.Fd()), unix.TCFLSH, unix.TCIFLUSH) //nolint:errcheck // not a terminal
}
