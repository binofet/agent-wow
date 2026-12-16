#!/usr/bin/env python3
"""Rebuild observed out-of-combat patrol tracks from creature observations.

Reads *.creatures.jsonl extracts ({"ms", "t": [[guid, entry, x, y, z, alive,
engaged, level, hostile, moving, ageMs], ...]}) and writes an overlay
{"creatures": [...]} with one row per guid of the wanted entries. Samples
follow encounter-tasks.lua patrol_observe: alive, hostile, not engaged, not
settling (after combat, until it is seen standing still),
thinned to one sample per SPACING yd. Server move-packet waypoints are not in
the extracts, so those route samples are absent.

usage: patrol_track.py OUT.json ENTRY[,ENTRY...] FILE.creatures.jsonl ...
       patrol_track.py --blockers OUT.json points.json X Y R [MIN_NEAREST]

--blockers takes, from every points.json occurrence with stop=patrol_path
whose self lies within R yd of (X,Y), the blocker's patrolSamples (the track
the Lua refused against) and merges them per guid. Occurrences whose blocker
track comes nearer than MIN_NEAREST yd to (X,Y) are left out and counted
(they are a creature brought to the spot, not its loop).
"""
import json
import math
import sys

SPACING = 4.0


def blockers(argv):
    out, points, x0, y0, r = argv[2], argv[3], *map(float, argv[4:7])
    min_near = float(argv[7]) if len(argv) > 7 else 0.0
    with open(points) as f:
        data = json.load(f)
    rows, used, dropped = {}, 0, 0
    for e in data:
        s = e.get("self") or {}
        if e.get("stop") != "patrol_path" or s.get("x") is None or math.hypot(s["x"] - x0, s["y"] - y0) > r:
            continue
        g = e.get("blocker")
        track = (e.get("patrolSamples") or {}).get(g) or []
        if not track:
            continue
        if min(math.hypot(q["x"] - x0, q["y"] - y0) for q in track) < min_near:
            dropped += 1
            continue
        used += 1
        row = rows.setdefault(g, {"guid": g, "entry": e.get("blockerEntry"), "patrol": []})
        pos = e.get("blockerPos") or track[-1]
        row.update({"x": pos["x"], "y": pos["y"], "z": pos["z"]})
        for q in track:
            if all(math.dist((q["x"], q["y"], q["z"]), (p["x"], p["y"], p["z"])) >= 1.0 for p in row["patrol"]):
                row["patrol"].append({"x": q["x"], "y": q["y"], "z": q["z"]})
    with open(out, "w") as f:
        json.dump({"points": [], "creatures": list(rows.values())}, f, indent=1)
    print(f"blockers: {used} occurrences used, {dropped} left out (track nearer than {min_near:g} yd)", file=sys.stderr)
    for c in rows.values():
        print(f"  {c['guid']} entry {c['entry']}: {len(c['patrol'])} samples", file=sys.stderr)
    return 0


def main(argv):
    if len(argv) > 1 and argv[1] == "--blockers":
        return blockers(argv)
    if len(argv) < 4:
        print(__doc__, file=sys.stderr)
        return 2
    out, entries, files = argv[1], {int(e) for e in argv[2].split(",")}, argv[3:]
    rows = []
    for path in files:
        with open(path) as f:
            for line in f:
                r = json.loads(line)
                for t in r.get("t") or []:
                    if t[1] in entries:
                        rows.append((r["ms"], t))
    rows.sort(key=lambda r: r[0])
    tracks, last_engaged, last_pos = {}, {}, {}
    for ms, t in rows:
        g, entry, x, y, z, alive, engaged, level, hostile = t[:9]
        if not alive or not hostile:
            continue
        # patrol_observe: in combat marks the creature settling; it stays
        # settling (no samples) until it is seen standing still.
        prev = last_pos.get(g)
        last_pos[g] = (x, y, z)
        if engaged:
            last_engaged[g] = True
            continue
        if last_engaged.get(g):
            if prev and math.dist(prev, (x, y, z)) <= 0.1:
                last_engaged[g] = False
            continue
        row = tracks.setdefault(g, {"guid": g, "entry": entry, "level": level, "patrol": []})
        row.update({"x": x, "y": y, "z": z})
        if all(math.dist((x, y, z), (q["x"], q["y"], q["z"])) >= SPACING for q in row["patrol"]):
            row["patrol"].append({"x": x, "y": y, "z": z})
    creatures = [r for r in tracks.values() if len(r["patrol"]) >= 3]
    with open(out, "w") as f:
        json.dump({"points": [], "creatures": creatures}, f, indent=1)
    for c in creatures:
        print(f"patrol {c['guid']} entry {c['entry']}: {len(c['patrol'])} samples", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
