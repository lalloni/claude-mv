package claudestate_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/claudestate/testfixture"
	"claude-mv/internal/slug"
)

func slugs(ds []claudestate.SlugDir) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Slug)
	}
	return out
}

func TestFindAffectedSkipsSiblingWithSharedSlugPrefix(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/a/foo-bar", "s2")
	got, err := claudestate.FindAffected(f.Layout, "/a/foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Slug != slug.Slug("/a/foo") || got[0].OriginalCwd != "/a/foo" || got[0].Sessions != 1 || got[0].Bytes == 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestFindAffectedIncludesDescendants(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo", "s1")
	f.AddProject("/a/foo/sub", "s2")
	f.AddProject("/a/foo/sub/deep", "s3")
	got, err := claudestate.FindAffected(f.Layout, "/a/foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %v", slugs(got))
	}
}

func TestFindAffectedUsesCwdNotSlug(t *testing.T) {
	f := testfixture.New(t)
	// Same slug as /a/foo/x but the real cwd is /a/foo-x (hyphen, not slash).
	dir := f.ProjectDir("/a/foo/x")
	f.WriteSession(dir, "s1", "/a/foo-x", "hi")
	got, err := claudestate.FindAffected(f.Layout, "/a/foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestFindAffectedEmptyExactDir(t *testing.T) {
	f := testfixture.New(t)
	f.AddProject("/a/foo")
	got, err := claudestate.FindAffected(f.Layout, "/a/foo")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].OriginalCwd != "" || got[0].Sessions != 0 {
		t.Fatalf("got %+v", got)
	}
}

func TestFindAffectedMissingProjectsDir(t *testing.T) {
	l := claudestate.Layout{ClaudeDir: t.TempDir()}
	got, err := claudestate.FindAffected(l, "/a/foo")
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestListSessionsFirstPromptStripsSystemReminder(t *testing.T) {
	f := testfixture.New(t)
	dir := f.AddProject("/a/foo")
	f.WriteSession(dir, "s1", "/a/foo", "<system-reminder>\nnoise\n</system-reminder>\nreal question")
	f.WriteFile(filepath.Join(dir, "s2.jsonl"),
		`{"type":"user","cwd":"/a/foo","message":{"content":[{"type":"text","text":"<system-reminder>x</system-reminder>"}]}}`+"\n"+
			`{"type":"user","cwd":"/a/foo","message":{"content":[{"type":"text","text":"array prompt"}]}}`+"\n")
	f.WriteFile(filepath.Join(dir, "s3.jsonl"),
		`{"type":"user","message":{"content":"`+strings.Repeat("x", 500)+`"}}`+"\n")
	f.WriteFile(filepath.Join(dir, "notes.txt"), "ignore")
	if err := os.MkdirAll(filepath.Join(dir, "s1"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := claudestate.ListSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %+v", got)
	}
	by := map[string]claudestate.SessionInfo{}
	for _, s := range got {
		by[s.ID] = s
	}
	if by["s1"].FirstPrompt != "real question" || by["s1"].Messages != 2 {
		t.Errorf("s1 %+v", by["s1"])
	}
	if by["s2"].FirstPrompt != "array prompt" {
		t.Errorf("s2 %+v", by["s2"])
	}
	if len([]rune(by["s3"].FirstPrompt)) != 300 {
		t.Errorf("s3 len %d", len(by["s3"].FirstPrompt))
	}
	if by["s1"].File != filepath.Join(dir, "s1.jsonl") || by["s1"].Size == 0 {
		t.Errorf("s1 %+v", by["s1"])
	}
}

func TestListSessionsHandlesHugeLine(t *testing.T) {
	f := testfixture.New(t)
	dir := f.AddProject("/a/foo")
	f.WriteFile(filepath.Join(dir, "big.jsonl"),
		`{"type":"assistant","blob":"`+strings.Repeat("y", 5<<20)+`"}`+"\n"+
			`{"type":"user","message":{"content":"after"}}`+"\n")
	got, err := claudestate.ListSessions(dir)
	if err != nil || len(got) != 1 || got[0].FirstPrompt != "after" || got[0].Messages != 2 {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestLoadRunRecordsSkipsGarbage(t *testing.T) {
	f := testfixture.New(t)
	f.AddRunRecord(111, "Fri Nov 27 00:43:33 2026", "sid-1", "/a/foo")
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "222.json"), "{not json")
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "README.txt"), "x")
	got, err := claudestate.LoadRunRecords(f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].PID != 111 || got[0].SessionID != "sid-1" || got[0].Cwd != "/a/foo" || got[0].ProcStart != "Fri Nov 27 00:43:33 2026" {
		t.Fatalf("got %+v", got)
	}
}

func TestLoadRunRecordsMissingDir(t *testing.T) {
	got, err := claudestate.LoadRunRecords(claudestate.Layout{ClaudeDir: t.TempDir()})
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v %v", got, err)
	}
}

func TestLoadRunRecordsClaudeDirWithGlobChars(t *testing.T) {
	for _, name := range []string{"[work]", "a*b?", `back\slash`} {
		t.Run(name, func(t *testing.T) {
			l := claudestate.Layout{ClaudeDir: filepath.Join(t.TempDir(), name, ".claude")}
			if err := os.MkdirAll(l.SessionsDir(), 0o755); err != nil {
				t.Skip("cannot create dir:", err)
			}
			if err := os.WriteFile(filepath.Join(l.SessionsDir(), "42.json"), []byte(`{"pid":42,"sessionId":"s","cwd":"/a"}`), 0o644); err != nil {
				t.Fatal(err)
			}
			got, err := claudestate.LoadRunRecords(l)
			if err != nil || len(got) != 1 || got[0].PID != 42 {
				t.Fatalf("got %+v %v", got, err)
			}
		})
	}
}

func TestLoadRunRecordsSkipsMissingOrBadPID(t *testing.T) {
	f := testfixture.New(t)
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "1.json"), `{}`)
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "2.json"), `{"pid":"123","sessionId":"s"}`)
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "3.json"), `{"pid":-5,"sessionId":"s"}`)
	f.WriteFile(filepath.Join(f.Layout.SessionsDir(), "4.json"), `{"pid":0,"sessionId":"s"}`)
	f.AddRunRecord(77, "t", "ok", "/a")
	got, err := claudestate.LoadRunRecords(f.Layout)
	if err != nil || len(got) != 1 || got[0].PID != 77 {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestFirstCwd(t *testing.T) {
	f := testfixture.New(t)
	dir := f.AddProject("/a/foo", "s1")
	got, err := claudestate.FirstCwd(dir)
	if err != nil || got != "/a/foo" {
		t.Fatalf("got %q %v", got, err)
	}
	empty := f.AddProject("/a/empty")
	f.WriteFile(filepath.Join(empty, "memory", "m.md"), "x")
	if got, err := claudestate.FirstCwd(empty); err != nil || got != "" {
		t.Fatalf("empty: %q %v", got, err)
	}
}
