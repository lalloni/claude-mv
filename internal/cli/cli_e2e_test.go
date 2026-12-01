package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/apply"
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
	code, out, errs := w.run(w.from, w.to)
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	if !strings.Contains(out, w.from) || !strings.Contains(out, w.to) {
		t.Fatalf("plan output lacks pair: %s", out)
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("plan changed something")
	}
	code, out, _ = w.run(w.from, w.to, "--json")
	var p plan.Plan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p.Mode != plan.ModeDir {
		t.Fatalf("json: code=%d out=%s", code, out)
	}
}

func TestApplyYesJSONResult(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run(w.from, w.to, "--apply", "--yes", "--json")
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
	code, out, errs := w.run(w.from, w.to, "--yes", "--apply")
	if code != 0 || !strings.Contains(out, "claude --resume") || !strings.Contains(out, "20261130T180000Z") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
}

func TestApplyWithoutTTYOrYesExits2(t *testing.T) {
	w := newWorld(t)
	code, _, errs := w.run(w.from, w.to, "--apply")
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
	code, _, errs := w.run(w.from, w.to, "--apply")
	if code != 0 || !strings.Contains(errs, "Proceed? [y/N]") || exists(w.to) {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	w.stdin = "y\n"
	code, _, _ = w.run(w.from, w.to, "--apply")
	if code != 0 || !exists(w.to) {
		t.Fatalf("code=%d", code)
	}
}

func TestBlockedLiveSessionExits3AndAppliesNothing(t *testing.T) {
	w := newWorld(t)
	w.f.AddRunRecord(100, "t0", "s1", w.from)
	w.proc[100] = "t0"
	code, out, _ := w.run(w.from, w.to, "--apply", "--yes")
	if code != 3 {
		t.Fatalf("code=%d", code)
	}
	want := "Quit the Claude session(s) using " + w.from + ", then run in a separate terminal: claude-mv " + w.from + " " + w.to + " --apply"
	if !strings.Contains(out, want) {
		t.Fatalf("missing follow-up in %s", out)
	}
	if !exists(w.from) || exists(w.to) || exists(w.f.Layout.BackupsDir()) {
		t.Fatal("applied while blocked")
	}
	code, out, _ = w.run(w.from, w.to, "--json")
	var p plan.Plan
	if code != 3 || json.Unmarshal([]byte(out), &p) != nil || len(p.Blocked) == 0 {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestConflictExits4(t *testing.T) {
	w := newWorld(t)
	d := w.f.AddProject(w.to)
	w.f.WriteFile(filepath.Join(d, "s1.jsonl"), `{"type":"user","cwd":"`+w.to+`"}`+"\n")
	code, _, _ := w.run(w.from, w.to)
	if code != 4 {
		t.Fatalf("code=%d", code)
	}
}

func TestRestoreCommand(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run(w.from, w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	if code, _, _ := w.run("restore"+"", "--json"); code != 0 {
		t.Fatal("restore latest failed")
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("not restored")
	}
	// explicit id after a second apply
	w.now = w.now.Add(time.Minute)
	w.run(w.from, w.to, "--apply", "--yes")
	if code, _, e := w.run("restore", "20261130T180100Z"); code != 0 {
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
	w.run(w.from, w.to, "--apply", "--yes")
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
	w.run(w.from, w.to, "--apply", "--yes")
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
	code, out, _ := w.run("list-sessions", w.from)
	if code != 0 || !strings.Contains(out, "s1") || !strings.Contains(out, "prompt s2") {
		t.Fatalf("code=%d out=%s", code, out)
	}
	code, out, _ = w.run("list-sessions", w.from, "--json")
	var got []map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &got) != nil || len(got) != 3 || got[0]["id"] != "s1" {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestPickParsesRangesAndAll(t *testing.T) {
	got, err := parseSelection("1,3,5-7", 7)
	want := []int{1, 3, 5, 6, 7}
	if err != nil || len(got) != len(want) {
		t.Fatalf("%v %v", got, err)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("%v", got)
		}
	}
	if got, _ := parseSelection("all", 3); len(got) != 3 {
		t.Fatalf("all: %v", got)
	}
	for _, bad := range []string{"0", "8", "x", "3-1", "1,,2"} {
		if _, err := parseSelection(bad, 7); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}

	w := newSessionWorld(t)
	w.tty = true
	w.stdin = "1,3\n"
	code, out, errs := w.run(w.from, w.to, "--pick", "--json")
	_ = out
	if code != 2 {
		t.Fatalf("pick+json code=%d err=%s", code, errs)
	}
	code, out, errs = w.run(w.from, w.to, "--pick")
	if code != 0 || !strings.Contains(out, "s1") || !strings.Contains(out, "s3") || strings.Contains(out, "s2") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	w.stdin = "\n"
	code, _, errs = w.run(w.from, w.to, "--pick")
	if code != 0 || !strings.Contains(errs, "Aborted.") {
		t.Fatalf("abort code=%d err=%s", code, errs)
	}
	w.tty = false
	if code, _, _ := w.run(w.from, w.to, "--pick"); code != 2 {
		t.Fatalf("no tty code=%d", code)
	}
}

func TestPickWithJSONExits2(t *testing.T) {
	w := newSessionWorld(t)
	w.tty = true
	w.stdin = "all\n"
	if code, _, _ := w.run(w.from, w.to, "--pick", "--json"); code != 2 {
		t.Fatalf("code=%d", code)
	}
}

func TestSessionModeFlagsSelectUnion(t *testing.T) {
	w := newSessionWorld(t)
	code, out, errs := w.run(w.from, w.to, "--session", "s1", "--grep", "PROMPT S3", "--json")
	var p plan.Plan
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	if p.Mode != plan.ModeSessions || strings.Join(p.SessionIDs, ",") != "s1,s3" {
		t.Fatalf("plan %+v", p)
	}
	if code, _, _ := w.run(w.from, w.to, "--grep", "("); code != 2 {
		t.Fatalf("bad regex code=%d", code)
	}
	code, out, _ = w.run(w.from, w.to, "--session", "s2", "--apply", "--yes", "--json")
	if code != 0 || !exists(filepath.Join(w.f.ProjectDir(w.to), "s2.jsonl")) || exists(filepath.Join(w.f.ProjectDir(w.from), "s2.jsonl")) {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestUsageErrors(t *testing.T) {
	w := newWorld(t)
	for _, args := range [][]string{{w.from}, {w.from, w.to, "--bogus"}, {"list-sessions"}} {
		if code, _, errs := w.run(args...); code != 2 || errs == "" {
			t.Fatalf("%v code=%d", args, code)
		}
	}
	if code, _, _ := w.run(w.from, w.to, "--help"); code != 0 {
		t.Fatalf("help code=%d", code)
	}
}
