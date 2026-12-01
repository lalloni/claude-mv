package apply

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// sessionMove moves chosen sessions between two slug dirs.
type sessionMove struct {
	srcDir, dstDir string
	createDst      bool
	sidecars       map[string]bool // ids with a <id>/ directory
}

// prepareSessions lists what session mode touches: each chosen <id>.jsonl
// and <id>/ sidecar (backed up, removed at the end) and their copies in TO's
// slug dir (created). ~/.claude.json and the folders are not touched.
func (a *applier) prepareSessions() error {
	if len(a.p.Pairs) != 1 || len(a.p.SessionIDs) == 0 {
		return errors.New("session plan needs exactly one project pair and at least one session")
	}
	pr := a.p.Pairs[0]
	m := sessionMove{
		srcDir:   filepath.Join(a.l.ProjectsDir(), pr.FromSlug),
		dstDir:   filepath.Join(a.l.ProjectsDir(), pr.ToSlug),
		sidecars: map[string]bool{},
	}
	switch st, err := os.Lstat(m.dstDir); {
	case errors.Is(err, fs.ErrNotExist):
		m.createDst = true
		a.willCreate = append(a.willCreate, m.dstDir)
	case err != nil:
		return err
	case !st.IsDir():
		return fmt.Errorf("destination %s is not a directory", m.dstDir)
	case sameFile(m.srcDir, m.dstDir):
		return fmt.Errorf("FROM and TO share the project dir %s", m.srcDir)
	}
	a.chosen = map[string]bool{}
	for _, id := range a.p.SessionIDs {
		if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
			return fmt.Errorf("invalid session id %q", id)
		}
		a.chosen[id] = true
		file := filepath.Join(m.srcDir, id+".jsonl")
		if st, err := os.Lstat(file); err != nil || !st.Mode().IsRegular() {
			return fmt.Errorf("session file %s is missing or not a regular file; re-run to plan again", file)
		}
		a.existing = append(a.existing, file)
		if !m.createDst {
			a.willCreate = append(a.willCreate, filepath.Join(m.dstDir, id+".jsonl"))
		}
		side := filepath.Join(m.srcDir, id)
		switch st, err := os.Lstat(side); {
		case err == nil && st.IsDir():
			m.sidecars[id] = true
			a.existing = append(a.existing, side)
			if !m.createDst {
				a.willCreate = append(a.willCreate, filepath.Join(m.dstDir, id))
			}
		case err != nil && !errors.Is(err, fs.ErrNotExist):
			return err
		}
	}
	a.sess = m
	return nil
}

// copySessions copies each chosen session (and sidecar) into TO's slug dir
// with cwd rewritten.
func (a *applier) copySessions() error {
	m := a.sess
	if m.createDst {
		st, err := os.Stat(m.srcDir)
		if err != nil {
			return err
		}
		if err := os.Mkdir(m.dstDir, st.Mode().Perm()); err != nil {
			return err
		}
	}
	for _, id := range a.p.SessionIDs {
		if a.interrupted() {
			return ErrInterrupted
		}
		src := filepath.Join(m.srcDir, id+".jsonl")
		dst := filepath.Join(m.dstDir, id+".jsonl")
		if exists(dst) {
			return fmt.Errorf("%s already exists", dst)
		}
		st, err := os.Lstat(src)
		if err != nil {
			return err
		}
		n, w, err := a.copyFile(src, dst, st.Mode().Perm(), st.ModTime())
		if err != nil {
			return err
		}
		w.path = dst
		a.written = append(a.written, *w)
		a.res.SessionFilesWritten++
		a.res.CwdRewrites += n
		if m.sidecars[id] {
			side := filepath.Join(m.dstDir, id)
			if exists(side) {
				return fmt.Errorf("%s already exists", side)
			}
			files, err := a.copyTree(filepath.Join(m.srcDir, id), side)
			if err != nil {
				return err
			}
			for _, f := range files {
				f.path = filepath.Join(side, f.path)
				a.written = append(a.written, f)
			}
		}
	}
	a.res.SlugDirs = 1
	if err := syncDir(m.dstDir); err != nil {
		return err
	}
	return syncDir(filepath.Dir(m.dstDir))
}

// removeSources deletes the chosen sessions from FROM's slug dir (session
// mode only, after verify). The backup keeps the originals.
func (a *applier) removeSources() error {
	if a.chosen == nil {
		return nil
	}
	for _, id := range a.p.SessionIDs {
		if err := os.Remove(filepath.Join(a.sess.srcDir, id+".jsonl")); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if a.sess.sidecars[id] {
			if err := os.RemoveAll(filepath.Join(a.sess.srcDir, id)); err != nil {
				return err
			}
		}
	}
	return syncDir(a.sess.srcDir)
}
