"""Run one installed Wrath Recount on one observer's received combat feed."""
import argparse
from collections import Counter
import hashlib
import json
import os
from pathlib import Path
import sqlite3
import struct
import subprocess
from urllib.parse import quote, unquote

from combat_context import public_spell_names, decimal
from recount_events import damage_args, guid, hex_guid


CLASSES = {1:"WARRIOR", 2:"PALADIN", 3:"HUNTER", 4:"ROGUE", 5:"PRIEST",
           6:"DEATHKNIGHT", 7:"SHAMAN", 8:"MAGE", 9:"WARLOCK", 11:"DRUID"}
FILES = ("Libs/LibStub/LibStub.lua", "Libs/AceAddon-3.0/AceAddon-3.0.lua",
         "Libs/AceLocale-3.0/AceLocale-3.0.lua", "Libs/LibBossIDs-1.0/LibBossIDs-1.0.lua",
         "locales/Recount-enUS.lua", "Recount.lua", "Fights.lua", "Recount_Modes.lua",
         "Tracker.lua", "roster.lua", "LazySync.lua")
PRE_REPORT_ADAPTER = {
    "actor_recount.py": "71d74733ec0348bffb5d32668356b7ef06a402d0b44fb766242e0d596966f29e",
    "recount_events.py": "1f856e984bf5c7fb2e2c436ad3de6cb3e87f29048ab47a8802338917e5d8ce0b",
    "recount_collector.lua": "a8395842ac1a13132ebf501d50891a23848cdec2d6d1a1632ed1b723f7077eb5",
}


def report_party(observer, group):
    members = group.get("members", [])
    if (group.get("known") is not True or group.get("inGroup") is not True or group.get("typeFlags", 0)&2
            or not 2 <= len(members) <= 5):
        return None
    try:
        group_id = guid(group.get("groupGuid"))
        roster = sorted(guid(member["guid"]) for member in members)
    except (KeyError, ValueError):
        return None
    if len(set(roster)) != len(roster) or [guid(m["guid"]) for m in members if m.get("self")] != [observer]:
        return None
    return group_id + "/" + ",".join(roster)


def command(op, *args):
    def atom(v):
        if v is None: return "-"
        if type(v) is bool: return "t" if v else "f"
        if type(v) is int: return "n" + str(v)
        return "s" + quote(v, safe="")
    return "\t".join([op, *(atom(v) for v in args)]) + "\n"


def faction_rows(path):
    if not path:
        return {}
    data = Path(path).read_bytes()
    magic, count, fields, size, strings = struct.unpack_from("<4sIIII", data)
    if magic != b"WDBC" or fields != 14 or size != 56 or len(data) != 20+count*size+strings:
        raise ValueError("invalid FactionTemplate.dbc")
    return {row[0]: row for row in struct.iter_unpack("<14I", data[20:20+size*count])}


def relation(a, b):
    if not a or not b:
        return None
    def flags(x, y):
        if y[1] and y[1] in x[6:10]: return False, True
        if y[1] and y[1] in x[10:14]: return True, False
        return x[1] == y[1] or bool(x[4]&y[3] or x[3]&y[4]), bool(x[5]&y[3])
    friendly, hostile = flags(a, b)
    friend2, hostile2 = flags(b, a)
    if hostile or hostile2: return 0x40
    if friendly or friend2: return 0x10
    return None  # Personal reputation can decide an otherwise neutral template.


