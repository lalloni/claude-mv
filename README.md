# claude-mv

Rename or move a project folder without orphaning its Claude Code sessions.

Claude Code keys its per-project state by the folder's absolute path. Rename
`~/src/old` to `~/src/new` and `claude --resume` finds nothing: the sessions
live under a slug of the old path, `history.jsonl` and `~/.claude.json` still
name the old path, and the trust and tool settings are gone. `claude-mv` moves
the folder and rewrites all of that state, or moves selected sessions from one
project to another. It is a single static Go binary (stdlib only) for darwin
and linux, usable from a terminal and from inside Claude Code.

What it touches:

| Target | Change |
|---|---|
| `~/.claude/projects/<slug>/` for the folder and every descendant folder | copied to the new slug; `cwd` rewritten in `.jsonl` lines; other entries (`memory/`, sidecar dirs) copied |
| `~/.claude/history.jsonl` | `project` field rewritten |
| `~/.claude/sessions/*.json` | `cwd` rewritten |
| `~/.claude.json` `.projects` | keys re-keyed old path to new path (trust, allowed tools, MCP settings) |
| the folder itself | renamed (cross-device falls back to copy, verify, remove) |

The slug is the path with every character outside `[A-Za-z0-9]` replaced by
`-`. It is lossy, so descendants are matched by slug prefix and then confirmed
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
$ claude-mv ~/src/old ~/src/new
Plan: move Claude state from /Users/me/src/old to /Users/me/src/new
  /Users/me/src/old -> /Users/me/src/new  (1 session(s), 170 B)
The folder /Users/me/src/old will be moved to /Users/me/src/new.
Nothing changed. Re-run with --apply to perform it.
```

Apply it (prompts `Proceed? [y/N]` on a terminal; add `--yes` to skip):

```
$ claude-mv ~/src/old ~/src/new --apply
Applied. Backup: 20261201T020026Z
  project dirs written: 1, session files: 1
  rewrites: 1 cwd line(s), 0 history line(s), 0 run record(s), 0 .claude.json key(s)
  folder moved: true
Resume with: cd /Users/me/src/new && claude --resume
Undo with: claude-mv restore 20261201T020026Z
```

If you already renamed the folder yourself, migrate only the state:

```
claude-mv ~/src/old ~/src/new --no-mv --apply
```

Undo:

```
claude-mv backups
claude-mv restore            # latest apply
claude-mv restore 20261201T020026Z
```

FROM and TO are made absolute and symlinks are resolved. In directory mode TO
must not already exist and its parent must (with `--no-mv` these folder checks are skipped).
A FROM named like a subcommand (`restore`, `backups`, `list-sessions`,
`install-skill`, `version`, `help`) must be passed as `./name`.

## Commands and flags

| Command | What it does |
|---|---|
| `claude-mv FROM TO` | Print the plan; change nothing |
| `claude-mv FROM TO --apply` | Perform it (prompt on a TTY unless `--yes`) |
| `claude-mv restore [ID] [--force]` | Undo an apply from its backup (latest by default); moves the folder back too |
| `claude-mv backups` | List backups, newest first |
| `claude-mv list-sessions FROM` | Id, size, modified time, message count and first prompt of FROM's sessions |
| `claude-mv install-skill` | Install the Claude Code skill and slash command |
| `claude-mv version` / `help` | Version / usage |

Flags for `FROM TO`:

| Flag | Meaning |
|---|---|
| `--apply` | Perform the move. Without a TTY, requires `--yes` (exit 2 otherwise) |
| `--yes` | Skip the confirmation prompt |
| `--json` | One JSON document on stdout (see below); human text goes to stderr |
| `--no-mv` | Do not move the folder itself (state only) |
| `--session ID` | Session mode: move only this session (repeatable) |
| `--grep RE` | Session mode: sessions whose first prompt matches RE (case-insensitive) |
| `--pick` | Session mode: choose from a numbered list; needs a TTY, cannot combine with `--json` |
| `--claude-dir DIR` | Claude config directory (default `~/.claude`) |
| `--claude-json FILE` | Claude state file (default `~/.claude.json`) |

`--claude-dir`, `--claude-json` and `--json` are accepted by `restore`,
`backups` and `list-sessions` too. `restore` also takes `--force`.
`install-skill` takes `--scope user|project` (default `user`), `--dir PATH`
and `--json`. Flags may appear before or after the positional arguments.

## Session-level mode

`--session`, `--grep` or `--pick` (combined as a union) move chosen sessions
from FROM's project to TO's project; the folders themselves are not moved.

```
claude-mv list-sessions ~/src/a
claude-mv ~/src/a ~/src/b --session 3f2a... --session 91bc... --apply
claude-mv ~/src/a ~/src/b --grep 'release notes' --apply
claude-mv ~/src/a ~/src/b --pick --apply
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

## Exit codes

| Code | Meaning |
|---|---|
| 0 | Success (also: plan printed, or you answered no at the prompt) |
| 1 | Error (including restore refusing because files changed, and `.claude.json` changing during the apply; nothing was changed, retry) |
| 2 | Usage error or invalid plan (including TO already exists and `ps` unavailable) |
| 3 | Blocked by a live Claude session |
| 4 | Blocked by conflicts |

