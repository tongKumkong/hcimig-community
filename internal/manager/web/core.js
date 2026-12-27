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
    for (var i = p.length - 1; i >= 0; i--) if (p[i].ok && !p[i].from_copy) return p[i];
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
  // filesOpen: what others have open in its shared folders now ({ files, computers }).
  function filesOpen(n) { return (n && n.online !== false && n.open_files && n.open_files.files) ? n.open_files : null; }
  function removalState(n) { return n && n.removal ? n.removal.state || '' : ''; }
  // canRemoveAgent: the agent reports in, so it can be told to remove itself.
  function canRemoveAgent(n) {
    var r = removalState(n);
    return hasAgent(n) && !!n.online && r !== 'removing' && r !== 'removed';
  }

  // vmPutBack: n is a VM of an HCI that was started to be read and was put
  // back since (manager, Node.putBack): nothing reads it until it is added again.
  function vmPutBack(n) { return !!(n && n.reader_ended && n.machine && n.machine.boot_image); }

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
      case 'new': status = (j.auto_start || j.creating) && !manual ? 'vm-starting' : 'create-vm'; break; // Save and start, or ordered: the manager creates the VM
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
      if (vmPutBack(src)) status = 'src-put-back';
      else if (src && !src.online && !givenUp(j)) status = 'src-offline';
      else if (rcv && !rcv.online && !st.busy) status = 'rcv-offline';
    }
    var auto = { 'vm-starting': 1, 'scheduled-first': 1, 'queued': 1, 'copying': 1, 'copying-first': 1, 'cutting-over': 1 };
    turn = status === 'done' ? 'done' : auto[status] ? 'auto' : 'you';
    // Nothing is asked of the person for a machine whose cutover has a
    // time, or for a copy the manager tries again by itself.
    var planAt = status === 'synced' ? planned(j) || groupPlanned(j) : 0;
    var retrying = status === 'failed' && !!j.retry_at && !isZeroTime(j.retry_at);
    // Nor for one whose cutover or copy was ordered and waits: it starts by itself.
    if (planAt || retrying || (status === 'synced' || status === 'ready') && (cutOrdered(j) || copyWaits(j))) turn = 'auto';
    var tone = { done: 'ok', failed: 'bad', 'handover-failed': 'bad', 'src-offline': 'bad', 'rcv-offline': 'bad', synced: 'ok', 'waiting-vm': 'warn',
      'create-vm': 'info', ready: 'info', 'src-put-back': 'info', unknown: 'warn' }[status] || 'neutral';
    var lane = st.at >= 6 ? 5 : Math.max(1, Math.min(4, st.at));
    if (status === 'done' && j.not_adapted && j.not_adapted !== 'asked') tone = 'warn'; // on HCI, but nothing in it was adapted ("asked": left as it is by choice, no fault)
    if (retrying) tone = 'warn';
    // Cut over, and the check after it found something (job.check): a person
    // looks. The machine stays done: nothing is undone by itself.
    if (status === 'done' && j.check && j.check.state === 'look') { tone = 'warn'; turn = 'you'; }
    if (wentBack(j) || status === 'done' && noStart(j)) tone = 'warn'; // no green tick beside "does not start"
    // A cutover that did not happen left the source off, or off the network
    // (job.source_down): nothing serves, whatever else the machine is at.
    // Going back says so in its own story.
    var quiet = status;
    if (j.source_down && !st.busy && status !== 'done' && !wentBack(j)) { status = 'src-down'; tone = 'bad'; turn = 'you'; }
    // A machine asks from another network to go on as the source, and only a person
    // knows whether it is (manager/elsewhere.go).
    if (status === 'src-offline' && asksElsewhere(j)) { status = 'src-elsewhere'; turn = 'you'; }
    var claimed = !!(j.claimed && status !== 'done');
    if (claimed) { tone = 'bad'; turn = 'you'; }
    // The new VM itself is silent: most likely the one that claims is that VM,
    // restarted, with another address.
    var claimedSilent = claimed && !(rcv && rcv.online);
    // A pass that stands still and whose source session ended (round 11 O):
    // a problem, though the manager ends and starts the pass again itself.
    var sessionOver = !claimed && !!(standsStill(j) || {}).session_over;
    if (sessionOver) tone = 'bad';
    // Its copy broke off in all of its tries and is tried on: nothing has to be
    // started, and all the same somebody looks for what is in its way (the manager's cause not-through).
    var notThrough = !claimed && !j.paused && breaksOff(j) && !!(retrying || { queued: 1, copying: 1, 'copying-first': 1, 'cutting-over': 1 }[status]);
    if (notThrough) { tone = 'bad'; turn = 'auto'; }
    // Its planned cutover would be refused as the machine is now, and only a
    // person settles that (the manager's job.plan_held, long before its time).
    var planHeld = !!j.plan_held && tone !== 'bad' && status !== 'done';
    if (planHeld) { tone = 'bad'; turn = 'you'; planAt = 0; if (status === 'synced') status = 'plan-held'; }
    return {
      kind: 'job', id: j.id, name: j.name || '', job: j, src: src, rcv: rcv, stage: st, base: base, status: status, quiet: quiet,
      turn: turn, tone: tone, lane: lane, manual: manual, dest: destOf(S, j.destination), planAt: planAt, retrying: retrying, claimed: claimed, claimedSilent: claimedSilent, sessionOver: sessionOver, notThrough: notThrough, planHeld: planHeld,
      os: src && src.machine ? src.machine.os || '' : '', platform: srcPlatform(src),
      created: ms(j.created), actions: withRemoveAgent(actionsFor(S, j, st, manual, src, rcv, status), src, st)
    };
  }
  // standsStill: what is known of a running copy that has not moved for a minute or longer
  // (manager/passwatch.go), or null. Not while its source is only given free: all of it is copied then.
  function standsStill(j) { return j && j.heard && !j.heard.freeing && (j.state === 'syncing' || j.state === 'cutover') ? j.heard : null; }
  // breaksOff: the last tries of its copy all broke off, and it is tried every hour until data gets through (manager/retry.go);
  // or nothing got through for so long that somebody is told (manager/linktrouble.go, lineOut).
  function breaksOff(j) { return !!(j && !j.retry_why && (j.retry_no && !j.retry_max || (j.link_trouble || {}).long)); }
  // waitsHours: a running copy that all but stands still until a time without copies is over.
  function waitsHours(j) { return !!(j && j.speed_now && j.speed_now.stands && !j.speed_now.later && (j.state === 'syncing' || j.state === 'cutover')); }
  function asksElsewhere(j) { return !!(j.source_elsewhere && !j.source_elsewhere.taken); }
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
  // givenUp: the new VM is started from its last copy because its source is gone (the manager's
  // job.from_copy): nothing is asked of that source any more.
  function givenUp(j) { return !!(j && j.from_copy && j.from_copy.gone && !j.from_copy.back); }
  // readFailed: a copy ended because its source could not be read (transfer/readagain.go, sender.go, cmd/hcimig/agent.go).
  function readFailed(j) { return !!j && j.state === 'failed' && /the source disk stopped answering|the source could not be read|reading the source at offset/.test(String(j.detail || '')); }
  // tellsWhat: a sentence of the manager that also says what to do, by the words its orders begin with
  // ("open the console", not "open /dev/sdb: no such device" nor "the copy failed").
  function tellsWhat(m) {
    return /(?:^|[.;:,(] |, then |, and |, or )(?:add|allow|ask|attach|change|check|choose|close|compare|connect|copy|correct|create|cut over|delete|detach|disconnect|do|empty|enlarge|enter|fix|free|give|install|leave|let|look|make|move|open|order|pick|plug|power|press|put|read|reboot|remove|rename|repair|replace|restart|run|see|select|send|set|shut|sign|start|stop|switch|take|try|turn|type|unlock|update|upload|use|wait) (?!at all\b|[\/\\]|errors?\b|fail|tcp\b|udp\b|timed\b|timeout|is\b|was\b|has\b|had\b|did\b|does\b|of\b|at \d|\S+ at \d|state\b|SOAP\b)/i.test(String(m || ''));
  }
  // saysSource: the manager's line already says whether the source is at work (or the instruction does).
  function saysSource(j) { return !!j.source_went_on || /\bsource\b[^.;]*\b(?:still runs|works on|goes on|runs|is running|is off|went off|is started again)\b/i.test(String(j.detail || '')); }
  // toDecide: something on the machine's page refuses its cutover until a person has said what to do:
  // parts of the source that could not be read, or a disk that was to be new and empty and is needed.
  function toDecide(j) { return !!(j && (j.unreadable && !j.unreadable.accepted || j.empty_hold)); }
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
  function isDC(j) { return hasRole(j, 'domain-controller'); }
  function hasRole(j, kind) { return ((j && j.guest_roles || {}).roles || []).some(function (r) { return r.kind === kind; }); }
  // keptOnPCs: programs on PCs may keep copies of this machine's files: it shares folders, or serves web pages.
  function keptOnPCs(j, src) {
    var m = (src || {}).machine || {}, win = /windows/i.test(String(m.os || (src || {}).os || '')); // (a Windows has 445 open even when it shares nothing)
    return hasRole(j, 'file-server') || !!(m.web_sites || []).length
      || (m.listens || []).some(function (l) { return !l.udp && (l.port === 80 || l.port === 443 || l.port === 445 && !win); });
  }
  // givesBack: giving such a cutover up gives something back to the source.
  function givesBack(j) { return /^(off|net-off|services)$/.test(heldSource(j)); }
  // onceMore: a cutover that waits before its new VM is started is made once more: from its last copy where it was
  // started from that (job.last_copy: the source gives no final copy).
  function onceMore(j, first) { return j.last_copy ? { id: 'start-from-copy', label: 'act.fromCopy', primary: first } : { id: 'cutover', label: 'act.cutoverAgain', primary: first }; }
  // wentBack: a person went back after this machine's cutover, and no new
  // cutover was run since (the manager's job.back with its failed step).
  function wentBack(j) { return !!(j && j.back && j.state === 'failed' && j.failed_step === 'cutover.go-back'); }
  // upRow: what the check after the cutover says of the new VM's system. noStart: hcimig looks, or
  // looked, why it does not start (manager/nostart.go); null: it did not, or the system is up since.
  function upRow(j) { return (((j && j.check) || {}).rows || []).filter(function (r) { return r.key === 'up'; })[0] || {}; }
  function noStart(j) {
    var l = j && j.no_start;
    return l && (l.state !== 'over' || wentBack(j) || j.state === 'done' && j.check && j.check.state !== 'checked' && upRow(j).state !== 'checked') ? l : null;
  }
  // canSeeWhy: the new VM was started, and nothing says that its system is up.
  function canSeeWhy(j) {
    var c = j.check, l = j.no_start;
    return j.state === 'done' && !!c && c.state !== 'off' && c.state !== 'checked' && upRow(j).state !== 'checked' && !runsNoNet(j) && !(j.scp && j.scp.pending) && !(l && l.state !== 'over');
  }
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
  // oldMachine: what is known of the source of a machine that is cut over (manager/oldback.go), or null.
  function oldMachine(j) { return (j && j.state === 'done' && j.old_now) || null; }
  // oldFound: what was found of it after the cutover and is not over: "on-again", it was off and runs; "not-shut-down",
  // a person ordered that and it did not work. oldFirst: and the check says that first: the new VM is not in question.
  function oldFound(j) { var u = j && j.source_unsure; return (oldMachine(j) && u && u.found && (!u.off || isZeroTime(u.off)) && u.found) || ''; }
  function oldFirst(j) {
    var c = (j && j.check) || {}, r = (c.rows || []).filter(function (x) { return x.key === 'source-off'; })[0];
    return c.state === 'look' && r && r.text === c.why ? oldFound(j) : '';
  }
  // backAfter: what going back has to undo on the source: what the cutover did to it, or what became of it later.
  // "image": it was started from the boot image for the copy, and does not run its own system.
  function backAfter(j, src) {
    var o = oldMachine(j);
    if (givenUp(j)) return 'gone';
    if (((src || {}).machine || {}).boot_image) return 'image';
    if (j.source_by_cutover === 'was-off') return 'was-off';
    return o && (o.state === 'off' || o.state === 'going') ? 'shutdown' : oldFound(j) ? 'on' : sourceAfter(j);
  }
  // backByHand: the agent in the source took it off, so a person starts it or connects it again (manager/goback.go, goBackSource).
  function backByHand(src) { return !!src && !AGENTLESS[srcPlatform(src)]; }
  function actionsFor(S, j, st, manual, src, rcv, status) {
    if (status === 'src-elsewhere' && !(j.claimed && j.state !== 'done')) {
      // The answer is the one thing to do; the rest is as it is for a silent source.
      return [{ id: 'source-take', label: 'act.sourceTake', primary: true }].concat(actionsFor(S, j, st, manual, src, rcv).map(function (a) { return a.primary ? Object.assign({}, a, { primary: false }) : a; }));
    }
    // On a destination hcimig operates it can start the new VM from its
    // boot image again: offered when the VM does not report in.
    var restart = !manual && j.vm && j.vm.id ? { id: 'reimage', label: 'act.reimage' } : null;
    var a = [], lp = lastPass(j), asIs = false;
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
        // With "Save and start", or once it was ordered, the manager creates
        // the VM by itself.
        if (!((j.auto_start || j.creating) && !manual)) a.push({ id: 'provision', label: 'act.provision', primary: true });
        break;
      case 'provisioned':
        if (restart && lateStart(S, j)) a.push(Object.assign({ primary: true }, restart));
        // A VM that hcimig made reports in by itself: another one is offered only when it does not.
        if (manual || lateStart(S, j)) picker();
        break;
      case 'ready':
        // While it stands in the line behind other machines: this one first.
        a.push(j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: afterHours(j) ? 'act.startNow' : 'act.aheadOfLine' } : { id: 'sync', label: 'act.firstCopy', primary: true });
        if (!(j.passes || []).length) a.push({ id: 'start-at', label: startsAt(j) ? 'act.startAtNew' : 'act.startAt' });
        break;
      case 'synced':
        // Places that could not be read: to copy again comes first, a cutover is refused until then or until a person says to go on.
        var again = j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: afterHours(j) ? 'act.startNow' : 'act.aheadOfLine' } : { id: 'sync', label: 'act.syncNow' };
        var first = toDecide(j) && !j.empty_hold;
        a.push({ id: 'cutover', label: 'act.cutover', primary: !toDecide(j) });
        if (first) a.unshift(Object.assign(again, { primary: true })); else a.push(again);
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
          else if (restart) a.push({ id: 'reimage', label: 'act.reimage', primary: true });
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
          if (j.source_hold.later) { // its system has not the settings that were chosen since: only another try sets them
            if (canLook) a.push(onceMore(j, true));
            else if (restart) a.push({ id: restart.id, label: restart.label, primary: true });
            if (givesBack(j)) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
            break;
          }
          if (canLook && !looking) a.push({ id: 'addr-look', label: 'addr.look', primary: true });
          a.push({ id: 'boot', label: 'addr.start', primary: !canLook });
          if (j.source_hold.cards_off) a.push({ id: 'addr-cards-off', label: 'addr.cardsOff' });
          if (canLook && !looking) a.push(onceMore(j));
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
          if (rcv && rcv.online) a.push(onceMore(j, true));
          if (!j.source_hold.later) a.push({ id: 'boot', label: 'adapt.start', primary: !(rcv && rcv.online) });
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
          // Not refused, but held: the services on the source ran again by then, so a new final copy comes first.
          var svcRan = j.failed_step === 'source.services';
          if (!svcRan || !isDC(j)) a.push({ id: 'boot', label: 'hold.start', primary: !svcRan });
          a.push({ id: 'stop', label: 'act.giveUpHeld', primary: svcRan, danger: true });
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
          // copy: first, where the services stopped for it run again, or the source worked on too
          // long since (the manager refuses a start from that copy then). One way in sight, the other behind "More".
          var live = rcv && rcv.online && !givenUp(j), ran = !givenUp(j) && !!(j.source_services_again || j.source_went_on), prepare = !live && !givenUp(j) && restart;
          if (live && ran) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          if (prepare && ran) a.push(Object.assign({}, restart, { primary: true }));
          a.push({ id: 'boot', label: 'act.boot', primary: !(live || prepare) || !ran, rare: ran && !!(live || prepare) });
          if (live && !ran) a.push({ id: 'cutover', label: 'act.cutoverAgain', rare: true });
          else if (prepare && !ran) a.push(Object.assign({}, restart, { rare: true }));
        }
        else if (lp && lp.final) {
          if (!givenUp(j)) a.push({ id: 'cutover', label: 'act.cutoverAgain', primary: true });
          // All is copied, and the copied system could not be prepared for the new VM. It may start all the same.
          if ((asIs = lp.ok && !lp.given_up)) a.push({ id: 'boot', label: 'adapt.start' });
        }
        else {
          a.push(j.queued_at && !isZeroTime(j.queued_at) ? { id: 'sync-now', label: afterHours(j) ? 'act.startNow' : 'act.aheadOfLine' } : { id: 'sync', label: j.retry_at && !isZeroTime(j.retry_at) ? 'act.retryNow' : 'act.retry', primary: true });
          if (st.okPass) a.push({ id: 'cutover', label: 'act.cutover' });
        }
        break;
    }
    // A new VM that reported in and went silent, before any final copy.
    if (restart && j.receiver && rcv && !rcv.online && !st.busy && (j.state === 'ready' || j.state === 'synced' || j.state === 'failed') && !j.source_hold && !j.hook_hold && !(lp && lp.final)
      && !a.some(function (x) { return x.id === 'reimage'; })) a.push(restart);
    // The source is silent or cannot be read any more, and the new VM holds a whole copy of it: it can be started from that.
    if (j.last_copy && !st.busy && (asIs || !a.some(function (x) { return x.id === 'boot'; }))) a.push({ id: 'start-from-copy', label: 'act.fromCopy', primary: givenUp(j) });
    // A running copy can be stopped, except once the cutover's guest
    // adaptation has begun (the manager says "adapting") or while a stop is
    // already on its way.
    // A machine that waits for its application group has no copy to
    // stop: the group's cutover is given up on the group's page.
    if ((j.state === 'syncing' || j.state === 'cutover') && !j.adapting && !j.stopping && !j.group_wait) a.push({ id: 'stop', label: j.state === 'cutover' ? 'act.stopCut' : 'act.stop', danger: true }); // it ends the cutover, also while no copy runs yet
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
    // late: nothing has said for longer than it should take that its system is up. On a destination that hcimig does not
    // operate that says little: a person starts the new VM there, and hcimig does not learn when. So the first button is
    // the word that it is in order, not the look for what keeps it from starting.
    var late = !!j.check && j.check.state === 'pending' && j.check.told === 'pending' && !j.no_start;
    // Left off with its source: started from here when somebody needs it.
    if (leftOff(j)) a.push({ id: 'start-vm', label: 'vm.start' });
    // Somebody looked at the new VM, and it is in order: the check has no other way to learn that.
    else if (j.state === 'done' && j.check && j.check.state !== 'checked' && (noStart(j) || { state: 'over' }).state === 'over') a.push({ id: 'mark-checked', label: 'act.markChecked', primary: (j.check.state === 'look' || late && manual) && !runsNoNet(j) && !oldFirst(j) && !noStart(j) });
    // Nothing says that its system is up: the disks say in many cases why. In sight once it takes longer than it should.
    if (canSeeWhy(j)) a.push({ id: 'see-why', label: 'act.seeWhy', primary: late && !manual, rare: !j.check.told && !j.no_start && upRow(j).state !== 'look' });
    // Its source is not needed any more, or runs beside the new VM again: shut down from here (manager/oldoff.go).
    if ((oldMachine(j) || {}).can_shut) a.push({ id: 'old-off', label: 'act.oldOff', primary: !!oldFirst(j) && !runsNoNet(j) });
    if (j.state === 'done' && j.scp && j.scp.state === 'failed') {
      a.push({ id: 'handover', label: 'ho.again', primary: !!j.scp.pending });
      if (j.scp.pending) a.push({ id: 'start-anyway', label: 'ho.anyway' });
      // The way back: a source that works on has gone past the final copy,
      // one that was switched off for it is brought back.
      if (j.scp.pending) a.push({ id: 'stop', label: 'act.giveUpHeld', danger: true });
    }
    if (!st.busy) a.push({ id: 'delete', label: j.state === 'done' ? 'act.removeDone' : 'act.remove', danger: j.state !== 'done' });
    // First what keeps its planned cutover from starting; the plan stays. Where that is
    // settled on the card of a connection, an admin does it there.
    if (j.plan_held) {
      a.forEach(function (x) { x.primary = false; });
      a.unshift(j.plan_held_card ? { id: 'plan-card', label: 'act.planCard', primary: true, admin: true } : { id: 'plan-settle', label: 'act.planSettle', primary: true });
    }
    return a;
  }

  // planned: the time a person chose for the cutover (ms), or 0.
  function planned(j) { return j && j.cutover_plan && !isZeroTime(j.cutover_plan) ? ms(j.cutover_plan) : 0; }
  // groupPlanned: when its application group is to cut over, and it with it (ms), or 0.
  function groupPlanned(j) { return j && j.group_plan && !isZeroTime(j.group_plan) ? ms(j.group_plan) : 0; }
  // cutOrdered: since when a cutover that was ordered for now waits before its
  // first step (ms), or 0. (cutover_plan is the same time then.)
  function cutOrdered(j) { return j && j.cutover_ordered && !isZeroTime(j.cutover_ordered) ? ms(j.cutover_ordered) : 0; }
  // afterHours: when the copy that waits for a time in which it may run (times.js) starts by itself, as
  // soon says it (of a job, a row or the answer to an order); '' for any other.
  function afterHours(j) { return j && j.queue_until && !isZeroTime(j.queue_until) ? soon(j.queue_until, Date.now()) : ''; }
  // startsAt: the start time that a person gave the first copy of j, while it is still to come (ms), or 0.
  function startsAt(j) { var at = !(j.passes || []).length && ms(j.first_copy_at) || 0; return at > Date.now() ? at : 0; }
  // hoursLine: the line under the status of such a row. Where the status says the time, this one does not.
  function hoursLine(r) { var at = afterHours(r); return !at ? '' : r.status === 'queued' ? HC.t('fl.hoursThen') : HC.t('fl.hours', { time: at }); }
  // statusWord: the state of a job or a row in a word (status.*).
  function statusWord(status, j) { return status === 'queued' && afterHours(j) ? HC.t('status.hours', { time: afterHours(j) }) : HC.t('status.' + status); }
  // doneWord: what a machine that is cut over is called, on its page and in the lists. own: its new VM is one
  // that a person made, on any platform.
  function doneWord(notAdapted, inSCP, own) {
    var k = notAdapted === 'asked' ? 'status.done-asis' : notAdapted ? 'status.done-unadapted' : inSCP ? 'status.done.scp' : 'status.done';
    return HC.t(own && HC.hasText(k + '.own') ? k + '.own' : k);
  }
  // sourcesSay: what a cutover of many does to their sources (n: a group's or a wave's "sources"), by count and without
  // zeros; '' where the warning beside it says it all (stay: those left on the network with their new VMs).
  function sourcesSay(n, stay) {
    var l = ['keep', 'disconnect', 'shutdown'].filter(function (k) { return n[k] > 0; });
    return l.length === 1 && stay && n.keep === stay ? '' : l.map(function (k) { return HC.tn('srcs.' + k, n[k], { n: n[k] }); }).join(', ');
  }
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

  var ATTN = { 'src-down': 0, failed: 0, 'src-offline': 0, 'src-elsewhere': 0, 'rcv-offline': 0, 'plan-held': 1, 'src-offline-idle': 1, synced: 2, 'waiting-vm': 3, ready: 4, 'create-vm': 5, 'src-put-back': 5, setup: 6 };
  function byAttention(a, b) {
    var x = a.turn === 'you' ? (ATTN[a.status] != null ? ATTN[a.status] : 7) : 8 + (a.turn === 'done' ? 1 : 0);
    var y = b.turn === 'you' ? (ATTN[b.status] != null ? ATTN[b.status] : 7) : 8 + (b.turn === 'done' ? 1 : 0);
    return x - y || compareNames(a.name, b.name);
  }
  // One collator for every comparison: localeCompare with options builds a
  // new one on each call, which costs seconds when sorting thousands.
  var COLLATOR = typeof Intl === 'object' && Intl.Collator ? new Intl.Collator(undefined, { numeric: true, sensitivity: 'base' }) : null;
  function compareNames(a, b) { a = String(a); b = String(b); return COLLATOR ? COLLATOR.compare(a, b) : a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' }); }

  // What a network hands to a card (carries on an origin, on a card, on a network of the destination):
  // one VLAN, or several with their tags. vlanPairs: "10,100-319" as from and to.
  function vlanPairs(list) {
    return (list === 'all' ? '1-4094' : list).split(',').map(function (x) { var p = x.split('-'); return [+p[0], +(p[1] || p[0])]; });
  }
  // vlanText: such a list for a person, the end of a long one as a number (inventory.VLANsText).
  function vlanText(list) {
    var w = list.split(',');
    if (w.length <= 8) return w.join(', ');
    return w.slice(0, 6).join(', ') + ' +' + vlanPairs(w.slice(6).join(',')).reduce(function (n, p) { return n + p[1] - p[0] + 1; }, 0);
  }
  // netSays: what it carries, in words; '' where that is not known, or nothing special. more: the rest too.
  function netSays(k, more) {
    if (!k) return '';
    var out = [k.tagged === 'all' || k.tagged === 'some' ? HC.t('carry.' + k.tagged) : k.tagged ? HC.t('carry.list', { list: vlanText(k.tagged) }) : k.vlan ? 'VLAN ' + k.vlan : ''];
    if (more) out.push(k.other_macs ? HC.t('carry.macs') : '', k.inside ? HC.t('carry.inside') : '');
    return out.filter(Boolean).join('; ');
  }
  // netNamed: a network by its name and what it carries, where the name does not have its VLAN.
  function netNamed(name, k, more) {
    var x = netSays(k, more);
    return !x || x === 'VLAN ' + k.vlan && new RegExp('(^|\\D)0*' + k.vlan + '(\\D|$)').test(name) ? name : name + ' (' + x + ')';
  }
  // cardText: a card of the source by its name, MAC address and IP addresses. Of those in VLANs a gateway has
  // hundreds: more than a few are only said by their VLANs.
  function cardText(x) {
    var w = x.within || {}, on = w.on || {}, all = x.addrs || [], out = [];
    all.forEach(function (a) {
      var id = on[a.split('/')[0]];
      if (id === undefined || all.length < 9) out.push(a + (id ? ' (VLAN ' + id + ')' : ''));
    });
    return [x.name, x.mac, out.join(', '), w.tagged ? netSays({ tagged: w.tagged }) : ''].filter(Boolean).join(' · ');
  }
  // ipv4: the IPv4 addresses of a list without the length of their network, and without those that a system gives
  // itself. fewIPs: of many the first.
  function ipv4(l) {
    return (l || []).map(function (a) { return String(a).split('/')[0]; }).filter(function (a) { return /^\d+(\.\d+){3}$/.test(a) && !/^(127|169\.254)\./.test(a); });
  }
  function fewIPs(l) { return (l.length > 8 ? l.slice(0, 6).concat('+' + (l.length - 6)) : l).join(', '); }
  // netFits: a network that hands on what another one does: its VLAN, or all of its tagged ones.
  function netFits(was, now) {
    if (!was || !now) return false;
    if (!was.tagged) return was.vlan > 0 && !now.tagged && now.vlan === was.vlan;
    if (!now.tagged) return false;
    if (was.tagged === 'some' || now.tagged === 'some') return true;
    var have = vlanPairs(now.tagged);
    return vlanPairs(was.tagged).every(function (w) { return have.some(function (h) { return h[0] <= w[0] && w[1] <= h[1]; }); });
  }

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
  // left (seconds, or null when unknown or stalled), stalled (the seconds since it moved, or false).
  Rates.prototype.eta = function (id, p, now, leftS) {
    if (!p || !p.total_size) return { pct: 0, bps: 0, left: null, stalled: false };
    var pct = Math.max(0, Math.min(100, p.total_done * 100 / p.total_size));
    var r = this.m[id], bps = 0, stalled = false;
    if (r && r.samples.length >= 2) {
      var a = r.samples[0], b = r.samples[r.samples.length - 1], dt = (b.t - a.t) / 1000;
      if (dt >= 3 && b.d > a.d) bps = (b.d - a.d) / dt;
      stalled = now - b.t > 60000 && Math.floor((now - b.t) / 1000);
      if (stalled) bps = 0; // what it had before it stopped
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
    'dTry', 'dTryHour', 'dGaveUp', 'dKept', 'dEnded', 'wWindow', 'st.none', 'st.synced', 'st.syncing', 'st.cutover', 'st.new',
    'lnToken', 'lnUser', 'lnGroup', 'lnMonth', 'lnBusy', 'lnNot', 'lnAway', 'lnGone', 'lnSecret', 'lnOneLine', 'lnNeeds', 'lnWho', 'lnNoId',
    'orderNo', 'emDisk', 'emCopy', 'emStart', 'emSystem', 'emSystem0', 'emPaging', 'emPaging0', 'emPrograms', 'emData', 'emHomes',
    'emHomes0', 'emJoined', 'emEnc', 'emKind', 'emKind2', 'emOld', 'emOldImg', 'emOldRd', 'emNoSrc', 'emRuns', 'eoOld', 'eoScp', 'eoWhole',
    'st.provisioned', 'st.ready', 'st.failed', 'st.done', 'st.off', 'st.netOff', 'at.start', 'at.startImage',
    'at.restartImage', 'at.startNoNet', 'at.connect', 'at.switch', 'at.off', 'at.staysOff', 'at.ask',
    'at.create', 'at.scp', 'at.hook', 'at.source', 'at.answers', 'busy', 'over', 'cutBegan', 'noCopyNow', 'noCutNow', 'noVMNow',
    'noCopyRuns', 'copyRuns', 'cutCopyRuns', 'cutOnWay', 'noNewVM', 'noNewVMCopy', 'rcvOff', 'rcvOffHeld',
    'rcvOffGivenUp', 'adapting', 'claimTwo', 'claimSilent', 'claimOther', 'claimNoKeep', 'claimNone', 'srcElseOther', 'srcElseNone',
    'unrZeros', 'unrPlaces', 'unrWhole', 'unrFinal', 'scpNo',
    'tqCoresOf', 'tqCores', 'tqMemOf', 'tqMem', 'tqDiskOf', 'tqDisk', 'tqThis', 'tqHere', 'tqAnd1', 'tqAnd', 'tqLinkDo', 'tqLink',
    'tqGroup', 'tqNet', 'tqClass', 'tqClasses', 'tqLeft', 'tqNoLimit', 'tqCard', 'tqCardNot', 'tqCardGone', 'tqCardIP', 'tqNetFor0',
    'tqNetFor', 'tqNetElse', 'tqWhich', 'tqNotDest', 'tqPoolSign', 'tqPoolAgain', 'tqPoolDest', 'tqPoolAddr', 'tqPoolKind', 'tqScpPlace',
    'tqScpRead', 'tqScpPool', 'tqTwo', 'tqCase', 'tqNoTenant', 'tqScps', 'tqScpNo', 'tqScpNone', 'tqScpGone', 'tqNotRead',
    'testVM', 'tsLive', 'planPast', 'planFar', 'srcOff',
    'srcOffDo', 'rdOwn', 'rdHost', 'rdHostOff', 'rdSilent', 'rdAgain', 'rdRest', 'rdSignin', 'rdGone', 'soNone', 'soAddr', 'soAdapt',
    'soSvc', 'soCannot', 'guRuns', 'guRunsScp', 'guDone', 'guUnsure', 'startUnknown', 'manualStart',
    'startCannot', 'startAfter', 'startFail', 'noNetCannot', 'noNetFail', 'ccNone', 'ccWhen', 'ccDest',
    'ccFail', 'ccSrc', 'sbBack', 'sbGivenUp', 'sbGivenUpDisk', 'sbNoAddr', 'sbDc', 'sbRan', 'sbSvcRan',
    'bcOver', 'bcWhen', 'bcNothing', 'bcNotFinal', 'adNone', 'adNotFinal', 'asOpen', 'adRcv', 'adLooking', 'adCannot',
    'rlUnsure', 'rlDc', 'rlRan', 'rlOn', 'rlNoFinal', 'howOnBy', 'howOn', 'howNetBy', 'howNet', 'ranSince',
    'ranSeen', 'onFor', 'onWrites', 'onNet', 'nowOn', 'nowUnsure', 'scpNone', 'scpNotCut', 'scpOnlyFailed',
    'scpDest', 'scpSignin', 'siAgain', 'gbNone', 'gbSrcRemoved', 'gbVMGone', 'gbOff', 'gbOther', 'wCopy', 'wCopying',
    'wNotReady', 'wRcvOff', 'wLate', 'wLateWaited', 'wAgain', 'wBusy', 'wLeft', 'wEnding', 'wKept', 'wNetBack', 'wSrcBack', 'wSrcStill',
    'wUpdate', 'wDisks', 'wDisksLeft', 'wDisksBad', 'wNotNow', 'wNotNowThen', 'wWave', 'wWaveOther',
    'aheadWho', 'aheadDo', 'aheadEvery', 'aheadWait', 'aheadGone', 'aheadBack', 'aheadAll', 'aheadNone', 'wSilent', 'wCert', 'answersAgain', 'wOrders', 'wOrdersFirst', 'ordersAgain', 'obFail', 'obOrder', 'obTwice', 'obOpen', 'obLook', 'obLater',
    'pwIs', 'pwLine', 'pwOther', 'pwCut', 'pwCheck', 'pwLook', 'pwHeld', 'pwFailed', 'pwBack', 'pwImage',
    ['dDc', 'this machine is a domain controller, and as set up its source keeps running'],
    ['dLive', 'the last copy of this machine ('], ['dMoment', 'this machine is read while it runs, and '],
    ['dMomentFinal', 'the final copy of {at} is not of one point in time: '],
    ['dPause', 'this machine\'s writes are to be paused for its final copy'], 'moOff', 'moDisks', 'moKernel', 'moFast', 'moSame', 'moUnknown', 'moOf', 'moParts', 'moIt', 'rlLicence',
    ['dStay', '{disks}: this machine uses them, and they cannot be copied the way it is read. '], 'dUnread',
    'dLong', 'gPart', 'gActive', 'gNotReady', 'gWait', 'gNotReadyN', 'gPage', 'gPaused', 'gStopping', 'gNoCopy', 'gWasBack', 'gWasBackUp', 'gFailed', 'gTest',
    'gAllDone', 'gNone', 'gGoesOn', 'gNoRetry', 'gNoneFailed', 'gNoneBehind', 'gNoLeave', 'gNoTry', 'gNoCut',
    'gUndo', 'gUndoOff', 'gBackOff', 'gBackRuns', 'gBackNone', 'gBackGone', 'gBackCut', 'gBackOn', 'gBackNow', 'gBackPart', 'gUndoDc', 'gUndoDcWhy', 'gUndoType', 'gRunsNow', 'ggUp', 'ggImage', 'ggNoSwitch', 'ggAgain', 'ggStill', 'ggNotGot', 'gStartFail', 'gWentBack', 'gByItself', 'upChosen', 'upSrcOff', 'upCheck', 'upTools', 'upWaitHand', 'upWaitRuns', 'upWait', 'whenOff', 'whenSvc', 'gRuns', 'hCopyTries', 'hCopy',
    'hLog', 'hLate', 'hNotUp', 'hRan', 'hSrc', 'hNoNet', 'hSvc', 'hTooLate', 'hBack', 'hStart', 'hNotOff', 'wtTurn',
    'wtTurnAfter', 'wtTurnAt', 'wtYield', 'wtMake', 'wtMakeSilent', 'imgUp', 'wtColl', 'wtCollDo', 'wdUpdated',
    'wdRemoved', 'wtCollNew', 'wtHost', 'wtPc', 'wtPcLine', 'wtPcOff', 'wtAgent', 'wtFor', 'thFree', 'thLeft', 'thLeftDo', 'thAfter', 'thPlace', 'thPlaceDo', 'tmNone', 'tmStart', 'tmNever', 'tmThen', 'tmThenOn', 'tmPlan', 'tmPlanThen', 'tmAhead', 'tmAheadOn', 'tmSmall',
    'stChg', 'stNext', 'stAlso', 'stNextBut', 'stNextGo', 'stNoLim', 'stLim', 'stTimes0', 'stTimes', 'stPath',
    'stPlain', 'stPack', 'stNormal', 'stNoWay', 'stLow', 'stWay', 'stFirstNow', 'stFirstAt', 'stFrz', 'stNoFrz',
    'stFrzNot', 'stHold', 'stHoldNo', 'stHoldYes2', 'stHoldNo2', 'stSet', 'stSetNo', 'stSvcNo', 'stSvc', 'stSvcRight',
    'stSvcLate', 'stShut', 'stOpen', 'stShutAuto', 'stStart', 'stStartNo', 'stStartNo2', 'stPair', 'stPairNo',
    'stHand', 'stHandNo', 'stAgent', 'stAgentNo', 'stMac', 'stMacNo', 'stUuid', 'stUuidNo', 'stVio', 'stVioNo',
    'stDisp', 'stDispAuto', 'stTpm', 'stTpmNo', 'stTpmSrc', 'stCpu', 'stCpuEven', 'vmCpuEven', 'stMem', 'stPd', 'stPdBoth', 'stPdNo',
    'stNewDisk', 'stNewFold', 'stNewShare', 'stCopied',
    'thDoes', 'wBusySaid', [/^cluster (\S+)$/, 'qw.cluster', 'name'],
    [/^the site of (\S+)$/, 'qw.site', 'name'], [/^this manager \(all copies together\)$/, 'qw.all'], [/^wave (\S+)$/, 'qw.wave', 'name'], 'gtSame',
    'dLost', 'dStill', 'dJust', 'dNoLine', 'dStopped', 'dKilled', 'dNotBegun', 'dSrcOff', 'dRdOff', 'dPcOff', 'dNoWord', 'dRdNew', 'dRdNew2', 'dRdNone',
    'dMgr', 'dMgrFinal', 'dMgrOn', 'dFell', 'dNoFirst', 'dNoWait', 'dNoTurn', 'dNoColl', 'dNoRd', 'dRdLate', 'dRdLateOn', 'agCopy', 'agCut',
    'wtRd', 'wtRdRest', 'agLink', 'agHeld', 'agGone', 'agSpace', 'agScp', 'agRecord', 'agMoved',
    'agNoLive', 'agNoShadow', 'agNoRead', 'agCauseGone', 'agCopyFirst',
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
    ['lgHvChk', 'checkpoints are turned off for this VM'], ['hvChkOff', 'checkpoints are turned off for VM "{name}"'],
    ['lgScpOff', 'changed-block tracking is off for this VM on the platform'], 'dnBoots', 'dnBoots0',
    'dnVirtio', 'dnIde', 'dnHidden', 'dnHciLinux', 'dnHciLinuxDo', 'dnHciIde', 'dnHciIde2', 'dnSlow', 'dnSlowNot',
    'dnHciVblk', 'dnHciVblk2', 'dnNetSched', 'dnNetSet', 'dnNetBad', 'dnNetMute', 'dnNetDhcp', 'dnNetNot',
    'dnNetNotDo', 'dnNetOff', 'dnOld', 'dnOldSched', 'dnOldNow', 'dnOldMute', 'dnOldFail', 'dnOldHand',
    'dnOldNet', 'dnTools', 'dnToolsNot', 'dnToolsNo', 'dnToolsNoDo', 'dnToolsSeen', 'dnToolsRe', 'dnToolsMute',
    'dnToolsMuteDo', 'dnToolsLast', 'dnToolsCon', 'dnToolsGone', 'dnToolsEnd', 'dnToolsEndW', 'dnToolsTry',
    'dnToolsFail', 'dnToolsFailDo', 'dnToolsRun', 'dnNoNet', 'dnNoteAge', 'fcNoteAge', 'dnNoteAge2', 'dnHandOff', 'dnHandStop', 'dnHandTake', 'vmOld', 'vmOldDo', 'vmOldHand', 'isPaused',
    'dnHandDisk', 'dnHandDisk2', 'dnHandIde', 'dnHandIde2', 'dnHandNic', 'ckOrder', 'ckOrderScp', 'ckOrder2',
    'ckManual', 'ckLeftOff', 'ckLeftOffToo', 'ckWasOff', 'cutSrcRan', 'ckNotStarted', 'ckRuns', 'ckItRuns', 'ckRunsScp', 'ckScpNot', 'ckScpLook', 'ckOff', 'ckOffDo',
    'ckGone', 'ckNoWord', 'ckUnseenYet', 'ckUnseen', 'ckUnseenNet', 'ckUnseenDo', 'ckUnseenMark',
    'fcRuns', 'fcGone', 'fcMute', 'fcAgain', 'fcNot', 'fcDo', 'fcBack', 'fcBackCut', 'fcBackImg', 'fcBackNot', 'fcAnswers', 'fcAnswersNot',
    'fcAnswersDo', 'fcSrc', 'fcSrc0', 'fcThere', 'fcThereVm', 'fcThereImg', 'fcThereDo', 'fcWent', 'fcRowLive', 'fcRowMixed',
    'fcRowDo', 'fcNone', 'fcWhen', 'fcHeld', 'fcWhole', 'fcSrcOn', 'fcRcv', 'fcZeros', 'fcDisks', 'fcChanged',
    'mkNotDone', 'mkAlready', 'mkChecked', 'mkNote', 'mpCount', 'mpNotOpen', 'mpNotMarked', 'mpNoMachine', 'mpGone', 'mpAgain', 'mpNotDone', 'ckWait3', 'ckWait2a', 'ckWait2b', 'ckWait2c', 'ckWait1a', 'ckWait1b', 'ckWait1c',
    'ckCannot', 'ckUpTools', 'ckUpLate', 'ckUpSelf', 'ckUpNet', 'ckUp', 'ckLooksNow', 'ckPart', 'ckParts', 'ckSvc',
    'ckSvcDo', 'ckLocked', 'ckLockedDo', 'ckRefDo', 'ckRefSeen', 'ckMute', 'ckMuteDo', 'ckMuteMac', 'ckBarred', 'ckBarredDo', 'ckMuteSeen', 'ckSvcSeen', 'ckMuteLease',
    'ckMuteLease2', 'ckMuteBoth', 'ckMuteBoth2', 'ckRefAll', 'ckRefAll2', 'ckMuteNew', 'ckMuteNew2', 'ckCardsAt', 'ckCardsMute',
    'ckCardsYet', 'ckCardsDhcp', 'ckCardsNot', 'ckCardsLog', 'ckCardsOff', 'ckCardsOwn', 'ckCardsOwn2',
    'ckCardsPlat', 'ckCardsSet', 'ckCardsBut', 'ckCardsButDo', 'ckCardsMiss', 'ckCardsMissDo', 'ckCardsSome',
    'ckCardsSomeDo', 'ckCardsSaid', 'ckCardsWere', 'ckCardsRest', 'ckCardsHas', 'ckIpLease', 'ckIpNone', 'ckIpAll', 'ckIpAll2',
    'ckNewSet', 'ckNewYet', 'ckNewNot', 'ckNewNotDo', 'ckNewOld', 'ckNewNone', 'ckNewAll', 'ckNewHand',
    'ckNewMiss', 'ckNewMute', 'ckNewLooks', 'ckNewMuteDo', 'ckNewNoWay', 'ckNewFiles', 'ckNewFilesDo',
    'naWay', 'naWayCopy', 'naLaterCut', 'naLaterCopy', 'naHeld', 'naOver', 'naAsIs', 'naTwo', 'naCard', 'naAlone', 'naNot', 'naBits', 'naLen', 'naEdge', 'naGw',
    'naGwOut', 'naGwSame', 'naDns', 'naSub', 'naSubGw', 'naTaken',
    'cpRange', 'cpAlone', 'cpOut', 'cpIso', 'cpWay', 'cpNet', 'cpLeftOff', 'cpLeftOn',
    'ckIpMiss', 'ckIpMiss2', 'ckIpMissDo', 'ckDisksHid', 'ckDisksHidDo', 'ckDisksOn', 'ckDisksOn2',
    'ckDisksOff', 'ckDisksOffDo', 'ckDisksNo',
    'dvSeesAll', 'dvHasDo', 'dvOff', 'dvOffDo', 'dvOffs', 'dvLockedDo', 'dvMovedDo', 'dvFewer', 'dvFewerDo', 'dvLook', 'dvPool', 'dvLostDo', 'dvMountAll', 'dvHandDo', 'dvMount', 'dvCluster',
    // A list of drives ends with its own sentence.
    [/^this is not an hcimig backup file$/, 'hk.rs.notJson'],
    // What the mapping rules are refused for, as they stand in their form.
    [/^rule (\d+) has no name$/, 'rules.no.name', 'n'],
    [/^there are two rules called "(.+)"$/, 'rules.no.two', 'name'],
    [/^rule (.+) says nowhere to go: .+$/, 'rules.no.where', 'name'],
    [/^rule (.+): the name pattern "(.+)" is not valid$/, 'rules.no.pattern', 'name', 'v'],
    [/^rule (.+): the (?:tag|attribute) "(.+)" has an empty side: .+$/, 'rules.no.side', 'name', 'v'],
    [/^rule (.+): an application group needs a name of letters.+ and a tier from 1 to (\d+)$/, 'rules.no.group', 'name', 'n'],
    [/^the backup is of an earlier release and does not hold the manager's certificate: this manager keeps its own.+$/, 'hk.rs.cert'],
    [/^every drive of the old machine is there: ((?:(?!\. ).)+)$/, 'ms.dvAll', 'list'],
    [/^missing on the new VM: ((?:(?!\. ).)+)$/, 'ms.dvGone', 'list'],
    [/^not mounted on the new VM: ((?:(?!\. ).)+)$/, 'ms.dvNoMount', 'list'],
    [/^locked by BitLocker on the new VM: ((?:(?!\. ).)+)$/, 'ms.dvLocked', 'list'],
    [/^without a drive letter on the new VM: ((?:(?!\. ).)+)$/, 'ms.dvBare', 'list'],
    [/^by another drive letter on the new VM: ((?:(?!\. ).)+)$/, 'ms.dvMoved', 'list'],
    [/^its system has these drives: ((?:(?!\. ).)+)$/, 'ms.dvHas', 'list'],
    [/^its system sees all (.+?) disks of the new VM, with these drives: ((?:(?!\. ).)+)$/, 'ms.dvSees', 'n', 'list'],
    [/^\/etc\/fstab there names what the new VM does not have: ((?:(?!\. ).)+)$/, 'ms.dvLost', 'what'],
    [/^In \/etc\/fstab there, but not mounted: ((?:(?!\. ).)+)$/, 'ms.dvFstab', 'list'],
    [/^Mounted by hand on the old machine: ((?:(?!\. ).)+)$/, 'ms.dvHand', 'list'],
    'ckAddrOff', 'ckAddrOffDo', 'ckAddrLate', 'ckAddrLateDo',
    'ckAddrAny', 'ckAddrAnyDo', 'ckUnfit', 'ckUnfitDo', 'ckNotPrep', 'ckLease', 'ckLeaseDo', 'ckLeaseOr', 'ckSrcOff',
    'ckSrcNet', 'omOn', 'omOnAgent', 'omNetAgent', 'omOnDo', 'omStill', 'omNot', 'omNotDo', 'omDid', 'omOffWas', 'omOff',
    'omRemoved', 'omMute', 'omRdr', 'omConn', 'omNoTake', 'omNoWord', 'orNotCut', 'orNoNew', 'orGone', 'orFile', 'orNoVm', 'orBusy', 'orOff',
    'orKnow', 'orAgain', 'orAgainDone', 'orAgent', 'orMute', 'orConn', 'orImage', 'orColl', 'orHv', 'orSign', 'ckSrcNoOff', 'ckSrcNoNet', 'ckSrcMute', 'ckSrcDo', 'ckSrcDo2', 'ckSvcSame', 'ckSvcBoth',
    'ckSvcBothDo', 'ckSvcBothDo2', 'ckSvcNo', 'ckSvcNoDo', 'ckHook', 'ckHookDo', 'ckPorts', 'ckAcc1', 'ckAccN',
    'ckRef1', 'ckSrvNo', 'ckNoAns', 'ckAsked', 'ckEvery', 'ckElse', 'ckVlans', 'ckVlans2', 'ckThereToo', 'ckPartly', 'ckNotYetOn', 'ckAgain',
    'udSaid', 'udBack', 'udNotYet', 'udLook', 'udNot', 'udMay', 'wmOther', 'udLookDo', 'udLost', 'udSays', 'udSaidNot', 'udLookAt', 'udAsk', 'udCannot', 'udLookIt', 'udWaits', 'udWaitsNot',
    // Several of them may follow each other: the ports of one end before "open now".
    [/^The server that stands in for this one \((.+?)\) has ((?:(?! open now).)+) open now$/, 'ms.wmHas', 'name', 'ports'],
    [/^A server that stands in for this one has ((?:(?! open now).)+) open now$/, 'ms.wmHasNo', 'ports'],
    'wsAll', 'wsOne', 'wsOf', 'wsNotOne', 'wsNot', 'wsAgain', 'wsDoAddr', 'wsDoOne', 'wsDo', 'wsRest', 'wsCannotOne', 'wsCannot', 'wsLater', 'wsAskOne', 'wsAsk', 'wsBroken',
    'wsErr', 'wsNone', 'wsBound', 'wsToTo', 'wsTo', 'wsMore', 'wsWaitAsk', 'wsWait',
    'usAll', 'usOne', 'usOf', 'usNotYet', 'usNever', 'usAtWork', 'usAtWorkNew', 'usServers', 'usServersDo', 'usPort', 'usNet', 'usWay', 'usWayNew',
    'csAll', 'csOne', 'csSomeOne', 'csSome', 'csOf', 'csNotYet', 'csNever', 'csServersDo', 'csOld', 'csOldDo', 'csOldOn', 'csOut', 'csOutWas', 'csOutDo', 'csNet', 'csNetDo', 'csSilent', 'csSilentWas', 'csSilentDo', 'csSilentDoNew',
    'owRow', 'owWhat', 'owDo', 'srAll', 'srOne', 'srBegun', 'srOf', 'srWait', 'srWas', 'srLook', 'srLookN', 'ncRight', 'ncBefore', 'ncSet', 'ncWait', 'ncWas', 'ncLookMgr', 'ncLook', 'dkWait', 'dkNobody', 'dkOpen', 'dkOld', 'dkRuns', 'pnPublic', 'pnSet', 'pnFind', 'pnOld', 'pnDomain', 'pnRest', 'pnGone', [/^Not seen running there yet: ((?:(?!\. ).)+)$/, 'ms.dkPort', 'what'],
    'acHost', 'acAvma', 'acNewKey', 'acKms', 'acOem', 'acMoved', 'acYes', 'krOne', 'krOneRoom', 'krMany', 'krManyRoom', 'krReady', 'krFailed', 'adAdded',
    [/^(.+) ahead of (the manager's|those of the source machines|the right time)$/, 'clock.ahead', 'n', 'whose'],
    [/^(.+) behind (the manager's|those of the source machines|the right time)$/, 'clock.behind', 'n', 'whose'],
    [/^the manager's$/, 'clock.mgr'], [/^those of the source machines$/, 'clock.srcs'], [/^the right time$/, 'clock.right'], 'pfCalls', 'pfCallsDo', 'pfCallsSite', 'pfCallsSiteDo',
    'ckOnNet', 'ckNoYet', 'ckNext', 'ckNotLook', 'ckLookOff', 'ckLookOffS', 'ckNoAddr', 'ckLeaseNew',
    'nfNone', 'nfNoneDo', 'nfFw', 'nfFwDo', 'nfBl', 'nfBlDo', 'nfLuks', 'nfLuksDo', 'nfDisks', 'nfDisksDo', 'nfNoSys',
    'nfNoSysDo', 'nfStop', 'nfStop0', 'nfRepair', 'nfGuide', 'nfAdapt', 'nfAdaptDo', 'nfFilter', 'nfFilterDo',
    'nfFstab', 'nfFstabDo', 'nfMount', 'nfMountDo', 'nfStopped', 'nfStoppedDo', 'nfDamaged', 'nfDamagedDo', 'nfUnread', 'nfAgain',
    'nfUpdate', 'nfUpdateDo', 'nfRelabel', 'nfRelabelDo', 'nfFull', 'nfFullDo', 'nfUnrun', 'nfUnrunDo', 'nfRanWin', 'nfRanLin',
    'nfRanDo', 'nfEnds', 'nfEndsDo', 'nfOpened', 'nfOpenedDo', 'nfFirst', 'nfMuteWin', 'nfMuteWinDo',
    'nfMuteLin', 'nfMuteLinDo', 'nfIde', 'nfMem', 'nfFile', 'nfDriver', 'nsAsks', 'nsHand', 'nsSame', 'nsOff',
    'nsWaits', 'nsSlow', 'nsLooks', 'nsBack', 'nsBackOff', 'nsKeeps', 'nsImageIn', 'nsTakeOut', 'nsTryHand',
    'nsGone', 'nsStays', 'nsOwn', 'nsStarted', 'nsLeftOff', 'nsUp', 'nsNo', 'nsNoWrite', 'nsByPerson',
    'nsWent', 'nsStop1', 'nsStop2', 'nsSilentHand', 'nsSilent', 'nsLate', 'nsOld', 'nsUnread', 'nsReadSlow', 'nsReadFail', 'nsReadOdd', 'nsRow',
    'nsRowNo', 'nsAgain', 'nsAgain2', 'nsTold', 'nsRuns', 'nsOnlyDone', 'nsAlready', 'nsHandover',
    'nsNoRecord', 'nsIsUp', 'nsInOrder', 'nsCards', 'nsSrcOn', 'nsNotNow', 'nsDone', 'nsDest', 'at.why',
    'at.whyBack',
    'ckSrcThere', 'ckSrcAgain', 'ckOther', 'ckAny', 'ckNoCards', 'ckLookAt', 'ckFromCopy', 'ckAskedRuns', 'ckOrder0', 'ckLive', 'ckLive2', 'ckLiveDo',
    'ckMoment', 'ckMomentDo', 'ckLastFiles', 'ckLastFilesDo', 'wbTail', 'wbTail2', 'wbVm', 'wbVmImg',
    'wbVmHand', 'wbVmAway', 'wbVmNone', 'wbAgain', 'wbAgain2', 'wbOnly', 'wbOver', 'wbHolds', 'bsAsked', 'bsAskedNet', 'bsNetBack', 'bsAsked2', 'bsOn',
    'bsNet', 'bsApp', 'bsAppIp', 'bsRan', 'bsRanBack', 'bsRuns', 'bsNetWas', 'bsNetWasBack', 'bsNoNet',
    'bsNoNetDo', 'bsNoOn', 'bsNoOnDo', 'bsAgain', 'bsNot', 'bsNotDo', 'bsInside', 'bsInsideDo', 'bsWait',
    'bsWaitCut', 'bsWaitMay', 'bsWaitNet', 'bsNoWay', 'bsNoWayNet', 'bsNoWayNetDo', 'bsNoRec2', 'bsWaitDo', 'bsWaitNetDo', 'bsNoRec',
    'bsInNet', 'bsInNetDo', 'bsNothing', 'bsAgentGone', 'bsGoneToo', 'bsWasOff', 'bsWasOffDo', 'bsImage', 'bsImageDo',
    'bsFile', 'bsGone', 'bsAgent', 'bsAgentOn', 'wbTrust', 'wbTrustIf', 'bsMayOff', 'bsMayNet', 'bsMayWait', 'bsMayOff2',
    'bsMayNet2', 'bsMayOff3', 'bsMayNet3', 'bsMayDo', 'bsUpSince', 'bsUp', 'bsUpNet', 'bsIsOff', 'bsIsOffDo',
    'bsIsNet', 'swSince', 'swWorks', 'swBeginsBy', 'swBegins', 'swOver', 'swTold', 'swSilent', 'swStill',
    'swBack', 'swRan', 'swLook', 'swNet', 'swNoCut', 'swNoWay', 'swNoWayDo', 'oiNot', 'oiHere', 'oiUsed', 'oiFresh', 'oiOld', 'oiStill', 'oiStill2', 'oiStill3', 'oiMoved', 'oiMovedDo',
    'oiOther', 'oiOwn', 'oiOlder', 'oiOlderDo', 'oiBusy', 'oiBusy2', 'oiData', 'oiData2', 'oiData3', 'oiSmall',
    'otMute', 'otMute2', 'otMuteDo', 'otNetDo', 'otOwn', 'otEdited', 'otVmware', 'otInUse', 'otLeft',
    'otRestarted', 'otFolder', 'otLocked', 'otTime', 'otNo', 'otNo0', 'otSvc', 'otDo', 'crNot', 'crNoBoot',
    'crYou', 'crWait', 'crSilent', 'crSilentOn', 'crShow', 'crMade', 'rmDiskRes', 'rmDisk', 'rmMem', 'rmCpu', 'rmAhead', 'rmWorst', 'rmReal', 'rmSelf', 'srGone', 'srGoneWas', 'srGoneWas0', 'srGoneSc', 'srGoneCk', 'srGoneLook', 'srGoneVss', 'srGoneVss2', 'srGoneMrg', 'srKept', 'srRead', 'srReadN', 'srReadDo', 'tbCutAgain', 'tbCutAfter', 'tbCopy', 'tbCopyPause', 'tbCopySrc', 'tbCopyPre', 'tbCompare', 'tbWaited', 'tbLimit', 'tbTurnNo', 'tbTurnNo2', 'tbTurnAt', 'tbTurn', 'tbNoVm', 'tbNoVmCopy', 'tbNoFirst', 'tbNoCut', 'tbNoCopy', 'tbStays', 'tbStaysG', 'tbBefore', 'tbNothing', 'crTaskAt', 'crOn', 'crHalf', 'crHas', 'crSave', 'crNo', 'crUsed', 'crAnother', 'crStart', 'crOrdered', 'crScpEnd', 'gbOffRec', 'crHow', 'crLong', 'crTask', 'pfNone', 'pfStay', 'pfStay2', 'pfStay3', 'pfStay4', 'pfStay5', 'pfSet1', 'pfSet2',
    'pfSet3', 'isWin', 'isWin2', 'isTwice', 'isTwice2', 'isWin3', 'isOut', 'isNone', 'isRole', 'isSome',
    'isSome2', 'pfHand', 'pfHand2', 'pfHand3', 'pfIdle', 'pfIdle2', 'pfIdle3', 'bhDesk', 'bhLogin', 'bhManual', 'bhRm', 'bhMount', 'bhAddr', 'bhGate', 'bhRoute', 'bhRouteWin', [/^(\S+), connected to (\S+)$/, 'bh.to', 'name', 'addr'], [/^(\d+) more$/, 'bh.more', 'n'], 'enLock', 'enLock2', 'enOpen', 'enOpen2', 'enTpm', 'enBl',
    'enBlSys', 'enBlKey', 'enBlHave', 'enBlSusp', 'enBlIs', 'enBlAgent', 'enLuksTpm', 'enLuksTpm2', 'enLuks',
    'enAsIs', 'enRoot', 'enRoot2', 'pfBoot', 'pfNoBoot', 'pfSize0', 'pfSect', 'pfSectW', 'pfSectW2', 'pfSectDo',
    'pfSectL', 'pfSectL2', 'pfNoNic', 'pfNets', 'pfNets2', 'pfNets3', 'pfTags', 'pfTagsNo', 'pfTagsIf', 'pfTagsMake', 'pfTagsAsk', 'pfUses', 'pfUsesDo', 'pfUsesMake', 'pfUsesAsk', 'pfUsesHand', 'pfTrunk', 'pfTrunk2', 'pfOne', 'pfOneAny', 'pfOneNew', 'pfOneTell', 'pfOneStay', 'pfOneEnter', 'pfUefi', 'pfUefi2', 'pfOneCpu', 'pfOther', 'pfOther2', 'pfOther3',
    'pfOther4', 'pfOther5', 'pfOther6', 'pfOther7', 'pfMac', 'pfMacSet', 'pfMacPlat', 'pfKey', 'pfProgram', 'pfOnUsb', 'pfPort', 'pfCard', 'pfTape',
    'pfPrinter', 'pfUps', 'pfChoice', 'pfCrypt', 'pfDesk', 'pfDeskOff', 'pfDeskNone', 'pfDeskKey', 'pfFar', 'pfUsb', 'pfUsbDo', 'pfUsbs', 'pfUsbsDo', 'pfWin', 'pfWinOld', 'pfWinOld2', 'pfWin2', 'pfWin3', 'pfXen', 'pfXen2', 'pfOff',
    'pfOff2', 'pfOff3', 'pfOff4', 'pfProg', 'pfProg2', 'pfProg3', 'dirAgain', 'dirNet', 'dirOther', 'dirKeep', 'dirUnsure', 'dirDo', 'roDc', 'roDc2', 'roDc3', 'roDc4', 'roGuide',
    'roMem', 'roRuns', 'roHasRole', 'roSet', 'roHas', 'roSet2', 'roSet3', 'roDb', 'roDbFix', 'roDbAfter',
    'roDbAfter2', 'roWrStop', 'roWrOff', 'roWrNoSh', 'roWrWill', 'roWrDid', 'roWrNone', 'roWrNone2', 'roWrFail', 'roWrOut', 'roClean1',
    'roCleanP', 'roAvoid', 'roAvoidP', 'roSelf1', 'roSelf0', 'roNoSrc', 'roDhcp', 'roCa', 'roNum', 'roWhoDfs',
    'roWhoWins', 'roWhoLds', 'roWhoEtcd', 'roEvUnit', 'roWho', 'roNum2', 'roDfsr', 'roEtcd', 'roEtcd2',
    'roEtcd3', 'roEtcd4', 'roClus', 'roLic', 'roLic2', 'roLic3', 'roLic4', 'roLicCard', 'roLicMac', 'roLicId', 'roLicPlace', 'roLicKey', 'roLicKms', 'idGets', 'idOwn', 'idByHand', 'idLate', 'idUpdate', 'idUnknown',
    // The same in the record of a migration that began under a manager until 2026.12.25.
    [/^this machine has a (licence service) \((.+?)\) \((.+)\): such licences are mostly bound to the hardware of the machine, and the new VM has other hardware$/, 'ms.roLic', 'what', 'name', 'why'],
    [/^Ask the maker of the program for a move of the licence, or release it on the old machine, before that is switched off$/, 'ms.roLic2'],
    [/^Ask their owners before it whether a licence is bound to this machine's hardware$/, 'ms.pfProg3'],
    [/^A licence that is bound to the MAC addresses alone goes on when the new VM gets the same ones \(this machine's setting keep_mac\)$/, 'ms.roLic3'], 'roPg', 'roPg2', 'roPg3', 'roPg4', 'roMoment', 'roHand', 'roHand2', 'roStandby', 'roStandby2', 'roNode', 'roNode2', 'roNodePg', 'roNodePg2', 'roMirror', 'roMirror2',
    'roSubs', 'roSubs2', 'roSubs3', 'roOldT', 'roOldT2', 'roOldT3', 'roWhoSends', 'roWhoBoth', 'roWhoTakes', 'roWhoRecv',
    'roSap', 'roSap2', 'roSap3', 'roSap4', 'roMem2', 'roMem3', 'roFiles', 'roFiles2', 'roFiles3', 'roFiles3P',
    'roFiles4', 'gnCpu', 'gnCpu2', 'gnCpu2b', 'gnCpuNeed', 'gnCpu3', 'gnFilter', 'gnFilter2', 'gnFilter3',
    'gnRoom', 'gnRoom2', 'gnRoom3', 'gnOra', 'gnOra2', 'gnOra3', 'gnOra4', 'gnVbs', 'gnVbs2', 'gnVbs3', 'gnVbs4', 'gnHib', 'gnHib2',
    'gnHib3', 'gnWf', 'gnWfU', 'gnWfE', 'gnWfF', 'gnWf2', 'gnWf3', 'gnAct', 'gnActO', 'gnActR', 'gnAct2', 'gnOem', 'gnOem2', 'gnOem3', 'gnOem4', 'gnAct3', 'gnAvma', 'gnNoPw', 'gnGuard', 'gnGuard2', 'gnGuard3', 'ntMount', 'ntDrives', 'ntSan', 'ntSan2', 'ntSan3', 'ntSan4', 'ntPaths', 'ntPaths2', 'ntBond', 'ntBond2', 'ntBond3', 'ntBond4', 'ntById', 'ntById2', 'ntUdev', 'ntUdev2', 'ntUdev3', 'ntAsm', 'ntAsm2', 'ntOpen', 'ntOpen2', 'ntSoft',
    'ntSoft2', 'ntRoom', 'ntRoom2', 'ntClusFs', 'ntClus', 'ntClusW', 'ntPiece', 'nvEnc', 'nvTpl', 'nvFilter',
    'nvFilter2', 'nvFilter3', 'nvFilter4', 'nvStand', 'nvStand2', 'nvSnap', 'nvClone', 'nvNo', 'nvLow',
    'nvLow2', 'nvAuto', 'nvAuto2', 'nhSecure', 'nhSecure2', 'nhMem', 'nhClus', 'nhClus2', 'nhClus3', 'nhAuto', 'nhAuto2',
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
    'ckNxKept', 'ckNxKept2', 'ckHvAdmin', 'ckHvLate', 'ckHvPs', 'ckHvPsDo', 'ckHvList', 'ckHvMod', 'ckHvRight',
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
    [/^cannot reach the destination VM at (.+?) and no relay is allowed for this job(?:: open that port .*)?$/, 'net.direct', 'addr'],
    [/^(?:Get|Post|Put|Head|Delete) "https?:\/\/([^\/"]+)[^"]*": (?:net\/http: request canceled.*|context deadline exceeded.*)$/, 'net.slow', 'addr'],
    [/^(?:could not reach (\S+): )tls: first record does not look like a TLS handshake$/, 'net.noHttps', 'addr'],
    'cnReach', [/^.*vSphere fault InvalidLogin.*$/, 'net.wrongPw'],
    [/^(?:GET|POST) \S+: HTTP 401 .*$/, 'net.wrongPw'],
    [/^SCP refused [A-Z]+ \S+: .* \(HTTP 401, .*$/, 'net.wrongKeys'], 'siHciNo', 'siHci2fa', 'hsSilent',
    'huTry', 'huTry2', 'huSame', 'kpCut', 'kpCopy', 'kpPlan', 'kpHeld', 'kpLost', 'kpSoon', 'kpNot',
    'hvMerges', 'hvFileAway', 'opWait', 'opHvMerge', 'opHvChk', 'opScpAnswer', 'opScpOldSnap', 'opScpCbt', 'opScpAsked',
    'opScpBackup', 'opScpBroken', 'opScpLater', 'opScpOpen', 'opScpSnap', 'opScpLock', 'opNet',
    'coUpdating', 'coSilent', 'coWhereNx', 'coWhereScp', 'coWhereVs', 'coFailedFirst', 'coHas', 'coCluster',
    'coPool', 'coHost', 'coDeploying', 'coNone', 'coUpBusy', 'coUpBusy2', 'coUpNever', 'coLate', 'coNewLate',
    'coNewGone', 'coRestart', 'coRestart2', 'coDelErr', 'coIsoErr', 'coIsoUp', 'coOldDel', 'coNewMake',
    'coNewStart', 'coUpSign', 'coUpList', 'coUpHost', 'coUpSame', 'coUpSame2', 'coUpSame3', 'coOldRuns',
    'coOldNot', 'coOldLeft', 'coOldGone', 'coOldMade', 'coOldBack', 'coOldBoot', 'hcManager', 'hcDest',
    'hcDest2', 'hcCol', 'hcRuns', 'hcState', 'hcNoCd', 'hcNoNic', 'hcNoDisk', 'hcById', 'hcIsoNow', 'hcIsoPct',
    'hcCdNow', 'hcStart', 'hcStarted', 'hcLate', 'hcIsoErr', 'hcCdErr', 'hcStartErr', 'hcBackNow', 'hcBackErr',
    'hcBackSign', 'hcBackWait', 'hcBackGone', 'hcBackOff', 'hcBackRuns', 'hcBackSame', 'hcBackDone',
    'hcRunsOwn', 'hcRunsOwn2', 'hcNotOurs', 'hcBusy', 'hcBackAlready', 'hcNeedCut', 'hcNeedCopy', 'hcNeedOnly', 'hcPutBack', 'hcStands',
    ['hcIn', 'reports in as a source; its disks are only read'], 'hcInAgain', 'hcOffLeft', 'hcOffNotYet',
    'hcOffBack', 'hcOffIde', 'hcOffMore', 'hcSetWait', 'hcSetAgain', 'hcKeepMac', 'hcKeepConn', 'hcWhyDone',
    'hcWhyDel', 'hcWhySrc', 'hcWhyPrep', 'hcWhyBack', 'hcBk1', 'hcBk2', 'hcBk3', 'hcBk4', 'hcBkNone',
    [/^(?:[Ii]ncorrect|[Ii]nvalid|[Ww]rong) user ?name or password.*|(?:The )?[Uu]ser ?name or password (?:is )?(?:incorrect|error|wrong|invalid).*$/, 'net.wrongPw'],
    'sxVmSnap', 'sxVmCons', 'sxHvChk', 'plNoAgentWin', 'plNoAgentLin', 'plNotRun', 'plRedHat', 'plDebian',
    'plKylin', 'plWin16', 'plWin10', 'plWin12', 'plWin08', 'plWin03', 'plNever', 'plVista', 'plXp',
    'plWhichWin', 'plWhichLin', 'plCent8', 'plCent5', 'plCent', 'plRh5', 'plRh', 'plOra', 'plSu11', 'plSu',
    'plNoOs', 'plAsIs', 'plTpl', 'plPh', 'plNoDisk', 'plNotM', 'plSevUuid', 'plSevBios', 'plSevName', 'plNoVm',
    'plOtherUuid', 'plOtherPlace', 'plTwice', 'plUnread', 'plWaveName', 'plOrder', 'plNetMap', 'plAddrAlone', 'plAddrForm', 'plAddrNo', 'plAddrTwice', 'plWinStart',
    'plWinEnd', 'plWinTurn', 'plGroupNo', 'plScope', 'plWaveLate', 'plWaveNew', 'plWaveNot', 'plWaveOff',
    'plDestNo', 'plNoPlan', 'plCannot', 'plWaveNew2', 'plWaveNot2', 'plDestNone', 'plNoRule', 'plManyDest2',
    'plManyHow', 'plDsAlone', 'plTenNot', 'plDestNot', 'plByList', 'plByWave', 'plByOne', 'plByRule', 'plByWaveT', 'plBySite', 'plByAll', 'plMoveNo',
    'plWvNote1', 'plWvNote2', 'plWvNote3', 'plRowsGone', 'plRowsBad', 'plMayNot', 'plMayNotAdd', 'plMayNotDel',
    'plFull', 'plNoKeep', 'plKind', 'plNothing', 'plNoAdd', 'plTooBig', 'plTooBig2', 'plTooBig3', 'plTooText',
    'plTooMany', 'plNoMach', 'plLong', 'plCsv', 'plZip', 'plZipNone', 'plXls', 'plNoList', 'plNoCol', 'plBook',
    'plNoName1', 'plNoName', 'plDup', 'btProg', 'btProgStop', 'btProgN', 'btNoBegin', 'btNoBegin2', 'btNotIn',
    'btStopped', 'btNone', 'btAdded', 'btNoRules', 'btNotYours', 'btNoConn', 'dfGrown', 'dfSet', 'dfCopy', 'dfCount', 'dfGone', 'dfNew', 'dfOther', 'rdDisks', 'rdGrew', 'rdUsb', 'rdOldImage',
    'rdStart', 'rdStartOld', 'rdNoStart', 'rdTwice', 'rdReadAs', 'onCol', 'onHv', 'rdAgentOff', 'rdAgentRun', 'rdNo', 'rdNoKnown', 'rdOldAsk', 'rdLeftNo', 'rdLeftOld', 'rdLeftBusy',
    [/^left out by (.+?): it was not ready \([a-z-]+\)$/, 'ms.goLate', 'who'],
    'gnHeld', 'gnMoment', 'gnPaused', 'gnStay', 'gnShut', 'gnFinal', 'gnTurn', 'gnSends', 'gnSign', 'gnStuckN', 'gnStuck', 'gnLinkN',
    'gnLink', 'gnLinkFN', 'gnLinkF', 'gnFailF', 'gnAgain', 'gqHave', 'gqNone', 'gqGone', 'gqName', 'gqBusyAdd', 'gqBusyStay', 'gqBusyName', 'gqBusyDel', 'gqBusy', 'gqBusyBack', 'gqCuts', 'gqBacks',
    'gqTier', 'gqTimes', 'gqOther', 'gqDone', 'gqNow', 'gqMay', 'gqWavePlan', 'gqWaveOff', 'gqWait', 'gqTogether',
    'gqType', 'gqDcWhy', 'gqDcDo', 'gqNot', 'gqCopy', 'gqNoGo', 'gqGiven', 'gqRan', 'gqRanOr', 'gqRanDo',
    'gqRanDc', 'gqAlone', 'gqAlone2', 'gqWvHeld', 'gqWvRuns',
    'gqWvDo', 'gqWvOver', 'gqWvTimes', 'gqWvOther', 'gqWvOther2', 'gqWvRel', 'gqWvStill', 'gqWvNo', 'gqWvFine',
    'gqWvUndone', 'gqAsk', 'gqNoVm', 'gqVms', 'gqRest', 'gqPick', 'gqSrcOff', 'gqSrcOff2', 
    'gqList', 'gqNotIn', 'gqC1', 'gqC2', 'gqC3', 'gqC4', 'gqC5', 'gqC6', 'gGave',
    'hdPrep', 'hdPrepDo', 'hdPrepCopy', 'hdPrepAgain', 'hdNoStart', 'hdUnknown', 'hdDisks', 'hdLack', 'hdNoWhy', 'hdGood',
    'hdFix', 'hdHook', 'hdHookNo', 'hdHookNoS', 'hdHookMute', 'hdHookDo', 'hdOff', 'hdOffFirst', 'hdHowShut',
    'hdHowSwitched', 'hdNet', 'hdNetFirst', 'hdBack', 'hdBackOn', 'hdBackNet', 'hdWatch', 'hdWas', 'hdWasLeave',
    'hdWasStays', 'hdKeptOff', 'hdKeptOffW', 'hdRan', 'hdRanWait', 'hdNothing', 'hdNothing0', 'hdRuns', 'hdSvc',
    'hdSvcW', 'hdUntil', 'hdStorage', 'hdSvcBack', 'hdMgr', 'hdMgrDo', 'hdUp', 'hdUpNot', 'hdUpRan', 'hdImg', 'hdAll', 
    'hdTell', 'hdNetNow', 'hdHoUp', 'hdByOne', 'hdHoWait', 'hdHoGrp', 'hdHoReady', 'hdHoOff',
    'hdHoNet', 'hdHoDo', 'hdHoLost', 'hdHoDoUp', 'hdHoLast', 'hdHoNow', 'hdHoDone', 'hdHoNot', 'hdHoAdmin',
    'hdHoNoNet', 'hdHoAgain', 'hdHoScp', 'hdLast', 'hdOffFail', 'hdOffFailDo', 'hdSrcRan', 'hdSince', 'hdSrcWhy',
    'hdSrcDo', 'hdSrcDo2', 'hdSrcOr', 'hdSrcDc', 'hdUnsure', 'hdUnsureDo', 'hdUnsureSelf', 'hdReady', 'hdReadyDo',
    'hdAsk', 'hdAskNo', 'hdAskNoW', 'hdAskDo', 'hdStop', 'hdStopped', 'hdKept', 'hdCopyStop', 'hdCopyPause',
    'hdKeptNext', 'hdKeptWhat', 'hdAddr', 'hdAddrStill', 'hdAddrWho', 'hdAddrOut', 'hdAddrSrc', 'hdAddrBy', 'hdAddrDo',
    'hdGone', 'hdTsCopy', 'hdTsBoot', 'hdTsBootNo', 'hdTsAdapt', 'hdTsDone', 'hdTsAdaptNo', 'hdTsDest', 'hdTsOn',
    'hdTsOnNo', 'hdTsMgr', 'hdTsMgrVm', 'hdTsMgrEnd', 'hdTsMute', 'hdTsEnd', 'hdImgMgr', 'hdNoDeep', 'hdNoVmAsk',
    'hdPwd', 'hdMayPause',
    'peDo', 'peRole', 'peMem', 'peRoom', 'peFull', 'peExists', 'peLicence', 'peSlow', 'peIso', 'peIsoDo',
    'peIsoAt', 'peWhich', 'peBin', 'peBinScp', 'peScpAuth', 'peScpMay', 'peScpWhat', 'peScpNo', 'peScpKey',
    'peSnap', 'peSnapAll', 'peSnapOff', 'peMerge', 'peRevert', 'peStore', 'peHost', 'peClone', 'peExport',
    'peBackup', 'peCpTake', 'peCpApply', 'peCpOff', 'peFiles', 'peHvMerge', 'peRdm', 'peRdmDo', 'peRaw', 'peMulti',
    'peMultiDo', 'peIscsi', 'peIscsiNet', 'peVirtio', 'peVirtioDo',
    'hdSrcOn', 'hdPaused', 'hdPausedGo', 'hdPausedCut', 'hdUnpause', 'hdRemTold', 'hdRemGone', 'hdGrpNot',
    'hdGo1', 'hdGo2', 'hdGo3', 'hdPauseCopy', 'gwMissed', 'gwNone', 'gwWindow', 'gwSignN', 'gwSign', 'gwSlowN', 'gwSlow',
    'gwNoCopy', 'gwUp', 'gwGave', 'gwStill', 'gwNot', 'gwEmpty', [/^on (\S+): (.+)\. To go ahead that way, start the group's cutover again$/, 'ms.gwLong', 'name', 'why'], [/^on (\S+): (.+)$/, 'ms.gwOn', 'name', 'why'], [/^an admin$/, 'ms.whoAdmin'], [/^account (\S+)$/, 'ms.whoAcct', 'name'], 'guNot', 'guLook', 'guTools', 'guGiven',
    'guAsk', 'guSays', 'guPort1', 'guPortN', 'guUpText', 'guUp', 'guTools2', 
    'guWaitRuns', 'guWait', 'goFailed', 'goReach', 'goLate', 'goCut', 'goGone', 'gdNoWait', 'gdWithout', 'gdGood',
    'gdLongerN', 'gdLonger', 'gdAgain', 'gdStill', 'gdGiveUp', 'gdGoBack', 'gmReady', 'gmReady2', 'gmRestart', 'gmTold', 'gmBack',
    'gmUp',
    'sxHvMay', 'sxVmHold', 'sxVmTrack', 'ckImgRef', 'ckImgMgr', 'hvInFile', 'hlPass', 'hlShared', 'hlFc', 'hlChk', 'hlClus',
    'hlRepl', 'hlCopy', 'hlDyn', 'hlDyn2', 'trkOnly', 'trkOff', 'trkNoUse', 'trkOlder', 'ssBad', 'ssHowWin', 'ssHowLin', 'ssOld',
    'hdHowNet', 'gvFound', 'gvGroup', 'gvNotOff', 'gvTold', 'gvToldOn', 'gvUndoOff', 'gvUndoNet', 'gvRemoved', 'gvSvc', 'gvSvcDo',
    'hoOff', 'hoNet', 'hoLate', 'hoLateNew', 'hoLateRuns', 'hoLateDo', 'hoLateDo2', 'hoRuns', 'hoNoCard', 'hoNoCardDo', 'hoSvc', 'hoSrc', 'hoSrcUse',
    'hoSvcUse', 'hoByOff', 'hoByNet', 'hoStart', 'hoConn', 'hoSelf2', 'hoSelf', 'hoSelfC2', 'hoSelfC', 'hoAgent', 'hoPlat', 'hoQuiet', 'hoDcTaken',
    'hoDcBack', 'hoDcStay', 'hoLease', 'hoOn', 'hoOnNet', 'hoBefore', 'hoWhile', 'hoStays', 'hoStaysNet', 'suBoth', 'suOff', 'suSays', 'suStays',
    'suNot', 'suNoWord', 'suStill', 'suByOne', 'suDidOn', 'suDidNet', 'svHold', 'svMute', 'svSays', 'svBack', 'svSelf', 'svSelfDo', 'svDc', 'svDcDo',
    'svDcLost', 'svRan', 'svRanDc', 'svRanDo', 'svRanDo2', 'svDcRan', 'svDcRanDo', 'svWhyNow', 'svWhyBoot', 'svWhyOther', 'svWhyMute', 'svWhyMute2',
    'svWhyLost', 'svWhyTold', 'svWhyAway', 'svStill', 'svStillDo', 'svAgain', 'svChosen', 'rsNo', 'rsQ', 'rsDisks', 'rsEmpty', 'rsNone', 'rsShut',
    'rsReg', 'rsWin', 'rsRam', 'rsLvm', 'rsDirs', 'rsFstab', 'rsKern', 'rsKernQ', 'rsKern0', 'rsIde', 'rsSome', 'rsRo', 'rsFull', 'rsCpu', 'rsCpuDo',
    'rsVirtio', 'atNic', 'dkFits', 'buWait', 'buSnap', 'buCp', 'buRead', 'buSnapDo', 'buCpDo', 'buRel', 'scpElse', 'scpElseDo',
    'hoAskLate', 'hoAskNo', 'hoAskNet', 'suAsk', 'rsNoWhy',
    'tbWith', 'tbPause', 'tbCopied', 'tbBack', 'tbCutAt', 'tbCutPlan', 'srDisk', [/^rule ([^:]+)$/, 'rules.is', 'name'],
    [/^the default for every site$/, 'ms.plByAll'], [/^the default for ([^:]+)$/, 'ms.plBySite', 'site'], [/^(\d+) s$/, 'dur.s', 's'],
    [/^(\d+) min(?: 0 s)?$/, 'dur.m', 'm'], [/^(\d+) h(?: 0 min)?$/, 'dur.h', 'h'],
    [/^(\d+) h (\d+) min$/, 'dur.hm', 'h', 'm'], [/^(\d+)(?:m0s| minutes?)$/, 'dur.m', 'm'], [/^(\d+)h0m0s$/, 'dur.h', 'h'], [/^(\d+)h(\d+)m0s$/, 'dur.hm', 'h', 'm'],
    'minSec', 'underMin', 'noTime'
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
        // What stands in brackets or in quotes ends where they end; times and parts, a time, and the name of a group end where the next one begins.
        var a = p[i - 1].slice(-1), z = p[i + 1].charAt(0);
        return s === 'times' || s === 'part' ? '([^;]+)' : s === 'at' || s === 'group' ? '((?:(?!\\. ).)+?)' : a === '(' && z === ')' ? '((?:[^()]|\\([^()]*\\))+?)' : a === '"' && z === '"' ? '([^"]+)' : '(.+?)';
      }).join('');
      // own: it begins with a name or a number, which is not the end of the sentence before it.
      return { key: key, names: names, re: new RegExp('^' + re + (whole ? '$' : '')), whole: whole, as: p[0].slice(0, 24), own: !p[0] && !/^wh/.test(p[1]) };
    }).concat(Object.keys(en).filter(function (k) { return /^chk\./.test(k); }).map(function (k) { // the names of the checks
      return { key: k, names: [], re: new RegExp('^' + en[k].replace(/[.*+?^${}()|[\]\\\/]/g, '\\$&') + '$'), whole: true, as: en[k].slice(0, 24) };
    })));
  }
  // torn: a part that runs over the end of its own brackets or quotes into the next sentence, or into
  // one that begins as its own did (as): "tenant a has …; tenant a has …" is two sentences.
  function torn(s, as) {
    if (as && s.indexOf('; ' + as) >= 0) return true;
    for (var i = 0, d = 0; i < s.length; i++) { d += s[i] === '(' ? 1 : s[i] === ')' ? -1 : 0; if (d < 0) return true; }
    return /[")]\. (?:[A-Z]|hcimig )/.test(s);
  }
  // saidAs: m in the reader's words, or null. whole: only by a row that knows all of m.
  function saidAs(m, whole) {
    var rows = saidRows();
    for (var i = 0; i < rows.length; i++) {
      var r = rows[i], x, v = {};
      if (whole && !r.whole || r.as && m.lastIndexOf(r.as, 0) !== 0) continue;
      x = r.re.exec(m);
      if (!x || x.slice(1).some(function (y, n) { return r.names[n] !== 'rest' && torn(y, r.as); }) || r.own && /[;.] /.test(x[1])) continue;
      for (var n = 0; n < r.names.length; n++) v[r.names[n]] = r.names[n] === 'whom' ? whomText(x[n + 1]) : r.names[n] === 'list' ? listText(x[n + 1]) : r.names[n] === 'times' ? HC.times.fromWords(x[n + 1]) : managerText(x[n + 1]); // a part can be one of them itself
      return HC.t(r.key, v);
    }
    return null;
  }
  // listText: several things that a row knows each, as the choices of a held cutover.
  function listText(s) { var l = s.split(', ').map(function (p) { return saidAs(p, true); }); return l.indexOf(null) < 0 ? l.join(', ') : managerText(s); }
  // whomText: for whom a time or a speed was set, as the manager names them: "wave W1, vc-a and all copies".
  var WHOM = [['machine', /^this machine()$/], ['wave', /^wave (.+)$/], ['site', /^the machines at (.+)$/], ['destination', /^destination (.+)$/], ['all', /^all copies()$/]];
  function whomText(s) {
    return listWho(String(s).split(/, | and /).map(function (p) {
      var w = WHOM.filter(function (k) { return k[1].test(p); })[0];
      return HC.t('tm.who.' + (w ? w[0] : 'source'), { name: w ? w[1].exec(p)[1] : p });
    }));
  }
  // listWho: several of tm.who.* as one: "a, b and c". In Thai a name brings the space before it.
  function listWho(l) { return l.map(function (p, i) { return !i ? p : i === l.length - 1 ? HC.t('tm.and') + p : (p.charAt(0) === ' ' ? ',' : ', ') + p; }).join(''); }
  var said = {}, saidN = 0;
  // toReader: managerText with its times in the zone of this browser, for a sentence that does not stand
  // in an element of the class server-text (which has them so by itself, ui.js).
  function toReader(m) { return localTimes(managerText(m)); }
  function managerText(m) {
    m = String(m === undefined || m === null ? '' : m);
    var key = HC.lang() + '\n' + m;
    if (said[key] !== undefined) return said[key];
    var p = plainText(m), s = saidAs(m, false);
    if (s === null && p !== m) s = saidAs(p, false);
    if (s === null) s = named(p, false);
    if (s === null) s = HC.lang() === 'en' ? p : bySentence(p);
    if (++saidN > 3000) { said = {}; saidN = 0; }
    return (said[key] = s);
  }
  // inBoth: a sentence that the manager may give in both languages itself (o.why with o.why_th).
  function inBoth(o, k) { return managerText((HC.lang() === 'th' && o[k + '_th']) || o[k]); }
  // named: "db01: <a sentence that a row knows>", or a person or a rule in front of it: "an admin: ...", "account noi: ...".
  function named(m, whole) {
    var x = /^(an admin|account \S+|rule .{1,64}?|the default for .{1,64}?|(?:Hard disk|disk|SCSI|IDE|SATA|NVMe) [\d:]+|\S{1,80}): /.exec(m), s = x ? saidAs(m.slice(x[0].length), whole) : null;
    return s === null ? null : (/ /.test(x[1]) && saidAs(x[1], true) || x[1]) + ': ' + s;
  }
  // recordText: a line of a machine's record in the reader's words where one row knows all of it. Any
  // other stays as it was written: a record is not half one language and half the other.
  function recordText(m) { return HC.lang() === 'en' ? m : saidAs(m, true) || m; }
  // seeTo: a machine's see_to in the reader's words. Each part begins with what it is (manager/attached.go, attachedWord).
  function seeTo(m) {
    var en = HC.i18n.dicts.en, words = Object.keys(en).filter(function (k) { return /^see\.k\./.test(k); });
    return String(m || '').split('; ').map(function (x) {
      var k = words.filter(function (w) { return x.lastIndexOf(en[w] + ' ', 0) === 0; })[0];
      return k ? HC.t(k) + x.slice(en[k].length) : x;
    }).join(', ');
  }
  // bySentence: a text that no row knows as it is, sentence by sentence (the longest run that a row
  // knows first), each also with its first letter in the other case: the same words stand at the
  // beginning of a line and inside one. What no row knows stays as it came.
  function bySentence(m) {
    var p = m.split(/(\. |; )/), out = '';
    for (var i = 0; i < p.length; i += 2) {
      var s = null, j = p.length - 1;
      for (; s === null && j >= i; j -= 2) {
        var one = p.slice(i, j + 1).join('').replace(/\.$/, '');
        if (!one) continue;
        s = one === m ? null : saidAs(one, true) || named(one, true); // m itself was looked for already
        if (s === null) s = saidAs(one.charAt(0) === one.charAt(0).toUpperCase() ? one.charAt(0).toLowerCase() + one.slice(1) : one.charAt(0).toUpperCase() + one.slice(1), true);
      }
      if (s === null) { out += p[i] + (p[i + 1] || ''); continue; }
      i = j + 2;
      out += s + (p[i + 1] === '; ' ? ' · ' : p[i + 1] ? ' ' : '');
    }
    return out;
  }
  // plainText: a manager sentence without the words it carries for the command line ("say --force …",
  // "hcimig ctl network --dns", "PUT /api/…", "(accept-live yes)", "say which one (destination)"): the
  // console has buttons for those; and without the name of the part of hcimig, or of the setting, that
  // says it ("vmware: …").
  function plainText(m) {
    return String(m).replace(/^(?:vmware|hyperv|nutanix|scp|hci|iscsi|keep_uuid|empty_disks): (?=\S)/, '').replace(/;\s*say --[a-z-]+[^;.]*/g, '').replace(/,\s*(PUT|POST|GET|DELETE) \/api\/[^,)]*/g, '').replace(/,\s*(or )?hcimig ctl [^,)]*/g, '')
      .replace(/\s*\((accept-live|accept-role|accept-stay-behind|source-after|start-held|test-start) [^)]*\)/g, '')
      .replace(/ \((?:destination|storage_class|create_group|scp)\)(?=:|$)/g, '');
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
  // soon: a time to come, as short as it is clear: the clock, with its day where that is not today or
  // tonight ("18:00", "Thu 06:00", "3 Jan 06:00").
  function soon(t, now) {
    var x = typeof t === 'number' ? t : ms(t), h = (x - now) / 3600000;
    if (!x || h < 20) return clock(x);
    return new Date(x).toLocaleDateString(locale(), h < 144 ? { weekday: 'short' } : { day: 'numeric', month: 'short' }) + ' ' + clock(x);
  }
  // localInput: a time as a field for a date and a time takes it.
  function localInput(t) {
    var x = typeof t === 'number' ? t : ms(t), d = new Date(x);
    return !x ? '' : d.getFullYear() + '-' + pad2(d.getMonth() + 1) + '-' + pad2(d.getDate()) + 'T' + pad2(d.getHours()) + ':' + pad2(d.getMinutes());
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
  // day: the date alone.
  function day(t) { var x = ms(t); return x ? new Date(x).toLocaleDateString(HC.lang() === 'th' ? 'th-TH' : 'en-GB', { day: 'numeric', month: 'short', year: 'numeric' }) : '—'; }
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
    // net_stays: why its agent would leave it open (disks over the network, a cluster).
    return !!(j && j.net_shut) && winAgent(src) && (src.knows || []).indexOf('net-shut') >= 0 && !src.machine.net_stays;
  }
  function netShut(j, src, after) {
    after = after || sourceAfter(j);
    return (after === 'shutdown' || after === 'disconnect') && netShutReady(j, src);
  }
  // directory: what becomes of a domain controller's directory service that is
  // among the services to stop (manager/roles.go). '': it is not among them.
  // 'last': the network is shut first, and it runs until the copy has ended.
  // 'first': it is stopped before the copy, and Windows makes no shadow copy
  // set then. 'stopped': the same, only because somebody has stopped it already.
  // named: the services as they are chosen now.
  function directory(j, src, after, named) {
    var ntds = function (l) { return (l || []).some(function (n) { return n.toLowerCase() === 'ntds'; }); };
    if (!winAgent(src) || !ntds(named || stopServices(j, src))) return '';
    if (!netShut(j, src, after) || (src.knows || []).indexOf('directory-last') < 0 || (j.params || {}).shadow_set === 'off' || src.machine.no_shadow_copies) return 'first';
    if (!((j.guest_roles || {}).roles || []).some(function (r) { return r.kind === 'domain-controller' && r.state === 'stopped'; })) return 'last';
    return ntds(j.source_services_stopped) ? 'first' : 'stopped';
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
  // takesNames: the agent takes every name that a Windows service can have
  // (manager/winsource.go, winSvcName).
  function takesNames(src) { return winAgent(src) && (src.knows || []).indexOf('service-names') >= 0; }
  // svcName: a service's own name, as "sc query" or systemctl shows it.
  function svcName(n, src) {
    return (takesNames(src) ? /^[A-Za-z0-9_.$#-]([A-Za-z0-9_.$#()+@ -]{0,198}[A-Za-z0-9_.$#()+@-])?$/ : winAgent(src) ? /^[A-Za-z0-9_.$-]{1,80}$/ : /^[A-Za-z0-9_.:@\\][A-Za-z0-9_.:@\\-]{0,199}$/).test(n);
  }
  // svcOffered: the services of this machine that a person is offered to stop: those
  // that write, else those of its databases, in the order to stop them.
  function svcOffered(src) {
    var m = (src && src.machine) || {}, out = (m.stop_candidates || []).slice();
    if (!out.length) (m.roles || []).forEach(function (r) { (r.stop || []).forEach(function (n) { if (out.indexOf(n) < 0) out.push(n); }); });
    return out.filter(function (n) { return svcName(n, src); });
  }
  // svcNames takes a list of them apart as the manager does (winsource.go, namesApart):
  // a blank can be a part of a Windows service's name.
  function svcNames(text, src) {
    var known = svcOffered(src).map(function (n) { return n.toLowerCase(); }), has = function (n) { return known.indexOf(n.toLowerCase()) >= 0; };
    return String(text || '').split(/[,;\t\n\r]+/).reduce(function (out, n) {
      n = n.trim();
      var words = n.split(/\s+/).filter(Boolean);
      return out.concat(words.length > 1 && (has(n) || (takesNames(src) && !words.some(has))) ? [n] : words);
    }, []);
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
    return svcNames((j && j.params || {}).stop_services, src);
  }
  // canPause: the kinds of source whose writes hcimig can pause for the
  // final copy (the manager keeps "freeze" only for these).
  function canPause(src) {
    var m = (src && src.machine) || {};
    return (m.platform === 'linux' && !m.boot_image) || m.platform === 'vmware';
  }
  // liveVolumes: "F:, G:", what the last copy of a Windows machine read while
  // Windows wrote to it (manager/shadowlive.go, liveIn); '' for none. Without
  // those that have no letter and no folder: they mean nothing to a person.
  function liveVolumes(j) {
    return ((j && j.shadow || {}).live || []).map(function (v) { return v.split(' (')[0]; }).filter(function (v) { return v.slice(0, 4) !== '\\\\?\\'; }).join(', ');
  }
  // srcOff: a VM read through its platform is off, as far as the manager
  // knows (it says so with the migration, manager/foundoff.go; an older one
  // does not: as its reader last saw it). It may have been started since:
  // the texts for it hold in both cases.
  function srcOff(src, j) {
    if (j && typeof j.source_off === 'boolean') return j.source_off;
    return !!src && src.power === 'off' && !hasAgent(src);
  }
  // leftOff: a finished migration whose new VM was left off, because its
  // source was switched off, and was not started since.
  function leftOff(j) { return !!j && j.state === 'done' && !!j.check && j.check.state === 'off'; }
  function cutoverSteps(j, manual, agent, after, src) {
    after = after || sourceAfter(j);
    var s = [];
    // takes: what the new VM has of the source's hardware. The hardware id only when the source goes off.
    var takes = function () {
      if (j.keep_mac) s.push(manual ? 'cut.keepMac' : 'cut.keepMacSwitch');
      if (j.gets_uuid && (after === 'shutdown' || srcOff(src, j) || !!((src || {}).machine || {}).boot_image)) s.push('cut.keepUuid');
    };
    if (srcOff(src, j) && (after === 'keep' || offFirstPlatform(j, src))) {
      s.push(after === 'keep' ? 'cut.off' : after === 'shutdown' ? 'cut.offShutdown' : 'cut.offDisconnect');
      s.push('cut.final');
      takes();
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.offOutage');
      return s;
    }
    // A Linux machine its own agent reads: what is written meanwhile is read
    // again to one moment, or its writes pause for the last of it (for all of
    // it where they are not recorded: one_moment.disks).
    var lin = !!(src && src.machine && src.machine.platform === 'linux' && !src.machine.boot_image);
    var pauseAll = lin && ((j.one_moment || {}).disks || []).length > 0;
    var win = winAgent(src), frozen = !!j.freeze && (!src || !src.machine || !src.machine.platform || canPause(src));
    if (shutdownFirst(j, src, after)) {
      s.push('cut.shutdownFirst');
      s.push('cut.final');
      takes();
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.outageOff');
      return s;
    }
    if (disconnectFirst(j, src, after)) {
      s.push('cut.disconnectFirst');
      s.push(frozen ? 'cut.freeze' : 'cut.noFreeze');
      s.push('cut.final');
      takes();
      s.push(manual ? 'cut.manual' : j.start_destination ? 'cut.start' : 'cut.noStart');
      s.push('cut.outageNetOff');
      return s;
    }
    var dir = directory(j, src, after);
    if (stopServices(j, src).length > (dir === 'last' ? 1 : 0)) s.push(stopsLate(j, src) ? 'cut.lateStop' : 'cut.winStop');
    s.push(frozen ? (holdPause(j, src, after) ? 'cut.freezeHold' : pauseAll ? 'cut.freezeAll' : 'cut.freeze') : netShut(j, src, after) ? 'cut.winNetShut' : win ? (dir === 'first' ? 'cut.winApart' : 'cut.winShadow') : lin ? 'cut.linuxLive' : 'cut.noFreeze');
    s.push('cut.final');
    if (dir === 'last') s.push('cut.directoryLast');
    takes();
    if (agent) s.push(j.keep_agent ? 'cut.keepAgent' : 'cut.removeAgent');
    s.push(after === 'shutdown' ? 'cut.shutdown' : after === 'disconnect' ? 'cut.disconnect' : 'cut.noShutdown');
    if (manual) s.push('cut.manual');
    // With the source shut down or disconnected by hcimig, the new VM is
    // started when that is done (the two have one name and one set of addresses).
    else s.push(j.start_destination ? (after === 'shutdown' ? 'cut.startAfterOff' : after === 'disconnect' ? 'cut.startAfterNet' : 'cut.start') : 'cut.noStart');
    // What is written between the final copy and the source going off is lost,
    // unless its writes stay paused, or its network is shut, until then. Of a
    // Windows the step about the shadow copy says so.
    s.push(after === 'keep' ? 'cut.outage' : win || holdPause(j, src, after) || netShut(j, src, after) ? 'cut.outageFinal' : 'cut.outageLost');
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
      rows.push({ id: 'agent', state: 'bootimage' }, { id: 'snapshots', state: 'bootimage' });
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
    // Where nothing was installed on the source, there is no copy of it in the new VM.
    var g = j.guest_cleanup || null, af = n.agent_files || {};
    if (!agentless) rows.push({ id: 'guest', state: (g && g.state) || 'unknown', guest: g,
      look: !af.in_guest ? [] : [af.program, af.spool].concat(af.units || [], af.files || []).filter(Boolean)
        .concat((af.tasks || []).map(function (x) { return HC.t('clean.look.task', { name: x }); }), af.rc_local ? [HC.t('clean.look.rc', { file: af.rc_local })] : []) });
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

  // Lines the manager wrote at job creation: "preflight: ...". Of the networks only what holds for
  // those that are chosen now (net_said): the log keeps what was said of the ones before.
  function preflight(j, lines) {
    var nets = ['pfNets', 'pfUses', 'pfTags', 'pfTrunk', 'pfOne'].map(function (k) { return HC.i18n.dicts.en['ms.' + k].split('{')[0]; });
    var said = (lines || j.log || []).map(function (l) {
      var i = l.indexOf('preflight: ');
      return i >= 0 ? l.slice(i + 11) : null;
    }).filter(Boolean), none = HC.i18n.dicts.en['ms.pfNone'];
    if (!said.length) return said; // the log is not here
    // What was found later stands beside no "no problems found", and what went away leaves it.
    said = said.filter(function (x) { return x !== none && !(j.net_said && nets.some(function (n) { return x.indexOf(n) === 0; })); }).concat(j.net_said || []);
    return said.length ? said : [none];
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
  // bothAddrs: that address and, behind NAT, the one of its site's line.
  function bothAddrs(cl) { var a = claimAddr(cl); return a === cl.from ? a : a + ' (' + cl.from + ')'; }
  // causeOf: what a machine with a problem shares with others, so many can
  // be shown (and fixed) as one: the step it stopped at, the destination it
  // cannot use, the connection that must be signed in again, the collector
  // or host that reads it, or the machine that does not report.
  function causeOf(it, ctx) {
    if (it.tone !== 'bad') return '';
    var n = it.src || {}, j = it.job || {}, conn = ctx && ctx.connOf && n.via ? ctx.connOf[n.via] : '';
    if (it.claimed) return (it.claimedSilent ? 'vm-new-address:' : 'vm-claimed:') + ((j.claimed && j.claimed.from) || '');
    if (it.sessionOver) return 'pass-session-ended';
    if (it.notThrough) return 'not-through';
    if (it.planHeld) return 'plan-held';
    if (it.status === 'src-down') return 'source-off';
    if (it.status === 'src-elsewhere') return 'source-elsewhere:' + j.source_elsewhere.from;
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
    isZeroTime: isZeroTime, ms: ms, versionOlder: versionOlder, stage: stage, fits: fits, model: model, actionsFor: actionsFor, onceMore: onceMore, lateStart: lateStart, unseen: unseen, wentBack: wentBack, noStart: noStart, givenUp: givenUp, clockAsk: clockAsk, runsNoNet: runsNoNet, heldSource: heldSource, ranAgain: ranAgain, isDC: isDC, keptOnPCs: keptOnPCs, keepsDC: keepsDC, givesBack: givesBack, sourceNow: sourceNow, canGoBack: canGoBack, oldMachine: oldMachine, oldFound: oldFound, oldFirst: oldFirst, backAfter: backAfter, backByHand: backByHand,
    headline: headline, Rates: Rates, size: size, duration: duration, calmKind: calmKind, managerText: managerText, toReader: toReader, inBoth: inBoth, recordText: recordText, seeTo: seeTo, whomText: whomText, listWho: listWho, saidRows: saidRows, plainText: plainText, ago: ago, clock: clock, day: day, when: when, soon: soon, localInput: localInput, whenZoned: whenZoned, zone: zone, localTimes: localTimes,
    intervalText: intervalText, cutoverSteps: cutoverSteps, standsStill: standsStill, breaksOff: breaksOff, toDecide: toDecide, readFailed: readFailed, tellsWhat: tellsWhat, saysSource: saysSource, waitsHours: waitsHours, liveVolumes: liveVolumes, srcOff: srcOff, leftOff: leftOff, winAgent: winAgent, domainOf: domainOf, netShut: netShut, netShutReady: netShutReady, directory: directory, stopsServices: stopsServices, stopsLate: stopsLate, svcOffered: svcOffered, svcNames: svcNames, svcName: svcName, pauseHoldWanted: pauseHoldWanted, stopServices: stopServices, canPause: canPause, shutdownFirst: shutdownFirst, disconnectFirst: disconnectFirst, sourceAfter: sourceAfter, sourceChoices: sourceChoices, disconnectHint: disconnectHint, preflight: preflight, filterItems: filterItems, matchesQuery: matchesQuery, causeOf: causeOf, claimAddr: claimAddr, bothAddrs: bothAddrs, searchWords: searchWords,
    lastPass: lastPass, verifyOf: verifyOf, lastOkCopy: lastOkCopy, forecastKeys: forecastKeys, compareNames: compareNames, netSays: netSays, cardText: cardText, netNamed: netNamed, ipv4: ipv4, fewIPs: fewIPs, netFits: netFits, isManualDest: isManualDest,
    hasAgent: hasAgent, offFirst: offFirstPlatform, sourcesSay: sourcesSay, vmPutBack: vmPutBack, aPC: aPC, peopleOn: peopleOn, filesOpen: filesOpen, canRemoveAgent: canRemoveAgent, cleanupRows: cleanupRows, planned: planned, groupPlanned: groupPlanned, cutOrdered: cutOrdered, leftToDo: leftToDo, afterHours: afterHours, hoursLine: hoursLine, startsAt: startsAt, statusWord: statusWord, doneWord: doneWord
  };
})(typeof window !== 'undefined' ? window : globalThis);
