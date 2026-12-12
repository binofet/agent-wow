# Continuous Warsong Gulch: plan, gap analysis and capacity

Status: plan for review, 12 December 2026. Source read at `origin/main` `bbe5e584` (PR 646 merged).
Protocol facts come from AzerothCore master `94b84f9a`; the live realm's build may differ, so
each one is re-checked against the realm when its capability is implemented.

## 1. Summary

- **Goal.** Lua-only agents of every class on both factions play Warsong Gulch (WSG) continuously,
  Joel plays in the same matches, every body records training data, and each Lua policy change is
  scored by match results.
- **Roster.** 30 agent characters, 15 per faction, on 30 new accounts. With the stock server
  settings that gives one 10 v 10 and one 5 v 5 running at the same time. When Joel queues, one
  agent on his side waits in the queue.
- **No server setting has to change** for a 5 v 5 or a 10 v 10: the stock WSG template starts a
  match at 5 players per team. Smaller test matches (3 v 3, 1 v 1) do need settings only Joel can
  change (section 7).
- **No LLM host is needed.** `agent-wow char play` runs an attached Lua policy by itself.
- **First bottleneck is CPU in the client process**: about 1.75 cores per agent today. 30 agents
  need about 52 of 64 cores. Section 4 has the numbers and the two cheap reductions.
- **Video.** 30 simultaneous streams fit the RTX 4090's memory and encoder load, but the GeForce
  driver caps concurrent encoder sessions below 30. Packet captures are about 5 MB per body per
  hour, so every body records packets and video is rendered from the views that matter.
- **First playable milestone (M1).** A 5 v 5 of Lua-only level 19 agents that queue, enter, fight
  and capture a flag, with a per-player result row written for each match.

## 2. Gap analysis: Go (capabilities and observations)

Go stays the actuator. Every item below is a generic capability or observation; none decides
when to use it, and none may refuse a press.

### 2.1 Battleground lifecycle: absent

Only opcode constants exist (`pkg/opcode/world_gen.go:734-761`). No module subscribes to, decodes
or sends any of them. Proposed as a new module, `buddy-battleground`, so the existing modules'
RPCs are untouched.

| Capability or observation | Packet | Notes from the AzerothCore source |
|---|---|---|
| `queue_join {bgTypeId, instanceId, asGroup}` | `CMSG_BATTLEMASTER_JOIN`: `u64 guid, u32 bgTypeId, u32 instanceId, u8 joinAsGroup` | The guid is not validated, so the player's own guid queues from anywhere. No battlemaster walk is needed. |
| `status` observation, one row per queue slot | `SMSG_BATTLEFIELD_STATUS` | Statuses: none, in queue (average wait, time queued), invited (map, ms until the invite expires; 60 s), in progress (ms since start, team). Match end arrives as "in progress" with 120000 ms to auto-leave. |
| Join refusal observation | `SMSG_GROUP_JOINED_BATTLEGROUND` (`i32 result`) | Deserter, too many queues, already queued, level outside the template. |
| `port {accept or leave}` | `CMSG_BATTLEFIELD_PORT`: `u8 arenaType, u8, u32 bgTypeId, u16 0x1F90, u8 action` | Refused by the server while in combat. Accept leads to the existing far-teleport path (`SMSG_NEW_WORLD`, `MSG_MOVE_WORLDPORT_ACK`). |
| `leave` | `CMSG_LEAVE_BATTLEFIELD` | Leaving a running match casts Deserter; leaving after the end does not. |
| `scoreboard` observation and request | `MSG_PVP_LOG_DATA` | Per player: killing blows, honorable kills, deaths, bonus honor, damage, healing, flag captures, flag returns; plus the winner. Sent on request and at the end. This is the server's own result and the primary metric source. |
| `world_states` observation (generic id to value store) | `SMSG_INIT_WORLD_STATES`, `SMSG_UPDATE_WORLD_STATE` | Today these are only written to the capture file. WSG ids: 1581/1582 captures, 2338/2339 flag state (1 base, 2 carried, 3 ground), 4247/4248 timer. |
| `spirit_healer_queue {guideGuid}` and time observation | `CMSG_AREA_SPIRIT_HEALER_QUEUE`, `CMSG_AREA_SPIRIT_HEALER_QUERY`, `SMSG_AREA_SPIRIT_HEALER_TIME` | A ghost is **not** queued automatically. It must send the queue packet within 22 yd of its team's spirit guide (13116 Alliance, 13117 Horde). Waves run every 30 s. |
| Honor credit observation | `SMSG_PVP_CREDIT` | Optional; the scoreboard already counts kills. |

