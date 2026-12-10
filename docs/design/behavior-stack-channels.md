# Behavior stack with FSM nodes and parallel output channels

Status: design, not implemented. Audience: the implementer (Fable) and
reviewers. Scope: the companion encounter decision pipeline in
`behaviors/encounter-session.lua` and its Go consumer in
`pkg/modules/runtime` and `modules/buddy-actions`.

This document is self-contained. It quotes file and line references from
`main` at `1ff30193`; line numbers drift, so search by function name.

---

## 1. Why the current shape fails

### 1.1 One action slot per tick

`decide(frame)` → `decide_core` → `decide_encounter` → `decide_policy`
produces one table `out`, and Go dispatches at most one action from it:

```go
// pkg/modules/runtime/policy_host.go, SessionPolicy.step
action, ok := decision.Output["action"].(map[string]any)
...
id, err := p.reserve(decision, press)   // one ticket per decision
```

`pkg/behavior/session.go` `reserveAction` consumes the decision's one-use
`admissible` serial. A decision therefore *cannot* carry two writes.

Inside Lua every behavior competes for `out.action`:

* `decide_encounter` is a chain of roughly 40 early `return out`s. Order today:
  `withholds_assistance` → task cast-lease renewal → stationary task →
  **global fence** (`#frame.pending ~= 0`, dead, wrong map, settled) →
  owner spell request → control recovery → interrupt → **heal** → cleanse →
  resurrection → drinking → task action → command control → opening →
  pull/engage → class action → offense → buffs → idle recovery.
* After it returns, later layers can *replace* or *nil* the winner:
  `decide_policy` (follow formation clears optional buffs,
  `transient_tasks.allow`, loot roll, consumables, auto equipment,
  self mana), then in `decide_core`: spell-invocation maintenance and cancel,
  corpse loot, death recovery, `interaction_access`, `commands.ranged_filter`,
  `encounter_priors.filter`, cloud-point adjustment, movement-point
  prioritization, dismount/`follow_mount`, flightpoint, stationary-task
  `allow`, patrol response.

Any of these layers can silently delete a heal because nothing states what a
heal *is* relative to them. Nothing in the pipeline is permanent, and a stale
input in any layer starves everything after it.

### 1.2 Go folds bookkeeping into "ready" flags

`modules/buddy-actions/healing_options.go` `healCasterReadyLocked` returns
`healing_caster_busy` when any of `bodyMoving`, `MotionUnconfirmed`,
`Moving && !observedHealPosition`, `InteractionOwner != ""`, `CastPending`,
`nextHeal`, channeling, and so on is true. `encounter_observation.go` then sets
every heal rank's `view.Ready = out.Healing.Caster.Ready && heals[id]`.
`healRankAvailableLocked` also hides cast-time ranks while the body translates.
Movement custody and cast custody are merged into one boolean. Lua then treats
that boolean as permission.

### 1.3 The five live failures (Dire Maul West, 9 Dec 2026)

| # | What happened | Mechanism in today's code |
|---|---|---|
| F1 | Arlen never healed the dying tank. Go reported `healing_caster_busy`. | Stale own position while "moving" → `healCasterReadyLocked` busy → `caster.ready=false` → `healing.choose_cast` returns nil; `usable_spell` also required rank `ready`. (PR 618 removes the Lua gates; the shape remains.) |
| F2 | One unconfirmed `approach_target` stayed pending all fight. | `#frame.pending ~= 0` returns before healing (`decide_encounter` global fence; `healing.decide` also returns `{}` on any pending). An uncertain movement fenced the cast path. |
| F3 | Tank charged 60+ yd. Healer never moved into range. He resurrected, cleansed, and cast Shadow Word: Pain mid-fight. | No layer owns "stay in heal range of engaged/injured party". Heal movement exists only as `position_for` for an already-chosen patient. Resurrection, cleanse and offense won the slot whenever heal returned nothing. |
| F4 | A stuck `enter_instance` task held the task slot and ignored `cancel_task`. | `encounter-tasks.lua` `on_event` `cancel_task`: `finish(task,"canceled")` and pops only `if not task.sessionId and not task.operation`. Otherwise the task stays `current` in `finishing` while `instance_entry.step` never completes, and `allow()` keeps filtering everyone. |
| F5 | A "last word" heal override in `decide()` broke 20+ `pkg/world` tests. | It beat fear break, hazard withdrawal (sludge, Princess dust, Sonic Burst) and wait-here holds. A single slot has no way to say "heal on the cast channel, hazard on the movement channel". |

### 1.4 The conclusion

The problem is the shape, not a missing priority. Two things are needed:

1. **Persistent behavior nodes with explicit lifecycles.** A behavior that must
   always exist (healing) is a pinned node with no "removed" state. Temporary
   behaviors (tasks) are pushed and popped by legal FSM transitions with
   bounded cleanup.
2. **Parallel output channels.** Movement, cast, swing, target, interact and
   lifecycle are arbitrated independently. A hazard owns movement while
   healing owns the cast. Uncertainty on one channel never fences another.

---

## 2. Invariants (what the design guarantees)

These are normative. Tests in §10 encode each one.

* **I1 – Healing is permanent.** Every body's stack contains exactly one
  `healing` node from attach to detach. No API, command, import or error path
  can pop it. It can only be `active` or `suspended(reason)`.
* **I2 – Suspension is observed, level-triggered and positive.** A pinned
  node is suspended only by a *positively observed* impediment, recomputed
  from the current observation every tick. Unknown, stale or missing facts
  never suspend it. No suspension is latched across ticks.
* **I3 – Channels are independent.** Each channel picks its own winner. A
  node may win movement and lose cast in the same tick, or the reverse.
* **I4 – Custody is per channel and per operation.** A pending or UNKNOWN
  operation is visible to the node that issued it and recorded in that
  channel's ledger. It never fences a different channel. It never fences a
  new button press on the same channel (AGENTS.md: presses are commands).
* **I5 – No layer may silently erase a bid.** Losing bids are reported with
  the winning node and reason in `out.channels`. Post-filters that nil
  `out.action` are removed. Their intent is expressed as node priority,
  coupling rules or suspension.
* **I6 – Bounded cancellation.** A `cancel` transition reaches `popped` within a
  bounded cleanup window, whatever the node's outstanding operations. Their
  custody moves to the retired ledger. It is neither dropped nor replayed.
* **I7 – Lua decides, Go actuates.** All priorities, suspensions, couplings and
  arbitration are Lua. Go encodes and transmits each channel intent and
  reports its outcome. Go never vetoes a press (AGENTS.md, 6 Dec 2026).
* **I8 – Human authority.** An explicit stop, pause or logout from Joel
  suspends the whole stack, including healing (reason `owner_halt`). It does
  not pop anything. Resume restores the same stack.

---

## 3. Vocabulary

* **Tick**: one call of `decide(frame)` for one bound observation
  (`frame.input.observationSequence == state.sequence`).
* **Node**: a Lua object that owns one behavior, its memory and its
  operations. It produces **bids** each tick.
