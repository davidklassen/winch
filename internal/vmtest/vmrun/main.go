// vmrun is the program behind make vm. It starts the VMs demo, demo2, ...
// and keeps them running until Ctrl-C.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"

	"github.com/davidklassen/winch/internal/vmtest"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "vmrun:", err)
		os.Exit(1)
	}
}

func run() error {
	n := flag.Int("n", 1, "the number of VMs")
	flag.Parse()
	if *n < 1 {
		return fmt.Errorf("-n %d: start at least one VM", *n)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cfg, err := vmtest.FromEnv()
	if err != nil {
		return err
	}
	var forwards []vmtest.Forward
	if v := os.Getenv("WINCH_VM_FORWARD"); v != "" {
		if forwards, err = vmtest.ParseForwards(v); err != nil {
			return err
		}
	}
	dir, err := os.MkdirTemp("", "winch-vm-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir) //nolint:errcheck // a temporary directory
	lab, err := vmtest.NewLab(ctx, dir, cfg)
	if err != nil {
		return err
	}
	var names []string
	for i := range *n {
		name := "demo"
		if i > 0 {
			name += strconv.Itoa(i + 1)
		}
		fmt.Printf("starting the VM %s ...\n", name)
		vm, err := lab.Start(ctx, name, forwards...)
		if err != nil {
			return err
		}
		defer vm.Stop()
		names = append(names, name)
		for _, f := range vm.Forwards() {
			fmt.Printf("  %s port %d is 127.0.0.1:%d\n", f.Proto, f.Guest, f.Host)
		}
	}
	fmt.Printf("VMs %s are ready. In another terminal:\n  export PATH=%s/bin:$PATH\n  ssh %s\nCtrl-C stops them.\n", strings.Join(names, ", "), dir, names[0])
	<-ctx.Done()
	return nil
}
