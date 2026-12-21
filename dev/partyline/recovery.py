"""An opt-in systemd OnFailure handoff for one identified public invocation.

No watcher, independent transport, key access or retry loop. A missing end
receipt (including SIGKILL), stopped event or uncertain handoff stays closed.
"""
from contextlib import contextmanager
import ctypes
from dataclasses import replace
from datetime import datetime
from http.client import HTTPSConnection
import json
import math
import os
from pathlib import Path
import re
import subprocess
import time

from . import cli, terminal


class Refused(Exception):
    """Never forward systemd or player text to the launcher."""


def require(value):
    if not value:
        raise Refused


def record(path):
    before = cli.stamp(path)
    data = path.read_bytes()
    require(cli.stamp(path) == before)
    return data


def receipt(run):
    return json.loads(record(run / "ended.json"), object_pairs_hook=cli.unique_fields)


def failed_unit(unit, invocation):
    # The operator pins both values in the handler at enrollment. Never
    # discover a sender by process name or trust a generic nonzero exit.
    require(re.fullmatch(r"party-line-public-[a-zA-Z0-9_-]+[.]service", unit)
            and re.fullmatch(r"[a-f0-9]{32}", invocation))
    evidence = {"MONITOR_UNIT": unit, "MONITOR_INVOCATION_ID": invocation,
                "MONITOR_SERVICE_RESULT": "exit-code", "MONITOR_EXIT_CODE": "exited",
                "MONITOR_EXIT_STATUS": "1"}
    require(all(os.environ.get(k) == v for k, v in evidence.items()))
    expected = {"ActiveState": "failed", "SubState": "failed", "MainPID": "0",
                "InvocationID": invocation, "ExecMainCode": "1", "ExecMainStatus": "1",
                "Result": "exit-code", "Restart": "no", "NRestarts": "0",
                "KillMode": "control-group", "Job": ""}
    fields = ",".join([*expected, "ExecMainPID", "ControlGroup"])
    data = subprocess.check_output(["systemctl", "--user", "show", unit, "--property=" + fields],
                                   text=True, stdin=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    info = dict(line.split("=", 1) for line in data.splitlines())
    require(all(info.get(k) == v for k, v in expected.items()) and int(info["ExecMainPID"]) > 0)
    # A lingering transport or helper can outlive MainPID. A failed
    # cgroup that systemd has already removed has no remaining members.
    group = info["ControlGroup"]
    if group:
        require(group.startswith("/") and Path(group).name == unit and ".." not in Path(group).parts)
        folder = Path("/sys/fs/cgroup") / group.lstrip("/")
        try:
            events = (folder / "cgroup.events").read_text().splitlines()
        except FileNotFoundError:
            require(not os.path.lexists(folder))
        else:
            require("populated 0" in events)
    return info["ExecMainPID"]


def public_player(path, channel, video):
    # Read only public player metadata, without cookies, redirects or
    # account APIs. If either view is ambiguous leave recovery to Coda.
    conn = HTTPSConnection("www.youtube.com")
    try:
        conn.request("GET", path, headers={"User-Agent": "Mozilla/5.0 (X11; Linux x86_64) "
                                         "AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36",
                                         "Cache-Control": "no-cache"})
        response = conn.getresponse()
        require(response.status == 200)
        page = response.read().decode()
    finally:
        conn.close()
    _, found, tail = page.partition("ytInitialPlayerResponse = ")
    require(found)
    player, _ = json.JSONDecoder().raw_decode(tail)
    detail = player["videoDetails"]
    require(player["playabilityStatus"]["status"] == "OK" and detail["videoId"] == video
            and detail["channelId"] == channel and detail["isLive"] is True
            and detail["isPrivate"] is False and detail["title"] == "Party Line")
    return player.get("microformat", {}).get("playerMicroformatRenderer", {}).get("liveBroadcastDetails")


class Handoff:
    def __init__(self, host, locks, run, unit, invocation, channel, video):
        self.host, self.locks, self.run = host, locks, run
        self.unit, self.invocation = unit, invocation
        self.channel, self.video = channel, video
        self.pointer = host.state / "current"
        self.stops = (run / "STOP", run / "STANDBY", host.state / ("cancel-" + run.name))
        self.pointer_version = cli.stamp(self.pointer)
        self.paths = (run / "sender.started", run / "ended.json")
        self.version = tuple(map(cli.stamp, self.paths))
        self.previous = terminal._directory(run)
        self.runs = terminal._directory(run.parent)
        self.withdrawn = False

    def intact(self):
        # Keep the preflight stop latch through the new launcher's final
        # send guard, including the interval when the pointer changes.
        if not self.withdrawn:
            self.withdrawn = self.changed()
        return not self.withdrawn

    def reconcile(self, current=None, locked=None):
        pid = failed_unit(self.unit, self.invocation)
        # The enrolled Laniakea sender owns the state directory and all
        # three original legacy locks. A missing lock is not a free lock.
        require(len(self.locks) == 4
                and all(os.path.samestat(os.fstat(fd), terminal._directory(path)) for path, fd in self.locks)
                and os.path.samestat(self.runs, terminal._directory(self.run.parent))
                and os.path.samestat(self.previous, terminal._directory(self.run))
                and not cli.owned(self.run)
                and record(self.run / "sender.started") == f"{pid} youtube-ongoing\n".encode())
        if current is None:
            require(not cli.owned(self.run.parent) and record(self.pointer) == self.run.name.encode()
                    and cli.stamp(self.pointer) == self.pointer_version)
        else:
            # terminal.run now owns the runs lock and has published its
            # fresh session. The original is still pinned and closed.
            require(current.parent == self.run.parent and current != self.run
                    and os.path.samestat(self.runs, os.fstat(locked))
                    and cli.owned(current) and record(self.pointer) == current.name.encode())
        end = receipt(self.run)
        require(end.get("stopClear") is True and end["senderStarted"] is True
                and end.get("programMode") in ("standard", "gpu", "gpu30", "gpu-commentary",
                                               "gpu30-commentary")
                and end["endReason"] == "sender_failure"
                and type(end["attemptedBytes"]) is int and end["attemptedBytes"] > 0
                and type(end["began"]) is float and type(end["ended"]) is float
                and 0 < end["began"] <= end["ended"] <= time.time())
        require(self.version == tuple(map(cli.stamp, self.paths))
                and terminal._clear([*self.host.stops(), *self.stops]) and self.intact())
        return end

    def restore_mix(self, guarded):
        # Resolve the original private mix before committing the one-use claim.
        # The same stamped receipt is rechecked at claim and launch.
        end = self.reconcile()
        if end["programMode"] not in ("gpu-commentary", "gpu30-commentary"):
            return None
        settings = end.get("commentary")
        require(isinstance(settings, dict)
                and set(settings) == {"use_mix", "key", "voice_db", "duck_db", "track"})
        mix = cli.commentary_mix(guarded, **{k: v for k, v in settings.items() if k != "track"})
        require(mix.settings == settings)
        return mix

    def confirm_event(self, end):
        channel, video = self.channel, self.video
        current = public_player("/channel/" + channel + "/live", channel, video)
        live = public_player("/watch?v=" + video, channel, video)
        require(live and live["isLiveNow"] is True and not live.get("endTimestamp"))
        start = datetime.fromisoformat(live["startTimestamp"])
        # YouTube reports whole seconds, the receipt stores fractional UTC.
        require(start.tzinfo and math.floor(end["began"]) <= start.timestamp() <= end["ended"])
        require(current is None or (current["isLiveNow"] is True and not current.get("endTimestamp")
                                    and current["startTimestamp"] == live["startTimestamp"]))

    def claim(self):
        self.confirm_event(self.reconcile())
        self.reconcile()
        # Do not reuse an interrupted attempt even if it never reached the
        # normal one-use sender marker or replaced the session pointer.
        cli.write(self.host.state / ("claimed-" + self.run.name), b"recovery attempted\n")
        os.fsync(self.locks[0][1])
        return self.reconcile()["programMode"]

    def before_launch(self, current, locked):
        self.confirm_event(self.reconcile(current, locked))
        self.reconcile(current, locked)


@contextmanager
def confirmed(host, locks, name, unit, invocation, channel, video):
    require(re.fullmatch(r"run-[0-9a-f]{32}", name) and re.fullmatch(r"UC[\w-]{22}", channel, re.ASCII)
            and re.fullmatch(r"[\w-]{11}", video, re.ASCII))
    handoff = Handoff(host, locks, host.state / "runs" / name, unit, invocation, channel, video)
    fd = ctypes.CDLL(None).inotify_init1(os.O_CLOEXEC | os.O_NONBLOCK)
    require(fd >= 0)
    try:
        handoff.changed = terminal._stop_latch(fd, [*host.stops(), *handoff.stops])
        handoff.reconcile()
        yield replace(host, recovery=handoff)
    finally:
        os.close(fd)
