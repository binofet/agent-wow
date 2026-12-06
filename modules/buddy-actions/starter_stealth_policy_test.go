package buddyactions

import (
	"context"
	"encoding/binary"
	"strings"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/behaviors"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

func starterStealthRig(t *testing.T) (*Service, *fakeSession, *worldv1.CreatureState, string, func(time.Duration)) {
	t.Helper()
	s, f, advance := practiceRig(t, 4)
	target := f.world.NearbyCreatures[0]
	target.X, target.DynamicFlagsKnown = -8925, true
	learnSpells(s, autoAttack, sinisterStrike, 1784, 1785)
	source := strings.Replace(behaviors.StarterSpellSource, "melee_yards=3.5", "melee_yards=12", 1)
	if source == behaviors.StarterSpellSource {
		t.Fatal("missing accepted approach tuning")
	}
	accepted, err := reloadStarterSemanticBehavior(t, s, context.Background(), &actionsv1.BehaviorReloadRequest{
		SessionId: s.sessionID, SelfGuid: s.selfGUID, Source: source})
	if err != nil || accepted.Revision == "" {
		t.Fatal(accepted, err)
	}
	return s, f, target, source, advance
}

func TestStarterStealthFactsAdvertiseOnlyItsNativeTaskScope(t *testing.T) {
	s, f, target, _ := starterWeaponNativeRig(t, "fargodeep")
	f.world.Self.UnitFlags &^= 0x80000
	target.X = f.world.Self.X + 8
	learnSpells(s, autoAttack, sinisterStrike, 1785)
	point, _, _ := creaturePosition(target)
	input, _, valid := s.starterSelectionFactsLocked(f.world, target, point, starterWeaponSelection)
	if !valid {
		t.Fatal("missing current shared selector facts")
	}
	row := input["observation"].(map[string]any)["spells"].(map[string]any)["1785"].(map[string]any)
	if row["known"] != true || row["capability"] != "stealth" || row["ready"] != false {
		t.Fatal("shared caller advertised an unavailable native self-cast", row)
	}
	assertStarterLuaChoice(t, starterLuaRuntime(t, behaviors.StarterSpellSource), input, "melee", 0)
	if countPackets(f, opcode.CMSGCastSpell) != 0 {
		t.Fatal("scope reflection dispatched a spell", f.packets)
	}
}

func TestStarterStealthExactRejectionSettlesOnlyPreGONoEffectCustody(t *testing.T) {
	for _, mode := range []string{"rejected", "GO already known", "aura already observed"} {
		t.Run(mode, func(t *testing.T) {
			s, f, target, _, advance := starterStealthRig(t)
			s.session = starterWeaponAmbiguousSession{f}
			s.Tick(context.Background())
			op := s.starterSpells.uncertainStrike
			if op == nil || op != s.supportOp || op.view.TransportWritten {
				t.Fatal("fixture did not enter ambiguous Stealth", s.stateLocked())
			}
			if mode == "GO already known" {
				emitPolymorph(s, opcode.SMSGSpellGo, starterWeaponObservedGo(s, s.selfGUID, s.castCount))
			} else if mode == "aura already observed" {
				emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, s.selfGUID, 2, 1785, 0))
			}
			failure := binary.LittleEndian.AppendUint32([]byte{op.count}, op.view.SpellId)
			failure = append(failure, 12)
			emitPolymorph(s, opcode.SMSGCastFailed, failure)
			if mode == "rejected" {
				if s.starterSpells.uncertainStrike != nil || s.state.CastPending || op.view.Phase != "server_rejected_no_replay" || op.view.ServerCastGo || op.view.EffectObserved {
					t.Fatal("exact pre-GO refusal left false uncertainty or lost the terminal receipt", &op.view, s.stateLocked())
				}
				advance(2 * time.Second)
				target.X = -8930
				s.refreshPositionLocked(f.world)
				point, _, _ := creaturePosition(target)
				selected := s.starterWeaponDecisionLocked(context.Background(), f.world, target, point)
				if !selected.valid || selected.kind != "cast" || selected.spell.ID != sinisterStrike {
					t.Fatal("known refusal permanently blocked ordinary offense", selected, s.starterSpells.failure())
				}
			} else if s.starterSpells.uncertainStrike != nil || !op.view.ServerFailureKnown || op.view.ServerFailure != 12 || op.view.EffectObserved || op.view.ServerCastGo != (mode == "GO already known") {
				t.Fatal("exact rejection erased GO or fabricated an effect", op.view.String())
			}
			if countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("native rejection reconciliation replayed Stealth", f.packets)
			}
		})
	}
}

