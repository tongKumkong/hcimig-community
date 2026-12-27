/* hcimig console: the demo's answers for waves (docs F), housekeeping (G),
   named accounts, the manager's network, the time zone, a job's target
   after creation and GET /api/capabilities, so every page can be judged
   at 3,000 and 20,000 machines without a manager. Every name and address
   here is invented (192.0.2.0/24, 198.51.100.0/24). */
(function (root) {
  'use strict';
  var HC = root.HC, W = HC.demo.World.prototype;
  function fail(msg, status, code) { var e = new Error(msg); e.status = status || 400; if (code) e.code = code; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function arr(v) { return v == null ? [] : Array.isArray(v) ? v : [v]; }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  function vals(o) { return Object.keys(o).map(function (k) { return o[k]; }); }
  var H = 3600000, D = 24 * H;
  // The calls this demo knows, as an up-to-date manager would list them.
  // GET /api/capabilities, as docs/api.md lists them.
  var FEATURES = ['jobs.hardware-id', 'jobs.disk-serials', 'jobs.versions', 'after-check', 'notifications', 'notifications.line', 'notifications.start', 'hooks', 'accounts', 'accounts.sessions', 'accounts.second-factor', 'archive', 'backup', 'batch', 'batch.selects', 'capabilities', 'machines.half-made', 'scp.deep-check', 'settings.virtio', 'destinations.rename', 'act.remove-with-vm', 'nodes.forget-stops-reader', 'collector.where', 'scp.route-policy-image', 'settings.copy-priority', 'machines.no-tools', 'connections.server-name',
    'connections.tree', 'connections.tree.folder', 'connections.vms', 'jobs.target', 'jobs.time-zone', 'machines.to-decide', 'jobs.old-off', 'jobs.empty-disks', 'jobs.address-ahead', 'jobs.off-stays-off', 'jobs.source-elsewhere', 'jobs.scheduled',
    'machines', 'machines.act', 'machines.act.operations', 'machines.apply-rules', 'machines.pipeline', 'machines.plan', 'manager.new-vm-key', 'options.ceilings', 'options.source-free', 'manager.network', 'manager.address',
    'mappings', 'mappings.networks', 'mappings.resolve', 'mappings.resolve.networks', 'mappings.scp-ids', 'scp',
    'scp.tenants.quota', 'state.slim', 'state.lean', 'state.scoped', 'audit', 'audit.filters', 'accounts.cookie',
    'me.abilities', 'me.works-on', 'connections.licence-ends', 'act.target-object', 'connections.inventory.own', 'summary', 'times', 'waves', 'plans', 'app-groups', 'app-groups.go-back', 'app-groups.together', 'cutover-finish', 'cutover-time'];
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
      self.giveTimes(self.waves[name], self.waves[name]);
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
      // Not one that is being cut over: the windows of these waves open next week.
      if (extra && n.site < extra * 40 && j.state !== 'cutover' && (n.skip = (n.skip || 0) + 1) % 3 === 0) { put(j, 'w-site-' + ((Math.floor(n.site / 40) + 1) < 10 ? '0' : '') + (Math.floor(n.site / 40) + 1)); n.site++; }
    });
    // A network inside one host, of whose machines the finance wave has one and does not have two.
    var open = function (j) { return ((j.origin || {}).networks || []).length === 1 && j.state !== 'done' && j.state !== 'cutover'; };
    jobs.some(function (a) {
      if (a.wave !== 'w-finance' || !open(a)) return false;
      var on = jobs.filter(function (j) { return open(j) && j.wave !== a.wave && j.origin.connection === a.origin.connection && j.origin.host === a.origin.host; }).sort(function (x, y) { return (x.wave ? 1 : 0) - (y.wave ? 1 : 0); });
      if (on.length < 2 || on[0].wave) return false;
      [a, on[0], on[on.length - 1]].forEach(function (j) { self.onNets(j.origin, ['Finance-inside']); });
      return true;
    });
    this._rowsClean = false;
  };
  // splitNets: the networks inside one host of which wave name has only some of the machines (manager/splitnet.go).
  W.splitNets = function (name) {
    var on = {}, out = [];
    vals(this.jobs).forEach(function (j) {
      var o = j.origin || {};
      if (j.state !== 'cutover' && (j.state !== 'done' || j.wave === name)) (o.carries || []).forEach(function (k, i) {
        if (!k || !k.inside) return;
        var at = [o.connection, o.host, o.networks[i]].join('|'), s = on[at] || (on[at] = { host: o.host, networks: [o.networks[i]], here: [], away: [] });
        if (j.wave === name) s.here.push(j.name); else s.away.push({ name: j.name, id: j.id, wave: j.wave || undefined });
      });
    });
    Object.keys(on).sort().forEach(function (at) { if (on[at].here.length && on[at].away.length) out.push(on[at]); });
    return out.length ? out : null;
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
  function silentReady(r) { return stage(r) === 'ready' && (r.status === 'src-offline' || r.status === 'rcv-offline'); }
  function starts(r) { var s = stage(r); return s === 'new' || s === 'problems' || !!r.paused && (s === 'ready' || s === 'copying'); }
  W.waveView = function (w, rows) {
    var c = { machines: 0, new: 0, copying: 0, ready: 0, cutting_over: 0, done: 0, problems: 0, paused: 0, to_start: 0, planned: 0, plan_held: 0, plan_waiting: 0, plan_missed: 0 };
    rows.forEach(function (r) {
      if (r.wave !== w.name) return;
      c.machines++;
      if (r.old === 'on') c.old_on = (c.old_on || 0) + 1;
      if (r.left_off && r.state !== 'done') c.leave_off = (c.leave_off || 0) + 1;
      if (r.other_network) c.other_network = (c.other_network || 0) + 1;
      if (r.address_taken) c.address_taken = (c.address_taken || 0) + 1;
      if (r.to_decide) c.to_decide = (c.to_decide || 0) + 1;
      if (starts(r)) c.to_start++;
      if (r.paused) c.paused++;
      if (r.plan === 'held') c.plan_held++; else if (r.plan === 'waiting') c.plan_waiting++; else if (r.plan === 'missed') c.plan_missed++;
      if (r.cutover_plan && r.plan !== 'missed') { c.planned++; if (!c.planned_at || Date.parse(r.cutover_plan) < Date.parse(c.planned_at)) c.planned_at = r.cutover_plan; }
      c[silentReady(r) ? 'problems' : stage(r)]++;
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
      each(this.machineRows().filter(function (r) { var st = stage(r); return r.wave === w.name && st !== 'done' && st !== 'cutting_over' && (!body.only_ready || st === 'ready' && !silentReady(r)); }).map(function (r) { return r.id; }), function (j) { self.actOne(j, 'plan-cutover', iso(t)); });
    } else if (action === 'pause' || action === 'resume') each(this.waveJobs(w.name), function (j) { self.actOne(j, action); });
    else if (action === 'release-hold') {
      // As the manager: a person lets the planned cutovers of a held wave go on.
      if (!w.hold) throw fail('the wave is not held', 409);
      delete w.hold; this._rowsClean = false; this.changed();
      return { ok: true };
    }
    else throw fail('there is no call /api/waves/' + w.name + '/' + action, 404);
    this._rowsClean = false; this._rowsAt = 0; this.changed();
    var out = { action: action, wave: w.name, done: done, refused: refused };
    if (action === 'plan-cutover' && !body.cancel) { var late = names(this.pairParts(done.map(function (id) { return self.jobs[id]; })).second); out.pairs = { count: late.length, names: late.slice(0, 10) }; }
    return out;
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
      ploy: { name: 'ploy', role: 'admin', second: { since: iso(Date.now() - 9 * D), codes: ['demo0reserve', 'demo1reserve', 'demo2reserve'] }, disabled: false, created: iso(Date.now() - 30 * D), created_by: 'admin', scope: { connections: [], destinations: [], tenants: [], waves: [], add_sources: false } },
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
    if (!s) return { actor: 'admin', role: 'admin', scope: null, break_glass: true, accounts: accounts, abilities: ABILITIES.admin.slice(), second_factor: this.secondView(), works_on: this.worksOn };
    var ab = ABILITIES[s.role].slice();
    if (s.role === 'operator' && s.scope && s.scope.add_sources) ab.push('sources.add');
    return { actor: s.name, role: s.role, scope: clone(s.scope), break_glass: false, accounts: accounts, abilities: ab, second_factor: this.secondView() };
  };
  // The second factor of a sign-in (secondfactor.go), at the account or, for the console
  // password, at auth. The demo takes any six digits but 000000 for the app's code, and
  // its picture says "hcimig demo".
  var DEMO_QR = [2084223, 1066305, 1530205, 1529437, 1530205, 1072705, 2086271, 4096, 1557116, 924597, 541962, 1181612, 348513, 7601, 2084526, 1071263, 1530433, 1531384, 1529228, 1067660, 2086514];
  W.secondMust = function (x) { return !!this.options.second_factor_required && x.role !== 'read-only'; };
  W.secondView = function () {
    var x = this.session || this.auth, f = x.second, must = this.secondMust(x);
    return { on: !!f, since: f ? f.since : undefined, recovery_left: f ? f.codes.length : 0, required: must, setup: must && !f && !!this.passwordOnly };
  };
  W.secondCheck = function (x, code, status) {
    code = String(code || '').toLowerCase().replace(/[\s-]/g, '');
    if (!x.second) return;
    if (!code) throw fail('this sign-in has a second factor: send the code of the authenticator app, or a recovery code, as otp as well', status, 'second_factor');
    var i = x.second.codes.indexOf(code);
    if (i >= 0) { x.second.codes.splice(i, 1); return; }
    if (!/^\d{6}$/.test(code) || code === '000000') throw fail('this code is not right. The app shows a new one every 30 seconds, and a code that was used counts no more', status, 'second_factor_wrong');
  };
  W.secondSet = function (b) {
    var x = this.session || this.auth, i, codes = [];
    if (!b.current && b.otp && !b.off) {
      if (!/^\d{6}$/.test(String(b.otp).replace(/\s/g, '')) || b.otp === '000000') throw fail('this code is not right', 400, 'second_factor_wrong');
      for (i = 0; i < 10; i++) codes.push(('demo' + i + 'recovery' + i).slice(0, 12).replace('y', String(i)));
      x.second = { since: iso(Date.now()), codes: codes }; this.passwordOnly = false; this.changed();
      return { on: true, recovery: codes.map(function (c) { return c.slice(0, 4) + '-' + c.slice(4, 8) + '-' + c.slice(8); }), signed_out: 0 };
    }
    if (!(this.passwordOnly && !b.current) && (!b.current || /wrong/.test(b.current))) throw fail('the current password is not right', 400, 'wrong_current');
    if (b.off && this.secondMust(x)) throw fail('this manager asks for a second factor, so it cannot be turned off', 409, 'required');
    this.secondCheck(x, b.otp, 400);
    if (b.off) { delete x.second; this.changed(); return { on: false }; }
    return { key: 'DEMODEMODEMODEMODEMODEMODEMODEMO', uri: '', valid_s: 900, qr: DEMO_QR.map(function (n) { return ('0'.repeat(21) + n.toString(2)).slice(-21); }) };
  };
  function shownAccount(a) { var c = clone(a); delete c.second; if (a.second) c.second_factor = true; return c; }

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
    var acts = ['job.sync', 'job.cutover', 'jobs.batch', 'machines.pause', 'machines.start', 'wave.create', 'wave.start-copies', 'mappings.set', 'account.login', 'scp.handover', 'manager.backup', 'job.target', 'settings.change'];
    var who = ['admin', 'noi', 'ploy', 'lek', 'noi', 'admin'], ids = Object.keys(this.jobs).slice(0, 200), out = [];
    for (var i = 0; i < 600; i++) {
      var a = acts[i % acts.length], by = who[i % who.length];
      if (by === 'lek' && a !== 'account.login') a = 'machines.pause';
      out.push({ at: iso(Date.now() - i * 37 * 60000), actor: by, action: a, target: a === 'jobs.batch' ? Object.keys(this.conns || {})[0] || '' : /^(job|scp)/.test(a) ? ids[i % ids.length] || '' : /^wave/.test(a) ? 'w-finance' : /^account/.test(a) ? by : '',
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
    else if (p === '/api/migration-report/marks') { act = body.undo ? 'report.unmark' : 'report.mark'; f = { points: arr(body.points).join(', '), note: body.note || '' }; }
    else if (p === '/api/mappings') act = 'mappings.set';
    else if ((m = /^\/api\/accounts\/([^/]+)\/signout$/.exec(p))) { act = 'account.signout'; target = decodeURIComponent(m[1]); }
    else if ((m = /^\/api\/accounts(\/([^/]+))?$/.exec(p))) { act = method === 'POST' ? 'account.create' : method === 'DELETE' ? 'account.remove' : 'account.change'; target = m[2] ? decodeURIComponent(m[2]) : ''; }
    else if ((m = /^\/api\/jobs\/([^/]+)\/([^/]+)$/.exec(p))) { act = 'job.' + m[2]; target = m[1]; if (was.job) f = { name: was.job }; }
    else if (p === '/api/login') act = 'account.login';
    else if (p === '/api/me/second-factor') { act = 'account.second-factor'; target = this.session ? this.session.name : 'admin'; f = body.off ? { on: false } : !body.current && body.otp ? { on: true } : { key_shown: true }; }
    else if (p === '/api/me/password') { act = 'account.password'; target = this.session ? this.session.name : 'admin'; }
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
    if (copying[0]) {
      copying[0].app_group = 'crm-portal'; copying[0].app_tier = 3;
      // Its cutover was planned for last night, and this machine was not ready.
      this.groupMissed(this.appGroups['crm-portal'], iso(Date.now() - 9 * 3600000), this.groupNotReady(this.appGroups['crm-portal'], this.groupJobs('crm-portal')));
    }
    // One whose cutover is over: the last ones of those that are done.
    var ended = function (j) { var p = j.passes[j.passes.length - 1]; return Date.parse(p.start) + (p.seconds || 0) * 1000; };
    var over = jobs.filter(function (j) { return j.state === 'done' && !j.app_group && j.passes.length && self.nodes[j.source_node]; }).sort(function (a, b) { return ended(a) - ended(b); }).slice(-3);
    if (over.length === 3) {
      var at = ended(over[2]), cut = mk('hr-payroll', 'payroll: database, application server, web')._cut = { id: 'gc0', asked: iso(at - 20 * 60000), by: 'an admin', phase: 'done', tier: 0, tiers: 3, hold: null, ended: iso(at + 6 * 60000), why: '', decisions: [], members: {}, later: [], before: {} };
      over.forEach(function (j, i) { j.app_group = 'hr-payroll'; j.app_tier = i + 1; cut.members[j.id] = { tier: i + 1, started: iso(at + i * 120000), up: iso(at + (i + 1) * 120000), up_how: 'its system started (the platform\'s guest tools answer)' }; });
    }
    var linux = free('synced').filter(function (j) { return self.nodes[j.source_node].machine.platform === 'linux'; }).slice(-3);
    if (linux.length < 3) return;
    mk('web-farm', 'two web servers that share an address, and their database');
    linux.forEach(function (j, i) { j.app_group = 'web-farm'; j.app_tier = i ? 2 : 1; });
    [[1, 2], [2, 1]].forEach(function (x) { self.nodes[linux[x[0]].source_node].machine.stand_ins = [{ kind: 'address', name: '', with: [linux[x[1]].name], addrs: ['10.30.8.20'] }]; });
  };
  function names(js) { return js.map(function (j) { return j.name; }).sort(); }

  // Machines that stand in for each other, by what their systems say: as the manager (pairs.go) one of them waits until
  // the other is checked. The demo checks no new VM: after some seconds it counts as checked.
  function pairOff(j) { return (j.params || {}).pair_wait === 'off'; }
  W.pairsOf = function (j) {
    var self = this, of = function (x) { return ((self.nodes[x.source_node] || {}).machine || {}).stand_ins || []; }, mine = of(j);
    var says = function (l, x) { return l.some(function (s) { return (s.with || []).indexOf(x.name) >= 0; }); };
    return vals(this.jobs).filter(function (k) { return k !== j && (mine.length && says(mine, k) || says(of(k), j)); });
  };
  // pairAway: the one that is away now, and why a cutover of j waits for it.
  W.pairAway = function (j) {
    var is = function (k) {
      var c = (k.check || {}).state;
      return k.state === 'cutover' ? 'is being cut over' : k.state !== 'done' ? '' : c === 'look' ? 'needs a look after its cutover' : c === 'pending' || Date.now() - (k._upAt || 0) < 12000 ? 'is not checked yet after its cutover' : '';
    };
    var k = this.pairsOf(j).filter(is)[0];
    return k ? { job: k.id, name: k.name, off: pairOff(j) || pairOff(k), why: k.name + ', which stands in for ' + j.name + ', ' + is(k) } : null;
  };
  W.pairView = function (j) {
    var w = this.pairAway(j), v = w ? { job: w.job, name: w.name, waits: w.why, off: w.off || undefined } : {};
    var planned = this.pairsOf(j).filter(function (k) { return k.cutover_plan && k.state !== 'done'; }).map(function (k) { return { job: k.id, name: k.name, at: k.cutover_plan, off: pairOff(j) || pairOff(k) || undefined }; });
    if (planned.length) v.planned = planned;
    return w || planned.length ? v : undefined;
  };
  W.pairSet = function (j, on) {
    (on ? [j].concat(this.pairsOf(j)) : [j]).forEach(function (k) { k.params = Object.assign({}, k.params); if (on) delete k.params.pair_wait; else k.params.pair_wait = 'off'; });
  };
  // pairWaits: the cutover ordered for j waits; it starts by itself (pairTick).
  W.pairWaits = function (j) {
    var w = this.pairAway(j);
    if (!w || w.off) { this.pairOver(j); return false; }
    if (j.state !== 'synced') throw fail('the cutover was not started, and nothing was changed: ' + w.why + '. Ask for it again when that is over');
    if (j.cutover_waits === w.why) return true;
    j.cutover_ordered = j.cutover_ordered || iso(Date.now()); j.cutover_plan = j.cutover_ordered;
    j.plan_wait = j.cutover_waits = w.why; j.cutover_waits_for = { job: w.job, name: w.name };
    this._rowsClean = false; this.changed();
    return true;
  };
  W.pairOver = function (j) {
    if (j.cutover_waits_for) ['cutover_ordered', 'cutover_plan', 'plan_wait', 'cutover_waits', 'cutover_waits_for'].forEach(function (k) { delete j[k]; });
  };
  W.pairTick = function () {
    var self = this;
    vals(this.jobs).forEach(function (j) { if (j.cutover_waits_for && j.state === 'synced' && !self.pairWaits(j)) self.startPass(j, true); });
  };
  // pairParts: of machines cut over at one time, those that go first, those that wait for one of them, and those that
  // have none among them to stand in for them. all: as if nobody had switched that off.
  W.pairParts = function (js, all) {
    var self = this, out = { first: [], second: [], alone: [] };
    js.filter(function (j) { return j.state !== 'done'; }).sort(function (a, b) { return a.name < b.name ? 1 : -1; }).forEach(function (j) {
      var of = self.pairsOf(j).filter(function (k) { return js.indexOf(k) >= 0 && k.state !== 'done' && (all || !pairOff(j) && !pairOff(k)); });
      out[!of.length ? 'alone' : of.some(function (k) { return out.first.indexOf(k) >= 0; }) ? 'second' : 'first'].push(j);
    });
    return out;
  };
  // groupParts: which of a group's machines are cut over now, and which follow when these are checked.
  W.groupParts = function (js, all) {
    var p = this.pairParts(js, all);
    return p.second.length ? { first: p.first, later: p.second.concat(p.alone) } : { first: p.first.concat(p.alone), later: [] };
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
    var c = { machines: 0, tiers: 0, ready: 0, copying: 0, done: 0, problems: 0, went_back: 0 };
    js.forEach(function (j) {
      c.machines++; c.tiers = Math.max(c.tiers, j.app_tier || 1);
      if (j.state === 'done') c.done++; else if (j.state === 'synced') c.ready++; else if (j.state === 'failed') { c.problems++; if (j.back && j.failed_step === 'cutover.go-back') c.went_back++; } else c.copying++;
    });
    return c;
  }
  function cutActive(c) { return !!c && !c.ended; }
  function groupState(g, c) {
    if (cutActive(g._cut) && g._cut.hold) return 'held';
    if (cutActive(g._cut)) return g._cut.phase === 'going-back' ? 'going-back' : 'cutting-over';
    if (!c.machines) return 'empty';
    if (c.went_back && !c.copying) return 'went-back';
    if (c.done === c.machines) return 'done';
    if (c.ready + c.done === c.machines) return c.done ? 'partly-done' : 'ready';
    if (!c.copying && c.problems) return 'stopped';
    return 'copying';
  }
  // partOf: where a machine stands in the group's cutover (the manager's memberStatus).
  function partOf(c, mem, j) {
    if (mem.note && mem.left) return 'left-out';
    if (mem.off) return 'went-back';
    if (c.phase === 'given-up') return 'given-up';
    if (mem.up) return 'up';
    if (j.state === 'done') return 'started';
    if (j.state === 'failed') return 'failed';
    if (j.group_wait) return mem.told ? 'source-told' : 'ready';
    return 'final-copy';
  }
  // groupUndo: what giving up takes back once new VMs were started (the manager's groupUndoes).
  W.groupUndo = function (g) {
    var self = this, c = g._cut;
    if (!cutActive(c) || (c.phase !== 'sources-off' && c.phase !== 'starting')) return undefined;
    return this.undoOf(g, Object.keys(c.members).filter(function (id) { return self.jobs[id] && !c.members[id].left && self.jobs[id].state === 'done'; }).map(function (id) { return self.jobs[id]; }));
  };
  // groupLeaves: whom "start the ones that are good" leaves out of a held cutover (the manager's groupLeaves).
  W.groupLeaves = function (g) {
    var self = this, c = g._cut, late = c.hold && c.hold.why === 'too-long';
    if (!c.hold || (c.phase !== 'final-copies' && c.phase !== 'waiting')) return undefined;
    var out = Object.keys(c.members).map(function (id) { return self.jobs[id]; }).filter(function (j) { return j && !c.members[j.id].left && (j.state === 'failed' || late && !j.group_wait); });
    return out.length ? { names: names(out), runs: names(out.filter(function (j) { return j.state !== 'failed'; })) } : undefined;
  };
  // undoOf: that for these machines, which run on their new VM. By hand: those whose own agent took them off.
  W.undoOf = function (g, ran) {
    var self = this, dc = ran.filter(function (j) { return self.isDC(j) && !j.role_ack; }), hand = ran.filter(function (j) { return self.offByAgent(j); });
    return { confirm: ran.length ? g.name + (dc.length ? ' domain-controller' : '') : '', started: names(ran), stop_first: names(ran.filter(function (j) { return self.isManual(j); })), by_hand: names(hand), domain_controllers: names(dc), stays: [] };
  };
  W.offByAgent = function (j) {
    var n = this.nodes[j.source_node];
    return !!n && !n.vm_ref && (j.source_after || (j.shutdown_source ? 'shutdown' : 'keep')) !== 'keep';
  };
  // groupWayBack: what going back with the whole group takes back once no cutover of it runs.
  W.groupWayBack = function (g, js) {
    var ran = cutActive(g._cut) ? [] : js.filter(function (j) { return j.state === 'done'; });
    return ran.length ? this.undoOf(g, ran) : null;
  };
  W.groupCutView = function (g) {
    var c = g._cut, self = this;
    if (!c) return null;
    var v = { id: c.id, asked: c.asked, by: c.by, phase: c.phase, active: cutActive(c), tier: c.tier, tiers: c.tiers, hold: c.hold ? clone(c.hold) : null, ended: c.ended || null, why: c.why || '', decisions: c.decisions.slice(),
      later: c.later.length ? c.later : undefined, back_asked: c.back_asked, back_by: c.back_by, give_up: this.groupUndo(g), leave_out: this.groupLeaves(g), machines: 0, ready: 0, started: 0, up: 0, went_back: 0, failed: 0, left_out: 0 };
    Object.keys(c.members).forEach(function (id) {
      var j = self.jobs[id], mem = c.members[id];
      if (!j) return;
      var st = partOf(c, mem, j);
      if (st === 'left-out') { v.left_out++; return; }
      v.machines++;
      if (st === 'went-back') v.went_back++; else if (st === 'ready' || st === 'source-told') v.ready++; else if (st === 'started') v.started++; else if (st === 'up') { v.started++; v.up++; } else if (st === 'failed') v.failed++;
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
      if (j.paused) why = 'it is paused: resume it, or take it out of the group';
      else if (j.back && j.failed_step === 'cutover.go-back') why = 'a person went back from its cutover: start its new VM from the boot image again on its page, then copy';
      else if (j.state === 'failed' && j.failed_step === 'group.give-up') why = 'the group\'s last cutover was given up: run a copy first';
      else if (j.state !== 'synced') why = j.state === 'failed' ? 'its last copy or cutover failed (' + (j.detail || 'see its record') + '): run a copy first' : j.state === 'syncing' ? 'a copy is running' : 'it has no good copy yet';
      else if (!s || !s.online) why = 'the source is not reporting in';
      else if (!r || !r.online) why = 'the new VM is not reporting in';
      if (why) out.push({ id: j.id, name: j.name, reason: why });
    });
    if (!open) out.push({ id: '', name: g.name, reason: js.length ? 'every machine of the group is cut over already' : 'the group has no machines' });
    return out;
  };
  // sourcesOf: what is chosen for the sources of the machines not cut over yet; off: of those left as they are, the ones
  // that are switched off (manager/wavegave.go).
  W.sourcesOf = function (js) {
    var self = this, out = { keep: 0, disconnect: 0, shutdown: 0 };
    js.forEach(function (j) {
      if (j.state === 'done') return;
      var after = j.source_after || (j.shutdown_source ? 'shutdown' : 'keep');
      out[after]++;
      if (after === 'keep' && self.srcOff(j)) out.off = (out.off || 0) + 1;
    });
    return out;
  };
  W.groupDetail = function (g) {
    var self = this, js = this.groupJobs(g.name), c = groupCounts(js), sources = this.sourcesOf(js), cut = g._cut;
    var members = js.map(function (j) {
      var after = j.source_after || (j.shutdown_source ? 'shutdown' : 'keep'), mem = cut && (cut.members[j.id] || cut.before[j.id]);
      return { id: j.id, name: j.name, tier: j.app_tier || 1, state: j.state, went_back: HC.core.wentBack(j) || undefined, status: mem ? partOf(cut, mem, j) : '', note: mem ? mem.note || '' : '', up_how: mem ? mem.up_how || '' : '', skipped: false,
        source_after: after, source_first: false, wave: j.wave || '', detail: String(j.detail || '').slice(0, 300) };
    });
    var bring = js.filter(function (j) { return j.state === 'failed' && j.failed_step === 'cutover.go-back' && (j.back || {}).by_hand; });
    var p = this.groupParts(js, true), parts = cutActive(cut) || !p.later.length ? undefined : { first: names(p.first), later: names(p.later), at_once: !this.groupParts(js).later.length };
    return Object.assign({ group: this.groupPublic(g), state: groupState(g, c), parts: parts, counts: c, members: members, sources: sources, not_ready: cutActive(cut) ? [] : this.groupNotReady(g, js), cutover: this.groupCutView(g), finish: this.finishOf(js), go_back: this.groupWayBack(g, js), bring_back: bring.length ? { count: bring.length, names: names(bring) } : null }, this.putRight(js));
  };
  // together: who is connected to the machines of a group (a wave) and in none (manager/together.go). In the demo an
  // application, a cache and the monitoring, which serves everybody, chosen once; of: 'app_group' or 'wave'.
  W.together = function (name, js, of) {
    var self = this, near = this.near || (this.near = {}), at = of + ' ' + name;
    var free = function (j) { return j && !j[of] && j.state !== 'done' && j.state !== 'cutover'; };
    if (!js.length) return { machines: [] };
    if (!near[at]) {
      var l = vals(this.jobs).filter(free).sort(function (a, b) { return a.id < b.id ? -1 : 1; }), pick = [];
      [/app|web/, /cache|redis/, /mon/].forEach(function (like) {
        var left = l.filter(function (j) { return pick.indexOf(j) < 0; });
        pick.push(left.filter(function (j) { return like.test(j.name); })[0] || left[0]);
      });
      near[at] = l.length < 6 ? [] : [{ id: pick[0].id, port: 3306, with: 1, others: 0, suggested: true }, { id: pick[1].id, port: 6379, called: true, with: Math.min(2, js.length), others: 0, suggested: true },
        { id: pick[2].id, port: 10050, with: js.length, others: Math.max(6, l.length >> 1), suggested: false }];
    }
    return { machines: near[at].filter(function (b) { return free(self.jobs[b.id]); }).map(function (b) { return Object.assign({ name: self.jobs[b.id].name, peer: js[0].name }, b); }) };
  };
  // cutoverTime: what is known of a time for the cutover of these machines (manager/cutovertime.go). In the demo most
  // changes from 21:00 to 23:00 and least from 03:00 to 05:00 on every machine that was copied more than once; in the
  // window of a wave its first hour is the busy one and the next two are the quiet ones.
  W.cutoverTime = function (js, q, w, group) {
    var HOUR = 3600000, now = Date.now(), at = Math.max(now, Date.parse(q.at || '') || now), from = Math.max(now, at - 6 * HOUR), to = from + 24 * HOUR, sum = 0;
    if (w && w.window_start) { from = Math.max(from, Date.parse(w.window_start)); to = Math.min(to, Date.parse(w.window_end)); }
    if (q.only_ready === '1') js = js.filter(function (j) { return j.state === 'synced'; });
    var fin = w || group ? this.finishOf(js, at) : undefined;
    var due = this.dueJobs(js), out = { at: iso(at), finish: fin, due: due.at(at), own_times: due.own }, l = null;
    js = js.filter(function (j) { return j.state !== 'done' && j.state !== 'cutover' && j.passes.filter(function (p) { return p.ok; }).length > 1; });
    js.forEach(function (j) { sum += Math.max(j.passes[j.passes.length - 1].changed || 0, 2e9); });
    var hours = function (t, n, bytes) { return { from: iso(t), to: iso(t + n * HOUR), bytes: Math.round(bytes) }; }, long = w ? 1 : 2;
    var next = function (h) { var d = new Date(from), t = d.setHours(h, 0, 0, 0); return t < from ? t + 24 * HOUR : t; };
    var first = w ? Math.ceil(from / HOUR) * HOUR : 0, most = w ? first : next(21), least = w ? first + HOUR : next(3);
    if (js.length && !(w && least + 2 * HOUR > to)) {
      var c = out.changes = { days: 6, machines: js.length, least: hours(least, 2, sum / 60), most: hours(most, long, sum) };
      if (at + HOUR > most && at < most + long * HOUR) { c.busy = js.length; c.names = names(js).slice(0, 3); c.bytes = Math.round(sum); }
      l = [least, least + 2 * HOUR];
    }
    // The time to offer: a quiet one without a job, else only one without a job.
    var take = !l || at >= l[0] && at < l[1] && !out.due ? 0 : due.near(at, l[0], l[1] - HOUR);
    if (!take && out.due) take = due.near(at, from, to - HOUR / 2);
    if (!take && fin && fin.begin_by) take = due.near(Date.parse(fin.begin_by), from, Date.parse(fin.begin_by));
    if (take) out.take = iso(take);
    return out;
  };
  // finishOf: when the cutovers of these machines are finished, as the manager works it out (manager/finish.go) but for
  // copies that share a host. at: as if those that have not begun were planned for then.
  W.finishOf = function (js, at) {
    var self = this, STEP = 300000, now = Date.now(), lines = {}, unknown = [], took = [], begun = false, one = true, from = 0, last = 0, start = 0, end = 0, wave;
    js.forEach(function (j) {
      var g = (self.appGroups || {})[j.app_group] || {}, cut = cutActive(g._cut), runs = j.state === 'cutover' || cut && j.state !== 'done' || (j.check || {}).state === 'pending';
      var t = runs ? now : j.state === 'done' ? 0 : at || Date.parse(j.cutover_plan || g.cutover_plan || ''), k = g.name ? 'group ' + g.name : j.id;
      if (!t || cut && (g._cut.hold || g._cut.phase === 'going-back' || g._cut.phase === 'giving-up')) return;
      begun = begun || runs;
      (lines[k] = lines[k] || { from: Math.max(now, t), js: [] }).js.push(j);
    });
    Object.keys(lines).forEach(function (k) {
      var x = lines[k], copy = 0, up = {}, long = 0;
      if (x.js.some(function (j) { return !j.passes.some(function (p) { return p.ok; }); })) { unknown = unknown.concat(names(x.js)); return; }
      x.js.forEach(function (j) {
        var fc = j.cutover_forecast || { seconds: 90, up_seconds: 70 }, off = j.source_after === 'shutdown' ? 60 : 0, tier = j.app_tier || 1;
        copy = Math.max(copy, fc.seconds);
        up[tier] = Math.max(up[tier] || 0, off + fc.up_seconds);
        took.push({ name: j.name, seconds: fc.seconds + off + fc.up_seconds });
      });
      Object.keys(up).forEach(function (n) { long += up[n]; });
      one = one && (!from || from === x.from);
      from = from ? Math.min(from, x.from) : x.from;
      last = Math.max(last, x.from + (copy + long) * 1000);
    });
    if (!last) return undefined;
    js.forEach(function (j) {
      var w = (self.waves || {})[j.wave] || {}, a = Date.parse(w.window_start || ''), b = Date.parse(w.window_end || '');
      if (b && from <= b && !(from < a) && (!end || b < end)) { wave = w.name; start = a || 0; end = b; }
    });
    var f = { at: iso(Math.ceil(last / STEP) * STEP), seconds: Math.round((last - from) / 1000), begun: begun || undefined, window_end: end ? iso(end) : undefined, wave: wave, unknown: unknown.length ? { names: unknown.sort().slice(0, 3), n: unknown.length } : undefined };
    if (!end || last <= end) return f;
    var by = Math.floor((end - (last - from)) / STEP) * STEP;
    f.late_s = Math.round((Date.parse(f.at) - end) / 1000);
    if (one && from > now && by > now && by >= start) f.begin_by = iso(by);
    f.longest = took.sort(function (a, b) { return b.seconds - a.seconds || (a.name < b.name ? -1 : 1); }).filter(function (x) { return 2 * x.seconds >= took[0].seconds; }).slice(0, 3);
    return f;
  };
  W.groupsHeld = function () {
    var self = this;
    return vals(this.appGroups || {}).filter(function (g) { return cutActive(g._cut) && g._cut.hold && self.groupSees(g, self.groupJobs(g.name)); })
      .map(function (g) { var h = g._cut.hold; return { name: g.name, since: h.at, why: h.why, machine: h.name, text: h.text }; })
      .sort(function (a, b) { return a.since < b.since ? -1 : a.since > b.since ? 1 : a.name < b.name ? -1 : 1; }).slice(0, 20);
  };
  W.groupWho = function () { return this.session ? 'account ' + this.session.name : 'an admin'; };
  function decided(c, who, what) { c.decisions.push(new Date().toISOString().replace('T', ' ').replace(/\.\d+/, '') + ' ' + who + ': ' + what); c.hold = null; }
  // groupAssign: as the manager's set-app-group: "" takes the machine out.
  W.groupAssign = function (j, name, tier) {
    if (j.app_group && cutActive((this.appGroups[j.app_group] || {})._cut)) throw fail('application group ' + j.app_group + ' is being cut over: its machines stay as they are until that is over');
    if (!name) { delete j.app_group; delete j.app_tier; delete j.group_plan; delete j.group_plan_wait; return; }
    var g = this.appGroups[name];
    if (!g) throw fail('no such application group: ' + name);
    if (cutActive(g._cut)) throw fail('application group ' + name + ' is being cut over: its machines stay as they are until that is over');
    if (j.state === 'done' || j.state === 'cutover') throw fail('the cutover has started or is over');
    if (tier < 0 || tier > GROUP_TIERS) throw fail('a tier is a number from 1 to ' + GROUP_TIERS);
    j.app_tier = tier || (j.app_group === name ? j.app_tier : 0) || 1;
    j.app_group = name;
    if (g.cutover_plan) j.group_plan = g.cutover_plan; else delete j.group_plan;
  };
  // groupPlan: when the group is cut over, nothing for never. by: ordered for now, by whom; it waits for w (pairAway).
  // The machines that are still to cut over have the same time (as Manager.groupPlanOf), and nothing that they missed with it.
  W.groupPlan = function (g, at, by, w) {
    g.cutover_plan = at || null; g.plan_missed = null; g.plan_wait = w ? w.why : '';
    this.groupJobs(g.name).forEach(function (j) {
      if (at && j.state !== 'done') { j.group_plan = at; j.group_plan_wait = g.plan_wait; } else { delete j.group_plan; delete j.group_plan_wait; }
      if ((j.plan_missed || {}).group) delete j.plan_missed;
    });
    this._rowsClean = false;
    if (by) g.plan_by = by; else delete g.plan_by;
    if (w) g.plan_wait_for = { job: w.job, name: w.name }; else delete g.plan_wait_for;
  };
  // groupMissed: the cutover planned for at did not start: said of the group, and of each of its machines what is so of itself.
  W.groupMissed = function (g, at, miss) {
    var n = miss.length + ' of its machines ' + (miss.length === 1 ? 'is' : 'are') + ' not ready', own = {};
    miss.forEach(function (r) { own[r.id] = r.reason; });
    g.plan_missed = { at: at, why: n + ' (' + miss.slice(0, 3).map(function (r) { return r.name + ': ' + r.reason; }).join('; ') + ')', when: iso(Date.now()) };
    this.groupJobs(g.name).forEach(function (j) { if (j.state !== 'done') j.plan_missed = { at: at, why: own[j.id] || n, when: g.plan_missed.when, group: g.name }; });
  };
  // groupWaits: what stands in for one of its machines that would go now is away.
  W.groupWaits = function (g) {
    var self = this;
    return this.groupParts(this.groupJobs(g.name)).first.map(function (j) { return self.pairAway(j); }).filter(function (w) { return w && !w.off; })[0];
  };
  W.groupCutStart = function (g, by) {
    var self = this, js = this.groupJobs(g.name), miss = this.groupNotReady(g, js);
    if (miss.length) { var e = fail('application group ' + g.name + ' cannot be cut over yet: ' + miss.length + ' of its machines are not ready', 409); e.body = { refused: miss, action: 'cutover', group: g.name }; throw e; }
    var c = groupCounts(js), p = this.groupParts(js), was = g._cut || {};
    g._cut = { id: 'gc' + Date.now().toString(36), asked: iso(Date.now()), by: by || this.groupWho(), phase: 'final-copies', tier: c.tiers, tiers: c.tiers, hold: null, ended: null, why: '', decisions: [], members: {},
      later: names(p.later), before: (was.later || []).length ? Object.assign({}, was.before, was.members) : {} };
    this.groupPlan(g);
    p.first.forEach(function (j) {
      g._cut.members[j.id] = { tier: j.app_tier || 1 };
      self.startPass(j, true);
      self.jobLog(j, Date.now(), 'cutover of application group ' + g.name + ': this machine\'s final copy starts; its new VM is started with the group');
    });
  };
  // A member's final copy and adaptation are done: it waits for its group.
  var finishBase = W.finishCutover, groupBaseFinish = function (j) { j._upAt = Date.now(); return finishBase.apply(this, arguments); };
  W.finishCutover = function (j) {
    var g = j.app_group && (this.appGroups || {})[j.app_group], c = g && g._cut;
    if (cutActive(c) && c.members[j.id] && !c.members[j.id].started && !c.members[j.id].left) {
      j.group_wait = { since: iso(Date.now()), switched: true };
      j.detail = 'ready: its new VM is ready but not started; it waits for the other machines of application group ' + g.name;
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
        var at = g.cutover_plan, w = self.groupWaits(g);
        if (w) { if (w.why !== g.plan_wait) { self.groupPlan(g, at, g.plan_by, w); self.changed(); } return; }
        try { self.groupCutStart(g, g.plan_by); } catch (e) { self.groupPlan(g); self.groupMissed(g, at, (e.body || {}).refused || []); }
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
      if (c.phase === 'giving-up' || c.phase === 'going-back') {
        // The new VMs that run go off first, then the sources come back, one tier a second.
        dirty = true;
        if (!c._back) {
          c._back = true;
          ids.forEach(function (id) {
            var j = self.jobs[id];
            if (j.state !== 'done') { self.groupTakenBack(g, j); return; }
            c.members[id].off = true;
            self.order(id, 'go-back', j.name);
          });
        } else if (c.tier < c.tiers) c.tier++;
        else { c.phase = c.phase === 'giving-up' ? 'given-up' : 'went-back'; c.ended = iso(now); delete c._back; }
        return;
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
        if (c.later.length) self.groupPlan(g, c.asked, c.by); // the rest starts by itself
      }
    });
    if (dirty) this.changed();
  };
  // groupTakenBack: a machine whose new VM was not started, when its group's cutover is given up.
  W.groupTakenBack = function (g, j) {
    var lp = j.passes[j.passes.length - 1];
    if (j.state === 'done') return;
    if (lp && lp.final) lp.given_up = true;
    delete j.group_wait; j.progress = null; delete j._speed; delete j._finAt; delete j.adapting;
    j.state = 'failed'; j.failed_step = 'group.give-up';
    j.detail = 'the cutover of application group ' + g.name + ' was given up. This machine\'s new VM was not switched and not started. Nothing was done to its source: it still runs, on the network, with hcimig on it. Cut over again when the cause is removed (the next copy compares everything)';
    this.jobLog(j, Date.now(), j.detail);
  };
  var groupBaseTick = W.tick;
  W.tick = function () { groupBaseTick.apply(this, arguments); this.pairTick(); this.groupsTick(); };
  W.groupsHandle = function (name, action, method, body, q) {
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
    if (action === 'together' && method === 'GET') return this.together(name, name === 'erp-shop' ? [] : this.groupJobs(name), 'app_group');
    if (action === 'cutover-time' && method === 'GET') return this.cutoverTime(this.groupJobs(name), q, null, true);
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
        if ('at_once' in body) this.groupJobs(name).forEach(function (j) { if (self.pairsOf(j).length) self.pairSet(j, !body.at_once); });
        var w = this.groupNotReady(g, this.groupJobs(name)).length ? null : this.groupWaits(g);
        if (w) { this.groupPlan(g, iso(Date.now()), who, w); out.cutover_waits = w.why; break; }
        this.groupCutStart(g);
        out.done = Object.keys(g._cut.members); out.cutover = this.groupCutView(g);
        break;
      case 'plan':
        if (active) throw fail('application group ' + name + ' is being cut over already');
        if (!body.at) { this.groupPlan(g); break; }
        if (isNaN(Date.parse(body.at)) || Date.parse(body.at) < Date.now() - 60000) throw fail('the time of a planned cutover is in the future');
        if ('at_once' in body) this.groupJobs(name).forEach(function (j) { if (self.pairsOf(j).length) self.pairSet(j, !body.at_once); });
        this.groupPlan(g, iso(Date.parse(body.at))); out.at = g.cutover_plan;
        break;
      case 'retry': case 'start-good': case 'give-up':
        var c = g._cut;
        if (!active || (action !== 'give-up' && !c.hold)) throw fail('the group\'s cutover is not held: there is nothing to ' + (action === 'retry' ? 'try again' : 'decide'));
        var undo = action === 'give-up' && this.groupUndo(g);
        if (undo && undo.confirm && String(body.confirm || '') !== undo.confirm) throw fail('new VMs of this group were started: ' + undo.started.join(', ') + '. Giving up powers them off, and what was written on them since stays on their disks only. To confirm, type: ' + undo.confirm);
        var ids = Object.keys(c.members).filter(function (id) { return self.jobs[id] && !c.members[id].left; });
        if (action === 'retry') {
          var again = ids.filter(function (id) { return self.jobs[id].state === 'failed'; });
          again.forEach(function (id) { self.startPass(self.jobs[id], true); });
          decided(c, who, again.length ? 'try again: ' + again.map(function (id) { return self.jobs[id].name; }).join(', ') : 'wait longer');
        } else if (action === 'start-good') {
          var late = c.hold.why === 'too-long', left = ids.filter(function (id) { return self.jobs[id].state === 'failed' || late && !self.jobs[id].group_wait; });
          left.forEach(function (id) { c.members[id].left = true; c.members[id].note = 'left out by ' + who + ': ' + (self.jobs[id].state === 'failed' ? 'its cutover had failed' : 'it was not ready in time'); });
          decided(c, who, 'start the ones that are good, without ' + left.map(function (id) { return self.jobs[id].name; }).join(', '));
        } else {
          decided(c, who, 'give up'); c.why = 'given up by ' + who;
          if (undo) { c.phase = 'giving-up'; c.tier = 1; } else {
            ids.forEach(function (id) { self.groupTakenBack(g, self.jobs[id]); });
            c.phase = 'given-up'; c.ended = iso(Date.now());
          }
        }
        out.cutover = this.groupCutView(g);
        break;
      case 'go-back':
        var all = this.groupJobs(name), way = this.groupWayBack(g, all), old = g._cut || { members: {}, before: {}, decisions: [] };
        if (!way) throw fail(active ? 'the cutover of this group is still running: to return to the sources, give it up' : 'no machine of this group runs on its new VM: there is nothing to go back from');
        if (String(body.confirm || '') !== way.confirm) throw fail('new VMs of this group were started: ' + way.started.join(', ') + '. Going back powers them off, and what was written on them since stays on their disks only. To confirm, type: ' + way.confirm);
        g._cut = Object.assign({ id: 'gc' + Date.now().toString(36), by: '', why: '' }, old, { phase: 'going-back', tier: 1, tiers: groupCounts(all).tiers, hold: null, ended: null, later: [], back_asked: iso(Date.now()), back_by: who,
          members: {}, before: Object.assign({}, old.before, old.members), decisions: old.decisions.slice() });
        decided(g._cut, who, 'go back with the whole group');
        all.forEach(function (j) { if (j.state === 'done') g._cut.members[j.id] = Object.assign({}, old.members[j.id], { tier: j.app_tier || 1, off: false, left: false }); });
        this.groupPlan(g);
        out.cutover = this.groupCutView(g);
        break;
      default: throw fail('no such action: ' + action, 404);
    }
    this._rowsClean = false;
    this.changed();
    return out;
  };

  // The network as it is now: a change nobody kept within its minute is taken back.
  W.netAs = function (s) { this.net.settings = s; this.net.addresses[0].addr = s.ip; this.net.gateway = s.gw; this.net.dns = String(s.dns || '').trim().split(/\s+/).filter(Boolean); };
  W.netTurn = function () { var p = this.net.pending; if (p && Date.now() > Date.parse(p.rolls_back_at)) { this.net.pending = null; this.netAs(p.before); } };
  W.netSeed = function () {
    if (this.net) return;
    this.net = { managed: true, settings: { net: 'static', ip: '192.0.2.50/24', gw: '192.0.2.1', dns: '192.0.2.53 192.0.2.54', nic: 'ens192' },
      addresses: [{ nic: 'ens192', mac: '00:50:56:00:00:2a', addr: '192.0.2.50/24' }], gateway: '192.0.2.1', dns: ['192.0.2.53', '192.0.2.54'], kept: !!this.auth.persistent };
  };

  // ------------------------------------------------ the migration report
  // What is open on the machines that are cut over (reportmarks.go): a row of
  // the check that needs a look, a new VM nothing has confirmed, an address
  // to look at, a source whose power was cut, shared folders on a disk that was
  // not copied; and the ticks people set.
  var RP = {
    en: { up: 'Check that the new system is up', answers: 'Find why the new VM does not answer on its IP address', websites: 'Find why web sites of the new VM do not answer as before', serves: 'Find why a service of the new VM did not open its UDP port', calls: 'Correct the new VM\'s connections to other machines', 'old-works': 'Shut the old machine down, or stop its programs that do the new VM\'s work', clock: 'Set the time on the new VM, and a time server for it', desk: 'Sign in on the new VM\'s console, so that the programs of its desktop run', activation: 'Activate Windows on the new VM', kernels: 'Make the ramdisk of another kernel on the new VM, if that kernel is still needed', 'own-services': 'Find why services of the new VM do not run, and start them', disks: 'Put the drives of the new VM in order', check: 'Look at what the check after the cutover found', 'on-again': 'The old machine runs again: shut it down, or go back to it', 'not-shut-down': 'Shut the old machine down',
      ip: 'Check the new IP addresses, and what names the old ones', ipSub: 'The new VM reports other IP addresses than the source had. Check that they are right, and change what names the old ones: DNS, firewall rules, other programs.',
      cut: 'Check the databases and services', cutSub: "The source's power was cut before its final copy, so the new VM's disks are as after a power cut. Check its databases and services.",
      usb: 'Connect the disk on USB, or copy its shared folders', usbSub: 'Shared folders of the old machine are on a disk on USB that was not copied. Connect that disk to the new VM and restart the VM, or copy the folders to the new VM.' },
    th: { up: 'ตรวจว่าระบบใหม่ทำงานแล้ว', answers: 'หาสาเหตุที่ VM ใหม่ไม่ตอบที่ IP ของเครื่อง', websites: 'หาสาเหตุที่เว็บไซต์บน VM ใหม่ไม่ตอบเหมือนเดิม', serves: 'หาสาเหตุที่ service บน VM ใหม่ไม่เปิด port UDP', calls: 'แก้การเชื่อมต่อจาก VM ใหม่ไปยังเครื่องอื่น', 'old-works': 'ปิดเครื่องเดิม หรือหยุดโปรแกรมบนเครื่องเดิมที่ทำงานซ้ำกับ VM ใหม่', clock: 'ตั้งเวลาบน VM ใหม่ และตั้ง time server ให้เครื่อง', desk: 'sign in ที่ console ของ VM ใหม่ เพื่อให้โปรแกรมบน desktop ทำงาน', activation: 'activate Windows บน VM ใหม่', kernels: 'สร้าง ramdisk ของ kernel อื่นบน VM ใหม่ ถ้ายังต้องใช้ kernel นั้น', 'own-services': 'หาสาเหตุที่ service บน VM ใหม่ไม่ทำงาน แล้ว start', disks: 'จัดการไดรฟ์บน VM ใหม่ให้ครบเหมือนเครื่องเดิม', check: 'ดูสิ่งที่การตรวจหลัง Cutover พบ', 'on-again': 'เครื่องเดิมกลับมาทำงานอีก: ให้ปิด หรือย้อนกลับไปใช้เครื่องนั้น', 'not-shut-down': 'ปิดเครื่องเดิม',
      ip: 'ตรวจ IP ใหม่ และแก้สิ่งที่อ้างถึง IP เดิม', ipSub: 'VM ใหม่รายงาน IP ที่ไม่ตรงกับของต้นทาง ให้ตรวจว่าถูกต้อง และแก้สิ่งที่อ้างถึง IP เดิม: DNS, กฎ firewall, โปรแกรมอื่น',
      cut: 'ตรวจฐานข้อมูลและ service', cutSub: 'ต้นทางถูก power off ก่อนการคัดลอกรอบสุดท้าย ดิสก์ของ VM ใหม่จึงเหมือนหลังไฟดับ ให้ตรวจฐานข้อมูลและ service บน VM ใหม่',
      usb: 'ต่อดิสก์ USB หรือคัดลอกโฟลเดอร์ที่แชร์บนดิสก์นั้น', usbSub: 'โฟลเดอร์ที่แชร์ของเครื่องเดิมอยู่บนดิสก์ USB ที่ไม่ได้คัดลอก ให้ต่อดิสก์นั้นเข้ากับ VM ใหม่แล้วรีสตาร์ต VM หรือคัดลอกโฟลเดอร์ไปไว้บน VM ใหม่' }
  };
  function queryOf(path) {
    var q = {};
    ((path.split('?')[1]) || '').split('&').forEach(function (kv) { var x = kv.split('='); if (x[0]) { var k = decodeURIComponent(x[0]); (q[k] = q[k] || []).push(decodeURIComponent((x[1] || '').replace(/\+/g, ' '))); } });
    return q;
  }
  W.reportPick = function (q) {
    var one = function (k) { return (q[k] || [])[0] || ''; }, self = this, ask = {}, all = [], n = 1, r;
    Object.keys(q).forEach(function (k) { if (['job', 'app_group', 'lang', 'tz', 'done', 'list', 'wave'].indexOf(k) < 0) ask[k] = q[k].length > 1 ? q[k] : q[k][0]; });
    if (q.wave && (one('wave') || one('list') === '1')) ask.wave = one('wave');
    do { r = this.machines(Object.assign({}, ask, { page: n++, page_size: 1000, facets: '0' })); all = all.concat(r.machines); } while (all.length < r.total);
    all = all.map(function (x) { return self.jobs[x.id]; }).filter(function (j) { return j && (!one('job') || j.id === one('job')) && (!one('app_group') || j.app_group === one('app_group')) && (one('done') !== '1' || j.state === 'done'); });
    if (one('job') && !all.length) throw fail('no such job', 404);
    return all;
  };
  W.reportPoints = function (j) {
    var c = j.check, l = [], t = (this.reportTicks || {})[j.id] || {}, w = c && c.person;
    if (j.state !== 'done') return l;
    var add = function (id, kind, text, why, word) { l.push({ id: id, kind: kind, text: text, why: why, mark: t[id] || (word ? w : null), word: !t[id] && !!word }); };
    if (j.source_power_cut) add('powercut', 'todo', 'cut');
    var usb = (((this.nodes[j.source_node] || {}).machine || {}).usb_disks || []).filter(function (d) { return (d.shares || []).length && arr(j.disks).indexOf(d.name) < 0; });
    if (usb.length) add('usb', 'todo', 'usb', usb.map(function (d) { return d.name + ': ' + d.shares.join(', '); }).join('; '));
    if (!c) return l;
    var of = (j.source_unsure || {}).found; // reportmarks.go ptVariants
    (c.rows || []).forEach(function (r) { if (r.state === 'look') add('look.' + (r.key !== 'source-off' ? r.key : of ? 'source.' + of : 'source'), 'look', r.key === 'source-off' && of || (RP.en[r.key] ? r.key : 'check'), r.text, w); });
    if (c.state === 'pending' || w && w.was === 'pending') add('up', 'check', 'up', c.why || (c.rows || []).filter(function (r) { return r.key === 'up'; }).map(function (r) { return r.text; })[0], w);
    // One Linux machine in twenty came up with another address.
    else if (parseInt(String(j.id).replace(/\D/g, ''), 10) % 20 === 0) add('ip.other', 'todo', 'ip', (c.rows || []).filter(function (r) { return r.key === 'cards' && r.state === 'unknown'; }).map(function (r) { return r.text; })[0]);
    return l;
  };
  W.reportOpen = function (path) {
    var q = queryOf(path), self = this, words = RP[(q.lang || [])[0] === 'th' ? 'th' : 'en'], js = this.reportPick(q), by = {}, rank = { look: 0, check: 1, todo: 2 };
    var out = { machines: js.length, cut_over: 0, not_finished: 0, checked: 0, look: 0, pending: 0, open: 0, done: 0, points: [] };
    if (q.job) out = Object.assign({ name: js[0].name }, out);
    js.forEach(function (j) {
      if (j.state !== 'done') { out.not_finished++; return; }
      out.cut_over++;
      if (HC.core.leftOff(j)) out.left_off = (out.left_off || 0) + 1; else out[j.check && j.check.state || 'pending']++;
      self.reportPoints(j).forEach(function (p) {
        var g = by[p.id], m = { id: j.id, name: j.name };
        if (!g) { g = by[p.id] = { id: p.id, kind: p.kind, text: words[p.text], open: 0, done: 0, machines: [], _d: [] }; if (words[p.text + 'Sub']) g.sub = words[p.text + 'Sub']; out.points.push(g); }
        if (p.why) m.why = p.why;
        if (!p.mark) { g.open++; out.open++; g.machines.push(m); return; }
        m.done = p.mark.at; m.by = p.mark.by; if (p.mark.note) m.note = p.mark.note; if (p.word) m.word = true;
        g.done++; out.done++; g._d.push(m);
      });
    });
    out.points.sort(function (a, b) { return rank[a.kind] - rank[b.kind] || b.open + b.done - a.open - a.done; });
    out.points.forEach(function (g) { var all = g.machines.concat(g._d); delete g._d; g.machines = all.slice(0, 200); if (all.length > 200) g.more = all.length - 200; });
    return out;
  };
  W.reportMarks = function (path, b) {
    var self = this, want = arr(b.points), ids = arr(b.ids), who = this.session ? this.session.name : 'admin', n = 0, orders = [], res = { points: 0, machines: 0, refused: [] };
    if (!want.length) throw fail('say which points (points): the ids of GET /api/migration-report/open');
    if (!ids.length && b.expect == null) throw fail('give the machines (ids), or say how many points you expect this to change (expect)');
    if (Array.from(String(b.note || '')).length > 500) throw fail('the note has ' + Array.from(b.note).length + ' characters: at most 500');
    this.reportPick(queryOf(path)).forEach(function (j) {
      if (j.state !== 'done' || ids.length && ids.indexOf(j.id) < 0) return;
      var l = self.reportPoints(j).filter(function (p) { return (want.indexOf('*') >= 0 || want.indexOf(p.id) >= 0) && !!p.mark === !!b.undo; });
      if (l.length) { orders.push([j, l]); n += l.length; } else if (ids.length) res.refused.push({ id: j.id, name: j.name, reason: b.undo ? 'nobody has marked this point as done on it' : 'this point is no longer open on it' });
    });
    if (b.expect != null && +b.expect !== n) throw fail('this is about ' + n + ' points now, not ' + b.expect + ': nothing was done; look at the list again', 409);
    var ticks = this.reportTicks || (this.reportTicks = {});
    orders.forEach(function (o) {
      var j = o[0], t = ticks[j.id] || (ticks[j.id] = {}), at = iso(Date.now()), note = String(b.note || '').trim();
      o[1].forEach(function (p) {
        res.points++;
        if (b.undo && p.word) { j.check = Object.assign({}, j.check, { state: j.check.person.was, why: j.check.person.why }); delete j.check.person; delete j.check.closed; }
        else if (b.undo) delete t[p.id];
        else if (p.id === 'up') { j.check = Object.assign({}, j.check, { state: 'checked', closed: true, person: { by: who, at: at, was: 'pending', rows: [], why: j.check.why } }); delete j.check.why; if (note) j.check.person.note = note; }
        else { t[p.id] = { by: who, at: at }; if (note) t[p.id].note = note; }
      });
      // Every finding of the check looked at: the machine is checked.
      var looks = self.reportPoints(j).filter(function (p) { return p.kind === 'look'; });
      if (looks.length && !(j.check && j.check.person)) j.check = Object.assign({}, j.check, { state: looks.every(function (p) { return p.mark; }) ? 'checked' : 'look', why: looks[0].why });
      res.machines++;
      self.jobLog(j, Date.now(), who + ' marked as ' + (b.undo ? 'open again' : 'done') + ': ' + o[1].map(function (p) { return RP.en[p.text]; }).join('; ') + (note ? '. Note: ' + note : ''));
    });
    this._rowsClean = false; this.changed();
    return res;
  };

  // ------------------------------------------------------------ routes
  var READ_OK = /^\/api\/(me|events|migration-report\/open|machines|summary|waves(\/[^/]+(\/(together|cutover-time))?)?|app-groups(\/[^/]+(\/(together|cutover-time))?)?|connections|jobs\/[^/]+|jobs\/batch(\/[^/]+)?|capabilities|auth|enroll)$/;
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
      this.secondCheck(a, body.otp, 401);
      this.session = a; this.sessionEnds = Date.now() + 12 * H; this.auth.signedIn = true; this._seenRows = null;
      this.passwordOnly = !a.second;
      return { token: 'demo-session-' + a.name, expires: iso(this.sessionEnds), account: shownAccount(a), second_factor_setup: this.secondView().setup || undefined };
    }
    if (p === '/api/login') {
      if (!body.token && this.auth.password && body.password && !/wrong/.test(body.password)) this.secondCheck(this.auth, body.otp, 401);
      this.session = null; this._seenRows = null; this.passwordOnly = !body.token && !this.auth.second;
      return Object.assign(baseHandle.call(this, path, o), { second_factor_setup: this.secondView().setup || undefined });
    }
    if (p === '/api/logout') { this.session = null; this._seenRows = null; }
    if (this.session && this.sessionEnds && Date.now() > this.sessionEnds) { this.session = null; this.auth.signedIn = false; throw fail('your session ended: sign in again', 401); }
    if (p === '/api/auth') { var au = baseHandle.call(this, path, o); au.accounts = !!(this.accounts && Object.keys(this.accounts).length); return au; }
    if (!this.auth.signedIn || !/^\/api\//.test(p) || /^\/api\/(login|logout|auth|setup)$/.test(p)) return baseHandle.call(this, path, o);
    if (this.secondView().setup && !/^\/api\/(me(\/second-factor)?|capabilities)$/.test(p)) throw fail('this manager asks for a second factor: set it up first', 403, 'second_factor_setup');
    // Whether what the call names was there before it: an add or a change.
    var was = method === 'GET' || !body ? null : { dest: !!(this.dests || {})[body.name], conn: !!(this.conns || {})[body.name || String(body.url || '').replace(/^https?:\/\//, '')] };
    var of = method !== 'GET' && /^\/api\/jobs\/([^/]+)\//.exec(p); // of a machine that is removed now, only the record knows the name afterwards
    if (of && this.jobs[of[1]]) was = Object.assign(was || {}, { job: this.jobs[of[1]].name });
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
    if (lim && !/^\/api\/me\/(password|second-factor)$/.test(p)) {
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
      if (method !== 'GET' && !/^\/api\/(machines\/act|migration-report\/marks|jobs(\/batch)?|jobs\/[^/]+\/[a-z-]+|waves\/[^/]+\/[a-z-]+|app-groups(\/[^/]+(\/[a-z-]+)?)?|mappings\/resolve)$/.test(p)) throw this.mayNot(/^\/api\/waves/.test(p) ? 'change waves themselves (admins do)' : 'do this (admins do)');
      if ((m = /^\/api\/waves\/([^/]+)/.exec(p)) && !this.mayWave(decodeURIComponent(m[1]))) throw fail('no such wave', 404);
      if ((m = /^\/api\/jobs\/([^/]+)$/.exec(p)) && m[1] !== 'batch' && !this.visibleRows(this.machineRowsAll()).some(function (r) { return r.id === m[1]; })) throw fail('no such job', 404);
    }
    if (p === '/api/capabilities') return { version: W.VERSION, features: FEATURES.slice() };
    if (p === '/api/me') return this.me();
    if (p === '/api/me/second-factor' && method === 'POST') return this.secondSet(body);
    if (p === '/api/me/password' && method === 'POST') return baseHandle.call(this, '/api/password', o);
    if (p === '/api/migration-report/open' && method === 'GET') return this.reportOpen(path);
    if (p === '/api/migration-report/marks' && method === 'POST') return this.reportMarks(path, body);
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
    if ((m = /^\/api\/app-groups(?:\/([^/]+))?(?:\/([a-z-]+))?$/.exec(p))) return this.groupsHandle(m[1] ? decodeURIComponent(m[1]) : '', m[2] || '', method, body, q);
    // Waves.
    if (p === '/api/waves' && method === 'GET') return { waves: this.wavesList() };
    if (p === '/api/waves' && method === 'POST') {
      this.waves = this.waves || {};
      if (this.waves[body.name]) throw fail('a wave called ' + body.name + ' exists already', 409);
      this.checkWave(body);
      this.waves[body.name] = Object.assign({ interval_min: 0, max_copies: 0, limit_mbps: 0, target: null, source_after: 'keep', note: '' }, clone(body), { created: iso(Date.now()) });
      this.giveTimes(this.waves[body.name], body);
      this.changed();
      return this.waveView(this.waves[body.name], this.machineRows());
    }
    if ((m = /^\/api\/waves\/([^/]+)(\/([^/]+))?$/.exec(p))) {
      var wn = decodeURIComponent(m[1]), w = (this.waves || {})[wn];
      if (!w) throw fail('no such wave', 404);
      if (m[3] === 'together' && method === 'GET') return this.together(wn, wn === 'w-finance' ? this.waveJobs(wn).map(function (id) { return self.jobs[id]; }) : [], 'wave');
      if (m[3] === 'cutover-time' && method === 'GET') return this.cutoverTime(this.waveJobs(wn).map(function (id) { return self.jobs[id]; }), q, w);
      if (m[3] === 'rename' && method === 'POST') return this.waveRename(w, body.to);
      if (m[3] && method === 'POST') return this.waveAction(w, m[3], body);
      if (method === 'GET') {
        var wjs = this.waveJobs(wn).map(function (id) { return self.jobs[id]; });
        // As the manager: the wave itself is a field of its own here (in the list of waves it is not).
        var view = this.waveView(w, this.machineRows()), out = { wave: view, state: view.state, counts: view.counts, jobs: this.waveJobs(wn), own: this.waveOwn(w), sources: this.sourcesOf(wjs.filter(function (j) { return j.state !== 'cutover'; })), split_networks: this.splitNets(wn), finish: this.finishOf(wjs) };
        delete view.state; delete view.counts;
        return Object.assign(out, this.putRight(wjs));
      }
      if (method === 'PUT') {
        this.checkWave(Object.assign({}, body, { name: wn }));
        var nw = this.waves[wn] = Object.assign(clone(body), { name: wn, created: w.created, times: w.times });
        this.giveTimes(nw, body);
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
      if (method === 'GET') { var sess = this.acctSessions || {}, me = s ? s.name : ''; return { accounts: vals(this.accounts).map(function (a) { var c = shownAccount(a), n = (sess[a.name] || 0) + (a.name === me ? 1 : 0); if (n) c.sessions = n; return c; }).sort(function (a, b) { return a.name < b.name ? -1 : 1; }) }; }
      if (method === 'POST') {
        if (!/^[a-z0-9][a-z0-9._-]{0,31}$/.test(body.name || '')) throw fail('a name has 1 to 32 small letters, digits, dots, dashes or underscores');
        if (this.accounts[body.name]) throw fail('an account called ' + body.name + ' exists already', 409);
        if (String(body.password || '').length < 12) throw fail('the password needs at least 12 characters');
        if (['admin', 'operator', 'read-only'].indexOf(body.role) < 0) throw fail('role is admin, operator or read-only');
        this.accounts[body.name] = { name: body.name, role: body.role, disabled: false, created: iso(Date.now()), created_by: s ? s.name : 'admin', scope: clone(body.scope || {}) };
        this.changed(); return shownAccount(this.accounts[body.name]);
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
        if (body.second_factor === false) delete ac.second;
        this.changed(); return shownAccount(ac);
      }
      return shownAccount(ac);
    }
    // Housekeeping.
    if (p === '/api/archive' && method === 'GET') {
      var aq = String(q.q || '').toLowerCase(), list = this.archiveList().filter(function (x) { return (!aq || (x.name + ' ' + x.id + ' ' + x.destination + ' ' + x.source).toLowerCase().indexOf(aq) >= 0) && (!q.wave || x.wave === q.wave); });
      var off = +q.offset || 0, lim2 = Math.min(1000, +q.limit || 100);
      return { total: list.length, items: list.slice(off, off + lim2) };
    }
    if (p === '/api/archive/run' && method === 'POST') return { archived: 0 };
    if (p === '/api/restore' && method === 'POST') {
      if (!body || body.format !== 'hcimig-backup/1') throw fail('this is not an hcimig backup file');
      if (body.manager_id && body.manager_id !== W.MANAGER_ID && !(body.state && body.state.manager_id === body.manager_id)) throw fail('the manager id in the file (' + body.manager_id + ') does not match the one in its state');
      this.restoreStaged = { manager_id: body.manager_id || W.MANAGER_ID, at: iso(Date.now()) };
      return { ok: true, manager_id: body.manager_id || W.MANAGER_ID, jobs: (body.state && body.state.jobs || []).length, archived: (body.archive || []).length, signins: body.signins ? Object.keys(body.signins).length : 0, applies: 'at the next start of the manager: restart it now',
        note: body.certificate || !body.manager_id || body.manager_id === W.MANAGER_ID ? undefined : 'the backup is of an earlier release and does not hold the manager\'s certificate: this manager keeps its own, and agents and boot images of another manager refuse it. If this is another computer, copy manager.crt and manager.key from the old manager\'s data folder into this one\'s and restart, or install the agents again' };
    }
    if (p === '/api/audit' && method === 'GET') {
      this.auditSeed();
      var lim3 = Math.min(1000, +q.limit || 200);
      // Filters and pages as docs/api.md (GET /api/audit): actor, action_prefix, since, until, before, q; and what a machine is called.
      var here = this.jobs, called = function (x) { return here[x.target] ? here[x.target].name : /^(job|machines)[.]/.test(x.action) && x.f && x.f.name || ''; };
      var got = this.audit.filter(function (x) {
        return (!q.target || x.target === q.target) && (!q.q || (x.target + '\n' + called(x)).toLowerCase().indexOf(String(q.q).trim().toLowerCase()) >= 0) && (!q.action || x.action === q.action) && (!q.actor || x.actor === q.actor) &&
          (!q.action_prefix || x.action.indexOf(q.action_prefix) === 0) && (!q.since || x.at >= q.since) && (!q.until || x.at <= q.until) && (!q.before || x.at < q.before);
      });
      var page3 = got.slice(0, lim3).map(function (x) { var n = called(x); return n ? Object.assign({}, x, { name: n }) : x; });
      return { entries: page3, next_before: got.length > lim3 ? page3[page3.length - 1].at : '' };
    }
    if (p === '/api/manager/address') {
      this.netSeed(); this.netTurn();
      var own = this.net.settings.ip.split('/')[0], nm = this.mgrName || (this.mgrName = { name: '' });
      if (method === 'POST') {
        var want = String(body.name || '').trim().toLowerCase();
        if (want && !/[a-z]/.test(want)) throw fail(want + ' is not an address of this manager (it has ' + own + ')');
        if (want && !body.anyway && !/^(hcimig|mgr)[.]example[.]com$/.test(want)) throw Object.assign(fail('the DNS server that this manager asks does not know ' + want, 409), { body: { check: 'lookup', leads_to: [], ip: own } });
        nm.name = want;
      }
      return Object.assign({ name: nm.name, card: '', ip: own, port: 8443, called: (nm.name || own) + ':8443', fixed: '', suggest: '', know: 12, of: 12 }, nm.moved ? { moved: nm.moved } : {});
    }
    if (p === '/api/manager/network') {
      this.netSeed(); this.netTurn();
      if (method === 'PUT') {
        if (this.net.pending) throw fail('a change is waiting for its confirmation: confirm it or wait until it is rolled back', 409);
        if (body.net === 'dhcp' && body.dns) throw fail('with DHCP the DNS server comes from DHCP');
        if (body.ip && !/^\d+\.\d+\.\d+\.\d+\/\d+$/.test(body.ip)) throw fail('the address is an IPv4 address with its prefix, such as 192.0.2.50/24');
        if (body.dns && !String(body.dns).trim().split(/\s+/).every(function (x) { return /^\d+\.\d+\.\d+\.\d+$/.test(x); })) throw fail('each DNS server is an IPv4 address, separated by spaces');
        var before = clone(this.net.settings), next = Object.assign(clone(before), body);
        this.net.pending = { settings: next, before: before, rolls_back_at: iso(Date.now() + 60000) };
        this.netAs(next);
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
        if (tz && !/^[A-Z][A-Za-z_]+(\/[A-Za-z_+-]+)+$|^UTC$|^[+-]\d\d:\d\d$/.test(tz)) throw fail('time_zone: a zone name such as Asia/Bangkok, an offset such as +07:00, or empty for the zone of whoever asks (not "' + tz + '")');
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
    if (p === '/api/options' && method === 'POST' && body.second_factor_required != null) {
      if (body.second_factor_required && !(s || this.auth).second) throw fail('second_factor_required: set up the second factor of your own sign-in first, so that it is known to work before everybody needs one', 409);
      this.options.second_factor_required = !!body.second_factor_required; this.changed(); return this.optionsNow();
    }
    if (p === '/api/options' && method === 'GET') return this.optionsNow();
    // A job's target after creation.
    if ((m = /^\/api\/jobs\/([^/]+)\/target$/.exec(p)) && method === 'PUT') {
      var tj = this.jobs[m[1]]; if (!tj) throw fail('no such job', 404);
      if (tj.test && body.destination && body.destination !== tj.destination) throw fail('this machine has a test VM (' + tj.test.vm.name + '): end the test first, so that it does not stay on the platform unnoticed');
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
    if ((m = /^\/api\/jobs\/([^/]+)\/addresses$/.exec(p)) && method === 'POST') {
      if (!this.jobs[m[1]]) throw fail('no such job', 404);
      return this.setAddresses(this.jobs[m[1]], body.cards);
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
    if (this.options.second_factor_required) r.second_factor_required = true;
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
    this.sayNets(j);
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
