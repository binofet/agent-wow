# Policy interface and training recorder

Status: specification, version 1 (`schema_version: 1`). Sections marked
**today** describe code on `main`; sections marked **proposed** are not built.
The recorder in section 9 implements the parts marked **recorded in v1**.

Audience: anyone writing a policy (Lua, scripted, or a network), and anyone
reading the recordings to train one.

## 1. Purpose

One contract for every decision maker, and one aligned dataset from all of
them:

```
act(observation) -> action          once per tick, per body
row = {observation, action, outcome, source}
```

The same row format is produced by a companion running Lua, by a companion
running a network, and by reconstruction of a human's play from what a nearby
companion saw. A network is pretrained on scripted rows, fine-tuned on human
rows, and relabelled by asking a script what it would have done in a state the
network reached (DAgger). Lua remains the fallback policy.

Rules that bound this document (from `AGENTS.md`):

- The policy owns every gameplay decision. Go observes, encodes and reports.
- Go never refuses, delays or merges a button press. Every press is transmitted
  and its result is reported, including presses the server will reject.
- The game server is touched only through its public protocol.

Three further goals shape the schema:

- **Many bodies at once.** Each body records independently, with no shared
  file and no coordinator, so a 20-body battleground records as 20 streams.
- **Exact replay.** A recording holds every input the policy received, in
  order, so a decision can be re-run and compared.
- **Portability.** The core schema says "body, units, abilities, zones,
  controls". Game-specific numbers (spell IDs, creature entries, class IDs) are
  opaque integers in a namespace named in the header (`game`), and
  game-specific extras sit under `ext`. Nothing in the core depends on WoW.

## 2. Terms

| Term | Meaning |
|---|---|
| body | One character in the world, identified by GUID. |
| policy | Whatever maps an observation to an action for one body. |
| tick | One call of `act`. Numbered from 0 within an episode. |
| episode | One body's continuous stay in one world visit under one recording. Section 7. |
| slot | A small integer standing for a unit or an ability within one episode. Section 6. |
| row | One tick's observation, action, outcome and source. Section 8. |
| observer | For human rows: the companion whose packet stream was used. |

## 3. The tick

### 3.1 Today

The harness already runs a fixed-rate loop. `runObservation`
(`pkg/modules/runtime/policy_driver.go`) fires every
`policyObservationInterval = 250 ms`. Each firing calls `observeAndStep`, which:

1. reads `buddy-actions.encounter_observation` and up to three context feeds
   (`buddy-inventory.state`, `buddy-loot.observe_corpses`,
   `buddy-inventory.rolls`), each with a 250 ms budget;
2. enqueues each as a Lua event (`encounter_observation`, …) and gets a
   sequence number;
3. calls `Session.Decide` with `{kind, observationSequence, observationSequences}`;
4. takes at most one `action` from the decision, resolves it to an RPC,
   reserves an action ID, and sends it on a separate goroutine;
5. later enqueues one or more `action_result` events carrying the outcome.

Only one read/decide is in flight. A firing that arrives while the previous one
is still running is skipped. Other events (owner commands through
`session.send_event`, receipts) are queued between ticks and drained before the
next decision. So "event-driven" Lua is already a tick loop with an event queue
in front of it.

### 3.2 Contract

- `act` is called once per tick with the observation for that tick. It returns
  exactly one action. "Do nothing" is an action (`button: none`, `keys` unchanged).
- The decision tick is **4 Hz (250 ms)**, the existing interval. Section 12
  proposes 10 Hz for the movement part once a key-level actuator exists.
- Ticks are numbered by the harness (its observation-cycle counter) and only
  ever increase. A firing skipped because the previous decision was still
  running does not take a number; a cycle whose observation read failed takes
  one and leaves a hole. Time is `t_ms`, not `tick × tick_ms`. The validator
  reports the median and maximum interval between rows.
- **Ordering.** The observation of tick *t* is the state at the instant tick
  *t* starts. The action of tick *t* is what the body does in the interval
  from that instant until tick *t*+1 starts. Nothing in `obs` of tick *t* is
  later than its action. This holds for every source: a companion's decision is
  taken on that observation and sent after it; a human's presses and keys seen
  in [*t*, *t*+1) are assigned to tick *t* (section 10.4).
- Everything that arrived since the previous tick (orders, outcomes) is folded
  into the observation. A policy never needs a second input channel.
- A policy may keep private state between ticks. It may hand the harness an
  opaque `internal_state` blob each tick; the harness records it and never
  reads it (section 8.4).

### 3.3 The three kinds of policy

| Policy | How `act` is carried | Status |
|---|---|---|
| Lua | `on_event` receives the raw observation; `decide` returns `{action=…}`. The harness converts both to this schema at the recording point. | today |
| Scripted bot | Same as Lua. A scripted bot is a Lua policy; its source is `lua:<revision>`. | today |
| Network, out of process | One request per tick on a local socket: the canonical observation (section 4) in, the canonical action (section 5) back, within a deadline. A late, missing or unusable reply is recorded and the Lua decision acts. Section 9.2. | built: shadow, and control behind a switch |

The harness converts between today's Lua shapes and the canonical schema in one
place (`pkg/policyrecord`). Lua policies do not change. A network sees only the
canonical form. Both are recorded through the same code path, so their rows are
identical in shape.

## 4. Observation

`schema_version` is an integer. Adding a field does not change it. Renaming,
removing or changing the meaning of a field increments it. Readers must ignore
fields they do not know.

**Unknown values.** Any value the body could not actually see is absent
(equivalently `null`), never zero. A zero in a recording is an observed zero.
The logical `known` mask for a field is "the key is present and not null".
Set-level knowledge, which absence cannot express, is in the `known` object
(section 4.8).

Coordinates: `pos` is absolute `[x, y, z]` in yards on `map`; `rel` is
`[dx, dy, dz]` from the body to the thing. `facing` is radians. Networks should
use `rel`; `pos` is kept for replay and geometry.

The **Source** column says where each value comes from in
`EncounterObservationResponse` (`modules/buddy-actions/actions.proto`), written
as the JSON path the policy host sees, or says it is missing. "Recorded in v1"
means the recorder writes it now.

### 4.1 Header fields (on every observation)

| Field | Source | v1 |
|---|---|---|
| `tick` | harness tick counter (`observationCycle`) | yes |
| `t_ms` | monotonic ms since episode start (`behavior.ClockReading.MonotonicMs`) | yes |
| `map` | `mapId` | yes |

### 4.2 `self`

