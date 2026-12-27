package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/davidklassen/winch/internal/project"
	"github.com/davidklassen/winch/internal/value"
)

type flag struct {
	name   string
	arg    string
	text   string
	more   string // what winch doc flags adds to text
	cmds   []string
	repeat bool
}

var flags = []flag{
	{name: "--hosts", arg: "<names>", text: "only these hosts, by group or host name, such as web,db1",
		cmds: []string{"plan", "apply"}},
	{name: "--stages", arg: "<names>", text: "only these stages, by name, such as web,db",
		more: "The stages run in the order of the project. winch leaves the other\nstages out of the plan and changes nothing in them.",
		cmds: []string{"plan", "apply"}},
	{name: "--set", arg: "vars.<name>=<value>", text: "set a variable for this run",
		more: "The value is read as YAML: --set vars.port=8080 is a number. For\ntext that looks like a number, put the argument in single quotes:\n--set 'vars.version=\"8.0\"'. A value given with --set is not a\nsecret, and winch shows it in output.",
		cmds: []string{"plan", "apply", "validate"}, repeat: true},
	{name: "--user", arg: "<name>", text: "log in as this user on all hosts",
		more: "for a new host that has only root: --user root",
		cmds: []string{"plan", "apply", "exec"}},
	{name: "--yes", text: "apply without asking",
		cmds: []string{"apply"}},
	{name: "--exit-code", text: "exit with 2 when there is something to change",
		cmds: []string{"plan"}},
	{name: "--timeout", arg: "<duration>", text: "stop the command after this time, such as 90s or 1h30m (default 10m)",
		cmds: []string{"exec"}},
}

func findFlag(name string) (flag, bool) {
	i := slices.IndexFunc(flags, func(f flag) bool { return f.name == name })
	if i < 0 {
		return flag{}, false
	}
	return flags[i], true
}

type setting struct {
	name  string
	value string
}

// parseFlags parses the flags in args and returns the positional arguments.
func parseFlags(cmd command, args []string) (options, []string, error) {
	o := options{timeout: 10 * time.Minute}
	var pos []string
	var seen []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || a == "--" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		name, v, hasValue := strings.Cut(a, "=")
		f, ok := findFlag(name)
		if !ok {
			var names []string
			for _, f := range flags {
				if slices.Contains(f.cmds, cmd.name) {
					names = append(names, f.name)
				}
			}
			if s := value.Suggest(name, names); s != "" {
				return o, nil, fmt.Errorf("unknown flag %s; did you mean %s?", name, s)
			}
			if len(names) == 0 {
				return o, nil, fmt.Errorf("unknown flag %s; %s takes no flags", name, cmd.name)
			}
			return o, nil, fmt.Errorf("unknown flag %s; run winch %s --help to see the flags", name, cmd.name)
		}
		if !slices.Contains(f.cmds, cmd.name) {
			return o, nil, fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
		}
		if slices.Contains(seen, name) && !f.repeat {
			return o, nil, fmt.Errorf("%s is given twice", name)
		}
		seen = append(seen, name)

		switch {
		case f.arg == "" && hasValue:
			return o, nil, fmt.Errorf("%s takes no value", name)
		case f.arg != "" && !hasValue:
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "--") {
				return o, nil, fmt.Errorf("%s needs a value", name)
			}
			i++
			v = args[i]
		}
		if f.arg != "" && v == "" {
			return o, nil, fmt.Errorf("%s needs a value", name)
		}
		var err error
		switch name {
		case "--hosts":
			o.hosts, err = project.Names(v)
		case "--stages":
			o.stages, err = project.Names(v)
		case "--set":
			var s setting
			s, err = parseSetting(v)
			o.set = append(o.set, s)
		case "--user":
			o.user = v
		case "--yes":
			o.yes = true
		case "--exit-code":
			o.exitCode = true
		case "--timeout":
			o.timeout, err = parseTimeout(v)
		}
		if err != nil {
			return o, nil, fmt.Errorf("%s %w", name, err)
		}
	}
	return o, pos, nil
}

func parseSetting(v string) (setting, error) {
	name, value, ok := strings.Cut(v, "=")
	name, isVar := strings.CutPrefix(name, "vars.")
	if !ok || !isVar || name == "" {
		return setting{}, fmt.Errorf("must be vars.<name>=<value>, not %s", v)
	}
	if err := project.CheckName(name); err != nil {
		return setting{}, fmt.Errorf("%s: %w", v, err)
	}
	return setting{name: name, value: value}, nil
}

func parseTimeout(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("must be a duration, such as 90s or 10m, not %s", v)
	}
	if d <= 0 {
		return 0, fmt.Errorf("must be more than 0, not %s", v)
	}
	return d, nil
}
