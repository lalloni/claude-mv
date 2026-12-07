package apply

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"claude-mv/internal/backup"
	"claude-mv/internal/claudestate"
)

// slugCopy copies one source slug dir to its destination. When both names
// are the same directory (a case-only rename on a case-insensitive
// filesystem) the copy is built under tmpNew and swapped in via tmpOld.
type slugCopy struct {
	src, dst       string
	sameDir        bool
	tmpNew, tmpOld string
}

// prepareDir lists what directory mode touches and checks that the state on
// disk still matches the plan.
func (a *applier) prepareDir() error {
	projects := a.l.ProjectsDir()
	if err := a.checkAffected(); err != nil {
		return err
	}
	for _, pr := range a.p.Pairs {
		sc := slugCopy{src: filepath.Join(projects, pr.FromSlug), dst: filepath.Join(projects, pr.ToSlug)}
		if st, err := os.Lstat(sc.src); err != nil || !st.IsDir() {
			return fmt.Errorf("project dir %s is missing or not a directory; re-run to plan again", sc.src)
		}
		a.existing = append(a.existing, sc.src) // kept, and also backed up
		switch st, err := os.Lstat(sc.dst); {
		case sameFile(sc.src, sc.dst):
			sc.sameDir = true
			sc.tmpNew = filepath.Join(projects, ".claude-mv-"+a.id+"-"+pr.ToSlug+".new")
			sc.tmpOld = filepath.Join(projects, ".claude-mv-"+a.id+"-"+pr.ToSlug+".old")
			a.willCreate = append(a.willCreate, sc.tmpNew, sc.tmpOld)
		case errors.Is(err, fs.ErrNotExist):
			a.willCreate = append(a.willCreate, sc.dst)
		case err != nil:
			return err
		case !st.IsDir():
			return fmt.Errorf("destination %s is not a directory", sc.dst)
		case isEmptyDir(sc.dst):
			a.willCreate = append(a.willCreate, sc.dst) // backup records it as an existing empty dir
		default:
			a.existing = append(a.existing, sc.dst) // non-conflicting files the plan accepted
		}
		a.slugs = append(a.slugs, sc)
	}

	if len(a.p.KeyMoves) > 0 {
		path := a.l.ClaudeJSON
		if r, err := filepath.EvalSymlinks(path); err == nil {
			path = r // write through a symlinked ~/.claude.json, keep the link
		}
		data, _, err := readClaudeJSON(path)
		if err != nil {
			return err
		}
		if err := checkClaudeJSON(data, a.p.ClaudeJSONSHA256); err != nil {
			return err // fail fast, before any backup
		}
		a.claudeJSON = path
		a.existing = append(a.existing, path)
		a.volatile = append(a.volatile, path)
	}

	if a.p.MoveFolder {
		from, to := a.p.From, a.p.To
		if st, err := os.Lstat(from); err != nil || !st.IsDir() {
			return fmt.Errorf("FROM %s is missing or not a directory; re-run to plan again", from)
		}
		if sameFile(from, to) {
			a.caseOnlyFolder = true
		} else if exists(to) {
			return fmt.Errorf("TO %s already exists; re-run to plan again", to)
		}
		a.move = &backup.FolderMove{From: from, To: to}
	}
	return nil
}

// checkAffected refuses when the project dirs belonging to FROM differ from
// the plan's pairs (for example a new descendant appeared since the plan).
func (a *applier) checkAffected() error {
	dirs, err := claudestate.FindAffected(a.l, a.p.From)
	if err != nil {
		return err
	}
	want := map[string]bool{}
	for _, pr := range a.p.Pairs {
		want[pr.FromSlug] = true
	}
	for _, d := range dirs {
		if !want[d.Slug] {
			return fmt.Errorf("%w: new project dir %s", ErrStateChanged, d.Dir)
		}
		delete(want, d.Slug)
	}
	for s := range want {
		return fmt.Errorf("%w: project dir %s is gone", ErrStateChanged, filepath.Join(a.l.ProjectsDir(), s))
	}
	return nil
}

