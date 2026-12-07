# claude-mv

Rename or move a project folder without orphaning its Claude Code sessions.

Claude Code keys its per-project state by the folder's absolute path. Rename
`~/src/old` to `~/src/new` and `claude --resume` finds nothing: the sessions
live under a slug of the old path, `history.jsonl` and `~/.claude.json` still
name the old path, and the trust and tool settings are gone. `claude-mv` moves
the folder and rewrites all of that state, or moves selected sessions from one
project to another. It is a single static Go binary for darwin
and linux, usable from a terminal and from inside Claude Code. Every parameter is a
flag; on a terminal, a flag you leave out or write without a value is chosen
with a fuzzy picker (see [Interactive pickers](#interactive-pickers)).

What it touches:

| Target | Change |
|---|---|
| `~/.claude/projects/<slug>/` for the folder and every descendant folder | copied to the new slug; `cwd` rewritten in `.jsonl` lines; other entries (`memory/`, sidecar dirs) copied; then the old slug dirs are removed once verified (see [Safety model](#safety-model)) |
| `~/.claude/history.jsonl` | `project` field rewritten |
| `~/.claude/sessions/*.json` | `cwd` rewritten |
| `~/.claude.json` `.projects` | keys re-keyed old path to new path (trust, allowed tools, MCP settings) |
| the folder itself | renamed with `rename(2)`; a cross-device move is refused cleanly (the apply rolls back; move the folder yourself, then run with `--no-mv`) |

The slug is the path with every character outside `[A-Za-z0-9]` replaced by
`-` (per UTF-16 code unit, as Claude Code does, so an emoji becomes `--`). It is lossy, so descendants are matched by slug prefix and then confirmed
from the real `cwd` inside their sessions. A sibling such as `~/src/old-tool`
is never touched when you move `~/src/old`. Only the `cwd` / `project` fields
are rewritten; paths inside message content are left alone.

## Install

Requires Go and [just](https://github.com/casey/just).

```
just install                   # /usr/local/bin/claude-mv (may need sudo)
just install user              # ~/.local/bin/claude-mv, no sudo
just prefix=/opt install       # /opt/bin/claude-mv
just bindir=/tmp/x install user   # exact directory; overrides prefix and mode
just uninstall [user]          # same location rules as install
```

Variables go before the recipe name. Make sure the install directory is on
`PATH`. `claude-mv version` prints the version.

## Quick start

Planning is the default and changes nothing:

```
$ claude-mv --from-dir ~/src/old --to-dir ~/src/new
Plan: move Claude state from /Users/me/src/old to /Users/me/src/new
  /Users/me/src/old -> /Users/me/src/new  (1 session(s), 170 B)
The folder /Users/me/src/old will be moved to /Users/me/src/new.
Nothing changed. Re-run with --apply to perform it.
```

Apply it (prompts `Proceed? [y/N]` on a terminal; add `--yes` to skip):

```
$ claude-mv --from-dir ~/src/old --to-dir ~/src/new --apply
Applied. Backup: 20261201T020026Z
  project dirs written: 1, session files: 1
  rewrites: 1 cwd line(s), 0 history line(s), 0 run record(s), 0 .claude.json key(s)
  folder moved: true
Resume with: cd /Users/me/src/new && claude --resume
Undo with: claude-mv restore --backup 20261201T020026Z
```

If you already renamed the folder yourself, migrate only the state:

```
claude-mv --from-dir ~/src/old --to-dir ~/src/new --no-mv --apply
```

Undo:

```
claude-mv backups
claude-mv restore            # picker on a terminal; otherwise the latest apply
claude-mv restore --backup   # no value: always the picker (terminal only)
claude-mv restore --backup 20261201T020026Z
```

`--from-dir` and `--to-dir` are made absolute, symlinks are resolved, and each existing
component takes the name stored on disk (so `~/w/gamma` typed for the real
`~/w/Gamma`, or a differently normalized accented name, finds the project).
If a directory-mode plan finds no Claude state at all, it warns ("no Claude
state found for FROM; this only moves the folder"); check the paths. In directory mode TO
must not already exist and its parent must (with `--no-mv` these folder checks are skipped).

## Commands and flags

| Command | What it does |
|---|---|
| `claude-mv --from-dir DIR --to-dir DIR` | Print the plan; change nothing. A missing or bare `--from-dir`/`--to-dir` opens a picker on a terminal and is a usage error otherwise |
| `claude-mv --from-dir DIR --to-dir DIR --apply` | Perform it (prompt on a TTY unless `--yes`) |
| `claude-mv restore [--backup [ID]] [--force]` | Undo an apply from its backup; moves the folder back too. Without `--backup`: a backup picker on a terminal, the latest backup otherwise or with `--json`. Bare `--backup`: the picker on a terminal, usage error otherwise |
| `claude-mv backups` | List backups, newest first |
| `claude-mv list-sessions [--from-dir [DIR]]` | Id, size, modified time, message count and title (or the first prompt when a session has no title) of the folder's sessions; the first prompt itself is in `--json` only. A missing or bare `--from-dir` opens the project picker on a terminal |
| `claude-mv install-skill` | Install the Claude Code skill and slash command |
| `claude-mv version` / `help` | Version / usage |

The subcommand must be the first argument: `claude-mv list-sessions --from-dir DIR --json`
works, `claude-mv --json list-sessions` is a usage error (hint: `put the subcommand
first: claude-mv list-sessions [flags]`). `list-sessions` without `--from-dir`
exits 2 when there is no terminal. `claude-mv -h` and
`claude-mv COMMAND -h` (or `--help`) print the usage of that command to stdout
and exit 0.

Flags of the move command (`claude-mv [flags]`):

| Flag | Meaning |
|---|---|
| `--from-dir [DIR]` | Project folder to move from. Bare or missing: project picker (terminal only) |
| `--to-dir [DIR]` | Destination. Bare or missing: project picker in session mode, a text prompt in directory mode (terminal only) |
| `--session [ID]` | Session mode: move only this session (repeatable). Bare: multi-select of the folder's sessions (terminal only). Absent: the whole folder moves |
| `--grep RE` | Session mode: sessions whose first prompt matches RE (case-insensitive); combines with `--session` as a union |
| `--apply` | Perform the move. Without a TTY, requires `--yes` (exit 2 otherwise) |
| `--yes` | Skip the confirmation prompt |
| `--no-mv` | Do not move the folder itself (state only) |
| `--json` | One JSON document on stdout (see below); human text goes to stderr |
| `--claude-dir DIR` | Claude config directory (default `~/.claude`) |
| `--claude-json FILE` | Claude state file (default `~/.claude.json`) |

`--claude-dir`, `--claude-json` and `--json` are accepted by `restore`,
`backups` and `list-sessions` too. `restore` also takes `--backup [ID]` and
`--force`. `install-skill` takes `--scope user|project` (default `user`),
`--dir PATH` and `--json`. Flags may appear in any order, as `--flag value` or
`--flag=value`; each flag except `--session` may appear only once. A value that
starts with `-` must be written `--flag=value` (otherwise the flag is taken as
bare, and the next `-...` as a flag); the `--` terminator is not supported.
There are no positional arguments.

## Session-level mode

`--session` and `--grep` (combined as a union) move chosen sessions from
`--from-dir`'s project to `--to-dir`'s project; the folders themselves are not
moved. Without either flag the whole folder moves.

```
claude-mv list-sessions --from-dir ~/src/a
claude-mv --from-dir ~/src/a --to-dir ~/src/b --session 3f2a... --session 91bc... --apply
claude-mv --from-dir ~/src/a --to-dir ~/src/b --grep 'release notes' --apply
claude-mv --from-dir ~/src/a --to-dir ~/src/b --session --apply   # terminal: pick the sessions
```

- It moves rather than copies: each session's `<id>.jsonl` and its sidecar
  directory `<id>/` are copied into TO's slug dir with `cwd` rewritten,
  verified, then removed from FROM's. The backup keeps the originals.
- TO must already exist as a directory.
- Only top-level sessions of FROM's project are eligible, not those of
  descendant folders.
- Also rewritten: `sessions/*.json` and `history.jsonl` entries of the chosen
  ids. `~/.claude.json` is not changed.
- Only live sessions among the chosen ids block the move. A chosen id already
  present in TO's project is a conflict.

## Interactive pickers

A flag that is missing (`--from-dir`, `--to-dir`) or bare (written without a
value: `--from-dir`, `--to-dir`, `--session`, `--backup`) opens the matching
fuzzy picker in a terminal (the [fzf](https://github.com/junegunn/fzf)
library, so the usual fzf keys apply: type to filter, Up/Down or
Ctrl-J/Ctrl-K to move, Tab to select in multi-select, Enter to confirm,
Esc/Ctrl-C to cancel). A missing `--session` never opens the session picker:
absent means the whole folder; only a bare `--session` does.

| Flag | Picker |
|---|---|
| missing or bare `--from-dir` (move command, `list-sessions`, bare `claude-mv`) | project picker |
| bare `--session` | multi-select of the folder's sessions |
| missing or bare `--to-dir` in session mode | project picker (the from folder excluded; `?` and `missing` projects are not offered, since the folder must exist) |
| missing or bare `--to-dir` in directory mode | a text prompt (`~` is expanded) |
| `--backup` absent or bare, for `restore` | backup picker, all backups, newest first (absent only: the latest backup when there is no terminal or with `--json`) |

When several are open the order is from folder, then the sessions, then the
destination. An explicit value (`--backup ID`, `--from-dir DIR`) is never
interactive.

- **When it opens.** Only when stdin and stderr are both terminals and
  `--json` is not set. A piped stdout does not suppress it. Otherwise a
  missing or bare flag is the usual usage error (exit 2) naming the flag;
  `restore` without `--backup` restores the latest backup, as before, while a
  bare `--backup` without a terminal is exit 2.
- **Cancel.** In a picker, Esc, Ctrl-C, Ctrl-D or an empty selection prints
  `Aborted.` to stderr, exits 0 and changes nothing. At the plain-text TO
  prompt (directory mode) only EOF (Ctrl-D) or an empty line does that;
  Ctrl-C there is an ordinary SIGINT and kills the process.
- **Echo.** The chosen value is echoed to stderr (`FROM: ...`, `TO: ...`,
  `SESSIONS: id1,id2`, `BACKUP: ...`); stdout carries only the normal command output. Your
  `$FZF_DEFAULT_OPTS` is deliberately ignored.
- **Titles.** Sessions are labelled by, in order: the name set with
  `/rename`, the AI-generated title, the first prompt. They are read from the
  tail of the session file (bounded), so listing stays cheap; `list-sessions`
  still counts messages exactly. The search matches the visible text.
- **Project list.** The real path comes from the sessions' `cwd` (the same rule
  the planner uses). A `missing` marker means the folder is gone from disk; `?`
  means the path could not be recovered (the slug is shown): `list-sessions` works for it, a `missing` project is a valid move FROM (the folder was already moved; use `--no-mv`), but a `?` project is refused as FROM or TO with `path unknown for project <slug>; pass --from-dir explicitly` (or `--to-dir`). Slugs that share a
  path are merged. Newest activity first.
- **Preview.** The project preview (newest 10 session titles) is computed for
  the highlighted project only. Session and backup previews are static.

### Behavior changes

- `--apply` without `--yes` when stdin is not a terminal (for example
  `</dev/null`) now exits 2 with "needs an interactive terminal or --yes". It
  used to print the plan, read EOF and exit 0 with `Aborted.`.
- Every parameter is now a flag. Positional FROM/TO (`claude-mv FROM TO`),
  `list-sessions FROM`, `restore ID` and `--pick` were removed and are usage
  errors (exit 2) with a hint: write `--from-dir`/`--to-dir`,
  `list-sessions --from-dir DIR`, `restore --backup ID`, and a bare `--session`
  instead of `--pick`. A folder named like a subcommand no longer needs `./`.
- A flag written without a value (a bare flag) now asks for a picker; without
  a terminal or with `--json` it is exit 2. Pass `--flag=value` for values
  starting with `-`.
- The subcommand must be the first argument.
- `claude-mv __preview` is an internal helper used by the project picker. It
  is recognised only in its exact helper form; anything else is a usage error
  like any other unexpected argument.

### Manual test checklist

The real picker cannot run headless in `just smoke` (the pty tests in
`internal/picker` and `main_pty_test.go` cover the library and the real binary). Use a throwaway `--claude-dir` /
`--claude-json` or a spare account, and check in a terminal:

- bare `claude-mv` (from folder, then the destination prompt)
- `claude-mv list-sessions --from-dir` (project picker, titles shown)
- `claude-mv --from-dir OLD --session x --to-dir` (destination picker, OLD excluded)
- `claude-mv --from-dir OLD --to-dir NEW --session` (Tab selects several, Enter confirms)
- `claude-mv restore --backup` (backup picker)
- cancel (Esc) at each step: `Aborted.`, exit 0, nothing changed
- never a picker: `claude-mv list-sessions </dev/null`, `claude-mv list-sessions --json`, and `claude-mv list-sessions 2>err.log`

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success (also: plan printed, or you answered no at the prompt) |
| 1 | Error: a failed or interrupted apply (rolled back, see stderr), a session that became live after the plan, another claude-mv running, `.claude.json` changed since the plan (retry), restore refusing |
| 2 | Usage error or invalid plan (including TO already exists and `ps` unavailable) |
| 3 | Blocked by a live Claude session |
| 4 | Blocked by conflicts |

With `--json`, stdout carries exactly one JSON document. A blocked plan also
prints the plan JSON (with `blocked` filled in) and exits 3, 4 or 2. A failed
apply prints `{"error": "...", "backup_id": "..."}` (`backup_id` is empty when
the failure came before the backup, i.e. nothing was changed) and exits 1.
Without a home directory (`HOME` unset), every command except `version`,
`help` and `install-skill --dir` needs both `--claude-dir` and `--claude-json`
(exit 2 otherwise).

## JSON output

Plan (`claude-mv --from-dir DIR --to-dir DIR --json`, also printed for blocked plans):

| Field | Type | Meaning |
|---|---|---|
| `mode` | string | `dir` or `sessions` |
| `from`, `to` | string | Normalized absolute paths |
| `move_folder` | bool | Whether the folder will be renamed |
| `pairs` | array | One per slug dir: `from`, `to`, `from_slug`, `to_slug`, `sessions`, `bytes`, `conflicts` (destination paths) |
| `session_ids` | array | Chosen session ids (session mode) |
| `key_moves` | array | `{from, to}` re-keys in `~/.claude.json` |
| `claude_json_sha256` | string | Hash of `~/.claude.json` at plan time (change check) |
| `blocked` | array | `{code, detail}`; codes `live_session`, `conflict`, `invalid` |
| `warnings` | array | Advisory strings (never blocking); `[]` when none. Also printed as `WARNING:` lines (on stderr with `--json`) |

Apply result (`--apply --yes --json`):

| Field | Meaning |
|---|---|
| `backup_id` | Id for `claude-mv restore --backup` |
| `slug_dirs` | Destination project dirs written |
| `session_files_written` | `.jsonl` files written into them |
| `cwd_rewrites` | `.jsonl` lines whose `cwd` changed |
| `history_rewrites` | `history.jsonl` lines whose `project` changed |
| `run_record_rewrites` | `sessions/*.json` files whose `cwd` changed |
| `key_moves` | `.claude.json` keys re-keyed (a number here, an array in the plan) |
| `folder_moved` | bool |
| `source_dirs_removed` | Old session folders (`~/.claude/projects/<old slug>`) removed after the move; directory mode only, `0` otherwise |
| `source_dirs_kept` | Array of `{slug, reason}` for old session folders that were kept (always present, `[]` when none) |
| `resume_hint` | Shell command to resume, e.g. `cd /new/path && claude --resume` |

Other documents: `backups --json` is an array of `{id, created, mode, applied,
entries, folder_move: {from, to} | null}`; `list-sessions --json` is an array
of `{id, size, modified, messages, first_prompt, title}`; `restore --json` is
`{"restored": ID}`; `install-skill --json` is `{"written": [paths]}`.

## Safety model

- **Backup.** Before any write, every file the apply will modify or replace is
  copied (plain copies, with a manifest of sizes and sha256) to
  `~/.claude/.claude-mv/backups/<UTC timestamp>/`. Backups are never deleted
  automatically. Every `--apply` takes one, including `--no-mv`.
- **Old session folders are removed after verification.** A directory move
  copies the sessions to the new slug dir, then removes each old one (the
  folder's and its descendants') so a moved project is listed once and moving
  back does not conflict. Each old folder is removed only after claude-mv
  checks that the new one holds everything in it (files byte-identical,
  `.jsonl` files by line counts since `cwd` was rewritten) and that it has not
  changed since it was copied. The backup keeps the originals and `restore`
  brings the old folders back. A folder that fails a check is kept and
  reported (`Kept old session folder <slug>: <reason>`, and
  `source_dirs_kept` in `--json`). Session mode moves only the chosen
  sessions out of the source project, which stays.
- **Atomic writes.** Rewritten files go to a temp file in the same directory,
  are fsynced, then renamed over the original.
- **Order of operations.** Backup, copy session stores, rewrite state files,
  rename the folder, verify, then remove the old session folders. A failure
  before the rename leaves the original folder untouched. If a later step
  fails, the apply rolls back and reports.
- **Collisions are refused, not merged.** If the destination slug dir has
  files that would be overwritten, or `~/.claude.json` already has a project
  for TO, the plan is blocked (exit 4) and lists them. Identical files are not
  conflicts; an empty destination dir is fine.
- **`~/.claude.json`.** Re-keying is byte-preserving: only the renamed key
  strings change; other fields, key order and whitespace stay identical. It is
  re-read just before replacing, and the apply aborts with nothing changed if
  it differs from the plan.
- **Live-session guard (best-effort).** A session counts as live when
  `~/.claude/sessions/<pid>.json` names a pid that is alive with a start time
  equal to `procStart` (read with `ps`, `LC_ALL=C`), and its `cwd` is inside
  FROM. The guard reads `procStart` as UTC (as Claude records it) and runs
  `ps` with `TZ=UTC`, so the machine's timezone does not matter. A running Claude with no `sessions/` entry cannot be detected. If `ps`
  cannot run, the plan is refused (exit 2, code `invalid`). Moving the folder
  a session is currently working in is blocked (exit 3) by design: the tool
  prints the `--apply` command to run in a separate terminal after quitting
  Claude.
- **Shared files are undone logically.** `~/.claude.json` and
  `history.jsonl` are written by every Claude window, during and after the
  apply. Before replacing either, claude-mv records in the backup manifest
  exactly what it changes (the re-keyed `.projects` keys; the rewritten
  history lines with their original bytes). Rollback and `restore` reverse
  only that on the current files: history lines appended since, new
  projects, trust or MCP settings added since all survive. A shared file the
  apply never wrote is left alone.
- **Rollback.** If an apply fails midway, it rolls back automatically
  (folder renamed back, created dirs removed, files restored, shared files
  undone logically) and says so; exit 1. If a shared file cannot be undone
  exactly, it is left as is and the message says to review, then run
  `claude-mv restore --backup ID --force`. If the rollback itself fails, the message
  says "rollback FAILED" and gives that command.
- **`restore`.** Verifies against the manifest and puts everything back,
  moving the folder back too, with the shared files undone logically as
  above, so a plain `claude-mv restore` works after normal Claude use. It
  refuses (exit 1, listing the paths) if other backed-up files changed since
  the apply, and it refuses if a shared file can no longer be undone exactly
  (for example `history.jsonl` was rewritten rather than appended to, or the
  moved `.projects` keys were edited). In both cases `--force` overrides:
  such a shared file is then restored byte-for-byte from the backup, which
  discards every change made to it since the apply, and restore prints a
  `WARNING:` line naming it. After a hard crash (SIGKILL, power loss) run
  `claude-mv restore`; the manifest's progress record makes that work. The
  exception is a kill during the removal of an old session folder: that
  folder is then partly removed and restore lists it as changed since the
  apply. When the only paths restore lists are old session folders
  (`~/.claude/projects/<slug>`) after such a crash, `--force` is safe: it
  recreates them from the backup.
- **Interrupts.** Ctrl-C, SIGTERM and SIGHUP during an apply do not kill it
  mid-step: it stops at the next step or file boundary, rolls back, prints
  "interrupted" with the backup id and exits 1 (an interrupt after the last
  step leaves the completed apply in place). During `restore` an interrupt
  is held until the restore finishes.
- **One at a time.** An apply or restore holds an exclusive lock on
  `~/.claude/.claude-mv/backups/.lock`; a second claude-mv refuses with
  "another claude-mv apply or restore is running" (exit 1).
- **Re-checked at apply time.** The live-session guard and the set of
  affected project dirs are checked again just before the backup, since a
  session may start while you read the `Proceed?` prompt.

### Known limitations

- An append to `history.jsonl` landing in the final instants before the
  apply's rename can still be lost (documented residual race).
- Backup ids are per-second; two applies in the same second collide and the
  second is refused with a clear error. Retry.
- Paths whose slug exceeds 200 characters are refused as unsupported.
- Session mode requires TO to exist as a directory.
- Symlinks inside session trees are preserved, not followed.
- Restoring an older backup of a chained sequence of moves (A to B, then B to
  C) fails with a `neither <From> nor <To> ... exists` error, because the
  later move superseded it. Restore the newer backup first.
- Old session folders left by earlier versions (which always kept them) are not
  cleaned up. Remove them by hand:
  1. Confirm that `claude-mv list-sessions --from-dir <new path>` shows the
     sessions.
  2. Work out the old slug: take the old absolute path (symlinks resolved,
     so `/tmp/x` is `/private/tmp/x` on macOS) and replace every character
     that is not an ASCII letter or digit with `-`. An accented letter
     becomes one `-`, and an emoji or other non-BMP character becomes `--`.
     Neither `list-sessions` nor the picker prints slugs; use
     `ls ~/.claude/projects` to compare.
  3. Before each deletion, confirm the folder is the right one with
     `claude-mv list-sessions --from-dir <old path>` (and
     `--from-dir <old path>/<sub>` for a descendant). A sibling project such
     as `<old path>-x` has the same slug as `<old path>/x`, so check before
     you delete.
  4. Run `rm -r ~/.claude/projects/<old slug>`, plus the slug of each
     descendant folder of the old path.

  Do not use `claude-mv restore` for this. Restore only undoes a move, and it
  undoes the whole move, never just a cleanup. Once the moved project has
  been used, restore refuses, and `--force` then discards the sessions
  written since the move.
- An old session folder is kept, with a warning line, when a safety check
  fails: it changed after the copy (for example a Claude window wrote to it)
  or the new folder is incomplete. A folder kept with the reason `source
  changed after copy` may hold newer content than the new folder. Copy any
  session or file you need into the new folder before deleting the old one.
  A `claude-mv restore` of that move resets the kept folder to its pre-move
  state, dropping lines written to it during the apply.
- An unreadable file inside an old session folder makes the move roll back
  safely (exit 1) rather than keeping that folder with a warning.
- A same-directory rename that only changes case on a case-insensitive
  filesystem has no old folder to remove and is not reported.
- Windows is unsupported.

## Using it from Claude Code

```
claude-mv install-skill                  # ~/.claude/skills/claude-mv/SKILL.md
                                         # ~/.claude/commands/claude-mv.md
claude-mv install-skill --scope project  # same, under <git root or cwd>/.claude
claude-mv install-skill --dir PATH       # same, under PATH
```

The skill is embedded in the binary and carries its version; re-running
overwrites it. Then ask Claude to rename a folder, or use `/claude-mv`. Claude
will:

1. Run `claude-mv --from-dir FROM --to-dir TO --json` and summarize the plan, including every
   blocker and warning.
2. On exit 3 (the usual case when renaming the folder you are working in), not
   apply, and instead print the exact `claude-mv --from-dir FROM --to-dir TO --apply` command
   for you to run in a separate terminal after quitting Claude (with the
   plan's session ids as repeated `--session ID` flags, never `--grep`, and
   quoted paths).
3. On exit 2 or 4, explain and stop.
4. On exit 0, ask you to confirm, then run `claude-mv --from-dir FROM --to-dir TO
   --apply --yes --json` and report the backup id and resume hint, plus every
   old session folder that was kept and why (Claude never deletes one itself).
5. On exit 1, re-plan and retry once if `.claude.json` changed meanwhile;
   if the rollback failed, show you the `restore --force` command and stop.

Claude has no terminal, so no picker can open for it: it always gives every
flag an explicit value (never a bare `--from-dir`, `--to-dir`, `--session` or
`--backup`) and uses `--force` on restore only after you have reviewed the
changed paths.

## Development

```
just build      # ./claude-mv, version from git describe
just test       # go test ./...
just lint       # go vet + gofmt check
just smoke      # build, then scripts/smoke.sh against a fake HOME
just release    # dist/claude-mv-{darwin,linux}-{amd64,arm64}, CGO_ENABLED=0
just install [user] / uninstall [user]
```

`just smoke` runs the real binary against a temp-dir HOME (it never touches
the real one): plan leaves the tree identical, `--apply --yes --json` moves the
folder and rewrites state (the sibling-prefix project stays untouched),
`restore` returns the tree identical to a pre-apply snapshot, the old
session folder is gone after a directory move and a move back works, then a
session move, its restore, `install-skill --dir`, and the non-interactive rules
(bare flags and the removed positional/`--pick` forms exit 2 without a
terminal, including with stdin and stderr on `/dev/null`).

Layout:

```
main.go                entry point
internal/cli           flags, commands, output, picker flows (choose.go)
internal/picker        Picker interface, fzf-backed implementation, test fake
internal/plan          plan building, conflicts, blockers
internal/apply         apply, rollback, history/.claude.json/session rewrites
internal/backup        backup, manifest, restore
internal/claudestate   layout and readers for ~/.claude, session titles, project list
internal/guard         live-session detection
internal/jsonedit      atomic writes, byte-preserving JSON edits
internal/slug          slug and path rewriting
internal/skill         embedded skill and slash-command templates
scripts/smoke.sh       real-binary smoke test
```

Dependencies: the fuzzy picker is the [fzf](https://github.com/junegunn/fzf)
Go library, pinned in `go.mod` and imported only by `internal/picker/fzf.go`.
It gives real fzf behavior without needing an `fzf` binary. Its Go API is
marked experimental upstream, hence the pin and the one-file isolation.
`github.com/creack/pty` is a test-only dependency (pty tests in
`internal/picker` and `main_pty_test.go`). Release builds stay `CGO_ENABLED=0` static binaries for
darwin and linux, amd64 and arm64. `golang.org/x/term` (terminal detection)
is the only other non-stdlib import.

The project preview runs claude-mv itself through a hidden internal
`__preview` subcommand (not a user command; it only reads titles under
`~/.claude/projects`). A binary-`fzf` or numbered-prompt fallback was approved
in case the library failed; the spike passed, so no fallback exists.

Design notes: `docs/superpowers/specs/2026-11-30-claude-mv-design.md` and
`docs/superpowers/specs/2026-12-01-interactive-picker-design.md`.

License: TBD
