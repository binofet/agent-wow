package modrt

import (
	"time"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

// A policy may ask to decide less often while it judges nothing is going on,
// by giving its decision feed an interval:
//
//	observe = { encounter = { everyMs = 1000 } }
//
// The host keeps its 250 ms tick. On a tick before the interval has passed
// it skips the whole cycle (no reads, no decision) unless something wakes
// the policy, in which case it observes and decides on that tick as usual.
// When to ask for an interval, and when to return to every tick, is the
// policy's decision; the host only obeys. Its encounter lease is renewed only
// by decisions, so it lapses on a body that decides less than once a second:
// a policy holding a movement override or a hostile action should not ask.
//
// What wakes a policy early:
//   - one of the server packets below, published to any module since the
//     policy's last cycle began;
//   - an event queued for Lua (an operator command, an action receipt) or a
//     press whose outcome is not yet settled;
//   - a faulted policy, a new policy revision or a replaced VM.
//
// The packets are those that mean the body, its party or its owner may need
// an answer: combat, threat, casts and their results, auras, chat, the party,
// death, resurrection and summons, loot and trade, map transfers, the pet and
// the spellbook. Movement and object updates are not among them; a policy
// that must watch them should not ask for an interval.
var policyWakeOpcodes = func() map[uint16]bool {
	set := map[uint16]bool{}
	for _, op := range []uint16{
		// Combat and threat.
		opcode.SMSGAttackstart, opcode.SMSGAttackstop, opcode.SMSGAttackerstateupdate, opcode.SMSGAIReaction,
		opcode.SMSGSpellnonmeleedamagelog, opcode.SMSGSpellheallog, opcode.SMSGPeriodicauralog, opcode.SMSGSpelllogmiss,
		opcode.SMSGSpellenergizelog, opcode.SMSGSpelldispellog, opcode.SMSGSpellinstakilllog, opcode.SMSGPartykilllog,
		opcode.SMSGEnvironmentalDamageLog, opcode.SMSGProcresist, opcode.SMSGResistlog, opcode.SMSGSpellordamageImmune,
		opcode.SMSGDispelFailed, opcode.SMSGThreatUpdate, opcode.SMSGHighestThreatUpdate, opcode.SMSGThreatRemove,
		opcode.SMSGThreatClear, opcode.SMSGCancelCombat, opcode.SMSGBreakTarget, opcode.SMSGClearTarget,
		// Casts, their results and cooldowns.
		opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGCastFailed, opcode.SMSGSpellFailure,
		opcode.SMSGSpellFailedOther, opcode.SMSGSpellCooldown, opcode.SMSGCooldownEvent, opcode.SMSGItemCooldown,
		// Auras.
		opcode.SMSGAuraUpdate, opcode.SMSGAuraUpdateAll,
		// Owner, chat and party.
		opcode.SMSGMessagechat, opcode.SMSGGMMessagechat, opcode.SMSGTextEmote, opcode.SMSGGroupList,
		opcode.SMSGGroupInvite, opcode.SMSGPartyCommandResult, opcode.SMSGPartyMemberStats, opcode.SMSGPartyMemberStatsFull,
		opcode.SMSGDuelRequested,
		// Death, resurrection and summons.
		opcode.SMSGResurrectRequest, opcode.SMSGSummonRequest, opcode.SMSGDeathReleaseLoc, opcode.SMSGCorpseReclaimDelay,
		// Loot and trade.
		opcode.SMSGLootResponse, opcode.SMSGLootStartRoll, opcode.SMSGLootRoll, opcode.SMSGLootRollWon,
		opcode.SMSGLootAllPassed, opcode.SMSGTradeStatus,
		// Map transfers.
		opcode.SMSGTransferPending, opcode.SMSGNewWorld,
		// Pet and spellbook.
		opcode.SMSGPetSpells, opcode.SMSGPetActionFeedback, opcode.SMSGLearnedSpell, opcode.SMSGRemovedSpell,
		opcode.SMSGSupercededSpell, opcode.SMSGInitialSpells, opcode.SMSGLevelupInfo,
	} {
		set[op] = true
	}
	return set
}()

// noteWakePacket counts a server packet that wakes an idle policy.
func (m *Manager) noteWakePacket(op uint16) {
	if policyWakeOpcodes[op] {
		m.policyWakes.Add(1)
	}
}

// idleSkip reports whether this tick's cycle may be skipped: the policy
// declared a decision interval that has not passed, and nothing woke it.
func (p *SessionPolicy) idleSkip(phase string, now time.Time) bool {
	status := p.vm.Status()
	if p.feedRates.due(phase, status.Revision, status.Epoch, now) {
		return false
	}
	if status.Fault != "" || status.Buffered > 0 || status.Pending > 0 || p.dispatchAwaiting.Load() > 0 {
		return false
	}
	return p.manager.policyWakes.Load() == p.wakeSeen.Load()
}
