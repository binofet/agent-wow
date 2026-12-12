package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type collector struct {
	bytes.Buffer
	closed chan struct{}
}

func (c *collector) Close() error { close(c.closed); return nil }

func TestResumeFeedsTheHeaderThenAClusterNearTheLiveEdge(t *testing.T) {
	path := filepath.Join(t.TempDir(), "spool.mkv")
	header := append([]byte("EBML-HEADER-AND-TRACKS"), clusterID...)
	header = header[:len(header)-len(clusterID)]
	cluster := func(fill byte, size int) []byte {
		return append(append([]byte{}, clusterID...), bytes.Repeat([]byte{fill}, size)...)
	}

	young := append(append([]byte{}, header...), cluster('a', 1000)...)
	os.WriteFile(path, young, 0o600)
	file, _ := os.OpenFile(path, os.O_RDWR, 0)
	defer file.Close()
	head, resume, err := matroskaResume(file)
	if err != nil || head != int64(len(header)) || resume != head {
		t.Fatalf("a young file starts at its first cluster: %d %d %v", head, resume, err)
	}

	// A long-running spool: resume at a cluster inside the last few megabytes.
	var body bytes.Buffer
	body.Write(header)
	for body.Len() < resumeWindow+spoolHeadKeep+(3<<20) {
		body.Write(cluster('b', 700_000))
	}
	os.WriteFile(path, body.Bytes(), 0o600)
	head, resume, err = matroskaResume(file)
	size := int64(body.Len())
	if err != nil || head != int64(len(header)) || resume <= size-resumeWindow-1 || resume >= size ||
		!bytes.Equal(body.Bytes()[resume:resume+4], clusterID) {
		t.Fatalf("resume %d of %d (header %d) %v", resume, size, head, err)
	}

	// follow sends the header, then everything from the resume point, then
	// whatever the recorder appends afterwards.
	out := &collector{closed: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- follow(ctx, file, head, resume, out, func() {}) }()
	appended := cluster('c', 5000)
	time.Sleep(100 * time.Millisecond)
	writer, _ := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	writer.Write(appended)
	writer.Close()
	time.Sleep(200 * time.Millisecond)
	cancel()
	<-done
	<-out.closed
	want := append(append(append([]byte{}, header...), body.Bytes()[resume:]...), appended...)
	if !bytes.Equal(out.Bytes(), want) {
		t.Fatalf("fed %d bytes, want %d", out.Len(), len(want))
	}

	empty := filepath.Join(t.TempDir(), "empty.mkv")
	os.WriteFile(empty, []byte("EBML only"), 0o600)
	other, _ := os.Open(empty)
	defer other.Close()
	if _, _, err := matroskaResume(other); err != errNoCluster {
		t.Fatalf("a spool without a cluster is not ready: %v", err)
	}
}

func TestNewestSpoolNeedsAPublishedOrigin(t *testing.T) {
	root := t.TempDir()
	if _, _, err := newestSpool(root); !os.IsNotExist(err) {
		t.Fatalf("no spool yet: %v", err)
	}
	for index, name := range []string{"run-1", "run-2", "run-3"} {
		dir := filepath.Join(root, name)
		os.MkdirAll(dir, 0o700)
		if name == "run-3" {
			continue // The recorder has not published this run's origin.
		}
		origin := `{"video":"` + filepath.Join(dir, "v.mkv") + `","audio":null,"originWallBeforeUs":10,"originWallAfterUs":12}`
		os.WriteFile(filepath.Join(dir, "origin.json"), []byte(origin), 0o600)
		stamp := time.Now().Add(time.Duration(index) * time.Minute)
		os.Chtimes(filepath.Join(dir, "origin.json"), stamp, stamp)
	}
	dir, origin, err := newestSpool(root)
	if err != nil || filepath.Base(dir) != "run-2" || origin.Audio != nil || origin.OriginWallAfterUs != 12 {
		t.Fatalf("got %s %+v %v", dir, origin, err)
	}
}
