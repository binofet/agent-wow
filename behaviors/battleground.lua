-- Battleground lifecycle for one body: queue, accept the invitation, notice
-- the end of the match, leave, and queue again. Fighting and objectives are
-- separate policies. Every press here is this policy's own decision: the
-- harness transmits it and the realm answers through buddy-battleground.state.
-- A written packet is never treated as a queue slot or an entered match.
local M = {tuning = {
    bgTypeId = 2,               -- Warsong Gulch
    requeue = true,
    pressAgainSeconds = 8,      -- no observed effect yet: press again as a new operation
    refusalBackoffSeconds = 20, -- the realm refused the queue (for example Deserter)
}}
local methods = {queue = "buddy-battleground.queue_join", port = "buddy-battleground.port",
                 leave = "buddy-battleground.leave"}

local function number(v) return type(v) == "number" and v == v and v - v == 0 end

local function slot_for(bg, bgTypeId)
    for index, slot in ipairs(bg.slots or {}) do
        if type(slot) == "table" and slot.bgTypeId == bgTypeId and slot.status ~= nil and slot.status ~= "NONE" then
            return slot, index - 1
        end
    end
end

local function handler(context, frame)
    local p, t = context.state.goal.params or {}, M.tuning
    local bg, now = context.observations.bg, context.state.now
    if type(bg) ~= "table" or type(bg.sessionId) ~= "string" or not number(now) then
        return tasks.await(context, "battleground_observation_missing")
    end
    local bgTypeId = number(p.bgTypeId) and p.bgTypeId or t.bgTypeId
    local again = number(p.pressAgainSeconds) and p.pressAgainSeconds or t.pressAgainSeconds
    local backoff = number(p.refusalBackoffSeconds) and p.refusalBackoffSeconds or t.refusalBackoffSeconds
    local requeue = t.requeue
    if p.requeue ~= nil then requeue = p.requeue == true end
    local d = frame.data
    d.matches, d.presses = d.matches or 0, d.presses or 0
    local slot, index = slot_for(bg, bgTypeId)
    local status = slot and slot.status

    if frame.waiting then
        -- An unconfirmed write is never replayed. It is retired only by the
        -- realm state it was meant to cause; otherwise the task stays blocked.
        if #(context.state.pending or {}) > 0 then
            if d.pressKind == "queue" and status then
                return tasks.resolve(context, frame, "bg", "slots." .. tostring(index) .. ".status", status, "queue_slot_observed")
            elseif d.pressKind == "port" and status == "IN_PROGRESS" then
                return tasks.resolve(context, frame, "bg", "slots." .. tostring(index) .. ".status", status, "match_entry_observed")
            end
            return tasks.await(context, "blocked_on_ambiguous_call")
        end
        local reply, out = tasks.call(context, frame, frame.waiting.method)
        if out then return out end
        d.lastWritten = reply.transportWritten == true
    end

    local function press(kind, params, phase)
        d.pressKind, d.pressAt, d.presses = kind, now, d.presses + 1
        params.sessionId = bg.sessionId
        params.operationId = context.state.goal.id .. ":" .. kind .. ":" .. tostring(d.presses)
        local _, out = tasks.call(context, frame, methods[kind], params, phase)
        return out
    end
    local waited = d.pressAt and now - d.pressAt or again

    if not status then
        if d.inMatch then
            d.inMatch, d.pressKind, d.matches = nil, nil, d.matches + 1
        end
        if d.matches > 0 and (not requeue or number(p.maxMatches) and d.matches >= p.maxMatches) then
            tasks.pop(context, {status = "battleground_cycle_complete", matches = d.matches})
            return {memory = context.memory, phase = "battleground_cycle_complete", done = true}
        end
        local joined = bg.lastJoinResult
        if d.pressKind == "queue" and type(joined) == "table" and joined.known == true and
           joined.observedRevision ~= d.joinBaseline and (joined.result or 0) <= 0 then
            d.joinBaseline, d.refusal, d.backoffUntil = joined.observedRevision, joined.result or 0, now + backoff
        end
        if d.backoffUntil and now < d.backoffUntil then return tasks.await(context, "queue_refused_backing_off") end
        if d.pressKind == "queue" and waited < again then return tasks.await(context, "waiting_for_queue_slot") end
        d.joinBaseline = type(bg.lastJoinResult) == "table" and bg.lastJoinResult.observedRevision or nil
        return press("queue", {bgTypeId = bgTypeId}, "queueing")
    end
    d.refusal, d.backoffUntil = nil, nil
    if status == "WAIT_QUEUE" then
        d.pressKind = nil
        return tasks.await(context, "in_queue")
    elseif status == "WAIT_JOIN" then
        if d.pressKind == "port" and waited < again then return tasks.await(context, "entering_match") end
        return press("port", {bgTypeId = bgTypeId, arenaType = slot.arenaType or 0, enter = true}, "accepting_invitation")
    elseif status == "IN_PROGRESS" then
        if not d.inMatch then d.inMatch, d.pressKind = true, nil end
        local board = bg.scoreboard
        -- A scoreboard kept from the previous match must not end this one.
        if type(board) == "table" and board.known == true and board.ended == true and
           board.observedRevision ~= d.leftBoard then
            if d.pressKind == "leave" and waited < again then return tasks.await(context, "leaving_finished_match") end
            d.endedBoard = board.observedRevision
            return press("leave", {bgTypeId = bgTypeId}, "leaving_finished_match")
        end
        return tasks.await(context, "in_match")
    end
    return tasks.await(context, "leaving_match")
end

M.handler = handler
function M.decide(state)
    local stack = (state.memory or {}).stack
    local frame = stack and stack[#stack]
    -- Remember which finished scoreboard was already acted on once its slot is gone.
    if frame and frame.data and frame.data.endedBoard and not frame.data.inMatch then
        frame.data.leftBoard, frame.data.endedBoard = frame.data.endedBoard, nil
    end
    return tasks.run(state, {battleground_cycle = handler}, "battleground_cycle")
end
return M
