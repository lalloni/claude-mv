package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"claude-mv/internal/claudestate"
)

func write(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o640); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

func layout(t *testing.T) (claudestate.Layout, string) {
	t.Helper()
	root := t.TempDir()
	return claudestate.Layout{ClaudeDir: filepath.Join(root, ".claude"), ClaudeJSON: filepath.Join(root, ".claude.json")}, root
}

func TestNewIDFormat(t *testing.T) {
	loc := time.FixedZone("x", 3600)
	got := NewID(time.Date(2026, 11, 30, 18, 41, 0, 0, loc))
	if got != "20261130T174100Z" {
		t.Fatalf("got %q", got)
	}
}

func TestRoundTripRestoresFilesAndRemovesCreated(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a.json")
	d := filepath.Join(root, "d")
	c := filepath.Join(root, "new", "c.jsonl")
	write(t, a, "orig-a")
	write(t, filepath.Join(d, "sub", "f.txt"), "orig-f")
	if err := os.Symlink("f.txt", filepath.Join(d, "sub", "link")); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(a, old, old); err != nil {
		t.Fatal(err)
	}

	b, err := Create(l, "20261130T174100Z", []string{a, d}, []string{c}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// simulate apply
	write(t, a, "changed")
	if err := os.RemoveAll(d); err != nil {
		t.Fatal(err)
	}
	write(t, c, "created")
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}

	if err := Restore(l, b.ID, false); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "orig-a" {
		t.Fatal("a not restored")
	}
	st, _ := os.Stat(a)
	if !st.ModTime().Equal(old) {
		t.Fatalf("mtime %v", st.ModTime())
	}
	if read(t, filepath.Join(d, "sub", "f.txt")) != "orig-f" {
		t.Fatal("d not restored")
	}
	if tgt, err := os.Readlink(filepath.Join(d, "sub", "link")); err != nil || tgt != "f.txt" {
		t.Fatalf("symlink %q %v", tgt, err)
	}
	if exists(c) {
		t.Fatal("created file not removed")
	}
}

func applied(t *testing.T) (claudestate.Layout, *Backup, string, string) {
	t.Helper()
	l, root := layout(t)
	a := filepath.Join(root, "a.json")
	c := filepath.Join(root, "c.jsonl")
	write(t, a, "orig-a")
	b, err := Create(l, "20261130T174100Z", []string{a}, []string{c}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, a, "applied-a")
	write(t, c, "applied-c")
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	return l, b, a, c
}

func TestRestoreRefusesWhenModifiedSinceApply(t *testing.T) {
	l, b, a, c := applied(t)
	write(t, c, "user edit")
	err := Restore(l, b.ID, false)
	if !errors.Is(err, ErrModifiedSinceApply) {
		t.Fatalf("err = %v", err)
	}
	var me *ModifiedSinceApplyError
	if !errors.As(err, &me) || len(me.Paths) != 1 || me.Paths[0] != c {
		t.Fatalf("paths = %+v", me)
	}
	if read(t, a) != "applied-a" || read(t, c) != "user edit" {
		t.Fatal("files were touched despite refusal")
	}
}

func TestRestoreForceOverrides(t *testing.T) {
	l, b, a, c := applied(t)
	write(t, c, "user edit")
	if err := Restore(l, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "orig-a" || exists(c) {
		t.Fatal("not restored")
	}
}

func TestRestoreDetectsCorruptBackup(t *testing.T) {
	l, b, a, _ := applied(t)
	cp := filepath.Join(b.Dir, "files", a[1:])
	if err := os.WriteFile(cp, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}
	err := Restore(l, b.ID, true)
	if !errors.Is(err, ErrCorruptBackup) {
		t.Fatalf("err = %v", err)
	}
	if read(t, a) != "applied-a" {
		t.Fatal("current file touched")
	}
}

func TestRestoreRenamesFolderBack(t *testing.T) {
	l, root := layout(t)
	from, to := filepath.Join(root, "from"), filepath.Join(root, "to")
	write(t, filepath.Join(from, "x"), "x")
	b, err := Create(l, "20261130T174100Z", nil, nil, &FolderMove{From: from, To: to}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, false); err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(from, "x")) || exists(to) {
		t.Fatal("folder not renamed back")
	}
}

