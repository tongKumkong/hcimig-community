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
    return { reads: 'cut.fc.' + fc.reads, time: !(fc.seconds > 0) ? 'cut.fc.noTime' : fc.up_seconds > 0 ? 'cut.fc.timeUp' : 'cut.fc.time', long: !!(fc.over_target && fc.seconds > 0) };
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
  // aPC: the agent inside a Windows that is no server (manager, away.go).
  function aPC(n) { return winAgent(n) && !/Server/.test(n.machine.os || ''); }
  // peopleOn: who works on a source now ({ people, active_at }), where that
  // matters for its cutover: a PC, several people, or somebody who did
  // something within the hour. An administrator's old session on a server does
  // not.
  function peopleOn(n) {
    var p = n && n.online !== false && n.signed_in;
    if (!p || !p.people) return null;
    return aPC(n) || p.people > 1 || (p.active_at && Date.now() - ms(p.active_at) < 3600000) ? p : null;
  }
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
    // Nor is it for a copy that waits for its PC (retry_why away).
    if (status !== 'done' && status !== 'handover-failed' && !(j.state === 'failed' && (j.source_hold || j.hook_hold || j.start_refused || wentBack(j) || (j.retry_why === 'away' && !isZeroTime(j.retry_at))))) {
      if (src && !src.online) status = 'src-offline';
      else if (rcv && !rcv.online && !st.busy) status = 'rcv-offline';
    }
    var auto = { 'vm-starting': 1, 'scheduled-first': 1, 'queued': 1, 'copying': 1, 'copying-first': 1, 'cutting-over': 1 };
    turn = status === 'done' ? 'done' : auto[status] ? 'auto' : 'you';
    // Nothing is asked of the person for a machine whose cutover has a
    // time, or for a copy the manager tries again by itself.
    var planAt = status === 'synced' ? planned(j) : 0;
    var retrying = status === 'failed' && !!j.retry_at && !isZeroTime(j.retry_at);
    // Nor for one whose cutover or copy was ordered and waits: it starts by itself.
    if (planAt || retrying || (status === 'synced' || status === 'ready') && (cutOrdered(j) || copyWaits(j))) turn = 'auto';
    var tone = { done: 'ok', failed: 'bad', 'handover-failed': 'bad', 'src-offline': 'bad', 'rcv-offline': 'bad', synced: 'ok', 'waiting-vm': 'warn',
      'create-vm': 'info', ready: 'info', unknown: 'warn' }[status] || 'neutral';
    var lane = st.at >= 6 ? 5 : Math.max(1, Math.min(4, st.at));
    if (status === 'done' && j.not_adapted && j.not_adapted !== 'asked') tone = 'warn'; // on HCI, but nothing in it was adapted ("asked": left as it is by choice, no fault)
    if (retrying) tone = 'warn';
    // Cut over, and the check after it found something (job.check): a person
    // looks. The machine stays done: nothing is undone by itself.
    if (status === 'done' && j.check && j.check.state === 'look') { tone = 'warn'; turn = 'you'; }
    if (wentBack(j)) tone = 'warn';
    // A cutover that did not happen left the source off, or off the network
    // (job.source_down): nothing serves, whatever else the machine is at.
    // Going back says so in its own story.
    var quiet = status;
    if (j.source_down && !st.busy && status !== 'done' && !wentBack(j)) { status = 'src-down'; tone = 'bad'; turn = 'you'; }
    var claimed = !!(j.claimed && status !== 'done');
    if (claimed) { tone = 'bad'; turn = 'you'; }
    // The new VM itself is silent: most likely the one that claims is that VM,
    // restarted, with another address.
    var claimedSilent = claimed && !(rcv && rcv.online);
    // A pass that stands still and whose source session ended (round 11 O):
    // a problem, though the manager ends and starts the pass again itself.
    var sessionOver = !claimed && !!(j.heard && j.heard.session_over) && (j.state === 'syncing' || j.state === 'cutover');
    if (sessionOver) tone = 'bad';
    // Its planned cutover would be refused as the machine is now, and only a
    // person settles that (the manager's job.plan_held, long before its time).
    var planHeld = !!j.plan_held && tone !== 'bad' && status !== 'done';
    if (planHeld) { tone = 'bad'; turn = 'you'; planAt = 0; if (status === 'synced') status = 'plan-held'; }
    return {
      kind: 'job', id: j.id, name: j.name || '', job: j, src: src, rcv: rcv, stage: st, base: base, status: status, quiet: quiet,
      turn: turn, tone: tone, lane: lane, manual: manual, dest: destOf(S, j.destination), planAt: planAt, retrying: retrying, claimed: claimed, claimedSilent: claimedSilent, sessionOver: sessionOver, planHeld: planHeld,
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
  // runsNoNet: the new VM runs with its network cards disconnected by hcimig.
  function runsNoNet(j) { return !!(j && j.vm_cards_off && j.vm_cards_off.runs); }
  // heldSource: what a cutover that waits for a person left its source in: off,
  // off the network, off already before it, on without the services that were
  // stopped for the final copy, on with them again since, or as it was.
  function heldSource(j) {
    return j.source_off_first ? 'off' : j.source_net_off_first ? 'net-off' : j.source_was_off ? 'was-off' : j.source_services_again ? 'again' : (j.source_services_stopped || []).length ? 'services' : 'none';
  }
  // ranAgain: a cutover waits, and somebody started its source (or connected
  // it) outside hcimig since the final copy: that copy misses what it did.
  function ranAgain(j) { return j && (j.source_hold || j.hook_hold || j.start_refused) && j.source_started_outside || null; }
  // isDC: its new VM is not started from such a copy, on nobody's word.
  function isDC(j) { return ((j && j.guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller'; }); }
  // givesBack: giving such a cutover up gives something back to the source.
  function givesBack(j) { return /^(off|net-off|services)$/.test(heldSource(j)); }
  // wentBack: a person went back after this machine's cutover, and no new
  // cutover was run since (the manager's job.back with its failed step).
  function wentBack(j) { return !!(j && j.back && j.state === 'failed' && j.failed_step === 'cutover.go-back'); }
  // clockAsk: the first copy waits for a person because the clock of the VM's
  // host is wrong (the manager's job.host_clock); null: it does not.
  function clockAsk(j) {
    var h = j && j.state === 'failed' && j.failed_step === 'source.clock' ? j.host_clock : null;
    return h && !h.accepted_at ? h : null;
  }
  // keepsDC: a cutover waits for a domain controller to confirm that its
  // directory service stays stopped: on nobody's word it goes on before that.
  function keepsDC(j) { return ((j && j.source_hold || {}).services || []).some(function (n) { return /^ntds$/i.test(n); }); }
  // sourceNow: what is known of the source after a cutover that failed. A
  // reader that reports says nothing of its VM: the VM's power does.
  function sourceNow(it) {
    var j = it.job, n = it.src;
    if (j.source_back_asked || j.source_off_first || j.source_net_off_first) return 'todo.srcBack';
    return !n.online ? 'todo.srcSilent' : n.power === 'off' ? 'todo.srcOff' : 'todo.srcOn';
  }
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
    // Another machine claims to be the new VM: the job is paused until a
    // person chooses. While the first one reports, they are two: keep it, or
    // have the new VM created again. When it is silent there is nothing to
    // keep: the other is that VM with another address, or the new VM is
    // started from the boot image again, which tells hcimig the same.
    if (j.claimed && j.state !== 'done') {
      if (rcv && rcv.online) a.push({ id: 'claim-keep', label: 'act.claimKeep', primary: true });
      else {
        a.push({ id: 'claim-take', label: 'act.claimTake', primary: true });
        if (restart && !st.busy) a.push(restart);
      }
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
        // While it stands in the line behind other machines: this one first.
        a.push(j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: 'act.aheadOfLine' } : { id: 'sync', label: 'act.firstCopy', primary: true });
        break;
      case 'synced':
        a.push({ id: 'cutover', label: 'act.cutover', primary: true });
        a.push(j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: 'act.aheadOfLine' } : { id: 'sync', label: 'act.syncNow' });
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
        // Somebody put the source back to work since the final copy: whatever
        // else the cutover waits for, a new final copy comes first. It cannot
        // reach a new VM that was switched to its own disk already: that
        // cutover is given up before it.
        if (ranAgain(j)) {
          var direct = !!(rcv && rcv.online && j.source_hold && /^(address|adapt)$/.test(j.source_hold.why));
          if (direct) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          if (!direct || givesBack(j)) a.push({ id: 'stop', label: 'act.giveUpHeld', primary: !direct, danger: true });
          if (isDC(j)) break;
          a.push(runsNoNet(j) ? { id: 'connect-cards', label: 'hold.connect' } : { id: 'boot', label: j.hook_hold ? 'hookhold.ask' : 'hold.start' });
          if (j.hook_hold) a.push({ id: 'boot-without-hook', label: 'hookhold.start' });
          break;
        }
        // The cutover held the new VM back: the source was not confirmed
        // off. Start it on a person's word, or tell the source again.
        // The cutover hook before the start did not agree: ask it again,
        // or start on a person's word.
        if (j.hook_hold) {
          a.push({ id: 'boot', label: 'hookhold.ask', primary: true });
          a.push({ id: 'boot-without-hook', label: 'hookhold.start' });
          a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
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
          // off while the cutover waits, and comes back only then; so do the
          // services stopped on it.
          if (givesBack(j)) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
          break;
        }
        // It waits before the switch, too: the copied system may not start
        // on the new VM (adaptcheck.go). Cured on the source and cut over
        // again, or started on a person's own word.
        if (j.source_hold && j.source_hold.why === 'adapt') {
          if (rcv && rcv.online) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          a.push({ id: 'boot', label: 'adapt.start', primary: !(rcv && rcv.online) });
          if (givesBack(j)) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
          break;
        }
        // It can run without its network meanwhile (hold.cards_off), and
        // gets it when the source is off, or on a person's word.
        if (j.source_hold) {
          a.push(runsNoNet(j) ? { id: 'connect-cards', label: 'hold.connect', primary: true } : { id: 'boot', label: 'hold.start', primary: j.source_hold.why !== 'services' || !keepsDC(j) });
          if (j.source_hold.again && !j.source_hold.too_late && src && src.online) a.push({ id: 'source-off', label: 'hold.again' });
          if (j.source_hold.cards_off && !runsNoNet(j) && !j.source_hold.too_late) a.push({ id: 'hold-cards-off', label: 'addr.cardsOff' });
          a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
          break;
        }
        // The platform did not start it (startlook.go). Given up, its source
        // is put back.
        if (j.start_refused) {
          a.push({ id: 'boot', label: 'hold.start', primary: true });
          a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
          break;
        }
        // The first copy did not begin under a wrong clock: look again, or
        // copy on a person's word.
        if (clockAsk(j)) {
          a.push({ id: 'sync', label: 'act.retry', primary: true });
          a.push({ id: 'accept-clock', label: 'clock.anyway' });
          break;
        }
        // A creation that failed half way: what it may have left is
        // cleared first (the manager refuses a second VM next to it).
        if (!j.vm && j.half_made_vm) a.push({ id: 'remove-half-made', label: 'act.halfRemove', primary: true });
        else if (!j.vm) a.push({ id: 'provision', label: 'act.provisionRetry', primary: true });
        else if (!j.receiver) { if (restart) a.push(Object.assign({ primary: true }, restart)); picker(); }
        // A cutover its application group gave up: the new VM was put
        // back to wait for copies, so it is cut over again, not started.
        else if (lp && lp.final && lp.ok && lp.finalized && !lp.given_up) {
          // Cutting over again brings over what the source wrote since that
          // copy: first, where the services stopped for it run again.
          var live = rcv && rcv.online, first = live && !!j.source_services_again;
          if (first) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          a.push({ id: 'boot', label: 'act.boot', primary: !first });
          if (live && !first) a.push({ id: 'cutover', label: 'act.cutoverAgain' });
          else if (!live && restart) a.push({ id: 'reimage', label: 'back.prepare' });
        }
        else if (lp && lp.final) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
        else {
          a.push(j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: 'act.aheadOfLine' } : { id: 'sync', label: 'act.retry', primary: true });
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
    // Nothing runs yet, and it starts by itself: a cutover that was ordered and
    // waits, a copy that waits. The manager's stop takes either back.
    else if ((j.state === 'ready' || j.state === 'synced' || j.state === 'failed') && (cutOrdered(j) || copyWaits(j)) && !a.some(function (x) { return x.id === 'stop'; }))
      a.push({ id: 'stop', waits: true, label: cutOrdered(j) ? 'act.stopCut' : 'act.stopWait', danger: true });
    // A lost connection is retried by the manager; the operator may stop that.
    if (j.state === 'failed' && j.retry_at && !isZeroTime(j.retry_at)) {
      var at = a.length && a[0].primary ? 1 : 0;
      a.splice(at, 0, { id: 'stop-retry', label: 'act.stopRetry' });
    }
    // A time for the cutover can be chosen once a first copy has ended well,
    // and changed or dropped until the cutover starts.
    if ((j.state === 'synced' || j.state === 'syncing' || (j.state === 'failed' && st.okPass && !(lp && lp.final && lp.ok && lp.finalized))) && !j.then_cutover) a.push({ id: 'plan', label: planned(j) && !cutOrdered(j) ? 'act.replan' : 'act.plan' });
    if (planned(j) && !cutOrdered(j) && j.state !== 'done' && j.state !== 'cutover') a.push({ id: 'unplan', label: 'act.unplan' });
    // No schedule once the final copy is in and adapted: another copy would
    // write over the adapted disk.
    if (j.state !== 'done' && !(lp && lp.final && lp.ok && lp.finalized)) a.push({ id: 'interval', label: 'act.schedule' });
    // Cut over, but SCP refused the hand-over: asking again is the next
    // step, and while the new VM waits for it, starting it without.
    // Started with its network cards disconnected, on a person's word.
    if (j.state === 'done' && runsNoNet(j)) a.push({ id: 'connect-cards', label: 'hold.connect', primary: true });
    if (j.state === 'done' && j.scp && j.scp.state === 'failed') {
      a.push({ id: 'handover', label: 'ho.again', primary: !!j.scp.pending });
      if (j.scp.pending) a.push({ id: 'start-anyway', label: 'ho.anyway' });
      // A source that works on has gone past the final copy: the way that
      // loses nothing. (The panel offers it where something is given back.)
      if (j.scp.pending && !givesBack(j)) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
    }
    if (!st.busy) a.push({ id: 'delete', label: j.state === 'done' ? 'act.removeDone' : 'act.remove', danger: j.state !== 'done' });
    // First what keeps its planned cutover from starting; the plan stays.
    if (j.plan_held) {
      a.forEach(function (x) { x.primary = false; });
      a.unshift({ id: 'plan-settle', label: 'act.planSettle', primary: true });
    }
    return a;
  }

  // planned: the time a person chose for the cutover (ms), or 0.
  function planned(j) { return j && j.cutover_plan && !isZeroTime(j.cutover_plan) ? ms(j.cutover_plan) : 0; }
  // cutOrdered: since when a cutover that was ordered for now waits before its
  // first step (ms), or 0. (cutover_plan is the same time then.)
  function cutOrdered(j) { return j && j.cutover_ordered && !isZeroTime(j.cutover_ordered) ? ms(j.cutover_ordered) : 0; }
  // copyWaits: a copy was ordered and has not begun: in a line, or for its source, collector or reader.
  function copyWaits(j) { return ['queued_at', 'source_wait', 'collector_wait', 'reader_wait'].some(function (k) { return j[k] && !isZeroTime(j[k]); }); }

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

  var ATTN = { 'src-down': 0, failed: 0, 'src-offline': 0, 'rcv-offline': 0, 'plan-held': 1, 'src-offline-idle': 1, synced: 2, 'waiting-vm': 3, ready: 4, 'create-vm': 5, setup: 6 };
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
  // Copy speed, from successive progress reports. The time left is the
  // manager's (left_s of the job and of its row).
  function Rates() { this.m = {}; }
  Rates.prototype.update = function (id, p, now) {
    if (!p || !p.total_size) { delete this.m[id]; return; }
    var r = this.m[id];
    if (!r || p.total_done < r.lastDone || p.total_size !== r.size) {
      r = this.m[id] = { size: p.total_size, samples: [], lastDone: p.total_done };
    }
    var s = r.samples;
    if (!s.length || s[s.length - 1].d !== p.total_done) s.push({ t: now, d: p.total_done });
    while (s.length > 2 && now - s[0].t > 120000) s.shift();
    r.lastDone = p.total_done;
  };
  Rates.prototype.forget = function (keep) {
    var m = this.m;
    Object.keys(m).forEach(function (k) { if (!keep[k]) delete m[k]; });
  };
  // eta: pct (0..100), bps (bytes compared per second, 0 if unknown),
  // left (seconds, or null when unknown or stalled), stalled.
  Rates.prototype.eta = function (id, p, now, leftS) {
    if (!p || !p.total_size) return { pct: 0, bps: 0, left: null, stalled: false };
    var pct = Math.max(0, Math.min(100, p.total_done * 100 / p.total_size));
    var r = this.m[id], bps = 0, stalled = false;
    if (r && r.samples.length >= 2) {
      var a = r.samples[0], b = r.samples[r.samples.length - 1], dt = (b.t - a.t) / 1000;
      if (dt >= 3 && b.d > a.d) bps = (b.d - a.d) / dt;
      stalled = now - b.t > 60000;
    }
    return { pct: pct, bps: bps, left: leftS > 0 && !stalled ? leftS : null, stalled: stalled };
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
  // SAID: the manager's own sentences that a person acts on, by their keys (ms.*), in the order in
  // which they are looked for. The English text of one in i18n.js is the sentence as the Go code writes
  // it, and it is recognised by that: only a whole sentence counts, so nothing of it is lost (a part
  // named _x is a word that Thai does not need). One with a second text is a long sentence that begins
  // like it: its text here is a short one, and the rest is on the machine's page. One that starts with a
  // pattern has the console's own words. What is not here is shown as the manager wrote it. A sentence
  // that changes in the Go code changes in i18n.js (a page test compares them).
  var SAID = [
    'dTry', 'dGaveUp', 'dKept', 'wWindow', 'st.none', 'st.synced', 'st.syncing', 'st.cutover', 'st.new',
    'st.provisioned', 'st.ready', 'st.failed', 'st.done', 'st.off', 'st.netOff', 'at.start', 'at.startImage',
    'at.restartImage', 'at.startNoNet', 'at.connect', 'at.switch', 'at.off', 'at.staysOff', 'at.ask',
    'at.create', 'at.scp', 'at.hook', 'at.source', 'busy', 'over', 'noCopyNow', 'noCutNow', 'noVMNow',
    'noCopyRuns', 'copyRuns', 'cutCopyRuns', 'cutOnWay', 'noNewVM', 'noNewVMCopy', 'rcvOff', 'rcvOffHeld',
    'rcvOffGivenUp', 'adapting', 'claimTwo', 'claimSilent', 'claimOther', 'claimNoKeep', 'claimNone',
    'unrZeros', 'unrPlaces', 'unrWhole', 'unrFinal', 'scpNo', 'testVM', 'planPast', 'planFar', 'srcOff',
    'srcOffDo', 'rdOwn', 'rdHost', 'rdAgain', 'rdRest', 'rdSignin', 'rdGone', 'soNone', 'soAddr', 'soAdapt',
    'soSvc', 'soCannot', 'guRuns', 'guRunsScp', 'guDone', 'guUnsure', 'startUnknown', 'manualStart',
    'startCannot', 'startAfter', 'startFail', 'noNetCannot', 'noNetFail', 'ccNone', 'ccWhen', 'ccDest',
    'ccFail', 'ccSrc', 'sbBack', 'sbGivenUp', 'sbGivenUpDisk', 'sbNoAddr', 'sbDc', 'sbRan', 'sbSvcRan',
    'bcOver', 'bcWhen', 'bcNothing', 'bcNotFinal', 'adNone', 'adNotFinal', 'adRcv', 'adLooking', 'adCannot',
    'rlUnsure', 'rlDc', 'rlRan', 'rlOn', 'rlNoFinal', 'howOnBy', 'howOn', 'howNetBy', 'howNet', 'ranSince',
    'ranSeen', 'onFor', 'onWrites', 'onNet', 'nowOn', 'nowUnsure', 'scpNone', 'scpNotCut', 'scpOnlyFailed',
    'scpDest', 'scpSignin', 'gbNone', 'gbSrcRemoved', 'gbVMGone', 'gbOff', 'gbOther', 'wCopy', 'wCopying',
    'wNotReady', 'wRcvOff', 'wLate', 'wLateWaited', 'wAgain', 'wBusy', 'wEnding', 'wNetBack', 'wSrcBack',
    'wUpdate', 'wDisks', 'wDisksLeft', 'wDisksBad', 'wNotNow', 'wNotNowThen', 'wWave', 'wWaveOther',
    ['dDc', 'this machine is a domain controller, and as set up its source keeps running'],
    ['dLive', 'the last copy of this machine ('], ['dMoment', 'this machine is read while it runs, and '],
    ['dMomentFinal', 'the final copy of {at} is not of one point in time: '],
    ['dPause', 'this machine\'s writes are to be paused for its final copy'],
    ['dStay', '{disks}: this machine uses them, and they cannot be copied the way it is read. '], 'dUnread',
    'dLong', 'gPart', 'gActive', 'gNotReady', 'gWait', 'gPaused', 'gStopping', 'gNoCopy', 'gFailed', 'gTest',
    'gAllDone', 'gNone', 'gGoesOn', 'gNoRetry', 'gNoneFailed', 'gNoneBehind', 'gNoLeave', 'gNoTry', 'gNoCut',
    'gTooLate', 'gStartFail', 'gWentBack', 'gByItself', 'whenOff', 'whenSvc', 'gRuns', 'hCopyTries', 'hCopy',
    'hLog', 'hLate', 'hNotUp', 'hRan', 'hSrc', 'hNoNet', 'hSvc', 'hTooLate', 'hBack', 'hStart', 'wtTurn',
    'wtTurnAfter', 'wtTurnAt', 'wtYield', 'wtMake', 'wtMakeSilent', 'wtColl', 'wtCollDo', 'wdUpdated',
    'wdRemoved', 'wtCollNew', 'wtHost', 'wtWave', 'wtPc', 'wtPcLine', 'wtAgent', 'wtFor', 'thFree', 'thAfter',
    'thDoes', 'thOn', 'wBusySaid', [/^cluster (\S+)$/, 'qw.cluster', 'name'],
    [/^the site of (\S+)$/, 'qw.site', 'name'], [/^this manager \(all copies together\)$/, 'qw.all'], 'gtSame',
    'dLost', 'dStill', 'dKilled', 'dSrcOff', 'dRdOff', 'dPcOff', 'dNoWord', 'dRdNew', 'dRdNew2', 'dRdNone',
    'dMgr', 'dMgrFinal', 'dMgrOn', 'dNoFirst', 'dNoWait', 'dNoColl', 'dNoRd', 'dRdLate', 'agCopy', 'agCut',
    'wtRd', 'wtRdRest', 'agLink', 'agHeld', 'agGone', 'agSpace', 'agScp', 'agRecord', 'agMoved',
    ['lgOffSet', 'changed-block tracking is switched off in Settings'],
    ['lgOffSet2', 'changed-block tracking is switched off in hcimig\'s settings'],
    ['lgOffRec', 'the source\'s record of what changed is switched off for this kind of source (Settings) or this machine'],
    ['lgPdOff', 'tracking changes through a protection domain is switched off for this machine'],
    ['lgPdIn', 'the VM is already in protection domain "{name}", and with the setting "auto"'],
    ['lgPdNot', 'the VM is in protection domain "{name}", which hcimig does not use ({why}): every copy'],
    ['lgNoPd', 'Prism Element reports changed regions only between protection-domain snapshots'],
    ['lgKind', 'this kind of source keeps no record of what was written between copies'],
    ['lgMissed', 'the change record of {_how} missed {n} block(s) on {date}: repaired'],
    ['lgDoubt', 'the source platform\'s record of writes is not trusted ('],
    ['lgDead', 'the source platform does not answer what was written since a copy ('],
    ['lgNoRec', 'the last copy left no record of what was written that the next one can use ('],
    ['lgHvVer', 'this VM\'s configuration version is {v}: every copy compares the whole disk'],
    ['lgHvNoVer', 'Hyper-V did not report this VM\'s configuration version'],
    ['lgHvChk', 'checkpoints are turned off for this VM'],
    ['lgScpOff', 'changed-block tracking is off for this VM on the platform'], 'dnBoots', 'dnBoots0',
    'dnVirtio', 'dnIde', 'dnHidden', 'dnHciLinux', 'dnHciLinuxDo', 'dnHciIde', 'dnHciIde2', 'dnSlow',
    'dnHciVblk', 'dnHciVblk2', 'dnNetSched', 'dnNetSet', 'dnNetBad', 'dnNetMute', 'dnNetDhcp', 'dnNetNot',
    'dnNetNotDo', 'dnNetOff', 'dnOld', 'dnOldSched', 'dnOldNow', 'dnOldMute', 'dnOldFail', 'dnOldHand',
    'dnOldNet', 'dnTools', 'dnToolsNot', 'dnToolsNo', 'dnToolsNoDo', 'dnToolsSeen', 'dnToolsRe', 'dnToolsMute',
    'dnToolsMuteDo', 'dnToolsLast', 'dnToolsCon', 'dnToolsGone', 'dnToolsEnd', 'dnToolsEndW', 'dnToolsTry',
    'dnToolsFail', 'dnToolsFailDo', 'dnToolsRun', 'dnNoNet', 'dnNoteAge', 'dnNoteAge2', 'dnHandOff',
    'dnHandDisk', 'dnHandDisk2', 'dnHandIde', 'dnHandIde2', 'dnHandNic', 'ckOrder', 'ckOrderScp', 'ckOrder2',
    'ckManual', 'ckLeftOff', 'ckNotStarted', 'ckRuns', 'ckRunsScp', 'ckScpNot', 'ckScpLook', 'ckOff', 'ckOffDo',
    'ckGone', 'ckNoWord', 'ckWait3', 'ckWait2a', 'ckWait2b', 'ckWait2c', 'ckWait1a', 'ckWait1b', 'ckWait1c',
    'ckCannot', 'ckUpTools', 'ckUpSelf', 'ckUpNet', 'ckUp', 'ckLooksNow', 'ckPart', 'ckParts', 'ckSvc',
    'ckSvcDo', 'ckRefDo', 'ckRefSeen', 'ckMute', 'ckMuteDo', 'ckMuteSeen', 'ckSvcSeen', 'ckMuteLease',
    'ckMuteLease2', 'ckMuteBoth', 'ckMuteBoth2', 'ckMuteNew', 'ckMuteNew2', 'ckCardsAt', 'ckCardsMute',
    'ckCardsYet', 'ckCardsDhcp', 'ckCardsNot', 'ckCardsLog', 'ckCardsOff', 'ckCardsOwn', 'ckCardsOwn2',
    'ckCardsPlat', 'ckCardsSet', 'ckCardsBut', 'ckCardsButDo', 'ckCardsMiss', 'ckCardsMissDo', 'ckCardsSome',
    'ckCardsSomeDo', 'ckCardsSaid', 'ckCardsWere', 'ckCardsHas', 'ckIpLease', 'ckIpNone', 'ckIpAll', 'ckIpAll2',
    'ckIpMiss', 'ckIpMiss2', 'ckIpMissDo', 'ckDisksHid', 'ckDisksHidDo', 'ckDisksOn', 'ckDisksOn2',
    'ckDisksOff', 'ckDisksOffDo', 'ckDisksNo', 'ckAddrOff', 'ckAddrOffDo', 'ckAddrLate', 'ckAddrLateDo',
    'ckAddrAny', 'ckAddrAnyDo', 'ckUnfit', 'ckUnfitDo', 'ckLease', 'ckLeaseDo', 'ckLeaseOr', 'ckSrcOff',
    'ckSrcNet', 'ckSrcNoOff', 'ckSrcNoNet', 'ckSrcMute', 'ckSrcDo', 'ckSrcDo2', 'ckSvcSame', 'ckSvcBoth',
    'ckSvcBothDo', 'ckSvcBothDo2', 'ckSvcNo', 'ckSvcNoDo', 'ckHook', 'ckHookDo', 'ckPorts', 'ckAcc1', 'ckAccN',
    'ckRef1', 'ckSrvNo', 'ckNoAns', 'ckAsked', 'ckEvery', 'ckThereToo', 'ckPartly', 'ckNotYetOn', 'ckAgain',
    'ckOnNet', 'ckNoYet', 'ckNext', 'ckNotLook', 'ckLookOff', 'ckLookOffS', 'ckNoAddr', 'ckLeaseNew',
    'ckSrcThere', 'ckLookAt', 'ckFromCopy', 'ckAskedRuns', 'ckOrder0', 'ckLive', 'ckLive2', 'ckLiveDo',
    'ckMoment', 'ckMomentDo', 'ckLastFiles', 'ckLastFilesDo', 'wbTail', 'wbTail2', 'wbVm', 'wbVmImg',
    'wbVmHand', 'wbVmNone', 'wbAgain', 'wbAgain2', 'wbOnly', 'bsAsked', 'bsAskedNet', 'bsAsked2', 'bsOn',
    'bsNet', 'bsApp', 'bsAppIp', 'bsRan', 'bsRanBack', 'bsRuns', 'bsNetWas', 'bsNetWasBack', 'bsNoNet',
    'bsNoNetDo', 'bsNoOn', 'bsNoOnDo', 'bsAgain', 'bsNot', 'bsNotDo', 'bsInside', 'bsInsideDo', 'bsWait',
    'bsWaitNet', 'bsNoWay', 'bsNoWayNet', 'bsNoWayNetDo', 'bsNoRec2', 'bsWaitDo', 'bsWaitNetDo', 'bsNoRec',
    'bsInNet', 'bsInNetDo', 'bsNothing', 'bsAgentGone', 'bsWasOff', 'bsWasOffDo', 'bsImage', 'bsImageDo',
    'bsFile', 'bsGone', 'bsAgent', 'bsAgentOn', 'wbTrust', 'wbTrustIf', 'bsMayOff', 'bsMayNet', 'bsMayWait', 'bsMayOff2',
    'bsMayNet2', 'bsMayOff3', 'bsMayNet3', 'bsMayDo', 'bsUpSince', 'bsUp', 'bsUpNet', 'bsIsOff', 'bsIsOffDo',
    'bsIsNet', 'oiNot', 'oiUsed', 'oiFresh', 'oiOld', 'oiStill', 'oiStill2', 'oiStill3', 'oiMoved', 'oiMovedDo',
    'oiOther', 'oiOwn', 'oiOlder', 'oiOlderDo', 'oiBusy', 'oiBusy2', 'oiData', 'oiData2', 'oiData3', 'oiSmall',
    'otMute', 'otMute2', 'otMuteDo', 'otNetDo', 'otOwn', 'otEdited', 'otVmware', 'otInUse', 'otLeft',
    'otRestarted', 'otFolder', 'otLocked', 'otTime', 'otNo', 'otNo0', 'otSvc', 'otDo', 'crNot', 'crNoBoot',
    'crYou', 'crWait', 'pfNone', 'pfStay', 'pfStay2', 'pfStay3', 'pfStay4', 'pfStay5', 'pfSet1', 'pfSet2',
    'pfSet3', 'isWin', 'isWin2', 'isTwice', 'isTwice2', 'isWin3', 'isOut', 'isNone', 'isRole', 'isSome',
    'isSome2', 'pfHand', 'pfHand2', 'pfHand3', 'enLock', 'enLock2', 'enOpen', 'enOpen2', 'enTpm', 'enBl',
    'enBlSys', 'enBlKey', 'enBlHave', 'enBlSusp', 'enBlIs', 'enBlAgent', 'enLuksTpm', 'enLuksTpm2', 'enLuks',
    'enAsIs', 'enRoot', 'enRoot2', 'pfBoot', 'pfNoBoot', 'pfSize0', 'pfSect', 'pfSectW', 'pfSectW2', 'pfSectDo',
    'pfSectL', 'pfSectL2', 'pfNoNic', 'pfUefi', 'pfUefi2', 'pfOneCpu', 'pfOther', 'pfOther2', 'pfOther3',
    'pfOther4', 'pfOther5', 'pfWin', 'pfWinOld', 'pfWinOld2', 'pfWin2', 'pfWin3', 'pfXen', 'pfXen2', 'pfOff',
    'pfOff2', 'pfOff3', 'pfOff4', 'pfProg', 'pfProg2', 'pfProg3', 'roDc', 'roDc2', 'roDc3', 'roDc4', 'roGuide',
    'roMem', 'roRuns', 'roHasRole', 'roSet', 'roHas', 'roSet2', 'roSet3', 'roDb', 'roDbFix', 'roDbAfter',
    'roDbAfter2', 'roWrStop', 'roWrOff', 'roWrWill', 'roWrDid', 'roWrNone', 'roWrFail', 'roWrOut', 'roClean1',
    'roCleanP', 'roAvoid', 'roAvoidP', 'roSelf1', 'roSelf0', 'roNoSrc', 'roDhcp', 'roCa', 'roNum', 'roWhoDfs',
    'roWhoWins', 'roWhoLds', 'roWhoEtcd', 'roEvUnit', 'roWho', 'roNum2', 'roDfsr', 'roEtcd', 'roEtcd2',
    'roEtcd3', 'roEtcd4', 'roClus', 'roLicN', 'roLic', 'roLic2', 'roLic3', 'roPg', 'roPg2', 'roPg3', 'roPg4',
    'roSap', 'roSap2', 'roSap3', 'roSap4', 'roMem2', 'roMem3', 'roFiles', 'roFiles2', 'roFiles3', 'roFiles3P',
    'roFiles4', 'gnCpu', 'gnCpu2', 'gnCpu2b', 'gnCpuNeed', 'gnCpu3', 'gnFilter', 'gnFilter2', 'gnFilter3',
    'gnRoom', 'gnRoom2', 'gnRoom3', 'gnOra', 'gnOra2', 'gnOra3', 'gnOra4', 'gnVbs', 'gnVbs2', 'gnHib', 'gnHib2',
    'gnHib3', 'gnWf', 'gnWfU', 'gnWfE', 'gnWfF', 'gnWf2', 'gnWf3', 'gnAct', 'gnActO', 'gnActR', 'gnAct2',
    'gnAct3', 'gnGuard', 'gnGuard2', 'gnGuard3', 'ntMount', 'ntDrives', 'ntOpen', 'ntOpen2', 'ntSoft',
    'ntSoft2', 'ntRoom', 'ntRoom2', 'ntClusFs', 'ntClus', 'ntClusW', 'ntPiece', 'nvEnc', 'nvTpl', 'nvFilter',
    'nvFilter2', 'nvFilter3', 'nvFilter4', 'nvStand', 'nvStand2', 'nvSnap', 'nvClone', 'nvNo', 'nvLow',
    'nvLow2', 'nhSecure', 'nhSecure2', 'nhMem', 'nhClus', 'nhClus2', 'nhClus3', 'nhAuto', 'nhAuto2',
    'nhRestart', 'nhRepl', 'nhChk', 'nhSkip', 'nhShared', 'nhNoFile', 'nhNoOpen', 'nhFc', 'nhFc2', 'nhNone',
    'nhDyn', 'nhDyn2', 'nhDynOff', 'nhDynOff2', 'nhDynOff3', 'nhDynOff4', 'npSkip', 'npPol', 'npPol2', 'npPol3',
    'npPol4', 'npSched', 'npSched1', 'npBack', 'npLeave', 'ckFound', 'ckFound2', 'ckRunAgain', 'ckNoVer',
    'ckNoVerDo', 'ckUntested', 'ckUntested2', 'ckUntestedW', 'ckProbably', 'ckIfFails', 'ckNoAnswer',
    'ckNeedSign', 'ckNeedDs', 'ckNeedAll', 'ckOnlyDeep', 'ckOnlyDeep2', 'ckOnlyDeep3', 'ckNotTried', 'ckAs',
    'ckVMs', 'ckAtProm', 'ckAddr', 'ckCert', 'ckUser', 'ckFree', 'ckFreeDo', 'ckFreeIs', 'ckFreeSnap',
    'ckNoPick', 'ckRoleVM', 'ckSeesNo', 'ckSeesNoDo', 'ckTop', 'ckObj', 'ckMissing', 'ckMissing2', 'ckGranted',
    'ckRole', 'ckNoAsk', 'ckNoRead', 'ckNoNfc', 'ckNoSnap', 'ckNoCbt', 'ckNoShut', 'ckNoNet', 'ckNoColl',
    'ckNoLoc', 'ckRoleDs', 'ckDs', 'ckLow', 'ckLow2', 'ckLow3', 'ckDsOff', 'ckDsOffDo', 'ckDsNone', 'ckNoFile',
    'ckNoFileDo', 'ckDesc', 'ckDescDo', 'ckNoHost', 'ckNoNeed', 'ckSnapDo', 'ckNoTake', 'ckNoTakeDo',
    'ckConsol', 'ckDelSnap', 'ckStayed', 'ckTaken', 'ckNfcDo', 'ckNfcNo', 'ckNfcNo2', 'ckFrom', 'ckMgr',
    'ckColl', 'ckPort', 'ckPort2', 'ckPort3', 'ckOld', 'ckOldSome', 'ckOldHttps', 'ckOldNone', 'ckOldNot',
    'ckOldDo', 'ckOldDo2', 'ckCollNo', 'ckCollDo', 'ckCollOk', 'ckCollOff', 'ckCollOffDo', 'ckLastAsked',
    'ckHostOff', 'ckHostNo', 'ckHostDo', 'ckHostDo2', 'ckHostAsk', 'ckHostOld', 'ckHostOldDo', 'ckNoSend',
    'ckPin', 'ckPinDo', 'ckPinNo', 'ckPinNoDo', 'ckPinSeen', 'ckNoPw', 'ckNoConn', 'ckNoPwDo', 'ckNoMake',
    'ckHciUser', 'ckNoMakeD', 'ckNoHci', 'ckNoHciDo', 'ckNoStore', 'ckNoStoreDo', 'ckNoDs', 'ckNameDs',
    'ckPickDs', 'ckDsAll', 'ckDsState', 'ckDsStateDo', 'ckDsFull', 'ckDsFullDo', 'ckNoPol', 'ckNoPolDo',
    'ckPolErr', 'ckPolNone', 'ckCpuNo', 'ckCpuIs', 'ckCpuIs2', 'ckCpuDo', 'ckCpuDo2', 'ckCpuDeep',
    'ckCpuDeepDo', 'ckCpuOld', 'ckCpuOldDo', 'ckCpuOldDo2', 'ckNoCard', 'ckNetDo', 'ckSwDo', 'ckEdgeDo',
    'ckNoNetAt', 'ckNoImg', 'ckNoImgDo', 'ckImgDo', 'ckNoMac', 'ckNoMacDo', 'ckNoEdit', 'ckNoEditDo',
    'ckTestVM', 'ckStartNo', 'ckStartNo2', 'ckImgNo', 'ckImgNoDo', 'ckImgPut', 'ckImgUp', 'ckImgThere',
    'ckImgNow', 'ckScpNo', 'ckScpNo2', 'ckScpSign', 'ckScpDs', 'ckScpNet', 'ckScpImg', 'ckScpRoom',
    'ckScpRoomIs', 'ckScpMem', 'ckScpCpu', 'ckScpPol', 'ckScpImgN', 'ckScpSays', 'ckScpSays2', 'ckScpTest',
    'ckScpNoDs', 'ckScpDsNo', 'ckScpAsan', 'ckScpNetNo', 'ckScpNetNo2', 'ckScpNetNo3', 'ckScpPolNo',
    'ckScpPolNo2', 'ckScpImgNo', 'ckScpKeys', 'ckScpLive', 'ckScpLiveNo', 'ckScpLiveOk', 'ckScpLiveOk2',
    'ckScpOld', 'ckScpOld2', 'ckScpNoWay', 'ckScpNoWay2', 'ckScpNoSay', 'ckNxNo', 'ckNxAddr', 'ckNxPe',
    'ckNxPeIs', 'ckNxPeDo', 'ckNxAhv', 'ckNxEsx', 'ckNxEsxIs', 'ckNxHyp', 'ckNxPick', 'ckNxRole', 'ckNxCopy',
    'ckNxAdmin', 'ckNxSlow', 'ckNxNoIp', 'ckNxIp', 'ckNxPort', 'ckNxPorts', 'ckNxOwn', 'ckNxOwnDo', 'ckNxCvm',
    'ckNxCvm2', 'ckNxCvm3', 'ckNxDl', 'ckNxV3', 'ckNxV3Odd', 'ckNxV3Do', 'ckNxNoColl', 'ckNxNoCollDo',
    'ckNxKept', 'ckNxKept2', 'ckHvAdmin', 'ckHvPs', 'ckHvPsDo', 'ckHvList', 'ckHvMod', 'ckHvRight',
    'ckHvRightDo', 'ckHvPick', 'ckHvPickDo', 'ckHvChk', 'ckHvChkDo', 'ckHvRoom', 'ckHvOldRp', 'ckHvLeft',
    'ckHvMaybe', 'ckHvMaybeDo', 'ckHvNoAsk', [/^the VM (\S+)$/, 'check.on.vm', 'vm'],
    [/^the datastore (\S+)$/, 'check.on.ds', 'ds'],
    [/^(?:Sign in to Prism|Sign in to SCP|Sign in and read the resource pools and tenants)$/, 'chk.signin'],
    [/^Windows version$/, 'chk.version'], [/^List the VMs \(v2\.0\)$/, 'chk.list-vms'],
    [/^The server shows the certificate pinned when it was added$/, 'chk.certificate'], 'cnNotDest',
    'cnBothKeys', 'cnMissing', 'cnThere', 'cnNameUsed', 'cnIsScp', 'cnSignin', 'cnNoCert', 'cnColFirst',
    'cnScpUse', 'cnScpDest', 'cnUseJobs', 'cnUseRules', 'cnUseWaves', 'cnAdded2', 'cnAdded', 'cnNotRead',
    'cnHvAgain', 'cpChanged', 'cpNow', 'siHold', 'siSoon', 'kdManaged', 'kdFilter', 'kdHostNever', 'kdHostList',
    'kdNotBuilt', 'nmName', 'nmClosed', 'nmProxy', 'nmIps',
    [/^(?:could not reach \S+: )?(?:(?:Get|Post|Put|Head|Delete) "\S+": )?dial tcp (\S+): (?:i\/o timeout|connect: (?:connection|operation) timed out)$/, 'net.silent', 'addr'],
    [/^(?:could not reach \S+: )?(?:(?:Get|Post|Put|Head|Delete) "\S+": )?dial tcp (\S+): connect: connection refused$/, 'net.refused', 'addr'],
    [/^(?:could not reach \S+: )?(?:(?:Get|Post|Put|Head|Delete) "\S+": )?dial tcp (\S+): connect: (?:no route to host|network is unreachable|host is down)$/, 'net.noWay', 'addr'],
    [/^(?:Get|Post|Put|Head|Delete) "https?:\/\/([^\/"]+)[^"]*": (?:net\/http: request canceled.*|context deadline exceeded.*)$/, 'net.slow', 'addr'],
    [/^(?:could not reach (\S+): )tls: first record does not look like a TLS handshake$/, 'net.noHttps', 'addr'],
    'cnReach', [/^.*vSphere fault InvalidLogin.*$/, 'net.wrongPw'],
    [/^(?:GET|POST) \S+: HTTP 401 .*$/, 'net.wrongPw'],
    [/^SCP refused [A-Z]+ \S+: .* \(HTTP 401, .*$/, 'net.wrongKeys'], 'siHciNo', 'siHci2fa', 'hsSilent',
    'huTry', 'huTry2', 'huSame', 'kpCut', 'kpCopy', 'kpPlan', 'kpHeld', 'kpLost', 'kpSoon', 'kpNot',
    'coUpdating', 'coSilent', 'coWhereNx', 'coWhereScp', 'coWhereVs', 'coFailedFirst', 'coHas', 'coCluster',
    'coPool', 'coHost', 'coDeploying', 'coNone', 'coUpBusy', 'coUpBusy2', 'coUpNever', 'coLate', 'coNewLate',
    'coNewGone', 'coRestart', 'coRestart2', 'coDelErr', 'coIsoErr', 'coIsoUp', 'coOldDel', 'coNewMake',
    'coNewStart', 'coUpSign', 'coUpList', 'coUpHost', 'coUpSame', 'coUpSame2', 'coUpSame3', 'coOldRuns',
    'coOldNot', 'coOldLeft', 'coOldGone', 'coOldMade', 'coOldBack', 'coOldBoot', 'hcManager', 'hcDest',
    'hcDest2', 'hcCol', 'hcRuns', 'hcState', 'hcNoCd', 'hcNoNic', 'hcNoDisk', 'hcById', 'hcIsoNow', 'hcIsoPct',
    'hcCdNow', 'hcStart', 'hcStarted', 'hcLate', 'hcIsoErr', 'hcCdErr', 'hcStartErr', 'hcBackNow', 'hcBackErr',
    'hcBackSign', 'hcBackWait', 'hcBackGone', 'hcBackOff', 'hcBackRuns', 'hcBackSame', 'hcBackDone',
    'hcRunsOwn', 'hcRunsOwn2', 'hcNotOurs', 'hcBusy', 'hcBackAlready', 'hcUnfinished',
    ['hcIn', 'reports in as a source; its disks are only read'], 'hcInAgain', 'hcOffLeft', 'hcOffNotYet',
    'hcOffBack', 'hcOffIde', 'hcOffMore', 'hcSetWait', 'hcSetAgain', 'hcKeepMac', 'hcKeepConn', 'hcWhyDone',
    'hcWhyDel', 'hcWhySrc', 'hcWhyPrep', 'hcWhyBack', 'hcBk1', 'hcBk2', 'hcBk3', 'hcBk4', 'hcBkNone',
    [/^(?:[Ii]ncorrect|[Ii]nvalid|[Ww]rong) user ?name or password.*|(?:The )?[Uu]ser ?name or password (?:is )?(?:incorrect|error|wrong|invalid).*$/, 'net.wrongPw'],
    'sxVmSnap', 'sxVmCons', 'sxHvChk', 'plNoAgentWin', 'plNoAgentLin', 'plNotRun', 'plRedHat', 'plDebian',
    'plKylin', 'plWin16', 'plWin10', 'plWin12', 'plWin08', 'plWin03', 'plNever', 'plVista', 'plXp',
    'plWhichWin', 'plWhichLin', 'plCent8', 'plCent5', 'plCent', 'plRh5', 'plRh', 'plOra', 'plSu11', 'plSu',
    'plNoOs', 'plAsIs', 'plTpl', 'plPh', 'plNoDisk', 'plNotM', 'plSevUuid', 'plSevBios', 'plSevName', 'plNoVm',
    'plOtherUuid', 'plOtherPlace', 'plTwice', 'plUnread', 'plWaveName', 'plOrder', 'plNetMap', 'plWinStart',
    'plWinEnd', 'plWinTurn', 'plGroupNo', 'plScope', 'plWaveLate', 'plWaveNew', 'plWaveNot', 'plWaveOff',
    'plDestNo', 'plNoPlan', 'plCannot', 'plWaveNew2', 'plWaveNot2', 'plDestNone', 'plNoRule', 'plManyDest2',
    'plManyHow', 'plDsAlone', 'plTenNot', 'plDestNot', 'plByList', 'plByWave', 'plByOne', 'plMoveNo',
    'plWvNote1', 'plWvNote2', 'plWvNote3', 'plRowsGone', 'plRowsBad', 'plMayNot', 'plMayNotAdd', 'plMayNotDel',
    'plFull', 'plNoKeep', 'plKind', 'plNothing', 'plNoAdd', 'plTooBig', 'plTooBig2', 'plTooBig3', 'plTooText',
    'plTooMany', 'plNoMach', 'plLong', 'plCsv', 'plZip', 'plZipNone', 'plXls', 'plNoList', 'plNoCol', 'plBook',
    'plNoName1', 'plNoName', 'plDup', 'btProg', 'btProgStop', 'btProgN', 'btNoBegin', 'btNoBegin2', 'btNotIn',
    'btStopped', 'btNone', 'btAdded', 'btNoRules', 'btNotYours', 'btNoConn', 'rdDisks', 'rdOldImage',
    'rdAgentOff', 'rdAgentRun', 'rdNo', 'rdNoKnown', 'rdOldAsk', 'rdLeftNo', 'rdLeftOld', 'rdLeftBusy',
    'sxHvMay', 'sxVmHold', 'sxVmTrack', 'ckImgRef', 'ckImgMgr', 'hlPass', 'hlShared', 'hlFc', 'hlChk', 'hlClus',
    'hlRepl', 'hlDyn', 'hlDyn2', 'trkOnly', 'trkOff', 'trkNoUse', 'trkOlder', [/^(\d+) s$/, 'dur.s', 's'],
    [/^(\d+) min(?: 0 s)?$/, 'dur.m', 'm'], [/^(\d+) h(?: 0 min)?$/, 'dur.h', 'h'],
    [/^(\d+) h (\d+) min$/, 'dur.hm', 'h', 'm'], 'minSec', 'underMin', 'noTime'
  ];
  var SAID_ROWS = null;
  // saidRows: the table made ready: {key, names, re, whole: it knows all of the sentence, as: how it begins}.
  function saidRows() {
    var en = HC.i18n.dicts.en;
    return SAID_ROWS || (SAID_ROWS = SAID.map(function (r) {
      if (typeof r !== 'string' && typeof r[0] !== 'string') return { key: r[1], names: r.slice(2), re: r[0], whole: true, as: '' };
      var whole = typeof r === 'string', key = 'ms.' + (whole ? r : r[0]), names = [];
      var p = (whole ? en[key] : r[1]).split(/\{(\w+)\}/);
      var re = p.map(function (s, i) {
        if (i % 2 === 0) return s.replace(/[.*+?^${}()|[\]\\\/]/g, '\\$&');
        names.push(s);
        // What stands in brackets or in quotes ends where they end.
        var a = p[i - 1].slice(-1), z = p[i + 1].charAt(0);
        return a === '(' && z === ')' ? '((?:[^()]|\\([^()]*\\))+?)' : a === '"' && z === '"' ? '([^"]+)' : '(.+?)';
      }).join('');
      // own: it begins with a name or a number, which is not the end of the sentence before it.
      return { key: key, names: names, re: new RegExp('^' + re + (whole ? '$' : '')), whole: whole, as: p[0].slice(0, 24), own: !p[0] && !/^wh/.test(p[1]) };
    }).concat(Object.keys(en).filter(function (k) { return /^chk\./.test(k); }).map(function (k) { // the names of the checks
      return { key: k, names: [], re: new RegExp('^' + en[k].replace(/[.*+?^${}()|[\]\\\/]/g, '\\$&') + '$'), whole: true, as: en[k].slice(0, 24) };
    })));
  }
  // torn: a part that runs over the end of its own brackets or quotes into the next sentence.
  function torn(s) {
    for (var i = 0, d = 0; i < s.length; i++) { d += s[i] === '(' ? 1 : s[i] === ')' ? -1 : 0; if (d < 0) return true; }
    return /". [A-Z]/.test(s);
  }
  // saidAs: m in the reader's words, or null. whole: only by a row that knows all of m.
  function saidAs(m, whole) {
    var rows = saidRows();
    for (var i = 0; i < rows.length; i++) {
      var r = rows[i], x, v = {};
      if (whole && !r.whole || r.as && m.lastIndexOf(r.as, 0) !== 0) continue;
      x = r.re.exec(m);
      if (!x || x.slice(1).some(torn) || r.own && /[;.] /.test(x[1])) continue;
      for (var n = 0; n < r.names.length; n++) v[r.names[n]] = managerText(x[n + 1]); // a part can be one of them itself
      return HC.t(r.key, v);
    }
    return null;
  }
  var said = {}, saidN = 0;
  function managerText(m) {
    m = String(m === undefined || m === null ? '' : m);
    var key = HC.lang() + '\n' + m;
    if (said[key] !== undefined) return said[key];
    var p = plainText(m), s = saidAs(m, false);
    if (s === null && p !== m) s = saidAs(p, false);
    if (s === null) s = HC.lang() === 'en' ? p : bySentence(p);
    if (++saidN > 3000) { said = {}; saidN = 0; }
    return (said[key] = s);
  }
  // bySentence: a text of several sentences that no row knows as a whole, sentence by sentence (the
  // longest run that a row knows first). What no row knows stays as it came.
  function bySentence(m) {
    var p = m.split(/(\. |; )/), out = '';
    for (var i = 0; i < p.length; i += 2) {
      var s = null, j = p.length - 1;
      for (; s === null && j >= i; j -= 2) {
        var one = p.slice(i, j + 1).join('').replace(/\.$/, '');
        if (one === m || !one) continue; // looked for already
        s = saidAs(one, true);
        if (s === null) s = saidAs(one.charAt(0) === one.charAt(0).toUpperCase() ? one.charAt(0).toLowerCase() + one.slice(1) : one.charAt(0).toUpperCase() + one.slice(1), true);
      }
      if (s === null) { out += p[i] + (p[i + 1] || ''); continue; }
      i = j + 2;
      out += s + (p[i + 1] === '; ' ? ' · ' : p[i + 1] ? ' ' : '');
    }
    return out;
  }
  // plainText: a manager sentence without the words it carries for the command line ("say --force …",
  // "hcimig ctl network --dns", "PUT /api/…", "(accept-live yes)"): the console has buttons for those; and
  // without the name of the part of hcimig that says it ("vmware: …").
  function plainText(m) {
    return String(m).replace(/^(?:vmware|hyperv|nutanix|scp|hci|iscsi): (?=\S)/, '').replace(/;\s*say --[a-z-]+[^;.]*/g, '').replace(/,\s*(PUT|POST|GET|DELETE) \/api\/[^,)]*/g, '').replace(/,\s*(or )?hcimig ctl [^,)]*/g, '')
      .replace(/\s*\((accept-live|accept-role|accept-stay-behind|source-after|start-held|test-start) [^)]*\)/g, '');
  }
  // (end of SAID)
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
  // The choices this source offers. The reader of a Nutanix VM says itself
  // that it can disconnect one (off_first; an earlier release cannot); a
  // machine started from the hcimig image is not running its own system, so
  // there is nothing to disconnect.
  function sourceChoices(m) {
    var c = ['keep'];
    if (m && m.platform && (m.platform !== 'nutanix' || m.off_first) && !m.boot_image) c.push('disconnect');
    c.push('shutdown');
    return c;
  }
  function disconnectHint(m) {
    var p = m && m.platform;
    return 'after.disconnectHint.' + (p === 'vmware' || p === 'hyperv' || p === 'nutanix' || p === 'scp' || p === 'windows' ? p : 'linux');
  }
  // shutdownFirst: a VMware, Hyper-V, Nutanix or SCP VM read through its platform
  // is shut down BEFORE its final copy when "shut down" is chosen, so that
  // nothing it writes is missed (manager/shutfirst.go; the job setting
  // shutdown_order=after keeps the old order). disconnectFirst: the same
  // order for "disconnect": the platform takes the cards off first, so
  // nothing reaches the VM over the network that the final copy misses.
  function offFirstPlatform(j, src) {
    var p = src ? srcPlatform(src) : '';
    return (p === 'vmware' || p === 'hyperv' || p === 'scp' || !!(src && src.machine || {}).off_first) && !hasAgent(src) && (j.params || {}).shutdown_order !== 'after';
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
  // netShut: the agent inside a Windows shuts its network before the final
  // copy, for everything but hcimig, when the machine goes off at the cutover
  // (manager/netshut.go). netShutReady: it does so if that is chosen;
  // j.net_shut is what the manager says the job's setting comes to.
  function netShutReady(j, src) {
    return !!(j && j.net_shut) && winAgent(src) && (src.knows || []).indexOf('net-shut') >= 0;
  }
  function netShut(j, src, after) {
    after = after || sourceAfter(j);
    return (after === 'shutdown' || after === 'disconnect') && netShutReady(j, src);
  }
  // stopsServices: hcimig can stop services on this source right before its
  // final copy: a Windows machine with the agent on its own system, or a
  // Linux one whose agent says it knows how (manager/svcback.go).
  function stopsServices(src) {
    var m = (src && src.machine) || {};
    return winAgent(src) || (m.platform === 'linux' && !m.boot_image && (src.knows || []).indexOf('services-back') >= 0);
  }
  // stopsLate: they are stopped when little of the final copy is left
  // (manager/winsource.go, stopsLate).
  function stopsLate(j, src) {
    var m = (src && src.machine) || {};
    return m.platform === 'linux' && !m.boot_image && (src.knows || []).indexOf('late-stop') >= 0 && !((j.one_moment || {}).disks || []).length;
  }
  // svcName: a service's own name, as "sc query" or systemctl shows it.
  function svcName(n, src) {
    return (winAgent(src) ? /^[A-Za-z0-9_.$-]{1,80}$/ : /^[A-Za-z0-9_.:@\\][A-Za-z0-9_.:@\\-]{0,199}$/).test(n);
  }
  // domainOf: the directory domain a Windows source is a member of: its
  // name, 'none', or '' where its reader cannot say (a VM read through its
  // platform, an older agent). null: not a Windows.
  function domainOf(src) {
    var m = (src && src.machine) || {};
    return /windows/i.test(m.os || (src && src.os) || '') ? m.domain || '' : null;
  }
  function stopServices(j, src) {
    if (!stopsServices(src)) return [];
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
    // A Linux machine its own agent reads: what is written meanwhile is read
    // again to one moment, or its writes pause for the last of it (for all of
    // it where they are not recorded: one_moment.disks).
    var lin = !!(src && src.machine && src.machine.platform === 'linux' && !src.machine.boot_image);
    var pauseAll = lin && ((j.one_moment || {}).disks || []).length > 0;
    var win = winAgent(src), frozen = !!j.freeze && (!src || !src.machine || !src.machine.platform || canPause(src));
    if (shutdownFirst(j, src, after)) {
      s.push('cut.shutdownFirst');
      s.push('cut.final');
      if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.outageOff');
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
    if (stopServices(j, src).length) s.push(stopsLate(j, src) ? 'cut.lateStop' : 'cut.winStop');
    s.push(frozen ? (holdPause(j, src, after) ? 'cut.freezeHold' : pauseAll ? 'cut.freezeAll' : 'cut.freeze') : netShut(j, src, after) ? 'cut.winNetShut' : win ? 'cut.winShadow' : lin ? 'cut.linuxLive' : 'cut.noFreeze');
    s.push('cut.final');
    if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
    if (agent) s.push(j.keep_agent ? 'cut.keepAgent' : 'cut.removeAgent');
    s.push(after === 'shutdown' ? 'cut.shutdown' : after === 'disconnect' ? 'cut.disconnect' : 'cut.noShutdown');
    if (manual) s.push('cut.manual');
    // With the source shut down or disconnected by hcimig, the new VM is
    // started when that is done (the two have one name and one set of addresses).
    else s.push(j.start_destination ? (after === 'shutdown' ? 'cut.startAfterOff' : after === 'disconnect' ? 'cut.startAfterNet' : 'cut.start') : 'cut.noStart');
    // What is written between the final copy and the source going off is lost,
    // unless its writes stay paused, or its network is shut, until then.
    s.push(after === 'keep' ? 'cut.outage' : holdPause(j, src, after) || netShut(j, src, after) ? 'cut.outageFinal' : 'cut.outageLost');
    return s;
  }

  // ---------------------------------------------------------------------
  // Clean up: each thing hcimig created for a finished migration and what
  // is known about it. Only what the manager recorded is claimed: a removal
  // the source confirmed, a guest clean-up finalize.sh reported, a boot
  // image the manager detached itself.
  //   agent    agentless | bootimage | unknown | kept | there | removing | removed | partial | refused | unreachable | after-off
  //   guest    agentless | bootimage | unknown | kept | removed | nothing | partial | not-run
  //   snapshots agentless (one per copy, removed after it) | there (the platform did not remove it) | vss (Windows shadow copies) | none | bootimage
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
    rows.push(j.source_left ? { id: 'snapshots', state: 'there', left: j.source_left } : { id: 'snapshots', state: agentless ? 'agentless' : plat === 'windows' ? 'vss' : 'none' });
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
    return cleanupRows(it, viaHyperv).some(function (r) { return r.id === 'bitlocker' || r.id === 'snapshots' && r.state === 'there' || r.id === 'agent' && (r.state === 'there' || r.state === 'refused' || r.state === 'partial' || r.state === 'unreachable'); });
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
  // claimAddr: the address to look for on the console of the VM that claims:
  // its own one where that is not the one it reports from (behind NAT).
  function claimAddr(cl) {
    var own = (cl && cl.ips) || [], from = (cl && cl.from) || '?';
    return !own.length || own.indexOf(from) >= 0 ? from : own.join(', ');
  }
  // causeOf: what a machine with a problem shares with others, so many can
  // be shown (and fixed) as one: the step it stopped at, the destination it
  // cannot use, the connection that must be signed in again, the collector
  // or host that reads it, or the machine that does not report.
  function causeOf(it, ctx) {
    if (it.tone !== 'bad') return '';
    var n = it.src || {}, j = it.job || {}, conn = ctx && ctx.connOf && n.via ? ctx.connOf[n.via] : '';
    if (it.claimed) return (it.claimedSilent ? 'vm-new-address:' : 'vm-claimed:') + ((j.claimed && j.claimed.from) || '');
    if (it.sessionOver) return 'pass-session-ended';
    if (it.planHeld) return 'plan-held';
    if (it.status === 'src-down') return 'source-off';
    if (it.status === 'src-offline') {
      if (n.set_back) return 'source-set-back';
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
    isZeroTime: isZeroTime, ms: ms, versionOlder: versionOlder, stage: stage, fits: fits, model: model, actionsFor: actionsFor, lateStart: lateStart, unseen: unseen, wentBack: wentBack, clockAsk: clockAsk, runsNoNet: runsNoNet, heldSource: heldSource, ranAgain: ranAgain, isDC: isDC, keepsDC: keepsDC, givesBack: givesBack, sourceNow: sourceNow, canGoBack: canGoBack,
    headline: headline, Rates: Rates, size: size, duration: duration, calmKind: calmKind, managerText: managerText, saidRows: saidRows, plainText: plainText, ago: ago, clock: clock, when: when, whenZoned: whenZoned, zone: zone, localTimes: localTimes,
    intervalText: intervalText, cutoverSteps: cutoverSteps, winAgent: winAgent, domainOf: domainOf, netShut: netShut, netShutReady: netShutReady, stopsServices: stopsServices, stopsLate: stopsLate, svcName: svcName, pauseHoldWanted: pauseHoldWanted, stopServices: stopServices, canPause: canPause, shutdownFirst: shutdownFirst, disconnectFirst: disconnectFirst, sourceAfter: sourceAfter, sourceChoices: sourceChoices, disconnectHint: disconnectHint, preflight: preflight, filterItems: filterItems, matchesQuery: matchesQuery, causeOf: causeOf, claimAddr: claimAddr, searchWords: searchWords,
    lastPass: lastPass, verifyOf: verifyOf, lastOkCopy: lastOkCopy, forecastKeys: forecastKeys, compareNames: compareNames, isManualDest: isManualDest,
    hasAgent: hasAgent, aPC: aPC, peopleOn: peopleOn, canRemoveAgent: canRemoveAgent, cleanupRows: cleanupRows, planned: planned, cutOrdered: cutOrdered, leftToDo: leftToDo
  };
})(typeof window !== 'undefined' ? window : globalThis);
