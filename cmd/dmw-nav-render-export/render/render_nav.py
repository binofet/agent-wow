"""Headless Blender renderer for dmw-nav-render-export output.

blender -b --factory-startup -t 8 --python render_nav.py -- \
    --export AREA.json --overlay AREA-overlay.json --out-prefix renders/AREA \
    [--title "..."] [--samples 48] [--ceiling 10] [--azimuth 135] [--elevation 50]

Writes <out-prefix>-oblique.png and <out-prefix>-top.png (1600x1000).
Blender axes: +X = WoW east (-y), +Y = WoW north (+x), +Z = up; the export
centre is the origin.
"""
import argparse
import colorsys
import json
import math
import sys

import bpy
from mathutils import Vector

argv = sys.argv[sys.argv.index("--") + 1:] if "--" in sys.argv else []
ap = argparse.ArgumentParser()
ap.add_argument("--export", required=True)
ap.add_argument("--overlay")
ap.add_argument("--out-prefix", required=True)
ap.add_argument("--title", default="")
ap.add_argument("--samples", type=int, default=48)
ap.add_argument("--ceiling", type=float, default=10.0, help="hide collision above centre z + this")
ap.add_argument("--floor-cut", type=float, default=40.0, help="hide collision below centre z - this")
ap.add_argument("--azimuth", type=float, default=135.0, help="oblique camera compass bearing from centre, counter-clockwise from north: 0=N(+x), 90=W(+y), 180=S, 270=E")
ap.add_argument("--elevation", type=float, default=50.0)
ap.add_argument("--width", type=int, default=1600)
ap.add_argument("--height", type=int, default=1000)
ap.add_argument("--views", default="oblique,top,detail")
ap.add_argument("--focus", default="", help="x,y,z WoW focus of the detail view (default: first overlay self point, else centre)")
ap.add_argument("--detail", type=float, default=10.0, help="detail view half-width in yards")
ap.add_argument("--nav-ceiling", type=float, default=None, help="hide navmesh polygons whose lowest point is more than this many yd above the centre z")
ap.add_argument("--no-floor-cells", action="store_true", help="hide the physical-floor ledge/gap markers")
ap.add_argument("--danger-radius", type=float, default=0.0, help="patrol danger sphere radius drawn on the navmesh (0 = off)")
ap.add_argument("--danger-entries", default="", help="comma list of creature entries for danger spheres (default all patrols)")
args = ap.parse_args(argv)

with open(args.export) as f:
    EX = json.load(f)
OV = {"points": [], "creatures": []}
if args.overlay:
    with open(args.overlay) as f:
        OV = json.load(f)

C = EX["center"]
CX, CY, CZ = C["x"], C["y"], C["z"]
R = EX["radius"]


def T(x, y, z):
    return (-(y - CY), x - CX, z - CZ)


def TP(p):
    if isinstance(p, dict):
        return T(p["x"], p["y"], p["z"] if p.get("z") is not None else CZ)
    return T(p[0], p[1], p[2])


# ---------------------------------------------------------------- scene setup
for o in list(bpy.data.objects):
    bpy.data.objects.remove(o, do_unlink=True)
scene = bpy.context.scene
scene.render.engine = "CYCLES"
scene.cycles.device = "CPU"
scene.cycles.samples = args.samples
scene.cycles.use_denoising = True
scene.cycles.max_bounces = 4
scene.cycles.transparent_max_bounces = 16
scene.render.threads_mode = "FIXED"
scene.render.threads = 8
scene.render.resolution_x = args.width
scene.render.resolution_y = args.height
scene.render.resolution_percentage = 100
scene.render.film_transparent = False
scene.view_settings.view_transform = "Standard"
scene.view_settings.look = "None"
world = bpy.data.worlds.new("w")
scene.world = world
world.use_nodes = True
world.node_tree.nodes["Background"].inputs[0].default_value = (0.045, 0.05, 0.06, 1)
world.node_tree.nodes["Background"].inputs[1].default_value = 1.4

sun = bpy.data.objects.new("sun", bpy.data.lights.new("sun", "SUN"))
sun.data.energy = 3.2
sun.data.angle = math.radians(8)
sun.rotation_euler = (math.radians(35), math.radians(10), math.radians(-30))
scene.collection.objects.link(sun)


def link(obj):
    scene.collection.objects.link(obj)
    return obj


# ---------------------------------------------------------------- materials
_mats = {}


def mat_basic(name, rgb, alpha=1.0, emission=0.0, rough=0.6):
    key = (name, tuple(round(c, 3) for c in rgb), alpha, emission)
    if key in _mats:
        return _mats[key]
    m = bpy.data.materials.new(name)
    m.use_nodes = True
    b = m.node_tree.nodes["Principled BSDF"]
    b.inputs["Base Color"].default_value = (*rgb, 1)
    b.inputs["Roughness"].default_value = rough
    b.inputs["Alpha"].default_value = alpha
    if emission:
        b.inputs["Emission Color"].default_value = (*rgb, 1)
        b.inputs["Emission Strength"].default_value = emission
    _mats[key] = m
    return m


