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

	"claude-mv/internal/claudestate"
	"claude-mv/internal/picker"
)

// previewSessions is how many session titles a project preview lists.
const previewSessions = 10

// chooseProject lets the user pick a Claude project with the picker. label
// (e.g. FROM) prefixes the prompt and the echo line; the project whose Path
// equals exclude is left out. picker.ErrAborted is returned unchanged.
func chooseProject(env Env, l claudestate.Layout, stderr io.Writer, label, exclude string) (string, error) {
	projects, err := claudestate.ListProjects(l)
	if err != nil {
		return "", err
	}
	now := env.now()
	var items []picker.Item
	var chosen []claudestate.ProjectInfo
	for _, p := range projects {
		if exclude != "" && p.Path == exclude {
			continue
		}
		chosen = append(chosen, p)
		// Value is the slug dir that the lazy preview helper decodes; the
		// caller gets p.Path from chosen.
		items = append(items, picker.Item{Value: p.Dir, Display: projectDisplay(p, now)})
	}
	if len(items) == 0 {
		return "", fmt.Errorf("no Claude projects found under %s", l.ProjectsDir())
	}
	opts := picker.Options{Prompt: label + "> "}
	if exe, err := os.Executable(); err == nil {
		opts.PreviewCmd = []string{exe, previewCmdName, "project", "--claude-dir", l.ClaudeDir}
	}
	sel, err := env.picker().Pick(items, opts)
	if errors.Is(err, picker.ErrNoItems) {
		return "", fmt.Errorf("no Claude projects found under %s", l.ProjectsDir())
	}
	if err != nil {
		return "", err
	}
	if len(sel) != 1 || sel[0] < 0 || sel[0] >= len(items) {
		return "", fmt.Errorf("picker returned an invalid selection %v", sel)
	}
	p := chosen[sel[0]]
	if !p.PathKnown {
		fmt.Fprintf(stderr, "note: path not recoverable for this project; using slug %s\n", p.Slug)
	}
	fmt.Fprintf(stderr, "%s: %s\n", label, p.Path)
	return p.Path, nil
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

// runPreview is the internal preview helper invoked by the picker:
//
//	claude-mv __preview project --claude-dir DIR BASE64(slug dir)
//
// It prints the newest session titles of that project to stdout. A preview
// never shows an error: failures print nothing and exit 0, except a slug dir
// outside DIR/projects, which is refused with exit 2.
func runPreview(args []string, stdout io.Writer, env Env) int {
	if len(args) < 4 || args[0] != "project" || args[1] != "--claude-dir" {
		return 0
	}
	raw, err := base64.StdEncoding.DecodeString(args[len(args)-1])
	if err != nil || len(args) != 4 {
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
