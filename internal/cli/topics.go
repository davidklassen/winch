package cli

const docProject = `project

A project is a directory with a winch.yaml file. winch loads the
project from the working directory. This winch.yaml is a complete
project:

  name: shop
  hosts:
    web1.shop.com:
  steps:
    - file: {path: /etc/motd, content: "Welcome to shop.com\n"}

To check the project, see the changes, and apply them, run:

  winch validate
  winch plan
  winch apply

Top-level keys:

  name         The name of the project. Required.
  hosts        The hosts to configure, and the groups each host is
               in. See winch doc hosts.
  groups       Variables for the hosts of a group. See winch doc
               hosts.
  vars         Variables for every host. See winch doc values.
  steps        The steps to run on each host. See winch doc steps.
  stages       Steps split into stages that run one after the other.
               The steps and stages keys are mutually exclusive. See
               winch doc stages.
  handlers     Steps that run only when a step notifies them. See
               winch doc handlers.
  recipients   The age public keys that can decrypt the secrets of
               the project. See winch doc secrets.
  ssh_config   An SSH configuration file to use instead of
               ~/.ssh/config. It can Include ~/.ssh/config.

The name must contain only letters, digits, ".", "_", and "-", and
cannot begin with ".". State on a host is stored under the project
name, so two projects that manage the same host must have different
names.

Use !include <path> to include another YAML file. It can be used in
place of any value, and works as if the content of the file had been
written there:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

Relative paths are resolved relative to the directory of the file
that contains them, not to the working directory. This applies to
!include and to every other path in a project file.

YAML

Project files are YAML 1.2. The only booleans are true and false:
yes, no, on, and off are strings. Unknown keys, duplicate keys, and
merge keys (<<) are errors. A duration is a number with a unit, such
as 90s or 10m. Units can be combined, as in 1h30m.

Staging and production

A project has one set of hosts. To keep staging and production
separate, use one project for each environment and include the files
they have in common:

  staging/winch.yaml   steps: !include ../steps.yaml
  prod/winch.yaml      steps: !include ../steps.yaml
`

const docStages = `stages

By default, each host runs all its steps, and the hosts run in
parallel. Use stages when some hosts must finish before others start,
for example the database before the web servers. A stage must
complete on every host before the next stage begins.

  stages:
    - steps: !include base.yaml
    - name: web
      steps: !include web.yaml
      parallelism: 1

In this example, every host runs the steps of base.yaml first. The
stage web then runs on one host at a time.

The steps and stages keys are mutually exclusive in a project. A
stage has these keys:

  name          Optional. The name of the stage, shown in the plan
                and in messages. --stages selects stages by name. A
                stage without a name is shown as its number.
  steps         Required. The list of steps. See winch doc steps.
  parallelism   The maximum number of hosts that run the stage in
                parallel. Must be at least 1. Defaults to all hosts.
                The next host starts as soon as a host finishes.
                Hosts with a pending health check for the stage start
                first, then the rest, each in the order they are
                listed under hosts. With 1, the web servers are
                updated one at a time, and no further host starts
                after one fails.
  healthcheck   A command that must succeed on a host after the stage
                has changed it. See "Health checks" below.

Stage names must be unique. A name cannot be a number and cannot
contain spaces or commas.

The plan groups the steps of each host by stage:

  web1.shop.com
    1
      + file /etc/motd
    web
      nginx
        ~ file /etc/nginx/nginx.conf

To plan or apply only some stages, pass --stages with a
comma-separated list of names, such as --stages web,db. The selected
stages run in the order they are defined in the project, not in the
order given on the command line.

Health checks

A health check tells winch how to test that a host still works after
a stage has changed it: that the web server responds, or that the
database accepts connections. Combined with parallelism, it stops a
bad change at the first host.

  stages:
    - name: web
      steps: !include web.yaml
      parallelism: 1
      healthcheck: {command: curl -sf http://localhost/, stable: 10s}

The command is run on the host repeatedly, with one second between
attempts, until it exits with status 0. In this example, it must then
keep succeeding for 10 seconds. It runs like the command of a cmd
step: through sh -e, as root. A health check has these keys:

  command   Required. The command to run, as a string or a !tpl.
  stable    The minimum time, such as 10s or 2m, that the command
            must keep succeeding before the check passes. A failure
            resets the timer. Defaults to 0s (one success is enough).
  timeout   The maximum time for the whole check, including stable.
            A command that is still running at that point is killed.
            Must be greater than stable. Defaults to 60s.

The check runs on a host only if the stage has changed something on
it. A cmd step without creates or unless runs on every apply, and so
does the health check of its stage. The check is not shown in the
plan. When it passes, winch apply prints one line. With parallelism,
the next host starts only after that:

  web1.shop.com: web: health check passed

If the check does not pass within the timeout, the host fails. The
error ends with the exit status of the last attempt, followed by its
output:

  web1.shop.com: web: health check: did not pass within 60s: exit status 7

If the last attempt succeeded, but the command has not kept
succeeding for the stable time, the error is:

  web1.shop.com: web: health check: passed, but not for 10s within 60s

If the shell cannot find or execute the command (exit status 127 or
126), the host fails immediately, without waiting for the timeout:

  web1.shop.com: web: health check: exit status 127: /dev/fd/3: 1: curll: not found

If winch apply stops on a host after a change but before the check
has passed, the check is left pending on that host. The next plan
shows it with its command, even if no step has changes:

  web1.shop.com
    web
      ! health check
          curl -sf http://localhost/

Fix the problem and run winch apply again. The pending check runs
after the steps and handlers of its stage. With parallelism, the
hosts with a pending check for the stage start first.

A pending check belongs to its stage. If --stages excludes that
stage, the check does not run, and the plan prints a note:

  health check waits for stage web, which is not selected

If the stage or its healthcheck has been removed from the project,
the pending check cannot run. The plan shows which one is missing:

  ! health check will not run: stage web is no longer in the project
  ! health check will not run: stage web no longer has a health check

winch apply then discards the pending check and prints:

  web1.shop.com: pending health check removed

When a host fails

The other hosts that are already running the stage finish it. In a
stage with parallelism, the remaining hosts are not started. Later
stages do not run. Every host that still has steps to run is reported
as not started:

  app1.shop.com: not started: web1.shop.com failed in stage web

winch does not roll back the stages that have completed. Fix the
problem and run winch apply again.
`

