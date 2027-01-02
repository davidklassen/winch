// Package remote connects winch to a host: it starts ssh, sends the helper
// when the host has none, and talks to the helper over that one connection.
package remote

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/gob"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/davidklassen/winch/internal/helper"
)

// Target says where ssh connects. An empty User or Config leaves the
// choice to ssh.
type Target struct {
	Name    string
	Address string
	User    string
	Config  string // the SSH config file of the project
}

// ErrUnreachable means that ssh could not reach the host, or that the
// host stopped answering.
var ErrUnreachable = errors.New("unreachable")

type Helper struct {
	Sum string // the SHA-256 hash of the program
	Gz  []byte // the program, compressed with gzip
}

// make build puts the helpers here. A winch built without it has none.
//
//go:embed all:helpers
var helperFiles embed.FS

// Helpers returns the embedded helpers, keyed by architecture as
// uname -m prints it.
func Helpers() (map[string]Helper, error) {
	helpers := map[string]Helper{}
	for _, arch := range []string{"x86_64", "aarch64"} {
		gz, err := helperFiles.ReadFile("helpers/" + arch + ".gz")
		if err != nil {
			continue
		}
		r, err := gzip.NewReader(bytes.NewReader(gz))
		if err != nil {
			return nil, err
		}
		sum := sha256.New()
		if _, err := io.Copy(sum, r); err != nil {
			return nil, err
		}
		helpers[arch] = Helper{Sum: hex.EncodeToString(sum.Sum(nil)), Gz: gz}
	}
	return helpers, nil
}

