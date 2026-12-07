# claude-mv — design

Status: draft for approval. Date: 2026-11-30.

## Intent and why

Renaming or moving a project folder orphans its Claude Code sessions, because Claude Code keys session storage by the folder's absolute path. The user wants to rename folders freely and `claude --resume` afterwards, without asking an assistant to do it each time.

An existing Node tool (`@lovstudio/cc-mv` 0.3.0) does most of this. It was reviewed (no malicious behavior found) but has gaps. `claude-mv` is a Go rewrite that keeps its behavior and closes the gaps. It is one static binary with no runtime dependencies, usable from a terminal and from inside Claude Code.

## Goals

1. Move a project folder (or only migrate state when it was already moved) and rewrite all Claude Code state that references the old path, so `claude --resume` works from the new location.
2. Safe by construction: nothing is changed without a backup, a restorable undo, and atomic writes.
3. Equally usable by a human (interactive CLI) and by Claude (JSON output, non-interactive apply, installable skill and slash command).
4. Single static Go binary named `claude-mv`; stdlib only unless a dependency is clearly justified.

## Non-goals

- Cross-machine migration.
- Anything related to Claude Desktop sessions.
- Editing session content beyond path rewrites.
- An MCP server mode (rejected, see Approaches).

## Anti-goals (failure even if it technically works)

