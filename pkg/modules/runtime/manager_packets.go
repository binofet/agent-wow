package modrt

import (
	"context"
	"fmt"
	"math"
	"time"

	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	"github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"
)

// A packet delivery that takes longer than packetSlow is reported, not ended:
// the handler is usually waiting on its own module's work and will finish.
// Cancelling and resending would risk applying the same packet twice, and
// skipping it would break the per-module order, so the worker keeps waiting
// on the same delivery. Only one still unfinished after packetLimit, a module
// that has stopped answering, ends the session.
var (
	packetSlow  = 5 * time.Second
	packetLimit = 2 * time.Minute
)

// Publish copies each packet into the ordered, dynamically sized subscriber
// queues. It must not wait for consumption: the world owner calling Publish
// also services the module callback writes needed to finish consumption.
// A burst is buffered, not a reason to terminate an otherwise healthy session.
func (m *Manager) Publish(op uint16, body []byte) error {
	return m.publishObserved(op, body, nil)
}

// PublishObserved preserves the scope captured by the transport owner before
// queueing. Subscriber lag cannot turn an older packet into current authority.
func (m *Manager) PublishObserved(op uint16, body []byte, scope *modv1.TransportScope) error {
	return m.publishObserved(op, body, scope)
}

func (m *Manager) publishObserved(op uint16, body []byte, scope *modv1.TransportScope) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closing {
		return status.Error(codes.FailedPrecondition, "session is closed")
	}
	if m.err != nil {
		return m.err
	}
	m.noteWakePacket(op)
	if m.combatFeed != nil {
		m.combatFeed.push(op, body, scope)
	}
	m.worldChanged()
	for _, name := range m.order {
		inst := m.instances[name]
		if inst == nil {
			continue
		}
		if _, ok := inst.definition.Packet(op); !ok {
			continue
		}
		p := &modv1.WorldPacket{Opcode: uint32(op), Payload: bytesClone(body)}
		if scope != nil {
			p.TransportScope = proto.Clone(scope).(*modv1.TransportScope)
		}
		if name == "buddy-world" && m.worldPackets < math.MaxUint64 {
			m.worldPackets++
		}
		if name == "buddy-trade" && modcb.PartyGiftEvent(uint32(op)) && m.tradeWindows < math.MaxUint64 {
			m.tradeWindows++
		}
		if name == actionsModule && modcb.GossipMenuEvent(uint32(op)) && m.gossipPackets < math.MaxUint64 {
			m.gossipPackets++
		}
		inst.queue = append(inst.queue, p)
		inst.queuedBytes += len(body)
		if m.pendingPackets == 0 {
			m.packetsIdle = make(chan struct{})
		}
		m.pendingPackets++
		// This signal may coalesce. Every packet lives in the FIFO above;
		// coalescing wakeups never discards or replays a packet.
		select {
		case inst.queueReady <- struct{}{}:
		default:
		}
	}
	return nil
}

func bytesClone(b []byte) []byte { return append([]byte(nil), b...) }

// nextPacket removes one FIFO entry under the same lock as Publish. Clear
// consumed references promptly, and compact only after consuming half the
// backing slice so an extended burst is drained in amortized linear work.
func (m *Manager) nextPacket(inst *instance) *modv1.WorldPacket {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.ctx.Err() != nil || inst.queueHead == len(inst.queue) {
		return nil
	}
	packet := inst.queue[inst.queueHead]
	inst.queue[inst.queueHead] = nil
	inst.queueHead++
	inst.queuedBytes -= len(packet.Payload)
	if inst.queueHead == len(inst.queue) {
		inst.queue, inst.queueHead = nil, 0
	} else if inst.queueHead >= len(inst.queue)-inst.queueHead {
		remaining := copy(inst.queue, inst.queue[inst.queueHead:])
		clear(inst.queue[remaining:])
		inst.queue, inst.queueHead = inst.queue[:remaining], 0
	}
	return packet
}

