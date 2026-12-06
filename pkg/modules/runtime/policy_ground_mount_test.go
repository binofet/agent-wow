package modrt

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"strconv"
	"testing"
	"time"

	buddyactions "github.com/agent-wow/agent-wow/modules/buddy-actions"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	buddyworld "github.com/agent-wow/agent-wow/modules/buddy-world"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementflags"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func groundMountAura(native *buddyactions.Service, guid uint64, id uint32) {
	p := append(spellFixturePackedGUID(guid), 8)
	p = binary.LittleEndian.AppendUint32(p, id)
	if id != 0 {
		p = append(p, 0x19, 40, 1)
	}
	native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGAuraUpdate, Payload: p})
}

func mountEncounterStep(t *testing.T, m *Manager, p *SessionPolicy) (*behavior.ActionReceipt, map[string]any) {
	t.Helper()
	ctx, seq := observeFriendlyEncounter(t, m, p)
	out, receipt, err := p.Step(ctx, map[string]any{"kind": "encounter", "observationSequence": seq}, nil)
	if err != nil {
		t.Fatal(out, err)
	}
	return receipt, out
}

func TestMountedCompanionDismountsForItsSelectedDefense(t *testing.T) {
	for _, tc := range []struct {
		name    string
		unknown bool
	}{{"written", false}, {"unknown", true}} {
		t.Run(tc.name, func(t *testing.T) { mountedDefense(t, tc.unknown) })
	}
}

func mountedDefense(t *testing.T, unknown bool) {
	t.Helper()
	m, native, cb := friendlyEncounterManager(t)
	me := cb.world.Self
	me.SpeedsKnown, me.RunSpeed, me.WalkSpeed = true, 14, 2.5
	me.UnitFlags = movementflags.Mounted
	owner := proto.CloneOf(me)
	owner.Guid, owner.X = 3, 3
	cb.world.Owner, cb.world.ObservedPackets = owner, 10
	cb.party = &partyv1.StateResponse{SessionId: friendlyEncounterSession, Group: &partyv1.Group{
		Known: true, InGroup: true, GroupGuid: 77, LeaderGuid: owner.Guid,
		Members: []*partyv1.Member{{Guid: me.Guid, Online: true, Self: true}, {Guid: owner.Guid, Online: true}},
	}}
	runtimeControlBook(t, native, fixtureSmite, 23238)
	groundMountAura(native, me.Guid, 23238)
	groundMountAura(native, owner.Guid, 23240)
	p, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	mountEncounterStep(t, m, p)
	mountEncounterStep(t, m, p)
	enemy := &worldv1.CreatureState{Guid: policyWolfGUID, Entry: 555, Present: true, MapKnown: true,
		PositionKnown: true, PositionRevision: 1, X: 45, AliveKnown: true, Alive: true, HealthKnown: true,
		Health: 100, MaxHealth: 100, UnitFlagsKnown: true, DynamicFlagsKnown: true,
		AttackVictimKnown: true, AttackVictimGuid: me.Guid, TargetKnown: true, TargetGuid: me.Guid}
	cb.world.NearbyCreatures, cb.world.RequestedCreature = []*worldv1.CreatureState{enemy}, enemy
	me.UnitFlags |= 0x80000
	want := behavior.ActionSettledUnverified
	if unknown {
		want = behavior.ActionUnknown
		send := m.session.SendPacket
		m.session.SendPacket = func(ctx context.Context, code uint32, body []byte) error {
			if err := send(ctx, code, body); err != nil {
				return err
			}
			if code == opcode.CMSGCancelMountAura {
				return errors.New("unconfirmed dismount delivery")
			}
			return nil
		}
	}
	receipt, out := mountEncounterStep(t, m, p)
	if receipt == nil || receipt.Outcome != want || len(cb.writes) != 1 ||
		cb.writes[0].Opcode != opcode.CMSGCancelMountAura || len(cb.writes[0].Payload) != 0 {
		t.Fatal("defender did not release its own mount", out["phase"], out["action"], receipt, len(cb.writes))
	}
	if _, err := p.Reload(context.Background(), followFallbackBundle(t)+"\n-- same defense", p.vm.Status().Revision); err != nil {
		t.Fatal(err)
	}
	me.UnitFlags &^= movementflags.Mounted
	me.RunSpeed = 7
	if _, out = mountEncounterStep(t, m, p); len(cb.writes) != 1 || out["action"] != nil {
		t.Fatal("partial dismount proof resumed or replayed input", out["action"], cb.writes)
	}
	groundMountAura(native, me.Guid, 0)
	_, out = mountEncounterStep(t, m, p)
	action, _ := out["action"].(map[string]any)
	if action["capability"] != "approach_target" || action["targetGuid"] != strconv.FormatUint(policyWolfGUID, 10) {
		t.Fatal("did not return to the original defense", out["phase"], action)
	}
	view, err := native.EncounterObservation(context.Background(), &emptypb.Empty{})
	mount := view.GetNavigation().GetGroundMount()
	if err != nil || mount.GetLastPhase() != "observed_ground_mount_state" || mount.GetEffectObserved() == unknown || len(cb.writes) != 1 {
		t.Fatal("own dismount observation lost transport uncertainty or emitted another packet", mount, err, len(cb.writes))
	}
	if unknown {
		_, pending := p.vm.Inspect()
		found := false
		for _, row := range pending {
			if row.ActionID == 1 && row.Outcome == behavior.ActionUnknown && row.Action["capability"] == "dismount_ground" {
				found = true
			}
		}
		if !found {
			t.Fatal("Lua goal progress erased original UNKNOWN", pending)
		}
	}
}

