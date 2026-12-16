package behavior

import (
	"context"
	"testing"
)

// Live 2026-12-13 09:41 (DMW_REPORT.md): after a manual hop, a cancelled go_to
// sat in waiting_for_instance_entry_status. cancel_task did not clear it; only
// a tank restart did. The cancel's own cleanup read was the operation that
// never answered, and nothing bounded it on an unchanged visit.
func TestCanceledGoToDoesNotWaitForeverOnUnansweredStatusRead(t *testing.T) {
	const body = `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=true,
        movementKnown=true,moving=false,positionKnown=true,positionRevision="12",x=4.61,y=834.70,z=-31.74}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=429,players={["1"]=self}}
    local task=e.request({task="go_to",id="hop-walk",mapId=429,x=20,y=840,z=-31},obs)
    task.token="original";task.leaseVisit="9"
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local now=1000
    local function step(pending) now=now+500;return tasks.step(obs,{pending=pending or {},pending_total=tostring(#(pending or {})),clock={monotonicMs=now}},"13",{},false,true) end
    if input.case=="active" then
        -- An ordinary route-start read: unanswered, it is read again.
        local v=step();assert(v.action and v.action.capability=="instance_entry_status")
        tasks.commit(v,v.action)
        local waited=0
        while true do
            v=step();waited=waited+1;assert(waited<20,"read never bounded")
            if v.status.phase~="waiting_for_instance_entry_status" then break end
        end
        return {ok=v.action~=nil and v.action.capability=="instance_entry_status" and waited>=6 and
            task.history[#task.history].abandoned=="read_unanswered_with_nothing_pending"}
    end
    tasks.on_event({kind="command",sequence="12",value={task="cancel_task",id="hop-walk"}})
    local v=step();assert(v.action and v.action.capability=="instance_entry_status","cancel reads its lease first")
    tasks.commit(v,v.action)
    assert(task.operation.cleanup==true)
    assert(step().status.phase=="waiting_for_instance_entry_status")
    if input.case=="host busy" then
        -- Something really is in flight at the host: keep waiting.
        for _=1,40 do v=step({7}) end
        return {ok=v.status.phase=="waiting_for_instance_entry_status" and task.operation~=nil}
    end
    if input.case=="late answer" then
        for _=1,3 do step() end
        tasks.on_event({kind="action_result",receipt={outcome="confirmed",payload={capability="instance_entry_status",
            result={sessionId="s",selfGuid="1",interactionOwner="",position={known=true,mapKnown=true,mapId=429}}}}})
        v=step()
        local state=tasks.export_state().data
        return {ok=state.current==nil and state.last.reason=="canceled" and state.retired["hop-walk"]=="canceled" and task.cleanupUnreconciled==nil}
    end
    local steps=0
    while tasks.export_state().data.current do
        v=step();steps=steps+1
        if v.action then tasks.commit(v,v.action) end
        assert(steps<60,"cancelled go_to still held after 30 s: "..tostring(v.status and v.status.phase))
    end
    local state=tasks.export_state().data
    -- The lease token is left exactly as it was: nothing is released on a guess.
    return {ok=state.last.reason=="canceled" and state.retired["hop-walk"]=="canceled" and
        task.cleanupUnreconciled=="status_read_unanswered" and task.cleanupUnanswered==2 and
        task.token=="original" and steps<=20}
`
	for _, scenario := range []string{"canceled", "host busy", "late answer", "active"} {
		t.Run(scenario, func(t *testing.T) {
			decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil || decision.Output["ok"] != true {
				t.Fatalf("output %v, error %v", decision.Output, err)
			}
		})
	}
}
