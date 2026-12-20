package cli

const docProject = `project

A project is one file, winch.yaml, in the folder where you run winch.
winch reads winch.yaml and the files it points to, and nothing else.

  name: shop
  hosts:
    web1.shop.com: {groups: [web]}
  vars: {domain: shop.com}
  steps: !include site.yaml
  handlers: !include handlers.yaml
  recipients: [age1...]
  ssh_config: ssh/config

name is required. On each host, winch keeps the pending handlers and
health checks of the project under its name, so a new name starts
without them. A name has letters, digits, and the characters "." "_"
"-", and does not start with ".".

!include <path> stands for the content of a YAML file. It works for any
value, and it is the only way to make another file part of the project:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

A relative path in a project file, as in !include, ssh_config, or a
step, is relative to the file that it is written in. A file that a step
sends to a host, such as a template, is not YAML of the project:
!include and tags do not work in it.

Each environment, such as staging and production, is a project in its
own folder. The parts they share are files that both include:

  staging/winch.yaml     hosts and values of staging
  prod/winch.yaml        hosts and values of production
  site.yaml              the steps of both, included by each

stages order the work across hosts. The next stage starts when the
previous one has finished on all its hosts. A project has steps or
stages, not both. A project without stages is one stage.

  stages:
    - steps: !include base.yaml
    - name: web
      steps: !include web.yaml
      parallelism: 1
      healthcheck: {command: curl -sf http://localhost/, stable: 10s}

  name          text for messages; --stages selects stages by it
  steps         the steps of the stage, required
  parallelism   how many hosts work on the stage at a time, 1 or more
  healthcheck   command, required: a command that must pass on a host
                  after the stage changed it
                stable: how long it must keep passing (default 0s)
                timeout: how long to wait for it (default 60s)

A stage name has no comma, white space, or control characters, and two
stages cannot have the same name. command can be a !tpl. A stable that
is not shorter than timeout is an error.

All files are YAML 1.2. Only true and false are booleans: yes, no, on,
and off are text. An unknown key and a duplicate key are errors. Anchors
and aliases are allowed; merge keys (<<) are not. A key cannot have a
tag, such as !expr. A file has one YAML document. A duration is written
as Go writes it, such as 90s, 10m, or 1h30m. A negative duration is an
error, and so is a timeout of zero.

winch validate loads the project and shows every load error with its
file, line, and column. It needs no SSH and no age key.
`

const docHosts = `hosts

  hosts:
    web1.shop.com: {groups: [web]}
    db1.shop.com:  {groups: [db], vars: {pg_memory: 8G}}
    mail.shop.com: {groups: [mail, web], address: 192.0.2.10, user: admin}

  groups:
    web: {vars: {worker_count: 8}}

A host can have:
  address   where to connect (default: the name of the host)
  user      the login user (default: from the SSH config)
  groups    the groups it is in
  vars      its values (see winch doc values)

Every other SSH setting comes from the SSH config, matched by the name
of the host.

A group exists when a host names it. groups gives a group its values.
A group in groups that no host is in is an error.

A host and a group cannot have the same name. A host or group name has
no comma, white space, or control characters.

A step's hosts and the --hosts flag take a list of names, such as
web,db1. Spaces around a comma are allowed. Each name is a group or a
host. The result is every host that any name matches, in the order of
hosts. A name that matches nothing is
an error.

plan, apply, and exec on a project without hosts fail. validate passes.
`

const docRecipes = `recipes

A recipe is steps with their handlers and defaults, used as one step:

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

A step uses it with recipe and !include:

  steps:
    - recipe: !include recipes/nginx.yaml
      vars: {nginx_port: 8080}

A recipe has steps, and can have handlers and vars, its defaults. A
recipe can be used more than once, even on one host, such as nginx for
two sites with different vars. Each use runs its own handlers.
`

const docSteps = `steps

A step has one module or one recipe. It can have:

  name        text for the plan; without it, the plan shows the module
              and its main value
  hosts       the hosts it runs on, such as web,db1 (default: all)
  when        an !expr that gives true or false; when false, the step
              is skipped
  loop        a list, or an !expr that gives one; the step runs once per
              element, as item
  on_change   a handler (see winch doc handlers)
  vars        values for this use of a recipe; recipe steps only

  - file: {path: /etc/motd, content: !tpl 'hello {{ item }}'}
    when: !expr host.facts.os.id == "debian"
    loop: [a, b]

when runs before loop, so it cannot read item. The other fields of a
skipped step are not evaluated. A when that gives no boolean, or a loop
that gives no list, fails the host.

loop: [] runs nothing. With loop, on_change triggers once when any
element changed.

A recipe step can have name, hosts, when, and vars. Its when and its
vars are evaluated with the values of the recipe or project that the
step is in.

The paths of a module's files, such as template, are relative to the
file that the step is written in.
`

