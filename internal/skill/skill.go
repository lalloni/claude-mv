// Package skill installs the Claude Code skill and slash command for claude-mv.
package skill

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"text/template"

	"claude-mv/internal/jsonedit"
)

//go:embed templates/*
var templates embed.FS

// Scope selects where the skill is installed.
type Scope string

const (
	ScopeUser    Scope = "user"
	ScopeProject Scope = "project"
)

type data struct{ Version string }

func render(name, version string) ([]byte, error) {
	t, err := template.ParseFS(templates, "templates/"+name)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data{Version: version}); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// baseDir resolves the .claude directory the files go under.
func baseDir(scope Scope, dir, home, cwd string) (string, error) {
	if dir != "" {
		return dir, nil
	}
	switch scope {
	case ScopeUser:
		if home == "" {
			return "", fmt.Errorf("cannot determine the home directory for --scope user; set HOME or pass --dir")
		}
		return filepath.Join(home, ".claude"), nil
	case ScopeProject:
		return filepath.Join(gitRoot(cwd), ".claude"), nil
	}
	return "", fmt.Errorf("invalid scope %q (want user or project)", scope)
}

// gitRoot walks up from cwd to a directory holding .git (file or directory),
// returning cwd when there is none.
func gitRoot(cwd string) string {
	for d := cwd; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d
		}
		parent := filepath.Dir(d)
		if parent == d {
			return cwd
		}
		d = parent
	}
}

// Install writes SKILL.md and the slash command, returning the written paths
// (SKILL.md first). A non-empty dir overrides the scope's base directory.
func Install(scope Scope, dir, home, cwd, version string) ([]string, error) {
	base, err := baseDir(scope, dir, home, cwd)
	if err != nil {
		return nil, err
	}
	files := []struct{ tmpl, path string }{
		{"SKILL.md.tmpl", filepath.Join(base, "skills", "claude-mv", "SKILL.md")},
		{"command.md.tmpl", filepath.Join(base, "commands", "claude-mv.md")},
	}
	var written []string
	for _, f := range files {
		b, err := render(f.tmpl, version)
		if err != nil {
			return written, err
		}
		if err := os.MkdirAll(filepath.Dir(f.path), 0o755); err != nil {
			return written, err
		}
		if err := jsonedit.AtomicWriteFile(f.path, b, 0o644); err != nil {
			return written, err
		}
		written = append(written, f.path)
	}
	return written, nil
}
