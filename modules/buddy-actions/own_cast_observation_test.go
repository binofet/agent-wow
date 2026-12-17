package buddyactions

import (
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	partyv1 "github.com/agent-wow/agent-wow/modules/buddy-party/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// The body's own cast and global cooldown are read-only observations decoded
// from server packets (SMSG_SPELL_START / SMSG_SPELL_GO / failures). A press
// with no server reply yet shows no cast; whether to press stays Lua's.

const (
	ownCastFlashHeal   = uint32(10916) // cast 1500, GCD 1500
	ownCastDivineSpirt = uint32(14819) // instant, GCD 1500
	ownCastEvocation   = uint32(12051) // cooldown 240000, GCD 1500
	ownCastDrink       = uint32(22734) // instant, catalog reports no GCD
)

// ownCastStart builds SMSG_SPELL_START:
// [source GUID][caster GUID][cast count][spell][flags][duration][target mask (+target)][remaining power].
func ownCastStart(caster uint64, count byte, spell uint32, durationMs uint32, target uint64) []byte {
	p := append(packedGUID(caster), packedGUID(caster)...)
	p = append(p, count)
	p = binary.LittleEndian.AppendUint32(p, spell)
	p = binary.LittleEndian.AppendUint32(p, 0x802) // cast flags, as captured from the realm
	p = binary.LittleEndian.AppendUint32(p, durationMs)
	if target != 0 {
		p = binary.LittleEndian.AppendUint32(p, 2) // TARGET_FLAG_UNIT
		p = append(p, packedGUID(target)...)
	} else {
		p = binary.LittleEndian.AppendUint32(p, 0)
	}
	return binary.LittleEndian.AppendUint32(p, 123) // CAST_FLAG_POWER_LEFT_SELF
}

// ownCastGo builds SMSG_SPELL_GO:
// [source GUID][caster GUID][cast count][spell][flags][server clock][hits...][misses][mask].
func ownCastGo(caster uint64, count byte, spell uint32) []byte {
	p := append(packedGUID(caster), packedGUID(caster)...)
	p = append(p, count)
	p = binary.LittleEndian.AppendUint32(p, spell)
	p = binary.LittleEndian.AppendUint32(p, 0x100) // cast flags
	p = binary.LittleEndian.AppendUint32(p, 0)     // server clock
	p = append(p, 1)                               // one hit
	p = binary.LittleEndian.AppendUint64(p, ownerGUID)
	p = append(p, 0) // no misses
	return binary.LittleEndian.AppendUint32(p, 0)
}

// ownCastFailure builds SMSG_SPELL_FAILURE / SMSG_SPELL_FAILED_OTHER:
// [caster GUID][cast count][spell][result].
func ownCastFailure(caster uint64, count byte, spell uint32, result byte) []byte {
	p := append(packedGUID(caster), count)
	p = binary.LittleEndian.AppendUint32(p, spell)
	return append(p, result)
}

// ownCastFailed builds SMSG_CAST_FAILED: [cast count][spell][result] (no caster GUID).
func ownCastFailed(count byte, spell uint32, result byte) []byte {
	p := []byte{count}
	p = binary.LittleEndian.AppendUint32(p, spell)
	return append(p, result)
}

func feedOwnCast(t *testing.T, s *Service, op uint32, payload []byte) {
	t.Helper()
	_, _ = s.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: op, Payload: payload})
}

// ownPlayerView reads the body's own row exactly as the encounter observation
// exposes it to Lua.
func ownPlayerView(t *testing.T, s *Service, f *fakeSession) *actionsv1.EncounterPlayer {
	t.Helper()
	out := &actionsv1.EncounterObservationResponse{
		Players: make(map[string]*actionsv1.EncounterPlayer),
		Spells:  make(map[string]*actionsv1.EncounterSpell),
	}
	s.encounterPlayers(f.world, nil, out)
	view := out.Players[encounterGUID(s.selfGUID)]
	if view == nil {
		t.Fatal("the body's own row is missing from the encounter observation")
	}
	return view
}

// ownSpellViews reads the per-spell rows exactly as the encounter observation
// exposes them to Lua.
func ownSpellViews(t *testing.T, s *Service, f *fakeSession) map[string]*actionsv1.EncounterSpell {
	t.Helper()
	out := &actionsv1.EncounterObservationResponse{
		Players: make(map[string]*actionsv1.EncounterPlayer),
		Spells:  make(map[string]*actionsv1.EncounterSpell),
	}
	s.encounterSpells(f.world, nil, out)
	return out.Spells
}

