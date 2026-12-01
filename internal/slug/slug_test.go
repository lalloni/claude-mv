package slug

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlugReplacesNonAlnum(t *testing.T) {
	if got, want := Slug("/Users/p/My Drive/a@b.c"), "-Users-p-My-Drive-a-b-c"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
	if got, want := Slug("/a/日本/b"), "-a----b"; got != want {
		t.Errorf("CJK: got %q want %q", got, want)
	}
}

func TestRewriteExactAndPrefix(t *testing.T) {
	if got, ok := Rewrite("/a/foo", "/a/foo", "/b/bar"); !ok || got != "/b/bar" {
		t.Errorf("exact: %q %v", got, ok)
	}
	if got, ok := Rewrite("/a/foo/x/y", "/a/foo", "/b/bar"); !ok || got != "/b/bar/x/y" {
		t.Errorf("prefix: %q %v", got, ok)
	}
}

func TestRewriteIgnoresSiblingPrefix(t *testing.T) {
	if got, ok := Rewrite("/a/foo-bar", "/a/foo", "/b"); ok || got != "/a/foo-bar" {
		t.Errorf("sibling rewritten: %q %v", got, ok)
	}
}

func TestWithin(t *testing.T) {
	cases := []struct {
		p, root string
		want    bool
	}{
		{"/a/foo", "/a/foo", true},
		{"/a/foo/x", "/a/foo", true},
		{"/a/foo-bar", "/a/foo", false},
		{"/a", "/a/foo", false},
	}
	for _, c := range cases {
		if got := Within(c.p, c.root); got != c.want {
			t.Errorf("Within(%q,%q)=%v", c.p, c.root, got)
		}
	}
}

func TestNormalizeTrailingSlashAndDotDot(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Normalize(dir + "/x/../y/")
	if err != nil {
		t.Fatal(err)
	}
	if want := dir + "/y"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestNormalizeResolvesSymlinkedParent(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	real := filepath.Join(dir, "real")
	if err := os.Mkdir(real, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	got, err := Normalize(link + "/new/child")
	if err != nil {
		t.Fatal(err)
	}
	if want := real + "/new/child"; got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestNormalizeExpandsTilde(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	want, _ := filepath.EvalSymlinks(home)
	got, err := Normalize("~/zz")
	if err != nil {
		t.Fatal(err)
	}
	if got != want+"/zz" {
		t.Errorf("got %q want %q", got, want+"/zz")
	}
}

func TestCheckLength(t *testing.T) {
	if err := CheckLength(strings.Repeat("a", 200)); err != nil {
		t.Errorf("200 should pass: %v", err)
	}
	err := CheckLength(strings.Repeat("a", 201))
	if err == nil || !strings.Contains(err.Error(), "unsupported path length") {
		t.Errorf("got %v", err)
	}
}

func TestSlugAstralCharIsTwoDashes(t *testing.T) {
	// Claude Code slugs with a JS regex without the u flag, so each UTF-16
	// code unit becomes '-': an emoji (surrogate pair) gives two dashes,
	// a BMP character like é one.
	cases := map[string]string{
		"/a/🚀x":  "-a---x",
		"/a/é":   "-a--",
		"/a/日本":  "-a---",
		"/a/𝒳/b": "-a----b",
	}
	for in, want := range cases {
		if got := Slug(in); got != want {
			t.Errorf("Slug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestCheckLengthCountsUTF16Units(t *testing.T) {
	p := "/" + strings.Repeat("🚀", 100) // 1 + 200 dashes
	if err := CheckLength(Slug(p)); err == nil {
		t.Fatal("201-char slug accepted")
	}
	if err := CheckLength(Slug("/" + strings.Repeat("🚀", 99) + "a")); err != nil {
		t.Fatal(err)
	}
}

func TestNormalizeUsesOnDiskCase(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "Work", "Gamma"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "work", "gamma")); err != nil {
		t.Skip("filesystem is case-sensitive")
	}
	got, err := Normalize(filepath.Join(dir, "work", "gamma", "new"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "Work", "Gamma", "new"); got != want {
		t.Errorf("got %q want %q", got, want)
	}
	// NormalizeParent keeps the last component as typed (case-only rename).
	got, err = NormalizeParent(filepath.Join(dir, "work", "gamma"))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, "Work", "gamma"); got != want {
		t.Errorf("NormalizeParent got %q want %q", got, want)
	}
}

func TestNormalizeUsesOnDiskUnicodeForm(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	nfd, nfc := "cafe\u0301", "caf\u00e9"
	if err := os.Mkdir(filepath.Join(dir, nfd), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, nfc)); err != nil {
		t.Skip("filesystem is not normalization-insensitive")
	}
	got, err := Normalize(filepath.Join(dir, nfc))
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(dir, nfd); got != want {
		t.Errorf("got %q want %q", got, want)
	}
}

func TestNormalizePrefersExactName(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "abc"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Normalize(filepath.Join(dir, "abc"))
	if err != nil || got != filepath.Join(dir, "abc") {
		t.Fatalf("got %q %v", got, err)
	}
}
