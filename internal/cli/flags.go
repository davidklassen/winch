package cli

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

type flag struct {
	name   string
	arg    string
	text   string
	cmds   []string
	repeat bool
}

var flags = []flag{
	{name: "--hosts", arg: "<names>", text: "only these hosts, by group or host name, such as web,db1",
		cmds: []string{"plan", "apply"}},
	{name: "--stages", arg: "<names>", text: "only these stages, by name",
		cmds: []string{"plan", "apply"}},
	{name: "--set", arg: "vars.<name>=<value>", text: "a value for this run, read as YAML; it is never secret",
		cmds: []string{"plan", "apply", "exec", "validate"}, repeat: true},
	{name: "--user", arg: "<name>", text: "the login user for all hosts, such as root on a new host",
		cmds: []string{"plan", "apply", "exec"}},
	{name: "--yes", text: "apply without the question",
		cmds: []string{"apply"}},
	{name: "--exit-code", text: "exit 2 when the plan has a change; steps that run every time do not count",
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

// parseFlags checks the flags in args and returns the other arguments.
func parseFlags(cmd command, args []string) (options, []string, error) {
	var o options
	var pos []string
	var seen []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" || a == "--" || !strings.HasPrefix(a, "-") {
			pos = append(pos, a)
			continue
		}
		name, value, hasValue := strings.Cut(a, "=")
		f, ok := findFlag(name)
		if !ok {
			var names []string
			for _, f := range flags {
				if slices.Contains(f.cmds, cmd.name) {
					names = append(names, f.name)
				}
			}
			if s := suggest(name, names); s != "" {
				return o, nil, fmt.Errorf("unknown flag %s; did you mean %s?", name, s)
			}
			if len(names) == 0 {
				return o, nil, fmt.Errorf("unknown flag %s; %s takes no flags", name, cmd.name)
			}
			return o, nil, fmt.Errorf("unknown flag %s; run winch %s --help to see the flags", name, cmd.name)
		}
		if !slices.Contains(f.cmds, cmd.name) {
			return o, nil, fmt.Errorf("%s is only for %s", name, list(f.cmds))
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
			value = args[i]
		}
		if f.arg != "" && value == "" {
			return o, nil, fmt.Errorf("%s needs a value", name)
		}
		v := value
		var err error
		switch name {
		case "--hosts":
			o.hosts, err = names(v)
		case "--stages":
			o.stages, err = names(v)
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

// list writes names as a list: "a", "a and b", "a, b, and c".
func list(names []string) string {
	if len(names) < 3 {
		return strings.Join(names, " and ")
	}
	return strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]
}

// names splits a list of names such as web,db1.
func names(v string) ([]string, error) {
	ns := strings.Split(v, ",")
	if slices.Contains(ns, "") {
		return nil, fmt.Errorf("%s has an empty name", v)
	}
	return ns, nil
}

func parseSetting(v string) (setting, error) {
	name, value, ok := strings.Cut(v, "=")
	name, isVar := strings.CutPrefix(name, "vars.")
	if !ok || !isVar || name == "" {
		return setting{}, fmt.Errorf("%s is not of the form vars.<name>=<value>", v)
	}
	if name[0] >= '0' && name[0] <= '9' {
		return setting{}, fmt.Errorf("%s: %s starts with a digit", v, name)
	}
	for _, r := range name {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return setting{}, fmt.Errorf("%s: %s has a character that is not a-z, 0-9, or _", v, name)
		}
	}
	return setting{name: name, value: value}, nil
}

func parseTimeout(v string) (time.Duration, error) {
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("%s is not a duration above zero, such as 90s or 10m", v)
	}
	return d, nil
}