* **Stack**: the ordered set of nodes for one body. It has two bands:
  **pinned** (never popped) and **task** (pushed and popped).
* **Channel**: an independent actuator lane. See §5.
* **Bid**: `{channel, nodeId, priority, intent, coupling, reason}`. The
  intent is an action table of today's shape (`capability`, `sessionId`,
  `selfGuid`, …), or a movement goal.
* **Arbitration**: per-channel selection of one winning bid, followed by
  cross-channel coupling resolution (§6).
* **Ledger**: per-channel record of reserved, accepted, confirmed, failed and
  UNKNOWN operations, keyed by action id and tagged with the issuing node id.

---

## 4. Node model

### 4.1 Node record

New module `behaviors/behavior-stack.lua`, composed as lexical
`encounter_stack` **before** `encounter-session.lua` in every bundle composer.
That includes test helpers such as `readEncounterBundle` in
`pkg/world/encounter_session_replay_test.go` and every production composer
that lists `encounter-tasks.lua`.

```lua
-- One node. Everything except `state`, `reason` and `data` is immutable after push.
node = {
  id      = "healing" | "task:pull-wait-1" | ...,   -- unique in the stack
  kind    = "healing" | "follow" | "wait_for_pull" | ...,
  band    = "pinned" | "task",
  parent  = nil | "<node id>",        -- task band only; see 4.4
  state   = "starting" | "active" | "suspended" | "finishing" | "popped",
  reason  = nil | "<string>",          -- why suspended/finishing; always reported
  binding = {sessionId=..., selfGuid=..., visitId=...},  -- identity it was pushed for
  data    = {...},                     -- node-owned memory; exported/imported
  ops     = {[actionId]=row},          -- operations this node issued (ledger view)
  pushedAt = <observationSequence>,
}
```

Each node kind is implemented by a **handler table**:

```lua
handler = {
  kind = "healing",
  pinned = true|false,
  -- Return a suspension reason when a POSITIVELY observed fact prevents
  -- this node from acting this tick. Return nil when unknown. Pure; no memory writes.
  impediment = function(node, ctx) -> nil | reason,
  -- Called once per tick while state=="active" (and while "finishing" for cleanup).
  -- Returns zero or more bids. May update node.data. Must not read other nodes' data.
  tick = function(node, ctx) -> {bid, ...},
  -- Called when the node's bid won or lost; `result` = {won=bool, channel=, winner=nodeId, actionId=?}
  arbitrated = function(node, ctx, results),
  -- Receipts for the node's own operations, routed by action id.
  on_receipt = function(node, receipt),
  -- Commands addressed to this node (cancel, supersede, update).
  on_command = function(node, cmd) -> transition | nil,
  -- Completion check; returns "done"|"failed"|nil. Evaluated every tick.
  done = function(node, ctx) -> nil | status,
  -- Cleanup bids while finishing; return {} when cleanup is settled.
  cleanup = function(node, ctx) -> {bid, ...},
  export = function(node) -> table, import = function(table) -> node|nil,
}
```

`ctx` holds the current observation, `frame.clock`, the per-channel ledger
views (§7), the shared encounter queue and spatial plan (from
`encounter-tactics.lua` and `encounter-commands.lua`), and read-only views of
other nodes' *public* status (`state`, `reason`, kind). Nodes never mutate
another node.

### 4.2 Bands

**Pinned band.** Created at attach and on every `import_state`. If a
checkpoint omits one, it is re-created with fresh data. Never popped.

| Pinned node | Owns | Notes |
|---|---|---|
| `healing` | heal casts, heal-range movement | §4.6. Present on every body. A body with no learned heal is `suspended(no_learned_heal)` and resumes when one is learned. |
| `control_recovery` | fear/stun/polymorph breaks (`fear_break`, self-dispels) | wraps `control-recovery.lua` |
| `hazard` | escape movement away from observed ground effects and pulse radii | wraps `movement-points.lua`, `encounter-movement.adjust_cloud_points`, `commands.cloud_point_step`, sludge, Princess dust, Sonic Burst |
| `defense` | interrupts, emergency self consumables (health potion, healthstone) | wraps `support.interrupt` and emergency branches of `consumables.lua` |
| `death` | release, corpse run, reclaim, accept resurrection | wraps `death-recovery.lua`. `active` only while self is dead or a ghost. Otherwise it is `suspended(alive)`. |
| `follow` | default formation/portal following | the bottom of the stack; see §8 |

**Task band.** An ordered stack above the pinned band. Index order is push
order. Every live task node is ticked. A task band can be empty; `follow` is
pinned so the body always has a default mover.

Pinned nodes are not "below" task nodes in priority. Band and stack position
are only tie-breakers. **Priority is per bid** (§6.2). This is deliberate. A
pushed `wait_for_pull` must beat `follow` on movement but must lose to
`healing` when a patient is out of range, and to `hazard` always.

### 4.3 FSM states and legal transitions

```
            push                  impediment observed
 (none) ─────────► starting ──► active ◄──────────────► suspended
                      │          │  ▲   impediment gone      │
                      │          │  └─── resume ─────────────┘
                      │  cancel/ │ done/cancel/supersede/
                      │  invalid │ identity change
                      ▼          ▼
                   finishing ◄───┘ (also from suspended)
                      │ cleanup settled OR cleanup deadline
                      ▼
                    popped  (removed from stack; status kept in retired ring)
```

| From | To | Trigger | Who may request | Pinned allowed? |
|---|---|---|---|---|
| — | `starting` | `push(kind, data)` | owner command (`dev/policy-input` → `session.send_event` `kind:"command"`), a parent task node (`tasks.push` style child), the stack runtime for encounter-scoped nodes (engage, boss script) | created only by the runtime at attach/import |
| `starting` | `active` | handler accepted inputs and `binding` matches current body/visit | runtime | yes |
| `starting` | `finishing` | invalid inputs, binding mismatch | runtime | **no** |
| `active` | `suspended` | `impediment()` returned a reason | runtime only (computed, never requested) | yes |
| `suspended` | `active` | `impediment()` returned nil this tick | runtime only | yes |
| `active`/`suspended` | `finishing` | `done()` returned a status; owner `cancel_task` with matching id; `supersedes`; a replacement of the same exclusive kind; body/visit identity change; parent popped | node itself (`done`), owner command, runtime | **no**: the runtime rejects this and records `pinned_transition_refused` |
| `finishing` | `popped` | `cleanup()` returned `{}`, **or** `now ≥ finishingAt + cleanupDeadlineMs` (default 3000 ms, tunable per kind, never infinite) | runtime | **no** |

Rules:

* **"Interrupt" is not a state.** Preemption is per-channel arbitration. A node
  that loses a channel stays `active`, receives `arbitrated(won=false)`, and
  tries again next tick. This replaces today's "task holds the slot".
