/* hcimig console: the demo's answers for planning from a list (plan.js,
   /api/plans). The demo reads no file: whatever file is chosen, the list
   is the VMs of the first vCenter of the demo with a plan for some of
   them, one machine that is nowhere and one template, so every state of
   the page can be seen. Every name here is invented. */
(function (root) {
  'use strict';
  var HC = root.HC, W = HC.demo.World.prototype;
  function fail(msg, status) { var e = new Error(msg); e.status = status || 400; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function clone(x) { return JSON.parse(JSON.stringify(x)); }
  var MB = 1048576;
  var BASIS = 'From the list only: nothing was asked of any platform or machine. Every machine is checked again, against the machine itself, when it is added.';
  var UNKNOWN = ['whether the machine still exists and looks as the list says (the list is as old as its export)',
    'whether its disks are encrypted inside the system (BitLocker, LUKS) or by the platform',
    'what runs in it: a database, a domain controller or a cluster member needs its own cutover plan',
    'how much it writes per hour, so how long each copy after the first takes',
    'whether the destination has the room, the networks and the limits for it: checked when the machine is added and before the new VM is created',
    'snapshots it has now, and whether a backup holds it at the time of a copy',
    'fixed addresses and other settings inside the system: read from the machine at the first copy'];
  var FLAG_TEXT = { rdm: 'has a raw device mapping (RDM): its data is on a LUN, not in a disk file, and cannot be read from outside', template: 'is a template: convert it to a virtual machine to migrate it' };
  var STATES = ['add', 'update', 'same', 'not-planned', 'skip', 'ambiguous', 'unmatched', 'refused'];
  var RANK = { refused: 0, ambiguous: 1, unmatched: 2, add: 3, update: 4, 'not-planned': 5, same: 6, skip: 7 };

  var W2012 = 'run with Windows Server 2012 R2 from a disk image file; the agent inside it, and Server 2012 without R2, have not been run';

  function systemOf(guest) {
    var g = String(guest || '');
    if (/Windows Server (2016|2019|2022|2025)/.test(g)) return ['Windows Server ' + /2016|2019|2022|2025/.exec(g)[0], 'tested', ''];
    if (/Windows Server 2012/.test(g)) return ['Windows Server 2012 / 2012 R2', 'tested', W2012];
    if (/Windows Server/.test(g)) return ['Windows Server ' + (/\d{4}/.exec(g) || [''])[0], 'untested', 'not run in the lab yet: try one machine first'];
    if (/Ubuntu/.test(g)) return ['Ubuntu', 'tested', ''];
    if (/Red Hat/.test(g)) return ['Red Hat Enterprise Linux', 'tested', ''];
    if (/CentOS 7/.test(g)) return ['CentOS 7', 'tested', ''];
    return [g || 'Not named', g ? 'untested' : 'not-known', ''];
  }
  W.planSource = function () {
    var self = this;
    return Object.keys(this.conns).map(function (k) { return self.conns[k]; }).filter(function (c) { return c.kind === 'vsphere'; })[0] || null;
  };
  // planRowsOf: the rows the demo "reads" from any file: three VMs already
  // added, nine not added yet (seven with a wave and a destination), one
  // machine that is on no connection and one template. One goes into another
  // network, with its new address in the list. A newer list (old:
  // the rows before it) plans one more of them and has one more VM.
  W.planRowsOf = function (old) {
    var self = this, conn = this.planSource(), vms = conn ? this.vmsOf(conn, {}).vms : [];
    var dest = Object.keys(this.dests).filter(function (k) { return self.dests[k].driver !== 'manual'; })[0] || '';
    var row = function (v, wave, planned, i) {
      var s = systemOf(v.guest), o = v.origin || {}, mb = Math.round((v.disk_bytes || 40 * 1024 * MB) / MB);
      return { key: 'r:' + v.ref + '|' + v.name.toLowerCase(), name: v.name, ref: v.ref, datacenter: o.datacenter || '', cluster: o.cluster || '', host: o.host || '', folder: o.folder || '',
        power: v.power === 'poweredOn' ? 'on' : 'off', os: v.guest || '', cpus: v.cpus || 2, memory_mb: v.memory_mb || 4096, disks: v.disks || 1, nics: 1,
        provisioned_mb: mb, used_mb: Math.round(mb * 0.6), guest_used_mb: -1, platform: 'vmware',
        new_address: i === 1 ? '192.168.40.47/24' : undefined, wave: wave, group: i < 3 ? 'shop' : '', order: i < 3 ? i + 1 : 0, destination: planned ? dest : '', owner: i < 3 ? 'A. Person' : '',
        system: s[0], verdict: s[1], route: 'agentless', why: s[2] ? [s[2]] : [] };
    };
    if (old) {
      var rows2 = clone(old), has = {};
      rows2.forEach(function (r) { has[r.ref || ''] = true; });
      var open = rows2.filter(function (r) { return !r.wave && !r.destination && r.route !== 'skip' && r.ref; })[0];
      if (open) { open.wave = 'w-list-2'; open.destination = dest; }
      var more = vms.filter(function (v) { return !v.added && !has[v.ref]; })[0];
      if (more) rows2.splice(rows2.length - 2, 0, row(more, 'w-list-2', true, 99));
      return { rows: rows2, changed: open ? [open.name] : [], added: more ? [more.name] : [] };
    }
    var rows = vms.filter(function (v) { return v.added; }).slice(0, 3).map(function (v, i) { return row(v, i === 0 ? 'w-list-1' : '', true, 99); })
      .concat(vms.filter(function (v) { return !v.added; }).slice(0, 9).map(function (v, i) { return row(v, i < 5 ? 'w-list-1' : i < 7 ? 'w-list-2' : '', i < 7, i); }));
    rows.push({ key: 'n:///old-fileserver', name: 'old-fileserver', power: 'on', os: 'Microsoft Windows Server 2012 (64-bit)', cpus: 4, memory_mb: 16384, disks: 3, nics: 1, provisioned_mb: 2048000, used_mb: 1536000, guest_used_mb: -1, platform: 'vmware',
      flags: ['rdm'], wave: 'w-list-2', destination: dest, system: 'Windows Server 2012 / 2012 R2', verdict: 'tested', route: 'agent', why: [FLAG_TEXT.rdm + '; use the hcimig agent inside it', W2012] });
    rows.push({ key: 'n:///tpl-ubuntu-2204', name: 'tpl-ubuntu-2204', power: 'off', os: 'Ubuntu Linux (64-bit)', template: true, cpus: 2, memory_mb: 2048, disks: 1, nics: 1, provisioned_mb: 20480, used_mb: 4096, guest_used_mb: -1, platform: 'vmware',
      flags: ['template'], system: 'Ubuntu', verdict: '', route: 'skip', why: [FLAG_TEXT.template] });
    return { rows: rows, changed: [], added: [] };
  };
  function assess(rows) {
    var a = { machines: 0, templates: 0, placeholders: 0, no_disks: 0, powered_on: 0, powered_off: 0, suspended: 0, power_unknown: 0, cpus: 0, memory_mb: 0, provisioned_mb: 0, provisioned_known: 0,
      used_mb: 0, used_known: 0, guest_used_mb: 0, guest_used_known: 0, verdicts: { tested: 0, untested: 0, 'as-is': 0, 'not-known': 0 }, routes: { agentless: 0, agent: 0, off: 0 }, systems: [], flags: [], planned: 0, problems: 0, basis: BASIS, unknown: UNKNOWN.slice() };
    var sys = {}, flags = {};
    rows.forEach(function (r) {
      (r.flags || []).forEach(function (f) { flags[f] = (flags[f] || 0) + 1; });
      if (r.template) { a.templates++; return; }
      a.machines++; a[r.power === 'on' ? 'powered_on' : 'powered_off']++; a.cpus += r.cpus; a.memory_mb += r.memory_mb;
      a.provisioned_mb += r.provisioned_mb; a.provisioned_known++; a.used_mb += r.used_mb; a.used_known++;
      a.verdicts[r.verdict] = (a.verdicts[r.verdict] || 0) + 1; a.routes[r.route] = (a.routes[r.route] || 0) + 1;
      if (r.wave || r.destination) a.planned++;
      var s = sys[r.system] || (sys[r.system] = { system: r.system, family: /Windows/.test(r.system) ? 'windows' : 'linux', verdict: r.verdict, machines: 0, provisioned_mb: 0, note: (r.why || [])[0] && !(r.flags || []).length ? r.why[0] : '' });
      s.machines++; s.provisioned_mb += r.provisioned_mb;
    });
    a.systems = Object.keys(sys).sort().map(function (k) { return sys[k]; });
    a.flags = Object.keys(flags).sort().map(function (f) { return { flag: f, machines: flags[f], text: FLAG_TEXT[f] || f }; });
    return a;
  }
  W.planSees = function (p) { var s = this.session; return !this.limited() || (p.account && p.account === s.name); };
  W.planGet = function (id) {
    var p = (this.plans || {})[id];
    if (!p || !this.planSees(p.meta)) throw fail('no such list', 404);
    return p;
  };
  W.planImport = function (name, replace) {
    this.plans = this.plans || {};
    var s = this.session, now = iso(Date.now()), old = replace ? this.plans[replace] : null;
    if (replace && (!old || !this.planSees(old.meta))) throw fail('there is no list "' + replace + '" to import a newer one over');
    if (!old && Object.keys(this.plans).length >= 20) throw fail('20 lists are kept already: remove one that is no longer needed first');
    var version = old ? old.meta.version + 1 : 1, read = this.planRowsOf(old ? old.rows : null), rows = read.rows;
    var meta = { id: old ? old.meta.id : this.id('l'), name: String(name || 'list').replace(/^.*[\\/]/, '').slice(0, 120) || 'list', kind: /\.xlsx$/i.test(name || '') ? 'rvtools-xlsx' : 'csv',
      created: old ? old.meta.created : now, version: version, account: old ? old.meta.account : s ? s.name : '', bytes: 48211, sha256: 'd3b07384d113edec49eaa6238ad5ff00d3b07384d113edec49eaa6238ad5ff00',
      rows: rows.length, sheets: /\.xlsx$/i.test(name || '') ? ['vInfo', 'vDisk', 'vNetwork', 'vPartition'] : ['machines'], unknown_columns: [], missing_columns: [], notes: [], assessment: assess(rows) };
    if (old) {
      meta.updated = now;
      meta.changes = { added: read.added.length, removed: 0, changed: read.changed.length, same: rows.length - read.added.length - read.changed.length, added_names: read.added, removed_names: [], changed_names: read.changed };
    }
    this.plans[meta.id] = { meta: meta, rows: rows };
    return clone(meta);
  };
  // planOutcome: the rows against a connection's VMs, as the manager's
  // preview answers.
  W.planOutcome = function (p, q) {
    var conn = this.conns[q.connection], self = this;
    if (!conn || this.limited() && (this.session.scope.connections || []).indexOf(conn.name) < 0 && conn.account !== this.session.name) throw fail('no connection called "' + q.connection + '"');
    var vms = this.vmsOf(conn, {}).vms, byName = {}, waves = {}, dests = {}, all = [];
    vms.forEach(function (v) { (byName[v.name.toLowerCase()] = byName[v.name.toLowerCase()] || []).push(v); });
    var only = q.wave ? [q.wave] : (q.waves || []);
    var lim = this.limited(), sc = lim ? this.session.scope : null;
    p.rows.forEach(function (r) {
      if (only.length && only.indexOf(r.wave || '') < 0) return;
      var it = { key: r.key, name: r.name, state: '', wave: r.wave || undefined, group: r.group || undefined, order: r.order || undefined, verdict: r.verdict || undefined };
      var c = byName[r.name.toLowerCase()] || [];
      if (r.route === 'skip') { it.state = 'skip'; it.reason = FLAG_TEXT.template; }
      else if (!c.length) { it.state = 'unmatched'; it.reason = 'no VM of this name (or UUID) in the connection\'s list: list them again if the VM is new, or choose the connection that has it'; }
      else if (c.length > 1) { it.state = 'ambiguous'; it.reason = c.length + ' VMs have this name: ' + c.map(function (v) { return v.name + ' (' + v.ref + ')'; }).join(', ') + '. Give the VM\'s UUID, or its datacenter, cluster and folder, in the list'; }
      else {
        var v = c[0];
        it.by = r.ref === v.ref ? 'id+name' : 'name'; it.ref = v.ref;
        if (v.added && self.jobs[v.added]) {
          var j = self.jobs[v.added];
          it.job = j.id; it.destination = j.destination; it.state = 'same';
          if (r.wave && r.wave !== (j.wave || '') && j.state !== 'done') { it.state = 'update'; it.changes = ['wave: ' + (j.wave || 'none') + ' -> ' + r.wave]; }
        } else if (v.added) { it.state = 'same'; }
        else if (!r.wave && !r.destination) { it.state = 'not-planned'; it.reason = 'the list gives it no wave and no destination: fill one in to add it from the list'; }
        else if (lim && r.wave && !(self.waves || {})[r.wave]) { it.state = 'refused'; it.reason = 'wave ' + r.wave + ' does not exist yet: an admin makes waves'; }
        else if (lim && r.destination && (sc.destinations || []).indexOf(r.destination) < 0 && (sc.destinations || []).indexOf('*') < 0) { it.state = 'refused'; it.reason = 'your account ' + self.session.name + ' may not migrate to destination ' + r.destination; }
        else { it.state = 'add'; it.destination = r.destination; it.decided = 'the list'; if (r.new_address) it.addresses = [{ card: 1, address: r.new_address }]; if (v.power === 'poweredOff') it.off = true; var d = dests[r.destination] || (dests[r.destination] = { destination: r.destination, machines: 0, cpus: 0, memory_mb: 0, disk_mb: 0 }); d.machines++; d.cpus += v.cpus || 0; d.memory_mb += v.memory_mb || 0; d.disk_mb += Math.round((v.disk_bytes || 0) / MB); }
        if ((it.state === 'add' || it.state === 'update') && r.wave) {
          var ex = (self.waves || {})[r.wave], w = waves[r.wave] || (waves[r.wave] = { name: r.wave, exists: !!ex, make: !ex && !lim, machines: 0 });
          w.machines++;
        }
      }
      Object.keys(it).forEach(function (k) { if (it[k] === undefined) delete it[k]; });
      all.push(it);
    });
    var counts = {};
    STATES.forEach(function (s) { counts[s] = 0; });
    all.forEach(function (it) { counts[it.state]++; });
    var s = String(q.q || '').toLowerCase();
    var sel = all.filter(function (it) { return (!q.state || it.state === q.state) && (!s || it.name.toLowerCase().indexOf(s) >= 0); });
    if (!q.state) sel = sel.map(function (it, i) { return [it, i]; }).sort(function (a, b) { return RANK[a[0].state] - RANK[b[0].state] || a[1] - b[1]; }).map(function (x) { return x[0]; });
    var size = Math.min(500, +q.page_size || 100), page = Math.max(1, +q.page || 1);
    if (q.refresh === '1') conn._listedAt = Date.now();
    return { list: p.meta.id, version: p.meta.version, connection: conn.name, listed_at: iso(conn._listedAt || Date.now() - 42000), counts: counts,
      waves: Object.keys(waves).sort().map(function (k) { return waves[k]; }), destinations: Object.keys(dests).sort().map(function (k) { return dests[k]; }),
      off: all.filter(function (it) { return it.off; }).length,
      total: sel.length, page: page, page_size: size, items: sel.slice((page - 1) * size, page * size), applied: false, all: all };
  };
  W.planApply = function (p, body) {
    var self = this, s = this.session;
    if (s && s.role === 'read-only') throw this.mayNot('add machines');
    var o = this.planOutcome(p, { connection: body.connection, waves: body.waves || [], page_size: 100 });
    if (!o.counts.add && !o.counts.update) throw fail('nothing to do: the list adds no machine to this connection and changes none (see the preview for why)');
    var made = [], updated = 0, byWave = {};
    this.waves = this.waves || {};
    o.waves.forEach(function (w) {
      if (!w.make || self.waves[w.name]) return;
      self.waves[w.name] = { name: w.name, interval_min: 0, max_copies: 0, limit_mbps: 0, target: null, source_after: 'keep', note: 'from the list ' + p.meta.name, created: iso(Date.now()) };
      made.push(w.name);
    });
    o.all.forEach(function (it) {
      if (it.state === 'update' && self.jobs[it.job]) { self.jobs[it.job].wave = it.wave; updated++; }
      if (it.state === 'add') { var k = (it.wave || '') + '\n' + it.destination; (byWave[k] = byWave[k] || []).push(it.ref); }
    });
    this.listAddrs = {};
    o.all.forEach(function (it) { if (it.addresses) self.listAddrs[it.ref] = it.addresses; });
    // The demo's batch takes one wave and one destination: one for each of them, and the first says for all how far they are.
    var batch = null;
    Object.keys(byWave).sort(function (a, b) { return byWave[b].length - byWave[a].length; }).forEach(function (k, i) {
      var parts = k.split('\n');
      var setup = Object.assign({}, body.setup || { freeze: true, start_destination: true, off_stays_off: true, path: 'auto' }, { destination: parts[1] });
      var r = self.startBatch({ connection: body.connection, refs: byWave[k], wave: parts[0], setup: setup, key: body.key ? body.key + '-' + i : '' });
      if (batch) batch.also.push(r.batch); else { batch = r.batch; batch.also = []; }
    });
    this.changed();
    delete o.all;
    o.applied = true;
    if (batch) o.batch = batch.id;
    if (made.length) o.waves_made = made;
    if (updated) o.updated = updated;
    return o;
  };

  var opsHandle = W.opsHandle;
  W.opsHandle = function (p, q, method, body, path, o) {
    var m = /^\/api\/plans(?:\/([^/]+)(?:\/([a-z]+))?)?$/.exec(p);
    if (!m) return opsHandle.call(this, p, q, method, body, path, o);
    var s = this.session, self = this;
    if (method !== 'GET' && s && s.role === 'read-only') throw this.mayNot('change anything (read-only)');
    if (!m[1]) {
      if (method === 'GET') {
        var out = Object.keys(this.plans || {}).map(function (k) { return self.plans[k].meta; }).filter(function (x) { return self.planSees(x); })
          .sort(function (a, b) { return a.created < b.created ? 1 : -1; }).map(function (x) { var c = clone(x); delete c.assessment; delete c.changes; return c; });
        return { plans: out, max: 20, max_bytes: 64 * MB };
      }
      if (method === 'POST') return this.planImport(q.name, q.replace);
      throw fail('this call takes GET or POST only', 405);
    }
    var pl = this.planGet(decodeURIComponent(m[1]));
    if (!m[2] && method === 'GET') return clone(pl.meta);
    if (!m[2] && method === 'DELETE') { delete this.plans[pl.meta.id]; return { ok: true }; }
    if (m[2] === 'preview' && method === 'GET') { var pre = this.planOutcome(pl, q); delete pre.all; return clone(pre); }
    if (m[2] === 'apply' && method === 'POST') return clone(this.planApply(pl, body || {}));
    throw fail('GET|DELETE /api/plans/<id>, GET /api/plans/<id>/csv, GET /api/plans/<id>/preview?connection=<name>, POST /api/plans/<id>/apply');
  };
})(typeof window !== 'undefined' ? window : globalThis);
