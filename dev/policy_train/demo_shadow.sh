#!/bin/bash
# End-to-end demo without a live body: serve a trained checkpoint on the
# policy socket and replay recorded rows to it, the way a body in shadow mode
# would send its ticks. Prints how often the model's action equals the
# recorded one, and the reply latency.
#
#   dev/policy_train/demo_shadow.sh <model.pt> <rows dir> [python]
#
# The rows should be ones the model was not trained on. SERVE_ARGS passes
# extra options to the server, such as SERVE_ARGS='--press recorded-rate'.
set -euo pipefail
model=${1:?usage: demo_shadow.sh <model.pt> <rows dir> [python]}
rows=${2:?usage: demo_shadow.sh <model.pt> <rows dir> [python]}
python=${3:-python3}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
socket="$work/policy.sock"
"$python" -B "$here/serve_bc.py" --model "$model" --listen "unix:$socket" ${SERVE_ARGS:-} &
server=$!
trap 'kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT
for _ in $(seq 100); do [ -S "$socket" ] && break; sleep 0.1; done
[ -S "$socket" ] || { echo "the model server did not start" >&2; exit 1; }
if [ -n "${POLICYREC:-}" ]; then
  "$POLICYREC" act-eval --rows "$rows" --policy-act "unix:$socket"
else
  (cd "$here/../.." && go run ./cmd/policyrec act-eval --rows "$rows" --policy-act "unix:$socket")
fi