* **Suspend is computed, never requested.** No node and no command can
  suspend another node. This makes "pinned nodes cannot be suspended by a
  bug in another layer" structural. The owner halt (I8) is the one global
  exception, and it is a stack-wide gate rather than a node transition.
* **Exclusive kinds.** At most one node of each *exclusive group* is live:
  `{wait_here, wait_for_pull}` (hold group), `{go_to, enter_instance,
  rally_to, pull_back, party_summon}` (destination group), `{ranged_pull}`.
  Pushing into an occupied group first moves the old node to `finishing`
  with reason `superseded`. This is today's `state.next` replacement rule,
  made explicit. Nodes of different groups coexist; for example, `corpse_loot`
  may be live while `wait_here` holds.
* **Parent/child.** `tasks.push`-style children (the go_to → wait_here
  `onArrival` chain, pull_back's spell child) set `parent`. Popping a parent
  moves its live children to `finishing` with reason `parent_popped`. A child
  returning `done` hands its result to the parent's `data.child`, as
  `task-stack.lua` `tasks.pop` does today.
* **Identity change.** When `obs.visitId` or `selfGuid` differs from
  `node.binding`, task nodes go to `finishing(identity_changed)`. Pinned nodes
  rebind in place.

### 4.4 Cancellation and F4

`cancel_task {id}` moves the matching node, and its children, to `finishing`
**unconditionally**. Today's `if not task.sessionId and not task.operation then
pop(task) end` is the F4 defect. In the new model:

1. On entering `finishing`, all of the node's non-cleanup bids stop
   immediately (same tick). Other nodes' bids are no longer filtered by it.
2. `cleanup()` may emit *cleanup bids* only. Examples: `movement_owner
   {mode:"release"}` for a lease it holds, `release_interaction` for an
   interaction it opened, or `stop_movement` for its own route.
3. The node's outstanding operations (`ops` with outcome reserved, accepted
   or unknown) move to the stack's `retired` ledger with `{nodeId, reason}`.
   Receipts that arrive later are still routed and recorded there. Nothing is
   replayed.
4. When cleanup reports settled, or the cleanup deadline passes, the node is
   `popped`. A deadline pop reports status `cleanup_unverified` with the
   retired op ids. This is an explicit factual result, not silent success.
5. A popped node's id goes into `retired[id]` (bounded ring of 64), so a
   repeated push with the same id is refused (`already_retired`). This keeps
   today's `state.retired` semantics.

Because there is no single task slot, even a node that never finishes
cleanup cannot block healing, defense or following. It only fails to win
channels it no longer bids on.

### 4.5 Owner halt (I8)

`pause`, `stop` and logout from the owner set `stack.halted = {reason,
requestedAt}`. While halted, every node, pinned ones included, reports
`suspended(owner_halt)` and no bids are collected. Movement ledger cleanup
still emits `stop_movement` once. Nothing is popped. `resume` clears the
gate. This keeps AGENTS.md "an explicit human stop … remains authoritative"
without giving any *other* layer a way to stop healing.

### 4.6 The pinned healing node

Wraps `behaviors/healing.lua` (triage, rank choice and tuning stay there and
remain editable). Changes to `healing.lua` itself:

* `choose_cast` must not read `caster.ready` (PR 618 already does this), and
  must not read rank `ready` or `available` flags that encode Go bookkeeping.
  It uses facts: `caster.mana`, rank `cost`, `castMs`, `minRange`,
  `maxRange`, `cooldownRemainingMs` (if reflected), patient `distance` and
  `los`.
* `decide` must not return `{}` on `#frame.pending ~= 0` (F2). Delete that line.
* `decide` returns **both** a cast proposal and a movement proposal:

```lua
-- healing.plan(view, ctx) -> plan
plan = {
  patient   = {guid=, priorityClass=1..4, distance=, inRange=bool},
  cast      = {capability="heal", targetGuid=, spellId=, castMs=, instant=bool} | nil,
  instantAlternative = {…same shape, castMs==0…} | nil,  -- best instant rank, if learned
  move      = {kind="into_range", targetGuid=, rangeYards=maxRange-margin, minRangeYards=, requireLos=true} | nil,
  keepRange = {targetGuid=, rangeYards=} | nil,          -- proactive; see below
  idleReason = "no_patient"|"no_affordable_rank"|... | nil,
}
```

**Impediment (suspension) predicate.** Positive facts only, recomputed each tick:

| Reason | Positive fact required |
|---|---|
| `dead` | `self.aliveKnown==true and self.alive==false`, or ghost flag observed |
| `feared` | `UNIT_FLAG_FLEEING (0x00800000)` set in observed `self.unitFlags`, or an observed aura with mechanic fear/horror |
| `stunned` | `UNIT_FLAG_STUNNED (0x00040000)`, or aura mechanic stun |
| `silenced` | `UNIT_FLAG_SILENCED (0x00002000)`, or aura mechanic silence |
| `incapacitated` | aura mechanic polymorph/sap/sleep/incapacitate, or `UNIT_FLAG_CONFUSED (0x00400000)`, or `UNIT_FLAG_POSSESSED` |
| `no_learned_heal` | spellbook known and contains no `capability=="heal"` row |
| `owner_halt` | stack halted (§4.5) |

Explicitly **not** impediments: moving, stale or inferred position, pending
or UNKNOWN operations on any channel, `CastPending`, an open interaction,
GCD or cooldown, insufficient mana, out of range, no line of sight, mounted,
drinking, a task holding position, `withholds_assistance`. These are
observations for the healing node's own plan (mana → `idleReason`; range →
`move` bid; mounted → coupling, §6.3; drinking → it simply outbids drink) or
conditions the server resolves.

`healing_caster_busy` and the `Caster.Ready` flag have no role in this list.

**Resume.** The node resumes on the first tick where `impediment()` returns
nil. Because the predicate is level-triggered, recovery from fear, stun or
death needs no event, latch or re-push. Its `data` (healing.lua's
`request_pending`, `visit`, `proposed`) survives suspension unchanged.

**Bids per tick (when active).**

| Condition | Movement bid | Cast bid |
|---|---|---|
| patient in range | none | `plan.cast` at heal priority |
| patient out of range | `into_range` at heal priority | `plan.instantAlternative` if it reaches; else none |
| no patient; party in combat; an engaged member (tank first) is beyond `keepRange` | `keep_range` at `P.heal_keep_range` | none |
| no patient; in range | none | none (report `idleReason`) |

`keepRange.rangeYards = longest affordable heal maxRange − 5`. Candidates are
party members observed engaged (`state.engaged` victim or attacker) on the
current map. This directly addresses F3: when the tank charges 60 yards, the
healer gets a movement bid that outranks `follow` and voluntary task holds,
and an actual patient raises it further.

### 4.7 Task band contract with the shared encounter queue

The target queue, pull plan and spatial plan (AGENTS.md) remain single shared
Lua state in `encounter-tactics.lua` and `encounter-commands.lua`. Nodes
*read* them through `ctx`. Only the `engage` node and the owner's commands
*write* the queue. Waiting never clears the queue (AGENTS.md).

