#!/usr/bin/env bash
# Render one Dire Maul West (or any map) navmesh area with overlay points.
#
#   render_area.sh <name> <x> <y> <z> <radius> [overlay.json ...]
#
# Environment (all optional):
#   RENDERS   output dir (default: <repo>/.artifact-jobs/dmw-nav-deepdive/renders)
#   NAV_DATA  client navigation assets (maps, mmaps, vmaps; read only); required
#   MAP_ID    map id (default 429)
#   CORPUS    recorded refusal corpus (default: $RENDERS/data/dmw_refusals.json; "none" to skip)
#   TITLE     image title (default: name)
#   SAMPLES   Cycles samples (default 48)
#   AZIMUTH   oblique camera compass bearing from centre, 0=N(+x) 90=W(+y) (default 135)
#   ELEVATION oblique camera elevation in degrees (default 50)
#   CEILING   hide collision more than this many yards above z (default 10)
#   VIEWS     comma list of oblique,top,detail (default all three)
#   FOCUS     x,y,z of the detail view (default: first overlay self point in the area)
#   DETAIL    detail view half-width in yards (default 10)
#   MAX_ROUTES  planned routes per area (default 40; 0 for none)
#   NO_EMBEDDED_CREATURES=1  ignore creatures/patrolSamples embedded in point
#             entries (use a creatures file, e.g. from patrol_track.py, instead)
#   NAV_CEILING  hide navmesh polygons more than this many yd above z
#   NO_FLOOR_CELLS=1  hide the physical-floor ledge/gap markers
#   DANGER    draw patrol danger spheres of this radius on the navmesh (0 = off)
#   DANGER_ENTRIES  comma list of creature entries for DANGER (default: every
#             creature with at least 3 observed patrol samples)
#   EXPORTER  dmw-nav-render-export binary (default $RENDERS/bin/dmw-nav-render-export)
#   BLENDER   blender binary (default: blender on PATH)
#
# Everything runs at nice 19 with 8 threads, CPU Cycles (no GPU use).
set -euo pipefail
if [ $# -lt 5 ]; then
	sed -n '2,32p' "$0"
	exit 2
fi
name=$1 x=$2 y=$3 z=$4 radius=$5
shift 5
here=$(cd "$(dirname "$(readlink -f "$0")")" && pwd)
top=$(git -C "$(dirname "$0")" rev-parse --show-toplevel) || { echo "render_area.sh: run inside the repository or set RENDERS" >&2; exit 2; }
RENDERS=${RENDERS:-$top/.artifact-jobs/dmw-nav-deepdive/renders}
NAV_DATA=${NAV_DATA:?set NAV_DATA to the client navigation assets (maps, mmaps, vmaps)}
MAP_ID=${MAP_ID:-429}
CORPUS=${CORPUS:-$RENDERS/data/dmw_refusals.json}
EXPORTER=${EXPORTER:-$RENDERS/bin/dmw-nav-render-export}
BLENDER=${BLENDER:-blender}
data=$RENDERS/data
mkdir -p "$data"

corpus_args=()
if [ "$CORPUS" != none ] && [ -f "$CORPUS" ]; then
	corpus_args=(--corpus "$CORPUS")
fi
nice -n 19 python3 -I "$here/prep_overlay.py" "$data/$name" "$x" "$y" "$z" "$radius" "${corpus_args[@]}" --max-routes "${MAX_ROUTES:-40}" ${NO_EMBEDDED_CREATURES:+--no-embedded-creatures} "$@"

GOMAXPROCS=4 nice -n 19 "$EXPORTER" --data-dir "$NAV_DATA" --map "$MAP_ID" \
	--center="$x,$y,$z" --radius "$radius" --routes "$data/$name-routes.json" \
	--out "$data" --name "$name"

OMP_NUM_THREADS=8 nice -n 19 "$BLENDER" -b --factory-startup -t 8 \
	--python "$here/render_nav.py" -- \
	--export "$data/$name.json" --overlay "$data/$name-overlay.json" \
	--out-prefix "$RENDERS/$name" --title "${TITLE:-$name}" \
	--samples "${SAMPLES:-48}" --azimuth "${AZIMUTH:-135}" --elevation "${ELEVATION:-50}" \
	--ceiling "${CEILING:-10}" --views "${VIEWS:-oblique,top,detail}" \
	--focus="${FOCUS:-}" --detail "${DETAIL:-10}" \
	--danger-radius "${DANGER:-0}" ${NO_FLOOR_CELLS:+--no-floor-cells} ${NAV_CEILING:+--nav-ceiling "$NAV_CEILING"} --danger-entries "${DANGER_ENTRIES:-}" 2>&1 |
	grep -E "^(wrote|Error|Traceback|  File|[A-Za-z]*Error)" || true
ls -l "$RENDERS/$name"-*.png
