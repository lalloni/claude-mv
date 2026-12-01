package plan_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate/testfixture"
	"claude-mv/internal/plan"
	"claude-mv/internal/slug"
)

type fakeProc map[int]string

func (f fakeProc) StartTime(pid int) (string, bool) {
	s, ok := f[pid]
	return s, ok
}

const t0 = "Fri Nov 27 00:43:33 2026"

func noCheck() error { return nil }

func dirReq(f *testfixture.Fixture, from, to string) plan.Request {
	return plan.Request{From: from, To: to, NoMv: true, Layout: f.Layout, CheckProc: noCheck}
}

func sessReq(f *testfixture.Fixture, from, to string, ids ...string) plan.Request {
	return plan.Request{From: from, To: to, SessionIDs: ids, Layout: f.Layout, CheckProc: noCheck}
}

func build(t *testing.T, req plan.Request, p fakeProc) *plan.Plan {
	t.Helper()
	if p == nil {
		p = fakeProc{}
	}
	got, err := plan.Build(req, p)
	if err != nil {
		t.Fatal(err)
	}
	if got.Blocked == nil || got.Pairs == nil || got.SessionIDs == nil || got.KeyMoves == nil {
		t.Fatalf("nil slices in plan: %+v", got)
	}
	return got
}

func codes(p *plan.Plan) []string {
	out := []string{}
	for _, b := range p.Blocked {
		out = append(out, b.Code)
	}
	return out
}

func has(p *plan.Plan, code string) bool {
	for _, b := range p.Blocked {
		if b.Code == code {
			return true
		}
	}
	return false
}

func clean(t *testing.T, p *plan.Plan) {
	t.Helper()
	if len(p.Blocked) != 0 || p.ExitCode() != 0 {
		t.Fatalf("unexpected blockers %+v", p.Blocked)
	}
}

// realDir returns a temp dir with symlinks resolved (macOS /var -> /private/var).
func realDir(t *testing.T) string {
	t.Helper()
	d, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func mkdir(t *testing.T, p string) {
	t.Helper()
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDirPlanPairsAndKeyMoves(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/a/foo/sub", "s2", "s3")
	f.AddProject("/a/foo-bar", "s4")
	f.SetClaudeJSON("/a/foo", "/a/foo/sub", "/a/foo-bar", "/other")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	clean(t, p)
	if p.Mode != "dir" || p.From != "/a/foo" || p.To != "/b/foo" || p.MoveFolder {
		t.Fatalf("header %+v", p)
	}
	if len(p.Pairs) != 2 {
		t.Fatalf("pairs %+v", p.Pairs)
	}
	want := []struct {
		from, to string
		n        int
	}{{"/a/foo", "/b/foo", 1}, {"/a/foo/sub", "/b/foo/sub", 2}}
	for i, w := range want {
		pr := p.Pairs[i]
		if pr.From != w.from || pr.To != w.to || pr.FromSlug != slug.Slug(w.from) || pr.ToSlug != slug.Slug(w.to) ||
			pr.Sessions != w.n || pr.Bytes == 0 || len(pr.Conflicts) != 0 {
			t.Errorf("pair %d %+v", i, pr)
		}
	}
	wantKeys := []plan.KeyMove{{From: "/a/foo", To: "/b/foo"}, {From: "/a/foo/sub", To: "/b/foo/sub"}}
	if !reflect.DeepEqual(p.KeyMoves, wantKeys) {
		t.Errorf("key moves %+v", p.KeyMoves)
	}
	raw, err := os.ReadFile(f.Layout.ClaudeJSON)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	if p.ClaudeJSONSHA256 != hex.EncodeToString(sum[:]) {
		t.Errorf("sha %q", p.ClaudeJSONSHA256)
	}
	if len(p.SessionIDs) != 0 {
		t.Errorf("session ids %v", p.SessionIDs)
	}
}

func TestDirPlanClaudeJSONAbsent(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	clean(t, p)
	if p.ClaudeJSONSHA256 != "" || len(p.KeyMoves) != 0 {
		t.Fatalf("got %+v", p)
	}
}

func TestDirPlanInvalidClaudeJSON(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.WriteFile(f.Layout.ClaudeJSON, "{not json")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	if !has(p, "invalid") || p.ExitCode() != 2 {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanBlockedByLiveSessionInside(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddRunRecord(100, t0, "s1", "/a/foo/sub")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), fakeProc{100: t0})
	if !reflect.DeepEqual(codes(p), []string{"live_session"}) || p.ExitCode() != 3 {
		t.Fatalf("got %+v", p.Blocked)
	}
	if !strings.Contains(p.Blocked[0].Detail, "s1") || !strings.Contains(p.Blocked[0].Detail, "100") {
		t.Errorf("detail %q", p.Blocked[0].Detail)
	}
}

func TestDirPlanIgnoresLiveSessionElsewhere(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddRunRecord(100, t0, "x1", "/a/foo-bar")
	f.AddRunRecord(101, t0, "x2", "/other")
	f.AddRunRecord(102, t0, "x3", "/a/foo") // pid reused: start time differs
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), fakeProc{100: t0, 101: t0, 102: "Sat Nov 28 01:00:00 2026"})
	clean(t, p)
}