---

## 5. Channels

| Channel | Capabilities (existing `capability` strings) | Exclusive in game? | Default when no winner |
|---|---|---|---|
| `movement` | `approach_target`, `move_body`, `travel_to`, `movement_points_step`, `movement_owner`, `stop_movement`, `approach_corpse`, `stop_corpse`; goal outputs `followFormation`, `portalCatchup`, `movementPoints` | yes, one mover | no write. The previous native goal expires by its own lease. |
| `cast` | `cast_spell`, `heal`, `offense`, `buff`, `cleanse`, `interrupt`, `polymorph`, `sap`, `cast_self`, `fear_break`, `resurrect`, `create_item`, `cancel_spell`, `dismount_ground`, `consume` | one press per tick (server serializes casts) | none |
| `swing` | `melee_start`, `melee_stop` | yes | none |
| `target` | `select_target` | yes | none |
| `interact` | `loot_open`, `loot_close`, `loot_money`, `loot_slot`, `loot_gather`, `release_interaction`, `acquire_idle_interaction`, `use_item_on_object`, `use_summoning_object`, `respond_to_summon`, `loot_roll`, `equip_gear`, `equip_bag`, `select_ammo`, `loot_resume_source` | yes (one window) | none |
| `lifecycle` | `release_spirit`, `query_corpse`, `enter_corpse_instance`, `reclaim_corpse`, `accept_resurrection`, `enter_instance` family (`instance_entry_status`, `notify_area_trigger`, …) | yes | none |
| `query` | read-only: `query_creature_template`, `plan_route_leg`, `query_flightpath`, `owned_item_observation`, `area_trigger_reference`, `area_trigger_observation` | no; several allowed per tick (cap 4) | none |

**Facing.** There is no standalone facing RPC today. Orientation is carried
by movement goals (`followFormation.orientation`, `move_body`) and set
natively before a cast. The design reserves a `facing` channel, but phase 1
folds it into `movement`: a cast bid may carry `faceTargetGuid`, which the movement
winner honors when it is a hold. Go's existing cast handling is unchanged. A dedicated `face` RPC is out of
scope (§9.6).

A node may bid on any number of channels in one tick, at most one bid per
channel. The arbitration result for each channel is independent (I3).

---

## 6. Arbitration

### 6.1 Per-channel selection

```lua
-- behaviors/behavior-stack.lua
function stack.arbitrate(bids)            -- bids from all active/finishing nodes
  local winners, losers = {}, {}
  for channel, list in group_by_channel(bids) do
    table.sort(list, function(a, b)
      if a.priority ~= b.priority then return a.priority > b.priority end
      if a.stackIndex ~= b.stackIndex then return a.stackIndex > b.stackIndex end -- newer task wins ties
      return a.nodeId < b.nodeId
    end)
    winners[channel] = list[1]
    for i = 2, #list do losers[#losers+1] = {bid=list[i], winner=list[1].nodeId, reason="outbid"} end
  end
  return winners, losers
end
```

`query` is the exception: its top four bids all win.

### 6.2 Priority table

All numbers are Lua tuning in one table (`stack.priority`). They are editable
and reloadable without a Go change. Higher wins. The ordering, not the
absolute values, is normative. The existing `pkg/world` tests pin these
relations (§10).

| Priority | Bid | Channel(s) | Rationale |
|---|---|---|---|
| 900 | `owner_halt` stop (once) | movement | I8 |
| 850 | hazard escape (pulse radius, sludge, Princess dust, Sonic Burst, cloud points) | movement | standing in it kills the healer too |
| 800 | control break (`fear_break`, self-dispel) | cast | today's order: before heal |
| 790 | death recovery | lifecycle, movement | only active when dead |
| 760 | owner explicit spell request (`spell-invocation.lua`) | cast (+ its movement) | "companions execute requests"; one press, then healing resumes |
| 740 / 730 | heal: self urgent / patient critical (`patient_priority` 1 / 2) | cast, movement | |
| 720 | interrupt | cast | |
| 700 | defense consumable (health potion) | cast | |
| 680 | heal: patient under attack (class 3) | cast, movement | |
| 640 | heal: routine (class 4) | cast, movement | |
| 600 | cleanse | cast, movement | triage before cleansing (today's order) |
| 560 | wait_here / wait_for_pull hold; ranged_pull and pull_back own route/aim | movement | owner instruction beats voluntary motion, loses to heal |
| 540 | destination tasks (go_to, enter_instance, rally_to, party_summon) | movement, lifecycle, interact | |
| 520 | task-owned casts (pull spell, owned key) | cast, interact | |
| 500 | heal keep-range (no patient yet) | movement | F3 |
| 460 | crowd control (planned polymorph/sap/banish/shackle) | cast, movement | |
| 460 | resurrection **out of combat** | cast, movement | |
| 440 | boss script actions | cast, movement | per script; hazard is separate |
| 420 | engage/offense, melee positioning | cast, swing, movement, target | |
| 380 | resurrection **in combat** | cast, movement | below every heal, cleanse and offense (F3) |
| 300 | drink/eat (consumables rest) | cast, movement (hold) | |
| 260 | buffs | cast, movement | |
| 220 | corpse loot, loot roll | interact, movement | |
| 200 | auto equipment, self mana (out of combat) | interact, cast | |
| 180 | flightpoint discovery | movement, interact | |
| 120 | follow mount (mount/dismount for travel) | cast | |
| 100 | follow formation / portal catchup | movement | default mover |
| 0 | idle recovery | movement | |

Healer role adjustment: for a body whose `intent.role == "healer"`, its own
offense bids (e.g. Shadow Word: Pain) are capped at 300 while any party member
is below `heal_below_percent`. This is a one-line rule in the offense node,
not a filter on another node.

### 6.3 Cross-channel coupling

Some game mechanics tie channels together. Each bid may declare a `coupling`:

| Coupling | Declared by | Meaning |
|---|---|---|
| `stationary` | cast bids with `castMs > 0` or channeled spells; `consume` (drink/eat) | the body must not translate from the press until the cast or channel ends |
| `unmounted` | cast bids for spells not castable mounted | a ground mount must be dismissed first |
| `standing` | casts while sitting (drink) | the press stands the body (game does this) |
| `swing_off` | none by default | melee is compatible with casting in WotLK; today's "melee_stop before heal" becomes optional |

Resolution runs **after** per-channel selection, once per tick:

```lua
function stack.couple(winners, bidsByChannel)
  local cast, move = winners.cast, winners.movement
  -- (a) Stationary cast vs translating move.
  if cast and cast.coupling and cast.coupling.stationary and move and translates(move) then
    if move.priority > cast.priority then
      -- Movement is more important (e.g. hazard escape). The cast channel falls
      -- to the best remaining bid that is not stationary (e.g. an instant heal).
      winners.cast = best_where(bidsByChannel.cast, function(b) return not (b.coupling or {}).stationary end)
      report_loser(cast, move.nodeId, "stationary_cast_yields_to_movement")
    else
      -- The cast is more important. Movement becomes a finite hold owned by the cast's node.
      winners.movement = hold_bid(cast, castMs + latencyMarginMs)   -- movement_owner {mode:"hold"}
      report_loser(move, cast.nodeId, "movement_yields_to_stationary_cast")
    end
  end
  -- (b) Mounted.
  if winners.cast and needs_unmounted(winners.cast) and mounted(ctx) then
    winners.cast = dismount_bid(winners.cast)  -- dismount_ground; original cast retried next tick
  end
end
```

The healing node handles (a) itself where it can: when a patient is out of
range it bids `into_range` *and* `instantAlternative` (Renew, Power Word:
Shield, Riptide, Rejuvenation, Holy Shock), so movement and an instant heal
run in the same tick. This is Joel's "travel and casting can happen at the
same time".

`translates(move)` is true for `approach_target`, `move_body`, `travel_to`,
`movement_points_step`, a non-hold `followFormation`, and `portalCatchup`.
It is false for `stop_movement`, `movement_owner {mode:"hold"|"release"}` and
a `followFormation` with `hold=true`.

### 6.4 Output projection

After coupling, the stack projects winners into the decision output:

```lua
out.intents = {                       -- NEW: one entry per channel with a winner
  movement = {capability=..., ..., channel="movement", nodeId="healing", requestId=?},
  cast     = {capability="heal", ..., channel="cast", nodeId="healing", requestId=?},
  swing    = ..., target = ..., interact = ..., lifecycle = ..., query = {…},
}
out.followFormation / out.portalCatchup / out.movementPoints  -- set ONLY when the
                                      -- movement winner is that goal; otherwise nil
out.action = legacy_single(out.intents)  -- compatibility for hosts without channel support (§9.1)
out.stack    = {{id=,kind=,band=,state=,reason=}, ...}          -- every node, every tick
out.channels = {movement={winner=nodeId, priority=, losers={{nodeId=,reason=},...}}, ...}
```

`legacy_single` picks the first present of: `lifecycle`, `cast`, `movement`
(action form), `interact`, `swing`, `target`. An old host therefore behaves no
worse than today's chain while channel dispatch rolls out.

`out.stack` and `out.channels` are carried into `session.policy_state`'s
`latestDecision`. "Why did Arlen not heal?" becomes answerable from one
checkpoint.

### 6.5 Commit hooks

Today's per-module `commit(out.action)` calls (`transient_tasks.commit`,
`spell_invocation.commit`, `classes.commit`, `auto_equipment.commit`,
`loot_roll.commit`, `consumables.commit_wait_use`, `commands.commit_banish`,
`commands.commit_pack_cast`, `movement.commit_cloud`,
`movement.commit_follow_mount`) become `handler.arbitrated(node, ctx,
results)` for the node that owns that module. They are called only with that
node's own winning bids and returned request ids. A module never inspects
another module's winner.

