package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"claude-mv/internal/picker"
)

func TestListSessionsFromDirFlag(t *testing.T) {
	w := newSessionWorld(t)
	code, out, errs := w.run("list-sessions", "--from-dir", w.from)
	if code != 0 || !strings.Contains(out, "s1") || errs != "" {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	code, out, _ = w.run("list-sessions", "--from-dir="+w.from, "--json")
	if code != 0 || !strings.Contains(out, `"id"`) {
		t.Fatalf("code=%d out=%s", code, out)
	}
}

func TestListSessionsMissingFromDirNonInteractiveExits2(t *testing.T) {
	w, _ := newPickWorld(t)
	for _, tc := range []struct {
		tty  bool
		args []string
	}{
		{false, []string{"list-sessions"}},
		{false, []string{"list-sessions", "--from-dir"}},
		{true, []string{"list-sessions", "--json"}},
		{true, []string{"list-sessions", "--from-dir", "--json"}},
	} {
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, tc.tty, tc.args...)
		want := "claude-mv: --from-dir is required (or, at a terminal without --json, choose it)\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", tc.args, code, len(fake.Calls), out, errs)
		}
	}
}

func TestListSessionsBareFromDirOpensPicker(t *testing.T) {
	for _, bare := range []string{"--from-dir", "--from-dir="} {
		w, _ := newPickWorld(t)
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, true, "list-sessions", bare)
		if code != 0 || len(fake.Calls) != 1 || fake.Calls[0].Opts.Prompt != "FROM> " {
			t.Fatalf("%s: code=%d calls=%d err=%s", bare, code, len(fake.Calls), errs)
		}
		if !strings.Contains(out, "s1") || !strings.Contains(errs, "FROM: "+w.from) {
			t.Fatalf("%s: out=%s err=%s", bare, out, errs)
		}
	}
}

func TestListSessionsPositionalRejectedWithHint(t *testing.T) {
	w := newSessionWorld(t)
	code, out, errs := w.run("list-sessions", w.from)
	if code != 2 || out != "" || !strings.Contains(errs, `unexpected argument "`+w.from+`"`) || !strings.Contains(errs, "--from-dir") {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestRestoreBackupFlagRestoresThatBackup(t *testing.T) {
	w, other := newPickWorld(t)
	oldID, _, other2 := independentBackups(t, w, other)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "restore", "--backup", oldID)
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) || exists(w.to) || exists(other) || !exists(other2) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestoreBareBackupOpensPicker(t *testing.T) {
	for _, bare := range []string{"--backup", "--backup="} {
		w := newWorld(t)
		oldID, newID := twoBackups(t, w)
		fake := &picker.Fake{Select: []int{1}}
		code, out, errs := w.runWith(fake, true, "restore", bare)
		if code != 0 || len(fake.Calls) != 1 || !strings.Contains(errs, "BACKUP: "+oldID) || strings.Contains(out, "BACKUP:") || newID == "" {
			t.Fatalf("%s: code=%d calls=%d out=%s err=%s", bare, code, len(fake.Calls), out, errs)
		}
	}
}

func TestRestoreBareBackupNonInteractiveExits2(t *testing.T) {
	w := newWorld(t)
	twoBackups(t, w)
	for _, tc := range []struct {
		tty  bool
		args []string
	}{
		{false, []string{"restore", "--backup"}},
		{true, []string{"restore", "--backup", "--json"}},
		{false, []string{"restore", "--backup", "--force"}},
	} {
		fake := &picker.Fake{Select: []int{0}}
		code, out, errs := w.runWith(fake, tc.tty, tc.args...)
		want := "claude-mv: --backup needs a backup id (or, at a terminal without --json, choose it)\n"
		if code != 2 || out != "" || !strings.HasPrefix(errs, want) || len(fake.Calls) != 0 {
			t.Fatalf("%v: code=%d calls=%d out=%q err=%q", tc.args, code, len(fake.Calls), out, errs)
		}
	}
}

func TestRestoreNoFlagNonInteractiveRestoresLatest(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, false, "restore")
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) || exists(w.to) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestoreNoFlagInteractiveOpensPicker(t *testing.T) {
	w := newWorld(t)
	_, newID := twoBackups(t, w)
	fake := &picker.Fake{Select: []int{0}}
	code, _, errs := w.runWith(fake, true, "restore")
	if code != 0 || len(fake.Calls) != 1 || !strings.Contains(errs, "BACKUP: "+newID) {
		t.Fatalf("code=%d calls=%d err=%s", code, len(fake.Calls), errs)
	}
}

