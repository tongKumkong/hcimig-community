// A minimal DOM for testing the console in plain Node (no packages).
// It implements only what web/*.js uses; anything else throws, so a test
// fails loudly instead of passing by accident.
'use strict';

class Node {
  constructor(doc) { this.ownerDocument = doc; this.parentNode = null; this.childNodes = []; }
  get firstChild() { return this.childNodes[0] || null; }
  get children() { return this.childNodes.filter((c) => c.nodeType === 1); }
  appendChild(c) {
    if (c.nodeType === 11) { c.childNodes.slice().forEach((x) => this.appendChild(x)); return c; }
    if (c.parentNode) c.parentNode.removeChild(c);
    c.parentNode = this; this.childNodes.push(c); return c;
  }
  removeChild(c) {
    const i = this.childNodes.indexOf(c);
    if (i < 0) throw new Error('removeChild: not a child');
    this.childNodes.splice(i, 1); c.parentNode = null;
    // As a browser: the page emptied under the reader is clamped to its top.
    const w = this.ownerDocument && this.ownerDocument.defaultView;
    if (w && !this.childNodes.length && this.getAttribute && this.getAttribute('id') === 'main') w.pageYOffset = 0;
    return c;
  }
  insertBefore(n, ref) {
    if (!ref) return this.appendChild(n);
    if (n.parentNode) n.parentNode.removeChild(n);
    const i = this.childNodes.indexOf(ref);
    if (i < 0) throw new Error('insertBefore: not a child');
    this.childNodes.splice(i, 0, n); n.parentNode = this; return n;
  }
  replaceChild(n, old) {
    const i = this.childNodes.indexOf(old);
    if (i < 0) throw new Error('replaceChild: not a child');
    if (n.parentNode) n.parentNode.removeChild(n);
    this.childNodes[i] = n; n.parentNode = this; old.parentNode = null; return old;
  }
  contains(n) { for (let x = n; x; x = x.parentNode) if (x === this) return true; return false; }
  get textContent() { return this.childNodes.map((c) => c.textContent).join(''); }
  set textContent(v) { this.childNodes.forEach((c) => { c.parentNode = null; }); this.childNodes = []; if (v !== '' && v != null) this.appendChild(this.ownerDocument.createTextNode(String(v))); }
}
class Text extends Node {
  constructor(doc, data) { super(doc); this.nodeType = 3; this.data = data; }
  get textContent() { return this.data; }
  set textContent(v) { this.data = String(v); }
}
class Fragment extends Node { constructor(doc) { super(doc); this.nodeType = 11; } }

function matches(el, sel) {
  return sel.split(',').some((s) => {
    s = s.trim();
    const in2 = /^(.+) ([^ \]]+|[^ ]*\[[^\]]*\])$/.exec(s); // "A B": a B somewhere within an A
    if (in2) {
      if (!matches(el, in2[2])) return false;
      for (let x = el.parentNode; x && x.tagName; x = x.parentNode) if (matches(x, in2[1])) return true;
      return false;
    }
    const m = /^([a-zA-Z0-9]*)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)$/.exec(s);
    if (!m) throw new Error('fakedom: unsupported selector ' + s);
    if (m[1] && el.tagName !== m[1].toUpperCase()) return false;
    const classes = m[2] ? m[2].split('.').filter(Boolean) : [];
    if (classes.some((c) => !el.classList.contains(c))) return false;
    const attrs = m[3] ? m[3].slice(1, -1).split('][') : [];
    return attrs.every((a) => {
      const p = a.split('=');
      if (!el.hasAttribute(p[0])) return false;
      return p.length < 2 || el.getAttribute(p[0]) === p[1].replace(/^["']|["']$/g, '');
    });
  });
}

