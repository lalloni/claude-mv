package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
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
	if code != 2 || !strings.Contains(errs, "--from-dir is required") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	code, _, errs = w.runWith(fake, false, "--from-dir", w.from)
	if code != 2 || !strings.Contains(errs, "--to-dir is required") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestListSessionsJSONNeverCallsPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "list-sessions", "--json")
	if code != 2 || !strings.Contains(errs, "--from-dir is required") || len(fake.Calls) != 0 {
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
	code, out, errs := w.run("list-sessions", "--from-dir", w.from, "--json")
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
	code, out, errs := w.run("list-sessions", "--from-dir", w.from)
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

// scripted returns selects[i] on call i and records the calls.
type scripted struct {
	selects [][]int
	calls   []picker.FakeCall
}

func (s *scripted) Pick(items []picker.Item, o picker.Options) ([]int, error) {
	if len(items) == 0 {
		return nil, picker.ErrNoItems
	}
	i := len(s.calls)
	s.calls = append(s.calls, picker.FakeCall{Items: items, Opts: o})
	if i >= len(s.selects) {
		return nil, picker.ErrAborted
	}
	return s.selects[i], nil
}

func TestPickSessionsMultiSelectReturnsIDs(t *testing.T) {
	w := newSessionWorld(t)
	fake := &picker.Fake{Select: []int{2, 0, 0}}
	var errb bytes.Buffer
	env := Env{Picker: fake, Now: func() time.Time { return w.now }}
	ids, err := pickSessions(env, &errb, w.f.ProjectDir(w.from), w.from)
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 2 || ids[0] != "s1" || ids[1] != "s3" {
		t.Fatalf("ids=%v", ids)
	}
	if errb.String() != "SESSIONS: s1,s3\n" {
		t.Fatalf("stderr = %q", errb.String())
	}
	c := fake.Calls[0]
	if !c.Opts.Multi || c.Opts.Prompt != "sessions> " || len(c.Items) != 3 || c.Items[0].Value != "s1" {
		t.Fatalf("call=%+v", c)
	}
	if !strings.Contains(c.Items[1].Display, "prompt s2") || !strings.Contains(c.Items[0].Display, "s1") {
		t.Fatalf("display=%q", c.Items[1].Display)
	}
	if !strings.Contains(c.Items[0].Preview, "s1") {
		t.Fatalf("preview=%q", c.Items[0].Preview)
	}
}

func TestPickSessionsEmptySelectionAborts(t *testing.T) {
	w := newSessionWorld(t)
	env := Env{Picker: &picker.Fake{Select: nil}, Now: func() time.Time { return w.now }}
	_, err := pickSessions(env, &bytes.Buffer{}, w.f.ProjectDir(w.from), w.from)
	if !errors.Is(err, picker.ErrAborted) {
		t.Fatalf("err=%v", err)
	}
}

func TestBareSessionNoTTYExits2(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, false, "--from-dir", w.from, "--to-dir", w.to, "--session")
	if code != 2 || !strings.Contains(errs, "--session needs a session id") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

func TestBareSessionWithJSONExits2(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "--from-dir", w.from, "--to-dir", w.to, "--session", "--json")
	if code != 2 || len(fake.Calls) != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

func TestBareSessionEmptySelectionAbortsNothingChanged(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{}
	code, out, errs := w.runWith(fake, true, "--from-dir", w.from, "--to-dir", w.to, "--session", "--apply", "--yes")
	if code != 0 || out != "" || !strings.Contains(errs, "Aborted.") {
		t.Fatalf("code=%d out=%q err=%s", code, out, errs)
	}
	if exists(w.f.Layout.BackupsDir()) || !exists(w.f.ProjectDir(w.from)) {
		t.Fatal("changed")
	}
}

func TestMoveFlowOrderFromSessionsTo(t *testing.T) {
	w, other := newPickWorld(t)
	sp := &scripted{selects: [][]int{{0}, {0, 2}, {0}}}
	var out, errb bytes.Buffer
	env := Env{Home: w.f.Root, IsTTY: func() bool { return true }, StderrTTY: func() bool { return true },
		Picker: sp, CheckProc: func() error { return nil }, Proc: w.proc, Now: func() time.Time { return w.now }}
	code := Run([]string{"--session", "--json"}, strings.NewReader(""), &out, &errb, env)
	if code != 2 || len(sp.calls) != 0 {
		t.Fatalf("json code=%d calls=%d", code, len(sp.calls))
	}
	// The order is FROM -> sessions -> TO whatever the order of the flags.
	for _, args := range [][]string{{"--session"}, {"--to-dir", "--session", "--from-dir="}, {"--to-dir=", "--from-dir", "--session="}} {
		out.Reset()
		errb.Reset()
		sp.calls = nil
		code = Run(args, strings.NewReader(""), &out, &errb, env)
		if code != 0 || len(sp.calls) != 3 {
			t.Fatalf("%v: code=%d calls=%d err=%s", args, code, len(sp.calls), errb.String())
		}
		if !strings.Contains(errb.String(), "SESSIONS: s1,s3\n") || strings.Contains(out.String(), "SESSIONS:") {
			t.Fatalf("SESSIONS echo missing or on stdout: err=%s", errb.String())
		}
		wantMulti := []bool{false, true, false}
		wantPrompt := []string{"FROM> ", "sessions> ", "TO> "}
		for i, c := range sp.calls {
			if c.Opts.Multi != wantMulti[i] || c.Opts.Prompt != wantPrompt[i] {
				t.Fatalf("%v call %d: %+v", args, i, c.Opts)
			}
		}
		for _, it := range sp.calls[2].Items {
			if strings.Contains(it.Display, w.from) {
				t.Fatalf("TO offers FROM: %s", it.Display)
			}
		}
		if !strings.Contains(out.String(), "move 2 session(s) from "+w.from+" to "+other) ||
			!strings.Contains(out.String(), "s1") || !strings.Contains(out.String(), "s3") || strings.Contains(out.String(), "s2") {
			t.Fatalf("out=%s", out.String())
		}
	}
}

func TestPickSessionsNoSessionsMessage(t *testing.T) {
	w := newWorld(t)
	env := Env{Picker: &picker.Fake{Select: []int{0}}, Now: func() time.Time { return w.now }}
	files, _ := filepath.Glob(filepath.Join(w.f.ProjectDir(w.from), "*.jsonl"))
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
	_, err := pickSessions(env, &bytes.Buffer{}, w.f.ProjectDir(w.from), w.from)
	if err == nil || !strings.Contains(err.Error(), "no sessions found in "+w.from) {
		t.Fatalf("err=%v", err)
	}
}

// twoBackups applies, restores and applies again so two backups exist. The
// newest (second) one is still applied.
func twoBackups(t *testing.T, w *world) (oldID, newID string) {
	t.Helper()
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	if code, _, e := w.run("restore"); code != 0 {
		t.Fatal(e)
	}
	w.now = w.now.Add(time.Minute)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	ms, err := backup.List(w.f.Layout)
	if err != nil || len(ms) != 2 {
		t.Fatalf("backups=%v err=%v", ms, err)
	}
	return ms[1].ID, ms[0].ID
}

func TestRestorePicksBackupWhenInteractive(t *testing.T) {
	w := newWorld(t)
	oldID, newID := twoBackups(t, w)
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "restore")
	if code != 0 || len(fake.Calls) != 1 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	c := fake.Calls[0]
	if c.Opts.Multi || len(c.Items) != 2 || c.Items[0].Value != newID || c.Items[1].Value != oldID {
		t.Fatalf("call=%+v", c)
	}
	d := c.Items[0].Display
	for _, s := range []string{newID, "dir", w.from + " -> " + w.to, "applied"} {
		if !strings.Contains(d, s) {
			t.Fatalf("display %q lacks %q", d, s)
		}
	}
	if !strings.Contains(c.Items[0].Preview, newID) || !strings.Contains(c.Items[0].Preview, "entries") {
		t.Fatalf("preview=%q", c.Items[0].Preview)
	}
	if !strings.Contains(errs, "BACKUP: "+newID) || strings.Contains(out, "BACKUP:") {
		t.Fatalf("out=%s err=%s", out, errs)
	}
	if !exists(w.from) || exists(w.to) {
		t.Fatal("not restored")
	}
}

