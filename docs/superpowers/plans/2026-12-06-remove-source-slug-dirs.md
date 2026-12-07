# Remove the old session folder after a directory move — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** In directory mode (with or without `--no-mv`), after `verify` succeeds, remove each migrated source session folder (root and descendants) once a per-entry check proves the destination holds everything, so moving back works and no stale copy remains.

**Architecture:** The existing last apply step `remove_sources` (a no-op in directory mode today, active in session mode) gains a directory-mode branch implemented in a new file `internal/apply/removedirs.go`: a completeness check (`verifyTreeCovers`) then removal per pair, with kept folders reported as warnings in `apply.Result`. Backup/restore, the planner and all other steps are unchanged. A second task covers CLI output, docs and the smoke script.

**Tech Stack:** Go 1.27 (existing deps only), Just.

**Spec:** `docs/superpowers/specs/2026-12-06-remove-source-slug-dirs-design.md` (approved 2026-12-06); it amends `2026-11-30-claude-mv-design.md`.

## Global Constraints

- Only in directory mode (including `--no-mv`), only after `verify` succeeds, in the existing step `remove_sources`; session mode behavior is unchanged.
- Remove a source slug dir only if ALL hold: (1) it is a real directory (`Lstat`, not a symlink) located directly under `<claude-dir>/projects`; (2) the destination slug dir is a DIFFERENT directory (not `os.SameFile`, not the same path ignoring case; a case-only rename is skipped); (3) every entry of the source tree has a counterpart at the destination with the same relative path: non-`.jsonl` files byte-identical (sha256), `.jsonl` files with the same number of lines, directories present, symlinks present with the same target. Extra files in the destination are fine. Otherwise keep it, record `{slug, reason}` and continue (the move never fails because of this).
- Only the plan's pairs (root and descendants) are candidates; sibling-prefix project folders and anything else are never touched.
- `apply.Result` gains additive fields `source_dirs_removed` (int) and `source_dirs_kept` (array of `{slug, reason}`, always present, `[]` when none); no other JSON field, exit code, step name or engine behavior changes. `RecordApplied` runs after the removal as for every step; interruption, rollback and `restore` must return the tree to the pre-apply state (the removed dirs are already `existing` backup entries).
- Automation uses a `Justfile`. Tests never touch the real `~/.claude`.

## Review Focus

1. Never delete a source folder whose contents were not fully copied (`memory/` and any non-session entry must be proven present at the destination), and never delete in a case-only rename, a symlink, or a sibling-prefix project's folder.
2. A failure, hard crash or interrupt at or around `remove_sources` in directory mode leaves either the original tree or one `restore` returns to the original (the crash table must cover it, both variants).
3. Moving back (`B -> A`) right after `A -> B` plans and applies without conflict; `restore` after a directory move recreates the source dirs byte-for-byte.
4. The completeness check is not vacuous (a missing or modified entry makes it keep the folder).

---

### Task 1: Directory-mode removal in the apply engine

**Files:**
- Create: `internal/apply/removedirs.go`, `internal/apply/removedirs_test.go`
- Modify: `internal/apply/apply.go` (`Result`, the `remove_sources` step dispatch, doc comment), `internal/apply/sessions.go` only if the dispatch lives there, `internal/apply/apply_test.go` (existing directory-mode tests whose expectations about the leftover source dir change; crash table)

**Interfaces:**
- Produces:
  - `type SourceKept struct{ Slug string `json:"slug"`; Reason string `json:"reason"` }`
  - `Result.SourceDirsRemoved int `json:"source_dirs_removed"``; `Result.SourceDirsKept []SourceKept `json:"source_dirs_kept"`` (initialized to a non-nil empty slice)
  - `func verifyTreeCovers(src, dst string) error` (nil when dst covers src per the rules above; otherwise an error naming the first missing/mismatched relative path)
  - `func (a *applier) removeSourceDirs() error` (called by the `remove_sources` step in directory mode; never returns an error for a failed completeness check, only for I/O errors during the actual removal, which trigger the normal rollback)