// Test 1: casting is true only during a server-evidenced cast, with the spell,
// remaining time and target the server attributed. A press with no server reply
// yet shows no cast. Failures and interrupts clear it; SPELL_FAILED_SPELL_IN_PROGRESS
// (105) corroborates a running cast and must not clear it.
func TestOwnCastObservationServerEvidencedCast(t *testing.T) {
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	learn(s)
	s.applySpellbookLocked(map[uint32]bool{ownCastFlashHeal: true})

	// A press with no server reply yet is not a cast.
	if _, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{
		SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: ownerGUID, SpellId: healReceiptSpell,
	}); err != nil {
		t.Fatal(err)
	}
	view := ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("a press with no server reply showed a cast: %v", view.Casting)
	}
	if view.GcdRemainingMs != nil {
		t.Fatalf("a press with no server reply showed a GCD: %v", *view.GcdRemainingMs)
	}

	// The server-evidenced cast start is observed with spell, remaining and target.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 7, ownCastFlashHeal, 1500, ownerGUID))
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.Casting.SpellId != ownCastFlashHeal || view.Casting.TargetGuid != ownerGUID ||
		view.Casting.RemainingMs == nil || *view.Casting.RemainingMs != 1500 {
		t.Fatalf("casting not observed after a server-evidenced start: %+v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
		t.Fatalf("the GCD was not observed at the cast start: %v", view.GcdRemainingMs)
	}

	// Remaining time decreases with the clock, never going negative.
	advance(500 * time.Millisecond)
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.Casting.RemainingMs == nil || *view.Casting.RemainingMs != 1000 {
		t.Fatalf("the cast remaining did not decrease: %+v", view.Casting)
	}

	// The GO launches the tracked cast: casting clears and the GCD is not
	// restarted (it began at the server-evidenced start).
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 7, ownCastFlashHeal))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("casting survived its own GO: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1000 {
		t.Fatalf("the GO restarted or cleared the GCD window: %v", view.GcdRemainingMs)
	}
	advance(1000 * time.Millisecond)
	view = ownPlayerView(t, s, f)
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
		t.Fatalf("the GCD did not reach a real observed zero: %v", view.GcdRemainingMs)
	}

	// An interruption clears the cast but keeps the GCD window the start opened.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 8, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGSpellFailure, ownCastFailure(s.selfGUID, 8, ownCastFlashHeal, 40))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("an interrupted cast survived: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
		t.Fatalf("an interruption erased the GCD window: %v", view.GcdRemainingMs)
	}

	// A CAST_FAILED with a real result clears the tracked cast.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 9, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGCastFailed, ownCastFailed(9, ownCastFlashHeal, 40))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("a CAST_FAILED did not clear the tracked cast: %v", view.Casting)
	}

	// SPELL_FAILED_SPELL_IN_PROGRESS (105) corroborates a running cast: it
	// names no spell, target or end, so it must not clear the observation.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 10, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGCastFailed, ownCastFailed(10, ownCastFlashHeal, 105))
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.Casting.SpellId != ownCastFlashHeal {
		t.Fatalf("a 105 rejection cleared a running cast: %v", view.Casting)
	}

	// A failure attributed to another body is not this body's fact.
	feedOwnCast(t, s, opcode.SMSGSpellFailure, ownCastFailure(999, 10, ownCastFlashHeal, 40))
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.Casting.SpellId != ownCastFlashHeal {
		t.Fatalf("a foreign failure cleared this body's cast: %v", view.Casting)
	}
}

// Test 2: an instant cast sets no casting window but does start the global
// cooldown; the GCD is exposed counting down to a real observed zero.
func TestOwnCastObservationInstantSpellStartsGCD(t *testing.T) {
	s, f, advance := rig(t)
	s.applySpellbookLocked(map[uint32]bool{ownCastDivineSpirt: true})

	// An instant start: no casting, but the GCD begins.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 3, ownCastDivineSpirt, 0, 0))
	view := ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("an instant cast showed a casting window: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
		t.Fatalf("an instant cast did not start the GCD: %v", view.GcdRemainingMs)
	}

	// The GO consumes the launch marker without restarting the GCD.
	advance(500 * time.Millisecond)
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 3, ownCastDivineSpirt))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("an instant cast showed a casting window after its GO: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1000 {
		t.Fatalf("the instant GO restarted the GCD: %v", view.GcdRemainingMs)
	}
	advance(1000 * time.Millisecond)
	view = ownPlayerView(t, s, f)
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
		t.Fatalf("the GCD did not reach a real observed zero: %v", view.GcdRemainingMs)
	}

	// A GO with no preceding start evidence is still a server-evidenced
	// launch: it opens a GCD window on its own.
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 4, ownCastDivineSpirt))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("a bare GO showed a casting window: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
		t.Fatalf("a bare GO did not open a GCD window: %v", view.GcdRemainingMs)
	}

	// A launch whose catalog GcdMs is zero or unknown is reported as free,
	// never as an invented window.
	s2, f2, _ := rig(t)
	s2.applySpellbookLocked(map[uint32]bool{ownCastDrink: true})
	feedOwnCast(t, s2, opcode.SMSGSpellStart, ownCastStart(s2.selfGUID, 1, ownCastDrink, 0, 0))
	view = ownPlayerView(t, s2, f2)
	if view.Casting != nil {
		t.Fatalf("a GCD-less instant cast showed a casting window: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
		t.Fatalf("a GCD-less launch was not reported as free: %v", view.GcdRemainingMs)
	}
}

