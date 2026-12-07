// Package cli implements the claude-mv command-line interface.
package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/picker"
	"claude-mv/internal/plan"
	"claude-mv/internal/skill"
	"claude-mv/internal/slug"
)

// Env carries process-level dependencies so Run is testable. CheckProc, Proc
// and Now default to the real implementations when nil.
type Env struct {
	Home  string
	IsTTY func() bool
	// StderrTTY reports whether stderr is a terminal (the picker draws there).
	StderrTTY func() bool
	// Picker is the interactive chooser; nil means picker.NewFzf().
	Picker    picker.Picker
	Version   string
	CheckProc func() error
	Proc      guard.Proc
	Now       func() time.Time
	// Cwd returns the working directory; nil means os.Getwd.
	Cwd func() (string, error)
	// Signals, when set, replaces the process's SIGINT/SIGTERM/SIGHUP
	// notifications during apply and restore (tests).
	Signals <-chan os.Signal
}

// signals returns the interrupt channel for a long operation and a function
// that stops listening. With Env.Signals unset it catches SIGINT, SIGTERM
// and SIGHUP, so the default action (dying mid-step) cannot happen.
func (e Env) signals() (<-chan os.Signal, func()) {
	if e.Signals != nil {
		return e.Signals, func() {}
	}
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	return ch, func() { signal.Stop(ch) }
}

func (e Env) tty() bool { return e.IsTTY != nil && e.IsTTY() }

// interactive reports whether pickers may be shown: stdin and stderr are
// both terminals and the output is not JSON.
func (e Env) interactive(jsonOut bool) bool {
	return !jsonOut && e.tty() && e.StderrTTY != nil && e.StderrTTY()
}

func (e Env) picker() picker.Picker {
	if e.Picker != nil {
		return e.Picker
	}
	return picker.NewFzf()
}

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

// errNoHome is reported when the home directory is unknown and the Claude
// paths were not all given explicitly.
var errNoHome = errors.New("cannot determine the home directory; set HOME or pass both --claude-dir and --claude-json")

// common holds the flags every subcommand accepts.
type common struct {
	claudeDir, claudeJSON string
	json                  bool
}

func (c common) layout(env Env) (claudestate.Layout, error) {
	l := claudestate.Layout{ClaudeDir: c.claudeDir, ClaudeJSON: c.claudeJSON}
	if env.Home == "" && (l.ClaudeDir == "" || l.ClaudeJSON == "") {
		return l, errNoHome
	}
	if l.ClaudeDir == "" {
		l.ClaudeDir = filepath.Join(env.Home, ".claude")
	}
	if l.ClaudeJSON == "" {
		l.ClaudeJSON = filepath.Join(env.Home, ".claude.json")
	}
	return l, nil
}

const usage = `Usage:
  claude-mv [--from-dir [DIR]] [--to-dir [DIR]] [--session [ID]]... [--grep RE]
            [--no-mv] [--apply [--yes]] [--json]
            [--claude-dir DIR] [--claude-json FILE]
  claude-mv restore [--backup [ID]] [--force] [--json]
            [--claude-dir DIR] [--claude-json FILE]
  claude-mv backups [--json] [--claude-dir DIR] [--claude-json FILE]
  claude-mv list-sessions [--from-dir [DIR]] [--json]
            [--claude-dir DIR] [--claude-json FILE]
  claude-mv install-skill [--scope user|project] [--dir PATH] [--json]
  claude-mv version
  claude-mv help

Without --apply, claude-mv only prints the plan and changes nothing.
A missing or value-less --from-dir/--to-dir/--session/--backup means a
fuzzy picker opens when stdin and stderr are terminals and --json is not set;
otherwise it is a usage error (restore without --backup restores the latest).
Without --session or --grep the whole folder moves. A value that starts with -
must be written --flag=value.
`

