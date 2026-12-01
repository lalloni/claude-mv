package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/jsonedit"
	"claude-mv/internal/slug"
)

// buildDir plans directory mode: every slug dir of FROM and its descendants
// moves to the matching TO slug, .claude.json keys are re-keyed and, unless
// NoMv, the folder itself is renamed.
func buildDir(pl *Plan, req Request, p guard.Proc, claudeJSON []byte) error {
	from, to := pl.From, pl.To
	if insideFrom(to, from) {
		pl.block(CodeInvalid, "TO %s is inside FROM %s", to, from)
	}
	if pl.MoveFolder {
		if err := checkFolderMove(pl, from, to); err != nil {
			return err
		}
	}

	dirs, err := claudestate.FindAffected(req.Layout, from)
	if err != nil {
		return err
	}
	fromSlug, toSlug := slug.Slug(from), slug.Slug(to)
	for _, d := range dirs {
		pr := Pair{
			FromSlug:  d.Slug,
			ToSlug:    toSlug + d.Slug[len(fromSlug):],
			Sessions:  d.Sessions,
			Bytes:     d.Bytes,
			Conflicts: []string{},
		}
		switch {
		case d.Slug == fromSlug:
			pr.From = from
		case slug.Slug(d.OriginalCwd) == d.Slug:
			pr.From = d.OriginalCwd
		default:
			pl.block(CodeInvalid, "project dir %s records cwd %s, which does not match its name; cannot tell its real path", d.Dir, d.OriginalCwd)
			pr.From = d.OriginalCwd
		}
		var ok bool
		if pr.To, ok = slug.Rewrite(pr.From, from, to); !ok {
			pl.block(CodeInvalid, "project dir %s path %s is not within FROM %s", d.Dir, pr.From, from)
		}
		if err := slug.CheckLength(pr.ToSlug); err != nil {
			pl.block(CodeInvalid, "%s: %v", pr.To, err)
		}
		dst := filepath.Join(req.Layout.ProjectsDir(), pr.ToSlug)
		if !sameFile(d.Dir, dst) {
			isDir, err := checkDestOwner(pl, dst, pr.To)
			if err != nil {
				return err
			}
			if isDir {
				if pr.Conflicts, err = dirConflicts(d.Dir, dst, from, to); err != nil {
					return err
				}
			}
		}
		if len(pr.Conflicts) > 0 {
			pl.block(CodeConflict, "%s already holds %d conflicting file(s)", dst, len(pr.Conflicts))
		}
		pl.Pairs = append(pl.Pairs, pr)
	}

	overlapBlockers(pl, req.Layout.ProjectsDir())
	keyMoves(pl, claudeJSON)

	recs, err := claudestate.LoadRunRecords(req.Layout)
	if err != nil {
		return err
	}
	liveBlockers(pl, guard.LiveInside(recs, p, from))
	return nil
}

// insideFrom reports whether to is from or beneath it, also through an
// existing ancestor of to that is the same directory as from (case variants
// on a case-insensitive filesystem).
func insideFrom(to, from string) bool {
	if slug.Within(to, from) {
		return true
	}
	for d := filepath.Dir(to); ; d = filepath.Dir(d) {
		if sameFile(d, from) {
			return true
		}
		if d == filepath.Dir(d) {
			return false
		}
	}
}

// checkFolderMove validates renaming from to to on disk.
func checkFolderMove(pl *Plan, from, to string) error {
	info, err := os.Stat(from)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		pl.block(CodeInvalid, "FROM %s does not exist (use --no-mv if it was already moved)", from)
	case err != nil:
		return err
	case !info.IsDir():
		pl.block(CodeInvalid, "FROM %s is not a directory", from)
	}
	if _, err := os.Lstat(to); err == nil {
		if !sameFile(from, to) { // a case-only rename sees from itself
			pl.block(CodeInvalid, "TO %s already exists", to)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(to)
	pi, err := os.Stat(parent)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		pl.block(CodeInvalid, "parent of TO %s does not exist", parent)
	case err != nil:
		return err
	case !pi.IsDir():
		pl.block(CodeInvalid, "parent of TO %s is not a directory", parent)
	}
	return nil
}

