package claudestate

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const maxPromptRunes = 300

var systemReminder = regexp.MustCompile(`(?s)<system-reminder>.*?</system-reminder>`)

// SessionInfo summarizes one <id>.jsonl session file.
type SessionInfo struct {
	ID          string
	File        string
	Size        int64
	ModTime     time.Time
	Messages    int // lines of type user or assistant
	FirstPrompt string
	Title       string // /rename name, else AI title, else "" (see SessionTitle)
}

// ListSessions lists top-level .jsonl files in slugDir, newest first.
func ListSessions(slugDir string) ([]SessionInfo, error) {
	entries, err := os.ReadDir(slugDir)
	if err != nil {
		return nil, err
	}
	var out []SessionInfo
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		path := filepath.Join(slugDir, e.Name())
		s := SessionInfo{
			ID:      strings.TrimSuffix(e.Name(), ".jsonl"),
			File:    path,
			Size:    info.Size(),
			ModTime: info.ModTime(),
		}
		if err := summarize(path, &s); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if s.Title, err = SessionTitle(path); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].ModTime.Equal(out[j].ModTime) {
			return out[i].ModTime.After(out[j].ModTime)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

func summarize(path string, s *SessionInfo) error {
	return eachLine(path, func(line []byte) bool {
		var v struct {
			Type    string `json:"type"`
			Message struct {
				Content json.RawMessage `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &v) != nil {
			return true
		}
		switch v.Type {
		case "assistant":
			s.Messages++
		case "user":
			s.Messages++
			if s.FirstPrompt == "" {
				s.FirstPrompt = promptText(v.Message.Content)
			}
		}
		return true
	})
}

// promptText extracts text from a string or [{type:"text",text}] content,
// strips system-reminder blocks and truncates.
func promptText(raw json.RawMessage) string {
	var text string
	var str string
	if json.Unmarshal(raw, &str) == nil {
		text = str
	} else {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) != nil {
			return ""
		}
		var b strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				b.WriteString(p.Text)
			}
		}
		text = b.String()
	}
	text = strings.TrimSpace(systemReminder.ReplaceAllString(text, ""))
	if r := []rune(text); len(r) > maxPromptRunes {
		text = string(r[:maxPromptRunes])
	}
	return text
}

// RunRecord is a ~/.claude/sessions/<pid>.json process record.
type RunRecord struct {
	File      string
	PID       int
	ProcStart string
	SessionID string
	Cwd       string
}

// LoadRunRecords reads sessions/*.json, skipping unparseable files and
// records without a positive integer pid. A missing directory yields no
// records. Results are sorted by file name.
func LoadRunRecords(l Layout) ([]RunRecord, error) {
	entries, err := os.ReadDir(l.SessionsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []RunRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(l.SessionsDir(), e.Name())
		data, err := os.ReadFile(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		var v struct {
			PID       int    `json:"pid"`
			ProcStart string `json:"procStart"`
			SessionID string `json:"sessionId"`
			Cwd       string `json:"cwd"`
		}
		if json.Unmarshal(data, &v) != nil || v.PID <= 0 {
			continue
		}
		out = append(out, RunRecord{File: p, PID: v.PID, ProcStart: v.ProcStart, SessionID: v.SessionID, Cwd: v.Cwd})
	}
	return out, nil
}