- [ ] **Step 1: Write the failing tests** (names pinned) in `removedirs_test.go`: `TestVerifyTreeCoversIdenticalTree`, `TestVerifyTreeCoversMissingMemoryFile`, `TestVerifyTreeCoversModifiedNonJSONL`, `TestVerifyTreeCoversJSONLLineCountMismatch`, `TestVerifyTreeCoversJSONLWithRewrittenCwdIsFine`, `TestVerifyTreeCoversExtraDestinationFileIsFine`, `TestVerifyTreeCoversSymlinkTarget`, `TestVerifyTreeCoversMissingSubdirectory`; and in `apply_test.go` (using the existing fixtures/`newWorld`-style helpers): `TestDirMoveRemovesRootAndDescendantSourceDirs`, `TestDirMoveKeepsSiblingPrefixProjectDir`, `TestDirMoveNoMvRemovesSourceDirs`, `TestCaseOnlyRenameKeepsDirectory`, `TestSymlinkedSourceSlugDirIsKept`, `TestIncompleteDestinationKeepsSourceWithWarning` (a destination tampered between copy and removal via the fault hook: result has `source_dirs_kept` with a reason, `source_dirs_removed` smaller, exit/err nil, source dir intact), `TestMoveBackAfterMoveSucceedsWithoutConflict`, `TestRestoreAfterDirMoveRecreatesSourceDirsByteForByte` (full tree comparison with mtimes), `TestResultJSONHasSourceDirFields` (`[]` and `0` when nothing removed in session mode), `TestSessionModeUnchangedByRemoval`.
- [ ] **Step 2:** `go test ./internal/apply -run 'VerifyTreeCovers|DirMove|NoMv|CaseOnly|Symlinked|Incomplete|MoveBack|RestoreAfterDirMove|ResultJSON|SessionModeUnchanged' -count=1`; expect FAIL (undefined).
- [ ] **Step 3: Implement** `verifyTreeCovers`, `removeSourceDirs` and the dispatch: in directory mode the `remove_sources` step iterates the plan's pairs, applies the four conditions from Global Constraints, removes with `os.RemoveAll` only after the check, increments `SourceDirsRemoved` or appends to `SourceDirsKept`, and syncs the parent directory; it respects the interrupt flag between pairs (returning the interrupt error so the normal rollback runs).
- [ ] **Step 4: Crash/interrupt tables:** make the existing crash/interrupt table cover directory mode with faults/hard crashes/interrupts at and around `remove_sources` (the step already exists in the table: confirm it is no longer a no-op in directory mode and that rollback AND hard-crash + `backup.Restore` both return a byte-identical tree, including mtimes, in every directory-mode world: normal, `--no-mv`, merge into an existing destination, with descendants).
- [ ] **Step 5:** run `go test ./internal/apply -count=1` (about 1 min) and `just test`, `just lint`; expect PASS. Commit `feat: remove source session folders after a directory move`.

### Task 2: CLI output, docs and smoke

**Files:**
- Modify: `internal/cli/output.go` (`printResult`), `internal/cli/cli_e2e_test.go` or `commands_flags_test.go` (output assertions), `README.md`, `scripts/smoke.sh`, `docs/superpowers/specs/2026-11-30-claude-mv-design.md` ("superseded" note)

**Interfaces:**
- Consumes: Task 1 `Result.SourceDirsRemoved`, `Result.SourceDirsKept`.

- [ ] **Step 1: Failing tests:** `TestPrintResultMentionsRemovedSourceDirs` (human output has one line such as `Removed 2 old session folder(s)` when `source_dirs_removed > 0`; when some were kept it also prints a `kept: <slug> (<reason>)` line each; nothing extra when 0 and none kept), `TestApplyJSONIncludesSourceDirFields` (the CLI `--json` result contains both fields).
- [ ] **Step 2:** FAIL. **Step 3:** Implement `printResult`.
- [ ] **Step 4: README:** safety model: directory moves now remove the old session folders after verification and `restore` brings them back; Known limitations: leftovers from earlier versions need a one-time manual delete (`rm -r ~/.claude/projects/<slug>` for the old project) or a `restore`; mention the two new JSON fields in the result reference; fix the sentence about moving back if one exists. Add a "superseded by 2026-12-06-remove-source-slug-dirs-design.md" note on the sentence in the first design that says the old slug dir is always kept.
- [ ] **Step 5: Smoke:** add to `scripts/smoke.sh` a real-binary check: apply a directory move A -> B, assert the old session folder no longer exists and the new one has the sessions, move back B -> A (plan and apply exit 0, no conflict), assert the tree is as before the first move (same comparison style as the existing restore check), then `restore --backup <first id>` is NOT needed here; keep every existing check.
- [ ] **Step 6: Verify:** `just test`, `just lint`, `just smoke`, `just release` (four targets, `CGO_ENABLED=0`); then, in a temp HOME fixture only, run the real binary: directory move, `list-sessions --json` shows the project once, restore returns the original tree. Commit `docs: directory moves remove the old session folder`.

---

## Self-review

- **Spec coverage:** goals 1-4 and every anti-goal map to Task 1's tests (completeness check, case-only, symlink, sibling prefix, kept-with-warning, move back, restore, crash table); the additive result fields and printed line to Task 2; README and the first design's superseded note to Task 2.
- **Types:** `SourceKept`, `Result.SourceDirsRemoved`, `Result.SourceDirsKept`, `verifyTreeCovers`, `removeSourceDirs` are defined once and reused under the same names.
- **Review Focus:** 1 -> `TestVerifyTreeCovers*`, `TestCaseOnlyRenameKeepsDirectory`, `TestSymlinkedSourceSlugDirIsKept`, `TestDirMoveKeepsSiblingPrefixProjectDir`; 2 -> Task 1 Step 4; 3 -> `TestMoveBackAfterMoveSucceedsWithoutConflict`, `TestRestoreAfterDirMoveRecreatesSourceDirsByteForByte`, the smoke check; 4 -> `TestVerifyTreeCoversMissingMemoryFile`/`...ModifiedNonJSONL`/`TestIncompleteDestinationKeepsSourceWithWarning`.
- **Risk:** existing directory-mode tests that assert the leftover source dir will need their expectations updated: each such change must be listed in the task report.
