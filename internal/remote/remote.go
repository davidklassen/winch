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

type Helper struct {
	Sum string // the SHA-256 hash of the program
	Gz  []byte // the program, compressed with gzip
}

// make build puts the helpers here. A winch built without it has none.
//
//go:embed all:helpers
var helperFiles embed.FS

// Helpers returns the helpers that this winch carries, by the name that
// uname -m prints for their architecture.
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
// starts the helper. Before the helper starts, it prints the marker, then
// "send <arch>" when it needs the helper, and then "ready".
func bootstrap(helpers map[string]Helper, marker string) string {
	var arches strings.Builder
	for arch, h := range helpers {
		fmt.Fprintf(&arches, "%s) sum=%s size=%d ;;\n", arch, h.Sum, len(h.Gz))
	}
	root := `set -e
arch=$(uname -m)
case $arch in
` + arches.String() + `*) echo "winch has no helper for $arch" >&2; exit 1 ;;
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
exec $bin`
	return "sh -c " + quote(`echo `+marker+`
s=`+quote(root)+`
[ "$(id -u)" = 0 ] && exec sh -c "$s"
out=$(sudo -n true 2>&1) || { echo "the user $(id -un) cannot use sudo without a password: $out" >&2; exit 1; }
exec sudo -n sh -c "$s"`)
}

func quote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// login returns the arguments of ssh that say where it connects.
func login(t Target) []string {
	var args []string
	if t.Config != "" {
		args = append(args, "-F", t.Config)
	}
	if t.User != "" {
		args = append(args, "-l", t.User)
	}
	// ssh looks up the name in the SSH config, and connects to the address.
	// In HostName, % starts a token of ssh.
	if t.Address != t.Name {
		args = append(args, "-o", "HostName="+strings.ReplaceAll(t.Address, "%", "%%"))
	}
	return args
}

func sshArgs(t Target, command string) []string {
	// With these options ssh asks no question, the connection is winch's
	// own with only winch's command on it, and it ends when the host stops
	// answering.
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
}

// Dial connects to a host and starts the helper there. The connection
// lasts until Close, or until ctx ends.
func Dial(ctx context.Context, t Target, helpers map[string]Helper) (*Conn, error) {
	// No login prints the marker, so winch's command starts after it.
	marker := rand.Text()
	cmd := exec.CommandContext(ctx, "ssh", sshArgs(t, bootstrap(helpers, marker))...)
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
	c := newConn(stdin, r, func() error {
		err := cmd.Wait()
		text := strings.TrimSpace(stderr.String())
		exit, _ := errors.AsType[*exec.ExitError](err)
		switch {
		case ctx.Err() != nil:
			return errors.New("interrupted")
		// ssh exits with 255 when it cannot connect, or loses the connection.
		case exit != nil && exit.ExitCode() == 255:
			switch {
			case strings.Contains(text, "Host key verification failed") && !strings.Contains(text, "HAS CHANGED"):
				text = "ssh does not know the host key; accept it with ssh " + strings.Join(append(login(t), t.Name), " ")
			case strings.Contains(text, "Permission denied ("):
				text = strings.TrimSuffix(text, ".") + "; if your key has a passphrase, run ssh-add"
			}
			return errors.New(strings.TrimSuffix("unreachable: "+text, ": "))
		case text != "":
			return errors.New(text)
		case err != nil:
			return fmt.Errorf("the helper stopped: %w", err)
		}
		return errors.New("the helper stopped")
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
				err = fmt.Errorf("the login did not run winch's command: %.200s", text)
			}
			return nil, err
		}
	}
	line, _ := r.ReadString('\n')
	if arch, ok := strings.CutPrefix(line, "send "); ok {
		// A failed write shows as a missing "ready".
		stdin.Write(helpers[strings.TrimSpace(arch)].Gz) //nolint:errcheck // see above
		line, _ = r.ReadString('\n')
	}
	if line != "ready\n" {
		// The command on the host can still wait for the helper.
		stdin.Close() //nolint:errcheck // wait reports the error
		return nil, c.wait()
	}
	return c, nil
}

func newConn(w io.WriteCloser, r io.Reader, wait func() error) *Conn {
	return &Conn{stdin: w, enc: gob.NewEncoder(w), dec: gob.NewDecoder(r), wait: sync.OnceValue(wait)}
}

// Close ends the connection. The helper then stops its command, and the
// host is free for the next run.
func (c *Conn) Close() {
	c.stdin.Close() //nolint:errcheck // wait reports a broken connection
	c.wait()        //nolint:errcheck // the caller ends the connection
}

// When the connection is gone, send fails without an error: the read of
// the reply fails too, and wait says why.
func (c *Conn) send(req helper.Request) {
	c.enc.Encode(req) //nolint:errcheck // see above
}

// receive returns the reply that ends a request. It passes the output of a
// command to stdout and stderr.
func (c *Conn) receive(stdout, stderr io.Writer, acks chan<- struct{}) (helper.Reply, error) {
	for {
		var r helper.Reply
		if err := c.dec.Decode(&r); err != nil {
			return r, c.wait()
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
		if r.Done && r.Err != "" {
			return r, errors.New(r.Err)
		}
		if r.Done {
			return r, nil
		}
	}
}

// Lock takes the host for a run. When another run holds the host, Lock
// fails, and the error names that run.
func (c *Conn) Lock(name string) error {
	c.send(helper.Request{Lock: name})
	_, err := c.receive(io.Discard, io.Discard, nil)
	return err
}

func (c *Conn) Facts() (helper.Facts, error) {
	c.send(helper.Request{Facts: true})
	r, err := c.receive(io.Discard, io.Discard, nil)
	return r.Facts, err
}

// Run runs a script on the host through sh -e, as root, in /, with a clean
// environment. It returns the exit code of the script. Run does not wait
// for stdin when the script ends first.
func (c *Conn) Run(script string, limit time.Duration, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	c.send(helper.Request{Run: &helper.Command{Script: script, Limit: limit}})
	// After the script has ended, nothing of stdin goes to the helper: the
	// next script would read it.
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
	return r.Code, err
}
