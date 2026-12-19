"""Party Line's pre-encode picture hook for privately composed Warsong cuts.

The offline studio supplies the selected picture, sound and cut record together.
Only the trusted source selector knows which closed shots are cleared Warsong.
Never infer a map from a camera name, a score, or a previous picture.
"""

from dataclasses import dataclass
import re

from .mux import BLOCK_MS, FRAMES, require


def _time(value):
    return type(value) in (int, float) and 0 < value < 2**53


@dataclass(frozen=True)
class WarsongCut:
    """One approved source block and its half-open program capture interval."""

    camera: str
    binding: str
    generation: int
    sequence: int
    start: float
    end: float

    def __post_init__(self):
        require(type(self.camera) is str and self.camera)
        require(type(self.binding) is str and re.fullmatch("[0-9a-f]{64}", self.binding))
        require(type(self.generation) is int and self.generation >= 0)
        require(type(self.sequence) is int and self.sequence > 0)
        require(_time(self.start) and _time(self.end) and 0 < self.end-self.start <= BLOCK_MS/1000)

    def matches(self, info):
        """Compare with this frame's studio record, never the delayed wall clock."""
        key = self.camera
        try:
            if type(info["available"]) is not list or key not in info["available"]:
                return False
            sequence, index, age = info["shots"][key]
            latest, _, error = info["frames"][key]
            # Use the studio's check_shot limits on the source frame and
            # its age at selection. Neither changes when the block is delayed.
            return (info["chosen"] == info["audioSource"] == key
                    and info["lane"] == "pvp" and info["bindings"][key] == self.binding
                    and type(info["generation"]) is int and info["generation"] == self.generation
                    and info["testSignal"] is None and info["recoverySignal"] is None
                    and type(sequence) is int and sequence == self.sequence
                    and type(index) is int and 0 <= index < 79
                    and type(age) in (int, float) and 0 <= age < 4.7
                    and type(latest) is int and latest >= sequence and error is None
                    and _time(info["time"]) and self.start <= info["time"] < self.end)
        except (KeyError, TypeError, ValueError):
            return False


def _plate(ca):
    # Keep the studio waveform and palette. No text from the cut, including
    # names, notes, scoreboard rows or unbound world states, reaches Cairo.
    plate = ca.ImageSurface(ca.FORMAT_ARGB32, 344, 96)
    c = ca.Context(plate)
    c.select_font_face("DejaVu Sans", ca.FONT_SLANT_NORMAL, ca.FONT_WEIGHT_BOLD)

    def ink(rgb, opacity=1):
        c.set_source_rgba(*(v/255 for v in bytes.fromhex(rgb)), opacity)

    def box(x, y, w, h):
        c.rectangle(x, y, w, h)
        c.fill()

    def label(text, x, baseline, size):
        c.set_font_size(size)
        c.move_to(x, baseline)
        c.show_text(text)

    ink("08151e", .95)
    box(0, 0, 344, 96)
    ink("62e8ce")
    box(0, 0, 5, 96)
    for i, h in enumerate((8, 18, 28, 14, 22, 10)):
        box(21+6*i, 27-h/2, 3, h)
    label("PARTY LINE", 68, 36, 25)
    ink("82c8ff")
    box(254, 10, 72, 35)
    ink("08151e")
    label("PvP", 265, 36, 24)
    ink("f6f4e9")
    label("Warsong Gulch", 19, 80, 35)
    return plate


class WarsongPanel:
    """Replacement for the studio's rotating panel in Program.render."""

    def __init__(self, current):
        self.current = current
        self.plate = None

    def paint(self, ca, out, frame, info, team, score, run):
        # Returning False invokes the old camera-name overlay. Always replace
        # the entire picture, even if there is no label for this selection.
        c = ca.Context(out)
        c.set_operator(ca.OPERATOR_SOURCE)
        c.set_source_surface(frame, 0, 0)
        c.paint()
        cut = self.current()
        if isinstance(cut, WarsongCut) and cut.matches(info):
            if self.plate is None:
                self.plate = _plate(ca)
            c.set_operator(ca.OPERATOR_OVER)
            c.set_source_surface(self.plate, 36, 28)
            c.paint()
        return True


def compose_block(studio, encoder, current):
    """Draw one offline GOP through the studio and its normal A/V encoder.

    current() returns a WarsongCut or None. The studio owns shot selection,
    including loss and standby. Keep its original cut rows for verification.
    """
    # No second overlay may append a camera name after Program.render.
    require(studio.overlay is None and studio.index % FRAMES == 0)
    previous = studio.panels
    studio.panels = WarsongPanel(current)
    rows = []
    try:
        for _ in range(FRAMES):
            index = studio.index
            picture, pcm = studio.draw()
            rows.append(dict(studio.info, frame=index))
            encoder.add(picture, pcm)
    finally:
        studio.panels = previous
    return rows
