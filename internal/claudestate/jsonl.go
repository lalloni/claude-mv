package claudestate

import (
	"bufio"
	"errors"
	"io"
	"os"
)

// eachLine calls fn for every non-empty line of the file, without a line
// length limit. fn returns false to stop early.
func eachLine(path string, fn func(line []byte) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if !fn(line) {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// bytesReadHook, when set by tests, observes every read made through
// eachLineLimited.
var bytesReadHook func(n int)

// openHook, when set by tests, observes every session file opened by the
// bounded readers.
var openHook func(path string)

type countingReader struct{ r io.Reader }

func (c countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	if bytesReadHook != nil {
		bytesReadHook(n)
	}
	return n, err
}

// eachLineLimited is eachLine over at most limit bytes from the start of the
// file. A final line cut by the limit is still delivered; callers tolerate
// unparseable lines.
func eachLineLimited(path string, limit int64, fn func(line []byte) bool) error {
	if openHook != nil {
		openHook(path)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := bufio.NewReaderSize(countingReader{io.LimitReader(f, limit)}, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if len(line) > 0 {
			if !fn(line) {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
