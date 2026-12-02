package main

import (
	"os"

	"golang.org/x/term"

	"claude-mv/internal/cli"
)

var version = "dev"

func main() {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "" // cli refuses unless --claude-dir and --claude-json are given
	}
	env := cli.Env{
		Home: home,
		IsTTY: func() bool {
			// A real terminal check: /dev/null is a char device but not a tty.
			return term.IsTerminal(int(os.Stdin.Fd()))
		},
		StderrTTY: func() bool {
			return term.IsTerminal(int(os.Stderr.Fd()))
		},
		Version: version,
	}
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, env))
}
