-- Conversation choices use only bounded, party-observed receipt times. Human
-- requests are handled directly by the host and never enter this social gate.
local M = {tuning={party_gap_ms=45000, quiet_ms=60000, opening_age_ms=15000,
    minimum_initiative_ms=45000, default_initiative_ms=180000}}
function M.decide(input)
    if input.enabled ~= true then return {allow=false} end
    local now = input.nowMs
    if type(now) ~= 'number' or type(input.peers) ~= 'table' or #input.peers == 0 then return {allow=false} end
    if not input.continuing and type(input.reservedAtMs) == 'number' and now-input.reservedAtMs < M.tuning.party_gap_ms then return {allow=false} end
    local rows = input.messages or {}
    local opening, previous
    for _, row in ipairs(rows) do
        if row.sequence == input.openingSequence then opening = row end
        if input.proposalKey and input.proposalKey ~= '' and row.textKey == input.proposalKey then return {allow=false} end
        if row.agent and row.sequence ~= input.openingSequence then
            if not previous or row.receivedAtMs > previous.receivedAtMs then previous = row end
        end
    end
    if previous and now-previous.receivedAtMs < M.tuning.party_gap_ms then return {allow=false} end
    if input.kind == 'reply' then
        if not opening or not opening.agent or not input.continuing and now-opening.receivedAtMs > M.tuning.opening_age_ms then return {allow=false} end
        -- One named recipient only: a reply cannot recruit every companion.
        local recipients = opening.addressedGuids or {}
        if #recipients ~= 1 or recipients[1] ~= input.selfGuid then return {allow=false} end
    elseif input.kind == 'initiative' then
        for _, row in ipairs(rows) do
            if now-row.receivedAtMs < M.tuning.quiet_ms then return {allow=false} end
        end
        -- All hosts see the same roster and monotonic time. Only one speaker
        -- owns this interval, without a shared file, broker or chat storm.
        local interval = math.max(M.tuning.minimum_initiative_ms, input.intervalMs or M.tuning.default_initiative_ms)
        local index = math.floor(now/interval) % #input.peers + 1
        if not input.continuing and input.peers[index].guid ~= input.selfGuid then return {allow=false} end
    else return {allow=false} end
    return {allow=true}
end
return M