// bootstrap returns the command that ssh runs on the host. It becomes root,
// asks for the helper when the host has no copy with the right hash, and
// starts the helper for the login user. Before the helper starts, it prints
// the marker, then "send <arch>" when it needs the helper, and then "ready".
func bootstrap(helpers map[string]Helper, marker string) string {
	var arches strings.Builder
	for arch, h := range helpers {
		fmt.Fprintf(&arches, "%s) sum=%s size=%d ;;\n", arch, h.Sum, len(h.Gz))
	}
	root := `set -e
arch=$(uname -m)
case $arch in
` + arches.String() + `*) echo "unsupported architecture $arch. A host must be amd64 (x86_64) or arm64 (aarch64)." >&2; exit 1 ;;
esac
bin=` + helper.Dir + `/bin/$sum
if ! echo "$sum  $bin" | sha256sum -c >/dev/null 2>&1; then
	echo "send $arch"
	(
		umask 077
		mkdir -p ` + helper.Dir + `/bin
		head -c $size | gzip -d >$bin.$$
		chmod 700 $bin.$$
		mv $bin.$$ $bin
	)
fi
echo ready
exec $bin serve "$1" "$2"`
	return "sh -c " + quote(`echo `+marker+`
s=`+quote(root)+`
[ "$(id -u)" = 0 ] && exec sh -c "$s" sh "$HOME" "${SSH_CONNECTION##* }"
out=$(sudo -n true 2>&1) || { echo "passwordless sudo is required for the user $(id -un): $out" >&2; exit 1; }
exec sudo -n sh -c "$s" sh "$HOME" "${SSH_CONNECTION##* }"`)
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// login returns the ssh arguments for the config file, the user,
// and the address.
func login(t Target) []string {
	var args []string
	if t.Config != "" {
		args = append(args, "-F", t.Config)
	}
	if t.User != "" {
		args = append(args, "-l", t.User)
	}
	// ssh looks up the name in the SSH config and connects to the address.
	// ssh expands % tokens in HostName, so a literal % is doubled.
	if t.Address != t.Name {
		args = append(args, "-o", "HostName="+strings.ReplaceAll(t.Address, "%", "%%"))
	}
	return args
}

// ownGroup starts ssh in a process group of its own. A terminal sends
// the signal of Ctrl-C to the group of winch, and the connections must
// stay open for the login test.
var ownGroup = &syscall.SysProcAttr{Setpgid: true}

func sshArgs(t Target, command string) []string {
	// With these options ssh asks no questions, shares no connection,
	// forwards nothing, runs only winch's command, and gives up on a host
	// that stops answering.
	args := []string{"-T"}
	for _, o := range []string{"ConnectTimeout=15", "ServerAliveInterval=15", "ServerAliveCountMax=3",
		"BatchMode=yes", "ControlMaster=no", "ControlPath=none", "ClearAllForwardings=yes", "ForwardAgent=no", "ForwardX11=no",
		"RemoteCommand=none", "PermitLocalCommand=no"} {
		args = append(args, "-o", o)
	}
	return append(append(args, login(t)...), "--", t.Name, command)
}

// Conn is the connection to the helper on one host. It carries one
// request at a time.
type Conn struct {
	stdin io.WriteCloser
	enc   *gob.Encoder
	dec   *gob.Decoder
	// wait waits for the end of the connection and returns why it ended.
	wait func() error
	lost error
	// hide replaces the secrets in an error message from the host.
	hide func(string) string
	// stopAlive ends the signs of life for the timer of the host.
	stopAlive func()
}

// Dial connects to a host and starts the helper there. The connection
// lasts until Close, or until ctx is cancelled. The context of a later
// request only stops the command of that request. Error text from ssh or
// from the host goes through hide, which replaces the secrets in it.
// Dial calls sending before it sends the helper to a host that has none.
func Dial(ctx context.Context, t Target, helpers map[string]Helper, hide func(string) string, sending func()) (*Conn, error) {
	// The marker is random, so the login cannot print it by chance: the
	// output of winch's command starts after the marker.
	marker := rand.Text()
	cmd := exec.CommandContext(ctx, "ssh", sshArgs(t, bootstrap(helpers, marker))...)
	cmd.SysProcAttr = ownGroup
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := bufio.NewReader(stdout)
	c := newConn(stdin, r, hide, func() error {
		err := cmd.Wait()
		raw := stderr.String()
		text := strings.TrimSpace(hide(raw))
		exit, _ := errors.AsType[*exec.ExitError](err)
		switch {
		case ctx.Err() != nil:
			return errors.New("interrupted")
		// ssh exits with 255 when it cannot connect, or loses the connection.
		case exit != nil && exit.ExitCode() == 255:
			switch {
			case strings.Contains(raw, "Host key verification failed") && !strings.Contains(raw, "HAS CHANGED"):
				text = "unknown host key. To accept it, run: ssh " + strings.Join(append(login(t), t.Name), " ")
			case strings.Contains(raw, "Permission denied ("):
				text = strings.TrimSuffix(text, ".") + ". If your key has a passphrase, run ssh-add."
			}
			if text == "" {
				return ErrUnreachable
			}
			return fmt.Errorf("%w: %s", ErrUnreachable, text)
		case text != "":
			return errors.New(text)
		case exit != nil && exit.ExitCode() > 0:
			return fmt.Errorf("the winch helper on the host exited with status %d. Run the command again.", exit.ExitCode())
		case err != nil:
			return fmt.Errorf("the winch helper on the host exited unexpectedly: %w. Run the command again.", err)
		}
		return errors.New("the winch helper on the host exited unexpectedly. Run the command again.")
	})
	// Text before the marker comes from the login. A piece of a long line
	// can end inside the marker, so tail keeps the end of the text.
	var login, tail []byte
	for {
		piece, err := r.ReadSlice('\n')
		tail = append(tail, piece...)
		if bytes.HasSuffix(tail, []byte(marker+"\n")) {
			break
		}
		tail = tail[max(0, len(tail)-len(marker)):]
		if len(login) < 200 {
			login = append(login, piece...)
		}
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			stdin.Close() //nolint:errcheck // wait reports the error
			err := c.wait()
			if text, _, _ := bytes.Cut(login, []byte("\n")); len(text) > 0 {
				err = fmt.Errorf("ssh logged in, but the host did not run winch's command. Output: %.200s", hide(string(text)))
			}
			return nil, err
		}
	}
	line, _ := r.ReadString('\n')
	if arch, ok := strings.CutPrefix(line, "send "); ok {
		sending()
		// A failed write shows as a missing "ready".
		stdin.Write(helpers[strings.TrimSpace(arch)].Gz) //nolint:errcheck // see above
		line, _ = r.ReadString('\n')
	}
	if line != "ready\n" {
		// The script on the host may still be waiting for the helper's bytes.
		// Closing stdin ends it.
		stdin.Close() //nolint:errcheck // wait reports the error
		return nil, c.wait()
	}
	return c, nil
}

