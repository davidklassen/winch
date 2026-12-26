package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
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

func run() error {
	self, err := os.Executable()
	if err != nil {
		return err
	}
	if err := helper.Sweep(self, time.Now()); err != nil {
		return err
	}
	// The umask of the login user does not reach the commands.
	syscall.Umask(0o22)
	// SIGTERM ends the requests, so that Serve stops the command.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	r, w := io.Pipe()
	context.AfterFunc(ctx, func() { w.Close() }) //nolint:errcheck // a pipe close does not fail
	go func() {
		io.Copy(w, os.Stdin) //nolint:errcheck // the end of the requests, whatever the reason
		w.Close()            //nolint:errcheck // a pipe close does not fail
	}()
	return helper.Serve(helper.Dir, helper.Grace, r, os.Stdout)
}
