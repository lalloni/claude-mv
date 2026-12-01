package backup

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"claude-mv/internal/claudestate"
)

// ErrModifiedSinceApply is returned (wrapped in *ModifiedSinceApplyError)
// when paths changed after the apply and force is not set.
var ErrModifiedSinceApply = errors.New("files modified since apply")

// ErrCorruptBackup is returned when a backed-up copy no longer matches the
// digest recorded in the manifest.
var ErrCorruptBackup = errors.New("backup is corrupt")

// ModifiedSinceApplyError lists the paths that changed after the apply.
type ModifiedSinceApplyError struct{ Paths []string }

func (e *ModifiedSinceApplyError) Error() string {
	return fmt.Sprintf("%v (use --force to override): %s", ErrModifiedSinceApply, strings.Join(e.Paths, ", "))
}

// Is makes errors.Is(err, ErrModifiedSinceApply) work.
func (e *ModifiedSinceApplyError) Is(target error) bool { return target == ErrModifiedSinceApply }

// Restore undoes the apply recorded by backup id. Everything that can fail
// is checked before the first change: the manifest exists, every backed-up
// copy matches its digest, nothing was modified since apply (unless force),
// and the folder move can be reversed. Then the folder is renamed back,
// created paths are removed and backed-up paths are put back via a temp
// copy and rename.
func Restore(l claudestate.Layout, id string, force bool) error {
	if err := validID(id); err != nil {
		return err
	}
	m, err := readManifest(l, id)
	if err != nil {
		return fmt.Errorf("backup %s is missing or incomplete: %w", id, err)
	}
	dir := filepath.Join(l.BackupsDir(), id)

	for _, e := range m.Entries {
		if !e.Existed {
			continue
		}
		h, _, _, herr := hashPath(copyOf(dir, e.Path))
		if herr != nil || h != e.SHA256 {
			return fmt.Errorf("%w: copy of %s (backup %s)", ErrCorruptBackup, e.Path, id)
		}
	}

	if m.Applied && !force {
		var changed []string
		for _, e := range m.Entries {
			cur, _, _, herr := hashPath(e.Path)
			if herr != nil {
				if !errors.Is(herr, fs.ErrNotExist) {
					return fmt.Errorf("hash %s: %w", e.Path, herr)
				}
				cur = ""
			}
			if cur != e.AppliedSHA256 {
				changed = append(changed, e.Path)
			}
		}
		if len(changed) > 0 {
			return &ModifiedSinceApplyError{Paths: changed}
		}
	}

	renameBack := false
	if mv := m.FolderMove; mv != nil {
		toExists, from := pathExists(mv.To), pathExists(mv.From)
		switch {
		case toExists && from:
			return fmt.Errorf("cannot rename %s back to %s: destination exists", mv.To, mv.From)
		case toExists:
			renameBack = true
		case !from:
			return fmt.Errorf("neither %s nor %s exists", mv.From, mv.To)
		}
	}

	if renameBack {
		if err := os.Rename(m.FolderMove.To, m.FolderMove.From); err != nil {
			return fmt.Errorf("rename folder back: %w", err)
		}
	}
	for _, e := range m.Entries {
		if !e.Existed {
			if err := os.RemoveAll(e.Path); err != nil {
				return fmt.Errorf("remove %s: %w", e.Path, err)
			}
		}
	}
	for _, e := range m.Entries {
		if e.Existed {
			if err := replace(copyOf(dir, e.Path), e.Path); err != nil {
				return fmt.Errorf("restore %s: %w", e.Path, err)
			}
		}
	}
	return nil
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// replace puts a copy of src at dst. The copy is made next to dst under a
// temporary name and then renamed into place; if dst exists and cannot be
// renamed over directly (a directory, or a type change) it is moved aside
// first and moved back if the final rename fails.
func replace(src, dst string) error {
	parent := filepath.Dir(dst)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}
	tmpDir, err := os.MkdirTemp(parent, "."+filepath.Base(dst)+".restore-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)
	tmp := filepath.Join(tmpDir, "new")
	if err := copyNode(src, tmp); err != nil {
		return err
	}
	cur, err := os.Lstat(dst)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return os.Rename(tmp, dst)
	case err != nil:
		return err
	}
	if nst, serr := os.Lstat(tmp); serr == nil && !cur.IsDir() && !nst.IsDir() {
		return os.Rename(tmp, dst) // atomic replace of a non-directory
	}
	old := filepath.Join(tmpDir, "old")
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Rename(old, dst)
		return err
	}
	return nil
}