// Test 3: per-spell cooldowns are exposed counting down from server-evidenced
// deadlines (the self-GO mirror and the login initial-spells cooldown section),
// reaching a real observed zero. Spells without a deadline stay absent.
func TestOwnCastObservationPerSpellCooldown(t *testing.T) {
	s, f, advance := rig(t)
	s.applySpellbookLocked(map[uint32]bool{ownCastEvocation: true, 116: true})

	// No deadline yet: the field is absent, not zero.
	spells := ownSpellViews(t, s, f)
	if v := spells[encounterGUID(uint64(ownCastEvocation))]; v == nil || v.CooldownRemainingMs != nil {
		t.Fatalf("a spell without a deadline reported %v", v)
	}

	// The server-evidenced GO starts Evocation's own cooldown (240s).
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 5, ownCastEvocation))
	spells = ownSpellViews(t, s, f)
	v := spells[encounterGUID(uint64(ownCastEvocation))]
	if v == nil || v.CooldownRemainingMs == nil || *v.CooldownRemainingMs != 240000 {
		t.Fatalf("the spell cooldown was not observed: %+v", v)
	}
	// A learned spell without a deadline stays absent.
	if v2 := spells[encounterGUID(116)]; v2 == nil || v2.CooldownRemainingMs != nil {
		t.Fatalf("a spell without a deadline reported %v", v2)
	}

	// It counts down with the clock.
	advance(60 * time.Second)
	spells = ownSpellViews(t, s, f)
	if v := spells[encounterGUID(uint64(ownCastEvocation))]; v.CooldownRemainingMs == nil || *v.CooldownRemainingMs != 180000 {
		t.Fatalf("the spell cooldown did not decrease: %v", v.CooldownRemainingMs)
	}
	// It reaches a real observed zero and stays held.
	advance(180 * time.Second)
	spells = ownSpellViews(t, s, f)
	if v := spells[encounterGUID(uint64(ownCastEvocation))]; v.CooldownRemainingMs == nil || *v.CooldownRemainingMs != 0 {
		t.Fatalf("the spell cooldown did not reach an observed zero: %v", v.CooldownRemainingMs)
	}

	// The login initial-spells cooldown section is an equally honest source.
	s2, f2, _ := rig(t)
	s2.applySpellbookLocked(map[uint32]bool{ownCastEvocation: true})
	payload := []byte{0}
	payload = binary.LittleEndian.AppendUint16(payload, 1) // one learned spell
	spellRow := make([]byte, 6)
	binary.LittleEndian.PutUint32(spellRow, ownCastEvocation)
	payload = append(payload, spellRow...)
	payload = binary.LittleEndian.AppendUint16(payload, 1) // one cooldown record
	cooldown := make([]byte, 16)
	binary.LittleEndian.PutUint32(cooldown[0:], ownCastEvocation)
	binary.LittleEndian.PutUint16(cooldown[6:], 0) // category
	binary.LittleEndian.PutUint32(cooldown[8:], 30000)
	payload = append(payload, cooldown...)
	feedOwnCast(t, s2, opcode.SMSGInitialSpells, payload)
	spells = ownSpellViews(t, s2, f2)
	if v := spells[encounterGUID(uint64(ownCastEvocation))]; v == nil || v.CooldownRemainingMs == nil || *v.CooldownRemainingMs != 30000 {
		t.Fatalf("the login cooldown baseline was not observed: %+v", v)
	}
}

