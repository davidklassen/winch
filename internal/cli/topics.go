package cli

const docProject = `project

The project is winch.yaml in the folder where you run winch. For
example:

  name: shop
  hosts:
    web1.shop.com: {groups: [web]}
  vars: {domain: shop.com}
  steps: !include steps.yaml
  handlers: !include handlers.yaml

Its keys:

  name         required
  hosts        the hosts and their groups (winch doc hosts)
  groups       the values of groups (winch doc hosts)
  vars         values for every host (winch doc values)
  steps        what to do on the hosts (winch doc steps)
  stages       steps in groups that run one after the other, in place
               of steps (winch doc stages)
  handlers     steps that run after a change (winch doc handlers)
  recipients   the age public keys of the secrets (winch doc secrets)
  ssh_config   an SSH config file that ssh reads instead of
               ~/.ssh/config; it can Include ~/.ssh/config

name can only contain letters, digits, ".", "_", and "-", and cannot
start with ".". Two projects that change the same host need different
names.

!include <path> puts the content of another YAML file in place of a
value. It works for any value:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

A relative path, in !include or anywhere else in a project file, is
relative to the file that it is written in.

YAML

Project files are YAML 1.2, so yes, no, on, and off are text, not
booleans. Unknown keys, duplicate keys, and merge keys (<<) are errors.
A duration is written as 90s, 10m, or 1h30m.

Tip: staging and production

A project has one set of hosts. To manage staging and production, make
a project for each, and include the files they share:

  staging/winch.yaml   steps: !include ../steps.yaml
  prod/winch.yaml      steps: !include ../steps.yaml
`

const docStages = `stages

Without stages, each host runs all its steps and does not wait for the
other hosts. Use stages when some hosts must be done before others
start, such as the database before the web servers. Every host
finishes a stage before any host starts the next one.

  stages:
    - steps: !include base.yaml
    - name: web
      steps: !include web.yaml
      parallelism: 1

A project has steps or stages, not both. The keys of a stage:

  name          optional; the plan and the messages show it, and
                --stages selects stages by it. A stage without a name
                shows as its number.
  steps         required
  parallelism   how many hosts winch changes at one time. Default:
                all. winch takes the hosts in the order of hosts, and
                starts the next one when one is done. With 1, winch
                updates one web server at a time and stops at the
                first one that fails.

Names of stages must be unique. A name cannot be a number. A name
cannot contain a comma, white space, a control character, or a Unicode
format character.

The plan shows the steps of each host by stage:

  web1.shop.com
    1
      + file /etc/motd
    web
      nginx
        ~ file /etc/nginx/nginx.conf

winch plan --stages web plans only the stage web, and winch apply
--stages web applies only it. The stages run in the order of the
project, whatever the order of the names.

When a host fails

The other hosts that work on the stage finish the stage. In a stage
with parallelism, no new host starts. Then the run stops: no later
stage starts. Each host that has a planned change left fails with:

  app1.shop.com: not started: web1.shop.com failed in stage web

winch apply does not undo the stages that are done. Fix the problem and
run it again.
`

const docHosts = `hosts

  hosts:
    web1.shop.com: {groups: [web]}
    db1.shop.com:  {groups: [db], vars: {pg_memory: 8G}}
    mail.shop.com: {groups: [mail, web], address: 192.0.2.10, user: admin}

  groups:
    web: {vars: {worker_count: 8}}

A host can have:

  address   where to connect. Default: the name of the host.
  user      the login user. Default: from the SSH config.
  groups    the groups it is in
  vars      values for this host only (winch doc values)

winch uses your ssh and your SSH config: ~/.ssh/config, or the file in
ssh_config. It looks up the name of the host there, so the port, the
key, and the other settings go in the SSH config. --user sets the login
user for all hosts of one run.

ssh asks no questions during a run. Before the first run:

  - accept the key of each host: run ssh <host> once
  - add a key that has a passphrase to the agent: run ssh-add

winch gives up on a host that does not answer within 45 seconds. winch
does not use a shared connection (ControlMaster), the forwardings, or
the RemoteCommand of your SSH config.

A host needs:

  - Linux on amd64 or arm64
  - sh, coreutils, and gzip
  - sudo without a password, when the login user is not root
  - a login that runs commands: no command= in authorized_keys, and no
    nologin shell

winch does its work on a host as root, through a helper that it sends
there. It keeps the helper and its state in /var/lib/winch, which only
root can read. To remove winch from a host, delete /var/lib/winch;
pending handlers and health checks are lost.

Only one plan or apply can run on a host at a time. A second one fails
on that host and says who runs the first. exec works at any time.

You put a host in a group in its groups list. The top-level groups key
only sets the values of a group.

A name can be used once, by one host or one group. It cannot contain
commas or spaces.

--hosts and the hosts field of a step take a list of host and group
names, such as web,db1. A group name selects every host in the group.
`