| Field | Source | v1 |
|---|---|---|
| `slot` | always 0 | yes |
| `class`, `race`, `level` | `players[self].classId/raceId/level` with `…Known` | yes |
| `hp`, `hp_max` | `players[self].health/maxHealth`, `healthKnown` | yes |
| `power_type`, `power`, `power_max` | `players[self].powerType/power/maxPower`, `powerKnown` | yes |
| `alive` | `players[self].alive`, `aliveKnown` | yes |
| `pos`, `facing` | `players[self].x/y/z/orientation`, `positionKnown` | yes |
| `pos_age_ms` | `players[self].positionAgeMs`, `positionAgeKnown` | yes |
| `moving`, `swimming` | `players[self].moving` (`movementKnown`), `swimming` | yes |
| `in_combat` | `players[self].inCombat`, `combatKnown` | yes |
| `target` (slot) | `players[self].selectedTargetGuid` | yes |
| `combo_points` | `players[self].comboPoints`, `comboKnown` | yes |
| `run_speed` | `players[self].groundRunSpeed` | yes |
| `auras[]` | `support.playerAuras[targetGuid = self]`, section 4.4 | yes |
| `casting {spell, remaining_ms, target}` | **missing** for the body itself. Creatures have `activeCast`; the body's own cast is visible only as `State.spell_presses`, which is not in the encounter observation. | null |
| `gcd_remaining_ms` | **missing.** `spells[id].ready` folds cooldown, GCD and cost into one flag. | null |
| `control` (feared, stunned, rooted, silenced) | partly: `support.controlRecovery.fleeing`. Other states **missing** as flags; derivable from `auras[].types`. | `fleeing` only |
| `keys` (movement keys held as the tick starts, section 5.3) | the body's own last written movement packet (`session.OwnMovementReport`): its forward, backward and strafe flags, the facing change since the previous tick, and a jump written since then. Read by the recorder, not yet part of the encounter observation Lua sees. | yes |

### 4.3 `units[]`

One entry per unit the body currently observes, in slot order. Slot 0 is the
body and is not repeated here.

| Field | Source | v1 |
|---|---|---|
| `slot` | episode slot table (section 6) | yes |
| `kind` | `party` if in `party.group.members`; `player` for another player; `creature` otherwise | yes |
| `is_owner` | GUID equals `navigation.ownerGuid` | yes |
| `entry` | `targets[g].entry` (creatures) | yes |
| `class`, `level` | `players[g].classId/level`; `targets[g].level` | yes |
| `hp`, `hp_max`, `alive` | `health/maxHealth/alive` with `…Known` | yes |
| `power_type`, `power`, `power_max` | players only | yes |
| `pos`, `rel`, `facing` | `x/y/z/orientation`, `positionKnown` | yes |
| `pos_age_ms` | `positionAgeMs` | yes |
| `dist` | computed from `rel`. `targets[g].distanceToSelfObserved` is kept in `ext` because it uses the last server pose of the body. | yes |
| `moving` | players: `moving`; creatures: `movementFlags != 0` or `trajectory.known` | yes |
| `in_combat` | players: `inCombat` | yes |
| `target` (slot) | players: `selectedTargetGuid`; creatures: `attackObservation.targetGuid` when `targetKnown` | yes |
| `attacking` (slot) | creatures: `attackObservation.victimGuid` when `victimKnown`; `engagement[g].victimGuid` | yes |
| `attack_age_ms` | `attackObservation.ageMs` | yes |
| `casting {spell, remaining_ms, target}` | creatures: `activeCast`. Players: **missing**. | creatures |
| `auras[]` | players: `support.playerAuras`; creatures: `visibleAuras.slots` | yes |
| `mark` | `party.raidTargets.marks[].icon` where `targetGuid` matches | yes |
| `attackable` | `targets[g].attackable` | yes |
| `hostile` | `targets[g].factionTemplateHostileToSelf` | yes |
| `reach` | `combatReach` | yes |
| `los` (line of sight from body) | **missing** per unit. `buddy-actions.line_of_sight` answers on request. | null |
| `ext` | `unitFlags`, `factionTemplate`, `npcFlags`, `dynamicFlags`, `protected`, `meleeReady` | yes |

### 4.4 Aura entries

`{spell, caster (slot or null), remaining_ms, positive, dispel, types[]}` from
`ObservedAura` (`spellId`, `casterGuid`, `remainingMs` when `durationKnown`,
`positive`, `dispelType`, `auraTypes`) or `VisibleCreatureAura`. A caster with
no slot is `null`.

### 4.5 `spells[]`

One entry per ability the body knows, in spell-slot order.

| Field | Source | v1 |
|---|---|---|
| `slot` | episode spell table (section 6) | yes |
| `id` | key of `spells` (decimal spell ID) | yes |
| `ready` | `spells[id].ready` | yes |
| `available` | `spells[id].available` (resources, cooldown and requirements for this rank) | yes |
| `cost`, `power_type` | `cost`, `powerType` | yes |
| `cast_ms` | `castTimeMs` | yes |
| `range_min`, `range_max` | `minRange`, `maxRange` | yes |
| `cooldown_ms`, `gcd_ms` | `cooldownMs`, `globalCooldownMs` (catalog durations, not remaining time) | yes |
| `cooldown_remaining_ms` | **missing.** Only the folded `ready` flag exists. | null |
| `ext` | `capability`, `targetRule`, `familyId`, `rank`, `requiresBehind`, `requiresStealth`, `requiresFacing` | yes |

Items the body can use (`use_item`) have no slot table in v1. **Missing.**

### 4.6 `zones[]` (ground effects)

`{spell, caster (slot or null), rel, radius, age_ms}` from `groundEffects[]`
(`spellId`, `casterGuid`, `x/y/z`, `radiusYards`, `firstObservedAtUnixMs`).
Remaining duration is **missing**: the server does not send it and the field
`serverCastTimeMs` is a wrapping realm clock.

### 4.7 `orders` and `last`

`orders`: the latest instructions to this body, one entry per channel:
`{command: {seq, value}, party: {seq, from (slot), value}}`.

- `command`: the most recent `session.send_event` event with
  `kind: "command"` (`{task: "wait_for_pull", …}`). v1 yes; under raw capture
  every such event is also kept as an `event` record.
- `party`: the most recent party addon message, `party.messages[]`
  (`senderGuid`, `fields`). v1 yes.
- Free chat text is **missing** from the encounter observation.

`last`: the most recent action this body issued for which an outcome report
had arrived when the row was built: `{tick, action_id, button, status, reason}`
(section 5.5). `tick` is the tick that issued it. v1 yes.

### 4.8 `known`

Set-level knowledge that nulls cannot carry:

