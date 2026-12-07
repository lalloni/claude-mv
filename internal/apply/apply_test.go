package apply_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/claudestate/testfixture"
	"claude-mv/internal/plan"
	"claude-mv/internal/slug"
)

var now = time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)

var allSteps = []string{
	"backup", "copy_slugs", "rewrite_history", "rewrite_run_records",
	"rewrite_claude_json", "rename_folder", "verify", "remove_sources",
}

type deadProc struct{}

func (deadProc) StartTime(int) (string, bool) { return "", false }

func noCheck() error { return nil }

// world is a fixture home plus the real (symlink-resolved) paths in it.
type world struct {
	f                      *testfixture.Fixture
	base                   string // real path of the fixture root
	from, to, sub, sibling string
}

func (w *world) slugDir(p string) string { return w.f.ProjectDir(p) }

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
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

var oldTime = time.Date(2025, 5, 6, 7, 8, 9, 0, time.UTC)

// newDirWorld builds FROM (with a descendant), a sibling sharing FROM's slug
// prefix, and state referencing all of them.
func newDirWorld(t *testing.T) *world {
	t.Helper()
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{f: f, base: base}
	w.from = filepath.Join(base, "work", "proj")
	w.to = filepath.Join(base, "work", "renamed proj")
	w.sub = filepath.Join(w.from, "sub")
	w.sibling = filepath.Join(base, "work", "proj-bar")
	mkdir(t, w.sub)
	mkdir(t, w.sibling)
	f.WriteFile(filepath.Join(w.from, "README"), "hello")

	d := f.AddProject(w.from, "s1", "s2")
	// s2 mentions FROM inside message content: must not be touched.
	f.WriteFile(filepath.Join(d, "s2.jsonl"),
		`{"type":"user","cwd":"`+w.from+`","sessionId":"s2","message":{"role":"user","content":"look at `+w.from+`/x"}}`+"\n"+
			`{"type":"summary","summary":"no cwd here"}`+"\n"+
			`not json at all`+"\n")
	f.WriteFile(filepath.Join(d, "memory", "MEMORY.md"), "remember "+w.from)
	if err := os.Chtimes(filepath.Join(d, "memory", "MEMORY.md"), oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	f.WriteFile(filepath.Join(d, "s1", "subagents", "agent-1.jsonl"), `{"cwd":"`+w.sub+`","x":1}`+"\n")
	f.WriteFile(filepath.Join(d, "s1", "tool-results", "secret.txt"), "private")
	if err := os.Chmod(filepath.Join(d, "s1", "tool-results", "secret.txt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../s2.jsonl", filepath.Join(d, "s1", "link")); err != nil {
		t.Fatal(err)
	}
	f.AddProject(w.sub, "s3")
	f.AddProject(w.sibling, "s9")

	f.AddHistory(w.from, "s1")
	f.AddHistory(w.sub, "s3")
	f.AddHistory(w.sibling, "s9")
	f.AddHistory("/elsewhere", "x")
	f.AddRunRecord(100, "t", "s1", w.from)
	f.AddRunRecord(101, "t", "s9", w.sibling)
	f.AddRunRecord(102, "t", "s3", w.sub)
	f.SetClaudeJSON(w.from, w.sub, w.sibling)
	return w
}

func dirPlan(t *testing.T, w *world, noMv bool) *plan.Plan {
	t.Helper()
	p, err := plan.Build(plan.Request{From: w.from, To: w.to, NoMv: noMv, Layout: w.f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blocked) != 0 {
		t.Fatalf("plan blocked: %+v", p.Blocked)
	}
	return p
}

// newSessionWorld builds FROM with sessions s1 (with sidecar), s2, s3 and an
// existing TO project holding t1.
func newSessionWorld(t *testing.T) *world {
	t.Helper()
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{f: f, base: base}
	w.from = filepath.Join(base, "work", "a")
	w.to = filepath.Join(base, "work", "b")
	mkdir(t, w.from)
	mkdir(t, w.to)
	d := f.AddProject(w.from, "s1", "s2", "s3")
	f.WriteFile(filepath.Join(d, "s1", "subagents", "agent.jsonl"), `{"cwd":"`+w.from+`"}`+"\n")
	if err := os.Symlink("../s3.jsonl", filepath.Join(d, "s1", "link")); err != nil {
		t.Fatal(err)
	}
	f.WriteFile(filepath.Join(d, "memory", "m.md"), "stays")
	f.AddProject(w.to, "t1")
	f.AddHistory(w.from, "s1")
	f.AddHistory(w.from, "s3")
	f.AddHistory(w.to, "t1")
	f.AddRunRecord(200, "t", "s1", w.from)
	f.AddRunRecord(201, "t", "s3", w.from)
	f.SetClaudeJSON(w.from, w.to)
	return w
}

func sessionPlan(t *testing.T, w *world, ids ...string) *plan.Plan {
	t.Helper()
	p, err := plan.Build(plan.Request{From: w.from, To: w.to, SessionIDs: ids, Layout: w.f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Blocked) != 0 {
		t.Fatalf("plan blocked: %+v", p.Blocked)
	}
	return p
}

// node is one snapshot entry.
type node struct {
	Mode  fs.FileMode
	Data  string // file content or symlink target
	MTime int64  // regular files only
}

// snapshot records every path under root (with real on-disk names), except
// claude-mv's own backups.
func snapshot(t *testing.T, root string) map[string]node {
	t.Helper()
	out := map[string]node{}
	skip := filepath.Join(root, ".claude", ".claude-mv")
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == skip {
			return filepath.SkipDir
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		n := node{Mode: info.Mode()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			n.Data, err = os.Readlink(p)
		case info.Mode().IsRegular():
			var b []byte
			b, err = os.ReadFile(p)
			n.Data, n.MTime = string(b), info.ModTime().UnixNano()
		}
		out[rel] = n
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// sameTreeExcept is sameTree ignoring the given relative paths.
func sameTreeExcept(t *testing.T, want, got map[string]node, except ...string) {
	t.Helper()
	w, g := map[string]node{}, map[string]node{}
	for k, v := range want {
		w[k] = v
	}
	for k, v := range got {
		g[k] = v
	}
	for _, e := range except {
		delete(w, e)
		delete(g, e)
	}
	sameTree(t, w, g)
}

func sameTree(t *testing.T, want, got map[string]node) {
	t.Helper()
	var diffs []string
	for k, v := range want {
		g, ok := got[k]
		switch {
		case !ok:
			diffs = append(diffs, "missing "+k)
		case g != v:
			diffs = append(diffs, fmt.Sprintf("changed %s: %+v -> %+v", k, v, g))
		}
	}
	for k := range got {
		if _, ok := want[k]; !ok {
			diffs = append(diffs, "extra "+k)
		}
	}
	if len(diffs) > 0 {
		sort.Strings(diffs)
		t.Fatalf("tree differs:\n%s", strings.Join(diffs, "\n"))
	}
}

// fieldValues returns field of every JSON line of a .jsonl file.
func fieldValues(t *testing.T, p, field string) []string {
	t.Helper()
	var out []string
	sc := bufio.NewScanner(strings.NewReader(readFile(t, p)))
	for sc.Scan() {
		var m map[string]any
		if json.Unmarshal(sc.Bytes(), &m) != nil {
			continue
		}
		if v, ok := m[field].(string); ok {
			out = append(out, v)
		}
	}
	return out
}

func projectKeys(t *testing.T, p string) []string {
	t.Helper()
	var doc struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal([]byte(readFile(t, p)), &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	for k := range doc.Projects {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, what string, got, want any) {
	t.Helper()
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("%s: got %v want %v", what, got, want)
	}
}

func TestApplyDirMovesFolderAndRewritesAllState(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	sib := snapshot(t, w.slugDir(w.sibling))

	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}

	// Folder moved.
	if exists(w.from) || readFile(t, filepath.Join(w.to, "README")) != "hello" {
		t.Fatal("folder not moved")
	}
	newSub := filepath.Join(w.to, "sub")
	nd := w.slugDir(w.to)

	// Session files: top-level cwd rewritten, nothing else.
	eq(t, "s1 cwd", fieldValues(t, filepath.Join(nd, "s1.jsonl"), "cwd"), []string{w.to, w.to})
	s2 := readFile(t, filepath.Join(nd, "s2.jsonl"))
	if !strings.Contains(s2, `"cwd":"`+w.to+`"`) || !strings.Contains(s2, "look at "+w.from+"/x") || !strings.Contains(s2, "not json at all\n") {
		t.Fatalf("s2 rewritten wrongly: %s", s2)
	}
	eq(t, "sidecar cwd", fieldValues(t, filepath.Join(nd, "s1", "subagents", "agent-1.jsonl"), "cwd"), []string{newSub})
	eq(t, "s3 cwd", fieldValues(t, filepath.Join(w.slugDir(newSub), "s3.jsonl"), "cwd"), []string{newSub, newSub})

	// Non-jsonl entries copied verbatim with mode and mtime; symlinks kept.
	mem := filepath.Join(nd, "memory", "MEMORY.md")
	if readFile(t, mem) != "remember "+w.from {
		t.Fatal("memory content changed")
	}
	if st, _ := os.Stat(mem); !st.ModTime().Equal(oldTime) {
		t.Fatalf("memory mtime %v", st.ModTime())
	}
	if st, _ := os.Stat(filepath.Join(nd, "s1", "tool-results", "secret.txt")); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
	if l, err := os.Readlink(filepath.Join(nd, "s1", "link")); err != nil || l != "../s2.jsonl" {
		t.Fatalf("symlink %q %v", l, err)
	}

	// Old slug dirs removed (they are in the backup); sibling untouched.
	if exists(w.slugDir(w.from)) || exists(w.slugDir(w.sub)) {
		t.Fatal("old slug dirs not removed")
	}
	sameTree(t, sib, snapshot(t, w.slugDir(w.sibling)))

	// history.jsonl, run records, .claude.json.
	eq(t, "history", fieldValues(t, w.f.Layout.HistoryPath(), "project"), []string{w.to, newSub, w.sibling, "/elsewhere"})
	rr := func(pid int) string {
		var m map[string]any
		if err := json.Unmarshal([]byte(readFile(t, filepath.Join(w.f.Layout.SessionsDir(), fmt.Sprint(pid)+".json"))), &m); err != nil {
			t.Fatal(err)
		}
		return m["cwd"].(string)
	}
	eq(t, "run records", []string{rr(100), rr(101), rr(102)}, []string{w.to, w.sibling, newSub})
	want := []string{w.sibling, w.to, newSub}
	sort.Strings(want)
	eq(t, "claude.json keys", projectKeys(t, w.f.Layout.ClaudeJSON), want)

	got := *res
	got.BackupID = ""
	wantRes := apply.Result{SlugDirs: 2, SessionFilesWritten: 4, CwdRewrites: 6, HistoryRewrites: 2,
		RunRecordRewrites: 2, KeyMoves: 2, FolderMoved: true, ResumeHint: "cd '" + w.to + "' && claude --resume",
		SourceDirsRemoved: 2, SourceDirsKept: []apply.SourceKept{}}
	if !reflect.DeepEqual(got, wantRes) {
		t.Fatalf("result %+v\nwant %+v", got, wantRes)
	}
	if res.BackupID != backup.NewID(now) {
		t.Fatalf("backup id %q", res.BackupID)
	}
	b, _ := json.Marshal(res)
	for _, k := range []string{`"backup_id"`, `"slug_dirs"`, `"session_files_written"`, `"cwd_rewrites"`, `"history_rewrites"`, `"run_record_rewrites"`, `"key_moves"`, `"folder_moved"`, `"resume_hint"`, `"source_dirs_removed"`, `"source_dirs_kept"`} {
		if !bytes.Contains(b, []byte(k)) {
			t.Errorf("result JSON lacks %s: %s", k, b)
		}
	}
}

func TestApplyNoMvLeavesFolder(t *testing.T) {
	w := newDirWorld(t)
	// The user already renamed the folder.
	if err := os.Rename(w.from, w.to); err != nil {
		t.Fatal(err)
	}
	p := dirPlan(t, w, true)
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if res.FolderMoved || exists(w.from) || !exists(filepath.Join(w.to, "README")) {
		t.Fatalf("folder touched: %+v", res)
	}
	eq(t, "s1 cwd", fieldValues(t, filepath.Join(w.slugDir(w.to), "s1.jsonl"), "cwd"), []string{w.to, w.to})
	if res.KeyMoves != 2 || res.HistoryRewrites != 2 {
		t.Fatalf("state not rewritten: %+v", res)
	}
}

func TestApplyKeepsOldSlugDirInBackup(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	before := snapshot(t, w.slugDir(w.from))
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	// The old slug dir is removed from projects/ but kept in the backup.
	if exists(w.slugDir(w.from)) {
		t.Fatal("old slug dir not removed")
	}
	sameTree(t, before, snapshot(t, filepath.Join(w.f.Layout.BackupsDir(), res.BackupID, "files", w.slugDir(w.from))))
	ms, err := backup.List(w.f.Layout)
	if err != nil || len(ms) != 1 || ms[0].ID != res.BackupID {
		t.Fatalf("backups %+v %v", ms, err)
	}
	m := ms[0]
	if !m.Applied || m.Mode != plan.ModeDir || m.FolderMove == nil || m.FolderMove.From != w.from || m.FolderMove.To != w.to {
		t.Fatalf("manifest %+v", m)
	}
	found := map[string]backup.Entry{}
	for _, e := range m.Entries {
		found[e.Path] = e
	}
	for _, d := range []string{w.slugDir(w.from), w.slugDir(w.sub)} {
		if e, ok := found[d]; !ok || !e.Existed || !e.Dir {
			t.Errorf("old slug dir %s not backed up: %+v", d, e)
		}
	}
	cj, err := filepath.EvalSymlinks(w.f.Layout.ClaudeJSON) // apply backs up the real file
	if err != nil {
		t.Fatal(err)
	}
	if e := found[cj]; !e.Existed || !e.Volatile {
		t.Errorf(".claude.json entry %+v", e)
	}
	if e, ok := found[w.slugDir(w.to)]; !ok || e.Existed {
		t.Errorf("new slug dir should be recorded as created: %+v", e)
	}
}

func TestApplySessionModeMovesOnlyChosen(t *testing.T) {
	w := newSessionWorld(t)
	p := sessionPlan(t, w, "s1", "s2")
	// Claude rewrites .claude.json all the time; session mode ignores it.
	w.f.SetClaudeJSON(w.from, w.to, "/new/window")
	cj := readFile(t, w.f.Layout.ClaudeJSON)
	src, dst := w.slugDir(w.from), w.slugDir(w.to)

	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"s1", "s2"} {
		if exists(filepath.Join(src, id+".jsonl")) {
			t.Errorf("%s not removed from source", id)
		}
		eq(t, id+" cwd", fieldValues(t, filepath.Join(dst, id+".jsonl"), "cwd"), []string{w.to, w.to})
	}
	if exists(filepath.Join(src, "s1")) || !exists(filepath.Join(src, "s3.jsonl")) || !exists(filepath.Join(src, "memory", "m.md")) {
		t.Fatal("source slug dir wrong")
	}
	eq(t, "sidecar", fieldValues(t, filepath.Join(dst, "s1", "subagents", "agent.jsonl"), "cwd"), []string{w.to})
	if l, err := os.Readlink(filepath.Join(dst, "s1", "link")); err != nil || l != "../s3.jsonl" {
		t.Fatalf("symlink %q %v", l, err)
	}
	if !exists(filepath.Join(dst, "t1.jsonl")) || exists(filepath.Join(dst, "memory")) {
		t.Fatal("destination slug dir wrong")
	}
	eq(t, "history", fieldValues(t, w.f.Layout.HistoryPath(), "project"), []string{w.to, w.from, w.to})
	eq(t, "claude.json untouched", readFile(t, w.f.Layout.ClaudeJSON) == cj, true)
	rr := readFile(t, filepath.Join(w.f.Layout.SessionsDir(), "200.json"))
	if !strings.Contains(rr, `"cwd":"`+w.to+`"`) || !strings.Contains(readFile(t, filepath.Join(w.f.Layout.SessionsDir(), "201.json")), `"cwd":"`+w.from+`"`) {
		t.Fatal("run records wrong")
	}
	got := *res
	got.BackupID = ""
	want := apply.Result{SlugDirs: 1, SessionFilesWritten: 3, CwdRewrites: 5, HistoryRewrites: 1,
		RunRecordRewrites: 1, ResumeHint: "cd " + w.to + " && claude --resume", SourceDirsKept: []apply.SourceKept{}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("result %+v\nwant %+v", got, want)
	}
}

func TestApplyRefusesBlockedPlan(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	p.Blocked = append(p.Blocked, plan.Blocked{Code: plan.CodeConflict, Detail: "x"})
	before := snapshot(t, w.base)
	if _, err := applyT(p, w.f.Layout, apply.Faults{}, now); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("err %v", err)
	}
	if _, err := applyT(nil, w.f.Layout, apply.Faults{}, now); err == nil {
		t.Fatal("nil plan accepted")
	}
	sameTree(t, before, snapshot(t, w.base))
	if exists(w.f.Layout.BackupsDir()) {
		t.Fatal("backup taken for a refused plan")
	}
}

func TestApplyAbortsWhenClaudeJSONChanged(t *testing.T) {
	t.Run("before backup", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		w.f.SetClaudeJSON(w.from, w.sub, w.sibling, "/other")
		before := snapshot(t, w.base)
		_, err := applyT(p, w.f.Layout, apply.Faults{}, now)
		if !errors.Is(err, apply.ErrClaudeJSONChanged) {
			t.Fatalf("err %v", err)
		}
		sameTree(t, before, snapshot(t, w.base))
	})
	t.Run("during apply", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		before := snapshot(t, w.base)
		hook := func(step string) error {
			if step == "rewrite_run_records" {
				w.f.SetClaudeJSON(w.from, w.sub, w.sibling, "/other")
			}
			return nil
		}
		_, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
		if !errors.Is(err, apply.ErrClaudeJSONChanged) || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("err %v", err)
		}
		// Apply never wrote .claude.json, so the concurrent edit survives the
		// rollback; everything else is back as it was.
		edited := readFile(t, w.f.Layout.ClaudeJSON)
		if !strings.Contains(edited, `"/other"`) {
			t.Fatalf("concurrent edit lost: %s", edited)
		}
		sameTreeExcept(t, before, snapshot(t, w.base), ".claude.json")
	})
}

// failAt returns a Faults hook failing after step and running edit (if
// any) after editAt.
func failAt(step, editAt string, edit func()) apply.Faults {
	return apply.Faults{After: func(s string) error {
		if s == editAt && edit != nil {
			edit()
		}
		if s == step {
			return errors.New("injected failure")
		}
		return nil
	}}
}

func TestRollbackClaudeJSONLogically(t *testing.T) {
	t.Run("never written: left alone", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		before := snapshot(t, w.base)
		var edited string
		_, err := applyT(p, w.f.Layout, failAt("rewrite_history", "copy_slugs", func() {
			w.f.SetClaudeJSON(w.from, w.sub, w.sibling, "/concurrent")
			edited = readFile(t, w.f.Layout.ClaudeJSON)
		}), now)
		if err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("err %v", err)
		}
		eq(t, ".claude.json", readFile(t, w.f.Layout.ClaudeJSON) == edited, true)
		sameTreeExcept(t, before, snapshot(t, w.base), ".claude.json")
	})
	t.Run("written and unchanged: original bytes", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		before := snapshot(t, w.base)
		_, err := applyT(p, w.f.Layout, failAt("rename_folder", "", nil), now)
		if err == nil || !strings.Contains(err.Error(), "rolled back") {
			t.Fatalf("err %v", err)
		}
		sameTree(t, before, snapshot(t, w.base)) // bytes, mode and mtime
	})
	t.Run("written then changed: re-keyed back, edit kept", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		orig := readFile(t, w.f.Layout.ClaudeJSON)
		before := snapshot(t, w.base)
		_, err := applyT(p, w.f.Layout, failAt("rename_folder", "rewrite_claude_json", func() {
			cur := readFile(t, w.f.Layout.ClaudeJSON)
			w.f.WriteFile(w.f.Layout.ClaudeJSON, strings.Replace(cur, `"numStartups": 1`, `"numStartups": 2`, 1))
		}), now)
		if err == nil || !strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "note:") {
			t.Fatalf("err %v", err)
		}
		want := strings.Replace(orig, `"numStartups": 1`, `"numStartups": 2`, 1)
		eq(t, ".claude.json", readFile(t, w.f.Layout.ClaudeJSON), want)
		sameTreeExcept(t, before, snapshot(t, w.base), ".claude.json")
	})
	t.Run("written then changed ambiguously: left as is with a note", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false)
		before := snapshot(t, w.base)
		var edited string
		_, err := applyT(p, w.f.Layout, failAt("rename_folder", "rewrite_claude_json", func() {
			// Claude re-created the FROM key next to the moved one.
			w.f.SetClaudeJSON(w.to, filepath.Join(w.to, "sub"), w.sibling, w.from)
			edited = readFile(t, w.f.Layout.ClaudeJSON)
		}), now)
		if err == nil || !strings.Contains(err.Error(), "rolled back") || !strings.Contains(err.Error(), "left as is") {
			t.Fatalf("err %v", err)
		}
		eq(t, ".claude.json", readFile(t, w.f.Layout.ClaudeJSON) == edited, true)
		sameTreeExcept(t, before, snapshot(t, w.base), ".claude.json")
	})
}

