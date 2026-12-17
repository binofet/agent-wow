"""Death-risk prediction from a single observation (WSG, level 19).

Offline analysis for the WSG death-risk question: can a small network predict,
from one body observation, that the body dies within 10 s, well enough to be
worth giving Lua as an observation?  Trained on reconstructed observer rows,
evaluated with whole matches held out (never random rows).

Reuse notes
-----------
``features.History`` and the known-flag / fraction normalisation conventions
from ``features.py`` are reused.  ``model.py``'s ``ButtonTarget`` is
behaviour-cloning specific (a button head and a target head) and does not fit
a single death-risk logit, so the binary head here is a compact MLP in the
same style rather than a direct reuse (documented in REPORT.md).

Data notes (verified against the reconstructed rows)
----------------------------------------------------
* The recordings carry **no** faction, team, ``hostile`` or unit
  selection-target field (docs/policy-interface.md: "no player's selection
  field changed after creation"; a scan of every reconstructed segment found
  zero bare ``units.N.target`` values).  Hostility is therefore DERIVED from
  race: Alliance {1,3,4,7,11}, Horde {2,5,6,8,10}.  "Who is targeting the
  body" is unavailable; a unit casting with ``casting.target == 0`` (the
  body's slot) is used as the threat proxy.
* ``tick`` is wall-clock based (``t_ms / tick_ms``), so a 40-tick window is
  10 s even across ``gap`` records.
* Rows live under ``rows/<profile>-<capture>-<guid>/<episode>/seg-*.ndjson.gz``;
  each episode is one observer view session.  Death/revive are ``signal``
  records with a tick (no unix_ms); a death's unix time is
  ``episode started_unix_ms + tick * tick_ms``.
"""
from __future__ import annotations

import argparse
import glob
import json
import math
import os
import sys
from collections import Counter, defaultdict

import torch
from torch import nn

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import rows as rowfile  # noqa: E402
from features import History  # noqa: E402  (sibling module)

# Increment when label or feature semantics change, even if tensor width does not.
DATASET_VERSION = 2  # contiguous visibility, causal race and history features
TICK_MS = 250
WINDOW_TICKS = 40          # 10 s warning window
VIEW_YARDS = 100           # policyrec --view-yards default; rows beyond are unreliable
ALLIANCE_RACES = frozenset({1, 3, 4, 7, 11})
# Race 9 (Goblin) is commented out of AzerothCore 3.3.5a's Races enum and is
# not playable there; the playable Horde races are Orc/Undead/Tauren/Troll/Blood
# Elf.  Keeping 9 out avoids deriving a faction for a race that cannot appear.
HORDE_RACES = frozenset({2, 5, 6, 8, 10})

PLAYER_KINDS = ("party", "player")


# --------------------------------------------------------------------------- #
# faction / hostility
# --------------------------------------------------------------------------- #
def race_faction(race):
    """'A', 'H', or None for a missing/unknown race id."""
    if race is None:
        return None
    try:
        race = int(race)
    except (TypeError, ValueError):
        return None
    if race in ALLIANCE_RACES:
        return "A"
    if race in HORDE_RACES:
        return "H"
    return None


def body_faction(rows):
    """Majority-vote faction of a body from its own self.race values."""
    votes = Counter()
    for row in rows:
        f = race_faction((row.get("obs", {}).get("self") or {}).get("race"))
        if f:
            votes[f] += 1
    if not votes:
        return None
    return votes.most_common(1)[0][0]


# --------------------------------------------------------------------------- #
# small normalisation helpers (same conventions as features.py)
# --------------------------------------------------------------------------- #
def _frac(unit, value, maximum):
    v, m = unit.get(value), unit.get(maximum)
    if v is None or not m:
        return 0.0, 0.0
    return min(1.0, v / m), 1.0


def _change(now, known, earlier):
    if not known or earlier is None:
        return 0.0, 0.0
    return max(-1.0, min(1.0, now - earlier)), 1.0


def _flag(value):
    return 1.0 if value else 0.0


# --------------------------------------------------------------------------- #
# episode reading + labelling
# --------------------------------------------------------------------------- #
def read_episode(episode_dir):
    """Return (header, rows, signals) for one episode directory.

    rows: list of t=row dicts in tick order.  signals: list of t=signal dicts.
    """
    header, rows, signals = {}, [], []
    for rec in rowfile.records(episode_dir):
        t = rec["t"]
        if t == "header" and not header:
            header = rec
            if header.get("tick_ms") != TICK_MS:
                raise ValueError(f"expected {TICK_MS} ms reconstructed ticks")
        elif t == "row":
            rows.append(rec)
        elif t == "signal":
            signals.append(rec)
    rows.sort(key=lambda r: r.get("tick", 0))
    return header, rows, signals


def iter_episode_dirs(body_dir):
    """Yield gzip and zstd recording directories under this body."""
    yield from rowfile.episodes(body_dir)


