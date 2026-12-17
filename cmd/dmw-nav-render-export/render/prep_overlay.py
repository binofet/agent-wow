#!/usr/bin/env python3
"""Merge overlay point files and the recorded refusal corpus for one area.

Writes <out>-overlay.json (points + creatures inside the area) and
<out>-routes.json (one self -> requested route per point, deduplicated) for
dmw-nav-render-export. Standard library only.

usage: prep_overlay.py OUT_PREFIX X Y Z RADIUS [--corpus FILE] [--max-routes N] [OVERLAY.json ...]
"""
import json
import math
import sys

MAX_ROUTES = 40


EMBEDDED_CREATURES = True


def load_overlay(path):
    with open(path) as f:
        data = json.load(f)
    points, creatures = [], []
    if isinstance(data, dict):
        points = data.get("points") or data.get("occurrences") or data.get("entries") or []
        creatures = data.get("creatures") or []
    else:
        for item in data:
            if isinstance(item, dict) and "entry" in item and "aggroRadius" in item:
                creatures.append(item)
            else:
                points.append(item)
    # Live occurrences (points.json) carry the creatures seen at each failure
    # and their observed patrol samples keyed by guid: merge them per guid.
    merged = {}
    for e in (points if EMBEDDED_CREATURES else []):
        for c in e.get("creatures") or []:
            g = str(c.get("guid"))
            row = merged.setdefault(g, {"guid": g, "patrol": [], "_seen": set()})
            row.update({k: c[k] for k in ("entry", "x", "y", "z", "level") if k in c})
        for g, samples in (e.get("patrolSamples") or {}).items():
            row = merged.setdefault(str(g), {"guid": str(g), "patrol": [], "_seen": set()})
            for q in samples:
                key = (round(q["x"] * 2), round(q["y"] * 2), round(q["z"] * 2))
                if key not in row["_seen"]:
                    row["_seen"].add(key)
                    row["patrol"].append({"x": q["x"], "y": q["y"], "z": q["z"]})
    for row in merged.values():
        row.pop("_seen")
        if "x" not in row and row["patrol"]:
            row.update(row["patrol"][0])
        if "x" in row:
            creatures.append(row)
    return points, creatures


def corpus_points(path):
    with open(path) as f:
        data = json.load(f)
    out = []
    for case in data.get("cases", []):
        def pt(p, label):
            z = p.get("z", p.get("zHint"))
            q = {"x": p["x"], "y": p["y"], "z": z, "label": label}
            if "z" not in p:
                q["zHint"] = p.get("zHint")
            return q
        reason = "recorded refusal: " + (case.get("verifiedRouteRefused") or "route refused")
        start = pt(case["start"], "start")
        out.append({
            "reason": reason,
            "time": case.get("source", "")[:60],
            "body": case.get("name", ""),
            "self": start,
            "requested": [pt(case["goal"], case.get("name", "goal")[:40])],
            "target": None,
            "source": "dmw_refusals.json",
        })
    return out


def main(argv):
    if len(argv) < 6:
        print(__doc__, file=sys.stderr)
        return 2
    out, cx, cy, cz, radius = argv[1], *map(float, argv[2:6])
    rest = argv[6:]
    corpus = None
    overlays = []
    i = 0
    while i < len(rest):
        if rest[i] == "--no-embedded-creatures":
            global EMBEDDED_CREATURES
            EMBEDDED_CREATURES = False
            i += 1
            continue
        if rest[i] == "--max-routes":
            global MAX_ROUTES
            MAX_ROUTES = int(rest[i + 1])
            i += 2
            continue
        if rest[i] == "--corpus":
            corpus = rest[i + 1]
            i += 2
            continue
        overlays.append(rest[i])
        i += 1

    def inside(p, slack=1.0):
        if not p or p.get("x") is None or p.get("y") is None:
            return False
        return abs(p["x"] - cx) <= radius * slack and abs(p["y"] - cy) <= radius * slack

    points, creatures = [], []
    for path in overlays:
        p, c = load_overlay(path)
        points += p
        creatures += c
    if corpus:
        points += corpus_points(corpus)

    kept, seen_pts = [], set()
    for e in points:
        pts = [e.get("self")] + list(e.get("requested") or []) + [e.get("target")]
        if not any(inside(p) for p in pts if p):
            continue
        # Repeated plan notes at the same spots draw once; count them.
        key = (e.get("reason"),) + tuple(round(v * 2) for p in pts if p and p.get("x") is not None for v in (p["x"], p["y"], p.get("z") or 0))
        if key in seen_pts:
            continue
        seen_pts.add(key)
        slim = {k: e.get(k) for k in ("reason", "time", "body", "self", "requested", "target", "labelAlways") if k in e}
        kept.append(slim)
    # Creatures whose position or any patrol sample is near the area (danger
    # spheres reach ~34 yd beyond a sample).
    reach = 1.0 + 40.0 / max(radius, 1.0)
    kept_creatures = [c for c in creatures if inside(c, 1.3) or any(inside(q, reach) for q in c.get("patrol") or [])]

    routes, seen = [], set()
    for e in kept:
        s = e.get("self")
        if not s or s.get("x") is None:
            continue
        for r in e.get("requested") or []:
            if r.get("x") is None:
                continue
            key = tuple(round(v, 1) for v in (s["x"], s["y"], s.get("z") or 0, r["x"], r["y"], r.get("z") or 0))
            if key in seen:
                continue
            seen.add(key)
            def rp(p):
                # An unrecorded height is resolved by the exporter from the
                # navmesh floor nearest the hint.
                q = {"x": p["x"], "y": p["y"]}
                if p.get("zHint") is not None:
                    q["zHint"] = p["zHint"]
                elif p.get("z") is not None:
                    q["z"] = p["z"]
                else:
                    q["zHint"] = cz
                return q
            label = r.get("label") or "requested"
            routes.append({"name": f"{label} ({e.get('reason', '')[:40]})", "kind": e.get("reason", ""), "start": rp(s), "goal": rp(r)})
    if len(routes) > MAX_ROUTES:
        print(f"prep: {len(routes)} routes, keeping the first {MAX_ROUTES}", file=sys.stderr)
        routes = routes[:MAX_ROUTES]

    with open(out + "-overlay.json", "w") as f:
        json.dump({"points": kept, "creatures": kept_creatures}, f, indent=1)
    with open(out + "-routes.json", "w") as f:
        json.dump(routes, f, indent=1)
    print(f"prep: {len(kept)} overlay entries, {len(kept_creatures)} creatures, {len(routes)} routes", file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