func (m *Manager) packetWorker(name string, inst *instance) {
	for {
		select {
		case <-m.ctx.Done():
			return
		case <-inst.queueReady:
		}
		for packet := m.nextPacket(inst); packet != nil; packet = m.nextPacket(inst) {
			trailers, err := m.deliverPacket(name, inst, packet)
			if err != nil {
				m.fail(name, fmt.Errorf("packet 0x%x: %w", packet.Opcode, err))
				return
			}
			if name == "buddy-world" && m.session.ParsedOwnPose != nil {
				if rows := trailers.Get(modcb.KnockbackPoseTrailer); len(rows) == 1 && len(rows[0]) <= 128 {
					m.session.ParsedOwnPose(packet.TransportScope, []byte(rows[0]))
				}
			}
			if name == "buddy-world" && m.session.ParsedTaxiBodyOrigin != nil {
				if rows := trailers.Get(modcb.TaxiBodyOriginTrailer); len(rows) == 1 && len(rows[0]) == modcb.TaxiBodyOriginSize {
					m.session.ParsedTaxiBodyOrigin(packet.TransportScope, []byte(rows[0]))
				}
			}
			if name == "buddy-world" && packet.Opcode == opcode.MSGMoveTeleportAck && m.session.ObservedPlacement != nil {
				if rows := trailers.Get(modcb.StandingPlacementTrailer); len(rows) == 1 && rows[0] == "1" {
					m.session.ObservedPlacement(packet)
				}
			}
			if name == actionsModule && (packet.Opcode == opcode.SMSGMoveKnockBack || packet.Opcode == opcode.MSGMoveTeleportAck) && m.session.MeasuredKnockback != nil {
				if rows := trailers.Get(modcb.KnockbackContactTrailer); len(rows) == 1 && len(rows[0]) <= 128 {
					m.session.MeasuredKnockback(packet, []byte(rows[0]))
				}
			}
			if name == "buddy-world" && m.session.ParsedRouteHulls != nil {
				if _, relevant := movementinfo.RouteHullSubject(packet.Opcode, packet.Payload); relevant {
					m.session.ParsedRouteHulls(packet.TransportScope, trailers.Get(modcb.RouteHullTrailer))
				}
			}
			if name == "buddy-world" && (packet.Opcode == opcode.SMSGUpdateObject || packet.Opcode == opcode.SMSGCompressedUpdateObject) {
				if m.session.ParsedBodyUpdate != nil {
					class := modcb.BodyUpdateResult(trailers.Get(modcb.BodyInputUpdateTrailer), trailers.Get(modcb.BodyInputBarrierTrailer))
					positions := modcb.ObservedOwnerPositions(class, trailers.Get(modcb.OwnerPositionTrailer))
					m.session.ParsedBodyUpdate(packet.TransportScope, modcb.BodyUpdateStunDetail(modcb.BodyUpdateDetail(class, trailers.Get(modcb.BodyInputFieldTrailer), trailers.Get(modcb.BodyChannelStateTrailer)...), trailers.Get(modcb.BodyStunStateTrailer)), positions...)
				}
			}
			m.recordSpellEffect(name, trailers)
			m.mu.Lock()
			m.pendingPackets--
			if m.pendingPackets == 0 {
				close(m.packetsIdle)
			}
			m.mu.Unlock()
		}
	}
}

// deliverPacket sends one packet to one module and waits for its answer,
// reporting a slow delivery every packetSlow until it finishes.
func (m *Manager) deliverPacket(name string, inst *instance, packet *modv1.WorldPacket) (metadata.MD, error) {
	ctx, cancel := context.WithTimeout(m.ctx, packetLimit)
	defer cancel()
	md, _ := inst.definition.Packet(uint16(packet.Opcode))
	var trailers metadata.MD
	answered := make(chan error, 1)
	go func() {
		answered <- m.invoke(ctx, packetCall, "worldserver", name, inst, md, packet, &emptypb.Empty{}, grpc.Trailer(&trailers))
	}()
	started := time.Now()
	slow := time.NewTicker(packetSlow)
	defer slow.Stop()
	for {
		select {
		case err := <-answered:
			if waited := time.Since(started); waited >= packetSlow {
				m.mu.Lock()
				m.slowPackets++
				m.mu.Unlock()
				m.logger.Warn("module packet delivered late", "module", name, "opcode", fmt.Sprintf("0x%x", packet.Opcode),
					"waited", waited.Round(time.Millisecond), "error", err)
			}
			return trailers, err
		case <-slow.C:
			m.logger.Warn("module packet delivery is slow; still waiting", "module", name,
				"opcode", fmt.Sprintf("0x%x", packet.Opcode), "waited", time.Since(started).Round(time.Second), "limit", packetLimit)
		}
	}
}

// SlowPackets counts packet deliveries that finished after packetSlow.
func (m *Manager) SlowPackets() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.slowPackets
}

// FlushPackets waits for accepted packets to drain. The owner loop must keep servicing callback writes.
func (m *Manager) FlushPackets(ctx context.Context) error {
	m.mu.Lock()
	idle := m.packetsIdle
	m.mu.Unlock()
	select {
	case <-idle:
		return m.Err()
	case <-m.ctx.Done():
		if err := m.Err(); err != nil {
			return err
		}
		return m.ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}