const docSteps = `steps

A step has one module or one recipe. It can also have:

  name        shown in the plan. Default: the module and its main
              field, such as file /etc/motd.
  hosts       the hosts it runs on, such as web,db1. Default: all.
  when        an !expr that returns a bool; the step runs only when it
              is true
  loop        a list, or an !expr that returns one; the step runs once
              for each element, and reads it as item
  on_change   the handler to run when the step changes something
              (winch doc handlers)
  vars        values for this use of a recipe

For example, on hosts in the group admin, add two users:

  - user: {name: !expr item, groups: [sudo]}
    when: !expr '"admin" in host.groups'
    loop: [alice, bob]

when is checked once, before loop, so it cannot read item. This differs
from Ansible. To skip some elements, filter the list:

  loop: !expr 'filter(vars.users, .active)'

With loop, the handler runs once, even when several elements changed
something.

A recipe step can have name, hosts, when, and vars, but not loop or
on_change. Its when and vars cannot read the defaults of the recipe.
`

const docHandlers = `handlers

Use a handler for work that must follow a change, such as a reload
after a new config. A handler runs once at the end, however many steps
changed.

  steps:
    - file: {path: /etc/nginx/sites-available/app, template: app.conf}
      on_change: reload
  handlers:
    reload:
      - cmd: {command: systemctl reload nginx}

on_change names a handler. winch looks for it in the step's recipe
first, then in the project. A cmd step without creates or unless runs
on every apply, and so does its handler.

A recipe's handler runs when the recipe is done. A project's handler
runs at the end of the stage, even when a step inside a recipe
triggered it. Without stages, that is the end of the run.

Handlers run in the order they are written, whichever step changed
first. When one must come before another, such as daemon-reload before
restart, write it first.

A handler step cannot use a recipe or have on_change. To do two things
in a row, put both steps in one handler.

A recipe step has no on_change. Put on_change on the steps inside the
recipe.

The plan shows a handler that will run, with its steps. apply prints
one line when the handler has run:

  web1.shop.com: nginx: ! handler reload

When a run stops

When a run stops after a step changed something and before its handler
ran, winch remembers the handler on the host. The next apply runs it,
and the plan shows it even when nothing else changes.

The handler runs as the project has it at that time, so you can fix a
handler that failed. It runs after the steps, so a step that repairs
the host comes first.

With --stages, a pending handler runs only when its stage is in the
run. For a stage that the run leaves out, the plan shows a note, which
is not a change:

  handler reload waits for stage web, which this run leaves out

After a stop, a handler can run once more than needed. Write handlers
that are safe to run twice.

When the project no longer has the handler, its recipe, or its stage,
a pending handler cannot run. The plan says why, and apply removes the
handler from the host:

  ! handler reload will not run: it is no longer in the project
  ! handler reload will not run: stage web is no longer in the project
  ! handler reload will not run: recipe nginx no longer runs on this host

To run the work anyway, run its command with winch exec.
`

const docRecipes = `recipes

A recipe is a set of steps that you can use many times. It is a map
with steps, and optional handlers and vars. Its vars are defaults. A
recipe is usually a file of its own. For example, an nginx site:

  # recipes/site.yaml
  vars:
    port: 80
  steps:
    - file: {path: !tpl '/etc/nginx/sites-enabled/{{ vars.site }}', template: site.conf}
      on_change: reload
  handlers:
    reload:
      - cmd: {command: systemctl reload nginx}

A step uses it with recipe:

  steps:
    - recipe: !include recipes/site.yaml
      vars: {site: shop.com}
    - recipe: !include recipes/site.yaml
      vars: {site: blog.shop.com, port: 8080}

Unlike an Ansible role, a recipe runs each time you use it, even twice
on one host. Each use runs its own handlers, at the end of that use
(winch doc handlers).
`