def parse_body_dir(body_dir):
    """Parse a rows/<profile>-<capturestem>-<guid> dir name.

    Returns (profile, capture_filename, guid) or None if it does not match.
    """
    name = os.path.basename(body_dir.rstrip("/"))
    parts = name.split("-")
    if len(parts) < 4:
        return None
    profile = parts[0]
    guid = parts[-1]
    stem = "-".join(parts[1:-1])  # observer-MMDD-HHMMSS
    if not stem.startswith("observer-"):
        return None
    return profile, stem + ".ndjson", guid


def label_episode(rows, signals, window=WINDOW_TICKS):
    """Label each alive row: 1 if a death signal falls in (tick, tick+window].

    Require continuous observation up to death or the end of the window.
    A death signal after a visibility gap dates rediscovery, not death.
    Return a list of (row, label, death_tick_or_None).
    """
    death_ticks = {s["tick"] for s in signals if s.get("kind") == "death"
                   and s.get("slot", 0) == 0 and s.get("tick") is not None}
    end = following = next_death = None
    out = []
    for row in reversed(rows):
        tick = row["tick"]
        if following != tick + 1:
            end, next_death = tick, None
        following = tick
        alive = (row.get("obs", {}).get("self") or {}).get("alive")
        if alive is None:
            following = None
            continue
        if alive and next_death is not None and next_death <= tick + window:
            out.append((row, 1, next_death))
        elif alive and tick + window <= end:
            out.append((row, 0, None))
        if tick in death_ticks:
            next_death = tick
    return out[::-1]


# --------------------------------------------------------------------------- #
# features
# --------------------------------------------------------------------------- #
FEATURE_BASE_NAMES = [
    "hp_frac", "hp_known", "power_frac", "power_known", "in_combat",
    "hp_d1_change", "hp_d1_known", "hp_d4_change", "hp_d4_known",
    "power_d1_change", "power_d4_change",
    "n_units", "n_near_10", "n_near_25", "n_near_40",
    "min_dist_norm", "min_dist_known",
    "n_hostile_10", "n_hostile_25",
    "min_hostile_dist_norm", "min_hostile_dist_known",
    "n_hostile_combat_25", "n_hostile_casting_body", "hostile_casting_flag",
    "n_friendly_10", "min_hostile_hp_frac", "min_hostile_hp_known",
]


def feature_names(class_vocab):
    """Human-readable names matching extract_features' output order."""
    names = FEATURE_BASE_NAMES[:5]
    names += ["class_%s" % c for c in class_vocab]
    names += FEATURE_BASE_NAMES[5:]
    return names


def extract_features_base(row, faction, hist):
    """Base feature vector for one row, WITHOUT the class one-hot.

    Returns (base, threat_flag, cls):
      base: list of len(FEATURE_BASE_NAMES) floats in FEATURE_BASE_NAMES order
            with the class columns omitted, i.e. BASE[:5] + BASE[5:].
      threat_flag: bool — a hostile casting at the body, or a hostile within
            10 yards while the body is in combat.
      cls: the body's class id (or None).
    """
    obs = row.get("obs", {})
    self_obs = obs.get("self") or {}
    units = obs.get("units") or []

    hp, hp_known = _frac(self_obs, "hp", "hp_max")
    power, power_known = _frac(self_obs, "power", "power_max")
    in_combat = _flag(self_obs.get("in_combat"))
    tick = row.get("tick", 0)

    # lag features via History
    casting = bool(self_obs.get("casting"))
    health_now = {0: hp} if hp_known else {}
    view = hist.advance(tick, power if power_known else None, casting, health_now)
    d1 = view.get("d1")
    d4 = view.get("d4")
    # History stores (power, health_dict) per tick; health_dict maps slot->hp.
    # The body is slot 0, so its own hp change reads d1[1].get(0).
    hp_d1 = _change(hp, hp_known, d1[1].get(0)) if d1 else (0.0, 0.0)
    hp_d4 = _change(hp, hp_known, d4[1].get(0)) if d4 else (0.0, 0.0)
    pw_d1 = _change(power, power_known, d1[0]) if d1 else (0.0, 0.0)
    pw_d4 = _change(power, power_known, d4[0]) if d4 else (0.0, 0.0)

    cls = self_obs.get("class")

    # unit aggregates (players only, within VIEW_YARDS, dist known)
    n_units = n_near10 = n_near25 = n_near40 = 0
    n_host10 = n_host25 = n_host_combat25 = n_host_cast = n_friendly10 = 0
    min_dist = min_host_dist = None
    min_host_hp = None
    for u in units:
        if u.get("kind") not in PLAYER_KINDS:
            continue
        dist = u.get("dist")
        if dist is None:
            continue
        n_units += 1
        if dist <= 10:
            n_near10 += 1
        if dist <= 25:
            n_near25 += 1
        if dist <= 40:
            n_near40 += 1
        min_dist = dist if min_dist is None else min(min_dist, dist)
        u_faction = race_faction(u.get("race"))
        hostile = faction is not None and u_faction is not None and u_faction != faction
        if hostile:
            if dist <= 10:
                n_host10 += 1
            if dist <= 25:
                n_host25 += 1
            if u.get("in_combat"):
                if dist <= 25:
                    n_host_combat25 += 1
            cast = u.get("casting") or {}
            if isinstance(cast, dict) and cast.get("target") == 0:
                n_host_cast += 1
            min_host_dist = dist if min_host_dist is None else min(min_host_dist, dist)
            uhp, uhp_known = _frac(u, "hp", "hp_max")
            if uhp_known:
                min_host_hp = uhp if min_host_hp is None else min(min_host_hp, uhp)
        elif faction is not None and u_faction == faction and dist <= 10:
            n_friendly10 += 1

    hostile_casting_flag = _flag(n_host_cast > 0)
    threat_flag = bool(n_host_cast > 0 or (n_host10 > 0 and self_obs.get("in_combat")))

    base = (
        [hp, hp_known, power, power_known, in_combat]
        + [hp_d1[0], hp_d1[1], hp_d4[0], hp_d4[1], pw_d1[0], pw_d4[0],
           float(min(n_units, 32)) / 32.0,
           float(min(n_near10, 16)) / 16.0,
           float(min(n_near25, 16)) / 16.0,
           float(min(n_near40, 16)) / 16.0,
           # A missing distance encodes as "far away" (1.0), not "right on top
           # of us" (0.0); the *_known flag says whether anything was actually
           # observed in view.  Same for the hostile-hp fraction: no hostile in
           # view encodes as 1.0 ("nothing wounded"), not 0.0 ("hostile at 0 hp").
           1.0 if min_dist is None else min(min_dist, VIEW_YARDS) / VIEW_YARDS,
           1.0 if min_dist is not None else 0.0,
           float(min(n_host10, 8)) / 8.0,
           float(min(n_host25, 8)) / 8.0,
           1.0 if min_host_dist is None else min(min_host_dist, VIEW_YARDS) / VIEW_YARDS,
           1.0 if min_host_dist is not None else 0.0,
           float(min(n_host_combat25, 8)) / 8.0,
           float(min(n_host_cast, 4)) / 4.0,
           hostile_casting_flag,
           float(min(n_friendly10, 8)) / 8.0,
           1.0 if min_host_hp is None else min_host_hp,
           1.0 if min_host_hp is not None else 0.0]
    )
    return base, threat_flag, cls


