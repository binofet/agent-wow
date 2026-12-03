const byID = (id) => document.getElementById(id)
const view = byID('view')
const gl = view.getContext('webgl', {alpha: false, antialias: true})
if (!gl) {
  byID('error').hidden = false
  byID('error').textContent = 'This browser could not start WebGL.'
  throw new Error('WebGL is required')
}

function compileShader(type, source) {
  const shader = gl.createShader(type)
  gl.shaderSource(shader, source)
  gl.compileShader(shader)
  if (!gl.getShaderParameter(shader, gl.COMPILE_STATUS)) throw new Error(gl.getShaderInfoLog(shader))
  return shader
}

const program = gl.createProgram()
gl.attachShader(program, compileShader(gl.VERTEX_SHADER, `
  precision highp float;
  attribute vec3 position;
  attribute vec3 tint;
  uniform vec3 eye, right, up, forward;
  uniform vec2 scale;
  uniform float bias;
  varying vec3 color;
  void main() {
    vec3 v = position - eye;
    float z = dot(v, forward);
    gl_Position = vec4(dot(v,right)*scale.x, dot(v,up)*scale.y, z*1.001-0.18-bias, z);
    color = tint;
  }
`))
gl.attachShader(program, compileShader(gl.FRAGMENT_SHADER, `
  precision mediump float;
  varying vec3 color;
  void main() { gl_FragColor = vec4(color,1.0); }
`))
gl.linkProgram(program)
if (!gl.getProgramParameter(program, gl.LINK_STATUS)) throw new Error(gl.getProgramInfoLog(program))
gl.useProgram(program)
const shader = Object.fromEntries(['eye','right','up','forward','scale','bias'].map((name) => [name,gl.getUniformLocation(program,name)]))
const posAttr = gl.getAttribLocation(program, 'position')
const colAttr = gl.getAttribLocation(program, 'tint')
gl.enableVertexAttribArray(posAttr)
gl.enableVertexAttribArray(colAttr)
gl.enable(gl.DEPTH_TEST)
gl.depthFunc(gl.LEQUAL)
gl.clearColor(.056,.096,.128,1)

const camera = {eye: [0, 0, 0], yaw: 0, pitch: -.64}
const add = (a,b) => a.map((v,i)=>v+b[i])
const sub = (a,b) => a.map((v,i)=>v-b[i])
const mul = (a,n) => a.map((v)=>v*n)
const dot = (a,b) => a.reduce((sum,v,i)=>sum+v*b[i],0)
const cross = (a,b) => [a[1]*b[2]-a[2]*b[1], a[2]*b[0]-a[0]*b[2], a[0]*b[1]-a[1]*b[0]]
const unit = (a) => mul(a,1/Math.hypot(...a))
const center = (points) => mul(points.reduce(add,[0,0,0]),1/points.length)
const toPoint = ([x,y,z]) => ({x,y,z})
const fromPoint = ({x,y,z}) => [x,y,z]
const clamp = (n, low, high) => Math.min(high,Math.max(low,n))
const light = unit([-.4,-.3,1])
const zoom = 1.75
const nodes = new Map()
const baseCanvas = {width: 1, height: 1}
const keys = new Set()
const group = Object.fromEntries(['context','mesh','outline','route','active'].map((name)=>[name,{buffer:gl.createBuffer(),count:0}]))
let state, routeResult, previousResult, region, lastCenter, regionLoading = false, mapID = 0
let loading = false, drag, hovered, selection, mouseLook, routePick, walking = false, showContext = true
let geometryMap = 0, regionGeneration = 0
let moveAt = performance.now()

function orientation() {
  const {yaw,pitch} = camera
  const forward = [Math.cos(yaw)*Math.cos(pitch),Math.sin(yaw)*Math.cos(pitch),Math.sin(pitch)]
  const right = [Math.sin(yaw),-Math.cos(yaw),0]
  return {forward,right,up:cross(right,forward)}
}

function project(p, axes = orientation()) {
  const v = sub(p,camera.eye)
  const z = dot(v,axes.forward)
  if (z <= .09) return null
  const h = baseCanvas.height * zoom / (2*z)
  return [baseCanvas.width*.5+dot(v,axes.right)*h,baseCanvas.height*.5-dot(v,axes.up)*h]
}

