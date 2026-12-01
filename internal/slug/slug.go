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

// Slug replaces every rune outside [A-Za-z0-9] with a single '-'.
func Slug(abs string) string {
	var b strings.Builder
	for _, r := range abs {
		if r < 128 && (r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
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
			return filepath.Join(resolved, tail), nil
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