// Test 4: neutral/unknown/absent handling. With no evidence both fields are
// absent (not zero); foreign casters, malformed packets and a superseded visit
// are not evidence; an observed death suppresses the facts; a server-confirmed
// channel is reported without a remaining time.
func TestOwnCastObservationAbsentNeutralAndReset(t *testing.T) {
	s, f, _ := rig(t)

	// No evidence yet: both fields are absent, never an invented zero.
	view := ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("facts were reported before any server evidence: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}

	// Foreign casters are not this body's facts.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(999, 1, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(999, 1, ownCastFlashHeal))
	view = ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("a foreign cast became this body's fact: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}

	// Malformed packets are not evidence and never panic.
	feedOwnCast(t, s, opcode.SMSGSpellStart, []byte{0x01})
	feedOwnCast(t, s, opcode.SMSGSpellGo, []byte{})
	feedOwnCast(t, s, opcode.SMSGSpellFailure, []byte{0x01})
	feedOwnCast(t, s, opcode.SMSGCastFailed, []byte{1, 2})
	view = ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("a malformed packet became evidence: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}

	// An observed death retires the cast. Resurrection cannot bring it back.
	s.applySpellbookLocked(map[uint32]bool{ownCastFlashHeal: true})
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 1, ownCastFlashHeal, 1500, ownerGUID))
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.GcdRemainingMs == nil {
		t.Fatalf("the cast facts were not observed: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}
	f.world.Self.AliveKnown, f.world.Self.Alive = true, false
	view = ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("a dead body still reported cast facts: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}
	f.world.Self.Alive = true
	view = ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("pre-death facts returned with life: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}

	// A superseded visit carries no evidence across the boundary.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 2, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGNewWorld, make([]byte, 20)) // valid world entry: finite coords
	view = ownPlayerView(t, s, f)
	if view.Casting != nil || view.GcdRemainingMs != nil {
		t.Fatalf("a superseded visit kept stale facts: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}

	// A channel confirmed by the World's unit-field observation is reported
	// without a remaining time (the server reports none there).
	f.world.Self.ChannelSpellKnown, f.world.Self.ChannelSpellId = true, ownCastEvocation
	f.world.Self.ChannelObjectKnown, f.world.Self.ChannelObjectGuid = true, ownerGUID
	view = ownPlayerView(t, s, f)
	if view.Casting == nil || view.Casting.SpellId != ownCastEvocation || view.Casting.RemainingMs != nil ||
		view.Casting.TargetGuid != ownerGUID {
		t.Fatalf("a confirmed channel was not reported correctly: %+v", view.Casting)
	}
	f.world.Self.ChannelSpellId = 0 // channel ended
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("an idle channel still reported a cast: %v", view.Casting)
	}
}

// Test 5 (observation only): with a server-evidenced cast running, the GCD
// active and a spell cooldown not ready, ten presses across ten ticks are all
// transmitted with distinct identities. The observation fields never block,
// delay, coalesce or refuse a call.
func TestOwnCastObservationNeverGatesPresses(t *testing.T) {
	s, f, advance := rig(t)
	s.sessionID = f.party.SessionId
	learn(s)
	s.applySpellbookLocked(map[uint32]bool{healReceiptSpell: true, ownCastFlashHeal: true, ownCastEvocation: true})

	// All three facts observed: a cast running, the GCD active, a cooldown held.
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 1, ownCastFlashHeal, 1500, ownerGUID))
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 2, ownCastEvocation))
	view := ownPlayerView(t, s, f)
	if view.Casting == nil || view.GcdRemainingMs == nil {
		t.Fatalf("the expected facts were not observed: casting=%v gcd=%v", view.Casting, view.GcdRemainingMs)
	}
	if v := ownSpellViews(t, s, f)[encounterGUID(uint64(ownCastEvocation))]; v == nil || v.CooldownRemainingMs == nil {
		t.Fatalf("the expected cooldown was not observed: %+v", v)
	}

	// Ten presses across ten ticks: every one is transmitted, none is gated.
	before := countPackets(f, opcode.CMSGCastSpell)
	revisions := map[uint64]bool{}
	for i := 0; i < 10; i++ {
		advance(250 * time.Millisecond)
		st, err := s.CastHeal(context.Background(), &actionsv1.CastHealRequest{
			SessionId: s.sessionID, SelfGuid: s.selfGUID, TargetGuid: ownerGUID, SpellId: healReceiptSpell,
		})
		if err != nil {
			t.Fatalf("press %d was refused while a cast was running: %v", i, err)
		}
		if st == nil {
			t.Fatalf("press %d returned no state", i)
		}
		rev := s.stateLocked().GetLastSpellOperation().GetOperationRevision()
		if revisions[rev] {
			t.Fatalf("press %d was coalesced with an earlier press", i)
		}
		revisions[rev] = true
		// Mid-cast the observation still reports the running cast.
		if i == 3 {
			if v := ownPlayerView(t, s, f); v.Casting == nil {
				t.Fatal("the observation stopped reporting a running cast mid-mash")
			}
		}
	}
	if got := countPackets(f, opcode.CMSGCastSpell) - before; got != 10 {
		t.Fatalf("10 presses produced %d transmitted actions", got)
	}
	// The cast window expired during the mash; the observation now reports the
	// real end of it, and the presses were never affected either way.
	view = ownPlayerView(t, s, f)
	if view.Casting != nil {
		t.Fatalf("an expired cast is still reported: %v", view.Casting)
	}
	if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
		t.Fatalf("the GCD did not reach an observed zero after the mash: %v", view.GcdRemainingMs)
	}
}

// ownCastReplayExpect is an independent state machine over the recorded
// capture: server-evidenced starts open casts and GCD windows, GOs and real
// failures close them, instant launches only open GCD windows.
type ownCastReplayExpect struct {
	castSpell   uint32
	castCount   byte
	castTarget  uint64
	castUntil   time.Time
	launchSpell uint32
	launchCount byte
	gcdUntil    time.Time
	gcdKnown    bool
}

// Test 6: a real-capture replay. Recorded realm packets (a 26-second window
// of a live healer session, including this body's Flash Heal cast, instant
// casts, a drink, foreign casters and interleaved creature casts) are fed
// through the decoder; the own-cast observation must match the ground-truth
// state machine at every packet, including exact checkpoints.
func TestOwnCastObservationRealCaptureReplay(t *testing.T) {
	path := filepath.Join("testdata", "own-cast-replay.ndjson.gz")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	zr, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer zr.Close()
	dec := json.NewDecoder(zr)

	var header struct {
		Format    string `json:"format"`
		Character struct {
			GUID string `json:"guid"`
		} `json:"character"`
	}
	if err := dec.Decode(&header); err != nil {
		t.Fatal(err)
	}
	if header.Format != "warcraft-buddy-live-packets-v3" {
		t.Fatalf("unexpected capture format %q", header.Format)
	}
	bodyGUID, err := strconv.ParseUint(header.Character.GUID, 10, 64)
	if err != nil {
		t.Fatal(err)
	}

	s, f, advance := replayRig(t, bodyGUID)
	s.applySpellbookLocked(map[uint32]bool{ownCastFlashHeal: true, 10937: true, ownCastDivineSpirt: true, ownCastDrink: true})
	// Catalog GcdMs for the spells in this window, hand-read from the reflected
	// spell catalog: an independent duration source for the ground truth.
	gcdMs := map[uint32]uint32{ownCastFlashHeal: 1500, 10937: 1500, ownCastDivineSpirt: 1500, ownCastDrink: 0}

	type capturePacket struct {
		AtMs      int64  `json:"atMs"`
		Direction string `json:"direction"`
		Opcode    uint32 `json:"opcode"`
		Payload   string `json:"payload"`
	}
	var (
		lastAtMs     int64 = -1
		exp                = ownCastReplayExpect{}
		fed, checked int
	)
	for {
		var pkt capturePacket
		if err := dec.Decode(&pkt); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if pkt.Direction != "" && pkt.Direction != "server" {
			continue // the body's own outbound packets are not server evidence
		}
		if pkt.AtMs < lastAtMs {
			t.Fatalf("capture time went backwards at %d", pkt.AtMs)
		}
		advance(time.Duration(pkt.AtMs-lastAtMs) * time.Millisecond)
		lastAtMs = pkt.AtMs
		now := s.now()

		payload := decodedPayload(t, pkt.Payload)
		feedOwnCast(t, s, pkt.Opcode, payload)
		fed++

		// Update the ground-truth state machine with the same server evidence.
		exp.observeOwnCast(t, s, pkt.Opcode, payload, now, gcdMs)
		exp.check(t, s, f.world.Self, now, pkt.AtMs)
		checked++

		// Exact checkpoints taken from the capture itself.
		switch {
		case pkt.Opcode == opcode.SMSGSpellStart && pkt.AtMs == 2530095:
			// Flash Heal: a 1500ms cast on target 93, evidenced at 2530095.
			view := ownPlayerView(t, s, f)
			if view.Casting == nil || view.Casting.SpellId != ownCastFlashHeal ||
				view.Casting.TargetGuid != 93 || view.Casting.RemainingMs == nil || *view.Casting.RemainingMs != 1500 {
				t.Fatalf("Flash Heal start not observed exactly: %+v", view.Casting)
			}
			if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
				t.Fatalf("Flash Heal GCD not observed exactly: %v", view.GcdRemainingMs)
			}
			// Sample the midpoint without advancing the replay clock.
			mid := now.Add(750 * time.Millisecond)
			cast := s.ownCastObservationLocked(f.world.Self, mid)
			gcd, known := s.ownGCDRemainingLocked(mid)
			if cast.GetRemainingMs() != 750 || !known || gcd != 750 {
				t.Fatalf("mid-cast snapshot: cast=%+v, GCD=%d, known=%v", cast, gcd, known)
			}
		case pkt.AtMs == 2530551:
			// The next real packet is 456ms into the cast.
			view := ownPlayerView(t, s, f)
			if view.GetCasting().GetRemainingMs() != 1044 || view.GetGcdRemainingMs() != 1044 {
				t.Fatalf("clock moved outside capture: cast %v GCD %d", view.Casting, view.GetGcdRemainingMs())
			}
		case pkt.Opcode == opcode.SMSGSpellGo && pkt.AtMs == 2531595:
			// The Flash Heal GO at +1500ms: the cast launched; both windows end.
			view := ownPlayerView(t, s, f)
			if view.Casting != nil {
				t.Fatalf("the Flash Heal GO did not end the cast: %v", view.Casting)
			}
			if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
				t.Fatalf("the Flash Heal GO left a GCD: %v", view.GcdRemainingMs)
			}
		case pkt.Opcode == opcode.SMSGSpellStart && pkt.AtMs == 2532739:
			// Drink: an instant launch with no catalog GCD. No casting, GCD free.
			view := ownPlayerView(t, s, f)
			if view.Casting != nil {
				t.Fatalf("the drink showed a casting window: %v", view.Casting)
			}
			if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 0 {
				t.Fatalf("the drink left a GCD: %v", view.GcdRemainingMs)
			}
		case pkt.Opcode == opcode.SMSGSpellStart && pkt.AtMs == 2539291:
			// Power Word: Fortitude: an instant launch reopens the 1500ms GCD.
			view := ownPlayerView(t, s, f)
			if view.Casting != nil {
				t.Fatalf("the instant buff showed a casting window: %v", view.Casting)
			}
			if view.GcdRemainingMs == nil || *view.GcdRemainingMs != 1500 {
				t.Fatalf("the instant buff GCD wrong: %v", view.GcdRemainingMs)
			}
		}
	}
	if fed != 319 || checked != 319 {
		t.Fatalf("replayed %d packets, checked %d (fixture has 319 server packets plus one client packet)", fed, checked)
	}
}

