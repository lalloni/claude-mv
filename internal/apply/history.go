package apply

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"claude-mv/internal/jsonedit"
)

// maxCatchUps bounds how often a live rewrite re-reads a file that keeps
// growing before giving up.
const maxCatchUps = 5

// beforeRename, when set (tests only), runs in liveRewrite after each pass
// over the file and before its growth check.
var beforeRename func(path string)

// histWrite records what rewrite_history wrote, for verify and undo.
type histWrite struct {
	wrote    bool
	size     int64    // bytes written
	sum      [32]byte // sha256 of the bytes written
	src      lineStats
	srcSize  int64
	srcMtime time.Time
	orig     map[int][]byte // original bytes of each changed line, by index
}

// liveResult describes a liveRewrite.
type liveResult struct {
	wrote    bool
	consumed int64 // source bytes read
	size     int64 // bytes written
	sum      [32]byte
	src      lineStats
	srcMtime time.Time
	changed  int
}

// liveRewrite rewrites path line by line through fn (given the 0-based line
// index) for a file that other processes append to. After a pass it checks
// the file's size: if it grew, the appended lines are processed too and the
// check repeats (up to maxCatchUps times, then it fails); a partial last
// line is held back until the file stops growing. Only then is the result
// renamed over path. Nothing is written when no line changed. A shrinking or
// replaced file is an error. The window between the last check and the
// rename remains: an append landing exactly there is lost.
func liveRewrite(path string, fn func(i int, line []byte) ([]byte, bool)) (res liveResult, err error) {
	f, err := os.Open(path)
	if err != nil {
		return res, err
	}
	defer f.Close()
	st0, err := f.Stat()
	if err != nil {
		return res, err
	}
	res.srcMtime = st0.ModTime()
	tmpf, err := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".*.tmp")
	if err != nil {
		return res, err
	}
	tmp := tmpf.Name()
	renamed := false
	defer func() {
		if !renamed {
			_ = tmpf.Close()
			_ = os.Remove(tmp)
		}
	}()
	h := sha256.New()
	bw := bufio.NewWriterSize(io.MultiWriter(tmpf, h), 1<<16)
	br := bufio.NewReaderSize(f, 1<<16)
	var pending []byte
	i := 0
	process := func(line []byte) error {
		res.src.add(line)
		out, ok := fn(i, line)
		if ok {
			res.changed++
		}
		i++
		res.size += int64(len(out))
		_, err := bw.Write(out)
		return err
	}
	drain := func() error {
		for {
			chunk, rerr := br.ReadBytes('\n')
			res.consumed += int64(len(chunk))
			if len(pending) > 0 {
				chunk = append(pending, chunk...)
				pending = nil
			}
			if errors.Is(rerr, io.EOF) {
				if len(chunk) > 0 {
					pending = append([]byte{}, chunk...)
				}
				return nil
			}
			if rerr != nil {
				return rerr
			}
			if err := process(chunk); err != nil {
				return err
			}
		}
	}
	if err := drain(); err != nil {
		return res, err
	}
	for tries := 0; ; tries++ {
		if beforeRename != nil {
			beforeRename(path)
		}
		st, err := os.Lstat(path)
		if err != nil {
			return res, err
		}
		if !os.SameFile(st, st0) {
			return res, fmt.Errorf("%s was replaced while being rewritten", path)
		}
		if st.Size() < res.consumed {
			return res, fmt.Errorf("%s shrank while being rewritten", path)
		}
		if st.Size() == res.consumed {
			break
		}
		if tries == maxCatchUps {
			return res, fmt.Errorf("%s kept growing while being rewritten; try again when Claude is idle", path)
		}
		if err := drain(); err != nil {
			return res, err
		}
	}
	if len(pending) > 0 {
		if err := process(pending); err != nil {
			return res, err
		}
	}
	if res.changed == 0 {
		return res, nil
	}
	if err := bw.Flush(); err != nil {
		return res, err
	}
	copy(res.sum[:], h.Sum(nil))
	if err := tmpf.Chmod(st0.Mode().Perm()); err != nil {
		return res, err
	}
	if err := tmpf.Sync(); err != nil {
		return res, err
	}
	if err := tmpf.Close(); err != nil {
		return res, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return res, err
	}
	renamed = true
	res.wrote = true
	return res, syncDir(filepath.Dir(path))
}