def mat_flat(name, rgb, alpha=1.0, strength=1.0):
    """Unlit emission (for HUD text and panels)."""
    m = bpy.data.materials.new(name)
    m.use_nodes = True
    nt = m.node_tree
    nt.nodes.clear()
    out = nt.nodes.new("ShaderNodeOutputMaterial")
    em = nt.nodes.new("ShaderNodeEmission")
    em.inputs[0].default_value = (*rgb, 1)
    em.inputs[1].default_value = strength
    if alpha < 1:
        tr = nt.nodes.new("ShaderNodeBsdfTransparent")
        mix = nt.nodes.new("ShaderNodeMixShader")
        mix.inputs[0].default_value = alpha
        nt.links.new(tr.outputs[0], mix.inputs[1])
        nt.links.new(em.outputs[0], mix.inputs[2])
        nt.links.new(mix.outputs[0], out.inputs[0])
    else:
        nt.links.new(em.outputs[0], out.inputs[0])
    return m


# Height colour ramp: piecewise in absolute z, dense around the centre floor so
# 0.5 yd steps read, coarser for floors far below/above.
RAMP = [
    (-40.0, (0.20, 0.02, 0.30)),
    (-20.0, (0.18, 0.10, 0.65)),
    (-10.0, (0.10, 0.35, 0.95)),
    (-4.0, (0.05, 0.70, 0.95)),
    (-1.5, (0.10, 0.85, 0.55)),
    (0.0, (0.55, 0.90, 0.20)),
    (1.5, (0.98, 0.85, 0.10)),
    (4.0, (0.98, 0.50, 0.08)),
    (10.0, (0.85, 0.12, 0.10)),
    (25.0, (0.95, 0.60, 0.80)),
]
ZLO, ZHI = RAMP[0][0], RAMP[-1][0]


def ramp_color(dz):
    if dz <= RAMP[0][0]:
        return RAMP[0][1]
    for (z0, c0), (z1, c1) in zip(RAMP, RAMP[1:]):
        if dz <= z1:
            t = (dz - z0) / (z1 - z0)
            return tuple(a + (b - a) * t for a, b in zip(c0, c1))
    return RAMP[-1][1]


def mat_height():
    m = bpy.data.materials.new("navmesh-height")
    m.use_nodes = True
    nt = m.node_tree
    b = nt.nodes["Principled BSDF"]
    b.inputs["Roughness"].default_value = 0.75
    geo = nt.nodes.new("ShaderNodeNewGeometry")
    sep = nt.nodes.new("ShaderNodeSeparateXYZ")
    nt.links.new(geo.outputs["Position"], sep.inputs[0])
    mr = nt.nodes.new("ShaderNodeMapRange")
    mr.inputs["From Min"].default_value = ZLO
    mr.inputs["From Max"].default_value = ZHI
    nt.links.new(sep.outputs["Z"], mr.inputs["Value"])
    cr = nt.nodes.new("ShaderNodeValToRGB")
    els = cr.color_ramp.elements
    while len(els) > 1:
        els.remove(els[-1])
    els[0].position = 0.0
    els[0].color = (*RAMP[0][1], 1)
    for z, c in RAMP[1:]:
        e = els.new((z - ZLO) / (ZHI - ZLO))
        e.color = (*c, 1)
    nt.links.new(mr.outputs["Result"], cr.inputs["Fac"])
    # 0.5 yd contour lines (darker bands) make height steps readable.
    div = nt.nodes.new("ShaderNodeMath")
    div.operation = "MULTIPLY"
    div.inputs[1].default_value = 2.0
    nt.links.new(sep.outputs["Z"], div.inputs[0])
    fr = nt.nodes.new("ShaderNodeMath")
    fr.operation = "FRACT"
    nt.links.new(div.outputs[0], fr.inputs[0])
    lt = nt.nodes.new("ShaderNodeMath")
    lt.operation = "LESS_THAN"
    lt.inputs[1].default_value = 0.07
    nt.links.new(fr.outputs[0], lt.inputs[0])
    mix = nt.nodes.new("ShaderNodeMix")
    mix.data_type = "RGBA"
    mix.blend_type = "MULTIPLY"
    nt.links.new(lt.outputs[0], mix.inputs["Factor"])
    nt.links.new(cr.outputs["Color"], mix.inputs["A"])
    mix.inputs["B"].default_value = (0.45, 0.45, 0.45, 1)
    nt.links.new(mix.outputs["Result"], b.inputs["Base Color"])
    return m


# ---------------------------------------------------------------- geometry helpers
def mesh_obj(name, verts, faces, mat):
    me = bpy.data.meshes.new(name)
    me.from_pydata(verts, [], faces)
    me.update()
    ob = bpy.data.objects.new(name, me)
    ob.data.materials.append(mat)
    return link(ob)