| Field | Meaning | Source |
|---|---|---|
| `units_complete` | every unit the body's client had in view is listed | `nearbyCreaturesComplete` |
| `units_omitted` | units seen this tick that got no slot | slot table full |
| `spellbook` | `full`, `partial` (only abilities seen used), or `none` | `spellbookKnown`; `partial` for human rows |
| `zones` | ground effects are tracked at all, and none were dropped | `groundEffectsSupported && !groundEffectsOverflow` |
| `marks_complete` | absent marks are really absent | `party.raidTargets.complete` |
| `auras_complete[]` | slots of units whose aura list is a full baseline | `PlayerAuras.complete`, `VisibleCreatureAuras.complete` |
| `estimated[]` | names of observation fields that hold an estimate, not an observation (for example `spells.cooldown_remaining_ms` on human rows). Estimated action fields are named on the row instead (`estimated`, section 8.1). | reconstruction |
| `viewpoint` | `self` when the body's own client produced the observation; `observer` when another body's packet stream did | recorder |
| `observer_dist` | for `viewpoint: observer`, yards from observer to body. Beyond normal view range the row is unreliable. | reconstruction |

## 5. Action

An action has three parts, chosen independently each tick.

```
button   which button was pressed this tick, if any
target   what the press, or the body's selection, points at
move     how the body is steered
```

### 5.1 `button`

| Value | Meaning | Today's capability / RPC |
|---|---|---|
| `none` | no press | (no action) |
| `spell(slot)` | cast the ability in that spell slot | `cast_spell` → `CastSpell`. Also the typed presses `heal` → `CastHeal`, `offense` → `CastOffense`, `buff` → `CastBuff`, `cleanse` → `CastCleanse`, `interrupt` → `InterruptCast`, `polymorph` → `Polymorph`, `sap` → `Sap`, `cast_self` → `CastSelf`, `fear_break` → `BreakControl`, `resurrect` → `ResurrectOnce`, `create_item` → `CreateItem` |
| `attack` | start auto-attack | `melee_start` → `Melee` |
| `stop_attack` | stop auto-attack | `melee_stop` → `Melee` |
| `cancel` | cancel the current cast or channel | `cancel_spell` → `CancelSpell`; `dismount_ground` → `DismountGround` |
| `item(slot)` | use an item | `consume`, `use_item_on_object`. No item slot table yet, so recorded as `aux`. |
| `aux(name)` | anything else the policy asked for, by its capability name | `loot_open`, `loot_roll`, `equip_gear`, `send_party_message`, `set_raid_mark`, `release_interaction`, `travel_to`, … |

`aux` keeps housekeeping actions in the dataset without pretending they are
combat buttons. A network's first versions leave `aux` to the Lua fallback.

### 5.2 `target`

| Value | Meaning | Today |
|---|---|---|
| `keep` | no change | (no `targetGuid` in the action) |
| `unit(slot)` | this unit | `targetGuid`; with `button: none` it is a selection change, `select_target` → `SelectTarget` |
| `self` | the body | `targetGuid == selfGuid`, `cast_self` |
| `ground(rel)` | a point on the ground | `cast_spell` with `targets.destination {x, y, z}` |

### 5.3 `move`

Movement has two levels. Both are recorded whenever they are known.

**Level 0, `keys`: what a human produces.** The state of the movement keys and
the facing change during this tick:

```
keys { fwd: -1|0|1, strafe: -1|0|1, turn: radians this tick, jump: bool }
```

This is the canonical movement label for training, because it is what the
game's own movement packets carry (forward, backward, strafe, turn and jump
flags plus facing) and so it is observed exactly for humans.

**Level 1, `intent`: a harness-expanded macro.** Navigation stays in Go and
turns the intent into keys.

| Value | Meaning | Today's capability / RPC |
|---|---|---|
| `keep` | leave the standing intent as it is | (no movement action) |
| `hold` | stop | `stop_movement`; `approach_target {stop: true}` |
| `to_unit(slot, range, min_range, behind, los)` | get within range of a unit | `approach_target` → `ApproachTarget` |
| `to_point(rel)` | go to a point | `travel_to` → `TravelTo`; `movement_points_step` → `StepMovementPoints` |
| `follow` | follow the owner in formation | `Follow`, `SetFollowFormation` (standing intent set outside the per-tick action) |
| `step(bearing, ms, jump, back)` | hold a direction for a short time | `move_body` → `MoveBody` (bearing, ≤ 500 ms, jump, backpedal) |

`step` is already a key-level command in all but name. It is the bridge
between the two levels.

Both sources give exact keys, from the same place: the movement packets the
body's client wrote.

- `obs.self.keys` of tick *t* is what the body was holding as tick *t* started
  (the keys of the interval that just ended). It is an input.
- The keys label of tick *t* is therefore `obs.self.keys` of tick *t*+1.
  Human rows also carry it in place as `act.move.keys`, because reconstruction
  completes a row only when the next tick starts. Companion rows are written
  when the decision returns, before the interval has happened, so they leave
  `act.move.keys` absent and a reader takes the next row's `obs.self.keys`.
- Today's Lua emits intents, so companion rows also carry `intent`. Human rows
  have a null `intent`.

A companion's keys are what navigation wrote for it, at heartbeat resolution:
a turn made by a facing packet shows as `turn`, and a jump shows only on the
tick after its packet.

### 5.4 What one decision can carry today

A Lua decision returns at most one `action` object, so its button and its
movement command are alternatives: a tick is a button press, a movement
command, or neither. That part maps to `button`, `target` and `move.intent` by
the tables above, and Lua's action object is kept verbatim in `act.raw`.

A decision can also move the body without an `action`, through three standing
outputs the harness reads beside it. They are part of the action and are
recorded on the same row in `act.move.standing`, so a row never shows "no
movement" while the policy's output is moving the body:

| Decision output | What the harness does with it | In the row |
|---|---|---|
| `followFormation` | sets or refreshes native follow of a leader at an offset (`SetFollowFormation`) | `standing: ["follow_formation"]`; `intent` is `follow` when the action gave no other movement |
| `portalCatchup` | walks the body through the portal its leader took | `standing: ["portal_catchup"]`; `intent` is `follow` likewise |
| `movementPoints` | publishes permitted positions; the body moves only when a later `movement_points_step` action says so | `standing: ["movement_points"]`; `intent` unchanged |

The full output is in the row's `output` under raw capture.

**The second decision.** While an action is being sent, the harness may run
the policy once more on a fresh observation (`movement_points` kind) and accept
only geometry outputs from it; an `action` there is refused. This is a second
`decide` inside one tick. It is recorded as an `advisory` record (tick, the
output keys, and the output under raw capture), not as a row, and exact replay
must run it at the same point.

The canonical action allows a button and a movement change in the same tick.
Sending both from one decision is **proposed**, not built.

### 5.5 Outcome

Every press gets an action ID (`Session.ReserveButtonPress` /
`ReserveAction`) and one or more outcome reports. The canonical status is the
furthest point the press is known to have reached:

| `status` | Meaning | Today's `behavior.ActionOutcome` |
|---|---|---|
| `sent` | bytes written to the server; nothing more known | `transport_accepted`; also `settled_unverified` (final) |
| `accepted` | the server acted on it (cast went off, effect or aura seen) | `confirmed` |
| `failed` | the server refused, or the write failed | `failed` |
| `unknown` | the write or its result cannot be determined; never replayed automatically | `unknown` |
| `not_sent` | the action was malformed or could not be resolved to an RPC, so no write happened | `not_dispatched` |

`reason` carries the server's own answer where there is one:
`server_failure` (the `SpellCastResult` code from `SpellOperation.server_failure`
when `server_failure_known`), else the harness `phase` string
(`server_rejected_no_replay`, `confirmed_effect`, …), else the transport error
(`grpc_status`, `grpc_message`), else the admission phase for `not_sent`.

`not_sent` is not a veto of a press. Spell presses skip encounter admission
(`spellButtonPress` in `policy_host.go`) and are always written. `not_sent`
covers an action Go could not encode (wrong session, non-numeric spell ID) and
non-press housekeeping refused by a lease. The validator counts `not_sent` by
capability so a veto reintroduced by mistake is visible in its output. An
action refused before it got a ledger ID is recorded with the row-local ID
`t<tick>` so that it still has an outcome.

Outcomes arrive after the tick that issued the press, sometimes seconds later
and sometimes more than once (`sent`, then `accepted`). The recording stores
each report as its own `outcome` record with the tick at which it became known.

## 6. Slots

A network cannot emit a 64-bit GUID, and should not learn one. Units and
abilities are addressed by small integers that are stable for one episode.

**Unit slots**

- Slot 0 is the body. The owner (the followed human), if any, takes the next
  slot, then the remaining party members in group-list order.
- Any other unit takes the lowest free slot the first time it is observed.
- A slot is released when its unit has been absent from the observation for
  30 s, or was observed dead and then absent. A released slot is reused only
  after every lower-numbered free slot.
- Capacity is 128 unit slots (`unit_slots` in the header). A unit seen when the
  table is full gets no slot and is omitted from `units[]`;
  `known.units_complete` is false and `known.units_omitted` counts them for
  that tick.
- Every assignment and release is written as a `slot` record before the row
  that first depends on it. Replaying the `slot` records in file order gives the
  exact slot ↔ GUID map at every tick.

**Spell slots**

- At episode start the known spell IDs are sorted ascending and numbered from 0.
  A spell learned later takes the next number. Spell slots are never reused.
- Each assignment is a `slot` record with `table: "spell"`.
- A network should read the spell's ID and features from `spells[]` and treat
  the slot as an index into that list, not as a fixed meaning across episodes.

## 7. Episodes and replay

An **episode** is one body's rows from the start of recording, or the start of
a world visit, until the visit ends or recording stops. A new episode starts
when any of these change: the session ID, the body GUID, or the `visitId`
(which advances on each login verification or new-world packet, including a
same-map teleport). Death, resurrection and a policy reload do not end an
episode; a reload changes `source` on the following rows.

`episode_id` is `<body_guid>-<session_id>-<visit_id>-<start_unix_ms>`. It is
unique across bodies and machines without coordination.

Episodes of bodies that were in the same place at the same time are linked
offline by `started_unix_ms` and `map`, and by the GUIDs in their slot tables.
The recorder does not coordinate bodies.

**Exact replay.** A recording made with raw capture on holds, in file order:

- every event exactly as it was queued for the policy (the JSON body the Lua VM
  receives: observations, orders and receipts), with its sequence number and
  ingress clock;
- the observation sequence numbers and the clock reading given to each decision;
- the policy source text for every revision that ran, by its SHA-256;
- the full decision output.

Re-running the same source over the same events and clock must give the same
decision output, provided the policy is deterministic. The recorded output is
the check. A replay runner that does this comparison is **proposed**; v1 records
the inputs and the expected outputs.

A `gap` record marks any stretch where rows or events were dropped (queue
overflow, disk budget). A replay is exact only between gaps.

## 8. The training row and the file format

### 8.1 Row

```json
{"t":"row","tick":812,"t_ms":203004,"unix_ms":1797106468931,
 "source":"lua:9f2c…","episode":"92-aw-2555082032-7-1797106265927",
 "obs":{…section 4…},
 "act":{"button":{"kind":"spell","slot":14,"id":10934},
        "target":{"kind":"unit","slot":7},
        "move":{"intent":{"kind":"keep"},"keys":null},
        "raw":{…the Lua action object…}},
 "action_id":"4411",
 "estimated":["act.button"],
 "host_calls":["buddy-actions.travel_to"],
 "state":null}
```

`estimated` names action fields that are inferred, not observed. Human rows
always list `act.button` (section 10.2). `host_calls` lists the mutating module
calls other actors made on this body since the previous row (section 9.1); when
it is present, the body's behaviour around this row is not the policy's alone.

`source` is one of:

- `human`: reconstructed from an observer's packet stream;
- `lua:<revision>`: the SHA-256 of the Lua source that decided;
- `nn:<checkpoint>`: a network checkpoint name.

The outcome is not inside the row, because it is not known when the row is
written. It is a later record joined by `action_id`:

```json
{"t":"outcome","tick":815,"action_id":"4411","status":"accepted",
 "reason":{"phase":"confirmed_effect"},"raw_outcome":"confirmed","payload":{…}}
```

A reader presents `{observation, action, outcome, source}` by joining the last
`outcome` record for each `action_id`. The reader in `pkg/policyrecord` does
this join.

### 8.2 Records in a file

| `t` | Purpose |
|---|---|
| `header` | first line of every segment: `format`, `schema_version`, `episode`, `body_guid`, `session_id`, `visit_id`, `game`, `tick_ms`, `started_unix_ms`, `segment`, `source`, `producer`, `observer_guid` (human rows) |
| `policy` | a policy revision started: `revision`, `bytes`, `file` (source text beside the segment) |
| `slot` | slot assigned or released: `table`, `slot`, `guid` or `id`, `op` |
| `event` | under raw capture, every event queued for the policy: `seq`, `kind`, `clock`, `value`. Observation kinds are stored as a delta (section 8.3). |
| `row` | section 8.1. Also `seqs` (observation sequence per feed), `clock`, and under raw capture `output` (the full decision output). `carried` (optional): context feeds not read on this tick because the policy declared a longer interval; their `seqs` entry is the last delivery, not a new observation. Absent when every feed was read. |
| `outcome` | section 8.1 |
| `advisory` | the second, geometry-only decision inside a tick (section 5.4): `tick`, `kind`, `keys`, `output` |
| `shadow` | the action of the policy that did not act on a tick (section 9.2): `tick`, `source`, `status`, `act`, `latency_ms`, `error`, `dropped` |
| `host` | a mutating module call by another actor (section 9.1): `tick`, `source`, `method`, `params`, `error` |
| `signal` | a result event: `tick`, `kind` (`death`, `revive`, `kill`, `world_state`), `slot`, `id`, `value` |
| `gap` | rows or events lost: `from_tick`, `to_tick`, `reason`, `dropped` |
| `end` | last line of an episode: `reason`, `rows`, `complete`, `result` (count of each signal kind in the episode) |