function ray(x,y) {
  const {forward,right,up} = orientation()
  const h = zoom*baseCanvas.height*.5
  return unit(add(forward,add(mul(right,(x-baseCanvas.width*.5)/h),mul(up,(baseCanvas.height*.5-y)/h))))
}

function rayTriangle(eye, dir, tri) {
  const e1 = sub(tri[1],tri[0]), e2 = sub(tri[2],tri[0])
  const p = cross(dir,e2), det = dot(e1,p)
  if (Math.abs(det)<1e-8) return Infinity
  const a = sub(eye,tri[0]), u = dot(a,p)/det
  if (u<0 || u>1) return Infinity
  const q = cross(a,e1), v = dot(dir,q)/det
  if (v<0 || u+v>1) return Infinity
  const t = dot(e2,q)/det
  return t>.09 ? t : Infinity
}

function pick(x,y) {
  if (mapID !== geometryMap) return null
  const dir = ray(x,y)
  let hit = null, distance = Infinity
  for (const p of region?.polygons || []) {
    p.triangles.forEach((t,detail) => {
      const d = rayTriangle(camera.eye,dir,t)
      if (d < distance) {
        hit = {p,detail,point:add(camera.eye,mul(dir,d))}
        distance = d
      }
    })
  }
  if (hit && showContext && region?.context?.some((t) => rayTriangle(camera.eye,dir,t) < distance-.12)) return null
  if (hit) {
    const edges = (hit.p.edges || []).filter((edge)=>edge.details.includes(hit.detail))
    let nearest = Infinity
    for (const edge of edges) {
      const [a,b] = edgePoints(hit.p,edge.index)
      const d = segmentDistance([x,y],project(a),project(b))
      if (d < nearest) {
        nearest = d
        hit.edge = edge.index
      }
    }
  }
  return hit
}

function segmentDistance(p,a,b) {
  if (!a || !b) return Infinity
  const v = sub(b,a)
  const distance = dot(v,v)
  const t = distance===0 ? 0 : clamp(dot(sub(p,a),v)/distance,0,1)
  return Math.hypot(...sub(p,add(a,mul(v,t))))
}

function edgePoints(p,i) {
  return [p.vertices[i],p.vertices[(i+1)%p.vertices.length]]
}

function edgeHandle(hit) {
  if (!hit || hit.edge===undefined || !hit.p.flags) return null
  const [a,b] = edgePoints(hit.p,hit.edge)
  const mid = center([a,b]), span = sub(b,a)
  let out = unit([span[1],-span[0],0])
  if (dot(out,sub(center(hit.p.vertices),mid))>0) out = mul(out,-1)
  const tile = region.tiles.find((t)=>t.id===hit.p.tile)
  return tile && {hit,tile,a,b,mid,out}
}

function put(data,p,color) { data.push(...p,...color) }
function line(data,a,b,color) { put(data,a,color);put(data,b,color) }
function triangle(data,t,color) {
  const n = unit(cross(sub(t[1],t[0]),sub(t[2],t[0])))
  const intensity = .67+.33*(Number.isFinite(n[0])? Math.abs(dot(n,light)) : 0)
  for (const p of t) put(data,p,mul(color,intensity))
}
function upload(name,data) {
  const target = group[name]
  gl.bindBuffer(gl.ARRAY_BUFFER,target.buffer)
  gl.bufferData(gl.ARRAY_BUFFER,new Float32Array(data),name==='active'?gl.DYNAMIC_DRAW:gl.STATIC_DRAW)
  target.count = data.length/6
}

function buildGeometry() {
  const nav = [], outline = [], context = []
  for (const p of region?.polygons || []) {
    const color = p.added ? state.mode==='preview' ? [.95,.57,.23] : [.45,.82,.39] :
      p.flags===0 ? [.30,.34,.35] : p.area===8 ? [.12,.36,.62] : [.16,.50,.48]
    for (const t of p.triangles) {
      triangle(nav,t,color)
      for (let j=0; j<3; j++) line(outline,t[j],t[(j+1)%3], [.10,.25,.28])
    }
    for (const e of p.edges || []) {
      const [a,b] = edgePoints(p,e.index)
      line(outline,a,b,p.flags ? [.92,.68,.27] : [.53,.41,.23])
    }
  }
  for (const t of region?.context || []) triangle(context,t,[.30,.33,.34])
  upload('context',context)
  upload('mesh',nav)
  upload('outline',outline)
  buildRoute()
}