func TestDirPlanConflictOnExistingNonEmptySlugDir(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	dst := f.AddProject("/b/foo")
	f.WriteFile(filepath.Join(dst, "s1.jsonl"), `{"type":"user","cwd":"/b/foo"}`+"\n")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	if !reflect.DeepEqual(codes(p), []string{"conflict"}) || p.ExitCode() != 4 {
		t.Fatalf("got %+v", p.Blocked)
	}
	if !reflect.DeepEqual(p.Pairs[0].Conflicts, []string{filepath.Join(dst, "s1.jsonl")}) {
		t.Errorf("conflicts %v", p.Pairs[0].Conflicts)
	}
}

func TestDirPlanConflictOnFileVsDirectory(t *testing.T) {
	f := testfixture.New(t)
	src := f.AddProject("/a/foo", "s1")
	f.WriteFile(filepath.Join(src, "memory", "notes.md"), "x")
	dst := f.AddProject("/b/foo")
	f.WriteFile(filepath.Join(dst, "memory"), "a file, not a dir")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	if !has(p, "conflict") || !reflect.DeepEqual(p.Pairs[0].Conflicts, []string{filepath.Join(dst, "memory")}) {
		t.Fatalf("got %+v %+v", p.Blocked, p.Pairs)
	}
}

func TestDirPlanEmptyExistingSlugDirIsFine(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/b/foo")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	clean(t, p)
}