**Result signals.** A reward is computed offline from `signal` records, not
chosen by the recorder. `death` and `revive` are the body's own, from
`self.alive`. `kill` is a killing blow credited to the body
(`SMSG_PARTYKILLLOG`) and `world_state` is a server world-state change
(`SMSG_UPDATE_WORLD_STATE`: battleground scores, flag and node states, by the
game's own IDs); both are written by reconstruction today and are **missing**
from companion recording, whose observation does not carry them. Win or loss
of a battleground is a world state plus the end of the visit; a named
`win`/`loss` signal is **proposed**. Mode-specific results go under `ext` when
added.

### 8.3 On disk

```
<root>/<body_guid>/<episode_id>/seg-000000.ndjson.gz
                                seg-000001.ndjson.gz
                                policy-<revision>.lua
```

- **Format: gzip-compressed NDJSON**, one record per line. Reasons: the
  existing captures and Python tools are NDJSON; 64-bit GUIDs survive as
  strings; a schema that is still moving needs no code generation; a truncated
  file is readable up to the last complete line; any language can read it. A
  fixed tensor format (for example Parquet or `.npz`) is an export made from
  these files once the feature set settles, not the record of truth.
- **One directory per body.** No file is shared between bodies, so any number
  of bodies on one machine record at once without locks.
- **Rolling segments.** A segment closes at 32 MiB compressed or at episode
  end. Each segment starts with a header, re-states the live slot tables, and
  its first observation event of each kind is complete, so it is readable
  alone.
- **Observation delta.** An observation `event` repeats only the top-level keys
  whose JSON changed since the previous one of its kind in the segment
  (`same: [keys…]` lists the rest). The spell table, party and templates are
  large and rarely change; in a saved live observation they are 23 KB of 44 KB.
  The reader expands deltas back to complete values.
- **Bounded disk.** A per-body byte budget (default 2 GiB), applied at
  episode boundaries so that no episode is ever cut or partly deleted. With
  `--policy-record-full=stop` (default) no new episode starts once the budget
  is reached; the open episode runs to its own end. With `drop-oldest` the
  oldest whole episode directories of that body are deleted until usage is
  under 90% of the budget, then the new episode starts. In both modes one
  episode may overrun the budget by a quarter before it is closed with
  `end {reason: "budget", complete: false}`, which bounds the disk against a
  single endless visit. (Open decision 6.)
- **Never in the way.** Records go through a bounded queue to a writer
  goroutine. If the queue is full the record is dropped and a `gap` is written;
  the policy tick never waits for the disk. A write error stops recording and
  is logged; it never stops the policy.
- **Off by default.** `char play --policy-record <dir>` or
  `AGENT_WOW_POLICY_RECORD`. `--policy-record-max-bytes` sets the budget and
  `--policy-record-full` what happens at it.
  `--policy-record-raw=false` drops `event` records and the decision output
  (rows and outcomes only, not replayable).
- **Reading.** `go run ./cmd/policyrec validate <dir>` checks a recording
  (known format, increasing ticks, every slot used after its assignment, every
  outcome joined to a row, deltas resolvable) and prints row counts by source,
  the action distribution, outcomes and mask coverage.

### 8.4 Internal-state blob

A policy may return `internalState` beside `action` in its decision output. The
recorder stores it in the row's `state` field unchanged: any JSON value up to
64 KiB, or `{"encoding":"base64","data":"…"}` for binary such as activations.
Larger blobs are dropped and counted. The harness never interprets it. For Lua
the full decision output is also kept under raw capture, which already exposes
task frames and queue state.

## 9. Where companions are recorded (**recorded in v1**)

One place: `SessionPolicy.observeAndStep` and the `step`/`send` calls it makes
(`pkg/modules/runtime`).

| Moment | Hook | Record |
|---|---|---|
| visit known, before observations are queued | `observeAndStep` → `beginTick` | `header` when the episode changes |
| any event admitted to the Lua session | `behavior.Session` ingress observer | `event` (raw capture); `outcome` for every `action_result` receipt, which covers transport and effect reports |
| decision returned, action reserved or refused | `step` → `recordTick` / `recordRejected` | `slot` records, then the `row` with its `action_id`; `outcome not_sent` for a refusal with no receipt |
| reload | revision change seen at the next row | `policy` and the source file |
| second decision while a dispatch is in flight | `stepMovementPointsObservation` → `recordAdvisory` | `advisory` |
| a module call arriving on the JSON-RPC port | `Manager.invokeJSON` → `recordHostCall` | `host`, and the method name in the next row's `host_calls` |

The hook is below the policy kind: it sees the observation the harness built
and the action that came back. A network attached at the same point is recorded
by the same code.

### 9.1 Actions that do not pass through the hook

The policy is not the only thing that acts on a companion. The connected model
host (`dev/converse`) and the Python tools call module methods directly on the
body's RPC port: `buddy-actions.travel_to`, `follow`, `acquire_interaction` /
`release_interaction`, `cast_spell`, `travel_trainer`, `travel_quest`,
`pick_lock`, `create_item` and others. Those calls move the body, press its
buttons and take leases without any decision of the recorded policy.

They are recorded, but not as rows:

- Every call on the JSON-RPC port whose manifest effect is not `read` or
  `query` is written as a `host` record with `source: "host:jsonrpc"`, its
  method, its parameters (up to 4 KiB) and its error if it failed.
- The next row lists those method names in `host_calls`. The validator reports
  the share of rows so marked and the calls by method.
- The caller is not identified beyond the port: the RPC carries no caller
  name. A `host:<name>` source needs the hosts to send one; **proposed**.

A training set for imitating the policy should drop or down-weight marked rows
and the rows that follow a movement call until the next policy movement
action; the recorder does not make that choice. The lasting fix is the one the
repository rules already ask for: gameplay requests from a host go in as
structured policy input (`session.send_event`), where they are an order in the
observation and the response is the policy's own action.

Encounter-specific Go (`thermaplugg_policy.go`, `fargodeep.go`) also acts
outside the hook and is not recorded at all (open decision 10).

### 9.2 The policy socket (`policy-act-v1`)

An out-of-process policy attaches at the same hook. The harness is the client
and dials a Unix or loopback TCP socket, one connection per body, so one policy
process can serve many bodies and be restarted without touching a character
session. Lines are JSON, one message each:

```
harness → policy  {"t":"hello","protocol":"policy-act-v1","schema_version":1,
                   "game":"wow-wotlk-12340","body_guid":"92","mode":"shadow",
                   "tick_ms":250,"deadline_ms":100}
policy  → harness {"t":"ready","source":"nn:<checkpoint>"}
harness → policy  {"t":"obs","episode":"…","tick":812,"obs":{…section 4…}}
policy  → harness {"t":"act","tick":812,"act":{…section 5…},"state":…}
```

`act: null` abstains. A spell button may name its slot, its spell ID or both.
The observation is the same object the tick's row records.

Switches on `char play` (all off by default; the socket needs
`--policy-record`, so a policy that sees or moves a body is always recorded):

- `--policy-act <unix:/path|host:port>` attaches a policy.
- `--policy-act-mode shadow` (default) or `control`.
- `--policy-act-deadline-ms` (default 100, at most 200).

**Shadow.** Lua decides and acts exactly as without the socket. After the row
is written the observation is sent without waiting; the reply is written when
it arrives as a `shadow` record joined to its row by `tick`. A policy that is
absent, slow or wrong costs the tick nothing.

**Control.** Lua decides first, as always, so its state and its fallback are
current. The harness then asks the policy and waits up to the deadline. The
answer replaces Lua's action for that tick only if all of these hold: it
arrived in time, it is a well-formed action, and it can be lowered to an action
object the harness already dispatches. The lowering is the inverse of the
tables in section 5:

| Canonical | Lowered to |
|---|---|
| `spell` on `unit(slot)` / `self` | `cast_spell {spellId, targets}` |
| `attack` on `unit(slot)` | `melee_start {targetGuid}` |
| `stop_attack` | `melee_stop` |
| `move.intent` `to_unit` / `hold` / `step` | `approach_target` / `stop_movement` / `move_body` |
| `none` with `keep` | no action this tick |

The lowered action then takes the same resolve, admission, reservation and send
path as a Lua action; nothing is added to or removed from that path. In every
other case the Lua decision stands untouched. Each tick's row names the policy
that acted in `source`, and a `shadow` record keeps the other one:

| `shadow.status` | Meaning | Who acted |
|---|---|---|
| `superseded` | Lua's action, replaced by the network's | network |
| `abstained` | the network answered `null` | Lua |
| `timeout`, `disconnected` | no answer inside the deadline | Lua |
| `fenced` | Lua's proposal could not be closed in the ledger, so nothing was replaced | Lua |
| `yielded` | Lua proposed an action the canonical action cannot express (a movement lease, loot roll, party message, equipment change and the like); control covers presses and movement only | Lua |
| `held` | Lua's output carried `attachedPolicy = {hold = true, reason = ...}`: the body stays with Lua for the tick (an owner's hold or stop, a dead body, an operator recovery, an action of Lua's own in progress). The answer is recorded with Lua's `reason` | Lua |
| `late` | the answer that arrived after its deadline; never sent | Lua |
| `invalid` | the answer was not an action | Lua |
| `unmappable` | the action names a free slot or something with no actuator | Lua |
| `answered` | shadow mode: the network's action, never sent | Lua |

Limits of control today, each visible in the record and none silent:

- One action object per decision, so a button wins over a movement intent in
  the same answer; the row lists what was left out in `dropped`.
- `move.keys`, ground-targeted spells, items, `to_point` and a bare target
  change have no lowering yet. Keys wait on decision 1.
- When the network's action is a movement, Lua's `followFormation` and
  `portalCatchup` outputs are not renewed that tick, so two movers do not
  fight. When it is not, they stand.
- Lua still runs every tick, and its ledger stays true. When its own
  proposal is replaced it receives a `not_dispatched` receipt for it before
  the network's action is reserved under a ledger ID of its own; the receipts
  of that action reach Lua like any other. The superseded ID is on the tick's
  `shadow` record.
- The superseded receipt has the shape of any other admission rejection:
  `admissionRejected: true`, `transport_written: false`, `admissionPhase:
  superseded_by_attached_policy`, the proposal's `capability`, `owner` and
  `mode`, and Lua's own `actionRequestId` as `policy_request_id`. The
  network's action never carries Lua's request ID.
- What this does not cover. A superseded receipt has no `target_guid` or
  `spell_id`, because only a sent action has them; a Lua wait that clears
  only on those fields, or that was set when the action was proposed and has
  no receipt handling at all, does not clear. A Lua policy that assumes a
  proposal was sent because it proposed it is wrong for that tick. Several
  stock behaviours have such waits, so control mode is not yet safe to run
  under the stock encounter policy on a live body.
- Control covers presses and movement only, for now. Leases, loot, party
  messages and equipment stay with Lua because the canonical action has no
  way to name them. Bringing those under an attached policy is a later goal
  and needs the action space widened first (decided 12 December 2026).
- `behaviors/control-session.lua` (`dev/encounter-bundle --control`) is the
  Lua session meant to run under control mode. It proposes no presses, so
  nothing of its is ever superseded. It keeps following out of combat, loot,
  death recovery and the operator recovery hold, and it takes the owner's
  word through the ordinary command event: `{task = "attached_policy", mode =
  "run" | "hold" | "stop"}`. `hold` keeps the attached policy from acting
  while Lua carries on; `stop` also has Lua propose nothing. The mode
  survives a reload and has no timeout.
- An owner's stop, logout or pause applies as before. The switch is per
  process: restarting without `--policy-act-mode control` returns the body to
  Lua.

`go run ./cmd/policyrec act-serve --listen <address> --policy idle|repeat-last`
is a reference server, and `policyrec act-eval --rows <dir> --policy-act
<address>` replays recorded rows to any server and prints how often its action
equals the recorded one. The validator reports shadow records by source and
status, agreement with the acting policy, and reply latency.

## 10. Reconstructing a human's play (**recorded in v1**)

Joel's client is not this harness, so his rows are rebuilt from a companion's
view. The input is an observer capture (`--observer-live-capture`,
`warcraft-buddy-live-packets-v3`): the raw server packets one companion
received, with microsecond timestamps. The capture is replayed offline through
the same world-state decoder the live companion uses (`modules/buddy-world`),
with the capture's clock, and sampled every tick with `self` set to the human.

### 10.1 What the observer sees

| Human fact | Packets | Row field |
|---|---|---|
| position, facing, movement keys | `MSG_MOVE_*` broadcasts for the human's GUID (movement flags: forward, backward, strafe, turn, jump; orientation) | `self.pos`, `self.facing`, `act.move.keys` (exact) |
| cast started | `SMSG_SPELL_START` (caster, spell, explicit target) | `button: spell`, `target` |
| instant cast | `SMSG_SPELL_GO` with no preceding start | `button: spell`, `target`, outcome `accepted` |
| cast landed / interrupted | `SMSG_SPELL_GO`, `SMSG_SPELL_FAILURE`, `SMSG_SPELL_FAILED_OTHER` | `outcome accepted` / `failed` with the result code |
| auto-attack | `SMSG_ATTACKSTART`, `SMSG_ATTACKSTOP` | `button: attack` / `stop_attack` |
| target change | `UNIT_FIELD_TARGET` in `SMSG_UPDATE_OBJECT` | `target: unit` with `button: none` |
| health, power, level, class, flags | update fields; `SMSG_POWER_UPDATE`, `SMSG_HEALTH_UPDATE` | `self.*` |
| auras | `SMSG_AURA_UPDATE(_ALL)` | `self.auras`, `units[].auras` |
| other units | creates, updates, monster moves, destroys | `units[]`, relative to the human |
| ground effects | dynamic object creates | `zones[]` |

A press is dated by the packet that reveals it, so it is late by the human's
latency plus the server's processing time (typically 50 to 200 ms; under one
tick at 4 Hz).

