package behavior

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestEntryPartialGuidanceKeepsOriginalGoalAndNeedsActualArrival(t *testing.T) {
	s := entryTaskSession(t, `
    local e=encounter_instance_entry
    local self={guid="1",present=true,mapKnown=true,mapId=1,aliveKnown=true,alive=true,
        positionKnown=true,x=0,y=0,z=0,positionRevision="7",combatKnown=true,inCombat=false}
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=1,players={["1"]=self}}
    local task=e.request({task="enter_instance",id="entry",ownerGuid="3",destinationMapId=429,
        allowedTriggerIds={3186}},obs)
    task.volume={triggerId=3186,x=100,y=0,z=0,radius=4}
    task.nativeRevision="1";task.token="same-lease";task.leaseVisit="9";task.stage="prepare"
    local function status(x,revision)
        return {sessionId="s",selfGuid="1",moving=false,traveling=false,motionUnconfirmed=false,
            interactionOwner="exploration",interactionLeaseRemainingMs="30000",
            position={known=true,mapKnown=true,mapId=1,x=x,y=0,z=0,revision=revision}}
    end
    task.actions=status(0,"7")
    local function step(combat) return e.step(task,obs,{pending={},pending_total="0"},"1",combat==true,true) end
    local function receipt(result)
        e.on_event(task,{kind="action_result",receipt={outcome="confirmed",payload={capability=task.operation.capability,result=result}}})
    end
    local v=step()
    assert(v.action.capability=="plan_route_leg" and v.action.x>95)
    local fullX=v.action.x
    e.commit(task,v.action)
    local route={sessionId="s",selfGuid="1",visitId="9",mapId=1,serverPositionRevision="7",
        start={known=true,mapKnown=true,mapId=1,x=0,y=0,z=0,revision="7"},
        endpoint={known=true,mapKnown=true,mapId=1,x=25,y=0,z=0},
        guidanceStatus="partial_corridor",goalReached=false}
    if input.mode=="contradictory" then
        route.goalReached=true;receipt(route)
        assert(task.blocked and task.error=="route_guidance_inconsistent")
        return {ok=true}
    elseif input.mode=="unknown" then
        e.on_event(task,{kind="action_result",receipt={outcome="unknown",payload={capability="plan_route_leg"}}})
        local old=task.uncertain
        v=step();assert(not v.action and task.uncertain==old and #task.history==1 and not task.route)
        return {ok=true}
    end
    receipt(route)
    if input.mode=="combat" then
        v=step(true);assert((not v.action or v.action.capability=="instance_entry_status" or v.action.capability=="release_interaction") and not task.notifyId and task.route==route)
        return {ok=true}
    elseif input.mode=="body" then
        obs.sessionId="replacement";v=step()
        assert(not v.action and task.finishing=="body_changed" and task.route==route)
        return {ok=true}
    elseif input.mode=="visit" then
        obs.visitId="10";v=step()
        assert(not v.action and not task.notifyId and task.route==route)
        return {ok=true}
    end
    v=step()
    assert(v.action.capability=="travel_to" and v.action.x==25 and v.status.guidanceStatus=="partial_corridor")
    assert(not task.notifyId and task.volume.x==100 and not task.routeGoal)
    e.commit(task,v.action);receipt(status(25,"8"))
    self.x,self.positionRevision=25,"8"
    v=step();assert(v.action.capability=="instance_entry_status")
    e.commit(task,v.action);receipt(status(25,"8"))
    v=step()
    assert(v.action.capability=="plan_route_leg" and v.action.x>95 and not task.notifyId and not task.finishing)
    assert(math.abs(v.action.x-fullX)<.01)
    -- Only a current actor actually inside the original volume may notify it.
    task.actions=status(98,"9");self.x,self.positionRevision=98,"9"
    v=step();assert(v.action.capability=="notify_area_trigger" and v.action.triggerId==3186)
    return {ok=true}
 `)
	for _, mode := range []string{"progress", "contradictory", "unknown", "combat", "body", "visit"} {
		t.Run(mode, func(t *testing.T) {
			d, err := s.Decide(context.Background(), map[string]any{"mode": mode})
			if err != nil || d.Output["ok"] != true {
				t.Fatal(d.Output, err)
			}
		})
	}
}

func TestEntryNoSafeLegRequestsExistingGoalPlannerWithoutRetiringChild(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "goal-intent.lua"))
	if err != nil {
		t.Fatal(err)
	}
	s := entryTaskSession(t, `local goal=(function()
 `+string(raw)+`
 end)()
    local e=encounter_instance_entry
    local obs={sessionId="s",selfGuid="1",visitId="9",mapId=1,players={
        ["1"]={guid="1",present=true,mapKnown=true,mapId=1,aliveKnown=true,alive=true}}}
    goal.on_event({kind="encounter_observation",sequence="1",value=obs})
    local g={id="mission",originalRequestRef="original-owner",originalRequestSHA256="aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
        purpose="enter the requested instance",sessionId="s",selfGuid="1",visitId="9",phase="playing",serial=1,
        child={id="entry",kind="task",commandSequence="8"}}
    assert(goal.import_state({version=1,sequence="1",goal=g}))
    local task=e.request({task="enter_instance",id="entry",ownerGuid="3",destinationMapId=429,allowedTriggerIds={3186}},obs)
    task.operation={capability="plan_route_leg",sessionId="s",selfGuid="1",visitId="9",expectedPositionRevision="7"}
    local oldReceipt={outcome="failed",payload={capability="plan_route_leg",grpc_message="no verified physical prefix"}}
    e.on_event(task,{kind="action_result",receipt=oldReceipt})
    local v=e.step(task,obs,{pending={},pending_total="0"},"1",false,true)
    assert(v.status.goalStatus=="blocked" and v.status.phase=="entry_refused_inspect_before_retry" and not v.action)
    local function decorate()
        local out={task=v.status}
        goal.decorate({session_id="s",input={kind="encounter",observationSequence="1"}},obs,out)
        return out.goalIntent
    end
    local out=decorate()
    assert(out.phase=="planning" and out.plannerRequest.reason=="child_navigation_blocked")
    assert(out.child.id=="entry" and out.child.commandSequence=="8" and task.id=="entry" and task.blocked)
    local nonce=out.plannerRequest.id
    assert(decorate().plannerRequest.id==nonce and not task.finishing and not task.notifyId)
    return {ok=true}
 `)
	d, err := s.Decide(context.Background(), map[string]any{})
	if err != nil || d.Output["ok"] != true {
		t.Fatal(d.Output, err)
	}
}
