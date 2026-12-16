package world

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/agent-wow/agent-wow/pkg/behavior"
)

// Joel, 15 Dec: companions never stop, and looting is optional. DMW 16 Dec
// 00:35: the tank's approach to a corpse 11 yd away was re-sent every tick
// for three minutes while his body never moved, and the clear plan waited
// behind it. A corpse the approach brings no closer within approachGiveUpMs
// is given up; one being approached normally is not.
func TestCorpseLootGivesUpAnApproachThatMakesNoProgress(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "corpse-loot.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local loot=(function()\n" + string(raw) + "\nend)()\n" + `
local function observe(seq,x)
  loot.on_event({kind="corpse_loot_observation",sequence=seq,value={sessionId="s",selfGuid="6",
    self={present=true,aliveKnown=true,alive=true,unitFlagsKnown=true,unitFlags=0,mapKnown=true,mapId=429},
    actions={position={known=true,mapKnown=true,mapId=429,x=x,y=0,z=0,revision=tostring(seq)}},
    inventoryKnown=true,generalFreeSlots=10,inventoryRevision="1",
    corpses={{guid="c1",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=false,healthKnown=true,health=0,
      dynamicFlags=1,positionKnown=true,x=11,y=0,z=0,positionRevision="1"}}}})
end
local function step(seq,now)
  return loot.decide({session_id="s",pending={},clock={monotonicMs=now},
    input={observationSequence=tostring(seq),observationSequences={corpse_loot=tostring(seq)}}},
    {selfGuid="6",visitId="1",players={},targets={}},true,false)
end
return {on_event=function() end,export_state=function() return {version=1,data={}} end,import_state=function() return true end,decide=function(f)
  local seq,now,phases=0,1000,{}
  local function tick(x,dt) seq=seq+1;now=now+dt;observe(seq,x);local o=step(seq,now);phases[#phases+1]=o.phase;return o end
  -- Progressing: the body closes 1 yd every 3 s; never given up.
  local x=0
  for _=1,6 do local o=tick(x,3000);if o.phase=="corpse_given_up_no_progress" then return {ok=false,why="gave up while progressing"} end;x=x+1 end
  -- Stuck: same distance for 10 s and more.
  local o,given
  for _=1,6 do o=tick(x,2500);if o.givenUpGuid then given=o;break end end
  -- The give-up tick falls through to the next choice and never reports the
  -- given-up corpse as corpseGuid (callers hold the plan for any corpseGuid).
  if not given then return {ok=false,why="never given up: "..tostring(o.phase)} end
  if given.givenUpGuid~="c1" or given.corpseGuid~=nil or given.phase~="no_eligible_corpse" or given.action~=nil then
    return {ok=false,why="give-up tick: "..tostring(given.phase).." corpse "..tostring(given.corpseGuid)}
  end
  o=tick(x,500)
  if not (o.phase=="no_eligible_corpse" and o.action==nil) then return {ok=false,why="chosen again: "..tostring(o.phase)} end
  -- A refused (not dispatched) approach gives its corpse up at once.
  loot=(function()`+"\n"+string(raw)+"\n"+`end)()
  seq,now=0,1000
  o=tick(0,1000)
  if o.phase~="approach_corpse" then return {ok=false,why="fresh: "..tostring(o.phase)} end
  loot.on_event({receipt={outcome="not_dispatched",payload={capability="approach_target",target_guid="c1"}}})
  o=tick(0,500)
  if not (o.phase=="no_eligible_corpse" and o.action==nil) then return {ok=false,why="after not_dispatched: "..tostring(o.phase)} end
  -- A body-level refusal pauses looting briefly, for every corpse, then resumes.
  loot=(function()`+"\n"+string(raw)+"\n"+`end)()
  seq,now=0,1000
  o=tick(0,1000)
  loot.on_event({receipt={outcome="not_dispatched",payload={capability="approach_target",target_guid="c1",
    phase="admission_rejected",reason="client_control_lost"}}})
  o=tick(0,500)
  if o.phase~="loot_paused_body_refused" or o.corpseGuid~=nil or o.action~=nil then return {ok=false,why="body refusal: "..tostring(o.phase)} end
  o=tick(0,2000)
  if o.phase~="loot_paused_body_refused" then return {ok=false,why="pause too short: "..tostring(o.phase)} end
  -- c1 itself was given up; a second corpse is approached once the pause ends.
  loot.on_event({kind="corpse_loot_observation",sequence=seq+1,value={sessionId="s",selfGuid="6",
    self={present=true,aliveKnown=true,alive=true,unitFlagsKnown=true,unitFlags=0,mapKnown=true,mapId=429},
    actions={position={known=true,mapKnown=true,mapId=429,x=0,y=0,z=0,revision="9"}},
    inventoryKnown=true,generalFreeSlots=10,inventoryRevision="1",
    corpses={{guid="c2",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=false,healthKnown=true,health=0,
      dynamicFlags=1,positionKnown=true,x=8,y=0,z=0,positionRevision="1"}}}})
  seq=seq+1;now=now+3000
  o=step(seq,now)
  return {ok=o.phase=="approach_corpse" and o.corpseGuid=="c2",why="after pause: "..tostring(o.phase)}
end}`
	host, err := behavior.NewSession(context.Background(), "corpse-loot-test", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(host.Close)
	d, err := host.Decide(context.Background(), map[string]any{})
	if err != nil || d.Output["ok"] != true {
		t.Fatalf("output %v, error %v", d.Output, err)
	}
}
