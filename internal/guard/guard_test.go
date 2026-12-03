package guard_test

import (
	"os"
	"os/exec"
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

const lstartLayout = "Mon Jan _2 15:04:05 2006"

// startSleeper starts a real child process and returns its pid with a
// Go-clock bracket [before, after] around the start.
func startSleeper(t *testing.T) (pid int, before, after time.Time) {
	t.Helper()
	if _, err := exec.LookPath("ps"); err != nil {
		t.Skip("ps is not available")
	}
	before = time.Now().UTC()
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	after = time.Now().UTC()
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	return cmd.Process.Pid, before, after
}

func assertWithinBracket(t *testing.T, s string, before, after time.Time) {
	t.Helper()
	got, err := time.Parse(lstartLayout, strings.Join(strings.Fields(s), " "))
	if err != nil {
		t.Fatalf("%q: %v", s, err)
	}
	if got.Before(before.Add(-2*time.Second)) || got.After(after.Add(2*time.Second)) {
		t.Fatalf("start %q (as UTC %v) outside [%v, %v]: not UTC", s, got, before, after)
	}
}

func TestSystemProcReportsUTCRegardlessOfLocalTimezone(t *testing.T) {
	pid, before, after := startSleeper(t)
	for _, tz := range []string{"UTC", "America/Phoenix", "Asia/Kolkata", "Pacific/Auckland"} {
		t.Run(tz, func(t *testing.T) {
			t.Setenv("TZ", tz)
			s, ok := guard.SystemProc().StartTime(pid)
			if !ok {
				t.Fatal("not found")
			}
			assertWithinBracket(t, s, before, after)
		})
	}
}

func TestLiveDetectsRealProcessWithUTCRecord(t *testing.T) {
	pid, before, after := startSleeper(t)

	// Record as Claude writes it: UTC. Ground truth comes from SystemProc only
	// after the independent Go-clock bracket check passes.
	t.Setenv("TZ", "UTC")
	s, ok := guard.SystemProc().StartTime(pid)
	if !ok {
		t.Fatal("not found")
	}
	assertWithinBracket(t, s, before, after)
	start, err := time.Parse(lstartLayout, s)
	if err != nil {
		t.Fatal(err)
	}
	rec := claudestate.RunRecord{PID: pid, ProcStart: start.UTC().Format(lstartLayout), SessionID: "sid", Cwd: "/a/b"}
	wrong := rec
	wrong.ProcStart = start.Add(time.Hour).UTC().Format(lstartLayout)

	t.Setenv("TZ", "America/Phoenix")
	got := guard.Live([]claudestate.RunRecord{rec}, guard.SystemProc())
	if len(got) != 1 || got[0].PID != pid {
		t.Fatalf("real process with UTC record not live under non-UTC TZ: %+v", got)
	}
	if got := guard.Live([]claudestate.RunRecord{wrong}, guard.SystemProc()); len(got) != 0 {
		t.Fatalf("record with shifted start must not be live: %+v", got)
	}
}