func TestStarterStealthLostReplyReconcilesOnlyAnExactCurrentNativeGO(t *testing.T) {
	for _, mode := range []string{"confirm", "aura first", "newer Heal", "newer Heal aura first", "no GO", "wrong count", "wrong spell", "wrong target", "wrong caster", "replaced body", "replaced visit"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _, source, advance := starterStealthRig(t)
			s.session = starterWeaponAmbiguousSession{f}
			s.Tick(context.Background())
			op := s.starterSpells.uncertainStrike
			if op == nil || op != s.supportOp || op.view.TransportWritten || op.view.ServerCastGo || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("fixture did not retain entered lost-reply custody", s.stateLocked())
			}
			count, target := s.castCount, s.selfGUID
			switch mode {
			case "wrong count":
				count++
			case "wrong target":
				target++
			case "replaced body":
				s.sessionID += "-replacement"
			case "replaced visit":
				emitPolymorph(s, opcode.SMSGNewWorld, make([]byte, 20))
			}
			goFrame := starterWeaponObservedGo(s, target, count)
			if mode == "wrong spell" {
				binary.LittleEndian.PutUint32(goFrame[2*len(packedGUID(s.selfGUID))+1:], 1784)
			}
			if mode == "wrong caster" {
				copy(goFrame, packedGUID(s.selfGUID+1))
			}
			var newer *supportAttempt
			var newerView *actionsv1.SpellOperation
			if strings.HasPrefix(mode, "newer Heal") {
				advance(6 * time.Second)
				s.Tick(context.Background())
				heal, _ := s.spellData.Lookup(lesserHeal)
				s.castCount++
				s.castUntil = s.now().Add(5 * time.Second)
				s.pendingSpell, s.pendingTarget, s.state.CastPending = heal.ID, s.selfGUID, true
				newer = s.reserveHealReceiptLocked("", heal, s.selfGUID)
				newerView = proto.Clone(&newer.view).(*actionsv1.SpellOperation)
			}
			positive := mode == "confirm" || mode == "aura first" || newer != nil
			if positive {
				_, err := reloadStarterSemanticBehavior(t, s, context.Background(), &actionsv1.BehaviorReloadRequest{
					SessionId: s.sessionID, SelfGuid: s.selfGUID, ExpectedRevision: s.behavior.Status().Revision,
					Source: strings.Replace(source, "enabled=true,rank_order=", "enabled=false,rank_order=", 1)})
				if err != nil || s.starterSpells.uncertainStrike != op {
					t.Fatal("source edit changed an entered operation's custody", err)
				}
			}
			auraFirst := strings.Contains(mode, "aura first")
			if auraFirst {
				emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, s.selfGUID, 2, 1785, 0))
				if s.starterSpells.uncertainStrike != op || op.view.ServerCastGo {
					t.Fatal("aura alone settled an entered operation", &op.view)
				}
			}
			if mode != "no GO" {
				// A wrong complete target is rejected by the existing packet parser;
				// its error must not become a positive cast receipt.
				_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: opcode.SMSGSpellGo, Payload: goFrame})
			}
			if !auraFirst || newer != nil {
				// An expired operation's late GO opens a new observation
				// window; an aura cached before that GO is not its effect.
				emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, s.selfGUID, 2, 1785, 0))
			}
			if positive {
				if s.starterSpells.uncertainStrike != nil || !op.view.ServerCastGo || !op.view.EffectObserved || op.view.Phase != "confirmed_aura" {
					t.Fatal("late exact native evidence could not settle entered uncertainty", &op.view)
				}
				if newer != nil && (s.supportOp != newer || !proto.Equal(newerView, &newer.view) ||
					!s.state.CastPending || s.pendingSpell != newer.view.SpellId || s.pendingTarget != newer.view.TargetGuid || s.castCount != newer.count) {
					t.Fatal("old GO/Aura changed a newer Heal's receipt or pending identity", &newer.view, s.stateLocked())
				}
			} else if s.starterSpells.uncertainStrike != op || op.view.ServerCastGo {
				t.Fatal("unmatched late packet admitted an old uncertain self cast", &op.view)
			}
			if countPackets(f, opcode.CMSGCastSpell) != 1 || countPackets(f, opcode.CMSGAttackswing) != 0 {
				t.Fatal("late native reconciliation replayed a mutation", f.packets)
			}
		})
	}
}

