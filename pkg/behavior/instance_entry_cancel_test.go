package behavior

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func entryTaskSession(t *testing.T, decideBody string) *Session {
	t.Helper()
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", "behaviors", name+".lua"))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	source := "local encounter_instance_entry=(function()\n" + read("instance-entry") +
		"\nend)()\nlocal tasks=(function()\n" + read("encounter-tasks") + "\nend)()\n" +
		`return {on_event=tasks.on_event,export_state=tasks.export_state,import_state=tasks.import_state,
decide=function(frame)
    local input=frame.input
` + decideBody + "\nend}"
	session, err := NewSession(context.Background(), "s", source)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(session.Close)
	return session
}

func TestCanceledEntryWalkAfterIndependentWorldTransfer(t *testing.T) {
	session := entryTaskSession(t, `
    local op={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",mapId=0,token="original"}
    local task={id="front",kind="enter_instance",sessionId="s",selfGuid="1",ownerGuid="3",
        visitId="9",mapId=0,destinationMapId=70,allowedTriggerIds={286},stage="travel",serial=0,
        token="original",leaseVisit="9",finishing="canceled",history={{id="prior-receipt"}}}
    task[input.field]=op
    local self={guid="1",present=true,mapKnown=true,mapId=70}
    local obs={sessionId="s",selfGuid="1",visitId="10",mapId=70,players={["1"]=self}}
    local frame={pending={},pending_total="0"}
    if input.case=="pending" then frame.pending={42}
    elseif input.case=="source" then obs.visitId="9";obs.mapId=0;self.mapId=0
    elseif input.case=="stale" then obs.visitId="8"
    elseif input.case=="other destination" then obs.mapId=1;self.mapId=1
    elseif input.case=="other body" then obs.selfGuid="5"
    elseif input.case=="no body" then self.present=false
    elseif input.case=="other token" then op.token="other"
    elseif input.case=="other operation" then op.capability="move_body"
    elseif input.case=="active" then task.finishing=nil
    elseif input.case=="trigger sent" then task.notifyId="front:1" end
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local function step()
        return tasks.step(obs,frame,1,{},false,true)
    end
    local v=step()
    if input.case~="arrived" then
        local state=tasks.export_state().data
        return {held=v.hold==true and state.current~=nil and state.current[input.field]==op and
            state.current.canceledApproach==nil and v.action==nil and state.retired.front==nil}
    end
    assert(v.action.capability=="instance_entry_status" and v.action.visitId=="10")
    tasks.commit(v,v.action)
    tasks.on_event({kind="action_result",receipt={outcome="confirmed",payload={
        capability="instance_entry_status",result={sessionId="s",selfGuid="1",position={mapKnown=true,mapId=70}}}}})
    v=step()
    local saved=tasks.export_state()
    assert(tasks.import_state(saved))
    local state=tasks.export_state().data
    local old=state.retired.front.task
    return {retired=state.current==nil and v.action==nil and state.last.reason=="canceled" and
        old.destinationVisit==nil and old.notifyId==nil and old.canceledApproach.observedVisit=="10" and
        old.canceledApproach[input.field]==op and old.history[1].id=="prior-receipt" and old.lastLease.token=="original"}
`)
	for _, field := range []string{"operation", "uncertain"} {
		for _, scenario := range []string{"arrived", "pending", "source", "stale", "other destination", "other body", "no body", "other token", "other operation", "active", "trigger sent"} {
			t.Run(field+"/"+scenario, func(t *testing.T) {
				decision, err := session.Decide(context.Background(), map[string]any{"field": field, "case": scenario})
				out := decision.Output
				key := "held"
				if scenario == "arrived" {
					key = "retired"
				}
				if err != nil || out[key] != true {
					t.Fatalf("%s: output %v, error %v", key, out, err)
				}
			})
		}
	}
}

func TestCanceledEntryRetiresOnlyItsOwnObsoleteLease(t *testing.T) {
	session := entryTaskSession(t, `
    local walk={capability="travel_to",sessionId="s",selfGuid="1",visitId="9",mapId=0,token="original"}
    local task={id="front",kind="enter_instance",sessionId="s",selfGuid="1",ownerGuid="3",visitId="9",
        mapId=0,destinationMapId=70,allowedTriggerIds={286},stage="travel",serial=0,token="original",
        leaseVisit="9",finishing="canceled",history={{id="original-receipt"}},uncertain=walk}
    local self={guid="1",present=true,mapKnown=true,mapId=70}
    local obs={sessionId="s",selfGuid="1",visitId="10",mapId=70,players={["1"]=self}}
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local function step() return tasks.step(obs,{pending={},pending_total="0"},1,{},false,true) end
    local function status(view,owner)
        assert(view.action.capability=="instance_entry_status" and view.action.visitId==obs.visitId)
        tasks.commit(view,view.action)
        -- A late travel response cannot be consumed by the new status request.
        tasks.on_event({kind="action_result",receipt={outcome="unknown",payload={capability="travel_to"}}})
        assert(task.operation.capability=="instance_entry_status")
        tasks.on_event({kind="action_result",receipt={outcome="confirmed",payload={
            capability="instance_entry_status",result={sessionId="s",selfGuid="1",interactionOwner=owner,
                position={known=true,mapKnown=true,mapId=obs.mapId}}}}})
    end
    if input.anotherVisit then
        status(step(),"")
        self.mapId,obs.mapId,obs.visitId=input.nextMap,input.nextMap,"11"
        status(step(),"")
        assert(tasks.import_state(tasks.export_state()))
        obs.visitId="10"
        assert(step().status.phase=="waiting_for_destination_observation")
        obs.visitId="11"
    else
        status(step(),"exploration")
        local v=step()
        assert(v.action.capability=="release_interaction" and v.action.token=="original")
        tasks.commit(v,v.action)
        local p={capability="release_interaction",phase="admission_rejected",transport_written=false,
            self_guid="1",visit_id="10",grpc_status="FailedPrecondition",grpc_message="interaction lease does not match"}
        local outcome="not_dispatched"
        if input.case=="uncertain STOP" then outcome="unknown";p.phase="dispatch_unconfirmed_no_retry"
        elseif input.case=="owed STOP" then p.grpc_message="interaction movement stop unconfirmed"
        elseif input.case=="written" then p.transport_written=true
        elseif input.case=="foreign visit" then p.visit_id="11"
        elseif input.case=="foreign body" then p.self_guid="3" end
        tasks.on_event({kind="action_result",receipt={action_id="24",outcome=outcome,payload=p}})
        assert(tasks.import_state(tasks.export_state()))
        if input.case~="replaced lease" then
            local held=step()
            return {ok=held.hold==true and task.token=="original" and task.lastLease==nil and
                task.canceledApproach.uncertain==walk and (not held.action or held.action.capability=="instance_entry_status")}
        end
    end
    local v=step()
    local retired=tasks.export_state().data.retired.front
    assert(retired and retired.task.canceledApproach.uncertain==walk and retired.task.canceledApproach.observedVisit=="10")
    local lease=retired.task.lastLease
    return {ok=v.action==nil and v.status.reason=="canceled" and retired.task.destinationVisit==nil and
        retired.task.notifyId==nil and retired.task.history[1].id=="original-receipt" and
        lease.token=="original" and lease.visitId=="9" and lease.absentOrReplacedObserved==true and
        (input.anotherVisit and retired.task.canceledApproach.cleanupVisit=="11" or
         lease.releaseRefusal and lease.releaseRefusal.action_id=="24" and lease.releaseRefusal.payload.transport_written==false)}
`)
	for _, scenario := range []struct {
		name       string
		movedAgain bool
		nextMap    int
	}{
		{"same map later visit", true, 70}, {"left after arrival", true, 0},
		{"replaced lease", false, 0}, {"uncertain STOP", false, 0}, {"owed STOP", false, 0},
		{"written", false, 0}, {"foreign visit", false, 0}, {"foreign body", false, 0},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			decision, err := session.Decide(context.Background(), map[string]any{"case": scenario.name, "anotherVisit": scenario.movedAgain, "nextMap": scenario.nextMap})
			out := decision.Output
			if err != nil || out["ok"] != true {
				t.Fatalf("cleanup: %v, %v", out, err)
			}
		})
	}
}

