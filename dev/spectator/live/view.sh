#!/bin/bash
# usage: LIVE_ENV=live.env view.sh <key> <Name> <rpc-port> <guid> <loopback-ip> <gpu-device-name> <observer-capture-glob>
# Starts one live view: record_view.py renders <Name>'s client offscreen and encodes into the director's spool
# SPOOL_ROOT/<source>/<timestamp>, where <source> is SPOOL_SOURCE or <Name> in lower case. A view of its own source
# removes that source's older spools; a rotating slot (SPOOL_SOURCE set) leaves cleanup to rotate.sh.
set -u
source "${LIVE_ENV:?set LIVE_ENV to the live.env file}"
# set -u does not catch an empty value; the spool this view may clean must be set and non-empty.
: "${STATE_DIR:?}" "${VIEW_ROOT:?}" "${SPOOL_ROOT:?}"
K=$1 NAME=$2 PORT=$3 GUID=$4 IP=$5 DEV=$6 CAPTURES=$7
P=$STATE_DIR/views/$K; mkdir -p "$P"
[ -f "$P/live.pid" ] && kill -0 "$(cat "$P/live.pid")" 2>/dev/null && { echo "$K view already running"; exit 0; }
SESSION=$(curl -s -m 4 -H 'Content-Type: application/json' -X POST "http://127.0.0.1:$PORT/rpc" \
  -d '{"jsonrpc":"2.0","id":1,"method":"buddy-actions.status","params":{}}' |
  python3 -c 'import json,sys; print(json.load(sys.stdin)["result"]["sessionId"])' 2>/dev/null) || { echo "$K client not answering"; exit 1; }
CAP=$(ls -t $CAPTURES 2>/dev/null | head -1); [ -n "$CAP" ] || { echo "$K has no observer capture ($CAPTURES)"; exit 1; }
TS=$(date +%Y%m%dT%H%M%S); OUT=$VIEW_ROOT/$K/$TS
SOURCE=${SPOOL_SOURCE:-$(echo "$NAME" | tr A-Z a-z)}; SPOOL=${SPOOL_ROOT:?}/${SOURCE:?}
mkdir -p "$OUT" "$SPOOL"
[ -z "${SPOOL_SOURCE:-}" ] && find "$SPOOL" -mindepth 1 -maxdepth 1 -type d ! -name "$TS" -exec rm -rf {} +
cd "$OUT"
setsid nice -n 19 /usr/bin/python3 -B "$RECORDER_DIR/record_view.py" "$NAME" "$PORT" "$GUID" "$SESSION" offscreen "$IP" \
  --observed-packets "$CAP" --output-root "$OUT" --render-backend dxvk --render-device "$DEV" --preset profile \
  --viewport 1280x720 --render-fps 30 --background-fps 30 --record-fps 30 --audio game \
  --shared-data "$SHARED_DATA" --spool-dir "$SPOOL/$TS" ${CAMERA_ARGS:-} >> "$P/live.log" 2>&1 < /dev/null &
echo $! > "$P/live.pid"; echo "$K view pid $! on $DEV (capture $(basename "$CAP"))"