func historyLine(project, sessionID string) string {
	b, _ := json.Marshal(map[string]any{"display": "late", "project": project, "sessionId": sessionID})
	return string(b) + "\n"
}

func appendFile(t *testing.T, p, s string) {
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

func TestHistoryConcurrentAppendSurvivesApply(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	h := w.f.Layout.HistoryPath()
	calls := 0
	defer apply.SetBeforeRename(func(string) {
		calls++
		switch calls {
		case 1: // a full matching line, then half of another
			appendFile(t, h, historyLine(w.from, "late1")+`{"display":"half","project":"`+w.from+`"`)
		case 2: // the other half
			appendFile(t, h, `,"sessionId":"late2"}`+"\n"+historyLine("/elsewhere2", "late3"))
		}
	})()
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	newSub := filepath.Join(w.to, "sub")
	eq(t, "history", fieldValues(t, h, "project"), []string{w.to, newSub, w.sibling, "/elsewhere", w.to, w.to, "/elsewhere2"})
	eq(t, "rewrites", res.HistoryRewrites, 4)
}

func TestHistoryThatKeepsGrowingRollsBack(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	h := w.f.Layout.HistoryPath()
	before := snapshot(t, w.base)
	orig := readFile(t, h)
	var appended strings.Builder
	defer apply.SetBeforeRename(func(string) {
		l := historyLine(w.from, "busy")
		appended.WriteString(l)
		appendFile(t, h, l)
	})()
	_, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err == nil || !strings.Contains(err.Error(), "kept growing") || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err %v", err)
	}
	eq(t, "history", readFile(t, h), orig+appended.String())
	sameTreeExcept(t, before, snapshot(t, w.base), ".claude/history.jsonl")
}