### 2.2 Hostile players: mostly absent

This is the largest blocker. A class policy only runs when its focus comes from the creature
queue, and the observation it reads contains no enemy players.

| Gap | Evidence | Needed |
|---|---|---|
| Enemy players are not in the encounter observation | `targets` keeps only creature GUIDs (`modules/buddy-actions/encounter_observation.go:322`); `players` holds self, party and same-team players (`:236-253`) | Enemy players as rows with the same fields as creature targets plus class, power, auras and cast |
| Faction and target are dropped for nearby players | allowlist in `modules/buddy-world/players.go:71-90` | Keep `faction_template`, `target_guid`, PvP flag and battleground team |
| A player's cast in progress is not modelled | `creature_casts.go:29` is creature only | Cast start, channel and interrupt for player units (needed to decide an interrupt) |
| Melee on a player is refused | `exact_melee.go:27`, "melee start requires an exact creature GUID" | Remove the refusal. This is a Go veto of a Lua press, which `AGENTS.md` forbids. |
| "Am I attacked" and interrupt availability count creatures only | `assist.go:139`, `interrupt.go:13` | Generalise to units |
| Hostility for players is a race-to-team check | `targeted_resurrection.go:83` | Enough for WSG (teams are racial factions; core has no cross-faction option). Keep it as an observation, not a filter. |

Already present and reusable: `CastSpell`, `CastOffense` and `InterruptCast` do not check the
target type; `SelectTarget` and `ApproachTarget` accept players; auras on every player GUID are
observed (so flag carriers, auras 23333 and 23335, and stealth are visible); own stun, silence,
fear and lost client control are observed.

### 2.3 Objectives, items and movement

| Gap | Evidence | Needed |
|---|---|---|
| No generic game-object use | `UseSummoningObject` accepts types 18 and 23 only | `use_game_object {guid}` sending `CMSG_GAMEOBJ_USE`. Flag pickup, return and re-pickup are all this one packet (flag stands 179830/179831, dropped flags 179785/179786). |
| Capture | `CMSG_AREATRIGGER` is already sent by `area_trigger.go:196` for instance entry | Reuse for triggers 3646 (Alliance flag room) and 3647 (Horde). The server re-checks position. |
| Game objects | 128-entry cache, read by entry (`buddy-world/gameobjects.go:72`) | Present. Flag stands and dropped flags can be observed today. |
| Trinket and item use | PvP trinket only through the fear-break path (`fear_break.go:18,57`) | Generic `use_item` press for equipped trinkets and bag items |
| Rooted state | root packets decoded (`knockback.go:25`), no field | A `rooted` observation, and snare from auras |
| Movement for kiting | `MoveBody` has bearing step, jump and backpedal | Strafe and face-target while moving. Route planning on map 489 works: tiles exist in the navigation data set (13 files for map 489), and the map is in the allowlist. |
| Pets | no pet RPC | Pet attack, follow, passive and ability presses (hunter, warlock, death knight) |
| Raid group | group list decodes 40 members (`buddy-party/protocol.go:133`) | Expose the battleground raid roster to the policy |
| Talents | read and learn exist (`talent_actions.go:57,195`) | Put spec and glyphs into the policy observation; nothing feeds them today |

