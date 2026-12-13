package policyrecord

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func recordTicks(t *testing.T, root, episode, codec string, segmentBytes int64, from, to uint64) *Recorder {
	t.Helper()
	r, err := Open(Options{Root: root, Raw: true, Block: true, SegmentBytes: segmentBytes, Codec: codec}, "5")
	if err != nil {
		t.Fatal(err)
	}
	r.Begin(header(episode))
	r.Write(SlotRecord{T: "slot", Table: "unit", Op: "assign", Slot: 0, GUID: "5"})
	for tick := from; tick <= to; tick++ {
		noise := fmt.Sprintf("%x", tick*2654435761*tick)
		body := fmt.Sprintf(`{"kind":"encounter_observation","sequence":"%d","clock":{"monotonicMs":%d},"value":{"visitId":"3","tick":%d,"noise":"%s"}}`,
			tick, tick*250, tick, strings.Repeat(noise, 6))
		r.Write(RawEvent{Kind: "encounter_observation", Seq: tick, Body: []byte(body)})
		r.Write(row(tick))
	}
	return r
}

func TestZstdSegmentsRollReadBackAndValidate(t *testing.T) {
	root := t.TempDir()
	recordTicks(t, root, "ep", "zstd", 6<<10, 1, 400).Close("test")
	dir := filepath.Join(root, "5", "ep")
	segments, _ := filepath.Glob(filepath.Join(dir, "seg-*.ndjson.zst"))
	if gz, _ := filepath.Glob(filepath.Join(dir, "*.gz")); len(segments) < 2 || len(gz) != 0 {
		t.Fatalf("zstd segments %d, gzip files %d", len(segments), len(gz))
	}
	rows, events := 0, 0
	truncated, err := ReadEpisode(dir, func(_ int, record map[string]any) error {
		switch record["t"] {
		case "row":
			rows++
		case "event":
			events++
			// Deltas expand in a zstd segment as in a gzip one.
			if value := record["value"].(map[string]any); value["visitId"] != "3" || value["noise"] == nil {
				t.Fatalf("event %v is not complete", record["seq"])
			}
		}
		return nil
	})
	if err != nil || truncated || rows != 400 || events != 400 {
		t.Fatalf("rows %d events %d truncated %v err %v", rows, events, truncated, err)
	}
	if episodes, _ := Episodes(root); len(episodes) != 1 {
		t.Fatalf("episodes %v", episodes)
	}
	report, err := Validate(root)
	if err != nil || len(report.Problems) != 0 || report.Rows != 400 || report.Segments != len(segments) || report.Bytes == 0 {
		t.Fatalf("report %+v err %v", report, err)
	}
}

