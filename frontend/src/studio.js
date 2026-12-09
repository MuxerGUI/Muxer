import { t, tf } from './i18n.js'
import { EventsOn } from '../wailsjs/runtime/runtime.js'
import { StudioOpen, StudioLoad, StudioCmd, StudioSetCues, StudioSetBounds, StudioHide, StudioWatch, SelectVideoFile, ReadTextFile } from '../wailsjs/go/main/App.js'

const ANCHOR = {
  1: 'translate(0, -100%)',
  2: 'translate(-50%, -100%)',
  3: 'translate(-100%, -100%)',
  4: 'translate(0, -50%)',
  5: 'translate(-50%, -50%)',
  6: 'translate(-100%, -50%)',
  7: 'translate(0, 0)',
  8: 'translate(-50%, 0)',
  9: 'translate(-100%, 0)',
}

let sel = -1
let peaks = []
let probeDur = 0
let pending = null
let playStopAt = null
let playRes = { x: 1920, y: 1080 }
let dragCue = null
let waveDrag = null
let cueKey = ''
let openToken = 0
let busyOn = false
let srcStamp = 0
let barCache = null
let extPlay = false
let watching = false
let extTime = 0
let extDur = 0
let extPaused = true
let cueTimer = 0
let picDrag = null
let raf = 0
let booted = false

function vid() {
  return document.getElementById('studioVideo')
}

function body() {
  return document.getElementById('subTableBody')
}

function rowEls() {
  const el = body()
  return el ? [...el.querySelectorAll('.sub-row')] : []
}

function entries() {
  return window.collectEntries ? window.collectEntries() : []
}

function dropBars() {
  barCache = null
}

function waveBars() {
  if (!barCache) {
    barCache = entries().map(e => ({
      start: parseSubTime(e.start),
      end: parseSubTime(e.end),
    }))
  }
  return barCache
}

function toastMsg(msg, type) {
  window.toast?.(msg, type)
}

function hasVideo() {
  if (extPlay) return true
  const v = vid()
  return !!(v && v.getAttribute('src'))
}

function nowTime() {
  if (extPlay) return extTime || 0
  const v = vid()
  return v ? v.currentTime || 0 : 0
}

function mediaDuration() {
  if (extPlay && extDur > 0) return extDur
  const v = vid()
  if (v && Number.isFinite(v.duration) && v.duration > 0) return v.duration
  return probeDur > 0 ? probeDur : 0
}

function parseSubTime(s) {
  const m = String(s || '').trim().match(/(\d+):(\d+):(\d+)[.,](\d+)/)
  if (!m) return 0
  const frac = m[4]
  let ms = 0
  if (frac.length >= 3) ms = Number(frac.slice(0, 3))
  else ms = Number(frac) * 10 ** (3 - frac.length)
  return Number(m[1]) * 3600 + Number(m[2]) * 60 + Number(m[3]) + ms / 1000
}

function formatSubTime(sec, format) {
  if (!Number.isFinite(sec) || sec < 0) sec = 0
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = Math.floor(sec % 60)
  const ms = Math.min(999, Math.round((sec - Math.floor(sec)) * 1000))
  if (format === 'ass' || format === 'ssa') {
    const cs = Math.min(99, Math.round(ms / 10))
    return `${h}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')}.${String(cs).padStart(2, '0')}`
  }
  return `${String(h).padStart(2, '0')}:${String(m).padStart(2, '0')}:${String(s).padStart(2, '0')},${String(ms).padStart(3, '0')}`
}

function fmtClock(sec) {
  if (!Number.isFinite(sec) || sec < 0) sec = 0
  const h = Math.floor(sec / 3600)
  const m = Math.floor((sec % 3600) / 60)
  const s = Math.floor(sec % 60)
  const ms = Math.min(999, Math.floor((sec - Math.floor(sec)) * 1000))
  return [h, m, s].map(n => String(n).padStart(2, '0')).join(':') + '.' + String(ms).padStart(3, '0')
}

function cuePlain(s) {
  return String(s || '')
    .replace(/\{[^}]*\}/g, '')
    .replace(/\\[Nn]/g, '\n')
    .replace(/\\h/g, ' ')
}

function guessDur(text) {
  const n = [...cuePlain(text).replace(/\s/g, '')].length
  if (!n) return 1.8
  return Math.min(8, Math.max(1.2, n / 4))
}

function anOf(text) {
  const m = String(text || '').match(/\\an(\d)/)
  if (!m) return 2
  const n = Number(m[1])
  return n >= 1 && n <= 9 ? n : 2
}

function posOf(text) {
  const m = String(text || '').match(/\\pos\(\s*([\d.]+)\s*,\s*([\d.]+)\s*\)/)
  if (!m || !(playRes.x > 0) || !(playRes.y > 0)) return null
  return { x: Number(m[1]) / playRes.x, y: Number(m[2]) / playRes.y }
}

function assColor(text) {
  const m = String(text || '').match(/\\c&H([0-9A-Fa-f]{6,8})&/)
  if (!m) return '#fff'
  const hex = m[1].slice(-6)
  return '#' + hex.slice(4, 6) + hex.slice(2, 4) + hex.slice(0, 2)
}

