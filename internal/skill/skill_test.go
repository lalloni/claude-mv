package skill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func read(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestInstallUserScopePaths(t *testing.T) {
	home := t.TempDir()
	got, err := Install(ScopeUser, "", home, "/ignored", "v1")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		filepath.Join(home, ".claude", "skills", "claude-mv", "SKILL.md"),
		filepath.Join(home, ".claude", "commands", "claude-mv.md"),
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %v want %v", got, want)
	}
	for _, p := range want {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o644 {
			t.Fatalf("%s: %v %v", p, fi, err)
		}
	}
}

func TestInstallProjectScopeUsesGitRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(root, "a", "b")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := Install(ScopeProject, "", t.TempDir(), sub, "v1")
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != filepath.Join(root, ".claude", "skills", "claude-mv", "SKILL.md") {
		t.Fatalf("got %v", got)
	}
	// .git as a file (worktree) also counts; no repo falls back to cwd.
	wt := t.TempDir()
	os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: x"), 0o644)
	got, _ = Install(ScopeProject, "", t.TempDir(), wt, "v1")
	if got[1] != filepath.Join(wt, ".claude", "commands", "claude-mv.md") {
		t.Fatalf("got %v", got)
	}
	plain := t.TempDir()
	got, _ = Install(ScopeProject, "", t.TempDir(), plain, "v1")
	if got[1] != filepath.Join(plain, ".claude", "commands", "claude-mv.md") {
		t.Fatalf("got %v", got)
	}
}

func TestInstallDirOverride(t *testing.T) {
	d := t.TempDir()
	got, err := Install(ScopeUser, d, t.TempDir(), t.TempDir(), "v1")
	if err != nil {
		t.Fatal(err)
	}
	if got[0] != filepath.Join(d, "skills", "claude-mv", "SKILL.md") || got[1] != filepath.Join(d, "commands", "claude-mv.md") {
		t.Fatalf("got %v", got)
	}
}

func TestInstallInvalidScope(t *testing.T) {
	if _, err := Install(Scope("bogus"), "", t.TempDir(), t.TempDir(), "v1"); err == nil {
		t.Fatal("want error")
	}
}

func TestInstallOverwritesAndStampsVersion(t *testing.T) {
	d := t.TempDir()
	if _, err := Install(ScopeUser, d, "", "", "v1"); err != nil {
		t.Fatal(err)
	}
	got, err := Install(ScopeUser, d, "", "", "v2")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range got {
		s := read(t, p)
		if !strings.Contains(s, "claude-mv v2") || strings.Contains(s, "claude-mv v1") {
			t.Fatalf("%s: %s", p, s)
		}
	}
}

func rendered(t *testing.T) (string, string) {
	t.Helper()
	got, err := Install(ScopeUser, t.TempDir(), "", "", "v9")
	if err != nil {
		t.Fatal(err)
	}
	return read(t, got[0]), read(t, got[1])
}

