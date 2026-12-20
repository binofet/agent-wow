import ctypes as ct
import os
import re
import sys
import time
from pathlib import Path

x11 = ct.CDLL('libX11.so.6')
xtst = ct.CDLL('libXtst.so.6')
x11.XOpenDisplay.argtypes = [ct.c_char_p]
x11.XOpenDisplay.restype = ct.c_void_p
x11.XSetInputFocus.argtypes = [ct.c_void_p, ct.c_ulong, ct.c_int, ct.c_ulong]
x11.XGetInputFocus.argtypes = [ct.c_void_p, ct.POINTER(ct.c_ulong), ct.POINTER(ct.c_int)]
x11.XStringToKeysym.argtypes = [ct.c_char_p]
x11.XStringToKeysym.restype = ct.c_ulong
x11.XKeysymToKeycode.argtypes = [ct.c_void_p, ct.c_ulong]
x11.XKeysymToKeycode.restype = ct.c_uint
x11.XSync.argtypes = [ct.c_void_p, ct.c_int]
xtst.XTestFakeKeyEvent.argtypes = [ct.c_void_p, ct.c_uint, ct.c_int, ct.c_ulong]
xtst.XTestFakeButtonEvent.argtypes = [ct.c_void_p, ct.c_uint, ct.c_int, ct.c_ulong]
xtst.XTestFakeMotionEvent.argtypes = [ct.c_void_p, ct.c_int, ct.c_int, ct.c_int, ct.c_ulong]

action = sys.argv[2]
private_entry = action in ('viewer-login', 'viewer-select')
if os.environ.get('DISPLAY') != ':193':
    raise SystemExit('virtual display is required')
if private_entry and (os.environ.get('XAUTHORITY') != str(Path.cwd() / 'capture.xauth')
                      or (Path.cwd().parent / 'STOP_RECORDING').exists()):
    raise SystemExit('private viewer entry unavailable')
display = x11.XOpenDisplay(b':193')
if not display:
    raise SystemExit('virtual display is closed')
x11.XSetInputFocus(display, int(sys.argv[1], 16), 1, 0)
x11.XSync(display, 0)

def key(name):
    if private_entry:
        focus, revert = ct.c_ulong(), ct.c_int()
        x11.XGetInputFocus(display, ct.byref(focus), ct.byref(revert))
        if focus.value != int(sys.argv[1], 16) or (Path.cwd().parent / 'STOP_RECORDING').exists():
            raise SystemExit('lost private viewer focus or stopped')
    code = x11.XKeysymToKeycode(display, x11.XStringToKeysym(name.encode()))
    if not code:
        raise SystemExit(f'Unknown key {name}')
    if not xtst.XTestFakeKeyEvent(display, code, 1, 0):
        raise SystemExit('key press was refused')
    x11.XSync(display, 0)
    time.sleep(.025)
    if not xtst.XTestFakeKeyEvent(display, code, 0, 0):
        raise SystemExit('key release was refused')
    x11.XSync(display, 0)
    time.sleep(.025)

def click(x, y, button=1):
    xtst.XTestFakeMotionEvent(display, 0, x, y, 0)
    xtst.XTestFakeButtonEvent(display, button, 1, 0)
    x11.XSync(display, 0)
    time.sleep(.06)
    xtst.XTestFakeButtonEvent(display, button, 0, 0)
    x11.XSync(display, 0)

if action == 'viewer-select':
    key('Return')
elif action in ('login', 'viewer-login'):
    match = re.search(r'one-run password ([0-9A-F]{16})', Path('.viewer-playback.log').read_text())
    if not match:
        raise SystemExit('Local synthetic login unavailable')
    positions = list(map(int, sys.argv[3:]))
    if not private_entry and len(positions) != 6:
        raise SystemExit('Expected three window-relative login points')
    # Use the fresh profile's initial focus and the same Tab/Return
    # navigation as the scoped Wine helper. No cursor coordinates.
    if not private_entry:
        click(*positions[:2])
    for char in 'observer':
        key(char)
    if private_entry:
        key('Tab')
    else:
        click(*positions[2:4])
    for char in match[1].lower():
        key(char)
    if private_entry:
        key('Return')
    else:
        click(*positions[4:])
elif action == 'macro':
    key('Return')
    for char in sys.argv[3]:
        shifted = char.isupper() or char in '()'
        if shifted:
            shift_code = x11.XKeysymToKeycode(display, x11.XStringToKeysym(b'Shift_L'))
            xtst.XTestFakeKeyEvent(display, shift_code, 1, 0)
            x11.XSync(display, 0)
        key({' ': 'space', '/': 'slash', '(': '9', ')': '0'}.get(char, char.lower()))
        if shifted:
            xtst.XTestFakeKeyEvent(display, shift_code, 0, 0)
            x11.XSync(display, 0)
    key('Return')
elif action == 'hold':
    code = x11.XKeysymToKeycode(display, x11.XStringToKeysym(sys.argv[3].encode()))
    xtst.XTestFakeKeyEvent(display, code, 1, 0)
    x11.XSync(display, 0)
    time.sleep(1.25)
    xtst.XTestFakeKeyEvent(display, code, 0, 0)
    x11.XSync(display, 0)
elif action == 'orbit':
    xtst.XTestFakeMotionEvent(display, 0, 650, 300, 0)
    xtst.XTestFakeButtonEvent(display, 1, 1, 0)
    x11.XSync(display, 0)
    time.sleep(.15)
    for dx in range(18):
        xtst.XTestFakeMotionEvent(display, 0, 660 + dx * 6, 300, 0)
        x11.XSync(display, 0)
        time.sleep(.025)
    xtst.XTestFakeButtonEvent(display, 1, 0, 0)
    x11.XSync(display, 0)
elif action == 'zoom':
    for _ in range(4):
        click(650, 300, 5)
        time.sleep(.06)
elif action == 'click':
    click(*(int(n) for n in sys.argv[3:]))
elif action == 'key':
    key(sys.argv[3])
else:
    raise SystemExit('Unknown test action')
