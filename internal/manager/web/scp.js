/* hcimig console: SCP as a destination (docs/api-reference.md, SCP) and the mapping
   rules (Mappings): the SCP connection and its pools, the target part of every
   set-up (destination or pool, tenant, group, a network per card, storage
   class, the quota left), the rules page with its dry run, and the
   hand-over on a machine's page. Made by app.js with its kit (K). */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  var doc = root.document;
  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  function put(n, c) { clear(n); if (c) [].concat(c).forEach(function (x) { if (x) n.appendChild(x); }); return n; }
  function gb(mb) { return mb < 0 ? t('scp.unlimited') : C.size(mb * 1048576); }

  HC.scp = { make: function (K) {
    var A = K.A;
    A.scpInfo = A.scpInfo || {};
    A.scpRoute = A.scpRoute || {};
    A.scpPlace = A.scpPlace || {};

    function scpConns() { return ((A.S && A.S.connections) || []).filter(function (c) { return c.kind === 'scp'; }); }
    // info: one SCP connection's pools, read at most every 10 minutes by
    // the manager; here once a page, again on "List again".
    function info(name, refresh) {
      var x = A.scpInfo[name];
      if (x && (x.data || x.loading) && !refresh) return x;
      x = A.scpInfo[name] = { loading: true, data: x && x.data, err: null };
      x.loading = K.api('/api/connections/' + enc(name) + '/scp' + (refresh ? '?refresh=1' : '')).then(function (r) { x.data = r; x.loading = null; K.render(); }, function (e) { x.err = e; x.loading = null; K.render(); });
      return x;
    }
    function readyPools() {
      var out = [];
      scpConns().forEach(function (c) { if (!c.unlocked) return; var x = info(c.name); ((x.data || {}).pools || []).forEach(function (p) { if (p.state === 'ready') out.push({ scp: c.name, pool: p }); }); });
      return out;
    }
    function place(scp, pool, tenant, cb) {
      var key = scp + '|' + pool + '|' + (tenant || ''), x = A.scpPlace[key];
      // A form drawn again while the answer is on its way waits for it too
      // (the page may have been drawn again since the first one asked).
      if (x && x.loading) { if (cb && x.cbs.indexOf(cb) < 0) x.cbs.push(cb); return x; }
      if (x && (x.data || x.err)) return x;
      x = A.scpPlace[key] = { loading: true, cbs: cb ? [cb] : [] };
      var done = function () { var cbs = x.cbs; x.cbs = []; x.loading = null; if (cbs.length) cbs.forEach(function (f) { f(); }); else K.render(); };
      x.loading = K.api('/api/connections/' + enc(scp) + '/scp/place?pool=' + enc(pool) + '&tenant=' + enc(tenant || '')).then(function (r) { x.data = r; done(); }, function (e) { x.err = e; done(); });
      return x;
    }

    // ------------------------------------------- 8. the SCP connection
    var NEXT = { 'needs-sign-in': 'warn', locked: 'warn', 'needs-destination': 'warn', ready: 'ok', 'not-a-target': 'neutral' };
    function poolAction(p) {
      var h = p.hci || {};
      if (p.state === 'needs-sign-in') return U.linkButton(t('scp.do.signin', { address: h.address }), '#/destinations/new?address=' + enc(h.address || ''), { variant: 'primary', size: 'sm', key: 'pool-do-' + p.id });
      if (p.state === 'locked') return U.linkButton(t('locked.action'), '#/destinations?q=' + enc(h.connection || ''), { variant: 'primary', size: 'sm', key: 'pool-do-' + p.id });
      if (p.state === 'needs-destination') return U.linkButton(t('scp.do.dest'), '#/destinations/edit/' + enc(h.connection || ''), { variant: 'primary', size: 'sm', key: 'pool-do-' + p.id });
      return null;
    }
    // The SCP route: a pool not ready through an HCI sign-in can be made
    // ready through SCP alone (an SCP destination: the datastore and the
    // network the copy uses, read from SCP).
    // routeDest: the SCP destination a pool used through SCP alone has.
    function routeDest(c, p) {
      var names = p.route === 'scp' ? p.scp_destinations || [] : [];
      return ((A.S && A.S.destinations) || []).filter(function (d) { return d.driver === 'scp' && names.indexOf(d.name) >= 0 && (d.params || {}).connection === c.name; })[0] || null;
    }
    function routeDestByName(name) { return ((A.S && A.S.destinations) || []).filter(function (d) { return d.name === name; })[0] || null; }
    // routeNow: what the pool's SCP destination has, in names: where the
    // new VMs go while they copy, and how many machines use it.
    // destFacts: what an SCP destination was saved with. It is the manager's
    // own record, so it is also shown while the SCP's key is not held.
    function destFacts(d) {
      var dp = d.params || {}, n = (K.openByDest ? K.openByDest() : {})[d.name] || 0;
      return el('dl', { class: 'pool-now small', 'data-pool-dest': d.name },
        el('div', null, el('dt', null, t('vm.network')), el('dd', { class: 'server-text' }, dp.network_name || dp.network || '—')),
        el('div', null, el('dt', null, t('vm.datastore')), el('dd', { class: 'server-text' }, dp.storage_name || dp.storage || t('vm.datastoreAuto'))),
        dp.group_name ? el('div', null, el('dt', null, t('scp.route.group')), el('dd', { class: 'server-text' }, dp.group_name)) : null,
        // Only when chosen: without them SCP's default policy applies and
        // the manager uploads its own boot image.
        dp.storage_policy ? el('div', { 'data-pool-policy': dp.storage_policy }, el('dt', null, t('scp.route.policy')), el('dd', { class: 'server-text' }, dp.storage_policy_name || dp.storage_policy)) : null,
        dp.image ? el('div', { 'data-pool-image': dp.image }, el('dt', null, t('scp.route.image')), el('dd', { class: 'server-text' }, dp.image_name || dp.image)) : null,
        el('div', null, el('dt', null, t('dest.machines')), el('dd', null, tn('dest.inUse', n, { n: n }))));
    }
    // autoDest: the pool's SCP destination when the manager made it by
    // itself (one network to copy on; scpauto.go) and nobody changed it since.
    function autoDest(c, p) { var d = p.state === 'ready' ? routeDest(c, p) : null; return d && (d.params || {}).auto === '1' ? d : null; }
    function routeNow(c, p) {
      var d = routeDest(c, p);
      if (!d) return null;
      // Made by itself: its one line above says the network; the rest is automatic.
      return [autoDest(c, p) ? null : destFacts(d),
        // Looked at through SCP when saved and on Check again, as an HCI
        // destination is: what would stop the first new VM shows here.
        d.check || d.checking ? el('div', { class: 'pool-check', 'data-pool-check': d.name }, K.checkFor('scp-destination', d.name, d.check, d.checking, d, c.about)) : null];
    }
    // openRoute: the form of the SCP route, empty for a pool not ready, or
    // filled with what its SCP destination has (edit: saved under the same
    // name; new VMs follow it, the ones made already stay where they are).
    function openRoute(c, p, edit) {
      var key = c.name + '|' + p.id, dp = edit ? edit.params || {} : {}, had = A.scpRoute[key];
      // Opened from the pool's row ("More settings"): the lists read for
      // the row, and the network chosen there, carry over.
      if (!edit && had && had.data && !had.edit) { had.open = true; had.err = null; K.render(); return had; }
      var x = A.scpRoute[key] ={ open: true, loading: true, edit: edit ? edit.name : '', f: { network: dp.network || '', storage: dp.storage || '', group: dp.group || '', policy: dp.storage_policy || '', image: dp.image || '', useImage: !!dp.image, name: edit ? edit.name : '' } };
      K.api('/api/connections/' + enc(c.name) + '/scp/pools/' + enc(p.id) + '/route').then(function (r) {
        x.data = r; x.loading = false;
        // Automatic ('') = the virtual datastore with most room; another
        // kind only when chosen.
        if (!edit) x.f.storage = '';
        K.render();
      }, function (e) { x.err = e.message; x.loading = false; K.render(); });
      K.render();
      return x;
    }
    // The HCI cluster a pool is made of: found by the cluster's address, or
    // linked by hand when SCP gives no address or another one than the
    // connection was added with.
    function linkPart(c, p) {
      if (p.state === 'not-a-target') return null;
      var h = p.hci || {}, hcis = ((A.S && A.S.connections) || []).filter(function (x) { return x.kind === 'hci'; });
      var f = A.forms.poolLink, open = f && f.scp === c.name && f.pool === p.id, byHand = h.linked_by === 'override';
      if (!hcis.length && !byHand) return null;
      // A ready pool whose cluster was found by itself: its sentence above
      // already names the connection; the link is changed from its button.
      if (!open && p.state === 'ready' && h.connection && !byHand) return null;
      var line = el('p', { class: 'small muted', 'data-pool-link': h.connection ? h.linked_by || '1' : 'none' },
        h.connection ? t(byHand ? 'scp.link.byHand' : 'scp.link.byAddress', { hci: h.connection }) : t('scp.link.none'), ' ',
        K.isAdmin() && !open ? button(t(h.connection ? 'scp.link.change' : 'scp.link.open'), { variant: 'quiet', size: 'sm', key: 'pool-link-' + p.id, onClick: function () {
          A.forms.poolLink = { scp: c.name, pool: p.id, hci: byHand ? h.connection : '', err: null }; K.render();
        } }) : null);
      if (!open) return line;
      var opts = [['', t(h.address ? 'scp.link.auto' : 'scp.link.autoNone', { address: h.address || '' })]].concat(hcis.map(function (x) { return [x.name, x.name + (x.about ? ' · ' + x.about : '')]; }));
      var save = function () {
        f.err = null;
        return K.api('/api/connections/' + enc(c.name) + '/scp/pools/' + enc(p.id), { method: 'PUT', body: { hci_connection: f.hci || '' } }).then(function () {
          A.forms.poolLink = null; U.toast(t(f.hci ? 'scp.link.saved' : 'scp.link.cleared', { pool: p.name, hci: f.hci }), 'ok'); info(c.name, true);
        }, function (e) { f.err = e.message; K.render(); });
      };
      return el('div', { class: 'retarget', 'data-form': 'pool-link', 'data-pool-link': 'form' }, line,
        U.field(t('scp.link.field'), U.select(f, 'hci', opts, { key: 'pool-link-sel-' + p.id }), { hint: t('scp.link.hint') }),
        f.err ? el('p', { class: 'field-error server-text', role: 'alert' }, icon('alert'), f.err) : null,
        el('div', { class: 'row' }, button(t('rt.save'), { variant: 'primary', size: 'sm', key: 'pool-link-save-' + p.id, onClick: save }),
          button(t('common.cancel'), { variant: 'secondary', size: 'sm', key: 'pool-link-cancel-' + p.id, onClick: function () { A.forms.poolLink = null; K.render(); } })));
    }
    // linkButton: "Change the link" of a ready pool found by itself (its
    // line is not shown), as a quiet button with the row's other actions.
    function linkButton(c, p) {
      var h = p.hci || {}, f = A.forms.poolLink, open = f && f.scp === c.name && f.pool === p.id;
      var hcis = ((A.S && A.S.connections) || []).filter(function (x) { return x.kind === 'hci'; });
      if (open || p.state !== 'ready' || !h.connection || h.linked_by === 'override' || !hcis.length || !K.isAdmin()) return null;
      return button(t('scp.link.change'), { variant: 'quiet', size: 'sm', key: 'pool-link-' + p.id, onClick: function () {
        A.forms.poolLink = { scp: c.name, pool: p.id, hci: '', err: null }; K.render();
      } });
    }
    function routeButton(c, p, quiet) {
      var key = c.name + '|' + p.id, x = A.scpRoute[key];
      var edit = p.state === 'ready' ? routeDest(c, p) : null;
      if (p.state === 'not-a-target' || (p.state === 'ready' && !edit)) return null;
      // Beside the pool's own next step, making VMs through SCP is the other way: a quiet button, not a second main one.
      return button(t(edit ? 'dest.change' : 'scp.route.open'), { variant: quiet && !edit ? 'quiet' : 'secondary', size: 'sm', icon: edit ? 'gear' : null, key: 'pool-route-' + p.id, onClick: function () {
        if (x && x.open) { x.open = false; K.render(); return; }
        openRoute(c, p, edit);
      } });
    }
    // A pool with no HCI route ready: making VMs through SCP is its main
    // way (owner, 2026-12-11), the HCI sign-in the other one. Its one
    // choice, the network to copy on, is in the row; the rest of the form
    // stays behind "More settings". Not for a pool whose SCP destination
    // a person removed: there the HCI sign-in stays first.
    function inlineRoute(c, p) {
      if (['needs-sign-in', 'locked', 'needs-destination'].indexOf(p.state) < 0 || p.route_removed) return null;
      return routeChoices(c, p);
    }
    // routeChoices: SCP's lists for the pool, read once while the card is
    // shown (again on "List again"), kept in A.scpRoute as the form's.
    function routeChoices(c, p) {
      var key = c.name + '|' + p.id, x = A.scpRoute[key];
      if (x && !x.edit && (x.data || x.loading || x.err)) return x;
      x = A.scpRoute[key] = { open: false, loading: true, edit: '', f: { network: '', storage: '', group: '', policy: '', image: '', useImage: false, name: '' } };
      K.api('/api/connections/' + enc(c.name) + '/scp/pools/' + enc(p.id) + '/route').then(function (r) {
        x.data = r; x.loading = false;
        if (!x.f.network && (r.networks || []).length === 1) x.f.network = r.networks[0].id;
        K.render();
      }, function (e) { x.err = e.message; x.loading = false; K.render(); });
      return x;
    }
    // otherWay: the HCI route of a pool whose VMs are (or can be) made
    // through SCP, as a quiet button.
    function otherWay(p) {
      var h = p.hci || {}, o = { variant: 'quiet', size: 'sm', key: 'pool-do-' + p.id };
      if (!h.connection) return h.address ? U.linkButton(t('scp.do.signinInstead', { address: h.address }), '#/destinations/new?address=' + enc(h.address), o) : null;
      if (!h.unlocked) return U.linkButton(t('scp.do.againInstead', { address: h.address || h.connection }), '#/destinations?q=' + enc(h.connection), o);
      if (!(h.destinations || []).length) return U.linkButton(t('scp.do.destInstead'), '#/destinations/edit/' + enc(h.connection), o);
      return null;
    }
    // inlinePart: the row's text and network choice; null when the lists
    // could not be read (the row is then as before: the HCI sign-in first,
    // "Make VMs through SCP" beside it).
    function inlinePart(c, p, x) {
      if (x.loading) return { body: U.skeleton(1, t('load.route', { pool: p.name })), actions: [otherWay(p)] };
      if (!x.data) return null;
      var nets = x.data.networks || [];
      if (!nets.length) return { shape: 'no-net', body: U.callout('warn', t('scp.route.noNet'), el('p', null, t('scp.route.noNetText'))), actions: [poolAction(p)] };
      var f = x.f, opts = (nets.length > 1 ? [['', t('scp.route.pickNet')]] : []).concat(nets.map(function (n) { return [n.id, n.name]; }));
      var use = function () {
        x.saving = true; x.err = null;
        return K.api('/api/connections/' + enc(c.name) + '/scp/pools/' + enc(p.id) + '/route', { method: 'POST', body: { network: f.network } }).then(function () {
          x.saving = false; info(c.name, true); K.load();
        }, function (e) { x.saving = false; x.err = e.message; K.render(); });
      };
      return { shape: 'choose', badge: U.badge('warn', t('scp.state.chooseNet')),
        body: [el('p', { class: 'small', 'data-pool-text': '1' }, t('scp.route.inline')),
          U.field(t('scp.route.net'), U.select(f, 'network', opts, { key: 'route-net-' + p.id, onChange: function () { K.render(); } })),
          x.err ? U.problem(t('scp.route.saveErr'), x.err) : null],
        actions: [button(t('scp.route.use'), { variant: 'primary', size: 'sm', key: 'route-use-' + p.id, disabled: !f.network || x.saving, onClick: use }),
          button(t('scp.route.more'), { variant: 'quiet', size: 'sm', key: 'pool-route-' + p.id, onClick: function () { openRoute(c, p, null); } }),
          otherWay(p)] };
    }
    // editRoute: "Change settings" of an SCP destination (Destinations
    // page): its pool's form, opened and shown.
    function editRoute(d) {
      var dp = d.params || {}, c = scpConns().filter(function (x) { return x.name === dp.connection; })[0];
      if (!c) return;
      var p = { id: dp.pool, name: dp.pool_name || dp.pool, state: 'ready', route: 'scp', scp_destinations: [d.name] };
      openRoute(c, p, d);
      root.setTimeout(function () { var f = doc.querySelector('[data-route-form="' + dp.pool + '"]'); if (f && f.scrollIntoView) f.scrollIntoView({ block: 'center' }); }, 50);
    }
    function routeForm(c, p) {
      var x = A.scpRoute[c.name + '|' + p.id];
      if (!x || !x.open || (p.state === 'ready' && !x.edit)) return null;
      var box = el('div', { class: 'route-form', 'data-route-form': p.id });
      if (x.loading) { box.appendChild(U.skeleton(2, t('load.route', { pool: p.name }))); return box; }
      if (x.err && !x.data) { box.appendChild(U.problem(t('scp.route.readErr'), x.err)); return box; }
      var d = x.data, f = x.f;
      box.appendChild(el('p', { class: 'small' }, t(x.edit ? 'scp.route.editIntro' : 'scp.route.intro', { name: x.edit })));
      if (!(d.networks || []).length) { box.appendChild(U.callout('warn', t('scp.route.noNet'), el('p', null, t('scp.route.noNetText')))); return box; }
      var nets = [['', t('scp.route.pickNet')]].concat(d.networks.map(function (n) { return [n.id, n.name]; }));
      box.appendChild(U.field(t('scp.route.net'), U.select(f, 'network', nets, { key: 'route-net-' + p.id, onChange: function () { K.render(); } }), { hint: t('scp.route.netHint') }));
      var kindOf = function (k) { k = String(k || 'other').toLowerCase(); return t(k === 'vs' ? 'ds.kind.other' : 'ds.kind.' + (['iscsi', 'fc', 'nfs', 'local', 'vmfs'].indexOf(k) >= 0 ? k : 'other')); };
      var stores = [['', t('scp.route.storeAuto')]].concat((d.datastores || []).map(function (s) {
        return [s.id, s.virtual || s.type === 'vs' ? s.name + ' · ' + t('scp.route.free', { size: gb(s.free_mb) }) : t('scp.route.storeKind', { name: s.name, kind: kindOf(s.type), size: gb(s.free_mb) })];
      }));
      box.appendChild(U.field(t('scp.route.store'), U.select(f, 'storage', stores, { key: 'route-ds-' + p.id, onChange: function () { f.policy = ''; K.render(); } }), { hint: t('scp.route.storeHint') }));
      // A storage policy belongs to its datastore: offered once one is
      // chosen and SCP lists its policies (6.9.0 and newer). Empty: nothing
      // is sent and SCP takes its default.
      var chosen = (d.datastores || []).filter(function (s) { return s.id === f.storage; })[0];
      var pols = (chosen && chosen.policies) || [], anyPol = (d.datastores || []).some(function (s) { return (s.policies || []).length; });
      if (f.policy && !pols.some(function (pl) { return pl.id === f.policy; })) f.policy = '';
      if (pols.length) {
        box.appendChild(U.field(t('scp.route.policy'), U.select(f, 'policy', [['', t('scp.route.policyAuto')]].concat(pols.map(function (pl) { return [pl.id, pl.default ? t('scp.route.policyDefault', { name: pl.name }) : pl.name]; })),
          { key: 'route-pol-' + p.id }), { optional: true, hint: t('scp.route.policyHint') }));
      } else if (anyPol && !f.storage) {
        box.appendChild(el('p', { class: 'quiet-line small', 'data-route-policy-later': p.id }, t('scp.route.policyNeedsStore')));
      }
      box.appendChild(U.field(t('scp.route.group'), U.select(f, 'group', [['', t('scp.route.noGroup')]].concat((d.groups || []).map(function (g) { return [g.id, g.name]; })), { key: 'route-grp-' + p.id }), { optional: true, hint: t('scp.route.groupHint') }));
      // Its name: "scp-<pool>" unless a person gives another; an existing
      // one is renamed when the name here differs.
      if (!x.edit || (K.feat && K.feat('destinations.rename'))) {
        box.appendChild(U.field(t('dest.nameField'), U.input(f, 'name', { key: 'route-name-' + p.id, placeholder: x.edit ? '' : t('scp.route.namePh', { name: 'scp-' + String(p.name || '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, '') }) }),
          { optional: !x.edit, hint: t(x.edit ? 'dest.nameHintEdit' : 'dest.nameHint') }));
      }
      // The boot image: the manager uploads its own by itself. One a person
      // put into SCP is used only when chosen here.
      var imgs = d.images || [];
      box.appendChild(el('p', { class: 'quiet-line small', 'data-route-image-auto': p.id }, icon('disc'), t('scp.route.imageAuto')));
      box.appendChild(U.checkbox(f, 'useImage', t('scp.route.useImage'), t('scp.route.useImageHint'), { key: 'route-useimg-' + p.id, onChange: function (on) {
        if (on && !f.image) f.image = (imgs.filter(function (i) { return /hcimig/i.test(i.name); })[0] || imgs[0] || {}).id || '';
        K.render();
      } }));
      if (f.useImage) {
        if (f.image && !imgs.some(function (i) { return i.id === f.image; })) imgs = imgs.concat([{ id: f.image, name: (x.edit && ((routeDestByName(x.edit) || {}).params || {}).image_name) || f.image }]);
        box.appendChild(imgs.length ? U.field(t('scp.route.image'), U.select(f, 'image', imgs.map(function (i) { return [i.id, i.name]; }), { key: 'route-img-' + p.id }), { hint: t('scp.route.imageHint') })
          : el('p', { class: 'small', 'data-route-image-none': p.id }, t('scp.route.imageNone')));
      }
      if (x.err) box.appendChild(U.problem(t('scp.route.saveErr'), x.err));
      box.appendChild(el('div', { class: 'row' }, button(t(x.edit ? 'scp.route.saveEdit' : 'scp.route.save'), { variant: 'primary', size: 'sm', key: 'route-save-' + p.id, disabled: !f.network || x.saving, onClick: function () {
        x.saving = true; x.err = null; K.render();
        var body = { network: f.network, storage: f.storage, group: f.group };
        if (f.policy && f.storage) body.storage_policy = f.policy;
        if (f.useImage && f.image) body.image = f.image;
        var want = String(f.name || '').trim();
        if (x.edit) body.name = x.edit; else if (want) body.name = want;
        var pre = x.edit && want && want !== x.edit && K.feat && K.feat('destinations.rename')
          ? K.api('/api/destinations/' + enc(x.edit) + '/rename', { method: 'POST', body: { to: want } }).then(function () { x.edit = want; body.name = want; }) : Promise.resolve();
        pre.then(function () { return K.api('/api/connections/' + enc(c.name) + '/scp/pools/' + enc(p.id) + '/route', { method: 'POST', body: body }); }).then(function () {
          if (x.edit) U.toast(t('scp.route.saved', { name: x.edit }), 'ok');
          x.open = false; x.saving = false; info(c.name, true); K.load();
        }, function (e) { x.saving = false; x.err = e.message; K.render(); });
      } }), button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'route-cancel-' + p.id, onClick: function () { x.open = false; K.render(); } })));
      return box;
    }
    function addr(c) { return String(c.url || '').replace(/^https?:\/\//, '').replace(/\/+$/, ''); }
    function scpCard(c) {
      var card = el('section', { class: 'card scp-card', 'data-scp': c.name });
      if (!c.unlocked) {
        // What the manager still knows stays on the card: the address, and
        // the SCP destinations that wait for this sign-in.
        var kept = ((A.S && A.S.destinations) || []).filter(function (d) { return d.driver === 'scp' && (d.params || {}).connection === c.name; });
        var mine = kept.map(function (d) { return d.name; });
        card.appendChild(el('div', null, el('h3', { class: 'card-title' }, c.name), el('p', { class: 'muted small server-text', 'data-scp-address': c.name }, addr(c))));
        card.appendChild(U.callout('warn', t('scp.lockedTitle', { name: c.name }), [el('p', null, t('scp.lockedText')), mine.length ? el('p', { class: 'small', 'data-scp-waiting': String(mine.length) }, tn('scp.lockedDests', mine.length, { n: mine.length, names: mine.slice(0, 5).join(', ') + (mine.length > 5 ? ' …' : '') })) : null], { icon: 'lock', actions: [U.linkButton(t('locked.action'), '#/destinations/scp?name=' + enc(c.name), { variant: 'secondary', size: 'sm' })] }));
        // The pools it makes VMs in, as they were saved: the manager's own
        // record. Pools without a destination are read from SCP, so they
        // come back with the sign-in.
        if (kept.length) card.appendChild(el('div', { class: 'stack', 'data-scp-kept': String(kept.length) },
          el('p', { class: 'small muted' }, t('scp.lockedKept')),
          kept.slice(0, 20).map(function (d) { var dp = d.params || {}; return el('div', { 'data-scp-kept-pool': dp.pool || '' }, el('p', { class: 'small' }, el('strong', { class: 'server-text' }, dp.pool_name || dp.pool || d.name), dp.pool_name && d.name !== dp.pool_name ? [' · ', el('span', { class: 'server-text' }, d.name)] : null), destFacts(d)); }),
          kept.length > 20 ? el('p', { class: 'small muted' }, t('fl.more', { n: kept.length - 20 })) : null));
        var lc = K.certBlock(c); if (lc) card.appendChild(lc);
        card.appendChild(el('div', { class: 'dest-foot' }, el('span', { class: 'spacer' }), K.removeConnButton(c)));
        return card;
      }
      var x = info(c.name), d = x.data;
      card.appendChild(el('div', { class: 'scp-head' }, el('div', null, el('h3', { class: 'card-title' }, c.name), el('p', { class: 'muted small', 'data-scp-address': c.name }, [addr(c), c.about, d ? tn('scp.tenants', d.tenants, { n: d.tenants }) : '', d ? t('inv.age', { ago: C.duration(d.age_s) }) : ''].filter(Boolean).join(' · '))),
        el('div', { class: 'row', 'data-scp-controls': c.name },
          button(t('inv.refresh'), { variant: 'quiet', size: 'sm', icon: 'refresh', key: 'scp-refresh-' + c.name, onClick: function () {
            // The pools' lists are read again too (a network added in SCP since).
            Object.keys(A.scpRoute).forEach(function (k) { var r = A.scpRoute[k]; if (k.indexOf(c.name + '|') === 0 && r && !r.open && !r.loading) delete A.scpRoute[k]; });
            info(c.name, true);
          } }),
          K.resignButton(c), K.removeConnButton(c))));
      var cb = K.certBlock(c); if (cb) card.appendChild(cb);
      var rb = K.refusedBlock(c); if (rb) card.appendChild(rb);
      if (x.err) { card.appendChild(U.problem(t('err.generic'), x.err.message)); return card; }
      if (!d) { card.appendChild(U.skeleton(3, t('load.scp', { name: c.name }))); return card; }
      if (d.error) card.appendChild(el('p', { class: 'small warn-text server-text' }, d.error));
      var pools = (d.pools || []).slice().sort(function (a, b) { return (a.state === 'not-a-target') - (b.state === 'not-a-target') || (a.state === 'ready') - (b.state === 'ready'); });
      // A pool that is ready only through an SCP destination whose check
      // found a problem is not ready: its row says so, as an HCI card does.
      var stuck = function (p) { var rd = p.state === 'ready' ? routeDest(c, p) : null; return !!(rd && HC.check.stateOf(rd.check, rd.checking) === 'blocked'); };
      var ready = pools.filter(function (p) { return p.state === 'ready' && !stuck(p); }).length;
      card.appendChild(el('p', { class: 'small', 'data-scp-ready': String(ready) }, tn('scp.readyN', ready, { n: ready, all: pools.length })));
      // Hundreds of pools: a search, the ones that need someone first, and
      // the ready ones folded into one line once the list is long.
      var PQ = A.forms.poolQ || (A.forms.poolQ = {});
      var q = String(PQ[c.name] || '').trim().toLowerCase();
      var match = q ? pools.filter(function (p) { return String(p.name || '').toLowerCase().indexOf(q) >= 0 || String(p.id || '').toLowerCase().indexOf(q) >= 0; }) : pools;
      if (pools.length > 15) card.appendChild(el('div', { class: 'row', 'data-pool-search': c.name }, el('div', { class: 'search' }, icon('search'),
        U.input(PQ, c.name, { type: 'search', placeholder: t('scp.poolSearch'), key: 'pool-q-' + c.name, onEnter: function () { K.render(); }, onInput: function () {
          if (PQ._t) root.clearTimeout(PQ._t);
          PQ._t = root.setTimeout(function () { PQ._t = null; K.render(); var i = doc.querySelector('[data-key="pool-q-' + c.name + '"]'); if (i && i.focus) i.focus(); }, 250);
        } })), el('span', { class: 'muted small' }, t('dest.count', { shown: match.length, n: pools.length }))));
      var rowOf = function (p) {
        var bad = stuck(p), rk = c.name + '|' + p.id, formOpen = !!(A.scpRoute[rk] && A.scpRoute[rk].open);
        var main = poolAction(p), ad = autoDest(c, p);
        // No HCI route ready: through SCP first (inlinePart); made by itself: one line (ad).
        var ix = formOpen ? null : inlineRoute(c, p), ip = ix ? inlinePart(c, p, ix) : null;
        var text = ad ? el('p', { class: 'small muted', 'data-pool-text': '1', 'data-pool-auto': ad.name }, t('scp.route.auto', { net: (ad.params || {}).network_name || (ad.params || {}).network }))
          : ip ? ip.body
          // SCP's and the manager's sentence for what this pool needs next.
          : el('p', { class: 'small server-text', 'data-pool-text': '1' }, p.text);
        var actions = ip ? ip.actions : [main, routeButton(c, p, !!main), linkButton(c, p), ad ? otherWay(p) : null, p.state === 'ready' && routeDest(c, p) ? K.removeDestButton(routeDest(c, p)) : null];
        return el('li', { class: 'pool-row tone-' + (bad ? 'bad' : ip && ip.shape === 'choose' ? 'warn' : NEXT[p.state] || 'neutral'), 'data-pool': p.id, 'data-pool-state': p.state, 'data-pool-stuck': bad ? '1' : null,
          'data-pool-shape': ad ? 'auto' : ip ? ip.shape || 'loading' : null },
          el('div', { class: 'grow' }, el('div', { class: 'pool-name' }, el('strong', null, p.name), ' ', bad ? U.badge('bad', t('dest.state.bad')) : (ip && ip.badge) || U.badge(NEXT[p.state] || 'neutral', t('scp.state.' + p.state))),
            text,
            p.state === 'ready' && p.tenants != null ? el('p', { class: 'small muted' }, tn('scp.poolTenants', p.tenants, { n: p.tenants })) : null,
            linkPart(c, p),
            routeNow(c, p),
            routeForm(c, p)),
          // While its form is open the form's own buttons are the ones to press.
          formOpen ? null : el('div', { class: 'pool-actions' }, actions));
      };
      var calm = function (p) { return p.state === 'ready' && !stuck(p); };
      var foldReady = !q && pools.length > 8;
      var first = foldReady ? match.filter(function (p) { return !calm(p); }) : match;
      var rest = foldReady ? match.filter(calm) : [];
      if (first.length) card.appendChild(el('ul', { class: 'pool-list' }, first.map(rowOf)));
      if (rest.length) card.appendChild(K.fold('pools-ready-' + c.name, tn('scp.readyFold', rest.length, { n: rest.length }), [el('ul', { class: 'pool-list' }, rest.map(rowOf))], 'fold-quiet', 'check'));
      if (q && !match.length) card.appendChild(el('p', { class: 'quiet-line small' }, t('fl.noneMatch')));
      return card;
    }
    function section() {
      var list = scpConns();
      // "Add an SCP" and the rules (they place machines on HCI too) are page-wide: they sit in the page's head.
      var head = el('div', { class: 'section-head scp-sec-head' }, el('div', null, el('h2', { class: 'section-title' }, t('scp.title')), el('p', { class: 'muted small' }, t('scp.intro'))));
      return el('section', { class: 'scp-section', 'data-scp-section': String(list.length) }, head, list.length ? list.map(scpCard) : el('p', { class: 'quiet-line small' }, t('scp.none')));
    }
    // Adding (or signing in again to) an SCP connection.
    function addScreen(r) {
      var q = (r && r.q) || {}, f = A.forms.scp;
      if (!f || f.key !== (q.name || '')) {
        var old = q.name ? scpConns().filter(function (c) { return c.name === q.name; })[0] : null;
        f = A.forms.scp = { key: q.name || '', name: old ? old.name : '', url: old ? old.url : (q.url || ''), auth: old && old.auth === 'password' ? 'password' : 'keys', access_key: old ? old.user || '' : '', secret_key: '', user: old ? old.user || '' : '', password: '', err: null };
      }
      var sec = A.secret || {};
      var form = el('form', { class: 'form card', 'data-form': 'scp', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } });
      var draw = function () {
        clear(form);
        form.appendChild(U.field(t('scp.url'), U.input(f, 'url', { placeholder: 'scp.example', key: 'scp-url' }), { hint: t('scp.urlHint') }));
        form.appendChild(U.field(t('scp.name'), U.input(f, 'name', { placeholder: t('scp.namePh'), key: 'scp-name' }), { optional: true }));
        form.appendChild(el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('scp.auth')),
          U.radios(f, 'auth', [['keys', t('scp.auth.keys'), t('scp.auth.keysHint')], ['password', t('scp.auth.password'), t('scp.auth.passwordHint')]], { label: t('scp.auth'), onChange: draw })));
        if (f.auth === 'keys') {
          form.appendChild(U.field(t('scp.ak'), U.input(f, 'access_key', { key: 'scp-ak', autocomplete: 'off' })));
          form.appendChild(U.field(t('scp.sk'), U.input(sec, 'scp_sk', { type: 'password', key: 'scp-sk', autocomplete: 'off' }), { hint: t('scp.secretHint') }));
        } else {
          form.appendChild(U.field(t('scp.user'), U.input(f, 'user', { key: 'scp-user', autocomplete: 'off' })));
          form.appendChild(U.field(t('scp.password'), U.input(sec, 'scp_pw', { type: 'password', key: 'scp-pw', autocomplete: 'off' }), { hint: t('scp.secretHint') }));
        }
        if (f.err) form.appendChild(U.problem(t('scp.addErr'), f.err));
        form.appendChild(el('div', { class: 'row' }, button(t('scp.connect'), { variant: 'primary', icon: 'plus', key: 'scp-go', onClick: function () {
          var body = { kind: 'scp', name: f.name.trim(), url: f.url.trim() };
          if (f.auth === 'keys') { body.access_key = f.access_key.trim(); body.secret_key = sec.scp_sk || ''; } else { body.user = f.user.trim(); body.password = sec.scp_pw || ''; }
          f.err = null;
          return K.api('/api/connections', { method: 'POST', body: body }).then(function (res) {
            sec.scp_sk = ''; sec.scp_pw = ''; A.forms.scp = null; A.scpInfo[res.name] = null;
            U.toast(t('scp.added', { name: res.name }), 'ok');
            return K.load().then(function () { K.go('#/destinations'); });
          }, function (e) { sec.scp_sk = ''; sec.scp_pw = ''; f.err = e.message; draw(); });
        } }), U.linkButton(t('common.cancel'), '#/destinations', { variant: 'secondary' })));
      };
      draw();
      return el('div', { class: 'page page-scp' }, K.back('#/destinations', t('nav.destinations')),
        el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t(q.name ? 'scp.signinTitle' : 'scp.addTitle', { name: q.name })), el('p', { class: 'page-sub' }, t('scp.addIntro')))), form);
    }

    // --------------------------------------- 9. the target of a set-up
    // f: { mode: 'dest'|'pool'|'rules', destination, scp, pool, tenant,
    // tenant_name, group, new_group, create_group, networks {}, storage_class }
    function newTarget(dest) { return { mode: 'dest', destination: dest || '', datastore: '', scp: '', pool: '', tenant: '', tenant_name: '', notenant: false, group: '', new_group: '', create_group: false, networks: {}, storage_class: '', tq: '' }; }
    // fromTarget: the form for a stored target (a rule's, a wave's, a
    // machine's), whole. What the form has no field for (the network per
    // card of an HCI destination, cards with an address, "create the
    // group") is kept in _from, and targetOf sends it back for as long as
    // the person leaves that part as it was: saving a form never drops
    // what it did not show.
    function fromTarget(x, dest) {
      x = x || {};
      var f = newTarget(x.destination || dest || '');
      f.datastore = x.datastore || '';
      // An HCI destination's network per source network ("" = as the destination).
      f.hnets = {};
      if (!x.pool) Object.keys(x.networks || {}).forEach(function (k) { f.hnets[k] = x.networks[k]; });
      if (x.pool) {
        var nets = {};
        Object.keys(x.networks || {}).forEach(function (k) { nets[k] = x.networks[k]; });
        Object.assign(f, { mode: 'pool', scp: x.scp || '', pool: x.pool, tenant: x.tenant || '', tenant_name: x.tenant_name || x.tenant || '', notenant: !x.tenant, group: x.group || '',
          create_group: !!x.create_group, networks: nets, storage_class: x.storage_class || '' });
      }
      f._from = JSON.parse(JSON.stringify(x));
      return f;
    }
    function sameMap(a, b) {
      a = a || {}; b = b || {};
      var ka = Object.keys(a).filter(function (k) { return a[k]; }).sort(), kb = Object.keys(b).filter(function (k) { return b[k]; }).sort();
      return ka.length === kb.length && ka.every(function (k, i) { return k === kb[i] && a[k] === b[k]; });
    }
    function targetOf(f) {
      var o = f._from || {}, out;
      if (f.mode === 'pool') {
        var nets = {};
        Object.keys(f.networks).forEach(function (k) { if (f.networks[k]) nets[k] = f.networks[k]; });
        var group = f.group === '+' ? f.new_group.trim() : f.group;
        var samePlace = o.pool === f.pool && (o.scp || '') === (f.scp || '') && (o.tenant || '') === (f.notenant ? '' : f.tenant);
        out = { scp: f.scp, pool: f.pool, tenant: f.notenant ? '' : f.tenant, group: group,
          create_group: f.group === '+' || (samePlace && !!o.create_group && group === (o.group || '')), networks: nets, storage_class: f.storage_class };
        // Cards given with an address (API, CLI) stay while the networks do.
        if (samePlace && (o.cards || []).length && sameMap(nets, o.networks)) out.cards = o.cards;
        return out;
      }
      out = { destination: f.destination };
      if (f.datastore) out.datastore = f.datastore;
      // An HCI destination's networks: what the person chose here per
      // source network. Untouched, what a rule, the API or the CLI gave
      // (also per card) stays while the destination does.
      if (f._hnTouched) {
        var hn = {};
        Object.keys(f.hnets || {}).forEach(function (k) { if (f.hnets[k]) hn[k] = f.hnets[k]; });
        if (Object.keys(hn).length) out.networks = hn;
      } else if (!o.pool && o.destination && o.destination === f.destination) {
        if (o.networks && Object.keys(o.networks).length) out.networks = o.networks;
        if ((o.cards || []).length) out.cards = o.cards;
      }
      return out;
    }
    // dsChoices: the datastores of a destination, read once a minute: an
    // HCI destination's from its HCI (by name), an SCP destination's from
    // its pool through SCP (by id). null while not known.
    A.dsChoices = A.dsChoices || {};
    // An account that is not an admin is told no settings of a destination,
    // nor what its platform offers: its new VMs are made as the destination
    // (or a mapping rule) says.
    function asSet(d) { return !!d && !d.params; }
    function dsChoices(d) {
      var p = d.params || {}, x = A.dsChoices[d.name];
      if (x && (x.loading || Date.now() - x.at < 60000)) return x;
      x = A.dsChoices[d.name] = { loading: true, at: Date.now(), list: x ? x.list : null, err: null };
      var done = function (list) { x.loading = false; x.list = list; x.at = Date.now(); K.render(); };
      var bad = function (e) { x.loading = false; x.err = e.message; x.at = Date.now(); K.render(); };
      if (d.driver === 'scp') {
        K.api('/api/connections/' + enc(p.connection) + '/scp/pools/' + enc(p.pool) + '/route').then(function (r) {
          done((r.datastores || []).map(function (s) { return { v: s.id, label: s.name + ' · ' + t('scp.route.free', { size: gb(s.free_mb) }) }; }));
        }, bad);
      } else {
        K.api('/api/connections/' + enc(p.connection) + '/options').then(function (o) {
          x.nets = (o.networks || []).slice();
          done((o.storages || []).map(function (s) { return { v: s.name, label: s.name + (s.free_gb ? ' · ' + t('scp.route.free', { size: gb(s.free_gb * 1024) }) : '') }; }));
        }, bad);
      }
      return x;
    }
    // datastorePart: this machine's datastore on a plain destination;
    // "as the destination" unless chosen.
    function datastorePart(f, o, dests, changed) {
      var d = dests.filter(function (x) { return x.name === f.destination; })[0];
      if (!d || (d.driver !== 'hci' && d.driver !== 'scp')) return null;
      if (asSet(d) && !o.made) return el('p', { class: 'quiet-line small', 'data-as-set': d.name }, icon('info'), ' ', t('tg.asSet'));
      var p = d.params || {};
      // The new VM exists: its datastore is a fact, not a choice (a
      // changed setting would move nothing).
      if (o.made) {
        return el('div', { class: 'field', 'data-ds-fixed': '1' }, el('span', { class: 'field-label' }, t('vm.datastore')),
          el('p', null, o.made.storage || f.datastore || t('vm.dsMadeAuto')), el('span', { class: 'field-hint' }, t('tg.dsFixed')));
      }
      var x = dsChoices(d);
      var now = p.storage_name || p.storage || t('vm.datastoreAuto');
      var opts = [['', t('tg.dsDefault', { ds: now })]];
      (x.list || []).forEach(function (s) { opts.push([s.v, s.label]); });
      if (f.datastore && !(x.list || []).some(function (s) { return s.v === f.datastore; })) opts.push([f.datastore, f.datastore]);
      return U.field(t('vm.datastore'), U.select(f, 'datastore', opts, { key: (o.key || 'tg') + '-ds', onChange: function () { if (o.onChange) o.onChange(); } }),
        { optional: true, hint: x.err ? t('tg.dsErr', { err: x.err }) : x.loading && !x.list ? t('common.loading') : t('tg.dsHint') });
    }
    // hciNetsPart: on an HCI destination, the network for the cards of each
    // source network; "as the destination" unless chosen. A made VM's
    // networks are a fact (o.made).
    function hciNetsPart(f, o, dests, changed) {
      var d = dests.filter(function (x) { return x.name === f.destination; })[0];
      if (!d || d.driver !== 'hci' || asSet(d) && !o.made) return null;
      var p = d.params || {}, now = p.network_name || p.network || '—';
      if (o.made) {
        var mn = (o.made.networks || []).filter(Boolean);
        return mn.length ? el('div', { class: 'field', 'data-hn-fixed': '1' }, el('span', { class: 'field-label' }, t('vm.network')),
          el('p', null, mn.every(function (x) { return x === mn[0]; }) ? mn[0] : mn.map(function (x, i) { return t('vm.cardNet', { n: i + 1, net: x }); }).join('; ')),
          el('span', { class: 'field-hint' }, t('tg.hnFixed'))) : null;
      }
      var x = dsChoices(d), seen = {}, src = (o.srcNets || []).filter(function (n) { if (!n || seen[n]) return false; seen[n] = 1; return true; });
      if (!src.length) src = ['*'];
      f.hnets = f.hnets || {};
      // What was given for a network this source no longer names stays visible.
      Object.keys(f.hnets).forEach(function (k) { if (f.hnets[k] && src.indexOf(k) < 0) src.push(k); });
      return el('fieldset', { class: 'fs fs-inner', 'data-hci-nets': String(src.length) }, el('legend', { class: 'field-label' }, t('tg.hnTitle')),
        el('p', { class: 'field-hint' }, x.err ? t('tg.hnErr', { err: x.err }) : x.loading && !x.nets ? t('common.loading') : t('tg.hnHint')),
        src.map(function (sn, i) {
          var opts = [['', t('tg.hnDefault', { net: now })]].concat((x.nets || []).map(function (n) { return [n, n]; }));
          if (f.hnets[sn] && !(x.nets || []).some(function (n) { return n === f.hnets[sn]; })) opts.push([f.hnets[sn], f.hnets[sn]]);
          return U.field(sn === '*' ? t('tg.hnAll') : t('tg.hnFrom', { net: sn }), U.select(f.hnets, sn, opts, { key: (o.key || 'tg') + '-hn-' + i, onChange: function () { f._hnTouched = true; if (o.onChange) o.onChange(); } }));
        }));
    }
    // missing: what a person still has to choose, in plain words; '' when complete.
    function missing(f, srcNets) {
      if (f.mode === 'rules') return '';
      if (f.mode === 'dest') return f.destination ? '' : t('inv.destNeeded');
      if (!f.pool) return t('tg.needPool');
      if (!f.tenant && !f.notenant) return t('tg.needTenant');
      if (f.group === '+' && !f.new_group.trim()) return t('tg.needGroup');
      if (!f.notenant && (srcNets || ['*']).some(function (n) { return !f.networks[n] && !f.networks['*']; })) return t('tg.needNets');
      return '';
    }
    function quotaLine(q) {
      if (!q) return el('p', { class: 'small muted', 'data-quota': 'none' }, t('tg.noQuota'));
      var c = q.cores, m = q.memory_mb, left = function (x) { return x.left < 0 ? -1 : x.left - x.waiting; };
      var cl = left(c), ml = left(m), bad = (cl >= 0 && cl <= 0) || (ml >= 0 && ml <= 0);
      return el('p', { class: 'small quota-line ' + (bad ? 'warn-text' : 'muted'), 'data-quota': String(cl) },
        icon(bad ? 'alert' : 'info'), ' ', t('tg.quota', { cores: cl < 0 ? t('scp.unlimited') : cl, mem: gb(ml), waiting: c.waiting ? t('tg.waiting', { n: c.waiting }) : '' }),
        (q.storage || []).length ? ' ' + q.storage.map(function (s) { return s.name + ' ' + gb(s.left < 0 ? -1 : s.left - s.waiting); }).join(', ') : '');
    }
    // targetPart: one control used alike in a single set-up, a batch and
    // a mapping rule. o: { dests, srcNets, rules (offer "where the rules
    // say"), onChange, key }
    function targetPart(f, o) {
      o = o || {};
      var box = el('div', { class: 'target-part', 'data-target-part': o.key || '1' });
      var pools = readyPools(), dests = (o.dests || ((A.S && A.S.destinations) || []).filter(function (d) { return d.driver !== 'manual' && !d.seen_only; }));
      var changed = function () { draw(); if (o.onChange) o.onChange(); };
      var draw = function () {
        clear(box);
        box.appendChild(wherePick(f, o, pools, dests, changed));
        if (f.mode === 'rules') {
          // o.plainRules: a form with no check below it (a wave): the
          // picker's line already says what the rules do, so only the
          // way to them.
          box.appendChild(el('p', { class: 'small muted', 'data-rules-note': o.plainRules ? 'link' : 'full' }, o.plainRules ? null : t('tg.rulesNote'), o.plainRules ? null : ' ', el('a', { href: '#/rules' }, t('rules.open'))));
          if (o.dry) box.appendChild(o.dry());
          return;
        }
        if (f.mode === 'dest') {
          var dsp = datastorePart(f, o, dests, changed); if (dsp) box.appendChild(dsp);
          var hnp = o.cards === false ? null : hciNetsPart(f, o, dests, changed); if (hnp) box.appendChild(hnp);
          return;
        }
        if (f.mode !== 'pool') return;
        // An SCP pool, then the tenant, the group, the networks.
        if (!f.pool) return;
        var chosenPool = pools.filter(function (x) { return x.scp === f.scp && x.pool.id === f.pool; })[0];
        if (chosenPool) box.appendChild(el('p', { class: 'small muted server-text' }, chosenPool.pool.text));
        box.appendChild(tenantPicker(f, o, changed));
        if (!f.tenant && !f.notenant) return;
        var pl = place(f.scp, f.pool, f.notenant ? '' : f.tenant, draw);
        if (pl.err) { box.appendChild(U.problem(t('err.generic'), pl.err.message)); return; }
        if (!pl.data) { box.appendChild(U.skeleton(2, f.notenant ? t('load.placeAdmin', { pool: chosenPool ? chosenPool.pool.name : f.pool }) : t('load.place', { tenant: f.tenant_name || f.tenant, pool: chosenPool ? chosenPool.pool.name : f.pool }))); return; }
        var P = pl.data;
        if (!P.linked) { box.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-tg-refusal': '1' }, icon('alert'), P.error)); return; }
        if (P.no_network_text) box.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-tg-refusal': '1' }, icon('alert'), P.no_network_text));
        box.appendChild(quotaLine(P.quota));
        var gopts = [['', t('tg.groupDefault')]].concat(P.groups.filter(function (g) { return g.name !== 'Default group'; }).map(function (g) { return [g.name, g.name]; })).concat([['+', t('tg.groupNew')]]);
        box.appendChild(U.field(t('tg.group'), U.select(f, 'group', gopts, { key: (o.key || 'tg') + '-group', onChange: changed }), { optional: true }));
        if (f.group === '+') box.appendChild(U.field(t('tg.groupName'), U.input(f, 'new_group', { key: (o.key || 'tg') + '-newgroup', onInput: function () { if (o.onChange) o.onChange(); } }), { hint: t('tg.groupNewHint') }));
        var nopts = [['', f.notenant ? t('tg.netKeep') : t('tg.pickNet')]].concat(P.networks.map(function (n) { return [n.ref, n.label]; }));
        var srcNets = o.srcNets && o.srcNets.length ? o.srcNets : ['*'];
        box.appendChild(el('fieldset', { class: 'fs fs-inner', 'data-tg-nets': String(srcNets.length) }, el('legend', { class: 'field-label' }, t('tg.nets')),
          el('p', { class: 'field-hint' }, t(f.notenant ? 'tg.netsHintAdmin' : 'tg.netsHint')),
          srcNets.map(function (sn) { return U.field(sn === '*' ? t('tg.everyCard') : t('tg.cardOn', { net: sn }), U.select(f.networks, sn, nopts, { key: (o.key || 'tg') + '-net-' + sn, onChange: function () { if (o.onChange) o.onChange(); } })); })));
        var st = (P.quota && P.quota.storage) || [];
        if (st.length > 1) box.appendChild(U.field(t('tg.storage'), U.select(f, 'storage_class', [['', t('tg.storageAny')]].concat(st.map(function (s) { return [s.tag, s.name + ' · ' + t('tg.left', { v: gb(s.left < 0 ? -1 : s.left - s.waiting) })]; })), { key: (o.key || 'tg') + '-storage', onChange: function () { if (o.onChange) o.onChange(); } }), { optional: true, hint: t('tg.storageHint') }));
      };
      draw();
      return box;
    }
    // hasRules: whether mapping rules exist (GET /api/mappings, kept a minute).
    function hasRules() {
      var x = A.rulesMeta || (A.rulesMeta = { has: null, at: 0, loading: null });
      if (!x.loading && Date.now() - x.at > 60000) {
        x.loading = K.api('/api/mappings').then(function (m) { var was = x.has; x.has = !!(m && ((m.rules || []).length || Object.keys(m.defaults || {}).length)); x.at = Date.now(); x.loading = null; if (was !== x.has) K.render(); },
          function () { x.has = false; x.at = Date.now(); x.loading = null; });
      }
      return x.has;
    }
    // wherePick: one searchable list for where machines go, at enterprise
    // size (a hundred destinations, several SCPs): "where the mapping rules
    // say" first when rules exist, then SCP pools, then destinations. Once
    // chosen it is one line with "Change".
    function wherePick(f, o, pools, dests, changed) {
      var k = o.key || 'tg', opts = [];
      if (o.rules) opts.push({ v: 'rules', label: t('tg.mode.rules'), sub: t('tg.mode.rulesHint'), kind: 'rules' });
      pools.forEach(function (x) { opts.push({ v: 'pool:' + x.scp + '|' + x.pool.id, label: x.pool.name, sub: t('tg.poolOf', { scp: x.scp }), kind: 'pool', x: x }); });
      dests.forEach(function (d) { opts.push({ v: 'dest:' + d.name, label: d.driver === 'manual' ? t('dest.manualOption') : d.name, sub: d.driver === 'manual' ? '' : d.driver === 'scp' ? t('tg.destKindScp') : t('tg.destKind'), kind: 'dest', d: d }); });
      var cur = f.mode === 'rules' ? 'rules' : f.mode === 'pool' && f.pool ? 'pool:' + f.scp + '|' + f.pool : f.mode === 'dest' && f.destination ? 'dest:' + f.destination : '';
      var pick = function (x) {
        f.picking = false; f.wq = '';
        if (x.kind === 'rules') f.mode = 'rules';
        else if (x.kind === 'dest') { if (f.destination !== x.d.name) f.datastore = ''; f.mode = 'dest'; f.destination = x.d.name; }
        else if (f.scp !== x.x.scp || f.pool !== x.x.pool.id || f.mode !== 'pool') { f.mode = 'pool'; f.scp = x.x.scp; f.pool = x.x.pool.id; f.tenant = ''; f.tenant_name = ''; f.notenant = false; f.group = ''; f.networks = {}; }
        changed();
        root.setTimeout(function () { var b = doc.querySelector('[data-key="' + k + '-where-x"]'); if (b && b.focus) b.focus(); }, 0);
      };
      // Only one place to go: said, not asked.
      if (opts.length === 1 && opts[0].kind === 'dest') { f.mode = 'dest'; f.destination = opts[0].d.name; return el('p', { class: 'small', 'data-where': 'dest:' + f.destination }, t('inv.destOne', { name: f.destination })); }
      var chosen = opts.filter(function (x) { return x.v === cur; })[0];
      if (chosen && !f.picking) {
        return U.field(t('tg.where'), el('div', { class: 'where-chosen', 'data-where': chosen.v },
          el('span', { class: 'where-icon', 'aria-hidden': 'true' }, icon(chosen.kind === 'rules' ? 'list' : chosen.kind === 'pool' ? 'cloud' : 'server')),
          el('span', { class: 'grow' }, el('strong', null, chosen.label), chosen.sub ? el('span', { class: 'muted small' }, ' · ', chosen.sub) : null),
          button(t('tg.change'), { variant: 'quiet', size: 'sm', key: k + '-where-x', onClick: function () { f.picking = true; changed(); root.setTimeout(function () { var i = doc.querySelector('[data-key="' + k + '-where-q"]'); if (i && i.focus) i.focus(); }, 0); } })), { cls: o.titled ? 'field-titled' : '' });
      }
      var list = el('div', { class: 'fl-pick-list where-list', role: 'listbox', 'aria-label': t('tg.where'), id: k + '-where-list' });
      var drawList = function () {
        clear(list);
        var q = String(f.wq || '').trim().toLowerCase(), last = '';
        var m = opts.filter(function (x) { return x.kind === 'rules' || !q || (x.label + ' ' + (x.sub || '')).toLowerCase().indexOf(q) >= 0; });
        var shown = m.slice(0, 60);
        shown.forEach(function (x) {
          if (x.kind !== last && x.kind !== 'rules' && opts.some(function (y) { return y.kind !== x.kind; })) list.appendChild(el('p', { class: 'where-head small muted', role: 'presentation' }, t('tg.head.' + x.kind)));
          last = x.kind;
          list.appendChild(el('button', { type: 'button', class: 'fl-pick-item' + (x.v === cur ? ' is-on' : ''), role: 'option', 'aria-selected': x.v === cur ? 'true' : 'false', 'data-where-opt': x.v, key: k + '-wo-' + x.v,
            on: { click: function () { pick(x); }, keydown: function (e) { moveFocus(e, list); } } },
            el('span', { class: 'grow' }, x.kind === 'rules' ? el('strong', null, x.label) : x.label), x.sub ? el('span', { class: 'muted small' }, x.sub) : null));
        });
        if (m.length > shown.length) list.appendChild(el('p', { class: 'muted small' }, t('fl.more', { n: m.length - shown.length })));
        if (!m.length) list.appendChild(el('p', { class: 'muted small' }, t('fl.noneMatch')));
      };
      var s = U.input(f, 'wq', { type: 'search', placeholder: t('tg.wherePh', { n: opts.length }), key: k + '-where-q', onInput: drawList,
        onEnter: function () { var b = list.querySelector('[data-where-opt]'); if (b) b.click(); } });
      s.setAttribute('aria-label', t('tg.where')); s.setAttribute('aria-controls', k + '-where-list');
      s.addEventListener('keydown', function (e) { if (e.key === 'ArrowDown') { var b = list.querySelector('[data-where-opt]'); if (b) { e.preventDefault(); b.focus(); } } });
      // Escape closes the list again when something was chosen before, and
      // the focus goes back to its Change button.
      var closeList = function (e) {
        if (e.key !== 'Escape' || !chosen) return;
        e.preventDefault(); e.stopPropagation(); f.picking = false; changed();
        root.setTimeout(function () { var b = doc.querySelector('[data-key="' + k + '-where-x"]'); if (b) b.focus(); }, 0);
      };
      s.addEventListener('keydown', closeList); list.addEventListener('keydown', closeList);
      drawList();
      return U.field(t('tg.where'), el('div', { class: 'where-pick', 'data-where-pick': String(opts.length) }, opts.length > 6 ? el('div', { class: 'search' }, icon('search'), s) : null, list,
        chosen ? button(t('common.close'), { variant: 'quiet', size: 'sm', key: k + '-where-keep', onClick: function () { f.picking = false; changed(); } }) : null),
        { cls: o.titled ? 'field-titled' : '', hint: pools.length || dests.length === 1 ? tn('tg.whereHint', dests.length, { n: dests.length, pools: pools.length }) : t('tg.whereHintDests', { n: dests.length }) });
    }
    // moveFocus: up and down through the options of a list with the arrows.
    function moveFocus(e, list) {
      if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp' && e.key !== 'Home' && e.key !== 'End') return;
      var all = Array.prototype.filter.call(list.querySelectorAll('[role="option"]'), function (b) { return !b.disabled; }), i = all.indexOf(doc.activeElement);
      var n = e.key === 'Home' ? 0 : e.key === 'End' ? all.length - 1 : i + (e.key === 'ArrowDown' ? 1 : -1);
      if (n >= 0 && n < all.length) { e.preventDefault(); all[n].focus(); }
    }
    // The tenant: searched in the manager's cached list; "no tenant" is a
    // choice of its own, first, not an empty error.
    function tenantPicker(f, o, changed) {
      var box = el('div', { class: 'tenant-pick', 'data-tenant-pick': '1' });
      if (f.tenant || f.notenant) {
        box.appendChild(U.field(t('tg.tenant'), el('div', { class: 'row' }, el('strong', { 'data-tenant': f.notenant ? '' : f.tenant }, f.notenant ? t('tg.noTenant') : f.tenant_name),
          button(t('tg.change'), { variant: 'quiet', size: 'sm', key: (o.key || 'tg') + '-tenant-x', onClick: function () { f.tenant = ''; f.tenant_name = ''; f.notenant = false; f.networks = {}; f.group = ''; changed(); } })),
          { hint: f.notenant ? t('tg.noTenantHint') : '' }));
        return box;
      }
      var list = el('div', { class: 'fl-pick-list', role: 'listbox', 'aria-label': t('tg.tenant') }), my = 0, timer = null;
      var fetch = function () {
        var n = ++my;
        K.api('/api/connections/' + enc(f.scp) + '/scp/tenants?pool=' + enc(f.pool) + '&q=' + enc(f.tq || '') + '&limit=50').then(function (r) {
          if (n !== my) return;
          clear(list);
          list.appendChild(el('button', { type: 'button', class: 'fl-pick-item', role: 'option', 'data-tenant-opt': '', key: (o.key || 'tg') + '-tn-none', on: { click: function () { f.notenant = true; f.tenant = ''; changed(); } } },
            el('span', { class: 'grow' }, el('strong', null, t('tg.noTenant')), el('span', { class: 'muted small' }, ' · ', t('tg.noTenantShort')))));
          r.items.forEach(function (x) {
            list.appendChild(el('button', { type: 'button', class: 'fl-pick-item', role: 'option', 'data-tenant-opt': x.id, disabled: !x.enabled, key: (o.key || 'tg') + '-tn-' + x.id,
              on: { click: function () { f.tenant = x.id; f.tenant_name = x.name; f.notenant = false; changed(); } } }, el('span', { class: 'grow' }, x.name), x.enabled ? null : el('span', { class: 'muted small' }, t('tg.disabled'))));
          });
          if (r.total > r.items.length) list.appendChild(el('p', { class: 'muted small' }, t('fl.more', { n: r.total - r.items.length })));
          if (!r.items.length) list.appendChild(el('p', { class: 'muted small' }, t('fl.noneMatch')));
        }, function (e) { clear(list); list.appendChild(U.problem(t('err.generic'), e.message)); });
      };
      var s = U.input(f, 'tq', { type: 'search', placeholder: t('tg.tenantPh'), key: (o.key || 'tg') + '-tq', onInput: function () { if (timer) root.clearTimeout(timer); timer = root.setTimeout(fetch, 200); } });
      s.setAttribute('aria-label', t('tg.tenant'));
      box.appendChild(U.field(t('tg.tenant'), el('div', null, el('div', { class: 'search' }, icon('search'), s), list), { hint: t('tg.tenantHint') }));
      fetch();
      return box;
    }

    // --------------------------------------------- the dry run (E, 10)
    // dryRun: where each chosen machine goes and by which rule, or why not;
    // totals per destination against capacity and quota. Right before
    // "Migrate these N". req: what a batch takes.
    function dryRun(box, req, done) {
      put(box, el('p', { class: 'small muted' }, t('dry.loading')));
      // The dry run takes the target a batch's set-up would give at the top
      // (docs E: "target"), not the set-up itself.
      if (req && req.setup) {
        req = Object.assign({}, req);
        var su = req.setup; delete req.setup;
        if (su.target) req.target = su.target; else if (su.destination) req.target = { destination: su.destination };
      }
      return K.api('/api/mappings/resolve', { method: 'POST', body: req }).then(function (r) {
        var bad = r.items.filter(function (x) { return !x.target || (x.problems || []).length; });
        var ok = r.items.length - bad.length;
        var totals = el('ul', { class: 'dry-totals' }, r.totals.map(function (x) {
          var where = x.pool ? t('dry.pool', { pool: x.pool_name || x.pool, tenant: x.tenant_name || t('tg.noTenant'), dest: x.destination }) : x.destination;
          var cap = x.capacity || {}, capBad = cap.known && cap.fits === false, qBad = x.quota && x.quota.fits === false;
          return el('li', { class: 'dry-total' + (capBad || qBad ? ' is-bad' : ''), 'data-dry-dest': x.destination },
            el('div', { class: 'grow' }, el('strong', null, where), el('div', { class: 'small muted' }, t('dry.need', { n: x.machines, cpus: x.cpus, mem: gb(x.memory_mb), disk: gb(x.disk_mb) }))),
            el('div', { class: 'small' }, cap.known ? el('div', { class: capBad ? 'warn-text' : 'muted' }, t(capBad ? 'dry.capNo' : 'dry.capOk', { mem: gb(cap.memory_free_mb), disk: gb(cap.disk_free_mb) }), cap.note ? ' ' + cap.note : '') : el('div', { class: 'muted' }, t('dry.capUnknown')),
              x.quota ? el('div', { class: (qBad ? 'warn-text' : 'muted') + ' server-text', 'data-dry-quota': qBad ? 'no' : 'ok' }, x.quota.text) : null));
        }));
        var rows = function (list) {
          return el('ul', { class: 'dry-items' }, list.slice(0, 200).map(function (x) {
            var tg = x.target;
            return el('li', { class: 'dry-item' + ((x.problems || []).length || !tg ? ' is-bad' : ''), 'data-dry-item': x.ref || x.node },
              el('span', { class: 'grow' }, el('strong', null, x.name), ' ', el('span', { class: 'muted small' }, (x.origin && [x.origin.cluster, x.origin.folder].filter(Boolean).join(' · ')) || '')),
              (x.problems || []).length ? el('span', { class: 'small bad-text server-text' }, x.problems[0]) : el('span', { class: 'small' }, tg.pool ? [tg.pool_name || tg.pool, tg.tenant_name || tg.tenant || t('tg.noTenant')].join(' / ') : tg.destination, el('span', { class: 'muted' }, ' · ', x.rule)));
          }), list.length > 200 ? el('li', { class: 'muted small' }, t('fl.more', { n: list.length - 200 })) : null);
        };
        put(box, [el('h4', { class: 'dry-title' }, t('dry.title')),
          el('p', { class: 'small', 'data-dry': ok + '/' + r.items.length }, tn('dry.line', r.items.length, { n: r.items.length, ok: ok, bad: bad.length })),
          totals,
          bad.length ? el('div', { class: 'dry-bad', 'data-dry-bad': String(bad.length) }, el('p', { class: 'small warn-text' }, icon('alert'), ' ', tn('dry.badLine', bad.length, { n: bad.length })), rows(bad)) : null,
          K.fold('dry-all', tn('dry.showAll', r.items.length, { n: r.items.length }), rows(r.items), 'fold-quiet')]);
        if (done) done(r);
        return r;
      }, function (e) { put(box, U.problem(t('dry.err'), e.message)); if (done) done(null); });
    }

    // ------------------------------------------------- 10. the rules page
    function rulesScreen() {
      var R = A.rules;
      if (!R) {
        A.rules = R = { loading: true };
        K.api('/api/mappings').then(function (m) { m = Object.assign({}, m); m.rules = m.rules || []; m.defaults = m.defaults || {}; A.rules = { m: m, draft: JSON.parse(JSON.stringify(m)), dirty: false, open: {} }; K.render(); }, function (e) { A.rules = { err: e }; K.render(); });
      }
      var page = el('div', { class: 'page page-rules', 'data-rules': '1' }, K.back('#/destinations', t('nav.destinations')),
        el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t('rules.title')), el('p', { class: 'page-sub' }, t('rules.intro')))));
      if (R.err) { page.appendChild(U.problem(t('err.generic'), R.err.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.rules = null; K.render(); } })])); return page; }
      if (!R.draft) { page.appendChild(U.skeleton(4, t('load.rules'))); return page; }
      var D = R.draft, dirty = function () { R.dirty = true; drawBar(); };
      // The bar with Save only while something is unsaved: with nothing
      // to save it was a full-width card around a greyed-out button. Then
      // one quiet line says which version is saved; and how to place
      // machines again is said after a save, when it is needed.
      var bar = el('div', { class: 'rules-bar' });
      var drawBar = function () {
        bar.setAttribute('class', R.dirty ? 'rules-bar' : 'rules-saved');
        bar.setAttribute('data-rules-bar', R.dirty ? 'unsaved' : 'saved');
        if (!R.dirty) {
          put(bar, [el('p', { class: 'small muted', 'data-rules-version': String(D.version) }, t('rules.saved', { v: D.version })),
            R.justSaved ? el('p', { class: 'small muted', 'data-rules-again': '1' }, t('rules.again'), ' ', el('a', { href: '#/machines?view=table' }, t('nav.machines'))) : null]);
          return;
        }
        put(bar, [el('span', { class: 'small muted grow', 'data-rules-version': String(D.version) }, t('rules.unsaved')),
          button(t('rules.save'), { variant: 'primary', key: 'rules-save', onClick: function () {
            var body = { version: D.version, rules: D.rules.map(function (r) {
              var o = { name: r.name, note: r.note || '', match: r.match, target: r._tg ? targetOf(r._tg) : r.target };
              // The application group a rule gives its machines goes back with it.
              var ag = String(r.app_group || '').trim();
              if (ag) { o.app_group = ag; o.app_tier = Math.max(1, parseInt(r.app_tier, 10) || 1); }
              return o;
            }), defaults: {} };
            Object.keys(D.defaults).forEach(function (k) { var x = D.defaults[k]; body.defaults[k] = x._tg ? targetOf(x._tg) : x; });
            return K.api('/api/mappings', { method: 'PUT', body: body }).then(function (m) { A.rules = { m: m, draft: JSON.parse(JSON.stringify(m)), dirty: false, open: {}, justSaved: true }; U.toast(t('rules.savedToast', { v: m.version }), 'ok'); K.render(); },
              function (e) { R.saveErr = e; R.conflict = e.status === 409; K.render(); });
          } }),
          button(t('rules.discard'), { variant: 'quiet', key: 'rules-discard', onClick: function () { A.rules = null; K.render(); } })]);
      };
      drawBar();
      page.appendChild(bar);
      if (R.saveErr) page.appendChild(U.problem(t(R.conflict ? 'rules.conflict' : 'rules.saveErr'), R.saveErr.message, null, R.conflict ? [button(t('rules.reload'), { variant: 'secondary', key: 'rules-reload', onClick: function () { A.rules = null; K.render(); } })] : null));
      // The rules, in order: the first that matches wins.
      var list = el('ol', { class: 'rule-list', 'data-rule-count': String(D.rules.length) });
      D.rules.forEach(function (r, i) { list.appendChild(ruleCard(r, i, D, dirty)); });
      page.appendChild(U.section(t('rules.rules'), [el('p', { class: 'small muted' }, t('rules.order')), D.rules.length ? list : el('p', { class: 'quiet-line small' }, t('rules.none')),
        button(t('rules.add'), { variant: 'secondary', icon: 'plus', key: 'rules-add', onClick: function () { D.rules.push({ name: '', note: '', match: {}, target: {}, _tg: newTarget(''), _open: true }); R.dirty = true; K.render(); } })], { count: D.rules.length }));
      // Defaults per site, then for every site.
      var sites = Object.keys(D.defaults).filter(function (k) { return k !== '*'; }).sort();
      var defRow = function (site) {
        var x = D.defaults[site] || {}, tg = x._tg || (x._tg = fromTarget(x));
        D.defaults[site] = x;
        return el('li', { class: 'rule-card', 'data-default': site }, el('div', { class: 'rule-head' }, el('strong', { class: 'grow' }, site === '*' ? t('rules.everySite') : t('rules.siteDefault', { site: site })),
          button(t('rules.remove'), { variant: 'quiet', size: 'sm', icon: 'trash', key: 'def-rm-' + site, onClick: function () { delete D.defaults[site]; R.dirty = true; K.render(); } })),
          targetPart(tg, { key: 'def-' + site, onChange: dirty }));
      };
      var ns = { site: '' };
      page.appendChild(U.section(t('rules.defaults'), [el('p', { class: 'small muted' }, t('rules.defaultsIntro')),
        el('ul', { class: 'rule-list' }, sites.map(defRow), D.defaults['*'] ? defRow('*') : null),
        el('div', { class: 'row' }, U.input(ns, 'site', { placeholder: t('rules.sitePh'), key: 'def-site' }),
          button(t('rules.addSite'), { variant: 'secondary', size: 'sm', icon: 'plus', key: 'def-add', onClick: function () { var s = ns.site.trim(); if (!s || D.defaults[s]) return; D.defaults[s] = {}; R.dirty = true; K.render(); } }),
          D.defaults['*'] ? null : button(t('rules.addEvery'), { variant: 'quiet', size: 'sm', key: 'def-add-all', onClick: function () { D.defaults['*'] = {}; R.dirty = true; K.render(); } }))]));
      // A dry run of the rules being edited, on one connection's VMs.
      var conns = ((A.S && A.S.connections) || []).filter(function (c) { return c.kind !== 'hci' && c.kind !== 'scp' && c.unlocked; });
      if (conns.length) {
        var pf = R.preview || (R.preview = { conn: conns[0].name, q: '' }), out = el('div', { class: 'dry-run', 'data-dry-run': 'rules' });
        page.appendChild(U.section(t('rules.preview'), [el('p', { class: 'small muted' }, t('rules.previewIntro')),
          el('div', { class: 'row' }, U.select(pf, 'conn', conns.map(function (c) { return [c.name, c.name]; }), { key: 'prev-conn' }), U.input(pf, 'q', { type: 'search', placeholder: t('vs.searchPh'), key: 'prev-q' }),
            button(t('rules.try'), { variant: 'secondary', size: 'sm', key: 'prev-go', onClick: function () {
              var mp = { rules: D.rules.map(function (r) { return { name: r.name || '?', match: r.match, target: r._tg ? targetOf(r._tg) : r.target }; }), defaults: {} };
              Object.keys(D.defaults).forEach(function (k) { var x = D.defaults[k]; mp.defaults[k] = x._tg ? targetOf(x._tg) : x; });
              return dryRun(out, { connection: pf.conn, select: pf.q ? { q: pf.q } : {}, mappings: mp });
            } })), out]));
      }
      return page;
    }
    // tag, attribute: what people wrote about the VM on its source platform (category=name, name=value).
    var MATCH = ['site', 'connection', 'cluster', 'host', 'folder', 'network', 'name', 'tag', 'attribute'];
    var MATCH_EX = { name: 'fin-*', tag: 'env=prod', attribute: 'owner=finance' };
    function ruleCard(r, i, D, dirty) {
      var R = A.rules;
      if (!r._tg) r._tg = fromTarget(r.target);
      r.match = r.match || {};
      var said = MATCH.filter(function (k) { return r.match[k]; }).map(function (k) { return t('rules.m.' + k) + ' ' + r.match[k]; });
      var tg = r.target || {}, where = tg.pool ? [tg.pool_name || tg.pool, tg.tenant_name || tg.tenant || t('tg.noTenant'), tg.group_name || tg.group].filter(Boolean).join(' / ') : [tg.destination || '', tg.datastore || ''].filter(Boolean).join(' · ');
      var nn = tg.network_names || {}, netSaid = Object.keys(tg.networks || {}).sort().map(function (k) { return (k === '*' ? t('tg.everyCard') : k) + ' → ' + (nn[k] || tg.networks[k]); }).join(', ');
      var move = function (d) { var j = i + d; if (j < 0 || j >= D.rules.length) return; var a = D.rules[i]; D.rules[i] = D.rules[j]; D.rules[j] = a; R.dirty = true; K.render(); };
      var open = !!r._open;
      var card = el('li', { class: 'rule-card' + (open ? ' is-open' : ''), 'data-rule': r.name || '(new)' },
        el('div', { class: 'rule-head' }, el('span', { class: 'rule-n' }, String(i + 1)),
          el('div', { class: 'grow' }, el('strong', null, r.name || t('rules.unnamed')), el('div', { class: 'small muted' }, said.length ? said.join(' · ') : t('rules.matchAll'), where ? ' → ' + where : ''),
            r.app_group ? el('div', { class: 'small muted', 'data-rule-group': r.app_group }, t('rules.groupSaid', { group: r.app_group, tier: r.app_tier || 1 })) : null, netSaid ? el('div', { class: 'small muted', 'data-rule-nets': '1' }, netSaid) : null),
          button(null, { variant: 'quiet', size: 'icon', icon: 'up', ariaLabel: t('rules.up'), key: 'rule-up-' + i, disabled: i === 0, onClick: function () { move(-1); } }),
          button(null, { variant: 'quiet', size: 'icon', icon: 'down', ariaLabel: t('rules.down'), key: 'rule-down-' + i, disabled: i === D.rules.length - 1, onClick: function () { move(1); } }),
          button(t(open ? 'common.close' : 'rules.edit'), { variant: 'secondary', size: 'sm', key: 'rule-edit-' + i, onClick: function () { r._open = !open; K.render(); } })));
      if (!open) return card;
      var body = el('div', { class: 'rule-body', 'data-form': 'rule-' + i });
      body.appendChild(U.field(t('rules.name'), U.input(r, 'name', { key: 'rule-name-' + i, onInput: dirty })));
      body.appendChild(el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('rules.when')), el('p', { class: 'field-hint' }, t('rules.whenHint')),
        el('div', { class: 'rule-match' }, MATCH.map(function (k) { return U.field(t('rules.m.' + k), U.input(r.match, k, { key: 'rule-m-' + k + '-' + i, placeholder: MATCH_EX[k] || '', onInput: dirty }), { optional: true }); }))));
      body.appendChild(el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('rules.goes')), targetPart(r._tg, { key: 'rule-' + i, onChange: dirty })));
      // Seldom needed: folded, open when the rule names a group.
      if (K.feat('app-groups') || r.app_group) {
        A.folds = A.folds || {};
        if (A.folds['rule-ag-' + i] == null) A.folds['rule-ag-' + i] = !!r.app_group;
        if (r.app_tier != null) r.app_tier = String(r.app_tier);
        body.appendChild(K.fold('rule-ag-' + i, t('rules.group'), [el('p', { class: 'field-hint' }, t('rules.groupHint')), el('div', { class: 'rule-match' },
          U.field(t('rules.groupName'), U.input(r, 'app_group', { key: 'rule-ag-' + i, placeholder: 'erp-shop', onInput: dirty }), { optional: true }),
          U.field(t('rules.groupTier'), U.input(r, 'app_tier', { key: 'rule-agt-' + i, inputmode: 'numeric', placeholder: '1', onInput: dirty }), { optional: true }))], 'fold-quiet'));
      }
      body.appendChild(el('div', { class: 'row' }, button(t('rules.remove'), { variant: 'quiet-danger', size: 'sm', icon: 'trash', key: 'rule-rm-' + i, onClick: function () { D.rules.splice(i, 1); R.dirty = true; K.render(); } })));
      card.appendChild(body);
      return card;
    }

    // ------------------------------------------- 11. on a machine's page
    // handover: where it goes in SCP, the hand-over at the cutover, and a
    // failed one said plainly with "Hand over again".
    // The two answers to a refused hand-over; the machine's main card and
    // its queue row offer the same ones (app.js perform).
    function whoOf(j) { var tg = j.target || {}; return tg.tenant_name || tg.tenant || 'admin'; }
    function handOver(j) {
      return K.api('/api/jobs/' + enc(j.id) + '/handover', { method: 'POST' }).then(function () { U.toast(t('ho.asked', { tenant: whoOf(j) }), 'ok'); return K.load(); }, function (e) { K.failToast(e, 'err.action'); });
    }
    function startAnyway(j) {
      return U.dialog({ title: t('ho.anywayTitle'), intro: t('ho.anywayIntro', { tenant: whoOf(j) }), icon: 'alert', confirm: t('ho.anywayDo') }).then(function (ok) {
        if (!ok) return;
        return K.api('/api/machines/act', { method: 'POST', body: { action: 'start-anyway', ids: [j.id] } }).then(function (r) {
          var ref = (r.refused || [])[0];
          if (ref) U.toast(ref.reason, 'bad'); else U.toast(t('ho.anywayDone'), 'ok');
          return K.load();
        }, function (e) { K.failToast(e, 'err.action'); });
      });
    }
    // giveUp: the cutover ends without the new VM, and the source, shut down
    // or taken off the network for it, is brought back.
    function giveUp(j) {
      return U.dialog({ title: t('ho.giveUpTitle'), intro: t('ho.giveUpIntro'), icon: 'alert', confirm: t('ho.giveUpDo') }).then(function (ok) {
        if (ok) return K.api('/api/jobs/' + enc(j.id) + '/stop', { method: 'POST' }).then(function () { U.toast(t('ho.giveUpDone'), 'ok'); return K.load(); }, function (e) { K.failToast(e, 'err.action'); });
      });
    }
    // scpTodo: what to do about a refusal in SCP's or the manager's own
    // words, for the ones hcimig knows (docs/operations.md 7.4). known:
    // '' instead of the general advice when it is none of them.
    var TODO = [[/cores left|of memory left|GB (of [^ ]+ )?left|quota/i, 'scp.todo.quota'], [/is not linked to resource pool/i, 'scp.todo.link'], [/has no group/i, 'scp.todo.group'],
      [/has no network|is not one of tenant|needs one of tenant/i, 'scp.todo.network'], [/storage class/i, 'scp.todo.storage'], [/sign in to SCP|secret key/i, 'scp.todo.signin']];
    function scpTodo(text, known) {
      for (var i = 0; i < TODO.length; i++) if (TODO[i][0].test(text || '')) return t(TODO[i][1]);
      return known ? '' : t('scp.todo.other');
    }
    // todoKind: which of the known refusals a text is ('quota', 'link', …),
    // '' for none: the list of refused machines has advice of its own.
    function todoKind(text) {
      for (var i = 0; i < TODO.length; i++) if (TODO[i][0].test(text || '')) return TODO[i][1].slice('scp.todo.'.length);
      return '';
    }
    function machinePart(it) {
      var j = it.job, tg = j && j.target;
      if (!tg || (!tg.pool && !tg.rule)) return null;
      var x = j.scp || null, rows = [];
      if (tg.pool) rows.push([t('tg.pool'), tg.pool_name || tg.pool], [t('tg.tenant'), tg.tenant_name || tg.tenant || t('tg.noTenant')], [t('tg.group'), tg.group_name || tg.group || t('tg.groupDefault')]);
      else rows.push([t('setup.dest'), K.destLabel(tg.destination || j.destination)]);
      (tg.cards || []).forEach(function (c, i) { rows.push([t('tg.card', { n: i + 1 }), (c.label || c.network) + (c.ip ? ' · ' + c.ip : '')]); });
      if (tg.rule) rows.push([t('tg.rule'), tg.rule]);
      var out = el('section', { class: 'spec-card scp-part', 'data-scp-part': x ? x.state : 'none' }, el('h3', { class: 'spec-title' }, t(tg.pool ? 'scp.where' : 'tg.whereShort')));
      if (x && x.state === 'failed') {
        var who = tg.tenant_name || tg.tenant || 'admin';
        out.appendChild(el('div', { class: 'next tone-warn', 'data-handover': 'failed' },
          el('div', { class: 'next-head' }, el('span', { class: 'next-icon', 'aria-hidden': 'true' }, icon('alert')),
            el('div', { class: 'next-titles' }, el('p', { class: 'next-eyebrow' }, t('ho.eyebrow')), el('h2', { class: 'next-title' }, t('ho.title', { tenant: who })))),
          el('p', { class: 'next-body server-text', 'data-scp-error': '1' }, x.error),
          // One it does not know is still not left bare: where to read more.
          el('p', { class: 'small', 'data-scp-todo': todoKind(x.error) || 'task' }, scpTodo(x.error, true) || t('scp.todo.task')),
          el('p', { class: 'small', 'data-started': String(!!x.started) }, t(x.started ? 'ho.started' : 'ho.notStarted')),
          !x.pending ? el('p', { class: 'small', 'data-note': 'anyway' }, icon('info'), ' ', t('ho.anywayNote', { tenant: who })) : null,
          el('p', { class: 'small muted' }, t('ho.what')),
          el('div', { class: 'row' }, button(t('ho.again'), { variant: 'primary', icon: 'refresh', key: 'handover-' + j.id, onClick: function () { return handOver(j); } }),
          // Start outside the tenant (round 5): the VM starts on HCI outside its tenant;
          // offered while the machine waits for the hand-over (scp.pending).
          x.pending && (!K.canAct || K.canAct()) ? button(t('ho.anyway'), { variant: 'secondary', icon: 'play', key: 'handover-anyway-' + j.id, onClick: function () { return startAnyway(j); } }) : null,
          // Its source is off for this cutover: the third way, back to it.
          x.pending && (j.source_off_first || j.source_net_off_first) && (!K.canAct || K.canAct()) ? button(t('ho.giveUp'), { variant: 'quiet', key: 'handover-giveup-' + j.id, onClick: function () { return giveUp(j); } }) : null)));
      } else if (x && (x.state === 'running')) out.appendChild(el('p', { class: 'small', 'data-handover': 'running' }, el('span', { class: 'spinner', 'aria-hidden': 'true' }), ' ', t('ho.running')));
      else if (x && x.state === 'done') out.appendChild(el('p', { class: 'small ok-text', 'data-handover': 'done' }, icon('check'), ' ', t('ho.done', { tenant: tg.tenant_name || t('tg.noTenant'), s: x.seconds || 0 }), ' ', t(x.started ? 'ho.started' : 'ho.notStarted')));
      else if (x && x.state === 'waiting') out.appendChild(el('p', { class: 'small muted', 'data-handover': 'waiting' }, t('ho.waiting')));
      out.appendChild(U.dl(rows));
      if (x && x.task_text) out.appendChild(el('p', { class: 'small muted server-text' }, x.task_text));
      return out;
    }

    return { hasRules: hasRules, moveFocus: moveFocus, section: section, addScreen: addScreen, targetPart: targetPart, targetOf: targetOf, newTarget: newTarget, fromTarget: fromTarget, missing: missing, dryRun: dryRun,
      rulesScreen: rulesScreen, machinePart: machinePart, scpTodo: scpTodo, todoKind: todoKind, handOver: handOver, startAnyway: startAnyway, readyPools: readyPools, scpConns: scpConns, info: info, editRoute: editRoute };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
