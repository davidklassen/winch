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
	Lock   string // lock the host for the run with this name
	Facts  bool
	Run    *Command
	Stdin  []byte
	EOF    bool
	Stat   string // the path to describe
	Read   string // the path of the file to read
	Write  *File
	Remove string // the path of the file to remove
	// Cancel stops the command that is running.
	Cancel bool
	// Snapshot copies the files that a login needs, and starts the timer
	// that puts them back when the helper ends. Alive moves the deadline
	// of the timer, and has no reply. StopTimer ends the timer and
	// deletes the snapshot.
	Snapshot  bool
	Resume    bool // start a timer for the snapshot of an earlier run
	Value     string
	Alive     bool
	StopTimer bool
	// LoadSSHD loads sshd's config when sshd's files differ from the
	// snapshot. PutBack puts the snapshot back and loads sshd.
	LoadSSHD bool
	PutBack  bool
}

// Command is a script that sh -e runs. It runs as root unless User is set,
// and in / unless Dir is set.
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
	// Known is the index of the error in known, or 0 for an error that has
	// only its text.
	Known int
	// Validate is true when Err comes from the Validate command of a
	// file, not from the write.
	Validate bool
	Facts    Facts
	Info     Info
	Content  []byte
	// Port is a port that sshd's config had in the snapshot and did not
	// have before PutBack, or 0.
	Port int
	// Pending means that an earlier run left a snapshot.
	Pending bool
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

// Grace is how long a command has between SIGTERM and SIGKILL, and how long the
// helper waits for the output of a process that a command left behind.
const Grace = 10 * time.Second

// Server is the helper of one login.
type Server struct {
	Dir   string        // where winch keeps its state on the host
	Grace time.Duration // Grace, or a shorter time in a test
	Home  string        // the home directory of the login user
	Port  int           // the port of sshd that the login came in on, or 0
	Self  string        // the path of the helper program, which the timer runs
}

// Serve answers the requests on r until r ends. Then it stops a command
// that is still running and releases the lock. A timer that is still
// running then puts the snapshot back.
func (s Server) Serve(r io.Reader, w io.Writer) error {
	dir, grace := s.Dir, s.Grace
	// The deferred calls run in reverse order, so the lock is released only
	// after the command has stopped.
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
	// stop stops the command that started last.
	stop := func() {}
	command := func() context.Context {
		stop()
		c, cancel := context.WithCancelCause(ctx)
		stop = func() { cancel(ErrInterrupted) }
		return c
	}
	var tm *timer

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
			pending := false
			if err == nil {
				pending, err = waitTimer(dir)
			}
			done(Reply{Pending: pending}, err)
		case req.Facts:
			facts, err := readFacts()
			done(Reply{Facts: facts}, err)
		case req.Run != nil:
			var err error
			if stdin, err = start(command(), *req.Run, grace, send, &running); err != nil {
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
			finish, err := place(*req.Write)
			if finish == nil {
				done(Reply{}, err)
				break
			}
			// The last reply of the command finishes the write. The old
			// file is restored when the command fails, or when the
			// connection ends while the command runs.
			sendReply := func(r Reply) {
				if r.Done {
					r.Validate = r.Err != ""
					if err := finish(r.Err == "" && r.Code == 0); r.Err == "" {
						r.fail(err)
					}
				}
				send(r)
			}
			if stdin, err = start(command(), Command{Script: req.Write.Validate, Limit: req.Write.Limit, Merge: true}, grace, sendReply, &running); err != nil {
				r := Reply{Done: true}
				r.fail(err)
				sendReply(r)
			}
		case req.Cancel:
			stop()
		case req.Snapshot:
			var err error
			tm, err = protect(s.Dir, s.Self, accessPaths(s.Home), s.Home, req.Value)
			done(Reply{}, err)
		case req.Resume:
			var err error
			tm, err = resume(s.Dir, s.Self, req.Value)
			done(Reply{}, err)
		case req.Alive:
			if tm != nil {
				tm.alive()
			}
		case req.StopTimer:
			var err error
			if tm != nil {
				err = stopTimer(s.Dir, tm)
				tm = nil
			}
			done(Reply{}, err)
		case req.LoadSSHD:
			// The helper reads no sign of life while it loads.
			if tm != nil {
				tm.alive()
			}
			done(Reply{}, s.loadChanged(ctx))
		case req.PutBack:
			if tm != nil {
				tm.alive()
			}
			port, err := s.undo(ctx)
			done(Reply{Port: port}, err)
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
		return nil, fmt.Errorf("another run holds the lock: %s. If that run has ended, run sudo kill %s on the host.", run, pid)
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

// startIn starts cmd in the open directory dir, or in cmd.Dir when dir is
// nil. The helper changes its own working directory for the start,
// because os/exec would resolve a path again, and a user of the host
// could have put a symbolic link in it by then. This is safe because the
// helper starts one command at a time.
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

// start starts the command and returns the channel that takes its stdin.
// When the command ends, start sends the reply with Done.
func start(ctx context.Context, c Command, grace time.Duration, send func(Reply), running *sync.WaitGroup) (chan<- Request, error) {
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
	// The limit and the end of the connection stop sh only while it runs.
	// Processes that sh left behind keep running after it has exited.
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
	// A command that does not read its stdin blocks the write. The write has
	// its own goroutine so that Serve still reads the requests: the end of
	// the requests is what stops the command.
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
			switch {
			case context.Cause(serving) == ErrInterrupted: //nolint:errorlint // the cause is this value
				r.fail(ErrInterrupted)
			case serving.Err() != nil:
				r.fail(ErrEnded)
			default:
				r.fail(ErrLimit)
			}
		case exited && exit.Exited():
			r.Code = exit.ExitCode()
		case exited:
			r.fail(fmt.Errorf("killed by signal %d", exit.Sys().(syscall.WaitStatus).Signal()))
		// ErrWaitDelay means that sh has exited and a process that it left
		// behind still holds the output. That is not an error.
		case err != nil && !errors.Is(err, exec.ErrWaitDelay):
			r.fail(err)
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
