package observercapture

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestLiveSeriesBindsAndBudgetsAcrossSessions(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "observer.ndjson")
	var series LiveSeries
	limits := LiveLimits{SegmentBytes: 900, TotalBytes: 4000}
	first, err := series.Open(path, 99, "Mira", "first", nil, limits)
	if err != nil {
		t.Fatal(err)
	}
	first.Server(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	for range 4 {
		first.Server(opcode.SMSGEmote, []byte{1})
	}
	if err := first.Finish(true); err != nil {
		t.Fatal(err)
	}
	if first.segment < 1 || first.retired == 0 {
		t.Fatal("missing ordinary segment rotation")
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []struct {
		path    string
		guid    uint64
		session string
	}{
		{path, 98, "second"}, {path, 99, "first"}, {path + ".1", 99, "second"},
	} {
		if r, err := series.Open(bad.path, bad.guid, "Mira", bad.session, nil, limits); err == nil || r != nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	// A fresh login may not reset the original configured byte limit, even
	// when a later caller supplies the larger defaults.
	second, err := series.Open(path, 99, "Mira", "second", nil, LiveLimits{})
	if err != nil {
		t.Fatal(err)
	}
	if second.limits.TotalBytes != limits.TotalBytes-first.retired-int64(first.bytes) || second.limits.SegmentBytes != limits.SegmentBytes {
		t.Fatal(second.limits)
	}
	if filepath.Base(second.path) != "observer.ndjson" || filepath.Dir(second.path) == root {
		t.Fatal(second.path)
	}
	if info, err := os.Stat(filepath.Dir(second.path)); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("directory is not private", err)
	}
	if info, err := os.Stat(second.path); err != nil || info.Mode().Perm()&0077 != 0 {
		t.Fatal("file is not private", err)
	}
	second.Server(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	for range 50 {
		second.Server(opcode.SMSGEmote, []byte{2})
	}
	if err := second.Finish(true); err == nil {
		t.Fatal("total allowed unbounded writes")
	}
	if last, err := os.ReadFile(LiveSegmentPath(second.path, second.segment)); err != nil || !bytes.HasSuffix(last, []byte("{\"complete\":false}\n")) {
		t.Fatal("missing incomplete end", err)
	}
	if b, err := os.ReadFile(path); err != nil || !bytes.Equal(b, original) {
		t.Fatal("reused old recording")
	}
	var used int64
	if err := filepath.Walk(root, func(_ string, info os.FileInfo, err error) error {
		if err == nil && info.Mode().IsRegular() {
			used += info.Size()
		}
		return err
	}); err != nil || used > limits.TotalBytes {
		t.Fatal(used, err)
	}
}

func TestLiveSeriesRefusesStaleTargets(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "capture")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	base := filepath.Join(dir, "observer.ndjson")
	var s LiveSeries
	if _, err := s.Open(base, 99, "Mira", "first", nil, LiveLimits{TotalBytes: 1}); err == nil {
		t.Fatal("even the header does not fit")
	}
	if _, err := os.Stat(base); !os.IsNotExist(err) {
		t.Fatal("oversize header created a file")
	}
	s = LiveSeries{}
	for _, id := range []string{"first", "second"} {
		r, err := s.Open(base, 99, "Mira", id, nil, LiveLimits{})
		if err != nil {
			t.Fatal(err)
		}
		r.Server(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
		if err := r.Finish(true); err != nil {
			t.Fatal(err)
		}
	}
	stale := filepath.Dir(s.last.path)
	if err := os.Rename(stale, stale+".archived"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(base, 99, "Mira", "second", nil, LiveLimits{}); err == nil {
		t.Fatal("accepted old session when directory was moved")
	}
	// A fresh session cannot inherit a pre-existing directory either.
	stale = filepath.Join(dir, fmt.Sprintf("relog-99-%x", sha256.Sum256([]byte("collision"))))
	if err := os.Mkdir(stale, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(base, 99, "Mira", "collision", nil, LiveLimits{}); !os.IsExist(err) {
		t.Fatal("stale directory accepted", err)
	}
	if err := os.Rename(dir, dir+".archived"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Open(base, 99, "Mira", "third", nil, LiveLimits{}); err == nil {
		t.Fatal("accepted a substituted root")
	}
}

func TestLiveSeriesKeepsOriginalParentAcrossSymlinkDotDot(t *testing.T) {
	root := t.TempDir()
	a, b := filepath.Join(root, "a"), filepath.Join(root, "b")
	sub := filepath.Join(b, "sub")
	if err := os.MkdirAll(sub, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(a, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(a, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Skip(err)
	}
	// Keep the raw path that the operator supplied. filepath.Join would
	// resolve ".." before the filesystem follows link.
	base := link + filepath.FromSlash("/../observer.ndjson")
	var s LiveSeries
	r, err := s.Open(base, 99, "Mira", "first", nil, LiveLimits{})
	if err != nil {
		t.Fatal(err)
	}
	r.Server(opcode.SMSGLoginVerifyWorld, make([]byte, 20))
	if err := r.Finish(true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(b, "observer.ndjson")); os.IsNotExist(err) {
		t.Skip("platform normalizes the path first")
	} else if err != nil {
		t.Fatal(err)
	}
	if r, err := s.Open(base, 99, "Mira", "next", nil, LiveLimits{}); err == nil {
		_ = r.Finish(false)
		t.Fatal("accepted a relog whose directory resolves differently")
	}
	if entries, err := os.ReadDir(a); err != nil || len(entries) != 1 {
		t.Fatal("wrote to a different directory", err)
	}
}