// independentBackups applies two unrelated moves (from -> to, then
// other -> other2), so restoring the older and the newer backup leave
// different trees.
func independentBackups(t *testing.T, w *world, other string) (oldID, newID, other2 string) {
	t.Helper()
	other2 = filepath.Join(w.base, "work", "other2")
	if err := os.Remove(w.to); err != nil { // the session world pre-creates TO
		t.Fatal(err)
	}
	if code, o, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(o, e)
	}
	w.now = w.now.Add(time.Minute)
	if code, o, e := w.run("--from-dir", other, "--to-dir", other2, "--apply", "--yes"); code != 0 {
		t.Fatal(o, e)
	}
	ms, err := backup.List(w.f.Layout)
	if err != nil || len(ms) != 2 {
		t.Fatalf("backups=%v err=%v", ms, err)
	}
	return ms[1].ID, ms[0].ID, other2
}

func TestRestorePickedBackupIsTheOneRestored(t *testing.T) {
	cases := []struct {
		name                             string
		sel                              int
		wantOldRestored, wantNewRestored bool
	}{
		{"older", 1, true, false},
		{"newer", 0, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w, other := newPickWorld(t)
			oldID, newID, other2 := independentBackups(t, w, other)
			fake := &picker.Fake{Select: []int{tc.sel}}
			code, _, errs := w.runWith(fake, true, "restore")
			want := newID
			if tc.wantOldRestored {
				want = oldID
			}
			if code != 0 || !strings.Contains(errs, "BACKUP: "+want) {
				t.Fatalf("code=%d err=%s", code, errs)
			}
			// older backup undoes from -> to; newer undoes other -> other2.
			if exists(w.from) != tc.wantOldRestored || exists(w.to) == tc.wantOldRestored {
				t.Fatalf("old apply: from=%v to=%v", exists(w.from), exists(w.to))
			}
			if exists(other) != tc.wantNewRestored || exists(other2) == tc.wantNewRestored {
				t.Fatalf("new apply: other=%v other2=%v", exists(other), exists(other2))
			}
		})
	}
}

