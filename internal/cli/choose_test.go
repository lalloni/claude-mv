package cli

import (
	"bufio"
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate/testfixture"
	"claude-mv/internal/picker"
)

func TestInteractiveRequiresBothTTYsAndNoJSON(t *testing.T) {
	yes := func() bool { return true }
	no := func() bool { return false }
	for _, tc := range []struct {
		name   string
		in, er func() bool
		json   bool
		want   bool
	}{
		{"both", yes, yes, false, true},
		{"stdin only", yes, no, false, false},
		{"stderr only", no, yes, false, false},
		{"neither", no, no, false, false},
		{"json", yes, yes, true, false},
		{"nil funcs", nil, nil, false, false},
		{"nil stderr", yes, nil, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := (Env{IsTTY: tc.in, StderrTTY: tc.er}).interactive(tc.json); got != tc.want {
				t.Fatalf("interactive = %v, want %v", got, tc.want)
			}
		})
	}
}

func chooseFixture(t *testing.T) (*testfixture.Fixture, string, string, string) {
	t.Helper()
	f := testfixture.New(t)
	older := filepath.Join(f.Root, "older")
	newer := filepath.Join(f.Root, "newer")
	gone := filepath.Join(f.Root, "gone")
	for _, d := range []string{older, newer} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	for _, p := range []struct {
		cwd string
		age time.Duration
	}{{older, 48 * time.Hour}, {newer, time.Hour}, {gone, 72 * time.Hour}} {
		dir := f.AddProject(p.cwd, "s1")
		if err := os.Chtimes(filepath.Join(dir, "s1.jsonl"), now.Add(-p.age), now.Add(-p.age)); err != nil {
			t.Fatal(err)
		}
	}
	return f, newer, older, gone
}

func TestChooseProjectBuildsItemsAndReturnsPath(t *testing.T) {
	f, newer, older, gone := chooseFixture(t)
	// A slug dir whose path cannot be recovered (no cwd in any session).
	bad := filepath.Join(f.Layout.ProjectsDir(), "-bad-slug")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "x.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-1000 * time.Hour)
	_ = os.Chtimes(filepath.Join(bad, "x.jsonl"), old, old)

	fake := &picker.Fake{Select: []int{0}}
	var stderr bytes.Buffer
	got, err := chooseProject(Env{Picker: fake}, f.Layout, &stderr, "FROM", older)
	if err != nil || got != newer {
		t.Fatalf("got %q, %v; want %q", got, err, newer)
	}
	if want := "FROM: " + newer + "\n"; stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	call := fake.Calls[0]
	if call.Opts.Prompt != "FROM> " {
		t.Fatalf("prompt = %q", call.Opts.Prompt)
	}
	var paths []string
	for _, it := range call.Items {
		paths = append(paths, it.Value)
		if strings.Contains(it.Value, older) {
			t.Fatalf("excluded project listed: %+v", it)
		}
	}
	// newest first: newer, gone (72h), bad slug (1000h); older excluded.
	if len(paths) != 3 || paths[0] != newer || paths[1] != gone || paths[2] != "-bad-slug" {
		t.Fatalf("order = %v", paths)
	}
	it0 := call.Items[0]
	for _, w := range []string{newer, "1 session", "1h ago"} {
		if !strings.Contains(it0.Display, w) {
			t.Fatalf("Display %q lacks %q", it0.Display, w)
		}
	}
	if strings.Contains(it0.Display, "missing") || strings.Contains(it0.Display, "?") {
		t.Fatalf("unexpected marker: %q", it0.Display)
	}
	if !strings.Contains(call.Items[1].Display, "missing") {
		t.Fatalf("missing marker absent: %q", call.Items[1].Display)
	}
	if !strings.Contains(call.Items[2].Display, "?") {
		t.Fatalf("? marker absent: %q", call.Items[2].Display)
	}
	if !strings.Contains(it0.Preview, "s1") && it0.Preview == "" {
		t.Fatalf("empty preview")
	}
	if strings.Contains(call.Items[2].Preview, "\x00") || call.Items[2].Preview == "" {
		t.Fatalf("bad preview: %q", call.Items[2].Preview)
	}
}

