// Package backup snapshots files before claude-mv mutates them and restores
// them afterwards. Backups are plain copies under
// <claude-dir>/.claude-mv/backups/<id>/ and are never deleted automatically.
package backup

import (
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
	"strings"
	"time"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/jsonedit"
)

const (
	manifestName = "manifest.json"
	filesDirName = "files"
	idLayout     = "20060102T150405Z"
)

// Entry describes one path covered by a backup. For directories SHA256 and
// AppliedSHA256 are digests over the whole tree (names, types, contents,
// symlink targets) and Size is the total of the file sizes.
type Entry struct {
	Path          string
	Existed       bool
	Size          int64
	SHA256        string
	AppliedSHA256 string
	Dir           bool
	// Volatile marks a path that live Claude windows rewrite constantly
	// (~/.claude.json). Restore skips it in the modified-since-apply check
	// (it would nearly always differ) but still restores its pre-apply content.
	Volatile bool
}

// FolderMove records a project-folder rename performed by apply.
type FolderMove struct{ From, To string }

// CaseTempPath is the temporary sibling name a case-only rename passes
// through, in either direction: ".<base of To>.claude-mv-case" next to To.
// Apply and Restore both use it, so Restore can recover a folder left there
// by a kill between the two renames.
func (m FolderMove) CaseTempPath() string {
	return filepath.Join(filepath.Dir(m.To), "."+filepath.Base(m.To)+".claude-mv-case")
}

// Manifest is the backup's table of contents. Applied is set by
// RecordApplied. Restore always checks for modifications: against the
// recorded applied digests when Applied, else against the pre-apply digests.
type Manifest struct {
	ID         string
	Created    time.Time
	Entries    []Entry
	FolderMove *FolderMove
	Mode       string
	Applied    bool
	// ClaudeJSON and History record what apply wrote to the shared files,
	// so a restore can reverse exactly that (see RestoreWith).
	ClaudeJSON *ClaudeJSONUndo `json:",omitempty"`
	History    *HistoryUndo    `json:",omitempty"`
}

// Backup is a created backup.
type Backup struct {
	ID       string
	Dir      string
	Manifest Manifest
}

// NewID returns the backup id for a moment: the UTC timestamp YYYYMMDDTHHMMSSZ.
func NewID(now time.Time) string { return now.UTC().Format(idLayout) }

func validID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		return fmt.Errorf("invalid backup id %q", id)
	}
	return nil
}

