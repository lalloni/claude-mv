package cli

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate"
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
	gp, err := chooseProject(Env{Picker: fake}, f.Layout, &stderr, "FROM", older, false)
	if got := gp.Path; err != nil || got != newer || gp.Dir != f.ProjectDir(newer) {
		t.Fatalf("got %+v, %v; want %q", gp, err, newer)
	}
	if want := "FROM: " + newer + "\n"; stderr.String() != want {
		t.Fatalf("stderr = %q, want %q", stderr.String(), want)
	}
	call := fake.Calls[0]
	if call.Opts.Prompt != "FROM> " {
		t.Fatalf("prompt = %q", call.Opts.Prompt)
	}
	// Value is the slug dir the lazy preview helper decodes, in
	// newest-first order: newer, gone (72h), bad slug (1000h); older excluded.
	wantDirs := []string{f.ProjectDir(newer), f.ProjectDir(gone), bad}
	if len(call.Items) != 3 {
		t.Fatalf("%d items", len(call.Items))
	}
	for i, it := range call.Items {
		if it.Value != wantDirs[i] {
			t.Fatalf("item %d value = %q, want %q", i, it.Value, wantDirs[i])
		}
		if it.Preview != "" || it.Search != "" {
			t.Fatalf("item %d: Preview=%q Search=%q, want both empty", i, it.Preview, it.Search)
		}
		if strings.Contains(it.Display, older) {
			t.Fatalf("excluded project listed: %+v", it)
		}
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
	if !strings.Contains(call.Items[1].Display, gone) || !strings.Contains(call.Items[1].Display, "missing") {
		t.Fatalf("missing marker absent: %q", call.Items[1].Display)
	}
	if !strings.HasSuffix(call.Items[2].Display, "?") || !strings.Contains(call.Items[2].Display, "-bad-slug") {
		t.Fatalf("? marker absent: %q", call.Items[2].Display)
	}
	// The preview is lazy: a command re-executing this binary, never built here.
	pc := call.Opts.PreviewCmd
	if len(pc) != 5 || pc[1] != "__preview" || pc[2] != "project" || pc[3] != "--claude-dir" || pc[4] != f.Layout.ClaudeDir {
		t.Fatalf("PreviewCmd = %q", pc)
	}
}

func TestPreviewHelperPrintsNewestTitlesAndRefusesOutsideProjects(t *testing.T) {
	f := testfixture.New(t)
	cwd := filepath.Join(f.Root, "p")
	dir := f.AddProject(cwd)
	now := time.Now()
	for i, prompt := range []string{"first prompt", "second prompt", "third prompt"} {
		id := "id" + string(rune('a'+i))
		f.WriteSession(dir, id, cwd, prompt)
		ts := now.Add(-time.Duration(3-i) * time.Hour)
		_ = os.Chtimes(filepath.Join(dir, id+".jsonl"), ts, ts)
	}
	enc := func(p string) string { return base64.StdEncoding.EncodeToString([]byte(p)) }
	var out bytes.Buffer
	code := runPreview([]string{"project", "--claude-dir", f.Layout.ClaudeDir, enc(dir)}, &out, Env{})
	lines := strings.Split(strings.TrimRight(out.String(), "\n"), "\n")
	if code != 0 || len(lines) != 3 || !strings.HasPrefix(lines[0], "third prompt  1h ago") || !strings.HasPrefix(lines[2], "first prompt  3h ago") {
		t.Fatalf("code=%d out=%q", code, out.String())
	}
	for _, bad := range []string{f.Root, f.Layout.ProjectsDir(), filepath.Join(f.Layout.ProjectsDir(), "..", ".."), filepath.Join(f.Layout.ProjectsDir(), "..", "x"), "/etc", "relative/dir"} {
		out.Reset()
		if code := runPreview([]string{"project", "--claude-dir", f.Layout.ClaudeDir, enc(bad)}, &out, Env{}); code != 2 || out.Len() != 0 {
			t.Fatalf("%q: code=%d out=%q, want refusal", bad, code, out.String())
		}
	}
	// Failures show nothing and succeed.
	for _, args := range [][]string{
		{"project", "--claude-dir", f.Layout.ClaudeDir, "!!notbase64"},
		{"project", "--claude-dir", f.Layout.ClaudeDir, enc(filepath.Join(f.Layout.ProjectsDir(), "missing"))},
		{"nonsense"}, {},
	} {
		out.Reset()
		if code := runPreview(args, &out, Env{}); code != 0 || out.Len() != 0 {
			t.Fatalf("%q: code=%d out=%q", args, code, out.String())
		}
	}
	// Through Run too, without a terminal.
	var rout, rerr bytes.Buffer
	if code := Run([]string{"__preview", "project", "--claude-dir", f.Layout.ClaudeDir, enc(dir)}, strings.NewReader(""), &rout, &rerr, Env{}); code != 0 || !strings.Contains(rout.String(), "third prompt") {
		t.Fatalf("Run: code=%d out=%q", code, rout.String())
	}
}

