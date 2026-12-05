"""Read-only evidence ingestion; this module makes no gameplay decisions."""
import argparse
from datetime import datetime, timezone
import json
import os
from pathlib import Path
import re
import stat
import time

from demonstration_events import parse_combat_line
from recount_events import damage_args, guid


MAX_LINE = 64 * 1024


def integer(value, minimum=0):
    if isinstance(value, bool) or not re.fullmatch(r"0|[1-9][0-9]*", str(value)):
        raise ValueError("invalid evidence integer")
    value = int(value)
    if not minimum <= value < 2**64:
        raise ValueError("evidence integer out of range")
    return value


def utc_now():
    return datetime.now(timezone.utc).isoformat()


class NativeJournal:
    """One operator-bound observer, never combined with a second observer.

    Durable rows have no session/body header. The separate curated binding is
    mandatory; it is a declaration, not identity evidence contained in each row.
    A file discontinuity ends ingestion and requires a new owner binding.
    """
    def __init__(self, binding):
        self.path = Path(binding["journalPath"]) if binding.get("journalPath") else None
        self.subject = guid(binding["subjectGuid"])
        self.observer = guid(binding["selfGuid"])
        self.session = binding["sessionId"]
        if ((self.path is not None and not self.path.is_absolute()) or
                not isinstance(self.session, str) or not self.session):
            raise ValueError("native journal requires an absolute path and current session")
        observed = datetime.fromisoformat(binding["observedAtUtc"])
        if observed.utcoffset() is None:
            raise ValueError("native binding needs an explicit observation timezone")
        self.binding = dict(sessionId=self.session,
                            selfGuid=self.observer, subjectGuid=self.subject,
                            observedAtUtc=binding["observedAtUtc"],
                            identityEvidence="operator_binding; durable_rows_have_no_session_header")
        if self.path:
            self.binding["journalPath"] = str(self.path)
        self.actors = {self.subject, self.observer, *(guid(g) for g in binding.get("actorGuids", []))}
        self.related = set()
        self.sequence = 0

    def parse(self, line):
        row = json.loads(line)
        if not isinstance(row, dict):
            raise ValueError("native journal row must be an object")
        if (row.get("sessionId", self.session) != self.session or
                guid(row.get("selfGuid", self.observer)) != self.observer):
            raise ValueError("native journal body/session mismatch")
        sequence = integer(row["sequence"], 1)
        if sequence <= self.sequence:
            # The durable writer is strictly sequential; a regression can be a
            # new body at the same path. Never silently discard it as a replay.
            raise ValueError("native journal sequence regression or duplicate")
        out = []
        if sequence != self.sequence + 1:
            out.append(dict(type="coverage_gap", reason="native_sequence_gap",
                            fromSequence=str(self.sequence + 1), throughSequence=str(sequence - 1)))
        self.sequence = sequence
        source = guid(row["sourceGuid"]) if row.get("sourceGuid") not in (None, "0", 0) else None
        target = guid(row["targetGuid"]) if row.get("targetGuid") not in (None, "0", 0) else None
        if row.get("malformed") and source is None and target is None:
            return out + [dict(type="coverage_uncertainty", reason="malformed_native_event_actor_unknown",
                               sourceSequence=str(sequence),
                               receivedAtUnixMs=str(integer(row["receivedAtUnixMs"], 1)))]
        if source in self.actors and target and target not in self.actors:
            self.related.add(target)
        if target in self.actors and source and source not in self.actors:
            self.related.add(source)
        if len(self.related) > 4096:
            raise ValueError("witnessed destination bound exceeded")
        if not ({source, target} & (self.actors | self.related)):
            return out
        common = dict(type="observation", sourceSequence=str(sequence), sourceGuid=source,
                      targetGuid=target, receivedAtUnixMs=str(integer(row["receivedAtUnixMs"], 1)))
        kind = row.get("kind")
        if row.get("malformed"):
            return out + [dict(common, phase="unknown", reason="malformed_native_event")]
        if kind in ("melee_damage", "spell_damage", "heal"):
            checked, reason = damage_args(row, {})
            if checked is None:
                return out + [dict(common, phase="unknown", reason=reason)]
            event, args = checked
            fields = args[3:] if event.startswith("SPELL_") or event == "DAMAGE_SHIELD" else args
            evidence = dict(common, event=event, phase="miss" if event.endswith("MISSED") else
                            "heal" if kind == "heal" else "damage")
            if row.get("spellId"):
                evidence["spellId"] = integer(row["spellId"], 1)
            if evidence["phase"] == "miss":
                evidence["miss"] = fields[0]
            else:
                evidence["amount"] = fields[0]
                if kind == "heal":
                    evidence.update(overheal=fields[1], effectiveAmount=integer(row.get("amount", 0)))
                else:
                    evidence["overkill"] = fields[1]
            return out + [evidence]
        phases = dict(cast_start="cast_start", cast_go="server_launch", cast_failure="rejection", death="death")
        if kind not in phases:
            return out + [dict(common, phase="unknown", reason="unsupported_native_event")]
        evidence = dict(common, event=kind, phase=phases[kind])
        if kind.startswith("cast_"):
            evidence["spellId"] = integer(row["spellId"], 1)
        if kind == "cast_go":
            evidence["effectConfirmed"] = False
        if kind == "cast_failure" and row.get("resultKnown") is True:
            evidence["result"] = integer(row.get("result", 0))
        return out + [evidence]


