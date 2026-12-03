// Package guard detects live Claude sessions from their run records.
package guard

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/slug"
)

// Proc reports a process's start time in UTC (as printed by ps -o lstart= run
// with TZ=UTC), the same clock Claude uses for the recorded procStart.
// ok is false when the pid does not exist or its start time cannot be read.
// Callers treat !ok as "not live", so an unreadable start time fails open
// (the session is not reported live). That is acceptable because the guard is
// best-effort; use CheckAvailable to detect an unusable ps up front.
type Proc interface {
	StartTime(pid int) (string, bool)
}

type sysProc struct{}

// SystemProc returns a Proc backed by `ps -o lstart= -p <pid>` run in the C
// locale with TZ=UTC, so the start time is UTC like the recorded procStart
// regardless of the machine's timezone. Any failure (ps missing, ps error, no such pid, empty output)
// yields ("", false), i.e. "not live"; see Proc for why that is acceptable.
func SystemProc() Proc { return sysProc{} }

// lstartLayout is the C-locale format of ps -o lstart= (space-padded day).
// With TZ=UTC the printed time is UTC.
const lstartLayout = "Mon Jan _2 15:04:05 2006"

// psStart runs ps. found is false when ps ran and reported no such pid
// (non-zero exit); err is non-nil when ps could not be run at all.
func psStart(pid int) (start string, found bool, err error) {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "LC_ALL=C", "LANG=C", "TZ=UTC")
	out, runErr := cmd.Output()
	if runErr != nil {
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return "", false, nil
		}
		return "", false, runErr
	}
	s := norm(string(out))
	return s, s != "", nil
}

func (sysProc) StartTime(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	s, found, err := psStart(pid)
	if err != nil || !found {
		return "", false
	}
	return s, true
}

// CheckAvailable verifies that ps works and prints a C-format start time for
// the current process. The planner calls it so a broken ps is reported
// instead of silently making every session look not live.
func CheckAvailable() error {
	s, found, err := psStart(os.Getpid())
	if err != nil {
		return fmt.Errorf("cannot run ps: %w", err)
	}
	if !found {
		return errors.New("ps did not report the current process")
	}
	if _, err := time.Parse(lstartLayout, s); err != nil {
		return fmt.Errorf("unexpected ps lstart format %q: %w", s, err)
	}
	return nil
}

func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

// isLive reports whether r's pid exists with a start time equal to ProcStart.
// procStart is recorded in UTC and ps is run with TZ=UTC, so both sides are
// UTC and a plain string compare suffices.
// An unreadable start time means not live (fail open; see Proc).
func isLive(r claudestate.RunRecord, p Proc) bool {
	st, ok := p.StartTime(r.PID)
	if !ok {
		return false
	}
	st = norm(st)
	return st != "" && st == norm(r.ProcStart)
}

func filter(recs []claudestate.RunRecord, p Proc, keep func(claudestate.RunRecord) bool) []claudestate.RunRecord {
	var out []claudestate.RunRecord
	for _, r := range recs {
		if keep(r) && isLive(r, p) {
			out = append(out, r)
		}
	}
	return out
}

// Live returns records whose pid exists with a start time equal to ProcStart.
func Live(recs []claudestate.RunRecord, p Proc) []claudestate.RunRecord {
	return filter(recs, p, func(claudestate.RunRecord) bool { return true })
}

// LiveInside returns live records whose Cwd is root or beneath it.
func LiveInside(recs []claudestate.RunRecord, p Proc, root string) []claudestate.RunRecord {
	return filter(recs, p, func(r claudestate.RunRecord) bool { return slug.Within(r.Cwd, root) })
}

// LiveByID returns live records whose SessionID is in ids.
func LiveByID(recs []claudestate.RunRecord, p Proc, ids map[string]bool) []claudestate.RunRecord {
	return filter(recs, p, func(r claudestate.RunRecord) bool { return ids[r.SessionID] })
}
