package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/davidklassen/winch/internal/helper"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// The helper runs as "serve <home directory of the login user> <port of
// sshd that the login came in on>" for winch, and as "timer <process ID
// of the helper>" for the timer of a run.
func run() error {
	if len(os.Args) == 3 && os.Args[1] == "timer" {
		return timer(os.Args[2])
	}
	if len(os.Args) != 4 || os.Args[1] != "serve" {
		return fmt.Errorf("usage: %s serve <home> <port> | timer <pid>", os.Args[0])
	}
	// A login that did not come over SSH has no port.
	port, _ := strconv.Atoi(os.Args[3])
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := helper.Sweep(self, time.Now()); err != nil {
		return err
	}
	// Commands run with umask 022, whatever the umask of the login user.
	syscall.Umask(0o22)
	// On SIGTERM the input of Serve is closed, so that Serve stops
	// the running command.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	r, w := io.Pipe()
	context.AfterFunc(ctx, func() { w.Close() }) //nolint:errcheck // a pipe close does not fail
	go func() {
		io.Copy(w, os.Stdin) //nolint:errcheck // the end of the requests, whatever the reason
		w.Close()            //nolint:errcheck // a pipe close does not fail
	}()
	return helper.Server{Dir: helper.Dir, Grace: helper.Grace, Home: os.Args[2], Port: port, Self: self}.Serve(r, os.Stdout)
}

// File 3 is the pipe from the helper. File 4 is the lock of the timer,
// which stays locked until the timer exits.
func timer(helperPID string) error {
	pid, err := strconv.Atoi(helperPID)
	if err != nil {
		return err
	}
	syscall.Umask(0o22)
	// The runtime can set a deadline only on a file that does not block.
	if err := syscall.SetNonblock(3, true); err != nil {
		return err
	}
	// The commands of the load must not hold the pipe or the lock.
	syscall.CloseOnExec(3)
	syscall.CloseOnExec(4)
	return helper.RunTimer(helper.Dir, os.NewFile(3, "helper"), helper.Deadline, func(force bool) {
		sig := syscall.SIGTERM
		if force {
			sig = syscall.SIGKILL
		}
		syscall.Kill(pid, sig) //nolint:errcheck // a helper that is gone has closed the pipe
	}, helper.LoadAll(context.Background(), helper.Grace))
}
