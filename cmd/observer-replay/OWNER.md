# Private five-player source recovery on Linux

Use the reviewed observation-input binary under one local owner. Keep the
existing input if healthy. On loss withdraw media and transport first. Check
holds, unresolved actions and current ownership. Stop only a confirmed stale
owned filter, verify exit, and reconcile any leftover file privately. A hard
exit can leave a file. Never infer readiness from file presence.

For a new release the owner starts observation-input with --owner-release,
the exact --session, --guid of the expected leader and --source-port.
Use a dedicated owner-only directory (0700) as working directory, a private
pipe for each standard stream and no fixed viewer port. Keep all values
local. Protect the process arguments as for ordinary observation-input.

1. Supply one JSON line on stdin containing group and members from the
   approved party record. Use canonical decimal strings for the group ID and
   all five distinct character IDs including the leader.
2. Read the fresh challenge line on stdout. Using the authorized team
   owner's independent current group observation, verify known, in group,
   all five online, self is leader, same group and exact session. If any
   evidence is unavailable, conflicting or stale, close stdin and withhold.
   Never derive the group or leader from visible players.
3. Send one new JSON line containing challenge, session, group, leader and
   members from that observation. The trusted owner supplies the evidence.
   The challenge prevents reuse of an old response verbatim. It cannot
   authenticate the owner's observations. Never echo the approved roster
   as a substitute. No unattended session discovery or automatic adoption.
4. The filter checks two positioned scenes around the confirmation, locks
   the directory for its lifetime and publishes source.json without replacing
   an existing entry. All writers must use the same directory and lock.
   Recheck exact identity and two changing scenes locally and on the new
   receiver before use. Never reuse the previous connection or media.

The filter only reads on demand. The first observed failure permanently
ends the release and attempts to remove its own file. Check local stderr
for the failure category and any withdrawal warning. The ended process
retains its lock until stopped. Repeat the entire procedure after any loss,
including a same-session disconnect. Relay and receiver pairing remain
separate owner actions. No timer or restart service is installed.