def tubes(name, polylines, radius, mat, res=2):
    cu = bpy.data.curves.new(name, "CURVE")
    cu.dimensions = "3D"
    cu.bevel_depth = radius
    cu.bevel_resolution = res
    cu.use_fill_caps = True
    for pts in polylines:
        if len(pts) < 2:
            continue
        sp = cu.splines.new("POLY")
        sp.points.add(len(pts) - 1)
        for i, p in enumerate(pts):
            sp.points[i].co = (*p, 1)
    ob = bpy.data.objects.new(name, cu)
    ob.data.materials.append(mat)
    return link(ob)


def dashed(a, b, dash=0.6, gap=0.4):
    a, b = Vector(a), Vector(b)
    L = (b - a).length
    out, t = [], 0.0
    while t < L:
        t1 = min(t + dash, L)
        out.append([tuple(a + (b - a) * (t / L)), tuple(a + (b - a) * (t1 / L))])
        t = t1 + gap
    return out


def sphere(name, loc, r, mat, subdiv=3):
    me = bpy.data.meshes.new(name)
    import bmesh
    bm = bmesh.new()
    bmesh.ops.create_icosphere(bm, subdivisions=subdiv, radius=r)
    bm.to_mesh(me)
    bm.free()
    for p in me.polygons:
        p.use_smooth = subdiv > 1
    ob = bpy.data.objects.new(name, me)
    ob.location = loc
    ob.data.materials.append(mat)
    return link(ob)


def disc(name, loc, r, mat, depth=0.06):
    import bmesh
    me = bpy.data.meshes.new(name)
    bm = bmesh.new()
    bmesh.ops.create_cone(bm, cap_ends=True, segments=64, radius1=r, radius2=r, depth=depth)
    bm.to_mesh(me)
    bm.free()
    ob = bpy.data.objects.new(name, me)
    ob.location = loc
    ob.data.materials.append(mat)
    return link(ob)


def text3d(name, body, loc, size, mat, cam=None, align="CENTER"):
    cu = bpy.data.curves.new(name, "FONT")
    cu.body = body
    cu.size = size
    cu.align_x = align
    cu.align_y = "BOTTOM"
    ob = bpy.data.objects.new(name, cu)
    ob.location = loc
    ob.data.materials.append(mat)
    ob.visible_shadow = False
    link(ob)
    return ob


# ---------------------------------------------------------------- navmesh
verts, faces = [], []
outline, boundary = [], []
if args.nav_ceiling is not None:
    EX["polygons"] = [p for p in EX["polygons"] if p["minZ"] - CZ <= args.nav_ceiling]
    EX["floorGrid"] = [g for g in EX.get("floorGrid") or [] if g["mesh"] - CZ <= args.nav_ceiling]
for poly in EX["polygons"]:
    for tri in poly["triangles"]:
        base = len(verts)
        verts += [TP(v) for v in tri]
        faces.append((base, base + 1, base + 2))
    vs = [TP(v) for v in poly["vertices"]]
    loop = [(x, y, z + 0.03) for x, y, z in vs] + [(vs[0][0], vs[0][1], vs[0][2] + 0.03)]
    outline.append(loop)
    for a, b in poly.get("boundary") or []:
        pa, pb = vs[a], vs[b]
        boundary.append([(pa[0], pa[1], pa[2] + 0.06), (pb[0], pb[1], pb[2] + 0.06)])
nav = mesh_obj("navmesh", verts, faces, mat_height())
tubes("poly-outline", outline, 0.025, mat_basic("outline", (0.03, 0.03, 0.03), rough=0.9), res=0)
tubes("boundary", boundary, 0.075, mat_basic("boundary", (1.0, 0.15, 0.75), emission=1.2), res=1)

# ---------------------------------------------------------------- collision
wall_v, wall_f, flr_v, flr_f = [], [], [], []
ceiling = args.ceiling
for tri in EX.get("collision") or []:
    p = [TP(v) for v in tri]
    zs = [q[2] for q in p]
    if min(zs) > ceiling or max(zs) < -args.floor_cut:
        continue
    a, b, c = (Vector(q) for q in p)
    n = (b - a).cross(c - a)
    if n.length < 1e-6:
        continue
    nz = n.normalized().z
    if nz < -0.6:  # ceilings and undersides hide the floor
        continue
    if abs(nz) < 0.6:
        base = len(wall_v)
        wall_v += p
        wall_f.append((base, base + 1, base + 2))
    else:
        base = len(flr_v)
        flr_v += p
        flr_f.append((base, base + 1, base + 2))
if wall_f:
    mesh_obj("collision-walls", wall_v, wall_f, mat_basic("wall", (0.75, 0.80, 0.90), alpha=0.22, rough=0.9))
if flr_f:
    mesh_obj("collision-floors", flr_v, flr_f, mat_basic("cfloor", (0.85, 0.85, 0.85), alpha=0.10, rough=0.9))

