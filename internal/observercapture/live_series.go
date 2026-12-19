package observercapture

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// LiveSeries belongs to one char play command. A self relog may open the
// next recording only after the previous session has stopped admitting
// packets. Its writer can still be flushing in parallel.
type LiveSeries struct {
	base    string
	parent  os.FileInfo
	last    *Recorder
	seen    map[[32]byte]bool
	stopped bool
}

func (s *LiveSeries) Started() bool { return s != nil && s.last != nil }

// Open binds the first recording to the configured path. Later logins
// each need their own segment zero and fresh session and appearance.
func (s *LiveSeries) Open(base string, guid uint64, name, session string, selection *SyntheticSelection, limits LiveLimits) (*Recorder, error) {
	key := sha256.Sum256([]byte(session))
	// The first os.OpenFile sees the raw argument. Cleaning a path
	// containing a symlink followed by ".." can select another parent.
	raw, _ := filepath.Split(base)
	if raw == "" {
		raw = "."
	}
	parent, err := os.Stat(raw)
	if err != nil {
		return nil, err
	}
	path := base
	if old := s.last; old != nil {
		if s.stopped || guid != old.guid || name != old.metadata.Character.Name ||
			base != s.base || !os.SameFile(parent, s.parent) || s.seen[key] {
			return nil, errors.New("live spectator relog requires a fresh session for the original character and directory")
		}
		// Logout/Done follows the last packet. Charge every admitted row,
		// rotated segment and terminal reserve, even if disk output failed.
		limits = old.limits
		limits.TotalBytes = limits.totalBytes() - old.retired - int64(old.bytes)
		if limits.TotalBytes <= 0 {
			return nil, old.limitError()
		}
		// Session IDs are opaque. Never interpolate one as a path component
		// or create a filename that looks like a continuation of the old feed.
		dir := filepath.Dir(base)
		clean, err := os.Stat(dir)
		if err != nil || !os.SameFile(parent, clean) {
			return nil, errors.New("live spectator relog directory differs from original path")
		}
		dir = filepath.Join(dir, fmt.Sprintf("relog-%d-%x", guid, key))
		if err := os.Mkdir(dir, 0700); err != nil {
			return nil, err
		}
		path = filepath.Join(dir, "observer.ndjson")
	}
	r, err := CreateLiveWithLimits(path, guid, name, session, selection, limits)
	if err != nil {
		// Creation may have written a partial header. Never spend that
		// budget again or grow a directory per failed login.
		s.stopped = true
		return nil, err
	}
	if s.last == nil {
		s.base, s.parent = base, parent
		s.seen = make(map[[32]byte]bool)
	}
	s.seen[key] = true
	s.last = r
	return r, nil
}
