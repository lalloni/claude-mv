//go:build darwin || linux || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// These tests drive the real binary under a pseudo-terminal: stdin and stderr
// are the terminal, stdout is a pipe (the `claude-mv list-sessions | less`
// case). They guard the wiring that unit tests with an injected Env cannot:
// that the picker really opens when it should.

const mainPtyTimeout = 15 * time.Second

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type mainPty struct {
	t      *testing.T
	ptmx   *os.File
	cmd    *exec.Cmd
	screen syncBuf
	stdout syncBuf
	done   chan struct{}
	err    error
}

type ptyFixture struct {
	home, claudeDir, claudeJSON string
	alpha, beta                 string
}

// newPtyFixture builds a fake HOME in a temp dir with two projects.
func newPtyFixture(t *testing.T) ptyFixture {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	fx := ptyFixture{
		home:       filepath.Join(root, "home"),
		claudeDir:  filepath.Join(root, "home", ".claude"),
		claudeJSON: filepath.Join(root, "home", ".claude.json"),
		alpha:      filepath.Join(root, "work", "alpha"),
		beta:       filepath.Join(root, "work", "beta"),
	}
	for _, p := range []struct{ cwd, id, prompt string }{
		{fx.alpha, "alpha-s1", "alpha prompt"},
		{fx.beta, "beta-s1", "beta prompt"},
	} {
		if err := os.MkdirAll(p.cwd, 0o755); err != nil {
			t.Fatal(err)
		}
		slug := strings.Map(func(r rune) rune {
			if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
				return r
			}
			return '-'
		}, p.cwd)
		dir := filepath.Join(fx.claudeDir, "projects", slug)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		line := fmt.Sprintf(`{"type":"user","cwd":%q,"sessionId":%q,"message":{"role":"user","content":%q}}`+"\n", p.cwd, p.id, p.prompt)
		if err := os.WriteFile(filepath.Join(dir, p.id+".jsonl"), []byte(line), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(fx.claudeJSON, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	return fx
}

var (
	mainBinOnce sync.Once
	mainBinDir  string
	mainBin     string
	mainBinErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if mainBinDir != "" {
		_ = os.RemoveAll(mainBinDir)
	}
	os.Exit(code)
}

func buildMainBinary(t *testing.T) string {
	t.Helper()
	mainBinOnce.Do(func() {
		mainBinDir, mainBinErr = os.MkdirTemp("", "claude-mv-pty-")
		if mainBinErr != nil {
			return
		}
		mainBin = filepath.Join(mainBinDir, "claude-mv")
		if out, err := exec.Command("go", "build", "-o", mainBin, ".").CombinedOutput(); err != nil {
			mainBinErr = fmt.Errorf("go build: %v\n%s", err, out)
		}
	})
	if mainBinErr != nil {
		t.Fatal(mainBinErr)
	}
	return mainBin
}

// startMain runs the binary with stdin and stderr on a fresh pty and stdout
// on a pipe.
func startMain(t *testing.T, fx ptyFixture, args ...string) *mainPty {
	t.Helper()
	if testing.Short() {
		t.Skip("pty test skipped in -short mode")
	}
	bin := buildMainBinary(t)
	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("cannot allocate a pseudo-terminal: %v", err)
	}
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 30, Cols: 200}); err != nil {
		t.Fatal(err)
	}
	r := &mainPty{t: t, ptmx: ptmx, done: make(chan struct{})}
	full := append(append([]string{}, args...), "--claude-dir", fx.claudeDir, "--claude-json", fx.claudeJSON)
	cmd := exec.Command(bin, full...)
	cmd.Dir = fx.home
	cmd.Env = []string{"HOME=" + fx.home, "PATH=/usr/bin:/bin", "TERM=xterm-256color"}
	cmd.Stdin, cmd.Stderr = tty, tty
	cmd.Stdout = &r.stdout // a pipe from the child's point of view
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	r.cmd = cmd
	go r.pump()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	_ = tty.Close() // the child holds its own copies
	go func() {
		r.err = cmd.Wait()
		close(r.done)
	}()
	t.Cleanup(func() {
		select {
		case <-r.done:
		default:
			_ = cmd.Process.Kill()
			<-r.done
		}
		_ = ptmx.Close()
	})
	return r
}