---

## 7. Pending/UNKNOWN custody per channel

### 7.1 Data

Go already returns pending rows in `frame.pending`
(`pkg/behavior/session.go` `pendingFrameLocked`). Change: every reserved
action carries the `channel` and `nodeId` that Lua put on the intent, and the
row exposes them:

```lua
frame.pending = { {action_id="17", outcome="accepted"|"reserved"|"unknown", channel="movement",
                   nodeId="task:enter-1", action={capability=..., ...}}, ... }
```

The stack builds `ctx.ledger[channel]` and `node.ops` from this. Rows
without `channel` (old Go) are classified by `capability` using the §5 table.

### 7.2 Rules

1. **No global fence.** Delete every `#frame.pending ~= 0` / `#frame.pending
   == 0` admission test in `encounter-session.lua` (`decide_encounter` fence;
   `decide_policy` follow/loot-roll/consumables/equipment/self-mana guards;
   `decide_core` corpse-loot, mount and flightpoint guards; `interaction_access`;
   `patrol_response`) and in `healing.lua` `decide`. Each such test becomes, at
   most, a check of **the node's own** `node.ops`.
2. **Cast channel.** Presses are never fenced by earlier pending or UNKNOWN
   presses (AGENTS.md). Each press has its own action id and outcome. A node
   may *choose* not to press again because of its own pending op (for example
   drink waits for its own `consume` receipt), but that is the node's
   decision, visible as its `idleReason`.
3. **Movement channel.** Movement is a level-triggered goal. A new winner
   supersedes the previous movement intent. An UNKNOWN movement op stays in
   the ledger under its node and is reconciled by observed position. It never
   blocks a new movement winner from another node, and never blocks the cast
   channel (F2). The previous winner's node gets `arbitrated(won=false)` and
   decides whether its op still matters.
4. **Interact and lifecycle channels.** The game allows one window or one
   corpse state at a time, so the *owning node* serializes its own steps
   using its `ops`. Other nodes can still outbid it. The loser's custody
   remains in the ledger.
5. **Retained UNKNOWN** (today's `pending_for_current_goals` →
   `retainedUnknownActions`) becomes the general rule rather than an
   exception. The function is deleted once Lua no longer reads
   `#frame.pending` (§11 step 2).
6. **Reload and import.** `export_state` saves `node.ops` ids. `import_state`
   re-attaches them to nodes, or to `retired` if the node is gone. Go's
   reservation survives as today.

---

## 8. Mapping of existing behaviors to nodes

