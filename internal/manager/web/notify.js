/* hcimig console: who is told when hcimig needs a person (notifications)
   and the calls to the customer's own automation around a cutover (cutover
   hooks). Two cards in Settings, for admins, and a fold on a wave and on a
   machine for a hook of its own. The manager never sends an address in
   full, a shared secret or a password back: the forms keep what is set
   when a field is left empty. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  function head(iconName, titleKey, introKey, id) {
    return el('div', { class: 'set-card-head' }, el('span', { class: 'tile-icon tone-info', 'aria-hidden': 'true' }, icon(iconName)),
      el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: id }, t(titleKey)), el('p', { class: 'muted small' }, t(introKey))));
  }
  var POINTS = ['before-cutover', 'before-start', 'after-cutover'];
  // What a new LINE destination is told unless more is ticked (lineFirst in notifyline.go).
  var LINE_FIRST = ['problem', 'platform'];
  function shortId(id) { return id.length < 12 ? id : id.slice(0, 5) + '…' + id.slice(-4); }
  // kept: what the manager needs to send there is still with it.
  function kept(d) { return d.kind === 'webhook' ? d.address_kept : d.kind !== 'line' || d.has_secret; }

  HC.notify = { make: function (K) {
    var A = K.A;
    function quiet(key, v) { return el('p', { class: 'quiet-line small' }, icon('info'), ' ', t(key, v)); }
    // ------------------------------------------------------ notifications
    function loadNtf(force) {
      if (A.ntf && !force) return;
      A.ntf = A.ntf || {};
      K.api('/api/notifications').then(function (r) { A.ntf = { data: r }; K.requestRender(); }, function (e) { A.ntf = { err: e }; K.requestRender(); });
    }
    function took(r) { A.ntf = { data: r }; K.render(); return r; }
    function eventsText(d) {
      var ev = d.events || [], all = (A.ntf.data.categories || []).every(function (c) { return ev.indexOf(c) >= 0; });
      return all ? t('nt.cat.all') : ev.map(function (c) { return t('nt.cat.' + c); }).join(', ');
    }
    function sameMonth(at) { var a = new Date(at), n = new Date(); return a.getMonth() === n.getMonth() && a.getFullYear() === n.getFullYear(); }
    function lastLine(d) {
      if (d.off) return el('span', { class: 'muted' }, t('nt.off'));
      var bits = [];
      if (!kept(d)) bits.push(el('span', { class: 'tone-warn', 'data-ntf-lost': '1' }, icon('alert'), ' ', t(d.kind === 'line' ? 'nt.tokenLost' : 'nt.addressLost')));
      else if (!d.last) bits.push(el('span', { class: 'muted' }, t('nt.never')));
      else if (d.last.ok) bits.push(el('span', { 'data-ntf-last': 'ok' }, t('nt.lastOk', { when: C.when(d.last.at, Date.now()) })));
      else bits.push(el('span', { class: 'tone-bad', 'data-ntf-last': 'bad' }, icon('alert'), ' ', t('nt.lastBad', { when: C.when(d.last.at, Date.now()), error: C.managerText(d.last.error) })));
      if (d.month && sameMonth(d.month.at)) bits.push(el('span', { class: 'muted', 'data-ntf-month': String(d.month.used) }, ' · ', t(d.month.limit === null ? 'nt.monthNone' : 'nt.month', { used: d.month.used, limit: d.month.limit })));
      if (d.held_back) bits.push(el('span', { class: 'muted', 'data-ntf-held': String(d.held_back) }, ' · ', tn('nt.held', d.held_back, { n: d.held_back })));
      return el('span', null, bits);
    }
    function destRow(d) {
      var where = d.kind === 'webhook' ? d.where : d.kind === 'line' ? (d.to || []).map(shortId).join(', ') : t('nt.mailWhere', { to: (d.to || []).join(', '), host: d.host, port: d.port });
      return el('li', { class: 'plain-row ntf-row', 'data-ntf': d.id, 'data-ntf-kind': d.kind },
        el('div', { class: 'grow' },
          el('p', null, el('strong', null, d.name), ' ', U.badge(d.off ? 'neutral' : 'info', t('nt.kind.' + d.kind))),
          el('p', { class: 'small muted' }, [where, eventsText(d)].filter(Boolean).join(' · ')),
          el('p', { class: 'small' }, lastLine(d))),
        el('div', { class: 'row' },
          button(t('nt.test'), { variant: 'secondary', size: 'sm', key: 'ntf-test-' + d.id, disabled: !!d.off, onClick: function () {
            return K.api('/api/notifications/' + enc(d.id) + '/test', { method: 'POST' }).then(function (r) {
              // LINE takes a message for a person whom it cannot reach like any other.
              var person = r.ok && d.kind === 'line' && (d.to || []).some(function (id) { return id.charAt(0) === 'U'; });
              U.toast(r.ok ? t(person ? 'nt.testLine' : 'nt.testOk', { name: d.name }) : t('nt.testBad', { name: d.name }), r.ok ? 'ok' : 'bad', r.ok ? (person ? t('nt.testLineSub') : null) : C.managerText(r.error));
              loadNtf(true);
            }, function (e) { K.failToast(e, 'err.action'); });
          } }),
          button(t('nt.change'), { variant: 'quiet', size: 'sm', key: 'ntf-edit-' + d.id, onClick: function () { return editDest(formOf(d)); } }),
          button(null, { variant: 'quiet', size: 'icon', icon: 'trash', ariaLabel: t('nt.remove', { name: d.name }), key: 'ntf-del-' + d.id, onClick: function () {
            return U.dialog({ title: t('nt.remove', { name: d.name }), lines: [t('nt.removeLine')], confirm: t('nt.removeDo'), danger: true }).then(function (ok) {
              if (ok) return K.api('/api/notifications/' + enc(d.id), { method: 'DELETE' }).then(took, function (e) { K.failToast(e, 'err.action'); });
            });
          } })));
    }
    function formOf(d) {
      var cats = (A.ntf.data && A.ntf.data.categories) || [], f = { id: d.id || '', kind: d.kind, name: d.name || '', on: !d.off, url: '', secret: '', fingerprint: d.fingerprint || '',
        host: d.host || '', port: d.port ? String(d.port) : '', tls: d.tls || 'starttls', user: d.user || '', password: '', token: '', from: d.from || '', to: (d.to || []).join(', '), has_secret: !!d.has_secret, kept: kept(d), ev: {} };
      cats.forEach(function (c) { f.ev[c] = !(d.events || []).length || d.events.indexOf(c) >= 0; });
      return f;
    }
    // sealed: what few of the addresses need, behind a fold; open where one of the two is set.
    function sealed(f, key, had) {
      return el('details', { class: 'fold fold-quiet', open: had || f.secret || f.fingerprint ? '' : null, 'data-seal': '1' }, el('summary', null, icon('next', 'fold-icon'), el('span', null, t('nt.f.seal'))),
        el('div', { class: 'fold-body stack' },
          U.field(t('nt.f.secret'), U.input(f, 'secret', { type: 'password', key: key + '-secret' }), { hint: t('nt.f.secretHint') + (had ? ' ' + t('nt.f.keep') : '') }),
          U.field(t('nt.f.fp'), U.input(f, 'fingerprint', { key: key + '-fp' }), { hint: t('nt.f.fpHint') })));
    }
    function editDest(f) {
      var cats = (A.ntf.data && A.ntf.data.categories) || [], keep = f.id && f.kept ? ' ' + t('nt.f.keep') : '';
      var body = el('div', { class: 'stack', 'data-ntf-form': f.kind },
        U.field(t('nt.f.name'), U.input(f, 'name', { key: 'ntf-name' })),
        f.kind === 'webhook' ? [
          U.field(t('nt.f.url'), U.input(f, 'url', { key: 'ntf-url', placeholder: 'https://' }), { hint: t('nt.f.urlHint') + keep }),
          sealed(f, 'ntf', f.has_secret)
        ] : f.kind === 'line' ? [
          U.field(t('nt.f.token'), U.input(f, 'token', { type: 'password', key: 'ntf-token' }), { hint: t('nt.f.tokenHint') + keep }),
          U.field(t('nt.f.lineTo'), U.input(f, 'to', { key: 'ntf-to', placeholder: 'U…' }), { hint: t('nt.f.lineToHint') })
        ] : [
          el('div', { class: 'row' }, U.field(t('nt.f.host'), U.input(f, 'host', { key: 'ntf-host' })), U.field(t('nt.f.port'), U.input(f, 'port', { key: 'ntf-port', inputmode: 'numeric', placeholder: '587' }))),
          U.field(t('nt.f.tls'), U.select(f, 'tls', [['starttls', t('nt.tls.starttls')], ['tls', t('nt.tls.tls')], ['none', t('nt.tls.none')]], { key: 'ntf-tls' })),
          el('div', { class: 'row' }, U.field(t('nt.f.user'), U.input(f, 'user', { key: 'ntf-user' })), U.field(t('nt.f.password'), U.input(f, 'password', { type: 'password', key: 'ntf-pass' }), { hint: f.has_secret ? t('nt.f.keep') : null })),
          U.field(t('nt.f.from'), U.input(f, 'from', { key: 'ntf-from', placeholder: 'hcimig@example.com' })),
          U.field(t('nt.f.to'), U.input(f, 'to', { key: 'ntf-to' }), { hint: t('nt.f.toHint') })
        ],
        el('fieldset', { class: 'fs' }, el('legend', { class: 'field-label' }, t('nt.f.events')), f.kind === 'line' ? el('p', { class: 'small muted' }, t('nt.f.lineCount')) : null, cats.map(function (c) { return U.checkbox(f.ev, c, t('nt.cat.' + c), t('nt.catHint.' + c), { key: 'ntf-ev-' + c }); })),
        f.id ? U.checkbox(f, 'on', t('nt.f.on'), null, { key: 'ntf-on' }) : null);
      return U.dialog({ title: f.id ? t('nt.editTitle', { name: f.name }) : t('nt.addTitle.' + f.kind), body: body, confirm: t('hk.save'), cls: 'dialog-wide' }).then(function (ok) {
        if (!ok) return;
        var chosen = cats.filter(function (c) { return f.ev[c]; });
        var d = { id: f.id, kind: f.kind, name: f.name, off: !f.on, events: chosen.length === cats.length ? [] : chosen };
        if (f.kind === 'webhook') {
          d.fingerprint = f.fingerprint;
          if (f.url.trim()) d.url = f.url.trim();
          if (f.secret) d.secret = f.secret;
        } else if (f.kind === 'line') {
          d.to = f.to.split(/[,;\s]+/).filter(Boolean);
          if (f.token.trim()) d.token = f.token.trim();
        } else {
          d.host = f.host; d.port = parseInt(f.port, 10) || 0; d.tls = f.tls; d.user = f.user; d.from = f.from;
          d.to = f.to.split(/[,;\s]+/).filter(Boolean);
          if (f.password) d.password = f.password;
        }
        if (!chosen.length) { U.toast(t('nt.f.noEvents'), 'bad'); return editDest(f); }
        return K.api('/api/notifications', { method: 'POST', body: { destination: d } }).then(function (r) { U.toast(t('nt.saved', { name: f.name }), 'ok'); return took(r); },
          function (e) { K.failToast(e, 'err.action'); return editDest(f); });
      });
    }
    function limitsFold(s) {
      var f = A.forms.ntf || (A.forms.ntf = { gather: String(s.gather_seconds), hour: String(s.per_hour), offline: String(s.offline_minutes) });
      // The default is named only where another value is set.
      var df = s.defaults || {}, hint = function (k, now, n) { return t(k) + (now !== n && n ? ' ' + t('nt.l.default', { n: n }) : ''); };
      return K.fold('ntf-limits', t('nt.limits'), el('div', { class: 'stack', 'data-ntf-limits': '1' },
        U.field(t('nt.l.gather'), U.input(f, 'gather', { inputmode: 'numeric', key: 'ntf-gather' }), { hint: hint('nt.l.gatherHint', s.gather_seconds, df.gather_seconds) }),
        U.field(t('nt.l.hour'), U.input(f, 'hour', { inputmode: 'numeric', key: 'ntf-hour' }), { hint: hint('nt.l.hourHint', s.per_hour, df.per_hour) }),
        U.field(t('nt.l.offline'), U.input(f, 'offline', { inputmode: 'numeric', key: 'ntf-offline' }), { hint: hint('nt.l.offlineHint', s.offline_minutes, df.offline_minutes) }),
        el('div', { class: 'row' }, button(t('hk.save'), { variant: 'secondary', size: 'sm', key: 'ntf-limits-save', onClick: function () {
          return K.api('/api/notifications', { method: 'POST', body: { settings: { gather_seconds: parseInt(f.gather, 10) || 0, per_hour: parseInt(f.hour, 10) || 0, offline_minutes: parseInt(f.offline, 10) || 0 } } })
            .then(function (r) { A.forms.ntf = null; U.toast(t('nt.limitsSaved'), 'ok'); return took(r); }, function (e) { K.failToast(e, 'err.action'); });
        } }))), 'fold-quiet');
    }
    function notifyCard() {
      var card = el('section', { class: 'card set-card', 'data-notify-card': '1', 'aria-labelledby': 'ntf-t' }, head('net', 'nt.title', 'nt.intro', 'ntf-t'));
      if (!K.isAdmin()) { card.appendChild(quiet('nt.adminOnly')); return card; }
      if (!K.feat('notifications')) { card.appendChild(quiet('nt.older')); return card; }
      loadNtf();
      var X = A.ntf || {}, D = X.data;
      if (X.err) { card.appendChild(U.problem(t('nt.loadErr'), X.err.message)); return card; }
      if (!D) { card.appendChild(U.skeleton(2, t('common.loading'))); return card; }
      var list = D.destinations || [];
      card.setAttribute('data-notify-n', String(list.length));
      if (list.length) card.appendChild(el('ul', { class: 'plain-list' }, list.map(destRow)));
      else card.appendChild(el('p', { class: 'muted small', 'data-ntf-none': '1' }, t('nt.none')));
      card.appendChild(el('div', { class: 'row' },
        button(t('nt.addWebhook'), { variant: list.length ? 'secondary' : 'primary', size: 'sm', icon: 'plus', key: 'ntf-add-webhook', onClick: function () { return editDest(formOf({ kind: 'webhook' })); } }),
        K.feat('notifications.line') ? button(t('nt.addLine'), { variant: 'secondary', size: 'sm', icon: 'plus', key: 'ntf-add-line', onClick: function () { return editDest(formOf({ kind: 'line', events: LINE_FIRST })); } }) : null,
        button(t('nt.addEmail'), { variant: 'secondary', size: 'sm', icon: 'plus', key: 'ntf-add-email', onClick: function () { return editDest(formOf({ kind: 'email' })); } })));
      if (!D.signins_kept) card.appendChild(quiet('nt.notKept'));
      card.appendChild(limitsFold(D.settings || {}));
      return card;
    }

    // ------------------------------------------------------ cutover hooks
    // One load serves Settings and every fold; with a job the manager adds
    // which hook applies to that machine at each point.
    function loadHooks(job, force) {
      var key = job || '';
      A.hooks = A.hooks || { eff: {}, asked: {} };
      if (A.hooks.asked[key] && !force) return;
      A.hooks.asked[key] = true;
      K.api('/api/hooks' + (job ? '?job=' + enc(job) : '')).then(function (r) { tookHooks(r, job); K.requestRender(); }, function (e) { A.hooks.err = e; K.requestRender(); });
    }
    function tookHooks(r, job) {
      A.hooks = A.hooks || { eff: {}, asked: {} };
      A.hooks.data = r; A.hooks.err = null;
      if (job) A.hooks.eff[job] = r.effective || {};
      else A.hooks.eff = {}, A.hooks.asked = { '': true };
    }
    function hookWords(h, point) {
      var bits = [h.where, t('hook.limit', { n: h.timeout_seconds })];
      if (point !== 'after-cutover') bits.push(t('hook.silent.' + (h.on_silent || 'stop')));
      if (h.has_secret) bits.push(t('hook.signed'));
      if (h.fingerprint) bits.push(t('hook.pinned'));
      return bits.join(' · ');
    }
    function saveHook(body, job) {
      return K.api('/api/hooks', { method: 'POST', body: body }).then(function (r) { tookHooks(r, null); if (job) loadHooks(job, true); K.render(); return r; });
    }
    function editHook(scope, name, point, h, job) {
      var f = { url: '', secret: '', fingerprint: (h && h.fingerprint) || '', timeout: h && h.timeout_seconds ? String(h.timeout_seconds) : '', on_silent: (h && h.on_silent) || 'stop' };
      var lim = (A.hooks.data && A.hooks.data.limits) || {}, gate = point !== 'after-cutover', had = h && !h.off;
      var body = el('div', { class: 'stack', 'data-hook-form': point },
        el('p', { class: 'small muted' }, t('hook.pl.' + point)),
        U.field(t('nt.f.url'), U.input(f, 'url', { key: 'hook-url', placeholder: 'https://' }), { hint: t('hook.f.urlHint') + (had && h.address_kept ? ' ' + t('nt.f.keep') : '') }),
        sealed(f, 'hook', had && h.has_secret),
        U.field(t('hook.f.limit'), U.input(f, 'timeout', { key: 'hook-limit', inputmode: 'numeric', placeholder: String(gate ? lim.gate_default_seconds : lim.after_default_seconds) }),
          { hint: t(gate ? 'hook.f.limitHintGate' : 'hook.f.limitHintAfter', { max: lim.max_seconds }) }),
        gate ? el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('hook.f.silent')),
          U.radios(f, 'on_silent', [['stop', t('hook.f.silentStop')], ['go', t('hook.f.silentGo')]], { label: t('hook.f.silent') })) : null);
      return U.dialog({ title: t('hook.editTitle', { point: t('hook.p.' + point) }), intro: scope === 'global' ? t('hook.for.global') : t('hook.for.' + scope, { name: name }), body: body, confirm: t('hk.save'), cls: 'dialog-wide' }).then(function (ok) {
        if (!ok) return;
        var b = { scope: scope, name: name, point: point, off: false, fingerprint: f.fingerprint, timeout_seconds: parseInt(f.timeout, 10) || 0 };
        if (gate) b.on_silent = f.on_silent;
        if (f.url.trim()) b.url = f.url.trim();
        if (f.secret) b.secret = f.secret;
        return saveHook(b, job).then(function () { U.toast(t('hook.saved'), 'ok'); }, function (e) { K.failToast(e, 'err.action'); });
      });
    }
    function testHook(scope, name, point) {
      return K.api('/api/hooks/test', { method: 'POST', body: { scope: scope, name: name, point: point } }).then(function (r) {
        U.toast(r.ok ? t('hook.testOk', { status: r.status, ms: r.took_ms }) : t('hook.testBad'), r.ok ? 'ok' : 'bad', r.ok ? r.answer : (r.status ? 'HTTP ' + r.status + (r.answer ? ': ' + r.answer : '') : r.error));
      }, function (e) { K.failToast(e, 'err.action'); });
    }
    function removeHook(scope, name, point, job) {
      return K.api('/api/hooks?scope=' + enc(scope) + '&name=' + enc(name) + '&point=' + enc(point), { method: 'DELETE' }).then(function (r) { tookHooks(r, null); if (job) loadHooks(job, true); K.render(); },
        function (e) { K.failToast(e, 'err.action'); });
    }
    // pointRow: one point at one level. own: the hook set at this level;
    // wider: what applies when this level has none (a wave or a machine).
    function pointRow(scope, name, point, own, wider, job) {
      var id = scope + '-' + point, state, acts = [];
      if (own && own.off) state = el('span', { 'data-hook-state': 'none' }, t('hook.noneHere.' + scope));
      else if (own) state = el('span', { 'data-hook-state': 'own' }, hookWords(own, point), !own.address_kept ? el('span', { class: 'tone-warn' }, ' · ', icon('alert'), ' ', t('nt.addressLost')) : null);
      else if (wider && !wider.off) state = el('span', { class: 'muted', 'data-hook-state': 'wider' }, t('hook.from.' + wider.from, { where: wider.where }));
      else state = el('span', { class: 'muted', 'data-hook-state': 'unset' }, t('hook.unset'));
      acts.push(button(t(own && !own.off ? 'nt.change' : scope === 'global' ? 'hook.set' : 'hook.setOwn'), { variant: 'secondary', size: 'sm', key: 'hook-set-' + id, onClick: function () { return editHook(scope, name, point, own, job); } }));
      if (own && !own.off) acts.push(button(t('nt.test'), { variant: 'quiet', size: 'sm', key: 'hook-test-' + id, onClick: function () { return testHook(scope, name, point); } }));
      if (scope !== 'global' && !(own && own.off) && (own || (wider && !wider.off))) acts.push(button(t('hook.none'), { variant: 'quiet', size: 'sm', key: 'hook-off-' + id, onClick: function () {
        return saveHook({ scope: scope, name: name, point: point, off: true }, job).then(null, function (e) { K.failToast(e, 'err.action'); });
      } }));
      if (own) acts.push(button(null, { variant: 'quiet', size: 'icon', icon: 'trash', ariaLabel: t(scope === 'global' ? 'hook.remove' : 'hook.removeOwn.' + scope), title: t(scope === 'global' ? 'hook.remove' : 'hook.removeOwn.' + scope), key: 'hook-del-' + id,
        onClick: function () { return removeHook(scope, name, point, job); } }));
      return el('li', { class: 'plain-row hook-row', 'data-hook-point': point },
        el('div', { class: 'grow' }, el('p', null, el('strong', null, t('hook.p.' + point))), el('p', { class: 'small' }, state)),
        el('div', { class: 'row' }, acts));
    }
    function hooksCard() {
      var card = el('section', { class: 'card set-card', 'data-hooks-card': '1', 'aria-labelledby': 'hook-t' }, head('arrow', 'hook.title', 'hook.intro', 'hook-t'));
      if (!K.isAdmin()) { card.appendChild(quiet('nt.adminOnly')); return card; }
      if (!K.feat('hooks')) { card.appendChild(quiet('nt.older')); return card; }
      loadHooks('');
      var X = A.hooks || {}, D = X.data;
      if (X.err && !D) { card.appendChild(U.problem(t('nt.loadErr'), X.err.message)); return card; }
      if (!D) { card.appendChild(U.skeleton(2, t('common.loading'))); return card; }
      var g = D.global || {};
      card.appendChild(el('ul', { class: 'plain-list' }, POINTS.map(function (p) { return pointRow('global', '', p, g[p], null, ''); })));
      var waves = Object.keys(D.waves || {}).sort(), machines = Object.keys(D.machines || {}).sort();
      if (waves.length) card.appendChild(el('p', { class: 'small', 'data-hook-waves': String(waves.length) }, t('hook.ownWaves'), ' ',
        waves.map(function (w, i) { return [i ? ', ' : '', el('a', { href: '#/waves/' + enc(w) }, w)]; })));
      if (machines.length) card.appendChild(el('p', { class: 'small', 'data-hook-machines': String(machines.length) }, t('hook.ownMachines'), ' ',
        machines.slice(0, 10).map(function (id, i) { return [i ? ', ' : '', el('a', { href: '#/machine/' + enc(id) }, D.machines[id].name || id)]; }),
        machines.length > 10 ? ' ' + t('hook.more', { n: machines.length - 10 }) : ''));
      card.appendChild(quiet('hook.customer'));
      if (!D.signins_kept && !K.feat('notifications')) card.appendChild(quiet('nt.notKept')); // the card above says it of both
      return card;
    }
    // hookFold: a wave's or a machine's own hooks, behind a fold; asked for
    // only when the fold is opened. job: the machine whose page this is.
    function hookFold(scope, name, job) {
      if (!K.isAdmin() || !K.feat('hooks')) return null;
      var key = 'hooks-' + scope + '-' + name, open = !!(A.folds && A.folds[key]), body;
      var X = A.hooks || {}, D = X.data, eff = job ? (X.eff || {})[job] : null;
      if (open) loadHooks(job || '');
      if (!open || !D || (job && !eff)) body = X.err && open ? U.problem(t('nt.loadErr'), X.err.message) : el('p', { class: 'muted small' }, t('common.loading'));
      else {
        var own = ((scope === 'wave' ? D.waves : D.machines) || {})[name] || {};
        body = [el('p', { class: 'small muted' }, t('hook.foldIntro.' + scope)),
          el('ul', { class: 'plain-list', 'data-hook-level': scope }, POINTS.map(function (p) {
            // What applies when this level has nothing of its own.
            var wider = job ? eff[p] : (D.global || {})[p] ? Object.assign({ from: 'global' }, D.global[p]) : null;
            if (job && wider && wider.from === 'machine') {
              var wv = (D.waves || {})[D.wave || ''] || {};
              wider = wv[p] ? Object.assign({ from: 'wave' }, wv[p]) : (D.global || {})[p] ? Object.assign({ from: 'global' }, D.global[p]) : null;
            }
            return pointRow(scope, name, p, own[p], wider, job);
          }))];
      }
      var d = K.fold(key, t('hook.fold.' + scope), body, 'fold-quiet hook-fold', 'arrow');
      d.addEventListener('toggle', function () { if (d.open && !open) K.render(); });
      return d;
    }
    function summary() {
      if (!K.isAdmin()) return { tone: 'neutral', text: t('nt.sumAdmin') };
      var D = A.ntf && A.ntf.data;
      if (!D) return { tone: 'neutral', text: A.ntf && A.ntf.err ? t('nt.loadErr') : t('nt.sumNone') };
      var on = (D.destinations || []).filter(function (d) { return !d.off; });
      if (!on.length) return { tone: 'neutral', text: t('nt.sumNone') };
      var bad = on.filter(function (d) { return (d.last && !d.last.ok) || !kept(d); }).length;
      return bad ? { tone: 'bad', text: tn('nt.sumBad', bad, { n: bad }) } : { tone: 'ok', text: tn('nt.sum', on.length, { n: on.length }) };
    }
    return { notifyCard: notifyCard, hooksCard: hooksCard, hookFold: hookFold, summary: summary };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
