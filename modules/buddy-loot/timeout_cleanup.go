package buddyloot

import (
	"context"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"sort"
	"time"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	lootv1 "github.com/agent-wow/agent-wow/modules/buddy-loot/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const maxRetiredLootSources = 128

type ordinaryLootCleanup struct {
	source           uint64
	timedOutPhase    string
	safeToContinue   bool
	releaseRequested bool
	releaseObserved  bool
	releaseRejected  bool
}

func (s *Service) hasUnsettledLootMutation() bool {
	return s.itemRequested && !(s.removed && s.pushed) || s.moneySent && !s.moneyCleared
}

// A timeout retires this attempt, never the user's opt-in intent. Only a
// positive source-bound cleanup authorizes trying another source. Uncertain
// items also require complete owned inventory and permanent push isolation;
// uncertain money remains blocked. An uncertain mutation is never retried.
func (s *Service) beginOrdinaryTimeout(ctx context.Context, reason string) {
	phase := s.state.Phase
	previouslyRetired := s.retired[s.pendingGUID()]
	s.cleanup = ordinaryLootCleanup{source: s.pendingGUID(), timedOutPhase: phase, safeToContinue: !s.hasUnsettledLootMutation()}
	if s.retired == nil {
		s.retired = make(map[uint64]bool)
	}
	if !s.retired[s.cleanup.source] && len(s.retired) >= maxRetiredLootSources {
		s.cleanup.safeToContinue = false
	} else {
		s.retired[s.cleanup.source] = true
	}
	s.state.Reason = reason + "_source_cleanup_pending"
	if !s.opened {
		// No OPEN or mutation was issued; no server loot window needs closing.
		s.state.Reason = "loot_unopened_timeout_source_skipped"
		s.finish(ctx)
		s.cleanup = ordinaryLootCleanup{}
		return
	}
	if phase == "waiting_release" {
		// The existing release has already consumed its single write allowance.
		s.cleanup.releaseRequested = true
		s.pauseOrdinaryCleanup(ctx)
		return
	}
	// Renew the exact opaque token before touching this character's loot UI.
	// A same-owner replacement or expired token never permits cleanup writes.
	lease := &actionsv1.InteractionLease{}
	if ctx.Err() != nil || s.token == "" || s.invoke(ctx, "buddy-actions", "acquire_interaction", &actionsv1.InteractionRequest{Owner: "loot", Token: s.token, LeaseMs: 15000}, lease) != nil || lease.Token != s.token || lease.State == nil || lease.State.InteractionOwner != "loot" || lease.State.InteractionLeaseRemainingMs < 1000 {
		s.state.Reason = "loot_timeout_cleanup_lease_unconfirmed"
		s.pauseOrdinaryCleanup(ctx)
		return
	}
	s.cleanup.releaseRequested = true // reserve before an ambiguous transport write
	s.state.Phase = "waiting_release"
	s.deadline = s.now().Add(2 * time.Second)
	if !s.write(ctx, opcode.CMSGLootRelease, guidPacket(s.cleanup.source)) {
		if s.policyWindow() && modcb.PacketWasNotDispatched(s.lastLootWriteError) {
			if !previouslyRetired {
				delete(s.retired, s.cleanup.source)
			}
			s.cleanup = ordinaryLootCleanup{}
			s.state.Phase = phase
			s.state.Reason = "release_callback_rejected_before_transport"
			return
		}
		s.state.Reason = "loot_timeout_cleanup_transport_unconfirmed"
		s.pauseOrdinaryCleanup(ctx)
	}
}

// An unanswered release is held as its own uncertain record; it does not stop
// Lua's later presses. AzerothCore answers CMSG_LOOT_RELEASE only while it still
// holds that loot GUID, and opening any loot releases the previous one first
// (Player::SendLoot), so neither later press can replay this source's loot.
const maxSupersededReleases = 128

// supersedeUncertainRelease retires an uncertain release or mutation record
// when Lua opens a different source. The same source keeps its custody.
//
// An uncertain item or money take needs no hold either: the realm handles an
// earlier take before this later open, and the open first releases the old
// loot (Player::SendLoot), so every later loot answer belongs to the new
// window. An uncertain item ID still stays in permanent push isolation.
func (s *Service) supersedeUncertainRelease(ctx context.Context, next uint64) bool {
	if s.cleanup.source == 0 {
		return true
	}
	if s.token != "" || next == s.cleanup.source || s.cleanup.releaseObserved && s.cleanup.safeToContinue {
		return false
	}
	mutation := s.hasUnsettledLootMutation()
	if mutation && s.itemRequested && !(s.removed && s.pushed) && s.index < len(s.items) {
		id := s.items[s.index].id
		if !s.unconfirmedItems[id] && len(s.unconfirmedItems) >= maxUnconfirmedLootItems {
			return false
		}
		if s.unconfirmedItems == nil {
			s.unconfirmedItems = map[uint32]bool{}
		}
		s.unconfirmedItems[id] = true
	}
	phase := "release_unconfirmed_superseded"
	s.state.Reason = "uncertain_release_superseded_by_new_open"
	if mutation {
		phase = "mutation_unconfirmed_superseded"
		s.state.Reason = "uncertain_mutation_superseded_by_new_open"
	}
	source := s.cleanup.source
	if s.exactCorpse && s.corpseRequest != nil && s.corpseRequest.request.CorpseGuid == source {
		s.finishCorpseReceipt(phase, true)
		if s.supersededReleases == nil {
			s.supersededReleases = map[uint64]*lootv1.CorpseOperation{}
		}
		if len(s.supersededReleases) < maxSupersededReleases {
			s.supersededReleases[source] = s.corpseRequest.receipt
		}
		s.exactCorpse = false
	}
	s.finish(ctx)
	s.cleanup = ordinaryLootCleanup{}
	return true
}

// pressNewRelease writes one new CMSG_LOOT_RELEASE for the source whose earlier
// release is unanswered. It is a distinct press: the earlier write is never
// replayed by Go, and the new write's own outcome is reported.
func (s *Service) pressNewRelease(ctx context.Context, source uint64) (*lootv1.CorpseOperation, error) {
	if s.cleanup.source == 0 || s.cleanup.source != source || s.cleanup.releaseObserved || s.token != "" {
		return nil, status.Error(codes.FailedPrecondition, "press_new_release names the current source whose release is unanswered")
	}
	s.cleanup.releaseRequested, s.cleanup.releaseRejected = true, false
	s.state.NewReleasesPressed++
	s.state.Reason = "new_release_pressed_for_uncertain_source"
	if !s.write(ctx, opcode.CMSGLootRelease, guidPacket(source)) {
		if modcb.PacketWasNotDispatched(s.lastLootWriteError) {
			return s.windowOperation(source), s.lastLootWriteError
		}
		s.state.Reason = "new_release_transport_unconfirmed"
	}
	return s.windowOperation(source), nil
}

func (s *Service) pauseOrdinaryCleanup(ctx context.Context) {
	s.releaseLease(ctx)
	s.state.Phase = "loot_cleanup_unconfirmed"
	if !s.cleanup.safeToContinue {
		s.state.Phase = "loot_mutation_unconfirmed"
	}
}

func (s *Service) tickOrdinaryCleanup(ctx context.Context) {
	if s.retireUnconfirmedItem(ctx) {
		return
	}
	if s.cleanup.releaseObserved && s.cleanup.safeToContinue {
		s.state.Reason = "loot_timeout_source_released_and_skipped"
		s.finish(ctx)
		s.cleanup = ordinaryLootCleanup{}
		return
	}
	if s.cleanup.releaseObserved || s.cleanup.releaseRejected || s.state.Phase != "waiting_release" || !s.now().Before(s.deadline) {
		s.pauseOrdinaryCleanup(ctx)
		if s.cleanup.releaseRejected {
			s.state.Reason = "loot_timeout_cleanup_server_unconfirmed"
		} else if !s.cleanup.safeToContinue {
			s.state.Reason = "loot_timeout_" + s.cleanup.timedOutPhase + "_mutation_unconfirmed_no_retry"
		} else if s.state.Reason != "disabled_by_request" {
			s.state.Reason = "loot_timeout_cleanup_unconfirmed_no_retry"
		}
	}
}

// Retirement belongs to this body. Projection churn and Enable(true) cannot
// replay a failed corpse. A real later living creature with that GUID is a new
// life; absence alone, an unknown health baseline or a different GUID is not.
// Probe at most one exact cached creature per idle tick, without game writes.
func (s *Service) refreshRetiredSource(ctx context.Context) bool {
	if len(s.retired) == 0 {
		return false
	}
	keys := make([]uint64, 0, len(s.retired))
	for guid := range s.retired {
		keys = append(keys, guid)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	selected := keys[0]
	for _, guid := range keys {
		if guid > s.retiredCursor {
			selected = guid
			break
		}
	}
	s.retiredCursor = selected
	w := &worldv1.SnapshotResponse{}
	if s.invoke(ctx, "buddy-world", "snapshot", &worldv1.SnapshotRequest{CreatureGuid: selected}, w) != nil || w.Self == nil || w.Self.Guid != s.selfGUID || !w.Self.Present || !w.Self.MapKnown {
		return false
	}
	c := w.RequestedCreature
	if c == nil || c.Guid != selected || !c.Present || !c.MapKnown || c.MapId != w.Self.MapId || !c.AliveKnown || !c.Alive || !c.HealthKnown || c.Health == 0 || c.MaxHealth < c.Health {
		return false
	}
	delete(s.retired, selected)
	delete(s.seen, selected)
	return true
}