func TestRestoreNoIDNonInteractiveStillLatest(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, false, "restore")
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) || exists(w.to) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestoreWithJSONNeverCallsPicker(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "restore", "--json")
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestoreWithIDNeverCallsPicker(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "restore", "--backup", "20261130T180000Z")
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestorePickerCancelRestoresNothing(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Err: picker.ErrAborted}
	code, out, errs := w.runWith(fake, true, "restore")
	if code != 0 || out != "" || !strings.Contains(errs, "Aborted.") || len(fake.Calls) != 1 {
		t.Fatalf("code=%d out=%q err=%s", code, out, errs)
	}
	if exists(w.from) || !exists(w.to) {
		t.Fatal("tree changed")
	}
	if code, bo, _ := w.run("backups", "--json"); code != 0 || !strings.Contains(bo, "20261130T180000Z") {
		t.Fatalf("backup gone: %s", bo)
	}
}

func TestRestoreNoBackupsStillErrors(t *testing.T) {
	w := newWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "restore")
	if code != 1 || !strings.Contains(errs, "no backups") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestBareSessionFlowAbortAtToChangesNothing(t *testing.T) {
	w, _ := newPickWorld(t)
	sp := &scripted3{selects: [][]int{{0}, {0, 2}}}
	code, out, errs := w.runWithPicker(sp, true, "--session", "--apply", "--yes")
	if code != 0 || out != "" || !strings.Contains(errs, "Aborted.") || sp.n != 3 {
		t.Fatalf("code=%d n=%d out=%q err=%s", code, sp.n, out, errs)
	}
	if exists(w.f.Layout.BackupsDir()) || !exists(w.f.ProjectDir(w.from)) || !exists(w.from) {
		t.Fatal("changed")
	}
}

func TestBareSessionFlowAbortAtFromChangesNothing(t *testing.T) {
	w, _ := newPickWorld(t)
	sp := &scripted3{}
	code, out, errs := w.runWithPicker(sp, true, "--session", "--apply", "--yes")
	if code != 0 || out != "" || !strings.Contains(errs, "Aborted.") || sp.n != 1 {
		t.Fatalf("code=%d n=%d out=%q err=%s", code, sp.n, out, errs)
	}
	if exists(w.f.Layout.BackupsDir()) || !exists(w.f.ProjectDir(w.from)) || !exists(w.from) {
		t.Fatal("changed")
	}
}

