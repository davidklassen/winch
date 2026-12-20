package cli

const docProject = `project

The project is winch.yaml in the folder where you run winch:

  name: shop
  hosts:
    web1.shop.com: {groups: [web]}
  vars: {domain: shop.com}
  steps: !include steps.yaml
  handlers: !include handlers.yaml
  recipients: [age1...]
  ssh_config: ssh/config

name is required. It has letters, digits, ".", "_", and "-", and does
not start with ".". Two projects that change the same host need
different names.

!include <path> puts the content of another YAML file in place of a
value. A relative path is relative to the file that it is written in:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

A project has one set of hosts. For staging and production, make two
projects that include the same files. For example:

  staging/winch.yaml
  prod/winch.yaml
  steps.yaml           included by both

Stages

A project has steps or stages, not both. A stage finishes on all its
hosts before the next one starts:

  stages:
    - steps: !include base.yaml
    - name: web
      steps: !include web.yaml
      parallelism: 1
      healthcheck: {command: curl -sf http://localhost/, stable: 10s}

  name          shown in messages; --stages selects stages by it
  steps         required
  parallelism   how many hosts change at a time; without it, all hosts
  healthcheck   a command that must pass on a host after the stage
                changed it:
                  command   required; can be !tpl
                  stable    how long it must keep passing; default 0s
                  timeout   how long to wait for it; default 60s

Stage names are unique and have no commas or spaces.

YAML

Project files are YAML 1.2, so yes, no, on, and off are text, not
booleans. Unknown keys, duplicate keys, and merge keys (<<) are errors.
A duration is written as 90s, 10m, or 1h30m.

winch validate shows every error in the project. It needs no SSH and
no age key.
`

const docHosts = `hosts

  hosts:
    web1.shop.com: {groups: [web]}
    db1.shop.com:  {groups: [db], vars: {pg_memory: 8G}}
    mail.shop.com: {groups: [mail, web], address: 192.0.2.10, user: admin}

  groups:
    web: {vars: {worker_count: 8}}

A host can have:
  address   where to connect; default: the name of the host
  user      the login user; default: from the SSH config
  groups    the groups it is in
  vars      its values (winch doc values)

The other SSH settings, such as the port and the key, come from the SSH
config for the name of the host.

A host is in a group when its groups list names it. The top-level
groups gives a group its values.

Host and group names are unique, and have no commas or spaces.

--hosts and the hosts of a step take host and group names, such as
web,db1, and select every host that a name matches.
`

const docRecipes = `recipes

A recipe is steps with their handlers and the defaults of their values:

  # recipes/nginx.yaml
  vars:
    nginx_port: 80
  steps:
    - pkg: {name: nginx}
    - file: {path: /etc/nginx/nginx.conf, template: nginx.conf}
      on_change: reload
  handlers:
    reload:
      - service: {name: nginx, reloaded: true}

A step uses it:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

A recipe can be used more than once, even on one host: for example,
nginx for two sites with different vars. Each use runs its own
handlers.
`

const docSteps = `steps

A step has one module or one recipe, and can have:

  name        shown in the plan; default: the module and its main value
  hosts       the hosts it runs on, such as web,db1; default: all
  when        an !expr; the step runs only when it gives true
  loop        a list, or an !expr that gives one; the step runs once for
              each element, which expressions read as item
  on_change   the handler to run when the step changes something
              (winch doc handlers)
  vars        values for this use of a recipe

  - file: {path: /etc/motd, content: !tpl 'hello {{ item }}'}
    when: !expr host.facts.os.id == "debian"
    loop: [a, b]

when is checked before loop, so it cannot read item. With loop, the
handler runs once, even when several elements changed something.

A recipe step can have name, hosts, when, and vars. Its when and vars
read the values of the file that the step is written in, not those of
the recipe.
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

A name has lowercase letters, digits, and _, and does not start with a
digit. Nothing is declared: set a value and read it as vars.<name>.

The defaults of a recipe are seen only by its own steps and handlers, so
two recipes can use the same name.

A value can be an !expr or a !tpl that reads other values:

  vars:
    domain: shop.com
    url: !tpl https://{{ vars.domain }}/

vars[item] and keys(vars) are errors. Inside a value, any key works,
such as vars.users[item].

winch validate reports a value that a host needs and does not have, and
a value that nothing reads:

  recipes/nginx.yaml:12:9: vars.nginx_port has no value on web1.shop.com; set it in vars, or limit the step with hosts
  winch.yaml:8:5: nothing reads vars.ngnix_port; did you mean nginx_port?

When winch cannot know which values a read names, as in
template: !tpl "sites/{{ item }}.conf" or host.vars[name], it reports
none of them as unread.
`

