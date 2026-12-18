// Package module holds the modules. The controller decodes and validates
// their arguments; the helper checks and applies them on the host.
package module

import (
	"context"
	"errors"
	"maps"
	"slices"
	"time"
)

// ErrNeedContent is the error of an apply that must write content it did not
// get. The controller sends the step again with the content.
var ErrNeedContent = errors.New("apply needs the content")

type Status string

const (
	OK     Status = "ok"
	Change Status = "change"
	// Unknown is the status of a step that cannot know whether it changes
	// something: a cmd without creates.
	Unknown Status = "unknown"
)

// Tool is a program or a file of a package, such as nft of nftables.
type Tool struct {
	Name    string `json:"name"`
	Package string `json:"package"`
}

type Action string

const (
	Create Action = "create"
	Modify Action = "change"
	Remove Action = "remove"
)

// Result is the outcome of a check. Changes are lines for the plan. Old is
// the current text content when the content changes, for the diff. New is
// the new text content of copy_from or stock. OldReason says why the plan
// shows no diff when the content changes: the current or the new content is
// not text, or is larger than 1 MiB. Link is
// the target of the symbolic link at the path that the step follows.
// StartedBy are the active or enabled units that start the unit that a
// service step stops or disables; the plan needs a step for each. Deferred
// marks a reboot step that an earlier step can require.
type Result struct {
	Status  Status   `json:"status"`
	Action  Action   `json:"action,omitempty"`
	Changes []string `json:"changes,omitempty"`
	Old     *string  `json:"old,omitempty"`
	// Masked is what winch keeps of the old content, with no secret value, so
	// the plan can mask the removed lines of Old.
	Masked    *string  `json:"masked,omitempty"`
	New       *string  `json:"new,omitempty"`
	OldReason string   `json:"old_reason,omitempty"`
	Link      string   `json:"link,omitempty"`
	StartedBy []string `json:"started_by,omitempty"`
	// Starts is set on a service step that starts its unit.
	Starts bool `json:"starts,omitempty"`
	// MissingUnitFiles are the paths of a missing service unit file. A
	// selected removal of any of these paths suppresses the plan's note.
	MissingUnitFiles []string `json:"missing_unit_files,omitempty"`
	// Missing are the user and the dir of a cmd that runs, and the owner and
	// the group of a step that sets them, as "user <name>", "group <name>",
	// or "dir <path>", that do not exist on the host.
	Missing []string `json:"missing,omitempty"`
	// Stderr is what a failed unless of a cmd wrote to stderr, up to
	// outputLimit.
	Stderr string `json:"stderr,omitempty"`
	// MissingTools are the programs and files that the step needs and the
	// host lacks.
	MissingTools []Tool `json:"missing_tools,omitempty"`
	Deferred     bool   `json:"deferred,omitempty"`
	// Validates is set on a change for which apply runs the validate command
	// of the step.
	Validates bool `json:"validates,omitempty"`
	// Guard is set on a change that can lock out the login user: apply
	// checks the access after it, as for confirm_access.
	Guard bool `json:"guard,omitempty"`
	// Timer is set by an apply that started the rollback timer: the time
	// that the timer has left.
	Timer time.Duration `json:"timer,omitempty"`
	// Failed is the error of a guarded cmd whose command failed. The timer
	// runs on, so that the access check decides whether the paths go back.
	Failed string `json:"failed,omitempty"`
	// SourceSHA256 is the hash of the content that copy_from or stock
	// reads on the host, so the plan hash covers it.
	SourceSHA256 string `json:"source_sha256,omitempty"`
	// OthersRead is set when others can read the existing file that the step
	// edits in place.
	OthersRead bool `json:"others_read,omitempty"`
}

// WritesContent reports whether the change writes or removes the content of a
// file.
func (r Result) WritesContent() bool {
	return r.Old != nil || r.OldReason != "" || r.Action == Remove
}