function mark(data,position,color,size=.29) {
  for (let j=0; j<3; j++) {
    const d = [0,0,0]; d[j] = size
    line(data,sub(position,d),add(position,d),color)
  }
}
function buildRoute() {
  const lines = []
  if (routeResult?.mapId !== mapID) {
    upload('route',lines)
    return
  }
  for (const a of routeResult?.actors || []) {
    mark(lines,a.feet,[1,.84,.36])
    if (a.projected) {
      mark(lines,a.projected,[.40,.89,.95],.16)
      line(lines,a.feet,a.projected,[1,.84,.36])
    }
  }
  for (const actor of routeResult?.routes || []) {
    const path = actor.funnel || []
    for (let i=1;i<path.length;i++) {
      const lift = [0,0,.08]
      line(lines,add(path[i-1],lift),add(path[i],lift),[.69,.99,1])
    }
  }
  upload('route',lines)
}

function buildActive() {
  const data = []
  const h = drag?.hit || hovered || selection
  if (h) {
    const tri = h.p.triangles[h.detail]
    for (let j=0;j<3;j++) line(data,tri[j],tri[(j+1)%3],[.85,1,.98])
    const selected = edgeHandle(h)
    if (selected) {
      const {a,b} = selected
      line(data,a,b,[1,.85,.48])
      if (drag && drag.width > 0) {
        const [a2,b2] = extruded(drag,drag.width)
        line(data,a,a2,[1,.78,.35]); line(data,b,b2,[1,.78,.35])
        line(data,a2,b2,[1,.78,.35]); line(data,a2,b,[.85,.55,.21])
      }
    }
  }
  upload('active',data)
}

function extruded(handle,width) {
  const offset = mul(handle.out,width)
  return [add(handle.a,offset),add(handle.b,offset)]
}

function drawGroup(name,mode,bias) {
  const g = group[name]
  if (!g.count) return
  gl.bindBuffer(gl.ARRAY_BUFFER,g.buffer)
  gl.vertexAttribPointer(posAttr,3,gl.FLOAT,false,24,0)
  gl.vertexAttribPointer(colAttr,3,gl.FLOAT,false,24,12)
  gl.uniform1f(shader.bias,bias)
  gl.drawArrays(mode,0,g.count)
}

function report(error) {
  byID('error').textContent = error?.message || ''
  byID('error').hidden = !error
}

async function api(path, body) {
  const options = body === undefined ? undefined :
    {method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify(body)}
  const response = await fetch('/api/'+path, options)
  const json = await response.json()
  if (!response.ok) throw new Error(json.error || 'The local editor did not complete that action.')
  return json
}

function navigate(eye,map) {
  mapID = map
  camera.eye = eye
  selection = null
  hovered = null
  if (region && geometryMap!==map) {
    region = null
    buildGeometry()
  }
  lastCenter = null
  regionGeneration++
  buildActive()
  showSelection()
  loadRegion(true)
}

function openDock() {
  if (!state) return
  const a = fromPoint(state.sample.actors[0].feet)
  const b = fromPoint(state.sample.actors.at(-1).feet)
  camera.yaw = Math.atan2(b[1]-a[1],b[0]-a[0])
  camera.pitch = -.79
  const {forward} = orientation()
  navigate(add(add(a,[3,2,0]),mul(forward,-17)),state.sample.mapId)
}

async function loadRegion(force=false) {
  const loc = camera.eye.slice()
  if (regionLoading || !force && lastCenter && Math.hypot(...sub(loc,lastCenter)) < 19) return
  regionLoading = true
  const map = mapID, generation = regionGeneration
  const m = toPoint(loc.map((n)=>n.toFixed(4)))
  try {
    const loaded = await api('region?'+new URLSearchParams({map,...m}))
    if (mapID !== map || generation !== regionGeneration) return
    region = loaded
    byID('collision').disabled = loaded.contextUnavailable
    updateCollisionButton()
    geometryMap = map
    lastCenter = loc
    buildGeometry()
  } catch (e) {
    if (mapID === map && generation === regionGeneration) {
      lastCenter = loc
      report(e)
    }
  } finally {
    regionLoading = false
    if (mapID !== map || generation !== regionGeneration) void loadRegion(true)
  }
}

