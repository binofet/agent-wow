package behavior

import (
	"context"
	"testing"
)

// Live DMW 2026-12-16 03:23-03:32: go_to committed a travel_to the host never
// entered and sat in waiting_for_travel_to until a restart. The host now
// receipts a reservation fence, but a swap, fault or epoch fence refuses even
// the rejection record. With nothing pending at the host for a bounded time,
// the write was never sent: go_to ends visibly, as not_dispatched would. A
// trimmed frame proves nothing, and a write once seen pending is uncertain.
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
    local function step(pending) now=now+500;return tasks.step(obs,{pending=pending or {},pending_total=tostring(#(pending or {})),clock={monotonicMs=now}},"13",{},false,true) end
    local v
    local row={action_id="5",outcome="transport_accepted",action={capability="travel_to",sessionId="s",selfGuid="1",visitId="9"}}
    local function abandoned()
        for _,h in ipairs(task.history or {}) do if h.abandoned then return h.abandoned end end
    end
    if input.case=="trimmed frame" then
        -- fitPendingFrame trimmed every row; pending_total still counts two.
        for _=1,40 do now=now+500;v=tasks.step(obs,{pending={},pending_total="2",pending_truncated=true,clock={monotonicMs=now}},"13",{},false,true) end
        return {ok=v.status.phase=="waiting_for_travel_to" and task.operation~=nil and not task.blocked and abandoned()==nil}
    end
    local function framed(f) now=now+500;f.clock={monotonicMs=now};return tasks.step(obs,f,"13",{},false,true) end
    local history={action_id="2",outcome="unknown",action={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",token="t"}}
    if input.case=="unknown history" then
        -- A long-running session keeps retained UNKNOWNs in pending_total for
        -- good; pending_active says nothing is in flight, and an UNKNOWN row
        -- is an earlier operation, not this one.
        repeat v=framed({pending={history},pending_total="5",pending_active="0",pending_truncated=true})
        until v.status.phase~="waiting_for_travel_to" or now>20000
        return {ok=abandoned()=="write_never_entered_with_nothing_pending" and task.blockedBy=="travel_to"}
    end
    if input.case=="old host" then
        -- A host from before pending_total sends only pending; empty is complete.
        repeat v=framed({pending={}}) until v.status.phase~="waiting_for_travel_to" or now>20000
        return {ok=abandoned()=="write_never_entered_with_nothing_pending" and task.blockedBy=="travel_to"}
    end
    if input.case=="active trimmed" then
        for _=1,40 do v=framed({pending={},pending_total="3",pending_active="1",pending_truncated=true}) end
        return {ok=v.status.phase=="waiting_for_travel_to" and abandoned()==nil}
    end
    if input.case=="other token" then
        -- Another lease's travel_to in flight is not this write.
        local other={action_id="6",outcome="transport_accepted",action={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",token="other"}}
        for _=1,3 do framed({pending={other},pending_total="1",pending_active="1"}) end
        repeat v=framed({pending={},pending_total="0",pending_active="0"}) until v.status.phase~="waiting_for_travel_to" or now>30000
        return {ok=abandoned()=="write_never_entered_with_nothing_pending"}
    end
    if input.case=="slow write" then
        -- Entered and in flight for 10 s, then its own receipt arrives.
        for _=1,20 do v=step({row}) end
        if v.status.phase~="waiting_for_travel_to" or abandoned() then return {ok=false,why="slow write abandoned"} end
        tasks.on_event({kind="action_result",receipt={action_id="5",outcome="confirmed",payload={capability="travel_to",
            transport_written=true,result={reason="exploration_started"}}}})
        for _=1,10 do v=step() end
        local h=task.history[#task.history]
        return {ok=abandoned()==nil and task.error~="operation_never_entered" and not (task.blockedBy=="travel_to" and task.error=="operation_never_entered") and
            h and h.receipt and h.receipt.action_id=="5"}
    end
    if input.case=="seen then unmatched" then
        -- Entered, then the ledger empties with no receipt this task matched:
        -- its result went elsewhere, so the write is uncertain, not "not sent".
        for _=1,3 do step({row}) end
        for _=1,10 do v=step() end
        return {ok=abandoned()=="write_receipt_unmatched" and task.uncertain and task.uncertain.capability=="travel_to" and
            task.error=="operation_receipt_unmatched" and not task.blocked and task.operation==nil}
    end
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
	for _, scenario := range []string{"never entered", "host busy", "late receipt", "trimmed frame", "slow write", "seen then unmatched", "unknown history", "active trimmed", "other token", "old host"} {
		t.Run(scenario, func(t *testing.T) {
			decision, err := entryTaskSession(t, body).Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil || decision.Output["ok"] != true {
				t.Fatalf("output %v, error %v", decision.Output, err)
			}
		})
	}
}
