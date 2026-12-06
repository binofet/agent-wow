package buddyworld

import (
	"context"
	"encoding/json"
	"os"
	"strconv"
	"testing"
	"time"

	"github.com/agent-wow/agent-wow/pkg/behavior"
	"github.com/agent-wow/agent-wow/pkg/opcode"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestUnreadMovementWithdrawsProducerPathFromPersistentLuaCache(t *testing.T) {
	s := splineRig(t)
	origin := s.now()
	now := origin
	s.now = func() time.Time { return now }
	packet(t, s, opcode.SMSGMonsterMove, unitRevisionMove(npcGUID, [3]float32{20, 0, 0}, [3]float32{0, 0, 0}, 10000))
	now = origin.Add(5 * time.Second)
	code, err := os.ReadFile("../../behaviors/encounter-patrol.lua")
	if err != nil {
		t.Fatal(err)
	}
	source := "local m=(function()\n" + string(code) + "\nend)()\nlocal memory\nreturn {on_event=function(e) local v=e.value;v.memory=memory;memory=m.observe(v);return true end,decide=function(f) local v=f.input;v.memory=memory;return {monitor=m.monitor(v),memory=memory} end,export_state=function()return {version=1,data={}}end,import_state=function(s)return s.version==1 end}"
	host, err := behavior.NewSession(context.Background(), "producer-lua-cached-path", source)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	id := strconv.FormatUint(npcGUID, 10)
	step := func() map[string]any {
		t.Helper()
		snap, err := s.Snapshot(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := (protojson.MarshalOptions{EmitDefaultValues: true}).Marshal(snap.QuestGivers[0])
		if err != nil {
			t.Fatal(err)
		}
		var npc map[string]any
		if err = json.Unmarshal(raw, &npc); err != nil {
			t.Fatal(err)
		}
		// Party/hostility/clearance are synthetic. The NPC path and its revoked
		// qualification come from the actual public packet parser and snapshot.
		npc["attackable"], npc["factionTemplateHostileToSelf"] = true, true
		input := map[string]any{"nowMs": 5000 + now.Sub(origin).Milliseconds(), "clearances": map[string]any{id: 3}, "specification": map[string]any{"freshnessMs": 2500, "lookaheadMs": 5000},
			"observation": map[string]any{"sessionId": "producer-lua-cached-path", "selfGuid": "1", "visitId": "1", "mapId": 0,
				"party":   map[string]any{"group": map[string]any{"known": true, "inGroup": true, "groupGuid": "7", "leaderGuid": "1", "members": []any{map[string]any{"guid": "1", "online": true}}}},
				"players": map[string]any{"1": map[string]any{"guid": "1", "present": true, "aliveKnown": true, "alive": true, "mapKnown": true, "mapId": 0, "positionKnown": true, "positionRevision": "1", "positionAgeKnown": true, "positionAgeMs": "0", "movementKnown": true}}, "targets": map[string]any{id: npc}}}
		if _, err = host.Enqueue(behavior.Event{Kind: "encounter_observation", Value: input}); err != nil {
			t.Fatal(err)
		}
		out, err := host.Decide(context.Background(), input)
		if err != nil {
			t.Fatal(err)
		}
		return out.Output["monitor"].(map[string]any)["entities"].(map[string]any)[id].(map[string]any)
	}
	first := step()
	if first["predictionBasis"] != "received_linear_path_estimate" || first["predictedCurrentPosition"] == nil {
		t.Fatal("fixture never populated the persistent path cache", first)
	}
	before := s.state.creatures[npcGUID].positionRevision
	now = now.Add(100 * time.Millisecond)
	packet(t, s, opcode.SMSGMonsterMove, append(packedFixture(npcGUID), 0))
	invalid := step()
	if invalid["predictedCurrentPosition"] != nil || invalid["referenceUsable"] == true || s.state.creatures[npcGUID].positionRevision != before {
		t.Fatal("unread replacement left historical path usable or refreshed raw pose", invalid)
	}
	packet(t, s, opcode.SMSGMonsterMove, unitRevisionMove(npcGUID, [3]float32{20, 0, 0}, [3]float32{0, 0, 0}, 10000))
	if restored := step(); restored["predictionBasis"] != "received_linear_path_estimate" || restored["referenceUsable"] != true {
		t.Fatal("fresh complete order did not qualify its own new path", restored)
	}
}