const docValues = `values

A value can be set in six places. The one closest to where it is used
wins:

  1. a recipe's default, in the vars of the recipe
  2. the project's vars
  3. a group's vars. For a host in two groups, the later group in its
     groups list wins.
  4. a host's vars
  5. the vars of a recipe step, for that use of the recipe
  6. --set vars.<name>=<value>, read as YAML

A value replaces the one before it. Maps and lists do not merge.

Any vars can be a list of maps. They apply in order, and the later one
wins:

  vars:
    - !include ../common.yaml
    - {domain: staging.shop.com}

A variable needs no declaration: reading it is enough. A recipe's
defaults apply only to its own steps and handlers. Two recipes can have
defaults of the same name.

A variable name has only lowercase letters, digits, and _, and does not
start with a digit.

A value can be an !expr or a !tpl. A default is evaluated in the use of
its recipe, so it can read the other values of that use. The vars of a
recipe step are evaluated with the values of the recipe or project that
the step is in. The other vars are evaluated for the host. A cycle
between values is an error.

A variable is read by its name only, as vars.<name>. vars[item] and
keys(vars) are errors. A map inside a variable can be read by any key:
vars.users[item].

Load errors:
  a read of a variable that has no value on a host:
    recipes/nginx.yaml:12:9: vars.nginx_port has no value on web1.shop.com; set it in vars, or limit the step with hosts
  The check also covers a step with when, because winch knows when only
  at plan.
  a value that nothing reads:
    winch.yaml:8:5: nothing reads vars.ngnix_port; did you mean nginx_port?
  a null value, such as port: with nothing after it:
    winch.yaml:6:3: vars.port has no value; give it one, or remove it
winch checks that each read has a value, and that each value is read,
only when the rest of the project loaded without errors.

A template path can be a !tpl:

  template: !tpl "sites/{{ item }}.conf"

Its file is known only at plan, so its reads are checked then. A !tpl
path, or host.vars with a computed key, can read any value. winch then
does not report the values that it may read as values that nothing
reads.
`

const docExpressions = `expressions

!expr <expression> gives a value of any type. !tpl <template> gives text.
Text without a tag is plain text.

  when: !expr host.facts.os.version == "13"
  path: !tpl /etc/nginx/sites-available/{{ vars.nginx_site }}
  peers: !expr 'filter(hosts, "web" in .groups && .name != host.name)'

The language is expr (https://expr-lang.org). Templates, in !tpl and in
template files, are expr-template: text with {{ expression }}, {{ if }},
{{ else }}, {{ for x in list }}, and {{ end }}.

They see:
  vars    the values for this host and this use of a recipe
  host    the current host: name, address, groups, vars, facts
  hosts   every host of the project, in order, each like host
  item    the current element of a loop

host.vars are the values of the host outside any recipe.

A name that expressions do not see is a load error:
  winch.yaml:4:17: unknown name var; did you mean vars?

A missing map key reads as nil. A template prints nil as <nil>, a list
as [a 2], and a map as map[a:x b:1]. The plan shows the result. An
error in an expression fails that host; other hosts go on.

keys gives the keys of a map, sorted. values and toPairs use the same
order.

winch adds these functions:
  quote(s)        s quoted for sh
  pgquote(s)      s as a string literal for PostgreSQL: E'...'
  mysqlquote(s)   s as a string literal for MySQL and MariaDB: '...'
  json(v)         v as JSON; it does not escape <, >, and &

pgquote and mysqlquote write ' as '' and \ as \\, so the server reads
the value back unchanged. mysqlquote does not hold for a server with
the SQL mode NO_BACKSLASH_ESCAPES.

expr's now() and $env are not available.
`

const docFacts = `facts

An expression reads the facts of a host as host.facts.<name>:

  os.id, os.version, os.codename   "debian", "13", "trixie"
  os.arch                          "amd64"
  reboot_required                  false
  ssh.ed25519, ssh.ecdsa, ssh.rsa  the host's public key, or ""
  net.ipv4, net.ipv6               the address of the default route, or ""

A read of another fact is a load error, and so is a read of a field of
host other than name, address, groups, vars, and facts. Each fact has the
type of its example, so host.facts.os.version == 13 is a load error.

winch reads each host's facts once, when the run starts. Every expression
sees the facts as they were then. A host whose facts cannot be read
fails.

When an expression reads .facts of hosts, winch reads the facts of every
host of the project, even hosts outside --hosts. When one of them
cannot be read, every host whose expressions read .facts of hosts
fails.
`

const docHandlers = `handlers

  steps:
    - file: {path: /etc/nginx/sites-available/app, template: app.conf}
      on_change: reload
  handlers:
    reload:
      - service: {name: nginx, reloaded: true}

A handler is a name and a list of steps. A step of a module can have
on_change: <handler>. The name is a handler of the step's own recipe, or
else of the project (handlers in winch.yaml). A name that is neither is
an error.

A handler runs once, at the end of the recipe whose step triggered it. A
handler of the project runs at the end of the stage. Handlers run in the
order they are declared.
`

const docSecrets = `secrets

A secret is a value encrypted with age (https://age-encryption.org) for
every public key in recipients in winch.yaml:

  recipients: [age1...]
  vars:
    db_password: !secret YWdlLWVuY3J5cHRpb24ub3JnL3YxCi0+IFgyNTUxOSB...

The age key is the file ~/.config/winch/age.key, or the file that
WINCH_AGE_KEY names. Any age key works, including a key of an age
plugin, such as age-plugin-yubikey.

winch reads all secrets of the project at the start of a run. A YubiKey
asks for a touch for each secret. A key made with
  age-plugin-yubikey --generate --touch-policy cached
asks once, since the YubiKey then needs no new touch for 15 seconds.

plan, apply, and exec need the age key when the project has secrets.
validate does not: it checks that each entry of recipients is an age
public key, and that each !secret is an age file.

A value computed from a secret is secret. So is a map key computed from
a secret, and the result of an if whose test reads a secret. Every
secret part of a value that winch prints shows as (secret). A value of
--set is never secret.

An error of an expression or a template that reads a secret shows no
text of the error, only its place:
  winch.yaml:5:12: the expression reads a secret, so its error is not shown

Without a key:
  the project has secrets, and there is no age key at ~/.config/winch/age.key;
  run winch secret init, or set WINCH_AGE_KEY to your key file
With a key that cannot read the secrets:
  your age key cannot read the secrets of this project; ask a member to run winch secret rekey
`