func newConn(w io.WriteCloser, r io.Reader, hide func(string) string, wait func() error) *Conn {
	return &Conn{stdin: w, enc: gob.NewEncoder(w), dec: gob.NewDecoder(r), wait: sync.OnceValue(wait), hide: hide, stopAlive: func() {}}
}

// Close ends the connection. The helper then stops its command, and the
// host is free for the next run.
func (c *Conn) Close() {
	c.stopAlive()
	c.end()
	c.wait() //nolint:errcheck // the caller ends the connection
}

// Lost returns why the connection has ended, or nil while it works.
func (c *Conn) Lost() error {
	return c.lost
}

// send ignores a write error. When the connection is gone, reading the
// reply fails too, and wait reports why.
func (c *Conn) send(req helper.Request) {
	c.enc.Encode(req) //nolint:errcheck // see above
}

// request sends a request that has no output, and returns its reply.
func (c *Conn) request(req helper.Request) (helper.Reply, error) {
	c.send(req)
	return c.receive(io.Discard, io.Discard, nil)
}

func (c *Conn) end() {
	c.stdin.Close() //nolint:errcheck // wait reports a broken connection
}

// receive returns the reply that ends a request. It passes the output of a
// command to stdout and stderr.
func (c *Conn) receive(stdout, stderr io.Writer, acks chan<- struct{}) (helper.Reply, error) {
	for {
		var r helper.Reply
		if err := c.dec.Decode(&r); err != nil {
			c.lost = c.wait()
			return r, c.lost
		}
		if r.Ack {
			acks <- struct{}{}
			continue
		}
		if _, err := stdout.Write(r.Stdout); err != nil {
			return r, err
		}
		if _, err := stderr.Write(r.Stderr); err != nil {
			return r, err
		}
		if r.Done {
			r.Err = c.hide(r.Err)
			return r, r.Error()
		}
	}
}

// Lock takes the host for a run. When another run holds the host, Lock
// fails, and the error names that run. It reports whether an earlier
// run left a snapshot, whose login test is pending.
func (c *Conn) Lock(_ context.Context, name string) (bool, error) {
	r, err := c.request(helper.Request{Lock: name})
	return r.Pending, err
}

func (c *Conn) Facts(_ context.Context) (helper.Facts, error) {
	r, err := c.request(helper.Request{Facts: true})
	return r.Facts, err
}

// Run runs a script on the host through sh -e, as root, in /, with a clean
// environment. It returns the exit code of the script. Run does not wait
// for stdin when the script ends first.
func (c *Conn) Run(ctx context.Context, script string, limit time.Duration, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	r, err := c.command(ctx, helper.Request{Run: &helper.Command{Script: script, Limit: limit}}, stdin, stdout, stderr)
	return r.Code, err
}

// Command runs a command of a step: its stdin is empty, and its stdout and
// stderr go to output in the order the command wrote them.
func (c *Conn) Command(ctx context.Context, cmd helper.Command, output io.Writer) (int, error) {
	cmd.Merge = true
	r, err := c.command(ctx, helper.Request{Run: &cmd}, strings.NewReader(""), output, output)
	return r.Code, err
}

// Stderr runs a command of a step as Command does, and writes only its
// stderr to stderr.
func (c *Conn) Stderr(ctx context.Context, cmd helper.Command, stderr io.Writer) (int, error) {
	r, err := c.command(ctx, helper.Request{Run: &cmd}, strings.NewReader(""), io.Discard, stderr)
	return r.Code, err
}

// Errors from Stat, Read, Remove, and Write do not include the path,
// which can hold a secret.

func (c *Conn) Stat(_ context.Context, path string) (helper.Info, error) {
	r, err := c.request(helper.Request{Stat: path})
	return r.Info, err
}

func (c *Conn) Read(_ context.Context, path string) ([]byte, error) {
	r, err := c.request(helper.Request{Read: path})
	return r.Content, err
}

func (c *Conn) Remove(_ context.Context, path string) error {
	_, err := c.request(helper.Request{Remove: path})
	return err
}

// Write writes a file. It returns the exit code of the file's Validate
// command and copies the command's output to output. The error is a
// *helper.ValidateError when the command could not start or was stopped,
// and not when the write failed.
func (c *Conn) Write(ctx context.Context, f helper.File, output io.Writer) (int, error) {
	if f.Validate == "" {
		_, err := c.request(helper.Request{Write: &f})
		return 0, err
	}
	r, err := c.command(ctx, helper.Request{Write: &f}, strings.NewReader(""), output, output)
	return r.Code, err
}