def extract_features(row, faction, hist, class_vocab):
    """Fixed-width feature vector for one row.  Returns (vector, threat_flag).

    faction: the body's derived faction ('A'/'H') used to mark hostiles.
    hist: a features.History for this episode (lag features).
    class_vocab: list of class ids; one-hot over it (unseen class -> all zero).
    """
    base, threat_flag, cls = extract_features_base(row, faction, hist)
    one_hot = [0.0] * len(class_vocab)
    if cls in class_vocab:
        one_hot[class_vocab.index(cls)] = 1.0
    vec = base[:5] + one_hot + base[5:]
    return vec, threat_flag


def feature_width(class_vocab):
    """Width of one feature vector; kept consistent with feature_names()."""
    return len(feature_names(class_vocab))


# --------------------------------------------------------------------------- #
# dataset build
# --------------------------------------------------------------------------- #
def build_dataset(rows_root, plan_path, view_yards=VIEW_YARDS):
    """Build the labelled feature dataset over every reconstructed body.

    Groups are mapped by (profile, capture): the same guid can appear in
    several matches, but a capture belongs to exactly one group.  Each body's
    race-derived faction is validated against its profile prefix (wsga->A,
    wsgh->H) and the agreement rate is reported.  Processes bodies one at a
    time to stay within the 24GB cgroup memory limit.  Returns a dict with
    tensors + metadata (saved by the CLI with torch.save).
    """
    with open(plan_path) as fh:
        plan = json.load(fh)
    capture_group = {}
    for group in plan.get("groups", []):
        gid = group.get("gid")
        for cap in group.get("captures", []):
            key = (cap.get("profile"), cap.get("capture"))
            if not gid or capture_group.setdefault(key, gid) != gid:
                raise ValueError(f"missing or conflicting match for capture {key}")

    # Single pass: extract base features (no one-hot yet) and collect the class
    # vocabulary as we go.  The one-hot columns are inserted vectorised after the
    # pass, so every row is parsed exactly once (no separate vocab sweep).
    base_vecs, classes, labels, threats = [], [], [], []
    meta = []
    stats = Counter()
    faction_ok = faction_bad = 0
    faction_mismatches = []
    body_list = sorted(glob.glob(os.path.join(rows_root, "*")))
    n_bodies = len(body_list)
    for bi, body_dir in enumerate(body_list):
        if not os.path.isdir(body_dir):
            continue
        if (bi + 1) % 20 == 0 or bi == 0:
            print(f"  [build] body {bi+1}/{n_bodies}  rows_so_far={len(base_vecs)}  "
                  f"pos={stats['positives']}  dropped={stats['dropped_observer_dist']}",
                  flush=True)
        parsed = parse_body_dir(body_dir)
        if parsed:
            profile, capture, guid = parsed
            group = capture_group.get((profile, capture))
            profile_faction = "A" if profile.startswith("wsga") else ("H" if profile.startswith("wsgh") else None)
        else:
            guid = os.path.basename(body_dir).split("-")[-1]
            group = None
            profile_faction = None

        if group is None:
            raise ValueError(f"body has no match in plan: {os.path.basename(body_dir)}")
        # Read this body's episodes once (cached for faction + features).
        body_episodes = []
        all_rows = []
        for episode_dir in sorted(iter_episode_dirs(body_dir)):
            header, rows, signals = read_episode(episode_dir)
            if not rows:
                continue
            body_episodes.append((header, rows, signals))
            all_rows.extend(rows)

        # Faction cross-check (informational, not a validation gate): a body's
        # current observed race drives hostility in extract_features.  A body
        # whose race-derived faction disagrees with its profile prefix (wsga->A,
        # wsgh->H) does NOT have its faction or its rows invalidated; the
        # agreement rate is reported as a data-quality observation only.
        faction = body_faction(all_rows)
        if profile_faction is not None and faction is not None:
            if faction == profile_faction:
                faction_ok += 1
            else:
                faction_bad += 1
                if len(faction_mismatches) < 20:
                    faction_mismatches.append({"body_dir": os.path.basename(body_dir),
                                               "profile_faction": profile_faction,
                                               "race_faction": faction})

        # Feature extraction from the cached rows.
        for header, rows, signals in body_episodes:
            started = header.get("started_unix_ms", 0)
            hist = History()
            by_tick = {r["tick"]: (y, dt) for r, y, dt in label_episode(rows, signals)}
            for row in rows:
                od = (row.get("obs", {}).get("known") or {}).get("observer_dist")
                if od is not None and od > view_yards:
                    stats["dropped_observer_dist"] += 1
                    continue
                # No future race or label availability may influence lag features.
                current = race_faction(row["obs"]["self"].get("race"))
                base, threat, cls = extract_features_base(row, current, hist)
                if row["tick"] not in by_tick:
                    continue
                label, death_tick = by_tick[row["tick"]]
                base_vecs.append(base)
                classes.append(cls)
                labels.append(label)
                threats.append(threat)
                death_unix = None
                if death_tick is not None:
                    death_unix = started + death_tick * TICK_MS
                warning = (death_tick - row.get("tick", 0)) if death_tick is not None else None
                meta.append({"group": group, "class": cls, "body_guid": guid,
                             "death_unix_ms": death_unix, "warning_ticks": warning,
                             "hp_frac": base[0], "tick": row.get("tick", 0)})
                stats["positives" if label else "negatives"] += 1
            stats["episodes"] += 1

        # Free this body's rows before the next one.
        del body_episodes, all_rows

    # Assemble the class one-hot columns vectorised (single pass over rows done).
    class_vocab = sorted({c for c in classes if c is not None})
    n = len(base_vecs)
    if n == 0:
        base_tensor = torch.zeros(0, len(FEATURE_BASE_NAMES), dtype=torch.float32)
        features = base_tensor
    else:
        base_tensor = torch.tensor(base_vecs, dtype=torch.float32)
        if class_vocab:
            cls_t = torch.tensor([-1 if c is None else c for c in classes])
            one_hot = torch.zeros(n, len(class_vocab), dtype=torch.float32)
            for j, cv in enumerate(class_vocab):
                one_hot[cls_t == cv, j] = 1.0
            features = torch.cat([base_tensor[:, :5], one_hot, base_tensor[:, 5:]], dim=1)
        else:
            features = base_tensor

    return {
        "dataset_version": DATASET_VERSION,
        "features": features,
        "labels": torch.tensor(labels, dtype=torch.float32),
        "threats": torch.tensor([1.0 if t else 0.0 for t in threats], dtype=torch.float32),
        "meta": meta,
        "class_vocab": class_vocab,
        "feature_width": feature_width(class_vocab),
        "stats": dict(stats),
        "faction_check": {"ok": faction_ok, "bad": faction_bad,
                          "mismatches": faction_mismatches},
    }