class Element extends Node {
  constructor(doc, tag, ns) {
    super(doc);
    this.nodeType = 1; this.tagName = tag.toUpperCase(); this.namespaceURI = ns || null;
    this.attrs = {}; this.listeners = {}; this.styleMap = {};
    this.value = ''; this.checked = false; this.disabled = false; this.selected = false; this.hidden = false; this.open = false;
    this.scrollTop = 0; this.scrollHeight = 0; this.clientHeight = 0;
    const self = this;
    this.style = { setProperty(k, v) { self.styleMap[k] = v; }, getPropertyValue(k) { return self.styleMap[k] || ''; } };
    this.classList = {
      add: (...c) => { const s = new Set(self.className.split(/\s+/).filter(Boolean)); c.forEach((x) => s.add(x)); self.className = [...s].join(' '); },
      remove: (...c) => { self.className = self.className.split(/\s+/).filter((x) => x && c.indexOf(x) < 0).join(' '); },
      contains: (c) => self.className.split(/\s+/).indexOf(c) >= 0,
      toggle: (c, on) => { const has = self.classList.contains(c); if (on === undefined ? !has : on) self.classList.add(c); else self.classList.remove(c); }
    };
  }
  get className() { return this.attrs.class || ''; }
  set className(v) { this.attrs.class = String(v); }
  get id() { return this.attrs.id || ''; }
  set id(v) { this.attrs.id = String(v); }
  setAttribute(k, v) {
    if (k === 'style') throw new Error('fakedom: inline style attributes are blocked by the CSP');
    if (/^on/i.test(k)) throw new Error('fakedom: inline event handler attribute ' + k);
    this.attrs[k] = String(v);
  }
  getAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k) ? this.attrs[k] : null; }
  hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); }
  removeAttribute(k) { delete this.attrs[k]; }
  addEventListener(t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); }
  removeEventListener(t, f) { this.listeners[t] = (this.listeners[t] || []).filter((x) => x !== f); }
  dispatchEvent(ev) {
    ev.target = ev.target || this; ev.currentTarget = this;
    (this.listeners[ev.type] || []).slice().forEach((f) => f(ev));
    if (ev.bubbles !== false && this.parentNode && this.parentNode.dispatchEvent && !ev.stopped) this.parentNode.dispatchEvent(ev);
    else if (ev.bubbles !== false && !this.parentNode && this === this.ownerDocument.documentElement) this.ownerDocument.dispatchEvent(ev);
    return !ev.defaultPrevented;
  }
  click() {
    if (this.disabled) return;
    const ev = mkEvent('click');
    this.dispatchEvent(ev);
    if (!ev.defaultPrevented && this.tagName === 'A' && this.getAttribute('href') && this.getAttribute('href').charAt(0) === '#') {
      this.ownerDocument.defaultView.location.hash = this.getAttribute('href');
    }
  }
  focus(o) {
    this.ownerDocument.activeElement = this;
    // As a browser: focusing scrolls the element into view (the fake puts
    // every element at the top) unless preventScroll is asked.
    const w = this.ownerDocument.defaultView;
    if (w && !(o && o.preventScroll)) w.pageYOffset = 0;
  }
  blur() { if (this.ownerDocument.activeElement === this) this.ownerDocument.activeElement = this.ownerDocument.body; }
  select() {}
  closest(sel) { for (let x = this; x && x.nodeType === 1; x = x.parentNode) if (matches(x, sel)) return x; return null; }
  querySelectorAll(sel) { const out = []; const walk = (n) => n.children.forEach((c) => { if (matches(c, sel)) out.push(c); walk(c); }); walk(this); return out; }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  showModal() { this.open = true; this.attrs.open = ''; }
  close() { this.open = false; delete this.attrs.open; }
}
function mkEvent(type, o) {
  return Object.assign({ type, bubbles: true, defaultPrevented: false, preventDefault() { this.defaultPrevented = true; }, stopPropagation() { this.stopped = true; } }, o || {});
}

class Document extends Element {
  constructor() {
    super(null, '#document');
    this.ownerDocument = this; this.nodeType = 9;
    this.documentElement = this.createElement('html');
    this.documentElement.parentNode = null;
    this.body = this.createElement('body');
    this.documentElement.appendChild(this.body);
    this.activeElement = this.body;
    this.readyState = 'complete';
    this.title = '';
  }
  createElement(t) { return new Element(this, t); }
  createElementNS(ns, t) { return new Element(this, t, ns); }
  createTextNode(s) { return new Text(this, String(s)); }
  createDocumentFragment() { return new Fragment(this); }
  getElementById(id) { const walk = (n) => { for (const c of n.children) { if (c.id === id) return c; const f = walk(c); if (f) return f; } return null; }; return walk(this.documentElement); }
  querySelectorAll(sel) { return this.documentElement.querySelectorAll(sel); }
}