function selectEndpoint(hit) {
  if (!hit || !routePick) return
  routePick.push(hit.point)
  if (routePick.length===1) {
    byID('routeHint').textContent = 'Click a destination on the mesh.'
    return
  }
  const [from,to] = routePick
  const actors = [{name:'Start',feet:toPoint(from)},{name:'Destination',feet:toPoint(to)}]
  routePick = null
  byID('routeHint').hidden = true
  void execute(async () => {
    routeResult = await api('query',{mapId:mapID,actors})
    previousResult = null
    showQuery()
    buildRoute()
  })
}

function showSelection() {
  const text = byID('selection')
  const step = byID('step')
  if (!selection) {
    text.textContent = 'Drag a gold boundary outward to extend the mesh. Click a face to inspect it.'
    step.hidden = true
    return
  }
  const {p,detail,edge} = selection
  text.textContent = 'Ref '+p.ref+' · Tile '+p.tile+' · Poly '+p.index+' · Triangle '+detail+
    (edge===undefined?'':' · Edge '+edge)+' · Area '+p.area+' · Flags '+p.flags
  step.hidden = !edgeHandle(selection)
  step.disabled = loading || state?.mode==='preview'
}

function showQuery() {
  const query = byID('query')
  query.replaceChildren()
  const append = (text, type='div') => {
    const e = document.createElement(type); e.textContent = text; query.append(e)
  }
  if (!routeResult) return
  if (routeResult.baseline) append('Recorded dock query · '+routeResult.baseline.main.slice(0,8)+' · '+routeResult.baseline.probeTime,'small')
  if (previousResult?.routes?.length) {
    append('Before · '+previousResult.routes[0].status)
    if (previousResult.actors.at(-1).ref) append('Before destination ref '+previousResult.actors.at(-1).ref,'small')
  }
  for (const r of routeResult.routes || []) {
    append(r.name+' · '+r.status)
    if (r.corridor?.length) append('Corridor · '+r.corridor.join(' → '),'small')
    if (r.plannerRefusal) append('Ground planner · '+r.plannerRefusal,'small')
  }
}

function showState() {
  const version = byID('version')
  version.dataset.mode = state.mode
  version.textContent = state.mode==='baseline' ? 'Baseline assets' :
    state.mode==='preview' ? 'Unsaved preview' : state.label+' · local copy'
  byID('apply').disabled = loading || state.mode!=='preview'
  byID('undo').disabled = loading || state.mode==='baseline'
  const comparison = byID('comparison')
  comparison.hidden = state.mode==='baseline'
  comparison.style.setProperty('--color', state.mode==='preview' ? '#eea858' : '#93df80')
  comparison.textContent = state.mode==='preview' ? 'Preview extension' : 'Applied extension'
  showSelection()
  showQuery()
}

async function execute(update) {
  if (loading) return
  loading = true
  report(null)
  showState()
  try { await update() } catch (e) { report(e) } finally {
    loading = false
    showState()
  }
}

async function preview(handle,width) {
  if (!handle || state?.mode==='preview') return
  const {hit,tile,mid} = handle
  const vertices = extruded(handle,width)
  await execute(async () => {
    const next = await api('preview',{
      token:state.token,mapId:mapID,anchor:toPoint(mid),binding:{tile:tile.id,file:tile.file,hash:tile.hash,
        index:hit.p.index,detail:hit.detail,edge:hit.edge,vertices},
    })
    await accept(next)
  })
}

async function accept(next) {
  state = next
  routeResult = next.scene
  previousResult = next.before || null
  regionGeneration++
  lastCenter = null
  if (next.mode==='baseline') {
    previousResult = null
  }
  selection = null
  hovered = null
  buildActive()
  buildRoute()
  await loadRegion(true)
}

