#!/usr/bin/env python3
"""Private X11 qualification. Run explicitly with --xvfb; never uses the desktop."""
import argparse
import ctypes as c,os,sys,tempfile,subprocess,time,pathlib,select
ROOT=pathlib.Path(__file__).resolve().parent
sys.path.insert(0,str(ROOT/'spectator'))
from desktop_capture import Connection,process_start
from cursor_mirror import NativeCursor
parser=argparse.ArgumentParser(description=__doc__);parser.add_argument('--xvfb',required=True);args=parser.parse_args()
out=pathlib.Path(tempfile.mkdtemp(prefix='cursor-mirror-proof-')); env=dict(os.environ);env['XAUTHORITY']=str(out/'no-auth'); env['GDK_BACKEND']='x11'
with open(out/'xvfb.log','wb') as log:
 xv=subprocess.Popen([args.xvfb,'-displayfd','1','-screen','0','800x600x24','-nolisten','tcp'],stdout=subprocess.PIPE,stderr=log,env=env)
 helper=None
 try:
  assert select.select([xv.stdout],[],[],5)[0], 'private Xvfb did not become ready in 5 seconds';display=xv.stdout.readline().decode().strip();assert display, (out/'xvfb.log').read_text()[:1000];env['DISPLAY']=':'+display
  with Connection(env['DISPLAY']) as con:
   x=con.x11;d=con.display
   def fn(n,restype,args):
    f=getattr(x,n);f.restype=restype;f.argtypes=args;return f
   create=fn('XCreateSimpleWindow',c.c_ulong,[c.c_void_p,c.c_ulong,c.c_int,c.c_int,c.c_uint,c.c_uint,c.c_uint,c.c_ulong,c.c_ulong]);w=create(d,con.root,50,50,400,300,0,0,0)
   fn('XMapWindow',c.c_int,[c.c_void_p,c.c_ulong])(d,w)
   atom=fn('XInternAtom',c.c_ulong,[c.c_void_p,c.c_char_p,c.c_int])(d,b'_NET_WM_CM_S0',0)
   fn('XSetSelectionOwner',c.c_int,[c.c_void_p,c.c_ulong,c.c_ulong,c.c_ulong])(d,atom,w,0)
   warp=fn('XWarpPointer',c.c_int,[c.c_void_p,c.c_ulong,c.c_ulong,c.c_int,c.c_int,c.c_uint,c.c_uint,c.c_int,c.c_int]);warp(d,0,w,0,0,0,0,100,100)
   cursor=fn('XCreateFontCursor',c.c_ulong,[c.c_void_p,c.c_uint]);define=fn('XDefineCursor',c.c_int,[c.c_void_p,c.c_ulong,c.c_ulong]);define(d,w,cursor(d,68));x.XSync(d,0)
   native=NativeCursor(con);assert native.over_window(w); first=native.image();assert first
   with open(out/'helper.log','wb') as hl:
    helper=subprocess.Popen(['/usr/bin/python3',str(ROOT/'spectator'/'cursor_mirror.py'),'--window',hex(w),'--pid',str(os.getpid()),'--start',str(process_start(os.getpid())),'--size','48','--stop-file',str(out/'STOP')],env=env,stdout=hl,stderr=hl)
    time.sleep(1)
    assert helper.poll() is None,(out/'helper.log').read_text()
    def pixels():
     candidates=[v for v in con.children(con.root) if con.owner_pid(v)==helper.pid and con.attributes(v).map_state==2]
     assert len(candidates)==1,(candidates,(out/'helper.log').read_text()[:3000])
     native.ignore_window=candidates[0]
     a=con.attributes(candidates[0]);assert(a.width,a.height)==(48,48),(a.width,a.height)
     im=x.XGetImage(d,candidates[0],0,0,48,48,0xffffffff,2);assert im
     try:return c.string_at(im.contents.data,im.contents.bytes_per_line*48)
     finally:x.XDestroyImage(im)
    a=pixels(); assert any(a)
    assert native.over_window(w),'overlay underlay detection failed'
    assert native.image()[6]==first[6],'helper changed application native cursor'
    count,ordering=c.c_int(),c.c_int()
    shape=c.CDLL('libXext.so.6').XShapeGetRectangles;shape.argtypes=[c.c_void_p,c.c_ulong,c.c_int,c.POINTER(c.c_int),c.POINTER(c.c_int)];shape.restype=c.c_void_p
    rects=shape(d,native.ignore_window,2,c.byref(count),c.byref(ordering))
    if rects:x.XFree(rects)
    assert count.value==0,'overlay has an input region'
    x.XSelectInput(d,w,1<<2);x.XSync(d,0)
    xt=c.CDLL('libXtst.so.6');xt.XTestFakeButtonEvent.argtypes=[c.c_void_p,c.c_uint,c.c_int,c.c_ulong]
    xt.XTestFakeButtonEvent(d,1,1,0);xt.XTestFakeButtonEvent(d,1,0,0);x.XSync(d,0)
    from desktop_capture import XEvent
    got=False
    while x.XPending(d):
     event=XEvent();x.XNextEvent(d,c.byref(event));got|=event.type==4
    assert got,'underlying source did not receive the private synthetic click'
    define(d,w,cursor(d,34));x.XSync(d,0);time.sleep(.2);b=pixels();assert a!=b,'native context image did not change'
    assert native.over_window(w),'context change lost click-through'
    foreign=create(d,con.root,500,50,200,300,0,0,0);x.XMapWindow(d,foreign);warp(d,0,foreign,0,0,0,0,50,50);x.XSync(d,0);time.sleep(.2)
    assert not native.over_window(w)
    assert not [v for v in con.children(con.root) if con.owner_pid(v)==helper.pid and con.attributes(v).map_state==2],'overlay remained over foreign window'
    (out/'STOP').touch();assert helper.wait(timeout=5)==0,(out/'helper.log').read_text()
    assert con.attributes(w).map_state==2,'source window changed'
    print('PASS native shape changes, 48px, click-through, foreign-window hiding, unchanged native cursor, normal stop leaves source alive',out)
 finally:
  if helper and helper.poll() is None:helper.terminate();helper.wait(timeout=5)
  xv.terminate();xv.wait(timeout=5)