# --------------------------------------------------------------------------- #
# model
# --------------------------------------------------------------------------- #
class DeathRisk(nn.Module):
    """Compact binary MLP over the fixed-width feature vector."""

    def __init__(self, width, hidden=64):
        super().__init__()
        self.net = nn.Sequential(
            nn.Linear(width, hidden), nn.ReLU(),
            nn.Linear(hidden, hidden), nn.ReLU(),
            nn.Linear(hidden, 1),
        )

    def forward(self, x):
        return self.net(x).squeeze(-1)


# --------------------------------------------------------------------------- #
# metrics
# --------------------------------------------------------------------------- #
def average_precision(scores, labels):
    """Area under the precision-recall curve; tied-score groups score together.

    Rows with equal scores form one tie group whose positives and negatives are
    counted at once, so AP does not depend on the input order of tied rows.
    This matters because the health baselines produce large tie groups (many
    rows share a health fraction, and the no-threat block is all -1e9).  For
    all-distinct scores this reduces to the standard step-interpolated AP.
    """
    n_pos = sum(1 for y in labels if y > 0.5)
    if n_pos == 0:
        return 0.0
    order = sorted(range(len(scores)), key=lambda i: -scores[i])
    ap = 0.0
    tp = fp = 0
    prev_recall = 0.0
    i = 0
    n = len(order)
    while i < n:
        s = scores[order[i]]
        if not math.isfinite(s):
            raise ValueError("non-finite detector score")
        j = i + 1
        while j < n and scores[order[j]] == s:
            j += 1
        group_tp = sum(1 for k in order[i:j] if labels[k] > 0.5)
        tp += group_tp
        fp += (j - i) - group_tp
        precision = tp / (tp + fp) if (tp + fp) else 0.0
        recall = tp / n_pos
        ap += (recall - prev_recall) * precision
        prev_recall = recall
        i = j
    return ap


