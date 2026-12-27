/* hcimig console: application. Screens, routing, live updates, actions. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core;
  var el = U.el, tf = U.tf, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  var doc = root.document, loc = root.location;

  var A = HC.app = {
    S: null, M: null, rates: new C.Rates(), demo: null, signedIn: null,
    lastOK: 0, failSince: 0, lastEvent: 0, streamOK: false, es: null, pollTimer: null, watchTimer: null,
    pending: false, pressing: false, route: null, prevPath: '', after: null, enroll: null, enrollErr: null,
    forms: {}, secret: {}, loading: null, reload: false, trails: {},
    changes: 0 // how often the manager said that something changed (changed, entered)
  };

  // ------------------------------------------------------------ storage
  function store(k, v) {
    try { if (v === undefined) return root.localStorage.getItem('hcimig.' + k); if (v === null) root.localStorage.removeItem('hcimig.' + k); else root.localStorage.setItem('hcimig.' + k, v); } catch (e) { /* private mode */ }
    return null;
  }

  // ---------------------------------------------------------------- API
  function api(path, o) {
    o = o || {};
    if (A.demo) return A.demo.api(path, o).then(null, function (e) {
      // The demo can be signed out too (Sign out, ?demo=1&signin=1).
      if (e && e.status === 401 && !/^\/api\/(login|setup|auth)$/.test(path)) { signedOut(); e.handled = true; }
      if (e && e.code === 'second_factor_setup') { factorFirst(); e.handled = true; }
      throw e;
    });
    var init = { method: o.method || 'GET', headers: { 'X-Hcimig': '1' }, credentials: 'same-origin', cache: 'no-store' };
    // A named account signs in with a token (docs Accounts); the admin's
    // browser session is its cookie.
    var tok = sessionToken();
    if (tok) init.headers.Authorization = 'Bearer ' + tok;
    // Job names, times that are given without a zone, and those in messages are in the zone of whoever asks (docs: time zone).
    if (((o.method === 'POST' || o.method === 'PUT') && /^\/api\/(jobs|plans|waves|machines\/act|notifications)\b/.test(path) || /^\/api\/times\b/.test(path)) && HS.browserZone()) init.headers['X-Hcimig-TZ'] = HS.browserZone();
    if (o.body !== undefined) { init.headers['Content-Type'] = 'application/json'; init.body = JSON.stringify(o.body); }
    // A file as it is (a list of machines, plan.js).
    if (o.raw !== undefined) { init.headers['Content-Type'] = 'application/octet-stream'; init.body = o.raw; }
    return root.fetch(path, init).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (r.status === 401 && !/^\/api\/(login|setup|auth)$/.test(path)) {
          signedOut();
          var e = new Error(t('auth.expired')); e.status = 401; e.handled = true; throw e;
        }
        if (!r.ok) { var e2 = new Error(C.plainText(j.error || r.statusText || String(r.status))); e2.status = r.status; e2.code = j.code || ''; e2.url = j.url || ''; e2.vm = j.vm || ''; e2.command = j.command || ''; e2.clock = j.clock || ''; e2.job = j.job || ''; e2.jobs = j.jobs || null; e2.body = j; throw e2; }
        return j;
      });
    }, function () { var e = new Error(t('conn.unreachable')); e.network = true; throw e; });
  }
  function enc(s) { return encodeURIComponent(s); }
  // The session token of a named account: this tab only, gone when it closes.
  function sessionToken(v) {
    try {
      if (v === undefined) return root.sessionStorage.getItem('hcimig.session') || '';
      if (v) root.sessionStorage.setItem('hcimig.session', v); else root.sessionStorage.removeItem('hcimig.session');
    } catch (e) { /* private mode */ }
    return '';
  }
  // download: a file from the manager. A named account's token cannot ride
  // on a plain link, so the file is fetched and handed to the browser.
  function download(href, name) {
    if (A.demo) { U.toast(t('demo.noDownload'), 'info'); return; }
    var tok = sessionToken();
    if (!tok) { var a0 = el('a', { href: href, download: name || '' }); doc.body.appendChild(a0); a0.click(); doc.body.removeChild(a0); return; }
    root.fetch(href, { headers: { Authorization: 'Bearer ' + tok, 'X-Hcimig': '1' }, cache: 'no-store' }).then(function (r) {
      if (!r.ok) throw new Error(r.statusText || String(r.status));
      return r.blob();
    }).then(function (b) {
      var u = root.URL.createObjectURL(b), a = el('a', { href: u, download: name || '' });
      doc.body.appendChild(a); a.click(); doc.body.removeChild(a);
      root.setTimeout(function () { root.URL.revokeObjectURL(u); }, 5000);
    }, function (e) { failToast(e, 'err.action'); });
  }
  function failToast(e, titleKey) {
    if (e && e.handled) return;
    U.toast(t(titleKey || 'err.generic'), 'bad', C.managerText(e && e.message ? e.message : e), titleKey === 'err.signin' ? diagLink({ where: 'toast', size: 'sm' }) : null);
  }
  // A failed sign-in stays on its form (with the diagnostics link) until the
  // next try succeeds.
  // The reason is shown on the form itself (signinProblem): no toast as
  // well, which said the same thing again for every try.
  function signinFail(key, e) {
    (A.signinFail || (A.signinFail = {}))[key] = e && e.message ? e.message : String(e);
    (A.signinCode || (A.signinCode = {}))[key] = e && e.code === 'is_scp' ? { code: 'is_scp', url: e.url || '' } : null;
    render();
  }
  function signinOK(key) { if (A.signinFail) delete A.signinFail[key]; if (A.signinCode) delete A.signinCode[key]; }
  function signinProblem(key) {
    var msg = A.signinFail && A.signinFail[key];
    var code = A.signinCode && A.signinCode[key];
    // An SCP's address in the HCI form: not a failure to debug, the other form.
    if (msg && code && code.code === 'is_scp') {
      var cert = /\(its certificate says (.+?)\)\./.exec(msg); // the rest of the manager's sentence is this box
      return el('div', { 'data-signin-fail': key, 'data-is-scp': '1' }, U.callout('info', t('signin.isScp.title'), [el('p', null, t('signin.isScp.text')),
        cert ? el('p', { class: 'muted small' }, t('signin.isScp.cert', { cert: cert[1] })) : null,
        el('div', { class: 'row' }, U.linkButton(t('signin.isScp.go'), '#/destinations/scp?url=' + enc(code.url), { variant: 'primary', size: 'sm', icon: 'next', key: 'signin-as-scp' }))]));
    }
    return msg ? el('div', { 'data-signin-fail': key }, U.problem(t('err.signin'), msg, null, [diagLink({ where: 'signin' })])) : null;
  }
  // The manager's own diagnostics file (GET /api/bundle): in the header on
  // every screen, in Settings, and next to every error that can happen
  // before a machine exists.
  function diagLink(o) {
    o = o || {};
    var a = el('a', { class: 'btn btn-' + (o.variant || 'secondary') + ' btn-sm', href: '/api/bundle', download: '', 'data-diag': o.where || '1', title: t('diag.hint') },
      icon('download'), el('span', { class: 'btn-label' }, t('diag.download')));
    if (A.demo) a.addEventListener('click', function (e) { e.preventDefault(); U.toast(t('demo.noDownload'), 'info'); });
    return a;
  }
  // planTime: the planned cutover's date and time as this browser shows it.
  function planTime(ms) {
    return new Date(ms).toLocaleString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });
  }
  // planWhen: a planned time, said once: today's by that word, any other with its date.
  function planWhen(ms, now) { return new Date(ms).toDateString() === new Date(now).toDateString() ? C.when(ms, now) : planTime(ms); }
  // planLate: the copy that runs is over too late for the planned cutover.
  function planLate(j) { var n = j.plan_needs; return !!n && !!n.ends && C.ms(n.ends) > C.ms(n.until); }
  // planNote: a cutover that has a time, the machine's own or that of its application group.
  function planNote(j, now) {
    var need = j.plan_needs; // what it waits for if things stay as they are
    if (need) return t((C.planned(j) ? 'plan.needs.' : 'plan.needsGroup.') + ({ copy: planLate(j) ? 'late' : 'copy', 'new-vm': 'vm', 'good-copy': 'good' }[need.side] || 'src'),
      { at: planWhen(C.planned(j) || C.groupPlanned(j), now), until: planWhen(C.ms(need.until), now), ends: need.ends ? planWhen(C.ms(need.ends), now) : '', group: j.app_group || '' });
    return C.planned(j) ? t('plan.note', { at: planWhen(C.planned(j), now) }) : t('plan.noteGroup', { at: planWhen(C.groupPlanned(j), now), group: j.app_group || '' });
  }
  // buildOf: the build of the manager this page talks to ('' until known).
  function buildOf() { return (A.S && A.S.options && A.S.options.version) || ''; }
  function diagNote(where) {
    return el('div', { class: 'diag-note', 'data-diag-note': where || '1' }, el('div', { class: 'row' }, diagLink({ where: where })), el('p', { class: 'muted small' }, t('diag.hint')));
  }

  // --------------------------------------------------------- state load
  function load() {
    if (A.factorFirst) return Promise.resolve(); // the recovery codes are on show: only the person goes on from there
    if (A.loading) { A.reload = true; return A.loading; }
    // Which state to ask for depends on the manager's features: ask them first.
    if (!A.caps && !A.capsTried) { A.capsTried = true; return loadCaps().then(function () { return load(); }); }
    A.stateOf = A.changes;
    // A named account starts from the same shell, held to its scope.
    if (AC.limited()) return feat('state.scoped') ? loadShell() : loadLean();
    if (leanAll()) return loadShell();
    // Not ?slim=1 yet: a slim job has its last pass only, and that is the
    // pass under way, so whether an earlier copy finished (copying or first
    // copy, the step a failure stopped at) cannot be told. setState takes a
    // slim state already, once the manager says so per job (asked of it).
    A.loading = api('/api/state').then(function (s) {
      A.signedIn = true; A.lastOK = A.stateAt = Date.now(); A.failSince = 0;
      setState(s);
    }, function (e) {
      if (e.status === 401) return;
      if (!A.failSince) A.failSince = Date.now();
      if (A.signedIn === null) A.bootError = e;
      requestRender();
    }).then(function () {
      A.loading = null;
      if (A.reload) { A.reload = false; return load(); }
    });
    return A.loading;
  }
  // leanAll: no page reads the whole state (docs "What the console should
  // change"): the shell is /api/state?jobs=0, lists come from /api/machines
  // and the summary, each machine from GET /api/jobs/{id}. The jobs a page
  // has read are kept in A.jobs (the open machine, Today's few).
  function leanAll() { return !A.demoFull && !AC.limited() && feat('state.lean'); }
  var JOBS_KEPT = 300;
  function keptJobs() {
    var all = Object.keys(A.jobs || {}).map(function (k) { return A.jobs[k]; });
    if (all.length > JOBS_KEPT) {
      all.sort(function (a, b) { return b.at - a.at; });
      all.slice(JOBS_KEPT).forEach(function (x) { delete A.jobs[x.job.id]; });
      all = all.slice(0, JOBS_KEPT);
    }
    return all;
  }
  // shellWith: the shell and the jobs kept, with their nodes (the shell
  // has none of the nodes that belong to a job).
  function shellWith(s) {
    var kept = keptJobs(), have = {};
    (s.nodes || []).forEach(function (n) { have[n.id] = 1; });
    var extra = [];
    kept.forEach(function (x) { (x.nodes || []).forEach(function (n) { if (!have[n.id]) { have[n.id] = 1; extra.push(n); } }); });
    // A node read whole (fullNode) stands in for its short row.
    Object.keys(A.free || {}).forEach(function (k) { (A.free[k].nodes || []).forEach(function (n) { if (!have[n.id]) { have[n.id] = 1; extra.push((A.full && A.full[n.id] && A.full[n.id].node) || n); } }); });
    return Object.assign({}, s, { jobs: kept.map(function (x) { return x.job; }), nodes: (s.nodes || []).concat(extra) });
  }
  // dropJob: a job the manager no longer has (removed here, in a batch, or
  // elsewhere: its page answered 404) leaves the jobs kept, so no page
  // shows it, or offers its actions, again (field report 2026-12-04: a
  // removed machine stayed on its page and "Remove" answered "no such job").
  function dropJob(id) {
    if (!id) return;
    var had = A.jobs && A.jobs[id];
    if (had) delete A.jobs[id];
    if (A.slimJobs) delete A.slimJobs[id];
    if (A.S && (A.S.jobs || []).some(function (x) { return x.id === id; })) {
      A.S = Object.assign({}, A.S, { jobs: A.S.jobs.filter(function (x) { return x.id !== id; }) });
      A.M = modelOf(A.S); A.ctx = null; A.dataSig = stateSig(A.S);
    } else if (had && A.lean) setState(shellWith(A.lean));
    requestRender(true);
  }
  function keepJob(j) {
    A.jobs = A.jobs || {};
    // The job's own nodes when the manager sends them with it (asked of it).
    var nodes = j.nodes || (A.jobs[j.id] && A.jobs[j.id].nodes) || null;
    A.jobs[j.id] = { job: j, nodes: nodes, at: Date.now() };
  }
  // freeNodes: the nodes without a job of one kind (receivers booted from
  // the image and not bound yet; sources not set up), which the shell
  // leaves out: read on the pages that show them, at most every 15 s.
  function freeNodes(kind, limit) {
    if (!A.lean) return;
    var F = A.free || (A.free = {}), x = F[kind] || (F[kind] = { nodes: null, at: 0 });
    if (x.loading || Date.now() - x.at < 15000) return;
    x.loading = true;
    // A page of them and how many there are (round 9: limit, total).
    api('/api/nodes?free=1&kind=' + enc(kind) + (limit ? '&limit=' + limit : '')).then(function (r) { x.nodes = (r && r.nodes) || []; x.total = r && r.total != null ? r.total : x.nodes.length; x.fetched = r && r.fetched; }, function () {}).then(function () {
      x.loading = false; x.at = Date.now(); if (A.lean) setState(shellWith(A.lean)); drawWatch();
    });
  }
  // fullNode: one node whole (GET /api/nodes/<id>: its machine, the system,
  // size, disks and cards), for the setup page when the console is lean and
  // its list of machines is the short one; again at most every 15 s.
  function fullNode(id) {
    var F = A.full || (A.full = {}), x = F[id] || (F[id] = { node: null, at: 0 });
    if (x.loading || Date.now() - x.at < 15000) return x;
    x.loading = true;
    api('/api/nodes/' + enc(id)).then(function (n) { if (n && n.id) x.node = n; }, function (e) { x.err = e; }).then(function () {
      x.loading = false; x.at = Date.now(); if (A.lean) setState(shellWith(A.lean)); else requestRender();
    });
    return x;
  }
  // addWatchAgain: while a command is on show on the Add page of a lean
  // console, the machines not set up yet are read again every few seconds
  // (freeNodes itself reads at most every 15 s). Nothing else would draw
  // the page again: the lean shell does not change when a machine enrolls.
  var ADD_WATCHED = ['linux', 'windows', 'iso', 'hyperv'];
  function addWatchAgain() {
    if (!A.lean || A.addWatchTimer) return;
    A.addWatchTimer = root.setTimeout(function () {
      A.addWatchTimer = null;
      var r = A.route;
      if (!A.lean || !r || r.name !== 'add' || ADD_WATCHED.indexOf(r.kind) < 0) return;
      freeNodes('agent'); drawWatch(); addWatchAgain();
    }, 5000);
  }
  // attachWatch: on a lean console the Add page does not have the machines
  // not set up yet; a VM just chosen with Migrate is looked for by name
  // (GET /api/nodes?free=1&q=) every 3 s until it reports in, so the page
  // can lead on to its set-up form. At most 10 names, for 2 minutes.
  function attachWatch() {
    if (!A.lean || A.attachWatching) return;
    var names = [], add = function (n) { if (n && names.indexOf(n) < 0) names.push(n); };
    if (A.goAfterAttach) add(A.goAfterAttach.name);
    (A.attached || []).forEach(function (x) { if (Date.now() - x.at < 120000) add(x.name); });
    var V = A.forms.vms;
    if (V && V.waiting) Object.keys(V.waiting).forEach(function (r) { if (Date.now() - V.waiting[r].at < 120000) add(V.waiting[r].name); });
    if (!names.length) return;
    A.attachWatching = true;
    var F = A.free || (A.free = {}), x = F.attach || (F.attach = { nodes: [], at: 0 }), byId = {};
    x.nodes.forEach(function (n) { byId[n.id] = n; });
    Promise.all(names.slice(0, 10).map(function (nm) {
      return api('/api/nodes?free=1&kind=agent&limit=10&q=' + enc(nm)).then(function (r) {
        ((r && r.nodes) || []).forEach(function (n) { if (n.name === nm) byId[n.id] = n; });
      }, function () {});
    })).then(function () {
      x.nodes = Object.keys(byId).map(function (k) { return byId[k]; }); x.at = Date.now();
      if (A.lean) setState(shellWith(A.lean));
      root.setTimeout(function () { A.attachWatching = false; if (A.route && A.route.name === 'add') attachWatch(); }, 3000);
    });
  }
  function loadShell() {
    A.loading = api('/api/state?jobs=0').then(function (s) {
      A.signedIn = true; A.lastOK = A.stateAt = Date.now(); A.failSince = 0;
      A.lean = s; s.lean = true;
      setState(shellWith(s));
    }, function (e) {
      if (e.status === 401) return;
      if (!A.failSince) A.failSince = Date.now();
      if (A.signedIn === null) A.bootError = e;
      requestRender();
    }).then(function () { A.loading = null; if (A.reload) { A.reload = false; return load(); } });
    return A.loading;
  }
  // fetchJobs: a few named jobs, each from its own call, then one redraw.
  function fetchJobs(ids) {
    ids = ids.filter(function (id) { return id && !(A.jobsLoading || {})[id]; });
    if (!ids.length) return Promise.resolve();
    A.jobsLoading = A.jobsLoading || {};
    ids.forEach(function (id) { A.jobsLoading[id] = 1; });
    return Promise.all(ids.map(function (id) {
      return api('/api/jobs/' + enc(id)).then(function (j) { if (j && j.id) keepJob(j); }, function () {}).then(function () { delete A.jobsLoading[id]; });
    })).then(function () { if (A.lean) { setState(shellWith(A.lean)); } });
  }
  // loadLean: an operator or read-only account on a manager that has no
  // shell for it (before "state.scoped"): its connections now, each machine's
  // job when its page is open; lists come from /api/machines and the summary.
  function loadLean() {
    A.loading = api('/api/connections').then(function (r) {
      A.signedIn = true; A.lastOK = A.stateAt = Date.now(); A.failSince = 0;
      var old = A.S || {};
      setState({ jobs: old.jobs || [], nodes: old.nodes || [], connections: r.connections || [], destinations: old.destinations || [], options: old.options || {}, lean: true });
    }, function (e) {
      if (e.status === 401) return;
      if (!A.failSince) A.failSince = Date.now();
      if (A.signedIn === null) A.bootError = e;
      requestRender();
    }).then(function () { A.loading = null; if (A.reload) { A.reload = false; return load(); } });
    return A.loading;
  }
  function setState(s) {
    var now = Date.now(), keep = {};
    // A slim state (docs: ?slim=1) has each job's last pass and how many,
    // not the passes and the log: the open machine keeps what its own call
    // (GET /api/jobs/{id}) brought.
    var full = {}, addrs = {};
    var was = A.slimJobs || {};
    A.slimJobs = {};
    ((A.S && A.S.jobs) || []).forEach(function (j) { if (!was[j.id] && j.passes) full[j.id] = j; addrs[j.id] = j.addresses; });
    (s.jobs || []).forEach(function (j) {
      // No state has the addresses of the new VM, only the machine's own call.
      if (!j.addresses && addrs[j.id]) j.addresses = addrs[j.id];
      if (j.passes || j.pass_count == null) return;
      var f = full[j.id];
      if (f && (f.passes || []).length === j.pass_count) { j.passes = f.passes; j.log = f.log; j.memo = f.memo; return; }
      j.passes = j.last_pass ? [j.last_pass] : []; A.slimJobs[j.id] = 1;
    });
    (s.jobs || []).forEach(function (j) { keep[j.id] = 1; if (j.progress) A.rates.update(j.id, j.progress, now); });
    A.rates.forget(keep);
    A.S = s; A.M = modelOf(s); A.ctx = null;
    // How far the manager's clock is from this computer's (ms; null: an
    // older manager that does not say its time).
    var mnow = s && s.now ? Date.parse(s.now) : NaN;
    A.clockOff = isNaN(mnow) ? null : mnow - Date.now();
    A.dataSig = stateSig(s);
    if (A.route && A.route.name === 'settings' && !A.wanLoading && A.wan) loadWan(); // remote machines reporting in
    // A VM just chosen with Migrate: its set-up form once it reports in.
    var w = A.goAfterAttach, wc = w && (s.connections || []).filter(function (x) { return x.name === w.conn; })[0];
    if (wc && A.route && A.route.name === 'add') {
      var wi = itemForVM(wc, { ref: w.ref, name: w.name });
      if (wi && wi.kind === 'source') { A.goAfterAttach = null; root.setTimeout(function () { go(machineHref(wi)); }, 0); }
    }
    requestRender(true);
  }
  // stateSig: everything a page shows except what moves every second (copy
  // progress, "last seen", the clock) and the log. The same signature means
  // the page would be drawn the same: only the copies on it are brought up
  // to date (see patchLive), nothing is rebuilt.
  function jsig(x) { return x == null ? '' : typeof x === 'object' ? JSON.stringify(x) : String(x); }
  function stateSig(S) {
    var out = [];
    (S.jobs || []).forEach(function (j) {
      var ps = j.passes || [], lp = ps.length ? ps[ps.length - 1] : null;
      out.push(j.id, j.name, j.state, j.detail, j.destination, j.receiver, j.interval_min, j.next_sync, j.retry_at, j.retry_no, j.failed_step, j.queued_at, j.queued_behind, j.queue_for, j.queue_until,
        j.start_destination, j.not_adapted, j.keep_agent, j.auto_start, j.creating, j.then_cutover, j.cutover_ordered, j.cutover_waits, j.source_wait, j.collector_wait, j.reader_wait, j.stopping, j.source_after, j.adapting, j.provisioned_at, jsig(j.times), j.first_copy_at, jsig(j.speed_now && [j.speed_now.do, j.speed_now.mbps, j.speed_now.for, j.speed_now.name, j.speed_now.until, j.speed_now.later, j.speed_now.stands]), j.keep_mac, jsig(j.keep_mac_for), j.keep_uuid, j.uuid_left, jsig(j.keep_uuid_for), jsig(j.gets_uuid), jsig(j.licence_ends), j.see_to, jsig(j.same_name), jsig(j.other_start), j.freeze, j.path,
        jsig(j.cutover_plan), jsig(j.group_plan), jsig(j.plan_needs), j.plan_wait || '', j.plan_held || '', jsig(j.plan_missed), jsig(j.cutover_forecast), jsig(j.tracking_fail), jsig(j.target), jsig(j.scp), j.paused, j.wave, jsig(j.guest_cleanup), jsig(j.params), jsig(j.disks), jsig(j.disks_left), jsig([j.empty_disks, j.empty_hold, j.written_over]), j.vm ? j.vm.id : '', ps.length, jsig(lp), j.progress ? j.progress.phase || '+' : '-', (j.log || []).length,
        jsig(j.heard), j.source_went_on ? 1 : 0, jsig(j.claimed), jsig(j.addr_ahead && [j.addr_ahead.taken, j.addr_ahead.accepted_at]), jsig(j.source_elsewhere && [j.source_elsewhere.from, j.source_elsewhere.taken]), jsig(j.unreadable), jsig(j.one_moment), jsig(j.host_clock), jsig(j.record_wrong), j.source_off, j.source_found_off ? 1 : 0, jsig(j.check && [j.check.state, j.check.why]), j.tools, j.tools_seen, jsig(j.old_tools), jsig(j.room_wait), jsig(j.image_up), jsig(j.source_down), j.source_back_asked ? 1 : 0, C.heldSource(j), jsig(j.old_vm), jsig(j.old_now), jsig(j.source_unsure), jsig(j.addresses), jsig(j.source_shutting && [j.source_shutting.then, j.source_shutting.works, j.source_shutting.until, j.source_shutting.cut_ordered, j.source_shutting.cut_failed]));
    });
    (S.nodes || []).forEach(function (n) {
      out.push(n.id, n.name, n.kind, n.online, n.off ? 1 : 0, n.power, n.job_id, n.via, n.version, n.remote, n.wan, jsig(n.removal), jsig(n.ips), jsig(n.disk_mb), jsig(n.disk_data), jsig(n.usb_disks), jsig(n.status), n.machine ? n.machine.os : '', n.machine ? jsig([n.machine.restart_wait_since, n.machine.shutdown_needs, n.machine.usb_disks, n.machine.net_stays]) : '', n.service, jsig(n.updating), n.set_back ? '1' + n.set_back.before : '');
    });
    out.push(JSON.stringify([S.destinations, S.connections, S.wan, S.options, S.hci_sources, S.host_pace, S.platforms, S.report_in, S.adapt_in, S.manager_url, S.relay]));
    return out.join('\u0001');
  }
  // searchCtx: what the search and the grouping of problems know about
  // connections (which connection a collector or host reads for).
  function searchCtx() {
    if (A.ctx) return A.ctx;
    var connOf = {}, locked = {}, blockedDest = {};
    (A.S.connections || []).forEach(function (c) {
      if (c.collector && c.collector.name) connOf[c.collector.name] = c.name;
      if (c.kind === 'hyperv') connOf[c.name] = c.name;
      if (!c.unlocked && c.kind !== 'hyperv') locked[c.name] = true;
    });
    (A.S.destinations || []).forEach(function (d) { if (d.check && HC.check.stateOf(d.check, d.checking) === 'blocked') blockedDest[d.name] = true; });
    return (A.ctx = { connOf: connOf, locked: locked, blockedDest: blockedDest });
  }
  function signedOut() {
    var was = A.signedIn, first = A.factorFirst;
    A.factorFirst = false;
    // A named account's session ended (12 hours, or a restart of the
    // manager): back to the sign-in, then to the same page.
    if (sessionToken() || (A.me && !A.me.break_glass)) A.sessionEnded = was === true;
    sessionToken(null); A.me = null; A.waves = null; A.wave = null; A.summary = null; A.sumSig = null; A.fleet = null;
    if (was !== false && !/^#\/?signin/.test(loc.hash || '')) A.after = loc.hash || '#/';
    A.signedIn = false; A.S = null; A.M = null; A.stateOf = null; stopLive();
    if (A.stateTimer) { root.clearTimeout(A.stateTimer); A.stateTimer = null; } // nothing is read any more
    if (was !== false || first) { A.auth = null; A.tls = null; render(); }
  }
  // factorFirst: signed in, but this manager wants a second factor before anything else.
  function factorFirst() {
    if (A.factorFirst) return;
    signedOut();
    A.factorFirst = true;
    AC.loadMe().then(render, render);
  }

  // --------------------------------------------------------- live updates
  function startLive() {
    stopLive();
    if (A.demo) { A.demo.subscribe(function () { changed(); }); A.streamOK = true; return; }
    // EventSource cannot carry a token: a named account's page asks.
    if (sessionToken()) { startPolling(); A.watchTimer = root.setInterval(watchdog, 5000); return; }
    openStream();
    A.watchTimer = root.setInterval(watchdog, 5000);
  }
  function stopLive() {
    if (A.es) { A.es.close(); A.es = null; }
    A.streamOK = false;
    if (A.pollTimer) { root.clearInterval(A.pollTimer); A.pollTimer = null; }
    if (A.watchTimer) { root.clearInterval(A.watchTimer); A.watchTimer = null; }
  }
  function openStream() {
    if (!root.EventSource) { startPolling(); return; }
    var es = A.es = new root.EventSource('/api/events');
    // (Re)connected: whatever changed while the stream was down is fetched now.
    // (Not when the state was read a moment ago: the first open after a sign-in.)
    es.addEventListener('open', function () { alive(); if (!A.stateAt || Date.now() - A.stateAt > 2000) changed(); });
    es.addEventListener('heartbeat', alive);
    es.addEventListener('changed', function () { alive(); changed(); });
    es.addEventListener('error', function () {
      A.streamOK = false;
      startPolling();
      if (es.readyState === 2) { // closed for good: try a new stream later
        if (A.es === es) A.es = null;
        root.setTimeout(function () { if (!A.es && A.signedIn) openStream(); }, 5000);
      }
      updateStatus();
    });
  }
  function alive() {
    A.lastEvent = Date.now(); A.streamOK = true;
    if (A.pollTimer) { root.clearInterval(A.pollTimer); A.pollTimer = null; }
    updateStatus();
  }
  function startPolling() {
    if (!A.pollTimer) A.pollTimer = root.setInterval(changed, 4000);
    if (!A.stateAt || Date.now() - A.stateAt > 2000) changed();
  }
  // changed: the manager says something changed. Pages that ask for one
  // page at a time (all machines, Today, one machine) fetch only that;
  // the whole state is fetched for them now and then, not on every change.
  function leanRoute(r) {
    r = r || A.route || parseRoute();
    if (/^wave/.test(r.name)) return 'wave';
    if (/^group/.test(r.name)) return 'group';
    if (r.name === 'report') return 'report';
    if (AC.limited() || (A.lean && (r.name === 'machines' || r.name === 'machine' || r.name === 'today'))) return r.name === 'machine' ? 'machine' : r.name === 'today' ? 'today' : r.name === 'machines' ? 'table' : '';
    if (r.name === 'machines') return machinesView(r) === 'table' ? 'table' : '';
    return r.name === 'today' || r.name === 'machine' ? r.name : '';
  }
  // stateEvery: the whole state at most every ms, the last change always
  // fetched in the end.
  function stateEvery(ms) {
    var now = Date.now(), wait = A.S ? ms - (now - (A.stateAt || 0)) : 0;
    if (wait <= 0) { load(); return; }
    if (A.stateTimer) { // the earlier of two reads counts
      if (A.stateDue <= now + wait) return;
      root.clearTimeout(A.stateTimer);
    }
    A.stateDue = now + wait;
    A.stateTimer = root.setTimeout(function () { A.stateTimer = null; if (leanRoute() !== 'table') load(); }, wait);
  }
  function changed() {
    A.changes++;
    var lean = leanRoute();
    // The list says itself how many machines there are (FL.refresh); of the
    // summary it shows nothing else, but for the manager's release.
    if (lean === 'table') { FL.refresh(); if (!A.summary || Date.now() - A.sumAt > 15000) FL.loadSummary(); return; }
    // Without the jobs the shell changes little: read now and then.
    var every = A.lean ? 15000 : 2000;
    if (lean === 'today') { readToday(); stateEvery(every); return; }
    if (lean === 'machine') { refreshJob(A.route.id); if (!AC.limited()) stateEvery(every); return; }
    if (lean === 'group') { GP.changed(A.route); if (!AC.limited()) stateEvery(15000); return; }
    if (lean === 'wave') { WV.changed(A.route); FL.refresh(); if (!AC.limited()) stateEvery(A.lean ? every : 5000); return; }
    if (lean === 'report') { RP.changed(); if (!AC.limited()) stateEvery(15000); return; }
    load();
  }
  // entered: opening a page reads again only what the manager has said since
  // has changed: the page before may not show it, and a change is said once.
  // Where nothing changed, what is known is right, and the state of hundreds
  // of clusters is hundreds of KB.
  function entered() {
    var lean = A.signedIn ? leanRoute() : 'signin', now = A.changes;
    if ((lean === 'today' || lean === 'table') && (!A.summary || A.sumOf !== now)) FL.loadSummary();
    if (lean === 'wave') WV.opened(A.route);
    if (lean === 'group') GP.opened(A.route);
    if (lean === 'report') RP.opened();
    if ((!lean || lean === 'today') && (A.stateOf !== now || (A.failSince && !A.loading)) && !AC.limited()) stateEvery(5000);
  }
  // refreshJob: one machine's job (D3), put into the state the page draws.
  function refreshJob(id) {
    if (!A.S || !id || A.jobLoading) return;
    var known = (A.S.jobs || []).some(function (j) { return j.id === id; });
    if (!known && !AC.limited() && !A.lean) { stateEvery(3000); return; }
    A.jobLoading = api('/api/jobs/' + enc(id)).then(function (j) {
      A.jobLoading = null;
      if (!A.S || !j || !j.id) return;
      if (A.lean) { keepJob(j); if (j.progress) A.rates.update(j.id, j.progress, Date.now()); setState(shellWith(A.lean)); return; }
      var s = A.S;
      s.jobs = known ? s.jobs.map(function (x) { return x.id === j.id ? j : x; }) : s.jobs.concat([j]);
      if (A.slimJobs) delete A.slimJobs[j.id];
      if (j.progress) A.rates.update(j.id, j.progress, Date.now());
      A.M = modelOf(s); A.ctx = null; A.dataSig = stateSig(s);
      requestRender(true);
    }, function (e) { A.jobLoading = null; if (e && e.status === 404) { A.jobGone = id; dropJob(id); } });
  }
  function watchdog() {
    var now = Date.now();
    // A stream that went quiet (no heartbeat) is treated as broken.
    if (A.es && A.streamOK && now - A.lastEvent > 40000) {
      A.es.close(); A.es = null; A.streamOK = false; startPolling(); openStream();
    }
    // Safety net: 30 s without an answer. All machines reads its rows, not the state.
    var lean = leanRoute(), read = lean === 'table' && A.fleet ? Math.max(A.lastOK, A.fleet.at) : A.lastOK;
    if (now - read > 30000 && !A.loading) { if (lean) changed(); else load(); }
    if (now - (A.renderedAt || 0) > 30000) { // "5 min ago" texts
      if (leanRoute() === 'table') { A.renderedAt = now; FL.tick(); } else requestRender();
    }
    FL.flush();
    updateStatus();
  }
  function connState() {
    if (A.demo) return 'demo';
    if (A.failSince) return 'offline';
    if (A.streamOK) return 'live';
    if (A.lastOK) return 'polling';
    return 'connecting';
  }
  function isOffline() { return connState() === 'offline'; }

  // -------------------------------------------------------------- render
  // State changes never redraw the page while a button is being pressed, a
  // field is being edited (or focus is anywhere inside a form) or a dialog
  // is open: a redraw at that moment would swallow the click or the typing.
  // Nor while a menu is open or text is marked (inHand).
  function blocked() {
    if (U.dialogOpen > 0 || inHand()) return true;
    var a = doc.activeElement;
    if (!a || a === doc.body || !doc.body.contains(a)) return false;
    if (/^(INPUT|SELECT|TEXTAREA)$/.test(a.tagName)) return true;
    return !!(a.closest && a.closest('[data-form]'));
  }
  // requestRender(fromData): fromData, a new state arrived (the page is
  // rebuilt only if what it shows changed); otherwise something on the page
  // asked for it and it is rebuilt.
  function requestRender(fromData) {
    if (!fromData) A.pendingForce = true;
    if (blocked()) { A.pending = true; return; }
    render({ data: !A.pendingForce });
  }
  function flush() { if (A.pending && !blocked()) render({ data: !A.pendingForce }); FL.flush(); }
  // inHand: a button is down, a menu is open or text is marked: what is under
  // the hand must stay where it is. A menu or a mark that was left alone for
  // a minute does not hold the page back any longer, nor does a mark after
  // the next click. A press is over after ten seconds: its end is not said
  // when it became the drag of a link, nor always when it opened the
  // browser's own menu.
  function inHand() {
    var now = Date.now();
    if (A.pressing && now - A.pressing < 10000) return true;
    if (!A.mainEl) return false;
    var sel = root.getSelection && root.getSelection();
    if (sel && !sel.isCollapsed && now - (A.markedAt || 0) < 60000 && A.mainEl.contains(sel.anchorNode) && String(sel)) return true;
    var open = Array.prototype.some.call(A.mainEl.querySelectorAll('details.more'), function (d) { return d.hasAttribute('open'); });
    if (!open) A.menuAt = 0; else if (!A.menuAt) A.menuAt = now;
    return open && now - A.menuAt < 60000;
  }
  U.onDialogClosed = function () { root.setTimeout(flush, 0); };

  function findKey(node, key) {
    if (!node || !node.getAttribute) return null;
    if (node.getAttribute('data-key') === key) return node;
    var c = node.children || [];
    for (var i = 0; i < c.length; i++) { var f = findKey(c[i], key); if (f) return f; }
    return null;
  }
  function collectScroll(node, out) {
    if (!node || !node.getAttribute) return out;
    var k = node.getAttribute('data-scroll');
    if (k) out[k] = { top: node.scrollTop, atEnd: node.scrollTop + node.clientHeight >= node.scrollHeight - 4 };
    var c = node.children || [];
    for (var i = 0; i < c.length; i++) collectScroll(c[i], out);
    return out;
  }
  function restoreScroll(node, saved) {
    if (!node || !node.getAttribute) return;
    var k = node.getAttribute('data-scroll');
    if (k) {
      var s = saved[k];
      node.scrollTop = !s || s.atEnd ? node.scrollHeight : s.top;
    }
    var c = node.children || [];
    for (var i = 0; i < c.length; i++) restoreScroll(c[i], saved);
  }

  // lookNow: what the page is drawn from; the same means the same page.
  function lookNow() { return [loc.hash, HC.lang(), A.signedIn, isOffline(), oneColumn(), A.dataSig].join('\u0002'); }
  // oneColumn: the machine's page has no room for a second column (app.css, .detail-grid).
  var ONE_COLUMN = '(max-width: 1100px)';
  function oneColumn() { return !!(root.matchMedia && root.matchMedia(ONE_COLUMN).matches); }
  // sameScreen: the address of the page changed (a search, a filter of its
  // table), the page did not: it is not drawn anew. Returns the new route.
  function sameScreen(hash) {
    replaceHash(hash);
    A.route = parseRoute(); A.drawn = lookNow();
    var from = A.mainEl.querySelector('[data-list-from]');
    if (from) from.hidden = filtered(A.route.q);
    return A.route;
  }
  function render(o) {
    var data = !!(o && o.data);
    A.pending = false; A.pendingForce = false;
    var shell = doc.getElementById('root');
    if (!shell) return;
    if (!A.shell) buildShell(shell);
    // The same page with the same data: only the running copies move.
    var look = lookNow();
    if (data && A.shell && A.drawn === look && A.mainEl.firstChild) {
      patchLive(); updateStatus();
      // A running pass refreshes its timeline (about every 10 s) without a rebuild.
      var cur = A.route && A.route.name === 'machine' && A.M ? A.M.byId(A.route.id) : null;
      if (cur && cur.job) ensureTrail(cur);
      return;
    }
    A.drawn = look;
    A.renderedAt = Date.now();
    var r = A.route = parseRoute();
    if (r.name !== 'machine') A.jobOpened = null; // the next machine opened is read fresh
    var focusKey = doc.activeElement && doc.activeElement.getAttribute ? doc.activeElement.getAttribute('data-key') : null;
    var scroll = collectScroll(A.mainEl, {});
    var rows = tabRows(A.mainEl).map(function (n) { return n.scrollLeft; });
    // The page's own scroll: a redraw of the same page (new data, a trail
    // read) keeps where the person was reading; only a new page starts at
    // the top (below).
    var winY = root.pageYOffset || (doc.documentElement && doc.documentElement.scrollTop) || 0;
    renderHeader(r);
    renderBanner();
    var view;
    try { view = screen(r); } catch (e) {
      if (root.HC_TEST) throw e;
      view = U.problem(t('err.render'), String(e && e.message || e), t('err.renderTodo'));
    }
    renderFoot(view);
    var entering = r.name + ':' + (r.id || r.kind || '') !== A.prevPath;
    // is-redraw: nobody touched the page just now, it redraws for new data
    // (app.css plays no one-shot animation then).
    var byPerson = entering || Date.now() - (A.actedAt || 0) < 1200;
    A.mainEl.className = 'main' + (isOffline() && A.S ? ' is-stale' : '') + (entering ? ' is-entering' : '') + (byPerson ? '' : ' is-redraw');
    replace(A.mainEl, view);
    restoreScroll(A.mainEl, scroll);
    tabRows(A.mainEl).forEach(function (n, i) {
      var fresh = entering || rows[i] == null; // a page's first drawing may come before its data, without the row
      if (!fresh) n.scrollLeft = rows[i];
      if (fresh || byPerson) showPicked(n);
    });
    var path = r.name + ':' + (r.id || r.kind || '');
    if (path === A.prevPath && winY && root.scrollTo) root.scrollTo(0, winY);
    // Focus back where it was, without scrolling to it: a button clicked
    // at the top must not pull the page up while the person reads below.
    if (focusKey) { var f = findKey(shell, focusKey); if (f && f.focus) { try { f.focus({ preventScroll: true }); } catch (e) { f.focus(); } } }
    doc.title = pageTitle(r);
    if (path !== A.prevPath) {
      if (A.prevPath) {
        if (root.scrollTo) root.scrollTo(0, 0);
        var h = A.mainEl.querySelector && A.mainEl.querySelector('h1');
        if (h && h.focus) { h.setAttribute('tabindex', '-1'); h.focus(); }
      }
      A.prevPath = path;
    }
  }
  // On a phone a row of tabs is wider than the screen. It keeps its place when
  // the page is drawn again, and the chosen tab is moved into view, with a bit
  // of its neighbours, so that a person sees where they are and that there is more.
  function tabRows(main) { return Array.prototype.slice.call(main.querySelectorAll('.set-rail, .tabs-bar')); }
  function showPicked(row) {
    var on = row.querySelector('[aria-current="true"], [aria-selected="true"]');
    if (!on || !(row.scrollWidth > row.clientWidth + 1)) return;
    var a = row.getBoundingClientRect(), b = on.getBoundingClientRect(), more = Math.min(40, Math.max(0, (a.width - b.width) / 2));
    if (b.left < a.left + 1) row.scrollLeft += b.left - a.left - more;
    else if (b.right > a.right - 1) row.scrollLeft += Math.min(b.right - a.right + more, b.left - a.left);
  }
  // live(it, build): a part of the page that shows a running copy. When a
  // new state changes nothing else, only these parts are drawn again
  // (patchLive); it = null for a part about all copies.
  function live(it, build) {
    var n = build(it);
    n.setAttribute('data-live', it ? it.id : '*');
    n.__live = build;
    return n;
  }
  function patchLive() {
    if (!A.mainEl || !A.M) return;
    Array.prototype.forEach.call(A.mainEl.querySelectorAll('[data-live]'), function (n) {
      var id = n.getAttribute('data-live'), it = id === '*' ? null : A.M.byId(id);
      if (!n.__live || !n.parentNode || (id !== '*' && !it)) return;
      var focused = doc.activeElement === n, m = n.__live(it);
      m.setAttribute('data-live', id); m.__live = n.__live;
      n.parentNode.replaceChild(m, n);
      if (focused && m.focus) m.focus();
    });
  }
  // dsKind: a datastore's kind as people say it (iSCSI, FC, NFS, local, ...).
  function dsKind(k) { k = String(k || 'other').toLowerCase(); return t('ds.kind.' + (['iscsi', 'fc', 'nfs', 'local', 'vmfs'].indexOf(k) >= 0 ? k : 'other')); }
  function replace(node, child) {
    while (node.firstChild) node.removeChild(node.firstChild);
    node.appendChild(child);
  }
  function pageTitle(r) {
    var name = '';
    if (r.name === 'machine' && A.M) { var it = A.M.byId(r.id); name = it ? it.name : ''; }
    var base = { today: 'nav.today', machines: 'nav.machines', machine: 'nav.machines', setup: 'setup.title.short', add: 'add.title',
      destinations: 'nav.destinations', destNew: 'nav.destinations', destEdit: 'nav.destinations', signin: 'signin.title', settings: 'nav.settings', report: 'rp.title' }[r.name] || 'nav.today';
    return (name ? name + ' · ' : '') + t(base) + ' · hcimig';
  }

  function buildShell(shell) {
    shell.className = '';
    while (shell.firstChild) shell.removeChild(shell.firstChild);
    A.headerEl = el('header', { class: 'topbar' });
    A.bannerEl = el('div', { id: 'banner', class: 'banner-host' });
    A.mainEl = el('main', { id: 'main', class: 'main', tabindex: '-1' });
    A.tabbarEl = el('nav', { class: 'tabbar' });
    A.footEl = el('footer', { class: 'site-foot' });
    shell.appendChild(el('a', { class: 'skip', href: '#main', on: { click: function (e) { e.preventDefault(); A.mainEl.focus(); } } }, ''));
    shell.appendChild(A.headerEl);
    shell.appendChild(A.bannerEl);
    shell.appendChild(A.mainEl);
    shell.appendChild(A.footEl);
    shell.appendChild(A.tabbarEl);
    shell.appendChild(el('div', { id: 'toasts', class: 'toasts', 'aria-live': 'polite' }));
    shell.appendChild(el('div', { id: 'announcer', class: 'sr-only', 'aria-live': 'polite' }));
    A.shell = shell;
  }

  // ------------------------------------------- who stands behind hcimig
  // hcimig is community-supported, not a Sangfor product: said plainly on
  // the sign-in page, and in the footer of every other page. Where to get help is the manager's to say (help, when the
  // answer carries it); nothing is shown while it is empty.
  function communityHelp() { return String((A.auth && A.auth.help) || (A.S && A.S.help) || '').trim(); }
  function communityLine(cls) {
    var help = communityHelp();
    return el('p', { class: 'community-line' + (cls ? ' ' + cls : ''), 'data-community': '1' }, t('notice.community'),
      help ? [' ', el('span', { class: 'community-help', 'data-community-help': '1' }, t('notice.community.help', { where: help }))] : null);
  }
  function renderFoot(view) {
    if (!A.footEl) return;
    var signin = view && view.className && /\bpage-signin\b/.test(view.className);
    replace(A.footEl, el('div', { class: 'site-foot-inner' }, signin ? null : communityLine()));
    A.footEl.hidden = !!signin;
  }

  // --------------------------------------------------------------- header
  var NAV_ALL = [['today', '#/', 'nav.today', 'today'], ['machines', '#/machines', 'nav.machines', 'lanes'], ['waves', '#/waves', 'nav.waves', 'wave'], ['destinations', '#/destinations', 'nav.destinations', 'cloud'], ['settings', '#/settings', 'nav.settings', 'gear']];
  // navItems: what this account may open, and what this manager has.
  function navItems() {
    return NAV_ALL.filter(function (n) {
      if (n[0] === 'waves' && !hasCap('waves')) return false;
      return !(AC.limited() && (n[0] === 'destinations' || n[0] === 'settings'));
    });
  }
  // barItems: the bar at the bottom of a phone or a tablet is one row, and five
  // fit beside each other on the narrowest phone. Settings is the gear in the bar
  // at the top there; Add stands in the middle where the others leave one.
  function barItems() {
    var out = navItems().filter(function (n) { return n[0] !== 'settings'; });
    if (mayAdd()) out.splice(out.length % 2 ? out.length : out.length / 2, 0, ['add', '#/add', 'nav.add', 'plus']);
    return out;
  }
  function headerSettings(r) {
    if (!navItems().some(function (n) { return n[0] === 'settings'; })) return null;
    return el('a', { class: 'btn btn-quiet btn-icon only-sm', href: '#/settings', 'aria-current': navActive(r, 'settings') ? 'page' : null, key: 'hdr-settings',
      'aria-label': t('nav.settings'), title: t('nav.settings') }, icon('gear'));
  }
  function navActive(r, id) {
    if (id === 'today') return r.name === 'today';
    var of = r.name === 'report' && r.q && ((r.q.wave && !r.q.list) || r.q.app_group) ? 'waves' : 'machines';
    if (id === 'machines') return r.name === 'machines' || r.name === 'machine' || r.name === 'setup' || (r.name === 'report' && of === id);
    if (id === 'waves') return /^wave|^group/.test(r.name) || (r.name === 'report' && of === id);
    if (id === 'destinations') return /^dest/.test(r.name);
    if (id === 'add') return r.name === 'add';
    if (id === 'settings') return r.name === 'settings' || r.name === 'accounts' || r.name === 'archive' || r.name === 'audit';
    return false;
  }
  function renderHeader(r) {
    var skip = A.shell.firstChild;
    skip.textContent = t('nav.skip');
    var signed = A.signedIn === true;
    var theme = store('theme') || 'auto';
    var nextTheme = { auto: 'light', light: 'dark', dark: 'auto' }[theme];
    var who = signed ? AC.headerChip() : null;
    var h = el('div', { class: 'topbar-inner' + (who ? ' named' : '') },
      el('a', { class: 'brand', href: '#/', 'aria-label': t('nav.home') }, el('span', { class: 'brand-mark', 'aria-hidden': 'true' }, icon('next')), el('span', { class: 'brand-name' }, 'hcimig')),
      signed && buildOf() ? el('span', { class: 'brand-build muted small hide-sm', 'data-build': buildOf(), key: 'hdr-build', title: t('diag.build', { version: buildOf() }) }, buildOf()) : null,
      A.demo ? el('span', { class: 'demo-badge', title: t('demo.tip') }, t('demo.badge')) : null,
      signed ? el('nav', { class: 'mainnav', 'aria-label': t('nav.label') }, navItems().map(function (n) {
        return el('a', { href: n[1], class: 'mainnav-link', 'aria-current': navActive(r, n[0]) ? 'page' : null, key: 'nav-' + n[0] }, t(n[2]));
      })) : el('span', { class: 'spacer' }),
      el('div', { class: 'topbar-tools' },
        signed ? statusPill() : null,
        who,
        signed && mayAdd() ? U.linkButton(t('act.add'), '#/add', { variant: 'primary', size: 'sm', icon: 'plus', cls: 'hide-sm hdr-add', key: 'hdr-add', title: t('act.add') }) : null,
        signed ? headerSettings(r) : null,
        signed ? headerDiag() : null,
        signed ? button(null, { variant: 'quiet', size: 'icon', icon: 'logout', key: 'hdr-signout', ariaLabel: t('nav.signout'), title: t('nav.signout'), onClick: signOut }) : null,
        el('div', { class: 'seg seg-lang', role: 'group', 'aria-label': t('lang.label') },
          ['en', 'th'].map(function (l) {
            return el('button', { type: 'button', class: 'seg-btn', lang: l, 'aria-pressed': HC.lang() === l ? 'true' : 'false', key: 'lang-' + l,
              on: { click: function () { setLang(l); } } }, l === 'en' ? 'EN' : 'ไทย');
          })),
        button(null, { variant: 'quiet', size: 'icon', icon: theme === 'dark' ? 'moon' : theme === 'light' ? 'sun' : 'auto', key: 'theme',
          ariaLabel: t('theme.label', { now: t('theme.' + theme), next: t('theme.' + nextTheme) }), title: t('theme.label', { now: t('theme.' + theme), next: t('theme.' + nextTheme) }),
          onClick: function () { setTheme(nextTheme); } })));
    replace(A.headerEl, h);
    A.headerEl.hidden = false;
    if (signed) {
      replace(A.tabbarEl, el('div', { class: 'tabbar-inner' }, barItems().map(function (n) {
        return el('a', { href: n[1], class: 'tab' + (n[0] === 'add' ? ' tab-add' : ''), 'aria-current': navActive(r, n[0]) ? 'page' : null, key: 'tab-' + n[0] },
          el('span', { class: 'tab-icon', 'aria-hidden': 'true' }, icon(n[3])), el('span', { class: 'tab-text' }, t(n[2])));
      })));
      A.tabbarEl.setAttribute('aria-label', t('nav.label'));
      A.tabbarEl.hidden = false;
    } else A.tabbarEl.hidden = true;
  }
  // myDests: the destinations a new machine can be sent to. A named account
  // is also told those its machines go to and it may not choose (seen_only).
  function myDests() { return ((A.S && A.S.destinations) || []).filter(function (d) { return !d.seen_only; }); }
  // The manager's own diagnostics are for admins; a machine's are on its page.
  function headerDiag() {
    if (AC.limited()) return null;
    var a = el('a', { class: 'btn btn-quiet btn-icon', href: '/api/bundle', download: '', 'data-diag': 'header', key: 'hdr-diag',
      'aria-label': t('diag.download'), title: t('diag.download') + ' — ' + t('diag.hint') }, icon('download'));
    if (A.demo) a.addEventListener('click', function (e) { e.preventDefault(); U.toast(t('demo.noDownload'), 'info'); });
    return a;
  }
  function statusPill() {
    var s = connState(), text;
    if (s === 'offline') text = t('conn.offlineSince', { time: C.clock(A.failSince) });
    else if (s === 'polling') text = t('conn.polling');
    else text = t('conn.' + s);
    var tone = { live: 'ok', demo: 'info', polling: 'warn', connecting: 'neutral', offline: 'bad' }[s];
    var title = A.lastOK ? t('conn.updated', { time: new Date(A.lastOK).toLocaleTimeString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { hour12: false }) }) : '';
    return el('span', { class: 'status-pill tone-' + tone, role: 'status', title: title, id: 'status-pill' }, el('span', { class: 'status-dot', 'aria-hidden': 'true' }), el('span', { class: 'status-text' }, text));
  }
  function updateStatus() {
    var old = doc.getElementById('status-pill');
    var wasOffline = A.mainEl && /is-stale/.test(A.mainEl.className);
    if (wasOffline !== (isOffline() && !!A.S)) { requestRender(); return; }
    if (old && old.parentNode) old.parentNode.replaceChild(statusPill(), old);
  }
  // The manager was upgraded while this page stayed open: the page still
  // runs the older console's scripts. A.build0 is the manager's version when
  // the page was loaded. Moving to another page loads the new console by
  // itself (nothing typed is lost that way); a person who stays is told.
  // The version comes with the state and with the summary (the pages that
  // read only the summary: Today, All machines).
  function upgradedUnder() {
    var vs = [buildOf(), (A.summary && A.summary.version) || ''].filter(Boolean);
    if (vs.length && !A.build0) A.build0 = vs[0];
    var now = vs.filter(function (v) { return v !== A.build0; })[0];
    return now || '';
  }
  function reloadPage() { if (loc && typeof loc.reload === 'function') loc.reload(); }
  function renderBanner() {
    var b = null;
    if (A.signedIn && isOffline() && A.S) {
      b = el('div', { class: 'banner' }, U.callout('bad', t('conn.bannerTitle'), el('p', null, t('conn.bannerText', { time: C.clock(A.lastOK) })), { role: 'alert', actions: [diagLink({ where: 'banner' })] }));
    }
    if (!b && A.signedIn && A.caps && A.caps.missing && A.caps.missing.length && !A.capsHidden) b = capsBanner();
    if (!b && A.signedIn && upgradedUnder()) b = el('div', { class: 'banner', 'data-console-old': upgradedUnder() }, U.callout('info', t('upg.title'), el('p', null, t('upg.text', { version: upgradedUnder() })),
      { icon: 'refresh', actions: [button(t('upg.reload'), { variant: 'primary', size: 'sm', icon: 'refresh', key: 'upg-reload', onClick: reloadPage })] }));
    while (A.bannerEl.firstChild) A.bannerEl.removeChild(A.bannerEl.firstChild);
    if (b) A.bannerEl.appendChild(b);
  }
  // ----------------------------------------------------- an older manager
  // GET /api/capabilities says what this manager can do. A manager without
  // it is asked for each newer part once; what it lacks is named in one
  // banner instead of an error on each page.
  var CAPS = ['machines', 'summary', 'waves', 'accounts', 'mappings', 'audit', 'archive'];
  var PROBE = { machines: '/api/machines?page_size=1&facets=0', summary: '/api/summary', waves: '/api/waves', accounts: '/api/me', mappings: '/api/mappings', audit: '/api/audit?limit=1', archive: '/api/archive?limit=1' };
  function loadCaps() {
    if (A.capsLoading) return A.capsLoading;
    A.capsLoading = api('/api/capabilities').then(function (c) {
      var list = c.features || Object.keys(c).filter(function (k) { return c[k] === true; });
      A.caps = { known: true, version: c.version || '', list: list, missing: CAPS.filter(function (x) { return list.indexOf(x) < 0; }) };
    }, function (e) {
      if (e.status === 401) return; // asked again once signed in (see signedInNow)
      if (e.status !== 404 && e.status !== 405) { A.caps = { missing: [] }; return; }
      // No /api/capabilities: ask each part; a 404 means it is not there.
      var missing = [];
      return Promise.all(CAPS.map(function (k) {
        return api(PROBE[k]).then(function () {}, function (x) { if (x.status === 404 || x.status === 405) missing.push(k); });
      })).then(function () { A.caps = { known: false, missing: CAPS.filter(function (k) { return missing.indexOf(k) >= 0; }) }; });
    }).then(function () { A.capsLoading = null; renderBanner(); requestRender(); });
    return A.capsLoading;
  }
  function mayAdd() { return !AC.limited() || (AC.can('jobs.create') && feat('connections.inventory.own')); }
  // feat: a feature of GET /api/capabilities (round 5); false when unknown.
  function feat(x) { return !!(A.caps && A.caps.list && A.caps.list.indexOf(x) >= 0); }
  function hasCap(k) { return !(A.caps && A.caps.missing && A.caps.missing.indexOf(k) >= 0); }
  function capsBanner() {
    var m = A.caps.missing;
    return el('div', { class: 'banner', 'data-caps-banner': m.join(',') }, U.callout('info', t('caps.title'),
      el('div', null, el('p', null, t('caps.text')), el('ul', { class: 'caps-list small' }, m.map(function (k) { return el('li', { 'data-cap-missing': k }, t('caps.' + k)); })),
        el('p', { class: 'small muted' }, t('caps.todo'))),
      { icon: 'info', actions: [button(t('caps.hide'), { variant: 'quiet', size: 'sm', key: 'caps-hide', onClick: function () { A.capsHidden = true; renderBanner(); } })] }));
  }
  function setLang(l) {
    HC.setLang(l); store('lang', l);
    doc.documentElement.setAttribute('lang', l);
    render();
  }
  function setTheme(th) {
    store('theme', th === 'auto' ? null : th);
    applyTheme();
    render();
    U.announce(t('theme.now', { now: t('theme.' + th) }));
  }
  function applyTheme() {
    var th = store('theme');
    if (th === 'light' || th === 'dark') doc.documentElement.setAttribute('data-theme', th);
    else doc.documentElement.removeAttribute('data-theme');
  }

  // --------------------------------------------------------------- router
  function parseRoute() {
    var h = String(loc.hash || '').replace(/^#/, '');
    var qi = h.indexOf('?'), path = qi >= 0 ? h.slice(0, qi) : h, q = {};
    if (qi >= 0) h.slice(qi + 1).split('&').forEach(function (kv) {
      var p = kv.split('=');
      if (p[0]) { try { q[decodeURIComponent(p[0])] = decodeURIComponent((p[1] || '').replace(/\+/g, ' ')); } catch (e) { /* ignore */ } }
    });
    var seg = path.replace(/^\/+/, '').split('/').map(function (s) { try { return decodeURIComponent(s); } catch (e) { return s; } });
    if (A.signedIn === false) return { name: 'signin', q: q };
    switch (seg[0]) {
      case '': return { name: 'today', q: q };
      case 'machines': return { name: 'machines', q: q };
      case 'machine': return { name: 'machine', id: seg[1] || '', q: q };
      case 'setup': return { name: 'setup', id: seg[1] || '', q: q };
      case 'add': return { name: 'add', kind: seg[1] || '', q: q };
      case 'destinations':
        if (seg[1] === 'new') return { name: 'destNew', q: q };
        if (seg[1] === 'scp') return { name: 'destScp', q: q };
        if (seg[1] === 'edit') return { name: 'destEdit', id: seg[2] || '', q: q };
        return { name: 'destinations', q: q };
      case 'settings': return { name: 'settings', q: q };
      case 'rules': return { name: 'destRules', q: q };
      case 'waves':
        if (!seg[1]) return { name: 'waves', q: q };
        if (seg[1] === 'new') return { name: 'waveNew', q: q };
        return { name: seg[2] === 'edit' ? 'waveEdit' : 'wave', id: seg[1], q: q };
      case 'groups':
        if (!seg[1]) return { name: 'groups', q: q };
        if (seg[1] === 'new') return { name: 'groupNew', q: q };
        return { name: seg[2] === 'edit' ? 'groupEdit' : 'group', id: seg[1], q: q };
      case 'accounts': return { name: 'accounts', q: q };
      case 'me': return { name: 'me', q: q };
      case 'archive': return { name: 'archive', q: q };
      case 'report': return { name: 'report', q: q };
      case 'audit': return { name: 'audit', q: q };
      case 'signin': return { name: 'today', q: q };
      default: return { name: 'notfound', q: q };
    }
  }
  // modelOf: what only an admin can do is no button for another account.
  function modelOf(s) {
    var m = C.model(s);
    if (AC.limited()) m.items.forEach(function (it) { if (it.job && it.job.plan_held_card) it.actions = it.actions.filter(function (a) { return !a.admin; }); });
    return m;
  }
  function go(hash) { if (loc.hash === hash) render(); else loc.hash = hash; }
  function hashWith(path, q) {
    var parts = Object.keys(q).filter(function (k) { return q[k] !== '' && q[k] != null; }).map(function (k) { return enc(k) + '=' + enc(q[k]); });
    return '#' + path + (parts.length ? '?' + parts.join('&') : '');
  }
  function replaceHash(hash) {
    try { root.history.replaceState(null, '', loc.pathname + loc.search + hash); } catch (e) { loc.hash = hash; }
  }
  function machineHref(it) { return it.kind === 'source' ? '#/setup/' + enc(it.id) : '#/machine/' + enc(it.id); }

  function screen(r) {
    if (A.signedIn === false) return signinScreen();
    // Add is for whoever may create jobs (operators read the VMs of the connections in their scope, round 5).
    if (AC.limited() && ADMIN_ONLY.indexOf(r.name) >= 0 && !(r.name === 'add' && AC.can('jobs.create') && feat('connections.inventory.own')) &&
      !(r.name === 'setup' && AC.can('jobs.create') && feat('state.scoped'))) return el('div', { class: 'page' }, AC.notForYou());
    if (r.name === 'waves') return WV.listScreen();
    if (r.name === 'wave') return WV.waveScreen(r);
    if (r.name === 'waveNew') return WV.editScreen(null);
    if (r.name === 'waveEdit') return WV.editScreen(r.id);
    if (r.name === 'groups') return GP.listScreen();
    if (r.name === 'group') return GP.groupScreen(r);
    if (r.name === 'groupNew') return GP.editScreen(null);
    if (r.name === 'groupEdit') return GP.editScreen(r.id);
    if (r.name === 'report') return RP.screen(r);
    if (!A.S && r.name === 'machines' && leanRoute(r) === 'table') return machinesScreen(r);
    if (!A.S && r.name === 'today' && A.summary) return todayScreen();
    if (!A.S) {
      if (A.bootError) return el('div', { class: 'page' }, U.problem(t('conn.bannerTitle'), A.bootError.network ? null : A.bootError.message, t('conn.firstTodo'),
        [button(t('act.retry'), { variant: 'primary', icon: 'refresh', onClick: function () { A.bootError = null; return load(); } }), diagLink({ where: 'boot' })]));
      return el('div', { class: 'page' }, U.skeleton(3, t('load.start')));
    }
    // The lean shell has no free nodes: the pages that show them read them.
    if (A.lean) {
      // Free receivers: only on a machine that waits for one (Today does
      // not list them when the console is lean: at enterprise size there
      // can be thousands; asked of the manager: a count and a page).
      if (r.name === 'today') freeNodes('receiver', 12);
      if (r.name === 'machine') { var wj = (A.jobs || {})[r.id]; if (wj && wj.job && wj.job.vm && !wj.job.receiver) freeNodes('receiver'); }
      if (r.name === 'setup') { freeNodes('agent'); fullNode(r.id); }
      if (r.name === 'add') {
        attachWatch();
        // A command is on show and the page says "Watching for it": the
        // machines not set up yet are read here too, or the one that just
        // enrolled never showed on this page (seen while filming, 2026-12-07).
        if (ADD_WATCHED.indexOf(r.kind) >= 0) { freeNodes('agent'); addWatchAgain(); }
      }
    }
    switch (r.name) {
      case 'today': return todayScreen();
      case 'machines': return machinesScreen(r);
      case 'machine': return detailScreen(r.id);
      case 'setup': return setupScreen(r.id);
      case 'add': return addScreen(r.kind, r);
      case 'destinations': return destinationsScreen();
      case 'destNew': return hciScreen(null);
      case 'destEdit': return hciScreen(r.id);
      case 'destScp': return SC.addScreen(r);
      case 'destRules': return SC.rulesScreen();
      case 'settings': return settingsScreen();
      case 'accounts': return AC.screen();
      case 'me': return AC.meScreen();
      case 'archive': return HS.archiveScreen(r);
      case 'audit': return HS.auditScreen();
      default: return notFoundScreen();
    }
  }
  // Pages an operator or read-only account may not use (the manager says 403).
  // Add and the set-up of a machine are also for whoever may create jobs.
  var ADMIN_ONLY = ['setup', 'add', 'destinations', 'destNew', 'destEdit', 'destScp', 'destRules', 'settings', 'accounts', 'archive', 'audit', 'waveNew', 'waveEdit'];
  // No such page: a small picture, one line, the way back.
  function notFoundScreen() {
    return el('div', { class: 'page page-nf' }, el('div', { class: 'nf', 'data-notfound': '1' },
      el('div', { class: 'nf-art' }, art('lost')),
      el('h1', { class: 'nf-title' }, t('nf.title')), el('p', { class: 'muted' }, t('nf.text')),
      el('div', { class: 'row row-center' }, U.linkButton(t('nav.today'), '#/', { variant: 'primary', icon: 'today' }), U.linkButton(t('nav.machines'), '#/machines', { variant: 'secondary', icon: 'lanes' }))));
  }

  // --------------------------------------------------------- text helpers
  function destLabel(name) {
    if (!name) return '';
    return ownVM(name) ? t('dest.manualShort') : name; // before the state is here, too
  }
  // ownVM: the new VM of this destination is one that a person makes, on any platform: not "on HCI".
  function ownVM(name) {
    var d = name && A.S && (A.S.destinations || []).filter(function (x) { return x.name === name; })[0];
    return name === 'manual' || !!d && d.driver === 'manual';
  }
  // whereLabel: where a machine goes, as its people know it: the SCP pool
  // and tenant when it goes into one (its destination is then only the HCI
  // behind the pool), else its destination.
  function intoPool(j) { return !!(j && j.target && j.target.pool); }
  function whereLabel(j) {
    if (!intoPool(j)) return destLabel(j && j.destination);
    var tg = j.target;
    return (tg.pool_name || tg.pool) + ' · ' + (tg.tenant_name || tg.tenant || t('tg.noTenant'));
  }
  // noNewVm: there is no new VM yet, nor a part of one: nothing is said about it.
  function noNewVm(j) { return !(j.vm && j.vm.name) && !j.receiver && !j.half_made_vm && !(j.passes || []).length; }
  // tw: the text for a machine that goes into SCP when there is one
  // (key + '.scp'): what a person does next is done in SCP, not on HCI.
  function tw(key, j, v) { var x = intoPool(j) ? '.scp' : j && ownVM(j.destination) ? '.own' : ''; return t(x && HC.hasText(key + x) ? key + x : key, v); }
  function metaLine(it) {
    var bits = [];
    if (it.os) bits.push(it.os);
    var p = ((it.src || {}).machine || {}).boot_image ? 'platform.image' : PLATFORM_LABEL[it.platform]; // its own system does not run there: no "Linux agent"
    if (p) bits.push(t(p));
    if (it.kind === 'job') bits.push(t('meta.to', { dest: whereLabel(it.job) }));
    return bits.join(' · ');
  }
  var PLATFORM_LABEL = { linux: 'platform.linux', windows: 'platform.windows', vmware: 'platform.vmware', image: 'platform.file', hyperv: 'platform.hyperv', nutanix: 'platform.nutanix', scp: 'platform.scp' };
  // Which source routes are not yet proven against a real system. The table
  // comes from the manager (/api/state platforms). Every route in it has
  // run on a real system (Hyper-V since the lab runs of 2026-12-10), so
  // without the table nothing is marked.
  var UNTESTED_DEFAULT = {};
  function isUntested(id) {
    var ps = A.S && A.S.platforms;
    if (!ps || !ps.length) return !!UNTESTED_DEFAULT[id];
    for (var i = 0; i < ps.length; i++) if (ps[i].id === id) return ps[i].support === 'untested';
    return false;
  }
  function untestedBadge(id) {
    if (!isUntested(id)) return null;
    var b = U.badge('warn', t('untested.badge'));
    b.setAttribute('data-untested', id);
    return b;
  }
  function untestedNote(id) {
    return isUntested(id) ? el('p', { class: 'quiet-line small untested-note', 'data-untested-note': id }, icon('info'), el('span', null, t('untested.note'))) : null;
  }
  // The platform a connection kind reads.
  function connPlatform(kind) { return { vsphere: 'vmware', hyperv: 'hyperv', nutanix: 'nutanix' }[kind] || kind; }
  // asSentence: a manager's sentence where the console writes whole ones.
  function asSentence(s) { s = String(s || ''); return (/^hcimig/.test(s) ? s : s.charAt(0).toUpperCase() + s.slice(1)) + (HC.lang() === 'th' || !s || /[.:]$/.test(s) ? '' : '.'); }
  function inSentence(s) { s = String(s || ''); return s.charAt(0).toLowerCase() + s.slice(1); }
  // roomWait: the figures of a new VM that is held back until its
  // destination has room (create.go RoomWait), only while the manager says so.
  function roomWait(j) { return j && j.state === 'new' && j.room_wait && /^waits for room/.test(j.detail || '') ? j.room_wait : null; }
  function roomStory(j, w) {
    var amount = function (n) { return w.kind === 'cpu' ? t('room.cpus', { n: n || 0 }) : C.size(n); };
    var out = [t('room.' + w.kind, { need: amount(w.need), free: amount(w.free), store: w.datastore || '', dest: destLabel(j.destination) })];
    if (w.reserved_vms) out.push(t('room.reserved', { n: w.reserved_vms, size: amount(w.reserved) }));
    if (w.ahead_vms) out.push(t('room.ahead', { n: w.ahead_vms, size: amount(w.ahead) }));
    if (w.kind === 'disk') out.push(t('room.worst'));
    return out.join(' ');
  }
  function statusLabel(it) {
    if (it.status === 'vm-starting' && roomWait(it.job)) return t('room.status');
    var j = it.job, k = it.claimed ? claimKey(it, 'status.claimed') : it.status === 'src-down' || it.status === 'src-elsewhere' ? 'status.' + it.status : it.retrying ? 'status.retrying' : it.planAt ? 'status.planned' : '';
    var s = k ? t(k) : it.status === 'done' && j ? C.doneWord(j.not_adapted, j.scp && j.scp.state === 'done', ownVM(j.destination)) : C.statusWord(waitsAs(it) || it.status, j);
    // Cut over: what the check after it says, in the same words everywhere.
    var c = it.status === 'done' && j && j.check;
    return c ? t('check.status', { status: s, check: t('check.short.' + checkState(c)) }) : s;
  }
  // waitsAs: what a machine in the state "failed" is in truth, by the end of
  // its key (status.*, needs.*): its cutover, or its first copy, waits for a
  // person, or a person went back after it. '': it stopped.
  function waitsAs(it) {
    var j = it.job;
    if (it.status !== 'failed' || it.retrying || !j) return '';
    if (C.wentBack(j)) return 'wentBack';
    if (j.source_hold || j.hook_hold) return j.source_hold && j.source_hold.why === 'services' ? 'cutWaits' : 'waits';
    return C.clockAsk(j) ? 'clock' : '';
  }
  function checkState(c) { return c.state === 'look' || c.state === 'checked' || c.state === 'off' ? c.state : 'pending'; }
  // setBackStory: a silent source that a machine asks to sign in as, with what
  // the source had before a later copy.
  function setBackStory(s, n, now) {
    if (!n.set_back) return;
    s.title = t('story.setBack.title');
    s.body = t(n.set_back.before ? 'story.setBack.body' : 'story.setBack.bodyEarlier', { src: n.name, when: C.when(n.set_back.before, now) });
    s.todo = t('story.setBack.todo');
  }
  // claimKey: the words for a claimed new VM: two machines, or the one VM
  // with another address.
  function claimKey(it, k) { return it.claimedSilent ? k.replace('claimed', 'claimedSilent') : k; }
  // checkLine: the check after the cutover on the machine's page: one line
  // (checked, not checked yet, left off, needs a look with the sentence why), and
  // behind a fold what each statement rests on, as the manager wrote it.
  // said: the story above already carries the state and its reason.
  function checkLine(it, said) {
    var j = it.job, c = j && j.state === 'done' && j.check;
    if (!c) return null;
    var st = checkState(c), tone = { checked: 'ok', done: 'neutral', look: 'warn', unknown: 'neutral' };
    // What a person has looked at (checkword.go) no longer asks for it.
    var p = c.person, seen = function (r) { return r.state === 'look' && p && (st === 'checked' || (p.rows || []).indexOf(r.key) >= 0); };
    var rows = (c.rows || []).map(function (r) {
      // What the row does not name: "+12", "198.51.100.0/24 (23)", "the 23 machines of …"; of web sites those after five.
      var more = /\+\d|\/\d+ \(|machines of \d/.test(r.text), all = !more && r.key !== 'websites' ? null : r.key === 'users' && j.users ? usersMissing : r.key === 'calls' && j.calls ? callsMissing : r.key === 'websites' && sitesSaid(j).length > 5 ? sitesMissing : null;
      return el('li', { 'data-check-row': r.key, 'data-check-row-state': r.state }, el('strong', null, t('check.row.' + r.key)), ' ',
        seen(r) ? U.badge('neutral', t('check.rowState.seen')) : U.badge(tone[r.state] || 'neutral', t('check.rowState.' + (r.state === 'unknown' && (r.key === 'users' || r.key === 'calls' || r.key === 'websites' && sitesSaid(j, true).length || r.key === 'desk' && /^not seen/.test(r.text)) ? 'part' : tone[r.state] ? r.state : 'unknown'))), ' ', el('span', { class: 'server-text' }, C.inBoth(r, 'text')),
        all ? ' ' : null, all ? button(t('users.all'), { variant: 'quiet', size: 'sm', key: r.key + '-' + j.id, onClick: function () { return all(it); } }) : null);
    });
    return el('div', { class: 'stack', 'data-check': st },
      said ? null : el('p', { class: 'plan-note' + (st === 'look' ? ' tone-warn' : '') }, icon({ checked: 'check', look: 'alert', off: 'power' }[st] || 'clock'),
        el('span', null, el('strong', null, t('check.' + st)), c.why ? ': ' : '', c.why ? el('span', { class: 'server-text' }, C.inBoth(c, 'why')) : null,
          st === 'pending' && c.told !== 'pending' ? (/[.!?]$/.test(c.why || '') ? ' ' : STOP()) + t('check.pending.note') : '')), // told: it takes longer than it should
      p ? el('p', { class: 'small', 'data-check-person': p.by || '' }, t((p.left || []).length ? 'check.personStart' : p.by ? 'check.person' : 'check.personNobody', { by: p.by, when: C.when(p.at, Date.now()) }), p.note ? ' ' : '', p.note ? el('span', { class: 'server-text' }, p.note) : null) : null,
      rows.length ? fold('check-' + j.id, t('check.rows.title'), el('ul', { class: 'small stack', 'data-check-rows': String(rows.length) }, rows), 'fold-quiet') : null);
  }
  // noStartStory: a new VM that does not start (nostart.go): hcimig looks why, or what its disks say.
  function noStartStory(s, l) {
    if (!l || l.end === 'up') return;
    s.title = t(l.state === 'over' ? 'ns.title' : 'ns.run.title');
    s.body = asSentence(C.managerText(l.detail)); s.server = s.todo = null; s.checkSaid = true;
    if (l.state !== 'over') return;
    var f = l.end === 'looked' && (l.found || [])[0];
    s.serverLabel = t(f ? 'ns.found' : 'ns.cannot');
    s.server = C.managerText(f ? f.text : l.why);
    s.todo = f ? f.do && asSentence(C.managerText(f.do)) : l.end === 'gone' ? null : t('ns.cannot.todo');
  }
  // noStartPart: what belongs to it on the machine's page: the way to end it, what else was
  // found, and the last lines of the system's log.
  function noStartPart(it) {
    var j = it.job, l = C.noStart(j);
    if (!l) return null;
    if (l.end === 'up') return el('p', { class: 'quiet-line small', 'data-no-start': 'up' }, icon('info'), el('span', null, asSentence(C.managerText(l.detail))));
    if (l.state !== 'over') return el('div', { class: 'stack', 'data-no-start': l.state }, l.hand ? jobIso(j) : null,
      AC.canAct() && l.state !== 'back' && l.state !== 'off' ? el('div', { class: 'row' }, button(t('act.seeWhyEnd'), { variant: 'secondary', size: 'sm', key: 'see-why-end-' + j.id, disabled: isOffline(), onClick: function () { return perform(it, { id: 'see-why-end' }); } })) : null);
    var back = C.wentBack(j), rest = (l.found || []).slice(back ? 0 : 1);
    if (back && !rest.length) return null;
    return el('div', { class: 'stack', 'data-no-start': l.end },
      rest.length ? el('p', { class: 'small' }, el('strong', null, t(back ? 'ns.was' : 'ns.also'))) : null,
      rest.length ? el('ul', { class: 'small dialog-list', 'data-no-start-found': String(rest.length) }, rest.map(function (f) {
        return el('li', { 'data-found': f.code }, el('span', { class: 'server-text' }, asSentence(C.managerText(f.text))), f.do ? [' ', el('span', { class: 'muted' }, t('common.whatToDo') + ' ' + asSentence(C.managerText(f.do)))] : null);
      })) : null,
      l.log ? fold('no-start-' + j.id, t('ns.log', { from: l.log_from }), U.copyBox(l.log, { cls: 'log' }), 'fold-quiet') : null);
  }
  // sitesMissing: all web sites of the source of which something is to be said (websites.go).
  // worse: only those that worked before the cutover.
  function sitesSaid(j, worse) { return ((j.web_look || {}).sites || []).filter(function (s) { return s.say && !(worse && siteBroken(s)); }); }
  function siteBroken(s) { return s.was.status >= 500; }
  function sitesMissing(it) {
    var part = function (broken) {
      var l = sitesSaid(it.job).filter(function (s) { return siteBroken(s) === broken; });
      return l.length ? el('ul', { class: 'dialog-list', 'data-sites': broken ? 'broken' : 'missing' }, l.map(function (s) { return el('li', null, C.managerText(s.say)); })) : null;
    };
    var now = part(false), old = part(true);
    U.dialog({ title: t('web.title', { name: it.name }), intro: t(now ? 'web.intro' : 'web.none'), body: el('div', { class: 'stack' }, now, old ? el('strong', null, t('web.broken')) : null, old), confirm: false, cls: 'dialog-wide' });
  }
  // usersMissing: who used the source and has not come back to the new VM (users.go), all
  // of them: by network, and the machines that miss the same ports together.
  function usersMissing(it) {
    return api('/api/jobs/' + enc(it.job.id) + '/used-by').then(function (r) {
      netsDialog(it, 'users', (r.missing || []).map(function (u) {
        var ports = (u.ports || []).join(', ');
        return { net: u.network, head: function (n) { return t(ports ? 'users.netPorts' : 'users.net', { net: u.network, n: n, ports: ports }); }, key: ports, say: u.name ? t('users.of', u) : u.addr };
      }));
    });
  }
  // callsMissing: whom the source connected to regularly and the new VM does not reach
  // (calls.go), all of them: by network, port and program.
  function callsMissing(it) {
    return api('/api/jobs/' + enc(it.job.id) + '/calls').then(function (r) {
      netsDialog(it, 'calls', (r.calls || []).filter(function (c) { return c.missing; }).map(function (c) {
        var port = c.port || '32768+', more = [c.silent ? t('calls.silent') : '', c.now ? t('calls.now', { addr: c.now }) : ''].filter(Boolean).join(', ');
        return { net: c.network, head: function (n) { return t(c.by ? 'calls.netBy' : 'calls.net', { net: c.network, n: n, port: port, by: c.by }); }, key: port + ' ' + (c.by || ''), say: (c.name ? t('users.of', c) : c.addr) + (more ? ': ' + more : '') };
      }));
    });
  }
  // netsDialog lists machines, those of a network with the same key together.
  function netsDialog(it, words, list) {
    var sets = {};
    list.forEach(function (x) { var k = x.net + ' ' + x.key; (sets[k] = sets[k] || { net: x.net, head: x.head, list: [] }).list.push(x.say); });
    var rows = Object.keys(sets).map(function (k) { return sets[k]; }).sort(function (a, b) { return b.list.length - a.list.length; }).map(function (s) {
      return el('li', { 'data-net': s.net }, el('strong', null, s.head(s.list.length)), ' ', s.list.join(', '));
    });
    U.dialog({ title: t(words + '.title', { name: it.name }), intro: t(words + (rows.length ? '.intro' : '.none')), body: rows.length ? el('ul', { class: 'dialog-list' }, rows) : null, confirm: false, cls: 'dialog-wide' });
  }
  function progressText(it, eta) {
    var p = it.job.progress;
    if (offFirst(it.job)) return t('prog.sourceOff');
    if (p && p.phase === 'opening' && p.opening) return t('prog.opening', { what: C.managerText(p.opening) });
    if (!p || !p.total_size) return t(it.job.from_copy ? 'prog.finalizing' : (C.standsStill(it.job) || {}).line_down ? 'prog.lineDown' : 'prog.starting');
    if (p.phase === 'finalizing') return t('prog.finalizing');
    var kind = it.status === 'cutting-over' ? 'prog.kind.final' : it.stage.okPass ? 'prog.kind.changes' : 'prog.kind.first';
    var base = t('prog.line', { kind: t(kind), done: C.size(p.total_done), total: C.size(p.total_size) });
    if (isOffline()) return t('prog.lastKnown', { line: base, time: C.clock(A.lastOK) });
    // All is read: what is left is the new VM's, and "standing still" would be wrong.
    if (p.phase === 'syncing' && p.total_done >= p.total_size && !C.standsStill(it.job)) {
      var left = (((it.rcv || {}).status || {}).blank || {}).left;
      return t(left > 0 ? 'prog.newDisks' : 'prog.last', { kind: t(kind), left: C.size(left || 0) });
    }
    // What the copy of a silent source does is not known: it goes on where only the way to the manager is down.
    if (eta.stalled && it.src && !it.src.online) return t('prog.lastKnown', { line: base, time: C.clock(it.src.last_seen) });
    if (eta.stalled) return t('prog.stalled', { line: base, for: C.duration(eta.stalled) });
    if (eta.left != null) return t('prog.withEta', { line: base, left: C.duration(eta.left) });
    return base;
  }
  function etaOf(it) {
    var now = Date.now(), e = A.rates.eta(it.id, it.job.progress, now, it.job.left_s), h = C.standsStill(it.job);
    // One that stands still has no speed and no time left, also on a page that was opened a moment ago.
    if (h) { e.bps = 0; e.left = null; e.stalled = h.source_at && !C.isZeroTime(h.source_at) ? Math.max(60, Math.floor((now - Date.parse(h.source_at)) / 1000)) : e.stalled || 60; }
    return e;
  }

  // stillStory: a copy that stands still says so instead of what else stands there: that the source
  // stays in use and this page can be closed is not known then. (A source that is silent has its own
  // story: src-offline.)
  function stillStory(s, it, h) {
    if (!h) return;
    var final = it.status === 'cutting-over', v = { name: (it.src || {}).name || it.name, dest: destLabel(it.job.destination), time: h.source_at && !C.isZeroTime(h.source_at) ? C.clock(h.source_at) : '' };
    s.still = h.session_over ? 'over' : 'on';
    s.title = t(final ? 'still.final' : 'still.title');
    if (h.line_down) { // its source goes on trying, and that is all that is wrong
      v.addr = h.line_to || (it.rcv || {}).name || '';
      v.time = C.clock(h.line_down);
      s.body = t('still.line', v);
      s.todo = t('still.line.todo', v);
      return;
    }
    if (h.session_over) {
      s.body = t('heard.over');
      if (h.session_error) s.server = C.managerText(h.session_error);
      return;
    }
    s.body = t(v.time ? 'still.since' : 'still.never', v);
    s.todo = t(h.stop ? 'heard.stop' : 'still.todo', v);
  }

  // nextCopy: the time of the next copy, '' where none is known, or where it waits for something: that is said below.
  function nextCopy(j) { return C.ms(j.next_sync) > Date.now() - 60000 && (!j.queued_at || C.isZeroTime(j.queued_at)) ? C.clock(j.next_sync) : ''; }
  // planHeldBody: which plan will not start: the machine's own, with its time,
  // or that of its application group.
  // STOP: between two sentences put together here. Thai has no full stop.
  function STOP() { return HC.lang() === 'th' ? ' ' : '. '; }
  // sentences: one after the other. One that ends with a name and no full stop gets it where another follows.
  function sentences(l) { return l.filter(Boolean).reduce(function (a, x) { return a + (/[.!?]$/.test(a) ? ' ' : STOP()) + x; }); }
  function planHeldTitle(j) { return j.plan_held_card ? t('story.planHeld.titleCard', { name: j.plan_held_card }) : t('story.planHeld.title'); }
  function planHeldBody(j, now) {
    return C.planned(j) ? t(j.plan_held_card ? 'story.planHeld.bodyCard' : 'story.planHeld.body', { at: planWhen(C.planned(j), now) }) : t('story.planHeld.group', { group: j.app_group || '' });
  }

  // What a card or the detail page says about an item: title, body and the
  // "what to do" line. Server text (job detail) is kept as the server sends it.
  function story(it) {
    var j = it.job || {}, now = Date.now(), lp = j.passes ? C.lastOkCopy(j) : null, s = { server: null, todo: null };
    var src = it.src ? it.src.name : '', rcv = it.rcv ? it.rcv.name : '';
    if (it.claimed) {
      var cl = j.claimed || {};
      s.title = t(claimKey(it, 'story.claimed.title'));
      s.body = t(claimKey(it, 'story.claimed.body'), { from: it.claimedSilent ? C.claimAddr(cl) : cl.from || '?', name: cl.name || '?', when: C.when(cl.at, now), was: (it.rcv && it.rcv.remote) || '?' });
      s.todo = t(claimKey(it, it.manual ? 'story.claimed.todoManual' : 'story.claimed.todo'), { from: C.claimAddr(cl) });
      return s;
    }
    switch (it.status) {
      case 'setup':
        s.title = t('story.setup.title');
        s.body = t('story.setup.body', { disks: tn('common.disks', it.disks, { n: it.disks }), size: C.size(it.size) });
        break;
      case 'src-offline-idle':
        s.title = t('story.idleOff.title');
        s.body = t('story.idleOff.body', { ago: C.ago(it.node.last_seen, now) });
        s.todo = srcOffTodo(it) + ' ' + t('story.idleOff.todo');
        setBackStory(s, it.node, now);
        break;
      case 'create-vm':
        s.title = t('story.create.title');
        s.body = it.manual ? t('story.create.manual') : t('story.create.auto', { dest: destLabel(j.destination) });
        break;
      case 'waiting-vm':
        s.title = t('story.waiting.title');
        s.body = t('story.waiting.body');
        s.iso = true;
        s.todo = A.M.free.some(function (n) { return n.online; }) ? t('story.waiting.pick') : t('story.waiting.none');
        break;
      case 'vm-starting':
        s.title = t('story.starting.title');
        s.body = t('story.starting.body', { dest: destLabel(j.destination) });
        // How long that takes is what this manager measured on its own new
        // VMs, when it has measured any; a VM that takes much longer than
        // the longest of them (and than five minutes) gets a hint.
        var ri = (A.S && A.S.report_in) || {}, since = C.ms(j.provisioned_at);
        if (ri.of > 0) s.body += ' ' + t(ri.of === 1 ? 'story.starting.typical1' : 'story.starting.typical', { n: ri.of, time: C.duration(ri.typical_seconds) });
        if (C.lateStart(A.S, j, now)) {
          var sd = (A.S.destinations || []).filter(function (d) { return d.name === j.destination; })[0], choose = sd && sd.driver === 'hci' && !(sd.params || {}).copy_network;
          s.todo = t('story.starting.late', { time: C.duration((now - since) / 1000) }) + (!choose && tenantNets(j) || (canRestart(it) ? ' ' + t('story.starting.restart') : '')
            + (choose ? ' ' + t('story.starting.net', { dest: sd.name }) : ''));
        }
        // Save and start, or a person's order: the manager is creating the VM.
        if (j.state === 'new') {
          var up = j.image_up;
          s.title = t('story.creating.title');
          s.body = t(!up ? 'story.creating.body' : up.percent >= 100 ? 'story.image.ready' : up.percent ? 'story.image.sent' : 'story.image.up', { dest: destLabel(j.destination), n: up ? up.percent : 0 });
          // It waits for the platform, or for its place in the line: the manager says for what.
          if (/^waits (until|for its new VM) /.test(j.detail || '')) s.body = asSentence(C.toReader(j.detail));
        }
        if (j.auto_start) s.extra = t('story.autoFirst');
        var rw = roomWait(j);
        if (rw) { s.title = t('room.title.' + rw.kind); s.body = roomStory(j, rw); s.extra = null; s.todo = t('room.todo.' + rw.kind); }
        break;
      case 'ready':
        s.title = t('story.ready.title');
        s.body = t('story.ready.body');
        break;
      case 'scheduled-first':
        s.title = t('story.schedFirst.title');
        s.body = t('story.schedFirst.body', { time: C.when(j.next_sync, now) });
        break;
      case 'queued':
        s.title = t('story.queued.title');
        var q = waitsFor(j, it);
        if (q.kind === 'hours') {
          // The time that a person gave its first copy, or one at which copies may run again. Else the
          // manager says it: no such time is left, or something else keeps the copy by now.
          var by = j.speed_now, begins = C.afterHours(j), own = begins && C.startsAt(j) === C.ms(j.queue_until);
          if (own || begins && by && by.do === 'none' && by.until) {
            var hv = { time: own ? begins : C.soon(by.until, now), at: begins, who: own ? '' : HC.times.whoNow(by) };
            s.title = t(own ? 'story.start.title' : 'story.hours.title', hv);
            s.body = t(own ? 'story.start.body' : (lastPaused(j) ? 'story.hours.paused' : 'story.hours.body') + (by.ahead ? 'Ahead' : ''), hv);
          } else s.body = C.toReader(j.detail);
          break;
        }
        s.body = q.kind === 'cluster' ? t('story.queued.cluster', { name: q.of || '?', n: hostTakes(it) })
          : t(lastPaused(j) ? 'story.queued.paused' : q.of ? 'story.queued.body' : 'story.queued.for', { name: q.of, what: q.what });
        if (q.kind === 'host') s.extra = queueRule(it); // on its page, not on the start page's tile
        break;
      case 'copying-first': case 'copying': case 'cutting-over':
        s.title = t('story.' + it.status + '.title');
        s.body = t(j.from_copy ? 'story.cutting.fromCopy' : it.status === 'cutting-over' ? (offFirst(j) ? 'story.cutting.offFirst' : 'story.cutting.body') : it.job && it.job.then_cutover ? 'story.catchUp.body' : 'story.copying.body');
        // Its hours: it all but stands still on purpose (manager/copyhours.go).
        if (C.waitsHours(j)) { s.still = 'hours'; s.title = t('still.hours'); s.body = HC.times.nowLines(j.speed_now)[0]; }
        stillStory(s, it, C.standsStill(j));
        // Its part of the cutover is over: it waits for the rest of its
        // application group, and is started in its turn.
        if (j.group_wait) { s.title = t('ag.story.waitTitle'); s.body = t('ag.story.waitBody', { group: j.app_group || '' }); }
        break;
      case 'synced':
        // A notice below refuses the cutover until a person has decided: then nothing here says "ready".
        var open = s.open = C.toDecide(j);
        s.title = t(open ? 'story.synced.open' : 'story.synced.title');
        s.body = (j.interval_min > 0
          ? t(nextCopy(j) ? 'story.synced.sched' : 'story.synced.every', { time: lp ? C.clock(lp.start) : '—', every: inSentence(C.intervalText(j.interval_min)), next: nextCopy(j) })
          : t('story.synced.manual', { time: lp ? C.clock(lp.start) : '—' })) + (open ? '' : ' ' + t(j.interval_min > 0 ? 'story.synced.cut' : 'story.synced.cutOr'));
        if (lp && lp.seconds) s.extra = t('story.synced.last', { changed: C.size(lp.changed), took: C.duration(lp.seconds) });
        if (it.planAt) { s.body = planNote(j, now); s.extra = null; s.planSaid = true; }
        if (C.cutOrdered(j)) { s.body = t('cut.ordered', { at: planTime(C.cutOrdered(j)) }); s.extra = null; }
        break;
      case 'plan-held':
        s.title = planHeldTitle(j);
        s.body = planHeldBody(j, now);
        s.server = C.managerText(j.plan_held);
        s.todo = !j.plan_held_card ? t('story.planHeld.todo') : AC.limited() ? t('story.planHeld.admin') : null;
        break;
      case 'src-down':
        // A cutover that did not happen, and its source is still off: the
        // manager's line says why, and it goes away once the source runs.
        var dn = j.source_down || {};
        s.title = t(dn.unsure ? 'story.srcDown.titleUnsure' : dn.net ? 'story.srcDown.titleNet' : 'story.srcDown.title');
        s.body = t('story.srcDown.body');
        s.server = C.managerText(j.detail) || null;
        s.todo = t(dn.wait ? 'story.srcDown.todoWait' : dn.net ? 'story.srcDown.todoNet' : 'story.srcDown.todo');
        break;
      case 'src-elsewhere':
        var se = j.source_elsewhere;
        s.title = t('story.srcElse.title');
        s.body = t('story.srcElse.body', { was: se.was || '?', from: C.bothAddrs(se), when: C.when(se.at, now) });
        s.todo = t('story.srcElse.todo');
        break;
      case 'failed':
        if (C.wentBack(j)) {
          // A person went back after the cutover: how the new VM is now, what became of the source (in the
          // manager's words, with a computer account that may not fit any more), and what is left to do.
          var bk = j.back, src = bk.source || '', acct = /(The new VM may have changed the password|If the source is a member of a domain,)[^]*$/.exec(j.detail || '');
          s.title = t('back.done.title');
          s.body = t('back.done.body') + (j.vm ? ' ' + t('back.done.vm.' + (bk.reimaged ? 'image' : /was powered off/.test(bk.vm || '') ? 'off' : 'look')) : '');
          s.serverLabel = t('back.done.source');
          s.server = asSentence(C.managerText(src + (acct ? '. ' + acct[0] : ''))) || null;
          s.todo = (bk.left_off || /application answers|disk image file/.test(src) ? '' : t(bk.by_hand ? 'back.done.todoHand' : 'back.done.todo') + ' ') + t(bk.reimaged ? 'back.done.againNow' : 'back.done.again');
          break;
        }
        if (retryPending(j) && j.failed_step === 'source.space') {
          // The source datastore is short of free space: the copy waits
          // for room and is tried again by itself, hours apart.
          s.title = t('story.retrySpace.title');
          s.body = retryText(j);
          s.server = waitSaid(j);
          s.todo = t('story.retrySpace.todo');
          break;
        }
        var why = waitOf(j);
        if (why && j.retry_why === 'away' && it.src && it.src.online) {
          // It reports in again: its copy goes on within half a minute (awayGrace, manager/away.go).
          s.title = t('story.retryBack.title');
          s.body = t('story.retryBack.body');
          break;
        }
        if (why) {
          // Another program (a backup, as a rule) is at work on the source, or
          // Hyper-V itself merges the files of a removed checkpoint: the
          // copy, or the cutover, waits for it. Or the snapshot it was
          // read from went away: the source is opened anew. Or its SCP does not
          // answer, for which no copy is given up. Or the source's
          // record of its writes failed during a final copy. Or the VM is on
          // another Hyper-V host now, and is looked for there. Or it is a PC
          // that is asleep or switched off: no time to name for that.
          s.title = t(why + '.title');
          s.body = j.retry_why === 'away' ? t('story.srcOff.body', { src: src || it.name, ago: C.ago(it.src ? it.src.last_seen : 0, now) }) : retryText(j);
          s.server = why === 'story.retryMerge' ? null : waitSaid(j); // Hyper-V's merge: the title says it all
          s.todo = t(why + '.todo');
          if (why === 'story.retryHeld' && AC.isAdmin() && !TM.keepsFree(it.src && it.src.connection)) {
            s.quiet = U.tf('story.retryHeld.hours', { link: el('a', { href: '#/settings?g=copy', key: 'held-hours', on: { click: function () { (A.folds = A.folds || {}).times = true; } } }, t('story.retryHeld.hoursLink')) });
          }
          break;
        }
        if (retryPending(j)) {
          // A network failure the manager retries by itself: say when, not "something went wrong".
          var often = C.breaksOff(j);
          s.title = t(often ? 'story.notThrough.title' : 'story.retry.title');
          s.body = retryText(j);
          // More than a lost connection is known (its reader was killed): in the manager's words. And
          // what it broke off with, once it is tried every hour: somebody looks for it then.
          if (often) s.server = waitSaid(j);
          else if (j.detail && !/^connection lost/.test(j.detail)) s.server = C.managerText(j.detail);
          // "Direct only", and the port does not answer: a port that was never opened does not open by waiting.
          var broke = (C.lastPass(j) || {}).error || '', shut = !s.server && /no relay is allowed for this job/.test(broke);
          if (shut) s.server = C.managerText(broke);
          s.todo = t(often ? C.tellsWhat(j.detail) ? 'story.notThrough.todoSaid' : 'story.notThrough.todo' : shut ? 'story.retry.todoShut' : 'story.retry.todo');
          break;
        }
        var so = C.ranAgain(j);
        if (so) {
          // Whatever else the cutover waits for: the final copy misses what
          // was written since, and "shut it down and start" would lose it.
          s.title = t('story.hold.titleRan');
          s.body = t(so.net ? 'story.hold.ranNet' : 'story.hold.ran', { src: src || it.name, at: C.clock(so.since || so.seen) });
          s.todo = t(it.actions.some(function (a) { return a.id === 'cutover'; }) ? 'story.hold.todoRanDirect' : 'story.hold.todoRan') + (C.isDC(j) ? '' : ' ' + t('story.hold.todoRanOld'));
          break;
        }
        if (j.hook_hold) {
          // The cutover hook before the start did not agree: the new VM
          // is ready and was not started.
          var hh = j.hook_hold;
          s.title = t('story.hookhold.title');
          // What the cutover's order left the source in while it waits.
          var hsrc = srcSaid(it, { off: 'off', 'net-off': 'net-off', 'was-off': 'was-off' }[hh.source]);
          s.body = hh.why === 'silent' ? t('story.hookhold.silent', { where: hh.where || '', answer: hh.answer || '', src: hsrc }) : t('story.hookhold.refused', { where: hh.where || '', status: hh.status || 0, answer: hh.answer ? ': ' + hh.answer : '', src: hsrc });
          s.todo = t('story.hookhold.todo');
          break;
        }
        if (j.source_hold && j.source_hold.why === 'address') {
          // The final copy is complete; nothing was switched or started,
          // because an address of the source answers on the new VM's
          // network. Who answers is said, and whether it is the source.
          var ha = j.source_hold.addrs || [], own = ha.length > 0 && ha.every(function (x) { return x.source; }), maybe = !own && ha.some(function (x) { return x.outside; }), took = tookOver(j);
          if (took && !j.source_hold.looking) {
            s.title = t('story.addr.titleTaken');
            s.body = t('story.addr.taken', { who: took.by || t('story.addr.someone'), ip: took.ip, src: src || it.name }) + ' ' + srcSaid(it);
            s.todo = t('story.addr.todoTaken') + ' ' + t(j.source_hold.cards_off ? 'story.addr.takenCards' : 'story.addr.takenOther');
            break;
          }
          // The new VM's own new address is in use, or other settings were chosen since: only another try sets them.
          var again = t(C.onceMore(j).label).replace(/…$/, ''), news = !own && ha.some(function (x) { return (j.addresses || []).some(function (c) { return (c.address || '').split('/')[0] === x.ip; }); });
          if (j.source_hold.later) { s.title = t('story.addr.titleLater'); s.body = t('story.addr.later'); s.todo = t('story.addr.todoLater', { again: again }); break; }
          if (news && !j.source_hold.looking) {
            s.title = t('story.addr.titleNew');
            s.body = t('story.addr.new', { who: ha.map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', ') }) + ' ' + srcSaid(it);
            s.todo = t('story.addr.todoNew', { again: again });
            break;
          }
          s.title = t('story.addr.title');
          s.body = t(own ? 'story.addr.own' : maybe ? 'story.addr.maybe' : 'story.addr.other', { src: src || it.name, who: ha.map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', ') }) + (ha.some(function (x) { return x.lease === 'same'; }) ? ' ' + t('story.addr.same') : '') + ' ' + srcSaid(it);
          // The final copy is made and the source still runs: the one moment for a licence that has to be released there.
          var lic = ((j.guest_roles || {}).roles || []).filter(function (r) { return r.kind === 'licence-service' && !(r.hosts || []).length; }).map(function (r) { return r.name; }).join(', ');
          s.todo = j.source_hold.looking ? t('story.addr.looking') : t(maybe ? 'story.addr.todoMaybe' : !own ? 'story.addr.todoOther' : lic ? 'story.addr.todoOwnLic' : 'story.addr.todoOwn', { what: lic, src: src || it.name });
          break;
        }
        if (j.source_hold && j.source_hold.why === 'adapt') {
          // Nothing was switched or started: the adaptation says that the
          // copied system does not start there, cannot tell, would not see all
          // its disks, or needs what was on one that is new and empty.
          var sees = j.source_hold.starts === 'disks', lacks = j.source_hold.starts === 'empty';
          s.title = t(j.source_hold.starts === 'no' ? 'story.adapt.no' : sees ? 'story.adapt.disks' : lacks ? 'story.adapt.empty' : 'story.adapt.unknown');
          s.body = (lacks ? '' : t('story.adapt.body', { why: C.managerText(j.source_hold.reason) || '-' }) + ' ') + srcSaid(it);
          var redo = t(C.onceMore(j).label).replace(/…$/, '');
          if (j.source_hold.later) { s.title = t('story.addr.titleLater'); s.body = t('story.addr.later'); s.todo = t('story.addr.todoLater', { again: redo }); break; }
          s.todo = lacks ? t('story.adapt.todoEmpty', { button: tn('newdisk.copy', ((j.empty_hold || {}).disks || []).length || 1), again: redo }) : t(sees ? 'story.adapt.todoDisks' : 'story.adapt.todo', { again: redo });
          break;
        }
        if (j.source_hold) {
          // The cutover is done up to the last step: the new VM is ready
          // and was not started, because the source is not confirmed off.
          // What is known of the source since is said with it, and whether
          // the cutover goes on by itself.
          var sh = j.source_hold, hn = sh.after === 'disconnect', runs = C.runsNoNet(j), who = { src: src || it.name };
          // What its agent starts again, and when, if it does not hear hcimig.
          var back = sh.services_back ? t(Date.parse(sh.services_back) < Date.now() ? 'story.hold.svcPast' : 'story.hold.svcBack', { names: sh.why === 'services' ? '' : ' (' + (sh.services || []).join(', ') + ')', at: C.clock(sh.services_back) }) : '';
          if (sh.why === 'services') {
            s.title = t('story.hold.titleSvc');
            s.body = t('story.hold.svc', { src: who.src, names: (sh.services || []).join(', ') }) + ' ' + (sh.reason ? t('story.hold.svcSays', { why: sh.reason }) + ' ' : '') + back;
            s.todo = C.keepsDC(j) ? t('story.hold.todoSvcDC') : t('story.hold.autoSvc') + ' ' + t('story.hold.todoSvc');
            break;
          }
          if (sh.too_late) {
            s.title = t('story.hold.titleLate');
            s.body = t('story.hold.late', { src: who.src, off: C.clock(sh.too_late.off), worked: C.duration(sh.too_late.seconds) });
            s.todo = t(runs ? 'story.hold.todoLateRuns' : 'story.hold.todoLate');
            break;
          }
          s.title = t(runs ? 'story.hold.titleRuns' : hn ? 'story.hold.titleNet' : 'story.hold.title');
          s.body = t(runs ? 'story.hold.runs' : sh.why === 'failed' ? (hn ? 'story.hold.failedNet' : 'story.hold.failed') : sh.why === 'answers' ? (sh.quiet_since ? 'story.hold.went' : 'story.hold.answers') + (hn ? 'Net' : '') : sh.untaken ? 'story.hold.untaken' : hn ? 'story.hold.silentNet' : 'story.hold.silent', who);
          if (sh.answers && !sh.quiet_since) s.body += ' ' + t('story.hold.seen', { time: C.clock(sh.answers.at), addr: sh.answers.addr, port: sh.answers.port });
          if (back) s.body += ' ' + back;
          // It goes on by itself where the source is watched: then the button is for one who has seen it.
          var goes = sh.quiet_since && sh.starts_at, off = t(hn ? 'hold.offNet' : 'hold.off'), press = { off: off, button: t(runs ? 'hold.connect' : 'hold.start').replace(/…$/, '') };
          s.todo = goes ? t('story.hold.quiet', { since: C.clock(sh.quiet_since), at: C.clock(sh.starts_at) }) : t((sh.why === 'answers' ? 'story.hold.on' : 'story.hold.look') + (hn ? 'Net' : '')); // one that answers is on: nothing to check
          if (!goes && (sh.again && !sh.untaken || sh.watched)) { goes = true; s.todo += ' ' + t(runs ? 'story.hold.autoRuns' : 'story.hold.auto', { off: off }); }
          s.todo += ' ' + t(goes ? 'story.hold.sooner' : 'story.hold.then', press);
          if (runs && j.vm_cards_off.error) s.server = C.managerText(j.detail) || null;
          break;
        }
        var hc = C.clockAsk(j);
        if (hc) {
          // Nothing broke and nothing was begun. Both times are said: the
          // clock that is wrong may be the one here.
          var off = (C.ms(hc.host_time) - C.ms(hc.our_time)) / 1000;
          s.title = t('story.clock.title');
          s.body = t(off < 0 ? 'story.clock.behind' : 'story.clock.ahead', { host: hc.host, off: C.duration(Math.abs(off)), at: C.localTimes(hc.host_time), own: C.localTimes(hc.our_time) }) + ' ' + t('story.clock.body');
          s.todo = t('story.clock.todo');
          break;
        }
        if (j.failed_step === 'source.moment' && j.one_moment) {
          // Nothing broke: the machine wrote faster than it could be read,
          // so its final copy did not come to one moment and was not used.
          s.title = t('story.mixed.title');
          s.body = t('story.mixed.body', { src: src || it.name });
          s.server = C.managerText(j.one_moment.why || j.detail) || null;
          s.todo = t(j.freeze || !C.canPause(it.src) ? 'story.mixed.todoPaused' : 'story.mixed.todo') + (it.src ? ' ' + t(C.sourceNow(it), { src: it.src.name || it.name }) : '');
          break;
        }
        if (j.start_refused) {
          // All is done but the start itself: the platform refused it, or the services stopped for the final copy had run again by then.
          var svcRan = j.failed_step === 'source.services';
          s.title = t(svcRan ? 'story.hold.titleRan' : 'story.refused.title');
          s.body = t(svcRan ? 'story.refused.ran' : 'story.refused.body') + ' ' + srcSaid(it, j.source_by_cutover);
          s.todo = svcRan ? t('story.hold.todoRan') + (C.isDC(j) ? '' : ' ' + t('story.refused.ranOld')) : t('story.refused.todo');
          if (!svcRan) { s.server = C.managerText(j.start_refused); s.serverLabel = t('story.refused.says'); }
          break;
        }
        // What stopped: the making of the new VM, the cutover, a copy, or what comes before the first one.
        var noVm = !j.vm && /^provision\./.test(j.failed_step || '');
        s.title = t(noVm ? 'story.createFailed.title' : it.stage.at >= 4 ? (C.readFailed(j) ? 'story.failedCut.read' : 'story.failedCut.title')
          : (j.passes || []).length ? (C.readFailed(j) ? 'story.failed.read' : 'story.failed.title') : 'story.failedStart.title');
        // "Everything copied so far is kept" only when a copy was ever started.
        s.body = t((j.passes || []).length ? 'story.failed.body' : 'story.failed.none');
        // Said above: that the new VM could not be created, that what was copied is kept. What to do about a half-made VM is said below.
        s.server = C.managerText(lessKept(j.detail).replace(noVm ? /^the new VM could not be created: / : '', '').replace(!j.vm && j.half_made_vm ? /\. (HCI|SCP|the platform) may have kept a half-made VM [^]*$/ : '', '')) || null;
        s.todo = failedTodo(it);
        // A cutover that failed: the first question is whether users are down.
        if (it.stage.at >= 4 && it.src && !C.givenUp(j) && !C.saysSource(j)) s.todo += ' ' + t(C.sourceNow(it), { src: it.src.name || it.name });
        if (!C.givenUp(j)) s.todo += fromCopyWay(it);
        if (j.interval_min > 0 && !C.isZeroTime(j.next_sync) && it.actions.some(function (a) { return a.id === 'sync' && a.primary; })) s.extra = t('story.failed.auto', { time: C.clock(j.next_sync) });
        break;
      case 'src-offline':
        s.title = t('story.srcOff.title');
        s.body = t('story.srcOff.body', { src: src || it.name, ago: C.ago(it.src.last_seen, now) });
        s.todo = srcOffTodo(it) + fromCopyWay(it);
        setBackStory(s, it.src, now);
        if (j.state === 'failed' && j.detail) s.server = C.managerText(j.detail);
        if (retryPending(j)) { s.server = null; s.extra = retryText(j); }
        break;
      case 'src-put-back':
        s.title = t('story.putBack.title');
        s.body = t('story.putBack.body', { src: src || it.name });
        s.todo = t('story.putBack.todo');
        if (j.state === 'failed' && j.detail) s.server = C.managerText(j.detail);
        break;
      case 'rcv-offline':
        s.title = t('story.rcvOff.title');
        s.body = t('story.rcvOff.body', { vm: rcv, ago: C.ago(it.rcv.last_seen, now) });
        s.iso = it.manual;
        s.todo = tw('story.rcvOff.todo', j) + (tenantNets(j) || (canRestart(it) ? ' ' + t('story.rcvOff.restart') : it.manual ? ' ' + t('story.rcvOff.hand') : ''));
        if (j.state === 'failed' && j.detail) s.server = C.managerText(j.detail);
        if (retryPending(j)) { s.server = null; s.extra = retryText(j); }
        break;
      case 'done':
        s.title = t('story.done.title');
        s.body = t(it.manual ? 'story.done.bodyHand' : 'story.done.body');
        // Copied and switched, but the adaptation could change nothing.
        if (j.not_adapted === 'asked') {
          // Left as it is by choice (a physical machine, a system that may go back): no fault.
          s.title = t('story.asis.title');
          s.body = t('story.asis.body');
        } else if (j.not_adapted) {
          s.title = t('story.unadapted.title');
          s.body = t(j.not_adapted === 'unknown' ? 'story.unadapted.unknown' : 'story.unadapted.encrypted');
          // Its system runs, with its guest tools and its addresses: nothing of this is left to do.
          if (!(j.check && j.check.state === 'checked')) s.todo = t(j.not_adapted === 'unknown' ? 'story.unadapted.unknownTodo' : 'story.unadapted.encryptedTodo');
        }
        // What the line above says already is not said again as the manager's words.
        s.server = j.detail && j.detail !== 'the new VM boots from its own disk' ? C.managerText(j.detail) : null;
        // Left off, as its source was: nothing to do before somebody needs it.
        if (C.leftOff(j)) {
          if (j.not_adapted) s.extra = t('story.left.extra'); else s.body = t('story.left.body');
          s.checkSaid = true;
        }
        // The check after the cutover found something: that is the story.
        // Its reason stands where the manager's sentence stands, before what to do, and is not said twice.
        if (j.check && j.check.state === 'look' && !s.todo) { s.title = t('check.look.title'); s.todo = t('check.look.todo'); if (j.check.why) { s.server = C.inBoth(j.check, 'why'); s.checkSaid = true; } }
        // It is about the old machine: what to do is there, not on the new VM.
        // Once it is ordered off, nothing is left to do, and oldLine says who ordered it.
        if (s.checkSaid && C.oldFirst(j)) {
          var om = C.oldMachine(j), going = om.state === 'going';
          s.title = t('story.old.' + (going ? 'going' : C.oldFirst(j)));
          if (going) s.server = s.todo = null;
          else { s.oldWhy = !om.can_shut; s.todo = (om.can_shut ? t('story.old.todo') : t('story.old.todoHand', { why: C.managerText(om.cannot_shut) })) + ' ' + t('story.old.inUse'); }
        }
        // Services a person chose to have stopped before the final copy: the new VM starts them by itself
        // (stopping them did not change how they start); on the old machine they stay stopped, said in a
        // quiet line, unless it was shut down (then they start with it, should it ever be started again).
        if ((j.services_left_stopped || []).length) {
          s.extra = [s.extra, t('story.done.svcLeft', { names: j.services_left_stopped.join(', ') })].filter(Boolean).join(' ');
          var ro = j.source_ran_on;
          if (!(ro && ro.how === 'shutdown' && ro.to && !C.isZeroTime(ro.to))) s.quiet = t('story.done.svcOld', { cmd: C.winAgent(it.src) ? 'net start "NAME"' : 'systemctl start NAME' });
        }
        if (j.from_copy) s.extra = [t('story.done.fromCopy', { src: src || it.name, when: copyWhen(j.from_copy) }), s.extra].filter(Boolean).join(' ');
        var left = cleanLeft(it);
        if (left && !s.todo) s.title = tn('story.done.leftTitle', left, { n: left }); // Clean up, right below, says what and how
        // hcimig looks, or looked, why the new VM does not start: that comes before all of it, but not before an old machine that runs beside it again.
        if (!C.oldFirst(j) || C.noStart(j) && j.no_start.state !== 'over') noStartStory(s, C.noStart(j));
        break;
      case 'handover-failed':
        // Cut over, but SCP refused the hand-over: the new VM waits, not
        // started. SCP's own words below.
        var hw = (j.target || {}).tenant_name || (j.target || {}).tenant || 'admin';
        s.title = t('story.handover.title', { tenant: hw });
        // Shut down or taken off the network before the final copy, or its
        // services stopped: then nobody is served while this waits.
        s.body = t({ off: 'story.handover.bodyOff', 'net-off': 'story.handover.bodyNetOff', services: 'story.handover.bodySvc' }[C.heldSource(j)] || 'story.handover.body', { names: (j.source_services_stopped || []).join(', ') });
        // What to do about this refusal, when it is one hcimig knows.
        var ht = SC.scpTodo((j.scp || {}).error, true);
        s.todo = (ht ? ht + ' ' : '') + t(ht ? 'story.handover.then' : 'story.handover.todo') + (C.heldSource(j) ? ' ' + t('story.handover.back') : '');
        s.server = (j.scp || {}).error || j.detail || null;
        // The refusal is SCP's, not the manager's: labelled so.
        if ((j.scp || {}).error) s.serverLabel = t('common.scpSays');
        break;
      default:
        s.title = t('story.unknown.title', { state: j.state || '?' });
        s.body = t('story.unknown.body');
    }
    // One of its hourly tries runs, or waits its turn: why it stands among those with a problem.
    if (it.notThrough && it.status !== 'failed' && j.retry_no) s.extra = [s.extra, t('story.notThrough.before')].filter(Boolean).join(' ');
    return s;
  }
  // copyWhen: as of when the new VM holds its source; a copy of a machine at work is from a stretch of time.
  function copyWhen(c) { return c.data_to ? t('fromCopy.between', { from: planTime(C.ms(c.data_at)), to: planTime(C.ms(c.data_to)) }) : t('fromCopy.at', { at: planTime(C.ms(c.data_at)) }); }
  // fromCopyWay: the way on for a machine whose source will not come back.
  function fromCopyWay(it) { return !it.actions.some(function (a) { return a.id === 'start-from-copy'; }) ? '' : ' ' + t('story.fromCopy', { src: (it.src && it.src.name) || it.name, when: copyWhen(it.job.last_copy) }); }
  // srcOffTodo: what to do about a source that does not report in, by how it
  // is read: by an agent in it, from the boot image, or through its platform.
  function srcOffTodo(it) {
    var n = it.src, name = n.name || it.name, p = it.platform;
    if (n.via && !collectorOnline(n.via)) return t(viaIsHyperv(n.via) ? 'story.srcOff.hyperv' : 'story.srcOff.collector', { name: n.via });
    if (C.aPC(n)) return t('story.srcOff.pc', { src: name });
    if ((n.machine || {}).boot_image) return t('story.srcOff.image');
    if (p === 'image') return t('story.srcOff.file');
    if (p === 'hyperv' && n.via) return t('story.srcOff.hvChild');
    var page = { vmware: t('add.vmware.title'), nutanix: t('add.nutanix.title'), scp: t('add.sangfor.title') + ' › ' + t('add.way.scp.title') }[p];
    return page ? t('story.srcOff.platform', { page: page }) : t('story.srcOff.todo', { src: name });
  }
  // An automatic retry after a lost connection is pending (the manager
  // sets retry_at only then; the job stays "failed").
  function retryPending(j) { return !!(j && j.state === 'failed' && j.retry_at && !C.isZeroTime(j.retry_at)); }
  // waitOf: the story of a copy that waits for something on its source and is tried again by itself.
  function waitOf(j) {
    return retryPending(j) && { held: /^waits: Hyper-V is still merging /.test(j.detail) ? 'story.retryMerge' : 'story.retryHeld', gone: 'story.retryGone', silent: 'story.retrySilent', record: 'story.retryRecord', moved: 'story.retryMoved', away: 'story.retryAway' }[j.retry_why] || '';
  }
  // lessKept: the manager's line without "(what was copied is kept)": the line above it says that.
  function lessKept(d) { return String(d || '').replace(/( \(|\. Nothing was replaced by zeros, and |; )what was copied is kept\)?$/, ''); }
  // waitSaid: what the source said for which the copy waits, or what a copy that does not get through broke off
  // with. The words of the manager's line before it (for what, and when it is tried again) stand in the title and the body already.
  function waitSaid(j) {
    var m = (C.breaksOff(j) ? /^.*? \u2014 trying again at [^()]*\([^()]*\)\. ([\s\S]+)$/ : /^waits: .*? \u2014 trying again at [^()]*\([^()]*\)\. ([\s\S]+)$/).exec(j.detail || '');
    return m ? C.managerText(lessKept(m[1])) : /^waits: /.test(j.detail || '') ? null : C.managerText(j.detail) || null;
  }
  function retryText(j) { return !j.retry_max && (j.retry_why === 'silent' || C.breaksOff(j)) ? t(j.retry_why ? 'story.retrySilent.body' : 'story.notThrough.body', { time: C.clock(j.retry_at) }) : t('story.retry.body', { time: C.clock(j.retry_at), n: j.retry_no || 1, max: j.retry_max || (j.failed_step === 'source.space' ? 6 : 5) }); }
  // tenantNets: a cutover handed the new VM to a tenant of SCP, and it copies once more: where
  // it is then, and what to do when it does not report in from there. '': it is not a tenant's.
  function tenantNets(j) {
    var tg = j.target || {}, h = j.scp || {};
    if (!tg.tenant || !h.allocated) return '';
    var nets = (tg.cards || []).map(function (c) { return c.label || c.network; }).filter(function (n, i, all) { return n && all.indexOf(n) === i; });
    return ' ' + t(h.placed && nets.length ? 'story.tenant.on' : 'story.tenant.noNet', { tenant: tg.tenant_name || tg.tenant, nets: nets.join(', ') });
  }
  // canRestart: the page offers to start the new VM from the boot image again.
  function canRestart(it) { return it.actions.some(function (a) { return a.id === 'reimage'; }); }
  // tookOver: of a cutover that waits, the answer of the server that took over from the source (manager/standin.go).
  function tookOver(j) { return ((j.source_hold || {}).addrs || []).filter(function (x) { return x.taken; })[0]; }
  // srcSaid: what a cutover that waits for a person left its source in (left:
  // the manager's word on it, where it gives one). One that its own agent took off, a person brings back.
  function srcSaid(it, left) {
    return t('story.hookhold.src.' + (left || C.heldSource(it.job)) + (/off$/.test(left || '') && left !== 'was-off' && C.backByHand(it.src) ? '.hand' : ''), { names: (it.job.source_services_stopped || []).join(', ') });
  }
  // giveUpWord: what giving up a cutover that waits does to its source, by what the cutover did to it, where that is known.
  function giveUpWord(it) {
    var j = it.job, by = (j.hook_hold || {}).source || j.source_by_cutover, sure = !j.source_hold || !!j.source_hold.too_late, hand = C.backByHand(it.src) ? 'Hand' : '';
    if (sure && by === 'off') return 'confirm.giveUpHeld.off' + hand;
    if (sure && by === 'net-off') return 'confirm.giveUpHeld.net' + hand;
    return { off: 'confirm.giveUpHeld.off', 'net-off': 'confirm.giveUpHeld.net', services: 'confirm.giveUpHeld.svc', 'was-off': 'confirm.stop.l2.off', again: 'confirm.stop.l2' }[C.heldSource(j)] || (sure ? 'confirm.stop.l2' : 'confirm.giveUpHeld.back');
  }
  function failedTodo(it) {
    var j = it.job, p = it.actions.filter(function (a) { return a.primary; })[0];
    if (!j.vm && j.half_made_vm) return t('todo.failed.halfMade');
    // One that a person made is no j.vm before the cutover: it is there when it reports in.
    if (!j.vm && !j.receiver) return t(C.tellsWhat(j.detail) ? 'todo.failed.noVm' : 'todo.failed.noVmSee');
    if (!j.receiver) return t(canRestart(it) ? 'todo.failed.noReceiverRestart' : 'todo.failed.noReceiver');
    if (j.source_services_again && it.actions.some(function (a) { return a.id === 'boot'; })) return srcSaid(it, 'again');
    // Its final copy is good, and the source has worked on since: the manager refuses a start from it at first.
    if (j.source_went_on && p && p.id === 'cutover') return t('todo.failed.wentOn', { button: t(p.label).replace(/…$/, '') });
    if (p && p.id === 'boot' && j.from_copy) return t('todo.failed.fromCopy');
    if (p && p.id === 'boot') return it.manual ? t('todo.failed.bootHand') : tw('todo.failed.boot', it.job);
    var press = { button: t(p ? p.label : 'act.retry').replace(/…$/, '') };
    // Its source could not be read: where to look there, by how it is read.
    if (C.readFailed(j)) {
      var m = (it.src && it.src.machine) || {}, own = !it.src || !it.src.via && (!m.platform || m.platform === 'windows' || m.platform === 'linux');
      return t('todo.failed.read.' + (m.boot_image || m.platform === 'image' ? 'boot' : !own ? 'plat' : m.platform === 'windows' ? 'win' : 'lin'), Object.assign({ src: (it.src && it.src.name) || it.name }, press));
    }
    if (p && (p.id === 'cutover' || p.id === 'start-from-copy')) return t(it.actions.some(function (a) { return a.id === 'boot'; }) ? 'todo.failed.unfit' : !j.detail ? 'todo.failed.copy' : C.tellsWhat(j.detail) ? 'todo.failed.finalDo' : 'todo.failed.final', press);
    // An order to do what the line above says stands only where that line says something to do.
    return t(C.tellsWhat(j.detail) ? 'todo.failed.copyDo' : 'todo.failed.copy', press);
  }

  // fromCopyDialog: start the new VM without a final copy. What is lost and what may be damaged is said
  // before, and each thing that hcimig cannot see for itself is a line to tick. Resolves to the
  // manager's word for the order, or false.
  function fromCopyDialog(it) {
    var j = it.job, c = j.last_copy || {}, src = (it.src && it.src.name) || it.name, silent = !(it.src && it.src.online);
    var dc = C.isDC(j) && !(j.role_ack && j.role_ack.kind === 'domain-controller'), F = {}, after = C.sourceAfter(j);
    var ticks = [silent ? ['off', 'fromCopy.ackOff'] : null, c.mixed ? ['mixed', 'fromCopy.ackMixed'] : null, dc ? ['dc', 'fromCopy.ackDC'] : null].filter(Boolean);
    var lines = [t('fromCopy.l1', { src: src, when: copyWhen(c) }), c.data_to ? t('fromCopy.live') : null,
      c.mixed ? t('fromCopy.mixed', { at: planTime(C.ms(c.mixed)) }) : null, C.isDC(j) ? t('fromCopy.dc') : null, C.keptOnPCs(j, it.src) ? t('older.onPCs') : null,
      silent ? t('fromCopy.silent', { src: src }) : it.manual || after === 'keep' ? null : t(after === 'shutdown' ? 'cut.shutdown' : 'cut.disconnect'),
      t(it.manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart')].filter(Boolean);
    return U.dialog({ title: t('fromCopy.title', { name: it.name }), icon: 'alert', danger: true, confirm: t('act.fromCopyNow'), lines: lines,
      body: ticks.length ? el('div', { class: 'stack', 'data-from-copy': silent ? 'silent' : 'unreadable' }, ticks.map(function (k) { return U.checkbox(F, k[0], t(k[1], { src: src }), null, { key: 'from-copy-' + k[0] }); })) : null,
      validate: function () { return ticks.every(function (k) { return F[k[0]]; }) ? false : t(ticks.length > 1 ? 'fromCopy.needAll' : 'fromCopy.need'); }
    }).then(function (ok) {
      if (!ok) return false;
      var word = c.mixed ? 'mixed' : 'yes';
      if (!dc) return word;
      return api('/api/jobs/' + enc(j.id) + '/accept-role?arg=domain-controller', { method: 'POST' }).then(function () { return word; }, function (e) { failToast(e, 'err.action'); return false; });
    });
  }

  // --------------------------------------------------------------- actions
  // answered: the words for what the manager answered to an order: a cutover
  // that waits, and what a stop took back or left.
  function answered(r, okKey) {
    if (okKey === 'done.cutover' && r.cutover_waits) return 'done.cutWaits';
    if (okKey !== 'done.stop') return okKey;
    return r.took_back ? 'done.stopThen' : r.plan_group ? 'done.stopGroupPlan' : r.plan_stays ? 'done.stopPlan' : okKey;
  }
  function perform(it, a) {
    if (isOffline() && a.id !== 'setup') { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
    var j = it.job, name = it.name;
    // Said before every start from a final copy whose source ran since.
    var ranLines = C.ranAgain(j) ? [t('hold.ran.l1'), t('hold.ran.l2')] : [];
    // The source was not confirmed off: with when and where it answered last, as the page says it.
    var notOff = function (h) {
      var a = h.quiet_since ? null : h.answers;
      return t(h.after === 'disconnect' ? 'hold.confirm.l1net' : 'hold.confirm.l1', { src: (it.src && it.src.name) || name }) + (a ? ' ' + t('story.hold.seen', { time: C.clock(a.at), addr: a.addr, port: a.port }) : '');
    };
    // What two machines at once would mean: one address on both, unless the new VM has none of the source's (newaddr.go).
    var both = function () {
      var l = j.addresses || [];
      return t(!l.length || l.some(function (c) { return (c.source || []).some(function (a) { return (c.gone || []).indexOf(a.split('/')[0]) < 0; }); }) ? 'hold.confirm.l2' : 'hold.confirm.l2new');
    };
    var jobAct = function (action, arg, okKey) {
      return api('/api/jobs/' + enc(j.id) + '/' + action + (arg != null ? '?arg=' + enc(arg) : ''), { method: 'POST' })
        .then(function (r) {
          if (okKey) U.toast(C.afterHours(r) ? t('done.afterHours', { name: name, time: C.afterHours(r) }) : r && r.queued ? t('done.inLine', { name: name, pos: r.queue_pos, len: r.queue_len, what: waitsFor(r).what }) : r && r.copy_waits ? t('done.copyWaits', { name: name, why: C.managerText(r.copy_waits) }) : t(answered(r || {}, okKey), { name: name, at: r && r.plan_stays ? planTime(C.ms(r.plan_stays)) : '', group: (r && r.plan_group) || '' }), 'ok');
          return load();
        }, function (e) { failToast(e, 'err.action'); });
    };
    switch (a.id) {
      case 'setup': go('#/setup/' + enc(it.id)); return null;
      case 'forget':
        // A VM read through its platform: hcimig stops reading it too.
        var agentless = !!(it.src && it.src.vm_ref && it.src.connection);
        return U.dialog({ title: t('confirm.forget.title', { name: name }), lines: [t(agentless ? 'confirm.forget.agentless' : 'confirm.forget.l1')], confirm: t('act.forgetNow'), danger: true }).then(function (ok) {
          if (!ok) return;
          return api('/api/nodes/' + enc(it.id), { method: 'DELETE' }).then(function () { U.toast(t('done.forget', { name: name }), 'ok'); if (A.route.name !== 'today') go('#/'); return load(); }, function (e) { failToast(e, 'err.action'); });
        });
      case 'remove-agent': return removeAgent(it, false);
      case 'remove-forget': return removeAgent(it, true);
      case 'provision': return jobAct('provision', null, it.manual ? 'done.provisionManual' : 'done.provision');
      case 'tidy-source': return jobAct('tidy-source', null, 'done.tidySource');
      case 'tidy-gone': return jobAct('tidy-source', 'gone', 'done.tidyGone');
      case 'remove-half-made':
        // Deleted only when a person says so, and only under the name
        // hcimig gave it. When the platform cannot be asked, the person
        // may say it is gone (nothing is deleted then).
        var hv = { id: j.half_made_vm, vm: (j.spec || {}).name || name, where: destLabel(j.destination) };
        var clearHalf = function (arg) { return api('/api/jobs/' + enc(j.id) + '/remove-half-made' + (arg ? '?arg=' + arg : ''), { method: 'POST' }); };
        return U.dialog({ title: t('half.title', { name: name }), lines: [t('half.l1', hv), t('half.l2'), t('half.l3')], confirm: t('half.do'), danger: true }).then(function (ok) {
          if (!ok) return;
          return clearHalf('').then(function () { U.toast(t('half.done', { name: name }), 'ok'); return load(); }, function (e) {
            return U.dialog({ title: t('half.failed'), lines: [asSentence(C.managerText(String(e.message).replace(/^the half-made VM was not deleted: /, ''))), t('half.goneAsk', hv)], confirm: t('half.goneDo') }).then(function (yes) {
              if (!yes) return load();
              return clearHalf('gone').then(function () { U.toast(t('half.done', { name: name }), 'ok'); return load(); }, function (e2) { failToast(e2, 'err.action'); });
            });
          });
        });
      case 'bind':
        return U.dialog({ title: t('confirm.bind.title', { vm: a.node.name, name: name }), danger: true, confirm: t('act.bindNow'),
          lines: [t('confirm.bind.l1', { vm: a.node.name, ips: (a.node.ips || []).join(', ') || '—' }), holdsData(a.node) === true ? t('confirm.bind.data') : null, t('confirm.bind.l2')].filter(Boolean) })
          .then(function (ok) { if (ok) return jobAct('bind', a.arg, 'done.bind'); });
      case 'sync': case 'sync-now': return jobAct('sync', a.id === 'sync' ? null : 'now', j.state === 'ready' ? 'done.firstCopy' : 'done.sync');
      case 'accept-clock': return jobAct('accept-clock', null, 'done.firstCopy');
      case 'mark-checked':
        // A person's word, with the name, that the new VM is in order. What the check said stands before it.
        var word = { note: '' };
        return U.dialog({ title: t(C.oldFirst(j) ? 'mark.titleOld' : 'mark.title', { name: name }), confirm: t('act.markChecked'), icon: 'check',
          lines: [j.check && j.check.why ? el('span', null, t('mark.found'), ' ', el('span', { class: 'server-text' }, C.inBoth(j.check, 'why'))) : null, j.wave && j.check && j.check.state === 'look' ? t('mark.wave', { wave: j.wave }) : null, t('mark.keep')].filter(Boolean),
          body: U.field(t('mark.note'), U.input(word, 'note', { key: 'mark-note' }), { optional: true }),
          validate: function () { return word.note.length > 500 ? t('mark.tooLong') : false; } })
          .then(function (ok) { if (ok) return jobAct('mark-checked', word.note.trim() || null, 'mark.done'); });
      case 'start-from-copy': return fromCopyDialog(it).then(function (word) { if (word) return jobAct('start-from-copy', word, 'fromCopy.done'); });
      case 'verify':
        return U.dialog({ title: t('confirm.verify.title', { name: name }), confirm: t('act.verifyNow'), icon: 'check',
          lines: [t('confirm.verify.l1', { size: C.size(diskBytes(j)) }), t(ofOff('confirm.verify.l2', C.srcOff(it.src, j)))] })
          .then(function (ok) { if (ok) return jobAct('verify', null, 'done.verify'); });
      case 'reset-tracking':
        return U.dialog({ title: t('trk.confirm.title', { name: name }), confirm: t('trk.do'), icon: 'refresh',
          lines: [t('trk.confirm.l1'), t('trk.confirm.l2'), t('trk.confirm.l3', { size: C.size(diskBytes(j)) })] })
          .then(function (ok) { if (ok) return jobAct('reset-tracking', null, 'trk.done'); });
      case 'update-agent':
        var whole = ((it.src || {}).updating || {}).cost_s;
        return U.dialog({ title: t('agent.now.title', { name: name }), confirm: t('agent.now.do'), icon: 'refresh',
          lines: [whole ? t('agent.now.l1', { time: C.duration(whole) }) : t('agent.now.l1u'), t('agent.now.l2')] })
          .then(function (ok) { if (ok) return jobAct('update-agent', null, 'agent.now.done'); });
      case 'cutover': return cutoverDialog(it, a.noWait).then(function (ok) { if (ok) return jobAct('cutover', null, 'done.cutover'); });
      case 'plan-settle': return settleDialog(it).then(function (ok) { if (ok) { U.toast(t('done.planSettle', { name: name }), 'ok'); return load(); } });
      case 'plan-card': go(cardHref(it.job.plan_held_card)); return Promise.resolve();
      case 'plan': return planDialog(it).then(function (at) { if (at) return jobAct('cutover-at', at, 'done.plan'); });
      case 'unplan': return jobAct('cutover-at', 'off', 'done.unplan');
      // A planned cutover that did not start was seen: its note leaves the page, Today and the lists.
      case 'plan-seen': return jobAct('cutover-at', 'off', 'done.planSeen');
      case 'source-off':
        // Told again after a long wait: what it wrote since the final copy would be left behind.
        var fin = j.source_hold && j.source_hold.final, old = fin ? (Date.now() - Date.parse(fin)) / 1000 : 0;
        var told = C.runsNoNet(j) ? 'hold.againTold' : 'hold.againDone';
        if (old <= 1800) return jobAct('source-off', null, told);
        return U.dialog({ title: t('hold.again.title', { name: name }), icon: 'alert', confirm: t('hold.again'), danger: true, lines: [t('hold.again.l1', { age: C.duration(old) }), t('hold.again.l2')] })
          .then(function (ok) { if (ok) return jobAct('source-off', null, told); });
      case 'cut-power':
        return U.dialog({ title: t('offw.do.title', { name: name }), icon: 'alert', confirm: t('act.cutPower'), danger: true, lines: [t('offw.do.l1'), t('offw.do.' + (j.source_shutting.then === 'old' ? 'new-vm' : j.source_shutting.then))] })
          .then(function (ok) { if (ok) return jobAct('cut-power', null, 'offw.done'); });
      case 'old-off':
        return U.dialog({ title: t('old.do.title', { name: name }), icon: 'alert', confirm: t('act.oldOff'),
          lines: [C.leftOff(j) ? t('old.do.leftOff') : (j.check || {}).state !== 'checked' && !C.oldFirst(j) ? t((j.check || {}).state === 'look' ? 'old.do.look' : 'old.do.unchecked') : null, t('old.do.l1'), t(it.src && it.src.vm_ref && it.src.connection ? 'old.do.back' : 'old.do.backHand')].filter(Boolean) })
          .then(function (ok) { if (ok) return jobAct('old-off', null, 'old.do.done'); });
      case 'start-vm': return startVM(it);
      case 'see-why':
        return U.dialog({ title: t('ns.ask.title', { name: name }), icon: 'search', confirm: t('act.seeWhy'), lines: it.manual ? [t('ns.ask.hand')] : [t('ns.ask.l1'), t('ns.ask.l2')] })
          .then(function (ok) { if (ok) return jobAct('see-why', null, 'ns.asked'); });
      case 'see-why-end': return jobAct('see-why-end', null, 'ns.ended');
      case 'hold-cards-off':
        return U.dialog({ title: t('addr.cards.title', { name: name }), confirm: t('addr.cards.do'), lines: [t('hold.cards.l1', { off: t((j.source_hold || {}).after === 'disconnect' ? 'hold.offNet' : 'hold.off') }), t('hold.cards.l2')] })
          .then(function (ok) { if (ok) return jobAct('boot', 'cards-off', 'hold.cardsDone'); });
      case 'connect-cards':
        var ch = j.source_hold, known = ch && (ranLines.length || ch.too_late); // what the source did is known: there is nothing to check
        return U.dialog({ title: t('hold.connect.title', { name: name }), icon: 'alert', confirm: t(known ? 'hold.connect' : 'hold.connect.do'), danger: !!ch,
          lines: !ch ? [t('hold.connect.done')] : known ? (ranLines.length ? ranLines : [t('hold.late.l1', { worked: C.duration(ch.too_late.seconds) })]).concat([t('hookhold.startL2')])
            : [notOff(ch), both(), t('hold.connect.l3')] })
          .then(function (ok) { if (ok) return jobAct('connect-cards', null, 'hold.connectDone'); });
      // The cutover waits because an address of the source answered on
      // the new VM's network: the new VM looks again, and the cutover
      // goes on by itself when nobody answers any more.
      case 'addr-look': return jobAct('boot', 'look', 'addr.lookDone');
      case 'addr-cards-off':
        return U.dialog({ title: t('addr.cards.title', { name: name }), icon: 'alert', confirm: t('addr.cards.do'),
          lines: [t('addr.cards.l1'), t(tookOver(j) ? 'addr.cards.taken' : 'addr.cards.l2'), t('addr.confirm.l3')] })
          .then(function (ok) { if (ok) return jobAct('boot', 'cards-off', 'hold.started'); });
      case 'boot-without-hook':
        return U.dialog({ title: t('hookhold.startTitle', { name: name }), icon: 'alert', confirm: t('hookhold.startDo'), danger: true, lines: ranLines.concat([t('hookhold.startL1'), t('hookhold.startL2')]) })
          .then(function (ok) { if (ok) return jobAct('boot', 'without-hook', 'hold.started'); });
      case 'boot':
        // Held by the cutover hook before the start: it is asked again.
        if (j.hook_hold) {
          return U.dialog({ title: t('hookhold.askTitle', { name: name }), confirm: t('hookhold.askDo'), danger: !!ranLines.length, lines: ranLines.concat([t('hookhold.askL1')]) })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hookhold.started'); });
        }
        if (j.source_hold && j.source_hold.why === 'address') {
          return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t('addr.confirm.do'), danger: true,
            lines: ranLines.concat([t('addr.confirm.l1', { who: (j.source_hold.addrs || []).map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', ') }), t(tookOver(j) ? 'addr.confirm.taken' : 'addr.confirm.l2'), t('addr.confirm.l3')]) })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        if (j.source_hold && j.source_hold.why === 'adapt') {
          return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t('addr.confirm.do'), danger: true,
            lines: ranLines.concat([t('adapt.confirm.l1', { why: C.managerText(j.source_hold.reason) || '-' }), C.sourceAfter(j) !== 'keep' ? (/off$/.test(C.heldSource(j)) ? t('adapt.confirm.isOff', { off: t(C.heldSource(j) === 'net-off' ? 'hold.offNet' : 'hold.off') }) : t('adapt.confirm.' + C.sourceAfter(j))) : C.heldSource(j) === 'none' ? t('adapt.confirm.keep') : srcSaid(it), t('addr.confirm.l3')]) })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        // Held because the source was not confirmed off: starting it is a
        // person's word that the source is off (the record says so).
        if (j.source_hold) {
          var late = j.source_hold.too_late;
          if (j.source_hold.why === 'services') {
            return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t('hold.confirm.do'), danger: true,
              lines: ranLines.concat([t('hold.svc.l1', { src: (it.src && it.src.name) || name, names: (j.source_hold.services || []).join(', ') }), t(C.keepsDC(j) ? 'hold.svc.dc' : 'hold.svc.l2'), t('hold.confirm.l3')]) })
              .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
          }
          return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t(late || ranLines.length ? 'hookhold.startDo' : 'hold.confirm.do'), danger: true,
            lines: ranLines.length ? ranLines.concat([t('hookhold.startL2')]) : late ? [t('hold.late.l1', { worked: C.duration(late.seconds) }), t('hookhold.startL2')] : [notOff(j.source_hold), both(), t('hold.confirm.l3')] })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        if (j.start_refused) {
          return U.dialog({ title: t('hold.confirm.title', { name: name }), confirm: t('hookhold.startDo'), lines: [t('hold.refused.l1')] })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        // The rest of the cutover follows: the source goes off as chosen, first.
        var goes = C.givenUp(j) || /off$/.test(C.heldSource(j)) ? 'keep' : C.sourceAfter(j), fin = C.lastPass(j), unfit = !fin.finalized;
        return U.dialog({ title: t(unfit ? 'hold.confirm.title' : 'confirm.boot.title', { name: name }), icon: unfit ? 'alert' : null, danger: unfit, confirm: t(unfit ? 'addr.confirm.do' : 'act.bootNow'),
          lines: (unfit ? [t('adapt.confirm.unfit')] : it.manual ? [] : [t('confirm.boot.l1')]).concat(goes === 'keep' ? [] : [t(goes === 'shutdown' ? 'cut.shutdown' : 'cut.disconnect'),
            t('hold.late.l1', { worked: C.duration((Date.now() - Date.parse(fin.start)) / 1000 - (fin.seconds || 0)) })],
          j.source_services_again ? [srcSaid(it, 'again')] : [], t(it.manual ? 'cut.manual' : !j.start_destination ? 'cut.noStart' : { shutdown: 'cut.startAfterOff', disconnect: 'cut.startAfterNet' }[goes] || 'cut.start')) })
          .then(function (ok) { if (ok) return jobAct('boot', null, 'done.boot'); });
      case 'start-at':
        return TM.startAt({ at: C.startsAt(j), made: true, ask: { job: j.id, times: j.times || null } }).then(function (at) {
          if (!at) return null;
          return api('/api/jobs/' + enc(j.id) + '/settings?arg=' + enc(JSON.stringify({ first_copy_at: at })), { method: 'POST' })
            .then(function () { U.toast(t('fcopy.done', { name: name, time: C.soon(at, Date.now()) }), 'ok'); return load(); }, function (e) { failToast(e, 'err.action'); });
        });
      case 'interval': return (a.arg ? Promise.resolve(a.arg) : scheduleDialog(it)).then(function (v) { if (v != null) return jobAct('interval', v, 'done.schedule'); });
      case 'stop-retry': return jobAct('stop-retry', null, 'done.stopRetry');
      case 'handover': return SC.handOver(j);
      case 'start-anyway': return SC.startAnyway(j);
      case 'claim-take':
        return U.dialog({ title: t('confirm.claimTake.title', { name: name, from: C.claimAddr(j.claimed) }), lines: [t('confirm.claimTake.l1', { from: C.claimAddr(j.claimed) }), t('confirm.claimTake.l2')], confirm: t('act.claimTake') })
          .then(function (ok) { if (ok) return jobAct('claim-take', null, 'done.claimTake'); });
      case 'source-take':
        var ask = { name: name, from: C.claimAddr(j.source_elsewhere) };
        return U.dialog({ title: t('confirm.sourceTake.title', ask), lines: [t('confirm.sourceTake.l1', ask), t('confirm.sourceTake.l2')], confirm: t('act.sourceTake') })
          .then(function (ok) { if (ok) return jobAct('source-take', null, 'done.sourceTake'); });
      case 'claim-keep':
        return U.dialog({ title: t('confirm.claimKeep.title', { name: name }), lines: [t('confirm.claimKeep.l1', { from: (j.claimed && j.claimed.from) || '?' })], confirm: t('act.claimKeep') })
          .then(function (ok) { if (ok) return jobAct('claim-keep', null, 'done.claimKeep'); });
      case 'claim-recreate':
        return U.dialog({ title: t('confirm.claimRecreate.title', { name: name }), lines: [t('confirm.claimRecreate.l1'), t('confirm.claimRecreate.l2')], confirm: t('act.claimRecreate'), danger: true })
          .then(function (ok) { if (ok) return jobAct('claim-recreate', null, 'done.claimRecreate'); });
      case 'stop':
        if (it.status === 'handover-failed' || j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused)) {
          return U.dialog({ title: t('confirm.giveUpHeld.title', { name: name }), confirm: t('act.giveUpHeld'), danger: true,
            lines: [t(C.runsNoNet(j) ? 'confirm.giveUpHeld.l1runs' : 'confirm.giveUpHeld.l1'), t(giveUpWord(it))] })
            .then(function (ok) { if (ok) return jobAct('stop', null, 'done.giveUp'); });
        }
        // Nothing runs yet: it is taken back at once, as a planned time is.
        if (a.waits) return jobAct('stop', null, C.cutOrdered(j) ? 'done.tookCut' : 'done.tookCopy');
        return U.dialog({ title: t(j.state === 'cutover' ? 'confirm.stopCut.title' : 'confirm.stop.title', { name: name }), confirm: t(j.state === 'cutover' ? 'act.stopCut' : 'act.stopNow'), danger: true,
          lines: [t('confirm.stop.l1'), j.state === 'cutover' ? t('confirm.stop.cut') : t(ofOff('confirm.stop.l2', C.srcOff(it.src, j)))]
            .concat(j.then_cutover ? [t('confirm.stop.then')] : (C.planned(j) || C.groupPlanned(j)) > Date.now() ? [t('confirm.stop.plan', { at: planTime(C.planned(j) || C.groupPlanned(j)) })] : []) })
          .then(function (ok) { if (ok) return jobAct('stop', null, 'done.stop'); });
      case 'test-start':
        // What a test start is and is not, before it is made. A domain
        // controller's copy must never reach the others: the manager makes
        // the test only on the person's word that it stays isolated.
        var isDC = ((j.guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller'; });
        var th = { isolated: false };
        var dcAsk = isDC ? U.callout('warn', t('role.dc.title'), [el('p', { class: 'small' }, t('test.dc')),
          U.checkbox(th, 'isolated', t('test.dc.ack'), null, { key: 'test-dc-isolated' })], { cls: 'callout-sm', icon: 'alert' }) : null;
        if (dcAsk) dcAsk.setAttribute('data-test-dc', '1');
        return U.dialog({ title: t('test.title', { name: name }), confirm: t('act.testStart'), body: dcAsk,
          lines: [t('test.l1', { dest: whereLabel(j) }), t('test.l2'), (isDC ? '' : t('test.l3') + ' ') + t('test.room')].concat(C.liveVolumes(j) ? [t('test.live', { vols: C.liveVolumes(j) })] : [], j.keep_mac || (j.keep_mac_for || { why: 'dhcp' }).why !== 'dhcp' ? [t('test.mac') + (j.keep_mac ? ' ' + t('test.macKept') : '')] : [],
            (j.addresses || []).some(function (c) { return c.address; }) ? [t('addr.test')] : [],
            j.keep_uuid || j.keep_uuid_for ? [t('test.id')] : [], String(j.see_to || '').indexOf('licence (') >= 0 ? [t('test.reg')] : []),
          validate: isDC ? function () { return th.isolated ? false : t('test.dc.ackNeeded'); } : null }).then(function (ok) {
          if (ok) return jobAct('test-start', isDC ? 'isolated' : null, 'test.started');
        });
      case 'test-end':
        return U.dialog({ title: t('test.endTitle', { vm: (j.test && j.test.vm && j.test.vm.name) || name }), confirm: t('act.testEnd'),
          lines: [t('test.endL1', { dest: whereLabel(j) })] }).then(function (ok) {
          if (ok) return jobAct('test-end', null, 'test.ended');
        });
      case 'go-back':
        // Going back after a cutover: what it does, what stays on the new
        // VM only, and the machine's name typed (it changes production).
        // A domain controller: the old one next to others that replicated
        // with the new one damages the directory. Its own word is typed.
        var isDC = C.isDC(j), backWord = isDC ? name + ' domain-controller' : name;
        return U.dialog({ title: t('back.ask.title', { name: name }), confirm: t('back.act'), danger: true, typed: backWord, icon: 'alert', cls: 'dialog-wide',
          lines: (isDC ? [t('back.ask.dc')] : []).concat([t(it.manual ? 'back.ask.l1manual' : 'back.ask.l1', { dest: whereLabel(j) }), t(backSourceKey(it))], backLicence(j), trustWords(it) || [], [t('back.ask.l3')], C.keptOnPCs(j, it.src) ? [t('older.onPCs')] : [], [t('back.ask.l4')]) }).then(function (ok) {
          if (ok) return jobAct('go-back', backWord, 'back.done.toast');
        });
      case 'reimage':
        // Start the new VM from the boot image again: what it costs first.
        return U.dialog({ title: t('reimage.title', { name: name }), confirm: t('act.reimage'),
          lines: [t('reimage.l1', { dest: whereLabel(j) }), restartCosts(j)] }).then(function (ok) {
          if (ok) return jobAct('reimage', null, 'reimage.done');
        });
      case 'delete':
        // Removed: out of what the console keeps, then back to the list.
        // Already gone (removed elsewhere, 404): the same, said as done.
        var remove = function (withVm) {
          return api('/api/jobs/' + enc(j.id) + '/delete' + (withVm ? '?arg=with-vm' : ''), { method: 'POST' }).then(function () { return true; }, function (e) {
            if (e && e.status === 404) return true;
            failToast(e, 'err.action'); return false;
          }).then(function (ok) {
            if (!ok) return;
            dropJob(j.id); U.toast(t(withVm ? 'done.removeVm' : 'done.remove', { name: name }), 'ok');
            if (A.route.name === 'machine') go('#/machines');
            return load();
          });
        };
        if (j.state === 'done') return remove();
        // Its cutover waits for a person: that is given up with it, and the source is put back.
        var gives = j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused) ? [t('confirm.remove.held') + (/Held\.(off|net|svc)/.test(giveUpWord(it)) ? ' ' + t(giveUpWord(it)) : '')] : [];
        if (C.wentBack(j)) gives.push(t('confirm.remove.back'));
        // A new VM hcimig made stays behind unless the person says so
        // here: named, and never deleted by default.
        if (j.vm && j.vm.name) {
          var rf = { withVm: false }, where = whereLabel(j), can = !it.manual;
          var body = el('div', { class: 'stack', 'data-remove-vm': j.vm.name },
            can ? U.checkbox(rf, 'withVm', t('confirm.remove.withVm', { vm: j.vm.name }), t('confirm.remove.withVmHint', { dest: destLabel(j.destination) }), { key: 'rm-with-vm' })
              : el('p', { class: 'small muted' }, t('confirm.remove.withVmNo')));
          return U.dialog({ title: t('confirm.remove.title', { name: name }), lines: gives.concat([can ? t('confirm.remove.vmStays', { vm: j.vm.name, dest: where }) : t('confirm.remove.vmStaysManual', { vm: j.vm.name })]), body: body, confirm: t('act.removeNow'), danger: true })
            .then(function (ok) { if (ok) return remove(can && rf.withVm); });
        }
        return U.dialog({ title: t('confirm.remove.title', { name: name }), lines: noNewVm(j) ? [t('confirm.remove.none')] : [t('confirm.remove.l1'), t('confirm.remove.l2')], confirm: t('act.removeNow'), danger: true })
          .then(function (ok) { if (ok) return remove(); });
    }
    return null;
  }
  // Remove hcimig from a source machine (forget: and then forget it). The
  // agent does it and reports; the page follows its state.
  function removeAgent(it, forget) {
    var n = it.src || it.node, name = n ? n.name : it.name;
    var notDone = it.kind === 'job' && it.job.state !== 'done';
    var lines = [t('confirm.removeAgent.l1', { src: name })];
    if (forget) lines.push(t('confirm.removeForget.l2', { name: name }));
    else if (notDone) lines.push(t('confirm.removeAgent.l2'));
    return U.dialog({ title: t(forget ? 'confirm.removeForget.title' : 'confirm.removeAgent.title', { name: name, src: name }), lines: lines,
      confirm: t(forget ? 'act.removeForgetNow' : 'act.removeAgentNow'), danger: true }).then(function (ok) {
      if (!ok) return;
      return api('/api/nodes/' + enc(n.id) + '/uninstall' + (forget ? '?forget=1' : ''), { method: 'POST' }).then(function () {
        U.toast(t(forget ? 'done.removeForget' : 'done.removeAgent', { name: name }), 'ok');
        if (forget && A.route.name === 'setup') go('#/');
        return load();
      }, function (e) { failToast(e, 'err.action'); });
    });
  }
  // The three things that can be done to the source at cutover, as cards:
  // a short title and one line each; what each does exactly is in
  // afterDetails, folded. A choice the source does not offer is left out.
  var AFTER_ICON = { keep: 'running', disconnect: 'netoff', shutdown: 'power' };
  function sourceAfterRadios(holder, key, m, onChange, off, first) {
    var offered = C.sourceChoices(m);
    if (offered.indexOf(holder[key]) < 0) holder[key] = 'keep';
    return U.choiceCards(holder, key, offered.map(function (k) {
      return { value: k, title: t('after.' + k), line: t('after.' + k + 'Short' + (off && k !== 'shutdown' ? 'Off' : '')), icon: AFTER_ICON[k], hint: t(afterHintKey(k, m, off, first)) };
    }), { label: t('setup.after'), onChange: onChange });
  }
  // afterHintKey: what a choice for the source does, for this machine (first: C.offFirst, it goes off before the final copy).
  function afterHintKey(k, m, off, first) { return off ? 'after.' + k + 'HintOff' : k === 'disconnect' ? C.disconnectHint(m) : 'after.' + k + 'Hint' + (k === 'shutdown' && first ? 'First' : ''); }
  // ofOff: the words of key for a source that is switched off (C.srcOff).
  function ofOff(key, off) { return off ? key + '.off' : key; }
  // afterDetails: what each offered choice does, in full (off: C.srcOff).
  function afterDetails(m, off, first) {
    return el('dl', { class: 'after-details' }, C.sourceChoices(m).map(function (k) {
      return el('div', { class: 'after-detail' }, el('dt', null, icon(AFTER_ICON[k]), t('after.' + k)), el('dd', null, t(afterHintKey(k, m, off, first))));
    }));
  }
  // cutFlow: what the cutover does at a glance: the source, the final copy,
  // the new VM, with what happens to each under the current choice.
  function cutFlow(it, holder, took) {
    var j = it.job, off = C.srcOff(it.src, j);
    var srcState = el('span', { class: 'flow-state' }), vmState = el('span', { class: 'flow-state' });
    var src = el('div', { class: 'flow-node flow-src' }, el('span', { class: 'flow-tile' }, icon('server')),
      el('span', { class: 'flow-text' }, el('span', { class: 'flow-kicker' }, t('flow.source')), el('strong', { class: 'flow-name' }, (it.src && it.src.name) || it.name), srcState));
    var vm = el('div', { class: 'flow-node flow-vm' }, el('span', { class: 'flow-tile' }, icon('vm')),
      el('span', { class: 'flow-text' }, el('span', { class: 'flow-kicker' }, t('flow.newVm')), el('strong', { class: 'flow-name' }, (j.vm && j.vm.name) || it.name), vmState));
    var mid = el('div', { class: 'flow-mid', 'aria-hidden': 'true' }, el('span', { class: 'flow-track' }, el('span', { class: 'flow-line' }, el('span', { class: 'flow-pulse' })), icon('next', 'flow-arrow')),
      el('span', { class: 'flow-label' }, t('flow.final'), took ? el('span', { class: 'flow-took' }, t('flow.about', { took: took })) : null));
    var box = el('div', { class: 'flow', 'data-flow': '1' }, src, mid, vm);
    var show = function () {
      var a = holder.after || 'keep', vmKey = it.manual ? 'flow.vm.manual' : startsVM(j, holder) ? 'flow.vm.start' : 'flow.vm.off';
      srcState.textContent = t(off && a === 'keep' ? 'flow.src.off' : 'flow.src.' + a);
      srcState.className = 'flow-state tone-' + (a === 'keep' ? (!off && (it.manual || startsVM(j, holder)) ? 'warn' : 'neutral') : a === 'shutdown' ? 'neutral' : 'info');
      src.setAttribute('data-after', a);
      vmState.textContent = t(vmKey);
      vmState.className = 'flow-state tone-' + (vmKey === 'flow.vm.start' ? 'ok' : 'neutral');
    };
    show();
    return { node: box, show: show };
  }
  // startsVM: the new VM is started at the end of the cutover, as chosen in
  // the dialog where it asks, or as set for the machine.
  function startsVM(j, holder) { return typeof holder.start_destination === 'boolean' ? holder.start_destination : !!j.start_destination; }
  // sourceChoice is the part of the cutover and plan dialogs that asks what
  // is done to the source, with the list of steps kept in line with it.
  // holder.after is the answer. now: the cutover begins when the dialog is confirmed.
  // cc: what the manager said of a cutover (cutover-check).
  function sourceChoice(it, holder, took, now, cc) {
    var j = it.job, m = (it.src && it.src.machine) || {}, off = C.srcOff(it.src, j);
    holder.after = C.sourceAfter(j);
    // The source is switched off: whether its new VM is started is asked
    // here too (left off with it unless somebody chose otherwise).
    var asksStart = (off || !!j.source_found_off) && !it.manual;
    if (asksStart) holder.start_destination = !!j.start_destination;
    // Pausing writes during the final copy is chosen when the machine is
    // set up; it is offered here again, where the cutover is decided
    // (owner, 2026-12-10: "not sure where you show it"). Only where it
    // does something: a Linux agent, a VMware VM that keeps running.
    var canPause = canFreeze(m) && !m.boot_image && !off;
    if (canPause) holder.freeze = !!j.freeze;
    // Kept until the source is off the network: a Linux agent, with the
    // pause, when the source is shut down or disconnected (pausehold.go).
    var canHold = canPause && m.platform === 'linux';
    if (canHold) holder.pause_hold = C.pauseHoldWanted(j);
    // Preselected by hcimig (a database, an application group) and not
    // chosen by a person: said under the box, which can be unticked.
    var holdWhy = canHold && !(j.params || {}).pause_hold && j.pause_hold && j.pause_hold.preset;
    // Services that are stopped on the source for the final copy
    // (job setting stop_services, winsource.go): on Windows, where nothing
    // pauses the writes, and on a Linux with the agent, where a pause does
    // not close a database. Empty unless somebody names them.
    var canStop = C.stopsServices(it.src);
    var stopNames = function () { return C.svcNames(holder.stop_services, it.src); };
    if (canStop) { holder.stop_services = C.stopServices(j, it.src).join(', '); holder.stopNames = stopNames; }
    var list = el('ol', { class: 'cut-steps' });
    // Left running beside the new VM: the new VM looks for the source's
    // address before its start and the cutover waits when it answers
    // (unless that look is off for this machine or for the manager).
    var noLook = (j.params || {}).address_check === 'off' || (j.params || {}).address_check === 'warn' ||
      (!(j.params || {}).address_check && ((A.S && A.S.options) || {}).address_check === false);
    // Two Windows that are one computer of a domain: neither may stay on for weeks.
    var dom = oneAccount(it);
    var both = U.callout('warn', t(off ? 'cut.bothOff' : it.manual ? 'cut.keepManual' : cc && cc.new_address ? 'cut.bothOther' : noLook ? 'cut.bothOnNoLook' : 'cut.bothOn'), [dom === null ? null : el('p', { 'data-cut-domain': dom || '?' }, t(dom ? 'cut.both.domain' : 'cut.both.domainIf', { domain: dom })),
      // What it starts by itself is then done twice.
      cc && cc.scheduled ? el('p', { 'data-cut-jobs': String(cc.scheduled.n) }, t('due.both', { names: someNames(cc.scheduled, 'due.more') })) : null], { cls: 'cut-both callout-sm', role: 'status' });
    // Somebody works there: what they save after the final copy is lost, and
    // a shutdown closes what they have open.
    var ppl = C.peopleOn(it.src), pplOff = ppl ? el('span', null, ' ', t('cut.people.off')) : null;
    var signed = ppl ? el('span', null, t(ppl.people > 1 ? 'cut.people.many' : 'cut.people.one', { n: ppl.people }),
      ppl.active_at ? ' ' + t('cut.people.active', { ago: C.ago(ppl.active_at, Date.now()) }) : '', STOP(), t('cut.people.ask'), pplOff) : null;
    // The same for people who have its files open from their own computers.
    var fo = now ? C.filesOpen(it.src) : null, foAsk = el('span'), foCut = fo ? el('span', null, ' ', t('cut.files.cut')) : null;
    var files = fo ? el('span', { 'data-cut-files': fo.files }, t(!fo.computers ? 'cut.files.some' : fo.computers > 1 ? 'cut.files.many' : 'cut.files.one', { n: fo.computers, files: t(fo.files > 1 ? 'cut.files.n' : 'cut.files.n1', { n: fo.files }) }),
      ' ', foAsk, foCut) : null;
    var people = signed || files ? U.callout('warn', signed || files, signed && files ? el('p', null, files) : null, { cls: 'cut-people callout-sm', role: 'status' }) : null;
    // Jobs that it starts by itself and that a cutover now cuts into. (For a plan they stand under its time.)
    var due = now && cc && (cc.due || cc.own_times) ? el('div', { class: 'cut-time' }, dueSays(cc, 'due.now')) : null;
    // The reader works on the source itself: the connection ends with it. One who is signed in there alone is the reader.
    var here = false, hereBox = U.callout('warn', t('cut.here'), null, { cls: 'cut-here callout-sm', role: 'status' });
    var flow = cutFlow(it, holder, took);
    var idBox = el('div', { class: 'cut-id', 'data-cut-id': '1' });
    // What its users can open of earlier states of their files does not come along (manager: Job.Versions).
    var vers = j.versions ? el('p', { class: 'small muted', 'data-cut-versions': j.versions.states }, t(j.versions.states > 1 ? 'cut.versions.many' : 'cut.versions.one', { n: j.versions.states, from: C.day(j.versions.since) })) : null;
    // From the day on which its platform's licence ends, a source that is off stays off (manager/licences.go).
    var le = off ? null : j.licence_ends, licBox = !le ? null : C.ms(le.at) > Date.now() ? el('p', { class: 'cut-licence small muted' }, t('cut.licence', { at: C.day(le.at) }))
      : U.callout('warn', t('cut.licence.over', { at: C.day(le.at) }), null, { cls: 'cut-licence callout-sm', role: 'status' });
    var ask = off ? '' : noAsk(m), noAskBox = ask ? U.callout('warn', ask, null, { cls: 'callout-sm', role: 'status' }) : null;
    var show = function () {
      while (list.firstChild) list.removeChild(list.firstChild);
      var jj = Object.assign({}, j, canPause ? { freeze: !!holder.freeze } : {}, { start_destination: startsVM(j, holder), params: Object.assign({}, j.params || {},
        canPause ? { pause_hold: canHold && holder.pause_hold ? 'on' : 'off' } : {}, canStop ? { stop_services: holder.stop_services || '' } : {}) });
      if (hold) hold.hidden = !(holder.freeze && (holder.after === 'shutdown' || holder.after === 'disconnect'));
      C.cutoverSteps(jj, it.manual, C.hasAgent(it.src), holder.after, it.src).forEach(function (k) { list.appendChild(el('li', null, t(k))); });
      if (pause) pause.hidden = off || C.shutdownFirst(j, it.src, holder.after); // a VM that is off for the final copy has nothing to pause
      both.hidden = !(holder.after === 'keep' && (it.manual || startsVM(j, holder)));
      hereBox.hidden = !here || holder.after === 'keep';
      var alone = here && !!ppl && ppl.people < 2;
      if (signed) signed.hidden = alone;
      if (people) people.hidden = alone && !files;
      // Why stands with the machine's work already (roleCut), or nobody can save there any more.
      var told = C.netShut(j, it.src, holder.after) || ((cc && cc.roles) || []).some(function (r) { return r.kind === 'file-server'; });
      foAsk.textContent = t(signed && !alone ? 'cut.files.askToo' : told ? 'cut.files.askShort' : 'cut.files.ask');
      if (pplOff) pplOff.hidden = holder.after !== 'shutdown';
      if (foCut) foCut.hidden = holder.after !== 'shutdown' && holder.after !== 'disconnect';
      if (noAskBox) noAskBox.hidden = holder.after !== 'shutdown';
      if (licBox) licBox.hidden = holder.after !== 'shutdown';
      if (open) {
        var stops = stopNames().map(function (n) { return n.toLowerCase(); }), left = loose.filter(function (n) { return stops.indexOf(n.toLowerCase()) < 0; });
        open.hidden = !left.length;
        open.textContent = t('setup.stopSvcOpen', { names: left.join(', ') });
      }
      var runs = idRuns(it, holder.after);
      while (idBox.firstChild) idBox.removeChild(idBox.firstChild);
      if (runs) idBox.appendChild(U.callout('warn', runs + ' ' + t('kid.choose', { shut: t('after.shutdown') }), null, { cls: 'callout-sm', role: 'status' }));
      flow.show();
      if (holder.onAfter) holder.onAfter(); // what the choice means for the machine's role (roleCut)
      holder.stopLeft();
    };
    var radios = sourceAfterRadios(holder, 'after', m, show, off, C.offFirst(j, it.src));
    var start = asksStart ? el('div', { class: 'cut-pause', 'data-cut-start': '1' },
      U.checkbox(holder, 'start_destination', t('setup.start'), t('setup.startHint.off'), { key: 'cut-start', onChange: show })) : null;
    var pause = canPause ? el('div', { class: 'cut-pause', 'data-cut-pause': '1' },
      freezeBox(holder, m, j, { key: 'cut-freeze', onChange: show })) : null;
    var hold = canHold ? el('div', { class: 'cut-pause cut-hold', 'data-cut-hold': '1' },
      U.checkbox(holder, 'pause_hold', t('setup.pauseHold'), t('setup.pauseHoldHint'), { key: 'cut-pause-hold', onChange: show }),
      holdWhy ? el('p', { class: 'small muted', 'data-cut-hold-preset': '1' }, t('setup.pauseHoldPreset'), ' ', el('span', { class: 'server-text' }, C.managerText(holdWhy))) : null) : null;
    // Names found on the source by whatever looks at what it runs (C.svcOffered; what
    // writes to its disks, with how much: machine.writers) are offered, never preselected.
    var found = canStop ? C.svcOffered(it.src) : [];
    var writes = {}, others = [];
    if (canStop) (m.writers || []).forEach(function (w) { if (w.service) writes[w.service] = w.per_sec; else if (others.indexOf(w.program) < 0) others.push(w.program); });
    // What writes on a Windows and is no database that hcimig knows (roleCut says it of
    // those): whether it takes part in the shadow copy, nobody can say.
    var known = [];
    (m.roles || []).forEach(function (r) { known = known.concat(r.stop || []); });
    var loose = m.platform === 'windows' ? found.filter(function (n) { return n in writes && known.indexOf(n) < 0; }) : [];
    var open = loose.length ? el('p', { class: 'small', 'data-cut-stop-open': '1' }) : null;
    // stopLeft: offered is what was found and is neither in the field nor named by a note (roleCut: holder.stopSaid). A
    // database that systemd starts in instances (postgresql@15-main) is the one of the note (postgresql.service).
    var unit = function (n) { return n.toLowerCase().replace(/\.service$/, '').split('@')[0]; };
    var foundBox = found.length ? el('p', { class: 'small muted', 'data-cut-stop-found': found.join(',') }, t('setup.stopSvcFound'), ' ', found.map(function (n) {
      return el('button', { type: 'button', class: 'btn btn-quiet btn-sm', 'data-stop-add': n, on: { click: function () { holder.stopAlso([n]); } } }, n, writes[n] ? el('span', { class: 'muted' }, ' ' + t('setup.stopSvcRate', { rate: C.size(writes[n]) })) : null);
    })) : null;
    holder.stopLeft = function () {
      if (!foundBox) return;
      var has = stopNames().concat(holder.stopSaid || []).map(unit), left = 0;
      foundBox.querySelectorAll('button').forEach(function (b) { b.hidden = has.indexOf(unit(b.getAttribute('data-stop-add'))) >= 0; if (!b.hidden) left++; });
      foundBox.hidden = !left;
    };
    // stopSays: the notes about what has to be stopped, with the field for it.
    if (canStop) holder.stopSays = el('div', { class: 'cut-roles', 'data-cut-stop-says': '1', hidden: true });
    // stopAlso: these too, from a click beside the field or in a note (stopThem).
    holder.stopAlso = canStop ? function (names) {
      var have = stopNames();
      names.forEach(function (n) { if (have.map(function (x) { return x.toLowerCase(); }).indexOf(n.toLowerCase()) < 0) have.push(n); });
      holder.stop_services = have.join(', '); stopIn.value = holder.stop_services; show();
    } : null;
    var stopIn = canStop ? U.input(holder, 'stop_services', { placeholder: t('setup.stopSvcNone'), key: 'cut-stop-services', onInput: show }) : null;
    var stop = canStop ? el('div', { class: 'cut-pause cut-stop', 'data-cut-stop': '1' }, holder.stopSays,
      U.field(t('setup.stopSvc'), stopIn, { hint: t(C.stopsLate(j, it.src) ? 'setup.stopSvcHint.late' : m.platform === 'linux' ? 'setup.stopSvcHint.linux' : 'setup.stopSvcHint'), optional: true }), foundBox, open,
      others.length ? el('p', { class: 'small muted', 'data-cut-stop-other': others.join(',') }, t('setup.stopSvcOther', { names: others.join(', ') })) : null) : null;
    // Most machines need neither a pause nor a stop: one line, with what writes on this one. It is open where something of
    // it is chosen, where files can suffer without it, or where a note speaks of it (openFirst).
    var write = found.filter(function (n) { return n in writes; }).concat(others);
    var first = stop ? el('details', { class: 'fold cut-first', 'data-cut-first': '1', open: holder.freeze || holder.pause_hold || stopNames().length || loose.length ? '' : null },
      el('summary', null, icon('next', 'fold-icon'), el('span', null, t(canPause ? 'cut.first' : 'cut.first.stop'), write.length ? el('span', { class: 'muted small', 'data-cut-writes': write.join(',') }, ' ' + t('cut.first.writes', { names: write.join(', ') })) : null)),
      el('div', { class: 'fold-body' }, pause, hold, stop)) : null;
    holder.openFirst = function () { if (first) first.setAttribute('open', ''); };
    show();
    holder.redraw = show; // for a note in the dialog that changed a setting (macNote)
    worksOn(function (w) { if (here !== (!!w && w.job === j.id)) { here = !here; show(); } });
    // Ticks the pause from outside (momentCut offers it as the way on).
    var pauseNow = canPause ? function () { var c = pause.querySelector('input'); holder.freeze = c.checked = true; holder.openFirst(); show(); } : null;
    return { list: list, flow: flow.node, details: afterDetails(m, off, C.offFirst(j, it.src)), pauseNow: pauseNow, ask: el('fieldset', { class: 'fs fs-inner cut-source', 'data-cut-source': '1' },
      el('legend', { class: 'field-label' }, t('cut.afterTitle', { name: (it.src && it.src.name) || it.name })), hereBox, people, due, radios, noAskBox, licBox, idBox, vers, first || [pause, hold], start, both) };
  }
  // fold: details folded by default whose open state survives the page
  // being redrawn by a live update (A.folds, by key).
  function fold(key, summary, body, cls, iconName) {
    A.folds = A.folds || {};
    var d = el('details', { class: 'fold' + (cls ? ' ' + cls : ''), open: A.folds[key] ? '' : null, 'data-fold': key },
      el('summary', null, icon(iconName || 'next', 'fold-icon'), el('span', null, summary)), el('div', { class: 'fold-body' }, body));
    d.addEventListener('toggle', function () { A.folds[key] = !!d.open; });
    return d;
  }
  // cutFold: the full list of steps and what each choice does, folded.
  function cutFold(sc, extra) {
    return el('details', { class: 'fold cut-fold' }, el('summary', null, icon('list', 'fold-icon'), el('span', null, t('cut.allSteps'))),
      el('div', { class: 'fold-body' }, sc.list, extra || null, sc.details));
  }
  // saveSourceAfter records the choice made in a dialog when it differs
  // from what the job holds; the cutover is not started when that fails.
  function saveSourceAfter(j, after, holder) {
    // The pause, and the start of the new VM, chosen in the dialog, when they differ from the job's.
    var ch = {}, some = false;
    if (holder && typeof holder.freeze === 'boolean' && holder.freeze !== !!j.freeze) { ch.freeze = holder.freeze; some = true; }
    if (holder && typeof holder.pause_hold === 'boolean' && holder.pause_hold !== C.pauseHoldWanted(j)) { ch.pause_hold = holder.pause_hold; some = true; }
    if (holder && typeof holder.start_destination === 'boolean' && holder.start_destination !== !!j.start_destination) { ch.start_destination = holder.start_destination; some = true; }
    if (holder && holder.pair && holder.pair_off !== !!holder.pair.off) { ch.pair_wait = !holder.pair_off; some = true; }
    if (holder && holder.hand && holder.start_by_hand === !!holder.hand.off) { ch.start_by_hand = holder.start_by_hand; some = true; }
    // The services to stop for the final copy, when the list differs.
    if (holder && typeof holder.stop_services === 'string') {
      var want = holder.stopNames();
      if (want.join(',') !== String((j.params || {}).stop_services || '')) { ch.stop_services = want; some = true; }
    }
    var fz = some
      ? api('/api/jobs/' + enc(j.id) + '/settings?arg=' + enc(JSON.stringify(ch)), { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; })
      : Promise.resolve(true);
    return fz.then(function (ok) {
      if (!ok) return false;
      if (!after || after === j.source_after) return true;
      return api('/api/jobs/' + enc(j.id) + '/source-after?arg=' + enc(after), { method: 'POST' })
        .then(function () { return true; }, function (e) { failToast(e, 'err.sourceAfter'); return false; });
    });
  }
  // cutoverCheck: what a cutover chosen now would do (GET .../cutover-check,
  // round 9); null when the manager has no such call.
  function cutoverCheck(j) {
    return api('/api/jobs/' + enc(j.id) + '/cutover-check').then(function (c) { return c && c.job ? c : null; }, function () { return null; });
  }
  var NOT_NOW = [[/^the cutover has started/, 'cc.nn.started'], [/^a copy is running/, 'cc.nn.copying'], [/^the machine is not copied/, 'cc.nn.notReady'], [/^the source is not reporting/, 'cc.nn.source'], [/^the new VM is not reporting/, 'cc.nn.receiver']];
  function notNowText(m) {
    for (var i = 0; i < NOT_NOW.length; i++) if (NOT_NOW[i][0].test(m || '')) return t(NOT_NOW[i][1]);
    return C.managerText(m);
  }
  // cutCheckBlock: the steps a cutover now runs, in order, with their time,
  // and what the record of this source means for it.
  function cutCheckBlock(cc, it) {
    var off = C.srcOff(it.src, it.job), fc = cc.forecast || {}, steps = cc.steps || [], job = ((A.S && A.S.jobs) || []).filter(function (x) { return x.id === cc.job; })[0];
    // Why everything is compared first: the record is gone, it is to be checked by choice, or it is not proven.
    var compareWhy = (job && job.record_lost) || fc.record !== 'checked' ? 'cc.checkedWhy.none' : fc.record_proven ? 'cc.checkedWhy.chosen' : 'cc.checkedWhy';
    var took = fc.seconds > 0 ? C.duration(fc.seconds + (fc.up_seconds || 0)) : '', cmp = fc.compare_seconds > 0 ? C.duration(fc.compare_seconds) : '';
    var line = function (st) {
      if (st === 'compare') return t(ofOff(cmp ? 'cc.step.compare' : 'cc.step.compareUnknown', off), { took: cmp });
      if (st === 'first') return t(ofOff('cc.step.first', off));
      // A new VM that a person starts: the downtime does not end with the cutover.
      var hand = !off && (it.manual || !(it.job || {}).start_destination);
      if (st === 'final') return t(ofOff(took ? 'cc.step.final' : 'cc.step.finalUnknown', off) + (hand ? '.hand' : ''), { took: hand && took ? C.duration(fc.seconds) : took });
      return t(ofOff('cc.step.catch-up', off));
    };
    var ago = fc.last_copy_at ? C.ago(fc.last_copy_at, Date.now()) : '';
    return el('div', { class: 'cc-block', 'data-cutover-check': cc.can ? 'can' : 'not-now' },
      cc.record_wrong ? recordWrongCallout(cc.record_wrong, true, job, cc.forecast) : null,
      // SCP was asked before the confirmation: its refusal in its own
      // words with what to do, or one quiet line that it would take it.
      cc.scp ? el('div', { 'data-cc-scp': 'refused' }, U.problem(t('cc.scp.title'), cc.scp, SC.scpTodo(cc.scp))) : null,
      !cc.can && !cc.scp ? U.callout('warn', asSentence(notNowText(cc.not_now)), null, { cls: 'callout-sm', icon: 'alert' }) : null,
      // What a cutover would do says nothing to who cannot start one.
      !cc.can ? null : [
      cc.scp_asked ? el('p', { class: 'small muted', 'data-cc-scp': 'ok' }, icon('check'), ' ', t('cc.scp.ok')) : null,
      steps.length ? el('div', null, el('p', { class: 'fold-sub' }, t('cc.steps')),
        el('ol', { class: 'cc-steps small', 'data-cc-steps': steps.join(',') }, steps.map(function (st) { return el('li', { 'data-cc-step': st }, line(st)); }))) : null,
      // The list above already says the two steps and their times: under it only why the first one is there.
      fc.compare_first ? el('p', { class: 'small' + (steps.length ? ' muted' : ''), 'data-cc-checked': '1' }, (steps.length ? '' : t(ofOff(cmp && took ? 'cc.checked' : 'cc.checkedNoTime', off), { compare: cmp, took: took }) + ' ') + t(compareWhy)) : null,
      ago ? el('p', { class: 'small muted', 'data-cc-age': String(fc.last_copy_age_s || 0) }, t('cc.lastCopy', { ago: ago })) : null,
      addressCut(cc)]);
  }
  // repNote: a service that replicates with other machines (DFS
  // Replication, etcd, a database with a standby). What counts is what they
  // get from the source after the final copy: nothing when the source is off
  // or off the network first, when its writes stay paused until it is, or
  // when the service is stopped for it. The dialog has the field for that
  // where holder.stop_services is set (cutSource).
  function repNote(r, it, holder, off) {
    var unit = function (s) { return s.toLowerCase().replace(/\.service$/, ''); }, stop = r.stop || [];
    var field = typeof holder.stop_services === 'string', named = field ? holder.stopNames().map(unit) : [];
    var held = holder.freeze && holder.pause_hold && (holder.after === 'shutdown' || holder.after === 'disconnect');
    var clean = stop.length > 0 && stop.every(function (s) { return named.indexOf(unit(s)) >= 0; });
    var kept = off || held || C.disconnectFirst(it.job, it.src, holder.after) || clean;
    // A standby and a cluster's node take what they lack from the others.
    var key = r.link === 'follows' || r.link === 'node' ? r.link : kept ? 'safe' : !stop.length ? 'noStop' : field ? 'stopField' : 'stop';
    return el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, sentences([t('role.rep.' + key, { what: r.label || r.kind, stop: stop.join(', ') }),
      r.old_tables && !off && !clean ? t('role.db.old', { n: r.old_tables }) : null, secondNote(r)])), key === 'stopField' ? stopThem(stop, holder) : null);
  }
  // stopThem: the button of a note that names services: one click puts them into the field for what is stopped for the
  // final copy (cutSource). null where the dialog has no such field.
  function stopThem(names, holder) {
    return holder.stopAlso && names.length ? el('button', { type: 'button', class: 'btn btn-secondary btn-sm', 'data-stop-them': names.join(','), on: { click: function () { holder.stopAlso(names); } } }, t('role.stopThem')) : null;
  }
  // standWho: the servers that take over while this one is off, by name as far as they are known.
  function standWho(r) { return (r.with || []).join(', ') || t('role.stand.other'); }
  // standNote: who does the work of this server while it is off (manager/standin.go): that this is as it should be,
  // and what to do for it where there is something.
  function standNote(r, holder) {
    var kind = r.shared_disks ? 'disks' : r.kind.slice('stand-in-'.length), at = (r.addrs || []).join(', ');
    return el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, t('role.stand.' + kind, { with: standWho(r), name: r.name, addrs: at }),
      kind === 'cluster' && at ? ' ' + t('role.stand.move', { addrs: at }) : null,
      kind === 'cluster' && holder.after === 'disconnect' ? ' ' + t('role.stand.cut', { shut: t('after.shutdown'), cut: t('after.disconnect') }) : null));
  }
  // secondNote: of a database (or DRBD) with a second copy on a server that could take over by itself.
  function secondNote(r) { return r.takes_over ? t('role.stand.data', { with: standWho(r) }) : null; }
  // licenceNote: what a licence service asks for at this cutover, by what its licence is bound to as far as its file
  // says it (r.bound, manager/licence.go).
  function licenceNote(r, cc, it, holder) {
    var one = r.bound === 'card' ? macNote(it, cc.keep_mac_for, 'cut-keep-mac', holder.redraw) : r.bound === 'id' ? idNote(it, cc.keep_uuid_for, 'cut-keep-uuid', holder.redraw) : null;
    if (one) return one;
    var known = r.bound && HC.hasText('role.licence.' + r.bound), off = holder.after === 'shutdown' || holder.after === 'disconnect';
    // Released on the source, where its maker asks for that: when, by what is chosen for the source below. One that is switched off already: nothing to choose.
    var when = known || ((it.src || {}).machine || {}).boot_image || it.platform === 'image' || C.srcOff(it.src, it.job) ? '' : ' ' + t(off ? 'role.licence.off' : 'role.licence.runs', { keep: t('after.keep') });
    return el('p', { class: 'plan-note', 'data-role': r.kind, 'data-bound': r.bound || null }, icon('info'),
      el('span', null, asSentence((known ? t('role.licence.' + r.bound, { what: r.name, mac: r.mac }) : t('role.licence', { what: C.managerText(r.label || r.kind) })) + when)));
  }
  // macNote: the new VM needs the MAC addresses of its source (k, the manager's keep_mac_for) and does not get them as it
  // is set up (keepNote).
  function macNote(it, k, key, said) {
    return k ? keepNote(it, k, { set: 'keep_mac', mark: 'data-keep-mac', button: 'setup.keepMac', got: 'kmac.on', not: k.by === 'platform' ? 'kmac.platform' : '',
      why: k.why === 'licence' ? t('kmac.licence', { what: k.what, card: k.card }) : k.why === 'dhcp' ? t('kmac.dhcp', { ip: k.what }) : k.what ? t('kmac.system', { what: k.what, card: k.card }) : t('kmac.any') }, key, said) : null;
  }
  // idNote: the same of the hardware id (keep_uuid_for).
  function idNote(it, k, key, said) {
    return k ? keepNote(it, k, { set: 'keep_uuid', mark: 'data-keep-uuid', button: 'setup.keepUuid', got: 'kid.on', not: k.by === 'settings' ? '' : 'kid.' + k.by, why: t('kid.licence', { what: k.what }) }, key, said) : null;
  }
  // keepNote: why the new VM needs what w is about, and the one button that changes that; where hcimig cannot give it
  // (w.not), what to do instead. null: it gets it. said: in a dialog, which stays open and then says that it gets it.
  function keepNote(it, k, w, key, said) {
    if (k.on && !k.now) return null;
    var j = it.job, a = { class: 'plan-note' }, ch = {};
    a[w.mark] = k.now ? 'on' : k.why || 'licence';
    if (k.now) return el('p', a, icon('check'), el('span', null, t(w.got)));
    ch[w.set] = true;
    var keep = function () {
      return api('/api/jobs/' + enc(j.id) + '/settings?arg=' + enc(JSON.stringify(ch)), { method: 'POST' }).then(function () {
        U.toast(t('jset.saved'), 'ok');
        if (said) {
          k.on = k.now = j[w.set] = true;
          if (w.set === 'keep_uuid') j.gets_uuid = {};
          said();
        }
        refreshJob(j.id);
      }, function (e) { failToast(e, 'err.action'); });
    };
    return el('p', a, icon('info'), el('span', null, w.why + (w.not ? ' ' + t(w.not) : '')),
      !w.not && AC.canAct() && !isOffline() ? button(t(w.button), { variant: 'secondary', size: 'sm', key: key, onClick: keep }) : null);
  }
  // idRuns: the source has to be shut down for the hardware id that the new VM gets, and is not, with what is chosen for it
  // ('': it is, or the new VM does not get the id).
  function idRuns(it, after) {
    var m = (it.src || {}).machine || {};
    return it.job.gets_uuid && after !== 'shutdown' && !m.boot_image && !C.srcOff(it.src, it.job) ? t('kid.runs') : '';
  }
  // roleCut: what the machine was found to be (a domain controller, a
  // database server: cutover-check's roles) and what that means for the
  // cutover as it is chosen in this dialog. Shown only for a machine with
  // such a role. A domain controller whose source would run on past the
  // final copy needs the person's word: a box, asked for before the
  // dialog is taken.
  var LINUX_DB = ['postgresql', 'mysql', 'oracle', 'mongodb', 'database', 'redis'];
  function roleCut(cc, it, holder) {
    var roles = (cc && cc.roles) || [], rh = (cc && cc.role_hold) || null;
    if (!roles.length) return null;
    var j = it.job, m = (it.src && it.src.machine) || {};
    var box = el('div', { class: 'cut-roles', 'data-cut-roles': roles.map(function (r) { return r.kind; }).join(',') });
    holder.roleAck = !!(rh && rh.accepted);
    // With the agent inside it: its directory service is stopped for the final copy, and it goes off after that (manager/roles.go, dcStopped).
    var stopDC = (rh && rh.safe_stop) || [];
    // allNamed: these services are all among those to stop, as the field has them now.
    var allNamed = function (stop) {
      var named = C.svcNames(holder.stop_services, it.src).map(function (n) { return n.toLowerCase(); });
      return stop.length > 0 && stop.every(function (s) { return named.indexOf(s.toLowerCase()) >= 0; });
    };
    var still = function () { return allNamed(stopDC) && (holder.after === 'shutdown' || holder.after === 'disconnect'); };
    var safe = function () { return !rh || (rh.safe_after || []).indexOf(holder.after) >= 0 || still(); };
    // put: a note about a service that has to be stopped, or is, stands with the field for it (sourceChoice).
    var asked = false, says = holder.stopSays, put = function (r, note) {
      (says && (note.querySelector('[data-stop-them]') || allNamed(r.stop || [])) ? says : box).appendChild(note);
    };
    var show = function () {
      while (box.firstChild) box.removeChild(box.firstChild);
      while (says && says.firstChild) says.removeChild(says.firstChild);
      var off = C.shutdownFirst(j, it.src, holder.after) || !!m.boot_image || C.srcOff(it.src, j);
      roles.forEach(function (r) {
        if (r.kind === 'domain-controller') {
          var ok = safe(), dir = C.directory(j, it.src, holder.after, stopDC);
          var c = U.callout(ok ? 'info' : 'bad', t('role.dc.title'), [
            el('p', { class: 'small' }, t(!rh ? 'role.dc.off' : still() ? (dir === 'last' ? 'role.dc.safe.last' : 'role.dc.safe.stopped') : ok ? 'role.dc.safe.' + holder.after : 'role.dc.unsafe')),
            still() && dir === 'stopped' ? el('p', { class: 'small' }, t('role.dc.stopped', { stop: stopDC.join(' ') })) : null,
            ok ? null : el('p', { class: 'small' }, t((rh.safe_after || []).length ? 'role.dc.way.choose' : stopDC.length ? 'role.dc.way.stop' : 'role.dc.way.none', { stop: stopDC.join(', ') })),
            ok || (rh.safe_after || []).length || allNamed(stopDC) ? null : stopThem(stopDC, holder),
            ok ? null : U.checkbox(holder, 'roleAck', t('role.dc.ack'), null, { key: 'cut-role-ack' })], { cls: 'callout-sm', icon: ok ? 'info' : 'alert' });
          c.setAttribute('data-role-dc', ok ? 'safe' : 'word');
          box.appendChild(c);
          return;
        }
        if (r.kind === 'licence-service') {
          box.appendChild(licenceNote(r, cc, it, holder));
          return;
        }
        if (/^stand-in-/.test(r.kind)) {
          box.appendChild(standNote(r, holder));
          return;
        }
        // Two machines that do the same work (callsahead.go): only where both would run.
        if (r.kind === 'works-with' && !(holder.after === 'keep' && !C.srcOff(it.src, j) && (it.manual || startsVM(j, holder)))) return;
        if (r.kind === 'attached') { // what is plugged into it: what to do is said here (manager/attached.go, attachedCut)
          box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, t(HC.hasText('role.attached.' + r.name) ? 'role.attached.' + r.name : 'role.attached.usb', { what: r.label }))));
          return;
        }
        if (['orders', 'silent', 'sign-in', 'certificate', 'program', 'far', 'new-address', 'new-site', 'works-with'].indexOf(r.kind) >= 0) {
          // The same machines as in the note above it: named once.
          var same = r.kind === 'works-with' && roles.some(function (x) { return x.kind === 'new-address' && x.label === r.label; });
          box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, t(same ? 'role.works-with.same' : 'role.' + r.kind, { what: r.label, to: r.name, where: t('pre.title') }))));
          if (r.all && !same) box.appendChild(fold('role-' + r.kind + '-' + j.id, t('role.calls.all', { n: r.all.length }), el('ul', { class: 'dialog-list' }, r.all.map(function (x) { return el('li', null, x); })), 'fold-quiet'));
          return;
        }
        if (r.partners && r.state !== 'stopped') {
          put(r, repNote(r, it, holder, off));
          return;
        }
        if (r.kind === 'file-server') {
          var fs = (r.stop || []).join(', '), fsKey = C.netShut(j, it.src, holder.after) ? 'role.files.shut' : allNamed(r.stop || []) ? 'role.files.stopped' : C.netShutReady(j, it.src) ? 'role.files.open' : 'role.files.stop';
          box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null,
            t(fsKey, { stop: fs })), /(open|stop)$/.test(fsKey) ? stopThem(r.stop || [], holder) : null));
          return;
        }
        var field = C.stopsServices(it.src), linux = !/windows/i.test(m.os || (it.src && it.src.os) || '') && LINUX_DB.indexOf(r.kind) >= 0;
        var stop = (r.stop || []).length ? (!field && linux ? 'systemctl stop ' + r.stop.join(' ') : r.stop.join(', ')) : '';
        var old = r.old_tables && r.state !== 'stopped' && !off && !(stop && allNamed(r.stop));
        // A machine with the agent has the field for it right below (sourceChoice): the note points there, it does not ask for hand work.
        // Redis confirms from memory: a pause of the writes does not help it, a clean stop does.
        var key = r.kind === 'failover-cluster' ? 'role.cluster' : r.kind === 'sap' ? 'role.sap' : r.kind === 'iscsi' ? (r.copied ? 'role.iscsi.copied' : 'role.iscsi') + (off || holder.after !== 'keep' ? '.off' : '') : r.kind === 'by-hand' ? 'role.byHand' : r.kind === 'vm-host' ? 'role.vmHost' : r.state === 'stopped' && !off ? 'role.db.stopped' : r.kind === 'redis' && !off ? (field ? (stop ? 'role.mem.stopField' : 'role.mem.stopFieldNone') : 'role.mem.shut') : off ? 'role.db.off' : field ? (stop ? 'role.db.stopField' : 'role.db.stopFieldNone') : stop ? 'role.db.stop' : 'role.db.noStop';
        if (/stopField$/.test(key) && allNamed(r.stop || [])) key = 'role.db.willStop';
        put(r, el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, sentences([t(key, { what: r.kind === 'by-hand' ? C.managerText(r.label) : r.label || r.kind, stop: stop }), old ? t('role.db.old', { n: r.old_tables }) : null, secondNote(r)])), /stopField$/.test(key) ? stopThem(r.stop, holder) : null));
      });
      box.hidden = !box.firstChild;
      if (says) says.hidden = !says.firstChild;
      var said = function (b) { return b ? Array.from(b.querySelectorAll('[data-stop-them]')).map(function (x) { return x.getAttribute('data-stop-them'); }) : []; };
      holder.stopSaid = said(box).concat(said(says)).join(',').split(',').filter(Boolean);
      // The field is in sight where a note names a service for it; once, so a person can close it.
      var asks = holder.stopSaid.length > 0 || !!(says && says.firstChild);
      if (asks && !asked) holder.openFirst();
      asked = asks;
      holder.stopLeft();
    };
    show();
    holder.onAfter = show;
    return { node: box,
      // missing: the word is needed and not given. give: record it before the cutover is asked for.
      missing: function () { return !!rh && !safe() && !holder.roleAck; },
      give: function () {
        if (!rh || safe() || !holder.roleAck || rh.accepted) return Promise.resolve(true);
        return api('/api/jobs/' + enc(j.id) + '/accept-role?arg=domain-controller', { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
      } };
  }
  // liveCut: the last copy of a Windows machine read volumes while
  // Windows ran, without a shadow copy (cutover-check's live_hold). The
  // cutover is refused unless the person gives their word: a box, asked
  // for before the dialog is taken, as for a domain controller.
  function liveCut(cc, j, holder) {
    var lh = (cc && cc.live_hold) || null;
    if (!lh) return null;
    holder.liveAck = !!lh.accepted;
    var vols = (lh.volumes || []).join('; '), at = C.when(lh.at, Date.now());
    var node = lh.accepted
      ? U.callout('warn', t('live.title'), el('p', { class: 'small' }, t('live.accepted', { at: at, vols: vols, who: lh.accepted_by || '—' })), { cls: 'callout-sm', icon: 'info' })
      : U.callout('bad', t('live.title'), [el('p', { class: 'small' }, t(lh.no_shadow ? 'live.unsafeFs' : 'live.unsafe', { at: at, vols: vols })),
        U.checkbox(holder, 'liveAck', t('live.ack'), null, { key: 'cut-live-ack' })], { cls: 'callout-sm', icon: 'alert' });
    node.setAttribute('data-live-hold', lh.accepted ? 'accepted' : 'word');
    return { node: node,
      missing: function () { return lh.holds && !holder.liveAck; },
      give: function () {
        if (!lh.holds || !holder.liveAck) return Promise.resolve(true);
        return api('/api/jobs/' + enc(j.id) + '/accept-live?arg=yes', { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
      } };
  }
  // asIsCut: a system hcimig copies and cannot adapt (cutover-check's
  // not_adapted: its name, "?" when none was recognised on the copied
  // disks). What to prepare stands on the page, under the pre-check.
  // Of a router, whose ports hang on the MAC addresses, the button for them as well.
  function asIsCut(cc, it, holder) {
    var os = cc && cc.not_adapted, k = os && cc.keep_mac_for, box = null;
    if (!os) return null;
    var draw = function () { var n = macNote(it, k, 'cut-keep-mac', function () { holder.redraw(); draw(); }); if (box) box.parentNode.replaceChild(n, box); box = n; };
    if (k && k.why === 'system') draw();
    var n = U.callout('warn', os === '?' ? t('cut.asis.unseen') : t('cut.asis.title', { os: os }), [t('cut.asis.body', { where: t('pre.title') }), box], { cls: 'callout-sm', icon: 'info' });
    n.setAttribute('data-cut-asis', os);
    return n;
  }
  // leaseCut: its address comes from DHCP, and with another MAC address the new VM may get another one (manager/lease.go).
  function leaseCut(cc, it) {
    var k = cc && cc.keep_mac_for, box = el('div');
    if (!k || k.why !== 'dhcp' || k.on) return null;
    var draw = function () { if (box.firstChild) box.removeChild(box.firstChild); box.appendChild(macNote(it, k, 'cut-keep-mac', draw)); };
    draw();
    return box;
  }
  // stayList: disks a machine uses and no copy has (machine.stay_behind; a
  // Nutanix VM's disks on a volume group), one part for everything that holds some.
  function stayList(disks) {
    var by = {}, order = [];
    (disks || []).forEach(function (d) {
      var on = d.on || '';
      if (!by[on]) { by[on] = { n: 0, size: 0 }; order.push(on); }
      by[on].n++; by[on].size += d.size || 0;
    });
    return order.map(function (on) {
      return t(by[on].size ? 'stay.list' : 'stay.listNoSize', { disks: t('common.disks', { n: by[on].n }), size: C.size(by[on].size), on: on });
    }).join(', ');
  }
  function srcStays(it) { return ((it.src || {}).machine || {}).stay_behind || []; }
  // stayCut: the cutover of such a machine is refused until the person says
  // that they stay behind on purpose (cutover-check's stay_hold).
  function stayCut(cc, j, holder) {
    var sh = (cc && cc.stay_hold) || null;
    if (!sh) return null;
    holder.stayAck = !!sh.accepted;
    var node = U.callout(sh.accepted ? 'warn' : 'bad', t('stay.title', { list: stayList(sh.disks) }), sh.accepted
      ? el('p', { class: 'small' }, t('stay.accepted', { who: sh.accepted_by || '—' }))
      : [el('p', { class: 'small' }, t('stay.unsafe')), U.checkbox(holder, 'stayAck', t('stay.ack'), null, { key: 'cut-stay-ack' })], { cls: 'callout-sm', icon: sh.accepted ? 'info' : 'alert' });
    node.setAttribute('data-stay-hold', sh.accepted ? 'accepted' : 'word');
    return { node: node,
      missing: function () { return sh.holds && !holder.stayAck; },
      give: function () {
        if (!sh.holds || !holder.stayAck) return Promise.resolve(true);
        return api('/api/jobs/' + enc(j.id) + '/accept-stay-behind?arg=yes', { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
      } };
  }
  // addedCut: disks that the source got after the set-up (cutover-check's disks_added). No copy has them.
  function addedCut(cc) {
    var l = (cc && cc.disks_added) || [];
    if (!l.length) return null;
    var c = U.callout('warn', t('cut.added', { list: l.map(function (d) { return d.name + ' (' + C.size(d.bytes) + ')'; }).join(', ') }), el('p', { class: 'small' }, t('cut.addedDo', { remove: t('act.remove') })), { cls: 'callout-sm', icon: 'info' });
    c.setAttribute('data-cut-added', String(l.length));
    return c;
  }
  // addrInUse: other machines that have an address the new VM is to get, as its boot image saw it before any cutover
  // (manager/addrahead.go). A cutover waits for them, unless a person has said that it need not.
  function addrInUse(j) { return j && j.state !== 'done' && j.state !== 'cutover' && (j.addr_ahead || {}).taken || []; }
  function inUseNames(l) { return l.map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', '); }
  function addrPlace() { return '"' + t('addr.title') + '"'; }
  // takenNote: the same on the machine's page. Where a cutover waits already, its own line says so.
  function takenNote(it) {
    var j = it.job, l = addrInUse(j);
    if (!l.length || j.cutover_waits || C.planned(j) && j.plan_wait) return null;
    return el('p', { class: 'plan-note tone-warn', 'data-address-taken': j.addr_ahead.accepted_at ? 'accepted' : 'waits' }, icon('alert'),
      el('span', null, sentences([t('ahead.title', { ips: inUseNames(l) }), t('ahead.do', { title: addrPlace(), where: t('detail.settings') }), j.addr_ahead.accepted_at ? '' : t('ahead.waits')])));
  }
  // takenCut: the same in the Cut over dialog, where a person can choose not to wait (cutover-check's address_taken).
  function takenCut(cc, j, holder) {
    var a = (cc && cc.address_taken) || null, l = (a && a.taken) || [];
    if (!l.length) return null;
    var was = holder.takenAck = !!a.accepted_at;
    var node = U.callout('warn', t('ahead.title', { ips: inUseNames(l) }), [
      el('p', { class: 'small' }, t('ahead.cut', { title: addrPlace(), where: t('detail.settings') })),
      U.checkbox(holder, 'takenAck', t('ahead.ack'), null, { key: 'cut-taken-ack' })], { cls: 'callout-sm', icon: 'alert' });
    node.setAttribute('data-address-taken', was ? 'accepted' : 'waits');
    return { node: node, missing: function () { return false; }, // without the tick it waits
      give: function () {
        if (!!holder.takenAck === was) return Promise.resolve(true);
        return api('/api/jobs/' + enc(j.id) + '/accept-address?arg=' + (holder.takenAck ? 'yes' : 'no'), { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
      } };
  }
  // momentCut: a final copy of this running machine would not show it (a Windows
  // one: its volumes without a shadow copy) as it was at one moment, because the
  // writes to its disks are not recorded, or the last final copy ended on that (cutover-check's
  // moment_hold). The ways on are both here: its writes paused at the end of
  // the final copy (the box below, ticked from here), or the person's word to
  // cut over as it is; only that when the writes were paused (mh.paused). A
  // pause that the agent would end before that copy is through (mh.pause_needs_s)
  // is asked about by itself.
  function momentCut(cc, j, holder, pauseNow) {
    var mh = (cc && cc.moment_hold) || null;
    if (!mh) return null;
    holder.momentAck = !!mh.accepted;
    holder.pauseAck = !!mh.pause_accepted;
    holder.openFirst(); // it speaks of the pause
    var box = el('div', { class: 'cut-roles' }), at = C.when(mh.at, Date.now()), before = holder.onAfter;
    var helps = function () { return holder.freeze && !mh.paused; };
    var short = function () { return helps() && mh.pause_needs_s > 0 && !mh.pause_accepted; };
    var show = function () {
      while (box.firstChild) box.removeChild(box.firstChild);
      var state = short() ? 'short' : helps() ? 'paused' : mh.accepted ? 'accepted' : 'word', title = t(mh.tried ? 'moment.titleTried' : 'moment.title');
      var c = state === 'short' ? U.callout('bad', t('moment.titleShort'), [
          el('p', { class: 'small' }, t('moment.short', { took: C.duration(mh.pause_needs_s), max: mh.pause_max })),
          el('p', { class: 'small' }, t('moment.shortDo', { n: Math.floor(mh.pause_needs_s * 1.5 / 600) * 10 })),
          U.checkbox(holder, 'pauseAck', t('moment.ackShort'), null, { key: 'cut-pause-ack' })], { cls: 'callout-sm', icon: 'alert' })
        : state === 'paused' ? U.callout('info', title, el('p', { class: 'small' }, t(mh.tried ? 'moment.paused' : 'moment.pausedAll')), { cls: 'callout-sm', icon: 'info' })
        : U.callout(mh.holds ? 'bad' : 'warn', title, [
          el('p', { class: 'small' }, t(mh.tried ? 'moment.tried' : 'moment.known', { at: at })),
          el('p', { class: 'small server-text' }, asSentence(C.managerText(mh.why))),
          mh.accepted ? el('p', { class: 'small' }, t('moment.accepted', { who: mh.accepted_by || '—' }))
            : U.checkbox(holder, 'momentAck', t('moment.ack'), null, { key: 'cut-moment-ack' })],
        { cls: 'callout-sm', icon: mh.accepted ? 'info' : 'alert', actions: pauseNow && !mh.paused ? [U.button(t('moment.pause'), { variant: 'secondary', size: 'sm', key: 'cut-moment-pause', onClick: pauseNow })] : null });
      c.setAttribute('data-moment-hold', state);
      box.appendChild(c);
    };
    show();
    holder.onAfter = function () { if (before) before(); show(); };
    return { node: box,
      missing: function () {
        if (short()) return !holder.pauseAck && 'moment.shortNeeded';
        return (mh.holds || mh.pause_needs_s > 0) && !holder.freeze && !holder.momentAck;
      },
      give: function () {
        var word = short() ? holder.pauseAck && 'pause' : !helps() && holder.momentAck && !mh.accepted && 'yes';
        if (!word) return Promise.resolve(true);
        return api('/api/jobs/' + enc(j.id) + '/accept-live?arg=' + word, { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
      } };
  }
  // cutWords: what the Cut over and the Plan dialog ask a person's word for,
  // each with its note, what is missing, and its record with the manager
  // before the cutover is asked for.
  function cutWords(cc, it, holder, sc) {
    var role = roleCut(cc, it, holder), live = liveCut(cc, it.job, holder), moment = momentCut(cc, it.job, holder, sc.pauseNow);
    var all = [[emptyNote(it.job, (cc || {}).empty_hold, holder), 'newdisk.ackNeeded'], [stayCut(cc, it.job, holder), 'stay.ackNeeded'], [takenCut(cc, it.job, holder)], [live, 'live.ackNeeded'], [moment, 'moment.ackNeeded'], [role, 'role.dc.ackNeeded']].filter(function (w) { return w[0]; });
    var asks = function () { return all.filter(function (w) { return w[0].missing(); })[0]; };
    return { nodes: all.map(function (w) { return w[0].node; }), // the role's right above the choice it depends on
      missing: function () { var m = asks(), k = m && m[0].missing(); return m ? t(k === true ? m[1] : k) : false; },
      at: function () { var m = asks(); return m && m[0].node.querySelector('input'); }, // the box of what is missing
      give: function () { return all.reduce(function (z, w) { return z.then(function (go) { return go ? w[0].give() : false; }); }, Promise.resolve(true)); } };
  }
  // pairBox: of two machines that stand in for each other one waits for the other (manager/pairs.go), unless the box says
  // that both can be off at the same time. p: the other one, off: how the box is set at first; say: the text to it.
  function pairBox(p, off, holder, say) {
    var text = el('span'), show = function () { text.textContent = say(holder.pair_off); };
    holder.pair = p; holder.pair_off = off;
    show();
    return el('div', { class: 'cut-pause', 'data-cut-pair': p.name || '?' }, el('p', { class: 'plan-note' }, icon('clock'), text),
      U.checkbox(holder, 'pair_off', t('cut.pair.off'), null, { key: 'cut-pair-off', onChange: show }));
  }
  // pairCut: the other one is away for its own cutover: this one waits and starts by itself. One that is not ready to do
  // that is cut over later, or without waiting. noWait: the person asked for that already.
  function pairCut(cc, j, holder, noWait) {
    var p = cc && cc.pair, waits = j.state === 'synced';
    if (!p || !p.waits) return null;
    return { node: pairBox(p, noWait || !!p.off, holder, function (off) { return t(off ? 'cut.pair.both' : waits ? 'cut.pair.waits' : 'cut.pair.later', { why: C.managerText(p.waits) }); }),
      missing: function () { return !waits && !holder.pair_off && t('cut.pair.needed'); } };
  }
  // worksOn gives show the source of a migration on which this browser runs, as the manager sees it by the address of the
  // request ({ job, name, group, wave, after }; null: none, or not sure): what is known at once, then what it answers now.
  function worksOn(show) {
    show((A.me && A.me.works_on) || null);
    api('/api/me').then(function (m) { if (A.me) A.me.works_on = m.works_on; show(m.works_on || null); }, function () {});
  }
  // hereNote: a place for the line about it before the cutover of several. mine: whether it is one of them.
  function hereNote(mine) {
    var box = el('div', { class: 'cut-here' });
    worksOn(function (w) {
      while (box.firstChild) box.removeChild(box.firstChild);
      if (w && w.after !== 'keep' && mine(w)) box.appendChild(U.callout('warn', t('cut.here.many', { name: w.name }), null, { cls: 'callout-sm', role: 'status' }));
    });
    return box;
  }
  // handCut: what somebody once started by hand on the source is started on the new VM as well (manager/ownservices.go),
  // unless the box is unticked.
  function handCut(cc, holder) {
    var h = (cc && cc.start_by_hand) || {}, names = h.services || [];
    if (!names.length) return null;
    holder.hand = h; holder.start_by_hand = !h.off;
    return el('div', { class: 'cut-pause', 'data-cut-by-hand': names.join(',') },
      U.checkbox(holder, 'start_by_hand', t('cut.hand', { names: names.join(', ') }), t('cut.handHint'), { key: 'cut-start-by-hand' }));
  }
  function cutoverDialog(it, noWait) {
    return cutoverCheck(it.job).then(function (cc) { return cutoverDialogWith(it, cc, noWait); });
  }
  function cutoverDialogWith(it, cc, noWait) {
    // It cannot start now: why, and nothing to choose, to type or to press.
    if (cc && !cc.can) return U.dialog({ title: t('cut.notNow', { name: it.name }), body: el('div', { class: 'cut-body' }, cutCheckBlock(cc, it)), confirm: false, cls: 'dialog-wide dialog-cut', icon: 'next' });
    // What the manager just forecast for this cutover: the list of steps goes by it too.
    var j = it.job, fc = (cc && cc.forecast) || j.cutover_forecast, fk = C.forecastKeys(fc), took = fk && fc.seconds > 0 ? C.duration(fc.seconds) : '';
    var holder = {}, sc = sourceChoice(it, holder, took, true, cc), dlg = {};
    // At a glance first (what happens), then only what needs attention,
    // then the choice for the source right above the name to type. The
    // full list of steps and the forecast's reasoning are folded.
    // Its times are in the manager's steps; here only where the manager did not answer, or knows none yet.
    var long = fk && fk.long && !C.srcOff(it.src, j), all = fk && fk.reads === 'cut.fc.all';
    var facts = el('div', { class: 'fold-facts' },
      fk && !fc.compare_first && !(long && all) ? el('p', null, t(fk.reads) + (cc && took ? '' : ' ' + t(fk.time, { took: took, up: C.duration(fc.up_seconds) }))) : null,
      fk && !cc && fk.reads === 'cut.fc.written' ? el('p', null, t('cut.fc.catchUp')) : null);
    var older = olderImage(it) ? U.callout('warn', t('older.cut', { vm: olderImage(it), mgr: buildOf() }), null, { cls: 'callout-sm' }) : null;
    if (older) older.setAttribute('data-older-cut', '1');
    var un = (cc && cc.unreadable) || j.unreadable;
    var words = cutWords(cc, it, holder, sc), pair = pairCut(cc, j, holder, noWait);
    var body = el('div', { class: 'cut-body' },
      un ? unreadableJob(Object.assign({}, j, { unreadable: un }), true, holder) : null,
      trackingCallout(it, true, dlg),
      cc ? cutCheckBlock(cc, it) : null,
      pair && pair.node,
      sc.flow,
      cutFold(sc, facts),
      older,
      noTools(it) ? U.callout('warn', t('notools.' + noTools(it)), el('p', null, t(scpPlaced(j) ? 'notools.doScp' : 'notools.do')), { cls: 'callout-sm', icon: 'info' }) : null,
      startCut(it),
      restartCut(it),
      addedCut(cc),
      long ? U.callout('warn', t(all ? 'cut.fc.longAll' : 'cut.fc.long'), null, { cls: 'callout-sm', icon: 'clock' }) : null,
      asIsCut(cc, it, holder),
      leaseCut(cc, it),
      words.nodes,
      handCut(cc, holder),
      sc.ask);
    // Said first, not after everything else was read.
    if ((it.quiet || it.status) === 'src-offline') body.insertBefore(U.callout('bad', t('cut.srcOffline'), null, { cls: 'callout-sm' }), body.firstChild);
    // In an application group: the group's cutover is offered first.
    var gnote = GP.cutNote(j, function () { if (dlg.close) dlg.close(); });
    if (gnote) body.insertBefore(gnote, body.firstChild);
    // A machine that goes into an SCP pool is not cut over "to HCI".
    var cutTg = (it.job || {}).target || {}, cutInto = scpPlaced(it.job) ? (cutTg.pool_name || cutTg.pool) + (cutTg.tenant_name || cutTg.tenant ? ' · ' + (cutTg.tenant_name || cutTg.tenant) : '') : '';
    return U.dialog({ title: cutInto ? t('cut.title.scp', { name: it.name, into: cutInto }) : tw('cut.title', it.manual ? it.job : null, { name: it.name }), body: body, confirm: t('act.cutoverNow'), danger: true, typed: it.name, cls: 'dialog-wide dialog-cut', icon: 'next', handle: dlg,
      typedLabel: t('confirm.typeName', { name: it.name }), validate: function () { return un && !holder.zeros ? t('unr.first') : words.missing() || !!pair && pair.missing(); },
      at: function () { return un && !holder.zeros ? body.querySelector('[data-unreadable-zeros]') : words.at() || pair && pair.node.querySelector('input'); } }).then(function (ok) {
      return ok ? saveChoices(j, un, holder, words) : false;
    });
  }
  // saveChoices: what was chosen in such a dialog: zeros for what could not be
  // read, the person's words, what happens to the source. False: not saved.
  function saveChoices(j, un, holder, words) {
    var z = un && holder.zeros !== !!un.accepted ? api('/api/jobs/' + enc(j.id) + '/accept-unreadable?arg=' + (holder.zeros ? 'yes' : 'no'), { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; }) : Promise.resolve(true);
    return z.then(function (go) { return go ? words.give() : false; }).then(function (go) { return go ? saveSourceAfter(j, holder.after, holder) : false; });
  }
  // settleDialog: what keeps the planned cutover of a machine, or of its
  // application group, from starting (job.plan_held), with the choices that
  // settle it. The plan itself stays as it is.
  function settleDialog(it) {
    return cutoverCheck(it.job).then(function (cc) {
      var j = it.job, un = (cc && cc.unreadable) || j.unreadable, holder = {}, sc = sourceChoice(it, holder, '', false, cc), words = cutWords(cc, it, holder, sc);
      var body = el('div', { class: 'cut-body' },
        un ? unreadableJob(Object.assign({}, j, { unreadable: un }), true, holder) : null,
        words.nodes,
        !un && !words.nodes.length ? el('p', null, t('held.none')) : null,
        sc.ask);
      return U.dialog({ title: t('held.title', { name: it.name }), body: body, confirm: t('act.save'), cls: 'dialog-wide dialog-cut', icon: 'alert',
        validate: function () { return un && !holder.zeros ? t('unr.refused') : words.missing(); }, at: words.at }).then(function (ok) {
        return ok ? saveChoices(j, un, holder, words) : false;
      });
    });
  }
  // timeField: the field for the time of a planned cutover (holder.at), and under it what hcimig knows of that time
  // (manager/cutovertime.go), asked for when the dialog opens and when another time is chosen. o.path: the machine, the
  // wave or the group (o.group); o.more: what else the question holds, for which look asks again.
  function timeField(label, holder, o) {
    var says = el('div', { class: 'cut-time' }), asked = null, timer = 0;
    var look = function () {
      var at = new Date(holder.at).getTime(), set = at > Date.now(), q = (set ? ['at=' + enc(new Date(at).toISOString())] : []).concat(o.more ? o.more() : []).join('&');
      if (q === asked || !feat('cutover-time')) return;
      asked = q;
      var show = function (r) {
        if (q !== asked) return;
        while (says.firstChild) says.removeChild(says.firstChild);
        timeSays(r, take, set, o.group).forEach(function (n) { says.appendChild(n); });
      };
      api(o.path + '/cutover-time' + (q ? '?' + q : '')).then(show, function () { show(null); });
    };
    var chosen = function () { if (o.onInput) o.onInput(); clearTimeout(timer); timer = setTimeout(look, 300); };
    var input = U.input(holder, 'at', { type: 'datetime-local', key: o.key, onInput: chosen });
    var take = function (at) { holder.at = input.value = C.localInput(at); chosen(); input.focus(); };
    look();
    return { field: U.field(label, input, { hint: o.hint }), says: says, look: look };
  }
  // someNames: the first names of a list, and how many more there are (manager: SomeNames): machines, or key: other things.
  function someNames(l, key) { var more = l.n - l.names.length; return l.names.join(', ') + (more > 0 ? ' ' + tn(key || 'bulk.andMore', more, { n: more }) : ''); }
  // dueSays: the jobs that the machine starts by itself and that a cutover cuts into, and the programs whose jobs do not
  // show (manager/duejobs.go). key: due.now, or due.then for the time of a plan. Also for several machines together.
  function dueSays(r, key) {
    var d = r.due, own = r.own_times, out = [];
    if (d) {
      var l = d.jobs.map(function (x) {
        return t(x.machine ? 'due.jobOn' : 'due.job', { name: x.name, machine: x.machine, at: C.clock(x.at) }) + (x.took_s ? ' ' + t('due.took', { took: C.duration(x.took_s) }) : '');
      });
      out.push(el('p', { class: 'plan-note small', role: 'status', 'data-due': String(d.jobs.length + (d.more || 0)) }, icon('alert'), el('span', { class: 'server-text' }, t(key + (d.jobs[0].machine ? 'Many' : ''), { jobs: someNames({ names: l, n: l.length + (d.more || 0) }, 'due.more') }), ' ', t(key + 'Do'))));
    }
    if (own) out.push(el('p', { class: 'small muted', 'data-own-times': own.programs.join(',') }, own.machines ? t('due.ownOn', { name: own.programs.join(', '), names: someNames(own.machines) }) : t('due.own', { name: own.programs.join(', ') })));
    return out;
  }
  // finishSays: when the cutovers of a wave or of a group are finished, against the end of their window
  // (manager/finish.go), and what to do where that is after it. group: a group begins as a whole; role: in a dialog, where
  // it comes when another time is chosen.
  function finishSays(f, group, role) {
    if (!f) return null;
    var now = Date.now(), at = C.ms(f.at), end = C.ms(f.window_end), late = f.late_s;
    var say = [t(!end ? 'fin.at' : (late ? 'fin.late' : 'fin.window') + (group ? 'Of' : ''), { at: C.soon(at, now), late: C.duration(late), wave: f.wave, end: new Date(at).toDateString() === new Date(end).toDateString() ? C.clock(end) : C.soon(end, now) })];
    if (late) say.push(t(f.begin_by ? 'fin.by' : f.begun ? 'fin.runs' : group ? 'fin.shortGroup' : 'fin.short', { by: C.soon(f.begin_by, now) }), tn('fin.longest', f.longest.length, { names: f.longest.map(function (x) { return x.name + ' (' + C.duration(x.seconds) + ')'; }).join(', ') }));
    if (f.unknown) say.push(tn('fin.unknown', f.unknown.n, { names: someNames(f.unknown) }));
    return el('p', { class: (late ? 'plan-note ' : '') + 'small', role: role || null, 'data-finish': f.at, 'data-late': late ? String(late) : null }, icon(late ? 'alert' : 'clock'), late ? null : ' ', el('span', null, say.join(' ')));
  }
  // dueNow: the same for a cutover of a whole group that is ordered now, filled in when the manager has answered.
  function dueNow(path) {
    var says = el('div', { class: 'cut-time' });
    if (feat('cutover-time')) api(path + '/cutover-time').then(function (r) { [finishSays(r.finish, true, 'status')].concat(dueSays(r, 'due.now')).forEach(function (n) { if (n) says.appendChild(n); }); }, function () { });
    return says;
  }
  // timeSays: when several machines are finished, whether the time is among the busiest, which jobs are due then, and in
  // which hours around it least changes, with a button for a better time. chosen: a time is set; else only what helps to
  // choose one.
  function timeSays(r, take, chosen, group) {
    var c = (r && r.changes) || {}, l = c.least, out = [];
    if (!r) return out;
    if (chosen && r.finish) out.push(finishSays(r.finish, group, 'status'));
    var many = c.machines > 1, amount = function (n) { return n < 1048576 ? t('ct.little') : C.size(n); };
    var hours = function (s) { return new Date(C.ms(s.from)).toLocaleDateString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { weekday: 'short' }) + ' ' + C.clock(s.from) + '–' + C.clock(s.to); };
    if (c.busy && chosen) {
      out.push(el('p', { class: 'plan-note small', role: 'status', 'data-time-busy': String(c.busy) }, icon('alert'), el('span', null,
        many ? tn('ct.busyMany', c.busy, { n: c.busy, names: someNames({ names: c.names, n: c.busy }) }) : t('ct.busy', { n: amount(c.bytes) }),
        r.due ? '' : ' ' + t(many ? 'ct.cutMany' : 'ct.cut'))));
    }
    dueSays(chosen ? r : { own_times: r.own_times }, 'due.then').forEach(function (n) { out.push(n); });
    if (l) {
      out.push(el('p', { class: 'small', 'data-time-least': l.from }, t(many ? 'ct.leastMany' : 'ct.least', { hours: hours(l), n: amount(l.bytes) }), l.busy ? ' ' + t('ct.leastBut', { names: l.busy.join(', ') }) : '',
        c.busy && chosen ? '' : ' ' + t('ct.most', { hours: hours(c.most), n: amount(c.most.bytes) }), ' ', el('span', { class: 'muted' }, tn('ct.seen', c.days, { n: c.days }), c.unseen ? ' ' + t('ct.no.' + c.unseen) : '')));
    }
    if (r.take && (chosen || l)) {
      out.push(button(t('ct.take', { at: new Date(C.ms(r.take)).toLocaleString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { weekday: 'short', day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit', hour12: false }) }),
        { variant: 'secondary', size: 'sm', icon: 'clock', key: 'time-take', onClick: function () { take(C.ms(r.take)); } }));
    }
    return out;
  }
  // planDialog asks for the time of a planned cutover (a maintenance
  // window) and resolves to it as an ISO time, or null. The same list of
  // what the cutover does is shown, and the name must be typed: it will
  // run with nobody at the screen.
  function planDialog(it) {
    // The manager is asked what the machine is: a planned cutover of a
    // domain controller is refused when it is saved, not when its time
    // comes with nobody there.
    return cutoverCheck(it.job).then(function (cc) { return planDialogWith(it, cc); });
  }
  function planDialogWith(it, cc) {
    var j = it.job, cur = C.planned(j), off = C.srcOff(it.src, j);
    var pad = function (n) { return (n < 10 ? '0' : '') + n; };
    var local = function (d) { return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes()); };
    var holder = { at: cur ? local(new Date(cur)) : '' };
    var err = el('p', { class: 'field-error', role: 'alert', hidden: true }, icon('alert'), t('plan.past'));
    var sc = sourceChoice(it, holder, '', false, cc);
    var words = cutWords(cc, it, holder, sc);
    var pfc = j.cutover_forecast || {};
    // The compare before it is not over by the time that is chosen: said
    // here, not in the morning after the night it was planned for.
    var tight = el('p', { class: 'small tone-warn', role: 'status', hidden: true, 'data-plan-tight': '1' });
    var tightLook = function () {
      var ends = pfc.compare_first && pfc.compare_seconds > 0 ? Date.now() + pfc.compare_seconds * 1000 : 0, at = new Date(holder.at).getTime();
      tight.hidden = !ends || !(at > Date.now()) || at >= ends;
      if (!tight.hidden) tight.textContent = t('cc.planTight', { at: planTime(ends) });
    };
    // One that stands in for this machine is planned for about that time: the two are not off together.
    var pairAt = el('div'), near = null;
    var pairLook = function () {
      var at = new Date(holder.at).getTime(), p = (((cc && cc.pair) || {}).planned || []).filter(function (x) { return Math.abs(at - C.ms(x.at)) < 3 * 3600000; })[0] || null;
      if (p === near) return;
      near = p; delete holder.pair;
      if (pairAt.firstChild) pairAt.removeChild(pairAt.firstChild);
      if (p) pairAt.appendChild(pairBox(p, !!p.off, holder, function (off) { return t(off ? 'plan.pairBoth' : p.own_network ? 'plan.pairLine' : 'plan.pair', { name: p.name || t('cut.pair.other'), at: planTime(C.ms(p.at)) }); }));
    };
    var when = timeField(t('plan.label'), holder, { key: 'plan-at', hint: t('plan.hint'), path: '/api/jobs/' + enc(j.id), onInput: function () { if (!bad()) err.hidden = true; tightLook(); pairLook(); } });
    var body = el('div', { class: 'cut-body' }, when.field, err, tight, when.says, pairAt,
      pfc.compare_first ? el('p', { class: 'small', 'data-plan-compare': '1' }, pfc.compare_seconds > 0 ? t(ofOff('cc.planCompare', off), { took: C.duration(pfc.compare_seconds) }) : t(ofOff('cc.planCompareUnknown', off))) : null,
      sc.flow,
      cutFold(sc),
      startCut(it),
      restartCut(it),
      addedCut(cc),
      asIsCut(cc, it, holder),
      leaseCut(cc, it),
      words.nodes,
      handCut(cc, holder),
      sc.ask);
    var bad = function () { var d = new Date(holder.at); return !holder.at || isNaN(d.getTime()) || d.getTime() <= Date.now(); };
    tightLook(); pairLook();
    return U.dialog({ title: t('plan.title', { name: it.name }), body: body, confirm: t('act.planSave'), danger: true, typed: it.name, cls: 'dialog-wide dialog-cut', icon: 'clock',
      typedLabel: t('confirm.typeName', { name: it.name }), validate: function () { err.hidden = !bad(); return bad() || words.missing(); }, at: words.at }).then(function (ok) {
      if (!ok || bad()) return null;
      // The choice for the source first: with it the manager judges the plan.
      return words.give().then(function (go) { return go ? saveSourceAfter(j, holder.after, holder) : false; })
        .then(function (saved) { return saved ? new Date(holder.at).toISOString() : null; });
    });
  }
  function scheduleDialog(it) {
    var cur = String(it.job.interval_min || 0), holder = { v: cur };
    var opts = C.INTERVALS.map(function (m) { return [String(m), C.intervalText(m)]; });
    if (C.INTERVALS.indexOf(+cur) < 0) opts.push([cur, C.intervalText(+cur)]);
    // At which times it may copy is one of its settings: said here, and the way there.
    var h = {}, body = el('div', { class: 'stack' }, U.field(t('sched.label'), U.select(holder, 'v', opts), { hint: t('sched.hint') }), el('div', { class: 'row small', 'data-sched-times': '1' }, el('span', null, t('tm.is', { what: HC.times.say(it.job.times) }), timesByOthers(it.job)),
      !canSet(it.job) ? null : button(t('tm.set.change'), { variant: 'quiet', size: 'sm', key: 'sched-times', ariaLabel: t('tm.title') + ': ' + t('tm.set.change'), onClick: function () { h.close(); openSettings(it); toForm('[data-form="jset"]'); } })));
    return U.dialog({ title: t('sched.title', { name: it.name }), body: body, handle: h, confirm: t('act.save') }).then(function (ok) { return ok ? holder.v : null; });
  }
  function actionButton(it, a, variant, o) {
    o = o || {};
    var label = a.id === 'bind' ? t('act.bind', { vm: a.node.name }) : t(a.label);
    return button(label, {
      variant: variant || (a.primary ? 'primary' : a.danger ? 'quiet-danger' : 'secondary'), size: o.size, key: (o.keyPrefix || '') + it.id + ':' + a.id + (a.arg || ''),
      disabled: (a.id === 'bind' && !a.fits) || (isOffline() && a.id !== 'setup'), title: a.id === 'bind' && !a.fits ? t('bind.tooSmall') : null,
      icon: a.id === 'setup' ? null : a.id === 'cutover' ? 'next' : null,
      onClick: function () { return perform(it, a); }
    });
  }
  // holdsData: what a machine started from the image said about its disks:
  // true (something is written on them), 'unknown' (an older image does not
  // say), false (empty). Not empty: it is never taken by itself.
  function holdsData(n) {
    var d = n.disk_data || [];
    if (!d.length || d.length !== (n.disk_mb || []).length) return 'unknown';
    return d.some(Boolean);
  }
  // Disks on USB are listed apart from a machine's own (usb_disks): a source's are
  // copied, and a new machine's are written to, only when somebody chose them.
  function diskSizes(l, usb) { return l.map(function (d) { return d.name + ' (' + C.size(d.size) + (usb ? ', ' + t('src.usb') : '') + ')'; }).join(', '); }
  function diskText(d, left) {
    return d.name + ' · ' + C.size(d.size) + (d.boot ? ' · ' + t('src.boot') : '') + (d.bus === 'usb' ? ' · ' + t(left ? 'src.usbNot' : 'src.usb') : '') + holdsText(d);
  }
  // holdsText: the volumes on a disk, by which people know it: "D: Recordings (7.4 TB used)".
  function holdsText(d) {
    var l = d.holds || [];
    return l.length ? ' · ' + l.slice(0, 3).map(function (v) { return v.at + (v.label ? ' ' + v.label : '') + (v.used ? ' (' + t('src.used', { size: C.size(v.used) }) + ')' : ''); }).join(', ') + (l.length > 3 ? ' +' + (l.length - 3) : '') : '';
  }
  // emptyShares: the shared folders on a disk that is to be new and empty.
  function emptyShares(d) { var l = d.shares || []; return l.length ? tn('newdisk.shares', l.length, { list: l.join(', ') }) : null; }
  // canBeEmpty: the new VM can get this disk new and empty (manager/emptydisks.go), as far as that is known now. on: the
  // disks of the new VM; it starts from the first.
  function canBeEmpty(n, on, d) {
    return feat('jobs.empty-disks') && ((n || {}).knows || []).indexOf('empty-disks') >= 0 && on.indexOf(d) > 0 && !d.boot && !d.not_empty && !d.encrypted && !d.plain;
  }
  // newVMDisks: the disks of its source that the new VM of a migration has.
  function newVMDisks(it) {
    var j = it.job, m = (it.src || {}).machine || {}, from = j.plain_disks && m.plain ? m.plain : m;
    return (from.disks || []).concat(from.usb_disks || []).filter(function (d) { return (j.disks || []).length ? j.disks.indexOf(d.name) >= 0 : d.bus !== 'usb'; });
  }
  // emptyNote: disks that were to be new and empty hold what the new VM needs (hold: empty_hold of the job and of
  // cutover-check). No cutover begins before they are copied. On the machine's page with a button for that; in the dialogs
  // that ask for a cutover (holder) with a box, and with how long it takes: the cutover makes that copy first.
  function emptyNote(j, hold, holder) {
    if (!hold) return null;
    var names = hold.disks.map(function (d) { return d.disk; }), n = names.length;
    var save = function () {
      var rest = (j.empty_disks || []).filter(function (x) { return names.indexOf(x) < 0; });
      return api('/api/jobs/' + enc(j.id) + '/settings?arg=' + enc(JSON.stringify({ empty_disks: rest })), { method: 'POST' }).then(function () { return true; }, function (e) { failToast(e, 'err.action'); return false; });
    };
    var busy = !holder && j.state === 'syncing'; // the manager takes no other choice then
    var c = U.callout('bad', t('newdisk.title', { list: names.join(', ') }), [el('p', { class: 'small server-text' }, C.managerText(hold.why)),
      holder ? U.checkbox(holder, 'emptyCopy', t(hold.seconds ? 'newdisk.copyFirst' : 'newdisk.copyFirstNoTime', { size: C.size(hold.size), took: C.duration(hold.seconds) }), null, { key: 'cut-empty-copy' }) : busy ? el('p', { class: 'small' }, t('newdisk.wait')) : null],
      { cls: 'callout-sm', icon: 'alert', actions: holder || busy ? null : [button(tn('newdisk.copy', n), { variant: 'secondary', size: 'sm', key: 'empty-copy-' + j.id,
        onClick: function () { return save().then(function (ok) { if (ok) { U.toast(t('jset.saved'), 'ok'); return load(); } }); } })] });
    c.setAttribute('data-empty-hold', String(n));
    return { node: c, missing: function () { return !holder.emptyCopy; }, give: save };
  }
  // usbLeft: those of a source that its migration leaves out. They are known by their
  // places, where the migration has them: a restart gives the disks other names.
  function usbLeft(it) {
    var j = it.job, m = (it.src || {}).machine || {}, at = j.disk_places || {}, names = Object.keys(at);
    var known = names.length && names.every(function (n) { return at[n]; });
    return ((j.plain_disks && m.plain ? m.plain : m).usb_disks || []).filter(function (d) {
      return known && d.place ? !names.some(function (n) { return at[n] === d.place; }) : (j.disks || []).indexOf(d.name) < 0;
    });
  }
  // disksOut: all that a migration does not copy, in one list. (disks_left can name one
  // on USB: an agent of before did not say where a disk is.)
  function disksOut(it) {
    var j = it.job, usb = usbLeft(it), own = (j.disks_left || []).filter(function (d) { return !usb.some(function (u) { return u.name === d.name; }); });
    return [(j.disks || []).length ? diskSizes(own) : '', diskSizes(usb, true), stayList(srcStays(it))].filter(Boolean).join(', ');
  }
  function bindPicker(it) {
    var binds = it.actions.filter(function (a) { return a.id === 'bind'; });
    if (!binds.length) return null;
    return el('div', { class: 'picker' }, el('p', { class: 'picker-title' }, t('bind.title')),
      el('ul', { class: 'picker-list' }, binds.map(function (a) {
        var n = a.node;
        return el('li', { class: 'picker-row' },
          el('div', { class: 'picker-info' }, el('strong', null, n.name), el('span', { class: 'muted small' },
            [(n.ips || []).join(', '), tn('common.disks', (n.disk_mb || []).length, { n: (n.disk_mb || []).length }) + ' (' + (n.disk_mb || []).map(function (d) { return C.size(d * 1048576); }).join(', ') + ')'].filter(Boolean).join(' · ')),
            !a.fits ? el('span', { class: 'field-error' }, icon('alert'), t('bind.tooSmall')) : null,
            a.fits && holdsData(n) ? el('span', { class: 'field-error', 'data-bind-data': n.id }, icon('alert'), t(holdsData(n) === 'unknown' ? 'bind.dataUnknown' : 'bind.hasData')) : null,
            (n.usb_disks || []).length ? el('span', { class: 'muted small', 'data-bind-usb': n.usb_disks.length }, t('bind.usb', { list: diskSizes(n.usb_disks) })) : null),
          actionButton(it, a, 'secondary', { size: 'sm' }));
      })));
  }

  // ---------------------------------------------------------------- Today
  // Today answers three questions at one glance: what needs me now, what
  // moves by itself, what is done. Then the one thing to do next, the rest
  // of the queue grouped and folded, the copies as small progress tiles.
  // Today: the manager's summary (docs C2) first; the one machine to look
  // at next and the copies running come from the state when it is there.
  function todayScreen() {
    var s = A.summary, M = A.M;
    if (A.sumLocal && M) s = A.summary = FL.localSummary();
    if (!s) { FL.loadSummary(); return el('div', { class: 'page page-today' }, U.skeleton(4, t('load.today'))); }
    var g = s.groups || {}, tu = s.turns || {};
    var counts = { you: tu.you || 0, auto: tu.auto || 0, done: tu.done || 0, total: s.total || 0, toStart: g['to-start'] || 0, look: !AC.canAct() };
    // An account that only looks is not told that it is its turn.
    var look = counts.look;
    var page = el('div', { class: 'page page-today', 'data-today': 'summary' });
    var hero = el('div', { class: 'hero' }, el('h1', { class: 'headline' }, C.headline(counts)));
    page.appendChild(hero);
    // What somebody has to see to now stands open: something can be lost, stands still or ends within a day (data-now).
    // The other notices are one line above what comes next.
    var later = [], now = function (n) { if (n) page.appendChild(n); }, note = function (n) { if (n && !n.getAttribute('data-now')) later.push(n); else now(n); };
    now(A.S ? keepNotice() : null);
    now(unreadableNotice());
    var sb = (s.connections_signin || {}).count > 1 ? FL.signinBanner(s) : null;
    if (sb) now(sb); else if (A.M) lockedNotices().forEach(now);
    if (A.S) refusedNotices().forEach(now);
    FL.planNotes(s.plans).forEach(now);
    note(recordMissedNotice(s));
    managerNotices(s).forEach(note);
    FL.capacityNotes(s).forEach(note);
    FL.licenceNotes(s).forEach(note);
    if (later.length) page.appendChild(laterNotices(later));
    if (s.paused) page.appendChild(el('p', { class: 'quiet-line small', 'data-paused': String(s.paused) }, icon('pause'), el('span', null, tn('today.paused', s.paused, { n: s.paused }))));
    // Test VMs take room on the datastore until their test is ended: how
    // many there are, with the way to them.
    // Cut over and started, and the platform has not seen the system start:
    // not a failure by itself, somebody looks at the console.
    // Cut over and not checked yet: a quiet count, with the way to them. It
    // takes the place of the line below where the manager has the check.
    var unck = s.checks ? s.checks.pending || 0 : 0;
    if (unck) page.appendChild(el('p', { class: 'quiet-line small', 'data-unchecked': String(unck) }, icon('info'),
      el('span', null, tn('today.unchecked', unck, { n: unck }) + ' '), el('a', { href: '#/machines?view=table&unchecked=yes' }, t('today.testVMs.show'))));
    if (s.unseen_vms && !s.checks) page.appendChild(el('p', { class: 'quiet-line small', 'data-unseen-vms': String(s.unseen_vms) }, icon('info'),
      el('span', null, tn('today.unseen', s.unseen_vms, { n: s.unseen_vms }) + ' '), el('a', { href: '#/machines?view=table&unseen=yes' }, t('today.testVMs.show'))));
    if (s.test_vms) page.appendChild(el('p', { class: 'quiet-line small', 'data-test-vms': String(s.test_vms) }, icon('info'),
      el('span', null, tn('today.testVMs', s.test_vms, { n: s.test_vms }) + ' '), el('a', { href: '#/machines?view=table&test=yes' }, t('today.testVMs.show'))));
    if (!s.total) {
      if (AC.limited()) page.appendChild(noMachines());
      else if (A.M) { page.appendChild(firstRun()); var fv0 = freeVms(); if (fv0) page.appendChild(fv0); }
      return page;
    }
    hero.appendChild(tilesOf(s));
    // Do this next: the featured machine, then problems by cause and the
    // groups that wait for a person, each with its count and the way in.
    // Without the jobs (lean): the few Today shows, read by themselves.
    var T0 = A.lean ? todayJobs() : null, inT = function (list) { return function (x) { return !T0 || list.indexOf(x.id) >= 0; }; };
    var you = M ? M.items.filter(function (x) { return x.turn === 'you'; }).filter(inT(T0 ? T0.you : [])) : [];
    you.sort(function (a, b) { return attentionRank(a) - attentionRank(b) || C.compareNames(a.name, b.name); });
    // Beside it what else waits: not once more what is that machine alone.
    var first = !look && you[0] || null, fg = first ? FL.groupOf(first) : '', causes = FL.causeRows(s, 8, first);
    var links = [['ready', 'ok'], ['to-start', 'info']].map(function (x) { return g[x[0]] && !(g[x[0]] === 1 && fg === x[0]) ? FL.groupLink('fl.group.' + x[0], g[x[0]], x[0], x[1]) : null; }).filter(Boolean);
    var queue = causes || links.length ? el('div', { class: 'queue-list', 'aria-label': t(look ? 'machines.needs' : 'today.also') },
      first ? el('p', { class: 'queue-title' }, t('today.also')) : null, causes, links.length ? el('div', { class: 'fl-groups' }, links) : null) : null;
    // A group cutover that is held waits for a person's choice, with new
    // VMs switched and not started: said before everything else.
    var gh = GP.todayHeld(s);
    if (gh) page.appendChild(gh);
    page.appendChild(U.section(t(look ? 'machines.needs' : 'today.next'), counts.you ? el('div', { class: 'next-grid' + (first && queue ? '' : ' is-single') }, first ? el('div', { class: 'next-feature' }, turnCard(first)) : null, queue)
      : el('p', { class: 'quiet-line all-clear' }, el('span', { class: 'all-clear-icon' }, icon('check')), t(look ? 'today.nothingLook' : 'today.nothingForYou')), { cls: 'sec-turn' }));
    var wt = WV.todayCard(s);
    if (wt) page.appendChild(wt);
    var moving = M ? M.items.filter(function (x) { return x.turn === 'auto'; }).filter(inT(T0 ? T0.moving : [])) : [];
    moving.sort(function (a, b) { return (b.stage.busy ? 1 : 0) - (a.stage.busy ? 1 : 0) || C.compareNames(a.name, b.name); });
    var MOVING = 12, nm = g.moving || 0;
    var mrows = T0 ? (T0.movingRows || []).slice(0, MOVING).map(movingRowLean) : moving.slice(0, MOVING).map(movingRow);
    if (T0) moving = T0.movingRows || [];
    page.appendChild(U.section(t('today.moving'), nm || moving.length ? [moving.length ? el('div', { class: 'moving-list' }, mrows) : null,
      el('p', { class: 'queue-more' }, el('a', { href: '#/machines?view=table&group=moving', 'data-queue-all': 'auto' }, t('today.allIn', { n: nm || moving.length }), icon('next')))]
      : el('p', { class: 'quiet-line' }, t('today.nothingMoving')), { cls: 'sec-moving' }));
    var fv = M ? freeVms() : null;
    if (fv) page.appendChild(fv);
    if (g.done) {
      var left = M && !A.lean ? M.items.filter(function (x) { return x.turn === 'done' && C.leftToDo(x); }) : [];
      page.appendChild(el('div', { class: 'finished' },
        el('span', { class: 'finished-badge', 'aria-hidden': 'true' }, icon('check')),
        el('span', { class: 'finished-n' }, String(g.done)),
        el('span', { class: 'finished-text' }, tn('today.finished', g.done, { n: g.done }),
          left.length ? el('span', { class: 'finished-left small', 'data-left': String(left.length) }, icon('alert'), ' ', tn('today.left', left.length, { n: left.length }), ' ',
            left.slice(0, 8).map(function (x, i) { return [i ? ', ' : '', el('a', { href: machineHref(x), key: 'left-' + x.id }, x.name)]; }), left.length > 8 ? ' …' : '') : null),
        el('a', { class: 'finished-link', href: '#/machines?view=table&group=done' }, t('today.seeThem'), icon('next'))));
    }
    return page;
  }
  // laterNotices: notices that are not urgent, in one line: one says its own title, several their count.
  function laterNotices(list) {
    var title = list.length === 1 ? list[0].querySelector('.callout-title') : null, says = title ? title.textContent : tn('today.later', list.length, { n: list.length });
    if (list.length === 1 && !title) return list[0]; // a sentence, no more
    if (title) title.parentNode.removeChild(title);
    return el('div', { 'data-later': String(list.length) }, fold('today-later', says, list, 'fold-quiet'));
  }
  // readToday: what a change can have altered on Today, the counts first. One
  // reading at a time, each rests for twice as long as it took (very many
  // machines, a slow line), and the last change is always read in the end.
  function readToday() {
    var R = A.todayRead || (A.todayRead = {});
    if (R.busy) { R.again = true; return; }
    var at = Date.now();
    R.busy = true; R.again = false;
    // What is being read already was asked for before this change.
    Promise.resolve(A.sumLoading).then(FL.loadSummary).then(function () { return A.today && A.today.of !== A.changes && A.today.loading; }).then(function () { return A.lean && todayJobs(true).loading; }).then(function () {
      root.setTimeout(function () { R.busy = false; if (R.again && leanRoute() === 'today') readToday(); }, Math.min(2 * (Date.now() - at), 10000));
    });
  }
  // todayJobs: which machines Today shows when the state has no jobs: the
  // first that waits for a person (problems first) and the copies under way,
  // from /api/machines; each job then from its own call. At most every 10 s.
  // A group that has none by the summary is not asked for, nor what comes
  // after the first machine that was found.
  function todayJobs(force) {
    var T = A.today || (A.today = { you: [], moving: [], at: 0 });
    if (T.loading || (!force && Date.now() - T.at < 10000)) return T;
    T.of = A.changes;
    var has = (A.summary || {}).groups;
    var q = function (group, x) {
      if (has && !has[group]) return Promise.resolve([]);
      return api('/api/machines?group=' + group + x + '&facets=0').then(function (r) { return (r.machines || []).filter(function (m) { return m.kind === 'job'; }); }, function () { return []; });
    };
    var or = function (group, x) { return function (r) { return r.length ? r : q(group, x); }; };
    // One whole job (the featured card); the copies under way as rows (a
    // row has their percent and step): sign-in stays light at any size.
    T.loading = Promise.all([q('problem', '&page_size=1&sort=status').then(or('ready', '&page_size=1')).then(or('to-start', '&page_size=1')), q('moving', '&page_size=12&sort=-percent')]).then(function (r) {
      T.you = r[0].map(function (m) { return m.id; }); T.movingRows = r[1]; T.moving = r[1].map(function (m) { return m.id; }); T.at = Date.now();
      return fetchJobs(T.you);
    }).then(function () { T.loading = false; requestRender(); }, function () { T.loading = false; });
    return T;
  }
  // needNow: how many machines wait for a person, as the headline counts
  // them: those that are only not started yet apart, unless they are all.
  function needNow(s) {
    var you = (s.turns || {}).you || 0, start = (s.groups || {})['to-start'] || 0;
    return you > start ? you - start : you;
  }
  // tilesOf: the three counts of the summary, each a way into the list of
  // just these machines, and one bar that shows the whole migration by group.
  function tilesOf(s) {
    var g = s.groups || {}, tu = s.turns || {};
    var you = tu.you || 0, bad = g.problem || 0, look = (s.checks || {}).look || 0, ready = g.ready || 0, start = g['to-start'] || 0, auto = tu.auto || 0, done = g.done || 0, need = needNow(s);
    var chip = function (tone, text) { return el('span', { class: 'tile-chip tone-' + tone }, text); };
    var tile = function (key, tone, n, href, icn, chips) {
      return el('a', { class: 'tile tone-' + tone, href: href, 'data-tile': key },
        el('span', { class: 'tile-top' }, el('span', { class: 'tile-icon', 'aria-hidden': 'true' }, icon(icn)), el('span', { class: 'tile-label' }, t(key === 'you' ? (AC.canAct() ? 'today.yourTurn' : 'machines.needs') : key === 'auto' ? 'today.moving' : 'today.sum.done'))),
        el('span', { class: 'tile-n' }, String(n)), el('span', { class: 'tile-chips' }, chips));
    };
    var seg = function (cls, n) { if (!n) return null; var x = el('span', { class: 'fleet-seg ' + cls }); x.style.setProperty('flex-grow', String(n)); return x; };
    return el('div', { class: 'summary' },
      el('div', { class: 'tiles' },
        // The number the headline says first ("49 machines need you" stood
        // beside "Your turn 168"); its words make it up.
        tile('you', bad ? 'bad' : you ? 'warn' : 'ok', need, '#/machines?view=table&yours=yes' + (need < you ? '&group=problem,ready,done' : ''), 'alert',
          [bad ? chip('bad', tn('today.sum.bad', bad, { n: bad })) : null, look ? chip('warn', tn('today.sum.look', look, { n: look })) : null, ready ? chip('info', tn('today.sum.ready', ready, { n: ready })) : null, start && need === you ? chip('neutral', tn('today.sum.start', start, { n: start })) : null]),
        tile('auto', 'info', auto, '#/machines?view=table&group=moving', 'refresh', s.copying ? [chip('info', tn('today.sum.busy', s.copying, { n: s.copying }))] : []),
        tile('done', 'ok', done, '#/machines?view=table&group=done', 'check', [])),
      el('div', { class: 'fleet', role: 'img', 'aria-label': [t(AC.canAct() ? 'today.yourTurn' : 'machines.needs') + ' ' + need, t('today.moving') + ' ' + auto, t('today.sum.done') + ' ' + done].join(', ') },
        seg('is-bad', bad), seg('is-you', you - bad), seg('is-auto', auto), seg('is-done', tu.done || 0)));
  }
  var RANK = { 'src-down': 0, failed: 0, 'src-elsewhere': 0, 'src-offline': 1, 'rcv-offline': 1, 'plan-held': 1, synced: 2, 'waiting-vm': 3, ready: 4, 'create-vm': 5, 'src-put-back': 5, setup: 6, 'src-offline-idle': 7 };
  // A cutover that failed comes first: it is the one in a maintenance window.
  function attentionRank(it) { return it.status === 'failed' && it.stage.at >= 4 ? -1 : RANK[it.status] != null ? RANK[it.status] : 8; }

  // refusedNotices: connections whose platform refused the sign-in kept
  // here (one rotated account can be many connections: one notice then).
  function refusedNotices() {
    var list = (A.S.connections || []).filter(function (c) { return c.unlocked && c.sign_in_refused; });
    if (!list.length) return [];
    var href = function (c) { return c.kind === 'hci' ? '#/destinations?q=' + enc(c.name) : signinHref(c); };
    var ask = AC.limited() ? el('p', null, t('signin.refused.ask')) : null;
    if (list.length === 1) {
      var c = list[0];
      var one = U.callout('warn', t('signin.refused.title', { name: c.name }), [el('p', null, t('signin.refused.today')), ask], {
        icon: 'lock', cls: 'notice', actions: [signinDo(t('signin.refused.do'), href(c), 'refused-' + c.name)] });
      one.setAttribute('data-refused-notice', '1');
      return [one];
    }
    var rows = el('ul', { class: 'signin-list' }, list.map(function (c) {
      return el('li', { class: 'signin-row', 'data-refused-conn': c.name }, el('span', { class: 'conn-dot is-warn', 'aria-hidden': 'true' }), el('span', { class: 'grow server-text' }, c.name),
        el('span', { class: 'muted small' }, { vsphere: 'VMware', nutanix: 'Nutanix AHV', hci: 'Sangfor HCI', scp: 'Sangfor SCP' }[c.kind] || ''),
        signinDo(t('signin.refused.do'), href(c), 'refused-' + c.name));
    }));
    var many = U.callout('warn', t('signin.refused.many', { n: list.length }), [el('p', null, t('signin.refused.today')), ask,
      fold('refused-list', tn('locked.many.show', list.length, { n: list.length }), rows, 'fold-quiet')], { icon: 'lock', cls: 'notice signin-banner' });
    many.setAttribute('data-refused-notice', String(list.length));
    return [many];
  }
  // signinDo: the way to a sign-in, for who may do it. signinAsk: the title of a notice about it: an account that may
  // not is told who has to ("Sign in again" led to a page that is closed to it).
  function signinDo(label, href, key) { return AC.limited() ? null : U.linkButton(label, href, { variant: 'secondary', size: 'sm', key: key }); }
  function signinAsk(n, name) { return n > 1 ? tn(AC.limited() ? 'locked.ask.many' : 'locked.many.title', n, { n: n }) : t(AC.limited() ? 'locked.ask' : 'locked.title', { name: name }); }
  function lockedNotices() {
    var M = A.M;
    var list = M.lockedConns.filter(function (c) { return c.kind !== 'hci' || (A.S.destinations || []).some(function (d) { return d.params && d.params.connection === c.name; }); });
    // Several at once (a restart without kept passwords): one banner with
    // the count and the list, not one notice each.
    if (list.length > 1) {
      var hci = list.filter(function (c) { return c.kind === 'hci'; }).length;
      var rows = el('ul', { class: 'signin-list' }, list.map(function (c) {
        return el('li', { class: 'signin-row', 'data-signin-conn': c.name }, el('span', { class: 'conn-dot is-warn', 'aria-hidden': 'true' }), el('span', { class: 'grow server-text' }, c.name),
          el('span', { class: 'muted small' }, { vsphere: 'VMware', hyperv: 'Hyper-V', nutanix: 'Nutanix AHV', hci: 'Sangfor HCI', scp: 'Sangfor SCP' }[c.kind] || ''),
          signinDo(t('locked.action'), c.kind === 'hci' ? '#/destinations?q=' + enc(c.name) : signinHref(c), 'signin-' + c.name));
      }));
      return [U.callout('warn', signinAsk(list.length), [el('p', null, t(hci ? 'locked.many.bodyHci' : 'locked.many.body')),
        fold('signin-list', tn('locked.many.show', list.length, { n: list.length }), rows, 'fold-quiet')], { icon: 'lock', cls: 'notice signin-banner' })];
    }
    return M.lockedConns.map(function (c) {
      var used = (A.S.destinations || []).some(function (d) { return d.params && d.params.connection === c.name; });
      var hci = c.kind === 'hci';
      if (hci && !used) return null;
      return U.callout('warn', signinAsk(1, c.name), el('p', null, t(hci ? 'locked.hci.body' : 'locked.vs.body', { name: c.name })), {
        icon: 'lock', cls: 'notice', actions: [signinDo(t('locked.action'), hci ? '#/destinations' : signinHref(c), 'signin-' + c.name)]
      });
    }).filter(Boolean);
  }
  // signinHref: where a platform connection is signed in again (its row
  // on Add a machine).
  // cardHref: the card of a connection by its name, with its sign-in and its certificate.
  function cardHref(name) {
    var c = (A.S.connections || []).filter(function (x) { return x.name === name; })[0] || { kind: 'hci', name: name };
    return c.kind === 'hci' ? '#/destinations?q=' + enc(name) : signinHref(c);
  }
  function signinHref(c) { return c.kind === 'scp' ? '#/destinations/scp?name=' + enc(c.name) : '#/add/' + (CONN_ROUTE[c.kind] || 'vmware') + '?conn=' + enc(c.name); }
  function eyebrow(it) { return t(it.claimed ? claimKey(it, 'status.claimed') : waitsAs(it) ? 'status.' + waitsAs(it) : 'eyebrow.' + it.status); }
  // A machine that is not reporting cannot be cut over, and its copies wait: its
  // card offers the way to the fix.
  function silent(it) { var s = it.quiet || it.status; return s === 'src-offline' || s === 'src-put-back' || s === 'rcv-offline'; }
  // noCopy: a copy that is ordered meanwhile waits for its machine (manager/silentline.go). None is
  // offered of a VM that was put back: nothing reads it until it is added again.
  function noCopy(it) { return (it.quiet || it.status) === 'src-put-back'; }
  // cardActs: what a card or a row of the queue offers. Where a silent source waits for
  // an answer, that is the fix.
  function cardActs(it) { return it.status === 'src-elsewhere' ? it.actions.slice(0, 1) : silent(it) ? [] : it.actions; }
  // turnCard: the featured card; o.inline: the same story inside a folded
  // queue row (no name, no main action: the row has them).
  function turnCard(it, o) {
    o = o || {};
    var s = story(it), hero = o.inline ? 'plain' : it.tone === 'bad' ? 'hero-bad' : it.status === 'synced' ? 'hero-ready' : 'plain';
    var acts = cardActs(it).filter(function (a) { return a.id !== 'bind' && a.id !== 'interval' && a.id !== 'delete' && a.id !== 'remove-agent' && !((a.id === 'forget' || a.id === 'remove-forget') && !a.primary); });
    var primary = acts.filter(function (a) { return a.primary; })[0];
    var second = acts.filter(function (a) { return !a.primary; })[0];
    if (o.inline) primary = null;
    return el('article', { class: 'turn-card ' + hero + ' tone-' + it.tone + (o.inline ? ' is-inline' : ''), 'data-item': it.id },
      o.inline ? null : el('div', { class: 'eyebrow' }, eyebrow(it)),
      o.inline ? null : el('h3', { class: 'turn-name' }, el('a', { href: machineHref(it), key: 'card-' + it.id }, it.name)),
      el('p', { class: 'turn-meta' }, it.kind === 'job' ? U.stepLine(it.stage) : metaLine(it)),
      el('p', { class: 'turn-body' }, s.body, s.extra ? ' ' + s.extra : ''),
      s.server ? el('blockquote', { class: 'server-says' }, el('span', { class: 'server-label' }, s.serverLabel || t('common.managerSays')), U.hintText('srv-' + it.id, s.server, { cls: 'server-text', lines: 2, min: 80 })) : null,
      stoppedAt(it, hero),
      s.todo ? el('div', { class: 'todo-box' }, U.hintText('todo-' + it.id, [el('strong', null, t('common.whatToDo')), ' ', s.todo], { cls: 'todo', tag: 'p', lines: 2, text: s.todo, min: 80 })) : null,
      s.quiet && !o.inline ? el('p', { class: 'quiet-line small', 'data-story-quiet': '1' }, icon('info'), el('span', null, s.quiet)) : null,
      bindPicker(it),
      el('span', { class: 'grow' }),
      el('div', { class: 'card-actions' },
        primary ? actionButton(it, primary, hero === 'plain' ? 'primary' : 'inverse', { keyPrefix: 'tc-' }) : null,
        second ? actionButton(it, second, hero === 'plain' ? 'secondary' : 'inverse-quiet', { keyPrefix: 'tc-' }) : null,
        !primary && !second && hero !== 'plain' && !o.inline ? U.linkButton(t('act.whatToDo'), machineHref(it), { variant: 'inverse', key: 'tc-open-' + it.id })
          : el('a', { class: 'card-link', href: machineHref(it), 'aria-label': t('common.detailsOf', { name: it.name }) }, t('common.details'))));
  }
  // On a failed card: where it stopped, in plain words, and the diagnostics
  // file to send to whoever helps.
  function stoppedAt(it, hero) {
    var j = it.job;
    if (!j || j.state !== 'failed') return null;
    return el('div', { class: 'stopped-row' },
      j.failed_step && !waitsAs(it) ? el('p', { class: 'stopped-at' }, tf('today.stoppedAt', { step: el('strong', null, HC.trail.label(j.failed_step)) })) : null,
      downloadLink(it, hero === 'plain' ? 'secondary' : 'inverse-quiet', 'sm', 'tc-dl-'));
  }
  // downloadLink: the diagnostics bundle of a job, a plain same-origin link.
  function downloadLink(it, variant, size, keyPrefix) {
    var a = U.linkButton(t('trail.download'), '/api/jobs/' + enc(it.id) + '/bundle', { variant: variant || 'secondary', size: size, icon: 'download', download: true, key: (keyPrefix || 'dl-') + it.id, cls: 'diag-link' });
    if (A.demo) a.addEventListener('click', function (e) { e.preventDefault(); U.toast(t('demo.noDownload'), 'info'); });
    return a;
  }
  // movingRow: a small tile per machine that moves by itself: its step,
  // a progress bar while a copy runs, otherwise what it waits for.
  function movingRow(it) {
    var row = it.stage.busy ? live(it, movingLink) : movingLink(it);
    // No "Stop this copy" here (owner, 2026-12-05): the morning page had
    // a red button per running copy. It is on the machine's page, one
    // click away, under the progress bar.
    return el('div', { class: 'moving-item' + (it.stage.busy ? ' is-busy' : '') }, row);
  }
  // movingRowLean: a copy under way from its row of /api/machines (Today
  // without the jobs): name, percent, status and what the manager says, unless the status says it.
  function movingRowLean(r) {
    var busy = r.percent > 0, as = FL.waitsAs(r), says = r.status === 'vm-starting' && r.detail === 'waiting for the new VM to boot and report in' ? '' : C.toReader(r.detail);
    return el('div', { class: 'moving-item' + (busy ? ' is-busy' : ''), 'data-moving-row': r.id },
      el('a', { class: 'moving-row' + (busy ? ' is-busy' : ''), href: '#/machine/' + enc(r.id) },
        el('span', { class: 'moving-top' }, el('span', { class: 'moving-name', title: r.name }, r.name),
          busy ? el('span', { class: 'moving-pct' }, Math.floor(r.percent) + '%') : U.badge(r.paused || as ? 'warn' : 'info', r.paused ? t('status.paused') : C.statusWord(as || r.status, r))),
        el('span', { class: 'moving-mid' }, busy ? U.progress(r.percent, t('prog.aria', { name: r.name })) : null,
          el('span', { class: 'moving-text is-clamped clamp-2' }, r.queue_pos ? t('fl.inLine', { pos: r.queue_pos, len: r.queue_len || r.queue_pos, what: waitsFor(r).what }) : C.hoursLine(r) || [r.left_s ? t('fl.left', { left: C.duration(r.left_s) }) : '', HC.times.short(r.speed_now), says].filter(Boolean).join(' · ')))));
  }
  function movingLink(it) {
    var top, mid;
    if (it.stage.busy) {
      var eta = etaOf(it), p = it.job.progress;
      top = el('span', { class: 'moving-pct' }, p && p.total_size ? Math.floor(eta.pct) + '%' : '…');
      mid = el('span', { class: 'moving-mid' }, U.progress(p && p.total_size ? eta.pct : 0, t('prog.aria', { name: it.name }), it.status === 'cutting-over' ? 'warn' : null),
        el('span', { class: 'moving-text' }, [progressText(it, eta), HC.times.short(it.job.speed_now)].filter(Boolean).join(' · ')));
    } else {
      top = U.badge(it.status === 'scheduled-first' ? 'info' : it.retrying ? 'warn' : 'neutral', statusLabel(it));
      mid = el('span', { class: 'moving-mid' }, el('span', { class: 'moving-text is-clamped clamp-2' }, story(it).body));
    }
    return el('a', { class: 'moving-row' + (it.stage.busy ? ' is-busy' : ''), href: machineHref(it) },
      el('span', { class: 'moving-top' }, el('span', { class: 'moving-name', title: it.name }, it.name), top),
      it.kind === 'job' ? el('span', { class: 'moving-step' }, U.stepLine(it.stage)) : null,
      mid);
  }
  function freeVms() {
    var free = A.M.free;
    if (!free.length) return null;
    var MAX = 12, fr = A.lean && A.free && A.free.receiver;
    // Lean: a page of them, and the count the manager gave.
    var total = fr && fr.total > free.length ? fr.total : free.length;
    return U.section(t('free.title'), [
      el('p', { class: 'section-intro' }, t('free.intro')),
      el('div', { class: 'lane-tokens free-grid', role: 'list', 'data-free': String(total) }, free.slice(0, MAX).map(function (n) {
        return el('div', { class: 'token tone-' + (n.online ? 'warn' : 'bad'), role: 'listitem', 'data-free-vm': n.id },
          el('div', { class: 'token-top' }, el('span', { class: 'token-dot', 'aria-hidden': 'true' }), el('span', { class: 'token-name' }, n.name), U.badge(n.online ? 'ok' : 'bad', n.online ? t('common.online') : t('common.offline'))),
          el('div', { class: 'token-sub' }, [(n.ips || []).join(', '), (n.disk_mb || []).map(function (d) { return C.size(d * 1048576); }).join(' + ')].filter(Boolean).join(' · ') || t('free.noInfo')),
          button(t('act.forget'), { variant: 'quiet-danger', size: 'sm', key: 'free-forget-' + n.id, onClick: function () {
            return perform({ id: n.id, name: n.name, kind: 'source' }, { id: 'forget' });
          } }));
      })), total > MAX ? el('p', { class: 'muted small' }, tn('free.more', total - MAX, { n: total - MAX })) : null], { count: total });
  }
  function firstRun() {
    var hasHci = myDests().some(function (d) { return d.driver !== 'manual'; });
    // The big button is the step the person is at: HCI first (without it
    // every new VM is made by hand), then machines. A platform that is
    // already signed in is named, with the way to its VM list.
    var links = connLinks();
    var acts = hasHci ? [U.linkButton(t('act.addFirst'), '#/add', { variant: 'primary', size: 'lg', icon: 'plus' })]
      : [U.linkButton(t('empty.s1.link'), '#/destinations/new', { variant: 'primary', size: 'lg', icon: 'plus' }), U.linkButton(t('empty.without'), '#/add', { variant: 'secondary', size: 'lg' })];
    return el('div', { class: 'first-run', 'data-first-run': hasHci ? 'machine' : 'hci' },
      U.empty('server', t('empty.title'), t(hasHci ? (links ? 'empty.textSigned' : 'empty.text') : 'empty.textHci'), acts),
      el('ol', { class: 'first-steps' },
        el('li', { class: hasHci ? 'is-done' : '' }, el('strong', null, t('empty.s1.title')), el('span', null, hasHci ? t('empty.s1.done') : t('empty.s1.text'))),
        el('li', null, el('strong', null, t('empty.s2.title')), el('span', null, t(links ? 'empty.s2.signed' : 'empty.s2.text')), links),
        el('li', null, el('strong', null, t('empty.s3.title')), el('span', null, t('empty.s3.text')))));
  }

  // --------------------------------------------------------- All machines
  function machinesView(r) { if (!hasCap('machines') && !AC.limited()) return 'lanes'; if (A.lean) return 'table'; var v = (r.q && r.q.view) || store('view') || 'table'; return v === 'lanes' ? 'lanes' : 'table'; }
  // filtered: the address of the list names a search or a filter.
  function filtered(q) { return Object.keys(q || {}).some(function (k) { return k !== 'view' && !!q[k]; }); }
  // subOf: how many machines there are. What they are at is counted by the filters and by the steps below, once.
  function subOf(n) { return n ? tn('common.machines', n, { n: n }) : ''; }
  // noMachines: nothing to search yet, but the way to the first one.
  function noMachines() {
    return AC.limited() ? U.empty('lanes', t('acct.noneTitle'), t('acct.noneText', { scope: AC.scopeText(A.me) }))
      : U.empty('lanes', t('machines.emptyTitle'), t('empty.text'), [U.linkButton(t('act.addFirst'), '#/add', { variant: 'primary', icon: 'plus' })]);
  }
  function machinesScreen(r) {
    var q = r.q || {}, view = machinesView(r);
    var page = el('div', { class: 'page page-machines' });
    if (view === 'table') {
      // Thousands of machines: the manager searches, filters, counts and
      // sends one page at a time.
      var s = A.summary;
      if (!s) FL.loadSummary();
      page.appendChild(el('div', { class: 'page-head' },
        el('div', null, el('h1', { class: 'page-title' }, t('machines.title')),
          el('p', { class: 'page-sub', 'data-sum-total': s ? String(s.total) : '' }, s ? subOf(s.total) : '\u00a0'),
          // On a lean console the page holds only a few of the jobs: their
          // number is not the manager's ("No copy is running" while 140 did).
          !A.lean && A.M && A.M.counts.total ? wireLine() : null),
        el('div', { class: 'page-actions' }, viewSeg(q, view), s && s.total ? RP.link(function () { return FL.shown(r); }) : null)));
      var none = s && !s.total;
      page.appendChild(none ? noMachines() : FL.machinesTable(r));
      // Where new machines come from: under the list, not above it (kept
      // on purpose, with its test; the first few and one link to all, as
      // on Today). Only on an unfiltered list: below a filter that matches
      // nothing it reads as if the list were empty.
      var tl = A.S && !AC.limited() ? connLinks(4) : null;
      if (tl) page.appendChild(el('div', { class: 'today-start', 'data-list-from': '1', hidden: filtered(q) }, tl));
      return page;
    }
    if (!A.M) { if (!A.loading) load(); return el('div', { class: 'page' }, U.skeleton(3, t('load.machines'))); }
    var M = A.M, c = M.counts, links = connLinks();
    page.appendChild(el('div', { class: 'page-head' },
      el('div', null, el('h1', { class: 'page-title' }, t('machines.title')),
        c.total ? el('p', { class: 'page-sub' }, subOf(c.total)) : null,
        c.total ? wireLine() : null),
      el('div', { class: 'page-actions' }, viewSeg(q, view), (A.S.jobs || []).length ? RP.link({}) : null)));
    if (!c.total) {
      page.appendChild(noMachines());
      if (links) page.appendChild(links);
      return page;
    }
    page.appendChild(pipeline());
    // Where new machines come from: under the list, not above it.
    if (links) page.appendChild(el('div', { class: 'today-start' }, connLinks(4)));
    return page;
  }
  function viewSeg(q, view) {
    if (AC.limited() || !hasCap('machines') || A.lean) return null;
    return el('div', { class: 'seg seg-view', role: 'group', 'aria-label': t('machines.viewLabel') },
      [['table', 'table', 'machines.viewTable'], ['lanes', 'lanes', 'machines.viewLanes']].map(function (v) {
        return el('a', { class: 'seg-btn', href: hashWith('/machines', v[0] === 'lanes' ? { view: 'lanes' } : { view: 'table' }), 'aria-current': view === v[0] ? 'true' : null, key: 'view-' + v[0],
          on: { click: function () { store('view', v[0]); } } }, icon(v[1]), el('span', null, t(v[2])));
      }));
  }
  // wireLine: how much is being copied right now, in one line.
  function wireLine() { return live(null, wireLineNow); }
  function wireLineNow() {
    var busy = A.M.jobs.filter(function (x) { return x.stage.busy; });
    var left = busy.reduce(function (a, x) { var p = x.job.progress; return a + (p ? Math.max(0, p.total_size - p.total_done) : 0); }, 0);
    var bps = busy.reduce(function (a, x) { return a + etaOf(x).bps; }, 0);
    return el('p', { class: 'wire-line' + (busy.length ? ' is-busy' : ''), 'data-wire': String(busy.length) },
      el('span', { class: 'wire-pulse', 'aria-hidden': 'true' }),
      el('strong', null, t('machines.wire')), ' ',
      busy.length ? [bps > 0 && !isOffline() ? el('span', { class: 'wire-n' }, t('machines.rate', { size: C.size(bps) })) : null, ' ', el('span', { class: 'muted' }, tn('machines.copies', busy.length, { n: busy.length, left: C.size(left) }))]
        : el('span', { class: 'muted' }, t('machines.noCopies')));
  }
  var LANE_MAX = 8;
  // pipeline: the six steps as columns. Each head is a step of the tracker
  // and leads to the table filtered on it.
  // laneName: the sixth step is named after where the new VMs run: HCI,
  // SCP, or both when the manager has destinations of both kinds.
  function laneName(i) {
    if (i !== 5) return t(C.STEPS[i]);
    var ds = (A.S && A.S.destinations) || [], scp = ds.some(function (d) { return d.driver === 'scp'; }), other = ds.some(function (d) { return d.driver !== 'scp'; });
    return t(scp ? (other ? 'step.done.both' : 'step.done.scp') : 'step.done');
  }
  function pipeline() {
    var M = A.M;
    return el('div', { class: 'lanes', role: 'list', 'aria-label': t('path.label') }, M.lanes.map(function (items, i) {
      var bad = items.filter(function (x) { return x.tone === 'bad'; }).length;
      var head = el('a', { class: 'lane-head', href: '#/machines?view=table&f=lane' + i, 'aria-label': laneName(i) + ' (' + items.length + ')' },
        el('span', { class: 'lane-num' + (bad ? ' is-bad' : items.length ? ' is-full' : '') }, i === 5 ? icon('check') : String(i + 1)),
        el('h2', { class: 'lane-title' }, laneName(i)), el('span', { class: 'lane-count' }, String(items.length)));
      var body;
      if (i === 5) {
        body = items.length ? el('div', { class: 'lane-done' },
          el('ul', { class: 'lane-done-list' }, items.slice().sort(function (a, b) { return b.created - a.created; }).slice(0, 4).map(function (it) { return el('li', null, el('a', { href: machineHref(it) }, it.name)); })))
          : el('div', { class: 'lane-empty' }, t('lane.empty.5'));
      } else if (!items.length) body = el('div', { class: 'lane-empty' }, t('lane.empty.' + i));
      else body = el('div', { class: 'lane-tokens', role: 'list' }, items.slice().sort(function (a, b) { return attentionRank(a) - attentionRank(b) || C.compareNames(a.name, b.name); })
        .slice(0, items.length > LANE_MAX + 2 ? LANE_MAX : items.length).map(token));
      var more = items.length > LANE_MAX + 2 && i !== 5 ? el('a', { class: 'lane-more', href: '#/machines?view=table&f=lane' + i }, t('lane.more', { n: items.length - LANE_MAX })) : null;
      if (i === 5 && items.length > 4) more = el('a', { class: 'lane-more', href: '#/machines?view=table&f=lane5' }, t('lane.more', { n: items.length - 4 }));
      return el('section', { class: 'lane' + (i === 5 ? ' is-last' : ''), role: 'listitem', 'aria-label': laneName(i) }, head, body, more);
    }));
  }
  function shortStatus(it) {
    var j = it.job || {}, now = Date.now();
    switch (it.status) {
      case 'setup': return [it.os, C.size(it.size)].filter(Boolean).join(' · ');
      case 'src-offline-idle': case 'src-offline': return t('short.srcOff', { ago: C.ago(it.src.last_seen, now) });
      case 'rcv-offline': return t('short.rcvOff', { ago: C.ago(it.rcv.last_seen, now) });
      case 'synced': if (it.planAt) return t('plan.short', { at: planTime(it.planAt) }); var lp = C.lastOkCopy(j); return t(j.interval_min > 0 && nextCopy(j) ? 'short.syncedNext' : 'short.synced', { time: lp ? C.clock(lp.start) : '—', next: nextCopy(j) });
      case 'scheduled-first': return t('short.schedFirst', { time: C.clock(j.next_sync) });
      case 'copying-first': case 'copying': case 'cutting-over':
        var p = j.progress, e = etaOf(it);
        if (p && p.phase === 'opening' && p.opening) return t('prog.opening', { what: C.managerText(p.opening) });
        if (!p || !p.total_size) return t(j.from_copy ? 'prog.finalizing' : (C.standsStill(j) || {}).line_down ? 'prog.lineDown' : 'prog.starting');
        return e.left != null && !isOffline() ? t('short.copyEta', { done: C.size(p.total_done), total: C.size(p.total_size), left: C.duration(e.left) }) : t('short.copy', { done: C.size(p.total_done), total: C.size(p.total_size) });
      default: return statusLabel(it);
    }
  }
  function token(it) {
    var quick = null;
    if (it.status === 'setup') quick = U.linkButton(t('act.setupShort'), machineHref(it), { variant: 'secondary', size: 'sm' });
    else if (it.status === 'synced') quick = actionButton(it, it.actions[0], 'primary', { size: 'sm', keyPrefix: 'tok-' });
    else if (it.tone === 'bad') quick = U.linkButton(t('act.whatToDo'), machineHref(it), { variant: 'quiet-danger', size: 'sm', cls: 'token-fix', icon: 'next' });
    var p = it.stage.busy && it.job.progress && it.job.progress.total_size ? etaOf(it) : null;
    var top = el('div', { class: 'token-top' }, el('span', { class: 'token-dot', 'aria-hidden': 'true' }), el('a', { class: 'token-name', href: machineHref(it) }, it.name), p ? el('span', { class: 'token-pct' }, Math.floor(p.pct) + '%') : null);
    if (!it.stage.busy) return el('div', { class: 'token tone-' + it.tone + (it.turn === 'you' ? ' is-you' : ''), role: 'listitem' }, top, el('div', { class: 'token-sub' }, shortStatus(it)), quick);
    // A running copy: the whole token follows its progress.
    return live(it, function (x) {
      var q = x.job.progress && x.job.progress.total_size ? etaOf(x) : null;
      return el('div', { class: 'token tone-' + x.tone + (x.turn === 'you' ? ' is-you' : '') + ' is-busy', role: 'listitem' },
        el('div', { class: 'token-top' }, el('span', { class: 'token-dot', 'aria-hidden': 'true' }), el('a', { class: 'token-name', href: machineHref(x) }, x.name), q ? el('span', { class: 'token-pct' }, Math.floor(q.pct) + '%') : null),
        q ? U.progress(q.pct, t('prog.aria', { name: x.name })) : null,
        el('div', { class: 'token-sub' }, shortStatus(x)), quick);
    });
  }
  // shownStage: the steps as the rail draws them. A machine that is cut
  // over but was not handed to its SCP tenant has not reached step 6: the
  // rail stops there in red instead of reading "all done" under a red badge.
  function shownStage(it) {
    return it.status === 'handover-failed' ? { at: 5, done: false, busy: false, okPass: true } : it.stage;
  }

  // ------------------------------------------------------- Machine detail
  var PLATFORM_ICON = { vmware: 'stack', hyperv: 'server', windows: 'windows', linux: 'terminal', nutanix: 'cloud', hci: 'server', scp: 'cloud', image: 'disc' };
  var TONE_ICON = { bad: 'alert', ok: 'check', warn: 'clock', info: 'refresh', neutral: 'info' };
  function detailScreen(id) {
    var it = A.M.byId(id);
    // Opening a machine reads it fresh (GET /api/jobs/{id}): a list page
    // does not reload the state, and a slim state has the last pass only.
    if (it && it.job && ((A.slimJobs && A.slimJobs[id]) || A.jobOpened !== id)) { A.jobOpened = id; refreshJob(id); }
    if (!it && (AC.limited() || A.lean) && A.jobGone !== id && !(A.M.sourceById(id))) { refreshJob(id); return el('div', { class: 'page' }, back('#/machines', t('nav.machines')), el('div', { class: 'card' }, U.skeleton(4, t('load.job')))); }
    if (!it) {
      if (A.M.sourceById(id)) { replaceHash('#/setup/' + enc(id)); return setupScreen(id); }
      return el('div', { class: 'page' }, back('#/machines', t('nav.machines')), U.empty('search', t('detail.goneTitle'), t('detail.goneText'), [U.linkButton(t('nav.machines'), '#/machines', { variant: 'primary' })], 'h1'));
    }
    var j = it.job, s = story(it);
    // What could not be read of its source has a box of its own here, with the button: the plan's line does not say it, too.
    var unread = !!(j && j.unreadable && !j.unreadable.accepted && /^parts of its source could not be read/.test(j.plan_held || ''));
    if (unread && it.status === 'plan-held') s.server = null;
    var page = el('div', { class: 'page page-detail' });
    page.appendChild(back('#/machines', t('nav.machines')));
    // One band: who this is, where it stands, and the six steps.
    page.appendChild(el('header', { class: 'machine-head tone-' + it.tone },
      el('div', { class: 'detail-head' },
        el('span', { class: 'mh-tile', 'aria-hidden': 'true' }, icon(PLATFORM_ICON[it.platform] || 'server')),
        el('div', { class: 'mh-id' },
          el('div', { class: 'mh-line' }, el('h1', { class: 'page-title' }, it.name), U.badge(it.tone, statusLabel(it)), untestedBadge(it.platform)),
          el('p', { class: 'page-sub' }, metaLine(it)), originLine(it)),
        j ? el('div', { class: 'detail-report' }, RP.link({ job: j.id })) : null),
      // (one that was started outside its tenant runs on HCI)
      U.steps(shownStage(it), it.tone, 'lg', tw('step.done', j && j.state === 'done' && j.scp && j.scp.state === 'failed' && !j.scp.pending ? null : j))));
    var un = untestedNote(it.platform);
    if (un) page.appendChild(un);
    var other = otherManagerCard(it);
    if (other) page.appendChild(other);
    var busy = it.stage.busy;
    var moves = busy && !s.still, tone = (s.still || s.open) && it.tone !== 'bad' ? 'warn' : it.tone;
    var next = el('div', { class: 'next tone-' + tone + (moves ? ' is-busy' : ''), 'data-still': s.still || null },
      el('div', { class: 'next-head' },
        el('span', { class: 'next-icon', 'aria-hidden': 'true' }, icon(moves ? 'refresh' : TONE_ICON[tone] || 'info')),
        el('div', { class: 'next-titles' }, it.status === 'done' ? null : el('p', { class: 'next-eyebrow' }, t('detail.next')), el('h2', { class: 'next-title' }, s.title))),
      el('p', { class: 'next-body', 'data-plan': s.planSaid ? '1' : null }, s.body, s.extra ? ' ' + s.extra : ''),
      s.server ? el('blockquote', { class: 'server-says' }, el('span', { class: 'server-label' }, s.serverLabel || t('common.managerSays')), U.hintText('dsrv-' + it.id, s.server, { cls: 'server-text', lines: 3, min: 200 })) : null,
      s.todo ? el('p', { class: 'todo' }, el('strong', null, t('common.whatToDo')), ' ', s.todo) : null,
      fixHere(it),
      noStartPart(it),
      checkLine(it, s.checkSaid),
      s.quiet ? el('p', { class: 'quiet-line small', 'data-story-quiet': '1' }, icon('info'), el('span', null, s.quiet)) : null,
      refusedVM(j, s),
      s.iso ? jobIso(j) : null,
      j && recordWrongLoud(j) ? recordWrongCallout(j.record_wrong, false, j) : null,
      j ? trackingCallout(it, false) : null,
      j && j.unreadable && j.state !== 'done' ? unreadableJob(j, false) : null,
      j && j.empty_hold ? emptyNote(j, j.empty_hold).node : null,
      heardLine(j),
      busy ? progressBlock(it) : null,
      offWaitNote(it),
      oldLine(it, s.oldWhy),
      j && j.queued_at && !C.isZeroTime(j.queued_at) && it.status !== 'queued' && inLineNote(j, it) ? el('p', { class: 'plan-note', 'data-queued': '1' }, icon('clock'), el('span', null, inLineNote(j, it))) : null,
      C.cutOrdered(j) ? (it.status === 'synced' ? null : el('p', { class: 'plan-note', 'data-plan': 'ordered' }, icon('clock'), el('span', null, t('cut.ordered', { at: planTime(C.cutOrdered(j)) }))))
        : (C.planned(j) || C.groupPlanned(j)) && !it.planHeld && !s.planSaid ? el('p', { class: 'plan-note' + (j.plan_needs && (j.plan_needs.side !== 'copy' || planLate(j)) ? ' tone-warn' : ''), 'data-plan': '1' }, icon('clock'), el('span', null, planNote(j, Date.now()))) : null,
      // Why a planned cutover will not start, or waits, and one that did not
      // start: on the page, not only in the record. Said by the story above
      // where the machine does nothing else.
      it.planHeld && it.status !== 'plan-held' ? el('p', { class: 'plan-note tone-warn', 'data-plan-held': '1' }, icon('alert'), el('span', null, planHeldTitle(j) + STOP() + planHeldBody(j, Date.now()), unread ? null : [' ', el('span', { class: 'server-text' }, C.managerText(j.plan_held))])) : null,
      j && (j.cutover_waits || C.planned(j) && j.plan_wait) && !it.planHeld ? el('p', { class: 'plan-note tone-warn', 'data-plan-wait': '1' }, icon('clock'), el('span', null, t('plan.waits') + ' ', el('span', { class: 'server-text' }, C.managerText(j.cutover_waits || j.plan_wait))), pairActs(it)) : null,
      takenNote(it),
      !C.planned(j) && !C.groupPlanned(j) && j.plan_missed && j.state !== 'done' && j.state !== 'cutover' ? el('p', { class: 'plan-note tone-warn', 'data-plan-missed': '1' }, icon('alert'),
        el('span', null, t(j.plan_missed.group ? 'plan.missedGroup' : j.plan_missed.asked ? 'plan.missedAsked' : 'plan.missed', { at: planTime(Date.parse(j.plan_missed.at)), group: j.plan_missed.group }) + ' ', el('span', { class: 'server-text' }, C.managerText(j.plan_missed.why)), STOP() + t(j.plan_missed.group ? 'plan.missedGroupDo' : 'plan.missedDo'),
          j.plan_missed.group && j.app_group ? [' ', el('a', { href: '#/groups/' + enc(j.app_group), 'data-key': 'plan-missed-group' }, t('plan.pairGo', { name: j.app_group }))] : null),
        AC.canAct() ? button(t('plan.seen'), { variant: 'quiet', size: 'sm', key: 'plan-seen-' + j.id, onClick: function () { return perform(it, { id: 'plan-seen' }); } }) : null) : null,
      olderImageNote(it, s.iso),
      testNote(it),
      noToolsNote(it),
      putRightNotes(it),
      goBackFold(it),
      compareAtLine(j),
      verifyLine(j),
      calmLine(j, s),
      bindPicker(it));
    // The record of the migration as three tabs, one shown at a time. When
    // something stopped or a copy runs, the step-by-step record comes first.
    var stopped = it.kind === 'job' && it.job.state === 'failed';
    var spec = el('div', { class: 'spec-pair' }, SC.machinePart(it), vmSection(it), sourceSection(it), originSection(it));
    var tabs = detailTabs(it, [
      ['activity', t('tab.activity'), timelineSection(it)],
      ['copies', t('tab.copies'), copiesSection(it), (j.passes || []).length],
      ['machines', t('tab.machines'), [spec, preflightSection(it)]]
    ], stopped || busy ? 'activity' : 'copies');
    // On one column the actions come directly after what they are the answer
    // to, not after the whole record.
    var acts = actionsCard(it), narrow = oneColumn();
    var main = el('div', { class: 'detail-main' }, next, narrow ? acts : null, j.state === 'done' ? cleanupSection(it) : null, tabs);
    var aside = el('aside', { class: 'detail-aside', 'aria-label': t(narrow ? 'detail.settings' : 'detail.actions') }, narrow ? null : acts, settingsCard(it));
    page.appendChild(el('div', { class: 'detail-grid' }, main, aside));
    return page;
  }
  // pairActs: its cutover waits for a machine that stands in for it: the way to that one, and the one without it.
  function pairActs(it) {
    var j = it.job, w = j.cutover_waits_for;
    if (!w && addrInUse(j).length && !j.addr_ahead.accepted_at && /^another machine on the new VM's network has/.test(j.cutover_waits || j.plan_wait)) {
      return AC.canAct() ? button(t('plan.pairOff'), { variant: 'quiet', size: 'sm', key: 'taken-off-' + it.id, onClick: function () { return perform(it, { id: 'cutover' }); } }) : null;
    }
    return !w ? null : [w.job ? U.linkButton(t('plan.pairGo', { name: w.name }), '#/machine/' + enc(w.job), { variant: 'quiet', size: 'sm' }) : null,
      AC.canAct() ? button(t('plan.pairOff'), { variant: 'quiet', size: 'sm', key: 'pair-off-' + it.id, onClick: function () { return perform(it, { id: 'cutover', noWait: true }); } }) : null];
  }
  // Where a machine comes from (docs B): one line under its name, the
  // whole of it with the machine's details.
  function originOf(it) { return (it.job && it.job.origin) || (it.src && it.src.origin) || null; }
  function originLine(it) {
    var o = originOf(it);
    if (!o) return null;
    if (o.gone) return el('p', { class: 'small warn-text', 'data-origin': 'gone' }, icon('alert'), t('origin.gone', { where: o.connection || o.site }));
    var bits = [o.site === 'local' ? t('fl.siteLocal') : o.site, o.connection, o.cluster, o.host && o.host !== o.connection ? o.host : '', o.folder].filter(Boolean);
    return bits.length ? el('p', { class: 'small muted', 'data-origin': '1' }, t('origin.from', { where: bits.join(' · ') })) : null;
  }
  function originSection(it) {
    var o = originOf(it);
    if (!o) return null;
    var from = { origin: o, machine: it.src && it.src.machine }, facts = SC.cardFacts(from), nets = SC.netNames(from).map(function (x) { return C.netNamed(x, facts[x], true); });
    var rows = [[t('origin.site'), o.site === 'local' ? t('fl.siteLocal') : o.site], [t('origin.connection'), o.connection], [t('origin.platform'), o.platform ? t('fl.plat.' + o.platform) : ''],
      [t('origin.datacenter'), o.datacenter], [t('origin.cluster'), o.cluster], [t('origin.host'), o.host], [t('origin.folder'), o.folder],
      [t('origin.networks'), nets.join(', ')], [t('origin.datastores'), (o.datastores || []).join(', ')],
      [t('origin.at'), o.at ? C.ago(o.at, Date.now()) : ''],
      // What the platform calls the VM and what people wrote about it
      // there (the hand-off record; the whole of it is in the report's CSV).
      [t('origin.ref'), (it.job && it.job.source_ref) || (it.src && it.src.vm_ref) || ''], [t('origin.serverId'), o.server_id], [t('origin.vmUuid'), o.vm_uuid], [t('origin.biosUuid'), o.bios_uuid],
      [t('origin.tags'), (o.tags || []).join(', ')],
      [t('origin.attrs'), Object.keys(o.attributes || {}).sort().map(function (k) { return k + '=' + o.attributes[k]; }).join(', ')],
      [t('origin.notes'), o.notes ? U.hintText('onotes-' + it.id, o.notes, { lines: 3, min: 200 }) : '']].filter(function (x) { return x[1]; });
    return el('section', { class: 'spec-card', 'data-origin-section': '1' }, el('h3', { class: 'spec-title' }, t('origin.title')),
      o.gone ? el('p', { class: 'small warn-text' }, t('origin.goneLong', { where: o.connection || o.site })) : null,
      U.dl(rows));
  }
  // Another manager copies this VM (docs A): a state of its own, with the
  // take-over said plainly before it is done.
  var OTHER_RE = /manager "([^"]*)" \(([0-9a-f]{8})\) is copying this VM/;
  function otherManagerCard(it) {
    var j = it.job, m = j && OTHER_RE.exec(j.detail || '');
    if (!m) return null;
    var took = (j.adopt || []).indexOf(m[2]) >= 0;
    return el('div', { class: 'next tone-warn other-manager', 'data-other-manager': m[2] },
      el('div', { class: 'next-head' }, el('span', { class: 'next-icon', 'aria-hidden': 'true' }, icon('lock')),
        el('div', { class: 'next-titles' }, el('p', { class: 'next-eyebrow' }, t('other.eyebrow')), el('h2', { class: 'next-title' }, t('other.title', { name: m[1], id: m[2] })))),
      el('p', { class: 'next-body' }, t(took ? 'other.took' : 'other.body', { name: m[1] })),
      took ? null : el('div', { class: 'row' }, button(t('other.act'), { variant: 'secondary', icon: 'key', key: 'takeover-' + j.id, onClick: function () {
        return U.dialog({ title: t('other.askTitle', { name: m[1] }), intro: t('other.askIntro', { name: m[1], id: m[2] }), lines: [t('other.l1'), t('other.l2'), t('other.l3')], icon: 'alert', danger: true, confirm: t('other.act') }).then(function (ok) {
          if (!ok) return;
          return api('/api/jobs/' + enc(j.id) + '/takeover?arg=' + m[2], { method: 'POST' }).then(function () { U.toast(t('other.done', { name: m[1] }), 'ok'); return load(); }, function (e) { failToast(e, 'err.action'); });
        });
      } })));
  }
  // detailTabs: tabs whose panels are all in the page (inactive ones
  // hidden); the choice is kept per machine across redraws.
  function detailTabs(it, list, def) {
    A.folds = A.folds || {};
    var key = 'tab-' + it.id, cur = A.folds[key] || def;
    var bar = el('div', { class: 'tabs-bar', role: 'tablist', 'aria-label': t('detail.record') });
    var panels = [];
    var pick = function (id, focus) {
      A.folds[key] = id;
      Array.prototype.forEach.call(bar.children, function (b) { var on = b.getAttribute('data-tab') === id; b.setAttribute('aria-selected', on ? 'true' : 'false'); b.setAttribute('tabindex', on ? '0' : '-1'); if (on && focus && b.focus) b.focus(); });
      // The slide-in only for a tab the person picked, not for a redraw.
      panels.forEach(function (p) { p.hidden = p.getAttribute('data-panel') !== id; if (picked && !p.hidden) p.classList.add('is-picked'); });
    };
    var picked = false;
    list.forEach(function (x, i) {
      var b = el('button', { type: 'button', class: 'tab-btn', role: 'tab', id: 'tab-' + x[0], 'aria-controls': 'panel-' + x[0], 'data-tab': x[0], key: 'dtab-' + x[0],
        on: { click: function () { pick(x[0]); }, keydown: function (e) {
          var d = e.key === 'ArrowRight' ? 1 : e.key === 'ArrowLeft' ? -1 : 0;
          if (d) { e.preventDefault(); pick(list[(i + d + list.length) % list.length][0], true); }
        } } }, el('span', null, x[1]), x[3] ? el('span', { class: 'count' }, String(x[3])) : null);
      bar.appendChild(b);
      panels.push(el('div', { class: 'tab-panel', role: 'tabpanel', id: 'panel-' + x[0], 'aria-labelledby': 'tab-' + x[0], 'data-panel': x[0] }, x[2]));
    });
    var box = el('div', { class: 'tabs' }, bar, panels);
    pick(cur);
    picked = true;
    return box;
  }
  // The disk type of the new VM as people write it. VirtIO is what the copy
  // runs on; what the migrated system gets is decided at cutover.
  function busLabel(b) { b = String(b || '').toLowerCase(); return b === 'virtio' ? t('vm.busVirtio') : b.toUpperCase(); }
  function back(href, label) { return el('a', { class: 'back', href: href }, icon('back'), label); }
  function progressBlock(it) {
    return el('div', { class: 'progress-block' }, live(it, progressNow), live(it, cpuNote),
      it.status === 'cutting-over' ? null : el('p', { class: 'muted small' }, t('story.copying.note')), // what holds in a cutover stands above
      live(it, function (x) { var tb = travelBlock(x); return tb ? fold('travel-' + x.id, t('travel.title'), tb, 'fold-quiet', 'globe') : el('span', { hidden: true }); }),
      stopLine(it, 'd-'));
  }
  // cpuNote: the running copy is held back by the CPU of the machine that
  // hashes and compresses (the manager reports it, cpuwatch.go): which
  // machine, and what more CPUs there would do.
  function cpuNote(it) {
    var j = it.job, cb = j && j.cpu_bound;
    if (!cb || (j.state !== 'syncing' && j.state !== 'cutover')) return el('span', { hidden: true });
    var where = { vmware: 'vSphere', nutanix: 'Prism', scp: 'SCP' }[it.platform] || 'HCI';
    return el('div', { 'data-cpu': cb.who }, U.callout('warn', t('cpu.title.' + cb.who, { name: cb.name || '', pct: cb.pct }),
      el('p', null, t('cpu.do.' + cb.who, { name: cb.name || '', where: where })), { cls: 'callout-sm', icon: 'info' }));
  }
  // disksNow: how many disks are copied, and how many have been. Which one comes next
  // goes by its size; an older sender goes by their numbers and does not say how many.
  function disksNow(p) {
    var done = p.at_once ? p.disks_done || 0 : p.disk;
    return p.at_once > 1 ? t('prog.disks', { n: p.at_once, done: done, of: p.disks }) : t('prog.disk', { n: Math.min(done + 1, p.disks), of: p.disks });
  }
  function progressNow(it) {
    var e = etaOf(it), p = it.job.progress, holds = C.waitsHours(it.job) ? [] : HC.times.nowLines(it.job.speed_now); // else the text above says it
    return el('div', { class: 'progress-live' },
      el('div', { class: 'progress-top' }, U.ring(p && p.total_size ? e.pct : 0, it.status === 'cutting-over' ? 'warn' : null),
        el('div', { class: 'progress-nums' }, el('span', { class: 'progress-pct' }, p && p.total_size ? Math.floor(e.pct) + '%' : '…'),
          e.bps > 0 && !isOffline() ? el('span', { class: 'progress-rate' }, t('machines.rate', { size: C.size(e.bps) })) : null)),
      U.progress(p && p.total_size ? e.pct : 0, t('prog.aria', { name: it.name }), it.status === 'cutting-over' ? 'warn' : null),
      el('p', { class: 'muted small' }, progressText(it, e),
        p && p.sent_bytes ? ' · ' + t('prog.sent', { size: C.size(p.sent_bytes) }) : '',
        p && p.disks > 1 ? ' · ' + disksNow(p) : '',
        p && p.read_errors ? ' · ' + t('prog.readErrors', { n: p.read_errors }) : ''),
      p && p.link && p.link.gives ? el('p', { class: 'muted small', 'data-link': 'gives' }, t('prog.link')) : null,
      holds.length ? el('p', { class: 'muted small', 'data-speed-now': it.job.speed_now.do }, holds.join(' ')) : null);
  }
  // How this copy travels: its route, how it is protected, how much the
  // compression saves and which side is the slow one right now. All of it
  // is what the sending side measured and reported with its progress.
  function travelBlock(it) {
    var p = it.job.progress, src = it.src || {};
    if (!p || !p.total_size) return null;
    var rows = [], via = src.via;
    var route = p.mode === 'relay' ? t('travel.relay') : p.mode === 'direct' ? t('travel.direct') : '';
    if (via) route = t(it.platform === 'hyperv' ? 'travel.viaHost' : 'travel.viaCollector', { name: via, where: collWhere(it.platform || src.platform) }) + (route ? ' · ' + route : '');
    if (route) rows.push([t('travel.route'), route]);
    rows.push([t('travel.protection'), p.secure ? t('travel.secure', { how: p.secure }) : t('travel.secureAlways')]);
    if (p.sent_bytes > 0 && p.wire_bytes > 0 && p.wire_bytes < p.sent_bytes * 0.97) {
      rows.push([t('travel.compression'), t('travel.compressed', { raw: C.size(p.sent_bytes), wire: C.size(p.wire_bytes), x: (p.sent_bytes / p.wire_bytes).toFixed(1) }) +
        (p.effort > 1 ? ' · ' + t('travel.harder') : '')]);
    }
    var read = (p.read_ms || 0) + (p.turn_ms || 0), total = read + (p.wait_ms || 0) + (p.pack_ms || 0) + (p.send_ms || 0), lim = '';
    if (total >= 5000) {
      var best = 0;
      [['read', read], ['wait', p.wait_ms], ['pack', p.pack_ms], ['send', p.send_ms]].forEach(function (x) { if ((x[1] || 0) > best) { best = x[1]; lim = x[0]; } });
      if (best * 100 < total * 40) lim = '';
      if (lim === 'send' && p.link && p.link.gives) lim = 'link';
      rows.push([t('travel.limit'), lim === 'link' ? t('travel.limit.link', { now: t('machines.rate', { size: C.size(p.link.rate) }), best: t('machines.rate', { size: C.size(p.link.best) }) })
        : lim ? t('travel.limit.' + lim + (lim === 'read' && via ? 'Via' : ''), { pct: Math.round(best * 100 / total) }) : t('travel.limit.none')]);
    }
    return el('dl', { class: 'travel', 'data-travel': lim || 'none', 'aria-label': t('travel.title') },
      rows.map(function (r) { return el('div', { class: 'travel-row' }, el('dt', null, r[0]), el('dd', null, r[1])); }));
  }
  // stopLine: "Stop this copy" under a running copy; while a stop is on its
  // way, or once the guest adaptation has begun (it cannot be interrupted),
  // a sentence instead.
  function stopLine(it, keyPrefix) {
    var j = it.job;
    if (!j || (j.state !== 'syncing' && j.state !== 'cutover')) return null;
    if (j.stopping) return el('p', { class: 'stop-note small', 'data-stop': 'stopping', role: 'status' }, t('stop.stopping'));
    if (j.adapting && !(j.heard && j.heard.freeing)) { // then that line says it
      // How long it takes is said only as measured here, never promised.
      var ai = (A.S && A.S.adapt_in) || {};
      return el('p', { class: 'stop-note small', 'data-stop': 'cannot' }, t('stop.cannot'),
        ai.of > 0 ? ' ' + t(ai.of > 1 ? 'stop.cannot.typical' : 'stop.cannot.typical1', { n: ai.of, time: C.duration(ai.typical_seconds) }) : '');
    }
    var a = it.actions.filter(function (x) { return x.id === 'stop'; })[0];
    if (!a) return null;
    var b = actionButton(it, a, 'secondary', { size: 'sm', keyPrefix: keyPrefix });
    b.setAttribute('data-stop', 'button');
    return el('div', { class: 'row stop-row' }, b);
  }
  // calmLine: what the manager says while a machine waits or a pass starts
  // again by itself: news, not an error.
  function calmLine(j, s) {
    var k = j && C.calmKind ? C.calmKind(j.detail) : '';
    if (!k || roomWait(j) || retryPending(j) || C.wentBack(j) || C.afterHours(j) || /^paused by the manager: /.test(j.detail) || s && [C.managerText(j.detail), C.toReader(j.detail)].some(function (x) { return [s.server, s.body].indexOf(x) >= 0 || [s.server, s.body].indexOf(asSentence(x)) >= 0; })) return null; // the story says it
    return el('p', { class: 'plan-note calm-note', 'data-calm': k }, icon(k === 'retry' ? 'refresh' : 'clock'), el('span', { class: 'server-text' }, C.managerText(j.detail)));
  }
  // diagHere: something is wrong with it, and the diagnostics are asked for: they stand with the actions, with what the
  // file holds. Otherwise, and for a person who only looks, in the header of the Activity tab. Never in both.
  function diagHere(it) { return AC.canAct() && (it.tone === 'bad' || it.job.state === 'failed'); }
  function actionsCard(it) {
    if (!AC.canAct()) return el('div', { class: 'card card-actions-panel', 'data-look-only': '1' }, el('h2', { class: 'card-title' }, t('detail.actions')), el('p', { class: 'muted small' }, t('acct.lookOnly')));
    // After the migration, Remove agent lives in the Clean up block.
    // Stop this copy sits under the progress bar (progressBlock).
    // A cutover that waits for a person is given up from here.
    var j = it.job, acts = it.actions.filter(function (a) { return a.id !== 'bind' && (a.id !== 'stop' || a.waits || j.state === 'failed' || it.status === 'handover-failed') && !(a.id === 'remove-agent' && it.job.state === 'done'); });
    var primary = acts.filter(function (a) { return a.primary; })[0];
    // In sight: the one thing to do and what belongs to it. Rarely needed
    // ones wait behind "More"; what takes something away sits at the foot.
    var RARE = { interval: 1, verify: 1, 'start-at': !C.startsAt(j) }, FOOT = { 'remove-agent': 1, stop: 1 };
    var others = acts.filter(function (a) { return !a.primary && a.id !== 'delete' && !RARE[a.id] && !a.rare && !FOOT[a.id]; });
    var rare = acts.filter(function (a) { return !a.primary && (RARE[a.id] || a.rare); });
    var foot = acts.filter(function (a) { return !a.primary && FOOT[a.id]; });
    var del = acts.filter(function (a) { return a.id === 'delete'; })[0];
    var cut = primary && primary.id === 'cutover' ? primary : null;
    var cutSecondary = !cut ? acts.filter(function (a) { return a.id === 'cutover' && !a.rare; })[0] : null;
    var card = el('div', { class: 'card card-actions-panel' });
    // The button comes first, what it does below it: on a failed machine
    // the list used to push the button off the screen.
    var lastPass = C.lastPass(j);
    var silentNow = silent(it);
    var cutList = null;
    if (cut || cutSecondary) {
      // The story above already says the state: the card is "Actions".
      card.appendChild(el('h2', { class: 'card-title' }, t('detail.actions')));
      cutList = fold('cut-what-' + it.id, t('cut.allSteps'), [
        el('ol', { class: 'cut-steps' }, C.cutoverSteps(j, it.manual, C.hasAgent(it.src), null, it.src).map(function (k) { return el('li', null, t(k)); }))], 'cut-what fold-quiet', 'list');
    } else {
      card.appendChild(el('h2', { class: 'card-title' }, t('detail.actions')));
      if (it.stage.busy && !primary && !others.length && !rare.length && !foot.length) card.appendChild(el('p', { class: 'muted small' }, t('detail.busyNoActions')));
    }
    var col = el('div', { class: 'stack' });
    // No cutover can start while the source or the new VM is not reporting: what
    // can be done stands first, below it the button that would only fail, off, with the reason.
    var OFF = { cutover: silentNow, sync: noCopy(it), 'sync-now': noCopy(it), verify: noCopy(it) };
    var act = function (a, variant) {
      return OFF[a.id] ? button(t(a.label), { variant: variant, disabled: true, key: 'd-' + it.id + ':' + a.id + '-off' }) : actionButton(it, a, variant, { keyPrefix: 'd-' });
    };
    var shown = [primary, cutSecondary].concat(others).filter(function (a, i, all) { return a && all.indexOf(a) === i; });
    var offs = shown.filter(function (a) { return OFF[a.id]; });
    shown.filter(function (a) { return !OFF[a.id]; }).forEach(function (a) {
      col.appendChild(act(a, a === primary ? 'primary' : 'secondary'));
      if (a.id === 'cutover') { col.appendChild(el('p', { class: 'muted small action-note' }, t('cut.note'))); col.appendChild(cutList); }
    });
    if (offs.length) col.appendChild(el('div', { class: 'stack', 'data-cut-not-now': it.status }, offs.map(function (a) { return act(a, 'secondary'); }),
      el('p', { class: 'muted small action-note' }, t({ 'src-offline': 'cut.notNow.src', 'src-put-back': 'cut.notNow.putBack' }[it.quiet || it.status] || 'cut.notNow.rcv'))));
    if (cutList && silentNow) col.appendChild(cutList);
    var wrong = diagHere(it), moreItems = rare.map(function (a) { return act(a, 'quiet'); });
    // A single one stands there itself: "More" with one line behind it is a click for nothing. Not one that core.js keeps
    // out of sight on purpose (rare): the second of two ways, or the look for a fault a minute after a start.
    if (moreItems.length) col.appendChild(moreItems.length > 1 || rare[0].rare ? U.more(t('bulk.more'), moreItems, { key: 'd-more-' + it.id, variant: 'quiet' }) : moreItems[0]);
    card.appendChild(col);
    if (wrong) card.appendChild(el('div', { class: 'card-diag' }, downloadLink(it, 'secondary', 'sm', 'd-dl-'), el('p', { class: 'muted small hint-line' }, U.hintText('dlh-' + it.id, t('trail.downloadHint')))));
    if (del || foot.length) card.appendChild(el('div', { class: 'card-foot' }, foot.map(function (a) { return actionButton(it, a, 'quiet-danger', { keyPrefix: 'd-' }); }),
      del ? actionButton(it, del, 'quiet-danger', { keyPrefix: 'd-' }) : null, del ? el('span', { class: 'muted small' }, j.state === 'done' ? tw('detail.removeDoneHint', j) : t(noNewVm(j) ? 'detail.removeHint.none' : 'detail.removeHint')) : null));
    return card;
  }
  // toForm: to a form that was opened in the Settings card, which may be far below.
  function toForm(sel) {
    render();
    var n = A.mainEl && A.mainEl.querySelector(sel);
    if (n && n.scrollIntoView) n.scrollIntoView({ block: 'center' });
    var f = n && n.querySelector && n.querySelector('input,select');
    if (f && f.focus) f.focus();
  }
  // fixHere: a new VM that could not be made is most often fixed by another
  // name or another place for it. Those controls are in the Settings card:
  // the failure box opens them and goes there.
  function fixHere(it) {
    var j = it.job;
    if (!j || j.state !== 'failed' || j.vm || j.receiver || !AC.canAct()) return null;
    return el('div', { class: 'row', 'data-fix-here': '1' }, el('span', { class: 'small muted' }, t('fix.here')),
      AC.limited() ? null : button(t('fix.rename'), { variant: 'secondary', size: 'sm', key: 'd-fix-rename', onClick: function () { A.forms.rename = { id: j.id, name: j.name, err: null }; toForm('[data-form="rename"]'); } }),
      button(t('rt.change'), { variant: 'secondary', size: 'sm', key: 'd-fix-retarget', onClick: function () {
        A.forms.retarget = { id: j.id, tgt: SC.fromTarget(j.target, j.destination), err: null }; A.forms.rewave = null; A.forms.jset = null; toForm('[data-form="retarget"]');
      } }));
  }
  function yesNo(v) { return v ? t('common.yes') : t('common.no'); }
  // scheduleNow: how often it is copied, and why that is once a day although something else was set
  // (manager/stood.go). Of a machine that only a person copies: what its last copy did to the VM.
  function scheduleNow(it, open) {
    var j = it.job, d = j.daily, now = C.intervalText(j.interval_min), last = (C.lastOkCopy(j) || {}).stood;
    var longest = function (s) { return Math.max(s.made_ms || 0, s.gone_ms || 0) / 1000; };
    if (j.state === 'done') return now;
    if (d && !d.off && j.interval_min === 1440) {
      var was = C.intervalText(d.was);
      return el('div', { 'data-daily': String(d.was) }, now, el('p', { class: 'small muted' }, t('sched.daily', { took: t('dur.s', { s: longest(d.stood).toFixed(1) }), was: inSentence(was) })),
        open ? button(t('sched.asBefore', { every: was }), { variant: 'secondary', size: 'sm', key: 'd-as-before', onClick: function () { return perform(it, { id: 'interval', arg: String(d.was) }); } }) : null);
    }
    if (!j.interval_min && last && longest(last) >= 2) return el('div', { 'data-stood': '1' }, now, el('p', { class: 'small muted' }, t('sched.stood', { took: t('dur.s', { s: longest(last).toFixed(1) }) })));
    return now;
  }
  // canSet: not once the cutover has started (the manager refuses it then, also
  // while the last copy before it runs).
  function canSet(j) { return j.state !== 'done' && j.state !== 'cutover' && !j.then_cutover && AC.canAct(); }
  // timesByOthers: what somebody else has set for it and holds now, which stands beside its own.
  function timesByOthers(j) {
    return (j.speed_now && j.speed_now.for !== 'machine' ? HC.times.nowLines(j.speed_now, true).slice(0, 1) : []).map(function (s) { return el('p', { class: 'small muted' }, s); });
  }
  function settingsCard(it) {
    var j = it.job;
    var path = { auto: 'path.auto', direct: 'path.direct', relay: 'path.relay' }[j.path] || 'path.auto';
    var open = canSet(j);
    // While the settings are being changed the form stands in place of
    // the lists: a setting is on the card once, not read above and asked
    // below.
    if (open && A.forms.jset && A.forms.jset.id === j.id) {
      return el('div', { class: 'card card-settings', 'data-settings': 'edit' }, el('h2', { class: 'card-title' }, t('detail.settings')), settingsForm(it, A.forms.jset));
    }
    // A migrated machine copies no more: what was set is a record then. Its wave and its group still lead somewhere.
    var was = j.state === 'done', wave = hasCap('waves') ? [t('wv.field'), j.wave ? el('a', { href: '#/waves/' + enc(j.wave), 'data-wave-now': j.wave }, j.wave) : el('span', { class: 'muted', 'data-wave-now': '' }, t('wv.none'))] : null;
    var first = U.dl([
      [t('setup.name'), nameField(it, open)],
      [t('setup.dest'), el('span', { 'data-dest-now': j.destination, 'data-into': intoPool(j) ? '1' : null }, whereLabel(j))],
      intoPool(j) ? [t('tg.madeOn'), el('span', { class: 'muted' }, destLabel(j.destination))] : null,
      was ? null : wave,
      was ? null : GP.jobRow(j),
      [t('setup.schedule'), scheduleNow(it, open)],
      [t('setup.after'), el('span', { class: 'set-after' }, icon(AFTER_ICON[C.sourceAfter(j)]), t('after.' + C.sourceAfter(j)))],
      // Who set the machine up, and when (the job keeps both).
      j.created && !C.isZeroTime(j.created) ? [t('detail.setUp'), el('span', { 'data-set-up-by': j.account || 'admin', title: j.created }, t('detail.setUpBy', { when: planTime(Date.parse(j.created)), who: j.account || t('hk.au.admin') }))] : null
    ]), all = U.dl([
      [t('detail.freeze'), yesNo(j.freeze)],
      [t('setup.start'), it.manual ? t('detail.manualStart') : j.source_found_off && !j.start_destination ? t('setup.start.off') : yesNo(j.start_destination)],
      C.hasAgent(it.src) ? [t('setup.removeAgent'), yesNo(!j.keep_agent)] : null,
      [t('setup.keepMac'), yesNo(j.keep_mac)],
      j.keep_uuid ? [t('setup.keepUuid'), el('span', { 'data-uuid-left': j.uuid_left || '' }, j.uuid_left ? t('common.no') + '. ' + t('kid.left.' + j.uuid_left) : yesNo(true))] : null,
      it.manual ? null : [t('setup.virtio'), (j.params || {}).virtio === 'off' ? t('detail.virtioOff') : t('detail.virtioOn')],
      it.manual ? null : [t('setup.display'), el('span', { 'data-display': displayMode(j) }, t('display.' + displayMode(j)))],
      isNutanix(it.src) ? [t('setup.nutanixPD'), el('span', { 'data-nutanix-pd': nxpdMode(j) }, t('nxpd.mode.' + nxpdMode(j)))] : null,
      srcTPM(it.src) === 'yes' || tpmMode(j) !== 'source' ? [t('setup.tpm'), el('span', { 'data-tpm': tpmMode(j) }, tpmLabel(tpmMode(j), it.src))] : null,
      [t('setup.disks'), el('span', { 'data-disks-left': (j.disks_left || []).length, 'data-usb-left': usbLeft(it).length }, (j.disks || []).length ? j.disks.filter(function (x) { return (j.empty_disks || []).indexOf(x) < 0; }).join(', ') : t(usbLeft(it).length ? 'setup.disksOwn' : 'setup.disksAll'),
        disksOut(it) ? ' · ' + t('setup.disksLeft', { list: disksOut(it) }) : '',
        (j.empty_disks || []).length ? el('span', { 'data-disks-new': j.empty_disks.length }, ' · ' + t('newdisk.list', { list: j.empty_disks.join(', ') })) : null,
        open ? (j.written_over || []).filter(function (w) { return w.copies > 1 && (j.empty_disks || []).indexOf(w.disk) < 0; }).map(function (w) {
          return el('div', { class: 'small muted', 'data-written-over': w.disk }, t('newdisk.over', { disk: w.disk, size: C.size(w.day) }));
        }) : null)],
      (j.cards_left || []).length ? [t('setup.cards'), el('span', { 'data-cards-left': j.cards_left.length }, t('setup.cardsLeft', { list: j.cards_left.map(function (k) { return k.slice(k.indexOf(' ') + 1); }).join(', ') }))] : null,
      j.plain_disks && (j.plain_changes || []).length ? [t('setup.raid'), el('ul', { class: 'dl-list', 'data-job-plain': '1' }, (j.plain_changes || []).map(function (c) { return el('li', null, t('setup.plainLine', { set: c.set, from: (c.from || []).join(', '), size: C.size(c.size) })); }))]
        : j.raid_as_is ? [t('setup.raid'), el('span', { 'data-job-plain': '0' }, t('detail.raidAsIs'))] : null,
      (j.params || {}).adapt === 'off' ? [t('setup.asIs'), el('span', { 'data-job-asis': '1' }, t('common.yes'))] : null,
      [t('tm.title'), el('span', { 'data-times-is': '1' }, HC.times.say(j.times), timesByOthers(j))],
      [t('setup.path'), t(path)],
      j.no_compress ? [t('detail.compress'), t('common.no')] : null,
      [t('rec.field'), el('span', { 'data-record-now': (j.params || {}).change_record || 'default' }, t('rec.mode.short.' + ((j.params || {}).change_record || 'default')))]
    ]);
    if (was) return el('div', { class: 'card card-settings', 'data-settings': 'was' }, el('h2', { class: 'sr-only' }, t('detail.settings')),
      j.wave && wave || j.app_group ? U.dl([j.wave ? wave : null, GP.jobRow(j)]) : null, addressFold(it, open), fold('was-' + it.id, t('detail.settingsWere'), [first, all], 'fold-quiet'));
    return el('div', { class: 'card card-settings', 'data-settings': 'read' }, el('h2', { class: 'card-title' }, t('detail.settings')), first,
      fold('set-' + it.id, t('detail.moreSettings'), all, 'fold-quiet'), addressFold(it, open), NT.hookFold('machine', j.id, j.id), open ? retargetBlock(it) : null);
  }
  // settingsForm: what was chosen at the set-up and can still change until
  // the cutover starts. Only what differs is sent; a change holds from the
  // next copy. Nothing here touches the source or the new VM now.
  function openSettings(it) {
    var j = it.job;
    A.forms.jset = { id: j.id, times: HC.times.draft(j.times), path: j.path || 'auto', freeze: !!j.freeze, start_destination: !!j.start_destination,
      remove_agent: !j.keep_agent, keep_mac: !!j.keep_mac, keep_uuid: !!j.keep_uuid, virtio: (j.params || {}).virtio !== 'off', after: C.sourceAfter(j), err: null,
      cpus: String((j.spec || {}).cpus || ''), mem_gb: (j.spec || {}).memory_mb ? String(Math.round((j.spec.memory_mb / 1024) * 100) / 100) : '', sizeErr: null,
      record: (j.params || {}).change_record || 'default', nutanix_pd: nxpdMode(j), tpm: tpmMode(j), display: displayMode(j), empty: {} };
    (j.empty_disks || []).forEach(function (x) { A.forms.jset.empty[x] = true; });
    A.forms.retarget = null; A.forms.rewave = null; render();
  }
  // macOnHCI: this source is a VM on HCI, of which the manager refuses to keep the MAC addresses. Where that is on, it can be
  // switched off.
  function macOnHCI(node, on) { return !on && !!HC.hcisrc.forNode(A.S, node); }
  // macHint: own: a person makes the new VM, and may put it on the network beside the source.
  function macHint(own) { return t('setup.keepMacHint') + (own ? ' ' + t('setup.keepMacOwn') : ''); }
  // idLate: SCP made the new VM already, and gives a hardware id only to one that it is making.
  function idLate(it) { return !!it.job.vm && (it.dest || {}).driver === 'scp'; }
  // uuidHint: SCP has no word for the serial number of a disk.
  function uuidHint(dest) { return (dest || {}).driver === 'hci' && feat('jobs.disk-serials') ? 'setup.keepUuidHci' : 'setup.keepUuidHint'; }
  function settingsForm(it, F) {
    var j = it.job, m = (it.src && it.src.machine) || {}, madeByHand = it.manual && !!j.vm;
    var noMac = madeByHand || macOnHCI(j.source_node, j.keep_mac);
    var offered = C.sourceChoices(m);
    if (offered.indexOf(F.after) < 0) F.after = 'keep';
    var canSize = !j.vm && !!j.spec && !it.manual, canRecord = !AC.limited();
    var onNew = newVMDisks(it), maybe = onNew.filter(function (d) { return F.empty[d.name] || canBeEmpty(it.src, onNew, d); });
    var emptyNow = function () { return maybe.filter(function (d) { return F.empty[d.name]; }).map(function (d) { return d.name; }); };
    var save = function () {
      var T = TM.ready(F.times);
      // The size of the new VM, while it is not made.
      var cpus = +String(F.cpus || '').trim(), memMB = Math.round(+String(F.mem_gb || '').trim() * 1024), sp = j.spec || {};
      F.sizeErr = canSize && (!(cpus >= 1 && cpus <= 512 && Math.floor(cpus) === cpus) || !(memMB >= 512)) ? t('jset.sizeError') : null;
      if (!T || F.sizeErr) { render(); return null; }
      var ch = {};
      if (canSize && cpus !== sp.cpus) ch.cpus = cpus;
      if (canSize && Math.ceil(memMB / 512) * 512 !== sp.memory_mb) ch.memory_mb = memMB;
      if (canSize && F.tpm !== tpmMode(j)) ch.tpm = F.tpm;
      if (!it.manual && F.display !== displayMode(j)) ch.display = F.display;
      if (HC.times.changed(F.times, j.times)) ch.times = T.times;
      if (F.path !== (j.path || 'auto')) ch.path = F.path;
      if (canFreeze(m) && F.freeze !== !!j.freeze) ch.freeze = F.freeze;
      if (!it.manual && F.start_destination !== !!j.start_destination) ch.start_destination = F.start_destination;
      if (C.hasAgent(it.src) && F.remove_agent !== !j.keep_agent) ch.keep_agent = !F.remove_agent;
      if (!noMac && F.keep_mac !== !!j.keep_mac) ch.keep_mac = F.keep_mac;
      if (F.keep_uuid !== !!j.keep_uuid) ch.keep_uuid = F.keep_uuid;
      if (isNutanix(it.src) && F.nutanix_pd !== nxpdMode(j)) ch.nutanix_pd = F.nutanix_pd;
      var empty = emptyNow();
      if (maybe.length && empty.join('\n') !== (j.empty_disks || []).join('\n')) ch.empty_disks = empty;
      // The disk type after the cutover: with the rest when the manager
      // takes it there, else by its own action.
      var vChanged = !it.manual && F.virtio !== ((j.params || {}).virtio !== 'off'), vOwn = vChanged && !feat('settings.virtio');
      if (vChanged && !vOwn) ch.virtio = F.virtio;
      var any = Object.keys(ch).length > 0, afterChanged = F.after !== C.sourceAfter(j);
      // How far the source's record of what changed is trusted: its own
      // action, saved with the rest.
      var recChanged = canRecord && F.record !== ((j.params || {}).change_record || 'default');
      var done = function () { A.forms.jset = null; if (any || afterChanged || vOwn || recChanged) U.toast(t('jset.saved'), 'ok'); refreshJob(j.id); render(); };
      var p = any ? api('/api/jobs/' + enc(j.id) + '/settings?arg=' + enc(JSON.stringify(ch)), { method: 'POST' }) : Promise.resolve();
      return p.then(function () { return vOwn ? api('/api/jobs/' + enc(j.id) + '/virtio?arg=' + (F.virtio ? 'on' : 'off'), { method: 'POST' }) : null; })
        .then(function () { return recChanged ? api('/api/jobs/' + enc(j.id) + '/change-record?arg=' + enc(F.record), { method: 'POST' }) : null; })
        .then(function () { return afterChanged ? saveSourceAfter(j, F.after) : true; }).then(function (ok) { if (ok) done(); }, function (e) { F.err = e.message; render(); });
    };
    return el('div', { class: 'retarget', 'data-form': 'jset' }, el('p', { class: 'small muted' }, t('jset.intro')),
      TM.control(F.times, { key: 'js-times', one: true, ask: function () { return maybe.length ? { job: j.id, empty_disks: emptyNow() } : { job: j.id }; } }),
      U.field(t('setup.path'), U.select(F, 'path', [['auto', t('path.auto')], ['direct', t('path.direct')], ['relay', t('path.relay')]], { key: 'js-path' })),
      canFreeze(m) && !C.srcOff(it.src, j) ? freezeBox(F, m, j, { key: 'js-freeze' }) : null,
      it.manual ? null : U.checkbox(F, 'start_destination', t('setup.start'), t(j.source_found_off || C.srcOff(it.src, j) ? 'setup.startHint.off' : 'setup.startHint'), { key: 'js-start' }),
      C.hasAgent(it.src) ? U.checkbox(F, 'remove_agent', t('setup.removeAgent'), t('setup.removeAgentHint'), { key: 'js-agent' }) : null,
      U.checkbox(F, 'keep_mac', t('setup.keepMac'), madeByHand ? t('jset.macByHand') : noMac ? t('setup.macHci') : macHint(it.manual), { key: 'js-mac', disabled: noMac }),
      it.manual || !feat('jobs.hardware-id') ? null : U.checkbox(F, 'keep_uuid', t('setup.keepUuid'), t(idLate(it) ? 'setup.keepUuidLate' : uuidHint(it.dest)), { key: 'js-uuid', disabled: idLate(it) }),
      it.manual ? null : U.checkbox(F, 'virtio', t('setup.virtio'), t('setup.virtioHint'), { key: 'js-virtio' }),
      it.manual ? null : U.field(t('setup.display'), U.select(F, 'display', ['auto', 'vmware', 'qxl', 'std', 'cirrus'].filter(function (k) { return k !== 'cirrus' || !/uefi/i.test((j.spec || {}).firmware || ''); }).map(function (k) { return [k, t('display.' + k)]; }), { key: 'js-display' }), { hint: t('display.hint') }),
      isNutanix(it.src) ? nxpdField(F, it.src, 'js-nxpd') : null,
      maybe.length ? el('fieldset', { class: 'fs fs-inner', 'data-jset-empty': String(maybe.length) }, el('legend', { class: 'field-label' }, t('newdisk.choose')),
        el('p', { class: 'field-hint' }, t('newdisk.hint')),
        maybe.map(function (d) { return U.checkbox(F.empty, d.name, diskText(d), emptyShares(d), { key: 'js-empty-' + d.name, onChange: function () { F.times.again(); } }); })) : null,
      canSize ? el('fieldset', { class: 'fs fs-inner', 'data-jset-size': '1' }, el('legend', { class: 'field-label' }, t('jset.size')),
        el('p', { class: 'field-hint' }, t('jset.sizeHint', { cpus: m.cpus || (j.spec || {}).cpus, mem: C.size(((m.memory_mb || (j.spec || {}).memory_mb) || 0) * 1048576) })),
        U.field(t('jset.cpus'), U.input(F, 'cpus', { inputmode: 'numeric', key: 'js-cpus', onInput: function () { render(); } }),
          // HCI and SCP give no VM 3 or 5: said where one of the two numbers is such a one.
          { hint: !it.manual && [m.cpus, +String(F.cpus || '').trim()].some(function (n) { return n > 1 && n % 2 === 1; }) ? t('jset.cpusEven') : null }),
        U.field(t('jset.mem'), U.input(F, 'mem_gb', { inputmode: 'decimal', key: 'js-mem' }), { error: F.sizeErr }),
        tpmField(F, it.src, 'js-tpm')) :
        j.vm && !it.manual ? el('p', { class: 'small muted', 'data-jset-size': 'made' }, t('jset.sizeMade')) : null,
      // A list, not the three cards of the set-up: this card is narrow.
      U.field(t('setup.after'), U.select(F, 'after', offered.map(function (k) { return [k, t('after.' + k)]; }), { key: 'js-after', onChange: function () { render(); } }),
        { hint: t(afterHintKey(F.after, m, C.srcOff(it.src, j), C.offFirst(j, it.src))) }),
      canRecord ? U.field(t('rec.field'), U.select(F, 'record', ['default', 'off', 'checked', 'trusted'].map(function (k) { return [k, t('rec.mode.short.' + k)]; }), { key: 'js-record' })) : null,
      el('p', { class: 'small muted' }, t(madeByHand ? 'jset.fixed.own' : 'jset.fixed')),
      F.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-jset-refusal': '1' }, icon('alert'), C.managerText(F.err)) : null,
      el('div', { class: 'row' }, button(t('rt.save'), { variant: 'primary', size: 'sm', key: 'js-save', onClick: save }),
        button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'js-cancel', onClick: function () { A.forms.jset = null; render(); } })));
  }
  // nameField: the new VM's name, which can change until the VM is made
  // (a name the platform refused no longer means setting the machine up
  // again; field report 2026-12-04).
  function nameField(it, open) {
    var j = it.job, F = A.forms.rename && A.forms.rename.id === j.id ? A.forms.rename : null;
    var can = open && !j.vm && !AC.limited();
    if (!F) {
      return el('span', { class: 'row name-now' }, el('span', { class: 'server-text', 'data-vm-name': j.name }, j.name),
        can ? button(t('detail.rename'), { variant: 'quiet', size: 'sm', key: 'd-rename', onClick: function () { A.forms.rename = { id: j.id, name: j.name, err: null }; render(); } }) : null);
    }
    var save = function () {
      var v = String(F.name || '').trim();
      if (!v) { F.err = t('detail.renameEmpty'); render(); return null; }
      return api('/api/jobs/' + enc(j.id) + '/rename?arg=' + enc(v), { method: 'POST' }).then(function () {
        A.forms.rename = null; U.toast(t('done.rename', { name: v }), 'ok'); refreshJob(j.id);
      }, function (e) { F.err = e.message; render(); });
    };
    return el('div', { class: 'rename', 'data-form': 'rename' }, U.input(F, 'name', { key: 'd-rename-in', onEnter: save }),
      el('p', { class: 'small muted' }, t('detail.renameHint')),
      F.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-rename-refusal': '1' }, icon('alert'), F.err) : null,
      el('div', { class: 'row' }, button(t('rt.save'), { variant: 'primary', size: 'sm', key: 'd-rename-save', onClick: save }),
        button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'd-rename-cancel', onClick: function () { A.forms.rename = null; render(); } })));
  }
  // addressFold: the address of each network card on the new VM (manager/newaddr.go): as on the source, or another one. It
  // opens by itself where the manager found that the new VM is on another network than the source.
  function addressFold(it, open) {
    var j = it.job, cards = j.addresses || [], set = cards.filter(function (c) { return c.address; });
    if (!cards.length || !open && !set.length) return null;
    var plain = function (l) { return (l || []).map(function (a) { return a.split('/')[0]; }).join(', '); };
    var key = 'addr-' + it.id, asks = open && cards.some(function (c) { return c.other_network; }), taken = open && cards.filter(function (c) { return c.taken_by && !c.set; });
    // In a tenant's subnet a card has one address: that of the source that fits (keeps), or one that SCP chooses.
    var scps = function (c) { return c.tenant && c.network && !c.keeps; }, news = (taken && taken.length ? taken : cards).map(function (c) { return c.taken || c.address || c.gone && c.keeps; }).filter(Boolean).join(', ');
    A.folds = A.folds || {};
    if (asks && A.folds[key] == null) A.folds[key] = true;
    // After the cutover: one that was not set, until the new system reports it (a person set it there, manager/aftercheckrun.go).
    var is = ((j.check || {}).rows || []).some(function (r) { return r.key === 'cards' && r.state === 'checked'; });
    var missed = open || is ? [] : set.filter(function (c) { return c.not_set && !c.set; });
    var sum = missed.length ? t('addr.sum.notSet', { addrs: missed.map(function (c) { return c.address; }).join(', ') }) : t(asks ? 'addr.sum.need' : taken && taken.length ? 'addr.sum.taken' : news ? 'addr.sum.set' : cards.some(scps) ? 'addr.sum.scp' : 'addr.sum.same', { addrs: news });
    var head = function (c) { return cards.length > 1 ? el('p', { class: 'fold-sub' }, t('addr.card', { n: c.card })) : null; };
    if (!open) {
      return fold(key, sum, set.map(function (c) {
        return el('div', { 'data-addr-card': String(c.card) }, head(c), is ? null : addressNotes(c), U.dl([[t('addr.new'), c.address], c.gateway ? [t('addr.gw'), c.gateway_card ? t('addr.gwCard', { n: c.gateway_card }) : c.gateway] : null, (c.dns || []).length ? [t('addr.dns'), c.dns.join(', ')] : null]));
      }), 'fold-quiet', 'net');
    }
    // What the person typed stays through a live update; until then the form shows what the manager has.
    var F = A.forms.addr;
    if (!F || F.id !== j.id || !F.typed) {
      F = A.forms.addr = { id: j.id, err: F && F.id === j.id ? F.err : null, cards: cards.map(function (c) { return { address: c.address || '', gateway: c.gateway || '', dns: (c.dns || []).join(', ') }; }) };
    }
    var save = function (keep) {
      return api('/api/jobs/' + enc(j.id) + '/addresses', { method: 'POST', body: { cards: cards.map(function (c, i) {
        var f = F.cards[i] || {}, a = keep ? '' : String(f.address || '').trim();
        return a ? { card: c.card, address: a, gateway: String(f.gateway || '').trim(), dns: String(f.dns || '').split(/[\s,;]+/).filter(Boolean) } : { card: c.card };
      }) } }).then(function (r) {
        var some = ((r && r.addresses) || []).some(function (c) { return c.address; });
        A.forms.addr = null; A.folds[key] = false; U.toast(t(some ? 'addr.saved' : cards.every(scps) ? 'addr.keptScp' : 'addr.kept', { name: it.name }), 'ok'); refreshJob(j.id);
      }, function (e) { F.err = e.message; render(); });
    };
    var form = cards.map(function (c, i) {
      var f = F.cards[i] || (F.cards[i] = {}), src = plain(c.source), gone = c.gone || [], had = C.ipv4(c.source).length;
      if (had < 2 && (c.address || c.dhcp)) gone = []; // the form says it already, or it is as DHCP means it
      var more = el('div', { class: 'stack addr-more', hidden: !String(f.address || '').trim() });
      var typed = function () { F.typed = true; F.err = null; more.hidden = !String(f.address || '').trim(); };
      var box = function (k, hint) { return U.field(t('addr.' + k), U.input(f, { new: 'address', gw: 'gateway', dns: 'dns' }[k], { key: 'd-addr-' + k + '-' + c.card, onInput: typed, onEnter: function () { save(false); } }), { hint: hint }); };
      more.appendChild(box('gw', c.gateway_card ? t('addr.gwOwn', { n: c.gateway_card }) : c.router ? t('addr.gwHint', { router: c.router }) : t('addr.gwNone')));
      more.appendChild(box('dns', t(c.dhcp ? 'addr.dnsDHCP' : 'addr.dnsHint')));
      return el('div', { class: 'stack', 'data-addr-card': String(c.card), 'data-addr-other': c.other_network ? '1' : null }, head(c),
        c.other_network ? el('p', { class: 'small' }, t('addr.need', { net: c.network, addrs: src }), c.may_ask_dhcp ? ' ' + t('addr.needDHCP') : null)
          : src && !(gone.length === had && had) ? el('p', { class: 'small muted' }, t(c.dhcp ? 'addr.srcDHCP' : 'addr.src', { addrs: src })) : null,
        gone.length ? el('p', { class: 'small', 'data-addr-gone': String(gone.length) }, icon('info'), ' ', tn('addr.gone', gone.length, { addrs: gone.join(', ') })) : null,
        addressNotes(c),
        box('new', c.network ? t(!c.tenant ? 'addr.newIn' : c.keeps ? 'addr.newKeeps' : 'addr.newTenant', { net: c.network, ip: c.keeps }) : t('addr.newLong')), more);
    });
    return fold(key, sum, el('div', { class: 'stack', 'data-form': 'addresses' }, form,
      F.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-addr-refusal': '1' }, icon('alert'), F.err) : null,
      el('p', { class: 'small muted' }, t('addr.how'), asks ? ' ' + t('addr.later') : null),
      el('div', { class: 'row' }, button(t('rt.save'), { variant: 'primary', size: 'sm', key: 'd-addr-save', onClick: function () { return save(false); } }),
        asks || set.length ? button(t(cards.every(scps) ? 'addr.scp' : 'addr.keep'), { variant: 'quiet', size: 'sm', key: 'd-addr-keep', onClick: function () { return save(true); } }) : null)), asks || taken ? '' : 'fold-quiet', 'net');
  }
  // addressNotes: what stands in the way of a new address: somebody has it, the new VM is on another network than it, or its
  // boot image cannot set it; after the cutover, that it was not set.
  function addressNotes(c) {
    if (!c.address && !c.taken) return [];
    var ip = c.taken || c.address.split('/')[0], over = c.not_set && !c.older_image;
    return [c.taken_by && !c.set ? t('addr.taken', { ip: ip, mac: c.taken_by }) : '', c.outside && !c.set ? t('addr.outside', { ip: ip, net: c.network }) : '',
      c.older_image ? t('addr.older') : over ? t('addr.notSet', { ip: ip, why: C.managerText(c.not_set) }) : ''].filter(Boolean)
      .map(function (s) { return el('p', { class: 'small', 'data-addr-note': ip }, icon('alert'), ' ', s); });
  }
  // addressCut: the same in the cutover dialog, with the address each card gets, unless the note on whom the machine
  // connects to names it already and there is one that goes.
  function addressCut(cc) {
    var byOther = ((cc.address_taken || {}).taken || []).length > 0; // takenCut says who has one
    var said = (cc.roles || []).filter(function (r) { return r.kind === 'new-address'; }).map(function (r) { return r.name; }).join(', ').split(', ');
    return (cc.addresses || []).map(function (c) {
      var src = (c.source || []).map(function (a) { return a.split('/')[0]; }).join(', '), notes = addressNotes(byOther ? Object.assign({}, c, { taken_by: '' }) : c), gone = C.fewIPs(c.gone || []);
      if (c.address && !notes.length && said.indexOf(c.address.split('/')[0]) >= 0 && (c.gone || []).length < 2) return null;
      var other = ' ' + t('cc.addr.need', { title: t('addr.title'), where: t('detail.settings') });
      return el('div', { 'data-cc-addr': String(c.card) }, el('p', { class: 'plan-note' }, icon(c.address && !notes.length ? 'net' : 'info'), el('span', null, c.address ? t(gone ? 'cc.addr.set' : 'cc.addr.only', { new: c.address, old: gone })
        : c.keeps ? t('cc.addr.one', { ip: c.keeps, gone: gone }) : c.tenant ? t('cc.addr.scp', { old: gone }) + other : t('addr.need', { net: c.network, addrs: src }) + other)), notes);
    });
  }
  // Until the cutover starts: where it goes, and its wave, can change. The
  // manager checks it as at creation; its refusal is shown as it said it.
  function retargetBlock(it) {
    var j = it.job, R = A.forms.retarget && A.forms.retarget.id === j.id ? A.forms.retarget : null;
    var W2 = A.forms.rewave && A.forms.rewave.id === j.id ? A.forms.rewave : null;
    if (!R && !W2) {
      return el('div', { class: 'row retarget-row' },
        // A VM that a person made is where it is: hcimig neither moves it nor makes it again (jset.fixed.own).
        it.manual && j.vm ? null : button(t('rt.change'), { variant: 'secondary', size: 'sm', icon: 'arrow', key: 'd-retarget', onClick: function () { var tg = SC.fromTarget(j.target, j.destination); A.forms.retarget = { id: j.id, tgt: tg, err: null }; A.forms.rewave = null; render(); } }),
        hasCap('waves') ? button(t('rt.wave'), { variant: 'quiet', size: 'sm', icon: 'wave', key: 'd-rewave', onClick: function () { A.forms.rewave = { id: j.id, wave: j.wave || '', err: null }; A.forms.retarget = null; render(); } }) : null,
        button(t('jset.change'), { variant: 'quiet', size: 'sm', key: 'd-jset', onClick: function () { openSettings(it); } }),
        // Not where a cutover has started and stopped: it can be changed until the next one.
        j.passes && j.passes.length && !(j.state === 'failed' && C.lastPass(j).final) ? el('p', { class: 'muted small action-note' }, t('rt.after')) : null);
    }
    if (W2) {
      return el('div', { class: 'retarget', 'data-form': 'rewave' }, WV.pickField(W2, { key: 'rw', none: true }),
        W2.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-rewave-refusal': '1' }, icon('alert'), W2.err) : null,
        el('div', { class: 'row' }, button(t('rt.save'), { variant: 'primary', size: 'sm', key: 'rw-save', onClick: function () {
          return WV.pickResolve(W2).then(function (w) {
            if (w == null) return;
            return api('/api/machines/act', { method: 'POST', body: { action: 'set-wave', ids: [j.id], arg: w } }).then(function (r) {
              var no = (r.refused || [])[0];
              if (no) { W2.err = no.reason; render(); return; }
              A.forms.rewave = null; U.toast(w ? t('rt.waveSet', { wave: w }) : t(j.cutover_plan ? 'rt.waveOutPlan' : 'rt.waveOut'), !w && j.cutover_plan ? 'warn' : 'ok'); refreshJob(j.id); load();
            }, function (e) { W2.err = e.message; render(); });
          });
        } }), button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'rw-cancel', onClick: function () { A.forms.rewave = null; render(); } })));
    }
    // The new VM exists: its place is a fact, unless the person chooses to
    // have hcimig delete it and make it again with what is chosen here. An
    // SCP pool on the same destination can still be chosen.
    var hasVm = !!(j.vm && j.vm.id), canRemake = hasVm && !it.manual && j.state !== 'syncing', remake = canRemake && !!R.remake;
    var stays = hasVm && !remake ? j.destination : '', some = !stays || intoPool(j) || SC.poolsOn(stays).length > 0;
    var takes = function (x) { return (j.cards_left || []).indexOf(String(x.mac || '').toLowerCase() + ' ' + x.name) < 0; }, rtNets = SC.cardNets(it.src, takes);
    return el('div', { class: 'retarget', 'data-form': 'retarget' }, // A machine that goes to a plain destination is not told about SCP pools.
      stays ? el('p', { class: 'small muted', 'data-rt-stays': stays }, t(intoPool(j) ? 'rt.introCopied' : canRemake ? 'rt.introMade' : 'rt.introBusy')) : null,
      SC.targetPart(R.tgt, { key: 'rt', srcNets: rtNets, facts: SC.cardFacts(it.src), many: SC.manyAddrs(it.src, takes), made: stays ? (j.made || {}) : null, stays: stays, page: true }),
      canRemake ? U.checkbox(R, 'remake', t('rt.remake'), t((j.passes || []).length ? 'rt.remakeHintCopied' : 'rt.remakeHint'), { key: 'rt-remake', onChange: function () { render(); } }) : null,
      R.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-retarget-refusal': '1' }, icon('alert'), R.err) : null,
      el('div', { class: 'row' }, !some ? null : button(t(remake ? 'rt.saveRemake' : 'rt.save'), { variant: remake ? 'danger' : 'primary', size: 'sm', key: 'rt-save', onClick: function () {
        var miss = SC.missing(R.tgt, rtNets);
        if (miss) { R.err = miss; render(); return null; }
        var put = function () {
          return api('/api/jobs/' + enc(j.id) + '/target' + (remake ? '?remake=1' : ''), { method: 'PUT', body: SC.targetOf(R.tgt) }).then(function () {
            A.forms.retarget = null; U.toast(t(remake ? 'rt.savedRemake' : 'rt.saved', { name: it.name }), 'ok'); refreshJob(j.id); // the job alone, not the whole state
            if (remake) load();
          }, function (e) { R.err = e.message; render(); });
        };
        if (!remake) return put();
        // Deleting a VM and its copy: said in full, and the name is typed.
        return U.dialog({ title: t('rt.remake.title', { name: it.name }), danger: true, typed: it.name, typedLabel: t('confirm.typeName', { name: it.name }), confirm: t('rt.saveRemake'),
          lines: [t('rt.remake.l1', { vm: j.vm.name, dest: whereLabel(j) }), t((j.passes || []).length ? 'rt.remake.l2Copied' : 'rt.remake.l2'), t('rt.remake.l3')] })
          .then(function (ok) { if (ok) return put(); });
      } }), button(t(some ? 'common.cancel' : 'common.close'), { variant: 'quiet', size: 'sm', key: 'rt-cancel', onClick: function () { A.forms.retarget = null; render(); } })));
  }
  // ------------------------------------------------------------ Clean up
  // A finished machine: each thing hcimig created for it and its state.
  var CLEAN_TONE = { removed: 'ok', nothing: 'ok', detached: 'ok', agentless: 'ok', bootimage: 'ok', none: 'ok', vss: 'ok', there: 'warn', kept: 'neutral', removing: 'info',
    partial: 'warn', refused: 'bad', unreachable: 'bad', unknown: 'neutral', 'not-run': 'warn', manual: 'warn', collector: 'info', host: 'info', decrypted: 'warn' };
  // cleanOpen: a clean-up row that still asks something of a person (a
  // state that is not fine, a button, a command to run, something only they
  // can look at). Not one that was kept on purpose, though it can be removed.
  function cleanOpen(r) { var tone = CLEAN_TONE[r.state] || 'neutral'; return r.state !== 'kept' && (r.state === 'unknown' || tone === 'warn' || tone === 'bad' || !!r.can || !!r.command); }
  function cleanRowsOf(it) { return C.cleanupRows(it, it.src && it.src.via ? viaIsHyperv(it.src.via) : false); }
  function cleanLeft(it) { return it.job && it.job.state === 'done' ? cleanRowsOf(it).filter(cleanOpen).length + (HC.hcisrc.waits(A.S, it) ? 1 : 0) : 0; }
  // What is left for a person stays open as cards; everything else is one
  // quiet line that opens (a record, not a notice).
  function cleanupSection(it) {
    var rows = cleanRowsOf(it), open = rows.filter(cleanOpen), fine = rows.filter(function (r) { return !cleanOpen(r); });
    var hs = HC.hcisrc.cleanRow(A.S, it), hsOpen = hs && HC.hcisrc.waits(A.S, it);
    var names = fine.map(function (r) { return t('clean.' + r.id); }).concat(hs && !hsOpen ? [t('clean.hcisrc')] : []).join(', ');
    var sec = U.section(t('clean.title'), [open.length || hsOpen ? el('ul', { class: 'cleanup-list' }, open.map(function (r) { return cleanupRow(it, r); }), hsOpen ? hs : null) : null,
      names ? fold('clean-fine-' + it.id, t('clean.fine', { names: names }), [el('ul', { class: 'cleanup-list' }, fine.map(function (r) { return cleanupRow(it, r); }), hsOpen ? null : hs)], 'fold-quiet', 'check') : null], { cls: 'sec-cleanup' });
    sec.setAttribute('data-clean-left', String(cleanLeft(it)));
    return sec;
  }
  function pathList(items, cls) {
    return items && items.length ? el('ul', { class: 'cleanup-paths' + (cls ? ' ' + cls : '') }, items.map(function (p) { return el('li', { class: 'server-text' }, p); })) : null;
  }
  // cleanState: the badge of a row, where the state's own word would not be about this row.
  var CLEAN_BADGE = { 'agent.unknown': 'manual', 'snapshots.agentless': 'vss', 'snapshots.bootimage': 'none' };
  function cleanupRow(it, r) {
    var src = it.src ? it.src.name : it.name, vars = { src: src, name: r.name || '' };
    var res = r.removal && r.removal.result, g = r.guest;
    var extra = [];
    if (r.id === 'agent') {
      if (res && (res.program === 'after-exit' || res.program === 'at-restart')) extra.push(el('p', { class: 'small' }, t('clean.program.' + res.program, vars)));
      if (r.state === 'partial') extra.push(pathList(res && res.left));
      if (r.state === 'refused' && (r.removal.detail || (res && res.detail))) extra.push(el('p', { class: 'small server-text' }, asSentence(C.managerText(r.removal.detail || res.detail))));
      if (res && res.shutdown === 'requested' && r.state !== 'after-off') extra.push(el('p', { class: 'small muted' }, t(res.then === 'disconnect' ? 'clean.netoff' : 'clean.shutdown')));
      if (r.command) extra.push(U.copyBox(r.command, { label: r.state === 'unreachable' ? null : t('clean.command', vars) })); // that state's text names it
      if (r.can) extra.push(el('div', { class: 'row' }, button(t('act.removeAgent'), { variant: 'secondary', size: 'sm', key: 'clean-remove-' + it.id, onClick: function () { return perform(it, { id: 'remove-agent' }); } })));
    }
    if (r.id === 'guest' && (r.state === 'unknown' || r.state === 'not-run')) extra.push(pathList(r.look));
    if (r.id === 'guest' && g) {
      if (r.state === 'removed') extra.push(pathList(g.removed));
      if (r.state === 'partial') extra.push(pathList((g.refused || []).concat(g.skipped || [])));
    }
    if (r.left) {
      vars = { src: src, name: r.left.names, at: planTime(r.left.next) };
      extra.push(r.left.why ? el('p', { class: 'small server-text' }, asSentence(C.managerText(r.left.why))) : null, el('div', { class: 'row' },
        button(t('act.retryNow'), { variant: 'secondary', size: 'sm', key: 'clean-tidy-' + it.id, onClick: function () { return perform(it, { id: 'tidy-source' }); } }),
        it.src && it.src.online ? null : button(t('act.tidyGone'), { variant: 'quiet', size: 'sm', key: 'clean-tidy-gone-' + it.id, onClick: function () { return perform(it, { id: 'tidy-gone' }); } })));
    }
    if (r.id === 'via') extra.push(el('div', { class: 'row' }, U.linkButton(t('clean.via.link'), r.state === 'host' ? '#/add/hyperv' : '#/add/vmware', { variant: 'secondary', size: 'sm' })));
    return el('li', { class: 'cleanup-row', 'data-cleanup': r.id, 'data-state': r.state },
      el('div', { class: 'cleanup-head' }, el('span', { class: 'cleanup-what' }, t('clean.' + r.id)), U.badge(CLEAN_TONE[r.state] || 'neutral', t('clean.state.' + (CLEAN_BADGE[r.id + '.' + r.state] || r.state)))),
      el('p', { class: 'small muted' }, t(r.id !== 'guest' || r.state !== 'unknown' && r.state !== 'not-run' ? 'clean.' + r.id + '.' + r.state : (r.look || []).length ? 'clean.guest.look' : 'clean.guest.unknown', vars)), extra);
  }
  function diskBytes(j) { return ((j.spec && j.spec.disk_mb) || []).reduce(function (a, b) { return a + b; }, 0) * 1048576; }
  // The copy that compares every block: due, running, or its result.
  // rowOf: the machine's row of /api/machines (short_cutover is there), read
  // once per minute for the open machine.
  function rowOf(id) {
    var R = A.rows || (A.rows = {}), x = R[id];
    if (!x || (!x.loading && Date.now() - x.at > 60000)) {
      x = R[id] = Object.assign(x || {}, { loading: true, at: x ? x.at : 0 });
      api('/api/machines?q=' + enc(id) + '&page_size=5&facets=0').then(function (r) {
        x.row = ((r && r.machines) || []).filter(function (m) { return m.id === id; })[0] || null;
      }, function () {}).then(function () { x.loading = false; x.at = Date.now(); requestRender(); });
    }
    return x.row || null;
  }
  // shortLine: that the cutover reads or compares the whole disk, as a quiet
  // fact; that it copies only what changed is the usual case and needs no
  // word. It belongs with the copies, not in the next-step panel: there it
  // read as if it were about the step at hand.
  function shortLine(r, off) {
    var sc = r && r.short_cutover;
    if (!sc || sc.short && sc.record !== 'checked') return null;
    if (sc.missed > 0) return null; // said loudly above (record_wrong)
    var text = t(sc.short ? ofOff('sc.shortChecked', off) : 'sc.long');
    return el('p', { class: 'section-intro', 'data-short-cutover': sc.short ? (sc.record || 'yes') : 'no' },
      el('span', null, text, !sc.short && sc.why ? [' ', el('span', { class: 'server-text muted' }, C.managerText(sc.why))] : null));
  }
  // compareAtLine: what is copied ahead of a planned cutover, and when that
  // starts: the whole disk is compared (its record is checked), or what was
  // written since the last copy is brought over.
  function compareAtLine(j) {
    var fc = j && j.cutover_forecast, at = fc && (fc.compare_at || fc.copy_at);
    if (!at) return null;
    var o = { class: 'plan-note' };
    o[fc.compare_at ? 'data-compare-at' : 'data-copy-at'] = at;
    return el('p', o, icon('clock'), el('span', null, t(ofOff(fc.compare_at ? 'cc.compareAt' : 'cc.copyAt', j.source_off === true), { at: planTime(at) })));
  }
  // recordWrongLoud: a notice only while there is something to know before
  // acting: the blocks are not repaired yet, or a cutover that was asked
  // for was held back by the compare that found them. Once the copy has
  // repaired them by itself it is a quiet line with the copies.
  function recordWrongRepaired(j) { var w = j.record_wrong; return !w || w.repaired !== false; }
  function recordWrongLoud(j) { return !!(j && j.record_wrong && j.state !== 'done' && (!recordWrongRepaired(j) || j.record_wrong.audit)); }
  function recordWrongQuiet(j) {
    var w = j && j.record_wrong;
    if (!w || recordWrongLoud(j)) return null;
    return el('p', { class: 'section-intro', 'data-record-quiet': String(w.missed) }, t('rec.wrong.quiet', { how: recKindName(w.kind) || w.how || '', n: w.missed, when: C.when(w.at, Date.now()) }));
  }
  // recordWrongCallout: the source's record missed blocks. One notice:
  // what was found and when, that the copy repaired it, and what that means
  // for the cutover (it compares the whole disk; how long, when known).
  // A warning once repaired; red only while the copy that found it has not
  // ended well (nothing repaired yet).
  function recordWrongCallout(w, small, j, fc) {
    var repaired = w.repaired !== false;
    fc = fc || (j && j.cutover_forecast) || {};
    var secs = fc.seconds > 0 ? fc.seconds + (fc.compare_seconds > 0 ? fc.compare_seconds : 0) : 0;
    var c = U.callout(repaired ? 'warn' : 'bad', t(repaired ? 'rec.wrong.repairedTitle' : 'rec.wrong.title'), [
      el('p', null, repaired ? t('sc.missed', { how: recKindName(w.kind) || w.how || '', n: w.missed }) : t('rec.wrong.notYet', { how: recKindName(w.kind) || w.how || '', n: w.missed }),
        ' ', el('span', { class: 'muted' }, t(w.audit ? 'rec.wrong.audit' : 'rec.wrong.sample', { when: C.when(w.at, Date.now()) }))),
      el('p', { 'data-record-means': secs ? 'time' : 'long' }, secs ? t('rec.wrong.meansTime', { time: C.duration(secs) }) : t('rec.wrong.means'))],
      { icon: 'alert', cls: (small ? 'callout-sm ' : '') + 'record-wrong' });
    c.setAttribute('data-record-wrong', String(w.missed));
    c.setAttribute('data-record-repaired', repaired ? '1' : '0');
    return c;
  }
  // trackingCallout: the source platform's record of writes does not answer
  // (tracking_fail): every copy compares whole disks, the final one too.
  // With the way to repair it, as long as a copy can be started.
  function trackingCallout(it, small, dlg) {
    var j = it.job, f = j && j.tracking_fail;
    if (!trackingDead(j)) return null;
    // Another platform's record, or that of the agent on the machine, cannot be reset.
    var vm = it.platform === 'vmware', can = vm && (j.state === 'synced' || j.state === 'failed');
    // doubt: it answers, and is known to leave writes out after this.
    var kind = f.doubt && HC.hasText('trk.doubt.' + f.doubt) ? f.doubt : '';
    var c = U.callout('warn', t(!vm ? 'stepname.source.tracking-dead' : f.doubt ? 'trk.doubt.title' : 'trk.title'), [
      kind ? el('p', { 'data-tracking-doubt': kind }, t('trk.doubt.' + kind)) : null,
      el('p', null, t(kind === 'host' || kind === 'beside' || !vm ? 'trk.meansHost' : 'trk.means'))], // what a reset does to the source is said in the question
      { icon: 'clock', cls: (small ? 'callout-sm ' : '') + 'tracking-dead',
        actions: can ? [U.button(t('trk.do'), { variant: 'secondary', size: 'sm', key: 'trk-' + (small ? 'cut-' : '') + j.id,
          onClick: function () { if (dlg && dlg.close) dlg.close(); return perform(it, { id: 'reset-tracking' }); } })] : null });
    c.setAttribute('data-tracking-dead', String(f.count || 1));
    return c;
  }
  function trackingDead(j) { return !!(j && j.tracking_fail && j.tracking_fail.dead && j.state !== 'done' && j.state !== 'cutover'); }
  function recKindName(k) { return HC.hasText('rec.kind.' + k) ? t('rec.kind.' + k) : k || ''; }
  // jobIso: the boot image for the new VM of this job that a person makes
  // by hand. It carries a code for this job's new VM only, which is taken
  // back when it is started from it again. Not for an account that only looks.
  function jobIso(j) {
    if (!AC.canAct()) return null;
    return el('div', { class: 'job-iso row', 'data-job-iso': j.id },
      isoLink(t('iso.downloadJob'), '/dl/site.iso?job=' + enc(j.id), 'secondary', 'hcimig-' + String(j.name || j.id).replace(/[^A-Za-z0-9._-]+/g, '-') + '.iso'),
      el('span', { class: 'small muted' }, t('iso.jobNote')));
  }
  // refusedVM: a machine that was started from this image is not taken as
  // the new VM. The manager says why and what to do.
  function refusedVM(j, s) {
    var r = j && j.new_vm_refused;
    if (!r || String(s.server || '').indexOf(C.managerText(r.text)) >= 0) return null;
    return el('p', { class: 'plan-note tone-warn', 'data-refused-vm': '1' }, icon('alert'), el('span', { class: 'server-text' }, C.managerText(r.text)));
  }
  // heardLine: all of the running copy is on the new VM, and its source is given free.
  function heardLine(j) {
    if (!j || !j.heard || !j.heard.freeing || (j.state !== 'syncing' && j.state !== 'cutover')) return null;
    return el('p', { class: 'plan-note', 'data-heard': 'freeing' }, icon('clock'), el('span', null, t('heard.freeing')));
  }
  // unreadableJob: a copy met parts of the source it could not read
  // (round 10). A final pass refuses the cutover there unless someone chose
  // to go on with zeros. With a holder (the Cut over dialog) the choice is a
  // box sent with the cutover; on the machine page it is a button.
  function unreadableJob(j, small, holder) {
    var u = j.unreadable, size = C.size(u.bytes || 0);
    var choice = null, at;
    if (holder) {
      holder.zeros = !!u.accepted;
      var box = el('input', { type: 'checkbox', class: 'check-input', 'data-unreadable-zeros': '1' });
      box.checked = !!u.accepted;
      box.addEventListener('change', function () { holder.zeros = box.checked; });
      choice = el('label', { class: 'check' }, box, el('span', null, t('unr.zeros')));
    }
    var c = U.callout(u.accepted ? 'warn' : 'bad', t('unr.title', { size: size }), [
      u.detail ? el('p', { class: 'small server-text' }, (at = /could not be read \((.+?)\): /.exec(u.detail)) ? t('unr.where', { where: unreadPlaces(at[1]) }) : C.managerText(u.detail)) : null,
      el('p', { class: 'small' }, t(u.accepted ? 'unr.accepted' : 'unr.refused', { when: u.accepted_at ? C.when(u.accepted_at, Date.now()) : '' })),
      choice], { icon: 'alert', cls: (small ? 'callout-sm ' : '') + 'unreadable-job',
      actions: holder ? null : [U.button(t(u.accepted ? 'unr.undo' : 'unr.zeros'), {
        variant: 'secondary', size: 'sm', key: 'unr-' + j.id,
        onClick: function () { return acceptUnreadable(j, !u.accepted); } })] });
    c.setAttribute('data-unreadable-job', u.accepted ? 'accepted' : 'refused');
    return c;
  }
  // unreadPlaces: "PhysicalDrive1 at 128849018880" in the reader's words. An older agent gives no name, and its numbers begin at 0.
  function unreadPlaces(s) {
    return s.split(', ').map(function (x) {
      var m = /^(.+) at (\d+)$/.exec(x), d = m && /^disk (\d+)$/.exec(m[1]);
      return m ? t('unr.place', { disk: d ? t('unr.disk', { n: +d[1] + 1 }) : m[1], at: C.size(+m[2]) }) : x;
    }).join(', ');
  }
  function acceptUnreadable(j, yes) {
    return api('/api/jobs/' + enc(j.id) + '/accept-unreadable?arg=' + (yes ? 'yes' : 'no'), { method: 'POST' })
      .then(function () { U.toast(t(yes ? 'unr.done.yes' : 'unr.done.no', { name: j.name }), 'ok'); return load(); }, function (e) { failToast(e, 'err.action'); });
  }
  function verifyLine(j) {
    if (!j || j.state === 'done') return null;
    var v = C.verifyOf(j), p = v.last;
    if (v.running) return el('p', { class: 'plan-note', 'data-verify': 'running' }, icon('refresh'), el('span', null, t('verify.running')));
    if (v.due) return el('p', { class: 'plan-note', 'data-verify': 'due' }, icon('clock'), el('span', null, t('verify.due')));
    if (!p) return null;
    var res = !p.ok ? t('verify.failed', { when: C.when(p.start, Date.now()) })
      : p.changed ? t('verify.repaired', { when: C.when(p.start, Date.now()), compared: C.size(p.compared), changed: C.size(p.changed) })
        : t('verify.same', { when: C.when(p.start, Date.now()), compared: C.size(p.compared) });
    return el('p', { class: 'plan-note' + (p.ok ? '' : ' tone-warn'), 'data-verify': p.ok ? (p.changed ? 'repaired' : 'same') : 'failed' }, icon(p.ok ? 'check' : 'alert'), el('span', null, res));
  }
  // What a copy left on the source: with the copies until the machine is
  // migrated, then with what is to be cleaned up.
  function sourceLeftLine(j) {
    var l = j.source_left;
    return l && j.state !== 'done' ? el('p', { class: 'section-intro', 'data-source-left': '1' }, t('copies.left', { name: l.names, at: planTime(l.next) }), l.why ? el('span', { class: 'server-text' }, ' ' + C.managerText(l.why)) : null) : null;
  }
  function copiesSection(it) {
    var ps = (it.job.passes || []).slice().reverse();
    // What the cutover will copy is said while it can still copy: not once the final copy is complete and
    // only the start is open, and not below the note that says it of a record that does not answer.
    var lp = C.lastPass(it.job), over = lp && lp.final && lp.ok && lp.finalized && !lp.given_up && !it.actions.some(function (a) { return a.id === 'cutover'; });
    var sl = [recordWrongQuiet(it.job), it.job.record_wrong || over || trackingDead(it.job) ? null : shortLine(rowOf(it.id), C.srcOff(it.src, it.job)), sourceLeftLine(it.job)];
    // Before the first copy there is nothing to say about the next one.
    if (!ps.length) return U.section(t('copies.title'), [el('p', { class: 'quiet-line' }, t('copies.none')), sl[0]]);
    var chartPasses = ps.filter(function (p) { return !p.from_copy; }).slice(0, 16).reverse();
    var max = Math.max.apply(null, chartPasses.map(function (p) { return p.changed || 0; }).concat([1]));
    var chart = el('div', { class: 'chart', 'aria-hidden': 'true' }, chartPasses.map(function (p) {
      var b = el('span', { class: 'chart-bar' + (p.final ? ' is-final' : '') + (!p.ok && p.error ? ' is-bad' : '') + (!p.ok && !p.error ? ' is-running' : ''), title: C.when(p.start, Date.now()) + ' · ' + C.size(p.changed) });
      b.style.setProperty('height', Math.max(4, Math.round((p.changed || 0) * 100 / max)) + '%');
      return b;
    }));
    // The first copy is the first whole one, and each that broke off before it: none of them brought changes.
    // Once the list is full of good ones the first one has left it (goodBefore, retry.go).
    var all = it.job.passes || [], whole = all.indexOf(all.filter(function (p) { return p.ok && !p.final; })[0]);
    if (all.length >= 50 && all[0].no !== 1 && all.filter(function (p) { return p.ok; }).length >= all.length - 2) whole = -2;
    var rows = ps.map(function (p) {
      var res = p.ok ? t('copies.ok') : p.paused ? t('copies.paused') : p.stopped ? t('copies.stopped') : p.error ? C.managerText(p.error) : t('copies.running');
      return el('tr', { class: !p.ok && p.error && !p.stopped ? 'is-bad' : '' },
        el('td', { class: 'nowrap' }, C.when(p.start, Date.now())),
        el('td', null, p.from_copy ? el('span', { 'data-pass-from-copy': '1' }, t('copies.fromCopy')) : p.rehash ? el('span', { 'data-pass-verify': '1' }, (p.final ? t('copies.final') : t('copies.verify'))) : p.final ? t('copies.final') : whole === -1 || all.indexOf(p) <= whole ? t('copies.first') : t('copies.copy')),
        el('td', { class: p.ok ? 'ok-text' : p.stopped ? 'muted' : p.error ? 'bad-text server-text' : '' }, res, p.unchanged ? el('div', { class: 'small muted' }, t('copies.unchanged')) : p.not_read ? el('div', { class: 'small muted' }, t(p.checked ? 'copies.writtenChecked' : 'copies.writtenOnly', { written: C.size(p.written_read || p.written || 0), checked: C.size(p.checked || 0), skipped: C.size(p.not_read) })) : null, p.not_read && p.whole_disks ? el('div', { class: 'small muted' }, t('copies.wholeDisks', { n: p.whole_disks, size: C.size(p.whole || 0) })) : null, p.read_errors ? el('div', { class: 'small bad-text' }, t('copies.readErrors', { n: p.read_errors })) : null,
          p.ok && p === ps[0] && (p.shadow === 'live' || !p.final && C.liveVolumes(it.job)) ? el('div', { class: 'small muted', 'data-copy-live': '1' }, p.shadow === 'live' ? t('copies.live') : t('copies.liveVols', { vols: C.liveVolumes(it.job) })) : null, // what the new VM holds now
          p.written_during > 0 ? el('div', { class: 'small muted', 'data-written-during': String(p.written_during) }, t('copies.writtenDuring', { size: C.size(p.written_during) })) : null,
          p.unused > 0 ? el('div', { class: 'small muted', 'data-unused': String(p.unused) }, t('copies.unused', { unused: C.size(p.unused), read: C.size(p.unused_read || 0) })) : null,
          p.fs_free > 0 ? el('div', { class: 'small muted', 'data-fs-free': String(p.fs_free) }, t('copies.fsFree', { size: C.size(p.fs_free) })) : null),
        el('td', { class: 'num' }, (p.ok || p.error) && !p.from_copy ? C.size(p.changed) : '—'),
        el('td', { class: 'num' }, (p.ok || p.error) && !p.from_copy ? C.size(p.wire) : '—'),
        el('td', { class: 'num' }, p.seconds ? C.duration(p.seconds) : '—'));
    });
    return U.section(t('copies.title'), [
      el('p', { class: 'section-intro' }, t('copies.intro')), sl, chart,
      el('div', { class: 'table-wrap', tabindex: '0', role: 'region', 'aria-label': t('copies.title') }, el('table', { class: 'table table-compact copies-table' },
        el('thead', null, el('tr', null, ['copies.when', 'copies.kind', 'copies.result', 'copies.changed', 'copies.sent', 'copies.took'].map(function (k) { return el('th', { scope: 'col' }, t(k)); }))),
        el('tbody', null, rows)))]);
  }
  // Guest tools on the new VM after the cutover, as the platform reports
  // them (no deadline): waiting, running (since tools_seen), not known on
  // this platform, or the VM is gone. Older answers' missing/unknown read
  // as waiting.
  var TOOLS = { waiting: ['neutral', 'tools.waiting'], missing: ['neutral', 'tools.waiting'], unknown: ['neutral', 'tools.waiting'], running: ['ok', 'tools.running'], 'not-known': ['neutral', 'tools.notKnown'], 'vm-gone': ['warn', 'tools.vmGone'] };
  function toolsRow(j) {
    var k = j && j.tools && TOOLS[j.tools];
    if (!k) return null;
    // Times from the fields, in the viewer's zone with its name (the
    // manager's detail line prints UTC: never shown here).
    var seen = j.tools === 'running' && j.tools_seen && !C.isZeroTime(j.tools_seen) ? C.whenZoned(j.tools_seen, Date.now()) : '';
    var waiting = j.tools === 'waiting' || j.tools === 'missing' || j.tools === 'unknown';
    var since = waiting && j.tools_since && !C.isZeroTime(j.tools_since) ? C.whenZoned(j.tools_since, Date.now()) : '';
    return [t('tools.label'), el('span', { 'data-tools': j.tools }, U.badge(k[0], t(k[1])), seen ? el('span', { class: 'muted small', 'data-tools-seen': '1' }, ' ' + t('tools.seen', { when: seen })) : null,
      since ? el('span', { class: 'muted small', 'data-tools-since': '1' }, ' ' + t('tools.since', { when: since })) : null,
      j.tools === 'running' && j.tools_restart ? el('span', { class: 'muted small', 'data-tools-restart': '1' }, ' ' + t('tools.restart')) : null,
      waiting ? el('span', { class: 'muted small' }, ' ' + t('tools.waitingHint')) : null)];
  }
  // The OLD platform's guest tools found in the copied system at the
  // cutover (VMware Tools, open-vm-tools ...) and what became of each: one
  // line per product. No row when none were found, or the adaptation did
  // not say. The reason is the manager's own sentence, shown only where
  // something is left to do or was left on purpose.
  var OLDTOOLS = { scheduled: ['neutral', 'oldtools.scheduled'], removing: ['neutral', 'oldtools.removing'], removed: ['ok', 'oldtools.removed'], kept: ['neutral', 'oldtools.kept'],
    manual: ['warn', 'oldtools.manual'], failed: ['bad', 'oldtools.failed'], off: ['neutral', 'oldtools.off'], 'not-reported': ['warn', 'oldtools.notReported'] };
  function oldToolsRow(j) {
    var list = (j && j.old_tools) || [];
    if (!list.length) return null;
    return [t('oldtools.label'), el('ul', { class: 'dl-list', 'data-old-tools': '1' }, list.map(function (o) {
      var k = OLDTOOLS[o.state] || ['neutral', 'oldtools.other'];
      var net = o.state === 'removed' && o.net_changed, why = o.state !== 'removed' && o.state !== 'scheduled' && o.state !== 'removing' || net ? o.why : '';
      return el('li', { 'data-old-tool': o.state }, o.name + (o.version ? ' ' + o.version : '') + ' ', U.badge(net ? 'warn' : k[0], t(net ? 'oldtools.removedNet' : k[1])),
        o.state === 'removed' && o.restart ? el('span', { class: 'muted small' }, ' ' + t('oldtools.restart')) : null,
        why ? el('span', { class: 'muted small', 'data-old-tool-why': '1' }, ' ' + C.managerText(why)) : null);
    }))];
  }
  // placedOn: this machine's network and datastore. What its new VM was
  // made with when it exists (a destination edited since does not change
  // that); before, the machine's own choice, or the destination's setting
  // of today, said as such.
  function placedOn(it) {
    var j = it.job, p = (it.dest || {}).params || {}, tg = j.target || {}, made = j.vm && j.made ? j.made : null;
    var n = Math.max(1, ((j.spec || {}).nics || []).length), destNet = p.network_name || p.network || '', destDs = p.storage_name || p.storage || '';
    var cards = !tg.pool ? tg.cards || [] : [], nets = [], ownNet = false, i;
    for (i = 0; i < n; i++) {
      var own = cards[i] && cards[i].network;
      ownNet = ownNet || !!own;
      nets.push(made && made.networks && made.networks[i] != null ? made.networks[i] : own || destNet);
    }
    var same = nets.every(function (x) { return x === nets[0]; });
    var ds = made ? made.storage : tg.datastore || destDs, ownDs = !made && !!tg.datastore;
    var note = function (own, key) { return el('span', { class: 'muted small' }, ' ' + t(made ? 'vm.asMade' : own ? 'vm.own' : key)); };
    var netCell = el('span', { 'data-placed-net': made ? 'made' : ownNet ? 'own' : 'dest' },
      same ? nets[0] || '—' : nets.map(function (x, k) { return t('vm.cardNet', { n: k + 1, net: x || '—' }); }).join('; '), note(ownNet, 'vm.fromDest'));
    var dsCell = el('span', { 'data-placed-ds': made ? 'made' : ownDs ? 'own' : 'dest' }, ds || t(made ? 'vm.dsMadeAuto' : 'vm.datastoreAuto'), note(ownDs, 'vm.fromDest'));
    return { net: netCell, ds: dsCell };
  }
  function vmSection(it) {
    var j = it.job, s = j.spec, d = it.dest || {}, p = d.params || {};
    if (!s) return null;
    var disks = (s.disk_mb || []).map(function (mb, i) { return t(i === 0 ? 'vm.diskBoot' : 'vm.disk', { n: i + 1, size: C.size(mb * 1048576), bus: busLabel(s.disk_bus) }); });
    // The cards' model: what the VM copies with, and after the cutover what
    // the migrated system got and why (VirtIO when it carries the driver).
    var nicModel = function (n) {
      if (j.nic_after) return t('vm.nicAfter.' + (j.nic_why || 'no-driver'), { model: j.nic_after === 'virtio' ? 'VirtIO' : j.nic_after });
      return (n.model || 'e1000') === 'virtio' ? t('vm.nicVirtio') : n.model || 'e1000';
    };
    var nics = (s.nics || []).map(function (n, i) { return t('vm.nic', { n: i + 1, model: nicModel(n), mac: n.mac ? n.mac : t(it.manual ? 'vm.macManual' : 'vm.macAuto') }); });
    var rcv = it.rcv, placed = placedOn(it);
    return U.section(t('vm.title'), U.dl([
      [t('vm.name'), s.name],
      [t('vm.size'), t('vm.sizeValue', { cpus: s.cpus, mem: C.size(s.memory_mb * 1048576), fw: String(s.firmware || '').toUpperCase() })],
      [t('vm.disks'), el('ul', { class: 'dl-list' }, disks.map(function (x) { return el('li', null, x); }))],
      [t('vm.nics'), el('ul', { class: 'dl-list' }, nics.map(function (x) { return el('li', null, x); }))],
      !it.manual ? [t('vm.network'), placed.net] : null,
      !it.manual ? [t('vm.datastore'), placed.ds] : null,
      // SCP names an image of its own (image_name); HCI an ISO path (iso).
      !it.manual && j.state !== 'done' ? [t('vm.iso'), p.iso || p.image_name || t('vm.isoAuto')] : null,
      j.vm ? [t('vm.onPlatform'), j.vm.name + (j.vm.id ? ' (' + j.vm.id + ')' : '')] : null,
      toolsRow(j),
      oldToolsRow(j),
      vmAddrsRow(j),
      (j.carried || []).length ? [t('vm.carried'), j.carried.join('; ')] : null,
      j.final_id ? [t('vm.finalId'), el('span', { class: 'small', 'data-final-id': j.final_id }, el('span', { class: 'mono' }, j.final_id), el('span', { class: 'muted' }, ' ' + t('vm.finalIdHint')))] : null,
      j.vm && !it.manual && j.state === 'done' ? [t('vm.power'), powerCell(it)] : null,
      // The boot image: over when the VM runs its own system.
      rcv && j.state !== 'done' ? [t('vm.receiver'), el('span', null, rcv.name, ' ', U.badge(rcv.online ? 'ok' : 'bad', rcv.online ? t('common.online') : t('common.offline')), (rcv.ips || []).length ? ' ' + rcv.ips.join(', ') : '')] : null
    ]));
  }
  // vmAddrsRow: the addresses of the new VM's cards, and who said them:
  // the new system itself at its first start, or its platform.
  function vmAddrsRow(j) {
    var as = j.vm_addrs || [];
    if (!as.length) return null;
    return [t('vm.addrs'), el('ul', { class: 'dl-list', 'data-vm-addrs': '1' }, as.map(function (a) {
      return el('li', null, el('span', { class: 'mono' }, a.mac), ' ' + (a.addrs || []).join(', ') + ' ', el('span', { class: 'muted' }, '(' + t('vm.addrsFrom.' + (a.from === 'guest' ? 'guest' : 'platform')) + ')'));
    }))];
  }
  // lastPaused: the manager paused this machine's last copy (one more copy
  // at once from its host was tried and did not stay). queueRule says in
  // one sentence how many copies its host takes and who decided.
  function lastPaused(j) { var ps = (j && j.passes) || []; return !!(ps.length && ps[ps.length - 1].paused); }
  // waitsFor: what a copy waits its turn at (queue_for, the manager's words
  // for a gate), in the page's language, and behind which machine there.
  var GATES = [['hours', /^a time for its copies$/], ['limit', /^the limit of (\d+) Mbit\/s for (.*)$/], ['host', /^host (.*)$/], ['cluster', /^cluster (.*)$/], ['store', /^datastore (.*)$/], ['site', /^the site of (.*)$/], ['wave', /^wave (.*)$/], ['all', /^this manager/], ['create', /^the creation of new VMs on (.*)$/], ['cut', /^the cutover of (.*)$/]];
  function waitsFor(j, it) {
    var s = j.queue_for || 'host ' + (((it && it.src && it.src.machine) || {}).host || ''), hit = null;
    GATES.some(function (g) { var m = g[1].exec(s); if (m) hit = { kind: g[0], what: t('qw.' + g[0], { name: m[1] || '', n: m[1], who: m[2] ? C.whomText(m[2]) : '' }).trim() }; return !!m; });
    if (!hit) hit = { kind: '', what: s };
    hit.of = hit.kind === 'create' || hit.kind === 'cut' ? '' : j.queued_behind || '';
    return hit;
  }
  function inLineNote(j, it) {
    if (!j.queue_for) return ''; // no line keeps it: what it waits for (its source to be back) is what the manager says
    var q = waitsFor(j, it);
    // Over, and something else keeps it: the manager's line says what (calmLine).
    if (q.kind === 'hours') return C.afterHours(j) ? t('story.hours.next', { time: C.afterHours(j) }) : '';
    return t(q.of ? 'story.queuedNote' : 'story.queuedNoteFor', { name: q.of, what: q.what });
  }
  function queueRule(it) {
    var o = (A.S && A.S.options) || {};
    return o.copies_per_host ? t('story.queued.fixed', { n: o.copies_per_host }) : t('story.queued.auto', { n: hostTakes(it) });
  }
  // hostTakes: how many copies at once the machine's host takes now, or its
  // cluster where the hosts share one storage.
  function hostTakes(it) {
    var m = (it.src && it.src.machine) || {}, host = m.host || m.storage_cluster, nodes = m.host ? 1 : m.storage_nodes || 1;
    var o = (A.S && A.S.options) || {}, h = ((A.S && A.S.host_pace) || []).filter(function (x) { return x.host === host; })[0];
    return h ? h.at_once : (o.copies_per_host || 1) * nodes;
  }
  // A new VM runs the boot image it was started from. After the manager was
  // updated it still runs the older build, and the last step of a cutover
  // (adapting the copied system) is part of that image. olderImage is the
  // build such a VM runs ('' otherwise); the note says what that means and
  // offers the restart from the current image.
  function olderImage(it) {
    var v = it && it.kind === 'job' && it.rcv && it.rcv.version;
    return v && C.versionOlder(v, buildOf()) ? v : '';
  }
  // The platform's tools image is not in the new VM and hcimig cannot put
  // it there (a VM made through SCP with its boot image by id, or restarted
  // from a newer image): said before the cutover, not found after it.
  function noTools(it) {
    var j = it.job;
    if (!j || !j.vm || !j.vm.no_tools || j.state === 'done') return false;
    var win = /windows/i.test(String(((it.src || {}).machine || {}).os || (it.src || {}).os || ''));
    // Switched off for this machine or everywhere: nothing would have been
    // installed anyway (a Windows system still needs the image's driver).
    var off = (j.params || {}).guest_tools === 'off' || ((A.S && A.S.options) || {}).guest_tools === false;
    return off && !win ? false : win ? 'windows' : 'other';
  }
  function noToolsNote(it) {
    var k = noTools(it);
    if (!k) return null;
    return el('p', { class: 'plan-note', 'data-no-tools': k }, icon('info'), el('span', null, t('notools.' + k) + ' ' + t(!scpPlaced(it.job) ? 'notools.do' : it.job.state === 'cutover' ? 'notools.afterScp' : 'notools.doScp')));
  }
  // restartWait: since when the source's Windows has been waiting for a restart that it can still get before the
  // cutover: what waits for it is otherwise done in the cutover (manager/restartwait.go). One that is going off now gets it.
  function restartWait(it) {
    var j = it.job;
    return j && j.state !== 'cutover' && j.state !== 'done' && !j.source_shutting && !C.srcOff(it.src, j) ? ((it.src || {}).machine || {}).restart_wait_since : null;
  }
  function restartIs(it) { return t('rwait.is', { when: C.when(restartWait(it), Date.now()) }); }
  function restartDo(it) { return t('rwait.do') + (C.winAgent(it.src) ? '' : ' ' + t('rwait.later')); }
  function restartCut(it) {
    if (!restartWait(it)) return null;
    var c = U.callout('warn', restartIs(it), el('p', null, restartDo(it)), { cls: 'callout-sm', icon: 'clock' });
    c.setAttribute('data-restart-wait', '1');
    return c;
  }
  // otherStart: the new VM starts with BIOS and the system copied to it with UEFI, or the other way round, while a
  // person can still put it right (manager/otherstart.go).
  function otherStart(it) { var j = it.job; return j && j.state !== 'cutover' && j.state !== 'done' ? j.other_start : null; }
  function startIs(o) { return t(o.physical ? 'fwo.hw' : 'fwo.vm', { is: o.vm.toUpperCase(), needs: o.needs.toUpperCase() }); }
  function startDo(o) { return t('fwo.why') + ' ' + t(o.physical ? 'fwo.hw.' + o.needs : 'fwo.vm.do', { needs: o.needs.toUpperCase() }); }
  function startCut(it) {
    var o = otherStart(it);
    if (!o) return null;
    var c = U.callout('warn', startIs(o), el('p', null, startDo(o)), { cls: 'callout-sm', icon: 'alert' });
    c.setAttribute('data-other-start', '1');
    return c;
  }
  // noAsk: this VM's platform cannot ask its system to shut down, and what comes of that ('': it can, or nobody knows).
  function noAsk(m) { return m.shutdown_needs ? t('noask.' + m.platform, { what: m.shutdown_needs }) : ''; }
  // putRightNotes: what is better put right on the source, or on the new VM, before the cutover.
  function putRightNotes(it) {
    var j = it.job, over = !j || j.state === 'cutover' || j.state === 'done';
    var ask = !over && C.sourceAfter(j) === 'shutdown' && !C.srcOff(it.src, j) ? noAsk((it.src || {}).machine || {}) : '';
    var k = !over && j.keep_mac_for, o = otherStart(it), runs = over ? '' : idRuns(it, C.sourceAfter(j));
    return [o ? el('p', { class: 'plan-note tone-warn', 'data-other-start': '1' }, icon('alert'), el('span', null, startIs(o) + '. ' + startDo(o))) : null,
      restartWait(it) ? el('p', { class: 'plan-note', 'data-restart-wait': '1' }, icon('clock'), el('span', null, restartIs(it) + ' ' + restartDo(it))) : null,
      ask ? el('p', { class: 'plan-note', 'data-no-ask': '1' }, icon('info'), el('span', null, ask)) : null,
      k && k.what ? macNote(it, k, 'd-keep-mac') : null, // a router of which nothing was found: in its check before starting, and at the cutover
      over ? null : idNote(it, j.keep_uuid_for, 'd-keep-uuid'),
      runs ? el('p', { class: 'plan-note', 'data-id-runs': '1' }, icon('info'), el('span', null, runs), AC.canAct() && !isOffline() ? button(t('after.shutdown'), { variant: 'secondary', size: 'sm', key: 'd-id-shut', onClick: function () {
        return saveSourceAfter(j, 'shutdown').then(function (ok) { if (ok) { U.toast(t('jset.saved'), 'ok'); refreshJob(j.id); } });
      } }) : null) : null,
      !over && j.see_to ? el('p', { class: 'plan-note', 'data-see-to': '1' }, icon('info'), el('span', null, t('see.page', { what: C.seeTo(j.see_to) })),
        button(t('see.how'), { variant: 'quiet', size: 'sm', key: 'd-see-how', onClick: function () { toPreflight(it); } })) : null,
      !over && j.same_name ? el('p', { class: 'plan-note', 'data-same-name': '1' }, icon('info'), el('span', null, sameNameText(j.same_name))) : null];
  }
  // sameNameText: others have the computer name of this machine, and come into the network of its new VM (manager/samename.go).
  function sameNameText(n) {
    var more = n.with.length - 5;
    return tn('name.same', n.with.length, { names: n.with.slice(0, 5).join(', ') + (more > 0 ? ' +' + more : ''), host: n.name, net: n.network });
  }
  // toPreflight goes to the check before starting of a machine's page, whose lines say what to do.
  function toPreflight(it) {
    (A.folds = A.folds || {})['tab-' + it.id] = 'machines';
    render();
    var n = A.mainEl && A.mainEl.querySelector('[data-preflight]');
    if (n && n.scrollIntoView) n.scrollIntoView({ block: 'center' });
  }
  // putRightLines: the same for a wave or an application group: one line each, with the names of the machines, and
  // one button where that settles it for all of them.
  function putRightLines(d) {
    return ['other_start', 'restart_waits', 'shutdown_needs', 'attached', 'dhcp', 'same_name'].filter(function (k) { return d[k]; }).map(function (k) {
      var x = d[k], more = x.count - x.names.length;
      return el('p', { class: 'plan-note tone-warn', 'data-put-right': k }, icon('info'), el('span', null, tn('right.' + k, x.count, { n: x.count, names: x.names.join(', ') + (more > 0 ? ' +' + more : '') })),
        k === 'dhcp' && AC.canAct() && !isOffline() ? button(t('setup.keepMac'), { variant: 'secondary', size: 'sm', key: 'right-keep-mac', onClick: function () { return keepMacs(x.ids); } }) : null);
    });
  }
  // keepMacs: the new VMs of these machines get the MAC addresses of their sources.
  function keepMacs(ids) {
    return api('/api/machines/act', { method: 'POST', body: { action: 'settings', ids: ids, arg: { keep_mac: true } } }).then(function (r) {
      var no = (r.refused || [])[0];
      U.toast(no ? no.name + ': ' + C.managerText(no.reason) : t('jset.saved'), no ? 'bad' : 'ok');
      [A.wave, A.group].forEach(function (x) { if (x) x.at = 0; });
      render();
    }, function (e) { failToast(e, 'err.action'); });
  }
  // offFirst: its source shuts down, and the final copy begins when it is off (manager/offwait.go).
  function offFirst(j) { return !!(j && j.source_shutting && j.source_shutting.then === 'final-copy'); }
  // offWaitNote: the source was told to shut down for the cutover and is still on: for how long, and the order that
  // ends it at once.
  function offWaitNote(it) {
    var w = it.job && it.job.source_shutting;
    if (!w) return null;
    return el('p', { class: 'plan-note', 'data-off-wait': w.then }, icon('clock'), live(it, offWaitText),
      AC.canAct() && !w.cut_ordered ? button(t('act.cutPower'), { variant: 'quiet', size: 'sm', key: 'cut-power-' + it.id, onClick: function () { return perform(it, { id: 'cut-power' }); } }) : null);
  }
  function offWaitText(it) {
    var w = it.job.source_shutting, upd = ((it.src || {}).machine || {}).restart_wait_since;
    return el('span', null, [t('offw.on', { t: C.duration((Date.now() - C.ms(w.since)) / 1000) }),
      w.works && w.then !== 'new-vm' ? t('offw.works') : '',
      w.until ? t('offw.until', { at: planTime(C.ms(w.until)) }) : '',
      w.works && upd ? t('offw.updates', { when: C.when(upd, Date.now()) }) : '',
      w.cut_ordered ? t('offw.cutting', { at: C.clock(w.cut_ordered) }) : w.cut_failed ? t('offw.cutFailed', { why: w.cut_failed }) : ''].filter(Boolean).join(' '));
  }
  // oldLine: the source of a machine that is cut over, as it is now (manager/oldback.go): left running, being shut
  // down, off since. One that is off since the cutover has no line, nor what the story above says already.
  // whySaid: and why it cannot be shut down from here.
  function oldLine(it, whySaid) {
    var j = it.job, o = C.oldMachine(j), now = Date.now();
    if (!o || j.source_shutting) return null; // (offWaitNote)
    var v = j.old_vm || {}, w = v.order, says = '';
    if (w) says = t(w.by ? 'old.going.by' : 'old.going', { by: w.by, at: C.when(w.at, now) });
    else if (o.state === 'off' && !v.shut_at && !v.seen_off && j.source_by_cutover === 'was-off') says = C.leftOff(j) ? '' : t('old.wasOff');
    else if (o.state === 'off') says = v.shut_at ? t(v.shut_by ? 'old.shut.by' : 'old.shut', { by: v.shut_by, when: C.when(v.shut_at, now) }) : v.seen_off || (j.source_unsure || {}).found ? t('old.off', { when: C.when(o.since, now) }) : '';
    // One started from the boot image does not run its own system; a VM of an HCI is put back, which its clean-up row says.
    else if (o.state === 'on' && !C.oldFound(j) && ((it.src || {}).machine || {}).boot_image) says = HC.hcisrc.forNode(A.S, it.src.id) ? '' : t('old.image');
    else if (o.state && !C.oldFirst(j)) says = t('old.' + (C.oldFound(j) || o.state));
    // Why there is no button for it: where one is looked for.
    var why = !whySaid && o.cannot_shut && (C.oldFound(j) || o.state && it.src && it.src.vm_ref) ? t('old.cannot', { why: C.managerText(o.cannot_shut) }) : '';
    return says || why ? el('p', { class: 'quiet-line small', 'data-old': o.state }, icon('power'), el('span', null, says, says && why ? ' ' : '', why ? el('span', { class: 'server-text' }, why) : null)) : null;
  }
  function scpPlaced(j) { return !!(j && j.target && j.target.pool); }
  // testNote: the test VM of a test start: where it stands, what data it
  // holds, and the way to end it. It is a VM that runs on the platform
  // until a person ends the test, so it is said on the page.
  function testNote(it) {
    var j = it.job, x = j && j.test;
    if (!x) return null;
    var vm = (x.vm && x.vm.name) || '?', bad = x.state === 'failed';
    var busy = x.state === 'cloning' || x.state === 'ending';
    var why = x.detail && (bad || x.state === 'booting' && /has not reported in/.test(x.detail)); // else it is what the state says
    var asOf = x.state === 'running' && x.data_as_of && !C.isZeroTime(x.data_as_of) ? t('test.asOf', { when: C.when(x.data_as_of, Date.now()) }) : '';
    var end = AC.canAct() && !busy ? button(t('act.testEnd'), { variant: 'secondary', size: 'sm', key: 'test-end-' + j.id, disabled: isOffline(),
      onClick: function () { return perform(it, { id: 'test-end' }); } }) : null;
    return el('div', { class: 'older-image' + (bad ? ' tone-warn' : ''), 'data-test-vm': x.state },
      el('p', { class: 'small' }, el('strong', null, t('test.line', { vm: vm })), ' ', why ? el('span', { class: 'server-text' }, C.managerText(x.detail) + STOP().trim()) : t('test.state.' + x.state), asOf ? ' ' + asOf : ''),
      end ? el('div', { class: 'row' }, end) : null);
  }
  // restartCosts: what the restart of the new VM from the boot image means for what is on its disks.
  function restartCosts(j) { return t(C.wentBack(j) ? 'reimage.back' : (j.passes || []).length ? 'older.confirm.copy' : 'older.confirm.none'); }
  // hasIso: the page offers the hand-made VM's boot image already.
  function olderImageNote(it, hasIso) {
    var j = it.job, v = olderImage(it);
    if (!v || !j || j.state === 'done') return null;
    var copied = (j.passes || []).length > 0;
    var can = !it.manual && !it.stage.busy && (j.state === 'provisioned' || j.state === 'ready' || j.state === 'synced' || j.state === 'failed');
    var act = can ? button(t('older.act'), { variant: 'secondary', size: 'sm', key: 'reimage-' + j.id, disabled: isOffline(), onClick: function () {
      return U.dialog({ title: t('older.confirm.title', { name: it.name }), confirm: t('older.act'),
        lines: [t('older.confirm.l1'), restartCosts(j)] }).then(function (ok) {
        if (!ok) return;
        return api('/api/jobs/' + enc(j.id) + '/reimage', { method: 'POST' }).then(function () { U.toast(t('older.done', { name: it.name }), 'ok'); return load(); },
          function (e) { failToast(e, 'err.action'); });
      });
    } }) : null;
    return el('div', { class: 'older-image', 'data-older-image': v },
      el('p', { class: 'small' }, t('older.note', { vm: v, mgr: buildOf() }), ' ', t(it.manual ? 'older.manual' : can ? (copied ? 'older.costCopy' : 'older.costNone') : 'older.later')),
      act ? el('div', { class: 'row' }, act) : it.manual && !hasIso ? jobIso(j) : null);
  }
  // powerCell: whether the new VM of a finished migration runs, asked on
  // the platform when the page is opened (and again on request), with a
  // button to start it when it is off.
  function powerCell(it) {
    var j = it.job, all = A.vmState || (A.vmState = {}), s = all[j.id];
    var ask = function () {
      s = all[j.id] = { loading: true, power: s ? s.power : '', can_start: s ? s.can_start : false, at: Date.now() };
      api('/api/jobs/' + enc(j.id) + '/vm-state').then(function (r) { all[j.id] = { power: r.power || '', can_start: !!r.can_start, error: r.error || '', at: Date.now() }; },
        function (e) { all[j.id] = { power: '', error: (e && e.message) || String(e), at: Date.now() }; }).then(requestRender);
    };
    if (!s || (!s.loading && Date.now() - s.at > 60000)) { if (isOffline()) return el('span', { class: 'muted' }, '—'); ask(); }
    var out = el('span', { class: 'row', 'data-vm-power': s.power || (s.loading ? 'asking' : 'unknown') });
    if (s.loading && !s.power) { out.appendChild(el('span', { class: 'muted small' }, t('vm.powerAsking'))); return out; }
    if (s.power === 'running') out.appendChild(U.badge('ok', t('vm.powerOn')));
    else if (s.power === 'stopped') out.appendChild(U.badge('neutral', t('vm.powerOff')));
    else out.appendChild(el('span', { class: 'muted small' }, s.power ? s.power : t('vm.powerUnknown')));
    if (s.error) out.appendChild(el('span', { class: 'small warn-text server-text' }, s.error));
    if (s.power === 'stopped' && s.can_start) out.appendChild(button(t('vm.start'), { variant: 'secondary', size: 'sm', key: 'vm-start-' + j.id, disabled: isOffline(), onClick: function () { return startVM(it); } }));
    out.appendChild(button(t('vm.powerAgain'), { variant: 'quiet', size: 'sm', icon: 'refresh', key: 'vm-power-' + j.id, disabled: !!s.loading || isOffline(), onClick: function () { ask(); render(); } }));
    return out;
  }
  // startVM: starts the new VM of a finished migration that is off, on a person's word.
  function startVM(it) {
    var j = it.job, name = (j.vm && j.vm.name) || it.name, old = (C.oldMachine(j) || {}).state;
    var over = function () { if (A.vmState) delete A.vmState[j.id]; };
    return U.dialog({ title: t('vm.start.title', { name: name }), lines: [t('vm.start.l1'), t(old === 'off' ? 'vm.start.l2off' : 'vm.start.l2')], confirm: t('vm.start') }).then(function (ok) {
      if (!ok) return;
      return api('/api/jobs/' + enc(j.id) + '/start-vm', { method: 'POST' }).then(function () { U.toast(t('vm.started', { name: name }), 'ok'); over(); return load(); },
        function (e) { failToast(e, 'err.action'); over(); render(); });
    });
  }
  // How an agent runs (round 11 M): as the service, or in a terminal; and
  // an update it is taking by itself (from, to, tries, the last error).
  function agentRunsAs(n) {
    if (n.service == null || n.kind === 'collector' || n.kind === 'hyperv') return null;
    return el('span', { class: 'muted small', 'data-agent-service': n.service ? '1' : '0' }, ' · ' + t(n.service ? 'agent.service' : 'agent.terminal'));
  }
  function agentUpdating(n, it) {
    var u = n.updating;
    if (!u || !u.to) return null;
    if (u.put_off && n.kind === 'agent') return agentWaits(u, it);
    return el('span', { class: 'small agent-updating' + (u.error ? ' warn-text' : ' muted'), 'data-agent-updating': u.error ? 'error' : 'running' },
      t(u.error ? 'agent.updateFailed' : 'agent.updating', { to: u.to, when: C.when(u.at, Date.now()) }),
      u.error ? [' ', el('span', { class: 'server-text' }, asSentence(C.plainText(u.error))), ' ', t('agent.updateTries', { n: u.tries || 1 })] : null);
  }
  // agentWaits: its update would end the record of writes the copies go by
  // (agentupdate.go), so it is made later, or when a person orders it.
  function agentWaits(u, it) {
    return el('span', { class: 'small muted agent-updating', 'data-agent-updating': 'waits' }, t('agent.updateWaits', { to: u.to }), ' ',
      it && it.job ? button(t('agent.now.do'), { variant: 'quiet', size: 'sm', key: 'agent-now-' + it.job.id, disabled: isOffline(), onClick: function () { return perform(it, { id: 'update-agent' }); } }) : null);
  }
  // agentOlder: an agent older than the manager (pass.agent-older). Copies
  // run on it; a quiet line says whether it catches up by itself. A boot image and a reader
  // have no install command on the source (agentOlderText in agentupdate.go).
  function agentOlder(n) {
    if (!n.version || n.kind === 'collector' || n.kind === 'hyperv' || !buildOf() || !C.versionOlder(n.version, buildOf())) return null;
    var auto = ((A.S && A.S.options) || {}).agent_auto_update !== false, image = (n.machine || {}).boot_image;
    return el('span', { class: 'small muted agent-updating', 'data-agent-older': n.version },
      t(image ? 'agent.olderImage' : n.via ? 'agent.olderVia' : n.service && auto ? 'agent.olderAuto' : 'agent.olderManual', { manager: buildOf(), name: n.via }));
  }
  // limitsText: what somebody set for the machine on its platform (machine.limits).
  function limitsText(l) {
    var out = [];
    l.forEach(function (x) {
      var of = x.name || t('lim.' + x.of), n = function (v) { return Number(v).toLocaleString('en-US'); };
      if (x.max) out.push(t('lim.max', { of: of, n: n(x.max), unit: x.unit }));
      if (x.min) out.push(t('lim.min', { of: of, n: n(x.min), unit: x.unit }));
      if (x.shares) out.push(t('lim.shares', { of: of, n: HC.hasText('lim.' + x.shares) ? t('lim.' + x.shares) : x.shares }));
    });
    return out.join(' · ');
  }
  function sourceSection(it) {
    var n = it.src;
    if (!n) return null;
    var m = n.machine || {}, left = usbLeft(it).map(function (d) { return d.name; });
    return U.section(t('src.title'), U.dl([
      [t('src.name'), n.name],
      [t('src.os'), [m.os, m.kernel].filter(Boolean).join(' · ')],
      [t('src.kind'), el('span', null, t(m.boot_image ? 'platform.image' : PLATFORM_LABEL[m.platform] || 'platform.other'), ' ', untestedBadge(m.platform))],
      [t('vm.size'), t('vm.sizeValue', { cpus: m.cpus || '?', mem: C.size((m.memory_mb || 0) * 1048576), fw: String(m.firmware || '').toUpperCase() })],
      it.job && it.job.plan && it.job.plan.owner ? [t('src.owner'), el('span', { 'data-src-owner': '1' }, it.job.plan.owner)] : null,
      (m.limits || []).length ? [t('src.limits'), el('span', { 'data-src-limits': '1' }, limitsText(m.limits), el('span', { class: 'muted' }, ' · ' + t('src.limitsNot')))] : null,
      [t('vm.disks'), el('ul', { class: 'dl-list' }, (m.disks || []).concat(m.usb_disks || []).map(function (d) { return el('li', null, diskText(d, left.indexOf(d.name) >= 0)); }))],
      [t('vm.nics'), el('ul', { class: 'dl-list' }, (m.nics || []).map(function (x) { return el('li', null, C.cardText(x)); }))],
      [t('src.status'), sourceStatus(n)],
      n.via ? [t('src.via'), el('span', { 'data-via': n.via }, viaIsHyperv(n.via) ? t('src.viaHyperv', { name: n.via }) : t('src.viaText', { name: n.via, where: collWhere((n.machine || {}).platform || n.platform) }), ' ', U.badge(collectorOnline(n.via) ? 'ok' : 'bad', collectorOnline(n.via) ? t('common.online') : t('common.offline')))] : null,
      [t('src.address'), n.remote || '—'],
      clockRow(n),
      [t('src.version'), el('span', null, n.version || '—', agentRunsAs(n), agentUpdating(n, it) || agentOlder(n))]
    ].filter(Boolean)));
  }
  function preflightSection(it) {
    var lines = C.preflight(it.job);
    // A manager that no longer sends the log with the state: the same lines
    // come with the step timeline.
    var T = A.trails[it.id];
    if (!lines.length && T && T.events) lines = C.preflight(it.job, T.events.filter(function (e) { return e.step === 'preflight' && e.msg; }).map(function (e) { return 'preflight: ' + String(e.msg).replace(/^preflight: /, ''); }));
    if (!lines.length) return null;
    // hcimig makes this new VM: what a person would have to set on one of their own is not theirs to do.
    if (!it.manual) lines = lines.map(function (l) { return l.replace(/\. If you create the new VM yourself, leave Secure Boot off$/, ''); });
    var clean = lines.length === 1 && /no problems found/i.test(lines[0]);
    var sec = U.section(t('pre.title'), [clean ? null : el('p', { class: 'section-intro' }, t('pre.intro') + (it.job.state === 'done' ? '' : ' ' + t('pre.read'))),
      clean ? el('p', { class: 'quiet-line' }, icon('check'), C.managerText(lines[0])) : el('ul', { class: 'notes' }, lines.map(function (l) { return el('li', { class: 'server-text' }, C.managerText(l)); }))], { cls: 'sec-pre' });
    sec.setAttribute('data-preflight', String(lines.length));
    return sec;
  }
  // ------------------------------------------------- step timeline (trail)
  // The trail is fetched when the page is shown, when the job changes (state,
  // log, passes) and every 10 s while a pass runs; not on every render.
  function trailState(id) { return A.trails[id] || (A.trails[id] = { level: 'info', events: null, err: null, loading: false, sig: '', at: 0, more: false }); }
  function trailSig(j, level) { return [j.state, (j.log || []).length, (j.passes || []).length, j.failed_step || '', j.detail || '', j.retry_no || '', level].join('|'); }
  function ensureTrail(it) {
    var T = trailState(it.id), sig = trailSig(it.job, T.level);
    if (T.loading) return T;
    // A slim job is about to be read whole: one fetch then, not two.
    if (A.slimJobs && A.slimJobs[it.id] && T.events !== null && T.events !== undefined) return T;
    if (A.slimJobs && A.slimJobs[it.id] && A.jobLoading) return T;
    if (T.sig === sig && !(it.stage.busy && Date.now() - T.at > 10000)) return T;
    fetchTrail(it.id, T, sig);
    return T;
  }
  function fetchTrail(id, T, sig) {
    T.loading = true; T.sig = sig;
    return api('/api/jobs/' + enc(id) + '/trail?level=' + enc(T.level) + '&limit=2000').then(function (r) {
      T.events = r.events || []; T.more = !!r.more; T.err = null;
    }, function (e) {
      T.err = e;
      if (e.status === 404 && T.events === null) T.events = []; // a manager without a trail: show the plain log
    }).then(function () { T.loading = false; T.at = Date.now(); requestRender(); });
  }
  function timelineSection(it) {
    var j = it.job, T = ensureTrail(it), ui = A.forms['trail-' + it.id] || (A.forms['trail-' + it.id] = {});
    var copyText = function () { return T.events && T.events.length ? HC.trail.text(T.events) : (j.log || []).join('\n'); };
    var copy = button(t('common.copy'), { variant: 'quiet', size: 'sm', icon: 'copy', key: 'tl-copy', onClick: function () {
      return U.copyText(copyText()).then(function () { U.toast(t('common.copied'), 'ok'); });
    } });
    var problem = T.err && T.err.status !== 404 && !T.loading ? el('div', { class: 'tl-problem' },
      el('p', { class: 'quiet-line' }, icon('alert'), el('span', null, t('trail.loadErr')), ' ', el('span', { class: 'server-text' }, T.err.message || '')),
      button(t('act.retry'), { variant: 'secondary', size: 'sm', icon: 'refresh', key: 'tl-retry', onClick: function () { return fetchTrail(it.id, T, trailSig(j, T.level)); } })) : null;
    var body = HC.trail.render({ job: j, again: it.retrying, events: T.events || [], loading: T.events === null, active: it.stage.busy, ui: ui, level: T.level, more: T.more, fallback: j.log || [],
      onLevel: function (v) { T.level = v; T.events = null; fetchTrail(it.id, T, trailSig(j, v)); render(); },
      rerender: function () { render(); } });
    return U.section(t('trail.title'), [problem, body],
      { cls: 'sec-trail', aside: el('div', { class: 'row tl-actions' }, copy, diagHere(it) ? null : downloadLink(it, 'secondary', 'sm', 'tl-dl-')) });
  }

  // ------------------------------------------------------ Set up migration
  // The name a new VM gets when the field is left empty:
  // mig_<source name>_<date>-<time>, with this person's own clock. The same
  // rule as the manager's DefaultVMName (letters and digits of any script
  // and . _ - are kept, everything else becomes "-").
  function defaultVMName(source, now) {
    var d = now || new Date(), p = function (n) { return (n < 10 ? '0' : '') + n; }, name;
    try { name = String(source || '').trim().replace(new RegExp('[^\\p{L}\\p{M}\\p{N}._-]+', 'gu'), '-'); }
    catch (e) { name = String(source || '').trim().replace(/[^A-Za-z0-9._-]+/g, '-'); }
    name = Array.from(name.replace(/^[-.]+|[-.]+$/g, '')).slice(0, 40).join('').replace(/[-.]+$/, '') || 'vm';
    return 'mig_' + name + '_' + d.getFullYear() + p(d.getMonth() + 1) + p(d.getDate()) + '-' + p(d.getHours()) + p(d.getMinutes());
  }

  // collWhere: where a collector reads, by the platform of what it reads.
  function collWhere(p) { return t(p === 'nutanix' ? 'coll.where.nx' : p === 'scp' ? 'coll.where.scp' : 'coll.where.vmware'); }
  function canFreeze(m) { return !!m && ((m.platform === 'linux' && !m.boot_image) || m.platform === 'vmware'); }
  // freezeBox: the box for that. Of a Linux whose writes are not recorded they pause for the whole final copy, not for its end (C.cutoverSteps).
  function freezeBox(holder, m, j, o) {
    var k = m.platform !== 'linux' ? '' : ((j.one_moment || {}).disks || []).length ? '.all' : '.linux';
    return U.checkbox(holder, 'freeze', t('setup.freeze' + k), t('setup.freezeHint' + (k || '.vmware')), o);
  }
  // A VM read from a Nutanix cluster: it tracks changes through a
  // protection domain (job param nutanix_pd: auto, the default when unset;
  // existing; off).
  function isNutanix(n) { return !!n && (((n.machine || {}).platform || n.platform) === 'nutanix'); }
  function nxpdMode(j) { var v = ((j && j.params) || {}).nutanix_pd; return v === 'existing' || v === 'off' ? v : 'auto'; }
  // nxpdHint: what the chosen value does for this VM; when the inventory
  // already knows the protection domain it is in, says so by name.
  function nxpdHint(n, mode) {
    var pd = ((n && n.machine) || {}).protection_domain;
    if ((A.S.connections || []).some(function (c) { return n && c.name === n.connection && c.encrypted_only; })) return t('nxpd.hint.enc');
    if (mode === 'off') return t('nxpd.hint.off');
    if (!pd) return t('nxpd.hint.own');
    if (mode === 'auto') return t('nxpd.hint.inAuto', { name: pd.name });
    if (!pd.usable) return t('nxpd.hint.unusable', { name: pd.name, why: pd.why || '' });
    return t(pd.vms === 1 ? 'nxpd.hint.existing1' : 'nxpd.hint.existing', { name: pd.name, n: pd.vms });
  }
  // The new VM's TPM 2.0: as the source (the default), on or off; set
  // when the new VM is made.
  function srcTPM(n) {
    var v = ((n && n.machine) || {}).tpm;
    return v === '2.0' || v === '1.2' ? 'yes' : v === 'none' ? 'no' : 'unknown';
  }
  function displayMode(j) { return (j.params || {}).display || 'auto'; }
  function tpmMode(j) { var v = (j.params || {}).tpm; return v === 'on' || v === 'off' ? v : 'source'; }
  function tpmLabel(mode, n) { return mode === 'source' ? t('tpm.mode.source', { has: t('tpm.has.' + srcTPM(n)) }) : t('tpm.mode.' + mode); }
  function tpmField(F, n, key) {
    if (F.tpm !== 'on' && F.tpm !== 'off') F.tpm = 'source';
    return el('div', { 'data-tpm-field': F.tpm },
      U.field(t('setup.tpm'), U.select(F, 'tpm', ['source', 'on', 'off'].map(function (k) { return [k, tpmLabel(k, n)]; }), { key: key, onChange: function () { render(); } }),
        { hint: srcTPM(n) === 'yes' || F.tpm === 'on' ? tpmHint(n) : null }));
  }
  // tpmHint: what BitLocker does then, for a Windows only, by who reads its volumes.
  function tpmHint(n) {
    return t('tpm.hint') + (C.winAgent(n) ? ' ' + t('tpm.hint.agent') : /windows/i.test(((n || {}).machine || {}).os || '') ? ' ' + t('tpm.hint.asks') : '');
  }
  function nxpdField(F, n, key) {
    if (F.nutanix_pd !== 'existing' && F.nutanix_pd !== 'off') F.nutanix_pd = 'auto';
    var pd = ((n && n.machine) || {}).protection_domain;
    return el('div', { 'data-nutanix-pd-field': F.nutanix_pd, 'data-nutanix-pd-in': pd ? pd.name : '' },
      U.field(t('setup.nutanixPD'), U.select(F, 'nutanix_pd', ['auto', 'existing', 'off'].map(function (k) { return [k, t('nxpd.mode.' + k)]; }),
        { key: key, onChange: function () { render(); } }), { hint: nxpdHint(n, F.nutanix_pd) }));
  }
  function setupScreen(id) {
    var it = A.M.sourceById(id);
    if (!it) {
      var job = A.M.jobs.filter(function (x) { return x.job.source_node === id; })[0];
      if (job) { replaceHash('#/machine/' + enc(job.id)); return detailScreen(job.id); }
      return el('div', { class: 'page' }, back('#/', t('nav.today')), U.empty('search', t('setup.goneTitle'), t('setup.goneText'), [U.linkButton(t('nav.today'), '#/', { variant: 'primary' })], 'h1'));
    }
    var n = it.node, m = n.machine || {};
    // The short list has no machine: wait for the node read whole, so the
    // form starts with the disks and the choices this source offers.
    var fx = A.lean && !n.machine ? (A.full || {})[id] : null;
    if (fx && !fx.node && !fx.err) return el('div', { class: 'page page-form' }, back('#/', t('nav.today')), el('div', { class: 'card' }, U.skeleton(4, t('load.source', { name: n.name }))));
    var f = A.forms.setup;
    if (!f || f.source_node !== n.id) {
      var dests = myDests();
      var pref = dests.filter(function (d) { return d.driver !== 'manual'; })[0] || dests[0] || { name: 'manual' };
      f = A.forms.setup = { source_node: n.id, name: '', auto_name: defaultVMName(n.name), destination: pref.name, interval_min: '30', freeze: ((n.machine || {}).platform || n.platform) !== 'linux', source_after: 'keep', remove_agent: true, virtio: true, auto_start: true, also: {},
        start_destination: true, keep_mac: false, keep_uuid: false, path: 'auto', times: HC.times.draft(null), first_copy_at: '', disks: {}, advanced: false, errors: {}, plain: true };
    }
    // Software RAID the reader can turn into plain disks (m.plain): on by
    // default, and the disks to choose from are then the plan's.
    var plan = m.plain && (m.plain.changes || []).length ? m.plain : null;
    // Switched off where it is now: its new VM is left off too, unless the
    // box is ticked here (manager/foundoff.go).
    var isOff = !!n.off;
    if (!f._startOwn) f.start_destination = !isOff;
    // "Leave the copied system as it is": offered for every destination
    // (owner, 2026-12-06), off by default; a destination that turns out to
    // be a physical machine is left as it is by the manager without it.
    // RAID sets are then copied as they are too, since nothing in the
    // system is changed to find plain disks.
    var asIs = !!f.as_is, own = (m.disks || []).filter(function (d) { return !d.removable && !d.plain; }), onVirtio = own.length > 0 && own.every(function (d) { return d.bus === 'virtio'; });
    if (asIs && f.plain) { f.plain = false; f._plainBeforeAsIs = true; }
    else if (!asIs && f._plainBeforeAsIs) { f.plain = true; f._plainBeforeAsIs = false; }
    var from = plan && f.plain ? plan : m, usb = from.usb_disks || [], formDisks = (from.disks || []).concat(usb);
    if (f._disksOf !== (plan && f.plain ? 'plain' : 'as-is') || !Object.keys(f.disks).length) {
      f._disksOf = plan && f.plain ? 'plain' : 'as-is'; f.disks = {};
      formDisks.forEach(function (d) { f.disks[d.name] = usb.indexOf(d) < 0; });
    }
    // The cards the new VM gets one for: those the source works with
    // (left_out says why a card is not one of them), unless changed here.
    var nics = m.nics || [], cardKey = function (x) { return String(x.mac || '').toLowerCase() + ' ' + x.name; };
    if (!f.cards || f._cardsOf !== nics.map(cardKey).join()) {
      f._cardsOf = nics.map(cardKey).join(); f.cards = {};
      nics.forEach(function (x) { f.cards[cardKey(x)] = !x.left_out; });
    }
    var takes = function (x) { return f.cards[cardKey(x)]; }, srcNets = function () { return SC.cardNets(n, takes); };
    var dests2 = myDests();
    var destOpts = dests2.map(function (d) { return [d.name, d.driver === 'manual' ? t('dest.manualOption') : t('dest.hciOption', { name: d.name })]; });
    var chosen = dests2.filter(function (d) { return d.name === f.destination; })[0];
    var conn = chosen && chosen.params && chosen.params.connection ? (A.S.connections || []).filter(function (c) { return c.name === chosen.params.connection; })[0] : null;
    var rerender = function () { render(); };
    var form = el('form', { class: 'form card', 'data-form': 'setup', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } });
    f.empty = f.empty || {};
    var onNew = formDisks.filter(function (d) { return f.disks[d.name]; }), isEmpty = function (d) { return !!f.empty[d.name] && canBeEmpty(n, onNew, d); }, nameOf = function (d) { return d.name; };
    var srcBox = el('div', { class: 'source-summary' },
      el('h2', { class: 'card-title' }, t('setup.source')),
      U.dl([[t('src.os'), m.os], [t('vm.size'), t('vm.sizeValue', { cpus: m.cpus || '?', mem: C.size((m.memory_mb || 0) * 1048576), fw: String(m.firmware || '').toUpperCase() })],
        [t('vm.disks'), el('ul', { class: 'dl-list' }, (m.disks || []).concat(m.usb_disks || []).map(function (d) { return el('li', null, diskText(d, f.disks[d.name] === false)); }))], [t('src.status'), sourceStatus(n)]].concat(n.see_to ? [[t('see.filter'), el('span', { 'data-see-to': '1' }, C.seeTo(n.see_to))]] : [])),
      (m.stay_behind || []).length ? el('div', { 'data-stay-behind': m.stay_behind.length }, U.callout('warn', t('stay.title', { list: stayList(m.stay_behind) }),
        el('p', { class: 'small' }, t('stay.unsafe'), ' ', t('stay.later')), { cls: 'callout-sm', icon: 'alert' })) : null);
    if (!f.tgt) f.tgt = SC.newTarget(f.destination);
    // In a wave and no choice made here for the source: the wave's choice
    // is shown and nothing is sent, so that the machine has it from the wave.
    var afterWave = hasCap('waves') && f.wave && f.wave !== '+' && !f._afterOwn ? WV.find(f.wave) : null;
    if (afterWave) f.source_after = afterWave.source_after || 'keep';
    else if (f._afterFromWave && !f._afterOwn) f.source_after = 'keep';
    f._afterFromWave = !!afterWave;
    var rulesNow = SC.hasRules();
    if (rulesNow && !f.tgtTouched && f.tgt.mode === 'dest') f.tgt.mode = 'rules';
    // A licence that is bound to the hardware id: proposed here, because SCP gives one only to a VM that it is making.
    var ownVM = chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' || !feat('jobs.hardware-id');
    if (n.bound_to_id && !ownVM) srcBox.appendChild(el('p', { class: 'plan-note', 'data-keep-uuid': f.keep_uuid ? 'on' : 'licence' }, icon(f.keep_uuid ? 'check' : 'info'), el('span', null, t(f.keep_uuid ? 'kid.on' : 'kid.licence', { what: n.bound_to_id })),
      f.keep_uuid ? null : button(t('setup.keepUuid'), { variant: 'secondary', size: 'sm', key: 'setup-keep-uuid', onClick: function () { f.keep_uuid = true; render(); } })));
    // Save and start: on a destination hcimig operates, nothing is left to
    // click between this form and the first copy.
    var canAuto = f.tgt.mode !== 'dest' || (!!chosen && chosen.driver !== 'manual');
    // How fast its copies go is changed under More options. While those are closed, what is set for
    // it and when the first copy is ready stands here, where there is something to say.
    var timesAsk = function () {
      return { node: n.id, disks: onNew.map(nameOf), empty_disks: onNew.filter(isEmpty).map(nameOf), raid_as_is: !!plan && !f.plain, wave: f.wave && f.wave !== '+' ? f.wave : '',
        destination: f.tgt.mode === 'dest' ? f.destination : '', target: f.tgt.mode === 'pool' ? SC.targetOf(f.tgt) : null, first_copy_at: canAuto && f.first_copy_at || null };
    };
    var timesNow = el('div', { class: 'tm-note small', role: 'status', 'data-times-now': '1', hidden: !!f.advanced });
    var timesControl = TM.control(f.times, { key: 'setup-times', one: true, at: f.first_copy_at, ask: timesAsk, told: function () { sayTimes(); } });
    var sayTimes = function () {
      timesNow.textContent = '';
      TM.lines(f.times, f.first_copy_at).forEach(function (s) { timesNow.appendChild(el('p', null, s)); });
    };
    sayTimes();
    var startLater = function () { return TM.startAt({ at: C.ms(f.first_copy_at), ask: Object.assign(timesAsk(), { times: HC.times.value(f.times).times || null }) }).then(function (at) { if (at) { f.first_copy_at = at; render(); } }); };
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.where')),
      SC.targetPart(f.tgt, { key: 'setup-tg', titled: true, rules: !!rulesNow, srcNets: srcNets(), facts: SC.cardFacts(n), many: SC.manyAddrs(n, takes), dests: dests2, dry: function () { return setupDry(n, f); },
        onChange: function () { f.tgtTouched = true; var was = f.destination; if (f.tgt.mode === 'dest') f.destination = f.tgt.destination; if (was !== f.destination || f.tgt.mode !== f.lastMode) { f.lastMode = f.tgt.mode; rerender(); } else f.times.again(); } }),
      chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' && !f.tgt.one ? el('p', { class: 'field-hint' }, t('setup.destManualHint')) : null,
      hasCap('waves') ? WV.pickField(f, { key: 'setup-wave', none: true, onChange: function () { f.dryKey = null; render(); } }) : null,
      f.tgtErr ? el('p', { class: 'field-error server-text', role: 'alert', 'data-tg-refusal': '1' }, icon('alert'), f.tgtErr) : null,
      dests2.some(function (d) { return d.driver !== 'manual'; }) ? null : U.callout('info', t('setup.noHci.title'), el('p', null, t('setup.noHci.text')), { actions: [U.linkButton(t('empty.s1.link'), '#/destinations/new', { variant: 'secondary', size: 'sm' })] }),
      conn && !conn.unlocked ? U.callout('warn', signinAsk(1, conn.name), el('p', null, t('setup.destLocked')), { icon: 'lock', actions: [signinDo(t('locked.action'), '#/destinations')] }) : null,
      U.field(t('setup.name'), U.input(f, 'name', { placeholder: f.auto_name, key: 'setup-name' }), { hint: t('setup.nameHint', { name: f.auto_name }), optional: true })));
    // Only for a machine that has such sets: nothing here for any other.
    // (A set on disks on USB is one of those: nothing is said of it here.)
    var sets = plan ? plan.changes.filter(function (c) { return !(plan.usb_disks || []).some(function (d) { return d.name === c.disk; }); }) : [];
    if (sets.length) form.appendChild(el('fieldset', { class: 'fs', 'data-plain': f.plain ? 'on' : 'off' }, el('legend', { class: 'fs-legend' }, t('setup.raid')),
      U.checkbox(f, 'plain', t('setup.plain', { what: t('setup.plainCount', { sets: sets.length, from: (m.disks || []).length, to: (plan.disks || []).length }) }), t(asIs ? 'setup.plainHintAsIs' : 'setup.plainHint'), { key: 'setup-plain', onChange: rerender, disabled: asIs }),
      fold('setup-plain', t('setup.plainWhat'), el('ul', { class: 'dl-list', 'data-plain-lines': '1' },
        sets.map(function (c) { return el('li', null, t(f.plain ? 'setup.plainLine' : 'setup.plainLineAsIs', { set: c.set, from: (c.from || []).join(', '), size: C.size(c.size) })); }),
        f.plain && (plan.dropped || []).length ? el('li', null, t('setup.plainDropped', { disks: plan.dropped.join(', ') })) : null,
        f.plain ? (plan.disks || []).filter(function (d) { return (d.blank || []).length; }).map(function (d) { return el('li', { 'data-plain-blank': d.name }, t('setup.plainBlank', { disk: d.name, parts: d.blank.map(function (b) { return b.name; }).join(', ') })); }) : null,
        (plan.kept || []).map(function (k) { return el('li', null, t('setup.plainKept', { set: k.set }), ' ', el('span', { class: 'server-text' }, k.why)); })), 'fold-quiet')));
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.when')),
      U.field(t('setup.schedule'), U.select(f, 'interval_min', C.INTERVALS.map(function (x) { return [String(x), C.intervalText(x)]; }), { key: 'setup-int' })),
      canAuto ? el('div', { class: 'row', 'data-first-at': f.first_copy_at || '' }, f.first_copy_at ? el('span', null, t('fcopy.set', { time: C.soon(f.first_copy_at, Date.now()) })) : null,
        button(t(f.first_copy_at ? 'act.startAtNew' : 'fcopy.link'), { variant: 'quiet', size: 'sm', icon: 'clock', key: 'setup-start-at', onClick: startLater }),
        f.first_copy_at ? button(t('fcopy.atOnce'), { variant: 'quiet', size: 'sm', key: 'setup-start-now', onClick: function () { f.first_copy_at = ''; render(); } }) : null) : null,
      timesNow));
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.cutover')),
      el('p', { class: 'fs-intro' }, t('setup.cutoverIntro')),
      // Offered only where it does something: a Linux agent freezes its
      // filesystems, a VMware VM gets a quiesced snapshot.
      canFreeze(m) && !isOff ? freezeBox(f, m, {}) : null,
      chosen && chosen.driver === 'manual' ? null : U.checkbox(f, 'start_destination', t('setup.start'), t(isOff ? 'setup.startHint.off' : 'setup.startHint'), { key: 'setup-start', onChange: function () { f._startOwn = true; render(); } }),
      C.hasAgent(n) ? U.checkbox(f, 'remove_agent', t('setup.removeAgent'), t('setup.removeAgentHint')) : null,
      // The source is a production machine: nothing is done to it unless a
      // person chooses it. Never preselected to anything that changes it.
      el('fieldset', { class: 'fs fs-inner', 'data-source-after': f.source_after }, el('legend', { class: 'field-label' }, t('setup.after')),
        el('p', { class: 'field-hint' }, t('setup.afterIntro')),
        // In a wave, and nothing chosen here: the wave's choice, which then
        // follows the wave. Choosing here sets it for this machine only.
        afterWave ? el('p', { class: 'small', 'data-after-from-wave': afterWave.name }, icon('wave'), ' ', t('setup.afterWave', { wave: afterWave.name })) : null,
        sourceAfterRadios(f, 'source_after', m, function () { f._afterOwn = true; render(); }, isOff, C.offFirst({}, n)),
        f.keep_uuid && !ownVM && f.source_after !== 'shutdown' && !m.boot_image && !isOff ? U.callout('warn', t('kid.runs') + ' ' + t('kid.choose', { shut: t('after.shutdown') }), null, { cls: 'callout-sm', role: 'status' }) : null,
        fold('setup-after', t('after.more'), afterDetails(m, isOff, C.offFirst({}, n)), 'fold-quiet'))));
    var adv = el('div', { class: 'advanced', id: 'setup-adv', hidden: !f.advanced },
      U.checkbox(f, 'keep_mac', t('setup.keepMac'), macOnHCI(n.id, f.keep_mac) ? t('setup.macHci') : macHint(chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest'), { disabled: macOnHCI(n.id, f.keep_mac) }),
      ownVM ? null : U.checkbox(f, 'keep_uuid', t('setup.keepUuid'), t(uuidHint(chosen)), { key: 'setup-uuid', onChange: render }),
      // A system that is left as it is starts from the kind of disk that it knows (sourceOnVirtio in notadapted.go).
      chosen && chosen.driver === 'manual' || asIs && !onVirtio ? null : U.checkbox(f, 'virtio', t('setup.virtio'), t('setup.virtioHint'), { key: 'setup-virtio' }),
      // Automatic unless changed: a protection domain of hcimig's own for
      // a VM in none (removed at the end), nothing for a VM in one.
      isNutanix(n) ? nxpdField(f, n, 'setup-nxpd') : null,
      tpmField(f, n, 'setup-tpm'),
      // Rarely needed, so under More options: a destination that is a
      // physical machine, or a system that may be migrated back. For every
      // destination; on a VM the platform creates the hint adds what that
      // means for its disk.
      el('div', { 'data-as-is': f.as_is ? 'on' : 'off' }, U.checkbox(f, 'as_is', t('setup.asIs'), chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' ? t('setup.asIsHint') : t('setup.asIsHintVm') + (onVirtio ? '' : ' ' + t('setup.asIsIde')), { key: 'setup-asis', onChange: rerender })),
      el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('setup.disks')),
        formDisks.length < 2 ? null : el('p', { class: 'field-hint' }, t('setup.disksHint'), onNew.some(function (d) { return canBeEmpty(n, onNew, d); }) ? ' ' + t('newdisk.hint') : null),
        formDisks.map(function (d) {
          var on = usb.indexOf(d) >= 0, shares = d.shares || [];
          return [U.checkbox(f.disks, d.name, diskText(d) + (d.plain ? ' · ' + t('setup.plainDisk') : '') + (f.plain && (d.blank || []).length ? ' · ' + t('setup.plainBlankTag') : ''),
            on && !isEmpty(d) && shares.length ? tn('setup.usbShares', shares.length, { list: shares.join(', ') }) : null, { key: 'setup-disk-' + d.name, onChange: rerender }),
          canBeEmpty(n, onNew, d) ? el('div', { class: 'check-sub' }, U.checkbox(f.empty, d.name, t('newdisk.choose'), isEmpty(d) ? emptyShares(d) : null, { key: 'setup-empty-' + d.name, onChange: rerender })) : null];
        }),
        f.errors.disks ? el('p', { class: 'field-error', role: 'alert' }, icon('alert'), f.errors.disks) : null),
      nics.length > 1 ? el('fieldset', { class: 'fs fs-inner', 'data-setup-cards': String(nics.length) }, el('legend', { class: 'field-label' }, t('setup.cards')),
        el('p', { class: 'field-hint' }, t('setup.cardsHint')),
        nics.map(function (x) { return U.checkbox(f.cards, cardKey(x), C.cardText(x), x.left_out || null, { onChange: function () { render(); } }); }),
        f.errors.cards ? el('p', { class: 'field-error', role: 'alert' }, icon('alert'), f.errors.cards) : null) : null,
      timesControl,
      el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('setup.path')),
        U.radios(f, 'path', [['auto', t('path.auto'), t('path.autoHint')], ['direct', t('path.direct'), t('path.directHint')], ['relay', t('path.relay'), t('path.relayHint')]], { label: t('setup.path') })));
    form.appendChild(el('div', { class: 'fs' },
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.advanced ? 'true' : 'false', 'aria-controls': 'setup-adv', key: 'setup-adv-btn',
        on: { click: function () { f.advanced = !f.advanced; render(); } } }, icon('next', 'disclosure-icon'), t('setup.advanced')), adv));
    var submit = function () {
      f.errors = {};
      var chosenDisks = Object.keys(f.disks).filter(function (k) { return f.disks[k]; });
      var T = TM.ready(f.times);
      if (!chosenDisks.length) f.errors.disks = t('setup.disksError');
      var cards = nics.map(cardKey).filter(function (k) { return f.cards[k]; });
      if (nics.length > 1 && !cards.length) f.errors.cards = t('setup.cardsError');
      if (!T || f.errors.disks || f.errors.cards) { f.advanced = true; render(); return Promise.resolve(); }
      var all = formDisks.every(function (d) { return !!f.disks[d.name] === (usb.indexOf(d) < 0); });
      var body = {
        source_node: n.id, name: String(f.name || '').trim() || f.auto_name || defaultVMName(n.name), destination: f.destination, interval_min: +f.interval_min || 0,
        freeze: !!f.freeze && canFreeze(m), source_after: f._afterFromWave ? '' : f.source_after || 'keep', shutdown_source: !f._afterFromWave && f.source_after === 'shutdown', start_destination: !!f.start_destination, keep_mac: !!f.keep_mac, keep_uuid: !!f.keep_uuid && !ownVM, keep_agent: !f.remove_agent,
        path: f.path || 'auto', disks: all ? [] : chosenDisks
      };
      if (onNew.some(isEmpty)) body.empty_disks = onNew.filter(isEmpty).map(nameOf);
      if (T.times) body.times = T.times;
      if (canAuto && f.first_copy_at) body.first_copy_at = f.first_copy_at;
      // Left off because its source is: said that way, so that it is started
      // after all when the source runs before the cutover. The others ticked
      // below go by their own source.
      if (isOff && !f.start_destination) body.start_destination = true;
      if (!(isOff && f.start_destination)) body.off_stays_off = true;
      if (nics.some(function (x) { return !!f.cards[cardKey(x)] !== !x.left_out; })) body.cards = cards;
      if (plan && !f.plain) body.raid_as_is = true;
      if (f.virtio === false && !(chosen && chosen.driver === 'manual')) body.params = { virtio: 'off' };
      if (asIs) { body.params = body.params || {}; body.params.adapt = 'off'; if (plan) body.raid_as_is = true; }
      if (f.nutanix_pd && f.nutanix_pd !== 'auto' && isNutanix(n)) { body.params = body.params || {}; body.params.nutanix_pd = f.nutanix_pd; }
      if (f.tpm === 'on' || f.tpm === 'off') { body.params = body.params || {}; body.params.tpm = f.tpm; }
      // An SCP pool: the target says where; the manager's refusal is shown
      // as it said it, before anything is copied.
      if (f.tgt && f.tgt.mode === 'pool') {
        var miss = SC.missing(f.tgt, srcNets());
        if (miss) { f.tgtErr = miss; render(); return Promise.resolve(); }
        body.destination = ''; body.target = SC.targetOf(f.tgt);
      }
      // A datastore of its own on a plain destination.
      if (f.tgt && f.tgt.mode === 'dest' && (f.tgt.datastore || f.tgt._hnTouched)) { var tg1 = SC.targetOf(f.tgt); if (tg1.datastore || tg1.networks) body.target = tg1; }
      // Where the mapping rules say: no destination; the manager decides.
      if (f.tgt && f.tgt.mode === 'rules') body.destination = '';
      var waveMiss = WV.pickMissing(f);
      if (waveMiss) { f.tgtErr = waveMiss; render(); return Promise.resolve(); }
      f.tgtErr = null;
      if (canAuto && f.auto_start !== false) body.auto_start = true;
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      // The same settings for the other machines ticked: each with its own
      // name and all of its disks. One after the other, so an error names its machine.
      var more = others.filter(function (o) { return f.also[o.id]; });
      // Many at once: the count goes up in place as each is saved.
      var total = more.length + 1;
      var progress = function (done) {
        var p = A.mainEl && A.mainEl.querySelector('[data-setup-progress]');
        if (p) p.textContent = more.length ? t('setup.saving', { done: done, n: total }) : '';
      };
      return WV.pickResolve(f).then(function (w) {
        if (w == null) return null;
        if (w) body.wave = w;
        return api('/api/jobs', { method: 'POST', body: body });
      }).then(function (r) {
        if (!r) return;
        A.forms.setup = null;
        // Which sentence the toast says. This name was never declared here:
        // the job was saved, then "auto is not defined" came up as an error
        // and the page stayed on the form (found while filming, 2026-12-06).
        var auto = !!body.auto_start;
        var ok = 1, bad = [];
        progress(1);
        return more.reduce(function (p, o) {
          return p.then(function () {
            var om = o.node.machine || { platform: o.node.platform, os: o.node.os };
            var b2 = Object.assign({}, body, { source_node: o.id, name: defaultVMName(o.name), disks: [], freeze: canFreeze(om) && ((om || {}).platform === (m || {}).platform ? !!f.freeze : (om || {}).platform !== 'linux') });
            delete b2.empty_disks;
            if (body.params && body.params.nutanix_pd && om.platform !== 'nutanix') { b2.params = Object.assign({}, body.params); delete b2.params.nutanix_pd; }
            return api('/api/jobs', { method: 'POST', body: b2 }).then(function () { ok++; progress(ok + bad.length); }, function (e) { bad.push(o.name + ': ' + C.managerText((e && e.message) || e)); progress(ok + bad.length); });
          });
        }, Promise.resolve()).then(function () {
          if (bad.length) U.toast(t('setup.alsoFailed', { ok: ok, bad: bad.length, first: bad[0] }), 'bad');
          else if (auto && body.first_copy_at) U.toast(t(more.length ? 'fcopy.doneMany' : 'fcopy.doneNew', { n: ok, name: body.name, time: C.soon(body.first_copy_at, Date.now()) }), 'ok');
          else U.toast(more.length ? t(auto ? 'done.setupManyAuto' : 'done.setupMany', { n: ok }) : t(auto ? 'done.setupAuto' : 'done.setup', { name: body.name }), 'ok');
          return load().then(function () { go(more.length ? '#/machines' : '#/machine/' + enc(r.id)); });
        });
      }, function (e) { if ((body.target || body.destination === '' || body.wave) && e && (e.status === 400 || e.status === 403)) { f.tgtErr = e.message; render(); return; } failToast(e, 'err.setup'); });
    };
    // Others waiting: those read by the same collector or host first (most
    // often the same cluster), then by name.
    // A lean console lists them short (no machine): platform and OS then
    // come from the row itself.
    var others = A.M.sources.filter(function (o) { return o.id !== n.id && o.node && o.node.online && (o.node.machine || o.node.platform); })
      .sort(function (a, b) { return ((b.node.via || '') === (n.via || '') ? 1 : 0) - ((a.node.via || '') === (n.via || '') ? 1 : 0) || C.compareNames(a.name, b.name); });
    if (others.length) {
      // Thousands may wait: a search, the first ones, and "all that match"
      // that says how many it ticks.
      var aq = String(f.alsoQ || '').trim();
      var match = others.filter(function (o) { return !aq || C.matchesQuery(o, aq, searchCtx()); });
      var show = match.slice(0, f.alsoShown || 50);
      var onN = match.filter(function (o) { return f.also[o.id]; }).length;
      var pickAll = U.checkbox({ all: match.length > 0 && onN === match.length }, 'all', aq ? tn('setup.alsoMatch', match.length, { n: match.length }) : t('setup.alsoAll', { n: match.length }), null,
        { key: 'setup-also-all', onChange: function (v) { match.forEach(function (o) { f.also[o.id] = !!v; }); render(); } });
      var alsoSearch = U.input(f, 'alsoQ', { type: 'search', placeholder: t('table.searchPh'), key: 'setup-also-q', onEnter: function () { f.alsoShown = 0; render(); }, onInput: function () {
        if (f.alsoTimer) root.clearTimeout(f.alsoTimer);
        f.alsoTimer = root.setTimeout(function () {
          f.alsoTimer = null; f.alsoShown = 0; render();
          var i = findKey(A.mainEl, 'setup-also-q');
          if (i && i.setSelectionRange) { try { i.setSelectionRange(i.value.length, i.value.length); } catch (e) { /* not a text field */ } }
        }, 300);
      } });
      alsoSearch.setAttribute('aria-label', t('setup.alsoSearch'));
      alsoSearch.addEventListener('search', function () { f.alsoShown = 0; render(); });
      var chosenN = others.filter(function (o) { return f.also[o.id]; }).length;
      form.appendChild(el('fieldset', { class: 'fs', 'data-also': String(others.length) }, el('legend', { class: 'fs-legend' }, t('setup.also'), el('span', { class: 'count' }, String(others.length))),
        el('p', { class: 'fs-intro' }, t('setup.alsoIntro')),
        others.length > 1 ? el('div', { class: 'also-tools' }, el('div', { class: 'search' }, icon('search'), alsoSearch),
          button(t('setup.alsoFind'), { variant: 'secondary', size: 'sm', key: 'setup-also-find', onClick: function () { f.alsoShown = 0; render(); } })) : null,
        others.length > 1 ? el('div', { class: 'also-head' }, pickAll, el('span', { class: 'muted small', 'data-also-chosen': String(chosenN) }, tn('setup.alsoChosen', chosenN, { n: chosenN }))) : null,
        el('div', { class: 'also-list', 'data-also-shown': String(show.length) }, show.map(function (o) {
          var om = o.node.machine || { os: o.node.os };
          return U.checkbox(f.also, o.id, o.name, [om.os, o.size ? C.size(o.size) : '', o.node.via ? t('setup.alsoVia', { name: o.node.via }) : '', o.node.off ? t('setup.off') : ''].filter(Boolean).join(' · '), { key: 'setup-also-' + o.id, onChange: rerender });
        })),
        match.length > show.length ? el('div', { class: 'add-more' }, el('span', { class: 'muted small' }, t('setup.alsoShowing', { shown: show.length, n: match.length })),
          button(t('vs.more', { n: Math.min(200, match.length - show.length) }), { variant: 'secondary', size: 'sm', key: 'setup-also-more', onClick: function () { f.alsoShown = show.length + 200; render(); } })) : null));
    }
    var nMore = others.filter(function (o) { return f.also[o.id]; }).length;
    // Of the others ticked: those that are off, whose new VMs stay off too.
    var offMore = chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' || isOff === !!f.start_destination ? 0 : others.filter(function (o) { return f.also[o.id] && o.node.off; }).length;
    if (offMore) form.appendChild(el('p', { class: 'small', role: 'status', 'data-also-off': String(offMore) }, icon('power'), ' ', tn('setup.alsoOff', offMore, { n: offMore })));
    form.appendChild(el('div', { class: 'form-actions' },
      // Two buttons say the two ways to save (no tick box that changes what one button does); leaving is a quiet link.
      // On a phone only the two stay in sight; the link and the sentence stand above them, in the form.
      el('div', { class: 'form-go' }, button(t(canAuto ? 'setup.submitAuto' : 'setup.submit') + (nMore ? ' (' + (nMore + 1) + ')' : ''), { variant: 'primary', size: 'lg', key: 'setup-submit', onClick: function () { f.auto_start = true; return submit(); } }),
      canAuto ? button(t('setup.saveOnly'), { variant: 'secondary', size: 'lg', key: 'setup-save-only', title: t('setup.saveOnlyHint'), onClick: function () { f.auto_start = false; return submit(); } }) : null),
      U.linkButton(t('setup.later'), '#/', { variant: 'quiet', size: 'lg' }),
      canAuto ? el('span', { class: 'muted small', 'data-after-save': '1' }, f.first_copy_at ? t('fcopy.after', { time: C.soon(f.first_copy_at, Date.now()) })
        // It does not report in (the others offered here do): the new VM can be made, but no copy begins.
        : !n.online ? t('setup.afterAuto.away', { name: n.name }) : t(ofOff('setup.afterAuto', isOff && !others.some(function (o) { return f.also[o.id] && !o.node.off; })))) : null,
      el('span', { class: 'setup-progress small', role: 'status', 'data-setup-progress': '1' })));
    return el('div', { class: 'page page-form' }, back('#/', t('nav.today')),
      el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, t('setup.title', { name: n.name })), untestedBadge(n.machine && n.machine.platform), el('p', { class: 'page-sub' }, t('setup.intro'))),
      untestedNote(n.machine && n.machine.platform),
      el('div', { class: 'form-grid' }, form, el('aside', { class: 'card' }, srcBox, el('div', { class: 'card-foot' }, forgetButton(it)))));
  }
  // setupDry: where the mapping rules send this machine, and why not; asked
  // again only when the wave changes.
  function setupDry(n, f) {
    if (!f.dryBox) f.dryBox = el('div', { class: 'dry-run dry-inline', 'data-dry-run': 'single' });
    var w = f.wave && f.wave !== '+' ? f.wave : '', key = 'rules|' + w;
    if (f.dryKey !== key) { f.dryKey = key; var req = { nodes: [n.id] }; if (w) req.wave = w; SC.dryRun(f.dryBox, req); }
    return f.dryBox;
  }
  // A connected agent is removed from its machine, then forgotten; one that
  // does not report can only be forgotten.
  function forgetButton(it) {
    var rm = C.canRemoveAgent(it.node);
    return button(t(rm ? 'act.removeForget' : 'act.forget'), { variant: 'quiet-danger', size: 'sm', key: 'setup-forget-' + it.id, onClick: function () { return perform(it, { id: rm ? 'remove-forget' : 'forget' }); } });
  }

  // ---------------------------------------------------------- Add a machine
  // A guided path: pick what you have, connect, pick machines, set up.
  // [route, icon, platform id for the support level, group, how it connects]
  // Sangfor HCI is one card: inside it, HCI signed in to directly or HCI
  // under SCP (SANGFOR_WAYS), so a site without SCP is never sent there.
  var ROUTES = [['vmware', 'stack', 'vmware', 'platform', 'signin'], ['hyperv', 'server', 'hyperv', 'platform', 'host'], ['nutanix', 'cloud', 'nutanix', 'platform', 'signin'],
    ['sangfor', 'hci', null, 'platform', 'signin'], ['linux', 'terminal', 'linux', 'agent', 'command'], ['windows', 'windows', 'windows', 'agent', 'command'], ['iso', 'disc', 'image', 'off', 'iso']];
  var SANGFOR_WAYS = [['hci', 'hci', 'hci', 'platform', 'signin'], ['scp', 'scp', 'scp', 'platform', 'signin']];
  function routeOf(kind) { return ROUTES.concat(SANGFOR_WAYS).filter(function (r) { return r[0] === kind; })[0]; }
  function isSangfor(kind) { return kind === 'sangfor' || kind === 'hci' || kind === 'scp'; }
  var ROUTE_GROUPS = [['platform', 'stack'], ['agent', 'terminal'], ['off', 'power']];
  var HOW_ICON = { signin: 'lock', host: 'terminal', command: 'terminal', iso: 'disc' };
  // Drawings the shared icon set lacks, kept to these pages: 'hci' (a cube
  // of nodes, for Sangfor HCI).
  // 'scp' (a cloud over three nodes, for Sangfor SCP).
  var ADD_ICONS = { hci: 'M12 2.8l8 4.6v9.2l-8 4.6-8-4.6V7.4zM12 12l8-4.6M12 12v9.2M12 12L4 7.4',
    scp: 'M7.5 14.5a3.5 3.5 0 0 1-.4-6.98A5 5 0 0 1 16.8 8.2a3.2 3.2 0 0 1-.3 6.3zM6 19h.01M12 19h.01M18 19h.01' };
  function addIcon(name, cls) {
    var s = icon(ADD_ICONS[name] ? 'info' : name, cls);
    if (ADD_ICONS[name]) s.firstChild.setAttribute('d', ADD_ICONS[name]);
    return s;
  }
  var JOURNEY = ['add.j.have', 'add.j.connect', 'add.j.pick', 'add.j.go'];
  // Where the person is on the path; the panels below set it while drawing.
  var addStage = 1;
  function addJourney(stage) {
    return el('ol', { class: 'add-journey', 'aria-label': t('add.j.label'), 'data-add-stage': String(stage) }, JOURNEY.map(function (k, i) {
      var st = i + 1 < stage ? 'done' : i + 1 === stage ? 'now' : 'todo';
      return el('li', { class: 'add-j is-' + st, 'aria-current': st === 'now' ? 'step' : null },
        el('span', { class: 'add-j-dot', 'aria-hidden': 'true' }, st === 'done' ? icon('check') : String(i + 1)),
        el('span', { class: 'add-j-label' }, t(k)), el('span', { class: 'sr-only' }, t('path.state.' + st)));
    }));
  }
  function routeCard(r, kind) {
    var cur = kind === r[0] || (r[0] === 'sangfor' && isSangfor(kind));
    return el('a', { class: 'route-card', href: '#/add/' + r[0], 'aria-current': cur ? 'true' : null, key: 'route-' + r[0], title: kind ? t('add.' + r[0] + '.short') : null, 'data-route': r[0] },
      el('span', { class: 'route-icon', 'aria-hidden': 'true' }, addIcon(r[1])),
      el('span', { class: 'route-title' }, t('add.' + r[0] + '.title'), untestedBadge(r[2])),
      el('span', { class: 'route-text' }, t('add.' + r[0] + '.short')),
      kind ? null : el('span', { class: 'route-how' }, icon(HOW_ICON[r[4]]), t('add.how.' + r[4])),
      kind ? null : el('span', { class: 'route-go', 'aria-hidden': 'true' }, icon('arrow')));
  }
  // The chosen kind, and where its machines go.
  function kindHead(r) {
    return el('div', { class: 'add-kind' },
      el('span', { class: 'add-kind-icon', 'aria-hidden': 'true' }, addIcon(r[1])),
      el('div', { class: 'add-kind-text' }, el('h2', { class: 'add-kind-title' }, t('add.' + r[0] + '.title')), el('p', { class: 'add-kind-line' }, t('add.' + r[0] + '.short'))),
      el('div', { class: 'add-kind-route', 'aria-hidden': 'true' },
        el('span', { class: 'add-kind-tile' }, addIcon(r[1])),
        el('span', { class: 'add-kind-wire' }, el('span', { class: 'add-kind-pulse' })),
        el('span', { class: 'add-kind-tile is-hci' }, addIcon('hci')),
        el('span', { class: 'add-kind-to' }, t('add.toHci'))));
  }
  // Numbered steps on a line; o.main marks the one to act on.
  function addSteps() { return el('ol', { class: 'add-steps' }, Array.prototype.slice.call(arguments)); }
  function addStep(title, body, o) {
    o = o || {};
    return el('li', { class: 'add-step' + (o.main ? ' is-main' : '') },
      el('span', { class: 'add-step-n', 'aria-hidden': 'true' }),
      el('div', { class: 'add-step-body' }, el('p', { class: 'add-step-title' }, title), body || null));
  }
  // The page reads the manager's list every few seconds: a new machine
  // shows up on its own, said by this quiet line. kind: a command is on
  // show, and the line also says what the manager has seen of it.
  function addWatching(kind) { return el('p', { class: 'add-watch' }, el('span', { class: 'add-watch-dot', 'aria-hidden': 'true' }), kind ? watchLine(kind, 'add.watching') : t('add.watching')); }
  function watchLine(kind, key) {
    var sys = systemOf(kind);
    if (!A.watch || A.watch.kind !== kind || A.watch.sys !== sys) A.watch = { kind: kind, sys: sys, since: Date.now() };
    A.watch.key = key;
    return el('span', { class: 'grow', role: 'status', 'data-watch': kind }, watchText());
  }
  // watchText: who fetched the program and has not signed in yet; or, when
  // nothing asked for it within a minute, what to open: a closed port looks
  // like a wrong command on the machine and like nothing at all here.
  function watchText() {
    var W = A.watch, got = ((A.free || {}).agent || {}).fetched, wait = (got || []).filter(function (x) { return x.waits; });
    if (wait.length) return tn('add.fetched', wait.length, { n: wait.length, ip: wait[0].ip, time: C.clock(wait[0].at) });
    var far = (A.forms.remote || {})[W.kind], u = /^https?:\/\/(\[[^\]]+\]|[^:\/#]+)(?::(\d+))?/.exec((far ? wanReady() && A.S.wan.public_url : A.enroll && A.enroll.manager_url) || '');
    if (!u || Date.now() - W.since < 60000 || (got && got.length)) return t(W.key);
    return (got ? t('add.notFetched') + ' ' : '') + t('add.openPort', { port: u[2] || '443', manager: u[1] });
  }
  // The line is written anew in place: the command above it may be marked.
  function drawWatch() {
    var x = A.mainEl && A.mainEl.querySelector('[data-watch]'), s = x && A.watch ? watchText() : '';
    if (s && x.textContent !== s) x.textContent = s;
  }
  // An older manager's commands carry the enrollment secret: say so. Since
  // round 11 they carry an install code instead (codeLine says until when).
  function addSecret() { return A.enroll && A.enroll.install_code ? null : U.callout('warn', t('secret.title'), el('p', null, t('secret.text')), { icon: 'key', cls: 'callout-sm add-secret' }); }
  // codeLine: the install code a command carries (round 11): for how long
  // it works, chosen here (24 hours, 7 days, 30 days), and until when. The
  // Hyper-V command carries a one-use code of its own.
  function codeLine(kind) {
    var E = A.enroll || {};
    if (kind === 'hyperv') {
      var hc = E.hyperv_code;
      return hc && hc.expires ? el('p', { class: 'small muted', 'data-hyperv-code': hc.id || '1' }, t('code.hvUntil', { time: C.when(hc.expires, Date.now()) })) : null;
    }
    var ic = E.install_code;
    if (!ic) return null;
    var F = A.forms.enrollValid || (A.forms.enrollValid = { valid: ic.valid || '24h' });
    var choices = (ic.valid_choices && ic.valid_choices.length ? ic.valid_choices : ['24h', '7d', '30d']).map(function (v) { return [v, HC.hasText('code.valid.' + v) ? t('code.valid.' + v) : v]; });
    var sel = U.select(F, 'valid', choices, { key: 'enroll-valid-' + kind, id: 'enroll-valid-' + kind, onChange: function (v) {
      A.enroll = null; A.enrollErr = null; A.enrollValid = v; render();
    } });
    return el('div', { class: 'code-line small', 'data-install-code': ic.valid || '' },
      el('label', { class: 'code-valid', for: 'enroll-valid-' + kind }, t('code.validFor')), sel,
      el('span', { class: 'muted', 'data-code-until': '1' }, t('code.until', { time: C.when(ic.expires, Date.now()) })));
  }
  // A fold whose open state survives the next redraw.
  function addFold(key, summary, body, quiet) {
    var F = A.forms.addFolds || (A.forms.addFolds = {});
    var d = el('details', { class: 'fold add-fold' + (quiet ? ' fold-quiet' : ''), open: F[key] ? true : null, 'data-fold': key },
      el('summary', null, icon('next', 'fold-icon'), summary), el('div', { class: 'fold-body' }, body));
    d.addEventListener('toggle', function () { F[key] = !!d.open; });
    return d;
  }
  // sangforWays: the two ways into Sangfor HCI, as equals, neither chosen
  // for the person. A site with SCP signed in sees that way first; any
  // other site sees HCI on its own first. With one chosen (kind), the two
  // become a small switch above its panel.
  function sangforWays(kind) {
    var conns = A.S.connections || [];
    var has = function (k) { return conns.some(function (c) { return c.kind === k; }); };
    var ways = has('scp') ? ['scp', 'hci'] : ['hci', 'scp'];
    if (kind) {
      return el('nav', { class: 'way-switch', 'aria-label': t('add.way.ask'), 'data-ways': ways.join(',') }, ways.map(function (w) {
        return el('a', { class: 'way-tab', href: '#/add/' + w, 'aria-current': w === kind ? 'page' : null, 'data-way': w, key: 'way-' + w },
          addIcon(w), t('add.way.' + w + '.title'), has(w) ? el('span', { class: 'sr-only' }, ' · ' + t('add.way.signedIn')) : null);
      }));
    }
    return el('div', { class: 'way-pick' },
      el('p', { class: 'way-ask' }, t('add.way.ask')),
      el('div', { class: 'way-cards', 'data-ways': ways.join(',') }, ways.map(function (w) {
        return el('a', { class: 'route-card way-card', href: '#/add/' + w, 'data-way': w, key: 'way-card-' + w },
          el('span', { class: 'route-icon', 'aria-hidden': 'true' }, addIcon(w)),
          el('span', { class: 'route-title' }, t('add.way.' + w + '.title'), untestedBadge(w), has(w) ? U.badge('ok', t('add.way.signedIn')) : null),
          el('span', { class: 'route-text' }, t('add.way.' + w + '.text')),
          el('span', { class: 'route-how' }, icon('lock'), t('add.way.' + w + '.how')),
          el('span', { class: 'route-go', 'aria-hidden': 'true' }, icon('arrow')));
      })));
  }
  function addScreen(kind, r) {
    var f = A.forms.add || (A.forms.add = { known: null });
    // Each visit begins with the question: a card still chosen from the last
    // machine would have its command copied to the next.
    if (A.prevPath !== 'add:' + (kind || '')) { A.forms.sys = {}; A.watch = null; }
    if (!f.known) { f.known = {}; (A.S.nodes || []).forEach(function (n) { f.known[n.id] = 1; }); }
    // The install commands: an operator's carry a code of its own, so the
    // machines they add are in its scope.
    if (!A.enroll && !A.enrollLoading && !A.enrollErr) {
      A.enrollLoading = api('/api/enroll' + (A.enrollValid ? '?valid=' + enc(A.enrollValid) : '')).then(function (e) { A.enroll = e; }, function (e) { A.enrollErr = e; }).then(function () { A.enrollLoading = null; requestRender(); });
    }
    var route = routeOf(kind);
    // Lean: the machines not set up yet are read for this page (render);
    // those of the first reading were there before, they did not appear.
    var watched = kind === 'linux' || kind === 'windows' || kind === 'iso';
    if (A.lean && watched && !f.freeKnown) {
      var fa = (A.free || {}).agent;
      if (fa && fa.nodes && !fa.loading && Date.now() - fa.at < 20000) { (A.S.nodes || []).forEach(function (n) { f.known[n.id] = 1; }); f.freeKnown = true; }
    }
    // Where VMs are picked from a list, that list says what was added.
    var appeared = kind && !watched || A.lean && watched && !f.freeKnown ? [] : (A.S.nodes || []).filter(function (n) { return n.kind === 'agent' && !f.known[n.id]; });
    addStage = kind && kind !== 'sangfor' ? 2 : 1; // choosing the way into HCI is still choosing the kind
    // The panel first: drawing it says where on the path the person is.
    var panel = null;
    if (kind) {
      panel = el('div', { class: 'card add-panel', 'data-add-kind': kind }, route ? kindHead(route) : null);
      if (kind === 'hci' || kind === 'scp') panel.appendChild(sangforWays(kind));
      if (kind === 'list') panel.appendChild(PL.panel(r)); // from a list the customer already has (plan.js)
      else if (kind === 'sangfor') panel.appendChild(sangforWays(null));
      else if (kind === 'vmware') panel.appendChild(signinPanel('vsphere'));
      else if (kind === 'nutanix') panel.appendChild(signinPanel('nutanix'));
      else if (kind === 'hci') panel.appendChild(signinPanel('hci'));
      else if (kind === 'scp') panel.appendChild(scpSourcePanel());
      else if (kind === 'hyperv') panel.appendChild(hypervPanel());
      else if (!A.enroll) {
        panel.appendChild(A.enrollErr ? U.problem(t('add.enrollErr'), A.enrollErr.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.enrollErr = null; render(); } }), diagLink({ where: 'enroll' })]) : U.skeleton(1, t('load.enroll')));
      } else if (kind === 'linux' || kind === 'windows') {
        panel.appendChild(commandSteps(kind, t('add.' + kind + '.s1'), t('add.' + kind + '.label'), function () {
          return addStep(t('add.s3'), [el('p', { class: 'muted' }, t('add.s3text')), addWatching(kind)]);
        }));
        if (addSecret()) panel.appendChild(addSecret());
      } else if (kind === 'iso') panel.appendChild(isoPanel());
      else panel.appendChild(U.empty('alert', t('nf.title'), t('add.choose')));
      if (appeared.length && (kind === 'linux' || kind === 'windows' || kind === 'iso')) addStage = 4;
    }
    // Once a kind is chosen the seven cards shrink to one strip, so what
    // the person came for starts at the top of the page.
    var nav = el('nav', { class: 'route-grid' + (kind ? ' is-compact' : ' route-groups'), 'aria-label': t('add.choose') });
    if (kind) ROUTES.forEach(function (r) { nav.appendChild(routeCard(r, kind)); });
    else ROUTE_GROUPS.forEach(function (g) {
      nav.appendChild(el('section', { class: 'route-group g-' + g[0], 'aria-labelledby': 'rg-' + g[0] },
        el('h2', { class: 'route-group-label', id: 'rg-' + g[0] }, icon(g[1]), t('add.g.' + g[0])),
        el('div', { class: 'route-group-cards' }, ROUTES.filter(function (r) { return r[3] === g[0]; }).map(function (r) { return routeCard(r); })),
        g[0] === 'platform' ? el('p', { class: 'small muted', 'data-add': 'other' }, t('add.otherPlatform')) : null));
    });
    var page = el('div', { class: 'page page-add' + (kind ? ' has-kind' : '') },
      el('div', { class: 'add-head' },
        el('div', { class: 'add-head-text' }, el('h1', { class: 'page-title' }, t('add.title')), kind ? null : el('p', { class: 'page-sub' }, t('add.intro'))),
        kind === 'list' ? null : addJourney(addStage)), // that page has steps of its own, and needs no connection to begin
      // Platforms already signed in: straight to their VM lists.
      kind ? null : connLinks(),
      kind ? null : el('p', { class: 'route-ask' }, t('add.choose')),
      nav,
      // A list of the machines exists already (an RVTools export, a CSV):
      // one quiet line, its page behind it.
      kind ? null : PL.link());
    // The first ten by name, then how many more: a batch of thousands must not become a box of thousands of lines.
    if (appeared.length) page.appendChild(U.callout('ok', t('add.appeared'), [el('ul', { class: 'plain-list', 'data-appeared': String(appeared.length) }, appeared.slice(0, 10).map(function (n) {
      return el('li', { class: 'plain-row' }, el('strong', null, n.name), A.M.sourceById(n.id) ? U.linkButton(t('act.setup'), '#/setup/' + enc(n.id), { variant: 'primary', size: 'sm' }) : null);
    })), appeared.length > 10 ? el('p', { class: 'small muted' }, t('add.appearedMore', { n: appeared.length - 10 }), ' ', el('a', { href: '#/machines' }, t('nav.machines'))) : null], { cls: 'add-appeared' }));
    if (panel) page.appendChild(panel);
    return page;
  }
  // ------------------------------------------- machines at other sites (WAN)
  // Is the public door open with an address that remote machines can use?
  function wanReady() { var w = A.S && A.S.wan; return !!(w && w.enabled && w.running && w.public_url); }
  // Only an admin makes a join code: an operator is told who can.
  function wanOffNote(key) {
    if (AC.limited()) return el('p', { class: 'small wan-off', 'data-wan-ask': key || '1' }, t('remote.askAdmin'));
    return el('p', { class: 'small wan-off', 'data-wan-off': key || '1' }, t('remote.off'), ' ', el('a', { href: '#/settings?g=sites' }, t('remote.offLink')));
  }
  // The one extra choice on a command panel: this machine is at another site or in a closed network.
  function remoteChoice(kind) {
    var R = A.forms.remote || (A.forms.remote = {});
    return el('div', { class: 'remote-choice', 'data-remote': kind }, U.checkbox(R, kind, t('remote.choice'), t('remote.hint'), { onChange: function (on) {
      if (on && wanReady() && !(A.wanCodes || {})[kind]) fetchCode(kind);
      render();
    } }));
  }
  function fetchCode(kind) {
    var C2 = A.wanCodes || (A.wanCodes = {}), E = A.wanCodeErr || (A.wanCodeErr = {});
    delete E[kind]; C2[kind] = { loading: true };
    return api('/api/wan/codes', { method: 'POST', body: { for: kind } }).then(function (r) { C2[kind] = r; }, function (e) { delete C2[kind]; E[kind] = e; })
      .then(function () { requestRender(); });
  }
  // The command to paste: the local one, or (another site) the one with the
  // public address and a fresh join code, and when that code expires.
  function commandBox(kind, label) {
    var R = A.forms.remote || {}, which = kind + (systemOf(kind) === 'old' ? '_old' : '');
    if (!R[kind]) return el('div', { class: 'stack', 'data-command': kind }, U.copyBox(A.enroll[which] || A.enroll[kind] || '', { label: label }), codeLine(kind), byHand(kind, A.enroll));
    var E = (A.wanCodeErr || {})[kind];
    if (!wanReady() || (E && E.code === 'wan_off')) return wanOffNote(kind);
    if (E) return U.problem(t('remote.codeErr'), E.message, null, [button(t('act.retry'), { variant: 'secondary', size: 'sm', onClick: function () { return fetchCode(kind); } }), diagLink({ where: 'code' })]);
    var c = (A.wanCodes || {})[kind];
    if (!c) { fetchCode(kind); return U.skeleton(1, t('load.code')); }
    if (c.loading) return U.skeleton(1, t('load.code'));
    return el('div', { class: 'stack', 'data-remote-command': kind }, U.copyBox(c[which] || c[kind] || '', { label: label }),
      el('p', { class: 'small', 'data-remote-expires': kind }, t('remote.expires', { time: C.when(c.expires, Date.now()) }), ' ',
        button(t('remote.newCode'), { variant: 'quiet', size: 'sm', key: 'remote-new-' + kind, onClick: function () { return fetchCode(kind); } })),
      byHand(kind, c));
  }
  // The steps of a machine that takes a command. First the system it runs, as
  // cards that name the systems: each takes another command, and the one shown
  // before that question was copied to machines it is not for and stopped there
  // with an error (the owner, 2026-12-25). Nothing is chosen for the person,
  // and the command comes with the choice.
  // now: the short command. old: the long one (linux_old, ...), which works
  // round what an old curl or PowerShell cannot do (no TLS 1.2, no pinning).
  // none: no program of hcimig runs there; the ways that are left.
  var SYSTEMS = ['now', 'old', 'none'];
  var SYSTEM_ICON = { linux: 'terminal', windows: 'windows', hyperv: 'server' };
  function systemOf(kind) { return (A.forms.sys || (A.forms.sys = {}))[kind] || ''; }
  function commandSteps(kind, open, label, last) {
    var sys = systemOf(kind), cards = addStep(t('sys.ask.' + kind), systemCards(kind), { main: !sys });
    if (!sys) return addSteps(cards);
    if (sys === 'none') return addSteps(cards, addStep(t(kind === 'hyperv' ? 'sys.none.hyperv' : 'sys.none'), otherWays(kind), { main: true }));
    return addSteps(cards, addStep(open),
      addStep(t('add.runThis'), el('div', { class: 'add-cmd', 'data-for-system': sys }, commandBox(kind, label), remoteChoice(kind)), { main: true }), last());
  }
  function systemCards(kind) {
    return el('div', { class: 'stack', 'data-systems': kind },
      U.choiceCards(A.forms.sys, kind, SYSTEMS.map(function (s) {
        return { value: s, title: t('sys.' + kind + '.' + s), icon: s === 'none' ? 'disc' : s === 'old' ? 'clock' : SYSTEM_ICON[kind],
          line: t('sys.' + kind + '.' + s + '.list').split('|').map(function (x) { return el('span', { class: 'choice-row' }, x); }) };
      }), { label: t('sys.ask.' + kind), key: 'sys-' + kind, onChange: function () { render(); } }),
      el('p', { class: 'small muted', 'data-system-how': kind }, t(kind === 'linux' ? 'sys.how.linux' : 'sys.how.windows')));
  }
  function otherWays(kind) {
    var way = function (id, href, ic) {
      return el('a', { class: 'route-card way-card', href: href, 'data-other-way': id, key: 'other-' + id },
        el('span', { class: 'route-icon', 'aria-hidden': 'true' }, addIcon(ic)),
        el('span', { class: 'route-title' }, t('sys.way.' + id)), el('span', { class: 'route-text' }, t('sys.way.' + id + '.text')),
        el('span', { class: 'route-how' }, icon('next'), t('sys.way.' + id + '.how')), el('span', { class: 'route-go', 'aria-hidden': 'true' }, icon('arrow')));
    };
    return el('div', { class: 'way-cards' }, kind === 'hyperv' ? way('inside', '#/add', 'terminal') : way('platform', '#/add', 'stack'), way('iso', '#/add/iso', 'disc'));
  }
  // byHand: for a machine that cannot fetch the program with either command
  // (a closed port, a policy that refuses the calls): the file is fetched with
  // a browser elsewhere and copied over, then the second half of the command
  // runs. The builds listed are those of the chosen system; one needs no list.
  function byHand(kind, src) {
    var fits = systemOf(kind) === 'old' ? { windows: /legacy/, linux: /./ } : { windows: /amd64$/, linux: /amd64$|arm64$|386/ };
    var dl = ((src && src.downloads) || []).filter(function (d) { return d.os === kind && fits[kind] && fits[kind].test(d.id); });
    if (systemOf(kind) === 'old') dl.sort(function (a, b) { return (/legacy/.test(b.id) ? 1 : 0) - (/legacy/.test(a.id) ? 1 : 0); });
    var run = src && src.run && src.run[kind];
    if (!dl.length || !run) return null;
    var O = A.forms.old || (A.forms.old = {});
    var of = kind + systemOf(kind), st = O[of] || (O[of] = { open: false, pick: '' });
    var id = 'by-hand-' + kind;
    if (!dl.some(function (d) { return d.id === st.pick; })) st.pick = dl[0].id;
    var cur = dl.filter(function (d) { return d.id === st.pick; })[0];
    var file = String(cur.url).split('/').pop();
    var link = el('a', { class: 'btn btn-secondary btn-sm', href: cur.url, download: file, 'data-by-hand-link': kind }, icon('download'), el('span', { class: 'btn-label' }, file));
    return el('div', { class: 'by-hand', 'data-by-hand': kind },
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': st.open ? 'true' : 'false', 'aria-controls': id, key: 'by-hand-btn-' + kind,
        on: { click: function () { st.open = !st.open; render(); } } }, icon('next', 'disclosure-icon'), t('old.title')),
      el('div', { id: id, hidden: !st.open, class: 'advanced' },
        el('ol', { class: 'howto howto-compact' },
          el('li', null, dl.length > 1 ? U.field(t('old.type'), U.select(st, 'pick', dl.map(function (d) { return [d.id, t('dl.' + d.id)]; }), { key: 'by-hand-pick-' + kind, onChange: function () { render(); } })) : null,
            el('div', { class: 'row' }, link), el('span', { class: 'muted small' }, t('old.s1'))),
          el('li', null, t(kind === 'windows' ? 'old.s2win' : 'old.s2')),
          el('li', null, t('old.s3'), el('div', { 'data-by-hand-run': kind }, U.copyBox(run, { label: t('old.runLabel') }))))));
  }

  // ------------------------------------------- small drawings (no text)
  // art(name): an inline SVG drawing for the destinations, settings and
  // sign-in pages. Colours come from classes (app.css), so both themes work.
  var SVGNS = 'http://www.w3.org/2000/svg';
  var ART = {
    // servers on the left, a dashed path, the HCI cluster on the right
    move: { box: '0 0 320 160', parts: [
      ['rect', { x: 18, y: 34, width: 86, height: 26, rx: 7, class: 'art-s' }], ['rect', { x: 18, y: 67, width: 86, height: 26, rx: 7, class: 'art-s' }], ['rect', { x: 18, y: 100, width: 86, height: 26, rx: 7, class: 'art-s' }],
      ['circle', { cx: 32, cy: 47, r: 3.5, class: 'art-ok' }], ['circle', { cx: 32, cy: 80, r: 3.5, class: 'art-ok' }], ['circle', { cx: 32, cy: 113, r: 3.5, class: 'art-ok' }],
      ['path', { d: 'M44 47h44M44 80h44M44 113h30', class: 'art-ln' }],
      ['path', { d: 'M114 80h86', class: 'art-dash art-flow' }], ['path', { d: 'M192 72l10 8-10 8', class: 'art-arrow' }],
      ['rect', { x: 214, y: 30, width: 92, height: 100, rx: 16, class: 'art-a' }],
      ['rect', { x: 228, y: 46, width: 64, height: 18, rx: 5, class: 'art-in' }], ['rect', { x: 228, y: 71, width: 64, height: 18, rx: 5, class: 'art-in' }], ['rect', { x: 228, y: 96, width: 64, height: 18, rx: 5, class: 'art-in' }],
      ['circle', { cx: 240, cy: 55, r: 3, class: 'art-dot' }], ['circle', { cx: 240, cy: 80, r: 3, class: 'art-dot' }], ['circle', { cx: 240, cy: 105, r: 3, class: 'art-dot' }]] },
    // an empty cluster with a plus: no HCI yet
    cluster: { box: '0 0 200 140', parts: [
      ['ellipse', { cx: 100, cy: 124, rx: 70, ry: 8, class: 'art-shadow' }],
      ['rect', { x: 46, y: 18, width: 108, height: 96, rx: 18, class: 'art-s' }],
      ['rect', { x: 62, y: 34, width: 76, height: 16, rx: 5, class: 'art-l' }], ['rect', { x: 62, y: 58, width: 76, height: 16, rx: 5, class: 'art-l' }], ['rect', { x: 62, y: 82, width: 76, height: 16, rx: 5, class: 'art-l' }],
      ['circle', { cx: 150, cy: 26, r: 18, class: 'art-a' }], ['path', { d: 'M150 18v16M142 26h16', class: 'art-plus' }]] },
    // a console screen showing an 8-digit code
    code: { box: '0 0 200 120', parts: [
      ['rect', { x: 30, y: 10, width: 140, height: 86, rx: 12, class: 'art-dark' }],
      ['rect', { x: 84, y: 96, width: 32, height: 12, class: 'art-l' }], ['rect', { x: 62, y: 106, width: 76, height: 6, rx: 3, class: 'art-l' }],
      ['path', { d: 'M46 34h40', class: 'art-scr' }],
      ['rect', { x: 46, y: 50, width: 48, height: 22, rx: 5, class: 'art-a' }], ['rect', { x: 104, y: 50, width: 48, height: 22, rx: 5, class: 'art-a' }],
      ['path', { d: 'M54 61h4M63 61h4M72 61h4M81 61h4M112 61h4M121 61h4M130 61h4M139 61h4', class: 'art-digits' }]] },
    // a path that ends nowhere: page not found
    lost: { box: '0 0 220 140', parts: [
      ['ellipse', { cx: 110, cy: 126, rx: 80, ry: 8, class: 'art-shadow' }],
      ['path', { d: 'M26 112c30-6 34-40 70-44s40 24 72 4', class: 'art-dash' }],
      ['circle', { cx: 26, cy: 112, r: 7, class: 'art-a' }],
      ['circle', { cx: 180, cy: 62, r: 26, class: 'art-s' }], ['path', { d: 'M172 54a8 8 0 1 1 10 8c-2 1-2 3-2 5M180 74v.5', class: 'art-q' }]] }
  };
  function art(name, cls) {
    var a = ART[name];
    var s = doc.createElementNS(SVGNS, 'svg');
    s.setAttribute('viewBox', a.box); s.setAttribute('aria-hidden', 'true'); s.setAttribute('focusable', 'false');
    s.setAttribute('class', 'art art-' + name + (cls ? ' ' + cls : ''));
    a.parts.forEach(function (p) {
      var n = doc.createElementNS(SVGNS, p[0]);
      Object.keys(p[1]).forEach(function (k) { n.setAttribute(k, String(p[1][k])); });
      s.appendChild(n);
    });
    return s;
  }
  // tileIcon: an icon on a tinted tile (tone: ok, warn, bad, info, neutral).
  function tileIcon(name, tone, cls) { return el('span', { class: 'tile-icon tone-' + (tone || 'info') + (cls ? ' ' + cls : ''), 'aria-hidden': 'true' }, icon(name)); }

  // ------------------------------------------------------------- Settings
  function loadWan() {
    var was = JSON.stringify([A.wan, A.wanErr && A.wanErr.message]);
    A.wanLoading = api('/api/wan').then(function (w) { A.wan = w; A.wanErr = null; if (!A.forms.wan) A.forms.wan = wanForm(w); }, function (e) { A.wanErr = e; })
      .then(function () { A.wanLoading = null; if (JSON.stringify([A.wan, A.wanErr && A.wanErr.message]) !== was) requestRender(); });
    return A.wanLoading;
  }
  function diagSection() {
    return el('section', { class: 'card set-card', 'data-diag-section': '1', 'aria-labelledby': 'diag-title' },
      el('div', { class: 'set-card-head' }, tileIcon('download', 'neutral'), el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: 'diag-title' }, t('diag.title')),
        buildOf() ? el('p', { class: 'muted small', 'data-build-line': buildOf() }, t('diag.build', { version: buildOf() })) : null)),
      diagNote('settings'));
  }
  // The first page of the migration report: whose machines these are and a
  // logo, set once here and used by every report. The picture itself is not
  // shown on this page (the console loads pictures from the manager only);
  // it is on the report.
  var LOGO_MAX = 140 * 1024;
  function reportSettingsCard() {
    var F = A.forms.report;
    if (!F) {
      F = A.forms.report = { customer: '', logo: '', project: '', by: '', remark: '', sign: '', tests: false, loaded: false };
      if (!isOffline()) api('/api/report-settings').then(function (r) { taken(r); F.loaded = true; }, function () { F.loaded = true; }).then(requestRender);
    }
    // taken: what the manager keeps, in the fields.
    function taken(r) {
      F.customer = r.customer || ''; F.logo = r.logo || ''; F.project = r.project || ''; F.by = r.prepared_by || ''; F.remark = r.remark || '';
      F.sign = (r.sign || []).join('\n'); F.tests = !!r.tests;
    }
    var save = function (body, doneKey) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      F.saving = true; render();
      return api('/api/report-settings', { method: 'POST', body: body }).then(function (r) {
        taken(r); U.toast(t(doneKey), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; render(); });
    };
    var saveName = function () { return save({ customer: F.customer }, 'set.report.saved'); };
    var saveMore = function () { return save({ project: F.project, prepared_by: F.by, remark: F.remark, sign: F.sign.split('\n'), tests: F.tests }, 'set.report.moreSaved'); };
    var lines = function (key, k, rows) {
      var a = el('textarea', { class: 'input textarea', rows: rows, key: k });
      a.value = F[key];
      a.addEventListener('input', function () { F[key] = a.value; });
      return a;
    };
    // None of these is needed: folded away, and no report ever asks for them.
    var more = fold('set-report-more', t('set.report.more'), el('div', { class: 'stack-lg', 'data-report-more': '1' },
      U.field(t('set.report.project'), U.input(F, 'project', { key: 'set-report-project' })),
      U.field(t('set.report.by'), U.input(F, 'by', { key: 'set-report-by' })),
      U.field(t('set.report.remark'), lines('remark', 'set-report-remark', '3')),
      U.field(t('set.report.sign'), lines('sign', 'set-report-sign', '3'), { hint: t('set.report.signHint') }),
      U.checkbox(F, 'tests', t('set.report.tests'), t('set.report.testsHint'), { key: 'set-report-tests' }),
      el('div', { class: 'row' }, button(t('act.save'), { variant: 'secondary', size: 'sm', key: 'set-report-more-save', disabled: !!F.saving || isOffline(), onClick: saveMore }))), 'fold-quiet', 'list');
    var name = U.input(F, 'customer', { key: 'set-report-customer', onEnter: saveName, placeholder: t('set.report.namePh') });
    name.setAttribute('maxlength', '120');
    var file = el('input', { type: 'file', class: 'input set-file', accept: 'image/png,image/jpeg', key: 'set-report-logo', disabled: !!F.saving });
    file.addEventListener('change', function () {
      var f = file.files && file.files[0];
      if (!f) return;
      if (!/^image\/(png|jpeg)$/.test(f.type || '')) { U.toast(t('set.report.logoType'), 'bad'); return; }
      if (f.size > LOGO_MAX) { U.toast(t('set.report.logoBig', { kb: Math.round(LOGO_MAX / 1024) }), 'bad'); return; }
      var rd = new window.FileReader();
      rd.onload = function () { save({ logo: String(rd.result || '') }, 'set.report.logoSaved'); };
      rd.onerror = function () { U.toast(t('set.report.logoType'), 'bad'); };
      rd.readAsDataURL(f);
    });
    var kb = F.logo ? Math.max(1, Math.round(F.logo.length * 3 / 4 / 1024)) : 0;
    // A drawing of the report's first page: where the name and the logo go.
    // The logo itself is not loaded here (see above): a tick marks it.
    var cover = el('div', { class: 'report-cover', 'aria-hidden': 'true' },
      el('span', { class: 'report-logo' + (F.logo ? ' is-set' : '') }, icon(F.logo ? 'check' : 'plus')),
      el('span', { class: 'report-bar w60' }), el('span', { class: 'report-bar w40' }),
      el('span', { class: 'report-for' }, el('span', { class: 'report-for-label' }), el('span', { class: 'report-for-name' + (F.customer ? '' : ' is-empty') }, F.customer || '')),
      el('span', { class: 'report-rows' }, el('span'), el('span'), el('span'), el('span')));
    return el('section', { class: 'card set-card', 'data-options': 'report', 'aria-labelledby': 'repopt-title' },
      el('h3', { class: 'sr-only', id: 'repopt-title' }, t('set.report.title')),
      el('div', { class: 'report-grid' },
        el('div', { class: 'stack-lg' },
          el('div', { class: 'stack' }, U.field(t('set.report.name'), name, { hint: t('set.report.nameHint') }),
            el('div', { class: 'row' }, button(t('set.report.save'), { variant: 'secondary', size: 'sm', key: 'set-report-save', disabled: !!F.saving || isOffline(), onClick: saveName }))),
          el('div', { class: 'stack' }, U.field(t('set.report.logo'), file, { hint: t('set.report.logoHint', { kb: Math.round(LOGO_MAX / 1024) }) }),
            F.logo ? el('div', { class: 'row', 'data-report-logo': 'set' }, U.badge('ok', t('set.report.logoSet', { kb: kb })),
              button(t('set.report.logoRemove'), { variant: 'quiet', size: 'sm', key: 'set-report-logo-remove', disabled: !!F.saving || isOffline(), onClick: function () { return save({ logo: '' }, 'set.report.logoRemoved'); } }))
              : el('p', { class: 'muted small', 'data-report-logo': 'none' }, t('set.report.logoNone'))),
          more),
        cover));
  }
  // Collectors at VMware sites follow the manager's build by themselves
  // unless this is switched off.
  function collectorOptionsCard() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.opts;
    if (!F || !F.saving) F = A.forms.opts = { auto: o.collector_auto_update !== false };
    return el('div', { 'data-options': 'collector' },
      U.checkbox(F, 'auto', t('set.coll.auto'), t('set.coll.autoHint'), { disabled: !!F.saving, onChange: function (v) {
        if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.auto = !v; render(); return; }
        F.saving = true;
        api('/api/options', { method: 'POST', body: { collector_auto_update: !!v } }).then(function (r) {
          if (A.S) A.S.options = r;
          U.toast(t(r.collector_auto_update ? 'set.coll.on' : 'set.coll.off'), 'ok');
        }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.opts = null; render(); return load(); });
      } }));
  }
  // Agents on the sources take the manager's build by themselves (round 11
  // M) unless this is switched off. A copy waits for an update under way.
  function agentOptionsCard() {
    var o = (A.S && A.S.options) || {};
    if (!('agent_auto_update' in o)) return null;
    var F = A.forms.agentOpts;
    if (!F || !F.saving) F = A.forms.agentOpts = { auto: o.agent_auto_update !== false };
    return el('div', { 'data-options': 'agent' },
      U.checkbox(F, 'auto', t('set.agent.auto'), t('set.agent.autoHint'), { disabled: !!F.saving, onChange: function (v) {
        if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.auto = !v; render(); return; }
        F.saving = true;
        api('/api/options', { method: 'POST', body: { agent_auto_update: !!v } }).then(function (r) {
          if (A.S) A.S.options = r;
          U.toast(t(r.agent_auto_update ? 'set.agent.on' : 'set.agent.off'), 'ok');
        }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.agentOpts = null; render(); return load(); });
      } }));
  }
  // updatesCard: the two switches of what updates itself (collectors,
  // agents) in one card: they were two cards with one switch each.
  function updatesCard() {
    return el('section', { class: 'card set-card set-switches', 'data-options': 'updates', 'aria-labelledby': 'updopt-title' },
      el('h3', { class: 'card-title', id: 'updopt-title' }, t('set.updates.title')), collectorOptionsCard(), agentOptionsCard());
  }
  // What applies to every copy and cutover: first on the page, because it
  // is what a person running migrations comes here for.
  function copyOptionsCard() {
    return el('section', { class: 'card set-card', 'data-options': 'copy', 'aria-labelledby': 'copyopt-title' },
      el('h3', { class: 'sr-only', id: 'copyopt-title' }, t('set.copy.title')),
      copiesPerHostField(),
      ceilingsFold(),
      TM.fold(),
      el('div', { class: 'set-switches' },
        vmwareTrackCheckbox(),
        vmwareSkipCheckbox(),
        guestToolsCheckbox(),
        oldToolsCheckbox(),
        restoreIPCheckbox(),
        addressCheckCheckbox(),
        answerLookCheckbox()),
      recordModesBlock());
  }
  // recordModesBlock: per kind of source, off / checked / trusted (GET
  // /api/options change_record). For each of its records a person reads what
  // it is and what it was tested with, in one sentence each; the lab's own
  // notes (note) are for the API and the reference, not for this page: "the
  // explanations are nonsense" (the owner, 2026-12-25).
  var REC_KINDS = ['vmware', 'hyperv', 'nutanix', 'scp', 'linux', 'linux-old', 'windows', 'image'];
  function recordModesBlock() {
    var cr = ((A.S && A.S.options) || {}).change_record;
    if (!cr) return null;
    var F = A.forms.rec || (A.forms.rec = {});
    var rows = REC_KINDS.filter(function (k) { return cr[k]; }).map(function (k) {
      var v = cr[k], val = F[k] || (v.set ? v.mode : 'default');
      var holder = { v: val };
      var sel = U.select(holder, 'v', [['default', t('rec.default', { mode: t('rec.mode.short.' + v.default) })], ['trusted', t('rec.mode.short.trusted')], ['checked', t('rec.mode.short.checked')], ['off', t('rec.mode.short.off')]],
        { key: 'set-rec-' + k, onChange: function () {
          if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); render(); return; }
          var body = { change_record: {} }; body.change_record[k] = holder.v;
          F[k] = holder.v;
          api('/api/options', { method: 'POST', body: body }).then(function (r) {
            if (A.S && r) A.S.options = Object.assign({}, A.S.options, r);
            U.toast(t('rec.saved', { kind: recKindName(k), mode: t('rec.mode.short.' + (holder.v === 'default' ? v.default : holder.v)) }), 'ok');
          }, function (e) { failToast(e, 'err.action'); }).then(function () { delete F[k]; render(); });
        } });
      var proven = (v.mechs || []).some(function (m) { return m.proven; });
      return el('li', { class: 'rec-row', 'data-rec-kind': k, 'data-rec-mode': v.mode },
        el('div', { class: 'rec-head' }, el('strong', null, recKindName(k)), sel),
        // What a level means is said once above; a row repeats it only when it was set apart from its default.
        v.mode !== v.default ? el('p', { class: 'small' }, t('rec.mode.' + v.mode)) : null,
        v.mode === 'trusted' && !proven ? el('p', { class: 'small warn-text', 'data-rec-unproven': k }, t('rec.trustedUnproven')) : null,
        (v.mechs || []).length ? el('ul', { class: 'small rec-mechs' }, v.mechs.map(function (m) {
          var id = k + '.' + m.id, known = HC.i18n.dicts.en['rec.how.' + id] !== undefined;
          return el('li', { 'data-rec-mech': id }, m.proven ? null : [U.badge('warn', t('rec.notProven')), ' '], known ? t('rec.how.' + id) : m.name,
            known && m.proven ? el('span', { class: 'rec-tested' }, t('rec.tested.' + id)) : null);
        })) : null,
        k === 'windows' ? liveCopiesCheckbox(v.mode) : null);
    });
    return el('div', { class: 'rec-modes', 'data-rec-modes': String(rows.length) },
      el('h4', { class: 'field-label' }, t('rec.set.title')), el('p', { class: 'small muted' }, t('rec.set.intro')),
      el('ul', { class: 'small muted rec-levels', 'data-rec-levels': '1' }, ['trusted', 'checked', 'off'].map(function (m) { return el('li', null, t('rec.mode.' + m)); })),
      el('ul', { class: 'rec-list' }, rows));
  }
  // Ordinary copies of a Windows machine without shadow copies (readlive.go). They
  // are made only where the record of its writes is trusted.
  function liveCopiesCheckbox(mode) {
    var on = !!((A.S && A.S.options) || {}).windows_live_copies, F = A.forms.recLive;
    if (mode !== 'trusted' && !on) return null;
    if (!F || !F.saving) F = A.forms.recLive = { on: on };
    return U.checkbox(F, 'on', t('rec.live.label'), t('rec.live.hint'), { key: 'set-rec-live', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { windows_live_copies: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.windows_live_copies ? 'rec.live.on' : 'rec.live.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.recLive = null; render(); return load(); });
    } });
  }
  // A migrated Windows gets its fixed IP settings back at its first start
  // (when the card they belong to is certain) unless this is switched off.
  function restoreIPCheckbox() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.rip;
    if (!F || !F.saving) F = A.forms.rip = { on: o.restore_ip !== false };
    return U.checkbox(F, 'on', t('set.ip.label'), t('set.ip.hint'), { key: 'set-ip', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { restore_ip: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.restore_ip ? 'set.ip.on' : 'set.ip.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.rip = null; render(); return load(); });
    } });
  }
  // Before a new VM is started its boot image looks whether the source's
  // address answers on its network; a cutover waits for a person when one
  // does, unless this is switched off (a network where every address
  // answers). A machine's own address_check setting wins.
  function addressCheckCheckbox() {
    var o = (A.S && A.S.options) || {};
    if (!('address_check' in o)) return null; // a manager from before the look
    var F = A.forms.addrCheck;
    if (!F || !F.saving) F = A.forms.addrCheck = { on: o.address_check !== false };
    return U.checkbox(F, 'on', t('set.addr.label'), t('set.addr.hint'), { key: 'set-addr', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { address_check: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.address_check ? 'set.addr.on' : 'set.addr.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.addrCheck = null; render(); return load(); });
    } });
  }
  // After a cutover the manager looks whether the new VM answers on its
  // address (a few TCP connects), unless this is switched off. A machine's
  // own answer_look setting wins.
  function answerLookCheckbox() {
    var o = (A.S && A.S.options) || {};
    if (!('answer_look' in o)) return null; // a manager from before the check after the cutover
    var F = A.forms.ansLook;
    if (!F || !F.saving) F = A.forms.ansLook = { on: o.answer_look !== false };
    return U.checkbox(F, 'on', t('set.ans.label'), t('set.ans.hint'), { key: 'set-ans', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { answer_look: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.answer_look ? 'set.ans.on' : 'set.ans.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.ansLook = null; render(); return load(); });
    } });
  }
  // The destination platform's guest tools install themselves at the first
  // start of a migrated system unless this is switched off.
  function guestToolsCheckbox() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.gtools;
    if (!F || !F.saving) F = A.forms.gtools = { on: o.guest_tools !== false };
    return U.checkbox(F, 'on', t('set.tools.label'), t('set.tools.hint'), { disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { guest_tools: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.guest_tools ? 'set.tools.on' : 'set.tools.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.gtools = null; render(); return load(); });
    } });
  }
  // The old platform's guest tools (VMware Tools, open-vm-tools ...) are
  // taken out of a migrated system, never of the source, unless this is
  // switched off.
  function oldToolsCheckbox() {
    var o = (A.S && A.S.options) || {};
    if (!('remove_old_tools' in o)) return null; // a manager from before it
    var F = A.forms.otools;
    if (!F || !F.saving) F = A.forms.otools = { on: o.remove_old_tools !== false };
    return U.checkbox(F, 'on', t('set.oldtools.label'), t('set.oldtools.hint'), { key: 'set-oldtools', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { remove_old_tools: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.remove_old_tools ? 'set.oldtools.on' : 'set.oldtools.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.otools = null; render(); return load(); });
    } });
  }
  // Copies from one platform host take turns; how many at once is set here.
  function copiesPerHostField() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.perHost;
    // 0: the manager finds the number for each host by itself (the default).
    if (!F || !F.saving) F = A.forms.perHost = { n: String(o.copies_per_host || 0) };
    var sel = U.select(F, 'n', [0, 1, 2, 3, 4, 6, 8].map(function (n) { return [String(n), n === 0 ? t('set.perHost.auto') : n === 1 ? t('set.perHost.one') : t('set.perHost.n', { n: n })]; }), { key: 'set-per-host', onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); A.forms.perHost = null; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { copies_per_host: +v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(r.copies_per_host ? t('set.perHost.saved', { n: r.copies_per_host }) : t('set.perHost.savedAuto'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.perHost = null; render(); return load(); });
    } });
    var auto = !o.copies_per_host;
    return el('div', { class: 'per-host', 'data-per-host': auto ? 'auto' : 'fixed' },
      el('div', { class: 'per-host-top' }, tileIcon(auto ? 'refresh' : 'lanes', auto ? 'ok' : 'neutral', 'per-host-icon'),
        U.field(t('set.perHost.label'), sel, { hint: t(auto ? 'set.perHost.hintAuto' : 'set.perHost.hintFixed', { max: o.copies_per_host_max || 4 }), cls: 'grow' })),
      auto ? hostPaceList(o.copies_per_host_max || 4) : null);
  }
  // The ceilings: what the manager never goes above while it finds the pace
  // by itself (GET /api/options ceilings). An empty field is the default;
  // only what differs is sent, and 0 goes back to the default.
  function ceilingsFold() {
    var o = (A.S && A.S.options) || {}, list = o.ceilings;
    if (!list || !list.length || !AC.isAdmin()) return null;
    var F = A.forms.ceil || (A.forms.ceil = { v: {}, err: '', saving: false });
    list.forEach(function (c) { if (!(c.key in F.v)) F.v[c.key] = c.set ? String(c.value) : ''; });
    var numOf = function (c) { var raw = String(F.v[c.key] == null ? '' : F.v[c.key]).trim(); return raw === '' ? 0 : /^\d+$/.test(raw) ? +raw : NaN; };
    var save = function () {
      var body = {}, bad = '';
      list.forEach(function (c) {
        var n = numOf(c);
        if (isNaN(n) || n > c.max || (n === 0 && String(F.v[c.key]).trim() !== '')) { bad = bad || t('set.ceil.bad', { what: t('set.ceil.' + c.key), max: c.max }); return; }
        if (n !== (c.set ? c.value : 0)) body[c.key] = n;
      });
      F.err = bad;
      if (bad) { render(); return null; }
      if (!Object.keys(body).length) { U.toast(t('set.ceil.same'), 'ok'); return null; }
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
      return api('/api/options', { method: 'POST', body: body }).then(function (r) { if (A.S) A.S.options = r; A.forms.ceil = null; U.toast(t('set.ceil.saved'), 'ok'); render(); return load(); },
        function (e) { F.err = e.message; render(); });
    };
    var nSet = list.filter(function (c) { return c.set; }).length;
    return fold('ceilings', nSet ? tn('set.ceil.titleSet', nSet, { n: nSet }) : t('set.ceil.title'), el('div', { class: 'ceilings stack', 'data-ceilings': String(nSet) },
      el('p', { class: 'small muted' }, t('set.ceil.intro')),
      list.map(function (c) {
        return U.field(t('set.ceil.' + c.key), U.input(F.v, c.key, { inputmode: 'numeric', placeholder: t('set.ceil.default', { n: c.default }), key: 'ceil-' + c.key }),
          { hint: t('set.ceil.' + c.key + '.hint') + ' ' + t('set.ceil.range', { max: c.max }) });
      }),
      F.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-ceil-error': '1' }, icon('alert'), F.err) : null,
      el('div', { class: 'row' }, button(t('set.ceil.save'), { variant: 'secondary', size: 'sm', key: 'ceil-save', onClick: save }))), 'fold-quiet');
  }
  // What the manager has found for each host so far, in one line a host.
  function hostPaceLine(h) {
    var s = [t(h.at_once === 1 ? 'pace.one' : 'pace.n', { host: h.host, n: h.at_once })];
    var l = h.last;
    if (h.trying) s.push(t('pace.trying', { n: h.at_once + 1 }));
    else if (l) {
      // A host that crawls does not deliver 0 (as trace.Num has it in the record).
      var mb = function (x) { return x > 0 && x < 1 ? +x.toPrecision(2) : Math.round(x); };
      var v = { n: l.n, tried: l.tried, mb: mb(l.mb_s), before: mb(l.before_mb_s), at: C.ago(l.at, Date.now()), slower: paceSlower(l.slower) };
      s.push(t('pace.last.' + l.kind, v));
    }
    if (!h.trying && h.next_try && !C.isZeroTime(h.next_try) && C.ms(h.next_try) > Date.now()) s.push(t('pace.next', { when: C.when(h.next_try, Date.now()) }));
    return s.join(' ');
  }
  function paceSlower(x) {
    if (!x || x < 1.1) return t('pace.same');
    return x < 2 ? t('pace.slowerPct', { n: Math.round((x - 1) * 100) }) : t('pace.slowerTimes', { n: (Math.round(x * 10) / 10) });
  }
  // One row a host: a small gauge of copies at once (out of the most), then
  // the line in words.
  function hostPaceList(max) {
    var hs = (A.S && A.S.host_pace) || [];
    if (!hs.length) return el('p', { class: 'quiet-line small set-none', 'data-host-pace': 'none' }, icon('clock'), t('pace.none'));
    var row = function (h) {
      var pips = [];
      for (var i = 0; i < Math.max(max, h.at_once || 1); i++) pips.push(el('span', { class: 'pace-pip' + (i < (h.at_once || 1) ? ' is-on' : '') + (h.trying && i === h.at_once ? ' is-try' : '') }));
      return el('li', { class: 'pace-row' }, el('span', { class: 'pace-gauge', 'aria-hidden': 'true' }, pips), el('span', { class: 'pace-text' }, hostPaceLine(h)));
    };
    // Hundreds of hosts: the totals; the hosts held back (the ones a person
    // may want to look at) and every host behind a search are one click away.
    var held = hs.filter(function (h) { return !h.trying && h.last && (h.last.kind === 'back' || h.last.kind === 'guard'); });
    var trying = hs.filter(function (h) { return h.trying; }).length;
    var by = {};
    hs.forEach(function (h) { var n = h.at_once || 1; by[n] = (by[n] || 0) + 1; });
    var parts = Object.keys(by).sort(function (a, b) { return a - b; }).map(function (n) { return tn('pace.sum.at', +n, { n: n, hosts: by[n] }); });
    var F = A.forms.pace || (A.forms.pace = { q: '' });
    var listBox = el('ul', { class: 'pace-list small', 'data-pace-all': String(hs.length) });
    var countLine = el('p', { class: 'muted small' });
    var drawAll = function () {
      var q = String(F.q || '').trim().toLowerCase();
      var m = hs.filter(function (h) { return !q || String(h.host).toLowerCase().indexOf(q) >= 0; });
      while (listBox.firstChild) listBox.removeChild(listBox.firstChild);
      m.slice(0, 100).forEach(function (h) { listBox.appendChild(row(h)); });
      countLine.textContent = t('pace.showing', { shown: Math.min(100, m.length), n: m.length });
    };
    drawAll();
    var search = U.input(F, 'q', { type: 'search', placeholder: t('pace.searchPh'), key: 'pace-q', onInput: drawAll });
    search.setAttribute('aria-label', t('pace.searchPh'));
    return el('div', { class: 'host-pace', 'data-host-pace': String(hs.length) },
      el('p', { class: 'small pace-sum', 'data-pace-sum': '1' }, tn('pace.sum.hosts', hs.length, { n: hs.length }), ' ', parts.join(', '),
        trying ? ' · ' + tn('pace.sum.trying', trying, { n: trying }) : ''),
      held.length ? fold('pace-held', tn('pace.sum.held', held.length, { n: held.length }), el('ul', { class: 'pace-list small', 'data-pace-held': String(held.length) }, held.slice(0, 100).map(row)), 'fold-quiet') : null,
      fold('pace-all', tn('pace.all', hs.length, { n: hs.length }), [el('div', { class: 'search' }, icon('search'), search), countLine, listBox], 'fold-quiet'));
  }
  // VMware: changed-block tracking is switched on on the source VM, so
  // that a later copy of a running VM reads only what was written.
  function vmwareTrackCheckbox() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.track;
    if (!F || !F.saving) F = A.forms.track = { on: o.track_changes !== false };
    return U.checkbox(F, 'on', t('set.track.label'), t('set.track.hint'), { key: 'set-track', disabled: !!F.saving, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { track_changes: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.track_changes ? 'set.track.on' : 'set.track.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.track = null; render(); return load(); });
    } });
  }
  // VMware disks: areas VMware lists as never written are not read. Off
  // unless switched on: on 2026-12-02 that list left out areas with data, seen
  // on the lab's vCenter 6.7 with a VM whose tracking had just been switched
  // on (docs/reference.md, "How it works"). The text says where and how often
  // it was seen: "I find it hard to believe" (the owner, 2026-12-25).
  function vmwareSkipCheckbox() {
    var o = (A.S && A.S.options) || {};
    var F = A.forms.skip;
    if (!F || !F.saving) F = A.forms.skip = { on: o.skip_unused === true };
    return U.checkbox(F, 'on', t('set.skip.label'), t('set.skip.hint'), { key: 'set-skip', disabled: !!F.saving || o.track_changes === false, onChange: function (v) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.on = !v; render(); return; }
      F.saving = true;
      api('/api/options', { method: 'POST', body: { skip_unused: !!v } }).then(function (r) {
        if (A.S) A.S.options = r;
        U.toast(t(r.skip_unused ? 'set.skip.on' : 'set.skip.off'), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.skip = null; render(); return load(); });
    } });
  }
  // What survives a restart of this manager, and the switch for platform
  // sign-ins (kept encrypted on the data disk unless switched off).
  function keepCard() {
    var o = (A.S && A.S.options) || {};
    var persistent = o.persistent != null ? o.persistent !== false : !(A.auth && A.auth.persistent === false);
    var F = A.forms.keep;
    if (!F || !F.saving) F = A.forms.keep = { signins: persistent && o.keep_signins !== false };
    return el('section', { class: 'card set-card set-switches', 'data-options': 'keep', 'aria-labelledby': 'keep-title' },
      el('h3', { class: 'card-title', id: 'keep-title' }, t('set.keep.title')),
      persistent ? el('div', { class: 'set-state tone-ok', 'data-keep': 'disk' }, tileIcon('disc', 'ok'), el('p', null, t('set.keep.disk')))
        : U.callout('warn', t('set.keep.memoryTitle'), el('p', null, t('set.keep.memory')), { icon: 'alert' }),
      U.checkbox(F, 'signins', t('set.keep.signins'), t(persistent ? 'set.keep.signinsHint' : 'set.keep.signinsNoDisk'), { disabled: !persistent || !!F.saving, onChange: function (v) {
        if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); F.signins = !v; render(); return; }
        F.saving = true;
        api('/api/options', { method: 'POST', body: { keep_signins: !!v } }).then(function (r) {
          if (A.S) A.S.options = r;
          U.toast(t(r.keep_signins ? 'set.keep.on' : 'set.keep.off'), 'ok');
        }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; A.forms.keep = null; render(); return load(); });
      } }));
  }
  // A manager without a data disk loses everything at a restart: say so on
  // the first page, not only in Settings.
  function keepNotice() {
    var o = (A.S && A.S.options) || {};
    if (o.persistent !== false) return null;
    return U.callout('warn', t('keep.notice.title'), el('p', null, t('keep.notice.text')), { icon: 'alert', cls: 'notice',
      actions: [U.linkButton(t('keep.notice.action'), '#/settings?g=manager', { variant: 'secondary', size: 'sm' })] });
  }
  function wanForm(w) { return { enabled: !!w.enabled, public_address: w.public_address || '', allow: (w.allow || []).join(', '), new_vms: !!w.new_vms }; }
  // Settings: eight groups. The rail on the left names each group and its
  // current state, so the page answers "how is this set?" before anything
  // is opened; one group shows at a time. Every group stays in the page
  // (hidden), so what a group loads and its forms keep working.
  var SET_GROUPS = ['copy', 'report', 'sites', 'security', 'people', 'tell', 'house', 'manager'];
  var SET_ICON = { copy: 'refresh', report: 'list', sites: 'globe', security: 'lock', people: 'users', tell: 'net', house: 'box', manager: 'server' };
  function setGroupNow(r) {
    var g = r && r.q && r.q.g;
    if (SET_GROUPS.indexOf(g) >= 0) return g;
    return SET_GROUPS.indexOf(A.setGroup) >= 0 ? A.setGroup : 'copy';
  }
  // What each group is set to, in a few words, and its tone.
  function setSummary(g) {
    var o = (A.S && A.S.options) || {};
    if (g === 'copy') {
      var n = o.copies_per_host || 0;
      return { tone: 'ok', text: [n ? (n === 1 ? t('set.perHost.one') : t('set.perHost.n', { n: n })) : t('set.sum.auto'), o.track_changes !== false ? t('set.sum.cbtOn') : t('set.sum.cbtOff')].join(' · ') };
    }
    if (g === 'report') { var R = A.forms.report || {}; return R.customer ? { tone: 'ok', text: R.customer } : { tone: 'neutral', text: t('set.sum.noName') }; }
    if (g === 'sites') {
      if (!A.wan) return { tone: 'neutral', text: A.wanErr ? t('wan.loadErr') : t('common.loading') };
      if (!A.wan.enabled) return { tone: 'neutral', text: t('set.sum.local') };
      return A.wan.running ? { tone: 'ok', text: t('set.sum.open') } : { tone: 'bad', text: t('wan.notRunning') };
    }
    if (g === 'security') {
      if (!A.tls) return { tone: 'neutral', text: A.tlsErr ? t('tls.loadErr') : t('common.loading') };
      if (A.tls.custom) return A.tls.expired ? { tone: 'bad', text: t('set.sum.certExpired') } : { tone: 'ok', text: t('set.sum.certOwn') };
      return { tone: 'neutral', text: t('set.sum.certBuiltin') };
    }
    if (g === 'people') { var al = A.accts && A.accts.list; return al ? { tone: al.length ? 'ok' : 'neutral', text: al.length ? tn('acct.count', al.length, { n: al.length }) : t('acct.onlyOwner') } : { tone: 'neutral', text: t('acct.sumOwner') }; }
    if (g === 'tell') return NT.summary();
    if (g === 'house') return { tone: 'neutral', text: t('hk.sum', { n: o.archive_after_days || 30 }) };
    var persistent = o.persistent != null ? o.persistent !== false : !(A.auth && A.auth.persistent === false);
    return persistent ? { tone: 'ok', text: t('set.sum.disk') } : { tone: 'warn', text: t('set.keep.memoryTitle') };
  }
  var SET_TITLE = { copy: 'set.copy.title', report: 'set.report.title', sites: 'set.g.sites', security: 'set.g.security', people: 'set.g.people', tell: 'set.g.tell', house: 'set.g.house', manager: 'set.g.manager' };
  var SET_LINE = { copy: 'set.copy.intro', report: 'set.report.intro', sites: 'wan.intro', security: 'set.g.securityLine', people: 'set.g.peopleLine', tell: 'set.g.tellLine', house: 'set.g.houseLine', manager: 'set.g.managerLine' };
  function settingsScreen() {
    if (!A.wan && !A.wanLoading && !A.wanErr) loadWan();
    if (!A.tls && !A.tlsLoading && !A.tlsErr) loadTLS();
    var now = setGroupNow(A.route);
    var groups = {
      copy: [copyOptionsCard()],
      report: [reportSettingsCard()],
      sites: sitesCards(),
      security: [passwordCard(), AC.factorCard(true), tlsCard()],
      people: [peopleCard()],
      tell: [NT.notifyCard(), NT.hooksCard()],
      house: [HS.archiveCard(), HS.backupCard(), HS.auditCard()],
      manager: [managerCard(), HS.networkCard(), HS.timeZoneCard(), keepCard(), diagSection()]
    };
    var pick = function (g) {
      return function () {
        A.setGroup = g; A.setSwitched = Date.now();
        replaceHash('#/settings?g=' + g); render();
        var h = doc.getElementById('set-g-' + g);
        if (h && h.focus) { h.setAttribute('tabindex', '-1'); h.focus({ preventScroll: true }); }
      };
    };
    var rail = el('nav', { class: 'set-rail', 'aria-label': t('set.groups') }, SET_GROUPS.map(function (g) {
      var s = setSummary(g);
      return el('button', { type: 'button', class: 'set-tab' + (g === now ? ' is-on' : ''), 'aria-current': g === now ? 'true' : null, 'aria-controls': 'set-p-' + g, 'data-set-tab': g, key: 'set-tab-' + g, on: { click: pick(g) } },
        tileIcon(SET_ICON[g], g === now ? 'info' : 'neutral', 'set-tab-icon'),
        el('span', { class: 'set-tab-text' }, el('span', { class: 'set-tab-title' }, t(SET_TITLE[g])),
          el('span', { class: 'set-tab-state tone-' + s.tone, 'data-set-state': s.tone }, el('span', { class: 'set-tab-dot', 'aria-hidden': 'true' }), el('span', { class: 'set-tab-val' }, s.text))));
    }));
    var fresh = A.setSwitched && Date.now() - A.setSwitched < 400;
    var body = el('div', { class: 'set-body' }, SET_GROUPS.map(function (g) {
      return el('section', { class: 'set-group' + (g === now && fresh ? ' is-fresh' : ''), id: 'set-p-' + g, 'data-set-group': g, hidden: g !== now, 'aria-labelledby': 'set-g-' + g },
        el('div', { class: 'set-group-head' }, tileIcon(SET_ICON[g], 'info', 'set-group-icon'),
          el('div', null, el('h2', { class: 'set-group-title', id: 'set-g-' + g }, t(SET_TITLE[g])), el('p', { class: 'set-group-line' }, t(SET_LINE[g])))),
        groups[g]);
    }));
    return el('div', { class: 'page page-settings', 'data-set-now': now },
      el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, t('set.title')), el('p', { class: 'page-sub' }, t('set.intro'))),
      el('div', { class: 'set-layout' }, rail, body));
  }
  // Accounts: who may sign in besides the owner; the page itself is #/accounts.
  function peopleCard() {
    var al = A.accts && A.accts.list;
    if (!A.accts && hasCap('accounts')) { A.accts = { list: null, at: Date.now() }; api('/api/accounts').then(function (r) { A.accts = { list: r.accounts || [], at: Date.now() }; requestRender(); }, function () {}); }
    var card = el('section', { class: 'card set-card', 'data-people': al ? String(al.length) : '', 'aria-labelledby': 'ppl-t' },
      el('h3', { class: 'sr-only', id: 'ppl-t' }, t('acct.title')));
    if (!hasCap('accounts')) { card.appendChild(el('p', { class: 'quiet-line small' }, icon('info'), ' ', t('caps.accounts'))); return card; }
    if (al && al.length) card.appendChild(el('ul', { class: 'plain-list small' }, al.slice(0, 6).map(function (a) {
      return el('li', { class: 'plain-row' }, el('strong', { class: 'grow' }, a.name), U.badge(a.role === 'admin' ? 'warn' : a.role === 'operator' ? 'info' : 'neutral', t('acct.role.' + a.role)), a.disabled ? U.badge('neutral', t('acct.off')) : null);
    })));
    card.appendChild(el('div', { class: 'row' }, U.linkButton(t('acct.open'), '#/accounts', { variant: 'secondary', size: 'sm', icon: 'users', key: 'ppl-open' })));
    return card;
  }
  // recordMissedNotice: per kind of source, the machines whose record of
  // what changed was caught wrong (summary record_missed), for admins.
  // managerNotices: what the manager says to everyone for a while (round
  // 11: legacy-install, until when install commands copied before the
  // upgrade still work), in the chosen language, with its end where the
  // text does not name it.
  function managerNotices(s) {
    var out = ((s && s.notices) || []).filter(function (n) { return n && (n.text || n.text_th); }).map(function (n) {
      var txt = C.localTimes(HC.lang() === 'th' && n.text_th ? n.text_th : n.text || n.text_th);
      return U.callout('info', null, el('p', null, txt, n.until && !/\d\d:\d\d/.test(txt) ? el('span', { class: 'muted' }, ' ' + t('notice.until', { when: C.when(n.until, Date.now()) })) : null),
        { icon: 'info', cls: 'notice callout-sm', attrs: null });
    }).map(function (c, i) { var n = s.notices[i] || {}; c.setAttribute('data-manager-notice', n.id || '1'); if (n.until && C.ms(n.until) - Date.now() < 86400000) c.setAttribute('data-now', '1'); return c; });
    // The manager's clock and this computer's disagree (a site, 2026-12-09:
    // a manager 7 hours ahead for days, seen by nobody). Which one is wrong
    // the console cannot know; it says so, and what follows the manager's.
    // The clocks of the source machines tell it (clock-manager, above).
    var off = A.clockOff;
    if (off != null && Math.abs(off) >= CLOCK_NOTICE_MS && !out.some(function (c) { return c.getAttribute('data-manager-notice') === 'clock-manager'; })) {
      var c = U.callout('info', null, el('p', null, t(off > 0 ? 'notice.clockAhead' : 'notice.clockBehind', { off: C.duration(Math.abs(off) / 1000) })),
        { icon: 'info', cls: 'notice callout-sm', attrs: null });
      c.setAttribute('data-manager-notice', 'manager-clock');
      out.push(c);
    }
    return out;
  }
  var CLOCK_NOTICE_MS = 5 * 60 * 1000;
  function recordMissedNotice(s) {
    var rm = s && s.record_missed;
    if (AC.limited() || !rm) return null;
    var kinds = Object.keys(rm).filter(function (k) { return rm[k] && rm[k].machines > 0; });
    if (!kinds.length) return null;
    return U.callout('warn', t('rec.missed.title'), [
      el('ul', { class: 'small', 'data-record-missed': kinds.join(',') }, kinds.map(function (k) { return el('li', null, tn('rec.missed.kind', rm[k].machines, { kind: recKindName(k), n: rm[k].machines })); })),
      el('p', { class: 'small' }, el('strong', null, t('common.whatToDo')), ' ', t('rec.missed.todo'))], { icon: 'alert', cls: 'notice', actions: [U.linkButton(t('rec.missed.settings'), '#/settings?g=copy', { variant: 'secondary', size: 'sm' })] });
  }
  // unreadableNotice: records the manager could not read from its data
  // disk at its last start (GET /api/manager, round 7), for admins: the
  // manager runs with the rest; each record is named, with its sentence.
  function unreadableNotice() {
    if (AC.limited()) return null;
    if (!A.manager && !A.managerLoading && !(A.managerAt && Date.now() - A.managerAt < 60000)) {
      A.managerAt = Date.now();
      A.managerLoading = api('/api/manager').then(function (m) { A.manager = m; A.managerLoading = null; requestRender(); }, function () { A.managerLoading = null; });
    }
    var m = A.manager, list = (m && m.unreadable) || [];
    if (!list.length) return null;
    return U.callout('bad', tn('unread.title', list.length, { n: list.length }), [
      el('ul', { class: 'small', 'data-unreadable': String(list.length) }, list.slice(0, 10).map(function (x) { return el('li', { class: 'server-text' }, x); }), list.length > 10 ? el('li', { class: 'muted' }, t('fl.more', { n: list.length - 10 })) : null),
      el('p', { class: 'small' }, el('strong', null, t('common.whatToDo')), ' ', t('unread.todo'))], { icon: 'alert', cls: 'notice', actions: [diagLink({ where: 'unreadable' })] });
  }
  // oneAccount: the domain in which a Windows source and its new VM are one
  // computer account ('': hcimig cannot say whether it is in one). null:
  // nothing to say; a domain controller has words of its own.
  function oneAccount(it) {
    var d = C.domainOf(it.src);
    return d === 'none' || (((it.job || {}).guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller'; }) ? null : d;
  }
  // trustWords: a Windows that comes back after its new VM was the same
  // computer of its domain for more than a day may find the password of that
  // account changed (goback.go, domainTrust). null: nothing to say.
  function trustWords(it) {
    var d = oneAccount(it), lp = C.lastPass(it.job);
    var ran = lp && lp.start ? (Date.now() - C.ms(lp.start)) / 1000 - (lp.seconds || 0) : 0;
    if (d === null || ran < 86400) return null;
    return t(d ? 'back.trust.in' : 'back.trust.if', { ago: C.duration(ran), domain: d }) + ' ' + t('back.trust.do', { domain: d || 'DOMAIN' });
  }
  // backSourceKey: what going back does to the source, or leaves to a person.
  function backSourceKey(it) {
    var after = C.backAfter(it.job, it.src);
    return 'back.ask.l2.' + after + (/^(shutdown|disconnect)$/.test(after) && C.backByHand(it.src) ? '.hand' : '');
  }
  // backLicence: the old platform's licence is over, so the source may not start again (manager/licences.go).
  function backLicence(j) {
    var e = j.licence_ends;
    return e && C.ms(e.at) <= Date.now() && C.backAfter(j) === 'shutdown' ? [t('back.ask.licence', { at: C.day(e.at) })] : [];
  }
  // Going back after a cutover: hcimig does none of it (it would change
  // production systems; a person decides), so the page says the steps, in
  // order, for what this cutover did to this source.
  function goBackFold(it) {
    var j = it.job;
    if (!j || j.state !== 'done') return null;
    var after = C.backAfter(j, it.src), plat = ((it.src || {}).machine || {}).platform || (it.src || {}).platform || (j.origin || {}).platform || '';
    var os = String(((it.src || {}).machine || {}).os || (it.src || {}).os || '');
    var kind = plat === 'vmware' || plat === 'vsphere' ? 'vmware' : plat === 'hyperv' ? 'hyperv' : /windows/i.test(os) ? 'windows' : 'linux';
    var src = after === 'disconnect' ? t('back.disc.' + kind) : t('back.' + after);
    var where = j.target && j.target.pool ? t('back.onScp') : t('back.onDest', { dest: j.destination || '' });
    // Where the manager can do the first two steps on a person's order.
    var can = C.canGoBack(A.S, j, it.src) && AC.canAct();
    return fold('back-' + j.id, t('back.title'), el('div', { class: 'stack', 'data-go-back': after, 'data-go-back-kind': after === 'disconnect' ? kind : null },
      el('p', { class: 'small muted' }, t(can ? 'back.introDo' : 'back.intro')),
      can ? el('div', { class: 'row' }, button(t('back.act') + '…', { variant: 'secondary', size: 'sm', danger: true, key: 'go-back-' + j.id, onClick: function () { return perform(it, { id: 'go-back' }); } })) : null,
      el('ol', { class: 'small net-steps' },
        el('li', null, t('back.s1', { where: where })),
        el('li', { 'data-go-back-source': '1' }, [t('back.was.' + after), src, trustWords(it)].filter(Boolean).join(' ')),
        el('li', null, t('back.s3')),
        el('li', null, t(can ? 'back.s4can' : 'back.s4')))), 'fold-quiet');
  }
  // The new VMs' key (credentials.go): which generation, since when, when it
  // renews by itself; an admin renews it at once, e.g. after someone copied
  // a boot image off a datastore. The key itself is never on a page.
  function newVMKeyPart(m) {
    var k = m.new_vm_key;
    if (!k || !AC.isAdmin()) return null;
    var res = A.keyRenewed;
    var renew = function () {
      var F = { now: false };
      return U.dialog({ title: t('mgr.key.askTitle'), intro: t('mgr.key.askIntro'), icon: 'key', confirm: t('mgr.key.do'),
        lines: [t('mgr.key.l1'), t('mgr.key.l2'), t('mgr.key.l3')],
        body: U.checkbox(F, 'now', t('mgr.key.now'), t('mgr.key.nowHint'), { key: 'key-renew-now' }) }).then(function (ok) {
        if (!ok) return;
        return api('/api/enroll/renew' + (F.now ? '?upload=now' : ''), { method: 'POST' }).then(function (r) {
          A.keyRenewed = r; A.manager = null; U.toast(t('mgr.key.done', { gen: r.gen }), 'ok'); render();
        }, function (e) { failToast(e, 'err.action'); });
      });
    };
    // Nobody needs it until a boot image may have been copied off a datastore.
    return el('div', { class: 'mgr-key', 'data-new-vm-key': String(k.gen) }, fold('mgr-key', t('mgr.key.title'), [
      el('p', { class: 'small' }, t('mgr.key.line', { gen: k.gen, made: planTime(Date.parse(k.created)), renews: planTime(Date.parse(k.renews)) })),
      el('p', { class: 'small muted' }, t('mgr.key.what')),
      res && res.gen === k.gen && (res.destinations || []).length ? el('ul', { class: 'plain-list small', 'data-key-renewed': String(res.gen) }, res.destinations.map(function (d) {
        return el('li', { class: 'plain-row', 'data-key-dest': d.destination }, el('span', { class: 'grow server-text' }, d.destination), el('span', { class: 'muted' }, t('mgr.key.done.' + (d.done === 'uploading' || d.done === 'manual' ? d.done : 'next-vm'))));
      })) : null,
      el('div', { class: 'row' }, button(t('mgr.key.renew'), { variant: 'secondary', size: 'sm', icon: 'key', key: 'key-renew', onClick: renew }))], 'fold-quiet'));
  }
  // This manager (docs A): its name, its id, the boot images it uploaded.
  function managerCard() {
    if (!A.manager && !A.managerLoading) {
      A.managerLoading = api('/api/manager').then(function (m) { A.manager = m; A.managerLoading = null; render(); }, function () { A.managerLoading = null; });
    }
    var m = A.manager;
    if (!m) return el('div', { class: 'card' }, U.skeleton(2, t('load.manager')));
    var f = A.forms.mgr || (A.forms.mgr = { name: m.name || '' });
    var save = button(t('mgr.save'), { variant: 'secondary', size: 'sm', key: 'mgr-save', onClick: function () {
      return api('/api/manager', { method: 'POST', body: { name: f.name.trim() } }).then(function (r) { A.manager = r; A.forms.mgr = null; U.toast(t('mgr.saved', { name: r.display_name }), 'ok'); render(); }, function (e) { failToast(e, 'err.action'); });
    } });
    var imgs = (m.images || []);
    return el('div', { class: 'card mgr-card', 'data-manager': m.id, 'data-form': 'mgr' },
      el('h3', { class: 'card-title' }, m.display_name, ' ', el('span', { class: 'muted small mono', 'data-manager-id': m.id }, t('mgr.id', { id: m.id }))),
      el('p', { class: 'muted small' }, t('mgr.intro')),
      U.field(t('mgr.name'), el('div', { class: 'row' }, U.input(f, 'name', { key: 'mgr-name', placeholder: m.display_name, onEnter: function () { save.click(); } }), save), { hint: t('mgr.nameHint') }),
      newVMKeyPart(m),
      imgs.length ? fold('mgr-images', tn('mgr.images', imgs.length, { n: imgs.length }), [el('p', { class: 'muted small' }, m.image_delete ? t('mgr.imagesNote', { mark: t('mgr.img.removable') }) : ''),
        el('ul', { class: 'plain-list small' }, imgs.map(function (x) {
          return el('li', { class: 'plain-row', 'data-image': x.name }, el('span', { class: 'grow mono' }, x.name), el('span', { class: 'muted' }, [x.destination, x.datastore].filter(Boolean).join(' · ')),
            U.badge(x.current ? 'ok' : x.removable ? 'warn' : 'neutral', t(x.current ? 'mgr.img.current' : x.removable ? 'mgr.img.removable' : 'mgr.img.kept')));
        }))], 'fold-quiet') : null);
  }
  // Other sites: the WAN switch and its state, the join codes, collectors.
  function sitesCards() {
    var out = [];
    var card = el('section', { class: 'card set-card', 'data-wan': '1', 'aria-labelledby': 'wan-title' }, el('h3', { class: 'sr-only', id: 'wan-title' }, t('wan.title')));
    out.push(card);
    if (!A.wan) {
      card.appendChild(A.wanErr ? U.problem(t('wan.loadErr'), A.wanErr.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.wanErr = null; return loadWan(); } }), diagLink({ where: 'wan' })]) : U.skeleton(1, t('load.wan')));
      out.push(updatesCard());
      return out;
    }
    var W = A.wan, F = A.forms.wan || (A.forms.wan = wanForm(W));
    var save = function () {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      var allow = String(F.allow || '').split(/[\s,;]+/).filter(Boolean);
      var addr = String(F.public_address || '').trim();
      if (F.enabled && !addr) { F.error = t('wan.addressNeeded'); render(); return Promise.resolve(); }
      F.error = '';
      return api('/api/wan', { method: 'POST', body: { enabled: !!F.enabled, public_address: addr, allow: allow, new_vms: !!F.new_vms } }).then(function (w) {
        A.wan = w; A.forms.wan = wanForm(w); A.wanCodes = {}; A.wanCodeErr = {};
        U.toast(t(w.enabled ? (w.running ? 'wan.saved.on' : 'wan.saved.problem') : 'wan.saved.off'), w.enabled && !w.running ? 'bad' : 'ok');
        return load();
      }, function (e) { F.error = e.message; render(); });
    };
    // The address fields matter only when the switch is on (their values
    // stay in the form either way); the switch is saved with the button.
    var changed = !!F.enabled !== !!W.enabled;
    card.appendChild(el('form', { class: 'stack set-switches', 'data-form': 'wan', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      U.checkbox(F, 'enabled', t('wan.switch'), t('wan.switchHint'), { onChange: function () { render(); } }),
      F.enabled ? el('div', { class: 'field-row set-wan-fields' },
        U.field(t('wan.address'), U.input(F, 'public_address', { placeholder: 'mgr.example.com:443', key: 'wan-addr' }), { hint: [t('wan.addressHint'), W.own_address ? ' ' + t('wan.addressOwn', { own: W.own_address }) : '', sharedAddr(F.public_address) ? ' ' + t('wan.addressShared') : ''].join(''), error: F.error || null }),
        U.field(t('wan.allow'), U.input(F, 'allow', { placeholder: '203.0.113.0/24, 198.51.100.7', key: 'wan-allow' }), { hint: t('wan.allowHint'), optional: true }))
        : (F.error ? el('p', { class: 'field-error', role: 'alert' }, icon('alert'), F.error) : null),
      // Needed by few (a provider whose tenants' networks cannot reach the
      // manager's own address): last in the form, off by default.
      F.enabled ? U.checkbox(F, 'new_vms', t('wan.newVMs'), t('wan.newVMsHint')) : null,
      el('div', { class: 'row' }, button(t('act.save'), { variant: changed || F.enabled ? 'primary' : 'secondary', key: 'wan-save', onClick: save }))));
    if (W.enabled) card.appendChild(wanStatus(W));
    out.push(wanCodes(W));
    out.push(updatesCard());
    return out;
  }
  // An address of 100.64.0.0/10: many internet lines have one that they share with others.
  function sharedAddr(a) { return /^100\.(6[4-9]|[7-9]\d|1[01]\d|12[0-7])\./.test(String(a || '').trim()); }
  // With WAN on, three things in order, each with its state: the port on
  // this manager, the one firewall rule, a remote machine connecting.
  function wanStatus(W) {
    var r = W.rule, remote = W.remote_nodes || [];
    var step = function (tone, ic, body, key) {
      return el('li', { class: 'wan-step tone-' + tone, 'data-wan-step': key }, el('span', { class: 'wan-step-dot', 'aria-hidden': 'true' }, icon(ic)), el('div', { class: 'wan-step-body' }, body));
    };
    var running = el('p', { 'data-wan-running': W.running ? 'yes' : 'no' }, W.running ? U.badge('ok', t('wan.running')) : U.badge('bad', t('wan.notRunning')),
      ' ', W.running ? t('wan.listening', { listen: W.listen || '' }) : el('span', { class: 'server-text' }, W.error || ''));
    // The address is this manager's own: nobody forwards there, and only the port it listens on leads to it.
    var amiss = r && r.own && r.external_port !== r.internal_port;
    var rule = amiss ? el('p', { class: 'warn-text', 'data-wan-port': '1' }, t('wan.rulePort', { host: r.external_host, eport: r.external_port, iport: r.internal_port }))
      : r && r.external_host ? [el('p', { class: 'wan-step-title' }, t(W.connected ? 'wan.ruleIs' : 'wan.ruleTitle')),
      el('p', { class: 'wan-rule', 'data-wan-rule': '1' }, el('strong', null, t(r.own ? 'wan.ruleOwn' : 'wan.rule', { eport: r.external_port, ehost: r.external_host, ihost: r.internal_host, iport: r.internal_port }))),
      el('p', { class: 'small muted' }, t('wan.ruleNote'))] : el('p', { class: 'warn-text' }, t('wan.noAddress'));
    var conn = [el('p', { 'data-wan-connected': W.connected ? 'yes' : 'no' }, W.connected ? U.badge('ok', t('wan.connected')) : U.badge('neutral', t('wan.notYet')),
      ' ', W.connected ? t('wan.lastRemote', { ago: C.ago(W.last_remote, Date.now()) }) : t('wan.notYetText'))];
    if (W.moved) conn.push(HS.movedBox(W.moved, 'public'));
    // Those that went silent are in sight; the others behind their count, when they are more than a few.
    var nodeRows = function (list, which) {
      return list.length ? el('ul', { class: 'plain-list wan-nodes', 'data-wan-nodes': which }, list.map(function (n) {
        return el('li', { class: 'plain-row' }, el('span', { class: 'row' }, icon('server'), el('strong', null, n.name)), el('span', { class: 'muted small' }, [n.remote, C.ago(n.last_seen, Date.now())].filter(Boolean).join(' · ')),
          U.badge(n.online ? 'ok' : 'neutral', n.online ? t('common.online') : t('common.offline')));
      })) : null;
    };
    var silent = remote.filter(function (n) { return !n.online; }), up = remote.filter(function (n) { return n.online; });
    if (silent.length) conn.push(nodeRows(silent, 'silent'));
    if (up.length) conn.push(up.length > 5 ? fold('wan-online', tn('wan.onlineN', up.length, { n: up.length }), [nodeRows(up, 'online')], 'fold-quiet') : nodeRows(up, 'online'));
    return el('ol', { class: 'wan-steps', 'data-wan-status': '1' },
      step(W.running ? 'ok' : 'bad', W.running ? 'check' : 'alert', running, 'port'),
      step(!r || !r.external_host || amiss ? 'warn' : W.connected ? 'ok' : 'info', W.connected && !amiss ? 'check' : 'globe', rule, 'rule'),
      step(W.connected ? 'ok' : 'neutral', W.connected ? 'check' : 'clock', conn, 'remote'));
  }
  function wanCodes(W) {
    var codes = W.codes || [];
    var sec = el('section', { class: 'card set-card', 'data-wan-codes': '1', 'aria-labelledby': 'codes-title' },
      el('div', null, el('h3', { class: 'card-title', id: 'codes-title' }, t('wan.codes')), el('p', { class: 'small muted' }, t('wan.codesIntro'))));
    if (!codes.length) { sec.appendChild(el('p', { class: 'quiet-line set-none' }, icon('key'), t('wan.noCodes'))); return sec; }
    var tone = { active: 'ok', used: 'neutral', expired: 'neutral', revoked: 'bad' };
    // Codes that can still be used stay in sight; the ones that cannot
    // (used, expired, revoked) are one line that opens: they were as
    // loud as the live ones.
    var live = codes.filter(function (c) { return (c.state || 'active') === 'active'; }), past = codes.filter(function (c) { return (c.state || 'active') !== 'active'; });
    var rowOf = function (c) {
      var used = (c.used_by || []).map(function (u) { return u.name + (u.remote ? ' (' + u.remote + ')' : ''); }).join(', ');
      return el('li', { class: 'code-row is-' + (c.state || 'active'), 'data-code': c.id },
        tileIcon(c.state === 'active' ? 'key' : c.state === 'revoked' ? 'x' : 'check', tone[c.state] === 'ok' ? 'ok' : tone[c.state] === 'bad' ? 'bad' : 'neutral', 'code-icon'),
        el('div', { class: 'grow code-text' }, el('strong', null, t('wan.for.' + (c.for || 'other'))), c.note ? ' · ' + c.note : '',
          el('div', { class: 'muted small' }, [t('wan.codeUses', { uses: c.uses || 0, max: c.max_uses || 1 }), c.state === 'active' ? t('wan.codeExpires', { time: C.when(c.expires, Date.now()) }) : '',
            used ? t('wan.usedBy', { names: used }) : '', c.rejoin ? t('wan.rejoin') : ''].filter(Boolean).join(' · '))),
        U.badge(tone[c.state] || 'neutral', t('wan.state.' + (c.state || 'active'))),
        c.state === 'active' ? button(t('wan.revoke'), { variant: 'quiet-danger', size: 'sm', key: 'code-revoke-' + c.id, onClick: function () {
          return api('/api/wan/codes/' + enc(c.id), { method: 'DELETE' }).then(function () { U.toast(t('wan.revoked'), 'ok'); return loadWan(); }, function (e) { failToast(e, 'err.action'); });
        } }) : null);
    };
    if (live.length) sec.appendChild(el('ul', { class: 'code-list', 'data-codes': 'live' }, live.map(rowOf)));
    else sec.appendChild(el('p', { class: 'quiet-line set-none', 'data-codes': 'none-live' }, icon('key'), t('wan.noLive')));
    if (past.length) sec.appendChild(fold('wan-codes-past', tn('wan.pastCodes', past.length, { n: past.length }), el('ul', { class: 'code-list', 'data-codes': 'past' }, past.map(rowOf)), 'fold-quiet'));
    return sec;
  }

  function isoLink(label, href, variant, file) {
    if (A.demo) return button(label, { variant: variant || 'secondary', icon: 'download', onClick: function () { U.toast(t('demo.noDownload'), 'info'); } });
    return U.linkButton(label, href, { variant: variant || 'secondary', icon: 'download', download: file || 'hcimig-site.iso' });
  }
  // The image for powered-off source machines: it starts as SOURCE by itself.
  function sourceIsoHref(f) {
    var q = [['ip', f.ip], ['gw', f.gw], ['dns', f.dns], ['nic', f.nic], ['vlan', f.vlan], ['bond', f.bond], ['bond_mode', String(f.bond || '').trim() ? f.bond_mode : '']].filter(function (x) { return String(x[1] || '').trim(); }).map(function (x) { return x[0] + '=' + enc(String(x[1]).trim()); });
    return '/dl/site.iso?mode=source' + (q.length ? '&' + q.join('&') : '');
  }
  function isoPanel() {
    var f = A.forms.iso || (A.forms.iso = { ip: '', gw: '', dns: '', nic: '', vlan: '', bond: '', bond_mode: 'lacp', open: false });
    var href = sourceIsoHref(f);
    return el('div', { 'data-form': 'iso', class: 'stack-lg' },
      addSteps(
        addStep(t('add.iso.s1'), [el('p', { class: 'muted' }, t('add.iso.s1text')), el('div', { class: 'row add-iso-get' }, isoLink(t('iso.downloadSource'), href, 'primary', 'hcimig-source.iso')),
          el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.open ? 'true' : 'false', 'aria-controls': 'iso-static', on: { click: function () { f.open = !f.open; render(); } } }, icon('next', 'disclosure-icon'), t('iso.static')),
          el('div', { id: 'iso-static', hidden: !f.open, class: 'advanced' },
            el('p', { class: 'field-hint' }, t('iso.staticHint')),
            el('div', { class: 'field-row' },
              U.field(t('iso.ip'), U.input(f, 'ip', { placeholder: '10.0.0.50/24', onInput: function () { refreshIsoHref(); } })),
              U.field(t('iso.gw'), U.input(f, 'gw', { placeholder: '10.0.0.1', onInput: function () { refreshIsoHref(); } })),
              U.field(t('iso.dns'), U.input(f, 'dns', { placeholder: '10.0.0.2', onInput: function () { refreshIsoHref(); } }), { optional: true })),
            // A server's port is often a tagged VLAN or a port-channel
            // (docs/hardware.md section 5). The manager checks the values
            // when the image is asked for.
            el('p', { class: 'field-hint' }, t('iso.trunkHint')),
            el('div', { class: 'field-row', 'data-iso-trunk': '1' },
              U.field(t('iso.vlan'), U.input(f, 'vlan', { placeholder: '20', inputmode: 'numeric', onInput: function () { refreshIsoHref(); } }), { optional: true }),
              U.field(t('iso.bond'), U.input(f, 'bond', { placeholder: 'eno1,eno2', onInput: function () { refreshIsoHref(); } }), { optional: true }),
              U.field(t('iso.bondMode'), U.select(f, 'bond_mode', [['lacp', t('iso.bondMode.lacp')], ['backup', t('iso.bondMode.backup')]], { key: 'iso-bond-mode', onChange: function () { refreshIsoHref(); } })),
              U.field(t('iso.nic'), U.input(f, 'nic', { placeholder: 'eno1', onInput: function () { refreshIsoHref(); } }), { optional: true })),
            el('p', { class: 'warn-text small', 'data-iso-bad': '1', role: 'status', hidden: !isoNetProblem(f) }, isoNetProblem(f) ? t(isoNetProblem(f)) : ''))], { main: true }),
        addStep(t('add.iso.s2'), [el('p', { class: 'muted' }, t('add.iso.s2text')), el('p', { class: 'muted' }, t('add.iso.s2bde'))]),
        addStep(t('add.iso.s3'), [el('p', { class: 'muted' }, t('add.iso.s3text')), addWatching()])),
      addSecret());
  }
  // What the manager would refuse (bootimage.go: checkImageNet), said
  // beside the fields before the download is asked for.
  function isoNetProblem(f) {
    var v = String(f.vlan || '').trim(), b = String(f.bond || '').trim();
    if (v && (!/^[0-9]+$/.test(v) || +v < 1 || +v > 4094)) return 'iso.bad.vlan';
    if (b && b.split(/[,\s]+/).filter(Boolean).length < 2 && !/[*?]/.test(b)) return 'iso.bad.bond';
    return '';
  }
  function refreshIsoHref() {
    var f = A.forms.iso;
    var bad = A.mainEl.querySelector('[data-iso-bad]'), why = isoNetProblem(f);
    if (bad) { bad.textContent = why ? t(why) : ''; bad.hidden = !why; }
    var a = A.mainEl.querySelector('a[download]');
    if (a) a.setAttribute('href', sourceIsoHref(f));
  }

  // Connection kinds that are signed in to and whose VMs are picked from a
  // list. Hyper-V hosts are not signed in to: they report in by themselves.
  var KINDS = {
    vsphere: { form: 'vs', intro: 'vs.intro', signin: 'vs.signin', another: 'vs.another', addressPh: 'vs.addressPh', userPh: 'vs.userPh', signedIn: 'vs.signedIn', cli: 'vmware', cliText: 'vs.cliText', childTodo: 'vs.childTodo', listTodo: 'vs.listTodo', listNote: 'vs.snapNote', hasSnap: 'vs.hasSnap' },
    nutanix: { form: 'nx', intro: 'nx.intro', signin: 'nx.signin', another: 'nx.another', addressPh: 'nx.addressPh', userPh: 'nx.userPh', signedIn: 'nx.signedIn', cli: 'nutanix', cliText: 'nx.cliText', childTodo: 'nx.childTodo', listTodo: 'nx.listTodo', listNote: 'nx.listNote', hasSnap: 'nx.hasSnap' },
    hyperv: { form: 'hv', childTodo: 'hv.childTodo', listTodo: 'hv.listTodo', listNote: 'hv.listNote', hasSnap: 'hv.hasCheckpoints' },
    // An HCI read as a source (hcisrc.js): the same sign-in as a destination.
    // An SCP read as a source: the sign-in is the one made under Destinations.
    scp: { form: 'ss', another: 'ss.another', childTodo: 'ss.childTodo', listTodo: 'ss.listTodo', listNote: 'ss.listNote', hasSnap: 'vs.hasSnap' },
    hci: { form: 'hs', intro: 'hs.intro', signin: 'hs.signin', another: 'hs.another', addressPh: 'hs.addressPh', userPh: 'hs.userPh', signedIn: 'hs.signedIn', childTodo: 'hs.childTodo', listTodo: 'hs.listTodo', listNote: 'hs.listNote', hasSnap: 'vs.hasSnap' }
  };
  function hsCtx() { return { api: api, load: load, failToast: failToast, isOffline: isOffline, forms: A.forms, sourceById: A.M.sourceById }; }
  function kindOf(c) { return KINDS[c.kind] || KINDS.vsphere; }
  // connTabs: with servers already added, one tab each and a last one to add
  // another, so the page shows one thing at a time instead of a long scroll.
  // Returns the chosen connection (null: the "add" tab) and the tab strip
  // (null when nothing is added yet).
  function connNeedsLook(c) {
    if (cannotNow(c)) return true;
    return !!c.check && HC.check.stateOf(c.check) === 'blocked';
  }
  function connTabs(f, cs, addLabel) {
    if (!cs.length) return { sel: null, node: null };
    var V = A.forms.vms, names = cs.map(function (c) { return c.name; }), tab = f.tab;
    // A link from elsewhere (?conn=name) chooses it.
    var asked = A.route && A.route.q && A.route.q.conn;
    if (asked && names.indexOf(asked) >= 0 && f.asked !== asked) { tab = f.tab = asked; f.asked = asked; }
    if (tab !== '+' && names.indexOf(tab) < 0) tab = V && names.indexOf(V.conn) >= 0 ? V.conn : names[0];
    var pick = function (v) { return function () { f.tab = v; render(); }; };
    // One searchable list of the connections, the ones that need a look
    // first; with hundreds it scrolls inside its box.
    var q = String(f.connQ || '').trim().toLowerCase();
    var shown = cs.filter(function (c) { return !q || (c.name + ' ' + (c.about || '')).toLowerCase().indexOf(q) >= 0; })
      .sort(function (a, b) { return (connNeedsLook(b) ? 1 : 0) - (connNeedsLook(a) ? 1 : 0) || C.compareNames(a.name, b.name); });
    var listBox = el('div', { class: 'conn-list', role: 'group', 'aria-label': t('conn.tabs'), 'data-conn-list': String(cs.length) });
    var drawList = function () {
      while (listBox.firstChild) listBox.removeChild(listBox.firstChild);
      shown.forEach(function (c) {
        var added = c.sources ? c.sources.filter(function (x) { return x.running || x.added; }).length : c.source_count || 0;
        listBox.appendChild(el('button', { type: 'button', class: 'conn-item', 'aria-pressed': tab === c.name ? 'true' : 'false', 'data-conn-tab': c.name, key: 'ctab-' + c.name, on: { click: pick(c.name) } },
          el('span', { class: 'conn-dot ' + (connNeedsLook(c) ? 'is-warn' : 'is-ok'), 'aria-hidden': 'true' }),
          el('span', { class: 'conn-item-name' }, c.name),
          el('span', { class: 'conn-item-about muted small' }, connNeedsLook(c) ? el('span', { class: 'warn-text' }, t(c.kind === 'hyperv' ? 'common.offline' : 'conn.needsSignin')) : String(c.about || '').replace(/ build-\d+$/, '')),
          added ? el('span', { class: 'conn-item-n small' }, tn('conn.added', added, { n: added })) : null));
      });
      if (!shown.length) listBox.appendChild(el('p', { class: 'quiet-line small' }, t('conn.noneMatch')));
    };
    drawList();
    var search = U.input(f, 'connQ', { type: 'search', placeholder: t('conn.searchPh'), key: 'conn-q', onInput: function () {
      q = String(f.connQ || '').trim().toLowerCase();
      shown = cs.filter(function (c) { return !q || (c.name + ' ' + (c.about || '')).toLowerCase().indexOf(q) >= 0; })
        .sort(function (a, b) { return (connNeedsLook(b) ? 1 : 0) - (connNeedsLook(a) ? 1 : 0) || C.compareNames(a.name, b.name); });
      drawList();
    } });
    search.setAttribute('aria-label', t('conn.search'));
    var look = cs.filter(connNeedsLook).length;
    var head = el('div', { class: 'conn-picker-head' },
      el('div', { class: 'search conn-search' }, icon('search'), search),
      el('span', { class: 'muted small conn-picker-n' }, tn('conn.count', cs.length, { n: cs.length }), look ? [' · ', el('span', { class: 'warn-text' }, tn('conn.lookN', look, { n: look }))] : null),
      el('button', { type: 'button', class: 'btn btn-secondary btn-sm conn-add', 'aria-pressed': tab === '+' ? 'true' : 'false', 'data-conn-tab': '+', key: 'ctab-add', on: { click: pick('+') } }, icon('plus'), el('span', null, addLabel)));
    return { sel: tab === '+' ? null : cs[names.indexOf(tab)], node: el('div', { class: 'conn-picker' }, head, listBox) };
  }
  // secondName asks for the name of a second connection to an address that is there
  // already: at a provider each customer may have a user of its own on one vCenter. was:
  // the user of the first; "" when this account does not see that one. Resolves to the
  // name, or null.
  function secondName(name, was, user) {
    var h = { v: name + ' (' + user.replace(/^.*\\/, '').replace(/@.*$/, '') + ')' };
    return U.dialog({ title: t('second.title', { name: name }), icon: 'lock', confirm: t('second.do'),
      lines: was ? [t('second.l1', { was: was, user: user }), t('second.l2', { user: user })] : [t('second.taken', { user: user })],
      body: U.field(t('second.name'), U.input(h, 'v', { key: 'second-name' })),
      validate: function () { return h.v.trim() ? '' : t('second.empty'); } }).then(function (ok) { return ok ? h.v.trim() : null; });
  }
  function signinPanel(kind) {
    var K = KINDS[kind], fk = K.form;
    var cs = (A.S.connections || []).filter(function (c) { return c.kind === kind; });
    var f = A.forms[fk] || (A.forms[fk] = { url: '', user: '', unavailable: '' });
    var tabs = connTabs(f, cs, t(K.another));
    if (tabs.sel) { addStage = !connReady(tabs.sel) ? 2 : FL.inventoryStage(tabs.sel) === 'pick' ? 3 : 4; return el('div', { class: 'stack-lg' }, tabs.node, untestedNote(connPlatform(kind)), vsConnection(tabs.sel)); }
    var sec = A.secret, pwKey = fk + 'New';
    var signin = function () {
      var pw = sec[pwKey] || '';
      if (!String(f.url).trim() || !String(f.user).trim() || !pw) { U.toast(t('login.missing'), 'bad'); return Promise.resolve(); }
      // The manager names a connection by its address, so the same address with another
      // user would be a new sign-in for the one that is there: its machines would then be
      // read by a user who may not see them.
      var url = f.url.trim(), user = f.user.trim(), name = url.replace(/^https?:\/\//, '');
      var there = cs.filter(function (c) { return c.name === name && c.user && c.user !== user; })[0];
      var done = function (r) {
        sec[pwKey] = ''; f.url = ''; f.user = ''; f.unavailable = ''; f.tab = r.name; signinOK(fk);
        U.toast(t(K.signedIn, { name: r.name }), 'ok');
        // A platform's VMs are read a page at a time by its inventory; the
        // whole list is never fetched here (HCI keeps its short list).
        return load().then(function () { return kind === 'hci' ? browseVMs(r.name) : null; });
      };
      var ask = function (n, was) { return secondName(n, was, user).then(function (as) { return as ? send(as) : null; }); };
      var send = function (as) { return api('/api/connections', { method: 'POST', body: { kind: kind, name: as, url: url, user: user, password: pw } }).then(done, function (e) {
        // The name is another account's, or one of a removed connection.
        if (e && e.status === 409) return ask(as || name, '');
        failed(e);
      }); };
      var failed = function (e) {
        sec[pwKey] = '';
        // This build has no backend for the platform yet: say so calmly.
        if (e && (e.status === 501 || e.code === 'not_available')) { f.unavailable = e.message || ''; render(); return; }
        signinFail(fk, e);
      };
      return there ? ask(name, there.user) : send();
    };
    // The form on the left, what happens to a VM on the right.
    var form = el('form', { class: 'subcard add-form', 'data-form': fk, novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('div', { class: 'add-form-head' }, el('span', { class: 'add-form-icon', 'aria-hidden': 'true' }, icon('lock')), el('h3', { class: 'card-title' }, cs.length ? t(K.another) : t(K.signin))),
      signinProblem(fk),
      f.unavailable ? el('div', { 'data-unavailable': kind }, U.callout('info', t('conn.unavailable.title'), [el('p', null, t('conn.unavailable.text')), el('p', { class: 'server-text small' }, f.unavailable)])) : null,
      el('div', { class: 'field-row' },
        U.field(t('login.address'), U.input(f, 'url', { placeholder: t(K.addressPh), key: fk + '-url' })),
        U.field(t('login.user'), U.input(f, 'user', { placeholder: t(K.userPh), key: fk + '-user', autocomplete: 'off' }))),
      U.field(t('login.password'), U.input(sec, pwKey, { type: 'password', key: fk + '-pw', onEnter: function () { var b = findKey(A.mainEl, fk + '-go'); if (b) b.click(); } }), { hint: pwHint() }),
      el('div', { class: 'row' }, button(t('login.signin'), { variant: 'primary', size: 'lg', icon: 'arrow', key: fk + '-go', onClick: signin })));
    var aside = el('div', { class: 'add-aside' },
      el('p', { class: 'add-aside-text' }, icon('info'), el('span', null, t(K.intro))),
      untestedNote(connPlatform(kind)),
      A.enroll && A.enroll[K.cli] ? addFold('cli-' + kind, t('vs.cli'), [el('p', { class: 'muted small' }, t(K.cliText)), U.copyBox(A.enroll[K.cli])], true) : null);
    return el('div', { class: 'stack-lg' }, tabs.node, el('div', { class: 'add-signin' }, form, aside));
  }
  // Sangfor SCP: its sign-in (keys or a password, with its certificate) is
  // made once under Destinations and serves both directions, so this page
  // lists the SCPs that are there and sends the person there for a new one.
  function scpSourcePanel() {
    var cs = (A.S.connections || []).filter(function (c) { return c.kind === 'scp'; });
    var f = A.forms.ss || (A.forms.ss = {});
    var tabs = connTabs(f, cs, t('ss.another'));
    if (tabs.sel) { addStage = !connReady(tabs.sel) ? 2 : FL.inventoryStage(tabs.sel) === 'pick' ? 3 : 4; return el('div', { class: 'stack-lg' }, tabs.node, untestedNote('scp'), vsConnection(tabs.sel)); }
    return el('div', { class: 'stack-lg', 'data-scp-none': '1' }, tabs.node,
      el('div', { class: 'subcard add-how' }, el('div', { class: 'add-form-head' }, el('span', { class: 'add-form-icon', 'aria-hidden': 'true' }, icon('lock')), el('h3', { class: 'card-title' }, t(cs.length ? 'ss.another' : 'ss.none.title'))),
        el('p', null, t('ss.none.text')),
        el('div', { class: 'row' }, U.linkButton(t('ss.none.go'), '#/destinations/scp', { variant: 'primary', size: 'lg', icon: 'arrow' }))),
      untestedNote('scp'));
  }
  // A platform whose VMs can be listed now: the person is picking machines.
  function connReady(c) { return c.kind === 'hyperv' ? !!c.online : !!c.unlocked; }
  // Hyper-V: one command on the host, which then reports the VMs it sees.
  function hypervPanel() {
    var cs = (A.S.connections || []).filter(function (c) { return c.kind === 'hyperv'; });
    var tabs = connTabs(A.forms.hv || (A.forms.hv = {}), cs, t('hv.another'));
    if (tabs.sel) { addStage = !connReady(tabs.sel) ? 2 : FL.inventoryStage(tabs.sel) === 'pick' ? 3 : 4; return el('div', { class: 'stack-lg' }, tabs.node, untestedNote('hyperv'), vsConnection(tabs.sel)); }
    var out = el('div', { class: 'stack-lg' }, tabs.node, el('p', { class: 'add-aside-text' }, icon('info'), el('span', null, t('hv.intro'))), untestedNote('hyperv'));
    // Until a host reports in, a calm line that says the page is listening:
    // from the moment there is a command to run.
    var waiting = function () { return cs.length ? addWatching('hyperv') : el('div', { class: 'add-radar', role: 'status', 'data-hv-waiting': '1' }, el('span', { class: 'add-radar-dot', 'aria-hidden': 'true' }), watchLine('hyperv', 'hv.waiting')); };
    var how = el('div', { class: 'subcard add-how', 'data-hv-command': '1' }, el('div', { class: 'add-form-head' }, el('span', { class: 'add-form-icon', 'aria-hidden': 'true' }, icon('terminal')), el('h3', { class: 'card-title' }, cs.length ? t('hv.another') : t('hv.add'))));
    if (!A.enroll) {
      how.appendChild(A.enrollErr ? U.problem(t('add.enrollErr'), A.enrollErr.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.enrollErr = null; render(); } }), diagLink({ where: 'enroll' })]) : U.skeleton(1, t('load.enroll')));
    } else {
      how.appendChild(commandSteps('hyperv', t('hv.s1'), t('hv.label'), function () {
        return addStep(t('hv.s3'), [el('p', { class: 'muted' }, t('hv.s3text')), el('p', { class: 'muted small' }, t('hv.keepOpen')), waiting()]);
      }));
      if (addSecret()) how.appendChild(addSecret());
    }
    out.appendChild(how);
    return out;
  }
  // ------------------------------------------------ connection checks
  // The manager checks a connection when it is signed in to (and an HCI
  // destination when it is saved) by itself; this shows the result in
  // place, offers "Check again" and the optional deep check.
  function checkKey(name, isDest) { return (isDest ? 'd:' : 'c:') + name; }
  function checkPath(name, isDest) { return (isDest ? '/api/destinations/' : '/api/connections/') + enc(name) + '/check'; }
  function runCheck(name, isDest, body) {
    if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
    return api(checkPath(name, isDest), { method: 'POST', body: body || {} }).then(function (r) {
      var rep = r && r.report;
      if (rep && A.checkDet) A.checkDet[checkKey(name, isDest)] = { report: rep, at: Date.now(), when: rep.when };
      if (rep) U.announce(t('check.done', { summary: HC.check.stateOf(rep) === 'ok' ? t('check.state.ok') : t('check.state.' + HC.check.stateOf(rep)) }));
      return load();
    }, function (e) { failToast(e, 'err.action'); });
  }
  // checkFor: dest is the destination (null for a connection).
  // checkLines: the shell (lean) has each check's verdict without its
  // lines; the lines of a check on screen are read by themselves (GET
  // .../check), kept 30 s and after a check is run.
  function checkLines(name, isDest, r) {
    if (!A.lean || !r || r.checks) return r;
    var key = checkKey(name, isDest), D = A.checkDet || (A.checkDet = {}), x = D[key];
    if (!x || (!x.loading && (x.when !== r.when || Date.now() - x.at > 30000))) {
      x = D[key] = Object.assign(x || {}, { loading: true });
      api(checkPath(name, isDest)).then(function (a) { x.report = a && a.report; }, function () {}).then(function () { x.loading = false; x.at = Date.now(); x.when = r.when; requestRender(); });
    }
    return x.report && x.report.when === r.when ? x.report : x.report ? Object.assign({}, r, { checks: x.report.checks }) : r;
  }
  // cannotNow: the platform cannot be reached now: its host does not report, its password is missing or was refused.
  function cannotNow(c) { return !!c && (c.kind === 'hyperv' ? !c.online : !c.unlocked || !!c.sign_in_refused || certStops(c)); }
  // certStops: its server shows another certificate than the one that is trusted, or none is trusted yet: nothing is sent
  // there until an admin accepts it (manager/certpin.go).
  function certStops(c) { return !!(c && (c.certificate_changed || c.certificate_unpinned)); }
  function checkFor(kind, name, r, checking, dest, about) {
    var isDest = !!dest, key = checkKey(name, isDest), s = A.forms.checks || (A.forms.checks = {});
    r = checkLines(name, isDest, r);
    var conn = (A.S.connections || []).filter(function (c) { return c.name === (isDest ? (dest.params || {}).connection : name); })[0], past = !checking && cannotNow(conn);
    var deep = null;
    // An SCP destination has its deep check when the manager has it (a
    // test VM made through SCP and deleted again).
    if (past) deep = null;
    else if (isDest && (dest.driver !== 'scp' || feat('scp.deep-check'))) deep = function () { return deepDest(dest); };
    else if (kind === 'vsphere') deep = function () { return deepVSphere(name); };
    return HC.check.panel(r, { key: key, kind: kind, about: about || '', checking: !!checking, open: s[key], now: Date.now(), actionsAlways: isDest, past: past, again: certStops(conn),
      onToggle: function (v) { s[key] = v; render(); }, onRecheck: function () { return runCheck(name, isDest); }, onDeep: deep });
  }
  function checkBadgeFor(name, r, checking, isDest) {
    var key = checkKey(name, isDest), s = A.forms.checks || (A.forms.checks = {});
    return HC.check.badge(r, checking, function () {
      s[key] = true; render();
      var b = findKey(A.mainEl, 'chk-toggle-' + key) || findKey(A.mainEl, 'chk-rest-' + key);
      if (b && b.focus) b.focus();
    });
  }
  // The deep check writes: it says exactly what it creates and removes
  // before anything happens.
  function deepDest(d) {
    var p = d.params || {};
    return U.dialog({ title: t('check.deep.title', { name: d.name }), intro: t('check.deep.intro'),
      lines: d.driver === 'scp' ? [t('check.deep.scp.l1', { pool: p.pool_name || p.pool || '—', datastore: p.storage_name || p.storage || t('vm.datastoreAuto'), network: p.network_name || p.network || '—' }), t('check.deep.scp.l2'), t('check.deep.scp.l3'), t('check.deep.hci.l4')]
        : [t('check.deep.hci.l1', { datastore: p.storage || t('vm.datastoreAuto'), network: p.network || '—' }), t('check.deep.hci.l2'), t('check.deep.hci.l3'), t('check.deep.hci.l4')],
      confirm: t('check.deep.run') }).then(function (ok) { return ok ? runCheck(d.name, true, { deep: true }) : null; });
  }
  function deepVSphere(name) {
    // A page of VMs that are on (any VM with a disk if none is).
    var page = function (x) { return api('/api/connections/' + enc(name) + '/vms?page=1&page_size=100' + x); };
    return page('&power=poweredOn').then(function (r) { return (r.vms || []).some(function (v) { return v.disks > 0; }) ? r : page(''); }).then(function (r) {
      var vms = (r.vms || []).filter(function (v) { return v.disks > 0; });
      if (!vms.length) { U.toast(t('check.deep.noVM'), 'bad'); return null; }
      var pick = { vm: (vms.filter(function (v) { return v.power === 'poweredOn'; })[0] || vms[0]).ref };
      var body = U.field(t('check.deep.vm'), U.select(pick, 'vm', vms.map(function (v) { return [v.ref, v.name + (v.power === 'poweredOn' ? ' · ' + t('check.deep.running') : '')]; }), { key: 'chk-deep-vm' }), { hint: t('check.deep.vmHint') });
      return U.dialog({ title: t('check.deep.title', { name: name }), intro: t('check.deep.intro'), body: body,
        lines: [t('check.deep.vs.l1'), t('check.deep.vs.l2'), t('check.deep.vs.l3')], confirm: t('check.deep.run') })
        .then(function (ok) { return ok ? runCheck(name, false, { deep: true, vm: pick.vm }) : null; });
    }, function (e) { failToast(e, 'err.action'); });
  }
  var CONN_ICON = { vsphere: 'stack', hyperv: 'server', nutanix: 'cloud', hci: 'hci', scp: 'scp' };
  // connFull: the lean shell lists a connection without its check lines and
  // sources; GET /api/connections/{name} (round 9) gives both, kept 30 s
  // and read again when its check changes.
  function connFull(c) {
    if (!A.lean || c.sources) return c;
    var D = A.connDet || (A.connDet = {}), x = D[c.name], when = c.check && c.check.when;
    if (!x || (!x.loading && (x.when !== when || Date.now() - x.at > 30000))) {
      x = D[c.name] = Object.assign(x || {}, { loading: true });
      api('/api/connections/' + enc(c.name)).then(function (r) { x.conn = r && r.name ? r : null; }, function () { x.conn = null; }).then(function () { x.loading = false; x.at = Date.now(); x.when = when; requestRender(); });
    }
    if (!x.conn) return c;
    var out = Object.assign({}, c, { sources: x.conn.sources || [] });
    if (x.conn.check && x.conn.check.checks && (!c.check || x.conn.check.when === c.check.when)) out.check = x.conn.check;
    return out;
  }
  // certBlock: the one certificate a connection trusts (round 10): its
  // fingerprint, quietly; loud when the server showed another one (nothing
  // is sent to it), with Accept for an admin.
  function fp(h) { h = String(h || '').toUpperCase().replace(/[^0-9A-F]/g, ''); return h.length > 16 ? h.slice(0, 8) + '…' + h.slice(-8) : h; }
  // refusedBlock: the platform refused the sign-in the manager holds (a
  // rotated password, a locked account). Says so with the platform's words
  // and opens the way to sign in again; the manager tries the old one only
  // once in a while by itself.
  function refusedBlock(c) {
    var r = c && c.sign_in_refused;
    if (!r) return null;
    var now = Date.now();
    var b = U.callout('warn', t('signin.refused.title', { name: c.name }), [
      el('p', null, t('signin.refused.text', { when: C.when(r.at, now) })),
      r.text ? el('p', { class: 'small server-text', 'data-refused-text': '1' }, r.text) : null,
      el('p', { class: 'small muted' }, t('signin.refused.hold', { when: C.when(r.retry_at, now) }))],
      { icon: 'lock', cls: 'callout-sm', actions: [c.kind === 'scp'
        ? U.linkButton(t('signin.refused.do'), signinHref(c), { variant: 'primary', size: 'sm', icon: 'lock', key: 'refused-signin-' + c.name })
        : button(t('signin.refused.do'), { variant: 'primary', size: 'sm', icon: 'lock', key: 'refused-signin-' + c.name, onClick: function () {
          A.forms.resign = { name: c.name, url: c.url || '', user: c.user || '' }; render();
        } })] });
    b.setAttribute('data-signin-refused', c.name);
    return b;
  }
  function certBlock(c) {
    var ch = c.certificate_changed, pin = c.certificate, none = !!c.certificate_unpinned;
    if (none && !(ch && ch.sha256)) {
      // No certificate is trusted yet and the server's was not read yet
      // (it did not answer): its check reads it.
      var nb = U.callout('bad', t('cert.none.title'), [el('p', null, t('cert.none.unread', { name: c.name }))], { icon: 'alert', cls: 'callout-sm cert-changed' });
      nb.setAttribute('data-cert-none', c.name);
      return nb;
    }
    if (ch && ch.sha256) {
      var who = [ch.subject, ch.issuer ? t('cert.issuer', { issuer: ch.issuer }) : ''].filter(Boolean).join(' · ');
      var b = U.callout('bad', t(none ? 'cert.none.title' : 'cert.changed.title'), [
        el('p', null, t(none ? 'cert.none.text' : 'cert.changed.text', { name: c.name })),
        el('dl', { class: 'dl small cert-dl' },
          none ? null : el('dt', null, t('cert.was')), none ? null : el('dd', { class: 'mono' }, pin ? fp(pin.sha256) : '—'),
          el('dt', null, t('cert.now')), el('dd', null, el('span', { class: 'mono' }, fp(ch.sha256)), who ? el('span', { class: 'muted' }, ' · ' + who) : null)),
        none && !ch.ca ? null : el('p', { class: 'small' }, t(ch.ca ? 'cert.changed.ca' : 'cert.changed.noCa'))],
        { icon: 'alert', cls: 'callout-sm cert-changed', actions: AC.isAdmin() ? [button(t(none ? 'cert.none.accept' : 'cert.accept'), { variant: 'secondary', size: 'sm', key: 'cert-accept-' + c.name, onClick: function () {
          return U.dialog({ title: t('cert.accept.title', { name: c.name }), lines: [t('cert.accept.l1', { fp: fp(ch.sha256) }), t(none ? 'cert.none.l2' : 'cert.accept.l2')], confirm: t(none ? 'cert.none.accept' : 'cert.accept'), danger: true }).then(function (ok) {
            if (!ok) return;
            return api('/api/connections/' + enc(c.name) + '/certificate', { method: 'POST', body: { accept: ch.sha256 } })
              .then(function () { U.toast(t('cert.accepted', { name: c.name }), 'ok'); if (A.connDet) delete A.connDet[c.name]; return load(); }, function (e) { failToast(e, 'err.action'); });
          });
        } })] : null });
      b.setAttribute('data-cert-changed', ch.sha256);
      return b;
    }
    if (!pin || !pin.sha256) return null;
    return el('p', { class: 'small muted cert-line', 'data-cert': pin.by || '1', title: pin.sha256 }, t('cert.pinned', { fp: fp(pin.sha256) }),
      HC.hasText('cert.by.' + pin.by) ? ' · ' + t('cert.by.' + pin.by, { when: C.when(pin.at, Date.now()) }) : '');
  }
  // encryptedBox: the one choice about how the disks of a connection are read, where its
  // platform can give them without encryption (a Nutanix cluster, an SCP).
  function encryptedBox(c) {
    if (c.encrypted_only === undefined || !c.unlocked || !AC.isAdmin()) return null;
    var F = { on: !!c.encrypted_only };
    return el('div', { 'data-encrypted-only': F.on ? 'on' : 'off' }, U.checkbox(F, 'on', t('conn.enc'), t('conn.enc.hint.' + c.kind), { key: 'enc-' + c.name, onChange: function (v) {
      api('/api/connections/' + enc(c.name) + '/encrypted-only', { method: 'POST', body: { on: !!v } }).then(function () {
        U.toast(t(v ? 'conn.enc.on' : 'conn.enc.off', { name: c.name }), 'ok');
        if (A.connDet) delete A.connDet[c.name];
        return load();
      }, function (e) { failToast(e, 'err.action'); render(); });
    } }));
  }
  // signedAs: what the platform is, and who is signed in there: nobody where the password is gone or was refused.
  function signedAs(c) { return [c.about, c.unlocked && !c.sign_in_refused && !certStops(c) ? t('login.as', { user: c.user }) : ''].filter(Boolean).join(' · '); }
  function vsConnection(c) {
    c = connFull(c);
    var V = A.forms.vms, K = kindOf(c);
    var open = V && V.conn === c.name;
    var added = {};
    (c.sources || []).forEach(function (x) { if (x.running || x.added) added[x.vm] = true; });
    var hv = c.kind === 'hyperv';
    var state = hv ? U.badge(c.online ? 'ok' : 'bad', c.online ? t('common.online') : t('common.offline'))
      : c.unlocked && c.sign_in_refused ? U.badge('warn', t('login.refused')) : c.unlocked && certStops(c) ? U.badge('bad', t('login.cert'))
      : U.badge(c.unlocked ? 'ok' : 'warn', c.unlocked ? t('login.signedIn') : t('login.locked'));
    var sub = hv ? [c.about, c.host && (c.host.ips || []).length ? c.host.ips.join(', ') : ''].filter(Boolean).join(' · ')
      : signedAs(c);
    var card = el('div', { class: 'subcard add-conn' + (c.unlocked && !cannotNow(c) ? '' : ' tone-warn'), 'data-conn': c.name },
      el('div', { class: 'subcard-head' }, el('div', { class: 'add-conn-id' }, el('span', { class: 'add-conn-icon', 'aria-hidden': 'true' }, addIcon(CONN_ICON[c.kind] || 'server')),
        el('div', null, el('h3', { class: 'card-title' }, c.name), el('p', { class: 'muted small' }, sub))),
        el('div', { class: 'row', 'data-conn-badges': c.name }, untestedBadge(connPlatform(c.kind)), checkBadgeFor(c.name, c.check, c.checking, false))));
    var badges = card.querySelector('[data-conn-badges]');
    var cert = certBlock(c);
    var refused = refusedBlock(c), encBox = encryptedBox(c);
    // A connection with nothing wrong: its certificate, its checks and the
    // collector hint are a record, and the VM list is what the person came
    // for. They fold into one quiet line; anything that needs a look
    // (a check that failed or runs, a changed certificate, a refused
    // sign-in, a collector at work) keeps the card fully open.
    var colOpen = !!(A.forms.col && A.forms.col.conn === c.name);
    var calm = !hv && c.kind !== 'hci' && !cannotNow(c) && !refused && !!c.check
      && HC.check.stateOf(c.check, c.checking) === 'ok' && !(c.sources || []).some(function (x) { return x.error; });
    var foldCol = calm && hasCollector(c) && !c.collector && !colOpen;
    // "Ready" already says that it is signed in, or online: the second badge only when it says something else.
    var ready = !!c.check && HC.check.stateOf(c.check, c.checking) === 'ok' && !cannotNow(c);
    if (!ready && badges) badges.appendChild(state);
    if (calm) {
      var cn = HC.check.counts(c.check);
      card.appendChild(fold('conn-details-' + c.name, t('conn.details', { ok: cn.ok, n: cn.ran }),
        [cert, checkFor(c.kind, c.name, c.check, c.checking, null, c.about), encBox, foldCol ? collectorBlock(c) : null], 'fold-quiet conn-details', 'check'));
    } else {
      if (cert) card.appendChild(cert);
      if (refused) card.appendChild(refused);
      if (c.check || c.checking) card.appendChild(checkFor(c.kind, c.name, c.check, c.checking, null, c.about));
      if (encBox) card.appendChild(fold('conn-enc-' + c.name, t('conn.enc.fold'), [encBox], 'fold-quiet'));
    }
    (c.licence_ends || []).filter(function (x) { return C.ms(x.at) - Date.now() < 60 * 86400000; }).slice(0, 3).forEach(function (x) {
      card.appendChild(el('p', { class: 'plan-note tone-warn', 'data-conn-licence': x.name }, icon('clock'), el('span', null, FL.licenceTitle({ connection: c.name, at: x.at, hosts: x.hosts }))));
    });
    (c.sources || []).filter(function (x) { return x.error; }).forEach(function (x) {
      card.appendChild(U.problem(t('vs.childErr', { vm: x.name || x.vm }), x.error, cannotNow(c) ? null : t(K.childTodo)));
    });
    if (hv && !c.online) card.appendChild(el('p', { class: 'small' }, t('hv.offline', { name: c.name })));
    if (hv && c.host && c.host.update) card.appendChild(hostUpdateLine(c, c.host.update));
    if (hv && c.removing) {
      card.appendChild(el('div', { class: 'collector-line is-busy', role: 'status', 'data-hv-removing': c.name }, el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, t('hv.removing', { name: c.name }))));
      return card;
    }
    var scp = c.kind === 'scp';
    if (!c.unlocked && scp) {
      // Its sign-in (keys or a password) is the one under Destinations.
      card.appendChild(el('div', { class: 'row', 'data-scp-locked': c.name }, el('span', { class: 'grow' }, t('ss.locked', { name: c.name })), U.linkButton(t('login.signin'), signinHref(c), { variant: 'primary', size: 'sm', icon: 'arrow' })));
    } else if (!c.unlocked) {
      card.appendChild(unlockForm(c));
      if (c.collector) card.appendChild(collectorBlock(c));
    } else {
      if (hasCollector(c) && !foldCol) card.appendChild(collectorBlock(c));
      // The VM list is what the person came for: it opens by itself for the
      // server on show (one list at a time), without a button to find first.
      if (c.kind !== 'hci') {
        // A platform: its inventory (datacenter > cluster > host) and its
        // VMs a page at a time; a whole cluster is added with one set-up.
        // Nothing can be picked while its host does not report, or its sign-in was refused.
        var can = !cannotNow(c);
        if (can && FL.inventoryStage(c) === 'pick') card.appendChild(el('div', { class: 'vm-pick-head' },
          el('div', null, el('h3', { class: 'card-title', 'data-vm-pick': c.name }, t('vs.pickTitle')), el('p', { class: 'muted small' }, t('inv.hint')))));
        if (can) card.appendChild(FL.inventory(c));
        // An SCP is also a destination: it is removed there, not here.
        var rf = scp || hv ? null : resignForm(c);
        if (rf) card.appendChild(rf);
        var ct = TM.line(c.times);
        if (ct) card.appendChild(ct);
        card.appendChild(el('div', { class: 'row add-conn-foot' }, TM.way('source', c.name), scp ? el('a', { class: 'small', href: '#/destinations', 'data-scp-manage': c.name }, t('ss.manage')) : hv ? removeHostButton(c) : [resignButton(c), removeConnButton(c)]));
        return card;
      }
      var may = !cannotNow(c);
      if (!open && may) { browseVMs(c.name, true); V = A.forms.vms; open = true; }
      if (may) card.appendChild(el('div', { class: 'vm-pick-head' },
        el('div', null, el('h3', { class: 'card-title', 'data-vm-pick': c.name }, t('vs.pickTitle')), el('p', { class: 'muted small' }, t(c.kind === 'hci' ? 'vs.pickHintHci' : 'vs.pickHint'))),
        button(open ? t('vs.refresh') : t('vs.choose'), { variant: 'secondary', size: 'sm', icon: open ? 'refresh' : null, key: 'vs-browse-' + c.name, onClick: function () { return browseVMs(c.name); } })));
      if (open && may) card.appendChild(vmList(c, added));
      var rf2 = hv ? null : resignForm(c), ct2 = TM.line(c.times);
      if (rf2) card.appendChild(rf2);
      if (ct2) card.appendChild(ct2);
      card.appendChild(el('div', { class: 'row add-conn-foot' }, TM.way('source', c.name), hv ? removeHostButton(c) : [resignButton(c), removeConnButton(c)]));
    }
    var hs = c.kind === 'hci' ? HC.hcisrc.block(A.S, c, hsCtx()) : null;
    if (hs) card.appendChild(hs);
    return card;
  }
  // ----------------------------------------- collector at the VMware site
  // A small VM next to vSphere (or on a Nutanix cluster, through Prism)
  // that reads the VMs there, so a slow link carries only what changed.
  // One quiet line until someone wants one.
  function hasCollector(c) { return c.kind === 'vsphere' || c.kind === 'nutanix' || c.kind === 'scp'; }
  // ct: a text of the collector card in the words of the connection's
  // platform: the key with ".nx" for a Nutanix cluster (Prism, storage
  // container, cluster) or ".scp" for Sangfor SCP (resource pool, classic
  // network) when there is one, instead of vSphere, datastore, host.
  var collSuffix = { nutanix: '.nx', scp: '.scp' };
  function ct(c, key, vars) {
    var sfx = c && collSuffix[c.kind];
    return t(sfx && HC.hasText(key + sfx) ? key + sfx : key, vars);
  }
  // A collector on SCP has not run on a real platform yet (the one on a
  // Nutanix cluster has: a whole migration at a site, 2026-12-09).
  function collectorUntested(c) {
    if (!c || c.kind !== 'scp') return null;
    var b = U.badge('warn', t('untested.badge'));
    b.setAttribute('data-untested', 'scp-collector');
    return b;
  }
  // A node that starts readers for the manager: a collector at a VMware site
  // or the host agent on a Hyper-V host.
  function collectorOnline(name) {
    return (A.S.nodes || []).some(function (n) { return (n.kind === 'collector' || n.kind === 'hyperv-host') && n.name === name && n.online; });
  }
  // Whether the source reports. The reader of a finished machine was ended:
  // nothing is wrong with it. Nor with an HCI VM that was put back.
  function sourceStatus(n) {
    if (C.vmPutBack(n)) return el('span', { 'data-reader-ended': n.id }, U.badge('neutral', t('clean.hcisrc.state.restored')), ' ', t('src.putBackSay'));
    if (n.reader_ended) return el('span', { 'data-reader-ended': n.id }, U.badge('neutral', t('src.ended')), ' ', t('src.endedSay'));
    return el('span', null, U.badge(n.online ? 'ok' : 'bad', n.online ? t('common.online') : t('common.offline')), ' ', t('src.seen', { ago: C.ago(n.last_seen, Date.now()) }));
  }
  // The machine's clock against the manager's (clock_off_ms: positive, it
  // is behind), shown when it is 2 seconds or more off.
  function clockRow(n) {
    var ms = n.clock_off_ms || 0;
    if (Math.abs(ms) < 2000) return null;
    var s = Math.round(Math.abs(ms) / 1000), txt = C.duration(s < 120 ? s : Math.round(s / 60) * 60);
    // Words that wrap, not a badge: the sentence is long in both languages.
    return [t('src.clock'), el('span', { class: Math.abs(ms) >= 120000 ? 'warn-text' : '', 'data-clock-off': String(ms) }, t(ms > 0 ? 'src.clockBehind' : 'src.clockAhead', { off: txt }))];
  }
  function viaIsHyperv(name) {
    return (A.S.nodes || []).some(function (n) { return n.kind === 'hyperv-host' && n.name === name; }) ||
      (A.S.connections || []).some(function (c) { return c.kind === 'hyperv' && c.name === name; });
  }
  function collectorBlock(c) {
    var col = c.collector, F = A.forms.col;
    var up = col && col.update;
    if (F && F.conn === c.name && c.unlocked && (!col || (col.state === 'failed' && !col.vm_ref && !up))) return collectorForm(c, F);
    if (!col) {
      return el('div', { class: 'collector-hint', 'data-collector-hint': c.name }, icon('info'),
        el('span', { class: 'small' }, ct(c, 'coll.hint')),
        button(ct(c, 'coll.put'), { variant: 'outline', size: 'sm', key: 'col-open-' + c.name, onClick: function () { return openCollectorForm(c); } }));
    }
    if (up && up.state === 'failed' && col.pending) return el('div', { class: 'stack' }, collectorUpdating(c, col, up), collectorPending(c, col));
    if (up && (up.state === 'running' || up.state === 'failed')) return collectorUpdating(c, col, up);
    if (col.state === 'ready') {
      // The build it runs is named only when it is not the manager's, and no line about its update says so.
      var ver = col.online && (!up || col.pending) && col.version && col.manager_version && col.version !== col.manager_version ? el('span', { class: 'muted small', 'data-collector-version': col.version }, ct(c, 'coll.version', { version: col.version })) : null;
      var line = el('div', { class: 'collector-line', 'data-collector': col.name },
        U.badge(col.online ? 'ok' : 'bad', col.online ? t('common.online') : t('common.offline')),
        el('span', { class: 'grow' }, ct(c, col.online ? 'coll.reading' : 'coll.offline', { name: col.name }), ver ? ' ' : null, ver), collectorUntested(c),
        c.unlocked ? removeCollectorButton(c) : null);
      var pend = collectorPending(c, col);
      var where = collectorWhere(c, col);
      if (pend) return el('div', { class: 'stack' }, line, where, pend);
      return el('div', { class: 'stack' }, line, where, up ? collectorUpdateLine(c, col, up) : null);
    }
    if (col.state === 'failed') {
      return U.problem(ct(c, 'coll.failed', { name: col.name }), col.detail, ct(c, col.vm_ref ? 'coll.failedRemove' : 'coll.failedRetry'),
        c.unlocked ? [col.vm_ref ? removeCollectorButton(c) : button(ct(c, 'coll.retry'), { variant: 'secondary', size: 'sm', key: 'col-retry-' + c.name, onClick: function () { return openCollectorForm(c); } })] : null);
    }
    var label = col.state === 'removing' && col.step && HC.hasText('coll.step.' + col.step) ? ct(c, 'coll.step.' + col.step, { name: col.name }) : ct(c, 'coll.state.' + col.state, { name: col.name, pct: col.progress || 0 });
    var line = el('div', { class: 'collector-line is-busy', role: 'status', 'data-collector': col.name, 'data-state': col.state, 'data-step': col.step || null },
      el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, label),
      col.state === 'uploading' ? U.progress(col.progress || 0, label) : null);
    if (col.state === 'waiting' && col.late) return el('div', { class: 'stack' }, line, U.callout('warn', ct(c, 'coll.late.title'), el('p', null, ct(c, 'coll.late.text', { name: col.name }))));
    return line;
  }
  // Where a collector runs, as it was put there: asked when its host is
  // patched, its datastore is emptied or its network changes. A fold: it is
  // looked up, not watched.
  function collectorWhere(c, col) {
    if (!col.place && !col.datastore && !col.network) return null;
    var a = col.address, ips = (col.ips || []).join(', ');
    var addr = a && a.ip ? ct(c, 'coll.where.static', { ip: a.ip, gw: a.gw || '—', dns: a.dns || '—' }) : ips ? ct(c, 'coll.where.dhcp', { ip: ips }) : ct(c, 'coll.where.dhcpNone');
    return fold('col-where-' + c.name, ct(c, 'coll.where.title'), U.dl([
      [ct(c, 'coll.where.place'), el('span', { class: 'server-text', 'data-collector-place': col.place || '' }, col.place || '—')],
      [ct(c, 'coll.where.datastore'), el('span', { class: 'server-text' }, col.datastore || '—')],
      [ct(c, 'coll.where.network'), el('span', { class: 'server-text' }, col.network || '—')],
      [ct(c, 'coll.where.address'), el('span', { 'data-collector-address': a && a.ip ? 'static' : 'dhcp' }, addr)],
      col.vm_ref ? [ct(c, 'coll.where.vm'), el('span', { class: 'mono' }, col.vm_ref)] : null,
      col.remote ? [ct(c, 'coll.where.site'), ct(c, 'coll.where.remote')] : null
    ]), 'fold-quiet');
  }
  function placeOf(F) { return (F.places || []).filter(function (p) { return p.name === F.place; })[0] || null; }
  function collectorDefaults(F) {
    var p = placeOf(F);
    F.datastore = p ? p.default_datastore || '' : '';
    F.network = p ? p.default_network || '' : '';
    F.cpus = String(p && p.default_cpus || 4);
    F.mem = F.mem || '4';
  }
  function openCollectorForm(c) {
    var F = A.forms.col = { conn: c.name, loading: true, places: null, error: null, place: '', datastore: '', network: '', open: false, ip: '', gw: '', dns: '' };
    render();
    return api('/api/connections/' + enc(c.name) + '/places').then(function (r) {
      F.places = r.places || [];
      F.place = r.default_place || (F.places[0] && F.places[0].name) || '';
      collectorDefaults(F);
    }, function (e) { F.error = e; }).then(function () { F.loading = false; render(); });
  }
  function collectorForm(c, F) {
    var close = function () { A.forms.col = null; render(); };
    var box = el('form', { class: 'subcard collector-form', 'data-form': 'collector', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('h3', { class: 'card-title' }, ct(c, 'coll.title'), collectorUntested(c) ? ' ' : null, collectorUntested(c)),
      el('p', { class: 'small' }, ct(c, 'coll.what')));
    if (F.loading) { box.appendChild(U.skeleton(2, t('load.places', { name: c.name }))); return box; }
    if (F.error) {
      box.appendChild(U.problem(ct(c, 'coll.placesErr'), F.error.message, t('vs.listTodo'), [
        button(t('act.retry'), { variant: 'secondary', size: 'sm', onClick: function () { return openCollectorForm(c); } }),
        button(t('common.cancel'), { variant: 'quiet', size: 'sm', onClick: close })]));
      return box;
    }
    var p = placeOf(F) || { datastores: [], networks: [] };
    var cpus = ['2', '4', '8'];
    if (cpus.indexOf(String(p.default_cpus || 4)) < 0) cpus.unshift(String(p.default_cpus));
    box.appendChild(el('div', { class: 'field-row' },
      U.field(ct(c, 'coll.place'), U.select(F, 'place', F.places.map(function (x) { return [x.name, x.cluster ? ct(c, 'coll.cluster', { name: x.name }) : x.name]; }), { key: 'col-place', onChange: function () { collectorDefaults(F); render(); } })),
      U.field(ct(c, 'coll.datastore'), U.select(F, 'datastore', p.datastores.map(function (d) { return [d.name, d.name + ' · ' + ct(c, 'coll.free', { size: C.size(d.free_bytes) })]; }), { key: 'col-ds' })),
      U.field(ct(c, 'coll.network'), U.select(F, 'network', p.networks.map(function (n) { return [n.name, n.name]; }), { key: 'col-net' })),
      U.field(t('coll.cpus'), U.select(F, 'cpus', cpus.map(function (n) { return [n, n]; }), { key: 'col-cpus', onChange: function () { render(); } }), { hint: t('coll.cpusHint') }),
      U.field(t('coll.mem'), U.select(F, 'mem', ['4', '8', '16', '32'].map(function (n) { return [n, n + ' GB']; }), { key: 'col-mem', onChange: function () { render(); } }), { hint: t('coll.memHint') })));
    box.appendChild(el('button', { type: 'button', class: 'disclosure', 'aria-expanded': F.open ? 'true' : 'false', 'aria-controls': 'col-static', on: { click: function () { F.open = !F.open; render(); } } }, icon('next', 'disclosure-icon'), ct(c, 'coll.static')));
    box.appendChild(el('div', { id: 'col-static', hidden: !F.open, class: 'advanced' },
      el('div', { class: 'field-row' },
        U.field(t('iso.ip'), U.input(F, 'ip', { placeholder: '10.0.0.50/24', key: 'col-ip' })),
        U.field(t('iso.gw'), U.input(F, 'gw', { placeholder: '10.0.0.1', key: 'col-gw' })),
        U.field(t('iso.dns'), U.input(F, 'dns', { placeholder: '10.0.0.2', key: 'col-dns' }), { optional: true }))));
    box.appendChild(el('div', { class: 'remote-choice', 'data-remote': 'collector' }, U.checkbox(F, 'remote', t('remote.collector'), t('remote.hint'), { onChange: function () { render(); } })));
    var wanBlocked = F.remote && (!wanReady() || F.wanOff);
    if (wanBlocked) box.appendChild(wanOffNote('collector'));
    box.appendChild(el('div', { class: 'row' },
      button(ct(c, 'coll.deploy'), { variant: 'primary', key: 'col-go-' + c.name, disabled: !F.place || !F.datastore || !F.network || wanBlocked, onClick: function () {
        if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
        var body = { place: F.place, datastore: F.datastore, network: F.network, cpus: Number(F.cpus), memory_mb: Number(F.mem) * 1024 };
        if (F.open) { body.ip = String(F.ip || '').trim(); body.gw = String(F.gw || '').trim(); body.dns = String(F.dns || '').trim(); }
        if (F.remote) body.remote = true;
        return api('/api/connections/' + enc(c.name) + '/collector', { method: 'POST', body: body }).then(function (r) {
          A.forms.col = null;
          if (r.join_expires) U.toast(ct(c, 'coll.deployingRemote', { name: r.name, time: C.when(r.join_expires, Date.now()) }), 'ok');
          else U.toast(ct(c, 'coll.deploying', { name: r.name }), 'ok');
          return load();
        }, function (e) { if (e && e.code === 'wan_off') { F.wanOff = true; render(); return; } failToast(e, 'err.action'); });
      } }),
      button(t('common.cancel'), { variant: 'quiet', onClick: close })));
    return box;
  }
  function removeCollectorButton(c) {
    var col = c.collector;
    return button(ct(c, 'coll.remove'), { variant: 'quiet-danger', size: 'sm', key: 'col-remove-' + c.name, onClick: function () {
      return U.dialog({ title: ct(c, 'coll.remove.title', { name: col.name }), lines: [ct(c, 'coll.remove.text')], confirm: ct(c, 'coll.remove'), danger: true }).then(function (ok) {
        if (!ok) return;
        return askCollector(c, 'remove');
      });
    } });
  }
  // A newer hcimig for the collector: offered, waiting (for a copy to end,
  // or for the sign-in after a manager restart), running or failed.
  // The Hyper-V host service's own update (manager: hostupdate.go): under
  // way, put off, failed, or a build that is installed again by hand.
  function hostUpdateLine(c, up) {
    var vars = { name: c.name, from: up.from || '?', to: up.to || '?' };
    if (up.state === 'updating') {
      return el('div', { class: 'collector-line is-busy', role: 'status', 'data-hv-update': 'updating' },
        el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, t('hv.up.updating', vars)));
    }
    if (up.state === 'failed') {
      return el('div', { 'data-hv-update': 'failed' }, U.problem(t('hv.up.failed', vars), up.error || '', t('hv.up.failedTodo')));
    }
    var text = up.state === 'put-off' ? t('hv.up.putOff', vars) + ' ' : '';
    return el('div', { class: 'collector-line', 'data-hv-update': up.state },
      U.badge(up.state === 'manual' ? 'warn' : 'info', t('hv.up.badge')),
      el('span', { class: 'grow small' }, up.state === 'manual' ? t('hv.up.manual', vars) : text, up.state === 'put-off' && up.why ? el('span', { class: 'server-text' }, up.why) : null));
  }
  function collectorUpdateLine(c, col, up) {
    var vars = { from: up.from || '?', to: up.to || '?', job: up.job || '', conn: c.name, name: col.name };
    var text = [ct(c, 'coll.up.available', vars)], act = null, tone = 'info';
    if (up.state === 'waiting-signin') { text.push(ct(c, 'coll.up.waitSignin', vars)); tone = 'warn'; }
    else if (up.state === 'waiting-copy') {
      text.push(ct(c, 'coll.up.waitCopy', vars));
      act = button(ct(c, 'coll.up.now'), { variant: 'outline', size: 'sm', key: 'col-update-' + c.name, onClick: function () { return askCollector(c, 'update'); } });
    } else {
      text.push(t(up.auto ? 'coll.up.autoSoon' : 'coll.up.autoOff'));
      act = button(ct(c, 'coll.up.go'), { variant: 'outline', size: 'sm', key: 'col-update-' + c.name, onClick: function () { return askCollector(c, 'update'); } });
    }
    return el('div', { class: 'collector-line', 'data-collector-update': up.state },
      U.badge(tone, ct(c, 'coll.up.badge')), el('span', { class: 'grow small' }, text.join(' ')), c.unlocked ? act : null);
  }
  function collectorUpdating(c, col, up) {
    if (up.state === 'failed') {
      return el('div', { 'data-collector-update': 'failed' }, U.problem(ct(c, 'coll.up.failed', { name: col.name }), up.detail, ct(c, 'coll.up.failedTodo'),
        c.unlocked ? [button(ct(c, 'coll.retry'), { variant: 'secondary', size: 'sm', key: 'col-update-' + c.name, onClick: function () { return askCollector(c, 'update'); } })]
          : [el('span', { class: 'small' }, ct(c, 'coll.up.waitSignin', { conn: c.name, to: up.to || '?' }))]));
    }
    var step = up.step || 'upload';
    var label = ct(c, 'coll.up.step.' + step, { name: col.name, pct: up.progress || 0 });
    var line = el('div', { class: 'collector-line is-busy', role: 'status', 'data-collector': col.name, 'data-collector-update': 'running', 'data-step': step },
      el('span', { class: 'spinner', 'aria-hidden': 'true' }), el('span', { class: 'grow' }, label, ' ', el('span', { class: 'muted small' }, ct(c, 'coll.up.versions', { from: up.from || '?', to: up.to || '?' }))),
      step === 'upload' ? U.progress(up.progress || 0, label) : null);
    if (up.late) return el('div', { class: 'stack' }, line, U.callout('warn', ct(c, 'coll.late.title'), el('p', null, ct(c, 'coll.late.text', { name: col.name }))));
    return line;
  }
  // askCollector: a person's update or removal of a collector (round 7).
  // Asked plainly first: it goes ahead when nothing holds it back. Copies
  // running through it, or a cutover: asked again with wait, so it happens
  // when they end; the card says which machines it waits for and offers
  // to interrupt them, behind a second confirmation (force; never over a
  // cutover).
  function colCall(c, action, how) {
    var base = '/api/connections/' + enc(c.name) + '/collector';
    if (action === 'update') return api(base + '/update', { method: 'POST', body: how ? (function (b) { b[how] = true; return b; })({}) : {} });
    return api(base + (how ? '?' + how + '=1' : ''), { method: 'DELETE' });
  }
  function askCollector(c, action) {
    var col = c.collector, name = col ? col.name : '';
    if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
    var Q = A.colAsk || (A.colAsk = {});
    var done = function () { delete Q[c.name]; U.toast(t(action === 'update' ? 'coll.up.started' : 'coll.removed', { name: name }), 'ok'); return load(); };
    return colCall(c, action).then(done, function (e) {
      var busy = e && e.code === 'busy', cut = e && e.status === 400 && /^not now/.test(e.message || '');
      if (!busy && !cut) { failToast(e, 'err.action'); return null; }
      return colCall(c, action, 'wait').then(function (r) {
        if (r && r.pending === false) return done();
        Q[c.name] = { action: action, jobs: busy ? (e.jobs || (e.job ? [e.job] : [])) : [], cutover: cut };
        U.toast(ct(c, 'coll.wait.toast.' + action, { name: name }), 'ok');
        return load();
      }, function (e2) { failToast(e2, 'err.action'); });
    });
  }
  function forceCollector(c, action, jobs) {
    var col = c.collector;
    return U.dialog({ title: ct(c, 'coll.force.title.' + action, { name: col.name }), lines: [tn('coll.force.l1', jobs.length || 1, { names: jobs.join(', ') || ct(c, 'coll.up.aCopy'), n: jobs.length }), ct(c, 'coll.force.l2'), action === 'update' ? ct(c, 'coll.up.confirm.what') : ct(c, 'coll.remove.text')],
      confirm: ct(c, 'coll.force.go.' + action), danger: true }).then(function (ok) {
      if (!ok) return null;
      return colCall(c, action, 'force').then(function () {
        if (A.colAsk) delete A.colAsk[c.name];
        U.toast(t(action === 'update' ? 'coll.up.started' : 'coll.removed', { name: col.name }), 'ok'); return load();
      }, function (e) { failToast(e, 'err.action'); });
    });
  }
  // pendingLine: an update or removal that waits (collector.pending).
  function collectorPending(c, col) {
    var p = col.pending, q = (A.colAsk || {})[c.name] || {};
    if (!p) return null;
    var jobs = q.action === p.action ? q.jobs || [] : [];
    var text = jobs.length ? tn('coll.wait.copies.' + p.action, jobs.length, { n: jobs.length, names: jobs.slice(0, 10).join(', ') + (jobs.length > 10 ? ' …' : '') })
      : t(q.cutover ? 'coll.wait.cutover.' + p.action : 'coll.wait.any.' + p.action);
    return el('div', { class: 'collector-line', role: 'status', 'data-collector-pending': p.action },
      U.badge('info', ct(c, 'coll.wait.badge')), el('span', { class: 'grow small' }, text, ' ', el('span', { class: 'muted' }, ct(c, 'coll.wait.since', { time: C.when(p.asked, Date.now()) }))),
      c.unlocked && !q.cutover ? button(ct(c, 'coll.force.ask'), { variant: 'quiet', size: 'sm', key: 'col-force-' + c.name, onClick: function () { return forceCollector(c, p.action, jobs); } }) : null);
  }
  // itemForVM: the machine in the list that a platform VM became (a source
  // waiting to be set up, or a migration), found by its name and platform.
  function itemForVM(c, v) {
    var p = connPlatform(c.kind);
    var all = A.M.items.filter(function (it) { var n = it.src; return !!n && n.name === v.name && ((n.machine || {}).platform || n.platform || '') === p; });
    if (all.length < 2) return all[0] || null;
    // Several machines of that name (seen on a real manager: a VM that was
    // forgotten and added again, its earlier entry still listed): the one
    // that reads this very VM, then one that reports, then the one seen last.
    // The first of the list was the old one, whose page cannot be saved.
    var rank = function (it) {
      var n = it.src;
      return (v.ref && n.vm_ref === v.ref && (!n.connection || n.connection === c.name) ? 4 : 0) + (n.online ? 2 : 0) + (n.machine ? 1 : 0);
    };
    return all.slice().sort(function (a, b) { return rank(b) - rank(a) || String(b.src.last_seen || '').localeCompare(String(a.src.last_seen || '')); })[0];
  }
  A.itemForVM = itemForVM; // for the page tests
  // connLinks: one link per signed-in platform to its VM list, so the way to
  // "migrate another VM from there" is on the pages people look at.
  var CONN_ROUTE = { vsphere: 'vmware', hyperv: 'hyperv', nutanix: 'nutanix' };
  // few: on Today, where the list is a way in and not the page's subject:
  // that many, then one link to all of them on Add a machine.
  function connLinks(few) {
    var cs = (A.S.connections || []).filter(function (c) { return CONN_ROUTE[c.kind]; });
    if (!cs.length) return null;
    var LINKS = few || 8, link = function (c) {
        return el('a', { class: 'conn-link', href: '#/add/' + CONN_ROUTE[c.kind], 'data-conn-link': c.name, key: 'clink-' + c.name, on: { click: function () {
          var fk = KINDS[c.kind].form; (A.forms[fk] || (A.forms[fk] = { url: '', user: '', unavailable: '' })).tab = c.name;
        } } }, el('span', { class: 'conn-dot ' + (connNeedsLook(c) ? 'is-warn' : 'is-ok'), 'aria-hidden': 'true' }), el('span', null, c.name), el('span', { class: 'muted small' }, { vsphere: 'VMware', hyperv: 'Hyper-V', nutanix: 'Nutanix AHV' }[c.kind]),
          c.unlocked === false ? el('span', { class: 'warn-text small' }, t('conn.needsSignin')) : null);
    };
    // Hundreds of connections: those that need a sign-in first, a few, and
    // the rest folded behind their count.
    cs = cs.slice().sort(function (a, b) { return (connNeedsLook(b) ? 1 : 0) - (connNeedsLook(a) ? 1 : 0) || C.compareNames(a.name, b.name); });
    return el('div', { class: 'conn-links', 'data-conn-links': String(cs.length) }, el('span', { class: 'muted small' }, t('vs.linksLabel')),
      cs.slice(0, LINKS).map(link),
      few ? (cs.length > LINKS ? el('a', { class: 'conn-links-more small', href: '#/add', 'data-conn-links-all': String(cs.length) }, tn('vs.linksEvery', cs.length, { n: cs.length })) : null) :
      cs.length > LINKS ? fold('conn-links-all', tn('vs.linksAll', cs.length, { n: cs.length }), el('div', { class: 'conn-links-rest' }, cs.slice(LINKS).map(link)), 'fold-quiet conn-links-fold') : null);
  }
  function browseVMs(name, quiet) {
    var V = A.forms.vms ={ conn: name, loading: true, list: null, error: null, q: '', listedAt: '', listError: '', go: null };
    if (!quiet) {
      (A.S.connections || []).forEach(function (c) { if (c.name === name && KINDS[c.kind]) { var fk = KINDS[c.kind].form; (A.forms[fk] || (A.forms[fk] = { url: '', user: '', unavailable: '' })).tab = name; } });
      render();
    }
    return api('/api/connections/' + enc(name) + '/vms').then(function (r) { V.list = r.vms || []; V.listedAt = r.listed_at || ''; V.listError = r.list_error || ''; }, function (e) { V.error = e; }).then(function () { V.loading = false; render(); });
  }
  var VM_PAGE = 25;
  function vmList(c, added) {
    var V = A.forms.vms, K = kindOf(c);
    if (V.loading) return U.skeleton(1, t('load.vms', { name: c.name }));
    if (V.error && c.kind === 'hci') return el('div', { class: 'stack' }, U.problem(t('vs.listErr'), V.error.message, t(K.listTodo)), HC.hcisrc.byId(c, hsCtx()));
    if (V.error) return U.problem(t('vs.listErr'), V.error.message, t(K.listTodo), [diagLink({ where: 'list' })]);
    if (V.listError && !V.list.length) return U.problem(t('vs.listErr'), V.listError, t(K.listTodo));
    var results = el('div');
    // "Migrate" on one VM leads on to its set-up form as soon as the VM has
    // been read, while the person is still on this page.
    var waiting = V.waiting || (V.waiting = {});
    Object.keys(waiting).forEach(function (ref) {
      var w = waiting[ref], it = itemForVM(c, { ref: ref, name: w.name });
      if (!it && Date.now() - w.at < 90000) return;
      delete waiting[ref];
      if (it && V.go === ref && A.route && A.route.name === 'add') { var to = machineHref(it); root.setTimeout(function () { if (A.route && A.route.name === 'add') loc.hash = to; }, 0); }
      if (V.go === ref) V.go = null;
    });
    // A big vCenter lists thousands of VMs: search first, then pages that
    // grow (25, 100, 500, then 500 more); several can be chosen and added
    // with one button.
    var multi = c.kind !== 'hci';
    var sel = V.sel || (V.sel = {});
    var free = function (v) { return !added[v.ref] && !v.blocked; };
    var draw = function () {
      var q = String(V.q || '').toLowerCase();
      var all = V.list.filter(function (v) { return !q || (v.name + ' ' + (v.guest || '')).toLowerCase().indexOf(q) >= 0; });
      var shown = V.shown || VM_PAGE, list = all.slice(0, shown);
      var next = shown < 100 ? 100 : shown < 500 ? 500 : shown + 500;
      var more = all.length > list.length ? el('div', { class: 'add-more', 'data-vm-more': String(all.length - list.length) },
        el('span', { class: 'muted small' }, t('vs.showing', { shown: list.length, n: all.length })),
        button(t('vs.more', { n: Math.min(next - shown, all.length - list.length) }), { variant: 'secondary', size: 'sm', key: 'vs-more-' + c.name, onClick: function () { V.shown = next; draw(); } })) : null;
      var matching = all.filter(free), on = matching.filter(function (v) { return sel[v.ref]; }).length;
      var pickAll = multi ? el('input', { type: 'checkbox', class: 'check-input', checked: on > 0 && on === matching.length, disabled: !matching.length || !!V.bulk, 'aria-label': t('vs.pickAll'), 'data-vm-pick': 'all', key: 'vs-pick-all' }) : null;
      if (pickAll) {
        pickAll.indeterminate = on > 0 && on < matching.length;
        pickAll.addEventListener('change', function () { matching.forEach(function (v) { if (pickAll.checked) sel[v.ref] = true; else delete sel[v.ref]; }); draw(); });
      }
      var cols = ['vs.col.vm', 'vs.col.power', 'vs.col.os', 'vs.col.size', 'vs.col.add'];
      replace(results, list.length ? el('div', { class: 'stack' },
        multi && matching.length > 1 && on < matching.length ? el('div', { class: 'vm-pick-matching' }, button(tn('vs.pickMatching', matching.length, { n: matching.length }), { variant: 'quiet', size: 'sm', key: 'vs-pick-matching',
          disabled: !!V.bulk, onClick: function () { matching.forEach(function (v) { sel[v.ref] = true; }); draw(); } })) : null,
        el('div', { class: 'table-wrap add-vms', tabindex: '0', role: 'region', 'aria-label': t('vs.listLabel') }, el('table', { class: 'table' },
        el('thead', null, el('tr', null, multi ? el('th', { scope: 'col', class: 'cell-pick' }, pickAll) : null, cols.map(function (k) { return el('th', { scope: 'col' }, t(k)); }))),
        el('tbody', null, list.map(function (v) {
          var isAdded = added[v.ref];
          var box = multi ? el('td', { class: 'cell-pick' }, free(v) ? (function () {
            var cb = el('input', { type: 'checkbox', class: 'check-input', checked: !!sel[v.ref], disabled: !!V.bulk, 'aria-label': t('bulk.pick', { name: v.name }), 'data-vm-pick': v.ref, key: 'vs-pick-' + v.ref });
            cb.addEventListener('change', function () { if (cb.checked) sel[v.ref] = true; else delete sel[v.ref]; draw(); });
            return cb;
          })() : null) : null;
          return el('tr', { class: sel[v.ref] ? 'is-picked' : null },
            box,
            el('td', null, el('span', { class: 'add-vm-name' }, el('span', { class: 'add-vm-os', 'aria-hidden': 'true' }, icon(/windows/i.test(v.guest || '') ? 'windows' : /linux|ubuntu|centos|debian|red hat|rhel|rocky|suse|sles|alma|oracle|fedora|euler|anolis/i.test(v.guest || '') ? 'terminal' : 'vm')), el('strong', null, v.name)),
              // On vSphere it is no obstacle: the VM is copied with it (the note under the list).
              v.snapshots ? c.kind === 'vsphere' ? el('div', { class: 'small muted' }, t(K.hasSnap)) : el('div', { class: 'small warn-text' }, icon('alert'), t(K.hasSnap)) : null,
              (v.notes || []).map(function (n) { return el('div', { class: 'small muted server-text', 'data-vm-note': '1' }, C.managerText(n)); })),
            el('td', null, U.badge(v.power === 'poweredOn' ? 'ok' : 'neutral', v.power === 'poweredOn' ? t('vs.on') : v.power === 'poweredOff' || !v.power ? t('vs.off') : String(v.power))),
            el('td', { class: 'small' }, v.guest || '—', v.cpus ? el('div', { class: 'muted' }, t('vs.spec', { cpus: v.cpus, mem: C.size((v.memory_mb || 0) * 1048576), disks: v.disks || 0 })) : null),
            el('td', { class: 'num' }, C.size(v.disk_bytes)),
            el('td', null, isAdded ? addedCell(c, v) : v.blocked ? el('span', { class: 'small muted', 'data-vm-blocked': v.blocked }, t(v.blocked)) :
              button(t('vs.add'), { variant: 'secondary', size: 'sm', icon: 'arrow', cls: 'add-migrate', key: 'vs-add-' + v.ref, disabled: !!V.bulk, onClick: function () {
              if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
              return HC.hcisrc.asked(function (word) { return api('/api/connections/' + enc(c.name) + '/attach?vm=' + enc(v.ref) + '&name=' + enc(v.name) + (word ? '&disk_may_move=yes' : ''), { method: 'POST' }); }, v.name)
                .then(function (r) {
                  if (!r) return null;
                  U.toast(t(c.kind === 'hci' ? 'hs.adding' : 'vs.adding', { vm: v.name }), 'ok');
                  // A second VM chosen while the first is still being read: the person is adding several, so stay here.
                  if (c.kind !== 'hci') { V.go = Object.keys(V.waiting).length ? null : v.ref; V.waiting[v.ref] = { name: v.name, at: Date.now() }; }
                  root.setTimeout(load, 2500); root.setTimeout(load, 6000); return load();
                }, function (e) { failToast(e, 'err.action'); });
            } })));
        })))), more) : el('p', { class: 'quiet-line' }, t('vs.noneMatch')));
      replace(bulkHost, vmBulkBar(c, V, function (v) { return !!(V.list.filter(function (x) { return x.ref === v; })[0]); }, draw));
    };
    var bulkHost = el('div', { class: 'vm-bulk-host' });
    var search = U.input(V, 'q', { type: 'search', placeholder: t('vs.searchPh'), onInput: function () { V.shown = 0; draw(); } });
    search.setAttribute('aria-label', t('vs.search'));
    draw();
    return el('div', { class: 'vm-list' }, c.kind === 'hci' ? HC.hcisrc.listNote(V.list) : null, el('div', { class: 'search' }, icon('search'), search, el('span', { class: 'muted small search-n' }, tn('vs.total', V.list.length, { n: V.list.length }))), results, bulkHost,
      V.listError ? el('p', { class: 'small warn-text' }, icon('alert'), V.listError) : null,
      V.listedAt && !C.isZeroTime(V.listedAt) ? el('p', { class: 'muted small' }, t('hv.listedAt', { ago: C.ago(V.listedAt, Date.now()) })) : null,
      el('p', { class: 'muted small' }, t(K.listNote)));
  }
  // vmBulkBar: the VMs chosen in the list and the one button that adds
  // them, one after the other with today's API; the count goes up as each
  // is added, Stop ends it after the current one, an error stops it and
  // names the VM. One state reload at the end; the page never jumps to a
  // set-up form while this runs.
  function vmBulkBar(c, V, exists, redraw) {
    var sel = V.sel || {}, refs = Object.keys(sel), B = V.bulk;
    if (!refs.length && !B) return el('span', { hidden: true });
    var byRef = {};
    V.list.forEach(function (v) { byRef[v.ref] = v; });
    var bar = el('div', { class: 'bulk-bar vm-bulk', role: 'region', 'aria-label': t('bulk.title'), 'data-vm-bulk': B ? 'running' : String(refs.length) });
    if (B) {
      bar.appendChild(el('strong', { class: 'bulk-n', role: 'status', 'data-vm-bulk-done': String(B.done) }, t('vs.bulkProgress', { done: B.done, n: B.total })));
      bar.appendChild(U.progress(B.total ? B.done * 100 / B.total : 0, t('vs.bulkProgress', { done: B.done, n: B.total })));
      bar.appendChild(button(t('vs.bulkStop'), { variant: 'quiet', size: 'sm', key: 'vs-bulk-stop', disabled: B.stop, onClick: function () { B.stop = true; redraw(); } }));
      return bar;
    }
    if (V.bulkErr) bar.appendChild(el('span', { class: 'bulk-err small', role: 'alert' }, icon('alert'), V.bulkErr));
    bar.appendChild(el('strong', { class: 'bulk-n' }, tn('vs.chosen', refs.length, { n: refs.length })));
    bar.appendChild(button(tn('vs.migrateN', refs.length, { n: refs.length }), { variant: 'primary', size: 'sm', icon: 'arrow', key: 'vs-bulk-go', disabled: isOffline(), onClick: function () {
      var todo = refs.filter(function (r) { return byRef[r]; });
      B = V.bulk = { done: 0, total: todo.length, stop: false };
      V.bulkErr = ''; V.go = null;
      redraw();
      var ok = 0;
      return todo.reduce(function (p, ref) {
        return p.then(function (go) {
          if (!go || B.stop) return false;
          var v = byRef[ref];
          return api('/api/connections/' + enc(c.name) + '/attach?vm=' + enc(v.ref) + '&name=' + enc(v.name), { method: 'POST' }).then(function () {
            ok++; B.done = ok; delete sel[ref];
            var host = A.mainEl && A.mainEl.querySelector('[data-vm-bulk]');
            if (host && host.parentNode) host.parentNode.replaceChild(vmBulkBar(c, V, exists, redraw), host);
            return true;
          }, function (e) { V.bulkErr = t('vs.bulkErr', { vm: v.name, err: C.managerText((e && e.message) || e) }); return false; });
        });
      }, Promise.resolve(true)).then(function () {
        var stopped = B.stop && ok < B.total;
        V.bulk = null;
        if (!V.bulkErr) U.toast(stopped ? t('vs.bulkStopped', { done: ok, n: B.total }) : tn('vs.bulkDone', ok, { n: ok }), 'ok');
        else U.toast(V.bulkErr, 'bad');
        return load().then(function () { render(); });
      });
    } }));
    bar.appendChild(button(t('bulk.clear'), { variant: 'quiet', size: 'sm', key: 'vs-bulk-clear', onClick: function () { Object.keys(sel).forEach(function (k) { delete sel[k]; }); V.bulkErr = ''; redraw(); } }));
    return bar;
  }
  // addedCell: a VM that is already in the list shows the way on to it.
  function addedCell(c, v) {
    var it = c.kind === 'hci' ? null : itemForVM(c, v);
    if (!it) return el('span', { class: 'row', 'data-vm-reading': v.ref }, U.badge('ok', t('vs.added')), c.kind === 'hci' ? null : el('span', { class: 'muted small' }, t('vs.reading')));
    return el('a', { class: 'btn btn-sm ' + (it.kind === 'source' ? 'btn-primary' : 'btn-secondary'), href: machineHref(it), 'data-vm-open': v.ref, key: 'vs-open-' + v.ref }, t(it.kind === 'source' ? 'vs.setup' : 'vs.open'));
  }
  function unlockForm(c) {
    var sec = A.secret, key = 'unlock:' + c.name;
    var go2 = function () {
      var pw = sec[key] || '';
      if (!pw) { U.toast(t('login.missing'), 'bad'); return Promise.resolve(); }
      return api('/api/connections', { method: 'POST', body: { kind: c.kind, name: c.name, url: c.url, user: c.user, password: pw } }).then(function () {
        sec[key] = ''; signinOK(key);
        U.toast(t('login.unlocked', { name: c.name }), 'ok');
        return load();
      }, function (e) { sec[key] = ''; signinFail(key, e); });
    };
    return el('form', { class: 'unlock', 'data-form': 'unlock', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('p', { class: 'small' }, t('login.lockedText', { user: c.user })),
      signinProblem(key),
      el('div', { class: 'row row-end' },
        U.field(t('login.password'), U.input(sec, key, { type: 'password', key: 'pw-' + c.name, onEnter: function () { var b = findKey(A.mainEl, 'unlock-' + c.name); if (b) b.click(); } }), { cls: 'grow' }),
        button(t('login.unlock'), { variant: 'primary', icon: 'lock', key: 'unlock-' + c.name, onClick: go2 })));
  }
  // Remove a Hyper-V host: its readers stop, the host agent removes itself
  // and the host is forgotten. A host that does not report is forgotten at
  // once and the command to run on it is shown.
  function removeHostButton(c) {
    return button(t('hv.remove'), { variant: 'quiet-danger', size: 'sm', key: 'hv-remove-' + c.name, onClick: function () {
      return U.dialog({ title: t('hv.remove.title', { name: c.name }), lines: [t('hv.remove.l1'), t('hv.remove.l2')], confirm: t('hv.removeNow'), danger: true }).then(function (ok) {
        if (!ok) return;
        return api('/api/connections/' + enc(c.name), { method: 'DELETE' }).then(function (r) {
          if (r && r.command) {
            U.dialog({ title: t('hv.removed.offline.title', { name: c.name }), body: el('div', { class: 'stack' }, el('p', null, t('hv.removed.offline.text')), U.copyBox(r.command)), confirm: t('common.ok') });
          } else U.toast(t('done.hvRemoving', { name: c.name }), 'ok');
          return load();
        }, function (e) { failToast(e, 'err.action'); });
      });
    } });
  }
  function removeConnButton(c) {
    openCounts(); // the counts its dialog names are asked for when the button is drawn, not when it is pressed
    return button(t('login.remove'), { variant: 'quiet-danger', size: 'sm', key: 'conn-remove-' + c.name, onClick: function () {
      // An SCP that destinations make their VMs through is not taken away under them (the manager refuses it, connections.go).
      if (c.kind === 'scp' && destsOf(c.name).length) return U.dialog({ title: t('confirm.conn.title', { name: c.name }), lines: [tn('confirm.conn.scpUsed', destsOf(c.name).length, { dests: destsOf(c.name).join(', ') })], confirm: false });
      return U.dialog({ title: t('confirm.conn.title', { name: c.name }), lines: connRemoveLines(c), confirm: t('login.remove'), danger: true }).then(function (ok) {
        if (!ok) return;
        return api('/api/connections/' + enc(c.name), { method: 'DELETE' }).then(function () {
          if (A.forms.vms && A.forms.vms.conn === c.name) A.forms.vms = null;
          U.toast(t('done.connRemoved', { name: c.name }), 'ok'); return load();
        }, function (e) { failToast(e, 'err.action'); });
      });
    } });
  }

  // Change sign-in: another password, another account or a new address for
  // a connection that is signed in (a rotated password, a moved vCenter).
  // Saved under the same name, so its destinations, machines and collector
  // stay; the password field alone (unlockForm) shows only when the manager
  // holds none. An SCP has its own form with keys.
  function resignButton(c) {
    if (!c || c.kind === 'hyperv') return null;
    if (c.kind === 'scp') return U.linkButton(t('login.change'), signinHref(c), { variant: 'quiet', size: 'sm', icon: 'lock' });
    return button(t('login.change'), { variant: 'quiet', size: 'sm', icon: 'lock', key: 'resign-' + c.name, onClick: function () {
      var o = A.forms.resign; A.forms.resign = o && o.name === c.name ? null : { name: c.name, url: c.url || '', user: c.user || '' }; render();
    } });
  }
  function resignForm(c) {
    var f = A.forms.resign;
    if (!c || !f || f.name !== c.name) return null;
    var sec = A.secret, key = 'resign:' + c.name;
    var go2 = function () {
      var pw = sec[key] || '', url = String(f.url || '').trim(), user = String(f.user || '').trim();
      if (!url || !user || !pw) { U.toast(t('login.missing'), 'bad'); return Promise.resolve(); }
      return api('/api/connections', { method: 'POST', body: { kind: c.kind, name: c.name, url: url, user: user, password: pw } }).then(function () {
        sec[key] = ''; signinOK(key); A.forms.resign = null;
        U.toast(t('login.changed', { name: c.name }), 'ok');
        return load();
      }, function (e) { sec[key] = ''; signinFail(key, e); });
    };
    return el('form', { class: 'unlock resign', 'data-form': 'resign', 'data-resign': c.name, novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('p', { class: 'small' }, t('login.changeText', { name: c.name })),
      signinProblem(key),
      U.field(t('login.address'), U.input(f, 'url', { key: 'resign-url-' + c.name })),
      U.field(t('login.user'), U.input(f, 'user', { key: 'resign-user-' + c.name, autocomplete: 'off' })),
      el('div', { class: 'row row-end' },
        U.field(t('login.password'), U.input(sec, key, { type: 'password', key: 'resign-pw-' + c.name, onEnter: function () { var b = findKey(A.mainEl, 'resign-go-' + c.name); if (b) b.click(); } }), { cls: 'grow' }),
        button(t('login.signin'), { variant: 'primary', icon: 'lock', key: 'resign-go-' + c.name, onClick: go2 }),
        button(t('common.cancel'), { variant: 'quiet', key: 'resign-cancel-' + c.name, onClick: function () { A.forms.resign = null; render(); } })));
  }
  // Remove a destination: the manager refuses while machines not cut over,
  // a rule or a wave still send machines there, and says which. With
  // machines on it the dialog leads to them instead of to a refusal.
  function removeDestButton(d) {
    return button(t('dest.remove'), { variant: 'quiet-danger', size: 'sm', key: 'dest-remove-' + d.name, onClick: function () {
      var n = openByDest()[d.name] || 0;
      if (n) {
        return U.dialog({ title: t('confirm.dest.title', { name: d.name }), lines: [tn('confirm.dest.used', n, { n: n }), t('confirm.dest.usedDo')], confirm: t('confirm.dest.show') }).then(function (ok) {
          if (ok) go('#/machines?view=table&destination=' + enc(d.name));
        });
      }
      var conn = (d.params || {}).connection, too = conn ? destsOf(conn).filter(function (x) { return x !== d.name; }) : [];
      return U.dialog({ title: t('confirm.dest.title', { name: d.name }), lines: [t('confirm.dest.free'), t('confirm.dest.same', { name: d.name }), d.driver === 'scp' ? t('confirm.dest.connScp') : too.length ? t('confirm.dest.connFor', { conn: conn, dests: too.join(', ') }) : t('confirm.dest.conn')], confirm: t('dest.remove'), danger: true }).then(function (ok) {
        if (!ok) return;
        return api('/api/destinations/' + enc(d.name), { method: 'DELETE' }).then(function () {
          if (A.destOpen) A.destOpen.at = 0;
          U.toast(t('done.destRemoved', { name: d.name }), 'ok'); return load();
        }, function (e) { failToast(e, 'err.action'); });
      });
    } });
  }

  // openByDest: machines not finished per destination: from the jobs in
  // the state, or (lean) from the facets of /api/machines, read again
  // after 30 s.
  // openCounts: the machines not cut over per destination and per source
  // connection, as the manager counts them (the facets of one small
  // call), asked for at most every 30 seconds.
  function openCounts() {
    var X = A.destOpen || (A.destOpen = { map: {}, conn: {}, at: 0 });
    if (!X.loading && Date.now() - X.at > 30000) {
      X.loading = api('/api/machines?page_size=1&group=problem&group=ready&group=to-start&group=moving').then(function (r) {
        var m = {}, mc = {};
        ((r.facets || {}).destination || []).forEach(function (f) { if (f.value) m[f.value] = f.count; });
        ((r.facets || {}).connection || []).forEach(function (f) { if (f.value) mc[f.value] = f.count; });
        X.map = m; X.conn = mc; X.at = Date.now(); X.loading = null; requestRender();
      }, function () { X.at = Date.now(); X.loading = null; });
    }
    return X;
  }
  function openByDest() {
    var out = {};
    if (!A.lean) { A.M.jobs.forEach(function (x) { if (x.job.state !== 'done') out[x.job.destination] = (out[x.job.destination] || 0) + 1; }); return out; }
    return openCounts().map;
  }
  // What removing a connection means: which destinations use it and how
  // many of their machines are not finished, and that the platform itself
  // is not touched.
  // openByConn: the machines not cut over that are read through each
  // source connection. The manager's count: the console's own list does
  // not say which connection a machine is read through.
  function openByConn() { return openCounts().conn || {}; }
  // destsOf: the destinations that a connection is the sign-in of.
  function destsOf(conn) { return (A.S.destinations || []).filter(function (d) { return d.params && d.params.connection === conn; }).map(function (d) { return d.name; }); }
  function connRemoveLines(c) {
    var lines = [];
    if (c.kind === 'hci') {
      var ds = destsOf(c.name);
      var byD = openByDest(), open = ds.reduce(function (a, d) { return a + (byD[d] || 0); }, 0);
      lines.push(ds.length && open ? tn('confirm.conn.used', open, { dests: ds.join(', '), n: open }) : t('confirm.conn.hci'));
    } else if (c.kind === 'scp') lines.push(t('confirm.conn.scp'));
    else {
      // A vCenter, Nutanix or Hyper-V connection: the machines read through it, by count.
      var nOpen = openByConn()[c.name] || 0;
      lines.push(nOpen ? tn('confirm.conn.vsUsed', nOpen, { n: nOpen }) : t('confirm.conn.vs'));
    }
    lines.push(t('confirm.conn.same', { name: c.name }));
    return lines;
  }

  // ----------------------------------------------------------- Destinations
  function destinationsScreen() {
    var S = A.S, conns = (S.connections || []).filter(function (c) { return c.kind === 'hci'; });
    var dests = (S.destinations || []).slice().sort(function (a, b) { return (a.driver === 'manual') - (b.driver === 'manual') || C.compareNames(a.name, b.name); });
    var usedConn = {};
    dests.forEach(function (d) { if (d.params && d.params.connection) usedConn[d.params.connection] = true; });
    // One tone a destination: what the person should notice first.
    // An SCP destination's connection is the SCP itself.
    var connOf = function (d) { var p = d.params || {}, kind = d.driver === 'scp' ? 'scp' : 'hci'; return p.connection ? (S.connections || []).filter(function (x) { return x.name === p.connection && x.kind === kind; })[0] : null; };
    // An SCP destination is its pool's line under "SCP resource pools",
    // with its settings there: not a second entry among the HCI clusters
    // (owner 2026-12-04: the two lists for one thing confused). One whose
    // SCP was removed stays here, so it is seen.
    var hciDests = dests.filter(function (d) { return d.driver !== 'manual' && !(d.driver === 'scp' && connOf(d)); }), spare = conns.filter(function (c) { return !usedConn[c.name]; });
    var toneOf = function (d) {
      var c = connOf(d), s = HC.check.stateOf(d.check, d.checking);
      // Its HCI shows another certificate than the pinned one: nothing is
      // sent there until an admin accepts it (on this card).
      if (!c || s === 'blocked' || c.certificate_changed || c.certificate_unpinned) return 'bad';
      if (!c.unlocked || c.sign_in_refused || s === 'limited') return 'warn';
      return s === 'checking' || s === 'none' ? 'info' : 'ok';
    };
    var ready = hciDests.filter(function (d) { return toneOf(d) === 'ok'; }).length;
    var look = hciDests.filter(function (d) { var x = toneOf(d); return x === 'bad' || x === 'warn'; }).length + spare.length;
    var page = el('div', { class: 'page page-dest' },
      el('div', { class: 'page-head' }, el('div', null, el('h1', { class: 'page-title' }, t('dest.title')), el('p', { class: 'page-sub' }, t('dest.intro')),
        hciDests.length || spare.length ? el('div', { class: 'dest-sum', 'data-dest-sum': ready + '/' + look },
          ready ? el('span', { class: 'dest-sum-chip tone-ok' }, icon('check'), tn('dest.sum.ready', ready, { n: ready })) : null,
          look ? el('span', { class: 'dest-sum-chip tone-warn' }, icon('alert'), tn('dest.sum.look', look, { n: look })) : null) : null),
        // What adds a destination, and the rules that choose among them, in one place: the page's head.
        el('div', { class: 'page-actions', 'data-dest-actions': '1' }, U.linkButton(t('rules.open'), '#/rules', { variant: 'quiet', icon: 'next' }),
          U.linkButton(t('scp.add'), '#/destinations/scp', { variant: 'secondary', icon: 'plus' }),
          U.linkButton(t('dest.add'), '#/destinations/new', { variant: 'primary', icon: 'plus', size: 'lg' }))));
    // Three parts, each with its own heading, in the order a person meets
    // them: the HCI clusters hcimig creates VMs on, the SCP resource pools,
    // and last what is only for a VM the person creates (the boot image).
    var secHead = function (title, intro, id) {
      return el('div', { class: 'section-head scp-sec-head' }, el('div', null, el('h2', { class: 'section-title', id: id || null }, title), el('p', { class: 'muted small' }, intro)));
    };
    // Nothing on HCI yet: one picture and one button.
    if (!hciDests.length && !spare.length) {
      page.appendChild(el('div', { class: 'dest-empty', 'data-dest-empty': '1' }, el('div', { class: 'dest-empty-art' }, art('cluster')),
        el('div', { class: 'stack' }, el('h2', { class: 'dest-empty-title' }, t('dest.emptyTitle')), el('p', { class: 'muted' }, t('dest.emptyText')),
          el('div', { class: 'row' }, U.linkButton(t('dest.add'), '#/destinations/new', { variant: 'primary', icon: 'plus' })))));
    }
    var fact = function (ic, label, value, cls) {
      return el('div', { class: 'dest-fact' + (cls ? ' ' + cls : '') }, el('dt', null, icon(ic), label), el('dd', { class: 'server-text' }, value));
    };
    // One row per destination (problems first, then by name) with what a
    // person compares across a hundred clusters; a row opens its full card.
    var inUse = openByDest();
    var cardOf = function (e) {
      var d = e.d, p = d.params || {}, c = connOf(d), jobs = inUse[d.name] || 0;
      var tone = toneOf(d);
      // A boot image only where a person chose one: hcimig sees to its own, and the check below says when it could not
      // ("uploaded automatically" stood above the refusal).
      var own = [d.driver === 'scp' ? fact('cloud', t('scp.route.pool'), p.pool_name || p.pool || '—') : p.iso ? fact('disc', t('vm.iso'), p.iso) : null,
        p.copy_network ? fact('net', t('scp.route.net'), [p.copy_network, p.copy_range].filter(Boolean).join(' · ')) : null].filter(Boolean);
      // The row above names the network, the datastore and how many machines are on the way there: on a phone it has no
      // room for them, and they are here (app.css, in-row).
      var row = [fact('net', t('vm.network'), e.net, 'in-row'), fact('disc', t('vm.datastore'), e.ds, 'in-row'),
        fact('vm', t('dest.machines'), tn('dest.inUse', jobs, { n: jobs }), 'in-row' + (jobs ? ' is-busy' : ''))];
      return el('article', { class: 'card dest-card tone-' + tone, 'data-dest': d.name, 'data-dest-tone': tone },
        el('div', { class: 'dest-head' }, tileIcon('cloud', tone, 'dest-tile'),
          el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, d.name), el('p', { class: 'muted small' }, c ? signedAs(c) : t('dest.noConn'))),
          // Its state is said once: by the row's chip above and by the check below (no third badge in other words).
          el('div', { class: 'dest-badges' }, d.check || d.checking ? null : checkBadgeFor(d.name, d.check, d.checking, true),
            !c ? U.badge('bad', t('dest.connMissing')) : !c.unlocked ? U.badge('warn', t('login.locked')) : c.sign_in_refused ? U.badge('warn', t('login.refused')) : null)),
        el('dl', { class: 'dest-facts' + (own.length ? '' : ' in-row') }, own, row),
        c && (c.certificate_changed || c.certificate_unpinned) ? certBlock(c) : null,
        c ? refusedBlock(c) : null,
        d.check || d.checking ? checkFor('hci', d.name, d.check, d.checking, d) : null,
        c && !c.unlocked ? el('div', { class: 'dest-unlock' }, unlockForm(c)) : null,
        // Its connection was removed: sign in to the platform again, or remove it.
        !c ? el('p', { class: 'small', 'data-dest-orphan': d.name }, t(d.driver === 'scp' ? 'dest.orphanScp' : 'dest.orphan', { conn: p.connection || d.name })) : null,
        c && c.unlocked ? resignForm(c) : null,
        TM.line(d.times),
        el('div', { class: 'dest-foot' }, !c ? U.linkButton(t('dest.signinAgain'), d.driver === 'scp' ? '#/destinations/scp' : '#/destinations/new?address=' + enc(p.connection || ''), { variant: 'secondary', size: 'sm', icon: 'lock' }) : null,
          c && c.unlocked ? (d.driver === 'scp'
          // An SCP destination: the form of its pool's SCP route, not HCI's.
          ? button(t('dest.change'), { variant: 'secondary', size: 'sm', icon: 'gear', key: 'dest-change-' + d.name, onClick: function () { SC.editRoute(d); } })
          : U.linkButton(t('dest.change'), '#/destinations/edit/' + enc(d.name), { variant: 'secondary', size: 'sm', icon: 'gear' })) : null, TM.way('destination', d.name),
          // The connection's own things (its sign-in, removing it) are rare and are not the destination's: behind "More",
          // so that two red "Remove" never sit side by side.
          c && d.driver !== 'scp' ? U.more(t('dest.connMore'), [c.unlocked ? resignButton(c) : null, removeConnButton(c)], { key: 'dest-more-' + d.name }) : null,
          el('span', { class: 'spacer' }), removeDestButton(d)));
    };
    var spareCard = function (c) {
      return el('article', { class: 'card dest-card tone-info dest-spare', 'data-dest-spare': c.name },
        el('div', { class: 'dest-head' }, tileIcon('cloud', 'info', 'dest-tile'),
          el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, c.name), el('p', { class: 'muted small' }, signedAs(c))),
          el('div', { class: 'dest-badges' }, checkBadgeFor(c.name, c.check, c.checking, false), U.badge('info', t('dest.notSetUp')))),
        el('p', { class: 'dest-next' }, icon('arrow'), t('dest.notSetUpText')),
        c.certificate_changed || c.certificate_unpinned ? certBlock(c) : null,
        refusedBlock(c),
        c.check || c.checking ? checkFor('hci', c.name, c.check, c.checking, null) : null,
        c.unlocked ? resignForm(c) : unlockForm(c),
        el('div', { class: 'dest-foot' }, c.unlocked ? U.linkButton(t('dest.finish'), '#/destinations/edit/' + enc(c.name), { variant: 'primary', size: 'sm', icon: 'arrow' }) : null, c.unlocked ? resignButton(c) : null, el('span', { class: 'spacer' }), removeConnButton(c)));
    };
    var rank = { bad: 0, warn: 1, info: 2, ok: 3, neutral: 4 };
    var busy = function (d) { return !!(d.checking || (d.check && (d.check.checks || []).some(function (x) { return x.status === 'running'; }))); };
    var entries = hciDests.map(function (d) { var c = connOf(d); return { key: d.name, d: d, tone: toneOf(d), busy: busy(d), name: d.name, conn: c ? c.name : '', about: c ? c.about : '', net: (d.params || {}).network_name || (d.params || {}).network || '—', ds: (d.params || {}).storage_name || (d.params || {}).storage || t('vm.datastoreAuto'), n: inUse[d.name] || 0 }; })
      .concat(spare.map(function (c) { return { key: c.name, spare: c, tone: 'info', name: c.name, about: c.about, net: '—', ds: '—', n: 0 }; }))
      .sort(function (a, b) { return rank[a.tone] - rank[b.tone] || C.compareNames(a.name, b.name); });
    // The search follows the address: a link to one connection shows its destinations, on every visit.
    var F = A.forms.dest || (A.forms.dest = { open: {} }), rq = (A.route && A.route.q && A.route.q.q) || '';
    if (F.from !== rq) { F.from = rq; F.q = rq; }
    var dq = String(F.q || '').trim().toLowerCase();
    var shownRows = entries.filter(function (e) { return !dq || [e.name, e.conn, e.about, e.net, e.ds].join(' ').toLowerCase().indexOf(dq) >= 0; });
    // The first one that needs a person, and any with a check running, are
    // open until closed; the rest stay one row each and open on a click.
    var firstLook = shownRows.filter(function (e) { return e.tone !== 'ok'; })[0];
    var isOpen = function (e) { return F.open[e.key] != null ? F.open[e.key] : e === firstLook || !!e.busy; };
    var stateText = function (e) {
      if (e.spare) return t('dest.notSetUp');
      return { bad: t('dest.state.bad'), warn: t('dest.state.warn'), info: t('dest.state.info'), ok: t('dest.state.ok') }[e.tone] || '';
    };
    var tbody = el('tbody');
    shownRows.forEach(function (e) {
      var open = isOpen(e);
      if (open && e.busy && F.open[e.key] == null) F.open[e.key] = true; // stays open when the check ends
      tbody.appendChild(el('tr', { class: 'dest-row tone-' + e.tone + (open ? ' is-open' : ''), 'data-dest-row': e.key },
        el('td', null, el('button', { type: 'button', class: 'dest-toggle', 'aria-expanded': open ? 'true' : 'false', key: 'dest-open-' + e.key, 'data-dest-open': e.key,
          on: { click: function () { F.open[e.key] = !open; render(); } } }, icon('next', 'dest-chev'), el('span', { class: 'dest-row-name' }, e.name))),
        el('td', null, U.badge(e.tone, stateText(e))),
        el('td', { class: 'small muted' }, String(e.about || '').replace(/^Sangfor HCI /, '')),
        el('td', { class: 'small server-text' }, e.net),
        el('td', { class: 'small server-text' }, e.ds),
        el('td', { class: 'num' }, String(e.n))));
      if (open) tbody.appendChild(el('tr', { class: 'dest-card-row' }, el('td', { colspan: '6' }, e.spare ? spareCard(e.spare) : cardOf(e))));
    });
    var dsearch = U.input(F, 'q', { type: 'search', placeholder: t('dest.searchPh'), key: 'dest-q', onInput: function () {
      if (F.timer) root.clearTimeout(F.timer);
      F.timer = root.setTimeout(function () { F.timer = null; render(); var i = findKey(A.mainEl, 'dest-q'); if (i && i.setSelectionRange) { try { i.setSelectionRange(i.value.length, i.value.length); } catch (e) { /* ignore */ } } }, 250);
    } });
    dsearch.setAttribute('aria-label', t('dest.search'));
    var th = function (k, cls) { return el('th', { scope: 'col', class: cls || null }, t(k)); };
    var list = el('div', { class: 'dest-table-wrap' },
      el('div', { class: 'toolbar dest-tools' }, el('div', { class: 'search' }, icon('search'), dsearch), el('span', { class: 'muted small' }, t('dest.count', { shown: shownRows.length, n: entries.length }))),
      el('div', { class: 'table-wrap dest-table' }, el('table', { class: 'table' },
        el('thead', null, el('tr', null, th('dest.col.name'), th('dest.col.state'), th('dest.col.version'), th('vm.network'), th('vm.datastore'), th('dest.col.machines', 'num'))),
        tbody)));
    if (entries.length) page.appendChild(el('section', { class: 'dest-sec', 'data-dest-sec': 'hci', 'aria-labelledby': 'dest-hci-title' }, secHead(t('dest.hciTitle'), t('dest.hciIntro'), 'dest-hci-title'), list));
    // SCP resource pools (where VMs are handed to tenants) and the rules
    // that say where each machine goes.
    page.appendChild(SC.section());
    // Last: a VM the person creates (any platform). The boot image is only
    // for that, so the two are one part; the warning about the secret stays
    // with the download.
    var manual = dests.filter(function (d) { return d.driver === 'manual'; })[0], mjobs = manual ? inUse[manual.name] || 0 : 0;
    page.appendChild(el('section', { class: 'dest-sec', 'data-dest-sec': 'self', 'aria-labelledby': 'dest-self-title' },
      secHead(t('dest.selfTitle'), t('dest.manualText'), 'dest-self-title'),
      el('div', { class: 'dest-iso', 'data-dest': manual ? manual.name : null },
        tileIcon('disc', 'info', 'dest-iso-tile'),
        el('div', { class: 'dest-iso-text' }, el('h3', { class: 'dest-iso-title', id: 'iso-title' }, t('iso.title')), el('p', { class: 'muted small' }, t('iso.introJob')),
          mjobs ? el('p', { class: 'dest-jobs small' }, icon('vm'), tn('dest.inUse', mjobs, { n: mjobs })) : null),
        null)));
    return page;
  }

  // id: destination or connection name to edit; null for a new HCI.
  function hciScreen(id) {
    var S = A.S, f = A.forms.hci;
    var dest = id ? (S.destinations || []).filter(function (d) { return d.name === id; })[0] : null;
    var connName = dest && dest.params ? dest.params.connection : id;
    var conn = connName ? (S.connections || []).filter(function (c) { return c.name === connName && c.kind === 'hci'; })[0] : null;
    var key = id || '(new)';
    if (!f || f.key !== key) f = A.forms.hci = { key: key, url: !id && A.route && A.route.q && A.route.q.address ? 'https://' + A.route.q.address : '', user: '', conn: conn ? conn.name : null, o: null, loading: false, error: null, network: '', storage: '', iso: '' };
    if (id && !conn) return el('div', { class: 'page' }, back('#/destinations', t('nav.destinations')), U.empty('search', t('dest.goneTitle'), t('dest.goneText'), [U.linkButton(t('nav.destinations'), '#/destinations', { variant: 'primary' })], 'h1'));
    var c = f.conn ? (S.connections || []).filter(function (x) { return x.name === f.conn; })[0] : null;
    var step = c && c.unlocked ? 2 : 1;
    if (step === 2 && !f.o && !f.loading && !f.error) loadOptions(f, dest);
    var stepLi = function (n, label) {
      var state = step > n ? 'done' : step === n ? 'now' : 'todo';
      return el('li', { class: 'hci-step is-' + state, 'aria-current': state === 'now' ? 'step' : null },
        el('span', { class: 'hci-step-n', 'aria-hidden': 'true' }, state === 'done' ? icon('check') : String(n)), el('span', { class: 'hci-step-label' }, label),
        el('span', { class: 'sr-only' }, t('path.state.' + state)));
    };
    // The way to a new one. A destination that is there is only changed: no steps, and nothing that "happens".
    var how = id ? null : el('aside', { class: 'hci-how', 'aria-labelledby': 'hci-how-title' },
      el('div', { class: 'hci-how-art' }, art('move')),
      el('h2', { class: 'hci-how-title', id: 'hci-how-title' }, t('hci.how.title')),
      el('ol', { class: 'hci-how-list' }, (f.useIso ? [1, 2] : [1, 2, 3]).map(function (n) {
        return el('li', { class: n < step ? 'is-done' : n === step ? 'is-now' : '' }, el('span', { class: 'hci-how-n', 'aria-hidden': 'true' }, n < step ? icon('check') : String(n)), el('span', null, t('hci.how.' + n)));
      })));
    var page = el('div', { class: 'page page-form page-hci' }, back('#/destinations', t('nav.destinations')),
      el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, id ? t('hci.editTitle', { name: id }) : t('hci.title'))),
      id ? null : el('ol', { class: 'wizard hci-steps is-at-' + step, 'aria-label': t('hci.progress') }, stepLi(1, t('hci.step1')), el('li', { class: 'hci-step-line', 'aria-hidden': 'true' }), stepLi(2, t('hci.step2'))));
    var main;
    if (step === 1) {
      if (c && !c.unlocked) main = el('div', { class: 'card' }, el('div', { class: 'dest-head' }, tileIcon('lock', 'warn', 'dest-tile'), el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, c.name), el('p', { class: 'muted small' }, c.about || ''))), unlockForm(c));
      else main = hciSignin(f);
    } else main = hciOptions(f, c, dest);
    page.appendChild(el('div', { class: 'hci-grid' }, main, how));
    return page;
  }
  function hciSignin(f) {
    var sec = A.secret;
    var go2 = function () {
      var pw = sec.hciNew || '';
      if (!String(f.url).trim() || !String(f.user).trim() || !pw) { U.toast(t('login.missing'), 'bad'); return Promise.resolve(); }
      return api('/api/connections', { method: 'POST', body: { kind: 'hci', url: f.url.trim(), user: f.user.trim(), password: pw } }).then(function (r) {
        sec.hciNew = ''; f.conn = r.name; f.o = null; f.error = null; signinOK('hci');
        U.toast(t('hci.signedIn', { name: r.name, about: r.about || 'HCI' }), 'ok');
        return load();
      }, function (e) { sec.hciNew = ''; signinFail('hci', e); });
    };
    return el('form', { class: 'card form', 'data-form': 'hci', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('div', { class: 'dest-head' }, tileIcon('key', 'info', 'dest-tile'), el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, t('hci.signinTitle')), el('p', { class: 'muted small' }, t('hci.signinText')))),
      signinProblem('hci'),
      el('div', { class: 'field-row' },
        U.field(t('login.address'), U.input(f, 'url', { placeholder: t('hci.addressPh'), key: 'hci-url' }), { required: true }),
        U.field(t('login.user'), U.input(f, 'user', { placeholder: 'admin', key: 'hci-user' }), { required: true })),
      U.field(t('login.password'), U.input(sec, 'hciNew', { type: 'password', key: 'hci-pw', onEnter: function () { var b = findKey(A.mainEl, 'hci-go'); if (b) b.click(); } }), { hint: pwHint(), required: true }),
      el('div', { class: 'form-actions' }, button(t('login.signin'), { variant: 'primary', size: 'lg', key: 'hci-go', onClick: go2 }), U.linkButton(t('common.cancel'), '#/destinations', { variant: 'secondary', size: 'lg' })));
  }
  // How many copies of a new VM's disks HCI keeps (its storage policy).
  // The choices belong to the chosen datastore; with "Automatic" as
  // datastore, to the one that would be picked (most free space, shared).
  function policyField(f, o) {
    var sts = o.storages || [], st = null;
    if (f.storage) st = sts.filter(function (s) { return s.name === f.storage; })[0];
    // As the manager chooses: the virtual datastore with most room (an
    // older manager says no kind: then the shared one).
    else sts.forEach(function (s) { if ((s.kind ? s.kind === 'virtual' : s.shared) && (!st || s.free_gb > st.free_gb)) st = s; });
    var list = (st && st.policies) || [];
    if (!list.length) return null;
    if (f.policy && list.indexOf(f.policy) < 0) f.policy = '';
    var opts = [['', t('hci.policyAuto', { name: st.policy || list[0] })]].concat(list.map(function (n) { return [n, n]; }));
    return U.field(t('hci.policy'), U.select(f, 'policy', opts, { key: 'hci-policy' }), { hint: t('hci.policyHint') });
  }
  // Under a platform password field: where the password goes.
  function pwHint() { var o = (A.S && A.S.options) || {}; return t(o.signins_kept ? 'login.kept' : 'login.memoryOnly'); }
  function loadOptions(f, dest) {
    f.loading = true; f.error = null;
    var p = dest && dest.params ? dest.params : {};
    return api('/api/connections/' + enc(f.conn) + '/options').then(function (o) {
      f.o = o;
      var isos = o.isos || [];
      var nets = o.networks || [];
      f.network = p.network && nets.indexOf(p.network) >= 0 ? p.network : f.network || (nets.length === 1 ? nets[0] : '');
      f.storage = p.storage || f.storage || '';
      f.policy = p.storage_policy || f.policy || '';
      f.copyNet = p.copy_network || ''; f.copyRange = p.copy_range || ''; f.copyGW = p.copy_gateway || '';
      f.copyOpen = !!f.copyNet;
      // No image named: the manager uploads its own boot image by itself.
      f.useIso = !!(p.iso && isos.indexOf(p.iso) >= 0);
      f.iso = f.useIso ? p.iso : '';
      f.advOpen = f.useIso;
    }, function (e) { f.error = e; }).then(function () { f.loading = false; requestRender(); });
  }
  function hciOptions(f, c, dest) {
    if (f.loading || (!f.o && !f.error)) return el('div', { class: 'card' }, U.skeleton(1, c ? t('load.hci', { name: c.name }) : t('load.hciAny')));
    if (f.error) return el('div', { class: 'card' }, U.problem(t('hci.optErr'), f.error.message, t('hci.optTodo'),
      [button(t('act.retry'), { variant: 'secondary', icon: 'refresh', onClick: function () { return loadOptions(f, dest); } }), diagLink({ where: 'hci-options' })]));
    var o = f.o, isos = o.isos || [];
    f.errors = f.errors || {};
    if (f.name == null) f.name = dest ? dest.name : c.name;
    var canName = !dest || feat('destinations.rename');
    // A cluster whose datastores all say their kind and none is virtual:
    // nothing is automatic there, the datastore must be chosen (one alone
    // is chosen already).
    var sts0 = o.storages || [];
    var noVirtual = sts0.length > 0 && sts0.every(function (s) { return s.kind && s.kind !== 'virtual'; });
    if (noVirtual && !f.storage && sts0.length === 1) f.storage = sts0[0].name;
    var save = function () {
      f.errors = {};
      if (!f.network) { f.errors.network = t('hci.networkError'); render(); return Promise.resolve(); }
      // No virtual datastore: Automatic would save a destination its
      // check blocks (field, 2026-12-21: HCI 6.11.3 with FC only).
      if (!f.storage && noVirtual) { f.errors.storage = t('hci.storageError'); render(); return Promise.resolve(); }
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      // Its name: the connection's (its address) unless a person gave
      // another. An existing destination is renamed first, then saved.
      var want = String(f.name || '').trim(), name = dest ? dest.name : want || c.name;
      // What was set with the API and has no field here stays as it is.
      var params = Object.assign({}, dest && dest.params);
      var set = function (k, v) { if (v) params[k] = v; else delete params[k]; };
      params.connection = c.name; params.network = f.network; params.storage = f.storage;
      set('storage_policy', f.policy); set('iso', f.useIso && f.iso);
      set('copy_network', f.copyNet); set('copy_range', f.copyNet && String(f.copyRange).trim()); set('copy_gateway', f.copyNet && String(f.copyGW).trim());
      var first0 = dest && want && want !== dest.name && feat('destinations.rename')
        ? api('/api/destinations/' + enc(dest.name) + '/rename', { method: 'POST', body: { to: want } }).then(function () { name = want; }) : Promise.resolve();
      return first0.then(function () { return api('/api/destinations', { method: 'POST', body: { name: name, driver: 'hci', params: params } }); }).then(function () {
        A.forms.hci = null;
        // The first destination of an empty manager: on to the machines.
        var first = !dest && !(A.M && A.M.counts.total);
        U.toast(t(first ? 'hci.savedNext' : 'hci.saved', { name: name }), 'ok');
        return load().then(function () { go(first ? '#/add' : '#/destinations'); });
      }, function (e) { if (e && e.code === 'copy_network') { f.errors.copy = asSentence(C.managerText(e.message)); render(); return; } failToast(e, 'err.action'); });
    };
    return el('form', { class: 'card form', 'data-form': 'hciopt', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('div', { class: 'dest-head' }, tileIcon('cloud', dest && HC.check.stateOf(dest.check, dest.checking) === 'blocked' ? 'bad' : 'ok', 'dest-tile'), el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, t('hci.optTitle', { name: c.name })),
        el('p', { class: 'muted small' }, signedAs(c)))),
      // The check of what is changed here, as its card has it: the one of its connection says nothing of a datastore.
      dest && (dest.check || dest.checking) ? checkFor('hci', dest.name, dest.check, dest.checking, dest) : c.check || c.checking ? checkFor('hci', c.name, c.check, c.checking, null) : null,
      // Its name first: filled with the address, which is what it was
      // always called; a person may give it one that says more.
      canName ? U.field(t('dest.nameField'), U.input(f, 'name', { key: 'hci-name' }), { hint: t(dest ? 'dest.nameHintEdit' : 'dest.nameHint') }) : null,
      networkField(f, o, 'network', 'netQ', 'hci-net', [['', t('hci.choose')]], t('vm.network'), { hint: t(f.copyNet ? 'hci.networkHintCopy' : 'hci.networkHint'), required: true, error: f.errors.network }),
      copyNetPart(f, o),
      U.field(t('vm.datastore'), U.select(f, 'storage', [['', t(noVirtual ? 'hci.storageNoVirtual' : 'hci.storageAuto')]].concat((o.storages || []).map(function (s) {
        // Automatic takes only the virtual datastore; any other kind is
        // listed with its kind, to be chosen on purpose.
        if (s.kind && s.kind !== 'virtual') return [s.name, t('hci.storageOptKind', { name: s.name, kind: dsKind(s.kind), free: s.free_gb })];
        return [s.name, t(s.shared ? 'hci.storageOpt' : 'hci.storageOptLocal', { name: s.name, free: s.free_gb })];
      })), { key: 'hci-ds', onChange: function () { f.policy = ''; if (f.errors) f.errors.storage = null; render(); } }), { hint: t('hci.storageHint'), required: noVirtual, error: f.errors.storage }),
      policyField(f, o),
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.advOpen ? 'true' : 'false', 'aria-controls': 'hci-adv', key: 'hci-adv-btn',
        on: { click: function () { f.advOpen = !f.advOpen; render(); } } }, icon('next', 'disclosure-icon'), t('hci.advanced')),
      el('div', { id: 'hci-adv', hidden: !f.advOpen, class: 'advanced', 'data-hci-adv': '1' },
        U.checkbox(f, 'useIso', t('hci.useIso'), t('hci.useIsoHint'), { onChange: function (on) { if (on && !f.iso) f.iso = isos.filter(function (i) { return /hcimig/i.test(i); })[0] || isos[0] || ''; render(); } }),
        f.useIso ? (isos.length ? U.field(t('hci.isoPick'), U.select(f, 'iso', isos.map(function (i) { return [i, i]; }), { key: 'hci-iso' }))
          : el('p', { class: 'small' }, t('hci.isoNoneThere'))) : null),
      el('div', { class: 'form-actions' }, button(t('hci.save'), { variant: 'primary', size: 'lg', key: 'hci-save', onClick: save }), U.linkButton(t('common.cancel'), '#/destinations', { variant: 'secondary', size: 'lg' })));
  }
  // The network that new VMs copy on where the one of their system has no DHCP or no way to
  // the manager (copynet.go). Rare: folded away until it is set.
  function copyNetPart(f, o) {
    var none = [['', t('hci.copy.same')]];
    if (f.copyNet && (o.networks || []).indexOf(f.copyNet) < 0) none.push([f.copyNet, f.copyNet]); // not on this HCI any more: its check says so
    return el('div', { class: 'stack' },
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.copyOpen ? 'true' : 'false', 'aria-controls': 'hci-copy', key: 'hci-copy-btn',
        on: { click: function () { f.copyOpen = !f.copyOpen; render(); } } }, icon('next', 'disclosure-icon'), t('hci.copy.open')),
      el('div', { id: 'hci-copy', hidden: !f.copyOpen, class: 'advanced', 'data-hci-copy': '1' },
        networkField(f, o, 'copyNet', 'copyQ', 'hci-copy-net', none, t('scp.route.net'), { hint: t('hci.copy.hint'), onChange: function () { f.errors.copy = null; render(); } }),
        f.copyNet ? el('div', { class: 'field-row' },
          U.field(t('hci.copy.range'), U.input(f, 'copyRange', { placeholder: '10.0.0.200-10.0.0.220/24', key: 'hci-copy-range' }), { hint: t('hci.copy.rangeHint'), error: f.errors.copy }),
          U.field(t('iso.gw'), U.input(f, 'copyGW', { placeholder: '10.0.0.1', key: 'hci-copy-gw' }))) : null));
  }
  // A choice among the networks: edges first, then virtual switches (there can be
  // hundreds), with a filter box when the list is long. first: the choices before them.
  function networkField(f, o, name, query, key, first, label, fo) {
    var nets = o.networks || [], sw = {};
    (o.switches || []).forEach(function (n) { sw[n] = true; });
    var long = nets.length > 15;
    var holder = el('div', { class: 'net-holder', 'data-net-holder': '1' });
    var draw = function () {
      var q = String(f[query] || '').trim().toLowerCase();
      var keep = function (n) { return !q || n.toLowerCase().indexOf(q) >= 0 || n === f[name]; };
      var edges = nets.filter(function (n) { return !sw[n] && keep(n); }), sws = nets.filter(function (n) { return sw[n] && keep(n); });
      var opts = first.slice();
      if (edges.length) opts.push({ group: t('hci.edges'), options: edges.map(function (n) { return [n, n]; }) });
      if (sws.length) opts.push({ group: t('hci.switches'), options: sws.map(function (n) { return [n, n]; }) });
      while (holder.firstChild) holder.removeChild(holder.firstChild);
      var sel = U.select(f, name, opts, { key: key, onChange: fo.onChange });
      sel.setAttribute('aria-label', label);
      holder.appendChild(sel);
      if (q && !edges.length && !sws.length) holder.appendChild(el('p', { class: 'small muted' }, t('hci.netNone')));
    };
    draw();
    var filter = null;
    if (long) {
      filter = U.input(f, query, { type: 'search', placeholder: t('hci.netFilterPh'), key: key + '-q', onInput: draw });
      filter.setAttribute('aria-label', t('hci.netFilter'));
    }
    return U.field(label, el('div', { class: 'stack' }, filter ? el('div', { class: 'search', 'data-net-filter': '1' }, icon('search'), filter) : null, holder), fo);
  }

  // ---------------------------------------------------------------- Sign in
  // People sign in with the console password; a manager without one shows
  // "Set up this manager" (setup code from the manager's own screen + a new
  // password). The admin token stays available, folded away, for recovery.
  function signedInNow() {
    A.signedIn = true; A.auth = null; A.factorFirst = false; A.codeFor = null; if (!A.caps) A.capsTried = false;
    var after = A.after && A.after !== '#/signin' ? A.after : '#/';
    A.after = null; A.sessionEnded = false; A.tokenRenewed = null;
    return AC.loadMe().then(function () { return loadCaps(); }).then(function () {
      // A named account's sign-in sets a cookie too (round 5): the event
      // stream and plain download links work, so the token is not kept.
      if (feat('accounts.cookie')) sessionToken(null);
      return load();
    }).then(function () { startLive(); if (loc.hash !== after) loc.hash = after; else render(); });
  }
  function loadAuth() {
    A.authLoading = api('/api/auth').then(function (a) { A.auth = a; A.authErr = null; }, function (e) {
      // An older manager has no /api/auth: it only knows the token.
      if (e.status === 404) A.auth = { password_set: false, setup: false, token_only: true }; else A.authErr = e;
    }).then(function () {
      A.authLoading = null;
      // The heading of the sign-in form holds the focus while it loads: draw
      // the form at once (nothing is being typed yet).
      if (A.signedIn === false && !A.pressing && !U.dialogOpen) render(); else requestRender();
    });
    return A.authLoading;
  }
  // pwField: a labelled password field with a show/hide toggle next to it.
  function pwField(label, obj, key, o, fo) {
    var inp = U.input(obj, key, { type: 'password', key: o.key, autocomplete: o.autocomplete || 'new-password', onEnter: o.onEnter, onInput: o.onInput });
    var fld = U.field(label, inp, fo);
    var tog = el('button', { type: 'button', class: 'btn btn-quiet btn-icon pw-toggle', key: o.key + '-show', 'aria-pressed': 'false', 'aria-label': t('pw.show'), title: t('pw.show') }, icon('eye'));
    tog.addEventListener('click', function () {
      var show = inp.getAttribute('type') === 'password';
      inp.setAttribute('type', show ? 'text' : 'password');
      tog.setAttribute('aria-pressed', show ? 'true' : 'false');
      tog.setAttribute('aria-label', t(show ? 'pw.hide' : 'pw.show')); tog.setAttribute('title', t(show ? 'pw.hide' : 'pw.show'));
    });
    var wrap = el('div', { class: 'pw-wrap' });
    fld.replaceChild(wrap, inp);
    wrap.appendChild(inp);
    wrap.appendChild(tog);
    return fld;
  }
  // pwStrength: a plain hint, no composition rules: length first, a little
  // credit for variety and for several words.
  function pwStrength(pw) {
    pw = String(pw || '');
    var n = Array.from ? Array.from(pw).length : pw.length;
    if (n < 10) return 'short';
    var kinds = [/[a-z]/, /[A-Z]/, /[0-9]/, /[^A-Za-z0-9]/].filter(function (r) { return r.test(pw); }).length;
    var words = pw.trim().split(/\s+/).length;
    var score = n + (kinds - 1) * 2 + (words >= 3 ? 4 : 0);
    return score >= 20 ? 'strong' : score >= 14 ? 'good' : 'fair';
  }
  function strengthLine(pw, key) {
    var s = pwStrength(pw);
    // Nothing typed yet: no red before the person has done anything.
    var empty = !String(pw || '').length;
    // Four bars beside the words (drawn only; the words say it).
    var lvl = { short: 1, fair: 2, good: 3, strong: 4 }[s];
    var bars = el('span', { class: 'pw-meter', 'aria-hidden': 'true' }, [1, 2, 3, 4].map(function (i) { return el('span', { class: i <= lvl ? 'is-on' : '' }); }));
    return el('p', { class: 'pw-strength' + (empty ? ' is-empty' : ' is-' + s), 'data-strength': s, key: key, 'aria-live': 'polite' }, empty ? '' : [bars, el('span', null, t('pw.strength', { s: t('pw.s.' + s) }))]);
  }
  function refreshStrength(holder, pw, key) {
    var old = findKey(holder, key);
    if (old && old.parentNode) old.parentNode.replaceChild(strengthLine(pw, key), old);
  }
  function signinScreen() {
    if (!A.auth && !A.authLoading && !A.authErr && !A.factorFirst) loadAuth();
    var setup = !!(A.auth && !A.auth.token_only && !A.auth.password_set);
    var card = el('form', { class: 'card signin-card', 'data-form': 'signin', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('span', { class: 'signin-mark', 'aria-hidden': 'true' }, icon(setup ? 'gear' : 'key')));
    // A calm picture beside the form: what hcimig does, or (first use)
    // where the setup code is: on the manager's own screen.
    var side = el('div', { class: 'signin-side', 'aria-hidden': 'true' },
      el('div', { class: 'signin-brand' }, el('span', { class: 'brand-mark' }, icon('next')), el('span', { class: 'signin-brand-name' }, 'hcimig')),
      el('div', { class: 'signin-art' }, art(setup ? 'code' : 'move')),
      setup ? null : el('p', { class: 'signin-tag' }, t('signin.tag')));
    var page = el('div', { class: 'page page-signin' }, el('div', { class: 'signin-split' + (setup ? ' is-setup' : '') }, side, card),
      communityLine('signin-community'));
    if (A.factorFirst) { AC.firstFactor(card); return page; }
    if (A.codeFor && A.secret.pw) { AC.codeStep(card, A.codeFor.name); return page; }
    if (A.authErr) {
      card.appendChild(el('h1', { class: 'page-title' }, t('signin.title')));
      card.appendChild(U.problem(t('signin.loadErr'), A.authErr.message, null, [button(t('act.retry'), { variant: 'secondary', icon: 'refresh', onClick: function () { A.authErr = null; return loadAuth(); } }), diagLink({ where: 'signin' })]));
      return page;
    }
    if (!A.auth) { card.appendChild(el('h1', { class: 'page-title' }, t('signin.title'))); card.appendChild(el('p', { class: 'muted signin-wait', role: 'status' }, el('span', { class: 'spinner', 'aria-hidden': 'true' }), t('signin.loading'))); return page; }
    if (A.auth.token_only) { tokenForm(card, true); return page; }
    // Named accounts sign in even before the owner has set a password.
    if (!A.auth.password_set && !A.auth.accounts) { setupForm(card); return page; }
    passwordForm(card);
    return page;
  }
  function passwordForm(card) {
    var f = A.forms.signin || (A.forms.signin = { error: null });
    var sec = A.secret;
    var submit = function () {
      var pw = String(sec.pw || '');
      if (!pw) { f.error = t('signin.pwEmpty'); render(); return Promise.resolve(); }
      var who = String(f.name || '').trim();
      return api('/api/login', { method: 'POST', body: who ? { name: who, password: pw } : { password: pw } }).then(function (r) {
        sec.pw = ''; f.error = null;
        if (who && r && r.token) sessionToken(r.token);
        return r && r.second_factor_setup ? factorFirst() : signedInNow();
      }, function (e) {
        if (e.code === 'second_factor') { A.codeFor = { name: who }; f.error = null; render(); return; } // the password was right
        sec.pw = '';
        if (e.code === 'setup') { A.auth = null; f.error = null; render(); return; }
        f.error = e.status === 401 ? t(String(f.name || '').trim() ? 'signin.nameWrong' : 'signin.pwWrong') : e.status === 429 ? t('signin.locked') : e.message; render();
      });
    };
    card.setAttribute('data-signin', 'password');
    card.appendChild(el('h1', { class: 'page-title' }, t('signin.title')));
    // With named accounts it is one's own password, and the field says which.
    var named = !!(A.auth && A.auth.accounts);
    if (!named) card.appendChild(el('p', { class: 'signin-lead' }, t('signin.pwText')));
    if (A.tokenRenewed) card.appendChild(U.callout('info', null, el('p', { 'data-token-renewed': '1' }, typeof A.tokenRenewed === 'string' ? t('tok.signAgainFile', { file: A.tokenRenewed }) : t('tok.signAgain')), { icon: 'key', cls: 'callout-sm', role: 'status' }));
    else if (A.sessionEnded) card.appendChild(U.callout('info', null, el('p', null, t('signin.ended')), { icon: 'clock', cls: 'callout-sm', role: 'status' }));
    // The name field only when the manager has named accounts (GET /api/auth).
    if (named) card.appendChild(U.field(t('signin.name'), U.input(f, 'name', { key: 'signin-name', autocomplete: 'username', onEnter: function () { var p = findKey(A.mainEl, 'signin-pw'); if (p && p.focus) p.focus(); } }), { hint: t('signin.nameHint'), optional: true }));
    // Locked out: a calm box with a clock instead of a red field error;
    // the words (and the facts in them) are the same.
    var locked = f.error === t('signin.locked');
    if (locked) card.appendChild(U.callout('warn', null, el('p', null, f.error), { icon: 'clock', cls: 'signin-locked', role: 'alert' }));
    card.appendChild(pwField(t('signin.pwLabel'), sec, 'pw', { key: 'signin-pw', autocomplete: 'current-password', onEnter: function () { var b = findKey(A.mainEl, 'signin-go'); if (b) b.click(); } }, { error: locked ? null : f.error }));
    card.appendChild(button(t('signin.submit'), { variant: 'primary', size: 'lg', key: 'signin-go', cls: 'btn-block', onClick: submit }));
    card.appendChild(el('p', { class: 'muted small' }, t('signin.note')));
    card.appendChild(el('p', { class: 'small signin-forgot', 'data-forgot': '1' }, t(named ? 'signin.forgotName' : 'signin.forgot')));
    tokenForm(card, false);
  }
  // The admin token, for recovery and existing users: folded away unless it
  // is the only way in (an older manager).
  function tokenForm(card, only) {
    var f = A.forms.token || (A.forms.token = { error: null, open: false });
    var sec = A.secret;
    var submit = function () {
      var tok = String(sec.token || '').trim();
      if (!tok) { f.error = t('signin.empty'); render(); return Promise.resolve(); }
      return api('/api/login', { method: 'POST', body: { token: tok } }).then(function () {
        sec.token = ''; f.error = null; f.open = false; return signedInNow();
      }, function (e) { sec.token = ''; f.error = e.status === 401 ? t('signin.wrong') : e.status === 429 ? t('signin.locked') : e.message; render(); });
    };
    var inp = U.input(sec, 'token', { type: 'password', key: 'signin-token', autocomplete: 'off', onEnter: function () { var b = findKey(A.mainEl, 'signin-token-go'); if (b) b.click(); } });
    var body = el('div', { class: 'stack token-box', id: 'signin-token-box', hidden: !only && !f.open, 'data-token-box': '1' },
      el('p', { class: only ? '' : 'small' }, only ? t('signin.text') : t('signin.tokenText')),
      el('pre', { class: 'code code-inline' }, el('code', null, t('signin.path'))),
      U.field(t('signin.label'), inp, { error: f.error }),
      button(t('signin.submit'), { variant: only ? 'primary' : 'secondary', size: only ? 'lg' : null, key: 'signin-token-go', cls: only ? 'btn-block' : null, onClick: submit }));
    if (only) {
      card.appendChild(el('h1', { class: 'page-title' }, t('signin.title')));
      card.appendChild(body);
      card.appendChild(el('p', { class: 'muted small' }, t('signin.note')));
      return;
    }
    card.appendChild(el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.open ? 'true' : 'false', 'aria-controls': 'signin-token-box', key: 'signin-token-open',
      on: { click: function () { f.open = !f.open; render(); } } }, icon('next', 'disclosure-icon'), t('signin.useToken')));
    card.appendChild(body);
  }
  // First use: the setup code from the manager's own screen and a password.
  function setupForm(card) {
    var f = A.forms.first || (A.forms.first = { code: '', errors: {} });
    var sec = A.secret;
    var submit = function () {
      var code = String(f.code || '').replace(/\D/g, ''), pw = String(sec.np || ''), pw2 = String(sec.np2 || '');
      f.errors = {};
      if (code.length !== 8) f.errors.code = t('first.codeEmpty');
      if (pwStrength(pw) === 'short') f.errors.pw = t('pw.s.short');
      else if (pw !== pw2) f.errors.pw2 = t('first.mismatch');
      if (f.errors.code || f.errors.pw || f.errors.pw2) { render(); return Promise.resolve(); }
      return api('/api/setup', { method: 'POST', body: { code: code, password: pw } }).then(function () {
        sec.np = ''; sec.np2 = ''; f.code = ''; f.errors = {};
        U.toast(t('first.done'), 'ok');
        return signedInNow();
      }, function (e) {
        if (e.code === 'already_set') { A.auth = null; render(); return; }
        if (e.code === 'weak') f.errors.pw = e.message;
        else if (e.status === 401) f.errors.code = t('first.codeWrong');
        else if (e.status === 429) f.errors.code = t('signin.locked');
        else f.errors.code = e.message;
        render();
      });
    };
    var go = function () { var b = findKey(A.mainEl, 'first-go'); if (b) b.click(); };
    var code = U.input(f, 'code', { key: 'first-code', inputmode: 'numeric', placeholder: '4827 1593', autocomplete: 'one-time-code', onEnter: go });
    var holder = el('div', { class: 'stack' });
    card.setAttribute('data-signin', 'setup');
    card.appendChild(el('h1', { class: 'page-title' }, t('first.title')));
    card.appendChild(el('p', { class: 'signin-lead' }, t('first.text')));
    code.classList.add('code-input');
    card.appendChild(U.field(t('first.code'), code, { hint: t('first.codeHint'), error: f.errors.code }));
    holder.appendChild(pwField(t('first.pw'), sec, 'np', { key: 'first-pw', onInput: function (v) { refreshStrength(holder, v, 'first-strength'); } }, { hint: t('first.pwHint'), error: f.errors.pw }));
    holder.appendChild(strengthLine(sec.np, 'first-strength'));
    holder.appendChild(pwField(t('first.pw2'), sec, 'np2', { key: 'first-pw2', onEnter: go }, { error: f.errors.pw2 }));
    card.appendChild(holder);
    card.appendChild(U.callout(A.auth.persistent ? 'info' : 'warn', null, el('p', null, t(A.auth.persistent ? 'first.keep' : 'first.memory')), { cls: 'first-keep', icon: A.auth.persistent ? 'check' : 'alert' }));
    card.appendChild(button(t('first.submit'), { variant: 'primary', size: 'lg', key: 'first-go', cls: 'btn-block', onClick: submit }));
    tokenForm(card, false);
  }
  function signOut() {
    var done = function () { U.toast(t('done.signout'), 'ok'); signedOut(); };
    return api('/api/logout', { method: 'POST' }).then(done, function (e) { if (e.status === 401 || e.handled) return; failToast(e, 'err.action'); });
  }

  // ------------------------------------------------- Settings: sign-in, TLS
  // passwordCard: the console password, or (own) that of the account that is signed in.
  function passwordCard(own) {
    var f = A.forms.pwchange || (A.forms.pwchange = { errors: {} });
    var sec = A.secret;
    var card = el('section', { class: 'card set-card', 'data-pwchange': '1', 'aria-labelledby': 'pw-title' },
      el('div', { class: 'set-card-head' }, tileIcon('key', 'info'), el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: 'pw-title' }, t(own ? 'signin.pwLabel' : 'pw.title')), el('p', { class: 'muted small' }, t('pw.intro')))));
    var save = function () {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      var cur = String(sec.pwcur || ''), np = String(sec.pwnew || '');
      f.errors = {};
      if (!cur || !np) f.errors.cur = t('pw.missing');
      else if (own ? np.length < 12 : pwStrength(np) === 'short') f.errors.np = t(own ? 'acct.pwShort' : 'pw.s.short');
      if (f.errors.cur || f.errors.np) { render(); return Promise.resolve(); }
      return api(own ? '/api/me/password' : '/api/password', { method: 'POST', body: { current: cur, new: np } }).then(function () {
        sec.pwcur = ''; sec.pwnew = ''; f.errors = {};
        U.toast(t('pw.saved'), 'ok'); render();
      }, function (e) {
        sec.pwcur = ''; sec.pwnew = '';
        if (e.code === 'wrong_current') f.errors.cur = t('pw.wrongCurrent');
        else if (e.code === 'weak') f.errors.np = e.message;
        else if (e.status === 429) f.errors.cur = t('signin.locked');
        else failToast(e, 'err.action');
        render();
      });
    };
    var holder = el('div', { class: 'pw-grid' });
    var newBox = el('div', { class: 'stack' });
    holder.appendChild(pwField(t('pw.current'), sec, 'pwcur', { key: 'pw-cur', autocomplete: 'current-password' }, { error: f.errors.cur }));
    newBox.appendChild(pwField(t('pw.new'), sec, 'pwnew', { key: 'pw-new', onInput: function (v) { refreshStrength(holder, v, 'pw-strength'); }, onEnter: function () { var b = findKey(A.mainEl, 'pw-save'); if (b) b.click(); } }, { hint: t(own ? 'tf.pwHint' : 'first.pwHint'), error: f.errors.np }));
    newBox.appendChild(strengthLine(sec.pwnew, 'pw-strength'));
    holder.appendChild(newBox);
    card.appendChild(el('form', { class: 'stack', 'data-form': 'pwchange', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      holder, el('div', { class: 'row' }, button(t('pw.save'), { variant: 'primary', key: 'pw-save', onClick: save })),
      own ? null : el('details', { class: 'fold fold-quiet' }, el('summary', null, icon('next', 'fold-icon'), t('set.pwForgotQ')), el('div', { class: 'fold-body' }, el('p', null, t('pw.forgot'))))));
    if (AC.isAdmin() && !own) card.appendChild(adminTokenFold());
    return card;
  }
  // adminTokenFold: renew the admin token (rarely needed: after it was
  // shown where it should not have been, or after an upgrade from a release
  // whose backups held it). The manager never sends the new token: it is
  // written to a file on the manager machine, and that file is named here.
  function adminTokenFold() {
    var f = A.forms.adminTok || (A.forms.adminTok = { file: '' });
    var renew = function () {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      return U.dialog({ title: t('tok.askTitle'), intro: t('tok.askIntro'), lines: [t('tok.askStops'), t('tok.askFile')], icon: 'key', danger: true, confirm: t('tok.renewIt') }).then(function (ok) {
        if (!ok) return;
        return api('/api/manager', { method: 'POST', body: { rotate_admin_token: true } }).then(function (r) {
          if (r && r.signed_out) {
            // This browser was signed in with the old token: sign in again.
            A.tokenRenewed = r.admin_token_file || true; signedOut(); return;
          }
          f.file = (r && r.admin_token_file) || ''; A.folds = A.folds || {}; A.folds['admin-token'] = true;
          U.toast(t('tok.done'), 'ok'); render();
        }, function (e) { failToast(e, 'err.action'); });
      });
    };
    return fold('admin-token', t('tok.q'), [el('p', { class: 'small' }, t('tok.text')),
      f.file ? el('div', { class: 'stack', 'data-admin-token-file': '1', role: 'status' }, el('p', { class: 'small' }, t('tok.where')), U.copyBox(f.file, { label: t('tok.fileLabel') })) : null,
      el('div', { class: 'row' }, button(t('tok.renew'), { variant: 'secondary', size: 'sm', icon: 'refresh', key: 'tok-renew', onClick: renew }))], 'fold-quiet', 'next');
  }
  function loadTLS() {
    A.tlsLoading = api('/api/tls').then(function (r) { A.tls = r; A.tlsErr = null; }, function (e) { A.tlsErr = e; })
      .then(function () { A.tlsLoading = null; requestRender(); });
    return A.tlsLoading;
  }
  function tlsCard() {
    if (!A.tls && !A.tlsLoading && !A.tlsErr) loadTLS();
    var card = el('section', { class: 'card set-card', 'data-tls': '1', 'aria-labelledby': 'tls-title' }, el('h3', { class: 'card-title', id: 'tls-title' }, t('tls.title')));
    if (A.tlsErr) {
      card.appendChild(U.problem(t('tls.loadErr'), A.tlsErr.message, null, [button(t('act.retry'), { variant: 'secondary', onClick: function () { A.tlsErr = null; return loadTLS(); } })]));
      return card;
    }
    if (!A.tls) { card.appendChild(U.skeleton(1, t('load.tls'))); return card; }
    var T = A.tls, f = A.forms.tls || (A.forms.tls = { cert: '', error: null, open: false });
    var sec = A.secret;
    // What the browser gets now, at a glance.
    if (T.custom) {
      var names = (T.names || []).join(', ');
      card.appendChild(el('div', { class: 'set-state tone-' + (T.expired ? 'bad' : 'ok') }, tileIcon(T.expired ? 'alert' : 'lock', T.expired ? 'bad' : 'ok'),
        el('div', { class: 'stack' }, el('p', { 'data-tls-now': 'custom' }, t(T.expired ? 'tls.expired' : 'tls.custom', { names: names, date: C.day(T.not_after) })),
          T.self_signed ? el('p', { class: 'small muted' }, t('tls.selfSigned')) : null)));
    } else card.appendChild(el('div', { class: 'set-state tone-neutral' }, tileIcon('lock', 'neutral'), el('p', { 'data-tls-now': 'builtin' }, t('tls.builtin'))));
    var install = function () {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      var cert = String(f.cert || '').trim(), key = String(sec.tlskey || '').trim();
      if (!cert || !key) { f.error = t('tls.missing'); render(); return Promise.resolve(); }
      f.error = null;
      return api('/api/tls', { method: 'POST', body: { cert: cert, key: key } }).then(function (r) {
        sec.tlskey = ''; f.cert = ''; f.open = false; A.tls = r;
        U.toast(t('tls.installed', { names: (r.names || []).join(', ') }), 'ok'); render();
      }, function (e) { sec.tlskey = ''; f.error = e.message; render(); });
    };
    var back = function () {
      return api('/api/tls', { method: 'DELETE' }).then(function (r) { A.tls = r; U.toast(t('tls.backDone'), 'ok'); render(); }, function (e) { failToast(e, 'err.action'); });
    };
    var area = function (obj, k, key, ph) {
      var a = el('textarea', { class: 'input textarea mono', rows: '4', spellcheck: 'false', autocomplete: 'off', key: key, placeholder: ph });
      a.value = obj[k] || '';
      a.addEventListener('input', function () { obj[k] = a.value; });
      return a;
    };
    var fileButton = function (obj, k, key) {
      var inp = el('input', { type: 'file', class: 'file-input set-file', key: key, accept: '.pem,.crt,.cer,.key,.txt' });
      inp.addEventListener('change', function () {
        var file = inp.files && inp.files[0];
        if (!file || !root.FileReader) return;
        var rd = new root.FileReader();
        rd.onload = function () { obj[k] = String(rd.result || ''); render(); };
        rd.readAsText(file);
      });
      return el('label', { class: 'file-pick small' }, t('tls.file'), inp);
    };
    // The form is folded: most people keep the built-in certificate. It
    // stays open while something is typed in it or after an error.
    var open = f.open || !!f.error || !!f.cert || !!sec.tlskey;
    var fold = el('details', { class: 'fold tls-fold', open: open, 'data-tls-fold': '1' },
      el('summary', { key: 'tls-open' }, icon('next', 'fold-icon'), t('set.tlsOwn')),
      el('form', { class: 'stack tls-form', 'data-form': 'tls', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
        el('div', { class: 'tls-pair' },
          el('div', { class: 'stack' }, U.field(t('tls.cert'), area(f, 'cert', 'tls-cert', '-----BEGIN CERTIFICATE-----'), { hint: t('tls.certHint') }), fileButton(f, 'cert', 'tls-cert-file')),
          el('div', { class: 'stack' }, U.field(t('tls.key'), area(sec, 'tlskey', 'tls-key', '-----BEGIN PRIVATE KEY-----'), { hint: t('tls.keyHint'), error: f.error }), fileButton(sec, 'tlskey', 'tls-key-file'))),
        el('p', { class: 'quiet-line small' }, icon('lock'), t('tls.keyNote')),
        el('div', { class: 'row' }, button(t('tls.install'), { variant: 'primary', key: 'tls-go', onClick: install }))));
    fold.addEventListener('toggle', function () { f.open = fold.open; });
    card.appendChild(fold);
    if (T.custom) card.appendChild(el('div', { class: 'row' }, button(t('tls.back'), { variant: 'secondary', size: 'sm', key: 'tls-back', onClick: back })));
    card.appendChild(el('p', { class: 'quiet-line small', 'data-tls-nodes': '1' }, icon('info'), t('tls.nodes')));
    return card;
  }
  // Named accounts (acct.js), housekeeping (house.js), waves (waves.js).
  var AC = HC.acct.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, waves: { load: function () { return WV.load(); } },
    failToast: function (e, k) { return failToast(e, k); }, tileIcon: tileIcon, pwField: pwField, passwordCard: passwordCard, signedInNow: signedInNow, signOut: signOut });
  // Notifications and cutover hooks (notify.js).
  var NT = HC.notify.make({ A: A, feat: function (x) { return feat(x); }, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); },
    failToast: function (e, k) { return failToast(e, k); }, fold: function (a, b, c, d, e) { return fold(a, b, c, d, e); }, isAdmin: function () { return AC.isAdmin(); } });
  var HS = HC.house.make({ A: A, feat: function (x) { return feat(x); }, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, load: function () { return load(); },
    failToast: function (e, k) { return failToast(e, k); }, back: function (h, l) { return back(h, l); }, download: function (h, n) { return download(h, n); },
    replaceHash: function (h) { return replaceHash(h); }, hashWith: function (p, q) { return hashWith(p, q); }, waves: { list: function () { return WV.list(); } } });
  // How fast copies go, and when (times.js).
  var TM = HC.times.make({ A: A, api: function (p, o) { return api(p, o); }, requestRender: function () { requestRender(); }, load: function () { return load(); }, failToast: function (e, k) { return failToast(e, k); },
    fold: function (a, b, c, d, e) { return fold(a, b, c, d, e); }, isOffline: function () { return isOffline(); }, isAdmin: function () { return AC.isAdmin(); }, browserZone: function () { return HS.browserZone(); }, waves: { list: function () { return WV.list(); }, load: function () { return WV.load(); } } });
  var WV = HC.waves.make({ times: TM, A: A, asSentence: asSentence, hereNote: hereNote, timeField: timeField, finishSays: finishSays, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, go: function (h) { go(h); },
    back: function (h, l) { return back(h, l); }, failToast: function (e, k) { return failToast(e, k); }, isAdmin: function () { return AC.isAdmin(); }, canAct: function () { return AC.canAct(); }, hookFold: function (s, n) { return NT.hookFold(s, n); },
    tabs: function (now) { return feat('app-groups') ? GP.tabs(now) : null; },
    near: { of: function (X, p, w, ids) { return feat('app-groups.together') ? GP.near(X, p, w, ids) : []; }, line: function (l, k, f) { return GP.nearLine(l, k, f); }, choose: function (n, l) { return GP.nearDialog(n, l); } },
    reportLink: function (q) { return RP.link(q); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, table: function (r, o) { return FL.machinesTable(r, o); }, planNotes: function (p, w) { return FL.planNotes(p, w); }, putRightLines: function (d) { return putRightLines(d); }, refreshTable: function () { FL.refresh(); }, notForYou: function () { return AC.notForYou(); },
    scp: { newTarget: function (d) { return SC.newTarget(d); }, fromTarget: function (x, d) { return SC.fromTarget(x, d); }, targetPart: function (f, o) { return SC.targetPart(f, o); }, targetOf: function (f) { return SC.targetOf(f); }, missing: function (f, n) { return SC.missing(f, n); } } });
  // Planning from a list the customer already has (plan.js).
  var PL = HC.plan.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, go: function (h) { go(h); },
    feat: function (x) { return feat(x); }, can: function (x) { return AC.can(x); }, isSource: function (c) { return !!KINDS[c.kind]; }, offline: function () { return isOffline(); },
    hashWith: function (p, q) { return hashWith(p, q); }, replaceHash: function (h) { return replaceHash(h); }, download: function (h, n) { return download(h, n); }, failToast: function (e, k) { return failToast(e, k); },
    addSteps: function () { return addSteps.apply(null, arguments); }, addStep: function (a, b, c) { return addStep(a, b, c); } });
  // Application groups (groups.js): with Waves, no entry of their own.
  var GP = HC.groups.make({ A: A, asSentence: asSentence, dueNow: dueNow, finishSays: finishSays, cardHref: function (n) { return cardHref(n); }, limited: function () { return AC.limited(); }, putRightLines: function (d) { return putRightLines(d); }, hereNote: hereNote, timeField: timeField, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function (d) { requestRender(d); }, go: function (h) { go(h); },
    back: function (h, l) { return back(h, l); }, failToast: function (e, k) { return failToast(e, k); }, canAct: function () { return AC.canAct(); }, limited: function () { return AC.limited(); }, feat: function (x) { return feat(x); },
    reportLink: function (q) { return RP.link(q); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, notForYou: function () { return AC.notForYou(); } });
  // The migration report (report.js): one button on the pages of one machine, a wave, a group and all machines.
  var RP = HC.report.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, back: function (h, l) { return back(h, l); },
    failToast: function (e, k) { return failToast(e, k); }, isAdmin: function () { return AC.isAdmin(); }, canAct: function () { return AC.canAct(); }, offline: function () { return isOffline(); }, fold: function (a, b, c, d, e) { return fold(a, b, c, d, e); },
    hashWith: function (p, q) { return hashWith(p, q); }, replaceHash: function (h) { return replaceHash(h); }, download: function (h, n) { return download(h, n); }, ownDownload: function () { return !!(A.demo || sessionToken()); }, time: function (ms) { return planTime(ms); } });
  // The screens that ask the manager for one page at a time (fleet.js).
  var SC = HC.scp.make({ times: TM, pwHint: function () { return pwHint(); }, A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, load: function () { return load(); }, go: function (h) { go(h); }, feat: function (x) { return feat(x); },
    back: function (h, l) { return back(h, l); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, failToast: function (e, k) { return failToast(e, k); }, destLabel: function (n) { return destLabel(n); }, openByDest: function () { return openByDest(); },
    isAdmin: function () { return AC.isAdmin(); }, certBlock: function (c) { return certBlock(c); }, refusedBlock: function (c) { return refusedBlock(c); }, checkFor: function (k, n, r, c, d, a) { return checkFor(k, n, r, c, d, a); }, checkBadgeFor: function (n, r, c, d) { return checkBadgeFor(n, r, c, d); }, removeConnButton: function (c) { return removeConnButton(c); }, resignButton: function (c) { return resignButton(c); }, removeDestButton: function (d) { return removeDestButton(d); } });
  var FL = HC.fleet.make({ scp: SC, waves: WV, hereNote: hereNote, times: TM, canAct: function () { return AC.canAct(); }, feat: function (x) { return feat(x); }, A: A, inHand: function () { return inHand(); }, sameScreen: function (h) { return sameScreen(h); }, api: function (p, o) { return api(p, o); }, dropJob: function (id) { dropJob(id); }, render: function () { render(); }, requestRender: function () { requestRender(); },
    hashWith: hashWith, replaceHash: replaceHash, failToast: failToast, load: function () { return load(); }, fold: fold, signinHref: signinHref, signinDo: signinDo, signinAsk: signinAsk, isAdmin: function () { return AC.isAdmin(); }, destLabel: destLabel, ownVM: ownVM,
    // One VM, the way it always was: Migrate, then its set-up form.
    vmAction: function (c, v) {
      if (v.added) return addedCell(c, v);
      if (v.blocked) return el('span', { class: 'small muted', 'data-vm-blocked': v.blocked }, t(v.blocked));
      return button(t('vs.add'), { variant: 'secondary', size: 'sm', icon: 'arrow', cls: 'add-migrate', key: 'vs-add-' + v.ref, onClick: function () {
        if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return null; }
        return HC.hcisrc.asked(function (word) { return api('/api/connections/' + enc(c.name) + '/attach?vm=' + enc(v.ref) + '&name=' + enc(v.name) + (word ? '&disk_may_move=yes' : ''), { method: 'POST' }); }, v.name).then(function (r) {
          if (!r) return null;
          U.toast(t('vs.adding', { vm: v.name }), 'ok');
          // A second VM chosen soon after the first: the person is adding
          // several, so the page stays.
          var many = A.attachAt && Date.now() - A.attachAt < 20000;
          A.attachAt = Date.now();
          A.goAfterAttach = many ? null : { conn: c.name, ref: v.ref, name: v.name };
          // Looked for by name until it reports in (attachWatch, lean console).
          A.attached = (A.attached || []).filter(function (x) { return Date.now() - x.at < 120000; }).concat([{ name: v.name, at: Date.now() }]);
          var V = (A.forms.inv || {})[c.name], again = function () { load(); if (V && V.reload) V.reload(false); };
          root.setTimeout(again, 2500); root.setTimeout(again, 6000); again();
        }, function (e) { failToast(e, 'err.action'); });
      } });
    },
    onSummary: function (s) {
      renderBanner(); // the summary says the manager's version: an upgrade under this page is told
      var lean = leanRoute();
      if (lean === 'today') { requestRender(); return; }
      var sub = A.mainEl && A.mainEl.querySelector('[data-sum-total]');
      if (!sub || lean !== 'table') return;
      if (!s.total !== (sub.getAttribute('data-sum-total') === '0')) requestRender(); // the first machine, or none any more
      else { sub.setAttribute('data-sum-total', String(s.total)); sub.textContent = subOf(s.total); }
    } });
  // ----------------------------------------------------------------- boot
  var DEMO_SCALE = 3000;
  function boot() {
    var search = String(loc.search || '');
    var demoHash = /^#demo\b/.test(loc.hash || '');
    var demo = /[?&]demo=1\b/.test(search) || demoHash;
    // The page has the demo's scripts only when its address asks for them.
    if (demo && !HC.demo && !/[?&]demo=1\b/.test(search)) { loc.replace(loc.pathname + (search ? search + '&' : '?') + 'demo=1'); return; }
    var lang = store('lang') || (/^th\b/i.test((root.navigator && root.navigator.language) || '') ? 'th' : 'en');
    HC.setLang(lang === 'th' ? 'th' : 'en');
    doc.documentElement.setAttribute('lang', HC.lang());
    applyTheme();
    if (demo) {
      var nm = /[?&]n=(\d+)/.exec(search);
      // The demo a person opens is a migration of enterprise size
      // (DEMO_SCALE machines, sites, clusters, a hundred destinations); the
      // small fixtures stay behind a parameter: all=1 (every state), day=1
      // (a working day), n=N, first=1, signin=1.
      var sc = /[?&]scale=(\d+)/.exec(search);
      var small = nm || /[?&](all|day|first|signin)=1\b/.test(search);
      // The small fixtures read the whole state (their tests look at every
      // job); the enterprise demo reads as a console of the manager does (lean).
      A.demoFull = !!small && !/[?&]lean=1\b/.test(search);
      A.demo = HC.demo.create({ scale: sc ? Math.min(+sc[1], 20000) : small ? null : DEMO_SCALE, count: nm ? +nm[1] : null, day: !nm && !/[?&]all=1\b/.test(search),
        signin: /[?&]signin=1\b/.test(search), first: /[?&]first=1\b/.test(search), memory: /[?&]memory=1\b/.test(search), nolog: /[?&]nolog=1\b/.test(search),
        collector: (/[?&]collector=([\w-]+)/.exec(search) || [])[1] || '' });
      // licence=20: the licence of the vCenter ends in so many days (-3: ended three days ago).
      var lic = /[?&]licence=(-?\d+)/.exec(search);
      if (lic && A.demo.world.licenceSeed) A.demo.world.licenceSeed(+lic[1]);
      // record=wrong: one machine whose source's record missed blocks.
      if (/[?&]record=wrong\b/.test(search) && A.demo.world.recordWrongSeed) A.demo.world.recordWrongSeed();
      // claim=1: one machine whose new VM is claimed by a second machine (round 11).
      if (/[?&]claim=1\b/.test(search) && A.demo.world.claimSeed) A.demo.world.claimSeed();
      // cert=changed: a platform showed another certificate (round 10).
      if (/[?&]cert=changed\b/.test(search) && A.demo.world.certChangedSeed) A.demo.world.certChangedSeed();
      // legacy=1: the notice after an upgrade to install codes (round 11).
      if (/[?&]legacy=1\b/.test(search)) {
        var end = new Date(Date.now() + 7 * 86400e3).toISOString(), endAt = end.slice(0, 16).replace('T', ' ') + ' UTC';
        A.demo.world.notices = [{ id: 'legacy-install', until: end,
          text: 'Install commands copied before this update stop working on ' + endAt + '. Machines already added are not affected. For a new one, copy the command again from Add a machine.',
          text_th: 'คำสั่งติดตั้งที่คัดลอกไว้ก่อนอัปเดตนี้จะใช้ไม่ได้ตั้งแต่ ' + endAt + ' เครื่องที่เพิ่มไว้แล้วไม่ได้รับผลกระทบ สำหรับเครื่องใหม่ ให้คัดลอกคำสั่งอีกครั้งจากหน้า เพิ่มเครื่อง' }];
      }
      // SCP pools, tenants and mapping rules: in the enterprise demo, and with scp=1.
      if ((!small || /[?&]scp=1\b/.test(search)) && A.demo.world.scpSeed) A.demo.world.scpSeed();
      // Waves, accounts, the audit record: in the enterprise demo, and with ops=1.
      var dw = A.demo.world;
      if (!small || /[?&]ops=1\b/.test(search)) { dw.wavesSeed(); dw.groupsSeed(); dw.accountsSeed(); dw.auditSeed(); }
      dw.netSeed();
      // An older manager (old=1); a named account (as=noi, as=lek).
      if (/[?&]old=1\b/.test(search)) dw.old = true;
      var as = /[?&]as=([a-z]+)/.exec(search);
      if (as) { dw.accountsSeed(); dw.session = dw.accounts[as[1]] || null; dw.sessionEnds = Date.now() + 12 * 3600000; }
      if (demoHash) replaceHash('#/');
      if (!/[?&]demo=1\b/.test(search) && root.history && root.history.replaceState) {
        try { root.history.replaceState(null, '', loc.pathname + (search ? search + '&' : '?') + 'demo=1' + (loc.hash && !demoHash ? loc.hash : '#/')); } catch (e) { /* ignore */ }
      }
    }
    for (var _i = 0, evs = ['mousedown', 'touchstart']; _i < evs.length; _i++) doc.addEventListener(evs[_i], function () { A.pressing = Date.now(); }, true);
    ['mouseup', 'touchend', 'touchcancel'].forEach(function (ev) {
      doc.addEventListener(ev, function () { root.setTimeout(function () { A.pressing = false; flush(); }, 150); }, true);
    });
    doc.addEventListener('focusout', function () { root.setTimeout(flush, 0); });
    var col = root.matchMedia && root.matchMedia(ONE_COLUMN);
    if (col && col.addEventListener) col.addEventListener('change', function () { requestRender(true); });
    // A menu that closes, text that is no longer marked: what waited is drawn.
    doc.addEventListener('toggle', function () { root.setTimeout(flush, 0); }, true);
    doc.addEventListener('selectionchange', function () { A.markedAt = Date.now(); root.setTimeout(flush, 0); });
    doc.addEventListener('click', function () { if (Date.now() - (A.markedAt || 0) > 500) A.markedAt = 0; }, true); // not the click that ends the marking
    ['click', 'keydown', 'change', 'input'].forEach(function (ev) { doc.addEventListener(ev, function () { A.actedAt = Date.now(); }, true); });
    // A fold slides open when a person opens it (app.css: .is-toggled),
    // not each time the page redraws an open one.
    doc.addEventListener('click', function (e) {
      var n = e.target;
      while (n && n.tagName && String(n.tagName).toLowerCase() !== 'summary') n = n.parentNode;
      var d = n && n.parentNode;
      if (d && d.classList && String(d.tagName).toLowerCase() === 'details') d.classList.add('is-toggled');
    }, true);
    doc.addEventListener('keydown', function (e) { if (e.key === 'Escape') root.setTimeout(flush, 0); });
    root.addEventListener('hashchange', function () {
      // Leaving a screen forgets any password typed there.
      Object.keys(A.secret).forEach(function (k) { A.secret[k] = ''; });
      // A link opened while signed out is where the sign-in leads.
      if (A.signedIn === false && !/^#\/?signin/.test(loc.hash || '')) A.after = loc.hash || '#/';
      if (A.signedIn && upgradedUnder()) { reloadPage(); return; }
      render();
      entered();
    });
    root.addEventListener('online', function () { load(); });
    render();
    // A named account must be known before anything is read: it may not
    // read the whole state. The admin's browser session goes on at once.
    if (sessionToken() || (A.demo && A.demo.world.session)) { AC.loadMe().then(function () { start(); loadCaps(); }, function () { render(); }); return; }
    AC.loadMe().then(function () { loadCaps(); requestRender(); }, function () {});
    start();
  }
  function start() {
    // All machines and Today draw from the manager's summary and one page
    // of rows; the whole state comes after, for the rest of the page.
    var lean = leanRoute(parseRoute());
    if (lean === 'table' || lean === 'today' || lean === 'wave') {
      FL.loadSummary().then(function () {
        if (!A.summary) { load().then(function () { if (A.signedIn) startLive(); }); return; }
        A.signedIn = true; startLive(); requestRender();
        root.setTimeout(function () { if (!A.S) load(); }, lean === 'today' ? 0 : 1500);
      });
    } else load().then(function () { if (A.signedIn) startLive(); });
  }

  HC.appInternals = { parseRoute: parseRoute, story: story, waitsFor: waitsFor, render: render, setLang: setLang, load: load, perform: perform, connState: connState, shortStatus: shortStatus, FL: FL, plainText: C.plainText };
  if (doc.readyState === 'loading') doc.addEventListener('DOMContentLoaded', boot); else boot();
})(typeof window !== 'undefined' ? window : globalThis);