class Scene:
    def stored(self):
        return json.dumps([self.commands, self.known_combat, self.units], sort_keys=True, separators=(",",":"))

    @classmethod
    def restore(cls, data):
        scene = cls.__new__(cls)
        scene.commands, scene.known_combat, scene.units = json.loads(data)
        return scene

    def __init__(self, observer, sid, sample, factions, own_name=None):
        encounter = sample.get("encounter")
        if encounter is not None:
            if encounter.get("sessionId") != sid or guid(encounter.get("selfGuid")) != observer:
                raise ValueError("Recount encounter observation from another body")
            all_players = encounter["players"]
            own = all_players[observer]
            players = {guid(g): p for g,p in all_players.items()
                       if str(p.get("guid")) == g and p.get("present") is True}
            creatures = [c for g,c in encounter.get("targets", {}).items() if str(c.get("guid")) == g]
            group = encounter.get("party", {}).get("group", {})
        else:
            world, party = sample["world"], sample.get("party", {})
            own = world["self"]
            if party and party.get("sessionId") != sid:
                raise ValueError("Recount Party sample from another session")
            group = party.get("group", {})
            players = {str(p.get("guid")): p for p in [own, world.get("owner", {}), *world.get("nearbyPlayers", [])]
                       if p.get("present") is True}
            creatures = world.get("nearbyCreatures", [])
        if guid(own["guid"]) != observer or own.get("present") is not True:
            raise ValueError("Recount World sample lacks its observer")
        if group.get("known") and group.get("inGroup"):
            roster = {guid(p["guid"]): p for p in group.get("members", [])}
            if not roster.get(observer, {}).get("self") or len(roster) > 5 or group.get("typeFlags", 0)&2:
                raise ValueError("Recount requires this observer's party or solo roster")
        else:
            roster = {}
        self.units = {}
        self.known_combat = bool(group.get("known"))
        members = [observer] + [g for g in roster if g != observer]
        self.commands = command("ROSTER", len(members)-1, report_party(observer, group))
        for index, g in enumerate(members):
            unit, member = players.get(g, {}), roster.get(g, {})
            name = member.get("name") or (own_name if g == observer else None) or hex_guid(g)
            if encounter is not None:
                combat = bool(unit.get("inCombat")) if unit.get("combatKnown") is True else None
            else:
                combat = bool(unit.get("unitFlags", 0)&0x80000) if unit.get("unitFlagsKnown") is True else None
            if combat is None and (g == observer or member.get("online") is True):
                self.known_combat = False
            self.units[g] = [hex_guid(g), name, 0x510 | (1 if g == observer else 2)]
            self.commands += command("UNIT", "player" if not index else f"party{index}", hex_guid(g),
                name, CLASSES.get(unit.get("classId")) if unit.get("classKnown") else None,
                unit.get("level") if unit.get("levelKnown") else None, True, True, combat)
        own_faction = factions.get(own.get("factionTemplate"))
        for npc in creatures:
            if npc.get("present") is not True or not npc.get("guid"): continue
            g = guid(npc["guid"])
            # Never assign a guardian/pet to a party member from an entry or name.
            if int(g)>>48 != 0xf130 or not npc.get("unitFlagsKnown") or npc.get("unitFlags", 0)&8: continue
            rx = relation(own_faction, factions.get(npc.get("factionTemplate"))) if npc.get("factionTemplateKnown") else None
            attack = npc.get("attackObservation", {})
            victim = (attack.get("victimGuid") if attack.get("victimKnown") else None) if encounter is not None else (
                npc.get("attackVictimGuid") if npc.get("attackVictimKnown") else None)
            if rx is None and str(victim) in members:
                rx = 0x40
            if rx is not None:
                template = (encounter or {}).get("creatureTemplates", {}).get(str(npc.get("templateEntry")), {})
                name = template.get("name") if template.get("entry") == npc.get("entry") == npc.get("templateEntry") else None
                self.units[g] = [hex_guid(g), name or hex_guid(g), 0xa08 | rx]
        for g, player in players.items():
            if g in self.units or not group.get("known"): continue
            rx = relation(own_faction, factions.get(player.get("factionTemplate")))
            if rx is not None:
                self.units[g] = [hex_guid(g), hex_guid(g), 0x508 | rx]


