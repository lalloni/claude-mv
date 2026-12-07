package apply

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// beforeRemoveDir is a test hook run before each source slug dir is checked
// and removed (see SetBeforeRemoveDir in export_test.go).
var beforeRemoveDir func(path string)

const reasonCaseOnly = "same directory as the destination, or differs from it only in case (case-only rename)"

// SourceKept is a source slug dir that directory mode's remove_sources kept
// in place, and why.
type SourceKept struct {
	Slug   string `json:"slug"`
	Reason string `json:"reason"`
}

// removeSourceDirs is remove_sources in directory mode: after verify, it
// removes each of the plan's source slug dirs (root and descendants, nothing
// else) once keepReason finds no reason to keep it, so no stale copy of the
// sessions remains. The backup holds the originals; RecordApplied after the
// step records them as gone, so restore recreates them. A dir that fails a
// check is kept and reported in Result.SourceDirsKept; only an I/O error
// while removing (or an interrupt between pairs) fails the step, which rolls
// the whole apply back.
func (a *applier) removeSourceDirs() error {
	for _, sc := range a.slugs {
		if beforeRemoveDir != nil {
			beforeRemoveDir(sc.src)
		}
		if a.interrupted() {
			return ErrInterrupted
		}
		if reason := a.keepReason(sc); reason != "" {
			a.res.SourceDirsKept = append(a.res.SourceDirsKept, SourceKept{Slug: filepath.Base(sc.src), Reason: reason})
			continue
		}
		if err := os.RemoveAll(sc.src); err != nil {
			return fmt.Errorf("remove %s: %w", sc.src, err)
		}
		a.res.SourceDirsRemoved++
		if err := syncDir(filepath.Dir(sc.src)); err != nil {
			return err
		}
	}
	return nil
}

// keepReason returns why the source slug dir of sc must not be removed, or
// "" when it may: it is a real directory (not a symlink) directly under the
// projects dir, it is neither its own destination nor any other pair's
// (same file, or the same path ignoring case), and its destination holds
// everything that is in it (verifyTreeCovers).
func (a *applier) keepReason(sc slugCopy) string {
	if sc.sameDir {
		return reasonCaseOnly
	}
	projects := filepath.Clean(a.l.ProjectsDir())
	if filepath.Dir(sc.src) != projects {
		return "not directly under " + projects
	}
	st, err := os.Lstat(sc.src)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "no longer exists"
	case err != nil:
		return fmt.Sprintf("cannot inspect it: %v", err)
	case st.Mode()&fs.ModeSymlink != 0:
		return "is a symlink"
	case !st.IsDir():
		return "is not a directory"
	}
	for _, o := range a.slugs {
		if strings.EqualFold(sc.src, o.dst) || sameFile(sc.src, o.dst) {
			if o.dst == sc.dst {
				return reasonCaseOnly
			}
			return "is also the destination of " + filepath.Base(o.src)
		}
	}
	if err := verifyTreeCovers(sc.src, sc.dst); err != nil {
		return "destination incomplete: " + err.Error()
	}
	return ""
}

// verifyTreeCovers checks that dst holds every entry of src at the same
// relative path: regular files byte-identical (sha256), except .jsonl files,
// which only need the same number of lines (copy_slugs rewrote their cwd);
// directories present as directories; symlinks present as symlinks with the
// same target. Extra entries in dst are fine. Symlinks are never followed.
// The error names the first missing or mismatched relative path.
func verifyTreeCovers(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		si, err := d.Info()
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		target := filepath.Join(dst, rel)
		ti, err := os.Lstat(target)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%s is missing at the destination", rel)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		sm, tm := si.Mode(), ti.Mode()
		switch {
		case sm&fs.ModeSymlink != 0:
			if tm&fs.ModeSymlink == 0 {
				return fmt.Errorf("%s is not a symlink at the destination", rel)
			}
			sl, err := os.Readlink(p)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			tl, err := os.Readlink(target)
			if err != nil {
				return fmt.Errorf("%s: %w", rel, err)
			}
			if sl != tl {
				return fmt.Errorf("%s points to %q at the destination, want %q", rel, tl, sl)
			}
		case sm.IsDir():
			if !tm.IsDir() {
				return fmt.Errorf("%s is not a directory at the destination", rel)
			}
		case sm.IsRegular():
			if !tm.IsRegular() {
				return fmt.Errorf("%s is not a regular file at the destination", rel)
			}
			return sameFileContent(rel, p, target)
		default:
			return fmt.Errorf("%s: unsupported file type", rel)
		}
		return nil
	})
}

// sameFileContent compares two regular files: .jsonl by line count, any
// other file by sha256.
func sameFileContent(rel, src, dst string) error {
	if strings.HasSuffix(src, ".jsonl") {
		ss, err := statFile(src)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		ts, err := statFile(dst)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if ss.lines != ts.lines {
			return fmt.Errorf("%s has %d lines at the destination, want %d", rel, ts.lines, ss.lines)
		}
		return nil
	}
	sh, err := sha256File(src)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	th, err := sha256File(dst)
	if err != nil {
		return fmt.Errorf("%s: %w", rel, err)
	}
	if !bytes.Equal(sh, th) {
		return fmt.Errorf("%s differs at the destination", rel)
	}
	return nil
}

func sha256File(p string) ([]byte, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return nil, err
	}
	return h.Sum(nil), nil
}