// copyOf maps an original absolute path to its place inside the backup.
func copyOf(backupDir, path string) string {
	vol := filepath.VolumeName(path)
	rel := strings.TrimLeft(path[len(vol):], `/\`)
	return filepath.Join(backupDir, filesDirName, rel)
}

// Create snapshots every path in existing (file, directory tree or symlink)
// under the backup directory, records the willCreate paths as not existing,
// and writes the manifest last, atomically. volatile lists paths among
// existing that are flagged Entry.Volatile. On failure nothing is left behind.
func Create(l claudestate.Layout, id string, existing, willCreate []string, move *FolderMove, volatile []string) (b *Backup, err error) {
	if err := validID(id); err != nil {
		return nil, err
	}
	dir := filepath.Join(l.BackupsDir(), id)
	if err := os.MkdirAll(l.BackupsDir(), 0o700); err != nil {
		return nil, err
	}
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, fmt.Errorf("create backup dir: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(dir)
		}
	}()

	for _, p := range append(append([]string{}, existing...), willCreate...) {
		if !filepath.IsAbs(p) {
			return nil, fmt.Errorf("backup path %q is not absolute", p)
		}
	}
	// A willCreate path that already exists as an empty directory is treated
	// as existing (restore puts the empty directory back); anything else that
	// exists is a caller bug and would be destroyed by restore.
	var creates []string
	existing = append([]string{}, existing...)
	for _, p := range willCreate {
		st, lerr := os.Lstat(p)
		switch {
		case lerr != nil && errors.Is(lerr, fs.ErrNotExist):
			creates = append(creates, p)
		case lerr != nil:
			return nil, lerr
		case st.IsDir() && isEmptyDir(p):
			existing = append(existing, p)
		default:
			return nil, fmt.Errorf("path to be created already exists: %s", p)
		}
	}

	m := Manifest{ID: id, Created: time.Now().UTC(), FolderMove: move}
	kept := dedupe(existing)
	volSet := map[string]bool{}
	for _, v := range volatile {
		v = filepath.Clean(v)
		if !contains(kept, v) {
			return nil, fmt.Errorf("volatile path %s is not among the backed-up paths", v)
		}
		volSet[v] = true
	}
	for _, p := range kept {
		if cerr := copyTree(p, copyOf(dir, p)); cerr != nil {
			return nil, fmt.Errorf("back up %s: %w", p, cerr)
		}
		// Hash the stored copy, not the source: the source may change
		// between reads, and the manifest must describe what was stored.
		h, size, isDir, herr := hashPath(copyOf(dir, p))
		if herr != nil {
			return nil, fmt.Errorf("back up %s: %w", p, herr)
		}
		m.Entries = append(m.Entries, Entry{Path: p, Existed: true, Size: size, SHA256: h, Dir: isDir, Volatile: volSet[p]})
	}
	for _, p := range dedupe(creates) {
		m.Entries = append(m.Entries, Entry{Path: p})
	}
	if err = syncTree(filepath.Join(dir, filesDirName)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	if err = syncDir(dir); err != nil {
		return nil, err
	}
	b = &Backup{ID: id, Dir: dir, Manifest: m}
	if err = b.writeManifest(); err != nil {
		return nil, err
	}
	return b, nil
}

func isEmptyDir(p string) bool {
	ents, err := os.ReadDir(p)
	return err == nil && len(ents) == 0
}

// dedupe cleans, sorts and drops paths that duplicate or lie inside another.
func dedupe(paths []string) []string {
	cl := make([]string, 0, len(paths))
	for _, p := range paths {
		cl = append(cl, filepath.Clean(p))
	}
	sort.Strings(cl)
	var out []string
	for _, p := range cl {
		covered := false
		for _, k := range out {
			if k == p || strings.HasPrefix(p, k+string(filepath.Separator)) {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, p)
		}
	}
	return out
}

// SetMode records the apply mode ("dir" or "session") in the manifest.
func (b *Backup) SetMode(mode string) error {
	b.Manifest.Mode = mode
	return b.writeManifest()
}

// RecordApplied stores the post-apply digest of every entry that exists now
// and marks the backup as applied.
func (b *Backup) RecordApplied() error {
	for i := range b.Manifest.Entries {
		e := &b.Manifest.Entries[i]
		h, _, isDir, err := hashPath(e.Path)
		switch {
		case err == nil:
			e.AppliedSHA256 = h
			if !e.Existed {
				e.Dir = isDir
			}
		case errors.Is(err, fs.ErrNotExist):
			e.AppliedSHA256 = ""
		default:
			return fmt.Errorf("hash %s: %w", e.Path, err)
		}
	}
	b.Manifest.Applied = true
	return b.writeManifest()
}

func (b *Backup) writeManifest() error {
	data, err := json.MarshalIndent(b.Manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := jsonedit.AtomicWriteFile(filepath.Join(b.Dir, manifestName), append(data, '\n'), 0o600); err != nil {
		return err
	}
	return syncDir(b.Dir)
}

func contains(list []string, p string) bool {
	for _, q := range list {
		if q == p {
			return true
		}
	}
	return false
}

// syncDir fsyncs a directory so renames and creations inside it are durable.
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

// syncTree fsyncs every directory under root (including root).
func syncTree(root string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return syncDir(p)
		}
		return nil
	})
}

func readManifest(l claudestate.Layout, id string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(l.BackupsDir(), id, manifestName))
	if err != nil {
		return nil, err
	}
	var m Manifest
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("parse manifest: %w", err)
	}
	return &m, nil
}

// List returns the complete backups, newest first. Directories without a
// readable manifest (incomplete backups) are skipped.
func List(l claudestate.Layout) ([]Manifest, error) {
	ents, err := os.ReadDir(l.BackupsDir())
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Manifest
	for _, e := range ents {
		if !e.IsDir() {
			continue
		}
		m, err := readManifest(l, e.Name())
		if err != nil {
			continue
		}
		m.ID = e.Name()
		out = append(out, *m)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// hashPath digests path without following symlinks: a file by content, a
// symlink by target, a directory by its whole tree. It also returns the
// total file size and whether path is a directory.
func hashPath(path string) (sum string, size int64, isDir bool, err error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", 0, false, err
	}
	switch {
	case st.Mode().IsRegular():
		h, err := hashFile(path)
		return h, st.Size(), false, err
	case st.Mode()&fs.ModeSymlink != 0:
		t, err := os.Readlink(path)
		if err != nil {
			return "", 0, false, err
		}
		return hashString("symlink\x00" + t), 0, false, nil
	case st.IsDir():
		tree := sha256.New()
		err := filepath.WalkDir(path, func(p string, d fs.DirEntry, werr error) error {
			if werr != nil {
				return werr
			}
			rel, _ := filepath.Rel(path, p)
			if rel == "." {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			var kind, val string
			switch {
			case d.IsDir():
				kind = "d"
			case info.Mode()&fs.ModeSymlink != 0:
				kind = "l"
				if val, err = os.Readlink(p); err != nil {
					return err
				}
			case info.Mode().IsRegular():
				kind = "f"
				size += info.Size()
				if val, err = hashFile(p); err != nil {
					return err
				}
			default:
				return fmt.Errorf("unsupported file type: %s", p)
			}
			fmt.Fprintf(tree, "%s\x00%s\x00%s\n", filepath.ToSlash(rel), kind, val)
			return nil
		})
		if err != nil {
			return "", 0, true, err
		}
		return hex.EncodeToString(tree.Sum(nil)), size, true, nil
	}
	return "", 0, false, fmt.Errorf("unsupported file type: %s", path)
}

func hashString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func hashFile(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// copyTree copies src to dst (which must not exist), preserving modes and
// mtimes. Directories are copied recursively; symlinks are recreated, never
// followed. dst's parent directories are created as needed.
func copyTree(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	return copyNode(src, dst)
}

func copyNode(src, dst string) error {
	st, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case st.Mode()&fs.ModeSymlink != 0:
		t, err := os.Readlink(src)
		if err != nil {
			return err
		}
		return os.Symlink(t, dst)
	case st.IsDir():
		if err := os.Mkdir(dst, 0o700); err != nil {
			return err
		}
		ents, err := os.ReadDir(src)
		if err != nil {
			return err
		}
		for _, e := range ents {
			if err := copyNode(filepath.Join(src, e.Name()), filepath.Join(dst, e.Name())); err != nil {
				return err
			}
		}
		if err := os.Chmod(dst, st.Mode().Perm()); err != nil {
			return err
		}
		return os.Chtimes(dst, st.ModTime(), st.ModTime())
	case st.Mode().IsRegular():
		in, err := os.Open(src)
		if err != nil {
			return err
		}
		defer in.Close()
		out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		if _, err := io.Copy(out, in); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Sync(); err != nil {
			_ = out.Close()
			return err
		}
		if err := out.Close(); err != nil {
			return err
		}
		if err := os.Chmod(dst, st.Mode().Perm()); err != nil {
			return err
		}
		return os.Chtimes(dst, st.ModTime(), st.ModTime())
	}
	return fmt.Errorf("unsupported file type: %s", src)
}
