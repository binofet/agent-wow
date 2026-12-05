"""Normalize a narrow set of regular-client Wrath 12340 combat-log events.

The pre-hideCaster base has eight fields counting the local timestamp. Names,
localized failure text, input intent and positions are deliberately not exported.
"""
import csv
import re


_PHASES = {
    "SWING_DAMAGE": "damage", "RANGE_DAMAGE": "damage",
    "SPELL_DAMAGE": "damage", "SPELL_PERIODIC_DAMAGE": "damage",
    "SWING_MISSED": "miss", "RANGE_MISSED": "miss",
    "SPELL_MISSED": "miss", "SPELL_PERIODIC_MISSED": "miss",
    "SPELL_CAST_START": "cast_start", "SPELL_CAST_SUCCESS": "server_launch",
    "SPELL_CAST_FAILED": "rejection", "SPELL_HEAL": "heal",
    "SPELL_PERIODIC_HEAL": "heal", "SPELL_INTERRUPT": "interrupt",
    "SPELL_AURA_APPLIED": "aura_applied", "SPELL_AURA_REFRESH": "aura_refresh",
    "SPELL_AURA_REMOVED": "aura_removed", "SPELL_AURA_BROKEN": "aura_break",
    "SPELL_AURA_BROKEN_SPELL": "aura_break", "SPELL_DISPEL": "dispel",
    "PARTY_KILL": "death", "UNIT_DIED": "death",
}
_TIMESTAMP = re.compile(
    r"(?P<timestamp>(?P<month>[0-9]{1,2})/(?P<day>[0-9]{1,2}) "
    r"(?P<hour>[0-9]{2}):(?P<minute>[0-9]{2}):(?P<second>[0-9]{2})\.[0-9]{3})  "
    r"(?P<body>.*)\Z"
)
_MISSES = frozenset(("ABSORB", "BLOCK", "DEFLECT", "DODGE", "EVADE", "IMMUNE",
                     "MISS", "PARRY", "REFLECT", "RESIST", "TEMPIMMUNE"))


def _bad():
    # Never put source text, names or localized game messages in exceptions.
    raise ValueError("malformed Wrath combat-log event")


def _uint(value, maximum=2**32 - 1, hexadecimal=False):
    pattern = r"0x[0-9A-Fa-f]+" if hexadecimal else r"[0-9]+"
    if len(value) > 10 or not re.fullmatch(pattern, value):
        _bad()
    number = int(value, 16 if hexadecimal else 10)
    if number > maximum:
        _bad()
    return number


def _school(value):
    return _uint(value, hexadecimal=value.startswith("0x"))


def _guid(value):
    if value == "nil":
        return None
    if not re.fullmatch(r"0x[0-9A-Fa-f]{1,16}", value):
        _bad()
    number = int(value, 16)
    return str(number) if number else None


def _optional_amount(value):
    return None if value == "nil" else _uint(value)


def _boolean(value):
    if value not in ("nil", "0", "1"):
        _bad()
    return None if value == "nil" else value == "1"


def _length(values, *expected):
    if len(values) not in expected:
        _bad()


def _spell(values, row, key="spellId"):
    _length(values, 3)
    spell = None if values[0] == "nil" else _uint(values[0])
    _school(values[2])
    if spell:
        row[key] = spell


def parse_combat_line(line: str) -> dict | None:
    """Parse one complete legacy log line; unsupported events return None.

    sourceTimestampLocal is the exact logged month/day and local time. Its year,
    timezone and UTC equivalent are unknown. A cast launch is not an impact, an
    aura is not automatically crowd control, and a death is not a dungeon clear.
    """
    if not isinstance(line, str) or len(line) > 65536:
        _bad()
    if line.endswith("\n"):
        line = line[:-1]
        if line.endswith("\r"):
            line = line[:-1]
    if not line:
        return None
    if "\n" in line or "\r" in line or "\x00" in line:
        _bad()
    match = _TIMESTAMP.fullmatch(line)
    if not match:
        _bad()
    month, day, hour, minute, second = (int(match[k]) for k in
                                      ("month", "day", "hour", "minute", "second"))
    # February 29 remains possible because the log does not supply a year.
    if (not 1 <= month <= 12 or not 1 <= day <= (31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31)[month - 1]
            or hour > 23 or minute > 59 or second > 59):
        _bad()
    try:
        fields = next(csv.reader([match["body"]], strict=True))
    except (csv.Error, StopIteration):
        raise ValueError("malformed Wrath combat-log event") from None
    if not fields or fields[0] not in _PHASES:
        return None
    if len(fields) < 7:
        _bad()
    event = fields[0]
    # Validate both flag fields so newer hideCaster/raid-flag layouts cannot
    # accidentally shift a name, GUID or payload into another field.
    source, target = _guid(fields[1]), _guid(fields[4])
    _uint(fields[3], hexadecimal=True)
    _uint(fields[6], hexadecimal=True)
    row = dict(sourceTimestampLocal=match["timestamp"], event=event,
               phase=_PHASES[event], sourceGuid=source, targetGuid=target)
    values = fields[7:]
    phase = row["phase"]
    if phase == "death":
        _length(values, 0)
        return row
    if not event.startswith("SWING_"):
        if len(values) < 3:
            _bad()
        _spell(values[:3], row)
        values = values[3:]
    if phase in ("cast_start", "server_launch"):
        _length(values, 0)
    elif phase == "rejection":
        _length(values, 1)  # The one localized failure string is discarded.
    elif phase == "damage":
        _length(values, 9)
        row["amount"] = _uint(values[0])
        row["overkill"] = -1 if values[1] == "-1" else _uint(values[1])
        _school(values[2])
        for name, value in zip(("resisted", "blocked", "absorbed"), values[3:6]):
            number = _optional_amount(value)
            if number is not None:
                row[name] = number
        for name, value in zip(("critical", "glancing", "crushing"), values[6:]):
            flag = _boolean(value)
            if flag is not None:
                row[name] = flag
    elif phase == "miss":
        _length(values, 1, 2)
        if values[0] not in _MISSES:
            _bad()
        row["miss"] = values[0]
        if len(values) == 2:
            amount = _optional_amount(values[1])
            if amount is not None:
                row["missedAmount"] = amount
    elif phase == "heal":
        _length(values, 4)
        amount, overheal = _uint(values[0]), _uint(values[1])
        if overheal > amount:
            _bad()
        row.update(amount=amount, overheal=overheal, effectiveAmount=amount - overheal)
        absorbed, critical = _optional_amount(values[2]), _boolean(values[3])
        if absorbed is not None:
            row["absorbed"] = absorbed
        if critical is not None:
            row["critical"] = critical
    elif phase == "interrupt":
        _spell(values, row, "extraSpellId")
    else:
        if event in ("SPELL_AURA_BROKEN_SPELL", "SPELL_DISPEL"):
            _length(values, 4)
            _spell(values[:3], row, "extraSpellId")
            values = values[3:]
        _length(values, 1)
        if values[0] not in ("BUFF", "DEBUFF"):
            _bad()
        row["auraType"] = values[0]
    return row