func TestChooseProjectReturnsSlugDirForUnrecoverablePath(t *testing.T) {
	f := testfixture.New(t)
	bad := filepath.Join(f.Layout.ProjectsDir(), "-bad-slug")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "x.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := chooseProject(Env{Picker: &picker.Fake{Select: []int{0}}}, f.Layout, &bytes.Buffer{}, "FROM", "", false)
	if err != nil || got.PathKnown || got.Slug != "-bad-slug" || got.Dir != bad {
		t.Fatalf("got %+v, %v", got, err)
	}
}

func TestChooseProjectExistingOnlyDropsUnknownAndMissing(t *testing.T) {
	f, newer, _, _ := chooseFixture(t) // newer, older exist; gone is missing
	bad := filepath.Join(f.Layout.ProjectsDir(), "-bad-slug")
	if err := os.MkdirAll(bad, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bad, "x.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fake := &picker.Fake{Select: []int{0}}
	if _, err := chooseProject(Env{Picker: fake}, f.Layout, &bytes.Buffer{}, "TO", "", true); err != nil {
		t.Fatal(err)
	}
	if len(fake.Calls[0].Items) != 2 {
		t.Fatalf("items = %+v", fake.Calls[0].Items)
	}
	for _, it := range fake.Calls[0].Items {
		if strings.Contains(it.Display, "missing") || strings.Contains(it.Display, "?") {
			t.Fatalf("dead end offered: %q", it.Display)
		}
	}
	if !strings.Contains(fake.Calls[0].Items[0].Display, newer) {
		t.Fatalf("first = %q", fake.Calls[0].Items[0].Display)
	}
}

func TestChooseProjectAbortedPropagates(t *testing.T) {
	f, _, _, _ := chooseFixture(t)
	var stderr bytes.Buffer
	_, err := chooseProject(Env{Picker: &picker.Fake{Err: picker.ErrAborted}}, f.Layout, &stderr, "FROM", "", false)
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
	_, err := chooseProject(Env{Picker: fake}, f.Layout, &bytes.Buffer{}, "FROM", "", false)
	if err == nil || errors.Is(err, picker.ErrAborted) || !strings.Contains(err.Error(), "no Claude projects found under "+f.Layout.ProjectsDir()) {
		t.Fatalf("err = %v", err)
	}
	// Excluding the only project behaves the same.
	f2 := testfixture.New(t)
	only := filepath.Join(f2.Root, "only")
	f2.AddProject(only, "s1")
	_, err = chooseProject(Env{Picker: fake}, f2.Layout, &bytes.Buffer{}, "FROM", only, false)
	if err == nil || !strings.Contains(err.Error(), "no Claude projects found under "+f2.Layout.ProjectsDir()) {
		t.Fatalf("exclude-only err = %v", err)
	}
	if len(fake.Calls) != 0 {
		t.Fatal("picker called with no items")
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

func TestPreviewOnlyDispatchesForExactHelperShape(t *testing.T) {
	// Any other __preview shape is not swallowed: it reaches the move
	// command, which rejects the positional with the usual hint.
	for _, args := range [][]string{{"__preview", "NEW"}, {"__preview"}, {"__preview", "project", "--claude-dir", "/x"}} {
		code, out, errs := run(args...)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "claude-mv: unexpected argument \"__preview\"\nuse --from-dir/--to-dir/--session\n") || !strings.Contains(errs, "Usage") {
			t.Fatalf("%q: code=%d out=%q err=%q", args, code, out, errs)
		}
	}
	for _, args := range [][]string{
		{"__preview", "project", "--claude-dir", "/x"},
		{"__preview", "project", "--claude-dir", "/x", "AAAA", "extra"},
		{"__preview", "other", "--claude-dir", "/x", "AAAA"},
		{"__preview", "project", "--dir", "/x", "AAAA"},
	} {
		if isPreviewShape(args) {
			t.Fatalf("%q treated as the helper", args)
		}
	}
	if !isPreviewShape([]string{"__preview", "project", "--claude-dir", "/x", "AAAA"}) {
		t.Fatal("exact shape not recognised")
	}
}

func TestUsageMarksPickerArgumentsOptional(t *testing.T) {
	code, out, _ := run("help")
	for _, want := range []string{"claude-mv [--from-dir [DIR]]", "list-sessions [--from-dir [DIR]]", "restore [--backup [ID]]", "fuzzy picker opens", "--json is not set"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Fatalf("usage lacks %q:\n%s", want, out)
		}
	}
}

func TestTruncateStripsControlCharacters(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"a\x1b[31mred\x1b[0m b", "a[31mred[0m b"},
		{"\x1b]0;evil title\x07after", "]0;evil titleafter"},
		{"bell\x07here", "bellhere"},
		{"c1\u009bx\u0085y", "c1x y"}, // CSI removed; NEL counts as whitespace
		{"tab\tand\nnewline  spaces", "tab and newline spaces"},
		{"del\x7fx", "delx"},
	} {
		got := truncate(tc.in, 80)
		if got != tc.want || strings.ContainsAny(got, "\x1b\x07\x7f\u009b") {
			t.Fatalf("truncate(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
	if got := truncate("\x1b[31m"+strings.Repeat("é", 20), 5); got != "[31mé…" && len([]rune(got)) != 5 {
		t.Fatalf("got %q", got)
	}
}

func TestPrintSessionsAndPickerDisplayAreFreeOfEscapes(t *testing.T) {
	f := testfixture.New(t)
	cwd := filepath.Join(f.Root, "p")
	dir := f.AddProject(cwd)
	f.WriteSession(dir, "e1", cwd, "hello \x1b[31mred\x07 \x1b]0;pwn\x07there")
	ss, err := claudestate.ListSessions(dir)
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	printSessions(&b, ss)
	if strings.ContainsAny(b.String(), "\x1b\x07") {
		t.Fatalf("escape reached output: %q", b.String())
	}
	fake := &picker.Fake{Select: []int{0}}
	if _, err := pickSessions(Env{Picker: fake}, &bytes.Buffer{}, dir, cwd); err != nil {
		t.Fatal(err)
	}
	for _, it := range fake.Calls[0].Items {
		if strings.ContainsAny(it.Display+it.Preview, "\x1b\x07") {
			t.Fatalf("escape reached picker item: %q / %q", it.Display, it.Preview)
		}
	}
}

func TestSessionPreviewStripsControlsFromTitle(t *testing.T) {
	pv := sessionPreview(claudestate.LightSession{ID: "x", Title: "T\x1b[31m\x07itle", FirstPrompt: "p\x1bq"})
	if strings.ContainsAny(pv, "\x1b\x07") || !strings.Contains(pv, "T[31mitle") {
		t.Fatalf("preview = %q", pv)
	}
}
