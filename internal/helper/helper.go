// Package helper is the program that winch sends to a host. It runs as
// root and serves the requests of one winch over its stdin and stdout.
package helper

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Dir is where winch keeps its helpers and its state on a host.
const Dir = "/var/lib/winch"

// Request is one message from winch. Stdin and EOF belong to the command
// that the last Run started.
type Request struct {
	Lock  string // take the host for the run with this name
	Facts bool
	Run   *Command
	Stdin []byte
	EOF   bool
}

type Command struct {
	Script string
	Limit  time.Duration
}

// Window is the number of stdin chunks that winch sends without an Ack.
// It limits what the helper buffers for a command that does not read.
const Window = 32

// Reply is one message to winch. Done ends the replies to a request. Ack
// acknowledges one stdin chunk that was written to the command.
type Reply struct {
	Stdout, Stderr []byte
	Ack            bool
	Done           bool
	Code           int
	Err            string
	Facts          Facts
}

type Facts struct {
	OS struct {
		ID, Version, Codename, Arch string
	}
	RebootRequired bool
	SSH            struct {
		Ed25519, ECDSA, RSA string
	}
	Net struct {
		IPv4, IPv6 string
	}
}

// Serve answers the requests on r until r ends. Then it stops the command
// that still runs, and gives up the lock in dir.
func Serve(dir string, r io.Reader, w io.Writer) error {
	// The host stays taken until the command has stopped.
	var held *os.File
	defer func() {
		if held != nil {
			held.Close() //nolint:errcheck // nothing to flush
		}
	}()
	ctx, cancel := context.WithCancel(context.Background())
	var running sync.WaitGroup
	defer running.Wait()
	defer cancel()

	var mu sync.Mutex
	enc := gob.NewEncoder(w)
	// A reply that cannot be sent means that winch is gone, and r ends too.
	send := func(r Reply) {
		mu.Lock()
		defer mu.Unlock()
		enc.Encode(r) //nolint:errcheck // see above
	}
	errText := func(err error) string {
		if err != nil {
			return err.Error()
		}
		return ""
	}

	var stdin chan<- Request
	dec := gob.NewDecoder(r)
	for {
		var req Request
		if err := dec.Decode(&req); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		switch {
		case req.Lock != "":
			var err error
			held, err = lock(dir, req.Lock)
			send(Reply{Done: true, Err: errText(err)})
		case req.Facts:
			facts, err := readFacts()
			send(Reply{Done: true, Facts: facts, Err: errText(err)})
		case req.Run != nil:
			var err error
			if stdin, err = start(ctx, *req.Run, send, &running); err != nil {
				send(Reply{Done: true, Err: err.Error()})
			}
		case stdin != nil:
			stdin <- req
		}
	}
}

// lock writes the helper's process ID and the name of the run into the lock
// file, where a second run reads them. The kernel frees the lock when the
// helper ends, however it ends.
func lock(dir, name string) (*os.File, error) {
	// A second run waits here while the first one writes its name.
	d, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer d.Close() //nolint:errcheck // opened for reading
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := io.ReadAll(f)
		f.Close() //nolint:errcheck // nothing was written
		pid, run, _ := strings.Cut(string(holder), " ")
		return nil, fmt.Errorf("another run holds the host: %s (helper process %[2]s); if that run is gone, end it with sudo kill %[2]s on the host", run, pid)
	}
	if err = f.Truncate(0); err == nil {
		_, err = fmt.Fprintf(f, "%d %s", os.Getpid(), name)
	}
	if err != nil {
		f.Close() //nolint:errcheck // the write failed
		return nil, err
	}
	return f, nil
}

type writer func([]byte)

func (w writer) Write(p []byte) (int, error) {
	w(p)
	return len(p), nil
}

