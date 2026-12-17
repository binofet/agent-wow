package buddyactions

import (
	"context"
	"encoding/binary"
	"errors"
	"math"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/behaviors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/emptypb"
)

type fakeSession struct {
	movementHealth                    *modcb.MovementHealth
	mu                                sync.Mutex
	world                             *worldv1.SnapshotResponse
	party                             *partyv1.StateResponse
	packets                           []*modv1.SendPacketRequest
	plainAreaTrigger                  bool
	clock                             uint32
	onClock                           func()
	lookupCreatures                   map[uint64]*worldv1.CreatureState
	lookups                           []uint64
	failSend, failClock, failSnapshot bool
	failSendOpcode                    uint32
	ownMovementAttempt                string
	ownMovementReport                 *modv1.WorldPacket
	portalCoreScope                   *modv1.TransportScope
	onOwnMovementReport               func(*modv1.WorldPacket)
	failMovementObservation           bool
	movementObservations              []*worldv1.ClientMovementRequest
	// refuseSend returns a typed pre-write refusal before the packet is recorded.
	refuseSend func(*modv1.SendPacketRequest) error
}

func (f *fakeSession) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, _ ...grpc.CallOption) (*emptypb.Empty, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.validateSyntheticPortalScope(r); err != nil {
		return nil, err
	}
	if f.refuseSend != nil {
		if err := f.refuseSend(r); err != nil {
			return nil, err
		}
	}
	f.packets = append(f.packets, proto.Clone(r).(*modv1.SendPacketRequest))
	if f.failSend && (f.failSendOpcode == 0 || r.Opcode == f.failSendOpcode) {
		return nil, errors.New("ambiguous transport failure")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	md, _ := metadata.FromOutgoingContext(ctx)
	f.ownMovementAttempt = modcb.IncomingMovementAttempt(metadata.NewIncomingContext(ctx, md))
	f.retainSyntheticOwnMovementReport(r)
	return &emptypb.Empty{}, nil
}
func (f *fakeSession) GetClock(ctx context.Context, _ *emptypb.Empty, _ ...grpc.CallOption) (*modv1.ClockResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.failClock {
		return nil, errors.New("clock unavailable")
	}
	f.clock += 200
	if f.onClock != nil {
		f.onClock()
	}
	return &modv1.ClockResponse{ClientTimeMs: f.clock}, ctx.Err()
}
func (f *fakeSession) InvokeModule(ctx context.Context, r *modv1.InvokeModuleRequest, _ ...grpc.CallOption) (*modv1.InvokeModuleResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Module == "session" && r.Method == modcb.MovementHealthMethod {
		if f.movementHealth == nil {
			return nil, errors.New("movement health unavailable")
		}
		value, err := modcb.EncodeMovementHealth(*f.movementHealth)
		return &modv1.InvokeModuleResponse{Result: value}, err
	}
	if r.Module == "session" && (r.Method == modcb.OwnMovementReportMethod || r.Method == modcb.BodyInputReportMethod || r.Method == modcb.SelfBodyInputReportMethod || r.Method == modcb.SettledBodyInputReportMethod) {
		return f.readSyntheticOwnMovementReport(ctx, r)
	}
	if r.Module == "buddy-world" && r.Method == "observe_client_movement" && r.Request.MessageIs(&worldv1.ClientMovementRequest{}) {
		request := &worldv1.ClientMovementRequest{}
		if err := r.Request.UnmarshalTo(request); err != nil {
			return nil, err
		}
		f.movementObservations = append(f.movementObservations, request)
		if f.failMovementObservation {
			return nil, errors.New("observation unavailable")
		}
		result, _ := anypb.New(&emptypb.Empty{})
		return &modv1.InvokeModuleResponse{Result: result}, nil
	}
	if f.failSnapshot {
		return nil, errors.New("snapshot unavailable")
	}
	if r.Module == "buddy-party" && r.Method == "state" && r.Request.MessageIs(&emptypb.Empty{}) {
		if f.party == nil {
			return nil, errors.New("party unavailable")
		}
		value, _ := anypb.New(f.party)
		return &modv1.InvokeModuleResponse{Result: value}, ctx.Err()
	}
	if r.Module != "buddy-world" || r.Method != "snapshot" || !r.Request.MessageIs(&worldv1.SnapshotRequest{}) {
		return nil, errors.New("wrong module invocation")
	}
	query := &worldv1.SnapshotRequest{}
	if err := r.Request.UnmarshalTo(query); err != nil {
		return nil, err
	}
	world := proto.Clone(f.world).(*worldv1.SnapshotResponse)
	if query.CreatureGuid != 0 {
		f.lookups = append(f.lookups, query.CreatureGuid)
		if f.lookupCreatures != nil {
			world.RequestedCreature = nil
			if c := f.lookupCreatures[query.CreatureGuid]; c != nil {
				world.RequestedCreature = proto.Clone(c).(*worldv1.CreatureState)
			}
		}
	}
	value, _ := anypb.New(world)
	return &modv1.InvokeModuleResponse{Result: value}, ctx.Err()
}
func rig(t *testing.T) (*Service, *fakeSession, func(time.Duration)) {
	t.Helper()
	player := func(guid uint64, x float32) *worldv1.PlayerState {
		return &worldv1.PlayerState{Guid: guid, ShapeshiftFormKnown: true, AuraStateKnown: true, ClassKnown: true, ClassId: 5, Present: true, MapKnown: true, PositionKnown: true, X: x, PositionRevision: 1, MovementFlagsKnown: true, HealthKnown: true, Health: 50, MaxHealth: 100, PowerKnown: true, Power: 128, MaxPower: 128, PowerType: 0, UnitFlagsKnown: true, AliveKnown: true, Alive: true, SpeedsKnown: true, WalkSpeed: 2.5, RunSpeed: 7}
	}
	f := &fakeSession{world: &worldv1.SnapshotResponse{Self: player(1, 0), Owner: player(3, 10)}}
	f.world.Self.Health = 100
	// A complete own-player CREATE establishes omitted channel words as zero.
	f.world.Self.ChannelSpellKnown, f.world.Self.ChannelObjectKnown = true, true
	f.party = &partyv1.StateResponse{SessionId: "actions-test-body", Group: &partyv1.Group{Known: true, InGroup: true, Members: []*partyv1.Member{
		{Guid: 1, Self: true, Online: true, Name: "Arlen"}, {Guid: 3, Online: true, Name: "Joel"},
	}}}
	s := NewService(f, 1)
	s.planPath = func(_ context.Context, _ string, from, to position) ([]position, error) {
		return []position{from, to}, nil
	}
	// Tests inject a complete fake verified route, never the production planner.
	// Retain existing per-case regional planner overrides as mock inputs.
	s.planMapPath = func(ctx context.Context, root string, _ uint32, from, to position) ([]position, error) {
		return s.planPath(ctx, root, from, to)
	}
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	return s, f, func(d time.Duration) { now = now.Add(d) }
}
func learn(s *Service) {
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGInitialSpells, Payload: []byte{0, 1, 0, 2, 8, 0, 0, 0, 0, 0, 0}})
}
func state(t *testing.T, s *Service) *actionsv1.State {
	t.Helper()
	result, err := s.Status(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	return result
}
func toggle(t *testing.T, s *Service, enabled bool) {
	t.Helper()
	if _, err := s.Follow(context.Background(), &actionsv1.ToggleRequest{Enabled: enabled}); err != nil {
		t.Fatal(err)
	}
}

func TestDisabledControllerDoesNotPollOrWrite(t *testing.T) {
	s, f, _ := rig(t)
	s.Tick(context.Background())
	if len(f.packets) != 0 {
		t.Fatal("disabled writes")
	}
	if got := state(t, s); got.Following || got.KnownLesserHeal {
		t.Fatalf("initial %+v", got)
	}
}

func TestFollowUsesSharedClockNormalRunStepsAndStopsNearOwner(t *testing.T) {
	s, f, advance := rig(t)
	toggle(t, s, true)
	s.Tick(context.Background())
	advance(200 * time.Millisecond)
	s.Tick(context.Background())
	if len(f.packets) != 2 || f.packets[0].Opcode != opcode.MSGMoveStartForward || f.packets[1].Opcode != opcode.MSGMoveHeartbeat {
		t.Fatalf("packets %+v", f.packets)
	}
	_, n, _ := readGUID(f.packets[1].Payload)
	p := f.packets[1].Payload[n:]
	if clock := binary.LittleEndian.Uint32(p[6:]); clock != 400 {
		t.Fatalf("clock %d", clock)
	}
	x := math.Float32frombits(binary.LittleEndian.Uint32(p[10:]))
	if math.Abs(float64(x-1.4)) > 0.001 {
		t.Fatalf("runstep %f", x)
	}
	f.world.Owner.X = 4
	advance(200 * time.Millisecond)
	s.Tick(context.Background())
	if got := state(t, s); got.Moving || !got.Following || got.Reason != "within_follow_distance" {
		t.Fatalf("near owner %+v", got)
	}
	if f.packets[2].Opcode != opcode.MSGMoveStop {
		t.Fatal("missing stop")
	}
}

func TestFollowRefusesUnknownStaleUnsafeRangeMapAndSpeed(t *testing.T) {
	for _, change := range []func(*worldv1.SnapshotResponse){
		func(w *worldv1.SnapshotResponse) { w.Owner.Present = false }, func(w *worldv1.SnapshotResponse) { w.Owner.MapId = 1 },
		func(w *worldv1.SnapshotResponse) { w.Owner.MovementFlags = 1; w.Owner.PositionAgeMs = 3000 },
		func(w *worldv1.SnapshotResponse) { w.Self.MovementFlags = 0x200000 }, func(w *worldv1.SnapshotResponse) { w.Owner.Alive = false },
		func(w *worldv1.SnapshotResponse) { w.Owner.X = 40 }, func(w *worldv1.SnapshotResponse) { w.Owner.Z = 3 },
		func(w *worldv1.SnapshotResponse) { w.Self.RunSpeed = 14.1 }, func(w *worldv1.SnapshotResponse) { w.Self.SpeedsKnown = false },
		func(w *worldv1.SnapshotResponse) { w.Self.MapKnown = false }, func(w *worldv1.SnapshotResponse) { w.Owner.Guid = 4 },
		func(w *worldv1.SnapshotResponse) { w.Self.UnitFlags = 0x40000 },
	} {
		s, f, _ := rig(t)
		change(f.world)
		toggle(t, s, true)
		s.Tick(context.Background())
		if state(t, s).Moving || len(f.packets) != 0 {
			t.Fatalf("unsafe state allowed: %+v", state(t, s))
		}
	}
}

func TestStationaryOldPositionIsKnownButLateControllerStops(t *testing.T) {
	s, f, advance := rig(t)
	f.world.Owner.PositionAgeMs = 60000
	toggle(t, s, true)
	s.Tick(context.Background())
	if !state(t, s).Moving {
		t.Fatal("stationary known target rejected")
	}
	advance(time.Second)
	s.Tick(context.Background())
	if got := state(t, s); !got.Following || got.Moving || got.Reason != "follow_tick_late" {
		t.Fatalf("late %+v", got)
	}
}

func TestFollowStopCorrectionAndLease(t *testing.T) {
	for _, mode := range []string{"explicit", "correction", "healer_correction", "lease", "lost"} {
		t.Run(mode, func(t *testing.T) {
			s, f, advance := rig(t)
			s.sessionID = f.party.SessionId
			newFollowPolicySession(t, s, f)
			s.UseHostFollowPolicy()
			if mode == "healer_correction" {
				f.world.Owner.Health = 100
				learn(s)
			}
			toggle(t, s, true)
			s.Tick(context.Background())
			if !s.state.Moving || len(f.packets) != 1 || f.packets[0].Opcode != opcode.MSGMoveStartForward {
				t.Fatalf("expected a written START before %s: %v, packets=%v", mode, s.stateLocked(), f.packets)
			}
			switch mode {
			case "explicit":
				toggle(t, s, false)
			case "correction", "healer_correction":
				f.world.Self.PositionRevision++
				advance(200 * time.Millisecond)
				s.Tick(context.Background())
			case "lease":
				advance(4 * time.Hour)
				s.Tick(context.Background())
			case "lost":
				f.failSnapshot = true
				advance(200 * time.Millisecond)
				s.Tick(context.Background())
			}
			stillFollowing := mode == "correction" || mode == "healer_correction" || mode == "lost"
			if got := state(t, s); got.Moving || got.Following != stillFollowing {
				t.Fatalf("failed to stop %+v", got)
			}
			if mode == "lost" && !s.state.MotionUnconfirmed {
				t.Fatal("observer-loss STOP incorrectly treated as fresh confirmation")
			}
			if len(f.packets) != 2 || f.packets[1].Opcode != opcode.MSGMoveStop {
				t.Fatalf("stop packets %+v", f.packets)
			}
		})
	}
}

func TestHealGameplayObservationsCannotVetoSelectedPress(t *testing.T) {
	for _, change := range []func(*Service, *fakeSession){
		func(s *Service, f *fakeSession) { s.setKnownSpell(2050, false) },
		func(s *Service, f *fakeSession) { f.world.Owner.Health = 100 },
		func(s *Service, f *fakeSession) { f.world.Owner.HealthKnown = false },
		func(s *Service, f *fakeSession) { f.world.Self.Power = 20 },
		func(s *Service, f *fakeSession) { f.world.Self.PowerType = 1 },
		func(s *Service, f *fakeSession) { f.world.Owner.X = 41 },
	} {
		s, f, _ := rig(t)
		learn(s)
		change(s, f)
		result, err := testExactHeal(s, 2050, ownerGUID)
		if err != nil || !result.LastSpellOperation.TransportWritten || countPackets(f, opcode.CMSGCastSpell) != 1 {
			t.Fatal("observation vetoed heal press", result, err, f.packets)
		}
	}
}

func TestHealPressDoesNotStopMovementOrSuppressLaterPresses(t *testing.T) {
	s, f, _ := rig(t)
	learn(s)
	s.state.Moving = true
	s.state.Following = true
	for i := 0; i < 2; i++ {
		result, err := testExactHeal(s, 2050, ownerGUID)
		if err != nil || !result.Moving || !result.Following || result.ServerCastGo != 0 || countPackets(f, opcode.CMSGCastSpell) != i+1 || countPackets(f, opcode.MSGMoveStop) != 0 {
			t.Fatal("heal seized movement or suppressed new press", result, err, f.packets)
		}
	}
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: []byte{2, 2, 8, 0, 0, 49}})
	if s.castPresses[0].view.ServerFailureKnown || !s.castPresses[1].view.ServerFailureKnown || s.castPresses[1].view.ServerFailure != 49 {
		t.Fatal("wrong press rejected", s.stateLocked())
	}
	if _, err := testExactHeal(s, 2050, ownerGUID); err != nil || countPackets(f, opcode.CMSGCastSpell) != 3 {
		t.Fatal("rejection blocked a new button", err, f.packets)
	}
}

