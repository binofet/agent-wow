"""Behaviour cloning of one narrow decision: which button, and on which unit.

    python3 dev/policy_train/train_bc.py --rows <recordings root> --out <dir>

Trains on the earlier part of the recorded time and reports on the later part,
which the model never saw. The split is by time, not by row, because rows a
quarter of a second apart are nearly the same; a random split would leak.

The decision is narrow: each tick, press nothing or one of the buttons seen
often enough in training, and on which unit (the body, the players in view and
the nearest creatures). Movement is not predicted.

Reading the held-out figures (also written to metrics.json):

  all-rows accuracy       dominated by ticks with no press (about 98%), so it
                          is printed beside the always-nothing baseline
  press this exact tick   asks for the right quarter second
  press within 2 ticks    the fairer timing figure
  press at recorded rate  the same two, with the threshold lowered until the
                          model presses as often as the recording did
  press spaced            the same, when a press is followed by a short wait
                          (the rule serve_bc.py uses by default)
  which button / target   take the timing as given and score the choice,
                          each beside a baseline

These measure agreement with the recorded policy on states it produced. A
model that agrees often can still play badly once its own actions change what
it sees. Serve the checkpoint with serve_bc.py and attach a body in shadow
mode (char play --policy-act) for the next measurement.

Rows come from a live recording (char play --policy-record) or from an
observer capture (go run ./cmd/policyrec reconstruct ...).
"""
import argparse
import json
import os
import random
import re
import sys
import time

import numpy as np
import torch
from torch.nn import functional as F

sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))
import castlabels  # noqa: E402
import caststate  # noqa: E402
import features  # noqa: E402
import rows as rowfile  # noqa: E402
from model import ButtonTarget  # noqa: E402


# Definitive rejections whose presses accomplished nothing (task 2 labels):
# with --cast-labels they are trained as "press nothing" instead.
_CURATED_AWAY = (castlabels.REJECTED_CAST_IN_PROGRESS, castlabels.REJECTED_COOLDOWN, castlabels.REJECTED_OTHER)


def press_reference(row, buttons="all"):
    """True when this row's recorded press is one the server started.

    The common reference for comparing models that curate labels differently:
    held-out presses labelled `started` by castlabels — the same set for every
    model regardless of --cast-labels. A press with no outcome, an unknown
    outcome or a definitive rejection is not part of it.
    
    Under --buttons spells: only spell presses count (aux actions are not presses).
    """
    label = rowfile.button_label(row["act"])
    if label == "none":
        return False
    if buttons == "spells" and not label.startswith("spell:"):
        return False
    return castlabels.label_press(row) == castlabels.STARTED


def common_reference_scores(ref, raw_button, true_target, lowest, predicted_press,
                            spaced_press, press_choice, target_given_true, tick, episode):
    """Score one model's held-out predictions against the common reference.

    ref: the held-out rows whose recorded press is labelled `started`
    (press_reference) — identical for every model. raw_button: the UNCURATED
    button index of each held-out row, so a model trained with curated labels
    is still scored on what the recording actually pressed. All remaining
    arrays align positionally with the held-out rows. Returns the metric block
    written to metrics.json as "common_reference".
    """
    def share(a, b):
        return float(a) / float(b) if b else 0.0

    ref_tp = int((ref & predicted_press).sum())
    near_predicted, near_true = within(predicted_press, ref, tick, episode, 2)
    spaced_tp = int((ref & spaced_press).sum())
    spaced_near_predicted, spaced_near_true = within(spaced_press, ref, tick, episode, 2)
    ref_rows = np.flatnonzero(ref)
    targeted = ref_rows[true_target[ref_rows] >= 0]
    majority_raw = int(np.bincount(raw_button[ref_rows]).argmax()) if len(ref_rows) else 0
    majority_target = int(np.bincount(true_target[targeted]).argmax()) if len(targeted) else 0
    return {
        "definition": "held-out rows whose recorded press is labelled started by castlabels; "
                      "the same reference set for every model, curated or not",
        "presses": int(ref.sum()),
        "press_this_exact_tick": {"precision": round(share(ref_tp, predicted_press.sum()), 4),
                                  "recall": round(share(ref_tp, ref.sum()), 4),
                                  "predicted_presses": int(predicted_press.sum())},
        "press_within_2_ticks": {"precision": round(share(near_predicted, predicted_press.sum()), 4),
                                 "recall": round(share(near_true, ref.sum()), 4)},
        "press_spaced_within_2_ticks": {"precision": round(share(spaced_near_predicted, spaced_press.sum()), 4),
                                        "recall": round(share(spaced_near_true, ref.sum()), 4)},
        "press_spaced_exact_tick": {"precision": round(share(spaced_tp, spaced_press.sum()), 4),
                                    "recall": round(share(spaced_tp, ref.sum()), 4)},
        "which_button_given_a_press": {"accuracy": round(share((press_choice[ref_rows] == raw_button[ref_rows]).sum(), len(ref_rows)), 4),
                                       "baseline_most_frequent": round(share((raw_button[ref_rows] == majority_raw).sum(), len(ref_rows)), 4)},
        "which_target_given_the_button": {"rows": int(len(targeted)),
                                          "accuracy": round(share((target_given_true[targeted] == true_target[targeted]).sum(), len(targeted)), 4),
                                          "baseline_most_frequent_candidate": round(share((true_target[targeted] == majority_target).sum(), len(targeted)), 4),
                                          "baseline_most_hurt_player": round(share((lowest[targeted] == true_target[targeted]).sum(), len(targeted)), 4)},
    }


