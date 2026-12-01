// Package apply executes a plan: it backs up everything it will touch, copies
// session stores, rewrites state files, renames the folder last, verifies the
// result and, on any failure, rolls back from the backup.
//
// Steps run in this fixed order, each reported to Faults.After when it
// completes: backup, copy_slugs, rewrite_history, rewrite_run_records,
// rewrite_claude_json, rename_folder, verify, remove_sources. A step that has
// nothing to do in a mode (rewrite_claude_json and rename_folder in session
// mode, remove_sources in directory mode) completes as a no-op.
//
// The backup's applied baseline (backup.RecordApplied) is recorded before the
// first change and again after every changing step, so after a hard crash a
// plain `restore` (without force) returns to the original state.
//
// Rollback inside Apply undoes history.jsonl and ~/.claude.json logically
// (see rollback), because other Claude windows write them while apply runs.
// A user-run restore after a killed apply cannot do that: it puts both back
// byte-for-byte, dropping whatever was written to them since the backup.
package apply

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/jsonedit"
	"claude-mv/internal/plan"
	"claude-mv/internal/slug"
)

// ErrClaudeJSONChanged reports that ~/.claude.json differs from the version
// the plan was computed from (directory mode only).
var ErrClaudeJSONChanged = errors.New(".claude.json changed since the plan was made; re-run to plan again")

// Step names, in execution order.
const (
	StepBackup            = "backup"
	StepCopySlugs         = "copy_slugs"
	StepRewriteHistory    = "rewrite_history"
	StepRewriteRunRecords = "rewrite_run_records"
	StepRewriteClaudeJSON = "rewrite_claude_json"
	StepRenameFolder      = "rename_folder"
	StepVerify            = "verify"
	StepRemoveSources     = "remove_sources"
)

// Faults is a test hook. After is called when each step completes; a non-nil
// error simulates a failure at that point. Normally the applier then rolls
// back; with Crash set it returns at once without rolling back, as if the
// process had been killed, leaving recovery to backup.Restore.
type Faults struct {
	After func(step string) error
	Crash bool
}

// Result summarizes a completed apply.
type Result struct {
	BackupID            string `json:"backup_id"`
	SlugDirs            int    `json:"slug_dirs"`             // destination project dirs written
	SessionFilesWritten int    `json:"session_files_written"` // .jsonl files written into them
	CwdRewrites         int    `json:"cwd_rewrites"`          // .jsonl lines whose cwd changed
	HistoryRewrites     int    `json:"history_rewrites"`      // history.jsonl lines whose project changed
	RunRecordRewrites   int    `json:"run_record_rewrites"`   // sessions/*.json files whose cwd changed
	KeyMoves            int    `json:"key_moves"`             // .claude.json projects keys re-keyed
	FolderMoved         bool   `json:"folder_moved"`
	ResumeHint          string `json:"resume_hint"`
}

// written is a file the applier wrote, re-checked by the verify step.
type written struct {
	path  string
	jsonl bool
	stats lineStats // for .jsonl: the source's line statistics
}

// lineStats counts lines and lines that are not valid JSON.
type lineStats struct{ lines, invalid int }

func (s *lineStats) add(line []byte) {
	s.lines++
	if !json.Valid(bytes.TrimSpace(line)) {
		s.invalid++
	}
}

type applier struct {
	p   *plan.Plan
	l   claudestate.Layout
	f   Faults
	id  string
	b   *backup.Backup
	res *Result

	rewrite func(string) (string, bool) // FROM -> TO path rewrite
	chosen  map[string]bool             // session mode: chosen ids

	// filled by prepare
	existing, willCreate, volatile []string
	move                           *backup.FolderMove
	caseOnlyFolder                 bool
	slugs                          []slugCopy
	sess                           sessionMove
	runRecords                     []string
	claudeJSON                     string // resolved path; "" when not rewritten
	history                        string // resolved history.jsonl; "" when absent

	written []written
	hist    histWrite   // what rewrite_history wrote
	cj      claudeWrite // what rewrite_claude_json wrote
}