func TestTemplateMentionsExit3Flow(t *testing.T) {
	s, _ := rendered(t)
	for _, frag := range []string{
		"exit code 3", "separate terminal", "claude-mv --from-dir FROM --to-dir TO --apply",
		"--apply --yes --json", "claude-mv restore", "claude-mv backups",
		"live_session", "list-sessions", "backup_id", "resume_hint",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
}

func TestSkillFrontmatter(t *testing.T) {
	s, _ := rendered(t)
	if !strings.HasPrefix(s, "---\n") {
		t.Fatalf("no frontmatter: %q", s[:20])
	}
	end := strings.Index(s[4:], "\n---\n")
	if end < 0 {
		t.Fatal("frontmatter not closed")
	}
	fm := s[4 : 4+end]
	if !strings.Contains(fm, "name: claude-mv\n") || !strings.Contains(fm, "description: ") {
		t.Fatalf("frontmatter: %s", fm)
	}
	if !strings.Contains(s, "--yes") {
		t.Error("missing --yes")
	}
}

func TestCommandTemplate(t *testing.T) {
	_, c := rendered(t)
	for _, frag := range []string{"---\n", "description: ", "argument-hint: --from-dir <DIR> --to-dir <DIR> [--session ID ...]", "$ARGUMENTS", "claude-mv v9"} {
		if !strings.Contains(c, frag) {
			t.Errorf("command missing %q", frag)
		}
	}
}

func TestInstallUserScopeNeedsHome(t *testing.T) {
	if _, err := Install(ScopeUser, "", "", t.TempDir(), "v1"); err == nil || !strings.Contains(err.Error(), "home directory") {
		t.Fatalf("err %v", err)
	}
	if _, err := Install(ScopeUser, t.TempDir(), "", t.TempDir(), "v1"); err != nil {
		t.Fatalf("--dir should not need home: %v", err)
	}
}

func TestSkillTextCoversApplyHandoverAndErrors(t *testing.T) {
	s, c := rendered(t)
	for _, frag := range []string{
		"`session_ids`", "`--session ID`", "never `--grep`", "printed on stderr",
		"exit code 1", "`.claude.json` changed", "re-plan", "retry once",
		"rollback FAILED", "`claude-mv restore --backup ID --force`", "and stop",
		"every entry in `blocked`", "`warnings`", "shell-quote",
		"`install-skill`",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
	for _, frag := range []string{"`session_ids`", "never `--grep`", "`warnings`", "every entry in `blocked`", "exit code 1", "shell-quote"} {
		if !strings.Contains(c, frag) {
			t.Errorf("command missing %q", frag)
		}
	}
}

func TestSkillSaysPickersAreInteractiveOnly(t *testing.T) {
	s, c := rendered(t)
	for _, frag := range []string{
		"fuzzy pickers open only for a human at a terminal",
		"Claude runs without a terminal",
		"never rely on a picker",
		"never try to answer one",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
	if !strings.Contains(c, "explicit value for every flag") {
		t.Error("command template missing the explicit-values rule")
	}
}

func TestSkillUndoPrefersExplicitBackup(t *testing.T) {
	s, c := rendered(t)
	for _, frag := range []string{
		"confirm with the user first",
		"Add `--force` only after the user has reviewed it and confirmed",
		"Never run `--force` without their confirmation",
		"Backups are never deleted automatically",
		"claude-mv backups --json",
		"id, mode, from -> to and whether it is `applied`",
		"never plain `claude-mv restore`",
		"`claude-mv restore --backup ID`",
		"may already be restored",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
	if strings.Contains(s, "`claude-mv restore` undoes the latest apply") {
		t.Error("SKILL.md still tells Claude to run plain restore")
	}
	if strings.Contains(c, "restore") && !strings.Contains(c, "restore --backup") {
		t.Error("command mentions restore without --backup")
	}
}

func TestSkillBareFlagRuleHasRestoreException(t *testing.T) {
	s, _ := rendered(t)
	if !strings.Contains(s, "except `restore` without `--backup`, which restores the latest backup") {
		t.Error("SKILL.md lacks the restore exception to the usage-error rule")
	}
}

func TestSkillPinsExit3DoNotApply(t *testing.T) {
	s, _ := rendered(t)
	for _, frag := range []string{"DO NOT apply", "exit code 3", "separate terminal"} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
}

func TestSkillUsesExplicitFlags(t *testing.T) {
	s, c := rendered(t)
	for name, doc := range map[string]string{"SKILL.md": s, "command": c} {
		for _, frag := range []string{"--from-dir", "--to-dir", "--session"} {
			if !strings.Contains(doc, frag) {
				t.Errorf("%s missing %q", name, frag)
			}
		}
		for _, bad := range []string{"--pick", "FROM TO", "FROM and TO", "./name", "<FROM>", "<TO>"} {
			if strings.Contains(doc, bad) {
				t.Errorf("%s still contains %q", name, bad)
			}
		}
	}
	if !strings.Contains(s, "--backup") {
		t.Error("SKILL.md missing --backup")
	}
	if strings.Contains(s, "named like a subcommand") {
		t.Error("SKILL.md still has the reserved-subcommand sentence")
	}
	for _, frag := range []string{
		"claude-mv --from-dir FROM --to-dir TO --json",
		"claude-mv list-sessions --from-dir DIR --json",
		"claude-mv restore --backup ID",
		"`list-sessions`, `restore`, `backups` and `install-skill`) must be the first argument",
		"--flag=value",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
}

func TestSkillForbidsBareFlags(t *testing.T) {
	s, c := rendered(t)
	for _, frag := range []string{
		"bare flag",
		"`--from-dir`, `--to-dir`, `--session` or `--backup` without a value",
		"opens a picker only a human can answer",
		"ALWAYS give every value explicitly",
		"never rely on a picker",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
	if !strings.Contains(c, "bare flag") || !strings.Contains(c, "explicit value for every flag") {
		t.Error("command template must forbid bare flags")
	}
}

func TestSkillExit3HandoverUsesFlags(t *testing.T) {
	s, c := rendered(t)
	for name, doc := range map[string]string{"SKILL.md": s, "command": c} {
		for _, frag := range []string{"`session_ids`", "--session ID", "never `--grep`"} {
			if !strings.Contains(doc, frag) {
				t.Errorf("%s missing %q", name, frag)
			}
		}
	}
	for _, frag := range []string{
		"claude-mv --from-dir FROM --to-dir TO --apply",
		"one `--session ID` flag for each id in the plan's `session_ids`",
	} {
		if !strings.Contains(s, frag) {
			t.Errorf("SKILL.md missing %q", frag)
		}
	}
	if !strings.Contains(c, "claude-mv --from-dir FROM --to-dir TO --apply") {
		t.Error("command missing the flag-form hand-over command")
	}
}

func TestCommandArgumentHint(t *testing.T) {
	_, c := rendered(t)
	if !strings.Contains(c, "argument-hint: --from-dir <DIR> --to-dir <DIR> [--session ID ...]\n") {
		t.Errorf("command argument-hint wrong:\n%s", c)
	}
}

func TestSkillRelaysKeptSourceFolders(t *testing.T) {
	s, c := rendered(t)
	for name, text := range map[string]string{"SKILL.md": s, "command": c} {
		for _, frag := range []string{
			"every entry in `source_dirs_kept`",
			"slug and reason",
			"Never delete a kept folder yourself",
		} {
			if !strings.Contains(text, frag) {
				t.Errorf("%s missing %q", name, frag)
			}
		}
	}
	if !strings.Contains(s, "`source changed after copy`") {
		t.Error("SKILL.md does not explain the source-changed reason")
	}
}
