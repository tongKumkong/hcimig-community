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
      return el('a', { class: 'acct-chip', href: '#/me', key: 'hdr-me', 'data-me': A.me.actor, title: t('acct.youAre', { name: A.me.actor, role: t('acct.role.' + A.me.role) }) },
        icon('users'), el('span', null, A.me.actor), el('span', { class: 'acct-chip-role' }, t('acct.role.' + A.me.role)));
    }

    // ------------------------------------------------------ second factor
    // Two-factor sign-in: besides the password a code from an app on the person's
    // phone. The same steps on the page of one's own account, in Settings, and on the
    // sign-in page where the manager asks for it. What the manager shows once (the
    // app's key, the recovery codes) is in A.secret: leaving the page forgets it.
    function second() { return (A.me && A.me.second_factor) || {}; }
    function own() { return !!(A.me && !A.me.break_glass); }
    function press(key) { return function () { var b = A.mainEl.querySelector('[data-key="' + key + '"]'); if (b) b.click(); }; }
    function codeErr(e) {
      if (e.status === 429) return t('signin.locked');
      if (e.code === 'second_factor') return t('tf.missing');
      if (e.code === 'second_factor_wrong') return t('tf.wrong');
      if (e.code === 'second_factor_clock') return t('tf.clock', { time: C.when(e.clock, Date.now()) });
      if (e.code === 'second_factor_key') return t('tf.noKey');
      return '';
    }
    function factorForm() { return A.forms.tf || (A.forms.tf = { ask: '', errs: {} }); }
    // factorCall: ok gets the answer; an error stands at the field it is about.
    function factorCall(body, ok) {
      var X = factorForm();
      X.errs = {};
      return K.api('/api/me/second-factor', { method: 'POST', body: body }).then(ok, function (e) {
        if (e.handled) return;
        A.secret.tfcode = '';
        if (e.code === 'wrong_current') X.errs.pw = t('pw.wrongCurrent');
        else if (e.code === 'expired') { A.secret.tfkey = ''; X.errs.pw = t('tf.expired'); }
        else X.errs[A.secret.tfkey || second().on ? 'code' : 'pw'] = codeErr(e) || e.message;
        K.render();
      });
    }
    function toKey(body) {
      return factorCall(body, function (r) { A.secret.tfpw = ''; A.secret.tfcode = ''; A.secret.tfkey = r; K.render(); });
    }
    // qrPicture: rows of 0 and 1, black on white also when the page is dark, with the
    // edge a camera needs.
    function qrPicture(rows) {
      var NS = 'http://www.w3.org/2000/svg', doc = root.document, n = rows.length + 8, d = '';
      rows.forEach(function (row, y) { row.split('').forEach(function (c, x) { if (c === '1') d += 'M' + (x + 4) + ' ' + (y + 4) + 'h1v1h-1z'; }); });
      var s = doc.createElementNS(NS, 'svg'), p = doc.createElementNS(NS, 'path');
      s.setAttribute('viewBox', '0 0 ' + n + ' ' + n); s.setAttribute('class', 'tf-qr'); s.setAttribute('role', 'img'); s.setAttribute('aria-label', t('tf.picture'));
      s.setAttribute('shape-rendering', 'crispEdges'); p.setAttribute('d', d); s.appendChild(p);
      return s;
    }
    function codeInput(label, key, go, digits) {
      var i = U.input(A.secret, 'tfcode', { key: key, inputmode: digits ? 'numeric' : 'text', autocomplete: 'one-time-code', onEnter: press(go) });
      if (digits) i.classList.add('code-input');
      return U.field(label, i, { hint: digits ? t('tf.codeHint') : null, error: factorForm().errs.code });
    }
    // factorSteps: how it is, or the step that is under way. done: after the last one.
    function factorSteps(done) {
      var X = factorForm(), sec = A.secret, f2 = second();
      if (sec.tfcodes) return [
        U.callout('warn', t('tf.codesTitle'), el('p', null, t('tf.codesText')), { icon: 'key' }),
        el('div', { 'data-recovery': String(sec.tfcodes.length) }, U.copyBox(sec.tfcodes.join('\n'), { cls: 'tf-codes' })),
        el('div', { class: 'row' }, button(t('tf.kept'), { variant: 'primary', key: 'tf-kept', onClick: function () { sec.tfcodes = ''; if (done) return done(); K.render(); } }))];
      if (sec.tfkey) return [
        el('p', null, t('tf.scan')),
        sec.tfkey.qr && sec.tfkey.qr.length ? qrPicture(sec.tfkey.qr) : null,
        el('details', { class: 'fold fold-quiet' }, el('summary', null, icon('next', 'fold-icon'), t('tf.byHand')), el('div', { class: 'fold-body' }, U.copyBox(sec.tfkey.key.replace(/(.{4})(?=.)/g, '$1 '), { cls: 'tf-key' }))),
        codeInput(t('tf.code'), 'tf-first', 'tf-on', true),
        el('div', { class: 'row' }, button(t('tf.turnOn'), { variant: 'primary', key: 'tf-on', onClick: function () {
          var c = String(sec.tfcode || '').trim();
          if (!c) { X.errs = { code: t('tf.missing') }; K.render(); return Promise.resolve(); }
          return factorCall({ otp: c }, function (r) { sec.tfcode = ''; sec.tfkey = ''; sec.tfcodes = r.recovery || []; X.ask = ''; return loadMe().then(K.render, K.render); });
        } }), done ? null : button(t('common.cancel'), { variant: 'quiet', key: 'tf-stop', onClick: function () { sec.tfkey = ''; sec.tfcode = ''; X.ask = ''; X.errs = {}; K.render(); } }))];
      if (done) { // the sign-in was made with the password a moment ago
        if (!X.errs.pw && !X.begun) { X.begun = true; toKey({}).then(function () { X.begun = false; }); }
        return X.errs.pw ? [el('p', { class: 'field-error', role: 'alert' }, X.errs.pw), el('div', { class: 'row' }, button(t('act.retry'), { variant: 'secondary', key: 'tf-retry', onClick: function () { return toKey({}); } }))] : [U.skeleton(2, t('load.start'))];
      }
      if (X.ask) {
        var off = X.ask === 'off';
        return [K.pwField(t(own() ? 'tf.pwOwn' : 'pw.title'), sec, 'tfpw', { key: 'tf-pw', autocomplete: 'current-password', onEnter: press('tf-next') }, { error: X.errs.pw }),
          f2.on ? codeInput(t('tf.codeOr'), 'tf-code', 'tf-next', false) : null,
          el('div', { class: 'row' }, button(t(off ? 'tf.turnOff' : 'tf.next'), { variant: off ? 'danger' : 'primary', key: 'tf-next', onClick: function () {
            var body = { current: String(sec.tfpw || ''), otp: String(sec.tfcode || '').trim() };
            if (!body.current) { X.errs = { pw: t('signin.pwEmpty') }; K.render(); return Promise.resolve(); }
            if (!off) return toKey(body);
            body.off = true;
            return factorCall(body, function () { sec.tfpw = ''; sec.tfcode = ''; X.ask = ''; U.toast(t('tf.isOff'), 'ok'); return loadMe().then(K.render, K.render); });
          } }), button(t('common.cancel'), { variant: 'quiet', key: 'tf-stop', onClick: function () { sec.tfpw = ''; sec.tfcode = ''; X.ask = ''; X.errs = {}; K.render(); } }))];
      }
      var ask = function (what) { return function () { X.ask = what; X.errs = {}; K.render(); var p = A.mainEl.querySelector('[data-key="tf-pw"]'); if (p && p.focus) p.focus(); }; };
      if (!f2.on) return [el('div', { class: 'row' }, button(t('tf.begin'), { variant: 'secondary', key: 'tf-begin', onClick: ask('new') }))];
      return [el('p', { 'data-second-factor': 'on' }, U.badge('ok', t('tf.on')), ' ', t('tf.since', { when: C.day(f2.since) }), ' · ', f2.recovery_left ? tn('tf.left', f2.recovery_left, { n: f2.recovery_left }) : el('strong', null, t('tf.noneLeft'))),
        el('div', { class: 'row' }, button(t('tf.again'), { variant: 'secondary', size: 'sm', key: 'tf-again', onClick: ask('new') }),
          f2.required ? null : button(t('tf.turnOff'), { variant: 'quiet', size: 'sm', key: 'tf-off', onClick: ask('off') })),
        f2.required ? el('p', { class: 'muted small' }, t('tf.required')) : null];
    }
    // factorCard: one's own second factor; in Settings also whether everybody needs one.
    function factorCard(must) {
      var o = (A.S && A.S.options) || {}, F = { must: !!o.second_factor_required }, sec = A.secret;
      if (factorForm().ask || sec.tfkey || sec.tfcodes) must = false; // one thing at a time
      return el('section', { class: 'card set-card', 'data-factor-card': '1', 'aria-labelledby': 'tf-t' },
        el('div', { class: 'set-card-head' }, K.tileIcon('lock', 'info'), el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: 'tf-t' }, t('tf.title')),
          el('p', { class: 'muted small' }, t('tf.intro') + ' ' + (own() ? t('tf.forOwn', { name: A.me.actor }) : t('tf.forConsole'))))),
        el('form', { class: 'stack', 'data-form': 'tf', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } }, factorSteps(null)),
        must ? U.checkbox(F, 'must', t('tf.must'), t(second().on || F.must ? 'tf.mustHint' : 'tf.mustFirst'), { key: 'tf-must', disabled: !second().on && !F.must, onChange: function (v) {
          K.api('/api/options', { method: 'POST', body: { second_factor_required: !!v } }).then(function (r) {
            if (A.S) A.S.options = r;
            U.toast(t(v ? 'tf.mustOn' : 'tf.mustOff'), 'ok');
          }, function (e) { K.failToast(e, 'err.action'); }).then(loadMe).then(K.render, K.render);
        } }) : null);
    }
    // firstFactor: the sign-in page where this manager asks for a second factor and the
    // person has none yet.
    function firstFactor(card) {
      card.setAttribute('data-signin', 'factor-first');
      card.appendChild(el('h1', { class: 'page-title' }, t('tf.title')));
      card.appendChild(el('p', { class: 'signin-lead' }, t('tf.firstText')));
      factorSteps(K.signedInNow).forEach(function (n) { if (n) card.appendChild(n); });
      if (!A.secret.tfcodes) card.appendChild(el('p', { class: 'small' }, button(t('nav.signout'), { variant: 'quiet', size: 'sm', icon: 'logout', key: 'tf-signout', onClick: K.signOut })));
    }
    // codeStep: the second step of a sign-in: who, "" for the console password.
    function codeStep(card, who) {
      var X = A.forms.code || (A.forms.code = { recovery: false }), sec = A.secret, F = factorForm();
      var forget = function () { A.codeFor = null; A.forms.code = null; sec.pw = ''; sec.tfcode = ''; F.errs = {}; };
      card.setAttribute('data-signin', 'code');
      card.appendChild(el('h1', { class: 'page-title' }, t('tf.askTitle')));
      card.appendChild(el('p', { class: 'signin-lead' }, t(X.recovery ? 'tf.askRecovery' : 'tf.ask')));
      card.appendChild(codeInput(t(X.recovery ? 'tf.recovery' : 'tf.code'), 'signin-code', 'signin-code-go', !X.recovery));
      card.appendChild(button(t('signin.submit'), { variant: 'primary', size: 'lg', key: 'signin-code-go', cls: 'btn-block', onClick: function () {
        var c = String(sec.tfcode || '').trim(), body = { password: sec.pw, otp: c };
        if (!c) { F.errs = { code: t('tf.missing') }; K.render(); return Promise.resolve(); }
        if (who) body.name = who;
        return K.api('/api/login', { method: 'POST', body: body }).then(function () { forget(); return K.signedInNow(); }, function (e) {
          var why = codeErr(e);
          if (e.status === 401 && !why) { forget(); A.forms.signin.error = t(who ? 'signin.nameWrong' : 'signin.pwWrong'); K.render(); return; }
          sec.tfcode = ''; F.errs = { code: why || e.message }; K.render();
        });
      } }));
      card.appendChild(el('div', { class: 'row' },
        button(t(X.recovery ? 'tf.useApp' : 'tf.useRecovery'), { variant: 'quiet', size: 'sm', key: 'signin-code-other', onClick: function () { X.recovery = !X.recovery; sec.tfcode = ''; F.errs = {}; K.render(); } }),
        button(t('tf.back'), { variant: 'quiet', size: 'sm', key: 'signin-code-back', onClick: function () { forget(); K.render(); } })));
      card.appendChild(el('p', { class: 'small signin-forgot' }, t(who ? 'tf.lostAccount' : 'tf.lostConsole')));
    }
    // meScreen: one's own page: the second factor and the password of who is signed in.
    function meScreen() {
      var page = el('div', { class: 'page page-me' });
      if (!A.me) { page.appendChild(U.skeleton(2, t('load.start'))); return page; }
      page.appendChild(el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t('tf.meTitle')),
        el('p', { class: 'page-sub' }, t('acct.youAre', { name: A.me.actor, role: t('acct.role.' + A.me.role) }) + ' · ' + scopeText(A.me)))));
      page.appendChild(factorCard(false));
      page.appendChild(K.passwordCard(own()));
      return page;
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
            a.second_factor ? [' ', U.badge('ok', t('tf.badge'))] : null, a.disabled ? [' ', U.badge('neutral', t('acct.off'))] : null),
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
      A.forms.acct = { isNew: !a, name: a ? a.name : '', role: a ? a.role : 'operator', disabled: a ? !!a.disabled : false, second: !!(a && a.second_factor), second_off: false, add_sources: !!s.add_sources,
        scope: { connections: (s.connections || []).slice(), destinations: (s.destinations || []).slice(), tenants: (s.tenants || []).slice(), waves: (s.waves || []).slice() }, was: {}, q: {}, tenant: '', err: null, errs: {} };
      K.render();
      root.setTimeout(function () { var i = root.document.querySelector('[data-key="acct-f-name"]') || root.document.querySelector('[data-key="acct-f-role"] input'); if (i && i.focus) i.focus(); }, 0);
    }
    // checklist: a searchable list of names with "all of them" ("*").
    // What the account had when the form was opened stands first: 40 names are shown, and it may have one that is gone.
    function checklist(f, kind, list) {
      var names, was = f.was[kind] || (f.was[kind] = f.scope[kind].filter(function (n) { return n !== '*'; }));
      var chosen = f.scope[kind], all = chosen.indexOf('*') >= 0, q = String(f.q[kind] || '').trim().toLowerCase();
      var box = el('div', { class: 'acct-check', 'data-scope-kind': kind });
      var redraw = function () { put(box, inner()); };
      var inner = function () {
        all = chosen.indexOf('*') >= 0; q = String(f.q[kind] || '').trim().toLowerCase();
        var out = [U.checkbox({ v: all }, 'v', t('acct.k.all.' + kind), null, { key: 'acct-all-' + kind, onChange: function (v) { f.scope[kind] = chosen = v ? ['*'] : []; redraw(); } })];
        if (all) return out;
        var m = names.filter(function (n) { return !q || n.toLowerCase().indexOf(q) >= 0; });
        if (names.length > 8) {
          var find = t({ connections: 'conn.search', destinations: 'dest.search', waves: 'wv.searchPh' }[kind]);
          var s = U.input(f.q, kind, { type: 'search', placeholder: find, key: 'acct-q-' + kind, onInput: function () { var l = box.querySelector('.acct-check-list'); if (l) put(l, items(m = names.filter(function (n) { var qq = String(f.q[kind] || '').trim().toLowerCase(); return !qq || n.toLowerCase().indexOf(qq) >= 0; }))); } });
          s.setAttribute('aria-label', find);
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
      box.fill = function (list) { names = was.concat(list.filter(function (n) { return was.indexOf(n) < 0; })); redraw(); };
      box.fill(list);
      return box;
    }
    function form(f) {
      var S = A.S || {};
      var conns = (S.connections || []).filter(function (c) { return c.kind !== 'hci' && c.kind !== 'scp'; }).map(function (c) { return c.name; }).sort(C.compareNames);
      var dests = (S.destinations || []).filter(function (d) { return d.driver !== 'manual'; }).map(function (d) { return d.name; }).sort(C.compareNames);
      var waveNames = function () { return ((A.waves && A.waves.list) || []).map(function (w) { return w.name; }); }, waves = null;
      // They come while the name is typed, and the page is not drawn again under a person's hands.
      if (!A.waves || !A.waves.list) K.waves.load().then(function () { if (waves) waves.fill(waveNames()); });
      var scps = (S.connections || []).filter(function (c) { return c.kind === 'scp'; }).map(function (c) { return c.name; });
      var sec = A.secret;
      var card = el('form', { class: 'form card acct-form', 'data-form': 'acct', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
        el('h2', { class: 'card-title' }, f.isNew ? t('acct.addTitle') : t('acct.editTitle', { name: f.name })));
      if (f.isNew) card.appendChild(U.field(t('acct.name'), U.input(f, 'name', { key: 'acct-f-name', placeholder: 'somchai' }), { hint: t('acct.nameHint'), error: f.errs.name, required: true }));
      card.appendChild(el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('acct.roleLabel')),
        U.radios(f, 'role', ROLES.map(function (r) { return [r, t('acct.role.' + r), t('acct.roleHint.' + r)]; }), { label: t('acct.roleLabel'), key: 'acct-f-role', onChange: function () { K.render(); } })));
      card.appendChild(U.field(t(f.isNew ? 'acct.pw' : 'acct.pwNew'), U.input(sec, 'acct_pw', { type: 'password', key: 'acct-f-pw', autocomplete: 'new-password' }),
        { hint: t(f.isNew ? 'acct.pwHint' : 'acct.pwKeep'), error: f.errs.pw, required: f.isNew, optional: !f.isNew }));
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
            el('div', null, el('h4', { class: 'acct-k' }, t('acct.k.waves')), waves = checklist(f, 'waves', waveNames()))),
          f.role === 'operator' ? U.checkbox(f, 'add_sources', t('acct.addSources'), t('acct.addSourcesHint'), { key: 'acct-f-src' }) : null));
      }
      if (f.second) card.appendChild(U.checkbox(f, 'second_off', t('tf.takeOff'), t('tf.takeOffHint'), { key: 'acct-f-second' }));
      if (!f.isNew) card.appendChild(U.checkbox(f, 'disabled', t('acct.disable'), t('acct.disableHint'), { key: 'acct-f-off' }));
      if (f.err) card.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-acct-refusal': '1' }, icon('alert'), f.err));
      var save = function () {
        f.errs = {}; f.err = null;
        var pw = String(sec.acct_pw || '');
        if (f.isNew && !/^[a-z0-9][a-z0-9._-]{0,31}$/.test(String(f.name || '').trim())) f.errs.name = t('acct.nameBad');
        if ((f.isNew || pw) && pw.length < 12) f.errs.pw = t('acct.pwShort');
        if (Object.keys(f.errs).length) { K.render(); return Promise.resolve(); }
        var body = { role: f.role, scope: f.role === 'admin' ? {} : { connections: f.scope.connections, destinations: f.scope.destinations, tenants: f.scope.tenants, waves: f.scope.waves, add_sources: !!f.add_sources } };
        if (f.isNew) { body.name = f.name.trim(); body.password = pw; } else { body.disabled = !!f.disabled; if (pw) body.password = pw; if (f.second_off) body.second_factor = false; }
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

    return { loadMe: loadMe, isAdmin: isAdmin, limited: limited, canAct: canAct, can: can, headerChip: headerChip, notForYou: notForYou, screen: screen, scopeText: scopeText,
      factorCard: factorCard, firstFactor: firstFactor, codeStep: codeStep, meScreen: meScreen };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
