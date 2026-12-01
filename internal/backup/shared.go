package backup

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"

	"claude-mv/internal/jsonedit"
)

// Shared files are the volatile entries that other Claude windows write
// while claude-mv runs and afterwards: ~/.claude.json and history.jsonl.
// Restore never puts them back byte-for-byte on its own; it reverses only
// what apply changed, using the undo records below, so unrelated edits made
// since survive.

// KeyRename is one ~/.claude.json "projects" key apply renamed.
type KeyRename struct{ From, To string }

// ClaudeJSONUndo describes what apply wrote to a ~/.claude.json entry.
// It is recorded before the write lands.
type ClaudeJSONUndo struct {
	Path   string
	Moves  []KeyRename
	Size   int64
	SHA256 string // of the bytes apply wrote
}

// UndoLine is a history line apply rewrote: its 0-based index and original
// bytes (line ending included).
type UndoLine struct {
	Index    int
	Original []byte
}

// HistoryUndo describes what apply wrote to history.jsonl. It is recorded
// before the write lands.
type HistoryUndo struct {
	Path   string
	Size   int64  // bytes apply wrote (later appends follow them)
	SHA256 string // of those bytes
	Lines  []UndoLine
}

// RecordClaudeJSONUndo stores u in the manifest (durably) before apply
// replaces u.Path.
func (b *Backup) RecordClaudeJSONUndo(u ClaudeJSONUndo) error {
	if !b.sharedEntry(u.Path) {
		return fmt.Errorf("%s is not a backed-up volatile path", u.Path)
	}
	b.Manifest.ClaudeJSON = &u
	return b.writeManifest()
}

// RecordHistoryUndo stores u in the manifest (durably) before apply replaces
// u.Path.
func (b *Backup) RecordHistoryUndo(u HistoryUndo) error {
	if !b.sharedEntry(u.Path) {
		return fmt.Errorf("%s is not a backed-up volatile path", u.Path)
	}
	b.Manifest.History = &u
	return b.writeManifest()
}

func (b *Backup) sharedEntry(p string) bool {
	for _, e := range b.Manifest.Entries {
		if e.Path == p && e.Existed && e.Volatile {
			return true
		}
	}
	return false
}

// ErrSharedUndo is returned (wrapped in *SharedUndoError) when a shared file
// cannot be undone logically and neither force nor KeepShared is set.
var ErrSharedUndo = errors.New("cannot undo the changes to a shared file")

// SharedUndoError names the shared file and why its undo is impossible.
type SharedUndoError struct{ Path, Reason string }

func (e *SharedUndoError) Error() string {
	return fmt.Sprintf("%v %s: %s (use --force to restore it byte-for-byte from the backup, losing every change made to it since the apply)", ErrSharedUndo, e.Path, e.Reason)
}

// Is makes errors.Is(err, ErrSharedUndo) work.
func (e *SharedUndoError) Is(target error) bool { return target == ErrSharedUndo }

type sharedKind int

const (
	sharedNone       sharedKind = iota // nothing of apply's to undo
	sharedLogical                      // reverse apply's changes in the current file
	sharedBytes                        // current file is exactly what apply wrote: put the copy back
	sharedImpossible                   // neither: see reason
)

type sharedPlan struct {
	e      Entry
	kind   sharedKind
	reason string
}

// planShared decides what to do with the volatile entry e.
func planShared(m *Manifest, e Entry) sharedPlan {
	sp := sharedPlan{e: e}
	switch {
	case m.ClaudeJSON != nil && m.ClaudeJSON.Path == e.Path:
		sp.kind, sp.reason = planClaudeJSON(m.ClaudeJSON)
	case m.History != nil && m.History.Path == e.Path:
		sp.kind, sp.reason = planHistory(m.History, e)
	default:
		sp.kind = sharedNone // apply never wrote it
	}
	return sp
}