// dirConflicts lists destination paths under dst that copying src there
// would overwrite with different content. A file is not a conflict when it
// equals the source as is or, for .jsonl, the source after the cwd rewrite.
func dirConflicts(src, dst, from, to string) ([]string, error) {
	out := []string{}
	if _, err := os.Lstat(dst); errors.Is(err, fs.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return nil, err
	}
	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		target := filepath.Join(dst, rel)
		ti, err := os.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			if !ti.IsDir() {
				out = append(out, target)
				return filepath.SkipDir
			}
			return nil
		case d.Type().IsRegular() && ti.Mode().IsRegular():
			same, err := sameContent(path, target, from, to)
			if err != nil {
				return err
			}
			if !same {
				out = append(out, target)
			}
		default:
			out = append(out, target)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.Strings(out)
	return out, nil
}

func sameContent(src, dst, from, to string) (bool, error) {
	want, err := fileHash(dst, nil)
	if err != nil {
		return false, err
	}
	got, err := fileHash(src, nil)
	if err != nil {
		return false, err
	}
	if bytes.Equal(got, want) {
		return true, nil
	}
	if !strings.HasSuffix(src, ".jsonl") {
		return false, nil
	}
	got, err = fileHash(src, func(r io.Reader, w io.Writer) error {
		_, err := jsonedit.RewriteStream(r, w, "cwd", func(v string) (string, bool) {
			return slug.Rewrite(v, from, to)
		})
		return err
	})
	if err != nil {
		return false, err
	}
	return bytes.Equal(got, want), nil
}

// fileHash returns the sha256 of path, optionally passed through transform.
func fileHash(path string, transform func(io.Reader, io.Writer) error) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if transform != nil {
		err = transform(f, h)
	} else {
		_, err = io.Copy(h, f)
	}
	if err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}

// keyMoves re-keys .projects entries for FROM and its descendants (prefix
// FROM/ only, so siblings like FROM-bar are untouched) and blocks on keys
// that already exist at the destination.
func keyMoves(pl *Plan, claudeJSON []byte) {
	if claudeJSON == nil {
		return
	}
	var doc struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal(claudeJSON, &doc); err != nil {
		pl.block(CodeInvalid, "cannot parse .claude.json: %v", err)
		return
	}
	for k := range doc.Projects {
		if nk, ok := slug.Rewrite(k, pl.From, pl.To); ok {
			pl.KeyMoves = append(pl.KeyMoves, KeyMove{From: k, To: nk})
		}
	}
	sort.Slice(pl.KeyMoves, func(i, j int) bool { return pl.KeyMoves[i].From < pl.KeyMoves[j].From })
	for _, m := range pl.KeyMoves {
		if _, exists := doc.Projects[m.To]; exists {
			pl.block(CodeConflict, ".claude.json projects already has key %s", m.To)
		}
	}
}

// checkDestOwner blocks when dst exists but is not a directory, or is a slug
// dir owned by a real path other than want (two paths sharing one slug). It
// reports whether dst is an existing directory.
func checkDestOwner(pl *Plan, dst, want string) (bool, error) {
	info, err := os.Lstat(dst)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.IsDir() {
		pl.block(CodeConflict, "destination project dir %s exists and is not a directory", dst)
		return false, nil
	}
	owner, err := claudestate.FirstCwd(dst)
	if err != nil {
		return false, err
	}
	if owner != "" && owner != want {
		pl.block(CodeConflict, "destination project dir %s belongs to %s, not %s", dst, owner, want)
	}
	return true, nil
}

// overlapBlockers blocks when a pair's destination slug dir is the source of
// another pair, which would mix two projects.
func overlapBlockers(pl *Plan, projects string) {
	for i, a := range pl.Pairs {
		dst := filepath.Join(projects, a.ToSlug)
		for j, b := range pl.Pairs {
			if i != j && (a.ToSlug == b.FromSlug || sameFile(dst, filepath.Join(projects, b.FromSlug))) {
				pl.block(CodeConflict, "destination slug %s of %s is the source of %s", a.ToSlug, a.From, b.From)
			}
		}
	}
}
