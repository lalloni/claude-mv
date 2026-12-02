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

// RestoreOptions tune RestoreWith.
type RestoreOptions struct {
	// Force skips the modified-since-apply check and, for a shared file
	// whose logical undo is impossible, restores it byte-for-byte from the
	// backup (reported in RestoreReport.ByteRestored).
	Force bool
	// Skip lists paths to leave exactly as they are: not checked, not
	// deleted, not restored.
	Skip []string
	// KeepShared leaves a shared file whose logical undo is impossible as
	// it is (reported in RestoreReport.Notes) instead of refusing or, under
	// Force, byte-restoring it. Apply's in-process rollback sets it.
	KeepShared bool
}

// RestoreReport tells what RestoreWith did with the shared files.
type RestoreReport struct {
	Notes        []string // shared files left as they are, and why
	ByteRestored []string // shared files byte-restored under Force, and why
}

// Restore is RestoreWith with only Force set, discarding the report. Callers
// that use force should call RestoreWith to learn about byte-restored files.
func Restore(l claudestate.Layout, id string, force bool) error {
	return RestoreSkipping(l, id, force, nil)
}

// RestoreSkipping is RestoreWith with Force and Skip set, discarding the
// report.
func RestoreSkipping(l claudestate.Layout, id string, force bool, skip []string) error {
	_, err := RestoreWith(l, id, RestoreOptions{Force: force, Skip: skip})
	return err
}

// RestoreWith undoes the apply recorded by backup id. Everything that can
// fail is checked before the first change: the manifest exists, every
// backed-up copy matches its digest, nothing was modified since apply
// (unless Force), the shared files can be undone, and the folder move can
// be reversed. Then the folder is renamed back, created paths are removed
// and backed-up paths are put back via a temp copy and rename.
//
// The shared files (volatile entries: ~/.claude.json, history.jsonl) are
// undone logically on their current content instead: only the keys or
// lines apply changed are reversed, so edits made since by other Claude
// windows survive. A shared file apply never wrote is left alone. If the
// logical undo is impossible (the file was rewritten, keys are ambiguous)
// RestoreWith refuses with *SharedUndoError, unless Force (byte-restore,
// reported) or KeepShared (left as is, reported).
func RestoreWith(l claudestate.Layout, id string, o RestoreOptions) (*RestoreReport, error) {
	rep, err := restoreWith(l, id, o)
	if rep == nil {
		rep = &RestoreReport{}
	}
	return rep, err
}

func restoreWith(l claudestate.Layout, id string, o RestoreOptions) (*RestoreReport, error) {
	force, skip := o.Force, o.Skip
	rep := &RestoreReport{}
	if err := validID(id); err != nil {
		return rep, err
	}
	m, err := readManifest(l, id)
	if err != nil {
		return rep, fmt.Errorf("backup %s is missing or incomplete: %w", id, err)
	}
	dir := filepath.Join(l.BackupsDir(), id)
	for _, e := range m.Entries {
		if !cleanAbs(e.Path) {
			return rep, fmt.Errorf("%w: bad path %q in manifest", ErrCorruptBackup, e.Path)
		}
	}
	skipSet := map[string]bool{}
	for _, p := range skip {
		skipSet[filepath.Clean(p)] = true
	}
	kept := m.Entries[:0:0]
	for _, e := range m.Entries {
		if !skipSet[e.Path] {
			kept = append(kept, e)
		}
	}
	m.Entries = kept
	if mv := m.FolderMove; mv != nil && (!cleanAbs(mv.From) || !cleanAbs(mv.To)) {
		return rep, fmt.Errorf("%w: bad folder move in manifest", ErrCorruptBackup)
	}

	for _, e := range m.Entries {
		if !e.Existed {
			continue
		}
		h, _, _, herr := hashPath(copyOf(dir, e.Path))
		if herr != nil || h != e.SHA256 {
			return rep, fmt.Errorf("%w: copy of %s (backup %s)", ErrCorruptBackup, e.Path, id)
		}
	}

	if !force {
		changed, err := modifiedPaths(m)
		if err != nil {
			return rep, err
		}
		if len(changed) > 0 {
			return rep, &ModifiedSinceApplyError{Paths: changed}
		}
	}

	var shared []sharedPlan
	for _, e := range m.Entries {
		if !e.Existed || !e.Volatile {
			continue
		}
		sp := planShared(m, e)
		if sp.kind == sharedImpossible {
			switch {
			case o.KeepShared:
				rep.Notes = append(rep.Notes, fmt.Sprintf("%s was left as is: %s", e.Path, sp.reason))
				sp.kind = sharedNone
			case force:
				rep.ByteRestored = append(rep.ByteRestored, fmt.Sprintf("%s: %s", e.Path, sp.reason))
			default:
				return rep, &SharedUndoError{Path: e.Path, Reason: sp.reason}
			}
		}
		shared = append(shared, sp)
	}

	renameBack, caseOnly, fromTemp := false, false, false
	if mv := m.FolderMove; mv != nil {
		toExists, from := pathExists(mv.To), pathExists(mv.From)
		switch {
		case !toExists && !from && pathExists(mv.CaseTempPath()):
			// Killed between the two renames of a case-only move.
			fromTemp = true
		case toExists && from && sameFile(mv.To, mv.From):
			// Case-only rename on a case-insensitive filesystem: both names
			// resolve to one directory; rename back unless it already has
			// the original name.
			has, err := hasExactName(mv.From)
			if err != nil {
				return rep, err
			}
			renameBack, caseOnly = !has, true
		case toExists && from:
			return rep, fmt.Errorf("cannot rename %s back to %s: destination exists", mv.To, mv.From)
		case toExists:
			renameBack = true
		case !from:
			return rep, fmt.Errorf("neither %s nor %s (nor %s) exists; if a later move superseded this backup, restore the newer backup first", mv.From, mv.To, mv.CaseTempPath())
		}
	}

	if fromTemp {
		if err := os.Rename(m.FolderMove.CaseTempPath(), m.FolderMove.From); err != nil {
			return rep, fmt.Errorf("rename folder back from %s: %w", m.FolderMove.CaseTempPath(), err)
		}
		if err := syncParents(m.FolderMove.From); err != nil {
			return rep, err
		}
	}
	if renameBack {
		if err := renameFolder(*m.FolderMove, caseOnly); err != nil {
			return rep, fmt.Errorf("rename folder back: %w", err)
		}
		if err := syncParents(m.FolderMove.To, m.FolderMove.From); err != nil {
			return rep, err
		}
	}
	for _, e := range m.Entries {
		if !e.Existed {
			if err := os.RemoveAll(e.Path); err != nil {
				return rep, fmt.Errorf("remove %s: %w", e.Path, err)
			}
			if err := syncParents(e.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return rep, err
			}
		}
	}
	for _, e := range m.Entries {
		if e.Existed && !e.Volatile {
			if err := replace(copyOf(dir, e.Path), e.Path); err != nil {
				return rep, fmt.Errorf("restore %s: %w", e.Path, err)
			}
		}
	}
	for _, sp := range shared {
		if err := undoShared(m, sp, copyOf(dir, sp.e.Path)); err != nil {
			if o.KeepShared {
				rep.Notes = append(rep.Notes, fmt.Sprintf("could not undo %s (%v); it was left as is", sp.e.Path, err))
				continue
			}
			return rep, fmt.Errorf("restore %s: %w", sp.e.Path, err)
		}
	}
	return rep, nil
}

