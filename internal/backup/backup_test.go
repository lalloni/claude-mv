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

	b, err := Create(l, "20261130T174100Z", []string{a, d}, []string{c}, nil)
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
	b, err := Create(l, "20261130T174100Z", []string{a}, []string{c}, nil)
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
	b, err := Create(l, "20261130T174100Z", nil, nil, &FolderMove{From: from, To: to})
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
	b, err := Create(l, "20261130T174100Z", nil, nil, &FolderMove{From: from, To: to})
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
		if _, err := Create(l, id, nil, nil, nil); err != nil {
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
	if _, err := Create(l, "20261130T174100Z", []string{filepath.Join(root, "nope")}, nil, nil); err == nil {
		t.Fatal("expected error")
	}
	if exists(filepath.Join(l.BackupsDir(), "20261130T174100Z")) {
		t.Fatal("partial backup left behind")
	}
}
