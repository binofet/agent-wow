-- Run from the repository root with lua dev/test_offmesh_patrol.lua.
-- The closer teammate is four yards east. A southbound patrol reaches
-- the last part of a jump that way. The teammate to the north is clear.
byte_at=string.byte
local function unit(g,x,y,z)
    return {guid=g,x=x,y=y,z=z,present=true,aliveKnown=true,alive=true,levelKnown=true,level=60,
        combatKnown=true,mapId=429,mapKnown=true,positionKnown=true,positionRevision="7",
        movementKnown=true,groundRunSpeed=7,orientation=0}
end
local function check(yBefore,yAfter,z,expected,newHostile)
    local m=assert(loadfile("behaviors/encounter-tasks.lua"))()
    local patrol=unit("7",50,150,z)
    patrol.factionTemplateHostileToSelf=true
    local o={sessionId="test",selfGuid="4",visitId="1",mapId=429,targets={["7"]=patrol},
        players={["4"]=unit("4",10,10,10),["5"]=unit("5",14,10,10),["6"]=unit("6",10,18,10)},
        party={group={known=true,inGroup=true,leaderGuid="4",members={{guid="4"},{guid="5"},{guid="6"}}}},
        navigation={bodyMovementSupported=true}}
    local function observe(y)
        patrol.y=y
        m.on_event({kind="encounter_observation",value=o})
    end
    for _,y in ipairs({150,135,120,105,90,yBefore}) do observe(y) end
    m.on_event({kind="command",value={task="clear_area",id="hop",spellId=3018,markIcon=0}})
    -- Resume a clear with two start-ground refusals and 30 s idle.
    local state=m.export_state().data
    state.plan.offMeshEvidence=2
    state.idle={mapId=429,since=0,at=0,idleMs=0}
    local frame={clock={monotonicMs=30000},pending_active="0"}
    m.step(o,frame,"8",{},false,true)
    assert(state.next and state.next.offmesh,"expected the recovery child")
    if newHostile then
        -- Both endpoints clear the ordinary 23-yard radius. The midpoint
        -- would cross it after the hostile appears.
        o.targets["8"]=unit("8",13.85,32.8,10)
        o.targets["8"].factionTemplateHostileToSelf=true
    end
    observe(yAfter)
    local view=m.step(o,frame,"9",{},false,true)
    if expected=="blocked" then
        assert(not view.action and view.task.finishing=="offmesh_path_unsafe","jumped after the lane became unsafe")
    else
        local a=assert(view.action,"missing safe jump")
        assert(a.capability=="move_body" and a.jump and math.abs(a.bearingRadians-expected)<0.001,"wrong jump")
    end
end
check(70,70,10,math.pi/2)
check(90,70,10,"blocked")
check(90,90,10,0)
check(70,70,40,0)
check(90,90,10,"blocked",true)
print("Off-mesh patrol checks passed")
