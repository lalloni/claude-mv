package cli

import (
	"bufio"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/picker"
)

// previewSessions is how many session titles a project preview lists.
const previewSessions = 10

// chooseProject lets the user pick a Claude project with the picker. label
// (e.g. FROM) prefixes the prompt and the echo line; the project whose Path
// equals exclude is left out; with existingOnly, projects whose path is
// unknown or no longer exists are left out too (dead ends for a destination).
// The whole project is returned so callers can use its slug Dir.
// picker.ErrAborted is returned unchanged.
func chooseProject(env Env, l claudestate.Layout, stderr io.Writer, label, exclude string, existingOnly bool) (claudestate.ProjectInfo, error) {
	none := claudestate.ProjectInfo{}
	projects, err := claudestate.ListProjects(l)
	if err != nil {
		return none, err
	}
	now := env.now()
	var items []picker.Item
	var chosen []claudestate.ProjectInfo
	for _, p := range projects {
		if exclude != "" && p.Path == exclude {
			continue
		}
		if existingOnly && (!p.PathKnown || !p.Exists) {
			continue
		}
		chosen = append(chosen, p)
		// Value is the slug dir that the lazy preview helper decodes; the
		// caller gets p.Path from chosen.
		items = append(items, picker.Item{Value: p.Dir, Display: projectDisplay(p, now)})
	}
	if len(items) == 0 {
		return none, fmt.Errorf("no Claude projects found under %s", l.ProjectsDir())
	}
	opts := picker.Options{Prompt: label + "> "}
	if exe, err := os.Executable(); err == nil {
		opts.PreviewCmd = []string{exe, previewCmdName, "project", "--claude-dir", l.ClaudeDir}
	}
	sel, err := env.picker().Pick(items, opts)
	if errors.Is(err, picker.ErrNoItems) {
		return none, fmt.Errorf("no Claude projects found under %s", l.ProjectsDir())
	}
	if err != nil {
		return none, err
	}
	if len(sel) != 1 || sel[0] < 0 || sel[0] >= len(items) {
		return none, fmt.Errorf("picker returned an invalid selection %v", sel)
	}
	p := chosen[sel[0]]
	fmt.Fprintf(stderr, "%s: %s\n", label, p.Path)
	return p, nil
}

func projectDisplay(p claudestate.ProjectInfo, now time.Time) string {
	noun := "sessions"
	if p.Sessions == 1 {
		noun = "session"
	}
	d := fmt.Sprintf("%s  %d %s  %s", p.Path, p.Sessions, noun, relAge(now, p.LastActive))
	switch {
	case !p.PathKnown:
		d += "  ?"
	case !p.Exists:
		d += "  missing"
	}
	return d
}

// previewCmdName is the hidden subcommand the picker re-executes for previews.
const previewCmdName = "__preview"

// isPreviewShape reports whether args is exactly the helper invocation
// __preview project --claude-dir DIR VALUE.
func isPreviewShape(args []string) bool {
	return len(args) == 5 && args[0] == previewCmdName && args[1] == "project" && args[2] == "--claude-dir"
}

// runPreview is the internal preview helper invoked by the picker:
//
//	claude-mv __preview project --claude-dir DIR BASE64(slug dir)
//
// It prints the newest session titles of that project to stdout. A preview
// never shows an error: failures print nothing and exit 0, except a slug dir
// outside DIR/projects, which is refused with exit 2.
func runPreview(args []string, stdout io.Writer, env Env) int {
	if len(args) != 4 || args[0] != "project" || args[1] != "--claude-dir" {
		return 0
	}
	raw, err := base64.StdEncoding.DecodeString(args[3])
	if err != nil {
		return 0
	}
	projects := filepath.Clean(claudestate.Layout{ClaudeDir: args[2]}.ProjectsDir())
	dir := filepath.Clean(string(raw))
	rel, err := filepath.Rel(projects, dir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return 2
	}
	ss, err := claudestate.NewestSessionTitles(dir, previewSessions)
	if err != nil {
		return 0
	}
	now := env.now()
	if len(ss) == 0 {
		fmt.Fprintln(stdout, "(no sessions)")
		return 0
	}
	for _, s := range ss {
		title := s.Title
		if title == "" {
			title = s.FirstPrompt
		}
		if title = truncate(title, 80); title == "" {
			title = "(untitled)"
		}
		fmt.Fprintf(stdout, "%s  %s\n", title, relAge(now, s.ModTime))
	}
	return 0
}

// relAge formats t relative to now ("5m ago", "3h ago", "2d ago").
func relAge(now, t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	d := now.Sub(t)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	case d < 60*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
	default:
		return t.Format("2006-01-02")
	}
}

