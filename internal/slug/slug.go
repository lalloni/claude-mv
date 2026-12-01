// Package slug converts filesystem paths to Claude Code project slugs and
// provides path normalization and prefix rewriting helpers.
package slug

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const maxLen = 200

// Slug replaces every UTF-16 code unit outside [A-Za-z0-9] with '-', as
// Claude Code does (a JavaScript regex without the u flag): a character
// beyond the Basic Multilingual Plane, such as an emoji, becomes "--".
func Slug(abs string) string {
	var b strings.Builder
	for _, r := range abs {
		switch {
		case r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'):
			b.WriteRune(r)
		case r > 0xFFFF:
			b.WriteString("--") // surrogate pair
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// CheckLength reports an error when the slug exceeds the supported length.
func CheckLength(slug string) error {
	if len(slug) > maxLen {
		return fmt.Errorf("unsupported path length: slug is %d chars (max %d)", len(slug), maxLen)
	}
	return nil
}

// Normalize returns an absolute, cleaned path with ~ expanded and symlinks
// resolved for the longest existing prefix; a non-existing tail is kept as is.
func Normalize(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)

	head, tail := abs, ""
	for {
		resolved, err := filepath.EvalSymlinks(head)
		if err == nil {
			return filepath.Join(onDiskNames(resolved), tail), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(head)
		if parent == head {
			return abs, nil
		}
		tail = filepath.Join(filepath.Base(head), tail)
		head = parent
	}
}

// NormalizeParent is Normalize for every component but the last, which is
// kept as typed (not canonicalized and, if a symlink, not resolved). It names
// the destination of a case-only rename, whose last component already
// exists under the other spelling.
func NormalizeParent(p string) (string, error) {
	abs, err := Normalize(p)
	if err != nil {
		return "", err
	}
	full, err := absolute(p)
	if err != nil {
		return "", err
	}
	if filepath.Dir(full) == full {
		return abs, nil
	}
	parent, err := Normalize(filepath.Dir(full))
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, filepath.Base(full)), nil
}

// absolute expands ~ and returns the cleaned absolute path.
func absolute(p string) (string, error) {
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, p[1:])
	}
	return filepath.Abs(p)
}

// onDiskNames replaces each component of the existing path p with the name
// its parent directory actually stores. On a case- or Unicode-normalization-
// insensitive filesystem a path typed as ~/w/gamma may open ~/w/Gamma; Claude
// Code keys state by the stored name, so that is what callers must use. An
// exact match wins; otherwise the entry that is the same file is used,
// preferring a case-insensitive match. Unreadable directories keep the typed
// name.
func onDiskNames(p string) string {
	vol := filepath.VolumeName(p)
	rest := strings.TrimPrefix(p[len(vol):], string(filepath.Separator))
	cur := vol + string(filepath.Separator)
	if rest == "" {
		return cur
	}
	for _, comp := range strings.Split(rest, string(filepath.Separator)) {
		cur = filepath.Join(cur, storedName(cur, comp))
	}
	return cur
}

func storedName(dir, name string) string {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return name
	}
	for _, e := range ents {
		if e.Name() == name {
			return name
		}
	}
	want, err := os.Lstat(filepath.Join(dir, name))
	if err != nil {
		return name
	}
	match := func(fold bool) string {
		for _, e := range ents {
			if fold && !strings.EqualFold(e.Name(), name) {
				continue
			}
			if st, err := os.Lstat(filepath.Join(dir, e.Name())); err == nil && os.SameFile(st, want) {
				return e.Name()
			}
		}
		return ""
	}
	if n := match(true); n != "" {
		return n
	}
	if n := match(false); n != "" {
		return n
	}
	return name
}

// Within reports whether p equals root or lies beneath it.
func Within(p, root string) bool {
	return p == root || strings.HasPrefix(p, root+"/")
}

// Rewrite swaps a leading from for to when val equals from or lies beneath it.
func Rewrite(val, from, to string) (string, bool) {
	if val == from {
		return to, true
	}
	if strings.HasPrefix(val, from+"/") {
		return to + val[len(from):], true
	}
	return val, false
}
