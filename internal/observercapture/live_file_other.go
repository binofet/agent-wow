//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package observercapture

import "os"

func holdLiveFile(*os.File) error { return nil }

// On other platforms the reader relies on the producer's terminal record.
func LiveWriterClosed(*os.File) (bool, error) { return false, nil }
