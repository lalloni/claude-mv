# claude-mv — interactive fuzzy picker for missing parameters

Status: approved by the user 2026-12-01. Date: 2026-12-01. Extends `2026-11-30-claude-mv-design.md`.

## Intent and why

Today every command wants its arguments typed in full: `list-sessions` fails with "needs FROM", and a user with ~200 Claude projects (slugs are lossy, so `ls ~/.claude/projects` is unreadable) has to remember or look up absolute paths. The user wants an interactive fuzzy search that fills in a missing parameter, and wants the same help wherever a parameter can be missing, not only for `list-sessions`. The user also wants `list-sessions` to show session names, not only the first prompt.

## Decisions already made by the user

- The "standard library only" requirement from the first design is **removed**.
- Picker implementation: **the fzf Go library** (`github.com/junegunn/fzf`, option A), not a binary dependency, not another library.
- Scope: a shared picker used wherever a parameter can be missing, with session titles shown in listings.

## Goals

1. When a command is run in a terminal with a required selectable parameter missing, open a fuzzy finder to fill it in, then continue exactly as if the user had typed the value.
2. One shared picker with a small interface so the UI library can be swapped by changing one package.
3. `list-sessions` (and the pickers) show a human title per session: the AI title when present, else the first prompt.
4. Automation stays unchanged: with no terminal, or with `--json`, a missing parameter is still a usage error (exit 2), never a prompt.

## Non-goals

- Fuzzy search inside the plan, apply or restore output; only parameter filling.
- Picking free-form values: `TO` for a directory move is a new path and cannot be picked.
- A configuration file for picker options; no new environment variables except what the library needs.
- Windows support (unchanged).

## Anti-goals (failure even if it technically works)

- Any prompt appearing when stdin or stderr is not a terminal, or under `--json`, or when run by Claude through the skill (it would hang an automated run).
- The picker writing to stdout in a way that pollutes machine output.
- The fzf library calling `os.Exit`, leaving the terminal in raw mode, or installing signal handlers that outlive the pick and interfere with apply's own interrupt/rollback handling.
- A slow start: building the project list must not read whole multi-megabyte session files.

## Where the picker appears

> **Superseded by `2026-12-03-explicit-flags-design.md`:** pickers now open for a missing or bare `--from-dir`/`--to-dir` and a bare `--session`/`--backup`; the positional forms and `--pick` described below were removed.

| Command | Missing parameter | Picker |
|---|---|---|
| `list-sessions` | `FROM` | single-select project |
| `claude-mv` (plan/apply) | `FROM` | single-select project |
| `claude-mv FROM` | `TO` | session mode (`--session`/`--grep`/`--pick` given): single-select existing project, excluding FROM. Directory mode: plain one-line prompt `Move <FROM> to:` (supports `~`), because TO is a new path |
| `--pick` (session mode) | which sessions | multi-select sessions of FROM (replaces the numbered list; the flag name stays) |
| `restore` | backup id | single-select backup |

Rules for all of them:
- Triggered only when stdin and stderr are terminals **and** `--json` is not set. Otherwise: today's usage error, exit 2 (unchanged).
- Cancel (Esc/Ctrl-C/Ctrl-D) prints `Aborted.` to stderr and exits 0, as `--pick` does today.
- The chosen value is echoed to stderr (`FROM: /path`) so scrollback shows what was picked.
- `FROM` given but not matching any project is **not** a picker case; behavior unchanged.

## Item formats