### 2.4 Recording and metrics

| Gap | Evidence | Needed |
|---|---|---|
| Live capture omits battleground opcodes | allowlist `internal/observercapture/live.go:62-84` | Add status, scoreboard, world state and honor credit so a capture alone can label a match |
| Killing blows only from party kill log | `combat_decode.go:72` | Scoreboard gives the per-player totals; combat journal gives per-spell detail |
| Recount refuses raid groups | `dev/actor_recount.py:32-33` | Not used for PVP; the match ledger (section 8) replaces it |

## 3. Gap analysis: Lua (PVP decisions)

`behaviors/classes/*.lua` is 551 lines. Only the warrior has a real rotation with three specs.
Rogue, mage, warlock and priest have partial dungeon logic. Death knight, druid, hunter, paladin
and shaman are metadata stubs that fall back to a generic damage scorer. Nothing reads talents
except the warrior, which infers its spec from learned spells.

Reusable as they are: `encounter-spells.lua` (rank and damage scoring from reflected spell rows),
`healing.lua` (patients are players already), `spell-invocation.lua`, `task-stack.lua`,
`support.lua` (cleanse ordering), `consumables.lua`.
Dungeon-specific and not reused: `encounter-tactics.lua` (kill-order queue, raid marks),
`encounter-patrol.lua`, `encounter-priors.lua`, `encounter-buttons.lua`, most of `encounter-tasks.lua`.

Missing decisions, each owned by one Lua policy used in planning and execution:

1. **Match lifecycle task.** Queue, accept the invite, wait at the gate through preparation, play,
   read the result, leave, queue again. A task frame with an id, visit binding and cancellation,
   built on `task-stack.lua`. An explicit stop from Joel ends it.
2. **Target choice among players.** One shared, scored target list per team: flag carrier first,
   then healers, then low health, weighted by distance, line of sight and who is already on the
   target. It replaces the creature kill-order queue for this mode and is shared the same way.
3. **Objective roles.** Flag runner, escort, flag-room defender, midfield, returner. Assigned in
   Lua from class, spec and the flag world states, and reassigned when the states change (our flag
   taken, both flags held, carrier dead).
4. **Flag mechanics.** Pick up at the enemy stand, carry home along a chosen route, capture when
   our flag is at base, return a dropped friendly flag, re-pick a dropped enemy flag within its
   10 s window, hold instead of capturing while our flag is out.
5. **Spatial plan.** The existing shared-plan concepts applied to WSG: both flag rooms, the three
   exits per base (ramp, tunnel, graveyard side), midfield, buff huts, graveyards as danger areas.
   Coordinates are observed or taken from the server's object rows, not invented.
6. **Crowd control.** Choice of target (healer, or anyone on our carrier), diminishing-returns
   bookkeeping, avoiding breaks by team-mates' damage, and snares on the enemy carrier.
7. **Interrupts and dispels.** Interrupt heals and crowd-control casts; offensive and defensive
   dispels; all need the player-cast observation from 2.2.
8. **Healing under focus.** Triage with the healer itself as a patient, instant casts while
   moving, line-of-sight breaks, defensive cooldowns when targeted.
9. **Kiting and positioning.** Ranged classes keep distance with snares and strafing; melee
   classes keep uptime with gap closers; healers stay behind their group.
10. **Loss-of-control response.** PvP trinket and class breaks (for example Will of the Forsaken,
    Every Man for Himself, Berserker Rage), with a Lua rule for which control is worth it.
11. **Death.** Release, queue with the spirit guide, rebuff, rejoin by role. Accepting a
    team-mate's resurrection when it is faster than the 30 s wave.
12. **Class and spec modules.** One Lua module per class with a table per talent tree. Spells are
    chosen by family and role from the reflected spell rows the body actually knows, never by a
    fixed rank, so the same module works at level 19, 59 and 80. Talent builds are data files
    applied through the existing `LearnTalent` capability.
