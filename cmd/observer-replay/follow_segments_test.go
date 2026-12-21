package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestFollowCaptureContinuesAcrossRotatedSegments(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "observed.ndjson")
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	source, err := observercapture.CreateLiveWithLimits(path, who.GUID, who.Name, "aw-fixture",
		&observercapture.SyntheticSelection{Race: who.Race, Class: who.Class, Level: who.Level},
		observercapture.LiveLimits{SegmentBytes: 1500, TotalBytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	finished := false
	defer func() {
		if !finished {
			_ = source.Finish(false)
		}
	}()
	pose := ViewPose{MapID: 429, X: 5, Y: -14, Z: 17, Orientation: 2}
	source.Server(opcode.SMSGLoginVerifyWorld, liveWorldPosition(pose))
	source.Server(opcode.SMSGUpdateObject, liveSelfCreate(who, pose, 0))
	feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = feed.close() }()

	// Each emote fills most of a small segment, so the producer links a new
	// segment while the follower is attached and waiting at EOF.
	emotes := make([][]byte, 10)
	for i := range emotes {
		emotes[i] = bytes.Repeat([]byte{byte(i + 1)}, 400)
		source.Server(opcode.SMSGEmote, emotes[i])
		time.Sleep(2 * time.Millisecond)
	}
	lastUS := *feed.bootstrap[len(feed.bootstrap)-1].AtUS
	for i, want := range emotes {
		packet, err := feed.next(ctx)
		if err != nil {
			t.Fatalf("emote %d: %v", i, err)
		}
		if packet.Opcode != opcode.SMSGEmote || !bytes.Equal(packet.Payload, want) || packet.Sequence != uint64(i+3) {
			t.Fatalf("emote %d arrived as sequence %d op %#x", i, packet.Sequence, packet.Opcode)
		}
		if *packet.AtUS < lastUS || *packet.AtMS != *packet.AtUS/1000 {
			t.Fatalf("emote %d moved the relayed timeline back: %d after %d", i, *packet.AtUS, lastUS)
		}
		lastUS = *packet.AtUS
	}
	if feed.segment < 3 {
		t.Fatalf("follower stayed in segment %d; the fixture did not rotate", feed.segment)
	}
	if elapsed := time.Since(feed.startedAt); time.Duration(lastUS)*time.Microsecond > elapsed {
		t.Fatalf("rebased timeline %dus is ahead of the wall clock %v", lastUS, elapsed)
	}
	if err := source.Finish(true); err != nil {
		t.Fatal(err)
	}
	finished = true
	if _, err := feed.next(ctx); !errors.Is(err, errObservedEnded) {
		t.Fatalf("completed rotated capture ended with %v", err)
	}
}

func TestFollowCaptureRejectsForeignOrSkippedContinuation(t *testing.T) {
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	pose := ViewPose{MapID: 429}
	for name, tc := range map[string]struct {
		link    int
		session string
		segment int
	}{
		"missing selection": {link: 1, session: "aw-fixture", segment: 1},
		"foreign session":   {link: 1, session: "aw-other", segment: 1},
		"wrong number":      {link: 1, session: "aw-fixture", segment: 2},
		"skipped segment":   {link: 2, session: "aw-fixture", segment: 2},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			path := filepath.Join(t.TempDir(), "observed.ndjson")
			file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			followFixtureHeader(t, file, who)
			link, _ := json.Marshal(map[string]any{"complete": false, "continuation": tc.link})
			followFixtureAppend(t, file,
				followFixtureRow(t, 1, "server", opcode.SMSGLoginVerifyWorld, liveWorldPosition(pose)),
				followFixtureRow(t, 2, "server", opcode.SMSGUpdateObject, liveSelfCreate(who, pose, 0)),
				append(link, '\n'))
			if err := file.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := os.OpenFile(observercapture.LiveSegmentPath(path, tc.link), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
			if err != nil {
				t.Fatal(err)
			}
			header := map[string]any{
				"format": observercapture.LiveFormat, "source": observercapture.LiveSource,
				"sessionId": tc.session, "startedAt": time.Now().UTC(), "segment": tc.segment,
				"character": map[string]string{"guid": "3", "name": who.Name},
			}
			if name != "missing selection" {
				header["selection"] = observercapture.SyntheticSelection{Race: who.Race, Class: who.Class, Level: who.Level}
			}
			if err := json.NewEncoder(next).Encode(header); err != nil {
				t.Fatal(err)
			}
			followFixtureAppend(t, next, followFixtureRow(t, 3, "server", opcode.SMSGEmote, []byte{1}))
			if err := next.Close(); err != nil {
				t.Fatal(err)
			}
			feed, err := openFollowCapture(ctx, path, who, "aw-fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = feed.close() }()
			if packet, err := feed.next(ctx); !errors.Is(err, errObservedSegment) {
				t.Fatalf("continuation was accepted: %+v (%v)", packet, err)
			}
		})
	}
}

func TestFollowBootstrapRequiresCurrentVisitAndFinalSelf(t *testing.T) {
	who := ViewCharacter{GUID: 3, Name: "Joel", Race: 1, Class: 1, Level: 60}
	old := ViewPose{MapID: 1}
	current := ViewPose{MapID: 489, X: 4}
	removed := liveSelfCreate(who, old, 0)
	removed[0] = 2
	removed = append(removed, 4, 1, 0, 0, 0, 1, 3) // out of range after create
	for name, tail := range map[string]uint64{"ordered": 7, "repeat": 6, "gap": 8} {
		t.Run(name, func(t *testing.T) {
			file, err := os.CreateTemp(t.TempDir(), "capture")
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			followFixtureHeader(t, file, who)
			followFixtureAppend(t, file,
				followFixtureRow(t, 1, "server", opcode.SMSGLoginVerifyWorld, liveWorldPosition(old)),
				followFixtureRow(t, 2, "server", opcode.SMSGUpdateObject, removed),
				followFixtureRow(t, 3, "server", opcode.SMSGTransferPending, []byte{233, 1, 0, 0}),
				followFixtureRow(t, 4, "server", opcode.SMSGUpdateObject, liveSelfCreate(who, old, 0)),
				followFixtureRow(t, 5, "server", opcode.SMSGNewWorld, liveWorldPosition(current)),
				followFixtureRow(t, 6, "server", opcode.SMSGCompressedUpdateObject, followFixtureCreate(t, who, current)),
				followFixtureRow(t, tail, "server", opcode.SMSGGroupDestroyed, []byte{}),
				[]byte("{\"complete\":true}\n"))
			f, err := openFollowCapture(t.Context(), file.Name(), who, "aw-fixture")
			if err != nil {
				t.Fatal(err)
			}
			defer f.close()
			if f.pose != current || f.sequence != 6 || len(f.bootstrap) != 6 {
				t.Fatal("bootstrap accepted a withdrawn or transferring player")
			}
			p, err := f.next(t.Context())
			if tail != 7 {
				if err == nil || errors.Is(err, errObservedEnded) {
					t.Fatal("invalid boundary accepted")
				}
				return
			}
			if err != nil || p.Sequence != 7 || p.Opcode != opcode.SMSGGroupDestroyed || *p.AtUS != 6000 {
				t.Fatal("lost ordered party change or source time", err)
			}
			if _, err := f.next(t.Context()); !errors.Is(err, errObservedEnded) {
				t.Fatal("lost terminal", err)
			}
		})
	}
}