const docHosts = `hosts

The hosts key in winch.yaml lists the servers that winch manages.
Groups let you select several hosts by one name and set variables for
all of them.

  hosts:
    web1.shop.com: {groups: [web]}
    db1.shop.com:  {groups: [db], vars: {pg_memory: 8G}}
    mail.shop.com: {groups: [mail, web], address: 192.0.2.10, user: admin}

  groups:
    web: {vars: {worker_count: 8}}

Each key under hosts is the name of a host. A host accepts these
keys, all optional:

  address   The DNS name or IP address to connect to. Defaults to the
            name of the host.
  user      The user to log in as. Defaults to the user that ssh
            chooses: User in your SSH config, or your local user
            name.
  groups    A list of the groups the host is in.
  vars      Variables for this host only. See winch doc values.

Groups

A host is put in a group by naming the group in its groups list. This
is the reverse of an Ansible inventory, where each group lists its
hosts. A group exists as soon as one host names it. Groups are not
declared anywhere else.

The top-level groups key does not define groups or their members. It
only sets variables for the hosts of a group, so a group without
variables needs no entry there. In the example above, web1.shop.com
and mail.shop.com are in the group web and get worker_count. The
groups db and mail have no variables and no entry.

A host and a group cannot have the same name. Names cannot contain
spaces, commas, or control characters.

--hosts and the hosts field of a step accept a comma-separated list
of host and group names, such as web,db1. A group name selects every
host in the group.

SSH

winch connects with the ssh on your machine, and uses your SSH config
(~/.ssh/config, or the file set in ssh_config), your keys, and your
agent. The name of the host is matched against the SSH config, so set
the port, the identity file, and other options there. --user
overrides the login user for all hosts of a run.

ssh runs in batch mode: it never prompts for a password, a
passphrase, or host key confirmation. Before the first run:

  - add the host key of each host to known_hosts: run ssh <host> once
  - add a key that has a passphrase to the SSH agent: run ssh-add

After a run that changes a host, winch apply logs in once more over
a new SSH connection, to test that the login still works. The
login test uses the same SSH config, so at the end of the run:

  - sshd must still listen on the port in your SSH config
  - your key must still be in the SSH agent. A key added with
    ssh-add -t must not expire during the run.

See winch doc apply.

Connecting to a host times out after 15 seconds. A connection that
stops responding is closed after 45 seconds. ControlMaster,
forwarding, and RemoteCommand in your SSH config are ignored.

Host requirements

  - Linux on amd64 (x86_64) or arm64 (aarch64)
  - sh, coreutils, and gzip
  - passwordless sudo (NOPASSWD) for the login user, unless it is root
  - shell access for the login user: no command= in authorized_keys,
    and no nologin shell

winch runs on a host as root, through a helper that it copies to the
host. The helper and winch's state are stored in /var/lib/winch,
which is readable only by root. To remove winch from a host, delete
/var/lib/winch. Pending handlers and health checks are lost with it.

winch plan and winch apply lock each host they run on, so only one
of them can run on a host at a time. If another run holds the lock,
the second run fails on that host and reports who holds it. winch
exec does not take the lock and can run at any time.
`

