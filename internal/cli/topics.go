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
  stages       steps in stages; a project has steps or stages, not both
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

Stages

Each stage finishes on all its hosts before the next one starts. With
parallelism and a healthcheck, a stage updates a few hosts at a time and
checks each one before it goes on:

  stages:
    - steps: !include base.yaml
    - name: web
      steps: !include web.yaml
      parallelism: 1
      healthcheck: {command: curl -sf http://localhost/, stable: 10s}

  name          optional; messages show it, and --stages selects
                stages by it
  steps         required
  parallelism   how many hosts change at a time. Default: all.
  healthcheck   a command that must pass on a host after the stage
                changed it:
                  command   required; can be !tpl
                  stable    how long it must keep passing. Default: 0s.
                  timeout   how long to wait for it. Default: 60s.

winch runs the health check once a second until it passes, and then for
the time in stable. When it has not passed after timeout, the host
fails. A failed host stops the hosts of the stage that have not started,
and the next stage does not start.

Names of stages must be unique and cannot contain commas or spaces.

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

A host that does not answer for 45 seconds is unreachable. winch does
not use a shared connection (ControlMaster), the forwardings, or the
RemoteCommand of your SSH config.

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

One plan or apply runs on a host at a time. A second one fails on that
host: its error names the first run, and the command that ends that run
if it is gone. exec works at any time.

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
on_change. Its when and vars see the values where the step is written,
not the defaults of the recipe.
`

const docHandlers = `handlers

  steps:
    - file: {path: /etc/nginx/sites-available/app, template: app.conf}
      on_change: reload
  handlers:
    reload:
      - service: {name: nginx, reloaded: true}

A handler is a name and a list of steps. on_change names a handler of
the step's recipe, or of the project.

A handler runs once, when at least one step that names it changed
something. A handler of a recipe runs at the end of that use of the
recipe. A handler of the project runs at the end of the stage, which is
the end of the run when the project has no stages. Handlers run in the
order they are written.

When a run stops before a handler runs, winch keeps it on the host and
runs it at the start of its stage in the next run. The plan shows it.

A recipe step has no on_change. Put on_change on the steps inside the
recipe.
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
      - service: {name: nginx, reloaded: true}

A step uses it with recipe:

  steps:
    - recipe: !include recipes/site.yaml
      vars: {site: shop.com}
    - recipe: !include recipes/site.yaml
      vars: {site: blog.shop.com, port: 8080}

Unlike an Ansible role, a recipe runs each time you use it, even twice
on one host. Each use runs its own handlers.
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

These are all the facts. Each fact has the type of its example.
os.version is text: compare it with "13", not 13.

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

winch prints a secret as (secret). This also applies to a value made
from a secret, such as a template that includes it, and to the result
of an if that tests a secret. winch prints a value of --set as plain
text.

winch exec on one host writes exact output into a pipe or a file, and
does not hide secrets in it.

When an expression that reads a secret fails, winch shows only the
file, line, and column:

  winch.yaml:5:12: the expression reads a secret, so its error is not shown
`
