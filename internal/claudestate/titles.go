package claudestate

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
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
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := st.Size()
	for _, window := range []int64{TitleTailWindow, TitleTailWideWindow} {
		title, err := tailTitle(f, size, window)
		if err != nil || title != "" || size <= window {
			return title, err
		}
	}
	return "", nil
}

func tailTitle(f *os.File, size, window int64) (string, error) {
	off := size - window
	if off < 0 {
		off = 0
	}
	buf := make([]byte, size-off)
	if _, err := f.ReadAt(buf, off); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	if off > 0 { // drop the partial first line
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
