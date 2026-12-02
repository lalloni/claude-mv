# Interactive fuzzy picker Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** When a selectable parameter is missing and the user is at a terminal, open an fzf-style fuzzy finder to fill it in (FROM, TO in session mode, sessions for `--pick`, restore backup id), and show session titles in `list-sessions`.

**Architecture:** A new `internal/picker` package defines a small `Picker` interface with one fzf-library implementation (the only importer of `github.com/junegunn/fzf`) and a fake for tests. `internal/claudestate` gains cheap project and session listings plus title extraction. `internal/cli` gets an injectable `Env.Picker` and a single "interactive?" rule, and fills missing values before the existing code runs.

**Tech Stack:** Go 1.27, `github.com/junegunn/fzf` pinned to an exact version (v0.75.0 unless the spike forces another), Just.

**Spec:** `docs/superpowers/specs/2026-12-01-interactive-picker-design.md` (approved 2026-12-01); it extends `docs/superpowers/specs/2026-11-30-claude-mv-design.md`.

## Global Constraints

- The "standard library only" rule is removed (user decision). New dependencies are allowed, but `github.com/junegunn/fzf` is pinned to one exact version in `go.mod` and imported only by `internal/picker/fzf.go`.
- `CGO_ENABLED=0` builds must keep working for darwin and linux on amd64 and arm64 (`just release`).
- A prompt or picker opens only when stdin and stderr are terminals **and** `--json` is not set. Otherwise a missing parameter stays today's usage error (exit 2), and the picker is never called. A piped stdout does not suppress the picker.
- Cancelling any picker or prompt prints `Aborted.` to stderr and exits 0 with no side effects. The chosen value is echoed to stderr (`FROM: /path`).
- Missing-parameter flow order: FROM (project picker, also when `--session`/`--grep`/`--pick` are given), then `--pick` session multi-select, then TO (project picker in session mode; one-line text prompt `Move <FROM> to:` with `~` expansion in directory mode).
- Titles: user-set `/rename` name (if stored anywhere readable) > AI title (`aiTitle` on `type:"ai-title"` lines) > first prompt. `list-sessions --json` gains an additive `title` field; existing fields are unchanged and `list-sessions` keeps its exact message count.
- The picker and its preview must not parse whole session files (use a cheap listing with no message count); project listing stops at the first `cwd` per project.
- Two slugs whose recovered real path is the same appear as one project (sessions summed); sibling-prefix slugs stay separate; a project whose path cannot be recovered shows the raw slug marked `?`; `missing` marks a recovered path that no longer exists (`os.Stat` fails).
- `--pick` already required a terminal and excluded `--json`; the numbered list and `parseSelection` are removed.
- `restore` without an id: interactive -> backup picker; non-interactive -> the latest backup as today (the skill text relies on this).
- Fallback if the fzf-library spike fails (user decision): shell out to the installed `fzf` through the same interface; with no `fzf` on PATH use a plain numbered prompt. Report it clearly.
- Automation uses a `Justfile`, never Make. Tests must not need a real terminal (inject `picker.Fake`), except the pty spike test.

## Review Focus

1. The picker must never open under `--json`, with a non-terminal stdin or stderr, or when Claude runs the command through the skill (it would hang an automated run).
2. The terminal must be restored and nothing printed to stdout after Esc/Ctrl-C; the library must not call `os.Exit` or leave signal handlers that disturb apply's own interrupt handling.
3. Listing 200+ projects and a project with multi-megabyte sessions must stay fast (no whole-file parsing for picker data).
4. Duplicate real paths, sibling-prefix slugs, projects missing from disk, and projects with no recoverable `cwd` must all appear correctly (and never be merged wrongly).
5. A `--pick` cancel after FROM was chosen, or a TO cancel after sessions were chosen, must change nothing (no backup, no apply).

---

### Task 1: Picker package and fzf-library spike (gate)

**Files:**
- Create: `internal/picker/picker.go`, `internal/picker/fake.go`, `internal/picker/fzf.go`, `internal/picker/fzf_pty_test.go`, `internal/picker/picker_test.go`, `internal/picker/spike/main.go` (tiny helper binary used only by the pty test)
- Modify: `go.mod`, `go.sum`

