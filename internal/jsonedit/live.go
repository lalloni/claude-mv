package jsonedit

import (
	"bufio"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// MaxCatchUps bounds how often RewriteLive re-reads a file that keeps
// growing before giving up.
const MaxCatchUps = 5

// LiveOptions are RewriteLive's hooks; all are optional.
type LiveOptions struct {
	// BeforeCheck runs before each growth check (a test seam).
	BeforeCheck func(path string)
	// BeforeRename runs once the complete result is fsynced, just before it
	// replaces the file. An error aborts and leaves the file unchanged.
	BeforeRename func(LiveResult) error
	// AfterRename runs right after the rename (a test seam). Its error is
	// returned with Wrote set.
	AfterRename func(path string) error
}

// LiveResult describes a RewriteLive run.
type LiveResult struct {
	Wrote    bool     // the result replaced the file
	Consumed int64    // source bytes read
	Size     int64    // bytes in the result
	SHA256   [32]byte // of the result
	Changed  int      // lines fn changed
}

// RewriteLive rewrites path line by line through fn (given the 0-based line
// index and the line including its ending) for a file that other processes
// append to, such as history.jsonl. The result goes to a temp file next to
// path. Before replacing path it flushes and fsyncs the temp file and then
// checks the source's size: if it grew, the appended lines are processed
// too and the check repeats, up to MaxCatchUps times before it fails. A
// partial last line is held back until the file stops growing. A shrinking
// or replaced source is an error. Nothing is written when no line changed.
// The only unprotected window is between the last size check and the
// rename: an append landing exactly there is lost.
func RewriteLive(path string, fn func(i int, line []byte) ([]byte, bool), o LiveOptions) (res LiveResult, err error) {
	f, err := os.Open(path)
	if err != nil {
		return res, err
	}
	defer f.Close()
	st0, err := f.Stat()
	if err != nil {
		return res, err
	}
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
		out, ok := fn(i, line)
		if ok {
			res.Changed++
		}
		i++
		res.Size += int64(len(out))
		_, err := bw.Write(out)
		return err
	}
	drain := func() error {
		for {
			chunk, rerr := br.ReadBytes('\n')
			res.Consumed += int64(len(chunk))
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
		if err := bw.Flush(); err != nil {
			return res, err
		}
		if err := tmpf.Sync(); err != nil {
			return res, err
		}
		if o.BeforeCheck != nil {
			o.BeforeCheck(path)
		}
		st, err := os.Lstat(path)
		if err != nil {
			return res, err
		}
		if !os.SameFile(st, st0) {
			return res, fmt.Errorf("%s was replaced while being rewritten", path)
		}
		if st.Size() < res.Consumed {
			return res, fmt.Errorf("%s shrank while being rewritten", path)
		}
		if st.Size() == res.Consumed {
			if len(pending) == 0 {
				break
			}
			// Stable with an unterminated last line: take it as complete,
			// then flush, sync and check once more.
			if err := process(pending); err != nil {
				return res, err
			}
			pending = nil
			continue
		}
		if tries >= MaxCatchUps {
			return res, fmt.Errorf("%s kept growing while being rewritten; try again when Claude is idle", path)
		}
		if err := drain(); err != nil {
			return res, err
		}
	}
	if res.Changed == 0 {
		return res, nil
	}
	copy(res.SHA256[:], h.Sum(nil))
	if err := tmpf.Chmod(st0.Mode().Perm()); err != nil {
		return res, err
	}
	if err := tmpf.Close(); err != nil {
		return res, err
	}
	if o.BeforeRename != nil {
		if err := o.BeforeRename(res); err != nil {
			return res, err
		}
	}
	if err := os.Rename(tmp, path); err != nil {
		return res, err
	}
	renamed = true
	res.Wrote = true
	if o.AfterRename != nil {
		if err := o.AfterRename(path); err != nil {
			return res, err
		}
	}
	return res, syncDir(filepath.Dir(path))
}

func syncDir(p string) error {
	d, err := os.Open(p)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}
