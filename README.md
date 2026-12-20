# agent-wow: Warcraft Buddy

A programmable World of Warcraft 3.3.5a client for AI companions, party leaders, and gameplay experiments on AzerothCore. This is the **[binofet/agent-wow](https://github.com/binofet/agent-wow) fork** of [agent-wow](https://github.com/agent-wow/agent-wow).

The project has grown into a game harness, reloadable Lua gameplay policies, model-driven companions, and a stock-client spectator and recording toolkit. Our goal is a party that can plan, fight, travel, recover, and improve its own behavior with progressively less operator help. That is ongoing work: a successful encounter or a passing fixture does not establish unattended dungeon or world-travel reliability.

**Party Line on Laniakea** · From the checkout root, run `./connect` and paste the YouTube key at the hidden prompt. Ctrl+C stops it. Run `./connect` again to restart. [Operator guide and troubleshooting](docs/party-line.md)

## How it fits together

```mermaid
flowchart LR
    A[Agent / model host] -->|reflected tools and tasks| H[Go game harness]
    L[Reloadable Lua policies] -->|gameplay decisions| H
    H <-->|normal game protocol| R[AzerothCore 3.3.5a]
    H <-->|observations and capabilities| M[Containerized modules]
    H -->|opt-in session capture| V[Copied stock client / spectator]
    V --> O[Regular UI, addons, video and game audio]
```

- **Go provides mechanics:** authentication, world transport, observations, RPC reflection, action execution, validation, and action receipts.
- **Lua provides behavior:** target queues, rotations, healing, crowd control, resting, loot choices, task lifecycles, and tactical movement decisions. Migration is active; the repository still contains older host logic being replaced.
- **The model host provides interaction and development tools:** conversation, explicit tasks, and policy inspection, editing, testing, and reload. Local model providers include LM Studio and Ollama; other provider adapters are available in the host.
- **Modules expose game capabilities:** world, actions, party, chat, inventory, loot, quests, training, professions, supplies, mail, guild, and trade. Availability depends on the installed module set and version.
- **The spectator uses a separate copy of the stock 3.3.5a client.** It consumes an observed session stream and supplies local protocol responses. It is a viewer, rather than a second controller of the watched character.

## What is here today

The code includes role and encounter policies, shared target planning, healing and crowd control, consumables, equipment and loot handling, quest interactions, resurrection and recovery tasks, and travel capabilities. Navigation uses Detour polygon queries and corridors over locally supplied navigation assets, with collision and movement validation. A separate 3D workbench can inspect and edit local navigation copies.

Spectator tooling supports nearby actors and equipment, stock combat events, scoped party chat, importing a regular client's UI and addons, and configurable video and isolated game-audio capture. Stock Recount can consume the forwarded combat events; it must be installed in the imported addon set. Source metadata, startup ordering, camera behavior, and rendering fidelity still require testing against the actual encounter.

Following, transports, instance transitions, knockbacks, resource management, and recovery have all needed real-game fixes. They remain integration concerns, not promises that every route or encounter is solved. Some recovery tools require a GM-enabled account; ordinary play does not implicitly grant GM capabilities.

## Build this fork

Requirements:

- Linux and **Go 1.27.1 or newer**, as declared in [go.mod](go.mod).
- Docker with Compose and Buildx for containerized modules.
- A reachable AzerothCore server using the **Wrath 3.3.5a / build 12340** protocol, and an account on that realm.
- Python 3 for the development launchers and model host.

```sh
git clone https://github.com/binofet/agent-wow.git
cd agent-wow
./run build
./bin/agent-wow --help
```

Build from this checkout to get this fork's changes. The Go module path remains `github.com/agent-wow/agent-wow` for existing imports; installing that module's upstream `@latest` does not install this fork.

The following examples use [dev.config.yaml](dev.config.yaml), which keeps development configuration in `./config` and runtime data in `./data`. Run them from the repository root. Keep account credentials and runtime files local and out of Git.

```sh
./run doctor
./run dev auth init
./run dev auth login
./run dev realm list
./run dev realm set REALM_ID
./run dev char list
```

`auth init` prompts for account details. Select the actual realm ID from `realm list`. Configure `authserver.host` and `authserver.port` for your server; the development defaults are localhost and port 3724. `doctor` checks prerequisites and reachability, not companion gameplay readiness.

For character creation, use the ordinary selection-screen client flow in [Wrath character creation](docs/wrath-character-creation.md).

### Configure and enter the world

Outside the development wrapper, configuration defaults to `~/.config/agent-wow` and data to `~/.local/share/agent-wow`. The CLI accepts `--config`; configuration can also be overridden with `AGENT_WOW_` environment variables, with dots converted to underscores, such as `AGENT_WOW_WORLDRPC_PORT`.

The gameplay RPC listens on loopback by default at port 8086. Use a distinct RPC port and separate config/data directories for each concurrent account profile. An account cannot be played simultaneously by the regular client and this harness.

The module directory contains subdirectories with `module.yaml`, `compose.yaml`, and generated `module.pb` contracts. This checkout's implementations live in [modules](modules). Select the intended module directory explicitly when using them:

```sh
AGENT_WOW_MODULE_DIR="$PWD/modules" ./run dev module list
AGENT_WOW_MODULE_DIR="$PWD/modules" ./run dev char play CHARACTER
```

Replace `CHARACTER` with your character's name or GUID. Entering the world starts the harness and configured modules; a useful autonomous companion also needs the appropriate Lua policy and host configuration. Inspect `char play --help` for policy attachment options, including `--policy-file`, `--policy-observation`, and `--policy-context`. Do not assume every policy can be attached to every observation feed.

Discover the installed API rather than copying a stale list of method names:

```sh
curl -sS http://127.0.0.1:8086/rpc \
  -H 'Content-Type: application/json' \
  -d '{"jsonrpc":"2.0","id":1,"method":"session.describe"}'
```

The reflected session identity and method contracts are the authority for that running client. A request being queued or written is distinct from a confirmed in-game effect. Logout should use the normal session lifecycle and retain any pending or unknown action results.

## Companion development

[dev/buddy](dev/buddy) manages profile-scoped client start, status, and stop. [dev/converse](dev/converse) runs the model-facing companion host. Both provide `--help`; specify the account/profile, character identity, runtime endpoint, and model explicitly for your setup. The host supports an explicit local provider, model API URL, and model ID rather than requiring one particular hosted model.

Gameplay sources live in [behaviors](behaviors). Useful starting points include:

| Source | Purpose |
| --- | --- |
| [encounter-session.lua](behaviors/encounter-session.lua) | Encounter policy composition |
| [encounter-tasks.lua](behaviors/encounter-tasks.lua) | Temporary tasks and movement ownership |
| [task-stack.lua](behaviors/task-stack.lua) | Task lifecycle helpers |
| [spell-invocation.lua](behaviors/spell-invocation.lua) | Generic learned-spell invocation |
| [classes/warrior.lua](behaviors/classes/warrior.lua) | Warrior gameplay policy |
| [self-mana.lua](behaviors/self-mana.lua) | Mana and drinking behavior |
| [loot-roll.lua](behaviors/loot-roll.lua) | Loot roll decisions |

[dev/self-edit](dev/self-edit) inspects and applies policy source with an expected revision. [dev/policy-input](dev/policy-input) sends structured input to an existing policy handler. Bind changes to the current character and session, test before applying, and verify the new revision and its observed effect in that same session. Lua tuning should not require rebuilding Go or reconnecting a character.

Put new decisions in Lua. Add a reusable Go capability only when the harness lacks a mechanic. Remove replaced decision paths from Python and Go instead of leaving two independent implementations. See [AGENTS.md](AGENTS.md) for the working agreements, task lifecycle, review, and release requirements.

## Watch and record

The viewer needs your own local stock 3.3.5a client assets, Wine/Proton, and recording dependencies. Game assets are not distributed in this repository. Recording additionally uses FFmpeg/ffprobe and X11 capture; game-audio recording uses an isolated PipeWire setup. Optional DXVK/device selection requires a working Vulkan stack.

Build the observer from the same reviewed source as the relevant client changes, then package the maintained launcher and matching addon:

```sh
go build -o bin/observer-replay ./cmd/observer-replay
python3 -B dev/spectator/package_recorder.py \
  "$PWD/bin/observer-replay" "$PWD/data/spectator-package"
python3 -B data/spectator-package/record_view.py --help
```

The package destination must be new. Set `WB_VIEWER_TEMPLATE` to your prepared copied-client directory; `record_view.py --help` lists optional dependency-path overrides such as `WB_PROTON`, `WB_FFMPEG`, and `WB_FFPROBE`. The launcher explains its required watched name, RPC port, GUID, session, display mode, and loopback address. Bind it to the actual watched session; do not duplicate the real game login. Desktop mode opens a separate copied viewer and uses a one-run synthetic login. Private mode owns its own display; `--detach` lets its managed lifecycle survive the initiating shell.

For the packet-fed path, enable `char play --observer-live-capture` with a fresh local file **when starting the watched session**, then give that file to the viewer's `--observed-packets` option. This cannot retrospectively recover an unrecorded session bootstrap. The older snapshot path is not equivalent to full packet-fed encounter playback.

Key launcher options:

| Option | Purpose |
| --- | --- |
| `--ui-source GAME_DIR` | Import a regular client's addons and selected UI settings into the copied profile |
| `--party-chat` | Opt into observed, session-scoped party text |
| `--record-desktop` | Record the owned desktop viewer window |
| `--audio game` | Capture copied-client sound; default is no audio |
| `--listen-game-audio` | Play game sound locally on the desktop; with `--audio game`, monitor its isolated capture |
| `--viewport`, `--aspect` | Choose window dimensions or aspect ratio |
| `--render-fps`, `--record-fps`, `--record-width` | Set explicit render and capture budgets |
| `--render-backend dxvk`, `--render-device` | Select an optional tested Vulkan device |

Inspect the actual world, names, party chat, and Recount before pulling. `recording-status.json` reports startup, capture health, output paths, and terminal outcomes. Stop through the run's `STOP_RECORDING` marker and allow encoder flush and owned cleanup. Preserve failed or incomplete runs honestly; a process starting does not prove a fight was recorded.

Recordings, packet captures, imported UI profiles, and chat can contain private information. Keep them local unless deliberately curated for publication.

## Source map and checks

| Directory | Contents |
| --- | --- |
| [cmd](cmd), [pkg](pkg), [internal](internal) | CLI, protocol transport, world state, runtime, navigation, and RPC harness |
| [api](api), [modules](modules) | Reflected contracts and capability implementations |
| [behaviors](behaviors) | Reloadable Lua gameplay policies and policy checks |
| [dev](dev) | Managed launchers, model host, policy tools, integration checks, and spectator packaging |
| [addons](addons) | Quest/UI synchronization, spectator controls, and navigation debug addons |
| [cmd/observer-replay](cmd/observer-replay) | Native spectator relay, playback, and navigation workbench |

```sh
./run build
./run test
./run check
```

`./run test` runs the Go race suite; `./run check` also checks formatting, vets, and builds. CI additionally runs Python/Lua and module-specific checks in [the maintained workflow](.github/workflows/ci.yml). Use focused checks for the change, then let the required current-source checks qualify integration. Native fixtures, successful builds, and live encounter acceptance are separate evidence.

Keep capability binaries, manifests, generated descriptors, and required host helpers compatible when releasing. A Go/API change needs a coherent release; a Lua-only change needs an observed policy reload. Do not modify AzerothCore internals to make a client test pass.

## Attribution

Based on [agent-wow](https://github.com/agent-wow/agent-wow), with substantial fork-specific companion, Lua, navigation, and viewer development. See [LICENSE.txt](LICENSE.txt) for the repository license and preserve third-party notices. AzerothCore, Recount, game clients, and other dependencies retain their own licenses and distribution requirements.