**Interfaces:**
- Produces:
  - `type Item struct{ Value, Display, Search, Preview string }`
  - `type Options struct{ Prompt, Header string; Multi bool }`
  - `var ErrAborted = errors.New("aborted")`
  - `type Picker interface{ Pick(items []Item, opts Options) ([]int, error) }` returning indexes into `items` (single-select returns one index); a cancel returns `nil, ErrAborted`
  - `NewFzf() Picker` (library implementation)
  - `type Fake struct{ Select []int; Err error; Calls []FakeCall }` implementing `Picker`; `type FakeCall struct{ Items []Item; Opts Options }` recorded per call

- [ ] **Step 1:** `git checkout -b feat/interactive-picker`; commit the spec and this plan (`docs: interactive picker design and plan`).
- [ ] **Step 2: Write failing tests** in `picker_test.go`: `TestFakeReturnsConfiguredSelectionAndRecordsCalls`, `TestFakeReturnsErrAbortedWhenConfigured`, and in `fzf_pty_test.go` (build-tagged `!windows`, skipped with a clear message when no pty can be allocated) a pty test using `github.com/creack/pty` as a test-only dependency: it builds `internal/picker/spike` (a program that reads items from a JSON file argument, calls `picker.NewFzf().Pick`, prints the selected indexes as JSON on **stdout**), runs it under a pty with stdout redirected to a pipe, types a filter string plus Enter, and asserts: `TestFzfSelectsFilteredItemWhenStdoutRedirected` (selected index equals the item matching the typed filter, stdout contains only the JSON), `TestFzfMultiSelectWithTab`, `TestFzfEscReturnsErrAbortedWithoutExit` (process exits via its own `main`, status 0 with `aborted` on stderr, proving the library did not `os.Exit`), `TestFzfDoesNotLeaveSignalHandlers` (after `Pick` returns, `signal.Ignored`/a `signal.Notify` probe shows SIGINT default behavior restored: sending SIGINT to the spike after the pick kills it with the default status, not a swallowed signal).
- [ ] **Step 3:** `go test ./internal/picker -v`; expect FAIL (undefined).
- [ ] **Step 4:** Implement `picker.go` and `fake.go`. Implement `NewFzf()` in `fzf.go` with `github.com/junegunn/fzf@v0.75.0` (`go get` it; pin exactly): build `fzf.Options` via `fzf.ParseOptions(true, args)` with `--ansi`-free, `--multi` when `Options.Multi`, `--prompt`, `--header`, `--with-nth`/`--delimiter` so the displayed text is `Display` while matching uses `Search` (encode items as `Display\tSearch\tPreview`), `--preview` via an in-process mechanism if the library offers one, else precomputed preview text; feed items through `opts.Input` (a `chan string`), read the selection from `opts.Output`, run `fzf.Run(opts)`, map exit code 130/1 to `ErrAborted`, and translate selected lines back to indexes by an index prefix column. The UI must draw on the controlling terminal even when stdout is redirected (verify; set the options the library needs, e.g. `--tty-default` style options, if present).
- [ ] **Step 5:** Run the pty tests until they pass. If any assumption fails (library cannot draw on `/dev/tty` with stdout redirected, calls `os.Exit`, leaves signal handlers, or does not build with `CGO_ENABLED=0` for all four targets: check with `CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> go build ./...` for darwin/linux × amd64/arm64), STOP and report which assumption failed and what you observed; the controller will then schedule Task 2.
- [ ] **Step 6:** Verify: `just test` and `just lint` pass; `go list -m github.com/junegunn/fzf` shows the pinned version; `go list -deps ./... | grep junegunn/fzf` is imported only from `internal/picker`. Commit `feat: picker interface and fzf library implementation`.

### Task 2: Fallback pickers (CONDITIONAL — only if Task 1's spike falsified an assumption)

**Files:** Create `internal/picker/fzfbin.go`, `internal/picker/numbered.go`, tests; modify `internal/picker/fzf.go` (`NewFzf()` chooses the implementation).

**Interfaces:**
- Consumes: Task 1's `Picker`, `Item`, `Options`, `ErrAborted`.
- Produces: `NewFzfBinary(path string) Picker` (runs the `fzf` binary with the same item encoding, stdin=items, tty UI, `--multi`, `--preview` via `{}` text); `NewNumbered(in io.Reader, out io.Writer) Picker` (numbered list with `1,3,5-7`/`all` input, empty = abort); `NewFzf()` returns the best available (library if the spike passed, else binary if `exec.LookPath("fzf")` succeeds, else numbered).

