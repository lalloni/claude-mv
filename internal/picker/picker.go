// Package picker is the interactive fuzzy selection used to fill in missing
// command-line parameters. The UI library is hidden behind Picker so it can be
// swapped by changing this package only.
package picker

import "errors"

// Item is one selectable entry.
type Item struct {
	Value   string // what the caller uses once the item is picked
	Display string // the line shown in the list
	Search  string // extra text matched by the query (shown after Display)
	Preview string // text shown in the preview window for this item (may be multi-line)
}

// Options configures one Pick.
type Options struct {
	Prompt string
	Header string
	Multi  bool
	// PreviewCmd, when set, is the argv prefix of a command the list runs for
	// the highlighted item only; the item's Value is appended as one
	// argument, base64-encoded (std encoding). It takes precedence over
	// Item.Preview. fzf expands its own placeholders ({}, {2}, {q}, ...)
	// anywhere in the command regardless of quoting, so if any element
	// contains '{' or '}' the whole PreviewCmd is ignored (static previews
	// are used instead, no error); the only placeholder emitted is our {5}.
	// Use it when building previews up front would be costly.
	PreviewCmd []string
}

// ErrAborted reports that the user cancelled the pick (Esc, Ctrl-C, Ctrl-D)
// or accepted with nothing matching.
var ErrAborted = errors.New("aborted")

// ErrNoItems reports that Pick was called with no items.
var ErrNoItems = errors.New("nothing to pick")

// Picker shows items and returns the indexes into items the user selected:
// exactly one for a single-select, one or more for Multi. A cancel returns
// nil, ErrAborted. Empty items return nil, ErrNoItems.
type Picker interface {
	Pick(items []Item, opts Options) ([]int, error)
}
