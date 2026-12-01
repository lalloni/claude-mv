// Package plan computes what a claude-mv run would change, and what blocks
// it, without touching anything on disk.
package plan

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/slug"
)

// Blocker codes.
const (
	CodeLiveSession = "live_session"
	CodeConflict    = "conflict"
	CodeInvalid     = "invalid"
)

// Plan modes.
const (
	ModeDir      = "dir"
	ModeSessions = "sessions"
)

// Request describes a requested move. A non-empty SessionIDs or Grep selects
// session mode; the selectors are combined as a union.
type Request struct {
	From, To   string
	NoMv       bool
	SessionIDs []string
	Grep       string // case-insensitive regexp on a session's first prompt
	Layout     claudestate.Layout
	// CheckProc verifies that live-session detection works; nil means
	// guard.CheckAvailable. A failure blocks the plan as invalid.
	CheckProc func() error
}

// Blocked is one reason the plan cannot be applied.
type Blocked struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
}

// Pair maps one source slug dir to its destination. In session mode there is
// a single pair and Sessions/Bytes count only the chosen sessions.
type Pair struct {
	From      string   `json:"from"`
	To        string   `json:"to"`
	FromSlug  string   `json:"from_slug"`
	ToSlug    string   `json:"to_slug"`
	Sessions  int      `json:"sessions"`
	Bytes     int64    `json:"bytes"`
	Conflicts []string `json:"conflicts"` // absolute destination paths
}

// KeyMove re-keys one ~/.claude.json .projects entry.
type KeyMove struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// Plan is the full, serializable description of a run. From and To are
// normalized (absolute, symlinks resolved).
type Plan struct {
	Mode             string    `json:"mode"`
	From             string    `json:"from"`
	To               string    `json:"to"`
	MoveFolder       bool      `json:"move_folder"`
	Pairs            []Pair    `json:"pairs"`
	SessionIDs       []string  `json:"session_ids"`
	KeyMoves         []KeyMove `json:"key_moves"`
	ClaudeJSONSHA256 string    `json:"claude_json_sha256"`
	Blocked          []Blocked `json:"blocked"`
	// Warnings are advisory notes for the user; they do not block.
	Warnings []string `json:"warnings"`
}

// MarshalJSON emits empty lists as [] rather than null.
func (p Plan) MarshalJSON() ([]byte, error) {
	type raw Plan
	p.Pairs = nonNil(p.Pairs)
	p.SessionIDs = nonNil(p.SessionIDs)
	p.KeyMoves = nonNil(p.KeyMoves)
	p.Blocked = nonNil(p.Blocked)
	p.Warnings = nonNil(p.Warnings)
	return json.Marshal(raw(p))
}