- [ ] **Step 1: Failing tests:** `TestNumberedPicksByIndexAndRange`, `TestNumberedEmptyInputAborts`, `TestNumberedRejectsOutOfRange`, `TestFzfBinaryUsesFakeFzfScript` (a shell script on a temp PATH that emits a chosen line; asserts argv contains `--multi` only when requested and the index mapping is correct), `TestNewFzfFallsBackWhenNoBinary`.
- [ ] **Step 2:** Run; expect FAIL. **Step 3:** Implement; reuse the number-parsing logic from `internal/cli/pick.go` `parseSelection` (move it into `internal/picker/numbered.go`; Task 6 deletes the cli copy). **Step 4:** Run; PASS. **Step 5:** Commit `feat: fallback pickers`.

### Task 3: Project and session data for pickers (`internal/claudestate`)

**Files:** Create `internal/claudestate/pickerdata.go`, `internal/claudestate/titles.go`, tests; modify `internal/claudestate/sessions.go` (add `Title` to `SessionInfo`, set it in `ListSessions`).

**Interfaces:**
- Consumes: existing `Layout`, `FirstCwd`, `eachLine`.
- Produces:
  - `type ProjectInfo struct{ Slug, Dir, Path string; PathKnown, Exists bool; Sessions int; LastActive time.Time }`
  - `ListProjects(l Layout) ([]ProjectInfo, error)`: one item per distinct recovered `Path` (slugs sharing a path are merged; `Sessions` summed, `LastActive` the newest `.jsonl` mtime, `Dir` of the newest slug), `PathKnown=false` and `Path=Slug` when no `cwd`, `Exists` via `os.Stat(Path)`, sorted by `LastActive` descending then `Path`; reads at most until the first `cwd` of one session file per slug
  - `type LightSession struct{ ID, File string; Size int64; ModTime time.Time; Title, FirstPrompt string }` and `ListSessionsLight(slugDir string) ([]LightSession, error)` (newest first; no message count; first prompt from the head of the file, bounded read)
  - `SessionTitle(path string) (string, error)`: the `/rename` name if present in the file, else the last `ai-title` found by reading only the tail of the file (bounded, e.g. 256 KB, widening once if no title found and the file is larger), else `""`
  - `SessionInfo.Title string`

- [ ] **Step 1: Verify the data source first (read-only on the real `~/.claude`, report key names only, never content):** find where a name set with `/rename` is stored for ended sessions (grep session `.jsonl` files and `~/.claude/sessions/*.json` for title/name/slug keys and line `type` values). Record the finding in the report; if only live run records hold it, implement `SessionTitle` per the spec fallback (live sessions only) via an extra helper `LiveNames(l Layout) (map[string]string, error)` keyed by sessionId and document it.
- [ ] **Step 2: Failing tests:** `TestListProjectsMergesSlugsWithSamePath`, `TestListProjectsKeepsSiblingPrefixSlugsSeparate`, `TestListProjectsMarksMissingFolder`, `TestListProjectsUnknownPathShowsSlug`, `TestListProjectsSortedByLastActive`, `TestListProjectsReadsOnlyUntilFirstCwd` (a 50 MB file whose first line has `cwd` completes within a loose time bound and a read-count seam asserts bytes read), `TestSessionTitlePrefersRenameThenAITitleThenEmpty`, `TestSessionTitleReadsOnlyTail` (large file with the title at the end), `TestListSessionsLightHasNoMessageCountAndBoundedHead`, `TestListSessionsSetsTitle`.
- [ ] **Step 3:** Run; expect FAIL. **Step 4:** Implement the signatures above. **Step 5:** Run; PASS; `just test` and `just lint`. Commit `feat: project and session listings for pickers`.

### Task 4: CLI plumbing — `Env.Picker`, interactivity rule, project picker helper

**Files:** Modify `internal/cli/cli.go`, `main.go`; create `internal/cli/choose.go`, `internal/cli/choose_test.go`

