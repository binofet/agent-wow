"""Print the carrier feed's ranking for rotate.sh: one "name score" line per body, best first.

The feed is the match runners' own summary ({"updatedAt": epoch seconds, "ranked": [{"name", "score"}, ...]}).
Score 3 carries a flag, 2 fights over a flag carrier, 1 is in a fight, 0 otherwise. A missing, unreadable or stale
feed prints nothing, so the rotation falls back to its round-robin.
"""

import json
import sys
import time

STALE_SECONDS = 15


def ranking(path, now=None):
    try:
        with open(path) as feed:
            data = json.load(feed)
        age = (time.time() if now is None else now) - float(data["updatedAt"])
        if not -2 <= age <= STALE_SECONDS:
            return []
        rows = []
        for row in data["ranked"]:
            name, score = str(row["name"]), int(row["score"])
            if name and " " not in name:
                rows.append((name, score))
        return rows
    except (OSError, ValueError, KeyError, TypeError):
        return []


if __name__ == "__main__":
    for name, score in ranking(sys.argv[1]):
        print(name, score)
