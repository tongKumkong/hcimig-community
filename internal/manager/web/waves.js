/* hcimig console: waves (docs F). A wave is a group of machines with a
   window for their cutover, its own limits and a target default. The list,
   one wave's page (its machines through the same table as All machines),
   the form, and the wave choice used by the set-ups and the bulk bar. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  function put(n, c) { clear(n); if (c) [].concat(c).forEach(function (x) { if (x) n.appendChild(x); }); return n; }
  var NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
  var TONE = { planned: 'neutral', copying: 'info', ready: 'ok', 'cutting-over': 'warn', stopped: 'bad', done: 'ok' };

  HC.waves = { make: function (K) {
    var A = K.A;

    // ------------------------------------------------------------ data
    function load() {
      var X = A.waves || (A.waves = { list: null, at: 0, loading: null, err: null });
      if (X.loading) return X.loading;
      X.of = A.changes;
      X.loading = K.api('/api/waves').then(function (r) { X.at = Date.now(); X.loading = null; take(X, 'list', r.waves || []); return X.list; },
        function (e) { X.err = e; X.loading = null; K.requestRender(); return null; });
      return X.loading;
    }
    // take: an answer that says what the last one said draws nothing.
    function take(X, k, v) {
      var text = JSON.stringify(v), same = text === X.text && !X.err;
      X.text = text; X[k] = v; X.err = null;
      if (!same) K.requestRender();
    }
    // changed: the manager says something changed: what this page shows is
    // read again, at most every second and a half, the last change always.
    var later = null;
    function changed(r) {
      var X = r.name === 'wave' ? A.wave : A.waves, wait = !X ? 0 : X.loading ? 400 : 1500 - (Date.now() - X.at);
      if (wait > 0) { if (!later) later = root.setTimeout(function () { later = null; if (A.route && /^wave/.test(A.route.name)) changed(A.route); }, wait); return; }
      if (X) X.at = 0;
      if (r.name === 'wave') loadOne(r.id); else load();
    }
    // opened: read again when something has changed since it was read.
    function opened(r) { var X = r.name === 'wave' ? A.wave : A.waves; if (X && X.of !== A.changes) changed(r); }
    // list: the waves this account sees, fetched again after 15 s.
    function list() {
      var X = A.waves;
      if (!X || (!X.loading && Date.now() - X.at > 15000)) load();
      return (A.waves && A.waves.list) || null;
    }
    function find(name) { return (list() || []).filter(function (w) { return w.name === name; })[0] || null; }
    function localInput(iso) {
      if (!iso) return '';
      var d = new Date(iso), p = function (n) { return (n < 10 ? '0' : '') + n; };
      return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' + p(d.getHours()) + ':' + p(d.getMinutes());
    }
    function fmt(ms, withDay) {
      return new Date(ms).toLocaleString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', withDay ? { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hour12: false } : { hour: '2-digit', minute: '2-digit', hour12: false });
    }
    // windowText: "Sat 12 Dec 22:00 – 04:00", and where now stands.
    function windowText(w) {
      if (!w.window_start) return t('wv.noWindow');
      var a = Date.parse(w.window_start), b = Date.parse(w.window_end || w.window_start);
      var sameDay = new Date(a).toDateString() === new Date(b).toDateString() || b - a < 12 * 3600000;
      return fmt(a, true) + ' – ' + fmt(b, !sameDay);
    }
    function whenText(w) {
      if (!w.window_start) return '';
      var now = Date.now(), a = Date.parse(w.window_start), b = Date.parse(w.window_end || w.window_start);
      if (now < a) return t('wv.opensIn', { when: C.duration((a - now) / 1000) });
      if (now <= b) return t('wv.openNow', { left: C.duration((b - now) / 1000) });
      return t('wv.ended', { ago: C.ago(w.window_end, now) });
    }
    function subOf(n, open) { return tn('wv.count', n, { n: n }) + (open ? ' · ' + tn('wv.openN', open, { n: open }) : ''); }
    function isOpen(w) { var now = Date.now(); return w.window_start && Date.parse(w.window_start) <= now && now <= Date.parse(w.window_end); }
    function badge(w) { return U.badge(TONE[w.state] || 'neutral', t('wv.state.' + w.state)); }
    // The machines of a wave by where they are, as one bar and words.
    var PARTS = [['done', 'ok'], ['ready', 'ok-soft'], ['cutting_over', 'warn'], ['copying', 'info'], ['new', 'neutral'], ['problems', 'bad']];
    function bar(c) {
      var n = c.machines || 0;
      var b = el('div', { class: 'wv-bar', role: 'img', 'aria-label': PARTS.filter(function (p) { return c[p[0]]; }).map(function (p) { return t('wv.c.' + p[0]) + ' ' + c[p[0]]; }).join(', ') || t('wv.empty') });
      if (n) PARTS.forEach(function (p) { if (c[p[0]]) { var s = el('span', { class: 'wv-seg tone-' + p[1] }); s.style.setProperty('flex-grow', String(c[p[0]])); b.appendChild(s); } });
      return b;
    }
    function countsLine(c) {
      return el('p', { class: 'small muted wv-counts' }, PARTS.filter(function (p) { return c[p[0]]; }).map(function (p, i) {
        return el('span', { class: p[0] === 'problems' ? 'bad-text' : '', 'data-wv-count': p[0] }, (i ? ' · ' : ''), t('wv.c.' + p[0]) + ' ' + c[p[0]]);
      }), c.paused ? el('span', { class: 'warn-text' }, ' · ', t('wv.c.paused') + ' ' + c.paused) : null);
    }
    // planLine: when the wave's cutovers are planned for, and how many of
    // them; before a window that opens within a day, that nothing is.
    function planLine(c, w) {
      var m = c.to_plan == null ? toPlan(c) : c.to_plan, end = Date.parse(w.window_end || w.window_start);
      if (m > 0 && c.planned) return t('wv.planned', { n: c.planned, m: m, at: fmt(c.planned_at, true) });
      return m > 0 && w.window_start && Date.parse(w.window_start) - Date.now() < 86400000 && end > Date.now() ? t('wv.noPlan') : '';
    }
    function planNote(c, w) { var s = planLine(c, w); return s ? el('p', { class: 'small', 'data-wave-plan': String(c.planned || 0) }, icon('clock'), ' ', s) : null; }
    function targetText(tg) {
      if (!tg) return t('wv.targetRules');
      if (tg.pool) return [t('wv.targetPool', { pool: tg.pool_name || tg.pool }), tg.tenant ? t('wv.targetTenant', { tenant: tg.tenant_name || tg.tenant }) : t('tg.noTenant')].join(' · ');
      return tg.destination || t('wv.targetRules');
    }
    function limitsText(w) {
      return [w.max_copies ? tn('wv.maxCopies', w.max_copies, { n: w.max_copies }) : t('wv.maxCopiesNone'), w.times ? HC.times.say(w.times, 'wave') : '',
        w.interval_min ? C.intervalText(w.interval_min) : t('wv.intervalJob')].filter(Boolean).join(' · ');
    }

    // ----------------------------------------------- the choice of a wave
    // pickField: "no wave", a wave, or a new one (name and window) made
    // when the set-up is sent. f.wave, f.nw = { name, start, end }.
    // ask: nothing is chosen at first ("?"), and something has to be.
    function pickField(f, o) {
      o = o || {};
      if (f.wave == null) f.wave = '';
      f.nw = f.nw || { name: '', start: '', end: '' };
      var box = el('div', { class: 'wv-pick', 'data-wave-pick': o.key || '1' });
      var draw = function () {
        var ws = list();
        clear(box);
        if (!ws && !K.isAdmin()) { box.appendChild(U.skeleton(1, t('load.waves'))); return; }
        var open = (ws || []).filter(function (w) { return w.state !== 'done'; });
        var opts = (o.ask ? [['?', t('hci.choose')]] : []).concat([['', t('wv.none')]], open.map(function (w) { return [w.name, w.name + ' · ' + windowText(w) + ' · ' + tn('common.machines', w.counts.machines, { n: w.counts.machines })]; }));
        if (K.isAdmin()) opts.push(['+', t('wv.newOne')]);
        if (!open.length && !K.isAdmin() && !o.ask) return;
        box.appendChild(U.field(t('wv.field'), U.select(f, 'wave', opts, { key: (o.key || 'wv') + '-sel', onChange: function () { draw(); if (o.onChange) o.onChange(); } }),
          { optional: !o.ask, hint: f.wave && f.wave !== '+' && f.wave !== '?' ? whyText(find(f.wave)) : t('wv.fieldHint') }));
        if (f.wave === '+') {
          box.appendChild(el('div', { class: 'wv-new' },
            U.field(t('wv.name'), U.input(f.nw, 'name', { key: (o.key || 'wv') + '-nm', placeholder: 'w-finance', onInput: function () { if (o.onChange) o.onChange(); } }), { hint: t('wv.nameHint') }),
            el('div', { class: 'row wv-window' },
              U.field(t('wv.start'), U.input(f.nw, 'start', { type: 'datetime-local', key: (o.key || 'wv') + '-st', onInput: function () { if (o.onChange) o.onChange(); } })),
              U.field(t('wv.end'), U.input(f.nw, 'end', { type: 'datetime-local', key: (o.key || 'wv') + '-en', onInput: function () { if (o.onChange) o.onChange(); } })))));
        }
      };
      draw();
      if (!A.waves || !A.waves.list) load().then(function () { draw(); });
      return box;
    }
    function whyText(w) { return w ? [whenText(w), t('wv.targetIs', { t: targetText(w.target) })].filter(Boolean).join(' · ') : ''; }
    function checkNew(nw) {
      if (!NAME_RE.test(String(nw.name || '').trim())) return t('wv.needName');
      if (!nw.start || !nw.end) return t('wv.needWindow');
      if (Date.parse(nw.end) <= Date.parse(nw.start)) return t('wv.badWindow');
      return '';
    }
    function pickMissing(f) { return f.wave === '?' ? t('wv.needPick') : f.wave === '+' ? checkNew(f.nw || {}) : ''; }
    // pickResolve: the wave's name ('' for none) once it exists, null when
    // making it was refused (the manager's words in a toast).
    function pickResolve(f) {
      if (f.wave !== '+') return Promise.resolve(f.wave || '');
      var miss = checkNew(f.nw || {});
      if (miss) { U.toast(miss, 'bad'); return Promise.resolve(null); }
      var body = { name: f.nw.name.trim(), window_start: new Date(f.nw.start).toISOString(), window_end: new Date(f.nw.end).toISOString() };
      return K.api('/api/waves', { method: 'POST', body: body }).then(function () { f.wave = body.name; f.nw = { name: '', start: '', end: '' }; load(); return body.name; },
        function (e) { K.failToast(e, 'wv.makeErr'); return null; });
    }

    // ------------------------------------------------------- the list
    function listScreen() {
      var ws = list(), X = A.waves || {};
      var page = el('div', { class: 'page page-waves' });
      var admin = K.isAdmin();
      page.appendChild(el('div', { class: 'page-head' },
        el('div', null, el('h1', { class: 'page-title' }, t('wv.title')), el('p', { class: 'page-sub' }, ws ? (ws.length ? subOf(ws.length, ws.filter(isOpen).length) : '') : t('common.loading'))),
        // With no wave yet the empty page below says so and has the button: not said and offered twice.
        admin && !(ws && !ws.length) ? el('div', { class: 'page-actions' }, U.linkButton(t('wv.new'), '#/waves/new', { variant: 'primary', icon: 'plus', key: 'wv-new' })) : null));
      // Application groups live here too: one strip leads to them.
      var tabs = K.tabs ? K.tabs('waves') : null;
      if (tabs) page.appendChild(tabs);
      if (X.err && !ws) { page.appendChild(U.problem(t('wv.loadErr'), X.err.message, null, [button(t('act.retry'), { variant: 'secondary', icon: 'refresh', onClick: function () { A.waves = null; load(); } })])); return page; }
      if (!ws) { page.appendChild(el('div', { class: 'card' }, U.skeleton(3, t('load.waves')))); return page; }
      if (!ws.length) {
        page.appendChild(U.empty('wave', t(admin ? 'wv.emptyTitle' : 'wv.noneTitle'), t(admin ? 'wv.emptyText' : 'wv.emptyTextRo'), admin ? [U.linkButton(t('wv.new'), '#/waves/new', { variant: 'primary', icon: 'plus' })] : null));
        return page;
      }
      var f = A.forms.wvList || (A.forms.wvList = { q: '', show: 'open' });
      var q = String(f.q || '').trim().toLowerCase();
      var done = ws.filter(function (w) { return w.state === 'done'; }).length;
      var shown = ws.filter(function (w) { return (f.show === 'all' || w.state !== 'done') && (!q || (w.name + ' ' + (w.note || '')).toLowerCase().indexOf(q) >= 0); });
      var s = U.input(f, 'q', { type: 'search', placeholder: t('wv.searchPh'), key: 'wv-q', onInput: function () { draw(); } });
      s.setAttribute('aria-label', t('wv.searchPh'));
      // Up to six waves are cards; more are lines, as on Today.
      var lines = ws.length > 6, listBox = lines ? el('ul', { class: 'card wv-next' }) : el('div', { class: 'wv-list', role: 'list' });
      var draw = function () {
        q = String(f.q || '').trim().toLowerCase();
        shown = ws.filter(function (w) { return (f.show === 'all' || w.state !== 'done') && (!q || (w.name + ' ' + (w.note || '')).toLowerCase().indexOf(q) >= 0); });
        put(listBox, shown.length ? shown.map(lines ? line : row) : el(lines ? 'li' : 'p', { class: 'muted small' }, t('fl.noneMatch')));
      };
      page.appendChild(el('div', { class: 'toolbar wv-tools' }, ws.length > 6 ? el('div', { class: 'search' }, icon('search'), s) : null,
        done ? el('div', { class: 'seg', role: 'group', 'aria-label': t('wv.show') }, [['open', t('wv.showOpen')], ['all', tn('wv.showAll', ws.length, { n: ws.length })]].map(function (x) {
          return el('button', { type: 'button', class: 'seg-btn', 'aria-pressed': f.show === x[0] ? 'true' : 'false', key: 'wv-show-' + x[0], on: { click: function () { f.show = x[0]; K.render(); } } }, x[1]);
        })) : null));
      page.appendChild(listBox);
      draw();
      return page;
    }
    // line: a wave on one line; on Today without the bar (the summary has
    // the number of its machines only).
    function line(w) {
      var c = w.counts || w, plan = planLine(c, w);
      return el('li', { class: isOpen(w) ? 'is-open' : '', 'data-wave': w.counts ? w.name : null, 'data-wave-state': w.counts ? w.state : null }, el('a', { href: '#/waves/' + enc(w.name), title: w.note || null, 'data-next-wave': w.counts ? null : w.name },
        el('span', { class: 'wv-name' }, w.name), badge(w), el('span', { class: 'grow' }),
        el('span', { class: 'small' }, windowText(w)), el('span', { class: 'small muted' }, whenText(w)),
        plan ? el('span', { class: 'small', 'data-next-plan': w.counts ? null : String(c.planned || 0), 'data-wave-plan': w.counts ? String(c.planned || 0) : null }, plan) : null,
        w.counts ? bar(c) : null, el('span', { class: 'small muted' }, tn('common.machines', c.machines || 0, { n: c.machines || 0 }))));
    }
    function row(w) {
      var c = w.counts || {};
      return el('a', { class: 'card wv-row' + (isOpen(w) ? ' is-open' : ''), href: '#/waves/' + enc(w.name), role: 'listitem', 'data-wave': w.name, 'data-wave-state': w.state },
        el('div', { class: 'wv-row-head' },
          el('span', { class: 'wv-name' }, w.name), badge(w),
          isOpen(w) ? el('span', { class: 'wv-live small' }, el('span', { class: 'wv-live-dot', 'aria-hidden': 'true' }), t('wv.windowOpen')) : null,
          el('span', { class: 'grow' }),
          el('span', { class: 'small muted wv-when' }, whenText(w))),
        el('div', { class: 'wv-row-body' },
          el('div', { class: 'wv-row-text' }, w.note ? el('p', { class: 'small' }, w.note) : null, el('p', { class: 'small muted' }, icon('clock'), ' ', windowText(w)), planNote(c, w)),
          el('div', { class: 'wv-row-n' }, el('strong', null, String(c.machines || 0)), el('span', { class: 'small muted' }, tn('wv.machinesWord', c.machines || 0, { n: c.machines || 0 })))),
        bar(c), countsLine(c));
    }

    // ------------------------------------------------- one wave's page
    function loadOne(name) {
      var X = A.wave && A.wave.name === name ? A.wave : (A.wave = { name: name, data: null, err: null, loading: null, at: 0 });
      if (!X.loading && Date.now() - X.at > 5000) {
        X.of = A.changes;
        // The manager answers {wave, counts, state, jobs}; docs and older
        // answers have the wave's fields at the top: both read the same.
        X.loading = K.api('/api/waves/' + enc(name)).then(function (w) { if (w && w.wave && typeof w.wave === 'object') w = Object.assign({}, w.wave, w, { wave: null }); X.at = Date.now(); X.loading = null; take(X, 'data', w); },
          function (e) { X.err = e; X.at = Date.now(); X.loading = null; K.requestRender(); });
      }
      return X;
    }
    function waveScreen(r) {
      var X = loadOne(r.id), w = X.data;
      var page = el('div', { class: 'page page-wave' }, K.back('#/waves', t('wv.title')));
      if (X.err && !w) {
        page.appendChild(X.err.status === 404 ? U.empty('search', t('wv.goneTitle'), t('wv.goneText'), [U.linkButton(t('wv.title'), '#/waves', { variant: 'primary' })], 'h1')
          : U.problem(t('wv.loadErr'), X.err.message));
        return page;
      }
      if (!w) { page.appendChild(el('div', { class: 'card' }, U.skeleton(3, t('load.wave', { name: r.id })))); return page; }
      var c = w.counts || {}, admin = K.isAdmin(), act = K.canAct();
      page.appendChild(el('div', { class: 'page-head wv-head' },
        el('div', null, el('h1', { class: 'page-title' }, w.name, ' ', badge(w)), w.note ? el('p', { class: 'page-sub' }, w.note) : null,
          el('p', { class: 'small wv-window-line' + (isOpen(w) ? ' is-open' : '') }, icon('clock'), ' ', windowText(w), whenText(w) ? el('span', { class: 'muted' }, ' · ', whenText(w)) : null)),
        el('div', { class: 'page-actions' }, c.machines ? K.reportLink({ wave: w.name }) : null,
          admin ? U.linkButton(t('wv.edit'), '#/waves/' + enc(w.name) + '/edit', { variant: 'secondary', size: 'sm', icon: 'gear', key: 'wv-edit' }) : null)));
      page.appendChild(el('div', { class: 'wv-facts' },
        c.machines ? el('div', { class: 'card wv-fact' }, el('p', { class: 'field-label' }, t('wv.machines')), el('p', { class: 'wv-big' }, String(c.machines)), bar(c), countsLine(c)) : null,
        el('div', { class: 'card wv-fact' }, el('p', { class: 'field-label' }, t('wv.target')), el('p', { 'data-wave-target': '1' }, targetText(w.target)), el('p', { class: 'small muted' }, t('wv.targetHint'), w.target && (w.target.pool || w.target.destination) ? ' ' + t('wv.ruleWins') : null)),
        el('div', { class: 'card wv-fact' }, el('p', { class: 'field-label' }, t('wv.limits')), el('p', { 'data-wave-limits': '1' }, limitsText(w)), el('p', { class: 'small muted' }, t('wv.after.' + (w.source_after || 'keep'))),
          // Machines where a person chose otherwise for the machine itself keep that: said, with the way to them.
          w.own && w.own.own_source_after ? el('p', { class: 'small', 'data-wave-own': String(w.own.own_source_after) }, icon('info'), ' ', tn('wv.ownAfter', w.own.own_source_after, { n: w.own.own_source_after })) : null)));
      // That the wave is held stands before everything else that is said of it; the text follows below.
      var held = w.hold ? page.appendChild(el('div', { class: 'banner', 'data-wave-hold': w.hold.job || '' })) : null;
      // Planned cutovers of this wave that will not start, did not start, or wait past their time.
      K.planNotes({ held: c.plan_held, missed: c.plan_missed, waiting: c.plan_waiting }, w.name).concat(K.putRightLines(w)).forEach(function (n) { page.appendChild(n); });
      splitLines(w, act).forEach(function (n) { page.appendChild(n); });
      // Its machines that are cut over and whose source still runs, and the way to all of them.
      if (c.old_on) page.appendChild(el('p', { class: 'quiet-line small', 'data-wave-old': String(c.old_on) }, icon('power'),
        el('span', null, tn('wv.oldOn', c.old_on, { n: c.old_on }), ' ', el('a', { href: '#/waves/' + enc(w.name) + '?old=on' }, t('wv.oldOn.show')))));
      // Those that are switched off, and whose new VMs stay off with them.
      if (c.leave_off) page.appendChild(el('p', { class: 'quiet-line small', 'data-wave-leave-off': String(c.leave_off) }, icon('power'),
        el('span', null, tn('wv.leaveOff', c.leave_off, { n: c.leave_off }), ' ', el('a', { href: '#/waves/' + enc(w.name) + '?left_off=yes' }, t('wv.oldOn.show')))));
      // Those that are ready, and wait for a decision before their cutover.
      if (c.to_decide) page.appendChild(el('p', { class: 'quiet-line small', 'data-wave-to-decide': String(c.to_decide) }, icon('alert'),
        el('span', null, tn('wv.toDecide', c.to_decide, { n: c.to_decide }), ' ', el('a', { href: '#/waves/' + enc(w.name) + '?to_decide=yes' }, t('wv.oldOn.show')))));
      // Those that go into another network and have no address for it yet.
      if (c.other_network) page.appendChild(el('p', { class: 'quiet-line small', 'data-wave-other-net': String(c.other_network) }, icon('net'),
        el('span', null, tn('wv.otherNet', c.other_network, { n: c.other_network }), ' ', el('a', { href: '#/waves/' + enc(w.name) + '?other_network=yes' }, t('wv.oldOn.show')))));
      // Those whose address another machine has there: their cutovers wait.
      if (c.address_taken) page.appendChild(el('p', { class: 'quiet-line small', 'data-wave-addr-taken': String(c.address_taken) }, icon('net'),
        el('span', null, tn('wv.addrTaken', c.address_taken, { n: c.address_taken }), ' ', el('a', { href: '#/waves/' + enc(w.name) + '?address_taken=yes' }, t('wv.oldOn.show')))));
      // Held: one of its machines needs a look after its cutover, so the
      // planned cutovers that are left wait until a person releases them.
      // A hold raised by a machine outside the account's scope says only
      // that the wave is held: an admin releases it.
      if (w.hold && !w.hold.job) held.appendChild(U.callout('warn', t('wv.hold.titleOther'),
        el('p', null, t('wv.hold.textOther'))));
      else if (w.hold) held.appendChild(U.callout('warn', t('wv.hold.title', { name: w.hold.name }),
        el('div', null, el('p', { class: 'server-text' }, K.asSentence(C.managerText(w.hold.why))), el('p', { class: 'small' }, t('wv.hold.text')),
          el('div', { class: 'row' }, U.linkButton(t('wv.hold.open', { name: w.hold.name }), '#/machine/' + enc(w.hold.job), { variant: 'secondary', size: 'sm' }),
            act ? button(t('wv.hold.release'), { variant: 'secondary', size: 'sm', key: 'wv-release', onClick: function () {
              // Not one of the wave's orders to its machines: no result box, one line.
              return K.api('/api/waves/' + enc(w.name) + '/release-hold', { method: 'POST', body: {} }).then(function () {
                if (A.wave) A.wave.at = 0; if (A.waves) A.waves.at = 0;
                U.toast(t('wv.hold.released'), 'ok'); K.refreshTable(); K.render();
              }, function (e) { K.failToast(e, 'err.action'); });
            } }) : null))));
      if (act && c.machines) page.appendChild(actions(w));
      else if (!act) page.appendChild(el('p', { class: 'quiet-line small' }, icon('info'), ' ', t('acct.lookOnly')));
      var hf = admin && K.hookFold ? K.hookFold('wave', w.name) : null;
      if (hf) page.appendChild(hf);
      var res = A.waveResult && A.waveResult.wave === w.name ? A.waveResult : null;
      if (res) page.appendChild(resultBox(res));
      if (!c.machines) page.appendChild(U.empty('wave', t('wv.noMachinesTitle'), t('wv.noMachinesText'), [U.linkButton(t('wv.addFromList'), '#/machines', { variant: 'secondary', icon: 'lanes' })]));
      else {
        // Machines that are connected to these and are in no wave (groups.js).
        var near = act && c.done < c.machines ? K.near.of(X, '/api/waves/' + enc(w.name) + '/together', w, w.jobs || []) : [], said = {};
        (w.split_networks || []).forEach(function (s) { s.away.forEach(function (m) { said[m.id] = 1; }); });
        near = near.filter(function (b) { return !said[b.id]; });
        var line = K.near.line(near, 'near.wave', function () { return K.near.choose(w.name, near).then(function (ids) { if (ids) return send(w, 'add', { ids: ids }); }); });
        if (line) page.appendChild(line);
        page.appendChild(el('section', { class: 'wv-machines', 'aria-label': t('wv.machines') }, K.table(r, { base: '/waves/' + w.name, fixed: { wave: w.name } })));
      }
      return page;
    }
    // splitLines: networks that do not leave their host, and of whose machines this wave takes only some
    // (manager/splitnet.go). Three at most: when one is settled the next one is shown.
    function splitLines(w, act) {
      var l = w.split_networks || [], few = function (a) { return a.slice(0, 5).join(', ') + (a.length > 5 ? ' +' + (a.length - 5) : ''); };
      return l.slice(0, 3).map(function (s, i) {
        var net = s.networks.join(', '), free = s.away.filter(function (m) { return m.id && !m.wave; }).map(function (m) { return { id: m.id, name: m.name, net: net, suggested: true }; });
        var away = few(s.away.map(function (m) { return m.wave ? t('wv.split.in', { name: m.name, wave: m.wave }) : m.id ? m.name : t('wv.split.new', { name: m.name }); }));
        return el('p', { class: 'plan-note tone-warn', 'data-split-net': net }, icon('info'),
          el('span', null, tn('wv.split', s.networks.length, { net: net, host: s.host, here: few(s.here), away: away }), i === 2 && l.length > 3 ? ' ' + tn('wv.split.more', l.length - 3, { n: l.length - 3 }) : ''),
          act && free.length ? button(t('near.add'), { variant: 'secondary', size: 'sm', key: 'wv-split-' + i, onClick: function () { return K.near.choose(w.name, free).then(function (ids) { if (ids) return send(w, 'add', { ids: ids }); }); } }) : null);
      });
    }
    function actions(w) {
      var c = w.counts || {};
      var fresh = (c.new || 0) + (c.paused || 0), canPlan = (c.ready || 0) > 0 && w.window_end && Date.parse(w.window_end) > Date.now();
      var canStart = !!c.to_start;
      // In its window the wave is there to cut over; before it, a failed
      // machine is no reason to hold back the plan for the ones ready.
      var open = canPlan && w.window_start && Date.parse(w.window_start) <= Date.now();
      // Once every machine is planned there is nothing more to do here: the
      // time can be changed, and the plan taken back.
      var all = canPlan && c.planned >= toPlan(c), planFirst = canPlan && !all && (open || !fresh);
      return el('div', { class: 'wv-actions card', role: 'group', 'aria-label': t('wv.actions') },
        el('div', { class: 'row' },
          // The main button is the next thing this wave can do: starting what never started, then planning its cutover.
          button(t('wv.do.start'), { variant: canStart && !planFirst ? 'primary' : 'secondary', icon: 'play', key: 'wv-start', disabled: !canStart, onClick: function () { return ask(w, 'start-copies'); } }),
          button(t(all ? 'act.replan' : 'wv.do.plan'), { variant: planFirst ? 'primary' : 'secondary', icon: 'clock', key: 'wv-plan', disabled: !canPlan, onClick: function () { return ask(w, 'plan-cutover'); } }),
          c.planned ? button(t('act.unplan'), { variant: 'quiet', key: 'wv-unplan', onClick: function () {
            return U.dialog({ title: tn('wv.ask.unplan', c.planned, { n: c.planned, wave: w.name }), icon: 'clock', confirm: t('act.unplan') }).then(function (ok) { if (ok) return send(w, 'plan-cutover', { cancel: true }); });
          } }) : null,
          button(t('wv.do.pause'), { variant: 'quiet', icon: 'pause', key: 'wv-pause', disabled: !(c.copying || c.new || c.ready) || c.paused === c.machines, onClick: function () { return ask(w, 'pause'); } }),
          c.paused ? button(t('wv.do.resume'), { variant: 'secondary', icon: 'play', key: 'wv-resume', onClick: function () { return send(w, 'resume', {}); } }) : null),
        planNote(c, w) || (whyNot(w, c, canPlan) ? el('p', { class: 'small muted', 'data-wave-no-plan': '' }, whyNot(w, c, canPlan)) : null), K.finishSays(w.finish));
    }
    // whyNot: why the cutover cannot be planned now; nothing for a wave that can be, or is through.
    function whyNot(w, c, canPlan) {
      return canPlan || !toPlan(c) ? '' : t(!w.window_end ? 'wv.planNoWindow' : Date.parse(w.window_end) <= Date.now() ? 'wv.planOver' : 'wv.planWhen');
    }
    // toPlan: the machines of a wave a cutover can still be planned for.
    function toPlan(c) { return (c.machines || 0) - (c.done || 0) - (c.cutting_over || 0); }
    function ask(w, action) {
      var c = w.counts || {}, form = { at: localInput(w.window_start && Date.parse(w.window_start) > Date.now() ? w.window_start : new Date(Date.now() + 600000).toISOString()), only: '' }, body = null;
      // As the manager counts (waves.go): a plan is for every machine not
      // cut over yet, in sync or not; "start the copies" for those with
      // something to start.
      var n = action === 'plan-cutover' ? toPlan(c) : action === 'start-copies' ? c.to_start : c.machines, rest = action === 'plan-cutover' ? n - (c.ready || 0) : 0;
      if (action === 'plan-cutover') {
        // What happens to the sources, by count: a source left running is
        // on the network beside its new VM, as the machine's own cutover
        // dialog warns.
        // (One that is switched off is on no network.)
        var sr = w.sources || {}, stay = (sr.keep || 0) - (sr.off || 0), says = C.sourcesSay(sr, stay);
        var when = K.timeField(t('wv.planAt'), form, { key: 'wv-at', hint: t('wv.planAtHint', { window: windowText(w) }), path: '/api/waves/' + enc(w.name), more: function () { return form.only ? ['only_ready=1'] : []; } });
        body = el('div', null, K.hereNote(function (x) { return x.wave === w.name; }), when.field, when.says,
          rest > 0 ? U.radios(form, 'only', [['', t('wv.planAll', { n: n }), tn('wv.planAllHint', rest, { n: rest })], ['ready', tn('wv.planReady', c.ready, { n: c.ready })]], { label: t('wv.planWho'), onChange: when.look }) : null,
          says ? el('p', { class: 'small', 'data-plan-sources': [sr.keep || 0, sr.disconnect || 0, sr.shutdown || 0].join('/') }, t('wv.planSources', { what: says })) : null,
          stay ? U.callout('warn', tn('wv.planBoth', stay, { n: stay }), null, { cls: 'cut-both callout-sm', role: 'status' }) : null);
      }
      return U.dialog({ title: rest > 0 ? t('wv.askPlan', { wave: w.name }) : tn('wv.ask.' + action, n, { n: n, wave: w.name }), intro: t('wv.askIntro.' + action + (action === 'start-copies' && !w.max_copies ? '.free' : ''), { max: w.max_copies }), body: body, icon: action === 'pause' ? 'pause' : 'alert',
        confirm: t('wv.confirm.' + action),
        validate: function () {
          if (action !== 'plan-cutover') return '';
          var at = Date.parse(form.at);
          if (!form.at || isNaN(at)) return t('fl.planNeeded');
          if (at < Date.parse(w.window_start) || at > Date.parse(w.window_end)) return t('wv.outside', { window: windowText(w) });
          return '';
        } }).then(function (ok) {
        if (!ok) return;
        return send(w, action, action === 'plan-cutover' ? Object.assign({ at: new Date(form.at).toISOString() }, rest > 0 && form.only === 'ready' ? { only_ready: true } : {}) : {});
      });
    }
    function send(w, action, body) {
      return K.api('/api/waves/' + enc(w.name) + '/' + action, { method: 'POST', body: body }).then(function (r) {
        A.waveResult = body.cancel ? Object.assign({ cancelled: true }, r) : r; if (A.wave) A.wave.at = 0; if (A.waves) A.waves.at = 0;
        K.refreshTable(); K.render();
      }, function (e) { K.failToast(e, 'err.action'); });
    }
    // comparesLine: before a planned cutover whose record is checked, the
    // whole disk is compared first; when that starts, and which cannot end
    // in time (they start now) or have no time known yet (an hour assumed).
    function comparesLine(c) {
      if (!c || !c.count) return null;
      var late = c.late || [], unk = c.unknown || [];
      return el('div', { class: 'small', 'data-wave-compares': String(c.count) },
        el('p', null, tn('cc.wave.compares', c.count, { n: c.count, from: c.from ? C.when(c.from, Date.now()) : '' })),
        late.length ? el('p', { class: 'warn-text', 'data-compares-late': String(late.length) }, tn('cc.wave.late', late.length, { n: late.length })) : null,
        unk.length ? el('p', { class: 'muted', 'data-compares-unknown': String(unk.length) }, tn('cc.wave.unknown', unk.length, { n: unk.length })) : null);
    }
    // pairsLine: those of a plan that wait for the one that stands in for them (manager/pairs.go).
    function pairsLine(p) {
      return !p || !p.count ? null : el('p', { class: 'small', 'data-wave-pairs': String(p.count) }, tn('wv.pairs', p.count, { n: p.count, names: p.names.join(', ') + (p.count > p.names.length ? ' …' : '') }));
    }
    function resultBox(r) {
      var refused = r.refused || [];
      return el('div', { class: 'fl-result callout tone-' + (refused.length ? 'warn' : 'ok'), role: 'status', 'data-wave-result': r.action },
        el('p', null, el('strong', null, t(r.cancelled ? 'wv.did.unplan' : 'wv.did.' + r.action)), ': ', t('wv.res', { done: (r.done || []).length, refused: refused.length })),
        comparesLine(r.compares), pairsLine(r.pairs),
        refused.length ? U.refusals(refused) : null,
        button(t('common.close'), { variant: 'quiet', size: 'sm', key: 'wv-res-close', onClick: function () { A.waveResult = null; K.render(); } }));
    }

    // ------------------------------------------------------- the form
    function editScreen(name) {
      var isNew = !name, X = isNew ? null : loadOne(name), w = X && X.data;
      var page = el('div', { class: 'page page-form page-wave-edit' }, K.back(isNew ? '#/waves' : '#/waves/' + enc(name), isNew ? t('wv.title') : name));
      if (!K.isAdmin()) { page.appendChild(K.notForYou()); return page; }
      if (!isNew && !w) { page.appendChild(X.err ? U.problem(t('wv.loadErr'), X.err.message) : el('div', { class: 'card' }, U.skeleton(4, t('load.wave', { name: name })))); return page; }
      var key = isNew ? 'new' : name;
      var f = A.forms.wave;
      if (!f || f.key !== key) {
        f = A.forms.wave = { key: key, name: w ? w.name : '', note: w ? w.note || '' : '', start: w ? localInput(w.window_start) : '', end: w ? localInput(w.window_end) : '',
          interval: String(w ? w.interval_min || 0 : 0), max: w && w.max_copies ? String(w.max_copies) : '', times: HC.times.draft(w && w.times), after: w ? w.source_after || 'keep' : 'keep', hold: !(w && w.no_check_hold),
          tgt: K.scp.fromTarget(w && w.target), err: null, errs: {} };
        if (!w || !w.target) f.tgt.mode = 'rules';
      }
      var form = el('form', { class: 'form card', 'data-form': 'wave', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } });
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('wv.f.what')),
        U.field(t('wv.name'), U.input(f, 'name', { key: 'wv-f-name', placeholder: 'w-finance' }), { hint: t(isNew ? 'wv.nameHint' : 'wv.renameHint'), error: f.errs.name, required: true }),
        U.field(t('wv.note'), U.input(f, 'note', { key: 'wv-f-note', placeholder: t('wv.notePh') }), { optional: true })));
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('wv.f.window')),
        // Moving it matters only where cutovers are planned already.
        el('p', { class: 'fs-intro' }, t('wv.f.windowIntro') + (w && (w.counts || {}).planned ? ' ' + t('wv.f.windowMove') : '')),
        el('div', { class: 'row wv-window' },
          U.field(t('wv.start'), U.input(f, 'start', { type: 'datetime-local', key: 'wv-f-start' }), { error: f.errs.window }),
          U.field(t('wv.end'), U.input(f, 'end', { type: 'datetime-local', key: 'wv-f-end' })))));
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('wv.f.limits')),
        el('p', { class: 'fs-intro' }, t('wv.f.limitsIntro')),
        U.field(t('wv.f.max'), U.input(f, 'max', { inputmode: 'numeric', key: 'wv-f-max', placeholder: t('wv.noLimit') }), { optional: true, hint: t('wv.f.maxHint'), error: f.errs.max }),
        // The two that are rarely set, folded; open when one is set or
        // refused, so nothing set is out of sight.
        (function () {
          var set = !!f.times.mode || (String(f.interval || '0') !== '0') || !!f.errs.times;
          A.folds = A.folds || {};
          // Per form: a wave with one set opens on it, a new one closed.
          if (!f.foldSeen) { f.foldSeen = true; A.folds['wv-more-limits'] = set; } else if (f.errs.times) A.folds['wv-more-limits'] = true;
          return K.fold('wv-more-limits', t('wv.f.moreLimits'), [
            K.times.control(f.times, { key: 'wv-f-times', one: true, over: K.times.setFor(), ask: isNew ? null : function () { return { for: 'wave', name: name }; } }),
            U.field(t('wv.f.interval'), U.select(f, 'interval', C.INTERVALS.map(function (x) { return [String(x), x ? C.intervalText(x) : t('wv.intervalJob')]; }), { key: 'wv-f-int' }), { hint: t('wv.f.intervalHint') })], 'fold-quiet');
        })()));
      // "Where they go" is the section's title: not the field's label
      // again, and no sentence that repeats the picker's line.
      // The rules come before a place that is chosen here: said with one, not beside "Where the mapping rules say".
      var first = el('span'), sayFirst = function () { first.textContent = f.tgt.mode === 'rules' ? '' : ' ' + t('wv.ruleWins'); };
      sayFirst();
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('wv.f.target')),
        el('p', { class: 'fs-intro' }, t('wv.f.targetIntro'), first),
        K.scp.targetPart(f.tgt, { key: 'wv-tg', rules: true, titled: true, onChange: sayFirst })));
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('wv.f.after')),
        el('p', { class: 'fs-intro' }, t('wv.f.afterIntro')),
        isNew ? null : el('p', { class: 'small muted', 'data-wave-follow': '1' }, t('wv.f.afterFollow')),
        U.radios(f, 'after', [['keep', t('after.keep'), t('after.keepHint')], ['disconnect', t('after.disconnect')], ['shutdown', t('after.shutdown')]], { label: t('wv.f.after'), key: 'wv-f-after' }),
        // A manager with the check after the cutover: the wave's planned cutovers wait when a machine needs a look.
        A.S && A.S.options && 'answer_look' in A.S.options ? U.checkbox(f, 'hold', t('wv.f.hold'), t('wv.f.holdHint'), { key: 'wv-f-hold' }) : null));
      if (f.err) form.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-wave-refusal': '1' }, icon('alert'), f.err));
      var save = function () {
        f.errs = {}; f.err = null;
        var nm = String(f.name || '').trim();
        if (!NAME_RE.test(nm)) f.errs.name = t('wv.needName');
        var renamed = !isNew && nm !== name;
        if (!f.start || !f.end) f.errs.window = t('wv.needWindow');
        else if (Date.parse(f.end) <= Date.parse(f.start)) f.errs.window = t('wv.badWindow');
        if (f.max && !/^\d+$/.test(String(f.max).trim())) f.errs.max = t('wv.f.number');
        var T = K.times.ready(f.times);
        if (!T) f.errs.times = true; // said there
        var miss = f.tgt.mode === 'rules' ? '' : K.scp.missing(f.tgt);
        if (miss) f.err = miss;
        if (Object.keys(f.errs).length || f.err) { K.render(); return Promise.resolve(); }
        var body = { name: nm, note: String(f.note || '').trim(), window_start: new Date(f.start).toISOString(), window_end: new Date(f.end).toISOString(),
          interval_min: +f.interval || 0, max_copies: +f.max || 0, times: T && T.times, source_after: f.after || 'keep', no_check_hold: f.hold === false, target: f.tgt.mode === 'rules' ? null : K.scp.targetOf(f.tgt) };
        var send = function () {
          // A new name first: its machines and settings move with it.
          var first = renamed ? K.api('/api/waves/' + enc(name) + '/rename', { method: 'POST', body: { to: nm } }).then(function () { name = nm; f.key = nm; A.waves && (A.waves.at = 0); A.wave = null; }) : Promise.resolve();
          return first.then(function () {
            return K.api(isNew ? '/api/waves' : '/api/waves/' + enc(nm), { method: isNew ? 'POST' : 'PUT', body: body });
          }).then(function (r) {
            A.forms.wave = null; A.waves && (A.waves.at = 0); A.wave = null;
            var gone = (r && r.plans_cancelled) || 0, ap = (r && r.applied) || {}, moved = (ap.source_after || 0) + (ap.interval || 0);
            if (gone) U.toast(HC.tn('wv.savedCancelled', gone, { n: gone, name: body.name }), 'warn');
            else if (ap.source_after) U.toast(HC.tn('wv.savedApplied', ap.source_after, { n: ap.source_after, name: body.name }) + (ap.own_source_after ? ' ' + HC.tn('wv.ownAfter', ap.own_source_after, { n: ap.own_source_after }) : ''), 'ok');
            else U.toast(t(isNew ? 'wv.made' : 'wv.saved', { name: body.name }) + (moved ? ' ' + HC.tn('wv.savedInterval', ap.interval, { n: ap.interval }) : ''), 'ok');
            K.go('#/waves/' + enc(body.name));
          }, function (e) { f.err = e.message; K.render(); });
        };
        // What is done to production sources changes for the wave's
        // machines: said with the count before it is saved.
        var was = w ? w.source_after || 'keep' : 'keep', n = w && w.counts ? (w.counts.machines || 0) - (w.counts.done || 0) : 0;
        if (!isNew && body.source_after !== was && n > 0) {
          return U.dialog({ title: t('wv.afterChange.title', { name: nm }), danger: body.source_after !== 'keep', icon: 'alert',
            lines: [t('wv.afterChange.l1', { n: n, now: t('after.' + body.source_after), was: t('after.' + was) }), t('wv.afterChange.l2')], confirm: t('wv.save') })
            .then(function (ok) { if (ok) return send(); });
        }
        return send();
      };
      form.appendChild(el('div', { class: 'form-actions' },
        button(t(isNew ? 'wv.make' : 'wv.save'), { variant: 'primary', size: 'lg', key: 'wv-f-save', onClick: save }),
        U.linkButton(t('common.cancel'), isNew ? '#/waves' : '#/waves/' + enc(name), { variant: 'secondary', size: 'lg' }),
        !isNew ? button(t('wv.remove'), { variant: 'quiet-danger', key: 'wv-f-remove', onClick: function () {
          var c = (w && w.counts) || {}, left = (c.machines || 0) - (c.done || 0) - (c.cutting_over || 0); // the rest the manager says
          return U.dialog({ title: t('wv.removeTitle', { name: name }), intro: left ? tn('wv.removeNot', left, { n: left }) : t('wv.removeIntro'), danger: !left, icon: 'trash', confirm: left ? false : t('wv.remove') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/waves/' + enc(name), { method: 'DELETE' }).then(function () { A.forms.wave = null; A.waves && (A.waves.at = 0); U.toast(t('wv.removed', { name: name }), 'ok'); K.go('#/waves'); },
              function (e) { f.err = e.message; K.render(); });
          });
        } }) : null));
      page.appendChild(el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, isNew ? t('wv.newTitle') : t('wv.editTitle', { name: name }))));
      page.appendChild(form);
      return page;
    }

    // ---------------------------------------------- Today: next windows
    function todayCard(s) {
      var ws = (s && s.waves) || [], next = 0;
      if (!ws.length) return null;
      // Those that are open, and the next five; the page of the waves has the rest.
      var shown = ws.filter(function (w) { return isOpen(w) || next++ < 5; }), rest = ws.length - shown.length;
      return el('section', { class: 'card wv-today', 'data-today-waves': String(ws.length), 'aria-labelledby': 'wv-today-t' },
        el('div', { class: 'card-head' }, el('h2', { class: 'card-title', id: 'wv-today-t' }, icon('wave'), ' ', t('wv.next')), el('a', { class: 'small', href: '#/waves' }, t('wv.all'))),
        el('ul', { class: 'wv-next' }, shown.map(line), rest ? el('li', null, el('a', { class: 'small', href: '#/waves', 'data-next-rest': String(rest) }, tn('wv.nextMore', rest, { n: rest }))) : null));
    }

    return { load: load, list: list, changed: changed, opened: opened, find: find, pickField: pickField, pickMissing: pickMissing, pickResolve: pickResolve, listScreen: listScreen, waveScreen: waveScreen, editScreen: editScreen, todayCard: todayCard, windowText: windowText };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