# ---------------------------------------------------------------- physical floor grid
# The route sampler's floor (terrain/VMAP) next to the Detour height. Ledges
# are neighbouring samples on the same mesh layer whose physical floors differ
# by more than LEDGE; gap cells are where the physical floor is more than GAP
# away from the navmesh surface (e.g. a navmesh ramp drawn over a step).
LEDGE, GAP = 0.6, 0.6
LEDGE_COLOR, BELOW_COLOR, ABOVE_COLOR = (1.0, 0.25, 0.0), (0.95, 0.05, 0.35), (0.2, 0.4, 1.0)
n_ledges = n_gap = 0
grid = EX.get("floorGrid") or []
if grid and not args.no_floor_cells:
    step = EX.get("floorGridStep") or 0.5
    cells = {}
    for g in grid:
        key = (round((g["x"] - CX) / step), round((g["y"] - CY) / step))
        cells.setdefault(key, []).append(g)

    def same_layer(key, mesh):
        best = None
        for g in cells.get(key, []):
            if abs(g["mesh"] - mesh) <= 1.0 and (best is None or abs(g["mesh"] - mesh) < abs(best["mesh"] - mesh)):
                best = g
        return best

    ledges = []
    below_v, below_f, above_v, above_f = [], [], [], []
    hs = step * 0.45
    for (i, j), samples in cells.items():
        for g in samples:
            if not g["known"]:
                continue
            for di, dj in ((1, 0), (0, 1)):
                n = same_layer((i + di, j + dj), g["mesh"])
                if not n or not n["known"] or abs(n["physical"] - g["physical"]) <= LEDGE:
                    continue
                # Draw the cell edge between the two samples at the top of the step.
                mx, my = (g["x"] + n["x"]) / 2, (g["y"] + n["y"]) / 2
                top = max(g["physical"], n["physical"])
                if di:  # neighbour along WoW x: edge runs along y
                    a, b = T(mx, my - step / 2, top), T(mx, my + step / 2, top)
                else:
                    a, b = T(mx - step / 2, my, top), T(mx + step / 2, my, top)
                ledges.append([(a[0], a[1], a[2] + 0.05), (b[0], b[1], b[2] + 0.05)])
            d = g["physical"] - g["mesh"]
            if abs(d) > GAP:
                # Drawn just above the navmesh so the opaque mesh cannot hide it.
                c = T(g["x"], g["y"], max(g["mesh"], g["physical"]))
                vv, ff = (below_v, below_f) if d < 0 else (above_v, above_f)
                base = len(vv)
                vv += [(c[0] - hs, c[1] - hs, c[2] + 0.04), (c[0] + hs, c[1] - hs, c[2] + 0.04), (c[0] + hs, c[1] + hs, c[2] + 0.04), (c[0] - hs, c[1] + hs, c[2] + 0.04)]
                ff.append((base, base + 1, base + 2, base + 3))
    n_ledges, n_gap = len(ledges), len(below_f) + len(above_f)
    if ledges:
        tubes("ledges", ledges, max(0.04, step * 0.12), mat_basic("ledge", LEDGE_COLOR, emission=0.8), res=0)
    if below_f:
        mesh_obj("gap-below", below_v, below_f, mat_basic("gapb", BELOW_COLOR, alpha=0.45, emission=0.4))
    if above_f:
        mesh_obj("gap-above", above_v, above_f, mat_basic("gapa", ABOVE_COLOR, alpha=0.55, emission=0.6))

# ---------------------------------------------------------------- overlay points
PALETTE = [
    (0.95, 0.20, 0.20), (1.00, 0.60, 0.05), (0.98, 0.95, 0.20), (0.30, 0.95, 0.40),
    (0.20, 0.85, 1.00), (0.45, 0.45, 1.00), (0.85, 0.40, 1.00), (1.00, 0.55, 0.75),
    (0.70, 0.55, 0.35), (0.95, 0.95, 0.95),
]
PALETTE += [(0.55, 1.0, 0.85), (0.6, 0.3, 0.1), (0.4, 0.75, 0.25), (1.0, 0.85, 0.55)]
reason_count = {}
for e in OV.get("points", []):
    r = e.get("reason") or "unknown"
    reason_count[r] = reason_count.get(r, 0) + 1