const docValues = `values

A value can be set in six places. A later place wins:

  1. the vars of a recipe: its defaults
  2. the vars of the project
  3. the vars of a group; for a host in two groups, the group later in
     its groups list wins
  4. the vars of a host
  5. the vars of a recipe step, for that use of the recipe
  6. --set vars.<name>=<value>, read as YAML

A later value replaces the whole value: maps and lists do not merge.

vars can also be a list of maps, applied in order:

  vars:
    - !include ../common.yaml
    - {domain: staging.shop.com}

You do not declare values. Set one, and read it as vars.<name>. A name
can only contain lowercase letters, digits, and _, and cannot start
with a digit.

Only the steps and handlers of a recipe see its defaults.

A value can be an !expr or a !tpl that reads other values:

  vars:
    domain: shop.com
    url: !tpl https://{{ vars.domain }}/

Write the name after vars in full: vars.users works, and vars[item] and
keys(vars) are errors. Keys inside a value can be computed:
vars.users[item].

winch validate reports a value that a host needs and does not have, and
a value that nothing reads:

  recipes/nginx.yaml:12:9: vars.nginx_port has no value on web1.shop.com; set it in vars, or limit the step with hosts
  winch.yaml:8:5: nothing reads vars.ngnix_port; did you mean nginx_port?

When a template path or a key of host.vars is computed, as in
template: !tpl "sites/{{ item }}.conf", winch cannot tell which values
it reads, and does not report those values as unread.
`

const docExpressions = `expressions

!expr <expression> returns a value of any type. !tpl <template> returns
text. Without a tag, {{ }} is plain text.

  when: !expr host.facts.os.version == "13"
  path: !tpl /etc/nginx/sites-available/{{ vars.nginx_site }}
  peers: !expr 'filter(hosts, "web" in .groups && .name != host.name)'

Expressions are written in expr (https://expr-lang.org). Templates, in
!tpl and in template files, are text with {{ }} blocks, as in
expr-template. They are not Jinja2. {{ expression }} prints a value.
{{ if x }}, {{ else }}, {{ for x in list }}, and {{ end }} control the
text.

Expressions read:

  vars    the values for this host and this use of a recipe
  host    the current host: name, address, groups, vars, facts
  hosts   every host of the project, in order, each like host
  item    the current element of a loop

host.vars has the values of the project, the groups, the host, and
--set, without the values of any recipe.

A missing map key reads as nil. A template prints nil as <nil>, a list
as [a 2], and a map as map[a:x b:1]. keys, values, and toPairs return
the entries of a map sorted by key.

An error in an expression fails that host. The other hosts go on.

winch adds these functions:

  quote(s)        s quoted for sh
  pgquote(s)      s as a PostgreSQL string: E'...'
  mysqlquote(s)   s as a MySQL or MariaDB string: '...'. It is wrong
                  when the SQL mode has NO_BACKSLASH_ESCAPES.
  json(v)         v as JSON; it does not escape <, >, and &

now() and $env are not available.
`

const docFacts = `facts

Expressions read the facts of a host as host.facts.<name>:

  os.id, os.version, os.codename   "debian", "13", "trixie"
                                   or "ubuntu", "24.04", "noble"
  os.arch                          "amd64"
  reboot_required                  false
  ssh.ed25519, ssh.ecdsa, ssh.rsa  the host's public key, or ""
  net.ipv4, net.ipv6               the address of the default route, or ""

There are no other facts. os.version is text: compare it with "13",
not 13.

winch reads the facts of each host once, when the run starts. When an
expression reads the facts of other hosts, winch connects to every host
of the project, even with --hosts, so every host must be reachable.
`

