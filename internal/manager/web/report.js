/* hcimig console: the migration report. One page for one machine, a wave, an
   application group, or what the list of machines shows with its filters: the
   report to read or print, the same as one Excel file, what is still open, and
   before the cutover the plan to have approved.
   A report is there to be handed over (owner, 2026-12-26): nothing has to be
   filled in for it, hcimig closes by itself what it can see, and one button
   marks all the rest as done. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  // How often the page asks again while something on the manager changes: the
  // report of thousands of machines is work for it.
  var EVERY = 10000;
  var KIND_ICON = { look: 'alert', check: 'eye', todo: 'list' };

  HC.report = { make: function (K) {
    var A = K.A;

    // ------------------------------------------------------ which machines
    // query: the machines of this page as the manager is asked for them. In
    // the address "~" is the empty value of a filter (no wave), and a comma
    // parts the groups, as in the address of the list.
    function query(q, extra) {
      var p = [];
      Object.keys(q).forEach(function (k) {
        if (q[k] === '' || q[k] == null) return;
        (k === 'group' ? String(q[k]).split(',') : [q[k]]).forEach(function (v) { p.push(enc(k) + '=' + enc(v === '~' && q.list ? '' : v)); });
      });
      return p.concat(extra || []).join('&');
    }
    // tz: this browser's offset from UTC in minutes, so that the report's times are the reader's.
    function reads() { return ['lang=' + HC.lang(), 'tz=' + (-new Date().getTimezoneOffset())]; }
    // link: the one button that leads here. q: which machines, or what says so
    // when it is pressed (the list changes its filters without a new page).
    function link(q) {
      var of = function () { return K.hashWith('/report', typeof q === 'function' ? q() : q); };
      var a = U.linkButton(t('report.all'), of(), { variant: 'secondary', size: 'sm', icon: 'list', key: 'report', title: t('rp.hint') });
      if (typeof q === 'function') ['mousedown', 'focus', 'click'].forEach(function (e) { a.addEventListener(e, function () { a.setAttribute('href', of()); }); });
      return a;
    }
    // FILES: the ways out. A page opens beside the console with the browser's
    // own sign-in; where a token signs in, it is fetched and saved.
    var FILES = {
      page: { ask: [], word: 'rp.open', icon: 'eye', name: 'hcimig-report.html' },
      xlsx: { ask: ['format=xlsx'], word: 'rp.xlsx', icon: 'table', name: 'hcimig-report.xlsx' },
      plan: { ask: ['format=plan'], word: 'rp.plan', icon: 'clock', name: 'hcimig-plan.html' }
    };
    function file(q, kind, first) {
      var F = FILES[kind], own = K.ownDownload(), saved = own || kind === 'xlsx', href = '/api/migration-report?' + query(q, F.ask.concat(saved ? [] : ['view=1'], reads()));
      var a = el('a', { class: 'btn btn-' + (first ? 'primary' : 'secondary'), href: href, target: saved ? null : '_blank', rel: saved ? null : 'noopener', download: saved ? '' : null, key: 'rp-' + (kind === 'page' ? 'open' : kind),
        'data-report': kind, title: t(F.word + 'Hint') }, icon(F.icon), el('span', { class: 'btn-label' }, t(F.word)));
      if (own) a.addEventListener('click', function (e) { e.preventDefault(); K.download(href, F.name); });
      return a;
    }
    // files: the plan is for what is still to be cut over, and comes first until something is.
    function files(q, d) {
      var kinds = ['page', 'xlsx'];
      if (d.not_finished && !q.done) kinds.splice(d.cut_over ? 2 : 0, 0, 'plan');
      return el('div', { class: 'page-actions' }, kinds.map(function (k, i) { return file(q, k, !i); }));
    }

    // ---------------------------------------------------------------- data
    function load(q) {
      var key = query(q) + '|' + HC.lang(), X = A.report;
      if (!X || X.key !== key) X = A.report = { key: key, q: q, data: null, err: null, loading: null, at: 0, open: X && X.open || {} };
      if (!X.at && !X.loading) read(X);
      return X;
    }
    function read(X) {
      X.of = A.changes;
      var p = X.loading = K.api('/api/migration-report/open?' + query(X.q, reads())).then(function (r) { return { r: r }; }, function (e) { return { e: e }; }).then(function (x) {
        if (X.loading !== p) return; // a later read answers
        var text = x.e ? '' : JSON.stringify(x.r), same = !x.e && !X.err && text === X.text;
        X.at = Date.now(); X.loading = null; X.err = x.e || null;
        if (!x.e) { X.text = text; X.data = x.r; }
        if (!same && A.report === X) K.requestRender();
      });
      return p;
    }
    // changed: the manager says that something changed; read again, so that
    // the page grows shorter by itself, but not with every step of a copy.
    var later = null;
    function changed() {
      var X = A.report, wait = X ? (X.loading ? 1000 : EVERY - (Date.now() - X.at)) : -1;
      if (!X) return;
      if (wait <= 0) { read(X); return; }
      if (!later) later = root.setTimeout(function () { later = null; if (A.route && A.route.name === 'report') changed(); }, wait);
    }
    // opened: what was read before is right when nothing changed since.
    function opened() { var X = A.report; if (X && !X.loading && X.at && X.of !== A.changes) read(X); }

    // --------------------------------------------------------------- marks
    // mark: points as done, or as open again.
    function mark(X, body, done) {
      if (K.offline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      return K.api('/api/migration-report/marks?' + query(X.q), { method: 'POST', body: body }).then(function (r) {
        var no = r.refused || [];
        if (no.length) U.toast(tn('rp.refused', no.length, { n: no.length }), 'bad', no.slice(0, 3).map(function (x) { return (x.name || x.id) + ': ' + C.managerText(x.reason); }).join('\n'));
        else U.toast(tn(done, r.points, { n: r.points }), 'ok');
      }, function (e) { K.failToast(e, 'err.action'); }).then(function () { return read(X); });
    }
    // ask: many at once, with a note for all of them. expect: the number that
    // the page shows, so that nothing is marked that nobody has seen.
    function ask(X, n, points, title) {
      var word = { note: '' };
      return U.dialog({ title: title, icon: 'check', confirm: t('rp.mark'), intro: t('rp.ask.text'),
        body: U.field(t('rp.note'), U.input(word, 'note', { key: 'rp-note' }), { optional: true, hint: t('rp.noteHint') }),
        validate: function () { return Array.from(word.note.trim()).length > 500 ? t('mark.tooLong') : false; } })
        .then(function (ok) { if (ok) return mark(X, { points: points, expect: n, note: word.note.trim() }, 'rp.done'); });
    }

    // ------------------------------------------------------------ the page
    function backTo(q, d) {
      if (q.job) return K.back('#/machine/' + enc(q.job), d && d.name || t('nav.machines'));
      if (q.app_group) return K.back('#/groups/' + enc(q.app_group), q.app_group);
      if (q.wave && !q.list) return K.back('#/waves/' + enc(q.wave), q.wave);
      var f = Object.assign(q.list ? { view: 'table' } : {}, q);
      delete f.list; delete f.done;
      return K.back(K.hashWith('/machines', f), t('nav.machines'));
    }
    function screen(r) {
      var q = r.q || {}, X = load(q), d = X.data, act = K.canAct();
      var page = el('div', { class: 'page page-report' }, backTo(q, d));
      if (!d) {
        page.appendChild(!X.err ? el('div', { class: 'card' }, U.skeleton(3, t('load.report')))
          : X.err.status === 404 && q.job ? U.empty('search', t('detail.goneTitle'), t('detail.goneText'), [U.linkButton(t('nav.machines'), '#/machines', { variant: 'primary' })], 'h1')
          : U.problem(t('rp.loadErr'), X.err.message, null, [button(t('act.retry'), { variant: 'primary', icon: 'refresh', key: 'rp-retry', onClick: function () { return read(X); } })]));
        return page;
      }
      var of = q.job ? '' : q.app_group ? t('rp.ofGroup', { name: q.app_group }) : q.wave && !q.list ? t('rp.ofWave', { name: q.wave }) : q.list ? t('rp.ofFilter') : '';
      page.appendChild(el('div', { class: 'page-head' },
        el('div', null, el('h1', { class: 'page-title' }, d.name ? t('rp.titleOf', { name: d.name }) : t('rp.title')),
          q.job ? null : el('p', { class: 'page-sub', 'data-rp-sum': d.machines + '/' + d.cut_over }, [of, tn('rp.machines', d.machines, { n: d.machines }), t('rp.cut', { n: d.cut_over })].filter(Boolean).join(' · '))),
        d.machines ? files(q, d) : null));
      page.appendChild(state(X, d, act));
      // Machines not cut over yet, in a report of those that are.
      if (d.cut_over && (d.not_finished || q.done)) page.appendChild(el('div', { class: 'rp-opt' }, U.checkbox({ done: !!q.done }, 'done', q.done ? t('rp.onlyOn') : tn('rp.only', d.not_finished, { n: d.not_finished }), null,
        { key: 'rp-only', onChange: function (v) { K.replaceHash(K.hashWith('/report', Object.assign({}, q, { done: v ? '1' : '' }))); K.render(); } })));
      var left = d.points.filter(function (p) { return p.open; }), over = d.points.filter(function (p) { return p.done; });
      if (left.length) page.appendChild(el('ul', { class: 'rp-list', 'aria-label': t('rp.list') }, left.map(function (p) { return point(X, p, act, q); })));
      if (over.length) page.appendChild(K.fold('rp-done', t('rp.marked', { n: d.done }), el('ul', { class: 'rp-list' }, over.map(function (p) { return marked(X, p, act, q); })), 'fold-quiet', 'check'));
      if (K.isAdmin()) page.appendChild(el('p', { class: 'small muted' }, U.tf('rp.look', { link: el('a', { href: '#/settings?g=report', key: 'rp-look' }, t('rp.lookLink')) })));
      return page;
    }
    // state: the one sentence that counts: can it be handed over?
    function state(X, d, act) {
      if (!d.cut_over) return el('div', { 'data-rp-state': 'none' }, U.callout('info', t('rp.none'), el('p', null, t('rp.noneText'))));
      if (!d.open) return el('div', { 'data-rp-state': 'ready' }, U.callout('ok', t('rp.ready'), el('p', null, t('rp.readyText'))));
      return el('div', { class: 'card rp-state', 'data-rp-state': 'open', 'data-rp-open': String(d.open) },
        el('div', { class: 'grow' }, el('h2', { class: 'card-title' }, tn('rp.left', d.open, { n: d.open })), el('p', { class: 'muted' }, t('rp.leftText'))),
        act ? button(t('rp.all'), { variant: 'secondary', icon: 'check', key: 'rp-all', onClick: function () { return ask(X, d.open, ['*'], tn('rp.ask.all', d.open, { n: d.open })); } }) : null);
    }
    function who(m) { return m.archived ? el('span', { class: 'rp-name' }, m.name) : el('a', { class: 'rp-name', href: '#/machine/' + enc(m.id) }, m.name); }
    // point: one thing that is open, with the machines it is open on: folded,
    // the first names on its line; for one machine alone at once.
    function point(X, p, act, q) {
      var l = p.machines.filter(function (m) { return !m.done; }), more = p.open - l.length, rest = p.open - 3;
      var head = [el('span', { class: 'rp-mark is-' + p.kind, 'aria-hidden': 'true' }, icon(KIND_ICON[p.kind] || 'list')),
        el('span', { class: 'rp-what' }, el('strong', null, p.text), q.job ? null : el('span', { class: 'small muted' }, tn('common.machines', p.open, { n: p.open }) + ': ' + l.slice(0, 3).map(function (m) { return m.name; }).join(', ') + (rest > 0 ? ' ' + t('rp.andMore', { n: rest }) : '')))];
      var sub = p.sub ? el('p', { class: 'small muted' }, p.sub) : null;
      var one = function (m) {
        return el('li', { class: 'rp-machine', 'data-rp-machine': m.id }, el('div', { class: 'grow' }, q.job ? null : who(m), m.why ? el('p', { class: 'small server-text' }, m.why) : null),
          act ? button(t('rp.markOne'), { variant: 'quiet', size: 'sm', icon: 'check', key: 'rp-' + p.id + '-' + m.id, ariaLabel: t('rp.markOneOf', { what: p.text, name: m.name }), onClick: function () { return mark(X, { points: [p.id], ids: [m.id] }, 'rp.done'); } }) : null);
      };
      if (q.job) return el('li', { class: 'rp-point', 'data-rp-point': p.id }, el('div', { class: 'rp-head' }, head), el('div', { class: 'rp-body' }, sub, el('ul', { class: 'rp-machines' }, l.map(one))));
      var d = el('details', { class: 'rp-fold', open: X.open[p.id] ? '' : null }, el('summary', { class: 'rp-head', key: 'rp-sum-' + p.id }, head, icon('next', 'rp-down')),
        el('div', { class: 'rp-body' }, sub,
          act && p.open > 1 ? el('div', { class: 'row' }, button(t('rp.markThese', { n: p.open }), { variant: 'secondary', size: 'sm', icon: 'check', key: 'rp-these-' + p.id, onClick: function () { return ask(X, p.open, [p.id], t('rp.ask.these', { n: p.open, what: p.text })); } })) : null,
          el('ul', { class: 'rp-machines' }, l.map(one)), more > 0 ? el('p', { class: 'small muted' }, t('rp.moreIn', { n: more })) : null));
      d.addEventListener('toggle', function () { X.open[p.id] = !!d.open; });
      return el('li', { class: 'rp-point', 'data-rp-point': p.id }, d);
    }
    // marked: what somebody marked as done, with who and when, and the way back.
    function marked(X, p, act, q) {
      var l = p.machines.filter(function (m) { return m.done; }), more = p.done - l.length;
      return el('li', { class: 'rp-point', 'data-rp-marked': p.id }, el('p', { class: 'rp-over small' }, el('strong', null, p.text)),
        el('ul', { class: 'rp-machines' }, l.map(function (m) {
          return el('li', { class: 'rp-machine' }, el('div', { class: 'grow' }, q.job ? null : who(m), el('p', { class: 'small muted' }, t('rp.by', { who: m.by || t('rp.somebody'), when: K.time(Date.parse(m.done)) }) + (m.note ? ' · ' + m.note : ''))),
            act ? button(t('rp.undo'), { variant: 'quiet', size: 'sm', key: 'rp-undo-' + p.id + '-' + m.id, title: m.word ? t('rp.undoWord') : null, ariaLabel: t('rp.undoOf', { what: p.text, name: m.name }), onClick: function () { return mark(X, { points: [p.id], ids: [m.id], undo: true }, 'rp.undone'); } }) : null);
        })), more > 0 ? el('p', { class: 'small muted' }, t('rp.moreIn', { n: more })) : null);
    }
    return { screen: screen, link: link, changed: changed, opened: opened };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
