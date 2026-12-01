package apply

// SetBeforeRename installs a hook run inside the live history rewrite,
// between reading the file and renaming the result over it. It returns a
// function that removes the hook.
func SetBeforeRename(f func(path string)) func() {
	beforeRename = f
	return func() { beforeRename = nil }
}
