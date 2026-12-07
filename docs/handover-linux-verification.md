# Handover: verify claude-mv on Linux

Audience: a Claude Code session (or person) on a **Linux box** picking this up cold. Everything so far was built and verified on **macOS (arm64, APFS)**; Linux was only **cross-compiled** (`CGO_ENABLED=0`, linux amd64/arm64). Your job is to find out what is different on Linux, report it, and fix only what is clearly broken.

Code state at handover: branch `main`, last code commit `7e783ba` (this doc is committed on top of it). The repo has **no git remote**; it reaches you as a bundle or tarball (see "Getting the repo").

## What claude-mv is

A single static Go binary that moves/renames a project folder and migrates its Claude Code state so `claude --resume` keeps working: `~/.claude/projects/<slug>/` session stores, `history.jsonl`, `sessions/<pid>.json`, and `~/.claude.json` project keys. Also moves chosen sessions between projects. It plans first, applies with a backup, rolls back automatically on failure, can `restore`, and has fuzzy pickers (fzf Go library) for missing parameters. Read, in this order: `README.md`, then `docs/superpowers/specs/` (four design docs, newest last: core design, picker, explicit flags, remove-source-folders; later ones supersede parts of earlier ones, noted inline).

Surface (all parameters are flags; positionals and `--pick` were removed):
`claude-mv [--from-dir DIR] [--to-dir DIR] [--session [ID]]... [--grep RE] [--no-mv] [--apply] [--yes] [--json]`, plus `list-sessions`, `restore [--backup [ID]] [--force]`, `backups`, `install-skill`, `version`. The subcommand comes first. Exit codes: 0 ok, 1 error, 2 usage/invalid, 3 blocked by a live Claude session, 4 blocked by conflicts.

## Prerequisites on the Linux box

- Go 1.27 (see `go.mod`), `just`, `git`, `rsync` not required.
- `ps` from procps (`procps-ng`): the live-session guard shells out to `ps -o lstart=`. Containers often lack it; then planning refuses by design (exit 2, "live-session detection unavailable"). Install `procps`.
- A working pty (`/dev/ptmx`) for the terminal tests. Run as a **non-root** user (some tests use `chmod 000` and skip as root).
- Optional but valuable: a real Claude Code install on that box, to compare real recorded data (below).
- No fzf binary needed (it is a Go library). `just` is the build tool; there is no Makefile on purpose.

## Getting the repo

On the macOS box (run by a human or the other session): `cd ~/projects/claude-mv && git bundle create /tmp/claude-mv.bundle --all`, copy the file over, then on Linux `git clone claude-mv.bundle claude-mv && cd claude-mv && git checkout main`. A tarball of the working tree also works (exclude `.superpowers/` and `claude-mv` binaries, which are git-ignored).

## Verification checklist (do in this order, report each)

