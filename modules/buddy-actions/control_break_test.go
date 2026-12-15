package buddyactions

import (
	"context"
	"encoding/binary"
	"fmt"
	"strings"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/types/known/emptypb"
)

type refusedControlSession struct{ *fakeSession }

func (f refusedControlSession) SendPacket(context.Context, *modv1.SendPacketRequest, ...grpc.CallOption) (*emptypb.Empty, error) {
	return nil, modcb.PacketNotDispatchedError("exact core admission refused before transport")
}

// Lua's class-registry control_break is the single break decision. Native
// code reflects the fear facts and equipped item uses, and never lists,
// ranks or readies a break.
func TestControlBreakNativeTickNeverSelectsLearnedRankOrTrinket(t *testing.T) {
	s, f, _ := buffRig(t, 1, humanBreakSpell, 7744, 18499)
	f.world.Self.UnitFlags |= fleeingUnitFlag
	s.clientControlLost = true
	applyTestFear(s, 7399)
	f.world.SelfEquipmentKnown = true
	f.world.SelfEquipment = []*worldv1.EquipmentSlotState{{Slot: 12, SlotKnown: true, MetadataKnown: true, ItemGuid: 0x4000000000012345, Entry: 18854, StackCount: 1}}
	s.Tick(context.Background())
	if len(f.packets) != 0 {
		t.Fatal("native Tick still chooses fear break", f.packets)
	}
	obs := s.controlBreakObservationLocked(f.world)
	if len(obs.FearAuras) != 1 || !obs.FleeingKnown || !obs.Fleeing {
		t.Fatal(obs)
	}
	items := s.equippedUseItemsLocked(f.world)
	if len(items) != 1 || items[0].SpellId != pvpBreakSpell || items[0].ItemGuid != 0x4000000000012345 || items[0].Slot != 12 || !items[0].Available {
		t.Fatal("equipped item use not reflected as a plain fact", items)
	}
}

func TestControlBreakTransmitsSelectedPressDespiteGameplayObservations(t *testing.T) {
	for _, mode := range []string{"body", "session", "aura_revision", "aura_spell", "aura_slot", "unlearned", "not_fleeing", "not_alive", "channel", "partial_channel", "cast_pending", "body_motion", "expired_aura"} {
		t.Run(mode, func(t *testing.T) {
			s, f, advance := buffRig(t, 1, humanBreakSpell)
			applyTestFear(s, 7399)
			f.world.Self.UnitFlags |= fleeingUnitFlag
			r := exactFearRequest(s, humanBreakSpell)
			switch mode {
			case "body":
				r.SelfGuid++
			case "session":
				r.SessionId = "old-body"
			case "aura_revision":
				r.AuraRevision++
			case "aura_spell":
				r.AuraSpellId++
			case "aura_slot":
				r.AuraSlot++
			case "unlearned":
				r.SpellId = 7744
			case "not_fleeing":
				f.world.Self.UnitFlags = 0
			case "not_alive":
				f.world.Self.Alive = false
			case "channel":
				f.world.Self.ChannelSpellId = 15407
			case "partial_channel":
				f.world.Self.ChannelObjectKnown = false
			case "cast_pending":
				s.state.CastPending = true
			case "body_motion":
				s.bodyMoving = true
			case "expired_aura":
				advance(8 * time.Second)
			}
			if mode == "body" || mode == "session" {
				if _, err := s.BreakControl(context.Background(), r); err == nil || len(f.packets) != 0 {
					t.Fatal("foreign caster accepted", mode, err)
				}
				return
			}
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
		})
	}
}