// pump copies terminal output into screen and answers cursor position
// queries (ESC[6n) like a real terminal, which fzf waits for.
func (r *mainPty) pump() {
	buf := make([]byte, 4096)
	var all []byte
	answered := 0
	for {
		n, err := r.ptmx.Read(buf)
		if n > 0 {
			all = append(all, buf[:n]...)
			_, _ = r.screen.Write(buf[:n])
			for {
				i := bytes.Index(all[answered:], []byte("\x1b[6n"))
				if i < 0 {
					break
				}
				answered += i + len("\x1b[6n")
				_, _ = r.ptmx.Write([]byte("\x1b[1;1R"))
			}
		}
		if err != nil {
			return
		}
	}
}

func (r *mainPty) waitScreen(offset int, sub string) int {
	r.t.Helper()
	deadline := time.Now().Add(mainPtyTimeout)
	for time.Now().Before(deadline) {
		s := r.screen.String()
		if offset <= len(s) {
			if i := strings.Index(s[offset:], sub); i >= 0 {
				return offset + i + len(sub)
			}
		}
		select {
		case <-r.done:
			r.t.Fatalf("exited (%v) before the screen showed %q\nscreen: %q\nstdout: %q", r.err, sub, r.screen.String(), r.stdout.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	r.t.Fatalf("timeout waiting for %q\nscreen: %q", sub, r.screen.String())
	return 0
}

func (r *mainPty) typeKeys(s string) {
	r.t.Helper()
	if _, err := r.ptmx.Write([]byte(s)); err != nil {
		r.t.Fatalf("write to pty: %v", err)
	}
}

// wait returns the exit code once the process has exited.
func (r *mainPty) wait() int {
	r.t.Helper()
	select {
	case <-r.done:
	case <-time.After(mainPtyTimeout):
		_ = r.cmd.Process.Kill()
		r.t.Fatalf("timeout waiting for exit\nscreen: %q\nstdout: %q", r.screen.String(), r.stdout.String())
	}
	if r.err == nil {
		return 0
	}
	if ee, ok := r.err.(*exec.ExitError); ok {
		return ee.ExitCode()
	}
	r.t.Fatalf("wait: %v", r.err)
	return -1
}

func (r *mainPty) assertCookedTerminal() {
	r.t.Helper()
	tio, err := unix.IoctlGetTermios(int(r.ptmx.Fd()), ioctlGetTermios)
	if err != nil {
		r.t.Fatalf("get termios: %v", err)
	}
	if tio.Lflag&unix.ICANON == 0 || tio.Lflag&unix.ECHO == 0 {
		r.t.Fatalf("terminal left in raw mode: lflag=%#x", tio.Lflag)
	}
}

func TestListSessionsOpensPickerWithPipedStdout(t *testing.T) {
	fx := newPtyFixture(t)
	r := startMain(t, fx, "list-sessions")
	off := r.waitScreen(0, "FROM>")
	off = r.waitScreen(off, "2/2")
	r.typeKeys("'work/beta") // exact match: a fuzzy "beta" also matches the alpha path
	off = r.waitScreen(off, "1/2")
	r.typeKeys("\r")
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nscreen: %q", code, r.screen.String())
	}
	if out := r.stdout.String(); !strings.Contains(out, "beta-s1") || strings.Contains(out, "alpha-s1") || !strings.Contains(out, "beta prompt") {
		t.Fatalf("stdout = %q", out)
	}
	if !strings.Contains(r.screen.String(), "FROM: "+fx.beta) {
		t.Fatalf("no FROM echo on the terminal: %q", r.screen.String())
	}
	if strings.Contains(r.stdout.String(), "FROM:") {
		t.Fatalf("echo leaked to stdout: %q", r.stdout.String())
	}
	r.assertCookedTerminal()
}

func TestPickerEscAbortsWithExit0(t *testing.T) {
	fx := newPtyFixture(t)
	r := startMain(t, fx, "list-sessions")
	off := r.waitScreen(0, "FROM>")
	r.waitScreen(off, "2/2")
	r.typeKeys("\x1b")
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nscreen: %q", code, r.screen.String())
	}
	if !strings.Contains(r.screen.String(), "Aborted.") {
		t.Fatalf("no Aborted. message: %q", r.screen.String())
	}
	if out := r.stdout.String(); out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	r.assertCookedTerminal()
}

func TestJSONOnTerminalNeverOpensPicker(t *testing.T) {
	fx := newPtyFixture(t)
	start := time.Now()
	r := startMain(t, fx, "list-sessions", "--json")
	if code := r.wait(); code != 2 {
		t.Fatalf("exit %d, want 2\nscreen: %q", code, r.screen.String())
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("did not exit promptly")
	}
	if strings.Contains(r.screen.String(), "FROM>") || r.stdout.String() != "" {
		t.Fatalf("picker opened or stdout used: screen=%q stdout=%q", r.screen.String(), r.stdout.String())
	}
}

// A bare --from-dir (written without a value) opens the project picker when
// stdin and stderr are terminals, like a missing one.
func TestBareFromDirOpensPickerWithPipedStdout(t *testing.T) {
	fx := newPtyFixture(t)
	r := startMain(t, fx, "list-sessions", "--from-dir")
	off := r.waitScreen(0, "FROM>")
	off = r.waitScreen(off, "2/2")
	r.typeKeys("'work/beta")
	off = r.waitScreen(off, "1/2")
	r.typeKeys("\r")
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nscreen: %q", code, r.screen.String())
	}
	if out := r.stdout.String(); !strings.Contains(out, "beta-s1") || strings.Contains(out, "alpha-s1") || !strings.Contains(out, "beta prompt") {
		t.Fatalf("stdout = %q", out)
	}
	if !strings.Contains(r.screen.String(), "FROM: "+fx.beta) {
		t.Fatalf("no FROM echo on the terminal: %q", r.screen.String())
	}
	if strings.Contains(r.stdout.String(), "FROM:") {
		t.Fatalf("echo leaked to stdout: %q", r.stdout.String())
	}
	r.assertCookedTerminal()
}

