"""One WarcraftBuddy spectator generation, projected onto observer-replay's scene.

SPC1 v1 (WarcraftBuddy src/spectator/spectator.h). The snapshot is split
across batches with the *same* sequence as the first change. A discontinuity
retires this object. Never patch a running camera from a second snapshot.
Cast/combat records become sequenced events; type-11 visual packet records
are forwarded as exact raw server packets, unattributed.
"""
from collections import deque
from dataclasses import dataclass
import math
from struct import Struct


BATCH = Struct("<4sHHIIQQQ")
RECORD = Struct("<HHIQQ")
ENTITY = Struct("<BBHHHI6fIIB3x")
MOVE = Struct("<I4fB3x")
PATH = Struct("<IIII")
FIELD = Struct("<HI")
COUNT = Struct("<I")
VALUES = Struct("<HH")
CAST = Struct("<BBHII")
COMBAT = Struct("<B3xQIII")
VISPACKET = Struct("<HH")  # opcode, reserved; the raw server packet body follows
CASTS = "start", "go", "fail"
HITS = "melee", "hit", "hit"  # melee, spell damage, heal
# Recent combat for readers polling every 250 ms. Bounded by count and age.
COMBAT_LIMIT, COMBAT_AGE_MS = 512, 3000
# Raw visual packet records share the same bounded recent-history contract.
VISUAL_LIMIT, VISUAL_AGE_MS = 512, 3000
# Reserved melee stance slots inside cast records (WarcraftBuddy
# spectator.cpp on_melee_state): (cast kind, spell id) -> event kind. The
# victim rides in the cast-time field as its low 32 bits.
MELEE_STANCES = {(0, 1): "attack_start", (2, 0): "attack_stop"}
# Wrath 12340, indices used by cmd/observer-replay/live_objects.go. Discard
# inventory, quest state, selected targets, account-related fields and nonvisual data.
VISUAL = {3, 0x14, 0x15, 0x16, 0x17, 0x18, 0x20, 0x36, 0x37, 0x3B, 0x43, 0x44, 0x45, 0x4A,
          0x96, 0x99, 0x9A, *range(0x19, 0x20), *range(0x21, 0x28), *range(0x11B, 0x141)}
# Map -> live battleground type from WarcraftBuddy's observation-only bg read.
BATTLEGROUNDS = {30: 1, 489: 2, 529: 3}


class SourceLoss(ValueError):
    """An identified scene ended. A malformed or unknown record is different."""


def require(ok, reason):
    if not ok:
        raise ValueError(reason)


def after_path(data, offset, present):
    require(present in (0, 1), "invalid path flag")
    if present:
        _, duration, elapsed, points = PATH.unpack_from(data, offset)
        require(elapsed <= duration, "invalid path time")
        offset += PATH.size + 12 * points
    return offset


def fields(data, offset, count):
    require(offset + FIELD.size * count == len(data), "invalid field extent")
    return {k: v for k, v in FIELD.iter_unpack(data[offset:]) if k in VISUAL}


@dataclass
class Unit:
    kind: int
    pose: tuple | None
    run: float
    walk: float
    words: dict

    def public(self, guid, map_id):
        if not self.pose or not all(map(math.isfinite, self.pose)):
            return None
        x, y, z, facing = self.pose
        get = self.words.get
        flags = get(0x3B, 0) & 0x80400  # viewerVisualUnitFlags
        unit = dict(guid=str(guid), present=True, mapKnown=True, mapId=map_id,
                    positionKnown=True, x=x, y=y, z=z, orientation=facing,
                    level=get(0x36, 0), healthKnown=bool(get(0x20)),
                    health=get(0x18, 0), maxHealth=get(0x20, 0),
                    factionTemplate=get(0x37, 0), unitFlagsKnown=True, unitFlags=flags,
                    channelSpellKnown=True, channelSpellId=get(0x16, 0), channelObjectKnown=True,
                    channelObjectGuid=str(get(0x14, 0) | get(0x15, 0) << 32))
        if self.kind == 3:
            if guid >> 48 != 0xF130 or not get(0x43):
                return None
            return dict(unit, entry=get(3, 0), displayId=get(0x43),
                        nativeDisplayId=get(0x44, 0), mountDisplayId=get(0x45, 0),
                        unitBytes1=get(0x4A, 0))
        race, cls, gender, power = get(0x17, 0).to_bytes(4, "little")
        if guid >> 48 or not race or not cls or gender > 1:
            return None
        skin, face, style, color = get(0x99, 0).to_bytes(4, "little")
        items = [dict(slot=i, entryId=get(k, 0), packedEnchantment=get(k+1, 0))
                 for i, k in enumerate(range(0x11B, 0x141, 2))]
        appearance = dict(genderKnown=True, gender=gender, customizationKnown=True,
                          skin=skin, face=face, hairStyle=style, hairColor=color,
                          facialHair=get(0x9A, 0) & 255, playerFlags=get(0x96, 0),
                          displayId=get(0x43, 0), nativeDisplayId=get(0x44, 0),
                          mountDisplayKnown=True, mountDisplayId=get(0x45, 0),
                          visibleItems=items)
        if power <= 6:
            unit.update(powerType=power, power=get(0x19+power, 0),
                        maxPower=get(0x21+power, 0), powerKnown=True)
        return dict(unit, raceId=race, classId=cls, appearance=appearance,
                    runSpeed=self.run, walkSpeed=self.walk)