13. **Resource upkeep between fights.** Drink and eat after a fight or at the graveyard, buff on
    respawn, mage water for the team (existing memory rule: casters must never be left without water).

## 4. Capacity

Measured on 12 December between 13:26 and 13:32 MST from the live Dire Maul run (five companions in
combat, one idle GM client, two recorded views), with `pidstat` over 30 s, `docker stats`,
`nvidia-smi` and file growth. Nothing was started, stopped or reconfigured.

### 4.1 One companion today

| Part | CPU (cores) | Memory | Notes |
|---|---|---|---|
| `agent-wow` client (includes the Lua policy) | 1.27 to 1.42 | 200 to 260 MB | 65 threads |
| 14 module containers | 0.27 | about 450 MB | `buddy-actions` 0.09, `buddy-world` 0.085, `buddy-inventory` 0.04; the other 11 total under 0.05 |
| 14 container shims | about 0 | about 110 MB | |
| Share of `dockerd` and `containerd` (0.44 cores for 84 containers) | 0.07 | small | |
| **Total** | **about 1.75** | **about 0.85 GB** | |

- The idle GM client (older build, no encounter policy) uses 0.39 cores in the client and 0.08 in
  containers. Most of an active agent's cost is therefore the policy loop, not the connection.
- Network to the realm: 3.9 kB/s down and 3.0 kB/s up for all six clients; round trip about 56 ms.
- No LLM host was running. The only model-host style cost is `dev/party-mana` (0.19 cores), a
  Python worker that starts a new `luapolicy` process per evaluation. PVP agents will not use it.

### 4.2 One recorded video stream today

Each stream is a real game client under Proton, fed by `observer-replay`, rendered offscreen at
1920x1080 and 30 fps, and encoded on the RTX 4090.

| Resource | Per stream |
|---|---|
| CPU | 0.21 to 0.23 cores (game client) plus about 0.04 (replay, audio, launcher) |
| Memory | 0.95 GB |
| GPU memory | 578 MiB on the 4090 |
| GPU load | 1 to 2 % render, about 2 % encoder; one encoder session |
| Video | H.264 at a constant 2 Mbps: 0.88 GB per hour (measured 244 kB/s) |
| Audio | uncompressed PCM: 0.69 GB per hour |
| Client data | a full 17 GB copy of the game data per stream (link count 1, not shared) |
| Packet capture | 4.0 MB in 46 minutes: about 5 MB per hour |

### 4.3 Projection

Linear from the numbers above; battleground observations hold up to 20 players, so the per-agent
cost has to be re-measured at M1.

| Agents | CPU, agents only | Memory | Containers (14 each) | Plus one video stream each |
|---|---|---|---|---|
| 20 | 35 cores | 17 GB | 280 | +5 cores, +19 GB, 11.6 GB GPU memory, 340 GB of client copies |
| 30 | 52 cores | 26 GB | 420 | +7.5 cores, +28 GB, 17.3 GB GPU memory, 510 GB of client copies, 47 GB of output per hour |
| 40 | 70 cores | 34 GB | 560 | +10 cores, +38 GB, 23.1 GB GPU memory (over the 24.5 GB card with the desktop) |

The machine has 64 cores. It was 19 % busy during the measurement (the Dire Maul run about 10
cores, the rest desktop and other jobs that burst to several cores).

- **First bottleneck: CPU in `agent-wow`.** 30 agents fit only with the Dire Maul run stopped and
  little else running; 40 do not fit. Memory (500 GB) and network are not constraints.
- **Second: the encoder session cap.** 30 streams need 17 GB of the 4090's 24.5 GB and a small
  share of its encoder, but GeForce drivers limit concurrent encoder sessions (8 on recent
  drivers as far as I know; not verified on driver 595.112). The offscreen recorder also requires
  the device name "NVIDIA GeForce RTX 4090" (`dev/spectator/gpu_capture.py:21-38`). The RTX PRO
  5000 has no session cap and would take the remaining streams after a small recorder change.
