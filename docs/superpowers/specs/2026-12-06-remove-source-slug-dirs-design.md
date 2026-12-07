# claude-mv — remove the old session folder after a directory move

Status: approved by the user 2026-12-06. Date: 2026-12-06. Amends `2026-11-30-claude-mv-design.md` ("old slug dir is always kept as part of the backup").

## Intent and why

After a directory-mode move (`--from-dir A --to-dir B --apply`) the tool copies A's session folder (`~/.claude/projects/<slug-A>`, and one per descendant folder) to B's slugs but leaves the A originals in place. That leftover (the "stale source slug dir") has three effects the user hit or would hit: moving the folder back (`B -> A`) stops with a conflict (exit 4); the picker lists the moved project twice (B, and A marked `missing`); a folder later created at A shows the old sessions in `claude --resume`, and the sessions are stored twice on disk. Session mode already removes moved sessions from the source after verification. The user chose to make directory mode do the same.

## Decision made by the user

Option 1: remove the source session folder(s) after the move is verified. The backup keeps the originals and `restore` brings them back.

## Goals

1. In directory mode (with or without `--no-mv`), after the `verify` step succeeds, remove each migrated source slug dir (the root pair and every descendant pair), so no stale copy remains.
2. Never lose data: a source slug dir is removed only after a per-entry check proves the destination holds everything that was in it.
3. `restore` still returns the whole tree to its pre-apply state, including the recreated source slug dirs; rollback and crash recovery behave as for every other step.
4. Moving back (`B -> A`) works without manual cleanup.

## Non-goals

- Cleaning leftovers created by earlier versions (a one-time manual delete or `restore`; mention in the README).
- Changing session mode, the planner's conflict rules, backups, JSON field names (one additive field only) or exit codes.

## Anti-goals (failure even if it technically works)

- Deleting a source folder whose contents were not fully copied (non-jsonl entries such as `memory/` must be proven present at the destination).
- Deleting anything in a case-only rename (source and destination are the same directory).
- Deleting a symlink target, a directory outside `~/.claude/projects`, or a sibling-prefix project's folder.
- A crash or failure at or after the removal step leaving the user without a way back to the original state.

## Behavior

- **Step:** the existing last apply step `remove_sources` (currently a no-op in directory mode) now acts in directory mode after `verify`.
- **Per pair** (from the plan's pairs: root and descendants only, never anything else): remove the source slug dir only if all of these hold, otherwise keep it and record a warning in the result (never fail the move for it):
  1. the source path is a real directory (not a symlink) located directly under `<claude-dir>/projects`;
  2. the destination slug dir is a different directory from the source (not the same inode: a case-only rename on a case-insensitive filesystem is skipped);
  3. every entry of the source tree has a counterpart at the destination with the same relative path: files that are not `.jsonl` byte-identical (sha256), `.jsonl` files with the same number of lines (they differ only by rewritten `cwd`), directories present, symlinks recreated with the same target.
- **Result:** `apply.Result` gains an additive `source_dirs_removed` (count) and `source_dirs_kept` (list of slugs kept with a reason) in JSON (snake_case, always present, `0`/`[]` when none); the human output prints one line.
- **Backup/restore:** the source slug dirs are already `existing` entries of the backup; after removal `RecordApplied` records the removed state, so a later `restore` sees "unchanged since apply" and recreates the dirs from the backup. The crash/interrupt tables must cover the removal step in directory mode in both rollback and hard-crash variants (byte-identical tree after rollback or `restore`).
- **Documentation:** the first design's sentence "the old slug dir is always kept as part of the backup" is amended with a "superseded" note; the README safety section and Known limitations say directory moves now remove the old session folders, that `restore` brings them back, and that leftovers from earlier versions need a one-time manual delete.

## Constraints

- No new dependencies; the engines' other behavior, JSON shapes (besides the additive fields), exit codes and the guard are unchanged; Justfile automation.

## Approaches considered

- **A. Remove after verify with a per-entry proof (chosen).** Same safety net session mode already relies on (backup + restore), plus an explicit completeness check.
- **B. Keep the copy, improve the conflict message and add a replace flag.** Less invasive but leaves the duplicate picker entry and the stale sessions.
- **C. Leave as is and document.** Rejected by the user.

## Left to the builder

- How the completeness check is implemented (walk both trees, hashing only non-jsonl files; reuse existing copy/verify helpers).
- The exact human output line and the wording of the "kept" reasons.
- Test layout, as long as the cases below are covered.

## Testing

Table tests for the completeness check (identical tree; a missing `memory/` file; a modified non-jsonl file; a jsonl with a different line count; extra file in the destination is fine; symlink handling); apply tests: directory move removes the root and descendant source dirs and keeps a sibling-prefix project's dir; `--no-mv` state-only migration removes them too; case-only rename keeps the directory; a symlinked source slug dir is never removed; a source dir that fails the completeness check is kept with a warning and the move still succeeds; move back `B -> A` right after `A -> B` plans and applies without conflict; `restore` after a directory move recreates the source dirs byte-for-byte (full tree comparison); the 8-step crash table in directory mode with failures and hard crashes at and after `remove_sources` returns the original tree; interrupt (signal) between `verify` and `remove_sources` and during it rolls back to the original; JSON result fields; the real-binary smoke script gains a "move, move back" check.