| Today (file / branch) | Node (band) | Channels and priorities | Lifecycle / notes |
|---|---|---|---|
| `healing.lua` + heal branch of `decide_encounter` + `position_for` | `healing` (pinned) | cast 640–740, movement 500–740 | §4.6 |
| `control-recovery.lua` (`breaking`) | `control_recovery` (pinned) | cast 800 | impediment: none (it must act while feared) |
| `support.interrupt` | `defense` (pinned) | cast 720 | |
| emergency branches of `consumables.lua` | `defense` | cast 700 | |
| `support.cleanse` | `cleanse` (pinned) | cast 600, movement 600 | suspended by silence/stun/fear/dead |
| `support.resurrect` | `resurrect` (pinned) | cast and movement 380 in combat / 460 out | F3. The "release only on healer instruction" rule stays in death recovery. |
| `movement-points.lua`, `adjust_cloud_points`, `cloud_point_step`, `ranged_filter` body-standoff parts, sludge/dust/sonic withdrawal | `hazard` (pinned) | movement 850 | never bids cast; healing keeps the cast channel (F5) |
| `death-recovery.lua` | `death` (pinned) | lifecycle and movement 790 | active only when dead or ghost |
| `movement.follow_formation`, `portal_catchup` | `follow` (pinned) | movement 100 | emits `followFormation` / `portalCatchup` goals |
| `movement.follow_mount`, `dismount_ground` before combat | `follow` (mount sub-plan) + coupling `unmounted` | cast 120 | combat dismount is the `unmounted` coupling, not a filter |
| `spell-invocation.lua` (owner "cast X", maintain, cancel) | `spell_request:<id>` (task) | cast 760, movement 760 for its own positioning | pushed by owner command; `done` on settled receipt; cancel via `cancel_action` cleanup bid |
| `commands.control_action`, planned control, `objective_opening` | `crowd_control` (task, encounter-scoped) | cast and movement 460 | pushed by the runtime when the plan assigns this body a control |
| `commands` pull/engage, `class_action`, offense, melee | `engage` (task, encounter-scoped) | cast, swing, target, movement 420 | pushed when the queue admits an engaged target; popped when the encounter is clear or reset. Owns the shared queue writes. |
| `encounter-tasks.lua` `wait_here` / `wait_for_pull` | `wait_here` / `wait_for_pull` (task, hold group) | movement 560 (`movement_owner` hold with native expiry, renewed by the node) | `assist=false` (`withholds_assistance`) is a *read* by `engage`, which suspends only its offense. Healing is unaffected. |
| `ranged_pull`, `pull_back` | same names (task) | movement 560, cast 520 for the pull spell | the `allow()` rules become these priorities |
| `go_to`, `enter_instance`, `rally_to`, `party_summon` | same names (task, destination group) | movement and lifecycle 540 | F4: cancellable by §4.4 |
| `use_owned_key` | `use_owned_key` (task) | interact and cast 520 | |
| `consumables` rest (drink/eat), `active_drink` | `rest` (task, pushed when out of combat and below thresholds) | cast 300 (`consume`), movement 300 (hold, coupling `stationary`) | any heal outbids it; the drink breaks naturally |
| `buffs.lua`, `stationary_instant_buff` | `buffs` (pinned, low) | cast and movement 260 | the instant-buff-during-formation rule becomes coupling: instant buffs have no `stationary` coupling, so they run alongside follow |
| `corpse-loot.lua`, `loot-roll.lua` | `loot` (task) | interact and movement 220 | `urgent` logic deleted; priority does it |
| `auto-equipment.lua`, `self-mana.lua` | `upkeep` (pinned, low) | interact and cast 200 | |
| `flightpath-*.lua` (`flightpoint.decide`) | `flightpoint` (task) | movement and interact 180 | |
| boss scripts (`commands.boss_script_status`, `encounter-priors.filter`, `lyceum_push`) | `boss:<entry>` (task, encounter-scoped) | cast and movement 440; hazard parts go to `hazard` with their own points | pushed when the boss is engaged; popped on death or reset |
| `patrol_response`, `encounter-patrol.lua` | `engage` sub-plan or `patrol` (task) | movement 420 | |
| `gm-recovery-hold.lua` (`interaction.owner=="recovery"`) | stack-wide gate like owner halt, reason `operator_recovery_hold` | — | |
| `interaction_access` | `interact` channel arbitration | — | release becomes a cleanup or interact bid of the node that wants the window |
| `idle_recovery` | `follow` | movement 0 | |

---

## 9. Required Go changes

Go stays an actuator. Every change below is mechanical: carry several intents,
keep their identities apart, and stop folding bookkeeping into readiness. All
existing RPCs stay. New behavior is advertised through reflection, so older
Lua bundles and older hosts keep working.

### 9.1 Decision output: `intents`

`pkg/modules/runtime/policy_host.go` `SessionPolicy.step`:

* If `decision.Output["intents"]` is a map **and** the host advertises
  `channelIntents`, dispatch each present channel intent. Otherwise fall back
  to `decision.Output["action"]` exactly as today.
* Advertise through `session.describe` (and the encounter observation
  `navigation`/capabilities block) `channelIntentsSupported=true`, so Lua can
  choose `legacy_single` against an old host.

### 9.2 Multi-reservation from one decision

`pkg/behavior/session.go`:

```go
// ReserveIntents atomically reserves one action id per channel from a single
// decision ticket. Presses keep their no-veto rule; non-press intents keep
// the existing tail==cursor and capacity checks. The ticket is consumed once.
func (s *Session) ReserveIntents(decision Decision, intents []IntentReservation) ([]uint64, error)

type IntentReservation struct {
    Channel string
    Press   bool              // spellButtonPress(action)
    Action  map[string]any
}
```

* Reserve all or none. If any reservation fails, none is recorded and the
  decision is rejected through the existing `rejectUnenteredAction` path,
  with a per-channel result.
* `pendingAction` gains `channel` and `nodeId` (from `action["channel"]` and
  `action["nodeId"]`). `pendingFrameLocked` emits them. Receipts gain
  `channel` in their payload.
* `maxPendingActions` (256) still bounds non-UNKNOWN operations in total.

### 9.3 Dispatch order and independence

Within one tick, send in this fixed order, sequentially on one goroutine so
packet order is deterministic:

1. `target` (`select_target`), because a cast may depend on the selected target.
2. `movement`. When the cast intent has `coupling.stationary`, Lua has already
   turned movement into a hold, which goes first so the body is stopped before
   the press. When the cast is instant, the translating movement goes first
   and the instant press follows. The server accepts instant casts while moving.
3. `cast`
4. `swing`
5. `interact`, `lifecycle`
6. `query` (read effects, any order)

Each send produces its own `ActionReceipt` via the existing `send`. **A
failure on one channel does not cancel later channels.** Each gets its own
explicit outcome. `asynchronous` mode keeps one goroutine per decision, not
per channel.

`renewEncounterWriter` is called once per decision. Its "hostile action
binds the visit" check runs on the `cast` intent. Movement-point delivery and
`refreshFollowFormation` run from the movement intent and goal keys exactly
as today.

### 9.4 Stationary casts: no new RPC

The hold is the existing `movement_owner` capability (`resolveMovementOwner`)
with `mode:"hold"` and a native absolute expiry of `castMs +
latencyMarginMs` (default 400 ms, Lua tuning). This is the mechanism already
used by `castLeaseRenewal` in `encounter-tasks.lua`. The native follow and
formation writer already yields to an active movement owner. No Go change is
needed here beyond verifying, with a test, that a `movement_owner` hold and a
`cast_heal` from the same decision both dispatch.

### 9.5 Unfold readiness into facts

`modules/buddy-actions/healing_options.go`:

* `healCasterReadyLocked` stops returning `healing_caster_busy`. It keeps
  only identity and liveness reasons (`session_closing`,
  `player_identity_mismatch`, `healing_caster_vitals_unknown`,
  `healing_spellbook_unknown`), which are facts about the observation's
  validity, not gameplay permission.
* Publish the folded conditions as separate descriptive fields on
  `Healing.Caster`, added to `actions.proto` as new fields. `Ready` and
  `Reason` stay, marked deprecated in comments.

  ```
  bool moving, motion_unconfirmed, cast_pending, channeling, interaction_open,
       control_lost, auto_attack_unconfirmed;
  uint32 position_age_ms; bool position_inferred;
  int64 next_heal_ms;   // advisory only
  ```

* `healRankAvailableLocked` stops hiding cast-time ranks while the body
  translates. Each rank row carries `cast_ms` (it already does) and
  `requires_stationary = cast_ms > 0 || channeled`. Lua's coupling uses it.