// historyLine reports whether rewrite_history applies to line: every line in
// directory mode, only chosen sessions in session mode.
func (a *applier) historyLine(line []byte) bool {
	if a.chosen == nil {
		return true
	}
	id, ok := jsonedit.StringField(line, "sessionId")
	return ok && a.chosen[id]
}

func (a *applier) rewriteHistory() error {
	if a.history == "" {
		return nil
	}
	hw := histWrite{orig: map[int][]byte{}}
	r, err := liveRewrite(a.history, func(i int, line []byte) ([]byte, bool) {
		if !a.historyLine(line) {
			return line, false
		}
		out, ok := jsonedit.RewriteField(line, "project", a.rewrite)
		if ok {
			hw.orig[i] = append([]byte{}, line...)
		}
		return out, ok
	})
	if err != nil {
		return err
	}
	if !r.wrote {
		return nil
	}
	hw.wrote, hw.size, hw.sum, hw.src, hw.srcSize, hw.srcMtime = true, r.size, r.sum, r.src, r.consumed, r.srcMtime
	a.hist = hw
	a.res.HistoryRewrites = r.changed
	return nil
}

// prefixMatches reports whether path starts with the size bytes whose
// sha256 is sum, and returns their line statistics.
func prefixMatches(path string, size int64, sum [32]byte) (bool, lineStats, error) {
	var st lineStats
	f, err := os.Open(path)
	if err != nil {
		return false, st, err
	}
	defer f.Close()
	h := sha256.New()
	_, err = jsonedit.RewriteLines(io.TeeReader(io.LimitReader(f, size), h), io.Discard, func(line []byte) ([]byte, bool) {
		st.add(line)
		return line, false
	})
	if err != nil {
		return false, st, err
	}
	return bytes.Equal(h.Sum(nil), sum[:]), st, nil
}

// verifyHistory re-reads what rewrite_history wrote. Lines appended since
// by other Claude windows are ignored.
func (a *applier) verifyHistory() error {
	if !a.hist.wrote {
		return nil
	}
	ok, st, err := prefixMatches(a.history, a.hist.size, a.hist.sum)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("%s does not hold what was written", a.history)
	}
	if st != a.hist.src {
		return fmt.Errorf("%s: %d lines (%d not JSON) after rewrite, want %d (%d)", a.history, st.lines, st.invalid, a.hist.src.lines, a.hist.src.invalid)
	}
	return nil
}

// undoHistory reverses rewrite_history on the current file: the lines it
// changed get their original bytes back and lines appended since are kept.
// When nothing was appended the file is byte-identical to the original,
// mtime included. If the file no longer starts with what apply wrote it is
// left untouched and a note is returned.
func (a *applier) undoHistory() string {
	if !a.hist.wrote {
		return ""
	}
	p := a.history
	ok, _, err := prefixMatches(p, a.hist.size, a.hist.sum)
	if errors.Is(err, fs.ErrNotExist) || (err == nil && !ok) {
		return fmt.Sprintf("%s was rewritten by another program during the apply and was left as is; lines for %s may still name %s", p, a.p.From, a.p.To)
	}
	if err != nil {
		return fmt.Sprintf("could not undo %s: %v", p, err)
	}
	r, err := liveRewrite(p, func(i int, line []byte) ([]byte, bool) {
		if orig, ok := a.hist.orig[i]; ok {
			return orig, true
		}
		return line, false
	})
	if err != nil {
		return fmt.Sprintf("could not undo %s: %v", p, err)
	}
	if r.wrote && r.consumed == a.hist.size && r.size == a.hist.srcSize {
		if err := os.Chtimes(p, a.hist.srcMtime, a.hist.srcMtime); err != nil {
			return fmt.Sprintf("restored %s but not its mtime: %v", p, err)
		}
	}
	return ""
}