const docSteps = `steps

The steps key in winch.yaml is a list of steps. On each host they run
in order, from top to bottom. A step uses one module, such as file or
cmd, or one recipe. See winch doc recipes.

  steps:
    - file: {path: /etc/motd, content: "Welcome\n"}
    - name: reload nginx
      cmd: {command: systemctl reload nginx}
      hosts: web

In addition to its module, a step accepts these fields:

  name        A label for the step, shown in the plan. Defaults to
              the module and its main field, such as file /etc/motd.
  hosts       A comma-separated list of host and group names, such as
              web,db1. The step runs only on these hosts. Defaults to
              all hosts.
  when        An !expr. The step runs only if it evaluates to true.
  loop        A list, or an !expr that returns one. The step runs
              once for each element, which is available as item.
  on_change   The handler to notify when the step changes something.
              See winch doc handlers.
  vars        Variables to pass to the recipe. Only valid in a recipe
              step.

For example, to add two users on the hosts of the group admin:

  - user: {name: !expr item, groups: [sudo]}
    when: !expr '"admin" in host.groups'
    loop: [alice, bob]

The when expression is evaluated once, before the loop, so it cannot
reference item. In Ansible, when is evaluated for each item. To skip
some elements, filter the list instead:

  loop: !expr 'filter(vars.users, .active)'

With loop, the handler runs only once, regardless of how many
elements changed something.

A recipe step accepts name, hosts, when, and vars, but not loop or
on_change. Its when and vars cannot reference the defaults of the
recipe.
`

const docHandlers = `handlers

A handler is a list of steps that runs only after a change, for
example a reload after a config file changes. A handler runs once,
regardless of how many steps notify it.

  steps:
    - file: {path: /etc/nginx/sites-available/app, template: app.conf}
      on_change: reload
  handlers:
    reload:
      - cmd: {command: systemctl reload nginx}

In this example, nginx is reloaded at the end of the run if the step
changes the file.

A step notifies a handler with on_change, which takes the name of
the handler. The name is looked up in the recipe of the step first,
then in the project. A cmd step without creates or unless runs on
every apply, and so does its handler.

A handler of a recipe runs when the recipe has finished. A handler of
the project runs at the end of the stage, even if a step inside a
recipe notified it. Without stages, that is the end of the run.

Handlers run in the order they are defined, not in the order they are
notified. If one must run before another, such as daemon-reload
before restart, define it first.

A step of a handler cannot use a recipe and cannot have on_change. To
run several commands one after the other, put the steps in the same
handler.

A recipe step cannot have on_change. Set on_change on the individual
steps inside the recipe.

The plan shows each handler that will run, with its steps. winch
apply prints one line after the handler has run:

  web1.shop.com: nginx: ! handler reload

When a run stops

If a run stops after a step has changed something but before its
handler has run, the config is changed but the service is not
reloaded. The handler is left pending on the host. The next apply
runs it, and the plan shows it even if nothing else changes.

A pending handler runs as it is defined in the project now, not as it
was defined when the run stopped. If a handler failed, fix it and run
winch apply again. The handler still runs after the steps, so a step
that you add to repair the host runs before it.

A pending handler belongs to the stage in which it was notified. If
--stages excludes that stage, the handler does not run, and the plan
prints a note:

  handler reload waits for stage web, which is not selected

The handler runs the next time that stage is applied.

After a run that stopped, a handler may run once more than necessary,
so handlers must be idempotent.

If the handler or its stage is no longer in the project, or its
recipe no longer runs on the host, a pending handler cannot run. The
plan shows the reason, and winch apply discards the pending handler:

  ! handler reload will not run: it is no longer in the project
  ! handler reload will not run: stage web is no longer in the project
  ! handler reload will not run: recipe nginx no longer runs on this host

To run its command anyway, use winch exec.
`

