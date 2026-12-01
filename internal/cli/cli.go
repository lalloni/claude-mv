// Package cli implements the claude-mv command-line interface.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/plan"
	"claude-mv/internal/skill"
	"claude-mv/internal/slug"
)

// Env carries process-level dependencies so Run is testable. CheckProc, Proc
// and Now default to the real implementations when nil.
type Env struct {
	Home      string
	IsTTY     func() bool
	Version   string
	CheckProc func() error
	Proc      guard.Proc
	Now       func() time.Time
	// Cwd returns the working directory; nil means os.Getwd.
	Cwd func() (string, error)
}

func (e Env) tty() bool { return e.IsTTY != nil && e.IsTTY() }

func (e Env) proc() guard.Proc {
	if e.Proc != nil {
		return e.Proc
	}
	return guard.SystemProc()
}

func (e Env) cwd() (string, error) {
	if e.Cwd != nil {
		return e.Cwd()
	}
	return os.Getwd()
}

func (e Env) now() time.Time {
	if e.Now != nil {
		return e.Now()
	}
	return time.Now()
}

// nonDefault returns v, or "" when it is unset or equals the default.
func nonDefault(v, def string) string {
	if v == def {
		return ""
	}
	return v
}

func (c common) layout(env Env) claudestate.Layout {
	l := claudestate.Layout{ClaudeDir: c.claudeDir, ClaudeJSON: c.claudeJSON}
	if l.ClaudeDir == "" {
		l.ClaudeDir = filepath.Join(env.Home, ".claude")
	}
	if l.ClaudeJSON == "" {
		l.ClaudeJSON = filepath.Join(env.Home, ".claude.json")
	}
	return l
}

const usage = `Usage:
  claude-mv FROM TO [--apply [--yes]] [--json] [--no-mv]
            [--session ID]... [--grep RE] [--pick]
            [--claude-dir DIR] [--claude-json FILE]
  claude-mv restore [ID] [--force]
  claude-mv backups [--json]
  claude-mv list-sessions FROM [--json]
  claude-mv install-skill [--scope user|project] [--dir PATH] [--json]
  claude-mv version
  claude-mv help

Without --apply, claude-mv only prints the plan and changes nothing.
A FROM named like a subcommand (restore, backups, list-sessions, install-skill,
version, help) must be passed as ./name.
`

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, env Env) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	in := bufio.NewReader(stdin)
	switch args[0] {
	case "version":
		fmt.Fprintf(stdout, "claude-mv %s\n", env.Version)
		return 0
	case "help":
		fmt.Fprint(stdout, usage)
		return 0
	case "restore":
		return runRestore(args[1:], stdout, stderr, env)
	case "backups":
		return runBackups(args[1:], stdout, stderr, env)
	case "install-skill":
		return runInstallSkill(args[1:], stdout, stderr, env)
	case "list-sessions":
		return runListSessions(args[1:], stdout, stderr, env)
	}
	return runMove(args, in, stdout, stderr, env)
}