### 10.2 What the observer cannot see, and how the row says so

| Not visible | Why | In the row |
|---|---|---|
| presses the server rejected (out of range, on cooldown, no mana, GCD) | `SMSG_CAST_FAILED` goes only to the caster | the tick shows `button: none`. The row's `estimated` lists `act.button`: a `none` on a human row means "no accepted press", not "no press". |
| exact cooldowns and GCD | `SMSG_SPELL_COOLDOWN` is private | `spells[].ready` and `cooldown_remaining_ms` are estimated from the human's cast history and the spell catalog; listed in `known.estimated`. v1 writes `null`. |
| the spellbook and action bars | private | spell slots are assigned to the spells seen cast in the capture; `known.spellbook: "partial"` |
| units near the human but out of the observer's view | the observer's client is not told | `known.units_complete: false`; `known.observer_dist` |
| anything while the human is out of the observer's view | no packets | no row; a `gap` record |
| what the human saw: camera, UI, chat read | not in the protocol | absent |
| orders the human typed | chat opcodes are not in the capture | `orders: null` |
| party members out of range | `SMSG_PARTY_MEMBER_STATS` is replayed without its live transport scope and is ignored in v1 | those members are missing from `units[]` |
| movement intent (where he was going) | only keys are sent | `act.move.intent: null` |
| interaction (loot, vendor, gossip) | client-to-server only | absent |

