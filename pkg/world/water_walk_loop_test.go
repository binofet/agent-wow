package world

import (
	"context"
	"encoding/binary"
	modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
	"testing"
	"time"
)

type waterWalkLoopConn struct {
	*rateTestConn
	ack chan struct{}
}

func (c *waterWalkLoopConn) Write(b []byte) (int, error) {
	n, err := c.rateTestConn.Write(b)
	if err == nil && len(b) >= 6 && binary.LittleEndian.Uint32(b[2:6]) == opcode.CMSGMoveWaterWalkAck {
		select {
		case <-c.ack:
		default:
			close(c.ack)
		}
	}
	return n, err
}

func TestWaterWalkIncomingOrderMustConsumeReadyControlLoss(t *testing.T) {
	for _, mover := range []uint64{99, 42} {
		c, sock, _ := rateTestSession(t, false)
		e := c.e
		loopSocket := &waterWalkLoopConn{sock, make(chan struct{})}
		e.s.conn = worldconn.New(loopSocket)
		observed := &scopeObservedRuntime{observedRuntime: newObserved(), facts: make(chan *modv1.WorldPacket, 64)}
		e.s.modules, e.s.ctx, e.s.abort, e.s.startLogin, e.s.writes = observed, context.Background(), make(chan struct{}), make(chan struct{}), make(chan writeRequest)
		e.timing.ping, e.timing.pong = time.Hour, time.Hour
		in := make(chan packet, 3)
		// Ordinary inbound path, with the next packet becoming ready at the actual
		// socket deadline setter; no manual override of the engine's drain.
		injected := false
		sock.deadline = func() {
			if !injected {
				injected = true
				in <- packet{opcode: opcode.SMSGClientControlUpdate, body: append(scopePackedGUID(mover), 0), receivedAt: time.Now()}
			}
		}
		in <- packet{opcode: opcode.SMSGMoveLandWalk, body: canFlyOrder(99, 17), receivedAt: time.Now()}
		done := make(chan error, 1)
		go func() { done <- e.loop(in) }()
		timeout := time.After(2 * time.Second)
		waiting := true
		for waiting {
			select {
			case fact := <-observed.facts:
				waiting = fact.GetOpcode() != opcode.SMSGClientControlUpdate
			case <-timeout:
				close(e.s.abort)
				<-done
				t.Fatal("normal packet loop did not observe the control record")
			case err := <-done:
				t.Fatalf("normal packet loop exited early: %v", err)
			}
		}
		if mover == 42 {
			select {
			case <-loopSocket.ack:
			case <-timeout:
				close(e.s.abort)
				<-done
				t.Fatal("foreign control prevented physical own ACK")
			}
		}
		close(e.s.abort)
		<-done
		if e.pongTimer != nil {
			e.pongTimer.Stop()
		}
		observed.Stop()
		observed.Close()
		count := 0
		for _, op := range sock.opcodes {
			if op == opcode.CMSGMoveWaterWalkAck {
				count++
			}
		}
		if mover == 99 && count != 0 {
			t.Errorf("normal incoming dispatch physically wrote %d flight ACK despite a ready same-body control loss: %v", count, sock.opcodes)
		}
		if mover == 42 && count != 1 {
			t.Errorf("foreign loss changed genuine own ACK: %v", sock.opcodes)
		}
	}
}