def precision_at_recall(scores, labels, target_recall=0.5):
    """Precision at the operating point where recall first reaches target.

    Returns (precision, threshold).  If recall never reaches target, returns
    (0.0, None).
    """
    order = sorted(range(len(scores)), key=lambda i: -scores[i])
    n_pos = sum(1 for i in order if labels[i] > 0.5)
    if n_pos == 0:
        return 0.0, None
    tp = fp = 0
    for k, i in enumerate(order):
        if labels[i] > 0.5:
            tp += 1
        else:
            fp += 1
        # A threshold includes every tied score, regardless of row order.
        if k + 1 < len(order) and scores[order[k + 1]] == scores[i]:
            continue
        recall = tp / n_pos
        if recall >= target_recall:
            precision = tp / (tp + fp) if (tp + fp) else 0.0
            return precision, scores[i]
    return 0.0, None


def median_warning(meta, flags):
    """Median warning time (seconds) over flagged positive rows."""
    warns = []
    for m, f in zip(meta, flags):
        if f and m["warning_ticks"] is not None:
            warns.append(m["warning_ticks"] * TICK_MS / 1000.0)
    if not warns:
        return None
    warns.sort()
    n = len(warns)
    mid = n // 2
    return warns[mid] if n % 2 else 0.5 * (warns[mid - 1] + warns[mid])


# --------------------------------------------------------------------------- #
# training + evaluation
# --------------------------------------------------------------------------- #
def train_model(features, labels, train_mask, width, hidden=64, epochs=30, lr=1e-3,
                batch=256, seed=0, pos_weight=None, val_mask=None, log=None,
                log_every=1):
    """Train the death-risk MLP.

    Training used to be silent for all `epochs` iterations.  When a `log`
    callback is supplied, each epoch reports its mean loss and — if `val_mask`
    is given — the validation AP at that epoch, so progress (or stagnation) is
    visible without a separate experiment.  Validation AP is for visibility
    only: no early stopping or model selection uses it, so the held-out
    evaluation in run_train_eval stays honest.
    """
    torch.manual_seed(seed)
    model = DeathRisk(width, hidden)
    X, y = features[train_mask], labels[train_mask]
    if pos_weight is None:
        n_pos = y.sum().item()
        n_neg = (1 - y).sum().item()
        pos_weight = torch.tensor([n_neg / n_pos]) if n_pos > 0 else torch.tensor([1.0])
    opt = torch.optim.Adam(model.parameters(), lr=lr)
    loss_fn = nn.BCEWithLogitsLoss(pos_weight=pos_weight)
    n = X.shape[0]
    val_X = features[val_mask] if val_mask is not None else None
    val_y = ([labels[i].item() for i in range(len(labels)) if val_mask[i]]
             if val_mask is not None else None)
    model.train()
    for epoch in range(epochs):
        perm = torch.randperm(n)
        epoch_loss = 0.0
        n_batches = 0
        for start in range(0, n, batch):
            idx = perm[start:start + batch]
            opt.zero_grad()
            loss = loss_fn(model(X[idx]), y[idx])
            loss.backward()
            opt.step()
            epoch_loss += loss.item()
            n_batches += 1
        if log is not None and (epoch + 1) % log_every == 0:
            msg = (f"  [train] epoch {epoch+1}/{epochs}  "
                   f"loss={epoch_loss / max(n_batches, 1):.4f}")
            if val_X is not None:
                model.eval()
                with torch.no_grad():
                    vs = model(val_X).tolist()
                vap = average_precision(vs, val_y) if (val_y and max(val_y) > 0.5) else 0.0
                msg += f"  val_ap={vap:.4f}"
                model.train()
            log(msg)
    model.eval()
    return model


def score_model(model, features):
    with torch.no_grad():
        return model(features).tolist()


def evaluate_detector(scores, labels, meta, flags=None):
    """AP, precision@50%R, median warning for one detector.

    When flags are not supplied the model is flagged at its own 50%-recall
    threshold (the score at which precision_at_recall reaches the target), so
    the median warning time is comparable to the health baselines, which are
    also flagged at their 50%-recall operating point.  Flagging at a raw
    logit cutoff of 0.5 is not comparable: the logit is not a calibrated
    probability, so 0.5 is an arbitrary operating point.
    """
    ap = average_precision(scores, labels) if max(labels) > 0.5 else 0.0
    p50, thr = precision_at_recall(scores, labels, 0.5)
    if flags is None:
        flags = [s >= thr for s in scores] if thr is not None else [False] * len(scores)
    warn = median_warning(meta, flags)
    return {"ap": ap, "precision_at_50r": p50, "threshold": thr, "median_warning_s": warn}


