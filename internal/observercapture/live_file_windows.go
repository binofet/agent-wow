package observercapture

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func holdLiveFile(file *os.File) error {
	return windows.LockFileEx(windows.Handle(file.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0,
		&windows.Overlapped{Offset: maxCaptureBytes + 1})
}

func LiveWriterClosed(file *os.File) (bool, error) {
	fd := windows.Handle(file.Fd())
	// Windows byte locks are mandatory. Keep the lease beyond the data.
	lock := &windows.Overlapped{Offset: maxCaptureBytes + 1}
	err := windows.LockFileEx(fd, windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, lock)
	if errors.Is(err, windows.ERROR_LOCK_VIOLATION) || errors.Is(err, windows.ERROR_IO_PENDING) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, windows.UnlockFileEx(fd, 0, 1, 0, lock)
}