func TestHistoryRollbackKeepsConcurrentAppends(t *testing.T) {
	for _, mode := range []string{"dir", "session"} {
		t.Run(mode, func(t *testing.T) {
			w, p := modeWorld(t, mode)
			h := w.f.Layout.HistoryPath()
			before := snapshot(t, w.base)
			orig := readFile(t, h)
			late := historyLine(w.from, "s1") + historyLine(w.to, "late")
			_, err := applyT(p, w.f.Layout, failAt("rewrite_run_records", "rewrite_run_records", func() {
				appendFile(t, h, late)
			}), now)
			if err == nil || !strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "note:") {
				t.Fatalf("err %v", err)
			}
			// Changed lines reversed byte-for-byte; appended lines untouched.
			eq(t, "history", readFile(t, h), orig+late)
			sameTreeExcept(t, before, snapshot(t, w.base), ".claude/history.jsonl")
		})
	}
}

func TestHistoryRewrittenByOtherProgramLeftWithNote(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	h := w.f.Layout.HistoryPath()
	_, err := applyT(p, w.f.Layout, failAt("rewrite_run_records", "rewrite_run_records", func() {
		w.f.WriteFile(h, historyLine("/compacted", "x"))
	}), now)
	if err == nil || !strings.Contains(err.Error(), "left as is") {
		t.Fatalf("err %v", err)
	}
	eq(t, "history", fieldValues(t, h, "project"), []string{"/compacted"})
}