class Scene:
    def __init__(self, guid, map_id, *, names=None):
        # Any map: a dungeon or world take is the same scene as a battleground.
        require(0 < guid < 1 << 48 and type(map_id) is int and 0 <= map_id < 1 << 32, "invalid selection")
        self.guid, self.map_id = guid, map_id
        # SPC1 v1 carries no strings. Copy only public character names
        # observed by this selection, never a roster from an earlier take.
        self.names = {}
        self.learn(names or {})
        self.units = {}
        self.seen = set()
        self.combat = deque(maxlen=COMBAT_LIMIT)
        self.combat_sequence = 0
        self.visual = deque(maxlen=VISUAL_LIMIT)
        self.visual_sequence = 0
        self.total = self.sequence = None
        self.ready = self.ended = False

    def learn(self, names):
        # The only way a name reaches the viewer, and only from the game: the
        # watched character's own answer or the launcher's roster of real
        # characters. A player without one stays out of the snapshot until the
        # game server has named it; "Unknown" is never a name.
        for key, name in names.items():
            if (type(key) is int and 0 < key < 1 << 48 and type(name) is str
                    and name.isalpha() and 2 <= len(name) <= 12 and name.lower() != "unknown"):
                self.names[key] = name

    def unnamed(self):
        return [guid for guid, unit in self.units.items() if unit.kind == 4 and guid not in self.names]

    def apply(self, batch):
        require(not self.ended, "retired scene")
        # Keep the scene unavailable on *any* failure, including truncation.
        self.ended = True
        magic, version, flags, seq, map_id, guid, _, _ = BATCH.unpack_from(batch)
        require((magic, version, guid) == (b"SPC1", 1, self.guid), "spectator binding changed")
        require(flags == int(not self.ready) and len(batch) > BATCH.size, "snapshot boundary")
        if self.sequence is None:
            self.sequence = seq
        # Only a complete, understood batch can authorize a successor. We
        # discard this terminal Scene even if its last record is malformed.
        loss = ("player changed map" if map_id != self.map_id else
                "spectator gap" if seq != self.sequence else None)
        if not flags:
            self.sequence = (seq + 1) & 0xFFFFFFFF
        offset = BATCH.size
        data = memoryview(batch)
        while offset < len(data):
            kind, reserved, size, at, actor = RECORD.unpack_from(data, offset)
            end = offset + size
            require(not reserved and size >= RECORD.size and end <= len(data), "invalid record")
            body = data[offset+RECORD.size:end]
            if flags:
                if self.total is None:
                    require(kind == 1 and actor == guid, "missing snapshot start")
                    self.total, = COUNT.unpack(body)
                elif kind == 2:
                    count, = COUNT.unpack(body)
                    require(actor == guid and end == len(data) and
                            count == self.total == len(self.seen), "partial snapshot")
                    self.seen.clear()
                    self.ready = True
                else:
                    require(kind == 3 and actor not in self.seen, "invalid snapshot entity")
                    self.seen.add(actor)
                    self._update(kind, actor, body, at)
            else:
                reason = self._update(kind, actor, body, at)
                loss = loss or reason
            offset = end
        if loss:
            raise SourceLoss(loss)
        if self.ready:
            require(self._self() is not None, "missing observed player")
        self.ended = False

    def _event(self, at, source, target=None, **facts):
        # Only units already in this scene. An unseen party stays unreported.
        if source not in self.units or target is not None and target not in self.units:
            return
        self.combat_sequence += 1
        event = dict(sequence=self.combat_sequence, atMs=at, source=str(source), **facts)
        if target is not None:
            event["target"] = str(target)
        self.combat.append(event)
        while self.combat[0]["atMs"] + COMBAT_AGE_MS < at:
            self.combat.popleft()

    def _packet(self, at, opcode, body):
        # A visual packet names its own actors inside the packet body; the
        # record header carries none. Forward the exact bytes, unattributed.
        self.visual_sequence += 1
        self.visual.append(dict(sequence=self.visual_sequence, atMs=at,
                                opcode=opcode, packet=bytes(body).hex()))
        while self.visual[0]["atMs"] + VISUAL_AGE_MS < at:
            self.visual.popleft()

    def _stance(self, at, attacker, kind_name, victim_low):
        # The producer truncates the victim guid to 32 bits. Attribute only an
        # exact, unambiguous match among observed units; never guess.
        target = None
        if victim_low:
            matches = [guid for guid in self.units if guid & 0xFFFFFFFF == victim_low]
            target = matches[0] if len(matches) == 1 else None
        self._event(at, attacker, target, kind=kind_name)

    def _update(self, kind, guid, data, at):
        # Clear is terminal even if the producer opened this batch before
        # updating the map. A self destroy also ends the original take.
        if kind == 3:
            obj, bits, auras, count, pad, _, x, y, z, o, run, walk, *_ = ENTITY.unpack_from(data)
            require(guid and obj <= 7 and bits <= 3 and not pad, "invalid entity")
            start = after_path(data, ENTITY.size, bits >> 1) + 24 * auras
            words = fields(data, start, count)
            if obj in (3, 4):
                self.units[guid] = Unit(obj, (x, y, z, o) if bits & 1 else None, run, walk, words)
            else:
                self.units.pop(guid, None)
        elif kind == 4:
            _, x, y, z, o, path = MOVE.unpack_from(data)
            require(after_path(data, MOVE.size, path) == len(data), "invalid move")
            if guid in self.units:
                self.units[guid].pose = x, y, z, o
        elif kind == 5:
            count, pad = VALUES.unpack_from(data)
            require(not pad, "invalid update")
            changes = fields(data, VALUES.size, count)
            if guid in self.units:
                self.units[guid].words.update(changes)
        elif kind == 9:
            require(not data, "invalid destroy")
            if guid == self.guid:
                return "player lost"
            self.units.pop(guid, None)
        elif kind == 10:
            require(not data and guid == self.guid, "invalid clear")
            return "world cleared"
        elif kind == 6:
            count, pad = VALUES.unpack_from(data)
            require(not pad and len(data) == 4 + 24 * count, "invalid aura length")
        elif kind == 7:
            require(len(data) == CAST.size, "invalid cast")
            cast, wire_id, _, spell, duration = CAST.unpack(data)
            require(cast < len(CASTS), "invalid cast")
            stance = MELEE_STANCES.get((cast, spell))
            if stance is not None:
                # Reserved melee stance slot: an attack start/stop, not a spell.
                self._stance(at, guid, stance, duration)
            else:
                self._event(at, guid, kind=CASTS[cast], spell=spell, castId=wire_id, castTimeMs=duration)
        elif kind == 8:
            require(len(data) == COMBAT.size, "invalid combat")
            hit, target, spell, amount, over = COMBAT.unpack(data)
            require(hit < len(HITS), "invalid combat")
            self._event(at, guid, target, kind=HITS[hit], spell=spell, amount=amount, over=over)
        elif kind == 11:
            require(len(data) >= VISPACKET.size, "invalid visual packet")
            opcode, pad = VISPACKET.unpack_from(data)
            require(not pad, "invalid visual packet")
            # Unknown opcodes stay forwarded records: the opcode namespace is
            # the server's, and only the render side decides what it plays.
            self._packet(at, opcode, data[VISPACKET.size:])
        else:
            require(False, "unknown record")

    def _self(self):
        unit = self.units.get(self.guid)
        if unit and unit.kind == 4:
            return unit.public(self.guid, self.map_id)

    def snapshot(self):
        require(self.ready and not self.ended, "no complete scene")
        player = self._self()
        require(player is not None, "no player pose")
        require(self.guid in self.names, "watched character has no real name")
        players, creatures = [], []
        for guid, unit in self.units.items():
            if guid != self.guid and (unit.kind != 4 or guid in self.names):
                obj = unit.public(guid, self.map_id)
                if obj:
                    (players if unit.kind == 4 else creatures).append(obj)
        # A name is an attribute of an already visible player. No roster,
        # relationship or name lookup endpoint is exposed to the viewer.
        # Every player row carries one: the viewer never has to invent a label.
        for row in (player, *players):
            row["characterName"] = self.names[int(row["guid"])]
        # Inside self because scene consumers reject unknown top-level keys.
        player["combat"] = dict(nextSequence=self.combat_sequence, events=list(self.combat))
        player["visualPackets"] = dict(nextSequence=self.visual_sequence, events=list(self.visual))
        return dict(self=player, nearbyPlayers=players, nearbyCreatures=creatures)
