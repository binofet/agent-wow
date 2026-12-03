//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package observercapture

import (
	"errors"
	"os"
	"syscall"
)

func holdLiveFile(file *os.File) error {
	return syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

// LiveWriterClosed detects closure of a live capture writer. The file lock
// belongs to this single capture, and the OS releases it even on process exit.
func LiveWriterClosed(file *os.File) (bool, error) {
	fd := int(file.Fd())
	err := syscall.Flock(fd, syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, syscall.Flock(fd, syscall.LOCK_UN)
}
