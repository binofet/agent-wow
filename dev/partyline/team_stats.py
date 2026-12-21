"""One filtered scene block, one snapshot, no retained state.

The producer owns identity checks bracketing the read, continuous clearance
(including West wing / active Warsong), and the original readback bounds.
Pass the observation's UTC ns, never the time of assembly. Drop the sample on
any loss. Only Panel is public. Apply vf once to the full 720p video stream
before the producer's all-IDR encode. None means keep the unmodified picture.
"""
from dataclasses import dataclass


REGION = (1024, 72, 256, 576)  # x, y, width, height in the producer frame
_FIELDS = ("nearbyPlayers", "nearbyCreatures")
_PARTY = "visiblePartyCount"
_LABELS = {_PARTY: "Party in view", "nearbyPlayers": "Other players", "nearbyCreatures": "Creatures"}


# Same lane palette as world._panel and panels._plate. Map 429 alone cannot
# establish a wing. INSTANCE must already be the cleared West selection.
_LANES = {
    "WORLD": ("filtered_scene", (0, 1, 530, 571), "World PvE", "62e8ce"),
    "INSTANCE": ("filtered_scene", (429,), "Dire Maul West", "82c8ff"),
    "PVP": ("WarcraftBuddy", (489,), "Warsong Gulch", "ffbd78"),
}


def _guid(value):
    return (type(value) is str and 0 < len(value) <= 20 and value.isascii()
            and value.isdecimal() and value[0] != "0" and int(value) < 1 << 64)


@dataclass(frozen=True, repr=False)
class Cut:
    lane: str
    map_id: int
    generation: str
    take: str
    sequence: int
    start_ns: int
    end_ns: int
    source: str
    guid: str

    def covers(self, at_ns):
        return (type(self.lane) is str and self.lane in _LANES
                and type(self.source) is str and self.source == _LANES[self.lane][0]
                and type(self.map_id) is int and self.map_id in _LANES[self.lane][1]
                and type(self.generation) is str and self.generation.strip() != ""
                and type(self.take) is str and self.take.strip() != ""
                and type(self.sequence) is int and self.sequence >= 0
                and _guid(self.guid) and int(self.guid) < 1 << 48
                and all(type(t) is int for t in (self.start_ns, at_ns, self.end_ns))
                and 0 < self.start_ns <= at_ns < self.end_ns)


@dataclass(frozen=True, repr=False)
class Sample:
    cut: Cut
    at_ns: int
    players: int | None
    creatures: int | None
    party: int | None = None


@dataclass(frozen=True)
class Panel:
    vf: str
    facts: dict


def _visible(unit, cut):
    if type(unit) is not dict or not _guid(unit.get("guid")):
        return False
    # ViewPose.mapId is omitempty in observation_input.go. Only a known
    # map on the filtered Go path can encode Eastern Kingdoms this way.
    map_id = unit.get("mapId", 0 if cut.source == "filtered_scene" else None)
    return (unit.get("present") is True and unit.get("positionKnown") is True
            and unit.get("mapKnown") is True and type(map_id) is int and map_id == cut.map_id)


def _party_known(lane, count, players):
    # Only self is established without an explicit list. Nearby players
    # bound the count but never establish membership.
    return (lane in ("WORLD", "INSTANCE") and type(count) is int
            and 1 <= count <= 40 and count <= 1 + (players or 0))


def observe(cut, at_ns, snapshot):
    """Reduce a verified buddy-world.snapshot immediately. Never retain units."""
    if (type(cut) is not Cut or not cut.covers(at_ns) or type(snapshot) is not dict
            or not _visible(snapshot.get("self"), cut) or snapshot["self"]["guid"] != cut.guid):
        return None
    party = snapshot["self"].get(_PARTY)
    seen = {cut.guid}
    counts = []
    for field in _FIELDS:
        rows = snapshot.get(field)
        if type(rows) is not list:
            counts.append(None)
            continue
        for row in rows:
            if not _visible(row, cut) or row["guid"] in seen:
                return None
            if field == "nearbyPlayers" and int(row["guid"]) >= 1 << 48:
                party = None
            seen.add(row["guid"])
        counts.append(len(rows))
    if not _party_known(cut.lane, party, counts[0]):
        party = None
    if party is None and counts == [None, None]:
        return None
    return Sample(cut, at_ns, *counts, party=party)


def compose(cut, sample):
    """Build a constant, spatial-only filter for all display slots of this cut."""
    if (type(cut) is not Cut or type(sample) is not Sample or type(sample.cut) is not Cut
            or not cut.covers(sample.at_ns) or not sample.cut.covers(sample.at_ns)
            or sample.cut != cut):
        return None
    facts = {}
    for key, value in (("nearbyPlayers", sample.players), ("nearbyCreatures", sample.creatures)):
        # Omit numbers too wide for the rail. Never clip or truncate a count.
        if type(value) is int and 0 <= value <= 99999:
            facts[key] = value
    if _party_known(cut.lane, sample.party, facts.get("nearbyPlayers")):
        facts[_PARTY] = sample.party
    if not facts:
        return None

    return Panel(reference(cut.lane, facts), facts)


def reference(lane, facts):
    """Reconstruct REGION on blank 720p input for the receiver's pixel check.

    This only validates public rendering inputs. The caller must independently
    authenticate the facts against the original block before accepting it.
    """
    if (type(lane) is not str or lane not in _LANES or type(facts) is not dict or not facts
            or any(type(k) is not str or k not in _LABELS or type(v) is not int
                   or not 0 <= v <= 99999 for k, v in facts.items())):
        return None
    if _PARTY in facts and not _party_known(lane, facts[_PARTY], facts.get("nearbyPlayers")):
        return None
    _, _, title, accent = _LANES[lane]
    # Even boundaries for 4:2:0. No ink touches [0,1024) x [72,648).
    filters = ["scale=1024:576:flags=lanczos", "pad=1280:720:0:72:color=0x08151e",
               "setsar=1", f"drawbox=x=1024:y=72:w=4:h=576:color=0x{accent}:t=fill"]

    def label(text, y, size, color="f6f4e9"):
        filters.append(f"drawtext=font='DejaVu Sans':text='{text}':expansion=none:"
                       f"x=1154-text_w/2:y={y}:fontsize={size}:fontcolor=0x{color}")

    label("PARTY LINE", 94, 19, accent)
    label(title, 134, 26)
    label("IN VIEW" if _PARTY in facts else "NEARBY", 204, 18, "c5ced5")
    compact = len(facts) == 3
    height = 108 if compact else 148
    for i, field in enumerate(k for k in _LABELS if k in facts):
        y = 238 + 120*i if compact else 250 + (170*i if len(facts) == 2 else 85)
        filters.append(f"drawbox=x=1046:y={y}:w=216:h={height}:color=0x132c3b:t=fill")
        label(str(facts[field]), y + (10 if compact else 22), 48 if compact else 62, accent)
        caption = "Nearby players" if _PARTY in facts and field == "nearbyPlayers" else _LABELS[field]
        label(caption, y + (72 if compact else 102), 22)
    label("Observed in view", 606, 18, "c5ced5")
    return ",".join(filters)
