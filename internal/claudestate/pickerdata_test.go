package claudestate_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/claudestate/testfixture"
)

func touch(t *testing.T, path string, mod time.Time) {
	t.Helper()
	if err := os.Chtimes(path, mod, mod); err != nil {
		t.Fatal(err)
	}
}

func jl(t *testing.T, objs ...map[string]any) string {
	t.Helper()
	var b strings.Builder
	for _, o := range objs {
		d, err := json.Marshal(o)
		if err != nil {
			t.Fatal(err)
		}
		b.Write(d)
		b.WriteByte('\n')
	}
	return b.String()
}

func TestListProjectsMergesSlugsWithSamePath(t *testing.T) {
	f := testfixture.New(t)
	cwd := filepath.Join(f.Root, "proj")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	d1 := f.AddProject(cwd, "a", "b")
	// A second slug dir recording the same cwd (e.g. a different slug spelling).
	d2 := filepath.Join(f.Layout.ProjectsDir(), "other-slug")
	f.WriteSession(d2, "c", cwd, "p")
	old := time.Now().Add(-time.Hour)
	newer := time.Now().Add(-time.Minute)
	touch(t, filepath.Join(d1, "a.jsonl"), old)
	touch(t, filepath.Join(d1, "b.jsonl"), old)
	touch(t, filepath.Join(d2, "c.jsonl"), newer)
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 {
		t.Fatalf("got %d projects: %+v", len(ps), ps)
	}
	p := ps[0]
	if p.Path != cwd || !p.PathKnown || !p.Exists || p.Sessions != 3 || p.Dir != d2 || p.LastActive.Sub(newer).Abs() > time.Second {
		t.Fatalf("bad merge: %+v", p)
	}
}

func TestListProjectsKeepsSiblingPrefixSlugsSeparate(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "1")
	f.AddProject("/a/foo-bar", "2")
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 2 {
		t.Fatalf("got %+v", ps)
	}
}

func TestListProjectsMarksMissingFolder(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject(filepath.Join(f.Root, "gone"), "1")
	ps, _ := claudestate.ListProjects(f.Layout)
	if len(ps) != 1 || ps[0].Exists || !ps[0].PathKnown {
		t.Fatalf("got %+v", ps)
	}
}

func TestListProjectsUnknownPathShowsSlug(t *testing.T) {
	f := testfixture.New(t)
	dir := filepath.Join(f.Layout.ProjectsDir(), "-x-y")
	f.WriteFile(filepath.Join(dir, "s.jsonl"), jl(t, map[string]any{"type": "summary"}))
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].PathKnown || ps[0].Path != "-x-y" || ps[0].Slug != "-x-y" || ps[0].Exists || ps[0].Sessions != 1 {
		t.Fatalf("got %+v", ps)
	}
}

func TestListProjectsSortedByLastActive(t *testing.T) {
	f := testfixture.New(t)
	now := time.Now()
	for i, name := range []string{"old", "new", "mid"} {
		d := f.AddProject(filepath.Join(f.Root, name), "s")
		touch(t, filepath.Join(d, "s.jsonl"), now.Add([]time.Duration{-3 * time.Hour, -time.Hour, -2 * time.Hour}[i]))
	}
	ps, _ := claudestate.ListProjects(f.Layout)
	var got []string
	for _, p := range ps {
		got = append(got, filepath.Base(p.Path))
	}
	if strings.Join(got, ",") != "new,mid,old" {
		t.Fatalf("order %v", got)
	}
}

func TestListProjectsReadsOnlyUntilFirstCwd(t *testing.T) {
	f := testfixture.New(t)
	cwd := filepath.Join(f.Root, "big")
	dir := f.ProjectDir(cwd)
	first := jl(t, map[string]any{"type": "user", "cwd": cwd})
	path := filepath.Join(dir, "huge.jsonl")
	f.WriteFile(path, first)
	if err := os.Truncate(path, 50<<20); err != nil { // sparse 50 MB
		t.Fatal(err)
	}
	start := time.Now()
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatalf("too slow: %v", time.Since(start))
	}
	if len(ps) != 1 || ps[0].Path != cwd || ps[0].Sessions != 1 {
		t.Fatalf("got %+v", ps)
	}
}

func TestSessionTitlePrefersRenameThenAITitleThenEmpty(t *testing.T) {
	f := testfixture.New(t)
	dir := f.ProjectDir("/p")
	user := map[string]any{"type": "user", "message": map[string]any{"content": "hi"}}
	cases := map[string]struct {
		body string
		want string
	}{
		"both":  {jl(t, user, map[string]any{"type": "custom-title", "customTitle": "renamed"}, map[string]any{"type": "ai-title", "aiTitle": "auto"}), "renamed"},
		"ai":    {jl(t, user, map[string]any{"type": "ai-title", "aiTitle": "first"}, map[string]any{"type": "ai-title", "aiTitle": "last"}), "last"},
		"none":  {jl(t, user), ""},
		"empty": {"", ""},
	}
	for name, c := range cases {
		p := filepath.Join(dir, name+".jsonl")
		f.WriteFile(p, c.body)
		got, err := claudestate.SessionTitle(p)
		if err != nil || got != c.want {
			t.Errorf("%s: got %q, %v want %q", name, got, err, c.want)
		}
	}
}

