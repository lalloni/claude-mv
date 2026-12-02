//go:build !windows

package picker

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/creack/pty"
	"golang.org/x/sys/unix"
)

// These tests run the real fzf library inside internal/picker/spike under a
// pseudo-terminal. The pty is only the child's controlling terminal (fd 3);
// stdout and stderr are always pipes, and stdin is a pipe or the pty, so the
// UI can only be reached through /dev/tty.

const ptyTimeout = 15 * time.Second

var (
	spikeOnce sync.Once
	spikeDir  string
	spikeBin  string
	spikeErr  error
)

func TestMain(m *testing.M) {
	code := m.Run()
	if spikeDir != "" {
		_ = os.RemoveAll(spikeDir)
	}
	os.Exit(code)
}

func buildSpike(t *testing.T) string {
	t.Helper()
	spikeOnce.Do(func() {
		spikeDir, spikeErr = os.MkdirTemp("", "picker-spike-")
		if spikeErr != nil {
			return
		}
		spikeBin = filepath.Join(spikeDir, "spike")
		out, err := exec.Command("go", "build", "-o", spikeBin, "./spike").CombinedOutput()
		if err != nil {
			spikeErr = errors.New("go build ./spike: " + err.Error() + "\n" + string(out))
		}
	})
	if spikeErr != nil {
		t.Fatal(spikeErr)
	}
	return spikeBin
}

var spikeItems = []Item{
	{Value: "/a", Display: "alpha one", Search: "", Preview: "PREVIEW-A1\nPREVIEW-A2 it's back\\slash\ttab"},
	{Value: "/b", Display: "bravo two", Search: "zulu", Preview: "PREVIEW-B1"},
	{Value: "/c", Display: "charlie three", Search: "", Preview: "PREVIEW-C1"},
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type ptyRun struct {
	t      *testing.T
	dir    string // the spike's working directory
	ptmx   *os.File
	tty    *os.File
	cmd    *exec.Cmd
	screen lockedBuffer
	stdout lockedBuffer
	stderr lockedBuffer
	done   chan struct{}
	err    error
}

type runCfg struct {
	stdinPipe bool
	args      []string
	items     []Item // default spikeItems
}

// startSpike starts the spike under a fresh pty. It skips the test only when
// no pty can be allocated, and kills the child at cleanup if it is still alive.
func startSpike(t *testing.T, cfg runCfg) *ptyRun {
	t.Helper()
	bin := buildSpike(t)
	items := cfg.items
	if items == nil {
		items = spikeItems
	}
	data, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	itemsFile := filepath.Join(t.TempDir(), "items.json")
	if err := os.WriteFile(itemsFile, data, 0o600); err != nil {
		t.Fatal(err)
	}

	ptmx, tty, err := pty.Open()
	if err != nil {
		t.Skipf("SKIP: cannot allocate a pseudo-terminal, real fzf picker not exercised: %v", err)
	}
	if err := pty.Setsize(ptmx, &pty.Winsize{Rows: 24, Cols: 100}); err != nil {
		t.Fatalf("set pty size: %v", err)
	}

	r := &ptyRun{t: t, dir: t.TempDir(), ptmx: ptmx, tty: tty, done: make(chan struct{})}
	cmd := exec.Command(bin, append(cfg.args, itemsFile)...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), "TERM=xterm-256color", "FZF_DEFAULT_OPTS=hostile --tmux", "FZF_DEFAULT_OPTS_FILE=")
	var stdinW *os.File
	if cfg.stdinPipe {
		pr, pw, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stdin = pr
		stdinW = pw
		t.Cleanup(func() { _ = pr.Close(); _ = pw.Close() })
	} else {
		cmd.Stdin = tty
	}
	cmd.Stdout = &r.stdout // a pipe from the child's point of view
	cmd.Stderr = &r.stderr
	cmd.ExtraFiles = []*os.File{tty} // fd 3
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 3}
	r.cmd = cmd

	go r.pump()
	if err := cmd.Start(); err != nil {
		t.Fatalf("start spike: %v", err)
	}
	_ = stdinW // kept open (no EOF) until cleanup: the picker must not read stdin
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
		_ = tty.Close()
	})
	return r
}

