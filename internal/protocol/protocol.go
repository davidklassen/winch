// Package protocol defines the messages between winch and the helper: one
// JSON object per line, each response with the ID of its request.
package protocol

import (
	"encoding/json"
	"slices"
	"time"

	"github.com/davidklassen/winch/internal/module"
)

type Request struct {
	ID     int             `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

type Response struct {
	ID     int             `json:"id"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  string          `json:"error,omitempty"`
	// NeedContent marks an apply that must write content it did not get.
	NeedContent bool `json:"need_content,omitempty"`
	// Note is a fact about the host that needs no fix, Warning a problem on
	// the host to fix, and Progress tells what the host does now. A response
	// with one of them is not the answer: more responses follow.
	Note     string `json:"note,omitempty"`
	Warning  string `json:"warning,omitempty"`
	Progress string `json:"progress,omitempty"`
	// Stdout and Stderr are parts of the output of an exec command that
	// streams. Ack tells that the helper took one stdin request. A response
	// with one of them is not the answer either.
	Stdout []byte `json:"stdout,omitempty"`
	Stderr []byte `json:"stderr,omitempty"`
	Ack    bool   `json:"ack,omitempty"`
}

// Hello is the first request of a session. The helper writes it into the
// lock file, so a second session can name the run that holds the lock.
type Hello struct {
	// Project names the file of the pending handlers.
	Project string    `json:"project"`
	Run     string    `json:"run"`
	User    string    `json:"user"`
	Machine string    `json:"machine"`
	Started time.Time `json:"started"`
	// Resume is set on the connect after a reboot: the same run goes on.
	Resume bool `json:"resume,omitempty"`
}

// Welcome is the answer to hello.
type Welcome struct {
	// Login is the name of the session's login user. It is empty when the
	// helper cannot read the name, as for an LDAP account.
	Login    string `json:"login"`
	LoginUID uint32 `json:"login_uid"`
}

// Destination is where a session logs in: the login user that the host
// reports, and the host name and port that ssh resolves for the host.
type Destination struct {
	User     string `json:"user"`
	UID      uint32 `json:"uid"`
	HostName string `json:"hostname"`
	Port     string `json:"port"`
	// Jump is the ProxyJump or ProxyCommand that ssh resolves, or empty.
	Jump string `json:"jump,omitempty"`
}

// Step is the params of check and apply.
type Step struct {
	Module string          `json:"module"`
	Args   json.RawMessage `json:"args"`
	State  module.State    `json:"state"`
	// Notify are the handlers, as <recipe>.<handler>, that the helper records
	// before an apply changes something.
	Notify []string `json:"notify,omitempty"`
	// Then is the then of the step, which the helper records before an
	// apply changes something.
	Then  *Then `json:"then,omitempty"`
	Guard Guard `json:"guard,omitzero"`
	// Masked is the masked new content of a step whose content reads a
	// secret. A step that writes content without it drops the record.
	Masked *string `json:"masked,omitempty"`
}

// Guard tells the helper how to guard an apply against a lockout. The helper
// keeps the old state of what a step changes in Store and in the stores of
// Handlers.
type Guard struct {
	// Store is the store of the step: its recipe, or <pipeline>\t<stage>.
	Store string `json:"store,omitempty"`
	// Save keeps the old state in the store: the recipe or the stage has a
	// step with confirm_access.
	Save bool `json:"save,omitempty"`
	// Handlers are the records of the handlers with confirm_access that the
	// step notifies. The step keeps the old state in the store of each, which
	// the timer of that handler puts back. When the run ends while one is
	// pending, the helper puts back the paths that the step saved in its
	// store, and drops its record.
	Handlers []string `json:"handlers,omitempty"`
	// SSHD are the stores of the later steps of the host with
	// confirm_access that restart or reload sshd: a recipe, or
	// <pipeline>\t<stage>. A step that changes sshd's config keeps its old
	// state in each, so the rollback of such a step puts it back. When the
	// session ends before such a step ran, the helper puts back the paths of
	// the step.
	SSHD []string `json:"sshd,omitempty"`
	// LoadsSSHD is set on a step with confirm_access that loads sshd. Its
	// rollback timer tests the sshd files of its store.
	LoadsSSHD bool `json:"loads_sshd,omitempty"`
	// Confirm is the confirm_access of the step: a change starts the
	// rollback timer, which puts back the whole store.
	Confirm bool `json:"confirm,omitempty"`
	// Handler is the record of the handler whose step with confirm_access
	// this is. After the access check passes or the rollback puts the files
	// back, the end of the run puts back nothing for that handler.
	Handler string `json:"handler,omitempty"`
}

// Ended is the result of end. Error is the error of end; PutBack holds the
// handlers whose files came back also when end failed.
type Ended struct {
	PutBack []PutBack `json:"put_back,omitempty"`
	Error   string    `json:"error,omitempty"`
}