// A trigger-observation read issued on the source visit can lose its reply
// across the transfer. With nothing pending at the host it must not hold the
// task forever; with the read still pending it must keep waiting.
func TestEntryReadFromAnEndedVisitIsReissuedOnTheCurrentVisit(t *testing.T) {
	session := entryTaskSession(t, `
    local op={capability="area_trigger_observation",sessionId="s",selfGuid="1",visitId="9"}
    local task={id="front",kind="enter_instance",sessionId="s",selfGuid="1",ownerGuid="3",
        visitId="9",mapId=0,destinationMapId=70,allowedTriggerIds={286},stage="observe_trigger",serial=0,
        notifyId="front:1",native={phase="written_waiting_destination",pending=true,transportWritten=true,visitId="9"},
        operation=op,history={}}
    local self={guid="1",present=true,mapKnown=true,mapId=70}
    local obs={sessionId="s",selfGuid="1",visitId="10",mapId=70,players={["1"]=self}}
    local frame={pending={},pending_total="0"}
    if input.case=="pending" then frame.pending={42} end
    if input.case=="same visit" then obs.visitId="9";obs.mapId=0;self.mapId=0 end
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local v=tasks.step(obs,frame,1,{},false,true)
    local cur=tasks.export_state().data.current
    return {phase=v.status and v.status.phase,read=v.action and v.action.capability,readVisit=v.action and v.action.visitId,
        abandoned=cur and cur.history[1] and cur.history[1].abandoned,kept=cur and cur.operation~=nil}
`)
	for scenario, want := range map[string]map[string]any{
		"ended":      {"read": "area_trigger_observation", "readVisit": "10", "abandoned": "read_visit_ended_without_reply"},
		"pending":    {"phase": "waiting_for_area_trigger_observation", "kept": true},
		"same visit": {"phase": "waiting_for_area_trigger_observation", "kept": true},
	} {
		t.Run(scenario, func(t *testing.T) {
			decision, err := session.Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range want {
				if decision.Output[k] != v {
					t.Fatalf("%s: want %v, output %v", k, v, decision.Output)
				}
			}
		})
	}
}

