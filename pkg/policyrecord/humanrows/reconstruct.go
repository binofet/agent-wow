package humanrows

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	buddyworld "github.com/agent-wow/agent-wow/modules/buddy-world"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/auraupdate"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/policyrecord"
)

// PlayerInfo summarises one player seen in a capture, to choose a subject.
type PlayerInfo struct {
	GUID     uint64
	Name     string
	Class    uint8
	Moves    int // movement packets from this player's client
	Casts    int // non-triggered casts started or launched
	Observer bool
}

// Players lists the players whose movement or casts appear in the capture.
func Players(capture string) ([]PlayerInfo, error) {
	players := map[uint64]*PlayerInfo{}
	get := func(guid uint64) *PlayerInfo {
		if players[guid] == nil {
			players[guid] = &PlayerInfo{GUID: guid}
		}
		return players[guid]
	}
	header, err := readCapture(capture, func(_ captureHeader, _ time.Time, p capturePacket) error {
		if p.Direction != "server" {
			return nil
		}
		switch {
		case p.Opcode == opcode.SMSGNameQueryResponse:
			if guid, name, class, ok := decodeName(p.Payload); ok && playerGUID(guid) {
				info := get(guid)
				info.Name, info.Class = name, class
			}
		case p.Opcode == opcode.SMSGSpellStart || p.Opcode == opcode.SMSGSpellGo:
			if cast, ok := decodeCastHeader(p.Payload); ok && playerGUID(cast.caster) && cast.flags&castFlagPending == 0 {
				get(cast.caster).Casts++
			}
		case observercapture.MovementOpcode(p.Opcode):
			if guid, _ := movementinfo.CanonicalMover(p.Payload); playerGUID(guid) {
				get(guid).Moves++
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	observer, _ := strconv.ParseUint(header.Character.GUID, 10, 64)
	out := make([]PlayerInfo, 0, len(players))
	for _, info := range players {
		info.Observer = info.GUID == observer
		if info.Observer && info.Name == "" {
			info.Name = header.Character.Name
		}
		out = append(out, *info)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GUID < out[j].GUID })
	return out, nil
}

// Options selects the subject and the output.
type Options struct {
	Subject uint64 // player GUID to reconstruct; required
	TickMs  int    // 0 uses 250
	// ViewYards bounds the creatures listed around the subject; 0 uses 100.
	// An observer is told about creatures several rooms away. Players are
	// always listed. The row says its unit list is not complete.
	ViewYards float64
	// Source labels the rows. Empty means "human"; a body known to be driven
	// by a script is labelled as such (for example "lua:unknown").
	Source string
	Record policyrecord.Options
}

// Result counts what was written.
type Result struct {
	Observer    uint64
	Episodes    int
	Rows        uint64
	Presses     uint64
	HiddenTicks uint64 // ticks with the subject out of the observer's view
	Packets     uint64
	Malformed   uint64
}

type press struct {
	id     string
	button policyrecord.Button
	target uint64
	self   bool
}

type auraSlot struct {
	slot auraupdate.Slot
	at   time.Time
}

type casting struct {
	spell  uint32
	target uint64
	end    time.Time
}

type rebuild struct {
	opts     Options
	tick     time.Duration
	observer uint64
	world    *buddyworld.Service
	now      time.Time
	recorder *policyrecord.Recorder
	result   Result

	spells    []uint32 // every spell the subject was seen to cast, ascending
	episode   uint64   // world visit revision of the open episode
	start     time.Time
	next      time.Time
	tickIndex uint64
	units     *policyrecord.UnitSlots
	spellSlot *policyrecord.SpellSlots
	hidden    uint64
	hiddenAt  uint64

	queue       []press
	pending     map[uint32]string // spell -> action id of its unresolved cast
	serial      uint64
	last        *policyrecord.Last
	issued      map[string]policyrecord.Last
	jumped      bool
	prevFace    *float64
	prevTgt     uint64
	auras       map[uint64]map[uint8]auraSlot
	casts       map[uint64]casting
	selfPos     *[3]float64 // observer's own pose from its written movement
	settleLater map[string]deferred
	omitted     int // units seen this tick with no free slot
	held        *heldRow
	alive       *bool
}

// Reconstruct replays the capture through the world decoder and writes one
// row per tick with the subject as the body.
func Reconstruct(capture string, opts Options) (Result, error) {
	if !playerGUID(opts.Subject) {
		return Result{}, errors.New("a subject player GUID is required")
	}
	if opts.TickMs <= 0 {
		opts.TickMs = 250
	}
	if opts.ViewYards <= 0 {
		opts.ViewYards = 100
	}
	if opts.Source == "" {
		opts.Source = "human"
	}
	r := &rebuild{opts: opts, tick: time.Duration(opts.TickMs) * time.Millisecond, pending: map[uint32]string{},
		issued: map[string]policyrecord.Last{}, settleLater: map[string]deferred{}, auras: map[uint64]map[uint8]auraSlot{}, casts: map[uint64]casting{}}

	// Pass 1: the subject's spellbook is private, so the episode spell table
	// is the set of spells the capture shows the subject casting.
	seen := map[uint32]bool{}
	header, err := readCapture(capture, func(_ captureHeader, _ time.Time, p capturePacket) error {
		if p.Direction == "server" && (p.Opcode == opcode.SMSGSpellStart || p.Opcode == opcode.SMSGSpellGo) {
			if cast, ok := decodeCastHeader(p.Payload); ok && cast.caster == opts.Subject && cast.flags&castFlagPending == 0 && !seen[cast.spell] {
				seen[cast.spell] = true
				r.spells = append(r.spells, cast.spell)
			}
		}
		return nil
	})
	if err != nil {
		return Result{}, err
	}
	r.observer, _ = strconv.ParseUint(header.Character.GUID, 10, 64)
	if r.observer == 0 || r.observer == opts.Subject {
		return Result{}, errors.New("the subject must be a player other than the capture's own character")
	}
	r.result.Observer = r.observer
	r.world = buddyworld.NewReplayService(r.observer, opts.Subject, func() time.Time { return r.now })
	record := opts.Record
	record.Block, record.Raw = true, false
	if r.recorder, err = policyrecord.Open(record, strconv.FormatUint(opts.Subject, 10)); err != nil {
		return Result{}, err
	}
	_, err = readCapture(capture, func(header captureHeader, at time.Time, p capturePacket) error {
		if r.recorder.Stopped() {
			return errors.New("recording stopped (byte budget or write error)")
		}
		for r.episode != 0 && !r.next.After(at) {
			r.emit(header)
		}
		r.now = at
		r.result.Packets++
		if p.Direction != "server" {
			// The observer's own written movement is its current pose.
			if info, ok := movementinfo.OwnFrame(p.Payload, r.observer); ok {
				r.selfPos = &[3]float64{float64(info.X), float64(info.Y), float64(info.Z)}
			}
			return nil
		}
		r.observe(p)
		if _, err := r.world.OnPacket(context.Background(), &modv1.WorldPacket{Opcode: p.Opcode, Payload: p.Payload}); err != nil {
			r.result.Malformed++
		}
		if p.Opcode == opcode.SMSGLoginVerifyWorld || p.Opcode == opcode.SMSGNewWorld {
			r.begin(header, at)
		}
		return nil
	})
	r.flushHidden()
	r.recorder.Close("capture_end")
	return r.result, err
}

// begin starts an episode at each world entry of the observer.
func (r *rebuild) begin(header captureHeader, at time.Time) {
	r.flushHidden()
	snapshot, err := r.world.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	if err != nil || snapshot.GetVisitRevision() == 0 {
		return
	}
	r.episode, r.start, r.next, r.tickIndex = snapshot.GetVisitRevision(), at, at.Add(r.tick), 0
	r.units, r.spellSlot = policyrecord.NewUnitSlots(policyrecord.DefaultUnitSlots), policyrecord.NewSpellSlots()
	r.queue, r.pending, r.last, r.issued = nil, map[uint32]string{}, nil, map[string]policyrecord.Last{}
	r.prevFace, r.prevTgt, r.jumped, r.held, r.alive = nil, 0, false, nil, nil
	r.auras, r.casts = map[uint64]map[uint8]auraSlot{}, map[uint64]casting{}
	r.result.Episodes++
	subject := strconv.FormatUint(r.opts.Subject, 10)
	visit := strconv.FormatUint(r.episode, 10)
	r.recorder.Begin(policyrecord.Header{Episode: fmt.Sprintf("%s-%s-%s-%d", subject, header.SessionID, visit, at.UnixMilli()),
		BodyGUID: subject, SessionID: header.SessionID, VisitID: visit, Game: policyrecord.GameWotLK, TickMs: r.opts.TickMs,
		StartedUnixMs: at.UnixMilli(), Source: r.opts.Source, Producer: "policyrec/reconstruct", ObserverGUID: header.Character.GUID,
		UnitSlots: policyrecord.DefaultUnitSlots})
	r.units.Assign(0, r.opts.Subject, 0)
	r.spellSlot.AssignSorted(0, r.spells)
	for _, slot := range append(r.units.Drain(), r.spellSlot.Drain()...) {
		r.recorder.Write(slot)
	}
}

func (r *rebuild) newPress(button policyrecord.Button, target uint64) string {
	r.serial++
	id := "h" + strconv.FormatUint(r.serial, 10)
	r.queue = append(r.queue, press{id: id, button: button, target: target, self: target == r.opts.Subject})
	return id
}

func (r *rebuild) outcome(id, status string, reason map[string]any) {
	if id == "" || r.episode == 0 {
		return
	}
	// A press whose row was never written (the subject left view first) has
	// nothing to join to.
	issued, ok := r.issued[id]
	if !ok {
		return
	}
	r.recorder.Write(policyrecord.Outcome{T: "outcome", Tick: r.tickIndex, ActionID: id, Status: status, Reason: reason})
	issued.Status, issued.Reason = status, nil
	if reason != nil {
		issued.Reason = reason
	}
	r.last = &issued
	delete(r.issued, id)
}

// observe turns the packets that reveal the subject's inputs into presses
// and outcomes, and tracks casts and auras for every unit.
func (r *rebuild) observe(p capturePacket) {
	subject := r.opts.Subject
	switch p.Opcode {
	case opcode.SMSGSpellStart, opcode.SMSGSpellGo:
		cast, ok := decodeCastHeader(p.Payload)
		if !ok {
			return
		}
		var target uint64
		if event := buddyworld.DecodeCombatEvent(p.Opcode, p.Payload, r.observer); event != nil && !event.GetMalformed() {
			target = event.GetTargetGuid()
		}
		if p.Opcode == opcode.SMSGSpellStart {
			r.casts[cast.caster] = casting{spell: cast.spell, target: target, end: r.now.Add(time.Duration(cast.timer) * time.Millisecond)}
		} else if current, ok := r.casts[cast.caster]; ok && current.spell == cast.spell {
			delete(r.casts, cast.caster)
		}
		if cast.caster != subject || r.episode == 0 {
			return
		}
		if p.Opcode == opcode.SMSGSpellStart {
			if cast.flags&castFlagPending == 0 {
				r.pending[cast.spell] = r.newPress(r.spellButton(cast.spell), target)
			}
			return
		}
		id, started := r.pending[cast.spell]
		if !started {
			if cast.flags&castFlagPending != 0 {
				return // a proc or periodic tick, not a press
			}
			id = r.newPress(r.spellButton(cast.spell), target)
		}
		delete(r.pending, cast.spell)
		r.settleWhenIssued(id, "accepted", map[string]any{"phase": "server_cast_go"})
	case opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther:
		event := buddyworld.DecodeCombatEvent(p.Opcode, p.Payload, r.observer)
		if event == nil || event.GetMalformed() {
			return
		}
		if current, ok := r.casts[event.GetSourceGuid()]; ok && current.spell == event.GetSpellId() {
			delete(r.casts, event.GetSourceGuid())
		}
		if event.GetSourceGuid() != subject {
			return
		}
		if id, ok := r.pending[event.GetSpellId()]; ok {
			delete(r.pending, event.GetSpellId())
			r.settleWhenIssued(id, "failed", map[string]any{"server_failure": event.GetResult()})
		}
	case opcode.SMSGAttackstart, opcode.SMSGAttackstop:
		attacker, victim, ok := decodeAttack(p.Opcode, p.Payload)
		if !ok || attacker != subject || r.episode == 0 {
			return
		}
		kind := "attack"
		if p.Opcode == opcode.SMSGAttackstop {
			kind, victim = "stop_attack", 0
		}
		r.settleWhenIssued(r.newPress(policyrecord.Button{Kind: kind}, victim), "accepted", map[string]any{"phase": "server_" + kind})
	case opcode.SMSGAuraUpdate, opcode.SMSGAuraUpdateAll:
		all := p.Opcode == opcode.SMSGAuraUpdateAll
		target, slots, err := auraupdate.Decode(p.Payload, all)
		if err != nil {
			return
		}
		if all || r.auras[target] == nil {
			r.auras[target] = map[uint8]auraSlot{}
		}
		for _, slot := range slots {
			if slot.SpellID == 0 {
				delete(r.auras[target], slot.Index)
			} else {
				r.auras[target][slot.Index] = auraSlot{slot: slot, at: r.now}
			}
		}
	case opcode.SMSGPartykilllog:
		if event := buddyworld.DecodeCombatEvent(p.Opcode, p.Payload, r.observer); event != nil && !event.GetMalformed() &&
			event.GetSourceGuid() == subject && r.episode != 0 {
			r.recorder.Write(policyrecord.Signal{T: "signal", Tick: r.tickIndex, Kind: "kill", Slot: r.lookup(event.GetTargetGuid())})
		}
	case opcode.SMSGUpdateWorldState:
		// Battleground scores and flag states arrive as world states.
		if len(p.Payload) >= 8 && r.episode != 0 {
			r.recorder.Write(policyrecord.Signal{T: "signal", Tick: r.tickIndex, Kind: "world_state",
				ID: binary.LittleEndian.Uint32(p.Payload), Value: int64(binary.LittleEndian.Uint32(p.Payload[4:]))})
		}
	case opcode.MSGMoveJump:
		if guid, _ := movementinfo.CanonicalMover(p.Payload); guid == subject {
			r.jumped = true
		}
	}
}

// A press revealed and settled by the same packet (an instant cast) is still
// in the queue; its outcome is recorded when its row is written.
type deferred struct {
	status string
	reason map[string]any
}

func (r *rebuild) settleWhenIssued(id, status string, reason map[string]any) {
	for _, queued := range r.queue {
		if queued.id == id {
			r.settleLater[id] = deferred{status, reason}
			return
		}
	}
	r.outcome(id, status, reason)
}

func (r *rebuild) spellButton(spell uint32) policyrecord.Button {
	button := policyrecord.Button{Kind: "spell", ID: spell}
	if slot, ok := r.spellSlot.Lookup(spell); ok {
		button.Slot = &slot
	}
	return button
}

func (r *rebuild) flushHidden() {
	if r.hidden != 0 && r.episode != 0 {
		r.recorder.Write(policyrecord.Gap{T: "gap", FromTick: r.hiddenAt, ToTick: r.tickIndex, Reason: "subject_not_visible", Dropped: r.hidden})
	}
	r.hidden = 0
}

func ptr[T any](v T) *T { return &v }

func round(v float64) float64 { return math.Round(v*1000) / 1000 }

func (r *rebuild) slot(guid uint64, tMs int64) *int {
	if guid == 0 {
		return nil
	}
	if slot, ok := r.units.Assign(r.tickIndex, guid, tMs); ok {
		return &slot
	}
	r.omitted++
	return nil
}

func (r *rebuild) lookup(guid uint64) *int {
	if slot, ok := r.units.Lookup(guid); ok && guid != 0 {
		return &slot
	}
	return nil
}

func (r *rebuild) auraList(guid uint64, at time.Time) *[]policyrecord.Aura {
	slots := r.auras[guid]
	if slots == nil {
		return nil
	}
	indexes := make([]int, 0, len(slots))
	for index := range slots {
		indexes = append(indexes, int(index))
	}
	sort.Ints(indexes)
	out := make([]policyrecord.Aura, 0, len(slots))
	for _, index := range indexes {
		held := slots[uint8(index)]
		aura := policyrecord.Aura{Spell: held.slot.SpellID, Caster: r.lookup(held.slot.CasterGUID), Positive: ptr(held.slot.Positive())}
		if held.slot.HasDuration() {
			elapsed := at.Sub(held.at).Milliseconds()
			remaining := int64(held.slot.RemainingMS) - elapsed
			if remaining < 0 {
				remaining = 0
			}
			aura.RemainingMs = ptr(uint32(remaining))
		}
		out = append(out, aura)
	}
	return &out
}

func (r *rebuild) castOf(guid uint64, at time.Time) *policyrecord.Cast {
	current, ok := r.casts[guid]
	if !ok {
		return nil
	}
	remaining := current.end.Sub(at).Milliseconds()
	if remaining < -1000 {
		delete(r.casts, guid) // its launch or failure was never observed
		return nil
	}
	if remaining < 0 {
		remaining = 0
	}
	return &policyrecord.Cast{Spell: current.spell, RemainingMs: ptr(uint32(remaining)), Target: r.lookup(current.target)}
}

func (r *rebuild) player(slot int, p *worldv1.PlayerState, origin *[3]float64, at time.Time) policyrecord.Unit {
	u := policyrecord.Unit{Slot: slot}
	if p.GetClassKnown() {
		u.Class = ptr(p.GetClassId())
	}
	if p.GetRaceKnown() {
		u.Race = ptr(p.GetRaceId())
	}
	if p.GetLevelKnown() {
		u.Level = ptr(p.GetLevel())
	}
	if p.GetHealthKnown() {
		u.HP, u.HPMax = ptr(p.GetHealth()), ptr(p.GetMaxHealth())
	}
	if p.GetPowerKnown() {
		u.PowerType, u.Power, u.PowerMax = ptr(p.GetPowerType()), ptr(p.GetPower()), ptr(p.GetMaxPower())
	}
	if p.GetAliveKnown() {
		u.Alive = ptr(p.GetAlive())
	}
	if p.GetPositionKnown() {
		u.Pos = &[3]float64{round(float64(p.GetX())), round(float64(p.GetY())), round(float64(p.GetZ()))}
		u.Facing, u.PosAgeMs = ptr(round(float64(p.GetOrientation()))), ptr(p.GetPositionAgeMs())
	}
	if p.GetMovementFlagsKnown() {
		u.Moving = ptr(p.GetMovementFlags()&0xf != 0)
		u.Swimming = ptr(p.GetMovementFlags()&0x200000 != 0)
	}
	if p.GetUnitFlagsKnown() {
		u.InCombat = ptr(p.GetUnitFlags()&0x80000 != 0)
	}
	if p.GetTargetKnown() {
		u.Target = r.lookup(p.GetTargetGuid())
	}
	if p.GetCombatReachKnown() {
		u.Reach = ptr(float64(p.GetCombatReach()))
	}
	u.Auras = r.auraList(p.GetGuid(), at)
	u.Casting = r.castOf(p.GetGuid(), at)
	if slot != 0 {
		u.Rel, u.Dist = relative(origin, u.Pos)
	}
	return u
}

func relative(from, to *[3]float64) (*[3]float64, *float64) {
	if from == nil || to == nil {
		return nil, nil
	}
	rel := [3]float64{round(to[0] - from[0]), round(to[1] - from[1]), round(to[2] - from[2])}
	return &rel, ptr(round(math.Sqrt(rel[0]*rel[0] + rel[1]*rel[1] + rel[2]*rel[2])))
}

func (r *rebuild) creature(slot int, c *worldv1.CreatureState, origin *[3]float64, at time.Time) policyrecord.Unit {
	u := policyrecord.Unit{Slot: slot, Kind: "creature", Entry: ptr(c.GetEntry())}
	if c.GetLevelKnown() {
		u.Level = ptr(c.GetLevel())
	}
	if c.GetHealthKnown() {
		u.HP, u.HPMax = ptr(c.GetHealth()), ptr(c.GetMaxHealth())
	}
	if c.GetAliveKnown() {
		u.Alive = ptr(c.GetAlive())
	}
	if c.GetPositionKnown() {
		u.Pos = &[3]float64{round(float64(c.GetX())), round(float64(c.GetY())), round(float64(c.GetZ()))}
		u.Facing, u.PosAgeMs = ptr(round(float64(c.GetOrientation()))), ptr(c.GetPositionAgeMs())
	}
	u.Rel, u.Dist = relative(origin, u.Pos)
	if c.GetMovementFlagsKnown() {
		u.Moving = ptr(c.GetMovementFlags() != 0 || c.GetTrajectory().GetKnown())
	}
	if c.GetTargetKnown() {
		u.Target = r.lookup(c.GetTargetGuid())
	}
	if c.GetAttackVictimKnown() {
		u.Attacking, u.AttackAgeMs = r.lookup(c.GetAttackVictimGuid()), ptr(c.GetAttackAgeMs())
	}
	if cast := c.GetActiveCast(); cast.GetSpellId() != 0 {
		u.Casting = &policyrecord.Cast{Spell: cast.GetSpellId(), RemainingMs: ptr(cast.GetRemainingMs()), Target: r.lookup(cast.GetTargetGuid())}
	}
	u.Auras = r.auraList(c.GetGuid(), at)
	if c.GetUnitFlagsKnown() {
		// Build-12340 unit flags that forbid an attack; not faction hostility.
		u.Attackable = ptr(c.GetUnitFlags()&(0x2|0x100|0x2000000) == 0)
	}
	if c.GetCombatReachKnown() {
		u.Reach = ptr(float64(c.GetCombatReach()))
	}
	return u
}

// emit writes the row for the tick ending at r.next.
func (r *rebuild) emit(header captureHeader) {
	at := r.next
	r.next = r.next.Add(r.tick)
	r.tickIndex++
	r.now = at
	snapshot, err := r.world.Snapshot(context.Background(), &worldv1.SnapshotRequest{})
	subject := snapshot.GetOwner()
	if err != nil || !subject.GetPresent() || !subject.GetPositionKnown() {
		if r.hidden == 0 {
			r.hiddenAt = r.tickIndex
		}
		r.hidden++
		r.result.HiddenTicks++
		// The open row cannot be completed: what the subject did is unseen.
		r.queue, r.jumped, r.prevFace, r.held = nil, false, nil, nil
		r.settleLater = map[string]deferred{}
		return
	}
	r.flushHidden()
	tMs := at.Sub(r.start).Milliseconds()
	o := &policyrecord.Observation{Tick: r.tickIndex, TMs: tMs, Units: []policyrecord.Unit{}, Spells: []policyrecord.Spell{}, Zones: []policyrecord.Zone{}}
	if subject.GetMapKnown() {
		o.Map = ptr(subject.GetMapId())
	}

	// First-sight order: the observer, other players by GUID, then creatures.
	observer := snapshot.GetSelf()
	others := append([]*worldv1.PlayerState(nil), snapshot.GetNearbyPlayers()...)
	sort.Slice(others, func(i, j int) bool { return others[i].GetGuid() < others[j].GetGuid() })
	creatures := append([]*worldv1.CreatureState(nil), snapshot.GetNearbyCreatures()...)
	if target := snapshot.GetOwnerTarget(); target.GetPresent() {
		found := false
		for _, c := range creatures {
			found = found || c.GetGuid() == target.GetGuid()
		}
		if !found {
			creatures = append(creatures, target)
		}
	}
	sort.Slice(creatures, func(i, j int) bool { return creatures[i].GetGuid() < creatures[j].GetGuid() })
	if observer.GetPresent() {
		r.slot(observer.GetGuid(), tMs)
	}
	for _, p := range others {
		if p.GetPresent() {
			r.slot(p.GetGuid(), tMs)
		}
	}
	r.omitted = 0
	if subject.GetPositionKnown() {
		near := creatures[:0]
		for _, c := range creatures {
			dx, dy, dz := float64(c.GetX()-subject.GetX()), float64(c.GetY()-subject.GetY()), float64(c.GetZ()-subject.GetZ())
			if c.GetGuid() == subject.GetTargetGuid() || c.GetPositionKnown() && math.Sqrt(dx*dx+dy*dy+dz*dz) <= r.opts.ViewYards {
				near = append(near, c)
			}
		}
		creatures = near
	}
	for _, c := range creatures {
		if c.GetPresent() {
			r.slot(c.GetGuid(), tMs)
		}
	}
	r.units.Assign(r.tickIndex, r.opts.Subject, tMs)
	// The previous row is still held and is written below. It may name any
	// slot that was live when its tick started, so slots taken now are
	// written before it and slots released now after it.
	assigned := r.units.Drain()
	r.units.Sweep(r.tickIndex, tMs)
	released := r.units.Drain()

	o.Self = r.player(0, subject, nil, at)
	origin := o.Self.Pos
	// The keys held, and the turn made, during the interval that just ended.
	var interval *policyrecord.Keys
	if subject.GetMovementFlagsKnown() {
		flags := subject.GetMovementFlags()
		keys := &policyrecord.Keys{Jump: r.jumped}
		if flags&0x1 != 0 {
			keys.Fwd = 1
		} else if flags&0x2 != 0 {
			keys.Fwd = -1
		}
		if flags&0x4 != 0 {
			keys.Strafe = -1
		} else if flags&0x8 != 0 {
			keys.Strafe = 1
		}
		if r.prevFace != nil && o.Self.Facing != nil {
			keys.Turn = round(math.Remainder(*o.Self.Facing-*r.prevFace, 2*math.Pi))
		}
		interval = keys
	}
	// What the body is holding as this tick starts is an input to it.
	o.Self.Keys = interval
	r.prevFace, r.jumped = o.Self.Facing, false
	if alive := o.Self.Alive; alive != nil {
		if r.alive != nil && *r.alive != *alive {
			kind := "death"
			if *alive {
				kind = "revive"
			}
			r.recorder.Write(policyrecord.Signal{T: "signal", Tick: r.tickIndex, Kind: kind, Slot: ptr(0)})
		}
		r.alive = alive
	}
	if observer.GetPresent() {
		if slot := r.lookup(observer.GetGuid()); slot != nil {
			u := r.player(*slot, observer, origin, at)
			u.Kind = "party"
			if r.selfPos != nil {
				// The observer's written pose is fresher than its server echo.
				u.Pos = r.selfPos
				u.Rel, u.Dist = relative(origin, u.Pos)
			}
			o.Known.ObserverDist = u.Dist
			o.Units = append(o.Units, u)
		}
	}
	for _, p := range others {
		if slot := r.lookup(p.GetGuid()); slot != nil && p.GetPresent() {
			u := r.player(*slot, p, origin, at)
			u.Kind = "player"
			o.Units = append(o.Units, u)
		}
	}
	for _, c := range creatures {
		if slot := r.lookup(c.GetGuid()); slot != nil && c.GetPresent() {
			o.Units = append(o.Units, r.creature(*slot, c, origin, at))
		}
	}
	sort.Slice(o.Units, func(i, j int) bool { return o.Units[i].Slot < o.Units[j].Slot })
	for _, spell := range r.spells {
		slot, _ := r.spellSlot.Lookup(spell)
		o.Spells = append(o.Spells, policyrecord.Spell{Slot: slot, ID: spell})
	}
	for _, effect := range snapshot.GetGroundEffects() {
		zone := policyrecord.Zone{Spell: effect.GetSpellId(), Caster: r.lookup(effect.GetCasterGuid()), Radius: float64(effect.GetRadiusYards()),
			Pos: [3]float64{float64(effect.GetX()), float64(effect.GetY()), float64(effect.GetZ())}}
		zone.Rel, _ = relative(origin, &zone.Pos)
		if first := int64(effect.GetFirstObservedAtUnixMs()); first != 0 && at.UnixMilli() >= first {
			zone.AgeMs = ptr(uint64(at.UnixMilli() - first))
		}
		o.Zones = append(o.Zones, zone)
	}
	o.Last = r.last
	o.Known = policyrecord.Known{UnitsComplete: ptr(false), Spellbook: "partial", Zones: ptr(snapshot.GetGroundEffectsSupported() && !snapshot.GetGroundEffectsOverflow()),
		UnitsOmitted: r.omitted, Viewpoint: "observer", ObserverDist: o.Known.ObserverDist}

	for _, slot := range append(assigned, r.spellSlot.Drain()...) {
		r.recorder.Write(slot)
	}
	// Ordering rule: a row's observation is the world at the start of its
	// tick, and its action is what the subject was seen to do during the tick.
	// So the observation built now completes the previous row and opens the
	// next; no effect of a press can appear in the observation it is paired
	// with.
	if held := r.held; held != nil {
		r.finish(held, interval, subject)
	}
	for _, slot := range released {
		r.recorder.Write(slot)
	}
	r.held = &heldRow{obs: o, unixMs: at.UnixMilli()}
	if subject.GetTargetKnown() {
		r.held.target, r.held.targetKnown = subject.GetTargetGuid(), true
	}
}

type heldRow struct {
	obs         *policyrecord.Observation
	unixMs      int64
	target      uint64
	targetKnown bool
}

// finish writes the row whose tick has just ended.
func (r *rebuild) finish(held *heldRow, keys *policyrecord.Keys, subject *worldv1.PlayerState) {
	action := policyrecord.Action{Button: policyrecord.Button{Kind: "none"}, Target: policyrecord.Target{Kind: "keep"}, Move: policyrecord.Move{Keys: keys}}
	row := &policyrecord.Row{T: "row", Tick: held.obs.Tick, TMs: held.obs.TMs, UnixMs: held.unixMs, Source: r.opts.Source, Obs: held.obs,
		Estimated: []string{"act.button"}}
	var settle *deferred
	if len(r.queue) != 0 {
		next := r.queue[0]
		r.queue = r.queue[1:]
		action.Button, row.ActionID = next.button, next.id
		switch {
		case next.self:
			action.Target = policyrecord.Target{Kind: "self"}
		case next.target != 0:
			action.Target = policyrecord.Target{Kind: "unit", Slot: r.lookup(next.target)}
		}
		r.issued[next.id] = policyrecord.Last{Tick: row.Tick, ActionID: next.id, Button: next.button.Kind}
		r.result.Presses++
		if later, ok := r.settleLater[next.id]; ok {
			settle = &later
			delete(r.settleLater, next.id)
		}
	} else if target := subject.GetTargetGuid(); subject.GetTargetKnown() && held.targetKnown && target != held.target && target != 0 {
		// A selection change with no press this tick.
		action.Target = policyrecord.Target{Kind: "unit", Slot: r.lookup(target)}
	}
	row.Act = action
	r.recorder.Write(row)
	r.result.Rows++
	if settle != nil {
		r.outcome(row.ActionID, settle.status, settle.reason)
	}
}
