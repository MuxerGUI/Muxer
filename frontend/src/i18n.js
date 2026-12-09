import zhTW from './locales/zh-TW.json'
import en from './locales/en.json'
import { GetLanguage, SetLanguage } from '../wailsjs/go/main/App.js'

const PACKS = { 'zh-TW': zhTW, en }
const SKIP_TEXT = 'code, pre, script, style, #langSelect, #logArea, #dedupLogArea, #wmLogArea, #subTableBody, #analysisTableBody, #studioCues'
const SKIP_ATTR = 'script, style, #langSelect'

let current = 'zh-CN'
let pack = {}
let busy = false
let watcher

export function language() {
  return current
}

export function t(s) {
  if (s == null) return s
  const str = String(s)
  if (current === 'zh-CN' || str === '') return str
  const hit = pack[str]
  return hit != null && hit !== '' ? hit : str
}

export function tf(format, ...args) {
  let i = 0
  return t(format).replace(/%s/g, () => String(args[i++] ?? ''))
}

function hasHan(s) {
  return /[\u4e00-\u9fff]/.test(s)
}

function skipped(el, sel) {
  return !el || el.closest(sel) || el.closest('[data-i18n-live]')
}

function mark(root) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT)
  const nodes = []
  while (walker.nextNode()) nodes.push(walker.currentNode)
  for (const n of nodes) {
    const raw = n.nodeValue || ''
    if (!hasHan(raw)) continue
    const p = n.parentElement
    if (!p || skipped(p, SKIP_TEXT)) continue
    const trimmed = raw.trim()
    if (!trimmed) continue
    if (p.childNodes.length === 1 && p.children.length === 0) {
      if (!p.hasAttribute('data-i18n')) p.setAttribute('data-i18n', trimmed)
      continue
    }
    if (p.hasAttribute('data-i18n') && p.childNodes.length === 1) continue
    const span = document.createElement('span')
    span.setAttribute('data-i18n', trimmed)
    span.textContent = trimmed
    const lead = raw.match(/^\s*/)[0]
    const tail = raw.match(/\s*$/)[0]
    const frag = document.createDocumentFragment()
    if (lead) frag.appendChild(document.createTextNode(lead))
    frag.appendChild(span)
    if (tail && tail !== lead) frag.appendChild(document.createTextNode(tail))
    n.parentNode.replaceChild(frag, n)
  }
  root.querySelectorAll('[placeholder], [title]').forEach(el => {
    if (skipped(el, SKIP_ATTR)) return
    for (const attr of ['placeholder', 'title']) {
      const v = el.getAttribute(attr)
      if (!v || !hasHan(v)) continue
      const key = 'data-i18n-' + attr
      if (!el.hasAttribute(key)) el.setAttribute(key, v)
    }
  })
}

function paint() {
  document.querySelectorAll('[data-i18n]').forEach(el => {
    if (el.closest('[data-i18n-live]')) return
    const next = t(el.getAttribute('data-i18n'))
    if (el.children.length === 0) {
      if (el.textContent !== next) el.textContent = next
      return
    }
    for (const n of el.childNodes) {
      if (n.nodeType === 3 && n.nodeValue.trim()) {
        if (n.nodeValue !== next) n.nodeValue = next
      }
    }
  })
  document.querySelectorAll('[data-i18n-placeholder]').forEach(el => {
    el.placeholder = t(el.getAttribute('data-i18n-placeholder'))
  })
  document.querySelectorAll('[data-i18n-title]').forEach(el => {
    el.title = t(el.getAttribute('data-i18n-title'))
  })
  const sel = document.getElementById('langSelect')
  if (sel && sel.value !== current) sel.value = current
  document.documentElement.lang = current
}

function translateTree() {
  const root = document.body
  if (!root) return
  if (watcher) watcher.disconnect()
  busy = true
  mark(root)
  paint()
  busy = false
}

function armWatcher() {
  if (!watcher || !document.body || current === 'zh-CN') return
  watcher.observe(document.body, { childList: true, subtree: true, characterData: true })
}

export function applyLanguage(lang, persist) {
  current = lang === 'zh-TW' || lang === 'en' ? lang : 'zh-CN'
  pack = PACKS[current] || {}
  translateTree()
  document.dispatchEvent(new CustomEvent('muxer-lang'))
  armWatcher()
  if (persist) {
    try { localStorage.setItem('muxer-lang', current) } catch (_) {}
    SetLanguage(current).catch(() => {})
  }
}

export async function initLanguage() {
  let lang = 'zh-CN'
  try {
    lang = await GetLanguage()
  } catch (_) {
    try { lang = localStorage.getItem('muxer-lang') || 'zh-CN' } catch (_) {}
  }
  if (!watcher) {
    watcher = new MutationObserver(() => {
      if (busy || current === 'zh-CN') return
      translateTree()
      armWatcher()
    })
  }
  applyLanguage(lang, false)
}

window.setLanguage = (lang) => applyLanguage(lang, true)