func TestApplySymlinkedHistory(t *testing.T) {
	w := newDirWorld(t)
	h := w.f.Layout.HistoryPath()
	real := filepath.Join(w.base, "dotfiles", "history.jsonl")
	mkdir(t, filepath.Dir(real))
	if err := os.Rename(h, real); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, h); err != nil {
		t.Fatal(err)
	}
	p := dirPlan(t, w, false)
	before := snapshot(t, w.base)
	if _, err := applyT(p, w.f.Layout, failAt("verify", "", nil), now); err == nil {
		t.Fatal("expected failure")
	}
	sameTree(t, before, snapshot(t, w.base))
	if _, err := applyT(p, w.f.Layout, apply.Faults{}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if l, err := os.Readlink(h); err != nil || l != real {
		t.Fatalf("link replaced: %q %v", l, err)
	}
	eq(t, "history", fieldValues(t, real, "project")[0], w.to)
}

func TestClaudeJSONUnknownFieldsRoundTrip(t *testing.T) {
	w := newDirWorld(t)
	doc := `{
  "zFirst": {"nested": [1, 2.50, "x"], "u": "é"},
  "numStartups": 12,
  "projects": {
    "/z/last": {"keep": true},
    "` + w.from + `": {"allowedTools": ["Bash"], "hasTrustDialogAccepted": true, "extra": {"a": null}},
    "` + w.sub + `":{"mcpServers":{}},
    "` + w.sibling + `": {}
  },
  "aLast": [true, false]
}
`
	w.f.WriteFile(w.f.Layout.ClaudeJSON, doc)
	if err := os.Chmod(w.f.Layout.ClaudeJSON, 0o600); err != nil {
		t.Fatal(err)
	}
	p := dirPlan(t, w, false)
	if _, err := applyT(p, w.f.Layout, apply.Faults{}, now); err != nil {
		t.Fatal(err)
	}
	want := strings.Replace(doc, `"`+w.from+`"`, `"`+w.to+`"`, 1)
	want = strings.Replace(want, `"`+w.sub+`"`, `"`+filepath.Join(w.to, "sub")+`"`, 1)
	if got := readFile(t, w.f.Layout.ClaudeJSON); got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if st, _ := os.Stat(w.f.Layout.ClaudeJSON); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestStepsRunInOrder(t *testing.T) {
	for _, mode := range []string{"dir", "session"} {
		t.Run(mode, func(t *testing.T) {
			w, p := modeWorld(t, mode)
			var seen []string
			_, err := applyT(p, w.f.Layout, apply.Faults{After: func(s string) error { seen = append(seen, s); return nil }}, now)
			if err != nil {
				t.Fatal(err)
			}
			eq(t, "steps", seen, allSteps)
		})
	}
}

// crashWorlds are the setups the crash table runs every step against.
var crashWorlds = []string{"dir", "dir-nomv", "dir-merge", "dir-empty-dest", "dir-no-claude-json", "session"}

func modeWorld(t *testing.T, mode string) (*world, *plan.Plan) {
	t.Helper()
	if mode == "session" {
		w := newSessionWorld(t)
		return w, sessionPlan(t, w, "s1", "s2")
	}
	w := newDirWorld(t)
	noMv := false
	switch mode {
	case "dir-nomv": // folder already renamed by the user
		if err := os.Rename(w.from, w.to); err != nil {
			t.Fatal(err)
		}
		noMv = true
	case "dir-merge": // TO already has a project dir with its own session
		w.f.AddProject(w.to, "t0")
	case "dir-empty-dest":
		mkdir(t, w.slugDir(w.to))
	case "dir-no-claude-json":
		if err := os.Remove(w.f.Layout.ClaudeJSON); err != nil {
			t.Fatal(err)
		}
	}
	p := dirPlan(t, w, noMv)
	if mode == "dir-no-claude-json" && len(p.KeyMoves) != 0 {
		t.Fatalf("key moves %+v", p.KeyMoves)
	}
	return w, p
}

func TestCrashAfterEveryStepIsRecoverable(t *testing.T) {
	boom := errors.New("injected crash")
	for _, mode := range crashWorlds {
		for _, hard := range []bool{false, true} {
			for _, step := range allSteps {
				name := fmt.Sprintf("%s/rollback/%s", mode, step)
				if hard {
					name = fmt.Sprintf("%s/hard-crash/%s", mode, step)
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					w, p := modeWorld(t, mode)
					before := snapshot(t, w.base)
					fired := false
					sources := []string{w.slugDir(w.from), w.slugDir(w.sub)}
					var present []string // source slug dirs still there after remove_sources
					hook := func(s string) error {
						if s == "remove_sources" && mode != "session" {
							for _, d := range sources {
								if exists(d) {
									present = append(present, d)
								}
							}
						}
						if s == step {
							fired = true
							return boom
						}
						return nil
					}
					res, err := applyT(p, w.f.Layout, apply.Faults{After: hook, Crash: hard}, now)
					if !fired || !errors.Is(err, boom) {
						t.Fatalf("fired=%v err=%v", fired, err)
					}
					if step == "remove_sources" && len(present) > 0 {
						t.Fatalf("remove_sources left the source slug dirs %v", present)
					}
					if res == nil || res.BackupID != backup.NewID(now) {
						t.Fatalf("result %+v", res)
					}
					if hard {
						if strings.Contains(err.Error(), "rolled back") {
							t.Fatalf("hard crash rolled back: %v", err)
						}
						// A user-run restore (no --force) recovers.
						if err := backup.Restore(w.f.Layout, res.BackupID, false); err != nil {
							t.Fatalf("restore: %v", err)
						}
					} else if !strings.Contains(err.Error(), "rolled back") {
						t.Fatalf("err %v", err)
					}
					sameTree(t, before, snapshot(t, w.base))
				})
			}
		}
	}
}

func TestRestoreAfterSuccessfulApplyReturnsOriginalTree(t *testing.T) {
	for _, mode := range crashWorlds {
		t.Run(mode, func(t *testing.T) {
			w, p := modeWorld(t, mode)
			before := snapshot(t, w.base)
			res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
			if err != nil {
				t.Fatal(err)
			}
			if err := backup.Restore(w.f.Layout, res.BackupID, false); err != nil {
				t.Fatal(err)
			}
			sameTree(t, before, snapshot(t, w.base))
		})
	}
}

