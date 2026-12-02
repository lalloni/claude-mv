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
	// cwdScanFiles bounds how many session files of one slug are tried.
	cwdScanFiles = 5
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
		cwd, err := firstCwdBounded(dir)
		if err != nil {
			return nil, err
		}
		sessions, last, err := dirActivity(dir)
		if err != nil {
			return nil, err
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
		out = append(out, sessionFile{e.Name(), info.ModTime()})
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

// firstCwdBounded finds a cwd in the heads of the newest few session files,
// reading at most cwdScanLimit bytes of each and stopping at the first cwd.
func firstCwdBounded(dir string) (string, error) {
	files, err := sessionFiles(dir)
	if err != nil {
		return "", err
	}
	if len(files) > cwdScanFiles {
		files = files[:cwdScanFiles]
	}
	for _, sf := range files {
		var cwd string
		err := eachLineLimited(filepath.Join(dir, sf.name), cwdScanLimit, func(line []byte) bool {
			var v struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(line, &v) == nil && v.Cwd != "" {
				cwd = v.Cwd
				return false
			}
			return true
		})
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		if cwd != "" {
			return cwd, nil
		}
	}
	return "", nil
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
	entries, err := os.ReadDir(slugDir)
	if err != nil {
		return nil, err
	}
	var out []LightSession
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(slugDir, e.Name())
		s := LightSession{ID: strings.TrimSuffix(e.Name(), ".jsonl"), File: path, Size: info.Size(), ModTime: info.ModTime()}
		if err := eachLineLimited(path, HeadReadLimit, func(line []byte) bool {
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
		}); err != nil {
			return nil, err
		}
		if s.Title, err = SessionTitle(path); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModTime.Equal(out[j].ModTime) {
			return out[i].ModTime.After(out[j].ModTime)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}
