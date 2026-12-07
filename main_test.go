package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// TestNoPickerWithDevNull builds the real binary and runs it with stdin and
// stderr both on /dev/null. /dev/null is a character device but not a
// terminal, so a missing or bare flag must be a usage error (exit 2), never a
// picker.
func TestNoPickerWithDevNull(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping binary build in short mode")
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skip("go not available to build the binary")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "claude-mv")
	if out, err := exec.Command(goBin, "build", "-o", bin, ".").CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	cdir := filepath.Join(dir, "home", ".claude")
	if err := os.MkdirAll(filepath.Join(cdir, "projects"), 0o755); err != nil {
		t.Fatal(err)
	}
	cjson := filepath.Join(dir, "home", ".claude.json")
	if err := os.WriteFile(cjson, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	flags := []string{"--claude-dir", cdir, "--claude-json", cjson}
	cases := [][]string{
		nil,
		{"list-sessions"},
		{"list-sessions", "--from-dir"},
		{"--from-dir"},
		{"--from-dir", "x", "--to-dir"},
		{"--from-dir", "x", "--to-dir", "y", "--session"},
		{"restore", "--backup"},
		{"--pick"},
		{"x", "y"},
	}
	for _, c := range cases {
		args := c
		if c != nil {
			args = append(append([]string{}, c...), flags...)
		}
		in, err := os.Open(os.DevNull)
		if err != nil {
			t.Fatal(err)
		}
		errf, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command(bin, args...)
		cmd.Env = append(os.Environ(), "HOME="+filepath.Join(dir, "home"))
		cmd.Stdin, cmd.Stderr = in, errf
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- cmd.Wait() }()
		select {
		case err := <-done:
			var ee *exec.ExitError
			if !errors.As(err, &ee) || ee.ExitCode() != 2 {
				t.Errorf("args %v: err %v, want exit 2", args, err)
			}
		case <-time.After(20 * time.Second):
			_ = cmd.Process.Kill()
			t.Errorf("args %v: timed out (a picker was probably opened)", args)
		}
		in.Close()
		errf.Close()
	}
}