func TestHealTimeoutAndTransportErrorAreNotSuccessOrRetried(t *testing.T) {
	s, f, advance := rig(t)
	learn(s)
	_, _ = testExactHeal(s, 2050, ownerGUID)
	advance(6 * time.Second)
	s.Tick(context.Background())
	if got := state(t, s); got.CastPending || got.ServerCastGo != 0 {
		t.Fatalf("timeout %+v", got)
	}
	if len(f.packets) != 1 {
		t.Fatal("timeout retried")
	}
	s, f, _ = rig(t)
	learn(s)
	f.failSend = true
	result, _ := testExactHeal(s, 2050, ownerGUID)
	if !result.GetLastSpellOperation().GetTransportOutcomeUnknown() || result.TransportWrites != 0 || result.HealAttempts != 1 {
		t.Fatalf("transport failure %+v", result)
	}
	s.Tick(context.Background())
	if len(f.packets) != 1 {
		t.Fatal("transport failure retried")
	}
}

func TestHealPressDoesNotDependOnMovementClockOrStop(t *testing.T) {
	s, f, _ := rig(t)
	learn(s)
	s.state.Moving = true
	s.state.Following = true
	f.failClock = true
	result, err := testExactHeal(s, 2050, ownerGUID)
	if err != nil || !result.LastSpellOperation.TransportWritten || !result.Moving || !result.Following || countPackets(f, opcode.CMSGCastSpell) != 1 || countPackets(f, opcode.MSGMoveStop) != 0 {
		t.Fatal("movement clock vetoed heal press", result, err, f.packets)
	}
}