// flagHelp is the one-line description of each flag, for command help.
var flagHelp = map[string]string{
	"from-dir":    "project directory to move or list from (no value: pick it)",
	"to-dir":      "destination directory (no value: pick it)",
	"session":     "session id to move, repeatable (no value: pick sessions)",
	"grep":        "also select sessions whose text matches this regexp",
	"no-mv":       "do not rename the folder, only update Claude state",
	"apply":       "perform the move (default: only print the plan)",
	"yes":         "with --apply, do not ask for confirmation",
	"backup":      "backup id to restore (no value: pick; absent: picker at a terminal, else the latest)",
	"force":       "restore even if files changed since the apply",
	"scope":       "install for the user (~/.claude) or the project (git root); default user",
	"dir":         "base directory to install under (overrides --scope)",
	"json":        "machine-readable JSON on stdout",
	"claude-dir":  "Claude config directory (default ~/.claude)",
	"claude-json": "Claude state file (default ~/.claude.json)",
}

// pickHints is the per-subcommand hint for the removed --pick flag.
var pickHints = map[string]string{
	"restore":       "use --backup without a value",
	"list-sessions": "use --from-dir without a value",
}

// cmdUsage is the usage text of a subcommand, generated from its flag table.
func cmdUsage(name string, specs []flagSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Usage:\n  claude-mv %s [flags]\n\nFlags:\n", name)
	for _, sp := range specs {
		flag := "--" + sp.Name
		switch sp.Kind {
		case kindValue:
			flag += " VALUE"
		case kindOptValue:
			flag += " [VALUE]"
		}
		fmt.Fprintf(&b, "  %-24s %s\n", flag, flagHelp[sp.Name])
	}
	b.WriteString("  -h, --help               show this help\n")
	return b.String()
}

// parseCmd parses a subcommand's flags. It returns a non-negative exit code
// when the command is done: help goes to stdout (0), a usage error to stderr
// with the command's usage (2). posHint replaces the parser's generic hint
// for a stray argument.
func parseCmd(name string, specs []flagSpec, posHint string, args []string, stdout, stderr io.Writer) (*parsedFlags, int) {
	pf, err := parseFlags(specs, args)
	if err == nil {
		return pf, -1
	}
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, cmdUsage(name, specs))
		return nil, 0
	}
	msg := err.Error()
	var ue *usageError
	if errors.As(err, &ue) {
		if strings.HasPrefix(ue.Msg, "unexpected argument") {
			ue = &usageError{Msg: ue.Msg, Hint: posHint}
		}
		if hint, ok := pickHints[name]; ok && ue.Msg == "--pick was removed" {
			ue = &usageError{Msg: ue.Msg, Hint: hint}
		}
		msg = ue.Full()
	}
	return nil, cmdUsageErr(stderr, name, specs, msg)
}

// cmdUsageErr reports a usage mistake of a subcommand: exit 2.
func cmdUsageErr(stderr io.Writer, name string, specs []flagSpec, msg string) int {
	fmt.Fprintf(stderr, "claude-mv: %s\n\n%s", msg, cmdUsage(name, specs))
	return 2
}

// commonFrom reads the shared flags.
func commonFrom(pf *parsedFlags) common {
	c := common{json: pf.Flag("json")}
	c.claudeDir, _ = pf.Value("claude-dir")
	c.claudeJSON, _ = pf.Value("claude-json")
	return c
}