function upsertPos(text, x, y) {
  const pos = `\\pos(${x},${y})`
  if (/\\pos\s*\(/.test(text)) return text.replace(/\\pos\s*\(\s*[\d.]+\s*,\s*[\d.]+\s*\)/, pos)
  if (text.startsWith('{')) return text.replace(/^\{/, '{' + pos)
  return `{${pos}}` + text
}

function readTimes(i) {
  const row = rowEls()[i]
  if (!row) return { start: 0, end: 0 }
  const inputs = row.querySelectorAll('.sub-input')
  return { start: parseSubTime(inputs[0].value), end: parseSubTime(inputs[1].value) }
}

function setRowTimes(i, start, end) {
  dropBars()
  const row = rowEls()[i]
  if (!row) return
  const inputs = row.querySelectorAll('.sub-input')
  const fmt = (entries()[i] && entries()[i].format) || window._newSubFormat || 'srt'
  if (start != null && Number.isFinite(start)) inputs[0].value = formatSubTime(start, fmt)
  if (end != null && Number.isFinite(end)) inputs[1].value = formatSubTime(end, fmt)
  pushCues()
}

function updateClock() {
  const el = document.getElementById('studioClock')
  if (el) el.textContent = fmtClock(nowTime())
  syncSeek()
}

function syncSeek() {
  const el = document.getElementById('studioSeek')
  if (!el || el.dataset.drag === '1') return
  const dur = mediaDuration()
  if (!(dur > 0)) {
    el.value = '0'
    return
  }
  el.value = String(Math.round(nowTime() / dur * 1000))
}

function bindSeek() {
  const el = document.getElementById('studioSeek')
  if (!el || el.dataset.bound === '1') return
  el.dataset.bound = '1'
  const jump = () => {
    const dur = mediaDuration()
    if (!(dur > 0)) return
    seek(Number(el.value) / 1000 * dur)
  }
  el.addEventListener('pointerdown', () => { el.dataset.drag = '1' })
  el.addEventListener('pointerup', () => { delete el.dataset.drag; jump() })
  el.addEventListener('change', () => { delete el.dataset.drag; jump() })
  el.addEventListener('input', jump)
}

function syncPlayLabel() {
  const b = document.getElementById('studioPlayBtn')
  const v = vid()
  const playing = extPlay ? !extPaused : (v && !v.paused)
  if (b) b.textContent = t(playing ? '暂停' : '播放')
}

function syncStatus() {
  const s = document.getElementById('studioStatus')
  if (s) s.textContent = pending ? t('回车生成一条') : ''
}

function setBusy(text) {
  const el = document.getElementById('studioBusy')
  if (!el) return
  if (!text) {
    el.classList.add('hidden')
    el.textContent = ''
  } else {
    el.classList.remove('hidden')
    el.textContent = text
  }
  syncEmpty()
}

function syncEmpty() {
  const b = document.getElementById('studioEmpty')
  const busy = document.getElementById('studioBusy')
  const showing = busy && !busy.classList.contains('hidden')
  if (b) b.classList.toggle('hidden', showing || hasVideo())
}

function contentRect() {
  const v = vid()
  if (!v) return { x: 0, y: 0, w: 0, h: 0 }
  const r = v.getBoundingClientRect()
  const vw = v.videoWidth || 16
  const vh = v.videoHeight || 9
  if (!(r.width > 0) || !(r.height > 0)) return { x: r.left, y: r.top, w: r.width, h: r.height }
  const scale = Math.min(r.width / vw, r.height / vh)
  const w = vw * scale
  const h = vh * scale
  return { x: r.left + (r.width - w) / 2, y: r.top + (r.height - h) / 2, w, h }
}

function layoutCues() {
  if (dragCue) return
  const wrap = document.getElementById('studioVideoWrap')
  if (!wrap) return
  const wr = wrap.getBoundingClientRect()
  const rect = contentRect()
  const size = Math.max(14, (rect.h || wr.height || 0) * 0.052)
  wrap.querySelectorAll('.studio-cue').forEach(node => {
    const ax = Number(node.dataset.ax)
    const ay = Number(node.dataset.ay)
    const an = Number(node.dataset.an) || 2
    node.style.left = (rect.x - wr.x + ax * rect.w) + 'px'
    node.style.top = (rect.y - wr.y + ay * rect.h) + 'px'
    node.style.transform = ANCHOR[an] || ANCHOR[2]
    node.style.textAlign = (an === 1 || an === 4 || an === 7) ? 'left' : ((an === 3 || an === 6 || an === 9) ? 'right' : 'center')
    node.style.fontSize = size + 'px'
  })
}

function paintCue(force) {
  const el = document.getElementById('studioCues')
  if (!el || dragCue) return
  const tnow = nowTime()
  const list = entries()
  const active = []
  list.forEach((e, i) => {
    const a = parseSubTime(e.start)
    const b = parseSubTime(e.end)
    if (b > a + 0.001 && tnow >= a && tnow < b) active.push(i)
  })
  const rows = rowEls()
  const key = active.map(i => {
    const e = list[i]
    const row = rows[i]
    return [i, e.start, e.end, e.text, e.format, row?.dataset.studioX || '', row?.dataset.studioY || '', playRes.x, playRes.y, i === sel ? 1 : 0].join('\u0001')
  }).join('\u0002')
  if (!force && key === cueKey) {
    layoutCues()
    return
  }
  cueKey = key
  el.replaceChildren()
  for (const i of active) {
    const e = list[i]
    const row = rows[i]
    const node = document.createElement('div')
    node.className = 'studio-cue' + (i === sel ? ' on' : '')
    node.dataset.i = String(i)
    const fmt = e.format || window._newSubFormat || 'srt'
    let ax = 0.5
    let ay = 0.92
    let an = 2
    if (fmt === 'ass' || fmt === 'ssa') {
      an = anOf(e.text)
      const p = posOf(e.text)
      if (p) {
        ax = p.x
        ay = p.y
      } else {
        const mv = Number((e.assParts && e.assParts[5]) || 0)
        ay = 1 - (mv > 0 ? mv / playRes.y : 0.08)
        ax = an === 1 || an === 4 || an === 7 ? 0.08 : (an === 3 || an === 6 || an === 9 ? 0.92 : 0.5)
      }
    } else if (row && row.dataset.studioX) {
      ax = Number(row.dataset.studioX)
      ay = Number(row.dataset.studioY)
    }
    node.dataset.ax = String(ax)
    node.dataset.ay = String(ay)
    node.dataset.an = String(an)
    node.textContent = cuePlain(e.text)
    node.style.color = (fmt === 'ass' || fmt === 'ssa') ? assColor(e.text) : '#fff'
    el.appendChild(node)
  }
  layoutCues()
}

function drawWave() {
  const c = document.getElementById('studioWave')
  if (!c) return
  const w = c.clientWidth
  const h = c.clientHeight
  if (!(w > 0) || !(h > 0)) return
  const dpr = Math.min(window.devicePixelRatio || 1, 2)
  if (c.width !== Math.floor(w * dpr) || c.height !== Math.floor(h * dpr)) {
    c.width = Math.floor(w * dpr)
    c.height = Math.floor(h * dpr)
  }
  const g = c.getContext('2d')
  g.setTransform(dpr, 0, 0, dpr, 0, 0)
  g.clearRect(0, 0, w, h)
  g.fillStyle = '#161616'
  g.fillRect(0, 0, w, h)
  const dur = mediaDuration()
  if (peaks.length && dur > 0) {
    g.fillStyle = '#7f93a8'
    const col = w / peaks.length
    const mid = h / 2
    for (let i = 0; i < peaks.length; i++) {
      const amp = Math.max(1, peaks[i] * (h / 2 - 1))
      g.fillRect(i * col, mid - amp, Math.max(col, 1), amp * 2)
    }
  }
  if (dur > 0) {
    waveBars().forEach((e, i) => {
      const a = e.start
      const b = e.end
      if (!(b > a)) return
      const x1 = a / dur * w
      const x2 = b / dur * w
      g.fillStyle = i === sel ? 'rgba(240, 192, 64, 0.55)' : 'rgba(240, 192, 64, 0.28)'
      g.fillRect(x1, 0, Math.max(1, x2 - x1), h)
    })
    if (pending) {
      const a = Math.min(pending.a, pending.b)
      const b = Math.max(pending.a, pending.b)
      g.fillStyle = 'rgba(255, 255, 255, 0.28)'
      g.fillRect(a / dur * w, 0, Math.max(1, (b - a) / dur * w), h)
    }
    const tnow = nowTime()
    const x = tnow / dur * w
    g.strokeStyle = '#fff'
    g.beginPath()
    g.moveTo(x, 0)
    g.lineTo(x, h)
    g.stroke()
  }
}

function kick() {
  updateClock()
  drawWave()
  if (raf) return
  const step = () => {
    const v = vid()
    updateClock()
    drawWave()
    if (playStopAt != null && v && v.currentTime >= playStopAt - 0.03) {
      playStopAt = null
      v.pause()
    }
    if (v && !v.paused) raf = requestAnimationFrame(step)
    else raf = 0
  }
  const v = vid()
  if (v && !v.paused) raf = requestAnimationFrame(step)
}

function seek(t, exact) {
  const dur = mediaDuration()
  let x = Math.max(0, t)
  if (dur > 0) x = Math.min(x, Math.max(0, dur - 0.001))
  if (extPlay) {
    extTime = x
    StudioCmd(exact ? 'seekexact' : 'seek', x)
    updateClock()
    drawWave()
    paintCue()
    return
  }
  const v = vid()
  if (!v || !v.getAttribute('src')) return
  try { v.currentTime = x } catch (_) {}
  updateClock()
  drawWave()
  paintCue()
}

function playRange(from, to) {
  if (extPlay) {
    playStopAt = to
    extTime = Math.max(0, from)
    StudioCmd('seek', extTime)
    StudioCmd('play', 0)
    extPaused = false
    syncPlayLabel()
    kick()
    return
  }
  const v = vid()
  if (!v || !v.getAttribute('src')) return
  playStopAt = null
  const arm = () => {
    playStopAt = to
    v.play().catch(() => {})
    kick()
  }
  if (Math.abs((v.currentTime || 0) - from) < 0.05) arm()
  else {
    v.addEventListener('seeked', arm, { once: true })
    seek(from)
  }
}

function clearPending() {
  if (!pending) return
  pending = null
  syncStatus()
}

function applyStart(sec) {
  clearPending()
  if (sel < 0 || !rowEls()[sel]) {
    sel = window.addSubtitleRow()
  }
  const row = rowEls()[sel]
  const cur = readTimes(sel)
  const text = row?.querySelector('.sub-textarea')?.value || ''
  let end = cur.end
  if (!(end > sec + 0.05)) end = sec + guessDur(text)
  setRowTimes(sel, Math.max(0, sec), end)
  paintCue(true)
  drawWave()
}

function applyEnd(sec) {
  clearPending()
  if (sel < 0 || !rowEls()[sel]) {
    sel = window.addSubtitleRow()
    const start = Math.max(0, sec - guessDur(''))
    setRowTimes(sel, start, Math.max(sec, start + 0.2))
    paintCue(true)
    drawWave()
    return
  }
  const cur = readTimes(sel)
  let end = sec
  const text = rowEls()[sel]?.querySelector('.sub-textarea')?.value || ''
  if (end <= cur.start + 0.05) end = cur.start + guessDur(text)
  setRowTimes(sel, null, end)
  paintCue(true)
  drawWave()
}

function selectRow(i, opts) {
  const list = rowEls()
  sel = i >= 0 && i < list.length ? i : -1
  list.forEach((r, idx) => r.classList.toggle('studio-on', idx === sel))
  if (opts && opts.seek && sel >= 0) {
    seek(readTimes(sel).start, !!opts.play)
    if (opts.play && extPlay) {
      playStopAt = null
      extPaused = false
      StudioCmd('play', 0)
      syncPlayLabel()
    }
  }
  if (opts && opts.scroll && sel >= 0) list[sel].scrollIntoView({ block: 'nearest' })
  paintCue(true)
  drawWave()
}

function studioRefresh() {
  dropBars()
  const n = rowEls().length
  if (sel >= n) sel = n - 1
  rowEls().forEach((r, idx) => r.classList.toggle('studio-on', idx === sel))
  paintCue(true)
  drawWave()
  syncPlayLabel()
  syncStatus()
  pushCues()
}

function buildCues() {
  return entries().map((e, i) => {
    const row = rowEls()[i]
    let x = -1
    let y = -1
    if (row && row.dataset.studioDrag === '1') {
      x = Number(row.dataset.studioX)
      y = Number(row.dataset.studioY)
    } else {
      const p = posOf(e.text)
      if (p) {
        x = p.x
        y = p.y
      } else if (row && row.dataset.studioX) {
        x = Number(row.dataset.studioX)
        y = Number(row.dataset.studioY)
      }
    }
    return {
      start: parseSubTime(e.start),
      end: parseSubTime(e.end),
      text: e.text,
      format: e.format || window._newSubFormat || 'srt',
      x, y,
    }
  })
}

function pushCues() {
  if (!extPlay) return
  clearTimeout(cueTimer)
  cueTimer = setTimeout(() => {
    StudioSetCues(playRes.x || 1920, playRes.y || 1080, buildCues())
  }, 40)
}

function setWatch(on) {
  watching = !!on
  document.querySelector('.studio')?.classList.toggle('watching', watching)
  const b = document.getElementById('studioWatchBtn')
  if (b) b.textContent = t(watching ? '返回编辑' : '观看')
  if (extPlay) StudioWatch(watching)
  setTimeout(sendBounds, 60)
}

function sendBounds() {
  if (!extPlay) return
  const wrap = document.getElementById('studioVideoWrap')
  if (!wrap || !tabOn()) return
  const r = wrap.getBoundingClientRect()
  const dpr = window.devicePixelRatio || 1
  if (r.width < 20 || r.height < 20) {
    StudioHide()
    return
  }
  StudioSetBounds(
    Math.round(r.left * dpr),
    Math.round(r.top * dpr),
    Math.round(r.width * dpr),
    Math.round(r.height * dpr),
  )
}

function hitCueFrac(x, y) {
  const t = nowTime()
  let best = -1
  let bestD = 0.16
  entries().forEach((e, i) => {
    const a = parseSubTime(e.start)
    const b = parseSubTime(e.end)
    if (!(b > a + 0.001 && t >= a && t < b)) return
    const row = rowEls()[i]
    let ax = 0.5
    let ay = 0.92
    const p = posOf(e.text)
    if (p) {
      ax = p.x
      ay = p.y
    } else if (row && row.dataset.studioX) {
      ax = Number(row.dataset.studioX)
      ay = Number(row.dataset.studioY)
    }
    const d = Math.hypot(ax - x, ay - y)
    if (d < bestD) {
      bestD = d
      best = i
    }
  })
  return best
}

function placeFrac(i, x, y) {
  const row = rowEls()[i]
  if (!row) return
  x = Math.min(1, Math.max(0, x))
  y = Math.min(1, Math.max(0, y))
  row.dataset.studioDrag = '1'
  row.dataset.studioX = String(x)
  row.dataset.studioY = String(y)
  pushCues()
}

function finishPicDrag() {
  if (!picDrag) return
  const i = picDrag.i
  const row = rowEls()[i]
  picDrag = null
  if (!row) return
  const fmt = (entries()[i] && entries()[i].format) || window._newSubFormat || 'srt'
  const x = Number(row.dataset.studioX)
  const y = Number(row.dataset.studioY)
  delete row.dataset.studioDrag
  if ((fmt === 'ass' || fmt === 'ssa') && Number.isFinite(x) && Number.isFinite(y)) {
    const ta = row.querySelector('.sub-textarea')
    if (ta) ta.value = upsertPos(ta.value, Math.round(x * playRes.x), Math.round(y * playRes.y))
    delete row.dataset.studioX
    delete row.dataset.studioY
  }
  pushCues()
}

function onPicMouse(m) {
  if (!m || !extPlay) return
  const x = Number(m.x)
  const y = Number(m.y)
  if (m.kind === 'down') {
    const hit = hitCueFrac(x, y)
    if (hit < 0) {
      window.studioTogglePlay()
      return
    }
    sel = hit
    rowEls().forEach((r, idx) => r.classList.toggle('studio-on', idx === sel))
    picDrag = { i: hit }
    placeFrac(hit, x, y)
    return
  }
  if (m.kind === 'move' && picDrag) {
    placeFrac(picDrag.i, x, y)
    return
  }
  if (m.kind === 'up') finishPicDrag()
}

function onPlayerTick(d) {
  if (!d) return
  if (typeof d.t === 'number' && d.t >= 0) extTime = d.t
  if (typeof d.dur === 'number' && d.dur > 0) extDur = d.dur
  if (typeof d.paused === 'boolean') extPaused = d.paused
  if (playStopAt != null && extTime >= playStopAt - 0.03) {
    playStopAt = null
    extPaused = true
    StudioCmd('pause', 0)
  }
  updateClock()
  syncPlayLabel()
  drawWave()
}

function cueLayouts(dur, w) {
  const out = []
  entries().forEach((e, i) => {
    const a = parseSubTime(e.start)
    const b = parseSubTime(e.end)
    if (!(b > a) || !(dur > 0)) return
    out.push({ i, a, b, x1: a / dur * w, x2: b / dur * w })
  })
  return out
}

function hitTest(px) {
  const c = document.getElementById('studioWave')
  const dur = mediaDuration()
  const w = c ? c.clientWidth : 0
  const time = w > 0 && dur > 0 ? Math.min(Math.max(px, 0), w) / w * dur : 0
  if (!(dur > 0) || !(w > 0)) return { kind: 'empty', time }
  const cues = cueLayouts(dur, w)
  let edge = null
  for (const cue of cues) {
    const nearStart = Math.abs(px - cue.x1) <= 6
    const nearEnd = Math.abs(px - cue.x2) <= 6
    if (!nearStart && !nearEnd) continue
    if (cue.x2 - cue.x1 < 14) continue
    const which = Math.abs(px - cue.x1) <= Math.abs(px - cue.x2) ? 'start' : 'end'
    if (!edge || cue.i === sel) edge = { kind: 'edge', edge: which, i: cue.i, time }
  }
  if (edge) return edge
  const playX = (nowTime() / dur) * w
  if (Math.abs(px - playX) <= 6) return { kind: 'scrub', time }
  for (let n = cues.length - 1; n >= 0; n--) {
    const cue = cues[n]
    if (px >= cue.x1 && px <= cue.x2) return { kind: 'body', i: cue.i, time }
  }
  return { kind: 'empty', time }
}

function timeAt(e) {
  const c = document.getElementById('studioWave')
  if (!c) return 0
  const r = c.getBoundingClientRect()
  const x = Math.min(Math.max(e.clientX - r.left, 0), r.width || 1)
  const dur = mediaDuration()
  return (x / (r.width || 1)) * dur
}

function snapshot() {
  return entries().map(e => ({
    start: parseSubTime(e.start),
    end: parseSubTime(e.end),
  }))
}

function resizeEdge(drag, time) {
  const o = drag.orig[drag.i]
  if (!o) return
  let start = o.start
  let end = o.end > o.start ? o.end : o.start + 0.4
  if (drag.edge === 'start') {
    start = Math.min(Math.max(0, time), end - 0.08)
    const prev = drag.orig[drag.i - 1]
    if (prev && Math.abs(prev.end - o.start) < 0.08) setRowTimes(drag.i - 1, null, start)
  } else {
    end = Math.max(time, start + 0.08)
    const dur = mediaDuration()
    if (dur > 0 && end > dur) end = dur
    const next = drag.orig[drag.i + 1]
    if (next && Math.abs(next.start - o.end) < 0.08) setRowTimes(drag.i + 1, end, null)
  }
  setRowTimes(drag.i, start, end)
}

function moveBody(drag, time) {
  const o = drag.orig[drag.i]
  if (!o) return
  const len = Math.max(0.08, o.end - o.start)
  let start = o.start + (time - drag.t0)
  let end = start + len
  const dur = mediaDuration()
  if (start < 0) {
    end -= start
    start = 0
  }
  if (dur > 0 && end > dur) {
    start -= end - dur
    end = dur
  }
  if (start < 0) start = 0
  setRowTimes(drag.i, start, end)
}

function commitPending() {
  if (!pending) return
  let a = pending.a
  let b = pending.b
  if (b < a) {
    const s = a
    a = b
    b = s
  }
  pending = null
  syncStatus()
  if (b - a < 0.12) {
    drawWave()
    return
  }
  let at = rowEls().length
  for (let n = 0; n < at; n++) {
    if (readTimes(n).start > a + 0.001) { at = n; break }
  }
  const i = window.addSubtitleRow(at)
  setRowTimes(i, a, b)
  sel = i
  const ta = rowEls()[i]?.querySelector('.sub-textarea')
  if (ta) ta.focus()
  studioRefresh()
}

function commitCue(node, i) {
  const wrapEl = document.getElementById('studioVideoWrap')
  if (!wrapEl) return
  const wr = wrapEl.getBoundingClientRect()
  const rect = contentRect()
  if (!(rect.w > 0) || !(rect.h > 0)) return
  const ax = wr.left + parseFloat(node.style.left || '0')
  const ay = wr.top + parseFloat(node.style.top || '0')
  const px = Math.min(1, Math.max(0, (ax - rect.x) / rect.w))
  const py = Math.min(1, Math.max(0, (ay - rect.y) / rect.h))
  const row = rowEls()[i]
  if (!row) return
  const fmt = (entries()[i] && entries()[i].format) || window._newSubFormat || 'srt'
  if (fmt === 'ass' || fmt === 'ssa') {
    const ta = row.querySelector('.sub-textarea')
    if (!ta) return
    ta.value = upsertPos(ta.value, Math.round(px * playRes.x), Math.round(py * playRes.y))
  } else {
    row.dataset.studioX = String(px)
    row.dataset.studioY = String(py)
  }
  paintCue(true)
}

function tabOn() {
  return document.getElementById('tab-subtitle')?.classList.contains('active')
}

function typingTarget(el) {
  if (!el || !el.tagName) return false
  const tag = el.tagName
  return tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT' || el.isContentEditable
}

export function initStudio() {
  if (booted) return
  booted = true
  bindSeek()
  const v = vid()
  const canvas = document.getElementById('studioWave')
  const cues = document.getElementById('studioCues')
  const table = body()
  if (v) {
    v.addEventListener('play', () => { syncPlayLabel(); kick() })
    v.addEventListener('pause', () => { playStopAt = null; syncPlayLabel(); updateClock(); drawWave() })
    v.addEventListener('timeupdate', () => {
      if (playStopAt != null && v.currentTime >= playStopAt - 0.03) {
        playStopAt = null
        v.pause()
        return
      }
      updateClock()
      paintCue()
      if (v.paused) drawWave()
    })
    v.addEventListener('seeked', () => { updateClock(); paintCue(); drawWave() })
    v.addEventListener('loadedmetadata', () => { syncEmpty(); drawWave(); paintCue(true) })
    v.addEventListener('click', () => window.studioTogglePlay())
    v.addEventListener('error', () => {
      if (Number(v.dataset.stamp) !== srcStamp) return
      if (!v.getAttribute('src')) return
      toastMsg('预览无法播放', 'warn')
    })
  }
  if (canvas) {
    canvas.addEventListener('mousedown', (e) => {
      if (e.button !== 0) return
      const rect = canvas.getBoundingClientRect()
      const hit = hitTest(e.clientX - rect.left)
      if (!(mediaDuration() > 0)) return
      waveDrag = {
        mode: hit.kind === 'edge' ? 'edge' : hit.kind === 'body' ? 'body' : hit.kind === 'scrub' ? 'scrub' : 'span',
        i: hit.i,
        edge: hit.edge,
        x0: e.clientX,
        t0: hit.time,
        moved: false,
        orig: snapshot(),
      }
      if (hit.kind === 'body' || hit.kind === 'edge') selectRow(hit.i)
      e.preventDefault()
    })
    canvas.addEventListener('contextmenu', (e) => {
      e.preventDefault()
      if (!(mediaDuration() > 0)) return
      const rect = canvas.getBoundingClientRect()
      const hit = hitTest(e.clientX - rect.left)
      if (hit.kind === 'body' || hit.kind === 'edge') selectRow(hit.i)
      seek(hit.time)
      applyEnd(hit.time)
      if (sel >= 0) selectRow(sel, { scroll: true })
    })
  }
  window.addEventListener('mousemove', (e) => {
    if (!waveDrag) return
    if (Math.abs(e.clientX - waveDrag.x0) > 4) waveDrag.moved = true
    if (!waveDrag.moved) return
    const time = timeAt(e)
    if (waveDrag.mode === 'scrub') seek(time)
    else if (waveDrag.mode === 'span') {
      pending = { a: waveDrag.t0, b: time }
      syncStatus()
      drawWave()
    } else if (waveDrag.mode === 'edge') {
      resizeEdge(waveDrag, time)
      paintCue(true)
      drawWave()
    } else if (waveDrag.mode === 'body') {
      moveBody(waveDrag, time)
      paintCue(true)
      drawWave()
    }
  })
  window.addEventListener('mouseup', (e) => {
    if (!waveDrag || e.button !== 0) return
    const drag = waveDrag
    waveDrag = null
    const time = timeAt(e)
    if (!drag.moved) {
      if (drag.mode === 'body' || drag.mode === 'edge') selectRow(drag.i, { seek: true, scroll: true })
      else if (drag.mode === 'scrub') seek(drag.t0)
      else {
        seek(drag.t0)
        applyStart(drag.t0)
        selectRow(sel, { scroll: true })
      }
      return
    }
    if (drag.mode === 'span') {
      if (Math.abs(time - drag.t0) >= 0.12) {
        pending = { a: drag.t0, b: time }
        syncStatus()
      } else {
        pending = null
        syncStatus()
        seek(time)
        applyStart(time)
      }
      drawWave()
    }
  })
  if (cues) {
    cues.addEventListener('pointerdown', (e) => {
      const node = e.target.closest('.studio-cue')
      if (!node) return
      e.preventDefault()
      e.stopPropagation()
      const i = Number(node.dataset.i)
      sel = i
      rowEls().forEach((r, idx) => r.classList.toggle('studio-on', idx === sel))
      const wrap = document.getElementById('studioVideoWrap').getBoundingClientRect()
      dragCue = {
        i,
        node,
        ox: e.clientX - (wrap.left + parseFloat(node.style.left || '0')),
        oy: e.clientY - (wrap.top + parseFloat(node.style.top || '0')),
      }
      node.setPointerCapture(e.pointerId)
    })
    cues.addEventListener('pointermove', (e) => {
      if (!dragCue) return
      const wrap = document.getElementById('studioVideoWrap').getBoundingClientRect()
      dragCue.node.style.left = (e.clientX - wrap.left - dragCue.ox) + 'px'
      dragCue.node.style.top = (e.clientY - wrap.top - dragCue.oy) + 'px'
    })
    const endCueDrag = () => {
      if (!dragCue) return
      const info = dragCue
      dragCue = null
      commitCue(info.node, info.i)
    }
    cues.addEventListener('pointerup', endCueDrag)
    cues.addEventListener('pointercancel', endCueDrag)
  }
  if (table) {
    table.addEventListener('click', (e) => {
      if (e.target.closest('.sub-del-btn')) return
      const row = e.target.closest('.sub-row')
      if (!row || !table.contains(row)) return
      const i = Number(row.dataset.i)
      selectRow(i, { seek: true, play: true, scroll: false })
    })
    table.addEventListener('focusin', (e) => {
      const row = e.target.closest?.('.sub-row')
      if (!row || !table.contains(row)) return
      const i = Number(row.dataset.i)
      if (i !== sel) selectRow(i, { scroll: false })
    })
    table.addEventListener('input', () => {
      dropBars()
      paintCue(true)
      drawWave()
      pushCues()
    })
  }
  document.addEventListener('keydown', (e) => {
    if (!tabOn() || e.repeat) return
    if ((e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && (e.key === 's' || e.key === 'S')) {
      e.preventDefault()
      window.saveSubtitle()
      return
    }
    if (e.key === 'Escape') {
      clearPending()
      drawWave()
      return
    }
    if (e.key === 'Tab' && e.target?.classList?.contains('sub-textarea')) {
      e.preventDefault()
      const row = e.target.closest('.sub-row')
      const rows = rowEls()
      const i = row ? Number(row.dataset.i) : -1
      if (e.shiftKey) {
        if (i > 0) rows[i - 1]?.querySelector('.sub-textarea')?.focus()
        return
      }
      if (i >= 0 && i < rows.length - 1) {
        rows[i + 1].querySelector('.sub-textarea')?.focus()
        return
      }
      window.addSubtitleRow(i + 1)
      return
    }
    if (typingTarget(e.target) || (e.target && e.target.closest && e.target.closest('button'))) return
    if (e.key === ' ' ) {
      e.preventDefault()
      window.studioTogglePlay()
    } else if (e.key === 'i' || e.key === 'I') {
      if (e.ctrlKey || e.metaKey || e.altKey) return
      e.preventDefault()
      window.studioSetStart()
    } else if (e.key === 'o' || e.key === 'O') {
      if (e.ctrlKey || e.metaKey || e.altKey) return
      e.preventDefault()
      window.studioSetEndNext()
    } else if (e.key === 'Enter' && pending) {
      e.preventDefault()
      commitPending()
    }
  })
  document.addEventListener('fullscreenchange', () => { drawWave(); layoutCues() })
  document.addEventListener('muxer-lang', () => {
    syncPlayLabel()
    syncStatus()
    paintCue(true)
    const b = document.getElementById('studioWatchBtn')
    if (b) b.textContent = t(watching ? '返回编辑' : '观看')
  })
  window.addEventListener('resize', () => { drawWave(); layoutCues() })
  if (window.ResizeObserver) {
    const ro = new ResizeObserver(() => { drawWave(); layoutCues() })
    const stage = document.getElementById('studioStage')
    if (stage) ro.observe(stage)
  }
  EventsOn('studio:error', (msg) => {
    toastMsg(tf('播放器启动失败: %s', msg || '无法播放'), 'warn')
  })
  EventsOn('studio:tick', onPlayerTick)
  EventsOn('studio:peaks', (data) => {
    if (!data) return
    if (Array.isArray(data.peaks)) peaks = data.peaks
    if (typeof data.duration === 'number' && data.duration > 0 && !(extDur > 0)) extDur = data.duration
    probeDur = extDur || data.duration || probeDur
    drawWave()
  })
  EventsOn('studio:mouse', onPicMouse)
  setInterval(() => {
    if (extPlay && tabOn()) sendBounds()
  }, 250)

  window.studioRefresh = studioRefresh
  window.studioPause = () => {
    if (extPlay) {
      StudioCmd('pause', 0)
      extPaused = true
      syncPlayLabel()
      return
    }
    const video = vid()
    if (video && !video.paused) video.pause()
  }
  window.studioHidePlayer = () => {
    if (watching) setWatch(false)
    if (extPlay) StudioHide()
  }
  window.studioSyncBounds = sendBounds
  window.studioToggleWatch = () => {
    if (!extPlay) return
    setWatch(!watching)
  }
  window.studioReset = () => {
    sel = -1
    pending = null
    playRes = { x: 1920, y: 1080 }
    syncStatus()
    studioRefresh()
  }
  window.studioInsertIndex = () => {
    const n = rowEls().length
    if (sel >= 0 && sel < n) return sel + 1
    return n
  }
  window.studioOnAdded = (i) => {
    sel = i
    studioRefresh()
  }
  window.studioOnDeleted = (i) => {
    if (sel === i) sel = Math.min(i, rowEls().length - 1)
    else if (sel > i) sel -= 1
    pending = null
    syncStatus()
    studioRefresh()
  }
  window.studioOnSubLoaded = async (path) => {
    sel = rowEls().length ? 0 : -1
    pending = null
    playRes = { x: 1920, y: 1080 }
    if (path && /\.ass$|\.ssa$/i.test(path)) {
      try {
        const lines = await ReadTextFile(path)
        if (lines) {
          for (const line of lines) {
            const mx = /^PlayResX:\s*(\d+)/i.exec(line)
            const my = /^PlayResY:\s*(\d+)/i.exec(line)
            if (mx) playRes.x = Number(mx[1]) || playRes.x
            if (my) playRes.y = Number(my[1]) || playRes.y
          }
        }
      } catch (_) {}
    }
    syncStatus()
    studioRefresh()
  }
  window.studioTogglePlay = () => {
    if (extPlay) {
      playStopAt = null
      extPaused = !extPaused
      syncPlayLabel()
      StudioCmd('toggle', 0)
      return
    }
    const video = vid()
    if (!video || !video.getAttribute('src')) return
    if (video.paused) video.play().catch(() => {})
    else {
      playStopAt = null
      video.pause()
    }
  }
  window.studioSetStart = () => {
    if (!hasVideo()) return
    applyStart(nowTime())
    selectRow(sel, { scroll: true })
  }
  window.studioSetEndNext = () => {
    if (!hasVideo()) return
    const tnow = nowTime()
    if (sel < 0 || !rowEls()[sel]) applyStart(tnow)
    applyEnd(tnow)
    const end = readTimes(sel).end
    const next = sel + 1
    if (!rowEls()[next]) window.addSubtitleRow()
    const row = rowEls()[next]
    const n = readTimes(next)
    const text = row?.querySelector('.sub-textarea')?.value || ''
    if (!(n.end > n.start + 0.05)) setRowTimes(next, end, end + guessDur(text))
    selectRow(next, { scroll: true })
    rowEls()[next]?.querySelector('.sub-textarea')?.focus()
  }
  window.studioPlayLine = () => {
    if (sel < 0) return
    const { start, end } = readTimes(sel)
    if (end > start) playRange(start, end)
  }
  window.studioPlayEdge = (which) => {
    if (sel < 0) return
    const { start, end } = readTimes(sel)
    if (!(end > start)) return
    if (which === 'tail') playRange(Math.max(start, end - 0.5), end)
    else playRange(start, Math.min(end, start + 0.5))
  }
  window.studioFullscreen = () => {
    if (extPlay) {
      StudioCmd('fullscreen', 0)
      return
    }
    const el = document.getElementById('studioStage')
    if (!el) return
    if (document.fullscreenElement) document.exitFullscreen()
    else el.requestFullscreen?.()
  }
  window.studioOpenVideo = async () => {
    const f = await SelectVideoFile('选择视频文件')
    if (!f) return
    const mine = ++openToken
    peaks = []
    probeDur = 0
    extTime = 0
    extDur = 0
    let err = ''
    try {
      err = await StudioOpen(f) || ''
    } catch (e) {
      err = '播放器启动失败: %s\n' + ((e && e.message) || String(e))
    }
    if (mine !== openToken) return
    if (err) {
      const cut = err.indexOf('\n')
      toastMsg(cut >= 0 ? tf(err.slice(0, cut), err.slice(cut + 1)) : err, 'warn')
      return
    }
    extPlay = true
    extPaused = false
    syncEmpty()
    syncPlayLabel()
    sendBounds()
    await new Promise(r => setTimeout(r, 80))
    if (mine !== openToken) return
    try {
      err = await StudioLoad(f) || ''
    } catch (e) {
      err = '播放器启动失败: %s\n' + ((e && e.message) || String(e))
    }
    if (mine !== openToken) return
    if (err) {
      extPlay = false
      StudioHide()
      const cut = err.indexOf('\n')
      toastMsg(cut >= 0 ? tf(err.slice(0, cut), err.slice(cut + 1)) : err, 'warn')
      syncEmpty()
      return
    }
    pushCues()
    drawWave()
  }
  syncPlayLabel()
  syncEmpty()
}