A client addon that logs real key presses and cooldowns would fill the first
three rows. The repository already has `addons/WarcraftBuddyDemonstration`; its
output can be merged by timestamp. This is **proposed** and not required.

### 10.3 Any player, not only Joel

The reconstruction takes a subject GUID (`policyrec players <capture>` lists
the candidates). Every player in the observer's view can be reconstructed from
the same capture, which is how a battleground with human opponents becomes
training data for all of them at once. `--source` labels the rows; it is
`human` by default and should name the controller when the subject is known to
be scripted.

### 10.4 Rules the reconstruction applies

- **Ordering.** The observation is the decoded world state at the instant
  tick *t* starts. Presses whose packets arrive in [*t*, *t*+1), and the keys
  held over that interval, are the action of tick *t*. A row is written when
  tick *t*+1 starts. The press is dated by the server's packet, so it is late
  by the human's latency and the server's processing, typically well under one
  tick; a press near a tick boundary can land one tick late.
- One press per tick. When two presses are revealed inside one tick (an attack
  and an instant spell), the second moves to the next tick.
- `signal` records are written for the subject's death and revival, killing
  blows credited to it, and every world-state change the observer receives.
- A cast the server flags as triggered (a proc or periodic tick) is not a
  press and is skipped.
- A cast with a cast time fills `self.casting` until its launch or failure is
  seen, so the human's cast bar is known even though a companion's own is not.
- A new episode starts at each world entry of the observer. While the subject
  is not in view no row is written and one `gap` record
  (`reason: subject_not_visible`) covers the stretch.
- Creatures are listed within 100 yards of the subject (`--view-yards`), plus
  its current target. An observer is told about creatures several rooms away:
  unbounded, a dungeon capture averaged 94 units per row and 3 KB per row.
  Players in view are always listed. `known.units_complete` is false.
- Selection changes are taken from `UNIT_FIELD_TARGET`. In the sample captures
  available when this was written, no player's selection field ever changed
  after creation, so target-only actions are absent there; cast and attack
  targets are present. This needs a capture of a real game client to confirm.

## 11. Fields missing today

Gathered from the tables above. Each is a harness observation to add in Go; no
gameplay decision is involved.

| Field | Why it matters | Suggested source |
|---|---|---|
| `self.casting` | a policy cannot see its own cast bar | project `State.spell_presses` / the active operation into the encounter observation |
| `spells[].cooldown_remaining_ms`, `self.gcd_remaining_ms` | `ready` hides how long to wait | `SMSG_SPELL_COOLDOWN`, cast history |
| `self.keys` in the observation Lua and a network receive | v1 records it but does not hand it to the policy | add the own movement flags to `EncounterPlayer` |
| result signals for companions (`kill`, `world_state`, win/loss) | reward for battlegrounds and kills | a world-state and kill-log feed beside the encounter observation |
| caller name on RPC calls | `host:<name>` instead of `host:jsonrpc` | a caller field or header set by each host |
| players' `casting` | interrupt and avoidance decisions against players (PvP) | `SMSG_SPELL_START` for player casters |
| `units[].los` | ranged decisions | batch `line_of_sight` for listed units |
| zone remaining time | when to step back in | spell catalog duration from first observation |
| free chat in `orders` | natural instruction | `buddy-chat` poll, as a context feed |
| item slots | `item(slot)` buttons | `buddy-inventory.state` usable items |

## 12. Open decisions for Joel

1. **Is the canonical movement output keys or intents?**
   Recommendation: **keys are canonical; intents stay as an optional macro.**
   Human rows give exact keys and no intent. Record both levels in every row
   (done in this schema). Add a plain "hold these keys" actuator next (the
   existing `move_body` is close) and train the movement head on keys. Both
   sources already record exact keys from the body's own movement packets. Keep `to_unit` and `follow` so Lua and
   early networks can lean on navigation. Raw OS key and mouse events and
   camera control are out of scope: they need the real game client and vision.

