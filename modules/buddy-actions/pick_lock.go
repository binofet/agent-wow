package buddyactions

import (
	"context"
	"encoding/binary"
	"fmt"
	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/gamecatalog"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	pickLockSpell      = 1804
	lockpickingSkill   = 633
	pickLockCapability = "pick_lock"
)

func (s *Service) PickLock(ctx context.Context, r *actionsv1.PickLockRequest) (*actionsv1.State, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.typedSpellPressLocked(ctx, r.GetSessionId(), s.selfGUID, pickLockSpell, r.GetTargetGuid(), pickLockCapability, nil)
}

func (s *Service) pickableChestLocked(w *worldv1.SnapshotResponse, guid uint64, maxRange float64) (position, error) {
	entry := uint32(guid >> 24 & 0xffffff)
	record, exists := gamecatalog.Default().Container(entry)
	required, pickable := gamecatalog.LockpickingRequirement(record.LockID)
	if !exists || record.Type != 3 || !pickable {
		return position{}, status.Error(codes.FailedPrecondition, "catalog does not identify a pickable chest lock")
	}
	rank := uint32(0)
	if w.SelfSkillsKnown {
		for _, skill := range w.SelfSkills {
			if skill.GetSkillId() == lockpickingSkill {
				rank = skill.GetValue()
				break
			}
		}
	}
	if rank == 0 || rank < required {
		return position{}, status.Error(codes.FailedPrecondition, fmt.Sprintf("Lockpicking %d required; observed skill %d", required, rank))
	}
	for _, chest := range w.QuestObjects {
		if chest.GetGuid() != guid {
			continue
		}
		if chest.Entry != entry || !chest.Present || !chest.TypeKnown || chest.GameObjectType != 3 ||
			!chest.MapKnown || chest.MapId != s.posMap || !chest.PositionKnown ||
			!chest.FlagsKnown || chest.Flags != 2 || !chest.StateKnown || chest.State != 1 {
			break
		}
		pos := position{chest.X, chest.Y, chest.Z, chest.Orientation}
		if !finite(pos) || maxRange <= 0 || distance(s.pos, pos) > maxRange {
			return position{}, status.Error(codes.FailedPrecondition, "move within Pick Lock range of the chest")
		}
		return pos, nil
	}
	return position{}, status.Error(codes.FailedPrecondition, "exact ready locked chest is not observed")
}

func (s *Service) pickLockAwaitingLootLocked() *supportAttempt {
	op := s.supportOp
	if op != nil && op.view.Capability == pickLockCapability &&
		(op.view.Phase == "waiting_server" || op.view.Phase == "server_cast_go_effect_unverified") {
		return op
	}
	return nil
}

func (s *Service) observePickLockLootLocked(p []byte) {
	op := s.pickLockAwaitingLootLocked()
	if op == nil || !op.view.TransportWritten ||
		!s.now().Before(op.until) || len(p) < 14 || p[8] != 6 || len(p) != 14+int(p[13])*22 ||
		binary.LittleEndian.Uint64(p) != op.view.TargetGuid {
		return
	}
	op.view.EffectObserved = true
	op.view.Phase = "confirmed_loot_window"
	if s.pendingSpell == op.view.SpellId && s.castCount == op.count {
		s.state.CastPending = false
		s.pendingSpell, s.pendingTarget = 0, 0
	}
}
