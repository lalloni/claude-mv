package apply

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// coverTrees builds a source slug dir and an exact copy of it, returning
// both roots.
func coverTrees(t *testing.T) (src, dst string) {
	t.Helper()
	base := t.TempDir()
	src, dst = filepath.Join(base, "src"), filepath.Join(base, "dst")
	for _, root := range []string{src, dst} {
		cwd := "/old"
		if root == dst {
			cwd = "/new/longer/path"
		}
		write(t, filepath.Join(root, "s1.jsonl"), `{"cwd":"`+cwd+`","n":1}`+"\n"+`{"cwd":"`+cwd+`","n":2}`+"\n")
		write(t, filepath.Join(root, "memory", "MEMORY.md"), "remember")
		write(t, filepath.Join(root, "s1", "tool-results", "out.txt"), "result")
		if err := os.MkdirAll(filepath.Join(root, "s1", "empty"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../s1.jsonl", filepath.Join(root, "s1", "link")); err != nil {
			t.Fatal(err)
		}
	}
	return src, dst
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func wantCoverErr(t *testing.T, err error, rel string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), rel) {
		t.Fatalf("err %v, want one naming %s", err, rel)
	}
}

func TestVerifyTreeCoversIdenticalTree(t *testing.T) {
	src, dst := coverTrees(t)
	if err := verifyTreeCovers(src, dst); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyTreeCoversMissingMemoryFile(t *testing.T) {
	src, dst := coverTrees(t)
	if err := os.Remove(filepath.Join(dst, "memory", "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("memory", "MEMORY.md"))
}

func TestVerifyTreeCoversModifiedNonJSONL(t *testing.T) {
	src, dst := coverTrees(t)
	write(t, filepath.Join(dst, "s1", "tool-results", "out.txt"), "resulT")
	wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("s1", "tool-results", "out.txt"))
}

func TestVerifyTreeCoversJSONLLineCountMismatch(t *testing.T) {
	src, dst := coverTrees(t)
	write(t, filepath.Join(dst, "s1.jsonl"), `{"cwd":"/new","n":1}`+"\n")
	wantCoverErr(t, verifyTreeCovers(src, dst), "s1.jsonl")
}

func TestVerifyTreeCoversJSONLWithRewrittenCwdIsFine(t *testing.T) {
	src, dst := coverTrees(t)
	if readAll(t, filepath.Join(src, "s1.jsonl")) == readAll(t, filepath.Join(dst, "s1.jsonl")) {
		t.Fatal("fixture: jsonl files should differ by cwd")
	}
	if err := verifyTreeCovers(src, dst); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyTreeCoversExtraDestinationFileIsFine(t *testing.T) {
	src, dst := coverTrees(t)
	write(t, filepath.Join(dst, "t0.jsonl"), `{"cwd":"/new"}`+"\n")
	write(t, filepath.Join(dst, "memory", "other.md"), "theirs")
	if err := verifyTreeCovers(src, dst); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyTreeCoversSymlinkTarget(t *testing.T) {
	t.Run("different target", func(t *testing.T) {
		src, dst := coverTrees(t)
		link := filepath.Join(dst, "s1", "link")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../other.jsonl", link); err != nil {
			t.Fatal(err)
		}
		wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("s1", "link"))
	})
	t.Run("missing", func(t *testing.T) {
		src, dst := coverTrees(t)
		if err := os.Remove(filepath.Join(dst, "s1", "link")); err != nil {
			t.Fatal(err)
		}
		wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("s1", "link"))
	})
	t.Run("replaced by the file it pointed to", func(t *testing.T) {
		src, dst := coverTrees(t)
		link := filepath.Join(dst, "s1", "link")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		write(t, link, readAll(t, filepath.Join(src, "s1.jsonl")))
		wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("s1", "link"))
	})
}

func TestVerifyTreeCoversMissingSubdirectory(t *testing.T) {
	t.Run("empty", func(t *testing.T) {
		src, dst := coverTrees(t)
		if err := os.Remove(filepath.Join(dst, "s1", "empty")); err != nil {
			t.Fatal(err)
		}
		wantCoverErr(t, verifyTreeCovers(src, dst), filepath.Join("s1", "empty"))
	})
	t.Run("with content", func(t *testing.T) {
		src, dst := coverTrees(t)
		if err := os.RemoveAll(filepath.Join(dst, "memory")); err != nil {
			t.Fatal(err)
		}
		wantCoverErr(t, verifyTreeCovers(src, dst), "memory")
	})
	t.Run("destination root missing", func(t *testing.T) {
		src, dst := coverTrees(t)
		if err := os.RemoveAll(dst); err != nil {
			t.Fatal(err)
		}
		if err := verifyTreeCovers(src, dst); err == nil {
			t.Fatal("missing destination accepted")
		}
	})
	t.Run("directory replaced by a file", func(t *testing.T) {
		src, dst := coverTrees(t)
		if err := os.RemoveAll(filepath.Join(dst, "memory")); err != nil {
			t.Fatal(err)
		}
		write(t, filepath.Join(dst, "memory"), "flat")
		wantCoverErr(t, verifyTreeCovers(src, dst), "memory")
	})
}

func readAll(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestVerifyTreeCoversInvalidLineCountMismatch(t *testing.T) {
	src, dst := coverTrees(t)
	// Same number of lines, but the source's last line is not (yet) JSON.
	write(t, filepath.Join(src, "s1.jsonl"), `{"cwd":"/old","n":1}`+"\n"+`{"cwd":"/old","n":`)
	write(t, filepath.Join(dst, "s1.jsonl"), `{"cwd":"/new","n":1}`+"\n"+`{"cwd":"/new","n":2}`+"\n")
	wantCoverErr(t, verifyTreeCovers(src, dst), "s1.jsonl")
}

func TestSameDirectoryAsDestinationIsSkippedSilently(t *testing.T) {
	claude := t.TempDir()
	d := filepath.Join(claude, "projects", "-work-foo")
	write(t, filepath.Join(d, "s1.jsonl"), `{"cwd":"/work/foo"}`+"\n")
	a := &applier{
		res:   &Result{SourceDirsKept: []SourceKept{}},
		slugs: []slugCopy{{src: d, dst: d}},
	}
	a.l.ClaudeDir = claude
	if err := a.removeSourceDirs(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(d, "s1.jsonl")); err != nil {
		t.Fatalf("same directory removed: %v", err)
	}
	if a.res.SourceDirsRemoved != 0 || len(a.res.SourceDirsKept) != 0 {
		t.Fatalf("result %+v", a.res)
	}
}

func TestStatOfRecordsInodeAndCtime(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	write(t, p, "x")
	info, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	s := statOf(info)
	if !s.hasSysStat || s.ino == 0 || s.ctime == 0 {
		t.Fatalf("platform stat not used: %+v", s)
	}
}