func TestStarterStealthAcceptedSameSessionChoiceAndRankReachActualSelfPacket(t *testing.T) {
	for _, mode := range []string{"disable", "lower rank"} {
		t.Run(mode, func(t *testing.T) {
			s, f, target, source, _ := starterStealthRig(t)
			if !s.refreshPositionLocked(f.world) {
				t.Fatal("missing current pose")
			}
			// Inspect the same native facts without bypassing the real Tick's
			// initial visit binding and Lua target admission.
			point, _, _ := creaturePosition(target)
			before := s.starterWeaponDecisionLocked(context.Background(), f.world, target, point)
			if !before.valid || before.kind != "cast_self" || before.spell.ID != 1785 || len(f.packets) != 0 {
				t.Fatal("shared Lua did not select the highest learned Stealth", before, s.starterSpells.failure())
			}
			changed := strings.Replace(source, "enabled=true,rank_order=", "enabled=false,rank_order=", 1)
			if mode == "lower rank" {
				changed = strings.Replace(source, `if id then return {kind="cast_self",spellId=id} end`,
					`if id then return {kind="cast_self",spellId=1784} end`, 1)
			}
			previous := s.behavior.Status().Revision
			accepted, err := reloadStarterSemanticBehavior(t, s, context.Background(), &actionsv1.BehaviorReloadRequest{
				SessionId: s.sessionID, SelfGuid: s.selfGUID, ExpectedRevision: previous, Source: changed})
			if err != nil || changed == source || accepted.Revision == previous {
				t.Fatal("same-session source CAS failed", accepted, err)
			}
			s.Tick(context.Background())
			want := 0
			if mode == "lower rank" {
				want = 1
			}
			if countPackets(f, opcode.CMSGCastSpell) != want || countPackets(f, opcode.CMSGAttackswing) != 0 ||
				want == 1 && (lastCast(f) != 1784 || s.supportOp.view.TargetGuid != s.selfGUID ||
					!s.supportOp.view.TransportWritten || s.supportOp.view.ServerCastGo || s.supportOp.view.EffectObserved) {
				t.Fatal("accepted source did not control the exact self-cast without inventing an effect", s.stateLocked(), f.packets)
			}
		})
	}
}

type starterStealthStopSession struct {
	*fakeSession
	afterStop func()
}

func (f starterStealthStopSession) SendPacket(ctx context.Context, r *modv1.SendPacketRequest, opts ...grpc.CallOption) (*emptypb.Empty, error) {
	out, err := f.fakeSession.SendPacket(ctx, r, opts...)
	if r.Opcode == opcode.MSGMoveStop && f.afterStop != nil {
		f.afterStop()
	}
	return out, err
}

func TestStarterSelectedSelfSpellDoesNotRequireMovementStop(t *testing.T) {
	s, f, target, _, _ := starterStealthRig(t)
	s.refreshPositionLocked(f.world)
	s.practiceTarget, s.practicePullStarted = target.Guid, true
	point, _, _ := creaturePosition(target)
	s.state.Moving = true
	chosen := s.starterWeaponDecisionLocked(context.Background(), f.world, target, point)
	if !chosen.valid || chosen.kind != "cast_self" {
		t.Fatal(chosen, s.starterSpells.failure())
	}
	stops := 0
	s.session = starterStealthStopSession{f, func() { stops++ }}
	if !s.castStarterSelfLocked(context.Background(), f.world, target.Guid, chosen) || stops != 0 || countPackets(f, opcode.MSGMoveStop) != 0 || countPackets(f, opcode.CMSGCastSpell) != 1 || !s.state.Moving {
		t.Fatal("native STOP vetoed selected self spell or changed motion", stops, s.stateLocked(), f.packets)
	}
}

func TestStealthAuraOutsideClosedWindowCannotSettlePriorPress(t *testing.T) {
	for _, mode := range []string{"confirm", "aura without GO", "wrong spell", "foreign caster", "newer operation", "replaced visit"} {
		t.Run(mode, func(t *testing.T) {
			s, f, _, _, advance := starterStealthRig(t)
			s.Tick(context.Background())
			op := s.supportOp
			if op == nil || op.view.SpellId != 1785 || countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("fixture did not enter exact self-Stealth", s.stateLocked())
			}
			if mode != "aura without GO" {
				emitPolymorph(s, opcode.SMSGSpellGo, starterWeaponObservedGo(s, s.selfGUID, s.castCount))
			}
			advance(6 * time.Second)
			s.Tick(context.Background())
			if s.starterSpells.uncertainStrike != op {
				t.Fatal("fixture did not retain expired uncertainty", &op.view)
			}
			spell, caster := uint32(1785), s.selfGUID
			var newer *supportAttempt
			var newerView *actionsv1.SpellOperation
			switch mode {
			case "wrong spell":
				spell = 1784
			case "foreign caster":
				caster++
			case "newer operation":
				heal, _ := s.spellData.Lookup(lesserHeal)
				s.reserveHealReceiptLocked("", heal, s.selfGUID)
				newer, newerView = s.supportOp, proto.Clone(&s.supportOp.view).(*actionsv1.SpellOperation)
			case "replaced visit":
				emitPolymorph(s, opcode.SMSGNewWorld, make([]byte, 20))
			}
			emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, caster, 2, spell, 0))
			if op.view.EffectObserved || s.starterSpells.uncertainStrike != op {
				t.Fatal("an uncounted aura outside the closed effect window was attributed to old press", op.view.String())
			}
			if newer != nil && (s.supportOp != newer || !proto.Equal(newerView, &newer.view)) {
				t.Fatal("old aura changed a newer receipt", newerView, &newer.view)
			}
			if countPackets(f, opcode.CMSGCastSpell) != 1 {
				t.Fatal("reconciliation sent another Stealth", f.packets)
			}
		})
	}
}

