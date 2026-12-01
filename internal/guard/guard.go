// Package guard detects live Claude sessions from their run records.
package guard

import (
	"os/exec"
	"strconv"
	"strings"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/slug"
)

// Proc reports a process's start time (as printed by ps -o lstart=).
type Proc interface {
	StartTime(pid int) (string, bool)
}

type sysProc struct{}

// SystemProc returns a Proc backed by `ps -o lstart= -p <pid>`.
func SystemProc() Proc { return sysProc{} }

func (sysProc) StartTime(pid int) (string, bool) {
	if pid <= 0 {
		return "", false
	}
	out, err := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return "", false
	}
	s := norm(string(out))
	return s, s != ""
}

func norm(s string) string { return strings.Join(strings.Fields(s), " ") }

func isLive(r claudestate.RunRecord, p Proc) bool {
	st, ok := p.StartTime(r.PID)
	return ok && norm(st) != "" && norm(st) == norm(r.ProcStart)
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