func TestHealUnknownWriteKeepsMotionIntentAndAllowsDistinctPress(t *testing.T) {
	s, f, _ := rig(t)
	learn(s)
	s.state.Moving = true
	s.state.Following = true
	s.state.MotionUnconfirmed = true
	f.failSend = true
	first, err := testExactHeal(s, 2050, ownerGUID)
	if err != nil || !first.LastSpellOperation.TransportOutcomeUnknown || !first.MotionUnconfirmed || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal(first, err, f.packets)
	}
	f.failSend = false
	second, err := testExactHeal(s, 2050, ownerGUID)
	if err != nil || !second.LastSpellOperation.TransportWritten || !second.MotionUnconfirmed || !second.Following || !second.Moving || countPackets(f, opcode.CMSGCastSpell) != 2 || countPackets(f, opcode.MSGMoveStop) != 0 {
		t.Fatal("prior UNKNOWN/motion blocked press", second, err, f.packets)
	}
	if !s.castPresses[0].view.TransportOutcomeUnknown || s.castPresses[0].view.ServerCastGo {
		t.Fatal("old UNKNOWN was rewritten", &s.castPresses[0].view)
	}
}

func TestMalformedAndForeignCastPacketsCannotClaimSuccess(t *testing.T) {
	s, _, _ := rig(t)
	learn(s)
	_, _ = testExactHeal(s, 2050, ownerGUID)
	for _, op := range []uint32{opcode.SMSGCastFailed, opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGSpellFailure} {
		_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: []byte{0xff}})
	}
	if got := state(t, s); got.ServerCastGo != 0 || got.MalformedPackets != 4 || !got.CastPending {
		t.Fatalf("malformed %+v", got)
	}
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: []byte{99, 2, 8, 0, 0, 49}})
	if !state(t, s).CastPending {
		t.Fatal("unmatched count consumed cast")
	}
}

