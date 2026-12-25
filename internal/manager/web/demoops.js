/* hcimig console: the demo's answers for waves (docs F), housekeeping (G),
   named accounts, the manager's network, the time zone, a job's target
   after creation and GET /api/capabilities, so every page can be judged
   at 3,000 and 20,000 machines without a manager. Every name and address
   here is invented (192.0.2.0/24, 198.51.100.0/24). */
(function (root) {
  'use strict';
  var HC = root.HC, W = HC.demo.World.prototype;
  function fail(msg, status) { var e = new Error(msg); e.status = status || 400; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function arr(v) { return v == null ? [] : Array.isArray(v) ? v : [v]; }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  function vals(o) { return Object.keys(o).map(function (k) { return o[k]; }); }
  var H = 3600000, D = 24 * H;
  // The calls this demo knows, as an up-to-date manager would list them.
  // GET /api/capabilities, as docs/api.md lists them.
  var FEATURES = ['after-check', 'notifications', 'hooks', 'accounts', 'accounts.sessions', 'archive', 'backup', 'batch', 'batch.selects', 'capabilities', 'machines.half-made', 'scp.deep-check', 'settings.virtio', 'destinations.rename', 'act.remove-with-vm', 'nodes.forget-stops-reader', 'collector.where', 'scp.route-policy-image', 'settings.copy-priority', 'machines.no-tools', 'connections.server-name',
    'connections.tree', 'connections.tree.folder', 'connections.vms', 'jobs.target', 'jobs.time-zone',
    'machines', 'machines.act', 'machines.act.operations', 'machines.apply-rules', 'machines.pipeline', 'machines.plan', 'manager.new-vm-key', 'options.ceilings', 'options.source-free', 'manager.network',
    'mappings', 'mappings.resolve', 'mappings.resolve.networks', 'mappings.scp-ids', 'scp',
    'scp.tenants.quota', 'state.slim', 'state.lean', 'state.scoped', 'audit', 'audit.filters', 'accounts.cookie',
    'me.abilities', 'act.target-object', 'connections.inventory.own', 'summary', 'waves', 'plans', 'app-groups'];
  var ABILITIES = {
    operator: ['view', 'password.own', 'jobs.create', 'jobs.act', 'jobs.target', 'batch', 'resolve', 'plans', 'waves.act'],
    'read-only': ['view', 'password.own'],
    admin: ['view', 'password.own', 'jobs.create', 'jobs.act', 'jobs.target', 'batch', 'resolve', 'waves.act', 'jobs.takeover', 'mappings.edit',
      'destinations.edit', 'connections.edit', 'scp.edit', 'settings', 'network', 'accounts', 'audit', 'archive', 'backup', 'restore', 'plans']
  };

  // ------------------------------------------------------------- waves
  // dayAt: midnight UTC of the day `days` from now, plus `hours`.
  function dayAt(days, hours) { var d = new Date(Date.now() + days * D); d.setUTCHours(0, 0, 0, 0); return d.getTime() + hours * H; }
  W.wavesSeed = function () {
    if (this.waves) return;
    var self = this, scale = Object.keys(this.jobs).length;
    var jobs = vals(this.jobs).sort(function (a, b) { return a.id < b.id ? -1 : 1; });
    var dests = this.realDests ? this.realDests() : [];
    this.waves = {};
    var mk = function (name, note, start, hours, o) {
      self.waves[name] = Object.assign({ name: name, note: note, interval_min: 30, window_start: iso(start), window_end: iso(start + hours * H), max_copies: 10, limit_mbps: 0, target: null, source_after: 'keep', created: iso(Date.now() - 9 * D) }, o || {});
    };
    mk('w-pilot', 'pilot: a few of each kind', Date.now() - 2 * H, 6, { max_copies: 4 });
    mk('w-finance', 'finance, weekend 1', dayAt(3, 15), 6, { limit_mbps: 500, target: dests[0] ? { destination: dests[0] } : null });
    mk('w-retail', 'retail shops', dayAt(6, 15), 8, { max_copies: 20 });
    mk('w-test-done', 'test machines, done last week', dayAt(-6, 15), 6);
    var extra = Math.min(36, Math.floor(scale / 500));
    for (var i = 1; i <= extra; i++) mk('w-site-' + (i < 10 ? '0' : '') + i, 'site wave ' + i, dayAt(7 + i, 15), 6);
    var put = function (j, w) { j.wave = w; };
    var grp = {}; baseRows.call(this).forEach(function (r) { grp[r.id] = r.group; });
    var n = { pilot: 0, fin: 0, retail: 0, done: 0, site: 0 }, cap = Math.max(20, Math.round(scale / 25));
    jobs.forEach(function (j) {
      var o = j.origin || {}, fin = /^Finance/.test(o.folder || '');
      if (j.state === 'done' && !(j.scp && j.scp.pending)) { if (n.done < cap) { put(j, 'w-test-done'); n.done++; } return; }
      if (fin && n.fin < cap * 1.5) { put(j, 'w-finance'); n.fin++; return; }
      // The pilot: a few of each kind, mostly healthy, a couple that failed.
      if ((grp[j.id] === 'moving' || grp[j.id] === 'ready') && n.pilot < 26) { put(j, 'w-pilot'); n.pilot++; return; }
      if (grp[j.id] === 'problem' && (n.pilotBad || 0) < 4) { put(j, 'w-pilot'); n.pilotBad = (n.pilotBad || 0) + 1; return; }
      if (j.state === 'new' && n.retail < cap * 2) { put(j, 'w-retail'); n.retail++; return; }
      if (extra && n.site < extra * 40 && (n.skip = (n.skip || 0) + 1) % 3 === 0) { put(j, 'w-site-' + ((Math.floor(n.site / 40) + 1) < 10 ? '0' : '') + (Math.floor(n.site / 40) + 1)); n.site++; }
    });
    this._rowsClean = false;
  };
  // The rows carry the wave (C1 dimension `wave`).
  var baseRows = W.machineRows;
  W.machineRows = function () {
    var rows = baseRows.call(this), self = this;
    if (rows !== this._wavedRows) {
      rows.forEach(function (r) { var j = self.jobs[r.id]; r.wave = (j && j.wave) || ''; if (j && j.account) r.account = j.account; });
      this._wavedRows = rows; this._seenRows = null;
    }
    return this.visibleRows(rows);
  };
  // As the manager (waves.go waveStage, waveStarts): where a machine of a
  // wave is, and whether "start the copies" is for it.
  function stage(r) { return r.state === 'cutover' || r.status === 'handover-failed' ? 'cutting_over' : r.group === 'done' ? 'done' : r.state === 'synced' ? 'ready' : r.state === 'syncing' ? 'copying' : r.group === 'problem' ? 'problems' : r.group === 'moving' ? 'copying' : 'new'; }
  function starts(r) { var s = stage(r); return s === 'new' || s === 'problems' || !!r.paused && (s === 'ready' || s === 'copying'); }
  W.waveView = function (w, rows) {
    var c = { machines: 0, new: 0, copying: 0, ready: 0, cutting_over: 0, done: 0, problems: 0, paused: 0, to_start: 0, planned: 0, plan_held: 0, plan_waiting: 0, plan_missed: 0 };
    rows.forEach(function (r) {
      if (r.wave !== w.name) return;
      c.machines++;
      if (starts(r)) c.to_start++;
      if (r.paused) c.paused++;
      if (r.plan === 'held') c.plan_held++; else if (r.plan === 'waiting') c.plan_waiting++; else if (r.plan === 'missed') c.plan_missed++;
      if (r.cutover_plan && r.plan !== 'missed') { c.planned++; if (!c.planned_at || Date.parse(r.cutover_plan) < Date.parse(c.planned_at)) c.planned_at = r.cutover_plan; }
      c[stage(r)]++;
      if (r.status === 'handover-failed') c.problems++; // docs C1: under cutting_over, not done
    });
    var state = !c.machines ? 'planned' : c.done === c.machines ? 'done' : c.cutting_over ? 'cutting-over' : !c.copying && (c.problems || c.paused) ? 'stopped' : c.ready + c.done === c.machines ? 'ready'
      : !c.copying && !c.ready && !c.done && !c.problems ? 'planned' : 'copying';
    // Held by a machine that needs a look after its cutover: only while
    // that machine still does (as the manager ends the hold by itself).
    var hj = w.hold && this.jobs[w.hold.job];
    if (w.hold && !(hj && hj.state === 'done' && hj.check && hj.check.state === 'look' && hj.wave === w.name)) delete w.hold;
    return Object.assign(clone(w), { state: state, counts: c });
  };
  // An older manager has no check after the cutover: no record of it on a
  // job, no setting, no hold.
  W.oldCut = function () {
    if (this._oldCut) return;
    this._oldCut = true;
    var self = this;
    Object.keys(this.jobs).forEach(function (k) { var j = self.jobs[k]; delete j.check; delete j.back; delete j.answer_before; });
    this._rowsClean = false;
  };
  W.wavesList = function () {
    var self = this, rows = this.machineRows();
    return vals(this.waves || {}).filter(function (w) { return self.mayWave(w.name); }).map(function (w) { return self.waveView(w, rows); })
      .sort(function (a, b) { return a.window_start < b.window_start ? -1 : 1; });
  };
  W.waveJobs = function (name) { var self = this; return Object.keys(this.jobs).filter(function (k) { return self.jobs[k].wave === name; }); };
  W.waveAction = function (w, action, body) {
    var self = this, done = [], refused = [];
    var each = function (ids, fn) {
      ids.forEach(function (id) {
        var j = self.jobs[id];
        if (!j) { refused.push({ id: id, reason: 'no such machine' }); return; }
        try { fn(j); done.push(id); } catch (e) { refused.push({ id: id, name: j.name, reason: e.message }); }
      });
    };
    if (action === 'add') each(arr(body.ids), function (j) { if (j.state === 'done') throw fail('the cutover is over'); j.wave = w.name; self.waveGive(j, w); });
    else if (action === 'remove') each(arr(body.ids), function (j) { if (j.wave !== w.name) throw fail('not in wave ' + w.name); self.waveTakeBack(j); j.wave = ''; delete j.cutover_plan; });
    else if (action === 'start-copies') each(this.machineRows().filter(function (r) { return r.wave === w.name && starts(r); }).map(function (r) { return r.id; }), function (j) { self.actOne(j, 'start'); });
    else if (action === 'plan-cutover' && body.cancel) each(this.machineRows().filter(function (r) { return r.wave === w.name && r.cutover_plan && r.plan !== 'missed'; }).map(function (r) { return r.id; }), function (j) { self.actOne(j, 'plan-cutover', 'off'); });
    else if (action === 'plan-cutover') {
      var at = body.at || w.window_start, t = Date.parse(at);
      if (t < Date.parse(w.window_start) || t > Date.parse(w.window_end)) throw fail('the time ' + at + ' is outside the window of wave ' + w.name + ' (' + w.window_start + ' to ' + w.window_end + ')');
      each(this.machineRows().filter(function (r) { var st = stage(r); return r.wave === w.name && st !== 'done' && st !== 'cutting_over' && (!body.only_ready || st === 'ready'); }).map(function (r) { return r.id; }), function (j) { self.actOne(j, 'plan-cutover', iso(t)); });
    } else if (action === 'pause' || action === 'resume') each(this.waveJobs(w.name), function (j) { self.actOne(j, action); });
    else if (action === 'release-hold') {
      // As the manager: a person lets the planned cutovers of a held wave go on.
      if (!w.hold) throw fail('the wave is not held', 409);
      delete w.hold; this._rowsClean = false; this.changed();
      return { ok: true };
    }
    else throw fail('there is no call /api/waves/' + w.name + '/' + action, 404);
    this._rowsClean = false; this._rowsAt = 0; this.changed();
    return { action: action, wave: w.name, done: done, refused: refused };
  };
  // As the manager (wavegave.go): what a machine has from its wave is
  // marked, follows the wave, and ends when the machine leaves it.
  W.waveGive = function (j, w) {
    var g = j.wave_gave || [], set = function (k) { if (g.indexOf(k) < 0) g.push(k); };
    if (w.interval_min > 0 && !j.interval_min) { j.interval_min = w.interval_min; set('interval'); }
    if (!j.source_after || g.indexOf('source_after') >= 0) { j.source_after = w.source_after || 'keep'; j.shutdown_source = j.source_after === 'shutdown'; set('source_after'); }
    j.wave_gave = g.sort();
  };
  W.waveTakeBack = function (j) {
    if ((j.wave_gave || []).indexOf('source_after') >= 0 && j.state !== 'done' && j.state !== 'cutover') { j.source_after = ''; j.shutdown_source = false; }
    delete j.wave_gave;
  };
  W.waveOwn = function (w) {
    var self = this, out = { source_after: 0, interval: 0, own_source_after: 0, own_interval: 0 };
    this.waveJobs(w.name).forEach(function (id) {
      var j = self.jobs[id], g = j.wave_gave || [];
      if (j.state === 'done') return;
      if (g.indexOf('source_after') < 0 && j.source_after && j.source_after !== (w.source_after || 'keep')) out.own_source_after++;
      if (w.interval_min > 0 && g.indexOf('interval') < 0 && (j.interval_min || 0) !== w.interval_min) out.own_interval++;
    });
    return out;
  };
  W.waveReapply = function (old, nw) {
    var self = this, n = { source_after: 0, interval: 0 };
    this.waveJobs(nw.name).forEach(function (id) {
      var j = self.jobs[id], g = j.wave_gave || [];
      if (j.state === 'done' || j.state === 'cutover') return;
      if ((old.interval_min || 0) !== (nw.interval_min || 0) && (g.indexOf('interval') >= 0 || (!j.interval_min && nw.interval_min > 0))) {
        j.interval_min = nw.interval_min || 0; n.interval++;
        if (nw.interval_min > 0 && g.indexOf('interval') < 0) g.push('interval');
        if (!nw.interval_min) g = g.filter(function (x) { return x !== 'interval'; });
      }
      if (!j.source_after || g.indexOf('source_after') >= 0) {
        var a = nw.source_after || 'keep';
        if (j.source_after !== a) { j.source_after = a; j.shutdown_source = a === 'shutdown'; n.source_after++; self.jobLog(j, Date.now(), 'the source at cutover: ' + a + ' (the choice of wave ' + nw.name + ')'); }
        if (g.indexOf('source_after') < 0) g.push('source_after');
      }
      j.wave_gave = g.sort();
    });
    var own = this.waveOwn(nw);
    own.source_after = n.source_after; own.interval = n.interval;
    return own;
  };
  W.waveRename = function (w, to) {
    var self = this, old = w.name, n = 0;
    to = String(to || '').trim();
    if (!to || /[\/?#]/.test(to)) throw fail('a wave needs a name without / ? #');
    if (to === old) return { name: to, was: old, machines: 0 };
    if (this.waves[to]) throw fail('there is already a wave called "' + to + '"', 409);
    delete this.waves[old]; w.name = to; this.waves[to] = w;
    Object.keys(this.jobs).forEach(function (k) { if (self.jobs[k].wave === old) { self.jobs[k].wave = to; n++; } });
    Object.keys(this.accounts || {}).forEach(function (k) { var sc = self.accounts[k].scope || {}; if (sc.waves) sc.waves = sc.waves.map(function (x) { return x === old ? to : x; }); });
    this._rowsClean = false; this.changed();
    return { name: to, was: old, machines: n };
  };
  W.checkWave = function (w) {
    if (!/^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/.test(w.name || '')) throw fail('a wave name has 1 to 64 letters, digits, dots, dashes or underscores');
    if (w.window_start && w.window_end && Date.parse(w.window_end) <= Date.parse(w.window_start)) throw fail('the window ends before it starts');
    if (w.max_copies != null && (w.max_copies < 0 || w.max_copies > 500)) throw fail('max_copies is 0 (no limit of its own) to 500');
    if (w.target && w.target.destination && !this.dests[w.target.destination]) throw fail('destination "' + w.target.destination + '" is not configured');
  };

  // ---------------------------------------------------------- accounts
  W.accountsSeed = function () {
    if (this.accounts) return;
    var conns = vals(this.conns).filter(function (c) { return c.kind === 'vsphere'; }).map(function (c) { return c.name; }).sort();
    var dests = this.realDests ? this.realDests() : [];
    this.accounts = {
      noi: { name: 'noi', role: 'operator', disabled: false, created: iso(Date.now() - 20 * D), created_by: 'admin', scope: { connections: conns.slice(0, 2), destinations: dests.slice(0, 1), tenants: ['scp-demo/finance'], waves: ['w-finance', 'w-pilot'], add_sources: false } },
      lek: { name: 'lek', role: 'read-only', disabled: false, created: iso(Date.now() - 12 * D), created_by: 'admin', scope: { connections: [], destinations: [], tenants: [], waves: ['w-retail'], add_sources: false } },
      ploy: { name: 'ploy', role: 'admin', disabled: false, created: iso(Date.now() - 30 * D), created_by: 'admin', scope: { connections: [], destinations: [], tenants: [], waves: [], add_sources: false } },
      somchai: { name: 'somchai', role: 'operator', disabled: true, created: iso(Date.now() - 40 * D), created_by: 'ploy', scope: { connections: ['*'], destinations: ['*'], tenants: [], waves: ['*'], add_sources: true } }
    };
  };
  W.limited = function () { var s = this.session; return !!(s && s.role !== 'admin'); };
  function has(list, v) { return (list || []).indexOf('*') >= 0 || (list || []).indexOf(v) >= 0; }
  W.mayWave = function (name) { var s = this.session; return !this.limited() || has(s.scope.waves, name); };
  W.visibleRows = function (rows) {
    if (!this.limited()) return rows;
    if (this._seenRows && this._seenFor === rows && this._seenWho === this.session.name) return this._seenRows;
    var s = this.session, sc = s.scope, self = this;
    this._seenRows = rows.filter(function (r) {
      var j = self.jobs[r.id], tg = j && j.target;
      return has(sc.connections, r.connection) || (r.destination && has(sc.destinations, r.destination)) || (r.wave && has(sc.waves, r.wave)) || (r.account === s.name)
        || !!(tg && tg.scp && (sc.tenants || []).some(function (x) { return x === tg.scp + '/*' || x === tg.scp + '/' + (tg.tenant_name || tg.tenant || 'admin'); }));
    });
    this._seenFor = rows; this._seenWho = s.name;
    return this._seenRows;
  };
  W.mayNot = function (what) { var s = this.session; return fail('your account ' + s.name + ' (' + s.role + ') may not ' + what, 403); };
  W.me = function () {
    var s = this.session;
    var accounts = !!(this.accounts && Object.keys(this.accounts).length);
    if (!s) return { actor: 'admin', role: 'admin', scope: null, break_glass: true, accounts: accounts, abilities: ABILITIES.admin.slice() };
    var ab = ABILITIES[s.role].slice();
    if (s.role === 'operator' && s.scope && s.scope.add_sources) ab.push('sources.add');
    return { actor: s.name, role: s.role, scope: clone(s.scope), break_glass: false, accounts: accounts, abilities: ab };
  };

  // ------------------------------------------------------ housekeeping
  W.archiveList = function () {
    if (this._archive) return this._archive;
    var n = Math.min(6000, Math.max(40, Math.round(Object.keys(this.jobs).length / 3))), out = [], dests = this.realDests ? this.realDests() : ['HCI A'];
    var sites = ['bkk1', 'bkk2', 'cnx', 'hkt'], roles = ['web', 'db', 'app', 'file', 'erp', 'mail'];
    for (var i = 0; i < n; i++) {
      var done = Date.now() - (31 + i % 300) * D - (i * 7919 % 86400) * 1000;
      var name = sites[i % 4] + '-' + roles[i % 6] + '-' + (5000 + i);
      out.push({ id: 'a' + (100000 + i).toString(36), name: name, source: name, origin: { site: sites[i % 4], connection: 'vc-' + sites[i % 4] + '.corp.example', cluster: 'Cluster-' + (i % 5 + 1), folder: i % 3 ? 'Production' : 'Finance/' + roles[i % 6] },
        destination: dests[i % dests.length], target: null, wave: i % 4 ? 'w-old-' + (1 + i % 9) : '', state: 'done', detail: '', created: iso(done - 9 * D), done_at: iso(done), archived_at: iso(done + 30 * D + H) });
    }
    return (this._archive = out);
  };
  W.auditSeed = function () {
    if (this.audit) return;
    var acts = ['job.sync', 'job.cutover', 'jobs.batch', 'machines.pause', 'machines.start', 'wave.create', 'wave.start-copies', 'mappings.set', 'account.login', 'scp.handover', 'manager.backup', 'job.target', 'api.POST /api/options'];
    var who = ['admin', 'noi', 'ploy', 'lek', 'noi', 'admin'], ids = Object.keys(this.jobs).slice(0, 200), out = [];
    for (var i = 0; i < 600; i++) {
      var a = acts[i % acts.length], by = who[i % who.length];
      if (by === 'lek' && a !== 'account.login') a = 'machines.pause';
      out.push({ at: iso(Date.now() - i * 37 * 60000), actor: by, action: a, target: /^(job|scp)/.test(a) ? ids[i % ids.length] || '' : /^wave/.test(a) ? 'w-finance' : /^account/.test(a) ? by : '',
        remote: '192.0.2.' + (10 + i % 40) + ':' + (50000 + i), result: by === 'lek' && a !== 'account.login' ? 'your account lek (read-only) may not pause machines' : i % 47 === 3 ? 'HTTP 400' : '', f: {} });
    }
    this.audit = out;
  };
  W.auditPush = function (method, p, err, body, was) {
    if (!this.audit) return;
    var m, act = 'api.' + method + ' ' + p, target = '', f = {};
    body = body || {}; was = was || {};
    if ((m = /^\/api\/waves\/([^/]+)\/([^/]+)$/.exec(p))) { act = 'wave.' + m[2]; target = decodeURIComponent(m[1]); }
    else if ((m = /^\/api\/waves(\/([^/]+))?$/.exec(p))) { act = method === 'POST' ? 'wave.create' : method === 'DELETE' ? 'wave.remove' : 'wave.change'; target = m[2] ? decodeURIComponent(m[2]) : ''; }
    else if ((m = /^\/api\/plans(\/([^/]+)(\/apply)?)?$/.exec(p))) { act = m[3] ? 'plan.apply' : method === 'DELETE' ? 'plan.remove' : 'plan.import'; target = m[2] ? decodeURIComponent(m[2]) : ''; }
    else if (p === '/api/machines/act') act = 'machines.act';
    else if (p === '/api/jobs/batch') act = 'jobs.batch';
    else if (p === '/api/mappings') act = 'mappings.set';
    else if ((m = /^\/api\/accounts\/([^/]+)\/signout$/.exec(p))) { act = 'account.signout'; target = decodeURIComponent(m[1]); }
    else if ((m = /^\/api\/accounts(\/([^/]+))?$/.exec(p))) { act = method === 'POST' ? 'account.create' : method === 'DELETE' ? 'account.remove' : 'account.change'; target = m[2] ? decodeURIComponent(m[2]) : ''; }
    else if ((m = /^\/api\/jobs\/([^/]+)\/([^/]+)$/.exec(p))) { act = 'job.' + m[2]; target = m[1]; }
    else if (p === '/api/login') act = 'account.login';
    else if (p === '/api/archive/run') act = 'archive.run';
    else if (p === '/api/restore') act = 'manager.restore';
    // As the manager names them (auditnames.go).
    else if (p === '/api/destinations') { act = was.dest ? 'destination.change' : 'destination.add'; target = body.name || ''; f = { driver: body.driver }; }
    else if ((m = /^\/api\/destinations\/([^/]+)(\/([^/]+))?$/.exec(p))) { act = m[3] ? 'destination.' + m[3] : method === 'DELETE' ? 'destination.remove' : 'destination.change'; target = decodeURIComponent(m[1]); }
    else if (p === '/api/connections') { target = body.name || String(body.url || '').replace(/^https?:\/\//, ''); act = was.conn ? 'connection.signin' : 'connection.add'; f = { kind: body.kind || 'vsphere', address: body.url }; }
    else if ((m = /^\/api\/connections\/([^/]+)(\/(.+))?$/.exec(p))) { act = !m[3] ? (method === 'DELETE' ? 'connection.remove' : 'connection.change') : /^scp\/pools\//.test(m[3]) ? 'scp.link' : 'connection.' + m[3].replace(/\//g, '.'); target = decodeURIComponent(m[1]); }
    else if (p === '/api/options') { act = 'settings.change'; f = { set: body }; }
    else if (p === '/api/enroll/renew') act = 'enroll.renew';
    else if ((m = /^\/api\/nodes\/([^/]+)$/.exec(p)) && method === 'DELETE') { act = 'node.remove'; target = m[1]; }
    this.audit.unshift({ at: iso(Date.now()), actor: this.session ? this.session.name : 'admin', action: act, target: target, remote: '192.0.2.10:51234', result: err ? (err.message || 'HTTP ' + (err.status || 400)) : '', f: f });
  };
  // ------------------------------------------------- application groups
  // The machines of one service, cut over together (docs: application
  // groups). The answers have the manager's shapes; the cutover is played:
  // every final copy first, no new VM started until all are in, then the
  // tiers one after another.
  var GROUP_NAME = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/, GROUP_TIERS = 20;
  W.groupsSeed = function () {
    if (this.appGroups) return;
    this.appGroups = {};
    var self = this, jobs = vals(this.jobs).sort(function (a, b) { return a.id < b.id ? -1 : 1; });
    var mk = function (name, note) {
      return (self.appGroups[name] = { name: name, note: note, account: '', tier_wait_seconds: 0, hold_after_minutes: 0, cutover_plan: null, plan_wait: '', plan_missed: null, created: iso(Date.now() - 5 * D) });
    };
    // Only at the size of a real migration: the small demo keeps its
    // machines as they are (make a group there to see one).
    if (jobs.length < 100) return;
    var free = function (st) { return jobs.filter(function (j) { var s = self.nodes[j.source_node], r = self.nodes[j.receiver]; return j.state === st && !j.app_group && !j.paused && !j.cutover_plan && s && s.online && r && r.online; }); };
    var ready = free('synced').slice(-7), copying = free('syncing').slice(-1);
    if (ready.length < 7) return;
    mk('erp-shop', 'the shop: database, two application servers, web');
    [1, 2, 2, 3].forEach(function (tier, i) { ready[i].app_group = 'erp-shop'; ready[i].app_tier = tier; });
    mk('crm-portal', 'customer portal');
    [1, 2, 2].forEach(function (tier, i) { ready[4 + i].app_group = 'crm-portal'; ready[4 + i].app_tier = tier; });
    if (copying[0]) { copying[0].app_group = 'crm-portal'; copying[0].app_tier = 3; }
  };
  W.groupJobs = function (name) {
    var self = this;
    return Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) { return j.app_group === name; })
      .sort(function (a, b) { return (a.app_tier || 1) - (b.app_tier || 1) || (a.name < b.name ? -1 : a.name > b.name ? 1 : 0); });
  };
  W.groupSees = function (g, js) {
    if (!this.limited()) return true;
    if (!js.length) return g.account === this.session.name;
    var seen = {};
    this.visibleRows(this.machineRowsAll()).forEach(function (r) { seen[r.id] = true; });
    return js.every(function (j) { return seen[j.id]; });
  };
  function groupCounts(js) {
    var c = { machines: 0, tiers: 0, ready: 0, copying: 0, done: 0, problems: 0 };
    js.forEach(function (j) {
      c.machines++; c.tiers = Math.max(c.tiers, j.app_tier || 1);
      if (j.state === 'done') c.done++; else if (j.state === 'synced') c.ready++; else if (j.state === 'failed') c.problems++; else c.copying++;
    });
    return c;
  }
  function cutActive(c) { return !!c && !c.ended; }
  function groupState(g, c) {
    if (cutActive(g._cut) && g._cut.hold) return 'held';
    if (cutActive(g._cut)) return 'cutting-over';
    if (!c.machines) return 'empty';
    if (c.done === c.machines) return 'done';
    if (c.ready + c.done === c.machines) return c.done ? 'partly-done' : 'ready';
    if (!c.copying && c.problems) return 'stopped';
    return 'copying';
  }
  // partOf: where a machine stands in the group's cutover (the manager's memberStatus).
  function partOf(c, mem, j) {
    if (mem.note && mem.left) return 'left-out';
    if (c.phase === 'given-up') return 'given-up';
    if (mem.up) return 'up';
    if (j.state === 'done') return 'started';
    if (j.state === 'failed') return 'failed';
    if (j.group_wait) return mem.told ? 'source-told' : 'ready';
    return 'final-copy';
  }
  W.groupCutView = function (g) {
    var c = g._cut, self = this;
    if (!c) return null;
    var v = { id: c.id, asked: c.asked, by: c.by, phase: c.phase, active: cutActive(c), tier: c.tier, tiers: c.tiers, hold: c.hold ? clone(c.hold) : null, ended: c.ended || null, why: c.why || '', decisions: c.decisions.slice(),
      machines: 0, ready: 0, started: 0, up: 0, failed: 0, left_out: 0 };
    Object.keys(c.members).forEach(function (id) {
      var j = self.jobs[id], mem = c.members[id];
      if (!j) return;
      var st = partOf(c, mem, j);
      if (st === 'left-out') { v.left_out++; return; }
      v.machines++;
      if (st === 'ready' || st === 'source-told') v.ready++; else if (st === 'started') v.started++; else if (st === 'up') { v.started++; v.up++; } else if (st === 'failed') v.failed++;
    });
    return v;
  };
  W.groupPublic = function (g) { var x = {}; Object.keys(g).forEach(function (k) { if (k.charAt(0) !== '_') x[k] = g[k]; }); return clone(x); };
  W.groupNotReady = function (g, js) {
    var self = this, out = [], open = 0;
    js.forEach(function (j) {
      if (j.state === 'done') return;
      open++;
      var s = self.nodes[j.source_node], r = self.nodes[j.receiver], why = '';
      if (j.paused) why = 'it is paused: resume it first';
      else if (j.state !== 'synced') why = j.state === 'failed' ? 'its last copy failed: ' + (j.detail || 'see its record') : j.state === 'syncing' ? 'a copy of it is running: wait until it is in sync' : 'it has no finished copy yet';
      else if (!s || !s.online) why = 'the source is not reporting in';
      else if (!r || !r.online) why = 'its new VM is not reporting in';
      if (why) out.push({ id: j.id, name: j.name, reason: why });
    });
    if (!open) out.push({ id: '', name: g.name, reason: js.length ? 'every machine of the group is cut over already' : 'the group has no machines' });
    return out;
  };
  W.groupDetail = function (g) {
    var self = this, js = this.groupJobs(g.name), c = groupCounts(js), sources = { keep: 0, disconnect: 0, shutdown: 0 }, cut = g._cut;
    var members = js.map(function (j) {
      var after = j.source_after || (j.shutdown_source ? 'shutdown' : 'keep'), mem = cut && cut.members[j.id];
      if (j.state !== 'done') sources[after] = (sources[after] || 0) + 1;
      return { id: j.id, name: j.name, tier: j.app_tier || 1, state: j.state, status: mem ? partOf(cut, mem, j) : '', note: mem ? mem.note || '' : '', up_how: mem ? mem.up_how || '' : '', skipped: false,
        source_after: after, source_first: false, wave: j.wave || '', detail: String(j.detail || '').slice(0, 300) };
    });
    return { group: this.groupPublic(g), state: groupState(g, c), counts: c, members: members, sources: sources, not_ready: cutActive(cut) ? [] : this.groupNotReady(g, js), cutover: this.groupCutView(g) };
  };
  W.groupsHeld = function () {
    var self = this;
    return vals(this.appGroups || {}).filter(function (g) { return cutActive(g._cut) && g._cut.hold && self.groupSees(g, self.groupJobs(g.name)); })
      .map(function (g) { var h = g._cut.hold; return { name: g.name, since: h.at, why: h.why, machine: h.name, text: h.text }; })
      .sort(function (a, b) { return a.since < b.since ? -1 : a.since > b.since ? 1 : a.name < b.name ? -1 : 1; }).slice(0, 20);
  };
  W.groupWho = function () { return this.session ? this.session.name : 'an admin'; };
  // groupAssign: as the manager's set-app-group: "" takes the machine out.
  W.groupAssign = function (j, name, tier) {
    if (j.app_group && cutActive((this.appGroups[j.app_group] || {})._cut)) throw fail('application group ' + j.app_group + ' is being cut over: its machines stay as they are until that is over');
    if (!name) { delete j.app_group; delete j.app_tier; return; }
    var g = this.appGroups[name];
    if (!g) throw fail('no such application group: ' + name);
    if (cutActive(g._cut)) throw fail('application group ' + name + ' is being cut over: its machines stay as they are until that is over');
    if (j.state === 'done' || j.state === 'cutover') throw fail('the cutover has started or is over');
    if (tier < 0 || tier > GROUP_TIERS) throw fail('a tier is a number from 1 to ' + GROUP_TIERS);
    j.app_tier = tier || (j.app_group === name ? j.app_tier : 0) || 1;
    j.app_group = name;
  };
  W.groupCutStart = function (g) {
    var self = this, js = this.groupJobs(g.name), miss = this.groupNotReady(g, js);
    if (miss.length) { var e = fail('application group ' + g.name + ' cannot be cut over yet: ' + miss.length + ' of its machines are not ready', 409); e.body = { refused: miss, action: 'cutover', group: g.name }; throw e; }
    var c = groupCounts(js);
    g._cut = { id: 'gc' + Date.now().toString(36), asked: iso(Date.now()), by: this.groupWho(), phase: 'final-copies', tier: c.tiers, tiers: c.tiers, hold: null, ended: null, why: '', decisions: [], members: {} };
    g.cutover_plan = null; g.plan_wait = ''; g.plan_missed = null;
    js.forEach(function (j) {
      if (j.state === 'done') return;
      g._cut.members[j.id] = { tier: j.app_tier || 1 };
      self.startPass(j, true);
      self.jobLog(j, Date.now(), 'cutover of application group ' + g.name + ': this machine\'s final copy starts; its new VM is started with the group');
    });
  };
  // A member's final copy and adaptation are done: it waits for its group.
  var groupBaseFinish = W.finishCutover;
  W.finishCutover = function (j) {
    var g = j.app_group && (this.appGroups || {})[j.app_group], c = g && g._cut;
    if (cutActive(c) && c.members[j.id] && !c.members[j.id].started && !c.members[j.id].left) {
      j.group_wait = { since: iso(Date.now()), switched: true };
      j.detail = 'ready: waits for the other machines of application group ' + g.name;
      this.jobLog(j, Date.now(), 'switched to its own disks, not started: waits for the other machines of application group ' + g.name);
      return;
    }
    return groupBaseFinish.apply(this, arguments);
  };
  W.groupsTick = function () {
    var self = this, now = Date.now(), dirty = false;
    vals(this.appGroups || {}).forEach(function (g) {
      // A planned cutover whose time has come.
      if (g.cutover_plan && !cutActive(g._cut) && Date.parse(g.cutover_plan) <= now) {
        try { self.groupCutStart(g); } catch (e) { g.plan_missed = { at: g.cutover_plan, why: e.message, when: iso(now) }; g.cutover_plan = null; }
        dirty = true;
      }
      var c = g._cut;
      if (!cutActive(c) || c.hold) return;
      var ids = Object.keys(c.members).filter(function (id) { return self.jobs[id] && !c.members[id].left; });
      var inTier = function (t) { return ids.filter(function (id) { return c.members[id].tier === t; }); };
      if (c.phase === 'final-copies') {
        var bad = ids.filter(function (id) { return self.jobs[id].state === 'failed'; })[0];
        if (bad) {
          var bj = self.jobs[bad];
          c.hold = { at: iso(now), why: 'member-failed', job: bad, name: bj.name, text: bj.detail || 'its cutover did not go on: the machine\'s log says why', choices: ['retry', 'start-good', 'give-up'] };
          dirty = true; return;
        }
        if (ids.every(function (id) { return self.jobs[id].group_wait; })) { c.phase = 'sources-off'; c.tier = c.tiers; dirty = true; }
        return;
      }
      if (c.phase === 'sources-off') {
        // One tier a second, the last tier first.
        inTier(c.tier).forEach(function (id) { var j = self.jobs[id]; if ((j.source_after || (j.shutdown_source ? 'shutdown' : 'keep')) !== 'keep') c.members[id].told = true; });
        if (c.tier > 1) c.tier--; else { c.phase = 'starting'; c.tier = 1; c._at = 0; }
        dirty = true; return;
      }
      if (c.phase === 'starting') {
        var tier = inTier(c.tier);
        if (!c._at) {
          tier.forEach(function (id) { var j = self.jobs[id]; c.members[id].started = iso(now); delete j.group_wait; groupBaseFinish.call(self, j); });
          c._at = now; dirty = true; return;
        }
        if (now - c._at < 3000) return;
        tier.forEach(function (id) { c.members[id].up = iso(now); c.members[id].up_how = 'its guest tools answer'; });
        c._at = 0; dirty = true;
        if (c.tier < c.tiers) { c.tier++; return; }
        c.phase = 'done'; c.ended = iso(now);
      }
    });
    if (dirty) this.changed();
  };
  var groupBaseTick = W.tick;
  W.tick = function () { groupBaseTick.apply(this, arguments); this.groupsTick(); };
  W.groupsHandle = function (name, action, method, body) {
    this.groupsSeed();
    var self = this, G = this.appGroups, who = this.groupWho();
    var check = function (b) {
      if (!GROUP_NAME.test(String(b.name || ''))) throw fail('an application group needs a name of letters, digits, . _ - (at most 64, no spaces)');
      if (b.tier_wait_seconds < 0 || b.tier_wait_seconds > 3600) throw fail('tier_wait_seconds: 0 to 3600');
      if (b.hold_after_minutes < 0 || b.hold_after_minutes > 1440) throw fail('hold_after_minutes: 0 to 1440');
    };
    if (!name) {
      if (method === 'GET') {
        return { groups: vals(G).map(function (g) { var js = self.groupJobs(g.name); return { g: g, js: js }; }).filter(function (x) { return self.groupSees(x.g, x.js); })
          .map(function (x) { var c = groupCounts(x.js); return Object.assign(self.groupPublic(x.g), { state: groupState(x.g, c), counts: c, cutover: self.groupCutView(x.g) }); })
          .sort(function (a, b) { return a.name < b.name ? -1 : 1; }) };
      }
      if (method !== 'POST') throw fail('GET or POST', 405);
      check(body);
      if (G[body.name]) throw fail('there is already an application group called "' + body.name + '"', 409);
      G[body.name] = { name: body.name, note: String(body.note || ''), account: this.limited() ? this.session.name : '', tier_wait_seconds: +body.tier_wait_seconds || 0, hold_after_minutes: +body.hold_after_minutes || 0,
        cutover_plan: null, plan_wait: '', plan_missed: null, created: iso(Date.now()) };
      this.changed();
      return this.groupPublic(G[body.name]);
    }
    var g = G[name];
    if (!g || !this.groupSees(g, this.groupJobs(name))) throw fail('no such application group: ' + name, 404);
    var active = cutActive(g._cut);
    if (!action) {
      if (method === 'GET') return this.groupDetail(g);
      if (method === 'DELETE') {
        if (active) throw fail('application group ' + name + ' is being cut over: it cannot be removed now');
        var had = this.groupJobs(name);
        had.forEach(function (j) { delete j.app_group; delete j.app_tier; });
        delete G[name]; this.changed();
        return { ok: true, machines: had.length };
      }
      if (method !== 'PUT') throw fail('GET, PUT or DELETE', 405);
      check(Object.assign({}, body, { name: name }));
      g.note = String(body.note || ''); g.tier_wait_seconds = +body.tier_wait_seconds || 0; g.hold_after_minutes = +body.hold_after_minutes || 0;
      this.changed();
      return this.groupPublic(g);
    }
    if (method !== 'POST') throw fail('POST', 405);
    var out = { action: action, group: name, done: [], refused: [] };
    var each = function (ids, fn) {
      arr(ids).forEach(function (id) {
        var j = self.jobs[id];
        try { if (!j) throw fail('no such machine'); fn(j); out.done.push(id); } catch (e) { out.refused.push({ id: id, name: j ? j.name : id, reason: e.message }); }
      });
    };
    switch (action) {
      case 'rename':
        if (!GROUP_NAME.test(String(body.to || ''))) throw fail('an application group needs a name of letters, digits, . _ - (at most 64, no spaces)');
        if (G[body.to]) throw fail('there is already an application group called "' + body.to + '"', 409);
        if (active) throw fail('application group ' + name + ' is being cut over: it cannot be renamed now');
        var moved = this.groupJobs(name);
        moved.forEach(function (j) { j.app_group = body.to; });
        delete G[name]; g.name = body.to; G[body.to] = g;
        out.group = body.to; out.name = body.to; out.was = name; out.machines = moved.length;
        break;
      case 'add': each(body.ids, function (j) { self.groupAssign(j, name, +body.tier || 0); }); break;
      case 'set-tier':
        if (!(body.tier >= 1 && body.tier <= GROUP_TIERS)) throw fail('a tier is a number from 1 to ' + GROUP_TIERS);
        each(body.ids, function (j) { if (j.app_group !== name) throw fail('it is not in application group ' + name); self.groupAssign(j, name, +body.tier); });
        break;
      case 'remove': each(body.ids, function (j) { if (j.app_group !== name) throw fail('it is not in application group ' + name); self.groupAssign(j, '', 0); }); break;
      case 'cutover':
        if (active) throw fail('application group ' + name + ' is being cut over already');
        this.groupCutStart(g);
        out.done = Object.keys(g._cut.members); out.cutover = this.groupCutView(g);
        break;
      case 'plan':
        if (active) throw fail('application group ' + name + ' is being cut over already');
        if (!body.at) { g.cutover_plan = null; g.plan_wait = ''; g.plan_missed = null; break; }
        if (isNaN(Date.parse(body.at)) || Date.parse(body.at) < Date.now() - 60000) throw fail('the time of a planned cutover is in the future');
        g.cutover_plan = iso(Date.parse(body.at)); g.plan_wait = ''; g.plan_missed = null; out.at = g.cutover_plan;
        break;
      case 'retry': case 'start-good': case 'give-up':
        var c = g._cut;
        if (!active || (action !== 'give-up' && !c.hold)) throw fail('the group\'s cutover is not held: there is nothing to ' + (action === 'retry' ? 'try again' : 'decide'));
        if (action === 'give-up' && c.phase !== 'final-copies') throw fail('new VMs of the group are started already: this cutover cannot be given up any more');
        var ids = Object.keys(c.members).filter(function (id) { return self.jobs[id] && !c.members[id].left; });
        if (action === 'retry') {
          ids.forEach(function (id) { var j = self.jobs[id]; if (j.state === 'failed') self.startPass(j, true); });
          c.decisions.push(who + ': try again'); c.hold = null;
        } else if (action === 'start-good') {
          var left = ids.filter(function (id) { return self.jobs[id].state === 'failed'; });
          left.forEach(function (id) { c.members[id].left = true; c.members[id].note = 'left out by ' + who + ': it was not ready (member-failed)'; });
          c.decisions.push(who + ': start the ones that are good, without ' + left.map(function (id) { return self.jobs[id].name; }).join(', ')); c.hold = null;
        } else {
          ids.forEach(function (id) {
            var j = self.jobs[id], lp = j.passes[j.passes.length - 1];
            if (j.state === 'done') return;
            if (lp && lp.final) lp.given_up = true;
            delete j.group_wait; j.progress = null; delete j._speed; delete j._finAt; delete j.adapting;
            j.state = 'failed'; j.detail = 'the cutover of application group ' + name + ' was given up by ' + who + ': no new VM was started; the copies are kept';
            self.jobLog(j, Date.now(), j.detail);
          });
          c.decisions.push(who + ': give up this cutover'); c.hold = null; c.phase = 'given-up'; c.ended = iso(Date.now()); c.why = 'given up by ' + who;
        }
        out.cutover = this.groupCutView(g);
        break;
      default: throw fail('no such action: ' + action, 404);
    }
    this._rowsClean = false;
    this.changed();
    return out;
  };

  W.netSeed = function () {
    if (this.net) return;
    this.net = { managed: true, settings: { net: 'static', ip: '192.0.2.50/24', gw: '192.0.2.1', dns: '192.0.2.53 192.0.2.54', nic: 'ens192' },
      addresses: [{ nic: 'ens192', mac: '00:50:56:00:00:2a', addr: '192.0.2.50/24' }], gateway: '192.0.2.1', dns: ['192.0.2.53', '192.0.2.54'], kept: true };
  };

  // ------------------------------------------------------------ routes
  var READ_OK = /^\/api\/(me|events|machines|summary|waves(\/[^/]+)?|app-groups(\/[^/]+)?|connections|jobs\/[^/]+|jobs\/batch(\/[^/]+)?|capabilities|auth|enroll)$/;
  var baseHandle = W.handle;
  W.handle = function (path, o) {
    var url = path.split('?'), p = url[0], q = {}, method = o.method || 'GET', body = o.body || {}, m, self = this;
    if (typeof body === 'string') { try { body = JSON.parse(body); } catch (e) { body = {}; } }
    (url[1] || '').split('&').forEach(function (kv) { var x = kv.split('='); if (x[0]) q[decodeURIComponent(x[0])] = decodeURIComponent((x[1] || '').replace(/\+/g, ' ')); });
    // An older manager (?demo=1&old=1): none of the newer calls.
    if (this.old) this.oldCut();
    if (this.old && /^\/api\/(capabilities|machines|summary|waves|app-groups|me|accounts|archive|audit|backup|restore|manager\/network|mappings|plans)/.test(p)) throw fail('404 page not found', 404);
    if (p === '/api/login' && body.name) {
      this.accountsSeed();
      var a = this.accounts[String(body.name).trim()];
      if (!a || a.disabled || !body.password || /wrong/.test(body.password)) { this.auditPush('POST', p, { status: 401 }); throw fail('wrong name or password', 401); }
      this.session = a; this.sessionEnds = Date.now() + 12 * H; this.auth.signedIn = true; this._seenRows = null;
      return { token: 'demo-session-' + a.name, expires: iso(this.sessionEnds), account: clone(a) };
    }
    if (p === '/api/login' && this.session) { this.session = null; this._seenRows = null; }
    if (p === '/api/logout') { this.session = null; this._seenRows = null; }
    if (this.session && this.sessionEnds && Date.now() > this.sessionEnds) { this.session = null; this.auth.signedIn = false; throw fail('your session ended: sign in again', 401); }
    if (p === '/api/auth') { var au = baseHandle.call(this, path, o); au.accounts = !!(this.accounts && Object.keys(this.accounts).length); return au; }
    if (!this.auth.signedIn || !/^\/api\//.test(p) || /^\/api\/(login|logout|auth|setup)$/.test(p)) return baseHandle.call(this, path, o);
    // Whether what the call names was there before it: an add or a change.
    var was = method === 'GET' || !body ? null : { dest: !!(this.dests || {})[body.name], conn: !!(this.conns || {})[body.name || String(body.url || '').replace(/^https?:\/\//, '')] };
    try {
      var r = this.opsHandle(p, q, method, body, path, o);
      if (method !== 'GET' && p !== '/api/mappings/resolve') this.auditPush(method, p, null, body, was);
      return r;
    } catch (e) {
      if (method !== 'GET' && e.status !== 404 && p !== '/api/mappings/resolve') this.auditPush(method, p, e, body, was);
      throw e;
    }
  };
  W.opsHandle = function (p, q, method, body, path, o) {
    var m, self = this, s = this.session, lim = this.limited();
    if (lim) {
      // Operators read the VMs and the tree of the connections in their scope (round 5).
      if (method === 'GET' && (m = /^\/api\/connections\/([^/]+)\/(vms|tree)$/.exec(p))) {
        var cn0 = decodeURIComponent(m[1]), c0 = this.conns[cn0];
        if (!c0 || !(has(s.scope.connections, cn0) || c0.account === s.name)) throw fail('no such connection', 404);
      } else if (method === 'GET' && p === '/api/state' && String(q.jobs) === '0') {
        // The shell of a named account (scopedshell.go): what is in its
        // scope, and the destinations its machines go to.
        var full = this.state(), used = {}, sc = s.scope;
        this.visibleRows(this.machineRowsAll()).forEach(function (r) { if (r.destination) used[r.destination] = 1; });
        return { scoped: true, nodes: [], jobs: [], platforms: full.platforms, options: full.options, now: full.now,
          connections: full.connections.filter(function (c) { return has(sc.connections, c.name) || c.account === s.name; }),
          destinations: full.destinations.filter(function (d) { return has(sc.destinations, d.name) || used[d.name]; }).map(function (d) {
            var o = { name: d.name, driver: d.driver }; if (d.check) o.check = d.check; if (!has(sc.destinations, d.name)) o.seen_only = true; return o;
          }) };
      } else if (method === 'GET' && (m = /^\/api\/nodes(?:\/([^/]+))?$/.exec(p)) && s.role === 'operator') {
        if (!m[1] && String(q.free) !== '1') throw this.mayNot('list the machines that have a migration here (add free=1)');
        var mine = function (n) { return n.kind === 'agent' && (n.connection || (n.origin || {}).connection ? has(sc0.connections, n.connection || n.origin.connection) : n.account === s.name); }, sc0 = s.scope;
        var got = baseHandle.call(this, path, o);
        if (m[1]) { if (!mine(got)) throw fail('no such node', 404); return got; }
        got.nodes = (got.nodes || []).filter(function (n) { return mine(self.nodes[n.id] || n); }); got.total = got.nodes.length;
        return got;
      } else if (method === 'GET' && !READ_OK.test(p)) throw this.mayNot(p === '/api/state' ? 'read the whole state (it is for admins)' : 'read ' + p);
      if (method !== 'GET' && s.role === 'read-only') throw this.mayNot('change anything (read-only)');
      if (method !== 'GET' && !/^\/api\/(machines\/act|jobs(\/batch)?|jobs\/[^/]+\/[a-z-]+|waves\/[^/]+\/[a-z-]+|app-groups(\/[^/]+(\/[a-z-]+)?)?|mappings\/resolve)$/.test(p)) throw this.mayNot(/^\/api\/waves/.test(p) ? 'change waves themselves (admins do)' : 'do this (admins do)');
      if ((m = /^\/api\/waves\/([^/]+)/.exec(p)) && !this.mayWave(decodeURIComponent(m[1]))) throw fail('no such wave', 404);
      if ((m = /^\/api\/jobs\/([^/]+)$/.exec(p)) && m[1] !== 'batch' && !this.visibleRows(this.machineRowsAll()).some(function (r) { return r.id === m[1]; })) throw fail('no such job', 404);
    }
    if (p === '/api/capabilities') return { version: W.VERSION, features: FEATURES.slice() };
    if (p === '/api/me') return this.me();
    if (p === '/api/connections' && method === 'GET') {
      var cs = this.state().connections;
      if (lim) cs = cs.filter(function (c) { return has(s.scope.connections, c.name) || c.account === s.name; });
      return { connections: cs };
    }
    var cm = /^\/api\/connections\/([^/]+)$/.exec(p);
    if (cm && method === 'GET') {
      var cn = decodeURIComponent(cm[1]), one = this.state().connections.filter(function (c) { return c.name === cn; })[0];
      if (!one || lim && !(has(s.scope.connections, one.name) || one.account === s.name)) throw fail('no such connection', 404);
      return one;
    }
    // Application groups.
    if ((m = /^\/api\/app-groups(?:\/([^/]+))?(?:\/([a-z-]+))?$/.exec(p))) return this.groupsHandle(m[1] ? decodeURIComponent(m[1]) : '', m[2] || '', method, body);
    // Waves.
    if (p === '/api/waves' && method === 'GET') return { waves: this.wavesList() };
    if (p === '/api/waves' && method === 'POST') {
      this.waves = this.waves || {};
      if (this.waves[body.name]) throw fail('a wave called ' + body.name + ' exists already', 409);
      this.checkWave(body);
      this.waves[body.name] = Object.assign({ interval_min: 0, max_copies: 0, limit_mbps: 0, target: null, source_after: 'keep', note: '' }, clone(body), { created: iso(Date.now()) });
      this.changed();
      return this.waveView(this.waves[body.name], this.machineRows());
    }
    if ((m = /^\/api\/waves\/([^/]+)(\/([^/]+))?$/.exec(p))) {
      var wn = decodeURIComponent(m[1]), w = (this.waves || {})[wn];
      if (!w) throw fail('no such wave', 404);
      if (m[3] === 'rename' && method === 'POST') return this.waveRename(w, body.to);
      if (m[3] && method === 'POST') return this.waveAction(w, m[3], body);
      if (method === 'GET') {
        var srcs = { keep: 0, disconnect: 0, shutdown: 0 };
        this.waveJobs(wn).forEach(function (id) { var j = self.jobs[id]; if (j.state !== 'done') srcs[j.source_after || 'keep']++; });
        return Object.assign(this.waveView(w, this.machineRows()), { jobs: this.waveJobs(wn), own: this.waveOwn(w), sources: srcs });
      }
      if (method === 'PUT') {
        this.checkWave(Object.assign({}, body, { name: wn }));
        var nw = this.waves[wn] = Object.assign(clone(body), { name: wn, created: w.created });
        // As the manager: a planned cutover that lay in the old window and
        // is outside the new one is cancelled.
        var inWin = function (x, at) { return (!x.window_start || at >= Date.parse(x.window_start)) && (!x.window_end || at <= Date.parse(x.window_end)); };
        var dropped = 0;
        this.waveJobs(wn).forEach(function (id) {
          var j = self.jobs[id], at = j && j.cutover_plan ? Date.parse(j.cutover_plan) : 0;
          if (!at || j.state === 'done' || j.state === 'cutover' || !inWin(w, at) || inWin(nw, at)) return;
          delete j.cutover_plan; dropped++;
        });
        var applied = this.waveReapply(w, nw);
        this._rowsClean = false; this.changed();
        var out = this.waveView(nw, this.machineRows());
        if (dropped) out.plans_cancelled = dropped;
        out.applied = applied;
        return out;
      }
      if (method === 'DELETE') {
        var left = this.waveJobs(wn).filter(function (id) { return self.jobs[id].state !== 'done'; });
        if (left.length) throw fail('wave ' + wn + ' still has ' + left.length + ' machines not cut over: take them out first');
        delete this.waves[wn]; this.changed(); return { ok: true };
      }
    }
    // Accounts.
    if (p === '/api/accounts') {
      this.accountsSeed();
      // sessions: open sign-ins (the one signed in here, and what the demo says are open elsewhere).
      if (method === 'GET') { var sess = this.acctSessions || {}, me = s ? s.name : ''; return { accounts: vals(this.accounts).map(function (a) { var c = clone(a), n = (sess[a.name] || 0) + (a.name === me ? 1 : 0); if (n) c.sessions = n; return c; }).sort(function (a, b) { return a.name < b.name ? -1 : 1; }) }; }
      if (method === 'POST') {
        if (!/^[a-z0-9][a-z0-9._-]{0,31}$/.test(body.name || '')) throw fail('a name has 1 to 32 small letters, digits, dots, dashes or underscores');
        if (this.accounts[body.name]) throw fail('an account called ' + body.name + ' exists already', 409);
        if (String(body.password || '').length < 12) throw fail('the password needs at least 12 characters');
        if (['admin', 'operator', 'read-only'].indexOf(body.role) < 0) throw fail('role is admin, operator or read-only');
        this.accounts[body.name] = { name: body.name, role: body.role, disabled: false, created: iso(Date.now()), created_by: s ? s.name : 'admin', scope: clone(body.scope || {}) };
        this.changed(); return clone(this.accounts[body.name]);
      }
    }
    if ((m = /^\/api\/accounts\/([^/]+)\/signout$/.exec(p)) && method === 'POST') {
      this.accountsSeed();
      var sn = decodeURIComponent(m[1]);
      if (!this.accounts[sn]) throw fail('no account "' + sn + '"', 404);
      var ended = ((this.acctSessions || {})[sn] || 0) + (s && s.name === sn ? 1 : 0);
      if (this.acctSessions) delete this.acctSessions[sn];
      if (s && s.name === sn) { this.session = null; this._seenRows = null; }
      this.changed(); return { ok: true, signed_out: ended };
    }
    if ((m = /^\/api\/accounts\/([^/]+)$/.exec(p))) {
      this.accountsSeed();
      var an = decodeURIComponent(m[1]), ac = this.accounts[an];
      if (!ac) throw fail('no such account', 404);
      if (method === 'DELETE') { delete this.accounts[an]; this.changed(); return { ok: true }; }
      if (method === 'PUT') {
        if (body.password != null && body.password !== '' && String(body.password).length < 12) throw fail('the password needs at least 12 characters');
        if (body.role) ac.role = body.role;
        if (body.scope) ac.scope = clone(body.scope);
        if (typeof body.disabled === 'boolean') ac.disabled = body.disabled;
        this.changed(); return clone(ac);
      }
      return clone(ac);
    }
    // Housekeeping.
    if (p === '/api/archive' && method === 'GET') {
      var aq = String(q.q || '').toLowerCase(), list = this.archiveList().filter(function (x) { return (!aq || (x.name + ' ' + x.id + ' ' + x.destination + ' ' + x.source).toLowerCase().indexOf(aq) >= 0) && (!q.wave || x.wave === q.wave); });
      var off = +q.offset || 0, lim2 = Math.min(1000, +q.limit || 100);
      return { total: list.length, items: list.slice(off, off + lim2) };
    }
    if (p === '/api/archive/run' && method === 'POST') return { archived: 0 };
    if (p === '/api/restore' && method === 'POST') {
      if (!body || body.format !== 'hcimig-backup/1') throw fail('this is not an hcimig backup file (format "' + ((body && body.format) || '') + '", expected "hcimig-backup/1")');
      if (body.manager_id && body.manager_id !== W.MANAGER_ID && !(body.state && body.state.manager_id === body.manager_id)) throw fail('the manager id in the file (' + body.manager_id + ') does not match the one in its state');
      this.restoreStaged = { manager_id: body.manager_id || W.MANAGER_ID, at: iso(Date.now()) };
      return { ok: true, manager_id: body.manager_id || W.MANAGER_ID, jobs: (body.state && body.state.jobs || []).length, archived: (body.archive || []).length, signins: body.signins ? Object.keys(body.signins).length : 0, applies: 'at the next start of the manager: restart it now' };
    }
    if (p === '/api/audit' && method === 'GET') {
      this.auditSeed();
      var lim3 = Math.min(1000, +q.limit || 200);
      // Filters and pages as docs/api.md (GET /api/audit): actor, action_prefix, since, until, before.
      var got = this.audit.filter(function (x) {
        return (!q.target || x.target === q.target) && (!q.action || x.action === q.action) && (!q.actor || x.actor === q.actor) &&
          (!q.action_prefix || x.action.indexOf(q.action_prefix) === 0) && (!q.since || x.at >= q.since) && (!q.until || x.at <= q.until) && (!q.before || x.at < q.before);
      });
      var page3 = got.slice(0, lim3);
      return { entries: page3, next_before: got.length > lim3 ? page3[page3.length - 1].at : '' };
    }
    if (p === '/api/manager/network') {
      this.netSeed();
      if (method === 'PUT') {
        if (this.net.pending) throw fail('a change is waiting for its confirmation: confirm it or wait until it is rolled back', 409);
        if (body.net === 'dhcp' && body.dns) throw fail('with DHCP the DNS server comes from DHCP');
        if (body.ip && !/^\d+\.\d+\.\d+\.\d+\/\d+$/.test(body.ip)) throw fail('the address is an IPv4 address with its prefix, such as 192.0.2.50/24');
        if (body.dns && !String(body.dns).trim().split(/\s+/).every(function (x) { return /^\d+\.\d+\.\d+\.\d+$/.test(x); })) throw fail('each DNS server is an IPv4 address, separated by spaces');
        var before = clone(this.net.settings), next = Object.assign(clone(before), body);
        this.net.pending = { settings: next, before: before, rolls_back_at: iso(Date.now() + 60000) };
        this.net.settings = next;
        if (next.dns) this.net.dns = String(next.dns).trim().split(/\s+/);
        return { applied: true, rolls_back_at: this.net.pending.rolls_back_at, confirm: '/api/manager/network/confirm' };
      }
      return Object.assign(clone(this.net), this.net.pending ? { pending: { settings: this.net.pending.settings, rolls_back_at: this.net.pending.rolls_back_at } } : {});
    }
    if (p === '/api/manager/network/confirm' && method === 'POST') {
      this.netSeed();
      if (!this.net.pending) throw fail('there is no change waiting for its confirmation', 409);
      this.net.pending = null; return { ok: true, kept: true };
    }
    // The ceilings (collectorupdate.go ceilingsView): 0 is back to the default.
    if (p === '/api/options' && method === 'POST' && CEIL.some(function (c) { return body[c[0]] != null; })) {
      var self2 = this, co = this.options.ceil || (this.options.ceil = {});
      CEIL.forEach(function (c) {
        if (body[c[0]] == null) return;
        var n = +body[c[0]];
        if (!(n >= 0 && n <= c[2]) || Math.floor(n) !== n) throw fail((c[4] || 'the most ') + c[3] + ': a number from 1 to ' + c[2] + ', or 0 for the default');
        if (n) co[c[0]] = n; else delete co[c[0]];
      });
      self2.changed();
      return this.optionsNow();
    }
    if (p === '/api/options' && method === 'POST' && (body.time_zone != null || body.archive_after_days != null)) {
      if (body.time_zone != null) {
        var tz = String(body.time_zone);
        if (tz && !/^[A-Z][A-Za-z_]+(\/[A-Za-z_+-]+)+$|^UTC$|^[+-]\d\d:\d\d$/.test(tz)) throw fail('unknown time zone "' + tz + '": give an IANA name such as Asia/Bangkok, or an offset such as +07:00');
        this.options.time_zone = tz;
      }
      if (body.archive_after_days != null) {
        var d = +body.archive_after_days;
        if (!(d >= 1 && d <= 3650) || Math.floor(d) !== d) throw fail('archive_after_days is a whole number of days from 1 to 3650');
        this.options.archive_after_days = d;
      }
      this.changed();
      return this.optionsNow();
    }
    if (p === '/api/options' && method === 'GET') return this.optionsNow();
    // A job's target after creation.
    if ((m = /^\/api\/jobs\/([^/]+)\/target$/.exec(p)) && method === 'PUT') {
      var tj = this.jobs[m[1]]; if (!tj) throw fail('no such job', 404);
      if (q.remake === '1' && tj.vm) {
        // As the manager: the VM hcimig made is deleted, the machine is as before it was made.
        if (tj.state === 'cutover' || tj.state === 'done') throw fail('the cutover has started or is over: the target cannot change any more');
        if (tj.state === 'syncing') throw fail('a copy is running: stop it or wait for it, then make the new VM again');
        if (this.isManual(tj)) throw fail('hcimig does not operate this machine\'s destination: delete the VM you made on the platform, remove the machine and set it up again');
        if (body.destination && !this.dests[body.destination]) throw fail('destination "' + body.destination + '" is not configured');
        (this.removedVMs || (this.removedVMs = [])).push(tj.vm.name);
        if (tj.receiver) delete this.nodes[tj.receiver];
        tj.vm = null; tj.receiver = ''; delete tj.made; tj.passes = []; tj.state = 'new'; tj.detail = ''; delete tj.cutover_plan; delete tj.failed_step;
        this.jobLog(tj, Date.now(), 'the new VM was deleted with its disks, as chosen, to be made again with the new target');
      }
      this.setTarget(tj, body);
      this.changed();
      return { id: tj.id, destination: tj.destination, target: tj.target || null };
    }
    // A job, a batch: with a wave.
    if (p === '/api/jobs' && method === 'POST' && body.wave) {
      if (!(this.waves || {})[body.wave]) throw fail('no such wave: ' + body.wave);
      var made = baseHandle.call(this, p, Object.assign({}, o, { body: Object.assign({}, body, { wave: undefined }) }));
      if (made && made.id && this.jobs[made.id]) this.jobs[made.id].wave = body.wave;
      return made;
    }
    if (p === '/api/jobs/batch' && method === 'POST' && body.wave && !(this.waves || {})[body.wave]) throw fail('no such wave: ' + body.wave);
    if (p === '/api/state' && lim) throw this.mayNot('read the whole state (it is for admins)');
    var res = baseHandle.call(this, path, o);
    if (p === '/api/auth' && res) res.accounts = !!(this.accounts && Object.keys(this.accounts).length);
    if (p === '/api/summary' && res) res.waves = this.wavesList().filter(function (w) { return Date.parse(w.window_end) > Date.now(); })
      .map(function (w) { return { name: w.name, window_start: w.window_start, window_end: w.window_end, state: w.state, machines: w.counts.machines,
        to_plan: w.counts.machines - w.counts.done - w.counts.cutting_over, planned: w.counts.planned, planned_at: w.counts.planned_at }; });
    if (p === '/api/summary' && res) { this.groupsSeed(); res.app_groups_held = this.groupsHeld(); }
    if (p === '/api/state' && res && res.options) Object.assign(res.options, { time_zone: this.options.time_zone || '', archive_after_days: this.options.archive_after_days || 30 }, this.ceilingsNow());
    // The shell (jobs=0) and a few named jobs (ids=), as docs/api.md.
    if (p === '/api/state' && res && q.jobs === '0') { var jobsAll = this.jobs; res.jobs = []; res.nodes = res.nodes.filter(function (n) { return (!n.job_id || !jobsAll[n.job_id]) && (n.kind === 'collector' || n.kind === 'hyperv-host'); }).map(function (n) { var c = Object.assign({}, n); delete c.status; return c; }); }
    if (p === '/api/state' && res && q.ids) { var want = q.ids.split(','); res.jobs = res.jobs.filter(function (j) { return want.indexOf(j.id) >= 0; }); }
    if (p === '/api/state' && res && q.slim === '1') res.jobs = res.jobs.map(function (j) { var x = Object.assign({}, j); x.pass_count = (j.passes || []).length; x.last_pass = (j.passes || [])[x.pass_count - 1] || null; delete x.log; delete x.passes; delete x.memo; return x; });
    return res;
  };
  W.machineRowsAll = function () { var s = this.session; this.session = null; try { return this.machineRows(); } finally { this.session = s; } };
  W.optionsNow = function () {
    var r = baseHandle.call(this, '/api/options', { method: 'GET' });
    return Object.assign(r, { time_zone: this.options.time_zone || '', archive_after_days: this.options.archive_after_days || 30 }, this.ceilingsNow());
  };
  // The ceilings as the manager gives them: each value by its key, and the list a page shows.
  var CEIL = [['copies_per_host_max', 4, 16, 'copies at the same time from one host'], ['copies_per_datastore_max', 16, 1000, 'copies at once writing to one datastore'],
    ['copies_per_site_max', 16, 1000, 'copies at once read at one other site'], ['copies_total_max', 100, 10000, 'copies at once in all'],
    ['creates_per_destination_max', 8, 100, 'new VMs created at once on one destination'], ['batch_parallel_max', 32, 500, 'readers a batch add starts at once'],
    ['handover_parallel_max', 8, 100, 'hand-overs to SCP at once'],
    ['source_free_pct', 5, 50, 'per cent of a source datastore kept free while a snapshot is held', 'the '], ['source_free_gib', 10, 100000, 'GiB kept free on a source datastore while a snapshot is held', 'the ']];
  W.ceilingsNow = function () {
    var co = this.options.ceil || {}, out = { ceilings: [] };
    CEIL.forEach(function (c) { out[c[0]] = co[c[0]] || c[1]; out.ceilings.push({ key: c[0], value: co[c[0]] || c[1], default: c[1], max: c[2], set: !!co[c[0]] }); });
    return out;
  };
  W.setTarget = function (j, tg) {
    if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over');
    if (tg.pool) {
      var cn = tg.scp || Object.keys(this.scp || {})[0];
      var n = this.nodes[j.source_node] || {}, mm = n.machine || {};
      var r = this.targetFor({ name: j.name, origin: j.origin || n.origin || {}, cpus: mm.cpus, memory_mb: mm.memory_mb, disk_bytes: 0 }, { rules: [], defaults: {} }, Object.assign({ scp: cn }, tg), {});
      if (!r.target) throw fail(r.problems[0] || 'no target');
      if (r.problems.length) throw fail(r.problems[0]);
      if (j.state !== 'new' && r.target.destination !== j.destination) throw fail('the new VM exists on ' + j.destination + ': its destination stays; choose a pool linked to ' + j.destination);
      j.target = Object.assign({}, r.target, { rule: 'given', group_name: r.target.group || 'Default group' });
      j.destination = r.target.destination; j.scp = { connection: cn, state: 'waiting' };
    } else if (tg.destination) {
      if (!this.dests[tg.destination]) throw fail('destination "' + tg.destination + '" is not configured');
      if (j.state !== 'new' && tg.destination !== j.destination) throw fail('the new VM exists on ' + j.destination + ': its destination stays until it is removed');
      // As the manager: a made VM's datastore is a fact; one that is not given stays.
      var oldDs = (j.target || {}).datastore || '';
      if (j.vm && tg.datastore && tg.datastore !== oldDs) throw fail('the new VM already exists on ' + (j.made && j.made.storage ? 'datastore ' + j.made.storage : oldDs ? 'datastore ' + oldDs : 'the datastore its destination chose') + ', and hcimig does not move it: move it on the platform (storage migration), or make the new VM again with these settings (Change where it goes), which copies everything again');
      var ds = tg.datastore || (j.vm ? oldDs : '');
      // As the manager: the networks given per source network become one per card.
      var hn = tg.networks && Object.keys(tg.networks).length ? tg.networks : null, srcNets = ((this.nodes[j.source_node] || {}).origin || {}).networks || [];
      var cards = hn ? ((j.spec || {}).nics || [{}]).map(function (n, i) { return { source_network: srcNets[i] || '', network: hn[srcNets[i]] || hn['*'] || '' }; }) : null;
      if (j.vm && cards && JSON.stringify(cards.map(function (c) { return c.network; })) !== JSON.stringify((((j.target || {}).cards) || []).map(function (c) { return c.network; }))) throw fail('the new VM already exists with its networks: change them on the destination, or make the new VM again with these settings (Change where it goes), which copies everything again');
      j.destination = tg.destination; j.target = ds || hn ? { destination: tg.destination, datastore: ds || undefined, networks: hn || undefined, cards: cards || undefined, rule: 'given' } : null; delete j.scp;
    } else throw fail('give a destination or a pool');
    this.jobLog(j, Date.now(), 'target changed: ' + (j.target && j.target.pool ? 'pool ' + j.target.pool_name + ', tenant ' + (j.target.tenant_name || 'none') : 'destination ' + j.destination));
    this._rowsClean = false;
  };
  var baseAct = W.actOne;
  W.actOne = function (j, a, arg) {
    if (a === 'set-wave') {
      if (arg && !(this.waves || {})[arg]) throw fail('no such wave: ' + arg);
      if (arg && this.session && !this.mayWave(arg)) throw fail('your account ' + this.session.name + ' may not use wave ' + arg, 403);
      if (j.state === 'done') throw fail('the cutover is over');
      if (!arg && j.wave) delete j.cutover_plan; // out of its wave: the plan made for that night goes too
      j.wave = arg || ''; this._rowsClean = false; return;
    }
    if (a === 'set-target') { var tg = typeof arg === 'string' ? JSON.parse(arg) : arg; this.setTarget(j, tg || {}); return; }
    // As the manager (jobtarget.go ApplyRules): only a machine the rules
    // placed, until its new VM is made.
    if (a === 'apply-rules') {
      if (j.state === 'cutover' || j.state === 'done') throw fail('the cutover has started or is over: the target cannot change any more');
      if (!j.target || !j.target.rule || j.target.rule === 'given') throw fail('where this machine goes was chosen for it, not by a rule: change it on the machine\'s page (Change where it goes)');
      if (j.vm) throw fail('its new VM ' + j.vm.name + ' already exists: the rules are applied again only to machines whose new VM is not made yet. Change where it goes on the machine\'s page');
      var n2 = this.nodes[j.source_node] || {}, m2 = n2.machine || {};
      var rr = this.targetFor({ name: n2.name || j.name, origin: j.origin || n2.origin || {}, cpus: m2.cpus, memory_mb: m2.memory_mb, disk_bytes: 0 }, this.mappings || { rules: [], defaults: {} }, null, {});
      if (!rr.target) throw fail(rr.problems[0] || 'no target');
      var same = rr.target.destination === j.destination && (rr.target.pool || '') === (j.target.pool || '') && (rr.target.tenant || '') === (j.target.tenant || '') && (rr.target.datastore || '') === (j.target.datastore || '');
      j.target = Object.assign({}, j.target, rr.target, { rule: rr.rule }); j.destination = rr.target.destination;
      this._rowsClean = false;
      return same ? 'unchanged' : undefined;
    }
    return baseAct.call(this, j, a, arg);
  };
  var baseBatchAdd = W.batchAdd;
  W.batchAdd = function (b, conn, it) {
    baseBatchAdd.call(this, b, conn, it);
    if (it.state === 'added' && b.wave && this.jobs[it.job]) this.jobs[it.job].wave = b.wave;
    if (it.state === 'added' && this.session && this.jobs[it.job]) this.jobs[it.job].account = this.session.name;
  };
  var baseTick = W.tick;
  W.tick = function () {
    if (this.net && this.net.pending && Date.now() > Date.parse(this.net.pending.rolls_back_at)) { this.net.settings = this.net.pending.before; this.net.pending = null; }
    return baseTick.apply(this, arguments);
  };
})(typeof window !== 'undefined' ? window : globalThis);