// Apply executes p against the state in l. It refuses a nil plan and a plan
// with Blocked entries. now determines the backup id. On failure after the
// backup was taken, the returned Result carries the backup id and the error
// says whether the rollback succeeded.
func Apply(p *plan.Plan, l claudestate.Layout, f Faults, now time.Time) (*Result, error) {
	if p == nil {
		return nil, errors.New("no plan to apply")
	}
	if len(p.Blocked) > 0 {
		return nil, fmt.Errorf("plan is blocked (%d reason(s), first: %s); nothing applied", len(p.Blocked), p.Blocked[0].Detail)
	}
	if p.Mode != plan.ModeDir && p.Mode != plan.ModeSessions {
		return nil, fmt.Errorf("unknown plan mode %q", p.Mode)
	}
	from, to := p.From, p.To
	a := &applier{
		p: p, l: l, f: f, id: backup.NewID(now),
		res:     &Result{ResumeHint: "cd " + shellQuote(to) + " && claude --resume"},
		rewrite: func(v string) (string, bool) { return slug.Rewrite(v, from, to) },
	}
	var err error
	if p.Mode == plan.ModeDir {
		err = a.prepareDir()
	} else {
		err = a.prepareSessions()
	}
	if err != nil {
		return nil, err
	}
	if err := a.prepareRunRecords(); err != nil {
		return nil, err
	}
	if a.history, err = resolveRegular(l.HistoryPath()); err != nil {
		return nil, err
	}
	if a.history != "" {
		a.existing = append(a.existing, a.history)
	}

	a.b, err = backup.Create(l, a.id, a.existing, a.willCreate, a.move, a.volatile)
	if errors.Is(err, fs.ErrExist) && exists(filepath.Join(l.BackupsDir(), a.id)) {
		return nil, fmt.Errorf("backup %s already exists (another apply ran in the same second); nothing applied, try again: %w", a.id, err)
	}
	if err != nil {
		return nil, fmt.Errorf("back up: %w; nothing applied", err)
	}
	a.res.BackupID = a.id
	return a.run()
}

func (a *applier) run() (*Result, error) {
	steps := []struct {
		name string
		fn   func() error
	}{
		{StepBackup, func() error {
			if err := a.b.SetMode(a.p.Mode); err != nil {
				return err
			}
			return a.b.RecordApplied() // baseline before the first change
		}},
		{StepCopySlugs, a.copySlugs},
		{StepRewriteHistory, a.rewriteHistory},
		{StepRewriteRunRecords, a.rewriteRunRecords},
		{StepRewriteClaudeJSON, a.rewriteClaudeJSON},
		{StepRenameFolder, a.renameFolder},
		{StepVerify, a.verify},
		{StepRemoveSources, a.removeSources},
	}
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return a.rollback(fmt.Errorf("%s: %w", s.name, err))
		}
		if s.name != StepBackup && s.name != StepVerify {
			if err := a.b.RecordApplied(); err != nil {
				return a.rollback(fmt.Errorf("%s: record progress: %w", s.name, err))
			}
		}
		if a.f.After != nil {
			if err := a.f.After(s.name); err != nil {
				if a.f.Crash {
					return a.res, fmt.Errorf("crashed after %s (backup %s): %w", s.name, a.id, err)
				}
				return a.rollback(fmt.Errorf("after %s: %w", s.name, err))
			}
		}
	}
	return a.res, nil
}

// rollback restores everything from the backup and wraps cause. The files
// other Claude windows write concurrently are undone logically instead of
// by bytes, so their concurrent changes survive: history.jsonl gets the
// original bytes back only on the lines apply changed, and ~/.claude.json is
// left alone if apply never wrote it, restored if unchanged since, and
// re-keyed back otherwise.
func (a *applier) rollback(cause error) (*Result, error) {
	var skip []string
	if a.history != "" {
		skip = append(skip, a.history)
	}
	if a.claudeJSON != "" {
		skip = append(skip, a.claudeJSON)
	}
	rerr := backup.RestoreSkipping(a.l, a.id, true, skip)
	var notes []string
	for _, n := range []string{a.undoHistory(), a.undoClaudeJSON()} {
		if n != "" {
			notes = append(notes, n)
		}
	}
	note := ""
	if len(notes) > 0 {
		note = " (note: " + strings.Join(notes, "; ") + ")"
	}
	if rerr != nil {
		return a.res, fmt.Errorf("%w; rollback FAILED: %v%s (backup %s is kept: run `claude-mv restore %s --force`)", cause, rerr, note, a.id, a.id)
	}
	return a.res, fmt.Errorf("%w; rolled back from backup %s%s", cause, a.id, note)
}

