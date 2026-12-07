# Tasks

Open work for claude-mv. Newest first within each section. Design context lives in `docs/superpowers/specs/`; the Linux verification hand-over is `docs/handover-linux-verification.md`.

## Pending

- [ ] **Close the "writer microsecond" window in the old-session-folder removal** (data safety).
  - **Problem:** after a directory move, `internal/apply/removedirs.go` removes the old session folder only after proving the destination holds everything and the source is unchanged since the copy. The "unchanged" check now runs last, immediately before `os.RemoveAll`, which shrinks the window to about 1 microsecond (measured on a 310 MB project), but it cannot reach zero: a writer that already has a session file open (a Claude window the live-session guard cannot see, for example one without a `sessions/` entry) can append between the final check and the removal. That write is then deleted and is not in the backup either (the backup predates the copy).
  - **Why rename-aside is not enough:** moving the folder aside before the check only helps writers that reopen the file by path. An already-open file descriptor follows the inode into the moved folder and still loses its write once the folder is deleted. (Decision recorded in the remove-source-folders review, 2026-12-07.)
  - **Option to evaluate first (preferred): never delete, quarantine.** Replace `RemoveAll` with an atomic `rename` of the source folder into a trash location on the same filesystem (for example `<claude-dir>/.claude-mv/trash/<backup-id>/<slug>`). A late write by an open descriptor then lands in the quarantined copy instead of being lost. Needs: the trash path in the backup's `willCreate` set so rollback and `restore` handle it; `restore` must put the folder back (rename back, or recreate from the backup); a `prune` command (or documented manual step) to reclaim the space; `source_dirs_removed` semantics and the README/skill text updated ("moved to trash" instead of "removed"); crash and interrupt tables extended for the new step, in both variants.
  - **Other options:** check for open file descriptors before removing (`lsof`/`/proc/<pid>/fd`; heavy and racy by itself); require a stricter live-session check (also scan for any process with a file open under the project folder).
  - **Acceptance:** with a patched test hook that appends through an already-open descriptor between the last check and the removal, no data is lost (the appended bytes remain reachable from the trash/quarantine copy and are restored by `restore`); all existing removal, restore, crash-table and interrupt tests stay green; the real-binary scenario (open an fd on a source `.jsonl`, append during a patched sleep before the removal) is reproduced and shown fixed; `just smoke` stays green.
  - **Also verify on Linux** (see the hand-over doc): rename across the same filesystem is the only supported path; refuse or fall back to keeping the folder with a warning if the trash location is on another filesystem.

## Done

(none recorded here yet; see git history.)
