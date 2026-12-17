package behavior

import (
	"context"
	"testing"
)

// Grommash, review of 904: a go_to travel_to fenced at reservation was never
// sent. The go_to proposes the same leg again (at most three times) instead
// of ending blocked; a fourth fence, or any other refusal, still blocks.
func TestGoToRetriesATravelFencedAtReservation(t *testing.T) {
	s := entryTaskSession(t, `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=true,
        movementKnown=true,moving=false,positionKnown=true,positionEstimated=true,positionRevision="12",x=0,y=0,z=0}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=429,players={["1"]=self}}
    local task=e.request({task="go_to",id="walk",mapId=429,x=20,y=0,z=0},obs)
    task.stage="travel";task.token="t";task.leaseVisit="9"
    task.route={start={x=0,y=0,z=0,revision="12"},endpoint={x=20,y=0,z=0},serverPositionRevision="12"}
    local function fence(phase)
        local travel={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",mapId=429,token="t",x=20,y=0,z=0}
        task.operation=travel
        e.on_event(task,{kind="action_result",sequence="20",receipt={action_id="1",outcome="not_dispatched",
            payload={capability="travel_to",admissionPhase=phase,transport_written=false,
                error="behavior writer fenced at reservation"}}})
    end
    for i=1,3 do
        fence("reservation")
        if task.blocked or task.stage~="travel" or task.operation or not task.route then
            return {ok=false,why="fence "..i.." ended the go_to: "..tostring(task.error)}
        end
    end
    fence("reservation")
    if not task.blocked then return {ok=false,why="a fourth fence must block"} end
    task.blocked=nil;task.error=nil;task.fenceRetries=0
    fence("dispatch")
    if not task.blocked then return {ok=false,why="a refusal outside reservation must block"} end
    return {ok=true}
`)
	d, err := s.Decide(context.Background(), map[string]any{})
	if err != nil || d.Output["ok"] != true {
		t.Fatal(d.Output, err)
	}
}