ROW_TIME = re.compile(rb'"unix_ms":(\d+)')
AURA = re.compile(rb'"spell":(\d+),"caster"')


def episode_holdout(episode, when, stride=5):
    """Deterministic episode-level hold-out: every `stride`-th episode by start time.

    Whole episodes are held out and never a part of one, so wipes, corpse runs
    and newly learned spell ranks fall on both sides. Episodes are ordered by
    the earliest row time each holds. Returns (train, test, sorted held-out
    episode ids); `stride=5` holds out every fifth episode (~20% of episodes).
    """
    episode = np.asarray(episode)
    when = np.asarray(when)
    ids = sorted(set(int(e) for e in episode))
    start = {}
    for e in ids:
        rows_in_ep = np.flatnonzero(episode == e)
        if len(rows_in_ep):
            start[e] = int(when[rows_in_ep[0]])
    ordered = sorted(ids, key=lambda e: start.get(e, 0))
    held = sorted(ordered[stride - 1::stride])
    in_hold = np.isin(episode, held)
    return ~in_hold, in_hold, held


def episode_holdout_dirs(root, stride=5):
    """The held-out episode directories: every `stride`-th by start time.

    Episode directories end with their start_unix_ms and one body's episodes
    are sequential visits, so path order is start-time order. Same rule as
    episode_holdout, which works on loaded row indices; load() uses this to
    keep held-out episodes out of the aura scan before rows are loaded.
    """
    def start(ep):
        try:
            return int(os.path.basename(ep).rsplit("-", 1)[-1])
        except ValueError:
            return 0
    ordered = sorted(rowfile.episodes(root), key=start)
    return set(ordered[stride - 1::stride])


def raw_button_index(labels, index, spell_key="id", spell_family=None):
    """Map raw (uncurated) button labels to indices for scoring.

    Under --spell-key family a raw spell id is mapped to its family, so
    "which button given a press" is compared at the level the family model's
    button head predicts; without this every raw rank would score as "other".
    Labels outside the vocabulary score as "other" (index 1), as before.
    """
    spell_family = spell_family or {}
    out = []
    for label in labels:
        if spell_key == "family" and isinstance(label, str) and label.startswith("spell:"):
            try:
                sid = int(label.split(":", 1)[1])
            except ValueError:
                sid = None
            if sid is not None and sid in spell_family:
                label = "spell:%d" % spell_family[sid]
        out.append(index.get(label, 1))
    return np.asarray(out, np.int64)


