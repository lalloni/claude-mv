package cli

import (
	"errors"
	"fmt"
	"strings"
)

// flagKind says how a flag takes its value.
type flagKind int

const (
	kindBool     flagKind = iota // present or absent; takes no value
	kindValue                    // needs a value; bare is a usage error
	kindOptValue                 // bare allowed (means "open a picker")
)

// flagSpec describes one --long flag of a command.
type flagSpec struct {
	Name       string
	Kind       flagKind
	Repeatable bool
}

// usageError is a command-line mistake (exit 2) with an optional one-line hint.
type usageError struct{ Msg, Hint string }

func (e *usageError) Error() string { return e.Msg }

// Full is the message followed by the hint on its own line (if any); print
// this, not Error, so the hint is never lost.
func (e *usageError) Full() string {
	if e.Hint == "" {
		return e.Msg
	}
	return e.Msg + "\n" + e.Hint
}

func isSubcommandName(a string) bool {
	switch a {
	case "list-sessions", "restore", "backups", "install-skill", "version", "help":
		return true
	}
	return false
}

// errHelp is returned by parseFlags when -h or --help is given.
var errHelp = errors.New("help requested")

// occurrence is one appearance of a flag on the command line.
type occurrence struct {
	value string
	bare  bool
}

// parsedFlags is the result of parseFlags.
type parsedFlags struct {
	occ map[string][]occurrence
}

// Has reports whether the flag appeared at all.
func (p *parsedFlags) Has(name string) bool { return len(p.occ[name]) > 0 }

// Flag reports whether a boolean flag is present.
func (p *parsedFlags) Flag(name string) bool { return p.Has(name) }

// Bare reports whether any occurrence of the flag had no value.
func (p *parsedFlags) Bare(name string) bool {
	for _, o := range p.occ[name] {
		if o.bare {
			return true
		}
	}
	return false
}

// Values returns the explicit values in command-line order.
func (p *parsedFlags) Values(name string) []string {
	var vs []string
	for _, o := range p.occ[name] {
		if !o.bare {
			vs = append(vs, o.value)
		}
	}
	return vs
}

// Value returns the last explicit value of the flag.
func (p *parsedFlags) Value(name string) (string, bool) {
	vs := p.Values(name)
	if len(vs) == 0 {
		return "", false
	}
	return vs[len(vs)-1], true
}

// commonSpecs are the flags every subcommand accepts.
func commonSpecs() []flagSpec {
	return []flagSpec{
		{Name: "json", Kind: kindBool},
		{Name: "claude-dir", Kind: kindValue},
		{Name: "claude-json", Kind: kindValue},
	}
}

// parseFlags parses args left to right against specs. Only --name and
// --name=value (plus -h/--help) are accepted, in any order.
func parseFlags(specs []flagSpec, args []string) (*parsedFlags, error) {
	byName := make(map[string]flagSpec, len(specs))
	for _, s := range specs {
		byName[s.Name] = s
	}
	p := &parsedFlags{occ: map[string][]occurrence{}}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "-h" || a == "--help":
			return nil, errHelp
		case a == "--":
			return nil, &usageError{Msg: `the "--" terminator is not supported`, Hint: "use --flag=value for values starting with -"}
		case !strings.HasPrefix(a, "-") && isSubcommandName(a):
			return nil, &usageError{Msg: fmt.Sprintf("unexpected argument %q", a), Hint: fmt.Sprintf("put the subcommand first: claude-mv %s [flags]", a)}
		case !strings.HasPrefix(a, "-"):
			return nil, &usageError{Msg: fmt.Sprintf("unexpected argument %q", a), Hint: "use --from-dir/--to-dir/--session"}
		case !strings.HasPrefix(a, "--"):
			return nil, &usageError{Msg: fmt.Sprintf("unknown flag %q (flags use two dashes)", a)}
		}
		name, val, hasEq := strings.Cut(a[2:], "=")
		if name == "pick" {
			return nil, &usageError{Msg: "--pick was removed", Hint: "use --session without a value"}
		}
		spec, ok := byName[name]
		if !ok {
			return nil, &usageError{Msg: fmt.Sprintf("unknown flag --%s", name)}
		}
		if p.Has(name) && !spec.Repeatable {
			return nil, &usageError{Msg: fmt.Sprintf("--%s given more than once", name)}
		}
		o := occurrence{value: val}
		switch spec.Kind {
		case kindBool:
			if hasEq {
				return nil, &usageError{Msg: fmt.Sprintf("--%s takes no value", name)}
			}
		default:
			if !hasEq && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				o.value = args[i]
			}
			if o.value == "" {
				if spec.Kind == kindValue {
					return nil, &usageError{Msg: fmt.Sprintf("--%s needs a value", name)}
				}
				o.bare = true
			}
		}
		p.occ[name] = append(p.occ[name], o)
	}
	return p, nil
}