// MarshalJSON emits an empty Conflicts list as [] rather than null.
func (p Pair) MarshalJSON() ([]byte, error) {
	type raw Pair
	p.Conflicts = nonNil(p.Conflicts)
	return json.Marshal(raw(p))
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// ExitCode is 3 if a live session blocks the plan, else 4 for a conflict,
// else 2 for an invalid request, else 0.
func (p *Plan) ExitCode() int {
	var conflict, invalid bool
	for _, b := range p.Blocked {
		switch b.Code {
		case CodeLiveSession:
			return 3
		case CodeConflict:
			conflict = true
		case CodeInvalid:
			invalid = true
		}
	}
	switch {
	case conflict:
		return 4
	case invalid:
		return 2
	}
	return 0
}

func (p *Plan) block(code, format string, args ...any) {
	p.Blocked = append(p.Blocked, Blocked{Code: code, Detail: fmt.Sprintf(format, args...)})
}

// Build computes the plan for req. It never writes anything. Problems with the
// request or the state are reported in Plan.Blocked; the error is non-nil only
// for I/O failures.
func Build(req Request, p guard.Proc) (*Plan, error) {
	pl := &Plan{
		Mode:       ModeDir,
		Pairs:      []Pair{},
		SessionIDs: []string{},
		KeyMoves:   []KeyMove{},
		Blocked:    []Blocked{},
		Warnings:   []string{},
	}
	if len(req.SessionIDs) > 0 || req.Grep != "" {
		pl.Mode = ModeSessions
	}

	check := req.CheckProc
	if check == nil {
		check = guard.CheckAvailable
	}
	if err := check(); err != nil {
		pl.block(CodeInvalid, "live-session detection unavailable: %v", err)
	}

	raw, err := readOptional(req.Layout.ClaudeJSON)
	if err != nil {
		return nil, err
	}
	if raw != nil {
		sum := sha256.Sum256(raw)
		pl.ClaudeJSONSHA256 = hex.EncodeToString(sum[:])
	}

	if !normalizePaths(pl, req) {
		return pl, nil
	}
	if pl.Mode == ModeSessions {
		err = buildSessions(pl, req, p)
	} else {
		pl.MoveFolder = !req.NoMv
		err = buildDir(pl, req, p, raw)
	}
	if err != nil {
		return nil, err
	}
	if pl.Mode == ModeDir && len(pl.Pairs) == 0 && len(pl.KeyMoves) == 0 {
		if pl.MoveFolder {
			pl.Warnings = append(pl.Warnings, fmt.Sprintf("no Claude state found for %s; this only moves the folder", pl.From))
		} else {
			pl.Warnings = append(pl.Warnings, fmt.Sprintf("no Claude state found for %s; nothing to do", pl.From))
		}
	}
	return pl, nil
}

// normalizePaths fills pl.From/To and checks the checks common to both modes.
// It reports false when planning cannot continue.
func normalizePaths(pl *Plan, req Request) bool {
	if req.From == "" || req.To == "" {
		pl.block(CodeInvalid, "FROM and TO are required")
		return false
	}
	var err error
	if pl.From, err = slug.Normalize(req.From); err != nil {
		pl.block(CodeInvalid, "cannot resolve FROM %s: %v", req.From, err)
		return false
	}
	if pl.To, err = slug.Normalize(req.To); err != nil {
		pl.block(CodeInvalid, "cannot resolve TO %s: %v", req.To, err)
		return false
	}
	if pl.To == pl.From || sameFile(pl.From, pl.To) {
		// TO names FROM itself under another spelling (a case-only or
		// Unicode-form rename): keep the typed last component.
		if t, err := slug.NormalizeParent(req.To); err == nil && t != pl.From {
			pl.To = t
		}
	}
	ok := true
	if pl.From == "/" || pl.To == "/" {
		pl.block(CodeInvalid, "refusing to move the filesystem root")
		return false
	}
	if pl.From == pl.To {
		pl.block(CodeInvalid, "FROM and TO are the same path: %s", pl.From)
		return false
	}
	if slug.Slug(pl.From) == slug.Slug(pl.To) {
		pl.block(CodeInvalid, "FROM %s and TO %s map to the same project slug %s", pl.From, pl.To, slug.Slug(pl.From))
		ok = false
	}
	for _, s := range []string{slug.Slug(pl.From), slug.Slug(pl.To)} {
		if err := slug.CheckLength(s); err != nil {
			pl.block(CodeInvalid, "%s: %v", s, err)
			ok = false
		}
	}
	return ok
}

// readOptional returns the file's bytes, or nil if path is empty or absent.
func readOptional(path string) ([]byte, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if b == nil {
		b = []byte{}
	}
	return b, nil
}

// liveBlockers adds one live_session blocker per record.
func liveBlockers(pl *Plan, recs []claudestate.RunRecord) {
	sort.Slice(recs, func(i, j int) bool { return recs[i].PID < recs[j].PID })
	for _, r := range recs {
		pl.block(CodeLiveSession, "session %s (pid %d) is live in %s", r.SessionID, r.PID, r.Cwd)
	}
}

// sameFile reports whether a and b both exist and are the same file, which
// catches case variants on a case-insensitive filesystem.
func sameFile(a, b string) bool {
	ia, err := os.Stat(a)
	if err != nil {
		return false
	}
	ib, err := os.Stat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}

// treeBytes sums the sizes of regular files under root (a file or a dir).
func treeBytes(root string) (int64, error) {
	var total int64
	err := filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return err
			}
			total += info.Size()
		}
		return nil
	})
	return total, err
}