**Interfaces:**
- Consumes: Task 1 `picker.Picker`, Task 3 `ListProjects`/`ListSessionsLight`.
- Produces:
  - `Env.Picker picker.Picker` (nil -> `picker.NewFzf()`), `Env.StderrTTY func() bool`; `main.go` sets `IsTTY` (stdin is a character device) and `StderrTTY` (stderr is a character device)
  - `func (e Env) interactive(jsonOut bool) bool`: true only when `e.tty()` (stdin) and `e.StderrTTY` both report true and `jsonOut` is false
  - `func chooseProject(env Env, l claudestate.Layout, stderr io.Writer, prompt, exclude string) (path string, err error)`: lists projects (excluding `exclude`), builds `picker.Item`s (Display: path, session count, relative last-active time, `missing`/`?` markers; Search: path + basename; Preview: newest 10 session titles via `ListSessionsLight`), calls `env.Picker`, echoes `FROM: <path>` style line to stderr (label passed in `prompt`), returns the path; `picker.ErrAborted` is returned unchanged
  - `func promptLine(in *bufio.Reader, stderr io.Writer, prompt string) (string, error)` reading one line (EOF = abort), with `~` expanded via `Env.Home`

- [ ] **Step 1: Failing tests:** `TestInteractiveRequiresBothTTYsAndNoJSON` (table), `TestChooseProjectBuildsItemsAndReturnsPath` (fake picker; asserts Display/Search/Preview content, exclude honored, missing/`?` markers, order), `TestChooseProjectAbortedPropagates`, `TestChooseProjectNoProjectsIsError`, `TestPromptLineExpandsTilde`, `TestPromptLineEOFAborts`.
- [ ] **Step 2:** Run; expect FAIL. **Step 3:** Implement. **Step 4:** Run; PASS. Commit `feat: picker plumbing in cli`.

### Task 5: Wire the pickers into `list-sessions` and the move command

**Files:** Modify `internal/cli/cli.go` (`runListSessions`, `runMove`), `internal/cli/output.go`; tests in `internal/cli/cli_e2e_test.go` or a new `internal/cli/picker_e2e_test.go`

**Interfaces:**
- Consumes: Task 4 `interactive`, `chooseProject`, `promptLine`.
- Produces: behavior only: `list-sessions` with no FROM -> project picker when `interactive(c.json)`, else the existing usage error (exit 2); `claude-mv` with no positionals -> FROM picker, then TO: session mode (`--session`/`--grep`/`--pick` present) -> `chooseProject(... exclude=FROM)`, directory mode -> `promptLine("Move <FROM> to: ")`; `claude-mv FROM` with one positional -> the TO step only; cancel at any step -> `Aborted.` on stderr, exit 0, nothing applied; non-interactive -> today's usage error exit 2 with the picker never called. The chosen values then flow through the unchanged code. `list-sessions` human table's last column becomes `Title` (falls back to first prompt) and `--json` adds `title` (additive).

- [ ] **Step 1: Failing e2e tests with `picker.Fake` and a fixture home:** `TestListSessionsPicksFromWhenMissing`, `TestListSessionsNoTTYStillUsageError2NeverCallsPicker`, `TestListSessionsJSONNeverCallsPicker`, `TestMovePicksFromAndPromptsToInDirMode`, `TestMovePicksFromAndToInSessionMode`, `TestMoveSessionFlagsWithoutFromOpenFromPicker`, `TestPickerCancelAtFromExits0AbortedNothingChanged`, `TestPickerCancelAtToAfterSessionsChosenChangesNothing` (asserts no backups dir and trees unchanged), `TestListSessionsJSONHasAdditiveTitleField`, `TestListSessionsHumanShowsTitleColumn`, `TestStdoutOnlyContainsListingWhenPickerUsed` (the echo and prompts go to stderr).
- [ ] **Step 2:** Run; expect FAIL. **Step 3:** Implement. **Step 4:** Run; PASS. Commit `feat: fuzzy fill for FROM and TO`.

### Task 6: Replace `--pick` with the multi-select session picker

**Files:** Modify `internal/cli/cli.go` (`pickFor`, `runMove`), delete `internal/cli/pick.go` and its tests (move any still-needed logic to `internal/picker/numbered.go` if Task 2 exists), update tests

**Interfaces:**
- Consumes: Task 3 `ListSessionsLight`, Task 4 `interactive`, Task 1 `Picker` with `Multi: true`.
- Produces: `pickSessions(env Env, l claudestate.Layout, stderr io.Writer, from string) ([]string, error)` returning chosen session ids (items: Display `shortid  mtime  size  title`, Search `title + first prompt + id`, Preview first prompt and mtime); an empty selection or `ErrAborted` -> `Aborted.`, exit 0. `--pick` without a terminal or with `--json` keeps exiting 2.

