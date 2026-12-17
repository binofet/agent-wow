package behavior

import (
	"context"
	"testing"
)

// PR 894: Go answers a leg whose unwalkable step is where the body stands
// with the start alone plus unwalkedEdge. The entry walk must stop there,
// not travel to its own position and replan the same leg forever.
func TestEntryWalkStopsAtAStartOnlyUnwalkedEdgeLeg(t *testing.T) {
	s := entryTaskSession(t, `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=1,aliveKnown=true,alive=true,
        positionKnown=true,x=0,y=0,z=0,positionRevision="7",combatKnown=true,inCombat=false}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=1,players={["1"]=self}}
    local task=e.request({task="enter_instance",id="entry",ownerGuid="3",destinationMapId=429,
        allowedTriggerIds={3186}},obs)
    task.volume={triggerId=3186,x=100,y=0,z=0,radius=4}
    task.nativeRevision="1";task.token="same-lease";task.leaseVisit="9";task.stage="prepare"
    task.actions={sessionId="s",selfGuid="1",moving=false,traveling=false,motionUnconfirmed=false,
        interactionOwner="exploration",interactionLeaseRemainingMs="30000",
        position={known=true,mapKnown=true,mapId=1,x=0,y=0,z=0,revision="7"}}
    local v=e.step(task,obs,{pending={}},"1",false,true)
    assert(v.action.capability=="plan_route_leg")
    e.commit(task,v.action)
    local edge={from={x=0,y=0,z=0},to={x=.1,y=0,z=1.5},rise=1.5,run=.1}
    local route={sessionId="s",selfGuid="1",visitId="9",mapId=1,serverPositionRevision="7",
        start={known=true,mapKnown=true,mapId=1,x=0,y=0,z=0,revision="7"},
        endpoint={known=true,mapKnown=true,mapId=1,x=0,y=0,z=0},
        plannedPoints={{x=0,y=0,z=0}},pointCount=1,pathLength=0,
        guidanceStatus="partial_corridor",goalReached=false,unwalkedEdge=edge}
    if input.mode=="walkable_prefix" then
        -- A leg that ends at the step's base after a real walk is still offered.
        route.endpoint={known=true,mapKnown=true,mapId=1,x=20,y=0,z=0}
        route.plannedPoints={{x=0,y=0,z=0},{x=2,y=0,z=0}};route.pointCount=20;route.pathLength=20
        edge.from={x=20,y=0,z=0};edge.to={x=20.1,y=0,z=1.5}
    end
    e.on_event(task,{kind="action_result",receipt={outcome="confirmed",payload={capability="plan_route_leg",result=route}}})
    if input.mode=="walkable_prefix" then
        assert(not task.blocked and task.route==route and task.stage=="travel")
        return {ok=true}
    end
    assert(task.blocked and task.error=="route_leg_starts_at_unwalked_edge" and not task.route)
    v=e.step(task,obs,{pending={}},"1",false,true)
    assert(not v.action or v.action.capability~="travel_to" and v.action.capability~="plan_route_leg")
    -- Waypoint callers get the same refusal.
    local leg,why=e.route_leg({kind="clear_area",sessionId="s",selfGuid="1",visitId="9",mapId=1},
        {expectedPositionRevision="7"},route,true)
    assert(leg==nil and why=="route_leg_starts_at_unwalked_edge")
    return {ok=true}
`)
	for _, mode := range []string{"start_only", "walkable_prefix"} {
		decision, err := s.Decide(context.Background(), map[string]any{"mode": mode})
		if err != nil || decision.Output["ok"] != true {
			t.Fatalf("%s: output %v, error %v", mode, decision.Output, err)
		}
	}
}