// resolveRegular returns p with symlinks resolved, or "" if p does not
// exist. The target must be a regular file.
func resolveRegular(p string) (string, error) {
	if _, err := os.Lstat(p); errors.Is(err, fs.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", err
	}
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("resolve %s: %w", p, err)
	}
	st, err := os.Lstat(r)
	if err != nil {
		return "", err
	}
	if !st.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", p)
	}
	return r, nil
}

// prepareRunRecords selects the sessions/*.json files the apply rewrites.
func (a *applier) prepareRunRecords() error {
	ents, err := os.ReadDir(a.l.SessionsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(a.l.SessionsDir(), e.Name())
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if _, ok := a.rewriteRunRecord(data); ok {
			a.runRecords = append(a.runRecords, p)
			a.existing = append(a.existing, p)
		}
	}
	return nil
}

// rewriteRunRecord rewrites a run record's cwd; in session mode only for a
// chosen sessionId.
func (a *applier) rewriteRunRecord(data []byte) ([]byte, bool) {
	if a.chosen != nil {
		id, ok := jsonedit.StringField(data, "sessionId")
		if !ok || !a.chosen[id] {
			return data, false
		}
	}
	return jsonedit.RewriteField(data, "cwd", a.rewrite)
}

func (a *applier) rewriteRunRecords() error {
	for _, p := range a.runRecords {
		st, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue // the process exited and removed its record
		}
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out, ok := a.rewriteRunRecord(data)
		if !ok {
			continue
		}
		if err := jsonedit.AtomicWriteFile(p, out, st.Mode().Perm()); err != nil {
			return err
		}
		a.res.RunRecordRewrites++
		a.written = append(a.written, written{path: p})
	}
	if len(a.runRecords) > 0 {
		return syncDir(a.l.SessionsDir())
	}
	return nil
}

// renameFolder moves FROM to TO (directory mode, unless --no-mv). A
// case-only rename goes through a temporary sibling name.
func (a *applier) renameFolder() error {
	if a.move == nil {
		return nil
	}
	from, to := a.move.From, a.move.To
	if a.caseOnlyFolder {
		tmp := a.move.CaseTempPath() // restore recognizes it after a kill
		if exists(tmp) {
			return fmt.Errorf("temporary name %s is in use", tmp)
		}
		if err := os.Rename(from, tmp); err != nil {
			return fmt.Errorf("rename %s via %s: %w", from, tmp, err)
		}
		if err := os.Rename(tmp, to); err != nil {
			if uerr := os.Rename(tmp, from); uerr != nil {
				return fmt.Errorf("rename %s via %s: %w (and undo failed, the folder is at %s: %v)", from, tmp, err, tmp, uerr)
			}
			return fmt.Errorf("rename %s via %s: %w", from, tmp, err)
		}
	} else {
		// os.Rename would silently replace an empty directory at TO.
		if exists(to) {
			return fmt.Errorf("TO %s appeared since the plan", to)
		}
		if err := os.Rename(from, to); err != nil {
			if errors.Is(err, syscall.EXDEV) {
				return fmt.Errorf("cannot move %s to %s across filesystems; move the folder yourself and re-run with --no-mv: %w", from, to, err)
			}
			return err
		}
	}
	a.res.FolderMoved = true
	if err := syncDir(filepath.Dir(to)); err != nil {
		return err
	}
	return syncDir(filepath.Dir(from))
}

