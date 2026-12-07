# Explicit flags for every parameter — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace positional arguments and `--pick` with explicit flags (`--from-dir`, `--to-dir`, `--session [ID]`, `--backup [ID]`) where a missing or value-less flag opens the matching fuzzy picker for a human at a terminal (never with `--json` or without terminals).

**Architecture:** A small custom flag parser (`internal/cli/args.go`) with per-command flag-spec tables replaces the stdlib `flag` use in the CLI; each command (`runMove`, `runListSessions`, `runRestore`, `runBackups`, `runInstallSkill`) is migrated to it; the picker, planner, apply and backup engines are untouched. Generated commands, skill text, README, smoke and pty tests move to the new surface.

**Tech Stack:** Go 1.27 (existing deps only), Just.

**Spec:** `docs/superpowers/specs/2026-12-03-explicit-flags-design.md` (approved 2026-12-03); it amends `2026-11-30-claude-mv-design.md` and `2026-12-01-interactive-picker-design.md`.

## Global Constraints

- Every command takes parameters only as flags; positional arguments are a usage error (exit 2) with a one-line hint (`use --from-dir/--to-dir/--session`). `--pick` is an unknown flag with the hint `use --session without a value`. No short aliases; only `--long` and `--long=value`, plus `-h`/`--help`. Single-dash long flags are usage errors.
- **Bare detection** for value flags (`--from-dir`, `--to-dir`, `--session`, `--backup`): bare when it is the last argument, or the next argument starts with `-`, or it is written with an empty value (`--to-dir=`); otherwise the next argument is its value. A value starting with `-` must use `--flag=value`. Boolean flags (`--json`, `--apply`, `--yes`, `--no-mv`, `--force`) take no value (`--json=false` is a usage error). `--scope` and `--dir` of `install-skill` need a value (bare is a usage error). Duplicate non-repeatable flags are a usage error naming the flag; `--session` is repeatable.
- Pickers open only when stdin and stderr are terminals and `--json` is not set; otherwise a missing/bare picker flag is a usage error (exit 2) naming the flag. A missing `--session` NEVER opens the session picker (absent = whole folder); bare `--session` opens the multi-select for FROM; `--session`/`--grep` select session mode. Missing/bare `--from-dir` -> project picker; missing/bare `--to-dir` -> existing-project picker in session mode (excludes FROM, no `?`/`missing`), one-line text prompt in directory mode. Order: FROM -> sessions -> TO. Cancel: `Aborted.`, exit 0, nothing changed.
- `restore`: `--backup ID` explicit; bare `--backup` -> backup picker (interactive) else exit 2; `--backup` absent: interactive -> picker, non-interactive or `--json` -> the latest backup as today.
- Exit codes, JSON outputs, planner/apply/backup/restore engines, picker screens, echo lines (`FROM:`, `TO:`, `SESSIONS:`, `BACKUP:`) are unchanged. The hidden `__preview` helper (exact 5-argument shape) is dispatched before the new parser, unchanged.
- Every generated command (live-session follow-up on exit 3, apply-failure hint `restore --backup <id> --force`, README, skill text) uses the new flags with shell quoting and must parse back to the same request.
- Automation uses a `Justfile`. Tests never touch the real `~/.claude`.

## Review Focus

1. A bare flag must never swallow another flag or an unrelated word; values starting with `-` work only via `=`; flags may appear in any order.
2. Pickers never open under `--json`/without both terminals; a missing `--session` never opens the session picker; the three-step order FROM -> sessions -> TO holds and cancel at any step changes nothing.
3. Every generated command round-trips: printing it and re-parsing it yields the same request, for paths with spaces, quotes, `$`, backticks and leading `-` (which must use `=`).
4. Old forms fail helpfully (positional hint, `--pick` hint) and do not break `help`, `version`, `__preview` or the subcommand dispatch; a FROM named `restore` is now just a value.
5. Non-interactive `restore` without `--backup` still restores the latest backup; duplicates and unknown flags are usage errors with exit 2.

---

### Task 1: The flag parser (`internal/cli/args.go`)

