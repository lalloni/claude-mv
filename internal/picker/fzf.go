package picker

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	fzf "github.com/junegunn/fzf/src"
)

// This is the only file that imports the fzf library (pinned in go.mod; its
// Go API is officially experimental).
//
// Each item goes to fzf as one line of tab-separated fields:
//
//	INDEX \t DISPLAY \t SEARCH \t PREVIEW
//
// --with-nth 2..3 shows DISPLAY followed by SEARCH (fzf cannot match fields
// it does not show), --accept-nth 1 makes fzf print only INDEX for each
// selected line, and the preview command prints field 4, which is encoded
// for printf %b so it can carry newlines.

type fzfPicker struct{}

// NewFzf returns the Picker backed by the fzf library. The UI is drawn on
// /dev/tty, so stdin and stdout may be redirected; selections come back
// through the library's output channel, never the process's stdout.
func NewFzf() Picker { return fzfPicker{} }

func (fzfPicker) Pick(items []Item, opts Options) ([]int, error) {
	if len(items) == 0 {
		return nil, ErrNoItems
	}
	fo, err := fzf.ParseOptions(false, fzfArgs(items, opts)) // false: ignore $FZF_DEFAULT_OPTS(_FILE)
	if err != nil {
		return nil, fmt.Errorf("picker: fzf options: %w", err)
	}

	in := make(chan string, len(items))
	for i, it := range items {
		in <- encodeLine(i, it)
	}
	close(in)
	fo.Input = in

	out := make(chan string)
	fo.Output = out
	var lines []string
	collected := make(chan struct{})
	go func() {
		for l := range out {
			lines = append(lines, l)
		}
		close(collected)
	}()

	code, runErr := fzf.Run(fo)
	close(out)
	<-collected

	switch code {
	case fzf.ExitOk:
	case fzf.ExitNoMatch, fzf.ExitInterrupt:
		return nil, ErrAborted
	default:
		if runErr == nil {
			runErr = fmt.Errorf("exit status %d", code)
		}
		return nil, fmt.Errorf("picker: fzf: %w", runErr)
	}

	sel := make([]int, 0, len(lines))
	for _, l := range lines {
		i, err := strconv.Atoi(strings.TrimSpace(l))
		if err != nil || i < 0 || i >= len(items) {
			return nil, fmt.Errorf("picker: unexpected fzf output %q", l)
		}
		sel = append(sel, i)
	}
	if len(sel) == 0 {
		return nil, ErrAborted
	}
	sort.Ints(sel)
	return sel, nil
}

func fzfArgs(items []Item, opts Options) []string {
	args := []string{
		"--height=50%", "--min-height=10", "--layout=reverse",
		"--scheme=default", "--tiebreak=index",
		"--delimiter=\t", "--with-nth=2..3", "--accept-nth=1",
		"--prompt=" + oneLine(opts.Prompt),
		"--no-mouse",
	}
	if opts.Header != "" {
		args = append(args, "--header="+opts.Header)
	}
	if opts.Multi {
		args = append(args, "--multi")
	} else {
		args = append(args, "--no-multi")
	}
	for _, it := range items {
		if it.Preview != "" {
			args = append(args,
				"--with-shell=/bin/sh -c",
				"--preview=printf '%b' {4}",
				"--preview-window=right,50%,wrap")
			break
		}
	}
	return args
}

func encodeLine(i int, it Item) string {
	return strconv.Itoa(i) + "\t" + oneLine(it.Display) + "\t" + oneLine(it.Search) + "\t" + encodePreview(it.Preview)
}

// Preview text comes from untrusted transcripts: it is capped so one huge
// item cannot bloat the process or the fzf command line handling.
const (
	maxPreviewBytes = 16 << 10
	maxPreviewLines = 200
	truncatedMarker = "…(truncated)"
)

// truncatePreview cuts s to maxPreviewLines lines and maxPreviewBytes bytes,
// on a rune boundary, and appends a marker when it cut anything.
func truncatePreview(s string) string {
	cut := false
	if n := strings.Count(s, "\n"); n >= maxPreviewLines {
		idx := 0
		for k := 0; k < maxPreviewLines; k++ {
			idx += strings.IndexByte(s[idx:], '\n') + 1
		}
		if idx < len(s) {
			s, cut = s[:idx-1], true
		}
	}
	if len(s) > maxPreviewBytes {
		i := maxPreviewBytes
		for i > 0 && !utf8.RuneStart(s[i]) {
			i--
		}
		s, cut = s[:i], true
	}
	if cut {
		s += "\n" + truncatedMarker
	}
	return s
}

// oneLine keeps a field on one line and free of the field delimiter.
func oneLine(s string) string {
	return strings.NewReplacer("\x00", "", "\t", " ", "\r", " ", "\n", " ").Replace(s)
}

// encodePreview escapes s for printf %b: every backslash is doubled, so the
// only escapes left are the newlines and tabs written here.
func encodePreview(s string) string {
	return strings.NewReplacer("\x00", "", "\\", "\\\\", "\n", "\\n", "\t", "\\t", "\r", "").Replace(truncatePreview(s))
}
