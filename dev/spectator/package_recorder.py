#!/usr/bin/env python3
"""Stage maintained spectator source and an observer binary into a local instance."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil


LAUNCHER = "record_view.py"
HELPERS = ("audio_capture.py", "desktop_capture.py", "isolated_input.py", "ui_profile.py", "video_settings.py")
ADDON_DIR = Path("addons/WarcraftBuddySpectator")
ADDON_FILES = ("RecorderCamera.lua", "WarcraftBuddySpectator.lua", "WarcraftBuddySpectator.toc")


def stage(observer, destination):
    source = Path(__file__).resolve().parent
    repo = source.parents[1]
    if not observer.is_file() or not os.access(observer, os.X_OK):
        raise ValueError("the observer must be a built, executable observer-replay binary")

    destination.mkdir(mode=0o700)
    (destination / ADDON_DIR).mkdir(mode=0o700, parents=True)

    def copy(path, relative):
        target = destination / relative
        shutil.copyfile(path, target)
        return sha256(target.read_bytes()).hexdigest()

    observer_hash = copy(observer, "observer-replay")
    launcher_hash = copy(source / LAUNCHER, LAUNCHER)
    (destination / "observer-replay").chmod(0o700)
    (destination / LAUNCHER).chmod(0o700)
    helpers = {name: copy(source / name, name) for name in HELPERS}
    addon_files = {}
    for name in ADDON_FILES:
        path = ADDON_DIR / name
        addon_files[path.as_posix()] = copy(repo / path, path)
    manifest = {
        "builds": {"observer": {"sha256": observer_hash}},
        "addonFiles": addon_files,
        "launcher": {"sha256": launcher_hash},
        "launcherFiles": helpers,
    }
    (destination / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("observer", type=Path, help="built cmd/observer-replay executable")
    parser.add_argument("destination", type=Path, help="new local instance directory")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        stage(args.observer.resolve(), args.destination.resolve())
    except (OSError, ValueError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