**Files:**
- Create: `internal/cli/args.go`, `internal/cli/args_test.go`

**Interfaces:**
- Produces:
  - `type flagKind int` with `kindBool`, `kindValue` (needs a value), `kindOptValue` (bare allowed)
  - `type flagSpec struct{ Name string; Kind flagKind; Repeatable bool }`
  - `type parsedFlags struct{ ... }` with methods `Has(name string) bool`, `Bare(name string) bool` (present without value), `Value(name string) (string, bool)` (last explicit value), `Values(name string) []string` (explicit values in order), `Flag(name string) bool` (boolean present)
  - `type usageError struct{ Msg, Hint string }` with `Error() string`
  - `func parseFlags(specs []flagSpec, args []string) (*parsedFlags, error)`: positionals produce `*usageError{Msg: "unexpected argument %q", Hint: "use --from-dir/--to-dir/--session"}`; `--pick` produces the pick hint; `-h`/`--help` return a sentinel `errHelp`; unknown flag, single-dash long flag, boolean with `=value`, `kindValue` bare, duplicate non-repeatable all return `*usageError` naming the flag
  - `func commonSpecs() []flagSpec` (`--json`, `--claude-dir`, `--claude-json`)

- [ ] **Step 1: Write the failing tests** in `args_test.go` as table tests: `TestParseBareAtEnd`, `TestParseBareBeforeFlag`, `TestParseBareWithEmptyEquals`, `TestParseValueThenFlag`, `TestParseValueStartingWithDashNeedsEquals` (`--to-dir -x` makes `--to-dir` bare and `-x` an unknown flag error; `--to-dir=-x` is a value), `TestParseRepeatableSession` (explicit ids and a bare `--session` mixed: `Values` in order and `Bare` true), `TestParseDuplicateNonRepeatable`, `TestParseUnknownFlag`, `TestParseSingleDashLongFlag`, `TestParseBooleanWithValueRejected`, `TestParsePositionalRejectedWithHint`, `TestParsePickRemovedHint`, `TestParseHelp`, `TestParseAnyOrder`, `TestParseValueFlagRequiresValue` (`kindValue` bare is an error), `TestParseDoubleDashTerminatorIsUsageError` (not supported).
- [ ] **Step 2:** `go test ./internal/cli -run TestParse -v`; expect FAIL (undefined).
- [ ] **Step 3: Implement** `parseFlags` as a single left-to-right pass over `args` with the specs table; no regexp, no reflection.
- [ ] **Step 4:** run the tests; expect PASS; `just lint`. Commit `feat: explicit flag parser`.

### Task 2: Migrate the move command

**Files:**
- Modify: `internal/cli/cli.go` (`runMove`, `followUpCommand` and its callers, `failApply` hint), `internal/cli/output.go` (follow-up/hint builders), `internal/cli/cli_e2e_test.go`, `internal/cli/picker_e2e_test.go`, `internal/cli/choose_test.go` (only invocations)

**Interfaces:**
- Consumes: Task 1 `parseFlags`, `parsedFlags`, `usageError`, `commonSpecs`.
- Produces: `moveSpecs() []flagSpec` (`--from-dir` opt-value, `--to-dir` opt-value, `--session` opt-value repeatable, `--grep` value, `--no-mv`, `--apply`, `--yes` bool, plus common); `runMove(args []string, in *bufio.Reader, stdout, stderr io.Writer, env Env) int` (same signature); `followUpCommand(...)` now emits `claude-mv --from-dir <q> --to-dir <q> [--session <id>]... [--no-mv] [--claude-dir <q>] [--claude-json <q>] --apply` with single-quote shell quoting (values starting with `-` use `--flag=<q>`).

