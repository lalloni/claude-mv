package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/plan"
)

func writeJSON(w io.Writer, v any) {
	b, _ := json.MarshalIndent(v, "", "  ")
	fmt.Fprintf(w, "%s\n", b)
}

func shortID(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// truncate makes s safe and short for one line of terminal output: control
// characters (C0 including ESC and BEL, DEL, C1) are removed, whitespace runs
// collapse to one space, and the result is cut to n runes with an ellipsis.
func truncate(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && !unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-1]) + "…"
	}
	return s
}

func humanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGT"[exp])
}

// printPlan writes the human plan summary.
func printPlan(w io.Writer, p *plan.Plan) {
	if p.Mode == plan.ModeSessions {
		fmt.Fprintf(w, "Plan: move %d session(s) from %s to %s\n", len(p.SessionIDs), p.From, p.To)
	} else {
		fmt.Fprintf(w, "Plan: move Claude state from %s to %s\n", p.From, p.To)
	}
	for _, pr := range p.Pairs {
		fmt.Fprintf(w, "  %s -> %s  (%d session(s), %s)\n", pr.From, pr.To, pr.Sessions, humanSize(pr.Bytes))
		for _, c := range pr.Conflicts {
			fmt.Fprintf(w, "    conflict: %s\n", c)
		}
	}
	for _, id := range p.SessionIDs {
		fmt.Fprintf(w, "  session %s\n", id)
	}
	for _, k := range p.KeyMoves {
		fmt.Fprintf(w, "  .claude.json key: %s -> %s\n", k.From, k.To)
	}
	if p.Mode == plan.ModeDir {
		if p.MoveFolder {
			fmt.Fprintf(w, "The folder %s will be moved to %s.\n", p.From, p.To)
		} else {
			fmt.Fprintln(w, "The folder will not be moved (--no-mv).")
		}
	}
	for _, b := range p.Blocked {
		fmt.Fprintf(w, "BLOCKED (%s): %s\n", b.Code, b.Detail)
	}
	printWarnings(w, p)
}

// printWarnings writes the plan's advisory warnings.
func printWarnings(w io.Writer, p *plan.Plan) {
	for _, s := range p.Warnings {
		fmt.Fprintf(w, "WARNING: %s\n", s)
	}
}

// hasBlock reports whether the plan is blocked by code.
func hasBlock(p *plan.Plan, code string) bool {
	for _, b := range p.Blocked {
		if b.Code == code {
			return true
		}
	}
	return false
}

func printLiveHint(w io.Writer, p *plan.Plan, noMv bool, claudeDir, claudeJSON string) {
	fmt.Fprintf(w, "Quit the Claude session(s) using %s, then run in a separate terminal: %s\n", p.From, followUpCommand(p, noMv, claudeDir, claudeJSON))
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_@%+=:,./-]+$`)

func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// flagArg renders --name VALUE shell-quoted; a value starting with - is
// written --name=VALUE so the parser does not take the flag as bare.
func flagArg(name, v string) string {
	if strings.HasPrefix(v, "-") {
		return "--" + name + "=" + shellQuote(v)
	}
	return "--" + name + " " + shellQuote(v)
}

// followUpCommand rebuilds the --apply command for the plan's request.
// claudeDir and claudeJSON are only given when they differ from the defaults.
func followUpCommand(p *plan.Plan, noMv bool, claudeDir, claudeJSON string) string {
	args := []string{"claude-mv", flagArg("from-dir", p.From), flagArg("to-dir", p.To)}
	if p.Mode == plan.ModeSessions {
		for _, id := range p.SessionIDs {
			args = append(args, flagArg("session", id))
		}
	}
	if noMv {
		args = append(args, "--no-mv")
	}
	if claudeDir != "" {
		args = append(args, flagArg("claude-dir", claudeDir))
	}
	if claudeJSON != "" {
		args = append(args, flagArg("claude-json", claudeJSON))
	}
	return strings.Join(append(args, "--apply"), " ")
}

func printResult(w io.Writer, r *apply.Result) {
	fmt.Fprintf(w, "Applied. Backup: %s\n", r.BackupID)
	fmt.Fprintf(w, "  project dirs written: %d, session files: %d\n", r.SlugDirs, r.SessionFilesWritten)
	fmt.Fprintf(w, "  rewrites: %d cwd line(s), %d history line(s), %d run record(s), %d .claude.json key(s)\n",
		r.CwdRewrites, r.HistoryRewrites, r.RunRecordRewrites, r.KeyMoves)
	fmt.Fprintf(w, "  folder moved: %v\n", r.FolderMoved)
	if r.SourceDirsRemoved > 0 {
		fmt.Fprintf(w, "  Removed %d old session folder(s)\n", r.SourceDirsRemoved)
	}
	for _, k := range r.SourceDirsKept {
		fmt.Fprintf(w, "  Kept old session folder %s: %s\n", k.Slug, k.Reason)
	}
	fmt.Fprintf(w, "Resume with: %s\n", r.ResumeHint)
	fmt.Fprintf(w, "Undo with: claude-mv restore --backup %s\n", r.BackupID)
}

type backupView struct {
	ID         string `json:"id"`
	Created    string `json:"created"`
	Mode       string `json:"mode"`
	Applied    bool   `json:"applied"`
	Entries    int    `json:"entries"`
	FolderMove *struct {
		From string `json:"from"`
		To   string `json:"to"`
	} `json:"folder_move"`
}

func backupViews(ms []backup.Manifest) []backupView {
	out := []backupView{}
	for _, m := range ms {
		v := backupView{ID: m.ID, Created: m.Created.UTC().Format(time.RFC3339), Mode: m.Mode, Applied: m.Applied, Entries: len(m.Entries)}
		if m.FolderMove != nil {
			v.FolderMove = &struct {
				From string `json:"from"`
				To   string `json:"to"`
			}{m.FolderMove.From, m.FolderMove.To}
		}
		out = append(out, v)
	}
	return out
}

func printBackups(w io.Writer, vs []backupView) {
	if len(vs) == 0 {
		fmt.Fprintln(w, "No backups.")
		return
	}
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tMODE\tAPPLIED\tFOLDER MOVE")
	for _, v := range vs {
		mv := "-"
		if v.FolderMove != nil {
			mv = v.FolderMove.From + " -> " + v.FolderMove.To
		}
		fmt.Fprintf(tw, "%s\t%s\t%v\t%s\n", v.ID, v.Mode, v.Applied, mv)
	}
	tw.Flush()
}

type sessionView struct {
	ID          string `json:"id"`
	Size        int64  `json:"size"`
	Modified    string `json:"modified"`
	Messages    int    `json:"messages"`
	FirstPrompt string `json:"first_prompt"`
	Title       string `json:"title"`
}

func sessionViews(ss []claudestate.SessionInfo) []sessionView {
	out := []sessionView{}
	for _, s := range ss {
		out = append(out, sessionView{s.ID, s.Size, s.ModTime.UTC().Format(time.RFC3339), s.Messages, s.FirstPrompt, s.Title})
	}
	return out
}

func printSessions(w io.Writer, ss []claudestate.SessionInfo) {
	tw := tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tSIZE\tMODIFIED\tMSGS\tTITLE")
	for _, s := range ss {
		title := s.Title
		if title == "" {
			title = s.FirstPrompt
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%d\t%s\n", s.ID, humanSize(s.Size), s.ModTime.Local().Format(time.DateTime), s.Messages, truncate(title, 60))
	}
	tw.Flush()
}
