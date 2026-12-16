package behavior

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

// A retained UNKNOWN stays in frame.pending and pending_total for good, and
// fitPendingFrame can trim the rows to zero while a cast is in flight.
// spell-invocation's idle gates read pending_active: a trimmed frame is not
// idle, and an UNKNOWN in history neither archives-early nor refuses a
// chained cast (existing_cast_outcome_unsettled) nor holds a new press.
func TestSpellInvocationIdleGatesReadPendingActive(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "spell-invocation.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local si=(function()\n" + string(data) + "\nend)()\n" + `
return {on_event=function() return true end,
 export_state=function() return {version=1,data={}} end,import_state=function() return true end,
 decide=function(f)
  local input=f.input
  local obs={sessionId="s",selfGuid="1",visitId="9",
    players={["1"]={guid="1",present=true,aliveKnown=true,alive=true,movementKnown=true,moving=false}}}
  local unknown={action_id="5",outcome="unknown",action={capability="cast_spell",sessionId="s",selfGuid="1"}}
  local function frame(pending,total,active,truncated)
    return {session_id="s",clock={monotonicMs=1000},input={kind="encounter",observationSequence="10",
      observationSequences={corpse_loot="11"}},pending=pending,pending_total=total,pending_active=active,pending_truncated=truncated}
  end
  si.on_event({kind="encounter_observation",sequence="10",value=obs})
  si.on_event({kind="command",value={task="cast_spell",id="c1",spellId=133}})
  local a=si.propose(frame({},"0","0"),obs,"10")
  if not a then return {ok=false,why="first cast not proposed"} end
  si.commit(a)
  if input.case~="unknown history" then
    -- Accepted at the host, result still coming: it has its action ID.
    si.on_event({kind="action_result",receipt={action_id="5",outcome="transport_accepted",
      payload={capability="cast_spell",policy_request_id="spell:cast:c1",spell_id=133}}})
  else
    si.on_event({kind="action_result",receipt={action_id="5",outcome="unknown",
      payload={capability="cast_spell",policy_request_id="spell:cast:c1",spell_id=133}}})
  end
  si.on_event({kind="corpse_loot_observation",sequence="11",value={sessionId="s",selfGuid="1",visitId="9",
    actions={sessionId="s",selfGuid="1"},self={guid="1",present=true,channelSpellKnown=true,channelSpellId=0,
    channelObjectKnown=true,channelObjectGuid="0"}}})
  si.on_event({kind="command",value={task="cast_spell",id="c2",spellId=133}})
  local st
  if input.case=="unknown history" then
    -- Only the retained UNKNOWN is in the ledger: the caster is idle.
    local fr=frame({unknown},"1","0",false)
    si.capture(fr)
    st=si.export_state().data
    if not (st.current and st.current.id=="c2" and st.archived and st.archived.c1 and st.error==nil) then
      return {ok=false,why="chained cast refused",err=st.error}
    end
    local b=si.propose(fr,obs,"10")
    return {ok=b~=nil and b.spellId==133,why="new press held by UNKNOWN history"}
  end
  -- c1 is in flight; fitPendingFrame trimmed its row.
  local fr=input.case=="trimmed" and frame({},"1","1",true) or frame({},"1",nil,true)
  si.capture(fr)
  st=si.export_state().data
  return {ok=st.current and st.current.id=="c1" and st.current.actionId=="5" and not (st.archived and st.archived.c1) and
    st.error=="existing_cast_outcome_unsettled",why="in-flight predecessor archived early"}
 end}`
	for _, scenario := range []string{"unknown history", "trimmed", "trimmed old host"} {
		t.Run(scenario, func(t *testing.T) {
			s, err := NewSession(context.Background(), "s", source)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			d, err := s.Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil || d.Output["ok"] != true {
				t.Fatalf("output %v, error %v", d.Output, err)
			}
		})
	}
}

// The cancel of an issued cast with no reservation or receipt withdraws its
// movement grant only when nothing is in flight: retained UNKNOWN history
// must not hold the grant forever, and a trimmed frame is not idle.
func TestSpellInvocationUnreceiptedCancelReleaseReadsPendingActive(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "behaviors", "spell-invocation.lua"))
	if err != nil {
		t.Fatal(err)
	}
	source := "local si=(function()\n" + string(data) + "\nend)()\n" + `
return {on_event=function() return true end,
 export_state=function() return {version=1,data={}} end,import_state=function() return true end,
 decide=function(f)
  local input=f.input
  local binding={sessionId="s",selfGuid="1",visitId="9"}
  assert(si.import_state({version=1,data={seen={c1="issued"},current={id="c1",spellId=10,binding=binding,issued=true,
    requestId="spell:cast:c1",cancelRequested=true,phase="awaiting_cast_receipt",preparation={owner="spell-cast",token="tok"}}}}))
  local obs={sessionId="s",selfGuid="1",visitId="9",navigation={movementOwner={active=true,owner="spell-cast",remainingMs=2500}},
    players={["1"]={guid="1",present=true,aliveKnown=true,alive=true,movementKnown=true,moving=false}}}
  si.on_event({kind="encounter_observation",sequence="10",value=obs})
  si.on_event({kind="corpse_loot_observation",sequence="11",value={sessionId="s",selfGuid="1",visitId="9",
    actions={sessionId="s",selfGuid="1"},self={guid="1",present=true,channelSpellKnown=true,channelSpellId=0,
    channelObjectKnown=true,channelObjectGuid="0"}}})
  local unknown={action_id="5",outcome="unknown",action={capability="cast_spell",sessionId="s",selfGuid="1"}}
  local fr={session_id="s",clock={monotonicMs=1000},input={kind="encounter",observationSequence="10",
    observationSequences={corpse_loot="11"}}}
  if input.case=="unknown history" then fr.pending,fr.pending_total,fr.pending_active={unknown},"1","0"
  else fr.pending,fr.pending_total,fr.pending_active,fr.pending_truncated={},"1","1",true end
  local a,st=si.maintain(fr,obs,"10")
  local releasing=a~=nil and a.capability=="movement_owner" and a.mode=="release"
  if input.case=="unknown history" then return {ok=releasing,phase=st and st.preparation and st.preparation.phase} end
  return {ok=not releasing,phase=st and st.preparation and st.preparation.phase}
 end}`
	for _, scenario := range []string{"unknown history", "trimmed"} {
		t.Run(scenario, func(t *testing.T) {
			s, err := NewSession(context.Background(), "s", source)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			d, err := s.Decide(context.Background(), map[string]any{"case": scenario})
			if err != nil || d.Output["ok"] != true {
				t.Fatalf("output %v, error %v", d.Output, err)
			}
		})
	}
}
