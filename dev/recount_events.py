"""Translate received Wrath damage effects to the arguments consumed by Recount."""
import base64
import struct


def guid(value):
    value = str(value)
    if not value.isascii() or not value.isdecimal() or value != str(int(value)) or not 0 < int(value) < 2**64:
        raise ValueError("invalid uint64 GUID")
    return value


def hex_guid(value):
    return f"0x{int(guid(value)):016X}"


class Packet:
    def __init__(self, payload):
        self.raw = base64.b64decode(payload, validate=True)
        self.at = 0

    def read(self, layout):
        layout = struct.Struct("<" + layout)
        values = layout.unpack_from(self.raw, self.at)
        self.at += layout.size
        return values

    def packed(self):
        mask, = self.read("B")
        out = 0
        for n in range(8):
            if mask & (1 << n):
                part, = self.read("B")
                if not part:
                    raise ValueError("noncanonical packed GUID")
                out |= part << (n * 8)
        return out


def damage_args(row, spell_names):
    """Return checked effect arguments. PacketCaster/target/amount must match World."""
    op = row.get("opcode")
    if row.get("malformed"):
        return None, "malformed_native_event"
    if row.get("kind") not in ("melee_damage", "spell_damage", "heal"):
        return None, row.get("kind") or "unknown"
    if row.get("amountKnown") is not True:
        return None, "amount_unobserved"
    try:
        p = Packet(row["rawPayload"])
        spell, school = 0, None
        if op == 0x14a:
            flags, = p.read("I")
            src, dst = p.packed(), p.packed()
            amount, over, count = p.read("IiB")
            if count not in (1, 2):
                raise ValueError("bad subswing count")
            schools = [p.read("IfI") for _ in range(count)]
            if sum(s[2] for s in schools) != amount or any(v != float(d) for _, v, d in schools):
                raise ValueError("bad subswing damages")
            school = 0
            for entry, _, _ in schools:
                school |= entry
            absorbed = sum(p.read("I" * count)) if flags & 0x60 else None
            resisted = sum(p.read("I" * count)) if flags & 0x180 else None
            state, _, _ = p.read("BII")
            blocked = p.read("I")[0] if flags & 0x2000 else None
            if flags & 0x800000:
                p.read("I")
            ev, expected = "SWING_DAMAGE", "melee_damage"
            args = [amount, over, school, resisted, blocked, absorbed,
                    bool(flags & 0x200), bool(flags & 0x10000), bool(flags & 0x20000)]
            if not amount:
                miss = ("MISS" if flags & 0x10 else {2:"DODGE", 3:"PARRY", 5:"BLOCK",
                        6:"EVADE", 7:"IMMUNE", 8:"DEFLECT"}.get(state))
                if not miss:
                    miss = "ABSORB" if absorbed else "RESIST" if resisted else None
                if not miss:
                    return None, "zero_swing_result_unresolved"
                ev, args = "SWING_MISSED", [miss, absorbed or resisted or blocked]
        elif op == 0x250:
            dst, src = p.packed(), p.packed()
            spell, amount, over, school, absorbed, resisted, _, _, blocked, hit, _ = p.read("IIiBIIBBIIB")
            ev, expected = "SPELL_DAMAGE", "spell_damage"
            args = [amount, over, school, resisted or None, blocked or None, absorbed or None, bool(hit & 2), None, None]
        elif op == 0x24f:
            src, dst, spell, amount, over, school = p.read("QQIIiI")
            ev, expected = "DAMAGE_SHIELD", "spell_damage"
            args = [amount, over, school, None, None, None, None, None, None]
        elif op == 0x24e:
            dst, src = p.packed(), p.packed()
            spell, count, aura = p.read("III")
            if count != 1 or aura not in (3, 89, 8, 20):
                return None, "unsupported_periodic_effect"
            if aura in (3, 89):
                amount, over, school, absorbed, resisted, crit = p.read("IiIIIB")
                ev, expected = "SPELL_PERIODIC_DAMAGE", "spell_damage"
                args = [amount, over, school, resisted or None, None, absorbed or None, bool(crit), None, None]
            else:
                total, over, absorbed, crit = p.read("IIIB")
                amount = total - over
                ev, expected = "SPELL_PERIODIC_HEAL", "heal"
                args = [total, over, absorbed or None, bool(crit)]
        elif op == 0x150:
            dst, src = p.packed(), p.packed()
            spell, total, over, absorbed, crit, _ = p.read("IIIIBB")
            amount = total - over
            ev, expected = "SPELL_HEAL", "heal"
            args = [total, over, absorbed or None, bool(crit)]
        else:
            return None, "unsupported_effect_opcode"
        if (p.at != len(p.raw) or str(src) != guid(row["sourceGuid"]) or str(dst) != guid(row["targetGuid"])
                or spell != row.get("spellId", 0) or amount != row.get("amount", 0) or expected != row["kind"]):
            raise ValueError("wire and decoded effect disagree")
        if spell:
            args = [spell, spell_names.get(spell) or f"Spell #{spell}", school, *args]
        return (ev, args), None
    except (KeyError, ValueError, TypeError, struct.error):
        return None, "invalid_or_disagreeing_wire_effect"