- **Project** (from `~/.claude/projects/<slug>`): real path (recovered from the first `cwd` in its sessions; reuse `claudestate.FirstCwd`), session count, last-activity time, and a marker `missing` when the folder no longer exists on disk. Sorted by last activity, newest first. Fuzzy matching runs over the path (and the project basename). Projects whose real path cannot be recovered (no `cwd` in any session) show the raw slug and are marked `?`; they are selectable but flagged.
- **Session** (single or multi): short id, last-modified, message count, title. Title = AI title (the `aiTitle` field of `type:"ai-title"` lines in the session file) else first prompt, truncated for display; fuzzy matching runs over title + first prompt + id.
- **Backup**: id, mode (`dir`/`sessions`), `from -> to`, applied flag.
- Preview window (library feature): projects preview their newest 10 session titles; sessions preview the first prompt and last-modified; backups preview the manifest summary. Preview must not read whole session files either (see Performance).
- `claude-mv list-sessions` output (human and `--json`) gains the title: JSON adds a `title` field (additive, existing fields unchanged); the human table's last column becomes the title (falling back to the first prompt).

## Architecture

- New package `internal/picker`:
  - `type Item struct{ Value string; Display string; Search string; Preview string }`
  - `type Options struct{ Prompt string; Multi bool; Header string }`
  - `type Picker interface{ Pick(items []Item, opts Options) (selected []int, err error) }` where a cancel returns `ErrAborted`.
  - `NewFzf() Picker`: the only file importing `github.com/junegunn/fzf`, pinned to a single exact version, feeding items through the library's input channel and reading selections from its output channel; display, search and preview strings are separated with the library's delimiter/`--with-nth` options.
  - A fake picker for tests.
- `cli.Env` gains `Picker picker.Picker` (nil -> `picker.NewFzf()`) and the existing `IsTTY` governs triggering.
- New in `internal/claudestate`: `ListProjects(l Layout) ([]ProjectInfo, error)` with `ProjectInfo{Slug, Dir, Path string; PathKnown, Exists bool; Sessions int; LastActive time.Time}`, and `SessionInfo.Title string` populated by `ListSessions`.
- The CLI keeps all existing flag semantics; the picker only fills in values before the existing code runs (plan/apply/list/restore are untouched downstream).

## Resolved details (builder-check follow-ups; author's calls unless marked)

> **Superseded by `2026-12-03-explicit-flags-design.md`:** `--pick`, the positional FROM/TO flow and `restore [ID]` below no longer exist; the same pickers open for missing or bare flags.

- **Cost of session info.** `list-sessions` keeps its exact message count (an explicit command; the full parse stays). The picker and its preview use a cheap listing instead: file size, mtime, title, and first prompt read from the head of the file only; **no message count in the picker**. Add a light listing function next to the existing one; `list-sessions --json` stays additive (`title` only).
- **Title precedence.** A name the user set with `/rename` (if it is stored anywhere readable) beats the AI title, which beats the first prompt. The spike verifies where `/rename` names live on real data; if only live-session run records (`sessions/<pid>.json` `name`) hold them, use that source for live sessions only and document it.
- **"Terminal" for triggering** means stdin **and** stderr are terminals (the library draws on `/dev/tty`; the chosen value is echoed to stderr). A piped stdout does **not** suppress the picker, so `claude-mv list-sessions | less` still works. Fix the anti-goal wording accordingly. `Env.IsTTY` may need splitting per stream; the builder decides.
- **Flow when several things are missing:** FROM missing -> project picker (also when `--session`/`--grep`/`--pick` are given without FROM), then `--pick` -> session multi-select of that FROM, then TO missing -> picker (session mode) or text prompt (dir mode). Cancelling any step prints `Aborted.` and exits 0 without side effects.
- **`--pick` today already requires a terminal** (exit 2 otherwise) and is incompatible with `--json`, so nothing automated depends on the numbered list: the numbered list and `parseSelection` are **removed**, replaced by the multi-select picker. No fallback exists (the spike passed; see below).
- **Backup picker** lists all backups newest first (id, mode, from -> to, applied flag). There is no "restored" state to filter on.
- **Duplicate projects:** two slugs whose recovered real path is the same are shown as one item (session counts summed; the chosen value is the path, so downstream `FindAffected` behaves as today). `Exists` means `os.Stat` of the recovered path succeeds (symlinks followed). Sibling-prefix slugs stay separate items.
- **Fallback: not needed (spike passed), so it does not exist.** Original user decision (2026-12-01), kept for history, if the library spike had failed: fall back to option D: shell out to the installed `fzf` binary through the same `Picker` interface, and when `fzf` is not on PATH use a plain numbered prompt. The user approved this without asking again; report it clearly if it happens.

