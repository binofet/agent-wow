# Party Line on Laniakea

## Start, stop, start again

In a terminal on Laniakea, from the root of the Warcraft Buddy checkout, run

```sh
./connect
```

Paste the YouTube stream key at the hidden prompt and press Enter. Leave this terminal open. **YouTube can go live immediately.** Keep the key in Studio and the hidden prompt. Never put it in a command, file, environment variable, chat or Paperclip task.

**Stop with Ctrl+C.** Wait for the shell prompt. **Start again with `./connect`** and enter the key again. The launcher remembers no key. Each start creates its own private working directory. You never have to name a run, edit a script, rearm anything or delete an old marker.

If the first terminal is out of reach, use another checkout under the same login.

```sh
./connect status
./connect stop
```

`stop` targets the run it found and waits for the launcher to exit. An idle stop does nothing. The command stops the encoder on Laniakea. Check Studio separately for the event's status. Starting the encoder does not create a YouTube event or reopen an ended one.

## Paperclip handoff

Use the regular Laniakea broadcast account. From a directory where you want a **new** checkout, run

```sh
git clone https://github.com/binofet/agent-wow.git party-line
cd party-line
./connect check
```

Use your usual authenticated clone method if required. The checkout needs no Go build, old show directory, copied launcher, virtual environment or Coda session. `./connect check` is an optional offline diagnostic. It asks for no key, opens no YouTube connection and consumes no run. The check reports each team separately. A ready sender and a ready camera are separate results.

| What you see | Meaning and next action |
| --- | --- |
| `Standby verified` | The approved loop and output library loaded. The operator can start the sender. |
| `Standby only` | Game footage is unavailable. Look at the reason. The sender can still play the loop. |
| `Two delayed gameplay blocks verified` | Two consecutive blocks for the named feed passed the camera, panel, sound and codec checks at probe time. |
| `transport opened` | The output worker accepted the header. Check playback independently. |
| `standby 0` | The first picture on each connection is silent **Recombobulating**. |
| `program N WORLD` | The sender selected World at two-second block N. The other labels are `PVP` and `INSTANCE`. Verify moving video and game audio. |
| `standby N` | The next safe cut is the loop. The sender stays connected while input recovers. |
| `transport lost` | The sender retries the YouTube connection itself. It cannot deliver the loop during a network outage. |
| `broadcast ended` | Output has stopped. Wait for the shell prompt before starting again. |

The team can run the check without access to the stream key. The operator starts the real broadcast in a terminal. Verify the intended event in Studio and check advancing playback from a separate viewer when available. A local log alone cannot prove delivery.

## Adding teams during a show

Leave the terminal open. The launcher watches all three releases independently, even when the show starts with no gameplay. No manual registration or stream restart is needed to add, remove or replace a camera on the rotating launcher.

* World, Dire Maul West and Warsong rotate in that order. Each shot normally lasts six two-second blocks. If one team is ready it stays on screen. A missing or unready team loses its turn, without delaying the others.
* A camera must provide two consecutive verified blocks before entering the rotation. The picture, its already drawn panel and game audio come from the same sealed file. A switch mutes the audio overlap at the cut.
* Withdrawing a release invalidates its selected and queued material. The director can cut to another warmed camera at the next video frame. When none qualifies, silent **Recombobulating** continues on the same output. Verified feeds rejoin automatically. A global standby hold still overrides gameplay.
* **Upgrading an older show** — Each start snapshots its code. The earlier single-take launcher can accept only its first Warsong release and recover interruptions in that take. Updating a checkout cannot change that running process. Keep it intact. Rotation begins on the next normal start of the updated launcher. Never relabel another team as Warsong, edit the snapshot or start a second sender.

## If something goes wrong

* **Already has an owner** — Check `./connect status` under the same login. A second checkout cannot take over a running sender, including one waiting for its key. A legacy launcher can also hold the lock. The new stop command controls only this launcher's runs. Locate the existing operator before taking action.
* **Operator hold** — The error names the exact path. Respect it and contact its owner. Ordinary stops stay inside the old run and do not block the next start.
* **Missing or wrong standby clip, library error** — Check the host files below. Restore the approved asset or runtime through the host owner. Do not edit the digest or substitute a clip.
* **No camera yet** — Use `./connect status` during a show. Before a show use `./connect check`. Have the source owner verify its release, media clock and complete sealed blocks. An old unmarked Warsong take cannot qualify for rotation. Recovery requires a fresh owner release with the fields below. Never retrofit the old files.
* **No end receipt** — An interrupted launcher left a partial record. Check Studio and the local owner status. Preserve the files. A dead process releases its operating system lock and the next launch creates new state.
* **Paperclip has no terminal** — Run the offline check in the task. Use an interactive terminal for the actual operator prompt. Never pipe the key into the process.

## What runs, in order

