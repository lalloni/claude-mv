package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate"
)

func sum(s string) string { h := sha256.Sum256([]byte(s)); return hex.EncodeToString(h[:]) }

const cjOrig = "{\n  \"projects\": {\n    \"/a\": {\"t\": 1},\n    \"/z\": {}\n  },\n  \"n\": 1\n}\n"
const cjMoved = "{\n  \"projects\": {\n    \"/b\": {\"t\": 1},\n    \"/z\": {}\n  },\n  \"n\": 1\n}\n"

var oldT = time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)

// sharedSetup backs up a .claude.json and a history.jsonl as apply does and
// "applies" /a -> /b to both, recording the undo information.
func sharedSetup(t *testing.T) (b *Backup, cj, hist string) {
	t.Helper()
	l, root := layout(t)
	cj, hist = filepath.Join(root, ".claude.json"), filepath.Join(root, "history.jsonl")
	write(t, cj, cjOrig)
	write(t, hist, "{\"project\":\"/a\"}\n{\"project\":\"/z\"}\n")
	for _, p := range []string{cj, hist} {
		if err := os.Chtimes(p, oldT, oldT); err != nil {
			t.Fatal(err)
		}
	}
	b, err := Create(l, "20261130T174100Z", []string{cj, hist}, nil, nil, []string{cj, hist})
	if err != nil {
		t.Fatal(err)
	}
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	histMoved := "{\"project\":\"/b\"}\n{\"project\":\"/z\"}\n"
	if err := b.RecordHistoryUndo(HistoryUndo{Path: hist, Size: int64(len(histMoved)), SHA256: sum(histMoved),
		Lines: []UndoLine{{Index: 0, Original: []byte("{\"project\":\"/a\"}\n")}}}); err != nil {
		t.Fatal(err)
	}
	write(t, hist, histMoved)
	if err := b.RecordClaudeJSONUndo(ClaudeJSONUndo{Path: cj, Moves: []KeyRename{{From: "/a", To: "/b"}}, Size: int64(len(cjMoved)), SHA256: sum(cjMoved)}); err != nil {
		t.Fatal(err)
	}
	write(t, cj, cjMoved)
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	layouts[b] = l
	return b, cj, hist
}

func restoreOf(t *testing.T, b *Backup, o RestoreOptions) (*RestoreReport, error) {
	t.Helper()
	return RestoreWith(layouts[b], b.ID, o)
}

var layouts = map[*Backup]claudestate.Layout{}

func TestRestoreSharedExactlyAsAppliedIsByteIdentical(t *testing.T) {
	b, cj, hist := sharedSetup(t)
	if _, err := restoreOf(t, b, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if read(t, cj) != cjOrig || read(t, hist) != "{\"project\":\"/a\"}\n{\"project\":\"/z\"}\n" {
		t.Fatalf("got %q / %q", read(t, cj), read(t, hist))
	}
	for _, p := range []string{cj, hist} {
		if st, _ := os.Stat(p); !st.ModTime().Equal(oldT) {
			t.Errorf("%s mtime %v", p, st.ModTime())
		}
	}
}

func TestRestoreSharedKeepsConcurrentEdits(t *testing.T) {
	b, cj, hist := sharedSetup(t)
	// Claude, after the apply: a new project and field, and a history line.
	write(t, cj, strings.Replace(cjMoved, `"n": 1`, `"n": 2, "new": true`, 1))
	cur := read(t, cj)
	write(t, cj, strings.Replace(cur, `"/z": {}`, `"/z": {}, "/other": {"mcp": 1}`, 1))
	appendLine(t, hist, "{\"project\":\"/other\"}\n")
	rep, err := restoreOf(t, b, RestoreOptions{}) // no force needed
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Notes)+len(rep.ByteRestored) != 0 {
		t.Fatalf("report %+v", rep)
	}
	want := strings.Replace(strings.Replace(cjOrig, `"n": 1`, `"n": 2, "new": true`, 1), `"/z": {}`, `"/z": {}, "/other": {"mcp": 1}`, 1)
	if got := read(t, cj); got != want {
		t.Fatalf("cj %q\nwant %q", got, want)
	}
	if got := read(t, hist); got != "{\"project\":\"/a\"}\n{\"project\":\"/z\"}\n{\"project\":\"/other\"}\n" {
		t.Fatalf("history %q", got)
	}
}