const docSecrets = `secrets

To add a secret:

  winch secret init                       make your key and add it to recipients
  winch secret encrypt vars.db_password   type the value; winch writes it
  winch plan                              the plan shows it as (secret)

A secret is a value encrypted with age (https://age-encryption.org) for
each public key in recipients:

  recipients: [age1...]
  vars:
    db_password: !secret YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IFgyNTUxOSB...

winch decrypts secrets with the age key in ~/.config/winch/age.key, or
in the file that WINCH_AGE_KEY names. A key of an age plugin, such as
age-plugin-yubikey, works too. Keep a copy of your key: without a key in
recipients, nobody can decrypt the secrets.

To give someone access, they run winch secret init. Then someone who
can already decrypt the secrets runs winch secret rekey.

plan, apply, and exec need the key when the project has secrets.
validate does not.

A YubiKey asks for a touch for each secret when a run starts. To touch
it once, make the key with:

  age-plugin-yubikey --generate --touch-policy cached

A value made from a secret is also a secret: a template that includes
one, or the result of an if that tests one. A value of --set is not a
secret.

winch exec on one host writes exact output into a pipe or a file, and
does not hide secrets in it.

When an expression that reads a secret fails, winch shows only the
file, line, and column:

  winch.yaml:5:12: the expression reads a secret, so its error is not shown

Secrets in output

winch prints (secret) in place of a value that comes from a secret:
in the plan, in the lines of apply, and in errors. It also looks for
the value of each secret in what a host sends back: the output of a
command, an error, and the old lines of a file. It looks for the
value itself, so it does not find a secret that a command prints in
another form, such as base64.

In a diff, a line looks the same before and after when only its
secret changed. winch marks the new line:

  ~ file /etc/app/env
      @@ -2 +2 @@
      -API_KEY=(secret)
      +API_KEY=(secret) (secret value changed)

To show such a diff, winch keeps a copy of each file that has
secrets, with the secrets taken out, in /var/lib/winch on the host.
When someone edited the file by hand, winch cannot tell whether a
changed line holds a secret, and shows:

  -(line hidden: may hold a secret)

winch cannot hide a secret that is no longer in the project. An old
password in a file that winch did not write shows in the diff.
`
const docPlan = `plan

winch plan shows what winch apply would change. It does not change
your hosts.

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

The plan lists the steps that would change something, by host and by
recipe. In a project with stages, the steps of a host are also listed
by stage (winch doc stages). Steps and hosts with nothing to change
are left out. A change to a file is shown as a diff.

Under a step, the plan also shows what apply will run or create for
it: the whole command of a cmd step with its user and dir, the
validate command of a file, and the directories and the owner, group,
and mode of a new file.

The mark in front of a step says what apply would do:

  +  create
  ~  change
  -  remove
  !  run a command or a handler
  ?  not known yet; see below

Handlers

When a step that will change has on_change, the plan shows its handler
at the place where it will run, with the steps of the handler under it:

  ~ file /etc/nginx/nginx.conf
      ...
  ! handler reload
      ! cmd systemctl reload nginx

A handler that an earlier run left pending shows the same way, even
when no step changes. Its host counts as a host to change. When such a
handler cannot run, the plan says why, first in the block of the host
(winch doc handlers):

  ! handler reload will not run: it is no longer in the project
  ! handler reload will not run: stage web is no longer in the project
  ! handler reload will not run: recipe nginx no longer runs on this host

A host with no other line in its plan counts as unchanged.

With --stages, the plan shows a note for a pending handler of a stage
that the run leaves out:

  handler reload waits for stage web, which this run leaves out

The note is not a change.

Commands

winch cannot tell what a command will change. This has two effects on
the plan.

A cmd step without creates or unless runs on every apply. The plan
shows it with "runs every time" and does not count it as a change, so
a host that has only such steps is unchanged.

A cmd step with creates or unless runs once, when it is needed, and
can change a file that a later step looks at. When such a command
will run, the plan cannot say what the later step will do, and shows
it with ? and "known after" the command. apply works it out when it
gets there. This affects file steps without content and cmd steps
with creates or unless.

A cmd step with unless also shows ? after any earlier step that has a
change, because winch cannot run the unless command against a change
that is not made yet.

A step without ? is compared with the host as it is now. After a
command that will run, the change that the plan shows for a later step,
and the handlers that it says will run, can be wrong. apply checks each
step again and runs the handlers of the steps that change.

Errors

When winch cannot work out a step, it goes on with the rest and prints
the errors after the plan, so one run shows you all of them:

  web2.shop.com: nginx: file /etc/nginx/nginx.conf: templates/nginx.conf:14:9: vars.worker_count has no value

  3 hosts: 1 to change, 1 unchanged, 1 failed

winch plan then exits with 1. winch apply does not start while a host
has an error.

It is an error when two steps on one host manage the same file.

In scripts

With --exit-code, winch plan exits with 2 when there is something to
change. A script can then tell no changes (0) from changes (2) and
from an error (1). The plan goes to stdout and errors go to stderr.

Progress and colors

While winch works, it shows on stderr what each host does: connecting,
sending the helper, or a step. When the step runs a command, the last
line of its output follows. At a terminal, each busy host has one
status line under the output:

  ⠼ db1.shop.com: postgres: file /etc/postgresql/17/main/pg_hba.conf (0:02)

In a pipe or a file, a host that is at one step for 30 seconds prints
a line, and again every 30 seconds:

  db1.shop.com: sending the helper: still running (30s)

At a terminal, the output has colors. NO_COLOR=1 turns them off, and
TERM=dumb turns off the colors and the status lines.

Ctrl-C while winch makes the plan stops it. winch prints "interrupted"
and no plan, and exits with 1.
`

