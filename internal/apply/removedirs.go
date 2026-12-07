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
	"reflect"
	"strings"
	"syscall"
)

// beforeRemoveDir is a test hook run before each source slug dir is checked
// and removed (see SetBeforeRemoveDir in export_test.go).
var beforeRemoveDir func(path string)

// beforeFinalCheck is a test hook run after the slow checks of a source slug
// dir passed (verifyTreeCovers) and right before the last check that it is
// unchanged and its removal (see SetBeforeFinalCheck in export_test.go).
var beforeFinalCheck func(path string)

// reasonSourceChanged keeps a source slug dir that differs from what
// copy_slugs read: its destination may not hold the newer content.
const reasonSourceChanged = "source changed after copy"

// srcStat is what copy_slugs saw of one source entry when it copied it.
// dev, ino and ctime come from the platform's stat when available (darwin,
// linux); they catch a file replaced by another of the same size and an
// mtime restored with touch -r.
type srcStat struct {
	typ        fs.FileMode // type bits only
	dev, ino   uint64
	size       int64 // not for directories
	mtime      int64 // UnixNano; not for directories
	ctime      int64 // UnixNano; not for directories
	hasSysStat bool
}

func statOf(info fs.FileInfo) srcStat {
	s := srcStat{typ: info.Mode().Type()}
	st, ok := info.Sys().(*syscall.Stat_t)
	if ok {
		s.hasSysStat = true
		s.dev, s.ino = uint64(st.Dev), st.Ino // Dev is int32 on darwin, uint64 on linux
	}
	if !info.IsDir() {
		s.size, s.mtime = info.Size(), info.ModTime().UnixNano()
		if ok {
			s.ctime = ctimeOf(st)
		}
	}
	return s
}

// ctimeOf reads the status-change time of st; the field is Ctimespec on
// darwin and Ctim on linux, so it is looked up by name (no build tags).
// It returns 0 when neither exists.
func ctimeOf(st *syscall.Stat_t) int64 {
	v := reflect.ValueOf(st).Elem()
	for _, name := range []string{"Ctim", "Ctimespec"} {
		if f := v.FieldByName(name); f.IsValid() {
			if ts, ok := f.Interface().(syscall.Timespec); ok {
				return ts.Nano()
			}
		}
	}
	return 0
}

// recordCopied remembers a source entry as copy_slugs saw it, before reading
// it.
func (a *applier) recordCopied(path string, info fs.FileInfo) {
	if a.copied == nil {
		a.copied = map[string]srcStat{}
	}
	a.copied[path] = statOf(info)
}

// sourceUnchanged reports whether the tree at src is exactly what copy_slugs
// recorded: the same entries (none new, none missing) with the same type,
// device and inode and, for non-directories, the same size, mtime and
// ctime. It only stats, so it is cheap enough to run right before removal.
func (a *applier) sourceUnchanged(src string) bool {
	seen := 0
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if rec, ok := a.copied[p]; !ok || rec != statOf(info) {
			return errChanged
		}
		seen++
		return nil
	})
	if err != nil {
		return false
	}
	recorded := 0
	for p := range a.copied {
		if p == src || strings.HasPrefix(p, src+string(filepath.Separator)) {
			recorded++
		}
	}
	return seen == recorded
}

var errChanged = errors.New("changed")

// SourceKept is a source slug dir that directory mode's remove_sources kept
// in place, and why.
type SourceKept struct {
	Slug   string `json:"slug"`
	Reason string `json:"reason"`
}

// removeSourceDirs is remove_sources in directory mode: after verify, it
// removes each of the plan's source slug dirs (root and descendants, nothing
// else) once keepReason finds no reason to keep it, so no stale copy of the
// sessions remains. A source that is the same directory as its destination
// (a case-only rename on a case-insensitive filesystem) is skipped silently:
// nothing stale remains. The backup holds the originals; RecordApplied after
// each removal records it as gone, so a restore after a crash between pairs
// needs no --force and recreates them. A dir that fails a check is kept and
// reported in Result.SourceDirsKept; only an I/O error while removing (or an
// interrupt between pairs) fails the step, which rolls the whole apply back.
func (a *applier) removeSourceDirs() error {
	for _, sc := range a.slugs {
		if beforeRemoveDir != nil {
			beforeRemoveDir(sc.src)
		}
		if a.interrupted() {
			return ErrInterrupted
		}
		if sc.sameDir || sameFile(sc.src, sc.dst) {
			continue
		}
		reason := a.keepReason(sc)
		if reason == "" {
			if beforeFinalCheck != nil {
				beforeFinalCheck(sc.src)
			}
			// Last, right before the removal and after the slow destination
			// check, so a write that landed meanwhile keeps the folder.
			if !a.sourceUnchanged(sc.src) {
				reason = reasonSourceChanged
			}
		}
		if reason != "" {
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
		if err := a.b.RecordApplied(); err != nil {
			return fmt.Errorf("record progress: %w", err)
		}
	}
	return nil
}

// keepReason returns why the source slug dir of sc must not be removed, or
// "" when it may: it is a real directory (not a symlink) directly under the
// projects dir, it is not another pair's destination (os.SameFile), and its
// destination holds everything that is in it (verifyTreeCovers). The caller
// has already skipped a source that is the same directory as its own
// destination, and checks that the source is unchanged since the copy last,
// right before removing it.
func (a *applier) keepReason(sc slugCopy) string {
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
		if sameFile(sc.src, o.dst) {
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
// which need the same number of lines and of non-JSON lines (copy_slugs
// rewrote their cwd);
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

// sameFileContent compares two regular files: .jsonl by line statistics
// (lines and non-JSON lines, as verify does), any other file by sha256.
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
		if ss != ts {
			return fmt.Errorf("%s has %d lines (%d not JSON) at the destination, want %d (%d)", rel, ts.lines, ts.invalid, ss.lines, ss.invalid)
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
