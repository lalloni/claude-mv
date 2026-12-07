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

// SetBeforeRemoveDir installs a hook run in directory mode's remove_sources
// before each source slug dir is checked and removed. It returns a function
// that removes the hook. The hook is package-global: tests that set it must
// not run in parallel.
func SetBeforeRemoveDir(f func(path string)) func() {
	beforeRemoveDir = f
	return func() { beforeRemoveDir = nil }
}

// SetBeforeFinalCheck installs a hook run in directory mode's remove_sources
// after a source slug dir passed the destination check and right before the
// final unchanged-source check and its removal. It returns a function that
// removes the hook. The hook is package-global: tests that set it must not
// run in parallel.
func SetBeforeFinalCheck(f func(path string)) func() {
	beforeFinalCheck = f
	return func() { beforeFinalCheck = nil }
}
