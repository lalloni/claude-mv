package picker

import (
	"encoding/base64"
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

	_, lazy := previewOption(opts.PreviewCmd)
	in := make(chan string, len(items))
	for i, it := range items {
		in <- encodeLine(i, it, lazy)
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
	if pv, ok := previewOption(opts.PreviewCmd); ok {
		args = append(args, "--with-shell=/bin/sh -c", pv, "--preview-window=right,50%,wrap")
		return args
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

// previewOption builds the --preview option that runs cmd with the hidden
// base64 value field ({5}) appended. fzf substitutes its placeholders ({},
// {2}, {q}, ...) anywhere in the template, ignoring our quoting, so a cmd
// element containing a brace is refused (ok false) and {5} stays the only
// placeholder.
func previewOption(cmd []string) (string, bool) {
	if len(cmd) == 0 {
		return "", false
	}
	quoted := make([]string, len(cmd))
	for i, a := range cmd {
		if strings.ContainsAny(a, "{}") {
			return "", false
		}
		quoted[i] = shellQuote(a)
	}
	return "--preview=" + strings.Join(quoted, " ") + " {5}", true
}

// shellQuote single-quotes s for /bin/sh.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// encodeLine builds INDEX \t DISPLAY \t SEARCH \t PREVIEW \t VALUE(base64).
// The preview is skipped when a PreviewCmd is used.
func encodeLine(i int, it Item, lazy bool) string {
	pv := ""
	if !lazy {
		pv = encodePreview(it.Preview)
	}
	return strconv.Itoa(i) + "\t" + oneLine(it.Display) + "\t" + oneLine(it.Search) + "\t" + pv + "\t" +
		base64.StdEncoding.EncodeToString([]byte(it.Value))
}

// Preview text comes from untrusted transcripts: the encoded text is capped
// so one huge item cannot bloat the process or the fzf command line handling.
const (
	maxPreviewBytes = 16 << 10
	maxPreviewLines = 200
	truncatedMarker = "…(truncated)"
)

// capLines keeps at most maxPreviewLines lines of s and reports whether it
// cut anything.
func capLines(s string) (string, bool) {
	idx := 0
	for k := 0; k < maxPreviewLines; k++ {
		j := strings.IndexByte(s[idx:], '\n')
		if j < 0 {
			return s, false
		}
		idx += j + 1
	}
	if idx >= len(s) {
		return s, false
	}
	return s[:idx-1], true
}

// oneLine keeps a field on one line and free of the field delimiter.
func oneLine(s string) string {
	return strings.NewReplacer("\x00", "", "\t", " ", "\r", " ", "\n", " ").Replace(s)
}

// encodePreview escapes s for printf %b: every backslash is doubled, so the
// only escapes left are the newlines and tabs written here. The result is at
// most about maxPreviewBytes long, cut on a rune boundary and never inside an
// escape pair, and ends with a marker when text was dropped.
func encodePreview(s string) string {
	s, cut := capLines(s)
	if len(s) > 2*maxPreviewBytes { // bound the work; the encoded cap applies below
		s, cut = s[:2*maxPreviewBytes], true
	}
	enc := strings.NewReplacer("\x00", "", "\\", "\\\\", "\n", "\\n", "\t", "\\t", "\r", "").Replace(strings.ToValidUTF8(s, ""))
	if len(enc) > maxPreviewBytes {
		j := 0
		for j < len(enc) {
			step := 1
			if enc[j] == '\\' {
				step = 2
			} else {
				_, step = utf8.DecodeRuneInString(enc[j:])
			}
			if j+step > maxPreviewBytes {
				break
			}
			j += step
		}
		enc, cut = enc[:j], true
	}
	if cut {
		enc += "\\n" + truncatedMarker
	}
	return enc
}