// PutBack is a result of end: a handler with confirm_access that did not
// run, by its record, and the paths of the steps that notified it, which
// came back.
type PutBack struct {
	Handler string   `json:"handler"`
	Paths   []string `json:"paths"`
}

// Booted is the params of booted: the boot ID before the reboot, and the
// time to wait for the system to start.
type Booted struct {
	Old  string        `json:"old"`
	Wait time.Duration `json:"wait"`
}

// Boot is the result of booted. Same is set when the host has not rebooted
// yet. RebootError is set instead when the reboot command failed, so the host
// does not reboot. State is that of
// systemctl is-system-running; Failed are the failed units of a degraded
// system. Kernel is the running kernel, and Newest the
// newest kernel in /boot of its flavor. Packages are those that
// /run/reboot-required.pkgs lists.
type Boot struct {
	Same        bool     `json:"same,omitempty"`
	RebootError string   `json:"reboot_error,omitempty"`
	State       string   `json:"state,omitempty"`
	Failed      []string `json:"failed,omitempty"`
	Kernel      string   `json:"kernel,omitempty"`
	Newest      string   `json:"newest,omitempty"`
	Packages    []string `json:"packages,omitempty"`
}

// Then is a record of a then: the scope of its step, and its module and main
// arguments, one for each element of a loop.
type Then struct {
	Recipe   string   `json:"recipe,omitempty"`
	Pipeline string   `json:"pipeline,omitempty"`
	Stage    string   `json:"stage,omitempty"`
	Handler  string   `json:"handler,omitempty"`
	Module   string   `json:"module,omitempty"`
	Mains    []string `json:"mains,omitempty"`
}

// Matches reports whether o is a record of the same step as t: the same scope
// and module, and a main argument in common.
func (t Then) Matches(o Then) bool {
	in := func(m string) bool { return slices.Contains(o.Mains, m) }
	return t.Recipe == o.Recipe && t.Pipeline == o.Pipeline && t.Stage == o.Stage && t.Handler == o.Handler && t.Module == o.Module &&
		slices.ContainsFunc(t.Mains, in)
}

// Command is the params of command, which runs the command and then removes
// the records that match its then.
type Command struct {
	Command string `json:"command"`
	Then    Then   `json:"then"`
}

// Exec is the params of exec, which runs a command of winch exec. Its result
// is a module.ExecResult. A zero Timeout is the limit of every host command.
type Exec struct {
	Command string        `json:"command"`
	Timeout time.Duration `json:"timeout,omitempty"`
	// Stream makes the helper send the output while the command runs, in
	// stdout and stderr responses, with no limit of size. The result then has
	// no output.
	Stream bool `json:"stream,omitempty"`
	// Stdin gives the command the data of the stdin requests as its stdin.
	// Without it, the command reads /dev/null.
	Stdin bool `json:"stdin,omitempty"`
}

// Stdin is the params of stdin: the next part of the stdin of the running
// exec command, or its end. It has the ID of the exec request and gets no
// answer but an ack. The helper drops it when no such command runs.
type Stdin struct {
	Data []byte `json:"data,omitempty"`
	EOF  bool   `json:"eof,omitempty"`
}

const (
	// StdinPart is the most data of one stdin request.
	StdinPart = 32 << 10
	// StdinWindow is the most stdin requests without an ack. The helper holds
	// at most that many, so it always reads its input and sees its end.
	StdinWindow = 16
)

// Check is a record of a pending health gate: its pipeline and stage. A record
// with a recipe, a handler, or a step is of an assert, a module that winch no
// longer has.
type Check struct {
	Recipe   string `json:"recipe,omitempty"`
	Pipeline string `json:"pipeline,omitempty"`
	Stage    string `json:"stage,omitempty"`
	Handler  string `json:"handler,omitempty"`
	Step     int    `json:"step,omitempty"`
}

// Pending is the result of pending: the records of the project.
type Pending struct {
	Handlers []string `json:"handlers"`
	Then     []Then   `json:"then"`
	Checks   []Check  `json:"checks,omitempty"`
	// Rollback is the plan of the rollback of an earlier run whose timer
	// process is gone: the files that it puts back and what it runs.
	Rollback []string `json:"rollback,omitempty"`
}

// Handled is the params of handled: the handler whose record the helper
// removes.
type Handled struct {
	Name string `json:"name"`
}

// StepResult is the result of check and apply, with the new state.
type StepResult struct {
	module.Result
	State module.State `json:"state"`
}

// Health is the params of health: run Command until it exits 0, then keep
// running it for Stable. The gate fails when it does not pass within Timeout.
// The helper removes the record Check when the gate passes.
type Health struct {
	Command string        `json:"command"`
	Stable  time.Duration `json:"stable"`
	Timeout time.Duration `json:"timeout"`
	Check   Check         `json:"check"`
}