const docExpressions = `expressions

!expr <expression> gives a value of any type. !tpl <template> gives
text. Without a tag, {{ }} is plain text.

  when: !expr host.facts.os.version == "13"
  path: !tpl /etc/nginx/sites-available/{{ vars.nginx_site }}
  peers: !expr 'filter(hosts, "web" in .groups && .name != host.name)'

Expressions are written in expr (https://expr-lang.org). Templates, in
!tpl and in template files, are expr-template: text with
{{ expression }}, {{ if }}, {{ else }}, {{ for x in list }}, and
{{ end }}.

Expressions read:
  vars    the values for this host and this use of a recipe
  host    the current host: name, address, groups, vars, facts
  hosts   every host of the project, in order, each like host
  item    the current element of a loop

host.vars are the values of the host outside any recipe.

A missing map key reads as nil. A template prints nil as <nil>, a list
as [a 2], and a map as map[a:x b:1]. keys, values, and toPairs give the
entries of a map sorted by key.

An error in an expression fails that host. The other hosts go on.

winch adds these functions:
  quote(s)        s quoted for sh
  pgquote(s)      s as a PostgreSQL string: E'...'
  mysqlquote(s)   s as a MySQL or MariaDB string: '...'; wrong when the
                  SQL mode has NO_BACKSLASH_ESCAPES
  json(v)         v as JSON, with <, >, and & not escaped

now() and $env are not available.
`

const docFacts = `facts

Expressions read the facts of a host as host.facts.<name>:

  os.id, os.version, os.codename   "debian", "13", "trixie"
  os.arch                          "amd64"
  reboot_required                  false
  ssh.ed25519, ssh.ecdsa, ssh.rsa  the host's public key, or ""
  net.ipv4, net.ipv6               the address of the default route, or ""

These are all the facts. Each has the type of its example, so
host.facts.os.version == 13 is an error: the version is text.

winch reads the facts of each host once, when the run starts. When an
expression reads the facts of hosts, winch reads the facts of every
host of the project, even hosts outside --hosts.
`

const docHandlers = `handlers

  steps:
    - file: {path: /etc/nginx/sites-available/app, template: app.conf}
      on_change: reload
  handlers:
    reload:
      - service: {name: nginx, reloaded: true}

A handler is a name and a list of steps. on_change names a handler of
the step's recipe, or of the project. The handler runs when the step
changed something: once, at the end of the recipe, or for a handler of
the project, at the end of the stage. Handlers run in the order they
are written.

A recipe step has no on_change.
`

const docSecrets = `secrets

A secret is a value encrypted with age (https://age-encryption.org) for
each public key in recipients:

  recipients: [age1...]
  vars:
    db_password: !secret YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IFgyNTUxOSB...

winch decrypts secrets with the age key in ~/.config/winch/age.key, or
in the file that WINCH_AGE_KEY names. winch secret init makes the key.
A key of an age plugin, such as age-plugin-yubikey, works too.

plan, apply, and exec need the key when the project has secrets.
validate does not.

winch reads all secrets at the start of a run. A YubiKey asks for a
touch for each secret, unless its key was made with:

  age-plugin-yubikey --generate --touch-policy cached

winch prints each secret part of a value as (secret). A value computed
from a secret is secret, and so is the result of an if whose test reads
a secret. A value of --set is never secret.

An error of an expression that reads a secret shows only its place:

  winch.yaml:5:12: the expression reads a secret, so its error is not shown
`
