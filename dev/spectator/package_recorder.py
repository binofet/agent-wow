#!/usr/bin/env python3
"""Stage maintained spectator source and an observer binary into a local instance."""

import argparse
from hashlib import sha256
import json
import os
from pathlib import Path
import shutil


LAUNCHER = "record_view.py"
HELPERS = ("audio_capture.py", "desktop_capture.py", "isolated_input.py", "ui_profile.py", "video_settings.py",
           "gpu_capture.py", "gpu_audio.py")
ADDON_DIR = Path("addons/WarcraftBuddySpectator")
ADDON_FILES = ("RecorderCamera.lua", "WarcraftBuddySpectator.lua", "WarcraftBuddySpectator.toc")


def stage(observer, destination, *, gpu_build=None, gpu_proton=None, scene_audio=None, recount=None):
    source = Path(__file__).resolve().parent
    repo = source.parents[1]
    if not observer.is_file() or not os.access(observer, os.X_OK):
        raise ValueError("the observer must be a built, executable observer-replay binary")
    if recount is not None and (not (recount / "Recount.toc").is_file()
                                or any(path.is_symlink() for path in recount.rglob("*"))):
        raise ValueError("--recount needs an unpacked Recount addon without links")
    if (gpu_build is None) != (gpu_proton is None):
        raise ValueError("--gpu-build and --gpu-proton are required together")
    gpu_files, runtime_files = {}, {}
    if gpu_build is not None:
        if __package__:
            from .gpu_capture import GPU_FILES, RUNTIME_FILES
        else:
            from gpu_capture import GPU_FILES, RUNTIME_FILES
        for name in GPU_FILES:
            path = gpu_build / name
            if path.is_symlink() or not path.is_file():
                raise ValueError(f"the GPU build is missing its regular {name}")
        for name in RUNTIME_FILES:
            runtime_files[name] = sha256((gpu_proton.parent / name).read_bytes()).hexdigest()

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
    if scene_audio is not None:
        if not gpu_build or not scene_audio.is_file() or scene_audio.is_symlink():
            raise ValueError("scene audio needs a regular native helper and GPU kit")
        helpers["scene-audio"] = copy(scene_audio, "scene-audio")
        (destination / "scene-audio").chmod(0o700)
    addon_files = {}
    for name in ADDON_FILES:
        path = ADDON_DIR / name
        addon_files[path.as_posix()] = copy(repo / path, path)
    for path in sorted(recount.rglob("*")) if recount is not None else ():
        if path.is_file():
            name = Path("addons/Recount") / path.relative_to(recount)
            (destination / name).parent.mkdir(mode=0o700, parents=True, exist_ok=True)
            addon_files[name.as_posix()] = copy(path, name)
    manifest = {
        "builds": {"observer": {"sha256": observer_hash}},
        "addonFiles": addon_files,
        "launcher": {"sha256": launcher_hash},
        "launcherFiles": helpers,
    }
    if gpu_build is not None:
        (destination / "gpu").mkdir(mode=0o700)
        for name in GPU_FILES:
            relative = Path("gpu") / name
            gpu_files[relative.as_posix()] = copy(gpu_build / name, relative)
        manifest.update(gpuFiles=gpu_files, gpuRuntimeFiles=runtime_files)
    (destination / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("observer", type=Path, help="built cmd/observer-replay executable")
    parser.add_argument("destination", type=Path, help="new local instance directory")
    parser.add_argument("--gpu-build", type=Path, help="built opt-in offscreen backend, including the input helper")
    parser.add_argument("--gpu-proton", type=Path, help="installed Proton script to pin with the offscreen backend")
    parser.add_argument("--scene-audio", type=Path, help="built private PipeWire reader")
    parser.add_argument("--recount", type=Path, help="unpacked Recount 3.3h addon, for record_view.py --recount")
    args = parser.parse_args()
    os.umask(0o077)
    try:
        stage(args.observer.resolve(), args.destination.resolve(),
              gpu_build=args.gpu_build.resolve() if args.gpu_build else None,
              gpu_proton=args.gpu_proton.resolve() if args.gpu_proton else None, scene_audio=args.scene_audio,
              recount=args.recount.resolve() if args.recount else None)
    except (OSError, ValueError) as error:
        parser.exit(1, f"{parser.prog}: {error}\n")


if __name__ == "__main__":
    main()