- [ ] **Step 1: Failing tests** (names pinned): `TestMovePlanWithFlags`, `TestMoveMissingFromDirNonInteractiveExits2NamesFlag`, `TestMoveMissingToDirNonInteractiveExits2NamesFlag`, `TestMoveJSONNeverCallsPicker`, `TestMoveBareFromDirOpensProjectPicker`, `TestMoveMissingFromDirOpensProjectPicker`, `TestMoveMissingToDirDirModePrompts`, `TestMoveMissingToDirSessionModeOpensProjectPicker`, `TestMoveMissingSessionNeverOpensSessionPicker` (directory mode, picker calls == FROM/TO only), `TestMoveBareSessionOpensMultiSelect`, `TestMoveSessionExplicitIDsAndBareUnion`, `TestMoveFlowOrderFromSessionsTo`, `TestMoveCancelAtEachStepChangesNothing` (table: FROM, sessions, TO), `TestMovePositionalRejectedWithHint`, `TestMovePickFlagRemovedHint`, `TestMoveGrepSelectsSessionMode`, `TestMoveApplyRequiresYesWithoutTTY` (unchanged behavior), `TestFollowUpCommandRoundTrips` (table with paths containing space, `'`, `$`, backtick, leading `-`: build the command, split it with a minimal shell-word splitter in the test, run `parseFlags(moveSpecs(), words[1:])` and assert the same from/to/session ids/flags), `TestApplyFailureHintUsesBackupFlag` (`restore --backup <id> --force`). Existing move e2e tests are migrated to the flag form (same assertions).
- [ ] **Step 2:** run `go test ./internal/cli -count=1`; expect FAIL on the new/migrated tests.
- [ ] **Step 3: Implement** `runMove` on the parser: resolve FROM, then sessions (bare `--session`), then TO, with the exact picker/prompt/usage-error rules from Global Constraints; keep `pickerFailed`, `chooseProject`, `pickSessions`, `promptLine` as they are; reject old forms with the hints. Update `followUpCommand`, the live-session hint and `failApply`'s retry hints to the new flags.
- [ ] **Step 4:** `go test ./internal/cli -count=1`, `just lint`; expect PASS. Commit `feat: move command takes explicit flags`.

### Task 3: Migrate the other commands and the dispatcher

**Files:**
- Modify: `internal/cli/cli.go` (`Run`, `runListSessions`, `runBackups`, `runRestore`, `runInstallSkill`, `usage`, help), `internal/cli/flags.go` (delete or reduce to what is still used), `internal/cli/install_skill_test.go`, `internal/cli/cli_test.go`, remaining invocations in the e2e/picker tests

**Interfaces:**
- Consumes: Task 1 parser, Task 2 patterns.
- Produces: `listSpecs()` (`--from-dir` opt-value + common), `restoreSpecs()` (`--backup` opt-value, `--force` bool + common), `backupsSpecs()` (common), `installSkillSpecs()` (`--scope` value, `--dir` value, `--json`); `Run(args []string, stdin io.Reader, stdout, stderr io.Writer, env Env) int` same signature; usage text lists the new surface (flags optional-on-a-terminal line retained); `-h`/`--help` per command prints its spec-generated usage to stdout, exit 0.

- [ ] **Step 1: Failing tests** (names pinned): `TestListSessionsFromDirFlag`, `TestListSessionsMissingFromDirNonInteractiveExits2`, `TestListSessionsBareFromDirOpensPicker`, `TestListSessionsPositionalRejectedWithHint`, `TestRestoreBackupFlagRestoresThatBackup`, `TestRestoreBareBackupOpensPicker`, `TestRestoreBareBackupNonInteractiveExits2`, `TestRestoreNoFlagNonInteractiveRestoresLatest` (unchanged semantics), `TestRestoreNoFlagInteractiveOpensPicker`, `TestRestoreJSONNeverCallsPicker`, `TestInstallSkillScopeAndDirNeedValue` (bare is exit 2), `TestInstallSkillFlagsStillWork`, `TestBackupsRejectsPositionals`, `TestRunNoArgsInteractiveStartsMove` and `TestRunNoArgsNonInteractiveUsageExits2` (unchanged), `TestHelpListsNewSurface` (usage mentions `--from-dir`, `--to-dir`, `--session`, `--backup` and no longer `--pick` or `FROM TO` positionals), `TestUnknownSubcommandLikePositionalIsUsageError` (a stray word is an unexpected-argument usage error, not a subcommand lookup failure).
- [ ] **Step 2:** FAIL. **Step 3:** Implement each command on the parser; remove the stdlib `flag` use and `reorder`; keep `__preview` dispatch first. **Step 4:** `go test ./... -count=1`, `just lint`. Commit `feat: all commands take explicit flags`.