const docRecipes = `recipes

A recipe (a role in Ansible) is a reusable list of steps that takes
variables. It is usually kept in its own file, together with its
handlers and the defaults of its variables. For example, a recipe for
an nginx site:

  # recipes/site.yaml
  vars:
    port: 80
  steps:
    - file: {path: !tpl '/etc/nginx/sites-enabled/{{ vars.site }}', template: site.conf}
      on_change: reload
  handlers:
    reload:
      - cmd: {command: systemctl reload nginx}

A step uses the recipe with the recipe key and passes values in vars:

  steps:
    - recipe: !include recipes/site.yaml
      vars: {site: shop.com}
    - recipe: !include recipes/site.yaml
      vars: {site: blog.shop.com, port: 8080}

In the plan, the steps of a recipe are shown under the name of its
file, here site. To tell two uses of a recipe apart, give the recipe
step a name: with name: blog, it is shown as site: blog.

Unlike an Ansible role, a recipe runs every time it is used, even
twice on the same host. Its handlers also run each time, at the end
of the recipe. See winch doc handlers.
`

const docValues = `values

A variable can be set in six places. They are listed in order of
precedence, from lowest to highest. A later one overrides an earlier
one:

  1. the vars of a recipe: its defaults
  2. the vars of the project
  3. the vars of a group. For a host in several groups, a group later
     in its groups list takes precedence.
  4. the vars of a host
  5. the vars of a recipe step, for that one use of the recipe
  6. --set vars.<name>=<value>. The value is parsed as YAML.

The value with the highest precedence replaces the others whole: maps
and lists are not merged.

The vars key can also be a list of maps. The maps are processed in
order, and a later map overrides an earlier one:

  vars:
    - !include ../common.yaml
    - {domain: staging.shop.com}

Variables are not declared. Set a variable in any of these places and
reference it as vars.<name>. A variable name can only contain
lowercase letters, digits, and underscores, and cannot begin with a
digit.

The defaults of a recipe are visible only to the steps and handlers
of that recipe.

The value of a variable can be an !expr or a !tpl that references
other variables:

  vars:
    domain: shop.com
    url: !tpl https://{{ vars.domain }}/

The name after vars must be written literally: vars.users is valid,
but vars[item] and keys(vars) are errors. A key inside a value can be
dynamic, as in vars.users[item].

winch validate reports a variable that a step references but that is
not set on a host, and a variable that is set but unused:

  recipes/nginx.yaml:12:9: vars.nginx_port is not set on web1.shop.com. Set it in vars, or limit the step with hosts.
  winch.yaml:8:5: vars.ngnix_port is unused. Did you mean nginx_port?
`

const docExpressions = `expressions

A value tagged !expr is an expression and evaluates to a value of any
type. A value tagged !tpl is a template and is rendered to a string.
An untagged string is used verbatim, so {{ }} in it is not rendered.

  when: !expr host.facts.os.version == "13"
  path: !tpl /etc/nginx/sites-available/{{ vars.nginx_site }}
  peers: !expr 'filter(hosts, "web" in .groups && .name != host.name)'

Expressions are written in expr (https://expr-lang.org). Templates,
both !tpl values and template files, use the syntax of expr-template,
not Jinja2. Text outside {{ }} is copied to the output unchanged. A
{{ expression }} block is replaced with the value of the expression.
The control structures are {{ if x }}, {{ else }},
{{ for x in list }}, and {{ end }}.

The following names are available in an expression:

  vars    The variables in scope: those of the current host and,
          inside a recipe, those of the recipe.
  host    The current host: name, address, groups, vars, facts.
  hosts   A list of all hosts of the project, in the order they are
          listed under hosts. Each element has the same keys as host.
  item    The current element, in a step with loop.

The host.vars map contains the variables set for the project, for the
groups of the host, for the host, and with --set. Variables of a
recipe are not included.

A key that is not present in a map evaluates to nil. In a template,
nil is printed as <nil>, a list as [a 2], and a map as map[a:x b:1].
The functions keys, values, and toPairs return the entries of a map
sorted by key, so the result is the same on every run.

When an expression returns an error, the host fails and the run
continues on the other hosts.

In addition to the built-in functions of expr, winch provides:

  quote(s)        Returns s quoted as one word for a POSIX shell.
  pgquote(s)      Returns s as a PostgreSQL string literal: E'...'.
  mysqlquote(s)   Returns s as a MySQL or MariaDB string literal:
                  '...'. Backslashes are doubled, which is wrong when
                  the SQL mode includes NO_BACKSLASH_ESCAPES.
  json(v)         Returns v encoded as JSON. <, >, and & are not
                  escaped.

The expr built-ins now() and $env are not available.
`