- Corrupting `history.jsonl`, `~/.claude.json` or a session file on crash or race.
- Silently overwriting an existing destination session store.
- Running while a Claude session is live in the folder being moved.
- Making the user re-trust the folder or lose per-project settings (the Node tool's gap).

## State touched (all under `~/.claude` unless noted)

| Target | Change |
|---|---|
| `projects/<slug>/` for the folder and every descendant folder | copied to the new slug; `.jsonl` lines get `cwd` rewritten; non-jsonl entries (e.g. `memory/`) copied preserving mtimes |
| `history.jsonl` | `project` field rewritten |
| `sessions/*.json` | `cwd` rewritten |
| `~/.claude.json` `.projects` | keys re-keyed old path to new path (trust, allowed tools, MCP settings) |
| the folder itself | renamed (`os.Rename`; cross-device falls back to copy and verify then remove, or fails cleanly) |

Slug rule: replace every character outside `[A-Za-z0-9]` with `-`. The slug is lossy, so descendant folders are matched by prefix and then confirmed from the real `cwd` inside their sessions, never trusted from the slug alone.

## Behavior

### Commands

> **Superseded by `2026-12-03-explicit-flags-design.md`:** the positional `FROM TO`, `restore [ID]`, `list-sessions FROM`, `--pick` and the `./name` rule described here were replaced by explicit flags (`--from-dir`, `--to-dir`, `--session`, `restore --backup`).

- `claude-mv <FROM> <TO>`: print the plan, change nothing (default).
- `claude-mv <FROM> <TO> --apply`: execute. Prompts on a TTY unless `--yes`.
- `claude-mv restore [<backup-id>]`: undo a prior apply from its backup (latest by default). `claude-mv backups` lists them.
- `claude-mv list-sessions <FROM>`: session summaries for a folder.
- `claude-mv install-skill [--scope user|project] [--dir PATH]`: writes the skill and slash command (see below).
- `claude-mv version`, `--help`.
- Flags: `--json` (machine-readable plan and result), `--no-mv` (state only, for a folder already renamed), `--session ID` (repeatable), `--grep RE`, `--pick` (session-level mode, see below), `--claude-dir` (default `~/.claude`).

### Safety guarantees (the fixes)
1. **Backup and undo.** Before any write, snapshot every file it will modify or replace into `~/.claude/.claude-mv/backups/<timestamp>/` with a manifest (path, size, sha256). `restore` verifies hashes and puts everything back. Backups are never auto-deleted.
2. **Atomic writes.** Every rewritten file is written to a temp file in the same directory, fsynced, then renamed over the original.
3. **Collision refusal.** If a destination slug directory already exists with files that would be overwritten, abort and list the conflicts (no silent merge). Same-named files with identical content are not conflicts.
4. **Live-session guard.** Abort if a live Claude session is using FROM or a descendant. Liveness is judged from `sessions/*.json` (pid alive and `cwd` under FROM), not from a global process scan, so unrelated Claude windows do not block. This means a session working inside the folder being moved blocks the move; that is intended.
5. **Order of operations.** Backup, copy session stores, rewrite state files, then rename the folder last, so a failure before the rename leaves the original folder untouched. If a later step fails, roll back from the backup automatically and report.
6. **`~/.claude.json`.** Re-key via a read, modify, atomic-replace of the whole JSON preserving unknown fields and key order as far as encoding allows. Re-read just before replacing and abort if it changed since the plan (Claude rewrites this file often).

### Using it from Claude Code

> **Superseded by `2026-12-03-explicit-flags-design.md`:** the commands Claude runs now use `--from-dir`/`--to-dir`/`--session`/`--backup` and never a bare flag.

`install-skill` writes (to `~/.claude/skills/claude-mv/SKILL.md` and `~/.claude/commands/claude-mv.md`, or the project equivalent) instructions that tell Claude to: run `claude-mv FROM TO --json` to get the plan, show it to the user, and then:
- if the plan reports a live session in FROM (the usual case when renaming the folder you are working in): do not apply. Print the exact `claude-mv FROM TO --apply` command for the user to run in a separate terminal after exiting Claude;
- otherwise, after the user confirms, run it with `--apply --yes --json`.

The skill carries the binary's version; `claude-mv version` and `install-skill` keep them aligned. Re-running `install-skill` overwrites with the current text.

## Resolved details (builder-check follow-ups; author's calls unless marked)

Verified against a real `~/.claude` (Claude Code 2.1.332):
- `sessions/<pid>.json` has `pid`, `procStart` (process start-time string), `sessionId`, `cwd`, `kind`, `status`. The live-session guard treats an entry as live only when the pid exists **and** its start time matches `procStart` (defends against pid reuse). Entries with no matching live pid are ignored. A running session with no `sessions/` entry cannot be detected; the guard is best-effort and the doc/README says so.
- `.jsonl` lines carry `cwd` as a top-level field. Rewrite is exact-match-or-prefix-with-`/` on that single field only; nested paths inside message content and tool results are never touched. Same rule for `history.jsonl` (`project`) and `sessions/*.json` (`cwd`).
- `~/.claude.json` has `.projects`, keyed by absolute path. Descendant keys (prefix `FROM/`) are re-keyed too.
- Slugs observed up to 89 chars with no truncation. Older/newer versions may truncate long paths with a hash; for paths whose slug would exceed 200 chars, abort with a clear "unsupported path length" rather than guess.

Calls made:
- **Collisions:** if TO's slug dir exists and is non-empty with conflicting files, or `.projects[TO]` already exists in `~/.claude.json`, abort. An existing empty slug dir is fine. Two different real paths mapping to one slug are detected by comparing real `cwd` values and refused.
- **Failure after rename:** the rename is the last mutating step, followed only by verification (re-read and parse rewritten files). On verification failure, rename the folder back and restore from backup.
- **`restore`:** also renames the folder back if it was moved. If files in the new slug dir changed after apply (new sessions), refuse unless `--force`, and report what would be lost. `<backup-id>` is the UTC timestamp `YYYYMMDDTHHMMSSZ`. Every `--apply` takes a backup, including `--no-mv`. Backups are plain copies (no hardlinks).
- **Exit codes:** 0 ok; 1 error; 2 usage; 3 plan blocked by a live session; 4 plan blocked by conflicts. `--json` includes `blocked: [{code, detail}]`. `--apply` without a TTY and without `--yes` fails with exit 2.
- **Paths:** FROM and TO are made absolute and symlinks resolved. If TO is an existing directory, refuse (no `mv`-style move-into). Case-only renames on case-insensitive APFS are supported (rename via a temp name; the collision check compares case-insensitively there).
- **`install-skill --scope project`:** relative to the git root if inside a repo, else the current directory.
- **`--delete-source`:** removed from v1. The old slug dir is always kept as part of the backup, and `restore` brings it back. *(Superseded by 2026-12-06-remove-source-slug-dirs-design.md: directory moves now remove the old slug dir after verifying the copy; the backup still holds it and `restore` brings it back.)*

### Session-level mode (in v1, per user decision)

> **Superseded by `2026-12-03-explicit-flags-design.md`:** `--pick` and positional FROM/TO are gone; session mode is `--session ID` (bare `--session` opens the picker on a terminal).

Triggered by `--session ID` (repeatable), `--grep RE` (case-insensitive match on a session's first user prompt) or `--pick` (interactive numbered list; requires a TTY, and `--json` plus `--pick` is rejected). Selectors combine as a union. It moves chosen sessions from FROM's project to TO's project; the folders themselves are not moved.

Author's calls:
- **Move, not copy.** Each chosen session (`<id>.jsonl` plus its sidecar directory `<id>/` if present) is copied into TO's slug dir with `cwd` rewritten, verified, then removed from FROM's slug dir. The backup keeps the originals, so `restore` undoes it. Combining with `--no-mv` is accepted and redundant; `--mv` is not a flag in v1.
- **Only root sessions** of FROM's slug dir are eligible; descendant-folder sessions are ignored (as in the Node tool).
- **TO must exist on disk** as a directory, otherwise the moved sessions would be orphaned: refuse.
- **State rewritten:** the chosen `.jsonl` files; `sessions/*.json` whose `sessionId` is chosen; `history.jsonl` entries whose `sessionId` is chosen get `project` rewritten (improves on the Node tool, which skipped history here). `~/.claude.json` is not changed, because FROM still exists; TO keeps its own entry, if any.
- **Guard:** only live sessions among the chosen ids block the move.
- **Collision:** a chosen id already present in TO's slug dir aborts the plan.
- Plan, `--apply`, `--yes`, `--json`, exit codes, backup and `restore` behave exactly as in directory mode.
- `list-sessions FROM` prints id, size, last-modified, message count and first prompt, to feed `--session` or `--grep`.

## Constraints

- Go 1.27.4 toolchain installed locally; target darwin and linux, amd64 and arm64.
- Stdlib only (`encoding/json`, `os`, `crypto/sha256`, `flag` or a small hand-rolled parser).
- Project automation uses **Just** (a `Justfile`), not Make.
- `just install`: standard system locations by default (`/usr/local/bin/claude-mv`); a `user` option installs to `$HOME/.local/bin` (path overridable) with no sudo. Recipes: `build`, `test`, `lint`, `install`, `uninstall`, `release` (cross-compile).
- `main.go` at the repo root produces `claude-mv`; logic lives in `internal/` packages (planning, slug and path, backup and restore, jsonl and json rewriting, process guard, skill templates).

## Approaches considered

- **A. CLI with plan-then-apply and `--json`, plus a hand-written skill file.** Simple, but the skill can drift from the binary.
- **B. A plus `install-skill` (chosen).** The binary carries its own skill text via `embed`, so they never drift. One extra subcommand.
- **C. MCP server mode.** Typed tool calls, but heavy, and a CLI with JSON output already serves Claude.

## Left to the builder

- Exact JSON schema field names (stable and documented in the README once chosen).
- Internal package boundaries and test layout.
- Whether to hand-roll flag parsing or use `flag` subcommands.
- Cross-device folder move implementation details (copy, verify, remove).
- Backup retention beyond "never auto-delete" (a `prune` command is a possible later addition).

## Testing

Table tests for slug and path rewriting; fixture `~/.claude` trees in temp dirs for end-to-end apply, restore, collision, live-session and crash-injection cases (kill between steps, then `restore`); a test that `~/.claude.json` unknown fields round-trip.