* `encounter_observation.go`: rank `view.Ready` values become advisory and are
  documented as such. Lua (after step 3) never reads them for admission.

The same treatment applies to the other folded flags in
`encounter_observation.go` (`offenseCasterFor`, `selfCastBusyLocked`,
`buffCasterAvailableLocked`, `cleanseCasterAvailableLocked`): publish the
constituent facts and keep `Ready` for compatibility.

### 9.6 Out of scope

* A standalone `face` RPC. Facing stays folded into movement goals and casts
  (§5).
* Concurrent writes *within* one channel. One mover and one press per tick
  remain the rule.

### 9.7 Release discipline (AGENTS.md)

Steps that touch Go (§11 steps 2, 4, 6) release the client binary or image,
`module.yaml`, `module.pb` and companion contracts as one version from the same
tested commit. Verify that the manifest and descriptor agree with the binary.
Verify the live client routes `set_follow_formation`, `movement_owner`,
`cast_heal`, and `resurrect_once` on Arlen. Then verify that a learned heal
lands naturally on an injured teammate.

---

## 10. Tests

### 10.1 New tests that encode F1–F5

Place them in `pkg/world/`, with fixture helpers alongside the existing
`encounter_*_test.go` files, using `readEncounterBundle` (extended with the
`encounter_stack` composition). Each test drives `decide` through the real
VM, as `encounter_healing_authority_test.go` does.

| Test | File | Setup | Must assert |
|---|---|---|---|
| `TestStackHealsWhileCasterBusyAndPositionStale` (F1) | `behavior_stack_healing_test.go` | Healer moving with `Caster.Ready=false`, `Reason="healing_caster_busy"`, `positionInferred=true`, `position_age_ms=5000`; all rank rows `ready=false`; tank at 25% within 30 yd | `out.intents.cast.capability=="heal"`, target tank; `out.stack` shows `healing` `active`; with an instant rank learned and a cast-time rank chosen, movement intent is a hold |
| `TestStackHealIgnoresUnrelatedPendingMovement` (F2) | same | `frame.pending` contains `approach_target` with `outcome="unknown"` and `outcome="accepted"` from node `task:x`; tank at 40% | cast intent is a heal; the movement ledger still lists the op under `task:x`; no `pending` gate appears in `out.channels.cast.losers` |
| `TestStackHealerFollowsChargingTankIntoRange` (F3) | `behavior_stack_range_test.go` | Multi-tick: tank engages a boss 60 yd away; healer is following; then tank drops to 70%, a dead rogue is nearby, the tank has a dispellable debuff, healer knows Shadow Word: Pain | Tick 1: movement intent toward tank at keep-range priority beating `follow`. After the tank is injured: cast intent heal (or instant alternative while moving). No `resurrect`, `cleanse` or `offense` wins cast while any heal bid exists. `resurrect` wins only after no member is below threshold. |
| `TestStackCancelPopsStuckEnterInstance` (F4) | `behavior_stack_lifecycle_test.go` | `enter_instance` node with an outstanding `operation` that never resolves; owner sends `cancel_task {id}` | Next tick: node `finishing`, no non-cleanup bids, `follow` wins movement. After the cleanup deadline: node `popped` with status `cleanup_unverified`; op ids in `retired`; a late receipt for that op is recorded, not replayed. |
| `TestStackHealCoexistsWithHazardFearAndWait` (F5) | `behavior_stack_coexist_test.go` | Table-driven: (a) sludge withdrawal + tank at 50% with Renew learned; (b) Princess dust; (c) Sonic Burst; (d) feared + tank at 30%; (e) `wait_here` + tank in range at 50%; (f) `wait_here` + tank out of range at 30% | (a–c) movement winner `hazard`, cast winner `healing` with an instant rank; with only cast-time ranks, cast is empty and reports `stationary_cast_yields_to_movement`. (d) `healing` `suspended(feared)`, cast winner `control_recovery`; next tick without fear flag, heal resumes. (e) movement winner `wait_here` hold, cast heal. (f) movement winner `healing` `into_range`; wait task reports `anchor_interrupted_by_healing` and stays live. |
| `TestHealingNodeCannotBeRemoved` (I1) | `behavior_stack_lifecycle_test.go` | `cancel_task {id:"healing"}`, `cancel_task {}`, a superseding wait, `import_state` with a checkpoint missing `healing`, a Lua error inside `healing.lua` | `healing` is present every tick; refusals recorded as `pinned_transition_refused`; a handler error reports `suspended(handler_error)` **for that tick only** and is re-evaluated next tick |
| `TestSuspensionIsLevelTriggered` (I2) | same | Alternate stunned/not stunned, dead/alive, unknown `aliveKnown=false` | suspended exactly on ticks with a positive fact; active when unknown |
| `TestStepDispatchesMovementAndCastIntents` | `pkg/modules/runtime/policy_channels_test.go` | Lua returns `intents.movement` (`approach_target`) and `intents.cast` (`heal`, instant) | two reservations, two receipts with `channel`, send order movement → cast; a failed movement send still sends the cast |
| `TestReserveIntentsAllOrNothing` | `pkg/behavior/session_intents_test.go` | one reservation invalid | no ids reserved; ticket consumed once |

### 10.2 Existing tests that must keep passing

Run the whole package at every step:

```bash
go test ./pkg/world/ ./pkg/behavior/ ./pkg/modules/runtime/ ./modules/buddy-actions/ ./behaviors/
```

These tests pin the relations the "last word" override broke. A reviewer
should check them explicitly at each step:

* Hazard: `encounter_princess_dust_test.go`, `encounter_sonic_burst_test.go`,
  `moving_sludge_owned_withdrawal_test.go`, `moving_sludge_support_test.go`,
  `cloud_point_adjustment_test.go`, `melee_withdrawal_test.go`,
  `passive_distant_prior_test.go`, `encounter_ranged_*_test.go`
* Fear/control: `control_recovery_policy_test.go`,
  `automatic_control_lifecycle_test.go`, `stationary_control_test.go`
* Holds and tasks: `encounter_tasks_policy_test.go`,
  `encounter_destination_cleanup_test.go`, `encounter_pull_back_test.go`,
  `orphaned_task_renewal_test.go`, `owned_key_task_test.go`, `summon_test.go`
* Healing and support: `encounter_healing_authority_test.go`,
  `encounter_healing_witness_test.go`, `encounter_heal_position_policy_test.go`,
  `encounter_standing_heal_policy_test.go`, `support_lua_policy_test.go`,
  `support_retry_lua_test.go`, `cleanse_policy_test.go`,
  `automatic_priest_resurrection_test.go`, `resurrection_policy_boundary_test.go`,
  `interrupt_policy_boundary_test.go`
* Custody: `encounter_unknown_custody_test.go`, `policy_host_test.go`,
  `pkg/modules/runtime/policy_dispatch_state_test.go`,
  `policy_button_press_test.go`, `policy_close_custody_test.go`