class StockRecount:
    def __init__(self, lua, addon, observer, reporting=False):
        files = {f:(Path(addon)/f).read_bytes() for f in FILES}
        self.manifest = {f:hashlib.sha256(data).hexdigest() for f,data in files.items()}
        self.report_hash = None
        if reporting and (Path(addon)/"GUI_Main.lua").is_file():
            files["GUI_Main.lua"] = (Path(addon)/"GUI_Main.lua").read_bytes()
            self.report_hash = hashlib.sha256(files["GUI_Main.lua"]).hexdigest()
        argv = [str(lua), str(Path(__file__).with_name("recount_collector.lua")), str(addon), hex_guid(observer), "--source-stdin"]
        self.p = subprocess.Popen(argv + ([self.report_hash] if self.report_hash else []),
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, encoding="utf-8")
        # Execute exactly the bytes identified in the view, including old DOS
        # line endings. Updating an installed addon cannot split this read from its hash.
        for name,data in files.items():
            self.p.stdin.buffer.write(f"{name}\t{len(data)}\n".encode() + data)
        self.p.stdin.buffer.flush()
        startup = self.p.stdout.readline().strip().split("\t")
        if len(startup) != 2 or startup[0] != "READY":
            self.close()
            raise ValueError("stock Recount startup failed")
        self.revision = int(startup[1])

    def write(self, input_commands):
        self.p.stdin.write(input_commands)

    def read(self):
        self.write("READ\n")
        self.p.stdin.flush()
        header = self.p.stdout.readline().strip().split("\t")
        if len(header) != 5 or header[0] != "VIEW":
            raise ValueError("stock Recount did not provide a view")
        sets = {k: [] for k in ("CurrentFightData", "LastFightData", "OverallData")}
        report, report_error, retired = None, None, None
        for line in self.p.stdout:
            fields = line.rstrip("\n").split("\t")
            if fields == ["END"]: break
            if len(fields) == 3 and fields[0] == "REPORT_RETIRED":
                retired = dict(fight=int(fields[1]), reason=fields[2])
                continue
            if len(fields) == 2 and fields[0] == "REPORT_ERROR":
                report_error = unquote(fields[1])
                continue
            if fields[0] == "PARTY" and len(fields) >= 6 and self.report_hash:
                report = dict(fight=int(fields[1]), party=unquote(fields[2]), language=fields[3],
                              lines=[unquote(value) for value in fields[4:]], formatterSha256=self.report_hash)
                continue
            if len(fields) != 6 or fields[0] != "ROW" or fields[1] not in sets:
                raise ValueError("invalid stock Recount row")
            _, which, g, name, damage, dps = fields
            sets[which].append(dict(guid=str(int(unquote(g), 16)), name=unquote(name),
                                    damage=int(damage), dps=float(dps)))
        else:
            raise ValueError("stock Recount worker exited before end of view")
        for rows in sets.values():
            rows.sort(key=lambda row: (-row["damage"], row["guid"]))
        result = dict(available=True, addon="Recount", addonRevision=int(header[1]), completedFights=int(header[2]),
                      inCombat=header[3]=="1", mergePets=header[4]=="1", sets=sets)
        if report:
            result["partyReport"] = report
        elif report_error:
            result["partyReporting"] = dict(phase="formatter_unavailable", reason=report_error)
        if retired:
            result["retiredPartyReport"] = retired
        return result

    def close(self):
        if self.p.stdin:
            try: self.p.stdin.close()
            except BrokenPipeError: pass
        self.p.stdout.close()
        self.p.wait()