func TestSessionTitleReadsOnlyTail(t *testing.T) {
	f := testfixture.New(t)
	p := filepath.Join(f.ProjectDir("/p"), "big.jsonl")
	// Head is a garbage line far larger than the tail window; sparse zeros
	// in the middle would break JSON parsing if they were ever read as lines.
	f.WriteFile(p, jl(t, map[string]any{"type": "user"}))
	if err := os.Truncate(p, 200<<20); err != nil {
		t.Fatal(err)
	}
	fh, err := os.OpenFile(p, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, err = fh.WriteString("\n" + jl(t, map[string]any{"type": "ai-title", "aiTitle": "tail title"}))
	fh.Close()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	got, err := claudestate.SessionTitle(p)
	if err != nil || got != "tail title" {
		t.Fatalf("got %q, %v", got, err)
	}
	if time.Since(start) > time.Second {
		t.Fatalf("too slow: %v", time.Since(start))
	}
}

func TestListSessionsLightHasNoMessageCountAndBoundedHead(t *testing.T) {
	f := testfixture.New(t)
	dir := f.ProjectDir("/p")
	f.WriteSession(dir, "small", "/p", "hello there")
	// First user line sits beyond the head window: prompt stays empty.
	pad := strings.Repeat("x", claudestate.HeadReadLimit+10)
	f.WriteFile(filepath.Join(dir, "late.jsonl"),
		jl(t, map[string]any{"type": "attachment", "pad": pad})+
			jl(t, map[string]any{"type": "user", "message": map[string]any{"content": "too late"}}))
	touch(t, filepath.Join(dir, "late.jsonl"), time.Now().Add(-time.Hour))
	got, err := claudestate.ListSessionsLight(dir)
	if err != nil || len(got) != 2 {
		t.Fatalf("got %+v, %v", got, err)
	}
	if got[0].ID != "small" || got[0].FirstPrompt != "hello there" || got[0].Size == 0 {
		t.Fatalf("bad small: %+v", got[0])
	}
	if got[1].ID != "late" || got[1].FirstPrompt != "" {
		t.Fatalf("bad late: %+v", got[1])
	}
}

func TestListSessionsSetsTitle(t *testing.T) {
	f := testfixture.New(t)
	dir := f.ProjectDir("/p")
	f.WriteFile(filepath.Join(dir, "s.jsonl"),
		jl(t, map[string]any{"type": "user", "message": map[string]any{"content": "q"}},
			map[string]any{"type": "ai-title", "aiTitle": "Auto"}))
	got, err := claudestate.ListSessions(dir)
	if err != nil || len(got) != 1 || got[0].Title != "Auto" {
		t.Fatalf("got %+v, %v", got, err)
	}
	light, err := claudestate.ListSessionsLight(dir)
	if err != nil || len(light) != 1 || light[0].Title != "Auto" {
		t.Fatalf("light %+v, %v", light, err)
	}
}

func TestListProjectsPathMatchesFindAffectedOnMixedCwdDir(t *testing.T) {
	f := testfixture.New(t)
	dir := f.ProjectDir("/a/foo-bar")
	// By name "a" < "b"; by mtime "b" is newer, so the two rules would differ.
	f.WriteSession(dir, "a", "/a/foo/bar", "p")
	f.WriteSession(dir, "b", "/a/foo-bar", "p")
	touch(t, filepath.Join(dir, "a.jsonl"), time.Now().Add(-time.Hour))
	touch(t, filepath.Join(dir, "b.jsonl"), time.Now())
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil || len(ps) != 1 {
		t.Fatalf("got %+v, %v", ps, err)
	}
	affected, err := claudestate.FindAffected(f.Layout, ps[0].Path)
	if err != nil || len(affected) != 1 || affected[0].Dir != dir {
		t.Fatalf("FindAffected(%q) = %+v, %v", ps[0].Path, affected, err)
	}
}

func TestListProjectsUnreadableSlugDirDoesNotAbort(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("running as root: permissions are not enforced")
	}
	f := testfixture.New(t)
	f.AddProject(filepath.Join(f.Root, "ok"), "1")
	bad := filepath.Join(f.Layout.ProjectsDir(), "-bad")
	f.WriteFile(filepath.Join(bad, "s.jsonl"), "{}\n")
	if err := os.Chmod(bad, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(bad, 0o755) })
	ps, err := claudestate.ListProjects(f.Layout)
	if err != nil || len(ps) != 2 {
		t.Fatalf("got %+v, %v", ps, err)
	}
	for _, p := range ps {
		if p.Slug == "-bad" && (p.PathKnown || p.Path != "-bad") {
			t.Fatalf("bad entry %+v", p)
		}
	}
}
