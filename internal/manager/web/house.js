/* hcimig console: housekeeping in Settings (docs G, the manager's network,
   the time zone of job names). The archive and its list, the backup and the
   staged restore, the audit record, the manager's address with the
   confirm-within-60-seconds rule, the time zone. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  function put(n, c) { clear(n); if (c) [].concat(c).forEach(function (x) { if (x) n.appendChild(x); }); return n; }
  function head(iconName, titleKey, introKey, id) {
    return el('div', { class: 'set-card-head' }, el('span', { class: 'tile-icon tone-info', 'aria-hidden': 'true' }, icon(iconName)),
      el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: id }, t(titleKey)), introKey ? el('p', { class: 'muted small' }, t(introKey)) : null));
  }
  function browserZone() { try { return root.Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (e) { return ''; } }

  HC.house = { make: function (K) {
    var A = K.A;
    function opts() { return (A.S && A.S.options) || {}; }
    function saveOption(body, done) {
      return K.api('/api/options', { method: 'POST', body: body }).then(function (r) { if (A.S && A.S.options) Object.assign(A.S.options, r); if (done) done(r); K.render(); return r; },
        function (e) { K.failToast(e, 'err.action'); throw e; });
    }

    // ---------------------------------------------------------- archive
    function archiveCard() {
      var f = A.forms.arch || (A.forms.arch = { days: String(opts().archive_after_days || 30), err: '' });
      var card = el('section', { class: 'card set-card', 'data-archive-card': '1', 'aria-labelledby': 'arch-t' }, head('box', 'hk.arch.title', 'hk.arch.intro', 'arch-t'));
      var save = button(t('hk.save'), { variant: 'secondary', size: 'sm', key: 'arch-save', onClick: function () {
        var d = String(f.days).trim();
        if (!/^\d+$/.test(d) || +d < 1 || +d > 3650) { f.err = t('hk.arch.daysBad'); K.render(); return null; }
        f.err = '';
        return saveOption({ archive_after_days: +d }, function () { U.toast(t('hk.arch.saved', { n: +d }), 'ok'); }).catch(function (e) { f.err = e.message; K.render(); });
      } });
      card.appendChild(U.field(t('hk.arch.days'), el('div', { class: 'row' }, U.input(f, 'days', { inputmode: 'numeric', key: 'arch-days', onEnter: function () { save.click(); } }), el('span', { class: 'muted small' }, t('hk.arch.daysUnit')), save),
        { hint: t('hk.arch.daysHint'), error: f.err }));
      card.appendChild(el('div', { class: 'row' }, U.linkButton(t('hk.arch.open'), '#/archive', { variant: 'secondary', size: 'sm', icon: 'box', key: 'arch-open' }),
        button(t('hk.arch.now'), { variant: 'quiet', size: 'sm', key: 'arch-now', onClick: function () {
          return K.api('/api/archive/run', { method: 'POST' }).then(function (r) { U.toast(r.archived ? tn('hk.arch.did', r.archived, { n: r.archived }) : t('hk.arch.none'), 'ok'); A.archive = null; K.load(); }, function (e) { K.failToast(e, 'err.action'); });
        } })));
      return card;
    }
    function archiveScreen(r) {
      var q = (r && r.q) || {};
      var f = A.forms.archList || (A.forms.archList = { q: q.q || '', wave: q.wave || '' });
      var key = f.q + '|' + f.wave;
      var X = A.archive && A.archive.key === key ? A.archive : (A.archive = { key: key, items: [], total: null, loading: null, err: null });
      var fetch = function () {
        if (X.loading) return;
        X.loading = K.api('/api/archive?q=' + enc(f.q) + '&wave=' + enc(f.wave) + '&offset=' + X.items.length + '&limit=100').then(function (res) {
          X.loading = null; if (A.archive !== X) return;
          X.items = X.items.concat(res.items || []); X.total = res.total; X.err = null; K.render();
        }, function (e) { X.loading = null; X.err = e; K.render(); });
      };
      if (X.total == null && !X.loading && !X.err) fetch();
      var page = el('div', { class: 'page page-archive' }, K.back('#/settings?g=house', t('set.g.house')));
      page.appendChild(el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t('hk.arch.list')),
        el('p', { class: 'page-sub', 'data-archive-total': X.total == null ? '' : String(X.total) }, X.total == null ? t('common.loading') : f.q || f.wave ? (X.total ? tn('hk.arch.found', X.total, { n: X.total }) : '') : tn('hk.arch.sub', X.total, { n: X.total, days: opts().archive_after_days || 30 })))));
      var timer = null;
      var go = function () { A.archive = null; K.replaceHash(K.hashWith('/archive', { q: f.q, wave: f.wave })); K.render(); };
      var s = U.input(f, 'q', { type: 'search', placeholder: t('hk.arch.searchPh'), key: 'arch-q', onInput: function () { if (timer) root.clearTimeout(timer); timer = root.setTimeout(go, 300); }, onEnter: go });
      s.setAttribute('aria-label', t('hk.arch.searchPh'));
      var ws = K.waves.list() || [];
      page.appendChild(el('div', { class: 'toolbar', role: 'search' }, el('div', { class: 'search' }, icon('search'), s),
        ws.length ? U.field(t('fl.dim.wave'), U.select(f, 'wave', [['', t('hk.arch.anyWave')]].concat(ws.map(function (w) { return [w.name, w.name]; })), { key: 'arch-wave', onChange: go }), { cls: 'field-inline' }) : null));
      if (X.err) { page.appendChild(U.problem(t('hk.arch.err'), X.err.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.archive = null; K.render(); } })])); return page; }
      if (X.total == null) { page.appendChild(el('div', { class: 'card' }, U.skeleton(4, t('load.archive')))); return page; }
      if (!X.total) { page.appendChild(U.empty('box', t(f.q || f.wave ? 'table.noneTitle' : 'hk.arch.emptyTitle'), t(f.q || f.wave ? 'hk.noneText' : 'hk.arch.emptyText'))); return page; }
      page.appendChild(el('div', { class: 'table-wrap' }, el('table', { class: 'table arch-table', 'data-archive-rows': String(X.items.length) },
        el('thead', null, el('tr', null, ['col.machine', 'col.dest', 'fl.dim.wave', 'hk.arch.done', 'hk.arch.at'].map(function (k) { return el('th', { scope: 'col' }, t(k)); }))),
        el('tbody', null, X.items.map(function (x) {
          var o = x.origin || {};
          return el('tr', { 'data-archived': x.id },
            el('td', { class: 'cell-name' }, el('span', { class: 'row-name' }, x.name), el('div', { class: 'cell-sub' }, [o.site, o.cluster, o.folder].filter(Boolean).join(' · ') || x.source)),
            el('td', null, x.target && x.target.pool ? [x.target.pool_name || x.target.pool, x.target.tenant_name || x.target.tenant].filter(Boolean).join(' / ') : x.destination || '—'),
            el('td', null, x.wave || '—'),
            el('td', { class: 'small' }, C.when(x.done_at, Date.now())),
            el('td', { class: 'small muted' }, C.when(x.archived_at, Date.now())));
        })))));
      if (X.items.length < X.total) page.appendChild(el('div', { class: 'add-more' }, el('span', { class: 'muted small' }, t('hk.arch.showing', { shown: X.items.length, n: X.total })),
        button(t('vs.more', { n: Math.min(100, X.total - X.items.length) }), { variant: 'secondary', size: 'sm', key: 'arch-more', onClick: function () { fetch(); } })));
      page.appendChild(el('p', { class: 'quiet-line small' }, icon('info'), ' ', t('hk.arch.report')));
      return page;
    }

    // ---------------------------------------------- backup and restore
    function backupCard() {
      var card = el('section', { class: 'card set-card', 'data-backup-card': '1', 'aria-labelledby': 'bk-t' }, head('download', 'hk.bk.title', 'hk.bk.intro', 'bk-t'));
      var kept = !!opts().keep_signins;
      // What is in the file is said where a person takes it.
      card.appendChild(el('div', { class: 'row' }, button(t('hk.bk.get'), { variant: 'secondary', size: 'sm', icon: 'download', key: 'bk-get', onClick: function () {
        return U.dialog({ title: t('hk.bk.askTitle'), intro: t(kept ? 'hk.bk.warnKept' : 'hk.bk.warn'), lines: [t('hk.bk.warnTitle')], icon: 'key', confirm: t('hk.bk.getIt') }).then(function (ok) { if (ok) K.download('/api/backup', 'hcimig-backup.json'); });
      } })));
      // Restore: the file is checked and staged; it applies at the next start.
      var R = A.restore || (A.restore = { staged: null, err: null });
      var pick = el('input', { type: 'file', accept: 'application/json,.json', class: 'sr-only', id: 'rs-file', key: 'rs-file' });
      pick.addEventListener('change', function () {
        var file = pick.files && pick.files[0];
        if (!file) return;
        var rd = new root.FileReader();
        rd.onload = function () {
          var body;
          try { body = JSON.parse(String(rd.result || '')); } catch (e) { R.err = t('hk.rs.notJson'); K.render(); return; }
          U.dialog({ title: t('hk.rs.askTitle'), intro: t('hk.rs.askIntro'), lines: [file.name], icon: 'alert', confirm: t('hk.rs.stage') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/restore', { method: 'POST', body: body }).then(function (r) { R.staged = r; R.err = null; K.render(); }, function (e) { R.err = C.managerText(e.message); K.render(); });
          });
        };
        rd.readAsText(file);
        pick.value = '';
      });
      card.appendChild(el('div', { class: 'hk-restore' }, el('h4', { class: 'acct-k' }, t('hk.rs.title')), R.staged ? null : el('p', { class: 'small muted' }, t('hk.rs.intro')),
        R.staged ? U.callout(R.staged.note ? 'warn' : 'ok', t('hk.rs.staged'), el('div', null, el('p', { 'data-restore-applies': '1' }, tn('hk.rs.what', R.staged.jobs, { n: R.staged.jobs, archived: R.staged.archived, id: R.staged.manager_id })),
          R.staged.note ? el('p', { class: 'server-text', 'data-restore-note': '1' }, C.managerText(R.staged.note)) : null), { icon: 'clock', role: 'status' }) : null,
        R.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-restore-refusal': '1' }, icon('alert'), R.err) : null,
        el('div', { class: 'row' }, pick, el('label', { for: 'rs-file', class: 'btn btn-secondary btn-sm', tabindex: '0', role: 'button', 'data-restore-pick': '1',
          on: { keydown: function (e) { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); pick.click(); } } } }, icon('refresh'), el('span', { class: 'btn-label' }, t('hk.rs.pick'))))));
      return card;
    }

    // ------------------------------------------------------------ audit
    var FAMILIES = ['job', 'jobs', 'machines', 'wave', 'plan', 'mappings', 'destination', 'connection', 'scp', 'node', 'settings', 'account', 'archive', 'manager', 'api'];
    // dayEdge: a day of the date field (local time) as the instant it starts or ends.
    function dayEdge(d, end) { var x = d ? new Date(d + (end ? 'T23:59:59.999' : 'T00:00:00')) : null; return x && !isNaN(x.getTime()) ? x.toISOString() : ''; }
    function loadAudit(force) {
      var f = A.forms.audit || (A.forms.audit = { family: '', target: '', actor: '', refused: false, limit: 200, from: '', to: '' });
      // The manager filters (round 5, audit.filters): who and what are asked
      // of it, and the next page by "before"; an older one is filtered here.
      var server = K.feat && K.feat('audit.filters');
      // The days asked for (since/until are the manager's from its first audit: no feature to ask for).
      var q = '&q=' + enc(f.target || '') + (server ? '&actor=' + enc(f.actor || '') + '&action_prefix=' + enc(f.family ? f.family + '.' : '') : '') +
        '&since=' + enc(dayEdge(f.from, false)) + '&until=' + enc(dayEdge(f.to, true));
      var key = q + '|' + (server ? '' : f.limit);
      var X = A.audit && A.audit.key === key && !force ? A.audit : (A.audit = { key: key, server: server, entries: null, next: '', loading: null, err: null });
      if (!X.entries && !X.loading && !X.err) fetchAudit(X, server ? 200 : f.limit, q, '');
      return X;
    }
    function fetchAudit(X, limit, q, before) {
      X.loading = K.api('/api/audit?limit=' + limit + q.replace(/&[a-z_]+=(?=&|$)/g, '') + (before ? '&before=' + enc(before) : '')).then(function (r) {
        X.entries = (before ? X.entries || [] : []).concat(r.entries || []); X.next = r.next_before || ''; X.q = q; X.loading = null; K.render();
      }, function (e) { X.err = e; X.loading = null; K.render(); });
    }
    // auditDetail: what an entry keeps beside its name: the settings sent,
    // the names of what changed, the address of a connection (the
    // manager's own words and values).
    function auditDetail(x) {
      var f = x.f || {}, out = [];
      if (f.set && typeof f.set === 'object') Object.keys(f.set).sort().forEach(function (k) { var v = f.set[k]; out.push(k + ' = ' + (v && typeof v === 'object' ? JSON.stringify(v) : String(v))); });
      if (f.changed && f.changed.length) out.push(f.changed.join(', '));
      if (f.driver && /^destination\.(add|change)$/.test(x.action)) out.push(f.driver);
      if (f.kind && /^connection\./.test(x.action)) out.push(f.kind);
      if (f.address) out.push(f.address);
      if (f.user) out.push(f.user);
      if (f.name && /^node\./.test(x.action)) out.push(f.name);
      return out.join(' · ');
    }
    // auditLabel: what was asked, in words. The manager's own id of the
    // action (job.sync, mappings.set) stays as the title on hover and in
    // data-audit; an action nobody named here shows its id as before.
    function auditLabel(a, f) {
      // Until 2026-12-26 machines taken out of a wave or group had the name of its end.
      if (/^(wave|app-group)\.remove$/.test(a || '') && f && f.done !== undefined) a += '-machines';
      // One order for many machines, carried out in the background: its start, and its end before all had their turn.
      var many = /^(machines\.[a-z-]+)\.(start|stop)$/.exec(a || '');
      if (many && HC.hasText('hk.au.a.' + many[1])) return t('hk.au.many.' + many[2], { what: t('hk.au.a.' + many[1]) });
      return HC.hasText('hk.au.a.' + a) ? t('hk.au.a.' + a) : '';
    }
    function auditRows(list) {
      return el('ul', { class: 'audit-list' }, list.map(function (x) {
        var bad = !!x.result, label = auditLabel(x.action, x.f);
        return el('li', { class: 'audit-row' + (bad ? ' is-bad' : ''), 'data-audit': x.action },
          el('span', { class: 'audit-time small muted', title: x.at }, C.when(x.at, Date.now())),
          el('span', { class: 'audit-who' }, icon(x.actor === 'admin' ? 'key' : 'users'), ' ', x.actor),
          el('span', { class: 'audit-what' }, label ? el('span', { class: 'audit-act', title: x.action, 'data-audit-action': 'named' }, label) : el('code', { 'data-audit-action': 'raw' }, x.action), x.target ? [' ', x.name && /^(job|scp|machines|report)\b/.test(x.action) || /^[0-9a-z]{6,}$/.test(x.target) && /^(job|scp)/.test(x.action) ? el('a', { href: '#/machine/' + enc(x.target), title: x.name ? x.target : null }, x.name || x.target) : el('span', { class: 'muted' }, x.name || x.target)] : null),
          bad ? el('span', { class: 'audit-res small bad-text server-text' }, x.result) : null, // an order that was taken is not said to be done: what came of it is on the machine's page
          auditDetail(x) ? el('span', { class: 'audit-detail small muted server-text', 'data-audit-detail': '1' }, auditDetail(x)) : null);
      }));
    }
    function auditCard() {
      var X = loadAudit();
      var card = el('section', { class: 'card set-card', 'data-audit-card': '1', 'aria-labelledby': 'au-t' }, head('shield', 'hk.au.title', 'hk.au.intro', 'au-t'));
      if (X.err) card.appendChild(U.problem(t('hk.au.err'), X.err.message));
      else if (!X.entries) card.appendChild(U.skeleton(3, t('load.audit')));
      else card.appendChild(X.entries.length ? auditRows(X.entries.slice(0, 5)) : el('p', { class: 'muted small' }, t('hk.au.none')));
      card.appendChild(el('div', { class: 'row' }, U.linkButton(t('hk.au.open'), '#/audit', { variant: 'secondary', size: 'sm', icon: 'list', key: 'au-open' })));
      return card;
    }
    function auditScreen() {
      var X = loadAudit(), f = A.forms.audit;
      var page = el('div', { class: 'page page-audit' }, K.back('#/settings?g=house', t('set.g.house')));
      page.appendChild(el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t('hk.au.title')), el('p', { class: 'page-sub' }, t('hk.au.sub')))));
      var all = X.entries || [];
      var actors = all.reduce(function (a, x) { if (a.indexOf(x.actor) < 0) a.push(x.actor); return a; }, f.actor ? [f.actor] : []).sort();
      var redraw = function () { K.render(); };
      var tf = U.input(f, 'target', { type: 'search', placeholder: t('hk.au.targetPh'), key: 'au-target', onEnter: function () { A.audit = null; redraw(); } });
      tf.setAttribute('aria-label', t('hk.au.targetPh'));
      page.appendChild(el('div', { class: 'toolbar audit-tools', role: 'search' },
        el('div', { class: 'search' }, icon('search'), tf),
        U.field(t('hk.au.what'), U.select(f, 'family', [['', t('hk.au.anything')]].concat(FAMILIES.map(function (x) { return [x, t('hk.au.f.' + x)]; })), { key: 'au-family', onChange: redraw }), { cls: 'field-inline' }),
        U.field(t('hk.au.who'), U.select(f, 'actor', [['', t('hk.au.anyone')]].concat(actors.map(function (x) { return [x, x === 'admin' ? t('hk.au.admin') : x]; })), { key: 'au-actor', onChange: redraw }), { cls: 'field-inline' }),
        // The two days of the range stay together when the row wraps.
        el('div', { class: 'audit-range', 'data-audit-range': '1' },
          U.field(t('hk.au.from'), U.input(f, 'from', { type: 'date', key: 'au-from', onInput: redraw }), { cls: 'field-inline' }),
          U.field(t('hk.au.to'), U.input(f, 'to', { type: 'date', key: 'au-to', onInput: redraw }), { cls: 'field-inline' })),
        U.checkbox(f, 'refused', t('hk.au.refusedOnly'), null, { key: 'au-refused', onChange: redraw })));
      if (f.from && f.to && f.from > f.to) { page.appendChild(el('p', { class: 'field-error', role: 'alert', 'data-audit-range-bad': '1' }, icon('alert'), t('hk.au.rangeBad'))); return page; }
      if (X.err) { page.appendChild(U.problem(t('hk.au.err'), X.err.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.audit = null; K.render(); } })])); return page; }
      if (!X.entries) { page.appendChild(el('div', { class: 'card' }, U.skeleton(6, t('load.audit')))); return page; }
      var shown = all.filter(function (x) {
        return (!f.family || x.action.split('.')[0] === f.family || x.action.indexOf(f.family + '.') === 0) && (!f.actor || x.actor === f.actor) && (!f.refused || x.result);
      });
      if (shown.length) page.appendChild(el('p', { class: 'muted small', role: 'status', 'data-audit-shown': String(shown.length) }, shown.length === all.length ? tn('hk.au.countAll', all.length, { n: all.length }) : t('hk.au.countSome', { shown: shown.length, n: all.length })));
      page.appendChild(shown.length ? el('div', { class: 'card audit-card' }, auditRows(shown)) : U.empty('search', t('hk.au.noneTitle'), t((X.server ? X.next : all.length >= f.limit && f.limit < 1000) ? 'hk.au.noneMatch' : 'hk.noneText')));
      if (X.server) { if (X.next) page.appendChild(el('div', { class: 'add-more' }, button(t('hk.au.older'), { variant: 'secondary', size: 'sm', key: 'au-more', onClick: function () { fetchAudit(X, 200, X.q, X.next); } }))); }
      else if (all.length >= f.limit && f.limit < 1000) page.appendChild(el('div', { class: 'add-more' }, button(t('hk.au.more'), { variant: 'secondary', size: 'sm', key: 'au-more', onClick: function () { f.limit = 1000; A.audit = null; K.render(); } })));
      return page;
    }

    // ------------------------------------------------ the manager's network
    function loadNet() {
      var X = A.net || (A.net = { data: null, err: null, loading: null, at: 0 });
      if (!X.loading && Date.now() - X.at > 5000) {
        X.loading = K.api('/api/manager/network').then(function (r) { X.data = r; X.err = null; X.at = Date.now(); X.loading = null; K.requestRender(); },
          function (e) { X.err = e; X.at = Date.now(); X.loading = null; K.requestRender(); });
      }
      return X;
    }
    // How machines call this manager: by its IP, or by a name that a person gives it
    // (/api/manager/address). For every manager, also where the operating system has the
    // network settings, and without anything about other sites.
    function loadName() {
      var X = A.mgrName || (A.mgrName = { data: null, loading: null, at: 0 });
      var over = function () { X.at = Date.now(); X.loading = null; };
      if (!X.loading && Date.now() - X.at > 5000) X.loading = K.api('/api/manager/address').then(function (r) { X.data = r; over(); K.requestRender(); }, over);
      return X;
    }
    function nameBox() {
      if (!K.feat('manager.address')) return null;
      var X = loadName(), N = X.data, f = A.forms.mgrName;
      if (!N) return null;
      var save = function (name, anyway) {
        return K.api('/api/manager/address', { method: 'POST', body: { name: name, anyway: anyway } }).then(function (r) {
          A.forms.mgrName = null; X.data = r; X.at = Date.now(); U.toast(t('hk.name.saved', { at: r.called }), 'ok'); K.render();
        }, function (e) {
          var c = e.status === 409 && (e.body || {}).check;
          if (!f) { K.failToast(e, 'err.action'); return; }
          f.err = c ? t('hk.name.' + c, { name: name, to: (e.body.leads_to || []).join(', '), ip: N.ip || '?' }) : e.message;
          f.anyway = c ? name : ''; K.render();
        });
      };
      var box = el('div', { class: 'stack', 'data-mgr-name': N.name || 'none' }, N.moved ? movedBox(N.moved, 'own') : null,
        U.dl([[t('hk.name.at'), el('span', null, el('b', null, N.called || '—'), N.name && N.ip ? el('span', { class: 'muted' }, ' (' + N.ip + ')') : null)]]));
      if (f) {
        box.appendChild(el('div', { class: 'stack', 'data-form': 'mgrname' },
          U.field(t('hk.name.field'), U.input(f, 'name', { key: 'mgrname-in', placeholder: 'hcimig.example.com' }), { hint: t('hk.name.hint', { ip: N.ip || '?' }), error: f.err || null }),
          el('div', { class: 'row' }, button(t('act.save'), { variant: 'primary', size: 'sm', key: 'mgrname-save', onClick: function () { return save(String(f.name || '').trim(), false); } }),
            f.anyway ? button(t('hk.name.anyway'), { variant: 'secondary', size: 'sm', key: 'mgrname-anyway', onClick: function () { return save(f.anyway, true); } }) : null,
            button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'mgrname-cancel', onClick: function () { A.forms.mgrName = null; K.render(); } }))));
        return box;
      }
      if (!N.name) box.appendChild(el('p', { class: 'muted small' }, t(N.fixed ? 'hk.name.fixed' : 'hk.name.why')));
      box.appendChild(el('div', { class: 'row' },
        button(t(N.name ? 'hk.name.change' : 'hk.name.give'), { variant: 'secondary', size: 'sm', icon: 'gear', key: 'mgrname-open', onClick: function () { A.forms.mgrName = { name: N.name || N.suggest || '', err: '' }; K.render(); } }),
        N.name ? button(t('hk.name.ip'), { variant: 'quiet', size: 'sm', key: 'mgrname-ip', onClick: function () { return save('', false); } }) : null));
      return box;
    }
    // Machines that know this manager only at an address of before (the "moved" of
    // /api/manager/address and /api/wan), by what brings them back.
    function movedBox(mv, kind) {
      var by = {}, l = mv.not || [];
      l.forEach(function (x) { (by[x['do']] = by[x['do']] || []).push(x.name); });
      return U.callout('warn', tn('hk.moved.' + kind, l.length, { n: l.length, was: mv.was }), el('div', { class: 'stack small', 'data-moved': kind },
        kind === 'public' ? el('p', null, t('hk.moved.keep')) : null,
        ['install', 'screen', 'itself'].map(function (d) {
          var names = by[d];
          return names ? el('p', { 'data-moved-do': d }, t('hk.moved.' + d), ' ', el('b', null, names.slice(0, 6).join(', ') + (names.length > 6 ? ' ' + t('hk.moved.more', { n: names.length - 6 }) : '')),
            d === 'install' ? [' ', el('a', { href: '#/add' }, t('hk.moved.cmd'))] : null) : null;
        })), { icon: 'net', cls: 'callout-sm', role: 'note' });
    }
    function networkCard() {
      var X = loadNet(), N = X.data;
      var card = el('section', { class: 'card set-card', 'data-network-card': '1', 'aria-labelledby': 'net-t' }, head('net', 'hk.net.title', X.err && !N || N && N.managed === false ? 'hk.name.intro' : 'hk.net.intro', 'net-t'), nameBox());
      if (X.err && !N) {
        card.appendChild(X.err.status === 409 || X.err.status === 404 ? el('p', { class: 'quiet-line small', 'data-network-os': '1' }, icon('info'), ' ', t('hk.net.os'), ' ', el('span', { class: 'muted server-text' }, X.err.status === 409 ? X.err.message : ''))
          : U.problem(t('hk.net.err'), X.err.message));
        return card;
      }
      if (!N) { card.appendChild(U.skeleton(2, t('load.network'))); return card; }
      var st = N.settings || {}, f = A.forms.net;
      // While they are being changed they stand in the form, and only there.
      if (!f || N.pending) card.appendChild(U.dl([N.managed === false ? null : [t('hk.net.mode'), t(st.net === 'dhcp' ? 'hk.net.dhcp' : 'hk.net.static')], [t('hk.net.addr'), (N.addresses || []).map(function (a) { return a.addr + ' (' + a.nic + ')'; }).join(', ') || st.ip],
        [t('hk.net.gw'), N.gateway || st.gw || '—'], [t('hk.net.dns'), (N.dns || []).join(', ') || el('span', { class: 'warn-text' }, t('hk.net.noDns'))],
        N.managed === false || N.kept ? null : [t('hk.net.kept'), t('hk.net.keptNo')]].filter(Boolean)));
      if (N.managed === false) { card.appendChild(el('p', { class: 'quiet-line small', 'data-network-os': '1' }, icon('info'), ' ', t('hk.net.os'))); return card; } // nothing to change here
      // The manager does not say it rolled back: a change this page saw
      // pending, not kept, and no longer pending after its deadline was.
      if (N.pending) { A.netWasPending = N.pending.rolls_back_at; card.appendChild(pendingBox(N)); return card; }
      var rolled = A.netWasPending && Date.now() > Date.parse(A.netWasPending);
      if (rolled) card.appendChild(el('p', { class: 'warn-text small', 'data-net-rolled': '1' }, t('hk.net.rolledBack')));
      if (!f) { card.appendChild(el('div', { class: 'row' }, button(t('hk.net.change'), { variant: 'secondary', size: 'sm', icon: 'gear', key: 'net-open', onClick: function () { A.forms.net = { net: st.net || 'static', ip: st.ip || '', gw: st.gw || '', dns: st.dns || '', nic: st.nic || '', err: '' }; K.render(); } }))); return card; }
      var form = el('div', { class: 'stack', 'data-form': 'net' },
        el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('hk.net.mode')), U.radios(f, 'net', [['static', t('hk.net.static')], ['dhcp', t('hk.net.dhcp'), t('hk.net.dhcpHint')]], { label: t('hk.net.mode'), key: 'net-mode', onChange: function () { K.render(); } })),
        f.net === 'static' ? U.field(t('hk.net.addr'), U.input(f, 'ip', { key: 'net-ip', placeholder: '192.0.2.50/24' }), { hint: t('hk.net.addrHint') }) : null,
        f.net === 'static' ? U.field(t('hk.net.gw'), U.input(f, 'gw', { key: 'net-gw', placeholder: '192.0.2.1' })) : null,
        f.net === 'static' ? U.field(t('hk.net.dns'), U.input(f, 'dns', { key: 'net-dns', placeholder: '192.0.2.53 192.0.2.54' }), { hint: t('hk.net.dnsHint') }) : null,
        (N.addresses || []).length > 1 ? U.field(t('hk.net.nic'), U.select(f, 'nic', N.addresses.map(function (a) { return [a.nic, a.nic + ' · ' + a.mac]; }), { key: 'net-nic' })) : null,
        f.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-net-refusal': '1' }, icon('alert'), f.err) : null,
        el('div', { class: 'row' }, button(t('hk.net.apply'), { variant: 'primary', size: 'sm', key: 'net-apply', onClick: function () {
          var body = { net: f.net };
          // What is not sent stays; DNS emptied is sent empty and removed.
          if (f.net === 'static') { ['ip', 'gw', 'dns'].forEach(function (k) { var v = String(f[k] || '').trim(); if ((v || k === 'dns') && v !== (st[k] || '')) body[k] = v; }); }
          if (f.nic && f.nic !== st.nic) body.nic = f.nic;
          var moves = body.ip && body.ip.split('/')[0] !== String(st.ip || '').split('/')[0];
          return U.dialog({ title: t('hk.net.askTitle'), intro: t(moves ? 'hk.net.askMove' : 'hk.net.askStay', { ip: body.ip ? body.ip.split('/')[0] : '' }), icon: 'alert', confirm: t('hk.net.applyNow') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/manager/network', { method: 'PUT', body: body }).then(function (r) {
              A.forms.net = null; A.netMove = moves ? body.ip.split('/')[0] : '';
              X.at = 0; X.data = Object.assign({}, N, { pending: { settings: Object.assign({}, st, body), rolls_back_at: r.rolls_back_at } }); K.render();
            }, function (e) { f.err = e.message; K.render(); });
          });
        } }), button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'net-cancel', onClick: function () { A.forms.net = null; K.render(); } })));
      card.appendChild(form);
      return card;
    }
    function pendingBox(N) {
      var at = Date.parse(N.pending.rolls_back_at), left = Math.max(0, Math.round((at - Date.now()) / 1000));
      var where = A.netMove ? root.location.protocol + '//' + A.netMove + (root.location.port ? ':' + root.location.port : '') + '/#/settings?g=manager' : '';
      if (left > 0) root.setTimeout(function () { if (A.net && A.net.data && A.net.data.pending) K.requestRender(); }, 1000);
      return U.callout(left ? 'warn' : 'bad', t('hk.net.pendTitle'), el('div', null,
        el('p', { 'data-net-left': String(left) }, left ? t('hk.net.pendLeft', { s: left, time: C.clock(at) }) : t('hk.net.pendGone')),
        where ? el('p', null, t('hk.net.pendMove'), ' ', el('a', { href: where, 'data-net-new': where }, where)) : null),
        { icon: 'clock', role: 'status', actions: left ? [button(t('hk.net.keep'), { variant: 'primary', size: 'sm', key: 'net-keep', onClick: function () {
          return K.api('/api/manager/network/confirm', { method: 'POST' }).then(function (r) { A.net.at = 0; A.netMove = ''; A.netWasPending = null; U.toast(t(r.kept ? 'hk.net.keptNow' : 'hk.net.keptNotDisk'), 'ok'); K.render(); }, function (e) { K.failToast(e, 'err.action'); });
        } })] : null });
    }

    // -------------------------------------------------------- time zone
    function timeZoneCard() {
      var o = opts(), cur = o.time_zone || '', mine = browserZone();
      var f = A.forms.tz || (A.forms.tz = { tz: cur, err: '' });
      var card = el('section', { class: 'card set-card', 'data-tz-card': cur || 'none', 'aria-labelledby': 'tz-t' }, head('clock', 'hk.tz.title', 'hk.tz.intro', 'tz-t'));
      card.appendChild(el('p', { class: 'small' }, cur ? t('hk.tz.set', { tz: cur }) : t('hk.tz.unset', { tz: mine || 'UTC' })));
      var save = function (v) {
        return saveOption({ time_zone: v }, function () { A.forms.tz = null; U.toast(v ? t('hk.tz.saved', { tz: v }) : t('hk.tz.cleared'), 'ok'); }).catch(function (e) { f.err = e.status === 400 ? t('hk.tz.bad', { tz: v }) : C.managerText(e.message); K.render(); });
      };
      var inp = U.input(f, 'tz', { key: 'tz-in', placeholder: mine || 'Asia/Bangkok', onEnter: function () { save(String(f.tz || '').trim()); } });
      // The field with its hint, then the buttons: Save stood between the
      // field and what the field takes.
      card.appendChild(U.field(t('hk.tz.field'), inp, { hint: t('hk.tz.hint'), error: f.err }));
      card.appendChild(el('div', { class: 'row', 'data-tz-actions': '1' }, button(t('hk.save'), { variant: 'secondary', size: 'sm', key: 'tz-save', onClick: function () { return save(String(f.tz || '').trim()); } }),
        mine && mine !== cur ? button(t('hk.tz.mine', { tz: mine }), { variant: 'quiet', size: 'sm', key: 'tz-mine', onClick: function () { return save(mine); } }) : null,
        cur ? button(t('hk.tz.clear'), { variant: 'quiet', size: 'sm', key: 'tz-clear', onClick: function () { return save(''); } }) : null));
      return card;
    }

    return { archiveCard: archiveCard, archiveScreen: archiveScreen, backupCard: backupCard, auditCard: auditCard, auditScreen: auditScreen, networkCard: networkCard, movedBox: movedBox, timeZoneCard: timeZoneCard, browserZone: browserZone };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