def baseline_health(hp_fracs, labels, meta):
    """Baseline 1: risk ranking = lowest health first (score = -hp_frac).

    AP and precision@50%R are read off that ranking; the health threshold X at
    the 50%-recall operating point and the median warning time there are
    reported as the concrete rule.
    """
    scores = [-h for h in hp_fracs]
    if max(labels) <= 0.5:
        return {"ap": 0.0, "precision_at_50r": 0.0, "best_x": None, "median_warning_s": None}
    ap = average_precision(scores, labels)
    p50, thr = precision_at_recall(scores, labels, 0.5)
    best_x = (-thr) if thr is not None else None
    flags = [h <= best_x for h in hp_fracs] if best_x is not None else [False] * len(hp_fracs)
    return {"ap": ap, "precision_at_50r": p50, "best_x": best_x,
            "median_warning_s": median_warning(meta, flags)}


def baseline_health_threat(hp_fracs, threats, labels, meta):
    """Baseline 2: 'health below X% AND at least one hostile targeting me'.

    The recordings carry no selection-target field, so 'hostile targeting me'
    is the documented proxy: a hostile casting at the body, or a hostile within
    10 yards while the body is in combat (see threat_flag in extract_features).
    Threat gates the ranking; health orders it (score = -hp_frac on threat
    rows, -inf otherwise).
    """
    scores = [(-h) if t else -1e9 for h, t in zip(hp_fracs, threats)]
    if max(labels) <= 0.5:
        return {"ap": 0.0, "precision_at_50r": 0.0, "best_x": None, "median_warning_s": None}
    ap = average_precision(scores, labels)
    p50, thr = precision_at_recall(scores, labels, 0.5)
    best_x = (-thr) if thr is not None else None
    # A gated rule cannot reach the target if it needs non-threat rows.
    if thr == -1e9:
        return {"ap": ap, "precision_at_50r": None, "best_x": None, "median_warning_s": None}
    flags = [(h <= best_x) and t for h, t in zip(hp_fracs, threats)] if best_x is not None else [False] * len(hp_fracs)
    return {"ap": ap, "precision_at_50r": p50, "best_x": best_x,
            "median_warning_s": median_warning(meta, flags)}


# --------------------------------------------------------------------------- #
# deaths.ndjson cross-check
# --------------------------------------------------------------------------- #
def derive_tz_offset(rows_root):
    """Derive the seconds to add to a capture-name clock to reach true UTC.

    Capture names carry a local wall clock (observer-MMDD-HHMMSS); the first
    episode's started_unix_ms is true UTC at capture start.  For each body dir,
    offset = started_unix - name_parsed_as_utc.  Returns (median, n, stdev) or
    (None, 0, None).  A positive offset means the local clock lags UTC
    (e.g. +25200 => local = UTC-7).  A small stdev means the offset is reliable.
    """
    import calendar
    import statistics
    from datetime import datetime
    offsets = []
    for body_dir in sorted(glob.glob(os.path.join(rows_root, "*"))):
        if not os.path.isdir(body_dir):
            continue
        parsed = parse_body_dir(body_dir)
        if not parsed:
            continue
        _profile, capture, _guid = parsed
        stem = capture[:-len(".ndjson")] if capture.endswith(".ndjson") else capture
        parts = stem.split("-")  # [observer, MMDD, HHMMSS]
        if len(parts) != 3:
            continue
        mmdd, hhmmss = parts[1], parts[2]
        try:
            name_naive = datetime(2026, int(mmdd[:2]), int(mmdd[2:]),
                                  int(hhmmss[:2]), int(hhmmss[2:4]), int(hhmmss[4:]))
        except ValueError:
            continue
        name_utc_epoch = calendar.timegm(name_naive.timetuple())
        eps = sorted(iter_episode_dirs(body_dir))
        if not eps:
            continue
        header, _rows, _sg = read_episode(eps[0])
        if header.get("started_unix_ms"):
            offsets.append(header["started_unix_ms"] / 1000.0 - name_utc_epoch)
    if not offsets:
        return None, 0, None
    return statistics.median(offsets), len(offsets), statistics.pstdev(offsets)


def _local_hms(unix_ms, tz_offset):
    """Format a UTC unix-ms time as local HH:MM:SS using tz_offset seconds."""
    from datetime import datetime, timezone
    local_s = unix_ms / 1000.0 - tz_offset
    dt = datetime.fromtimestamp(local_s, tz=timezone.utc)
    return dt.hour * 3600 + dt.minute * 60 + dt.second


