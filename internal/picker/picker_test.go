package picker

import (
	"encoding/base64"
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
	got := encodeLine(0, Item{Display: "a\x00b", Search: "c\x00d", Preview: "e\x00f"}, false)
	if strings.ContainsRune(got, 0) {
		t.Fatalf("NUL survived: %q", got)
	}
}

func TestEncodePreviewCapAppliesToEncodedSize(t *testing.T) {
	// Backslashes double when encoded; the encoded text must still fit.
	got := encodePreview(strings.Repeat(`\`, maxPreviewBytes))
	if len(got) > maxPreviewBytes+32 {
		t.Fatalf("encoded len = %d", len(got))
	}
	body, ok := strings.CutSuffix(got, `\n`+truncatedMarker)
	if !ok {
		t.Fatalf("no marker: %q", got[len(got)-20:])
	}
	if len(body)%2 != 0 || strings.Trim(body, `\`) != "" {
		t.Fatalf("cut inside an escape pair (len %d)", len(body))
	}
	// Newline escapes are pairs too: an odd limit must not split `\n`.
	got = encodePreview(strings.Repeat("a\n", maxPreviewBytes))
	body, _ = strings.CutSuffix(got, `\n`+truncatedMarker)
	if strings.HasSuffix(body, `\`) && !strings.HasSuffix(body, `\n`) {
		t.Fatalf("dangling backslash: %q", body[len(body)-5:])
	}
}

func TestFzfArgsPreviewCmdQuotesAndWins(t *testing.T) {
	args := fzfArgs([]Item{{Preview: "static"}}, Options{PreviewCmd: []string{"/bin/it's", "__preview", "a b"}})
	var pv string
	for _, a := range args {
		if strings.HasPrefix(a, "--preview=") {
			pv = a
		}
	}
	want := `--preview='/bin/it'\''s' '__preview' 'a b' {5}`
	if pv != want {
		t.Fatalf("preview = %q, want %q", pv, want)
	}
	if strings.Contains(strings.Join(args, " "), "printf") {
		t.Fatal("static preview used despite PreviewCmd")
	}
}

func TestEncodeLineCarriesBase64Value(t *testing.T) {
	got := strings.Split(encodeLine(3, Item{Value: "/a'b $(x)\ttab é", Display: "d"}, true), "\t")
	if len(got) != 5 || got[0] != "3" || got[3] != "" {
		t.Fatalf("fields = %q", got)
	}
	dec, err := base64.StdEncoding.DecodeString(got[4])
	if err != nil || string(dec) != "/a'b $(x)\ttab é" {
		t.Fatalf("value field = %q (%v)", got[4], err)
	}
}

func TestPreviewOptionRefusesFzfPlaceholders(t *testing.T) {
	for _, bad := range []string{"/tmp/x{2}y", "/tmp/{}", "/tmp/{q}", "/tmp/lone{", "lone}"} {
		if pv, ok := previewOption([]string{"/bin/x", "--claude-dir", bad}); ok || pv != "" {
			t.Fatalf("%q accepted: %q", bad, pv)
		}
		items := []Item{{Value: "v", Preview: "static"}}
		args := fzfArgs(items, Options{PreviewCmd: []string{"/bin/x", bad}})
		joined := strings.Join(args, "\x00")
		if !strings.Contains(joined, "--preview=printf '%b' {4}") || strings.Contains(joined, bad) {
			t.Fatalf("%q: no static fallback / leaked: %q", bad, args)
		}
		// Lines then carry the static preview, not an empty lazy one.
		if _, lazy := previewOption([]string{bad}); lazy {
			t.Fatal("lazy")
		}
		if got := strings.Split(encodeLine(0, items[0], false), "\t")[3]; got != "static" {
			t.Fatalf("static preview field = %q", got)
		}
	}
	// No static preview either: no --preview at all, and no error from Pick's option step.
	for _, a := range fzfArgs([]Item{{Value: "v"}}, Options{PreviewCmd: []string{"/x{q}"}}) {
		if strings.HasPrefix(a, "--preview=") {
			t.Fatalf("unexpected %q", a)
		}
	}
	pv, ok := previewOption([]string{"/my dir/it's", "__preview", "a b"})
	if !ok || pv != `--preview='/my dir/it'\''s' '__preview' 'a b' {5}` {
		t.Fatalf("pv = %q, %v", pv, ok)
	}
}