func planClaudeJSON(u *ClaudeJSONUndo) (sharedKind, string) {
	cur, err := os.ReadFile(u.Path)
	if err != nil {
		return sharedImpossible, fmt.Sprintf("cannot read it: %v", err)
	}
	sum := sha256.Sum256(cur)
	if int64(len(cur)) == u.Size && hex.EncodeToString(sum[:]) == u.SHA256 {
		return sharedBytes, ""
	}
	keys, err := jsonedit.MemberKeys(cur, "projects")
	if err != nil {
		return sharedImpossible, fmt.Sprintf("it is no longer valid: %v", err)
	}
	moved, orig := true, true
	for _, mv := range u.Moves {
		moved = moved && keys[mv.To] == 1 && keys[mv.From] == 0
		orig = orig && keys[mv.From] == 1 && keys[mv.To] == 0
	}
	switch {
	case moved:
		if _, err := jsonedit.RenameKeys(cur, "projects", reverseMoves(u.Moves)); err != nil {
			return sharedImpossible, err.Error()
		}
		return sharedLogical, ""
	case orig:
		return sharedNone, "" // apply's write never landed
	}
	return sharedImpossible, "its projects keys are neither the moved set nor the original set"
}

func reverseMoves(ms []KeyRename) map[string]string {
	out := map[string]string{}
	for _, m := range ms {
		out[m.To] = m.From
	}
	return out
}

func planHistory(u *HistoryUndo, e Entry) (sharedKind, string) {
	ok, err := hasPrefix(u.Path, u.Size, u.SHA256)
	if err != nil {
		return sharedImpossible, fmt.Sprintf("cannot read it: %v", err)
	}
	if ok {
		return sharedLogical, ""
	}
	if ok, err := hasPrefix(u.Path, e.Size, e.SHA256); err == nil && ok {
		return sharedNone, "" // apply's write never landed
	}
	return sharedImpossible, "it no longer starts with what apply wrote (another program rewrote it)"
}

// hasPrefix reports whether path's first size bytes hash to sum.
func hasPrefix(path string, size int64, sum string) (bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return false, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, size))
	if err != nil {
		return false, err
	}
	return n == size && hex.EncodeToString(h.Sum(nil)) == sum, nil
}

// undoShared executes sp. copyPath is the backed-up original.
func undoShared(m *Manifest, sp sharedPlan, copyPath string) error {
	switch sp.kind {
	case sharedNone:
		return nil
	case sharedBytes, sharedImpossible: // impossible only reaches here under force
		return replace(copyPath, sp.e.Path)
	}
	if m.ClaudeJSON != nil && m.ClaudeJSON.Path == sp.e.Path {
		return undoClaudeJSON(m.ClaudeJSON)
	}
	return undoHistory(m.History, sp.e, copyPath)
}

func undoClaudeJSON(u *ClaudeJSONUndo) error {
	cur, err := os.ReadFile(u.Path)
	if err != nil {
		return err
	}
	st, err := os.Stat(u.Path)
	if err != nil {
		return err
	}
	out, err := jsonedit.RenameKeys(cur, "projects", reverseMoves(u.Moves))
	if err != nil {
		return err
	}
	return jsonedit.AtomicWriteFile(u.Path, out, st.Mode().Perm())
}

// undoHistory gives the lines apply changed their original bytes back on
// the current file, keeping every other line (including appends). When
// nothing was appended the result equals the original, and its mtime is
// restored too.
func undoHistory(u *HistoryUndo, e Entry, copyPath string) error {
	if ok, err := hasPrefix(u.Path, u.Size, u.SHA256); err != nil {
		return err
	} else if !ok {
		return fmt.Errorf("%s changed while being restored", u.Path)
	}
	orig := map[int][]byte{}
	for _, l := range u.Lines {
		orig[l.Index] = l.Original
	}
	r, err := jsonedit.RewriteLive(u.Path, func(i int, line []byte) ([]byte, bool) {
		if o, ok := orig[i]; ok && !bytes.Equal(o, line) {
			return o, true
		}
		return line, false
	}, jsonedit.LiveOptions{})
	if err != nil {
		return err
	}
	if r.Consumed == u.Size && r.Size == e.Size {
		if st, err := os.Lstat(copyPath); err == nil {
			return os.Chtimes(u.Path, st.ModTime(), st.ModTime())
		}
	}
	return nil
}
