package main

import (
	"os"
	"runtime/debug"

	"github.com/davidklassen/winch/internal/cli"
)

func main() {
	var version string
	if info, ok := debug.ReadBuildInfo(); ok {
		version = info.Main.Version
	}
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr, version))
}