// Live in Dire Maul West, entries left over from an earlier wipe recovery
// stayed current after the body was teleported again: a refused or cancelled
// entry on an ended visit, and an arrived entry whose destination visit had
// ended. Each kept the slot forever, so the next enter_instance never started.
func TestEntryOnAnEndedVisitRetiresInsteadOfHoldingTheSlot(t *testing.T) {
	session := entryTaskSession(t, `
    local task={id="front",kind="enter_instance",sessionId="s",selfGuid="1",ownerGuid="3",
        visitId="9",mapId=1,destinationMapId=429,allowedTriggerIds={3186},stage="prepare",serial=0,history={}}
    local self={guid="1",present=true,mapKnown=true,mapId=1,aliveKnown=true,alive=true}
    local obs={sessionId="s",selfGuid="1",visitId="11",mapId=1,players={["1"]=self}}
    local frame={pending={},pending_total="0"}
    if input.case=="refused" then task.blocked=true;task.error="area_trigger_not_sent" end
    if input.case=="canceled" then task.finishing="canceled" end
    if input.case=="arrived" then task.destinationVisit="10";task.stage="regroup" end
    if input.case=="running" then end
    if input.case=="pending" then task.finishing="canceled";frame.pending={42} end
    assert(tasks.import_state({version=1,data={current=task,retired={}}}))
    local v=tasks.step(obs,frame,1,{},false,true)
    local d=tasks.export_state().data
    return {phase=v.status and v.status.phase,reason=v.status and v.status.reason,current=d.current~=nil}
`)
	for scenario, want := range map[string]map[string]any{
		"refused":  {"phase": "blocked", "reason": "area_trigger_not_sent", "current": false},
		"canceled": {"phase": "complete", "reason": "canceled", "current": false},
		"arrived":  {"phase": "complete", "reason": "destination_visit_ended", "current": false},
		"running":  {"phase": "unlinked_visit_change_custody_retained", "current": true},
		"pending":  {"phase": "unlinked_visit_change_custody_retained", "current": true},
	} {
		t.Run(scenario, func(t *testing.T) {
			decision, err := session.Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range want {
				if decision.Output[k] != v {
					t.Fatalf("%s: want %v, output %v", k, v, decision.Output)
				}
			}
		})
	}
}
