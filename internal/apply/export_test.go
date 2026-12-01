package apply

// SetBeforeRename installs a hook run inside the live history rewrite before
// each growth check, i.e. between reading the file and replacing it. It
// returns a function that removes the hook.
func SetBeforeRename(f func(path string)) func() {
	beforeCheck = f
	return func() { beforeCheck = nil }
}

// SetAfterHistoryRename installs a hook run right after the rewritten
// history replaced the file; its error fails rewrite_history there.
func SetAfterHistoryRename(f func(path string) error) func() {
	afterRename = f
	return func() { afterRename = nil }
}
