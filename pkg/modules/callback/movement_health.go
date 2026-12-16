package modcb

import (
	"context"
	"encoding/json"
	"errors"

	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"google.golang.org/protobuf/types/known/anypb"
	"google.golang.org/protobuf/types/known/structpb"
)

// MovementHealthMethod is a private session read for Actions: own-movement
// facts a policy needs to notice and repair a stuck body (DMW rows 13/14).
const MovementHealthMethod = "own_movement_health"

// HeldOrder is one kind of realm movement order still waiting for its ACK.
type HeldOrder struct {
	Kind     string `json:"kind"` // movement_rate, can_fly or water_walk
	Pending  int    `json:"pending"`
	HeldMs   uint64 `json:"heldMs"`
	Released bool   `json:"released"` // no longer fencing gameplay movement
}

// MovementHealth is a read-only snapshot; it never answers, releases or
// changes an order, frame or fence.
type MovementHealth struct {
	Known         bool        `json:"known"`
	VisitRevision uint64      `json:"visitRevision"`
	Orders        []HeldOrder `json:"orders,omitempty"`
	// Why the latest own frame cannot answer a held order, e.g. jump_present.
	AckSource         string `json:"ackSource,omitempty"`
	AckResyncs        uint64 `json:"ackResyncs"`
	AckReleases       uint64 `json:"ackReleases"`
	OwnFlagsKnown     bool   `json:"ownFlagsKnown"`
	OwnFlags          uint32 `json:"ownFlags"`
	OwnFrameSource    string `json:"ownFrameSource,omitempty"` // written or received
	OwnFalling        bool   `json:"ownFalling"`
	OwnFallingMs      uint64 `json:"ownFallingMs"`
	KnockbackUnlanded bool   `json:"knockbackUnlanded"`
}

func EncodeMovementHealth(h MovementHealth) (*anypb.Any, error) {
	raw, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	value, err := structpb.NewStruct(fields)
	if err != nil {
		return nil, err
	}
	return anypb.New(value)
}

func ReadMovementHealth(ctx context.Context, client FollowPolicyClient) (MovementHealth, error) {
	if client == nil {
		return MovementHealth{}, errors.New("movement health source unavailable")
	}
	response, err := client.InvokeModule(ctx, &modv1.InvokeModuleRequest{Module: "session", Method: MovementHealthMethod})
	if err != nil {
		return MovementHealth{}, err
	}
	value := &structpb.Struct{}
	if response.GetResult() == nil || response.Result.UnmarshalTo(value) != nil {
		return MovementHealth{}, errors.New("movement health unavailable")
	}
	raw, err := value.MarshalJSON()
	if err != nil {
		return MovementHealth{}, err
	}
	var h MovementHealth
	if err := json.Unmarshal(raw, &h); err != nil {
		return MovementHealth{}, err
	}
	return h, nil
}