reasons = sorted(reason_count, key=lambda r: -reason_count[r])
reason_color = {r: PALETTE[i % len(PALETTE)] for i, r in enumerate(reasons)}
MANY = len(OV.get("points", [])) > 12
label_mat = mat_flat("label", (1, 1, 1))
label_size = max(0.5, R / 22.0)
labels = []
for i, e in enumerate(OV.get("points", [])):
    col = reason_color[e.get("reason") or "unknown"]
    m = mat_basic("pt", col, emission=0.6, rough=0.4)
    s = e.get("self")
    if s and s.get("x") is not None:
        sp = TP(s)
        sphere(f"self{i}", (sp[0], sp[1], sp[2] + 0.45), 0.45, m)
        tubes(f"selfpost{i}", [[sp, (sp[0], sp[1], sp[2] + 0.45)]], 0.05, m)
        if e.get("labelAlways"):
            # A marked point (e.g. the cubby anchor): tall white pillar.
            tubes(f"pillar{i}", [[sp, (sp[0], sp[1], sp[2] + 5)]], 0.18, mat_basic("pillar", (1, 1, 1), emission=1.5), res=1)
            sphere(f"pillartop{i}", (sp[0], sp[1], sp[2] + 5), 0.5, mat_basic("pillar", (1, 1, 1), emission=1.5))
            labels.append((s.get("label") or "self", (sp[0], sp[1], sp[2] + 5.8)))
        elif not MANY:
            labels.append((s.get("label") or "self", (sp[0], sp[1], sp[2] + 1.1)))
    for j, q in enumerate(e.get("requested") or []):
        if q.get("x") is None:
            continue
        qp = TP(q)
        sphere(f"req{i}_{j}", qp, 0.3, m)
        ring = mat_basic("ring", (1, 1, 1), emission=0.8)
        tubes(f"reqring{i}_{j}", [[(qp[0] + 0.38 * math.cos(t * math.pi / 8), qp[1] + 0.38 * math.sin(t * math.pi / 8), qp[2]) for t in range(17)]], 0.035, ring, res=0)
        if s and s.get("x") is not None:
            tubes(f"reqline{i}_{j}", dashed(TP(s), qp, 0.35, 0.25), 0.015 if MANY else 0.03, m, res=0)
        if q.get("label") and (not MANY or e.get("labelAlways")):
            labels.append((q["label"], (qp[0], qp[1], qp[2] + 0.55)))
    t = e.get("target")
    if t and t.get("x") is not None:
        tp = TP(t)
        sphere(f"target{i}", (tp[0], tp[1], tp[2] + 0.6), 0.55, mat_basic("target", (1, 1, 1), emission=0.4), subdiv=0)

for i, c in enumerate(OV.get("creatures", [])):
    cp = TP(c)
    sphere(f"mob{i}", (cp[0], cp[1], cp[2] + 0.6), 0.6, mat_basic("mob", (0.9, 0.05, 0.05), emission=0.4))
    if c.get("aggroRadius"):
        disc(f"aggro{i}", (cp[0], cp[1], cp[2] + 0.08), float(c["aggroRadius"]), mat_basic("aggro", (1.0, 0.1, 0.1), alpha=0.18, rough=1.0))
    patrol = [TP(p) for p in c.get("patrol") or []]
    if c.get("patrolOrdered") and len(patrol) > 1:
        tubes(f"patrol{i}", [[(x, y, z + 0.3) for x, y, z in patrol]], 0.09, mat_basic("patrol", (1.0, 0.35, 0.1), emission=0.5))
    else:
        # Observed samples are an unordered set: draw them as dots.
        for k, q in enumerate(patrol):
            sphere(f"psample{i}_{k}", (q[0], q[1], q[2] + 0.3), 0.28, mat_basic("patrol", (1.0, 0.35, 0.1), emission=0.8), subdiv=1)
    if patrol or len(OV.get("creatures", [])) <= 12:
        labels.append((f"{c.get('entry', '')} ..{str(c.get('guid', ''))[-4:]}", (cp[0], cp[1], cp[2] + 1.5)))

# ---------------------------------------------------------------- routes
ROUTE_COLORS = {
    "verified": (0.15, 0.95, 0.25),
    "fallback": (1.0, 0.85, 0.1),
    "refused": (1.0, 0.1, 0.1),
    "funnel": (0.1, 0.9, 1.0),
}
route_lines = []
for i, r in enumerate(EX.get("routes") or []):
    leg, strict = r["leg"], r["strict"]
    if strict["ok"] and strict.get("points"):
        state, pts = "verified", strict["points"]
    elif leg["ok"] and leg.get("points"):
        state, pts = "fallback", leg["points"]
    else:
        state, pts = "refused", None
    if pts:
        tubes(f"route{i}", [[(x, y, z + 0.15) for x, y, z in (TP(p) for p in pts)]], 0.1, mat_basic("route-" + state, ROUTE_COLORS[state], emission=0.7))
    else:
        a, b = TP(r["start"]), TP(r["goal"])
        tubes(f"route{i}", dashed((a[0], a[1], a[2] + 0.15), (b[0], b[1], b[2] + 0.15)), 0.08, mat_basic("route-refused", ROUTE_COLORS["refused"], emission=0.7))
    fun = r["detour"].get("funnel")
    if fun:
        tubes(f"funnel{i}", [[(x, y, z + 0.3) for x, y, z in (TP(p) for p in fun)]], 0.04, mat_basic("funnel", ROUTE_COLORS["funnel"], emission=0.8), res=0)
    err = strict.get("error") or leg.get("error") or ""
    if state == "fallback":
        err = "fallback: " + "; ".join(leg.get("fallbacks") or [])[:110] + ("  [strict: " + (strict.get("error") or "")[:80] + "]")
    route_lines.append((state, r["name"], err, r))

# ---------------------------------------------------------------- scale / compass
# Placed at the south-west corner of the area on the centre floor height.
kx, ky = -R * 0.92, -R * 0.92
kz = 0.0
hint = mat_basic("hint", (0.95, 0.95, 0.95), emission=0.6)
tubes("scalebar", [[(kx, ky, kz), (kx + 10, ky, kz)]], 0.12, hint, res=1)
for k in range(0, 11, 5):
    tubes(f"tick{k}", [[(kx + k, ky - 0.5, kz), (kx + k, ky + 0.5, kz)]], 0.06, hint, res=0)
