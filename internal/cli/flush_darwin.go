package cli

import (
	"os"

	"golang.org/x/sys/unix"
)

// fread is FREAD from sys/fcntl.h. It makes TIOCFLUSH discard the input queue.
const fread = 1

// discardInput discards what was typed at the terminal f and not read
// yet. It does nothing when f is not a terminal.
func discardInput(f *os.File) {
	unix.IoctlSetPointerInt(int(f.Fd()), unix.TIOCFLUSH, fread) //nolint:errcheck // not a terminal
}
