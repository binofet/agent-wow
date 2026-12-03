package main

import (
	"context"
	"strconv"

	"github.com/agent-wow/agent-wow/pkg/opcode"
)

type liveVisualCursor struct {
	enabled bool
	after   uint64
}

type liveVisualBatch struct {
	CharacterGUID string
	NextSequence  uint64
	Truncated     bool
	Events        []struct {
		Sequence uint64
		Opcode   uint16
		Payload  []byte
	}
}

func (b *liveBuddy) openVisualEvents(ctx context.Context) liveVisualCursor {
	var batch liveVisualBatch
	if b.read(ctx, "session.visual_events", &batch) != nil || batch.CharacterGUID != strconv.FormatUint(b.character.GUID, 10) {
		return liveVisualCursor{} // running older buddy processes have no event feed
	}
	return liveVisualCursor{enabled: true, after: batch.NextSequence}
}

func (c *liveVisualCursor) poll(ctx context.Context, b *liveBuddy) liveVisualBatch {
	if !c.enabled {
		return liveVisualBatch{}
	}
	var batch liveVisualBatch
	params := struct {
		AfterSequence uint64 `json:"afterSequence"`
	}{c.after}
	if b.readWithParams(ctx, "session.visual_events", params, &batch) != nil ||
		batch.CharacterGUID != strconv.FormatUint(b.character.GUID, 10) || batch.NextSequence < c.after {
		return liveVisualBatch{}
	}
	start := c.after
	for _, event := range batch.Events {
		if event.Sequence <= start || event.Sequence > batch.NextSequence || len(event.Payload) > 512 {
			return liveVisualBatch{}
		}
		start = event.Sequence
	}
	return batch
}

func (c *liveVisualCursor) commit(batch liveVisualBatch) {
	if batch.CharacterGUID != "" {
		c.after = batch.NextSequence
	}
}

func (b liveVisualBatch) send(world *worldWire) error {
	if b.Truncated {
		return nil // the current snapshot has already superseded this backlog
	}
	for _, event := range b.Events {
		switch event.Opcode {
		case opcode.SMSGSpellStart, opcode.SMSGSpellGo, opcode.SMSGEmote, opcode.MSGChannelStart, opcode.MSGChannelUpdate:
			if err := world.write(event.Opcode, event.Payload); err != nil {
				return err
			}
		}
	}
	return nil
}