- **Third: disk for client copies.** 510 GB for 30 streams until the copy is replaced by a shared
  read-only data directory.
- **Unknown: the realm server.** It is a remote VPS that had one outage during the Dire Maul run.
  Its capacity for 30 players in two battlegrounds cannot be measured from this machine.

Answers to the two direct questions:

- *Can 29 agents plus Joel run?* Yes on CPU and memory if the Dire Maul run is not live at the
  same time, at about 80 % of the machine. With the two reductions below it should be comfortable.
- *Can that many video streams be recorded on the 4090?* Memory and encoder load allow it; the
  driver's session cap probably does not. Recommended instead: packet capture on all 30 bodies
  (150 MB per hour in total), live video for up to about 8 chosen views, and any other view
  rendered afterwards from its capture with the same replay tool.

### 4.4 Two cheap reductions (scale work, measured before and after)

1. **Slim module set for PVP profiles.** Eleven of the fourteen containers do nothing in combat.
   A profile whose module directory holds only world, actions, inventory, party and chat drops to
   5 containers per agent (150 for 30) and removes about 300 MB each.
2. **Profile the client.** 1.3 cores for a 250 ms decision loop is high. `perf` is not usable on
   this machine (`perf_event_paranoid` is 4), so this needs an opt-in Go profile endpoint or an
   offline profile of the policy session. The idle client's 0.39 cores suggests a floor near
   0.5 cores per agent, which would put 40 agents at about 25 cores.

## 5. Characters

### 5.1 Bracket order

| Order | Bracket | Agent level | Why |
|---|---|---|---|
| 1 | 10 to 19 | 19 | Small spellbooks: a first competent policy per class is quick to write and to score. Nine classes (no death knight). |
| 2 | 50 to 59 | 59 | Death knights exist, talents reach deep into a tree, and the Dire Maul characters (55 to 60) are in or next to this bracket. |
| 3 | 80 | 80 | Full kits, resilience gear, no experience drift. |

The same class modules run in all three; only talent and gear data change. That is the test of
"competent at any level".

Open risk for brackets 1 and 2: battlegrounds award experience in 3.3.5, so agents drift out of
the bracket. The stock remedy is the experience-off NPC in each capital (10 gold, a gossip
choice). To verify on this realm before levelling 30 characters.

### 5.2 Matrix (15 per faction)

| Class | Count | Specs, Horde | Specs, Alliance |
|---|---|---|---|
| Warrior | 2 | arms, protection (flag runner) | fury, arms |
| Paladin | 2 | holy, retribution | holy, protection (flag runner) |
| Hunter | 1 | marksmanship | beast mastery |
| Rogue | 1 | subtlety | assassination |
| Priest | 2 | discipline, shadow | holy, shadow |
| Shaman | 2 | restoration, elemental | restoration, enhancement |
| Mage | 2 | frost, fire | frost, arcane |
| Warlock | 1 | affliction | destruction |
| Druid | 2 | restoration, feral (flag runner) | balance, feral (flag runner) |

- Every talent tree in the game except the death knight's appears at least once across the two
  sides; each side has three healers.
- From bracket 2, one death knight per side replaces the second warrior, with the tree rotated
  per match series.
- Specs are rotated between series (`.reset talents`, then the Lua build file) so each class is
  measured in each tree on both factions.
- Races are picked per class from what each faction allows, spread so every race appears.
- Names: `Wsga01` to `Wsga15` and `Wsgh01` to `Wsgh15` are placeholders; Joel may prefer real names.

### 5.3 Creation and preparation

