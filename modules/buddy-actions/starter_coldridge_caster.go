package buddyactions

import (
	"context"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
)

// The bound Coldridge mission supplies target and pull authority. The same
// shared Lua selector used by the other named missions chooses the exact rank.
func (s *Service) starterColdridgeCasterLocked(ctx context.Context, original *worldv1.SnapshotResponse, target *worldv1.CreatureState, aimed position) bool {
	guid := target.GetGuid()
	current := s.coldridgePracticeCurrentLocked(ctx, guid)
	if !current() {
		return false
	}
	binding := s.practiceLifecycleBindingLocked(original)
	quest := s.coldridgeGoal.questID
	selected := s.starterColdridgeSpellDecisionLocked(ctx, original, target, aimed)
	if !s.starterTaskCommandCurrentLocked(ctx, binding) || s.coldridgeGoal.questID != quest {
		return false
	}
	if !selected.valid {
		s.state.Reason = s.starterSpells.failure()
		return false
	}
	if selected.kind != "cast" {
		s.state.Reason = "Lua selected waiting"
		return false
	}
	if !s.writeStarterNamedOffenseLocked(ctx, selected.spell, guid) {
		return false
	}
	// The write owns its receipt even if its callback replaced the task. The
	// old frame must not publish a phase or pull flag into that newer task.
	if !s.starterTaskCommandCurrentLocked(ctx, binding) || s.coldridgeGoal.questID != quest {
		return false
	}
	if !s.practicePullStarted {
		s.practicePullStarted, s.practiceRoute = true, nil
		s.state.PracticePulls++
	}
	return true
}
