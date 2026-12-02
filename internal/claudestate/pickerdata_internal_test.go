package claudestate

import (
	"os"
	"path/filepath"
	"testing"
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