// Run executes the CLI and returns the process exit code.
func Run(args []string, stdin io.Reader, stdout, stderr io.Writer, env Env) int {
	if len(args) == 0 && !env.interactive(false) {
		fmt.Fprint(stderr, usage)
		return 2
	}
	in := bufio.NewReader(stdin)
	if len(args) == 0 {
		return runMove(args, in, stdout, stderr, env)
	}
	// Only the exact helper shape is the hidden helper; any other __preview
	// falls through to the move command, which rejects it as an unexpected
	// argument.
	if args[0] == previewCmdName && isPreviewShape(args) {
		return runPreview(args[1:], stdout, env)
	}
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

// moveSpecs are the flags of the move command (claude-mv [flags]).
func moveSpecs() []flagSpec {
	return append([]flagSpec{
		{Name: "from-dir", Kind: kindOptValue},
		{Name: "to-dir", Kind: kindOptValue},
		{Name: "session", Kind: kindOptValue, Repeatable: true},
		{Name: "grep", Kind: kindValue},
		{Name: "no-mv", Kind: kindBool},
		{Name: "apply", Kind: kindBool},
		{Name: "yes", Kind: kindBool},
	}, commonSpecs()...)
}

// moveUsage reports a usage mistake of the move command: exit 2.
func moveUsage(stderr io.Writer, msg string) int {
	fmt.Fprintf(stderr, "claude-mv: %s\n\n%s", msg, usage)
	return 2
}

func runMove(args []string, in *bufio.Reader, stdout, stderr io.Writer, env Env) int {
	pf, err := parseFlags(moveSpecs(), args)
	if errors.Is(err, errHelp) {
		fmt.Fprint(stdout, usage)
		return 0
	}
	var ue *usageError
	if errors.As(err, &ue) {
		return moveUsage(stderr, ue.Full())
	}
	if err != nil {
		return moveUsage(stderr, err.Error())
	}
	c := commonFrom(pf)
	doApply, yes, noMv := pf.Flag("apply"), pf.Flag("yes"), pf.Flag("no-mv")
	grep, _ := pf.Value("grep")
	from, haveFrom := pf.Value("from-dir")
	to, haveTo := pf.Value("to-dir")
	ids := pf.Values("session")
	pickIDs := pf.Bare("session")
	// --session (bare or not) or --grep selects session mode; without them
	// the whole folder moves and the session picker never opens.
	sessionMode := pf.Has("session") || pf.Has("grep")

	// Pickers (and the TO prompt) need both terminals and no --json; without
	// them every missing value is a usage error, in FROM, sessions, TO order.
	if !env.interactive(c.json) {
		switch {
		case !haveFrom:
			return moveUsage(stderr, "--from-dir is required (or, at a terminal without --json, choose it)")
		case pickIDs:
			return moveUsage(stderr, "--session needs a session id (or, at a terminal without --json, choose it)")
		case !haveTo:
			return moveUsage(stderr, "--to-dir is required (or, at a terminal without --json, choose it)")
		}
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
	layout, err := c.layout(env)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 2
	}

	// FROM is chosen first, then sessions, then TO (which depends on the mode).
	fromDir := ""
	if !haveFrom {
		fp, err := chooseProject(env, layout, stderr, "FROM", "", false)
		if err != nil {
			return pickerFailed(stderr, err)
		}
		if !fp.PathKnown {
			fmt.Fprintln(stderr, unknownPathMsg("--from-dir", fp))
			return 1
		}
		from, fromDir = fp.Path, fp.Dir
	}

	if pickIDs {
		abs, err := slug.Normalize(from)
		if err != nil {
			fmt.Fprintf(stderr, "claude-mv: %v\n", err)
			return 1
		}
		if fromDir == "" {
			fromDir = filepath.Join(layout.ProjectsDir(), slug.Slug(abs))
		}
		picked, err := pickSessions(env, stderr, fromDir, abs)
		if err != nil {
			return pickerFailed(stderr, err)
		}
		ids = append(ids, picked...) // the planner de-duplicates the union
	}

	switch {
	case haveTo:
	case sessionMode:
		// Session mode needs an existing destination folder, so unknown and
		// missing projects are not offered.
		exclude := from
		if abs, nerr := slug.Normalize(from); nerr == nil {
			exclude = abs
		}
		tp, err := chooseProject(env, layout, stderr, "TO", exclude, true)
		if err != nil {
			return pickerFailed(stderr, err)
		}
		if !tp.PathKnown {
			fmt.Fprintln(stderr, unknownPathMsg("--to-dir", tp))
			return 1
		}
		to = tp.Path
	default:
		if to, err = promptLine(in, stderr, env.Home, "Move "+from+" to: "); err != nil {
			return pickerFailed(stderr, err)
		}
		fmt.Fprintf(stderr, "TO: %s\n", to)
	}

	p, err := plan.Build(plan.Request{
		From: from, To: to, NoMv: noMv, SessionIDs: ids, Grep: grep,
		Layout: layout, CheckProc: env.CheckProc,
	}, env.proc())
	if err != nil {
		return failApply(stdout, stderr, c.json, err, nil, "")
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
	sig, stop := env.signals()
	res, err := apply.ApplyWith(p, layout, apply.Options{Now: env.now(), Proc: env.proc(), Signals: sig})
	stop()
	if err != nil {
		retry := followUpCommand(p, noMv, nonDefault(c.claudeDir, filepath.Join(env.Home, ".claude")), nonDefault(c.claudeJSON, filepath.Join(env.Home, ".claude.json")))
		return failApply(stdout, stderr, c.json, err, res, retry)
	}
	if c.json {
		writeJSON(stdout, res)
	} else {
		printResult(stdout, res)
	}
	return 0
}

// pickerFailed reports a failed or cancelled picker step: a cancel is exit 0
// with nothing changed, anything else exit 1.
func pickerFailed(stderr io.Writer, err error) int {
	if errors.Is(err, picker.ErrAborted) {
		fmt.Fprintln(stderr, "Aborted.")
		return 0
	}
	fmt.Fprintf(stderr, "claude-mv: %v\n", err)
	return 1
}

// failApply reports an apply (or planning) failure and returns exit code 1.
// With --json, stdout still gets exactly one document: {"error", "backup_id"}.
// retry is the command to re-run, if known.
func failApply(stdout, stderr io.Writer, asJSON bool, err error, res *apply.Result, retry string) int {
	id := ""
	if res != nil {
		id = res.BackupID
	}
	fmt.Fprintf(stderr, "claude-mv: %v\n", err)
	var rb *apply.RollbackError
	var live *apply.LiveSessionError
	switch {
	case errors.As(err, &rb): // first: it also wraps the original cause
		fmt.Fprintf(stderr, "The rollback did not complete; files may be partly changed. Review them, then run: claude-mv restore --backup %s --force\n", rb.BackupID)
	case errors.As(err, &live):
		if retry != "" {
			fmt.Fprintf(stderr, "Quit those Claude session(s), then run in a separate terminal: %s\n", retry)
		}
	case id == "":
		if errors.Is(err, apply.ErrClaudeJSONChanged) || errors.Is(err, apply.ErrStateChanged) {
			fmt.Fprintln(stderr, "Nothing was changed. Retry the command.")
		} else {
			fmt.Fprintln(stderr, "Nothing was changed.")
		}
	case errors.Is(err, apply.ErrInterrupted):
		fmt.Fprintf(stderr, "Interrupted; rolled back (backup %s kept).\n", id)
	case errors.Is(err, apply.ErrClaudeJSONChanged):
		fmt.Fprintf(stderr, "Rolled back (backup %s kept). Retry the command.\n", id)
	default:
		fmt.Fprintf(stderr, "Rolled back (backup %s kept).\n", id)
	}
	if asJSON {
		writeJSON(stdout, map[string]string{"error": err.Error(), "backup_id": id})
	}
	return 1
}

// unknownPathMsg is the refusal for a project whose directory path could not
// be recovered from its sessions (its Path is only the slug).
func unknownPathMsg(flag string, p claudestate.ProjectInfo) string {
	return fmt.Sprintf("claude-mv: path unknown for project %s; pass %s explicitly", p.Slug, flag)
}

func listFor(from string, l claudestate.Layout) ([]claudestate.SessionInfo, error) {
	abs, err := slug.Normalize(from)
	if err != nil {
		return nil, err
	}
	return listDir(filepath.Join(l.ProjectsDir(), slug.Slug(abs)), abs)
}

// listDir lists the sessions stored in slug directory dir; label names the
// project in the error message.
func listDir(dir, label string) ([]claudestate.SessionInfo, error) {
	ss, err := claudestate.ListSessions(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no Claude project for %s", label)
	}
	return ss, err
}

func listSpecs() []flagSpec {
	return append([]flagSpec{{Name: "from-dir", Kind: kindOptValue}}, commonSpecs()...)
}

func restoreSpecs() []flagSpec {
	return append([]flagSpec{
		{Name: "backup", Kind: kindOptValue},
		{Name: "force", Kind: kindBool},
	}, commonSpecs()...)
}

func backupsSpecs() []flagSpec { return commonSpecs() }

func installSkillSpecs() []flagSpec {
	return []flagSpec{
		{Name: "scope", Kind: kindValue},
		{Name: "dir", Kind: kindValue},
		{Name: "json", Kind: kindBool},
	}
}

func runListSessions(args []string, stdout, stderr io.Writer, env Env) int {
	pf, code := parseCmd("list-sessions", listSpecs(), "use --from-dir DIR", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	c := commonFrom(pf)
	from, haveFrom := pf.Value("from-dir")
	if !haveFrom && !env.interactive(c.json) {
		return cmdUsageErr(stderr, "list-sessions", listSpecs(), "--from-dir is required (or, at a terminal without --json, choose it)")
	}
	l, err := c.layout(env)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 2
	}
	var ss []claudestate.SessionInfo
	if haveFrom {
		ss, err = listFor(from, l)
	} else {
		var p claudestate.ProjectInfo
		if p, err = chooseProject(env, l, stderr, "FROM", "", false); err != nil {
			return pickerFailed(stderr, err)
		}
		// The picked project's slug dir works for unknown-path and merged
		// projects, which cannot be re-derived from a path.
		ss, err = listDir(p.Dir, p.Path)
	}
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
	pf, code := parseCmd("backups", backupsSpecs(), "backups takes no arguments", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	c := commonFrom(pf)
	l, err := c.layout(env)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 2
	}
	ms, err := backup.List(l)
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
	pf, code := parseCmd("restore", restoreSpecs(), "use --backup ID", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	c := commonFrom(pf)
	force := pf.Flag("force")
	id, haveID := pf.Value("backup")
	pick := pf.Bare("backup")
	if pick && !env.interactive(c.json) {
		return cmdUsageErr(stderr, "restore", restoreSpecs(), "--backup needs a backup id (or, at a terminal without --json, choose it)")
	}
	l, err := c.layout(env)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 2
	}
	if !haveID {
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
		if env.interactive(c.json) {
			if id, err = pickBackup(env, ms); err != nil {
				return pickerFailed(stderr, err)
			}
			fmt.Fprintf(stderr, "BACKUP: %s\n", id)
		}
	}
	unlock, err := backup.Lock(l)
	if err != nil {
		fmt.Fprintf(stderr, "claude-mv: %v\n", err)
		return 1
	}
	// A restore is not interruptible half-way; hold signals until it is done.
	sig, stop := env.signals()
	rep, err := backup.RestoreWith(l, id, backup.RestoreOptions{Force: force})
	interrupted := len(sig) > 0
	stop()
	unlock()
	if interrupted {
		fmt.Fprintln(stderr, "claude-mv: interrupt received; it was held until the restore finished")
	}
	for _, b := range rep.ByteRestored {
		fmt.Fprintf(stderr, "WARNING: restored byte-for-byte from the backup because of --force, discarding every change made to it since the apply: %s\n", b)
	}
	for _, n := range rep.Notes {
		fmt.Fprintf(stderr, "note: %s\n", n)
	}
	var mod *backup.ModifiedSinceApplyError
	var shared *backup.SharedUndoError
	switch {
	case errors.As(err, &shared):
		fmt.Fprintf(stderr, "claude-mv: cannot undo the apply's changes to %s: %s.\nNothing was restored. To restore it byte-for-byte from the backup (losing every change made to it since the apply), re-run: claude-mv restore --backup %s --force\n", shared.Path, shared.Reason, id)
		return 1
	case errors.As(err, &mod):
		fmt.Fprintf(stderr, "claude-mv: files changed since the apply:\n")
		for _, p := range mod.Paths {
			fmt.Fprintf(stderr, "  %s\n", p)
		}
		fmt.Fprintf(stderr, "Restoring would discard those changes. Review them, then re-run with --force: claude-mv restore --backup %s --force\n", id)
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
	pf, code := parseCmd("install-skill", installSkillSpecs(), "use --scope user|project", args, stdout, stderr)
	if code >= 0 {
		return code
	}
	asJSON := pf.Flag("json")
	scope, ok := pf.Value("scope")
	if !ok {
		scope = string(skill.ScopeUser)
	}
	dir, _ := pf.Value("dir")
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