func TestBeforeLogoutStopsAndRejectsNewControls(t *testing.T) {
	s, f, _ := rig(t)
	// Exercise logout custody after healthy movement, separately from the
	// unchanged production-default follow watchdog tests.
	runtime, err := behavior.NewWithOptions(behavior.SessionOptions{ExecutionLimit: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = runtime.Reload(withClassModules(behaviors.FollowFormationSource), ""); err != nil {
		t.Fatal(err)
	}
	s.formation.runtime = runtime
	toggle(t, s, true)
	s.Tick(context.Background())
	if !s.state.Moving || len(f.packets) != 1 || f.packets[0].Opcode != opcode.MSGMoveStartForward {
		t.Fatal("healthy follow did not establish movement before logout", s.stateLocked(), f.packets)
	}
	_, err = s.BeforeLogout(context.Background(), &emptypb.Empty{})
	if err != nil {
		t.Fatal(err)
	}
	if got := state(t, s); got.Following || got.Moving {
		t.Fatalf("logout %+v", got)
	}
	if _, err := s.Follow(context.Background(), &actionsv1.ToggleRequest{Enabled: true}); err == nil {
		t.Fatal("follow enabled during logout")
	}
	s.Tick(context.Background())
	if len(f.packets) != 2 || f.packets[1].Opcode != opcode.MSGMoveStop {
		t.Fatalf("logout must stop once without subsequent writes: %v", f.packets)
	}
}

func TestConcurrentStatusControlsAndPackets(t *testing.T) {
	s, _, _ := rig(t)
	s.now = time.Now
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for n := 0; n < 20; n++ {
				_, _ = s.Status(context.Background(), &emptypb.Empty{})
				_, _ = s.Follow(context.Background(), &actionsv1.ToggleRequest{})
				_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGCastFailed, Payload: []byte{0}})
			}
		}()
	}
	wg.Wait()
}