def cross_check_deaths(dataset, plan_path, deaths_path, tz_offset, proximity_s=120):
    """Match body death signals against deaths.ndjson by name + time proximity.

    For each death signal in the dataset, look for a deaths.ndjson entry with
    the same character name within +/- proximity_s seconds of the death's local
    wall clock.  Returns summary counts and the mismatch rate.  tz_offset=None
    or an empty deaths file makes the cross-check unavailable (reported as such).
    """
    from collections import defaultdict as _dd
    if tz_offset is None:
        return {"available": False, "reason": "timezone offset could not be derived"}
    deaths = []
    with open(deaths_path) as fh:
        for line in fh:
            line = line.strip()
            if line:
                deaths.append(json.loads(line))
    if not deaths:
        return {"available": False, "reason": "deaths.ndjson empty"}

    # name -> list of local second-of-day timestamps
    by_name = _dd(list)
    for d in deaths:
        at = d.get("at")
        name = d.get("name")
        if not at or not name:
            continue
        try:
            h, m, s = (int(x) for x in at.split(":"))
        except ValueError:
            continue
        by_name[name].append(h * 3600 + m * 60 + s)

    # Body identifiers are local to a match and can name another player later.
    guid_name = {}
    with open(plan_path) as fh:
        plan = json.load(fh)
    for group in plan.get("groups", []):
        for b in group.get("bodies", []):
            guid_name[group.get("gid"), str(b.get("guid"))] = b.get("name")

    total = matched = 0
    named_deaths = unnamed_deaths = 0
    unmatched_bodies = set()
    unmatched_deltas = []  # best |delta| seconds for each unmatched NAMED death
    # de-duplicate deaths per body (each positive row maps to its death)
    seen = set()
    for m in dataset["meta"]:
        du = m.get("death_unix_ms")
        if du is None:
            continue
        body = (m.get("group"), str(m["body_guid"]))
        key = (body, du)
        if key in seen:
            continue
        seen.add(key)
        total += 1
        name = guid_name.get(body)
        if not name:
            # Unnamed bodies can never be matched to deaths.ndjson by name;
            # counting them as mismatches would inflate the rate structurally.
            unnamed_deaths += 1
            continue
        named_deaths += 1
        local_sod = _local_hms(du, tz_offset)
        best = None
        for cand in by_name.get(name, []):
            d = abs(cand - local_sod)
            d = min(d, 86400 - d)  # handle midnight wrap
            if best is None or d < best:
                best = d
        if best is not None and best <= proximity_s:
            matched += 1
        else:
            unmatched_bodies.add(body)
            if best is not None:
                unmatched_deltas.append(best)
    mismatch = (total - matched) / total if total else 0.0
    named_mismatch = ((named_deaths - matched) / named_deaths
                      if named_deaths else 0.0)
    import statistics as _st
    median_delta = _st.median(unmatched_deltas) if unmatched_deltas else None
    return {"available": True, "total_body_deaths": total, "matched": matched,
            "unmatched": total - matched, "mismatch_rate": mismatch,
            "named_deaths": named_deaths, "unnamed_deaths": unnamed_deaths,
            "named_mismatch_rate": named_mismatch,
            "median_unmatched_delta_s": median_delta,
            "bodies_with_unmatched": len(unmatched_bodies),
            "proximity_s": proximity_s, "tz_offset_s": tz_offset}


# --------------------------------------------------------------------------- #
# CLI
# --------------------------------------------------------------------------- #
def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    sub = ap.add_subparsers(dest="cmd", required=True)

    b = sub.add_parser("build", help="build the labelled feature dataset")
    b.add_argument("--rows-root", required=True)
    b.add_argument("--plan", required=True)
    b.add_argument("--view-yards", type=float, default=VIEW_YARDS)
    b.add_argument("--out", required=True)

    t = sub.add_parser("train", help="train + evaluate on held-out matches")
    t.add_argument("--dataset", required=True)
    t.add_argument("--heldout-groups", nargs="*", default=None)
    t.add_argument("--out", required=True)
    t.add_argument("--report", required=True)

    s = sub.add_parser("sanity", help="health-only sanity run vs the health baseline")
    s.add_argument("--dataset", required=True)
    s.add_argument("--heldout-groups", nargs="*", default=None)
    s.add_argument("--report", required=True)
    s.add_argument("--tol", type=float, default=0.05)

    args = ap.parse_args(argv)

    if args.cmd == "build":
        ds = build_dataset(args.rows_root, args.plan, args.view_yards)
        torch.save(ds, args.out)
        print(json.dumps({"stats": ds["stats"], "feature_width": ds["feature_width"],
                          "class_vocab": ds["class_vocab"], "faction_check": ds["faction_check"],
                          "n_rows": int(ds["features"].shape[0])}, indent=2))
    elif args.cmd == "train":
        ds = torch.load(args.dataset, weights_only=True)
        report = run_train_eval(ds, args.heldout_groups, log=print)
        torch.save(report.pop("model_state"), args.out)
        with open(args.report, "w") as fh:
            json.dump(report, fh, indent=2, default=str)
        print(json.dumps(report, indent=2, default=str))
    elif args.cmd == "sanity":
        ds = torch.load(args.dataset, weights_only=True)
        res = health_only_sanity(ds, args.heldout_groups, tol=args.tol)
        with open(args.report, "w") as fh:
            json.dump(res, fh, indent=2, default=str)
        print(json.dumps(res, indent=2, default=str))


