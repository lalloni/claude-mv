#!/usr/bin/env bash
# Real-binary smoke test: runs ./claude-mv against a fake HOME in a temp dir.
# Usage: scripts/smoke.sh [path-to-binary]   (default ./claude-mv)
set -euo pipefail

BIN=${1:-./claude-mv}
[ -x "$BIN" ] || { echo "smoke: binary $BIN not found; run 'just build'" >&2; exit 1; }
BIN=$(cd "$(dirname "$BIN")" && pwd -P)/$(basename "$BIN")

TMP=$(mktemp -d "${TMPDIR:-/tmp}/claude-mv-smoke.XXXXXX")
TMP=$(cd "$TMP" && pwd -P)
LIVEPID=""
cleanup() { [ -z "$LIVEPID" ] || kill "$LIVEPID" 2>/dev/null || true; rm -rf "$TMP"; }
trap cleanup EXIT

fail() { echo "SMOKE FAIL: $*" >&2; exit 1; }
step() { echo "== $*"; }

# Never touch the real home: everything lives under $TMP.
export HOME="$TMP/home"
CDIR="$HOME/.claude"
CJSON="$HOME/.claude.json"
for p in "$HOME" "$CDIR" "$CJSON"; do
  case "$p" in "$TMP"/*) ;; *) fail "path $p is outside the temp dir $TMP" ;; esac
done
CM() { "$BIN" "$@" --claude-dir "$CDIR" --claude-json "$CJSON"; }

# slug: every non-alphanumeric character becomes '-'
# (ASCII paths only: Claude turns each non-alphanumeric UTF-16 unit into '-')
slug() { printf '%s' "$1" | sed 's/[^A-Za-z0-9]/-/g'; }

ALPHA="$HOME/work/alpha"
SIBLING="$HOME/work/alpha-extra"
BETA="$HOME/work/beta"
GAMMA="$HOME/work/gamma"
DEADPID=2000000000   # no such process, so the live-session guard passes

step "build fake HOME under $TMP"
mkdir -p "$ALPHA/src" "$SIBLING" "$GAMMA" "$CDIR/sessions"
echo "package a" > "$ALPHA/src/a.go"

mkproject() { # dir
  mkdir -p "$CDIR/projects/$(slug "$1")"
}
mksession() { # dir id prompt
  local d="$CDIR/projects/$(slug "$1")"
  printf '{"type":"user","cwd":"%s","sessionId":"%s","message":{"role":"user","content":"%s"}}\n{"type":"assistant","cwd":"%s","sessionId":"%s","message":{"role":"assistant","content":[{"type":"text","text":"ok"}]}}\n' \
    "$1" "$2" "$3" "$1" "$2" > "$d/$2.jsonl"
}
mkproject "$ALPHA"; mkproject "$SIBLING"; mkproject "$GAMMA"
mksession "$ALPHA" s1 "fix the parser"
mksession "$ALPHA" s2 "write release notes"
mksession "$SIBLING" s9 "untouched sibling"
mksession "$GAMMA" g1 "gamma work"
mkdir -p "$CDIR/projects/$(slug "$ALPHA")/s1/subagents" "$CDIR/projects/$(slug "$ALPHA")/memory"
echo '{"note":1}' > "$CDIR/projects/$(slug "$ALPHA")/s1/subagents/a.jsonl"
echo "remember this" > "$CDIR/projects/$(slug "$ALPHA")/memory/MEMORY.md"
printf '{"display":"hello","project":"%s","sessionId":"s1"}\n{"display":"other","project":"%s","sessionId":"s9"}\n{"display":"hi","project":"%s","sessionId":"s2"}\n' \
  "$ALPHA" "$SIBLING" "$ALPHA" > "$CDIR/history.jsonl"
printf '{"pid":%s,"procStart":"Mon Jan  1 00:00:00 2001","sessionId":"s1","cwd":"%s","kind":"interactive","status":"idle"}\n' \
  "$DEADPID" "$ALPHA" > "$CDIR/sessions/$DEADPID.json"
printf '{\n  "numStartups": 7,\n  "projects": {\n    "%s": {"hasTrustDialogAccepted": true, "allowedTools": []},\n    "%s": {"hasTrustDialogAccepted": true},\n    "%s": {"hasTrustDialogAccepted": false}\n  },\n  "zzLast": "keep"\n}\n' \
  "$ALPHA" "$SIBLING" "$GAMMA" > "$CJSON"

SNAP="$TMP/snap"
cp -Rp "$HOME" "$SNAP"
same_as_snap() { # what
  diff -r -x .claude-mv "$HOME" "$SNAP" >/dev/null || { diff -r -x .claude-mv "$HOME" "$SNAP" | head -20 >&2; fail "$1: HOME differs from the pre-apply snapshot"; }
}

step "plan (no changes)"
set +e; CM --from-dir "$ALPHA" --to-dir "$BETA" > "$TMP/plan.out"; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/plan.out" >&2; fail "plan exited $rc, want 0"; }
grep -q "Nothing changed" "$TMP/plan.out" || fail "plan output lacks 'Nothing changed'"
same_as_snap "after plan"
set +e; CM --from-dir "$ALPHA" --to-dir "$BETA" --json > "$TMP/plan.json"; rc=$?; set -e
[ "$rc" -eq 0 ] || fail "plan --json exited $rc"
grep -q '"mode": "dir"' "$TMP/plan.json" || fail "plan --json lacks mode dir"
same_as_snap "after plan --json"

step "apply (--apply --yes --json)"
set +e; CM --from-dir "$ALPHA" --to-dir "$BETA" --apply --yes --json > "$TMP/apply.json" 2> "$TMP/apply.err"; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/apply.err" >&2; fail "apply exited $rc, want 0"; }
BID=$(sed -n 's/.*"backup_id": "\([^"]*\)".*/\1/p' "$TMP/apply.json")
[ -n "$BID" ] || fail "no backup_id in apply output"
grep -q '"folder_moved": true' "$TMP/apply.json" || fail "folder_moved not true"
[ -d "$BETA/src" ] && [ ! -e "$ALPHA" ] || fail "folder was not moved"
BSLUG="$CDIR/projects/$(slug "$BETA")"
[ -f "$BSLUG/s1.jsonl" ] && [ -f "$BSLUG/s2.jsonl" ] || fail "sessions missing in new slug dir"
[ -f "$BSLUG/s1/subagents/a.jsonl" ] || fail "sidecar dir not copied"
[ -f "$BSLUG/memory/MEMORY.md" ] || fail "memory dir not copied"
grep -q "\"cwd\":\"$BETA\"" "$BSLUG/s1.jsonl" || fail "cwd not rewritten in s1.jsonl"
! grep -q "$ALPHA\"" "$BSLUG/s1.jsonl" || fail "old cwd still in s1.jsonl"
grep -q "\"project\":\"$BETA\"" "$CDIR/history.jsonl" || fail "history not rewritten"
grep -q "\"project\":\"$SIBLING\"" "$CDIR/history.jsonl" || fail "sibling history line changed"
grep -q "\"$BETA\": {" "$CJSON" || fail ".claude.json key not re-keyed"
! grep -q "\"$ALPHA\"" "$CJSON" || fail ".claude.json still has old key"
grep -q "\"$SIBLING\": {" "$CJSON" || fail "sibling key in .claude.json changed"
grep -q '"zzLast": "keep"' "$CJSON" || fail ".claude.json other fields changed"
grep -q "\"cwd\":\"$BETA\"" "$CDIR/sessions/$DEADPID.json" || fail "run record cwd not rewritten"
[ -f "$CDIR/projects/$(slug "$SIBLING")/s9.jsonl" ] && grep -q "\"cwd\":\"$SIBLING\"" "$CDIR/projects/$(slug "$SIBLING")/s9.jsonl" \
  || fail "sibling project was touched"