class ObserverMeter:
    def __init__(self, observer, sid, after, lua, addon, factions=None, state_dir=None, own_name=None, report_language=None):
        self.observer, self.sid, self.own_name = guid(observer), sid, own_name
        if not isinstance(sid, str) or not sid:
            raise ValueError("missing observer session")
        self.factions = factions or {}
        self.report_language = report_language
        self.lua = StockRecount(lua, addon, self.observer, bool(report_language))
        self.scene, self.cursor = None, int(decimal(after))
        self.last_scene_input = None
        self.first, self.clock = self.cursor, 0
        self.counts = Counter()
        self.db, self.input_id = None, 0
        if state_dir:
            Path(state_dir).mkdir(parents=True, exist_ok=True)
            filename = hashlib.sha256((self.observer + "\0" + sid).encode()).hexdigest() + ".sqlite3"
            self.db = sqlite3.connect(Path(state_dir)/filename)
            self.db.executescript("CREATE TABLE IF NOT EXISTS header (single INTEGER PRIMARY KEY CHECK(single=1), body TEXT NOT NULL);"
                "CREATE TABLE IF NOT EXISTS input (id INTEGER PRIMARY KEY, cursor INTEGER, clock INTEGER, commands TEXT, stats TEXT, scene TEXT);")
            adapter = {f: hashlib.sha256(Path(__file__).with_name(f).read_bytes()).hexdigest()
                       for f in ("actor_recount.py","recount_events.py","recount_collector.lua")}
            binding = [self.observer, sid, self.lua.manifest, adapter]
            with self.db:
                self.db.execute("BEGIN IMMEDIATE")
                h = self.db.execute("SELECT body FROM header").fetchone()
                if h:
                    old = json.loads(h[0])
                    if old[:-1] != binding:
                        if old[:-1] != [*binding[:3], PRE_REPORT_ADAPTER]:
                            self.lua.close()
                            raise ValueError("stored Recount observer/addon/adapter mismatch")
                        # Legacy commands still replay verbatim. None has reporting enabled.
                        self.db.execute("CREATE TABLE IF NOT EXISTS prior_binding (body TEXT PRIMARY KEY)")
                        self.db.execute("INSERT INTO prior_binding VALUES (?)", (h[0],))
                        self.db.execute("UPDATE header SET body=?", (json.dumps([*binding, old[-1]]),))
                    self.first = self.cursor = old[-1]
                else:
                    self.db.execute("INSERT INTO header VALUES (1,?)", (json.dumps([*binding, self.first]),))
            for self.input_id, self.cursor, self.clock, commands, stats, projection in self.db.execute(
                    "SELECT id,cursor,clock,commands,stats,scene FROM input ORDER BY id"):
                self.lua.write(commands)
                self.counts.update(json.loads(stats))
                if projection is not None: self.last_scene_input = projection or None
            if self.last_scene_input:
                self.scene = Scene.restore(self.last_scene_input)

    def save(self, commands, cursor, clock, counts, projection=None):
        if self.db:
            with self.db:
                self.db.execute("BEGIN IMMEDIATE")
                head = self.db.execute("SELECT COALESCE(MAX(id),0) FROM input").fetchone()
                if head[0] != self.input_id:
                    raise ValueError("another reader advanced this observer's Recount cursor")
                written = self.db.execute("INSERT INTO input(cursor,clock,commands,stats,scene) VALUES(?,?,?,?,?)",
                                          (cursor, clock, commands, json.dumps(counts), projection))
            self.input_id = written.lastrowid
        self.counts.update(counts)
        self.cursor, self.clock = cursor, clock
        self.lua.write(commands)

    def forget_scene(self):
        if self.scene is not None:
            self.save(command("LOST_PARTY"), self.cursor, self.clock, {}, projection="")
            self.scene = self.last_scene_input = None

    def observe(self, sample):
        if "head" in sample:
            head = sample["head"]
            self.check_body(head)
            if int(decimal(head.get("latestSequence", 0))) != self.cursor:
                raise ValueError("World/Party observations must be applied at their actual combat journal head")
        elif "encounter" not in sample:
            raise ValueError("a headless historical sample requires a scoped Actions encounter observation")
        scene = Scene(self.observer, self.sid, sample, self.factions, self.own_name)
        before = int(decimal(sample["beforeUnixMs"]))
        after = int(decimal(sample["afterUnixMs"]))
        if before > after:
            raise ValueError("invalid World/Party observation interval")
        # An RPC may receive H+1 after its journal head H was sampled, but
        # before the response reaches the host. Never advance past H's lower
        # sampling bound, or backwards past the last event actually delivered.
        at = max(self.clock, before if "head" in sample else after)
        projection = scene.stored()
        changed = self.last_scene_input != projection
        # Store a timer tick when needed to close an actual fight, or a changed
        # Unit* sample. An idle host need not append a record every second.
        if changed or self.lua_in_combat():
            source = "timedEncounterSamples" if "head" not in sample else "partySamples"
            tick = command("TICK", at, scene.known_combat, self.lua.report_hash, self.report_language)
            self.save(scene.commands + tick, self.cursor, at, {source:1}, projection if changed else None)
            self.last_scene_input = projection
        self.scene = scene

    def lua_in_combat(self):
        self.lua.write("ACTIVE\n")
        self.lua.p.stdin.flush()
        value = self.lua.p.stdout.readline().strip()
        if value not in ("0", "1"):
            raise ValueError("installed Recount failed to report combat state")
        return value == "1"

    def check_body(self, response):
        if response.get("sessionId") != self.sid or guid(response.get("selfGuid")) != self.observer:
            raise ValueError("foreign Recount combat response")

    def events(self, rows):
        counts, commands, clock, seq = Counter(), [], self.clock, self.cursor
        for row in rows:
            if int(decimal(row["sequence"])) != seq + 1:
                raise ValueError("Recount sequence gap or duplicate")
            seq += 1
            result, reason = damage_args(row, public_spell_names())
            if reason:
                counts[reason] += 1
                continue
            src, dst = str(row["sourceGuid"]), str(row["targetGuid"])
            units = self.scene.units if self.scene else {}
            if src not in units or dst not in units:
                counts["effect_missing_observed_unit_or_reaction"] += 1
                continue
            at = int(decimal(row.get("receivedAtUnixMs", 0)))
            if not at:
                counts["effect_clock_unavailable"] += 1
                continue
            if at < clock:
                counts["monotonicReceiveClockAdjustments"] += 1
                at = clock
            mode, args = result
            commands.append(command("EVENT", at, mode, *units[src], *units[dst], *args))
            counts[mode] += 1
            clock = at
        if seq != self.cursor:
            self.save("".join(commands), seq, clock, counts)

    def snapshot(self):
        return dict(self.lua.read(), sessionId=self.sid, selfGuid=self.observer,
            afterSequence=str(self.first), throughSequence=str(self.cursor), inputCounts=dict(self.counts),
            timeSource="observer packet receive timestamps and observed party combat polls",
            inputCoverage="decoded melee, spell, periodic, shield and healing effects with observed identity and reaction",
            petOwnership="unavailable from these World/Party fields",
            rawEvidence=dict(method="buddy-world.combat_events", sessionId=self.sid, afterSequence=str(self.first)))

    def close(self):
        self.lua.close()
        if self.db: self.db.close()