1. [The root executable](../connect) resolves the login home and sets the installed FFmpeg paths. [cli.py](../dev/partyline/cli.py) copies the Python modules to private temporary storage so later worker restarts use the same code. It checks the shared lock, old sender locks if present, operator holds, standby digest, FLV format and output library.
2. [terminal.py](../dev/partyline/terminal.py) checks the fresh run, handles the hidden prompt and listens for Ctrl+C, termination, terminal hangup and stop markers. A run's `sender.started` protects that one attempt. No old run is rearmed.
3. [sender.py](../dev/partyline/sender.py) owns the clock, byte counter, automatic reconnect and input fallback. [mux.py](../dev/partyline/mux.py) switches picture and audio together. A fresh start uses the ongoing YouTube mode. It does not extend or recycle an earlier timed broadcast.
4. The approved camera input runs separately through [release.py](../dev/partyline/release.py) and [reader_worker.py](../dev/partyline/reader_worker.py). Each reader receives a fixed, digest-checked adapter and no key. [director.py](../dev/partyline/director.py) selects among independent queues. It checks the source identity, timestamps, privacy and sound before gameplay can replace the loop.
5. [link.py](../dev/partyline/link.py) connects to [worker.py](../dev/partyline/worker.py) over a local socket. Only [output.py](../dev/partyline/output.py) sends media to YouTube over RTMPS. Closing the connection discards that worker.

## Host files and camera contract

These are host provisions shared across checkouts. **None is a setup step for the person starting a show.**

| Path relative to the login home | Owner and purpose |
| --- | --- |
| `dev/media-production/.runtime/ffmpeg/usr/` | Host media stack with FFmpeg, ffprobe and libavformat 62 on Linux x86-64. The launcher uses system Python 3. |
| `.local/share/party-line/recombobulating.flv` | Approved silent eight-second loop. Its SHA-256 must match `STANDBY_SHA` in mux.py. |
| `.local/share/party-line/` | Per-team owner releases listed below. A missing release never authorizes searching for or playing other footage. |
| `.local/share/atlas-fleet/incoming/party-line-goo35/<source>/<take>/` | Producer's closed media and manifests. The sender only reads them. |
| `.local/state/party-line/` | Private launcher state. `current` identifies a run under `runs/`. The run contains the event log, start marker, optional input adapter and final `ended.json` receipt with attempted bytes. No stream key. |
| `.local/state/party-line/STOP` or `YOUTUBE-HOLD` | Persistent operator holds. Use Ctrl+C or `./connect stop` for ordinary stops. |

### Release names and sealed media

| Team | Owner release in the asset directory | Directory and exact `source`, `panel`, `audioSource` | Exact `content` |
| --- | --- | --- | --- |
| World | `source-WORLD.json` | `WORLD` | `World camera` |
| Dire Maul West | `source-INSTANCE.json` | `INSTANCE` | `West camera` |
| Warsong | `source.json` | `PVP` | `Warsong camera` |

The camera producer owns the release. On clearance, atomically publish a private, single-link 0600 JSON file under the 0700 asset directory. Use exactly these fields. Remove the file on withdrawal or early stop. Keep it unchanged while the same take is approved.

| Field | Source |
| --- | --- |
| `take` | Approved live directory basename, using letters, numbers, underscore or hyphen |
| `device`, `inode` | Integer `st_dev` and `st_ino` from the actual private take directory on Laniakea |
| `origin` | Integer Unix seconds at sequence zero on the **media clock**, independent of process launch time |
| `until` | Integer Unix seconds for the owner's last permitted boundary. A whole block must fit before this time. |

The producer verifies the team picture, masks, matched panel and game-only sound before sealing. For each sequence, commit the six-digit `.mkv` first and its `.json` last. The manifest must carry all three matching team fields and the content string above, the same `take`, integer `sequence`, UTC `startUtc` and `endUtc`, `durationMs` 2000, `sha256` of the exact media, `privacyCleared`, `gameAudio` and `live` true, `recorded` false, and `audio` equal to `game-only stereo 48000 Hz PCM`. Use the existing 720p30 H.264 and stereo PCM format. The launcher validates the producer's attestation and media, without independently interpreting panel pixels. Use a fresh directory and release for a new take. Releasing the same directory again cannot extend its clock or replay earlier blocks.

The reader requires a sealed manifest and its matching media for each two-second block. It checks both ends of the capture interval. The newest frame must be at least 30 seconds old and the oldest under 70 seconds. A changed release invalidates queued blocks. The launcher never grants camera clearance, extends the expiry or selects a directory by recency.

## Offline verification for maintainers

```sh
/usr/bin/python3 -B -m unittest discover -s dev -p 'test_partyline*.py'
```

[The checkout tests](../dev/test_partyline_checkout.py) run the executable in disposable checkouts with a fake output worker destination and a test terminal. They exercise two starts, both stop methods, cancellation before key entry, cross-checkout exclusion, owner withdrawal and standby recovery. They cannot verify a public broadcast.