func isEmptyDir(p string) bool {
	ents, err := os.ReadDir(p)
	return err == nil && len(ents) == 0
}

func (a *applier) copySlugs() error {
	if a.chosen != nil {
		return a.copySessions()
	}
	for _, sc := range a.slugs {
		target := sc.dst
		if sc.sameDir {
			target = sc.tmpNew
		}
		files, err := a.copyTree(sc.src, target)
		if err != nil {
			return err
		}
		if sc.sameDir {
			if err := os.Rename(sc.src, sc.tmpOld); err != nil {
				return err
			}
			if err := os.Rename(sc.tmpNew, sc.dst); err != nil {
				return err
			}
			// The old name cannot survive a case-only rename; its content
			// is in the backup.
			if err := os.RemoveAll(sc.tmpOld); err != nil {
				return err
			}
		}
		for _, w := range files {
			w.path = filepath.Join(sc.dst, w.path)
			a.written = append(a.written, w)
		}
		a.res.SlugDirs++
		if err := syncDir(filepath.Dir(sc.dst)); err != nil {
			return err
		}
	}
	return nil
}

// copyTree copies src into dst (created if missing, merged if present),
// rewriting the cwd field of every .jsonl file and copying everything else
// verbatim. Modes and mtimes are preserved, symlinks are recreated and never
// followed, and every file is written atomically. It returns the written
// .jsonl files with paths relative to dst.
func (a *applier) copyTree(src, dst string) ([]written, error) {
	type dirMeta struct {
		path  string
		perm  fs.FileMode
		mtime time.Time
	}
	var created []dirMeta
	var files []written
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		a.recordCopied(p, info) // before reading: remove_sources re-checks it
		mode := info.Mode()
		switch {
		case mode.IsDir():
			st, err := os.Lstat(target)
			switch {
			case errors.Is(err, fs.ErrNotExist):
				if err := os.Mkdir(target, 0o700); err != nil {
					return err
				}
				created = append(created, dirMeta{target, mode.Perm(), info.ModTime()})
			case err != nil:
				return err
			case !st.IsDir():
				return fmt.Errorf("%s exists and is not a directory", target)
			}
		case mode&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, target); err != nil {
				return err
			}
		case mode.IsRegular():
			if a.interrupted() {
				return ErrInterrupted
			}
			n, w, err := a.copyFile(p, target, mode.Perm(), info.ModTime())
			if err != nil {
				return err
			}
			if w != nil {
				w.path = rel
				files = append(files, *w)
				a.res.SessionFilesWritten++
				a.res.CwdRewrites += n
			}
		default:
			return fmt.Errorf("unsupported file type: %s", p)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for i := len(created) - 1; i >= 0; i-- { // children before parents
		c := created[i]
		if err := syncDir(c.path); err != nil {
			return nil, err
		}
		if err := os.Chmod(c.path, c.perm); err != nil {
			return nil, err
		}
		if err := os.Chtimes(c.path, c.mtime, c.mtime); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// copyFile copies one regular file atomically, rewriting cwd for .jsonl. For
// .jsonl it returns the number of changed lines and a verify record.
func (a *applier) copyFile(src, dst string, perm fs.FileMode, mtime time.Time) (int, *written, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, nil, err
	}
	defer in.Close()
	if !strings.HasSuffix(src, ".jsonl") {
		return 0, nil, writeAtomic(dst, perm, mtime, func(w io.Writer) error {
			_, err := io.Copy(w, in)
			return err
		})
	}
	var n int
	var st lineStats
	err = writeAtomic(dst, perm, mtime, func(w io.Writer) error {
		var err error
		n, st, err = rewriteJSONL(in, w, "cwd", nil, a.rewrite)
		return err
	})
	if err != nil {
		return 0, nil, err
	}
	return n, &written{jsonl: true, stats: st}, nil
}