// promptLine prints prompt to stderr and reads one trimmed line, expanding a
// leading ~ or ~/ with home. EOF or an empty line is picker.ErrAborted.
func promptLine(in *bufio.Reader, stderr io.Writer, home, prompt string) (string, error) {
	fmt.Fprint(stderr, prompt)
	line, err := in.ReadString('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	line = strings.TrimSpace(line)
	if line == "" {
		return "", picker.ErrAborted
	}
	if line == "~" {
		return home, nil
	}
	if rest, ok := strings.CutPrefix(line, "~/"); ok {
		return strings.TrimRight(home, "/") + "/" + rest, nil
	}
	return line, nil
}

// sessionPromptRunes and sessionTitleRunes bound the text shown for a session.
const (
	sessionTitleRunes  = 80
	sessionPromptRunes = 600
)

// pickSessions lets the user multi-select sessions of the project stored in
// slug directory dir (label names it in messages) and returns their ids in
// list order. An empty selection is picker.ErrAborted.
func pickSessions(env Env, stderr io.Writer, dir, label string) ([]string, error) {
	ss, err := claudestate.ListSessionsLight(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("no Claude project for %s", label)
	}
	if err != nil {
		return nil, err
	}
	noSessions := fmt.Errorf("no sessions found in %s", label)
	if len(ss) == 0 {
		return nil, noSessions
	}
	now := env.now()
	items := make([]picker.Item, len(ss))
	for i, s := range ss {
		title := s.Title
		if title == "" {
			title = s.FirstPrompt
		}
		if title = truncate(title, sessionTitleRunes); title == "" {
			title = "(untitled)"
		}
		items[i] = picker.Item{
			Value:   s.ID,
			Display: fmt.Sprintf("%s  %s  %s  %s", shortID(s.ID), relAge(now, s.ModTime), humanSize(s.Size), title),
			Preview: sessionPreview(s),
		}
	}
	sel, err := env.picker().Pick(items, picker.Options{
		Prompt: "sessions> ",
		Header: "tab: select  enter: confirm  esc: cancel",
		Multi:  true,
	})
	if errors.Is(err, picker.ErrNoItems) {
		return nil, noSessions
	}
	if err != nil {
		return nil, err
	}
	chosen := make([]bool, len(items))
	for _, i := range sel {
		if i < 0 || i >= len(items) {
			return nil, fmt.Errorf("picker returned an invalid selection %v", sel)
		}
		chosen[i] = true
	}
	var ids []string
	for i, c := range chosen {
		if c {
			ids = append(ids, items[i].Value)
		}
	}
	if len(ids) == 0 {
		return nil, picker.ErrAborted
	}
	fmt.Fprintf(stderr, "SESSIONS: %s\n", strings.Join(ids, ","))
	return ids, nil
}

func sessionPreview(s claudestate.LightSession) string {
	var b strings.Builder
	if s.Title != "" {
		fmt.Fprintf(&b, "%s\n\n", truncate(s.Title, sessionTitleRunes))
	}
	if s.FirstPrompt != "" {
		fmt.Fprintf(&b, "%s\n\n", truncate(s.FirstPrompt, sessionPromptRunes))
	}
	fmt.Fprintf(&b, "modified: %s\nid: %s\n", s.ModTime.Local().Format(time.DateTime), s.ID)
	return b.String()
}

// pickBackup lets the user choose one of ms (newest first) and returns its
// id. An empty selection is picker.ErrAborted.
func pickBackup(env Env, ms []backup.Manifest) (string, error) {
	items := make([]picker.Item, len(ms))
	for i, m := range ms {
		items[i] = picker.Item{
			Value:   m.ID,
			Display: backupDisplay(m),
			Preview: backupPreview(m),
		}
	}
	sel, err := env.picker().Pick(items, picker.Options{
		Prompt: "restore> ",
		Header: "enter: restore this backup  esc: cancel",
	})
	if err != nil {
		return "", err
	}
	if len(sel) == 0 {
		return "", picker.ErrAborted
	}
	if sel[0] < 0 || sel[0] >= len(items) {
		return "", fmt.Errorf("picker returned an invalid selection %v", sel)
	}
	return items[sel[0]].Value, nil
}

func backupApplied(m backup.Manifest) string {
	if m.Applied {
		return "applied"
	}
	return "not-applied"
}

func backupDisplay(m backup.Manifest) string {
	move := "-"
	if m.FolderMove != nil {
		move = m.FolderMove.From + " -> " + m.FolderMove.To
	}
	return fmt.Sprintf("%s  %s  %s  %s", m.ID, m.Mode, move, backupApplied(m))
}

func backupPreview(m backup.Manifest) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Backup: %s\nCreated: %s\nMode: %s\n", m.ID, m.Created.UTC().Format(time.RFC3339), m.Mode)
	if m.FolderMove != nil {
		fmt.Fprintf(&b, "Folder move: %s -> %s\n", m.FolderMove.From, m.FolderMove.To)
	} else {
		b.WriteString("Folder move: none recorded\n")
	}
	fmt.Fprintf(&b, "State: %s\nEntries: %d entries\n", backupApplied(m), len(m.Entries))
	return b.String()
}
