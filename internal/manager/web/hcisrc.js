/* hcimig console: VMs of a Sangfor HCI read as sources. The manager starts
   a powered-off VM from its boot image itself (hcisource.go) and puts the
   VM back as it was afterwards; this draws what it did to each VM, what is
   still changed, and the buttons to put a VM back. */
(function (root) {
  'use strict';
  var HC = root.HC = root.HC || {};
  var t = function (k, v) { return HC.t(k, v); };

  var TONE = { preparing: 'info', starting: 'info', reported: 'ok', restoring: 'info', restored: 'neutral', failed: 'bad' };
  var CH_TONE = { asked: 'warn', done: 'info', restored: 'ok', failed: 'bad', left: 'neutral' };
  var BUSY = { preparing: true, restoring: true };

  // The records of one HCI connection: the newest per VM; put-back ones
  // only for a day.
  function recordsFor(S, c) {
    var seen = {}, now = Date.now();
    return (S.hci_sources || []).filter(function (r) {
      if (r.url !== c.url || seen[r.vmid]) return false;
      seen[r.vmid] = true;
      return r.state !== 'restored' || now - Date.parse(r.updated) < 86400000;
    });
  }
  function forNode(S, id) {
    return id ? (S.hci_sources || []).filter(function (r) { return r.node_id === id; })[0] || null : null;
  }

  var CH_ICON = { cd: 'disc', boot: 'list', power: 'power' };
  // val: what a setting was and is, in the reader's words ("empty", "disk first").
  function val(v) { var k = 'hs.v.' + String(v || '').replace(/ /g, '-'); return v ? HC.hasText(k) ? t(k) : v : '—'; }
  // rich: the add page's look (an icon per change); the machine page keeps its plain rows.
  function changeList(r, rich) {
    var U = HC.ui, el = U.el;
    if (!(r.changes || []).length) return el('p', { class: 'small muted' }, t('hs.noChanges'));
    var said = {}; // one failure, in several rows, is said in the first
    return el('ul', { class: 'plain-list' + (rich ? ' hs-changes' : ''), 'data-hs-changes': r.id }, r.changes.map(function (c) {
      return el('li', { class: 'plain-row' + (rich ? ' hs-change' : ''), 'data-change': c.what, 'data-state': c.state },
        rich ? el('span', { class: 'hs-change-icon', 'aria-hidden': 'true' }, U.icon(CH_ICON[c.what] || 'gear')) : null,
        el('span', { class: 'grow small' }, t('hs.ch.' + c.what, { from: val(c.from), to: val(c.to) })),
        U.badge(CH_TONE[c.state] || 'neutral', t('hs.chs.' + c.state)),
        c.error && !said[c.error] && (said[c.error] = true) ? el('div', { class: 'small server-text' }, c.error) : null);
    }));
  }

  // asked: post(word) starts a VM from the boot image. Where HCI does not tell
  // what the VM's disk is on, the manager changes nothing and answers with
  // disk_may_move: the person is asked, and post(true) is their word for it.
  // null: they said no.
  function asked(post, name) {
    return post(false).then(null, function (e) {
      if (!e || e.code !== 'disk_may_move') throw e;
      return HC.ui.dialog({ title: t('hs.ask.title', { name: e.vm || name }), intro: t(e.body && e.body.both ? 'hs.ask.both' : 'hs.ask.intro'), lines: [t('hs.ask.l1'), t('hs.ask.l2'), t('hs.ask.l3'), t('hs.ask.l4')], confirm: t('hs.ask.go'), danger: true, icon: 'alert' })
        .then(function (yes) { return yes ? post(true) : null; });
    });
  }
  // disksNote: what became of the disk of such a VM, as the ISO saw it.
  function disksNote(r) {
    var U = HC.ui, el = U.el, d = r.disks;
    if (d === 'moved' || d === 'maybe') return el('div', { 'data-hs-disks': d }, U.callout(d === 'moved' ? 'bad' : 'warn', t('hs.disks.' + d + '.title'), [el('p', null, t('hs.disks.' + d)), el('p', null, t('hs.disks.todo'))]));
    return d ? el('p', { class: 'small muted', 'data-hs-disks': d }, t('hs.disks.' + d)) : null;
  }

  // putBack asks first, then POST /detach (the same call that removes any
  // other agentless source).
  function putBack(c, r, ctx) {
    return HC.ui.dialog({ title: t('hs.putBack.title', { name: r.name }), lines: [t('hs.putBack.l1'), t('hs.putBack.l2')], confirm: t(r.state === 'failed' ? 'hs.putBackAgain' : 'hs.putBack') })
      .then(function (ok) {
        if (!ok) return null;
        if (ctx.isOffline()) { HC.ui.toast(t('conn.actionOffline'), 'bad'); return null; }
        return ctx.api('/api/connections/' + encodeURIComponent(c.name) + '/detach?vm=' + encodeURIComponent(r.vmid), { method: 'POST' })
          .then(function () { HC.ui.toast(t('hs.putBack.started', { name: r.name }), 'ok'); return ctx.load(); }, function (e) { ctx.failToast(e, 'err.action'); });
      });
  }

  var STATE_ICON = { reported: 'check', restored: 'check', failed: 'alert', starting: 'power', preparing: 'disc', restoring: 'refresh' };
  // A fold whose open state survives the next redraw (ctx.forms.hsFold).
  function fold(ctx, key, summary, body) {
    var U = HC.ui, el = U.el, F = ctx.forms.hsFold || (ctx.forms.hsFold = {});
    var d = el('details', { class: 'fold fold-quiet', open: F[key] ? true : null }, el('summary', null, U.icon('next', 'fold-icon'), summary), el('div', { class: 'fold-body' }, body));
    d.addEventListener('toggle', function () { F[key] = !!d.open; });
    return d;
  }
  // ownWords: the manager's sentence where the usual one would not be true: the VM was left as it is (deleted, or it
  // runs its own system again), or a migration that it had goes on with it. '' for any other.
  function ownWords(r) {
    var d = r.detail || '';
    if (!(r.state === 'restored' ? /^(the VM was deleted in HCI|a person started this VM again in HCI)/ : r.state === 'reported' ? /^reports in as the source of the migration / : /^$/).test(d) || !d) return '';
    d = HC.core.managerText(d);
    return d.charAt(0).toUpperCase() + d.slice(1) + (HC.lang() === 'th' || /[.]$/.test(d) ? '' : '.');
  }
  function record(c, r, ctx) {
    var U = HC.ui, el = U.el, vars = { name: r.name, conn: r.connection }, d = r.detail || '';
    // It is to be put back, and waits for the sign-in to its HCI.
    var waits = /^waiting for the sign-in to /.test(d), late = r.late && r.state === 'starting' && !waits, up = r.state === 'preparing' && /^uploading .*: (\d+%)$/.exec(d);
    var box = el('div', { class: 'subcard hs-rec', 'data-hci-source': r.id, 'data-state': r.state },
      el('div', { class: 'subcard-head' },
        el('div', { class: 'hs-rec-id' }, el('span', { class: 'hs-rec-icon', 'aria-hidden': 'true' }, U.icon('vm')),
          el('div', null, el('h4', { class: 'card-title' }, r.name), el('p', { class: 'muted small' }, t('hs.vmid', { id: r.vmid })))),
        waits ? U.badge('warn', t('clean.hcisrc.state.changed')) : U.badge(TONE[r.state] || 'neutral', t('hs.state.' + r.state))));
    // "As it was" is said only where nothing is known to be different.
    var what = r.state === 'restored' && ((r.notes || []).length || r.disks === 'moved' || r.disks === 'maybe') ? 'clean.hcisrc.restored' : waits ? 'clean.hcisrc.changed' : up ? 'hs.what.uploading' : 'hs.what.' + r.state;
    if (up) vars.pct = up[1];
    var says = ownWords(r) || t(what, vars);
    if (late) box.appendChild(U.callout('warn', t('hs.late.title', { name: r.name, when: HC.core.when(r.updated, Date.now()) }), el('p', null, t('hs.late.text', vars))));
    else if ((BUSY[r.state] || r.busy) && !waits) box.appendChild(el('div', { class: 'collector-line is-busy', role: 'status' }, el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, says)));
    else box.appendChild(el('p', { class: 'hs-status' }, U.icon(waits ? 'lock' : STATE_ICON[r.state] || 'info'), el('span', null, says)));
    // Why it could not be put back, unless a change below says it.
    if (r.state === 'failed' && d && !(r.changes || []).some(function (c) { return c.error && d.indexOf(c.error) >= 0; })) box.appendChild(el('p', { class: 'small muted server-text' }, HC.core.managerText(d)));
    if (r.disk_word) box.appendChild(el('p', { class: 'small muted' }, t('hs.word', { who: r.disk_word.by, when: HC.core.when(r.disk_word.at, Date.now()) })));
    var disks = disksNote(r);
    if (disks) box.appendChild(disks);
    if (r.error) box.appendChild(el('p', { class: 'small' }, t('hs.startErr'), ' ', el('span', { class: 'server-text' }, r.error)));
    // What was changed on the VM: open while something could not be put
    // back, one line to open otherwise.
    var stuck = r.state === 'failed' || (r.changes || []).some(function (x) { return x.state === 'failed'; });
    if (stuck) box.appendChild(el('div', { class: 'stack' }, el('h5', { class: 'hs-changes-title' }, t('hs.changes')), changeList(r, true)));
    else box.appendChild(fold(ctx, r.id, t('hs.changes'), changeList(r, true)));
    if ((r.notes || []).length) box.appendChild(U.callout('warn', t('hs.notes.title'), [el('p', null, t('hs.notes.text'))].concat(r.notes.map(function (n) { return el('p', { class: 'small server-text' }, n); }))));
    var acts = [];
    if (r.state === 'reported' && !waits && r.node_id && !r.job && ctx.sourceById(r.node_id)) acts.push(U.linkButton(t('act.setup'), '#/setup/' + encodeURIComponent(r.node_id), { variant: 'primary', size: 'sm' }));
    if (!r.busy && c.unlocked && (r.state === 'starting' || r.state === 'reported' || r.state === 'failed')) {
      acts.push(U.button(t(r.state === 'failed' ? 'hs.putBackAgain' : 'hs.putBack'), { variant: r.state === 'failed' ? 'primary' : 'secondary', size: 'sm', key: 'hs-back-' + r.id, onClick: function () { return putBack(c, r, ctx); } }));
    }
    if (acts.length) box.appendChild(el('div', { class: 'row' }, acts));
    return box;
  }

  // block: what the manager did to the VMs of this HCI (null: nothing).
  function block(S, c, ctx) {
    var rs = recordsFor(S, c);
    if (!rs.length) return null;
    var el = HC.ui.el;
    return el('div', { class: 'stack', 'data-hci-sources': c.name }, el('h3', { class: 'card-title hs-block-title' }, HC.ui.icon('disc'), t('hs.title')), rs.map(function (r) { return record(c, r, ctx); }));
  }

  // byId: add a VM by its ID when HCI's VM list cannot be read.
  function byId(c, ctx) {
    var U = HC.ui, el = U.el, F = ctx.forms.hsid || (ctx.forms.hsid = { id: '' });
    var go = function () {
      var id = String(F.id || '').trim();
      if (!/^\d{1,20}$/.test(id)) { U.toast(t('hs.byId.bad'), 'bad'); return null; }
      if (ctx.isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
      return asked(function (word) { return ctx.api('/api/connections/' + encodeURIComponent(c.name) + '/attach?vm=' + encodeURIComponent(id) + (word ? '&disk_may_move=yes' : ''), { method: 'POST' }); }, id)
        .then(function (r) { if (!r) return null; F.id = ''; U.toast(t('hs.adding', { vm: id }), 'ok'); return ctx.load(); }, function (e) { ctx.failToast(e, 'err.action'); });
    };
    return el('form', { class: 'subcard', 'data-form': 'hs-byid', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('h4', { class: 'card-title' }, t('hs.byId.title')),
      el('div', { class: 'row row-end' },
        U.field(t('hs.byId.label'), U.input(F, 'id', { key: 'hs-id', inputmode: 'numeric', autocomplete: 'off' }), { hint: t('hs.byId.hint'), cls: 'grow' }),
        U.button(t('vs.add'), { variant: 'primary', key: 'hs-id-go', onClick: go })));
  }

  // Above the list when some VMs cannot be added because they run (their rows say so): the other ways.
  function listNote(list) {
    var el = HC.ui.el;
    return (list || []).some(function (v) { return v.blocked === 'hs.blk.running'; })
      ? el('p', { class: 'small muted', 'data-hs-running': '' }, t('hs.running.text')) : null;
  }

  // The machine page's Clean up row for a source that was an HCI VM. waits: it is not back as it was and needs a
  // person: putting it back failed, or waits for the sign-in to its HCI.
  function cleanState(r) { return r.state === 'restored' ? 'restored' : r.state === 'failed' ? 'failed' : r.state === 'restoring' ? 'restoring' : 'changed'; }
  function waits(S, it) { var r = forNode(S, it.src && it.src.id); return !!r && /^(failed|changed)$/.test(cleanState(r)); }
  function cleanRow(S, it) {
    var r = forNode(S, it.src && it.src.id);
    if (!r) return null;
    var U = HC.ui, el = U.el, st = cleanState(r);
    return el('li', { class: 'cleanup-row', 'data-cleanup': 'hcisrc', 'data-state': st },
      el('div', { class: 'cleanup-head' }, el('span', { class: 'cleanup-what' }, t('clean.hcisrc')),
        U.badge({ restored: 'ok', failed: 'bad', restoring: 'info', changed: 'warn' }[st], t('clean.hcisrc.state.' + st))),
      el('p', { class: 'small muted' }, st === 'restored' && ownWords(r) || t('clean.hcisrc.' + st, { name: r.name, conn: r.connection })),
      changeList(r),
      disksNote(r),
      st === 'failed' || st === 'changed' ? el('div', { class: 'row' }, U.linkButton(t('clean.hcisrc.link'), '#/add/hci', { variant: 'secondary', size: 'sm' })) : null);
  }

  HC.hcisrc = { asked: asked, block: block, byId: byId, listNote: listNote, cleanRow: cleanRow, waits: waits, recordsFor: recordsFor, forNode: forNode };
})(typeof window !== 'undefined' ? window : globalThis);