- [ ] **Step 1: Failing tests:** `TestPickSessionsMultiSelectReturnsIDs`, `TestPickSessionsEmptySelectionAborts`, `TestPickFlagNoTTYExits2`, `TestPickFlagWithJSONExits2`, `TestPickFlowChainsFromThenSessionsThenTo` (fake picker records three calls in order with the right Multi flags), and update/remove the old numbered-list tests.
- [ ] **Step 2–4:** FAIL, implement and delete the numbered list code, PASS. **Step 5:** Commit `feat: fuzzy multi-select for --pick`.

### Task 7: Backup picker for `restore`

**Files:** Modify `internal/cli/cli.go` (`runRestore`); tests

**Interfaces:**
- Consumes: `backup.List` (newest first), Task 4 `interactive`.
- Produces: behavior: `restore` with no id and `interactive(c.json)` -> picker over all backups (Display: id, mode, `from -> to`, applied flag; Preview: manifest summary), then the normal restore of the chosen id; non-interactive keeps restoring the latest as today; cancel -> `Aborted.`, exit 0, nothing restored.

- [ ] **Step 1: Failing tests:** `TestRestorePicksBackupWhenInteractive`, `TestRestoreNoIDNonInteractiveStillLatest`, `TestRestoreWithJSONNeverCallsPicker`, `TestRestorePickerCancelRestoresNothing`, `TestRestoreNoBackupsStillErrors`.
- [ ] **Step 2–4:** FAIL, implement, PASS. **Step 5:** Commit `feat: backup picker for restore`.

### Task 8: Skill text, README, release build, docs

**Files:** Modify `internal/skill/templates/SKILL.md.tmpl`, `internal/skill/templates/command.md.tmpl`, `internal/skill/skill_test.go`, `README.md`, `Justfile` (only if `release` needs flags), `scripts/smoke.sh` (non-interactive paths only)

- [ ] **Step 1: Failing tests** in `skill_test.go`: `TestSkillSaysPickersAreInteractiveOnly` (the rendered SKILL.md states that the fuzzy pickers open only for a human at a terminal and that Claude must always pass explicit FROM/TO/session ids and never rely on a picker), `TestSkillUnchangedForRestoreLatest` (restore without an id still described as restoring the latest when run non-interactively).
- [ ] **Step 2:** Run; FAIL. **Step 3:** Update both templates. **Step 4:** Update `README.md`: the new section "Interactive pickers" (where they open, the terminal rule, cancel behavior, titles and their source, the fallback behavior if it was needed, key bindings as per fzf, the fact that nothing opens under `--json` or without a terminal), remove the numbered-list text for `--pick`, add the dependency note (fzf pinned, why), update the stdlib-only statements, and a manual-test checklist for the real picker (it cannot run headless in `just smoke`).
- [ ] **Step 5:** Verify `just release` builds all four targets with `CGO_ENABLED=0` (the output names are unchanged), `just test`, `just lint`, `just smoke` pass. Commit `docs: interactive pickers`.

---

## Self-review

- **Spec coverage:** trigger table rows map to Tasks 5 (FROM, TO, list-sessions), 6 (`--pick`), 7 (restore); item formats and previews to Tasks 4, 6, 7; titles and cheap listings to Task 3; fallback to Task 2; `--json`/no-tty rules to Tasks 4–7; docs and release to Task 8; spike to Task 1.
- **Types:** `Picker`, `Item`, `Options`, `ErrAborted`, `Fake`, `ProjectInfo`, `LightSession`, `chooseProject`, `promptLine`, `interactive` are defined once and used under the same names.
- **Review Focus:** 1 -> Tasks 5–7 tests (`...NeverCallsPicker`, `...NoTTY...`); 2 -> Task 1 pty tests; 3 -> Task 3 `ReadsOnlyUntilFirstCwd`/`ReadsOnlyTail`; 4 -> Task 3 merge/sibling/missing/unknown tests; 5 -> Task 5/6 cancel tests.
- **Open risk surfaced in the plan:** Task 1 is a gate; Task 2 is conditional on it.