func TestChooseProjectPreviewListsTitlesNewestFirst(t *testing.T) {
	f := testfixture.New(t)
	cwd := filepath.Join(f.Root, "p")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	dir := f.AddProject(cwd)
	now := time.Now()
	for i, prompt := range []string{"first prompt", "second prompt", "third prompt"} {
		id := "id" + string(rune('a'+i))
		f.WriteSession(dir, id, cwd, prompt)
		ts := now.Add(-time.Duration(3-i) * time.Hour)
		_ = os.Chtimes(filepath.Join(dir, id+".jsonl"), ts, ts)
	}
	fake := &picker.Fake{Select: []int{0}}
	if _, err := chooseProject(Env{Picker: fake}, f.Layout, &bytes.Buffer{}, "TO", ""); err != nil {
		t.Fatal(err)
	}
	pv := fake.Calls[0].Items[0].Preview
	i1, i3 := strings.Index(pv, "third prompt"), strings.Index(pv, "first prompt")
	if i1 < 0 || i3 < 0 || i1 > i3 || strings.Count(pv, "\n") != 2 {
		t.Fatalf("preview = %q", pv)
	}
}

func TestChooseProjectUnrecoverablePathNotesSlug(t *testing.T) {
	f := testfixture.New(t)
	bad := filepath.Join(f.Layout.ProjectsDir(), "-bad-slug")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "x.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	got, err := chooseProject(Env{Picker: &picker.Fake{Select: []int{0}}}, f.Layout, &stderr, "FROM", "")
	if err != nil || got != "-bad-slug" {
		t.Fatalf("got %q, %v", got, err)
	}
	if !strings.Contains(stderr.String(), "note: path not recoverable for this project; using slug -bad-slug\n") {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestChooseProjectAbortedPropagates(t *testing.T) {
	f, _, _, _ := chooseFixture(t)
	var stderr bytes.Buffer
	_, err := chooseProject(Env{Picker: &picker.Fake{Err: picker.ErrAborted}}, f.Layout, &stderr, "FROM", "")
	if err != picker.ErrAborted {
		t.Fatalf("err = %v, want ErrAborted unchanged", err)
	}
	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestChooseProjectNoProjectsIsError(t *testing.T) {
	f := testfixture.New(t)
	fake := &picker.Fake{Select: []int{0}}
	_, err := chooseProject(Env{Picker: fake}, f.Layout, &bytes.Buffer{}, "FROM", "")
	if err == nil || errors.Is(err, picker.ErrAborted) || !strings.Contains(err.Error(), "no Claude projects found under "+f.Layout.ProjectsDir()) {
		t.Fatalf("err = %v", err)
	}
	// Everything excluded behaves the same.
	f2, _, _, _ := chooseFixture(t)
	if _, err := chooseProject(Env{Picker: fake}, f2.Layout, &bytes.Buffer{}, "FROM", "nope"); err != nil {
		t.Fatal(err)
	}
}

func TestPromptLineExpandsTilde(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"~\n", "/h"}, {"~/x/y\n", "/h/x/y"}, {"  /abs/p  \n", "/abs/p"}, {"~other\n", "~other"}, {"nonl", "nonl"},
	} {
		var stderr bytes.Buffer
		got, err := promptLine(bufio.NewReader(strings.NewReader(tc.in)), &stderr, "/h", "TO: ")
		if err != nil || got != tc.want {
			t.Fatalf("%q: got %q, %v; want %q", tc.in, got, err, tc.want)
		}
		if stderr.String() != "TO: " {
			t.Fatalf("prompt printed %q", stderr.String())
		}
	}
}

func TestPromptLineEOFAborts(t *testing.T) {
	for _, in := range []string{"", "\n", "   \n"} {
		_, err := promptLine(bufio.NewReader(strings.NewReader(in)), &bytes.Buffer{}, "/h", "TO: ")
		if err != picker.ErrAborted {
			t.Fatalf("%q: err = %v, want ErrAborted", in, err)
		}
	}
}