class SourceTail:
    """Bounded complete-line reader. Replacement/truncation is a fatal gap."""
    def __init__(self, path, from_end=False):
        self.path, self.from_end = Path(path), from_end
        self.file = None
        self.discard_initial = False

    def open(self):
        fd = os.open(self.path, os.O_RDONLY | os.O_NONBLOCK)
        self.file = os.fdopen(fd, "rb")
        info = os.fstat(self.file.fileno())
        if not stat.S_ISREG(info.st_mode):
            self.close()
            raise ValueError("source must be a regular file")
        self.identity = (info.st_dev, info.st_ino)
        self.offset = info.st_size if self.from_end else 0
        if self.offset:
            self.file.seek(self.offset - 1)
            self.discard_initial = self.file.read(1) != b"\n"
        self.file.seek(self.offset)
        return dict(type="source_open", device=info.st_dev, inode=info.st_ino,
                    sourceOffset=self.offset, coverage="from_current_end" if self.from_end else "from_file_start",
                    initialPartialLine=self.discard_initial)

    def read(self):
        info = self.path.stat()
        if (info.st_dev, info.st_ino) != self.identity or info.st_size < self.file.tell():
            raise ValueError("source replaced or truncated; rebind required")
        start = self.file.tell()
        raw = self.file.readline(MAX_LINE + 1)
        if len(raw) > MAX_LINE:
            raise ValueError("source line exceeds evidence size limit")
        if not raw.endswith(b"\n"):
            self.file.seek(start)
            return None
        end = self.file.tell()
        self.offset = end
        if self.discard_initial:
            self.discard_initial = False
            return start, end, None
        return start, end, raw.decode("utf-8").rstrip("\r\n")

    def close(self):
        if self.file:
            self.file.close()
            self.file = None