func TestCompanionFollowsOwnersGroundMountAndDismount(t *testing.T) {
	for _, ambiguous := range []string{"", "mount", "dismount", "default_formation", "swimming_owner", "realm_reject"} {
		m, native, cb := friendlyEncounterManager(t)
		me := cb.world.Self
		me.RunSpeed = 7
		me.SpeedsKnown = true
		owner := proto.CloneOf(me)
		owner.Guid = 3
		owner.X = 4
		owner.RunSpeed = 14
		cb.world.Owner = owner
		runtimeControlBook(t, native, 458, 23238, 32235, 60424)
		if ambiguous != "default_formation" && ambiguous != "swimming_owner" {
			if _, err := native.Follow(context.Background(), &actionsv1.ToggleRequest{Enabled: true}); err != nil {
				t.Fatal(err)
			}
		}
		p, err := m.StartPolicy(context.Background(), followFallbackBundle(t))
		if err != nil {
			t.Fatal(err)
		}
		defer p.close()
		for i := 0; i < 2; i++ {
			mountEncounterStep(t, m, p)
		}
		if len(cb.writes) != 0 {
			t.Fatal("owner on foot", cb.writes)
		}
		owner.UnitFlags = movementflags.Mounted
		if ambiguous == "realm_reject" {
			// The remote mount spell, movement geometry and lower-priority combat
			// flags do not determine whether the realm accepts our own cast.
			owner.UnitFlags |= 0x80000
			owner.PositionKnown = false
		} else {
			groundMountAura(native, 3, 23240)
		}
		if ambiguous == "mount" || ambiguous == "dismount" {
			send := m.session.SendPacket
			m.session.SendPacket = func(ctx context.Context, code uint32, b []byte) error {
				if err := send(ctx, code, b); err != nil {
					return err
				}
				if ambiguous == "mount" && code == opcode.CMSGCastSpell || ambiguous == "dismount" && code == opcode.CMSGCancelMountAura {
					return errors.New("mount input delivery unknown")
				}
				return nil
			}
		}
		var receipt *behavior.ActionReceipt
		var out map[string]any
		for i := 0; i < 3 && len(cb.writes) == 0; i++ {
			receipt, out = mountEncounterStep(t, m, p)
		}
		if len(cb.writes) != 1 || cb.writes[0].Opcode != opcode.CMSGCastSpell || binary.LittleEndian.Uint32(cb.writes[0].Payload[1:]) != 23238 {
			obs, _ := native.EncounterObservation(context.Background(), &emptypb.Empty{})
			t.Fatalf("no exact learned swift ground cast: receipt=%v output=%v mount=%v spell=%v", receipt, out, obs.GetNavigation().GetGroundMount(), obs.GetSpells()["23238"])
		}
		if _, err = p.Reload(context.Background(), followFallbackBundle(t)+"\n-- retained mount", p.vm.Status().Revision); err != nil {
			t.Fatal(err)
		}
		mountEncounterStep(t, m, p)
		if len(cb.writes) != 1 {
			t.Fatal("mount replay", cb.writes)
		}
		if ambiguous == "mount" {
			if receipt == nil || receipt.Outcome != behavior.ActionUnknown {
				t.Fatal(receipt)
			}
			continue
		}
		if ambiguous == "realm_reject" {
			failure := binary.LittleEndian.AppendUint32([]byte{cb.writes[0].Payload[0]}, 23238)
			_, err = native.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: append(failure, 47)})
			if err != nil {
				t.Fatal(err)
			}
			mountEncounterStep(t, m, p)
			view, err := native.EncounterObservation(context.Background(), nil)
			fact := view.GetNavigation().GetGroundMount()
			if err != nil || fact.GetLastPhase() != "server_rejected_no_replay" || !fact.GetAttemptedForOwnerState() ||
				!fact.GetTransportWritten() || fact.GetEffectObserved() || len(cb.writes) != 1 {
				t.Fatal("ordinary cast rejection lost or retried", fact, cb.writes, err)
			}
			continue
		}
		runtimeGenericGo(native, cb.writes[0].Payload[0], 23238, false)
		for i := 0; i < 2; i++ {
			mountEncounterStep(t, m, p)
		}
		view, _ := native.EncounterObservation(context.Background(), &emptypb.Empty{})
		if view.GetNavigation().GetGroundMount().GetEffectObserved() {
			t.Fatal("GO alone proved mounted")
		}
		me.RunSpeed = 14
		me.UnitFlags = movementflags.Mounted
		groundMountAura(native, me.Guid, 23238)
		mountEncounterStep(t, m, p)
		view, _ = native.EncounterObservation(context.Background(), &emptypb.Empty{})
		if !view.GetNavigation().GetGroundMount().GetEffectObserved() {
			t.Fatal(view.Navigation.GroundMount)
		}
		owner.UnitFlags = 0
		owner.RunSpeed = 7
		if ambiguous == "swimming_owner" {
			owner.MovementFlags = 0x00200001
			mountEncounterStep(t, m, p)
			if len(cb.writes) != 1 {
				t.Fatal("owner's swimming flag and mounted-bit clear cannot prove aura removal", cb.writes)
			}
		}
		groundMountAura(native, 3, 0)
		for i := 0; i < 3 && len(cb.writes) == 1; i++ {
			receipt, out = mountEncounterStep(t, m, p)
		}
		if len(cb.writes) != 2 || cb.writes[1].Opcode != opcode.CMSGCancelMountAura || len(cb.writes[1].Payload) != 0 {
			t.Fatal("ordinary dismount", receipt, out, cb.writes)
		}
		if receipt == nil || ambiguous == "dismount" && receipt.Outcome != behavior.ActionUnknown || ambiguous != "dismount" && receipt.Outcome != behavior.ActionSettledUnverified {
			t.Fatal("dismount transport", ambiguous, receipt)
		}
		if _, err = p.Reload(context.Background(), followFallbackBundle(t)+"\n-- retained dismount", p.vm.Status().Revision); err != nil {
			t.Fatal(err)
		}
		mountEncounterStep(t, m, p)
		if len(cb.writes) != 2 {
			t.Fatal("dismount replay", cb.writes)
		}
		me.UnitFlags = 0
		me.RunSpeed = 7
		groundMountAura(native, me.Guid, 0)
		for i := 0; i < 2; i++ {
			mountEncounterStep(t, m, p)
		}
		view, _ = native.EncounterObservation(context.Background(), &emptypb.Empty{})
		wantPending := 0
		if ambiguous == "dismount" {
			wantPending = 1
			_, pending := p.vm.Inspect()
			if len(pending) != 1 || pending[0].ActionID != receipt.ActionID || pending[0].Outcome != behavior.ActionUnknown {
				t.Fatal("observed unmount erased the unresolved dismount command", pending)
			}
		}
		if p.vm.Status().Pending != wantPending || view.GetNavigation().GetGroundMount().GetEffectObserved() != (ambiguous != "dismount") || view.GetNavigation().GetGroundMount().LastPhase != "observed_ground_mount_state" {
			t.Fatal(p.vm.Status(), view.GetNavigation().GetGroundMount())
		}
	}
}

