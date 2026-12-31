//go:build windows

package session

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func notifySignals() []os.Signal {
	return []os.Signal{os.Interrupt}
}

// Windows locks are mandatory. Lock one byte far past the content so other
// processes can still read who holds the file.
func lockFile(f *os.File) error {
	err := windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &windows.Overlapped{Offset: 1 << 30})
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) {
		return errBusy
	}
	return err
}

// The temporary file is flushed before the rename. Windows does not support fsync on directories.
func syncDir(string) error { return nil }
