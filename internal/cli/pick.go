package cli

import (
	"bufio"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"claude-mv/internal/claudestate"
)

// parseSelection parses "1,3,5-7" or "all" into sorted, unique 1-based
// indexes within 1..n.
func parseSelection(s string, n int) ([]int, error) {
	s = strings.TrimSpace(s)
	if strings.EqualFold(s, "all") {
		out := make([]int, n)
		for i := range out {
			out[i] = i + 1
		}
		return out, nil
	}
	seen := map[int]bool{}
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(strings.TrimSpace(lo))
		if err != nil {
			return nil, fmt.Errorf("invalid selection %q", part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(strings.TrimSpace(hi)); err != nil || b < a {
				return nil, fmt.Errorf("invalid range %q", part)
			}
		}
		if a < 1 || b > n {
			return nil, fmt.Errorf("%q is outside 1-%d", part, n)
		}
		for i := a; i <= b; i++ {
			seen[i] = true
		}
	}
	out := make([]int, 0, len(seen))
	for i := range seen {
		out = append(out, i)
	}
	sort.Ints(out)
	return out, nil
}

// pickSessions shows a numbered list on stderr and reads a selection from in.
// ok is false when the user aborted (empty input).
func pickSessions(in *bufio.Reader, stderr io.Writer, sessions []claudestate.SessionInfo) (ids []string, ok bool, err error) {
	if len(sessions) == 0 {
		return nil, false, fmt.Errorf("no sessions to pick from")
	}
	for i, s := range sessions {
		fmt.Fprintf(stderr, "%3d  %-8s  %8s  %s  %s\n", i+1, shortID(s.ID), humanSize(s.Size),
			s.ModTime.Local().Format(time.DateTime), truncate(s.FirstPrompt, 60))
	}
	for {
		fmt.Fprint(stderr, "Sessions to move (e.g. 1,3,5-7, all, empty to abort): ")
		line, rerr := in.ReadString('\n')
		line = strings.TrimSpace(line)
		if line == "" {
			return nil, false, nil
		}
		idx, perr := parseSelection(line, len(sessions))
		if perr == nil {
			for _, i := range idx {
				ids = append(ids, sessions[i-1].ID)
			}
			return ids, true, nil
		}
		fmt.Fprintf(stderr, "%v\n", perr)
		if rerr != nil {
			return nil, false, nil // EOF after a bad selection: abort
		}
	}
}