const docApply = `apply

winch apply shows the plan, asks you to confirm it, and then changes
the hosts.

  $ winch apply
  web1.shop.com
    nginx
      + file /etc/nginx/conf.d/tune.conf
      ...

  Apply these changes? [y/N] y
  web1.shop.com: nginx: + file /etc/nginx/conf.d/tune.conf
  web1.shop.com: nginx: ! handler reload

  3 hosts: 1 changed, 2 unchanged

Answer y or yes to go on. Any other answer cancels: winch prints
"nothing changed" and exits with 0. When there is nothing to change,
winch does not ask.

A script or a CI job has no terminal to answer in. Pass --yes to apply
without the question:

  winch apply --yes

Without a terminal and without --yes, winch prints the plan and stops
with exit code 3.

When a host has an error in the plan, winch apply changes no host. It
prints the plan and the errors, and exits with 1. Its last line says
how many hosts failed:

  apply did not start: 2 hosts failed in the plan

Fix the host, or leave it out with --hosts.

While apply runs

winch works on all hosts at the same time. On each host it runs the
steps in order and prints a line for each change as it makes it. In a
project with stages, every host finishes a stage before any host
starts the next one, and each line names the stage (winch doc stages).

winch shows what each host does, as it does for the plan (winch doc
plan). For a step that runs a command, the last line that the command
printed follows:

  db1.shop.com: postgres: cmd make install: still running (60s): CC main.o

A host can change between the plan and your answer. So winch checks
each step again right before it runs it, and does what the host needs
at that moment. When a step needs no change any more, winch prints
"already in place", and does not run its handler.

A handler prints one line when it has run. When a run stops before a
handler ran, the next run runs it (winch doc handlers). For a pending
handler that cannot run, apply prints:

  web1.shop.com: pending handler reload removed

When a step fails

winch stops work on that host and goes on with the others. It prints
the error at once. For a command, the output of the command follows,
up to its last 64 KiB:

  web1.shop.com: nginx: cmd nginx -t: exit status 1: nginx: [emerg] unknown directive "worker_conections"
    nginx: configuration file /etc/nginx/nginx.conf test failed
  db1.shop.com: unreachable: ssh: connect to host db1.shop.com port 22: Connection timed out

At the end, winch lists the hosts that did not finish:

  web1.shop.com: failed after 2 changes
  web2.shop.com: failed, no changes
  db1.shop.com: unreachable
  app1.shop.com: not started
  app2.shop.com: interrupted after 3 changes

winch does not undo the changes it made before a failure. Fix the
problem and run winch apply again. It skips the steps that are done,
and runs the handlers that are pending.

Ctrl-C stops all hosts and the commands that are running on them. A
host that waits for its turn or for the next stage does not start. It
prints interrupted. SIGTERM and SIGHUP do the same, so a cancelled CI
job ends this way too. Ctrl-C before the question, while winch makes
the plan, prints "interrupted, nothing changed".
`