func TestBareSessionMixedTTYExits2(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}}
	var out, errb bytes.Buffer
	env := Env{Home: w.f.Root, IsTTY: func() bool { return true }, StderrTTY: func() bool { return false },
		Picker: fake, CheckProc: func() error { return nil }, Proc: w.proc, Now: func() time.Time { return w.now }}
	code := Run([]string{"--from-dir", w.from, "--to-dir", w.to, "--session"}, strings.NewReader(""), &out, &errb, env)
	if code != 2 || !strings.Contains(errb.String(), "--session needs a session id") || len(fake.Calls) != 0 {
		t.Fatalf("code=%d err=%s", code, errb.String())
	}
}

func TestPickSessionsOutOfRangeIndexErrors(t *testing.T) {
	w := newSessionWorld(t)
	for _, bad := range [][]int{{3}, {-1}} {
		env := Env{Picker: &picker.Fake{Select: bad}, Now: func() time.Time { return w.now }}
		_, err := pickSessions(env, &bytes.Buffer{}, w.f.ProjectDir(w.from), w.from)
		if err == nil || errors.Is(err, picker.ErrAborted) {
			t.Fatalf("%v: err=%v", bad, err)
		}
	}
	// Through the CLI it is an error exit 1, not a panic.
	sp := &scripted3{selects: [][]int{{0}, {7}}}
	w2, _ := newPickWorld(t)
	code, _, errs := w2.runWithPicker(sp, true, "--session")
	if code != 1 || !strings.Contains(errs, "invalid selection") {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

// scripted3 returns selects[i] on call i and aborts past the end.
type scripted3 struct {
	selects [][]int
	n       int
}

func (s *scripted3) Pick(items []picker.Item, _ picker.Options) ([]int, error) {
	i := s.n
	s.n++
	if i >= len(s.selects) {
		return nil, picker.ErrAborted
	}
	return s.selects[i], nil
}

func (w *world) runWithPicker(p picker.Picker, tty bool, args ...string) (int, string, string) {
	var out, errb bytes.Buffer
	env := Env{Home: w.f.Root, IsTTY: func() bool { return tty }, StderrTTY: func() bool { return tty },
		Picker: p, CheckProc: func() error { return nil }, Proc: w.proc, Now: func() time.Time { return w.now }}
	code := Run(args, strings.NewReader(w.stdin), &out, &errb, env)
	return code, out.String(), errb.String()
}

// addUnknownProject adds a slug dir whose sessions record no cwd, so its path
// cannot be recovered (the `?` project).
func addUnknownProject(t *testing.T, w *world) (slugName string) {
	t.Helper()
	slugName = "-weird-nocwd"
	dir := filepath.Join(w.f.Layout.ProjectsDir(), slugName)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	line := `{"type":"user","message":{"content":"hello weird"}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, "w1.jsonl"), []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	old := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	if err := os.Chtimes(filepath.Join(dir, "w1.jsonl"), old, old); err != nil {
		t.Fatal(err)
	}
	return slugName
}

// projectIndex returns the index of the project with the given slug in the
// order the picker shows (newest first, as ListProjects returns).
func projectIndex(t *testing.T, w *world, slugName string, existingOnly bool) int {
	t.Helper()
	ps, err := claudestate.ListProjects(w.f.Layout)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for _, p := range ps {
		if existingOnly && (!p.PathKnown || !p.Exists) {
			continue
		}
		if p.Slug == slugName {
			return i
		}
		i++
	}
	t.Fatalf("project %s not listed", slugName)
	return -1
}

func TestListSessionsPickedUnknownPathProjectListsItsSessions(t *testing.T) {
	w, _ := newPickWorld(t)
	slugName := addUnknownProject(t, w)
	fake := &picker.Fake{Select: []int{projectIndex(t, w, slugName, false)}}
	code, out, errs := w.runWith(fake, true, "list-sessions")
	if code != 0 || !strings.Contains(out, "w1") || strings.Contains(errs, "no Claude project") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	var shown bool
	for _, it := range fake.Calls[0].Items {
		if strings.Contains(it.Display, slugName) && strings.HasSuffix(it.Display, "?") {
			shown = true
		}
	}
	if !shown {
		t.Fatalf("? marker not shown: %+v", fake.Calls[0].Items)
	}
}

func TestListSessionsPickedMissingProjectListsItsSessions(t *testing.T) {
	w, other := newPickWorld(t)
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	fake := &picker.Fake{Select: []int{projectIndex(t, w, filepath.Base(w.f.ProjectDir(other)), false)}}
	code, out, errs := w.runWith(fake, true, "list-sessions")
	if code != 0 || !strings.Contains(out, "o1") {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
}

func TestMoveFromPickedUnknownPathProjectIsRefused(t *testing.T) {
	w, _ := newPickWorld(t)
	slugName := addUnknownProject(t, w)
	fake := &picker.Fake{Select: []int{projectIndex(t, w, slugName, false)}}
	code, out, errs := w.runWith(fake, true)
	want := "claude-mv: path unknown for project " + slugName + "; pass --from-dir explicitly"
	if code != 1 || !strings.Contains(errs, want) || out != "" || len(fake.Calls) != 1 {
		t.Fatalf("code=%d calls=%d out=%q err=%s", code, len(fake.Calls), out, errs)
	}
	if exists(w.f.Layout.BackupsDir()) {
		t.Fatal("changed")
	}
}

func TestMoveToPickerNeverOffersUnknownOrMissingProjects(t *testing.T) {
	w, other := newPickWorld(t)
	slugName := addUnknownProject(t, w)
	gone := filepath.Join(w.base, "work", "gone")
	w.f.AddProject(gone, "g1") // never created on disk: missing
	sp := &scripted3{selects: [][]int{{projectIndex(t, w, filepath.Base(w.f.ProjectDir(w.from)), false)}, {0}}}
	var calls [][]picker.Item
	rec := pickerFunc(func(items []picker.Item, o picker.Options) ([]int, error) {
		calls = append(calls, items)
		return sp.Pick(items, o)
	})
	code, _, errs := w.runWithPicker(rec, true, "--session", "s1")
	if code != 0 || len(calls) != 2 {
		t.Fatalf("code=%d calls=%d err=%s", code, len(calls), errs)
	}
	for _, it := range calls[1] {
		if strings.Contains(it.Display, "missing") || strings.Contains(it.Display, "?") || strings.Contains(it.Display, slugName) || strings.Contains(it.Display, gone) {
			t.Fatalf("TO picker offers a dead end: %q", it.Display)
		}
	}
	if len(calls[1]) != 1 || !strings.Contains(calls[1][0].Display, other) {
		t.Fatalf("TO items = %+v", calls[1])
	}
	// FROM picker still shows the markers.
	var sawQ, sawMissing bool
	for _, it := range calls[0] {
		sawQ = sawQ || strings.HasSuffix(it.Display, "?")
		sawMissing = sawMissing || strings.HasSuffix(it.Display, "missing")
	}
	if !sawQ || !sawMissing {
		t.Fatalf("FROM markers hidden: %+v", calls[0])
	}
}

type pickerFunc func([]picker.Item, picker.Options) ([]int, error)

func (f pickerFunc) Pick(items []picker.Item, o picker.Options) ([]int, error) { return f(items, o) }

func TestMoveFromPickedMissingProjectPlansWithNoMv(t *testing.T) {
	w, other := newPickWorld(t)
	if err := os.RemoveAll(other); err != nil {
		t.Fatal(err)
	}
	w.stdin = filepath.Join(w.base, "work", "newhome") + "\n"
	fake := &picker.Fake{Select: []int{projectIndex(t, w, filepath.Base(w.f.ProjectDir(other)), false)}}
	code, out, errs := w.runWith(fake, true, "--no-mv")
	if code != 0 || !strings.Contains(out, "Plan: move Claude state from "+other) {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
}

func TestMoveToPickerExcludesNormalizedRelativeFrom(t *testing.T) {
	w, other := newPickWorld(t)
	t.Chdir(filepath.Dir(w.from))
	sp := &scripted3{selects: [][]int{{0}}}
	var items []picker.Item
	rec := pickerFunc(func(it []picker.Item, o picker.Options) ([]int, error) {
		items = it
		return sp.Pick(it, o)
	})
	code, _, errs := w.runWithPicker(rec, true, "--from-dir", "./"+filepath.Base(w.from), "--session", "s1")
	if code != 0 || len(items) != 1 || !strings.Contains(items[0].Display, other) {
		t.Fatalf("code=%d err=%s items=%+v", code, errs, items)
	}
}

// prompts records the picker prompts in call order.
func prompts(calls []picker.FakeCall) []string {
	var ps []string
	for _, c := range calls {
		ps = append(ps, c.Opts.Prompt)
	}
	return ps
}

func TestMoveMissingFromDirNonInteractiveExits2NamesFlag(t *testing.T) {
	w, _ := newPickWorld(t)
	for _, args := range [][]string{
		{"--to-dir", w.to},
		{"--from-dir", "--to-dir", w.to},
		{"--to-dir", w.to, "--from-dir="},
		{"--to-dir", w.to, "--session", "s1"},
		{"--to-dir", w.to, "--apply", "--yes"},
	} {
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, false, args...)
		want := "claude-mv: --from-dir is required (or, at a terminal without --json, choose it)\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || !strings.Contains(errs, "Usage:") || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", args, code, len(fake.Calls), out, errs)
		}
	}
	if exists(w.f.Layout.BackupsDir()) {
		t.Fatal("changed")
	}
}

func TestMoveMissingToDirNonInteractiveExits2NamesFlag(t *testing.T) {
	w, _ := newPickWorld(t)
	for _, args := range [][]string{
		{"--from-dir", w.from},
		{"--from-dir", w.from, "--to-dir"},
		{"--to-dir=", "--from-dir", w.from},
		{"--from-dir", w.from, "--session", "s1"},
		{"--from-dir", w.from, "--grep", "prompt"},
	} {
		fake := &picker.Fake{Select: []int{0}}
		w.stdin = w.to + "\n" // never read: no prompt without a terminal
		code, out, errs := w.runWith(fake, false, args...)
		want := "claude-mv: --to-dir is required (or, at a terminal without --json, choose it)\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || !strings.Contains(errs, "Usage:") || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", args, code, len(fake.Calls), out, errs)
		}
	}
}

func TestMoveJSONNeverCallsPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	w.stdin = w.to + "\n"
	for _, tc := range []struct {
		args []string
		flag string
	}{
		{[]string{"--json"}, "--from-dir"},
		{[]string{"--from-dir", "--to-dir", w.to, "--json"}, "--from-dir"},
		{[]string{"--json", "--from-dir", w.from}, "--to-dir"},
		{[]string{"--from-dir", w.from, "--to-dir", "--json"}, "--to-dir"},
		{[]string{"--from-dir", w.from, "--session", "s1", "--json"}, "--to-dir"},
		{[]string{"--from-dir", w.from, "--to-dir", w.to, "--session", "--json"}, "--session"},
		{[]string{"--from-dir", w.from, "--to-dir", w.to, "--session", "s1", "--session", "--json"}, "--session"},
	} {
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, tc.args...)
		if code != 2 || out != "" || !strings.HasPrefix(errs, "claude-mv: "+tc.flag+" ") || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", tc.args, code, len(fake.Calls), out, errs)
		}
	}
}

func TestMoveBareFromDirOpensProjectPicker(t *testing.T) {
	for _, bare := range []string{"--from-dir", "--from-dir="} {
		w, _ := newPickWorld(t)
		to := filepath.Join(w.base, "work", "fresh")
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, bare, "--to-dir", to)
		if code != 0 || len(fake.Calls) != 1 || fake.Calls[0].Opts.Prompt != "FROM> " || fake.Calls[0].Opts.Multi {
			t.Fatalf("%s: code=%d calls=%d err=%s", bare, code, len(fake.Calls), errs)
		}
		if !strings.Contains(errs, "FROM: "+w.from) || !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
			t.Fatalf("%s: out=%s err=%s", bare, out, errs)
		}
	}
}

func TestMoveMissingFromDirOpensProjectPicker(t *testing.T) {
	w, _ := newPickWorld(t)
	to := filepath.Join(w.base, "work", "fresh")
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "--to-dir", to)
	if code != 0 || len(fake.Calls) != 1 || fake.Calls[0].Opts.Prompt != "FROM> " {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	if !strings.Contains(errs, "FROM: "+w.from) || !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
		t.Fatalf("out=%s err=%s", out, errs)
	}
}

func TestMoveMissingToDirDirModePrompts(t *testing.T) {
	for _, args := range [][]string{{}, {"--to-dir"}, {"--to-dir="}} {
		w, _ := newPickWorld(t)
		to := filepath.Join(w.base, "work", "fresh")
		w.stdin = to + "\n"
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, append([]string{"--from-dir", w.from}, args...)...)
		if code != 0 || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d err=%s", args, code, len(fake.Calls), errs)
		}
		if !strings.Contains(errs, "Move "+w.from+" to: ") || !strings.Contains(errs, "TO: "+to) ||
			!strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
			t.Fatalf("%v: out=%s err=%s", args, out, errs)
		}
	}
}

func TestMoveMissingToDirSessionModeOpensProjectPicker(t *testing.T) {
	for _, args := range [][]string{{}, {"--to-dir"}} {
		w, other := newPickWorld(t)
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, append([]string{"--from-dir", w.from, "--session", "s1"}, args...)...)
		if code != 0 || len(fake.Calls) != 1 || fake.Calls[0].Opts.Prompt != "TO> " || fake.Calls[0].Opts.Multi {
			t.Fatalf("%v: code=%d calls=%d err=%s", args, code, len(fake.Calls), errs)
		}
		for _, it := range fake.Calls[0].Items {
			if strings.Contains(it.Display, w.from) {
				t.Fatalf("TO picker offers FROM: %s", it.Display)
			}
		}
		if !strings.Contains(errs, "TO: "+other) || !strings.Contains(out, "move 1 session(s) from "+w.from+" to "+other) {
			t.Fatalf("%v: out=%s err=%s", args, out, errs)
		}
	}
}

func TestMoveMissingSessionNeverOpensSessionPicker(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want []string
	}{
		{nil, []string{"FROM> "}},
		{[]string{"--from-dir"}, []string{"FROM> "}},
		{[]string{"--from-dir", "--to-dir"}, []string{"FROM> "}},
		{[]string{"--to-dir"}, []string{"FROM> "}},
		{[]string{"--no-mv"}, []string{"FROM> "}},
	} {
		w, _ := newPickWorld(t)
		to := filepath.Join(w.base, "work", "fresh")
		w.stdin = to + "\n"
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, tc.args...)
		if code != 0 || strings.Join(prompts(fake.Calls), "|") != strings.Join(tc.want, "|") {
			t.Fatalf("%v: code=%d prompts=%q err=%s", tc.args, code, prompts(fake.Calls), errs)
		}
		for _, c := range fake.Calls {
			if c.Opts.Multi {
				t.Fatalf("%v: session picker opened", tc.args)
			}
		}
		if strings.Contains(errs, "SESSIONS:") || !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
			t.Fatalf("%v: out=%s err=%s", tc.args, out, errs)
		}
	}
}

func TestMoveBareSessionOpensMultiSelect(t *testing.T) {
	for _, bare := range []string{"--session", "--session="} {
		w, _ := newPickWorld(t)
		fake := &picker.Fake{Select: []int{0, 2}}
		code, out, errs := w.runWith(fake, true, "--from-dir", w.from, "--to-dir", w.to, bare)
		if code != 0 || len(fake.Calls) != 1 {
			t.Fatalf("%s: code=%d calls=%d err=%s", bare, code, len(fake.Calls), errs)
		}
		c := fake.Calls[0]
		if !c.Opts.Multi || c.Opts.Prompt != "sessions> " || len(c.Items) != 3 {
			t.Fatalf("%s: call=%+v", bare, c.Opts)
		}
		if !strings.Contains(errs, "SESSIONS: s1,s3\n") || !strings.Contains(out, "move 2 session(s) from "+w.from+" to "+w.to) ||
			!strings.Contains(out, "session s1") || !strings.Contains(out, "session s3") || strings.Contains(out, "session s2") {
			t.Fatalf("%s: out=%s err=%s", bare, out, errs)
		}
	}
}

func TestMoveSessionExplicitIDsAndBareUnion(t *testing.T) {
	w, _ := newPickWorld(t)
	fake := &picker.Fake{Select: []int{0}} // s1
	code, out, errs := w.runWith(fake, true, "--session", "s2", "--from-dir", w.from, "--to-dir", w.to, "--session")
	if code != 0 || len(fake.Calls) != 1 || !fake.Calls[0].Opts.Multi {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
	if !strings.Contains(out, "move 2 session(s)") || !strings.Contains(out, "session s1") || !strings.Contains(out, "session s2") || strings.Contains(out, "session s3") {
		t.Fatalf("out=%s", out)
	}
	// Explicit ids alone never open the session picker.
	fake = &picker.Fake{Select: []int{0}}
	code, out, errs = w.runWith(fake, true, "--from-dir", w.from, "--to-dir", w.to, "--session", "s2", "--session=s3")
	if code != 0 || len(fake.Calls) != 0 || !strings.Contains(out, "move 2 session(s)") || strings.Contains(out, "session s1") {
		t.Fatalf("code=%d calls=%d out=%s err=%s", code, len(fake.Calls), out, errs)
	}
}

func TestMoveCancelAtEachStepChangesNothing(t *testing.T) {
	all := [][]int{{0}, {0, 2}, {0}}
	for _, tc := range []struct {
		name    string
		dirMode bool // FROM given, TO typed at the prompt
		calls   int  // picker calls; the last one cancels
	}{
		{"FROM", false, 1},
		{"sessions", false, 2},
		{"TO", false, 3},
		{"TO prompt (directory mode)", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, _ := newPickWorld(t)
			args := []string{"--from-dir", "--session", "--to-dir", "--apply", "--yes"}
			if tc.dirMode {
				args = []string{"--from-dir", w.from, "--apply", "--yes"}
			}
			w.stdin = "" // EOF at the TO prompt is a cancel
			sp := &scripted3{selects: all[:max(tc.calls-1, 0)]}
			code, out, errs := w.runWithPicker(sp, true, args...)
			if code != 0 || out != "" || !strings.HasSuffix(errs, "Aborted.\n") || sp.n != tc.calls {
				t.Fatalf("code=%d n=%d out=%q err=%s", code, sp.n, out, errs)
			}
			if exists(w.f.Layout.BackupsDir()) || !exists(w.from) || exists(filepath.Join(w.base, "work", "fresh")) {
				t.Fatal("changed")
			}
			for _, id := range []string{"s1", "s2", "s3"} {
				if !exists(filepath.Join(w.f.ProjectDir(w.from), id+".jsonl")) {
					t.Fatalf("%s moved", id)
				}
			}
		})
	}
}

func TestMovePickFlagRemovedHint(t *testing.T) {
	w, _ := newPickWorld(t)
	for _, args := range [][]string{
		{"--pick"},
		{"--from-dir", w.from, "--to-dir", w.to, "--pick"},
		{"--pick", "--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"},
	} {
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, args...)
		want := "claude-mv: --pick was removed\nuse --session without a value\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || !strings.Contains(errs, "Usage:") || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", args, code, len(fake.Calls), out, errs)
		}
	}
	if exists(w.f.Layout.BackupsDir()) {
		t.Fatal("changed")
	}
}

func TestMoveGrepSelectsSessionMode(t *testing.T) {
	w, other := newPickWorld(t)
	// --grep alone selects session mode: a missing --to-dir opens the
	// existing-project picker, not the text prompt, and no session picker.
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "--from-dir", w.from, "--grep", "PROMPT S3")
	if code != 0 || strings.Join(prompts(fake.Calls), "|") != "TO> " || strings.Contains(errs, "Move ") {
		t.Fatalf("code=%d prompts=%q err=%s", code, prompts(fake.Calls), errs)
	}
	if !strings.Contains(out, "move 1 session(s) from "+w.from+" to "+other) || !strings.Contains(out, "session s3") {
		t.Fatalf("out=%s", out)
	}
	code, out, errs = w.run("--from-dir", w.from, "--to-dir", w.to, "--grep", "PROMPT S3", "--json")
	var p map[string]any
	if code != 0 || json.Unmarshal([]byte(out), &p) != nil || p["mode"] != "sessions" || fmt.Sprint(p["session_ids"]) != "[s3]" {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	if code, _, errs := w.run("--from-dir", w.from, "--to-dir", w.to, "--grep"); code != 2 || !strings.Contains(errs, "--grep needs a value") {
		t.Fatalf("bare --grep: code=%d err=%s", code, errs)
	}
}
