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
	more   string // the lines of --help under text
	cmds   []string
	repeat bool
}

var flags = []flag{
	{name: "--hosts", arg: "<names>", text: "Limit the run to these hosts or groups, such as web,db1",
		cmds: []string{"plan", "apply"}},
	{name: "--stages", arg: "<names>", text: "Limit the run to these stages, such as web,db",
		more: "Stages are selected by name and run in the order they are listed\nunder the stages key. Stages that are not selected are skipped.",
		cmds: []string{"plan", "apply"}},
	{name: "--set", arg: "vars.<name>=<value>", text: "Set a variable for this run",
		more: "The value is parsed as YAML, so --set vars.port=8080 sets a\nnumber. To pass a string that looks like a number, quote it, and\nsingle-quote the argument so that the shell keeps the quotes:\n--set 'vars.version=\"8.0\"'. A value set with --set is not a\nsecret and is not masked in output.",
		cmds: []string{"plan", "apply", "validate"}, repeat: true},
	{name: "--user", arg: "<name>", text: "Log in as this user on all hosts",
		more: "Overrides the user of a host in winch.yaml and in the SSH config.\nFor a new host that only has a root login: --user root",
		cmds: []string{"plan", "apply", "exec"}},
	{name: "--yes", text: "Apply without prompting for confirmation",
		cmds: []string{"apply"}},
	{name: "--exit-code", text: "Exit with code 2 instead of 0 if the plan has changes",
		more: "A failure takes precedence: winch plan exits with code 1 if a host\nfailed.",
		cmds: []string{"plan"}},
	{name: "--timeout", arg: "<duration>", text: "Time limit for the command, such as 90s or 1h30m (default 10m)",
		more: "A command that is still running after this time is killed.",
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
				return o, nil, fmt.Errorf("unknown flag %s. Did you mean %s?", name, s)
			}
			if len(names) == 0 {
				return o, nil, fmt.Errorf("unknown flag %s. winch %s takes no flags.", name, cmd.name)
			}
			return o, nil, fmt.Errorf("unknown flag %s. Run winch %s --help for usage.", name, cmd.name)
		}
		if !slices.Contains(f.cmds, cmd.name) {
			return o, nil, fmt.Errorf("%s is only for %s", name, value.And(f.cmds))
		}
		if slices.Contains(seen, name) && !f.repeat {
			return o, nil, fmt.Errorf("%s cannot be repeated", name)
		}
		seen = append(seen, name)

		switch {
		case f.arg == "" && hasValue:
			return o, nil, fmt.Errorf("%s takes no value", name)
		case f.arg != "" && !hasValue:
			if i+1 == len(args) || strings.HasPrefix(args[i+1], "--") {
				return o, nil, fmt.Errorf("%s requires a value", name)
			}
			i++
			v = args[i]
		}
		if f.arg != "" && v == "" {
			return o, nil, fmt.Errorf("%s requires a value", name)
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
		return setting{}, fmt.Errorf("must be vars.<name>=<value>, not %q", v)
	}
	if err := project.CheckName(name); err != nil {
		return setting{}, fmt.Errorf("%s: %w", v, err)
	}
	return setting{name: name, value: value}, nil
}

func parseTimeout(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil {
		return 0, fmt.Errorf("must be a duration, such as 90s or 10m, not %q", v)
	}
	if d <= 0 {
		return 0, fmt.Errorf("must be greater than 0, not %q", v)
	}
	return d, nil
}
