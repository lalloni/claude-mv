package plan

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"

	"claude-mv/internal/claudestate"
	"claude-mv/internal/guard"
	"claude-mv/internal/slug"
)

// buildSessions plans session mode: chosen root sessions of FROM's slug dir
// move to TO's slug dir. Folders and .claude.json are not changed.
func buildSessions(pl *Plan, req Request, p guard.Proc) error {
	from, to := pl.From, pl.To
	pr := Pair{From: from, To: to, FromSlug: slug.Slug(from), ToSlug: slug.Slug(to), Conflicts: []string{}}
	srcDir := filepath.Join(req.Layout.ProjectsDir(), pr.FromSlug)
	dstDir := filepath.Join(req.Layout.ProjectsDir(), pr.ToSlug)

	if info, err := os.Stat(to); errors.Is(err, fs.ErrNotExist) {
		pl.block(CodeInvalid, "TO %s does not exist; session mode needs an existing folder", to)
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		pl.block(CodeInvalid, "TO %s is not a directory", to)
	}

	var re *regexp.Regexp
	if req.Grep != "" {
		var err error
		if re, err = regexp.Compile("(?i)" + req.Grep); err != nil {
			pl.block(CodeInvalid, "invalid --grep: %v", err)
		}
	}

	sessions, err := claudestate.ListSessions(srcDir)
	if errors.Is(err, fs.ErrNotExist) {
		pl.block(CodeInvalid, "no Claude project for FROM %s (%s)", from, srcDir)
		return nil
	}
	if err != nil {
		return err
	}
	if sameFile(srcDir, dstDir) {
		pl.block(CodeInvalid, "FROM and TO share the project dir %s", srcDir)
		return nil
	}

	byID := map[string]claudestate.SessionInfo{}
	for _, s := range sessions {
		byID[s.ID] = s
	}
	chosen := map[string]bool{}
	for _, id := range req.SessionIDs {
		if _, ok := byID[id]; ok {
			chosen[id] = true
		} else {
			pl.block(CodeInvalid, "unknown session id %s in %s", id, srcDir)
		}
	}
	if re != nil {
		for _, s := range sessions {
			if re.MatchString(s.FirstPrompt) {
				chosen[s.ID] = true
			}
		}
	}
	if len(chosen) == 0 {
		pl.block(CodeInvalid, "no sessions selected in %s", srcDir)
		return nil
	}
	for id := range chosen {
		pl.SessionIDs = append(pl.SessionIDs, id)
	}
	sort.Strings(pl.SessionIDs)

	dstIsDir, err := checkDestOwner(pl, dstDir, to)
	if err != nil {
		return err
	}
	for _, id := range pl.SessionIDs {
		pr.Sessions++
		pr.Bytes += byID[id].Size
		sidecar := filepath.Join(srcDir, id)
		if info, err := os.Lstat(sidecar); err == nil && info.IsDir() {
			n, err := treeBytes(sidecar)
			if err != nil {
				return err
			}
			pr.Bytes += n
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		for _, name := range []string{id + ".jsonl", id} {
			if !dstIsDir {
				break
			}
			target := filepath.Join(dstDir, name)
			if _, err := os.Lstat(target); err == nil {
				pr.Conflicts = append(pr.Conflicts, target)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
	}
	if len(pr.Conflicts) > 0 {
		pl.block(CodeConflict, "%s already holds %d of the chosen session(s)", dstDir, len(pr.Conflicts))
	}
	pl.Pairs = append(pl.Pairs, pr)

	recs, err := claudestate.LoadRunRecords(req.Layout)
	if err != nil {
		return err
	}
	liveBlockers(pl, guard.LiveByID(recs, p, chosen))
	return nil
}
