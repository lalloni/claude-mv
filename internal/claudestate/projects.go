package claudestate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"claude-mv/internal/slug"
)

// SlugDir is a project directory under ~/.claude/projects.
type SlugDir struct {
	Slug        string
	Dir         string
	OriginalCwd string
	Sessions    int
	Bytes       int64
}

// FindAffected returns the slug dirs belonging to from or a path beneath it.
// Name matching is only a prefilter: a candidate is kept only when the first
// cwd recorded in its .jsonl files is from or within from, so siblings such
// as /a/foo-bar are excluded. An exact-slug dir with no cwd (empty) is kept
// with OriginalCwd "". Results are sorted by slug. The first cwd is searched
// only within the first 1 MB of each file; a cwd recorded beyond that is not
// seen.
func FindAffected(l Layout, from string) ([]SlugDir, error) {
	entries, err := os.ReadDir(l.ProjectsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	base := slug.Slug(from)
	var out []SlugDir
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || (name != base && !strings.HasPrefix(name, base+"-")) {
			continue
		}
		dir := filepath.Join(l.ProjectsDir(), name)
		cwd, sessions, err := scanSlugDir(dir)
		if err != nil {
			return nil, err
		}
		if cwd == "" && name != base {
			continue
		}
		if cwd != "" && !slug.Within(cwd, from) {
			continue
		}
		size, err := dirBytes(dir)
		if err != nil {
			return nil, err
		}
		out = append(out, SlugDir{Slug: name, Dir: dir, OriginalCwd: cwd, Sessions: sessions, Bytes: size})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Slug < out[j].Slug })
	return out, nil
}

// scanSlugDir counts top-level .jsonl files and finds the first cwd in them
// (directory name order, see firstCwdIn).
func scanSlugDir(dir string) (cwd string, sessions int, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", 0, err
	}
	for _, e := range entries {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
			sessions++
		}
	}
	cwd, err = firstCwdIn(dir, entries)
	if err != nil {
		return "", 0, err
	}
	return cwd, sessions, nil
}

// firstCwdIn returns the first cwd recorded in dir's top-level .jsonl files,
// taken in directory name order, reading at most cwdScanLimit bytes of each
// file. It is the single rule that both FindAffected and ListProjects use to
// decide which path owns a slug dir. A cwd that first appears after the first
// 1 MB of a file is not seen.
func firstCwdIn(dir string, entries []fs.DirEntry) (string, error) {
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		var cwd string
		err := eachLineLimited(filepath.Join(dir, e.Name()), cwdScanLimit, func(line []byte) bool {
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

func dirBytes(dir string) (int64, error) {
	var total int64
	err := filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}

// FirstCwd returns the first cwd recorded in dir's top-level .jsonl files,
// which is how FindAffected identifies the real path owning a slug dir. It
// returns "" when no session records a cwd. Only the first 1 MB of each file
// is searched; a cwd beyond that is not seen.
func FirstCwd(dir string) (string, error) {
	cwd, _, err := scanSlugDir(dir)
	return cwd, err
}
