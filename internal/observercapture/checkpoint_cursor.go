package observercapture

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/agent-wow/agent-wow/pkg/movementinfo"
	"github.com/agent-wow/agent-wow/pkg/worldconn"
)

// checkpointCursor belongs to the ordered writer side. It accepts only records
// from a committed prefix, never a file size sampled from another goroutine.
// A rotation is not a record. It cannot advance the sequence or yield a cut
// before the first complete record in the linked file.
type checkpointCursor struct {
	first    header
	segment  int
	offsetUS int64
	end      int64
	world    worldCheckpoint
	stopped  bool
}

type committedWorld struct {
	worldCut
	segment  int
	end      int64
	offsetUS int64
}

var errCheckpointCursor = errors.New("observer checkpoint no longer current")

func startCheckpoint(h header) (*checkpointCursor, error) {
	if h.Format != LiveFormat || h.Source != LiveSource || h.Segment != 0 || h.StartedAt == nil || h.StartedAt.IsZero() || h.SessionID == "" || !validCaptureCharacter(h.Character.GUID, h.Character.Name) {
		return nil, errCheckpointCursor
	}
	start := *h.StartedAt
	h.StartedAt = &start
	if h.Selection != nil {
		selection := *h.Selection
		h.Selection = &selection
	}
	return &checkpointCursor{first: h, world: worldCheckpoint{session: h.SessionID, self: h.Character.GUID}}, nil
}

func (c *checkpointCursor) stop() error {
	c.stopped = true
	c.world.clearVisit()
	return errCheckpointCursor
}

func (c *checkpointCursor) rotate(link liveContinuation, h header) error {
	first := c.first
	if c.stopped || c.end == 0 || link.Complete || link.Continuation != c.segment+1 || h.Segment != link.Continuation ||
		h.Format != first.Format || h.Source != first.Source || h.SessionID != first.SessionID || h.Character != first.Character ||
		h.StartedAt == nil || (h.Selection == nil) != (first.Selection == nil) || h.Selection != nil && *h.Selection != *first.Selection {
		return c.stop()
	}
	offset := h.StartedAt.Sub(*first.StartedAt)
	if offset == time.Duration(math.MaxInt64) || offset.Microseconds() < c.world.atUS {
		return c.stop()
	}
	c.segment, c.offsetUS, c.end = h.Segment, offset.Microseconds(), 0
	return nil
}

// commit receives the byte position immediately after this record's newline.
// No playout delay is added here. The viewer remains the sole playout clock.
func (c *checkpointCursor) commit(ctx context.Context, p packet, end int64) error {
	if ctx.Err() != nil {
		c.stop()
		return context.Cause(ctx)
	}
	if c.stopped || p.rotate != nil || p.AtUS == nil || *p.AtUS < 0 || *p.AtUS > maxSyntheticDuration.Microseconds() ||
		p.AtMS != *p.AtUS/1000 || end <= c.end || end > MaxLiveSegmentBytes || len(p.Payload) > worldconn.MaxPacketSize-2 ||
		*p.AtUS > math.MaxInt64/int64(time.Microsecond)-c.offsetUS {
		return c.stop()
	}
	if p.Direction == "client" {
		mover, n := movementinfo.CanonicalMover(p.Payload)
		if mover != c.first.Character.GUID || n == len(p.Payload) {
			return c.stop()
		}
	}
	if err := c.world.apply(c.first.SessionID, c.first.Character.GUID, p, c.offsetUS+*p.AtUS); err != nil {
		c.stop()
		return err
	}
	c.end = end
	return nil
}

func (c *checkpointCursor) snapshot(ctx context.Context) (committedWorld, error) {
	if ctx.Err() != nil {
		c.stop()
		return committedWorld{}, context.Cause(ctx)
	}
	if c.stopped || c.end == 0 {
		return committedWorld{}, errCheckpointCursor
	}
	world, err := c.world.cut()
	if err != nil {
		return committedWorld{}, err
	}
	if ctx.Err() != nil {
		c.stop()
		return committedWorld{}, context.Cause(ctx)
	}
	return committedWorld{worldCut: world, segment: c.segment, end: c.end, offsetUS: c.offsetUS}, nil
}
