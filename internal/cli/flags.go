package cli

import (
	"flag"
	"fmt"
	"io"
	"strings"
)

// stringList is a repeatable string flag.
type stringList []string

func (s *stringList) String() string     { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error { *s = append(*s, v); return nil }

// common holds the flags every subcommand accepts.
type common struct {
	claudeDir, claudeJSON string
	json                  bool
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.claudeDir, "claude-dir", "", "Claude config directory (default ~/.claude)")
	fs.StringVar(&c.claudeJSON, "claude-json", "", "Claude state file (default ~/.claude.json)")
	fs.BoolVar(&c.json, "json", false, "machine-readable JSON on stdout")
}

// newFlagSet returns a FlagSet that reports errors itself instead of exiting.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

// parseArgs parses args allowing flags after positionals. It returns the
// positionals and an exit code; code is -1 to continue.
func parseArgs(fs *flag.FlagSet, args []string, stdout, stderr io.Writer, usage string) ([]string, int) {
	fs.Usage = func() {}
	if err := fs.Parse(reorder(fs, args)); err != nil {
		if err == flag.ErrHelp {
			fmt.Fprint(stdout, usage)
			fs.SetOutput(stdout)
			fs.PrintDefaults()
			fs.SetOutput(stderr)
			return nil, 0
		}
		fmt.Fprintf(stderr, "\n%s", usage)
		return nil, 2
	}
	return fs.Args(), -1
}

// reorder moves flag tokens (with their values) ahead of positionals, since
// the flag package stops at the first positional.
func reorder(fs *flag.FlagSet, args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if len(a) < 2 || a[0] != '-' {
			pos = append(pos, a)
			continue
		}
		flags = append(flags, a)
		name := strings.TrimLeft(a, "-")
		if strings.Contains(name, "=") {
			continue
		}
		f := fs.Lookup(name)
		if f == nil {
			continue // unknown: Parse reports it
		}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flags = append(flags, args[i])
		}
	}
	return append(append(flags, "--"), pos...)
}