func serverSpellPacket(goEvent bool, count byte) []byte {
	data := append(packedGUID(1), packedGUID(1)...)
	data = append(data, count)
	header := make([]byte, 12)
	binary.LittleEndian.PutUint32(header, lesserHeal)
	data = append(data, header...)
	if goEvent {
		data = append(data, 1)
		target := make([]byte, 8)
		binary.LittleEndian.PutUint64(target, ownerGUID)
		data = append(data, target...)
		data = append(data, 0)
	}
	data = append(data, 2, 0, 0, 0)
	return append(data, packedGUID(ownerGUID)...)
}

func TestServerSpellEventsRequireCompleteExpectedTargetBody(t *testing.T) {
	s, _, _ := rig(t)
	learn(s)
	_, _ = testExactHeal(s, 2050, ownerGUID)
	for _, op := range []uint32{opcode.SMSGSpellStart, opcode.SMSGSpellGo} {
		wire := serverSpellPacket(op == opcode.SMSGSpellGo, 1)
		for length := 0; length < len(wire); length++ {
			_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: wire[:length]})
			if got := state(t, s); !got.CastPending || got.ServerCastGo != 0 || got.ServerCastStarts != 0 {
				t.Fatalf("accepted truncated op%x length%d %+v", op, length, got)
			}
		}
	}
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellStart, Payload: serverSpellPacket(false, 1)})
	if got := state(t, s); !got.CastPending || got.ServerCastStarts != 1 {
		t.Fatalf("start %+v", got)
	}
	wrong := serverSpellPacket(true, 1)
	wrong[len(wrong)-1] = 4
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: wrong})
	if !state(t, s).CastPending {
		t.Fatal("wrong target consumed pending cast")
	}
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: serverSpellPacket(true, 1)})
	if got := state(t, s); got.ServerCastGo != 1 || !got.GetLastSpellOperation().GetServerCastGo() || got.GetLastSpellOperation().GetEffectObserved() {
		t.Fatalf("go %+v", got)
	}
}

