package claudestate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Bounds that keep the picker listings cheap on large transcripts.
const (
	// HeadReadLimit bounds the head read used for a session's first prompt.
	HeadReadLimit = 256 << 10
	// cwdScanLimit bounds the bytes read from one file when looking for cwd.
	cwdScanLimit = 1 << 20
)

// ProjectInfo is one project (a real path) with its Claude session data.
// Slugs that recover the same path are merged.
type ProjectInfo struct {
	Slug       string // slug of the newest slug dir
	Dir        string // the newest slug dir
	Path       string // recovered cwd, or Slug when PathKnown is false
	PathKnown  bool
	Exists     bool // Path exists on disk (always false when !PathKnown)
	Sessions   int
	LastActive time.Time
}

// ListProjects lists projects under ~/.claude/projects, newest activity
// first (then by Path). It never parses whole session files: session counts
// and activity come from directory entries, and the path from the head of at
// most a few files per slug, stopping at the first cwd.
func ListProjects(l Layout) ([]ProjectInfo, error) {
	entries, err := os.ReadDir(l.ProjectsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	byPath := map[string]*ProjectInfo{}
	var order []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := filepath.Join(l.ProjectsDir(), e.Name())
		// An unreadable slug dir is listed with an unknown path; one that
		// vanished mid-listing is skipped.
		cwd, err := firstCwdBounded(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			cwd = ""
		}
		sessions, last, err := dirActivity(dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			sessions, last = 0, time.Time{}
		}
		p := ProjectInfo{Slug: e.Name(), Dir: dir, Path: cwd, PathKnown: cwd != "", Sessions: sessions, LastActive: last}
		if cwd == "" {
			p.Path = e.Name()
		}
		cur, ok := byPath[p.Path]
		if !ok {
			byPath[p.Path] = &p
			order = append(order, p.Path)
			continue
		}
		cur.Sessions += p.Sessions
		if p.LastActive.After(cur.LastActive) {
			cur.LastActive, cur.Slug, cur.Dir = p.LastActive, p.Slug, p.Dir
		}
	}
	out := make([]ProjectInfo, 0, len(order))
	for _, path := range order {
		p := *byPath[path]
		if p.PathKnown {
			_, err := os.Stat(p.Path)
			p.Exists = err == nil
		}
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].LastActive.Equal(out[j].LastActive) {
			return out[i].LastActive.After(out[j].LastActive)
		}
		return out[i].Path < out[j].Path
	})
	return out, nil
}

type sessionFile struct {
	name string
	mod  time.Time
	size int64
}

// sessionFiles lists top-level .jsonl files of dir, newest first.
func sessionFiles(dir string) ([]sessionFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []sessionFile
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, sessionFile{e.Name(), info.ModTime(), info.Size()})
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].mod.Equal(out[j].mod) {
			return out[i].mod.After(out[j].mod)
		}
		return out[i].name < out[j].name
	})
	return out, nil
}

func dirActivity(dir string) (sessions int, last time.Time, err error) {
	files, err := sessionFiles(dir)
	if err != nil {
		return 0, time.Time{}, err
	}
	if len(files) > 0 {
		last = files[0].mod
	}
	return len(files), last, nil
}

// firstCwdBounded is the cwd rule shared with FindAffected (see firstCwdIn).
func firstCwdBounded(dir string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	return firstCwdIn(dir, entries)
}

// LightSession is a cheap session summary: no message count, the first
// prompt from a bounded head read and the title from a bounded tail read.
type LightSession struct {
	ID, File    string
	Size        int64
	ModTime     time.Time
	Title       string
	FirstPrompt string
}

// ListSessionsLight lists top-level .jsonl files in slugDir, newest first,
// without parsing whole files.
func ListSessionsLight(slugDir string) ([]LightSession, error) {
	return listSessionsLight(slugDir, -1)
}

// NewestSessionTitles is ListSessionsLight for the newest n sessions only:
// every .jsonl is stat'ed (never opened), then only the newest n are read.
func NewestSessionTitles(slugDir string, n int) ([]LightSession, error) {
	if n < 0 {
		n = 0
	}
	return listSessionsLight(slugDir, n)
}

// listSessionsLight reads the head and tail of the newest limit sessions
// (all when limit < 0).
func listSessionsLight(slugDir string, limit int) ([]LightSession, error) {
	files, err := sessionFiles(slugDir)
	if err != nil {
		return nil, err
	}
	var out []LightSession
	for _, f := range files {
		if limit >= 0 && len(out) >= limit {
			break
		}
		path := filepath.Join(slugDir, f.name)
		s := LightSession{ID: strings.TrimSuffix(f.name, ".jsonl"), File: path, Size: f.size, ModTime: f.mod}
		err := eachLineLimited(path, HeadReadLimit, func(line []byte) bool {
			var v struct {
				Type    string `json:"type"`
				Message struct {
					Content json.RawMessage `json:"content"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &v) == nil && v.Type == "user" {
				s.FirstPrompt = promptText(v.Message.Content)
			}
			return s.FirstPrompt == ""
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if s.Title, err = SessionTitle(path); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, nil
}