| Step | How | Access |
|---|---|---|
| 30 accounts | `account create <name> <password>`. The first six accounts were made through Joel's one-time server-console exception (`provision_accounts.py`). Try the in-game GM client first; if the realm refuses, it needs the console again. | Joel's yes; console is his |
| 30 characters | `agent-wow char create` per account, with readback, as in `docs/wrath-character-creation.md` | ordinary client |
| Level | `.character level <name> 19` from the GM client | GM command |
| Spells | Class trainer through the existing training capability, paid from sent money; `.learn all my class` works on the GM's own character only | client plus GM money |
| Money | `.send money <name> ...` | GM command |
| Gear | `.additem <name> <item> [count]` per slot from a reviewed per-class list for the bracket | GM command |
| Talents | Lua build file through the existing `LearnTalent` capability | client |
| Experience off | Experience-off NPC gossip | client, to verify |
| Hearth and position | `.tele name <name> <city>` | GM command |

Each step keeps its own ledger with readback, as the Dire Maul provisioning did. Nothing is
replayed after an uncertain result.

## 6. Keeping matches running

- Each agent's lifecycle task (section 3, item 1) queues with its own guid, accepts, plays, leaves
  after the result and queues again. No battlemaster, no travel.
- A small fleet launcher starts N profiles from one roster file (account profile, port, module
  set, policy file, capture on). It replaces the hard-coded 8610 to 8615 lists in the Dire Maul
  scripts. It only starts, watches and restarts processes; it makes no gameplay decision.
- With 30 agents queued, the server fills a 10 v 10 and starts a 5 v 5. Joel queues like any
  player and takes a slot on his faction.
- A match lasts at most 25 minutes after a 2 minute preparation, then up to 2 minutes to leave
  (agents leave at once). Expect roughly two to four matches per hour per battleground.
- A crashed client leaves its match; the watchdog restarts it and it queues again. The Deserter
  debuff (15 minutes) applies when a body leaves a running match, so a crash costs that agent one
  match.

## 7. Server settings (Joel's decisions; nothing here is changed by an agent)

None is required for M1 or for the full 30.

| Setting | Stock | Effect of changing |
|---|---|---|
| `Battleground.PrepTime` | 120 s | Shorter preparation means more matches per hour |
| `.debug bg` (GM command, global) | off | Queue starts at 1 player per team, for 1 v 1 to 4 v 4 tests |
| `Battleground.PrematureFinishTimer` | 300000 ms | A match under 5 per team ends after 5 minutes unless this is 0 |
| `Battleground.Override.LowLevels.MinPlayers` | 0 | Lower minimum for brackets below 80 |
| WSG template minimum (`.bg template set minplayers`) | 5 | Same, for every bracket |
| `Battleground.CastDeserter` | 1 | Off would remove the crash penalty |
| `Warden.Enabled` | 1 | Clients have run for nine hours, so no change is expected |
| Connections per address | no limit in core | Nothing to change; one session per account |

## 8. Measuring effectiveness

One row per player per match in a match ledger (newline-delimited JSON), written by the fleet
tooling from observations only:

- **Identity:** match id, bracket, map, faction, character, class, spec, level, gear list id,
  policy revision (the sha256 the client already computes), client release.
- **Server result** (`MSG_PVP_LOG_DATA`): win or loss, killing blows, honorable kills, deaths,
  damage, healing, flag captures, flag returns.
- **Timeline** (world states and auras): flag pickups, drops, returns and captures with times and
  carrier; time each flag spent carried.
- **From the body's combat journal:** damage and healing per spell, damage taken, interrupts
  landed, crowd control applied and time spent controlled, trinket uses, time dead, time out of
  combat, casts refused by the server with the reason.

Per class and spec the report shows damage and healing per minute alive, kill and death rates,
objective events and win rate, each as a difference from the same match's team average so that
match length and team strength cancel out. Joel's own judgement from playing is recorded as a
note on the match id.

## 9. Policy experiments

- **Mirror test.** The same class and spec exists on both factions. Side A runs the candidate
  revision, side B the baseline, then they swap sides for the next series to cancel map and
  faction asymmetry. Only one class changes per series.
