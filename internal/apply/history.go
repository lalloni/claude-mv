package apply

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"

	"claude-mv/internal/backup"
	"claude-mv/internal/jsonedit"
)

// Test seams (set only by tests): beforeCheck runs inside the live history
// rewrite before each growth check; afterRename runs right after the
// rewritten history replaced the file and can fail the step there.
var (
	beforeCheck func(path string)
	afterRename func(path string) error
)

// histWrite records what rewrite_history wrote, for verify.
type histWrite struct {
	wrote bool
	size  int64    // bytes written
	sum   [32]byte // sha256 of the bytes written
	src   lineStats
}

// historyLine reports whether rewrite_history applies to line: every line in
// directory mode, only chosen sessions in session mode.
func (a *applier) historyLine(line []byte) bool {
	if a.chosen == nil {
		return true
	}
	id, ok := jsonedit.StringField(line, "sessionId")
	return ok && a.chosen[id]
}

// rewriteHistory rewrites the project field of history.jsonl while other
// Claude windows may append to it. Just before the result replaces the file
// the changed lines' original bytes are recorded in the backup manifest, so
// both rollback and a later `restore` can reverse exactly those lines.
func (a *applier) rewriteHistory() error {
	if a.history == "" {
		return nil
	}
	var src lineStats
	var undo []backup.UndoLine
	r, err := jsonedit.RewriteLive(a.history, func(i int, line []byte) ([]byte, bool) {
		src.add(line)
		if !a.historyLine(line) {
			return line, false
		}
		out, ok := jsonedit.RewriteField(line, "project", a.rewrite)
		if ok {
			undo = append(undo, backup.UndoLine{Index: i, Original: append([]byte{}, line...)})
		}
		return out, ok
	}, jsonedit.LiveOptions{
		BeforeCheck: beforeCheck,
		BeforeRename: func(r jsonedit.LiveResult) error {
			return a.b.RecordHistoryUndo(backup.HistoryUndo{
				Path: a.history, Size: r.Size, SHA256: hex.EncodeToString(r.SHA256[:]), Lines: undo,
			})
		},
		AfterRename: afterRename,
	})
	if r.Wrote { // even on a later error: verify and the counts must see it
		a.hist = histWrite{wrote: true, size: r.Size, sum: r.SHA256, src: src}
		a.res.HistoryRewrites = r.Changed
	}
	return err
}

// prefixMatches reports whether path starts with the size bytes whose
// sha256 is sum, and returns their line statistics.
func prefixMatches(path string, size int64, sum [32]byte) (bool, lineStats, error) {
	var st lineStats
	f, err := os.Open(path)
	if err != nil {
		return false, st, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = jsonedit.RewriteLines(io.TeeReader(io.LimitReader(f, size), h), io.Discard, func(line []byte) ([]byte, bool) {
		st.add(line)
		return line, false
	})
	if err != nil {
		return false, st, err
	}
	return bytes.Equal(h.Sum(nil), sum[:]), st, nil
}

// verifyHistory re-reads what rewrite_history wrote. Lines appended since
// by other Claude windows are ignored.
func (a *applier) verifyHistory() error {
	if !a.hist.wrote {
		return nil
	}
	ok, st, err := prefixMatches(a.history, a.hist.size, a.hist.sum)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s does not hold what was written", a.history)
	}
	if st != a.hist.src {
		return fmt.Errorf("%s: %d lines (%d not JSON) after rewrite, want %d (%d)", a.history, st.lines, st.invalid, a.hist.src.lines, a.hist.src.invalid)
	}
	return nil
}
