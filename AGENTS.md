# Instructions for AI coding agents

- Do not edit README.md or any docs unless explicitly instructed.

- The environment may have a running Azerothcore server (authserver and worldserver) that can be used for end to end testing.
    - You are only allowed to interact with it via the public APIs (just like any client server model).
    - Do not change any of its internals (e.g. server configurations, database schemas or records, source code, etc).
    - You may refer to the source at https://github.com/azerothcore/azerothcore-wotlk to guide implementation of this client.

## Companion development moved to WarcraftBuddy

Joel redirected all managed companion development on 20 December 2026.
Follow [GOO-286](https://paperclip.joelmax.com/GOO/issues/GOO-286) and
[the current team guidance](https://paperclip.joelmax.com/GOO/issues/GOO-286#document-team-guidance).
This direction takes precedence over older development instructions below.

- Stop new agent-wow engine work, including World, Instance and PvP. Keep
  source, research, usable checkpoints, existing PRs, jobs and running services
  with their current owners. Keep the media infrastructure available.
- Develop in separate clones of published
  [WarcraftBuddy](https://github.com/binofet/WarcraftBuddy) main. Do not change
  Claude’s checkout, clients, matches, processes or independent workflow.
- Advance World and Instance Lua alongside neural training on the same native
  observations, actions and later outcomes. Lua stays in control until a model
  demonstrably replaces the behavior. Preserve distinct presses and unknown
  results. Never replay uncertain actions or stopped missions.
- Design virtual guilds, rivalries and stories driven by witnessed play.
  Wagering and market integration are outside scope.
- Keep Grommash paused and agent-wow PvP stopped. Continue
  [the WarcraftBuddy spectator handoff](https://paperclip.joelmax.com/GOO/issues/GOO-283)
  and eligible PvE feeds. Coda alone publishes Party Line. Preserve game-only
  capture, source withdrawals and audio isolation. No new gameplay, account
  changes, runtime handoff or deployment follows from this transition.
- Use the live Paperclip hierarchy. Leads must pass the change to active
  sessions and future owners. Retain each writer’s sole owner, existing
  decisions, holds and unresolved results in
  [LIFE-44](https://joelmax.atlassian.net/browse/LIFE-44).

## Managed builds and development tests

These instructions apply to all current and future managed agents working on
`agent-wow`. Leads must pass them on to active sessions and new owners.

- Use the existing GitHub-hosted Ubuntu CI for pushed changes. Keep independent
  review, required checks and automatic integration in place.
- Coordinate additional Linux development work through Khadgar with the
  authorized Quasar or Spacegoo owner at the exact revision. Use Pulsar for
  compatible jobs. Isolate each job's worktree, build outputs and caches.
  This applies to compilation, packaging, rebuilds, benchmarks, review
  suites and one-off checks.
- Never compile or run development tests on Laniakea, even as a fallback. If a
  route is unavailable, report the exact failure. Hand off unfinished work with
  its revision, job status and any uncertain effects before retrying.
- Keep source editing, live gameplay, streaming, GPU runtime and deployment of
  approved artifacts running on their assigned hosts. Do not interrupt live
  services or unrelated jobs to move development work.
- Leave all independently managed projects and their builds on Laniakea untouched.

## Wrath character creation

Use the ordinary client character-selection command for new characters, with
the intended account's isolated profile and readback/UNKNOWN reconciliation.
The complete procedure is in [docs/wrath-character-creation.md](docs/wrath-character-creation.md).
It does not require a GM command or server-internal access.

## Lua button presses are commands — direct Joel instruction, 6 December 2026

- Lua owns the decision to press a gameplay button. Go is the actuator: encode and transmit each distinct Lua button press, then report the actual transport and server outcome.
- Go MUST NOT refuse, drop, postpone, coalesce or veto a Lua spell press because of cooldown, global cooldown, insufficient mana, range, line of sight, movement, missing position observations, an ongoing cast/channel, or an earlier pending/UNKNOWN cast. These are observations for Lua and conditions the game server resolves, not Go permission checks.
- Repeated presses of the same spell are allowed, including button mashing during cooldown. A new intentional press is a new operation. Preserve its own identity and outcome separately from earlier presses; never overwrite an earlier UNKNOWN or guess which press a server result belongs to.
- Serializing transport bytes does not authorize suppressing presses. Do not add `nativeCastPending`, `dispatch_resource_busy`, interaction, readiness or similar gameplay-admission vetoes in another layer under another name.
- Preserve original action custody without automatically replaying an uncertain write. That rule does not prohibit Lua from issuing a distinct new press.
- A failed attempt must return an explicit factual result and keep the controller running. Do not return silent null/no-op success, erase the goal, or leave autonomous agents indefinitely motionless or undefended. Lua owns alternatives, continued defense, recovery and intentional drink/wait behavior.
- An explicit human stop, logout or pause remains authoritative. This rule does not restart a cancelled run.

## Companions never stop — direct Joel instruction, 15 December 2026

- An autonomous companion must never enter a stop or idle state. A failed plan, refused route, unreachable target, timed-out pull or uncertain action is an observation that leads to the next action, never a terminal state.
- Escalate in order, all within the 60-second time-between-pulls budget:
  1. Try the next candidate target, point or route, remembering the refused ones.
  2. Take a random walkable step away from the failure, staying inside the cleared area or the plan's permissible positions and outside danger zones around untouched packs, then replan.
  3. Run self-diagnostics: check the authenticated body, spellbook, movement owner, pending actions and position progress, and repair every known edge case.
  4. If it still cannot be self-righted, log out and back in through the managed launcher, then resume the same goal.
- Time between pulls, for clear and encounter runs: when combat ends, a timer starts. If 60 seconds pass without attacking the next enemy, that is a failure to detect and correct automatically, whatever the mana, movement or other reason. A reliable check must exist for it.
- The only legitimate stops are an explicit human stop, logout or pause; death, which hands off to resurrection; and the instance or goal actually being complete.
- An owner-commanded wait or hold task, such as waiting for Joel's pull, is a human instruction. It is bounded by the owner's pull, cancellation or deadline, keeps healing and defense running, and is exempt from the escalation above.
- Review every change for new stop states: a give-up branch, an ended plan that never retires, or a wait without a bound or a next action is a bug.

## Go harness and Lua behavior

- Go provides the game harness: transport, observations, reflected capabilities, and encoding and execution of Lua button presses and reporting their outcomes. Go does not grant gameplay permission to press them. Keep gameplay decisions in Lua, including target ranking, pull plans, role choices, rotations, and tuning. Put a missing mechanic in Go as a reusable capability, then make the decision about when to use it in Lua.
- This separation includes Python hosts. Do not preserve old Python target queues, crowd-control refresh loops, resting toggles, reward ranking or supply selectors alongside their Lua replacements. Retain mechanical transport, observations, identity checks and uncertain-action custody; carry any genuinely missing behavior into the same Lua policy.
- Use one Lua policy for each gameplay decision across planning and execution. For targeting, maintain the queue before a pull and through combat. The party leader shares the queue, including changes from Joel or raid marks. Keep target selection and the decision to press an attack in Lua; the harness transmits the chosen press and reports what happened.
- Companions can read, edit, test, and reload their own Lua policies through the existing self-edit workflow. Give agents the reflected observations and actions they need to do that directly. Verify a new policy revision and its effect in the same running character session. Gameplay tuning should take effect without recompiling Go or reconnecting a character.
- Keep the current witnessed encounter ahead of future pulls in the shared queue. Actual attacks on the party and observed engagement admit an enemy to the encounter; nearby creatures and marks can inform future planning without admitting them to combat. Preserve controlled survivors until observed death or reset. AzerothCore formations can define explicit assist links, but spawn groups describe spawn/respawn lifecycle, and proximity alone does not prove a fixed pack. Do not invent formation membership that the client has not observed.
- Express spatial tactics in a shared Lua plan: a cleared anchor/area, uncleared frontier or chokepoint, pull lane, danger zones around untouched packs, and role-specific operating areas with temporary CC/scout exceptions. The target queue chooses an enemy; the spatial plan chooses permissible positions and accounts for risk. For a tank-first doorway pull, keep other roles in the cleared area until observed outcomes justify advancing it. These are script concepts, not an existing stock spatial planner: do not invent pack links, cleared rooms or safe areas, and keep the movement mechanics generic.

## Temporary gameplay tasks

- A request to use a learned spell authorizes the needed direct Lua implementation and same-session attempt. Inspect the exact learned row with `development.policyCommands.spell` and discover the installed cast contract with `session.describe`; automatic effect classification is not cast availability. Do not turn `channel_requires_handler`, an unfamiliar effect, or a missing stock rotation into a terminal refusal or workshop job. Read/test/CAS-apply the current source when a handler is missing, then send structured input through the existing policy path. The reusable `behaviors/spell-invocation.lua` handler takes arbitrary learned uint32 IDs and reflected target/trajectory objects: observed ground destinations for Flamestrike/Blizzard, implicit targets for caster-centered Arcane Explosion, and the same generic contract for future learned spells. Preserve exact body/visit, pending and unknown custody; queued input, transport, cast GO, channel state and actual effects are distinct evidence. An older client genuinely missing the generic route must be reported by its exact reflected contract, never inferred from the effect classifier.

- Interpret requests such as “Wait here for me to pull the next target to you” as an on-demand Lua task with a lifecycle, rather than adding a phrase parser or a persistent wait/follow boolean. Inspect the current attached source and reflected capabilities first. Use a task frame with an ID, body/session and visit binding, stage, observation-based completion, cancellation and cleanup; preserve it through Lua export/import while it remains active.
- Generating and running a small disposable Lua task fulfills the gameplay request itself; Joel does not need to separately request development or approve its code.
- Use the existing `behaviors/task-stack.lua` push/await/pop/call helpers for a task-runner mission. An attached encounter policy must explicitly compose the needed helper or implement the equivalent frame in its own Lua state; the stock encounter bundle does not automatically run arbitrary task kinds. Keep action reservations and uncertain receipts intact across edits and reloads.
- A wait-for-pull lifecycle is: capture the observed anchor and prior follow intent; suppress voluntary following and future-pull approach; keep normal healing, crowd control and defense available; await Joel's newly engaged target entering the chosen response range; pop the task and resume the same shared encounter queue. If necessary defense abandons the anchor, report that interruption. Cancellation, death, a replaced body/visit or a superseding owner instruction must leave no stale task. Restore only the task's own unchanged prior intent, never overwrite a newer instruction, and never clear the queue to implement waiting.
- Native following needs a finite task-owned movement override with native expiry and normal fallback if the Lua worker disappears. The existing `buddy-actions.follow {enabled:false}` is a mechanical toggle, not a crash-safe temporary hold; a lone `stop_movement` also cannot prevent following from restarting. The existing interaction lease blocks casts and is unsuitable for preserving healing and defense. The bundled `behaviors/encounter-tasks.lua` example uses finite movement ownership and `frame.clock`; inspect the running source and reflected contracts before assuming an older installed client includes them. Keep lifecycle, renewal decisions and tuning in Lua.
- Read `development.policyCommands.show`, implement and test a missing task handler in Lua, then CAS-apply the complete source with its expected revision. Send structured intent with `development.policyCommands.input` (`dev/policy-input`) only after its handler is present. This uses reflected `session.send_event` with the current `sessionId`, `characterGuid`, `kind: "command"` and object `value`. The bundled example accepts `{ "task": "wait_for_pull", "id": "pull-wait-1", "ownerGuid": "3", "responseYards": 10 }`; use a fresh ID per task, optional absolute `deadlineMonotonicMs`, and `{ "task": "cancel_task", "id": "pull-wait-1" }` to cancel. A replacement wait ID or an explicit `supersedes` ID cleans up the old task first. There is no default gameplay timeout. If older chat metadata omits the helper, inspect `session.describe` rather than assuming the native host method is absent.
- A queued event proves delivery only. Discover the current body with `session.describe`: if it advertises `session.policy_state`, inspect its committed checkpoint and `latestDecision` for Lua task/queue phase using the reflected identity binding. Older clients can prove a hold or release through `buddy-actions.status.movementOwner`, actual position and unchanged `following`; they must not invent an unavailable Lua phase field. Healing/defense still need their normal observed effects, and policy output alone does not establish a game effect. Verify completion/cancellation using the capabilities actually installed.

## Teamwork and independent review

- Arrange routine review within the Warcraft Buddy team. On assignment, resumption and before delegating, check Paperclip's live company org chart by agent ID. Use `reportsTo` to identify your direct reports and current manager. Check relevant skills, host, workload and prior results. If you need a reviewer, ask a qualified independent teammate or your current manager directly. Do not ask Joel to dispatch routine work.
- Reuse the existing review task for each PR, including corrections. For a new review, assign the reviewer's agent ID on a linked project task and verify the saved assignee. Include the PR, exact head and base, scope, focused checks and limits. The reviewer returns findings, test evidence and the verdict link on the review task. A mention alone does not assign it.
- The author and reviewer must be different agents. They may share a GitHub account. Review the full current diff against fork `main` and use the existing structured GitHub review in `dev/ci_review.py`. Recheck both revisions before submitting. After a change to either revision, obtain a current review. Let the existing checks and automatic merge run, then verify the result on `main`. No named person is a required gate.
- Preserve existing owners, denials and holds. A review assignment conveys no runtime, publishing or replay authority. Keep private material out of handoffs.

## Keep verified behavior in main and in live releases

- Record the connected model host and its helper dependencies too. Updating a native client or merging Lua does not replace an older `dev/converse` still running gameplay logic. Stage the host, helpers and required accepted Lua exports together; prove the real worker calls that policy before retiring the old path. Preserve private protocol compatibility without preserving duplicate gameplay decisions.
- Acknowledge Joel's addressed requests before long model/tool work. Retain bounded request and failure evidence, pending actions and unknown results. An absent final model reply does not prove that no action ran: reconcile the original task journal and actual game effects before retrying. Developer work must remain interruptible by the owner without an arbitrary implicit total deadline.
- Start each fix from the fork's current `main` or a branch explicitly integrating it. Put the complete fix and its focused check in a reviewable commit. Open or update a pull request to the fork's `main`, run its required checks, and verify the commit is reachable from `main` after integration. A successful local test, private branch, or live hotfix is not a merge.
- For a change to Go or the reflected API, release the client binary or image, `module.yaml`, `module.pb`, and required companion contracts as one version from the same tested source commit. For a Lua-only change, reload and verify the policy revision in the running client. For every exposed method, verify the manifest and descriptor agree with the binary. Preserve existing RPCs when rolling out an unrelated behavior fix. A binary-only swap can advertise a capability the live RPC registry cannot route.
- After a rollout, verify the affected live client can route the exact public RPC. For Resurrection, check `buddy-actions.resurrect_once` on Arlen and distinguish a normal precondition response from “method not found.” For healing, verify that a learned heal lands naturally when a teammate needs it. A restart or capability flag alone does not prove the behavior works.
- Record the source commit, artifact versions, live profile, and the checks that passed. If a live hotfix is necessary, use the same source integration path immediately so the next release preserves it. Keep unrelated in-progress work out of that release.

## Recovering a stuck companion inside an instance

- An online GM summon inside an instance can fail unless the GM is the target party leader. A sent command is not evidence that the character moved.
- Use the same model-callable `dev/gm-task` and editable Lua recovery policy for ordered recovery. Inspect configured companions’ public party/vitals observations even when the GM is outside their group. Choose a navigation-validated clear anchor; where the realm supports it, transport the **online** dead party within the same instance, verify every required arrival and the restored original roster/leader, then revive and restore full resources. Verify actual positions, health and resources: a command acknowledgment is never completion, and repeatedly reviving at an unsafe corpse pile is not recovery. Do not use offline `.summon` followed by offline `.revive`: corpse deletion and `AT_LOGIN_RESURRECT` processing after instance admission can send them outside.
- Only for a living stuck companion, use the managed launcher to log out normally, move the authenticated GM to the requested player, issue offline `.summon <companion>`, then restart the same profile. Wait for observed GM arrival and teleport completion before summoning; do not batch `.appear` with its dependent `.summon`.
- Scarlet Monastery's wings share map 189. Verify the wing, coordinates and actual distance to Joel; matching map IDs alone do not establish a regroup.
- At the Armory entry, online `.tele name <Name> SMArmory` reliably regrouped all four companions alive at full health within 18 yards of Joel. Verify the actual world positions, health and resumed following after recovery.