- **Where.** The 5 v 5 is the experiment match; the 10 v 10 runs the accepted policies and is the
  one Joel plays in.
- **Reload, not restart.** A candidate is applied with the existing compare-and-swap reload
  between matches and verified by revision in the same session.
- **Offline gate before any live series.** Recorded policy inputs from real matches are replayed
  through `luapolicy --mode evaluate`: the candidate must load, stay inside the 50 ms budget, and
  its action differences against the baseline are listed. A scripted fixture per class (a healer
  under focus, an enemy carrier in range, a controlled self) checks the intended press.
- **Decision rule.** A candidate is accepted when its class row improves over a fixed number of
  matches per side (start with 10) without lowering the team's win rate; otherwise it is reverted.
  The ledger keeps every series, so the history of each class is a table.

## 10. Feeding the training-data recorder

The recorder and the policy interface are being specified by the session "Policy interface spec
and training-data recorder". This plan assumes its format and only supplies what PVP adds:

- Every body runs with live packet capture on; battleground opcodes are added to the capture
  allowlist (section 2.4).
- Every decision's policy input and chosen action are recorded with the observation sequence, so
  a state and action pair exists per decision at 4 Hz per body: about 430,000 pairs per hour for
  30 bodies.
- The match ledger gives the labels: outcome, per-player result, class, spec, level and policy
  revision. Joel's own play is recorded the same way and marked as human.
- Video is optional per body and can be rendered later from the capture.

The exact file layout and the action encoding follow that session's specification once it lands.

## 11. Order of work

Each step is a reviewable pull request with tests; Go and reflected-API changes ship the binary,
`module.yaml` and `module.pb` together.

| Step | Content | Done when |
|---|---|---|
| 0 | This plan | Reviewed |
| 1 | `buddy-battleground` module: queue, status, port, leave, scoreboard, world states, spirit guide | Packet fixtures decode; one existing character queues and reads its status on the realm |
| 2 | Hostile players in observations; melee on players; `use_game_object`; item use; player casts; rooted | Tests; an agent attacks and is attacked by a player and both are observed |
| 3 | Fleet launcher, slim module set, match ledger | 10 clients start from a roster file; per-agent cost re-measured |
| 4 | Lua: lifecycle task, target list, objective roles, flag mechanics, spirit guide; class modules for the nine classes at level 19 | Offline fixtures pass |
| **M1** | **5 v 5 at level 19, Lua only** | **Agents queue, enter, fight, capture a flag; ledger rows written; Joel plays one match** |
| 5 | Scale to 30: 10 v 10 plus 5 v 5, capture on all bodies, client profiling | Measured limits replace the projection in section 4 |
| 6 | Video: session cap measured, shared client data, PRO 5000 as second encoder | Stated number of simultaneous streams |
| 7 | Mirror-test loop per class and spec | Ledger report per series |
| 8 | Brackets 2 and 3, death knights, pets | Same modules, new data |

## 12. Decisions and approvals needed from Joel

1. **Create 30 accounts and 30 characters** (15 Horde, 15 Alliance, matrix in 5.2), by the GM
   client if the realm allows `account create` there, otherwise through the server console as for
   the first six.
2. **GM preparation of those 30 characters:** level to 19, send money for training, add bracket
   gear from a list shown first, teleport to a capital.
3. **Bracket order** 19, then 59, then 80, or a different first bracket.
4. **Which character Joel will play** (faction and level), so a slot is kept on that side.
5. **Extra clients while the Dire Maul run is live:** 10 for M1 (about 17 cores, 9 GB); the full
   30 only when that run is stopped.
6. **Server settings:** none required. Optional: shorter preparation time, and the small-match
   settings in section 7 if 1 v 1 to 4 v 4 tests are wanted.
7. **Video:** packet capture for all bodies with live video for about 8 views, or the work to get
   30 live streams (shared client data, second GPU).
