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
x11.XStringToKeysym.argtypes = [ct.c_char_p]
x11.XStringToKeysym.restype = ct.c_ulong
x11.XKeysymToKeycode.argtypes = [ct.c_void_p, ct.c_ulong]
x11.XKeysymToKeycode.restype = ct.c_uint
x11.XSync.argtypes = [ct.c_void_p, ct.c_int]
xtst.XTestFakeKeyEvent.argtypes = [ct.c_void_p, ct.c_uint, ct.c_int, ct.c_ulong]
xtst.XTestFakeButtonEvent.argtypes = [ct.c_void_p, ct.c_uint, ct.c_int, ct.c_ulong]
xtst.XTestFakeMotionEvent.argtypes = [ct.c_void_p, ct.c_int, ct.c_int, ct.c_int, ct.c_ulong]

if os.environ.get('DISPLAY') != ':193':
    raise SystemExit('virtual display is required')
display = x11.XOpenDisplay(b':193')
if not display:
    raise SystemExit('virtual display is closed')
x11.XSetInputFocus(display, int(sys.argv[1], 16), 1, 0)
x11.XSync(display, 0)

def key(name):
    code = x11.XKeysymToKeycode(display, x11.XStringToKeysym(name.encode()))
    if not code:
        raise SystemExit(f'Unknown key {name}')
    xtst.XTestFakeKeyEvent(display, code, 1, 0)
    x11.XSync(display, 0)
    time.sleep(.025)
    xtst.XTestFakeKeyEvent(display, code, 0, 0)
    x11.XSync(display, 0)
    time.sleep(.025)

def click(x, y, button=1):
    xtst.XTestFakeMotionEvent(display, 0, x, y, 0)
    xtst.XTestFakeButtonEvent(display, button, 1, 0)
    x11.XSync(display, 0)
    time.sleep(.06)
    xtst.XTestFakeButtonEvent(display, button, 0, 0)
    x11.XSync(display, 0)

action = sys.argv[2]
if action == 'login':
    match = re.search(r'one-run password ([0-9A-F]{16})', Path('.viewer-playback.log').read_text())
    if not match:
        raise SystemExit('Local synthetic login unavailable')
    positions = list(map(int, sys.argv[3:]))
    if len(positions) != 6:
        raise SystemExit('Expected three window-relative login points')
    click(*positions[:2])
    for char in 'observer':
        key(char)
    click(*positions[2:4])
    for char in match[1].lower():
        key(char)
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
