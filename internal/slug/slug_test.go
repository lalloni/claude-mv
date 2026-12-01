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