func TestVerifyFailureRenamesFolderBack(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	before := snapshot(t, w.base)
	hook := func(s string) error {
		if s == "rename_folder" {
			// Corrupt a rewritten file behind the applier's back.
			fh, err := os.OpenFile(filepath.Join(w.slugDir(w.to), "s1.jsonl"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				return err
			}
			defer fh.Close()
			_, err = fh.WriteString("{broken\n")
			return err
		}
		return nil
	}
	_, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	if err == nil || !strings.Contains(err.Error(), "verify") || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err %v", err)
	}
	if !exists(filepath.Join(w.from, "README")) || exists(w.to) {
		t.Fatal("folder not renamed back")
	}
	sameTree(t, before, snapshot(t, w.base))
}

func TestApplyReportsBackupIDCollision(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	mkdir(t, filepath.Join(w.f.Layout.BackupsDir(), backup.NewID(now)))
	before := snapshot(t, w.base)
	_, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err %v", err)
	}
	sameTree(t, before, snapshot(t, w.base))
}

func caseInsensitive(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	return exists(filepath.Join(dir, "PROBE"))
}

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

func TestApplyCaseOnlyRename(t *testing.T) {
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	if !caseInsensitive(t, base) {
		t.Skip("filesystem is case-sensitive")
	}
	work := filepath.Join(base, "work")
	from, to := filepath.Join(work, "Foo"), filepath.Join(work, "foo")
	mkdir(t, from)
	f.WriteFile(filepath.Join(from, "README"), "x")
	f.AddProject(from, "s1")
	f.WriteFile(filepath.Join(f.ProjectDir(from), "memory", "m.md"), "m")
	f.AddHistory(from, "s1")
	f.SetClaudeJSON(from)
	p, err := plan.Build(plan.Request{From: from, To: to, Layout: f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil || len(p.Blocked) != 0 {
		t.Fatalf("plan %+v %v", p, err)
	}
	before := snapshot(t, base)

	for i, step := range []string{"copy_slugs", "rename_folder", "verify", "remove_sources"} {
		_, err := applyT(p, f.Layout, apply.Faults{After: func(s string) error {
			if s == step {
				return errors.New("boom")
			}
			return nil
		}}, now.Add(time.Duration(i+1)*time.Second))
		if err == nil {
			t.Fatal("expected failure")
		}
		sameTree(t, before, snapshot(t, base))
	}

	res, err := applyT(p, f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "work", names(t, work), []string{"foo"})
	eq(t, "projects", names(t, f.Layout.ProjectsDir()), []string{slug.Slug(to)})
	eq(t, "cwd", fieldValues(t, filepath.Join(f.ProjectDir(to), "s1.jsonl"), "cwd"), []string{to, to})
	if readFile(t, filepath.Join(f.ProjectDir(to), "memory", "m.md")) != "m" {
		t.Fatal("memory lost")
	}
	eq(t, "keys", projectKeys(t, f.Layout.ClaudeJSON), []string{to})
	if err := backup.Restore(f.Layout, res.BackupID, false); err != nil {
		t.Fatal(err)
	}
	sameTree(t, before, snapshot(t, base))
}

// applyT runs ApplyWith with a process table where nothing is alive.
func applyT(p *plan.Plan, l claudestate.Layout, f apply.Faults, at time.Time) (*apply.Result, error) {
	return apply.ApplyWith(p, l, apply.Options{Faults: f, Now: at, Proc: deadProc{}})
}

type liveProc map[int]string

func (p liveProc) StartTime(pid int) (string, bool) { s, ok := p[pid]; return s, ok }

func TestHistorySyncFailureAfterRenameRollsBackHistory(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	before := snapshot(t, w.base)
	defer apply.SetAfterHistoryRename(func(string) error { return errors.New("fsync failed") })()
	_, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err == nil || !strings.Contains(err.Error(), "fsync failed") || !strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "note:") {
		t.Fatalf("err %v", err)
	}
	sameTree(t, before, snapshot(t, w.base)) // history reversed too
}

func TestApplyRefusesSessionLiveAtApplyTime(t *testing.T) {
	t.Run("dir", func(t *testing.T) {
		w := newDirWorld(t)
		p := dirPlan(t, w, false) // planned while nothing was live
		before := snapshot(t, w.base)
		_, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: liveProc{102: "t"}})
		var le *apply.LiveSessionError
		if !errors.As(err, &le) || len(le.Sessions) != 1 || le.Sessions[0].SessionID != "s3" || !strings.Contains(err.Error(), "pid 102") {
			t.Fatalf("err %v", err)
		}
		sameTree(t, before, snapshot(t, w.base))
		if ms, _ := backup.List(w.f.Layout); len(ms) != 0 {
			t.Fatal("backup taken")
		}
		// A live session outside FROM does not matter.
		if _, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: liveProc{101: "t"}}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("session", func(t *testing.T) {
		w := newSessionWorld(t)
		p := sessionPlan(t, w, "s1", "s2")
		if _, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: liveProc{200: "t"}}); !errors.As(err, new(*apply.LiveSessionError)) {
			t.Fatalf("err %v", err)
		}
		// s3 (pid 201) is not chosen: not blocking.
		if _, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: liveProc{201: "t"}}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestApplyRefusesNewDescendantSinceThePlan(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	late := filepath.Join(w.from, "late")
	mkdir(t, late)
	w.f.AddProject(late, "s7")
	before := snapshot(t, w.base)
	_, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if !errors.Is(err, apply.ErrStateChanged) || !strings.Contains(err.Error(), slug.Slug(late)) {
		t.Fatalf("err %v", err)
	}
	sameTree(t, before, snapshot(t, w.base))
}

func TestInterruptBetweenEveryStepRollsBack(t *testing.T) {
	for _, mode := range crashWorlds {
		for i, step := range allSteps {
			t.Run(mode+"/"+step, func(t *testing.T) {
				t.Parallel()
				w, p := modeWorld(t, mode)
				before := snapshot(t, w.base)
				sig := make(chan os.Signal, 1)
				hook := func(s string) error {
					if s == step {
						sig <- os.Interrupt
					}
					return nil
				}
				res, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Faults: apply.Faults{After: hook}, Now: now, Proc: deadProc{}, Signals: sig})
				if i == len(allSteps)-1 {
					if err != nil {
						t.Fatalf("interrupt after the last step: %v", err)
					}
					return
				}
				if !errors.Is(err, apply.ErrInterrupted) || !strings.Contains(err.Error(), "rolled back") || res == nil || res.BackupID == "" {
					t.Fatalf("err %v res %+v", err, res)
				}
				sameTree(t, before, snapshot(t, w.base))
			})
		}
	}
	t.Run("before the backup", func(t *testing.T) {
		w, p := modeWorld(t, "dir")
		before := snapshot(t, w.base)
		sig := make(chan os.Signal, 1)
		sig <- os.Interrupt
		res, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: deadProc{}, Signals: sig})
		if !errors.Is(err, apply.ErrInterrupted) || res != nil {
			t.Fatalf("err %v res %+v", err, res)
		}
		sameTree(t, before, snapshot(t, w.base))
	})
}