def match_split(ds, heldout_groups):
    """Both training and sanity checks need current, informative match splits."""
    if ds.get("dataset_version") != DATASET_VERSION:
        raise ValueError("outdated death-risk dataset semantics; rebuild the dataset")
    width = feature_width(ds["class_vocab"])
    if ds["feature_width"] != width or ds["features"].shape[1] != width:
        raise ValueError(f"expected feature_width {width}; rebuild the dataset")
    meta = ds["meta"]
    groups = {m.get("group") for m in meta}
    if not groups or None in groups or "" in groups:
        raise ValueError("every row needs a match group")
    heldout = {max(groups)} if heldout_groups is None else set(heldout_groups)
    if not heldout or not heldout < groups:
        raise ValueError("expected a nonempty proper subset of known match groups")
    train_mask = torch.tensor([m["group"] not in heldout for m in meta])
    held_mask = ~train_mask
    for name, mask in (("training", train_mask), ("held-out", held_mask)):
        labels = ds["labels"][mask]
        if not (labels == 0).any() or not (labels == 1).any():
            raise ValueError(f"inconclusive {name} split: need both positive and negative rows")
    return sorted(groups), heldout, train_mask, held_mask


def run_train_eval(ds, heldout_groups=None, log=None):
    features = ds["features"]
    labels = ds["labels"]
    meta = ds["meta"]
    width = ds["feature_width"]

    groups, heldout, train_mask, held_mask = match_split(ds, heldout_groups)

    n_train_pos = int(labels[train_mask].sum().item())
    n_held_pos = int(labels[held_mask].sum().item())

    model = train_model(features, labels, train_mask, width,
                        val_mask=held_mask, log=log)
    scores = score_model(model, features)

    held_scores = [scores[i] for i in range(len(scores)) if held_mask[i]]
    held_labels = [labels[i].item() for i in range(len(labels)) if held_mask[i]]
    held_meta = [meta[i] for i in range(len(meta)) if held_mask[i]]
    held_hp = [meta[i]["hp_frac"] for i in range(len(meta)) if held_mask[i]]
    held_threats = [ds["threats"][i].item() for i in range(len(meta)) if held_mask[i]]

    model_eval = evaluate_detector(held_scores, held_labels, held_meta)
    base1 = baseline_health(held_hp, held_labels, held_meta)
    base2 = baseline_health_threat(held_hp, held_threats, held_labels, held_meta)

    # per-class on held-out
    per_class = {}
    by_class = defaultdict(list)
    for i, m in enumerate(held_meta):
        by_class[m["class"]].append(i)
    for cls, idxs in sorted(by_class.items(), key=lambda kv: str(kv[0])):
        cs = [held_scores[i] for i in idxs]
        cl = [held_labels[i] for i in idxs]
        if sum(cl) < 3:
            continue  # too few positives to be meaningful
        per_class[str(cls)] = {
            "n": len(idxs), "n_pos": int(sum(cl)),
            "ap": average_precision(cs, cl),
            "precision_at_50r": precision_at_recall(cs, cl, 0.5)[0],
        }

    return {
        "model_state": model.state_dict(),
        "n_train_rows": int(train_mask.sum().item()),
        "n_held_rows": int(held_mask.sum().item()),
        "n_train_pos": n_train_pos,
        "n_held_pos": n_held_pos,
        "train_groups": [g for g in groups if g not in heldout],
        "heldout_groups": sorted(heldout),
        "model": model_eval,
        "baseline_health": base1,
        "baseline_health_threat": base2,
        "per_class": per_class,
        "feature_width": width,
        "class_vocab": ds["class_vocab"],
    }


def health_only_sanity(ds, heldout_groups=None, hidden=64, epochs=30, seed=0, tol=0.05):
    """Health-only sanity run against the health baseline.

    The full model has hp_frac as an input feature, so it can represent the
    health-only rule.  This trains a model on the two health columns alone
    (hp_frac, hp_known) and compares its held-out AP to baseline_health.  If
    the health-only model cannot reach the baseline within `tol`, the training
    pipeline (pos_weight, epochs, encoding) is failing and the full model's
    result says nothing about whether the extra features carry signal.
    """
    features = ds["features"]
    labels = ds["labels"]
    meta = ds["meta"]

    _, heldout, train_mask, held_mask = match_split(ds, heldout_groups)

    health = features[:, :2]  # hp_frac, hp_known
    model = train_model(health, labels, train_mask, width=2, hidden=hidden,
                        epochs=epochs, seed=seed)
    scores = score_model(model, health)

    held_scores = [scores[i] for i in range(len(scores)) if held_mask[i]]
    held_labels = [labels[i].item() for i in range(len(labels)) if held_mask[i]]
    held_meta = [meta[i] for i in range(len(meta)) if held_mask[i]]
    held_hp = [meta[i]["hp_frac"] for i in range(len(meta)) if held_mask[i]]

    model_ap = (average_precision(held_scores, held_labels)
                if (held_labels and max(held_labels) > 0.5) else 0.0)
    base = baseline_health(held_hp, held_labels, held_meta)
    return {
        "health_only_ap": model_ap,
        "health_baseline_ap": base["ap"],
        "delta": model_ap - base["ap"],
        "tol": tol,
        "passes": model_ap >= base["ap"] - tol,
        "n_held_rows": int(held_mask.sum().item()),
        "heldout_groups": sorted(heldout),
    }


if __name__ == "__main__":
    main()