### Task 4: Skill text, README, smoke, pty tests, spec upkeep

**Files:**
- Modify: `internal/skill/templates/SKILL.md.tmpl`, `internal/skill/templates/command.md.tmpl`, `internal/skill/skill_test.go`, `README.md`, `scripts/smoke.sh`, `main_test.go`, `main_pty_test.go`, `docs/superpowers/specs/2026-11-30-claude-mv-design.md` and `docs/superpowers/specs/2026-12-01-interactive-picker-design.md` ("superseded by the explicit-flags design" notes on the sections that describe positionals and `--pick`)

**Interfaces:** none produced; consumes the new CLI surface.

- [ ] **Step 1: Failing skill tests:** `TestSkillUsesExplicitFlags` (rendered SKILL.md and command contain `--from-dir`, `--to-dir`, `--session`, `--backup` and no positional `FROM TO` examples, no `--pick`, no `./name` caveat, no reserved-subcommand sentence), `TestSkillForbidsBareFlags` (states that a bare flag opens a picker only a human can answer, so Claude must always give every value), `TestSkillExit3HandoverUsesFlags` (the printed hand-over command uses the new flags and the plan's `session_ids` as repeated `--session`), `TestCommandArgumentHint` (`argument-hint: --from-dir <DIR> --to-dir <DIR> [--session ID ...]`); keep every other existing skill assertion.
- [ ] **Step 2:** FAIL. **Step 3:** Update both templates and the skill tests.
- [ ] **Step 4: README:** rewrite the command table and every example to the flags; document the bare-flag/picker rule, `--flag=value` for values starting with `-`, removal of positionals and `--pick`, `restore --backup`, and update the "Behavior changes" note. Remove the `./name` caveat.
- [ ] **Step 5: Smoke and pty:** migrate `scripts/smoke.sh` (plan, apply, restore, session mode, install-skill, the non-interactive `/dev/null` checks including bare-flag usage errors, the real-process live-session check) and `main_test.go`/`main_pty_test.go` (picker opens with `list-sessions` bare `--from-dir`... i.e. `list-sessions` with no flag; `--from-dir` bare opens the picker; Esc aborts; `--json` never opens) to the new surface; keep every existing guard (terminal wiring, TZ/live-session).
- [ ] **Step 6: Verify:** `just test`, `just lint`, `just smoke`, `just release` (four targets, `CGO_ENABLED=0`); `grep -rn -- '--pick\|FROM TO' README.md internal scripts` shows no stale usage except the intentional hint text and the "superseded" notes. Commit `docs: explicit flags everywhere`.

---

## Self-review

- **Spec coverage:** parser rules and bare detection (Task 1); move/session/FROM/TO pickers and generated commands (Task 2); list-sessions, restore, backups, install-skill, dispatcher, help (Task 3); skill/command/README/smoke/pty/spec upkeep (Task 4). `--grep` kept (Task 2 `TestMoveGrepSelectsSessionMode`).
- **Types:** `flagSpec`, `parsedFlags`, `usageError`, `parseFlags`, `commonSpecs`, `moveSpecs`, `listSpecs`, `restoreSpecs`, `backupsSpecs`, `installSkillSpecs` are defined once and reused under the same names.
- **Review Focus:** 1 -> Task 1 tests; 2 -> Task 2 picker-order/cancel/`NeverCallsPicker` tests; 3 -> `TestFollowUpCommandRoundTrips`; 4 -> Task 2/3 hint tests plus `TestUnknownSubcommandLikePositionalIsUsageError`; 5 -> `TestRestoreNoFlagNonInteractiveRestoresLatest` and the Task 1 duplicate/unknown tests.
- **Risk:** Tasks 2 and 3 rewrite many existing tests; each task must leave `go test ./...` green at its commit (commands migrate independently).
