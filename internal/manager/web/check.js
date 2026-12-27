/* hcimig console: the connection check. When a platform is signed in to
   (or a destination is saved) the manager tries every call hcimig will
   need there and keeps the report; this draws it. Everything green: one
   quiet line that can be opened. Something wrong: the failing items open,
   worst first, each with what it blocks and what to do. Titles of known
   checks are translated; details, "blocks" and "what to do" are the
   manager's own sentences (class server-text: ui.js says the known ones
   in the reader's language). */
(function (root) {
  'use strict';
  var HC = root.HC = root.HC || {};
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };

  var TONE = { ok: 'ok', warn: 'warn', fail: 'bad', skip: 'neutral', running: 'info' };
  var ICON = { ok: 'check', warn: 'alert', fail: 'x', skip: 'next', running: 'clock' };

  // state: checking | none | ok | untested | limited | blocked
  function stateOf(r, checking) {
    if (checking && (!r || !running(r))) return 'checking';
    if (!r) return 'none';
    if (r.verdict === 'blocked') return 'blocked';
    if (r.verdict === 'limited') return 'limited';
    if (r.version && !r.tested) return 'untested';
    return 'ok';
  }
  var BADGE_TONE = { checking: 'neutral', none: 'neutral', ok: 'ok', untested: 'info', limited: 'warn', blocked: 'bad' };
  function running(r) { return (r.checks || []).some(function (c) { return c.status === 'running'; }); }
  function counts(r) {
    var n = { ok: 0, ran: 0, fail: 0, warn: 0, all: (r.checks || []).length };
    (r.checks || []).forEach(function (c) {
      if (c.status !== 'skip') n.ran++;
      if (c.status === 'ok') n.ok++;
      if (c.status === 'fail') n.fail++;
      if (c.status === 'warn') n.warn++;
    });
    return n;
  }
  // What was checked, in words: "This vCenter is ready."
  // about: what the server said it is when it was signed in to, for a check
  // that got no answer and so does not know.
  function what(r, kind, about) {
    var k = (r && r.kind) || kind;
    if (k === 'vsphere') return /vCenter/.test((r && (r.product || r.about)) || about || '') ? t('check.what.vcenter') : t('check.what.esxi');
    return t({ nutanix: 'check.what.nutanix', hyperv: 'check.what.hyperv', hci: 'check.what.hci', 'hci-destination': 'check.what.dest', 'scp-destination': 'check.what.dest' }[k] || 'check.what.other');
  }
  function title(c) {
    var d = HC.i18n && HC.i18n.dicts[HC.lang()];
    return (d && d['chk.' + c.id]) || c.title || c.id;
  }

  // The small status on a connection or destination row. It is a button
  // that opens the checklist (onOpen).
  function badge(r, checking, onOpen) {
    var U = HC.ui, s = stateOf(r, checking);
    var b = U.badge(BADGE_TONE[s], t('check.state.' + s));
    if (!onOpen || s === 'none' || s === 'checking') { b.setAttribute('data-check-state', s); return b; }
    return U.el('button', { type: 'button', class: 'check-badge', 'data-check-state': s, 'aria-label': t('check.badgeLabel', { state: t('check.state.' + s) }),
      on: { click: onOpen } }, b);
  }

  // ring: how many of the checks that ran passed, drawn round an icon.
  // Decoration only: the same numbers are in the sentence beside it.
  function ring(ok, n, tone, iconName, iconCls) {
    var U = HC.ui, doc = root.document, NS = 'http://www.w3.org/2000/svg';
    var s = doc.createElementNS(NS, 'svg');
    s.setAttribute('viewBox', '0 0 36 36'); s.setAttribute('class', 'chk-ring tone-' + tone); s.setAttribute('aria-hidden', 'true'); s.setAttribute('focusable', 'false');
    var c = function (cls, dash) {
      var e = doc.createElementNS(NS, 'circle');
      e.setAttribute('cx', '18'); e.setAttribute('cy', '18'); e.setAttribute('r', '15'); e.setAttribute('class', cls);
      if (dash != null) { e.setAttribute('pathLength', '100'); e.setAttribute('stroke-dasharray', dash + ' 100'); }
      s.appendChild(e);
    };
    c('chk-ring-bg');
    if (n > 0 && ok > 0) c('chk-ring-fg', Math.max(4, Math.round(100 * ok / n)));
    return U.el('span', { class: 'chk-ring-wrap', 'aria-hidden': 'true' }, s, U.icon(iconName, iconCls));
  }

  function item(c, open) {
    var U = HC.ui, el = U.el;
    var head = el('div', { class: 'chk-head' },
      el('span', { class: 'tl-icon tone-' + TONE[c.status], 'aria-hidden': 'true' }, U.icon(ICON[c.status] || 'info')),
      el('span', { class: 'chk-title' }, title(c)),
      el('span', { class: 'tl-result tone-' + TONE[c.status] }, t('check.status.' + c.status)));
    var li = el('li', { class: 'chk-item is-' + c.status, 'data-check': c.id }, head);
    if (c.status === 'running') {
      li.appendChild(el('div', { class: 'chk-body' }, el('p', { class: 'small server-text' }, c.detail || ''),
        c.progress ? U.progress(c.progress, title(c)) : null));
      return li;
    }
    if (!open) {
      if (c.detail) li.appendChild(el('div', { class: 'chk-body' }, el('p', { class: 'small muted server-text' }, c.detail)));
      return li;
    }
    li.appendChild(el('div', { class: 'chk-body' },
      c.detail ? el('p', { class: 'server-text' }, c.detail) : null,
      c.blocks ? el('p', { class: 'small' }, el('strong', null, t('check.blocks')), ' ', el('span', { class: 'server-text' }, c.blocks)) : null,
      c.fix ? el('p', { class: 'todo' }, el('strong', null, t('common.whatToDo')), ' ', el('span', { class: 'server-text' }, c.fix)) : null));
    return li;
  }

  // panel(report, o): o = {key, kind, checking, open, onToggle, onRecheck,
  // onDeep, now, past, again}. open: the full list is shown. past: the platform cannot be reached now, so what it was then
  // is said as that, and there is nothing to check again; again: but its certificate, which the check reads.
  function panel(r, o) {
    var U = HC.ui, el = U.el;
    o = o || {};
    var s = stateOf(r, o.checking);
    var box = el('div', { class: 'chk', 'data-check-panel': o.key || '', 'data-check-state': s, role: 'region', 'aria-label': t('check.region', { what: what(r, o.kind, o.about) }) });
    if (s === 'checking' || s === 'none') {
      box.appendChild(el('div', { class: 'collector-line' + (s === 'checking' ? ' is-busy' : ''), role: 'status' },
        s === 'checking' ? el('span', { class: 'spinner', 'aria-hidden': 'true' }) : U.icon('info'),
        el('span', { class: 'grow' }, t(s === 'checking' ? 'check.running' : 'check.never')),
        s === 'none' && o.onRecheck ? U.button(t('check.again'), { variant: 'outline', size: 'sm', key: 'chk-again-' + o.key, onClick: o.onRecheck }) : null));
      return box;
    }
    var n = counts(r), bad = (r.checks || []).filter(function (c) { return c.status === 'fail' || c.status === 'warn'; });
    var busy = (r.checks || []).filter(function (c) { return c.status === 'running'; });
    // A version that nobody tested, and nothing else: one line, as when all is well. What was tested, and what to do
    // when a step fails later, is in the list behind it.
    var fine = !bad.length || s === 'untested' && bad.length === 1 && bad[0].id === 'version';
    var open = o.open != null ? o.open : !fine;
    var when = r.when ? HC.core.when(r.when, o.now || Date.now()) : '';
    var toggle = el('button', { type: 'button', class: 'disclosure chk-toggle', 'aria-expanded': open ? 'true' : 'false', key: 'chk-toggle-' + o.key,
      on: { click: function () { if (o.onToggle) o.onToggle(!open); } } }, U.icon('next', 'disclosure-icon'),
      open ? t('check.hide') : tn('check.showAll', n.all, { n: n.all }));
    var actions = el('div', { class: 'row chk-actions' },
      o.onRecheck ? U.button(t('check.again'), { variant: 'outline', size: 'sm', icon: 'refresh', key: 'chk-again-' + o.key, onClick: o.onRecheck, disabled: !!o.checking }) : null,
      o.onDeep ? U.button(t('check.deep'), { variant: 'quiet', size: 'sm', key: 'chk-deep-' + o.key, onClick: o.onDeep, disabled: !!o.checking }) : null,
      when && !o.past ? el('span', { class: 'muted small' }, t('check.when', { time: when }) + (r.deep ? ' · ' + t('check.wasDeep') : '')) : null);
    if (fine) {
      // All good: one quiet line.
      var line = el('div', { class: 'collector-line chk-line' + (busy.length ? ' is-busy' : bad.length ? ' is-new' : ''), role: 'status' },
        busy.length ? el('span', { class: 'spinner', 'aria-hidden': 'true' }) : bad.length ? U.icon('info') : ring(n.ok, n.ran, 'ok', 'check', 'chk-ok-icon'),
        el('span', { class: 'grow' }, t(o.past ? 'check.past' : s === 'untested' ? 'check.readyUntested' : 'check.ready', { ok: n.ok, n: n.ran, what: what(r, o.kind, o.about), time: when })),
        toggle);
      box.appendChild(line);
      busy.forEach(function (c) { box.appendChild(el('ul', { class: 'chk-list' }, item(c, true))); });
      if (open) box.appendChild(el('ul', { class: 'chk-list', 'aria-label': t('check.listLabel') }, (r.checks || []).filter(function (c) { return c.status !== 'running'; }).map(function (c) { return item(c, bad.indexOf(c) >= 0); })));
      if (o.past ? o.again : open || o.onDeep || o.actionsAlways) box.appendChild(actions);
      if (r.leftover) box.appendChild(U.callout('warn', t('check.leftover.title'), el('p', { class: 'server-text' }, t('check.leftover.text', { what: HC.core.managerText(r.leftover) }))));
      return box;
    }
    // Something failed or warned: those items open, worst first.
    var tone = s === 'blocked' ? 'bad' : n.fail ? 'warn' : 'info';
    var head = el('div', { class: 'chk-summary tone-' + tone },
      ring(n.ok, n.ran, tone, s === 'blocked' || n.fail ? 'alert' : 'info', 'callout-icon'),
      el('div', { class: 'grow' },
        el('p', { class: 'callout-title' }, t('check.head.' + s, { what: what(r, o.kind, o.about) })),
        el('p', { class: 'small' }, [t('check.counts', { ok: n.ok, n: n.ran }), n.fail ? tn('check.nFail', n.fail) : '', n.warn ? tn('check.nWarn', n.warn) : '', n.all > n.ran ? tn('check.nSkip', n.all - n.ran) : ''].filter(Boolean).join(' · '))));
    box.appendChild(head);
    box.appendChild(el('ul', { class: 'chk-list chk-problems', 'aria-label': t('check.problemsLabel') }, bad.concat(busy).map(function (c) { return item(c, true); })));
    if (r.leftover) box.appendChild(U.callout('warn', t('check.leftover.title'), el('p', { class: 'server-text' }, t('check.leftover.text', { what: HC.core.managerText(r.leftover) }))));
    var rest = (r.checks || []).filter(function (c) { return bad.indexOf(c) < 0 && busy.indexOf(c) < 0; });
    if (rest.length) {
      var t2 = el('button', { type: 'button', class: 'disclosure chk-toggle', 'aria-expanded': o.open ? 'true' : 'false', key: 'chk-rest-' + o.key,
        on: { click: function () { if (o.onToggle) o.onToggle(!o.open); } } }, U.icon('next', 'disclosure-icon'), // "7 of 8 passed" beside "the other 8" did not add up: the ones not needed are named.
          n.all > n.ran && rest.length > n.ok ? t('check.showRest', { ok: n.ok, skip: rest.length - n.ok }) : tn('check.showPassed', rest.length, { n: rest.length }));
      box.appendChild(t2);
      if (o.open) box.appendChild(el('ul', { class: 'chk-list' }, rest.map(function (c) { return item(c, false); })));
    }
    if (!o.past || o.again) box.appendChild(actions);
    return box;
  }

  HC.check = { stateOf: stateOf, badge: badge, panel: panel, counts: counts };
})(typeof window !== 'undefined' ? window : globalThis);