func decodedPayload(t *testing.T, b64 string) []byte {
	t.Helper()
	data, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatalf("decode capture payload: %v", err)
	}
	return data
}

// observeOwnCast applies one recorded packet to the ground-truth state machine.
func (x *ownCastReplayExpect) observeOwnCast(t *testing.T, s *Service, op uint32, p []byte, now time.Time, gcdMs map[uint32]uint32) {
	t.Helper()
	startGCD := func(spell uint32) {
		x.gcdKnown = true
		if g := gcdMs[spell]; g > 0 {
			x.gcdUntil = now.Add(time.Duration(g) * time.Millisecond)
		}
	}
	switch op {
	case opcode.SMSGSpellStart:
		guid, count, spell, offset, err := castEvent(p)
		if err != nil || guid != s.selfGUID || spell == 0 {
			return
		}
		duration := binary.LittleEndian.Uint32(p[offset+4:])
		if duration == 0 {
			x.launchSpell, x.launchCount = spell, count
			startGCD(spell)
			return
		}
		var target uint64
		if len(p) >= offset+12 && binary.LittleEndian.Uint32(p[offset+8:])&2 != 0 {
			if tg, _, terr := readGUID(p[offset+12:]); terr == nil {
				target = tg
			}
		}
		x.castSpell, x.castCount, x.castTarget = spell, count, target
		x.castUntil = now.Add(time.Duration(min(duration, 300000)) * time.Millisecond)
		x.launchSpell, x.launchCount = 0, 0
		startGCD(spell)
	case opcode.SMSGSpellGo:
		guid, count, spell, _, err := castEvent(p)
		if err != nil || guid != s.selfGUID || spell == 0 {
			return
		}
		if x.castSpell == spell && x.castCount == count {
			x.castSpell, x.castCount, x.castTarget, x.castUntil = 0, 0, 0, time.Time{}
			return
		}
		if x.launchSpell == spell && x.launchCount == count {
			x.launchSpell, x.launchCount = 0, 0
			return
		}
		startGCD(spell)
	case opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther:
		caster, n, err := readGUID(p)
		if err != nil || caster != s.selfGUID || n+6 != len(p) || p[n+5] == 105 {
			return
		}
		count, spell := p[n], binary.LittleEndian.Uint32(p[n+1:])
		if spell == 0 {
			return
		}
		if x.castSpell == spell && x.castCount == count {
			x.castSpell, x.castCount, x.castTarget, x.castUntil = 0, 0, 0, time.Time{}
		}
		if x.launchSpell == spell && x.launchCount == count {
			x.launchSpell, x.launchCount = 0, 0
		}
	case opcode.SMSGCastFailed:
		if len(p) < 6 {
			return
		}
		count, spell, result := p[0], binary.LittleEndian.Uint32(p[1:]), p[5]
		if spell == 0 || result == 105 {
			return
		}
		if x.castSpell == spell && x.castCount == count {
			x.castSpell, x.castCount, x.castTarget, x.castUntil = 0, 0, 0, time.Time{}
		}
		if x.launchSpell == spell && x.launchCount == count {
			x.launchSpell, x.launchCount = 0, 0
		}
	}
}

