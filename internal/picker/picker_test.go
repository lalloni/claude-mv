package picker

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestFakeReturnsConfiguredSelectionAndRecordsCalls(t *testing.T) {
	f := &Fake{Select: []int{2, 0}}
	items := []Item{{Value: "a"}, {Value: "b"}, {Value: "c"}}
	opts := Options{Prompt: "p> ", Header: "h", Multi: true}

	got, err := f.Pick(items, opts)
	if err != nil {
		t.Fatalf("Pick: %v", err)
	}
	if !reflect.DeepEqual(got, []int{2, 0}) {
		t.Fatalf("selection = %v, want [2 0]", got)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.Calls))
	}
	if !reflect.DeepEqual(f.Calls[0], FakeCall{Items: items, Opts: opts}) {
		t.Fatalf("recorded call = %+v", f.Calls[0])
	}
}

func TestFakeReturnsErrAbortedWhenConfigured(t *testing.T) {
	f := &Fake{Select: []int{1}, Err: ErrAborted}
	got, err := f.Pick([]Item{{Value: "a"}}, Options{})
	if !errors.Is(err, ErrAborted) {
		t.Fatalf("err = %v, want ErrAborted", err)
	}
	if got != nil {
		t.Fatalf("selection = %v, want nil", got)
	}
	if len(f.Calls) != 1 {
		t.Fatalf("calls = %d, want 1", len(f.Calls))
	}
}

func TestFakeEmptyItemsIsErrNoItems(t *testing.T) {
	f := &Fake{Select: []int{0}}
	if _, err := f.Pick(nil, Options{}); !errors.Is(err, ErrNoItems) {
		t.Fatalf("Fake err = %v, want ErrNoItems", err)
	}
	if _, err := NewFzf().Pick(nil, Options{}); !errors.Is(err, ErrNoItems) {
		t.Fatalf("Fzf err = %v, want ErrNoItems", err)
	}
}

func TestEncodePreviewTruncatesOnRuneBoundary(t *testing.T) {
	long := strings.Repeat("é", maxPreviewBytes) // 2 bytes per rune
	got := encodePreview(long)
	if !strings.HasSuffix(got, "…(truncated)") {
		t.Fatalf("no truncation marker: %q", got[len(got)-30:])
	}
	if !utf8.ValidString(got) {
		t.Fatal("truncation split a rune")
	}
	if len(got) > maxPreviewBytes+64 {
		t.Fatalf("len = %d", len(got))
	}
	lines := strings.Repeat("x\n", maxPreviewLines+50)
	if g := encodePreview(lines); !strings.HasSuffix(g, "…(truncated)") || strings.Count(g, `\n`) > maxPreviewLines {
		t.Fatalf("line cap not applied: %d newlines", strings.Count(g, `\n`))
	}
	if g := encodePreview("short\ntext"); strings.Contains(g, "truncated") {
		t.Fatalf("short text marked truncated: %q", g)
	}
}

func TestEncodeLineStripsNUL(t *testing.T) {
	got := encodeLine(0, Item{Display: "a\x00b", Search: "c\x00d", Preview: "e\x00f"})
	if strings.ContainsRune(got, 0) {
		t.Fatalf("NUL survived: %q", got)
	}
}
