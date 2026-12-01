// Package claudestate reads Claude Code's on-disk state (read-only).
package claudestate

import "path/filepath"

// Layout locates Claude's state: the ~/.claude directory and ~/.claude.json.
type Layout struct {
	ClaudeDir  string
	ClaudeJSON string
}

// ProjectsDir holds one slug directory per project.
func (l Layout) ProjectsDir() string { return filepath.Join(l.ClaudeDir, "projects") }

// HistoryPath is the prompt history file.
func (l Layout) HistoryPath() string { return filepath.Join(l.ClaudeDir, "history.jsonl") }

// SessionsDir holds per-process run records (<pid>.json).
func (l Layout) SessionsDir() string { return filepath.Join(l.ClaudeDir, "sessions") }

// BackupsDir is where claude-mv stores its backups.
func (l Layout) BackupsDir() string { return filepath.Join(l.ClaudeDir, ".claude-mv", "backups") }