text3d("scaletext", "10 yd", (kx + 5, ky + 0.8, kz), label_size * 1.1, label_mat)
tubes("north", [[(kx, ky, kz), (kx, ky + 8, kz)]], 0.12, mat_basic("northc", (1.0, 0.3, 0.3), emission=0.8), res=1)
text3d("northtext", "N (+x)", (kx, ky + 8.5, kz), label_size * 1.1, label_mat)
tubes("up", [[(kx, ky, kz), (kx, ky, kz + 5)]], 0.12, mat_basic("upc", (0.3, 0.6, 1.0), emission=0.8), res=1)
text3d("uptext", "+z 5 yd", (kx + 0.4, ky, kz + 5.2), label_size, label_mat)

# Detail view focus and its own 2 yd scale hint (hidden in the overviews).
FOCUS = None
if args.focus:
    fx, fy, fz = (float(v) for v in args.focus.split(","))
    FOCUS = T(fx, fy, fz)
else:
    for e in OV.get("points", []):
        s_ = e.get("self")
        if s_ and s_.get("x") is not None and abs(s_["x"] - CX) <= R and abs(s_["y"] - CY) <= R:
            FOCUS = TP(s_)
            break
if FOCUS is None:
    FOCUS = (0.0, 0.0, 0.0)
DR = args.detail
dx0, dy0, dz0 = FOCUS[0] - DR * 0.85, FOCUS[1] - DR * 0.85, FOCUS[2]
detail_only = [
    tubes("dscale", [[(dx0, dy0, dz0), (dx0 + 2, dy0, dz0)]], 0.04, hint, res=1),
    tubes("dnorth", [[(dx0, dy0, dz0), (dx0, dy0 + 2, dz0)]], 0.04, mat_basic("northc", (1.0, 0.3, 0.3), emission=0.8), res=1),
    tubes("dup", [[(dx0, dy0, dz0), (dx0, dy0, dz0 + 1)]], 0.04, mat_basic("upc", (0.3, 0.6, 1.0), emission=0.8), res=1),
    text3d("dscaletext", "2 yd", (dx0 + 1, dy0 + 0.2, dz0), 0.3, label_mat),
    text3d("dnorthtext", "N", (dx0, dy0 + 2.15, dz0), 0.3, label_mat),
    text3d("duptext", "+1 yd", (dx0 + 0.15, dy0, dz0 + 1.05), 0.25, label_mat),
]
# ---------------------------------------------------------------- patrol danger spheres
# encounter-tasks.lua patrol_hit: a point is unsafe when it lies inside a
# sphere of radius r around ANY observed sample of a patrol (>= 3 samples).
# The spheres are drawn where they cut the navmesh (floor grid samples).
DANGER_COLOR = (0.55, 0.0, 0.9)
n_danger = 0
danger_note = ""
if args.danger_radius > 0:
    wanted = {e.strip() for e in args.danger_entries.split(",") if e.strip()}
    dr = args.danger_radius
    samples = []
    for c in OV.get("creatures", []):
        if len(c.get("patrol") or []) < 3 or (wanted and str(c.get("entry")) not in wanted):
            continue
        samples += [(q["x"], q["y"], q["z"]) for q in c["patrol"]]
    if samples and grid:
        step = EX.get("floorGridStep") or 0.5
        hs = step * 0.5
        dv, df = [], []
        for g in grid:
            x, y, z = g["x"], g["y"], g["mesh"]
            if any((sx - x) ** 2 + (sy - y) ** 2 + (sz - z) ** 2 < dr * dr for sx, sy, sz in samples):
                c = T(x, y, z)
                base = len(dv)
                dv += [(c[0] - hs, c[1] - hs, c[2] + 0.1), (c[0] + hs, c[1] - hs, c[2] + 0.1), (c[0] + hs, c[1] + hs, c[2] + 0.1), (c[0] - hs, c[1] + hs, c[2] + 0.1)]
                df.append((base, base + 1, base + 2, base + 3))
        n_danger = len(df)
        if df:
            mesh_obj("danger", dv, df, mat_basic("danger", DANGER_COLOR, alpha=0.40, emission=0.3))
    if samples:
        # The sample nearest the focus (anchor): its sphere's floor circle and distance.
        f = FOCUS
        fw = (f[1] + CX, -f[0] + CY, f[2] + CZ)
        near = min(samples, key=lambda q: (q[0] - fw[0]) ** 2 + (q[1] - fw[1]) ** 2 + (q[2] - fw[2]) ** 2)
        dist = math.dist(near, fw)
        npnt = T(*near)
        ring = [(npnt[0] + dr * math.cos(t * math.pi / 64), npnt[1] + dr * math.sin(t * math.pi / 64), npnt[2] + 0.2) for t in range(129)]
        tubes("danger-ring", [ring], 0.12, mat_basic("dangerring", DANGER_COLOR, emission=1.2), res=0)
        tubes("danger-dist", dashed((f[0], f[1], f[2] + 0.3), (npnt[0], npnt[1], npnt[2] + 0.3), 0.8, 0.5), 0.1, mat_basic("dangerring", DANGER_COLOR, emission=1.2), res=0)
        mid = ((f[0] + npnt[0]) / 2, (f[1] + npnt[1]) / 2, (f[2] + npnt[2]) / 2 + 1.0)
        labels.append((f"{dist:.1f} yd to nearest patrol sample", mid))
        danger_note = f"nearest patrol sample {dist:.1f} yd from focus ({near[0]:.1f},{near[1]:.1f},{near[2]:.1f}); {len(samples)} samples, r={dr:g}"
        print("danger:", danger_note, "cells", n_danger)

