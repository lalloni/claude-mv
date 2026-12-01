// Package cli implements the claude-mv command-line interface.
package cli

import (
	"fmt"
	"io"
)

// Env carries process-level dependencies so Run is testable.
type Env struct {
	Home    string
	IsTTY   func() bool
	Version string
}

const usage = `Usage: claude-mv <command>

Commands:
  version   print the version
  help      show this help
`

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, env Env) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "claude-mv %s\n", env.Version)
		return 0
	case "help", "-h", "--help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "claude-mv: unknown command %q\n\n%s", args[0], usage)
		return 2
	}
}