// start returns where the stdin of the command goes. When the command
// ends, it sends the last reply.
func start(ctx context.Context, c Command, send func(Reply), running *sync.WaitGroup) (chan<- Request, error) {
	// sh reads the script from a pipe, so that no process list shows it.
	script, scriptW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer script.Close() //nolint:errcheck // sh has its own descriptor
	ctx, cancel := context.WithTimeout(ctx, c.Limit)
	cmd := exec.CommandContext(ctx, "sh", "-e", "/dev/fd/3")
	// The limit, and the end of the connection, stop sh while it runs. After
	// sh has ended, the processes that it left go on.
	var stopped time.Time
	cmd.Cancel = func() error {
		stopped = time.Now()
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = 10 * time.Second
	cmd.ExtraFiles = []*os.File{script}
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=/root",
		"USER=root", "LOGNAME=root", "LC_ALL=C.UTF-8"}
	cmd.Stdout = writer(func(p []byte) { send(Reply{Stdout: p}) })
	cmd.Stderr = writer(func(p []byte) { send(Reply{Stderr: p}) })
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		cancel()
		scriptW.Close() //nolint:errcheck // nothing was written
		return nil, err
	}
	// A command that does not read its stdin blocks the write, and must not
	// block the requests: the end of the requests stops the command.
	input := make(chan Request, Window)
	ended := make(chan struct{})
	var writing sync.WaitGroup
	writing.Go(func() {
		for {
			select {
			case req := <-input:
				// The write fails when the command has exited or has closed
				// its stdin.
				_, err := stdin.Write(req.Stdin)
				if req.EOF {
					stdin.Close() //nolint:errcheck // see above
				}
				if err == nil {
					send(Reply{Ack: true})
				}
			case <-ended:
				return
			}
		}
	})
	running.Go(func() {
		defer cancel()
		// The write fails when sh ends before it has read the whole script.
		io.WriteString(scriptW, c.Script) //nolint:errcheck // see above
		scriptW.Close()                   //nolint:errcheck // see above
		err := cmd.Wait()
		close(ended)
		writing.Wait()
		r := Reply{Done: true}
		exit, exited := errors.AsType[*exec.ExitError](err)
		switch {
		case !stopped.IsZero():
			// A process whose output goes elsewhere can outlive sh.
			for time.Since(stopped) < 10*time.Second && syscall.Kill(-cmd.Process.Pid, 0) == nil {
				time.Sleep(50 * time.Millisecond)
			}
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // the processes have ended
			// 10m, not 10m0s.
			limit := c.Limit.String()
			if strings.HasSuffix(limit, "m0s") {
				limit = strings.TrimSuffix(limit, "0s")
			}
			if strings.HasSuffix(limit, "h0m") {
				limit = strings.TrimSuffix(limit, "0m")
			}
			r.Err = "the command ran longer than its limit of " + limit
		case exited && exit.Exited():
			r.Code = exit.ExitCode()
		case exited:
			r.Err = fmt.Sprintf("the command was killed by signal %d", exit.Sys().(syscall.WaitStatus).Signal())
		// sh has ended, and a process that it left holds the output.
		case err != nil && !errors.Is(err, exec.ErrWaitDelay):
			r.Err = err.Error()
		}
		send(r)
	})
	return input, nil
}

func readFacts() (Facts, error) {
	var f Facts
	release, err := os.ReadFile("/etc/os-release")
	if err != nil {
		return f, err
	}
	f.OS.ID, f.OS.Version, f.OS.Codename = osRelease(string(release))
	if f.OS.ID == "" {
		return f, errors.New("/etc/os-release has no ID")
	}
	f.OS.Arch = runtime.GOARCH
	_, err = os.Stat("/var/run/reboot-required")
	f.RebootRequired = err == nil
	for name, key := range map[string]*string{"ed25519": &f.SSH.Ed25519, "ecdsa": &f.SSH.ECDSA, "rsa": &f.SSH.RSA} {
		// A host without a key of this type has no such file.
		text, _ := os.ReadFile("/etc/ssh/ssh_host_" + name + "_key.pub")
		// The key without its comment.
		if fields := strings.Fields(string(text)); len(fields) >= 2 {
			*key = fields[0] + " " + fields[1]
		}
	}
	f.Net.IPv4 = routeAddress("udp4", "192.0.2.1:9")
	f.Net.IPv6 = routeAddress("udp6", "[2001:db8::1]:9")
	return f, nil
}

func osRelease(text string) (id, version, codename string) {
	for line := range strings.Lines(text) {
		key, value, _ := strings.Cut(strings.TrimSpace(line), "=")
		value = strings.Trim(value, `"'`)
		switch key {
		case "ID":
			id = value
		case "VERSION_ID":
			version = value
		case "VERSION_CODENAME":
			codename = value
		}
	}
	return id, version, codename
}

// routeAddress returns the address that the host sends from on its default
// route, or "" when it has no such route. A UDP socket that connects to an
// address outside the host's networks gets that address from the kernel,
// and sends no packet.
func routeAddress(network, outside string) string {
	conn, err := net.Dial(network, outside)
	if err != nil {
		return ""
	}
	defer conn.Close() //nolint:errcheck // nothing was sent
	return conn.LocalAddr().(*net.UDPAddr).IP.String()
}

// Sweep marks the helper self as used at now, and deletes the files next
// to it that no run used for 7 days.
func Sweep(self string, now time.Time) error {
	if err := os.Chtimes(self, now, now); err != nil {
		return err
	}
	bin := filepath.Dir(self)
	entries, err := os.ReadDir(bin)
	if err != nil {
		return err
	}
	for _, e := range entries {
		// Another run can delete the same file at the same time.
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if now.Sub(info.ModTime()) > 7*24*time.Hour {
			if err := os.Remove(filepath.Join(bin, e.Name())); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	return nil
}
