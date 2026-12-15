package buddyloot

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	lootv1 "github.com/agent-wow/agent-wow/modules/buddy-loot/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// unansweredReleaseRig opens an exact corpse, observes its window, presses the
// release and lets it go unanswered: the state Tobin held for 50 minutes (K22).
func unansweredReleaseRig(t *testing.T) (*Service, *fakeSession, *lootv1.OpenCorpseRequest, func(time.Duration)) {
	t.Helper()
	s, f, r := exactCorpseRig(t)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	advance := func(d time.Duration) { now = now.Add(d) }
	if _, err := s.OpenCorpse(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	emit(s, opcode.SMSGLootResponse, windowPacket(corpseGUID, 0))
	if _, err := s.CloseCorpse(context.Background(), &lootv1.CloseCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: r.CorpseGuid}); err != nil {
		t.Fatal(err)
	}
	// Lua owns the response timeout: it retires the unanswered release.
	advance(3 * time.Second)
	if _, err := s.CloseCorpse(context.Background(), &lootv1.CloseCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: r.CorpseGuid, RetireUnconfirmed: true}); err != nil {
		t.Fatal(err)
	}
	s.Tick(context.Background())
	if got := current(t, s); got.Phase != "loot_cleanup_unconfirmed" || got.Reason != "loot_timeout_cleanup_unconfirmed_no_retry" || s.token != "" || len(f.packets) != 2 {
		t.Fatal("fixture must hold an unanswered release with the body free", got, f.packets)
	}
	return s, f, r, advance
}

func countLootPackets(f *fakeSession, code uint32) int {
	n := 0
	for _, p := range f.packets {
		if p.Opcode == code {
			n++
		}
	}
	return n
}

func TestUnansweredReleaseAdmitsANewReleasePressWithoutReplay(t *testing.T) {
	s, f, r, advance := unansweredReleaseRig(t)
	for range 12 {
		advance(time.Second)
		s.Tick(context.Background())
	}
	if countLootPackets(f, opcode.CMSGLootRelease) != 1 {
		t.Fatal("Go replayed the unanswered release on its own", f.packets)
	}
	press := &lootv1.CloseCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: r.CorpseGuid, PressNewRelease: true}
	for i := 1; i <= 2; i++ {
		if _, err := s.CloseCorpse(context.Background(), press); err != nil || countLootPackets(f, opcode.CMSGLootRelease) != 1+i || current(t, s).NewReleasesPressed != uint64(i) {
			t.Fatal("each new release press must be written once", i, err, f.packets)
		}
	}
	other := proto.Clone(press).(*lootv1.CloseCorpseRequest)
	other.CorpseGuid++
	if _, err := s.CloseCorpse(context.Background(), other); status.Code(err) != codes.FailedPrecondition || countLootPackets(f, opcode.CMSGLootRelease) != 3 {
		t.Fatal("a new release named a source that has no unanswered release", err)
	}
	emit(s, opcode.SMSGLootReleaseResponse, append(guidPacket(corpseGUID), 1))
	s.Tick(context.Background())
	got := current(t, s)
	if got.Phase != "idle" || got.ReleasesObserved != 1 || s.cleanup.source != 0 {
		t.Fatal("an observed release did not retire the uncertain record", got)
	}
	if op, _ := s.OpenCorpse(context.Background(), r); !op.ReleaseObserved || !op.Terminal {
		t.Fatal("the original operation did not keep the observed release", op)
	}
}

func TestUnansweredReleaseAdmitsAnOpenOnAnotherCorpseAndKeepsItsOwnReceipt(t *testing.T) {
	s, f, r, _ := unansweredReleaseRig(t)
	if _, err := s.OpenCorpse(context.Background(), &lootv1.OpenCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: r.CorpseGuid, RequestId: "same-corpse-again",
		ExpectedPositionRevision: 1, ExpectedCorpseRevision: 1, ExpectedInventoryRevision: f.world.InventoryRevision}); status.Code(err) != codes.FailedPrecondition {
		t.Fatal("the uncertain source itself was reopened", err)
	}
	next := proto.Clone(f.world.LootableCorpses[0]).(*worldv1.CreatureState)
	next.Guid = corpseGUID + 1
	f.world.LootableCorpses = append(f.world.LootableCorpses, next)
	second := &lootv1.OpenCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: next.Guid, RequestId: "next-corpse",
		ExpectedPositionRevision: 1, ExpectedCorpseRevision: 1, ExpectedInventoryRevision: f.world.InventoryRevision}
	op, err := s.OpenCorpse(context.Background(), second)
	last := f.packets[len(f.packets)-1]
	if err != nil || !op.OpeningTransportWritten || last.Opcode != opcode.CMSGLoot || binary.LittleEndian.Uint64(last.Payload) != next.Guid || s.cleanup.source != 0 {
		t.Fatal("an open on another corpse was refused behind the unanswered release", err, op)
	}
	old, _ := s.OpenCorpse(context.Background(), r)
	if !old.Terminal || old.Phase != "release_unconfirmed_superseded" || old.ReleaseObserved || !s.retired[corpseGUID] {
		t.Fatal("the uncertain release lost its own receipt or retirement", old)
	}
	// The server releases the old loot on the new open and may answer late.
	// That GUID-bound answer belongs only to the old operation.
	emit(s, opcode.SMSGLootReleaseResponse, append(guidPacket(corpseGUID), 1))
	old, _ = s.OpenCorpse(context.Background(), r)
	now, _ := s.OpenCorpse(context.Background(), second)
	if !old.ReleaseObserved || now.ReleaseObserved || now.Terminal || current(t, s).PendingCorpseGuid != next.Guid {
		t.Fatal("a late release answer was credited to the wrong operation", old, now)
	}
}

