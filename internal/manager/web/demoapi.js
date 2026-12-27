/* hcimig console: the demo's answers to the manager's list calls
   (docs/api-reference.md, Reference), so every screen can be judged at
   thousands of machines without a manager. Built on the demo world. */
(function (root) {
  'use strict';
  var HC = root.HC, C = HC.core, W = HC.demo.World.prototype;
  function fail(msg, status) { var e = new Error(msg); e.status = status || 400; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function arr(v) { return v == null ? [] : Array.isArray(v) ? v : [v]; }
  var FACETS = ['group', 'site', 'platform', 'connection', 'cluster', 'host', 'destination', 'pool', 'tenant', 'wave', 'rule', 'plan', 'old', 'cause', 'attached', 'left_off', 'other_network', 'address_taken', 'to_decide', 'yours'];
  // The value of a row in a facet; attached, left_off, other_network, address_taken and to_decide are yes or no there.
  function valueOf(r, f) { return f === 'yours' ? (r.turn === 'you' ? 'yes' : 'no') : f === 'attached' || f === 'left_off' || f === 'other_network' || f === 'address_taken' || f === 'to_decide' ? (r[f] ? 'yes' : 'no') : r[f] || ''; }
  W.MANAGER_ID = '3f9c0a12';
  W.OTHER_MANAGER = { id: 'aaaa1111', name: 'Chiang Mai DR' };

  // groupOf / causeOf: as the manager says them (docs C1).
  function groupOf(it) {
    var j = it.job;
    if (it.kind === 'source') return it.status === 'setup' ? 'to-start' : 'problem';
    if (j.paused) return 'to-start';
    if (it.status === 'done') return 'done';
    if (it.status === 'src-down' || it.status === 'src-elsewhere' || it.planHeld || it.notThrough || (it.status === 'failed' && !it.retrying) || it.status === 'src-offline' || it.status === 'rcv-offline' || it.status === 'handover-failed') return 'problem';
    if (it.turn === 'auto') return 'moving';
    if (it.status === 'synced') return 'ready';
    return 'to-start';
  }
  W.causeFor = function (it, conns, blocked) {
    var j = it.job || {}, n = it.src || {}, o = n.origin || j.origin || {};
    if (it.planHeld) return 'plan-held';
    var conn = o.connection && conns[o.connection];
    var m = /manager "[^"]*" \(([0-9a-f]{8})\) is copying this VM/.exec(j.detail || '');
    if (m) return 'other-manager:' + m[1];
    if (conn && !conn.unlocked && conn.kind !== 'hyperv' && (it.status === 'src-offline' || it.status === 'create-vm' || it.kind === 'source')) return 'connection-locked:' + conn.name;
    if (it.status === 'src-offline' || it.status === 'src-offline-idle') {
      if (n.set_back) return 'source-set-back';
      var via = n.via, col = via && this._colMap2 && this._colMap2[via];
      if (via && (!col || !col.online)) return 'collector-offline:' + via;
      return 'source-offline:' + (o.site || 'local');
    }
    if (it.status === 'src-put-back') return 'source-put-back';
    if (it.status === 'rcv-offline') return 'receiver-offline:' + j.destination;
    // As the manager: cut over, and the check after it found something.
    if (it.status === 'done' && j.check && j.check.state === 'look') return 'check-look';
    if (C.wentBack(j)) return 'went-back';
    if (it.status === 'src-down') return 'source-off';
    if (it.status === 'src-elsewhere' || it.notThrough) return C.causeOf(it);
    if (it.status === 'failed') {
      if (blocked[j.destination]) return 'destination-blocked:' + j.destination;
      return (it.retrying ? 'retrying:' : 'failed:') + (j.failed_step || 'unknown');
    }
    return '';
  };
  function stepWords(v) { return HC.i18n.dicts.en['stepname.' + v] || v; }
  W.causeText = function (k) {
    if (k === 'check-look') return 'Migrated, needs a look';
    if (k === 'went-back') return 'Went back after the cutover: decide what is next';
    if (/^source-elsewhere:/.test(k)) return 'The source seems to have another address now (' + k.slice(17) + '): say whether it is the same machine';
    if (k === 'source-off') return 'The source is still off after a cutover that did not happen';
    if (k === 'source-put-back') return 'Its source VM was put back: add it again to go on';
    if (k === 'plan-held') return 'The planned cutover will not start as the machine is now';
    if (k === 'not-through') return 'The copy breaks off in every try; tried again by itself';
    if (k === 'retrying:source.space') return 'Waits for free space on the source datastore; tried again by itself';
    if (k === 'retrying:source.held') return 'Waits for another program to finish with the source; tried again by itself';
    if (k === 'retrying:source.gone') return 'The source could not be read any further; tried again by itself';
    if (k === 'retrying:source.silent') return 'Waits for SCP, which does not answer; tried again by itself';
    if (k === 'retrying:source.moved') return 'Its VM is on another Hyper-V host now; tried again there by itself';
    if (k === 'failed:pass.done') return 'The copy stopped';
    if (k === 'failed:source.clock') return 'The first copy waits for a person: the clock of the VM\'s host differs from hcimig\'s, and a snapshot can set the VM\'s clock to it';
    if (k === 'retrying:pass.done') return 'The copy stopped; tried again by itself';
    if (k === 'source-set-back') return 'The source was set back to an earlier state, or a copy of it was started: install the agent again on the source';
    if (k === 'retrying:source.away') return 'Waits for the PC, which may be asleep or switched off; goes on by itself when it is back';
    var i = k.indexOf(':'), kind = k.slice(0, i), v = k.slice(i + 1);
    return ({
      'other-manager': 'Another manager (' + v + ') is copying these VMs',
      'collector-offline': 'The collector or Hyper-V host ' + v + ' is not reporting in',
      'manager-moved': 'Silent since this manager\'s address changed (it was ' + v + ')', 'sites-offline': v + ' other sites fell silent together',
      'source-offline': v === 'local' ? 'The source is not reporting in' : 'The source at ' + v + ' is not reporting in',
      'receiver-offline': 'The new VM on ' + v + ' is not reporting in',
      'connection-locked': 'The connection ' + v + ' needs its sign-in',
      'destination-blocked': 'VMs cannot be created on ' + v,
      'destination-full': 'Waiting for room on ' + v,
      retrying: 'Stopped at the step "' + stepWords(v) + '"; tried again by itself',
      failed: 'Stopped at the step "' + stepWords(v) + '"'
    })[kind] || k;
  };
  // causeWords: a cause as a text key and its parameters (round 7).
  W.causeWords = function (k) {
    if (k === 'check-look' || k === 'went-back' || k === 'source-off' || k === 'source-put-back' || k === 'plan-held' || k === 'not-through' || k === 'source-set-back') return { key: 'cause.' + k };
    if (k === 'retrying:source.space') return { key: 'cause.wait.space' };
    if (k === 'retrying:source.held') return { key: 'cause.wait.held' };
    if (k === 'retrying:source.gone') return { key: 'cause.wait.gone' };
    if (k === 'retrying:source.moment') return { key: 'cause.wait.record' };
    if (k === 'retrying:source.silent') return { key: 'cause.wait.silent' };
    if (k === 'retrying:source.moved') return { key: 'cause.wait.moved' };
    if (k === 'retrying:source.away') return { key: 'cause.wait.away' };
    var held = { 'failed:address.look': 'address', 'failed:finalize.starts': 'adapt', 'failed:hook.before-start': 'hook', 'failed:power.source-off': 'source', 'failed:source.services-stay': 'services', 'failed:source.clock': 'clock' }[k];
    if (held) return { key: 'cause.held.' + held };
    var i = k.indexOf(':'), kind = k.slice(0, i), v = k.slice(i + 1);
    var arg = { 'other-manager': 'manager', 'collector-offline': 'collector', 'manager-moved': 'was', 'sites-offline': 'n', 'source-offline': 'where', 'receiver-offline': 'destination', 'connection-locked': 'connection',
      'destination-blocked': 'destination', 'destination-full': 'destination', handover: 'tenant', retrying: 'step', failed: 'step' }[kind];
    if (!arg) return null;
    if (kind === 'handover' && v === 'admin') return { key: 'cause.handover.admin' };
    if ((kind === 'failed' || kind === 'retrying') && v === 'pass.done') return { key: 'cause.' + kind + '.copy' };
    if (kind === 'source-offline' && v === 'local') return { key: 'cause.source-offline.local' };
    var a = {}; a[arg] = v;
    return { key: 'cause.' + kind, args: a };
  };
  // As the manager (reason.go): what stopped a machine, in one line, and the
  // reason the machines of one cause share.
  function reasonOf(cause, detail) {
    var merge = cause === 'retrying:source.held' && /^waits: (Hyper-V is still merging a checkpoint of this VM)/.exec(detail);
    if (merge) return merge[1];
    if (!/^failed:/.test(cause) || /^failed:(address\.look|finalize\.starts|hook\.before-start|power\.source-off|source\.services-stay|source\.clock)$/.test(cause)) return undefined;
    return firstSentence(detail) || undefined;
  }
  function firstSentence(s) { return String(s || '').split('\n')[0].replace(/([^.].)\. (?=[A-Z(]).*$/, '$1').replace(/\.$/, ''); }
  // As the manager (server.go jobNodeRow): what goes with one machine of its source and its new VM, and no more.
  var JOB_NODE = ['id', 'kind', 'name', 'online', 'remote', 'version', 'last_seen', 'job_id', 'via', 'connection', 'vm_ref', 'platform', 'os', 'disk_mb', 'usb_disks', 'origin', 'hardware', 'physical', 'ips', 'macs', 'migrated', 'machine', 'status',
    'disk_data', 'wan', 'service', 'knows', 'agent_files', 'updating', 'removal', 'uninstall_command', 'set_back', 'signed_in', 'open_files', 'power', 'off', 'reader_ended', 'clock_off_ms', 'clock_at'];
  function jobNode(n) {
    var x = {}, all = Object.assign({ platform: (n.machine || {}).platform, os: (n.machine || {}).os }, n);
    JOB_NODE.forEach(function (k) { if (all[k] != null) x[k] = all[k]; });
    return x;
  }
  W.JOB_NODE = JOB_NODE;
  // As the manager (machines.go slimOf): a row for a list.
  function slimOf(r) {
    var s = Object.assign({}, r), c = r.short_cutover;
    if (r.why && String(r.detail || '').trim().replace(/\.$/, '') === r.why) delete s.detail;
    if (c && c.short) delete s.short_cutover; else if (c) s.short_cutover = { short: false, why: c.why, missed: c.missed || undefined };
    return s;
  }
  function form(r) { return String(r.why || '').split(r.name).join('…').replace(/[0-9]+([.,:][0-9]+)*/g, '…'); }
  // The origin of a node the demo made without one.
  function originOf(n, conns) {
    if (n && n.origin) return n.origin;
    var plat = n && n.machine ? n.machine.platform : '';
    var c = null;
    Object.keys(conns).some(function (k) { var x = conns[k]; if ((x.sources || []).some(function (s) { return s.name === (n && n.name); })) { c = x; return true; } return false; });
    if (c) return { site: n.via || 'local', connection: c.name, platform: c.kind, host: c.kind === 'vsphere' && !/^vcenter/.test(c.name) ? c.name : undefined };
    return { site: n && n.remote ? n.remote : 'local', platform: plat === 'linux' || plat === 'windows' || !plat ? 'agent' : plat };
  }
  W.originOf = originOf;
  // The rows of /api/machines, rebuilt at most once a second (every 3 s
  // past 5,000 machines: the demo builds them in the browser).
  W.machineRows = function () {
    var now = Date.now(), self = this;
    if (this._rows && (this._rowsClean || now - this._rowsAt < (this._rows.length > 5000 ? 3000 : 1000))) return this._rows;
    // The world's own objects (no copy): only read here.
    var vals = function (o) { return Object.keys(o).map(function (k) { return o[k]; }); };
    var S = { nodes: vals(this.nodes), jobs: vals(this.jobs), destinations: vals(this.dests), connections: vals(this.conns) };
    var M = C.model(S), conns = {}, blocked = {};
    S.connections.forEach(function (c) { conns[c.name] = c; });
    (S.destinations || []).forEach(function (d) { if (d.check && HC.check && HC.check.stateOf(d.check, d.checking) === 'blocked') blocked[d.name] = true; });
    this._colMap2 = {};
    S.nodes.forEach(function (n) { if (n.kind === 'collector' || n.kind === 'hyperv-host') self._colMap2[n.name] = n; });
    Object.keys(conns).forEach(function (k) { if (conns[k].kind === 'hyperv') self._colMap2[k] = { online: conns[k].online !== false }; });
    this._rows = M.items.map(function (it) {
      var j = it.job || null, n = it.src || {}, o = (j && j.origin) || originOf(n, self.conns), p = j && j.progress;
      var ps = j ? j.passes || [] : [], lp = ps[ps.length - 1];
      var row = { id: it.id, kind: it.kind, name: it.name, source: n.name || '', source_id: n.id || '',
        state: j ? j.state : '', status: j && j.paused ? 'paused' : it.status === 'plan-held' ? 'synced' : it.status === 'src-elsewhere' ? 'src-offline' : it.status, group: groupOf(it), turn: it.turn, cause: self.causeFor(it, conns, blocked), detail: j ? (it.planHeld ? (j.cutover_plan ? 'planned for ' + iso(j.cutover_plan).slice(0, 16).replace('T', ' ') + ' UTC: ' : '') + j.plan_held : j.detail) || '' : '',
        site: o.site || '', platform: o.platform || '', connection: o.connection || '', datacenter: o.datacenter || '', cluster: o.cluster || '', host: o.host || '', folder: o.folder || '',
        destination: j ? j.destination : '', wave: '', os: it.os || '', ips: (n.ips || []).concat(n.remote || []), disk_bytes: ((n.machine && n.machine.disks) || []).reduce(function (a, d) { return a + (d.size || 0); }, 0),
        percent: p && p.total_size ? Math.floor(p.total_done * 100 / p.total_size) : 0, left_s: p && j.left_s || undefined, source_online: !!n.online, created: j ? j.created : '',
        test: j && j.test ? j.test.state : undefined, unseen: C.unseen(j, self.now) || undefined, check: j && j.state === 'done' && j.check ? j.check.state : undefined, not_adapted: j && j.state === 'done' && j.not_adapted || undefined, cutover_plan: j && (j.cutover_plan || j.group_plan) || null, plan: j ? self.planState(j) || undefined : undefined, cutover_waits: j && j.cutover_waits || undefined, cutover_ordered: j && j.cutover_ordered || undefined, retry_at: j && j.retry_at || null, queue_until: j && j.queue_until || undefined, speed_now: j && j.state === 'syncing' ? self.speedNow(j) : undefined, last_pass: lp ? lp.start : null, paused: !!(j && j.paused), short_cutover: j ? self.shortCutover(j) || undefined : undefined };
      if (o.gone) row.origin_gone = true;
      var old = j && self.oldNow(j);
      if (old && old.state) { row.old = old.state; if (old.can_shut) row.old_off = true; }
      row.attached = self.hangsOn(j, n.machine || {});
      if (j && (j.state === 'done' ? C.leftOff(j) : j.source_found_off)) row.left_off = true;
      if (j && j.moves && !j.new_addrs && j.state !== 'done') row.other_network = true;
      if (j && ((j.addr_ahead || {}).taken || []).length && !j.addr_ahead.accepted_at && j.state !== 'done' && j.state !== 'cutover') row.address_taken = true;
      if (j && j.state === 'synced' && !j.plan_held && (j.unreadable && !j.unreadable.accepted || self.cutoverHold(j))) row.to_decide = true;
      row.why = it.planHeld ? firstSentence(j.plan_held) : reasonOf(row.cause, row.detail);
      if (row.check === 'look' && j.check.why) row.note = j.check.why.slice(0, 200); // as the manager (machines.go)
      if (j && it.status === 'failed' && C.clockAsk(j)) row.actions = ['accept-clock'];
      return row;
    });
    this._rowsAt = now; this._rowsClean = true;
    return this._rows;
  };
  var baseChanged = W.changed;
  W.changed = function () { this._rowsClean = false; return baseChanged.apply(this, arguments); };

  function matchQ(r, q, jobs) {
    if (!q) return true;
    var j = jobs[r.id];
    return [r.name, r.source, r.connection, r.destination, r.id, r.source_id, j && j.plan && j.plan.owner].concat(r.ips).some(function (x) { return String(x || '').toLowerCase().indexOf(q) >= 0; });
  }
  W.machines = function (q) {
    var rows = this.machineRows(), jobs = this.jobs, want = {}, query = String(q.q || '').trim().toLowerCase();
    // As the manager's yes/no filter "test": machines with a test VM.
    if (q.test === 'yes' || q.test === 'no') rows = rows.filter(function (r) { return !!r.test === (q.test === 'yes'); });
    if (q.unseen === 'yes' || q.unseen === 'no') rows = rows.filter(function (r) { return !!r.unseen === (q.unseen === 'yes'); });
    // As the manager's "unchecked": cut over, and the check after it is not done.
    if (q.unchecked === 'yes' || q.unchecked === 'no') rows = rows.filter(function (r) { return (r.check === 'pending') === (q.unchecked === 'yes'); });
    FACETS.forEach(function (f) { if (q[f] != null) want[f] = arr(q[f]); });
    var facets = {};
    FACETS.forEach(function (f) { facets[f] = {}; });
    var out = [];
    rows.forEach(function (r) {
      if (!matchQ(r, query, jobs)) return;
      var miss = null, n = 0;
      for (var f in want) { if (want[f].indexOf(valueOf(r, f)) < 0) { miss = f; if (++n > 1) return; } }
      if (!n) { out.push(r); FACETS.forEach(function (g) { var v = valueOf(r, g); facets[g][v] = (facets[g][v] || 0) + 1; }); }
      else { var v = valueOf(r, miss); facets[miss][v] = (facets[miss][v] || 0) + 1; }
    });
    var sort = String(q.sort || 'name'), desc = sort.charAt(0) === '-', key = desc ? sort.slice(1) : sort;
    var RANK = { problem: 0, moving: 1, ready: 2, 'to-start': 3, done: 5 }, rank = function (r) { return RANK[r.group] == null ? 4 : RANK[r.group]; };
    var at = function (r) { var a = String(r.created || ''), b = String(r.last_pass || ''); return b > a ? b : a; };
    var cmp = key === 'name' ? function (a, b) { return C.compareNames(a.name, b.name); }
      : key === 'activity' ? function (a, b) { return rank(a) - rank(b) || (at(a) > at(b) ? -1 : at(a) < at(b) ? 1 : 0) || C.compareNames(a.name, b.name); }
      : key === 'left' ? function (a, b) { return (a.left_s || Infinity) === (b.left_s || Infinity) ? C.compareNames(a.name, b.name) : (a.left_s || Infinity) - (b.left_s || Infinity); }
      : key === 'percent' || key === 'size' ? function (a, b) { return (key === 'size' ? a.disk_bytes - b.disk_bytes : a.percent - b.percent) || C.compareNames(a.name, b.name); }
        : function (a, b) { var x = String(a[key === 'last_pass' ? 'last_pass' : key] || ''), y = String(b[key === 'last_pass' ? 'last_pass' : key] || ''); return x < y ? -1 : x > y ? 1 : C.compareNames(a.name, b.name); };
    out.sort(function (a, b) { return desc ? cmp(b, a) : cmp(a, b); });
    var size = Math.max(1, Math.min(1000, +q.page_size || 100)), page = Math.max(1, +q.page || 1);
    var res = { total: out.length, all: rows.length, page: page, page_size: size, machines: out.slice((page - 1) * size, page * size), built_at: iso(this._rowsAt), took_ms: 1 };
    var cw = {}, self0 = this;
    res.machines.forEach(function (r) { if (r.cause && !cw[r.cause]) { var w = self0.causeWords(r.cause); if (w) cw[r.cause] = w; } });
    if (q.facets !== '0') {
      res.facets = {}; res.cause_text = {};
      var self = this;
      FACETS.forEach(function (f) {
        res.facets[f] = Object.keys(facets[f]).map(function (v) { return { value: v, count: facets[f][v] }; }).sort(function (a, b) { return b.count - a.count || (a.value < b.value ? -1 : 1); });
      });
      res.facets.cause.forEach(function (x) { if (x.value) { res.cause_text[x.value] = self.causeText(x.value); var w = self.causeWords(x.value); if (w) cw[x.value] = w; } });
    }
    if (Object.keys(cw).length) res.cause_words = cw;
    if (q.slim === '1') res.machines = res.machines.map(slimOf);
    return res;
  };
  // As the manager (machines.go planState).
  W.planState = function (j) {
    if (j.state === 'done' || j.state === 'cutover') return '';
    if (j.plan_held) return 'held';
    if (j.cutover_ordered || j.cutover_plan && j.plan_wait || j.group_plan && j.group_plan_wait) return 'waiting';
    if (j.cutover_plan || j.group_plan) return 'planned';
    return j.plan_missed ? 'missed' : '';
  };
  W.summary = function () {
    var rows = this.machineRows(), self = this, plans = { planned: 0, held: 0, waiting: 0, missed: 0 };
    var groups = { problem: 0, ready: 0, 'to-start': 0, moving: 0, done: 0 }, turns = { you: 0, auto: 0, done: 0 }, causes = {}, paused = 0, tests = 0, unseenN = 0, copying = 0, checks = null;
    rows.forEach(function (r) {
      if (/^copying|^cutting-over$/.test(r.status)) copying++;
      groups[r.group]++; turns[r.turn] = (turns[r.turn] || 0) + 1;
      if (r.paused) paused++;
      if (r.test) tests++;
      if (r.unseen) unseenN++;
      if (r.check) { checks = checks || { checked: 0, pending: 0, look: 0 }; checks[r.check] = (checks[r.check] || 0) + 1; }
      if (r.plan) plans[r.plan]++;
      if (r.cause) { var c = causes[r.cause] || (causes[r.cause] = { cause: r.cause, text: self.causeText(r.cause), words: self.causeWords(r.cause) || undefined, count: 0, sample: [] }); c.count++; if (c.sample.length < 5) c.sample.push(r.name); if (c.count === 1) { c.why = r.why; c.form = form(r); } else if (c.why && c.why !== r.why) c.why = c.form === form(r) ? c.form : undefined; }
    });
    Object.keys(causes).forEach(function (k) { delete causes[k].form; });
    var locked = Object.keys(this.conns).filter(function (k) { var c = self.conns[k]; return !c.unlocked && c.kind !== 'hyperv'; }).sort();
    var cap = [];
    Object.keys(this.dests).forEach(function (k) {
      var d = self.dests[k];
      if (d.capacity_demo) cap.push({ destination: k, waiting: d.capacity_demo.waiting, fits: d.capacity_demo.fits, note: d.capacity_demo.note, checked: iso(Date.now() - 600000) });
    });
    return { total: rows.length, groups: groups, turns: turns, copying: copying, paused: paused, test_vms: tests, unseen_vms: unseenN, checks: checks || undefined, notices: this.notices || undefined,
      problems: Object.keys(causes).map(function (k) { return causes[k]; }).sort(function (a, b) { return b.count - a.count; }),
      connections_signin: { count: locked.length, names: locked }, capacity: cap, licences: this.licences(), plans: plans, waves: [], built_at: iso(this._rowsAt), took_ms: 1, record_missed: this.recordMissed(), version: W.VERSION };
  };

  W.recordMissed = function () {
    var self = this, out = {};
    Object.keys(this.jobs).forEach(function (k) { var j = self.jobs[k]; if (!self.recordMissOpen(j)) return; var x = out[j.record_wrong.kind] || (out[j.record_wrong.kind] = { machines: 0, blocks: 0 }); x.machines++; x.blocks += j.record_wrong.missed; });
    return out;
  };
  // C3: a connection's VMs, filtered and paged; its tree.
  W.allVMs = function (conn) {
    if (conn._vmsCache) return conn._vmsCache;
    var list, self = this;
    if (conn.scale && conn.kind !== 'hci') { list = []; for (var i = 0; i < conn.scale.vms; i++) { var v = this.scaleVM(conn, i); delete v.os; list.push(v); } }
    else list = conn.kind === 'hyperv' ? this.hvVMs() : conn.kind === 'hci' ? this.hciVMs() : conn.kind === 'nutanix' ? this.nxVMs() : conn.kind === 'scp' ? this.scpVMs() : this.vmList();
    list.forEach(function (v) {
      if (!v.origin) v.origin = { site: 'local', connection: conn.name, platform: conn.kind, datacenter: conn.kind === 'vsphere' ? 'Datacenter' : undefined, cluster: conn.kind === 'vsphere' && /vcenter/.test(conn.name) ? 'Cluster-A' : '', host: conn.kind === 'hyperv' ? conn.name : conn.kind === 'vsphere' && !/vcenter/.test(conn.name) ? conn.name : 'esx-01', folder: conn.kind === 'vsphere' ? 'Production' : undefined };
      if (v.networks) { self.onNets(v.origin, v.networks); delete v.networks; }
      if (v.snapshots == null) v.snapshots = false;
      // What a vCenter says about its VM beyond where it is: its ids, and
      // what people wrote about it (the hand-off record). Not at scale.
      if (conn.kind === 'vsphere' && /vcenter/.test(conn.name) && !conn.scale && !v.origin.vm_uuid) {
        var hx = ('00000000' + (String(v.ref || v.name).split('').reduce(function (a, c) { return (a * 31 + c.charCodeAt(0)) >>> 0; }, 7)).toString(16)).slice(-8);
        v.origin.server_id = '0d5b7a2c-1111-4222-8333-444455556666';
        v.origin.vm_uuid = '5031' + hx.slice(0, 4) + '-' + hx.slice(4) + '-4c1d-9e2f-0050569a' + hx.slice(0, 4);
        v.origin.bios_uuid = '4231' + hx.slice(0, 4) + '-' + hx.slice(4) + '-4c1d-9e2f-0050569a' + hx.slice(0, 4);
        v.origin.tags = ['environment=production', /db|sql/i.test(v.name) ? 'tier=database' : 'tier=application'];
        v.origin.attributes = { owner: 'infrastructure team' };
        v.origin.notes = 'Owner: infrastructure team. Change window: Sunday 02:00.';
      }
    });
    conn._vmsCache = list; conn._listedAt = conn._listedAt || Date.now() - 42000;
    return list;
  };
  W.vmsOf = function (conn, q) {
    var self = this, list = this.allVMs(conn), added = {};
    (conn.sources || []).forEach(function (s) { added[s.vm] = s.job || s.node || 'added'; });
    Object.keys(this.jobs).forEach(function (k) { var j = self.jobs[k]; if (j.source_ref && j.connection === conn.name) added[j.source_ref] = j.id; });
    if (q.refresh === '1') conn._listedAt = Date.now();
    var s = String(q.q || '').toLowerCase();
    var m = list.filter(function (v) {
      var o = v.origin || {};
      if (s && (v.name + ' ' + (v.guest || '')).toLowerCase().indexOf(s) < 0 && v.ref !== q.q) return false;
      if (q.datacenter != null && (o.datacenter || '') !== q.datacenter) return false;
      if (q.cluster != null && (o.cluster || '') !== q.cluster) return false;
      if (q.host != null && (o.host || '') !== q.host) return false;
      if (q.folder && !((o.folder || '') === q.folder || (o.folder || '').indexOf(q.folder + '/') === 0)) return false;
      if (q.power && v.power !== q.power) return false;
      if (q.added === 'yes' && !added[v.ref]) return false;
      if (q.added === 'no' && added[v.ref]) return false;
      return true;
    }).map(function (v) { var x = Object.assign({}, v); if (added[v.ref]) x.added = added[v.ref]; return x; });
    var res = { vms: m, total: m.length, listed: list.length, listed_at: iso(conn._listedAt), age_seconds: Math.round((Date.now() - conn._listedAt) / 1000), took_ms: 9 };
    if (q.page_size) { var size = Math.min(5000, +q.page_size), page = Math.max(1, +q.page || 1); res.page = page; res.page_size = size; res.vms = m.slice((page - 1) * size, page * size); }
    if (conn.kind === 'hyperv') res.list_error = '';
    return res;
  };
  W.treeOf = function (conn, q) {
    var all = this.vmsOf(conn, { refresh: q.refresh }).vms, dcs = {};
    all.forEach(function (v) {
      var o = v.origin || {}, dc = dcs[o.datacenter || ''] || (dcs[o.datacenter || ''] = { name: o.datacenter || '', vms: 0, added: 0, kids: {} });
      var cl = dc.kids[o.cluster || ''] || (dc.kids[o.cluster || ''] = { name: o.cluster || '', vms: 0, added: 0, kids: {} });
      var h = cl.kids[o.host || ''] || (cl.kids[o.host || ''] = { name: o.host || '', vms: 0, added: 0 });
      [dc, cl, h].forEach(function (x) { x.vms++; if (v.added) x.added++; });
    });
    var list = function (o, deep) { return Object.keys(o).sort(function (a, b) { return C.compareNames(a, b); }).map(function (k) { var x = o[k]; var r = { name: x.name, vms: x.vms, added: x.added }; if (deep) r.children = list(x.kids, deep - 1); return r; }); };
    var dl = list(dcs, 2);
    return { connection: conn.name, vms: all.length, added: all.filter(function (v) { return v.added; }).length, listed_at: iso(conn._listedAt), age_seconds: Math.round((Date.now() - conn._listedAt) / 1000), datacenters: dl };
  };

  // D1: a batch adds VMs a few at a time, as the manager does.
  W.startBatch = function (b) {
    var conn = this.conns[b.connection];
    if (!conn) throw fail('no such connection', 404);
    if (!conn.unlocked) throw fail('sign in to this connection again: this manager does not have its password any more', 409);
    if (b.refs && b.select) throw fail('give refs or select, not both');
    var self = this;
    this.batches = this.batches || [];
    if (b.key) { var same = this.batches.filter(function (x) { return x.key === b.key; })[0]; if (same) return { status: 200, batch: same }; }
    var setup = b.setup || {}, real = Object.keys(this.dests).filter(function (k) { return self.dests[k].driver !== 'manual'; });
    if (!setup.destination) {
      if (real.length > 1) throw fail('there are ' + real.length + ' destinations (' + real.slice(0, 3).join(', ') + (real.length > 3 ? ', …' : '') + '): say which one this machine goes to');
      setup = Object.assign({}, setup, { destination: real[0] || 'manual' });
    }
    if (!this.dests[setup.destination]) throw fail('destination "' + setup.destination + '" is not configured');
    var vms = b.refs ? this.vmsOf(conn, {}).vms.filter(function (v) { return b.refs.indexOf(v.ref) >= 0; }) : this.vmsOf(conn, b.select || {}).vms;
    if (!vms.length) throw fail('no VM matches');
    var batch = { id: this.id('b'), key: b.key || '', wave: b.wave || '', connection: conn.name, created: iso(Date.now()), finished: null, state: 'running', total: vms.length, added: 0, skipped: 0, refused: 0, parallel: 4, setup: setup,
      items: vms.map(function (v) { return v.added ? { ref: v.ref, name: v.name, state: 'skipped', job: v.added, reason: 'already added' } : { ref: v.ref, name: v.name, state: 'waiting' }; }) };
    batch.skipped = batch.items.filter(function (x) { return x.state === 'skipped'; }).length;
    this.batches.unshift(batch);
    this.batchProgress(batch);
    return { status: 202, batch: batch };
  };
  W.batchProgress = function (b) {
    b.progress = b.added + ' of ' + b.total + ' added' + (b.skipped || b.refused ? ' (' + b.skipped + ' already there, ' + b.refused + ' not added)' : '');
  };
  W.tickBatches = function () {
    var self = this, any = false;
    (this.batches || []).forEach(function (b) {
      if (b.state !== 'running') return;
      var conn = self.conns[b.connection], busy = 0;
      b.items.forEach(function (it) {
        if (it.state === 'enrolling') { self.batchAdd(b, conn, it); any = true; }
        else if (it.state === 'attaching') { it.state = 'enrolling'; any = true; }
      });
      b.items.forEach(function (it) { if (it.state === 'attaching' || it.state === 'enrolling') busy++; });
      b.items.forEach(function (it) { if (it.state === 'waiting' && busy < b.parallel) { it.state = 'attaching'; busy++; any = true; } });
      b.parallel = Math.min(32, b.parallel + 2);
      if (!b.items.some(function (it) { return it.state === 'waiting' || it.state === 'attaching' || it.state === 'enrolling'; })) { b.state = 'done'; b.finished = iso(Date.now()); }
      self.batchProgress(b);
    });
    if (any) this.changed();
  };
  W.batchAdd = function (b, conn, it) {
    var v = this.allVMs(conn).filter(function (x) { return x.ref === it.ref; })[0];
    if (v.blocked) { it.state = 'refused'; it.reason = 'cannot be read: ' + (v.error || v.blocked); b.refused++; return; }
    if (v.power === 'poweredOff' && conn.kind !== 'vsphere' && conn.kind !== 'scp') { it.state = 'refused'; it.reason = 'reading this VM did not begin within 10 min: the host did not answer'; b.refused++; return; }
    var gb = Math.round((v.disk_bytes || 40 * 1073741824) / 1073741824);
    var src = this.agent(v.name, v.os || v.guest || 'Linux', conn.kind === 'hyperv' ? 'hyperv' : conn.kind === 'nutanix' ? 'nutanix' : conn.kind === 'scp' ? 'scp' : 'vmware', 'bios', v.cpus || 2, (v.memory_mb || 4096) / 1024, [gb]);
    src.origin = Object.assign({}, v.origin, { at: iso(Date.now()) });
    (v.origin.networks || []).slice(1).forEach(function (n, i) { src.machine.nics.push({ name: 'Network adapter ' + (i + 2), mac: src.machine.nics[0].mac.slice(0, -2) + 'f' + i, addrs: [] }); });
    var via = conn.kind === 'hyperv' ? conn.name : conn.collector ? conn.collector.name : '';
    if (via) src.via = via; else delete src.via;
    conn.sources.push({ vm: v.ref, name: v.name, running: true, error: '', via: via || undefined, added: true, node: src.id });
    var s = b.setup, j = this.job(src, { state: 'new', dest: s.destination, interval: s.interval_min || 0, after: s.source_after || '', freeze: s.freeze, start: s.start_destination !== false, times: s.times, ageMin: 0 });
    src.power = v.power === 'poweredOff' ? 'off' : 'on';
    if (this.offToo(j, s.off_stays_off)) b.left_off = (b.left_off || 0) + 1;
    j.created = iso(Date.now()); j.origin = src.origin; j.source_ref = v.ref; j.connection = conn.name;
    if (Date.parse(s.first_copy_at || '') > Date.now()) j.first_copy_at = s.first_copy_at;
    if (s.auto_start && !this.isManual(j)) { j.auto_start = true; j._autoAt = Date.now() + 1500; }
    if ((this.listAddrs || {})[v.ref]) this.setAddresses(j, this.listAddrs[v.ref]);
    it.state = 'added'; it.job = j.id; it.node = src.id; b.added++;
    conn._vmsAdded = true;
  };

  // D2: one action on many machines.
  W.act = function (b) {
    var self = this, ids;
    if (b.ids && b.filter) throw fail('give ids or a filter, not both');
    if (b.filter) {
      if (b.expect == null) throw fail('a filter needs "expect": the number of machines you saw it match');
      var q = Object.assign({ page_size: 1000000, facets: '0' }, b.filter);
      this._rowsClean = false; this._rowsAt = 0;
      var all = []; var p = 1, r;
      do { r = this.machines(Object.assign({}, q, { page: p++, page_size: 1000 })); all = all.concat(r.machines); } while (all.length < r.total);
      if (all.length !== +b.expect) throw fail('the filter matches ' + all.length + ' machines now, not ' + b.expect + ': look again', 409);
      ids = all.map(function (x) { return x.id; });
    } else ids = arr(b.ids);
    var done = [], refused = [];
    ids.forEach(function (id) {
      var j = self.jobs[id], n = self.nodes[id];
      if (!j) { refused.push({ id: id, name: n ? n.name : '', reason: n ? 'this source has no migration set up yet' : 'no such machine' }); return; }
      try { var note = self.actOne(j, b.action, b.arg), it = { id: id, name: j.name }; if (typeof note === 'string' && note) it.note = note; else if (note && b.action === 'stop') Object.assign(it, note); done.push(it); } catch (e) { refused.push({ id: id, name: j.name, reason: e.message }); }
    });
    this.changed();
    return { action: b.action, matched: ids.length, done: done, refused: refused };
  };
  W.actOne = function (j, a, arg) {
    var over = j.state === 'done' || j.state === 'cutover';
    if (a === 'pause') { if (over) throw fail('the cutover has started or is over'); if (j.paused) throw fail('already paused'); j.paused = true; if (j.progress) { j.progress = null; j.paused_copy = true; j.state = j.passes.some(function (p) { return p.ok; }) ? 'synced' : 'ready'; } return; }
    if (a === 'resume') {
      if (!j.paused) throw fail('not paused');
      delete j.paused;
      if (!j.paused_copy) return;
      delete j.paused_copy;
      return this.action(j.id, 'sync');
    }
    if (a === 'stop') {
      var plan = j.cutover_plan && j.cutover_plan !== j.cutover_ordered ? { plan_stays: j.cutover_plan } : {};
      try { var took = this.action(j.id, 'stop'); return Object.assign(plan, took && { note: took.said, took_back: took.took_back }); } catch (e) { if (!e.nothing) throw e; return Object.assign(plan, { note: 'unchanged' }); }
    }
    if (a === 'start') {
      if (over) throw fail('the cutover has started or is over');
      delete j.paused;
      if (j.state === 'new' || j.state === 'failed' && !j.vm && !j.receiver) { if (this.isManual(j)) throw fail('create this VM yourself first: its destination is manual'); j.state = 'new'; j.auto_start = true; j._autoAt = Date.now() + 1500; return; }
      return this.action(j.id, 'sync');
    }
    if (a === 'plan-cutover') { if (over) throw fail('the cutover has started or is over'); if (arg === 'off') delete j.cutover_plan; else j.cutover_plan = arg; delete j.plan_wait; delete j.plan_missed; this._rowsClean = false; return; }
    if (a === 'source-after') { if (j.state === 'done') throw fail('the cutover is over'); j.source_after = arg; j.shutdown_source = arg === 'shutdown'; j.wave_gave = (j.wave_gave || []).filter(function (x) { return x !== 'source_after'; }); return; }
    if (a === 'verify' || a === 'accept-clock') return this.action(j.id, a);
    if (a === 'mark-checked' || a === 'start-from-copy') return this.action(j.id, a, arg);
    if (a === 'old-off') { try { this.action(j.id, a); return; } catch (e) { if (!e.nothing) throw e; return 'unchanged'; } }
    if (a === 'settings') return this.action(j.id, 'settings', arg);
    if (a === 'remove') {
      if (j.state === 'cutover') throw fail('the cutover has started');
      if (arg === 'with-vm' && C.wentBack(j)) throw fail('a person went back after its cutover, and what was written on its new VM in between is only there: delete that VM with this machine alone, on its own page');
      return this.action(j.id, 'delete', arg === 'with-vm' ? 'with-vm' : undefined);
    }
    throw fail('unknown action "' + a + '"');
  };

  // Answers for the new paths; everything else as before.
  var baseHandle = W.handle;
  W.handle = function (path, o) {
    var url = path.split('?'), p = url[0], q = {}, method = o.method || 'GET', body = o.body || {}, m;
    if (!/^\/api\/(machines|summary|manager|jobs|nodes|connections|enroll\/renew)/.test(p)) return baseHandle.call(this, path, o);
    if ((m = /^\/api\/jobs\/([^/]+)\/cutover-check$/.exec(p))) { var cj = this.jobs[decodeURIComponent(m[1])]; if (!cj) throw fail('no such job', 404); return this.cutoverCheck(cj); }
    (url[1] || '').split('&').forEach(function (kv) {
      var x = kv.split('='); if (!x[0]) return;
      var k = decodeURIComponent(x[0]), v = decodeURIComponent((x[1] || '').replace(/\+/g, ' '));
      if (k in q) q[k] = arr(q[k]).concat([v]); else q[k] = v;
    });
    if (!this.auth.signedIn) return baseHandle.call(this, path, o);
    if ((m = /^\/api\/jobs\/([^/]+)\/cutover-time$/.exec(p))) { var tj = this.jobs[decodeURIComponent(m[1])]; if (!tj) throw fail('no such job', 404); return this.cutoverTime([tj], q); }
    if (p === '/api/machines' && method === 'GET') return this.machines(q);
    if (p === '/api/summary') return this.summary();
    if (p === '/api/machines/act' && method === 'POST') return this.act(body);
    // As the manager (credentials.go hEnrollRenew): a new generation; per destination what follows.
    if (p === '/api/enroll/renew' && method === 'POST') {
      var self3 = this, nowUp = /[?&]upload=now/.test(path);
      this.keyGen = (this.keyGen || 3) + 1; this.keyAt = Date.now(); this.changed();
      return { gen: this.keyGen, destinations: Object.keys(this.dests).sort().map(function (k) {
        return { destination: k, image: 'hcimig-site-7e19c0d2aa.iso', done: self3.dests[k].driver === 'manual' ? 'manual' : nowUp ? 'uploading' : 'next-vm' };
      }) };
    }
    if (p === '/api/manager') {
      if (method === 'POST' && body.rotate_admin_token) {
        // The demo has no token to renew: the answer has the manager's shape.
        return { ok: true, admin_token_file: '/var/lib/hcimig/admin-token', signed_out: false,
          note: 'the old admin token no longer works and the console sign-ins made with it have ended; the new token is only in this file on the manager machine' };
      }
      if (method === 'POST') {
        var nm = String(body.name || '').trim();
        if (nm.length > 64 || /["\\\n\r]/.test(nm)) throw fail('a name has at most 64 characters, without quotes, backslashes or line breaks');
        this.managerName = nm;
      }
      return { id: W.MANAGER_ID, name: this.managerName || '', display_name: this.managerName || 'hcimig-manager', version: W.VERSION, images: [
        { name: 'hcimig-site-1a2b3c4d5e.iso', datastore: 'datastore-a', destination: 'HCI Bangkok', at: iso(Date.now() - 864e5 * 9), current: false, removable: true },
        { name: 'hcimig-site-2c41f0a9b3.iso', datastore: 'datastore-a', destination: 'HCI Bangkok', at: iso(Date.now() - 864e5), current: true, removable: false }],
        image_delete: 'not supported by the HCI driver: removable images are listed, not deleted',
        new_vm_key: { gen: this.keyGen || 3, created: iso(this.keyAt || Date.now() - 864e5 * 12), renews: iso((this.keyAt || Date.now() - 864e5 * 12) + 864e5 * 30), why: this.keyGen ? 'admin' : 'renewed' },
        unreadable: this.unreadable || undefined, unreadable_note: this.unreadable ? 'Not read at the last start (see the manager\'s log): ' + this.unreadable.join(', ') : undefined };
    }
    if (p === '/api/jobs/batch' && method === 'POST') { var r = this.startBatch(body); return r.batch; }
    if (p === '/api/jobs/batch' && method === 'GET') return { batches: (this.batches || []).map(function (b) { var x = Object.assign({}, b); delete x.items; return x; }) };
    if ((m = /^\/api\/jobs\/batch\/([^/]+)(\/cancel)?$/.exec(p))) {
      var bt = (this.batches || []).filter(function (x) { return x.id === m[1]; })[0];
      if (!bt) throw fail('no such batch', 404);
      if (bt.also && bt.also.length && !m[2]) { // the batches of one list, as the one that the manager makes of it
        var parts = [bt].concat(bt.also), all = Object.assign({}, bt, { also: undefined, items: [].concat.apply([], parts.map(function (x) { return x.items; })) });
        ['total', 'added', 'skipped', 'refused'].forEach(function (k) { all[k] = parts.reduce(function (n, x) { return n + x[k]; }, 0); });
        all.state = parts.some(function (x) { return x.state === 'running'; }) ? 'running' : 'done'; this.batchProgress(all);
        return all;
      }
      if (m[2] && method === 'POST') {
        bt.items.forEach(function (it) { if (it.state === 'waiting') { it.state = 'refused'; it.reason = 'adding was stopped before this VM was added'; bt.refused++; } });
        bt.state = 'cancelled'; bt.finished = iso(Date.now()); this.batchProgress(bt); this.changed();
      }
      return JSON.parse(JSON.stringify(bt));
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/takeover$/.exec(p)) && method === 'POST') {
      var tj = this.jobs[m[1]];
      if (!tj) throw fail('no such job', 404);
      if (!/^[0-9a-f]{8}$/.test(q.arg || '')) throw fail('a manager id is 8 hex digits');
      if (q.arg === W.MANAGER_ID) throw fail('that is this manager');
      tj.adopt = (tj.adopt || []).filter(function (x) { return x !== q.arg; }).concat([q.arg]);
      this.jobLog(tj, Date.now(), 'taken over from manager ' + q.arg + ': its snapshots of this VM are removed at the next copy');
      this.changed();
      return { ok: true };
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/(pause|resume|start)$/.exec(p)) && method === 'POST') {
      var aj = this.jobs[m[1]]; if (!aj) throw fail('no such job', 404);
      this.actOne(aj, m[2]); this.changed(); return { ok: true };
    }
    if ((m = /^\/api\/jobs\/([^/]+)$/.exec(p)) && method === 'GET' && this.jobs[m[1]]) {
      // As the manager: the machine with its source and its new VM, which a lean console has from nowhere else.
      var now = this.state(), one = now.jobs.filter(function (x) { return x.id === m[1]; })[0];
      one.nodes = now.nodes.filter(function (n) { return n.id === one.source_node || n.id === one.receiver; }).map(jobNode);
      one.addresses = this.addressesOf(this.jobs[m[1]]);
      return one;
    }
    // As the manager: free=1 leaves out nodes with a job, and a listed node
    // is its short row (no machine); GET /api/nodes/<id> has it whole.
    if (p === '/api/nodes') {
      var kind = q.kind, free = q.free === '1';
      var rows = this.state().nodes.filter(function (n) { return (!kind || n.kind === kind) && !(free && n.job_id); }).map(function (n) {
        var r = { id: n.id, kind: n.kind, name: n.name, online: n.online, remote: n.remote, version: n.version, last_seen: n.last_seen, job_id: n.job_id, via: n.via,
          connection: n.connection, vm_ref: n.vm_ref, platform: n.machine && n.machine.platform, os: n.machine && n.machine.os, disk_mb: n.disk_mb, origin: n.origin, off: n.off };
        if (n.kind === 'receiver') { r.ips = n.ips; r.disk_data = n.disk_data; r.usb_disks = n.usb_disks; }
        Object.keys(r).forEach(function (k) { if (r[k] == null) delete r[k]; });
        return r;
      });
      var total = rows.length;
      if (q.limit) rows = rows.slice(0, +q.limit);
      return Object.assign({ nodes: rows, total: total }, free ? { fetched: arr(this.fetched).slice() } : {});
    }
    if ((m = /^\/api\/nodes\/([^/]+)$/.exec(p)) && method === 'GET') {
      var id1 = decodeURIComponent(m[1]), whole = this.state().nodes.filter(function (n) { return n.id === id1; })[0];
      if (!whole) throw fail('no such node', 404);
      return whole;
    }
    if ((m = /^\/api\/connections\/([^/]+)\/(vms|tree)$/.exec(p)) && method === 'GET') {
      var conn = this.conns[decodeURIComponent(m[1])];
      if (!conn) throw fail('no such connection', 404);
      if (!conn.unlocked && conn.kind !== 'hyperv') throw fail('sign in to this connection again: this manager does not have its password any more');
      if (m[2] === 'tree') return this.treeOf(conn, q);
      if (q.page_size || q.cluster != null || q.host != null || q.folder || q.added || q.power || q.datacenter != null || q.q) return this.vmsOf(conn, q);
    }
    return baseHandle.call(this, path, o);
  };
  var baseTick = W.tick;
  W.tick = function () { this.tickBatches(); return baseTick.apply(this, arguments); };
})(typeof window !== 'undefined' ? window : globalThis);