- **As built (differences from the plan above).**
  - `Item.Search` is shown after `Display` (fzf cannot hide it), so callers put the searchable text in `Display`; the search matches the visible text.
  - Project previews are lazy: `Options.PreviewCmd` is an argv prefix that fzf runs for the highlighted item with the base64-encoded `Value` appended; the CLI points it at claude-mv itself through the hidden internal `__preview project` subcommand (reads titles only). `PreviewCmd` is ignored (static `Item.Preview` used) when any argv element contains `{` or `}`, because fzf expands placeholders there. Session and backup previews stay static.
  - `Pick` with no items returns `ErrNoItems`; a cancel returns `ErrAborted`.
  - The library is configured with `ParseOptions(false, ...)`, so `$FZF_DEFAULT_OPTS` and `FZF_DEFAULT_OPTS_FILE` are ignored.

## Constraints

- The first design's "stdlib only" rule no longer applies; new dependencies are allowed but the fzf version is pinned exactly in `go.mod`, and the picker is the only package that imports it.
- `CGO_ENABLED=0` release builds for darwin/linux, amd64/arm64 must keep working (verify the fzf library and its terminal dependency compile without cgo on all four targets).
- Go 1.27 toolchain; Justfile (`just`) automation; no Makefile.
- Tests must not need a real terminal: the fake picker is injected through `cli.Env`.

## Performance

- Project listing reads at most the first few KB of one session file per project to find a `cwd` (stop at the first `cwd`); do not parse whole files. Target: listing 200+ projects in well under a second on a warm cache.
- Session titles: the `ai-title` line is near the end of the file in practice (verify); the builder must find a cheap way to obtain it (e.g. read the tail of the file) instead of parsing megabyte transcripts, and fall back to the first prompt when it is absent.

## Approaches considered

- **A. fzf Go library (chosen by the user).** Real fzf behavior (fuzzy syntax, multi-select, preview, keybindings); experimental API (pinned), about 8 direct dependencies.
- **B. `go-fuzzyfinder`.** Simpler, less maintained, weaker matching.
- **C. Own picker on `bubbletea` + `sahilm/fuzzy`.** Most control, most code to write and test.
- **D. Shell out to the `fzf` binary.** No compile-time dependency; needs fzf installed; needs a fallback.

## Left to the builder

- A first spike task proving the library works as assumed: items via the input channel, multi-select, preview window, UI on `/dev/tty` when stdout/stdin are redirected, clean terminal restore, no `os.Exit`, no leftover signal handlers after return. If the spike falsifies an assumption, report it before building further.
- Exact fzf option strings and key bindings; theming; preview command mechanism (the library may need an `--preview`-style command or precomputed text).
- How to obtain `ai-title` cheaply; whether a name set with `/rename` is stored in session files for ended sessions (verify on real data; if it is only in `sessions/<pid>.json` run records of live sessions, show it for live sessions only and say so in the README).
- Whether to colorize; help text wording; test layout.

## Testing

Table tests for project discovery (path recovery, missing-on-disk, unknown path, sibling-prefix projects, symlinks), title extraction (ai-title present/absent, tail read), CLI e2e with the fake picker (each row of the trigger table: picked value flows into the command; cancel exits 0 with `Aborted.`; no-TTY and `--json` still exit 2 and never call the picker), `list-sessions --json` additive `title`, release build for all four targets with `CGO_ENABLED=0`, and a manual smoke note in the README for the real picker (it cannot run headless).