func TestDirPlanIdenticalFileIsNotConflict(t *testing.T) {
	f := testfixture.New(t)
	src := f.AddProject("/a/foo", "s1", "s2")
	f.WriteFile(filepath.Join(src, "memory", "notes.md"), "same")
	// s1 identical to the rewritten source, s2 identical to the raw source,
	// memory/notes.md identical, extra.txt only in the destination.
	dst := f.AddProject("/b/foo", "s1")
	raw, err := os.ReadFile(filepath.Join(src, "s2.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	f.WriteFile(filepath.Join(dst, "s2.jsonl"), string(raw))
	f.WriteFile(filepath.Join(dst, "memory", "notes.md"), "same")
	f.WriteFile(filepath.Join(dst, "extra.txt"), "mine")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	clean(t, p)
}

func TestDirPlanConflictWhenClaudeJSONHasTo(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.SetClaudeJSON("/a/foo", "/a/foo/sub", "/b/foo/sub")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	if !reflect.DeepEqual(codes(p), []string{"conflict"}) || !strings.Contains(p.Blocked[0].Detail, "/b/foo/sub") {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanRefusesToExistingDir(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from, to := filepath.Join(base, "foo"), filepath.Join(base, "bar")
	mkdir(t, from)
	mkdir(t, to)
	f.AddProject(from, "s1")
	req := dirReq(f, from, to)
	req.NoMv = false
	p := build(t, req, nil)
	if !reflect.DeepEqual(codes(p), []string{"invalid"}) || p.ExitCode() != 2 || !p.MoveFolder {
		t.Fatalf("move: %+v", p.Blocked)
	}
	req.NoMv = true
	p = build(t, req, nil)
	clean(t, p)
	if p.MoveFolder {
		t.Fatal("no-mv plan moves folder")
	}
}

func TestDirPlanMoveFolderRequiresExistingFrom(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	req := dirReq(f, filepath.Join(base, "gone"), filepath.Join(base, "bar"))
	req.NoMv = false
	p := build(t, req, nil)
	if !reflect.DeepEqual(codes(p), []string{"invalid"}) {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanMoveFolderRequiresExistingToParent(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from := filepath.Join(base, "foo")
	mkdir(t, from)
	req := dirReq(f, from, filepath.Join(base, "missing", "bar"))
	req.NoMv = false
	p := build(t, req, nil)
	if !reflect.DeepEqual(codes(p), []string{"invalid"}) {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanMoveFolderOK(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from, to := filepath.Join(base, "foo"), filepath.Join(base, "bar")
	mkdir(t, from)
	f.AddProject(from, "s1")
	req := dirReq(f, from, to)
	req.NoMv = false
	p := build(t, req, nil)
	clean(t, p)
	if !p.MoveFolder || len(p.Pairs) != 1 || p.Pairs[0].ToSlug != slug.Slug(to) {
		t.Fatalf("got %+v", p)
	}
}

func TestDirPlanRefusesToInsideFrom(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from := filepath.Join(base, "foo")
	mkdir(t, from)
	for _, noMv := range []bool{false, true} {
		req := dirReq(f, from, filepath.Join(from, "sub"))
		req.NoMv = noMv
		p := build(t, req, nil)
		if !detailHas(p, "invalid", "inside") {
			t.Errorf("noMv=%v: %+v", noMv, p.Blocked)
		}
	}
}

func TestDirPlanRefusesSamePath(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	for _, to := range []string{"/a/foo", "/a/foo/", "/a/./foo"} {
		p := build(t, dirReq(f, "/a/foo", to), nil)
		if !has(p, "invalid") {
			t.Errorf("to %q: %+v", to, p.Blocked)
		}
	}
	p := build(t, dirReq(f, "/a/foo-x", "/a/foo/x"), nil)
	if !has(p, "invalid") {
		t.Errorf("same slug: %+v", p.Blocked)
	}
}

func TestDirPlanRefusesDescendantWithForeignCwd(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	dir := f.ProjectDir("/a/foo/sub")
	f.WriteSession(dir, "s2", "/a/foo/sub/deep", "hi")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	if !has(p, "invalid") {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func caseInsensitiveFS(t *testing.T) (string, bool) {
	t.Helper()
	dir := realDir(t)
	probe := filepath.Join(dir, "probe")
	if err := os.WriteFile(probe, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	return dir, err == nil
}

func TestDirPlanCaseOnlyRenameAllowedOnCaseInsensitiveFS(t *testing.T) {
	base, insensitive := caseInsensitiveFS(t)
	if !insensitive {
		t.Skip("filesystem is case-sensitive")
	}
	from, to := filepath.Join(base, "foo"), filepath.Join(base, "Foo")
	if from == to || !strings.EqualFold(from, to) {
		t.Fatal("bad test paths")
	}
	mkdir(t, from)
	// Claude state on the same case-insensitive volume.
	f := testfixture.New(t)
	f.AddProject(from, "s1")
	f.SetClaudeJSON(from)
	req := dirReq(f, from, to)
	req.NoMv = false
	p := build(t, req, nil)
	clean(t, p)
	if !p.MoveFolder || len(p.Pairs) != 1 || p.Pairs[0].ToSlug != slug.Slug(to) || len(p.Pairs[0].Conflicts) != 0 {
		t.Fatalf("got %+v", p)
	}
	if !reflect.DeepEqual(p.KeyMoves, []plan.KeyMove{{From: from, To: to}}) {
		t.Fatalf("keys %+v", p.KeyMoves)
	}
	// A case-only variant that is really a sub-path is still refused.
	req.To = filepath.Join(base, "FOO", "sub")
	if p := build(t, req, nil); !has(p, "invalid") {
		t.Fatalf("inside: %+v", p.Blocked)
	}
}

func TestPlanRefusesOverlongSlug(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/a/foo/"+strings.Repeat("d", 150), "s2")
	t.Run("to", func(t *testing.T) {
		p := build(t, dirReq(f, "/a/foo", "/"+strings.Repeat("x", 250)), nil)
		if !has(p, "invalid") || p.ExitCode() != 2 {
			t.Fatalf("got %+v", p.Blocked)
		}
	})
	t.Run("descendant", func(t *testing.T) {
		p := build(t, dirReq(f, "/a/foo", "/b/"+strings.Repeat("y", 60)), nil)
		if !reflect.DeepEqual(codes(p), []string{"invalid"}) || !strings.Contains(p.Blocked[0].Detail, "length") {
			t.Fatalf("got %+v", p.Blocked)
		}
	})
}

func TestPlanBlockedWhenProcCheckFails(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	req := dirReq(f, "/a/foo", "/b/foo")
	req.CheckProc = func() error { return errors.New("no ps") }
	p := build(t, req, nil)
	if !reflect.DeepEqual(codes(p), []string{"invalid"}) ||
		p.Blocked[0].Detail != "live-session detection unavailable: no ps" {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestExitCodePrecedence(t *testing.T) {
	mk := func(cs ...string) *plan.Plan {
		p := &plan.Plan{}
		for _, c := range cs {
			p.Blocked = append(p.Blocked, plan.Blocked{Code: c})
		}
		return p
	}
	cases := []struct {
		codes []string
		want  int
	}{
		{nil, 0},
		{[]string{"invalid"}, 2},
		{[]string{"conflict", "invalid"}, 4},
		{[]string{"invalid", "conflict", "live_session"}, 3},
		{[]string{"live_session"}, 3},
	}
	for _, c := range cases {
		if got := mk(c.codes...).ExitCode(); got != c.want {
			t.Errorf("%v: got %d want %d", c.codes, got, c.want)
		}
	}
}

func TestPlanJSONRoundTrip(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.SetClaudeJSON("/a/foo")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{`"mode":"dir"`, `"move_folder":false`, `"pairs":[`, `"from_slug":`, `"to_slug":`,
		`"conflicts":[]`, `"session_ids":[]`, `"key_moves":[{"from":"/a/foo","to":"/b/foo"}]`,
		`"claude_json_sha256":"`, `"blocked":[]`} {
		if !strings.Contains(string(b), k) {
			t.Errorf("missing %s in %s", k, b)
		}
	}
	var back plan.Plan
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(&back, p) {
		t.Fatalf("round trip\n got %+v\nwant %+v", back, *p)
	}
	// A zero plan still serializes empty lists, not null.
	b, err = json.Marshal(&plan.Plan{Pairs: []plan.Pair{{}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "null") {
		t.Errorf("zero plan: %s", b)
	}
}

type snap struct {
	size int64
	mode fs.FileMode
	mt   time.Time
}

func snapshot(t *testing.T, root string) map[string]snap {
	t.Helper()
	out := map[string]snap{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		out[p] = snap{info.Size(), info.Mode(), info.ModTime()}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBuildIsPure(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from, to := filepath.Join(base, "foo"), filepath.Join(base, "bar")
	mkdir(t, from)
	mkdir(t, to)
	src := f.AddProject(from, "s1", "s2")
	f.WriteFile(filepath.Join(src, "memory", "m.md"), "m")
	f.AddProject(filepath.Join(from, "sub"), "s3")
	dst := f.AddProject(to, "s1")
	f.WriteFile(filepath.Join(dst, "memory", "m.md"), "other")
	f.SetClaudeJSON(from, to)
	f.AddHistory(from, "s1")
	f.AddRunRecord(100, t0, "s1", from)
	reqs := []plan.Request{
		{From: from, To: to, Layout: f.Layout, CheckProc: noCheck},
		{From: from, To: to, NoMv: true, Layout: f.Layout, CheckProc: noCheck},
		{From: from, To: to, SessionIDs: []string{"s1", "nope"}, Grep: "prompt", Layout: f.Layout, CheckProc: noCheck},
	}
	before, beforeBase := snapshot(t, f.Root), snapshot(t, base)
	for _, r := range reqs {
		if _, err := plan.Build(r, fakeProc{100: t0}); err != nil {
			t.Fatal(err)
		}
	}
	if after := snapshot(t, f.Root); !reflect.DeepEqual(before, after) {
		t.Errorf("claude state changed")
	}
	if after := snapshot(t, base); !reflect.DeepEqual(beforeBase, after) {
		t.Errorf("project folders changed")
	}
}

// --- session mode ---

func TestSessionPlanRequiresToExists(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	base := realDir(t)
	file := filepath.Join(base, "file")
	f.WriteFile(file, "x")
	for _, to := range []string{filepath.Join(base, "missing"), file} {
		p := build(t, sessReq(f, "/a/foo", to, "s1"), nil)
		if p.Mode != "sessions" || !reflect.DeepEqual(codes(p), []string{"invalid"}) || p.ExitCode() != 2 {
			t.Errorf("to %s: %+v", to, p.Blocked)
		}
	}
}

func TestSessionPlanIgnoresDescendantSessions(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	sub := f.ProjectDir("/a/foo/sub")
	f.WriteSession(sub, "s2", "/a/foo/sub", "needle")
	to := realDir(t)
	p := build(t, plan.Request{From: "/a/foo", To: to, Grep: "needle|prompt", Layout: f.Layout, CheckProc: noCheck}, nil)
	clean(t, p)
	if !reflect.DeepEqual(p.SessionIDs, []string{"s1"}) {
		t.Fatalf("ids %v", p.SessionIDs)
	}
	p = build(t, sessReq(f, "/a/foo", to, "s2"), nil)
	if !has(p, "invalid") {
		t.Fatalf("descendant id accepted: %+v", p.Blocked)
	}
}

func TestSessionPlanBlockedOnlyByChosenLiveIDs(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1", "s2")
	f.AddRunRecord(100, t0, "s1", "/a/foo")
	to := realDir(t)
	proc := fakeProc{100: t0}
	p := build(t, sessReq(f, "/a/foo", to, "s2"), proc)
	clean(t, p)
	p = build(t, sessReq(f, "/a/foo", to, "s1", "s2"), proc)
	if !reflect.DeepEqual(codes(p), []string{"live_session"}) || p.ExitCode() != 3 || !strings.Contains(p.Blocked[0].Detail, "s1") {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestSessionPlanConflictOnExistingID(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1", "s2")
	to := realDir(t)
	dst := f.AddProject(to, "s1")
	mkdir(t, filepath.Join(dst, "s2"))
	p := build(t, sessReq(f, "/a/foo", to, "s1", "s2"), nil)
	if !reflect.DeepEqual(codes(p), []string{"conflict"}) || p.ExitCode() != 4 {
		t.Fatalf("got %+v", p.Blocked)
	}
	want := []string{filepath.Join(dst, "s1.jsonl"), filepath.Join(dst, "s2")}
	if !reflect.DeepEqual(p.Pairs[0].Conflicts, want) {
		t.Errorf("conflicts %v", p.Pairs[0].Conflicts)
	}
}

func TestSessionPlanGrepMatchesFirstPrompt(t *testing.T) {
	f := testfixture.New(t)
	dir := f.AddProject("/a/foo")
	f.WriteSession(dir, "s1", "/a/foo", "Fix the Parser please")
	f.WriteSession(dir, "s2", "/a/foo", "write docs")
	f.WriteSession(dir, "s3", "/a/foo", "other")
	mkdir(t, filepath.Join(dir, "s1"))
	f.WriteFile(filepath.Join(dir, "s1", "tool.txt"), "sidecar")
	to := realDir(t)
	req := sessReq(f, "/a/foo", to, "s3")
	req.Grep = "parser"
	p := build(t, req, nil)
	clean(t, p)
	if p.Mode != "sessions" || p.MoveFolder || len(p.KeyMoves) != 0 || !reflect.DeepEqual(p.SessionIDs, []string{"s1", "s3"}) {
		t.Fatalf("got %+v", p)
	}
	pr := p.Pairs
	if len(pr) != 1 || pr[0].From != "/a/foo" || pr[0].To != to || pr[0].FromSlug != slug.Slug("/a/foo") ||
		pr[0].ToSlug != slug.Slug(to) || pr[0].Sessions != 2 {
		t.Fatalf("pairs %+v", pr)
	}
	var want int64
	for _, n := range []string{"s1.jsonl", "s3.jsonl", "s1/tool.txt"} {
		info, err := os.Stat(filepath.Join(dir, n))
		if err != nil {
			t.Fatal(err)
		}
		want += info.Size()
	}
	if pr[0].Bytes != want {
		t.Errorf("bytes %d want %d", pr[0].Bytes, want)
	}

	req = sessReq(f, "/a/foo", to)
	req.Grep = "nomatch"
	if p := build(t, req, nil); !has(p, "invalid") {
		t.Errorf("empty selection: %+v", p.Blocked)
	}
	req.Grep = "("
	if p := build(t, req, nil); !has(p, "invalid") {
		t.Errorf("bad regexp: %+v", p.Blocked)
	}
}

func TestSessionPlanUnknownIDIsInvalid(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	to := realDir(t)
	p := build(t, sessReq(f, "/a/foo", to, "s1", "nope"), nil)
	if !reflect.DeepEqual(codes(p), []string{"invalid"}) || !strings.Contains(p.Blocked[0].Detail, "nope") {
		t.Fatalf("got %+v", p.Blocked)
	}
	p = build(t, sessReq(f, "/a/nothing", to, "s1"), nil)
	if !has(p, "invalid") {
		t.Fatalf("missing from project: %+v", p.Blocked)
	}
}

func TestSessionPlanRefusesSameProject(t *testing.T) {
	f := testfixture.New(t)
	to := realDir(t)
	f.AddProject(to, "s1")
	p := build(t, sessReq(f, to, to, "s1"), nil)
	if !has(p, "invalid") {
		t.Fatalf("got %+v", p.Blocked)
	}
}

// detailHas reports whether p has a blocker with code whose Detail contains sub.
func detailHas(p *plan.Plan, code, sub string) bool {
	for _, b := range p.Blocked {
		if b.Code == code && strings.Contains(b.Detail, sub) {
			return true
		}
	}
	return false
}

func onlyCode(t *testing.T, p *plan.Plan, code string) {
	t.Helper()
	if len(p.Blocked) == 0 {
		t.Fatalf("no blockers")
	}
	for _, b := range p.Blocked {
		if b.Code != code {
			t.Fatalf("unexpected blocker %+v", b)
		}
	}
}

func TestDirPlanConflictOnForeignDestinationSlugDir(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/b/foo/x", "s2") // slug -b-foo-x, owned by /b/foo/x
	p := build(t, dirReq(f, "/a/foo", "/b/foo-x"), nil)
	onlyCode(t, p, "conflict")
	if p.ExitCode() != 4 || !detailHas(p, "conflict", "/b/foo/x") {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanConflictWhenDestinationIsAnotherPairsSource(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/a/foo/x", "s2") // slug -a-foo-x
	p := build(t, dirReq(f, "/a/foo", "/a/foo-x"), nil)
	onlyCode(t, p, "conflict")
	if !detailHas(p, "conflict", slug.Slug("/a/foo/x")) {
		t.Fatalf("got %+v", p.Blocked)
	}
	var overlap bool
	for _, b := range p.Blocked {
		if strings.Contains(b.Detail, "source of") {
			overlap = true
		}
	}
	if !overlap {
		t.Errorf("no overlap blocker: %+v", p.Blocked)
	}
}

func TestDirPlanDestinationOwnedByToIsFine(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/b/foo", "s9")
	f.AddProject("/b/foo/sub", "s8")
	f.AddProject("/a/foo/sub", "s2")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	clean(t, p)
}

func TestDirPlanConflictWhenDestinationSlugIsAFile(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	dst := f.ProjectDir("/b/foo")
	f.WriteFile(dst, "not a dir")
	p := build(t, dirReq(f, "/a/foo", "/b/foo"), nil)
	onlyCode(t, p, "conflict")
	if !detailHas(p, "conflict", dst) {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestSessionPlanConflictOnForeignDestinationSlugDir(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	to := filepath.Join(realDir(t), "b-x")
	mkdir(t, to)
	foreign := filepath.Join(filepath.Dir(to), "b", "x") // same slug as to
	if slug.Slug(foreign) != slug.Slug(to) {
		t.Fatal("bad test paths")
	}
	f.AddProject(foreign, "s2")
	p := build(t, sessReq(f, "/a/foo", to, "s1"), nil)
	onlyCode(t, p, "conflict")
	if !detailHas(p, "conflict", foreign) {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestSessionPlanDestinationOwnedByToIsFine(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	to := realDir(t)
	f.AddProject(to, "s2")
	clean(t, build(t, sessReq(f, "/a/foo", to, "s1"), nil))
}

func TestSessionPlanConflictWhenDestinationSlugIsAFile(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	to := realDir(t)
	dst := f.ProjectDir(to)
	f.WriteFile(dst, "not a dir")
	p := build(t, sessReq(f, "/a/foo", to, "s1"), nil)
	onlyCode(t, p, "conflict")
	if !detailHas(p, "conflict", dst) {
		t.Fatalf("got %+v", p.Blocked)
	}
}

func TestDirPlanFindsEmojiSlugDir(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from := filepath.Join(base, "🚀proj")
	if err := os.MkdirAll(from, 0o755); err != nil {
		t.Fatal(err)
	}
	// The name Claude Code would use: the emoji is a surrogate pair -> "--",
	// the '/' before it one more '-'.
	dir := filepath.Join(f.Layout.ProjectsDir(), slug.Slug(base)+"---proj")
	f.WriteSession(dir, "s1", from, "hi")
	p := build(t, dirReq(f, from, filepath.Join(base, "rocket")), nil)
	clean(t, p)
	if len(p.Pairs) != 1 || p.Pairs[0].FromSlug != filepath.Base(dir) {
		t.Fatalf("pairs %+v", p.Pairs)
	}
}

func caseInsensitiveDir(t *testing.T, dir string) bool {
	t.Helper()
	p := filepath.Join(dir, "probe")
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(p)
	_, err := os.Stat(filepath.Join(dir, "PROBE"))
	return err == nil
}

func TestDirPlanWrongCaseFromFindsRealProject(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	if !caseInsensitiveDir(t, base) {
		t.Skip("filesystem is case-sensitive")
	}
	real := filepath.Join(base, "w", "Gamma")
	mkdir(t, real)
	f.AddProject(real, "s1")
	f.SetClaudeJSON(real)
	p := build(t, plan.Request{From: filepath.Join(base, "w", "gamma"), To: filepath.Join(base, "w", "delta"), Layout: f.Layout, CheckProc: noCheck}, nil)
	clean(t, p)
	if p.From != real || len(p.Pairs) != 1 || len(p.KeyMoves) != 1 || len(p.Warnings) != 0 {
		t.Fatalf("plan %+v", p)
	}
}

func TestDirPlanCaseOnlyRenameKeepsTypedTo(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	if !caseInsensitiveDir(t, base) {
		t.Skip("filesystem is case-sensitive")
	}
	from := filepath.Join(base, "Foo")
	mkdir(t, from)
	f.AddProject(from, "s1")
	p := build(t, plan.Request{From: from, To: filepath.Join(base, "foo"), Layout: f.Layout, CheckProc: noCheck}, nil)
	clean(t, p)
	if p.To != filepath.Join(base, "foo") {
		t.Fatalf("to %s", p.To)
	}
}

func TestDirPlanWarnsWhenNoClaudeState(t *testing.T) {
	f := testfixture.New(t)
	base := realDir(t)
	from := filepath.Join(base, "plain")
	mkdir(t, from)
	p := build(t, plan.Request{From: from, To: filepath.Join(base, "plain2"), Layout: f.Layout, CheckProc: noCheck}, nil)
	clean(t, p)
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "no Claude state found for "+from) || !strings.Contains(p.Warnings[0], "only moves the folder") {
		t.Fatalf("warnings %q", p.Warnings)
	}
	p = build(t, plan.Request{From: from, To: filepath.Join(base, "plain2"), NoMv: true, Layout: f.Layout, CheckProc: noCheck}, nil)
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "nothing to do") {
		t.Fatalf("no-mv warnings %q", p.Warnings)
	}
	b, err := json.Marshal(build(t, dirReq(f, "/a/x", "/a/y"), nil))
	if err != nil || !strings.Contains(string(b), `"warnings":[`) {
		t.Fatalf("json %s %v", b, err)
	}
	// A plan that moves state has no warning, and JSON carries [].
	f.AddProject("/a/foo", "s1")
	p = build(t, dirReq(f, "/a/foo", "/a/bar"), nil)
	b, _ = json.Marshal(p)
	if len(p.Warnings) != 0 || !strings.Contains(string(b), `"warnings":[]`) {
		t.Fatalf("warnings %q json %s", p.Warnings, b)
	}
}
