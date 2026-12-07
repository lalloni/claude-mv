package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runSkill(t *testing.T, home, cwd string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	env := Env{Home: home, IsTTY: func() bool { return false }, Version: "v7",
		Cwd: func() (string, error) { return cwd, nil }}
	code := Run(append([]string{"install-skill"}, args...), strings.NewReader(""), &out, &errb, env)
	return code, out.String(), errb.String()
}

func TestInstallSkillUserScopeJSON(t *testing.T) {
	home := t.TempDir()
	code, out, errs := runSkill(t, home, t.TempDir(), "--json")
	if code != 0 {
		t.Fatalf("code=%d err=%s", code, errs)
	}
	var res struct{ Written []string }
	dec := json.NewDecoder(strings.NewReader(out))
	if err := dec.Decode(&res); err != nil || dec.More() || len(res.Written) != 2 {
		t.Fatalf("out=%q err=%v", out, err)
	}
	for _, p := range res.Written {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o644 || !strings.HasPrefix(p, filepath.Join(home, ".claude")) {
			t.Fatalf("%s %v %v", p, fi, err)
		}
		b, _ := os.ReadFile(p)
		if !strings.Contains(string(b), "claude-mv v7") {
			t.Fatalf("no version stamp in %s", p)
		}
	}
}

func TestInstallSkillProjectScopeAndDir(t *testing.T) {
	root := t.TempDir()
	os.Mkdir(filepath.Join(root, ".git"), 0o755)
	sub := filepath.Join(root, "x")
	os.Mkdir(sub, 0o755)
	code, out, _ := runSkill(t, t.TempDir(), sub, "--scope", "project")
	if code != 0 || !strings.Contains(out, filepath.Join(root, ".claude", "skills", "claude-mv", "SKILL.md")) {
		t.Fatalf("code=%d out=%s", code, out)
	}
	d := t.TempDir()
	code, _, _ = runSkill(t, t.TempDir(), sub, "--dir", d)
	if code != 0 || !exists(filepath.Join(d, "commands", "claude-mv.md")) {
		t.Fatalf("code=%d", code)
	}
}

func TestInstallSkillInvalidScopeExits2(t *testing.T) {
	code, out, errs := runSkill(t, t.TempDir(), t.TempDir(), "--scope", "bogus")
	if code != 2 || out != "" || errs == "" {
		t.Fatalf("code=%d out=%q err=%q", code, out, errs)
	}
}

func TestInstallSkillRejectsPositionals(t *testing.T) {
	code, _, errs := runSkill(t, t.TempDir(), t.TempDir(), "extra")
	if code != 2 || !strings.Contains(errs, `unexpected argument "extra"`) {
		t.Fatalf("code=%d err=%q", code, errs)
	}
}