func TestStarterStealthPendingAndUnknownCannotReplayAfterEditOrReceiptReplacement(t *testing.T) {
	for _, mode := range []string{"pending", "expired new target", "lost reply", "timeout", "GO without effect"} {
		t.Run(mode, func(t *testing.T) {
			s, f, target, source, advance := starterStealthRig(t)
			if mode == "lost reply" {
				s.session = starterWeaponAmbiguousSession{f}
			}
			s.Tick(context.Background())
			op := s.supportOp
			if countPackets(f, opcode.CMSGCastSpell) != 1 || lastCast(f) != 1785 || op == nil || op.owner != target.Guid {
				t.Fatal("fixture did not enter actual selected Stealth", s.stateLocked(), f.packets)
			}
			if mode == "expired new target" {
				emitPolymorph(s, opcode.SMSGSpellGo, starterWeaponObservedGo(s, s.selfGUID, s.castCount))
				advance(4 * time.Second)
				s.Tick(context.Background()) // Close the old effect window before rearming a native task.
				for _, enabled := range []bool{false, true} {
					if _, err := s.Practice(context.Background(), &actionsv1.ToggleRequest{Enabled: enabled}); err != nil {
						t.Fatal(err)
					}
				}
				target.Guid++
			} else if mode != "pending" {
				if mode == "GO without effect" {
					emitPolymorph(s, opcode.SMSGSpellGo, starterWeaponObservedGo(s, s.selfGUID, s.castCount))
					if !op.view.ServerCastGo || op.view.EffectObserved {
						t.Fatal("actual parser did not retain GO/effect distinction", &op.view)
					}
				}
				advance(6 * time.Second)
				s.Tick(context.Background())
				if s.starterSpells.uncertainStrike != op {
					t.Fatal("entered uncertainty was not retained", &op.view, s.stateLocked())
				}
				_, err := reloadStarterSemanticBehavior(t, s, context.Background(), &actionsv1.BehaviorReloadRequest{
					SessionId: s.sessionID, SelfGuid: s.selfGUID, ExpectedRevision: s.behavior.Status().Revision, Source: source + "\n-- after entered self cast"})
				if err != nil {
					t.Fatal(err)
				}
				for _, enabled := range []bool{false, true} {
					if _, err := s.Practice(context.Background(), &actionsv1.ToggleRequest{Enabled: enabled}); err != nil {
						t.Fatal(err)
					}
				}
				heal, _ := s.spellData.Lookup(lesserHeal)
				s.reserveHealReceiptLocked("", heal, s.selfGUID)
				target.Guid++ // Another enemy cannot grant a new self-Stealth attempt.
			}
			for range 2 {
				s.Tick(context.Background())
				advance(200 * time.Millisecond)
			}
			if countPackets(f, opcode.CMSGCastSpell) != 1 || op.view.EffectObserved ||
				mode != "pending" && mode != "expired new target" && (s.starterSpells.uncertainStrike != op || s.supportOp == op) {
				t.Fatal("source/task/target/general receipt replacement replayed a self cast", &op.view, s.stateLocked(), f.packets)
			}
		})
	}
}

func TestExpiredStealthNeedsFreshAuraAfterLateGo(t *testing.T) {
	s, f, _, _, advance := starterStealthRig(t)
	s.session = starterWeaponAmbiguousSession{f}
	s.Tick(context.Background())
	op := s.starterSpells.uncertainStrike
	if op == nil {
		t.Fatal("missing original uncertain press")
	}
	advance(6 * time.Second)
	s.Tick(context.Background())
	emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, s.selfGUID, 2, 1785, 0))
	emitPolymorph(s, opcode.SMSGSpellGo, starterWeaponObservedGo(s, s.selfGUID, op.count))
	if !op.view.ServerCastGo || op.view.EffectObserved || s.starterSpells.uncertainStrike != op {
		t.Fatal("cached pre-GO aura was attributed to a later counted GO", op.view.String())
	}
	emitPolymorph(s, opcode.SMSGAuraUpdate, buffAura(s.selfGUID, s.selfGUID, 2, 1785, 0))
	if !op.view.EffectObserved || op.view.Phase != "confirmed_aura" || s.starterSpells.uncertainStrike != nil || countPackets(f, opcode.CMSGCastSpell) != 1 {
		t.Fatal("fresh post-GO aura was lost or action replayed", op.view.String(), f.packets)
	}
}
