package behavior

import (
	"context"
	"testing"
)

// Live DMW 2026-12-16 03:23-03:32: go_to committed a travel_to the host never
// entered and sat in waiting_for_travel_to until a restart. The host now
// receipts a reservation fence, but a swap, fault or epoch fence refuses even
// the rejection record. With nothing pending at the host for a bounded time,
// the write was never sent: go_to ends visibly, as not_dispatched would.
func TestGoToEndsAWriteTheHostNeverEntered(t *testing.T) {
	const body = `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=true,
        movementKnown=true,moving=false,positionKnown=true,positionRevision="12",x=4.61,y=834.70,z=-31.74}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=429,players={["1"]=self}}
    local task=e.request({task="go_to",id="walk",mapId=429,x=20,y=840,z=-31},obs)
    task.token="t";task.leaseVisit="9";task.stage="travel"
    task.operation={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",mapId=429,token="t",x=20,y=840,z=-31}
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local now=1000
    local function step(pending) now=now+500;return tasks.step(obs,{pending=pending or {},clock={monotonicMs=now}},"13",{},false,true) end
    local v
    if input.case=="host busy" then
        -- The host holds an action: its receipt is still coming.
        for _=1,40 do v=step({7}) end
        return {ok=v.status.phase=="waiting_for_travel_to" and task.operation~=nil and not task.blocked}
    end
    if input.case=="late receipt" then
        step();step()
        tasks.on_event({kind="action_result",receipt={outcome="not_dispatched",payload={capability="travel_to",
            admissionRejected=true,transport_written=false,error="behavior writer fenced"}}})
        v=step()
        return {ok=task.operation==nil and task.blocked==true and task.blockedBy=="travel_to" and task.error=="behavior writer fenced"}
    end
    local waited=0
    repeat v=step();waited=waited+1
        if waited>=20 then return {ok=false,why="never bounded"} end
    until not v.status or v.status.phase~="waiting_for_travel_to"
    local last=task.history[#task.history]
    return {ok=waited>=6 and task.operation==nil and task.blocked==true and task.blockedBy=="travel_to" and
        task.error=="operation_never_entered" and last.abandoned=="write_never_entered_with_nothing_pending" and
        last.operation.capability=="travel_to", phase=v.status.phase}
`
	for _, scenario := range []string{"never entered", "host busy", "late receipt"} {
		t.Run(scenario, func(t *testing.T) {
			decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil || decision.Output["ok"] != true {
				t.Fatalf("output %v, error %v", decision.Output, err)
			}
		})
	}
}