overview_only = [o for o in scene.objects if o.name.startswith(("scalebar", "tick", "north", "up", "scaletext", "uptext"))]

label_objs = [text3d(f"label{i}", txt, loc, label_size, label_mat) for i, (txt, loc) in enumerate(labels)]
for ob in [o for o in scene.objects if o.name in ("scaletext", "northtext", "uptext")]:
    label_objs.append(ob)


# ---------------------------------------------------------------- HUD
def hud_frame(cam, dist):
    aspect = args.width / args.height
    if cam.data.type == "ORTHO":
        hw = cam.data.ortho_scale / 2
    else:
        hw = dist * (cam.data.sensor_width / 2) / cam.data.lens
    return hw, hw / aspect


def hud_build(cam, view_name):
    dist = 1.0
    hw, hh = hud_frame(cam, dist)
    items = []

    def put(ob, u, v, z=0.0):
        ob.parent = cam
        ob.visible_shadow = False
        ob.location = (u * hw, v * hh, -dist + z)
        ob.rotation_euler = (0, 0, 0)
        items.append(ob)
        return ob

    def text(body, u, v, size, rgb=(1, 1, 1), align="LEFT"):
        cu = bpy.data.curves.new("hudtext", "FONT")
        cu.body = body
        cu.size = size * hh * 2
        cu.align_x = align
        cu.align_y = "TOP"
        ob = bpy.data.objects.new("hudtext", cu)
        ob.data.materials.append(mat_flat("hudtext", rgb))
        link(ob)
        return put(ob, u, v, 0.001)

    def rect(u0, v0, u1, v1, rgb, alpha, z=0.0):
        verts = [(u0 * hw, v0 * hh, 0), (u1 * hw, v0 * hh, 0), (u1 * hw, v1 * hh, 0), (u0 * hw, v1 * hh, 0)]
        me = bpy.data.meshes.new("hudrect")
        me.from_pydata(verts, [], [(0, 1, 2, 3)])
        ob = bpy.data.objects.new("hudrect", me)
        ob.data.materials.append(mat_flat("hudrect", rgb, alpha))
        link(ob)
        ob.parent = cam
        ob.visible_shadow = False
        ob.location = (0, 0, -dist + z)
        items.append(ob)
        return ob

    # title (top-left)
    title = args.title or EX.get("name", "")
    sub = f"map {EX['mapId']}  centre ({CX:.1f}, {CY:.1f}, {CZ:.2f})  radius {R:.0f} yd  -  {view_name}"
    if EX.get("floorGrid") and not args.no_floor_cells:
        sub += f"  -  {n_ledges} ledge edges, {n_gap} mesh/floor gaps (grid {EX.get('floorGridStep', 0):g} yd)"
    rect(-1, 1, 1, 0.83, (0, 0, 0), 0.65)
    text(title, -0.98, 0.985, 0.040)
    text(sub, -0.98, 0.91, 0.022, (0.8, 0.85, 0.9))
    if danger_note:
        text(danger_note, -0.98, 0.865, 0.018, (0.85, 0.7, 1.0))

    # legend (right column)
    lu, lv = 0.52, 0.79
    rows = []
    rows.append(("Navmesh height (z, abs)", None))
    for z, c in RAMP[::-1]:
        zz = CZ + z
        if RAMP[0][0] <= z <= RAMP[-1][0]:
            rows.append((f"{zz:7.1f}  ({z:+.1f})", c))
    rows.append(("dark bands = 0.5 yd contours", None))
    rows.append(("magenta = navmesh boundary edge", (1.0, 0.15, 0.75)))
    rows.append(("grey glass = VMAP walls", (0.75, 0.8, 0.9)))
    if args.danger_radius > 0:
        rows.append((f"patrol danger: <{args.danger_radius:g} yd of any sample", DANGER_COLOR))
        rows.append(("patrol samples (observed)", (1.0, 0.35, 0.1)))
    if EX.get("floorGrid") and not args.no_floor_cells:
        rows.append((f"physical ledge >{LEDGE:.1f} yd (sampler)", LEDGE_COLOR))
        rows.append((f"physical floor >{GAP:.1f} yd below mesh (cell)", BELOW_COLOR))
        rows.append((f"physical floor >{GAP:.1f} yd above mesh", ABOVE_COLOR))
    rows.append(("route verified (strict)", ROUTE_COLORS["verified"]))
    rows.append(("route only via fallback", ROUTE_COLORS["fallback"]))
    rows.append(("route refused (dashed)", ROUTE_COLORS["refused"]))
    rows.append(("Detour funnel", ROUTE_COLORS["funnel"]))
    if reasons:
        rows.append(("Points: big=self, ringed=requested", None))
        for r_ in reasons[:14]:
            rows.append((f"{r_[:40]} ({reason_count[r_]})", reason_color[r_]))
    if OV.get("creatures"):
        rows.append(("creature / aggro disc / patrol", (0.9, 0.05, 0.05)))
    step = min(0.047, 1.52 / max(len(rows), 1)); fs = step * 0.38
    rect(lu - 0.02, lv + 0.02, 1.0, lv - step * len(rows) - 0.01, (0, 0, 0), 0.6)
    for k, (label, col) in enumerate(rows):
        v = lv - k * step
        if col is not None:
            rect(lu, v - step * 0.13, lu + 0.03, v - step * 0.68, col, 1.0, 0.0005)
            text(label, lu + 0.045, v, fs)
        else:
            text(label, lu, v, fs, (0.85, 0.85, 0.6))

    # routes footer (bottom)
    if route_lines:
        n = min(len(route_lines), 7)
        rect(-1, -1, 1, -1 + 0.012 + n * 0.042, (0, 0, 0), 0.65)
        for k, (state, name, err, r) in enumerate(route_lines[:n]):
            st = r["start"]
            g = r["goal"]
            msg = f"[{state}] {name[:52]}  ({st['x']:.1f},{st['y']:.1f},{st['z']:.2f})->({g['x']:.1f},{g['y']:.1f},{g['z']:.2f})  {err[:120]}"
            text(msg, -0.985, -1 + 0.012 + (n - k) * 0.042, 0.017, ROUTE_COLORS[state])
    return items


