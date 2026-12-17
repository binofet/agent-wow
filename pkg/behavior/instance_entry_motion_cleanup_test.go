package behavior

import (
	"context"
	"testing"
)

func TestUncertainDestinationExplicitCleanup(t *testing.T) {
	s := entryTaskSession(t, `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=429,aliveKnown=true,alive=true,
        movementKnown=true,moving=false,positionKnown=true,positionEstimated=true,positionRevision="12",x=0,y=0,z=0}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=429,players={["1"]=self},
        navigation={motionUnconfirmed=true},recovery={motionPending=true}}
    local task=e.request({task="go_to",id="old-walk",mapId=429,x=20,y=0,z=0},obs)
    local travel={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",mapId=429,token="original",x=20,y=0,z=0}
    task.stage="travel";task.token="original";task.leaseVisit="9";task.operation=travel
    local old={action_id="2922",outcome="settled_unverified",payload={capability="travel_to",phase="travel_to_returned",
        transport_written=true,reconciliationRequired=true,result={sessionId="s",selfGuid="1",motionUnconfirmed=true,
            moving=false,traveling=false,lastTransportFailure={sequence="2130",opcode=183,outcomeUnknown=false,
                error="ground STOP transport scope is absent or no longer current"}}}}
    e.on_event(task,{kind="action_result",sequence="10",receipt=old})
    assert(task.uncertain==travel and task.operation==nil and task.history[1].receipt==old)
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    tasks.on_event({kind="encounter_observation",sequence="11",value=obs})
    if input.case~="active" then
        if input.case=="superseded" then
            tasks.on_event({kind="command",sequence="12",value={task="go_to",id="new-walk",mapId=429,x=30,y=0,z=0}})
        else tasks.on_event({kind="command",sequence="12",value={task="cancel_task",id="old-walk"}}) end
    end
    local function step() return tasks.step(obs,{pending={},pending_total="0"},"13",{},false,true) end
    if input.case=="foreign body" then obs.sessionId="replacement"
    elseif input.case=="foreign visit" then obs.visitId="10"
    elseif input.case=="active" then
    elseif input.case=="pending" then
        local v=tasks.step(obs,{pending={7}},"13",{},false,true)
        return {ok=not v.action and task.uncertain==travel and not task.travelCleanup}
    end
    local v=step()
    if input.case=="foreign body" or input.case=="foreign visit" or input.case=="active" then
        return {ok=not v.action and task.uncertain==travel and not task.travelCleanup}
    end
    assert(v.action and v.action.capability=="stop_movement", "cancel must propose a distinct STOP")
    assert(v.action.targetGuid=="1" and v.action.rangeYards==0 and v.action.visitId=="9")
    local request=tasks.commit(v,v.action)
    assert(type(request)=="string" and request~="" and task.operation.capability=="stop_movement")
    assert(tasks.import_state(tasks.export_state()))
    assert(not step().action, "committed cleanup must not replay")
    local function stop_receipt(case)
        local p={capability="stop_movement",policy_request_id=request,self_guid="1",target_guid="1",visit_id="9",
            phase="transport_written",transport_written=true,effect_observed=false,sequence_id="0"}
        local r={action_id="3000",outcome="settled_unverified",payload=p}
        if case=="unknown" then r.outcome="unknown";p.phase="transport_unconfirmed_no_retry";p.transport_written=false
        elseif case=="refused" then r.outcome="not_dispatched";p.phase="admission_rejected";p.transport_written=false
        elseif case=="wrong request" then p.policy_request_id="another"
        elseif case=="wrong target" then p.target_guid="5"
        elseif case=="wrong visit" then p.visit_id="10"
        elseif case=="ambiguous" then p.correlation_ambiguous=true end
        tasks.on_event({kind="action_result",sequence="14",receipt=r})
    end
    stop_receipt(input.case)
    if input.case=="independent defense" then
        local defense={capability="heal",sessionId="s",selfGuid="1",visitId="9",targetGuid="1",spellId=19242}
        assert(tasks.allow(step(),obs,defense))
        tasks.commit(step(),defense)
        assert(task.operation==nil)
        tasks.on_event({kind="action_result",sequence="14",receipt={action_id="3001",outcome="unknown",payload={capability="heal"}}})
        assert(task.uncertain==travel and #task.history==1)
    end
    assert(task.history[1].receipt==old and old.payload.reconciliationRequired==true and task.uncertain==travel)
    assert(tasks.import_state(tasks.export_state()))
    local function observation(sequence)
        obs.navigation.motionUnconfirmed=false;obs.recovery.motionPending=false
        obs.targetMovement={targetGuid="1",visitId="9",phase="stopped",ready=true}
        if input.case=="native target mismatch" then obs.targetMovement.targetGuid="5"
        elseif input.case=="native visit mismatch" then obs.targetMovement.visitId="10"
        elseif input.case=="native not ready" then obs.targetMovement.ready=false
        elseif input.case=="native still moving" then obs.targetMovement.phase="approaching"
        elseif input.case=="unknown motion" then obs.navigation.motionUnconfirmed=true
        elseif input.case=="pending native motion" then obs.recovery.motionPending=true
        elseif input.case=="missing navigation" then obs.navigation=nil
        elseif input.case=="missing recovery" then obs.recovery=nil end
        tasks.on_event({kind="encounter_observation",sequence=sequence,value=obs})
    end
    if input.case=="scope replaced then restored" then
        obs.sessionId="replacement"
        observation("15")
        obs.sessionId="s"
        observation("16")
    elseif input.case=="visit replaced then restored" then
        obs.visitId="10"
        observation("15")
        obs.visitId="9"
        observation("16")
    elseif input.case=="stale proof" then observation("13")
    else
        if input.case=="moving" then self.moving=true
        elseif input.case=="inferred" then self.positionInferred=true end
        observation("15")
    end
    v=step()
    if input.case~="success" and input.case~="superseded" and input.case~="independent defense" then
        assert(task.uncertain==travel and task.history[1].receipt==old and not v.done)
        assert(not v.action, "failed or unbound cleanup must never resend")
        return {ok=true}
    end
    assert(not task.uncertain and v.action.capability=="instance_entry_status")
    tasks.commit(v,v.action)
    tasks.on_event({kind="action_result",sequence="16",receipt={outcome="confirmed",payload={capability="instance_entry_status",
        result={sessionId="s",selfGuid="1",interactionOwner="exploration",position={known=true,mapKnown=true,mapId=429}}}}})
    v=step();assert(v.action.capability=="release_interaction" and v.action.token=="original")
    tasks.commit(v,v.action)
    tasks.on_event({kind="action_result",sequence="17",receipt={outcome="confirmed",payload={capability="release_interaction",phase="interaction_released"}}})
    v=step()
    local retired=tasks.export_state().data.retired["old-walk"].task
    assert(retired.history[1].receipt==old and retired.travelCleanup.original.uncertain.capability==travel.capability and
        retired.travelCleanup.original.history[1].receipt.action_id==old.action_id and retired.travelCleanup.original.token=="original")
    assert(retired.travelCleanup.proof.sequence=="15" and retired.travelCleanup.receipt.action_id=="3000")
    assert(tasks.import_state(tasks.export_state()))
    if input.case=="superseded" then
        v=step();assert(v.task.id=="new-walk" and v.action.capability=="instance_entry_status")
    end
    return {ok=true}
 `)
	for _, c := range []string{"success", "superseded", "independent defense", "active", "foreign body", "foreign visit", "pending", "unknown", "refused", "wrong request", "wrong target", "wrong visit", "ambiguous", "stale proof", "moving", "inferred", "scope replaced then restored", "visit replaced then restored", "native target mismatch", "native visit mismatch", "native not ready", "native still moving", "unknown motion", "pending native motion", "missing navigation", "missing recovery"} {
		t.Run(c, func(t *testing.T) {
			d, err := s.Decide(context.Background(), map[string]any{"case": c})
			if err != nil || d.Output["ok"] != true {
				t.Fatal(d.Output, err)
			}
		})
	}
}
