package helper

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/davidklassen/winch/internal/module"
	"github.com/davidklassen/winch/internal/protocol"
)

// execution is an exec request that runs.
type execution struct {
	c              *client
	stdout, stderr []byte
	acks           int
}

// exec sends an exec request.
func (c *client) exec(t *testing.T, e protocol.Exec) *execution {
	t.Helper()
	c.id++
	c.send(t, "exec", e)
	return &execution{c: c}
}

// send writes a request with the ID of the last call.
func (c *client) send(t *testing.T, method string, params any) {
	t.Helper()
	p, _ := json.Marshal(params)
	req, _ := json.Marshal(protocol.Request{ID: c.id, Method: method, Params: p})
	if _, err := c.w.Write(append(req, '\n')); err != nil {
		t.Fatal(err)
	}
}

// read reads one response. It returns the result of the command, or nil for
// a part of the output or an ack.
func (x *execution) read(t *testing.T) *module.ExecResult {
	t.Helper()
	if !x.c.r.Scan() {
		t.Fatalf("no response: %v", x.c.r.Err())
	}
	var resp protocol.Response
	if err := json.Unmarshal(x.c.r.Bytes(), &resp); err != nil || resp.ID != x.c.id || resp.Error != "" {
		t.Fatalf("bad response %.200q: %v", x.c.r.Bytes(), err)
	}
	x.stdout, x.stderr = append(x.stdout, resp.Stdout...), append(x.stderr, resp.Stderr...)
	switch {
	case resp.Ack:
		x.acks++
	case resp.Result != nil:
		var res module.ExecResult
		if err := json.Unmarshal(resp.Result, &res); err != nil {
			t.Fatal(err)
		}
		return &res
	}
	return nil
}

func (x *execution) wait(t *testing.T) module.ExecResult {
	t.Helper()
	for {
		if res := x.read(t); res != nil {
			return *res
		}
	}
}

// spec: CLI (winch exec on one host)
func TestExecStream(t *testing.T) {
	c := start(t, t.TempDir(), "")
	c.call(t, "hello", hello("r1"))
	x := c.exec(t, protocol.Exec{Command: `printf 'a\377\n'; head -c 2097152 /dev/zero; echo warn >&2; exit 3`, Stream: true})
	res := x.wait(t)
	want := append([]byte("a\xff\n"), make([]byte, 2<<20)...)
	if res != (module.ExecResult{ExitCode: 3}) || !bytes.Equal(x.stdout, want) || string(x.stderr) != "warn\n" {
		t.Errorf("result %+v, stdout %.20q (%d bytes), stderr %q", res, x.stdout, len(x.stdout), x.stderr)
	}
}

// spec: CLI (winch exec, stdin)
func TestExecStdin(t *testing.T) {
	c := start(t, t.TempDir(), "")
	c.call(t, "hello", hello("r1"))

	t.Run("the command reads the parts", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "cat; echo end", Stdin: true, Stream: true})
		c.send(t, "stdin", protocol.Stdin{Data: []byte("select 1;\n\xff")})
		c.send(t, "stdin", protocol.Stdin{Data: []byte("\x00x\n")})
		c.send(t, "stdin", protocol.Stdin{EOF: true})
		if res := x.wait(t); res != (module.ExecResult{}) || string(x.stdout) != "select 1;\n\xff\x00x\nend\n" {
			t.Errorf("result %+v, stdout %q", res, x.stdout)
		}
	})

	t.Run("without a stream", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "cat; echo end", Stdin: true})
		c.send(t, "stdin", protocol.Stdin{Data: []byte("select 1;\n")})
		c.send(t, "stdin", protocol.Stdin{EOF: true})
		if res := x.wait(t); res != (module.ExecResult{Output: "select 1;\nend\n"}) {
			t.Errorf("result %+v", res)
		}
	})

	t.Run("an empty stdin", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "cat; echo end", Stdin: true})
		c.send(t, "stdin", protocol.Stdin{EOF: true})
		if res := x.wait(t); res != (module.ExecResult{Output: "end\n"}) {
			t.Errorf("result %+v", res)
		}
	})

	t.Run("4 MiB, one ack for each part", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "wc -c | tr -d ' '", Stdin: true})
		part := protocol.Stdin{Data: bytes.Repeat([]byte("x"), protocol.StdinPart)}
		const parts = 128
		for sent := 0; sent < parts; sent++ {
			for sent-x.acks >= protocol.StdinWindow {
				if res := x.read(t); res != nil {
					t.Fatalf("the command ended early: %+v", res)
				}
			}
			c.send(t, "stdin", part)
		}
		c.send(t, "stdin", protocol.Stdin{EOF: true})
		if res := x.wait(t); res != (module.ExecResult{Output: "4194304\n"}) || x.acks != parts+1 {
			t.Errorf("result %+v, %d acks", res, x.acks)
		}
	})

	t.Run("a command that reads nothing ends", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "sleep 0.3; echo up", Stdin: true})
		part := protocol.Stdin{Data: bytes.Repeat([]byte("x"), protocol.StdinPart)}
		for range protocol.StdinWindow {
			c.send(t, "stdin", part)
		}
		began := time.Now()
		if res := x.wait(t); res != (module.ExecResult{Output: "up\n"}) || time.Since(began) > 5*time.Second {
			t.Errorf("result %+v after %s", res, time.Since(began))
		}
		// A part that comes after the end of the command gets no answer.
		c.send(t, "stdin", part)
		if r := c.call(t, "exec", protocol.Exec{Command: "cat; echo next"}); !strings.Contains(string(r.Result), `"next\n"`) {
			t.Errorf("the next exec: %s, %q", r.Result, r.Error)
		}
	})

	t.Run("the end of the input stops a command that reads nothing", func(t *testing.T) {
		x := c.exec(t, protocol.Exec{Command: "echo ready; while :; do :; done", Stdin: true, Stream: true})
		part := protocol.Stdin{Data: bytes.Repeat([]byte("x"), protocol.StdinPart)}
		for range protocol.StdinWindow {
			c.send(t, "stdin", part)
		}
		for string(x.stdout) != "ready\n" {
			x.read(t)
		}
		began := time.Now()
		c.w.Close()
		if res := x.wait(t); res.Signal != 2 || time.Since(began) > 5*time.Second {
			t.Errorf("result %+v after %s", res, time.Since(began))
		}
	})
}