// An uncertain item take no longer holds opens on other sources: the realm
// handles the earlier take before the later open, and that open releases the
// old loot first. The take keeps its own receipt and its item ID stays in
// permanent push isolation.
func TestUncertainItemTakeAdmitsAnOpenOnAnotherCorpse(t *testing.T) {
	s, f, r := exactCorpseRig(t)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	if _, err := s.OpenCorpse(context.Background(), r); err != nil {
		t.Fatal(err)
	}
	emit(s, opcode.SMSGLootResponse, windowPacket(corpseGUID, 0, lootItem{slot: 2, id: 42, count: 1}))
	if _, err := s.TakeSlot(context.Background(), windowTakeRequest(t, s, true)); err != nil {
		t.Fatal(err)
	}
	// No removal or push ever arrives. Lua closes, then retires the release.
	close := &lootv1.CloseCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: r.CorpseGuid}
	if _, err := s.CloseCorpse(context.Background(), close); err != nil {
		t.Fatal(err)
	}
	now = now.Add(3 * time.Second)
	close.RetireUnconfirmed = true
	if _, err := s.CloseCorpse(context.Background(), close); err != nil {
		t.Fatal(err)
	}
	s.Tick(context.Background())
	if got := current(t, s); got.Phase != "loot_mutation_unconfirmed" || s.token != "" {
		t.Fatal("fixture must hold an uncertain item take", got)
	}
	next := proto.Clone(f.world.LootableCorpses[0]).(*worldv1.CreatureState)
	next.Guid = corpseGUID + 1
	f.world.LootableCorpses = append(f.world.LootableCorpses, next)
	op, err := s.OpenCorpse(context.Background(), &lootv1.OpenCorpseRequest{SessionId: r.SessionId, SelfGuid: r.SelfGuid, CorpseGuid: next.Guid, RequestId: "next-corpse",
		ExpectedPositionRevision: 1, ExpectedCorpseRevision: 1, ExpectedInventoryRevision: f.world.InventoryRevision})
	if err != nil || !op.OpeningTransportWritten {
		t.Fatal("an open on another corpse was refused behind the uncertain take", err, op)
	}
	old, _ := s.OpenCorpse(context.Background(), r)
	if !old.Terminal || old.Phase != "mutation_unconfirmed_superseded" || !s.unconfirmedItems[42] || !s.retired[corpseGUID] {
		t.Fatal("the uncertain take lost its own receipt or push isolation", old, s.unconfirmedItems)
	}
}

// corpse-loot.lua presses one new release for the unanswered source, then goes
// on looting another corpse; Go keeps the old release as its own record.
func TestCorpseLuaPressesANewReleaseThenLootsElsewhere(t *testing.T) {
	s, f, _, _ := unansweredReleaseRig(t)
	next := proto.Clone(f.world.LootableCorpses[0]).(*worldv1.CreatureState)
	next.Guid = corpseGUID + 1
	f.world.LootableCorpses = append(f.world.LootableCorpses, next)
	o, err := s.ObserveCorpses(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	vm := corpsePolicyVM(t, o.SessionId)
	decide := func(now int64) map[string]any {
		o, err := s.ObserveCorpses(context.Background(), &emptypb.Empty{})
		if err != nil {
			t.Fatal(err)
		}
		out := corpsePolicyDecision(t, vm, o, true, false, now)
		a, _ := out["action"].(map[string]any)
		return a
	}
	dispatch := func(a map[string]any, into proto.Message) {
		delete(a, "capability")
		delete(a, "observationSequence")
		raw, _ := json.Marshal(a)
		if err := protojson.Unmarshal(raw, into); err != nil {
			t.Fatal(err)
		}
	}
	a := decide(10000)
	if a["capability"] != "loot_close" || a["pressNewRelease"] != true || a["corpseGuid"] != strconv.FormatUint(corpseGUID, 10) {
		t.Fatal("Lua did not press a new release for the unanswered source", a)
	}
	press := &lootv1.CloseCorpseRequest{}
	dispatch(a, press)
	if _, err := s.CloseCorpse(context.Background(), press); err != nil || countLootPackets(f, opcode.CMSGLootRelease) != 2 {
		t.Fatal("new release press", err, f.packets)
	}
	if a := decide(11000); a != nil {
		t.Fatal("Lua pressed again before the new release's response time", a)
	}
	a = decide(12500)
	if a["capability"] != "loot_open" || a["corpseGuid"] != strconv.FormatUint(next.Guid, 10) {
		t.Fatal("Lua stayed on the unanswered source instead of looting elsewhere", a)
	}
	open := &lootv1.OpenCorpseRequest{}
	dispatch(a, open)
	if op, err := s.OpenCorpse(context.Background(), open); err != nil || !op.OpeningTransportWritten {
		t.Fatal("the new open was refused", err, op)
	}
}