With `--json`, stdout carries exactly one JSON document. A blocked plan also
prints the plan JSON (with `blocked` filled in) and exits 3, 4 or 2.

## JSON output

Plan (`claude-mv FROM TO --json`, also printed for blocked plans):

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

Apply result (`--apply --yes --json`):

| Field | Meaning |
|---|---|
| `backup_id` | Id for `claude-mv restore` |
| `slug_dirs` | Destination project dirs written |
| `session_files_written` | `.jsonl` files written into them |
| `cwd_rewrites` | `.jsonl` lines whose `cwd` changed |
| `history_rewrites` | `history.jsonl` lines whose `project` changed |
| `run_record_rewrites` | `sessions/*.json` files whose `cwd` changed |
| `key_moves` | `.claude.json` keys re-keyed (a number here, an array in the plan) |
| `folder_moved` | bool |
| `resume_hint` | Shell command to resume, e.g. `cd /new/path && claude --resume` |

Other documents: `backups --json` is an array of `{id, created, mode, applied,
entries, folder_move: {from, to} | null}`; `list-sessions --json` is an array
of `{id, size, modified, messages, first_prompt}`; `restore --json` is
`{"restored": ID}`; `install-skill --json` is `{"written": [paths]}`.

## Safety model

- **Backup.** Before any write, every file the apply will modify or replace is
  copied (plain copies, with a manifest of sizes and sha256) to
  `~/.claude/.claude-mv/backups/<UTC timestamp>/`. Backups are never deleted
  automatically. Every `--apply` takes one, including `--no-mv`.
- **Atomic writes.** Rewritten files go to a temp file in the same directory,
  are fsynced, then renamed over the original.
- **Order of operations.** Backup, copy session stores, rewrite state files,
  rename the folder last. A failure before the rename leaves the original
  folder untouched. If a later step fails, the apply rolls back and reports.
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
  FROM. A running Claude with no `sessions/` entry cannot be detected. If `ps`
  cannot run, the plan is refused (exit 2, code `invalid`). Moving the folder
  a session is currently working in is blocked (exit 3) by design: the tool
  prints the `--apply` command to run in a separate terminal after quitting
  Claude.
- **Rollback.** If an apply fails midway, rollback of `~/.claude.json` and
  `history.jsonl` is logical: it undoes only what claude-mv changed and keeps
  edits other Claude windows made in the meantime.
- **`restore`.** Verifies against the manifest and puts everything back,
  moving the folder back too. It refuses (exit 1, listing the paths) if files
  changed since the apply, unless `--force`; `~/.claude.json` is exempt from
  that check because live Claude windows rewrite it constantly. After a hard
  crash (SIGKILL, power loss) run `claude-mv restore` yourself: it
  byte-restores `~/.claude.json` and `history.jsonl` from the backup, which
  can discard edits made after the crash.

### Known limitations

- An append to `history.jsonl` landing in the final instants before the
  apply's rename can still be lost (documented residual race).
- Backup ids are per-second; two applies in the same second collide and the
  second is refused with a clear error. Retry.
- Paths whose slug exceeds 200 characters are refused as unsupported.
- Session mode requires TO to exist as a directory.
- Symlinks inside session trees are preserved, not followed.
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

1. Run `claude-mv FROM TO --json` and summarize the plan.
2. On exit 3 (the usual case when renaming the folder you are working in), not
   apply, and instead print the exact `claude-mv FROM TO --apply` command for
   you to run in a separate terminal after quitting Claude.
3. On exit 2 or 4, explain and stop.
4. On exit 0, ask you to confirm, then run `claude-mv FROM TO --apply --yes
   --json` and report the backup id and resume hint.

It never uses `--pick` (no TTY), and uses `--force` on restore only after you
have reviewed the changed paths.

## Development

```
just build      # ./claude-mv, version from git describe
just test       # go test ./...
just lint       # go vet + gofmt check
just smoke      # build, then scripts/smoke.sh against a fake HOME
just release    # dist/claude-mv-{darwin,linux}-{amd64,arm64}
just install [user] / uninstall [user]
```

`just smoke` runs the real binary against a temp-dir HOME (it never touches
the real one): plan leaves the tree identical, `--apply --yes --json` moves the
folder and rewrites state (the sibling-prefix project stays untouched),
`restore` returns the tree identical to a pre-apply snapshot, then a session
move, its restore, and `install-skill --dir`.

Layout:

```
main.go                entry point
internal/cli           flags, commands, output, --pick
internal/plan          plan building, conflicts, blockers
internal/apply         apply, rollback, history/.claude.json/session rewrites
internal/backup        backup, manifest, restore
internal/claudestate   layout and readers for ~/.claude
internal/guard         live-session detection
internal/jsonedit      atomic writes, byte-preserving JSON edits
internal/slug          slug and path rewriting
internal/skill         embedded skill and slash-command templates
scripts/smoke.sh       real-binary smoke test
```

Design notes: `docs/superpowers/specs/2026-11-30-claude-mv-design.md`.

License: TBD