func TestControlBreakNoWriteAndUnknownRetainSeparatePressCustody(t *testing.T) {
	s, f, _ := buffRig(t, 1, humanBreakSpell)
	applyTestFear(s, 7399)
	r := exactFearRequest(s, humanBreakSpell)
	s.session = refusedControlSession{f}
	if _, err := s.BreakControl(context.Background(), r); !modcb.PacketWasNotDispatched(err) || len(f.packets) != 0 {
		t.Fatal("known no-write was misreported", err)
	}
	s.session = f
	f.failSend = true
	ctx := metadata.NewIncomingContext(context.Background(), metadata.Pairs("agentwow-policy-spell", strings.Repeat("a", 64)))
	first, err := s.BreakControl(ctx, r)
	if err != nil || len(f.packets) != 1 || first.GetLastSpellOperation().GetPhase() != "transport_unconfirmed_no_retry" {
		t.Fatal(first, err)
	}
	original := s.castPresses[len(s.castPresses)-1]
	if again, err := s.BreakControl(ctx, r); err != nil || len(f.packets) != 1 || again.GetLastSpellOperation().GetOperationRevision() != original.view.OperationRevision {
		t.Fatal("same uncertain operation replayed", again, err)
	}
	s.buffAuras = nil
	f.failSend = false
	assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
	if original.view.Phase != "transport_unconfirmed_no_retry" || original.view.EffectObserved || original.view.ServerFailureKnown {
		t.Fatal("lost aura cache or new press erased old UNKNOWN", original.view.String())
	}
}

func TestControlBreakUsesCallerItemAndSlotWithoutNativeEquipmentVeto(t *testing.T) {
	for _, slot := range []uint32{12, 13, 14} {
		t.Run(fmt.Sprint(slot), func(t *testing.T) {
			s, f, r, _ := rejectedControlFixture(t, true)
			r.ItemSlot = slot
			r.ItemGuid++
			assertTypedPressAndServerRejection(t, s, f, r.SpellId, func() (*actionsv1.State, error) { return s.BreakControl(context.Background(), r) })
			p := f.packets[0]
			if p.Opcode != opcode.CMSGUseItem || len(p.Payload) != 24 || p.Payload[0] != 255 || p.Payload[1] != byte(slot) || binary.LittleEndian.Uint64(p.Payload[7:]) != r.ItemGuid {
				t.Fatal("actuator substituted item/slot", p)
			}
		})
	}
}

func TestControlBreakKeepsInteractionAndServerControlWhileCastingInstantSelf(t *testing.T) {
	s, f, _ := buffRig(t, 1, humanBreakSpell)
	lease, err := s.AcquireInteraction(context.Background(), &actionsv1.InteractionRequest{Owner: "training", LeaseMs: 30000})
	if err != nil {
		t.Fatal(err)
	}
	f.world.Self.UnitFlags |= fleeingUnitFlag
	applyTestFear(s, 7399)
	s.clientControlPacketLocked(append(packedGUID(s.selfGUID), 0))
	s.state.MotionUnconfirmed = true
	if !exactFearBreak(s, f.world, humanBreakSpell) || len(f.packets) != 1 {
		t.Fatal("instant legal break blocked by unrelated lease/server movement", f.packets)
	}
	if s.state.InteractionOwner != "training" || s.interactionToken != lease.Token || !s.clientControlLost || !s.state.MotionUnconfirmed {
		t.Fatal("self break changed physical custody or old intent", s.stateLocked())
	}
}
func TestControlBreakReflectsExactItemCooldownWithoutReservingItOnPress(t *testing.T) {
	for _, row := range []struct {
		item   uint32
		millis uint32
	}{{18854, 300000}, {28234, 120000}} {
		t.Run(fmt.Sprint(row.item), func(t *testing.T) {
			s, f, _ := buffRig(t, 1, humanBreakSpell, 7744)
			applyTestFear(s, 7399)
			f.world.Self.UnitFlags |= fleeingUnitFlag
			f.world.SelfEquipmentKnown = true
			f.world.SelfEquipment = []*worldv1.EquipmentSlotState{{Slot: 12, SlotKnown: true, MetadataKnown: true, ItemGuid: 0x4000000000012345, Entry: row.item, StackCount: 1}}
			out := s.equippedUseItemsLocked(f.world)
			found := false
			for _, o := range out {
				if o.ItemGuid != 0 {
					found = true
					if o.CooldownMs != row.millis || o.CategoryCooldownMs != row.millis {
						t.Fatal("generic two-minute item guess survived", o)
					}
				}
			}
			if !found {
				t.Fatal(out)
			}
			r := exactFearRequest(s, pvpBreakSpell)
			r.ItemGuid = f.world.SelfEquipment[0].ItemGuid
			r.ItemSlot = 12
			if _, err := s.BreakControl(context.Background(), r); err != nil {
				t.Fatal(err)
			}
			if len(s.categoryReady) != 0 || len(f.packets) != 1 {
				t.Fatal("press invented native cooldown reservation", s.categoryReady, f.packets)
			}
		})
	}
}