function onPointerDown(event) {
  view.focus()
  if (event.button===2) {
    mouseLook = [event.clientX,event.clientY]
    view.setPointerCapture(event.pointerId)
    return
  }
  if (event.button!==0 || !state || loading) return
  const x = event.offsetX, y = event.offsetY
  const hit = pick(x,y)
  if (routePick) {
    selectEndpoint(hit)
    return
  }
  const focused = hit && edgeHandle(hit)
  const previous = edgeHandle(selection)
  const near = (handle) => handle && segmentDistance([x,y],project(handle.a),project(handle.b)) < 14
  const handle = near(focused) ? focused : !hit && near(previous) ? previous : null
  selection = hit || handle?.hit
  if (handle && state.mode!=='preview') {
    drag = {...handle,width:0,pointer:[x,y],moved:false}
    view.setPointerCapture(event.pointerId)
  }
  buildActive()
  showSelection()
}
function onPointerMove(event) {
  if (mouseLook) {
    const [x,y] = mouseLook
    camera.yaw -= (event.clientX-x)*.008
    camera.pitch = clamp(camera.pitch-(event.clientY-y)*.008,-1.52,1.4)
    mouseLook = [event.clientX,event.clientY]
    return
  }
  if (drag) {
    const dir = ray(event.offsetX,event.offsetY)
    const dist = (drag.mid[2]-camera.eye[2])/dir[2]
    const displacement = Math.hypot(...sub([event.offsetX,event.offsetY],drag.pointer))
    if (displacement >= 3) drag.moved = true
    if (dist>.09) drag.width = Math.max(0,dot(sub(add(camera.eye,mul(dir,dist)),drag.mid),drag.out))
    const label = byID('dragLabel')
    label.hidden = false
    label.style.left = (event.offsetX+14)+'px'
    label.style.top = (event.offsetY+12)+'px'
    label.textContent = drag.width.toFixed(2)+' yd'
    buildActive()
    return
  }
  if (!loading) {
    hovered = pick(event.offsetX,event.offsetY)
    buildActive()
  }
}
function onPointerUp(event) {
  if (event.button===2) mouseLook = null
  if (event.button!==0 || !drag) return
  const handle = drag
  drag = null
  byID('dragLabel').hidden = true
  buildActive()
  if (handle.moved && handle.width>0) void preview(handle,handle.width)
}
view.addEventListener('pointerdown',onPointerDown)
view.addEventListener('pointermove',onPointerMove)
view.addEventListener('pointerup',onPointerUp)
view.addEventListener('pointerleave',() => { hovered=null; buildActive() })
view.addEventListener('lostpointercapture',() => {
  mouseLook=null;drag=null;byID('dragLabel').hidden=true;buildActive()
})
view.addEventListener('contextmenu',(event)=>event.preventDefault())
view.addEventListener('wheel',(event) => {
  event.preventDefault()
  camera.eye = add(camera.eye,mul(orientation().forward,-Math.sign(event.deltaY)*2))
}, {passive:false})
window.addEventListener('keydown',(event) => {
  if (event.target instanceof HTMLInputElement) return
  if (event.code==='Escape') { routePick=null;byID('routeHint').hidden=true;return }
  if (['KeyW','KeyA','KeyS','KeyD','KeyQ','KeyE','ShiftLeft','ShiftRight'].includes(event.code)) {
    event.preventDefault()
    keys.add(event.code)
  }
})
window.addEventListener('keyup',(event)=>keys.delete(event.code))
window.addEventListener('blur',()=>keys.clear())

byID('step').addEventListener('click',()=>void preview(edgeHandle(selection),.75))
byID('apply').addEventListener('click',()=>void execute(async()=>accept(await api('apply',{token:state.token}))))
byID('undo').addEventListener('click',()=>void execute(async()=>accept(await api('undo',{token:state.token}))))
byID('home').addEventListener('click',openDock)
byID('route').addEventListener('click',()=>{
  routePick = []
  byID('routeHint').textContent = 'Click a start point on the mesh.'
  byID('routeHint').hidden = false
})
function updateCollisionButton() {
  const button = byID('collision')
  const status = showContext ? 'on' : 'off'
  button.textContent = region?.contextUnavailable ? 'Collision unavailable' :
    'Collision '+status+(region?.contextPartial ? ' · partial coverage' : '')
  button.setAttribute('aria-pressed',String(showContext))
}
byID('collision').addEventListener('click',()=>{
  showContext = !showContext
  updateCollisionButton()
})
byID('mode').addEventListener('click',(event)=>{
  report(null)
  if (!walking) {
    const floor = walkingHeight(camera.eye, 45)
    if (floor===null) {
      report(new Error('Fly over a walkable surface before switching to Walk.'))
      return
    }
    camera.eye[2] = floor + 1.65
  }
  walking = !walking
  event.currentTarget.textContent = walking?'Walk':'Fly'
  event.currentTarget.setAttribute('aria-pressed',String(walking))
})
byID('jump').addEventListener('click',(event)=>{
  const form = byID('goto')
  form.hidden = !form.hidden
  event.currentTarget.setAttribute('aria-expanded',String(!form.hidden))
  if (!form.hidden) {
    const [x,y,z] = camera.eye
    for (const [key,value] of Object.entries({map:mapID,x,y,z})) form.elements[key].value = value.toFixed(key==='map'?0:2)
    form.elements.x.focus()
  }
})
byID('goto').addEventListener('submit',(event)=>{
  event.preventDefault()
  const values = Object.fromEntries(new FormData(event.currentTarget))
  event.currentTarget.hidden = true
  byID('jump').setAttribute('aria-expanded','false')
  report(null)
  navigate([Number(values.x),Number(values.y),Number(values.z)+8], Number(values.map))
  view.focus()
})