func TestRestoreJSONNeverCallsPicker(t *testing.T) {
	w := newWorld(t)
	if code, _, e := w.run("--from-dir", w.from, "--to-dir", w.to, "--apply", "--yes"); code != 0 {
		t.Fatal(e)
	}
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true, "restore", "--json")
	if code != 0 || len(fake.Calls) != 0 || !exists(w.from) || !strings.Contains(out, `"restored"`) {
		t.Fatalf("code=%d calls=%d out=%s err=%s", code, len(fake.Calls), out, errs)
	}
}

func TestRestorePositionalRejectedWithHint(t *testing.T) {
	w := newWorld(t)
	code, _, errs := w.run("restore", "20261130T180000Z")
	if code != 2 || !strings.Contains(errs, "unexpected argument") || !strings.Contains(errs, "--backup") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestInstallSkillScopeAndDirNeedValue(t *testing.T) {
	for _, args := range [][]string{{"--scope"}, {"--dir"}, {"--scope", "--json"}, {"--dir=", "--json"}, {"--json", "--scope="}} {
		home := t.TempDir()
		code, out, errs := runSkill(t, home, t.TempDir(), args...)
		if code != 2 || out != "" || !strings.Contains(errs, " needs a value") {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errs)
		}
		if exists(filepath.Join(home, ".claude")) {
			t.Fatalf("%v: wrote files", args)
		}
	}
}

func TestInstallSkillFlagsStillWork(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, ".git"), 0o755)
	code, out, errs := runSkill(t, t.TempDir(), root, "--scope=project", "--json")
	if code != 0 || !strings.Contains(out, filepath.Join(root, ".claude", "skills", "claude-mv", "SKILL.md")) {
		t.Fatalf("code=%d out=%s err=%s", code, out, errs)
	}
	d := t.TempDir()
	code, _, errs = runSkill(t, t.TempDir(), root, "--dir", d, "--scope", "user")
	if code != 0 || !exists(filepath.Join(d, "commands", "claude-mv.md")) {
		t.Fatalf("code=%d err=%s", code, errs)
	}
}

