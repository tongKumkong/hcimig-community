/* hcimig console: planning from a list (docs/api-reference.md, "Plans from a
   list"). The list a customer already has (an RVTools export, a CSV) is
   read by the manager; this page shows what the list alone says, and, once
   a connection exists, matches its rows to the connection's VMs, previews
   what applying it would do, and applies it. One panel of the Add page
   (#/add/list); nothing of it is on the daily pages. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  // tx: the console's words for an id the manager sends (a state, a flag);
  // the manager's own text when the console has none.
  function tx(prefix, id, fallback) { return HC.hasText(prefix + id) ? t(prefix + id) : (fallback || id); }
  var STATES = ['refused', 'ambiguous', 'unmatched', 'add', 'update', 'not-planned', 'same', 'skip'];
  var STATE_TONE = { add: 'info', update: 'info', same: 'ok', 'not-planned': 'neutral', skip: 'neutral', ambiguous: 'warn', unmatched: 'warn', refused: 'bad' };
  var VERDICTS = [['tested', 'ok'], ['untested', 'warn'], ['as-is', 'neutral'], ['not-known', 'neutral']];
  var ROUTES = ['agentless', 'agent', 'off'];
  var PAGE = 100;

  HC.plan = { make: function (K) {
    var A = K.A;
    function X() { return A.plan || (A.plan = { lists: null, max: 0, maxBytes: 0, loading: null, err: null, at: 0, one: null, up: { busy: false, err: '' }, f: { conn: '', state: '', q: '', page: 1, start: false }, pre: null, apply: null }); }
    function mb(n) { return C.size((n || 0) * 1048576); }
    function may() { return K.feat('plans') && K.can('plans'); }

    // ------------------------------------------------------------ data
    function loadLists(force) {
      var x = X();
      if (x.loading) return x.loading;
      if (!force && x.lists && Date.now() - x.at < 15000) return null;
      x.loading = K.api('/api/plans').then(function (r) { x.lists = r.plans || []; x.max = r.max || 0; x.maxBytes = r.max_bytes || 0; x.err = null; },
        function (e) { x.err = e; }).then(function () { x.loading = null; x.at = Date.now(); K.requestRender(); });
      return x.loading;
    }
    function loadOne(id) {
      var x = X();
      if (x.one && x.one.id === id) return;
      x.one = { id: id, data: null, err: null }; x.pre = null; x.apply = null;
      var one = x.one;
      K.api('/api/plans/' + enc(id)).then(function (r) { one.data = r; }, function (e) { one.err = e; }).then(function () { K.requestRender(); });
    }
    // conns: the connections the page already has (the state an admin
    // reads, the list an operator reads): no call of its own.
    function conns() { return ((A.S && A.S.connections) || []).filter(function (c) { return K.isSource(c); }).sort(function (a, b) { return C.compareNames(a.name, b.name); }); }
    // preview: what applying the list to the chosen connection would do
    // (a GET: nothing changes). refresh: list the connection's VMs again.
    function preview(refresh) {
      var x = X(), f = x.f, id = x.one && x.one.id;
      if (!id || !f.conn) return null;
      var p = x.pre = { conn: f.conn, loading: true, data: x.pre && x.pre.conn === f.conn ? x.pre.data : null, err: null };
      var qs = 'connection=' + enc(f.conn) + (f.state ? '&state=' + enc(f.state) : '') + (f.q ? '&q=' + enc(f.q) : '') + '&page=' + f.page + '&page_size=' + PAGE + (refresh ? '&refresh=1' : '');
      return K.api('/api/plans/' + enc(id) + '/preview?' + qs)
        .then(function (r) { p.data = r; }, function (e) { p.err = e; p.data = null; }).then(function () { p.loading = false; if (X().pre === p) K.requestRender(); });
    }
    // send: a file to the manager as it is. replace: the list it is a newer
    // export of.
    function send(file, replace) {
      var x = X();
      if (!file) return;
      if (x.maxBytes && file.size > x.maxBytes) { x.up = { busy: false, err: t('pl.up.tooBig', { size: C.size(file.size), max: C.size(x.maxBytes) }) }; K.render(); return; }
      x.up = { busy: true, err: '', name: file.name };
      K.render();
      var rd = new root.FileReader();
      rd.onerror = function () { x.up = { busy: false, err: t('pl.up.unread') }; K.render(); };
      rd.onload = function () {
        K.api('/api/plans?name=' + enc(file.name) + (replace ? '&replace=' + enc(replace) : ''), { method: 'POST', raw: rd.result }).then(function (r) {
          x.up = { busy: false, err: '' }; x.one = { id: r.id, data: r, err: null }; x.pre = null; x.apply = null; x.f.state = ''; x.f.page = 1;
          loadLists(true);
          U.toast(t(replace ? 'pl.up.replaced' : 'pl.up.done', { n: r.rows }), 'ok');
          K.go(K.hashWith('/add/list', { list: r.id, conn: x.f.conn }));
          K.render();
        }, function (e) { x.up = { busy: false, err: e.message }; K.render(); });
      };
      rd.readAsArrayBuffer(file);
    }
    function picker(id, label, replace, variant) {
      var x = X();
      var pick = el('input', { type: 'file', accept: '.xlsx,.csv,.zip,.txt,.tsv', class: 'sr-only', id: id, key: id, disabled: x.up.busy });
      pick.addEventListener('change', function () { var f = pick.files && pick.files[0]; pick.value = ''; send(f, replace); });
      return [pick, el('label', { for: id, class: 'btn btn-' + (variant || 'secondary') + ' btn-sm' + (x.up.busy ? ' is-busy' : ''), tabindex: '0', role: 'button', 'data-plan-pick': replace || 'new', 'aria-disabled': x.up.busy ? 'true' : null,
        on: { keydown: function (e) { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pick.click(); } } } }, icon(replace ? 'refresh' : 'up'), el('span', { class: 'btn-label' }, label))];
    }

    // ------------------------------------------------------------ the lists
    function listsBlock() {
      var x = X();
      loadLists();
      var box = el('div', { class: 'plan-lists', 'data-plan-lists': x.lists ? String(x.lists.length) : '' });
      box.appendChild(el('p', { class: 'muted' }, t('pl.intro')));
      box.appendChild(el('div', { class: 'row' }, picker('plan-file', t('pl.up.pick'), '', 'primary'),
        x.up.busy ? el('span', { class: 'small muted', role: 'status' }, t('pl.up.reading', { name: x.up.name })) : null));
      box.appendChild(el('p', { class: 'small muted' }, U.tf('pl.up.kinds', { example: el('a', { href: '/ui/example-list.csv', download: 'example-list.csv', 'data-list-example': '' }, t('pl.up.example')) })));
      if (x.up.err) box.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-plan-refusal': '1' }, icon('alert'), x.up.err));
      if (x.err) box.appendChild(U.problem(t('pl.lists.err'), x.err.message, null, [button(t('act.retry'), { variant: 'secondary', size: 'sm', onClick: function () { return loadLists(true); } })]));
      else if (!x.lists) box.appendChild(U.skeleton(1, t('pl.lists.loading')));
      else if (x.lists.length) {
        box.appendChild(el('h3', { class: 'acct-k' }, t('pl.lists.title')));
        box.appendChild(el('ul', { class: 'plain-list' }, x.lists.map(function (p) {
          return el('li', { class: 'plain-row', 'data-plan-list': p.id },
            el('span', null, el('a', { href: K.hashWith('/add/list', { list: p.id }) }, el('strong', null, p.name)), ' ',
              el('span', { class: 'small muted' }, tn('pl.lists.rows', p.rows, { n: p.rows }) + ' · ' + C.when(p.updated || p.created, Date.now()) + (p.account ? ' · ' + p.account : ''))),
            U.linkButton(t('pl.lists.open'), K.hashWith('/add/list', { list: p.id }), { variant: 'secondary', size: 'sm' }));
        })));
        if (x.max && x.lists.length >= x.max) box.appendChild(el('p', { class: 'small muted' }, t('pl.lists.full', { n: x.max })));
      }
      return box;
    }

    // ------------------------------------------------------------ what the list says
    function assessment(p) {
      var a = p.assessment || {}, box = el('div', { class: 'plan-assess', 'data-plan-assess': p.id });
      box.appendChild(U.callout('info', t('pl.basisTitle'), el('p', null, t('pl.basis')), { cls: 'callout-sm', role: 'note' }));
      if (p.changes) {
        var ch = p.changes, names = function (k, l, n) { return l && l.length ? el('p', { class: 'small' }, t(k), ' ', l.join(', '), l.length < n ? ' …' : '') : null; };
        box.appendChild(U.callout('info', t('pl.ch.title', { v: p.version }), [el('p', { 'data-plan-changes': '1' }, t('pl.ch.line', { added: ch.added, changed: ch.changed, removed: ch.removed, same: ch.same })),
          names('pl.ch.added', ch.added_names, ch.added), names('pl.ch.changed', ch.changed_names, ch.changed), names('pl.ch.removed', ch.removed_names, ch.removed),
          el('p', { class: 'small muted' }, t('pl.ch.note'))], { cls: 'callout-sm', role: 'status' }));
      }
      var disk = [];
      if (a.provisioned_known) disk.push(t('pl.disk.prov', { size: mb(a.provisioned_mb) }) + (a.provisioned_known < a.machines ? ' ' + t('pl.saidFor', { n: a.provisioned_known }) : ''));
      if (a.used_known) disk.push(t('pl.disk.used', { size: mb(a.used_mb) }));
      if (a.guest_used_known) disk.push(t('pl.disk.guest', { size: mb(a.guest_used_mb) }));
      var left = [a.templates ? tn('pl.out.templates', a.templates, { n: a.templates }) : '', a.placeholders ? tn('pl.out.placeholders', a.placeholders, { n: a.placeholders }) : '', a.no_disks ? tn('pl.out.noDisks', a.no_disks, { n: a.no_disks }) : ''].filter(Boolean);
      var row = function (k, v) { return el('div', { class: 'dl-row' }, el('dt', { class: 'muted' }, k), el('dd', null, v)); };
      box.appendChild(el('dl', { class: 'plan-facts' },
        row(t('pl.f.machines'), el('span', { 'data-plan-machines': String(a.machines || 0) }, tn('pl.f.machinesN', a.machines || 0, { n: a.machines || 0 }) + ' · ' +
          t('pl.f.power', { on: a.powered_on || 0, off: a.powered_off || 0 }) + (a.suspended ? ' · ' + t('pl.f.suspended', { n: a.suspended }) : '') + (a.power_unknown ? ' · ' + t('pl.f.powerUnknown', { n: a.power_unknown }) : ''))),
        row(t('pl.f.size'), t('pl.f.sizeText', { cpus: a.cpus || 0, mem: mb(a.memory_mb) })),
        row(t('pl.f.disk'), disk.length ? disk.join(' · ') : t('pl.f.diskNone')),
        left.length ? row(t('pl.f.left'), left.join(' · ')) : null,
        row(t('pl.f.proof'), el('span', null, VERDICTS.map(function (v) { var n = (a.verdicts || {})[v[0]] || 0; return n ? el('span', { class: 'plan-count' }, U.badge(v[1], t('pl.v.' + v[0])), ' ' + n + ' ') : null; }))),
        row(t('pl.f.route'), ROUTES.map(function (r) { var n = (a.routes || {})[r] || 0; return n ? tn('pl.r.' + r, n, { n: n }) : ''; }).filter(Boolean).join(' · ') || '—')));
      if ((a.systems || []).length) {
        box.appendChild(el('h3', { class: 'acct-k' }, t('pl.sys.title')));
        box.appendChild(el('div', { class: 'table-wrap' }, el('table', { class: 'table plan-table', 'data-plan-systems': String(a.systems.length) },
          el('thead', null, el('tr', null, ['pl.sys.system', 'pl.sys.proof', 'pl.sys.machines', 'pl.sys.disk', 'pl.sys.note'].map(function (k) { return el('th', { scope: 'col' }, t(k)); }))),
          el('tbody', null, a.systems.map(function (s) {
            var tone = (VERDICTS.filter(function (v) { return v[0] === s.verdict; })[0] || [0, 'neutral'])[1];
            return el('tr', null, el('td', { class: 'cell-name' }, s.system), el('td', null, U.badge(tone, tx('pl.v.', s.verdict))), el('td', null, String(s.machines)),
              el('td', { class: 'small' }, s.provisioned_mb ? mb(s.provisioned_mb) : '—'), el('td', { class: 'small muted server-text' }, s.note || ''));
          })))));
        box.appendChild(el('p', { class: 'small muted', 'data-plan-legend': '1' }, VERDICTS.filter(function (v) { return (a.verdicts || {})[v[0]] && HC.hasText('pl.v.' + v[0] + '.what'); }).map(function (v) { return t('pl.v.' + v[0] + '.what'); }).join(' ')));
      }
      if ((a.flags || []).length) {
        box.appendChild(el('h3', { class: 'acct-k' }, t('pl.flags.title')));
        box.appendChild(el('ul', { class: 'plain-list', 'data-plan-flags': String(a.flags.length) }, a.flags.map(function (f) {
          return el('li', { class: 'plain-row' }, el('span', null, tx('pl.flag.', f.flag, f.text)), el('strong', null, tn('pl.f.machinesN', f.machines, { n: f.machines })));
        })));
      }
      var notes = (p.notes || []).slice();
      if ((p.missing_columns || []).length) notes.push(t('pl.cols.missing', { cols: p.missing_columns.join(', ') }));
      if (a.problems) notes.push(tn('pl.cols.problems', a.problems, { n: a.problems }));
      if (notes.length) {
        box.appendChild(el('h3', { class: 'acct-k' }, t('pl.notes.title')));
        box.appendChild(el('ul', { class: 'dl-list small', 'data-plan-notes': String(notes.length) }, notes.map(function (n) { return el('li', { class: 'server-text' }, n); })));
      }
      box.appendChild(el('details', { class: 'plan-unknown' }, el('summary', null, t('pl.unk.title')),
        el('ul', { class: 'dl-list small' }, (a.unknown || []).map(function (s, i) { return el('li', null, tx('pl.unk.', String(i), s)); }))));
      return box;
    }

    // ------------------------------------------------------------ match, preview, apply
    function detail(it) {
      var parts = [];
      if (it.reason) parts.push(el('span', { class: 'server-text' }, it.reason));
      if (it.off) parts.push(el('span', { 'data-plan-off': '1' }, t('setup.off')));
      var gets = (it.addresses || []).filter(function (a) { return a.address; }).map(function (a) { return a.address; });
      if (gets.length) parts.push(el('span', { 'data-plan-addr': gets.join(' ') }, t('addr.sum.set', { addrs: gets.join(', ') })));
      if ((it.changes || []).length) parts.push(el('span', { class: 'server-text' }, it.changes.join('; ')));
      (it.notes || []).forEach(function (n) { parts.push(el('span', { class: 'small muted server-text' }, n)); });
      return parts.length ? parts.map(function (p) { return el('div', null, p); }) : '';
    }
    // would: what applying the list does, a sentence for what it adds and one for what it changes.
    function would(cn) { return ['add', 'update'].filter(function (s) { return cn[s]; }).map(function (s) { return tn('pl.m.would.' + s, cn[s], { n: cn[s] }); }); }
    function previewBlock(p) {
      var x = X(), f = x.f, pre = x.pre, box = el('div', { class: 'plan-match', 'data-plan-match': f.conn || '' });
      var cs = conns();
      if (!cs.length) { box.appendChild(el('p', { class: 'muted' }, t('pl.m.noConn'), ' ', el('a', { href: '#/add' }, t('pl.m.noConnLink')))); return box; }
      var again = function () { f.page = 1; x.apply = null; K.replaceHash(K.hashWith('/add/list', { list: p.id, conn: f.conn })); return preview(); };
      box.appendChild(el('div', { class: 'row' },
        U.field(t('pl.m.conn'), U.select(f, 'conn', [['', t('pl.m.choose')]].concat(cs.map(function (c) { return [c.name, c.name]; })), { key: 'plan-conn', onChange: function () { f.state = ''; x.pre = null; again(); K.render(); } }), { cls: 'field-inline' })));
      if (!f.conn) { box.appendChild(el('p', { class: 'small muted' }, t('pl.m.hint'))); return box; }
      if (!pre) { preview(); pre = x.pre; }
      if (pre.err) { box.appendChild(U.problem(t('pl.m.err'), pre.err.message, null, [button(t('act.retry'), { variant: 'secondary', size: 'sm', onClick: again })])); return box; }
      var o = pre.data;
      if (!o) { box.appendChild(U.skeleton(3, t('pl.m.matching'))); return box; }
      var cn = o.counts || {}, todo = (cn.add || 0) + (cn.update || 0);
      box.appendChild(el('p', { class: 'small muted', 'data-plan-listed': '1' }, t('pl.m.listed', { conn: o.connection, when: C.when(o.listed_at, Date.now()) }), ' ',
        button(t('pl.m.relist'), { variant: 'quiet', size: 'sm', icon: 'refresh', key: 'plan-relist', disabled: K.offline(), onClick: function () { return preview(true); } })));
      // What an apply would do, in a sentence; then the states as filters. One that was ordered says itself what it does,
      // until the rows were matched again after it.
      var ran = x.apply && x.apply.done && !x.apply.matched;
      if (!ran) box.appendChild(el('p', { 'data-plan-todo': String(todo) }, el('strong', null, todo ? would(cn).join(' ') : t('pl.m.nothing'))));
      (ran ? [] : o.waves || []).forEach(function (w) {
        box.appendChild(el('p', { class: 'small', 'data-plan-wave': w.name }, t(w.make ? 'pl.w.make' : w.exists ? 'pl.w.exists' : 'pl.w.missing', { wave: w.name, n: w.machines }),
          w.make && w.window_start ? ' ' + t('pl.w.window', { from: C.when(w.window_start, Date.now()), to: C.when(w.window_end, Date.now()) }) : '',
          w.note ? el('span', { class: 'muted server-text' }, ' ' + w.note) : null));
      });
      (ran ? [] : o.destinations || []).forEach(function (d) {
        box.appendChild(el('p', { class: 'small', 'data-plan-dest': d.destination }, t('pl.d.line', { dest: d.destination, n: d.machines, cpus: d.cpus, mem: mb(d.memory_mb), disk: mb(d.disk_mb) })));
      });
      var chip = function (s, n, label) {
        return el('button', { type: 'button', class: 'chip' + (s === 'refused' ? ' chip-problem' : s === 'ambiguous' || s === 'unmatched' ? ' chip-you' : ''), 'aria-pressed': f.state === s ? 'true' : 'false', key: 'plan-chip-' + (s || 'all'), 'data-plan-chip': s || 'all',
          on: { click: function () { f.state = s; f.page = 1; preview(); K.render(); } } }, label, el('span', { class: 'chip-n' }, String(n)));
      };
      var total = STATES.reduce(function (n, s) { return n + (cn[s] || 0); }, 0);
      box.appendChild(el('div', { class: 'chips', role: 'group', 'aria-label': t('pl.m.filter') }, [chip('', total, t('pl.st.all'))].concat(STATES.filter(function (s) { return cn[s]; }).map(function (s) { return chip(s, cn[s], t('pl.st.' + s)); }))));
      if (f.state && HC.hasText('pl.st.' + f.state + '.what')) box.appendChild(el('p', { class: 'small muted' }, t('pl.st.' + f.state + '.what')));
      var items = o.items || [];
      if (items.length) box.appendChild(el('div', { class: 'table-wrap' + (pre.loading ? ' is-loading' : '') }, el('table', { class: 'table plan-table', 'data-plan-items': String(items.length) },
        el('thead', null, el('tr', null, ['pl.c.row', 'pl.c.state', 'pl.c.wave', 'pl.c.dest', 'pl.c.detail'].map(function (k) { return el('th', { scope: 'col' }, t(k)); }))),
        el('tbody', null, items.map(function (it) {
          return el('tr', { 'data-plan-item': it.key, 'data-plan-state': it.state },
            el('td', { class: 'cell-name' }, it.job ? el('a', { class: 'row-name', href: '#/machine/' + enc(it.job) }, it.name) : el('span', { class: 'row-name' }, it.name),
              it.ref ? el('div', { class: 'cell-sub' }, (it.vm ? it.vm + ' · ' : '') + it.ref + (it.by ? ' · ' + tx('pl.by.', it.by) : '')) : null),
            el('td', null, U.badge(STATE_TONE[it.state] || 'neutral', tx('pl.st.', it.state))),
            el('td', null, it.wave || '—'),
            el('td', null, it.destination || '—', it.decided ? el('div', { class: 'cell-sub server-text' }, it.decided) : null),
            el('td', { class: 'small' }, detail(it)));
        })))));
      else box.appendChild(el('p', { class: 'muted small' }, t('table.noneTitle')));
      var pages = Math.ceil((o.total || 0) / (o.page_size || PAGE));
      if (pages > 1) box.appendChild(el('div', { class: 'add-more' }, el('span', { class: 'muted small' }, t('pl.m.page', { page: o.page, pages: pages, n: o.total })),
        el('span', { class: 'row' }, button(t('pl.m.prev'), { variant: 'secondary', size: 'sm', key: 'plan-prev', disabled: o.page <= 1, onClick: function () { f.page = o.page - 1; return preview(); } }),
          button(t('pl.m.next'), { variant: 'secondary', size: 'sm', key: 'plan-next', disabled: o.page >= pages, onClick: function () { f.page = o.page + 1; return preview(); } }))));
      // Apply.
      var ap = x.apply;
      if (ap && ap.done) box.appendChild(applied(ap));
      else if (K.can('jobs.create')) {
        if (ap && ap.err) box.appendChild(U.problem(t('pl.a.err'), ap.err, null, null));
        if (cn.add) box.appendChild(U.checkbox(f, 'start', t('pl.a.start'), t('pl.a.startHint'), { key: 'plan-start' }));
        // Those that are switched off: their new VMs stay off too, unless this is ticked.
        if (o.off) box.appendChild(el('div', { 'data-plan-off-n': String(o.off) }, U.checkbox(f, 'start_off', tn('inv.startOff', o.off, { n: o.off }), t('inv.startOffHint'), { key: 'plan-start-off' })));
        box.appendChild(el('div', { class: 'row' }, button(todo ? t('pl.a.do', { what: ['add', 'update'].filter(function (s) { return cn[s]; }).map(function (s) { return t('pl.a.do.' + s, { n: cn[s] }); }).join(', ') }) : t('pl.a.none'), { variant: 'primary', key: 'plan-apply', disabled: !todo || K.offline(), onClick: function () {
          var lines = would(cn);
          (o.waves || []).forEach(function (w) { if (w.make) lines.push(t('pl.w.make', { wave: w.name, n: w.machines })); });
          var skipped = (cn.refused || 0) + (cn.ambiguous || 0) + (cn.unmatched || 0);
          if (skipped) lines.push(tn('pl.a.skipped', skipped, { n: skipped }));
          lines.push(t(f.start && cn.add ? 'pl.a.sourceCopy' : 'pl.a.source'));
          return U.dialog({ title: t('pl.a.title', { conn: o.connection }), intro: t('pl.a.intro'), lines: lines, icon: 'plus', confirm: t('pl.a.confirm') }).then(function (ok) {
            if (!ok) return;
            var key = 'plan-' + p.id + '-' + p.version + '-' + Date.now().toString(36);
            var body = { connection: f.conn, key: key };
            // Ticked: the set-up of the Add page's batch, started at once.
            if (f.start) body.setup = { interval_min: 60, auto_start: true, source_after: '', freeze: true, start_destination: true, off_stays_off: true, path: 'auto' };
            // Without a set-up of its own the manager's stands (plan.go, planSetup): this is that, with the new VMs of these started too.
            if (o.off && f.start_off) { body.setup = body.setup || { freeze: true, start_destination: true, path: 'auto' }; delete body.setup.off_stays_off; }
            return K.api('/api/plans/' + enc(p.id) + '/apply', { method: 'POST', body: body }).then(function (r) {
              x.apply = { done: r, batch: null, conn: f.conn }; watch(x.apply); K.render();
            }, function (e) { x.apply = { err: e.message }; K.render(); });
          });
        } })));
      }
      return box;
    }
    // watch: the batch that adds the machines, until it is over or the
    // person has left this page.
    function watch(ap) {
      var id = ap.done && ap.done.batch, match = function () { (preview() || Promise.resolve()).then(function () { ap.matched = true; K.requestRender(); }); };
      if (!id) return match();
      var again = function () {
        if (X().apply !== ap || !/^#\/add\/list/.test(String(root.location.hash || ''))) return;
        K.api('/api/jobs/batch/' + enc(id)).then(function (b) {
          ap.batch = b; K.requestRender();
          if (b.state === 'running') root.setTimeout(again, 2000);
          else match();
        }, function () { root.setTimeout(again, 5000); });
      };
      again();
    }
    function applied(ap) {
      var r = ap.done, b = ap.batch, lines = [];
      if ((r.waves_made || []).length) lines.push(el('p', { 'data-plan-waves-made': String(r.waves_made.length) }, t('pl.done.waves', { waves: r.waves_made.join(', ') })));
      if (r.updated) lines.push(el('p', null, tn('pl.done.updated', r.updated, { n: r.updated })));
      if (r.batch) lines.push(el('p', { class: 'server-text', 'data-plan-batch': b ? b.state : 'running', role: 'status' }, b ? b.progress : t('pl.done.adding', { n: (r.counts || {}).add || 0 })));
      if (b && b.refused) {
        var no = (b.items || []).filter(function (i) { return i.state === 'refused'; });
        lines.push(el('p', { class: 'small' }, tn('pl.done.refused', b.refused, { n: b.refused })),
          U.refusals(no.map(function (i) { return { name: i.name, reason: i.reason }; }), { class: 'dl-list small', 'data-plan-refused': String(no.length) }));
      }
      return U.callout(b && b.refused ? 'warn' : 'ok', t('pl.done.title'), lines, { role: 'status', actions: [U.linkButton(t('nav.machines'), K.hashWith('/machines', { view: 'table' }), { variant: 'secondary', size: 'sm', icon: 'lanes' })] });
    }

    // ------------------------------------------------------------ the panel
    function panel(r) {
      var x = X(), q = (r && r.q) || {};
      var head = el('div', { class: 'plan-head' }, el('h2', { class: 'card-title' }, icon('list'), ' ', t('pl.title')));
      var box = el('div', { class: 'plan-panel', 'data-plan': q.list || '' }, head);
      if (!may()) { box.appendChild(el('p', { class: 'muted' }, t('pl.notHere'))); return box; }
      if (!q.list) {
        x.one = null;
        box.appendChild(listsBlock());
        box.appendChild(el('p', { class: 'small muted' }, t('pl.how')));
        return box;
      }
      loadOne(q.list);
      loadLists();
      if (q.conn && !x.f.conn) x.f.conn = q.conn;
      var one = x.one;
      box.appendChild(el('p', null, el('a', { href: '#/add/list', class: 'small' }, t('pl.back'))));
      if (one.err) { box.appendChild(U.problem(t('pl.one.err'), one.err.message, null, [U.linkButton(t('pl.back'), '#/add/list', { variant: 'secondary', size: 'sm' })])); return box; }
      if (!one.data) { box.appendChild(U.skeleton(4, t('pl.one.loading'))); return box; }
      var p = one.data;
      head.appendChild(el('p', { class: 'muted small', 'data-plan-name': p.name }, p.name + ' · ' + tn('pl.lists.rows', p.rows, { n: p.rows }) + ' · ' + t('pl.one.version', { v: p.version }) + ' · ' + C.when(p.updated || p.created, Date.now())));
      var s1 = [assessment(p), el('div', { class: 'row' },
        button(t('pl.csv'), { variant: 'secondary', size: 'sm', icon: 'download', key: 'plan-csv', onClick: function () { K.download('/api/plans/' + enc(p.id) + '/csv', 'hcimig-list-' + p.id + '.csv'); } }),
        K.can('jobs.create') ? picker('plan-file-again', t('pl.up.again'), p.id) : null,
        K.can('jobs.create') ? button(t('pl.remove'), { variant: 'quiet', size: 'sm', icon: 'trash', key: 'plan-remove', onClick: function () {
          return U.dialog({ title: t('pl.rm.title', { name: p.name }), intro: t('pl.rm.intro'), icon: 'trash', confirm: t('pl.remove') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/plans/' + enc(p.id), { method: 'DELETE' }).then(function () { x.one = null; x.pre = null; loadLists(true); K.go('#/add/list'); }, function (e) { K.failToast(e, 'pl.rm.err'); });
          });
        } }) : null),
        x.up.busy ? el('p', { class: 'small muted', role: 'status' }, t('pl.up.reading', { name: x.up.name })) : null,
        x.up.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-plan-refusal': '1' }, icon('alert'), x.up.err) : null,
        el('p', { class: 'small muted' }, t('pl.csvHint'))];
      box.appendChild(K.addSteps(
        K.addStep(t('pl.s1'), s1),
        K.addStep(t('pl.s2'), [el('p', { class: 'muted' }, t('pl.s2text')), previewBlock(p)], { main: true })));
      return box;
    }
    // link: the quiet way in, under the kinds of the Add page.
    function link() {
      if (!may()) return null;
      return el('p', { class: 'small muted', 'data-plan-link': '1' }, t('pl.link.ask'), ' ', el('a', { href: '#/add/list' }, t('pl.link')));
    }
    return { panel: panel, link: link };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
