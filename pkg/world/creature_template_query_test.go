package world

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/internal/observercapture"
	"github.com/agent-wow/agent-wow/pkg/creaturequery"
	modcb "github.com/agent-wow/agent-wow/pkg/modules/callback"
	modsession "github.com/agent-wow/agent-wow/pkg/modules/session"
	"github.com/agent-wow/agent-wow/pkg/opcode"
)

func TestScopedCreatureTemplateQueryRetainsUnansweredEntry(t *testing.T) {
	const npc = uint64(0xf130002cc3000003)
	const entry = uint32(11459)
	for _, ambiguous := range []bool{false, true} {
		conn := &scopeWriteConn{}
		e := scopeEngine(t, conn)
		scope := e.transport.snapshot()
		current := true
		ctx := modsession.WithCreatureTemplateSource(context.Background(), func(guid uint64) bool { return current && guid == npc })
		write := func(entry uint32, guid uint64) error {
			_, _, err := e.writeContext(ctx, opcode.CMSGCreatureQuery, creaturequery.Request(entry, guid), scope)
			return err
		}
		refused := func(err error, writes int) {
			t.Helper()
			if !modcb.PacketWasNotDispatched(err) || conn.writes != writes {
				t.Fatalf("wanted definite refusal with %d physical writes, got %d, %v", writes, conn.writes, err)
			}
		}
		e.beforeScopedWrite = func() error { current = false; return nil }
		refused(write(entry, npc), 0)
		e.beforeScopedWrite, current = nil, true
		refused(write(entry+1, npc), 0)
		refused(write(entry, npc+1), 0)
		conn.fail = ambiguous
		err := write(entry, npc)
		if (err != nil) != ambiguous || conn.writes != 1 || modcb.PacketWasNotDispatched(err) {
			t.Fatal("first physical query", ambiguous, err, conn.writes)
		}
		conn.fail = false
		refused(write(entry, npc), 1)
		if !ambiguous {
			recorder, err := observercapture.CreateLive(filepath.Join(t.TempDir(), "observer"), scope.SelfGuid, "Test", "session", nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = recorder.Finish(false) })
			e.s.capture, e.s.ctx = recorder, context.Background()
			recorder.Server(opcode.SMSGLoginVerifyWorld, positionBody(scope.MapId, 0, 0, 0, 0))
			e.observeSpectatorCreatures(opcode.SMSGUpdateObject, spectatorCreatureUpdate(spectatorCreatureCreate(npc, 3, entry)))
			if len(e.spectatorCreatures.pending) != 1 {
				t.Fatal("expected an opted-in observation of the same entry")
			}
			if err := e.querySpectatorCreature(time.Now()); err != nil || conn.writes != 1 || len(e.spectatorCreatures.pending) != 0 {
				t.Fatal("opted-in capture repeated the ordinary outstanding query", err, conn.writes)
			}
		}
		e.transport.observe(opcode.SMSGCreatureQueryResponse, binary.LittleEndian.AppendUint32(nil, entry))
		e.transport.observe(opcode.SMSGCreatureQueryResponse, spectatorCreatureReply(entry+1))
		refused(write(entry, npc), 1)
		e.transport.observe(opcode.SMSGCreatureQueryResponse, spectatorCreatureReply(entry))
		if err := write(entry, npc); err != nil || conn.writes != 2 {
			t.Fatal("actual full template did not retire the outstanding read", err, conn.writes)
		}
		e.beforeScopedWrite = func() error {
			e.transport.observe(opcode.SMSGNewWorld, positionBody(scope.MapId, 0, 0, 0, 0))
			return nil
		}
		refused(write(entry, npc), 2)
	}
}