func cleanAbs(p string) bool { return filepath.IsAbs(p) && filepath.Clean(p) == p }

func syncParents(paths ...string) error {
	for _, p := range paths {
		if err := syncDir(filepath.Dir(p)); err != nil {
			return err
		}
	}
	return nil
}

// modifiedPaths lists entries whose current state is neither the baseline
// (post-apply digest if Applied, else the pre-apply digest) nor already the
// restored state: an existing entry equal to its pre-apply digest or a created
// entry that is absent counts as unchanged, so resuming an interrupted Restore
// works. Without Applied (a crashed apply), created paths that now exist and
// existing paths that differ from the backup are reported; an existing path
// that is missing is not (restoring it loses nothing). Volatile entries are skipped.
func modifiedPaths(m *Manifest) ([]string, error) {
	var changed []string
	for _, e := range m.Entries {
		if e.Volatile {
			continue
		}
		cur, _, _, err := hashPath(e.Path)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				return nil, fmt.Errorf("hash %s: %w", e.Path, err)
			}
			cur = ""
		}
		switch {
		case e.Existed && cur == e.SHA256, !e.Existed && cur == "":
			continue
		case m.Applied && cur == e.AppliedSHA256:
			continue
		case !m.Applied && e.Existed && cur == "":
			continue
		}
		changed = append(changed, e.Path)
	}
	return changed, nil
}

// renameFolder renames mv.To back to mv.From; a case-only rename goes
// through mv.CaseTempPath(), since a case-insensitive filesystem may treat a
// direct rename as a no-op.
func renameFolder(mv FolderMove, caseOnly bool) error {
	if !caseOnly {
		return os.Rename(mv.To, mv.From)
	}
	tmp := mv.CaseTempPath()
	if pathExists(tmp) {
		return fmt.Errorf("temporary name %s is in use", tmp)
	}
	if err := os.Rename(mv.To, tmp); err != nil {
		return fmt.Errorf("via %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, mv.From); err != nil {
		_ = os.Rename(tmp, mv.To)
		return fmt.Errorf("via %s: %w", tmp, err)
	}
	return nil
}

// hasExactName reports whether p's parent directory holds an entry named
// exactly filepath.Base(p), byte-for-byte, regardless of case folding.
func hasExactName(p string) (bool, error) {
	ents, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		return false, err
	}
	base := filepath.Base(p)
	for _, e := range ents {
		if e.Name() == base {
			return true, nil
		}
	}
	return false, nil
}

func sameFile(a, b string) bool {
	ia, err := os.Lstat(a)
	if err != nil {
		return false
	}
	ib, err := os.Lstat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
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
		if err := os.Rename(tmp, dst); err != nil {
			return err
		}
		return syncDir(parent)
	case err != nil:
		return err
	}
	if nst, serr := os.Lstat(tmp); serr == nil && !cur.IsDir() && !nst.IsDir() {
		if err := os.Rename(tmp, dst); err != nil { // atomic replace of a non-directory
			return err
		}
		return syncDir(parent)
	}
	old := filepath.Join(tmpDir, "old")
	if err := os.Rename(dst, old); err != nil {
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Rename(old, dst)
		return err
	}
	return syncDir(parent)
}