def aura_vocabulary(root, holdout, top, skip_episodes=None):
    """The aura spell IDs seen most often early in the recorded time.

    A quick scan of every tenth row. Only rows from well inside the training
    part count, so nothing about the held-out part decides which auras the
    model can see.

    skip_episodes: episode directories to exclude outright (episode-level
    hold-out). When given, every kept episode is training-side, so all of its
    rows count and no time limit is applied.
    """
    seen = []
    for episode in rowfile.episodes(root):
        if skip_episodes is not None and episode in skip_episodes:
            continue  # held-out episodes never inform the feature vocabulary
        for segment in rowfile.segments(episode):
            try:
                with rowfile.open_segment(segment) as lines:
                    for number, line in enumerate(lines):
                        if number % 10 == 0 and line.startswith(b'{"t":"row"'):
                            when = ROW_TIME.search(line)
                            if when:
                                seen.append((int(when.group(1)), set(AURA.findall(line))))
            except rowfile.CUT_SHORT + (OSError,):
                continue  # a truncated tail; rows.py tolerates it the same way
    if not seen:
        return []
    if skip_episodes is not None:
        counted = seen
    else:
        limit = np.quantile([when for when, _ in seen], max(0.05, 1 - holdout - 0.05))
        counted = [(when, spells) for when, spells in seen if when < limit]
    counts = {}
    for when, spells in counted:
        for spell in spells:
            counts[int(spell)] = counts.get(int(spell), 0) + 1
    return sorted(sorted(counts, key=lambda spell: (-counts[spell], spell))[:top])


