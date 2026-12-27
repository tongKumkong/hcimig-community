/* hcimig console: the screens that ask the manager for one page at a time
   (docs/api.md: Machines and state, Connections, Batches, Actions on many machines): all machines, Today's summary, adding the VMs
   of a whole cluster, acting on many. Made by app.js with its kit (K). */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  var doc = root.document;
  var FLAGS = ['queued', 'paused', 'test', 'unseen', 'unchecked', 'left_off', 'other_network', 'address_taken', 'to_decide', 'attached', 'yours'];
  // pool, tenant: where a machine goes in SCP; offered only where machines go through SCP (a filter with one value is not shown).
  var DIMS = ['site', 'cluster', 'host', 'destination', 'pool', 'tenant', 'wave', 'rule', 'plan', 'old', 'platform', 'connection', 'cause'];
  // DAILY: the filters that are always in sight, beside the state a machine is in and what is set.
  var DAILY = ['destination', 'wave', 'connection'];
  var GROUPS = ['problem', 'ready', 'to-start', 'moving', 'done'];
  var GROUP_TONE = { problem: 'bad', ready: 'ok', 'to-start': 'info', moving: 'info', done: 'ok' };
  var ROW_H = 64, PAGE = 100, OVERSCAN = 10;

  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  function put(n, c) { clear(n); if (c) [].concat(c).forEach(function (x) { if (x) n.appendChild(x); }); return n; }

  HC.fleet = { make: function (K) {
    var A = K.A;

    // ------------------------------------------------- the query of a page
    // The hash carries it: q, group (a comma list), one value per filter,
    // sort, by. Old links (f=you|problem|ready|auto|done|cause:…) still work.
    function fromRoute(q) {
      var o = { q: q.q || '', group: q.group ? q.group.split(',') : [], sort: q.sort || '', by: q.by || '' };
      // "~" in the address: the empty value (no cluster, no destination yet).
      DIMS.forEach(function (d) { if (q[d] != null) o[d] = q[d] === '~' ? '' : q[d]; });
      // Waits its turn / paused (round 5): yes or no.
      FLAGS.forEach(function (x) { if (q[x] === 'yes' || q[x] === 'no') o[x] = q[x]; });
      var f = q.f || '';
      if (f === 'you') o.group = ['problem', 'ready', 'to-start'];
      else if (f === 'problem' || f === 'ready' || f === 'done') o.group = [f];
      else if (f === 'auto') o.group = ['moving'];
      else if (f === 'start') o.group = ['to-start'];
      else if (f === 'lane5') o.group = ['done'];
      return o;
    }
    // o._base / o._fixed: the same table on another page (one wave's
    // page): its own address, and filters that are part of the page.
    function toHash(o, extra) {
      var fx = o._fixed || {}, q = o._base ? { q: o.q, group: o.group.join(','), sort: o.sort, by: o.by } : { view: 'table', q: o.q, group: o.group.join(','), sort: o.sort, by: o.by };
      DIMS.forEach(function (d) { if (o[d] != null && !(d in fx)) q[d] = o[d] === '' ? '~' : o[d]; });
      FLAGS.forEach(function (x) { if (o[x]) q[x] = o[x]; });
      return K.hashWith(o._base || '/machines', Object.assign(q, extra || {}));
    }
    // shown: the filters of the list as it stands now, for the report of just
    // these machines ("~": the empty value, as in the list's own address).
    function shown(r) {
      var o = A.fleet && A.fleet.o && !A.fleet.o._base ? A.fleet.o : fromRoute(r.q || {}), q = { q: o.q, group: o.group.join(',') };
      DIMS.forEach(function (d) { if (o[d] != null) q[d] = o[d] === '' ? '~' : o[d]; });
      FLAGS.forEach(function (x) { if (o[x]) q[x] = o[x]; });
      if (Object.keys(q).some(function (k) { return !!q[k]; })) q.list = '1';
      return q;
    }
    // noActivity: this manager is older and refuses sort=activity; its
    // name order is used instead of an error.
    var noActivity = false;
    function apiQuery(o, extra) {
      var p = [];
      if (o.q) p.push('q=' + enc(o.q));
      o.group.forEach(function (g) { p.push('group=' + enc(g)); });
      DIMS.forEach(function (d) { if (o[d] != null) p.push(d + '=' + enc(o[d])); });
      FLAGS.forEach(function (x) { if (o[x]) p.push(x + '=' + o[x]); });
      // No choice made: what needs someone first, then what runs, the
      // latest first (the manager's "activity" order), not the alphabet.
      p.push('sort=' + enc(o.sort || (noActivity ? 'name' : 'activity')));
      Object.keys(extra || {}).forEach(function (k) { p.push(k + '=' + enc(extra[k])); });
      return '/api/machines?' + p.join('&');
    }
    function filterOf(o) {
      var f = {};
      if (o.q) f.q = [o.q];
      if (o.group.length) f.group = o.group.slice();
      DIMS.forEach(function (d) { if (o[d] != null) f[d] = [o[d]]; });
      FLAGS.forEach(function (x) { if (o[x]) f[x] = [o[x]]; });
      return f;
    }
    // WORDS: each cause as the manager words it (cause_words: a text key
    // and its parameters, round 7), gathered from every answer that has it.
    var WORDS = {};
    function keepWords(m) { Object.keys(m || {}).forEach(function (k) { if (m[k] && m[k].key) WORDS[k] = m[k]; }); }
    function worded(w) {
      var name = String(w.key).replace(/^cause\./, ''), args = Object.assign({}, w.args || {});
      if (!HC.hasText('cw.' + name)) return '';
      if (args.step && HC.hasText('stepname.' + args.step)) args.step = t('stepname.' + args.step);
      return t('cw.' + name, args);
    }
    // WAITS: tried again by itself, and nothing failed: it waits for something.
    var WAITS = { 'retrying:source.space': 'cw.wait.space', 'retrying:source.held': 'cw.wait.held', 'retrying:source.gone': 'cw.wait.gone', 'retrying:source.silent': 'cw.wait.silent', 'retrying:source.moment': 'cw.wait.moment', 'retrying:source.moved': 'cw.wait.moved', 'retrying:source.away': 'cw.wait.away' };
    function causeText(k, texts) {
      if (!k) return t('fl.noCause');
      if (k === 'receiver-offline:manual') return t('cause.silentRcv'); // a VM that a person made: that destination has no name of its own
      var w = WORDS[k] && worded(WORDS[k]);
      if (w) return w;
      if (WAITS[k]) return t(WAITS[k]);
      if (k === 'failed:pass.done' || k === 'retrying:pass.done') return t('cw.' + k.replace(':pass.done', '.copy'));
      var i = k.indexOf(':'), kind = i < 0 ? k : k.slice(0, i), v = i < 0 ? '' : k.slice(i + 1);
      // The console's own sentence when it has one (in the chosen language,
      // a step by its name); the manager's English text otherwise.
      if (texts && texts[k] && (!HC.hasText('fl.cause.' + kind) || (kind === 'handover' && v === 'admin'))) return texts[k];
      // A step key (pass.done) reads as the step's name, as on the machine page.
      var step = (kind === 'failed' || kind === 'retrying') && HC.hasText('stepname.' + v) ? t('stepname.' + v) : v;
      return t('fl.cause.' + kind, { v: step }) || k;
    }
    // waitsAs: a machine in the state "failed" whose cutover, or first copy,
    // waits for a person, or that a person took back (as app.js waitsAs).
    function waitsAs(r) {
      if (r.status !== 'failed') return '';
      if (/^(retrying:|not-through$)/.test(r.cause)) return 'retrying'; // as its page says it
      return r.cause === 'went-back' ? 'wentBack' : { 'failed:address.look': 'waits', 'failed:finalize.starts': 'waits', 'failed:hook.before-start': 'waits', 'failed:power.source-off': 'waits',
        'failed:source.services-stay': 'cutWaits', 'failed:source.clock': 'clock' }[r.cause] || '';
    }
    // badgeSays: the badge says the cause already. The source's place stands under the name, the new VM's in its own column.
    function badgeSays(r) {
      return !r.why && (/^src-offline/.test(r.status) && /^source-offline:/.test(r.cause) || r.status === 'rcv-offline' && /^receiver-offline:/.test(r.cause) || r.check === 'look' && r.cause === 'check-look');
    }
    // rowCause: the cause below a badge that says the first half of it: that it is tried again, waits for a person, went back,
    // was put back or will not start. Then only the rest is said.
    function rowCause(r, F) {
      var k = r.cause, as = waitsAs(r);
      if (as === 'retrying' && !WAITS[k]) return causeText(k.replace('retrying', 'failed'), F.texts);
      if (k === 'plan-held' && r.why) return '';
      var s = causeText(k, F.texts);
      if (as !== 'wentBack' && k !== 'source-put-back' && !/^cause\.held\./.test((WORDS[k] || {}).key)) return s;
      s = s.replace(/^[^:]*: /, '');
      return s.charAt(0).toUpperCase() + s.slice(1);
    }
    // whyText: what stopped a machine, in one line. The manager's reason is English: where the
    // console has no text for it, another language says the cause first.
    function whyText(r, F) {
      var why = r.why ? C.managerText(r.why) : '', cause = rowCause(r, F);
      return !why ? cause : HC.lang() === 'en' || !cause || why !== C.plainText(r.why) ? why : cause + ': ' + why;
    }
    function valueText(dim, v, F) {
      if (dim === 'cause') return causeText(v, F && F.texts);
      if (v === '') return t('fl.none.' + dim);
      if (dim === 'site' && v === 'local') return t('fl.siteLocal');
      if (dim === 'platform') return t('fl.plat.' + v) || v;
      if (dim === 'plan') return HC.hasText('fl.plan.' + v) ? t('fl.plan.' + v) : v;
      if (dim === 'old') return HC.hasText('fl.old.' + v) ? t('fl.old.' + v) : v;
      return v;
    }

    // --------------------------------------------------------- the table
    // F: everything the page knows; kept across redraws of the same query.
    // Another query of the same table takes over what is on the screen: it
    // stays there until the answer is.
    function state(r, opt) {
      var o = fromRoute(r.q || {});
      if (opt && opt.fixed) Object.assign(o, opt.fixed);
      var key = JSON.stringify(o) + (opt && opt.base || '');
      if (opt && opt.base) { o._base = opt.base; o._fixed = opt.fixed || {}; }
      var F = A.fleet;
      if (!F || F.key !== key) {
        var was = F && F.view && F.o._base === o._base && doc.body.contains(F.view.root) ? F : null;
        F = A.fleet = { key: key, o: o, opt: opt, pages: {}, loading: {}, total: null, all: null, facets: was && was.facets, texts: was ? was.texts : {}, sel: { ids: {}, names: {}, all: false }, scroll: 0, open: '', at: 0, view: was && was.view };
      }
      return F;
    }
    function fetchPage(F, n, facets) {
      if (F.loading[n]) return F.loading[n];
      var url = apiQuery(F.o, { page: n, page_size: PAGE, facets: facets ? '1' : '0', slim: '1' }), asked = Date.now();
      F.loading[n] = K.api(url).then(function (r) {
        delete F.loading[n];
        if (A.fleet !== F) return;
        F.pages[n] = r.machines; F.at = Date.now();
        var first = F.total == null;
        F.total = r.total; F.all = r.all;
        keepWords(r.cause_words);
        if (r.facets) { F.facets = r.facets; Object.assign(F.texts, r.cause_text || {}); }
        // They are counted over all machines, for more than all the rest: they rest for twenty times that.
        if (facets) F.countDue = Date.now() + Math.min(20 * (Date.now() - asked), 10000);
        if (A.summary && r.all !== A.summary.total) loadSummary();
        if (F.view) answered(F, first);
      }, function (e) {
        delete F.loading[n];
        if (e && e.status === 400 && !F.o.sort && !noActivity && /sort by one of/.test(e.message || '')) { noActivity = true; return fetchPage(F, n, facets); }
        if (A.fleet === F) { F.err = e; if (F.view) { if (F.total == null) clear(F.view.tbody); answered(F, F.total == null); } }
      });
      return F.loading[n];
    }
    // answered: an answer is drawn, which touches only what it changed. While
    // a button is down, a menu is open or text is marked it waits (flush), or
    // the press would be lost and the text gone; rows that are still missing
    // are filled in all the same.
    function answered(F, first) {
      var v = F.view;
      if (first) {
        if (v.asking) root.clearTimeout(v.asking);
        v.asking = null; v.root.classList.remove('is-asking');
        F.scroll = v.wrap.scrollTop = 0;
      } else if (!v.gaps && K.inHand()) { F.due = true; return; }
      F.due = false;
      drawFrame(F);
    }
    function flush() { var F = A.fleet; if (F && F.due && F.view && !K.inHand()) { F.due = false; drawFrame(F); } }
    // tick: time went on, which the rows say ("5 min ago").
    function tick() { if (A.fleet && A.fleet.total != null) { A.fleet.due = true; flush(); } }
    // ask: another query of the table that is on the screen (a search, a
    // chip, a filter, an order). The page around it and the search field with
    // what is being typed stay as they are; the rows and counts of the query
    // before stay until the answer is there, pale when that takes a moment.
    function ask(o) {
      var F = A.fleet;
      if (!F || !F.view || !doc.body.contains(F.view.root)) { K.replaceHash(toHash(o)); K.render(); return; }
      takeUp(state(K.sameScreen(toHash(o)), F.opt));
    }
    // turn: ask with these parts of the query changed (undefined: dropped).
    function turn(patch) {
      var o = Object.assign({}, A.fleet.o, patch);
      Object.keys(patch).forEach(function (k) { if (patch[k] === undefined) delete o[k]; });
      ask(o);
    }
    // refresh: a new state on the manager; the rows in view and the counts.
    function refresh() {
      var F = A.fleet;
      if (!F || !F.view || !doc.body.contains(F.view.root)) return;
      var now = Date.now();
      if (now - (F.lastRefresh || 0) < 1000) { if (!F.trail) F.trail = root.setTimeout(function () { F.trail = null; refresh(); }, 1000); return; }
      F.lastRefresh = now;
      var first = Math.floor(winTop(F) / PAGE) + 1, last = Math.floor(winEnd(F) / PAGE) + 1;
      Object.keys(F.pages).forEach(function (k) { if (+k < first || +k > last) delete F.pages[k]; });
      var rest = (F.countDue || 0) - now;
      if (rest > 0 && !F.countTimer) F.countTimer = root.setTimeout(function () { F.countTimer = null; refresh(); }, rest);
      for (var p = first; p <= last; p++) fetchPage(F, p, p === first && rest <= 0);
    }
    function winTop(F) { return Math.max(0, Math.floor(F.scroll / ROW_H) - OVERSCAN); }
    function winEnd(F) { var h = (F.view && F.view.wrap.clientHeight) || root.innerHeight || 900; return Math.min(F.total || 0, Math.floor(F.scroll / ROW_H) + Math.ceil(h / ROW_H) + OVERSCAN); }

    // machinesTable: the table for the page of route r. The page around it is
    // drawn anew now and then; the table itself stays the same nodes, with the
    // search field, the scroll position, an open menu and the choice in it.
    function machinesTable(r, opt) {
      var F = state(r, opt), o = F.o;
      // Grouping by SCP pool or tenant only where an SCP is connected, by
      // mapping rule only where rules placed machines.
      var hasScp = ((A.S && A.S.connections) || []).some(function (c) { return c.kind === 'scp'; });
      var byRule = ((F.facets || {}).rule || []).some(function (x) { return x.value; });
      var bys = ['site', 'cluster', 'host', 'destination', 'pool', 'tenant', 'wave', 'rule', 'cause'].filter(function (d) { return !(o._fixed && d in o._fixed) && ((d !== 'pool' && d !== 'tenant') || hasScp || o.by === d) && (d !== 'rule' || byRule || o.by === d); });
      var look = [HC.lang(), K.canAct(), bys].join();
      if (!F.view || F.view.look !== look) { F.view = makeView(o, bys); F.view.look = look; }
      // Back on this page: what changed in the meantime is read.
      else if (!doc.body.contains(F.view.root)) root.setTimeout(refreshSoon, 0);
      takeUp(F);
      return F.view.root;
    }
    // takeUp: the table shows F: what is known now, the rest when it is read.
    function takeUp(F) {
      var v = F.view, o = F.o;
      if (v.form.q.trim() !== o.q) { v.form.q = o.q; v.search.value = o.q; }
      if (v.sort.value !== o.sort) v.sort.value = o.sort;
      if (v.by.value !== o.by) v.by.value = o.by;
      if (!F.result) clear(v.result);
      drawFrame(F);
      if (F.total == null || !F.pages[1]) fetchPage(F, 1, true);
      if (F.total == null && !v.asking) v.asking = root.setTimeout(function () { v.root.classList.add('is-asking'); }, 300);
      // Put into another page, the table forgets where it was scrolled to.
      var at = F.scroll;
      if (at) Promise.resolve().then(function () { if (A.fleet === F && F.view === v) { v.wrap.scrollTop = F.scroll = at; drawRows(F); } });
    }
    function makeView(o, bys) {
      // sigs: what each part shows, as text: a part that would be the same is
      // not touched (swap).
      var v = { root: el('div', { class: 'table-view fl-view', 'data-fleet': '1' }), sigs: {} };
      // Search: answered after a short pause, by the manager. Only what goes
      // to it is trimmed: the field keeps what is typed.
      var form = v.form = { q: o.q }, timer = null;
      var find = function () { if (timer) root.clearTimeout(timer); timer = null; if (doc.body.contains(v.root)) turn({ q: form.q.trim() }); };
      var search = v.search = U.input(form, 'q', { type: 'search', placeholder: t('fl.searchPh'), key: 'fl-q', onInput: function () {
        if (timer) root.clearTimeout(timer);
        timer = root.setTimeout(find, 250);
      }, onEnter: find });
      search.setAttribute('aria-label', t('table.search'));
      var sort = v.sort = U.select({ s: o.sort }, 's', [['', t(K.canAct() ? 'fl.sort.activity' : 'fl.sort.look')], ['name', t('fl.sort.name')], ['status', t('fl.sort.status')], ['-percent', t('fl.sort.percent')], ['left', t('fl.sort.left')], ['-size', t('fl.sort.size')], ['-created', t('fl.sort.created')], ['-last_pass', t('fl.sort.lastPass')], ['site', t('fl.dim.site')], ['cluster', t('fl.dim.cluster')], ['destination', t('fl.dim.destination')]],
        { key: 'fl-sort', onChange: function (x) { turn({ sort: x }); } });
      var by = v.by = U.select({ b: o.by }, 'b', [['', t('fl.by.none')]].concat(bys.map(function (d) { return [d, t('fl.dim.' + d)]; })),
        { key: 'fl-by', onChange: function (x) { turn({ by: x }); } });
      v.chips = el('div', { class: 'chips', role: 'group', 'aria-label': t('table.filter') });
      v.filters = el('div', { class: 'fl-filters', role: 'group', 'aria-label': t('fl.filters') });
      v.picker = el('div', { class: 'fl-picker-host' });
      v.byBox = el('div', { class: 'fl-by-host' });
      v.count = el('div', { class: 'table-count-row' });
      v.wrap = el('div', { class: 'table-wrap is-windowed', tabindex: '0', role: 'region', 'aria-label': t('fl.rowsLabel') });
      v.tbody = el('tbody');
      v.pickAll = el('input', { type: 'checkbox', 'aria-label': t('fl.pickAllMatching'), 'data-pick-all': '1', key: 'fl-pick-all' });
      v.pickAll.addEventListener('change', function () { if (v.pickAll.checked) pickAllMatching(A.fleet); else clearSel(A.fleet); });
      var th = function (k, cls) { return el('th', { scope: 'col', class: cls || null }, t(k)); };
      v.table = el('table', { class: 'table fl-table' }, el('thead', null, el('tr', { 'aria-rowindex': '1' }, el('th', { scope: 'col', class: 'cell-pick' }, v.pickAll),
        th('col.machine'), th('col.status'), th('col.progress'), th('col.dest'))), v.tbody);
      v.wrap.appendChild(v.table);
      // The choice said to a screen reader as it changes (the bar itself is
      // drawn again each time, which a live region would not announce).
      v.live = el('p', { class: 'sr-only', role: 'status', 'aria-live': 'polite', 'data-bulk-live': '1' });
      v.bulk = el('div', { class: 'bulk-host' }, v.live);
      // Escape in the table or the bar lets go of the choice.
      var letGo = function (e) { if (e.key === 'Escape' && selCount(A.fleet) && !(HC.ui && HC.ui.dialogOpen)) { clearSel(A.fleet); if (v.pickAll && v.pickAll.focus) v.pickAll.focus(); } };
      v.wrap.addEventListener('keydown', letGo); v.bulk.addEventListener('keydown', letGo);
      v.result = el('div', { class: 'fl-result-host' });
      var queued = false;
      v.wrap.addEventListener('scroll', function () {
        // Rows of the query before, still there until the answer is: theirs.
        if (A.fleet.view !== v || A.fleet.total == null) return;
        A.fleet.scroll = v.wrap.scrollTop;
        if (queued) return; queued = true;
        (root.requestAnimationFrame || function (fn) { return root.setTimeout(fn, 16); })(function () { queued = false; if (A.fleet.view === v) drawRows(A.fleet); });
      });
      v.root.appendChild(el('div', { class: 'table-tools' },
        el('div', { class: 'toolbar', role: 'search' }, el('div', { class: 'search' }, icon('search'), search),
          U.field(t('table.sort'), sort, { cls: 'field-inline' }), U.field(t('fl.by'), by, { cls: 'field-inline' })),
        v.chips, v.filters, v.picker));
      v.root.appendChild(v.byBox);
      v.root.appendChild(v.result);
      v.root.appendChild(v.count);
      v.root.appendChild(v.wrap);
      v.root.appendChild(v.bulk);
      return v;
    }
    // swap: a part of the table is drawn anew only when what it shows (sig)
    // changed; the focus goes back to the button of the same name.
    function swap(v, part, host, sig, build) {
      if (v.sigs[part] === sig) return;
      v.sigs[part] = sig;
      var a = doc.activeElement, key = a && a !== host && host.contains(a) && a.getAttribute ? a.getAttribute('data-key') : null;
      put(host, build());
      refocus(host, key);
    }
    function refocus(host, key) {
      var b = key && host.querySelector('[data-key="' + key + '"]');
      if (b && b.focus) b.focus({ preventScroll: true });
    }
    // drawFrame: chips, filters, the count, the rows' frame. The buttons act
    // on the table as it is when they are pressed (A.fleet), not when they
    // were drawn.
    function drawFrame(F) {
      var v = F.view, o = F.o, fc = F.facets || {};
      var gc = {}; (fc.group || []).forEach(function (x) { gc[x.value] = x.count; });
      var all = GROUPS.reduce(function (a, g) { return a + (gc[g] || 0); }, 0);
      var count = function (g) { return F.facets ? String(g ? gc[g] || 0 : all) : '…'; };
      swap(v, 'chips', v.chips, JSON.stringify([o.group, [''].concat(GROUPS).map(count)]), function () {
        return [''].concat(GROUPS).map(function (g) {
          var on = g ? o.group.length === 1 && o.group[0] === g : !o.group.length;
          return el('button', { type: 'button', class: 'chip chip-' + (g || 'all') + (g ? ' tone-' + GROUP_TONE[g] : ''), 'aria-pressed': on ? 'true' : 'false', 'data-group-chip': g || 'all', key: 'fl-g-' + (g || 'all'),
            on: { click: function () { turn({ group: g ? [g] : [] }); } } }, el('span', null, t(g ? 'fl.group.' + g : 'fl.group.all')), el('span', { class: 'chip-n' }, count(g)));
        }).concat(o.group.length > 1 ? el('span', { class: 'chip', 'aria-pressed': 'true', 'data-group-chip': o.group.join(',') }, o.group.map(function (g) { return t('fl.group.' + g); }).join(' + ')) : null);
      });
      // One button per filter; a chosen value shows with a way to drop it.
      var dims = DIMS.map(function (d) {
        if (o._fixed && d in o._fixed) return null;
        if (o[d] != null) return { d: d, on: valueText(d, o[d], F) };
        var n = (fc[d] || []).filter(function (x) { return d !== 'cause' || x.value; }).length;
        return n < (d === 'cause' ? 1 : 2) ? null : { d: d, n: n };
      }).filter(Boolean);
      var flags = FLAGS.filter(function (x) { return o[x]; });
      // Of what does not come along, and of those that are off and whose new VMs stay off: offered only where there is such a machine.
      var some = function (x) { return o[x] || o._fixed && x in o._fixed ? 0 : (fc[x] || []).reduce(function (a, y) { return y.value === 'yes' ? y.count : a; }, 0); };
      var behind = some('attached'), leftOff = some('left_off'), otherNet = some('other_network'), inUse = some('address_taken'), decide = some('to_decide');
      swap(v, 'filters', v.filters, JSON.stringify([dims, F.open, flags.map(function (x) { return x + o[x]; }), behind, leftOff, otherNet, inUse, decide, !!A.moreFilters]), function () {
        var only = function (x, n, key, says) {
          return n ? el('button', { type: 'button', class: 'fl-dim', 'data-filter-only': x, 'data-filter-behind': x === 'attached' ? String(n) : null, key: key, on: { click: function () { var q = {}; q[x] = 'yes'; turn(q); } } }, says, el('span', { class: 'chip-n' }, String(n))) : [];
        };
        var chosen = function (d, what, says) {
          return el('span', { class: 'fl-on', 'data-filter-on': d }, says,
            el('button', { type: 'button', class: 'fl-x', 'aria-label': t('fl.drop', { what: what }), key: 'fl-x-' + d, on: { click: function () { var n = {}; n[d] = undefined; turn(n); } } }, icon('x')));
        };
        var dim = function (x) {
          var d = x.d, name = t('fl.dim.' + d);
          return x.on != null ? chosen(d, name, [el('span', { class: 'muted small' }, name + ':'), ' ', el('strong', null, x.on)])
            : el('button', { type: 'button', class: 'fl-dim' + (F.open === d ? ' is-open' : ''), 'aria-expanded': F.open === d ? 'true' : 'false', 'data-filter-dim': d, key: 'fl-dim-' + d,
              on: { click: function () { var N = A.fleet; N.open = N.open === d ? '' : d; drawFrame(N); } } }, name, el('span', { class: 'chip-n' }, String(x.n)), icon('next', 'fl-chev'));
        };
        // In sight: what is set, and what a list is narrowed by every day. The others behind one button, unless it is one alone.
        var near = function (x) { return x.on != null || DAILY.indexOf(x.d) >= 0; }, far = dims.filter(function (x) { return !near(x); });
        var rest = far.map(dim).concat(only('to_decide', decide, 'fl-to-decide', t('fl.toDecide')), only('attached', behind, 'fl-behind', t('see.filter')), only('left_off', leftOff, 'fl-left-off', t('fl.leftOff')), only('other_network', otherNet, 'fl-other-net', t('fl.otherNet')), only('address_taken', inUse, 'fl-addr-taken', t('fl.addrTaken')));
        var fold = rest.length > 1, open = !fold || !!A.moreFilters || far.some(function (x) { return x.d === F.open; });
        return dims.filter(near).map(dim).concat(flags.map(function (x) { var says = t('fl.flag.' + x + '.' + o[x]); return chosen(x, says, el('strong', null, says)); }),
          el('span', { class: 'fl-rest', hidden: !open }, rest),
          fold ? el('button', { type: 'button', class: 'fl-dim', 'aria-expanded': open ? 'true' : 'false', 'data-filter-more': String(rest.length), key: 'fl-dims-more', on: { click: function () {
            var N = A.fleet; A.moreFilters = !open; if (open && far.some(function (x) { return x.d === N.open; })) N.open = ''; drawFrame(N);
          } } }, t(open ? 'fl.fewerFilters' : 'fl.moreFilters')) : []);
      });
      // Not drawn anew while it is open: a name may be half typed in it.
      swap(v, 'picker', v.picker, F.open && F.open + ' ' + F.key, function () { return F.open ? picker(F, F.open) : null; });
      swap(v, 'by', v.byBox, o.by && JSON.stringify([o.by, F.byAll, fc[o.by]]), function () { return o.by ? byPanel(F, o.by) : null; });
      // The count, and every machine that matches chosen at once.
      if (F.total != null || F.err || !v.sigs.count) swap(v, 'count', v.count, JSON.stringify([F.total, all, F.all, F.err && F.err.message, F.sel.all]), function () {
        // Shown while something narrows the list: the number of all of them stands at the first chip, and that nothing matches in the list.
        var of = o._fixed && F.facets ? all : F.all;
        return [F.err ? U.problem(t('err.generic'), F.err.message) : null,
          el('p', { class: 'muted small table-count' + (F.total === 0 || F.total === of ? ' sr-only' : ''), role: 'status', 'data-total': F.total == null ? '' : String(F.total) },
            F.total == null ? t('fl.loading') : t('table.count', { shown: F.total, total: of })),
          F.total > 1 && !F.sel.all ? button(tn('table.pickMatching', F.total, { n: F.total }), { variant: 'quiet', size: 'sm', key: 'fl-pick-matching', cls: 'pick-matching-btn', onClick: function () { pickAllMatching(A.fleet); } }) : null];
      });
      if (F.total != null) {
        v.wrap.setAttribute('data-rows', String(F.total));
        v.table.setAttribute('aria-rowcount', String(F.total + 1));
        if (F.total === 0) { if (!v.tbody.querySelector('.empty')) put(v.tbody, el('tr', null, el('td', { colspan: '5' }, U.empty('search', t('table.noneTitle'), t('table.noneText'), [U.linkButton(t('fl.showAll'), toHash({ group: [], _base: o._base, _fixed: o._fixed }), { variant: 'secondary' })])))); }
        else drawRows(F, true);
      }
      drawBulk(F);
    }
    // drawRows: the rows in view. A row that shows the same as before stays
    // the same node: a press on it, the focus and marked text survive.
    function drawRows(F, force) {
      var v = F.view, body = v.tbody;
      if (!F.total) return;
      var top = winTop(F), end = winEnd(F);
      if (!force && v.drawn === top + '-' + end) return;
      v.drawn = top + '-' + end;
      var have = {}, want = [], need = {}, i;
      for (i = 0; i < body.childNodes.length; i++) if (body.childNodes[i].__id) have[body.childNodes[i].__id] = body.childNodes[i];
      var keep = function (id, sig, build) {
        var n = have[id];
        if (!n || n.__sig !== sig) { n = build(); n.__id = id; n.__sig = sig; }
        want.push(n);
        return n;
      };
      var spacer = function (id, n) {
        keep(id, String(n), function () { var td = el('td', { colspan: '5' }); td.style.setProperty('height', (n * ROW_H) + 'px'); return el('tr', { class: 'vt-spacer', 'aria-hidden': 'true' }, td); });
      };
      if (top) spacer('top', top);
      v.gaps = 0;
      for (i = top; i < end; i++) {
        var pg = Math.floor(i / PAGE) + 1, rows = F.pages[pg], row = rows && rows[i % PAGE];
        if (!rows) need[pg] = 1;
        if (!row) v.gaps++;
        var tr = row ? rowNode(F, row, keep) : keep('gap ' + i, '', function () { return el('tr', { class: 'fl-loading' }, el('td', { colspan: '5' }, el('span', { class: 'small muted' }, t('load.rows') + '…'))); });
        tr.setAttribute('aria-rowindex', String(i + 2));
      }
      if (end < F.total) spacer('end', F.total - end);
      var a = doc.activeElement, fk = a && body.contains(a) && a.getAttribute ? a.getAttribute('data-key') : null;
      for (i = body.childNodes.length - 1; i >= 0; i--) if (want.indexOf(body.childNodes[i]) < 0) body.removeChild(body.childNodes[i]);
      want.forEach(function (n, k) { if (body.childNodes[k] !== n) body.insertBefore(n, body.childNodes[k] || null); });
      if (fk && !body.contains(a)) refocus(body, fk);
      body.setAttribute('data-window', top + '-' + end);
      Object.keys(need).forEach(function (p) { fetchPage(F, +p, false); });
      v.pickAll.checked = !!F.sel.all;
      v.pickAll.indeterminate = !F.sel.all && Object.keys(F.sel.ids).length > 0;
    }
    function originLine(r) {
      var bits = [r.site === 'local' ? t('fl.siteLocal') : r.site, r.cluster, r.host && r.host !== r.connection ? r.host : '', r.folder].filter(Boolean);
      if (!bits.length && r.connection) bits.push(r.connection);
      return bits.join(' · ');
    }
    // shortCell: said on a row only when it is something to plan for: the
    // cutover will read the whole disk (why in its title), or a record was
    // caught wrong and is not repaired yet. The usual case (the cutover
    // copies only what changed) is not repeated on every row; the machine
    // page says it with the copies.
    function shortCell(sc) {
      if (!sc) return null;
      if (sc.missed > 0) return el('div', { class: 'cell-sub warn-text', 'data-short': 'missed' }, icon('alert'), ' ', t('sc.row.missed'));
      if (sc.short) return null;
      return el('div', { class: 'cell-sub muted', 'data-short': 'no', title: C.managerText(sc.why) }, t('sc.row.long'));
    }
    // seeCell: what of a machine does not come along and is seen to before its cutover, in short words; its page names it.
    function seeCell(r) {
      if (!(r.attached || []).length) return null;
      var says = t('see.row', { what: r.attached.map(function (k) { return HC.hasText('see.k.' + k) ? t('see.k.' + k) : k; }).join(', ') });
      return el('div', { class: 'cell-sub', 'data-see': r.attached.join(','), title: says }, says);
    }
    // noteText: what the manager notes of a machine that is cut over, in the reader's words.
    function noteText(s) { return /^started without the hand-over to SCP: not yet in tenant /.test(s) ? t('ho.anywayNote') : C.managerText(s); }
    // rowNode: the row of a machine, with the choice as it is now.
    function rowNode(F, r, keep) {
      var ago = r.last_pass ? t('fl.lastCopy', { ago: C.ago(r.last_pass, Date.now()) }) : t('fl.noCopy'), dest = r.into || (r.destination ? K.destLabel(r.destination) : '—');
      var tr = keep(r.id, [JSON.stringify(r), causeText(r.cause, F.texts), dest].join('\u0002'), function () { return rowFor(F, r, ago, dest); });
      if (tr.__ago && tr.__ago.textContent !== ago) tr.__ago.textContent = ago; // time goes on; the row is the same
      var picked = !!(F.sel.all || F.sel.ids[r.id]);
      tr.classList.toggle('is-picked', picked);
      tr.__pick.checked = picked; tr.__pick.disabled = !!F.sel.all || r.kind !== 'job';
      return tr;
    }
    function rowFor(F, r, ago, dest) {
      var agoEl = el('span', { class: 'small muted' }, ago);
      var cb = el('input', { type: 'checkbox', 'data-pick': r.id, key: 'fl-pick-' + r.id, 'aria-label': t('bulk.pick', { name: r.name }) });
      cb.addEventListener('change', function () {
        var N = A.fleet, S = N.sel;
        if (cb.checked) { S.ids[r.id] = 1; S.names[r.id] = r.name; (S.st || (S.st = {}))[r.id] = rowState(r); } else { delete S.ids[r.id]; delete S.names[r.id]; if (S.st) delete S.st[r.id]; }
        drawBulk(N); drawRows(N, true);
      });
      var tone = r.paused ? 'warn' : GROUP_TONE[r.group] || 'neutral';
      var ordered = r.cutover_ordered && r.cutover_waits, moving = r.group === 'moving' && r.percent > 0, plannedAt = r.cutover_plan && r.plan !== 'missed' && r.group !== 'done';
      var tr = el('tr', { class: r.group === 'problem' ? 'is-bad' : '', 'data-row': r.id },
        el('td', { class: 'cell-pick' }, cb),
        el('td', { class: 'cell-name' }, el('a', { class: 'row-name', title: r.name, href: r.kind === 'source' ? '#/setup/' + enc(r.id) : '#/machine/' + enc(r.id) }, r.name),
          el('div', { class: 'cell-sub', 'data-origin': '1' }, r.origin_gone ? el('span', { class: 'warn-text' }, t('fl.gone', { where: r.connection || r.site })) : originLine(r) || r.os), seeCell(r)),
        el('td', null, U.badge(r.check === 'look' || r.not_adapted && r.not_adapted !== 'asked' ? 'warn' : tone, withCheck(r, r.paused ? t('status.paused') : r.cause === 'plan-held' ? t('status.plan-held') : ordered && (r.status === 'synced' || r.status === 'ready' || r.status === 'queued') ? t('status.cutWaits') : r.status === 'synced' && plannedAt ? t('status.planned') : r.status === 'done' ? C.doneWord(r.not_adapted, r.in_scp, K.ownVM(r.destination)) : C.statusWord(waitsAs(r) || r.status, r))),
          r.cause && !badgeSays(r) ? el('div', { class: 'cell-sub', title: r.why ? causeText(r.cause, F.texts) + '\n' + C.toReader(r.detail || r.why) : causeText(r.cause, F.texts), 'data-why': r.why ? '1' : null }, whyText(r, F))
            : r.to_decide ? el('div', { class: 'cell-sub', 'data-to-decide': '1' }, el('span', { class: 'warn-text' }, t('fl.flag.to_decide.yes')))
            : r.cutover_waits ? el('div', { class: 'cell-sub calm-line', 'data-cut-waits': '1' }, icon('clock'), ' ', t('fl.cutWaits', { why: C.toReader(r.cutover_waits) }))
            : r.queue_pos ? el('div', { class: 'cell-sub calm-line', 'data-queue-pos': String(r.queue_pos) }, icon('clock'), ' ', t('fl.inLine', { pos: r.queue_pos, len: r.queue_len || r.queue_pos, what: HC.appInternals.waitsFor(r).what }))
            : C.afterHours(r) ? el('div', { class: 'cell-sub calm-line', 'data-row-hours': r.queue_until }, icon('clock'), ' ', C.hoursLine(r))
            : plannedAt ? el('div', { class: 'cell-sub calm-line', 'data-row-plan': r.cutover_plan }, icon('clock'), ' ', t('fl.plannedFor', { at: C.when(r.cutover_plan, Date.now()) }))
            : C.calmKind(r.detail) ? el('div', { class: 'cell-sub calm-line', 'data-calm': C.calmKind(r.detail), title: C.toReader(r.detail) }, icon('clock'), ' ', C.toReader(r.detail)) : null,
          r.note ? el('div', { class: 'cell-sub calm-note', 'data-note': '1' }, noteText(r.note)) : null,
          r.actions && r.actions.length && (!K.canAct || K.canAct()) ? el('div', { class: 'row-acts' }, r.actions.map(function (a) {
            return button(t('fl.act.' + a), { variant: 'quiet', size: 'sm', key: 'fl-row-' + a + '-' + r.id, onClick: function () { var N = A.fleet; N.sel = { ids: {}, names: {}, all: false }; N.sel.ids[r.id] = 1; N.sel.names[r.id] = r.name; drawBulk(N); return askAct(N, a); } });
          })) : null),
        el('td', { class: 'cell-progress' }, moving ? [U.progress(r.percent, t('prog.aria', { name: r.name })), el('span', { class: 'small muted' }, r.percent + '%' + (r.left_s ? ' · ' + t('fl.left', { left: C.duration(r.left_s) }) : '')),
          HC.times.short(r.speed_now) ? el('div', { class: 'cell-sub calm-line', 'data-row-speed': r.speed_now.do }, icon('clock'), ' ', HC.times.short(r.speed_now)) : null]
          : agoEl, shortCell(r.short_cutover)),
        el('td', { class: 'cell-dest', 'data-into': r.into ? '1' : null }, dest));
      tr.__pick = cb; tr.__ago = agoEl.parentNode ? agoEl : null;
      return tr;
    }
    // The values of one filter: a search, the 100 with most machines.
    function picker(F, d) {
      var list = ((F.facets || {})[d] || []).filter(function (x) { return d !== 'cause' || x.value; });
      var form = { q: '' }, body = el('div', { class: 'fl-pick-list', role: 'listbox', 'aria-label': t('fl.dim.' + d) });
      var draw = function () {
        var q = form.q.trim().toLowerCase();
        var m = list.filter(function (x) { return !q || valueText(d, x.value, F).toLowerCase().indexOf(q) >= 0; });
        clear(body);
        m.slice(0, 100).forEach(function (x) {
          body.appendChild(el('button', { type: 'button', class: 'fl-pick-item', role: 'option', 'data-value': x.value, key: 'fl-v-' + d + '-' + x.value,
            on: { click: function () { var n = {}; n[d] = x.value; A.fleet.open = ''; turn(n); } } },
            el('span', { class: 'grow' }, valueText(d, x.value, F)), el('span', { class: 'count' }, String(x.count))));
        });
        if (m.length > 100) body.appendChild(el('p', { class: 'muted small' }, t('fl.more', { n: m.length - 100 })));
        if (!m.length) body.appendChild(el('p', { class: 'muted small' }, t('fl.noneMatch')));
      };
      var s = U.input(form, 'q', { type: 'search', placeholder: t('fl.findIn', { what: t('fl.dim.' + d) }), key: 'fl-pq-' + d, onInput: draw });
      s.setAttribute('aria-label', t('fl.findIn', { what: t('fl.dim.' + d) }));
      draw();
      return el('div', { class: 'fl-picker', 'data-picker': d }, list.length > 8 ? el('div', { class: 'search' }, icon('search'), s) : null, body);
    }
    // Group by: the values of one dimension with their counts, each a way in.
    function byPanel(F, d) {
      var list = ((F.facets || {})[d] || []).filter(function (x) { return x.count; });
      if (!list.length) return null;
      var shown = F.byAll ? list : list.slice(0, 12);
      return el('div', { class: 'fl-by', 'data-by': d }, el('p', { class: 'small field-label' }, t('fl.byTitle', { what: t('fl.dim.' + d) })),
        el('ul', { class: 'fl-by-list' }, shown.map(function (x) {
          var n = Object.assign({}, F.o); n[d] = x.value; n.by = '';
          return el('li', null, el('a', { href: toHash(n), 'data-by-value': x.value }, el('span', { class: 'grow' }, valueText(d, x.value, F)), el('span', { class: 'count' }, String(x.count))));
        })),
        list.length > shown.length ? button(t('fl.byAll', { n: list.length }), { variant: 'quiet', size: 'sm', key: 'fl-by-all', onClick: function () { A.fleet.byAll = true; drawFrame(A.fleet); } }) : null);
    }

    // ------------------------------------------------------ act on many
    function pickAllMatching(F) { if (F.total == null) return; F.sel = { ids: {}, names: {}, all: true, expect: F.total }; drawFrame(F); }
    function clearSel(F) { F.sel = { ids: {}, names: {}, all: false }; drawFrame(F); }
    function selCount(F) { return F.sel.all ? F.sel.expect : Object.keys(F.sel.ids).length; }
    var VERIFY = ['verify', 'check', 'secondary'];
    var ACTS = [['start', 'refresh', 'primary'], ['pause', 'pause', 'secondary'], ['resume', 'play', 'secondary'], ['stop', 'x', 'secondary'], ['plan-cutover', 'clock', 'secondary'], VERIFY, ['set-wave', 'wave', 'secondary'], ['set-target', 'arrow', 'secondary'], ['settings', 'gear', 'secondary'], ['source-after', 'power', 'secondary'], ['old-off', 'power', 'secondary'], ['remove', 'trash', 'quiet-danger']];
    // Change settings of many: every one starts at "leave as it is", so only
    // what a person chooses is sent, and each machine keeps the rest.
    var SET3 = [['freeze', 'detail.freeze'], ['start_destination', 'setup.start'], ['remove_agent', 'setup.removeAgent'], ['keep_mac', 'setup.keepMac'], ['keep_uuid', 'setup.keepUuid', 'jobs.hardware-id'], ['virtio', 'setup.virtio', 'settings.virtio']];
    function settingsBody(S) {
      var three = function (k) { return U.select(S, k, [['', t('fl.set.leave')], ['yes', t('common.yes')], ['no', t('common.no')]], { key: 'fl-set-' + k }); };
      return el('div', { class: 'stack', 'data-bulk-settings': '1' },
        K.times.control(S.times, { key: 'fl-set-times', leave: true, one: true, over: K.times.setFor() }),
        U.field(t('setup.path'), U.select(S, 'path', [['', t('fl.set.leave')], ['auto', t('path.auto')], ['direct', t('path.direct')], ['relay', t('path.relay')]], { key: 'fl-set-path' })),
        SET3.filter(function (x) { return !x[2] || (K.feat && K.feat(x[2])); }).map(function (x) { return U.field(t(x[1]), three(x[0])); }));
    }
    // What the dialog's choices are as the manager takes them; null when
    // something is missing (said where it is), {} when nothing was chosen.
    function settingsOf(S) {
      var out = {}, T = K.times.ready(S.times);
      if (!T) return null;
      if (S.times.mode !== 'leave') out.times = T.times;
      if (S.path) out.path = S.path;
      SET3.forEach(function (x) { var v = S[x[0]]; if (!v) return; if (x[0] === 'remove_agent') out.keep_agent = v === 'no'; else out[x[0]] = v === 'yes'; });
      return out;
    }
    // Hand over again (H): offered on machines cut over but not yet in their tenant.
    var HANDOVER = ['handover', 'refresh', 'primary'], ANYWAY = ['start-anyway', 'play', 'secondary'];
    // First copies that wait for a word on the clock of their host: look again, or copy anyway.
    var AGAIN = ['start', 'refresh', 'primary'], CLOCK = ['accept-clock', 'clock', 'secondary'];
    // Apply the mapping rules again: offered where the list has machines that
    // rules placed (the list's own counts: an operator may not read the rules),
    // after "Change where they go".
    var APPLY = ['apply-rules', 'refresh', 'secondary'];
    function actsNow(F) {
      var acts = K.feat && K.feat('jobs.old-off') ? ACTS : ACTS.filter(function (a) { return a[0] !== 'old-off'; });
      if (!(K.feat && K.feat('machines.apply-rules')) || !((F.facets || {}).rule || []).some(function (x) { return x.value; })) return acts;
      var out = [];
      acts.forEach(function (a) { out.push(a); if (a[0] === 'set-target') out.push(APPLY); });
      return out;
    }
    // rowState: what the bar needs to know of a chosen row.
    function rowState(r) { return { p: !!r.paused, y: r.group === 'ready', d: r.group === 'done', m: r.group === 'moving', w: !!(r.cutover_waits || r.retry_at), o: !!r.old_off, u: r.check !== 'checked' && r.check !== 'off' && !(r.check === 'look' && /^the source /.test(r.why || '')), l: r.check === 'off' }; }
    // barPlan: which actions the bar shows and which wait behind "More".
    // With rows ticked, only what at least one of them can take; with
    // "all that match" chosen the rows are not known, so nothing is hidden.
    function barPlan(F) {
      var acts = actsNow(F), by = {};
      acts.forEach(function (a) { by[a[0]] = a; });
      var known = !F.sel.all && F.sel.st, ids = Object.keys(F.sel.ids), st = F.sel.st || {};
      // The filter for the source after the cutover shows only machines that are cut over.
      var rows = known ? ids.map(function (id) { return st[id]; }) : F.o.old ? [{ d: true, o: F.o.old === 'on' || F.o.old === 'net-off' }] : null;
      var some = function (fn) { return !rows || rows.some(function (x) { return !x || fn(x); }); };
      var every = function (fn) { return !!rows && rows.length > 0 && rows.every(function (x) { return !!x && fn(x); }); };
      var can = {
        start: some(function (x) { return !x.d && !x.m && !x.p; }), pause: some(function (x) { return !x.p && !x.d; }), resume: some(function (x) { return x.p; }), stop: some(function (x) { return x.m || x.w; }),
        'plan-cutover': some(function (x) { return !x.d; }), verify: some(function (x) { return !x.d; }), 'set-wave': true, 'set-target': some(function (x) { return !x.d; }),
        'apply-rules': some(function (x) { return !x.d; }), settings: some(function (x) { return !x.d; }), 'source-after': some(function (x) { return !x.d; }), 'old-off': some(function (x) { return x.o; }), remove: true
      };
      // The one that fits the state leads: Resume when all chosen are paused, the cutover's plan when all are in sync.
      var synced = every(function (x) { return x.y; }) || !rows && F.o.group.length === 1 && F.o.group[0] === 'ready';
      var lead = every(function (x) { return x.p; }) ? 'resume' : synced ? 'plan-cutover' : can.start ? 'start' : can.resume ? 'resume' : '';
      // Where all are cut over, their sources are what is left to do.
      var shown = [lead, synced ? 'start' : 'plan-cutover', 'set-target', lead ? '' : 'old-off'].filter(function (k) { return k && by[k] && can[k]; });
      var rest = acts.filter(function (a) { return a[0] !== 'remove' && shown.indexOf(a[0]) < 0 && can[a[0]]; }).map(function (a) { return a[0]; });
      return { by: by, lead: lead, shown: shown, rest: rest };
    }
    function drawBulk(F) {
      var v = F.view, n = selCount(F);
      var said = n ? (F.sel.all ? tn('fl.chosenAll', n, { n: n }) : tn('bulk.chosen', n, { n: n })) : t('bulk.none');
      if (v.live && v.live.textContent !== said && (n || v.live.textContent)) v.live.textContent = said;
      // The bar is drawn anew only when it would show something else: its
      // open menu and the focus on a button of it survive a refresh.
      var pl = barPlan(F), sig = n ? JSON.stringify([said, !!F.sel.all, F.o.cause, pl.lead, pl.shown, pl.rest]) : '';
      if (v.sigs.bulk === sig) return;
      v.sigs.bulk = sig;
      var had = !!v.bulk.querySelector('.bulk-bar'), a = doc.activeElement, fk = a && v.bulk.contains(a) && a.getAttribute ? a.getAttribute('data-key') : null;
      var keep = function (node) { clear(v.bulk); if (v.live) v.bulk.appendChild(v.live); if (node) { if (!had) node.classList.add('is-new'); v.bulk.appendChild(node); } };
      if (!n) { keep(null); return; }
      // An account that may only look: no buttons that would be refused.
      if (K.canAct && !K.canAct()) { keep(el('div', { class: 'bulk-bar fl-bulk', role: 'status', 'data-bulk': String(n), 'data-bulk-readonly': '1' }, el('strong', { class: 'bulk-n' }, tn('bulk.chosen', n, { n: n })), el('span', { class: 'muted small' }, t('acct.lookOnly')), button(t('bulk.clear'), { variant: 'quiet', size: 'sm', key: 'fl-clear', onClick: function () { clearSel(A.fleet); } }))); return; }
      keep(el('div', { class: 'bulk-bar fl-bulk', role: 'region', 'aria-keyshortcuts': 'Escape', 'aria-label': t('bulk.title'), 'data-bulk': String(n), 'data-bulk-mode': F.sel.all ? 'filter' : 'ids' },
        el('strong', { class: 'bulk-n' }, F.sel.all ? tn('fl.chosenAll', n, { n: n }) : tn('bulk.chosen', n, { n: n })),
        barButtons(F, pl),
        button(t('bulk.clear'), { variant: 'quiet', size: 'sm', key: 'fl-clear', onClick: function () { clearSel(A.fleet); } })));
      refocus(v.bulk, fk);
    }
    // barButtons: at most three in sight (the one that fits, the cutover
    // plan, where they go), the rest behind "More", Remove apart from them.
    function barButtons(F, pl) {
      var one = function (a, variant) { return button(t('fl.act.' + a[0]), { variant: variant || a[2], size: 'sm', icon: a[1], key: 'fl-act-' + a[0], onClick: function () { return askAct(A.fleet, a[0]); } }); };
      if (F.o.cause && /^handover:/.test(F.o.cause)) return [HANDOVER, ANYWAY].map(function (a) { return one(a); });
      if (F.o.cause === 'failed:source.clock') return [AGAIN, CLOCK].map(function (a) { return one(a); });
      return [pl.shown.map(function (k) { return one(pl.by[k], k === pl.lead ? 'primary' : 'secondary'); }),
        pl.rest.length ? U.more(t('bulk.more'), pl.rest.map(function (k) { return one(pl.by[k], 'quiet'); }), { key: 'fl-more', up: true }) : null,
        el('span', { class: 'bulk-sep', 'aria-hidden': 'true' }),
        one(pl.by.remove, 'quiet-danger')];
    }
    // askAct: says what happens to how many, asks what is needed, sends it.
    function askAct(F, action) {
      var n = selCount(F), form = { at: '', after: '', wave: '', nw: {}, withVm: false }, body = null;
      // The same choice as on one machine's page, never ticked for you.
      if (action === 'remove' && K.feat && K.feat('act.remove-with-vm')) body = el('div', { 'data-bulk-with-vm': '1' }, U.checkbox(form, 'withVm', t('fl.removeWithVm'), t('fl.removeWithVmHint'), { key: 'fl-with-vm' }));
      // No default here either: "in no wave" takes them out of theirs.
      if (action === 'set-wave') { form.wave = '?'; body = K.waves.pickField(form, { key: 'fl-wave', none: true, ask: true }); }
      if (action === 'set-target') {
        form.tgt = K.scp.newTarget('');
        body = el('div', null, K.scp.targetPart(form.tgt, { key: 'fl-tg' }));
      }
      if (action === 'plan-cutover') {
        var at = U.input(form, 'at', { type: 'datetime-local', key: 'fl-at' });
        body = el('div', null, K.hereNote(function (w) { return !F.sel.all && !!F.sel.ids[w.job]; }), U.field(t('fl.planAt'), at, { hint: t('fl.planHint') }));
      }
      if (action === 'old-off') {
        // Those whose new VM nobody and nothing has looked at yet.
        var un = F.sel.all || !F.sel.st ? (((F.facets || {}).unchecked || []).filter(function (x) { return x.value === 'yes'; })[0] || {}).count || 0
          : Object.keys(F.sel.ids).filter(function (id) { return (F.sel.st[id] || {}).u; }).length;
        // (Of those in the filter the ones not cut over yet count as well: they have no old machine to shut down.)
        var lo = F.sel.all || !F.sel.st ? 0 : Object.keys(F.sel.ids).filter(function (id) { return (F.sel.st[id] || {}).l; }).length;
        if (un || lo) body = el('div', null, un ? el('p', { class: 'small', 'data-old-unchecked': String(un) }, icon('alert'), ' ', tn('fl.oldUnchecked', un, { n: un })) : null,
          lo ? el('p', { class: 'small', 'data-old-left-off': String(lo) }, icon('alert'), ' ', tn('fl.oldLeftOff', lo, { n: lo })) : null);
      }
      if (action === 'settings') { form.set = { path: '', times: HC.times.draft(null, true) }; SET3.forEach(function (x) { form.set[x[0]] = ''; }); body = settingsBody(form.set); }
      if (action === 'source-after') {
        // No default: "leave it as it is" is never changed unless chosen.
        body = el('div', null, U.radios(form, 'after', [['keep', t('after.keep')], ['disconnect', t('after.disconnect')], ['shutdown', t('after.shutdown')]], { key: 'fl-after' }));
      }
      return U.dialog({ title: tn('fl.ask.' + action, n, { n: n }), intro: t('fl.askIntro.' + action), body: body, danger: action === 'remove',
        // The warning sign is for what takes something away or touches the source; routine ones carry their own icon.
        icon: action === 'remove' || action === 'source-after' || action === 'old-off' ? 'alert' : ({ 'plan-cutover': 'clock', 'set-wave': 'wave', 'set-target': 'arrow', settings: 'gear', pause: 'pause', resume: 'play', stop: 'x', verify: 'check', start: 'refresh', 'accept-clock': 'clock' })[action] || 'info',
        confirm: tn('fl.do.' + action, n, { n: n }), typed: action === 'remove' && n > 1 ? String(n) : null,
        validate: function () {
          if (action === 'plan-cutover' && !form.at) return t('fl.planNeeded');
          if (action === 'plan-cutover' && !(Date.parse(form.at) > Date.now())) return t('plan.past');
          if (action === 'source-after' && !form.after) return t('fl.afterNeeded');
          if (action === 'settings') { var so = settingsOf(form.set); if (!so) return true; if (!Object.keys(so).length) return t('fl.set.none'); }
          if (action === 'set-wave') return K.waves.pickMissing(form);
          if (action === 'set-target') return K.scp.missing(form.tgt);
          return '';
        } }).then(function (ok) {
        if (!ok) return;
        var arg = action === 'plan-cutover' ? new Date(form.at).toISOString() : action === 'source-after' ? form.after : action === 'remove' && form.withVm ? 'with-vm' : undefined;
        // The target as JSON (docs: "set-target, arg: the target as JSON").
        // set-target: an object (round 5, act.target-object); older managers took it as JSON text.
        if (action === 'set-target') arg = K.feat && K.feat('act.target-object') ? K.scp.targetOf(form.tgt) : JSON.stringify(K.scp.targetOf(form.tgt));
        // settings: what changes, as an object (or its JSON text for an older manager).
        if (action === 'settings') arg = K.feat && K.feat('act.target-object') ? settingsOf(form.set) : JSON.stringify(settingsOf(form.set));
        if (action === 'set-wave') return K.waves.pickResolve(form).then(function (w) { return w == null ? null : sendAct(F, action, w); });
        return sendAct(F, action, arg);
      });
    }
    function sendAct(F, action, arg) {
      var body = { action: action };
      if (arg !== undefined) body.arg = arg;
      if (F.sel.all) { body.filter = filterOf(F.o); body.expect = F.sel.expect; } else body.ids = Object.keys(F.sel.ids);
      return K.api('/api/machines/act', { method: 'POST', body: body }).then(function (r) {
        // Removed machines leave what the console keeps (their pages).
        if (action === 'remove' && r && K.dropJob) (r.done || []).forEach(function (x) { K.dropJob(x.id); });
        F.result = r; clearSel(F); drawResult(F); refreshSoon();
        // A slow action (handover) is an operation: its progress until done.
        if (r && r.id && r.state && r.state !== 'done') followOp(F, r.id);
      }, function (e) {
        if (e.status !== 409 || !F.sel.all) { K.failToast(e, 'err.action'); return; }
        // The list changed under the person: say how many match now, ask again.
        return K.api(apiQuery(F.o, { page: 1, page_size: 1, facets: '0' })).then(function (r) {
          return U.dialog({ title: t('fl.changed.title'), intro: tn('fl.changed.text', r.total, { n: r.total, was: F.sel.expect }), icon: 'refresh', confirm: tn('fl.do.' + action, r.total, { n: r.total }) }).then(function (ok) {
            if (!ok) return;
            F.sel.expect = r.total;
            return sendAct(F, action, arg);
          });
        });
      });
    }
    function followOp(F, id) {
      root.setTimeout(function () {
        if (A.fleet !== F) return;
        // ?since=<cursor>: only what was added (round 9), merged here.
        var prev = F.result && F.result.id === id && F.result.cursor ? F.result : null;
        K.api('/api/machines/act/' + enc(id) + (prev ? '?since=' + enc(prev.cursor) : '')).then(function (r) {
          if (A.fleet !== F) return;
          F.result = mergeOp(prev, r); drawResult(F);
          // Removed machines leave what the console keeps (their pages).
          if (r.action === 'remove' && K.dropJob) (r.done || []).forEach(function (x) { K.dropJob(x.id); });
          if (r.state !== 'done') followOp(F, id); else refreshSoon();
        }, function () { /* the operation is gone (a restart): the rows say the rest */ });
      }, 2000);
    }
    function mergeOp(prev, r) {
      if (!prev || !r || !r.changed_only) return r;
      var x = Object.assign({}, r);
      x.done = (prev.done || []).concat(r.done || []);
      x.refused = (prev.refused || []).concat(r.refused || []);
      if (r.done_count != null && x.done.length !== r.done_count || r.refused_count != null && x.refused.length !== r.refused_count) x.cursor = ''; // out of step: the whole list next time
      delete x.changed_only;
      return x;
    }
    function refreshSoon() { var F = A.fleet; if (F) { F.lastRefresh = F.countDue = 0; refresh(); } }
    // stopSaid: what a stop of many took back besides the copies that ran, the
    // planned cutovers that stay, and how many machines had nothing to stop.
    function stopSaid(done, same) {
      var n = function (fn) { return done.filter(fn).length; }, said = [];
      [['cut', n(function (x) { return (x.took_back || []).indexOf('cutover') >= 0; })], ['plan', n(function (x) { return x.plan_stays; })], ['same', same]]
        .forEach(function (k) { if (k[1]) said.push(tn('fl.stopRes.' + k[0], k[1], { n: k[1] })); });
      return said.length ? el('p', { class: 'small', 'data-stop-said': '1' }, said.join(' ')) : null;
    }
    // The answer: what was done, and each refusal with the manager's reason.
    function drawResult(F) {
      var v = F.view, r = F.result;
      if (!v || !r) return;
      // same: those that needed nothing. The line below counts them, and the first one does not.
      var is = r.done || [], same = { stop: 1, 'old-off': 1, 'apply-rules': 1 }[r.action] ? is.filter(function (x) { return x.note === 'unchanged'; }).length : 0;
      var refused = r.refused || [], done = is.length - same, runs = r.state && r.state !== 'done', now = (r.running || []).length;
      var close = button(t('common.close'), { variant: 'quiet', size: 'sm', key: 'fl-res-close', onClick: function () { F.result = null; clear(v.result); } });
      put(v.result, el('div', { class: 'fl-result callout tone-' + (refused.length ? 'warn' : 'ok'), role: 'status', 'data-act-result': r.action }, el('div', { class: 'callout-body' },
        el('p', null, el('strong', null, t('fl.act.' + r.action).replace(/…$/, '')), same && !done && !refused.length ? null : ': ', runs ? t('fl.res.runs', { done: done, n: r.matched }) : refused.length ? t('fl.res.line', { done: done, refused: refused.length }) : done || !same ? tn('bulk.done', done, { n: done }) : null),
        // apply-rules: how many of those the rules place where they are already.
        r.action === 'apply-rules' && same ? el('p', { class: 'small', 'data-rules-unchanged': String(same) }, tn('fl.rulesRes', same, { n: same })) : null,
        r.action === 'stop' ? stopSaid(is, same) : null,
        r.action === 'old-off' && same ? el('p', { class: 'small', 'data-old-said': String(same) }, tn('fl.oldRes.same', same, { n: same })) : null,
        runs ? el('p', { class: 'small', 'data-op-progress': r.state }, el('span', { class: 'spinner', 'aria-hidden': 'true' }), ' ', now ? tn('fl.res.now', now, { n: now }) : '') : null,
        refused.length ? U.refusals(refused) : null), close));
    }

    // ------------------------------------------------------------- Today
    function loadSummary() {
      if (A.sumLoading) return A.sumLoading;
      var of = A.changes;
      A.sumLoading = K.api('/api/summary').then(function (s) { A.sumLoading = null; A.sumOf = of; A.sumAt = Date.now(); (s.problems || []).forEach(function (p) { if (p.words && p.cause) WORDS[p.cause] = p.words; }); var a = JSON.stringify(A.summary), b = JSON.stringify(Object.assign({}, s, { built_at: '', took_ms: 0 })); A.summary = s; if (b !== A.sumSig) { A.sumSig = b; if (a) K.onSummary(s); else K.requestRender(); } return s; },
        function (e) {
          A.sumLoading = null;
          // A manager without /api/summary: the same counts from the state.
          // Offline before the first summary: the counts of the last state.
          if (e && e.status === 404) A.sumLocal = true;
          if (A.M && (A.sumLocal || !A.summary)) { var had = !!A.summary; A.summary = localSummary(); if (!had) K.requestRender(); }
        });
      return A.sumLoading;
    }
    // A row of a machine that is cut over says what the check after it says.
    function withCheck(r, s) {
      return r.status === 'done' && r.check ? t('check.status', { status: s, check: t('check.short.' + (r.check === 'look' || r.check === 'checked' || r.check === 'off' ? r.check : 'pending')) }) : s;
    }
    function localGroup(it) {
      if (it.kind === 'source') return it.status === 'setup' ? 'to-start' : 'problem';
      if (it.job && it.job.paused) return 'to-start';
      if (it.status === 'done') return 'done';
      if (it.status === 'src-down' || it.status === 'src-elsewhere' || it.planHeld || it.notThrough || (it.status === 'failed' && !it.retrying) || it.status === 'src-offline' || it.status === 'rcv-offline') return 'problem';
      if (it.turn === 'auto') return 'moving';
      if (it.status === 'synced') return 'ready';
      return 'to-start';
    }
    function localSummary() {
      var groups = { problem: 0, ready: 0, 'to-start': 0, moving: 0, done: 0 }, turns = { you: 0, auto: 0, done: 0 }, causes = {}, checks = null;
      A.M.items.forEach(function (it) {
        var g = localGroup(it); groups[g]++; turns[it.turn] = (turns[it.turn] || 0) + 1;
        var ck = it.status === 'done' && it.job && it.job.check ? it.job.check.state : '';
        if (ck) { checks = checks || { checked: 0, pending: 0, look: 0 }; checks[ck] = (checks[ck] || 0) + 1; }
        if (g !== 'problem' && ck !== 'look') return;
        var k = ck === 'look' ? 'check-look' : it.planHeld ? 'plan-held' : it.status === 'src-down' ? 'source-off' : it.status === 'src-elsewhere' || it.notThrough ? C.causeOf(it) : C.wentBack(it.job) ? 'went-back' : it.status === 'failed' ? 'failed:' + ((it.job && it.job.failed_step) || '') : it.status === 'src-offline' ? 'source-offline:' + (it.name) : 'receiver-offline:' + ((it.job && it.job.destination) || '');
        var c = causes[k] || (causes[k] = { cause: k, text: causeText(k), count: 0, sample: [] }); c.count++; if (c.sample.length < 5) c.sample.push(it.name);
      });
      var locked = ((A.S && A.S.connections) || []).filter(function (c) { return !c.unlocked && c.kind !== 'hyperv'; }).map(function (c) { return c.name; });
      return { total: A.M.items.length, groups: groups, turns: turns, paused: 0, test_vms: A.M.items.filter(function (it) { return !!(it.job && it.job.test); }).length, unseen_vms: A.M.items.filter(function (it) { return C.unseen(it.job, Date.now()); }).length, problems: Object.keys(causes).map(function (k) { return causes[k]; }).sort(function (a, b) { return b.count - a.count; }),
        connections_signin: { count: locked.length, names: locked }, capacity: [], checks: checks || undefined, local: true };
    }
    // Problems by cause: one row each, the first names, the way to all of
    // them in the list. Not what hcimig tries again by itself: nobody is
    // asked for anything there. first: the machine whose card stands beside
    // them: a cause that is its alone is said there.
    function causeRows(s, max, first) {
      var its = function (p) { return first && p.count === 1 && (p.sample || [])[0] === first.name && (localGroup(first) === 'problem' || p.cause === 'check-look'); };
      var list = (s.problems || []).filter(function (p) { return p.count && !/^retrying:/.test(p.cause) && !its(p); });
      if (!list.length) return null;
      var names = function (p) { return (p.sample || []).join(', ') + (p.count > (p.sample || []).length ? ' …' : ''); };
      var row = function (p) {
        return el('li', { class: 'needs-row cause-row tone-' + (p.cause === 'check-look' ? 'warn' : 'bad'), 'data-cause-row': p.cause },
          el('span', { class: 'q-dot', 'aria-hidden': 'true' }),
          el('div', { class: 'grow' }, el('strong', null, tn('fl.causeLine', p.count, { n: p.count, what: causeText(p.cause, (function (o) { o[p.cause] = p.text; return o; })({})) })),
            el('div', p.why ? { class: 'muted small', 'data-why': '1', title: names(p) } : { class: 'muted small' }, p.why ? C.managerText(p.why) : names(p))),
          // One arrow per row, not the same words on every row; what it
          // opens is its name for a screen reader and on hover.
          el('a', { class: 'q-act needs-link', href: '#/machines?view=table&cause=' + enc(p.cause), 'data-cause-link': p.cause,
            'aria-label': tn('today.inListN', p.count, { n: p.count }), title: tn('today.inListN', p.count, { n: p.count }) }, icon('arrow')));
      };
      var head = list.slice(0, max), rest = list.slice(max);
      return el('div', { class: 'queue-group tone-bad', 'data-group': 'bad' },
        el('h3', { class: 'queue-group-title' }, el('span', { class: 'queue-dot', 'aria-hidden': 'true' }), t('fl.byCause')),
        el('ul', { class: 'queue-rows' }, head.map(row)),
        rest.length ? K.fold('cause-rest', tn('fl.moreCauses', rest.length, { n: rest.length }), el('ul', { class: 'queue-rows' }, rest.map(row)), 'fold-quiet') : null);
    }
    function groupLink(key, n, g, tone) {
      return el('a', { class: 'fl-group-link tone-' + tone, href: '#/machines?view=table&group=' + g, 'data-group-link': g },
        el('span', { class: 'queue-dot', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, t(key)), el('span', { class: 'count' }, String(n)), icon('next'));
    }
    function signinBanner(s) {
      var c = s.connections_signin || { count: 0, names: [] };
      if (!c.count) return null;
      var connOf = function (n) { return A.S && (A.S.connections || []).filter(function (x) { return x.name === n; })[0]; };
      var hci = c.names.some(function (n) { var x = connOf(n); return x && x.kind === 'hci'; });
      var rows = el('ul', { class: 'signin-list' }, c.names.map(function (n) {
        var conn = connOf(n);
        return el('li', { class: 'signin-row', 'data-signin-conn': n }, el('span', { class: 'conn-dot is-warn', 'aria-hidden': 'true' }), el('span', { class: 'grow server-text' }, n),
          K.signinDo(t('locked.action'), conn && conn.kind === 'hci' ? '#/destinations?q=' + enc(n) : conn ? K.signinHref(conn) : '#/add/vmware?conn=' + enc(n), 'signin-' + n));
      }));
      return U.callout('warn', K.signinAsk(c.count), [el('p', null, t(hci ? 'locked.many.bodyHci' : 'locked.many.body')),
        K.fold('signin-list', tn('locked.many.show', c.count, { n: c.count }), rows, 'fold-quiet')], { icon: 'lock', cls: 'notice signin-banner' });
    }
    function capacityNotes(s) {
      return (s.capacity || []).map(function (c) {
        // The manager sends the figures, and a note only when the room on
        // the nodes could not be read: its opening is the console's own
        // words (EN, TH), the platform's answer after it stays verbatim.
        var m = /^the room on the nodes is unknown:\s*(.*)$/.exec(c.note || '');
        var body = m ? el('p', { 'data-cap-note': 'unknown' }, t('fl.cap.unknown'), ' ', el('span', { class: 'server-text' }, m[1]))
          : c.note ? el('p', { class: 'server-text', 'data-cap-note': 'manager' }, c.note) : el('p', { 'data-cap-note': 'wait' }, t('fl.cap.body'));
        return U.callout('warn', t('fl.cap.title', { dest: c.destination, fits: c.fits, waiting: c.waiting }), body, { icon: 'stack', cls: 'notice', actions: K.isAdmin() ? [U.linkButton(t('fl.cap.open'), '#/destinations?q=' + enc(c.destination), { variant: 'secondary', size: 'sm' })] : null });
      });
    }

    // licenceTitle: when a licence of the old platform ends, of all its hosts or of some.
    function licenceTitle(w) {
      var left = C.ms(w.at) - Date.now(), h = w.hosts || [], more = (w.host_count || h.length) - 3;
      var what = h.length ? h.slice(0, 3).join(', ') + (more > 0 ? ' +' + more : '') + ' (' + w.connection + ')' : w.connection;
      return left > 0 ? tn('lic.ends', Math.ceil(left / 86400000), { what: what, at: C.day(w.at), n: Math.ceil(left / 86400000) }) : t('lic.ended', { what: what, at: C.day(w.at) });
    }
    // licenceNotes: the same on Today, from 60 days before, where machines are left there or a source may have to start again.
    function licenceNotes(s) {
      return (s.licences || []).map(function (w) {
        var left = C.ms(w.at) - Date.now(), over = left <= 0, may = K.isAdmin();
        var c = U.callout(over || left < 30 * 86400000 ? 'warn' : 'info', licenceTitle(w), el('p', null, t(over ? 'lic.now' : 'lic.then'), ' ', over ? t(may ? 'lic.renew' : 'lic.renewAsk') : w.left ? tn('lic.left', w.left, { n: w.left }) : t('lic.back')), { icon: 'clock', cls: 'notice',
          actions: [over ? !may ? null : U.linkButton(t('lic.open', { name: w.connection }), '#/add/vmware?conn=' + enc(w.connection), { variant: 'secondary', size: 'sm', key: 'lic-open-' + w.connection })
            : U.linkButton(t('today.testVMs.show'), '#/machines?view=table&connection=' + enc(w.connection), { variant: 'secondary', size: 'sm', key: 'lic-show-' + w.connection })] });
        c.setAttribute('data-licence-ends', w.connection);
        if (left < 86400000) c.setAttribute('data-now', '1');
        return c;
      });
    }

    // planNotes: planned cutovers that will not start as the machines are now
    // or did not start (somebody decides: a notice) and that wait past their
    // time (they start by themselves: a quiet line), with the way to them. For
    // Today (the summary's plans; the first kind is among its problems there)
    // and a wave's page (its counts).
    function planNotes(p, wave) {
      p = p || {};
      var out = [], href = function (v) { return '#/machines?view=table&plan=' + v + (wave ? '&wave=' + enc(wave) : ''); };
      var notice = function (kind, title, text) {
        var c = U.callout('warn', title, el('p', null, text), { icon: 'alert', cls: 'notice',
          actions: [U.linkButton(tn('plan.n.show', p[kind], { n: p[kind] }), href(kind), { variant: 'secondary', size: 'sm', key: 'plan-' + kind + '-show' })] });
        c.setAttribute('data-plan-notice', kind); c.setAttribute('data-n', String(p[kind]));
        out.push(c);
      };
      if (p.held && wave) notice('held', tn('plan.n.held', p.held, { n: p.held }), t('plan.n.heldText'));
      if (p.missed) notice('missed', tn('plan.n.missed', p.missed, { n: p.missed }), tn('plan.n.missedText', p.missed, { n: p.missed }) + (!K.canAct || K.canAct() ? ' ' + t('plan.n.missedDo') : ''));
      if (p.waiting) out.push(el('p', { class: 'quiet-line small', 'data-plan-notice': 'waiting', 'data-n': String(p.waiting) }, icon('clock'),
        el('span', null, tn('plan.n.waiting', p.waiting, { n: p.waiting }), ' ', el('a', { href: href('waiting'), 'data-key': 'plan-waiting-show' }, t('plan.n.showWaiting')))));
      return out;
    }

    // ------------------------------------------------- add many (C3, D1)
    // The inventory of one connection: datacenter > cluster > host with
    // counts, the VM list a page at a time, a whole cluster or a search
    // chosen at once, one set-up for all, one batch.
    function inv(c) {
      var all = A.forms.inv || (A.forms.inv = {});
      return all[c.name] || (all[c.name] = { scope: null, refs: {}, names: {}, page: 1, q: '', power: '', hideAdded: true, tree: null, list: null, open: {}, stage: 'pick' });
    }
    function invQuery(V, page) {
      var p = ['page=' + page, 'page_size=50'], s = V.scope && V.scope.node;
      if (s) ['datacenter', 'cluster', 'host'].forEach(function (k) { if (s[k] != null) p.push(k + '=' + enc(s[k])); });
      if (V.q) p.push('q=' + enc(V.q));
      if (V.power) p.push('power=' + V.power);
      if (V.hideAdded) p.push('added=no');
      return p.join('&');
    }
    function selectOf(V) {
      var s = (V.scope && V.scope.node) || {}, sel = {};
      ['datacenter', 'cluster', 'host'].forEach(function (k) { if (s[k] != null) sel[k] = s[k]; });
      if (V.q) sel.q = V.q;
      if (V.power) sel.power = V.power;
      // "Choose all" at the top of the tree: every VM of the connection,
      // said so (a scope that names nothing is refused as a mistake).
      if (!Object.keys(sel).length) sel.all = true;
      return sel;
    }
    function inventory(c) {
      var V = inv(c), box = el('div', { class: 'inv', 'data-inv': c.name });
      V.box = box;
      if (V.stage === 'setup') return setupMany(c, V, box);
      if (V.stage === 'batch') return batchView(c, V, box);
      var treeBox = el('nav', { class: 'inv-tree', 'aria-label': t('inv.tree') }), listBox = el('div', { class: 'inv-list' }), head = el('div', { class: 'inv-head' }), bar = el('div', { class: 'vm-bulk-host' });
      V.parts = { tree: treeBox, list: listBox, head: head, bar: bar };
      var loadTree = function (refresh) {
        return K.api('/api/connections/' + enc(c.name) + '/tree' + (refresh ? '?refresh=1' : '')).then(function (r) { V.tree = r; drawTree(c, V); drawHead(c, V); }, function (e) { V.treeErr = e; drawTree(c, V); });
      };
      V.reload = function (refresh) { loadTree(refresh); loadList(c, V, refresh); };
      V.parts.body = el('div', { class: 'inv-body' }, treeBox, listBox);
      box.appendChild(head); box.appendChild(V.parts.body); box.appendChild(bar);
      drawHead(c, V); drawTree(c, V); drawList(c, V); drawBar(c, V);
      if (!V.tree) loadTree(false);
      if (!V.list) loadList(c, V, false);
      return box;
    }
    function drawHead(c, V) {
      var h = V.parts.head, tr = V.tree;
      put(h, el('div', { class: 'inv-head-row' },
        el('p', { class: 'small', 'data-inv-age': tr ? String(tr.age_seconds) : '' }, tr ? [el('strong', null, tn('inv.vms', tr.vms, { n: tr.vms })), ' · ', tn('inv.addedN', tr.added, { n: tr.added }), ' · ',
          el('span', { class: 'muted' }, t('inv.age', { ago: C.duration(tr.age_seconds) }))] : t('fl.loading')),
        button(t('inv.refresh'), { variant: 'quiet', size: 'sm', icon: 'refresh', key: 'vs-browse-' + c.name, onClick: function () { V.list = null; V.tree = null; V.reload(true); } })));
    }
    function drawTree(c, V) {
      var box = V.parts.tree;
      clear(box);
      if (V.treeErr) { box.appendChild(U.problem(t('err.generic'), V.treeErr.message)); return; }
      if (!V.tree) { box.appendChild(U.skeleton(4, t('load.tree', { name: c.name }))); return; }
      // One host: its line would show what "Everything" shows, and there is nothing to choose.
      var places = (V.tree.datacenters || []).reduce(function (n, dc) { return n + (dc.children || []).reduce(function (m, cl) { return m + Math.max(1, (cl.children || []).length); }, 0); }, 0);
      box.hidden = places < 2; V.parts.body.classList.toggle('is-one', places < 2);
      if (places < 2) return;
      var cur = V.scope && V.scope.node, same = function (n) { return cur ? cur.datacenter === n.datacenter && cur.cluster === n.cluster && cur.host === n.host : n.datacenter === undefined; };
      var node = function (n, label, depth, kids) {
        var key = [n.datacenter, n.cluster, n.host].join('/'), open = V.open[key] != null ? V.open[key] : depth < 1;
        var free = n.vms - n.added;
        var row = el('div', { class: 'inv-node depth-' + depth + (same(n) ? ' is-on' : ''), 'data-node': key },
          kids && kids.length ? el('button', { type: 'button', class: 'inv-twist', 'aria-expanded': open ? 'true' : 'false', 'aria-label': label, key: 'inv-tw-' + key, on: { click: function () { V.open[key] = !open; drawTree(c, V); } } }, icon('next')) : el('span', { class: 'inv-twist-pad' }),
          el('button', { type: 'button', class: 'inv-name', key: 'inv-n-' + key, 'aria-pressed': same(n) ? 'true' : 'false', title: t('inv.showOnly'), on: { click: function () { V.scope = depth < 0 ? null : { node: n, label: label }; V.page = 1; V.list = null; V.refs = {}; drawTree(c, V); loadList(c, V); drawBar(c, V); } } },
            el('span', { class: 'grow' }, label), el('span', { class: 'inv-n' }, free < n.vms ? t('inv.freeOf', { free: free, n: n.vms }) : String(n.vms))));
        var out = [row];
        if (open && kids) kids.forEach(function (k) { out = out.concat(k); });
        return out;
      };
      var rows = [];
      rows = rows.concat(node({ vms: V.tree.vms, added: V.tree.added }, t('inv.all', { name: c.name }), -1, null));
      (V.tree.datacenters || []).forEach(function (dc) {
        var dn = { datacenter: dc.name, vms: dc.vms, added: dc.added };
        var cls = (dc.children || []).map(function (cl) {
          var cn = { datacenter: dc.name, cluster: cl.name, vms: cl.vms, added: cl.added };
          var hosts = (cl.children || []).map(function (h) { return node({ datacenter: dc.name, cluster: cl.name, host: h.name, vms: h.vms, added: h.added }, h.name || t('inv.noHost'), 2, null); });
          return cl.name === '' && V.tree.datacenters.length ? hosts : [node(cn, cl.name || t('inv.standalone'), 1, hosts)];
        });
        var flat = []; cls.forEach(function (x) { x.forEach(function (y) { flat = flat.concat(y); }); });
        if (dc.name) rows = rows.concat(node(dn, dc.name, 0, [flat]));
        else rows = rows.concat(flat);
      });
      rows.forEach(function (r) { box.appendChild(r); });
    }
    function loadList(c, V, refresh) {
      var my = V.listReq = (V.listReq || 0) + 1;
      return K.api('/api/connections/' + enc(c.name) + '/vms?' + invQuery(V, V.page) + (refresh ? '&refresh=1' : '')).then(function (r) {
        if (my !== V.listReq) return;
        V.list = r; V.listErr = null; drawList(c, V); drawBar(c, V);
      }, function (e) { V.listErr = e; drawList(c, V); });
    }
    function drawList(c, V) {
      var box = V.parts.list, L = V.list;
      clear(box);
      var timer = null;
      var s = U.input(V, 'q', { type: 'search', placeholder: t('vs.searchPh'), key: 'inv-q-' + c.name, onInput: function () {
        if (timer) root.clearTimeout(timer);
        timer = root.setTimeout(function () { V.page = 1; if (V.scope && V.scope.search) V.scope = null; V.refs = {}; loadList(c, V); drawBar(c, V); }, 250);
      } });
      s.setAttribute('aria-label', t('vs.search'));
      var power = U.select(V, 'power', [['', t('inv.power.any')], ['poweredOn', t('inv.power.on')], ['poweredOff', t('inv.power.off')]], { key: 'inv-power-' + c.name, onChange: function () { V.page = 1; loadList(c, V); } });
      var hide = U.checkbox(V, 'hideAdded', t('inv.hideAdded'), null, { key: 'inv-hide-' + c.name, onChange: function () { V.page = 1; loadList(c, V); } });
      box.appendChild(el('div', { class: 'toolbar inv-tools' }, el('div', { class: 'search' }, icon('search'), s), power, hide));
      if (V.scope && V.scope.node && V.scope.label) box.appendChild(el('p', { class: 'small inv-scope' }, t('inv.in', { where: V.scope.label }), ' ',
        button(t('inv.allOf'), { variant: 'quiet', size: 'sm', key: 'inv-scope-x', onClick: function () { V.scope = null; V.page = 1; V.refs = {}; drawTree(c, V); loadList(c, V); drawBar(c, V); } })));
      if (V.listErr) { box.appendChild(U.problem(t('err.generic'), V.listErr.message)); return; }
      if (!L) { box.appendChild(U.skeleton(5, t('load.vms', { name: c.name }))); return; }
      var total = L.total, pages = Math.max(1, Math.ceil(total / 50));
      var whole = !!(V.scope && V.scope.all);
      box.appendChild(el('div', { class: 'table-count-row' }, el('p', { class: 'muted small', role: 'status', 'data-inv-total': String(total) }, t('inv.matchOf', { n: total, all: L.listed })),
        total > 0 && !whole ? button(tn('vs.pickMatching', total, { n: total }), { variant: 'secondary', size: 'sm', key: 'inv-pick-all', onClick: function () { V.scope = Object.assign({}, V.scope || {}, { all: true }); V.refs = {}; drawList(c, V); drawBar(c, V); } }) : null));
      if (!total) { box.appendChild(U.empty('search', t('vs.noMatch'), '')); return; }
      var th = function (k, cls) { return el('th', { scope: 'col', class: cls || null }, t(k)); };
      // The table always fits its box (fixed column widths, long text
      // wraps): the row's "Migrate" button was off to the right at 1280
      // and had to be slid into view (owner, 2026-12-05).
      // The system's name without what every row repeats; the whole
      // name on hover.
      var osShort = function (g) { return String(g || '').replace(/^Microsoft\s+/, '').replace(/\s*\(64-bit\)\s*$/, ''); };
      // Where: not the connection's own name again (a single ESXi is
      // its own host).
      var whereOf = function (o) { return [o.cluster, o.host, o.folder].filter(function (x) { return x && x !== c.name; }).join(' · '); };
      var anyWhere = L.vms.some(function (v) { return whereOf(v.origin || {}); });
      box.appendChild(el('div', { class: 'table-wrap add-vms' }, el('table', { class: 'table inv-table' + (anyWhere ? '' : ' no-where') },
        el('thead', null, el('tr', null, el('th', { class: 'cell-pick' }), th('vs.col.vm', 'col-vm'), th('vs.col.power', 'col-power'), th('vs.col.os', 'col-os'), th('vs.col.size', 'num col-size'), anyWhere ? th('inv.col.where', 'col-where') : null, th('vs.col.add', 'col-act'))),
        el('tbody', null, L.vms.map(function (v) {
          var free = !v.added && !v.blocked;
          var cb = el('input', { type: 'checkbox', 'data-vm-ref': v.ref, key: 'inv-cb-' + v.ref, 'aria-label': t('bulk.pick', { name: v.name }) });
          cb.checked = whole ? free : !!V.refs[v.ref]; cb.disabled = !free || whole;
          cb.addEventListener('change', function () { if (cb.checked) { V.refs[v.ref] = 1; V.names[v.ref] = v.name; } else delete V.refs[v.ref]; drawBar(c, V); });
          var o = v.origin || {};
          return el('tr', { 'data-vm': v.ref }, el('td', { class: 'cell-pick' }, cb),
            el('td', null, el('strong', null, v.name), (v.notes || []).map(function (n) { return el('div', { class: 'small muted server-text', 'data-vm-note': '1' }, C.managerText(n)); }), v.added ? el('div', { class: 'cell-sub' }, t('inv.already')) : v.blocked ? el('div', { class: 'cell-sub warn-text', 'data-vm-blocked': v.blocked, title: v.error || null }, HC.hasText(v.blocked) ? t(v.blocked) : v.error || t('inv.blocked')) : c.kind === 'vsphere' && v.snapshots ? el('div', { class: 'cell-sub', title: t('vs.snapNote') }, t('vs.hasSnap')) : null),
            el('td', null, U.badge(v.power === 'poweredOn' ? 'ok' : 'neutral', t(v.power === 'poweredOn' ? 'inv.power.on' : 'inv.power.off'))),
            el('td', { class: 'small', title: v.guest || null, 'data-vm-os': v.guest || '' }, osShort(v.guest)), el('td', { class: 'num small' }, C.size(v.disk_bytes)),
            anyWhere ? el('td', { class: 'small muted', 'data-vm-where': '1' }, whereOf(o)) : null,
            el('td', { class: 'cell-act' }, v.blocked && !v.added ? el('span', { class: 'small muted' }, t('inv.blocked')) : K.vmAction(c, v)));
        })))));
      if (pages > 1) box.appendChild(el('div', { class: 'inv-pages' },
        button(t('inv.prev'), { variant: 'secondary', size: 'sm', disabled: V.page <= 1, key: 'inv-prev', onClick: function () { V.page--; loadList(c, V); } }),
        el('span', { class: 'small muted' }, t('inv.page', { page: V.page, pages: pages })),
        button(t('inv.next'), { variant: 'secondary', size: 'sm', disabled: V.page >= pages, key: 'inv-next', onClick: function () { V.page++; loadList(c, V); } })));
    }
    function chosenCount(V) {
      if (V.scope && V.scope.all) return V.list ? V.list.vms.length && V.list.total : 0;
      return Object.keys(V.refs).length;
    }
    function drawBar(c, V) {
      var n = chosenCount(V);
      if (!V.parts) return;
      if (!n) { clear(V.parts.bar); return; }
      var what = V.scope && V.scope.all ? (V.scope.label ? t('inv.chosenIn', { where: V.scope.label }) : V.q ? t('inv.chosenSearch', { q: V.q }) : '') : '';
      var hadBar = !!V.parts.bar.querySelector('.bulk-bar');
      put(V.parts.bar, el('div', { class: 'bulk-bar vm-bulk' + (hadBar ? '' : ' is-new'), role: 'region', 'aria-label': t('bulk.title'), 'data-vm-bulk': String(n) },
        el('strong', { class: 'bulk-n' }, tn('vs.chosen', n, { n: n })), what ? el('span', { class: 'small' }, what) : null,
        button(tn('inv.setupN', n, { n: n }), { variant: 'primary', size: 'sm', icon: 'arrow', key: 'inv-setup', onClick: function () { V.stage = 'setup'; V.count = n; K.render(); } }),
        button(t('bulk.clear'), { variant: 'quiet', size: 'sm', key: 'inv-clear', onClick: function () { V.scope = V.scope && V.scope.node ? { node: V.scope.node, label: V.scope.label } : null; V.refs = {}; drawList(c, V); drawBar(c, V); } })));
    }
    // One set-up for all of them: where they go (a destination, an SCP
    // pool, or where the rules say), then the dry run right before "Add N".
    function setupMany(c, V, box) {
      var SC = K.scp, dests = ((A.S && A.S.destinations) || []).filter(function (d) { return d.driver !== 'manual' && !d.seen_only; });
      var f = V.setup || (V.setup = { interval: '60', first: 'now', first_at: '', times: HC.times.draft(null), after: '', freeze: true, tgt: SC.newTarget(dests.length === 1 ? dests[0].name : '') });
      if (!V.setupInit) {
        V.setupInit = true;
        // Rules exist: they decide by default.
        K.api('/api/mappings').then(function (m) { V.hasRules = !!(m && ((m.rules || []).length || Object.keys(m.defaults || {}).length)); if (V.hasRules && f.tgt.mode === 'dest' && !f.tgt.destination) f.tgt.mode = 'rules'; if (V.stage === 'setup') K.render(); }, function () { V.hasRules = false; });
      }
      // The sources after the cutover. In a wave, "nothing chosen here"
      // means the wave's choice, and the first option says which it is.
      var afterBox = el('div', { 'data-inv-after': '1' });
      var drawAfter = function () {
        var wv = f.wave && f.wave !== '+' ? K.waves.find(f.wave) : null;
        var first = wv ? ['', t('inv.afterWave', { wave: wv.name, what: t('after.' + (wv.source_after || 'keep')) })] : ['', t('after.keep')];
        var opts = [first].concat(wv ? [['keep', t('after.keep')]] : [], [['disconnect', t('after.disconnect')], ['shutdown', t('after.shutdown')]]);
        if (!wv && f.after === 'keep') f.after = '';
        clear(afterBox);
        afterBox.setAttribute('data-inv-after', wv ? 'wave' : '1');
        afterBox.appendChild(U.field(t('inv.after'), U.radios(f, 'after', opts, { key: 'inv-after' })));
      };
      drawAfter();
      // The first copies: at once, or later. What is set of their speed stands on the line that opens it.
      var firstBox = el('div', { class: 'stack', 'data-inv-first': '1' });
      var drawFirst = function () {
        clear(firstBox);
        firstBox.appendChild(U.field(t('inv.first'), U.select(f, 'first', ['now', 'at', 'me'].map(function (k) { return [k, t('inv.first.' + k)]; }), { key: 'inv-first', onChange: drawFirst }), { hint: t('inv.first.' + f.first + 'Hint') }));
        if (f.first !== 'at') return;
        if (!f.first_at) f.first_at = K.times.evening();
        firstBox.appendChild(U.field(t('fcopy.label'), U.input(f, 'first_at', { type: 'datetime-local', key: 'inv-first-at' }), { error: f.firstErr }));
      };
      drawFirst();
      var timesSaid = el('span'), sayTimes = function () { var v = HC.times.value(f.times); timesSaid.textContent = v.err ? t('tm.title') : t('tm.is', { what: HC.times.say(v.times) }); };
      var timesFold = K.fold('inv-times', timesSaid, K.times.control(f.times, { key: 'inv-times', one: true, over: K.times.setFor(c.name), told: sayTimes }), 'fold-quiet');
      sayTimes();
      var dry = el('div', { class: 'dry-run', 'data-dry-run': 'batch' }), go = el('div', { class: 'row' }), offBox = el('div');
      var req = function () {
        var b = { connection: c.name };
        if (V.scope && V.scope.all) b.select = selectOf(V); else b.refs = Object.keys(V.refs);
        if (f.tgt.mode !== 'rules') b.setup = { target: SC.targetOf(f.tgt) };
        if (f.wave && f.wave !== '+') b.wave = f.wave;
        return b;
      };
      var timer = null;
      var check = function () {
        if (timer) root.clearTimeout(timer);
        var miss = SC.missing(f.tgt, null) || K.waves.pickMissing(f);
        V.dry = null; drawGo();
        if (miss) { put(dry, el('p', { class: 'small muted', 'data-dry-wait': '1' }, miss)); return; }
        timer = root.setTimeout(function () { SC.dryRun(dry, req(), function (r) { V.dry = r; drawGo(); }); }, 300);
      };
      var drawGo = function () {
        var r = V.dry, ok = r ? r.items.filter(function (x) { return x.target && !(x.problems || []).length; }).length : 0;
        var n = r ? ok : V.count;
        // Those that are switched off: their new VMs stay off too, unless this is ticked.
        if (r) put(offBox, r.off ? el('div', { 'data-inv-off': String(r.off) }, U.checkbox(f, 'start_off', tn('inv.startOff', r.off, { n: r.off }), t('inv.startOffHint'), { key: 'inv-start-off' })) : null);
        put(go, [button(tn('inv.addN', n || V.count, { n: n || V.count }), { variant: 'primary', icon: 'plus', key: 'inv-go', disabled: !r || !ok, onClick: function () { return startBatch(c, V); } }),
          ok && ok < r.items.length ? el('span', { class: 'small muted' }, tn('dry.refusedBefore', r.items.length - ok, { n: r.items.length - ok })) : null,
          button(t('common.cancel'), { variant: 'secondary', key: 'inv-back', onClick: function () { V.stage = 'pick'; V.dry = null; K.render(); } })]);
      };
      box.appendChild(el('div', { class: 'card inv-setup', 'data-form': 'inv-setup' },
        el('h3', { class: 'card-title' }, tn('inv.setupTitle', V.count, { n: V.count })),
        el('p', { class: 'muted small' }, t('inv.setupIntro')),
        dests.length || SC.readyPools().length ? SC.targetPart(f.tgt, { key: 'inv', rules: V.hasRules, dests: dests, each: function (again) { var q = req(); return SC.netsOf({ connection: q.connection, refs: q.refs, select: q.select }, again); }, onChange: check }) : el('p', { class: 'small' }, t('inv.destNone')),
        K.waves.pickField(f, { key: 'inv-wave', none: true, onChange: function () { drawAfter(); check(); } }),
        U.field(t('inv.interval'), U.select(f, 'interval', [['0', t('inv.int.manual')], ['30', t('inv.int.30')], ['60', t('inv.int.60')], ['240', t('inv.int.240')]], { key: 'inv-int' })),
        firstBox, timesFold, afterBox,
        dry, offBox, go));
      drawGo(); check();
      return box;
    }
    function startBatch(c, V, refs) {
      var f = V.setup, SC = K.scp;
      var miss = SC.missing(f.tgt, null);
      if (miss) { U.toast(miss, 'bad'); return null; }
      var T = K.times.ready(f.times), at = f.first === 'at' ? Date.parse(f.first_at) : 0;
      f.firstErr = at > Date.now() || f.first !== 'at' ? '' : t('plan.past');
      if (!T) A.folds['inv-times'] = true; // it says there what is missing
      if (!T || f.firstErr) { K.render(); return null; }
      var setup = { interval_min: +f.interval, auto_start: f.first !== 'me', source_after: f.after, freeze: !!f.freeze, start_destination: true, path: 'auto' };
      if (T.times) setup.times = T.times;
      if (at) setup.first_copy_at = new Date(at).toISOString();
      if (!f.start_off) setup.off_stays_off = true;
      var body = { connection: c.name, setup: setup };
      if (f.tgt.mode === 'rules') body.use_mapping = true;
      else if (f.tgt.mode === 'pool') setup.target = SC.targetOf(f.tgt);
      else if (f.tgt.datastore || f.tgt._hnTouched) setup.target = SC.targetOf(f.tgt); // the datastore and networks chosen for these machines go with them
      else setup.destination = f.tgt.destination || '';
      if (refs) body.refs = refs;
      else if (V.scope && V.scope.all) body.select = selectOf(V);
      else body.refs = Object.keys(V.refs);
      return K.waves.pickResolve(f).then(function (w) {
        if (w == null) return null;
        if (w) body.wave = w;
        return K.api('/api/jobs/batch', { method: 'POST', body: body });
      }).then(function (b) {
        if (!b) return;
        V.batch = b; V.stage = 'batch'; V.filter = 'all'; V.refs = {}; V.dry = null; V.scope = V.scope && V.scope.node ? { node: V.scope.node, label: V.scope.label } : null;
        K.render(); pollBatch(c, V);
      }, function (e) { K.failToast(e, 'err.action'); });
    }
    function pollBatch(c, V) {
      if (V.polling) return;
      V.polling = true;
      var step = function () {
        if (!V.batch) { V.polling = false; return; }
        // The rows once, when it is done (?rows=1: about 600 bytes a row).
        var last = V.batch.state && V.batch.state !== 'running';
        // ?since=<cursor>: only the items that changed (round 9), merged by ref.
        var cur = !last && V.batch.cursor && (V.batch.items || []).length ? V.batch.cursor : 0;
        K.api('/api/jobs/batch/' + enc(V.batch.id) + (last ? '?rows=1' : cur ? '?since=' + cur : '')).then(function (b) {
          V.batch = mergeBatch(V.batch, b);
          if (V.box && doc.body.contains(V.box)) drawBatch(c, V);
          // Each answer has every item: asked less often as it goes on.
          if (b.state === 'running') { V.polls = (V.polls || 0) + 1; root.setTimeout(step, Math.min(5000, 1000 + V.polls * 250)); }
          else if (!last) step();
          // The answer has the rows it added (?rows=1): the lean console
          // does not read the shell again, only the counts.
          else { V.polling = false; V.tree = null; V.list = null; A.summary = null; if (A.lean) { loadSummary(); K.render(); } else K.load(); }
        }, function () { V.polling = false; });
      };
      root.setTimeout(step, 1000);
    }
    function mergeBatch(prev, b) {
      if (!b || !b.changed_only || !prev) return b;
      var by = {}, items = (prev.items || []).slice();
      items.forEach(function (x, i) { by[x.ref] = i; });
      (b.items || []).forEach(function (x) { if (by[x.ref] != null) items[by[x.ref]] = x; else { by[x.ref] = items.length; items.push(x); } });
      var out = Object.assign({}, b, { items: items });
      delete out.changed_only;
      return out;
    }
    function batchView(c, V, box) { drawBatch(c, V); if (V.batch && V.batch.state === 'running') pollBatch(c, V); return box; }
    function drawBatch(c, V) {
      var b = V.batch, box = V.box;
      clear(box);
      if (!b) return;
      var items = b.items || [], refused = items.filter(function (x) { return x.state === 'refused'; });
      var rowOf = {};
      (b.rows || []).forEach(function (r) { rowOf[r.id] = r; });
      // Once it is over, what was not added comes first.
      if (b.state !== 'running') items = refused.concat(items.filter(function (x) { return x.state !== 'refused'; }));
      var shown = items.filter(function (x) { return V.filter === 'all' || x.state === V.filter; });
      // Of what was asked for: a VM that was there before is not counted, it has a chip of its own.
      var asked = b.total - b.skipped, done = b.added + b.refused, says = t('ms.btProgN', { n: b.added, m: asked });
      // What to do about the refusals hcimig knows, once per kind with how
      // many machines it is about (thousands may be refused for one reason).
      var kinds = {}, kindOrder = [];
      refused.forEach(function (x) { var k = K.scp && K.scp.todoKind ? K.scp.todoKind(x.reason) : ''; if (!k) return; if (!kinds[k]) { kinds[k] = 0; kindOrder.push(k); } kinds[k]++; });
      var todo = kindOrder.length ? el('div', { class: 'stack', 'data-batch-todo': kindOrder.join(' ') }, el('p', { class: 'small' }, el('strong', null, t('common.whatToDo'))),
        kindOrder.map(function (k) { return el('p', { class: 'small', 'data-batch-todo-kind': k }, tn('inv.todoN', kinds[k], { n: kinds[k] }), ' ', t('inv.todo.' + k)); })) : null;
      var chip = function (k, n) { return el('button', { type: 'button', class: 'chip', 'aria-pressed': V.filter === k ? 'true' : 'false', 'data-batch-filter': k, key: 'inv-bf-' + k, on: { click: function () { V.filter = k; drawBatch(c, V); } } }, el('span', null, t('inv.bf.' + k)), el('span', { class: 'chip-n' }, String(n))); };
      box.appendChild(el('div', { class: 'card inv-batch', 'data-batch': b.state },
        el('h3', { class: 'card-title' }, t(b.state === 'running' ? 'inv.running' : b.state === 'cancelled' ? 'inv.cancelled' : 'inv.done')),
        asked ? el('p', { class: 'bulk-n', role: 'status', 'data-batch-progress': String(done) }, says) : null,
        asked ? U.progress(done * 100 / asked, says) : null,
        b.state === 'running' && items.some(function (x) { return x.state === 'waiting'; }) ? el('p', { class: 'muted small' }, t('inv.parallel', { n: b.parallel })) : null,
        b.left_off ? el('p', { class: 'small', 'data-batch-left-off': String(b.left_off) }, icon('power'), ' ', tn('inv.leftOff', b.left_off, { n: b.left_off })) : null,
        b.refused || b.skipped ? el('div', { class: 'chips' }, chip('all', items.length), b.added ? chip('added', b.added) : null, b.refused ? chip('refused', b.refused) : null, b.skipped ? chip('skipped', b.skipped) : null) : null,
        todo,
        el('ul', { class: 'inv-items', 'data-items': String(shown.length) }, shown.slice(0, 200).map(function (x) {
          return el('li', { class: 'inv-item is-' + x.state, 'data-item-state': x.state }, el('span', { class: 'grow' }, x.job ? el('a', { href: '#/machine/' + enc(x.job) }, x.name) : x.name),
            el('span', { class: 'small ' + (x.state === 'refused' ? 'bad-text' : 'muted'), 'data-item-row': x.job && rowOf[x.job] ? rowOf[x.job].status : null },
              x.state === 'refused' || x.reason ? C.managerText(x.reason) : x.job && rowOf[x.job] ? t('status.' + rowOf[x.job].status) : t('inv.st.' + x.state)));
        }), shown.length > 200 ? el('li', { class: 'muted small' }, t('fl.more', { n: shown.length - 200 })) : null),
        el('div', { class: 'row' },
          b.state === 'running' ? button(t('inv.cancel'), { variant: 'secondary', key: 'inv-cancel', onClick: function () { return K.api('/api/jobs/batch/' + enc(b.id) + '/cancel', { method: 'POST' }).then(function (x) { V.batch = x; drawBatch(c, V); }); } }) : null,
          b.state !== 'running' && refused.length ? button(tn('inv.retry', refused.length, { n: refused.length }), { variant: 'secondary', icon: 'refresh', key: 'inv-retry', onClick: function () { return startBatch(c, V, refused.map(function (x) { return x.ref; })); } }) : null,
          b.state !== 'running' ? U.linkButton(t('inv.openList'), '#/machines?view=table&connection=' + enc(c.name), { variant: 'primary', key: 'inv-open' }) : null,
          b.state !== 'running' ? button(t('inv.more'), { variant: 'quiet', key: 'inv-again', onClick: function () { V.stage = 'pick'; V.batch = null; K.render(); } }) : null)));
    }

    return { machinesTable: machinesTable, shown: shown, refresh: refresh, flush: flush, tick: tick, loadSummary: loadSummary, causeRows: causeRows, groupLink: groupLink, signinBanner: signinBanner,
      capacityNotes: capacityNotes, licenceTitle: licenceTitle, licenceNotes: licenceNotes, planNotes: planNotes, inventory: inventory, inventoryStage: function (c) { return inv(c).stage || 'pick'; }, causeText: causeText, waitsAs: waitsAs, groupOf: localGroup, localSummary: localSummary };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