// A recording made before the change and one made after read the same way,
// and so does an episode whose segments are of both kinds.
func TestReaderTakesGzipZstdAndAMixedEpisode(t *testing.T) {
	root := t.TempDir()
	recordTicks(t, root, "old", "", 1<<20, 1, 50).Close("test")
	recordTicks(t, root, "new", "zstd", 1<<20, 1, 50).Close("test")
	if _, err := os.Stat(filepath.Join(root, "5", "old", "seg-000000.ndjson.gz")); err != nil {
		t.Fatal("the default codec is no longer gzip:", err)
	}
	// Re-encode the gzip episode's only segment as a second, zstd segment.
	old := filepath.Join(root, "5", "old")
	file, _ := os.Open(filepath.Join(old, "seg-000000.ndjson.gz"))
	gz, _ := gzip.NewReader(file)
	plain, _ := io.ReadAll(gz)
	file.Close()
	out, _ := os.Create(filepath.Join(old, "seg-000001.ndjson.zst"))
	encoder, _ := zstd.NewWriter(out)
	encoder.Write(plain)
	encoder.Close()
	out.Close()
	os.WriteFile(filepath.Join(old, "seg-000002.ndjson.txt"), []byte("not a segment"), 0o600)

	count := func(dir string) (rows int, order []int) {
		if _, err := ReadEpisode(dir, func(segment int, record map[string]any) error {
			if record["t"] == "row" {
				rows++
			}
			if len(order) == 0 || order[len(order)-1] != segment {
				order = append(order, segment)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return rows, order
	}
	if rows, order := count(old); rows != 100 || len(order) != 2 {
		t.Fatalf("mixed episode rows %d segments %v", rows, order)
	}
	if rows, _ := count(filepath.Join(root, "5", "new")); rows != 50 {
		t.Fatalf("zstd episode rows %d", rows)
	}
	if episodes, _ := Episodes(root); len(episodes) != 2 {
		t.Fatalf("episodes %v", episodes)
	}
}

// A zstd recording that is still open (flushed, not closed) reads up to the
// last flush and says it was cut short, as a gzip one does.
func TestOpenZstdRecordingReadsUpToItsLastFlush(t *testing.T) {
	root := t.TempDir()
	r := recordTicks(t, root, "ep", "zstd", 8<<20, 1, 3000)
	defer r.Close("test")
	dir := filepath.Join(root, "5", "ep")
	copied := filepath.Join(t.TempDir(), "5", "ep")
	os.MkdirAll(copied, 0o700)
	// Block makes every Write wait for the writer, and the writer flushes
	// every 256 KiB of records, so most of the 3000 ticks are on disk.
	data, err := os.ReadFile(filepath.Join(dir, "seg-000000.ndjson.zst"))
	if err != nil || len(data) == 0 {
		t.Fatal("nothing flushed yet", err)
	}
	os.WriteFile(filepath.Join(copied, "seg-000000.ndjson.zst"), data, 0o600)
	rows := 0
	truncated, err := ReadEpisode(copied, func(_ int, record map[string]any) error {
		if record["t"] == "row" {
			rows++
		}
		return nil
	})
	if err != nil || rows == 0 || rows > 3000 {
		t.Fatalf("rows %d truncated %v err %v", rows, truncated, err)
	}
	// Cut mid-frame as well: a copy taken while a block is being written.
	os.WriteFile(filepath.Join(copied, "seg-000000.ndjson.zst"), data[:len(data)-7], 0o600)
	if _, err := ReadEpisode(copied, func(int, map[string]any) error { return nil }); err != nil {
		t.Fatal("a cut zstd segment is an error:", err)
	}
}

func TestUnknownCodecIsRefused(t *testing.T) {
	if _, err := Open(Options{Root: t.TempDir(), Codec: "lz4"}, "5"); err == nil {
		t.Fatal("an unknown codec was accepted")
	}
}

// Measurement, not a check: set POLICY_RECORD_RATIO to an episode directory
// of a real recording to see what each codec makes of the same records,
// written with the recorder's own flush cadence.
func TestCodecRatioOnARecording(t *testing.T) {
	dir := os.Getenv("POLICY_RECORD_RATIO")
	if dir == "" {
		t.Skip("set POLICY_RECORD_RATIO to an episode directory")
	}
	segments, _ := segmentFiles(dir)
	var asRecorded int64
	sizes := map[string]*byteCount{"gzip": {}, "zstd": {}}
	gz := gzip.NewWriter(sizes["gzip"])
	zs, _ := zstd.NewWriter(sizes["zstd"], zstd.WithEncoderConcurrency(1))
	var plainBytes, unflushed int64
	for _, name := range segments {
		info, _ := os.Stat(name)
		asRecorded += info.Size()
		file, err := os.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		var stream io.Reader
		if strings.HasSuffix(name, ".zst") {
			decoder, _ := zstd.NewReader(file)
			defer decoder.Close()
			stream = decoder
		} else if stream, err = gzip.NewReader(file); err != nil {
			t.Fatal(err)
		}
		buffer := make([]byte, 64<<10)
		for {
			n, err := stream.Read(buffer)
			gz.Write(buffer[:n])
			zs.Write(buffer[:n])
			plainBytes += int64(n)
			if unflushed += int64(n); unflushed >= 256<<10 {
				unflushed = 0
				gz.Flush()
				zs.Flush()
			}
			if err != nil {
				break
			}
		}
		file.Close()
	}
	gz.Close()
	zs.Close()
	t.Logf("segments %d  as recorded %d  uncompressed %d  gzip %d  zstd %d  gzip/zstd %.2f",
		len(segments), asRecorded, plainBytes, sizes["gzip"].n, sizes["zstd"].n, float64(sizes["gzip"].n)/float64(sizes["zstd"].n))
}

type byteCount struct{ n int64 }

func (c *byteCount) Write(p []byte) (int, error) { c.n += int64(len(p)); return len(p), nil }