const docFacts = `facts

Facts are properties of a host that winch gathers from the host
itself. In an expression, reference a fact as host.facts.<name>:

  os.id                            OS identifier: "debian", "ubuntu"
  os.version                       OS version: "13", "24.04"
  os.codename                      Release code name: "trixie", "noble"
  os.arch                          Architecture: "amd64" or "arm64"
  reboot_required                  true if the host has the file
                                   /var/run/reboot-required
  ssh.ed25519, ssh.ecdsa, ssh.rsa  The host's public SSH key of that
                                   type, or "" if it has none
  net.ipv4, net.ipv6               The host's address on its default
                                   route, or "" if it has none

This is the complete list. The os.version fact is a string, so
compare it with "13", not 13.

Facts are gathered once per host, at the start of the run. If an
expression references the facts of other hosts, winch connects to
every host of the project, including the hosts that --hosts excludes,
and all of them must be reachable.
`

const docSecrets = `secrets

A secret is a value in winch.yaml that is encrypted with age
(https://age-encryption.org). To add one:

  winch secret init                       generate your age key and add
                                          its public key to recipients
  winch secret encrypt vars.db_password   enter the value, which is
                                          stored encrypted in winch.yaml
  winch plan                              the plan shows it as (secret)

A secret is encrypted to every public key listed under the
recipients key, and every recipient can decrypt it:

  recipients: [age1...]
  vars:
    db_password: !secret YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IFgyNTUxOSB...

The age key

Secrets are decrypted with your age key. The default key file is
~/.config/winch/age.key. Set WINCH_AGE_KEY to use another file. A
plugin key, such as a key of age-plugin-yubikey, can be used if the
plugin is in PATH.

Back up your age key. There is no way to recover a lost key, and once
every recipient's key is lost, the secrets cannot be decrypted.

winch plan, winch apply, and winch exec decrypt the secrets, so they
require the age key when the project has secrets. winch validate does
not.

With a YubiKey, a touch is required for each secret when a run
starts. To touch it only once, generate the key with the cached touch
policy:

  age-plugin-yubikey --generate --touch-policy cached

Adding and removing recipients

To add a recipient, ask them to run winch secret init, which adds
their public key to recipients. Then an existing recipient runs winch
secret rekey. Until then, the new recipient's runs fail with:

  your age key cannot decrypt the secrets of this project. Ask another
  recipient to run winch secret rekey.

winch secret rekey re-encrypts every secret, in winch.yaml and in the
files it includes, for the current recipients.

To remove a recipient, delete their public key from recipients and
run winch secret rekey.

A removed recipient can still decrypt the old versions of the secrets
in git history. Re-encrypting is not a substitute for rotating the
secrets: change the passwords and keys themselves, then encrypt the
new values.

Changing and reading a secret

  winch secret encrypt vars.api_key < key.txt   encrypt a value from a
                                                file or a pipe
  winch secret generate vars.db_password        generate and encrypt a
                                                random password
  winch secret decrypt vars.db_password         decrypt and print the
                                                value

<path> is a dot-separated list of keys, starting at the top level of
winch.yaml:

  winch secret encrypt vars.envfiles.app.API_KEY
  winch secret encrypt 'hosts["db1.shop.com"].vars.db_password'

A key that contains a dot must be written in brackets and double
quotes, as in the second example. Put the whole path in single quotes
so that the shell passes it unchanged.

The value at the path is replaced. If the last key does not exist, it
is added, but the keys before it must exist. Comments and formatting
in the rest of the file are preserved.

If a key on the path is an !include, the path continues in the
included file, and the secret is written to that file. The output
names the file that was changed:

  $ winch secret encrypt vars.smtp_password
  replaced vars.smtp_password in ../common.yaml

If the vars key is a list of maps, the variable is replaced in the
last map that sets it, because the last value takes precedence. A new
variable is added to the last map.

A path cannot go into a map in flow style, such as app: {API_KEY: x}.
Write each key on its own line first:

  app:
    API_KEY: x

If <path> is omitted, the encrypt and generate commands print the
!secret line instead of storing it, and the decrypt command reads a
!secret line from standard input.

Secrets in output

Secrets are masked in the plan, in the output of apply, in error
messages, and in the output of commands. Each one is shown as
(secret). Only exact matches are masked: a transformed copy that a
command prints, such as the base64-encoded value, is not.

A value derived from a secret is also a secret: a template that
includes one, or the result of an if that tests one. A value given
with --set is never a secret.

winch exec on a single host does not mask secrets when its output is
piped or redirected to a file. The output of the command is passed
through unchanged.

If an expression that references a secret fails, its error message is
not shown, because the message could contain the value. Only the
file, line, and column are reported:

  winch.yaml:5:12: the error is hidden because the expression references a secret

In a diff, a line in which only the secret changed looks the same
before and after, so the new line is marked:

  ~ file /etc/app/env
      @@ -2 +2 @@
      -API_KEY=(secret)
      +API_KEY=(secret) (secret value changed)

To produce such a diff, a copy of each file that contains secrets is
kept in /var/lib/winch on the host, with the secrets removed. If the
file was edited by hand, winch cannot tell whether a changed line
contains a secret, and the line is shown as:

  -(line hidden: may contain a secret)

Only the secrets that are in the project can be masked. An old
password in a file that winch did not write appears in the diff in
plain text.
`