func TestBackupsRejectsPositionals(t *testing.T) {
	w := newWorld(t)
	code, out, errs := w.run("backups", "x")
	if code != 2 || out != "" || !strings.Contains(errs, `unexpected argument "x"`) {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestSubcommandHelpListsItsFlagsOnStdout(t *testing.T) {
	w := newWorld(t)
	for cmd, flags := range map[string][]string{
		"list-sessions": {"--from-dir", "--json", "--claude-dir"},
		"restore":       {"--backup", "--force", "--json"},
		"backups":       {"--json", "--claude-json"},
		"install-skill": {"--scope", "--dir", "--json"},
	} {
		for _, h := range []string{"-h", "--help"} {
			code, out, errs := w.run(cmd, h)
			if code != 0 || errs != "" || !strings.Contains(out, "Usage:\n  claude-mv "+cmd) {
				t.Fatalf("%s %s: code=%d out=%q err=%q", cmd, h, code, out, errs)
			}
			for _, f := range flags {
				if !strings.Contains(out, f) {
					t.Fatalf("%s %s: help lacks %s:\n%s", cmd, h, f, out)
				}
			}
		}
	}
}

func TestRunNoArgsInteractiveStartsMove(t *testing.T) {
	w, _ := newPickWorld(t)
	to := filepath.Join(w.base, "work", "fresh")
	w.stdin = to + "\n"
	fake := &picker.Fake{Select: []int{0}}
	code, out, errs := w.runWith(fake, true)
	if code != 0 || len(fake.Calls) != 1 || fake.Calls[0].Opts.Prompt != "FROM> " || !strings.Contains(out, "Plan: move Claude state from "+w.from+" to "+to) {
		t.Fatalf("code=%d calls=%d out=%s err=%s", code, len(fake.Calls), out, errs)
	}
}

func TestRunNoArgsNonInteractiveUsageExits2(t *testing.T) {
	var out, errb bytes.Buffer
	env := Env{Home: t.TempDir(), IsTTY: func() bool { return false }}
	code := Run(nil, strings.NewReader(""), &out, &errb, env)
	if code != 2 || out.String() != "" || errb.String() != usage {
		t.Fatalf("code=%d out=%q err=%q", code, out.String(), errb.String())
	}
}

func TestHelpListsNewSurface(t *testing.T) {
	code, out, _ := run("help")
	if code != 0 {
		t.Fatalf("code=%d", code)
	}
	for _, want := range []string{"--from-dir", "--to-dir", "--session", "--backup", "--grep", "--no-mv", "--apply", "--yes", "--force", "--json", "--claude-dir", "--claude-json", "--scope", "--dir"} {
		if !strings.Contains(out, want) {
			t.Errorf("usage lacks %s", want)
		}
	}
	for _, bad := range []string{"--pick", "FROM TO", "[FROM]", "restore [ID]"} {
		if strings.Contains(out, bad) {
			t.Errorf("usage still has %q", bad)
		}
	}
}

func TestUnknownSubcommandLikePositionalIsUsageError(t *testing.T) {
	for _, args := range [][]string{{"bogus"}, {"bogus", "--json"}, {"--json", "bogus"}} {
		code, out, errs := run(args...)
		if code != 2 || out != "" || !strings.Contains(errs, `unexpected argument "bogus"`) {
			t.Fatalf("%v: code=%d out=%q err=%q", args, code, out, errs)
		}
	}
}

func TestSubcommandAfterFlagGetsPutFirstHint(t *testing.T) {
	w := newWorld(t)
	for _, name := range []string{"list-sessions", "restore", "backups", "install-skill", "version", "help"} {
		for _, args := range [][]string{{"--json", name}, {"--claude-dir", w.base, name}, {"--json", name, "--from-dir", "x"}} {
			code, _, errs := w.run(args...)
			want := "unexpected argument \"" + name + "\"\nput the subcommand first: claude-mv " + name + " [flags]\n"
			if code != 2 || !strings.Contains(errs, want) {
				t.Fatalf("%v: code=%d err=%q", args, code, errs)
			}
		}
	}
}

func TestPickHintIsPerCommand(t *testing.T) {
	w := newWorld(t)
	for _, tc := range []struct {
		args []string
		hint string
	}{
		{[]string{"--pick"}, "use --session without a value"},
		{[]string{"restore", "--pick"}, "use --backup without a value"},
		{[]string{"list-sessions", "--pick"}, "use --from-dir without a value"},
	} {
		code, _, errs := w.run(tc.args...)
		if code != 2 || !strings.Contains(errs, "--pick was removed\n"+tc.hint+"\n") {
			t.Fatalf("%v: code=%d err=%q", tc.args, code, errs)
		}
	}
}

func TestInstallSkillStrayWordHint(t *testing.T) {
	code, _, errs := runSkill(t, t.TempDir(), t.TempDir(), "user")
	if code != 2 || !strings.Contains(errs, "unexpected argument \"user\"\nuse --scope user|project\n") {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}

func TestRestoreHelpBackupText(t *testing.T) {
	w := newWorld(t)
	_, out, _ := w.run("restore", "-h")
	if !strings.Contains(out, "absent: picker at a terminal, else the latest") {
		t.Fatalf("help = %q", out)
	}
}