def ingest(args):
    rpc_binding = json.loads(args.rpc_binding.read_text()) if getattr(args, "rpc_binding", None) else None
    native = NativeJournal(json.loads(args.native_binding.read_text())) if args.native_binding else None
    path = native.path if native else args.combat_log
    subject = native.subject if native else guid(rpc_binding["subjectGuid"] if rpc_binding else args.subject_guid)
    if path and path.resolve() == args.output.resolve():
        raise ValueError("output cannot be the input source")
    flags = os.O_WRONLY | os.O_CREAT | os.O_EXCL
    with os.fdopen(os.open(args.output, flags, 0o600), "w", encoding="utf-8") as output:
        def write(row):
            output.write(json.dumps(dict(row, ingestedAtUtc=utc_now()), separators=(",", ":")) + "\n")
            output.flush()
        write(dict(type="header", format="warcraft-buddy-demonstration-evidence-v1", runId=args.run_id,
                   sourceKind="native_public_observer" if rpc_binding else
                   "native_combat_journal" if native else "regular_client_combat_log",
                   sourcePath=str(path.resolve()) if path else None, subjectGuid=subject,
                   observerBinding=native.binding if native else None,
                   humanControl="not_established_by_feed", intent="unavailable",
                   position="companion_observations_with_age_and_estimation_flags" if rpc_binding else "unavailable",
                   dungeonCompletion="not_inferred",
                   eventScope="declared_party_and_witnessed_destinations" if native or rpc_binding else "subject_direct_events",
                   timeBasis="observer_receive_wall_clock" if native or rpc_binding else "source_local_time_without_year_or_timezone"))
        if rpc_binding:
            from demonstration_observer import observe
            try:
                return observe(rpc_binding, write, once=args.once)
            finally:
                output.flush()
                os.fsync(output.fileno())
        tail = SourceTail(path, args.from_end)
        waiting = False
        try:
            while True:
                if tail.file is None:
                    try:
                        write(tail.open())
                    except FileNotFoundError:
                        if not waiting:
                            write(dict(type="waiting_for_source"))
                            waiting = True
                        if args.once:
                            return 2
                        time.sleep(0.25)
                        continue
                item = tail.read()
                if item is None:
                    if args.once:
                        write(dict(type="snapshot_end", sourceOffset=tail.offset,
                                   pendingPartialLine=tail.file.tell() < path.stat().st_size))
                        return 0
                    time.sleep(0.25)
                    continue
                start, end, line = item
                if line is None:
                    write(dict(type="coverage_gap", reason="initial_partial_line_skipped",
                               sourceOffset=start, sourceEndOffset=end))
                    continue
                rows = native.parse(line) if native else [parse_combat_line(line)]
                for row in rows:
                    if row is None:
                        continue
                    if not native and subject not in (row.get("sourceGuid"), row.get("targetGuid")):
                        continue
                    write(dict(row, type=row.get("type", "observation"), sourceOffset=start, sourceEndOffset=end))
        except KeyboardInterrupt:
            write(dict(type="stopped", reason="operator_interrupt", sourceOffset=getattr(tail, "offset", 0)))
            return 0
        except (OSError, ValueError, KeyError, TypeError) as error:
            # Do not echo source lines, localized failures, names, or JSON text.
            write(dict(type="coverage_gap", reason="source_unavailable_or_invalid", errorType=type(error).__name__,
                       sourceOffset=getattr(tail, "offset", 0)))
            return 2
        finally:
            tail.close()
            output.flush()
            os.fsync(output.fileno())


def main():
    parser = argparse.ArgumentParser(description="Read-only continuous combat evidence; no gameplay input or policy changes.")
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--combat-log", type=Path, help="explicit regular-client WoWCombatLog.txt path")
    source.add_argument("--native-binding", type=Path,
                        help="curated JSON: journalPath, sessionId, selfGuid, subjectGuid, observedAtUtc")
    source.add_argument("--rpc-binding", type=Path,
                        help="curated read-only observer JSON: rpcUrl, sessionId, selfGuid, subjectGuid, groupGuid, observedAtUtc")
    parser.add_argument("--subject-guid", help="decimal GUID; required for a regular-client log")
    parser.add_argument("--run-id", required=True)
    parser.add_argument("--output", type=Path, required=True, help="new private JSONL; existing files are never overwritten")
    parser.add_argument("--from-end", action="store_true", help="observe only new appended complete lines")
    parser.add_argument("--once", action="store_true", help="read current complete lines then stop (not a live monitor)")
    args = parser.parse_args()
    if args.combat_log and not args.subject_guid:
        parser.error("--combat-log requires --subject-guid")
    try:
        return ingest(args)
    except (OSError, ValueError, KeyError, TypeError):
        parser.exit(2, "demonstration ingestion failed; check explicit source/binding/output arguments\n")


if __name__ == "__main__":
    raise SystemExit(main())