func TestGeneratedGRPCControlsAndState(t *testing.T) {
	s, _, _ := rig(t)
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	actionsv1.RegisterBuddyActionsServer(server, s)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	defer listener.Close()
	connection, err := grpc.NewClient("passthrough:///actions-test", grpc.WithTransportCredentials(insecure.NewCredentials()), grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	client := actionsv1.NewBuddyActionsClient(connection)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := client.Follow(ctx, &actionsv1.ToggleRequest{Enabled: true})
	if err != nil || !response.Following || response.Moving || response.FollowLeaseRemainingMs != 14400000 {
		t.Fatalf("follow %+v err%v", response, err)
	}
	if err := connection.Invoke(ctx, "/warcraftbuddy.actions.v1.BuddyActions/Healing", &actionsv1.ToggleRequest{Enabled: true}, &actionsv1.State{}); status.Code(err) != codes.Unimplemented {
		t.Fatalf("retired healing toggle still routes: %v", err)
	}
	if _, err := client.BeforeLogout(ctx, &emptypb.Empty{}); err != nil {
		t.Fatal(err)
	}
	response, err = client.Status(ctx, &emptypb.Empty{})
	if err != nil || response.Following {
		t.Fatalf("closed %+v err%v", response, err)
	}
}

func TestCastPowerTailAndUnsupportedFlagsAreValidated(t *testing.T) {
	for _, goEvent := range []bool{false, true} {
		wire := serverSpellPacket(goEvent, 1)
		_, _, _, offset, err := castEvent(wire)
		if err != nil {
			t.Fatal(err)
		}
		binary.LittleEndian.PutUint32(wire[offset:], 0x800)
		if validCastBody(wire, offset, goEvent) {
			t.Fatal("accepted missing remaining-power field")
		}
		wire = append(wire, 100, 0, 0, 0)
		if !validCastBody(wire, offset, goEvent) {
			t.Fatal("rejected complete paid heal")
		}
		for n := 1; n < 4; n++ {
			if validCastBody(wire[:len(wire)-n], offset, goEvent) {
				t.Fatal("accepted truncated power")
			}
		}
		binary.LittleEndian.PutUint32(wire[offset:], 0x20)
		if validCastBody(wire, offset, goEvent) {
			t.Fatal("accepted unsupported projectile body")
		}
	}
}

func TestHealPressDoesNotRequirePositionReconciliation(t *testing.T) {
	s, f, _ := rig(t)
	learn(s)
	s.state.MotionUnconfirmed = true
	f.world.Self.PositionKnown = false
	first, err := testExactHeal(s, 2050, ownerGUID)
	if err != nil || !first.LastSpellOperation.TransportWritten || !first.MotionUnconfirmed {
		t.Fatal("unknown position vetoed press or falsely reconciled motion", first, err)
	}
	f.world.Self.PositionRevision++
	f.world.Self.PositionKnown = true
	f.world.Self.MovementFlags = 0
	if _, err = testExactHeal(s, 2050, ownerGUID); err != nil || countPackets(f, opcode.CMSGCastSpell) != 2 {
		t.Fatal("position update suppressed distinct press", err, f.packets)
	}
}