2. **Tick rate.** Recommendation: **keep 4 Hz for decisions now; move the
   harness tick to 10 Hz when key-level movement is the output.** 4 Hz is the
   existing loop, is finer than the 1.0 to 1.5 s global cooldown, and needs no
   change. Key-level steering at 4 Hz would look robotic. Human reconstruction
   can be re-run at any rate from the same captures, so nothing recorded now is
   lost by changing later.

3. **Raw observations in every recording?** Recommendation: **yes, on by
   default.** They are what makes replay exact and what lets schema version 2
   be re-derived from old recordings. Cost is disk: about 630 bytes per row
   with raw events against 340 without, measured by replaying one saved live
   observation (15 units, 70 spells) with synthetic drift. At 4 Hz that is
   roughly 9 MB per body-hour; real play changes more fields per tick, so
   expect a small multiple of that.

4. **Unit slot capacity and release.** Recommendation: **128 slots, release
   after 30 s absent.** Companion rows list what the encounter observation
   lists (about 10 to 40 units). An observer capture is different: the client
   is told about creatures several rooms away, and a three-hour dungeon capture
   averaged 94 units per tick with no bound. Reconstruction therefore lists
   creatures within 100 yards of the subject by default, which is a recording
   bound to confirm, not a tactical filter. Capacity is a header value, not a
   schema change.

5. **Spell identity for networks.** Recommendation: **episode spell slots plus
   the spell ID as a feature.** A fixed global table per class would be simpler
   for a first network but breaks on every newly learned rank.

6. **When the disk budget is reached.** Recommendation: **stop at the
   episode boundary and say so** (the default). `drop-oldest` is built for
   bodies that should always keep their most recent play; it deletes whole
   episodes only. Neither mode removes part of an episode.

7. **Where recordings live and who may read them.** Recommendation: one root
   outside the repository per machine (for example
   `/var/lib/buddy-policy-record`), mode 0700. Human rows contain another
   person's play only as game state, never chat.

8. **Record on every live companion by default once proven?**
   Recommendation: **yes, after one supervised run** confirms the tick loop is
   unaffected. Until then it stays off by default.

9. **Client addon for real key presses and cooldowns.** Recommendation:
   **later.** It is the only way to see rejected presses, but the dataset is
   useful without it and the mask already says what is estimated.

10. **Encounter- and zone-specific Go** (`thermaplugg_policy.go`,
    `fargodeep.go`). They bypass this interface: their decisions are not
    actions and are not recorded. Recommendation: **freeze them, and move each
    to Lua when next touched.** The recorder cannot see what they decide.

11. **A new thin harness instead of extending the current one?**
    **Declined for now (Joel, 12 December 2026).** No new harness is built or
    assumed anywhere in this document. It stays open to a later design with a
    stated path; section 13 proposes one.

## 13. Path: finishing the current stack while networks develop

A proposal for Joel, written after decision 11 was declined. Nothing here is
decided.

### 13.1 "Sufficiently finished" for the current stack

The current stack is finished enough when it is a trustworthy source of rows.
The smallest list of harness work for that, in order:

1. **One supervised live run with recording on**, to confirm the tick loop is
   unaffected and to measure real bytes per row. Nothing else needs a restart
   of live companions.
2. **A capture that contains a real game client's play**, to confirm human
   reconstruction on selection changes and latency. The existing captures hold
   companions only.
3. **The body's own cast bar and remaining cooldowns** in the observation
   (`self.casting`, `gcd_remaining_ms`, `spells[].cooldown_remaining_ms`). A
   network cannot learn timing from a single `ready` flag.
4. **Gameplay requests from hosts go in as policy input**, not as direct
   action calls (section 9.1), until the validator shows the marked share of
   rows is small.
5. **The replay runner** (section 7): re-run a recorded policy over its
   recorded events and compare outputs. It proves recordings are complete, and
   it is the offline bench a network is scored on.
6. **Result signals for companions** (section 11), needed before any
   battleground work.

Not needed for this: a 10 Hz tick, the client addon, item slots, line of
sight per unit, free chat, or moving the encounter-specific Go.

### 13.2 Network development on the current stack meanwhile

- **Data.** Every recorded companion and every reconstructed human produces
  rows in one format. Training, feature choice and architecture live outside
  this repository and change without touching Go; a new input goes under
  `ext` first.
- **Shadow** (built, section 9.2). An out-of-process policy attaches at the
  existing hook and is sent each tick's observation. Lua still acts; the
  network's action is kept as a `shadow` record and agreement is measured with
  no effect on play.
- **Control with Lua fallback** (built behind `--policy-act-mode control`,
  section 9.2). The network's action is lowered through the tables of section
  5 to today's capabilities. If it does not answer in time, abstains, or
  cannot be carried out, the Lua decision for the same tick is used, and
  `source` says which one acted. Handing over one part at a time (target
  choice, then buttons, then movement intents, then keys once the key actuator
  exists, decision 1) is the policy's choice: it abstains on ticks it does not
  want.
- **Owner authority is unchanged.** Stop, logout and pause apply to a network
  as they do to Lua.

### 13.3 When to revisit a thin harness, and what it would cost

Revisit when a network that already controls a body through the hook is
measurably limited by the harness and not by its training. Evidence that would
count:

- key-level movement at the needed rate cannot be had through the current
  movement ownership and lease code without disabling parts of it;
- the cost per body (processes, memory, start-up) blocks the number of bodies
  a battleground or self-play needs;
- intents hide behaviour the network must learn, and the gap between human
  rows (keys only) and companion rows (intents) shows up as a measured loss.

A staged migration, each stage stopping if it does not pay:

| Stage | What | Cost and risk |
|---|---|---|
| 0 | The schema of sections 4 to 8 is the boundary; `producer` in the header names what made a row. | done |
| 1 | Observation half alone: the reconstruction path of section 10 run live beside one companion, read-only, and compared row by row with the current observation. | small; no effect on play |
| 2 | Actuator half for one body outside instances: keys, button, target to packets, reusing login, movement encoding and cast encoding. | medium; own-movement correctness (heartbeats, falling, water, transports) is where the current stack has spent most of its effort, and a mistake is visible to the server |
| 3 | New bodies for one mode (for example a battleground) run on it; dungeon companions stay where they are. | two harnesses to release and keep in step for as long as both run |
| 4 | Retire parts of the current stack only where a measured replacement covers them. | navigation is not available to a keys-only policy unless the map library is offered as an observation or a macro |

The alternative that needs no new harness is to add the key actuator and a
faster movement tick to the current stack (decisions 1 and 2) and see whether
the evidence above still appears.

## 14. Versioning

- `format` names the file layout (`policy-rows-v1`).
- `schema_version` names the observation and action meaning (1).
- `game` names the ID namespace (`wow-wotlk-12340`).
- A reader must refuse a `format` it does not know, and must accept a higher
  minor addition (unknown fields) within a known `schema_version`.