* Rest, loot, upkeep: `active_drink_priority_test.go`,
  `encounter_drink_aura_test.go`, `consumable_policy_test.go`,
  `passive_drink_lease_test.go`, `encounter_corpse_loot_test.go`,
  `buffs_lua_policy_test.go`, `encounter_stationary_buff_test.go`,
  `auto_equipment_policy_test.go`, `death_recovery_policy_test.go`,
  `ghost_recovery_policy_test.go`, `encounter_flightpoint_test.go`
* Engage and boss: `encounter_boss_script_policy_test.go`,
  `encounter_explicit_pull_policy_test.go`, `encounter_goal_engage_test.go`,
  `encounter_patrol_*_test.go`, `warrior_policy_test.go`,
  `warrior_battle_shout_policy_test.go`

Where an existing test asserts on `out.action` and the new behavior
legitimately emits two intents, update the assertion to read
`out.intents[channel]`. Do not weaken it. Each such edit must be listed in
the PR description with a one-line justification. An existing assertion that
a heal is *absent* (for example a wait-here test asserting no approach) is a
behavior decision. Re-check it against AGENTS.md: "keep normal healing …
available".

---

## 11. Migration plan

Each step is one reviewable PR to the fork's `main`. Each step passes the
whole §10.2 list plus its own new tests. Order is chosen so live behavior
improves early and the risky Go change lands after the Lua shape is proven.

**Step 0 – Land PR 618** (`claude/heal-not-vetoed`): heals no longer gate on
`caster.ready`, rank readiness or pending. Prerequisite for F1/F2 tests.

**Step 1 – Stack runtime, no wiring.** Add `behaviors/behavior-stack.lua`
(node record, FSM, exclusive groups, retired ring, arbitration, coupling,
projection, export/import) with pure unit tests in
`behaviors/behavior_stack_test.go`: transitions table, pinned refusals,
level-triggered suspension, tie-breaks, coupling cases. Compose it in
`readEncounterBundle` and production composers, unused. No behavior change.

**Step 2 – Per-channel custody.** Go: `pendingAction.channel/nodeId`, frame
rows, receipt payload. Lua: delete the `#frame.pending` admission tests listed
in §7.2 and the `pending` early return in `healing.lua`. Replace them with
own-op checks where a module needs to avoid double-issuing *its own* step.
New: F2 test. Must pass: custody list in §10.2. Release per §9.7 (Go change).

**Step 3 – Pinned healing node over the legacy chain.** Wrap the whole
existing `decide_core` as one task-band node `legacy`. It returns its
`out.action` as a bid on the channel given by the §5 table, at a priority
derived from an *origin tag*. Every `out.action = X` site in
`encounter-session.lua` is changed to `set_action(out, X, "<origin>")`, where
origin ∈ {`hazard`, `control_break`, `owner_spell`, `interrupt`, `cleanse`,
`resurrect`, `task_hold`, `task_dest`, `drink`, `engage`, `buff`, `loot`,
`death`, `follow_mount`, `flightpoint`, `equipment`, …}. The priority comes
from the §6.2 table. Add the pinned `healing` node, extracted from the heal
branch, which is deleted from the chain. Run arbitration and coupling.
Project `out.action = legacy_single(intents)` (old host).
New: F1, F3, F5 tests, `TestHealingNodeCannotBeRemoved`,
`TestSuspensionIsLevelTriggered`. This step replaces the failed "last word"
override: hazard, fear and wait keep their channels by priority, and heal
takes only the cast channel. Lua-only: reload in the running client and
verify per AGENTS.md.

**Step 4 – Go multi-intent dispatch.** `ReserveIntents`, `intents`
dispatch, send order, `channelIntentsSupported` reflection, receipts with
channel. Lua projects `out.intents` when supported. New:
`TestStepDispatchesMovementAndCastIntents`, `TestReserveIntentsAllOrNothing`.
Release per §9.7 and verify live: Arlen moving toward the tank while landing
Renew in the same tick.

**Step 5 – Peel nodes out of `legacy`**, one sub-PR each, in this order (most
safety-relevant first). Each sub-PR deletes the branch from the chain and the
matching post-filter, and adds the node:
 5a `control_recovery`, `defense` (interrupt), `cleanse`, `resurrect`;
 5b `hazard` (movement points, cloud points, ranged body-standoff,
 sludge/dust/sonic);
 5c `death`;
 5d task nodes from `encounter-tasks.lua` (`wait_here`, `wait_for_pull`,
 `ranged_pull`, `pull_back`, destination group, `party_summon`,
 `use_owned_key`) with §4.4 cancellation, adding the F4 test. `M.allow` is
 deleted in this sub-step; its rules are now priorities and couplings;
 5e `engage`, `crowd_control`, boss scripts, patrol;
 5f `rest`, `buffs`, `loot`, `upkeep`, `flightpoint`, `follow` (+ mount).
Each sub-PR lists which §10.2 files cover the moved behavior and must stay
green.

**Step 6 – Unfold Go readiness** (§9.5). New proto fields, `Ready` and
`Reason` deprecated but populated. Add a Go test that `Healing.Caster`
reports `moving=true` with `Ready` still computed for old bundles, and that
cast-time ranks are no longer hidden while moving. Release per §9.7.

**Step 7 – Delete `legacy`.** `decide_core`, `decide_encounter` and
`decide_policy` are gone. `decide()` is: bind observation → `stack.tick` →
`arbitrate` → `couple` → `project` → node `arbitrated` hooks → goal-intent
decoration. `out.action` stays only as the `legacy_single` compatibility
projection until no supported host lacks `channelIntentsSupported`.

**Step 8 – Live verification and record** (AGENTS.md "Keep verified behavior
in main and in live releases"): Dire Maul West Illyanna Ravenoak with the
five companions. Pass criteria: tank never drops below 30% without a heal
attempt receipt within 2 s; healer stays within heal range during the
engagement; no healer resurrection or offense press while any member is below
85%. Record source commit, artifact versions, live profile, and the checks
that passed.

---

## 12. Decisions the implementer should not re-open

* Priority is per bid, not per node or band. Bands only decide whether a
  node can be popped.
* Suspension is computed from positive observations each tick. Nothing may
  call `suspend(node)`.
* Movement is a goal and is superseded. Casts are presses and are never
  coalesced or fenced.
* `out.action` survives only as a compatibility projection.
* No new Go RPC is required for stationary casts. Use `movement_owner` holds.

## 13. Open questions for Joel

1. Should an owner explicit spell request (760) outrank critical healing
   (730/740)? This design says yes, because the request is one press and the
   heal resumes next tick. The alternative is to put it at 700.
2. Should keep-range (500) outrank a `wait_for_pull` hold (560) when the tank
   has engaged *outside* the response range and nobody is injured yet? This
   design says no: Joel's wait instruction wins until someone is hurt.
3. Melee-stop before heals: drop it (casting while auto-attacking is legal),
   or keep it for hybrid healers?
