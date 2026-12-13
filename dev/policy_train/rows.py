"""Reader for policy training recordings (format policy-rows-v1).

The format is described in docs/policy-interface.md, section 8. This module
needs only the standard library, so anything can load rows without a training
stack installed.

    for row in rows("/var/lib/buddy-policy-record"):
        row["obs"], row["act"], row["outcome"], row["source"]

A row is one tick: the observation as the tick starts, the action taken
during it, and (joined here) the final outcome of that action if it pressed
something.
"""
import glob
import gzip
import subprocess

try:
    from compression import zstd as _zstd  # Python 3.14 and later
    CUT_SHORT = (EOFError, _zstd.ZstdError)
except ImportError:
    _zstd = None
    CUT_SHORT = (EOFError,)
import json
import os

FORMAT = "policy-rows-v1"
SCHEMA_VERSION = 1


def episodes(root):
    """Every episode directory under root, in path order."""
    found = {os.path.dirname(path) for extension in (".gz", ".zst")
             for path in glob.glob(os.path.join(root, "**", "seg-*.ndjson" + extension), recursive=True)}
    return sorted(found)


def segments(episode):
    """An episode's segment files in order. A segment is gzip or zstd."""
    return sorted(path for path in glob.glob(os.path.join(episode, "seg-*.ndjson.*")) if path.endswith((".ndjson.gz", ".ndjson.zst")))


class _ZstdPipe:
    """Lines of a zstd file through the zstd command, for a Python that has
    no zstd module (the standard library has one from 3.14)."""

    def __init__(self, path):
        self.process = subprocess.Popen(["zstd", "-dc", "--", path], stdout=subprocess.PIPE, stderr=subprocess.DEVNULL)

    def __enter__(self):
        return self.process.stdout

    def __exit__(self, *_):
        self.process.stdout.close()
        self.process.wait()


def open_segment(path):
    """Open a segment for reading as bytes, one record per line. A stream
    that ends early (a recording still being written, or cut short) raises
    one of CUT_SHORT or simply ends; what was read before stands."""
    if path.endswith(".gz"):
        return gzip.open(path, "rb")
    if _zstd is not None:
        return _zstd.open(path, "rb")
    return _ZstdPipe(path)


def records(episode):
    """Yield every record of one episode in file order.

    A segment cut off mid-line (a crash, a full disk) is read up to its last
    complete line. Raw observation events are yielded as stored, that is as
    deltas; training needs rows, which are always complete.
    """
    for segment in segments(episode):
        try:
            with open_segment(segment) as lines:
                for index, line in enumerate(lines):
                    try:
                        record = json.loads(line)
                    except ValueError:
                        break  # truncated tail
                    if index == 0:
                        if record.get("t") != "header" or record.get("format") != FORMAT:
                            raise ValueError("%s: not a %s segment" % (segment, FORMAT))
                        if record.get("schema_version") != SCHEMA_VERSION:
                            raise ValueError("%s: unknown schema_version %r" % (segment, record.get("schema_version")))
                    yield record
        except CUT_SHORT:
            continue  # the compressed stream ended early; what was read stands


def rows(root, sources=None):
    """Yield every row under root with its outcome and episode header joined.

    sources, when given, keeps rows whose source starts with one of the
    prefixes ("human", "lua:", "nn:"). Each yielded row gains:

      outcome   the last outcome record for its action_id, or None
      header    the episode's header record (body_guid, observer_guid, …)
      shadow    the action of the policy that did not act this tick, or None
    """
    for episode in episodes(root):
        final, shadows, header = {}, {}, None
        for record in records(episode):
            kind = record.get("t")
            if kind == "outcome":
                final[record["action_id"]] = record
            elif kind == "shadow" and record.get("act") is not None:
                shadows[record["tick"]] = record
            elif kind == "header" and header is None:
                header = record
        for record in records(episode):
            if record.get("t") != "row":
                continue
            if sources and not any(record.get("source", "").startswith(prefix) for prefix in sources):
                continue
            record["outcome"] = final.get(record.get("action_id"))
            record["shadow"] = shadows.get(record["tick"])
            record["header"] = header
            yield record


def button_label(action):
    """The button as one label: none, attack, stop_attack, spell:<id>, …"""
    button = (action or {}).get("button") or {}
    kind = button.get("kind") or "none"
    if kind == "spell":
        return "spell:%d" % button.get("id", 0)
    if kind == "aux":
        return "aux:%s" % button.get("aux", "")
    return kind


def target_slot(action):
    """The targeted unit slot: 0 for self, a slot number, or None for no target."""
    target = (action or {}).get("target") or {}
    if target.get("kind") == "self":
        return 0
    if target.get("kind") == "unit":
        return target.get("slot")
    return None