// State is what earlier steps of the run did on the host. The controller
// keeps it per host and sends it with each step.
type State struct {
	// IndexFresh is true after an install of the run refreshed the package
	// index.
	IndexFresh bool `json:"index_fresh,omitempty"`
	// Refreshed is true after a step of the run, also in the plan, refreshed
	// winch's package index, and no later step changed a source.
	Refreshed bool `json:"refreshed,omitempty"`
	// Upgraded is true after an upgrade step of the run. Unlike Refreshed, apply
	// does not start with it from the plan, so it holds only for later steps.
	Upgraded bool `json:"upgraded,omitempty"`
	// Sources is true after a repo step of the run changed a source or a key.
	// Later checks read winch's package index of the sources that the run
	// will have.
	Sources bool `json:"sources,omitempty"`
	// RemovedUsers are the users that earlier steps of the host remove.
	RemovedUsers []string `json:"removed_users,omitempty"`
	// MovedUsers are the users that earlier steps of the host move to
	// another primary group.
	MovedUsers []string `json:"moved_users,omitempty"`
	// Paths are the results of the earlier file, dir, and link steps of the
	// host, in order.
	Paths []Planned `json:"paths,omitempty"`
	// Packages are the versions that earlier pkg and upgrade steps install,
	// by package name. Only the plan keeps them; at apply, dpkg has them.
	Packages map[string]PlannedPkg `json:"packages,omitempty"`
	// LoginUID is the UID of the session's login user. The helper sets it.
	LoginUID uint32 `json:"-"`
	// SSHConnection is the SSH_CONNECTION of the session's login. The helper
	// sets it.
	SSHConnection string `json:"-"`
}

// Module is the decoded arguments of one step. Main returns the main
// argument for the plan. Check updates the state. Apply runs on the value
// that Check returned a change for, and does what Check decided. Both tell
// say the lines for the person while they wait for the host.
type Module interface {
	Main() string
	Check(ctx context.Context, st *State, say Say) (Result, error)
	Apply(ctx context.Context, say Say) error
}

// Say takes the lines for the person while a step works on the host.
type Say interface {
	// Note tells a fact about the host that needs no fix.
	Note(text string)
	// Warn tells a problem on the host to fix.
	Warn(text string)
	// Progress tells what the host does now.
	Progress(text string)
}

// Silent is a Say that drops the lines.
type Silent struct{}

func (Silent) Note(string) {}

func (Silent) Warn(string) {}

func (Silent) Progress(string) {}

// WithText is a module whose plan shows a diff from the old text of a check
// result. Text returns the new text and the reason the plan shows no diff to
// it, or "" when the plan shows one.
type WithText interface {
	Module
	Text() ([]byte, string)
}

// WithValidate is a module with a validate command: "" when it has none.
type WithValidate interface {
	Module
	ValidateCommand() string
}

// WithContent is a module that writes content. A check sends only the hash
// of the content.
type WithContent interface {
	WithText
	WithoutContent() Module
}