CM backups > "$TMP/backups.out"; grep -q "$BID" "$TMP/backups.out" || fail "backup $BID not listed"

step "restore"
CM restore --backup "$BID" > /dev/null || fail "restore failed"
same_as_snap "after restore"

step "directory move removes the old session folder; moving back works"
sleep 1
CM --from-dir "$ALPHA" --to-dir "$BETA" --apply --yes --json > "$TMP/rm.json" 2> "$TMP/rm.err" || { cat "$TMP/rm.err" >&2; fail "apply for old-folder removal failed"; }
RMN=$(sed -n 's/.*"source_dirs_removed": *\([0-9][0-9]*\).*/\1/p' "$TMP/rm.json")
[ -n "$RMN" ] && [ "$RMN" -ge 1 ] || { cat "$TMP/rm.json" >&2; fail "source_dirs_removed missing or < 1 in apply result"; }
grep -q '"source_dirs_kept": \[\]' "$TMP/rm.json" || fail "source_dirs_kept is not []"
ASLUG="$CDIR/projects/$(slug "$ALPHA")"
[ ! -e "$ASLUG" ] || fail "old session folder $ASLUG still exists after the move"
[ -f "$BSLUG/s1.jsonl" ] && [ -f "$BSLUG/s2.jsonl" ] || fail "sessions missing in the new session folder"
sleep 1
set +e; CM --from-dir "$BETA" --to-dir "$ALPHA" > "$TMP/back.plan" 2>&1; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/back.plan" >&2; fail "plan for moving back exited $rc, want 0"; }
set +e; CM --from-dir "$BETA" --to-dir "$ALPHA" --apply --yes --json > "$TMP/back.json" 2> "$TMP/back.err"; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/back.err" >&2; fail "moving back exited $rc, want 0"; }
[ -f "$ASLUG/s1.jsonl" ] && [ -f "$ASLUG/s2.jsonl" ] || fail "sessions missing in the restored old session folder"
[ ! -e "$BSLUG" ] || fail "session folder of the moved-from path still exists after moving back"
[ -d "$ALPHA/src" ] && [ ! -e "$BETA" ] || fail "folder not moved back"
sleep 1
CM restore --backup "$(sed -n 's/.*"backup_id": "\([^"]*\)".*/\1/p' "$TMP/back.json")" > /dev/null || fail "restore of the move back failed"
CM restore --backup "$(sed -n 's/.*"backup_id": "\([^"]*\)".*/\1/p' "$TMP/rm.json")" > /dev/null || fail "restore of the first move failed"
same_as_snap "after undoing both moves"

step "session mode (--session s1 into gamma)"
sleep 1   # backup ids are per-second; two applies in one second are refused
set +e; CM --from-dir "$ALPHA" --to-dir "$GAMMA" --session s1 --apply --yes --json > "$TMP/sess.json" 2> "$TMP/sess.err"; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/sess.err" >&2; fail "session apply exited $rc"; }
GSLUG="$CDIR/projects/$(slug "$GAMMA")"
[ -f "$GSLUG/s1.jsonl" ] && [ -f "$GSLUG/s1/subagents/a.jsonl" ] || fail "s1 not moved into gamma"
[ ! -e "$CDIR/projects/$(slug "$ALPHA")/s1.jsonl" ] || fail "s1 still in alpha"
[ -f "$CDIR/projects/$(slug "$ALPHA")/s2.jsonl" ] || fail "s2 should stay in alpha"
grep -q "\"cwd\":\"$GAMMA\"" "$GSLUG/s1.jsonl" || fail "cwd not rewritten for moved session"
[ -d "$ALPHA" ] || fail "session mode moved the folder"
SID=$(sed -n 's/.*"backup_id": "\([^"]*\)".*/\1/p' "$TMP/sess.json")
CM restore --backup "$SID" > /dev/null || fail "session restore failed"
same_as_snap "after session restore"

step "restore keeps later Claude edits (history line, new .claude.json project)"
sleep 1
set +e; CM --from-dir "$ALPHA" --to-dir "$BETA" --apply --yes --json > "$TMP/apply2.json" 2> "$TMP/apply2.err"; rc=$?; set -e
[ "$rc" -eq 0 ] || { cat "$TMP/apply2.err" >&2; fail "second apply exited $rc"; }
B2=$(sed -n 's/.*"backup_id": "\([^"]*\)".*/\1/p' "$TMP/apply2.json")
printf '{"display":"later","project":"%s","sessionId":"g2"}\n' "$GAMMA" >> "$CDIR/history.jsonl"
sed 's|"projects": {|"projects": {"/later/trusted": {"hasTrustDialogAccepted": true},|' "$CJSON" > "$TMP/cj.new" && cat "$TMP/cj.new" > "$CJSON"
CM restore --backup "$B2" > /dev/null 2> "$TMP/restore2.err" || { cat "$TMP/restore2.err" >&2; fail "plain restore refused after normal Claude activity"; }
grep -q '"display":"later"' "$CDIR/history.jsonl" || fail "restore dropped a later history line"
grep -q '"/later/trusted"' "$CJSON" || fail "restore dropped a later .claude.json project"
grep -q "\"$ALPHA\": {" "$CJSON" && ! grep -q "\"$BETA\"" "$CJSON" || fail ".claude.json keys not moved back"
grep -q "\"project\":\"$ALPHA\"" "$CDIR/history.jsonl" || fail "history lines not moved back"
[ -d "$ALPHA/src" ] && [ ! -e "$BETA" ] || fail "folder not moved back"

step "non-interactive: no picker without a terminal"
set +e; CM list-sessions < /dev/null > "$TMP/ls.out" 2> "$TMP/ls.err"; rc=$?; set -e
[ "$rc" -eq 2 ] || fail "list-sessions with no FROM exited $rc, want 2"
grep -q -- "--from-dir is required" "$TMP/ls.err" || fail "list-sessions with no --from-dir lacks '--from-dir is required'"
set +e; CM list-sessions --json < /dev/null > "$TMP/ls.out" 2> "$TMP/ls.err"; rc=$?; set -e
[ "$rc" -eq 2 ] || fail "list-sessions --json with no FROM exited $rc, want 2"
grep -q -- "--from-dir is required" "$TMP/ls.err" || fail "list-sessions --json with no --from-dir lacks '--from-dir is required'"
CM list-sessions --from-dir "$ALPHA" --json < /dev/null | grep -q '"title"' || fail "list-sessions --json lacks a title key"
sleep 1
CM --from-dir "$ALPHA" --to-dir "$BETA" --apply --yes --json > /dev/null 2>&1 < /dev/null || fail "apply for restore-latest failed"
CM restore < /dev/null > /dev/null 2> "$TMP/rl.err" || { cat "$TMP/rl.err" >&2; fail "restore with no id and no terminal failed"; }
[ -d "$ALPHA/src" ] && [ ! -e "$BETA" ] || fail "restore without id did not restore the latest"

# stdin AND stderr both on /dev/null: a char device that is not a terminal.
# A mode-bit terminal check would open a picker here; the real one must not.
within() { perl -e 'alarm 20; exec @ARGV' -- "$@"; }
step "non-interactive: /dev/null for stdin and stderr"
set +e; within "$BIN" list-sessions --claude-dir "$CDIR" --claude-json "$CJSON" < /dev/null > /dev/null 2> /dev/null; rc=$?; set -e
[ "$rc" -eq 2 ] || fail "list-sessions (stdin+stderr /dev/null) exited $rc, want 2"
set +e; within "$BIN" < /dev/null > /dev/null 2> /dev/null; rc=$?; set -e
[ "$rc" -eq 2 ] || fail "bare claude-mv (stdin+stderr /dev/null) exited $rc, want 2"
sleep 1
CM --from-dir "$ALPHA" --to-dir "$BETA" --apply --yes --json > /dev/null 2>&1 < /dev/null || fail "apply for /dev/null restore failed"
set +e; within "$BIN" restore --claude-dir "$CDIR" --claude-json "$CJSON" < /dev/null > /dev/null 2> /dev/null; rc=$?; set -e
[ "$rc" -eq 0 ] || fail "restore (stdin+stderr /dev/null) exited $rc, want 0"
[ -d "$ALPHA/src" ] && [ ! -e "$BETA" ] || fail "restore (stdin+stderr /dev/null) did not restore the latest"

step "non-interactive: bare flags and removed forms are usage errors"
# usage_err DESC NEEDLE ARGS...: exit 2 with stdin and stderr on /dev/null
# (no picker), and again with stderr in a file that must name NEEDLE.
usage_err() {
  local desc=$1 needle=$2; shift 2
  set +e
  within "$BIN" "$@" --claude-dir "$CDIR" --claude-json "$CJSON" < /dev/null > /dev/null 2> /dev/null; rc=$?
  [ "$rc" -eq 2 ] || { set -e; fail "$desc (stdin+stderr /dev/null) exited $rc, want 2"; }
  within "$BIN" "$@" --claude-dir "$CDIR" --claude-json "$CJSON" < /dev/null > /dev/null 2> "$TMP/ue.err"; rc=$?
  set -e
  [ "$rc" -eq 2 ] || fail "$desc (stderr to a file) exited $rc, want 2"
  grep -q -- "$needle" "$TMP/ue.err" || { cat "$TMP/ue.err" >&2; fail "$desc: stderr lacks '$needle'"; }
}
usage_err "bare --from-dir" "--from-dir" --from-dir
usage_err "bare --to-dir" "--to-dir" --from-dir "$ALPHA" --to-dir
usage_err "bare --session" "--session" --from-dir "$ALPHA" --to-dir "$BETA" --session
usage_err "bare --backup" "--backup" restore --backup
usage_err "list-sessions bare --from-dir" "--from-dir" list-sessions --from-dir
usage_err "old positional FROM TO" "use --from-dir/--to-dir/--session" "$ALPHA" "$BETA"
usage_err "--pick" "use --session without a value" --pick
usage_err "--json before the subcommand" "put the subcommand first: claude-mv list-sessions" --json list-sessions

step "live session guard recognizes a real process (non-UTC machine simulated)"
# Claude records procStart in UTC; simulate a non-UTC host even when CI is UTC.
sleep 60 & LIVEPID=$!
LIVEREC="$CDIR/sessions/$LIVEPID.json"
LIVESTART=$(TZ=UTC LC_ALL=C LANG=C ps -o lstart= -p "$LIVEPID" | tr -s '[:space:]' ' ' | sed 's/^ //; s/ $//')
[ -n "$LIVESTART" ] || fail "could not read start time of pid $LIVEPID"
printf '{"pid":%s,"procStart":"%s","sessionId":"s1","cwd":"%s","kind":"interactive","status":"busy"}\n' \
  "$LIVEPID" "$LIVESTART" "$ALPHA" > "$LIVEREC"
set +e; TZ=America/Phoenix CM --from-dir "$ALPHA" --to-dir "$BETA" --json > "$TMP/live.json" 2> "$TMP/live.err"; rc=$?; set -e
[ "$rc" -eq 3 ] || { cat "$TMP/live.json" "$TMP/live.err" >&2; fail "plan with a live session exited $rc, want 3"; }
grep -q '"live_session"' "$TMP/live.json" || fail "plan lacks a live_session blocked entry"
kill "$LIVEPID" 2>/dev/null || true; wait "$LIVEPID" 2>/dev/null || true; LIVEPID=""
rm -f "$LIVEREC"

step "install-skill --dir"
"$BIN" install-skill --dir "$TMP/skilldir" > /dev/null || fail "install-skill failed"
[ -s "$TMP/skilldir/skills/claude-mv/SKILL.md" ] || fail "SKILL.md missing"
[ -s "$TMP/skilldir/commands/claude-mv.md" ] || fail "slash command missing"

echo "SMOKE OK"