const docPlan = `plan

winch plan shows the changes that winch apply would make. It does not
make any changes to your hosts.

  $ winch plan
  web1.shop.com
    nginx
      ~ file /etc/nginx/nginx.conf
          @@ -12 +12 @@
          -    listen 80;
          +    listen 8080;

  db1.shop.com
    postgres
      ! cmd make install
      ? file /etc/postgresql/17/main/pg_hba.conf
          known after cmd make install
      ! cmd pg_ctlcluster 17 main reload
          runs every time

  3 hosts: 2 to change, 1 unchanged

The plan lists the steps that would make a change, grouped by host
and recipe, and by stage if the project has stages. See winch doc
stages. Unchanged steps and hosts are not shown. A change to the
content of a file is shown as a unified diff. The last line is a
summary of all hosts.

The lines under a step show the settings that apply will use: the
user and working directory of a command, the validate command of a
file, the owner, group, and mode that will be set, and the
directories that will be created for a new file.

Each step is preceded by a symbol that indicates what apply would do:

  +  create
  ~  change
  -  remove
  !  run a command, a handler, a pending health check, or a
     pending login test
  ?  unknown until apply; see Commands

A login test that an earlier run did not finish is shown as
! login test. winch apply runs it first. See winch doc apply.

Handlers

If a step with on_change would make a change, the handler that it
notifies is shown too, at the point where it will run:

  ~ file /etc/nginx/nginx.conf
      ...
  ! handler reload
      ! cmd systemctl reload nginx

A handler that was notified in an earlier run but has not run yet is
still pending. See winch doc handlers. The plan shows it the same
way, even if no step changes, and counts its host as "to change".

Two other lines can appear for a pending handler, at the top of its
host. Neither of them counts the host as "to change".

  ! handler reload will not run: it is no longer in the project

The handler or its stage is no longer in the project, or its recipe
no longer runs on the host. winch apply discards the pending handler.

  handler reload waits for stage web, which is not selected

The run is limited with --stages, and the handler belongs to a stage
that is not selected. It runs the next time that stage is applied.

A health check that has not passed yet is also pending. It is shown
like a pending handler, with the same two lines if it cannot run or
must wait. See winch doc stages.

Commands

winch cannot predict what a command will change, because a command
can do anything.

A cmd step without creates or unless runs on every apply. It is shown
with "runs every time" and is not counted as a change, so a host with
only such steps is unchanged.

A cmd step with creates or unless runs only when it is needed. When
it does run, it may change a file that a later step depends on, so
the result of that later step is unknown until apply. The later step
is shown as ? with "known after" and the command. This applies to
file steps without content and to cmd steps with creates or unless.

A cmd step with unless is also shown as ? if an earlier step has a
change, because its unless command would run against a host that does
not have that change yet.

All other steps are compared with the current state of the host.
After a command that will run, the plan can therefore be wrong about
a later step: its diff may be out of date, and so may the handlers
shown. winch apply checks each step again before it changes anything,
and runs the handlers of the steps that actually change.

Errors

If winch encounters an error in a step, it continues with the
remaining steps and prints all errors after the plan:

  web2.shop.com: nginx: file /etc/nginx/nginx.conf: templates/nginx.conf:14:9: vars.worker_count is not set on web2.shop.com

  3 hosts: 1 to change, 1 unchanged, 1 failed

A host with an error is counted as failed, and its plan is not shown.
winch plan then exits with code 1, and winch apply does not start
while any host has an error.

It is an error for two steps on the same host to manage the same
file.

Use in scripts

With --exit-code, the exit code tells a script whether there is
anything to change:

  0  No changes
  1  An error
  2  Changes

The plan is written to stdout. Errors and progress are written to
stderr.

Progress and colors

While winch plan runs, progress is reported on stderr: for each host,
whether it is connecting, sending the helper, or working on a step.
If the step runs a command, the last line of its output is appended.
When stdout and stderr are both terminals, each busy host has one
status line below the output:

  ⠼ db1.shop.com: postgres: file /etc/postgresql/17/main/pg_hba.conf (0:02)

Otherwise, a line is printed for a host that has spent 30 seconds on
one step, and again every 30 seconds:

  db1.shop.com: sending the helper: still running (30s)

Colors are used only when the output is a terminal. To disable them,
set NO_COLOR to any non-empty value. TERM=dumb disables both the
colors and the status lines.

If the plan is interrupted with Ctrl-C, winch prints "interrupted"
instead of the plan and exits with code 1.
`

