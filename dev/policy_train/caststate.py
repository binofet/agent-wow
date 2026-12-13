"""Derived per-row cast state: mid-cast, and global cooldown remaining.

Recorded rows carry no field saying the body is casting or on the global
cooldown — verified over the whole first healer recording: no row's
observation has a casting field, and the raw feed has no per-unit cast state
at all. This module derives that state from what IS recorded, without
changing the harness:

  - presses labelled `started` by castlabels (the server began the cast),
  - optionally, `unknown` presses corroborated as starts by later 105
    rejections they explain (see _corroborate; task 2 measured that 94% of
    corroborable unknowns started casts),
  - each spell's cast_ms and gcd_ms from the recorded spellbook
    (row["obs"]["spells"]).

Tick arithmetic: a row is one 250 ms tick. A press at tick T that starts a
cast of C ms leaves the body mid-cast at ticks T+1 .. T+ceil(C/250)-1: the
press's own row is the observation before the press — the learner must see
"not casting" at the tick it decided to press — and the cast occupies the
following ticks. The global cooldown works the same way from gcd_ms. Instant
casts (cast_ms 0) occupy no casting ticks but still start the GCD. All ms
values are tick-quantised. A spell missing from the spellbook row contributes
no window for the value that is missing.

    import rows, caststate
    states = caststate.derive(rows.rows(root))  # positionally aligned
    for row, state in zip(rows.rows(root), states):
        ...

derive() consumes its input once and returns one state dict per row:

    {"casting": bool, "cast_remaining_ms": int, "gcd_remaining_ms": int}

Windows are scoped per episode: a new episode is a new session, and no cast
or GCD survives it. State comes from the most recent press whose window
covers the tick; overlapping windows (only possible through corroboration
phantoms — the server itself serialises casts) resolve to that most recent
start, which can extend a phantom window by one tick. Validation against the
server's own 105/67 answers is in the task 3 report.
"""
import math

from castlabels import STARTED, UNKNOWN, REJECTED_CAST_IN_PROGRESS, label_press

TICK_MS = 250


def _ticks(ms):
    """How many 250 ms ticks a duration spans, rounded up."""
    return int(math.ceil((ms or 0) / TICK_MS))


def _spell_times(row, spell_id):
    """(cast_ms, gcd_ms) of one spell from the row's recorded spellbook."""
    for spell in (row.get("obs") or {}).get("spells") or []:
        if spell.get("id") == spell_id:
            return spell.get("cast_ms"), spell.get("gcd_ms")
    return None, None


def _corroborate(presses):
    """Mark `unknown` spell presses as starts when a later 105 needs them.

    A 105 rejection at tick T2 says a cast was in progress at T2. When no
    payload-started cast's window covers T2, the in-progress cast belongs to
    an earlier press whose outcome was never reconciled: the earliest
    unresolved unknown whose own cast window would cover T2 is marked
    `corroborated`. Chains of unknowns resolve to the earliest member (the
    press that began the cast); a later member can keep a bounded one-window
    phantom, which validation measures.
    """
    by_episode = {}
    for press in presses:
        by_episode.setdefault(press["episode"], []).append(press)
    for episode_presses in by_episode.values():
        episode_presses.sort(key=lambda press: press["tick"])
        windows, unknowns = [], []  # (start, end) of known casts; unresolved unknowns
        for press in episode_presses:
            tick = press["tick"]
            if press["label"] == STARTED:
                if (press["cast_ms"] or 0) > 0:
                    windows.append((tick, tick + _ticks(press["cast_ms"])))
            elif press["label"] == UNKNOWN:
                if (press["cast_ms"] or 0) > 0:
                    unknowns.append({"press": press, "end": tick + _ticks(press["cast_ms"]), "resolved": False})
            elif press["label"] == REJECTED_CAST_IN_PROGRESS:
                if any(start < tick < end for start, end in windows):
                    continue  # explained by a cast the payload already proved
                for candidate in unknowns:
                    if not candidate["resolved"] and candidate["press"]["tick"] < tick < candidate["end"]:
                        candidate["press"]["corroborated"] = True
                        candidate["resolved"] = True
                        windows.append((candidate["press"]["tick"], candidate["end"]))
                        break


def derive(row_iter, corroborate_unknowns=True):
    """One {"casting", "cast_remaining_ms", "gcd_remaining_ms"} per row.

    row_iter: any iterable of rows as rows.rows() yields them (the tick,
    act.button, obs.spells, outcome and header fields are used). The result
    is positionally aligned with the input.
    """
    ticks, episodes = [], []
    presses = []
    for index, row in enumerate(row_iter):
        tick = row.get("tick", 0)
        episode = (row.get("header") or {}).get("episode")
        ticks.append(tick)
        episodes.append(episode)
        button = ((row.get("act") or {}).get("button") or {})
        if button.get("kind") == "spell":
            cast_ms, gcd_ms = _spell_times(row, button.get("id"))
            presses.append({"index": index, "tick": tick, "episode": episode,
                            "label": label_press(row), "cast_ms": cast_ms, "gcd_ms": gcd_ms})
    if corroborate_unknowns:
        _corroborate(presses)

    # Cast and GCD windows per episode: (start_tick, end_tick, press).
    cast_windows, gcd_windows = {}, {}
    for press in presses:
        if not (press["label"] == STARTED or press.get("corroborated")):
            continue
        if (press["cast_ms"] or 0) > 0:
            cast_windows.setdefault(press["episode"], []).append((press["tick"], press["tick"] + _ticks(press["cast_ms"]), press))
        if (press["gcd_ms"] or 0) > 0:
            gcd_windows.setdefault(press["episode"], []).append((press["tick"], press["tick"] + _ticks(press["gcd_ms"]), press))

    states = []
    for index, tick in enumerate(ticks):
        episode = episodes[index]
        casting, cast_remaining = False, 0
        latest = None
        for start, end, press in cast_windows.get(episode, ()):
            if start < tick < end and (latest is None or start >= latest[0]):
                latest = (start, end)
        if latest is not None:
            casting, cast_remaining = True, (latest[1] - tick) * TICK_MS
        gcd_remaining = 0
        latest = None
        for start, end, press in gcd_windows.get(episode, ()):
            if start < tick < end and (latest is None or start >= latest[0]):
                latest = (start, end)
        if latest is not None:
            gcd_remaining = (latest[1] - tick) * TICK_MS
        states.append({"casting": casting, "cast_remaining_ms": cast_remaining, "gcd_remaining_ms": gcd_remaining})
    return states