def load(root, sources, cache, holdout, top, derived=False, cast_labels=False, buttons="all", spell_key="id", holdout_mode="time"):
    if cache and os.path.exists(cache):
        with np.load(cache, allow_pickle=True) as data:
            loaded = {key: data[key] for key in data.files}
        if bool(loaded.get("derived", False)) != derived or bool(loaded.get("cast_labels", False)) != cast_labels:
            raise SystemExit("feature cache %s was built with different --derived/--cast-labels; delete it and rerun" % cache)
        if str(loaded.get("buttons", "all")) != buttons:
            raise SystemExit("feature cache %s was built with different --buttons; delete it and rerun" % cache)
        if str(loaded.get("spell_key", "id")) != spell_key:
            raise SystemExit("feature cache %s was built with different --spell-key; delete it and rerun" % cache)
        if str(loaded.get("holdout_mode", "time")) != holdout_mode:
            raise SystemExit("feature cache %s was built with a different --holdout-mode; delete it and rerun" % cache)
        if any(key not in loaded for key in ("raw_labels", "ref_press")):
            raise SystemExit("feature cache %s was built before the common-reference fields; delete it and rerun" % cache)
        # np.savez pickles the dict metadata into 0-d object arrays; unwrap so
        # callers get plain dicts on both the fresh-build and cached paths.
        for key in ("aux_counts", "spell_family"):
            value = loaded.get(key)
            if isinstance(value, np.ndarray) and value.ndim == 0:
                loaded[key] = value.item()
        return loaded
    started = time.time()
    # Episode-level hold-out: keep held-out episodes out of the aura scan too,
    # so nothing about the held-out part decides which auras the model can see.
    skip_eps = episode_holdout_dirs(root) if holdout_mode == "episodes" else None
    auras = aura_vocabulary(root, holdout, top, skip_episodes=skip_eps)
    print("  aura features for %d spells (%.0f s)" % (len(auras), time.time() - started), flush=True)
    states = caststate.derive(rowfile.rows(root, sources)) if derived else []
    if derived:
        print("  derived cast state for %d rows (%.0f s)" % (len(states), time.time() - started), flush=True)
    history, current = features.History(), None
    own, units, mask, labels, targets, when, tick, episode, lowest = [], [], [], [], [], [], [], [], []
    raw_labels, ref_press = [], []
    aux_counts = {}  # count aux actions by kind when --buttons spells
    names = {}
    chunks = {"own": [], "units": [], "mask": []}
    
    # Build spell family mapping if spell_key="family"
    spell_family = {}  # spell_id -> family_id
    if spell_key == "family":
        # Full pass over the rows: a rank learned later (e.g. a heal upgraded
        # mid-recording) only appears in spells[] from then on, so an early
        # stop could miss the very ranks the family key exists to group.
        # Every pressed spell is known, hence present in spells[] of some row.
        print("  building spell family mapping (full pass)...", flush=True)
        for row in rowfile.rows(root, sources):
            for spell in row.get("obs", {}).get("spells", []):
                spell_id = spell.get("id")
                family_id = (spell.get("ext") or {}).get("familyId")
                if spell_id is not None and family_id is not None:
                    spell_family[int(spell_id)] = int(family_id)
        print("  mapped %d spells to %d families" % (len(spell_family), len(set(spell_family.values()))), flush=True)

    def pack():
        # Features are packed as they are read: Python lists of floats cost
        # far more memory than the rows do.
        for name, values in (("own", own), ("units", units), ("mask", mask)):
            if values:
                chunks[name].append(np.asarray(values, np.float16))
                values.clear()

    for count, row in enumerate(rowfile.rows(root, sources)):
        if row["header"]["episode"] != current:
            current = row["header"]["episode"]
            history.reset()
        state = states[count] if derived else None
        example = features.encode(row["obs"], auras, history, cast_state=state)
        own.append(example["self"])
        units.append(example["units"])
        mask.append(example["mask"])
        raw = rowfile.button_label(row["act"])
        label = raw
        target_slot = rowfile.target_slot(row["act"])
        
        # Apply --buttons spells: relabel aux:* as "none" and count them
        if buttons == "spells" and raw.startswith("aux:"):
            aux_kind = raw.split(":", 1)[1] if ":" in raw else raw
            aux_counts[aux_kind] = aux_counts.get(aux_kind, 0) + 1
            label, target_slot = "none", None
        
        # Apply --spell-key family: map spell_id to family_id
        if spell_key == "family" and label.startswith("spell:"):
            spell_id = int(label.split(":")[1])
            family_id = spell_family.get(spell_id, spell_id)  # fallback to id if not mapped
            label = "spell:%d" % family_id
        
        if cast_labels and label.startswith("spell:") and castlabels.label_press(row) in _CURATED_AWAY:
            # The server definitively rejected this press: a cast was already
            # in progress, or the spell or GCD was not ready. It accomplished
            # nothing, so train it as "press nothing" — this is the
            # "do not press while busy" supervision the rows cannot otherwise
            # give. Presses that started a cast, and unknowns, keep their
            # button; aux presses are not curated.
            label, target_slot = "none", None
        labels.append(label)
        raw_labels.append(raw)
        ref_press.append(press_reference(row, buttons))
        candidate = features.candidate_of(example, target_slot)
        targets.append(-1 if candidate is None else candidate)
        when.append(row.get("unix_ms", 0))
        tick.append(row["tick"])
        episode.append(names.setdefault(row["header"]["episode"], len(names)))
        # Heuristic baseline for the target: the most hurt player in view.
        hurt = [(u[features.UNIT_NAMES.index("hp")], i) for i, u in enumerate(example["units"])
                if example["mask"][i] and u[features.UNIT_NAMES.index("is_player")] and u[features.UNIT_NAMES.index("hp_known")]]
        lowest.append(min(hurt)[1] if hurt else 0)
        if count % 20000 == 19999:
            pack()
        if count % 200000 == 0 and count:
            print("  read %d rows (%.0f s)" % (count, time.time() - started), flush=True)
    pack()
    if not chunks["own"]:
        return {"labels": np.asarray([])}
    ep_names = [None] * len(names)
    for episode_name, index in names.items():
        ep_names[index] = episode_name
    data = {
        "own": np.concatenate(chunks["own"]), "units": np.concatenate(chunks["units"]), "mask": np.concatenate(chunks["mask"]),
        "labels": np.asarray(labels), "targets": np.asarray(targets, np.int64), "when": np.asarray(when, np.int64),
        "tick": np.asarray(tick, np.int64), "episode": np.asarray(episode, np.int64), "lowest": np.asarray(lowest, np.int64),
        "raw_labels": np.asarray(raw_labels), "ref_press": np.asarray(ref_press, bool),
        "auras": np.asarray(auras, np.int64),
        "derived": np.asarray(bool(derived)), "cast_labels": np.asarray(bool(cast_labels)),
        "buttons": np.asarray(buttons), "spell_key": np.asarray(spell_key),
        "holdout_mode": np.asarray(holdout_mode),
        "episode_names": np.asarray(ep_names),
        "aux_counts": aux_counts,  # dict of aux action kind -> count
        "spell_family": spell_family,  # dict of spell_id -> family_id (empty if spell_key="id")
    }
    if cache:
        np.savez(cache, **data)
    return data