// command sends a request that runs a command, and returns its last reply.
// When ctx is cancelled, the helper stops the command, and the connection
// stays open.
func (c *Conn) command(ctx context.Context, req helper.Request, stdin io.Reader, stdout, stderr io.Writer) (helper.Reply, error) {
	c.send(req)
	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() {
		c.send(helper.Request{Cancel: true})
		close(cancelled)
	})
	// The helper must get a Cancel before the next command starts, or it
	// would stop that one.
	defer func() {
		if !stop() {
			<-cancelled
		}
	}()
	// mu keeps the goroutine from sending stdin after the reply has
	// arrived: the helper would pass it to the next command.
	var mu sync.Mutex
	// window holds one token for each chunk that winch may still send
	// before the next Ack.
	window := make(chan struct{}, helper.Window)
	for range helper.Window {
		window <- struct{}{}
	}
	done := make(chan struct{})
	go func() {
		buf := make([]byte, 32<<10)
		for {
			select {
			case <-window:
			case <-done:
				return
			}
			n, err := stdin.Read(buf)
			mu.Lock()
			select {
			case <-done:
				mu.Unlock()
				return
			default:
			}
			c.send(helper.Request{Stdin: buf[:n], EOF: err != nil})
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	r, err := c.receive(stdout, stderr, window)
	mu.Lock()
	close(done)
	mu.Unlock()
	return r, err
}

// Snapshot copies the files that a login needs and starts the timer that
// puts them back when the connection ends. Until StopTimer or Close, the
// connection sends the timer a sign of life every helper.AliveEvery.
// The helper writes value for the login test.
func (c *Conn) Snapshot(_ context.Context, value string) error {
	return c.protect(helper.Request{Snapshot: true, Value: value})
}

// Resume is Snapshot for the snapshot that an earlier run left.
func (c *Conn) Resume(_ context.Context, value string) error {
	return c.protect(helper.Request{Resume: true, Value: value})
}

func (c *Conn) protect(req helper.Request) error {
	if _, err := c.request(req); err != nil {
		return err
	}
	stop := make(chan struct{})
	c.stopAlive = sync.OnceFunc(func() { close(stop) })
	go func() {
		t := time.NewTicker(helper.AliveEvery)
		defer t.Stop()
		for {
			select {
			case <-t.C:
				c.send(helper.Request{Alive: true})
			case <-stop:
				return
			}
		}
	}()
	return nil
}

func (c *Conn) StopTimer(context.Context) error {
	c.stopAlive()
	_, err := c.request(helper.Request{StopTimer: true})
	return err
}

func (c *Conn) LoadSSHD(context.Context) error {
	_, err := c.request(helper.Request{LoadSSHD: true})
	return err
}

func (c *Conn) PutBack(context.Context) (int, error) {
	r, err := c.request(helper.Request{PutBack: true})
	return r.Port, err
}

// loginTimeout is for a login that hangs on the host. ssh has its own
// limits for the network.
var loginTimeout = time.Minute

// Login logs in to the host over a new connection and reads file as
// root, which must hold value. sudo runs cat through a shell, as Dial
// starts the helper, so a sudo with NOEXEC fails here as well. Its
// error is the text of ssh or of the host, through hide.
func Login(ctx context.Context, t Target, file, value string, hide func(string) string) error {
	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	read := "sh -c " + quote("exec cat "+quote(file))
	cmd := exec.CommandContext(ctx, "ssh", sshArgs(t, `[ "$(id -u)" = 0 ] && exec `+read+`; exec sudo -n `+read)...)
	cmd.SysProcAttr = ownGroup
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	if strings.HasSuffix(stdout.String(), value+"\n") {
		return nil
	}
	if ctx.Err() != nil {
		return fmt.Errorf("timed out after %ds", loginTimeout/time.Second)
	}
	if text := strings.TrimSpace(hide(stderr.String())); text != "" {
		return errors.New(text)
	}
	if text, _, _ := strings.Cut(stdout.String(), "\n"); text != "" {
		return fmt.Errorf("ssh logged in, but the host did not run winch's command. Output: %.200s", hide(text))
	}
	if err != nil {
		return err
	}
	return errors.New("ssh logged in, but the host did not run winch's command")
}
