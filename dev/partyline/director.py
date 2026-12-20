"""Cut between independently warmed feeds on the single outgoing FLV clock."""
from dataclasses import replace

from .mux import AUDIO, BLOCK_MS, VIDEO, packet

SHOT_SECONDS = 12


class Director:
    """Only the output thread changes the cursor. Each input has its own pump."""
    def __init__(self, feeds):
        self.feeds = feeds
        self.order = tuple(feeds)
        self.slot = -1
        self.current = None
        self.played_ms = 0

    def withdraw(self):
        # Global control change or connection loss. Never reuse buffered media.
        self.current = None
        for feed in self.feeds.values():
            feed.withdraw()

    def select(self, skip=()):
        count = len(self.order)
        # Prefer the current lane during its shot. At the boundary wrap once
        # through the other teams and stay here if none of them is ready.
        first = 0 if self.current and self.played_ms < SHOT_SECONDS * 1000 else 1
        for offset in range(first, first + count):
            index = (self.slot + offset) % count
            lane = self.order[index]
            if lane in skip:
                continue
            entering = lane != self.current
            cut = self.feeds[lane].select(entering=entering)
            if cut is None:
                continue
            self.played_ms = BLOCK_MS if entering else self.played_ms + BLOCK_MS
            self.slot, self.current = index, lane
            return replace(cut, lane=lane, continuous=not entering and cut.continuous)
        self.current = None
        return None

    def still_current(self, cut, *, wait=True):
        return self.feeds[cut.lane].still_current(cut, wait=wait)

    def still_playing(self, cut, *, wait=True):
        return self.feeds[cut.lane].still_playing(cut, wait=wait)

    def alternate(self, rejected, skip):
        # A bad camera has no authority over another team's buffered blocks.
        skip.add(rejected.lane)
        self.current = None
        return self.select(skip)


def finish_cut(director, rejected, remaining, send, mux, standby, changed):
    """Revoke mid-GOP. Join another IDR at the next video tick, never its P frames.

    Consume only a prefix of the replacement block on the existing timestamps.
    Silence before the first IDR and across the outgoing AAC overlap prevents
    audio from crossing cameras. Recheck the new owner's authority on every tag.
    """
    skip = set()
    cut = director.alternate(rejected, skip)
    video = audio = None
    for i, (stamp, old) in enumerate(remaining):
        kind = old[0]
        if kind == VIDEO:
            while cut is not None:
                first = video is None
                if first:
                    video, audio = iter(cut.block.video), iter(cut.block.audio)
                if send(stamp, packet(VIDEO, stamp, next(video)), cut, playing=not first):
                    if first:
                        changed(cut)
                    break
                cut = director.alternate(cut, skip)
                video = audio = None
            if cut is None:
                # Once on the slate, stay there until the next whole GOP.
                if video is None:
                    video = iter(standby())
                    changed(None)
                send(stamp, packet(VIDEO, stamp, next(video)))
        else:
            if cut is not None and audio is not None and i < len(remaining)-2:
                tag = packet(AUDIO, stamp, next(audio, mux.silence))
                if send(stamp, tag, cut, playing=True):
                    continue
                cut = director.alternate(cut, skip)
                video = audio = None
            send(stamp, packet(AUDIO, stamp, mux.silence))
