# claude-mv — explicit flags for every parameter (replaces positionals and `--pick`)

Status: approved by the user 2026-12-03. Date: 2026-12-03. Amends `2026-11-30-claude-mv-design.md` (commands) and `2026-12-01-interactive-picker-design.md` (where the pickers appear).

## Intent and why

The user found `claude-mv --pick` intuitive in effect but not in name, and finds positional `FROM TO` ambiguous once sessions are involved (`--session FROM TO` would take FROM as the session id). The user wants every parameter to be an explicit flag, and wants "a flag that is missing, or present without a value, opens the matching fuzzy picker for a human at a terminal, unless `--json`". The user explicitly said there are no existing habits or compatibility to protect: old forms can be removed.

## Decisions already made by the user

- Parameters become flags: `--from-dir`, `--to-dir`, `--session`.
- A missing or value-less flag opens the matching picker, but never with `--json` (and never without terminals).
- No backward compatibility: positionals and `--pick` are removed.

## Goals

1. Every command takes its parameters only as flags; no positional arguments anywhere (except none).
2. One uniform rule for pickers: parameter missing or given without a value -> picker (when interactive), otherwise usage error exit 2.
3. Remove the positional-vs-optional-value ambiguity, the "FROM named like a subcommand needs `./`" caveat, and the `--pick` flag.
4. Skill/command text and README describe only the new surface; Claude always passes explicit flags.

## Non-goals

- Changing exit codes, JSON shapes, planner/apply/backup behavior, picker UIs (they are reused as built).
- Short flag aliases.

## Anti-goals

- A picker opening under `--json`, without both terminals, or when Claude runs the command (unchanged rule).
- A missing `--session` opening the session picker: sessions are opt-in; absent `--session` means "move the whole folder".
- A value-less flag silently swallowing the next flag or a path as its value.

## New command surface

```
claude-mv [--from-dir DIR] [--to-dir DIR] [--session [ID]]... [--grep RE] [--no-mv]
          [--apply] [--yes] [--json] [--claude-dir DIR] [--claude-json FILE]
claude-mv list-sessions [--from-dir DIR] [--json] [--claude-dir DIR] [--claude-json FILE]
claude-mv restore [--backup [ID]] [--force] [--json] [--claude-dir DIR] [--claude-json FILE]
claude-mv backups [--json] [--claude-dir DIR] [--claude-json FILE]
claude-mv install-skill [--scope user|project] [--dir DIR] [--json]
claude-mv version | help
```
(`--claude-dir`/`--claude-json` are the existing common flags.)