// check compares the service's own-cast observation against the ground truth.
func (x *ownCastReplayExpect) check(t *testing.T, s *Service, self *worldv1.PlayerState, now time.Time, atMs int64) {
	t.Helper()
	got := s.ownCastObservationLocked(self, now)
	if x.castSpell != 0 && now.Before(x.castUntil) {
		want := uint32(x.castUntil.Sub(now).Milliseconds())
		if got == nil || got.SpellId != x.castSpell || got.TargetGuid != x.castTarget ||
			got.RemainingMs == nil || *got.RemainingMs != want {
			t.Fatalf("atMs=%d: casting = %+v, want spell=%d target=%d remaining=%d",
				atMs, got, x.castSpell, x.castTarget, want)
		}
	} else if got != nil {
		t.Fatalf("atMs=%d: casting = %+v, want none", atMs, got)
	}
	remaining, known := s.ownGCDRemainingLocked(now)
	if known != x.gcdKnown {
		t.Fatalf("atMs=%d: GCD known = %v, want %v", atMs, known, x.gcdKnown)
	}
	if known {
		want := uint32(0)
		if r := x.gcdUntil.Sub(now); r > 0 {
			want = uint32(r.Milliseconds())
		}
		if remaining != want {
			t.Fatalf("atMs=%d: GCD = %d, want %d", atMs, remaining, want)
		}
	}
}