var modules = map[string]struct {
	new        func() Module
	text, body string
}{
	"certbot":  {func() Module { return new(Certbot) }, "get a Let's Encrypt certificate", "The step runs certbot certonly. Renewal stays with certbot's own timer. Install the package certbot in an earlier pkg step. The nginx and apache authenticators also need python3-certbot-nginx or python3-certbot-apache."},
	"cmd":      {func() Module { return new(Cmd) }, "run a command", "Without creates or unless, the check result is unknown, and apply runs the command each time. A command in a handler runs only after a change. Run winch doc handlers. A secret in the command does not show in the process list of the host. A program that the command starts with the secret as an argument, such as psql -c, does show it."},
	"debconf":  {func() Module { return new(Debconf) }, "set a debconf answer", "Only the scripts of a package read its answers. Put the step before the pkg step that installs the package, also when the package comes in as a dependency.\n\nAfter a package loaded the question, as at its install, the check compares type with the type of the question. A select or multiselect value must be one of the choices of the question. A type that differs, or a value that is not a choice, fails the check."},
	"dir":      {func() Module { return new(Dir) }, "manage a directory", "The step creates missing parent directories, owned by root with mode 0755. winch checks owner, group, and mode on every run.\n\nWith source, the step deploys a directory of the controller. The plan shows each file and each directory as its own step. With purge: true, the step also removes what the source directory does not have."},
	"download": {func() Module { return new(Download) }, "download a file or an archive", "The host fetches the file and checks its sha256. A download with another checksum fails and keeps the old file. A step has path or unpack."},
	"file":     {func() Module { return new(File) }, "manage a file", "At most one of content, template, source, copy_from, and stock sets the content. A step without any of them manages only the owner, group, and mode that it gives, of a file that exists. The step creates missing parent directories, owned by root with mode 0755."},
	"firewall": {func() Module { return new(Firewall) }, "filter incoming traffic", "The step owns the nftables table inet winch and changes no other table. The rules of Docker, fail2ban, or /etc/nftables.conf stay. Its input chain filters traffic to the host. The step does not filter forwarded or outgoing traffic. Traffic that Docker forwards to a container passes the forward hook, so a port that Docker publishes stays open. Publish the port on 127.0.0.1 when only a local proxy reaches the container. A host has at most one firewall step in a run.\n\nThe step needs nft: install the package nftables in an earlier pkg step.\n\nEvery change gets the access check and the rollback of confirm_access. When the access check fails after the new rules load, the old rules come back.\n\nThe check fails when a file of the step on the host, such as /etc/winch/firewall.nft, is larger than 1 MiB."},
	"group":    {func() Module { return new(Group) }, "manage a group", ""},
	"hostname": {func() Module { return new(Hostname) }, "set the host name", "The check compares name with the static name in /etc/hostname and with the running name. When one of them differs, the step sets the name."},
	"line":     {func() Module { return new(Line) }, "manage one line in a file", "When one line matches match, the step replaces it with line. When none matches, the step adds line at the end of the file. Without absent, more than one matching line fails the check. With absent, the step removes every matching line."},
	"link":     {func() Module { return new(Link) }, "manage a symbolic link", "The step creates missing parent directories, owned by root with mode 0755."},
	"pkg":      {func() Module { return new(Pkg) }, "install or remove packages", "The step installs packages from the package sources by name. To install a .deb file, use a cmd step: apt-get install -y <path>, with an unless.\n\nBefore the first install of a run on a host, apply refreshes the package index. After a repo step changed something, the next pkg step refreshes it again."},
	"reboot":   {func() Module { return new(Reboot) }, "reboot the host", ""},
	"repo":     {func() Module { return new(Repo) }, "manage an apt source", "The check fails when the source file or the key file on the host is larger than 1 MiB."},
	"service":  {func() Module { return new(Service) }, "control a systemd unit", "With running: false, a missing unit file is ok, with the note <unit> does not exist. A service step with confirm_access: true runs the access check after the step, and rolls back when it fails. Run winch doc step.confirm_access. In a handler, restarted and reloaded check as ok when a service step of the run started the unit after the handler's last notify, no earlier step of the handler changed anything, and the step has no confirm_access.\n\nA start or restart of a unit of type notify, notify-reload, dbus, or oneshot waits until the unit reports that it is ready, as systemctl start does. A unit of type simple, exec, forking, or idle does not report readiness. After its start or restart, apply watches it for 2 seconds. A reload of such a unit without ExecReload is a restart, and gets the watch. The step fails when the unit is not running then, or when systemd restarted it in that time. A unit that crashes after the 2 seconds passes. A reload ends when ExecReload ends: one that only sends a signal is confirmed as sent, and the unit can still end after it. A health gate checks that a service works. Run winch doc pipeline.health.\n\nWhen systemd reports that a unit file changed on disk, or a drop-in in /etc/systemd/system/<unit>.d/ is not loaded, the step runs systemctl daemon-reload first. daemon-reload does not restart a running unit. A step with restarted: true does. A file step that writes a drop-in needs no daemon-reload in then when a service step of the unit comes after it."},
	"timezone": {func() Module { return new(Timezone) }, "set the time zone", ""},
	"unit":     {func() Module { return new(Unit) }, "manage a systemd unit file", "A change of the file, also of its owner or mode, runs systemctl daemon-reload. daemon-reload does not restart a running unit. A handler with restarted: true does.\n\nThe step also checks an ok file: systemd can still need a reload, as after a run that wrote the file and then failed. Then the step runs daemon-reload as a change, so its handlers run. A template unit, such as app@.service, skips this check."},
	"upgrade":  {func() Module { return new(Upgrade) }, "upgrade the installed packages", "The step refreshes the package index, also during the plan, and checks for pending upgrades."},
	"user":     {func() Module { return new(User) }, "manage a user account", "A step that creates a user also creates its home directory, except /nonexistent. Without group, it also creates a group with the name of the user. A system user gets the home /nonexistent and the shell /usr/sbin/nologin. The defaults and system count only when the step creates the user."},
}

// New returns empty arguments for the module name.
func New(name string) (Module, bool) {
	m, ok := modules[name]
	if !ok {
		return nil, false
	}
	return m.new(), true
}

func Names() []string {
	return slices.Sorted(maps.Keys(modules))
}
