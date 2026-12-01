// Package testfixture builds throwaway ~/.claude trees for tests.
package testfixture

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/slug"
)

// Fixture is a temporary Claude home: Root/.claude and Root/.claude.json.
type Fixture struct {
	T      *testing.T
	Root   string
	Layout claudestate.Layout
}

// New creates an empty fixture under t.TempDir().
func New(t *testing.T) *Fixture {
	t.Helper()
	root := t.TempDir()
	f := &Fixture{T: t, Root: root, Layout: claudestate.Layout{
		ClaudeDir:  filepath.Join(root, ".claude"),
		ClaudeJSON: filepath.Join(root, ".claude.json"),
	}}
	if err := os.MkdirAll(f.Layout.ProjectsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// ProjectDir returns the slug directory for cwd (it may not exist).
func (f *Fixture) ProjectDir(cwd string) string {
	return filepath.Join(f.Layout.ProjectsDir(), slug.Slug(cwd))
}

// AddProject creates the slug dir for cwd with one session file per ID. Each
// session has a user line and an assistant line, both carrying cwd. It
// returns the slug directory.
func (f *Fixture) AddProject(cwd string, sessionIDs ...string) string {
	f.T.Helper()
	dir := f.ProjectDir(cwd)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.T.Fatal(err)
	}
	for _, id := range sessionIDs {
		f.WriteSession(dir, id, cwd, "prompt "+id)
	}
	return dir
}

// WriteSession writes <dir>/<id>.jsonl with a user line (the given prompt) and
// an assistant line, both with the given cwd.
func (f *Fixture) WriteSession(dir, id, cwd, prompt string) {
	f.T.Helper()
	lines := []map[string]any{
		{"type": "user", "cwd": cwd, "sessionId": id, "timestamp": "2026-11-27T00:00:00Z",
			"message": map[string]any{"role": "user", "content": prompt}},
		{"type": "assistant", "cwd": cwd, "sessionId": id, "timestamp": "2026-11-27T00:00:01Z",
			"message": map[string]any{"role": "assistant", "content": []map[string]any{{"type": "text", "text": "ok"}}}},
	}
	var data []byte
	for _, l := range lines {
		b, err := json.Marshal(l)
		if err != nil {
			f.T.Fatal(err)
		}
		data = append(data, b...)
		data = append(data, '\n')
	}
	f.WriteFile(filepath.Join(dir, id+".jsonl"), string(data))
}

// AddRunRecord writes sessions/<pid>.json.
func (f *Fixture) AddRunRecord(pid int, procStart, sessionID, cwd string) {
	f.T.Helper()
	b, err := json.Marshal(map[string]any{
		"pid": pid, "sessionId": sessionID, "cwd": cwd, "procStart": procStart,
		"kind": "interactive", "status": "idle",
	})
	if err != nil {
		f.T.Fatal(err)
	}
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), strconv.Itoa(pid)+".json"), string(b))
}

// AddHistory appends a line to history.jsonl.
func (f *Fixture) AddHistory(project, sessionID string) {
	f.T.Helper()
	b, err := json.Marshal(map[string]any{
		"display": "hello", "timestamp": 1790000000000, "project": project, "sessionId": sessionID,
	})
	if err != nil {
		f.T.Fatal(err)
	}
	fh, err := os.OpenFile(f.Layout.HistoryPath(), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		f.T.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.Write(append(b, '\n')); err != nil {
		f.T.Fatal(err)
	}
}

// SetClaudeJSON writes ~/.claude.json with a projects object keyed by the paths.
func (f *Fixture) SetClaudeJSON(projects ...string) {
	f.T.Helper()
	m := map[string]any{}
	for _, p := range projects {
		m[p] = map[string]any{"allowedTools": []string{}, "hasTrustDialogAccepted": true}
	}
	b, err := json.MarshalIndent(map[string]any{"numStartups": 1, "projects": m}, "", "  ")
	if err != nil {
		f.T.Fatal(err)
	}
	f.WriteFile(f.Layout.ClaudeJSON, string(b))
}

// WriteFile writes content to path, creating parent directories.
func (f *Fixture) WriteFile(path, content string) {
	f.T.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.T.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		f.T.Fatal(err)
	}
}
