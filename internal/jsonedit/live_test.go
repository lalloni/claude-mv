package jsonedit

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func upperLines(_ int, line []byte) ([]byte, bool) {
	if bytes.HasPrefix(line, []byte("x")) {
		return bytes.ToUpper(line), true
	}
	return line, false
}

func appendTo(t *testing.T, p, s string) {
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

func TestRewriteLiveCatchesUpWithAppends(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(p, []byte("x1\ny2\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	calls := 0
	var seen []int
	var final LiveResult
	r, err := RewriteLive(p, func(i int, line []byte) ([]byte, bool) {
		seen = append(seen, i)
		return upperLines(i, line)
	}, LiveOptions{
		BeforeCheck: func(string) {
			calls++
			switch calls {
			case 1:
				appendTo(t, p, "x3\nx4-half")
			case 2:
				appendTo(t, p, "-rest\ny5")
			}
		},
		BeforeRename: func(r LiveResult) error { final = r; return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(p)
	if string(b) != "X1\ny2\nX3\nX4-HALF-REST\ny5" {
		t.Fatalf("got %q", b)
	}
	if !r.Wrote || r.Changed != 3 || r.Size != int64(len(b)) || final.Size != r.Size || len(seen) != 5 {
		t.Fatalf("result %+v seen %v", r, seen)
	}
	if st, _ := os.Stat(p); st.Mode().Perm() != 0o640 {
		t.Fatalf("mode %v", st.Mode())
	}
}

func TestRewriteLiveGivesUpWhenItKeepsGrowing(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(p, []byte("x1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := RewriteLive(p, upperLines, LiveOptions{BeforeCheck: func(string) { appendTo(t, p, "x\n") }})
	if err == nil || !strings.Contains(err.Error(), "kept growing") {
		t.Fatalf("err %v", err)
	}
	b, _ := os.ReadFile(p)
	if !strings.HasPrefix(string(b), "x1\nx\n") || strings.Contains(string(b), "X") {
		t.Fatalf("file changed: %q", b)
	}
	if ents, _ := os.ReadDir(filepath.Dir(p)); len(ents) != 1 {
		t.Fatalf("temp file left: %v", ents)
	}
}

func TestRewriteLiveShrinkAndNoChange(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(p, []byte("x1\nx2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := RewriteLive(p, upperLines, LiveOptions{BeforeCheck: func(string) { _ = os.Truncate(p, 1) }}); err == nil || !strings.Contains(err.Error(), "shrank") {
		t.Fatalf("err %v", err)
	}
	if err := os.WriteFile(p, []byte("y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := RewriteLive(p, upperLines, LiveOptions{BeforeRename: func(LiveResult) error { t.Fatal("rename without change"); return nil }})
	if err != nil || r.Wrote {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestRewriteLiveBeforeRenameErrorAbortsAndAfterRenameError(t *testing.T) {
	p := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(p, []byte("x1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	boom := errors.New("boom")
	if _, err := RewriteLive(p, upperLines, LiveOptions{BeforeRename: func(LiveResult) error { return boom }}); !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != "x1\n" {
		t.Fatalf("changed %q", b)
	}
	r, err := RewriteLive(p, upperLines, LiveOptions{AfterRename: func(string) error { return boom }})
	if !errors.Is(err, boom) || !r.Wrote {
		t.Fatalf("%+v %v", r, err)
	}
	if b, _ := os.ReadFile(p); string(b) != "X1\n" {
		t.Fatalf("not renamed %q", b)
	}
}
