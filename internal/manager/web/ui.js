/* hcimig console: DOM helpers and components. Everything from the API is
   inserted as text (text nodes, textContent, attribute values), never as
   HTML. Sizes set at run time go through the CSS object model, which the
   Content-Security-Policy allows (inline style attributes are blocked). */
(function (root) {
  'use strict';
  var HC = root.HC = root.HC || {};
  var doc = root.document;
  var t = function (k, v) { return HC.t(k, v); };

  // el('div', {class:'x', on:{click:f}, css:{width:'4%'}}, child, 'text', [more])
  function el(tag, attrs) {
    var e = doc.createElement(tag);
    setAttrs(e, attrs);
    for (var i = 2; i < arguments.length; i++) add(e, arguments[i]);
    if (attrs && /(^| )server-text( |$)/.test(attrs['class'] || '')) serverText(e);
    return e;
  }
  // serverText: text the manager wrote (class server-text) is said in the
  // reader's language where the console knows the sentence
  // (HC.core.managerText), and with its times in this browser's zone, as
  // every other time on the page (the manager's record keeps UTC;
  // HC.core.localTimes).
  function serverText(e) {
    var c = HC.core, cs = e.childNodes;
    if (!c || !c.localTimes) return;
    for (var i = 0; i < cs.length; i++) {
      if (cs[i].nodeType === 3) { var v = c.localTimes(c.managerText(cs[i].data)); if (v !== cs[i].data) cs[i].data = v; }
    }
  }
  function setAttrs(e, a) {
    if (!a) return;
    Object.keys(a).forEach(function (k) {
      var v = a[k];
      if (v == null || v === false) return;
      if (k === 'on') Object.keys(v).forEach(function (ev) { e.addEventListener(ev, v[ev]); });
      else if (k === 'class') e.className = v;
      else if (k === 'css') Object.keys(v).forEach(function (p) { e.style.setProperty(p, v[p]); });
      else if (k === 'text') e.textContent = String(v);
      else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'selected' || k === 'hidden') e[k] = v;
      else if (k === 'key') e.setAttribute('data-key', v);
      else e.setAttribute(k, v === true ? '' : String(v));
    });
  }
  function add(e, c) {
    if (c == null || c === false || c === '') return;
    if (Array.isArray(c)) { c.forEach(function (x) { add(e, x); }); return; }
    e.appendChild(c.nodeType ? c : doc.createTextNode(String(c)));
  }
  function frag() { var f = doc.createDocumentFragment(); for (var i = 0; i < arguments.length; i++) add(f, arguments[i]); return f; }

  // tf: a translated template whose placeholders are nodes, e.g.
  // tf('x', {name: el('strong', null, 'web01')}). Word order stays the
  // translator's; nothing is concatenated around the template.
  function tf(key, vars) {
    var out = [];
    HC.parts(key, vars).forEach(function (p) { out.push(p.node !== undefined ? p.node : p.text); });
    return out;
  }

  // ---------------------------------------------------------------- icons
  var ICONS = {
    plus: 'M12 5v14M5 12h14',
    back: 'M15 18l-6-6 6-6',
    next: 'M9 18l6-6-6-6',
    check: 'M5 12.5l4.5 4.5L19 7.5',
    x: 'M6 6l12 12M18 6L6 18',
    alert: 'M12 3l9.5 17h-19L12 3zM12 10v4.5M12 17.6v.1',
    clock: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 7.5V12l3 2',
    copy: 'M9 9h10v11H9zM5 15V4h10',
    sun: 'M12 8a4 4 0 1 0 0 8 4 4 0 0 0 0-8zM12 2v2M12 20v2M4.9 4.9l1.4 1.4M17.7 17.7l1.4 1.4M2 12h2M20 12h2M4.9 19.1l1.4-1.4M17.7 6.3l1.4-1.4',
    moon: 'M20 14.5A8 8 0 0 1 9.5 4a8 8 0 1 0 10.5 10.5z',
    auto: 'M12 3a9 9 0 1 0 0 18zM12 3a9 9 0 0 1 0 18',
    terminal: 'M4 5h16v14H4zM7.5 9.5l3 2.5-3 2.5M12.5 15h4',
    windows: 'M4 6l7-1v6.5H4zM13 4.7L20 4v7.5h-7zM4 12.5h7V19l-7-1zM13 12.5h7V20l-7-1z',
    stack: 'M12 3l9 4.5-9 4.5-9-4.5zM3 12l9 4.5 9-4.5M3 16.5L12 21l9-4.5',
    disc: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 9.5a2.5 2.5 0 1 0 0 5 2.5 2.5 0 0 0 0-5z',
    server: 'M4 4h16v6H4zM4 14h16v6H4zM8 7h.1M8 17h.1',
    cloud: 'M7 18h10.5a4.5 4.5 0 0 0 .6-9 6 6 0 0 0-11.6 1.6A3.8 3.8 0 0 0 7 18z',
    download: 'M12 4v11M7.5 10.5L12 15l4.5-4.5M5 20h14',
    lock: 'M6 11h12v9H6zM8.5 11V8a3.5 3.5 0 0 1 7 0v3',
    search: 'M10.5 4a6.5 6.5 0 1 0 0 13 6.5 6.5 0 0 0 0-13zM15.5 15.5L20 20',
    today: 'M4 6h16v14H4zM4 10h16M9 3v4M15 3v4',
    lanes: 'M4 5h4v14H4zM10 5h4v9h-4zM16 5h4v5h-4z',
    table: 'M4 5h16v14H4zM4 10h16M4 14.5h16M10 5v14',
    pin: 'M12 21s-7-6.2-7-11.5A7 7 0 0 1 19 9.5C19 14.8 12 21 12 21zM12 7.5a2 2 0 1 0 0 4 2 2 0 0 0 0-4z',
    trash: 'M5 7h14M10 7V4.5h4V7M7 7l1 13h8l1-13',
    refresh: 'M19 12a7 7 0 1 1-2.05-4.95M19 4.5V9h-4.5',
    globe: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM3 12h18M12 3c2.5 2.6 3.7 5.6 3.7 9s-1.2 6.4-3.7 9c-2.5-2.6-3.7-5.6-3.7-9S9.5 5.6 12 3z',
    info: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM12 11v5.5M12 7.6v.1',
    play: 'M8 5.5v13l10.5-6.5z',
    pause: 'M9 5v14M15 5v14',
    up: 'M12 19V5M5 12l7-7 7 7',
    down: 'M12 5v14M5 12l7 7 7-7',
    gear: 'M12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6zM12 2.5v3M12 18.5v3M2.5 12h3M18.5 12h3M5.3 5.3l2.1 2.1M16.6 16.6l2.1 2.1M5.3 18.7l2.1-2.1M16.6 7.4l2.1-2.1',
    key: 'M14.5 4a5.5 5.5 0 1 0 0 11 5.5 5.5 0 0 0 0-11zM10.6 13.4L4 20M6.5 17.5L9 20',
    eye: 'M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12zM12 9a3 3 0 1 0 0 6 3 3 0 0 0 0-6z',
    logout: 'M10 4H5v16h5M14.5 8l4 4-4 4M18.5 12H9',
    power: 'M12 3.5v8M6.6 6.9a7.6 7.6 0 1 0 10.8 0',
    net: 'M9 3.5h6v5H9zM12 8.5v3.5M5 15.5V12h14v3.5M3 15.5h4v5H3zM10 15.5h4v5h-4zM17 15.5h4v5h-4z',
    netoff: 'M9 3.5h6v5H9zM12 8.5v3.5M5 15.5V12h14v3.5M3 15.5h4v5H3zM17 15.5h4v5h-4zM3.5 3.5l17 17',
    running: 'M12 3a9 9 0 1 0 0 18 9 9 0 0 0 0-18zM10 8.8v6.4l5.2-3.2z',
    arrow: 'M4 12h15M14 7l5 5-5 5',
    vm: 'M3.5 5h17v11h-17zM8 20h8M12 16v4M7.5 9.5h4M7.5 12h6',
    list: 'M9 6h11M9 12h11M9 18h11M4.5 6h.1M4.5 12h.1M4.5 18h.1',
    wave: 'M3 8c3-3 6-3 9 0s6 3 9 0M3 13c3-3 6-3 9 0s6 3 9 0M3 18c3-3 6-3 9 0s6 3 9 0',
    users: 'M9 11a3.5 3.5 0 1 0 0-7 3.5 3.5 0 0 0 0 7zM2.5 20c.5-3.6 3.2-6 6.5-6s6 2.4 6.5 6M16 4.3a3.5 3.5 0 0 1 0 6.4M18 14.3c2 .8 3.2 2.9 3.5 5.7',
    box: 'M3.5 7.5 12 3.5l8.5 4v9L12 20.5l-8.5-4zM3.5 7.5 12 11.5l8.5-4M12 11.5v9',
    shield: 'M12 3 4.5 6v5.5c0 4.5 3.2 8 7.5 9.5 4.3-1.5 7.5-5 7.5-9.5V6z'
  };
  var SVGNS = 'http://www.w3.org/2000/svg';
  function icon(name, cls) {
    var s = doc.createElementNS(SVGNS, 'svg');
    s.setAttribute('viewBox', '0 0 24 24');
    s.setAttribute('aria-hidden', 'true');
    s.setAttribute('focusable', 'false');
    s.setAttribute('class', 'icon' + (cls ? ' ' + cls : ''));
    var p = doc.createElementNS(SVGNS, 'path');
    p.setAttribute('d', ICONS[name] || ICONS.info);
    s.appendChild(p);
    return s;
  }

  // -------------------------------------------------------------- buttons
  // button(label, {variant, icon, onClick, disabled, key, size, title, type})
  // An onClick that returns a promise puts the button in its busy state until
  // the promise settles; a second press meanwhile does nothing.
  function button(label, o) {
    o = o || {};
    var b = el('button', {
      type: o.type || 'button', class: 'btn btn-' + (o.variant || 'secondary') + (o.size ? ' btn-' + o.size : '') + (o.cls ? ' ' + o.cls : ''),
      disabled: !!o.disabled, key: o.key, title: o.title, 'aria-label': o.ariaLabel, 'aria-describedby': o.describedby
    }, o.icon ? icon(o.icon) : null, label != null ? el('span', { class: 'btn-label' }, label) : null);
    if (o.onClick) b.addEventListener('click', function (ev) { runBusy(b, function () { return o.onClick(ev, b); }); });
    return b;
  }
  function runBusy(b, fn) {
    if (b.getAttribute('aria-busy') === 'true') return;
    var r;
    try { r = fn(); } catch (e) { HC.ui.toast(HC.core.managerText(e && e.message || e), 'bad'); return; }
    if (r && typeof r.then === 'function') {
      b.setAttribute('aria-busy', 'true');
      b.classList.add('is-busy');
      var wasDisabled = b.disabled;
      b.disabled = true;
      var done = function () { b.removeAttribute('aria-busy'); b.classList.remove('is-busy'); b.disabled = wasDisabled; };
      r.then(done, function (e) { done(); if (e && !e.handled) HC.ui.toast(HC.core.managerText(e.message || e), 'bad'); });
    }
  }
  // menuSide: on which side of its button (from top to bottom) a menu of
  // height h opens, inside a box (boxTop to boxBottom) that cuts off what
  // leaves it: below when it fits there, else above when it fits there,
  // else where there is more room.
  function menuSide(top, bottom, h, boxTop, boxBottom) {
    var below = boxBottom - bottom, above = top - boxTop, need = h + 10;
    if (below >= need) return 'down';
    if (above >= need) return 'up';
    return above > below ? 'up' : 'down';
  }
  // placeMore: an opened menu is put on the side where it can be seen. The
  // box is the window, made smaller by every box around the menu that cuts
  // off or scrolls what leaves it (a card with rounded corners, a table
  // that scrolls). Seen by the owner on the Destinations page: the menu of
  // a card's last row opened below the card's edge and nothing of it showed.
  function placeMore(d, sum, panel) {
    if (!d.hasAttribute('open') || !panel.getBoundingClientRect || !root.getComputedStyle) return;
    d.removeAttribute('data-side');
    var p = panel.getBoundingClientRect(), s = sum.getBoundingClientRect();
    var top = 0, bottom = root.innerHeight || (doc.documentElement && doc.documentElement.clientHeight) || 0;
    for (var a = d.parentNode; a && a.nodeType === 1 && a !== doc.documentElement; a = a.parentNode) {
      var ov = root.getComputedStyle(a).overflowY;
      if (ov && ov !== 'visible') {
        var r = a.getBoundingClientRect();
        if (r.top > top) top = r.top;
        if (r.bottom < bottom) bottom = r.bottom;
      }
    }
    if (bottom <= top) return;
    var side = menuSide(s.top, s.bottom, p.height, top, bottom);
    if (side === 'up') d.setAttribute('data-side', 'up');
    var q = panel.getBoundingClientRect();
    if ((q.top < top || q.bottom > bottom) && panel.scrollIntoView) panel.scrollIntoView({ block: 'nearest' });
  }
  // more(label, items, {key, up, variant}): the rarely used actions of a
  // bar or a card behind one button. It closes when one of them is pressed,
  // on Escape, and when something outside it is pressed. It opens below its
  // button, or above it when it would not be seen below (up: always above).
  function more(label, items, o) {
    o = o || {};
    var sum = el('summary', { class: 'btn btn-' + (o.variant || 'secondary') + ' btn-sm', key: o.key ? o.key + '-sum' : null }, el('span', { class: 'btn-label' }, label), icon('down'));
    var panel = el('div', { class: 'more-panel' }, items);
    var d = el('details', { class: 'more' + (o.up ? ' more-up' : ''), 'data-more': o.key || '1' }, sum, panel);
    d.addEventListener('click', function (e) {
      var b = e.target && e.target.closest ? e.target.closest('.btn') : null;
      if (b && panel.contains(b)) d.removeAttribute('open');
    });
    d.addEventListener('keydown', function (e) { if (e.key === 'Escape' && d.hasAttribute && d.hasAttribute('open')) { e.stopPropagation(); d.removeAttribute('open'); if (sum.focus) sum.focus(); } });
    if (!o.up) d.addEventListener('toggle', function () { if (d.hasAttribute && d.hasAttribute('open')) placeMore(d, sum, panel); });
    if (!more.wired && doc.addEventListener) {
      more.wired = true;
      doc.addEventListener('click', function (e) {
        if (!doc.querySelectorAll) return;
        var open = doc.querySelectorAll('details.more');
        for (var i = 0; i < open.length; i++) if (open[i].hasAttribute && open[i].hasAttribute('open') && !(open[i].contains && open[i].contains(e.target))) open[i].removeAttribute('open');
      });
    }
    return d;
  }
  function linkButton(label, href, o) {
    o = o || {};
    return el('a', { class: 'btn btn-' + (o.variant || 'secondary') + (o.size ? ' btn-' + o.size : '') + (o.cls ? ' ' + o.cls : ''), href: href, key: o.key, download: o.download, title: o.title },
      o.icon ? icon(o.icon) : null, el('span', { class: 'btn-label' }, label));
  }

  function badge(tone, text) { return el('span', { class: 'badge tone-' + (tone || 'neutral') }, el('span', { class: 'badge-dot', 'aria-hidden': 'true' }), text); }

  // The six-step path. at = index of the current step, 6 = all done.
  // last: the name of the sixth step for this machine, when it is not the
  // usual one (a machine that goes into an SCP tenant runs "in SCP").
  function steps(st, tone, size, last) {
    var n = st.at;
    var ol = el('ol', { class: 'path path-' + (size || 'lg'), 'aria-label': t('path.label') });
    HC.core.STEPS.forEach(function (k, i) {
      var state = i < n || st.done ? 'done' : i === n ? (tone === 'bad' ? 'err' : 'now') : 'todo';
      ol.appendChild(el('li', { class: 'path-step is-' + state, 'aria-current': state === 'now' || state === 'err' ? 'step' : null },
        el('span', { class: 'path-dot', 'aria-hidden': 'true' }, state === 'done' ? icon('check') : state === 'err' ? icon('alert') : String(i + 1)),
        el('span', { class: 'path-label' }, i === 5 && last ? last : t(k)),
        el('span', { class: 'sr-only' }, t('path.state.' + state))));
    });
    return ol;
  }
  function stepLine(st) {
    if (st.done) return t('path.finished');
    return t('path.stepOf', { n: Math.min(st.at + 1, 6), step: t(HC.core.STEPS[Math.min(st.at, 5)]) });
  }

  function progress(pct, label, tone) {
    var bar = el('span', { class: 'progress-fill' });
    bar.style.setProperty('width', Math.max(0, Math.min(100, pct)).toFixed(1) + '%');
    return el('span', { class: 'progress' + (tone ? ' tone-' + tone : ''), role: 'progressbar', 'aria-label': label, 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(Math.round(pct)) }, bar);
  }

  // ring: a round progress gauge (decoration; the bar next to it carries
  // the value for assistive technology).
  function ring(pct, tone) {
    var r = 22, c = 2 * Math.PI * r, v = Math.max(0, Math.min(100, pct || 0));
    var svg = doc.createElementNS(SVGNS, 'svg');
    svg.setAttribute('viewBox', '0 0 56 56'); svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('class', 'ring' + (tone ? ' tone-' + tone : ''));
    var mk = function (cls, extra) {
      var e = doc.createElementNS(SVGNS, 'circle');
      e.setAttribute('cx', '28'); e.setAttribute('cy', '28'); e.setAttribute('r', String(r)); e.setAttribute('class', cls);
      Object.keys(extra || {}).forEach(function (k) { e.setAttribute(k, extra[k]); });
      svg.appendChild(e);
    };
    mk('ring-track');
    mk('ring-fill', { 'stroke-dasharray': c.toFixed(1), 'stroke-dashoffset': (c * (1 - v / 100)).toFixed(1), transform: 'rotate(-90 28 28)' });
    return svg;
  }

  // --------------------------------------------------------------- fields
  var uid = 0;
  function nextId(p) { uid++; return (p || 'f') + uid; }
  function field(label, control, o) {
    o = o || {};
    var id = control.id || (control.id = nextId('fld'));
    var hint = o.hint ? (typeof o.hint === 'string' && o.hint.length > 160 ? hintText(id + '-h', o.hint, { cls: 'field-hint', lines: 2 }) : el('span', { class: 'field-hint', id: id + '-h' }, o.hint)) : null;
    var err = o.error ? el('span', { class: 'field-error', id: id + '-e', role: 'alert' }, icon('alert'), o.error) : null;
    var desc = [hint ? id + '-h' : '', err ? id + '-e' : ''].filter(Boolean).join(' ');
    if (desc) control.setAttribute('aria-describedby', desc);
    if (err) control.setAttribute('aria-invalid', 'true');
    if (o.required) control.setAttribute('aria-required', 'true');
    return el('div', { class: 'field' + (o.cls ? ' ' + o.cls : '') },
      el('label', { class: 'field-label', for: id }, label, o.required ? el('span', { class: 'field-req' }, t('form.required')) : null, o.optional ? el('span', { class: 'field-opt' }, t('form.optional')) : null),
      control, hint, err);
  }
  // input bound to obj[key]; never re-reads a password from anywhere else.
  function input(obj, key, o) {
    o = o || {};
    var i = el('input', {
      class: 'input', type: o.type || 'text', value: obj[key] != null ? String(obj[key]) : '', placeholder: o.placeholder,
      autocomplete: o.autocomplete || (o.type === 'password' ? 'new-password' : 'off'), spellcheck: 'false', key: o.key,
      inputmode: o.inputmode, min: o.min, name: o.name, autocapitalize: 'off'
    });
    i.addEventListener('input', function () { obj[key] = i.value; if (o.onInput) o.onInput(i.value); });
    if (o.onEnter) i.addEventListener('keydown', function (e) { if (e.key === 'Enter') { e.preventDefault(); o.onEnter(); } });
    return i;
  }
  function select(obj, key, options, o) {
    o = o || {};
    // An entry { group: label, options: [...] } becomes an <optgroup>.
    var opt = function (op) { return el('option', { value: String(op[0]), selected: String(obj[key]) === String(op[0]) }, op[1]); };
    var s = el('select', { class: 'select', key: o.key, id: o.id },
      options.map(function (op) { return op && op.group ? el('optgroup', { label: op.group }, op.options.map(opt)) : opt(op); }));
    s.addEventListener('change', function () { obj[key] = s.value; if (o.onChange) o.onChange(s.value); });
    return s;
  }
  // hintText: a hint under a choice. A long one shows its first line and a
  // More button; the whole text stays in the page for screen readers.
  var openHints = {};
  // o: {lines: lines shown folded (1), cls: the text's class, text: the
  // plain text when hint is nodes, tag}.
  function hintText(id, hint, o) {
    o = o || {};
    var lines = o.lines || 1, txt = o.text || (typeof hint === 'string' ? hint : '');
    var h = el(o.tag || 'span', { class: (o.cls || 'check-hint') + (lines > 1 ? ' clamp-' + lines : ''), id: id }, hint);
    var long = txt.length > (o.min || 90 * lines);
    if (!long) return h;
    var was = !!openHints[txt];
    if (!was) h.classList.add('is-clamped');
    var more = el('button', { type: 'button', class: 'hint-more', 'aria-expanded': was ? 'true' : 'false', 'aria-controls': id }, t(was ? 'common.less' : 'common.more'));
    more.addEventListener('click', function () {
      var open = h.classList.contains('is-clamped');
      h.classList.toggle('is-clamped', !open);
      openHints[txt] = open;
      more.setAttribute('aria-expanded', open ? 'true' : 'false');
      more.textContent = t(open ? 'common.less' : 'common.more');
    });
    // In a browser: no More when the text fits after all.
    if (!was && root.requestAnimationFrame) root.requestAnimationFrame(function () {
      if (h.isConnected && h.scrollHeight <= h.clientHeight + 2) { more.hidden = true; h.classList.remove('is-clamped'); }
    });
    return [h, more];
  }
  function checkbox(obj, key, label, hint, o) {
    o = o || {};
    var id = nextId('chk');
    var c = el('input', { type: 'checkbox', class: 'check-input', id: id, checked: !!obj[key], disabled: !!o.disabled, key: o.key || null });
    c.addEventListener('change', function () { obj[key] = c.checked; if (o.onChange) o.onChange(c.checked); });
    if (hint) c.setAttribute('aria-describedby', id + '-h');
    return el('div', { class: 'check' }, c,
      el('div', { class: 'check-text' }, el('label', { for: id, class: 'check-label' }, el('span', { class: 'check-title' }, label)), hint ? hintText(id + '-h', hint) : null));
  }
  function radios(obj, key, options, o) {
    o = o || {};
    var name = nextId('rad');
    return el('div', { class: 'radios', role: 'radiogroup', 'aria-label': o.label },
      options.map(function (op) {
        var id = nextId('r');
        var r = el('input', { type: 'radio', class: 'check-input', name: name, id: id, value: op[0], checked: String(obj[key]) === String(op[0]) });
        r.addEventListener('change', function () { if (r.checked) { obj[key] = op[0]; if (o.onChange) o.onChange(op[0]); } });
        if (op[2]) r.setAttribute('aria-describedby', id + '-h');
        return el('div', { class: 'check' }, r, el('div', { class: 'check-text' }, el('label', { for: id, class: 'check-label' }, el('span', { class: 'check-title' }, op[1])), op[2] ? hintText(id + '-h', op[2]) : null));
      }));
  }
  // choiceCards: a radio group drawn as cards: icon, a short title and one
  // short line each. options: [{value, title, line, icon, tone}]. The radio
  // inputs are real (keyboard, forms, tests); the card is their label. o.key:
  // the focus stays on the card when the page is drawn anew (findKey).
  function choiceCards(obj, key, options, o) {
    o = o || {};
    var name = nextId('rad');
    var box = el('div', { class: 'choices choices-' + options.length, role: 'radiogroup', 'aria-label': o.label });
    var mark = function () {
      Array.prototype.forEach.call(box.querySelectorAll('.choice'), function (c) {
        c.classList.toggle('is-on', c.getAttribute('data-choice') === String(obj[key]));
      });
    };
    options.forEach(function (op) {
      var id = nextId('r');
      var r = el('input', { type: 'radio', class: 'choice-input', name: name, id: id, value: op.value, checked: String(obj[key]) === String(op.value), key: o.key ? o.key + '-' + op.value : null });
      r.addEventListener('change', function () { if (r.checked) { obj[key] = op.value; mark(); if (o.onChange) o.onChange(op.value); } });
      box.appendChild(el('label', { for: id, class: 'choice' + (op.tone ? ' tone-' + op.tone : ''), title: op.hint || null, 'data-choice': op.value }, r,
        el('span', { class: 'choice-icon', 'aria-hidden': 'true' }, icon(op.icon || 'check')),
        el('span', { class: 'choice-text' }, el('span', { class: 'choice-title' }, op.title), op.line ? el('span', { class: 'choice-line' }, op.line) : null),
        el('span', { class: 'choice-tick', 'aria-hidden': 'true' }, icon('check'))));
    });
    mark();
    return box;
  }

  // --------------------------------------------------------------- blocks
  function callout(tone, title, body, o) {
    o = o || {};
    var acts = (o.actions || []).filter(Boolean);
    return el('div', { class: 'callout tone-' + tone + (o.cls ? ' ' + o.cls : ''), role: o.role },
      icon(o.icon || (tone === 'bad' ? 'alert' : tone === 'warn' ? 'alert' : tone === 'ok' ? 'check' : 'info'), 'callout-icon'),
      el('div', { class: 'callout-body' }, title ? el('p', { class: 'callout-title' }, title) : null, body, acts.length ? el('div', { class: 'row' }, acts) : null));
  }
  // problem: an inline error with what to do about it.
  function problem(title, detail, todo, actions) {
    return callout('bad', title, [
      detail ? el('p', { class: 'server-text' }, detail) : null,
      todo ? el('p', { class: 'todo' }, el('strong', null, t('common.whatToDo')), ' ', todo) : null
    ], { role: 'alert', actions: actions });
  }
  // illustration: a small drawing for empty states: a machine, a dashed
  // path, a new VM, and the state's own icon in a badge. Drawn from
  // shapes, coloured by CSS, so both themes and forced colours work.
  function illustration(iconName) {
    var svg = doc.createElementNS(SVGNS, 'svg');
    svg.setAttribute('viewBox', '0 0 200 120'); svg.setAttribute('aria-hidden', 'true'); svg.setAttribute('focusable', 'false'); svg.setAttribute('class', 'ill');
    var sh = function (tag, attrs) { var e = doc.createElementNS(SVGNS, tag); Object.keys(attrs).forEach(function (k) { e.setAttribute(k, attrs[k]); }); svg.appendChild(e); return e; };
    sh('ellipse', { cx: '100', cy: '64', rx: '92', ry: '50', class: 'ill-bg' });
    sh('ellipse', { cx: '100', cy: '108', rx: '70', ry: '6', class: 'ill-shadow' });
    // the source: a server with two units
    sh('rect', { x: '22', y: '38', width: '50', height: '62', rx: '8', class: 'ill-box' });
    sh('rect', { x: '30', y: '48', width: '34', height: '12', rx: '3', class: 'ill-unit' });
    sh('rect', { x: '30', y: '66', width: '34', height: '12', rx: '3', class: 'ill-unit' });
    sh('circle', { cx: '58', cy: '54', r: '2.2', class: 'ill-led' });
    sh('circle', { cx: '58', cy: '72', r: '2.2', class: 'ill-led' });
    // the path
    sh('path', { d: 'M78 64 C 96 40, 108 40, 124 58', class: 'ill-path' });
    sh('path', { d: 'M118 52 L125 59 L116 62', class: 'ill-arrow' });
    // the new VM
    sh('rect', { x: '128', y: '34', width: '54', height: '66', rx: '10', class: 'ill-vm' });
    sh('rect', { x: '137', y: '45', width: '36', height: '6', rx: '3', class: 'ill-vm-line' });
    sh('rect', { x: '137', y: '57', width: '26', height: '6', rx: '3', class: 'ill-vm-line' });
    sh('rect', { x: '137', y: '69', width: '31', height: '6', rx: '3', class: 'ill-vm-line' });
    // sparkles
    sh('path', { d: 'M100 14v8M96 18h8', class: 'ill-spark' });
    sh('path', { d: 'M178 18v6M175 21h6', class: 'ill-spark' });
    // the badge with the state's icon
    sh('circle', { cx: '170', cy: '96', r: '16', class: 'ill-badge' });
    var g = doc.createElementNS(SVGNS, 'g');
    g.setAttribute('transform', 'translate(161 87) scale(.75)'); g.setAttribute('class', 'ill-badge-icon');
    var pth = doc.createElementNS(SVGNS, 'path'); pth.setAttribute('d', ICONS[iconName] || ICONS.info); g.appendChild(pth);
    svg.appendChild(g);
    return svg;
  }
  function empty(iconName, title, text, actions, level) {
    return el('div', { class: 'empty' }, el('div', { class: 'empty-art', 'aria-hidden': 'true' }, illustration(iconName)),
      el(level || 'h2', { class: 'empty-title' }, title), text ? el('p', { class: 'empty-text' }, text) : null,
      actions ? el('div', { class: 'row row-center' }, actions) : null);
  }
  // skeleton(lines, what): something is being read. Not grey blocks: a
  // thin moving bar and a line saying what is read and from where, with
  // the seconds once it takes longer than 2 s. The count survives the
  // page's redraws (same sentence, same start); "lines" only sets how much
  // room it keeps so the page does not jump much when the answer comes.
  var loadSince = {};
  function skeleton(lines, what) {
    var text = what || t('common.loading'), now = Date.now();
    Object.keys(loadSince).forEach(function (k) { if (now - loadSince[k].seen > 5000) delete loadSince[k]; });
    var L = loadSince[text] || (loadSince[text] = { at: now });
    L.seen = now;
    var secs = el('span', { class: 'loading-secs', 'aria-hidden': 'true', 'data-loading-secs': '1' });
    loadingSecs(secs, L.at, now);
    var out = el('div', { class: 'loading' + ((lines || 0) > 2 ? ' is-tall' : ''), role: 'status', 'aria-busy': 'true', 'data-loading': text, 'data-loading-since': String(L.at) },
      el('div', { class: 'loading-bar', 'aria-hidden': 'true' }, el('span', { class: 'loading-run' })),
      el('p', { class: 'loading-text' }, el('span', null, text + '…'), secs));
    loadTick();
    return out;
  }
  function loadingSecs(e, at, now) {
    var n = Math.floor((now - at) / 1000);
    e.textContent = n >= 2 ? t('load.secs', { n: n }) : '';
  }
  // One timer for every loader on the page, stopped when none is left.
  var loadTimer = null;
  function loadTick() {
    if (loadTimer || !doc) return;
    loadTimer = root.setInterval(function () {
      var all = doc.querySelectorAll('[data-loading-since]');
      if (!all.length) { root.clearInterval(loadTimer); loadTimer = null; return; }
      var now = Date.now();
      for (var i = 0; i < all.length; i++) {
        var s = all[i].querySelector('[data-loading-secs]');
        if (s) loadingSecs(s, +all[i].getAttribute('data-loading-since'), now);
      }
    }, 1000);
  }
  function copyBox(text, o) {
    o = o || {};
    var pre = el('pre', { class: 'code' + (o.cls ? ' ' + o.cls : ''), tabindex: '0' }, el('code', null, text));
    var b = button(t('common.copy'), { variant: 'quiet', size: 'sm', icon: 'copy', cls: 'copy-btn', onClick: function () {
      return copyText(text).then(function () {
        var l = b.querySelector('.btn-label');
        if (l) { l.textContent = t('common.copied'); setTimeout(function () { l.textContent = t('common.copy'); }, 1600); }
        HC.ui.announce(t('common.copied'));
      });
    } });
    return el('div', { class: 'codebox' }, o.label ? el('div', { class: 'codebox-label' }, o.label) : null, pre, b);
  }
  function copyText(text) {
    var nav = root.navigator;
    // A browser that refuses the clipboard (no permission, an embedded
    // page) answered with its own sentence ("Failed to execute 'writeText'
    // on 'Clipboard'..."): the older way is tried, then ours is said.
    if (nav && nav.clipboard && nav.clipboard.writeText) {
      var p; try { p = nav.clipboard.writeText(text); } catch (e) { p = Promise.reject(e); }
      return Promise.resolve(p).then(null, function () { return copyOld(text); });
    }
    return copyOld(text);
  }
  function copyOld(text) {
    return new Promise(function (res, rej) {
      // Plain http or an old browser: select the text so Ctrl+C works.
      var ta = el('textarea', { class: 'sr-only', readonly: true }, text);
      doc.body.appendChild(ta); ta.select();
      var ok = false;
      try { ok = doc.execCommand && doc.execCommand('copy'); } catch (e) { ok = false; }
      doc.body.removeChild(ta);
      ok ? res() : rej(new Error(t('common.copyFailed')));
    });
  }
  function dl(rows) {
    return el('dl', { class: 'dl' }, rows.filter(Boolean).map(function (r) {
      return el('div', { class: 'dl-row' }, el('dt', null, r[0]), el('dd', null, r[1] == null || r[1] === '' ? '—' : r[1]));
    }));
  }
  // refusals: machines that something was not done for, or that are not ready, with the reason in the manager's words.
  // A reason stands once, with the machines it holds for: many are refused for the same one.
  var REFUSALS_MAX = 200; // names in all
  function refusals(list, o) {
    var by = Object.create(null), order = [], left = REFUSALS_MAX;
    list.forEach(function (x) { var k = x.reason || ''; if (!by[k]) { by[k] = []; order.push(k); } if (x.id || x.name) by[k].push(x); });
    return el('ul', Object.assign({ class: 'fl-refused', 'data-refused': String(list.length) }, o), order.map(function (k) {
      var all = by[k], l = all.slice(0, Math.max(1, left)), why = el('span', { class: 'muted server-text' }, HC.core.managerText(k));
      var names = l.map(function (x, i) {
        return [i ? ', ' : '', x.id && x.name ? el('a', { href: '#/machine/' + encodeURIComponent(x.id) }, x.name) : el('span', { class: x.name ? null : 'mono' }, x.name || x.id)];
      });
      left -= l.length;
      if (all.length > l.length) names.push(' +' + (all.length - l.length));
      return el('li', null, all.length > 8 ? [HC.tn('common.machines', all.length, { n: all.length }), ': ', why, el('div', null, names)] : [names, all.length ? ': ' : '', why]);
    }));
  }
  function section(title, body, o) {
    o = o || {};
    var id = nextId('sec');
    return el('section', { class: 'section' + (o.cls ? ' ' + o.cls : ''), 'aria-labelledby': id },
      el('div', { class: 'section-head' }, el('h2', { class: 'section-title', id: id }, title, o.count != null ? el('span', { class: 'count' }, String(o.count)) : null), o.aside || null),
      body);
  }

  // --------------------------------------------------------------- dialog
  // dialog({title, body, lines, confirm, cancel, danger, typed, form}) resolves
  // to true (confirmed) or false. With typed, the confirm button only works
  // once the name is typed exactly (case and surrounding spaces ignored).
  // confirm false: nothing can be confirmed now, the only button closes it.
  function dialog(o) {
    return new Promise(function (resolve) {
      var d = el('dialog', { class: 'dialog' + (o.danger ? ' is-danger' : '') + (o.cls ? ' ' + o.cls : ''), 'aria-labelledby': 'dlg-title', 'aria-describedby': o.intro ? 'dlg-intro' : null });
      var typedInput = null, ok = null, first = null;
      // Focus goes back where it was when the dialog closes (keyboard users
      // carry on from the button that opened it).
      var opener = doc.activeElement;
      var finish = function (v) {
        if (d.open) d.close();
        if (d.parentNode) d.parentNode.removeChild(d);
        if (opener && opener.focus && opener.isConnected !== false && doc.body.contains && doc.body.contains(opener)) { try { opener.focus(); } catch (e) { /* gone */ } }
        HC.ui.dialogOpen = Math.max(0, HC.ui.dialogOpen - 1);
        resolve(v);
        if (HC.ui.onDialogClosed) HC.ui.onDialogClosed();
      };
      var lines = o.lines ? el('ul', { class: 'dialog-list' }, o.lines.map(function (l) { return el('li', null, l); })) : null;
      if (o.typed) {
        var holder = { v: '' };
        // No placeholder: the name in grey read as already typed, next to a button that stayed off. The label says what to type.
        typedInput = input(holder, 'v', { onInput: function (v) { ok.disabled = v.trim().toLowerCase() !== o.typed.trim().toLowerCase(); },
          onEnter: function () { if (!ok.disabled) ok.click(); } });
      }
      // What is missing is said inside the dialog: a toast is behind its
      // backdrop, where nothing can be read or pressed. The line is there
      // from the start, so that a screen reader says what is put into it.
      var note = el('p', { class: 'field-error dialog-err', role: 'alert' });
      var say = function (text) {
        while (note.firstChild) note.removeChild(note.firstChild);
        if (!text) return;
        add(note, [icon('alert'), el('span', null, text)]);
        var at = (o.at && o.at()) || first;
        if (at && at.focus) at.focus();
        if (note.scrollIntoView) note.scrollIntoView({ block: 'nearest' });
      };
      if (o.confirm !== false) ok = button(o.confirm || t('common.ok'), { variant: o.danger ? 'danger' : 'primary', disabled: !!o.typed, onClick: function () {
        if (o.typed && typedInput.value.trim().toLowerCase() !== o.typed.trim().toLowerCase()) return;
        // validate: a text is shown as an error, with the focus in the field
        // it is about (at) or the first one; true means the body shows it itself.
        var err = o.validate && o.validate();
        say(typeof err === 'string' ? err : '');
        if (!err) finish(true);
      } });
      var head = el('h2', { class: 'dialog-title', id: 'dlg-title', tabindex: '-1' }, o.title);
      d.addEventListener('input', function () { say(''); });
      // Not "Cancel" beside a button that begins with that word ("ยกเลิก" and "ยกเลิก Cutover นี้").
      var twice = String(o.confirm || '').indexOf(t('common.cancel')) === 0;
      var cancel = button(o.cancel || t(ok && !twice ? 'common.cancel' : 'common.close'), { variant: 'secondary', onClick: function () { finish(false); } });
      // handle: the caller may close the dialog from inside its body (a
      // link in it that leads to another page).
      if (o.handle) o.handle.close = function () { finish(false); };
      d.appendChild(el('div', { class: 'dialog-inner' },
        el('div', { class: 'dialog-head' }, o.icon ? el('span', { class: 'dialog-icon', 'aria-hidden': 'true' }, icon(o.icon)) : null,
          head),
        o.intro ? el('p', { class: 'dialog-intro', id: 'dlg-intro' }, o.intro) : null,
        lines, o.body || null,
        o.typed ? field(o.typedLabel || t('confirm.typeName', { name: o.typed }), typedInput) : null,
        note, el('div', { class: 'dialog-actions' }, cancel, ok)));
      d.addEventListener('cancel', function (e) { e.preventDefault(); finish(false); });
      doc.body.appendChild(d);
      HC.ui.dialogOpen++;
      if (d.showModal) d.showModal(); else d.setAttribute('open', '');
      first = typedInput || (o.body && o.body.querySelector && o.body.querySelector('select,input')) || cancel;
      // A dialog that is longer than the window is read from its head: the focus in the field at its end would scroll there
      // before the person has read what they confirm.
      var below = first.getBoundingClientRect && first.getBoundingClientRect().bottom > d.getBoundingClientRect().bottom;
      if (first.focus) (below ? head : first).focus();
    });
  }

  // ---------------------------------------------------------------- toast
  function toast(msg, tone, detail, extra) {
    var host = doc.getElementById('toasts');
    if (!host) return;
    var close = button(null, { variant: 'quiet', size: 'icon', icon: 'x', ariaLabel: t('common.dismiss'), onClick: function () { remove(); } });
    var n = el('div', { class: 'toast tone-' + (tone || 'info'), role: tone === 'bad' ? 'alert' : 'status' },
      icon(tone === 'bad' ? 'alert' : tone === 'ok' ? 'check' : 'info', 'toast-icon'),
      el('div', { class: 'toast-body' }, el('p', { class: 'toast-msg' }, msg), detail ? el('p', { class: 'toast-detail' }, detail) : null, extra || null), close);
    var remove = function () { if (n.parentNode) n.parentNode.removeChild(n); };
    host.appendChild(n);
    while (host.children.length > 4) host.removeChild(host.firstChild);
    // An error stays until it is dismissed (or pushed out by newer ones):
    // the person may not be looking when it appears.
    if (tone !== 'bad') { setTimeout(function () { n.classList.add('is-leaving'); }, 4780); setTimeout(remove, 5000); }
  }
  function announce(msg) {
    var a = doc.getElementById('announcer');
    if (a) { a.textContent = ''; setTimeout(function () { a.textContent = msg; }, 30); }
  }

  HC.ui = {
    el: el, frag: frag, tf: tf, icon: icon, button: button, more: more, menuSide: menuSide, linkButton: linkButton, runBusy: runBusy, badge: badge,
    steps: steps, stepLine: stepLine, progress: progress, ring: ring, field: field, input: input, select: select, checkbox: checkbox,
    copyText: copyText, radios: radios, choiceCards: choiceCards, illustration: illustration, hintText: hintText, callout: callout, problem: problem, empty: empty, skeleton: skeleton, copyBox: copyBox, copyText: copyText,
    dl: dl, refusals: refusals, section: section, dialog: dialog, toast: toast, announce: announce, dialogOpen: 0, onDialogClosed: null
  };
})(typeof window !== 'undefined' ? window : globalThis);
