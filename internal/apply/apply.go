// Package apply executes a plan: it backs up everything it will touch, copies
// session stores, rewrites state files, renames the folder last, verifies the
// result and, on any failure, rolls back from the backup.
//
// Steps run in this fixed order, each reported to Faults.After when it
// completes: backup, copy_slugs, rewrite_history, rewrite_run_records,
// rewrite_claude_json, rename_folder, verify, remove_sources. A step that has
// nothing to do in a mode (rewrite_claude_json and rename_folder in session
// mode) completes as a no-op. remove_sources deletes the moved sessions from
// FROM's slug dir in session mode and, in directory mode, each source slug
// dir whose destination provably holds all of it (see removeSourceDirs); the
// backup keeps the originals and restore recreates them.
//
// The backup's applied baseline (backup.RecordApplied) is recorded before the
// first change and again after every changing step, so after a hard crash a
// plain `restore` (without force) returns to the original state.
//
// history.jsonl and ~/.claude.json are shared with other Claude windows, so
// before replacing either, apply records in the backup manifest exactly what
// it is about to write (the changed history lines with their original bytes;
// the re-keyed .projects keys). The in-process rollback and a user-run
// `restore` both use that record to reverse only apply's changes on the
// current files (backup.RestoreWith), keeping edits made meanwhile.
//
// Only one claude-mv apply or restore runs at a time (backup.Lock). An
// interrupt received on Options.Signals stops the apply at the next step or
// file boundary and rolls it back.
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
	"sort"
	"strings"
	"syscall"
	"time"

	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/jsonedit"
	"claude-mv/internal/plan"
	"claude-mv/internal/slug"
)

// ErrClaudeJSONChanged reports that ~/.claude.json differs from the version
// the plan was computed from (directory mode only).
var ErrClaudeJSONChanged = errors.New(".claude.json changed since the plan was made; re-run to plan again")

// ErrInterrupted reports that the apply was stopped by a signal.
var ErrInterrupted = errors.New("interrupted")

// ErrStateChanged reports that Claude's state changed since the plan in a
// way that invalidates it (a new descendant project dir, for example).
var ErrStateChanged = errors.New("Claude state changed since the plan was made; re-run to plan again")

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

// Options configure ApplyWith.
type Options struct {
	Faults Faults
	Now    time.Time // determines the backup id; zero means time.Now()
	// Proc checks liveness of Claude sessions at apply time; nil means
	// guard.SystemProc(). Use the same one the plan used.
	Proc guard.Proc
	// Signals, when set, interrupts the apply: any value received stops it
	// at the next step or file boundary and rolls it back.
	Signals <-chan os.Signal
}

// LiveSessionError reports Claude sessions found live at apply time.
type LiveSessionError struct{ Sessions []claudestate.RunRecord }

func (e *LiveSessionError) Error() string {
	var parts []string
	for _, r := range e.Sessions {
		parts = append(parts, fmt.Sprintf("session %s (pid %d) in %s", r.SessionID, r.PID, r.Cwd))
	}
	return "a Claude session became live since the plan: " + strings.Join(parts, "; ") + "; nothing applied"
}

// RollbackError reports a failed apply whose rollback failed too. It wraps
// both the original cause and the rollback error, so check for it with
// errors.As before testing the cause with errors.Is.
type RollbackError struct {
	Cause, Err error
	BackupID   string
}

func (e *RollbackError) Error() string {
	return fmt.Sprintf("%v; rollback FAILED: %v (backup %s is kept: review, then run `claude-mv restore --backup %s --force`)", e.Cause, e.Err, e.BackupID, e.BackupID)
}

// Unwrap exposes the cause and the rollback error.
func (e *RollbackError) Unwrap() []error { return []error{e.Cause, e.Err} }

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
	// Directory mode: source slug dirs removed after verify, and those kept
	// (a check failed) with the reason. Always [] rather than null. Like the
	// other counters they describe what was done before any rollback.
	SourceDirsRemoved int          `json:"source_dirs_removed"`
	SourceDirsKept    []SourceKept `json:"source_dirs_kept"`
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
	p    *plan.Plan
	l    claudestate.Layout
	f    Faults
	proc guard.Proc
	sig  <-chan os.Signal
	intr bool
	id   string
	b    *backup.Backup
	res  *Result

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
	hist    histWrite // what rewrite_history wrote, for verify
	// copied records each source entry copyTree read, as it was then;
	// directory mode's remove_sources requires the source to be unchanged.
	copied map[string]srcStat
}

