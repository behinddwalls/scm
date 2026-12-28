package worktree

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

// lockExclusive locks a file until it is closed, or returns ErrBusy. The lock
// also ends if the process dies.
func lockExclusive(f *os.File) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()),
		windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY,
		0, 1, 0, new(windows.Overlapped))
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return ErrBusy
	}
	return err
}