func TestApplyHoldsTheLock(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	unlock, err := backup.Lock(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := applyT(p, w.f.Layout, apply.Faults{}, now); !errors.Is(err, backup.ErrLocked) {
		t.Fatalf("err %v", err)
	}
	unlock()
	locked := false
	hook := func(s string) error {
		if s == "copy_slugs" {
			if _, err := backup.Lock(w.f.Layout); errors.Is(err, backup.ErrLocked) {
				locked = true
			}
			return errors.New("fail")
		}
		return nil
	}
	if _, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now); err == nil || !locked {
		t.Fatalf("err %v locked during apply %v", err, locked)
	}
	// Released after a failure and after a success.
	u, err := backup.Lock(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	u()
	if _, err := applyT(p, w.f.Layout, apply.Faults{}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	u, err = backup.Lock(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	u()
}

func TestRollbackFailureIsTyped(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	hook := func(s string) error {
		if s == "rename_folder" {
			mkdir(t, w.from) // something re-created FROM: the folder cannot go back
			return apply.ErrClaudeJSONChanged
		}
		return nil
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	var rb *apply.RollbackError
	if !errors.As(err, &rb) || rb.BackupID != res.BackupID || !errors.Is(err, apply.ErrClaudeJSONChanged) {
		t.Fatalf("err %v", err)
	}
	if !strings.Contains(err.Error(), "rollback FAILED") || !strings.Contains(err.Error(), "claude-mv restore --backup "+res.BackupID+" --force") {
		t.Fatalf("message %v", err)
	}
}

func TestRollbackNoteCarriesRemedy(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	h := w.f.Layout.HistoryPath()
	res, err := applyT(p, w.f.Layout, failAt("rewrite_run_records", "rewrite_run_records", func() {
		w.f.WriteFile(h, historyLine("/compacted", "x"))
	}), now)
	if err == nil || !strings.Contains(err.Error(), "left as is") || !strings.Contains(err.Error(), "review, then `claude-mv restore --backup "+res.BackupID+" --force`") {
		t.Fatalf("err %v", err)
	}
}

func TestUserRestoreAfterApplyKeepsUnrelatedEdits(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	histBefore := readFile(t, w.f.Layout.HistoryPath())
	cjBefore := readFile(t, w.f.Layout.ClaudeJSON)
	before := snapshot(t, w.base)
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	// Normal Claude activity after the move.
	late := historyLine("/other/project", "o1")
	appendFile(t, w.f.Layout.HistoryPath(), late)
	cj := readFile(t, w.f.Layout.ClaudeJSON)
	cj = strings.Replace(cj, `"numStartups": 1`, `"numStartups": 1, "newField": "x"`, 1)
	cj = strings.Replace(cj, `"projects": {`, `"projects": {"/other/project": {"mcpServers": {"m": {}}},`, 1)
	w.f.WriteFile(w.f.Layout.ClaudeJSON, cj)

	if err := backup.Restore(w.f.Layout, res.BackupID, false); err != nil { // no --force needed
		t.Fatal(err)
	}
	eq(t, "history", readFile(t, w.f.Layout.HistoryPath()), histBefore+late)
	wantCJ := strings.Replace(cjBefore, `"numStartups": 1`, `"numStartups": 1, "newField": "x"`, 1)
	wantCJ = strings.Replace(wantCJ, `"projects": {`, `"projects": {"/other/project": {"mcpServers": {"m": {}}},`, 1)
	eq(t, ".claude.json", readFile(t, w.f.Layout.ClaudeJSON), wantCJ)
	sameTreeExcept(t, before, snapshot(t, w.base), ".claude/history.jsonl", ".claude.json")
}

func TestUserRestoreWhenHistoryPrefixChanged(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	before := snapshot(t, w.base)
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	w.f.WriteFile(w.f.Layout.HistoryPath(), historyLine("/compacted", "x"))
	if err := backup.Restore(w.f.Layout, res.BackupID, false); !errors.Is(err, backup.ErrSharedUndo) || !strings.Contains(err.Error(), "history.jsonl") {
		t.Fatalf("err %v", err)
	}
	if !exists(w.to) {
		t.Fatal("refused restore changed something")
	}
	rep, err := backup.RestoreWith(w.f.Layout, res.BackupID, backup.RestoreOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.ByteRestored) != 1 || !strings.Contains(rep.ByteRestored[0], "history.jsonl") {
		t.Fatalf("report %+v", rep)
	}
	sameTreeExcept(t, before, snapshot(t, w.base), ".claude/history.jsonl")
	eq(t, "history", fieldValues(t, w.f.Layout.HistoryPath(), "project")[0], w.from)
}

// treeTimes records every path under root with its mode, content and mtime,
// directories included. Symlink mtimes are not recorded: neither the copy nor
// the backup can set them (Go has no portable lchtimes).
func treeTimes(t *testing.T, root string) map[string]node {
	t.Helper()
	out := map[string]node{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		n := node{Mode: info.Mode(), MTime: info.ModTime().UnixNano()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			n.Data, err = os.Readlink(p)
			n.MTime = 0
		case info.Mode().IsRegular():
			var b []byte
			b, err = os.ReadFile(p)
			n.Data = string(b)
		}
		out[rel] = n
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestDirMoveRemovesRootAndDescendantSourceDirs(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range []string{w.slugDir(w.from), w.slugDir(w.sub)} {
		if exists(d) {
			t.Errorf("source slug dir %s still present", d)
		}
	}
	newSub := filepath.Join(w.to, "sub")
	if readFile(t, filepath.Join(w.slugDir(w.to), "memory", "MEMORY.md")) != "remember "+w.from || !exists(filepath.Join(w.slugDir(newSub), "s3.jsonl")) {
		t.Fatal("destination slug dirs incomplete")
	}
	eq(t, "removed", res.SourceDirsRemoved, 2)
	eq(t, "kept", len(res.SourceDirsKept), 0)
}

func TestDirMoveKeepsSiblingPrefixProjectDir(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	sib := treeTimes(t, w.slugDir(w.sibling))
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	sameTree(t, sib, treeTimes(t, w.slugDir(w.sibling)))
	eq(t, "removed", res.SourceDirsRemoved, 2)
}

func TestDirMoveNoMvRemovesSourceDirs(t *testing.T) {
	w := newDirWorld(t)
	if err := os.Rename(w.from, w.to); err != nil {
		t.Fatal(err)
	}
	p := dirPlan(t, w, true)
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if exists(w.slugDir(w.from)) || exists(w.slugDir(w.sub)) {
		t.Fatal("source slug dirs still present")
	}
	if !exists(filepath.Join(w.slugDir(w.to), "s1.jsonl")) {
		t.Fatal("destination missing")
	}
	eq(t, "removed", res.SourceDirsRemoved, 2)
	eq(t, "kept", len(res.SourceDirsKept), 0)
}

func TestCaseOnlyRenameKeepsDirectory(t *testing.T) {
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	if !caseInsensitive(t, base) {
		t.Skip("filesystem is case-sensitive")
	}
	work := filepath.Join(base, "work")
	from, to := filepath.Join(work, "Foo"), filepath.Join(work, "foo")
	mkdir(t, from)
	f.AddProject(from, "s1")
	f.WriteFile(filepath.Join(f.ProjectDir(from), "memory", "m.md"), "m")
	f.SetClaudeJSON(from)
	p, err := plan.Build(plan.Request{From: from, To: to, Layout: f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil || len(p.Blocked) != 0 {
		t.Fatalf("plan %+v %v", p, err)
	}
	res, err := applyT(p, f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "projects", names(t, f.Layout.ProjectsDir()), []string{slug.Slug(to)})
	if readFile(t, filepath.Join(f.ProjectDir(to), "memory", "m.md")) != "m" || !exists(filepath.Join(f.ProjectDir(to), "s1.jsonl")) {
		t.Fatal("case-only rename lost the slug dir content")
	}
	// Source and destination are one directory: nothing stale, nothing to report.
	eq(t, "removed", res.SourceDirsRemoved, 0)
	if res.SourceDirsKept == nil || len(res.SourceDirsKept) != 0 {
		t.Fatalf("kept %#v", res.SourceDirsKept)
	}
}

func TestCaseSensitiveSlugChangeRemovesOldDir(t *testing.T) {
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	if caseInsensitive(t, base) {
		t.Skip("filesystem is case-insensitive")
	}
	work := filepath.Join(base, "work")
	from, to := filepath.Join(work, "Foo"), filepath.Join(work, "foo")
	mkdir(t, from)
	f.AddProject(from, "s1")
	f.WriteFile(filepath.Join(f.ProjectDir(from), "memory", "m.md"), "m")
	f.SetClaudeJSON(from)
	p, err := plan.Build(plan.Request{From: from, To: to, Layout: f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil || len(p.Blocked) != 0 {
		t.Fatalf("plan %+v %v", p, err)
	}
	res, err := applyT(p, f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if exists(f.ProjectDir(from)) {
		t.Fatal("old slug dir kept on a case-sensitive filesystem")
	}
	eq(t, "projects", names(t, f.Layout.ProjectsDir()), []string{slug.Slug(to)})
	if readFile(t, filepath.Join(f.ProjectDir(to), "memory", "m.md")) != "m" {
		t.Fatal("memory lost")
	}
	eq(t, "removed", res.SourceDirsRemoved, 1)
	eq(t, "kept", len(res.SourceDirsKept), 0)
}

func TestSymlinkedSourceSlugDirIsKept(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	src := w.slugDir(w.from)
	target := filepath.Join(w.base, "elsewhere", "slug")
	mkdir(t, filepath.Dir(target))
	var want map[string]node
	hook := func(s string) error {
		if s == "verify" { // the source slug dir became a symlink after the copy
			want = treeTimes(t, src)
			if err := os.Rename(src, target); err != nil {
				return err
			}
			return os.Symlink(target, src)
		}
		return nil
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	if err != nil {
		t.Fatal(err)
	}
	if st, err := os.Lstat(src); err != nil || st.Mode()&fs.ModeSymlink == 0 {
		t.Fatalf("symlink gone: %v %v", st, err)
	}
	sameTree(t, want, treeTimes(t, target))
	eq(t, "removed", res.SourceDirsRemoved, 1) // the descendant
	if len(res.SourceDirsKept) != 1 || res.SourceDirsKept[0].Slug != slug.Slug(w.from) || !strings.Contains(res.SourceDirsKept[0].Reason, "symlink") {
		t.Fatalf("kept %+v", res.SourceDirsKept)
	}
}

func TestIncompleteDestinationKeepsSourceWithWarning(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	src := w.slugDir(w.from)
	before := treeTimes(t, src)
	hook := func(s string) error {
		if s == "verify" { // something removed a copied file after the copy
			return os.Remove(filepath.Join(w.slugDir(w.to), "memory", "MEMORY.md"))
		}
		return nil
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	if err != nil {
		t.Fatal(err)
	}
	sameTree(t, before, treeTimes(t, src))
	if exists(w.slugDir(w.sub)) {
		t.Fatal("complete descendant not removed")
	}
	eq(t, "removed", res.SourceDirsRemoved, 1)
	if len(res.SourceDirsKept) != 1 || res.SourceDirsKept[0].Slug != slug.Slug(w.from) || !strings.Contains(res.SourceDirsKept[0].Reason, "MEMORY.md") {
		t.Fatalf("kept %+v", res.SourceDirsKept)
	}
	b, _ := json.Marshal(res)
	if !bytes.Contains(b, []byte(`"source_dirs_kept":[{"slug":"`+slug.Slug(w.from)+`","reason":"`)) {
		t.Fatalf("result JSON %s", b)
	}
}

func TestMoveBackAfterMoveSucceedsWithoutConflict(t *testing.T) {
	w := newDirWorld(t)
	before := snapshot(t, w.base)
	if _, err := applyT(dirPlan(t, w, false), w.f.Layout, apply.Faults{}, now); err != nil {
		t.Fatal(err)
	}
	back, err := plan.Build(plan.Request{From: w.to, To: w.from, Layout: w.f.Layout, CheckProc: noCheck}, deadProc{})
	if err != nil {
		t.Fatal(err)
	}
	if len(back.Blocked) != 0 {
		t.Fatalf("move back blocked: %+v", back.Blocked)
	}
	res, err := applyT(back, w.f.Layout, apply.Faults{}, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	eq(t, "removed", res.SourceDirsRemoved, 2)
	newSub := filepath.Join(w.to, "sub")
	if exists(w.to) || exists(w.slugDir(w.to)) || exists(w.slugDir(newSub)) {
		t.Fatal("B leftovers after moving back")
	}
	// Back where it started; the shared state files were rewritten twice, so
	// compare their content, not their mtimes.
	rewritten := []string{".claude/history.jsonl", ".claude.json", ".claude/sessions/100.json", ".claude/sessions/101.json", ".claude/sessions/102.json"}
	after := snapshot(t, w.base)
	for _, r := range rewritten {
		if _, ok := before[r]; !ok {
			t.Fatalf("fixture lacks %s", r)
		}
		eq(t, r, after[r].Data == before[r].Data, true)
	}
	sameTreeExcept(t, before, after, rewritten...)
}

func TestRestoreAfterDirMoveRecreatesSourceDirsByteForByte(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	before := snapshot(t, w.base)
	slugs := map[string]map[string]node{}
	for _, d := range []string{w.slugDir(w.from), w.slugDir(w.sub)} {
		slugs[d] = treeTimes(t, d) // directory mtimes too
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	for d := range slugs {
		if exists(d) {
			t.Fatalf("%s not removed", d)
		}
	}
	if err := backup.Restore(w.f.Layout, res.BackupID, false); err != nil { // no --force needed
		t.Fatal(err)
	}
	sameTree(t, before, snapshot(t, w.base))
	for d, want := range slugs {
		sameTree(t, want, treeTimes(t, d))
	}
}

func TestResultJSONHasSourceDirFields(t *testing.T) {
	w := newSessionWorld(t)
	res, err := applyT(sessionPlan(t, w, "s1"), w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(res)
	for _, k := range []string{`"source_dirs_removed":0`, `"source_dirs_kept":[]`} {
		if !bytes.Contains(b, []byte(k)) {
			t.Errorf("result JSON lacks %s: %s", k, b)
		}
	}
	dw := newDirWorld(t)
	res, err = applyT(dirPlan(t, dw, false), dw.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	b, _ = json.Marshal(res)
	for _, k := range []string{`"source_dirs_removed":2`, `"source_dirs_kept":[]`} {
		if !bytes.Contains(b, []byte(k)) {
			t.Errorf("result JSON lacks %s: %s", k, b)
		}
	}
}

func TestSessionModeUnchangedByRemoval(t *testing.T) {
	w := newSessionWorld(t)
	src, dst := w.slugDir(w.from), w.slugDir(w.to)
	srcBefore, dstBefore := snapshot(t, src), snapshot(t, dst)
	res, err := applyT(sessionPlan(t, w, "s1", "s2"), w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	// Only the chosen sessions left the source; the slug dir and the rest stay.
	moved := []string{"s1.jsonl", "s2.jsonl", "s1", "s1/subagents", "s1/subagents/agent.jsonl", "s1/link"}
	srcAfter := snapshot(t, src)
	for _, m := range moved {
		if _, ok := srcAfter[m]; ok {
			t.Errorf("%s still in the source", m)
		}
	}
	sameTreeExcept(t, srcBefore, srcAfter, append(moved, ".")...)
	sameTreeExcept(t, dstBefore, snapshot(t, dst), append(moved, ".")...)
	eq(t, "removed", res.SourceDirsRemoved, 0)
	if res.SourceDirsKept == nil || len(res.SourceDirsKept) != 0 {
		t.Fatalf("kept %#v", res.SourceDirsKept)
	}
}

func TestInterruptDuringRemoveSourcesRollsBack(t *testing.T) {
	for _, mode := range crashWorlds {
		if mode == "session" {
			continue
		}
		t.Run(mode, func(t *testing.T) {
			w, p := modeWorld(t, mode)
			before := snapshot(t, w.base)
			sig := make(chan os.Signal, 1)
			var seen []string
			defer apply.SetBeforeRemoveDir(func(path string) {
				seen = append(seen, path)
				if len(seen) == 2 { // after the first pair was removed
					if exists(seen[0]) {
						t.Errorf("%s not removed before the second pair", seen[0])
					}
					sig <- os.Interrupt
				}
			})()
			res, err := apply.ApplyWith(p, w.f.Layout, apply.Options{Now: now, Proc: deadProc{}, Signals: sig})
			if len(seen) != 2 || !errors.Is(err, apply.ErrInterrupted) || !strings.Contains(err.Error(), "remove_sources") || !strings.Contains(err.Error(), "rolled back") || res == nil {
				t.Fatalf("seen %v err %v res %+v", seen, err, res)
			}
			sameTree(t, before, snapshot(t, w.base))
		})
	}
}

// changedAfterCopy applies edit to the source tree after the copy (at
// verify) and checks that the root source slug dir is kept, intact, with a
// reason containing reason, while the descendant is removed.
func changedAfterCopy(t *testing.T, w *world, reason string, edit func(src string)) {
	t.Helper()
	p := dirPlan(t, w, false)
	src := w.slugDir(w.from)
	var want map[string]node
	hook := func(s string) error {
		if s == "verify" {
			edit(src)
			want = treeTimes(t, src)
		}
		return nil
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	if err != nil {
		t.Fatal(err)
	}
	sameTree(t, want, treeTimes(t, src))
	if exists(w.slugDir(w.sub)) {
		t.Fatal("unchanged descendant not removed")
	}
	eq(t, "removed", res.SourceDirsRemoved, 1)
	if len(res.SourceDirsKept) != 1 || res.SourceDirsKept[0].Slug != slug.Slug(w.from) || !strings.Contains(res.SourceDirsKept[0].Reason, reason) {
		t.Fatalf("kept %+v, want reason %q", res.SourceDirsKept, reason)
	}
}

func TestSourceModifiedAfterCopyIsKept(t *testing.T) {
	w := newDirWorld(t)
	changedAfterCopy(t, w, "source changed after copy", func(src string) {
		p := filepath.Join(src, "s1.jsonl")
		cur := readFile(t, p)
		edited := strings.Replace(cur, `"cwd":`, `"edited":true,"cwd":`, 1) // same line count
		if strings.Count(edited, "\n") != strings.Count(cur, "\n") || edited == cur {
			t.Fatal("fixture: edit must keep the line count")
		}
		w.f.WriteFile(p, edited)
	})
}

func TestPartialLastLineCompletedAfterCopyIsKept(t *testing.T) {
	w := newDirWorld(t)
	p := filepath.Join(w.slugDir(w.from), "s1.jsonl")
	appendFile(t, p, `{"type":"user","cwd":"`+w.from+`","message":"half`) // being written
	// The completed line is JSON now, its copy is not: the destination check
	// (which runs before the unchanged-source check) catches it.
	changedAfterCopy(t, w, "destination incomplete: s1.jsonl", func(string) {
		appendFile(t, p, ` and the rest"}`+"\n")
	})
}

func TestNewSourceFileAfterCopyIsKept(t *testing.T) {
	w := newDirWorld(t)
	changedAfterCopy(t, w, "source changed after copy", func(src string) {
		// Also at the destination, so only the unchanged-source check can
		// tell that the source gained an entry after the copy.
		w.f.WriteFile(filepath.Join(src, "memory", "late.md"), "written after the copy")
		w.f.WriteFile(filepath.Join(w.slugDir(w.to), "memory", "late.md"), "written after the copy")
	})
}

func TestUnchangedSourceStillRemoved(t *testing.T) {
	w := newDirWorld(t)
	// A partial last line that nobody completes is copied as is and proven.
	appendFile(t, filepath.Join(w.slugDir(w.from), "s1.jsonl"), `{"type":"user","cwd":"`+w.from+`","message":"half`)
	p := dirPlan(t, w, false)
	hook := func(s string) error {
		if s == "verify" { // reading the source changes nothing
			_ = readFile(t, filepath.Join(w.slugDir(w.from), "s1.jsonl"))
			_ = names(t, w.slugDir(w.from))
		}
		return nil
	}
	res, err := applyT(p, w.f.Layout, apply.Faults{After: hook}, now)
	if err != nil {
		t.Fatal(err)
	}
	if exists(w.slugDir(w.from)) || exists(w.slugDir(w.sub)) {
		t.Fatal("unchanged source slug dirs kept")
	}
	eq(t, "removed", res.SourceDirsRemoved, 2)
	eq(t, "kept", len(res.SourceDirsKept), 0)
}

// crashNow simulates the process being killed inside the apply.
type crashNow struct{}

func TestHardCrashBetweenRemovalsRestoresWithoutForce(t *testing.T) {
	for _, mode := range crashWorlds {
		if mode == "session" {
			continue
		}
		t.Run(mode, func(t *testing.T) { // not parallel: the hook is package-global
			w, p := modeWorld(t, mode)
			if len(p.Pairs) < 2 {
				t.Fatalf("world %s has %d pair(s)", mode, len(p.Pairs))
			}
			before := snapshot(t, w.base)
			calls := 0
			defer apply.SetBeforeRemoveDir(func(path string) {
				calls++
				if calls == 2 { // the first pair is removed
					panic(crashNow{})
				}
			})()
			func() {
				defer func() {
					if r := recover(); r != nil && r != (crashNow{}) {
						panic(r)
					}
				}()
				_, _ = applyT(p, w.f.Layout, apply.Faults{}, now)
				t.Fatal("apply did not reach the second removal")
			}()
			if exists(w.slugDir(w.from)) {
				t.Fatal("first pair not removed before the crash")
			}
			if err := backup.Restore(w.f.Layout, backup.NewID(now), false); err != nil { // no --force
				t.Fatalf("restore: %v", err)
			}
			sameTree(t, before, snapshot(t, w.base))
		})
	}
}

func TestWriteBetweenVerifyAndRemoveIsKept(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	src := w.slugDir(w.from)
	late := `{"type":"user","cwd":"` + w.from + `","message":"written during the checks"}` + "\n"
	var want map[string]node
	defer apply.SetBeforeFinalCheck(func(path string) {
		if path == src { // the destination check already passed this file
			appendFile(t, filepath.Join(src, "s1.jsonl"), late)
			want = treeTimes(t, src)
		}
	})()
	res, err := applyT(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if want == nil {
		t.Fatal("hook not reached")
	}
	sameTree(t, want, treeTimes(t, src)) // nothing lost
	if !strings.HasSuffix(readFile(t, filepath.Join(src, "s1.jsonl")), late) {
		t.Fatal("late write lost")
	}
	if exists(w.slugDir(w.sub)) {
		t.Fatal("unchanged descendant not removed")
	}
	eq(t, "removed", res.SourceDirsRemoved, 1)
	if len(res.SourceDirsKept) != 1 || res.SourceDirsKept[0].Slug != slug.Slug(w.from) || res.SourceDirsKept[0].Reason != "source changed after copy" {
		t.Fatalf("kept %+v", res.SourceDirsKept)
	}
}

func TestReplacedFileSameSizeAndMtimeIsKept(t *testing.T) {
	w := newDirWorld(t)
	changedAfterCopy(t, w, "source changed after copy", func(src string) {
		p := filepath.Join(src, "s1.jsonl")
		st, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		cur := readFile(t, p)
		repl := strings.Replace(cur, "prompt s1", "prompt XX", 1) // same size, same lines
		if len(repl) != len(cur) || repl == cur {
			t.Fatal("fixture: replacement must keep the size")
		}
		tmp := filepath.Join(src, ".s1.tmp")
		w.f.WriteFile(tmp, repl)
		if err := os.Rename(tmp, p); err != nil { // a new file (inode) at the same path
			t.Fatal(err)
		}
		if err := os.Chtimes(p, st.ModTime(), st.ModTime()); err != nil { // like touch -r
			t.Fatal(err)
		}
	})
}