func runMove(args []string, in *bufio.Reader, stdout, stderr io.Writer, env Env) int {
	fs := newFlagSet("claude-mv", stderr)
	var c common
	c.register(fs)
	var sessions stringList
	var doApply, yes, noMv, pick bool
	var grep string
	fs.BoolVar(&doApply, "apply", false, "perform the move (default: print the plan only)")
	fs.BoolVar(&yes, "yes", false, "skip the confirmation prompt")
	fs.BoolVar(&noMv, "no-mv", false, "do not move the folder itself")
	fs.Var(&sessions, "session", "move only this session id (repeatable)")
	fs.StringVar(&grep, "grep", "", "move sessions whose first prompt matches this regexp")
	fs.BoolVar(&pick, "pick", false, "choose sessions interactively")
	pos, code := parseArgs(fs, args, stdout, stderr, usage)
	if code >= 0 {
		return code
	}
	if len(pos) != 2 {
		fmt.Fprintf(stderr, "claude-mv: expected FROM and TO\n\n%s", usage)
		return 2
	}
	if pick && c.json {
		fmt.Fprintln(stderr, "claude-mv: --pick cannot be combined with --json")
		return 2
	}
	if pick && !env.tty() {
		fmt.Fprintln(stderr, "claude-mv: --pick needs an interactive terminal")
		return 2
	}
	if grep != "" {
		if _, err := regexp.Compile("(?i)" + grep); err != nil {
			fmt.Fprintf(stderr, "claude-mv: invalid --grep: %v\n", err)
			return 2
		}
	}
	if doApply && !yes && !env.tty() {
		fmt.Fprintln(stderr, "claude-mv: --apply needs an interactive terminal or --yes")
		return 2
	}
	layout := c.layout(env)

	ids := append([]string(nil), sessions...)
	if pick {
		picked, ok, err := pickFor(pos[0], layout, in, stderr)
		if err != nil {
			fmt.Fprintf(stderr, "claude-mv: %v\n", err)
			return 1
		}
		if !ok {
			fmt.Fprintln(stderr, "Aborted.")
			return 0
		}
		ids = append(ids, picked...)
	}

	p, err := plan.Build(plan.Request{
		From: pos[0], To: pos[1], NoMv: noMv, SessionIDs: ids, Grep: grep,
		Layout: layout, CheckProc: env.CheckProc,
	}, env.proc())
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}

	human := stdout
	if c.json {
		human = stderr
	}
	if len(p.Blocked) > 0 {
		if c.json {
			writeJSON(stdout, p)
		}
		printPlan(human, p)
		if hasBlock(p, plan.CodeLiveSession) {
			printLiveHint(human, p, noMv, nonDefault(c.claudeDir, filepath.Join(env.Home, ".claude")), nonDefault(c.claudeJSON, filepath.Join(env.Home, ".claude.json")))
		}
		return p.ExitCode()
	}
	if !doApply {
		if c.json {
			writeJSON(stdout, p)
			printWarnings(stderr, p)
		} else {
			printPlan(stdout, p)
			fmt.Fprintln(stdout, "Nothing changed. Re-run with --apply to perform it.")
		}
		return 0
	}

	if yes {
		printWarnings(stderr, p) // the prompt path prints them with the plan
	} else {
		printPlan(stderr, p)
		fmt.Fprint(stderr, "Proceed? [y/N] ")
		line, _ := in.ReadString('\n')
		if a := strings.ToLower(strings.TrimSpace(line)); a != "y" && a != "yes" {
			fmt.Fprintln(stderr, "Aborted.")
			return 0
		}
	}
	res, err := apply.Apply(p, layout, apply.Faults{}, env.now())
	switch {
	case errors.Is(err, apply.ErrClaudeJSONChanged):
		fmt.Fprintf(stderr, "claude-mv: %v\nNothing was changed. Retry the command.\n", err)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	if c.json {
		writeJSON(stdout, res)
	} else {
		printResult(stdout, res)
	}
	return 0
}

// pickFor lists FROM's sessions and lets the user choose.
func pickFor(from string, l claudestate.Layout, in *bufio.Reader, stderr io.Writer) ([]string, bool, error) {
	ss, err := listFor(from, l)
	if err != nil {
		return nil, false, err
	}
	return pickSessions(in, stderr, ss)
}

func listFor(from string, l claudestate.Layout) ([]claudestate.SessionInfo, error) {
	abs, err := slug.Normalize(from)
	if err != nil {
		return nil, err
	}
	ss, err := claudestate.ListSessions(filepath.Join(l.ProjectsDir(), slug.Slug(abs)))
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no Claude project for %s", abs)
	}
	return ss, err
}

