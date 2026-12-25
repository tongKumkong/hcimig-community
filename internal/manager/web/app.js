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
      throw e;
    });
    var init = { method: o.method || 'GET', headers: { 'X-Hcimig': '1' }, credentials: 'same-origin', cache: 'no-store' };
    // A named account signs in with a token (docs Accounts); the admin's
    // browser session is its cookie.
    var tok = sessionToken();
    if (tok) init.headers.Authorization = 'Bearer ' + tok;
    // Job names are in the zone of whoever asks (docs: time zone).
    if (o.method === 'POST' && /^\/api\/jobs(\/batch)?$/.test(path) && HS.browserZone()) init.headers['X-Hcimig-TZ'] = HS.browserZone();
    if (/^\/api\/plans(\/|\?|$)/.test(path) && o.method === 'POST' && HS.browserZone()) init.headers['X-Hcimig-TZ'] = HS.browserZone(); // times in a list without a zone
    if (o.body !== undefined) { init.headers['Content-Type'] = 'application/json'; init.body = JSON.stringify(o.body); }
    // A file as it is (a list of machines, plan.js).
    if (o.raw !== undefined) { init.headers['Content-Type'] = 'application/octet-stream'; init.body = o.raw; }
    return root.fetch(path, init).then(function (r) {
      return r.json().catch(function () { return {}; }).then(function (j) {
        if (r.status === 401 && !/^\/api\/(login|setup|auth)$/.test(path)) {
          signedOut();
          var e = new Error(t('auth.expired')); e.status = 401; e.handled = true; throw e;
        }
        if (!r.ok) { var e2 = new Error(C.plainText(j.error || r.statusText || String(r.status))); e2.status = r.status; e2.code = j.code || ''; e2.url = j.url || ''; e2.vm = j.vm || ''; e2.command = j.command || ''; e2.job = j.job || ''; e2.jobs = j.jobs || null; throw e2; }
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
      return el('div', { 'data-signin-fail': key, 'data-is-scp': '1' }, U.callout('info', t('signin.isScp.title'), [el('p', null, t('signin.isScp.text')),
        el('p', { class: 'server-text small' }, msg),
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
  // The migration report (GET /api/migration-report): a page to keep, print
  // or send to the owner of the machines. For one machine (its page) or for
  // all of them (the list); as a page or, for all, as a CSV for a spreadsheet.
  function reportLink(o) {
    o = o || {};
    var q = [];
    if (o.job) q.push('job=' + enc(o.job));
    if (o.wave) q.push('wave=' + enc(o.wave));
    if (o.app_group) q.push('app_group=' + enc(o.app_group));
    // tz: this browser's offset from UTC in minutes, so the report's times
    // are the reader's and not the manager's.
    // cards: the CSV with one line per network card (the hand-off record).
    if (o.cards) q.push('format=csv', 'rows=cards'); else if (o.csv) q.push('format=csv'); else q.push('lang=' + HC.lang(), 'tz=' + (-new Date().getTimezoneOffset()));
    var a = el('a', { class: 'btn btn-' + (o.variant || 'secondary') + ' btn-sm', href: '/api/migration-report?' + q.join('&'), download: '',
      'data-report': o.cards ? 'cards' : o.csv ? (o.wave ? 'wave-csv' : 'csv') : o.job ? 'machine' : o.wave ? 'wave' : o.app_group ? 'group' : 'all', title: t(o.cards ? 'report.cardsHint' : o.csv ? 'report.csvHint' : 'report.hint') },
      icon('download'), el('span', { class: 'btn-label' }, o.label || t(o.csv ? 'report.csv' : o.job ? 'report.one' : o.wave ? 'report.wave' : 'report.all')));
    if (A.demo || sessionToken()) a.addEventListener('click', function (e) { e.preventDefault(); download(a.getAttribute('href'), o.cards ? 'migration-cards.csv' : o.csv ? 'migration-report.csv' : ''); });
    return a;
  }
  // exportMenu: the two ways to take the list out (a page to read or
  // print, a CSV for a spreadsheet) behind one button: they were two
  // buttons side by side in the head of All machines.
  function exportMenu() {
    return U.more(t('report.export'), [reportLink({ variant: 'quiet', label: t('report.menu.page') }), reportLink({ csv: true, variant: 'quiet', label: t('report.menu.csv') }),
      reportLink({ cards: true, variant: 'quiet', label: t('report.menu.cards') })], { key: 'export' });
  }
  // planTime: the planned cutover's date and time as this browser shows it.
  function planTime(ms) {
    return new Date(ms).toLocaleString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { year: 'numeric', month: 'short', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });
  }
  // buildOf: the build of the manager this page talks to ('' until known).
  function buildOf() { return (A.S && A.S.options && A.S.options.version) || ''; }
  function diagNote(where) {
    return el('div', { class: 'diag-note', 'data-diag-note': where || '1' }, el('div', { class: 'row' }, diagLink({ where: where })), el('p', { class: 'muted small' }, t('diag.hint')));
  }

  // --------------------------------------------------------- state load
  function load() {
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
      A.M = C.model(A.S); A.ctx = null; A.dataSig = stateSig(A.S);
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
    var full = {};
    var was = A.slimJobs || {};
    A.slimJobs = {};
    ((A.S && A.S.jobs) || []).forEach(function (j) { if (!was[j.id] && j.passes) full[j.id] = j; });
    (s.jobs || []).forEach(function (j) {
      if (j.passes || j.pass_count == null) return;
      var f = full[j.id];
      if (f && (f.passes || []).length === j.pass_count) { j.passes = f.passes; j.log = f.log; j.memo = f.memo; return; }
      j.passes = j.last_pass ? [j.last_pass] : []; A.slimJobs[j.id] = 1;
    });
    (s.jobs || []).forEach(function (j) { keep[j.id] = 1; if (j.progress) A.rates.update(j.id, j.progress, now); });
    A.rates.forget(keep);
    A.S = s; A.M = C.model(s); A.ctx = null;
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
      out.push(j.id, j.name, j.state, j.detail, j.destination, j.receiver, j.interval_min, j.next_sync, j.retry_at, j.retry_no, j.failed_step, j.queued_at, j.queued_behind,
        j.start_destination, j.not_adapted, j.keep_agent, j.auto_start, j.then_cutover, j.cutover_ordered, j.cutover_waits, j.source_wait, j.collector_wait, j.reader_wait, j.stopping, j.source_after, j.adapting, j.provisioned_at, j.limit_mbps, j.keep_mac, j.freeze, j.path,
        jsig(j.cutover_plan), j.plan_wait || '', j.plan_held || '', jsig(j.plan_missed), jsig(j.cutover_forecast), jsig(j.tracking_fail), jsig(j.target), jsig(j.scp), j.paused, j.wave, jsig(j.guest_cleanup), jsig(j.params), jsig(j.disks), jsig(j.disks_left), j.vm ? j.vm.id : '', ps.length, jsig(lp), j.progress ? j.progress.phase || '+' : '-', (j.log || []).length,
        jsig(j.heard), jsig(j.claimed), jsig(j.unreadable), jsig(j.one_moment), jsig(j.host_clock), jsig(j.record_wrong), j.tools, j.tools_seen, jsig(j.old_tools), jsig(j.room_wait), jsig(j.source_down), j.source_back_asked ? 1 : 0, C.heldSource(j));
    });
    (S.nodes || []).forEach(function (n) {
      out.push(n.id, n.name, n.kind, n.online, n.job_id, n.via, n.version, n.remote, n.wan, jsig(n.removal), jsig(n.ips), jsig(n.disk_mb), jsig(n.disk_data), jsig(n.status), n.machine ? n.machine.os : '', n.service, jsig(n.updating), n.set_back ? '1' + n.set_back.before : '');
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
    var was = A.signedIn;
    // A named account's session ended (12 hours, or a restart of the
    // manager): back to the sign-in, then to the same page.
    if (sessionToken() || (A.me && !A.me.break_glass)) A.sessionEnded = was === true;
    sessionToken(null); A.me = null; A.waves = null; A.wave = null; A.summary = null; A.sumSig = null; A.fleet = null;
    if (was !== false && !/^#\/?signin/.test(loc.hash || '')) A.after = loc.hash || '#/';
    A.signedIn = false; A.S = null; A.M = null; A.stateOf = null; stopLive();
    if (A.stateTimer) { root.clearTimeout(A.stateTimer); A.stateTimer = null; } // nothing is read any more
    if (was !== false) { A.auth = null; A.tls = null; render(); }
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
    if (lean === 'table') { FL.refresh(); FL.loadSummary(); return; }
    // Without the jobs the shell changes little: read now and then.
    var every = A.lean ? 15000 : 2000;
    if (lean === 'today') { FL.loadSummary(); if (A.lean) todayJobs(true); stateEvery(every); return; }
    if (lean === 'machine') { refreshJob(A.route.id); if (!AC.limited()) stateEvery(every); return; }
    if (lean === 'group') { GP.changed(A.route); if (!AC.limited()) stateEvery(15000); return; }
    if (lean === 'wave') { WV.changed(A.route); FL.refresh(); if (!AC.limited()) stateEvery(5000); return; }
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
      A.M = C.model(s); A.ctx = null; A.dataSig = stateSig(s);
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
      destinations: 'nav.destinations', destNew: 'nav.destinations', destEdit: 'nav.destinations', signin: 'signin.title', settings: 'nav.settings' }[r.name] || 'nav.today';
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
  // the sign-in page, once in the first-run steps, and in the footer of
  // every page. Where to get help is the manager's to say (help, when the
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
  function navActive(r, id) {
    if (id === 'today') return r.name === 'today';
    if (id === 'machines') return r.name === 'machines' || r.name === 'machine' || r.name === 'setup';
    if (id === 'waves') return /^wave|^group/.test(r.name);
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
    var h = el('div', { class: 'topbar-inner' },
      el('a', { class: 'brand', href: '#/', 'aria-label': t('nav.home') }, el('span', { class: 'brand-mark', 'aria-hidden': 'true' }, icon('next')), el('span', { class: 'brand-name' }, 'hcimig')),
      signed && buildOf() ? el('span', { class: 'brand-build muted small hide-sm', 'data-build': buildOf(), key: 'hdr-build', title: t('diag.build', { version: buildOf() }) }, buildOf()) : null,
      A.demo ? el('span', { class: 'demo-badge', title: t('demo.tip') }, t('demo.badge')) : null,
      signed ? el('nav', { class: 'mainnav', 'aria-label': t('nav.label') }, navItems().map(function (n) {
        return el('a', { href: n[1], class: 'mainnav-link', 'aria-current': navActive(r, n[0]) ? 'page' : null, key: 'nav-' + n[0] }, t(n[2]));
      })) : el('span', { class: 'spacer' }),
      el('div', { class: 'topbar-tools' },
        signed ? statusPill() : null,
        signed ? AC.headerChip() : null,
        signed && mayAdd() ? U.linkButton(t('act.add'), '#/add', { variant: 'primary', size: 'sm', icon: 'plus', cls: 'hide-sm hdr-add', key: 'hdr-add', title: t('act.add') }) : null,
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
      replace(A.tabbarEl, el('div', { class: 'tabbar-inner' }, navItems().concat(mayAdd() ? [['add', '#/add', 'nav.add', 'plus']] : []).map(function (n) {
        return el('a', { href: n[1], class: 'tab', 'aria-current': navActive(r, n[0]) ? 'page' : null }, icon(n[3]), el('span', null, t(n[2])));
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
      case 'archive': return { name: 'archive', q: q };
      case 'audit': return { name: 'audit', q: q };
      case 'signin': return { name: 'today', q: q };
      default: return { name: 'notfound', q: q };
    }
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
    if (!A.S && r.name === 'machines' && leanRoute(r) === 'table') return machinesScreen(r);
    if (!A.S && r.name === 'today' && A.summary) return todayScreen();
    if (!A.S) {
      if (A.bootError) return el('div', { class: 'page' }, U.problem(t('conn.bannerTitle'), A.bootError.message, t('conn.firstTodo'),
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
    var d = A.S && (A.S.destinations || []).filter(function (x) { return x.name === name; })[0];
    return d && d.driver === 'manual' ? t('dest.manualShort') : name;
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
  // tw: the text for a machine that goes into SCP when there is one
  // (key + '.scp'): what a person does next is done in SCP, not on HCI.
  function tw(key, j, v) { return intoPool(j) && HC.hasText(key + '.scp') ? t(key + '.scp', v) : t(key, v); }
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
    var s = t(it.claimed ? claimKey(it, 'status.claimed') : it.status === 'src-down' ? 'status.src-down' : it.status === 'done' && it.job && it.job.not_adapted === 'asked' ? 'status.done-asis' : it.status === 'done' && it.job && it.job.not_adapted ? 'status.done-unadapted' : it.retrying ? 'status.retrying' : it.planAt ? 'status.planned' : it.status === 'done' && it.job && it.job.scp && it.job.scp.state === 'done' ? 'status.done.scp' : 'status.' + (waitsAs(it) || it.status));
    // Cut over: what the check after it says, in the same words everywhere.
    var c = it.status === 'done' && it.job && it.job.check;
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
  function checkState(c) { return c.state === 'look' ? 'look' : c.state === 'checked' ? 'checked' : 'pending'; }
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
  // (checked, not checked yet, needs a look with the sentence why), and
  // behind a fold what each statement rests on, as the manager wrote it.
  // said: the story above already carries the state and its reason.
  function checkLine(it, said) {
    var j = it.job, c = j && j.state === 'done' && j.check;
    if (!c) return null;
    var st = checkState(c), tone = { checked: 'ok', done: 'neutral', look: 'warn', unknown: 'neutral' };
    var rows = (c.rows || []).map(function (r) {
      return el('li', { 'data-check-row': r.key, 'data-check-row-state': r.state }, el('strong', null, t('check.row.' + r.key)), ' ',
        U.badge(tone[r.state] || 'neutral', t('check.rowState.' + (tone[r.state] ? r.state : 'unknown'))), ' ', el('span', { class: 'server-text' }, C.managerText(r.text)));
    });
    return el('div', { class: 'stack', 'data-check': st },
      said ? null : el('p', { class: 'plan-note' + (st === 'look' ? ' tone-warn' : '') }, icon(st === 'checked' ? 'check' : st === 'look' ? 'alert' : 'clock'),
        el('span', null, el('strong', null, t('check.' + st)), c.why ? ': ' : '', c.why ? el('span', { class: 'server-text' }, C.managerText(c.why)) : null, st === 'pending' ? ' ' + t('check.pending.note') : '')),
      rows.length ? fold('check-' + j.id, t('check.rows.title'), el('ul', { class: 'small stack', 'data-check-rows': String(rows.length) }, rows), 'fold-quiet') : null);
  }
  function progressText(it, eta) {
    var p = it.job.progress;
    if (p && p.phase === 'opening' && p.opening) return t('prog.opening', { what: p.opening });
    if (!p || !p.total_size) return t('prog.starting');
    if (p.phase === 'finalizing') return t('prog.finalizing');
    var kind = it.status === 'cutting-over' ? 'prog.kind.final' : it.stage.okPass ? 'prog.kind.changes' : 'prog.kind.first';
    var base = t('prog.line', { kind: t(kind), done: C.size(p.total_done), total: C.size(p.total_size) });
    if (isOffline()) return t('prog.lastKnown', { line: base, time: C.clock(A.lastOK) });
    if (eta.stalled) return t('prog.stalled', { line: base });
    if (eta.left != null) return t('prog.withEta', { line: base, left: C.duration(eta.left) });
    return base;
  }
  function etaOf(it) { return A.rates.eta(it.id, it.job.progress, Date.now(), it.job.left_s); }

  // planHeldBody: which plan will not start: the machine's own, with its time,
  // or that of its application group.
  // STOP: between two sentences put together here. Thai has no full stop.
  function STOP() { return HC.lang() === 'th' ? ' ' : '. '; }
  function planHeldBody(j, now) {
    return C.planned(j) ? t('story.planHeld.body', { at: planTime(C.planned(j)), when: C.when(j.cutover_plan, now) }) : t('story.planHeld.group', { group: j.app_group || '' });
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
        if (C.lateStart(A.S, j, now)) s.todo = t('story.starting.late', { time: C.duration((now - since) / 1000) }) + (canRestart(it) ? ' ' + t('story.starting.restart') : '');
        // Save and start: the manager is creating the VM itself.
        if (j.state === 'new') { s.title = t('story.creating.title'); s.body = t('story.creating.body', { dest: destLabel(j.destination) }); }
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
        s.body = q.kind === 'cluster' ? t('story.queued.cluster', { name: q.of || '?', n: hostTakes(it) })
          : t(lastPaused(j) ? 'story.queued.paused' : q.of ? 'story.queued.body' : 'story.queued.for', { name: q.of, what: q.what }) + (q.kind === 'host' ? ' ' + queueRule(it) : '');
        break;
      case 'copying-first': case 'copying': case 'cutting-over':
        s.title = t('story.' + it.status + '.title');
        s.body = t(it.status === 'cutting-over' ? 'story.cutting.body' : it.job && it.job.then_cutover ? 'story.catchUp.body' : 'story.copying.body');
        // Its part of the cutover is over: it waits for the rest of its
        // application group, and is started in its turn.
        if (j.group_wait) { s.title = t('ag.story.waitTitle'); s.body = t('ag.story.waitBody', { group: j.app_group || '' }); }
        break;
      case 'synced':
        s.title = t('story.synced.title');
        s.body = j.interval_min > 0
          ? t('story.synced.sched', { time: lp ? C.clock(lp.start) : '—', every: inSentence(C.intervalText(j.interval_min)), next: C.clock(j.next_sync) || '—' })
          : t('story.synced.manual', { time: lp ? C.clock(lp.start) : '—' });
        if (lp && lp.seconds) s.extra = t('story.synced.last', { changed: C.size(lp.changed), took: C.duration(lp.seconds) });
        if (it.planAt) { s.body = t('plan.note', { at: planTime(it.planAt), when: C.when(j.cutover_plan, now) }); s.extra = null; s.planSaid = true; }
        if (C.cutOrdered(j)) { s.body = t('cut.ordered', { at: planTime(C.cutOrdered(j)) }); s.extra = null; }
        break;
      case 'plan-held':
        s.title = t('story.planHeld.title');
        s.body = planHeldBody(j, now);
        s.server = C.managerText(j.plan_held);
        s.todo = t('story.planHeld.todo');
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
      case 'failed':
        if (C.wentBack(j)) {
          // A person went back after the cutover: what was done, and what
          // is left for a person, in the manager's words.
          s.title = t('back.done.title');
          // left_off: the source was off before the cutover and was left
          // off, not something hcimig failed to do.
          var bk = j.back.by_hand ? 'Hand' : (j.back.left_off ? 'LeftOff' : '');
          s.body = t('back.done.body' + bk);
          s.server = C.managerText(j.detail) || null;
          s.todo = t('back.done.todo' + bk) + STOP().replace('.', '') + t(j.back.reimaged ? 'back.done.againNow' : 'back.done.again');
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
        if (why) {
          // Another program (a backup, as a rule) is at work on the source:
          // the copy, or the cutover, waits for it. Or the snapshot it was
          // read from went away: the source is opened anew. Or its SCP does not
          // answer, for which no copy is given up. Or the source's
          // record of its writes failed during a final copy. Or the VM is on
          // another Hyper-V host now, and is looked for there. Or it is a PC
          // that is asleep or switched off: no time to name for that.
          s.title = t(why + '.title');
          s.body = j.retry_why === 'away' ? t('story.srcOff.body', { src: src || it.name, ago: C.ago(it.src ? it.src.last_seen : 0, now) }) : retryText(j);
          s.server = waitSaid(j);
          s.todo = t(why + '.todo');
          break;
        }
        if (retryPending(j)) {
          // A network failure the manager retries by itself: say when, not "something went wrong".
          s.title = t('story.retry.title');
          s.body = retryText(j);
          // More than a lost connection is known (its reader was killed): in the manager's words.
          if (j.detail && !/^connection lost/.test(j.detail)) s.server = C.managerText(j.detail);
          s.todo = t('story.retry.todo');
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
          var hsrc = srcSaid(j, { off: 'off', 'net-off': 'net-off', 'was-off': 'was-off' }[hh.source]);
          s.body = hh.why === 'silent' ? t('story.hookhold.silent', { where: hh.where || '', answer: hh.answer || '', src: hsrc }) : t('story.hookhold.refused', { where: hh.where || '', status: hh.status || 0, answer: hh.answer ? ': ' + hh.answer : '', src: hsrc });
          s.todo = t('story.hookhold.todo');
          break;
        }
        if (j.source_hold && j.source_hold.why === 'address') {
          // The final copy is complete; nothing was switched or started,
          // because an address of the source answers on the new VM's
          // network. Who answers is said, and whether it is the source.
          var ha = j.source_hold.addrs || [], own = ha.length > 0 && ha.every(function (x) { return x.source; });
          s.title = t('story.addr.title');
          s.body = t(own ? 'story.addr.own' : 'story.addr.other', { src: src || it.name, who: ha.map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', ') }) + (ha.some(function (x) { return x.lease === 'same'; }) ? ' ' + t('story.addr.same') : '') + ' ' + srcSaid(j);
          s.todo = j.source_hold.looking ? t('story.addr.looking') : t(own ? 'story.addr.todoOwn' : 'story.addr.todoOther');
          break;
        }
        if (j.source_hold && j.source_hold.why === 'adapt') {
          // Nothing was switched or started: the adaptation says that the
          // copied system does not start there, cannot tell, or would not
          // see all its disks.
          var sees = j.source_hold.starts === 'disks';
          s.title = t(j.source_hold.starts === 'no' ? 'story.adapt.no' : sees ? 'story.adapt.disks' : 'story.adapt.unknown');
          s.body = t('story.adapt.body', { why: j.source_hold.reason || '-' }) + ' ' + srcSaid(j);
          s.todo = t(sees ? 'story.adapt.todoDisks' : 'story.adapt.todo');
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
            s.todo = t('story.hold.autoSvc') + ' ' + t(C.keepsDC(j) ? 'story.hold.todoSvcDC' : 'story.hold.todoSvc');
            break;
          }
          if (sh.too_late) {
            s.title = t('story.hold.titleLate');
            s.body = t('story.hold.late', { src: who.src, off: C.clock(sh.too_late.off), worked: C.duration(sh.too_late.seconds) });
            s.todo = t(runs ? 'story.hold.todoLateRuns' : 'story.hold.todoLate');
            break;
          }
          s.title = t(runs ? 'story.hold.titleRuns' : hn ? 'story.hold.titleNet' : 'story.hold.title');
          s.body = t(runs ? 'story.hold.runs' : sh.why === 'failed' ? (hn ? 'story.hold.failedNet' : 'story.hold.failed') : sh.why === 'answers' ? 'story.hold.answers' : sh.untaken ? 'story.hold.untaken' : hn ? 'story.hold.silentNet' : 'story.hold.silent', who);
          if (sh.answers && !sh.quiet_since) s.body += ' ' + t('story.hold.seen', { time: C.clock(sh.answers.at), addr: sh.answers.addr, port: sh.answers.port });
          if (back) s.body += ' ' + back;
          s.todo = t(runs ? 'story.hold.todoRuns' : hn ? 'story.hold.todoNet' : 'story.hold.todo');
          if (sh.quiet_since && sh.starts_at) s.todo += ' ' + t('story.hold.quiet', { since: C.clock(sh.quiet_since), at: C.clock(sh.starts_at) });
          else if (sh.again && !sh.untaken || sh.watched) s.todo += ' ' + t(runs ? 'story.hold.autoRuns' : 'story.hold.auto');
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
          s.todo = t(j.freeze ? 'story.mixed.todoPaused' : 'story.mixed.todo') + (it.src ? ' ' + t(C.sourceNow(it), { src: it.src.name || it.name }) : '');
          break;
        }
        // What stopped: the making of the new VM, the cutover, a copy, or what comes before the first one.
        s.title = t(!j.vm && /^provision\./.test(j.failed_step || '') ? 'story.createFailed.title' : it.stage.at >= 4 ? 'story.failedCut.title' : (j.passes || []).length ? 'story.failed.title' : 'story.failedStart.title');
        // "Everything copied so far is kept" only when a copy was ever started.
        s.body = t((j.passes || []).length ? 'story.failed.body' : 'story.failed.none');
        s.server = C.managerText(j.detail) || null;
        s.todo = failedTodo(it);
        // A cutover that failed: the first question is whether users are down.
        if (it.stage.at >= 4 && it.src) s.todo += ' ' + t(C.sourceNow(it), { src: it.src.name || it.name });
        if (j.interval_min > 0 && !C.isZeroTime(j.next_sync) && it.actions.some(function (a) { return a.id === 'sync' && a.primary; })) s.extra = t('story.failed.auto', { time: C.clock(j.next_sync) });
        break;
      case 'src-offline':
        s.title = t('story.srcOff.title');
        s.body = t('story.srcOff.body', { src: src || it.name, ago: C.ago(it.src.last_seen, now) });
        s.todo = srcOffTodo(it);
        setBackStory(s, it.src, now);
        if (j.state === 'failed' && j.detail) s.server = C.managerText(j.detail);
        if (retryPending(j)) { s.server = null; s.extra = retryText(j); }
        break;
      case 'rcv-offline':
        s.title = t('story.rcvOff.title');
        s.body = t('story.rcvOff.body', { vm: rcv, ago: C.ago(it.rcv.last_seen, now) });
        s.iso = it.manual;
        s.todo = tw('story.rcvOff.todo', j) + (canRestart(it) ? ' ' + t('story.rcvOff.restart') : it.manual ? ' ' + t('story.rcvOff.hand') : '');
        if (j.state === 'failed' && j.detail) s.server = C.managerText(j.detail);
        if (retryPending(j)) { s.server = null; s.extra = retryText(j); }
        break;
      case 'done':
        s.title = t('story.done.title');
        s.body = t('story.done.body');
        // Copied and switched, but the adaptation could change nothing.
        if (j.not_adapted === 'asked') {
          // Left as it is by choice (a physical machine, a system that may go back): no fault.
          s.title = t('story.asis.title');
          s.body = t('story.asis.body');
        } else if (j.not_adapted) {
          s.title = t('story.unadapted.title');
          s.body = t(j.not_adapted === 'unknown' ? 'story.unadapted.unknown' : 'story.unadapted.encrypted');
          s.todo = t(j.not_adapted === 'unknown' ? 'story.unadapted.unknownTodo' : 'story.unadapted.encryptedTodo');
        }
        s.server = C.managerText(j.detail) || null;
        // The check after the cutover found something: that is the story.
        // Its reason stands where the manager's sentence stands, before what to do, and is not said twice.
        if (j.check && j.check.state === 'look' && !s.todo) { s.title = t('check.look.title'); s.todo = t('check.look.todo'); if (j.check.why) { s.server = C.managerText(j.check.why); s.checkSaid = true; } }
        // Services a person chose to have stopped before the final copy: the new VM starts them by itself
        // (stopping them did not change how they start); on the old machine they stay stopped, said in a
        // quiet line, unless it was shut down (then they start with it, should it ever be started again).
        if ((j.services_left_stopped || []).length) {
          s.extra = t('story.done.svcLeft', { names: j.services_left_stopped.join(', ') });
          var ro = j.source_ran_on;
          if (!(ro && ro.how === 'shutdown' && ro.to && !C.isZeroTime(ro.to))) s.quiet = t('story.done.svcOld', { cmd: C.winAgent(it.src) ? 'net start "NAME"' : 'systemctl start NAME' });
        }
        var left = cleanLeft(it);
        if (left && !s.todo) { s.title = tn('story.done.leftTitle', left, { n: left }); s.todo = t('story.done.leftTodo'); }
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
        s.todo = (ht ? ht + ' ' : '') + t(ht ? 'story.handover.then' : 'story.handover.todo');
        s.server = (j.scp || {}).error || j.detail || null;
        // The refusal is SCP's, not the manager's: labelled so.
        if ((j.scp || {}).error) s.serverLabel = t('common.scpSays');
        break;
      default:
        s.title = t('story.unknown.title', { state: j.state || '?' });
        s.body = t('story.unknown.body');
    }
    return s;
  }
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
    return retryPending(j) && { held: 'story.retryHeld', gone: 'story.retryGone', silent: 'story.retrySilent', record: 'story.retryRecord', moved: 'story.retryMoved', away: 'story.retryAway' }[j.retry_why] || '';
  }
  // waitSaid: what the source said for which the copy waits. The words of the manager's line before it
  // (for what, and when it is tried again) stand in the title and the body already.
  function waitSaid(j) {
    var m = /^waits: .*? \u2014 trying again at [^()]*\([^()]*\)\. ([\s\S]+)$/.exec(j.detail || '');
    return m ? C.managerText(m[1]) : /^waits: /.test(j.detail || '') ? null : C.managerText(j.detail) || null;
  }
  function retryText(j) { return j.retry_why === 'silent' && !j.retry_max ? t('story.retrySilent.body', { time: C.clock(j.retry_at) }) : t('story.retry.body', { time: C.clock(j.retry_at), n: j.retry_no || 1, max: j.retry_max || (j.failed_step === 'source.space' ? 6 : 5) }); }
  // canRestart: the page offers to start the new VM from the boot image again.
  function canRestart(it) { return it.actions.some(function (a) { return a.id === 'reimage'; }); }
  // srcSaid: what a cutover that waits for a person left its source in (left:
  // the manager's word on it, where it gives one).
  function srcSaid(j, left) { return t('story.hookhold.src.' + (left || C.heldSource(j)), { names: (j.source_services_stopped || []).join(', ') }); }
  function failedTodo(it) {
    var j = it.job, p = it.actions.filter(function (a) { return a.primary; })[0];
    if (!j.vm && j.half_made_vm) return t('todo.failed.halfMade');
    if (!j.vm) return t('todo.failed.noVm');
    if (!j.receiver) return t(canRestart(it) ? 'todo.failed.noReceiverRestart' : 'todo.failed.noReceiver');
    // Known only when the source had its order to go off already: it is off, and nobody is served.
    if (j.source_services_again && j.start_refused && /off$/.test(j.source_by_cutover || '')) return srcSaid(j, j.source_by_cutover);
    if (j.source_services_again && it.actions.some(function (a) { return a.id === 'boot'; })) return srcSaid(j, 'again');
    if (p && p.id === 'boot') return it.manual ? t('cut.manual') : tw('todo.failed.boot', it.job);
    if (p && p.id === 'cutover') return t('todo.failed.final');
    return t('todo.failed.copy');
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
    var jobAct = function (action, arg, okKey) {
      return api('/api/jobs/' + enc(j.id) + '/' + action + (arg != null ? '?arg=' + enc(arg) : ''), { method: 'POST' })
        .then(function (r) {
          if (okKey) U.toast(r && r.queued ? t('done.inLine', { name: name, pos: r.queue_pos, len: r.queue_len, what: waitsFor(r).what }) : t(answered(r || {}, okKey), { name: name, at: r && r.plan_stays ? planTime(C.ms(r.plan_stays)) : '', group: (r && r.plan_group) || '' }), 'ok');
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
            return U.dialog({ title: t('half.failed'), lines: [e.message, t('half.goneAsk', hv)], confirm: t('half.goneDo') }).then(function (yes) {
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
      case 'verify':
        return U.dialog({ title: t('confirm.verify.title', { name: name }), confirm: t('act.verifyNow'), icon: 'check',
          lines: [t('confirm.verify.l1'), t('confirm.verify.l2', { size: C.size(diskBytes(j)) })] })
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
      case 'cutover': return cutoverDialog(it).then(function (ok) { if (ok) return jobAct('cutover', null, 'done.cutover'); });
      case 'plan-settle': return settleDialog(it).then(function (ok) { if (ok) { U.toast(t('done.planSettle', { name: name }), 'ok'); return load(); } });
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
      case 'hold-cards-off':
        return U.dialog({ title: t('addr.cards.title', { name: name }), confirm: t('addr.cards.do'), lines: [t('hold.cards.l1'), t('hold.cards.l2')] })
          .then(function (ok) { if (ok) return jobAct('boot', 'cards-off', 'hold.cardsDone'); });
      case 'connect-cards':
        var ch = j.source_hold, cnet = ch && ch.after === 'disconnect';
        return U.dialog({ title: t('hold.connect.title', { name: name }), icon: 'alert', confirm: t('hold.connect.do'), danger: !!ch,
          lines: !ch ? [t('hold.connect.done')] : ranLines.length ? ranLines.concat([t('hold.connect.l3')]) : ch.too_late ? [t('hold.late.l1', { worked: C.duration(ch.too_late.seconds) }), t('hold.connect.l3')]
            : [t(cnet ? 'hold.confirm.l1net' : 'hold.confirm.l1', { src: (it.src && it.src.name) || name }), t('hold.confirm.l2'), t('hold.connect.l3')] })
          .then(function (ok) { if (ok) return jobAct('connect-cards', null, 'hold.connectDone'); });
      // The cutover waits because an address of the source answered on
      // the new VM's network: the new VM looks again, and the cutover
      // goes on by itself when nobody answers any more.
      case 'addr-look': return jobAct('boot', 'look', 'addr.lookDone');
      case 'addr-cards-off':
        return U.dialog({ title: t('addr.cards.title', { name: name }), icon: 'alert', confirm: t('addr.cards.do'),
          lines: [t('addr.cards.l1'), t('addr.cards.l2'), t('addr.confirm.l3')] })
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
            lines: ranLines.concat([t('addr.confirm.l1', { who: (j.source_hold.addrs || []).map(function (x) { return x.ip + ' (' + x.mac + ')'; }).join(', ') }), t('addr.confirm.l2'), t('addr.confirm.l3')]) })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        if (j.source_hold && j.source_hold.why === 'adapt') {
          return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t('addr.confirm.do'), danger: true,
            lines: ranLines.concat([t('adapt.confirm.l1', { why: j.source_hold.reason || '-' }), C.sourceAfter(j) !== 'keep' ? t('adapt.confirm.off') : C.heldSource(j) === 'none' ? t('adapt.confirm.keep') : srcSaid(j), t('addr.confirm.l3')]) })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        // Held because the source was not confirmed off: starting it is a
        // person's word that the source is off (the record says so).
        if (j.source_hold) {
          var net = j.source_hold.after === 'disconnect', late = j.source_hold.too_late;
          if (j.source_hold.why === 'services') {
            return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t('hold.confirm.do'), danger: true,
              lines: ranLines.concat([t('hold.svc.l1', { src: (it.src && it.src.name) || name, names: (j.source_hold.services || []).join(', ') }), t(C.keepsDC(j) ? 'hold.svc.dc' : 'hold.svc.l2'), t('hold.confirm.l3')]) })
              .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
          }
          return U.dialog({ title: t('hold.confirm.title', { name: name }), icon: 'alert', confirm: t(late || ranLines.length ? 'hookhold.startDo' : 'hold.confirm.do'), danger: true,
            lines: ranLines.length ? ranLines.concat([t('hookhold.startL2')]) : late ? [t('hold.late.l1', { worked: C.duration(late.seconds) }), t('hookhold.startL2')] : [t(net ? 'hold.confirm.l1net' : 'hold.confirm.l1', { src: (it.src && it.src.name) || name }), t('hold.confirm.l2'), t('hold.confirm.l3')] })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        if (j.start_refused) {
          return U.dialog({ title: t('hold.confirm.title', { name: name }), confirm: t('hookhold.startDo'), lines: [t('hold.refused.l1')] })
            .then(function (ok) { if (ok) return jobAct('boot', null, 'hold.started'); });
        }
        // The rest of the cutover follows: the source goes off as chosen, first.
        var goes = it.manual || /off$/.test(C.heldSource(j)) ? 'keep' : C.sourceAfter(j), fin = C.lastPass(j);
        return U.dialog({ title: t('confirm.boot.title', { name: name }), confirm: t('act.bootNow'),
          lines: [t('confirm.boot.l1')].concat(goes === 'keep' ? [] : [t(goes === 'shutdown' ? 'cut.shutdown' : 'cut.disconnect'),
            t('hold.late.l1', { worked: C.duration((Date.now() - Date.parse(fin.start)) / 1000 - (fin.seconds || 0)) })],
          j.source_services_again ? [srcSaid(j, 'again')] : [], t(it.manual ? 'cut.manual' : !j.start_destination ? 'cut.noStart' : { shutdown: 'cut.startAfterOff', disconnect: 'cut.startAfterNet' }[goes] || 'cut.start')) })
          .then(function (ok) { if (ok) return jobAct('boot', null, 'done.boot'); });
      case 'interval': return scheduleDialog(it).then(function (v) { if (v != null) return jobAct('interval', v, 'done.schedule'); });
      case 'stop-retry': return jobAct('stop-retry', null, 'done.stopRetry');
      case 'handover': return SC.handOver(j);
      case 'start-anyway': return SC.startAnyway(j);
      case 'claim-take':
        return U.dialog({ title: t('confirm.claimTake.title', { name: name, from: C.claimAddr(j.claimed) }), lines: [t('confirm.claimTake.l1', { from: C.claimAddr(j.claimed) }), t('confirm.claimTake.l2')], confirm: t('act.claimTake') })
          .then(function (ok) { if (ok) return jobAct('claim-take', null, 'done.claimTake'); });
      case 'claim-keep':
        return U.dialog({ title: t('confirm.claimKeep.title', { name: name }), lines: [t('confirm.claimKeep.l1', { from: (j.claimed && j.claimed.from) || '?' })], confirm: t('act.claimKeep') })
          .then(function (ok) { if (ok) return jobAct('claim-keep', null, 'done.claimKeep'); });
      case 'claim-recreate':
        return U.dialog({ title: t('confirm.claimRecreate.title', { name: name }), lines: [t('confirm.claimRecreate.l1'), t('confirm.claimRecreate.l2')], confirm: t('act.claimRecreate'), danger: true })
          .then(function (ok) { if (ok) return jobAct('claim-recreate', null, 'done.claimRecreate'); });
      case 'stop':
        if (it.status === 'handover-failed' || j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused)) {
          return U.dialog({ title: t('confirm.giveUpHeld.title', { name: name }), confirm: t('act.giveUpHeld'), danger: true,
            lines: [t(C.runsNoNet(j) ? 'confirm.giveUpHeld.l1runs' : 'confirm.giveUpHeld.l1'), t({ off: 'confirm.giveUpHeld.off', 'net-off': 'confirm.giveUpHeld.net', services: 'confirm.giveUpHeld.svc' }[C.heldSource(j)] || 'confirm.giveUpHeld.back')] })
            .then(function (ok) { if (ok) return jobAct('stop', null, 'done.giveUp'); });
        }
        // Nothing runs yet: it is taken back at once, as a planned time is.
        if (a.waits) return jobAct('stop', null, C.cutOrdered(j) ? 'done.tookCut' : 'done.tookCopy');
        return U.dialog({ title: t('confirm.stop.title', { name: name }), confirm: t('act.stopNow'), danger: true,
          lines: [t('confirm.stop.l1'), j.state === 'cutover' ? t('confirm.stop.cut') : t('confirm.stop.l2')]
            .concat(j.then_cutover ? [t('confirm.stop.then')] : C.planned(j) > Date.now() ? [t('confirm.stop.plan', { at: planTime(C.planned(j)) })] : []) })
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
          lines: [t('test.l1', { dest: whereLabel(j) }), t('test.l2'), t('test.l3')],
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
        var isDC = ((j.guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller'; }), backWord = isDC ? name + ' domain-controller' : name;
        return U.dialog({ title: t('back.ask.title', { name: name }), confirm: t('back.act'), danger: true, typed: backWord, icon: 'alert', cls: 'dialog-wide',
          lines: (isDC ? [t('back.ask.dc')] : []).concat([t(it.manual ? 'back.ask.l1manual' : 'back.ask.l1', { dest: whereLabel(j) }), t('back.ask.l2.' + C.sourceAfter(j))], trustWords(it) || [], [t('back.ask.l3'), t('back.ask.l4')]) }).then(function (ok) {
          if (ok) return jobAct('go-back', backWord, 'back.done.toast');
        });
      case 'reimage':
        // Start the new VM from the boot image again: what it costs first.
        return U.dialog({ title: t('reimage.title', { name: name }), confirm: t('act.reimage'),
          lines: [t('reimage.l1', { dest: whereLabel(j) }), t((j.passes || []).length ? 'older.confirm.copy' : 'older.confirm.none')] }).then(function (ok) {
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
        var gives = j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused) ? [t('confirm.remove.held') + (C.givesBack(j) ? ' ' + t({ off: 'confirm.giveUpHeld.off', 'net-off': 'confirm.giveUpHeld.net', services: 'confirm.giveUpHeld.svc' }[C.heldSource(j)]) : '')] : [];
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
        return U.dialog({ title: t('confirm.remove.title', { name: name }), lines: [t('confirm.remove.l1'), t('confirm.remove.l2')], confirm: t('act.removeNow'), danger: true })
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
  function sourceAfterRadios(holder, key, m, onChange) {
    var offered = C.sourceChoices(m);
    if (offered.indexOf(holder[key]) < 0) holder[key] = 'keep';
    return U.choiceCards(holder, key, offered.map(function (k) {
      return { value: k, title: t('after.' + k), line: t('after.' + k + 'Short'), icon: AFTER_ICON[k], hint: t(afterHintKey(k, m)) };
    }), { label: t('setup.after'), onChange: onChange });
  }
  function afterHintKey(k, m) { return k === 'disconnect' ? C.disconnectHint(m) : 'after.' + k + 'Hint'; }
  // afterDetails: what each offered choice does, in full.
  function afterDetails(m) {
    return el('dl', { class: 'after-details' }, C.sourceChoices(m).map(function (k) {
      return el('div', { class: 'after-detail' }, el('dt', null, icon(AFTER_ICON[k]), t('after.' + k)), el('dd', null, t(afterHintKey(k, m))));
    }));
  }
  // cutFlow: what the cutover does at a glance: the source, the final copy,
  // the new VM, with what happens to each under the current choice.
  function cutFlow(it, holder, took) {
    var j = it.job;
    var srcState = el('span', { class: 'flow-state' }), vmState = el('span', { class: 'flow-state' });
    var src = el('div', { class: 'flow-node flow-src' }, el('span', { class: 'flow-tile' }, icon('server')),
      el('span', { class: 'flow-text' }, el('span', { class: 'flow-kicker' }, t('flow.source')), el('strong', { class: 'flow-name' }, (it.src && it.src.name) || it.name), srcState));
    var vm = el('div', { class: 'flow-node flow-vm' }, el('span', { class: 'flow-tile' }, icon('vm')),
      el('span', { class: 'flow-text' }, el('span', { class: 'flow-kicker' }, t('flow.newVm')), el('strong', { class: 'flow-name' }, (j.vm && j.vm.name) || it.name), vmState));
    var mid = el('div', { class: 'flow-mid', 'aria-hidden': 'true' }, el('span', { class: 'flow-track' }, el('span', { class: 'flow-line' }, el('span', { class: 'flow-pulse' })), icon('next', 'flow-arrow')),
      el('span', { class: 'flow-label' }, t('flow.final'), took ? el('span', { class: 'flow-took' }, t('flow.about', { took: took })) : null));
    var box = el('div', { class: 'flow', 'data-flow': '1' }, src, mid, vm);
    var vmKey = it.manual ? 'flow.vm.manual' : j.start_destination ? 'flow.vm.start' : 'flow.vm.off';
    var show = function () {
      var a = holder.after || 'keep';
      srcState.textContent = t('flow.src.' + a);
      srcState.className = 'flow-state tone-' + (a === 'keep' ? (it.manual || j.start_destination ? 'warn' : 'neutral') : a === 'shutdown' ? 'neutral' : 'info');
      src.setAttribute('data-after', a);
      vmState.textContent = t(vmKey);
      vmState.className = 'flow-state tone-' + (vmKey === 'flow.vm.start' ? 'ok' : 'neutral');
    };
    show();
    return { node: box, show: show };
  }
  // sourceChoice is the part of the cutover and plan dialogs that asks what
  // is done to the source, with the list of steps kept in line with it.
  // holder.after is the answer.
  function sourceChoice(it, holder, took) {
    var j = it.job, m = (it.src && it.src.machine) || {};
    holder.after = C.sourceAfter(j);
    // Pausing writes during the final copy is chosen when the machine is
    // set up; it is offered here again, where the cutover is decided
    // (owner, 2026-12-10: "not sure where you show it"). Only where it
    // does something: a Linux agent, a VMware VM that keeps running.
    var canPause = canFreeze(m) && !m.boot_image;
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
    if (canStop) holder.stop_services = C.stopServices(j, it.src).join(', ');
    var list = el('ol', { class: 'cut-steps' });
    // Left running beside the new VM: the new VM looks for the source's
    // address before its start and the cutover waits when it answers
    // (unless that look is off for this machine or for the manager).
    var noLook = (j.params || {}).address_check === 'off' || (j.params || {}).address_check === 'warn' ||
      (!(j.params || {}).address_check && ((A.S && A.S.options) || {}).address_check === false);
    // Two Windows that are one computer of a domain: neither may stay on for weeks.
    var dom = oneAccount(it);
    var both = U.callout('warn', t(it.manual ? 'cut.keepManual' : noLook ? 'cut.bothOnNoLook' : 'cut.bothOn'), dom === null ? null : el('p', { 'data-cut-domain': dom || '?' }, t(dom ? 'cut.both.domain' : 'cut.both.domainIf', { domain: dom })), { cls: 'cut-both callout-sm', role: 'status' });
    // Somebody works there: what they save after the final copy is lost, and
    // a shutdown closes what they have open.
    var ppl = C.peopleOn(it.src), pplOff = ppl ? el('span', null, ' ', t('cut.people.off')) : null;
    var people = ppl ? U.callout('warn', el('span', null, t(ppl.people > 1 ? 'cut.people.many' : 'cut.people.one', { n: ppl.people }),
      ppl.active_at ? ' ' + t('cut.people.active', { ago: C.ago(ppl.active_at, Date.now()) }) : '', STOP(), t('cut.people.ask'), pplOff), null, { cls: 'cut-people callout-sm', role: 'status' }) : null;
    var flow = cutFlow(it, holder, took);
    var show = function () {
      while (list.firstChild) list.removeChild(list.firstChild);
      var jj = Object.assign({}, j, canPause ? { freeze: !!holder.freeze } : {}, { params: Object.assign({}, j.params || {},
        canPause ? { pause_hold: canHold && holder.pause_hold ? 'on' : 'off' } : {}, canStop ? { stop_services: holder.stop_services || '' } : {}) });
      if (hold) hold.hidden = !(holder.freeze && (holder.after === 'shutdown' || holder.after === 'disconnect'));
      C.cutoverSteps(jj, it.manual, C.hasAgent(it.src), holder.after, it.src).forEach(function (k) { list.appendChild(el('li', null, t(k))); });
      if (pause) pause.hidden = C.shutdownFirst(j, it.src, holder.after); // a VM that is off for the final copy has nothing to pause
      both.hidden = !(holder.after === 'keep' && (it.manual || j.start_destination));
      if (pplOff) pplOff.hidden = holder.after !== 'shutdown';
      flow.show();
      if (holder.onAfter) holder.onAfter(); // what the choice means for the machine's role (roleCut)
    };
    var radios = sourceAfterRadios(holder, 'after', m, show);
    var pause = canPause ? el('div', { class: 'cut-pause', 'data-cut-pause': '1' },
      U.checkbox(holder, 'freeze', t(m.platform === 'linux' ? 'setup.freeze.linux' : 'setup.freeze'), t(m.platform === 'vmware' ? 'setup.freezeHint.vmware' : 'setup.freezeHint.linux'), { key: 'cut-freeze', onChange: show })) : null;
    var hold = canHold ? el('div', { class: 'cut-pause cut-hold', 'data-cut-hold': '1' },
      U.checkbox(holder, 'pause_hold', t('setup.pauseHold'), t('setup.pauseHoldHint'), { key: 'cut-pause-hold', onChange: show }),
      holdWhy ? el('p', { class: 'small muted', 'data-cut-hold-preset': '1' }, t('setup.pauseHoldPreset'), ' ', el('span', { class: 'server-text' }, C.managerText(holdWhy))) : null) : null;
    // Names found on the source by whatever looks at what it runs
    // (machine.stop_candidates; on Linux what writes to its disks, with how
    // much: machine.writers) are offered, never preselected.
    // Where none were named for it, the services of the roles found on the
    // machine (machine.roles: SQL Server, Exchange) are, in their stop order.
    var cand = (m.stop_candidates || []).slice();
    if (!cand.length) (m.roles || []).forEach(function (r) { (r.stop || []).forEach(function (n) { if (cand.indexOf(n) < 0) cand.push(n); }); });
    var found = canStop ? cand.filter(function (n) { return C.svcName(n, it.src); }) : [];
    var writes = {}, others = [];
    if (canStop) (m.writers || []).forEach(function (w) { if (w.service) writes[w.service] = w.per_sec; else if (others.indexOf(w.program) < 0) others.push(w.program); });
    var stopIn = canStop ? U.input(holder, 'stop_services', { placeholder: t('setup.stopSvcNone'), key: 'cut-stop-services', onInput: show }) : null;
    var stop = canStop ? el('div', { class: 'cut-pause cut-stop', 'data-cut-stop': '1' },
      U.field(t('setup.stopSvc'), stopIn, { hint: t(C.stopsLate(j, it.src) ? 'setup.stopSvcHint.late' : m.platform === 'linux' ? 'setup.stopSvcHint.linux' : 'setup.stopSvcHint'), optional: true }),
      found.length ? el('p', { class: 'small muted', 'data-cut-stop-found': found.join(',') }, t('setup.stopSvcFound'), ' ', found.map(function (n) {
        return el('button', { type: 'button', class: 'btn btn-quiet btn-sm', 'data-stop-add': n, on: { click: function () {
          var have = String(holder.stop_services || '').split(/[\s,;]+/).filter(Boolean);
          if (have.map(function (x) { return x.toLowerCase(); }).indexOf(n.toLowerCase()) < 0) have.push(n);
          holder.stop_services = have.join(', '); stopIn.value = holder.stop_services; show();
        } } }, n, writes[n] ? el('span', { class: 'muted' }, ' ' + t('setup.stopSvcRate', { rate: C.size(writes[n]) })) : null);
      })) : null,
      others.length ? el('p', { class: 'small muted', 'data-cut-stop-other': others.join(',') }, t('setup.stopSvcOther', { names: others.join(', ') })) : null) : null;
    show();
    // Ticks the pause from outside (momentCut offers it as the way on).
    var pauseNow = canPause ? function () { var c = pause.querySelector('input'); holder.freeze = c.checked = true; show(); } : null;
    return { list: list, flow: flow.node, details: afterDetails(m), pauseNow: pauseNow, ask: el('fieldset', { class: 'fs fs-inner cut-source', 'data-cut-source': '1' },
      el('legend', { class: 'field-label' }, t('cut.afterTitle', { name: (it.src && it.src.name) || it.name })), people, radios, pause, hold, stop, both) };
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
      el('div', { class: 'fold-body' }, el('p', { class: 'fold-sub' }, t('cut.listTitle')), sc.list, extra || null, sc.details));
  }
  // saveSourceAfter records the choice made in a dialog when it differs
  // from what the job holds; the cutover is not started when that fails.
  function saveSourceAfter(j, after, holder) {
    // The pause chosen in the dialog, when it differs from the job's.
    var ch = {}, some = false;
    if (holder && typeof holder.freeze === 'boolean' && holder.freeze !== !!j.freeze) { ch.freeze = holder.freeze; some = true; }
    if (holder && typeof holder.pause_hold === 'boolean' && holder.pause_hold !== C.pauseHoldWanted(j)) { ch.pause_hold = holder.pause_hold; some = true; }
    // The services to stop for the final copy, when the list differs.
    if (holder && typeof holder.stop_services === 'string') {
      var want = holder.stop_services.split(/[\s,;]+/).filter(Boolean), had = String((j.params || {}).stop_services || '').split(/[\s,;]+/).filter(Boolean);
      if (want.join(',') !== had.join(',')) { ch.stop_services = want; some = true; }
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
  function cutCheckBlock(cc) {
    var fc = cc.forecast || {}, steps = cc.steps || [], job = ((A.S && A.S.jobs) || []).filter(function (x) { return x.id === cc.job; })[0];
    // Why everything is compared first: the record is gone, it is to be checked by choice, or it is not proven.
    var compareWhy = (job && job.record_lost) || fc.record !== 'checked' ? 'cc.checkedWhy.none' : fc.record_proven ? 'cc.checkedWhy.chosen' : 'cc.checkedWhy';
    var took = fc.seconds > 0 ? C.duration(fc.seconds + (fc.up_seconds || 0)) : '', cmp = fc.compare_seconds > 0 ? C.duration(fc.compare_seconds) : '';
    var line = function (st) {
      if (st === 'compare') return t(cmp ? 'cc.step.compare' : 'cc.step.compareUnknown', { took: cmp });
      if (st === 'first') return t('cc.step.first');
      if (st === 'final') return t(took ? 'cc.step.final' : 'cc.step.finalUnknown', { took: took });
      return t('cc.step.catch-up');
    };
    var ago = fc.last_copy_at ? C.ago(fc.last_copy_at, Date.now()) : '';
    return el('div', { class: 'cc-block', 'data-cutover-check': cc.can ? 'can' : 'not-now' },
      cc.record_wrong ? recordWrongCallout(cc.record_wrong, true, job, cc.forecast) : null,
      // SCP was asked before the confirmation: its refusal in its own
      // words with what to do, or one quiet line that it would take it.
      cc.scp ? el('div', { 'data-cc-scp': 'refused' }, U.problem(t('cc.scp.title'), cc.scp, SC.scpTodo(cc.scp))) : null,
      !cc.can && !cc.scp ? U.callout('warn', t('cc.notNow', { why: notNowText(cc.not_now) }), null, { cls: 'callout-sm', icon: 'alert' }) : null,
      cc.scp_asked && !cc.scp ? el('p', { class: 'small muted', 'data-cc-scp': 'ok' }, icon('check'), ' ', t('cc.scp.ok')) : null,
      steps.length && cc.can ? el('div', null, el('p', { class: 'fold-sub' }, t('cc.steps')),
        el('ol', { class: 'cc-steps small', 'data-cc-steps': steps.join(',') }, steps.map(function (st) { return el('li', { 'data-cc-step': st }, line(st)); }))) : null,
      // The list above already says the two steps and their times: under it only why the first one is there.
      fc.compare_first ? el('p', { class: 'small' + (steps.length ? ' muted' : ''), 'data-cc-checked': '1' }, (steps.length ? '' : t(cmp && took ? 'cc.checked' : 'cc.checkedNoTime', { compare: cmp, took: took }) + ' ') + t(compareWhy)) : null,
      ago ? el('p', { class: 'small muted', 'data-cc-age': String(fc.last_copy_age_s || 0) }, t('cc.lastCopy', { ago: ago })) : null);
  }
  // repNote: a service that replicates with other machines (DFS
  // Replication, etcd, a database with a standby). What counts is what they
  // get from the source after the final copy: nothing when the source is off
  // or off the network first, when its writes stay paused until it is, or
  // when the service is stopped for it. The dialog has the field for that
  // where holder.stop_services is set (cutSource).
  function repNote(r, it, holder, off) {
    var unit = function (s) { return s.toLowerCase().replace(/\.service$/, ''); }, stop = r.stop || [];
    var field = typeof holder.stop_services === 'string', named = field ? holder.stop_services.split(/[\s,;]+/).map(unit) : [];
    var held = holder.freeze && holder.pause_hold && (holder.after === 'shutdown' || holder.after === 'disconnect');
    var kept = off || held || C.disconnectFirst(it.job, it.src, holder.after) || (stop.length && stop.every(function (s) { return named.indexOf(unit(s)) >= 0; }));
    return el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null,
      t('role.rep.' + (kept ? 'safe' : !stop.length ? 'noStop' : field ? 'stopField' : 'stop'), { what: r.label || r.kind, stop: stop.join(', ') })));
  }
  // roleCut: what the machine was found to be (a domain controller, a
  // database server: cutover-check's roles) and what that means for the
  // cutover as it is chosen in this dialog. Shown only for a machine with
  // such a role. A domain controller whose source would run on past the
  // final copy needs the person's word: a box, asked for before the
  // dialog is taken.
  var LINUX_DB = ['postgresql', 'mysql', 'oracle', 'mongodb', 'redis'];
  function roleCut(cc, it, holder) {
    var roles = (cc && cc.roles) || [], rh = (cc && cc.role_hold) || null;
    if (!roles.length) return null;
    var j = it.job, m = (it.src && it.src.machine) || {};
    var box = el('div', { class: 'cut-roles', 'data-cut-roles': roles.map(function (r) { return r.kind; }).join(',') });
    holder.roleAck = !!(rh && rh.accepted);
    // With the agent inside it: its directory service is stopped for the final copy, and it goes off after that (manager/roles.go, dcStopped).
    var stopDC = (rh && rh.safe_stop) || [];
    var still = function () {
      var named = String(holder.stop_services || '').toLowerCase().split(/[\s,;]+/);
      return stopDC.length > 0 && (holder.after === 'shutdown' || holder.after === 'disconnect') && stopDC.every(function (s) { return named.indexOf(s.toLowerCase()) >= 0; });
    };
    var safe = function () { return !rh || (rh.safe_after || []).indexOf(holder.after) >= 0 || still(); };
    var show = function () {
      while (box.firstChild) box.removeChild(box.firstChild);
      var off = C.shutdownFirst(j, it.src, holder.after) || !!m.boot_image;
      roles.forEach(function (r) {
        if (r.kind === 'domain-controller') {
          var ok = safe();
          var c = U.callout(ok ? 'info' : 'bad', t('role.dc.title'), [
            el('p', { class: 'small' }, t(!rh ? 'role.dc.off' : still() ? 'role.dc.safe.stopped' : ok ? 'role.dc.safe.' + holder.after : 'role.dc.unsafe')),
            ok ? null : el('p', { class: 'small' }, t((rh.safe_after || []).length ? 'role.dc.way.choose' : stopDC.length ? 'role.dc.way.stop' : 'role.dc.way.none', { stop: stopDC.join(', ') })),
            ok ? null : U.checkbox(holder, 'roleAck', t('role.dc.ack'), null, { key: 'cut-role-ack' })], { cls: 'callout-sm', icon: ok ? 'info' : 'alert' });
          c.setAttribute('data-role-dc', ok ? 'safe' : 'word');
          box.appendChild(c);
          return;
        }
        if (r.kind === 'licence-service') {
          box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, t('role.licence', { what: r.label || r.kind }))));
          return;
        }
        if (r.partners) {
          box.appendChild(repNote(r, it, holder, off));
          return;
        }
        if (r.kind === 'file-server') {
          var fs = (r.stop || []).join(', '), named = String(holder.stop_services || '').toLowerCase().split(/[\s,;]+/);
          box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null,
            t(C.netShut(j, it.src, holder.after) ? 'role.files.shut' : fs && named.indexOf(fs.toLowerCase()) >= 0 ? 'role.files.stopped' : C.netShutReady(j, it.src) ? 'role.files.open' : 'role.files.stop', { stop: fs }))));
          return;
        }
        var field = C.stopsServices(it.src), stop = (r.stop || []).length ? (!field && LINUX_DB.indexOf(r.kind) >= 0 ? 'systemctl stop ' + r.stop.join(' ') : r.stop.join(', ')) : '';
        // A machine with the agent has the field for it right below (sourceChoice): the note points there, it does not ask for hand work.
        // Redis confirms from memory: a pause of the writes does not help it, a clean stop does.
        var key = r.kind === 'failover-cluster' ? 'role.cluster' : r.kind === 'sap' ? 'role.sap' : r.kind === 'iscsi' ? (r.copied ? 'role.iscsi.copied' : 'role.iscsi') : r.kind === 'by-hand' ? 'role.byHand' : r.kind === 'redis' && !off ? (field ? 'role.mem.stopField' : 'role.mem.shut') : off ? 'role.db.off' : field ? (stop ? 'role.db.stopField' : 'role.db.stopFieldNone') : stop ? 'role.db.stop' : 'role.db.noStop';
        box.appendChild(el('p', { class: 'plan-note', 'data-role': r.kind }, icon('info'), el('span', null, t(key, { what: r.label || r.kind, stop: stop }))));
      });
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
      : U.callout('bad', t('live.title'), [el('p', { class: 'small' }, t('live.unsafe', { at: at, vols: vols })),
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
  function asIsCut(cc) {
    var os = cc && cc.not_adapted;
    if (!os) return null;
    var n = U.callout('warn', os === '?' ? t('cut.asis.unseen') : t('cut.asis.title', { os: os }), t('cut.asis.body', { where: t('pre.title') }), { cls: 'callout-sm', icon: 'info' });
    n.setAttribute('data-cut-asis', os);
    return n;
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
  // momentCut: a final copy of this running Linux machine would not show it
  // as it was at one moment, because the writes to its disks are not
  // recorded, or the last final copy ended on that (cutover-check's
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
          el('p', { class: 'small server-text' }, C.managerText(mh.why)),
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
    var all = [[stayCut(cc, it.job, holder), 'stay.ackNeeded'], [live, 'live.ackNeeded'], [moment, 'moment.ackNeeded'], [role, 'role.dc.ackNeeded']].filter(function (w) { return w[0]; });
    var asks = function () { return all.filter(function (w) { return w[0].missing(); })[0]; };
    return { nodes: all.map(function (w) { return w[0].node; }), // the role's right above the choice it depends on
      missing: function () { var m = asks(), k = m && m[0].missing(); return m ? t(k === true ? m[1] : k) : false; },
      at: function () { var m = asks(); return m && m[0].node.querySelector('input'); }, // the box of what is missing
      give: function () { return all.reduce(function (z, w) { return z.then(function (go) { return go ? w[0].give() : false; }); }, Promise.resolve(true)); } };
  }
  function cutoverDialog(it) {
    return cutoverCheck(it.job).then(function (cc) { return cutoverDialogWith(it, cc); });
  }
  function cutoverDialogWith(it, cc) {
    // It cannot start now: why, and nothing to choose, to type or to press.
    if (cc && !cc.can) return U.dialog({ title: t('cut.title', { name: it.name }), body: el('div', { class: 'cut-body' }, cutCheckBlock(cc)), confirm: false, cls: 'dialog-wide dialog-cut', icon: 'next' });
    var j = it.job, lp = C.lastOkCopy(j), fc = j.cutover_forecast, fk = C.forecastKeys(fc);
    var took = fk ? (fc.seconds > 0 ? C.duration(fc.seconds) : '') : lp && lp.seconds ? C.duration(lp.seconds) : '';
    // One time for the downtime: what the manager just forecast for this
    // cutover (the list of steps says it too), not the length of the last copy.
    var ccTime = !!(cc && cc.forecast && cc.forecast.seconds > 0);
    if (ccTime) took = C.duration(cc.forecast.seconds);
    var holder = {}, sc = sourceChoice(it, holder, took), dlg = {};
    // At a glance first (what happens), then only what needs attention,
    // then the choice for the source right above the name to type. The
    // full list of steps and the forecast's reasoning are folded.
    var facts = el('div', { class: 'fold-facts' },
      fk ? el('p', null, t(fk.reads) + ' ' + t(fk.time, { took: C.duration(fc.seconds), up: C.duration(fc.up_seconds) })) :
        lp && lp.seconds ? el('p', null, t('cut.lastCopy', { took: C.duration(lp.seconds), changed: C.size(lp.changed) })) : null,
      fk && fk.reads === 'cut.fc.written' ? el('p', null, t('cut.fc.catchUp')) : null);
    var older = olderImage(it) ? U.callout('warn', t('older.cut', { vm: olderImage(it), mgr: buildOf() }), null, { cls: 'callout-sm' }) : null;
    if (older) older.setAttribute('data-older-cut', '1');
    var un = (cc && cc.unreadable) || j.unreadable;
    var words = cutWords(cc, it, holder, sc);
    var body = el('div', { class: 'cut-body' },
      un ? unreadableJob(Object.assign({}, j, { unreadable: un }), true, holder) : null,
      trackingCallout(it, true, dlg),
      cc ? cutCheckBlock(cc) : null,
      sc.flow,
      cutFold(sc, facts),
      older,
      noTools(it) ? U.callout('warn', t('notools.' + noTools(it)), el('p', null, t(scpPlaced(j) ? 'notools.doScp' : 'notools.do')), { cls: 'callout-sm', icon: 'info' }) : null,
      // No forecast from the manager: judge by the last copy. One that was
      // long, or long ago, means a long final copy unless a copy runs first.
      !fk && !ccTime && lp && lp.seconds > 300 ? U.callout('warn', t('cut.lastCopyLong', { took: C.duration(lp.seconds) }), null, { cls: 'cut-long callout-sm', icon: 'clock' }) : null,
      !fk && !ccTime && lp && lp.seconds <= 300 && lp.start && Date.now() - C.ms(lp.start) > 2 * 3600 * 1000 ? U.callout('warn', t('cut.lastCopyOld', { ago: C.ago(lp.start, Date.now()) }), null, { cls: 'cut-old callout-sm', icon: 'clock' }) : null,
      fk && fk.long ? U.callout('warn', t('cut.fc.long', { took: C.duration(fc.seconds) }), null, { cls: 'callout-sm', icon: 'clock' }) : null,
      asIsCut(cc),
      words.nodes,
      sc.ask);
    // Said first, not after everything else was read.
    if ((it.quiet || it.status) === 'src-offline') body.insertBefore(U.callout('bad', t('cut.srcOffline'), null, { cls: 'callout-sm' }), body.firstChild);
    // In an application group: the group's cutover is offered first.
    var gnote = GP.cutNote(j, function () { if (dlg.close) dlg.close(); });
    if (gnote) body.insertBefore(gnote, body.firstChild);
    // A machine that goes into an SCP pool is not cut over "to HCI".
    var cutTg = (it.job || {}).target || {}, cutInto = scpPlaced(it.job) ? (cutTg.pool_name || cutTg.pool) + (cutTg.tenant_name || cutTg.tenant ? ' · ' + (cutTg.tenant_name || cutTg.tenant) : '') : '';
    return U.dialog({ title: cutInto ? t('cut.title.scp', { name: it.name, into: cutInto }) : t('cut.title', { name: it.name }), body: body, confirm: t('act.cutoverNow'), danger: true, typed: it.name, cls: 'dialog-wide dialog-cut', icon: 'next', handle: dlg,
      typedLabel: t('confirm.typeName', { name: it.name }), validate: words.missing, at: words.at }).then(function (ok) {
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
      var j = it.job, un = (cc && cc.unreadable) || j.unreadable, holder = {}, sc = sourceChoice(it, holder), words = cutWords(cc, it, holder, sc);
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
    var j = it.job, cur = C.planned(j);
    var pad = function (n) { return (n < 10 ? '0' : '') + n; };
    var local = function (d) { return d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes()); };
    var holder = { at: cur ? local(new Date(cur)) : '' };
    var err = el('p', { class: 'field-error', role: 'alert', hidden: true }, icon('alert'), t('plan.past'));
    var sc = sourceChoice(it, holder);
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
    var body = el('div', { class: 'cut-body' },
      U.field(t('plan.label'), U.input(holder, 'at', { type: 'datetime-local', key: 'plan-at', onInput: function () { if (!bad()) err.hidden = true; tightLook(); } }), { hint: t('plan.hint') }), err, tight,
      pfc.compare_first ? el('p', { class: 'small', 'data-plan-compare': '1' }, pfc.compare_seconds > 0 ? t('cc.planCompare', { took: C.duration(pfc.compare_seconds) }) : t('cc.planCompareUnknown')) : null,
      sc.flow,
      cutFold(sc),
      asIsCut(cc),
      words.nodes,
      sc.ask);
    var bad = function () { var d = new Date(holder.at); return !holder.at || isNaN(d.getTime()) || d.getTime() <= Date.now(); };
    tightLook();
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
    var body = U.field(t('sched.label'), U.select(holder, 'v', opts), { hint: t('sched.hint') });
    return U.dialog({ title: t('sched.title', { name: it.name }), body: body, confirm: t('act.save') }).then(function (ok) { return ok ? holder.v : null; });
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
            a.fits && holdsData(n) ? el('span', { class: 'field-error', 'data-bind-data': n.id }, icon('alert'), t(holdsData(n) === 'unknown' ? 'bind.dataUnknown' : 'bind.hasData')) : null),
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
    var kn = A.S ? keepNotice() : null;
    if (kn) page.appendChild(kn);
    var un = unreadableNotice();
    if (un) page.appendChild(un);
    var rm = recordMissedNotice(s);
    if (rm) page.appendChild(rm);
    managerNotices(s).forEach(function (n) { page.appendChild(n); });
    var sb = (s.connections_signin || {}).count > 1 ? FL.signinBanner(s) : null;
    if (sb) page.appendChild(sb); else if (A.M) lockedNotices().forEach(function (n) { page.appendChild(n); });
    if (A.S) refusedNotices().forEach(function (n) { page.appendChild(n); });
    FL.capacityNotes(s).forEach(function (n) { page.appendChild(n); });
    FL.planNotes(s.plans).forEach(function (n) { page.appendChild(n); });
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
      if (AC.limited()) page.appendChild(U.empty('lanes', t('acct.noneTitle'), t('acct.noneText', { scope: AC.scopeText(A.me) })));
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
    var queue = el('div', { class: 'queue-list', 'aria-label': t(look ? 'machines.needs' : 'today.also') },
      look ? null : el('p', { class: 'queue-title' }, t('today.also')),
      FL.causeRows(s, 8),
      el('div', { class: 'fl-groups' }, g.ready ? FL.groupLink('fl.group.ready', g.ready, 'ready', 'ok') : null, g['to-start'] ? FL.groupLink('fl.group.to-start', g['to-start'], 'to-start', 'info') : null));
    // A group cutover that is held waits for a person's choice, with new
    // VMs switched and not started: said before everything else.
    var gh = GP.todayHeld(s);
    if (gh) page.appendChild(gh);
    page.appendChild(U.section(t(look ? 'machines.needs' : 'today.next'), counts.you ? el('div', { class: 'next-grid' + (you.length && !look ? '' : ' is-single') }, you.length && !look ? el('div', { class: 'next-feature' }, turnCard(you[0])) : null, queue)
      : el('p', { class: 'quiet-line all-clear' }, el('span', { class: 'all-clear-icon' }, icon('check')), t(look ? 'today.nothingLook' : 'today.nothingForYou')), { count: counts.you, cls: 'sec-turn' }));
    var wt = WV.todayCard(s);
    if (wt) page.appendChild(wt);
    var moving = M ? M.items.filter(function (x) { return x.turn === 'auto'; }).filter(inT(T0 ? T0.moving : [])) : [];
    moving.sort(function (a, b) { return (b.stage.busy ? 1 : 0) - (a.stage.busy ? 1 : 0) || C.compareNames(a.name, b.name); });
    var MOVING = 12, nm = g.moving || 0;
    var mrows = T0 ? (T0.movingRows || []).slice(0, MOVING).map(movingRowLean) : moving.slice(0, MOVING).map(movingRow);
    if (T0) moving = T0.movingRows || [];
    page.appendChild(U.section(t('today.moving'), nm || moving.length ? [moving.length ? el('div', { class: 'moving-list' }, mrows) : null,
      el('p', { class: 'queue-more' }, el('a', { href: '#/machines?view=table&group=moving', 'data-queue-all': 'auto' }, t('today.allIn', { n: nm || moving.length }), icon('next')))]
      : el('p', { class: 'quiet-line' }, t('today.nothingMoving')), { count: nm || moving.length, cls: 'sec-moving' }));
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
    var links = A.S && !AC.limited() ? connLinks(4) : null;
    if (links) page.appendChild(el('div', { class: 'today-start' }, links));
    return page;
  }
  // todayJobs: which machines Today shows when the state has no jobs: the
  // first that waits for a person (problems first) and the copies under way,
  // from /api/machines; each job then from its own call. At most every 10 s.
  function todayJobs(force) {
    var T = A.today || (A.today = { you: [], moving: [], at: 0 });
    if (T.loading || (!force && Date.now() - T.at < 10000)) return T;
    T.loading = true;
    var q = function (x) { return api('/api/machines?' + x + '&facets=0').then(function (r) { return (r.machines || []).filter(function (m) { return m.kind === 'job'; }); }, function () { return []; }); };
    // One whole job (the featured card); the copies under way as rows (a
    // row has their percent and step): sign-in stays light at any size.
    Promise.all([q('group=problem&page_size=1&sort=status'), q('group=ready&page_size=1'), q('group=to-start&page_size=1'), q('group=moving&page_size=12&sort=-percent')]).then(function (r) {
      var first = r[0].concat(r[1], r[2])[0];
      T.you = first ? [first.id] : []; T.movingRows = r[3]; T.moving = r[3].map(function (m) { return m.id; }); T.at = Date.now();
      return fetchJobs(T.you);
    }).then(function () { T.loading = false; requestRender(); }, function () { T.loading = false; });
    return T;
  }
  // tilesOf: the three counts of the summary, each a way into the list, and
  // one bar that shows the whole migration by group.
  function tilesOf(s) {
    var g = s.groups || {}, tu = s.turns || {};
    var you = tu.you || 0, bad = g.problem || 0, ready = g.ready || 0, start = g['to-start'] || 0, auto = tu.auto || 0, done = tu.done || 0;
    var chip = function (tone, text) { return el('span', { class: 'tile-chip tone-' + tone }, text); };
    var tile = function (key, tone, n, href, icn, chips) {
      return el('a', { class: 'tile tone-' + tone, href: href, 'data-tile': key },
        el('span', { class: 'tile-top' }, el('span', { class: 'tile-icon', 'aria-hidden': 'true' }, icon(icn)), el('span', { class: 'tile-label' }, t(key === 'you' ? (AC.canAct() ? 'today.yourTurn' : 'machines.needs') : key === 'auto' ? 'today.moving' : 'today.sum.done'))),
        el('span', { class: 'tile-n' }, String(n)), el('span', { class: 'tile-chips' }, chips));
    };
    var seg = function (cls, n) { if (!n) return null; var x = el('span', { class: 'fleet-seg ' + cls }); x.style.setProperty('flex-grow', String(n)); return x; };
    return el('div', { class: 'summary' },
      el('div', { class: 'tiles' },
        // The number the headline says first: machines that are only not
        // started yet are their own chip, not part of it ("49 machines
        // need you" stood beside "Your turn 168").
        tile('you', bad ? 'bad' : you ? 'warn' : 'ok', you - start > 0 ? you - start : you, '#/machines?view=table&group=problem,ready,to-start', 'alert',
          [bad ? chip('bad', tn('today.sum.bad', bad, { n: bad })) : null, ready ? chip('info', tn('today.sum.ready', ready, { n: ready })) : null, start ? chip('neutral', tn('today.sum.start', start, { n: start })) : null]),
        tile('auto', 'info', auto, '#/machines?view=table&group=moving', 'refresh', s.copying ? [chip('info', tn('today.sum.busy', s.copying, { n: s.copying }))] : []),
        tile('done', 'ok', done, '#/machines?view=table&group=done', 'check', [])),
      el('div', { class: 'fleet', role: 'img', 'aria-label': [t(AC.canAct() ? 'today.yourTurn' : 'machines.needs') + ' ' + you, t('today.moving') + ' ' + auto, t('today.sum.done') + ' ' + done].join(', ') },
        seg('is-bad', bad), seg('is-you', you - bad), seg('is-auto', auto), seg('is-done', done)));
  }
  var RANK = { 'src-down': 0, failed: 0, 'src-offline': 1, 'rcv-offline': 1, 'plan-held': 1, synced: 2, 'waiting-vm': 3, ready: 4, 'create-vm': 5, setup: 6, 'src-offline-idle': 7 };
  // A cutover that failed comes first: it is the one in a maintenance window.
  function attentionRank(it) { return it.status === 'failed' && it.stage.at >= 4 ? -1 : RANK[it.status] != null ? RANK[it.status] : 8; }

  // refusedNotices: connections whose platform refused the sign-in kept
  // here (one rotated account can be many connections: one notice then).
  function refusedNotices() {
    var list = (A.S.connections || []).filter(function (c) { return c.unlocked && c.sign_in_refused; });
    if (!list.length) return [];
    var href = function (c) { return c.kind === 'hci' ? '#/destinations?q=' + enc(c.name) : signinHref(c); };
    if (list.length === 1) {
      var c = list[0];
      var one = U.callout('warn', t('signin.refused.title', { name: c.name }), el('p', null, t('signin.refused.today')), {
        icon: 'lock', cls: 'notice', actions: [U.linkButton(t('signin.refused.do'), href(c), { variant: 'secondary', size: 'sm', key: 'refused-' + c.name })] });
      one.setAttribute('data-refused-notice', '1');
      return [one];
    }
    var rows = el('ul', { class: 'signin-list' }, list.map(function (c) {
      return el('li', { class: 'signin-row', 'data-refused-conn': c.name }, el('span', { class: 'conn-dot is-warn', 'aria-hidden': 'true' }), el('span', { class: 'grow server-text' }, c.name),
        el('span', { class: 'muted small' }, { vsphere: 'VMware', nutanix: 'Nutanix AHV', hci: 'Sangfor HCI', scp: 'Sangfor SCP' }[c.kind] || ''),
        U.linkButton(t('signin.refused.do'), href(c), { variant: 'secondary', size: 'sm', key: 'refused-' + c.name }));
    }));
    var many = U.callout('warn', t('signin.refused.many', { n: list.length }), [el('p', null, t('signin.refused.today')),
      fold('refused-list', tn('locked.many.show', list.length, { n: list.length }), rows, 'fold-quiet')], { icon: 'lock', cls: 'notice signin-banner' });
    many.setAttribute('data-refused-notice', String(list.length));
    return [many];
  }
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
          U.linkButton(t('locked.action'), c.kind === 'hci' ? '#/destinations?q=' + enc(c.name) : signinHref(c), { variant: 'secondary', size: 'sm', key: 'signin-' + c.name }));
      }));
      return [U.callout('warn', tn('locked.many.title', list.length, { n: list.length }), [el('p', null, t(hci ? 'locked.many.bodyHci' : 'locked.many.body')),
        fold('signin-list', tn('locked.many.show', list.length, { n: list.length }), rows, 'fold-quiet')], { icon: 'lock', cls: 'notice signin-banner' })];
    }
    return M.lockedConns.map(function (c) {
      var used = (A.S.destinations || []).some(function (d) { return d.params && d.params.connection === c.name; });
      var hci = c.kind === 'hci';
      if (hci && !used) return null;
      return U.callout('warn', t(hci ? 'locked.hci.title' : 'locked.vs.title', { name: c.name }), el('p', null, t(hci ? 'locked.hci.body' : 'locked.vs.body', { name: c.name })), {
        icon: 'lock', cls: 'notice', actions: [U.linkButton(t('locked.action'), hci ? '#/destinations' : c.kind === 'nutanix' ? '#/add/nutanix' : '#/add/vmware', { variant: 'secondary', size: 'sm' })]
      });
    }).filter(Boolean);
  }
  // causeLabel: a cause (C.causeOf) in words.
  function causeLabel(k) {
    var i = k.indexOf(':'), kind = i < 0 ? k : k.slice(0, i), v = i < 0 ? '' : k.slice(i + 1);
    if (kind === 'step') return v ? t('cause.step', { step: HC.trail.label(v) }) : t('cause.failed');
    if (kind === 'via') return t('cause.via', { name: v });
    if (kind === 'locked') return t('cause.locked', { name: v });
    if (kind === 'dest') return t('cause.dest', { name: v });
    if (kind === 'silent-src') return t('cause.silentSrc');
    if (kind === 'silent-rcv') return t('cause.silentRcv');
    if (kind === 'source-off' || kind === 'plan-held') return t('cause.' + kind);
    if (kind === 'vm-claimed' || kind === 'vm-new-address' || kind === 'source-set-back') return t('fl.cause.' + kind, { v: v });
    return t('cause.other');
  }
  // signinHref: where a platform connection is signed in again (its row
  // on Add a machine).
  function signinHref(c) { return c.kind === 'scp' ? '#/destinations/scp?name=' + enc(c.name) : '#/add/' + (CONN_ROUTE[c.kind] || 'vmware') + '?conn=' + enc(c.name); }
  function eyebrow(it) { return t(it.claimed ? claimKey(it, 'status.claimed') : waitsAs(it) ? 'status.' + waitsAs(it) : 'eyebrow.' + it.status); }
  // A machine that is not reporting cannot be copied or cut over: its card
  // offers the way to the fix, not a button that would only fail.
  function silent(it) { var s = it.quiet || it.status; return s === 'src-offline' || s === 'rcv-offline'; }
  // queueRow: one line (name, what it needs, the action), the full card
  // folded under it. The open state survives a redraw.
  function queueRow(it) {
    A.folds = A.folds || {};
    var key = 'q-' + it.id;
    var acts = silent(it) ? [] : it.actions.filter(function (a) { return a.primary && a.id !== 'bind' && !((a.id === 'forget' || a.id === 'remove-forget')); });
    var d = el('details', { class: 'q-fold', open: A.folds[key] ? '' : null },
      el('summary', { class: 'q-head' }, el('span', { class: 'q-dot', 'aria-hidden': 'true' }),
        el('span', { class: 'needs-text' }, tf('needs.' + needsKey(it), { name: el('strong', null, it.name) })),
        icon('next', 'q-chev')),
      el('div', { class: 'q-body' }, turnCard(it, { inline: true })));
    d.addEventListener('toggle', function () { A.folds[key] = !!d.open; });
    return el('li', { class: 'needs-row tone-' + it.tone, 'data-item': it.id }, d,
      acts[0] ? el('span', { class: 'q-act' }, withTitle(actionButton(it, acts[0], it.status === 'synced' ? 'primary' : 'secondary', { size: 'sm', keyPrefix: 'q-' }))) :
        el('a', { href: machineHref(it), class: 'q-act needs-link', 'aria-label': t('common.detailsOf', { name: it.name }) }, t('common.open')));
  }
  // turnCard: the featured card; o.inline: the same story inside a folded
  // queue row (no name, no main action: the row has them).
  // withTitle: a button whose label may be cut short says it in full on hover.
  function withTitle(b) { if (!b.getAttribute('title')) b.setAttribute('title', b.textContent); return b; }
  function turnCard(it, o) {
    o = o || {};
    var s = story(it), hero = o.inline ? 'plain' : it.tone === 'bad' ? 'hero-bad' : it.status === 'synced' ? 'hero-ready' : 'plain';
    var acts = silent(it) ? [] : it.actions.filter(function (a) { return a.id !== 'bind' && a.id !== 'interval' && a.id !== 'delete' && a.id !== 'remove-agent' && !((a.id === 'forget' || a.id === 'remove-forget') && !a.primary); });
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
  // without the jobs): name, percent, status and what the manager says.
  function movingRowLean(r) {
    var busy = r.percent > 0;
    return el('div', { class: 'moving-item' + (busy ? ' is-busy' : ''), 'data-moving-row': r.id },
      el('a', { class: 'moving-row' + (busy ? ' is-busy' : ''), href: '#/machine/' + enc(r.id) },
        el('span', { class: 'moving-top' }, el('span', { class: 'moving-name', title: r.name }, r.name),
          busy ? el('span', { class: 'moving-pct' }, Math.floor(r.percent) + '%') : U.badge(r.paused ? 'warn' : 'info', r.paused ? t('status.paused') : t('status.' + r.status))),
        el('span', { class: 'moving-mid' }, busy ? U.progress(r.percent, t('prog.aria', { name: r.name })) : null,
          el('span', { class: 'moving-text is-clamped clamp-2' }, r.queue_pos ? t('fl.inLine', { pos: r.queue_pos, len: r.queue_len || r.queue_pos, what: waitsFor(r).what }) : [r.left_s ? t('fl.left', { left: C.duration(r.left_s) }) : '', r.detail].filter(Boolean).join(' · ')))));
  }
  function movingLink(it) {
    var top, mid;
    if (it.stage.busy) {
      var eta = etaOf(it), p = it.job.progress;
      top = el('span', { class: 'moving-pct' }, p && p.total_size ? Math.floor(eta.pct) + '%' : '…');
      mid = el('span', { class: 'moving-mid' }, U.progress(p && p.total_size ? eta.pct : 0, t('prog.aria', { name: it.name }), it.status === 'cutting-over' ? 'warn' : null),
        el('span', { class: 'moving-text' }, progressText(it, eta)));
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
        el('li', { class: hasHci ? 'is-done' : '' }, el('strong', null, t('empty.s1.title')), el('span', null, hasHci ? t('empty.s1.done') : t('empty.s1.text')),
          hasHci ? null : el('a', { href: '#/destinations/new' }, t('empty.s1.link'))),
        el('li', null, el('strong', null, t('empty.s2.title')), el('span', null, t(links ? 'empty.s2.signed' : 'empty.s2.text')), links),
        el('li', null, el('strong', null, t('empty.s3.title')), el('span', null, t('empty.s3.text')))),
      communityLine('first-community'));
  }

  // --------------------------------------------------------- All machines
  function machinesView(r) { if (!hasCap('machines') && !AC.limited()) return 'lanes'; if (A.lean) return 'table'; var v = (r.q && r.q.view) || store('view') || 'table'; return v === 'lanes' ? 'lanes' : 'table'; }
  // filtered: the address of the list names a search or a filter.
  function filtered(q) { return Object.keys(q || {}).some(function (k) { return k !== 'view' && !!q[k]; }); }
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
          el('p', { class: 'page-sub', 'data-sum-total': s ? String(s.total) : '' }, s ? (s.total ? t('machines.sub', { total: tn('common.machines', s.total, { n: s.total }), auto: s.turns.auto || 0, you: s.turns.you || 0, done: s.turns.done || 0 }) : t('machines.subEmpty')) : '\u00a0'),
          // On a lean console the page holds only a few of the jobs: their
          // number is not the manager's ("No copy is running" while 140 did).
          !A.lean && A.M && A.M.counts.total ? wireLine() : null),
        el('div', { class: 'page-actions' }, viewSeg(q, view), s && s.total ? exportMenu() : null)));
      page.appendChild(FL.machinesTable(r));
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
        el('p', { class: 'page-sub' }, c.total ? t('machines.sub', { total: tn('common.machines', c.total, { n: c.total }), auto: c.auto, you: c.you, done: c.done }) : t('machines.subEmpty')),
        c.total ? wireLine() : null),
      el('div', { class: 'page-actions' }, viewSeg(q, view), (A.S.jobs || []).length ? exportMenu() : null)));
    if (!c.total) {
      page.appendChild(U.empty('lanes', t('machines.emptyTitle'), t('empty.text'), [U.linkButton(t('act.addFirst'), '#/add', { variant: 'primary', icon: 'plus' })]));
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
  function filterName(k) {
    if (k !== 'lane5') return t('filter.' + k);
    var n = laneName(5);
    return n === t('step.done') ? t('filter.lane5') : t('filter.lane5.as', { step: n.charAt(0).toLowerCase() + n.slice(1) });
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
        body = items.length ? el('div', { class: 'lane-done' }, el('span', { class: 'lane-done-n' }, String(items.length)),
          el('span', { class: 'muted small' }, tn('lane.doneText', items.length, { n: items.length })),
          el('ul', { class: 'lane-done-list' }, items.slice().sort(function (a, b) { return b.created - a.created; }).slice(0, 4).map(function (it) { return el('li', null, el('a', { href: machineHref(it) }, it.name)); })))
          : el('div', { class: 'lane-empty' }, t('lane.empty.5'));
      } else if (!items.length) body = el('div', { class: 'lane-empty' }, t('lane.empty.' + i));
      else body = el('div', { class: 'lane-tokens', role: 'list' }, items.slice().sort(function (a, b) { return attentionRank(a) - attentionRank(b) || C.compareNames(a.name, b.name); })
        .slice(0, items.length > LANE_MAX + 2 ? LANE_MAX : items.length).map(token));
      var more = items.length > LANE_MAX + 2 && i !== 5 ? el('a', { class: 'lane-more', href: '#/machines?view=table&f=lane' + i }, t('lane.more', { n: items.length - LANE_MAX })) : null;
      if (i === 5 && items.length > 4) more = el('a', { class: 'lane-more', href: '#/machines?view=table&f=lane5' }, t('lane.seeAll', { n: items.length }));
      return el('section', { class: 'lane' + (i === 5 ? ' is-last' : ''), role: 'listitem', 'aria-label': laneName(i) }, head, body, more);
    }));
  }
  function needsKey(it) {
    return waitsAs(it) || { 'src-down': 'srcDown', 'plan-held': 'planHeld', failed: 'failed', 'src-offline': 'srcOff', 'rcv-offline': 'rcvOff', synced: 'synced', 'waiting-vm': 'waiting', ready: 'ready', 'create-vm': 'create', setup: 'setup', 'src-offline-idle': 'idleOff' }[it.status] || 'other';
  }
  function shortStatus(it) {
    var j = it.job || {}, now = Date.now();
    switch (it.status) {
      case 'setup': return [it.os, C.size(it.size)].filter(Boolean).join(' · ');
      case 'src-offline-idle': case 'src-offline': return t('short.srcOff', { ago: C.ago(it.src.last_seen, now) });
      case 'rcv-offline': return t('short.rcvOff', { ago: C.ago(it.rcv.last_seen, now) });
      case 'synced': if (it.planAt) return t('plan.short', { at: planTime(it.planAt) }); var lp = C.lastOkCopy(j); return j.interval_min > 0 ? t('short.syncedNext', { time: lp ? C.clock(lp.start) : '—', next: C.clock(j.next_sync) || '—' }) : t('short.synced', { time: lp ? C.clock(lp.start) : '—' });
      case 'scheduled-first': return t('short.schedFirst', { time: C.clock(j.next_sync) });
      case 'copying-first': case 'copying': case 'cutting-over':
        var p = j.progress, e = etaOf(it);
        if (p && p.phase === 'opening' && p.opening) return t('prog.opening', { what: p.opening });
        if (!p || !p.total_size) return t('prog.starting');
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
  function machineTable(q) {
    var f = A.forms.table || (A.forms.table = {});
    if (f.q !== (q.q || '') || f.f !== (q.f || 'all')) f.scrollTop = 0;
    f.q = q.q || ''; f.f = q.f || 'all'; f.s = q.s || 'attention';
    var results = el('div', { class: 'table-results' });
    var timer = null;
    var update = function (push) {
      var h = hashWith('/machines', { view: 'table', q: f.q, f: f.f === 'all' ? '' : f.f, s: f.s === 'attention' ? '' : f.s });
      if (push) loc.hash = h; else replaceHash(h);
      f.scrollTop = 0;
      replace(results, tableBody(f));
    };
    // Typing is answered at once in a short list; in a long one after a
    // pause, so every key does not search thousands of machines.
    var search = U.input(f, 'q', { type: 'search', placeholder: t('table.searchPh'), key: 'tbl-q', onInput: function () {
      if (timer) root.clearTimeout(timer);
      if (A.M.items.length <= 300) { update(false); return; }
      timer = root.setTimeout(function () { timer = null; update(false); }, 180);
    } });
    search.setAttribute('aria-label', t('table.search'));
    // The states as chips with their counts; a step chosen from the
    // pipeline (or a cause from Today) shows as one more chip.
    var chips = el('div', { class: 'chips', role: 'group', 'aria-label': t('table.filter') });
    var drawChips = function () {
      while (chips.firstChild) chips.removeChild(chips.firstChild);
      var keys = ['all', 'you', 'problem', 'ready', 'auto', 'done'];
      if (keys.indexOf(f.f) < 0) keys.push(f.f);
      var ctx = searchCtx();
      keys.forEach(function (k) {
        var n = C.filterItems(A.M.items, '', k, 'name', ctx).length;
        var label = k.indexOf('cause:') === 0 ? causeLabel(k.slice(6)) : filterName(k);
        chips.appendChild(el('button', { type: 'button', class: 'chip chip-' + k.replace(/[^\w-]/g, '-'), 'aria-pressed': f.f === k ? 'true' : 'false', key: 'tbl-f-' + k, 'data-filter': k,
          on: { click: function () { f.f = k; drawChips(); update(false); } } }, el('span', null, label), el('span', { class: 'chip-n' }, String(n))));
      });
    };
    drawChips();
    var bar = el('div', { class: 'toolbar', role: 'search' },
      el('div', { class: 'search' }, icon('search'), search),
      U.field(t('table.sort'), U.select(f, 's', C.SORTS.map(function (k) { return [k, t('sort.' + k)]; }), { key: 'tbl-s', onChange: function () { update(false); } }), { cls: 'field-inline' }));
    replace(results, tableBody(f));
    return el('div', { class: 'table-view' }, el('div', { class: 'table-tools' }, bar, chips), results);
  }
  // The table draws only the rows in view (plus some above and below), so
  // thousands of machines cost what a screenful does. Selection lives in
  // f.sel by id and survives scrolling, searching and new states.
  var ROW_H = 64, OVERSCAN = 12;
  function tableBody(f) {
    var M = A.M, rows = C.filterItems(M.items, f.q, f.f, f.s, searchCtx());
    var count = el('p', { class: 'muted small table-count', role: 'status' }, t('table.count', { shown: rows.length, total: M.items.length }));
    if (!rows.length) return el('div', null, count, U.empty('search', t('table.noneTitle'), t('table.noneText')));
    var th = function (k) { return el('th', { scope: 'col' }, t(k)); };
    var sel = f.sel || (f.sel = {});
    Object.keys(sel).forEach(function (id) { var x = M.byId(id); if (!x || x.job.state === 'done') delete sel[id]; });
    // Everything that matches, not only the rows drawn.
    var jobsShown = rows.filter(function (it) { return it.kind === 'job' && it.job.state !== 'done'; });
    var holder = el('div', { class: 'table-body' }), tbody = el('tbody'), bulkHost = el('div', { class: 'bulk-host' });
    var pickAll = el('input', { type: 'checkbox', class: 'check-input', 'aria-label': t('bulk.pickAll'), 'data-pick': 'all', key: 'pick-all' });
    var matching = el('span', { class: 'pick-matching' });
    var picksChanged = function () {
      var on = jobsShown.filter(function (it) { return sel[it.id]; }).length;
      pickAll.checked = on > 0 && on === jobsShown.length;
      pickAll.indeterminate = on > 0 && on < jobsShown.length;
      pickAll.disabled = !jobsShown.length;
      Array.prototype.forEach.call(tbody.querySelectorAll('input[data-pick]'), function (c) {
        c.checked = !!sel[c.getAttribute('data-pick')];
        var tr = c.closest('tr'); if (tr) tr.classList.toggle('is-picked', c.checked);
      });
      while (matching.firstChild) matching.removeChild(matching.firstChild);
      if (jobsShown.length > 1 && on < jobsShown.length) {
        var mb = button(tn('table.pickMatching', jobsShown.length, { n: jobsShown.length }), { variant: 'quiet', size: 'sm', key: 'pick-matching', cls: 'pick-matching-btn',
          onClick: function () { jobsShown.forEach(function (it) { sel[it.id] = true; }); picksChanged(); } });
        mb.setAttribute('data-pick-matching', String(jobsShown.length));
        matching.appendChild(mb);
      }
      replace(bulkHost, bulkBar(f, picksChanged) || el('span', { hidden: true }));
      holder.className = 'table-body' + (Object.keys(sel).length ? ' has-bulk' : '');
    };
    pickAll.addEventListener('change', function () { var on = pickAll.checked; jobsShown.forEach(function (it) { if (on) sel[it.id] = true; else delete sel[it.id]; }); picksChanged(); });
    var pick = function (it) {
      var c = el('input', { type: 'checkbox', class: 'check-input', checked: !!sel[it.id], 'aria-label': t('bulk.pick', { name: it.name }), 'data-pick': it.id, key: 'pick-' + it.id });
      c.addEventListener('change', function () { if (c.checked) sel[it.id] = true; else delete sel[it.id]; picksChanged(); });
      return c;
    };
    var rowFor = function (it, i) {
      var j = it.job || {};
      return el('tr', { class: (it.tone === 'bad' ? 'is-bad' : '') + (sel[it.id] ? ' is-picked' : ''), 'aria-rowindex': String(i + 2) },
        el('td', { class: 'cell-pick' }, it.kind === 'job' && j.state !== 'done' ? pick(it) : null),
        el('td', { class: 'cell-name' }, el('a', { href: machineHref(it), class: 'row-link', title: it.name, key: 'row-' + it.id }, it.name), el('div', { class: 'muted small cell-sub' }, it.os || '—'),
          C.planned(j) ? el('div', { class: 'small cell-sub', 'data-plan-row': it.id }, t('plan.short', { at: planTime(C.planned(j)) })) : null),
        el('td', { class: 'nowrap' }, miniSteps(it), el('span', { class: 'mini-label' }, el('span', { class: 'step-chip' }, (shownStage(it).done ? 6 : Math.min(shownStage(it).at + 1, 6)) + '/6'), ' ', it.lane === 5 && scpPlaced(it.job) ? t('step.done.scp') : t(C.STEPS[it.lane]))),
        el('td', null, U.badge(it.tone, statusLabel(it))),
        it.stage.busy && j.progress && j.progress.total_size ? live(it, function (x) {
          return el('td', { class: 'cell-progress' }, x.job.progress && x.job.progress.total_size ? [U.progress(etaOf(x).pct, t('prog.aria', { name: x.name })), el('span', { class: 'small muted' }, shortStatus(x))] : el('span', { class: 'small' }, lastCopyText(x)));
        }) : el('td', { class: 'cell-progress' }, el('span', { class: 'small' }, lastCopyText(it))),
        el('td', { class: 'cell-dest' }, it.kind === 'job' ? whereLabel(j) : '—'),
        el('td', { class: 'nowrap' }, it.kind === 'job' && j.state !== 'done' ? C.intervalText(j.interval_min) : '—'));
    };
    var spacer = function (n) { var td = el('td', { colspan: '7' }); td.style.setProperty('height', (n * ROW_H) + 'px'); return el('tr', { class: 'vt-spacer', 'aria-hidden': 'true' }, td); };
    var wrap = el('div', { class: 'table-wrap is-windowed', tabindex: '0', role: 'region', 'aria-label': t('table.rowsLabel', { n: rows.length }), 'data-rows': String(rows.length) });
    var first = -1;
    var draw = function () {
      var view = wrap.clientHeight || root.innerHeight || 900;
      var top = Math.max(0, Math.floor((f.scrollTop || 0) / ROW_H) - OVERSCAN);
      var n = Math.ceil(view / ROW_H) + 2 * OVERSCAN, end = Math.min(rows.length, top + n);
      if (top === first) return;
      first = top;
      var a = doc.activeElement, focusKey = a && a !== doc.body && wrap.contains(a) && a.getAttribute ? a.getAttribute('data-key') : null;
      while (tbody.firstChild) tbody.removeChild(tbody.firstChild);
      if (top) tbody.appendChild(spacer(top));
      for (var i = top; i < end; i++) tbody.appendChild(rowFor(rows[i], i));
      if (end < rows.length) tbody.appendChild(spacer(rows.length - end));
      tbody.setAttribute('data-window', top + '-' + end);
      if (focusKey) { var back2 = findKey(tbody, focusKey); if (back2 && back2.focus) back2.focus(); }
    };
    var queued = false;
    wrap.addEventListener('scroll', function () {
      f.scrollTop = wrap.scrollTop;
      if (queued) return;
      queued = true;
      (root.requestAnimationFrame || function (fn) { return root.setTimeout(fn, 16); })(function () { queued = false; draw(); });
    });
    wrap.appendChild(el('table', { class: 'table jobs-table', 'aria-rowcount': String(rows.length + 1) },
      el('thead', null, el('tr', { 'aria-rowindex': '1' }, el('th', { scope: 'col', class: 'cell-pick' }, pickAll), th('col.machine'), th('col.step'), th('col.status'), th('col.progress'), th('col.dest'), th('col.schedule'))),
      tbody));
    draw();
    // Back where it was after a new state: once the rows exist.
    if (f.scrollTop) root.setTimeout(function () { if (wrap.scrollTop !== f.scrollTop) wrap.scrollTop = f.scrollTop; first = -1; draw(); }, 0);
    holder.appendChild(el('div', { class: 'table-count-row' }, count, matching));
    holder.appendChild(wrap);
    holder.appendChild(bulkHost);
    picksChanged();
    return holder;
  }
  // miniSteps: the six steps as six small bars.
  // shownStage: the steps as the rail draws them. A machine that is cut
  // over but was not handed to its SCP tenant has not reached step 6: the
  // rail stops there in red instead of reading "all done" under a red badge.
  function shownStage(it) {
    return it.status === 'handover-failed' ? { at: 5, done: false, busy: false, okPass: true } : it.stage;
  }
  function miniSteps(it) {
    var sg = shownStage(it), n = sg.done ? 6 : sg.at;
    var box = el('span', { class: 'mini-steps', 'aria-hidden': 'true' });
    for (var i = 0; i < 6; i++) box.appendChild(el('span', { class: 'mini-step' + (i < n ? ' is-done' : i === n ? (it.tone === 'bad' ? ' is-err' : ' is-now') : '') }));
    return box;
  }
  // bulkBar: what can be done with the chosen machines. Each order goes only
  // to the machines that offer it on their own page; the number says how many.
  function bulkBar(f, changed) {
    var M = A.M, sel = f.sel || {};
    var chosen = Object.keys(sel).map(function (id) { return M.byId(id); }).filter(Boolean);
    if (!chosen.length) return null;
    var can = function (id) { return chosen.filter(function (it) { return it.actions.some(function (a) { return a.id === id; }); }); };
    var send = function (list, action, arg) {
      // One after the other, so that an error names its machine.
      var ok = 0, bad = [];
      return list.reduce(function (p, it) {
        return p.then(function () {
          return api('/api/jobs/' + enc(it.job.id) + '/' + action + (arg != null ? '?arg=' + enc(arg) : ''), { method: 'POST' })
            .then(function () { ok++; }, function (e) { bad.push(it.name + ': ' + ((e && e.message) || e)); });
        });
      }, Promise.resolve()).then(function () {
        if (bad.length) U.toast(t('bulk.someFailed', { ok: ok, bad: bad.length, first: bad[0] }), 'bad');
        else U.toast(tn('bulk.done', ok, { n: ok }), 'ok');
        f.sel = {};
        return load();
      });
    };
    // A long choice names the first ones and counts the rest.
    var names = function (list) {
      var NAMES = 40;
      return el('ul', { class: 'bulk-names' }, list.slice(0, NAMES).map(function (it) { return el('li', null, icon('server'), it.name); }),
        list.length > NAMES ? el('li', { class: 'bulk-more' }, tn('bulk.andMore', list.length - NAMES, { n: list.length - NAMES })) : null);
    };
    var sync = can('sync'), plan = can('plan'), cut = can('cutover');
    var b = function (label, list, key, onClick, variant) {
      return button(label + ' (' + list.length + ')', { variant: variant || 'secondary', size: 'sm', key: 'bulk-' + key, disabled: !list.length || isOffline(), onClick: onClick });
    };
    return el('div', { class: 'bulk-bar', role: 'region', 'aria-label': t('bulk.title'), 'data-bulk': String(chosen.length) },
      el('strong', { class: 'bulk-n' }, tn('bulk.chosen', chosen.length, { n: chosen.length })),
      b(t('bulk.sync'), sync, 'sync', function () { return send(sync, 'sync'); }),
      b(t('bulk.plan'), plan, 'plan', function () {
        var holder = { at: '' };
        var body = el('div', null,
          U.field(t('plan.label'), U.input(holder, 'at', { type: 'datetime-local', key: 'bulk-plan-at' }), { hint: t('plan.hint') }),
          el('p', { class: 'dialog-sub' }, t('bulk.planList')), names(plan), el('p', { class: 'muted small' }, t('bulk.together')));
        return U.dialog({ title: tn('bulk.planTitle', plan.length, { n: plan.length }), body: body, confirm: t('act.planSave'), danger: true, icon: 'clock', cls: 'dialog-wide', typed: String(plan.length), typedLabel: t('bulk.typeCount', { n: plan.length }) })
          .then(function (ok) {
            if (!ok) return;
            var d = new Date(holder.at);
            if (!holder.at || isNaN(d.getTime()) || d.getTime() <= Date.now()) { U.toast(t('plan.past'), 'bad'); return; }
            return send(plan, 'cutover-at', d.toISOString());
          });
      }),
      b(t('bulk.cutover'), cut, 'cutover', function () {
        var body = el('div', null, el('p', { class: 'dialog-sub' }, t('bulk.cutList')), names(cut),
          U.callout('warn', t('bulk.together'), el('p', null, t('bulk.cutEach'))));
        return U.dialog({ title: tn('bulk.cutTitle', cut.length, { n: cut.length }), body: body, confirm: t('act.cutoverNow'), danger: true, icon: 'next', cls: 'dialog-wide', typed: String(cut.length), typedLabel: t('bulk.typeCount', { n: cut.length }) })
          .then(function (ok) { if (ok) return send(cut, 'cutover'); });
      }, 'danger'),
      button(t('bulk.clear'), { variant: 'quiet', size: 'sm', key: 'bulk-clear', onClick: function () { Object.keys(sel).forEach(function (k) { delete sel[k]; }); if (changed) changed(); else render(); } }));
  }
  function lastCopyText(it) {
    if (it.kind !== 'job') return shortStatus(it);
    var lp = C.lastOkCopy(it.job);
    if (!lp) return t('copies.none');
    return t('copies.lastShort', { when: C.when(lp.start, Date.now()), changed: C.size(lp.changed) });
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
    var page = el('div', { class: 'page page-detail' });
    page.appendChild(back('#/machines', t('nav.machines')));
    // One band: who this is, where it stands, and the six steps.
    page.appendChild(el('header', { class: 'machine-head tone-' + it.tone },
      el('div', { class: 'detail-head' },
        el('span', { class: 'mh-tile', 'aria-hidden': 'true' }, icon(PLATFORM_ICON[it.platform] || 'server')),
        el('div', { class: 'mh-id' },
          el('div', { class: 'mh-line' }, el('h1', { class: 'page-title' }, it.name), U.badge(it.tone, statusLabel(it)), untestedBadge(it.platform)),
          el('p', { class: 'page-sub' }, metaLine(it)), originLine(it)),
        j ? el('div', { class: 'detail-report' }, reportLink({ job: j.id })) : null),
      U.steps(shownStage(it), it.tone, 'lg', scpPlaced(it.job) ? t('step.done.scp') : null)));
    var un = untestedNote(it.platform);
    if (un) page.appendChild(un);
    var other = otherManagerCard(it);
    if (other) page.appendChild(other);
    var busy = it.stage.busy;
    var next = el('div', { class: 'next tone-' + it.tone + (busy ? ' is-busy' : '') },
      el('div', { class: 'next-head' },
        el('span', { class: 'next-icon', 'aria-hidden': 'true' }, icon(busy ? 'refresh' : TONE_ICON[it.tone] || 'info')),
        el('div', { class: 'next-titles' }, it.status === 'done' ? null : el('p', { class: 'next-eyebrow' }, t('detail.next')), el('h2', { class: 'next-title' }, s.title))),
      el('p', { class: 'next-body', 'data-plan': s.planSaid ? '1' : null }, s.body, s.extra ? ' ' + s.extra : ''),
      s.server ? el('blockquote', { class: 'server-says' }, el('span', { class: 'server-label' }, s.serverLabel || t('common.managerSays')), U.hintText('dsrv-' + it.id, s.server, { cls: 'server-text', lines: 3, min: 200 })) : null,
      s.todo ? el('p', { class: 'todo' }, el('strong', null, t('common.whatToDo')), ' ', s.todo) : null,
      fixHere(it),
      checkLine(it, s.checkSaid),
      s.quiet ? el('p', { class: 'quiet-line small', 'data-story-quiet': '1' }, icon('info'), el('span', null, s.quiet)) : null,
      refusedVM(j, s),
      s.iso ? jobIso(j) : null,
      j && recordWrongLoud(j) ? recordWrongCallout(j.record_wrong, false, j) : null,
      j ? trackingCallout(it, false) : null,
      j && j.unreadable && j.state !== 'done' ? unreadableJob(j, false) : null,
      heardLine(j),
      busy ? progressBlock(it) : null,
      j && j.queued_at && !C.isZeroTime(j.queued_at) && it.status !== 'queued' ? el('p', { class: 'plan-note', 'data-queued': '1' }, icon('clock'), el('span', null, inLineNote(j, it))) : null,
      C.cutOrdered(j) ? (it.status === 'synced' ? null : el('p', { class: 'plan-note', 'data-plan': 'ordered' }, icon('clock'), el('span', null, t('cut.ordered', { at: planTime(C.cutOrdered(j)) }))))
        : C.planned(j) && !it.planHeld && !s.planSaid ? el('p', { class: 'plan-note', 'data-plan': '1' }, icon('clock'), el('span', null, t('plan.note', { at: planTime(C.planned(j)), when: C.when(j.cutover_plan, Date.now()) }))) : null,
      // Why a planned cutover will not start, or waits, and one that did not
      // start: on the page, not only in the record. Said by the story above
      // where the machine does nothing else.
      it.planHeld && it.status !== 'plan-held' ? el('p', { class: 'plan-note tone-warn', 'data-plan-held': '1' }, icon('alert'), el('span', null, t('story.planHeld.title') + STOP() + planHeldBody(j, Date.now()) + ' ', el('span', { class: 'server-text' }, C.managerText(j.plan_held)))) : null,
      j && (j.cutover_waits || C.planned(j) && j.plan_wait) && !it.planHeld ? el('p', { class: 'plan-note tone-warn', 'data-plan-wait': '1' }, icon('clock'), el('span', null, t('plan.waits') + ' ', el('span', { class: 'server-text' }, C.managerText(j.cutover_waits || j.plan_wait)))) : null,
      !C.planned(j) && j.plan_missed && j.state !== 'done' && j.state !== 'cutover' ? el('p', { class: 'plan-note tone-warn', 'data-plan-missed': '1' }, icon('alert'),
        el('span', null, t(j.plan_missed.asked ? 'plan.missedAsked' : 'plan.missed', { at: planTime(Date.parse(j.plan_missed.at)) }) + ' ', el('span', { class: 'server-text' }, C.managerText(j.plan_missed.why)), STOP() + t('plan.missedDo')),
        AC.canAct() ? button(t('plan.seen'), { variant: 'quiet', size: 'sm', key: 'plan-seen-' + j.id, onClick: function () { return perform(it, { id: 'plan-seen' }); } }) : null) : null,
      olderImageNote(it, s.iso),
      testNote(it),
      noToolsNote(it),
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
    var rows = [[t('origin.site'), o.site === 'local' ? t('fl.siteLocal') : o.site], [t('origin.connection'), o.connection], [t('origin.platform'), o.platform ? t('fl.plat.' + o.platform) : ''],
      [t('origin.datacenter'), o.datacenter], [t('origin.cluster'), o.cluster], [t('origin.host'), o.host], [t('origin.folder'), o.folder],
      [t('origin.networks'), (o.networks || []).join(', ')], [t('origin.datastores'), (o.datastores || []).join(', ')],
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
      el('p', { class: 'muted small' }, t(it.status === 'cutting-over' ? 'story.cutting.note' : 'story.copying.note')),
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
  function progressNow(it) {
    var e = etaOf(it), p = it.job.progress;
    return el('div', { class: 'progress-live' },
      el('div', { class: 'progress-top' }, U.ring(p && p.total_size ? e.pct : 0, it.status === 'cutting-over' ? 'warn' : null),
        el('div', { class: 'progress-nums' }, el('span', { class: 'progress-pct' }, p && p.total_size ? Math.floor(e.pct) + '%' : '…'),
          e.bps > 0 && !isOffline() ? el('span', { class: 'progress-rate' }, t('machines.rate', { size: C.size(e.bps) })) : null)),
      U.progress(p && p.total_size ? e.pct : 0, t('prog.aria', { name: it.name }), it.status === 'cutting-over' ? 'warn' : null),
      el('p', { class: 'muted small' }, progressText(it, e),
        p && p.sent_bytes ? ' · ' + t('prog.sent', { size: C.size(p.sent_bytes) }) : '',
        p && p.disks > 1 ? ' · ' + t('prog.disk', { n: p.disk + 1, of: p.disks }) : '',
        p && p.read_errors ? ' · ' + t('prog.readErrors', { n: p.read_errors }) : ''));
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
      rows.push([t('travel.limit'), lim ? t('travel.limit.' + lim + (lim === 'read' && via ? 'Via' : ''), { pct: Math.round(best * 100 / total) }) : t('travel.limit.none')]);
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
    if (!k || roomWait(j) || retryPending(j) || /^paused by the manager: /.test(j.detail) || s && s.server === C.managerText(j.detail)) return null; // the story says it
    return el('p', { class: 'plan-note calm-note', 'data-calm': k }, icon(k === 'retry' ? 'refresh' : 'clock'), el('span', { class: 'server-text' }, C.managerText(j.detail)));
  }
  function actionsCard(it) {
    if (!AC.canAct()) return el('div', { class: 'card card-actions-panel', 'data-look-only': '1' }, el('h2', { class: 'card-title' }, t('detail.actions')), el('p', { class: 'muted small' }, t('acct.lookOnly')));
    // After the migration, Remove agent lives in the Clean up block.
    // Stop this copy sits under the progress bar (progressBlock).
    // A cutover that waits for a person is given up from here.
    var j = it.job, acts = it.actions.filter(function (a) { return a.id !== 'bind' && (a.id !== 'stop' || a.waits || j.state === 'failed' || it.status === 'handover-failed') && !(a.id === 'remove-agent' && it.job.state === 'done'); });
    var primary = acts.filter(function (a) { return a.primary; })[0];
    // In sight: the one thing to do and what belongs to it. Rarely needed
    // ones wait behind "More"; what takes something away sits at the foot.
    var RARE = { interval: 1 }, FOOT = { 'remove-agent': 1, stop: 1 };
    var others = acts.filter(function (a) { return !a.primary && a.id !== 'delete' && !RARE[a.id] && !FOOT[a.id]; });
    var rare = acts.filter(function (a) { return !a.primary && RARE[a.id]; });
    var foot = acts.filter(function (a) { return !a.primary && FOOT[a.id]; });
    var del = acts.filter(function (a) { return a.id === 'delete'; })[0];
    var cut = primary && primary.id === 'cutover' ? primary : null;
    var cutSecondary = !cut ? acts.filter(function (a) { return a.id === 'cutover'; })[0] : null;
    var card = el('div', { class: 'card card-actions-panel' });
    // The button comes first, what it does below it: on a failed machine
    // the list used to push the button off the screen.
    var lastPass = C.lastPass(j);
    var silentNow = silent(it);
    var cutList = null;
    if (cut || cutSecondary) {
      // The story above already says the state: the card is "Actions".
      card.appendChild(el('h2', { class: 'card-title' }, t('detail.actions')));
      cutList = fold('cut-what-' + it.id, t('cut.allSteps'), [el('p', { class: 'fold-sub' }, t('cut.listTitle')),
        el('ol', { class: 'cut-steps' }, C.cutoverSteps(j, it.manual, C.hasAgent(it.src), null, it.src).map(function (k) { return el('li', null, t(k)); }))], 'cut-what fold-quiet', 'list');
    } else if (!primary && !others.length && !rare.length && !foot.length) {
      card.appendChild(el('h2', { class: 'card-title' }, t('detail.actions')));
      // "Nothing to do" is only said when nothing is: a finished machine
      // may still have its clean-up open.
      var leftN = cleanLeft(it);
      card.appendChild(el('p', { class: 'muted small', 'data-left': leftN ? String(leftN) : null }, it.stage.busy ? t('detail.busyNoActions') : leftN ? tn('detail.leftClean', leftN, { n: leftN }) : t('detail.noActions')));
    } else card.appendChild(el('h2', { class: 'card-title' }, t('detail.actions')));
    var col = el('div', { class: 'stack' });
    // A cutover cannot start while the source or the new VM is not
    // reporting: say so instead of offering a button that only fails.
    var cutBtn = function (a, variant) {
      if (!silentNow) return actionButton(it, a, variant, { keyPrefix: 'd-' });
      return el('div', { 'data-cut-not-now': it.status }, button(t(a.label), { variant: 'secondary', disabled: true, key: 'd-' + it.id + ':cutover-off' }),
        el('p', { class: 'muted small action-note' }, t((it.quiet || it.status) === 'src-offline' ? 'cut.notNow.src' : 'cut.notNow.rcv')));
    };
    if (primary) col.appendChild(primary.id === 'cutover' ? cutBtn(primary, 'primary') : actionButton(it, primary, 'primary', { keyPrefix: 'd-' }));
    if (cutSecondary && cutSecondary !== primary) col.appendChild(cutBtn(cutSecondary, 'secondary'));
    if ((cut || cutSecondary) && !silentNow) col.appendChild(el('p', { class: 'muted small action-note' }, t('cut.note')));
    if (cutList) col.appendChild(cutList);
    others.filter(function (a) { return a !== cutSecondary; }).forEach(function (a) {
      var b = actionButton(it, a, 'secondary', { keyPrefix: 'd-' });
      col.appendChild(b);
      // The schedule in force goes under the button, not into its label:
      // a long label does not fit the narrow card.
      if (a.id === 'verify') col.appendChild(el('p', { class: 'muted small action-note', 'data-verify-cost': '1' }, t('act.verifyNote')));
    });
    // The diagnostics are asked for when something is wrong: in sight then,
    // otherwise behind "More" (they are also in the Activity tab's header).
    var wrong = it.tone === 'bad' || j.state === 'failed';
    var moreItems = rare.map(function (a) { return actionButton(it, a, 'quiet', { keyPrefix: 'd-' }); });
    if (!wrong) moreItems.push(downloadLink(it, 'quiet', null, 'd-dl-'));
    if (moreItems.length) col.appendChild(U.more(t('bulk.more'), moreItems, { key: 'd-more-' + it.id, variant: 'quiet' }));
    card.appendChild(col);
    if (wrong) card.appendChild(el('div', { class: 'card-diag' }, downloadLink(it, 'secondary', 'sm', 'd-dl-'), el('p', { class: 'muted small hint-line' }, U.hintText('dlh-' + it.id, t('trail.downloadHint')))));
    if (del || foot.length) card.appendChild(el('div', { class: 'card-foot' }, foot.map(function (a) { return actionButton(it, a, 'quiet-danger', { keyPrefix: 'd-' }); }),
      del ? actionButton(it, del, 'quiet-danger', { keyPrefix: 'd-' }) : null, del ? el('span', { class: 'muted small' }, j.state === 'done' ? tw('detail.removeDoneHint', j) : t('detail.removeHint')) : null));
    return card;
  }
  // fixHere: a new VM that could not be made is most often fixed by another
  // name or another place for it. Those controls are in the Settings card,
  // which may be far below: the failure box opens them and goes there.
  function fixHere(it) {
    var j = it.job;
    if (!j || j.state !== 'failed' || j.vm || !AC.canAct()) return null;
    var goTo = function (sel) {
      render();
      var n = A.mainEl && A.mainEl.querySelector(sel);
      if (n && n.scrollIntoView) n.scrollIntoView({ block: 'center' });
      var f = n && n.querySelector && n.querySelector('input,select');
      if (f && f.focus) f.focus();
    };
    return el('div', { class: 'row', 'data-fix-here': '1' }, el('span', { class: 'small muted' }, t('fix.here')),
      AC.limited() ? null : button(t('fix.rename'), { variant: 'secondary', size: 'sm', key: 'd-fix-rename', onClick: function () { A.forms.rename = { id: j.id, name: j.name, err: null }; goTo('[data-form="rename"]'); } }),
      button(t('rt.change'), { variant: 'secondary', size: 'sm', key: 'd-fix-retarget', onClick: function () {
        A.forms.retarget = { id: j.id, tgt: SC.fromTarget(j.target, j.destination), err: null }; A.forms.rewave = null; A.forms.jset = null; goTo('[data-form="retarget"]');
      } }));
  }
  function yesNo(v) { return v ? t('common.yes') : t('common.no'); }
  function settingsCard(it) {
    var j = it.job;
    var path = { auto: 'path.auto', direct: 'path.direct', relay: 'path.relay' }[j.path] || 'path.auto';
    // Not once the cutover has started (the manager refuses it then, also
    // while the last copy before it runs).
    var open = j.state !== 'done' && j.state !== 'cutover' && !j.then_cutover && AC.canAct();
    // While the settings are being changed the form stands in place of
    // the lists: a setting is on the card once, not read above and asked
    // below.
    if (open && A.forms.jset && A.forms.jset.id === j.id) {
      return el('div', { class: 'card card-settings', 'data-settings': 'edit' }, el('h2', { class: 'card-title' }, t('detail.settings')), settingsForm(it, A.forms.jset));
    }
    return el('div', { class: 'card card-settings', 'data-settings': 'read' }, el('h2', { class: 'card-title' }, t('detail.settings')), U.dl([
      [t('setup.name'), nameField(it, open)],
      [t('setup.dest'), el('span', { 'data-dest-now': j.destination, 'data-into': intoPool(j) ? '1' : null }, whereLabel(j))],
      intoPool(j) ? [t('tg.madeOn'), el('span', { class: 'muted' }, destLabel(j.destination))] : null,
      hasCap('waves') ? [t('wv.field'), j.wave ? el('a', { href: '#/waves/' + enc(j.wave), 'data-wave-now': j.wave }, j.wave) : el('span', { class: 'muted', 'data-wave-now': '' }, t('wv.none'))] : null,
      GP.jobRow(j),
      [t('setup.schedule'), C.intervalText(j.interval_min)],
      j.state !== 'done' && j.interval_min > 0 && !C.isZeroTime(j.next_sync) ? [t('detail.nextCopy'), C.when(j.next_sync, Date.now())] : null,
      [t('setup.after'), el('span', { class: 'set-after' }, icon(AFTER_ICON[C.sourceAfter(j)]), t('after.' + C.sourceAfter(j)))],
      // Who set the machine up, and when (the job keeps both).
      j.created && !C.isZeroTime(j.created) ? [t('detail.setUp'), el('span', { 'data-set-up-by': j.account || 'admin', title: j.created }, t('detail.setUpBy', { when: planTime(Date.parse(j.created)), who: j.account || t('hk.au.admin') }))] : null
    ]), fold('set-' + it.id, t('detail.moreSettings'), U.dl([
      [t('setup.freeze'), yesNo(j.freeze)],
      [t('setup.start'), it.manual ? t('detail.manualStart') : yesNo(j.start_destination)],
      C.hasAgent(it.src) ? [t('setup.removeAgent'), yesNo(!j.keep_agent)] : null,
      [t('setup.keepMac'), yesNo(j.keep_mac)],
      it.manual ? null : [t('setup.virtio'), (j.params || {}).virtio === 'off' ? t('detail.virtioOff') : t('detail.virtioOn')],
      it.manual ? null : [t('setup.display'), el('span', { 'data-display': displayMode(j) }, t('display.' + displayMode(j)))],
      isNutanix(it.src) ? [t('setup.nutanixPD'), el('span', { 'data-nutanix-pd': nxpdMode(j) }, t('nxpd.mode.' + nxpdMode(j)))] : null,
      srcTPM(it.src) === 'yes' || tpmMode(j) !== 'source' ? [t('setup.tpm'), el('span', { 'data-tpm': tpmMode(j) }, tpmLabel(tpmMode(j), it.src))] : null,
      [t('setup.disks'), el('span', { 'data-disks-left': (j.disks_left || []).length }, (j.disks || []).length ? j.disks.join(', ') : t('setup.disksAll'),
        (j.disks || []).length && (j.disks_left || []).length ? ' · ' + t('setup.disksLeft', { list: j.disks_left.map(function (d) { return d.name + ' (' + C.size(d.size) + ')'; }).join(', ') }) : '',
        srcStays(it).length ? ' · ' + t('setup.disksLeft', { list: stayList(srcStays(it)) }) : '')],
      (j.cards_left || []).length ? [t('setup.cards'), el('span', { 'data-cards-left': j.cards_left.length }, t('setup.cardsLeft', { list: j.cards_left.map(function (k) { return k.slice(k.indexOf(' ') + 1); }).join(', ') }))] : null,
      j.plain_disks ? [t('setup.raid'), el('ul', { class: 'dl-list', 'data-job-plain': '1' }, (j.plain_changes || []).map(function (c) { return el('li', null, t('setup.plainLine', { set: c.set, from: (c.from || []).join(', '), size: C.size(c.size) })); }))]
        : j.raid_as_is ? [t('setup.raid'), el('span', { 'data-job-plain': '0' }, t('detail.raidAsIs'))] : null,
      (j.params || {}).adapt === 'off' ? [t('setup.asIs'), el('span', { 'data-job-asis': '1' }, t('common.yes'))] : null,
      [t('setup.limit'), j.limit_mbps ? t('setup.limitValue', { n: j.limit_mbps }) : t('setup.limitNone')],
      hasPrio(it.src) ? [t('setup.prio'), el('span', { 'data-copy-priority': prioMode(j) }, t('prio.' + prioMode(j)))] : null,
      [t('setup.path'), t(path)],
      j.no_compress ? [t('detail.compress'), t('common.no')] : null,
      [t('rec.field'), el('span', { 'data-record-now': (j.params || {}).change_record || 'default' }, t('rec.mode.short.' + ((j.params || {}).change_record || 'default')))]
    ]), 'fold-quiet'), j.state !== 'done' ? NT.hookFold('machine', j.id, j.id) : null, open ? retargetBlock(it) : null);
  }
  // settingsForm: what was chosen at the set-up and can still change until
  // the cutover starts. Only what differs is sent; a change holds from the
  // next copy. Nothing here touches the source or the new VM now.
  function openSettings(it) {
    var j = it.job;
    A.forms.jset = { id: j.id, limit_mbps: j.limit_mbps ? String(j.limit_mbps) : '', path: j.path || 'auto', freeze: !!j.freeze, start_destination: !!j.start_destination,
      remove_agent: !j.keep_agent, keep_mac: !!j.keep_mac, virtio: (j.params || {}).virtio !== 'off', after: C.sourceAfter(j), err: null, limErr: null,
      cpus: String((j.spec || {}).cpus || ''), mem_gb: (j.spec || {}).memory_mb ? String(Math.round((j.spec.memory_mb / 1024) * 100) / 100) : '', sizeErr: null,
      record: (j.params || {}).change_record || 'default', nutanix_pd: nxpdMode(j), tpm: tpmMode(j), display: displayMode(j), copy_priority: prioMode(j) };
    A.forms.retarget = null; A.forms.rewave = null; render();
  }
  function settingsForm(it, F) {
    var j = it.job, m = (it.src && it.src.machine) || {}, madeByHand = it.manual && !!j.vm;
    var offered = C.sourceChoices(m);
    if (offered.indexOf(F.after) < 0) F.after = 'keep';
    var canSize = !j.vm && !!j.spec && !it.manual, canRecord = !AC.limited();
    var save = function () {
      var lim = String(F.limit_mbps || '').trim();
      F.limErr = lim && !/^[1-9]\d{0,5}$/.test(lim) ? t('setup.limitError') : null;
      // The size of the new VM, while it is not made.
      var cpus = +String(F.cpus || '').trim(), memMB = Math.round(+String(F.mem_gb || '').trim() * 1024), sp = j.spec || {};
      F.sizeErr = canSize && (!(cpus >= 1 && cpus <= 512 && Math.floor(cpus) === cpus) || !(memMB >= 512)) ? t('jset.sizeError') : null;
      if (F.limErr || F.sizeErr) { render(); return null; }
      var ch = {};
      if (canSize && cpus !== sp.cpus) ch.cpus = cpus;
      if (canSize && Math.ceil(memMB / 512) * 512 !== sp.memory_mb) ch.memory_mb = memMB;
      if (canSize && F.tpm !== tpmMode(j)) ch.tpm = F.tpm;
      if (!it.manual && F.display !== displayMode(j)) ch.display = F.display;
      if ((lim ? +lim : 0) !== (j.limit_mbps || 0)) ch.limit_mbps = lim ? +lim : 0;
      if (hasPrio(it.src) && F.copy_priority !== prioMode(j)) ch.copy_priority = F.copy_priority;
      if (F.path !== (j.path || 'auto')) ch.path = F.path;
      if (canFreeze(m) && F.freeze !== !!j.freeze) ch.freeze = F.freeze;
      if (!it.manual && F.start_destination !== !!j.start_destination) ch.start_destination = F.start_destination;
      if (C.hasAgent(it.src) && F.remove_agent !== !j.keep_agent) ch.keep_agent = !F.remove_agent;
      if (!madeByHand && F.keep_mac !== !!j.keep_mac) ch.keep_mac = F.keep_mac;
      if (isNutanix(it.src) && F.nutanix_pd !== nxpdMode(j)) ch.nutanix_pd = F.nutanix_pd;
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
      U.field(t('setup.limit'), U.input(F, 'limit_mbps', { inputmode: 'numeric', placeholder: t('setup.limitNone'), key: 'js-limit' }), { hint: t('setup.limitHint'), error: F.limErr, optional: true }),
      hasPrio(it.src) ? U.field(t('setup.prio'), U.select(F, 'copy_priority', [['low', t('prio.low')], ['normal', t('prio.normal')]], { key: 'js-prio' }), { hint: t('prio.hint') }) : null,
      U.field(t('setup.path'), U.select(F, 'path', [['auto', t('path.auto')], ['direct', t('path.direct')], ['relay', t('path.relay')]], { key: 'js-path' })),
      canFreeze(m) ? U.checkbox(F, 'freeze', t(m.platform === 'linux' ? 'setup.freeze.linux' : 'setup.freeze'), t(m.platform === 'vmware' ? 'setup.freezeHint.vmware' : 'setup.freezeHint.linux'), { key: 'js-freeze' }) : null,
      it.manual ? null : U.checkbox(F, 'start_destination', t('setup.start'), t('setup.startHint'), { key: 'js-start' }),
      C.hasAgent(it.src) ? U.checkbox(F, 'remove_agent', t('setup.removeAgent'), t('setup.removeAgentHint'), { key: 'js-agent' }) : null,
      U.checkbox(F, 'keep_mac', t('setup.keepMac'), t(madeByHand ? 'jset.macByHand' : 'setup.keepMacHint'), { key: 'js-mac', disabled: madeByHand }),
      it.manual ? null : U.checkbox(F, 'virtio', t('setup.virtio'), t('setup.virtioHint'), { key: 'js-virtio' }),
      it.manual ? null : U.field(t('setup.display'), U.select(F, 'display', ['auto', 'vmware', 'qxl', 'std', 'cirrus'].filter(function (k) { return k !== 'cirrus' || !/uefi/i.test((j.spec || {}).firmware || ''); }).map(function (k) { return [k, t('display.' + k)]; }), { key: 'js-display' }), { hint: t('display.hint') }),
      isNutanix(it.src) ? nxpdField(F, it.src, 'js-nxpd') : null,
      canSize ? el('fieldset', { class: 'fs fs-inner', 'data-jset-size': '1' }, el('legend', { class: 'field-label' }, t('jset.size')),
        el('p', { class: 'field-hint' }, t('jset.sizeHint', { cpus: m.cpus || (j.spec || {}).cpus, mem: C.size(((m.memory_mb || (j.spec || {}).memory_mb) || 0) * 1048576) })),
        U.field(t('jset.cpus'), U.input(F, 'cpus', { inputmode: 'numeric', key: 'js-cpus' })),
        U.field(t('jset.mem'), U.input(F, 'mem_gb', { inputmode: 'decimal', key: 'js-mem' }), { error: F.sizeErr }),
        tpmField(F, it.src, 'js-tpm')) :
        j.vm && !it.manual ? el('p', { class: 'small muted', 'data-jset-size': 'made' }, t('jset.sizeMade')) : null,
      // A list, not the three cards of the set-up: this card is narrow.
      U.field(t('setup.after'), U.select(F, 'after', offered.map(function (k) { return [k, t('after.' + k)]; }), { key: 'js-after', onChange: function () { render(); } }),
        { hint: t(afterHintKey(F.after, m)) }),
      canRecord ? U.field(t('rec.field'), U.select(F, 'record', ['default', 'off', 'checked', 'trusted'].map(function (k) { return [k, t('rec.mode.short.' + k)]; }), { key: 'js-record' })) : null,
      el('p', { class: 'small muted' }, t('jset.fixed')),
      F.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-jset-refusal': '1' }, icon('alert'), F.err) : null,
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
  // Until the cutover starts: where it goes, and its wave, can change. The
  // manager checks it as at creation; its refusal is shown as it said it.
  function retargetBlock(it) {
    var j = it.job, R = A.forms.retarget && A.forms.retarget.id === j.id ? A.forms.retarget : null;
    var W2 = A.forms.rewave && A.forms.rewave.id === j.id ? A.forms.rewave : null;
    if (!R && !W2) {
      return el('div', { class: 'row retarget-row' },
        button(t('rt.change'), { variant: 'secondary', size: 'sm', icon: 'arrow', key: 'd-retarget', onClick: function () { var tg = SC.fromTarget(j.target, j.destination); A.forms.retarget = { id: j.id, tgt: tg, err: null }; A.forms.rewave = null; render(); } }),
        hasCap('waves') ? button(t('rt.wave'), { variant: 'quiet', size: 'sm', icon: 'wave', key: 'd-rewave', onClick: function () { A.forms.rewave = { id: j.id, wave: j.wave || '', err: null }; A.forms.retarget = null; render(); } }) : null,
        button(t('jset.change'), { variant: 'quiet', size: 'sm', key: 'd-jset', onClick: function () { openSettings(it); } }),
        j.passes && j.passes.length ? el('p', { class: 'muted small action-note' }, t('rt.after')) : null);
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
    // have hcimig delete it and make it again with what is chosen here.
    var hasVm = !!(j.vm && j.vm.id), canRemake = hasVm && !it.manual && j.state !== 'syncing', remake = canRemake && !!R.remake;
    return el('div', { class: 'retarget', 'data-form': 'retarget' }, // A machine that goes to a plain destination is not told about SCP pools.
      el('p', { class: 'small muted' }, t(j.passes && j.passes.length ? (intoPool(j) ? 'rt.introCopied' : 'rt.introCopiedPlain') : 'rt.intro')),
      SC.targetPart(R.tgt, { key: 'rt', srcNets: (it.src && it.src.origin && it.src.origin.networks) || [], made: hasVm && !remake ? (j.made || {}) : null }),
      canRemake ? U.checkbox(R, 'remake', t('rt.remake'), t((j.passes || []).length ? 'rt.remakeHintCopied' : 'rt.remakeHint'), { key: 'rt-remake', onChange: function () { render(); } }) : null,
      R.err ? el('p', { class: 'field-error server-text', role: 'alert', 'data-retarget-refusal': '1' }, icon('alert'), R.err) : null,
      el('div', { class: 'row' }, button(t(remake ? 'rt.saveRemake' : 'rt.save'), { variant: remake ? 'danger' : 'primary', size: 'sm', key: 'rt-save', onClick: function () {
        var miss = SC.missing(R.tgt, (it.src && it.src.origin && it.src.origin.networks) || null);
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
      } }), button(t('common.cancel'), { variant: 'quiet', size: 'sm', key: 'rt-cancel', onClick: function () { A.forms.retarget = null; render(); } })));
  }
  // ------------------------------------------------------------ Clean up
  // A finished machine: each thing hcimig created for it and its state.
  var CLEAN_TONE = { removed: 'ok', nothing: 'ok', detached: 'ok', agentless: 'ok', bootimage: 'ok', none: 'ok', vss: 'ok', there: 'warn', kept: 'neutral', removing: 'info',
    partial: 'warn', refused: 'bad', unreachable: 'bad', unknown: 'neutral', 'not-run': 'warn', manual: 'warn', collector: 'info', host: 'info', decrypted: 'warn' };
  // cleanOpen: a clean-up row that still asks something of a person (a
  // state that is not fine, a button, a command to run).
  function cleanOpen(r) { var tone = CLEAN_TONE[r.state] || 'neutral'; return tone === 'warn' || tone === 'bad' || !!r.can || !!r.command; }
  function cleanRowsOf(it) { return C.cleanupRows(it, it.src && it.src.via ? viaIsHyperv(it.src.via) : false); }
  function cleanLeft(it) { return it.job && it.job.state === 'done' ? cleanRowsOf(it).filter(cleanOpen).length : 0; }
  // What is left for a person stays open as cards; what is cleaned up, or
  // was never there, is one quiet line that opens (a record, not a notice).
  function cleanupSection(it) {
    var rows = cleanRowsOf(it), open = rows.filter(cleanOpen), fine = rows.filter(function (r) { return !cleanOpen(r); });
    var extra = HC.hcisrc.cleanRow(A.S, it);
    var names = fine.map(function (r) { return t('clean.' + r.id); }).join(', ');
    return U.section(t('clean.title'), [el('p', { class: 'section-intro', 'data-clean-left': String(open.length) }, open.length ? tn('clean.left', open.length, { n: open.length }) : t('clean.allFine')),
      open.length || extra ? el('ul', { class: 'cleanup-list' }, open.map(function (r) { return cleanupRow(it, r); }), extra) : null,
      fine.length ? fold('clean-fine-' + it.id, t('clean.fine', { names: names }), [el('ul', { class: 'cleanup-list' }, fine.map(function (r) { return cleanupRow(it, r); }))], 'fold-quiet', 'check') : null], { cls: 'sec-cleanup' });
  }
  function pathList(items, cls) {
    return items && items.length ? el('ul', { class: 'cleanup-paths' + (cls ? ' ' + cls : '') }, items.map(function (p) { return el('li', { class: 'server-text' }, p); })) : null;
  }
  function cleanupRow(it, r) {
    var src = it.src ? it.src.name : it.name, vars = { src: src, name: r.name || '' };
    var res = r.removal && r.removal.result, g = r.guest;
    var extra = [];
    if (r.id === 'agent') {
      if (res && (res.program === 'after-exit' || res.program === 'at-restart')) extra.push(el('p', { class: 'small' }, t('clean.program.' + res.program, vars)));
      if (r.state === 'partial') extra.push(pathList(res && res.left));
      if (r.state === 'refused' && (r.removal.detail || (res && res.detail))) extra.push(el('p', { class: 'small server-text' }, C.managerText(r.removal.detail || res.detail)));
      if (res && res.shutdown === 'requested') extra.push(el('p', { class: 'small muted' }, t(res.then === 'disconnect' ? 'clean.netoff' : 'clean.shutdown')));
      if (r.command) extra.push(U.copyBox(r.command, { label: t('clean.command', vars) }));
      if (r.can) extra.push(el('div', { class: 'row' }, button(t('act.removeAgent'), { variant: 'secondary', size: 'sm', key: 'clean-remove-' + it.id, onClick: function () { return perform(it, { id: 'remove-agent' }); } })));
    }
    if (r.id === 'guest' && g) {
      if (r.state === 'removed') extra.push(pathList(g.removed));
      if (r.state === 'partial') extra.push(pathList((g.refused || []).concat(g.skipped || [])));
    }
    if (r.left) {
      vars = { src: src, name: r.left.names, at: planTime(r.left.next) };
      extra.push(el('p', { class: 'small server-text' }, C.managerText(r.left.why)), el('div', { class: 'row' },
        button(t('act.tidySource'), { variant: 'secondary', size: 'sm', key: 'clean-tidy-' + it.id, onClick: function () { return perform(it, { id: 'tidy-source' }); } }),
        it.src && it.src.online ? null : button(t('act.tidyGone'), { variant: 'quiet', size: 'sm', key: 'clean-tidy-gone-' + it.id, onClick: function () { return perform(it, { id: 'tidy-gone' }); } })));
    }
    if (r.id === 'via') extra.push(el('div', { class: 'row' }, U.linkButton(t('clean.via.link'), r.state === 'host' ? '#/add/hyperv' : '#/add/vmware', { variant: 'secondary', size: 'sm' })));
    return el('li', { class: 'cleanup-row', 'data-cleanup': r.id, 'data-state': r.state },
      el('div', { class: 'cleanup-head' }, el('span', { class: 'cleanup-what' }, t('clean.' + r.id)), U.badge(CLEAN_TONE[r.state] || 'neutral', t('clean.state.' + r.state))),
      el('p', { class: 'small muted' }, t('clean.' + r.id + '.' + r.state, vars)), extra);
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
  // shortLine: what the cutover will copy (only what changed, or the whole
  // disk), as a quiet fact. It belongs with the copies, not in the
  // next-step panel: there it read as if it were about the step at hand.
  function shortLine(r) {
    var sc = r && r.short_cutover;
    if (!sc) return null;
    if (sc.missed > 0) return null; // said loudly above (record_wrong)
    var text = sc.short ? t(sc.record === 'checked' ? 'sc.shortChecked' : 'sc.short') : t('sc.long');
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
    return el('p', o, icon('clock'), el('span', null, t(fc.compare_at ? 'cc.compareAt' : 'cc.copyAt', { at: planTime(at) })));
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
    if (!f || !f.dead || j.state === 'done' || j.state === 'cutover') return null;
    var can = j.state === 'synced' || j.state === 'failed';
    // doubt: it answers, and is known to leave writes out after this.
    var kind = f.doubt && HC.hasText('trk.doubt.' + f.doubt) ? f.doubt : '';
    var c = U.callout('warn', t(f.doubt ? 'trk.doubt.title' : 'trk.title'), [
      kind ? el('p', { 'data-tracking-doubt': kind }, t('trk.doubt.' + kind)) : null,
      el('p', null, t(kind === 'host' ? 'trk.meansHost' : 'trk.means')),
      can ? el('p', { class: 'small muted' }, t('trk.cost')) : null],
      { icon: 'clock', cls: (small ? 'callout-sm ' : '') + 'tracking-dead',
        actions: can ? [U.button(t('trk.do'), { variant: 'secondary', size: 'sm', key: 'trk-' + (small ? 'cut-' : '') + j.id,
          onClick: function () { if (dlg && dlg.close) dlg.close(); return perform(it, { id: 'reset-tracking' }); } })] : null });
    c.setAttribute('data-tracking-dead', String(f.count || 1));
    return c;
  }
  function recKindName(k) { return HC.hasText('rec.kind.' + k) ? t('rec.kind.' + k) : k || ''; }
  // heardLine: a copy whose progress stood still for a minute (round 11 O):
  // when the source was last heard, and whether its session ended (the
  // manager then ends the pass and starts it again by itself).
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
  function heardLine(j) {
    var h = j && j.heard;
    if (!h || (j.state !== 'syncing' && j.state !== 'cutover')) return null;
    var when = h.source_at && !C.isZeroTime(h.source_at) ? C.ago(h.source_at, Date.now()) : '';
    if (h.freeing) return el('p', { class: 'plan-note', 'data-heard': 'freeing' }, icon('clock'), el('span', null, t('heard.freeing')));
    var txt = h.session_over ? t('heard.over') : when ? t('heard.still', { ago: when }) : t('heard.stillNever');
    return el('p', { class: 'plan-note' + (h.session_over ? ' tone-bad' : ' tone-warn'), 'data-heard': h.session_over ? 'over' : 'still' }, icon(h.session_over ? 'alert' : 'clock'), el('span', null, txt,
      h.session_over && when ? ' ' + t('heard.lastAt', { ago: when }) : '',
      h.session_over && h.session_error ? [' ', el('span', { class: 'server-text' }, C.managerText(h.session_error))] : null));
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
      u.detail ? el('p', { class: 'small server-text' }, (at = /could not be read \((.+?)\): /.exec(u.detail)) ? t('unr.where', { where: at[1] }) : C.managerText(u.detail)) : null,
      el('p', { class: 'small' }, t(u.accepted ? 'unr.accepted' : 'unr.refused', { when: u.accepted_at ? C.when(u.accepted_at, Date.now()) : '' })),
      choice], { icon: 'alert', cls: (small ? 'callout-sm ' : '') + 'unreadable-job',
      actions: holder ? null : [U.button(t(u.accepted ? 'unr.undo' : 'unr.zeros'), {
        variant: 'secondary', size: 'sm', key: 'unr-' + j.id,
        onClick: function () { return acceptUnreadable(j, !u.accepted); } })] });
    c.setAttribute('data-unreadable-job', u.accepted ? 'accepted' : 'refused');
    return c;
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
    var sl = [recordWrongQuiet(it.job), it.job.record_wrong ? null : shortLine(rowOf(it.id)), sourceLeftLine(it.job)];
    // Before the first copy there is nothing to say about the next one.
    if (!ps.length) return U.section(t('copies.title'), [el('p', { class: 'quiet-line' }, t('copies.none')), sl[0]]);
    var chartPasses = ps.slice(0, 16).reverse();
    var max = Math.max.apply(null, chartPasses.map(function (p) { return p.changed || 0; }).concat([1]));
    var chart = el('div', { class: 'chart', 'aria-hidden': 'true' }, chartPasses.map(function (p) {
      var b = el('span', { class: 'chart-bar' + (p.final ? ' is-final' : '') + (!p.ok && p.error ? ' is-bad' : '') + (!p.ok && !p.error ? ' is-running' : ''), title: C.when(p.start, Date.now()) + ' · ' + C.size(p.changed) });
      b.style.setProperty('height', Math.max(4, Math.round((p.changed || 0) * 100 / max)) + '%');
      return b;
    }));
    var firstOk = (it.job.passes || []).filter(function (p) { return p.ok && !p.final; })[0];
    var rows = ps.map(function (p) {
      var res = p.ok ? t('copies.ok') : p.paused ? t('copies.paused') : p.stopped ? t('copies.stopped') : p.error ? C.managerText(p.error) : t('copies.running');
      return el('tr', { class: !p.ok && p.error && !p.stopped ? 'is-bad' : '' },
        el('td', { class: 'nowrap' }, C.when(p.start, Date.now())),
        el('td', null, p.rehash ? el('span', { 'data-pass-verify': '1' }, (p.final ? t('copies.final') : t('copies.verify'))) : p.final ? t('copies.final') : p === firstOk || (!firstOk && !p.ok && p === (it.job.passes || [])[0]) ? t('copies.first') : t('copies.copy')),
        el('td', { class: p.ok ? 'ok-text' : p.stopped ? 'muted' : p.error ? 'bad-text server-text' : '' }, res, p.unchanged ? el('div', { class: 'small muted' }, t('copies.unchanged')) : p.not_read ? el('div', { class: 'small muted' }, t(p.checked ? 'copies.writtenChecked' : 'copies.writtenOnly', { written: C.size(p.written_read || p.written || 0), checked: C.size(p.checked || 0), skipped: C.size(p.not_read) })) : null, p.not_read && p.whole_disks ? el('div', { class: 'small muted' }, t('copies.wholeDisks', { n: p.whole_disks, size: C.size(p.whole || 0) })) : null, p.read_errors ? el('div', { class: 'small bad-text' }, t('copies.readErrors', { n: p.read_errors })) : null,
          p.written_during > 0 ? el('div', { class: 'small muted', 'data-written-during': String(p.written_during) }, t('copies.writtenDuring', { size: C.size(p.written_during) })) : null,
          p.unused > 0 ? el('div', { class: 'small muted', 'data-unused': String(p.unused) }, t('copies.unused', { unused: C.size(p.unused), read: C.size(p.unused_read || 0) })) : null,
          p.fs_free > 0 ? el('div', { class: 'small muted', 'data-fs-free': String(p.fs_free) }, t('copies.fsFree', { size: C.size(p.fs_free) })) : null),
        el('td', { class: 'num' }, p.ok || p.error ? C.size(p.changed) : '—'),
        el('td', { class: 'num' }, p.ok || p.error ? C.size(p.wire) : '—'),
        el('td', { class: 'num' }, p.seconds ? C.duration(p.seconds) : '—'));
    });
    return U.section(t('copies.title'), [
      el('p', { class: 'section-intro' }, t('copies.intro')), sl, chart,
      el('div', { class: 'table-wrap', tabindex: '0', role: 'region', 'aria-label': t('copies.title') }, el('table', { class: 'table table-compact' },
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
      !it.manual ? [t('vm.iso'), p.iso || p.image_name || t('vm.isoAuto')] : null,
      j.vm ? [t('vm.onPlatform'), j.vm.name + (j.vm.id ? ' (' + j.vm.id + ')' : '')] : null,
      toolsRow(j),
      oldToolsRow(j),
      vmAddrsRow(j),
      (j.carried || []).length ? [t('vm.carried'), j.carried.join('; ')] : null,
      j.final_id ? [t('vm.finalId'), el('span', { class: 'small', 'data-final-id': j.final_id }, el('span', { class: 'mono' }, j.final_id), el('span', { class: 'muted' }, ' ' + t('vm.finalIdHint')))] : null,
      j.vm && !it.manual && j.state === 'done' ? [t('vm.power'), powerCell(it)] : null,
      rcv ? [t('vm.receiver'), el('span', null, rcv.name, ' ', U.badge(rcv.online ? 'ok' : 'bad', rcv.online ? t('common.online') : t('common.offline')), (rcv.ips || []).length ? ' ' + rcv.ips.join(', ') : '')] : null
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
  var GATES = [['host', /^host (.*)$/], ['cluster', /^cluster (.*)$/], ['store', /^datastore (.*)$/], ['site', /^the site of (.*)$/], ['all', /^this manager/], ['create', /^the creation of new VMs on (.*)$/], ['cut', /^the cutover of (.*)$/]];
  function waitsFor(j, it) {
    var s = j.queue_for || 'host ' + (((it && it.src && it.src.machine) || {}).host || ''), hit = null;
    GATES.some(function (g) { var m = g[1].exec(s); if (m) hit = { kind: g[0], what: t('qw.' + g[0], { name: m[1] || '' }).trim() }; return !!m; });
    if (!hit) hit = { kind: '', what: s };
    hit.of = hit.kind === 'create' || hit.kind === 'cut' ? '' : j.queued_behind || '';
    return hit;
  }
  function inLineNote(j, it) { var q = waitsFor(j, it); return t(q.of ? 'story.queuedNote' : 'story.queuedNoteFor', { name: q.of, what: q.what }); }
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
    return el('p', { class: 'plan-note', 'data-no-tools': k }, icon('info'), el('span', null, t('notools.' + k) + ' ' + t(scpPlaced(it.job) ? 'notools.doScp' : 'notools.do')));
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
    var asOf = x.data_as_of && !C.isZeroTime(x.data_as_of) ? t('test.asOf', { when: C.when(x.data_as_of, Date.now()) }) : '';
    var end = AC.canAct() && !busy ? button(t('act.testEnd'), { variant: 'secondary', size: 'sm', key: 'test-end-' + j.id, disabled: isOffline(),
      onClick: function () { return perform(it, { id: 'test-end' }); } }) : null;
    return el('div', { class: 'older-image' + (bad ? ' tone-warn' : ''), 'data-test-vm': x.state },
      el('p', { class: 'small' }, el('strong', null, t('test.line', { vm: vm })), ' ', t('test.state.' + x.state), asOf ? ' ' + asOf : '',
        x.detail && (bad || x.state === 'booting') ? el('span', { class: 'server-text' }, ' ' + C.managerText(x.detail)) : null),
      end ? el('div', { class: 'row' }, end) : null);
  }
  // hasIso: the page offers the hand-made VM's boot image already.
  function olderImageNote(it, hasIso) {
    var j = it.job, v = olderImage(it);
    if (!v || !j || j.state === 'done') return null;
    var copied = (j.passes || []).length > 0;
    var can = !it.manual && !it.stage.busy && (j.state === 'provisioned' || j.state === 'ready' || j.state === 'synced' || j.state === 'failed');
    var act = can ? button(t('older.act'), { variant: 'secondary', size: 'sm', key: 'reimage-' + j.id, disabled: isOffline(), onClick: function () {
      return U.dialog({ title: t('older.confirm.title', { name: it.name }), confirm: t('older.act'),
        lines: [t('older.confirm.l1'), t(copied ? 'older.confirm.copy' : 'older.confirm.none')] }).then(function (ok) {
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
    if (s.power === 'stopped' && s.can_start) out.appendChild(button(t('vm.start'), { variant: 'secondary', size: 'sm', key: 'vm-start-' + j.id, disabled: isOffline(), onClick: function () {
      return U.dialog({ title: t('vm.start.title', { name: j.vm.name }), lines: [t('vm.start.l1'), t('vm.start.l2')], confirm: t('vm.start') }).then(function (ok) {
        if (!ok) return;
        return api('/api/jobs/' + enc(j.id) + '/start-vm', { method: 'POST' }).then(function () { U.toast(t('vm.started', { name: j.vm.name }), 'ok'); delete all[j.id]; return load(); },
          function (e) { failToast(e, 'err.action'); delete all[j.id]; render(); });
      });
    } }));
    out.appendChild(button(t('vm.powerAgain'), { variant: 'quiet', size: 'sm', icon: 'refresh', key: 'vm-power-' + j.id, disabled: !!s.loading || isOffline(), onClick: function () { ask(); render(); } }));
    return out;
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
      t(u.error ? 'agent.updateFailed' : 'agent.updating', { from: u.from || '?', to: u.to, n: u.tries || 1, when: C.when(u.at, Date.now()) }),
      u.error ? [' ', el('span', { class: 'server-text' }, C.plainText(u.error))] : null);
  }
  // agentWaits: its update would end the record of writes the copies go by
  // (agentupdate.go), so it is made later, or when a person orders it.
  function agentWaits(u, it) {
    return el('span', { class: 'small muted agent-updating', 'data-agent-updating': 'waits' }, t('agent.updateWaits', { to: u.to }), ' ',
      it && it.job ? button(t('agent.now.do'), { variant: 'quiet', size: 'sm', key: 'agent-now-' + it.job.id, disabled: isOffline(), onClick: function () { return perform(it, { id: 'update-agent' }); } }) : null);
  }
  // agentOlder: an agent older than the manager (pass.agent-older). Copies
  // run on it; a quiet line says whether it catches up by itself.
  function agentOlder(n) {
    if (!n.version || n.kind === 'collector' || n.kind === 'hyperv' || !buildOf() || !C.versionOlder(n.version, buildOf())) return null;
    var auto = ((A.S && A.S.options) || {}).agent_auto_update !== false;
    return el('span', { class: 'small muted agent-updating', 'data-agent-older': n.version },
      t(n.service && auto ? 'agent.olderAuto' : 'agent.olderManual', { manager: buildOf() }));
  }
  function sourceSection(it) {
    var n = it.src;
    if (!n) return null;
    var m = n.machine || {};
    return U.section(t('src.title'), U.dl([
      [t('src.name'), n.name],
      [t('src.os'), [m.os, m.kernel].filter(Boolean).join(' · ')],
      [t('src.kind'), el('span', null, t(m.boot_image ? 'platform.image' : PLATFORM_LABEL[m.platform] || 'platform.other'), ' ', untestedBadge(m.platform))],
      [t('vm.size'), t('vm.sizeValue', { cpus: m.cpus || '?', mem: C.size((m.memory_mb || 0) * 1048576), fw: String(m.firmware || '').toUpperCase() })],
      [t('vm.disks'), el('ul', { class: 'dl-list' }, (m.disks || []).map(function (d) { return el('li', null, d.name + ' · ' + C.size(d.size) + (d.boot ? ' · ' + t('src.boot') : '')); }))],
      [t('vm.nics'), el('ul', { class: 'dl-list' }, (m.nics || []).map(function (x) { return el('li', null, [x.name, x.mac, (x.addrs || []).join(', ')].filter(Boolean).join(' · ')); }))],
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
    if (!lines.length && T && T.events) lines = T.events.filter(function (e) { return e.step === 'preflight' && e.msg; }).map(function (e) { return String(e.msg).replace(/^preflight: /, ''); });
    if (!lines.length) return null;
    var clean = lines.length === 1 && /no problems found/i.test(lines[0]);
    return U.section(t('pre.title'), [el('p', { class: 'section-intro' }, t('pre.intro')),
      clean ? el('p', { class: 'quiet-line' }, icon('check'), C.managerText(lines[0])) : el('ul', { class: 'notes' }, lines.map(function (l) { return el('li', { class: 'server-text' }, C.managerText(l)); }))]);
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
    var body = HC.trail.render({ job: j, events: T.events || [], loading: T.events === null, active: it.stage.busy, ui: ui, level: T.level, more: T.more, fallback: j.log || [],
      onLevel: function (v) { T.level = v; T.events = null; fetchTrail(it.id, T, trailSig(j, v)); render(); },
      rerender: function () { render(); } });
    return U.section(t('trail.title'), [el('p', { class: 'section-intro' }, t('trail.intro')), problem, body],
      { cls: 'sec-trail', aside: el('div', { class: 'row tl-actions' }, copy, downloadLink(it, 'secondary', 'sm', 'tl-dl-')) });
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
  // A VM read from a Nutanix cluster: it tracks changes through a
  // protection domain (job param nutanix_pd: auto, the default when unset;
  // existing; off).
  function isNutanix(n) { return !!n && (((n.machine || {}).platform || n.platform) === 'nutanix'); }
  // hcimig reads it from within a running machine (its own agent, or the
  // Hyper-V host's), so the copy's priority there is a choice (job param
  // copy_priority: low, the default when unset; normal).
  function hasPrio(n) { var m = (n && n.machine) || {}; return !m.boot_image && ['linux', 'windows', 'hyperv'].indexOf(m.platform) >= 0 && feat('settings.copy-priority'); }
  function prioMode(j) { return ((j && j.params) || {}).copy_priority === 'normal' ? 'normal' : 'low'; }
  function nxpdMode(j) { var v = ((j && j.params) || {}).nutanix_pd; return v === 'existing' || v === 'off' ? v : 'auto'; }
  // nxpdHint: what the chosen value does for this VM; when the inventory
  // already knows the protection domain it is in, says so by name.
  function nxpdHint(n, mode) {
    var pd = ((n && n.machine) || {}).protection_domain;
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
        { hint: srcTPM(n) === 'yes' || F.tpm === 'on' ? t('tpm.hint') : null }));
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
        start_destination: true, keep_mac: false, path: 'auto', limit_mbps: '', disks: {}, advanced: false, errors: {}, plain: true };
    }
    // Software RAID the reader can turn into plain disks (m.plain): on by
    // default, and the disks to choose from are then the plan's.
    var plan = m.plain && (m.plain.changes || []).length ? m.plain : null;
    // "Leave the copied system as it is": offered for every destination
    // (owner, 2026-12-06), off by default; a destination that turns out to
    // be a physical machine is left as it is by the manager without it.
    // RAID sets are then copied as they are too, since nothing in the
    // system is changed to find plain disks.
    var asIs = !!f.as_is;
    if (asIs && f.plain) { f.plain = false; f._plainBeforeAsIs = true; }
    else if (!asIs && f._plainBeforeAsIs) { f.plain = true; f._plainBeforeAsIs = false; }
    var formDisks = plan && f.plain ? plan.disks || [] : m.disks || [];
    if (f._disksOf !== (plan && f.plain ? 'plain' : 'as-is') || !Object.keys(f.disks).length) {
      f._disksOf = plan && f.plain ? 'plain' : 'as-is'; f.disks = {};
      formDisks.forEach(function (d) { f.disks[d.name] = true; });
    }
    // The cards the new VM gets one for: those the source works with
    // (left_out says why a card is not one of them), unless changed here.
    var nics = m.nics || [], cardKey = function (x) { return String(x.mac || '').toLowerCase() + ' ' + x.name; };
    if (!f.cards || f._cardsOf !== nics.map(cardKey).join()) {
      f._cardsOf = nics.map(cardKey).join(); f.cards = {};
      nics.forEach(function (x) { f.cards[cardKey(x)] = !x.left_out; });
    }
    var dests2 = myDests();
    var destOpts = dests2.map(function (d) { return [d.name, d.driver === 'manual' ? t('dest.manualOption') : t('dest.hciOption', { name: d.name })]; });
    var chosen = dests2.filter(function (d) { return d.name === f.destination; })[0];
    var conn = chosen && chosen.params && chosen.params.connection ? (A.S.connections || []).filter(function (c) { return c.name === chosen.params.connection; })[0] : null;
    var rerender = function () { render(); };
    var form = el('form', { class: 'form card', 'data-form': 'setup', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } });
    var srcBox = el('div', { class: 'source-summary' },
      el('h2', { class: 'card-title' }, t('setup.source')),
      U.dl([[t('src.os'), m.os], [t('vm.size'), t('vm.sizeValue', { cpus: m.cpus || '?', mem: C.size((m.memory_mb || 0) * 1048576), fw: String(m.firmware || '').toUpperCase() })],
        [t('vm.disks'), el('ul', { class: 'dl-list' }, (m.disks || []).map(function (d) { return el('li', null, d.name + ' · ' + C.size(d.size) + (d.boot ? ' · ' + t('src.boot') : '')); }))],
        [t('src.status'), sourceStatus(n)]]),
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
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.where')),
      SC.targetPart(f.tgt, { key: 'setup-tg', titled: true, rules: !!rulesNow, srcNets: (n.origin && n.origin.networks) || [], dests: dests2, dry: function () { return setupDry(n, f); },
        onChange: function () { f.tgtTouched = true; var was = f.destination; if (f.tgt.mode === 'dest') f.destination = f.tgt.destination; if (was !== f.destination || f.tgt.mode !== f.lastMode) { f.lastMode = f.tgt.mode; rerender(); } } }),
      chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' ? el('p', { class: 'field-hint' }, t('setup.destManualHint')) : null,
      hasCap('waves') ? WV.pickField(f, { key: 'setup-wave', none: true, onChange: function () { f.dryKey = null; render(); } }) : null,
      f.tgtErr ? el('p', { class: 'field-error server-text', role: 'alert', 'data-tg-refusal': '1' }, icon('alert'), f.tgtErr) : null,
      dests2.some(function (d) { return d.driver !== 'manual'; }) ? null : U.callout('info', t('setup.noHci.title'), el('p', null, t('setup.noHci.text')), { actions: [U.linkButton(t('empty.s1.link'), '#/destinations/new', { variant: 'secondary', size: 'sm' })] }),
      conn && !conn.unlocked ? U.callout('warn', t('locked.hci.title', { name: conn.name }), el('p', null, t('setup.destLocked')), { icon: 'lock', actions: [U.linkButton(t('locked.action'), '#/destinations', { variant: 'secondary', size: 'sm' })] }) : null,
      U.field(t('setup.name'), U.input(f, 'name', { placeholder: f.auto_name, key: 'setup-name' }), { hint: t('setup.nameHint', { name: f.auto_name }), optional: true })));
    // Only for a machine that has such sets: nothing here for any other.
    if (plan) form.appendChild(el('fieldset', { class: 'fs', 'data-plain': f.plain ? 'on' : 'off' }, el('legend', { class: 'fs-legend' }, t('setup.raid')),
      U.checkbox(f, 'plain', t('setup.plain', { what: t('setup.plainCount', { sets: plan.changes.length, from: (m.disks || []).length, to: (plan.disks || []).length }) }), t(asIs ? 'setup.plainHintAsIs' : 'setup.plainHint'), { key: 'setup-plain', onChange: rerender, disabled: asIs }),
      fold('setup-plain', t('setup.plainWhat'), el('ul', { class: 'dl-list', 'data-plain-lines': '1' },
        plan.changes.map(function (c) { return el('li', null, t(f.plain ? 'setup.plainLine' : 'setup.plainLineAsIs', { set: c.set, from: (c.from || []).join(', '), size: C.size(c.size) })); }),
        f.plain && (plan.dropped || []).length ? el('li', null, t('setup.plainDropped', { disks: plan.dropped.join(', ') })) : null,
        f.plain ? (plan.disks || []).filter(function (d) { return (d.blank || []).length; }).map(function (d) { return el('li', { 'data-plain-blank': d.name }, t('setup.plainBlank', { disk: d.name, parts: d.blank.map(function (b) { return b.name; }).join(', ') })); }) : null,
        (plan.kept || []).map(function (k) { return el('li', null, t('setup.plainKept', { set: k.set }), ' ', el('span', { class: 'server-text' }, k.why)); })), 'fold-quiet')));
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.when')),
      U.field(t('setup.schedule'), U.select(f, 'interval_min', C.INTERVALS.map(function (x) { return [String(x), C.intervalText(x)]; }), { key: 'setup-int' }), { hint: t('setup.scheduleHint') })));
    form.appendChild(el('fieldset', { class: 'fs' }, el('legend', { class: 'fs-legend' }, t('setup.cutover')),
      el('p', { class: 'fs-intro' }, t('setup.cutoverIntro')),
      // Offered only where it does something: a Linux agent freezes its
      // filesystems, a VMware VM gets a quiesced snapshot.
      canFreeze(m) ? U.checkbox(f, 'freeze', t(m.platform === 'linux' ? 'setup.freeze.linux' : 'setup.freeze'), t(m.platform === 'vmware' ? 'setup.freezeHint.vmware' : 'setup.freezeHint.linux')) : null,
      chosen && chosen.driver === 'manual' ? null : U.checkbox(f, 'start_destination', t('setup.start'), t('setup.startHint')),
      C.hasAgent(n) ? U.checkbox(f, 'remove_agent', t('setup.removeAgent'), t('setup.removeAgentHint')) : null,
      // The source is a production machine: nothing is done to it unless a
      // person chooses it. Never preselected to anything that changes it.
      el('fieldset', { class: 'fs fs-inner', 'data-source-after': f.source_after }, el('legend', { class: 'field-label' }, t('setup.after')),
        el('p', { class: 'field-hint' }, t('setup.afterIntro')),
        // In a wave, and nothing chosen here: the wave's choice, which then
        // follows the wave. Choosing here sets it for this machine only.
        afterWave ? el('p', { class: 'small', 'data-after-from-wave': afterWave.name }, icon('wave'), ' ', t('setup.afterWave', { wave: afterWave.name })) : null,
        sourceAfterRadios(f, 'source_after', m, function () { f._afterOwn = true; render(); }),
        fold('setup-after', t('after.more'), afterDetails(m), 'fold-quiet'))));
    var adv = el('div', { class: 'advanced', id: 'setup-adv', hidden: !f.advanced },
      U.checkbox(f, 'keep_mac', t('setup.keepMac'), t('setup.keepMacHint')),
      chosen && chosen.driver === 'manual' ? null : U.checkbox(f, 'virtio', t('setup.virtio'), t('setup.virtioHint'), { key: 'setup-virtio' }),
      // Automatic unless changed: a protection domain of hcimig's own for
      // a VM in none (removed at the end), nothing for a VM in one.
      isNutanix(n) ? nxpdField(f, n, 'setup-nxpd') : null,
      tpmField(f, n, 'setup-tpm'),
      // Rarely needed, so under More options: a destination that is a
      // physical machine, or a system that may be migrated back. For every
      // destination; on a VM the platform creates the hint adds what that
      // means for its disk.
      el('div', { 'data-as-is': f.as_is ? 'on' : 'off' }, U.checkbox(f, 'as_is', t('setup.asIs'), t(chosen && chosen.driver === 'manual' && f.tgt.mode === 'dest' ? 'setup.asIsHint' : 'setup.asIsHintVm'), { key: 'setup-asis', onChange: rerender })),
      el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('setup.disks')),
        el('p', { class: 'field-hint' }, t('setup.disksHint')),
        formDisks.map(function (d) { return U.checkbox(f.disks, d.name, d.name + ' · ' + C.size(d.size) + (d.boot ? ' · ' + t('src.boot') : '') + (d.plain ? ' · ' + t('setup.plainDisk') : '') + (f.plain && (d.blank || []).length ? ' · ' + t('setup.plainBlankTag') : ''), null); }),
        f.errors.disks ? el('p', { class: 'field-error', role: 'alert' }, icon('alert'), f.errors.disks) : null),
      nics.length > 1 ? el('fieldset', { class: 'fs fs-inner', 'data-setup-cards': String(nics.length) }, el('legend', { class: 'field-label' }, t('setup.cards')),
        el('p', { class: 'field-hint' }, t('setup.cardsHint')),
        nics.map(function (x) { return U.checkbox(f.cards, cardKey(x), [x.name, x.mac].concat(x.addrs || []).filter(Boolean).join(' · '), x.left_out || null); }),
        f.errors.cards ? el('p', { class: 'field-error', role: 'alert' }, icon('alert'), f.errors.cards) : null) : null,
      U.field(t('setup.limit'), U.input(f, 'limit_mbps', { inputmode: 'numeric', placeholder: t('setup.limitNone'), key: 'setup-limit' }), { hint: t('setup.limitHint'), error: f.errors.limit, optional: true }),
      el('fieldset', { class: 'fs fs-inner' }, el('legend', { class: 'field-label' }, t('setup.path')),
        U.radios(f, 'path', [['auto', t('path.auto'), t('path.autoHint')], ['direct', t('path.direct'), t('path.directHint')], ['relay', t('path.relay'), t('path.relayHint')]], { label: t('setup.path') })));
    form.appendChild(el('div', { class: 'fs' },
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.advanced ? 'true' : 'false', 'aria-controls': 'setup-adv', key: 'setup-adv-btn',
        on: { click: function () { f.advanced = !f.advanced; render(); } } }, icon('next', 'disclosure-icon'), t('setup.advanced')), adv));
    var submit = function () {
      f.errors = {};
      var chosenDisks = Object.keys(f.disks).filter(function (k) { return f.disks[k]; });
      var lim = String(f.limit_mbps || '').trim();
      if (lim && !/^\d+$/.test(lim)) f.errors.limit = t('setup.limitError');
      if (!chosenDisks.length) f.errors.disks = t('setup.disksError');
      var cards = nics.map(cardKey).filter(function (k) { return f.cards[k]; });
      if (nics.length > 1 && !cards.length) f.errors.cards = t('setup.cardsError');
      if (f.errors.limit || f.errors.disks || f.errors.cards) { f.advanced = true; render(); return Promise.resolve(); }
      var all = chosenDisks.length === formDisks.length;
      var body = {
        source_node: n.id, name: String(f.name || '').trim() || f.auto_name || defaultVMName(n.name), destination: f.destination, interval_min: +f.interval_min || 0,
        freeze: !!f.freeze && canFreeze(m), source_after: f._afterFromWave ? '' : f.source_after || 'keep', shutdown_source: !f._afterFromWave && f.source_after === 'shutdown', start_destination: !!f.start_destination, keep_mac: !!f.keep_mac, keep_agent: !f.remove_agent,
        path: f.path || 'auto', limit_mbps: lim ? +lim : 0, disks: all ? [] : chosenDisks
      };
      if (nics.some(function (x) { return !!f.cards[cardKey(x)] !== !x.left_out; })) body.cards = cards;
      if (plan && !f.plain) body.raid_as_is = true;
      if (f.virtio === false && !(chosen && chosen.driver === 'manual')) body.params = { virtio: 'off' };
      if (asIs) { body.params = body.params || {}; body.params.adapt = 'off'; if (plan) body.raid_as_is = true; }
      if (f.nutanix_pd && f.nutanix_pd !== 'auto' && isNutanix(n)) { body.params = body.params || {}; body.params.nutanix_pd = f.nutanix_pd; }
      if (f.tpm === 'on' || f.tpm === 'off') { body.params = body.params || {}; body.params.tpm = f.tpm; }
      // An SCP pool: the target says where; the manager's refusal is shown
      // as it said it, before anything is copied.
      if (f.tgt && f.tgt.mode === 'pool') {
        var miss = SC.missing(f.tgt, (n.origin && n.origin.networks) || []);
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
            if (body.params && body.params.nutanix_pd && om.platform !== 'nutanix') { b2.params = Object.assign({}, body.params); delete b2.params.nutanix_pd; }
            return api('/api/jobs', { method: 'POST', body: b2 }).then(function () { ok++; progress(ok + bad.length); }, function (e) { bad.push(o.name + ': ' + ((e && e.message) || e)); progress(ok + bad.length); });
          });
        }, Promise.resolve()).then(function () {
          if (bad.length) U.toast(t('setup.alsoFailed', { ok: ok, bad: bad.length, first: bad[0] }), 'bad');
          else U.toast(more.length ? t(auto ? 'done.setupManyAuto' : 'done.setupMany', { n: ok }) : t(auto ? 'done.setupAuto' : 'done.setup', { name: body.name }), 'ok');
          return load().then(function () { go(more.length ? '#/machines' : '#/machine/' + enc(r.id)); });
        });
      }, function (e) { if ((body.target || body.destination === '' || body.wave) && e && (e.status === 400 || e.status === 403)) { f.tgtErr = e.message; render(); return; } failToast(e, 'err.setup'); });
    };
    // Save and start: on a destination hcimig operates, nothing is left to
    // click between this form and the first copy.
    var canAuto = f.tgt.mode !== 'dest' || (!!chosen && chosen.driver !== 'manual');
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
          return U.checkbox(f.also, o.id, o.name, [om.os, o.size ? C.size(o.size) : '', o.node.via ? t('setup.alsoVia', { name: o.node.via }) : ''].filter(Boolean).join(' · '), { key: 'setup-also-' + o.id, onChange: rerender });
        })),
        match.length > show.length ? el('div', { class: 'add-more' }, el('span', { class: 'muted small' }, t('setup.alsoShowing', { shown: show.length, n: match.length })),
          button(t('vs.more', { n: Math.min(200, match.length - show.length) }), { variant: 'secondary', size: 'sm', key: 'setup-also-more', onClick: function () { f.alsoShown = show.length + 200; render(); } })) : null));
    }
    var nMore = others.filter(function (o) { return f.also[o.id]; }).length;
    form.appendChild(el('div', { class: 'form-actions' },
      // Two buttons say the two ways to save (no tick box that changes what one button does); leaving is a quiet link.
      button(t(canAuto ? 'setup.submitAuto' : 'setup.submit') + (nMore ? ' (' + (nMore + 1) + ')' : ''), { variant: 'primary', size: 'lg', key: 'setup-submit', onClick: function () { f.auto_start = true; return submit(); } }),
      canAuto ? button(t('setup.saveOnly'), { variant: 'secondary', size: 'lg', key: 'setup-save-only', title: t('setup.saveOnlyHint'), onClick: function () { f.auto_start = false; return submit(); } }) : null,
      U.linkButton(t('setup.later'), '#/', { variant: 'quiet', size: 'lg' }),
      canAuto ? el('span', { class: 'muted small' }, t('setup.afterAuto')) : null,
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
      })),
      el('p', { class: 'small muted', 'data-way-note': '1' }, t('add.way.note')));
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
    var appeared = A.lean && watched && !f.freeKnown ? [] : (A.S.nodes || []).filter(function (n) { return n.kind === 'agent' && !f.known[n.id]; });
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
        el('div', { class: 'route-group-cards' }, ROUTES.filter(function (r) { return r[3] === g[0]; }).map(function (r) { return routeCard(r); }))));
    });
    var page = el('div', { class: 'page page-add' + (kind ? ' has-kind' : '') },
      el('div', { class: 'add-head' },
        el('div', { class: 'add-head-text' }, el('h1', { class: 'page-title' }, t('add.title')), kind ? null : el('p', { class: 'page-sub' }, t('add.intro'))),
        addJourney(addStage)),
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
  // The one extra choice on a command panel: "This machine is at another site".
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
      F = A.forms.report = { customer: '', logo: '', loaded: false };
      if (!isOffline()) api('/api/report-settings').then(function (r) { F.customer = r.customer || ''; F.logo = r.logo || ''; F.loaded = true; },
        function () { F.loaded = true; }).then(requestRender);
    }
    var save = function (body, doneKey) {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      F.saving = true; render();
      return api('/api/report-settings', { method: 'POST', body: body }).then(function (r) {
        F.customer = r.customer || ''; F.logo = r.logo || ''; U.toast(t(doneKey), 'ok');
      }, function (e) { failToast(e, 'err.action'); }).then(function () { F.saving = false; render(); });
    };
    var saveName = function () { return save({ customer: F.customer }, 'set.report.saved'); };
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
              : el('p', { class: 'muted small', 'data-report-logo': 'none' }, t('set.report.logoNone')))),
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
  var REC_KINDS = ['vmware', 'hyperv', 'nutanix', 'scp', 'linux', 'windows', 'image'];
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
        })) : null);
    });
    return el('div', { class: 'rec-modes', 'data-rec-modes': String(rows.length) },
      el('h4', { class: 'field-label' }, t('rec.set.title')), el('p', { class: 'small muted' }, t('rec.set.intro')),
      el('ul', { class: 'small muted rec-levels', 'data-rec-levels': '1' }, ['trusted', 'checked', 'off'].map(function (m) { return el('li', null, t('rec.mode.' + m)); })),
      el('ul', { class: 'rec-list' }, rows));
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
      var v = { n: l.n, tried: l.tried, mb: Math.round(l.mb_s), before: Math.round(l.before_mb_s), at: C.ago(l.at, Date.now()), slower: paceSlower(l.slower) };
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
    // Hundreds of hosts: the totals, the hosts held back (the ones a person
    // may want to look at), and every host behind a search.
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
    return el('div', { class: 'host-pace', 'data-host-pace': String(hs.length) }, el('p', { class: 'small field-label' }, t('pace.title')),
      el('p', { class: 'small pace-sum', 'data-pace-sum': '1' }, tn('pace.sum.hosts', hs.length, { n: hs.length }), ' ', parts.join(', '),
        trying ? ' · ' + tn('pace.sum.trying', trying, { n: trying }) : '', held.length ? [' · ', el('span', { class: 'warn-text' }, tn('pace.sum.held', held.length, { n: held.length }))] : null),
      held.length ? el('ul', { class: 'pace-list small', 'data-pace-held': String(held.length) }, held.slice(0, 100).map(row)) : null,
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
  // Settings: five groups. The rail on the left names each group and its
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
      security: [passwordCard(), tlsCard()],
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
      el('div', { class: 'set-card-head' }, tileIcon('users', 'info'), el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: 'ppl-t' }, t('acct.title')), el('p', { class: 'muted small' }, t('acct.cardIntro')))));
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
    }).map(function (c, i) { c.setAttribute('data-manager-notice', (s.notices[i] && s.notices[i].id) || '1'); return c; });
    // The manager's clock and this computer's disagree (a site, 2026-12-09:
    // a manager 7 hours ahead for days, seen by nobody). Which one is wrong
    // the console cannot know; it says so, and what follows the manager's.
    var off = A.clockOff;
    if (off != null && Math.abs(off) >= CLOCK_NOTICE_MS) {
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
      m.unreadable_note ? el('p', { class: 'small' }, el('strong', null, t('unread.says')), ' ', el('span', { class: 'server-text' }, m.unreadable_note)) : null,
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
  // Going back after a cutover: hcimig does none of it (it would change
  // production systems; a person decides), so the page says the steps, in
  // order, for what this cutover did to this source.
  function goBackFold(it) {
    var j = it.job;
    if (!j || j.state !== 'done') return null;
    var after = C.sourceAfter(j), plat = ((it.src || {}).machine || {}).platform || (it.src || {}).platform || (j.origin || {}).platform || '';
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
    return el('div', { class: 'mgr-key', 'data-new-vm-key': String(k.gen) },
      el('p', { class: 'field-label' }, t('mgr.key.title')),
      el('p', { class: 'small' }, t('mgr.key.line', { gen: k.gen, made: planTime(Date.parse(k.created)), renews: planTime(Date.parse(k.renews)) })),
      el('p', { class: 'small muted' }, t('mgr.key.what')),
      res && res.gen === k.gen && (res.destinations || []).length ? el('ul', { class: 'plain-list small', 'data-key-renewed': String(res.gen) }, res.destinations.map(function (d) {
        return el('li', { class: 'plain-row', 'data-key-dest': d.destination }, el('span', { class: 'grow server-text' }, d.destination), el('span', { class: 'muted' }, t('mgr.key.done.' + (d.done === 'uploading' || d.done === 'manual' ? d.done : 'next-vm'))));
      })) : null,
      el('div', { class: 'row' }, button(t('mgr.key.renew'), { variant: 'secondary', size: 'sm', icon: 'key', key: 'key-renew', onClick: renew })));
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
      imgs.length ? fold('mgr-images', tn('mgr.images', imgs.length, { n: imgs.length }), [el('p', { class: 'muted small' }, m.image_delete ? t('mgr.imagesNote') : ''),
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
        U.field(t('wan.address'), U.input(F, 'public_address', { placeholder: 'mgr.example.com:443', key: 'wan-addr' }), { hint: t('wan.addressHint'), error: F.error || null }),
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
  // With WAN on, three things in order, each with its state: the port on
  // this manager, the one firewall rule, a remote machine connecting.
  function wanStatus(W) {
    var r = W.rule, remote = W.remote_nodes || [];
    var step = function (tone, ic, body, key) {
      return el('li', { class: 'wan-step tone-' + tone, 'data-wan-step': key }, el('span', { class: 'wan-step-dot', 'aria-hidden': 'true' }, icon(ic)), el('div', { class: 'wan-step-body' }, body));
    };
    var running = el('p', { 'data-wan-running': W.running ? 'yes' : 'no' }, W.running ? U.badge('ok', t('wan.running')) : U.badge('bad', t('wan.notRunning')),
      ' ', W.running ? t('wan.listening', { listen: W.listen || '' }) : el('span', { class: 'server-text' }, W.error || ''));
    var rule = r && r.external_host ? [el('p', { class: 'wan-step-title' }, t('wan.ruleTitle')),
      el('p', { class: 'wan-rule', 'data-wan-rule': '1' }, el('strong', null, t('wan.rule', { eport: r.external_port, ehost: r.external_host, ihost: r.internal_host, iport: r.internal_port }))),
      el('p', { class: 'small muted' }, t('wan.ruleNote'))] : el('p', { class: 'warn-text' }, t('wan.noAddress'));
    var conn = [el('p', { 'data-wan-connected': W.connected ? 'yes' : 'no' }, W.connected ? U.badge('ok', t('wan.connected')) : U.badge('neutral', t('wan.notYet')),
      ' ', W.connected ? t('wan.lastRemote', { ago: C.ago(W.last_remote, Date.now()) }) : t('wan.notYetText'))];
    if (remote.length) conn.push(el('ul', { class: 'plain-list wan-nodes', 'data-wan-nodes': '1' }, remote.map(function (n) {
      return el('li', { class: 'plain-row' }, el('span', { class: 'row' }, icon('server'), el('strong', null, n.name)), el('span', { class: 'muted small' }, [n.remote, C.ago(n.last_seen, Date.now())].filter(Boolean).join(' · ')),
        U.badge(n.online ? 'ok' : 'neutral', n.online ? t('common.online') : t('common.offline')));
    })));
    return el('ol', { class: 'wan-steps', 'data-wan-status': '1' },
      step(W.running ? 'ok' : 'bad', W.running ? 'check' : 'alert', running, 'port'),
      step(r && r.external_host ? 'info' : 'warn', 'globe', rule, 'rule'),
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

  function secretWarning() { return U.callout('warn', t('secret.title'), el('p', null, t('secret.text')), { icon: 'key' }); }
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
    scp: { form: 'ss', intro: 'ss.intro', another: 'ss.another', childTodo: 'ss.childTodo', listTodo: 'ss.listTodo', listNote: 'ss.listNote', hasSnap: 'vs.hasSnap' },
    hci: { form: 'hs', intro: 'hs.intro', signin: 'hs.signin', another: 'hs.another', addressPh: 'hs.addressPh', userPh: 'hs.userPh', signedIn: 'hs.signedIn', childTodo: 'hs.childTodo', listTodo: 'hs.listTodo', listNote: 'hs.listNote', hasSnap: 'vs.hasSnap' }
  };
  function hsCtx() { return { api: api, load: load, failToast: failToast, isOffline: isOffline, forms: A.forms, sourceById: A.M.sourceById }; }
  function kindOf(c) { return KINDS[c.kind] || KINDS.vsphere; }
  // connTabs: with servers already added, one tab each and a last one to add
  // another, so the page shows one thing at a time instead of a long scroll.
  // Returns the chosen connection (null: the "add" tab) and the tab strip
  // (null when nothing is added yet).
  function connNeedsLook(c) {
    if (c.kind === 'hyperv') { if (!c.online) return true; } else if (!c.unlocked || c.sign_in_refused) return true;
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
      return api('/api/connections', { method: 'POST', body: { kind: kind, url: f.url.trim(), user: f.user.trim(), password: pw } }).then(function (r) {
        sec[pwKey] = ''; f.url = ''; f.user = ''; f.unavailable = ''; f.tab = r.name; signinOK(fk);
        U.toast(t(K.signedIn, { name: r.name }), 'ok');
        // A platform's VMs are read a page at a time by its inventory; the
        // whole list is never fetched here (HCI keeps its short list).
        return load().then(function () { return kind === 'hci' ? browseVMs(r.name) : null; });
      }, function (e) {
        sec[pwKey] = '';
        // This build has no backend for the platform yet: say so calmly.
        if (e && (e.status === 501 || e.code === 'not_available')) { f.unavailable = e.message || ''; render(); return; }
        signinFail(fk, e);
      });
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
    if (tabs.sel) { addStage = !connReady(tabs.sel) ? 2 : FL.inventoryStage(tabs.sel) === 'pick' ? 3 : 4; return el('div', { class: 'stack-lg' }, tabs.node, el('p', { class: 'add-aside-text' }, icon('info'), el('span', null, t('ss.intro'))), untestedNote('scp'), vsConnection(tabs.sel)); }
    return el('div', { class: 'stack-lg', 'data-scp-none': '1' }, tabs.node,
      el('div', { class: 'subcard add-how' }, el('div', { class: 'add-form-head' }, el('span', { class: 'add-form-icon', 'aria-hidden': 'true' }, icon('lock')), el('h3', { class: 'card-title' }, t(cs.length ? 'ss.another' : 'ss.none.title'))),
        el('p', null, t('ss.none.text')),
        el('div', { class: 'row' }, U.linkButton(t('ss.none.go'), '#/destinations/scp', { variant: 'primary', size: 'lg', icon: 'arrow' }))),
      el('p', { class: 'add-aside-text' }, icon('info'), el('span', null, t('ss.intro'))), untestedNote('scp'));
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
  function checkFor(kind, name, r, checking, dest, about) {
    var isDest = !!dest, key = checkKey(name, isDest), s = A.forms.checks || (A.forms.checks = {});
    r = checkLines(name, isDest, r);
    var deep = null;
    // An SCP destination has its deep check when the manager has it (a
    // test VM made through SCP and deleted again).
    if (isDest && (dest.driver !== 'scp' || feat('scp.deep-check'))) deep = function () { return deepDest(dest); };
    else if (kind === 'vsphere') deep = function () { return deepVSphere(name); };
    return HC.check.panel(r, { key: key, kind: kind, about: about || '', checking: !!checking, open: s[key], now: Date.now(), actionsAlways: isDest,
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
        el('p', { class: 'small' }, t(ch.ca ? 'cert.changed.ca' : 'cert.changed.noCa'))],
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
  function vsConnection(c) {
    c = connFull(c);
    var V = A.forms.vms, K = kindOf(c);
    var open = V && V.conn === c.name;
    var added = {};
    (c.sources || []).forEach(function (x) { if (x.running || x.added) added[x.vm] = true; });
    var hv = c.kind === 'hyperv';
    var state = hv ? U.badge(c.online ? 'ok' : 'bad', c.online ? t('common.online') : t('common.offline'))
      : c.unlocked && c.sign_in_refused ? U.badge('warn', t('login.refused'))
      : U.badge(c.unlocked ? 'ok' : 'warn', c.unlocked ? t('login.signedIn') : t('login.locked'));
    var sub = hv ? [c.about, c.host && (c.host.ips || []).length ? c.host.ips.join(', ') : ''].filter(Boolean).join(' · ')
      : [c.about, t('login.as', { user: c.user })].filter(Boolean).join(' · ');
    var card = el('div', { class: 'subcard add-conn' + (c.unlocked && !c.sign_in_refused && !c.certificate_unpinned && (!hv || c.online) ? '' : ' tone-warn'), 'data-conn': c.name },
      el('div', { class: 'subcard-head' }, el('div', { class: 'add-conn-id' }, el('span', { class: 'add-conn-icon', 'aria-hidden': 'true' }, addIcon(CONN_ICON[c.kind] || 'server')),
        el('div', null, el('h3', { class: 'card-title' }, c.name), el('p', { class: 'muted small' }, sub))),
        el('div', { class: 'row', 'data-conn-badges': c.name }, untestedBadge(connPlatform(c.kind)), checkBadgeFor(c.name, c.check, c.checking, false))));
    var badges = card.querySelector('[data-conn-badges]');
    var cert = certBlock(c);
    var refused = refusedBlock(c);
    // A connection with nothing wrong: its certificate, its checks and the
    // collector hint are a record, and the VM list is what the person came
    // for. They fold into one quiet line; anything that needs a look
    // (a check that failed or runs, a changed certificate, a refused
    // sign-in, a collector at work) keeps the card fully open.
    var colOpen = !!(A.forms.col && A.forms.col.conn === c.name);
    var calm = !hv && c.kind !== 'hci' && c.unlocked && !c.sign_in_refused && !c.certificate_changed && !c.certificate_unpinned && !refused && !!c.check
      && HC.check.stateOf(c.check, c.checking) === 'ok' && !(c.sources || []).some(function (x) { return x.error; });
    var foldCol = calm && hasCollector(c) && !c.collector && !colOpen;
    // "Ready" already says it is signed in: the second badge only when it says something else.
    if (!calm && badges) badges.appendChild(state);
    if (calm) {
      var cn = HC.check.counts(c.check);
      card.appendChild(fold('conn-details-' + c.name, t('conn.details', { ok: cn.ok, n: cn.ran }),
        [cert, checkFor(c.kind, c.name, c.check, c.checking, null, c.about), foldCol ? collectorBlock(c) : null], 'fold-quiet conn-details', 'check'));
    } else {
      if (cert) card.appendChild(cert);
      if (refused) card.appendChild(refused);
      if (c.check || c.checking) card.appendChild(checkFor(c.kind, c.name, c.check, c.checking, null, c.about));
    }
    (c.sources || []).filter(function (x) { return x.error; }).forEach(function (x) {
      card.appendChild(U.problem(t('vs.childErr', { vm: x.name || x.vm }), x.error, t(K.childTodo)));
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
        card.appendChild(el('div', { class: 'vm-pick-head' },
          el('div', null, el('h3', { class: 'card-title', 'data-vm-pick': c.name }, t('vs.pickTitle')), el('p', { class: 'muted small' }, t('inv.hint')))));
        if (!hv || c.online) card.appendChild(FL.inventory(c));
        // An SCP is also a destination: it is removed there, not here.
        var rf = scp || hv ? null : resignForm(c);
        if (rf) card.appendChild(rf);
        card.appendChild(el('div', { class: 'row add-conn-foot' }, scp ? el('a', { class: 'small', href: '#/destinations', 'data-scp-manage': c.name }, t('ss.manage')) : hv ? removeHostButton(c) : [resignButton(c), removeConnButton(c)]));
        return card;
      }
      if (!open && (!hv || c.online)) { browseVMs(c.name, true); V = A.forms.vms; open = true; }
      card.appendChild(el('div', { class: 'vm-pick-head' },
        el('div', null, el('h3', { class: 'card-title', 'data-vm-pick': c.name }, t('vs.pickTitle')), el('p', { class: 'muted small' }, t(c.kind === 'hci' ? 'vs.pickHintHci' : 'vs.pickHint'))),
        button(open ? t('vs.refresh') : t('vs.choose'), { variant: 'secondary', size: 'sm', icon: open ? 'refresh' : null, key: 'vs-browse-' + c.name, onClick: function () { return browseVMs(c.name); } })));
      if (open) card.appendChild(vmList(c, added));
      var rf2 = hv ? null : resignForm(c);
      if (rf2) card.appendChild(rf2);
      card.appendChild(el('div', { class: 'row add-conn-foot' }, hv ? removeHostButton(c) : [resignButton(c), removeConnButton(c)]));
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
  // nothing is wrong with it.
  function sourceStatus(n) {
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
      // The build it runs is named only when it is not the manager's.
      var ver = col.version && col.manager_version && col.version !== col.manager_version ? el('span', { class: 'muted small', 'data-collector-version': col.version }, ct(c, 'coll.version', { version: col.version })) : null;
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
      el('p', { class: 'small' }, ct(c, 'coll.what', { cpus: F.cpus || 4, mem: F.mem || 4 })));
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
      el('p', { class: 'field-hint' }, ct(c, 'coll.staticHint')),
      el('div', { class: 'field-row' },
        U.field(t('iso.ip'), U.input(F, 'ip', { placeholder: '10.0.0.50/24', key: 'col-ip' })),
        U.field(t('iso.gw'), U.input(F, 'gw', { placeholder: '10.0.0.1', key: 'col-gw' })),
        U.field(t('iso.dns'), U.input(F, 'dns', { placeholder: '10.0.0.2', key: 'col-dns' }), { optional: true }))));
    box.appendChild(el('div', { class: 'remote-choice', 'data-remote': 'collector' }, U.checkbox(F, 'remote', t('remote.choice'), t('remote.collectorHint'), { onChange: function () { render(); } })));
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
          }, function (e) { V.bulkErr = t('vs.bulkErr', { vm: v.name, err: (e && e.message) || String(e) }); return false; });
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
      return U.dialog({ title: t('confirm.dest.title', { name: d.name }), lines: [t('confirm.dest.free'), t('confirm.dest.same', { name: d.name }), t(d.driver === 'scp' ? 'confirm.dest.connScp' : 'confirm.dest.conn')], confirm: t('dest.remove'), danger: true }).then(function (ok) {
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
    if (!A.lean) { A.M.jobs.forEach(function (x) { if (x.turn !== 'done') out[x.job.destination] = (out[x.job.destination] || 0) + 1; }); return out; }
    return openCounts().map;
  }
  // What removing a connection means: which destinations use it and how
  // many of their machines are not finished, and that the platform itself
  // is not touched.
  // openByConn: the machines not cut over that are read through each
  // source connection. The manager's count: the console's own list does
  // not say which connection a machine is read through.
  function openByConn() { return openCounts().conn || {}; }
  function connRemoveLines(c) {
    var lines = [];
    if (c.kind === 'hci') {
      var ds = (A.S.destinations || []).filter(function (d) { return d.params && d.params.connection === c.name; }).map(function (d) { return d.name; });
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
    var cardOf = function (d) {
      var p = d.params || {}, c = connOf(d), jobs = inUse[d.name] || 0;
      var tone = toneOf(d);
      return el('article', { class: 'card dest-card tone-' + tone, 'data-dest': d.name, 'data-dest-tone': tone },
        el('div', { class: 'dest-head' }, tileIcon('cloud', tone, 'dest-tile'),
          el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, d.name), el('p', { class: 'muted small' }, c ? [c.about, t('login.as', { user: c.user })].filter(Boolean).join(' · ') : t('dest.noConn'))),
          // Its state is said once: by the row's chip above and by the check below (no third badge in other words).
          el('div', { class: 'dest-badges' }, d.check || d.checking ? null : checkBadgeFor(d.name, d.check, d.checking, true),
            !c ? U.badge('bad', t('dest.connMissing')) : !c.unlocked ? U.badge('warn', t('login.locked')) : c.sign_in_refused ? U.badge('warn', t('login.refused')) : null)),
        el('dl', { class: 'dest-facts' },
          // The row above already names the network and the datastore.
          d.driver === 'scp' ? fact('cloud', t('scp.route.pool'), p.pool_name || p.pool || '—') : fact('disc', t('vm.iso'), p.iso || t('vm.isoAuto')),
          fact('vm', t('dest.machines'), tn('dest.inUse', jobs, { n: jobs }), jobs ? 'is-busy' : '')),
        c && (c.certificate_changed || c.certificate_unpinned) ? certBlock(c) : null,
        c ? refusedBlock(c) : null,
        d.check || d.checking ? checkFor('hci', d.name, d.check, d.checking, d) : null,
        c && !c.unlocked ? el('div', { class: 'dest-unlock' }, unlockForm(c)) : null,
        // Its connection was removed: sign in to the platform again, or remove it.
        !c ? el('p', { class: 'small', 'data-dest-orphan': d.name }, t(d.driver === 'scp' ? 'dest.orphanScp' : 'dest.orphan', { conn: p.connection || d.name })) : null,
        c && c.unlocked ? resignForm(c) : null,
        el('div', { class: 'dest-foot' }, !c ? U.linkButton(t('dest.signinAgain'), d.driver === 'scp' ? '#/destinations/scp' : '#/destinations/new?address=' + enc(p.connection || ''), { variant: 'secondary', size: 'sm', icon: 'lock' }) : null,
          c && c.unlocked ? (d.driver === 'scp'
          // An SCP destination: the form of its pool's SCP route, not HCI's.
          ? button(t('dest.change'), { variant: 'secondary', size: 'sm', icon: 'gear', key: 'dest-change-' + d.name, onClick: function () { SC.editRoute(d); } })
          : U.linkButton(t('dest.change'), '#/destinations/edit/' + enc(d.name), { variant: 'secondary', size: 'sm', icon: 'gear' })) : null,
          // The connection's own things (its sign-in, removing it) are rare and are not the destination's: behind "More",
          // so that two red "Remove" never sit side by side.
          c && d.driver !== 'scp' ? U.more(t('dest.connMore'), [c.unlocked ? resignButton(c) : null, removeConnButton(c)], { key: 'dest-more-' + d.name }) : null,
          el('span', { class: 'spacer' }), removeDestButton(d)));
    };
    var spareCard = function (c) {
      return el('article', { class: 'card dest-card tone-info dest-spare', 'data-dest-spare': c.name },
        el('div', { class: 'dest-head' }, tileIcon('cloud', 'info', 'dest-tile'),
          el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, c.name), el('p', { class: 'muted small' }, [c.about, t('login.as', { user: c.user })].filter(Boolean).join(' · '))),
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
    var entries = hciDests.map(function (d) { var c = connOf(d); return { key: d.name, d: d, tone: toneOf(d), busy: busy(d), name: d.name, about: c ? c.about : '', net: (d.params || {}).network_name || (d.params || {}).network || '—', ds: (d.params || {}).storage_name || (d.params || {}).storage || t('vm.datastoreAuto'), n: inUse[d.name] || 0 }; })
      .concat(spare.map(function (c) { return { key: c.name, spare: c, tone: 'info', name: c.name, about: c.about, net: '—', ds: '—', n: 0 }; }))
      .sort(function (a, b) { return rank[a.tone] - rank[b.tone] || C.compareNames(a.name, b.name); });
    var F = A.forms.dest || (A.forms.dest = { q: (A.route && A.route.q && A.route.q.q) || '', open: {} });
    var dq = String(F.q || '').trim().toLowerCase();
    var shownRows = entries.filter(function (e) { return !dq || [e.name, e.about, e.net, e.ds].join(' ').toLowerCase().indexOf(dq) >= 0; });
    // The first one that needs a person, and any with a check running, are
    // open until closed; the rest stay one row each and open on a click.
    var firstLook = entries.filter(function (e) { return e.tone !== 'ok'; })[0];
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
      if (open) tbody.appendChild(el('tr', { class: 'dest-card-row' }, el('td', { colspan: '6' }, e.spare ? spareCard(e.spare) : cardOf(e.d))));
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
    var how = el('aside', { class: 'hci-how', 'aria-labelledby': 'hci-how-title' },
      el('div', { class: 'hci-how-art' }, art('move')),
      el('h2', { class: 'hci-how-title', id: 'hci-how-title' }, t('hci.how.title')),
      el('ol', { class: 'hci-how-list' }, [1, 2, 3].map(function (n) {
        return el('li', { class: n < step ? 'is-done' : n === step ? 'is-now' : '' }, el('span', { class: 'hci-how-n', 'aria-hidden': 'true' }, n < step ? icon('check') : String(n)), el('span', null, t('hci.how.' + n)));
      })));
    var page = el('div', { class: 'page page-form page-hci' }, back('#/destinations', t('nav.destinations')),
      el('div', { class: 'detail-head' }, el('h1', { class: 'page-title' }, id ? t('hci.editTitle', { name: id }) : t('hci.title')), el('p', { class: 'page-sub' }, t('hci.intro'))),
      el('ol', { class: 'wizard hci-steps is-at-' + step, 'aria-label': t('hci.progress') }, stepLi(1, t('hci.step1')), el('li', { class: 'hci-step-line', 'aria-hidden': 'true' }), stepLi(2, t('hci.step2'))));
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
      var params = { connection: c.name, network: f.network, storage: f.storage };
      if (f.policy) params.storage_policy = f.policy;
      if (f.useIso && f.iso) params.iso = f.iso;
      var first0 = dest && want && want !== dest.name && feat('destinations.rename')
        ? api('/api/destinations/' + enc(dest.name) + '/rename', { method: 'POST', body: { to: want } }).then(function () { name = want; }) : Promise.resolve();
      return first0.then(function () { return api('/api/destinations', { method: 'POST', body: { name: name, driver: 'hci', params: params } }); }).then(function () {
        A.forms.hci = null;
        // The first destination of an empty manager: on to the machines.
        var first = !dest && !(A.M && A.M.counts.total);
        U.toast(t(first ? 'hci.savedNext' : 'hci.saved', { name: name }), 'ok');
        return load().then(function () { go(first ? '#/add' : '#/destinations'); });
      }, function (e) { failToast(e, 'err.action'); });
    };
    return el('form', { class: 'card form', 'data-form': 'hciopt', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      el('div', { class: 'dest-head' }, tileIcon('cloud', 'ok', 'dest-tile'), el('div', { class: 'dest-name' }, el('h2', { class: 'card-title' }, t('hci.optTitle', { name: c.name })),
        el('p', { class: 'muted small' }, [c.about, t('login.as', { user: c.user })].filter(Boolean).join(' · ')))),
      c.check || c.checking ? checkFor('hci', c.name, c.check, c.checking, null) : null,
      // Its name first: filled with the address, which is what it was
      // always called; a person may give it one that says more.
      canName ? U.field(t('dest.nameField'), U.input(f, 'name', { key: 'hci-name' }), { hint: t(dest ? 'dest.nameHintEdit' : 'dest.nameHint') }) : null,
      networkField(f, o),
      U.field(t('vm.datastore'), U.select(f, 'storage', [['', t(noVirtual ? 'hci.storageNoVirtual' : 'hci.storageAuto')]].concat((o.storages || []).map(function (s) {
        // Automatic takes only the virtual datastore; any other kind is
        // listed with its kind, to be chosen on purpose.
        if (s.kind && s.kind !== 'virtual') return [s.name, t('hci.storageOptKind', { name: s.name, kind: dsKind(s.kind), free: s.free_gb })];
        return [s.name, t(s.shared ? 'hci.storageOpt' : 'hci.storageOptLocal', { name: s.name, free: s.free_gb })];
      })), { key: 'hci-ds', onChange: function () { f.policy = ''; if (f.errors) f.errors.storage = null; render(); } }), { hint: t('hci.storageHint'), required: noVirtual, error: f.errors.storage }),
      policyField(f, o),
      el('p', { class: 'quiet-line small hci-iso-auto', 'data-iso-auto': '1' }, icon('disc'), t('hci.isoAuto')),
      el('button', { type: 'button', class: 'disclosure', 'aria-expanded': f.advOpen ? 'true' : 'false', 'aria-controls': 'hci-adv', key: 'hci-adv-btn',
        on: { click: function () { f.advOpen = !f.advOpen; render(); } } }, icon('next', 'disclosure-icon'), t('hci.advanced')),
      el('div', { id: 'hci-adv', hidden: !f.advOpen, class: 'advanced', 'data-hci-adv': '1' },
        U.checkbox(f, 'useIso', t('hci.useIso'), t('hci.useIsoHint'), { onChange: function (on) { if (on && !f.iso) f.iso = isos.filter(function (i) { return /hcimig/i.test(i); })[0] || isos[0] || ''; render(); } }),
        f.useIso ? (isos.length ? U.field(t('hci.isoPick'), U.select(f, 'iso', isos.map(function (i) { return [i, i]; }), { key: 'hci-iso' }))
          : el('p', { class: 'small' }, t('hci.isoNoneThere'))) : null),
      el('div', { class: 'form-actions' }, button(t('hci.save'), { variant: 'primary', size: 'lg', key: 'hci-save', onClick: save }), U.linkButton(t('common.cancel'), '#/destinations', { variant: 'secondary', size: 'lg' })));
  }
  // The network list: edges first, then virtual switches (there can be
  // hundreds), with a filter box when the list is long.
  function networkField(f, o) {
    var nets = o.networks || [], sw = {};
    (o.switches || []).forEach(function (n) { sw[n] = true; });
    var long = nets.length > 15;
    var holder = el('div', { class: 'net-holder', 'data-net-holder': '1' });
    var draw = function () {
      var q = String(f.netQ || '').trim().toLowerCase();
      var keep = function (n) { return !q || n.toLowerCase().indexOf(q) >= 0 || n === f.network; };
      var edges = nets.filter(function (n) { return !sw[n] && keep(n); }), sws = nets.filter(function (n) { return sw[n] && keep(n); });
      var opts = [['', t('hci.choose')]];
      if (edges.length) opts.push({ group: t('hci.edges'), options: edges.map(function (n) { return [n, n]; }) });
      if (sws.length) opts.push({ group: t('hci.switches'), options: sws.map(function (n) { return [n, n]; }) });
      while (holder.firstChild) holder.removeChild(holder.firstChild);
      holder.appendChild(U.select(f, 'network', opts, { key: 'hci-net' }));
      if (q && !edges.length && !sws.length) holder.appendChild(el('p', { class: 'small muted' }, t('hci.netNone')));
    };
    draw();
    var filter = null;
    if (long) {
      filter = U.input(f, 'netQ', { type: 'search', placeholder: t('hci.netFilterPh'), key: 'hci-net-q', onInput: draw });
      filter.setAttribute('aria-label', t('hci.netFilter'));
    }
    return U.field(t('vm.network'), el('div', { class: 'stack' }, filter ? el('div', { class: 'search', 'data-net-filter': '1' }, icon('search'), filter) : null, holder),
      { hint: t('hci.networkHint'), required: true, error: f.errors.network });
  }

  // ---------------------------------------------------------------- Sign in
  // People sign in with the console password; a manager without one shows
  // "Set up this manager" (setup code from the manager's own screen + a new
  // password). The admin token stays available, folded away, for recovery.
  function signedInNow() {
    A.signedIn = true; A.auth = null; if (!A.caps) A.capsTried = false;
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
    if (!A.auth && !A.authLoading && !A.authErr) loadAuth();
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
        return signedInNow();
      }, function (e) {
        sec.pw = '';
        if (e.code === 'setup') { A.auth = null; f.error = null; render(); return; }
        f.error = e.status === 401 ? t('signin.pwWrong') : e.status === 429 ? t('signin.locked') : e.message; render();
      });
    };
    card.setAttribute('data-signin', 'password');
    card.appendChild(el('h1', { class: 'page-title' }, t('signin.title')));
    card.appendChild(el('p', { class: 'signin-lead' }, t('signin.pwText')));
    if (A.tokenRenewed) card.appendChild(U.callout('info', null, el('p', { 'data-token-renewed': '1' }, typeof A.tokenRenewed === 'string' ? t('tok.signAgainFile', { file: A.tokenRenewed }) : t('tok.signAgain')), { icon: 'key', cls: 'callout-sm', role: 'status' }));
    else if (A.sessionEnded) card.appendChild(U.callout('info', null, el('p', null, t('signin.ended')), { icon: 'clock', cls: 'callout-sm', role: 'status' }));
    // The name field only when the manager has named accounts (GET /api/auth).
    if (A.auth && A.auth.accounts) card.appendChild(U.field(t('signin.name'), U.input(f, 'name', { key: 'signin-name', autocomplete: 'username', onEnter: function () { var p = findKey(A.mainEl, 'signin-pw'); if (p && p.focus) p.focus(); } }), { hint: t('signin.nameHint'), optional: true }));
    // Locked out: a calm box with a clock instead of a red field error;
    // the words (and the facts in them) are the same.
    var locked = f.error === t('signin.locked');
    if (locked) card.appendChild(U.callout('warn', null, el('p', null, f.error), { icon: 'clock', cls: 'signin-locked', role: 'alert' }));
    card.appendChild(pwField(t('signin.pwLabel'), sec, 'pw', { key: 'signin-pw', autocomplete: 'current-password', onEnter: function () { var b = findKey(A.mainEl, 'signin-go'); if (b) b.click(); } }, { error: locked ? null : f.error }));
    card.appendChild(button(t('signin.submit'), { variant: 'primary', size: 'lg', key: 'signin-go', cls: 'btn-block', onClick: submit }));
    card.appendChild(el('p', { class: 'muted small' }, t('signin.note')));
    card.appendChild(el('p', { class: 'small signin-forgot', 'data-forgot': '1' }, t('signin.forgot')));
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
  function passwordCard() {
    var f = A.forms.pwchange || (A.forms.pwchange = { errors: {} });
    var sec = A.secret;
    var card = el('section', { class: 'card set-card', 'data-pwchange': '1', 'aria-labelledby': 'pw-title' },
      el('div', { class: 'set-card-head' }, tileIcon('key', 'info'), el('div', { class: 'grow' }, el('h3', { class: 'card-title', id: 'pw-title' }, t('pw.title')), el('p', { class: 'muted small' }, t('pw.intro')))));
    var save = function () {
      if (isOffline()) { U.toast(t('conn.actionOffline'), 'bad'); return Promise.resolve(); }
      var cur = String(sec.pwcur || ''), np = String(sec.pwnew || '');
      f.errors = {};
      if (!cur || !np) f.errors.cur = t('pw.missing');
      else if (pwStrength(np) === 'short') f.errors.np = t('pw.s.short');
      if (f.errors.cur || f.errors.np) { render(); return Promise.resolve(); }
      return api('/api/password', { method: 'POST', body: { current: cur, new: np } }).then(function () {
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
    newBox.appendChild(pwField(t('pw.new'), sec, 'pwnew', { key: 'pw-new', onInput: function (v) { refreshStrength(holder, v, 'pw-strength'); }, onEnter: function () { var b = findKey(A.mainEl, 'pw-save'); if (b) b.click(); } }, { hint: t('first.pwHint'), error: f.errors.np }));
    newBox.appendChild(strengthLine(sec.pwnew, 'pw-strength'));
    holder.appendChild(newBox);
    card.appendChild(el('form', { class: 'stack', 'data-form': 'pwchange', novalidate: true, on: { submit: function (e) { e.preventDefault(); } } },
      holder, el('div', { class: 'row' }, button(t('pw.save'), { variant: 'primary', key: 'pw-save', onClick: save })),
      el('details', { class: 'fold fold-quiet' }, el('summary', null, icon('next', 'fold-icon'), t('set.pwForgotQ')), el('div', { class: 'fold-body' }, el('p', null, t('pw.forgot'))))));
    if (AC.isAdmin()) card.appendChild(adminTokenFold());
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
    var date = function (s) { var x = C.ms(s); return x ? new Date(x).toLocaleDateString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { day: 'numeric', month: 'short', year: 'numeric' }) : '—'; };
    // What the browser gets now, at a glance.
    if (T.custom) {
      var names = (T.names || []).join(', ');
      card.appendChild(el('div', { class: 'set-state tone-' + (T.expired ? 'bad' : 'ok') }, tileIcon(T.expired ? 'alert' : 'lock', T.expired ? 'bad' : 'ok'),
        el('div', { class: 'stack' }, el('p', { 'data-tls-now': 'custom' }, t(T.expired ? 'tls.expired' : 'tls.custom', { names: names, date: date(T.not_after) })),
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
  var AC = HC.acct.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, waves: { load: function () { return WV.load(); } } });
  // Notifications and cutover hooks (notify.js).
  var NT = HC.notify.make({ A: A, feat: function (x) { return feat(x); }, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); },
    failToast: function (e, k) { return failToast(e, k); }, fold: function (a, b, c, d, e) { return fold(a, b, c, d, e); }, isAdmin: function () { return AC.isAdmin(); } });
  var HS = HC.house.make({ A: A, feat: function (x) { return feat(x); }, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, load: function () { return load(); },
    failToast: function (e, k) { return failToast(e, k); }, back: function (h, l) { return back(h, l); }, download: function (h, n) { return download(h, n); },
    replaceHash: function (h) { return replaceHash(h); }, hashWith: function (p, q) { return hashWith(p, q); }, waves: { list: function () { return WV.list(); } } });
  var WV = HC.waves.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, go: function (h) { go(h); },
    back: function (h, l) { return back(h, l); }, failToast: function (e, k) { return failToast(e, k); }, isAdmin: function () { return AC.isAdmin(); }, canAct: function () { return AC.canAct(); }, hookFold: function (s, n) { return NT.hookFold(s, n); },
    tabs: function (now) { return feat('app-groups') ? GP.tabs(now) : null; },
    reportLink: function (o) { return reportLink(o); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, table: function (r, o) { return FL.machinesTable(r, o); }, planNotes: function (p, w) { return FL.planNotes(p, w); }, refreshTable: function () { FL.refresh(); }, notForYou: function () { return AC.notForYou(); },
    scp: { newTarget: function (d) { return SC.newTarget(d); }, fromTarget: function (x, d) { return SC.fromTarget(x, d); }, targetPart: function (f, o) { return SC.targetPart(f, o); }, targetOf: function (f) { return SC.targetOf(f); }, missing: function (f, n) { return SC.missing(f, n); } } });
  // Planning from a list the customer already has (plan.js).
  var PL = HC.plan.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function () { requestRender(); }, go: function (h) { go(h); },
    feat: function (x) { return feat(x); }, can: function (x) { return AC.can(x); }, isSource: function (c) { return !!KINDS[c.kind]; }, offline: function () { return isOffline(); },
    hashWith: function (p, q) { return hashWith(p, q); }, replaceHash: function (h) { return replaceHash(h); }, download: function (h, n) { return download(h, n); }, failToast: function (e, k) { return failToast(e, k); },
    addSteps: function () { return addSteps.apply(null, arguments); }, addStep: function (a, b, c) { return addStep(a, b, c); } });
  // Application groups (groups.js): with Waves, no entry of their own.
  var GP = HC.groups.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, requestRender: function (d) { requestRender(d); }, go: function (h) { go(h); },
    back: function (h, l) { return back(h, l); }, failToast: function (e, k) { return failToast(e, k); }, canAct: function () { return AC.canAct(); }, feat: function (x) { return feat(x); },
    reportLink: function (o) { return reportLink(o); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, notForYou: function () { return AC.notForYou(); } });
  // The screens that ask the manager for one page at a time (fleet.js).
  var SC = HC.scp.make({ A: A, api: function (p, o) { return api(p, o); }, render: function () { render(); }, load: function () { return load(); }, go: function (h) { go(h); }, feat: function (x) { return feat(x); },
    back: function (h, l) { return back(h, l); }, fold: function (a, b, c, d) { return fold(a, b, c, d); }, failToast: function (e, k) { return failToast(e, k); }, destLabel: function (n) { return destLabel(n); }, openByDest: function () { return openByDest(); },
    isAdmin: function () { return AC.isAdmin(); }, certBlock: function (c) { return certBlock(c); }, refusedBlock: function (c) { return refusedBlock(c); }, checkFor: function (k, n, r, c, d, a) { return checkFor(k, n, r, c, d, a); }, checkBadgeFor: function (n, r, c, d) { return checkBadgeFor(n, r, c, d); }, removeConnButton: function (c) { return removeConnButton(c); }, resignButton: function (c) { return resignButton(c); }, removeDestButton: function (d) { return removeDestButton(d); } });
  var FL = HC.fleet.make({ scp: SC, waves: WV, canAct: function () { return AC.canAct(); }, feat: function (x) { return feat(x); }, A: A, inHand: function () { return inHand(); }, sameScreen: function (h) { return sameScreen(h); }, api: function (p, o) { return api(p, o); }, dropJob: function (id) { dropJob(id); }, render: function () { render(); }, requestRender: function () { requestRender(); },
    hashWith: hashWith, replaceHash: replaceHash, failToast: failToast, load: function () { return load(); }, fold: fold, signinHref: signinHref, destLabel: destLabel,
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
      if (sub && lean === 'table') { sub.setAttribute('data-sum-total', String(s.total)); sub.textContent = s.total ? t('machines.sub', { total: tn('common.machines', s.total, { n: s.total }), auto: s.turns.auto || 0, you: s.turns.you || 0, done: s.turns.done || 0 }) : t('machines.subEmpty'); }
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