// pump copies the terminal output into screen and answers cursor position
// queries (ESC[6n) like a real terminal would.
func (r *ptyRun) pump() {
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

// waitScreen waits until re matches the terminal output written after offset.
func (r *ptyRun) waitScreen(offset int, re string) int {
	r.t.Helper()
	rx := regexp.MustCompile(re)
	deadline := time.Now().Add(ptyTimeout)
	for time.Now().Before(deadline) {
		s := r.screen.String()
		if offset <= len(s) {
			if loc := rx.FindStringIndex(s[offset:]); loc != nil {
				return offset + loc[1]
			}
		}
		select {
		case <-r.done:
			r.t.Fatalf("spike exited (%v) before screen matched %q\nstderr: %q\nscreen: %q", r.err, re, r.stderr.String(), r.screen.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	r.t.Fatalf("timeout waiting for screen to match %q\nscreen: %q\nstderr: %q", re, r.screen.String(), r.stderr.String())
	return 0
}

func (r *ptyRun) waitStderr(substr string) {
	r.t.Helper()
	deadline := time.Now().Add(ptyTimeout)
	for time.Now().Before(deadline) {
		if strings.Contains(r.stderr.String(), substr) {
			return
		}
		select {
		case <-r.done:
			if strings.Contains(r.stderr.String(), substr) {
				return
			}
			r.t.Fatalf("spike exited (%v) without %q on stderr: %q", r.err, substr, r.stderr.String())
		case <-time.After(20 * time.Millisecond):
		}
	}
	r.t.Fatalf("timeout waiting for %q on stderr: %q", substr, r.stderr.String())
}

func (r *ptyRun) typeKeys(s string) {
	r.t.Helper()
	if _, err := r.ptmx.Write([]byte(s)); err != nil {
		r.t.Fatalf("write to pty: %v", err)
	}
}

func (r *ptyRun) wait() error {
	r.t.Helper()
	select {
	case <-r.done:
		return r.err
	case <-time.After(ptyTimeout):
		_ = r.cmd.Process.Kill()
		r.t.Fatalf("timeout waiting for spike to exit\nscreen: %q\nstderr: %q", r.screen.String(), r.stderr.String())
		return nil
	}
}

// waitReady waits until the UI has been drawn with all items loaded.
func (r *ptyRun) waitReady(offset int) int {
	r.t.Helper()
	off := r.waitScreen(offset, `spike>`)
	return r.waitScreen(off, `3/3`)
}

// assertCookedTerminal checks the pty is back in canonical mode with echo.
func (r *ptyRun) assertCookedTerminal() {
	r.t.Helper()
	tio, err := unix.IoctlGetTermios(int(r.ptmx.Fd()), ioctlGetTermios)
	if err != nil {
		r.t.Fatalf("get termios: %v", err)
	}
	if tio.Lflag&unix.ICANON == 0 || tio.Lflag&unix.ECHO == 0 {
		r.t.Fatalf("terminal left in raw mode: lflag=%#x", tio.Lflag)
	}
}

func (r *ptyRun) assertExitOK(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatalf("spike failed: %v\nstderr: %q\nscreen: %q", err, r.stderr.String(), r.screen.String())
	}
}

func TestFzfSelectsFilteredItemWhenStdoutRedirected(t *testing.T) {
	for _, tc := range []struct {
		name      string
		stdinPipe bool
	}{{"stdin-tty", false}, {"stdin-pipe", true}} {
		t.Run(tc.name, func(t *testing.T) {
			r := startSpike(t, runCfg{stdinPipe: tc.stdinPipe})
			off := r.waitReady(0)
			if !strings.Contains(r.screen.String(), "SPIKE-HEADER") {
				t.Fatalf("header not drawn on the terminal: %q", r.screen.String())
			}
			// "zulu" only occurs in item 1's Search field.
			r.typeKeys("zulu")
			r.waitScreen(off, `1/3`)
			r.typeKeys("\r")
			r.assertExitOK(r.wait())
			if got := r.stdout.String(); got != "[1]\n" {
				t.Fatalf("stdout = %q, want %q", got, "[1]\n")
			}
			if s := r.stderr.String(); s != "" {
				t.Fatalf("unexpected stderr: %q", s)
			}
			r.assertCookedTerminal()
		})
	}
}

func TestFzfMultiSelectWithTab(t *testing.T) {
	r := startSpike(t, runCfg{args: []string{"-multi"}})
	off := r.waitReady(0)
	r.typeKeys("\t")
	off = r.waitScreen(off, `\(1\)`)
	r.typeKeys("\t")
	r.waitScreen(off, `\(2\)`)
	r.typeKeys("\r")
	r.assertExitOK(r.wait())
	if got := r.stdout.String(); got != "[0,1]\n" {
		t.Fatalf("stdout = %q, want %q", got, "[0,1]\n")
	}
	r.assertCookedTerminal()
}

func TestFzfEscReturnsErrAbortedWithoutExit(t *testing.T) {
	for _, tc := range []struct{ name, query, key string }{
		{"esc", "", "\x1b"}, {"ctrl-c", "", "\x03"}, {"ctrl-d", "", "\x04"}, {"enter-no-match", "qqqq", "\r"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := startSpike(t, runCfg{})
			off := r.waitReady(0)
			if tc.query != "" {
				r.typeKeys(tc.query)
				r.waitScreen(off, `0/3`)
			}
			r.typeKeys(tc.key)
			r.assertExitOK(r.wait()) // status 0: the spike's own main returned
			if got := r.stderr.String(); got != "aborted\n" {
				t.Fatalf("stderr = %q, want %q (printed by main after Pick returned)", got, "aborted\n")
			}
			if got := r.stdout.String(); got != "" {
				t.Fatalf("stdout = %q, want empty", got)
			}
			r.assertCookedTerminal()
		})
	}
}

func TestFzfDoesNotLeaveSignalHandlers(t *testing.T) {
	r := startSpike(t, runCfg{args: []string{"-wait-signal"}})
	r.waitReady(0)
	r.typeKeys("\r")
	r.waitStderr("READY")
	r.assertCookedTerminal() // while the process is still alive
	if err := r.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("send SIGINT: %v", err)
	}
	var err error
	select {
	case <-r.done:
		err = r.err
	case <-time.After(3 * time.Second):
		t.Fatalf("SIGINT was swallowed: a signal handler outlived Pick (stderr=%q)", r.stderr.String())
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		t.Fatalf("spike was not killed by SIGINT: err=%v stderr=%q", err, r.stderr.String())
	}
	ws, ok := ee.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() || ws.Signal() != syscall.SIGINT {
		t.Fatalf("want death by SIGINT (default disposition), got %v; stderr=%q", err, r.stderr.String())
	}
	if got := r.stdout.String(); got != "[0]\n" {
		t.Fatalf("stdout = %q, want %q", got, "[0]\n")
	}
}

func TestFzfPreviewShowsItemText(t *testing.T) {
	r := startSpike(t, runCfg{})
	r.waitReady(0)
	// The first item is focused; its preview has two lines and shell-hostile text.
	r.waitScreen(0, `PREVIEW-A1`)
	r.waitScreen(0, `PREVIEW-A2 it's back\\slash`)
	r.typeKeys("\x1b")
	r.assertExitOK(r.wait())
	if strings.Contains(r.screen.String(), "PREVIEW-B1") {
		t.Fatalf("preview of an unfocused item was shown")
	}
}

func TestFzfTwoPicksInOneProcess(t *testing.T) {
	r := startSpike(t, runCfg{args: []string{"-repeat", "2"}})
	off := r.waitReady(0)
	r.typeKeys("\r")
	off = r.waitReady(off)
	r.typeKeys("charlie")
	r.waitScreen(off, `1/3`)
	r.typeKeys("\r")
	r.assertExitOK(r.wait())
	if got := r.stdout.String(); got != "[0]\n[2]\n" {
		t.Fatalf("stdout = %q, want %q", got, "[0]\n[2]\n")
	}
	r.assertCookedTerminal()
}

func TestFzfPreviewShowsShellMetacharactersLiterally(t *testing.T) {
	// The preview command runs in the spike's working directory (a fresh temp
	// dir), so a relative name is enough to detect execution.
	const mark = "MARK"
	hostile := "$(touch " + mark + ")\n`touch " + mark + "`\n; touch " + mark + "\n\"x\" 'y' \\n"
	r := startSpike(t, runCfg{items: []Item{{Value: "/h", Display: "hostile", Preview: "BEGIN\n" + hostile + "\nEND"}}})
	off := r.waitScreen(0, `spike>`)
	r.waitScreen(off, `1/1`)
	r.waitScreen(0, `END`)
	screen := r.screen.String()
	for _, want := range []string{"$(touch " + mark + ")", "`touch " + mark + "`", `"x" 'y'`} {
		if !strings.Contains(screen, want) {
			t.Fatalf("preview did not show %q literally\nscreen: %q", want, screen)
		}
	}
	r.typeKeys("\x1b")
	r.assertExitOK(r.wait())
	if _, err := os.Stat(filepath.Join(r.dir, mark)); err == nil {
		t.Fatal("MARK file exists: preview text was executed by a shell")
	}
}

func TestFzfLazyPreviewCmdDecodesHighlightedValue(t *testing.T) {
	items := []Item{
		{Value: "$(touch MARK)`touch MARK`'q\"é", Display: "first", Preview: "STATIC-IGNORED"},
		{Value: "second\tvalue ; touch MARK", Display: "second"},
	}
	r := startSpike(t, runCfg{items: items, args: []string{"-lazy-preview"}})
	off := r.waitScreen(0, `spike>`)
	off = r.waitScreen(off, `2/2`)
	r.waitScreen(0, "DECODED<\\$\\(touch MARK\\)`touch MARK`'q\"é>")
	r.typeKeys("\x0e") // ctrl-n: highlight the second item
	r.waitScreen(off, `DECODED<second`)
	if strings.Contains(r.screen.String(), "STATIC-IGNORED") {
		t.Fatal("static preview shown although PreviewCmd is set")
	}
	r.typeKeys("\r")
	r.assertExitOK(r.wait())
	if got := r.stdout.String(); got != "[1]\n" {
		t.Fatalf("stdout = %q, want [1] (index field must stay the accepted one)", got)
	}
	if _, err := os.Stat(filepath.Join(r.dir, "MARK")); err == nil {
		t.Fatal("MARK exists: a Value reached a shell unquoted")
	}
}