// replayRig mirrors rig() for an arbitrary body GUID so a real capture's own
// GUID is the observed body without rewriting the recorded packets.
func replayRig(t *testing.T, selfGUID uint64) (*Service, *fakeSession, func(time.Duration)) {
	t.Helper()
	player := func(guid uint64) *worldv1.PlayerState {
		return &worldv1.PlayerState{Guid: guid, ShapeshiftFormKnown: true, AuraStateKnown: true, ClassKnown: true, ClassId: 5, Present: true, MapKnown: true, PositionKnown: true, X: 0, PositionRevision: 1, MovementFlagsKnown: true, HealthKnown: true, Health: 50, MaxHealth: 100, PowerKnown: true, Power: 128, MaxPower: 128, PowerType: 0, UnitFlagsKnown: true, AliveKnown: true, Alive: true, SpeedsKnown: true, WalkSpeed: 2.5, RunSpeed: 7, ChannelSpellKnown: true, ChannelObjectKnown: true}
	}
	f := &fakeSession{world: &worldv1.SnapshotResponse{Self: player(selfGUID), Owner: player(ownerGUID)}}
	f.world.Self.Health = 100
	f.party = &partyv1.StateResponse{SessionId: "replay-test-body", Group: &partyv1.Group{Known: true, InGroup: true, Members: []*partyv1.Member{
		{Guid: selfGUID, Self: true, Online: true, Name: "Replay"}, {Guid: ownerGUID, Online: true, Name: "Joel"},
	}}}
	s := NewService(f, selfGUID)
	now := time.Unix(1000, 0)
	s.now = func() time.Time { return now }
	return s, f, func(d time.Duration) { now = now.Add(d) }
}

func TestOwnCastObservationRejectsIncompleteEvidence(t *testing.T) {
	s, f, _ := rig(t)
	s.applySpellbookLocked(map[uint32]bool{ownCastFlashHeal: true, ownCastEvocation: true})
	// The cast header is intact, but the required packed target is truncated.
	start := ownCastStart(s.selfGUID, 5, ownCastFlashHeal, 1500, ownerGUID)
	feedOwnCast(t, s, opcode.SMSGSpellStart, start[:len(start)-5])
	if v := ownPlayerView(t, s, f); v.Casting != nil || v.GcdRemainingMs != nil {
		t.Error("short target created a cast or GCD")
	}
	// Self-cast with no catalog entry has no known GCD duration.
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 9, 0xffffffff))
	if v := ownPlayerView(t, s, f); v.GcdRemainingMs != nil {
		t.Error("unknown GCD reported as known")
	}
	feedOwnCast(t, s, opcode.SMSGSpellStart, start)
	fail := ownCastFailure(s.selfGUID, 5, ownCastFlashHeal, 40)
	feedOwnCast(t, s, opcode.SMSGSpellFailure, fail[:len(fail)-1])
	if v := ownPlayerView(t, s, f); v.Casting == nil {
		t.Error("truncated failure cleared a cast")
	}
	goPacket := ownCastGo(s.selfGUID, 5, ownCastFlashHeal)
	feedOwnCast(t, s, opcode.SMSGSpellGo, goPacket[:len(goPacket)-1])
	if v := ownPlayerView(t, s, f); v.Casting == nil {
		t.Error("truncated launch cleared a cast")
	}
}

func TestOwnCastObservationExcludesLocalCooldownReservations(t *testing.T) {
	s, f, _ := rig(t)
	s.applySpellbookLocked(map[uint32]bool{ownCastEvocation: true})
	spell := s.learnedContractsLocked()[ownCastEvocation]
	s.reserveSpellCooldownLocked(spell)
	if v := ownSpellViews(t, s, f)[encounterGUID(uint64(ownCastEvocation))]; v == nil || v.CooldownRemainingMs != nil {
		t.Fatal("local reservation became observed cooldown")
	}
	feedOwnCast(t, s, opcode.SMSGSpellGo, ownCastGo(s.selfGUID, 3, ownCastEvocation))
	if v := ownSpellViews(t, s, f)[encounterGUID(uint64(ownCastEvocation))]; v.GetCooldownRemainingMs() != 240000 {
		t.Fatal("server launch missing")
	}
	feedOwnCast(t, s, opcode.SMSGNewWorld, make([]byte, 20))
	if v := ownSpellViews(t, s, f)[encounterGUID(uint64(ownCastEvocation))]; v.CooldownRemainingMs != nil {
		t.Error("previous visit cooldown survived")
	}
}

func TestOwnCastObservationPushbackOnlyExtendsLiveSelfCast(t *testing.T) {
	s, f, advance := rig(t)
	s.applySpellbookLocked(map[uint32]bool{ownCastFlashHeal: true})
	delay := func(caster uint64) {
		feedOwnCast(t, s, opcode.SMSGSpellDelayed, binary.LittleEndian.AppendUint32(packedGUID(caster), 500))
	}
	feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 5, ownCastFlashHeal, 1500, ownerGUID))
	advance(500 * time.Millisecond)
	delay(ownerGUID)
	delay(s.selfGUID)
	v := ownPlayerView(t, s, f)
	if v.GetCasting().GetRemainingMs() != 1500 || v.GetGcdRemainingMs() != 1000 {
		t.Fatalf("wrong cast or GCD after delay: %v", v)
	}
	advance(1500 * time.Millisecond)
	delay(s.selfGUID)
	if v := ownPlayerView(t, s, f); v.Casting != nil {
		t.Fatal("late pushback resurrected cast")
	}
}

