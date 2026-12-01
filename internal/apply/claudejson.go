package apply

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"claude-mv/internal/backup"
	"claude-mv/internal/jsonedit"
	"claude-mv/internal/plan"
)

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
// bytes it re-keys are the bytes it checks against the plan's hash. The
// re-keying is recorded in the backup manifest before the file is replaced.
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
	sum := sha256.Sum256(out)
	u := backup.ClaudeJSONUndo{Path: a.claudeJSON, Size: int64(len(out)), SHA256: hex.EncodeToString(sum[:])}
	for _, m := range a.p.KeyMoves {
		u.Moves = append(u.Moves, backup.KeyRename{From: m.From, To: m.To})
	}
	if err := a.b.RecordClaudeJSONUndo(u); err != nil {
		return err
	}
	if err := jsonedit.AtomicWriteFile(a.claudeJSON, out, st.Mode().Perm()); err != nil {
		return err
	}
	a.res.KeyMoves = len(a.p.KeyMoves)
	return syncDir(filepath.Dir(a.claudeJSON))
}

// rekeyProjects renames the plan's keys in .projects, changing only the key
// bytes (see jsonedit.RenameKeys).
func rekeyProjects(doc []byte, moves []plan.KeyMove) ([]byte, error) {
	renames := map[string]string{}
	for _, m := range moves {
		renames[m.From] = m.To
	}
	return jsonedit.RenameKeys(doc, "projects", renames)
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
