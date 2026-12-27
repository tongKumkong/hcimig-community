/* hcimig console: application groups. The machines of one business service
   (a database, its application servers, its web servers) that are cut over
   together, in an order, or not at all. They live with Waves: the list, one
   group's page (its tiers, its cutover and what a held one waits for), the
   form, the line on a machine's page and in its cutover dialog, the held
   groups on Today, and the machines that may be missing in a group or a
   wave. The manager decides everything; this draws it. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function enc(s) { return encodeURIComponent(s); }
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); }
  var NAME_RE = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
  var TONE = { empty: 'neutral', copying: 'info', ready: 'ok', 'cutting-over': 'warn', held: 'bad', 'giving-up': 'warn', done: 'ok', 'partly-done': 'warn', 'going-back': 'warn', 'went-back': 'warn', stopped: 'bad' };
  var PART_TONE = { 'left-out': 'neutral', waiting: 'neutral', 'copy-before': 'info', 'final-copy': 'info', ready: 'ok', 'source-told': 'ok', starting: 'warn', started: 'warn', up: 'ok', failed: 'bad', 'given-up': 'neutral', 'went-back': 'warn' };
  var MAX_TIER = 20;

  HC.groups = { make: function (K) {
    var A = K.A;

    // ------------------------------------------------------------ data
    function load() {
      var X = A.groups || (A.groups = { list: null, at: 0, loading: null, err: null });
      if (X.loading) return X.loading;
      X.of = A.changes;
      X.loading = K.api('/api/app-groups').then(function (r) { X.at = Date.now(); X.loading = null; take(X, 'list', r.groups || []); return X.list; },
        function (e) { X.err = e; X.at = Date.now(); X.loading = null; K.requestRender(); return null; });
      return X.loading;
    }
    function list() {
      var X = A.groups;
      if (!X || (!X.loading && Date.now() - X.at > 15000)) load();
      return (A.groups && A.groups.list) || null;
    }
    function loadOne(name) {
      var X = A.group && A.group.name === name ? A.group : (A.group = { name: name, data: null, err: null, loading: null, at: 0 });
      // A cutover that runs is read more often than a group at rest.
      var every = X.data && X.data.cutover && X.data.cutover.active ? 3000 : 8000;
      if (!X.loading && Date.now() - X.at > every) {
        X.of = A.changes;
        X.loading = K.api('/api/app-groups/' + enc(name)).then(function (d) { X.at = Date.now(); X.loading = null; take(X, 'data', d); },
          function (e) { X.err = e; X.at = Date.now(); X.loading = null; K.requestRender(); });
      }
      return X;
    }
    // take: an answer that says what the last one said draws nothing.
    function take(X, k, v) {
      var text = JSON.stringify(v), same = text === X.text && !X.err;
      X.text = text; X[k] = v; X.err = null;
      if (!same) K.requestRender();
    }
    // stale: this page changed something; what is shown is read again.
    function stale() { if (A.groups) A.groups.at = 0; if (A.group) A.group.at = 0; }
    // changed: the manager says something changed. Read again, at most
    // every second and a half however many changes it reports.
    function changed(r) {
      var X = r && r.name === 'groups' ? A.groups : A.group;
      if (!X) return;
      // Read a moment ago, or being read: once more afterwards, so the
      // last change is never the one that is missed.
      var wait = X.loading ? 400 : 1500 - (Date.now() - X.at);
      if (wait > 0) {
        if (!X.later) X.later = root.setTimeout(function () { X.later = null; var now = A.route; if (now && now.name === r.name && now.id === r.id) changed(now); }, wait);
        return;
      }
      X.at = 0;
      if (r.name === 'groups') load(); else if (r.id && X.name === r.id) loadOne(r.id);
    }
    // opened: read again when something has changed since it was read.
    function opened(r) { var X = r.name === 'groups' ? A.groups : A.group; if (X && X.of !== A.changes) changed(r); }
    function localInput(iso) {
      var d = new Date(iso), p = function (n) { return (n < 10 ? '0' : '') + n; };
      return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + 'T' + p(d.getHours()) + ':' + p(d.getMinutes());
    }
    // badge: a cutover that is being given up does not cut over any more.
    function badge(state, cut) { if (state === 'cutting-over' && cut && cut.phase === 'giving-up') state = cut.phase; return U.badge(TONE[state] || 'neutral', t('ag.state.' + state)); }
    // cutLine: a cutover in one line: where it is, and how many are that far.
    function cutLine(cut) {
      var p = cut.phase, n = cut.machines || 0;
      if (p === 'giving-up' && (cut.started || 0) + (cut.went_back || 0)) return t('ag.takingBack');
      var s = t('ag.phase.' + p, { tier: cut.tier || 1, tiers: cut.tiers || 1 });
      if (p === 'going-back') return s + ' · ' + t('ag.backProgress', { n: cut.went_back || 0, m: n });
      if (p === 'final-copies' || p === 'waiting') return s + ' · ' + t('ag.readyOf', { ready: cut.ready || 0, n: n });
      return p === 'starting' ? s + ' · ' + t('ag.startedOf', { started: cut.started || 0, n: n, up: cut.up || 0 }) : s;
    }
    function holdText(h) { return h.name ? h.name + ': ' + C.toReader(h.text) : K.asSentence(C.toReader(h.text)); }

    // tabs: Waves | Application groups, on both lists.
    function tabs(now) {
      return el('div', { class: 'seg ag-tabs', role: 'group', 'aria-label': t('ag.tabs') }, [['waves', '#/waves', t('wv.title')], ['groups', '#/groups', t('ag.title')]].map(function (x) {
        return el('a', { class: 'seg-btn', href: x[1], 'aria-current': now === x[0] ? 'true' : null, 'data-ag-tab': x[0] }, x[2]);
      }));
    }

    // ------------------------------------------------------- the list
    function listScreen() {
      var gs = list(), X = A.groups || {}, act = K.canAct();
      var page = el('div', { class: 'page page-groups' });
      var held = (gs || []).filter(function (g) { return g.state === 'held'; }).length;
      page.appendChild(el('div', { class: 'page-head' },
        el('div', null, el('h1', { class: 'page-title' }, t('ag.title')), el('p', { class: 'page-sub' }, gs ? (gs.length ? tn('ag.sub', gs.length, { n: gs.length }) + (held ? ' · ' + tn('ag.subHeld', held, { n: held }) : '') : '') : t('common.loading'))),
        act && !(gs && !gs.length) ? el('div', { class: 'page-actions' }, U.linkButton(t('ag.new'), '#/groups/new', { variant: 'primary', icon: 'plus', key: 'ag-new' })) : null));
      page.appendChild(tabs('groups'));
      if (X.err && !gs) { page.appendChild(U.problem(t('ag.loadErr'), X.err.message, null, [button(t('act.retry'), { variant: 'secondary', icon: 'refresh', onClick: function () { A.groups = null; load(); } })])); return page; }
      if (!gs) { page.appendChild(el('div', { class: 'card' }, U.skeleton(3, t('ag.loading')))); return page; }
      if (!gs.length) {
        page.appendChild(U.empty('wave', t(K.limited() ? 'ag.noneTitle' : 'ag.emptyTitle'), t(act ? 'ag.emptyText' : 'ag.emptyTextRo'), act ? [U.linkButton(t('ag.new'), '#/groups/new', { variant: 'primary', icon: 'plus' })] : null));
        return page;
      }
      var f = A.forms.agList || (A.forms.agList = { q: '' });
      var listBox = el('div', { class: 'wv-list', role: 'list' });
      var draw = function () {
        var q = String(f.q || '').trim().toLowerCase();
        // Held first: they wait for a person.
        var shown = gs.filter(function (g) { return !q || (g.name + ' ' + (g.note || '')).toLowerCase().indexOf(q) >= 0; })
          .sort(function (a, b) { return (b.state === 'held') - (a.state === 'held') || (a.name < b.name ? -1 : 1); });
        clear(listBox);
        if (!shown.length) listBox.appendChild(el('p', { class: 'muted small' }, t('fl.noneMatch')));
        shown.slice(0, 300).forEach(function (g) { listBox.appendChild(row(g)); });
        if (shown.length > 300) listBox.appendChild(el('p', { class: 'muted small' }, t('fl.more', { n: shown.length - 300 })));
      };
      if (gs.length > 6) {
        var s = U.input(f, 'q', { type: 'search', placeholder: t('ag.searchPh'), key: 'ag-q', onInput: function () { draw(); } });
        s.setAttribute('aria-label', t('ag.searchPh'));
        page.appendChild(el('div', { class: 'toolbar wv-tools' }, el('div', { class: 'search' }, icon('search'), s)));
      }
      page.appendChild(listBox);
      draw();
      return page;
    }
    function row(g) {
      var c = g.counts || {}, cut = g.cutover, held = g.state === 'held';
      var line = held ? holdText(cut.hold) : cut && cut.active ? cutLine(cut) : g.cutover_plan ? planText(g) : g.plan_missed ? missedText(g) : '';
      return el('a', { class: 'card wv-row ag-row' + (held ? ' is-held' : ''), href: '#/groups/' + enc(g.name), role: 'listitem', 'data-group': g.name, 'data-group-state': g.state },
        el('div', { class: 'wv-row-head' }, el('span', { class: 'wv-name' }, g.name), badge(g.state, cut), el('span', { class: 'grow' }),
          el('span', { class: 'small muted' }, tn('common.machines', c.machines || 0, { n: c.machines || 0 }), c.tiers ? ' · ' + tn('ag.tiers', c.tiers, { n: c.tiers }) : '')),
        g.note ? el('p', { class: 'small ag-row-note' }, g.note) : null,
        line ? el('p', { class: 'small ag-row-line' + (held ? ' bad-text' : g.plan_missed ? ' warn-text' : ' muted') + ' server-text', 'data-group-line': '1' }, held ? icon('alert') : null, held ? ' ' : null, line) : null);
    }

    // ------------------------------------------------ one group's page
    function groupScreen(r) {
      var X = loadOne(r.id), d = X.data;
      var page = el('div', { class: 'page page-group' }, K.back('#/groups', t('ag.title')));
      if (X.err && !d) {
        page.appendChild(X.err.status === 404 ? U.empty('search', t('ag.goneTitle'), t('ag.goneText'), [U.linkButton(t('ag.title'), '#/groups', { variant: 'primary' })], 'h1')
          : U.problem(t('ag.loadErr'), X.err.message));
        return page;
      }
      if (!d) { page.appendChild(el('div', { class: 'card' }, U.skeleton(3, t('ag.loadingOne', { name: r.id })))); return page; }
      var g = d.group, c = d.counts || {}, cut = d.cutover || null, act = K.canAct(), active = !!(cut && cut.active), held = active && cut.hold;
      // A cutover that runs is drawn again now and then, whatever the
      // manager reports (the time a hold has lasted, a tier's wait).
      if (active && !X.timer) X.timer = root.setTimeout(function () { X.timer = null; if (A.group === X && A.route && A.route.name === 'group' && A.route.id === X.name) K.requestRender(true); }, 5000);
      page.appendChild(el('div', { class: 'page-head wv-head' },
        el('div', null, el('h1', { class: 'page-title' }, g.name, ' ', badge(d.state, cut)), g.note ? el('p', { class: 'page-sub' }, g.note) : null,
          c.machines ? el('p', { class: 'small muted' }, tn('common.machines', c.machines, { n: c.machines }), c.tiers ? ' · ' + tn('ag.tiers', c.tiers, { n: c.tiers }) : '') : null),
        el('div', { class: 'page-actions' }, c.machines ? K.reportLink({ app_group: g.name }) : null,
          act && !active ? U.linkButton(t('ag.edit'), '#/groups/' + enc(g.name) + '/edit', { variant: 'secondary', size: 'sm', icon: 'gear', key: 'ag-edit' }) : null)));
      if (held) page.appendChild(holdBox(d));
      else if (active) page.appendChild(progressBox(d));
      else {
        if (cut) page.appendChild(lastBox(cut, g));
        if (d.bring_back) page.appendChild(el('p', { class: 'small warn-text', role: 'status', 'data-bring-back': String(d.bring_back.count) }, icon('power'), ' ',
          tn('ag.bringBack', d.bring_back.count, { names: names(d.bring_back.names) })));
        if (act && d.go_back && (d.go_back.started || []).length) page.appendChild(el('div', { class: 'row' }, button(t('ag.do.goBack'), { variant: 'quiet-danger', size: 'sm', key: 'ag-go-back', onClick: function () { return askGoBack(g, d.go_back); } })));
        K.putRightLines(d).forEach(function (n) { page.appendChild(n); });
        if (act && c.machines && c.done < c.machines) page.appendChild(actions(d));
      }
      if (!act) page.appendChild(el('p', { class: 'quiet-line small' }, icon('info'), ' ', t('acct.lookOnly')));
      var res = A.groupResult && A.groupResult.group === g.name ? A.groupResult : null;
      if (res && (res.refused || []).length) page.appendChild(resultBox(res));
      if (!c.machines) {
        page.appendChild(U.empty('wave', t('ag.noMachinesTitle'), t('ag.noMachinesText'), act ? [button(t('ag.add'), { variant: 'primary', icon: 'plus', key: 'ag-add', onClick: function () { return addDialog(d); } })] : null));
        return page;
      }
      page.appendChild(tiers(d, act && !active));
      return page;
    }
    // holdBox: the cutover waits for a person: one reason, the choices.
    function holdBox(d) {
      var g = d.group, cut = d.cutover, h = cut.hold, ch = h.choices || [], act = K.canAct();
      // Still under way by itself: the hold ends with it, and to try again is to wait longer (manager/appgroupcut.go, holdWaits).
      var waits = h.why === 'too-long' || h.why === 'copy-stuck' || h.why === 'not-up';
      var back = cut.phase === 'giving-up' || cut.phase === 'going-back'; // a new VM could not be powered off
      var btns = !act ? [] : [
        h.card && !K.limited() ? U.linkButton(t('act.planCard'), K.cardHref(h.card), { variant: 'primary', icon: 'arrow', key: 'ag-card' }) : null,
        ch.indexOf('retry') >= 0 ? button(t(waits ? 'ag.do.wait' : 'ag.do.retry'), { variant: 'primary', icon: waits ? 'clock' : 'refresh', key: 'ag-retry', onClick: function () { return send(g, 'retry', {}); } }) : null,
        back && ch.indexOf('start-good') >= 0 ? button(t('ag.do.leave'), { variant: 'secondary', key: 'ag-start-good', onClick: function () {
          return U.dialog({ title: t('ag.ask.leave', { name: g.name, machine: h.name || '' }), danger: true, icon: 'alert', lines: [t('ag.ask.leave1', { machine: h.name || '' }), t('ag.ask.leave2')], confirm: t('ag.yes.leave') })
            .then(function (ok) { if (ok) return send(g, 'start-good', {}); });
        } }) : null,
        !back && ch.indexOf('start-good') >= 0 ? button(t(cut.phase === 'starting' ? 'ag.do.goOn' : 'ag.do.startGood'), { variant: 'secondary', icon: 'play', key: 'ag-start-good', onClick: function () {
          return U.dialog({ title: t(cut.phase === 'starting' ? 'ag.ask.goOn' : 'ag.ask.startGood', { name: g.name }), danger: true, icon: 'alert',
            lines: cut.phase === 'starting' ? [t('ag.ask.goOn1', { machine: h.name || '' })] : leftOut(cut.leave_out || {}),
            confirm: t(cut.phase === 'starting' ? 'ag.yes.goOn' : 'ag.yes.startGood') }).then(function (ok) { if (ok) return send(g, 'start-good', {}); });
        } }) : null,
        ch.indexOf('give-up') >= 0 ? button(t('ag.do.giveUp'), { variant: 'quiet-danger', key: 'ag-give-up', onClick: function () { return askGiveUp(g, cut); } }) : null];
      var box = U.callout('bad', t(cut.phase === 'going-back' ? 'ag.heldBack' : 'ag.heldTitle'), el('div', null,
        el('p', { class: 'server-text', 'data-hold-text': '1' }, holdText(h)),
        h.card && K.limited() ? el('p', null, t('story.planHeld.admin')) : null,
        el('p', { class: 'small' }, back || cut.phase === 'starting' ? null : [t('ag.heldNone'), ' '], cutLine(cut)),
        (cut.notes || []).length > 1 ? el('ul', { class: 'small ag-notes', 'data-group-notes': String(cut.notes.length) }, cut.notes.map(function (x) { return el('li', { class: 'server-text' }, C.managerText(x)); })) : null,
        el('p', { class: 'small muted' }, t(waits ? 'ag.heldGoes' : 'ag.heldAgo', { ago: C.ago(h.at, Date.now()) }))), { actions: btns.filter(Boolean), role: 'alert', cls: 'ag-hold' });
      box.setAttribute('data-group-hold', h.why);
      return box;
    }
    // leftOut: what becomes of those that are left out: their sources stay in use, but for a cutover of one that still runs.
    function leftOut(o) {
      var all = o.names || [], runs = o.runs || [], rest = all.filter(function (n) { return runs.indexOf(n) < 0; });
      return [['ag.ask.out', all], ['ag.ask.outRuns', runs], ['ag.ask.outRest', rest]].filter(function (x) { return x[1].length; }).map(function (x) { return tn(x[0], x[1].length, { n: x[1].length, names: names(x[1]) }); });
    }
    // line: a sentence about machines, where there are some.
    function line(k, l) { return (l || []).length ? [t(k, { names: names(l) })] : []; }
    // askGiveUp: what is taken back. Once new VMs were started (cut.give_up) that is more, and it is typed for.
    function askGiveUp(g, cut) {
      var u = cut.give_up || {};
      return U.dialog({ title: t('ag.ask.giveUp', { name: g.name }), danger: true, icon: 'alert', cls: u.confirm ? 'dialog-wide' : '', confirm: t('ag.yes.giveUp'), typed: u.confirm || null,
        lines: line('ag.ask.undoDc', u.domain_controllers).concat(u.confirm ? line('ag.ask.undo1', u.started) : [t('ag.ask.giveUp1')], line('ag.ask.undoFirst', u.stop_first), [t('ag.ask.giveUp2')],
          line('ag.ask.undoLicence', u.unlicensed), line('ag.ask.undoHand', u.by_hand), line('ag.ask.undoStays', u.stays), u.confirm ? [t('ag.ask.undo2')] : [], [t('ag.ask.giveUp3')]) })
        .then(function (ok) { if (ok) return send(g, 'give-up', u.confirm ? { confirm: u.confirm } : {}); });
    }
    // askGoBack: the same for the whole group after its cutover, as the question of a machine alone puts it.
    function askGoBack(g, u) {
      return U.dialog({ title: t('ag.ask.goBack', { name: g.name }), danger: true, icon: 'alert', cls: 'dialog-wide', confirm: t('back.act'), typed: u.confirm,
        lines: line('ag.ask.backDc', u.domain_controllers).concat(line('ag.ask.back1', u.started), line('ag.ask.undoFirst', u.stop_first), [t('ag.ask.back2')], line('ag.ask.undoLicence', u.unlicensed),
          line('ag.ask.undoHand', u.by_hand), line('ag.ask.undoStays', u.stays), [t('ag.ask.back3'), t('ag.ask.back4')]) })
        .then(function (ok) { if (ok) return send(g, 'go-back', { confirm: u.confirm }); });
    }
    // progressBox: a cutover that runs: one state, one progress line.
    function progressBox(d) {
      var g = d.group, cut = d.cutover, before = cut.phase === 'copies-before' || cut.phase === 'final-copies' || cut.phase === 'waiting';
      var back = cut.phase === 'going-back', off = cut.phase === 'giving-up', title = t('ag.state.' + (back || off ? cut.phase : 'cutting-over')), by = back ? cut.back_by : cut.by;
      var n = cut.machines || 0, pct = n ? Math.round(100 * ((cut.ready || 0) + 2 * (cut.started || 0) + (cut.up || 0)) / (4 * n)) : 0;
      if (cut.phase === 'starting') pct = n ? Math.round(50 + 50 * (cut.up || 0) / n) : 50;
      if (back || off) pct = n ? Math.round(100 * (d.members || []).filter(function (m) { return m.status === 'went-back' || off && m.status === 'given-up'; }).length / n) : 0;
      return el('section', { class: 'card ag-progress', 'data-group-cut': cut.phase, 'aria-label': title },
        el('div', { class: 'card-head' }, el('h2', { class: 'card-title' }, icon(back || off ? 'power' : 'next'), ' ', title)),
        el('p', { 'data-group-line': '1' }, cutLine(cut)),
        U.progress(pct, title, 'warn'), K.finishSays(d.finish, true),
        (cut.notes || []).length ? el('ul', { class: 'small ag-notes', 'data-group-notes': String(cut.notes.length) }, cut.notes.map(function (x) { return el('li', { class: 'server-text' }, C.managerText(x)); })) : null,
        el('p', { class: 'small muted' }, before ? t('ag.noneStartedYet') + ' ' : '', off ? el('span', { class: 'server-text' }, K.asSentence(C.managerText(cut.why))) : by ? t(by === 'its planned time' ? 'ag.askedPlan' : 'ag.askedBy', { by: C.managerText(by), ago: C.ago(back ? cut.back_asked : cut.asked, Date.now()) }) : ''),
        (cut.later || []).length && !off ? el('p', { class: 'small muted', 'data-group-later': cut.later.join(',') }, t('ag.later', { names: names(cut.later) })) : null,
        !off && !back && K.canAct() ? el('div', { class: 'row' }, button(t('ag.do.giveUp'), { variant: 'quiet-danger', size: 'sm', key: 'ag-give-up', onClick: function () { return askGiveUp(g, cut); } })) : null);
    }
    // lastBox: how the last cutover ended, as a quiet line. That of a part of the group: who is left.
    function lastBox(cut, g) {
      var ds = cut.decisions || [], left = cut.phase === 'done' && (cut.later || []).length;
      var gave = ds.length && /: give up$/.test(ds[ds.length - 1]); // that line says who, and when
      return el('div', { class: 'ag-last small', 'data-group-last': cut.phase },
        el('p', { class: cut.phase === 'done' ? 'quiet-line' : 'quiet-line ag-last-bad' }, icon(cut.phase === 'done' ? 'check' : 'info'), ' ',
          t(left ? (g.plan_by ? 'ag.last.part' : 'ag.last.partOnly') : cut.phase === 'given-up' && cut.went_back ? 'ag.last.taken-back' : 'ag.last.' + cut.phase, { when: cut.ended ? C.when(cut.ended, Date.now()) : '', names: names(cut.later) }), cut.why && !gave ? el('span', { class: 'muted server-text' }, ' (' + C.managerText(cut.why) + ')') : null),
        ds.length ? el('ul', { class: 'ag-decisions muted' }, ds.map(function (x) {
          var m = /^(\d{4}-\d\d-\d\d) (\d\d:\d\d:\d\dZ) (.*)$/.exec(x);
          return el('li', { class: 'server-text' }, m ? C.when(m[1] + 'T' + m[2], Date.now()) + ' · ' : null, C.managerText(m ? m[3] : x));
        })) : null);
    }
    function names(l) { l = l || []; return l.slice(0, 8).join(', ') + (l.length > 8 ? ' …' : ''); }
    // planText: when the group is cut over; one ordered for now that waits (plan_by) has no time of its own.
    function planText(g) { return t(g.plan_by ? 'ag.ordered' : 'ag.plannedFor', { when: C.when(g.cutover_plan, Date.now()) }); }
    function missedText(g) { return t('ag.planMissed', { why: C.toReader(g.plan_missed.why) }); }
    // partsText: machines of the group that stand in for each other are not off together (manager/pairs.go).
    function partsText(p, once) { return once ? t('ag.partsOnce') : t('ag.parts', { first: names(p.first), later: names(p.later) }); }
    // partsBox: the same before a cutover, with a box for all at once; also where the group waits for a machine that is
    // not in it. form.at_once: how the box is set.
    function partsBox(d, form) {
      var p = d.parts, text = el('span');
      if (!p && !d.group.plan_wait_for) return null;
      form.at_once = !!(p && p.at_once);
      var show = function () { if (p) text.textContent = partsText(p, form.at_once) + (form.at_once ? '' : ' ' + t('ag.partsEach')); };
      show();
      return el('div', { class: 'cut-pause', 'data-group-parts': p ? p.first.join(',') + '/' + p.later.join(',') : '' }, p ? el('p', { class: 'plan-note' }, icon('clock'), text) : null,
        U.checkbox(form, 'at_once', t('ag.atOnce'), null, { key: 'ag-at-once', onChange: show }));
    }
    // actions: cut the group over now, or at a planned time; what is
    // missing is listed before anybody asks.
    function actions(d) {
      var g = d.group, miss = d.not_ready || [], can = !miss.length, w = g.plan_wait_for;
      return el('div', { class: 'wv-actions card ag-actions', role: 'group', 'aria-label': t('ag.actions') },
        el('div', { class: 'row' },
          button(t('ag.do.cutover'), { variant: can ? 'primary' : 'secondary', icon: 'next', key: 'ag-cutover', disabled: !can, onClick: function () { return askCutover(d); } }),
          button(t(g.cutover_plan ? 'ag.do.replan' : 'ag.do.plan'), { variant: 'secondary', icon: 'clock', key: 'ag-plan', onClick: function () { return askPlan(d); } }),
          g.cutover_plan ? button(t('ag.do.unplan'), { variant: 'quiet', key: 'ag-unplan', onClick: function () { return send(g, 'plan', {}); } }) : null),
        g.cutover_plan ? el('p', { class: 'small', 'data-group-plan': '1' }, icon('clock'), ' ', planText(g),
          g.plan_wait ? el('span', { class: 'warn-text server-text' }, ' · ', t('ag.planWaits', { why: C.managerText(g.plan_wait) })) : null,
          w && w.job ? [' ', el('a', { href: '#/machine/' + enc(w.job) }, t('plan.pairGo', { name: w.name }))] : null) : null,
        g.cutover_plan ? K.finishSays(d.finish, true) : null,
        g.cutover_plan && d.parts ? el('p', { class: 'small muted', 'data-group-parts': '1' }, partsText(d.parts, d.parts.at_once)) : null,
        g.plan_missed ? el('div', { 'data-group-plan-missed': '1' }, el('p', { class: 'small warn-text server-text' }, icon('alert'), ' ', missedText(g)),
          button(t('plan.seen'), { variant: 'quiet', size: 'sm', key: 'ag-plan-seen', onClick: function () { return send(g, 'plan', {}); } })) : null,
        can ? null : el('div', { class: 'small', 'data-group-not-ready': String(miss.length) },
          el('p', null, tn('ag.notReady', miss.length, { n: miss.length })),
          U.refusals(miss)));
    }
    // hereNote: the line for somebody who works on one of its machines.
    function hereNote(d) { return K.hereNote(function (w) { return w.group === d.group.name; }); }
    function askCutover(d) {
      var g = d.group, c = d.counts || {}, sr = d.sources || {}, stay = (sr.keep || 0) - (sr.off || 0), n = (c.machines || 0) - (c.done || 0);
      // Machines whose writes stay paused until they are off the network
      // (pause_hold): one box each, ticked as it stands (a person's choice,
      // or preselected for a database or a group); a change is saved for
      // that machine, with who made it, before the cutover starts.
      var holds = (d.members || []).filter(function (m) { return m.pause_hold && m.pause_hold.fits && m.state !== 'done'; });
      var want = {}, form = {};
      holds.forEach(function (m) { want[m.id] = !!m.pause_hold.on; });
      var holdSet = holds.length ? el('fieldset', { class: 'fs fs-inner', 'data-group-pause-hold': String(holds.length) },
        el('legend', { class: 'field-label' }, t('setup.pauseHold')),
        el('p', { class: 'small muted' }, t('setup.pauseHoldHint')),
        holds.map(function (m) {
          var ph = m.pause_hold, why = ph.chosen ? t('ag.holdChosen', { by: ph.by || '—' }) : ph.preset ? t('setup.pauseHoldPreset') + ' ' + ph.preset : '';
          return el('div', { 'data-hold-member': m.id }, U.checkbox(want, m.id, m.name, why, { key: 'ag-hold-' + m.id }));
        })) : null;
      var says = C.sourcesSay(sr, stay);
      var body = el('div', null, hereNote(d), K.dueNow('/api/app-groups/' + enc(g.name)),
        says ? el('p', { class: 'small', 'data-group-sources': [sr.keep || 0, sr.disconnect || 0, sr.shutdown || 0].join('/') }, t('ag.planSources', { what: says })) : null,
        stay ? U.callout('warn', tn('ag.planBoth', stay, { n: stay }), null, { cls: 'cut-both callout-sm', role: 'status' }) : null, partsBox(d, form), holdSet);
      return U.dialog({ title: d.parts ? t('ag.ask.cutParts', { n: n, name: g.name }) : tn('ag.ask.cutover', n, { n: n, name: g.name }), danger: true, icon: 'next', cls: 'dialog-wide',
        lines: [goOff(d) ? t('ag.ask.cut1', { tiers: c.tiers || 1 }) : null, t('ag.ask.cut2'), t('ag.ask.cut3'), t('ag.ask.cut4')].filter(Boolean), body: body, typed: g.name, typedLabel: t('confirm.typeName', { name: g.name }), confirm: t('ag.yes.cutover') })
        .then(function (ok) {
          if (!ok) return;
          var saves = holds.filter(function (m) { return want[m.id] !== !!m.pause_hold.on; }).map(function (m) {
            return K.api('/api/jobs/' + enc(m.id) + '/settings?arg=' + enc(JSON.stringify({ pause_hold: want[m.id] })), { method: 'POST' });
          });
          return Promise.all(saves).then(function () { return send(g, 'cutover', form); }, function (e) { stale(); K.failToast(e, 'err.action'); K.render(); });
        });
    }
    function askPlan(d) {
      var g = d.group, form = { at: localInput(g.cutover_plan || new Date(Date.now() + 3600000).toISOString()) };
      var when = K.timeField(t('fl.planAt'), form, { key: 'ag-at', hint: t('fl.planHint'), path: '/api/app-groups/' + enc(g.name), group: true });
      return U.dialog({ title: t('ag.ask.plan', { name: g.name }), icon: 'clock', intro: t('ag.ask.planIntro'),
        body: el('div', null, hereNote(d), when.field, when.says, partsBox(d, form)), confirm: t('ag.yes.plan'),
        validate: function () {
          var at = Date.parse(form.at);
          if (!form.at || isNaN(at)) return t('fl.planNeeded');
          if (at < Date.now()) return t('ag.planPast');
          return '';
        } }).then(function (ok) { if (ok) return send(g, 'plan', Object.assign({}, form, { at: new Date(form.at).toISOString() })); });
    }
    function send(g, action, body) {
      return K.api('/api/app-groups/' + enc(g.name) + '/' + action, { method: 'POST', body: body || {} }).then(function (r) {
        A.groupResult = r && (r.refused || []).length && action !== 'plan' ? r : null;
        stale(); K.render();
        return r;
      }, function (e) { stale(); K.failToast(e, 'err.action'); K.render(); });
    }
    function resultBox(r) {
      var refused = r.refused || [];
      return el('div', { class: 'fl-result callout tone-warn', role: 'status', 'data-group-result': r.action },
        el('p', null, t('ag.res', { done: (r.done || []).length, refused: refused.length })),
        U.refusals(refused),
        button(t('common.close'), { variant: 'quiet', size: 'sm', key: 'ag-res-close', onClick: function () { A.groupResult = null; K.render(); } }));
    }
    // goOff: a cutover takes a source of this group off the network, or shuts one down.
    function goOff(d) { var n = d.sources || {}; return !!(n.disconnect || n.shutdown); }
    // tiers: the machines in start order; tier 1 starts first.
    function tiers(d, edit) {
      var g = d.group, ms = d.members || [], cut = d.cutover, by = {}, order = [];
      ms.forEach(function (m) { if (!by[m.tier]) { by[m.tier] = []; order.push(m.tier); } by[m.tier].push(m); });
      order.sort(function (a, b) { return a - b; });
      var maxTier = order.length ? order[order.length - 1] : 1;
      var opts = [];
      for (var i = 1; i <= Math.min(MAX_TIER, maxTier + 1); i++) opts.push([String(i), t('ag.tierN', { n: i })]);
      var sec = el('section', { class: 'ag-tiers', 'aria-label': t('ag.tiersTitle') },
        el('div', { class: 'section-head' }, el('h2', { class: 'section-title' }, t('ag.tiersTitle')),
          edit ? button(t('ag.add'), { variant: 'secondary', size: 'sm', icon: 'plus', key: 'ag-add', onClick: function () { return addDialog(d); } }) : null),
        el('p', { class: 'small muted' }, t('ag.tiersHint'), goOff(d) ? ' ' + t('ag.tiersOff') : null));
      if (edit && K.feat('app-groups.together') && d.counts.done < ms.length) {
        var l = near(A.group, '/api/app-groups/' + enc(g.name) + '/together', d, ms.map(function (m) { return m.id; }));
        var line = nearLine(l, 'near.group', function () { return addDialog(d, nearPicked(l)); });
        if (line) sec.appendChild(line);
      }
      order.forEach(function (tr, idx) {
        var rows = by[tr];
        sec.appendChild(el('div', { class: 'ag-tier', 'data-tier': String(tr) },
          el('h3', { class: 'ag-tier-title' }, t('ag.tierN', { n: tr }), el('span', { class: 'small muted' }, ' · ', idx === 0 ? t('ag.tierFirst') : t('ag.tierAfter', { n: order[idx - 1] }), ' · ', tn('common.machines', rows.length, { n: rows.length }))),
          el('div', { class: 'table-wrap' }, el('table', { class: 'table table-compact' },
            el('thead', null, el('tr', null, el('th', null, t('ag.col.machine')), el('th', null, t('ag.col.state')), el('th', null, t('ag.col.source')), cut ? el('th', null, t('ag.col.part')) : null, edit ? el('th', null, el('span', { class: 'sr-only' }, t('ag.col.change'))) : null)),
            el('tbody', null, rows.map(function (m) { return memberRow(g, m, cut, edit, opts); }))))));
      });
      return sec;
    }
    function memberRow(g, m, cut, edit, opts) {
      var h = { tier: String(m.tier) }, movable = edit && m.state !== 'done' && m.state !== 'cutover';
      var part = m.status ? el('span', { 'data-part': m.status }, U.badge(PART_TONE[m.status] || 'neutral', t('ag.part.' + m.status)),
        m.note ? el('span', { class: 'small muted server-text' }, ' ', C.managerText(m.note)) : null,
        m.status === 'up' && m.up_how ? el('span', { class: 'small muted server-text' }, ' ', C.managerText(m.up_how)) : null,
        m.skipped ? el('span', { class: 'small warn-text' }, ' ', t('ag.skipped')) : null) : el('span', { class: 'muted' }, '—');
      return el('tr', { class: m.status === 'failed' ? 'is-bad' : '', 'data-member': m.id },
        el('td', null, el('a', { href: '#/machine/' + enc(m.id) }, m.name), m.wave ? el('span', { class: 'small muted' }, ' · ', m.wave) : null),
        el('td', null, t(m.went_back ? 'status.wentBack' : 'ag.js.' + m.state)),
        el('td', null, t('after.' + (m.source_after || 'keep')), m.source_first ? el('span', { class: 'small muted' }, ' · ', t('ag.srcFirst')) : null),
        cut ? el('td', null, part) : null,
        edit ? el('td', { class: 'ag-row-edit' }, movable ? el('div', { class: 'row' },
          (function () { var s = U.select(h, 'tier', opts, { key: 'ag-tier-' + m.id, onChange: function () { return change(g, 'set-tier', [m.id], +h.tier); } }); s.setAttribute('aria-label', t('ag.tierOf', { name: m.name })); return s; })(),
          button(null, { variant: 'quiet', size: 'icon', icon: 'trash', ariaLabel: t('ag.takeOut', { name: m.name }), key: 'ag-out-' + m.id, onClick: function () { return change(g, 'remove', [m.id], 0); } })) : null) : null);
    }
    function change(g, action, ids, tier) {
      return K.api('/api/app-groups/' + enc(g.name) + '/' + action, { method: 'POST', body: { ids: ids, tier: tier } }).then(function (r) {
        A.groupResult = (r.refused || []).length ? r : null;
        stale(); K.render();
        return r;
      }, function (e) { K.failToast(e, 'err.action'); });
    }
    // ------------------------------- machines that may have been forgotten
    // near: the machines that are connected to those on a page and are in no
    // group (no wave) yet (together.go). Asked again when the page's machines
    // are others; d: what the page shows, ids: its machines.
    function near(X, path, d, ids) {
      var N = X.near;
      if (N && N.of === d) return N.list;
      var key = path + ' ' + ids.slice().sort().join(' ');
      if (!N || N.key !== key) {
        N = X.near = { key: key, list: [] };
        N.loading = K.api(path).then(function (r) { N.list = r.machines || []; N.loading = null; if (N.list.length) K.requestRender(); }, function () { N.loading = null; });
      }
      N.of = d;
      return N.list;
    }
    function nearLine(list, words, add) {
      var l = list.filter(function (b) { return b.suggested; });
      if (!l.length) return null;
      var names = l.slice(0, 5).map(function (b) { return b.name; }).join(', ') + (l.length > 5 ? ' +' + (l.length - 5) : '');
      return el('p', { class: 'quiet-line small', 'data-near': String(l.length) }, icon('info'),
        el('span', null, t(words, { names: names }), ' ', button(t('near.add'), { variant: 'secondary', size: 'sm', key: 'near-add', onClick: add })));
    }
    // nearBoxes: a box for each, with the connection that says so.
    function nearBoxes(list, pick) {
      return list.map(function (b) {
        if (pick[b.id] == null) pick[b.id] = false;
        var why = [b.net ? t('near.net', { net: b.net }) : t(b.called ? 'near.called' : 'near.calls', { peer: b.peer, port: b.port || '32768+' })];
        if (!b.suggested && b.others) why.push(tn('near.others', b.others, { n: b.others }));
        else if (b.with > 1) why.push(t('near.with', { n: b.with }));
        return U.checkbox(pick, b.id, b.name, why.join(' · '), { key: 'ag-pick-' + b.id });
      });
    }
    function nearPicked(list) {
      var pick = {};
      list.forEach(function (b) { if (b.suggested) pick[b.id] = true; });
      return pick;
    }
    function picked(pick) { return Object.keys(pick).filter(function (k) { return pick[k]; }); }
    // nearDialog: for a wave: which of them come into it; null: none.
    function nearDialog(name, list) {
      var pick = nearPicked(list);
      return U.dialog({ title: t('ag.addTitle', { name: name }), body: el('div', { class: 'ag-add-list', role: 'group', 'aria-label': t('ag.addFound') }, nearBoxes(list, pick)), confirm: t('ag.add'), icon: 'plus',
        validate: function () { return picked(pick).length ? '' : t('ag.addNeed'); } }).then(function (ok) { return ok ? picked(pick) : null; });
    }
    // addDialog: find machines by name and put them into a tier. Before a name is
    // typed: those that are connected to the group's.
    function addDialog(d, pick) {
      var g = d.group, f = { q: '', tier: String(Math.min(MAX_TIER, (d.counts && d.counts.tiers) || 1)), pick: pick || {} }, seq = 0, timer = null;
      var have = {}, N = (d.members || []).length && A.group && A.group.near || { list: [] };
      (d.members || []).forEach(function (m) { have[m.id] = true; });
      var res = el('div', { class: 'ag-add-list', 'data-add-list': '1', role: 'group', 'aria-label': t('ag.addFound') });
      var first = function () {
        clear(res);
        res.appendChild(el('p', { class: 'small muted' }, t(N.list.length ? 'near.list' : 'ag.addType')));
        nearBoxes(N.list, f.pick).forEach(function (n) { res.appendChild(n); });
      };
      first();
      if (N.loading) N.loading.then(function () { if (!String(f.q || '').trim()) first(); });
      var find = function () {
        var q = String(f.q || '').trim(), mine = ++seq;
        if (!q) { first(); return; }
        K.api('/api/machines?q=' + enc(q) + '&page_size=30&facets=0').then(function (r) {
          if (mine !== seq) return;
          var rows = (r.machines || []).filter(function (x) { return x.kind === 'job' && !have[x.id] && x.state !== 'done'; });
          clear(res);
          if (!rows.length) { res.appendChild(el('p', { class: 'small muted' }, t('ag.addNone'))); return; }
          rows.forEach(function (x) {
            if (f.pick[x.id] == null) f.pick[x.id] = false;
            res.appendChild(U.checkbox(f.pick, x.id, x.name, null, { key: 'ag-pick-' + x.id }));
          });
        }, function (e) { if (mine !== seq) return; clear(res); res.appendChild(el('p', { class: 'field-error server-text' }, e.message)); });
      };
      var opts = [];
      for (var i = 1; i <= Math.min(MAX_TIER, ((d.counts && d.counts.tiers) || 0) + 1); i++) opts.push([String(i), t('ag.tierN', { n: i })]);
      var q = U.input(f, 'q', { type: 'search', key: 'ag-add-q', placeholder: t('ag.addPh'), onInput: function () { if (timer) root.clearTimeout(timer); timer = root.setTimeout(find, 250); } });
      var body = el('div', { class: 'ag-add' }, U.field(t('ag.addFind'), q), res, U.field(t('ag.addTier'), U.select(f, 'tier', opts, { key: 'ag-add-tier' }), { hint: t('ag.addTierHint') }));
      return U.dialog({ title: t('ag.addTitle', { name: g.name }), body: body, confirm: t('ag.add'), icon: 'plus',
        validate: function () { return picked(f.pick).length ? '' : t('ag.addNeed'); } }).then(function (ok) {
        if (!ok) return;
        return change(g, 'add', picked(f.pick), +f.tier || 1);
      });
    }

    // ------------------------------------------------------- the form
    function editScreen(name) {
      var isNew = !name, X = isNew ? null : loadOne(name), d = X && X.data, g = d && d.group;
      var page = el('div', { class: 'page page-form page-group-edit' }, K.back(isNew ? '#/groups' : '#/groups/' + enc(name), isNew ? t('ag.title') : name));
      if (!K.canAct()) { page.appendChild(K.notForYou()); return page; }
      if (!isNew && !g) { page.appendChild(X.err ? U.problem(t('ag.loadErr'), X.err.message) : el('div', { class: 'card' }, U.skeleton(3, t('ag.loadingOne', { name: name })))); return page; }
      var key = isNew ? 'new' : name, f = A.forms.group;
      if (!f || f.key !== key) f = A.forms.group = { key: key, name: g ? g.name : '', note: g ? g.note || '' : '', wait: g && g.tier_wait_seconds ? String(g.tier_wait_seconds) : '', hold: g && g.hold_after_minutes ? String(g.hold_after_minutes) : '', err: null, errs: {} };
      var form = el('form', { class: 'form card', 'data-form': 'group', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } });
      form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('ag.f.what')),
        U.field(t('ag.f.name'), U.input(f, 'name', { key: 'ag-f-name', placeholder: 'erp-shop' }), { hint: t('ag.f.nameHint'), error: f.errs.name, required: true }),
        U.field(t('ag.f.note'), U.input(f, 'note', { key: 'ag-f-note', placeholder: t('ag.f.notePh') }), { optional: true })));
      // The two times are first values that fit most services: folded,
      // open when one is set.
      A.folds = A.folds || {};
      if (!f.foldSeen) { f.foldSeen = true; A.folds['ag-more'] = !!(f.wait || f.hold); } else if (f.errs.wait || f.errs.hold) A.folds['ag-more'] = true;
      form.appendChild(K.fold('ag-more', t('ag.f.more'), [
        U.field(t('ag.f.wait'), U.input(f, 'wait', { inputmode: 'numeric', key: 'ag-f-wait', placeholder: '120' }), { optional: true, hint: t('ag.f.waitHint'), error: f.errs.wait }),
        U.field(t('ag.f.hold'), U.input(f, 'hold', { inputmode: 'numeric', key: 'ag-f-hold', placeholder: '30' }), { optional: true, hint: t('ag.f.holdHint'), error: f.errs.hold })], 'fold-quiet'));
      if (f.err) form.appendChild(el('p', { class: 'field-error server-text', role: 'alert', 'data-group-refusal': '1' }, icon('alert'), f.err));
      var save = function () {
        f.errs = {}; f.err = null;
        var nm = String(f.name || '').trim();
        if (!NAME_RE.test(nm)) f.errs.name = t('ag.f.needName');
        if (f.wait && (!/^\d+$/.test(String(f.wait).trim()) || +f.wait > 3600)) f.errs.wait = t('ag.f.waitBad');
        if (f.hold && (!/^\d+$/.test(String(f.hold).trim()) || +f.hold > 1440)) f.errs.hold = t('ag.f.holdBad');
        if (Object.keys(f.errs).length) { K.render(); return Promise.resolve(); }
        var body = { name: nm, note: String(f.note || '').trim(), tier_wait_seconds: +f.wait || 0, hold_after_minutes: +f.hold || 0 };
        var first = !isNew && nm !== name ? K.api('/api/app-groups/' + enc(name) + '/rename', { method: 'POST', body: { to: nm } }) : Promise.resolve();
        return first.then(function () {
          return K.api(isNew ? '/api/app-groups' : '/api/app-groups/' + enc(nm), { method: isNew ? 'POST' : 'PUT', body: body });
        }).then(function () {
          A.forms.group = null; A.group = null; stale();
          U.toast(t(isNew ? 'ag.made' : 'ag.saved', { name: nm }), 'ok');
          K.go('#/groups/' + enc(nm));
        }, function (e) { f.err = e.message; K.render(); });
      };
      form.appendChild(el('div', { class: 'form-actions' },
        button(t(isNew ? 'ag.make' : 'ag.save'), { variant: 'primary', size: 'lg', key: 'ag-f-save', onClick: save }),
        U.linkButton(t('common.cancel'), isNew ? '#/groups' : '#/groups/' + enc(name), { variant: 'secondary', size: 'lg' }),
        !isNew ? button(t('ag.remove'), { variant: 'quiet-danger', key: 'ag-f-remove', onClick: function () {
          return U.dialog({ title: t('ag.removeTitle', { name: name }), intro: t('ag.removeIntro'), danger: true, icon: 'trash', confirm: t('ag.remove') }).then(function (ok) {
            if (!ok) return;
            return K.api('/api/app-groups/' + enc(name), { method: 'DELETE' }).then(function () { A.forms.group = null; A.group = null; stale(); U.toast(t('ag.removed', { name: name }), 'ok'); K.go('#/groups'); },
              function (e) { f.err = e.message; K.render(); });
          });
        } }) : null));
      page.appendChild(el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, isNew ? t('ag.newTitle') : t('ag.editTitle', { name: name })), el('p', { class: 'page-sub' }, t('ag.formIntro'))));
      page.appendChild(form);
      return page;
    }

    // ---------------------------------- Today: only the groups that are held
    function todayHeld(s) {
      var hs = (s && s.app_groups_held) || [];
      if (!hs.length) return null;
      return el('section', { class: 'card ag-today', 'data-today-groups-held': String(hs.length), 'aria-labelledby': 'ag-today-t' },
        el('div', { class: 'card-head' }, el('h2', { class: 'card-title', id: 'ag-today-t' }, icon('alert'), ' ', tn('ag.todayHeld', hs.length, { n: hs.length })), el('a', { class: 'small', href: '#/groups' }, t('ag.all'))),
        el('ul', { class: 'wv-next' }, hs.map(function (h) {
          return el('li', null, el('a', { href: '#/groups/' + enc(h.name), 'data-held-group': h.name },
            el('span', { class: 'wv-name' }, h.name), el('span', { class: 'small server-text' }, (h.machine ? h.machine + ': ' : '') + C.managerText(h.text)), el('span', { class: 'grow' }),
            el('span', { class: 'small muted' }, C.ago(h.since, Date.now()))));
        })));
    }

    // ------------------------------ on a machine's page and in its dialog
    // jobRow: the line of the machine's settings; null when it is in no group.
    function jobRow(j) {
      if (!j || !j.app_group) return null;
      return [t('ag.field'), el('a', { href: '#/groups/' + enc(j.app_group), 'data-group-now': j.app_group }, j.app_group, ' · ', t('ag.tierN', { n: j.app_tier || 1 }))];
    }
    // cutNote: said first in a machine's own cutover dialog: its group's
    // cutover is offered before the cutover of the machine alone.
    function cutNote(j, close) {
      if (!j || !j.app_group) return null;
      var box = U.callout('warn', t('ag.cutNoteTitle', { group: j.app_group, tier: j.app_tier || 1 }), el('p', null, t('ag.cutNote')), { cls: 'callout-sm ag-cut-note',
        actions: [button(t('ag.cutNoteGo'), { variant: 'primary', size: 'sm', key: 'ag-cut-go', onClick: function () { if (close) close(); K.go('#/groups/' + enc(j.app_group)); } })] });
      box.setAttribute('data-cut-group', j.app_group);
      return box;
    }

    return { load: load, list: list, stale: stale, changed: changed, opened: opened, tabs: tabs, listScreen: listScreen, groupScreen: groupScreen, editScreen: editScreen, todayHeld: todayHeld, jobRow: jobRow, cutNote: cutNote, near: near, nearLine: nearLine, nearDialog: nearDialog };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