1. **Build and unit tests:** `just test` (the apply suite takes ~1.5 min), `just lint`, `just release` (4 targets, `CGO_ENABLED=0`; `dist/` is git-ignored). Expect all green. Record any failure with the exact output.
2. **Smoke:** `just smoke` must print `SMOKE OK`. It builds the binary, uses a fake HOME in a temp dir and never touches the real `~/.claude`.
3. **Terminal tests that only ever ran on macOS** (highest risk): `go test ./ ./internal/picker -count=1 -v` and read the output. They use `github.com/creack/pty` and answer fzf's `ESC[6n` cursor query. The termios probes are in `main_termios_linux_test.go` and `internal/picker/termios_linux_test.go` (Linux flavour of the macOS `*_bsd_test.go` files); they have **never run**. Check that nothing is skipped silently, that the terminal is restored after cancel, and run twice for flakiness (`-count=2`). If a pty test hangs, the likely cause is the cursor-query reply or a different termios flag set.
4. **Case-sensitive filesystem behavior:** on Linux the default filesystem is case-sensitive, so `TestCaseSensitiveSlugChangeRemovesOldDir` should RUN (not skip) and pass, while the macOS case-insensitive tests (`TestCaseOnlyRenameKeepsDirectory`, `TestApplyCaseOnlyRename`) should skip. Confirm exactly that in `go test ./internal/apply -run 'CaseSensitive|CaseOnly' -v`.
5. **Source-unchanged proof uses ctime/inode:** `srcStat` in `internal/apply` reads ctime through `syscall.Stat_t` (field `Ctim` on Linux, `Ctimespec` on macOS, found by reflection) and falls back to size+mtime otherwise. Verify on Linux that the ctime/inode path is actually active (not the fallback): see `TestStatOfRecordsInodeAndCtime`, and `TestReplacedFileSameSizeAndMtimeIsKept` must pass. Also confirm a plain untouched directory move is NOT spuriously kept (smoke covers a move; also try one with a few hundred MB if you can).
6. **THE IMPORTANT ONE, real data on Linux — the live-session guard:** the guard decides whether a Claude session is live by comparing the `procStart` that Claude Code records in `~/.claude/sessions/<pid>.json` with `TZ=UTC LC_ALL=C LANG=C ps -o lstart= -p <pid>` (whitespace-normalized string compare). On macOS Claude records UTC in the format `Mon Nov 30 21:10:41 2026`; the first version of this guard compared that against local time and silently never detected a live session on a non-UTC machine (found late, because every test used fakes). **Never assume Linux matches.** With a real Claude Code session running on the Linux box: `jq '{pid,sessionId,procStart,pidDomain}' ~/.claude/sessions/<pid>.json` vs `TZ=UTC LC_ALL=C ps -o lstart= -p <pid>`. They must be identical strings (apart from whitespace). Do it for 2 sessions and under two `TZ` settings. Then run, read-only, a session-mode plan for that live session: `claude-mv --from-dir <its cwd> --to-dir <some existing dir> --session <sessionId> --json; echo $?` must exit **3** with a `live_session` blocker. If the formats differ (for example Claude uses `/proc` start times or a different clock on Linux), the guard is non-functional there: stop and report, do not "fix" blindly.
7. **Slug rule on real data:** `~/.claude/projects/<slug>`: slug = absolute path with every character outside `[A-Za-z0-9]` replaced by `-` (an emoji becomes `--`). Confirm against the real directory names on the Linux box (paths with `.`, `_`, spaces, non-ASCII), and that `claude-mv list-sessions --from-dir <path>` finds the sessions of a project whose real path contains such characters. Also check how Claude on Linux records `cwd` in `.jsonl` lines (same field) and whether any other Claude-maintained file references project paths that this tool does not rewrite.
8. **Platform details:** `os.Rename` across filesystems (`/tmp` often a tmpfs on Linux; the tool refuses cross-device folder moves with a clear message and `--no-mv` as the escape: test it), `/tmp` is not a symlink on Linux (a macOS-only slug pitfall), `flock` on `<claude-dir>/.claude-mv/backups/.lock` works (two concurrent applies: the second is refused), file mode/umask of backups (dirs 0700, manifests 0600), `ps` absent -> exit 2 with the documented message.
9. **Install check:** `just install user` (to `~/.local/bin`) and `just uninstall user`; `just bindir=/tmp/x install user` form.

## Rules of engagement

- **Never** run `--apply` against the real `~/.claude` of a box with live work unless you made a copy and understand the plan. Use fixture HOMEs (`mktemp -d`; set `HOME` and pass `--claude-dir`/`--claude-json`), like `scripts/smoke.sh` does.
- Never use `restore --force` as cleanup: it discards sessions written after a move.
- The project uses `just`, not `make`. Commits: small, conventional (`fix:`, `docs:`, `test:`).
- Lessons from this project: tests with fakes hid **two real bugs** (a terminal check treating `/dev/null` as a tty; the UTC-vs-local guard bug). Verify claims against the **real binary, real processes and real Claude data**; mutation-test any new guard (break the code in a temp copy and watch the test fail).
- Make code changes only for clearly broken Linux behavior, test-first, on a branch; do not redesign. If you find a data-safety problem (anything that could delete or mis-migrate sessions), stop and report before changing code.

## Report back (paste this table, filled in)

| Item | Result (pass/fail/skip + why) | Notes / output excerpt |
|---|---|---|
| 1 build, tests, lint, release | | |
| 2 smoke | | |
| 3 pty/terminal tests (x2) | | |
| 4 case-sensitive test ran | | |
| 5 ctime/inode path active | | |
| 6 guard vs real Claude data (format identical? plan exit 3?) | | |
| 7 slug rule + cwd on real data | | |
| 8 cross-device, lock, modes, no-ps | | |
| 9 install/uninstall | | |

Include the Linux distro and kernel, `go version`, `ps --version`, filesystem type of `$HOME` and `/tmp`, and the Claude Code version used for item 6.

## Known and deferred (do not "fix" these, they are decisions)

- A Claude window with an **already-open** session file can still lose a write in a ~1 microsecond window between the final "source unchanged" check and the folder removal (rename-aside was judged marginal).
- An unreadable file inside an old session folder makes a move roll back safely (exit 1) instead of keeping the folder with a warning.
- Folders left behind by earlier versions are not cleaned up automatically; the README has a safe manual procedure.
- Backups stay marked "applied" after a restore; plain `restore` without `--backup` picks the newest one (non-interactive) — Claude's skill text therefore always uses an explicit `--backup ID`.
- `-h` on the default command prints the full usage; explicit `--backup ID` prints no `BACKUP:` echo; a few hint texts omit a custom `--claude-dir`.
- Windows is out of scope (`syscall.Flock`).
- macOS-only verification so far: the interactive pickers were exercised under real ptys on macOS only; no human-driven session on Linux has happened. If you can, do one manual pass using the README's manual checklist ("Interactive pickers" section).
