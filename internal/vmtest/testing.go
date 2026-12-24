package vmtest

import (
	"context"
	"testing"
	"time"
)

func (l *Lab) StartVM(t *testing.T, name string, forwards ...Forward) *VM {
	t.Helper()
	start := time.Now()
	vm, err := l.Start(t.Context(), name, forwards...)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("vm %s is ready after %s", name, time.Since(start).Round(time.Millisecond))
	t.Cleanup(vm.Stop)
	// Cleanups run in reverse order, so the VM is still running here.
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		r, err := vm.Run(ctx, "journalctl -n 200 --no-pager")
		if err != nil {
			t.Logf("the journal of vm %s: %v", name, err)
			return
		}
		t.Logf("the journal of vm %s:\n%s", name, r.Stdout)
	})
	return vm
}

func (vm *VM) MustRun(t *testing.T, command string) string {
	t.Helper()
	r, err := vm.Run(t.Context(), command)
	if err != nil {
		t.Fatal(err)
	}
	if r.Code != 0 {
		t.Fatalf("vm %s: %s: exit %d\nstdout:\n%s\nstderr:\n%s", vm.Name, command, r.Code, r.Stdout, r.Stderr)
	}
	return r.Stdout
}
