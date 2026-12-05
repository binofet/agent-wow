package buddyactions

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"

	actionsv1 "github.com/agent-wow/agent-wow/modules/buddy-actions/api"
	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/behavior"
	contract "github.com/agent-wow/agent-wow/pkg/behaviorcontract"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/emptypb"
)

func combatant(p *worldv1.PlayerState) contract.Combatant {
	if p == nil {
		return contract.Combatant{}
	}
	return contract.Combatant{Guid: strconv.FormatUint(p.Guid, 10), Health: p.Health, MaxHealth: p.MaxHealth, ClassId: p.ClassId, Power: p.Power, MaxPower: p.MaxPower}
}

func (s *Service) Behavior(_ context.Context, _ *emptypb.Empty) (*actionsv1.BehaviorStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.behaviorStatusLocked(), nil
}
func (s *Service) behaviorStatusLocked() *actionsv1.BehaviorStatus {
	out := &actionsv1.BehaviorStatus{SessionId: s.sessionID, SelfGuid: s.selfGUID, LastRejectedDecision: s.behaviorRejection}
	if s.behavior != nil {
		v := s.behavior.Status()
		out.Revision = v.Revision
		out.LastGoodRevision = v.LastGoodRevision
		out.QuarantinedRevision = v.QuarantinedRevision
		out.LastError = v.LastError
		out.Evaluations = v.Evaluations
		out.Failures = v.Failures
	}
	return out
}

func (s *Service) ReloadBehavior(_ context.Context, r *actionsv1.BehaviorReloadRequest) (*actionsv1.BehaviorStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r == nil || r.SessionId != s.sessionID || r.SelfGuid != s.selfGUID || s.closed {
		return nil, status.Error(codes.FailedPrecondition, "Current owned body required")
	}
	current := s.behaviorStatusLocked().Revision
	if current != r.ExpectedRevision {
		return nil, status.Error(codes.Aborted, "Behavior revision changed")
	}
	if r.UseBuiltin {
		if r.Source != "" {
			return nil, status.Error(codes.InvalidArgument, "Builtin rollback takes no source")
		}
		s.behavior = nil
		s.behaviorRejection = ""
		s.starterSpells.acceptedAuthoredSource()
		return s.behaviorStatusLocked(), nil
	}
	if s.behavior == nil {
		runtime, err := behavior.NewWithOptions(behavior.SessionOptions{ExecutionLimit: behavior.DefaultSessionExecutionLimit})
		if err != nil {
			return nil, status.Error(codes.Internal, "Behavior runtime configuration rejected")
		}
		// Retain the authored runtime even if its first source is invalid. An
		// invalid authored attempt must not fall through to builtin policy.
		s.behavior = runtime
	}
	if _, err := s.behavior.Reload(r.Source, r.ExpectedRevision); err != nil {
		if errors.Is(err, behavior.ErrRevisionConflict) {
			return nil, status.Error(codes.Aborted, "Behavior revision changed")
		}
		return nil, status.Error(codes.InvalidArgument, "Policy rejected; inspect behavior status")
	}
	s.behaviorRejection = ""
	s.starterSpells.acceptedAuthoredSource()
	return s.behaviorStatusLocked(), nil
}

func (s *Service) behaviorDecisionLocked(input contract.Input) contract.Decision {
	revision := ""
	if s.behavior != nil {
		revision = s.behavior.Status().Revision
	}
	recording := s.dungeonTrace != nil && s.dungeonTrace.Active()
	if revision == "" && !recording {
		return contract.Decision{}
	}
	// GUIDs stay decimal strings, including values above Lua's exact integer range.
	if input.Spells == nil {
		input.Spells = []contract.Spell{}
	}
	if input.Targets == nil {
		input.Targets = []contract.Combatant{}
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return contract.Decision{}
	}
	var value map[string]any
	if json.Unmarshal(raw, &value) != nil {
		return contract.Decision{}
	}
	if recording {
		if traceContractInScope(input) {
			if revision == "" {
				s.dungeonTrace.Record("policy_context", s.now(), map[string]any{
					"engine": "native_combat", "input": value,
				})
			} else {
				s.dungeonTrace.Record("policy_input", s.now(), map[string]any{
					"engine": "combat_policy", "revision": revision, "input": value,
				})
			}
		} else {
			s.dungeonTrace.Record("observation_gap", s.now(), map[string]any{"stream": "policy_input", "reason": "identity_outside_scope"})
		}
	}
	if revision == "" {
		return contract.Decision{}
	}
	output, err := s.behavior.Evaluate(value)
	if err != nil {
		s.behaviorRejection = "policy_execution_failed_using_native_decision"
		return contract.Decision{}
	}
	raw, err = json.Marshal(output)
	if err != nil {
		return contract.Decision{}
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var decision contract.Decision
	if decoder.Decode(&decision) != nil {
		s.behaviorRejection = "invalid_policy_decision_using_native_decision"
		return contract.Decision{}
	}
	return decision
}
