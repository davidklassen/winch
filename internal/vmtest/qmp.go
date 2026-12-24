package vmtest

import (
	"bufio"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

type qmp struct {
	w io.Writer
	r *bufio.Reader
}

func (q *qmp) call(command string, args, result any) error {
	msg := map[string]any{"execute": command}
	if args != nil {
		msg["arguments"] = args
	}
	req, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	if _, err := q.w.Write(append(req, '\n')); err != nil {
		return fmt.Errorf("qmp %s: %w", command, err)
	}
	for {
		line, err := q.r.ReadBytes('\n')
		if err != nil {
			return fmt.Errorf("qmp %s: %w", command, err)
		}
		var resp struct {
			Event  string
			Return json.RawMessage
			Error  *struct{ Desc string }
		}
		if err := json.Unmarshal(line, &resp); err != nil {
			return fmt.Errorf("qmp %s: %w", command, err)
		}
		switch {
		case resp.Event != "":
			continue
		case resp.Error != nil:
			return fmt.Errorf("qmp %s: %s", command, resp.Error.Desc)
		case result != nil:
			return json.Unmarshal(resp.Return, result)
		}
		return nil
	}
}

func (q *qmp) forwards() ([]Forward, error) {
	var out string
	if err := q.call("human-monitor-command", map[string]string{"command-line": "info usernet"}, &out); err != nil {
		return nil, err
	}
	var forwards []Forward
	ssh := false
	for line := range strings.Lines(out) {
		f := strings.Fields(line)
		if len(f) < 6 || f[0] != "TCP[HOST_FORWARD]" && f[0] != "UDP[HOST_FORWARD]" {
			continue
		}
		host, err := strconv.Atoi(f[3])
		if err != nil {
			return nil, err
		}
		guest, err := strconv.Atoi(f[5])
		if err != nil {
			return nil, err
		}
		proto := strings.ToLower(f[0][:3])
		ssh = ssh || proto == "tcp" && guest == 22
		forwards = append(forwards, Forward{Proto: proto, Guest: guest, Host: host})
	}
	if !ssh {
		return nil, fmt.Errorf("no SSH forward in info usernet: %s", out)
	}
	slices.SortFunc(forwards, func(a, b Forward) int {
		return cmp.Or(strings.Compare(a.Proto, b.Proto), cmp.Compare(a.Guest, b.Guest))
	})
	return forwards, nil
}
