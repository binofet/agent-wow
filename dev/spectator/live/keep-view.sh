#!/bin/bash
# usage: LIVE_ENV=live.env KEEP_UNTIL=19:36:40 keep-view.sh <key> <view.sh arguments...>
# Keeps one view running: whenever it stops (for example when its body's client restarts with a new session) it starts
# it again with view.sh on the newest capture. Ends at KEEP_UNTIL (a time `date -d` understands; no default, so a
# keeper never outlives the run it serves) or when STATE_DIR/views/<key>/KEEP_OFF exists.
set -u
source "${LIVE_ENV:?set LIVE_ENV to the live.env file}"
: "${STATE_DIR:?}"
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
K=$1; shift; END=$(date -d "${KEEP_UNTIL:?set KEEP_UNTIL to the end of the run}" +%s) || exit 1
mkdir -p "$STATE_DIR/views/$K"; echo $$ > "$STATE_DIR/views/$K/keep.pid"
LOG=$STATE_DIR/keep.log
while [ "$(date +%s)" -lt "$END" ] && [ ! -f "$STATE_DIR/views/$K/KEEP_OFF" ]; do
  p=$(cat "$STATE_DIR/views/$K/live.pid" 2>/dev/null)
  if ! kill -0 "$p" 2>/dev/null; then
    echo "$(date +%T) $K: view not running; restarting" >> "$LOG"
    "$HERE/view.sh" "$K" "$@" >> "$LOG" 2>&1; sleep 40
  else sleep 10; fi
done
rm -f "$STATE_DIR/views/$K/keep.pid"; echo "$(date +%T) $K: keeper done" >> "$LOG"