func runListSessions(args []string, stdout, stderr io.Writer, env Env) int {
	fs := newFlagSet("list-sessions", stderr)
	var c common
	c.register(fs)
	pos, code := parseArgs(fs, args, stdout, stderr, usage)
	if code >= 0 {
		return code
	}
	if len(pos) != 1 {
		fmt.Fprintf(stderr, "claude-mv: list-sessions needs FROM\n\n%s", usage)
		return 2
	}
	ss, err := listFor(pos[0], c.layout(env))
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	if c.json {
		writeJSON(stdout, sessionViews(ss))
	} else {
		printSessions(stdout, ss)
	}
	return 0
}

func runBackups(args []string, stdout, stderr io.Writer, env Env) int {
	fs := newFlagSet("backups", stderr)
	var c common
	c.register(fs)
	pos, code := parseArgs(fs, args, stdout, stderr, usage)
	if code >= 0 {
		return code
	}
	if len(pos) != 0 {
		fmt.Fprintf(stderr, "claude-mv: backups takes no arguments\n\n%s", usage)
		return 2
	}
	ms, err := backup.List(c.layout(env))
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	if c.json {
		writeJSON(stdout, backupViews(ms))
	} else {
		printBackups(stdout, backupViews(ms))
	}
	return 0
}

func runRestore(args []string, stdout, stderr io.Writer, env Env) int {
	fs := newFlagSet("restore", stderr)
	var c common
	c.register(fs)
	var force bool
	fs.BoolVar(&force, "force", false, "restore even if files changed since the apply")
	pos, code := parseArgs(fs, args, stdout, stderr, usage)
	if code >= 0 {
		return code
	}
	if len(pos) > 1 {
		fmt.Fprintf(stderr, "claude-mv: restore takes at most one backup id\n\n%s", usage)
		return 2
	}
	l := c.layout(env)
	var id string
	if len(pos) == 1 {
		id = pos[0]
	} else {
		ms, err := backup.List(l)
		if err != nil {
			fmt.Fprintf(stderr, "claude-mv: %v\n", err)
			return 1
		}
		if len(ms) == 0 {
			fmt.Fprintln(stderr, "claude-mv: no backups to restore")
			return 1
		}
		id = ms[0].ID
	}
	err := backup.Restore(l, id, force)
	var mod *backup.ModifiedSinceApplyError
	switch {
	case errors.As(err, &mod):
		fmt.Fprintf(stderr, "claude-mv: files changed since the apply:\n")
		for _, p := range mod.Paths {
			fmt.Fprintf(stderr, "  %s\n", p)
		}
		fmt.Fprintf(stderr, "Restoring would discard those changes. Review them, then re-run with --force: claude-mv restore %s --force\n", id)
		return 1
	case err != nil:
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	if c.json {
		writeJSON(stdout, map[string]any{"restored": id})
	} else {
		fmt.Fprintf(stdout, "Restored backup %s\n", id)
	}
	return 0
}

func runInstallSkill(args []string, stdout, stderr io.Writer, env Env) int {
	fs := newFlagSet("install-skill", stderr)
	var scope, dir string
	var asJSON bool
	fs.StringVar(&scope, "scope", "user", "install for the user (~/.claude) or the project (git root)")
	fs.StringVar(&dir, "dir", "", "base directory to install under (overrides --scope)")
	fs.BoolVar(&asJSON, "json", false, "machine-readable JSON on stdout")
	pos, code := parseArgs(fs, args, stdout, stderr, usage)
	if code >= 0 {
		return code
	}
	if len(pos) != 0 {
		fmt.Fprintf(stderr, "claude-mv: install-skill takes no arguments\n\n%s", usage)
		return 2
	}
	if scope != string(skill.ScopeUser) && scope != string(skill.ScopeProject) {
		fmt.Fprintf(stderr, "claude-mv: invalid --scope %q (want user or project)\n", scope)
		return 2
	}
	cwd, err := env.cwd()
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	written, err := skill.Install(skill.Scope(scope), dir, env.Home, cwd, env.Version)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	if asJSON {
		writeJSON(stdout, map[string]any{"written": written})
		return 0
	}
	for _, p := range written {
		fmt.Fprintf(stdout, "Wrote %s\n", p)
	}
	return 0
}