def replay(capture, lua, addon, factions):
    meter = ObserverMeter(capture["selfGuid"], capture["sessionId"], capture["startAfterSequence"], lua, addon,
                          factions, own_name=capture.get("actor"))
    try:
        samples = iter(capture["samples"])
        sample = next(samples, None)
        end = int(decimal(capture["frozenThroughSequence"]))
        if not sample or ("head" in sample and int(decimal(sample["head"].get("latestSequence", 0))) != meter.cursor):
            raise ValueError("observer capture lacks its starting boundary")
        def due(s, next_ms=None):
            if "head" in s:
                return int(decimal(s["head"].get("latestSequence", 0))) == meter.cursor
            return next_ms is None or int(decimal(s["afterUnixMs"])) < next_ms
        for page in capture["pages"]:
            meter.check_body(page)
            raw = page.get("events", [])
            nxt = int(decimal(page.get("nextSequence", meter.cursor)))
            if nxt > int(decimal(page.get("latestSequence", 0))) or (raw and int(decimal(raw[-1]["sequence"])) != nxt):
                raise ValueError("inconsistent native Recount page tail")
            rows = [r for r in raw if int(decimal(r["sequence"])) <= end]
            for row in rows:
                while sample and due(sample, int(decimal(row["receivedAtUnixMs"]))):
                    meter.observe(sample)
                    sample = next(samples, None)
                meter.events([row])
        while sample and due(sample):
            meter.observe(sample)
            sample = next(samples, None)
        if meter.cursor != end or sample:
            raise ValueError("Recount capture has missing or unordered samples/events")
        return dict(meter.snapshot(), addonSourceHashes=meter.lua.manifest)
    finally:
        meter.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--input", required=True, type=argparse.FileType("r"))
    parser.add_argument("--lua", required=True)
    parser.add_argument("--addon-dir", required=True)
    parser.add_argument("--factions", help="stock FactionTemplate.dbc")
    args = parser.parse_args()
    print(json.dumps(replay(json.load(args.input), args.lua, args.addon_dir, faction_rows(args.factions))))
