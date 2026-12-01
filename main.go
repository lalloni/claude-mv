package main

import (
	"os"

	"claude-mv/internal/cli"
)

var version = "dev"

func main() {
	home, _ := os.UserHomeDir()
	env := cli.Env{
		Home: home,
		IsTTY: func() bool {
			fi, err := os.Stdin.Stat()
			return err == nil && fi.Mode()&os.ModeCharDevice != 0
		},
		Version: version,
	}
	os.Exit(cli.Run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, env))
}
