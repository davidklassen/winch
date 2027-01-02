package main

import (
	"context"
	"os"
	"runtime/debug"

	"github.com/davidklassen/winch/internal/cli"
	"github.com/davidklassen/winch/internal/remote"
)

func main() {
	var version string
	if info, ok := debug.ReadBuildInfo(); ok {
		version = info.Main.Version
	}
	ctx, stop := cli.Interrupts(context.Background())
	code := cli.Run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, version, remote.Helpers)
	stop()
	os.Exit(code)
}