func TestFollowMountAfterFearControlReturnsAndOrdinaryWalk(t *testing.T) {
	m, native, cb := friendlyEncounterManager(t)
	native.SetNavigationDataDir(gatherStopNavigation(t))
	me := cb.world.Self
	me.X, me.Y, me.Z = 100, 100, 30
	me.SpeedsKnown, me.RunSpeed, me.WalkSpeed = true, 7, 2.5
	owner := proto.CloneOf(me)
	owner.Guid, owner.X = 3, 111
	cb.world.Owner = owner
	runtimeControlBook(t, native, 458, 23229)
	ctx := context.Background()
	if _, err := native.Follow(ctx, &actionsv1.ToggleRequest{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	p, err := m.StartPolicy(ctx, followFallbackBundle(t))
	if err != nil {
		t.Fatal(err)
	}
	defer p.close()
	world := buddyworld.NewService(me.Guid)
	if _, err := world.OnPacket(ctx, &modv1.WorldPacket{Opcode: opcode.SMSGLoginVerifyWorld, Payload: make([]byte, 20)}); err != nil {
		t.Fatal(err)
	}
	receive := func(op uint32, payload []byte) {
		t.Helper()
		packet := &modv1.WorldPacket{Opcode: op, Payload: append(spellFixturePackedGUID(me.Guid), payload...)}
		if _, err := world.OnPacket(ctx, packet); err != nil {
			t.Fatal(err)
		}
		if _, err := native.OnPacket(ctx, packet); err != nil {
			t.Fatal(err)
		}
	}
	readMotion := func() {
		t.Helper()
		w, err := world.Snapshot(ctx, nil)
		if err != nil || w.GetMalformedPackets() != 0 || w.GetSelf().GetGuid() != me.Guid || w.GetVisitRevision() != cb.world.VisitRevision {
			t.Fatalf("self movement observation: %v %v", w, err)
		}
		raw := w.Self
		me.PositionKnown, me.PositionInferred, me.PositionRevision = raw.PositionKnown, raw.PositionInferred, raw.PositionRevision
		me.X, me.Y, me.Z = raw.X, raw.Y, raw.Z
		me.MovementFlagsKnown, me.MovementFlags = raw.MovementFlagsKnown, raw.MovementFlags
	}
	// Linear SMSG_MONSTER_MOVE from (99,100,30) to (100,100,30), duration 1 ms.
	path, err := hex.DecodeString("000000c6420000c8420000f0414d000000000000000001000000010000000000c8420000c8420000f041")
	if err != nil {
		t.Fatal(err)
	}
	receive(opcode.SMSGClientControlUpdate, []byte{0})
	receive(opcode.SMSGMonsterMove, path)
	readMotion()
	if me.PositionKnown || me.MovementFlagsKnown {
		t.Fatal("server-owned spline already reported a controllable pose", me)
	}
	native.Tick(ctx)
	receive(opcode.SMSGClientControlUpdate, []byte{1})
	native.Tick(ctx)
	if len(cb.writes) != 0 {
		t.Fatal("server-owned movement produced a client input", cb.writes)
	}
	time.Sleep(time.Millisecond)
	readMotion()
	if !me.PositionKnown || !me.PositionInferred || !me.MovementFlagsKnown || me.MovementFlags != 0 || me.X != 100 {
		t.Fatal("completed spline and returned control did not yield an inferred ground pose", me)
	}
	var st *actionsv1.State
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); {
		native.Tick(ctx)
		st, err = native.Status(ctx, &emptypb.Empty{})
		if err != nil || st.GetMoving() && st.GetPosition().GetX() > me.X {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if err != nil || !st.GetMoving() || !st.GetPosition().GetEstimated() || st.Position.X <= me.X ||
		len(cb.writes) == 0 || cb.writes[0].Opcode != opcode.MSGMoveStartForward {
		t.Fatalf("ordinary walk did not advance from the returned endpoint: %v, state=%v, writes=%v", err, st, cb.writes)
	}
	first := len(cb.writes)
	owner.UnitFlags, owner.RunSpeed = movementflags.Mounted, 14
	groundMountAura(native, owner.Guid, 23229)
	for range 4 {
		mountEncounterStep(t, m, p)
	}
	writes := cb.writes[first:]
	if len(writes) != 2 || writes[0].Opcode != opcode.MSGMoveStop || writes[1].Opcode != opcode.CMSGCastSpell ||
		binary.LittleEndian.Uint32(writes[1].Payload[1:]) != 23229 || !me.PositionInferred {
		view, _ := native.EncounterObservation(ctx, &emptypb.Empty{})
		t.Fatalf("default follow mount after walking: writes=%v, mount=%v", writes, view.GetNavigation().GetGroundMount())
	}
}
