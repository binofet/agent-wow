"""Resolve the copied client's display profile and recorder overrides."""

import re
from dataclasses import dataclass


@dataclass(frozen=True)
class VideoSettings:
    width: int
    height: int
    render_fps: int | None
    background_fps: int | None
    record_fps: int
    record_width: int | None
    maximize: bool

    def config(self):
        lines = [f'SET gxResolution "{self.width}x{self.height}"',
                 'SET gxWindow "1"', f'SET gxMaximize "{int(self.maximize)}"']
        for name, value in (("maxFPS", self.render_fps), ("maxFPSBk", self.background_fps)):
            if value is not None:
                lines.append(f'SET {name} "{value}"')
        return "\n".join(lines) + "\n"

    def status(self, preset, desktop):
        data = {"preset": preset, "viewport": {"width": self.width, "height": self.height},
                "renderFps": self.render_fps, "backgroundFps": self.background_fps}
        if not desktop:
            data.update(recordFps=self.record_fps, recordWidth=self.record_width)
        return data


def apply_video_settings(args, template, desktop):
    game = args.ui_source or template
    path = game / "WTF" / "Config.wtf"
    if path.is_symlink() or path.parent.is_symlink():
        raise RuntimeError("The source display settings path is a symbolic link")
    saved = {}
    for line in path.read_text(errors="replace").splitlines():
        match = re.fullmatch(r'(?i)SET (gxResolution|gxMaximize|maxFPS|maxFPSBk) "([0-9x]+)"', line)
        if match:
            saved[match[1].lower()] = match[2].lower()

    width, height = (1280, 800)
    resolution = saved.get("gxresolution", "")
    if re.fullmatch(r"[0-9]{3,5}x[0-9]{3,5}", resolution):
        width, height = (int(value) for value in resolution.split("x"))
    if args.viewport is not None:
        width, height = args.viewport
    else:
        ratio = args.aspect or (width, height)
        if args.preset == "low-cost":
            width = min(width, 1600)
        if args.aspect is not None or args.preset == "low-cost":
            height = 2 * round(width * ratio[1] / (2 * ratio[0]))
    if not (320 <= width <= 16384 and 200 <= height <= 16384):
        raise RuntimeError("Viewer viewport must be between 320x200 and 16384x16384")

    def fps(override, key, low_cost):
        if override is not None:
            return override
        if args.preset == "low-cost":
            return low_cost
        value = saved.get(key, "")
        return int(value) if value.isdecimal() else None

    economical = args.preset == "low-cost"
    return VideoSettings(width, height, fps(args.render_fps, "maxfps", 30),
                         fps(args.background_fps, "maxfpsbk", 15),
                         args.record_fps or (24 if economical else 30),
                         args.record_width or (min(width, 1600) if economical else None),
                         desktop and args.viewport is None and args.aspect is None and not economical
                         and saved.get("gxmaximize") == "1")