func TestBareFromDirEscAbortsWithExit0(t *testing.T) {
	fx := newPtyFixture(t)
	r := startMain(t, fx, "list-sessions", "--from-dir")
	off := r.waitScreen(0, "FROM>")
	r.waitScreen(off, "2/2")
	r.typeKeys("\x1b")
	if code := r.wait(); code != 0 {
		t.Fatalf("exit %d\nscreen: %q", code, r.screen.String())
	}
	if !strings.Contains(r.screen.String(), "Aborted.") {
		t.Fatalf("no Aborted. message: %q", r.screen.String())
	}
	if out := r.stdout.String(); out != "" {
		t.Fatalf("stdout = %q, want empty", out)
	}
	r.assertCookedTerminal()
}

func TestBareFromDirWithJSONNeverOpensPicker(t *testing.T) {
	fx := newPtyFixture(t)
	start := time.Now()
	r := startMain(t, fx, "list-sessions", "--from-dir", "--json")
	if code := r.wait(); code != 2 {
		t.Fatalf("exit %d, want 2\nscreen: %q", code, r.screen.String())
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("did not exit promptly")
	}
	if strings.Contains(r.screen.String(), "FROM>") || r.stdout.String() != "" {
		t.Fatalf("picker opened or stdout used: screen=%q stdout=%q", r.screen.String(), r.stdout.String())
	}
	if !strings.Contains(r.screen.String(), "--from-dir") {
		t.Fatalf("usage error does not name --from-dir: %q", r.screen.String())
	}
}