# ---------------------------------------------------------------- cameras
def look_at(ob, target):
    d = Vector(target) - ob.location
    ob.rotation_euler = d.to_track_quat("-Z", "Y").to_euler()


def compass(b):
    names = ["N", "NW", "W", "SW", "S", "SE", "E", "NE"]
    return f"{names[int(((b % 360) + 22.5) // 45) % 8]} (bearing {b:.0f})"


def render(view):
    cam_data = bpy.data.cameras.new(view)
    cam = bpy.data.objects.new(view, cam_data)
    link(cam)
    scene.camera = cam
    aspect = args.width / args.height
    if view == "top":
        cam_data.type = "ORTHO"
        cam_data.ortho_scale = 2 * R * aspect * 1.25
        nav_top = max((v[2] for v in verts), default=0.0)
        cam.location = (R * 0.3, -R * 0.05, max(args.ceiling, nav_top + 3))
        cam.rotation_euler = (0, 0, 0)
        cam_data.clip_start = 0.001
        cam_data.clip_end = 400
        name = "top-down (north up)"
    elif view == "detail":
        cam_data.type = "PERSP"
        cam_data.lens = 30
        cam_data.clip_start = 0.05
        cam_data.clip_end = 1000
        az, el = math.radians(args.azimuth), math.radians(max(args.elevation, 40))
        dirb = Vector((-math.sin(az), math.cos(az), 0))
        dist = DR * 2.3
        f = Vector(FOCUS)
        cam.location = f + dirb * (dist * math.cos(el)) + Vector((0, 0, dist * math.sin(el)))
        look_at(cam, f)
        wf = (f[1] + CX, -f[0] + CY, f[2] + CZ)
        name = f"detail at ({wf[0]:.1f}, {wf[1]:.1f}, {wf[2]:.2f}) +-{DR:.0f} yd, from {compass(args.azimuth)}"
    else:
        cam_data.type = "PERSP"
        cam_data.lens = 30
        cam_data.clip_start = 0.05
        cam_data.clip_end = 1000
        az = math.radians(args.azimuth)
        el = math.radians(args.elevation)
        # compass bearing -> WoW direction (cos=+x north, sin=+y west) -> Blender
        wx, wy = math.cos(az), math.sin(az)
        dirb = Vector((-wy, wx, 0))
        dist = R * 2.0
        cam.location = dirb * (dist * math.cos(el)) + Vector((0, 0, dist * math.sin(el)))
        look_at(cam, (0, 0, -2))
        name = f"oblique from {compass(args.azimuth)}, {args.elevation:.0f} deg up"
    detail = view == "detail"
    for ob in label_objs + detail_only[3:]:
        ob.rotation_euler = cam.rotation_euler.copy()
    for ob in label_objs:
        k = min(1.0, max(DR / R * 1.6, 0.25)) if detail else 1.0
        ob.scale = (k, k, k)
    for ob in detail_only:
        ob.hide_render = not detail
    for ob in overview_only:
        ob.hide_render = detail
    items = hud_build(cam, name)
    scene.render.filepath = f"{args.out_prefix}-{view}.png"
    bpy.ops.render.render(write_still=True)
    print("wrote", scene.render.filepath)
    for ob in items:
        bpy.data.objects.remove(ob, do_unlink=True)


for v in args.views.split(","):
    render(v.strip())
