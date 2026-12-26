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
	Lock   string // take the host for the run with this name
	Facts  bool
	Run    *Command
	Stdin  []byte
	EOF    bool
	Stat   string // the path to describe
	Read   string // the path of the file to read
	Write  *File
	Remove string // the path of the file to remove
}

// Command is a script for sh -e. Without User it runs as root, and without
// Dir in /.
type Command struct {
	Script string
	Limit  time.Duration
	User   string
	Dir    string
	// Merge sends the stderr of the command with its stdout, in the order
	// the command wrote them.
	Merge bool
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
	// Known is the number of the error, when the caller knows it by more
	// than its text.
	Known int
	// Validate tells that Err is of the Validate command of a file, and
	// not of the write.
	Validate bool
	Facts    Facts
	Info     Info
	Content  []byte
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

// Grace is how long a command that got SIGTERM has before SIGKILL, and
// how long winch waits for the output of a process that a command left.
const Grace = 10 * time.Second

// Serve answers the requests on r until r ends. Then it stops the command
// that still runs, and gives up the lock in dir. grace is Grace, or a
// shorter time in a test.
func Serve(dir string, grace time.Duration, r io.Reader, w io.Writer) error {
	// The host stays taken until the command has stopped.
	var held *os.File
	defer func() {
		if held != nil {
			held.Close()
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
	done := func(r Reply, err error) {
		r.Done = true
		r.fail(err)
		send(r)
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
			done(Reply{}, err)
		case req.Facts:
			facts, err := readFacts()
			done(Reply{Facts: facts}, err)
		case req.Run != nil:
			var err error
			if stdin, err = start(ctx, *req.Run, grace, send, &running, nil); err != nil {
				done(Reply{}, err)
			}
		case req.Stat != "":
			info, err := stat(req.Stat)
			done(Reply{Info: info}, err)
		case req.Read != "":
			content, err := read(req.Read)
			done(Reply{Content: content}, err)
		case req.Remove != "":
			done(Reply{}, remove(req.Remove))
		case req.Write != nil:
			undo, keep, err := place(*req.Write)
			if err != nil || req.Write.Validate == "" {
				done(Reply{}, err)
				break
			}
			// The old file comes back when the command fails, and also when
			// the connection ends while it runs.
			end := func(r *Reply) {
				finish := keep
				if r.Err != "" || r.Code != 0 {
					finish = undo
				}
				r.Validate = r.Err != ""
				if err := finish(); r.Err == "" {
					r.fail(err)
				}
			}
			if stdin, err = start(ctx, Command{Script: req.Write.Validate, Limit: req.Write.Limit, Merge: true}, grace, send, &running, end); err != nil {
				r := Reply{Done: true}
				r.fail(err)
				end(&r)
				send(r)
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
	defer d.Close()
	if err := syscall.Flock(int(d.Fd()), syscall.LOCK_EX); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		holder, _ := io.ReadAll(f)
		f.Close()
		pid, run, _ := strings.Cut(string(holder), " ")
		return nil, fmt.Errorf("%s is running on this host; if it is gone, run sudo kill %s on the host", run, pid)
	}
	if err = f.Truncate(0); err == nil {
		_, err = fmt.Fprintf(f, "%d %s", os.Getpid(), name)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// startIn starts the command in the open directory, or in cmd.Dir when
// dir is nil. A command can only inherit an open directory: a path would
// be walked again, and a user of the host could have put a link in it.
// The helper starts one command at a time.
func startIn(cmd *exec.Cmd, dir *os.File) error {
	if dir == nil {
		return cmd.Start()
	}
	before, err := os.Open(".")
	if err != nil {
		return err
	}
	defer before.Close()
	if err := dir.Chdir(); err != nil {
		return err
	}
	defer before.Chdir() //nolint:errcheck // no request reads the working directory
	cmd.Dir = ""
	return cmd.Start()
}

type writer func([]byte)

func (w *writer) Write(p []byte) (int, error) {
	(*w)(p)
	return len(p), nil
}

// start returns where the stdin of the command goes. When the command
// ends, it calls end with the last reply, when end is not nil, and sends
// that reply.
func start(ctx context.Context, c Command, grace time.Duration, send func(Reply), running *sync.WaitGroup, end func(*Reply)) (chan<- Request, error) {
	user, home := "root", "/root"
	var cred *syscall.Credential
	if c.User != "" {
		var err error
		if cred, home, err = credential(c.User); err != nil {
			return nil, err
		}
		user = c.User
	}
	env := []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "HOME=" + home,
		"USER=" + user, "LOGNAME=" + user, "LC_ALL=C.UTF-8"}
	var dir *os.File
	if c.Dir != "" {
		var err error
		if dir, err = openDir(c.Dir); errors.Is(err, ErrNoDir) || errors.Is(err, ErrNotDir) || errors.Is(err, ErrLink) {
			return nil, err
		} else if err != nil {
			return nil, fmt.Errorf("start the command: %w", err)
		}
		defer dir.Close()
	}
	// sh reads the script from a pipe, so that no process list shows it.
	script, scriptW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer script.Close()
	if cred != nil {
		// sh opens the pipe again by its path, as the user.
		if err := script.Chown(int(cred.Uid), int(cred.Gid)); err != nil {
			scriptW.Close()
			return nil, err
		}
	}
	serving := ctx
	ctx, cancel := context.WithTimeout(ctx, c.Limit)
	cmd := exec.CommandContext(ctx, "sh", "-e", "/dev/fd/3")
	// The limit, and the end of the connection, stop sh while it runs. After
	// sh has ended, the processes that it left go on.
	var stopped time.Time
	cmd.Cancel = func() error {
		stopped = time.Now()
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = grace
	cmd.ExtraFiles = []*os.File{script}
	cmd.Dir = "/"
	cmd.Env = env
	stdout := writer(func(p []byte) { send(Reply{Stdout: p}) })
	stderr := writer(func(p []byte) { send(Reply{Stderr: p}) })
	// exec gives the command one pipe for both only when the two writers
	// are equal, and it cannot compare functions.
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if c.Merge {
		cmd.Stderr = cmd.Stdout
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Credential: cred}
	stdin, err := cmd.StdinPipe()
	if err == nil {
		err = startIn(cmd, dir)
	}
	if err != nil {
		cancel()
		scriptW.Close()
		return nil, fmt.Errorf("start the command: %w", cause(err))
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
		scriptW.Close()
		err := cmd.Wait()
		close(ended)
		writing.Wait()
		r := Reply{Done: true}
		exit, exited := errors.AsType[*exec.ExitError](err)
		switch {
		case !stopped.IsZero():
			// A process whose output goes elsewhere can outlive sh.
			for time.Since(stopped) < grace && syscall.Kill(-cmd.Process.Pid, 0) == nil {
				time.Sleep(50 * time.Millisecond)
			}
			syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) //nolint:errcheck // the processes have ended
			if serving.Err() != nil {
				r.fail(ErrEnded)
			} else {
				r.fail(ErrLimit)
			}
		case exited && exit.Exited():
			r.Code = exit.ExitCode()
		case exited:
			r.fail(fmt.Errorf("the command was killed by signal %d", exit.Sys().(syscall.WaitStatus).Signal()))
		// sh has ended, and a process that it left holds the output.
		case err != nil && !errors.Is(err, exec.ErrWaitDelay):
			r.fail(err)
		}
		if end != nil {
			end(&r)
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
