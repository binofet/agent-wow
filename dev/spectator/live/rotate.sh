#!/bin/bash
# usage: LIVE_ENV=live.env rotate.sh          stop with: kill $(cat $STATE_DIR/rotate.pid)
# One rotating live view (Joel, 14 Dec: rotate the PvP stream through the whole team). A recorder records one body
# of ROTATION_ROSTER into SPOOL_ROOT/ROTATION_SOURCE; the director's tap follows the newest spool there. To switch,
# the next body starts in the free slot (rot-a / rot-b); once it is recording, the slot on air stops, so the
# stream moves over in a few seconds without a gap.
#
# Which body: with a fresh CARRIER_FEED (see carrier_rank.py), once the body on air has been shown HOLD_SECONDS the
# camera moves to the top-ranked body if it scores 2 or more (fighting over or carrying a flag) and outranks the
# body on air. After ROTATE_SECONDS a flag carrier stays on air; otherwise the next answering body in roster order
# follows, preferring bodies on Warsong Gulch (map 489). A body whose client does not answer or that fails to
# record is skipped. ADOPT_SLOT/ADOPT_NAME take over a view that is already on air.
#
# The two slots run their recorders in their own sessions; the TERM trap stops both.
set -u
source "${LIVE_ENV:?set LIVE_ENV to the live.env file}"
# set -u does not catch an empty value; every path the rotation deletes under must be set and non-empty.
: "${STATE_DIR:?}" "${VIEW_ROOT:?}" "${SPOOL_ROOT:?}" "${ROTATION_SOURCE:?}" "${ROTATION_ROSTER:?}"
HERE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
ROTATE_SECONDS=${ROTATE_SECONDS:-90}; HOLD_SECONDS=${HOLD_SECONDS:-25}
LOG=$STATE_DIR/rotate.log; read -r IP_A IP_B <<< "$ROTATION_IPS"
mapfile -t BODIES < <(grep -vE '^\s*(#|$)' "$ROTATION_ROSTER")
[ ${#BODIES[@]} -gt 0 ] || { echo "no bodies in $ROTATION_ROSTER"; exit 1; }
log(){ echo "$(date +%T) $*" >> "$LOG"; }
name_of(){ echo "${BODIES[$1]%% *}"; }
field(){ echo "${BODIES[$1]}" | awk -v f="$2" '{print $f}'; }
phase(){ python3 -c "import json,sys;print(json.loads(open(sys.argv[1]).readlines()[-1]).get('phase'))" \
  "$STATE_DIR/views/$1/live.log" 2>/dev/null; }
stop_slot(){ local pf=$STATE_DIR/views/$1/live.pid p i; p=$(cat "$pf" 2>/dev/null) || return 0
  if kill -0 "$p" 2>/dev/null; then kill -TERM "$p"; for i in $(seq 1 40); do kill -0 "$p" 2>/dev/null || break; sleep 1; done; fi
  if kill -0 "$p" 2>/dev/null; then log "slot $1 pid $p still running after 40 s"; else rm -rf "${VIEW_ROOT:?}/$1"; fi; }
cleanup(){ log "stopping"; stop_slot rot-a; stop_slot rot-b; rm -f "$STATE_DIR/rotate.pid"; exit 0; }
map_of(){ curl -s -m 3 -H 'Content-Type: application/json' -X POST "http://127.0.0.1:$1/rpc" \
  -d '{"jsonrpc":"2.0","id":1,"method":"buddy-battleground.state","params":{}}' | python3 -c "import json,sys
try: print(json.load(sys.stdin)['result']['worldStates'].get('mapId') or 0)
except Exception: print('down')" 2>/dev/null; }
# Next body in roster order after the current one that answers, preferring Warsong Gulch; -1 if none answers.
pick(){ local start=$1 n=${#BODIES[@]} fallback="" i b m
  for ((i=1; i<=n; i++)); do b=$(( (start+i) % n )); m=$(map_of "$(field $b 2)")
    [ "$m" = down ] && continue; [ "$m" = 489 ] && { echo $b; return; }; [ -z "$fallback" ] && fallback=$b; done
  echo "${fallback:--1}"; }
index_of(){ local i; for i in "${!BODIES[@]}"; do [ "$(name_of $i)" = "$1" ] && { echo $i; return; }; done; echo -1; }
feed(){ [ -n "${CARRIER_FEED:-}" ] && python3 -I "$HERE/carrier_rank.py" "$CARRIER_FEED"; }
score_of(){ feed | awk -v n="$1" '$1==n {print $2; f=1} END {if (!f) print 0}'; }
# The body the feed wants on air instead of the current one, or -1.
wanted(){ local top ts cs b; read -r top ts <<< "$(feed | head -1)"; [ -z "$top" ] && { echo -1; return; }
  [ "$ts" -ge 2 ] || { echo -1; return; }
  b=$(index_of "$top"); { [ "$b" -lt 0 ] || [ "$b" = "$current" ]; } && { echo -1; return; }
  cs=0; [ "$current" -ge 0 ] && cs=$(score_of "$(name_of $current)"); [ "$ts" -gt "$cs" ] || { echo -1; return; }
  [ "$(map_of "$(field $b 2)")" = down ] && { echo -1; return; }; echo $b; }

current=-1; onair=""; onair_since=0; next=-3
# Tests source the functions above without starting the rotation.
[ -n "${ROTATE_FUNCTIONS_ONLY:-}" ] && return 0
trap cleanup TERM INT
mkdir -p "$STATE_DIR"; echo $$ > "$STATE_DIR/rotate.pid"
if [ -n "${ADOPT_SLOT:-}" ]; then onair=$ADOPT_SLOT; current=$(index_of "$ADOPT_NAME"); onair_since=$(date +%s); log "adopted $ADOPT_NAME on $onair"; fi
log "rotation start, every ${ROTATE_SECONDS}s, action hold ${HOLD_SECONDS}s"
while true; do
  # Wait until the feed wants another body (after the hold) or the interval ends.
  while [ "$next" -lt 0 ]; do
    el=$(( $(date +%s) - onair_since ))
    # The view on air ended (its body's client restarted, for example): move on now, not at the interval.
    if [ -n "$onair" ] && ! kill -0 "$(cat "$STATE_DIR/views/$onair/live.pid" 2>/dev/null)" 2>/dev/null; then
      log "$onair view ended"; rm -rf "${VIEW_ROOT:?}/$onair"; onair=""; next=$(pick "$current"); [ "$next" -ge 0 ] && break; fi
    if [ -n "$onair" ] && [ $el -ge "$HOLD_SECONDS" ]; then
      w=$(wanted); if [ "$w" -ge 0 ]; then next=$w; log "feed: $(name_of $w) ($(score_of "$(name_of $w)"))"; break; fi; fi
    if [ -z "$onair" ] || [ $el -ge "$ROTATE_SECONDS" ]; then
      if [ "$current" -ge 0 ] && [ -n "$onair" ] && [ "$(score_of "$(name_of $current)")" -ge 3 ]; then
        onair_since=$(( $(date +%s) - HOLD_SECONDS )); log "holding carrier $(name_of $current)"; continue; fi
      next=$(pick "$current")
      if [ "$next" -lt 0 ]; then log "no body answers"; sleep 30 & wait $!; fi
      [ "$next" -ge 0 ] && break; continue; fi
    sleep 5 & wait $!
  done
  read -r name port guid acct <<< "${BODIES[$next]}"
  if [ "$onair" = rot-a ]; then slot=rot-b; ip=$IP_B; else slot=rot-a; ip=$IP_A; fi
  rm -rf "${VIEW_ROOT:?}/$slot"; rm -f "$STATE_DIR/views/$slot/live.log"
  captures=${ROTATION_CAPTURES//\{account\}/$(echo "$acct" | tr A-Z a-z)}
  out=$(SPOOL_SOURCE=$ROTATION_SOURCE "$HERE/view.sh" $slot "$name" "$port" "$guid" "$ip" "$ROTATION_GPU" "$captures" 2>&1)
  log "$name ($slot): $out"
  ok=0; ph=""; for i in $(seq 1 60); do ph=$(phase $slot); [ "$ph" = recording ] && { ok=1; break; }; [ "$ph" = failed ] && break; sleep 2; done
  current=$next; next=-3
  if [ $ok = 0 ]; then log "$name did not reach recording ($ph); skipping"; stop_slot $slot; next=$(pick "$current"); continue; fi
  sleep 3; [ -n "$onair" ] && stop_slot "$onair"; onair=$slot; onair_since=$(date +%s)
  # Remove spools of stopped recorders, keeping the one on air.
  keep=$(ls -td "${SPOOL_ROOT:?}/${ROTATION_SOURCE:?}"/*/ 2>/dev/null | head -1)
  for d in "${SPOOL_ROOT:?}/${ROTATION_SOURCE:?}"/*/; do [ "$d" = "$keep" ] || rm -rf "$d"; done
  log "on air: $name"
done
