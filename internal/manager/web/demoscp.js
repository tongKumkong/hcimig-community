/* hcimig console: the demo's answers for mapping rules (docs/api-reference.md, Mappings)
   and SCP as a destination (SCP). Names and addresses are invented. */
(function (root) {
  'use strict';
  var HC = root.HC, C = HC.core, W = HC.demo.World.prototype;
  function fail(msg, status) { var e = new Error(msg); e.status = status || 400; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function lc(s) { return String(s == null ? '' : s).toLowerCase(); }
  var NAMES = ['finance', 'hr', 'retail', 'logistics', 'engineering', 'sales', 'legal', 'support', 'research', 'marketing', 'payments', 'warehouse'];

  // ------------------------------------------------------------ the SCP
  W.scpSeed = function () {
    if (this.scp) return;
    var self = this, hcis = Object.keys(this.conns).filter(function (k) { return self.conns[k].kind === 'hci'; }).sort();
    var used = {};
    Object.keys(this.dests).forEach(function (k) { var p = self.dests[k].params || {}; if (p.connection) used[p.connection] = true; });
    var ready = hcis.filter(function (k) { return used[k] && self.conns[k].unlocked; });
    var locked = hcis.filter(function (k) { return !self.conns[k].unlocked; })[0];
    var spare = hcis.filter(function (k) { return !used[k] && self.conns[k].unlocked; })[0];
    // Every state of a pool in the demo: one HCI not signed in since the
    // restart, one signed in without a destination yet.
    if (!locked) { locked = 'hci-pool-c.example.invalid'; this.conns[locked] = { name: locked, kind: 'hci', url: 'https://' + locked, user: 'admin', about: 'Sangfor HCI 6.12.0', unlocked: false, sources: [] }; }
    if (!spare) { spare = 'hci-pool-d.example.invalid'; this.conns[spare] = { name: spare, kind: 'hci', url: 'https://' + spare, user: 'admin', about: 'Sangfor HCI 6.12.0', unlocked: true, sources: [] }; }
    var addr = function (i) { return '192.0.2.' + (11 + i); };
    var pools = [];
    ready.slice(0, 2).forEach(function (k, i) { pools.push({ id: 'az-' + (pools.length + 1), name: i ? 'Pool-B' : 'Pool-A', type: 'hci', hci: k, address: addr(pools.length) }); });
    if (locked) pools.push({ id: 'az-' + (pools.length + 1), name: 'Pool-C', type: 'hci', hci: locked, address: addr(pools.length) });
    if (spare) pools.push({ id: 'az-' + (pools.length + 1), name: 'Pool-D', type: 'hci', hci: spare, address: addr(pools.length) });
    pools.push({ id: 'az-' + (pools.length + 1), name: 'Pool-E', type: 'hci', hci: '', address: '192.0.2.25' });
    // No HCI sign-in and one network to copy on: the manager made its SCP
    // destination by itself (scpauto.go). Pool-D has no network to copy
    // on, the others two (routeNets).
    var poolF = { id: 'az-' + (pools.length + 1), name: 'Pool-F', type: 'hci', hci: '', address: '192.0.2.26' };
    pools.push(poolF);
    pools.push({ id: 'az-' + (pools.length + 1), name: 'vCenter pool', type: 'vmware', hci: '', address: '' });
    if (!this.dests['scp-pool-f']) this.dests['scp-pool-f'] = { name: 'scp-pool-f', driver: 'scp', params: { connection: 'scp-demo', pool: poolF.id, pool_name: 'Pool-F', network: 'dvs-copy', network_name: 'migration-copy', auto: '1' } };
    var readyIds = pools.filter(function (p) { return p.type === 'hci' && p.hci && ready.indexOf(p.hci) >= 0; }).map(function (p) { return p.id; });
    var tenants = [];
    for (var i = 0; i < 89; i++) {
      var name = i < NAMES.length ? NAMES[i] : 'tenant-' + (i < 99 ? '0' : '') + (i + 1);
      tenants.push({ id: 'proj-' + (1000 + i).toString(16), name: name, enabled: i !== 40, pools: i % 9 === 8 ? [] : readyIds.slice(0, i % 3 === 2 ? 1 : 2) });
    }
    tenants.push({ id: 'proj-small', name: 'tenant-small', enabled: true, pools: readyIds.slice(0, 1), small: true });
    tenants.push({ id: 'proj-nonet', name: 'tenant-nonet', enabled: true, pools: readyIds.slice(0, 1), nonet: true });
    this.conns['scp-demo'] = { name: 'scp-demo', kind: 'scp', url: 'https://scp.demo.invalid', user: 'AK7Q2demo', auth: 'keys', about: 'Sangfor SCP 6.12.0', unlocked: true, encrypted_only: false, sources: [], thumbprint: 'sha256:4a:1f:…' };
    this.scp = { 'scp-demo': { pools: pools, tenants: tenants, at: Date.now() - 42000, groups: {}, links: {} } };
    this.mappings = this.mappings || { version: 1, rules: [], defaults: {} };
    var first = Object.keys(this.dests).filter(function (k) { return self.dests[k].driver === 'hci'; }).sort()[0];
    if (first && readyIds.length) {
      this.mappings = { version: 2,
        rules: [{ name: 'finance', note: 'Finance VMs go to their tenant', match: { site: '', connection: '', cluster: '', host: '', folder: 'Finance', network: '', name: '' }, target: { scp: 'scp-demo', pool: readyIds[0], tenant: 'finance', group: 'finance', create_group: true, networks: { '*': 'vpc:sub-fin-1' } } },
          { name: 'test machines', note: '', match: { site: '', connection: '', cluster: '', host: '', folder: 'Test', network: '', name: '' }, target: { destination: first } }],
        defaults: {} };
    }
    this.seedHandover();
  };
  W.scpOf = function (name) {
    var s = this.scp && this.scp[name];
    if (!s) throw fail('no such SCP connection', 404);
    return s;
  };
  // The state of a pool, worked out now: sign-ins and destinations change.
  W.poolView = function (cn, p) {
    var self = this, S = this.scp[cn], link = S.links[p.id], hk = link || p.hci;
    var c = hk ? this.conns[hk] : null;
    var dests = c ? Object.keys(this.dests).filter(function (k) { return (self.dests[k].params || {}).connection === c.name; }) : [];
    var v = { id: p.id, name: p.name, type: p.type, status: 'normal', version: '6.12.0', target: false, state: '', text: '', tenants: S.tenants.filter(function (t) { return t.pools.indexOf(p.id) >= 0; }).length,
      cluster: { id: 'cl-' + p.id, name: p.name, ip: p.address } };
    if (p.type !== 'hci') { v.state = 'not-a-target'; v.text = 'a VMware pool: not a target'; return v; }
    // The SCP route, as the manager: an SCP destination of the pool makes
    // it ready when the HCI route is not.
    var sd = Object.keys(this.dests).filter(function (k) { var d = self.dests[k]; return d.driver === 'scp' && (d.params || {}).connection === cn && (d.params || {}).pool === p.id; }).sort();
    if (sd.length) v.scp_destinations = sd;
    if ((S.removed || {})[p.id]) v.route_removed = true;
    var viaSCP = function () {
      if (!sd.length) { v.text += ', or add an SCP destination for this pool: VMs are then made through SCP'; return v; }
      v.state = 'ready'; v.target = true; v.route = 'scp';
      v.text = 'VMs are made through SCP (destination ' + sd.join(', ') + ') on HCI ' + p.address + ' and handed over at the cutover';
      return v;
    };
    if (!c) { v.state = 'needs-sign-in'; v.text = 'sign in to HCI ' + p.address + ' to migrate into this pool'; v.hci = { address: p.address }; return viaSCP(); }
    v.hci = { connection: c.name, address: p.address, linked_by: link ? 'override' : 'address', unlocked: !!c.unlocked, destinations: dests };
    if (!c.unlocked) { v.state = 'locked'; v.text = 'sign in to HCI ' + p.address + ' again (connection ' + c.name + '): this manager does not have its password any more'; return viaSCP(); }
    if (!dests.length) { v.state = 'needs-destination'; v.text = 'add a destination on HCI connection ' + c.name + ': it gives the datastore and the network the copy uses'; return viaSCP(); }
    v.target = true; v.state = 'ready'; v.route = 'hci';
    v.text = 'VMs are made on HCI ' + p.address + ' (connection ' + c.name + ', destination ' + dests[0] + ') and handed over at the cutover';
    return v;
  };
  // A target that is refused, in the manager's words (manager/scpjob.go, scp/quota.go, scp/create.go).
  function labels(pl) { return pl.networks.map(function (n) { return n.label; }).join('; '); }
  function noCores(pl, need, what, others) {
    return 'tenant ' + pl.tenant_name + ' has ' + pl.quota.cores.left + ' cores left in pool ' + pl.pool_name + ': needs ' + (need + pl.quota.cores.waiting) + ' (' + what +
      (others ? ' and ' + others + (others > 1 ? ' others' : ' other') + ' waiting for this tenant and pool' : '') + ')';
  }
  W.placeOf = function (cn, poolId, tenant) {
    var S = this.scpOf(cn), p = S.pools.filter(function (x) { return x.id === poolId; })[0];
    if (!p) throw fail('SCP ' + cn + ' has no resource pool "' + poolId + '"', 404);
    var tn = tenant ? S.tenants.filter(function (x) { return x.id === tenant || lc(x.name) === lc(tenant); })[0] : null;
    if (tenant && !tn) throw fail('SCP ' + cn + ' has no tenant "' + tenant + '"', 404);
    var out = { pool: p.id, pool_name: p.name, tenant: tn ? tn.id : '', tenant_name: tn ? tn.name : '', linked: true, error: '', at: iso(Date.now() - 3000), age_s: 3,
      groups: [{ id: 'grp-0', name: 'Default group' }].concat((S.groups[(tn ? tn.id : '') + '/' + p.id] || []).map(function (g, i) { return { id: 'grp-n' + i, name: g }; })), networks: [], no_network_text: '', quota: null, waiting_jobs: 0 };
    if (tn) {
      ['finance', 'web', 'db'].forEach(function (g, i) { if (tn.name === 'finance' || i === 1) out.groups.push({ id: 'grp-' + g, name: g }); });
      if (tn.pools.indexOf(p.id) < 0) { out.linked = false; out.error = 'tenant ' + tn.name + ' is not linked to resource pool ' + p.name; return out; }
      if (tn.nonet) out.no_network_text = 'tenant ' + tn.name + ' has no network in pool ' + p.name + ': create one in SCP first (a VPC with a subnet, or a classic switch once the tenant\'s classic network is turned on in SCP\'s console)';
      else {
        var k = tn.name === 'finance' ? 'fin' : tn.id.slice(-3);
        out.networks = [{ ref: 'vpc:sub-' + k + '-1', kind: 'vpc', carries: {}, label: tn.name + '-vpc / app (198.51.100.0/25)', vpc: tn.name + '-vpc', subnet: 'app', cidr: '198.51.100.0/25', gateway: '198.51.100.1', dhcp: true },
          { ref: 'vpc:sub-' + k + '-2', kind: 'vpc', carries: {}, label: tn.name + '-vpc / db (198.51.100.128/25)', vpc: tn.name + '-vpc', subnet: 'db', cidr: '198.51.100.128/25', gateway: '198.51.100.129', dhcp: false }];
      }
      var w = this.waitingFor(p.id, tn.id);
      out.waiting_jobs = w.jobs;
      out.quota = tn.small
        ? { cores: { limit: 8, in_use: 6, left: 2, waiting: w.cores }, memory_mb: { limit: 16384, in_use: 8192, left: 8192, waiting: w.memory_mb }, storage: [{ tag: 'st-fast', name: 'Fast storage', limit: 204800, in_use: 102400, left: 102400, waiting: w.disk_mb }] }
        : { cores: { limit: 400, in_use: 120, left: 280, waiting: w.cores }, memory_mb: { limit: 1048576, in_use: 262144, left: 786432, waiting: w.memory_mb },
          storage: [{ tag: 'st-fast', name: 'Fast storage', limit: 10485760, in_use: 2097152, left: 8388608, waiting: w.disk_mb }, { tag: 'st-cap', name: 'Capacity storage', limit: -1, in_use: 4194304, left: -1, waiting: 0 }] };
    } else {
      out.networks = [{ ref: 'classic:dvs-admin', kind: 'classic', label: 'admin-switch (classic)', switch: 'admin-switch' }].concat(EDGE.map(function (g) {
        return { ref: 'edge:pg-' + (g[1] || 'all'), kind: 'edge', label: 'Edge-DC / ' + g[0] + ' (edge, ' + (g[1] ? 'VLAN ' + g[1] : 'trunk') + ')', switch: 'Edge-DC', carries: g[1] ? { vlan: g[1] } : { vlan: 1, tagged: 'all' } };
      }));
    }
    return out;
  };
  // The VLAN port groups of the edge (0: a trunk for all), and what the source's networks hand to a card.
  var EDGE = [['Production-VLAN20', 20], ['DB', 30], ['DMZ-VLAN40', 40], ['Voice', 70], ['Servers-100', 100], ['Servers-101', 101], ['Servers-102', 102], ['Servers-103', 103], ['Servers-104', 104], ['Servers-105', 105],
    ['Servers-106', 106], ['Backup', 200], ['All-VLANs', 0]];
  W.onNets = function (o, names) {
    var ids = { Databases: 30, Voice: 70 };
    o.networks = names;
    o.carries = names.map(function (n) { var m = /(\d+)\)?$/.exec(n), id = ids[n] || (m && +m[1]); return n === 'DC-Trunk' ? { tagged: 'all', other_macs: true } : /-inside$/.test(n) ? { inside: true } : id ? { vlan: id } : null; });
    return o;
  };
  // subnetOf: the subnet of a tenant that card i of the new VM goes to; null: to none.
  W.subnetOf = function (j, i) {
    var tg = j.target || {}, ref = ((tg.cards || [])[i] || {}).network || '';
    if (!tg.pool || !tg.tenant || ref.indexOf('vpc:') !== 0) return null;
    return this.placeOf(tg.scp, tg.pool, tg.tenant).networks.filter(function (n) { return n.ref === ref; })[0] || null;
  };
  // As the manager (netcarry.go): the cards whose network on the source hands them more VLANs than the new one does,
  // and what the system uses of them, where that is known.
  W.sayNets = function (j) {
    var o = j.origin || {}, tg = j.target || {}, de = this.dests[j.destination] || {}, d = de.params || {}, nets = [], out = [], nics = ((this.nodes[j.source_node] || {}).machine || {}).nics || [], self = this;
    if (tg.pool) try { nets = this.placeOf(tg.scp, tg.pool, tg.tenant).networks; } catch (e) { nets = []; }
    else if (de.driver === 'hci') { var ed = this.edgeCarries(); nets = Object.keys(ed).map(function (k) { return { ref: k, label: k, carries: ed[k] }; }); }
    [true, false].forEach(function (uses) {
      var had = [], no = [], ask = [], tell = function (x) { return '. ' + (uses ? x : 'If the system uses them (a router, a firewall, a host of VMs), ' + x.charAt(0).toLowerCase() + x.slice(1)); };
      nics.forEach(function (n, i) {
        var w = n.within, was = uses ? w : !w && (o.carries || [])[i], by = tg.networks || {}, ref = ((tg.cards || [])[i] || {}).network || by[(o.networks || [])[i]] || by['*'] || d.network_name || d.network, to = nets.filter(function (x) { return x.ref === ref; })[0];
        if (!was || !was.tagged || to && C.netFits(was, to.carries)) return;
        had.push(n.name + ' (' + was.tagged.replace(/,/g, ', ') + ')');
        (to && to.carries ? no : ask).push(n.name + ' ("' + (to ? to.label : ref) + '")');
      });
      if (had.length) out.push((uses ? 'the system uses tagged VLANs on these network cards: ' : 'on the source these network cards get tagged VLANs: ') + had.join(', ') +
        (de.driver === 'manual' ? tell('Connect the new VM to a network that lets them through, too') : '') +
        (no.length ? '. The network chosen for the new VM does not let all of them through: ' + no.join(', ') + tell('Choose one that does under "Change where it goes"') : '') +
        (ask.length && de.driver !== 'manual' ? tell('The network of the new VM has to let them through, too: ' + ask.join(', ')) : ''));
    });
    (this.addressesOf(j) || []).forEach(function (c) { // newaddr.go, oneAddrLines
      var at = (c.address || c.keeps || '').split('/')[0], had = C.ipv4(c.source), gone = C.fewIPs(c.gone || []), len = '/' + String(c.network).split('/')[1];
      if (had.length < 2 || !gone || !c.tenant && c.gone.length < 2) return;
      var s = 'on the source the network card ' + nics[c.card - 1].name + ' has several addresses, and ', tell = '. Tell whoever uses ' + gone + ' before the cutover';
      if (!c.tenant) s += 'one new address takes their place: ' + at + tell;
      else if (!at) s += 'in the tenant\'s subnet SCP gives it one, which it chooses. Enter one under Settings, "Address on the new VM", and tell whoever uses the old ones before the cutover: ' + gone;
      else s += 'in the tenant\'s subnet SCP gives it one: ' + at + tell + (c.gone.some(function (a) { return self.netOf(a + len) === c.network; }) ? '. If another one is to stay, enter it under Settings, "Address on the new VM"' : '');
      out.push(s);
    });
    if (!out.length && !j.net_said) return j;
    j.net_said = out;
    out.forEach(function (l) { self.jobLog(j, Date.parse(j.created) || Date.now(), 'preflight: ' + l); });
    return j;
  };
  // POST /api/mappings/networks: the networks of the machines that a rule takes, or a batch.
  W.mappedNets = function (b) {
    var self = this, nets = {}, unread = [], mt = b.match || {};
    Object.keys(this.conns).forEach(function (k) {
      var c = self.conns[k];
      if ((b.connection || mt.connection || k) !== k || c.kind === 'scp' || c.kind === 'hci' && !b.connection) return;
      if (!c.unlocked) { unread.push(k); return; }
      (b.select ? self.vmsOf(c, b.select).vms : self.allVMs(c)).forEach(function (v) {
        var o = v.origin || {};
        if (b.refs && b.refs.indexOf(v.ref) < 0 || !b.connection && !matches(mt, o, v.name)) return;
        (o.networks || []).forEach(function (n, i) { var x = nets[n] || (nets[n] = { name: n, vms: 0, carries: (o.carries || [])[i] || undefined }); x.vms++; });
      });
    });
    return { networks: Object.keys(nets).sort(C.compareNames).map(function (k) { return nets[k]; }), unread: unread };
  };
  // What jobs of a tenant in a pool not yet handed over will take.
  W.waitingFor = function (poolId, tenantId) {
    var self = this, o = { jobs: 0, cores: 0, memory_mb: 0, disk_mb: 0 };
    Object.keys(this.jobs).forEach(function (k) {
      var j = self.jobs[k], tg = j.target;
      if (!tg || tg.pool !== poolId || (tg.tenant || '') !== tenantId || (j.scp && j.scp.state === 'done')) return;
      var m = (self.nodes[j.source_node] || {}).machine || {};
      o.jobs++; o.cores += m.cpus || 2; o.memory_mb += m.memory_mb || 4096;
      (m.disks || []).forEach(function (d) { o.disk_mb += Math.round((d.size || 0) / 1048576); });
    });
    return o;
  };

  // --------------------------------------------- resolving a target (E)
  function glob(p, s) {
    var re = new RegExp('^' + String(p).replace(/[.+^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*').replace(/\?/g, '.') + '$', 'i');
    return re.test(s);
  }
  function matches(m, o, name) {
    m = m || {};
    if (m.site && lc(m.site) !== lc(o.site)) return false;
    if (m.connection && lc(m.connection) !== lc(o.connection)) return false;
    if (m.cluster && lc(m.cluster) !== lc(o.cluster)) return false;
    if (m.host && lc(m.host) !== lc(o.host)) return false;
    if (m.folder && !(lc(o.folder) === lc(m.folder) || lc(o.folder).indexOf(lc(m.folder) + '/') === 0)) return false;
    if (m.network && !(o.networks || []).some(function (n) { return lc(n) === lc(m.network); })) return false;
    if (m.name && !glob(m.name, name)) return false;
    // A tag (category=name, or a name alone) and a custom attribute
    // (name=value, or a name alone), as the manager matches them.
    var pair = function (want, have, keyOnly) {
      var i = have.indexOf('='), hk = i >= 0 ? have.slice(0, i) : (keyOnly ? have : ''), hv = i >= 0 ? have.slice(i + 1) : (keyOnly ? '' : have);
      var w = want.indexOf('=');
      if (w < 0) return glob(want.trim(), keyOnly ? hk : hv);
      return glob(want.slice(0, w).trim(), hk) && glob(want.slice(w + 1).trim(), hv);
    };
    if (m.tag && !(o.tags || []).some(function (x) { return pair(m.tag, x, false); })) return false;
    if (m.attribute && !Object.keys(o.attributes || {}).some(function (k) { return pair(m.attribute, k + '=' + o.attributes[k], true); })) return false;
    return true;
  }
  W.realDests = function () { var self = this; return Object.keys(this.dests).filter(function (k) { return self.dests[k].driver !== 'manual'; }).sort(); };
  // targetFor: which rule, which target, and what is wrong with it.
  W.targetFor = function (vm, maps, given, acc) {
    var o = vm.origin || {}, rule = '', tg = null, self = this;
    if (given && (given.destination || given.pool)) { tg = given; rule = 'given'; }
    else {
      var rules = maps.rules || [];
      for (var i = 0; i < rules.length; i++) if (matches(rules[i].match, o, vm.name)) { tg = rules[i].target; rule = 'rule ' + rules[i].name + ' (' + (i + 1) + ' of ' + rules.length + ')'; break; }
      if (!tg && o.site && maps.defaults && maps.defaults[o.site]) { tg = maps.defaults[o.site]; rule = 'default for site ' + o.site; }
      if (!tg && maps.defaults && maps.defaults['*']) { tg = maps.defaults['*']; rule = 'default for every site'; }
      if (!tg) {
        var real = this.realDests();
        if (real.length === 1) { tg = { destination: real[0] }; rule = 'the only destination'; }
        else return { rule: '', target: null, problems: ['no rule matches and there are ' + real.length + ' destinations (' + real.slice(0, 2).join(', ') + (real.length > 2 ? ', …' : '') + '): say which one this machine goes to'] };
      }
    }
    var out = Object.assign({ destination: '', datastore: '', pool: '', tenant: '', group: '', create_group: false, storage_class: '', scp: '', networks: {} }, tg);
    var problems = [];
    var need = { cpus: vm.cpus || 2, memory_mb: vm.memory_mb || 4096, disk_mb: Math.round((vm.disk_bytes || 0) / 1048576) };
    if (out.pool) {
      var cn = out.scp || Object.keys(this.scp || {})[0];
      var S = this.scp && this.scp[cn], p = S && S.pools.filter(function (x) { return x.id === out.pool; })[0];
      if (!p) return { rule: rule, target: null, need: need, problems: ['SCP ' + cn + ' has no resource pool "' + out.pool + '"'] };
      var pv = this.poolView(cn, p);
      out.scp = cn; out.pool_name = p.name;
      if (pv.state !== 'ready') problems.push('resource pool ' + p.name + ': ' + pv.text);
      else if (!out.destination) out.destination = pv.route === 'scp' ? pv.scp_destinations[0] : pv.hci.destinations[0];
      if (out.tenant) {
        var pl;
        try { pl = this.placeOf(cn, p.id, out.tenant); } catch (e) { problems.push(e.message); pl = null; }
        if (pl) {
          out.tenant_name = pl.tenant_name; out.tenant = pl.tenant; // the manager's target.tenant is the id
          if (!pl.linked) problems.push(pl.error);
          else {
            var its = 'tenant ' + pl.tenant_name + "'s networks in pool " + p.name;
            var refs = pl.networks.map(function (n) { return n.ref; });
            var nets = out.networks || {}, srcNets = (o.networks && o.networks.length ? o.networks : ['*']);
            if (pl.no_network_text) problems.push(pl.no_network_text);
            else srcNets.forEach(function (sn, i) {
              var r = nets[sn] || nets['*'];
              if (!r) problems.push('card ' + (i + 1) + ' needs one of ' + its + ': SCP detaches the cards when it hands a VM to a tenant (' + labels(pl) + ')');
              else if (refs.indexOf(r) < 0) problems.push('card ' + (i + 1) + ': "' + r + '" is not one of ' + its + ' (' + labels(pl) + ')');
            });
            if (out.group && !out.create_group && !pl.groups.some(function (g) { return lc(g.name) === lc(out.group) || g.id === out.group; })) problems.push('tenant ' + pl.tenant_name + ' has no group "' + out.group + '" in resource pool ' + p.name + ': choose one of its groups, or let hcimig create it (create_group)');
            if (pl.quota) {
              var key = p.id + '/' + pl.tenant, a = acc[key] || (acc[key] = { cores: 0, n: 0 });
              a.cores += need.cpus; a.n++;
              if (pl.quota.cores.left >= 0 && a.cores + pl.quota.cores.waiting > pl.quota.cores.left) problems.push(noCores(pl, a.cores, 'this machine', a.n - 1 + pl.waiting_jobs));
            }
          }
        }
      }
    } else if (out.destination && !this.dests[out.destination]) problems.push('destination "' + out.destination + '" is not configured');
    return { rule: rule, target: out, need: need, problems: problems };
  };
  W.resolve = function (b) {
    var self = this, maps = b.mappings || this.mappings || { rules: [], defaults: {} }, vms;
    if (b.nodes) vms = b.nodes.map(function (id) { var n = self.nodes[id] || {}; var m = n.machine || {}; return { ref: '', node: id, name: n.name, origin: n.origin || {}, cpus: m.cpus, memory_mb: m.memory_mb, disk_bytes: (m.disks || []).reduce(function (a, d) { return a + (d.size || 0); }, 0) }; });
    else {
      var conn = this.conns[b.connection];
      if (!conn) throw fail('no such connection', 404);
      vms = b.refs ? this.vmsOf(conn, {}).vms.filter(function (v) { return b.refs.indexOf(v.ref) >= 0; }) : this.vmsOf(conn, b.select || {}).vms;
      vms = vms.filter(function (v) { return !v.added; });
    }
    var acc = {}, totals = {}, unmatched = 0, off = 0;
    var items = vms.map(function (v) {
      var isOff = !b.nodes && v.power === 'poweredOff';
      var r = self.targetFor(v, maps, b.target, acc); // docs E: the dry run's "target"
      if (isOff && r.target && !r.problems.length) off++;
      if (!r.target) unmatched++;
      else {
        var tg = r.target, k = [tg.destination, tg.pool, tg.tenant || ''].join('|');
        var tt = totals[k] || (totals[k] = { destination: tg.destination, pool: tg.pool, pool_name: tg.pool_name || '', tenant: tg.tenant || '', tenant_name: tg.tenant_name || '', machines: 0, cpus: 0, memory_mb: 0, disk_mb: 0, capacity: { known: false }, quota: null });
        tt.machines++; tt.cpus += r.need.cpus; tt.memory_mb += r.need.memory_mb; tt.disk_mb += r.need.disk_mb;
      }
      return { ref: v.ref || '', name: v.name, node: v.node || '', origin: v.origin, off: isOff || undefined, rule: r.rule, target: r.target, need: r.need, problems: r.problems };
    });
    Object.keys(totals).forEach(function (k) {
      var tt = totals[k], d = self.dests[tt.destination], cd = d && d.capacity_demo;
      if (d && d.driver === 'hci') tt.capacity = cd ? { known: true, checked: iso(Date.now() - 600000), memory_free_mb: cd.fits * 8192, disk_free_mb: cd.fits * 204800, fits: tt.machines <= cd.fits, note: cd.note || '' }
        : { known: true, checked: iso(Date.now() - 600000), memory_free_mb: 2097152, disk_free_mb: 40000000, fits: tt.memory_mb <= 2097152 && tt.disk_mb <= 40000000, note: '' };
      if (tt.pool && tt.tenant) {
        var pl = self.placeOf(Object.keys(self.scp)[0], tt.pool, tt.tenant), q = pl.quota;
        if (q) { var fits = q.cores.left < 0 || tt.cpus + q.cores.waiting <= q.cores.left; tt.quota = { fits: fits, text: fits ? '' : noCores(pl, tt.cpus, tt.machines + ' machines here', pl.waiting_jobs) }; }
      }
    });
    return { items: items, totals: Object.keys(totals).map(function (k) { return totals[k]; }), unmatched: unmatched, off: off };
  };

  // ------------------------------------------- the hand-over at cutover
  W.seedHandover = function () {
    var self = this, S = this.scp && this.scp['scp-demo'];
    var pool = S && S.pools.filter(function (p) { return self.poolView('scp-demo', p).state === 'ready'; })[0];
    if (!pool) return;
    var done = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) { return j.state === 'done' && !j.target; }).slice(0, 3);
    // As the manager: a machine going into a pool has the pool's HCI destination.
    var pd = ((self.poolView('scp-demo', pool).hci || {}).destinations || [])[0];
    done.forEach(function (j, i) {
      var tn = i === 2 ? 'retail' : 'finance', ok = i !== 2;
      if (pd) j.destination = pd;
      j.target = { scp: 'scp-demo', pool: pool.id, pool_name: pool.name, tenant: S.tenants.filter(function (x) { return x.name === tn; })[0].id, tenant_name: tn, group: tn === 'finance' ? 'finance' : '', group_name: tn === 'finance' ? 'finance' : 'Default group', destination: j.destination,
        rule: i === 0 ? 'rule finance (1 of 2)' : 'given', cards: [{ source_network: 'VM Network', network: 'vpc:sub-fin-1', ip: '', label: tn + '-vpc / app (198.51.100.0/25)' }], networks: {} };
      j.scp = ok ? { connection: 'scp-demo', state: 'done', server_id: '5f1c' + i + 'e0a', found_s: 12 + i, allocated: true, placed: true, started: true, seconds: 61 + i * 7, task_text: 'Modified: Group: "Default group" -> "' + tn + '"; NIC 1: network -> ' + tn + '-vpc / app', error: '', at: j.finished || iso(Date.now() - 3600000) }
        : { connection: 'scp-demo', state: 'failed', pending: true, server_id: '7a2d11c', found_s: 14, allocated: false, placed: false, started: false, seconds: 48, task_text: '', error: 'Allocation failed: the tenant\'s quota of vCPU in this resource pool is exceeded (requested 8, available 2)', at: iso(Date.now() - 1800000) };
      if (!ok) { j.detail = 'cut over; not yet in tenant ' + tn + ': Allocation failed: the tenant\'s quota of vCPU in this resource pool is exceeded (requested 8, available 2). The new VM is ready but not started, and nothing was done to the source'; delete j.check; } // a check begins when the new VM is started
    });
    // One that is copied and waits for its cutover: the dialog asks SCP.
    var fin = S.tenants.filter(function (x) { return x.name === 'finance'; })[0];
    var wj = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; }).filter(function (j) { return j.state === 'synced' && !j.target && j.vm && !j.cutover_plan && (self.dests[j.destination] || {}).driver !== 'manual'; })[0];
    if (wj && fin) {
      if (pd) wj.destination = pd;
      wj.target = { scp: 'scp-demo', pool: pool.id, pool_name: pool.name, tenant: fin.id, tenant_name: 'finance', group: 'finance', group_name: 'finance', rule: 'given',
        cards: [{ source_network: 'VM Network', network: 'vpc:sub-fin-1', ip: '198.51.100.24', label: 'finance-vpc / app (198.51.100.0/25)' }], networks: { '*': 'vpc:sub-fin-1' } };
      wj.scp = { connection: 'scp-demo', state: 'waiting' };
      var wn = this.nodes[wj.source_node].machine.nics[0], w1 = String(wn.addrs[0]).split(/[./]/); // three addresses on its card, of which one stays
      wn.addrs = [0, 1, 2].map(function (i) { return w1.slice(0, 3).concat((+w1[3] + i * 3) % 250 || 7).join('.') + '/' + w1[4]; });
      this.sayNets(wj);
      wj._worksWith = '203.0.113.40 (port 22, winscp), 203.0.113.71 (port 5672, orders)';
      this.jobLog(wj, Date.now() - 86400000, 'preflight: ' + this.newAddress('198.51.100.24', wj._worksWith));
    }
  };
  W.handover = function (j) {
    if (!j.scp || !j.target || !j.target.pool) throw fail('this machine does not go through SCP');
    if (j.scp.state === 'done') return { ok: true, already: true };
    if (j.scp.state === 'running') throw fail('a hand-over of this machine is already running', 409);
    var self = this;
    j.scp.state = 'running'; j.scp.error = ''; j.detail = ''; this.changed();
    setTimeout(function () {
      j.scp = Object.assign(j.scp, { state: 'done', allocated: true, placed: true, started: true, seconds: 58, task_text: 'Modified: Group: "Default group" -> "' + (j.target.group_name || 'Default group') + '"', at: iso(Date.now()) });
      j.detail = ''; if (!j.check) j.check = self.demoCheck(j, { check: 'pending' }, Date.now()); self._rowsClean = false; self.changed();
    }, 2000);
    return { ok: true };
  };

  W.handoverOp = function (r) {
    var self = this;
    this.ops = this.ops || {}; this.opN = (this.opN || 0) + 1;
    var running = r.done || [], n = running.length;
    var op = { id: 'op' + (1000 + this.opN), action: 'handover', account: this.session ? this.session.name : '', state: n ? 'running' : 'done', created: iso(Date.now()), finished: n ? null : iso(Date.now()),
      matched: r.matched, parallel: 2, running: running.slice(0, 2), waiting: Math.max(0, n - 2), done: [], refused: r.refused || [],
      progress: '0 of ' + n + ' done, ' + (r.refused || []).length + ' refused, ' + Math.min(2, n) + ' under way (2 at once)' };
    this.ops[op.id] = op;
    if (n) setTimeout(function () {
      op.state = 'done'; op.finished = iso(Date.now()); op.done = running; op.running = []; op.waiting = 0;
      op.progress = n + ' of ' + n + ' done, ' + op.refused.length + ' refused';
      self.changed();
    }, 3000);
    return JSON.parse(JSON.stringify(op));
  };

  // routeNets: the admin project's networks to copy on in a pool.
  function routeNets(rp) {
    if (rp.name === 'Pool-D') return [];
    if (rp.name === 'Pool-F') return [{ id: 'dvs-copy', name: 'migration-copy' }];
    return [{ id: 'dvs-copy', name: 'migration-copy' }, { id: 'dvs-mgmt', name: 'management' }];
  }

  // ------------------------------------------------------------ routing
  var baseHandle = W.handle;
  W.handle = function (path, o) {
    var url = path.split('?'), p = url[0], q = {}, method = o.method || 'GET', body = o.body || {}, m;
    if (typeof body === 'string') { try { body = JSON.parse(body); } catch (e) { body = {}; } }
    // An SCP destination removed by a person: its pool is not set up by itself again (route_removed).
    if (this.auth.signedIn && method === 'DELETE' && (m = /^\/api\/destinations\/([^/]+)$/.exec(p))) {
      var rd = this.dests[decodeURIComponent(m[1])], rdp = (rd && rd.params) || {};
      var out = baseHandle.call(this, path, o);
      if (rd && rd.driver === 'scp' && this.scp && this.scp[rdp.connection] && !this.dests[rd.name]) (this.scp[rdp.connection].removed = this.scp[rdp.connection].removed || {})[rdp.pool] = true;
      return out;
    }
    // handover in act is an operation (round 5): 202 at once, then its progress.
    if (this.auth.signedIn && p === '/api/machines/act' && method === 'POST' && body.action === 'handover') return this.handoverOp(baseHandle.call(this, path, o));
    if (this.auth.signedIn && (m = /^\/api\/machines\/act\/([^/]+)$/.exec(p)) && method === 'GET') {
      var op0 = (this.ops || {})[decodeURIComponent(m[1])];
      if (!op0) throw fail('no such operation', 404);
      return JSON.parse(JSON.stringify(op0));
    }
    if (!this.auth.signedIn || !/^\/api\/(mappings|connections|jobs)/.test(p)) return baseHandle.call(this, path, o);
    (url[1] || '').split('&').forEach(function (kv) { var x = kv.split('='); if (x[0]) q[decodeURIComponent(x[0])] = decodeURIComponent((x[1] || '').replace(/\+/g, ' ')); });
    var self = this;
    if (p === '/api/mappings') {
      this.mappings = this.mappings || { version: 1, rules: [], defaults: {} };
      // As the manager, which keeps the names of what a rule leads to beside their ids.
      var named = function () {
        var m = JSON.parse(JSON.stringify(self.mappings));
        m.rules.map(function (r) { return r.target; }).concat(Object.keys(m.defaults || {}).map(function (k) { return m.defaults[k]; })).forEach(function (t) {
          var pl = null; try { pl = t && t.pool && self.placeOf(t.scp, t.pool, t.tenant || ''); } catch (e) { pl = null; }
          if (!pl) return;
          t.pool_name = pl.pool_name; t.group_name = t.group || ''; if (t.tenant) t.tenant_name = pl.tenant_name;
          t.network_names = {}; Object.keys(t.networks || {}).forEach(function (k) { t.network_names[k] = (pl.networks.filter(function (n) { return n.ref === t.networks[k]; })[0] || {}).label || t.networks[k]; });
        });
        return m;
      };
      if (method === 'GET') return named();
      if (body.version !== this.mappings.version) throw fail('the rules were changed by someone else (version ' + this.mappings.version + ', you sent ' + body.version + '): read them again', 409);
      var names = {};
      (body.rules || []).forEach(function (r, i) {
        if (!r.name) throw fail('rule ' + (i + 1) + ' has no name');
        if (names[lc(r.name)]) throw fail('there are two rules called "' + r.name + '"');
        names[lc(r.name)] = 1;
        var tg = r.target || {};
        if (!tg.destination && !tg.pool && !tg.datastore && !Object.keys(tg.networks || {}).length) throw fail('rule ' + r.name + ' says nowhere to go: give a destination, datastore, pool or networks');
        if (tg.destination && !self.dests[tg.destination]) throw fail('rule ' + r.name + ': destination "' + tg.destination + '" is not configured');
      });
      this.mappings = { version: this.mappings.version + 1, rules: body.rules || [], defaults: body.defaults || {} };
      this.changed();
      return named();
    }
    if (p === '/api/mappings/resolve' && method === 'POST') return this.resolve(body);
    if (p === '/api/mappings/networks' && method === 'POST') return this.mappedNets(body);
    if (p === '/api/connections' && method === 'POST' && body.kind === 'scp') {
      var u = String(body.url || '').trim(); if (u && u.indexOf('://') < 0) u = 'https://' + u;
      if (!u || !((body.access_key && body.secret_key) || (body.user && body.password))) throw fail('the address and either the access key and secret key or a user name and password are required');
      if (body.secret_key === 'wrong' || body.password === 'wrong') throw fail('could not sign in to ' + u + ': the access key or secret key is not valid (SCP said: "Signature does not match")');
      var nm = body.name || u.replace(/^https?:\/\//, '');
      var had = this.conns[nm];
      if (!this.scp || !this.scp[nm]) {
        var keep = this.scp; this.scp = null; this.scpSeed();
        var made = this.scp['scp-demo']; delete this.conns['scp-demo'];
        // As the manager at the add: the pool with one network to copy on is set up by itself (here when the demo had no SCP yet).
        var fd = this.dests['scp-pool-f'];
        if (fd && fd.params.connection === 'scp-demo' && !(keep && keep['scp-demo'])) fd.params.connection = nm;
        this.scp = keep || {}; this.scp[nm] = made;
      }
      this.conns[nm] = Object.assign(had || {}, { name: nm, kind: 'scp', url: u, user: body.access_key || body.user, auth: body.access_key ? 'keys' : 'password', about: 'Sangfor SCP 6.12.0', unlocked: true, sources: [], thumbprint: body.thumbprint || 'sha256:4a:1f:…' });
      this.changed();
      return { name: nm, about: 'Sangfor SCP 6.12.0', checking: false };
    }
    if ((m = /^\/api\/connections\/([^/]+)\/(scp)(\/.*)?$/.exec(p)) && this.scp && this.scp[decodeURIComponent(m[1])]) {
      var cn = decodeURIComponent(m[1]), S = this.scp[cn], rest = m[3] || '';
      if (!this.conns[cn].unlocked) throw fail('sign in to ' + cn + ' again: this manager does not have its secret key any more', 409);
      if (rest === '' && method === 'GET') {
        if (q.refresh) S.at = Date.now();
        return { connection: cn, version: '6.12.0', at: iso(S.at), age_s: Math.round((Date.now() - S.at) / 1000), took_ms: 812, error: '', tenants: S.tenants.length,
          pools: S.pools.map(function (x) { return self.poolView(cn, x); }) };
      }
      var pm = /^\/pools\/([^/]+)$/.exec(rest);
      if (pm && method === 'PUT') { if (body.hci_connection) { if (!this.conns[body.hci_connection]) throw fail('no HCI connection ' + body.hci_connection); S.links[decodeURIComponent(pm[1])] = body.hci_connection; } else delete S.links[decodeURIComponent(pm[1])]; this.changed(); return { ok: true }; }
      if (rest === '/tenants') {
        var tq = lc(q.q), list = S.tenants.filter(function (x) { return (!tq || lc(x.name).indexOf(tq) >= 0 || lc(x.id).indexOf(tq) >= 0) && (!q.pool || x.pools.indexOf(q.pool) >= 0); });
        var off = +q.offset || 0, lim = Math.min(500, +q.limit || 50);
        return { total: list.length, items: list.slice(off, off + lim).map(function (x) { return { id: x.id, name: x.name, enabled: x.enabled, pools: x.pools }; }) };
      }
      if (rest === '/place') return this.placeOf(cn, q.pool, q.tenant || '');
      var rm = /^\/pools\/([^/]+)\/route$/.exec(rest);
      if (rm) {
        var rp = S.pools.filter(function (x) { return x.id === decodeURIComponent(rm[1]); })[0];
        if (!rp) throw fail('SCP ' + cn + ' has no resource pool ' + rm[1]);
        if (rp.type !== 'hci') throw fail('resource pool ' + rp.name + ' is a ' + rp.type + ' pool: VMs are made only in HCI pools');
        var ch = { pool: rp.id, pool_name: rp.name, datastores: [{ id: 'ds-' + rp.id, name: 'VirtualDatastore1', free_mb: 7340032, type: 'vs', virtual: true,
          policies: [{ id: 'pol-2r', name: '2_replica', replica: 'rep2', default: true }, { id: 'pol-2rhp', name: '2_replica_high_performance', replica: 'rep2' }] }, { id: 'lun-' + rp.id, name: 'SAN-LUN01', free_mb: 9437184, type: 'iscsi', virtual: false }],
          networks: routeNets(rp), groups: [{ id: 'grp-mig', name: 'hcimig' }], destinations: [],
          images: (S.isoImages || [{ id: 'img-byhand', name: 'hcimig-boot-by-hand' }]).slice(), image_now: 'hcimig-site-1a2b3c4d5e' };
        if (method === 'GET') return ch;
        var net = ch.networks.filter(function (x) { return x.id === body.network || lc(x.name) === lc(body.network || ''); })[0];
        if (!net) throw fail(body.network ? 'the admin project has no classic network "' + body.network + '" in resource pool ' + rp.name : 'choose the network the new VMs use while they copy (network)');
        var dn = body.name || ('scp-' + lc(rp.name).replace(/[^a-z0-9]+/g, '-').replace(/^-|-$/g, ''));
        var ds = ch.datastores.filter(function (x) { return x.id === body.storage; })[0], gr = ch.groups.filter(function (x) { return x.id === body.group; })[0];
        var prm = { connection: cn, pool: rp.id, pool_name: rp.name, network: net.id, network_name: net.name, storage: body.storage || '', storage_name: ds ? ds.name : '', group: body.group || '', group_name: gr ? gr.name : '' };
        if (body.storage_policy) {
          if (!ds) throw fail('a storage policy is chosen together with its datastore: choose the datastore too (storage), or leave the policy empty for SCP\'s default');
          var pl = (ds.policies || []).filter(function (x) { return x.id === body.storage_policy || lc(x.name) === lc(body.storage_policy); })[0];
          if (!pl) throw fail('datastore ' + ds.name + ' has no storage policy "' + body.storage_policy + '" (SCP lists: ' + ((ds.policies || []).map(function (x) { return x.name; }).join(', ') || 'none') + ')');
          prm.storage_policy = pl.id; prm.storage_policy_name = pl.name;
        }
        if (body.image) {
          var im = ch.images.filter(function (x) { return x.id === body.image || lc(x.name) === lc(body.image); })[0];
          if (!im) throw fail('SCP has no ISO image "' + body.image + '" for resource pool ' + rp.name + ': upload this manager\'s boot image in SCP as an ISO image for the pool first, or leave the image empty and the manager uploads it');
          prm.image = im.id; prm.image_name = im.name;
        }
        this.dests[dn] = { name: dn, driver: 'scp', params: prm };
        this.dests[dn].check = this.destReport(this.dests[dn], false, true); // the manager checks it when it is saved
        this.changed();
        return { ok: true, name: dn, checking: true };
      }
    }
    if ((m = /^\/api\/jobs\/([^/]+)\/handover$/.exec(p)) && method === 'POST') {
      var j = this.jobs[decodeURIComponent(m[1])];
      if (!j) throw fail('no such job', 404);
      return this.handover(j);
    }
    if (p === '/api/jobs/batch' && method === 'POST' && (body.use_mapping || (body.setup && body.setup.target))) return this.startMappedBatch(body).batch; // the batch itself, as the manager answers
    // One job with a target (or with no destination: the rules decide).
    if (p === '/api/jobs' && method === 'POST' && (body.target || (!body.destination && this.mappings && this.mappings.rules.length))) {
      var n = this.nodes[body.source_node];
      if (!n || !n.machine) throw fail('pick an enrolled source');
      var mm = n.machine, vmx = { name: n.name, origin: n.origin || {}, cpus: mm.cpus, memory_mb: mm.memory_mb, disk_bytes: (mm.disks || []).reduce(function (a, d) { return a + (d.size || 0); }, 0) };
      var rr = this.targetFor(vmx, this.mappings || { rules: [], defaults: {} }, body.target, {});
      if (!rr.target) throw fail(rr.problems[0] || 'no target');
      if (rr.problems.length) throw fail(rr.problems[0]);
      var made = this.createJob(Object.assign({}, body, { destination: rr.target.destination }));
      var nj = this.jobs[made.id];
      nj.target = Object.assign({}, rr.target, { rule: rr.rule, group_name: rr.target.group || 'Default group',
        cards: (n.origin && n.origin.networks || ['*']).map(function (sn) { return { source_network: sn, network: (rr.target.networks || {})[sn] || (rr.target.networks || {})['*'] || '', ip: '' }; }) });
      if (rr.target.pool) nj.scp = { connection: rr.target.scp, state: 'waiting' };
      nj.origin = nj.origin || n.origin; this.sayNets(nj);
      return made;
    }
    return baseHandle.call(this, path, o);
  };
  // A batch whose targets come from the rules or from setup.target: each
  // item resolved; one that is refused says why before anything is copied.
  W.startMappedBatch = function (b) {
    var r = this.resolve(Object.assign({}, b, { target: (b.setup || {}).target })), self = this;
    var anyDest = (r.items.filter(function (x) { return x.target; })[0] || {}).target;
    var setup = Object.assign({}, b.setup || {}, { destination: (anyDest && anyDest.destination) || this.realDests()[0] });
    delete setup.target;
    var res = this.startBatch(Object.assign({}, b, { setup: setup, use_mapping: undefined }));
    var batch = res.batch, by = {};
    r.items.forEach(function (x) { by[x.ref] = x; });
    batch.items.forEach(function (it) {
      var x = by[it.ref];
      if (!x || it.state !== 'waiting') return;
      if (!x.target || x.problems.length) { it.state = 'refused'; it.reason = (x.problems[0] || 'no target'); batch.refused++; }
      else { it.target = x.target; it.rule = x.rule; }
    });
    this.batchProgress(batch);
    return res;
  };
  var baseAdd = W.batchAdd;
  W.batchAdd = function (b, conn, it) {
    baseAdd.call(this, b, conn, it);
    if (it.state === 'added' && it.target) {
      var j = this.jobs[it.job], tg = it.target;
      j.destination = tg.destination || j.destination;
      j.target = Object.assign({}, tg, { rule: it.rule, group_name: tg.group || 'Default group' });
      if (tg.pool) j.scp = { connection: tg.scp, state: 'waiting' };
      this.sayNets(j);
    }
  };
  var baseAct = W.actOne;
  W.actOne = function (j, a, arg) {
    if (a === 'handover') { this.handover(j); return; }
    // Start outside the tenant (round 5): the VM starts on HCI, outside its tenant.
    if (a === 'start-anyway') {
      if (!j.scp || j.scp.state !== 'failed' || !j.scp.pending) throw fail('its hand-over to SCP has not failed');
      j.scp.pending = false; j.detail = 'cut over and started under the admin project; not yet placed in SCP: hand over again when SCP can take it';
      if (!j.check) j.check = this.demoCheck(j, { check: 'pending' }, Date.now());
      Object.defineProperty(j, 'anyway', { value: true, writable: true, enumerable: false, configurable: true }); this._rowsClean = false; return;
    }
    return baseAct.call(this, j, a, arg);
  };
  // The rows of a failed hand-over carry the actions that fix it and,
  // after Start outside the tenant, a note (docs C1 round 5).
  var baseRowsScp = W.machineRows;
  W.machineRows = function () {
    var rows = baseRowsScp.call(this), self = this;
    rows.forEach(function (r) {
      var j = self.jobs[r.id];
      if (j && j.target && j.target.pool) r.into = (j.target.pool_name || j.target.pool) + (j.target.tenant_name || j.target.tenant ? ' · ' + (j.target.tenant_name || j.target.tenant) : '');
      if (j && j.target && j.target.pool) { r.pool = j.target.pool_name || j.target.pool; r.tenant = j.target.tenant_name || j.target.tenant || ''; }
      if (j && r.status === 'done' && j.scp && j.scp.state === 'done') r.in_scp = true;
      if (j && j.target && j.target.rule && j.target.rule !== 'given') { var rm = /^rule (.*) \(\d+ of \d+\)$/.exec(j.target.rule); r.rule = rm ? rm[1] : j.target.rule; }
      if (!j || !j.scp) return;
      var tn = (j.target && j.target.tenant_name) || 'admin';
      if (j.scp.state === 'failed' && j.scp.pending) r.actions = ['handover', 'start-anyway'];
      else if (j.anyway && j.scp.state !== 'done') { r.actions = ['handover']; r.note = 'started without the hand-over to SCP: not yet in tenant ' + tn; }
    });
    return rows;
  };
  var baseCause = W.causeFor;
  W.causeFor = function (it, conns, blocked) {
    var j = it.job;
    if (j && j.scp && j.scp.state === 'failed' && j.scp.pending) return 'handover:' + ((j.target && j.target.tenant_name) || 'admin');
    return baseCause.call(this, it, conns, blocked);
  };
  var baseText = W.causeText;
  W.causeText = function (k) {
    if (k.indexOf('handover:') === 0) return 'Cut over, not yet handed to tenant ' + k.slice(9);
    return baseText.call(this, k);
  };
  var baseTick = W.tick;
  W.tick = function () {
    var self = this;
    Object.keys(this.jobs).forEach(function (k) {
      var j = self.jobs[k];
      if (j.scp && j.scp.state === 'waiting' && j.state === 'done') j.scp = Object.assign(j.scp, { state: 'done', server_id: 'c0' + j.id.slice(-4), found_s: 11, allocated: !!(j.target && j.target.tenant), placed: true, started: true, seconds: 57, task_text: 'Modified: Group: "Default group" -> "' + ((j.target && j.target.group) || 'Default group') + '"', at: new Date().toISOString() });
    });
    return baseTick.apply(this, arguments);
  };
  var baseTrail = W.trailEvents;
  W.trailEvents = function (j) {
    var out = baseTrail.call(this, j), x = j.scp;
    if (!x || x.state === 'waiting') return out;
    var t = Date.parse(x.at || '') || Date.now() - 600000, base = { role: 'manager', node: 'manager', nid: 'manager', job: j.id, pass: 0 };
    var e = function (dt, step, ph, level, msg, o) { out.push(Object.assign({ at: t + dt, step: step, ph: ph, level: level, msg: msg }, base, o || {})); };
    e(0, 'scp.find', 'ok', 'info', 'the new VM found in SCP by its name and MAC address', { dur_ms: (x.found_s || 12) * 1000, f: { server_id: x.server_id } });
    if (j.target && j.target.tenant) e(2000, 'scp.allocate', x.allocated ? 'ok' : 'fail', x.allocated ? 'info' : 'error', x.allocated ? 'handed to tenant ' + j.target.tenant_name : 'not handed to tenant ' + j.target.tenant_name, { dur_ms: 45000, err: x.allocated ? undefined : x.error });
    if (x.placed) e(48000, 'scp.place', 'ok', 'info', 'group and networks set', { dur_ms: 6000, f: { task: x.task_text } });
    if (x.started) e(56000, 'scp.verify', 'ok', 'info', 'SCP says the new VM runs', { dur_ms: 2000 });
    out.sort(function (a, b) { return a.at - b.at; });
    return out;
  };
})(typeof window !== 'undefined' ? window : globalThis);
