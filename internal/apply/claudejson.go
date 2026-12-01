package apply

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"claude-mv/internal/jsonedit"
	"claude-mv/internal/plan"
)

// claudeWrite records what rewrite_claude_json wrote, for undo.
type claudeWrite struct {
	wrote bool
	orig  []byte // pre-apply bytes
	mode  fs.FileMode
	mtime time.Time
	sum   [32]byte // sha256 of the bytes written
}

// checkClaudeJSON fails with ErrClaudeJSONChanged unless data's sha256 is want.
func checkClaudeJSON(data []byte, want string) error {
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != want {
		return ErrClaudeJSONChanged
	}
	return nil
}

// readClaudeJSON reads path, mapping a missing file to ErrClaudeJSONChanged.
func readClaudeJSON(path string) ([]byte, os.FileInfo, error) {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, fmt.Errorf("%w (it no longer exists)", ErrClaudeJSONChanged)
	}
	if err != nil {
		return nil, nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	return data, st, nil
}

// rewriteClaudeJSON re-keys ~/.claude.json .projects (directory mode). The
// bytes it re-keys are the bytes it checks against the plan's hash.
func (a *applier) rewriteClaudeJSON() error {
	if a.claudeJSON == "" {
		return nil
	}
	data, st, err := readClaudeJSON(a.claudeJSON)
	if err != nil {
		return err
	}
	if err := checkClaudeJSON(data, a.p.ClaudeJSONSHA256); err != nil {
		return err
	}
	out, err := rekeyProjects(data, a.p.KeyMoves)
	if err != nil {
		return fmt.Errorf("%s: %w", a.claudeJSON, err)
	}
	if err := jsonedit.AtomicWriteFile(a.claudeJSON, out, st.Mode().Perm()); err != nil {
		return err
	}
	a.cj = claudeWrite{wrote: true, orig: data, mode: st.Mode().Perm(), mtime: st.ModTime(), sum: sha256.Sum256(out)}
	a.res.KeyMoves = len(a.p.KeyMoves)
	return syncDir(filepath.Dir(a.claudeJSON))
}

// undoClaudeJSON reverses rewrite_claude_json logically. If apply never
// wrote the file it is left alone; if it still holds what apply wrote the
// original bytes (and mtime) are put back; if it changed since, the keys are
// re-keyed back in the current bytes so concurrent edits survive. When that
// is ambiguous the file is left as is and a note is returned.
func (a *applier) undoClaudeJSON() string {
	if !a.cj.wrote {
		return ""
	}
	p := a.claudeJSON
	cur, err := os.ReadFile(p)
	if err != nil {
		return fmt.Sprintf("could not undo %s: %v", p, err)
	}
	if sha256.Sum256(cur) == a.cj.sum {
		if err := jsonedit.AtomicWriteFile(p, a.cj.orig, a.cj.mode); err != nil {
			return fmt.Sprintf("could not undo %s: %v", p, err)
		}
		if err := os.Chtimes(p, a.cj.mtime, a.cj.mtime); err != nil {
			return fmt.Sprintf("restored %s but not its mtime: %v", p, err)
		}
		return ""
	}
	back := make([]plan.KeyMove, len(a.p.KeyMoves))
	for i, m := range a.p.KeyMoves {
		back[i] = plan.KeyMove{From: m.To, To: m.From}
	}
	out, err := rekeyProjects(cur, back)
	if err != nil {
		return fmt.Sprintf("%s changed during the apply and could not be re-keyed back (%v); it was left as is, so its projects keys may still name %s", p, err, a.p.To)
	}
	st, err := os.Stat(p)
	if err != nil {
		return fmt.Sprintf("could not undo %s: %v", p, err)
	}
	if err := jsonedit.AtomicWriteFile(p, out, st.Mode().Perm()); err != nil {
		return fmt.Sprintf("could not undo %s: %v", p, err)
	}
	return ""
}

// rekeyProjects renames keys of the top-level "projects" object of doc.
// Only the bytes of each renamed key string change: every other member, its
// value bytes, key order and formatting are preserved exactly. Each move's
// From must be present once and its To absent.
func rekeyProjects(doc []byte, moves []plan.KeyMove) ([]byte, error) {
	type span struct {
		start, end int
		key        string
	}
	var spans []span
	dec := json.NewDecoder(bytes.NewReader(doc))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	found := false
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		if key != "projects" {
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
			continue
		}
		if found {
			return nil, errors.New(`duplicate "projects" member`)
		}
		found = true
		if t, err := dec.Token(); err != nil || t != json.Delim('{') {
			return nil, errors.New(`"projects" is not an object`)
		}
		for dec.More() {
			off := int(dec.InputOffset())
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			k, ok := t.(string)
			if !ok {
				return nil, errors.New(`malformed "projects" object`)
			}
			end := int(dec.InputOffset())
			q := bytes.IndexByte(doc[off:end], '"')
			if q < 0 {
				return nil, errors.New(`malformed "projects" key`)
			}
			spans = append(spans, span{off + q, end, k})
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
		if _, err := dec.Token(); err != nil { // closing '}' of projects
			return nil, err
		}
	}
	if _, err := dec.Token(); err != nil { // closing '}'
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the JSON object")
	}

	count := map[string]int{}
	for _, s := range spans {
		count[s.key]++
	}
	rename := map[string]string{}
	for _, m := range moves {
		if count[m.From] != 1 {
			return nil, fmt.Errorf("projects key %s appears %d times, want once", m.From, count[m.From])
		}
		if count[m.To] != 0 {
			return nil, fmt.Errorf("projects key %s already exists", m.To)
		}
		rename[m.From] = m.To
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].start < spans[j].start })
	var out bytes.Buffer
	last := 0
	for _, s := range spans {
		nk, ok := rename[s.key]
		if !ok {
			continue
		}
		enc, err := encodeString(nk)
		if err != nil {
			return nil, err
		}
		out.Write(doc[last:s.start])
		out.Write(enc)
		last = s.end
	}
	out.Write(doc[last:])
	if err := checkKeys(out.Bytes(), moves); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// checkKeys parses doc and confirms every move's To key is present and its
// From key gone.
func checkKeys(doc []byte, moves []plan.KeyMove) error {
	var v struct {
		Projects map[string]json.RawMessage `json:"projects"`
	}
	if err := json.Unmarshal(doc, &v); err != nil {
		return fmt.Errorf("not valid JSON: %w", err)
	}
	for _, m := range moves {
		if _, ok := v.Projects[m.To]; !ok {
			return fmt.Errorf("projects key %s missing", m.To)
		}
		if _, ok := v.Projects[m.From]; ok {
			return fmt.Errorf("projects key %s still present", m.From)
		}
	}
	return nil
}

func encodeString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}
