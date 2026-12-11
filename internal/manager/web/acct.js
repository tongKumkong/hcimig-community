/* hcimig console: named accounts (docs "Accounts"). Who is signed in
   (GET /api/me), what the console offers that account, and the Accounts
   page where admins add people with a role and a scope. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  function put(n, c) { clear(n); if (c) [].concat(c).forEach(function (x) { if (x) n.appendChild(x); }); return n; }
  var ROLES = ['operator', 'read-only', 'admin'];
  var KINDS = ['connections', 'destinations', 'tenants', 'waves'];

  HC.acct = { make: function (K) {
    var A = K.A;

    // ------------------------------------------------------ who is this
    // loadMe: an older manager has no /api/me: everyone is its admin.
    function loadMe() {
      if (A.meLoading) return A.meLoading;
      A.meLoading = K.api('/api/me').then(function (m) { A.me = m; A.meLoading = null; return m; }, function (e) {
        A.meLoading = null;
        if (e && e.status === 401) throw e;
        A.me = { actor: 'admin', role: 'admin', break_glass: true, old: e && e.status === 404 };
        return A.me;
      });
      return A.meLoading;
    }
    function role() { return (A.me && A.me.role) || 'admin'; }
    function isAdmin() { return role() === 'admin'; }
    // limited: an operator or a read-only account. It never reads the whole
    // state: the manager filters every list for it.
    function limited() { return !isAdmin(); }
    // can: an ability of /api/me (round 5); without the list, from the role.
    var ROLE_CAN = {
      admin: null, // everything
      operator: ['view', 'password.own', 'jobs.create', 'jobs.act', 'jobs.target', 'batch', 'resolve', 'plans', 'waves.act'],
      'read-only': ['view', 'password.own']
    };
    function can(x) {
      if (A.me && A.me.abilities) return A.me.abilities.indexOf(x) >= 0;
      var r = ROLE_CAN[role()];
      return r === null || r === undefined ? role() === 'admin' : r.indexOf(x) >= 0;
    }
    function canAct() { return can('jobs.act'); }
    function headerChip() {
      if (!A.me || A.me.break_glass) return null;
      return el('span', { class: 'acct-chip hide-sm', 'data-me': A.me.actor, title: t('acct.youAre', { name: A.me.actor, role: t('acct.role.' + A.me.role) }) },
        icon('users'), el('span', null, A.me.actor), el('span', { class: 'acct-chip-role' }, t('acct.role.' + A.me.role)));
    }
    // notForYou: a page this account may not use, said plainly.
    function notForYou() {
      return U.empty('lock', t('acct.notTitle'), t('acct.notText', { name: (A.me && A.me.actor) || '', role: t('acct.role.' + role()) }), [U.linkButton(t('nav.machines'), '#/machines', { variant: 'primary', icon: 'lanes' })], 'h1');
    }
    function scopeText(a) {
      if (a.role === 'admin') return t('acct.scopeAll');
      var s = a.scope || {}, bits = KINDS.map(function (k) {
        var l = s[k] || [];
        if (l.indexOf('*') >= 0) return t('acct.k.all.' + k);
        return l.length ? tn('acct.k.n.' + k, l.length, { n: l.length }) : '';
      }).filter(Boolean);
      if (s.add_sources) bits.push(t('acct.addSources'));
      return bits.length ? bits.join(' · ') : t('acct.scopeNone');
    }

    // ------------------------------------------------- the Accounts page
    function loadList() {
      if (A.accts && (A.accts.loading || Date.now() - A.accts.at < 10000)) return;
      var X = A.accts || (A.accts = { list: null, err: null, at: 0 });
      X.loading = K.api('/api/accounts').then(function (r) { X.list = r.accounts || []; X.err = null; X.at = Date.now(); X.loading = null; K.render(); },
        function (e) { X.err = e; X.at = Date.now(); X.loading = null; K.render(); });
    }
    function screen() {
      var page = el('div', { class: 'page page-accounts' });
      if (!isAdmin()) { page.appendChild(notForYou()); return page; }
      loadList();
      var X = A.accts || {}, list = X.list, f = A.forms.acct;
      page.appendChild(el('div', { class: 'page-head' },
        el('div', null, el('h1', { class: 'page-title' }, t('acct.title')), el('p', { class: 'page-sub' }, t('acct.intro'))),
        f ? null : el('div', { class: 'page-actions' }, button(t('acct.add'), { variant: 'primary', icon: 'plus', key: 'acct-add', onClick: function () { open(null); } }))));
      page.appendChild(U.callout('info', t('acct.ownerTitle'), el('p', null, t('acct.ownerText')), { icon: 'key', cls: 'callout-sm' }));
      if (f) page.appendChild(form(f));
      if (X.err && !list) { page.appendChild(U.problem(t('acct.loadErr'), X.err.message)); return page; }
      if (!list) { page.appendChild(el('div', { class: 'card' }, U.skeleton(3, t('load.accounts')))); return page; }
      if (!list.length) { page.appendChild(U.empty('users', t('acct.emptyTitle'), t('acct.emptyText'))); return page; }
      page.appendChild(el('ul', { class: 'card acct-list', 'data-accounts': String(list.length) }, list.map(function (a) {
        return el('li', { class: 'acct-row' + (a.disabled ? ' is-off' : ''), 'data-account': a.name },
          el('span', { class: 'acct-avatar', 'aria-hidden': 'true' }, a.name.charAt(0).toUpperCase()),
          el('div', { class: 'grow' }, el('p', null, el('strong', null, a.name), ' ', U.badge(a.role === 'admin' ? 'warn' : a.role === 'operator' ? 'info' : 'neutral', t('acct.role.' + a.role)),
            a.disabled ? [' ', U.badge('neutral', t('acct.off'))] : null),
            el('p', { class: 'small muted', 'data-account-scope': '1' }, scopeText(a)),
            el('p', { class: 'small muted' }, t('acct.madeBy', { by: a.created_by || 'admin', when: C.when(a.created, Date.now()) })),
            // Signed in now: how many sessions, and a way to end them (a lost laptop, someone who left).
            a.sessions ? el('p', { class: 'small', 'data-account-sessions': String(a.sessions) }, tn('acct.sessions', a.sessions, { n: a.sessions })) : null),
          a.sessions ? button(t('acct.signOut'), { variant: 'quiet', size: 'sm', key: 'acct-signout-' + a.name, onClick: function () {
            return U.dialog({ title: t('acct.signOutAsk', { name: a.name }), intro: tn('acct.signOutIntro', a.sessions, { n: a.sessions }), lines: [t('acct.signOutL1'), t('acct.signOutL2')], icon: 'lock', confirm: t('acct.signOut') }).then(function (ok) {
              if (!ok) return;
              return K.api('/api/accounts/' + enc(a.name) + '/signout', { method: 'POST' }).then(function (r) {
                U.toast(tn('acct.signedOut', r.signed_out || 0, { n: r.signed_out || 0, name: a.name }), 'ok'); A.accts.at = 0; loadList(); K.render();
              }, function (e) { K.failToast(e, 'err.action'); });
            });
          } }) : null,
          button(t('acct.edit'), { variant: 'secondary', size: 'sm', key: 'acct-edit-' + a.name, onClick: function () { open(a); } }));
      })));
      return page;
    }
    function open(a) {
      var s = (a && a.scope) || {};
      A.forms.acct = { isNew: !a, name: a ? a.name : '', role: a ? a.role : 'operator', disabled: a ? !!a.disabled : false, add_sources: !!s.add_sources,
        scope: { connections: (s.connections || []).slice(), destinations: (s.destinations || []).slice(), tenants: (s.tenants || []).slice(), waves: (s.waves || []).slice() }, q: {}, tenant: '', err: null, errs: {} };
      K.render();
      root.setTimeout(function () { var i = root.document.querySelector('[data-key="acct-f-name"]') || root.document.querySelector('[data-key="acct-f-role"] input'); if (i && i.focus) i.focus(); }, 0);
    }
    // checklist: a searchable list of names with "all of them" ("*").
    function checklist(f, kind, names) {
      var chosen = f.scope[kind], all = chosen.indexOf('*') >= 0, q = String(f.q[kind] || '').trim().toLowerCase();
      var box = el('div', { class: 'acct-check', 'data-scope-kind': kind });
      var redraw = function () { put(box, inner()); };
      var inner = function () {
        all = chosen.indexOf('*') >= 0; q = String(f.q[kind] || '').trim().toLowerCase();
        var out = [U.checkbox({ v: all }, 'v', t('acct.k.all.' + kind), null, { key: 'acct-all-' + kind, onChange: function (v) { f.scope[kind] = chosen = v ? ['*'] : []; redraw(); } })];
        if (all) return out;
        var m = names.filter(function (n) { return !q || n.toLowerCase().indexOf(q) >= 0; });
        if (names.length > 8) {
          var s = U.input(f.q, kind, { type: 'search', placeholder: t('fl.findIn', { what: t('acct.k.' + kind) }), key: 'acct-q-' + kind, onInput: function () { var l = box.querySelector('.acct-check-list'); if (l) put(l, items(m = names.filter(function (n) { var qq = String(f.q[kind] || '').trim().toLowerCase(); return !qq || n.toLowerCase().indexOf(qq) >= 0; }))); } });
          s.setAttribute('aria-label', t('fl.findIn', { what: t('acct.k.' + kind) }));
          out.push(el('div', { class: 'search' }, icon('search'), s));
        }
        out.push(el('div', { class: 'acct-check-list' }, items(m)));
        out.push(el('p', { class: 'small muted', 'data-scope-n': String(chosen.length) }, tn('acct.chosen', chosen.length, { n: chosen.length })));
        return out;
      };
      var items = function (m) {
        return m.slice(0, 40).map(function (n) {
          return U.checkbox({ v: chosen.indexOf(n) >= 0 }, 'v', n, null, { key: 'acct-' + kind + '-' + n, onChange: function (v) {
            var i = chosen.indexOf(n);
            if (v && i < 0) chosen.push(n); else if (!v && i >= 0) chosen.splice(i, 1);
            var c = box.querySelector('[data-scope-n]'); if (c) { c.setAttribute('data-scope-n', String(chosen.length)); c.textContent = tn('acct.chosen', chosen.length, { n: chosen.length }); }
          } });
        }).concat(m.length > 40 ? [el('p', { class: 'muted small' }, t('fl.more', { n: m.length - 40 }))] : []);
      };
      redraw();
      return box;
    }
    function form(f) {
      var S = A.S || {};
      var conns = (S.connections || []).filter(function (c) { return c.kind !== 'hci' && c.kind !== 'scp'; }).map(function (c) { return c.name; }).sort(C.compareNames);
      var dests = (S.destinations || []).filter(function (d) { return d.driver !== 'manual'; }).map(function (d) { return d.name; }).sort(C.compareNames);
      var waves = ((A.waves && A.waves.list) || []).map(function (w) { return w.name; });
      if (!A.waves) K.waves.load();
      var scps = (S.connections || []).filter(function (c) { return c.kind === 'scp'; }).map(function (c) { return c.name; });
      var sec = A.secret;
      var card = el('form', { class: 'form card acct-form', 'data-form': 'acct', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
        el('h2', { class: 'card-title' }, f.isNew ? t('acct.addTitle') : t('acct.editTitle', { name: f.name })));
      if (f.isNew) card.appendChild(U.field(t('acct.name'), U.input(f, 'name', { key: 'acct-f-name', placeholder: 'somchai' }), { hint: t('acct.nameHint'), error: f.errs.name, required: true }));
      card.appendChild(el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('acct.roleLabel')),
        U.radios(f, 'role', ROLES.map(function (r) { return [r, t('acct.role.' + r), t('acct.roleHint.' + r)]; }), { label: t('acct.roleLabel'), key: 'acct-f-role', onChange: function () { K.render(); } })));
      card.appendChild(U.field(t(f.isNew ? 'acct.pw' : 'acct.pwNew'), U.input(sec, 'acct_pw', { type: 'password', key: 'acct-f-pw', autocomplete: 'new-password' }),
        { hint: t(f.isNew ? 'acct.pwHint' : 'acct.pwKeep'), error: f.errs.pw, optional: !f.isNew }));
      if (f.role !== 'admin') {
        var tn2 = el('div', { class: 'acct-tenants' });
        var drawTenants = function () {
          put(tn2, [el('ul', { class: 'chip-list' }, f.scope.tenants.map(function (x) {
            return el('li', { class: 'chip', 'data-scope-tenant': x }, x === (x.split('/')[0] + '/admin') ? t('acct.noTenantOf', { scp: x.split('/')[0] }) : x,
              el('button', { type: 'button', class: 'fl-x', 'aria-label': t('acct.drop', { what: x }), key: 'acct-tn-x-' + x, on: { click: function () { f.scope.tenants.splice(f.scope.tenants.indexOf(x), 1); drawTenants(); } } }, icon('x')));
          })),
          el('div', { class: 'row' }, U.input(f, 'tenant', { key: 'acct-tn-in', placeholder: (scps[0] || 'scp') + '/tenant-one', onEnter: function () { add(f.tenant); } }),
            button(t('acct.tenantAdd'), { variant: 'secondary', size: 'sm', key: 'acct-tn-add', onClick: function () { add(f.tenant); } })),
          scps.length ? el('div', { class: 'row' }, scps.map(function (s) {
            return [button(t('acct.everyTenant', { scp: s }), { variant: 'quiet', size: 'sm', key: 'acct-tn-all-' + s, onClick: function () { add(s + '/*'); } }),
              button(t('acct.noTenantOf', { scp: s }), { variant: 'quiet', size: 'sm', key: 'acct-tn-admin-' + s, onClick: function () { add(s + '/admin'); } })];
          })) : null]);
        };
        var add = function (x) { x = String(x || '').trim(); if (!/^[^/\s]+\/[^/\s]+$/.test(x)) { U.toast(t('acct.tenantForm'), 'bad'); return; } if (f.scope.tenants.indexOf(x) < 0) f.scope.tenants.push(x); f.tenant = ''; drawTenants(); };
        drawTenants();
        card.appendChild(el('fieldset', { class: 'fs fs-inner acct-scope' }, el('legend', { class: 'field-label' }, t('acct.scope')),
          el('p', { class: 'field-hint' }, t(f.role === 'read-only' ? 'acct.scopeHintRo' : 'acct.scopeHint')),
          el('div', { class: 'acct-scope-grid' },
            el('div', null, el('h4', { class: 'acct-k' }, t('acct.k.connections')), checklist(f, 'connections', conns)),
            el('div', null, el('h4', { class: 'acct-k' }, t('acct.k.destinations')), checklist(f, 'destinations', dests)),
            el('div', null, el('h4', { class: 'acct-k' }, t('acct.k.tenants')), el('p', { class: 'small muted' }, t('acct.tenantsHint')), tn2),
            el('div', null, el('h4', { class: 'acct-k' }, t('acct.k.waves')), checklist(f, 'waves', waves))),
          f.role === 'operator' ? U.checkbox(f, 'add_sources', t('acct.addSources'), t('acct.addSourcesHint'), { key: 'acct-f-src' }) : null));
      }
      if (!f.isNew) card.appendChild(U.checkbox(f, 'disabled', t('acct.disable'), t('acct.disableHint'), { key: 'acct-f-off' }));
      if (f.err) card.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-acct-refusal': '1' }, icon('alert'), f.err));
      var save = function () {
        f.errs = {}; f.err = null;
        var pw = String(sec.acct_pw || '');
        if (f.isNew && !/^[a-z0-9][a-z0-9._-]{0,31}$/.test(String(f.name || '').trim())) f.errs.name = t('acct.nameBad');
        if ((f.isNew || pw) && pw.length < 12) f.errs.pw = t('acct.pwShort');
        if (Object.keys(f.errs).length) { K.render(); return Promise.resolve(); }
        var body = { role: f.role, scope: f.role === 'admin' ? {} : { connections: f.scope.connections, destinations: f.scope.destinations, tenants: f.scope.tenants, waves: f.scope.waves, add_sources: !!f.add_sources } };
        if (f.isNew) { body.name = f.name.trim(); body.password = pw; } else { body.disabled = !!f.disabled; if (pw) body.password = pw; }
        return K.api(f.isNew ? '/api/accounts' : '/api/accounts/' + enc(f.name), { method: f.isNew ? 'POST' : 'PUT', body: body }).then(function () {
          sec.acct_pw = ''; A.forms.acct = null; if (A.accts) A.accts.at = 0;
          U.toast(t(f.isNew ? 'acct.made' : 'acct.saved', { name: f.name }), 'ok'); K.render();
        }, function (e) { sec.acct_pw = ''; f.err = e.message; K.render(); });
      };
      card.appendChild(el('div', { class: 'form-actions' },
        button(t(f.isNew ? 'acct.make' : 'acct.save'), { variant: 'primary', key: 'acct-f-save', onClick: save }),
        button(t('common.cancel'), { variant: 'secondary', key: 'acct-f-cancel', onClick: function () { sec.acct_pw = ''; A.forms.acct = null; K.render(); } }),
        f.isNew ? null : button(t('acct.remove'), { variant: 'quiet-danger', key: 'acct-f-rm', onClick: function () {
          return U.dialog({ title: t('acct.removeTitle', { name: f.name }), intro: t('acct.removeIntro'), danger: true, icon: 'trash', confirm: t('acct.remove') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/accounts/' + enc(f.name), { method: 'DELETE' }).then(function () { A.forms.acct = null; if (A.accts) A.accts.at = 0; U.toast(t('acct.removed', { name: f.name }), 'ok'); K.render(); },
              function (e) { f.err = e.message; K.render(); });
          });
        } })));
      return card;
    }

    return { loadMe: loadMe, isAdmin: isAdmin, limited: limited, canAct: canAct, can: can, headerChip: headerChip, notForYou: notForYou, screen: screen, scopeText: scopeText };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
