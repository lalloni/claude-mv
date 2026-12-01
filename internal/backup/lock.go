package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"claude-mv/internal/claudestate"
)

// ErrLocked is returned by Lock when another claude-mv holds the lock.
var ErrLocked = errors.New("another claude-mv apply or restore is running")

// Lock takes an exclusive, non-blocking flock on <BackupsDir>/.lock, held
// for a whole apply or restore so two claude-mv processes never interleave.
// It fails with ErrLocked if the lock is held. The returned function
// releases it; the kernel also releases it if the process dies.
func Lock(l claudestate.Layout) (unlock func(), err error) {
	if err := os.MkdirAll(l.BackupsDir(), 0o700); err != nil {
		return nil, err
	}
	p := filepath.Join(l.BackupsDir(), ".lock")
	f, err := os.OpenFile(p, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w (lock %s); wait for it to finish", ErrLocked, p)
		}
		return nil, fmt.Errorf("lock %s: %w", p, err)
	}
	return func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
	}, nil
}
