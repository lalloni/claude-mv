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
	"sort"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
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
	oldMain := snapshot(t, w.slugDir(w.from))
	sib := snapshot(t, w.slugDir(w.sibling))

	res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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

	// Old slug dirs untouched; sibling untouched.
	sameTree(t, oldMain, snapshot(t, w.slugDir(w.from)))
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
		RunRecordRewrites: 2, KeyMoves: 2, FolderMoved: true, ResumeHint: "cd '" + w.to + "' && claude --resume"}
	if got != wantRes {
		t.Fatalf("result %+v\nwant %+v", got, wantRes)
	}
	if res.BackupID != backup.NewID(now) {
		t.Fatalf("backup id %q", res.BackupID)
	}
	b, _ := json.Marshal(res)
	for _, k := range []string{`"backup_id"`, `"slug_dirs"`, `"session_files_written"`, `"cwd_rewrites"`, `"history_rewrites"`, `"run_record_rewrites"`, `"key_moves"`, `"folder_moved"`, `"resume_hint"`} {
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
	res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
	res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
	if err != nil {
		t.Fatal(err)
	}
	sameTree(t, before, snapshot(t, w.slugDir(w.from)))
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

	res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
		RunRecordRewrites: 1, ResumeHint: "cd " + w.to + " && claude --resume"}
	if got != want {
		t.Fatalf("result %+v\nwant %+v", got, want)
	}
}

func TestApplyRefusesBlockedPlan(t *testing.T) {
	w := newDirWorld(t)
	p := dirPlan(t, w, false)
	p.Blocked = append(p.Blocked, plan.Blocked{Code: plan.CodeConflict, Detail: "x"})
	before := snapshot(t, w.base)
	if _, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now); err == nil || !strings.Contains(err.Error(), "blocked") {
		t.Fatalf("err %v", err)
	}
	if _, err := apply.Apply(nil, w.f.Layout, apply.Faults{}, now); err == nil {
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
		_, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
		_, err := apply.Apply(p, w.f.Layout, apply.Faults{After: hook}, now)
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
		_, err := apply.Apply(p, w.f.Layout, failAt("rewrite_history", "copy_slugs", func() {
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
		_, err := apply.Apply(p, w.f.Layout, failAt("rename_folder", "", nil), now)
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
		_, err := apply.Apply(p, w.f.Layout, failAt("rename_folder", "rewrite_claude_json", func() {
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
		_, err := apply.Apply(p, w.f.Layout, failAt("rename_folder", "rewrite_claude_json", func() {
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
	res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
	_, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
			_, err := apply.Apply(p, w.f.Layout, failAt("rewrite_run_records", "rewrite_run_records", func() {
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
	_, err := apply.Apply(p, w.f.Layout, failAt("rewrite_run_records", "rewrite_run_records", func() {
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
	if _, err := apply.Apply(p, w.f.Layout, failAt("verify", "", nil), now); err == nil {
		t.Fatal("expected failure")
	}
	sameTree(t, before, snapshot(t, w.base))
	if _, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now.Add(time.Second)); err != nil {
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
	if _, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now); err != nil {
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
			_, err := apply.Apply(p, w.f.Layout, apply.Faults{After: func(s string) error { seen = append(seen, s); return nil }}, now)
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
					hook := func(s string) error {
						if s == step {
							fired = true
							return boom
						}
						return nil
					}
					res, err := apply.Apply(p, w.f.Layout, apply.Faults{After: hook, Crash: hard}, now)
					if !fired || !errors.Is(err, boom) {
						t.Fatalf("fired=%v err=%v", fired, err)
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
			res, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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
	_, err := apply.Apply(p, w.f.Layout, apply.Faults{After: hook}, now)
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
	_, err := apply.Apply(p, w.f.Layout, apply.Faults{}, now)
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

	for i, step := range []string{"copy_slugs", "rename_folder", "verify"} {
		_, err := apply.Apply(p, f.Layout, apply.Faults{After: func(s string) error {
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

	res, err := apply.Apply(p, f.Layout, apply.Faults{}, now)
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