def within(predicted, true, tick, episode, slack):
    """Count predicted presses that have a true press within slack ticks, and the reverse."""
    def near(a, b):
        hit = 0
        index = {}
        for i in np.flatnonzero(b):
            index.setdefault(int(episode[i]), []).append(int(tick[i]))
        for i in np.flatnonzero(a):
            ticks = index.get(int(episode[i]), ())
            if any(abs(t - int(tick[i])) <= slack for t in ticks):
                hit += 1
        return hit
    return near(predicted, true), near(true, predicted)


def spaced(probability, episode, tick, threshold, wait):
    """Presses from press probabilities when a press is followed by a wait.

    The model alone says "about now" for several ticks running; a body
    presses once and is then busy. A tick presses when its probability passes
    the threshold and no press was made in the previous `wait` ticks of the
    same episode. serve_bc.py applies the same rule tick by tick.
    """
    out = np.zeros(len(probability), bool)
    last_episode, last_tick = -1, 0
    for i in np.flatnonzero(probability >= threshold):
        if episode[i] != last_episode or tick[i] - last_tick > wait:
            out[i] = True
            last_episode, last_tick = episode[i], tick[i]
    return out


def main():
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--rows", required=True, help="recordings root (policy-rows-v1)")
    parser.add_argument("--out", required=True, help="directory for the checkpoint, the feature cache and metrics.json")
    parser.add_argument("--source", action="append", help="keep rows whose source starts with this (repeatable)")
    parser.add_argument("--holdout", type=float, default=0.2, help="share of recorded time, at the end, never trained on (time mode only)")
    parser.add_argument("--holdout-mode", choices=["episodes", "time"], default="episodes", help="episodes: every fifth episode; time: last --holdout share")
    parser.add_argument("--min-presses", type=int, default=20, help="a button needs this many training presses to get its own class")
    parser.add_argument("--none-keep", type=float, default=0.25, help="share of no-press training rows kept (reweighted, so unbiased)")
    parser.add_argument("--auras", type=int, default=24, help="how many aura spells get per-unit features")
    parser.add_argument("--hidden", type=int, default=128)
    parser.add_argument("--press-wait", type=int, default=5, help="ticks after a press in which the spaced press rule does not press again")
    parser.add_argument("--epochs", type=int, default=30)
    parser.add_argument("--derived", action="store_true",
                        help="add derived cast-state features (casting, cast remaining, GCD remaining) from caststate.derive")
    parser.add_argument("--cast-labels", action="store_true",
                        help="curate button labels with cast-start labels: definitively rejected spell presses become 'none'")
    parser.add_argument("--buttons", choices=["spells", "all"], default="spells", help="spells: aux actions are not button presses; all: every action is a button class")
    parser.add_argument("--spell-key", choices=["id", "family"], default="id", help="id: each spell rank is its own button; family: group ranks by familyId")
    parser.add_argument("--device", default="cuda:0" if torch.cuda.is_available() else "cpu")
    parser.add_argument("--seed", type=int, default=1)
    args = parser.parse_args()
    random.seed(args.seed)
    np.random.seed(args.seed)
    torch.manual_seed(args.seed)
    os.makedirs(args.out, exist_ok=True)

    data = load(args.rows, args.source, os.path.join(args.out, "features.npz"), args.holdout, args.auras,
                args.derived, args.cast_labels, args.buttons, args.spell_key, args.holdout_mode)
    auras = [int(spell) for spell in data["auras"]]
    unit_names = features.unit_names(auras)
    total = len(data["labels"])
    if total == 0:
        sys.exit("no rows under %s" % args.rows)
    
    # Hold-out split: episodes mode (default) or time mode
    if args.holdout_mode == "episodes":
        train, test, holdout_episodes = episode_holdout(data["episode"], data["when"])
        # Consistency guard: the aura scan skipped episodes by directory start
        # time; this split skips them by first-row time. They must agree, or
        # the vocabulary was built from the wrong side of the split.
        held_dirs = {os.path.basename(d) for d in episode_holdout_dirs(args.rows)}
        held_names = {str(data["episode_names"][i]) for i in holdout_episodes}
        if held_dirs != held_names:
            print("WARNING: aura-scan hold-out %s != split hold-out %s" % (sorted(held_dirs), sorted(held_names)), flush=True)
        cutoff = None  # not used in episodes mode
    else:
        # Time mode: last --holdout share
        cutoff = np.quantile(data["when"], 1 - args.holdout)
        train, test = data["when"] < cutoff, data["when"] >= cutoff
        holdout_episodes = None

    # Button vocabulary from the training part only.
    counts = {}
    for label in data["labels"][train]:
        counts[label] = counts.get(label, 0) + 1
    vocabulary = ["none", "other"] + sorted(l for l, n in counts.items() if l != "none" and n >= args.min_presses)
    index = {label: i for i, label in enumerate(vocabulary)}
    button = np.asarray([index.get(label, 1) for label in data["labels"]], np.int64)
    pressed = button != 0

    keep = train & (pressed | (np.random.rand(total) < args.none_keep))
    weight = np.where(pressed, 1.0, 1.0 / args.none_keep).astype(np.float32)
    device = torch.device(args.device)
    tensor = lambda name, rows: torch.from_numpy(data[name][rows]).to(device)  # noqa: E731
    x_own, x_units, x_mask = (tensor(name, keep).float() for name in ("own", "units", "mask"))
    y_button = torch.from_numpy(button[keep]).to(device)
    y_target = tensor("targets", keep)
    w = torch.from_numpy(weight[keep]).to(device)

    model = ButtonTarget(features.self_width(args.derived), len(unit_names), len(vocabulary), args.hidden).to(device)
    optimizer = torch.optim.AdamW(model.parameters(), lr=1e-3, weight_decay=1e-4)
    n = len(y_button)
    schedule = torch.optim.lr_scheduler.OneCycleLR(optimizer, 3e-3, total_steps=args.epochs * ((n + 2047) // 2048))
    for epoch in range(args.epochs):
        model.train()
        order = torch.randperm(n, device=device)
        running = 0.0
        for start in range(0, n, 2048):
            batch = order[start:start + 2048]
            logits, target_logits = model(x_own[batch], x_units[batch], x_mask[batch], y_button[batch])
            loss = (F.cross_entropy(logits, y_button[batch], reduction="none") * w[batch]).sum() / w[batch].sum()
            has_target = y_target[batch] >= 0
            if has_target.any():
                loss = loss + F.cross_entropy(target_logits[has_target], y_target[batch][has_target])
            optimizer.zero_grad()
            loss.backward()
            optimizer.step()
            schedule.step()
            running += loss.item() * len(batch)
        if epoch % 5 == 4 or epoch == args.epochs - 1:
            print("epoch %d  loss %.4f" % (epoch + 1, running / n), flush=True)

    # Held-out evaluation, on every held-out row (nothing subsampled).
    model.eval()

    def press_probability(selected):
        out = []
        with torch.no_grad():
            for start in range(0, len(selected), 8192):
                part = selected[start:start + 8192]
                own, units, mask = (torch.from_numpy(data[k][part]).to(device).float() for k in ("own", "units", "mask"))
                out.append((1 - torch.softmax(model(own, units, mask)[0], -1)[:, 0]).cpu().numpy())
        return np.concatenate(out) if out else np.zeros(0)

    # A press is about one tick in a hundred, so "more likely than not" almost
    # never fires. The second timing figure uses a threshold set on the
    # training part so the model presses as often there as the recording did.
    train_rows = np.flatnonzero(train)
    train_probability = press_probability(train_rows)
    threshold = float(np.quantile(train_probability, 1 - pressed[train_rows].mean())) if len(train_rows) else 1.0
    # The spaced rule gets its own threshold the same way: the one at which
    # it presses as often on the training part as the recording did.
    low, high = 0.0, 1.0
    for _ in range(20):
        middle = (low + high) / 2
        if spaced(train_probability, data["episode"][train_rows], data["tick"][train_rows], middle, args.press_wait).sum() > pressed[train_rows].sum():
            low = middle
        else:
            high = middle
    spaced_threshold = float(high)
    rows = np.flatnonzero(test)
    test_probability = press_probability(rows)
    matched_press = test_probability >= threshold
    spaced_press = spaced(test_probability, data["episode"][rows], data["tick"][rows], spaced_threshold, args.press_wait)
    predicted, target_given_true, target_free, press_choice = [], [], [], []
    with torch.no_grad():
        for start in range(0, len(rows), 8192):
            part = rows[start:start + 8192]
            own, units, mask = (torch.from_numpy(data[k][part]).to(device).float() for k in ("own", "units", "mask"))
            true = torch.from_numpy(button[part]).to(device)
            logits, given = model(own, units, mask, true)
            _, free = model(own, units, mask)
            predicted.append(logits.argmax(-1).cpu().numpy())
            target_given_true.append(given.argmax(-1).cpu().numpy())
            target_free.append(free.argmax(-1).cpu().numpy())
            press_choice.append((logits[:, 1:].argmax(-1) + 1).cpu().numpy())  # best button if it must press
    predicted, target_given_true = np.concatenate(predicted), np.concatenate(target_given_true)
    target_free, press_choice = np.concatenate(target_free), np.concatenate(press_choice)
    true, true_target = button[rows], data["targets"][rows]
    true_press, predicted_press = true != 0, predicted != 0
    tp = int((true_press & predicted_press).sum())
    near_predicted, near_true = within(predicted_press, true_press, data["tick"][rows], data["episode"][rows], 2)
    spaced_tp = int((true_press & spaced_press).sum())
    spaced_near_predicted, spaced_near_true = within(spaced_press, true_press, data["tick"][rows], data["episode"][rows], 2)
    matched_tp = int((true_press & matched_press).sum())
    matched_near_predicted, matched_near_true = within(matched_press, true_press, data["tick"][rows], data["episode"][rows], 2)
    share = lambda a, b: float(a) / float(b) if b else 0.0  # noqa: E731
    press_rows = np.flatnonzero(true_press)
    targeted = press_rows[true_target[press_rows] >= 0]
    train_presses = button[train & pressed]
    majority_button = int(np.bincount(train_presses).argmax()) if len(train_presses) else 0
    train_targets = data["targets"][train & pressed]
    train_targets = train_targets[train_targets >= 0]
    majority_target = int(np.bincount(train_targets).argmax()) if len(train_targets) else 0
    per_button = {}
    for i, label in enumerate(vocabulary):
        mine = true == i
        if i and mine.any():
            per_button[label] = {"held_out_presses": int(mine.sum()), "chosen_when_pressing": round(share((press_choice[mine] == i).sum(), mine.sum()), 4)}
    metrics = {
        "rows": {"total": int(total), "train": int(train.sum()), "train_used": int(keep.sum()), "held_out": int(test.sum())},
        "presses": {"train": int((train & pressed).sum()), "held_out": int(true_press.sum())},
        "buttons": vocabulary,
        "held_out": {
            "all_rows_button_accuracy": round(share((predicted == true).sum(), len(rows)), 4),
            "all_rows_baseline_always_none": round(share((~true_press).sum(), len(rows)), 4),
            "press_this_exact_tick": {"precision": round(share(tp, predicted_press.sum()), 4), "recall": round(share(tp, true_press.sum()), 4),
                                      "predicted_presses": int(predicted_press.sum())},
            "press_within_2_ticks": {"precision": round(share(near_predicted, predicted_press.sum()), 4), "recall": round(share(near_true, true_press.sum()), 4)},
            "press_at_the_recorded_rate": {
                "threshold": round(threshold, 5), "predicted_presses": int(matched_press.sum()),
                "exact_tick": {"precision": round(share(matched_tp, matched_press.sum()), 4), "recall": round(share(matched_tp, true_press.sum()), 4)},
                "within_2_ticks": {"precision": round(share(matched_near_predicted, matched_press.sum()), 4), "recall": round(share(matched_near_true, true_press.sum()), 4)},
            },
            "press_spaced_at_the_recorded_rate": {
                "wait_ticks": args.press_wait, "threshold": round(spaced_threshold, 5), "predicted_presses": int(spaced_press.sum()),
                "exact_tick": {"precision": round(share(spaced_tp, spaced_press.sum()), 4), "recall": round(share(spaced_tp, true_press.sum()), 4)},
                "within_2_ticks": {"precision": round(share(spaced_near_predicted, spaced_press.sum()), 4), "recall": round(share(spaced_near_true, true_press.sum()), 4)},
            },
            "which_button_given_a_press": {"accuracy": round(share((press_choice[press_rows] == true[press_rows]).sum(), len(press_rows)), 4),
                                           "baseline_most_frequent": round(share((true[press_rows] == majority_button).sum(), len(press_rows)), 4)},
            "which_target_given_the_button": {"rows": int(len(targeted)),
                                              "accuracy": round(share((target_given_true[targeted] == true_target[targeted]).sum(), len(targeted)), 4),
                                              "baseline_most_frequent_candidate": round(share((true_target[targeted] == majority_target).sum(), len(targeted)), 4),
                                              "baseline_most_hurt_player": round(share((data["lowest"][rows][targeted] == true_target[targeted]).sum(), len(targeted)), 4)},
            "button_and_target_exact_tick": round(share(((predicted == true) & ((true_target < 0) | (target_free == true_target)))[press_rows].sum(), len(press_rows)), 4),
            "per_button": per_button,
        },
        "split": {"by": args.holdout_mode, "held_out_share_of_time": args.holdout if args.holdout_mode == "time" else None,
                  "cutoff_unix_ms": int(cutoff) if cutoff is not None else None,
                  "holdout_episodes": holdout_episodes},
        "derived_features": args.derived, "cast_start_labels": args.cast_labels,
        "buttons": args.buttons, "spell_key": args.spell_key,
        "aux_action_counts": data.get("aux_counts", {}),  # count of aux actions by kind (when --buttons spells)
        "caveats": [
            "Agreement with the recorded policy on its own recorded states; not a measure of play.",
            "Rows a quarter second apart are nearly identical, so the split is by time; the held-out part is the last of the recorded period.",
            "On reconstructed rows a press is one the server accepted: rejected presses are invisible, and the press is dated by the server's packet.",
            "Presses whose target is not among the candidates (out of the nearest %d units) have no target label and are left out of target accuracy." % features.MAX_UNITS,
        ],
    }
    metrics["common_reference"] = common_reference_scores(
        data["ref_press"][rows],
        raw_button_index(data["raw_labels"][rows], index, args.spell_key, data.get("spell_family")),
        data["targets"][rows], data["lowest"][rows], predicted_press, spaced_press,
        press_choice, target_given_true, data["tick"][rows], data["episode"][rows])
    if args.derived:
        metrics["caveats"].append(
            "Derived cast-state features come from caststate.derive over the recording (cast-start labels + spellbook cast times), not from live observation.")
    if args.cast_labels:
        metrics["caveats"].append(
            "Button labels are curated by cast-start labels: definitively rejected spell presses are trained as 'press nothing'.")
    # The checkpoint is two files: model.pt holds tensors only, so it loads
    # with weights_only=True, and model.json says how to build and feed it.
    torch.save(model.state_dict(), os.path.join(args.out, "model.pt"))
    with open(os.path.join(args.out, "model.json"), "w") as out:
        json.dump({"format": "policy-train-bc-2", "buttons": vocabulary, "auras": auras, "hidden": args.hidden,
                   "self_names": features.SELF_NAMES + (features.DERIVED_EXTRA_NAMES if args.derived else []),
                   "unit_names": unit_names, "max_units": features.MAX_UNITS,
                   "history_ticks": features.HISTORY_TICKS, "press_threshold": threshold,
                   "press_wait_ticks": args.press_wait, "press_spaced_threshold": spaced_threshold,
                   "derived": args.derived, "cast_labels": args.cast_labels}, out, indent=1)
    with open(os.path.join(args.out, "metrics.json"), "w") as out:
        json.dump(metrics, out, indent=1)
    print(json.dumps(metrics, indent=1))


if __name__ == "__main__":
    main()