// verify re-reads every written file and checks the folder move.
func (a *applier) verify() error {
	if err := a.verifyHistory(); err != nil {
		return err
	}
	for _, w := range a.written {
		if w.jsonl {
			got, err := statFile(w.path)
			if err != nil {
				return err
			}
			if got != w.stats {
				return fmt.Errorf("%s: %d lines (%d not JSON) after rewrite, want %d (%d)", w.path, got.lines, got.invalid, w.stats.lines, w.stats.invalid)
			}
			continue
		}
		data, err := os.ReadFile(w.path)
		if err != nil {
			return err
		}
		if !json.Valid(data) {
			return fmt.Errorf("%s is not valid JSON after rewrite", w.path)
		}
	}
	if a.claudeJSON != "" {
		data, err := os.ReadFile(a.claudeJSON)
		if err != nil {
			return err
		}
		if err := checkKeys(data, a.p.KeyMoves); err != nil {
			return fmt.Errorf("%s: %w", a.claudeJSON, err)
		}
	}
	if a.move != nil {
		if st, err := os.Stat(a.move.To); err != nil || !st.IsDir() {
			return fmt.Errorf("folder %s missing after rename", a.move.To)
		}
		if ok, err := hasExactName(a.move.To); err != nil {
			return err
		} else if !ok {
			return fmt.Errorf("folder %s missing after rename", a.move.To)
		}
		if ok, err := hasExactName(a.move.From); err != nil {
			return err
		} else if ok {
			return fmt.Errorf("folder %s still present after rename", a.move.From)
		}
	}
	return nil
}

// rewriteJSONL rewrites field on every line of r (only lines keep accepts,
// if keep is set) and returns the number of changed lines and the source's
// line statistics.
func rewriteJSONL(r io.Reader, w io.Writer, field string, keep func([]byte) bool, fn func(string) (string, bool)) (int, lineStats, error) {
	var st lineStats
	n, err := jsonedit.RewriteLines(r, w, func(line []byte) ([]byte, bool) {
		st.add(line)
		if keep != nil && !keep(line) {
			return line, false
		}
		return jsonedit.RewriteField(line, field, fn)
	})
	return n, st, err
}

func statFile(path string) (lineStats, error) {
	var st lineStats
	f, err := os.Open(path)
	if err != nil {
		return st, err
	}
	defer f.Close()
	_, err = jsonedit.RewriteLines(f, io.Discard, func(line []byte) ([]byte, bool) {
		st.add(line)
		return line, false
	})
	return st, err
}

// writeAtomic writes path via a temp file in the same directory: fill
// streams the content, the temp file is fsynced, given perm, renamed over
// path and stamped with mtime (unless zero).
func writeAtomic(path string, perm fs.FileMode, mtime time.Time, fill func(io.Writer) error) (err error) {
	f, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	bw := bufio.NewWriterSize(f, 1<<16)
	if err = fill(bw); err != nil {
		return err
	}
	if err = bw.Flush(); err != nil {
		return err
	}
	if err = f.Chmod(perm); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if err = os.Rename(tmp, path); err != nil {
		return err
	}
	if !mtime.IsZero() {
		return os.Chtimes(path, mtime, mtime)
	}
	return nil
}

func exists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// sameFile reports whether a and b both exist and are the same file (case
// variants on a case-insensitive filesystem).
func sameFile(a, b string) bool {
	ia, err := os.Lstat(a)
	if err != nil {
		return false
	}
	ib, err := os.Lstat(b)
	if err != nil {
		return false
	}
	return os.SameFile(ia, ib)
}

// hasExactName reports whether p's parent holds an entry named exactly
// filepath.Base(p), regardless of filesystem case folding.
func hasExactName(p string) (bool, error) {
	ents, err := os.ReadDir(filepath.Dir(p))
	if err != nil {
		return false, err
	}
	base := filepath.Base(p)
	for _, e := range ents {
		if e.Name() == base {
			return true, nil
		}
	}
	return false, nil
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

var shellSafe = regexp.MustCompile(`^[A-Za-z0-9_./+:@%=,-]+$`)

// shellQuote quotes s for a POSIX shell when it contains unsafe characters.
func shellQuote(s string) string {
	if shellSafe.MatchString(s) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