func TestOwnCastObservationRequiresTargetPayloadAndPower(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mask, flags uint32
		partial     []byte
	}{
		{"object", 2, 0, []byte{1}},
		{"item", 0x10, 0, nil},
		{"source", 0x20, 0, []byte{0}},
		{"destination", 0x40, 0, nil},
		{"destination_short", 0x40, 0, make([]byte, 12)},
		{"string", 0x2000, 0, []byte("x")},
		{"power", 0, 0x800, nil},
		{"destination_short_power", 0x40, 0x800, make([]byte, 16)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f, _ := rig(t)
			s.applySpellbookLocked(map[uint32]bool{ownCastEvocation: true})
			truncated := func(packet []byte, end int) []byte {
				_, _, _, off, err := castEvent(packet)
				if err != nil {
					t.Fatal(err)
				}
				binary.LittleEndian.PutUint32(packet[off:], tc.flags)
				packet = packet[:len(packet)-end]
				return append(binary.LittleEndian.AppendUint32(packet, tc.mask), tc.partial...)
			}
			start := ownCastStart(s.selfGUID, 3, ownCastEvocation, 1500, 0)
			feedOwnCast(t, s, opcode.SMSGSpellStart, truncated(start, 8))
			if v := ownPlayerView(t, s, f); v.Casting != nil || v.GcdRemainingMs != nil {
				t.Error("incomplete START published a cast or GCD")
			}
			feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 3, ownCastEvocation, 1500, 0))
			feedOwnCast(t, s, opcode.SMSGSpellGo, truncated(ownCastGo(s.selfGUID, 3, ownCastEvocation), 4))
			if s.spellOnCooldownLocked(s.learnedContractsLocked()[ownCastEvocation]) {
				t.Error("incomplete GO changed readiness")
			}
			if v := ownPlayerView(t, s, f); v.Casting == nil {
				t.Error("incomplete GO ended a cast")
			}
			if v := ownSpellViews(t, s, f)[encounterGUID(uint64(ownCastEvocation))]; v == nil || v.CooldownRemainingMs != nil {
				t.Error("incomplete GO published cooldown")
			}
		})
	}
}

func TestOwnCastObservationInProgressFailureKeepsMatchingCast(t *testing.T) {
	for _, op := range []uint32{opcode.SMSGCastFailed, opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther} {
		s, f, _ := rig(t)
		feedOwnCast(t, s, opcode.SMSGSpellStart, ownCastStart(s.selfGUID, 7, ownCastFlashHeal, 1500, 93))
		failure := func(code byte) []byte {
			if op == opcode.SMSGCastFailed {
				return ownCastFailed(7, ownCastFlashHeal, code)
			}
			return ownCastFailure(s.selfGUID, 7, ownCastFlashHeal, code)
		}
		feedOwnCast(t, s, op, failure(105))
		if v := ownPlayerView(t, s, f); v.Casting == nil || v.Casting.TargetGuid != 93 {
			t.Errorf("opcode %d, result 105 cleared a matching cast", op)
		}
		feedOwnCast(t, s, op, failure(40))
		if v := ownPlayerView(t, s, f); v.Casting != nil {
			t.Errorf("opcode %d, interruption left a cast", op)
		}
	}
}

func TestOwnCastObservationAcceptsCompleteDestinationAndPower(t *testing.T) {
	s, f, _ := rig(t)
	// Zero transport GUID, three destination floats and the flagged power.
	destination := func(p []byte, tail int) []byte {
		_, _, _, offset, err := castEvent(p)
		if err != nil {
			t.Fatal(err)
		}
		binary.LittleEndian.PutUint32(p[offset:], 0x800)
		p = binary.LittleEndian.AppendUint32(p[:len(p)-tail], 0x40)
		p = append(p, make([]byte, 13)...)
		return binary.LittleEndian.AppendUint32(p, 123)
	}
	feedOwnCast(t, s, opcode.SMSGSpellStart, destination(ownCastStart(s.selfGUID, 7, ownCastFlashHeal, 1500, 0), 8))
	if v := ownPlayerView(t, s, f); v.Casting == nil || v.Casting.TargetGuid != 0 || v.GetGcdRemainingMs() != 1500 {
		t.Fatal("valid destination START", v)
	}
	feedOwnCast(t, s, opcode.SMSGSpellGo, destination(ownCastGo(s.selfGUID, 7, ownCastFlashHeal), 4))
	if v := ownPlayerView(t, s, f); v.Casting != nil {
		t.Fatal("valid destination GO", v)
	}
}