function walkingHeight(at, maximumDrop) {
  const height = at[2]+.55
  let floor = Infinity
  for (const p of region?.polygons || []) {
    if ((p.flags & 1) === 0) continue
    for (const tri of p.triangles) floor = Math.min(floor,rayTriangle([at[0],at[1],height],[0,0,-1],tri))
  }
  return floor <= maximumDrop ? height-floor : null
}

function adjustCamera(dt,axes) {
  const movement = (yes,no) => Number(keys.has(yes))-Number(keys.has(no))
  const ahead = movement('KeyW','KeyS'), across = movement('KeyD','KeyA')
  const vertical = movement('KeyE','KeyQ')
  if (!(ahead || across || vertical)) return
  const speed = keys.has('ShiftLeft') || keys.has('ShiftRight') ? 25 : 7
  const direction = walking ? [Math.cos(camera.yaw),Math.sin(camera.yaw),0] : axes.forward
  const offset = add(add(mul(direction,ahead),mul(axes.right,across)),[0,0,walking?0:vertical])
  if (!Math.hypot(...offset)) return
  const next = add(camera.eye,mul(unit(offset),speed*dt))
  if (walking) {
    const floor = walkingHeight(next, 4)
    if (floor===null) return
    next[2] = floor+1.65
  }
  camera.eye = next
}

function syncMarkers(axes) {
  const list = routeResult?.mapId===mapID ? routeResult?.actors || [] : []
  const keep = new Set()
  for (const actor of list) {
    keep.add(actor.name)
    let item = nodes.get(actor.name)
    if (!item) {
      item = document.createElement('span')
      item.className = 'marker'
      item.textContent = actor.name
      byID('markers').append(item)
      nodes.set(actor.name,item)
    }
    const p = project(actor.feet,axes)
    item.hidden = !p
    if (p) { item.style.left=p[0]+'px';item.style.top=p[1]+'px' }
  }
  for (const [name,item] of nodes) {
    if (!keep.has(name)) { item.remove();nodes.delete(name) }
  }
}

function draw(time) {
  const dt = Math.min((time-moveAt)*.001,.05)
  moveAt = time
  baseCanvas.width = view.clientWidth
  baseCanvas.height = view.clientHeight
  const density = Math.min(window.devicePixelRatio || 1,2)
  const w = Math.floor(baseCanvas.width*density), h = Math.floor(baseCanvas.height*density)
  if (view.width!==w || view.height!==h) {
    view.width=w;view.height=h;gl.viewport(0,0,w,h)
  }
  const axes = orientation()
  if (!drag && !loading) adjustCamera(dt,axes)
  if (state && !drag && !loading) void loadRegion()
  gl.clear(gl.COLOR_BUFFER_BIT|gl.DEPTH_BUFFER_BIT)
  gl.uniform3fv(shader.eye,camera.eye)
  for (const name of ['right','up','forward']) gl.uniform3fv(shader[name],axes[name])
  gl.uniform2f(shader.scale,zoom*h/Math.max(1,w),zoom)
  if (showContext) drawGroup('context',gl.TRIANGLES,0)
  drawGroup('mesh',gl.TRIANGLES,.001)
  drawGroup('outline',gl.LINES,.002)
  drawGroup('route',gl.LINES,.005)
  drawGroup('active',gl.LINES,.006)
  syncMarkers(axes)
  byID('coords').textContent = 'Map '+mapID+' · '+camera.eye.map((n)=>n.toFixed(1)).join(', ')+
    ' · '+(region?.tiles?.length || 0)+' tiles · '+(region?.polygons?.length || 0)+' polygons'
  requestAnimationFrame(draw)
}
try {
  state = await api('state')
  routeResult = state.scene
  previousResult = state.before || null
  showState()
  openDock()
  view.focus()
} catch (error) {
  report(error)
}
requestAnimationFrame(draw)