func TestRestoreSharedImpossibleRefusesThenForceByteRestores(t *testing.T) {
	b, cj, hist := sharedSetup(t)
	write(t, hist, "{\"project\":\"/compacted\"}\n") // prefix gone
	_, err := restoreOf(t, b, RestoreOptions{})
	var se *SharedUndoError
	if !errors.As(err, &se) || se.Path != hist || !errors.Is(err, ErrSharedUndo) {
		t.Fatalf("err %v", err)
	}
	if read(t, cj) != cjMoved || read(t, hist) != "{\"project\":\"/compacted\"}\n" {
		t.Fatal("refused restore changed something")
	}
	rep, err := restoreOf(t, b, RestoreOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.ByteRestored) != 1 || !strings.Contains(rep.ByteRestored[0], hist) {
		t.Fatalf("report %+v", rep)
	}
	if read(t, hist) != "{\"project\":\"/a\"}\n{\"project\":\"/z\"}\n" || read(t, cj) != cjOrig {
		t.Fatal("not restored")
	}
}

func TestRestoreSharedAmbiguousKeysRefuseAndKeepShared(t *testing.T) {
	b, cj, _ := sharedSetup(t)
	amb := strings.Replace(cjMoved, `"/z": {}`, `"/z": {}, "/a": {}`, 1) // /a re-created
	write(t, cj, amb)
	if _, err := restoreOf(t, b, RestoreOptions{}); !errors.Is(err, ErrSharedUndo) {
		t.Fatalf("err %v", err)
	}
	rep, err := restoreOf(t, b, RestoreOptions{Force: true, KeepShared: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "left as is") || read(t, cj) != amb {
		t.Fatalf("report %+v cj %q", rep, read(t, cj))
	}
}

func TestRestoreSharedWriteNeverLandedLeavesFile(t *testing.T) {
	b, cj, hist := sharedSetup(t)
	// As if killed after recording the undo but before the writes landed,
	// with later Claude edits on top of the originals.
	write(t, cj, strings.Replace(cjOrig, `"n": 1`, `"n": 3`, 1))
	write(t, hist, "{\"project\":\"/a\"}\n{\"project\":\"/z\"}\n{\"late\":1}\n")
	if _, err := restoreOf(t, b, RestoreOptions{}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, cj), `"n": 3`) || !strings.HasSuffix(read(t, hist), "{\"late\":1}\n") {
		t.Fatal("untouched shared files were changed")
	}
}

func TestRecordUndoRequiresVolatileEntry(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a")
	write(t, a, "x")
	b, err := Create(l, "20261130T174100Z", []string{a}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.RecordHistoryUndo(HistoryUndo{Path: a}); err == nil {
		t.Fatal("accepted non-volatile path")
	}
	if err := b.RecordClaudeJSONUndo(ClaudeJSONUndo{Path: filepath.Join(root, "nope")}); err == nil {
		t.Fatal("accepted unknown path")
	}
}

func TestLockIsExclusiveAndReleased(t *testing.T) {
	l, _ := layout(t)
	unlock, err := Lock(l)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Lock(l); !errors.Is(err, ErrLocked) {
		t.Fatalf("second lock: %v", err)
	}
	unlock()
	unlock2, err := Lock(l)
	if err != nil {
		t.Fatalf("after release: %v", err)
	}
	unlock2()
	if ms, err := List(l); err != nil || len(ms) != 0 {
		t.Fatalf("lock file listed as backup: %v %v", ms, err)
	}
}

func appendLine(t *testing.T, p, s string) {
	t.Helper()
	fh, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(s); err != nil {
		t.Fatal(err)
	}
}
