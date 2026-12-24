package main

import (
	"encoding/binary"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

const (
	// One snapshot interval plus the producer's 50 ms flush and local reads.
	// It lets events between two reads keep their observed spacing.
	liveCombatDelay = snapshotInterval + 100*time.Millisecond

	// A direct spell lands in the server update that launched it. A later
	// result, such as a projectile's, is not evidence about the launch packet.
	liveCombatHitWindow = 100 // ms
)

// liveCombatFeed is the bounded recent history in a WarcraftBuddy snapshot.
// Each reader keeps its own cursor, so several cameras may share one source.
type liveCombatFeed struct {
	NextSequence uint64            `json:"nextSequence"`
	Events       []liveCombatEvent `json:"events"`
}

type liveCombatEvent struct {
	Sequence   uint64 `json:"sequence"`
	AtMS       uint64 `json:"atMs"`
	Kind       string `json:"kind"`
	Source     uint64 `json:"source,string"`
	Target     uint64 `json:"target,string"`
	Spell      uint32 `json:"spell"`
	CastID     uint8  `json:"castId"`
	CastTimeMS uint32 `json:"castTimeMs"`
	Amount     uint32 `json:"amount"`
	Over       uint32 `json:"over"`
}

type liveCast struct {
	spell uint32
	id    uint8
}

// liveCombatPlayback replays observed events once, in order, a fixed delay
// after they happened. It never invents an outcome the source did not record.
type liveCombatPlayback struct {
	after   uint64
	origin  time.Time // local time of the producer clock's zero
	queue   []liveCombatEvent
	casting map[uint64]liveCast
	timer   *time.Timer
}

func newLiveCombatPlayback(feed liveCombatFeed) *liveCombatPlayback {
	p := &liveCombatPlayback{timer: time.NewTimer(time.Hour)}
	p.reset(feed)
	return p
}

// reset starts at the feed's tail. A late camera or a new map never replays
// combat from before its own scene.
func (p *liveCombatPlayback) reset(feed liveCombatFeed) {
	p.after = max(p.after, feed.NextSequence)
	p.queue = nil
	p.casting = make(map[uint64]liveCast)
	p.timer.Stop()
}

func (p *liveCombatPlayback) add(feed liveCombatFeed, now time.Time) {
	for _, event := range feed.Events {
		if event.Sequence <= p.after || event.Sequence > feed.NextSequence || event.AtMS > math.MaxInt64/uint64(time.Millisecond) {
			continue
		}
		p.after = event.Sequence
		// The least delayed read gives the best estimate of the clock offset.
		origin := now.Add(-time.Duration(event.AtMS) * time.Millisecond)
		if p.origin.IsZero() || origin.Before(p.origin) {
			p.origin = origin
		}
		p.queue = append(p.queue, event)
	}
	p.arm(now)
}

func (p *liveCombatPlayback) due(event liveCombatEvent) time.Time {
	return p.origin.Add(time.Duration(event.AtMS)*time.Millisecond + liveCombatDelay)
}

func (p *liveCombatPlayback) arm(now time.Time) {
	if len(p.queue) == 0 {
		p.timer.Stop()
		return
	}
	p.timer.Reset(max(0, p.due(p.queue[0]).Sub(now)))
}

// play writes every due event whose units are in the scene the client has.
func (p *liveCombatPlayback) play(world *worldWire, frame liveFrame, serverMS uint32, now time.Time) error {
	defer p.arm(now)
	visible := func(guid uint64) bool {
		_, ok := frame.scene[guid]
		return ok || guid != 0 && guid == frame.actor.GUID
	}
	for len(p.queue) != 0 && !p.due(p.queue[0]).After(now) {
		event := p.queue[0]
		p.queue = p.queue[1:]
		if !visible(event.Source) {
			delete(p.casting, event.Source)
			continue
		}
		cast := liveCast{event.Spell, event.CastID}
		switch event.Kind {
		case "start":
			p.casting[event.Source] = cast
			if err := world.write(opcode.SMSGSpellStart, event.spellStart()); err != nil {
				return err
			}
		case "go":
			if p.casting[event.Source] == cast {
				delete(p.casting, event.Source)
			}
			if err := world.write(opcode.SMSGSpellGo, event.spellGo(serverMS, p.directHits(event, visible))); err != nil {
				return err
			}
		case "fail":
			// The producer reports one interruption up to three times, and
			// also refused presses that never began. Stop a shown cast once.
			if open, ok := p.casting[event.Source]; !ok || open != cast {
				continue
			}
			delete(p.casting, event.Source)
			for _, op := range []uint16{opcode.SMSGSpellFailure, opcode.SMSGSpellFailedOther} {
				if err := world.write(op, event.spellFailed()); err != nil {
					return err
				}
			}
		case "melee":
			if !visible(event.Target) {
				continue
			}
			if err := world.write(opcode.SMSGAttackerstateupdate, event.swing()); err != nil {
				return err
			}
		case "hit", "heal":
			// Without an amount only the event is known, not what it did.
			if !visible(event.Target) || event.Spell == 0 || event.Amount == 0 {
				continue
			}
			op, body := uint16(opcode.SMSGSpellnonmeleedamagelog), event.spellDamage()
			if event.Kind == "heal" {
				op, body = opcode.SMSGSpellheallog, event.spellHeal()
			}
			if err := world.write(op, body); err != nil {
				return err
			}
		}
	}
	return nil
}

// directHits pairs a launch with the targets recorded for the same caster and
// spell in the same server update. Other targets remain unknown, not guessed.
func (p *liveCombatPlayback) directHits(launch liveCombatEvent, visible func(uint64) bool) []uint64 {
	var hits []uint64
	seen := make(map[uint64]bool)
	for _, event := range p.queue {
		if event.AtMS > launch.AtMS+liveCombatHitWindow || len(hits) == math.MaxUint8 {
			break
		}
		if (event.Kind == "hit" || event.Kind == "heal") && event.Source == launch.Source &&
			event.Spell == launch.Spell && !seen[event.Target] && visible(event.Target) {
			seen[event.Target] = true
			hits = append(hits, event.Target)
		}
	}
	return hits
}

func (e liveCombatEvent) spellPrefix(flags, at uint32) []byte {
	guid := packedGUID(e.Source)
	body := append(append([]byte(nil), guid...), guid...)
	body = binary.LittleEndian.AppendUint32(append(body, e.CastID), e.Spell)
	body = binary.LittleEndian.AppendUint32(body, flags)
	return binary.LittleEndian.AppendUint32(body, at)
}

// The layouts and base flags are AzerothCore's Spell::SendSpellStart and
// Spell::SendSpellGo. The source has no target block, so its mask is empty.
func (e liveCombatEvent) spellStart() []byte {
	return binary.LittleEndian.AppendUint32(e.spellPrefix(0x2, e.CastTimeMS), 0)
}

func (e liveCombatEvent) spellGo(serverMS uint32, hits []uint64) []byte {
	body := append(e.spellPrefix(0x100, serverMS), byte(len(hits)))
	for _, guid := range hits {
		body = binary.LittleEndian.AppendUint64(body, guid)
	}
	body = append(body, 0) // The source does not record misses.
	return binary.LittleEndian.AppendUint32(body, 0)
}

// Spell::cancel sends result zero. The source does not record a reason.
func (e liveCombatEvent) spellFailed() []byte {
	body := append(packedGUID(e.Source), e.CastID)
	return append(binary.LittleEndian.AppendUint32(body, e.Spell), 0)
}

func (e liveCombatEvent) spellAmount() []byte {
	body := append(packedGUID(e.Target), packedGUID(e.Source)...) // target first
	for _, word := range []uint32{e.Spell, e.Amount, e.Over} {
		body = binary.LittleEndian.AppendUint32(body, word)
	}
	return body
}

// Unit::SendSpellNonMeleeDamageLog. The amount is exact. The source does not
// say whether it was a tick, nor its school, absorb, resist, block or critical.
func (e liveCombatEvent) spellDamage() []byte {
	body := append(e.spellAmount(), 1) // The packet needs a school: physical, as for swings.
	return append(body, make([]byte, 4+4+1+1+4+4+1)...)
}

// Unit::SendHealSpellLog, ending in absorb, critical and an unused byte.
func (e liveCombatEvent) spellHeal() []byte {
	return append(e.spellAmount(), make([]byte, 4+1+1)...)
}

// Unit::SendAttackStateUpdate. Recorded damage proves a landed hit. Without
// damage the swing is real but its outcome is unknown, so none is claimed.
// The source has no school, critical, off-hand or mitigation fields.
func (e liveCombatEvent) swing() []byte {
	hitInfo, victimState := uint32(0), byte(0)
	if e.Amount != 0 {
		hitInfo, victimState = 0x2, 1 // HITINFO_AFFECTS_VICTIM, VICTIMSTATE_HIT
	}
	body := binary.LittleEndian.AppendUint32(nil, hitInfo)
	body = append(append(body, packedGUID(e.Source)...), packedGUID(e.Target)...)
	body = binary.LittleEndian.AppendUint32(body, e.Amount)
	body = append(binary.LittleEndian.AppendUint32(body, e.Over), 1)
	for _, word := range []uint32{1, math.Float32bits(float32(e.Amount)), e.Amount} { // physical
		body = binary.LittleEndian.AppendUint32(body, word)
	}
	return append(append(body, victimState), make([]byte, 8)...)
}
