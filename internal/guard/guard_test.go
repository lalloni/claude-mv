package guard_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
)

type fakeProc map[int]string

func (f fakeProc) StartTime(pid int) (string, bool) {
	s, ok := f[pid]
	return s, ok
}

const t0 = "Fri Nov 27 00:43:33 2026"

func TestLiveRequiresMatchingStartTime(t *testing.T) {
	recs := []claudestate.RunRecord{
		{PID: 1, ProcStart: t0},
		{PID: 2, ProcStart: t0},
		{PID: 3, ProcStart: t0},
	}
	p := fakeProc{1: t0, 2: "Sat Nov 28 01:00:00 2026"}
	got := guard.Live(recs, p)
	if len(got) != 1 || got[0].PID != 1 {
		t.Fatalf("got %+v", got)
	}
}

func TestLiveInsideOnlyMatchesDescendants(t *testing.T) {
	recs := []claudestate.RunRecord{
		{PID: 1, ProcStart: t0, Cwd: "/a/foo"},
		{PID: 2, ProcStart: t0, Cwd: "/a/foo/sub"},
		{PID: 3, ProcStart: t0, Cwd: "/a/foobar"},
	}
	p := fakeProc{1: t0, 2: t0, 3: t0}
	got := guard.LiveInside(recs, p, "/a/foo")
	if len(got) != 2 || got[0].PID != 1 || got[1].PID != 2 {
		t.Fatalf("got %+v", got)
	}
}

func TestLiveByID(t *testing.T) {
	recs := []claudestate.RunRecord{
		{PID: 1, ProcStart: t0, SessionID: "a"},
		{PID: 2, ProcStart: t0, SessionID: "b"},
	}
	p := fakeProc{1: t0, 2: t0}
	got := guard.LiveByID(recs, p, map[string]bool{"b": true})
	if len(got) != 1 || got[0].SessionID != "b" {
		t.Fatalf("got %+v", got)
	}
}

func TestNormalizesWhitespaceInLstart(t *testing.T) {
	recs := []claudestate.RunRecord{{PID: 1, ProcStart: "Fri Nov 7 00:43:33 2026"}}
	p := fakeProc{1: " Fri Nov  7 00:43:33 2026\n"}
	if len(guard.Live(recs, p)) != 1 {
		t.Fatal("expected live")
	}
}

func TestSystemProcCurrentProcess(t *testing.T) {
	s, ok := guard.SystemProc().StartTime(os.Getpid())
	if !ok || s == "" {
		t.Fatalf("got %q %v", s, ok)
	}
	if _, ok := guard.SystemProc().StartTime(2147483000); ok {
		t.Fatal("unused pid should not be found")
	}
}

func TestSystemProcIgnoresLocale(t *testing.T) {
	t.Setenv("LC_ALL", "fr_FR.UTF-8")
	t.Setenv("LANG", "fr_FR.UTF-8")
	s, ok := guard.SystemProc().StartTime(os.Getpid())
	if !ok {
		t.Fatal("not found")
	}
	if _, err := time.Parse("Mon Jan _2 15:04:05 2006", strings.Join(strings.Fields(s), " ")); err != nil {
		t.Fatalf("%q: %v", s, err)
	}
}

func TestCheckAvailable(t *testing.T) {
	if err := guard.CheckAvailable(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckAvailableMissingPS(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if err := guard.CheckAvailable(); err == nil {
		t.Fatal("expected error")
	}
}
