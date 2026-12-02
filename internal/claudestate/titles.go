package claudestate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
)

// Tail windows for SessionTitle: the first read covers the end of the file;
// when it finds no title and the file is larger, it widens once.
const (
	TitleTailWindow     = 256 << 10
	TitleTailWideWindow = 4 << 20
)

// SessionTitle returns the title of a session file, reading only its tail.
//
// Where names live (verified against real ~/.claude state): a name set with
// /rename is persisted in the session .jsonl itself as a line of type
// "custom-title" (key customTitle); the auto-generated title is a line of type
// "ai-title" (key aiTitle). Both are re-appended near the end of the file (in
// real data within about 33 KB of the end), so the tail suffices and no live
// run record is needed. The last custom-title wins, else the last ai-title,
// else "". A title only found before the widened window is not seen.
func SessionTitle(path string) (string, error) {
	if openHook != nil {
		openHook(path)
	}
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	// Pass 1 reads the last TitleTailWindow bytes. Pass 2 (only when pass 1
	// found nothing and the file is larger) reads the region just before it,
	// up to TitleTailWideWindow from the end, so total reads never exceed
	// TitleTailWideWindow. A line straddling the boundary of a window is not
	// seen (the partial first line of each region is dropped).
	title, err := tailTitle(f, size-TitleTailWindow, size, size)
	if err != nil || title != "" || size <= TitleTailWindow {
		return title, err
	}
	return tailTitle(f, size-TitleTailWideWindow, size-TitleTailWindow, size)
}

// tailTitle reads the byte region [start, end) of f and returns its title.
func tailTitle(f *os.File, start, end, size int64) (string, error) {
	if start < 0 {
		start = 0
	}
	if end > size {
		end = size
	}
	if end <= start {
		return "", nil
	}
	buf := make([]byte, end-start)
	n, err := io.ReadFull(countingReader{io.NewSectionReader(f, start, end-start)}, buf)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", err
	}
	buf = buf[:n]
	if start > 0 { // drop the partial first line
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return "", nil
		}
		buf = buf[i+1:]
	}
	var custom, ai string
	for _, line := range bytes.Split(buf, []byte{'\n'}) {
		isCustom := bytes.Contains(line, []byte(`"custom-title"`))
		isAI := bytes.Contains(line, []byte(`"ai-title"`))
		if !isCustom && !isAI {
			continue
		}
		var v struct {
			Type        string `json:"type"`
			CustomTitle string `json:"customTitle"`
			AITitle     string `json:"aiTitle"`
		}
		if json.Unmarshal(line, &v) != nil {
			continue
		}
		switch {
		case v.Type == "custom-title" && v.CustomTitle != "":
			custom = v.CustomTitle
		case v.Type == "ai-title" && v.AITitle != "":
			ai = v.AITitle
		}
	}
	if custom != "" {
		return custom, nil
	}
	return ai, nil
}
