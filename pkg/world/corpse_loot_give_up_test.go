package world

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
  loot=(function()` + "\n" + string(raw) + "\n" + `end)()
  seq,now=0,1000
  o=tick(0,1000)
  if o.phase~="approach_corpse" then return {ok=false,why="fresh: "..tostring(o.phase)} end
  loot.on_event({receipt={outcome="not_dispatched",payload={capability="approach_target",target_guid="c1"}}})
  o=tick(0,500)
  if not (o.phase=="no_eligible_corpse" and o.action==nil) then return {ok=false,why="after not_dispatched: "..tostring(o.phase)} end
  -- A body-level refusal pauses looting briefly, for every corpse, then resumes.
  loot=(function()` + "\n" + string(raw) + "\n" + `end)()
  seq,now=0,1000
  o=tick(0,1000)
  -- Go's real payload shape (policy_spell.go policyDispatchError).
  loot.on_event({receipt={outcome="not_dispatched",payload={capability="approach_target",target_guid="c1",self_guid="6",
    visit_id="1",transport_written=false,effect_observed=false,detail="",phase="admission_rejected",grpc_status="FailedPrecondition",
    grpc_message="current controllable own ground position required: client_control_lost"}}})
  o=tick(0,500)
  if o.phase~="loot_paused_body_refused" or o.corpseGuid~=nil or o.action~=nil then return {ok=false,why="body refusal: "..tostring(o.phase)} end
  o=tick(0,2000)
  if o.phase~="loot_paused_body_refused" then return {ok=false,why="pause too short: "..tostring(o.phase)} end
  -- The body refusal kept c1: it is approached again once the pause ends.
  o=tick(0,3000)
  if not (o.phase=="approach_corpse" and o.corpseGuid=="c1") then return {ok=false,why="after pause: "..tostring(o.phase).." "..tostring(o.corpseGuid)} end
  -- A root (or knockback) pauses too, rather than dropping the corpse.
  loot.on_event({receipt={outcome="not_dispatched",payload={capability="approach_target",target_guid="c1",self_guid="6",
    visit_id="1",transport_written=false,effect_observed=false,detail="",phase="admission_rejected",grpc_status="FailedPrecondition",
    grpc_message="current controllable own ground position required: self_rooted"}}})
  o=tick(0,500)
  if o.phase~="loot_paused_body_refused" then return {ok=false,why="root: "..tostring(o.phase)} end
  o=tick(0,6000)
  return {ok=o.phase=="approach_corpse" and o.corpseGuid=="c1",why="after root pause: "..tostring(o.phase).." "..tostring(o.corpseGuid)}
end}`
	// The body refusals are matched by their whole message (no string library
	// in the sandbox): they must still be the module's exact messages.
	goSource := ""
	for _, f := range []string{"modules/buddy-actions/target_movement.go", "modules/buddy-actions/assist.go",
		"modules/buddy-actions/movement_points.go", "pkg/movementflags/ground.go"} {
		b, err := os.ReadFile(filepath.Join("..", "..", f))
		if err != nil {
			t.Fatal(err)
		}
		goSource += string(b)
	}
	for _, m := range []string{`"current controllable own ground position required: "`, `"current connected body required"`,
		`"current observed visit and its Lua writer required"`, `"current authenticated body, map and visit required"`,
		`"client_control_lost"`, `"client_control_restoring"`, `"own_position_changed_while_moving"`, `"earlier_motion_unconfirmed"`,
		`"unsupported_movement_state"`, `"self_defense_character_unknown_or_dead"`, `"player_identity_mismatch"`,
		`"unsafe_unit_state"`} {
		if !strings.Contains(goSource, m) || !strings.Contains(string(raw), strings.Trim(strings.TrimSuffix(m, `: "`), `"`)) {
			t.Fatalf("body refusal %s is not in both buddy-actions and corpse-loot.lua", m)
		}
	}
	// Root and knockback reasons are composed in Go as subject + "_rooted" /
	// "_airborne", and assist.go passes subject "self".
	if !strings.Contains(goSource, `UnsupportedReason("self"`) || !strings.Contains(goSource, `subject + "_airborne"`) ||
		!strings.Contains(goSource, `subject + "_rooted"`) || !strings.Contains(string(raw), `"self_rooted"`) || !strings.Contains(string(raw), `"self_airborne"`) {
		t.Fatal("self_rooted / self_airborne are not composed in Go and listed in corpse-loot.lua")
	}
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