const docApply = `apply

winch apply shows the plan, prompts for confirmation, and then makes
the changes on the hosts.

  $ winch apply
  web1.shop.com
    nginx
      + file /etc/nginx/conf.d/tune.conf
      ...

  Apply these changes? [y/N] y
  web1.shop.com: nginx: + file /etc/nginx/conf.d/tune.conf
  web1.shop.com: nginx: ! handler reload
  web1.shop.com: login test passed

  3 hosts: 1 changed, 2 unchanged

Answer y or yes to apply the changes. Any other answer cancels the
run: winch prints "nothing changed" and exits with code 0. If the
plan has nothing to apply, winch exits without prompting.

In a script or a CI job, pass --yes to apply without prompting:

  winch apply --yes

When winch apply runs non-interactively without --yes, it prints the
plan and exits with code 3. No host is changed.

If a host has an error in the plan, apply does not start on any host.
The plan and the errors are printed, and the last line gives the
number of failed hosts:

  apply did not start: 2 hosts failed in the plan

winch then exits with code 1. Fix the error, or limit the run to the
other hosts with --hosts.

While apply runs

By default, apply runs on all hosts in parallel. On each host, the
steps run in order, and a line is printed for each change as it is
made. In a project with stages, all hosts finish a stage before any
host starts the next one, and each line includes the name of the
stage. See winch doc stages.

Progress is reported in the same way as for the plan. See winch doc
plan. For a step that runs a command, the last line of the command's
output is appended:

  db1.shop.com: postgres: cmd make install: still running (60s): CC main.o

A host can change between the plan and your confirmation, so each
step is checked again immediately before it runs. If a step no longer
needs a change, winch prints "already in place" and does not notify
its handler.

A handler is reported with one line, after it has run. If the run
stops before that, the handler stays pending and runs on the next
winch apply. See winch doc handlers. If the handler is no longer in
the project, apply prints:

  web1.shop.com: pending handler reload removed

In a stage with a health check, a line is printed when the check
passes. See winch doc stages.

  web1.shop.com: web: health check passed

The login test

A change to sshd, sudo, PAM, or the keys of the login user can lock
you out of a host. After every run that changes a host, winch tests
that you can still log in. If the login fails, the files that a login
needs are restored.

Before the first change on a host, winch copies the access files, the
files that a login needs:

  /etc/ssh and /etc/default/ssh
  the unit files and drop-ins of ssh.service and ssh.socket in
    /etc/systemd/system
  ~/.ssh of the login user
  the owner and mode of the home directory of the login user
  /etc/sudoers and /etc/sudoers.d
  /etc/pam.d, /var/lib/pam, and /etc/security
  /etc/nologin, /etc/hosts.allow, and /etc/hosts.deny

When the steps of the host are done, winch reloads sshd if one of
its files changed. Then winch logs in over a new SSH connection and
runs a command as root, so the test covers the login and sudo:

  web1.shop.com: login test passed

If the login fails, winch restores the access files, reloads sshd,
and logs in once more. The host fails, and the error of the failed
login is printed:

  web1.shop.com: put the access files back
  web1.shop.com: login test: admin@web1.shop.com: Permission denied (publickey).

A config that sshd rejects is not loaded. The access files are
restored in the same way, and the host fails with the message of
sshd -t.

Only the access files are restored. The other changes of the run
stay on the host.

The login test also runs on a host where a step failed, and after
Ctrl-C. If winch is killed or loses the connection to the host, a
timer on the host restores the access files and reloads sshd. It
does so immediately when the SSH session ends, and after 90 seconds
when the session hangs. A run that starts while the timer is working
waits until it is done.

A run that changes nothing on a host copies no files and does not
test the login.

If the host reboots during a run, or the timer process is killed,
the copy of the access files stays on the host and the login test of
that run is pending. winch plan shows it and changes nothing:

  web1.shop.com
    ! login test
        an earlier run did not finish

If winch can still connect, the next winch apply runs that login
test before the first step. If the login works, the files on the
host stay as they are. If it fails, the access files are restored,
no stage starts, and the other hosts fail with:

  web2.shop.com: not started: web1.shop.com failed in the login test

Ctrl-C before the test starts leaves it pending.

The login test does not cover every case. You can still lose access
when:

  - a firewall rule or a network setting blocks SSH
  - a cmd step breaks the login in a way that the access files do
    not cover, such as stopping sshd or changing the shell of the
    login user
  - the host reboots during the run
  - someone changed sshd's config outside winch, and sshd has not
    loaded it yet. winch loads it with the next change to sshd's
    files.

If the login still fails, the cause is not in the access files.
Check the firewall and the network, and use a session that is still
open or the console of your provider:

  web1.shop.com: the login still fails after winch put the access files back: ssh: connect to host web1.shop.com port 22: Connection timed out

Changing the SSH port

The login test uses the port of your SSH config. If sshd no longer
listens on that port, the access files are restored, and the host
fails with:

  web1.shop.com: sshd no longer listens on port 22, which your SSH config uses.
    List both ports in sshd's config for one run, then change the port in your SSH config.

To move sshd from port 22 to port 2222:

  1. List both ports in a step, and run winch apply:

       steps:
         - file:
             path: /etc/ssh/sshd_config.d/port.conf
             content: |
               Port 22
               Port 2222

  2. Set the new port for the host in your SSH config:

       Host web1.shop.com
         Port 2222

  3. Remove "Port 22" from the step, and run winch apply again.

If a firewall protects the host, open port 2222 first.

Failures

When a step fails, winch stops executing steps on that host and
continues on the other hosts. The error is printed immediately. For a
command, the output of the command follows, limited to its last
64 KiB:

  web1.shop.com: nginx: cmd nginx -t: exit status 1: nginx: [emerg] unknown directive "worker_conections"
    nginx: configuration file /etc/nginx/nginx.conf test failed
  db1.shop.com: unreachable: ssh: connect to host db1.shop.com port 22: Connection timed out

At the end of the run, the hosts that did not finish are listed, and
winch exits with code 1:

  web1.shop.com: failed after 2 changes
  web2.shop.com: failed, no changes
  db1.shop.com: unreachable
  app1.shop.com: not started
  app2.shop.com: interrupted after 3 changes

"not started" means that the remaining steps of the host were not
started, because another host failed first. See winch doc stages.

winch does not roll back the changes made before a failure. After you
fix the problem, run winch apply again: steps that are already in the
desired state are skipped, and pending handlers run.

Interrupts

If apply is interrupted with Ctrl-C, the commands that are running on
the hosts are stopped, and hosts that are waiting for their turn or
for the next stage are not started. Each of these hosts is listed as
interrupted. SIGTERM and SIGHUP are handled the same way as Ctrl-C,
so a cancelled CI job ends the same way. The login test still runs
on each host that the run changed. If apply is interrupted
while the plan is being made, winch prints "interrupted, nothing
changed".

A second Ctrl-C ends winch immediately, and it exits with code 1. On
each host whose login test has not ended, the timer restores the
access files and reloads sshd. These hosts are listed:

  interrupted again: the timer puts the access files back on web1.shop.com

Run winch apply again when you are ready.
`
