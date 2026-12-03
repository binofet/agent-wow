package buddyworld

import (
	"math"
	"time"

	worldv1 "github.com/agent-wow/agent-wow/modules/buddy-world/api"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
)

type observedRate struct {
	value           float32
	opcode, counter uint32
	ordered         bool
	at              time.Time
}

func (p *observed) clearMovementRates() {
	p.rates, p.rateCounterKnown = [9]observedRate{}, false
	p.speedsKnown, p.walkSpeed, p.runSpeed = false, 0, 0
}

func (p *observed) refreshGroundRates() {
	p.walkSpeed, p.runSpeed = p.rates[0].value, p.rates[1].value
	p.speedsKnown = p.rates[0].opcode != 0 && p.rates[1].opcode != 0
}

func (p *observed) movementRateSnapshot(now time.Time) []*worldv1.MovementRateObservation {
	var out []*worldv1.MovementRateObservation
	if !p.present {
		return nil
	}
	for index, observed := range p.rates {
		if observed.opcode == 0 {
			continue
		}
		row := &worldv1.MovementRateObservation{MoveType: uint32(index), Rate: observed.value, SourceOpcode: observed.opcode, AgeMs: age(now, observed.at)}
		if observed.ordered {
			row.OrderCounter = &observed.counter
		}
		out = append(out, row)
	}
	return out
}

// A rate has no position or MovementInfo. Only a genuine living-object
// movement block or controller order can supply this observation.
func (p *observed) receiveRate(order movementinfo.RatePacket, now time.Time) {
	if !p.present || p.rateCounterKnown && int32(order.Counter-p.lastRateCounter) <= 0 {
		return
	}
	value := math.Float32frombits(order.ValueBits)
	p.rates[order.Family.Type] = observedRate{value: value, opcode: uint32(order.Family.Order), counter: order.Counter, ordered: true, at: now}
	p.lastRateCounter, p.rateCounterKnown = order.Counter, true
	if order.Family.Type < 2 {
		p.refreshGroundRates()
	}
	p.observedAt = now
	p.receivedMotionInvalid = p.isSelf
}

// A rejected order can no longer support a current value for its subject.
// An incomplete mover prefix cannot identify which visible player changed.
func (s *Service) withdrawMalformedRate(op uint32, payload []byte) {
	family, known := movementinfo.RateFamilyFor(op)
	if !known || op != uint32(family.Order) {
		return
	}
	guid, _ := movementinfo.CanonicalMover(payload)
	clearRate := func(p *observed) {
		if p.present && (guid == 0 || guid == p.guid) {
			p.rates[family.Type] = observedRate{}
			if family.Type < 2 {
				p.refreshGroundRates()
			}
		}
	}
	for i := range s.state.players {
		clearRate(&s.state.players[i])
	}
	for _, p := range s.state.nearbyPlayers {
		clearRate(p)
	}
}