func TestRestoreFolderBackRefusesWhenOldExists(t *testing.T) {
	l, root := layout(t)
	from, to := filepath.Join(root, "from"), filepath.Join(root, "to")
	write(t, filepath.Join(to, "x"), "x")
	b, err := Create(l, "20261130T174100Z", nil, nil, &FolderMove{From: from, To: to}, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(from, "other"), "o")
	if err := Restore(l, b.ID, false); err == nil {
		t.Fatal("expected error")
	}
	if !exists(filepath.Join(from, "other")) || !exists(filepath.Join(to, "x")) {
		t.Fatal("something was overwritten")
	}
}

func TestIncompleteBackupSkippedAndRefused(t *testing.T) {
	l, _ := layout(t)
	dir := filepath.Join(l.BackupsDir(), "20261130T000000Z", "files")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ms, err := List(l)
	if err != nil || len(ms) != 0 {
		t.Fatalf("ms=%v err=%v", ms, err)
	}
	if err := Restore(l, "20261130T000000Z", true); err == nil {
		t.Fatal("expected error")
	}
	if err := Restore(l, "", true); err == nil {
		t.Fatal("expected error for empty id")
	}
	if err := Restore(l, "../x", true); err == nil {
		t.Fatal("expected error for bad id")
	}
}

func TestListNewestFirst(t *testing.T) {
	l, _ := layout(t)
	for _, id := range []string{"20260101T000000Z", "20261130T174100Z", "20260601T000000Z"} {
		if _, err := Create(l, id, nil, nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	ms, err := List(l)
	if err != nil || len(ms) != 3 {
		t.Fatalf("ms=%v err=%v", ms, err)
	}
	if ms[0].ID != "20261130T174100Z" || ms[1].ID != "20260601T000000Z" || ms[2].ID != "20260101T000000Z" {
		t.Fatalf("order: %v %v %v", ms[0].ID, ms[1].ID, ms[2].ID)
	}
}

func TestCreateRejectsMissingExistingPathAndCleansUp(t *testing.T) {
	l, root := layout(t)
	if _, err := Create(l, "20261130T174100Z", []string{filepath.Join(root, "nope")}, nil, nil, nil); err == nil {
		t.Fatal("expected error")
	}
	if exists(filepath.Join(l.BackupsDir(), "20261130T174100Z")) {
		t.Fatal("partial backup left behind")
	}
}

func TestRestoreWithoutAppliedStillRefusesModifiedWork(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a.json")
	c := filepath.Join(root, "newdir", "c.jsonl")
	write(t, a, "orig-a")
	b, err := Create(l, "20261130T174100Z", []string{a}, []string{c}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	// crashed apply: RecordApplied never ran; user later edited a and made c
	write(t, a, "edited")
	write(t, c, "new session")
	err = Restore(l, b.ID, false)
	var me *ModifiedSinceApplyError
	if !errors.Is(err, ErrModifiedSinceApply) || !errors.As(err, &me) || len(me.Paths) != 2 {
		t.Fatalf("err = %v", err)
	}
	if read(t, a) != "edited" || read(t, c) != "new session" {
		t.Fatal("files touched despite refusal")
	}
	if err := Restore(l, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "orig-a" || exists(c) {
		t.Fatal("force restore failed")
	}
}

func TestRestoreWithoutAppliedUntouchedOrMissingIsFine(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a.json")
	gone := filepath.Join(root, "gone.json")
	write(t, a, "orig-a")
	write(t, gone, "orig-g")
	b, err := Create(l, "20261130T174100Z", []string{a, gone}, []string{filepath.Join(root, "c")}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, false); err != nil {
		t.Fatal(err)
	}
	if read(t, gone) != "orig-g" {
		t.Fatal("gone not restored")
	}
}

func TestManifestHashDescribesStoredCopy(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a.json")
	d := filepath.Join(root, "d")
	write(t, a, "some bytes")
	write(t, filepath.Join(d, "f"), "ff")
	b, err := Create(l, "20261130T174100Z", []string{a, d}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range b.Manifest.Entries {
		h, size, _, err := hashPath(copyOf(b.Dir, e.Path))
		if err != nil || h != e.SHA256 || size != e.Size {
			t.Fatalf("%s: entry %q/%d copy %q/%d err %v", e.Path, e.SHA256, e.Size, h, size, err)
		}
	}
}

func TestDedupeDropsDescendantsPastPrefixSibling(t *testing.T) {
	in := []string{"/p/-Users-p-foo", "/p/-Users-p-foo-bar", "/p/-Users-p-foo/s.jsonl"}
	got := dedupe(in)
	if len(got) != 2 || got[0] != "/p/-Users-p-foo" || got[1] != "/p/-Users-p-foo-bar" {
		t.Fatalf("got %v", got)
	}
	l, root := layout(t)
	foo, bar := filepath.Join(root, "-Users-p-foo"), filepath.Join(root, "-Users-p-foo-bar")
	write(t, filepath.Join(foo, "s.jsonl"), "s")
	write(t, filepath.Join(bar, "t"), "t")
	if _, err := Create(l, "20261130T174100Z", []string{foo, bar, filepath.Join(foo, "s.jsonl")}, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRestoreResumesAfterPartialRestore(t *testing.T) {
	l, root := layout(t)
	a, b2 := filepath.Join(root, "a"), filepath.Join(root, "b")
	d := filepath.Join(root, "d")
	c := filepath.Join(root, "c")
	write(t, a, "orig-a")
	write(t, b2, "orig-b")
	write(t, filepath.Join(d, "f"), "orig-d")
	bk, err := Create(l, "20261130T174100Z", []string{a, b2, d}, []string{c}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	write(t, a, "x")
	write(t, b2, "y")
	write(t, filepath.Join(d, "f"), "z")
	write(t, c, "c")
	if err := bk.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	// interrupted restore: c removed, a and d restored, b not yet
	_ = os.Remove(c)
	write(t, a, "orig-a")
	write(t, filepath.Join(d, "f"), "orig-d")
	if err := Restore(l, bk.ID, false); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if read(t, b2) != "orig-b" || read(t, a) != "orig-a" || exists(c) {
		t.Fatal("not fully restored")
	}
}

func TestVolatileEntrySkippedInModifiedCheck(t *testing.T) {
	l, root := layout(t)
	cj := filepath.Join(root, ".claude.json")
	a := filepath.Join(root, "a")
	write(t, cj, "orig-cj")
	write(t, a, "orig-a")
	b, err := Create(l, "20261130T174100Z", []string{cj, a}, nil, nil, []string{cj})
	if err != nil {
		t.Fatal(err)
	}
	vol := map[string]bool{}
	for _, e := range b.Manifest.Entries {
		vol[e.Path] = e.Volatile
	}
	if !vol[cj] || vol[a] {
		t.Fatalf("volatile flags %v", vol)
	}
	write(t, cj, "claude rewrote")
	write(t, a, "applied-a")
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	write(t, cj, "claude rewrote again")
	if err := Restore(l, b.ID, false); err != nil {
		t.Fatal(err)
	}
	// A volatile file without an undo record was never written by apply:
	// restore leaves it alone instead of silently reverting other edits.
	if read(t, cj) != "claude rewrote again" || read(t, a) != "orig-a" {
		t.Fatal("wrong restore")
	}
	// non-volatile change still refuses
	write(t, a, "applied-a")
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	write(t, a, "user edit")
	if err := Restore(l, b.ID, false); !errors.Is(err, ErrModifiedSinceApply) {
		t.Fatalf("err = %v", err)
	}
	if _, err := Create(l, "20261130T174101Z", []string{a}, nil, nil, []string{cj}); err == nil {
		t.Fatal("volatile path outside existing should error")
	}
}

func TestRestoreRejectsTamperedManifestPaths(t *testing.T) {
	l, root := layout(t)
	a := filepath.Join(root, "a")
	write(t, a, "a")
	b, err := Create(l, "20261130T174100Z", []string{a}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	b.Manifest.Entries[0].Path = root + "/x/../a"
	if err := b.writeManifest(); err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, true); !errors.Is(err, ErrCorruptBackup) {
		t.Fatalf("err = %v", err)
	}
	b.Manifest.Entries[0].Path = "relative/a"
	if err := b.writeManifest(); err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, true); !errors.Is(err, ErrCorruptBackup) {
		t.Fatalf("err = %v", err)
	}
}

// names lists the entry names of dir as stored on disk (real case).
func names(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	write(t, filepath.Join(dir, "probe"), "")
	defer os.Remove(filepath.Join(dir, "probe"))
	return exists(filepath.Join(dir, "PROBE"))
}

func TestRestoreRenamesCaseOnlyFolderBack(t *testing.T) {
	l, root := layout(t)
	work := filepath.Join(root, "work")
	write(t, filepath.Join(work, "Foo", "x"), "x")
	if !caseInsensitive(t, work) {
		t.Skip("filesystem is case-sensitive")
	}
	from, to := filepath.Join(work, "Foo"), filepath.Join(work, "foo")
	mv := &FolderMove{From: from, To: to}

	// Not renamed yet (crash before the rename): restore leaves it alone.
	b, err := Create(l, "20261130T174100Z", nil, nil, mv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := names(t, work); len(got) != 1 || got[0] != "Foo" {
		t.Fatalf("names %v", got)
	}

	// Renamed: restore brings back the original case.
	if err := os.Rename(from, filepath.Join(work, "tmp")); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(work, "tmp"), to); err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, true); err != nil {
		t.Fatal(err)
	}
	if got := names(t, work); len(got) != 1 || got[0] != "Foo" {
		t.Fatalf("names %v", got)
	}
	if read(t, filepath.Join(from, "x")) != "x" {
		t.Fatal("content lost")
	}
}

func TestRestoreSkippingLeavesSkippedPaths(t *testing.T) {
	l, root := layout(t)
	a, s := filepath.Join(root, "a"), filepath.Join(root, "s")
	c, sc := filepath.Join(root, "c"), filepath.Join(root, "sc")
	write(t, a, "orig-a")
	write(t, s, "orig-s")
	b, err := Create(l, "20261130T174100Z", []string{a, s}, []string{c, sc}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	write(t, a, "changed-a")
	write(t, s, "changed-s")
	write(t, c, "created-c")
	write(t, sc, "created-sc")

	// Without force, a skipped path is not part of the modification check.
	if err := RestoreSkipping(l, b.ID, false, []string{s, sc}); !errors.Is(err, ErrModifiedSinceApply) {
		t.Fatalf("err %v", err)
	}
	if err := RestoreSkipping(l, b.ID, true, []string{s, sc}); err != nil {
		t.Fatal(err)
	}
	if read(t, a) != "orig-a" || exists(c) {
		t.Fatal("unskipped paths not restored")
	}
	if read(t, s) != "changed-s" || read(t, sc) != "created-sc" {
		t.Fatal("skipped paths touched")
	}
}

func TestRestoreSkippingIgnoresOnlySkippedInCheck(t *testing.T) {
	l, root := layout(t)
	s := filepath.Join(root, "s")
	write(t, s, "orig")
	b, err := Create(l, "20261130T174100Z", []string{s}, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.RecordApplied(); err != nil {
		t.Fatal(err)
	}
	write(t, s, "user work")
	if err := RestoreSkipping(l, b.ID, false, []string{s}); err != nil {
		t.Fatal(err)
	}
	if read(t, s) != "user work" {
		t.Fatal("skipped path restored")
	}
}

func TestRestoreRecognizesCaseRenameTempName(t *testing.T) {
	l, root := layout(t)
	work := filepath.Join(root, "work")
	mv := FolderMove{From: filepath.Join(work, "Foo"), To: filepath.Join(work, "foo")}
	if got, want := mv.CaseTempPath(), filepath.Join(work, ".foo.claude-mv-case"); got != want {
		t.Fatalf("temp %s want %s", got, want)
	}
	// Killed between the two renames of a case-only move: only the temp exists.
	write(t, filepath.Join(mv.CaseTempPath(), "x"), "x")
	b, err := Create(l, "20261130T174100Z", nil, nil, &mv, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := Restore(l, b.ID, false); err != nil {
		t.Fatal(err)
	}
	if got := names(t, work); len(got) != 1 || got[0] != "Foo" {
		t.Fatalf("names %v", got)
	}
}
