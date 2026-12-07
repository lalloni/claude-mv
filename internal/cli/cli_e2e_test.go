package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/apply"
	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate/testfixture"
	"claude-mv/internal/plan"
)

type fakeProc map[int]string

func (p fakeProc) StartTime(pid int) (string, bool) { s, ok := p[pid]; return s, ok }

type world struct {
	f        *testfixture.Fixture
	base     string
	from, to string
	proc     fakeProc
	tty      bool
	now      time.Time
	stdin    string
}

func newWorld(t *testing.T) *world {
	t.Helper()
	f := testfixture.New(t)
	base, err := filepath.EvalSymlinks(f.Root)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{f: f, base: base, proc: fakeProc{}, now: time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)}
	w.from = filepath.Join(base, "work", "proj")
	w.to = filepath.Join(base, "work", "renamed")
	if err := os.MkdirAll(w.from, 0o755); err != nil {
		t.Fatal(err)
	}
	f.WriteFile(filepath.Join(w.from, "README"), "hi")
	f.AddProject(w.from, "s1", "s2")
	f.AddHistory(w.from, "s1")
	f.SetClaudeJSON(w.from)
	return w
}

// sessionWorld: FROM with s1..s3 (distinct mtimes, s1 newest) and existing TO.
func newSessionWorld(t *testing.T) *world {
	t.Helper()
	w := newWorld(t)
	if err := os.MkdirAll(w.to, 0o755); err != nil {
		t.Fatal(err)
	}
	w.f.AddProject(w.from, "s3")
	d := w.f.ProjectDir(w.from)
	for i, id := range []string{"s1", "s2", "s3"} {
		ts := time.Date(2026, 11, 30, 12-i, 0, 0, 0, time.UTC)
		if err := os.Chtimes(filepath.Join(d, id+".jsonl"), ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	return w
}

func (w *world) run(args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	env := Env{
		Home:      w.f.Root,
		IsTTY:     func() bool { return w.tty },
		Version:   "v0",
		CheckProc: func() error { return nil },
		Proc:      w.proc,
		Now:       func() time.Time { return w.now },
	}
	code := Run(args, strings.NewReader(w.stdin), &out, &errb, env)
	return code, out.String(), errb.String()
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestPlanOnlyChangesNothing(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to)
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	if !strings.Contains(out, w.from) || !strings.Contains(out, w.to) {
		t.Fatalf("plan output lacks pair: %s", out)
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("plan changed something")
	}
	code, out, _ = w.run("--from-dir", w.from, "--to-dir", w.to, "--json")
	var p plan.Plan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p.Mode != plan.ModeDir {
		t.Fatalf("json: code=%d out=%s", code, out)
	}
}

func TestApplyYesJSONResult(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	var r apply.Result
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if r.BackupID != "20261130T180000Z" || !r.FolderMoved || r.ResumeHint == "" {
		t.Fatalf("result %+v", r)
	}
	if exists(w.from) || !exists(filepath.Join(w.to, "README")) {
		t.Fatal("folder not moved")
	}
}

func TestApplyHumanOutputHasResumeHint(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--yes", "--apply")
	if code != 0 || !strings.Contains(out, "claude --resume") || !strings.Contains(out, "20261130T180000Z") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
}

func TestApplyWithoutTTYOrYesExits2(t *testing.T) {
	w := newWorld(t)
	code, _, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply")
	if code != 2 || errs == "" {
		t.Fatalf("code=%d err=%q", code, errs)
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("changed")
	}
}

func TestApplyTTYPromptDefaultsNo(t *testing.T) {
	w := newWorld(t)
	w.tty = true
	w.stdin = "\n"
	code, _, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply")
	if code != 0 || !strings.Contains(errs, "Proceed? [y/N]") || exists(w.to) {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	w.stdin = "y\n"
	code, _, _ = w.run("--from-dir", w.from, "--to-dir", w.to, "--apply")
	if code != 0 || !exists(w.to) {
		t.Fatalf("code=%d", code)
	}
}

func TestBlockedLiveSessionExits3AndAppliesNothing(t *testing.T) {
	w := newWorld(t)
	w.f.AddRunRecord(100, "t0", "s1", w.from)
	w.proc[100] = "t0"
	code, out, _ := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	if code != 3 {
		t.Fatalf("code=%d", code)
	}
	want := "Quit the Claude session(s) using " + w.from + ", then run in a separate terminal: claude-mv --from-dir " + w.from + " --to-dir " + w.to + " --apply"
	if !strings.Contains(out, want) {
		t.Fatalf("missing follow-up in %s", out)
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("applied while blocked")
	}
	code, out, _ = w.run("--from-dir", w.from, "--to-dir", w.to, "--json")
	var p plan.Plan
	if code != 3 || json.Unmarshal([]byte(out), &p) != nil || len(p.Blocked) == 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestConflictExits4(t *testing.T) {
	w := newWorld(t)
	d := w.f.AddProject(w.to)
	w.f.WriteFile(filepath.Join(d, "s1.jsonl"), `{"type":"user","cwd":"`+w.to+`"}`+"\n")
	code, _, _ := w.run("--from-dir", w.from, "--to-dir", w.to)
	if code != 4 {
		t.Fatalf("code=%d", code)
	}
}

func TestRestoreCommand(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	if code, _, _ := w.run("restore", "--json"); code != 0 {
		t.Fatal("restore latest failed")
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("not restored")
	}
	// explicit id after a second apply
	w.now = w.now.Add(time.Minute)
	w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	if code, _, e := w.run("restore", "--backup", "20261130T180100Z"); code != 0 {
		t.Fatal(e)
	}
	if !exists(w.from) {
		t.Fatal("not restored by id")
	}
}

func TestRestoreNoBackupsAndModified(t *testing.T) {
	w := newWorld(t)
	if code, _, errs := w.run("restore"); code != 1 || !strings.Contains(errs, "no backups") {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	w.f.WriteFile(filepath.Join(w.f.ProjectDir(w.to), "new.jsonl"), "{}\n")
	code, _, errs := w.run("restore")
	if code != 1 || !strings.Contains(errs, "--force") || !strings.Contains(errs, "renamed") {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	if code, _, e := w.run("restore", "--force"); code != 0 {
		t.Fatal(e)
	}
}

func TestBackupsCommandJSON(t *testing.T) {
	w := newWorld(t)
	w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	code, out, _ := w.run("backups", "--json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 1 || got[0]["id"] != "20261130T180000Z" {
		t.Fatalf("code=%d out=%s", code, out)
	}
	code, out, _ = w.run("backups")
	if code != 0 || !strings.Contains(out, "20261130T180000Z") {
		t.Fatalf("human: %s", out)
	}
}

func TestListSessionsOutput(t *testing.T) {
	w := newSessionWorld(t)
	code, out, _ := w.run("list-sessions", "--from-dir", w.from)
	if code != 0 || !strings.Contains(out, "s1") || !strings.Contains(out, "prompt s2") {
		t.Fatalf("code=%d out=%s", code, out)
	}
	code, out, _ = w.run("list-sessions", "--from-dir", w.from, "--json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 3 || got[0]["id"] != "s1" {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestSessionModeFlagsSelectUnion(t *testing.T) {
	w := newSessionWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--session", "s1", "--grep", "PROMPT S3", "--json")
	var p plan.Plan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	if p.Mode != plan.ModeSessions || strings.Join(p.SessionIDs, ",") != "s1,s3" {
		t.Fatalf("plan %+v", p)
	}
	if code, _, _ := w.run("--from-dir", w.from, "--to-dir", w.to, "--grep", "("); code != 2 {
		t.Fatalf("bad regex code=%d", code)
	}
	code, out, _ = w.run("--from-dir", w.from, "--to-dir", w.to, "--session", "s2", "--apply", "--yes", "--json")
	if code != 0 || !exists(filepath.Join(w.f.ProjectDir(w.to), "s2.jsonl")) || exists(filepath.Join(w.f.ProjectDir(w.from), "s2.jsonl")) {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestUsageErrors(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{w.from}, {"--from-dir", w.from}, {"--from-dir", w.from, "--to-dir", w.to, "--bogus"}, {"list-sessions"}, {"list-sessions", w.from}, {"restore", "a"}, {"restore", "a", "b"}, {"backups", "x"}, {"install-skill", "x"}, {"bogus"}, {}} {
		code, out, errs := w.run(args...)
		if code != 2 || errs == "" || out != "" {
			t.Fatalf("%v code=%d out=%q err=%q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{{"--from-dir", w.from, "--to-dir", w.to, "--help"}, {"-h"}, {"--help"}, {"restore", "-h"}, {"backups", "--help"}, {"list-sessions", "-h"}, {"help"}} {
		code, out, errs := w.run(args...)
		if code != 0 || !strings.Contains(out, "Usage") || errs != "" {
			t.Fatalf("%v code=%d out=%q err=%q", args, code, out, errs)
		}
	}
}

func TestFollowUpCommand(t *testing.T) {
	dir := &plan.Plan{Mode: plan.ModeDir, From: "/a/foo", To: "/a/bar"}
	ses := &plan.Plan{Mode: plan.ModeSessions, From: "/a/foo", To: "/a/bar", SessionIDs: []string{"s1", "s3"}}
	odd := &plan.Plan{Mode: plan.ModeDir, From: "/a/my proj", To: "/a/it's"}
	dash := &plan.Plan{Mode: plan.ModeSessions, From: "-a", To: "/b", SessionIDs: []string{"-s1", "s2"}}
	tests := []struct {
		name       string
		p          *plan.Plan
		noMv       bool
		dir, cjson string
		want       string
	}{
		{"dir", dir, false, "", "", "claude-mv --from-dir /a/foo --to-dir /a/bar --apply"},
		{"dir no-mv", dir, true, "", "", "claude-mv --from-dir /a/foo --to-dir /a/bar --no-mv --apply"},
		{"sessions", ses, false, "", "", "claude-mv --from-dir /a/foo --to-dir /a/bar --session s1 --session s3 --apply"},
		{"sessions no-mv", ses, true, "", "", "claude-mv --from-dir /a/foo --to-dir /a/bar --session s1 --session s3 --no-mv --apply"},
		{"claude paths", dir, false, "/c/d", "/c/j.json", "claude-mv --from-dir /a/foo --to-dir /a/bar --claude-dir /c/d --claude-json /c/j.json --apply"},
		{"quoting", odd, false, "/x y", "", `claude-mv --from-dir '/a/my proj' --to-dir '/a/it'\''s' --claude-dir '/x y' --apply`},
		{"leading dash", dash, false, "-c", "", "claude-mv --from-dir=-a --to-dir /b --session=-s1 --session s2 --claude-dir=-c --apply"},
	}
	for _, tc := range tests {
		if got := followUpCommand(tc.p, tc.noMv, tc.dir, tc.cjson); got != tc.want {
			t.Errorf("%s: got %q want %q", tc.name, got, tc.want)
		}
	}
}

func TestLiveHintSessionModeKeepsRequest(t *testing.T) {
	w := newSessionWorld(t)
	w.f.AddRunRecord(100, "t0", "s1", w.from)
	w.proc[100] = "t0"
	code, out, _ := w.run("--from-dir", w.from, "--to-dir", w.to, "--session", "s1", "--no-mv")
	want := "claude-mv --from-dir " + w.from + " --to-dir " + w.to + " --session s1 --no-mv --apply"
	if code != 3 || !strings.Contains(out, want) {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

// hookProc runs fn on every StartTime call (which happens after the plan has
// hashed .claude.json), then reports every pid as dead.
type hookProc struct{ fn func() }

func (h hookProc) StartTime(int) (string, bool) { h.fn(); return "", false }

func TestApplyClaudeJSONChangedExits1WithRetryHint(t *testing.T) {
	w := newWorld(t)
	w.f.AddRunRecord(100, "t0", "s1", w.from)
	w.proc = nil
	env := func() (int, string, string) {
		var out, errb bytes.Buffer
		e := Env{Home: w.f.Root, IsTTY: func() bool { return false }, CheckProc: func() error { return nil },
			Now:  func() time.Time { return w.now },
			Proc: hookProc{func() { w.f.SetClaudeJSON(w.from, "/changed") }}}
		c := Run([]string{"--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"}, strings.NewReader(""), &out, &errb, e)
		return c, out.String(), errb.String()
	}
	code, out, errs := env()
	if code != 1 || out != "" || !strings.Contains(errs, "Retry") || !strings.Contains(errs, ".claude.json changed") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("changed despite error")
	}
}

func TestApplyGenericErrorExits1WithText(t *testing.T) {
	w := newWorld(t)
	// Same-second backup id already taken: apply must fail before changing anything.
	if err := os.MkdirAll(filepath.Join(w.f.Layout.BackupsDir(), "20261130T180000Z"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	if code != 1 || out != "" || !strings.Contains(errs, "already exists") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("changed despite error")
	}
}

func TestWarningsPrintedHumanAndJSON(t *testing.T) {
	w := newWorld(t)
	plain := filepath.Join(w.base, "work", "plain")
	if err := os.MkdirAll(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, _ := w.run("--from-dir", plain, "--to-dir", filepath.Join(w.base, "work", "plain2"))
	if code != 0 || !strings.Contains(out, "WARNING: no Claude state found for "+plain) {
		t.Fatalf("code=%d out=%s", code, out)
	}
	code, out, errs := w.run("--from-dir", plain, "--to-dir", filepath.Join(w.base, "work", "plain2"), "--json")
	var p map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil {
		t.Fatalf("code=%d out=%s", code, out)
	}
	if ws, _ := p["warnings"].([]any); len(ws) != 1 || !strings.Contains(errs, "WARNING: no Claude state") {
		t.Fatalf("warnings %v stderr %s", p["warnings"], errs)
	}
}

func TestApplyFailureJSONIsOneDocument(t *testing.T) {
	w := newWorld(t)
	if err := os.MkdirAll(filepath.Join(w.f.Layout.BackupsDir(), "20261130T180000Z"), 0o755); err != nil {
		t.Fatal(err)
	}
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes", "--json")
	var doc map[string]string
	dec := json.NewDecoder(strings.NewReader(out))
	if code != 1 || dec.Decode(&doc) != nil || dec.More() {
		t.Fatalf("code=%d out=%q err=%s", code, out, errs)
	}
	if !strings.Contains(doc["error"], "already exists") || doc["backup_id"] != "" || !strings.Contains(errs, "Nothing was changed") {
		t.Fatalf("doc %v err %s", doc, errs)
	}
}

func TestApplyFailureAfterBackupReportsRollbackAndID(t *testing.T) {
	w := newWorld(t)
	parent := filepath.Dir(w.to)
	if err := os.Chmod(parent, 0o555); err != nil { // the folder rename will fail
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(parent, 0o755) })
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes", "--json")
	var doc map[string]string
	if code != 1 || json.Unmarshal([]byte(out), &doc) != nil {
		t.Fatalf("code=%d out=%q err=%s", code, out, errs)
	}
	if doc["backup_id"] != "20261130T180000Z" || !strings.Contains(doc["error"], "rolled back") ||
		strings.Contains(errs, "Nothing was changed") || !strings.Contains(errs, "Rolled back (backup 20261130T180000Z kept)") {
		t.Fatalf("doc %v err %s", doc, errs)
	}
	if !exists(w.from) || exists(w.f.ProjectDir(w.to)) {
		t.Fatal("not rolled back")
	}
}

func TestApplyRollbackFailedIsNotNothingChanged(t *testing.T) {
	// A rewrite_claude_json failure whose rollback failed too: the typed
	// rollback error must win over ErrClaudeJSONChanged.
	err := &apply.RollbackError{Cause: apply.ErrClaudeJSONChanged, Err: os.ErrPermission, BackupID: "20261130T180000Z"}
	var out, errb bytes.Buffer
	code := failApply(&out, &errb, true, err, &apply.Result{BackupID: "20261130T180000Z"}, "claude-mv a b --apply")
	if code != 1 || strings.Contains(errb.String(), "Nothing was changed") || strings.Contains(errb.String(), "Retry") ||
		!strings.Contains(errb.String(), "claude-mv restore --backup 20261130T180000Z --force") {
		t.Fatalf("code=%d err=%s", code, errb.String())
	}
	var doc map[string]string
	if json.Unmarshal(out.Bytes(), &doc) != nil || doc["backup_id"] != "20261130T180000Z" || !strings.Contains(doc["error"], "rollback FAILED") {
		t.Fatalf("doc %s", out.String())
	}
}

func TestApplyInterruptedBeforeBackup(t *testing.T) {
	w := newWorld(t)
	sig := make(chan os.Signal, 1)
	sig <- os.Interrupt
	var out, errb bytes.Buffer
	env := Env{Home: w.f.Root, IsTTY: func() bool { return false }, CheckProc: func() error { return nil },
		Now: func() time.Time { return w.now }, Proc: w.proc, Signals: sig}
	code := Run([]string{"--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"}, strings.NewReader(""), &out, &errb, env)
	if code != 1 || !strings.Contains(errb.String(), "interrupted") || !strings.Contains(errb.String(), "Nothing was changed") {
		t.Fatalf("code=%d err=%s", code, errb.String())
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("changed")
	}
	var o2, e2 bytes.Buffer
	failApply(&o2, &e2, false, fmt.Errorf("after copy_slugs: %w; rolled back from backup X", apply.ErrInterrupted), &apply.Result{BackupID: "X"}, "")
	if !strings.Contains(e2.String(), "Interrupted; rolled back (backup X kept)") {
		t.Fatalf("err %s", e2.String())
	}
}

func TestApplyAndRestoreRefuseWhileLocked(t *testing.T) {
	w := newWorld(t)
	unlock, err := backup.Lock(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	code, _, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes")
	if code != 1 || !strings.Contains(errs, "another claude-mv") {
		t.Fatalf("apply code=%d err=%s", code, errs)
	}
	unlock()
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	unlock, err = backup.Lock(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if code, _, errs := w.run("restore"); code != 1 || !strings.Contains(errs, "another claude-mv") {
		t.Fatalf("restore code=%d err=%s", code, errs)
	}
	unlock()
	if code, _, e := w.run("restore"); code != 0 {
		t.Fatal(e)
	}
	u, err := backup.Lock(w.f.Layout) // released after restore
	if err != nil {
		t.Fatal(err)
	}
	u()
}

func TestApplyRefusesSessionThatBecameLive(t *testing.T) {
	w := newWorld(t)
	w.f.AddRunRecord(100, "t0", "s1", w.from)
	calls := 0
	var out, errb bytes.Buffer
	env := Env{Home: w.f.Root, IsTTY: func() bool { return false }, CheckProc: func() error { return nil },
		Now: func() time.Time { return w.now },
		// Dead while planning, live at apply time.
		Proc: funcProc(func(int) (string, bool) { calls++; return "t0", calls > 1 })}
	code := Run([]string{"--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"}, strings.NewReader(""), &out, &errb, env)
	if code != 1 || !strings.Contains(errb.String(), "became live") || !strings.Contains(errb.String(), "separate terminal: claude-mv ") {
		t.Fatalf("code=%d err=%s", code, errb.String())
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("changed")
	}
}

type funcProc func(int) (string, bool)

func (f funcProc) StartTime(pid int) (string, bool) { return f(pid) }

func TestRestoreKeepsEditsAndForceFallback(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	h := w.f.Layout.HistoryPath()
	fh, _ := os.OpenFile(h, os.O_APPEND|os.O_WRONLY, 0)
	fh.WriteString(`{"display":"x","project":"/elsewhere","sessionId":"o"}` + "\n")
	fh.Close()
	cj, _ := os.ReadFile(w.f.Layout.ClaudeJSON)
	w.f.WriteFile(w.f.Layout.ClaudeJSON, strings.Replace(string(cj), `"projects": {`, `"projects": {"/new/trust": {"hasTrustDialogAccepted": true},`, 1))
	code, _, errs := w.run("restore")
	if code != 0 || strings.Contains(errs, "WARNING") {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	hb, _ := os.ReadFile(h)
	cb, _ := os.ReadFile(w.f.Layout.ClaudeJSON)
	if !strings.Contains(string(hb), `"/elsewhere"`) || !strings.Contains(string(hb), `"project":"`+w.from+`"`) ||
		!strings.Contains(string(cb), "/new/trust") || !strings.Contains(string(cb), `"`+w.from+`"`) || strings.Contains(string(cb), `"`+w.to+`"`) {
		t.Fatalf("history %s\ncj %s", hb, cb)
	}

	// A second apply, then something rewrites history: plain restore refuses,
	// --force byte-restores and says so.
	w.now = w.now.Add(time.Minute)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	w.f.WriteFile(h, `{"project":"/compacted"}`+"\n")
	code, _, errs = w.run("restore")
	if code != 1 || !strings.Contains(errs, "history.jsonl") || !strings.Contains(errs, "--force") || !exists(w.to) {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	code, _, errs = w.run("restore", "--force")
	if code != 0 || !strings.Contains(errs, "WARNING: restored byte-for-byte") || !exists(w.from) {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

func TestEmptyHomeNeedsExplicitPaths(t *testing.T) {
	w := newWorld(t)
	run := func(args ...string) (int, string) {
		var out, errb bytes.Buffer
		env := Env{IsTTY: func() bool { return false }, CheckProc: func() error { return nil }, Proc: w.proc, Now: func() time.Time { return w.now },
			Cwd: func() (string, error) { return w.base, nil }}
		return Run(args, strings.NewReader(""), &out, &errb, env), errb.String()
	}
	for _, args := range [][]string{{"--from-dir", w.from, "--to-dir", w.to}, {"restore"}, {"backups"}, {"list-sessions", "--from-dir", w.from}, {"--from-dir", w.from, "--to-dir", w.to, "--claude-dir", w.f.Layout.ClaudeDir}} {
		if code, errs := run(args...); code != 2 || !strings.Contains(errs, "home directory") {
			t.Errorf("%v: code=%d err=%s", args, code, errs)
		}
	}
	if code, errs := run("--from-dir", w.from, "--to-dir", w.to, "--claude-dir", w.f.Layout.ClaudeDir, "--claude-json", w.f.Layout.ClaudeJSON); code != 0 {
		t.Fatalf("explicit paths: code=%d err=%s", code, errs)
	}
	if code, errs := run("install-skill"); code != 1 || !strings.Contains(errs, "home directory") {
		t.Fatalf("install-skill: code=%d err=%s", code, errs)
	}
}

func TestRestoreOlderChainedBackupExplainsCauseAndHint(t *testing.T) {
	w := newWorld(t)
	third := filepath.Join(w.base, "work", "third")
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	w.now = w.now.Add(time.Minute)
	if code, _, e := w.run("--from-dir", w.to, "--to-dir", third, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	ms, err := backup.List(w.f.Layout)
	if err != nil || len(ms) != 2 {
		t.Fatalf("backups=%v err=%v", ms, err)
	}
	code, _, errs := w.run("restore", "--backup", ms[1].ID, "--force")
	if code != 1 || !strings.Contains(errs, "neither "+w.from+" nor "+w.to) ||
		!strings.Contains(errs, "if a later move superseded this backup, restore the newer backup first") {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

func TestMovePlanWithFlags(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to)
	if code != 0 || !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+w.to) || !strings.Contains(out, "Nothing changed") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	// Any order, and the --flag=value form.
	code, out, errs = w.run("--json", "--to-dir="+w.to, "--from-dir="+w.from)
	var p plan.Plan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p.Mode != plan.ModeDir || p.From != w.from || p.To != w.to {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("plan changed something")
	}
}

func TestMovePositionalRejectedWithHint(t *testing.T) {
	w := newWorld(t)
	for _, tc := range []struct {
		args []string
		word string
	}{
		{[]string{w.from, w.to}, w.from},
		{[]string{w.from, w.to, "--apply", "--yes"}, w.from},
		{[]string{"--from-dir", w.from, w.to}, w.to},
		{[]string{"--from-dir", w.from, "--to-dir", w.to, "extra"}, "extra"},
	} {
		code, out, errs := w.run(tc.args...)
		want := "claude-mv: unexpected argument \"" + tc.word + "\"\nuse --from-dir/--to-dir/--session\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || !strings.Contains(errs, "Usage:") {
			t.Fatalf("%v: code=%d out=%q err=%q", tc.args, code, out, errs)
		}
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("changed")
	}
}

func TestMoveApplyRequiresYesWithoutTTY(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{
		{"--from-dir", w.from, "--to-dir", w.to, "--apply"},
		{"--apply", "--to-dir", w.to, "--from-dir", w.from, "--json"},
	} {
		code, out, errs := w.run(args...)
		if code != 2 || out != "" || !strings.Contains(errs, "--apply needs an interactive terminal or --yes") {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errs)
		}
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("changed")
	}
}

// shellWords splits s like a POSIX shell for the subset followUpCommand
// emits: blanks separate words, '...' quotes literally, and a backslash
// outside quotes escapes the next character. Any other shell-special
// character outside quotes fails the test, since a shell would expand it.
func shellWords(t *testing.T, s string) []string {
	t.Helper()
	var words []string
	var cur strings.Builder
	inWord, inQuote := false, false
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch {
		case inQuote:
			if r == '\'' {
				inQuote = false
			} else {
				cur.WriteRune(r)
			}
		case r == '\'':
			inQuote, inWord = true, true
		case r == '\\':
			if i+1 == len(rs) {
				t.Fatalf("trailing backslash in %q", s)
			}
			i++
			cur.WriteRune(rs[i])
			inWord = true
		case r == ' ':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		case strings.ContainsRune("\"$`!*?[]{}()<>|&;#~\t\n", r) || r > 127:
			t.Fatalf("unquoted %q in %q", r, s)
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inQuote {
		t.Fatalf("unterminated quote in %q", s)
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

func TestFollowUpCommandRoundTrips(t *testing.T) {
	tests := []struct {
		name       string
		p          *plan.Plan
		noMv       bool
		dir, cjson string
	}{
		{"space", &plan.Plan{Mode: plan.ModeDir, From: "/a/my proj", To: "/b/new home"}, false, "", ""},
		{"quote", &plan.Plan{Mode: plan.ModeDir, From: "/a/it's", To: "/b/'quoted'"}, true, "", ""},
		{"dollar", &plan.Plan{Mode: plan.ModeSessions, From: "/a/$HOME", To: "/b/${x}", SessionIDs: []string{"s1", "s$2"}}, false, "/c/$d", ""},
		{"backtick", &plan.Plan{Mode: plan.ModeDir, From: "/a/`id`", To: "/b/$(id)"}, false, "", "/j/`x`.json"},
		{"leading dash", &plan.Plan{Mode: plan.ModeSessions, From: "-a b", To: "--to-dir", SessionIDs: []string{"-s1", "--apply"}}, true, "-c", "-j k"},
		{"non-ascii", &plan.Plan{Mode: plan.ModeDir, From: "/a/ünïcødé", To: "/b/日本"}, false, "/c/é", ""},
		{"inner dash and equals", &plan.Plan{Mode: plan.ModeSessions, From: "/a/-x", To: "/b/a=b", SessionIDs: []string{"a=b"}}, false, "", ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cmd := followUpCommand(tc.p, tc.noMv, tc.dir, tc.cjson)
			words := shellWords(t, cmd)
			if len(words) == 0 || words[0] != "claude-mv" {
				t.Fatalf("words = %q", words)
			}
			pf, err := parseFlags(moveSpecs(), words[1:])
			if err != nil {
				t.Fatalf("%s: %v", cmd, err)
			}
			for name, want := range map[string]string{"from-dir": tc.p.From, "to-dir": tc.p.To, "claude-dir": tc.dir, "claude-json": tc.cjson} {
				got, ok := pf.Value(name)
				if want == "" {
					if pf.Has(name) {
						t.Fatalf("%s: unexpected --%s", cmd, name)
					}
					continue
				}
				if !ok || got != want || pf.Bare(name) {
					t.Fatalf("%s: --%s = %q (%v), want %q", cmd, name, got, ok, want)
				}
			}
			var wantIDs []string
			if tc.p.Mode == plan.ModeSessions {
				wantIDs = tc.p.SessionIDs
			}
			if got := pf.Values("session"); strings.Join(got, "\x00") != strings.Join(wantIDs, "\x00") || pf.Bare("session") {
				t.Fatalf("%s: sessions = %q, want %q", cmd, got, wantIDs)
			}
			if !pf.Flag("apply") || pf.Flag("no-mv") != tc.noMv || pf.Flag("yes") || pf.Flag("json") || pf.Has("grep") {
				t.Fatalf("%s: flags wrong", cmd)
			}
		})
	}
}

func TestApplyFailureHintUsesBackupFlag(t *testing.T) {
	// Pins the hint text the move command prints. (The first line is the
	// apply engine's own error text, which this command does not rewrite.)
	err := &apply.RollbackError{Cause: os.ErrPermission, Err: os.ErrPermission, BackupID: "20261130T180000Z"}
	var out, errb bytes.Buffer
	failApply(&out, &errb, false, err, &apply.Result{BackupID: "20261130T180000Z"}, "")
	lines := strings.Split(strings.TrimSuffix(errb.String(), "\n"), "\n")
	want := "The rollback did not complete; files may be partly changed. Review them, then run: claude-mv restore --backup 20261130T180000Z --force"
	if len(lines) != 2 || lines[1] != want {
		t.Fatalf("err=%s", errb.String())
	}
}

func TestPrintResultMentionsRemovedSourceDirs(t *testing.T) {
	base := apply.Result{BackupID: "B1", ResumeHint: "cd /x && claude --resume", SourceDirsKept: []apply.SourceKept{}}

	var none bytes.Buffer
	printResult(&none, &base)
	if strings.Contains(none.String(), "old session folder") {
		t.Fatalf("nothing removed or kept, yet output mentions it:\n%s", none.String())
	}

	removed := base
	removed.SourceDirsRemoved = 2
	var b bytes.Buffer
	printResult(&b, &removed)
	if !strings.Contains(b.String(), "Removed 2 old session folder(s)") || strings.Contains(b.String(), "Kept old") {
		t.Fatalf("removed output:\n%s", b.String())
	}

	kept := base
	kept.SourceDirsRemoved = 1
	kept.SourceDirsKept = []apply.SourceKept{
		{Slug: "-a-b", Reason: "source changed after copy"},
		{Slug: "-a-c", Reason: "destination incomplete: x is missing at the destination"},
	}
	b.Reset()
	printResult(&b, &kept)
	for _, want := range []string{
		"Removed 1 old session folder(s)",
		"Kept old session folder -a-b: source changed after copy",
		"Kept old session folder -a-c: destination incomplete: x is missing at the destination",
	} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("output lacks %q:\n%s", want, b.String())
		}
	}

	onlyKept := base
	onlyKept.SourceDirsKept = kept.SourceDirsKept[:1]
	b.Reset()
	printResult(&b, &onlyKept)
	if strings.Contains(b.String(), "Removed") || !strings.Contains(b.String(), "Kept old session folder -a-b") {
		t.Fatalf("only-kept output:\n%s", b.String())
	}
}

func TestApplyJSONIncludesSourceDirFields(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes", "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if _, ok := m["source_dirs_removed"]; !ok {
		t.Fatalf("no source_dirs_removed: %s", out)
	}
	if string(m["source_dirs_kept"]) != "[]" {
		t.Fatalf("source_dirs_kept = %s, want []", m["source_dirs_kept"])
	}
	var n int
	if err := json.Unmarshal(m["source_dirs_removed"], &n); err != nil || n < 1 {
		t.Fatalf("source_dirs_removed = %s, want >= 1", m["source_dirs_removed"])
	}
}
