package claudestate

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestProjectScanBytesReadIsBounded(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "huge.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"user","cwd":"/x/y"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, 50<<20); err != nil {
		t.Fatal(err)
	}
	var total int
	bytesReadHook = func(n int) { total += n }
	defer func() { bytesReadHook = nil }()
	cwd, err := firstCwdBounded(dir)
	if err != nil || cwd != "/x/y" {
		t.Fatalf("got %q, %v", cwd, err)
	}
	if total > 1<<20 {
		t.Fatalf("read %d bytes of a 50 MB file", total)
	}
}

func countReads(t *testing.T) *int {
	t.Helper()
	total := new(int)
	bytesReadHook = func(n int) { *total += n }
	t.Cleanup(func() { bytesReadHook = nil })
	return total
}

// sparseSession writes a sparse file of the given size whose last bytes are
// the given lines, placed tailOffset bytes from the end (0 = at the end).
func sparseSession(t *testing.T, size, tailOffset int64, lines string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"user"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, size); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(p, os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("\n"+lines), size-tailOffset-int64(len(lines))-1); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestSessionTitleBytesReadBounded(t *testing.T) {
	line := `{"type":"ai-title","aiTitle":"T"}` + "\n"
	cases := []struct {
		name   string
		offset int64
		want   string
	}{
		{"in first window", 0, "T"},
		{"needs widening", 1 << 20, "T"},
		{"beyond wide window", 2 * TitleTailWideWindow, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := sparseSession(t, 200<<20, c.offset, line)
			total := countReads(t)
			got, err := SessionTitle(p)
			if err != nil || got != c.want {
				t.Fatalf("got %q, %v", got, err)
			}
			if int64(*total) > TitleTailWideWindow {
				t.Fatalf("read %d bytes, limit %d", *total, TitleTailWideWindow)
			}
		})
	}
}

func TestListSessionsLightHeadBytesReadBounded(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "a.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"attachment"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(p, 50<<20); err != nil {
		t.Fatal(err)
	}
	total := countReads(t)
	if _, err := ListSessionsLight(dir); err != nil {
		t.Fatal(err)
	}
	if int64(*total) > HeadReadLimit+TitleTailWideWindow {
		t.Fatalf("read %d bytes", *total)
	}
	// Head alone must stay within HeadReadLimit.
	*total = 0
	if err := eachLineLimited(p, HeadReadLimit, func([]byte) bool { return true }); err != nil {
		t.Fatal(err)
	}
	if int64(*total) > HeadReadLimit {
		t.Fatalf("head read %d bytes, limit %d", *total, HeadReadLimit)
	}
}

func countOpens(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	openHook = func(p string) { opened = append(opened, p) }
	t.Cleanup(func() { openHook = nil })
	return &opened
}

func TestNewestSessionTitlesOpensOnlyTheNewestN(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	for i := 0; i < 60; i++ {
		p := filepath.Join(dir, fmt.Sprintf("s%02d.jsonl", i))
		body := fmt.Sprintf(`{"type":"user","message":{"content":"prompt %d"}}`+"\n", i)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		ts := now.Add(-time.Duration(60-i) * time.Minute) // s59 is newest
		if err := os.Chtimes(p, ts, ts); err != nil {
			t.Fatal(err)
		}
	}
	opened := countOpens(t)
	got, err := NewestSessionTitles(dir, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 10 || got[0].ID != "s59" || got[9].ID != "s50" || got[0].FirstPrompt != "prompt 59" {
		t.Fatalf("got %d sessions, first %+v", len(got), got[0])
	}
	// Per file: one head read and one tail read; never a file outside the newest 10.
	seen := map[string]bool{}
	for _, p := range *opened {
		seen[filepath.Base(p)] = true
	}
	if len(seen) != 10 || len(*opened) > 20 {
		t.Fatalf("opened %d files (%d opens): %v", len(seen), len(*opened), seen)
	}
}

func TestListProjectsOpensAtMostOneFilePerProject(t *testing.T) {
	l := Layout{ClaudeDir: t.TempDir()}
	for p := 0; p < 60; p++ {
		dir := filepath.Join(l.ProjectsDir(), fmt.Sprintf("-proj%02d", p))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		for s := 0; s < 40; s++ {
			body := fmt.Sprintf(`{"type":"user","cwd":"/x/proj%02d"}`+"\n", p)
			if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("s%02d.jsonl", s)), []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	opened := countOpens(t)
	ps, err := ListProjects(l)
	if err != nil || len(ps) != 60 {
		t.Fatalf("%d projects, %v", len(ps), err)
	}
	if len(*opened) > 60 {
		t.Fatalf("opened %d files for 60 projects", len(*opened))
	}
}
