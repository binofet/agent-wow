package world

import modv1 "github.com/agent-wow/agent-wow/pkg/modules/v1"

// The socket and World worker each classify their own stream in order, but a
// protocol ACK can precede an earlier object's callback. Keep only positively
// classified revision intervals; neither a missing callback nor a repeated one
// can fill a hole. This is position evidence, not permission to resume input.
type receivedBodyCoverage struct {
	scope                   *modv1.TransportScope
	object, socket, barrier uint64
	// The barrier that preceded the latest one, so that only the latest
	// barrier can later be replaced by an exact positive proof.
	priorBarrier uint64
	intervals    []bodyRevisionInterval
}
type bodyRevisionInterval struct{ after, through uint64 }

func (c *receivedBodyCoverage) observe(scope *modv1.TransportScope, object, harmless bool) bool {
	if !sameBodyScope(c.scope, scope) {
		*c = receivedBodyCoverage{scope: cloneTransportScope(scope)}
	}
	revision := scope.GetMotionRevision()
	cursor := &c.socket
	if object {
		cursor = &c.object
	}
	if revision == 0 || revision <= *cursor {
		return false
	}
	*cursor = revision
	if !harmless {
		if revision > c.barrier {
			c.priorBarrier, c.barrier = c.barrier, revision
		}
		return true
	}
	c.insert(bodyRevisionInterval{revision - 1, revision})
	return true
}

// A later exact proof shows that the latest barrier revision and the
// following revisions through 'through' did not displace the body. Any older
// barrier, or any barrier after the proven revision, remains in force.
func (c *receivedBodyCoverage) prove(scope *modv1.TransportScope, revision, through uint64) bool {
	if !sameBodyScope(c.scope, scope) || revision == 0 || through < revision || c.barrier != revision ||
		c.socket > through || c.object > through {
		return false
	}
	c.barrier = c.priorBarrier
	c.insert(bodyRevisionInterval{revision - 1, through})
	return true
}

func (c *receivedBodyCoverage) insert(next bodyRevisionInterval) {
	i := 0
	for i < len(c.intervals) && c.intervals[i].through < next.after {
		i++
	}
	j := i
	for j < len(c.intervals) && c.intervals[j].after <= next.through {
		next.after = min(next.after, c.intervals[j].after)
		next.through = max(next.through, c.intervals[j].through)
		j++
	}
	if i == j {
		c.intervals = append(c.intervals, bodyRevisionInterval{})
		copy(c.intervals[i+1:], c.intervals[i:len(c.intervals)-1])
	} else {
		copy(c.intervals[i+1:], c.intervals[j:])
		c.intervals = c.intervals[:len(c.intervals)-(j-i)+1]
	}
	c.intervals[i] = next
	// Bound unresolved classification fragments, never turn a discarded prefix
	// into evidence. Ordinary contiguous traffic occupies just one interval.
	const maxFragments = 256
	if len(c.intervals) > maxFragments {
		c.intervals = append([]bodyRevisionInterval(nil), c.intervals[len(c.intervals)-maxFragments:]...)
	}
}
func (c *receivedBodyCoverage) covers(before, current *modv1.TransportScope) bool {
	if !sameBodyScope(c.scope, current) || !sameBodyScope(before, current) || before.GetMotionRevision() < c.barrier {
		return false
	}
	for _, r := range c.intervals {
		if r.after <= before.MotionRevision && r.through >= current.MotionRevision {
			return true
		}
	}
	return false
}