// Virtual timers: nothing runs until the test advances the clock.
function makeTimers() {
  let now = 0, seq = 0, q = [];
  return {
    setTimeout(fn, ms) { const id = ++seq; q.push({ id, at: now + (ms || 0), fn, every: 0 }); return id; },
    setInterval(fn, ms) { const id = ++seq; q.push({ id, at: now + ms, fn, every: ms, interval: true }); return id; },
    clearTimeout(id) { q = q.filter((x) => x.id !== id); },
    clearInterval(id) { q = q.filter((x) => x.id !== id); },
    // run timeouts due within ms (intervals only when withIntervals)
    async advance(ms, withIntervals) {
      const end = now + ms;
      for (let guard = 0; guard < 10000; guard++) {
        await new Promise((r) => setImmediate(r));
        const due = q.filter((x) => x.at <= end && (withIntervals || !x.interval)).sort((a, b) => a.at - b.at)[0];
        if (!due) break;
        now = Math.max(now, due.at);
        if (due.every) due.at = now + due.every; else q = q.filter((x) => x !== due);
        due.fn();
      }
      now = end;
      await new Promise((r) => setImmediate(r));
    },
    pending() { return q.length; },
    now() { return now; }
  };
}

function makeWindow(url, extra) {
  const doc = new Document();
  const timers = makeTimers();
  // Date follows the virtual timers, so ETAs and "5 min ago" are testable.
  const base = Date.now();
  class FakeDate extends Date {
    constructor(...a) { if (a.length) super(...a); else super(base + timers.now()); }
    static now() { return base + timers.now(); }
  }
  const u = new URL(url);
  const listeners = {};
  const store = {};
  const win = {
    document: doc, HC_TEST: true,
    navigator: { language: 'en-US', clipboard: { writeText: () => Promise.resolve() } },
    localStorage: { getItem: (k) => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: (k) => { delete store[k]; } },
    setTimeout: timers.setTimeout, setInterval: timers.setInterval, clearTimeout: timers.clearTimeout, clearInterval: timers.clearInterval,
    addEventListener(t, f) { (listeners[t] = listeners[t] || []).push(f); },
    dispatch(t) { (listeners[t] || []).forEach((f) => f(mkEvent(t))); },
    pageYOffset: 0, scrollTo(x, y) { this.pageYOffset = typeof x === 'object' ? (x.top || 0) : (y || 0); }, timers, store,
    URL, Promise, JSON, Math, Date: FakeDate, Object, Array, String, Number, Error, RegExp, Set, Map, encodeURIComponent, decodeURIComponent, parseInt, isNaN, console
  };
  const loc = {
    pathname: u.pathname, search: u.search, _hash: u.hash,
    get hash() { return this._hash; },
    set hash(h) { h = h.charAt(0) === '#' ? h : '#' + h; if (h === this._hash) return; this._hash = h; timers.setTimeout(() => win.dispatch('hashchange'), 0); }
  };
  win.location = loc;
  win.history = { replaceState(s, t, url2) { const v = new URL(url2, 'https://x' + loc.pathname); loc.pathname = v.pathname; loc.search = v.search; loc._hash = v.hash; } };
  doc.defaultView = win;
  doc.addEventListener = function (t, f) { (this.listeners[t] = this.listeners[t] || []).push(f); };
  doc.dispatchEvent = function (ev) { (this.listeners[ev.type] || []).forEach((f) => f(ev)); return true; };
  const root = doc.createElement('div'); root.id = 'root'; doc.body.appendChild(root);
  Object.assign(win, extra || {});
  win.window = win; win.globalThis = win;
  return win;
}

module.exports = { makeWindow, mkEvent };