### Rules (all author's calls unless the user said otherwise)
- **Positional arguments are an error** (usage, exit 2) with a one-line hint pointing to `--from-dir`/`--to-dir`/`--session`. `--pick` is an unknown flag (hint: "use --session without a value"). Because no positional FROM exists, the reserved-subcommand-name caveat disappears.
- **Value-less detection:** a value flag is *bare* when it is the last argument, or the next argument starts with `-`, or it is written with an empty value (`--to-dir=`). Otherwise the next argument is its value. A value that itself starts with `-` must use `--flag=value`. Applies to `--from-dir`, `--to-dir`, `--session`, `--backup`.
- **Missing or bare `--from-dir`** -> project picker (interactive) else exit 2 "needs --from-dir". **Missing or bare `--to-dir`** -> in session mode the existing-project picker (excluding FROM, no `?`/`missing` projects), in directory mode the one-line text prompt (TO is a new path). Cancel anywhere: `Aborted.`, exit 0, nothing changed.
- **`--session`:** repeatable; `--session ID` explicit (any non-empty string; the planner rejects unknown ids), `--session=ID` explicit; bare `--session` opens the multi-select session picker for FROM; mixing explicit ids and a bare `--session` takes the union. Presence of `--session` (bare or not) or `--grep` selects session mode. Absent -> directory mode (whole folder).
- **`--grep RE`** stays (non-interactive selector by first-prompt regex, still useful for scripts); union with `--session`.
- **`list-sessions`:** `--from-dir` missing/bare -> project picker, else usage error.
- **`restore`:** `--backup ID` selects explicitly; bare `--backup` -> backup picker (interactive) else exit 2; `--backup` absent: interactive -> backup picker; non-interactive or `--json` -> the latest backup, exactly as today (the skill relies on it).
- **Order when several are missing:** FROM -> sessions (if bare `--session`) -> TO, as built.
- **Generated commands** (the live-session follow-up hint printed on exit 3, README, skill text) use the new flags with shell quoting, e.g. `claude-mv --from-dir '<dir>' --to-dir '<dir>' --session <id> --apply`.
- **Parsing:** Go's `flag` package cannot express optional-value flags; implement a small custom parser in `internal/cli` (one table of flag specs per command: name, takes-value, repeatable, optional-value). Flags may appear in any order. Unknown flags and duplicate non-repeatable flags are usage errors (exit 2). `--help`/`-h` per command prints usage to stdout, exit 0 (unchanged).
- **Skill templates / slash command:** prefer explicit flags; update every command example, the `./name` caveat removal, the reserved-subcommand sentence removal, `argument-hint` (`--from-dir <DIR> --to-dir <DIR> [--session ID ...]`), the exit-3 hand-over command, and the rule that Claude must never leave a flag bare (bare means "open a picker", which only a human can answer).
- **Docs/spec upkeep:** README command table and examples, usage text, smoke script and all tests move to the new surface; the earlier spec files get a short "superseded by" note on the sections that describe positionals and `--pick`.

### Builder-check follow-ups (author's calls)
- **Every generated command moves to the new surface**, including the apply-failure hint (`restore --backup <id> --force`), the live-session hint, README and skill examples.
- **Dashes:** only the double-dash long form is accepted (`--flag`, `--flag=value`), plus `-h`/`--help`. A single-dash long flag such as `-session` is a usage error.
- **Boolean flags take no value:** `--json=false` and similar are usage errors; a boolean flag is either present or absent.
- **`install-skill`:** `--scope` and `--dir` need a value; bare is a usage error (exit 2). It has no pickers.
- **Duplicates:** a repeated non-repeatable flag is a usage error naming the flag.

## Constraints

- Go 1.27; fzf pinned as before; Justfile only; no behavior change in planner/apply/backup/restore engines.
- The hidden `__preview` helper keeps its exact 5-argument shape and is dispatched before the new parser, unchanged.
- `--json` outputs and exit codes are unchanged (additive changes none).
- Both terminals rule, `Aborted.` semantics, echo lines (`FROM:`, `TO:`, `SESSIONS:`, `BACKUP:`) unchanged.

## Approaches considered

- **A. Flags replace positionals, custom parser (chosen by the user's direction).** One uniform rule, no ambiguity, small parser to write and test.
- **B. Keep positionals and add flags.** Rejected by the user (no habits to protect) and it keeps the ambiguity.
- **C. Bare `--session` only (smaller change).** Solves the immediate request but leaves positional FROM/TO inconsistent with the new picker rule.

## Left to the builder

- The parser's internal structure and how usage text is generated; error message wording (keep the one-line hints specified above).
- Exact names for the internal flag-spec types; test layout.
- Whether `--help` text is generated from the same spec tables.

## Testing

Table tests for the parser (bare detection at end/before flag/empty `=`, values starting with `-` via `=`, repeatable `--session`, duplicates, unknown flags, positionals rejected with the hint, `--pick` hint, any flag order); e2e tests with the fake picker for every command and flag combination in the rules above (each missing/bare parameter opens exactly its picker once and in the documented order; `--json`/no-terminal cases never call the picker and exit 2; restore's non-interactive "latest" unchanged); skill tests assert the new commands and the bare-flag rule; smoke script and the real-binary pty tests migrated to the new surface; the live-session follow-up command is parsed back by the new parser in a round-trip test.
