/* hcimig console: pure logic. No DOM access here, so every rule can be
   tested with plain Node. Depends on i18n.js (HC.t, HC.tn, HC.lang). */
(function (root) {
  'use strict';
  var HC = root.HC = root.HC || {};

  // The six steps every machine goes through, in order.
  var STEPS = ['step.source', 'step.vm', 'step.first', 'step.sync', 'step.cutover', 'step.done'];
  var INTERVALS = [0, 15, 30, 60, 240, 1440];

  function isZeroTime(t) { return !t || String(t).indexOf('0001-') === 0; }
  function ms(t) { return isZeroTime(t) ? 0 : Date.parse(t) || 0; }
  function passesOf(j) { return j.passes || []; }
  // verifyOf: the copy that compares every block (docs round 6): due
  // (rehash_next), running (the pass under way has rehash), and the last
  // one that ended.
  function verifyOf(j) {
    var ps = passesOf(j), run = j.state === 'syncing' || j.state === 'cutover';
    var cur = run && ps.length && !ps[ps.length - 1].ok && !ps[ps.length - 1].error ? ps[ps.length - 1] : null;
    var last = null;
    for (var i = ps.length - 1; i >= 0; i--) if (ps[i].rehash && ps[i] !== cur && (ps[i].ok || ps[i].error)) { last = ps[i]; break; }
    return { running: !!(cur && cur.rehash), due: !!j.rehash_next && !(cur && cur.rehash), last: last };
  }
  function lastPass(j) { var p = passesOf(j); return p.length ? p[p.length - 1] : null; }
  function hasOkCopy(j) { return passesOf(j).some(function (p) { return p.ok && !p.final; }); }
  function lastOkCopy(j) {
    var p = passesOf(j);
    for (var i = p.length - 1; i >= 0; i--) if (p[i].ok) return p[i];
    return null;
  }
  // forecastKeys: the texts for a job's cutover forecast (the manager's
  // CutoverForecast): what the final copy reads, whether a time is known,
  // and whether to warn that it is above the 5 minute target. null when the
  // manager sent none or one this page does not know.
  function forecastKeys(fc) {
    if (!fc || ['written', 'unchanged', 'all'].indexOf(fc.reads) < 0) return null;
    return { reads: 'cut.fc.' + fc.reads, time: fc.seconds > 0 ? 'cut.fc.time' : 'cut.fc.noTime', long: !!(fc.over_target && fc.seconds > 0) };
  }

  // stage says which of the six steps a job is on. It is the same rule the
  // first console used: at = index of the current step (6 = all done).
  function stage(j) {
    var ok = hasOkCopy(j), busy = j.state === 'syncing' || j.state === 'cutover', at = 1;
    switch (j.state) {
      case 'new': case 'provisioned': at = 1; break;
      case 'ready': at = 2; break;
      case 'syncing': at = ok ? 3 : 2; break;
      case 'synced': at = 3; break;
      case 'cutover': at = 4; break;
      case 'done': at = 6; break;
      case 'failed':
        var lp = lastPass(j);
        at = !j.vm ? 1 : !j.receiver ? 1 : !ok ? 2 : (lp && lp.final) ? 4 : 3;
        break;
    }
    return { at: at, busy: busy, okPass: ok, failed: j.state === 'failed', done: j.state === 'done' };
  }

  // fits mirrors the manager's rule for binding a destination VM to a job.
  function fits(spec, n) {
    if (!spec || !n || !n.disk_mb || n.disk_mb.length < (spec.disk_mb || []).length) return false;
    for (var i = 0; i < spec.disk_mb.length; i++) if (n.disk_mb[i] < spec.disk_mb[i]) return false;
    return true;
  }

  // Look-ups built once per state: with thousands of jobs a search through
  // every destination or node for each job is what makes a page slow.
  var LOOKUP = typeof WeakMap === 'function' ? new WeakMap() : null;
  function lookup(S) {
    var L = LOOKUP && LOOKUP.get(S);
    if (L) return L;
    L = { dest: {}, free: null };
    (S.destinations || []).forEach(function (d) { if (!(d.name in L.dest)) L.dest[d.name] = d; });
    if (LOOKUP) LOOKUP.set(S, L);
    return L;
  }
  function destOf(S, name) {
    var d = lookup(S).dest;
    return Object.prototype.hasOwnProperty.call(d, name) ? d[name] : null;
  }
  function isManualDest(S, name) { var d = destOf(S, name); return !d || d.driver === 'manual'; }

  function freeReceivers(S) {
    return (S.nodes || []).filter(function (n) { return n.kind === 'receiver' && !n.job_id; });
  }

  // A short row (GET /api/nodes, the lean console) has platform and os on
  // the node itself, not under machine.
  function srcPlatform(n) { return n ? (n.machine && n.machine.platform) || n.platform || '' : ''; }

  // ---------------------------------------------------------------------
  // What hcimig left on a source, and removing it. A source "has an agent"
  // when the program reported what it created there (agent_files); VMs read
  // from outside (VMware, Hyper-V, Nutanix) never do.
  var AGENTLESS = { vmware: 1, hyperv: 1, nutanix: 1, scp: 1 };
  function hasAgent(n) { return !!(n && n.agent_files && n.agent_files.program && !AGENTLESS[srcPlatform(n)]); }
  function removalState(n) { return n && n.removal ? n.removal.state || '' : ''; }
  // canRemoveAgent: the agent reports in, so it can be told to remove itself.
  function canRemoveAgent(n) {
    var r = removalState(n);
    return hasAgent(n) && !!n.online && r !== 'removing' && r !== 'removed';
  }

  // describe turns a job (or a source that has no job yet) into everything the
  // screens need: lane, status, whose turn it is, tone and valid actions.
  function describeJob(S, nodes, j) {
    var st = stage(j), src = nodes[j.source_node] || null, rcv = j.receiver ? nodes[j.receiver] || null : null;
    var manual = isManualDest(S, j.destination), status, turn;
    var nextSync = ms(j.next_sync);
    switch (j.state) {
      case 'done': status = 'done'; break;
      // Asked for again and waiting its turn: nothing to do for a person.
      case 'failed': status = j.queued_at && !isZeroTime(j.queued_at) && !j.source_hold && !j.hook_hold && !wentBack(j) ? 'queued' : 'failed'; break;
      case 'new': status = j.auto_start && !manual ? 'vm-starting' : 'create-vm'; break; // Save and start: the manager creates the VM
      case 'provisioned': status = manual ? 'waiting-vm' : 'vm-starting'; break;
      case 'ready': status = j.queued_at && !isZeroTime(j.queued_at) ? 'queued' : j.interval_min > 0 && nextSync ? 'scheduled-first' : 'ready'; break; // queued: its first copy waits its turn on the host
      case 'syncing': status = st.okPass ? 'copying' : 'copying-first'; break;
      case 'cutover': status = 'cutting-over'; break;
      case 'synced': status = 'synced'; break;
      default: status = 'unknown';
    }
    // Cut over, but the hand-over to SCP failed: not in its tenant, not
    // started; the person's turn (docs C1 round 5, status handover-failed).
    if (status === 'done' && j.scp && j.scp.state === 'failed' && j.scp.pending) status = 'handover-failed';
    var base = status;
    // Held: the new VM waits because the source was not confirmed off. A
    // source that stopped reporting is then no news: the hold is the story.
    // A person went back after the cutover (job.back): the new VM is off on
    // purpose, so its silence is no news either.
    if (status !== 'done' && status !== 'handover-failed' && !(j.state === 'failed' && (j.source_hold || j.hook_hold || wentBack(j)))) {
      if (src && !src.online) status = 'src-offline';
      else if (rcv && !rcv.online && !st.busy) status = 'rcv-offline';
    }
    var auto = { 'vm-starting': 1, 'scheduled-first': 1, 'queued': 1, 'copying': 1, 'copying-first': 1, 'cutting-over': 1 };
    turn = status === 'done' ? 'done' : auto[status] ? 'auto' : 'you';
    // Nothing is asked of the person for a machine whose cutover has a
    // time, or for a copy the manager tries again by itself.
    var planAt = status === 'synced' ? planned(j) : 0;
    var retrying = status === 'failed' && !!j.retry_at && !isZeroTime(j.retry_at);
    if (planAt || retrying) turn = 'auto';
    var tone = { done: 'ok', failed: 'bad', 'handover-failed': 'bad', 'src-offline': 'bad', 'rcv-offline': 'bad', synced: 'ok', 'waiting-vm': 'warn',
      'create-vm': 'info', ready: 'info', unknown: 'warn' }[status] || 'neutral';
    var lane = st.at >= 6 ? 5 : Math.max(1, Math.min(4, st.at));
    if (status === 'done' && j.not_adapted && j.not_adapted !== 'asked') tone = 'warn'; // on HCI, but nothing in it was adapted ("asked": left as it is by choice, no fault)
    if (retrying) tone = 'warn';
    // Cut over, and the check after it found something (job.check): a person
    // looks. The machine stays done: nothing is undone by itself.
    if (status === 'done' && j.check && j.check.state === 'look') { tone = 'warn'; turn = 'you'; }
    if (wentBack(j)) tone = 'warn';
    var claimed = !!(j.claimed && status !== 'done');
    if (claimed) { tone = 'bad'; turn = 'you'; }
    // A pass that stands still and whose source session ended (round 11 O):
    // a problem, though the manager ends and starts the pass again itself.
    var sessionOver = !claimed && !!(j.heard && j.heard.session_over) && (j.state === 'syncing' || j.state === 'cutover');
    if (sessionOver) tone = 'bad';
    return {
      kind: 'job', id: j.id, name: j.name || '', job: j, src: src, rcv: rcv, stage: st, base: base, status: status,
      turn: turn, tone: tone, lane: lane, manual: manual, dest: destOf(S, j.destination), planAt: planAt, retrying: retrying, claimed: claimed, sessionOver: sessionOver,
      os: src && src.machine ? src.machine.os || '' : '', platform: srcPlatform(src),
      created: ms(j.created), actions: withRemoveAgent(actionsFor(S, j, st, manual, src, rcv), src, st)
    };
  }
  // Remove agent is offered for any source whose agent reports in and no
  // copy runs (also after the migration, while the old machine still runs).
  function withRemoveAgent(a, src, st) {
    if (!st.busy && canRemoveAgent(src)) {
      var at = a.length && a[a.length - 1].id === 'delete' ? a.length - 1 : a.length;
      a.splice(at, 0, { id: 'remove-agent', label: 'act.removeAgent', danger: true });
    }
    return a;
  }

  function describeSource(n) {
    var m = n.machine || {};
    var size = (m.disks || []).reduce(function (a, d) { return a + (d.size || 0); }, 0);
    return {
      kind: 'source', id: n.id, name: n.name || '', node: n, src: n, stage: { at: 0, busy: false, okPass: false, failed: false, done: false },
      status: n.online ? 'setup' : 'src-offline-idle', base: 'setup', turn: 'you', tone: n.online ? 'info' : 'bad', lane: 0,
      os: m.os || n.os || '', platform: m.platform || n.platform || '', disks: (m.disks || []).length, size: size, created: 0,
      // A connected agent is removed from its machine before it is
      // forgotten; one that does not report can only be forgotten.
      actions: n.online ? [{ id: 'setup', primary: true, label: 'act.setup' }, canRemoveAgent(n) ? { id: 'remove-forget', label: 'act.removeForget', danger: true } : { id: 'forget', label: 'act.forget', danger: true }]
        : [{ id: 'forget', primary: true, label: 'act.forget', danger: true }]
    };
  }

  // actionsFor lists what the operator may do on a job in its current state,
  // primary action first. These are the manager's own rules (Action,
  // provision, startPass, bootDestination); offering anything else would only
  // produce an error.
  // lateStart: a new VM hcimig started that has been silent much longer
  // than this manager's new VMs take to report in (and than five minutes).
  function lateStart(S, j, now) {
    var ri = (S && S.report_in) || {}, since = ms(j.provisioned_at);
    return j.state === 'provisioned' && !!since && (now || Date.now()) - since > Math.max(300, 2 * (ri.longest_seconds || 0)) * 1000;
  }
  // unseen: cut over and started, and the platform has not seen the system
  // start for more than 20 minutes (as the manager's list row says).
  function unseen(j, now) {
    return !!(j && j.tools === 'waiting' && j.tools_since && now - Date.parse(j.tools_since) >= 20 * 60000);
  }
  // canTest: the destination can make a test copy of the new VM (the
  // manager's dest.TestCloner: the HCI driver).
  function canTest(S, j, manual) {
    var d = destOf(S, j.destination);
    return !manual && !!d && d.driver === 'hci' && !!(j.vm && j.vm.id);
  }
  // wentBack: a person went back after this machine's cutover, and no new
  // cutover was run since (the manager's job.back with its failed step).
  function wentBack(j) { return !!(j && j.back && j.state === 'failed' && j.failed_step === 'cutover.go-back'); }
  // canGoBack: the manager can go back for this machine (its action
  // go-back): the cutover is done and the source is still known. A manager
  // from before that action does not name answer_look in its options.
  function canGoBack(S, j, src) {
    return !!(j && j.state === 'done' && src && !(j.origin && j.origin.gone) && S && S.options && 'answer_look' in S.options);
  }
  function actionsFor(S, j, st, manual, src, rcv) {
    // On a destination hcimig operates it can start the new VM from its
    // boot image again: offered when the VM does not report in.
    var restart = !manual && j.vm && j.vm.id ? { id: 'reimage', label: 'act.reimage' } : null;
    var a = [], lp = lastPass(j);
    // Two machines claim to be the new VM (round 11): the job is paused until
    // a person keeps the first one or has the new VM created again.
    if (j.claimed && j.state !== 'done') {
      a.push({ id: 'claim-keep', label: 'act.claimKeep', primary: true });
      if (!manual) a.push({ id: 'claim-recreate', label: 'act.claimRecreate', danger: true });
      if (!st.busy) a.push({ id: 'delete', label: 'act.remove', danger: true });
      return a;
    }
    var L = lookup(S), free = L.free || (L.free = freeReceivers(S).filter(function (n) { return n.online; }));
    var picker = function () {
      free.forEach(function (n) { a.push({ id: 'bind', label: 'act.bind', arg: n.id, node: n, fits: fits(j.spec, n), primary: false }); });
    };
    switch (j.state) {
      case 'new':
        // With "Save and start" the manager creates the VM by itself.
        if (!(j.auto_start && !manual)) a.push({ id: 'provision', label: 'act.provision', primary: true });
        break;
      case 'provisioned':
        if (restart && lateStart(S, j)) a.push(Object.assign({ primary: true }, restart));
        picker();
        break;
      case 'ready':
        a.push({ id: 'sync', label: 'act.firstCopy', primary: true });
        break;
      case 'synced':
        a.push({ id: 'cutover', label: 'act.cutover', primary: true });
        a.push({ id: 'sync', label: 'act.syncNow' });
        // The copy that compares every block (round 6), unless one is due.
        if (!j.rehash_next) a.push({ id: 'verify', label: 'act.verify' });
        // A test start: a look at the migrated machine, the source left
        // alone (where the platform can clone the new VM: Sangfor HCI).
        if (canTest(S, j, manual) && !j.test) a.push({ id: 'test-start', label: 'act.testStart' });
        break;
      case 'failed':
        // A person went back after the cutover: the new VM is off. It is
        // restarted from the boot image first, then cut over again.
        if (wentBack(j)) {
          if (rcv && rcv.online) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          else if (restart) a.push({ id: 'reimage', label: 'back.prepare', primary: true });
          break;
        }
        // The cutover held the new VM back: the source was not confirmed
        // off. Start it on a person's word, or tell the source again.
        // The cutover hook before the start did not agree: ask it again,
        // or start on a person's word.
        if (j.hook_hold) {
          a.push({ id: 'boot', label: 'hookhold.ask', primary: true });
          a.push({ id: 'boot-without-hook', label: 'hookhold.start' });
          break;
        }
        // The cutover waits before the switch: an address of the source
        // answered on the new VM's network. Look again (the cutover goes
        // on by itself when nobody answers), or a person's own word.
        if (j.source_hold && j.source_hold.why === 'address') {
          var canLook = !!(rcv && rcv.online), looking = !!j.source_hold.looking;
          if (canLook && !looking) a.push({ id: 'addr-look', label: 'addr.look', primary: true });
          a.push({ id: 'boot', label: 'addr.start', primary: !canLook });
          if (j.source_hold.cards_off) a.push({ id: 'addr-cards-off', label: 'addr.cardsOff' });
          if (canLook && !looking) a.push({ id: 'cutover', label: 'act.cutoverAgain' });
          // Given up: a source that went off before the final copy stays
          // off while the cutover waits, and comes back only then.
          if (j.source_off_first || j.source_net_off_first) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
          break;
        }
        if (j.source_hold) {
          a.push({ id: 'boot', label: 'hold.start', primary: true });
          if (j.source_hold.again && src && src.online) a.push({ id: 'source-off', label: 'hold.again' });
          break;
        }
        // A creation that failed half way: what it may have left is
        // cleared first (the manager refuses a second VM next to it).
        if (!j.vm && j.half_made_vm) a.push({ id: 'remove-half-made', label: 'act.halfRemove', primary: true });
        else if (!j.vm) a.push({ id: 'provision', label: 'act.provisionRetry', primary: true });
        else if (!j.receiver) { if (restart) a.push(Object.assign({ primary: true }, restart)); picker(); }
        // A cutover its application group gave up: the new VM was put
        // back to wait for copies, so it is cut over again, not started.
        else if (lp && lp.final && lp.ok && lp.finalized && !lp.given_up) a.push({ id: 'boot', label: 'act.boot', primary: true });
        else if (lp && lp.final) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
        else {
          a.push({ id: 'sync', label: 'act.retry', primary: true });
          if (st.okPass) a.push({ id: 'cutover', label: 'act.cutover' });
        }
        break;
    }
    // A new VM that reported in and went silent, before any final copy.
    if (restart && j.receiver && rcv && !rcv.online && !st.busy && (j.state === 'ready' || j.state === 'synced' || j.state === 'failed') && !j.source_hold && !j.hook_hold && !(lp && lp.final)
      && !a.some(function (x) { return x.id === 'reimage'; })) a.push(restart);
    // A running copy can be stopped, except once the cutover's guest
    // adaptation has begun (the manager says "adapting") or while a stop is
    // already on its way.
    // A machine that waits for its application group has no copy to
    // stop: the group's cutover is given up on the group's page.
    if ((j.state === 'syncing' || j.state === 'cutover') && !j.adapting && !j.stopping && !j.group_wait) a.push({ id: 'stop', label: 'act.stop', danger: true });
    // A lost connection is retried by the manager; the operator may stop that.
    if (j.state === 'failed' && j.retry_at && !isZeroTime(j.retry_at)) {
      var at = a.length && a[0].primary ? 1 : 0;
      a.splice(at, 0, { id: 'stop-retry', label: 'act.stopRetry' });
    }
    // A time for the cutover can be chosen once a first copy has ended well,
    // and changed or dropped until the cutover starts.
    if ((j.state === 'synced' || j.state === 'syncing' || (j.state === 'failed' && st.okPass && !(lp && lp.final && lp.ok && lp.finalized))) && !j.then_cutover) a.push({ id: 'plan', label: planned(j) ? 'act.replan' : 'act.plan' });
    if (planned(j) && j.state !== 'done' && j.state !== 'cutover') a.push({ id: 'unplan', label: 'act.unplan' });
    // No schedule once the final copy is in and adapted: another copy would
    // write over the adapted disk.
    if (j.state !== 'done' && !(lp && lp.final && lp.ok && lp.finalized)) a.push({ id: 'interval', label: 'act.schedule' });
    // Cut over, but SCP refused the hand-over: asking again is the next
    // step, and while the new VM waits for it, starting it without.
    if (j.state === 'done' && j.scp && j.scp.state === 'failed') {
      a.push({ id: 'handover', label: 'ho.again', primary: !!j.scp.pending });
      if (j.scp.pending) a.push({ id: 'start-anyway', label: 'ho.anyway' });
    }
    if (!st.busy) a.push({ id: 'delete', label: j.state === 'done' ? 'act.removeDone' : 'act.remove', danger: j.state !== 'done' });
    return a;
  }

  // planned: the time a person chose for the cutover (ms), or 0.
  function planned(j) { return j && j.cutover_plan && !isZeroTime(j.cutover_plan) ? ms(j.cutover_plan) : 0; }

  // model is the whole state, described once per update.
  function model(S) {
    S = S || {};
    var nodes = {};
    (S.nodes || []).forEach(function (n) { nodes[n.id] = n; });
    var used = {};
    (S.jobs || []).forEach(function (j) { used[j.source_node] = true; });
    var jobs = (S.jobs || []).map(function (j) { return describeJob(S, nodes, j); });
    var sources = (S.nodes || []).filter(function (n) { return n.kind === 'agent' && !used[n.id]; }).map(describeSource);
    var items = sources.concat(jobs);
    var jobById = {}, srcById = {};
    jobs.forEach(function (x) { if (!(x.id in jobById)) jobById[x.id] = x; });
    sources.forEach(function (x) { if (!(x.id in srcById)) srcById[x.id] = x; });
    var counts = { you: 0, auto: 0, done: 0, total: items.length, jobs: jobs.length };
    items.forEach(function (it) { counts[it.turn]++; });
    var lanes = [[], [], [], [], [], []];
    items.forEach(function (it) { lanes[it.lane].push(it); });
    lanes.forEach(function (l) { l.sort(byAttention); });
    var conns = S.connections || [];
    var lockedDest = (S.destinations || []).filter(function (d) {
      var c = d.params && d.params.connection;
      return c && conns.some(function (x) { return x.name === c && !x.unlocked; });
    });
    return {
      S: S, nodes: nodes, items: items, jobs: jobs, sources: sources, counts: counts, lanes: lanes,
      free: freeReceivers(S), lockedConns: conns.filter(function (c) { return !c.unlocked; }), lockedDest: lockedDest,
      byId: function (id) { return Object.prototype.hasOwnProperty.call(jobById, id) ? jobById[id] : null; },
      sourceById: function (id) { return Object.prototype.hasOwnProperty.call(srcById, id) ? srcById[id] : null; }
    };
  }

  var ATTN = { failed: 0, 'src-offline': 0, 'rcv-offline': 0, 'src-offline-idle': 1, synced: 2, 'waiting-vm': 3, ready: 4, 'create-vm': 5, setup: 6 };
  function byAttention(a, b) {
    var x = a.turn === 'you' ? (ATTN[a.status] != null ? ATTN[a.status] : 7) : 8 + (a.turn === 'done' ? 1 : 0);
    var y = b.turn === 'you' ? (ATTN[b.status] != null ? ATTN[b.status] : 7) : 8 + (b.turn === 'done' ? 1 : 0);
    return x - y || compareNames(a.name, b.name);
  }
  // One collator for every comparison: localeCompare with options builds a
  // new one on each call, which costs seconds when sorting thousands.
  var COLLATOR = typeof Intl === 'object' && Intl.Collator ? new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' }) : null;
  function compareNames(a, b) { a = String(a); b = String(b); return COLLATOR ? COLLATOR.compare(a, b) : a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' }); }

  // ---------------------------------------------------------------------
  // Headline sentence on the home screen.
  function headline(counts) {
    var you = counts.you, auto = counts.auto, done = counts.done;
    var words = you <= 12 && auto <= 12 && done <= 12;
    var w = function (n) { return words ? { n: HC.countWord(n), N: HC.countWord(n, true) } : { n: String(n), N: String(n) }; };
    if (!counts.total) return HC.t('head.empty');
    if (!you && !auto) return HC.tn('head.allDone', done, w(done));
    if (!you) return HC.t(counts.look ? 'head.nothingLook' : 'head.nothingForYou') + ' ' + HC.tn('head.autoOnly', auto, w(auto));
    // Machines that are only not started yet are not counted with the
    // ones that stopped or wait for their cutover: at thousands they hid
    // the real work ("1660 need you" for 186 problems). They get their own
    // short sentence.
    var wait = Math.max(0, Math.min(counts.toStart || 0, you)), real = you - wait;
    var parts = [];
    if (real) parts.push(HC.tn(counts.look ? 'head.look' : 'head.you', real, w(real)));
    if (wait) parts.push(HC.tn(real ? 'head.alsoStart' : 'head.start', wait, w(wait)));
    if (auto) parts.push(HC.tn('head.alsoAuto', auto, w(auto)));
    return parts.join(' ');
  }

  // ---------------------------------------------------------------------
  // Copy speed and time left, from successive progress reports.
  function Rates() { this.m = {}; }
  Rates.prototype.update = function (id, p, now) {
    if (!p || !p.total_size) { delete this.m[id]; return; }
    var r = this.m[id];
    if (!r || p.total_done < r.lastDone || p.total_size !== r.size) {
      r = this.m[id] = { size: p.total_size, samples: [], lastDone: p.total_done };
    }
    var s = r.samples;
    if (!s.length || s[s.length - 1].d !== p.total_done) s.push({ t: now, d: p.total_done, r: p.read_bytes || 0 });
    while (s.length > 2 && now - s[0].t > 120000) s.shift();
    r.lastDone = p.total_done;
  };
  Rates.prototype.forget = function (keep) {
    var m = this.m;
    Object.keys(m).forEach(function (k) { if (!keep[k]) delete m[k]; });
  };
  // eta: pct (0..100), bps (bytes compared per second, 0 if unknown),
  // left (seconds, or null when unknown or stalled), stalled.
  Rates.prototype.eta = function (id, p, now) {
    if (!p || !p.total_size) return { pct: 0, bps: 0, left: null, stalled: false };
    var pct = Math.max(0, Math.min(100, p.total_done * 100 / p.total_size));
    var r = this.m[id], bps = 0, stalled = false;
    if (r && r.samples.length >= 2) {
      var a = r.samples[0], b = r.samples[r.samples.length - 1], dt = (b.t - a.t) / 1000;
      if (dt >= 3 && b.d > a.d) bps = (b.d - a.d) / dt;
      stalled = now - b.t > 60000;
    }
    var left = bps > 0 && !stalled ? (p.total_size - p.total_done) / bps : null;
    // A first copy that skips never-written areas: the time left is what
    // is still to read at the speed the source is read, not the disk size
    // at the speed of the start (read_left; a site said "2 h 31 min" for
    // a copy of 10 minutes).
    if (left != null && p.read_left > 0) {
      var a2 = r.samples[0], b2 = r.samples[r.samples.length - 1], dt2 = (b2.t - a2.t) / 1000;
      if (dt2 >= 3 && b2.r > a2.r) left = Math.min(left, p.read_left / ((b2.r - a2.r) / dt2));
    }
    return { pct: pct, bps: bps, left: left, stalled: stalled };
  };

  // ---------------------------------------------------------------------
  // Formatting. Units stay the same in Thai (GB, MB).
  function size(n) {
    n = +n || 0;
    var u = [[1099511627776, 'TB'], [1073741824, 'GB'], [1048576, 'MB'], [1024, 'KB']];
    for (var i = 0; i < u.length; i++) {
      if (n >= u[i][0]) {
        var v = n / u[i][0];
        return (v < 10 ? v.toFixed(1).replace(/\.0$/, '') : Math.round(v)) + ' ' + u[i][1];
      }
    }
    return Math.round(n) + ' B';
  }
  // versionOlder: build a is older than build b. Builds are dotted numbers
  // (2026.12.02.1338); anything else ("dev", "") is never older.
  function versionOlder(a, b) {
    var num = function (v) { return /^\d+(\.\d+)*$/.test(String(v || '')) ? String(v).split('.').map(Number) : null; };
    var x = num(a), y = num(b);
    if (!x || !y) return false;
    for (var i = 0; i < Math.max(x.length, y.length); i++) {
      var p = x[i] || 0, q = y[i] || 0;
      if (p !== q) return p < q;
    }
    return false;
  }
  function duration(sec) {
    sec = Math.max(0, Math.round(+sec || 0));
    if (sec < 60) return HC.t('dur.s', { s: sec });
    var m = Math.round(sec / 60);
    if (m < 60) return HC.t('dur.m', { m: m });
    var h = Math.floor(m / 60), r = m % 60;
    if (h >= 48) return HC.t('dur.d', { d: Math.round(h / 24) });
    return r ? HC.t('dur.hm', { h: h, m: r }) : HC.t('dur.h', { h: h });
  }
  // calmKind: the manager's words about a machine that waits or whose pass
  // starts again by itself (docs: collector updates, passes whose reader is
  // gone): 'wait', 'retry', 'putoff', or '' for anything else.
  function calmKind(d) {
    d = String(d || '');
    if (!d) return '';
    if (/started again by itself|is started again|starts again by itself/i.test(d)) return 'retry';
    if (/\bput off\b/i.test(d)) return 'putoff';
    if (/^waits\b|\bwaits its turn\b|\bwaits:|^the cutover waits/i.test(d)) return 'wait';
    return '';
  }
  function ago(t, now) {
    var x = typeof t === 'number' ? t : ms(t);
    if (!x) return HC.t('time.never');
    var s = (now - x) / 1000;
    if (s < 45) return HC.t('time.justNow');
    return HC.t('time.ago', { d: duration(s) });
  }
  function locale() { return HC.lang() === 'th' ? 'th-TH' : 'en-GB'; }
  function clock(t) {
    var x = typeof t === 'number' ? t : ms(t);
    if (!x) return '';
    return new Date(x).toLocaleTimeString(locale(), { hour: '2-digit', minute: '2-digit', hour12: false });
  }
  // zone: the viewer's time zone as a short name ("GMT+7", "UTC"), said
  // beside a time the manager gave so nobody reads it as the manager's.
  function zone(at) {
    try {
      var parts = new Intl.DateTimeFormat('en-GB', { timeZoneName: 'short' }).formatToParts(at ? new Date(at) : new Date());
      for (var i = 0; i < parts.length; i++) if (parts[i].type === 'timeZoneName') return parts[i].value;
    } catch (e) { /* an old browser: no name */ }
    return '';
  }
  // localTimes: a line the manager wrote (its record keeps UTC) with each
  // of its times in this browser's zone, as ctl and the reports do
  // (manager.LocalTimes, timezone.go: the same forms). Quoted words ("…",
  // “…”) are a guest's or a platform's and stay as they are; so do times
  // with milliseconds and zones written by their names.
  var REC_TIME = /\b(?:(\d{4}-\d{2}-\d{2} )?(\d{2}):(\d{2})(:\d{2}(?:\.\d)?)? UTC(?:([+-])(\d{2}):(\d{2}))?|(\d{4}-\d{2}-\d{2})[ T](\d{2}):(\d{2})(:\d{2})?(?:Z| ?([+-])(\d{2}):?(\d{2})?))\b/g;
  function pad2(n) { return (n < 10 ? '0' : '') + n; }
  function localTimesIn(s, ref) {
    return s.replace(REC_TIME, function (m) {
      var p = Array.prototype.slice.call(arguments, 0, 15);
      var date = p[1], hh = p[2], mm = p[3], secs = p[4], sign = p[5], oh = p[6], om = p[7];
      if (p[8]) { date = p[8]; hh = p[9]; mm = p[10]; secs = p[11]; sign = p[12]; oh = p[13]; om = p[14]; }
      var off = sign ? ((+oh) * 60 + (+om || 0)) * (sign === '-' ? -1 : 1) : 0;
      var sec = secs ? +secs.slice(1, 3) : 0, tenth = secs && secs.length > 3 ? secs.slice(4) : '';
      var x;
      if (date) {
        var d = date.trim().split('-');
        x = Date.UTC(+d[0], +d[1] - 1, +d[2], +hh, +mm, sec) - off * 60000;
        if (isNaN(x)) return m;
      } else {
        // The time of day nearest to ref.
        var r = new Date(ref + off * 60000);
        x = Date.UTC(r.getUTCFullYear(), r.getUTCMonth(), r.getUTCDate(), +hh, +mm, sec) - off * 60000;
        if (x - ref > 12 * 3600000) x -= 86400000;
        else if (ref - x > 12 * 3600000) x += 86400000;
      }
      var lt = new Date(x);
      var out = pad2(lt.getHours()) + ':' + pad2(lt.getMinutes());
      if (date) out = lt.getFullYear() + '-' + pad2(lt.getMonth() + 1) + '-' + pad2(lt.getDate()) + ' ' + out;
      if (secs) out += ':' + pad2(lt.getSeconds()) + (tenth ? '.' + tenth : '');
      var z = zone(x);
      return out + (z ? ' ' + z : '');
    });
  }
  function localTimes(s, now) {
    s = s == null ? '' : String(s);
    if (s.indexOf(':') < 0) return s;
    var ref = now || Date.now(), out = '', from = 0, q = '';
    for (var i = 0; i < s.length; i++) {
      var c = s.charAt(i);
      if (!q && (c === '"' || c === '“')) { out += localTimesIn(s.slice(from, i), ref); from = i; q = c; }
      else if ((q === '"' && c === '"') || (q === '“' && c === '”')) { out += s.slice(from, i + 1); from = i + 1; q = ''; }
    }
    return out + (q ? s.slice(from) : localTimesIn(s.slice(from), ref));
  }
  function whenZoned(t, now) {
    var x = typeof t === 'number' ? t : ms(t), z = x ? zone(x) : '';
    return when(t, now) + (z ? ' ' + z : '');
  }
  function when(t, now) {
    var x = typeof t === 'number' ? t : ms(t);
    if (!x) return HC.t('time.never');
    var d = new Date(x), n = new Date(now);
    if (d.toDateString() === n.toDateString()) return HC.t('time.today', { time: clock(x) });
    var y = new Date(now - 86400000);
    if (d.toDateString() === y.toDateString()) return HC.t('time.yesterday', { time: clock(x) });
    return d.toLocaleDateString(locale(), { day: 'numeric', month: 'short' }) + ' ' + clock(x);
  }
  function intervalText(min) {
    min = +min || 0;
    if (!min) return HC.t('sched.manual');
    if (min % 1440 === 0) return HC.tn('sched.days', min / 1440, { n: min / 1440 });
    if (min % 60 === 0) return HC.tn('sched.hours', min / 60, { n: min / 60 });
    return HC.tn('sched.minutes', min, { n: min });
  }

  // ---------------------------------------------------------------------
  // What Cut over will do for THIS job, in order.
  // What a person chose for the source at cutover: keep (nothing is done
  // to it), disconnect (its network cards are disabled) or shutdown. hcimig
  // never chooses for them: nothing chosen is "keep".
  function sourceAfter(j) {
    var a = j && j.source_after;
    return a === 'shutdown' || a === 'disconnect' || a === 'keep' ? a : (j && j.shutdown_source ? 'shutdown' : 'keep');
  }
  // The choices this source offers. A Nutanix VM cannot be disconnected by
  // hcimig yet; a machine started from the hcimig image is not running its
  // own system, so there is nothing to disconnect.
  function sourceChoices(m) {
    var c = ['keep'];
    if (m && m.platform && m.platform !== 'nutanix' && !m.boot_image) c.push('disconnect');
    c.push('shutdown');
    return c;
  }
  function disconnectHint(m) {
    var p = m && m.platform;
    return 'after.disconnectHint.' + (p === 'vmware' || p === 'hyperv' || p === 'scp' || p === 'windows' ? p : 'linux');
  }
  // shutdownFirst: a VMware, Hyper-V or SCP VM read through its platform is
  // shut down BEFORE its final copy when "shut down" is chosen, so that
  // nothing it writes is missed (manager/shutfirst.go; the job setting
  // shutdown_order=after keeps the old order). disconnectFirst: the same
  // order for "disconnect": the platform takes the cards off first, so
  // nothing reaches the VM over the network that the final copy misses.
  function offFirstPlatform(j, src) {
    var p = src ? srcPlatform(src) : '';
    return (p === 'vmware' || p === 'hyperv' || p === 'scp') && !hasAgent(src) && (j.params || {}).shutdown_order !== 'after';
  }
  function shutdownFirst(j, src, after) {
    return (after || sourceAfter(j)) === 'shutdown' && offFirstPlatform(j, src);
  }
  function disconnectFirst(j, src, after) {
    return (after || sourceAfter(j)) === 'disconnect' && offFirstPlatform(j, src);
  }
  // holdPause: an agent on a Linux system keeps its pause of writes after
  // the final copy until the machine is off the network (job setting
  // pause_hold, manager/pausehold.go).
  function holdPause(j, src, after) {
    var m = (src && src.machine) || {};
    after = after || sourceAfter(j);
    return !!j.freeze && pauseHoldWanted(j) && (after === 'shutdown' || after === 'disconnect') && m.platform === 'linux' && !m.boot_image;
  }
  // pauseHoldWanted: what a person chose for pause_hold, or else what
  // hcimig preselects (a database found on the machine, or the machine is
  // in an application group: j.pause_hold.preset, pausehold.go).
  function pauseHoldWanted(j) {
    var p = (j.params || {}).pause_hold;
    if (p === 'on') return true;
    if (p === 'off') return false;
    return !!(j.pause_hold && j.pause_hold.preset);
  }
  // A Windows machine read by its own agent: nothing pauses its writes;
  // its final copy reads one shadow copy set of all volumes, and a person
  // may have chosen services that are stopped before it (job param
  // stop_services, manager/winsource.go).
  function winAgent(src) {
    var m = (src && src.machine) || {};
    return m.platform === 'windows' && !m.boot_image;
  }
  function stopServices(j, src) {
    if (!winAgent(src)) return [];
    return String((j && j.params || {}).stop_services || '').split(/[\s,;]+/).filter(Boolean);
  }
  // canPause: the kinds of source whose writes hcimig can pause for the
  // final copy (the manager keeps "freeze" only for these).
  function canPause(src) {
    var m = (src && src.machine) || {};
    return (m.platform === 'linux' && !m.boot_image) || m.platform === 'vmware';
  }
  function cutoverSteps(j, manual, agent, after, src) {
    after = after || sourceAfter(j);
    var s = [];
    var win = winAgent(src), frozen = !!j.freeze && (!src || !src.machine || !src.machine.platform || canPause(src));
    if (shutdownFirst(j, src, after)) {
      s.push('cut.shutdownFirst');
      s.push('cut.final');
      if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.outage');
      return s;
    }
    if (disconnectFirst(j, src, after)) {
      s.push('cut.disconnectFirst');
      s.push(frozen ? 'cut.freeze' : 'cut.noFreeze');
      s.push('cut.final');
      if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.outageNetOff');
      return s;
    }
    if (stopServices(j, src).length) s.push('cut.winStop');
    s.push(frozen ? (holdPause(j, src, after) ? 'cut.freezeHold' : 'cut.freeze') : win ? 'cut.winShadow' : 'cut.noFreeze');
    s.push('cut.final');
    if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
    if (agent) s.push(j.keep_agent ? 'cut.keepAgent' : 'cut.removeAgent');
    s.push(after === 'shutdown' ? 'cut.shutdown' : after === 'disconnect' ? 'cut.disconnect' : 'cut.noShutdown');
    if (manual) s.push('cut.manual');
    // With the source shut down or disconnected by hcimig, the new VM is
    // started when that is done (the two have one name and one set of addresses).
    else s.push(j.start_destination ? (after === 'shutdown' ? 'cut.startAfterOff' : after === 'disconnect' ? 'cut.startAfterNet' : 'cut.start') : 'cut.noStart');
    s.push('cut.outage');
    return s;
  }

  // ---------------------------------------------------------------------
  // Clean up: each thing hcimig created for a finished migration and what
  // is known about it. Only what the manager recorded is claimed: a removal
  // the source confirmed, a guest clean-up finalize.sh reported, a boot
  // image the manager detached itself.
  //   agent    agentless | bootimage | unknown | kept | there | removing | removed | partial | refused | unreachable | after-off
  //   guest    agentless | bootimage | unknown | kept | removed | nothing | partial | not-run
  //   snapshots agentless (one per copy, removed after it) | vss (Windows shadow copies) | none | bootimage
  //   iso      detached | manual
  //   via      collector | host (shared with other machines)
  function cleanupRows(it, viaHyperv) {
    var j = it.job || {}, n = it.src || {}, plat = it.platform, rows = [];
    var agentless = !!AGENTLESS[plat], r = n.removal || null;
    // A powered-off machine read by the boot image: nothing was installed
    // on it (its platform is the guest's own, linux or windows).
    if (!agentless && n.machine && n.machine.boot_image) {
      rows.push({ id: 'agent', state: 'bootimage' }, { id: 'guest', state: 'bootimage' }, { id: 'snapshots', state: 'bootimage' });
      rows.push({ id: 'iso', state: it.manual ? 'manual' : 'detached' });
      return rows;
    }
    var agent;
    if (agentless) agent = { id: 'agent', state: 'agentless' };
    else if (!hasAgent(n)) agent = { id: 'agent', state: 'unknown' };
    else if (r && r.state) agent = { id: 'agent', state: r.state, removal: r };
    else agent = { id: 'agent', state: j.keep_agent ? 'kept' : 'there' };
    if (agent.state === 'kept' && n.online) agent.can = true;
    if (agent.state === 'there' || agent.state === 'refused' || agent.state === 'partial' || agent.state === 'unreachable') agent.can = canRemoveAgent(n);
    if (!n.online && agent.state !== 'removed' && agent.state !== 'agentless' && agent.state !== 'unknown' && agent.state !== 'removing' && agent.state !== 'after-off') agent.command = (r && r.command) || n.uninstall_command || '';
    if (agent.state === 'removing' && !n.online) { agent.state = 'unreachable'; agent.command = (r && r.command) || n.uninstall_command || ''; }
    rows.push(agent);
    var g = j.guest_cleanup || null;
    if (agentless) rows.push({ id: 'guest', state: 'agentless' });
    else if (g && g.state) rows.push({ id: 'guest', state: g.state, guest: g });
    else rows.push({ id: 'guest', state: 'unknown' });
    rows.push({ id: 'snapshots', state: agentless ? 'agentless' : plat === 'windows' ? 'vss' : 'none' });
    rows.push({ id: 'iso', state: it.manual ? 'manual' : 'detached' });
    if (n.via) rows.push({ id: 'via', state: viaHyperv ? 'host' : 'collector', name: n.via });
    // The agent inside Windows read BitLocker volumes decrypted: the new
    // VM's copies are not encrypted (manager: bitlockerLine).
    if (j.bitlocker_agent && j.bitlocker_agent.length) rows.push({ id: 'bitlocker', state: 'decrypted', name: j.bitlocker_agent.join(', ') });
    return rows;
  }

  // leftToDo: a finished machine that still needs a person: nothing in it
  // was adapted, or the agent is still on its source.
  function leftToDo(it, viaHyperv) {
    if (!it.job || it.job.state !== 'done') return false;
    if (it.job.not_adapted && it.job.not_adapted !== 'asked') return true;
    return cleanupRows(it, viaHyperv).some(function (r) { return r.id === 'bitlocker' || r.id === 'agent' && (r.state === 'there' || r.state === 'refused' || r.state === 'partial' || r.state === 'unreachable'); });
  }

  // Lines the manager wrote at job creation: "preflight: ...".
  function preflight(j) {
    return (j.log || []).map(function (l) {
      var i = l.indexOf('preflight: ');
      return i >= 0 ? l.slice(i + 11) : null;
    }).filter(function (x) { return x; });
  }

  // ---------------------------------------------------------------------
  // Table: search, filter and sort.
  var FILTERS = ['all', 'you', 'auto', 'problem', 'done', 'ready', 'start', 'lane0', 'lane1', 'lane2', 'lane3', 'lane4', 'lane5'];
  var SORTS = ['attention', 'name', 'stage', 'newest'];
  // What a person means by a search: every word must match. A word of
  // digits matches a number from its start ("30" finds web-30 and
  // 10.0.30.5, never 130 or 2301); a word with a dot and digits matches the
  // start of an address; other words match inside the name, the source, the
  // system, the platform or the connection. The destination is matched as a
  // whole: by "to:name" or by typing the start of its name.
  var PLATFORM_WORDS = { vmware: 'vmware vsphere esxi', hyperv: 'hyper-v hyperv', nutanix: 'nutanix ahv', linux: 'linux', windows: 'windows', image: 'image iso', hci: 'sangfor hci', scp: 'sangfor scp' };
  function searchWords(q) {
    var out = [], re = /(\w+:)?"([^"]*)"|(\S+)/g, m;
    q = String(q || '').toLowerCase();
    while ((m = re.exec(q))) out.push(m[3] != null ? m[3] : (m[1] || '') + m[2]);
    return out.filter(Boolean);
  }
  function itemIPs(it) {
    var n = it.src || {}, m = n.machine || {}, out = (n.ips || []).slice();
    (m.nics || []).forEach(function (x) { (x.addrs || []).forEach(function (a) { out.push(String(a).split('/')[0]); }); });
    return out;
  }
  function numberStarts(text, w) {
    var re = /\d+/g, m, lead = w.charAt(0) === '0' && w.length > 1;
    while ((m = re.exec(text))) {
      if (m[0].indexOf(w) === 0) return true;
      if (!lead && m[0].replace(/^0+(?=\d)/, '').indexOf(w) === 0) return true;
    }
    return false;
  }
  function wordMatches(it, w, ctx) {
    var j = it.job || {}, n = it.src || {}, via = n.via || '', conn = (ctx && ctx.connOf && ctx.connOf[via]) || '';
    var p = /^(to|dest|from|via|ip):(.*)$/.exec(w);
    if (p) {
      var v = p[2];
      if (!v) return true;
      if (p[1] === 'to' || p[1] === 'dest') return String(j.destination || '').toLowerCase().indexOf(v) === 0;
      if (p[1] === 'ip') return itemIPs(it).some(function (a) { return a.indexOf(v) === 0; });
      return [via, conn, PLATFORM_WORDS[it.platform] || ''].join(' ').toLowerCase().indexOf(v) >= 0;
    }
    var names = [it.name, n.name || ''].join(' ').toLowerCase();
    if (/^\d+$/.test(w)) return numberStarts(names, w) || itemIPs(it).some(function (a) { return a.split('.').some(function (o) { return o.indexOf(w) === 0; }); });
    if (/^[\d.]+$/.test(w) && w.indexOf('.') >= 0) return itemIPs(it).some(function (a) { return a.indexOf(w) === 0; });
    var hay = [names, it.os || '', PLATFORM_WORDS[it.platform] || '', via, conn].join(' ').toLowerCase();
    var at = hay.indexOf(w);
    while (at >= 0) {
      // A word that starts with a digit does not start inside a number.
      if (!/^\d/.test(w) || !at || !/\d/.test(hay.charAt(at - 1))) return true;
      at = hay.indexOf(w, at + 1);
    }
    return false;
  }
  function matchesQuery(it, q, ctx) {
    var whole = String(q).trim().toLowerCase(), dest = it.job ? String(it.job.destination || '').toLowerCase() : '';
    // "to:" takes the rest of the query up to the next "word:", spaces
    // and all, since destination names have spaces ("to:hci bkk c03").
    var to = /(?:^|\s)(?:to|dest):(.*?)(?=\s+\w+:|$)/.exec(whole);
    if (to) {
      if (dest.indexOf(to[1].trim()) !== 0) return false;
      q = whole.replace(to[0], ' ');
    }
    var words = searchWords(q);
    if (!words.length) return true;
    if (!to && whole.length >= 3 && dest && dest.indexOf(whole) === 0) return true;
    return words.every(function (w) { return wordMatches(it, w, ctx); });
  }
  // causeOf: what a machine with a problem shares with others, so many can
  // be shown (and fixed) as one: the step it stopped at, the destination it
  // cannot use, the connection that must be signed in again, the collector
  // or host that reads it, or the machine that does not report.
  function causeOf(it, ctx) {
    if (it.tone !== 'bad') return '';
    var n = it.src || {}, j = it.job || {}, conn = ctx && ctx.connOf && n.via ? ctx.connOf[n.via] : '';
    if (it.claimed) return 'vm-claimed:' + ((j.claimed && j.claimed.from) || '');
    if (it.sessionOver) return 'pass-session-ended';
    if (it.status === 'src-offline') {
      if (conn && ctx.locked && ctx.locked[conn]) return 'locked:' + conn;
      return n.via ? 'via:' + n.via : 'silent-src';
    }
    if (it.status === 'rcv-offline') return 'silent-rcv';
    if (it.status === 'failed') {
      if (ctx && ctx.blockedDest && ctx.blockedDest[j.destination]) return 'dest:' + j.destination;
      return 'step:' + (j.failed_step || '');
    }
    return 'other:' + it.status;
  }
  function filterItems(items, q, f, s, ctx) {
    q = String(q || '').trim();
    f = f || 'all';
    var cause = f.indexOf('cause:') === 0 ? f.slice(6) : null;
    var out = items.filter(function (it) {
      if (f === 'you' && it.turn !== 'you') return false;
      if (f === 'auto' && it.turn !== 'auto') return false;
      if (f === 'done' && it.turn !== 'done') return false;
      if (f === 'problem' && it.tone !== 'bad') return false;
      if (f === 'ready' && !(it.turn === 'you' && it.tone !== 'bad' && it.status === 'synced')) return false;
      if (f === 'start' && !(it.turn === 'you' && it.tone !== 'bad' && it.status !== 'synced')) return false;
      if (cause !== null && causeOf(it, ctx) !== cause) return false;
      if (f.indexOf('lane') === 0 && it.lane !== +f.slice(4)) return false;
      return !q || matchesQuery(it, q, ctx);
    });
    var cmp = {
      name: function (a, b) { return compareNames(a.name, b.name); },
      stage: function (a, b) { return a.lane - b.lane || compareNames(a.name, b.name); },
      newest: function (a, b) { return b.created - a.created || compareNames(a.name, b.name); },
      attention: byAttention
    }[s] || byAttention;
    return out.sort(cmp);
  }

  HC.core = {
    STEPS: STEPS, INTERVALS: INTERVALS, FILTERS: FILTERS, SORTS: SORTS,
    isZeroTime: isZeroTime, ms: ms, versionOlder: versionOlder, stage: stage, fits: fits, model: model, actionsFor: actionsFor, lateStart: lateStart, unseen: unseen, wentBack: wentBack, canGoBack: canGoBack,
    headline: headline, Rates: Rates, size: size, duration: duration, calmKind: calmKind, ago: ago, clock: clock, when: when, whenZoned: whenZoned, zone: zone, localTimes: localTimes,
    intervalText: intervalText, cutoverSteps: cutoverSteps, winAgent: winAgent, pauseHoldWanted: pauseHoldWanted, stopServices: stopServices, canPause: canPause, shutdownFirst: shutdownFirst, disconnectFirst: disconnectFirst, sourceAfter: sourceAfter, sourceChoices: sourceChoices, disconnectHint: disconnectHint, preflight: preflight, filterItems: filterItems, matchesQuery: matchesQuery, causeOf: causeOf, searchWords: searchWords,
    lastPass: lastPass, verifyOf: verifyOf, lastOkCopy: lastOkCopy, forecastKeys: forecastKeys, compareNames: compareNames, isManualDest: isManualDest,
    hasAgent: hasAgent, canRemoveAgent: canRemoveAgent, cleanupRows: cleanupRows, planned: planned, leftToDo: leftToDo
  };
})(typeof window !== 'undefined' ? window : globalThis);