// Apply is ApplyWith with only Faults and Now set.
func Apply(p *plan.Plan, l claudestate.Layout, f Faults, now time.Time) (*Result, error) {
	return ApplyWith(p, l, Options{Faults: f, Now: now})
}

// ApplyWith executes p against the state in l. It refuses a nil plan, a plan
// with Blocked entries, a Claude session that became live since the plan,
// and a change in the set of affected project dirs. On failure after the
// backup was taken, the returned Result carries the backup id and the error
// says whether the rollback succeeded (*RollbackError if not).
func ApplyWith(p *plan.Plan, l claudestate.Layout, o Options) (*Result, error) {
	if p == nil {
		return nil, errors.New("no plan to apply")
	}
	if len(p.Blocked) > 0 {
		return nil, fmt.Errorf("plan is blocked (%d reason(s), first: %s); nothing applied", len(p.Blocked), p.Blocked[0].Detail)
	}
	if p.Mode != plan.ModeDir && p.Mode != plan.ModeSessions {
		return nil, fmt.Errorf("unknown plan mode %q", p.Mode)
	}
	now := o.Now
	if now.IsZero() {
		now = time.Now()
	}
	proc := o.Proc
	if proc == nil {
		proc = guard.SystemProc()
	}
	unlock, err := backup.Lock(l)
	if err != nil {
		return nil, err
	}
	defer unlock()

	from, to := p.From, p.To
	a := &applier{
		p: p, l: l, f: o.Faults, proc: proc, sig: o.Signals, id: backup.NewID(now),
		res:     &Result{ResumeHint: "cd " + shellQuote(to) + " && claude --resume", SourceDirsKept: []SourceKept{}},
		rewrite: func(v string) (string, bool) { return slug.Rewrite(v, from, to) },
	}
	if p.Mode == plan.ModeDir {
		err = a.prepareDir()
	} else {
		err = a.prepareSessions()
	}
	if err != nil {
		return nil, err
	}
	if err := a.checkLive(); err != nil {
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
		a.volatile = append(a.volatile, a.history)
	}
	if a.interrupted() {
		return nil, fmt.Errorf("%w before the backup; nothing applied", ErrInterrupted)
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

// checkLive re-runs the live-session guard at apply time: the plan may have
// been made before a confirmation prompt.
func (a *applier) checkLive() error {
	recs, err := claudestate.LoadRunRecords(a.l)
	if err != nil {
		return err
	}
	var live []claudestate.RunRecord
	if a.chosen != nil {
		live = guard.LiveByID(recs, a.proc, a.chosen)
	} else {
		live = guard.LiveInside(recs, a.proc, a.p.From)
	}
	if len(live) > 0 {
		sort.Slice(live, func(i, j int) bool { return live[i].PID < live[j].PID })
		return &LiveSessionError{Sessions: live}
	}
	return nil
}

// interrupted reports whether a signal arrived (checked without blocking).
func (a *applier) interrupted() bool {
	if !a.intr && a.sig != nil {
		select {
		case <-a.sig:
			a.intr = true
		default:
		}
	}
	return a.intr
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
		{StepRemoveSources, func() error {
			if a.p.Mode == plan.ModeDir {
				return a.removeSourceDirs()
			}
			return a.removeSources()
		}},
	}
	for i, s := range steps {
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
		// The last step completes the apply; an interrupt after it is moot.
		if i < len(steps)-1 && a.interrupted() {
			return a.rollback(fmt.Errorf("after %s: %w", s.name, ErrInterrupted))
		}
	}
	return a.res, nil
}

// rollback restores everything from the backup and wraps cause. The shared
// files are undone logically from the undo records in the manifest (see
// backup.RestoreWith); one whose undo is impossible is left as is and noted
// in the error with the remedy.
func (a *applier) rollback(cause error) (*Result, error) {
	rep, rerr := backup.RestoreWith(a.l, a.id, backup.RestoreOptions{Force: true, KeepShared: true})
	note := ""
	if len(rep.Notes) > 0 {
		note = fmt.Sprintf(" (note: %s; review, then `claude-mv restore --backup %s --force`)", strings.Join(rep.Notes, "; "), a.id)
	}
	if rerr != nil {
		return a.res, &RollbackError{Cause: fmt.Errorf("%w%s", cause, note), Err: rerr, BackupID: a.id}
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
