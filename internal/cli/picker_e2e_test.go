package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/picker"
)

// runWith runs the CLI with a fake picker and both TTYs set to tty.
func (w *world) runWith(fake *picker.Fake, tty bool, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	env := Env{
		Home:      w.f.Root,
		IsTTY:     func() bool { return tty },
		StderrTTY: func() bool { return tty },
		Picker:    fake,
		Version:   "v0",
		CheckProc: func() error { return nil },
		Proc:      w.proc,
		Now:       func() time.Time { return w.now },
	}
	code := Run(args, strings.NewReader(w.stdin), &out, &errb, env)
	return code, out.String(), errb.String()
}

// newPickWorld is a session world plus a second, older project so that the TO
// picker has something to show. Project order (newest first): from, other.
func newPickWorld(t *testing.T) (*world, string) {
	t.Helper()
	w := newSessionWorld(t)
	other := filepath.Join(w.base, "work", "other")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	d := w.f.AddProject(other, "o1")
	old := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(d, "o1.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	return w, other
}

func TestListSessionsPicksFromWhenMissing(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "list-sessions")
	if code != 0 || len(fake.Calls) != 1 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	if !strings.Contains(out, "s1") || !strings.Contains(errs, "FROM: "+w.from) {
		t.Fatalf("out=%s err=%s", out, errs)
	}
}

func TestListSessionsNoTTYStillUsageError2NeverCallsPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, false, "list-sessions")
	if code != 2 || !strings.Contains(errs, "list-sessions needs FROM") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	code, _, errs = w.runWith(fake, false, w.from)
	if code != 2 || !strings.Contains(errs, "expected FROM and TO") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestListSessionsJSONNeverCallsPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "list-sessions", "--json")
	if code != 2 || !strings.Contains(errs, "list-sessions needs FROM") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestMovePicksFromAndPromptsToInDirMode(t *testing.T) {
	w, _ := newPickWorld(t)
	to := filepath.Join(w.base, "work", "fresh")
	w.stdin = to + "\n"
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true)
	if code != 0 || len(fake.Calls) != 1 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	if !strings.Contains(errs, "Move "+w.from+" to: ") || !strings.Contains(errs, "TO: "+to) {
		t.Fatalf("err=%s", errs)
	}
	if !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
		t.Fatalf("out=%s", out)
	}
}

func TestMovePicksFromAndToInSessionMode(t *testing.T) {
	w, other := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "--session", "s1")
	if code != 0 || len(fake.Calls) != 2 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	for _, it := range fake.Calls[1].Items {
		if strings.Contains(it.Display, w.from) {
			t.Fatalf("TO picker offers FROM: %v", it.Display)
		}
	}
	if !strings.Contains(errs, "FROM: "+w.from) || !strings.Contains(errs, "TO: "+other) {
		t.Fatalf("err=%s", errs)
	}
	if !strings.Contains(out, "move 1 session(s) from "+w.from+" to "+other) {
		t.Fatalf("out=%s", out)
	}
}

func TestMoveSessionFlagsWithoutFromOpenFromPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "--grep", "prompt")
	if code != 0 || len(fake.Calls) != 2 || fake.Calls[0].Opts.Prompt != "FROM> " || fake.Calls[1].Opts.Prompt != "TO> " {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestPickerCancelAtFromExits0AbortedNothingChanged(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Err: picker.ErrAborted}
	code, out, errs := w.runWith(fake, true, "--apply", "--yes")
	if code != 0 || out != "" || !strings.Contains(errs, "Aborted.") {
		t.Fatalf("code=%d out=%q err=%s", code, out, errs)
	}
	if exists(w.f.Layout.BackupsDir()) || !exists(w.from) {
		t.Fatal("changed")
	}
}

func TestPickerCancelAtToAfterSessionsChosenChangesNothing(t *testing.T) {
	w2, _ := newPickWorld(t)
	cancelSecond := &secondAborts{Fake: &picker.Fake{Select: []int{0}}}
	var out, errb bytes.Buffer
	env := Env{Home: w2.f.Root, IsTTY: func() bool { return true }, StderrTTY: func() bool { return true },
		Picker: cancelSecond, CheckProc: func() error { return nil }, Proc: w2.proc, Now: func() time.Time { return w2.now }}
	code := Run([]string{"--session", "s1", "--apply", "--yes"}, strings.NewReader(""), &out, &errb, env)
	if code != 0 || !strings.Contains(errb.String(), "Aborted.") || cancelSecond.n != 2 {
		t.Fatalf("code=%d n=%d err=%s", code, cancelSecond.n, errb.String())
	}
	if exists(w2.f.Layout.BackupsDir()) || !exists(w2.f.ProjectDir(w2.from)) {
		t.Fatal("changed")
	}
}

type secondAborts struct {
	*picker.Fake
	n int
}

func (s *secondAborts) Pick(items []picker.Item, o picker.Options) ([]int, error) {
	s.n++
	if s.n == 2 {
		return nil, picker.ErrAborted
	}
	return s.Fake.Pick(items, o)
}

func TestListSessionsJSONHasAdditiveTitleField(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("list-sessions", w.from, "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	var vs []map[string]any
	if err := json.Unmarshal([]byte(out), &vs); err != nil || len(vs) == 0 {
		t.Fatalf("%v: %s", err, out)
	}
	for _, k := range []string{"id", "size", "modified", "messages", "first_prompt", "title"} {
		if _, ok := vs[0][k]; !ok {
			t.Fatalf("missing %q in %s", k, out)
		}
	}
	if strings.Index(out, "\"title\"") < strings.Index(out, "\"first_prompt\"") {
		t.Fatalf("title must come after first_prompt: %s", out)
	}
}

func TestListSessionsHumanShowsTitleColumn(t *testing.T) {
	w := newWorld(t)
	path := filepath.Join(w.f.ProjectDir(w.from), "s1.jsonl")
	b, _ := os.ReadFile(path)
	b = append(b, []byte(`{"type":"ai-title","aiTitle":"Fancy Title","sessionId":"s1"}`+"\n")...)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errs := w.run("list-sessions", w.from)
	if code != 0 || !strings.Contains(out, "TITLE") || !strings.Contains(out, "Fancy Title") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
}

func TestStdoutOnlyContainsListingWhenPickerUsed(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	_, out, _ := w.runWith(fake, true, "list-sessions")
	if strings.Contains(out, "FROM:") || strings.Contains(out, "Aborted") || !strings.HasPrefix(out, "ID") {
		t.Fatalf("stdout polluted: %s", out)
	}
}
