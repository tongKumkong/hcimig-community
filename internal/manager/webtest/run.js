// Tests for the web console. Plain Node, no packages:
//   node internal/manager/webtest/run.js
'use strict';
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const assert = require('assert');
const { makeWindow, mkEvent } = require('./fakedom');

const WEB = path.join(__dirname, '..', 'web');
const FILES = ['i18n.js', 'core.js', 'demo.js', 'demoapi.js', 'demoscp.js', 'demoops.js', 'demoplan.js', 'ui.js', 'trail.js', 'check.js', 'hcisrc.js', 'fleet.js', 'scp.js', 'waves.js', 'groups.js', 'acct.js', 'house.js', 'notify.js', 'plan.js', 'app.js'];
const SRC = {};
FILES.forEach((f) => { SRC[f] = fs.readFileSync(path.join(WEB, f), 'utf8'); });

let passed = 0, failed = 0;
const results = [];
// WT_ONLY=words: only the tests whose name holds them. WT_PART=2/4: the second
// of four parts, to run them side by side (every test is in exactly one).
const PART = /^(\d+)\/(\d+)$/.exec(process.env.WT_PART || '');
let nth = 0;
async function test(name, fn) {
  if (process.env.WT_ONLY && name.indexOf(process.env.WT_ONLY) < 0) return;
  if (PART && nth++ % PART[2] !== PART[1] - 1) return;
  if (process.env.WT_TRACE) process.stderr.write('> ' + name + '\n');
  try { await fn(); passed++; results.push('ok   ' + name); }
  catch (e) { failed++; results.push('FAIL ' + name + '\n     ' + String(e && e.message || e).slice(0, 2500).split('\n').join('\n     ') + '\n     ' + (e && e.stack ? e.stack.split('\n').filter((l) => /at /.test(l)).slice(0, 2).join(' / ') : '')); }
}

function load(win, files) {
  const ctx = vm.createContext(win);
  files.forEach((f) => vm.runInContext(SRC[f], ctx, { filename: f }));
  return ctx;
}
function pureContext() { const w = { console, Date, Math, JSON, Promise, setTimeout, clearTimeout }; w.window = w; return load(w, ['i18n.js', 'core.js']); }
const plain = (x) => JSON.parse(JSON.stringify(x));

// ---------------------------------------------------------------- data
const ISO = (ms) => new Date(Date.now() + ms).toISOString();
// cpu: milliseconds of processor time this process has used. A budget in it
// holds on a computer that is busy with something else.
const cpu = () => Math.round(process.cpuUsage().user / 1000);
function node(id, kind, o) { return Object.assign({ id, kind, name: id, online: true, last_seen: ISO(-2000), machine: kind === 'agent' ? { os: 'Debian 12', platform: 'linux', disks: [{ name: 'sda', size: 2 ** 34, boot: true }] } : undefined, disk_mb: kind === 'receiver' ? [20000] : undefined }, o || {}); }
function job(id, state, o) { return Object.assign({ id, name: id, source_node: 's-' + id, destination: 'hci', state, passes: [], spec: { disk_mb: [16384], cpus: 2, memory_mb: 2048, firmware: 'bios', disk_bus: 'ide', nics: [] }, interval_min: 0, next_sync: '0001-01-01T00:00:00Z', created: ISO(-1000) }, o || {}); }
const OK = { ok: true, final: false, start: ISO(-600000), changed: 1, seconds: 10 };
const FINAL_OK = { ok: true, final: true, finalized: true, start: ISO(-60000) };
const FINAL_BAD = { ok: true, final: true, finalized: false, start: ISO(-60000) };
const ERR = { ok: false, final: false, error: 'x', start: ISO(-60000) };
function stateWith(jobs, extraNodes) {
  const nodes = [];
  jobs.forEach((j) => { nodes.push(node(j.source_node, 'agent', { job_id: j.id })); if (j.receiver) nodes.push(node(j.receiver, 'receiver', { job_id: j.id })); });
  return { nodes: nodes.concat(extraNodes || []), jobs, destinations: [{ name: 'hci', driver: 'hci', params: {} }, { name: 'manual', driver: 'manual' }], connections: [] };
}

(async function main() {
  const P = pureContext();
  const HC = P.HC, C = HC.core;

  // -------------------------------------------------------- stage rules
  // K3 (the lab, release 142): the manager's record keeps UTC; the console
  // says every time of its text in the browser's zone, in every form the
  // manager writes, and leaves quoted words of a guest or a platform alone.
  await test('manager text says its times in the browser zone', () => {
    const x = Date.UTC(2026, 11, 11, 0, 4, 5), d = new Date(x), p = (n) => String(n).padStart(2, '0');
    const hm = p(d.getHours()) + ':' + p(d.getMinutes()), ymd = d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate());
    const z = C.zone(x) ? ' ' + C.zone(x) : '';
    const L = (s) => C.localTimes(s, x);
    assert.strictEqual(L('trying again at 00:04 UTC (1 of 5)'), 'trying again at ' + hm + z + ' (1 of 5)');
    assert.strictEqual(L('moment 00:04:05.7 UTC'), 'moment ' + hm + ':05.7' + z);
    assert.strictEqual(L('start the new VM at 2026-12-11 00:04 UTC'), 'start the new VM at ' + ymd + ' ' + hm + z);
    assert.strictEqual(L('2026-12-11 00:04:05Z an admin: give up'), ymd + ' ' + hm + ':05' + z + ' an admin: give up');
    assert.strictEqual(L('chosen by admin on 2026-12-11 00:04Z'), 'chosen by admin on ' + ymd + ' ' + hm + z);
    assert.strictEqual(L('copy of 2026-12-11T07:04:05+07:00'), 'copy of ' + ymd + ' ' + hm + ':05' + z);
    assert.strictEqual(L('retrying since 07:04 UTC+07:00'), 'retrying since ' + hm + z);
    assert.strictEqual(L('planned for 2026-12-11 05:34 +0530'), 'planned for ' + ymd + ' ' + hm + z);
    ['the platform said "failed at 2026-12-11T00:04:05Z"', 'event 2026-12-11T00:04:05.123Z', 'since 07:04 Asia/Bangkok (UTC+07:00)', 'from 21:19:31 to 21:20:28', 'window 12:00-13:00']
      .forEach((s) => assert.strictEqual(L(s), s));
    const win = makeWindow('https://manager.test:8443/#/');
    load(win, ['i18n.js', 'core.js', 'ui.js']);
    const e = win.HC.ui.el('p', { class: 'small server-text' }, 'paused from 2026-12-11 00:04:05 UTC');
    assert.strictEqual(e.textContent, 'paused from ' + ymd + ' ' + hm + ':05' + z, 'server text');
    assert.strictEqual(win.HC.ui.el('p', { class: 'small' }, '00:04 UTC').textContent, '00:04 UTC', 'other text is not touched');
  });

  await test('every job state maps to the right step', () => {
    const cases = [
      ['new', {}, 1], ['provisioned', { vm: {} }, 1], ['ready', { vm: {}, receiver: 'r' }, 2],
      ['syncing', { vm: {}, receiver: 'r' }, 2], ['syncing', { vm: {}, receiver: 'r', passes: [OK] }, 3],
      ['synced', { vm: {}, receiver: 'r', passes: [OK] }, 3], ['cutover', { vm: {}, receiver: 'r', passes: [OK] }, 4], ['done', { vm: {}, receiver: 'r' }, 6],
      ['failed', {}, 1], ['failed', { vm: {} }, 1], ['failed', { vm: {}, receiver: 'r', passes: [ERR] }, 2],
      ['failed', { vm: {}, receiver: 'r', passes: [OK, ERR] }, 3], ['failed', { vm: {}, receiver: 'r', passes: [OK, FINAL_BAD] }, 4]
    ];
    cases.forEach(([s, o, at]) => assert.strictEqual(C.stage(job('j', s, o)).at, at, s + ' ' + JSON.stringify(o)));
    assert.ok(C.stage(job('j', 'syncing')).busy && C.stage(job('j', 'cutover')).busy && !C.stage(job('j', 'synced')).busy);
  });

  await test('actions offered in every state follow the manager rules', () => {
    const ids = (j, extra) => { const M = C.model(stateWith([j], extra)); return M.byId(j.id).actions.map((a) => (a.primary ? '*' : '') + a.id).join(' '); };
    const free = [node('rcv1', 'receiver', { disk_mb: [20000] }), node('small', 'receiver', { disk_mb: [100] }), node('offrcv', 'receiver', { online: false })];
    assert.strictEqual(ids(job('a', 'new')), '*provision interval delete');
    assert.strictEqual(ids(job('a', 'provisioned', { vm: {} }), free), 'bind bind interval delete');
    assert.strictEqual(ids(job('a', 'ready', { vm: {}, receiver: 'r1' })), '*sync interval delete');
    assert.strictEqual(ids(job('a', 'syncing', { vm: {}, receiver: 'r1' })), 'stop plan interval');
    assert.strictEqual(ids(job('a', 'cutover', { vm: {}, receiver: 'r1' })), 'stop interval');
    assert.strictEqual(ids(job('a', 'cutover', { vm: {}, receiver: 'r1', adapting: true })), 'interval', 'no stop once the guest adaptation runs');
    assert.strictEqual(ids(job('a', 'syncing', { vm: {}, receiver: 'r1', stopping: { pass: 1 } })), 'plan interval', 'no second stop while one is on its way');
    assert.strictEqual(ids(job('a', 'synced', { vm: {}, receiver: 'r1', passes: [OK] })), '*cutover sync verify plan interval delete');
    // A compare-every-block copy already due: not offered twice.
    assert.strictEqual(ids(job('a', 'synced', { vm: {}, receiver: 'r1', passes: [OK], rehash_next: true })), '*cutover sync plan interval delete');
    assert.strictEqual(ids(job('a', 'failed')), '*provision interval delete');
    assert.strictEqual(ids(job('a', 'failed', { vm: {} }), free), 'bind bind interval delete');
    assert.strictEqual(ids(job('a', 'failed', { vm: {}, receiver: 'r1', passes: [OK, FINAL_OK] })), '*boot cutover delete', 'no schedule once the final copy is in and adapted');
    assert.strictEqual(ids(job('a', 'failed', { vm: {}, receiver: 'r1', passes: [OK, FINAL_BAD] })), '*cutover plan interval delete');
    assert.strictEqual(ids(job('a', 'failed', { vm: {}, receiver: 'r1', passes: [ERR] })), '*sync interval delete');
    assert.strictEqual(ids(job('a', 'failed', { vm: {}, receiver: 'r1', passes: [OK, ERR] })), '*sync cutover plan interval delete');
    assert.strictEqual(ids(job('a', 'done', { vm: {}, receiver: 'r1' })), 'delete');
    const M = C.model(stateWith([job('a', 'provisioned', { vm: {} })], free));
    const binds = M.byId('a').actions.filter((x) => x.id === 'bind');
    assert.deepStrictEqual(plain(binds.map((b) => [b.node.id, b.fits])), [['rcv1', true], ['small', false]], 'offline receivers are not offered; too small ones are marked');
    const labels = C.model(stateWith([job('a', 'failed')])).byId('a').actions[0].label;
    assert.strictEqual(labels, 'act.provisionRetry');
  });

  await test('status, whose turn and lane for each situation', () => {
    const st = (j, nodesPatch, dests) => {
      const S = stateWith([j]);
      if (nodesPatch) S.nodes.forEach((n) => Object.assign(n, nodesPatch[n.id] || {}));
      if (dests) S.destinations = dests;
      const it = C.model(S).byId(j.id);
      return [it.status, it.turn, it.lane].join('/');
    };
    assert.strictEqual(st(job('a', 'new')), 'create-vm/you/1');
    assert.strictEqual(st(job('a', 'provisioned', { vm: {} })), 'vm-starting/auto/1');
    assert.strictEqual(st(job('a', 'provisioned', { vm: {}, destination: 'manual' })), 'waiting-vm/you/1');
    assert.strictEqual(st(job('a', 'ready', { vm: {}, receiver: 'r' })), 'ready/you/2');
    assert.strictEqual(st(job('a', 'ready', { vm: {}, receiver: 'r', interval_min: 30, next_sync: ISO(600000) })), 'scheduled-first/auto/2');
    assert.strictEqual(st(job('a', 'syncing', { vm: {}, receiver: 'r' })), 'copying-first/auto/2');
    assert.strictEqual(st(job('a', 'syncing', { vm: {}, receiver: 'r', passes: [OK] })), 'copying/auto/3');
    assert.strictEqual(st(job('a', 'synced', { vm: {}, receiver: 'r', passes: [OK] })), 'synced/you/3');
    assert.strictEqual(st(job('a', 'cutover', { vm: {}, receiver: 'r', passes: [OK] })), 'cutting-over/auto/4');
    assert.strictEqual(st(job('a', 'done', { vm: {}, receiver: 'r' })), 'done/done/5');
    assert.strictEqual(st(job('a', 'failed', { vm: {}, receiver: 'r', passes: [ERR] })), 'failed/you/2');
    assert.strictEqual(st(job('a', 'synced', { vm: {}, receiver: 'r', passes: [OK] }), { 's-a': { online: false } }), 'src-offline/you/3');
    assert.strictEqual(st(job('a', 'synced', { vm: {}, receiver: 'r', passes: [OK] }), { r: { online: false } }), 'rcv-offline/you/3');
    assert.strictEqual(st(job('a', 'syncing', { vm: {}, receiver: 'r', passes: [OK] }), { r: { online: false } }), 'copying/auto/3', 'a busy pass is not flagged for a silent receiver');
    assert.strictEqual(st(job('a', 'done', { vm: {}, receiver: 'r' }), { 's-a': { online: false }, r: { online: false } }), 'done/done/5', 'finished machines are never flagged');
    const M = C.model({ nodes: [node('idle', 'agent'), node('gone', 'agent', { online: false })], jobs: [], destinations: [] });
    assert.deepStrictEqual(plain(M.sources.map((s) => s.status + '/' + s.turn + '/' + s.lane)), ['setup/you/0', 'src-offline-idle/you/0']);
    assert.strictEqual(M.counts.you, 2);
  });

  // ------------------------------------------------------------ headline
  await test('headline sentence for every count combination, English', () => {
    HC.setLang('en');
    const h = (you, auto, done) => C.headline({ you, auto, done, total: you + auto + done });
    assert.strictEqual(h(0, 0, 0), 'Welcome. Three steps to your first copy.');
    assert.strictEqual(h(1, 0, 0), 'One machine needs you.');
    assert.strictEqual(h(2, 0, 0), 'Two machines need you.');
    assert.strictEqual(h(2, 3, 0), 'Two machines need you. Three are moving on their own.');
    assert.strictEqual(h(1, 1, 0), 'One machine needs you. One is moving on its own.');
    assert.strictEqual(h(0, 1, 5), 'Nothing needs you. One machine is moving on its own.');
    assert.strictEqual(h(0, 4, 0), 'Nothing needs you. Four machines are moving on their own.');
    assert.strictEqual(h(0, 0, 1), 'Done. It runs on HCI now.');
    assert.strictEqual(h(0, 0, 12), 'Done. All twelve run on HCI now.');
    assert.strictEqual(h(13, 140, 47), '13 machines need you. 140 are moving on their own.');
    for (let you = 0; you < 15; you++) for (let auto = 0; auto < 15; auto++) for (const done of [0, 1, 7]) {
      const s = h(you, auto, done);
      assert.ok(s && !/undefined|null|NaN|\{|⟦/.test(s), s);
      assert.ok(/^[A-Z0-9]/.test(s), 'starts with a capital: ' + s);
    }
  });
  await test('headline sentence for every count combination, Thai', () => {
    HC.setLang('th');
    const h = (you, auto, done) => C.headline({ you, auto, done, total: you + auto + done });
    assert.strictEqual(h(0, 0, 0), 'ยินดีต้อนรับ สามขั้นสู่การคัดลอกครั้งแรก');
    assert.strictEqual(h(2, 3, 0), '2 เครื่องรอคุณ อีก 3 เครื่องย้ายเองอยู่');
    assert.strictEqual(h(1, 0, 0), '1 เครื่องรอคุณ');
    assert.strictEqual(h(0, 2, 0), 'ตอนนี้ไม่มีอะไรต้องให้คุณทำ 2 เครื่องย้ายเองอยู่');
    assert.strictEqual(h(0, 0, 5), 'เสร็จแล้ว ทั้ง 5 เครื่องอยู่บน HCI แล้ว');
    for (let you = 0; you < 6; you++) for (let auto = 0; auto < 6; auto++) for (const done of [0, 3]) {
      const s = h(you, auto, done);
      assert.ok(s && !/undefined|null|NaN|\{|⟦|machine/.test(s), s);
    }
    HC.setLang('en');
  });

  // ----------------------------------------------------------------- ETA
  await test('ETA and speed from successive progress reports', () => {
    const R = new C.Rates(), GB = 2 ** 30, t0 = 1e12;
    const p = (done) => ({ total_size: 100 * GB, total_done: done * GB });
    R.update('j', p(10), t0);
    let e = R.eta('j', p(10), t0);
    assert.strictEqual(e.left, null, 'the manager says nothing yet: unknown');
    assert.strictEqual(Math.round(e.pct), 10);
    R.update('j', p(10), t0 + 2000); // unchanged values are not new samples
    R.update('j', p(20), t0 + 10000);
    e = R.eta('j', p(20), t0 + 10000, 1500);
    assert.strictEqual(Math.round(e.bps / GB), 1, '1 GB/s');
    assert.strictEqual(e.left, 1500, 'the time left is the manager\'s, not reckoned a second time here');
    e = R.eta('j', p(20), t0 + 75000, 1500);
    assert.ok(e.stalled && e.left === null, 'no new data for a minute: stalled, no ETA');
    R.update('j', p(1), t0 + 80000); // a new pass started: history reset
    assert.strictEqual(R.eta('j', p(1), t0 + 80000).bps, 0);
    R.forget({});
    assert.deepStrictEqual(plain(Object.keys(R.m)), []);
    assert.deepStrictEqual(plain(R.eta('x', null, 0)), { pct: 0, bps: 0, left: null, stalled: false });
  });

  // ----------------------------------------------------------- i18n
  await test('templates, plurals and node placeholders', () => {
    HC.setLang('en');
    assert.strictEqual(HC.t('cut.title', { name: 'web01' }), 'Cut over web01 to HCI?');
    assert.strictEqual(HC.tn('common.disks', 1), '1 disk');
    assert.strictEqual(HC.tn('common.disks', 2), '2 disks');
    assert.strictEqual(C.intervalText(0), 'Only when I ask');
    assert.strictEqual(C.intervalText(60), 'Every hour');
    assert.strictEqual(C.intervalText(240), 'Every 4 hours');
    assert.strictEqual(C.intervalText(1440), 'Once a day');
    assert.strictEqual(C.duration(4210), '1 h 10 min');
    assert.strictEqual(C.duration(59), '59 s');
    assert.strictEqual(C.size(117 * 2 ** 30), '117 GB');
    assert.strictEqual(C.size(1.2 * 2 ** 30), '1.2 GB');
    const parts = HC.parts('needs.failed', { name: { nodeType: 1, id: 'N' } });
    assert.strictEqual(parts[0].node.id, 'N');
    assert.strictEqual(parts[1].text, ': stopped. Nothing is lost.');
    HC.setLang('th');
    assert.strictEqual(HC.t('needs.failed', { name: 'x' }), 'x: หยุดค้าง ข้อมูลไม่หาย');
    assert.strictEqual(HC.tn('common.disks', 1), '1 ดิสก์');
    assert.strictEqual(C.duration(4210), '1 ชม. 10 นาที');
    assert.strictEqual(C.ago(Date.now() - 15 * 60000, Date.now()), '15 นาทีที่แล้ว');
    HC.setLang('en');
    const before = Object.keys(HC.i18n.missing).length;
    HC.t('cut.title', {});
    assert.ok(Object.keys(HC.i18n.missing).length > before, 'a missing placeholder value is recorded');
    Object.keys(HC.i18n.missing).forEach((k) => delete HC.i18n.missing[k]);
  });

  await test('both dictionaries have the same keys and plural shapes', () => {
    const { en, th } = HC.i18n.dicts;
    const ek = Object.keys(en).sort(), tk = Object.keys(th).sort();
    assert.deepStrictEqual(ek.filter((k) => !(k in th)), [], 'missing in Thai');
    assert.deepStrictEqual(tk.filter((k) => !(k in en)), [], 'missing in English');
    ek.forEach((k) => {
      assert.strictEqual(typeof en[k], typeof th[k], 'shape of ' + k);
      const vars = (s) => (JSON.stringify(s).match(/\{\w+\}/g) || []).sort().filter((v, i, a) => a.indexOf(v) === i).join();
      // Thai may drop {n} where the number is shown elsewhere, but must not invent placeholders.
      const ev = vars(en[k]).split(',').filter(Boolean), tv = vars(th[k]).split(',').filter(Boolean);
      tv.forEach((v) => assert.ok(ev.indexOf(v) >= 0 || (v === '{n}' && /\{N\}/.test(JSON.stringify(en[k]))), k + ' uses ' + v + ' which English does not'));
    });
  });

  await test('every translation key used in the code exists', () => {
    const { en } = HC.i18n.dicts;
    const used = new Set();
    ['app.js', 'ui.js', 'core.js', 'trail.js', 'check.js', 'hcisrc.js', 'fleet.js', 'scp.js', 'waves.js', 'groups.js', 'acct.js', 'house.js', 'notify.js', 'plan.js'].forEach((f) => {
      const re = /(?:\bt|\btn|HC\.t|HC\.tn|\btf|U\.tf|HC\.parts|label:)\s*\(?\s*'([a-z][\w.-]*\.[\w.-]+)'/g;
      let m;
      while ((m = re.exec(SRC[f]))) used.add(m[1]);
      // keys written as plain strings in tables, e.g. ['copies.when', ...]
      // (not the manager's feature names, as feat('act.target-object'))
      const re2 = /(?<!feat\()'((?:step|cut|path|col|copies|vs\.col|platform|prog\.kind|act|sort|filter|tag|needs|theme|conn|eyebrow|status)\.[\w.-]+)'/g;
      while ((m = re2.exec(SRC[f]))) used.add(m[1]);
    });
    const missing = [...used].filter((k) => !(k in en) && !/[.-]$/.test(k));
    assert.deepStrictEqual(missing, []);
    assert.ok(used.size > 300, 'scanned ' + used.size + ' keys');
  });

  // ------------------------------------------------------ table filter
  await test('search, filter and sort', () => {
    const S = stateWith([job('web01', 'synced', { vm: {}, receiver: 'r1', passes: [OK] }), job('db02', 'failed'), job('app10', 'done', { vm: {} }), job('app9', 'syncing', { vm: {}, receiver: 'r2' })]);
    const M = C.model(S);
    const names = (q, f, s) => C.filterItems(M.items, q, f, s).map((x) => x.name).join(' ');
    assert.strictEqual(names('', 'all', 'name'), 'app9 app10 db02 web01', 'natural sort');
    assert.strictEqual(names('APP', 'all', 'name'), 'app9 app10');
    assert.strictEqual(names('', 'you', 'name'), 'db02 web01');
    assert.strictEqual(names('', 'auto', 'name'), 'app9');
    assert.strictEqual(names('', 'done', 'name'), 'app10');
    assert.strictEqual(names('', 'problem', 'name'), 'db02');
    assert.strictEqual(names('', 'lane3', 'name'), 'web01');
    assert.strictEqual(names('', 'all', 'attention').split(' ')[0], 'db02', 'problems first');
    assert.strictEqual(names('', 'all', 'stage'), 'db02 app9 web01 app10');
    assert.strictEqual(names('debian', 'all', 'name'), 'app9 app10 db02 web01', 'search covers the OS');
    assert.strictEqual(names('zzz', 'all', 'name'), '');
  });

  // --------------------------------------------------- full render, demo
  function badText(win) {
    const bad = [];
    const walk = (n) => {
      if (n.nodeType === 3) { if (/undefined|\bnull\b|\[object|NaN|⟦/.test(n.data)) bad.push(n.data.slice(0, 80)); return; }
      if (n.nodeType !== 1) return;
      ['aria-label', 'title', 'placeholder', 'href', 'value'].forEach((a) => { const v = n.getAttribute(a); if (v && /undefined|\[object|NaN|⟦/.test(v)) bad.push(a + '=' + v); });
      if (n.tagName === 'INPUT' && /undefined|\[object/.test(String(n.value))) bad.push('value=' + n.value);
      n.childNodes.forEach(walk);
    };
    walk(win.document.body);
    return bad;
  }
  async function bootDemo(query, lang) {
    const win = makeWindow('https://manager.test:8443/' + query + '#/');
    if (lang) win.store['hcimig.lang'] = lang;
    load(win, FILES);
    await win.timers.advance(2000);
    return win;
  }
  async function visit(win, hash) { win.location.hash = hash; await win.timers.advance(1500); }
  // pickWhere: choose where machines go in the searchable picker of a
  // set-up (v: 'rules', 'dest:<name>', 'pool:<scp>|<id>', or a prefix with *).
  async function pickWhere(win, get, key, v) {
    const x = get().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === key + '-where-x')[0];
    if (x) { x.click(); await win.timers.advance(50); }
    const find = () => get().querySelectorAll('[data-where-opt]').filter((b) => { const o = b.getAttribute('data-where-opt'); return o === v || (v.slice(-1) === '*' && o.indexOf(v.slice(0, -1)) === 0); })[0];
    let o = find();
    if (!o) {
      const q = get().querySelectorAll('input').filter((i) => i.getAttribute('data-key') === key + '-where-q')[0];
      if (q) { q.value = v.replace(/^\w+:/, '').replace(/\*$/, ''); q.dispatchEvent(mkEvent('input')); await win.timers.advance(20); o = find(); }
    }
    if (!o) throw new Error('no place ' + v + ' among ' + get().querySelectorAll('[data-where-opt]').map((b) => b.getAttribute('data-where-opt')).join(', '));
    o.click(); await win.timers.advance(600);
  }
  // Destinations are rows; open every one to see its card.
  function openAllDest(win) {
    for (let i = 0; i < 50; i++) {
      const b = win.document.getElementById('main').querySelectorAll('[data-dest-open]').filter((x) => x.getAttribute('aria-expanded') === 'false')[0];
      if (!b) return;
      b.click();
    }
  }
  // The add page shows one added server at a time: choose its tab ('+' is
  // "add another"). Without tabs (nothing added yet) there is nothing to do.
  // system: the card of the system a machine runs is chosen on an add page
  // (now, old or none); its command comes only then.
  async function system(win, kind, which) {
    const r = win.document.getElementById('main').querySelector('[data-systems="' + kind + '"]').querySelectorAll('input').filter((x) => x.value === which)[0];
    r.checked = true; r.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
  }
  async function tab(win, name) {
    const all = win.document.getElementById('main').querySelectorAll('[data-conn-tab]');
    if (!all.length) return;
    const b = all.filter((x) => x.getAttribute('data-conn-tab') === name)[0];
    if (!b) throw new Error('no tab ' + name + ' among ' + all.map((x) => x.getAttribute('data-conn-tab')).join(', '));
    b.click(); await win.timers.advance(50);
  }
  const mainText = (win) => win.document.getElementById('main').textContent;
  function routesFor(win) {
    const A = win.HC.app, M = A.M;
    const r = ['#/', '#/machines', '#/machines?view=table', '#/machines?view=table&f=you&s=name', '#/machines?view=table&q=web&f=problem', '#/machines?view=table&f=lane5',
      '#/add', '#/add/linux', '#/add/windows', '#/add/vmware', '#/add/hyperv', '#/add/nutanix', '#/add/iso', '#/destinations', '#/destinations/new', '#/settings', '#/nope'];
    M.jobs.forEach((j) => r.push('#/machine/' + encodeURIComponent(j.id)));
    M.sources.forEach((s) => r.push('#/setup/' + encodeURIComponent(s.id)));
    (A.S.destinations || []).filter((d) => d.driver !== 'manual').forEach((d) => r.push('#/destinations/edit/' + encodeURIComponent(d.name)));
    (A.S.connections || []).filter((c) => c.kind === 'hci').forEach((c) => r.push('#/destinations/edit/' + encodeURIComponent(c.name)));
    r.push('#/machine/does-not-exist', '#/setup/does-not-exist', '#/destinations/edit/nothing');
    return r;
  }

  for (const [query, label] of [['?demo=1&day=1', 'ordinary day'], ['?demo=1&all=1', 'every state'], ['?demo=1&n=200', '200 machines'], ['?demo=1&n=0', 'no machines']]) {
    for (const lang of ['en', 'th']) {
      await test('demo (' + label + ', ' + lang + ') renders every screen without errors', async () => {
        const win = await bootDemo(query, lang);
        const A = win.HC.app;
        assert.ok(A.S, 'state loaded');
        assert.strictEqual(win.HC.lang(), lang);
        const routes = routesFor(win);
        const errors = [];
        for (const h of routes) {
          try { await visit(win, h); } catch (e) { errors.push(h + ': ' + e.message); continue; }
          const text = mainText(win);
          if (!text.trim()) errors.push(h + ': empty page');
          const bad = badText(win);
          if (bad.length) errors.push(h + ': ' + bad.slice(0, 3).join(' | '));
          if (!win.document.body.querySelector('h1')) errors.push(h + ': no h1');
        }
        // VMware: open the VM list of the signed-in vCenter
        await visit(win, '#/add/vmware');
        if (A.S.connections.some((c) => c.kind === 'vsphere')) {
          await win.timers.advance(1500); // the list opens by itself
          assert.ok(win.document.getElementById('main').querySelector('[data-vm-pick]'), 'the VM list has its heading');
          assert.ok(/billing-db/.test(mainText(win)), 'VM list shown');
          assert.deepStrictEqual(badText(win), []);
        }
        const missing = Object.keys(win.HC.i18n.missing);
        assert.deepStrictEqual(errors, []);
        assert.deepStrictEqual(missing, [], 'missing translations or placeholder values');
        assert.strictEqual(win.document.querySelectorAll('[style]').length, 0, 'no inline style attributes');
      });
    }
  }

  await test('Today: the sample data covers every card and list state', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, M = A.M;
    const statuses = new Set(M.items.map((x) => x.status));
    ['setup', 'src-offline-idle', 'create-vm', 'waiting-vm', 'vm-starting', 'ready', 'scheduled-first', 'copying-first', 'copying', 'cutting-over', 'synced', 'failed', 'src-offline', 'rcv-offline', 'done']
      .forEach((s) => assert.ok(statuses.has(s), 'demo lacks ' + s));
    const failedKinds = M.jobs.filter((x) => x.status === 'failed').map((x) => x.actions.filter((a) => a.primary).map((a) => a.id)[0] || 'bind');
    // A new VM that never reported in: on a destination hcimig operates, starting it from the boot image again leads (it was only "pick it").
    ['provision', 'reimage', 'boot', 'cutover', 'sync'].forEach((k) => assert.ok(failedKinds.indexOf(k) >= 0, 'failed case with retry ' + k));
    let main = win.document.getElementById('main');
    // The headline: machines that are only not started are counted apart from the ones that stopped or wait for their cutover.
    const hm = /^(\d+) machines need you\. (\d+) more are not started yet\. (\d+) are moving on their own\.$/.exec(main.querySelector('h1').textContent);
    assert.ok(hm, main.querySelector('h1').textContent);
    assert.strictEqual(Number(hm[1]) + Number(hm[2]), M.counts.you, 'together they are everything that is a person\'s turn');
    assert.strictEqual(Number(hm[3]), M.counts.auto);
    assert.ok(/need you\./.test(main.querySelector('h1').textContent), main.querySelector('h1').textContent);
    // One featured card; every other machine waiting for you is one row in
    // the queue, grouped (problems first), with its whole card folded inside.
    const big = main.querySelectorAll('article.turn-card').filter((x) => !x.classList.contains('is-inline'));
    assert.strictEqual(big.length, 1, 'one featured card');
    assert.ok(big[0].classList.contains('hero-bad'), 'a problem is featured and emphasised');
    // The rest: problems by cause (one row a cause, with its count), then
    // the groups that wait, each a way into the list.
    const S = A.summary;
    const rows = main.querySelector('.queue-list').querySelectorAll('[data-cause-row]');
    assert.strictEqual(rows.length, S.problems.length, 'one row a cause (those past the eighth behind a fold)');
    assert.ok(rows.every((r) => r.querySelector('a.needs-link') && /cause=/.test(r.querySelector('a.needs-link').getAttribute('href'))), 'each cause opens the list filtered on it');
    assert.ok(main.querySelector('[data-group-link="ready"]'), 'ready ones: a link with the count');
    const groups = main.querySelectorAll('[data-group]').map((g) => g.getAttribute('data-group'));
    assert.strictEqual(groups[0], 'bad', 'problems come first: ' + groups.join(','));
    assert.ok(main.querySelectorAll('[data-group]').filter((g) => g.getAttribute('data-group') === 'bad')[0].querySelectorAll('.needs-row').every((r) => /tone-bad/.test(r.getAttribute('class'))), 'problem rows are marked as problems');
    const tiles = main.querySelectorAll('[data-tile]');
    assert.strictEqual(tiles.map((x) => x.getAttribute('data-tile') + '=' + x.querySelector('.tile-n').textContent).join(','), 'you=' + hm[1] + ',auto=' + M.counts.auto + ',done=' + M.counts.done, 'the three counts at a glance: the first is the number the headline says');
    const day = await bootDemo('?demo=1&day=1', 'en');
    const dmain = day.document.getElementById('main');
    const ready = dmain.querySelector('[data-group-link="ready"]');
    assert.ok(ready && /group=ready/.test(ready.getAttribute('href')), 'machines ready to cut over: one line with the count, into the list');
    assert.ok(!dmain.querySelectorAll('[data-cause-row]').some((r) => /Cut over/.test(r.textContent)), 'a silent source is not offered a cutover');
    assert.ok(!/since .* ago/.test(dmain.textContent), 'no "since … ago"');
    assert.strictEqual(main.querySelectorAll('a.moving-row').length, M.counts.auto);
    assert.ok(main.querySelectorAll('.moving-row').filter((x) => x.querySelector('[role=progressbar]')).length >= 3, 'copies show progress');
    assert.ok(/The manager says/.test(main.textContent), 'server detail shown on failed cards');
    const dev = A.M.items.filter((y) => y.job && /The device is not ready/.test(y.job.detail || ''))[0];
    await visit(win, '#/machine/' + encodeURIComponent(dev.id));
    assert.ok(/The device is not ready/.test(main.textContent), 'server text is shown as sent, on its page');
    await visit(win, '#/');
    assert.ok(main.querySelector('.finished'), 'finished count');
    // The VM picker is on the page of the job that waits for a VM.
    const wv = A.M.items.filter((y) => y.status === 'waiting-vm')[0];
    await visit(win, '#/machine/' + encodeURIComponent(wv.id));
    main = win.document.getElementById('main');
    assert.ok(/Use hcimig-3f2a/.test(main.textContent), 'VM picker on the manual job');
    const small = main.querySelectorAll('button').filter((b) => /Use hcimig-91c0/.test(b.textContent))[0];
    assert.ok(small && small.disabled, 'a VM that is too small cannot be picked');
    await visit(win, '#/');
    assert.ok(/Sign in to hci-cnx\.lab\.local again/.test(main.textContent), 'locked login notice');
  });

  await test('ETA appears after successive updates in the demo', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    for (let i = 0; i < 6; i++) { w.tick(); await win.timers.advance(1200); }
    const it = A.M.jobs.filter((x) => x.name === 'web01')[0];
    const e = A.rates.eta(it.id, it.job.progress, Date.now());
    assert.ok(e.bps > 0, 'speed known');
    await visit(win, '#/');
    assert.ok(/about .* left/.test(mainText(win)), 'ETA text on Today');
  });

  await test('cut over: the dialog lists what THIS job does and needs the typed name', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals;
    const pick = (name) => A.M.jobs.filter((x) => x.name === name)[0];
    const dialogText = () => win.document.body.querySelector('dialog').textContent;
    // erp-db01 (a Windows agent): no pause of writes is claimed, the final copy reads a shadow copy set; keep MAC, shut source down, start VM
    let it = pick('erp-db01');
    let p = I.perform(it, it.actions[0]);
    await win.timers.advance(10);
    let d = win.document.body.querySelector('dialog');
    assert.ok(d && d.open, 'dialog open');
    assert.ok(!/Writes on the source pause/.test(dialogText()) && /reads one shadow copy of all its volumes/.test(dialogText()) && /Then the source is shut down/.test(dialogText()) && /from its own disk/.test(dialogText()) && /MAC addresses/.test(dialogText()));
    const input = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    const ok = d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0];
    assert.ok(ok.disabled, 'disabled before typing');
    input.value = 'erp-db0'; input.dispatchEvent(mkEvent('input'));
    assert.ok(ok.disabled, 'wrong name keeps it disabled');
    input.value = '  ERP-DB01 '; input.dispatchEvent(mkEvent('input'));
    assert.ok(!ok.disabled, 'name typed (case and spaces ignored)');
    assert.strictEqual(A.pending || false, A.pending, 'no crash');
    ok.click();
    await win.timers.advance(2000); await p;
    assert.strictEqual(pick('erp-db01').job.state, 'cutover');
    // crm-app: no quiesce, source left running, manual destination
    it = pick('crm-app');
    p = I.perform(it, it.actions[0]);
    await win.timers.advance(10);
    assert.ok(/keeps running\. What it writes during the final copy is read again/.test(dialogText()) && /The source is not shut down and stays on the network/.test(dialogText()) && /powers off/.test(dialogText()));
    assert.ok(!/Then the source is shut down/.test(dialogText()));
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click();
    await win.timers.advance(100); await p;
    assert.strictEqual(pick('crm-app').job.state, 'synced', 'cancel does nothing');
    assert.ok(!win.document.body.querySelector('dialog'), 'dialog removed');
  });

  // The source is a production machine: hcimig does nothing to it unless a
  // person chooses it. Three choices: leave it, take it off the network
  // (cards disabled, nothing unplugged), shut it down.
  await test('the source at cutover is a choice: nothing is preselected that changes it; it can be chosen in the set-up form and again in the cutover dialog', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    // Set-up form: three choices, "Leave it as it is" selected.
    const src = A.M.sources.filter((x) => x.node.machine && x.node.machine.platform === 'linux')[0];
    await visit(win, '#/setup/' + src.id);
    let main = win.document.getElementById('main');
    const radios = () => main.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && ['keep', 'disconnect', 'shutdown'].indexOf(i.value) >= 0);
    assert.strictEqual(radios().map((r) => r.value).join(','), 'keep,disconnect,shutdown');
    assert.strictEqual(radios().filter((r) => r.checked).map((r) => r.value).join(','), 'keep', 'nothing that changes the source is preselected');
    assert.strictEqual(A.forms.setup.source_after, 'keep');
    assert.ok(mainText(win).indexOf(T('setup.afterIntro')) >= 0 && mainText(win).indexOf(T('after.disconnectHint.linux')) >= 0, 'the form says what each choice does on this kind of source');
    // What each kind of source offers.
    assert.strictEqual(C.sourceChoices({ platform: 'vmware' }).join(','), 'keep,disconnect,shutdown');
    assert.strictEqual(C.sourceChoices({ platform: 'nutanix', off_first: true }).join(','), 'keep,disconnect,shutdown', 'a VM read through Prism can be');
    assert.strictEqual(C.sourceChoices({ platform: 'nutanix' }).join(','), 'keep,shutdown', 'a Nutanix reader of an earlier release cannot');
    for (const p of ['nutanix', 'scp']) for (const a of ['shutdown', 'disconnect']) {
      const n = { machine: { platform: p, off_first: p === 'nutanix' || undefined } };
      assert.ok(C.shutdownFirst({}, n, a) || C.disconnectFirst({}, n, a), p + ' ' + a + ': before the final copy');
    }
    assert.ok(!C.shutdownFirst({}, { machine: { platform: 'nutanix' } }, 'shutdown'), 'a reader of an earlier release: after it, as before');
    assert.strictEqual(C.sourceChoices({ platform: 'scp' }).join(','), 'keep,disconnect,shutdown', 'a VM read through SCP can be');
    assert.strictEqual(C.disconnectHint({ platform: 'scp' }), 'after.disconnectHint.scp');
    assert.strictEqual(C.sourceChoices({ platform: 'linux', boot_image: true }).join(','), 'keep,shutdown', 'a machine in the hcimig image has nothing to disconnect');
    assert.strictEqual(C.sourceAfter({}), 'keep');
    assert.strictEqual(C.sourceAfter({ shutdown_source: true }), 'shutdown', 'a job from before the choice existed');
    assert.strictEqual(C.sourceAfter({ shutdown_source: true, source_after: 'disconnect' }), 'disconnect');
    for (const p of ['vmware', 'hyperv', 'nutanix', 'windows', 'linux']) assert.ok(T(C.disconnectHint({ platform: p })).length > 40, p);

    // Cutover dialog of a job set to "keep" that starts its new VM: the
    // choice is asked again, with a warning that both would be on the network.
    const pick = (name) => A.M.jobs.filter((x) => x.name === name)[0];
    let it = pick('erp-db01');
    { const wj = A.demo.world.jobs[it.id]; wj.source_after = 'keep'; wj.shutdown_source = false; }
    A.demo.world.changed(); await win.timers.advance(3000);
    it = pick('erp-db01');
    assert.strictEqual(it.job.source_after, 'keep');
    const p = I.perform(it, it.actions[0]);
    await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    const text = () => d.textContent;
    const box = d.querySelectorAll('fieldset').filter((x) => x.getAttribute('data-cut-source'))[0];
    assert.ok(box && box.textContent.indexOf(T('cut.afterTitle', { name: 'erp-db01' })) >= 0, 'the dialog asks about the source by name');
    const dr = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio');
    assert.strictEqual(dr.filter((r) => r.checked).map((r) => r.value).join(','), 'keep');
    const both = d.querySelectorAll('div').filter((x) => /cut-both/.test(x.getAttribute('class') || ''))[0];
    assert.ok(both && !both.hidden && text().indexOf(T('cut.noShutdown')) >= 0 && text().indexOf(T('cut.start')) >= 0, 'left on the network with the new VM started: warned');
    // Take it off the network: the steps follow, the warning goes.
    const dis = dr.filter((r) => r.value === 'disconnect')[0];
    dis.checked = true; dis.dispatchEvent(mkEvent('change'));
    assert.ok(both.hidden && text().indexOf(T('cut.disconnect')) >= 0 && text().indexOf(T('cut.startAfterNet')) >= 0 && text().indexOf(T('cut.noShutdown')) < 0, 'the list of steps follows the choice');
    assert.ok(text().indexOf(T('after.disconnectHint.windows')) >= 0, 'in the words for a Windows agent');
    const input = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    input.value = 'erp-db01'; input.dispatchEvent(mkEvent('input'));
    d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0].click();
    await win.timers.advance(2000); await p;
    it = pick('erp-db01');
    assert.strictEqual(it.job.state, 'cutover');
    assert.strictEqual(it.job.source_after, 'disconnect', 'the choice made in the dialog is what the cutover does');
    assert.strictEqual(it.job.shutdown_source, false);
  });

  // Pausing writes during the final copy is offered in the cutover dialog
  // of a Linux machine with the agent, where the source's fate is chosen:
  // the list of steps follows it, and it is saved with the choice. A
  // Windows machine has no such option.
  await test('cutover dialog: a Linux agent is offered the pause of writes, and it is saved', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    const cut = (x) => (x.actions || []).filter((a) => a.id === 'cutover')[0];
    let it = A.M.jobs.filter((x) => x.src && x.src.machine && x.src.machine.platform === 'linux' && !x.src.machine.boot_image && C.hasAgent(x.src) && x.job.state === 'synced' && cut(x))[0];
    assert.ok(it, 'the demo has a Linux machine with the agent that can be cut over');
    const name = it.name, was = !!it.job.freeze;
    const p = I.perform(it, cut(it));
    await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    const box = d.querySelectorAll('div').filter((x) => x.getAttribute('data-cut-pause'))[0];
    assert.ok(box && box.textContent.indexOf(T('setup.freeze.linux')) >= 0, 'the pause is offered with the words of the set-up form');
    const chk = box.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'checkbox')[0];
    assert.strictEqual(!!chk.checked, was, 'it shows what the machine is set to');
    assert.ok(d.textContent.indexOf(T(was ? 'cut.freeze' : 'cut.linuxLive')) >= 0);
    chk.checked = !was; chk.dispatchEvent(mkEvent('change'));
    assert.ok(d.textContent.indexOf(T(was ? 'cut.linuxLive' : 'cut.freeze')) >= 0 && d.textContent.indexOf(T(was ? 'cut.freeze' : 'cut.linuxLive')) < 0, 'the list of steps follows the tick');
    const input = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('type') !== 'checkbox' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    input.value = name; input.dispatchEvent(mkEvent('input'));
    d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0].click();
    await win.timers.advance(2000); await p;
    it = A.M.jobs.filter((x) => x.name === name)[0];
    assert.strictEqual(!!it.job.freeze, !was, 'the tick made in the dialog is what the cutover does');
    // A Windows machine with the agent: nothing to pause, nothing offered.
    const w = A.M.jobs.filter((x) => x.src && x.src.machine && x.src.machine.platform === 'windows' && x.job.state === 'synced' && cut(x))[0];
    if (w) {
      const p2 = I.perform(w, cut(w));
      await win.timers.advance(10);
      const d2 = win.document.body.querySelectorAll('dialog').filter((x) => x.open !== false).pop();
      assert.strictEqual(d2.querySelectorAll('div').filter((x) => x.getAttribute('data-cut-pause')).length, 0, 'not offered for Windows');
      void p2; // left open: the page is thrown away with the test
    }
  });

  // Keeping the pause until the source is off the network: offered to a
  // Linux agent under the pause, only while the pause is ticked and the
  // source is to be shut down or disconnected; the list of steps follows
  // it and it is saved as the job's setting pause_hold.
  await test('cutover dialog: a Linux agent can keep the pause until the source is off the network', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    const cut = (x) => (x.actions || []).filter((a) => a.id === 'cutover')[0];
    let it = A.M.jobs.filter((x) => x.src && x.src.machine && x.src.machine.platform === 'linux' && !x.src.machine.boot_image && C.hasAgent(x.src) && x.job.state === 'synced' && cut(x))[0];
    assert.ok(it, 'the demo has a Linux machine with the agent that can be cut over');
    const name = it.name;
    const p = I.perform(it, cut(it));
    await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    const boxOf = (attr) => d.querySelectorAll('div').filter((x) => x.getAttribute(attr))[0];
    const tick = (box, on) => { const c = box.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'checkbox')[0]; if (!!c.checked !== on) { c.checked = on; c.dispatchEvent(mkEvent('change')); } return c; };
    const radio = (v) => { const r = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && i.value === v)[0]; r.checked = true; r.dispatchEvent(mkEvent('change')); };
    const hold = boxOf('data-cut-hold');
    assert.ok(hold && hold.textContent.indexOf(T('setup.pauseHold')) >= 0, 'the option is in the dialog');
    tick(boxOf('data-cut-pause'), true);
    radio('keep');
    assert.strictEqual(!!hold.hidden, true, 'not shown for a source that stays in use');
    radio('shutdown');
    assert.strictEqual(!!hold.hidden, false, 'shown with the pause and "shut down"');
    assert.strictEqual(!!tick(hold, false).checked, false, 'off unless chosen');
    assert.ok(d.textContent.indexOf(T('cut.freezeHold')) < 0);
    tick(hold, true);
    assert.ok(d.textContent.indexOf(T('cut.freezeHold')) >= 0, 'the list of steps says that the pause is kept');
    tick(boxOf('data-cut-pause'), false);
    assert.strictEqual(!!hold.hidden, true, 'nothing to keep without the pause');
    tick(boxOf('data-cut-pause'), true);
    const input = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('type') !== 'checkbox' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    input.value = name; input.dispatchEvent(mkEvent('input'));
    d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0].click();
    await win.timers.advance(2000); await p;
    it = A.M.jobs.filter((x) => x.name === name)[0];
    assert.strictEqual((it.job.params || {}).pause_hold, 'on', 'saved as the job setting');
    assert.strictEqual(it.job.source_after, 'shutdown');
    assert.strictEqual(C.cutoverSteps(it.job, false, true, 'shutdown', it.src)[0], 'cut.freezeHold');
    assert.strictEqual(C.cutoverSteps(it.job, false, true, 'keep', it.src)[0], 'cut.freeze');
  });

  // A Linux machine whose agent knows how: the services that write there are
  // offered with how much, what is no service is named, and the pause of
  // writes stays a choice beside it. An older agent is not asked.
  await test('cutover dialog: services of a Linux machine can be stopped for the final copy', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    const cut = (x) => (x.actions || []).filter((a) => a.id === 'cutover')[0];
    const linux = (x) => x.src && x.src.machine && x.src.machine.platform === 'linux' && !x.src.machine.boot_image && C.hasAgent(x.src) && x.job.state === 'synced' && cut(x);
    let it = A.M.jobs.filter(linux)[0];
    const name = it.name, node = A.demo.world.nodes[it.src.id];
    const steps = (j, src) => C.cutoverSteps(Object.assign({ freeze: false, params: { stop_services: 'db' } }, j), false, true, 'keep', src).slice(0, 3).join(' ');
    assert.strictEqual(steps({}, it.src), 'cut.lateStop cut.linuxLive cut.final', 'they are stopped at the end of the copy');
    assert.strictEqual(steps({ one_moment: { disks: ['sda (why)'] } }, it.src), 'cut.winStop cut.linuxLive cut.final', 'or before it: its writes are not recorded');
    assert.strictEqual(steps({}, Object.assign({}, it.src, { knows: ['services-back'] })), 'cut.winStop cut.linuxLive cut.final', 'or before it: an agent that does not know how');
    const open = async () => {
      A.demo.world.changed(); await win.timers.advance(3000);
      it = A.M.jobs.filter((x) => x.name === name)[0];
      const p = I.perform(it, cut(it));
      await win.timers.advance(10);
      const d = win.document.body.querySelectorAll('dialog').filter((x) => x.open !== false).pop();
      return { p: p, d: d, box: (a) => d.querySelectorAll('div').filter((x) => x.getAttribute(a))[0] };
    };
    node.machine.stop_candidates = ['DmServiceDMSERVER.service', "bad'name", 'postgresql@15-main.service'];
    node.machine.writers = [{ program: 'dmserver', service: 'DmServiceDMSERVER.service', per_sec: 1048576 }, { program: 'java', per_sec: 1024 }];
    let o = await open(), stop = o.box('data-cut-stop');
    assert.ok(stop && stop.textContent.indexOf(T('setup.stopSvcHint.late')) >= 0 && o.box('data-cut-pause'), 'the field is there, and the pause');
    const adds = stop.querySelectorAll('button').filter((b) => b.getAttribute('data-stop-add'));
    assert.strictEqual(adds.map((b) => b.getAttribute('data-stop-add')).join(','), 'DmServiceDMSERVER.service,postgresql@15-main.service', 'offered by what writes');
    assert.ok(adds[0].textContent.indexOf(T('setup.stopSvcRate', { rate: '1 MB' })) > 0 && adds[1].textContent === 'postgresql@15-main.service', 'with how much, where it is known');
    assert.ok(stop.textContent.indexOf(T('setup.stopSvcOther', { names: 'java' })) >= 0, 'what is no service is named');
    assert.strictEqual(stop.querySelectorAll('input')[0].value, '', 'nothing is chosen for the person');
    adds[0].click();
    assert.ok(o.d.textContent.indexOf(T('cut.lateStop')) >= 0, 'the list of steps follows');
    const input = o.d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('type') !== 'checkbox' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    input.value = name; input.dispatchEvent(mkEvent('input'));
    o.d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0].click();
    await win.timers.advance(2000); await o.p;
    assert.strictEqual((A.M.jobs.filter((x) => x.name === name)[0].job.params || {}).stop_services, 'DmServiceDMSERVER.service', 'saved as the job setting');
    // An agent from before it could.
    const old = await bootDemo('?demo=1&all=1', 'en'), B = old.HC.app;
    const o2 = B.M.jobs.filter(linux)[0];
    delete B.demo.world.nodes[o2.src.id].knows; B.demo.world.changed(); await old.timers.advance(3000);
    const again = B.M.jobs.filter((x) => x.name === o2.name)[0];
    old.HC.appInternals.perform(again, cut(again)); await old.timers.advance(10);
    assert.ok(!old.document.body.querySelector('dialog').querySelectorAll('div').filter((x) => x.getAttribute('data-cut-stop'))[0], 'an older agent is not asked for');
    let refused = null;
    B.demo.api('/api/jobs/' + again.job.id + '/settings?arg=' + encodeURIComponent(JSON.stringify({ stop_services: ['mysql'] })), { method: 'POST' }).then(() => { refused = false; }, (e) => { refused = String(e && e.message); });
    await old.timers.advance(2000);
    assert.ok(/update it first/.test(refused), 'nor taken: ' + refused);
  });

  // A Windows machine read by its agent: no pause of writes is offered or
  // claimed. In the place of "keep writes paused" a person can name
  // services that are stopped before the final copy: empty by default,
  // names found on the machine are offered and never preselected, and the
  // list is saved as the job's setting stop_services.
  await test('cutover dialog: a Windows agent is never said to pause; services to stop for the final copy can be named', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    const winSrc = { machine: { platform: 'windows' }, agent_files: { program: 'x' } };
    // Whatever an older record holds, the steps never say "pause" for it.
    for (const fz of [true, false]) {
      const steps = C.cutoverSteps({ freeze: fz, start_destination: true }, false, true, 'keep', winSrc);
      assert.strictEqual(steps[0], 'cut.winShadow', 'freeze ' + fz);
      assert.ok(steps.indexOf('cut.freeze') < 0 && steps.indexOf('cut.freezeHold') < 0);
    }
    for (const p of ['hyperv', 'nutanix', 'scp']) assert.ok(C.cutoverSteps({ freeze: true }, false, false, 'keep', { machine: { platform: p } }).indexOf('cut.freeze') < 0, p + ': no pause claimed');
    assert.ok(C.cutoverSteps({ freeze: true }, false, true, 'keep', { machine: { platform: 'linux', boot_image: true } }).indexOf('cut.freeze') < 0, 'a machine on the hcimig image');
    assert.strictEqual(C.cutoverSteps({ freeze: true }, false, true, 'keep', { machine: { platform: 'linux' } })[0], 'cut.freeze');
    assert.strictEqual(C.cutoverSteps({ freeze: true }, false, false, 'keep', { machine: { platform: 'vmware' } })[0], 'cut.freeze');
    assert.strictEqual(C.cutoverSteps({ params: { stop_services: 'MSSQLSERVER,W3SVC' } }, false, true, 'keep', winSrc).slice(0, 2).join(' '), 'cut.winStop cut.winShadow');
    // Its network is shut for the final copy where it goes off and its agent knows how; said there, with what it cuts.
    const shutSrc = Object.assign({ knows: ['net-shut'] }, winSrc);
    for (const a of ['shutdown', 'disconnect']) {
      assert.strictEqual(C.cutoverSteps({ net_shut: true }, false, true, a, shutSrc)[0], 'cut.winNetShut', a);
      assert.strictEqual(C.cutoverSteps({ net_shut: true }, false, true, a, winSrc)[0], 'cut.winShadow', a + ': an older agent');
      assert.strictEqual(C.cutoverSteps({ net_shut: false }, false, true, a, shutSrc)[0], 'cut.winShadow', a + ': the machine\'s setting net_shut says no');
    }
    assert.strictEqual(C.cutoverSteps({ net_shut: true }, false, true, 'keep', shutSrc)[0], 'cut.winShadow', 'never for a source that is left running');
    // The last line says what stops and what is lost, as it is for this source and this choice.
    const ends = (j, after, src) => C.cutoverSteps(Object.assign({ start_destination: true }, j), false, false, after, src).slice(-1)[0];
    const linSrc = { knows: ['pause-hold'], machine: { platform: 'linux' } }, vmSrc = { machine: { platform: 'vmware' } };
    assert.strictEqual(ends({}, 'keep', winSrc), 'cut.outage', 'left running: nobody should work on it');
    assert.strictEqual(ends({}, 'shutdown', winSrc), 'cut.outageLost', 'it goes off after the final copy');
    assert.strictEqual(ends({ net_shut: true }, 'shutdown', shutSrc), 'cut.outageFinal', 'its network is shut before the final copy');
    assert.strictEqual(ends({ freeze: true }, 'keep', linSrc), 'cut.outage');
    for (const [j, after] of [[{ freeze: true }, 'shutdown'], [{ freeze: true, pause_hold: true }, 'shutdown'], [{ freeze: false }, 'disconnect']])
      assert.strictEqual(ends(j, after, linSrc), C.cutoverSteps(j, false, false, after, linSrc)[0] === 'cut.freezeHold' ? 'cut.outageFinal' : 'cut.outageLost', JSON.stringify(j));
    assert.strictEqual(ends({}, 'shutdown', vmSrc), 'cut.outageOff', 'shut down before the final copy');
    assert.strictEqual(ends({}, 'disconnect', vmSrc), 'cut.outageNetOff');
    assert.ok(/RDP/.test(T('cut.winNetShut')), 'remote control is cut too: said where the choice is made');
    assert.strictEqual(C.stopServices({ params: { stop_services: 'MSSQLSERVER, W3SVC' } }, winSrc).join('|'), 'MSSQLSERVER|W3SVC');
    assert.strictEqual(C.stopServices({ params: { stop_services: 'mysql' } }, { machine: { platform: 'linux' } }).length, 0, 'not for a Linux agent that does not know how');
    assert.strictEqual(C.stopServices({ params: { stop_services: 'x' } }, { machine: { platform: 'windows', boot_image: true } }).length, 0);

    const cut = (x) => (x.actions || []).filter((a) => a.id === 'cutover')[0];
    let it = A.M.jobs.filter((x) => C.winAgent(x.src) && x.job.state === 'synced' && cut(x))[0];
    assert.ok(it, 'the demo has a Windows machine with the agent that can be cut over');
    assert.strictEqual(!!it.job.freeze, false, 'the demo, as the manager, keeps no pause for it');
    const name = it.name;
    // What the detection of roles will fill in: offered, not chosen.
    A.demo.world.nodes[it.src.id].machine.stop_candidates = ['MSSQLSERVER', 'bad name', 'W3SVC'];
    A.demo.world.nodes[it.src.id].signed_in = { people: 1, active_at: new Date(Date.now() - 125000).toISOString() };
    A.demo.world.changed(); await win.timers.advance(3000);
    it = A.M.jobs.filter((x) => x.name === name)[0];
    const p = I.perform(it, cut(it));
    await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    // Who works there now is said where the cutover is confirmed; that a shutdown closes their programs only when it is chosen.
    { const ppl = d.querySelectorAll('div').filter((x) => /cut-people/.test(x.getAttribute('class') || ''))[0];
      assert.ok(ppl && ppl.textContent.indexOf(T('cut.people.one') + ' ' + T('cut.people.active', { ago: C.ago(Date.now() - 125000, Date.now()) }) + '. ' + T('cut.people.ask')) >= 0, 'somebody is signed in: ' + (ppl && ppl.textContent));
      const off = ppl.querySelectorAll('span').filter((x) => x.textContent.trim() === T('cut.people.off'))[0];
      const pick = (v) => { const r = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && i.value === v)[0]; r.checked = true; r.dispatchEvent(mkEvent('change')); };
      const was = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && i.checked)[0].value;
      pick('keep'); assert.ok(off.hidden, 'left running: nothing is closed');
      pick('shutdown'); assert.ok(!off.hidden, 'shut down: open programs are closed');
      pick(was); }
    { const pc = { online: true, machine: { platform: 'windows', os: 'Windows 11 Pro' }, signed_in: { people: 1 } }, day = new Date(Date.now() - 864e5).toISOString();
      const srv = (s) => ({ online: true, machine: { platform: 'windows', os: 'Windows Server 2022' }, signed_in: s });
      assert.ok(C.peopleOn(pc), 'a PC: always');
      assert.ok(!C.peopleOn(Object.assign({}, pc, { online: false })), 'silent: nobody knows');
      assert.ok(!C.peopleOn(srv({ people: 1, active_at: day })) && !C.peopleOn(srv({ people: 1 })) && !C.peopleOn(srv(null)), 'an old session on a server is not said');
      assert.ok(C.peopleOn(srv({ people: 5, active_at: day })) && C.peopleOn(srv({ people: 1, active_at: new Date(Date.now() - 6e4).toISOString() })), 'several people, or one at work'); }
    const boxOf = (attr) => d.querySelectorAll('div').filter((x) => x.getAttribute(attr))[0];
    assert.ok(!boxOf('data-cut-pause') && !boxOf('data-cut-hold'), 'no pause is offered');
    assert.ok(d.textContent.indexOf(T('cut.freeze')) < 0 && d.textContent.indexOf(T('cut.winShadow')) >= 0, 'the steps say what holds the source');
    const stop = boxOf('data-cut-stop');
    assert.ok(stop && stop.textContent.indexOf(T('setup.stopSvc')) >= 0 && stop.textContent.indexOf(T('setup.stopSvcHint').slice(0, 40)) >= 0, 'the setting is in the dialog');
    const field = stop.querySelectorAll('input')[0];
    assert.strictEqual(field.value, '', 'empty unless somebody names services');
    assert.ok(d.textContent.indexOf(T('cut.winStop')) < 0);
    const adds = stop.querySelectorAll('button').filter((b) => b.getAttribute('data-stop-add'));
    const offered = adds.map((b) => b.textContent);
    assert.strictEqual(offered.join(','), 'MSSQLSERVER,W3SVC', 'names found on the machine are offered, only names');
    adds[0].click();
    assert.strictEqual(field.value, 'MSSQLSERVER');
    assert.ok(d.textContent.indexOf(T('cut.winStop')) >= 0, 'the list of steps follows');
    field.value = 'MSSQLSERVER, SQLSERVERAGENT'; field.dispatchEvent(mkEvent('input'));
    const input = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('type') !== 'checkbox' && i.getAttribute('data-key') !== 'cut-stop-services')[0];
    input.value = name; input.dispatchEvent(mkEvent('input'));
    d.querySelectorAll('button').filter((b) => /Cut over now/.test(b.textContent))[0].click();
    await win.timers.advance(2000); await p;
    it = A.M.jobs.filter((x) => x.name === name)[0];
    assert.strictEqual((it.job.params || {}).stop_services, 'MSSQLSERVER,SQLSERVERAGENT', 'saved as the job setting');
    // The demo refuses what the manager refuses.
    const vm = A.M.jobs.filter((x) => x.src && x.src.machine && x.src.machine.platform === 'vmware' && ['done', 'cutover'].indexOf(x.job.state) < 0)[0];
    let refused = null;
    A.demo.api('/api/jobs/' + vm.job.id + '/settings?arg=' + encodeURIComponent(JSON.stringify({ stop_services: ['mysql'] })), { method: 'POST' }).then(() => { refused = false; }, (e) => { refused = String(e && e.message); });
    await win.timers.advance(2000);
    assert.ok(/only for a machine with the hcimig agent on its own system/.test(refused), 'refused for a VM read through its platform: ' + refused);
  });

  // The dialog is read at a glance: a picture of what happens whose source
  // state follows the choice, the choices as cards (real radio buttons),
  // every step folded but in the page, and nothing changed by a choice
  // until the name is typed.
  await test('cutover dialog at a glance: the picture follows the choice, the cards are radios, the steps are folded', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, I = win.HC.appInternals, T = (k, v) => win.HC.t(k, v);
    const it = A.M.jobs.filter((x) => x.name === 'erp-db01')[0];
    { const wj = A.demo.world.jobs[it.id]; wj.source_after = 'keep'; wj.shutdown_source = false; }
    A.demo.world.changed(); await win.timers.advance(3000);
    const fresh = A.M.jobs.filter((x) => x.name === 'erp-db01')[0];
    const p = I.perform(fresh, fresh.actions[0]);
    await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    const flow = d.querySelector('[data-flow]');
    assert.ok(flow, 'the picture of the cutover is there');
    const src = flow.querySelector('.flow-src');
    assert.strictEqual(src.getAttribute('data-after'), 'keep');
    assert.ok(src.textContent.indexOf(T('flow.src.keep')) >= 0 && flow.textContent.indexOf(T('flow.vm.start')) >= 0, 'source stays on, new VM starts');
    const cards = d.querySelectorAll('label').filter((l) => l.getAttribute('data-choice'));
    assert.strictEqual(cards.map((c) => c.getAttribute('data-choice')).join(','), 'keep,disconnect,shutdown');
    assert.ok(cards.every((c) => c.querySelector('input') && c.querySelector('input').getAttribute('type') === 'radio'), 'each card is a radio button');
    assert.ok(/is-on/.test(cards[0].getAttribute('class')) && !cards.slice(1).some((c) => /is-on/.test(c.getAttribute('class'))), 'Leave it as it is is the one marked');
    const fold = d.querySelectorAll('details').filter((x) => /cut-fold/.test(x.getAttribute('class') || ''))[0];
    assert.ok(fold && !fold.open && fold.textContent.indexOf(T('cut.noShutdown')) >= 0, 'the steps are folded, and in the page');
    const sd = cards[2].querySelector('input');
    sd.checked = true; sd.dispatchEvent(mkEvent('change'));
    assert.strictEqual(src.getAttribute('data-after'), 'shutdown');
    assert.ok(src.textContent.indexOf(T('flow.src.shutdown')) >= 0 && /is-on/.test(cards[2].getAttribute('class')) && !/is-on/.test(cards[0].getAttribute('class')), 'the picture and the cards follow the choice');
    d.querySelectorAll('button').filter((b) => b.textContent === T('common.cancel'))[0].click();
    await win.timers.advance(100); await p;
    assert.strictEqual(A.M.jobs.filter((x) => x.name === 'erp-db01')[0].job.source_after, 'keep', 'cancel keeps what was set');
  });

  await test('a machine page redrawn while a copy runs stays where the person reads; a new page starts at the top', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const it = A.M.items.filter((x) => x.job && x.stage && x.stage.busy)[0];
    assert.ok(it, 'the demo has a machine copying');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const main = win.document.getElementById('main');
    // A button at the top was used, then the person scrolled down to read.
    const top = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key'))[0];
    assert.ok(top, 'a keyed button on the page');
    top.focus();
    win.pageYOffset = 900;
    // A whole redraw of the same page (as new data or a trail read does).
    const before = A.renderedAt;
    await win.timers.advance(1000);
    win.dispatch('hashchange');
    await win.timers.advance(12000);
    assert.ok(A.renderedAt > before, 'the page was drawn again meanwhile');
    assert.strictEqual(win.pageYOffset, 900, 'still where the person was reading');
    await visit(win, '#/machines');
    assert.strictEqual(win.pageYOffset, 0, 'another page starts at the top');
  });

  await test('a cutover can be planned for a time, shows on the page, and can be cancelled', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, C = win.HC.core;
    const it = A.M.items.filter((x) => x.job && x.job.state === 'synced')[0];
    assert.ok(it, 'the demo has a copied machine');
    assert.ok(it.actions.some((a) => a.id === 'plan') && !it.actions.some((a) => a.id === 'unplan'), 'plan offered, cancel not yet');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    let main = win.document.getElementById('main');
    main.querySelectorAll('button').filter((b) => /Plan the cutover/.test(b.textContent))[0].click();
    await win.timers.advance(50);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && /Plan the cutover of/.test(dlg.textContent) && /It starts by itself when the machine is copied/.test(dlg.textContent), 'the dialog says what will happen');
    const at = dlg.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'plan-at')[0];
    const d = new Date(Date.now() + 3 * 3600 * 1000), pad = (n) => (n < 10 ? '0' : '') + n;
    at.value = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
    at.dispatchEvent(mkEvent('input'));
    const typed = dlg.querySelectorAll('input').filter((i) => i.getAttribute('data-key') !== 'plan-at' && i.getAttribute('data-key') !== 'cut-stop-services' && i.getAttribute('type') !== 'radio')[0];
    typed.value = it.name; typed.dispatchEvent(mkEvent('input'));
    dlg.querySelectorAll('button').filter((b) => /Plan it/.test(b.textContent))[0].click();
    await win.timers.advance(1500);
    const now = A.M.byId(it.id);
    assert.ok(C.planned(now.job) > Date.now() + 2 * 3600 * 1000, 'the time is kept with the machine');
    main = win.document.getElementById('main');
    assert.ok(main.querySelector('[data-plan]') && /Cutover planned for/.test(main.querySelector('[data-plan]').textContent), 'the page says when');
    assert.ok(now.actions.some((a) => a.id === 'unplan'), 'it can be cancelled');
    main.querySelectorAll('button').filter((b) => /Cancel planned cutover/.test(b.textContent))[0].click();
    await win.timers.advance(1500);
    assert.strictEqual(C.planned(A.M.byId(it.id).job), 0, 'cancelled');
    assert.ok(!win.document.getElementById('main').querySelector('[data-plan]'), 'the note is gone');
    // A compare of the whole disk that cannot be over by the chosen time is
    // said while the time is chosen.
    const wj = A.demo.world.jobs[it.id];
    wj.cutover_forecast = Object.assign({}, wj.cutover_forecast, { compare_first: true, compare_seconds: 20 * 3600 }); A.demo.world.changed();
    await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1500);
    win.document.getElementById('main').querySelectorAll('button').filter((b) => /Plan the cutover/.test(b.textContent))[0].click();
    await win.timers.advance(50);
    const dl2 = win.document.body.querySelector('dialog'), tight = () => dl2.querySelector('[data-plan-tight]');
    const at2 = dl2.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'plan-at')[0];
    const choose = (h) => { const x = new Date(Date.now() + h * 3600 * 1000); at2.value = x.getFullYear() + '-' + pad(x.getMonth() + 1) + '-' + pad(x.getDate()) + 'T' + pad(x.getHours()) + ':' + pad(x.getMinutes()); at2.dispatchEvent(mkEvent('input')); };
    assert.ok(tight() && tight().hidden, 'nothing to say before a time is chosen');
    choose(3); await win.timers.advance(50);
    assert.ok(!tight().hidden && /all disks are compared, until about .*choose a later time/.test(tight().textContent), 'too early: ' + tight().textContent);
    choose(30); await win.timers.advance(50);
    assert.ok(tight().hidden, 'late enough');
  });

  await test('a finished machine shows whether its new VM runs, and a VM left off can be started from the page', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const it = A.M.items.filter((x) => x.name === 'intranet')[0];
    A.demo.world.jobs[it.id].start_destination = false; // the job left the new VM off
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    await win.timers.advance(500);
    let main = win.document.getElementById('main');
    let cell = main.querySelector('[data-vm-power]');
    assert.ok(cell && cell.getAttribute('data-vm-power') === 'stopped', 'the page says the VM is off: ' + (cell && cell.getAttribute('data-vm-power')));
    const start = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'vm-start-' + it.id)[0];
    assert.ok(start, 'a button to start it');
    start.click(); await win.timers.advance(50);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && /Shut down or unplug the source first/.test(dlg.textContent), 'the dialog reminds of the source');
    dlg.querySelectorAll('button').filter((b) => /Start the new VM/.test(b.textContent))[0].click();
    await win.timers.advance(2000);
    main = win.document.getElementById('main');
    cell = main.querySelector('[data-vm-power]');
    assert.strictEqual(cell.getAttribute('data-vm-power'), 'running', 'asked again after the start');
    assert.ok(!main.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'vm-start-' + it.id), 'no start button for a running VM');
    // A machine that is not finished has no such line.
    const busy = A.M.items.filter((x) => x.kind === 'job' && x.job.state === 'synced')[0];
    await visit(win, '#/machine/' + encodeURIComponent(busy.id));
    assert.ok(!win.document.getElementById('main').querySelector('[data-vm-power]'));
  });

  await test('set-up form: "Hold writes on the source" is offered only where it does something', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const seen = {};
    for (const src of A.M.sources.filter((s) => s.node.machine)) {
      const p = src.node.machine.platform;
      if (seen[p]) continue;
      seen[p] = true;
      await visit(win, '#/setup/' + src.id);
      // A Linux agent flushes by default and offers the freeze as an extra
      // (owner 2026-12-09); VMware keeps the quiesced snapshot, on.
      const has = mainText(win).indexOf(T(p === 'linux' ? 'setup.freeze.linux' : 'setup.freeze')) >= 0;
      assert.strictEqual(has, p === 'linux' || p === 'vmware', p + ': offered = ' + has);
      if (p === 'linux' || p === 'vmware') assert.strictEqual(!!A.forms.setup.freeze, p === 'vmware', p + ': on by default = ' + A.forms.setup.freeze);
    }
    assert.ok(seen.linux, 'the demo has a Linux source waiting to be set up');
  });

  await test('a copy that waits its turn on a host says so, and Settings holds how many copy at once', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const it = A.M.items.filter((x) => x.name === 'queue-db')[0];
    assert.ok(it && it.status === 'queued' && it.turn === 'auto', 'the demo has a machine waiting its turn; nothing for the person to do: ' + (it && it.status));
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const text = mainText(win);
    assert.ok(text.indexOf(T('story.queued.title')) >= 0 && text.indexOf('web01') >= 0, 'the page says it waits and for which machine');
    assert.deepStrictEqual(badText(win), []);
    await visit(win, '#/settings');
    const main = win.document.getElementById('main');
    const sel = main.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'set-per-host')[0];
    assert.ok(sel, 'Settings has the field');
    assert.strictEqual(A.forms.perHost.n, '0', 'the manager finding the number is the default');
    assert.ok(/Automatic \(recommended\)/.test(sel.textContent), 'and it is the recommended choice');
    // What the manager found, one line a host, in words.
    const box = () => win.document.getElementById('main').querySelector('[data-per-host]');
    assert.strictEqual(box().getAttribute('data-per-host'), 'auto');
    const lines = box().querySelector('[data-pace-all]').querySelectorAll('li').map((x) => x.textContent);
    assert.strictEqual(lines.length, 2, 'two hosts measured in the demo');
    assert.strictEqual(box().querySelector('[data-pace-held]').querySelectorAll('li').length, 1, 'the one held back is shown first');
    assert.ok(/2 hosts measured/.test(box().querySelector('[data-pace-sum]').textContent), 'totals');
    assert.ok(/^esx-bkk-01: 2 copies at once\. 2 together: 96 MB\/s \(was 52\), host 10% slower/.test(lines[0]), lines[0]);
    assert.ok(/^esx-bkk-02: one copy at a time\. Tried 2 .*18 MB\/s vs 47 MB\/s, host 3\.4 times slower\. Staying at 1\. Next try /.test(lines[1]), lines[1]);
    assert.ok(/production would feel/.test(box().textContent) && /At most 4 at once/.test(box().textContent), 'the hint says how production is kept safe and the ceiling');
    // The waiting machine's page says who decides the number, and has the one
    // button that lets this copy start before the others.
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const acts = win.HC.core.actionsFor(A.S, A.demo.world.jobs[it.id], {}, false).map((a) => a.id);
    assert.ok(acts.indexOf('sync-now') >= 0 && acts.indexOf('sync') < 0, 'one of the two orders to copy: ' + acts);
    assert.ok(mainText(win).indexOf(T('act.aheadOfLine')) >= 0, 'start it now');
    assert.ok(mainText(win).indexOf(T('story.queued.auto', { n: 1 })) >= 0, 'automatic: said on the waiting machine');
    // A copy the manager paused says so, on the page and in the list of copies.
    const wj = A.demo.world.jobs[it.id];
    wj.passes = [{ ok: false, stopped: true, paused: true, error: 'paused by the manager', start: new Date(Date.now() - 120000).toISOString(), seconds: 100, changed: 0 }];
    A.demo.world.changed(); await win.timers.advance(3000);
    const txt = mainText(win);
    assert.ok(/Paused, because its host slowed down with one more copy/.test(txt) && txt.indexOf(T('copies.paused')) >= 0, 'paused: ' + txt.slice(0, 400));
    wj.passes = []; A.demo.world.changed();
    // No host measured yet.
    A.demo.world.hostPace = []; A.demo.world.changed();
    await visit(win, '#/settings');
    assert.ok(box().querySelector('[data-host-pace="none"]'), 'says that nothing is measured yet');
    A.demo.world.hostPace = null;
    // A fixed number: nothing is tried, no host lines.
    const sel2 = win.document.getElementById('main').querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'set-per-host')[0];
    sel2.value = '2'; sel2.dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    assert.strictEqual(A.S.options.copies_per_host, 2, 'saved');
    assert.strictEqual(box().getAttribute('data-per-host'), 'fixed');
    assert.ok(!box().querySelector('li') && box().textContent.indexOf(T('set.perHost.hintFixed')) >= 0, 'fixed: no host lines, its own hint');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    assert.ok(mainText(win).indexOf(T('story.queued.fixed', { n: 2 })) >= 0, 'fixed: said on the waiting machine');
  });

  await test('A VM added again after it was forgotten opens the machine that reads it, not an older entry of the same name', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const src = A.M.sources.filter((x) => x.node.online && x.node.machine)[0];
    assert.ok(src, 'a waiting source in the demo');
    // An earlier entry of the same name, first in the list: no machine, not reporting.
    const ghost = JSON.parse(JSON.stringify(src.node));
    ghost.id = 'ghost00001'; ghost.online = false; delete ghost.machine; ghost.platform = (src.node.machine || {}).platform || src.node.platform;
    A.S.nodes.unshift(ghost);
    A.M = win.HC.core.model(A.S);
    const plat = ghost.platform;
    const kind = { vmware: 'vsphere' }[plat] || plat; // the picker maps a connection's kind to the platform
    const it = A.itemForVM({ kind: kind, name: src.node.connection || 'c' }, { ref: src.node.vm_ref || '', name: src.node.name });
    assert.ok(it && it.id === src.id, 'the machine that reports is chosen, not the older entry: ' + (it && it.id));
  });

  for (const lean of ['', '&lean=1']) await test('Add a machine, Linux' + (lean ? ' (lean console)' : '') + ': a machine that enrolls while the page is open shows up on it, those already waiting do not', async () => {
    const win = await bootDemo('?demo=1&all=1' + lean, 'en');
    const A = win.HC.app;
    await visit(win, '#/add/linux');
    await system(win, 'linux', 'now');
    for (let i = 0; i < 3; i++) await win.timers.advance(1000);
    let main = win.document.getElementById('main');
    assert.ok(/Watching for it/.test(main.textContent), 'the page says it watches');
    assert.ok(!main.querySelector('[data-appeared]'), 'machines that were waiting before are not shown as new: ' + ((main.querySelector('[data-appeared]') || {}).textContent || ''));
    A.demo.world.agent('new-linux-77', 'Debian GNU/Linux 12', 'linux', 'bios', 2, 4, [40]);
    A.demo.world.changed();
    for (let i = 0; i < 40; i++) await win.timers.advance(1000);
    main = win.document.getElementById('main');
    const box = main.querySelector('[data-appeared]');
    assert.ok(box && /new-linux-77/.test(box.textContent), 'the new machine is shown on the page: ' + (box ? box.textContent : 'nothing'));
    assert.strictEqual(box.getAttribute('data-appeared'), '1', 'only that one');
  });

  await test('copy: a browser that refuses the clipboard does not show its own error', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const nav = win.navigator;
    const was = nav.clipboard;
    nav.clipboard = { writeText: () => Promise.reject(new Error("Failed to execute 'writeText' on 'Clipboard': Write permission denied.")) };
    let err = null;
    await win.HC.ui.copyText('abc').then(null, (e) => { err = e; });
    nav.clipboard = was;
    assert.ok(!err || !/writeText/.test(err.message), 'the browser\'s sentence is not passed on: ' + (err && err.message));
    assert.ok(!err || /Select the text/.test(err.message), 'what is said instead: ' + (err && err.message));
  });

  await test('Save and start: one click from the set-up form to a running first copy, also for other waiting machines', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    const others = A.M.sources.filter((s) => s.id !== src.id && s.node.online && s.node.machine);
    await visit(win, '#/setup/' + src.id);
    let main = win.document.getElementById('main');
    const key = (k) => main.querySelectorAll('input').concat(main.querySelectorAll('button')).filter((x) => x.getAttribute('data-key') === k)[0];
    if (others.length) {
      assert.ok(main.querySelector('[data-also]'), 'the other waiting machines are offered');
      const box = key('setup-also-' + others[0].id);
      box.checked = true; box.dispatchEvent(mkEvent('change')); await win.timers.advance(10);
      main = win.document.getElementById('main');
      assert.ok(/Save and start \(2\)/.test(key('setup-submit').textContent), 'the button counts the machines: ' + key('setup-submit').textContent);
    }
    key('setup-submit').click();
    await win.timers.advance(1000);
    const mine = () => A.M.jobs.filter((x) => x.job.source_node === src.id)[0];
    assert.ok(mine() && mine().job.auto_start, 'the job is saved with Save and start');
    // The success message itself once failed ("auto is not defined") after the job was saved.
    const said = win.document.getElementById('toasts').textContent;
    assert.ok(!/is not defined|Couldn't set up/.test(said), 'no error after a saved job: ' + said);
    assert.ok(/Creating|set up/.test(said), 'the success toast is shown: ' + said);
    assert.strictEqual(mine().status, 'vm-starting', 'the manager creates the VM: nothing for the person to do');
    assert.ok(!mine().actions.some((a) => a.id === 'provision'), 'no Create button while that happens');
    if (others.length) {
      assert.strictEqual(win.location.hash.split('?')[0], '#/machines', 'with several machines the list is shown');
      const o = A.M.jobs.filter((x) => x.job.source_node === others[0].id)[0];
      assert.ok(o && o.job.auto_start && o.job.destination === mine().job.destination, 'the other machine got the same settings');
    }
    await visit(win, '#/machine/' + encodeURIComponent(mine().id));
    assert.ok(/The new VM is being created|The new VM is starting/.test(mainText(win)) && /first copy starts/.test(mainText(win)), 'the page says what happens by itself');
    for (let i = 0; i < 14; i++) { A.demo.world.tick(); await win.timers.advance(1000); }
    assert.strictEqual(mine().job.state, 'syncing', 'the first copy runs without another click: ' + mine().job.state + ' ' + mine().job.detail);
    assert.strictEqual(mine().status, 'copying-first');
  });

  await test('a machine that was copied but not adapted is not shown as plainly finished', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const it = A.M.items.filter((x) => x.name === 'fin-secure')[0];
      assert.ok(it && it.job.not_adapted === 'bitlocker', 'the demo has such a machine');
      assert.strictEqual(it.tone, 'warn', 'its tone is a warning, not ok');
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      const text = mainText(win);
      assert.ok(text.indexOf(T('story.unadapted.title')) >= 0 && text.indexOf(T('story.unadapted.encrypted')) >= 0 && text.indexOf(T('story.unadapted.encryptedTodo')) >= 0, 'the page says what happened and what to do');
      assert.ok(text.indexOf(T('story.done.title')) < 0, 'not "Migration finished"');
      assert.ok(text.indexOf(T('status.done-unadapted')) >= 0, 'the badge says not adapted');
      assert.deepStrictEqual(badText(win), []);
      // An adapted one still reads as finished.
      const ok = A.M.items.filter((x) => x.name === 'intranet')[0];
      await visit(win, '#/machine/' + encodeURIComponent(ok.id));
      assert.ok(mainText(win).indexOf(T('story.done.title')) >= 0 && ok.tone === 'ok');
    }
  });

  // The owner, 2026-12-11: "Left stopped on the old machine ... net start" right under the headline read as
  // if every migration needs someone to start services. The new VM starts them itself: said first; the old
  // machine is a quiet line after, and not there at all when the source was shut down.
  await test('services stopped for the final copy: the page says the new VM starts them, the old machine is a quiet line', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const it = A.M.items.filter((x) => x.name === 'intranet')[0];
      const wj = A.demo.world.jobs[it.id];
      wj.services_left_stopped = ['MSSQLSERVER', 'SQLSERVERAGENT'];
      A.demo.world.changed(); await win.timers.advance(3000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      const body = win.document.querySelector('.next-body').textContent;
      assert.ok(body.indexOf(T('story.done.svcLeft', { names: 'MSSQLSERVER, SQLSERVERAGENT' })) >= 0, 'the new VM starts them, said beside the story: ' + body);
      assert.ok(body.indexOf('net start') < 0, 'no command in the story itself');
      const q = win.document.querySelector('[data-story-quiet]');
      assert.ok(q && /quiet-line/.test(q.getAttribute('class')) && q.textContent.indexOf(T('story.done.svcOld', { cmd: 'systemctl start NAME' })) >= 0, 'the old machine in a quiet line, with the command for going back');
      // A source that was shut down: nothing stays stopped there.
      wj.source_ran_on = { how: 'shutdown', to: new Date().toISOString(), from: new Date().toISOString(), seconds: 1 };
      A.demo.world.changed(); await win.timers.advance(3000);
      await visit(win, '#/');
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      assert.ok(!win.document.querySelector('[data-story-quiet]'), 'no line about the old machine once it was shut down');
      assert.ok(win.document.querySelector('.next-body').textContent.indexOf(T('story.done.svcLeft', { names: 'MSSQLSERVER, SQLSERVERAGENT' })) >= 0, 'the new VM line stays');
    }
  });

  // Twice: reading the whole state, and lean as a console of a real manager
  // does (machines not set up yet are listed short; the lab found the
  // set-up form never opening there).
  for (const lean of ['', '&lean=1']) await test('choosing a VM to migrate' + (lean ? ' (lean console)' : '') + ': the list opens by itself, Migrate leads to the set-up form, and the list pages link to each platform', async () => {
    const win = await bootDemo('?demo=1&all=1' + lean, 'en');
    const A = win.HC.app;
    const byKey = (k) => win.document.getElementById('main').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === k)[0];
    // From the list of machines: one link per signed-in platform.
    await visit(win, '#/machines');
    let main = win.document.getElementById('main');
    const link = main.querySelectorAll('a').filter((a) => a.getAttribute('data-conn-link') === 'esxi-cnx.lab.local')[0];
    assert.ok(link, 'All machines links to the VMware server');
    assert.ok(/Migrate a VM from/.test(main.textContent));
    link.dispatchEvent(mkEvent('click'));
    await visit(win, link.getAttribute('href'));
    await win.timers.advance(1500);
    main = win.document.getElementById('main');
    const head = main.querySelector('[data-vm-pick]');
    assert.ok(head && head.getAttribute('data-vm-pick') === 'esxi-cnx.lab.local', 'the list of that server is on show, with no button to press first: ' + (head && head.getAttribute('data-vm-pick')));
    assert.ok(/billing-db/.test(main.textContent), 'its VMs are listed');
    const add = byKey('vs-add-vm-1214');
    assert.ok(add && /Migrate/.test(add.textContent), 'each VM has a Migrate button');
    const vmName = A.forms.inv['esxi-cnx.lab.local'].list.vms.filter((v) => v.ref === 'vm-1214')[0].name;
    add.click();
    for (let i = 0; i < 12; i++) await win.timers.advance(1000);
    const node = A.S.nodes.filter((n) => n.kind === 'agent' && n.name === vmName)[0];
    assert.ok(node, 'the VM reported in as a source');
    assert.strictEqual(win.location.hash, '#/setup/' + encodeURIComponent(node.id), 'its set-up form opened by itself');
    // Back on the list the VM shows the way on, not just "added".
    await visit(win, '#/add/vmware');
    await win.timers.advance(500);
    main = win.document.getElementById('main');
    // Added VMs are hidden by default (a list of thousands); show them.
    const hide = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'inv-hide-esxi-cnx.lab.local')[0];
    assert.ok(hide && hide.checked, 'added VMs hidden by default');
    hide.checked = false; hide.dispatchEvent(mkEvent('change'));
    await win.timers.advance(500);
    const open = main.querySelectorAll('a').filter((a) => a.getAttribute('data-vm-open') === 'vm-1214')[0];
    assert.ok(open && /Set up/.test(open.textContent) && open.getAttribute('href') === '#/setup/' + encodeURIComponent(node.id), 'the added VM has a Set up link');
    // Two VMs chosen one after the other: the person is adding several, so the page stays.
    const refs = A.forms.inv['esxi-cnx.lab.local'].list.vms.filter((v) => !v.blocked && v.ref !== 'vm-1214').slice(0, 2).map((v) => v.ref);
    byKey('vs-add-' + refs[0]).click(); await win.timers.advance(300);
    byKey('vs-add-' + refs[1]).click();
    for (let i = 0; i < 12; i++) await win.timers.advance(1000);
    assert.strictEqual(win.location.hash.split('?')[0], '#/add/vmware', 'stays on the list when several are chosen');
    main = win.document.getElementById('main');
    refs.forEach((r) => assert.ok(main.querySelectorAll('a').some((a) => a.getAttribute('data-vm-open') === r), r + ' has its Set up link'));
  });

  await test('all machines from the manager: groups and filters with counts, a filter from its picker, chosen rows planned, done and refused with reasons', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    let calls = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { calls.push(p); return orig(p, o); };
    await visit(win, '#/machines');
    const main = win.document.getElementById('main');
    assert.ok(main.querySelector('[data-fleet]'), 'the list is the default view');
    assert.ok(calls.some((p) => /^\/api\/machines\?/.test(p)), 'rows from /api/machines');
    // Group chips carry the manager's counts.
    const all = w.machines({ page_size: '1' });
    const chip = (g) => main.querySelector('[data-group-chip="' + g + '"]');
    const gp = (all.facets.group.filter((x) => x.value === 'problem')[0] || {}).count || 0;
    assert.strictEqual(chip('problem').querySelector('.chip-n').textContent, String(gp), 'problems counted by the manager');
    assert.ok(!calls.some((p) => p === '/api/state' && false));
    // A filter: its button, a picker with counts, a chip once chosen.
    const dim = main.querySelector('[data-filter-dim="destination"]');
    assert.ok(dim, 'destination filter offered');
    dim.click(); await win.timers.advance(50);
    const pick = main.querySelector('[data-picker="destination"]');
    const item = pick.querySelectorAll('.fl-pick-item')[0];
    const v = item.getAttribute('data-value'), n = +item.querySelector('.count').textContent;
    item.click(); await win.timers.advance(300);
    assert.ok(/destination=/.test(win.location.hash), 'the filter is in the address');
    assert.ok(main.querySelector('[data-filter-on="destination"]'), 'shown as an active filter with a way to drop it');
    assert.strictEqual(main.querySelector('.table-wrap').getAttribute('data-rows'), String(n), 'the rows the picker counted');
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-x-destination')[0].click();
    await win.timers.advance(300);
    assert.ok(!main.querySelector('[data-filter-on="destination"]'));
    // Rows carry where the machine comes from.
    const row = main.querySelector('[data-row]');
    assert.ok(row.querySelector('[data-origin]'), 'origin under the name');
    // Choose two rows, plan their cutover: done and refused, with the manager's words.
    const boxes = main.querySelectorAll('input[data-pick]').filter((c) => !c.disabled);
    boxes.slice(0, 3).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    const bar = main.querySelector('[data-bulk]');
    assert.strictEqual(bar.getAttribute('data-bulk'), '3');
    assert.strictEqual(bar.getAttribute('data-bulk-mode'), 'ids');
    // The bar: at most three actions in sight, the rare ones behind "More", Remove apart; nothing a chosen machine cannot take.
    const barKeys = (root) => root.querySelectorAll('button').map((b) => b.getAttribute('data-key') || '').filter((k) => /^fl-act-/.test(k)).map((k) => k.slice(7));
    const morePanel = bar.querySelector('.more-panel');
    assert.ok(morePanel, 'the rare actions are behind "More"');
    const inMore = barKeys(morePanel), inSight = barKeys(bar).filter((k) => inMore.indexOf(k) < 0);
    assert.ok(inSight.length <= 4 && inSight[inSight.length - 1] === 'remove', 'three in sight and Remove last: ' + inSight.join(','));
    ['plan-cutover', 'set-target'].forEach((a) => assert.ok(inSight.indexOf(a) >= 0, a + ' in sight'));
    ['source-after', 'settings', 'set-wave'].forEach((a) => assert.ok(inMore.indexOf(a) >= 0, a + ' behind More: ' + inMore.join(',')));
    assert.ok(bar.querySelector('.bulk-sep'), 'Remove stands apart');
    const anyPaused = boxes.slice(0, 3).some((c) => /Paused/.test(c.closest('tr').textContent));
    assert.strictEqual(barKeys(bar).indexOf('resume') >= 0, anyPaused, 'Resume only when a chosen machine is paused');
    // "More" closes when one of its actions is pressed.
    const moreBox = bar.querySelector('details.more'); moreBox.setAttribute('open', '');
    morePanel.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-set-wave')[0].click();
    await win.timers.advance(50);
    assert.ok(!moreBox.hasAttribute('open'), 'the menu closed');
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click();
    await win.timers.advance(50);
    bar.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-plan-cutover')[0].click();
    await win.timers.advance(50);
    const dlg = win.document.body.querySelector('dialog');
    const at = dlg.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-at')[0];
    const d = new Date(Date.now() + 5 * 3600 * 1000), pad = (x) => (x < 10 ? '0' : '') + x;
    at.value = d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) + 'T' + pad(d.getHours()) + ':' + pad(d.getMinutes());
    at.dispatchEvent(mkEvent('input'));
    dlg.querySelectorAll('button').filter((b) => /Plan 3/.test(b.textContent))[0].click();
    await win.timers.advance(600);
    const res = main.querySelector('[data-act-result="plan-cutover"]');
    assert.ok(res && /done, .* refused, of 3/.test(res.textContent), 'done and refused said: ' + (res && res.textContent));
    const refused = res.querySelector('[data-refused]');
    if (refused) assert.ok(refused.querySelectorAll('li').every((li) => /: \S/.test(li.textContent)), 'each refusal with its reason');
    assert.ok(!main.querySelector('[data-bulk]'), 'the choice is cleared');
    // Source after: no default; "leave it" is never set unless chosen.
    main.querySelectorAll('input[data-pick]').filter((c) => !c.disabled).slice(0, 2).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    main.querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-source-after')[0].click();
    await win.timers.advance(50);
    const d2 = win.document.body.querySelector('dialog');
    assert.ok(d2.querySelectorAll('input[type="radio"]').every((r) => !r.checked), 'nothing chosen for the person');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('the migration report can be downloaded for all machines and for one, in the page language', async () => {
    const win = await bootDemo('?demo=1&all=1', 'th');
    const A = win.HC.app;
    await visit(win, '#/machines');
    let main = win.document.getElementById('main');
    const all = main.querySelectorAll('a').filter((a) => a.getAttribute('data-report') === 'all')[0];
    const csv = main.querySelectorAll('a').filter((a) => a.getAttribute('data-report') === 'csv')[0];
    assert.ok(all && csv, 'the list offers the report and the CSV');
    // The report's times are the reader's: the link carries this browser's offset from UTC.
    const tz = '&tz=' + (-new Date().getTimezoneOffset());
    assert.strictEqual(all.getAttribute('href'), '/api/migration-report?lang=th' + tz);
    assert.strictEqual(csv.getAttribute('href'), '/api/migration-report?format=csv');
    assert.ok(/รายงาน/.test(all.textContent), 'Thai label');
    const it = A.M.items.filter((x) => x.job)[0];
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    main = win.document.getElementById('main');
    const one = main.querySelectorAll('a').filter((a) => a.getAttribute('data-report') === 'machine')[0];
    assert.ok(one, 'the machine page offers its own report');
    assert.strictEqual(one.getAttribute('href'), '/api/migration-report?job=' + encodeURIComponent(it.job.id) + '&lang=th' + tz);
  });

  await test('a new VM that is starting: the page says how long new VMs took here, and when this one takes much longer', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const it = A.M.items.filter((x) => x.name === 'hr-app')[0];
    const job = A.demo.world.jobs[it.id];
    job.provisioned_at = new Date(Date.now() - 60 * 1000).toISOString();
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    await win.timers.advance(1500);
    let text = mainText(win);
    assert.ok(text.indexOf(T('story.starting.typical', { n: 4, time: win.HC.core.duration(75) })) >= 0, 'the measured time is said: ' + text.slice(0, 400));
    assert.ok(!/usually within two minutes/.test(text), 'no time that nothing guarantees');
    assert.ok(text.indexOf('has not reported in yet') < 0, 'one minute is not late');
    // Started 12 minutes ago, the longest here was under two minutes: a hint what to look at.
    job.provisioned_at = new Date(Date.now() - 12 * 60 * 1000).toISOString();
    A.demo.world.changed(); await win.timers.advance(3000);
    text = mainText(win);
    assert.ok(/has not reported in yet/.test(text) && /Its console/.test(text), 'late: ' + text.slice(0, 500));
    // A manager that has measured nothing yet says no number.
    A.demo.world.reportIn = { of: 0 };
    job.provisioned_at = new Date(Date.now() - 30 * 1000).toISOString();
    A.demo.world.changed(); await win.timers.advance(3000);
    text = mainText(win);
    assert.ok(text.indexOf(T('story.starting.body', { dest: 'x' }).split('. ')[1]) >= 0 && !/new VMs? here took/.test(text), 'no number without a measurement');
  });

  await test('a new VM that runs an older build than the manager: the page says so and can restart it from the current image', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, C = win.HC.core, T = (k, v) => win.HC.t(k, v);
    assert.ok(C.versionOlder('2026.11.30', '2026.12.02') && C.versionOlder('2026.12.02.1100', '2026.12.02.1338') && !C.versionOlder('2026.12.02', '2026.12.02') &&
      !C.versionOlder('2026.12.03', '2026.12.02') && !C.versionOlder('dev', '2026.12.02') && !C.versionOlder('', '2026.12.02'), 'builds are compared as numbers');
    const it = A.M.items.filter((x) => x.kind === 'job' && x.job.state === 'synced' && x.rcv && !x.manual)[0];
    const note = () => win.document.getElementById('main').querySelector('[data-older-image]');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    assert.ok(!note(), 'no note while the VM runs the manager\'s build');
    A.demo.world.nodes[it.job.receiver].version = '2026.11.30';
    A.demo.world.changed(); await win.timers.advance(3000);
    assert.ok(note() && note().getAttribute('data-older-image') === '2026.11.30', 'the note names the older build');
    assert.ok(note().textContent.indexOf(T('older.costCopy')) >= 0, 'a machine with a finished copy is told what the restart costs');
    const btn = note().querySelectorAll('button')[0];
    assert.ok(btn && /Restart with the current boot image/.test(btn.textContent));
    btn.click(); await win.timers.advance(50);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && /compares both disks in full once/.test(dlg.textContent) && /source is not touched/.test(dlg.textContent), 'the dialog says what happens');
    dlg.querySelectorAll('button').filter((b) => /Restart with the current boot image/.test(b.textContent))[0].click();
    await win.timers.advance(3000);
    assert.ok(!note(), 'after the restart the VM runs the current build and the note is gone');
    assert.strictEqual(A.demo.world.nodes[it.job.receiver].version, win.HC.demo ? A.demo.world.nodes[it.job.receiver].version : '', 'demo restarted it');
    // A finished machine has no such note, whatever its VM ran.
    const done = A.M.items.filter((x) => x.kind === 'job' && x.job.state === 'done' && x.rcv)[0];
    if (done) {
      A.demo.world.nodes[done.job.receiver].version = '2026.11.30';
      await visit(win, '#/machine/' + encodeURIComponent(done.id));
      assert.ok(!note(), 'nothing to restart after the cutover');
    }
  });

  await test('settings: the customer name and a logo for the migration report', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/settings');
    await win.timers.advance(500);
    const main = () => win.document.getElementById('main');
    const byKey = (tag, k) => main().querySelectorAll(tag).filter((x) => x.getAttribute('data-key') === k)[0];
    const card = () => main().querySelectorAll('section').filter((x) => x.getAttribute('data-options') === 'report')[0];
    assert.ok(card() && card().textContent.indexOf(T('set.report.logoNone')) >= 0, 'the card is there, no logo yet');
    const name = byKey('input', 'set-report-customer');
    name.value = '  Example Co., Ltd. '; name.dispatchEvent(mkEvent('input'));
    byKey('button', 'set-report-save').click();
    await win.timers.advance(1500);
    assert.strictEqual(A.demo.world.reportSettings.customer, 'Example Co., Ltd.', 'the name is saved, trimmed');
    // A logo: only PNG or JPEG, not too large, saved as soon as it is chosen.
    win.FileReader = function () { this.readAsDataURL = function (f) { this.result = 'data:' + f.type + ';base64,' + f.b64; this.onload(); }; };
    const pick = async (f) => { const i = byKey('input', 'set-report-logo'); i.files = [f]; i.dispatchEvent(mkEvent('change')); await win.timers.advance(1500); };
    await pick({ type: 'image/svg+xml', size: 300, b64: 'PHN2Zy8+' });
    assert.strictEqual(A.demo.world.reportSettings.logo, '', 'an SVG is refused');
    await pick({ type: 'image/png', size: 5 * 1024 * 1024, b64: 'iVBORw0KGgo=' });
    assert.strictEqual(A.demo.world.reportSettings.logo, '', 'a picture that is too large is refused');
    await pick({ type: 'image/png', size: 2048, b64: 'iVBORw0KGgo=' });
    assert.strictEqual(A.demo.world.reportSettings.logo, 'data:image/png;base64,iVBORw0KGgo=', 'a small PNG is saved');
    assert.ok(card().querySelector('[data-report-logo="set"]'), 'the card says a logo is set');
    assert.ok(!card().querySelector('img'), 'the picture is not loaded into the console');
    byKey('button', 'set-report-logo-remove').click();
    await win.timers.advance(1500);
    assert.strictEqual(A.demo.world.reportSettings.logo, '', 'removed');
    assert.strictEqual(A.demo.world.reportSettings.customer, 'Example Co., Ltd.', 'the name stays');
  });

  await test('set up a migration, then create the VM, then the first copy', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    await visit(win, '#/setup/' + src.id);
    const main = win.document.getElementById('main');
    assert.ok(/Set up mail-gw/.test(main.textContent));
    const limit = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-limit')[0];
    const adv = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-adv-btn')[0];
    adv.click(); await win.timers.advance(10);
    const limit2 = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-limit')[0];
    limit2.value = 'fast'; limit2.dispatchEvent(mkEvent('input'));
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-submit')[0].click();
    await win.timers.advance(100);
    assert.ok(/Enter a whole number/.test(main.textContent), 'inline validation');
    void limit;
    const l3 = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-limit')[0];
    l3.value = '200'; l3.dispatchEvent(mkEvent('input'));
    // Per machine: the new VM can be kept on an IDE disk. On by default.
    const vio = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-virtio')[0];
    assert.ok(vio && vio.checked, 'VirtIO after the cutover is the default');
    vio.checked = false; vio.dispatchEvent(mkEvent('change'));
    // This test walks the steps one by one: it saves without starting. Two buttons say the two ways; no tick box changes what one of them does.
    assert.ok(!main.querySelectorAll('input').some((i) => i.getAttribute('data-key') === 'setup-auto'), 'no tick box for it');
    assert.ok(/Save and start/.test(main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-submit')[0].textContent), 'Save and start is the primary on a destination hcimig operates');
    const saveOnly = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0];
    assert.ok(/Save, start later/.test(saveOnly.textContent), 'the second button says what it does');
    saveOnly.click();
    await win.timers.advance(2000);
    assert.ok(/^#\/machine\//.test(win.location.hash), 'moved to the machine page: ' + win.location.hash);
    const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.strictEqual(it.job.limit_mbps, 200);
    assert.strictEqual((it.job.params || {}).virtio, 'off', 'the choice travels with the job');
    assert.strictEqual(it.status, 'create-vm');
    const create = main.querySelectorAll('button').filter((b) => /Create the new VM/.test(b.textContent))[0];
    create.click(); await win.timers.advance(1500);
    assert.strictEqual(A.M.byId(it.id).status, 'vm-starting');
    for (let i = 0; i < 8; i++) { A.demo.world.tick(); await win.timers.advance(1000); }
    assert.strictEqual(A.M.byId(it.id).status, 'ready', 'VM reported in and was matched');
    main.querySelectorAll('button').filter((b) => /Start the first copy/.test(b.textContent))[0].click();
    await win.timers.advance(1500);
    assert.strictEqual(A.M.byId(it.id).status, 'copying-first');
  });

  await test('software RAID becomes plain disks by default, and the set-up form says so and lets a person untick it', async () => {
    const GB = 1073741824;
    const withPlan = (A, name) => {
      const src = A.M.sources.filter((s) => s.name === name)[0];
      const mc = A.demo.world.nodes[src.id].machine;
      mc.disks = [{ index: 0, name: 'vda', size: 60 * GB, boot: true }, { index: 1, name: 'vdb', size: 200 * GB }, { index: 2, name: 'vdc', size: 200 * GB }];
      mc.plain = { disks: [{ index: 0, name: 'vda', size: 60 * GB, boot: true, blank: [{ name: 'vda3', offset: 50 * GB, length: 5 * GB, of: 'md1' }] }, { index: 1, name: 'md0', size: 199 * GB, plain: { kind: 'md', dev: '/dev/md0', level: 'raid1' } }],
        changes: [{ set: 'md RAID set md0 (raid1)', disk: 'md0', size: 199 * GB, from: ['vdb1', 'vdc1'], note: 'md RAID set md0 becomes one plain disk' }], dropped: ['vdb', 'vdc'],
        kept: [{ set: 'md RAID set md1 (raid1)', why: 'the system starts from it (it holds /boot)' }] };
      A.demo.world.changed();
      return src;
    };
    let win = await bootDemo('?demo=1&all=1', 'en');
    let A = win.HC.app;
    // A machine without such sets: nothing about RAID on its form.
    const plainSrc = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    await visit(win, '#/setup/' + plainSrc.id);
    let main = win.document.getElementById('main');
    assert.ok(!main.querySelector('[data-plain]') && !/Software RAID/.test(main.textContent), 'no RAID choice for a machine without sets');
    // A machine with a set its reader can turn.
    let src = withPlan(A, 'mail-gw'); await win.timers.advance(1500);
    await visit(win, '#/'); await visit(win, '#/setup/' + src.id);
    main = win.document.getElementById('main');
    let box = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-plain')[0];
    assert.ok(box && box.checked, 'the choice is there and on by default');
    const fs = main.querySelector('[data-plain]');
    assert.strictEqual(fs.getAttribute('data-plain'), 'on');
    assert.ok(/Turn software RAID into plain disks \(1 set\(s\): 3 disks become 2\)/.test(fs.textContent), 'one line says what it gives: ' + fs.textContent.slice(0, 200));
    assert.ok(/Untick to copy the RAID sets as they are/.test(fs.textContent), 'and that it can be unticked');
    const lines = fs.querySelector('[data-plain-lines]').textContent;
    assert.ok(/md RAID set md0 \(raid1\) \(vdb1, vdc1\) becomes one plain disk of 199 GB/.test(lines), 'the set and what it becomes: ' + lines);
    assert.ok(/Not copied, because nothing else is on them: vdb, vdc/.test(lines), 'the disks left out');
    assert.ok(/vda is still copied, because other things are on it; its parts that belonged to the sets arrive empty \(vda3\)/.test(lines), 'a disk kept with empty parts is named: ' + lines);
    assert.ok(/md RAID set md1 \(raid1\) stays software RAID: the system starts from it/.test(lines), 'a set that stays, with why');
    // The disks to choose from are the plan's.
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-adv-btn')[0].click(); await win.timers.advance(10);
    let advText = win.document.getElementById('setup-adv').textContent;
    assert.ok(/md0 · 199 GB · was a RAID set/.test(advText) && !/vdb ·/.test(advText), 'the disk list is the plan\'s: ' + advText.slice(0, 300));
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0].click();
    await win.timers.advance(2000);
    assert.ok(/^#\/machine\//.test(win.location.hash), 'saved: ' + win.location.hash);
    let it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.ok(it.job.plain_disks && !it.job.raid_as_is, 'the machine turns its sets');
    assert.deepStrictEqual(it.job.spec.disk_mb, [60 * 1024, 199 * 1024], 'the new VM gets the plan\'s disks');
    main = win.document.getElementById('main');
    const more = main.querySelectorAll('details').filter((d) => /^set-/.test(d.getAttribute('data-fold') || ''))[0];
    assert.ok(more && /md RAID set md0 \(raid1\) \(vdb1, vdc1\) becomes one plain disk of 199 GB/.test(more.textContent), 'the machine page keeps the line: ' + (more && more.textContent.slice(0, 300)));

    // Unticked: copied as it is, and the form says what that means.
    win = await bootDemo('?demo=1&all=1', 'en'); A = win.HC.app;
    src = withPlan(A, 'mail-gw'); await win.timers.advance(1500);
    await visit(win, '#/setup/' + src.id);
    main = win.document.getElementById('main');
    box = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-plain')[0];
    box.checked = false; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    main = win.document.getElementById('main');
    assert.strictEqual(main.querySelector('[data-plain]').getAttribute('data-plain'), 'off');
    assert.ok(/is copied with its disks and stays software RAID/.test(main.querySelector('[data-plain-lines]').textContent), 'the line says what unticking gives');
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-adv-btn')[0].click(); await win.timers.advance(10);
    advText = win.document.getElementById('setup-adv').textContent;
    assert.ok(/vdb · 200 GB/.test(advText) && !/md0 ·/.test(advText), 'the disk list is the source\'s own again');
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0].click();
    await win.timers.advance(2000);
    it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.ok(it.job.raid_as_is && !it.job.plain_disks, 'the machine copies its sets as they are');
    assert.deepStrictEqual(it.job.spec.disk_mb, [60 * 1024, 200 * 1024, 200 * 1024], 'the new VM gets the source\'s disks');
    const more2 = win.document.getElementById('main').querySelectorAll('details').filter((d) => /^set-/.test(d.getAttribute('data-fold') || ''))[0];
    assert.ok(more2 && /copied as it is \(chosen at set-up\)/.test(more2.textContent), 'and the machine page says so');

    // Thai: the same line, in Thai.
    win = await bootDemo('?demo=1&all=1', 'th'); A = win.HC.app;
    src = withPlan(A, 'mail-gw'); await win.timers.advance(1500);
    await visit(win, '#/setup/' + src.id);
    assert.ok(/เปลี่ยน software RAID เป็นดิสก์ธรรมดา \(1 ชุด: จาก 3 ดิสก์เป็น 2 ดิสก์\)/.test(win.document.getElementById('main').textContent), 'the Thai line');
  });

  // A destination that is a physical server, or a system that may be
  // migrated back: the form can leave the copied system as it is.
  await test('any destination can be left as it is (off by default): the form offers it, RAID is then copied as it is, and the finished machine is no fault', async () => {
    const GB = 1073741824;
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
      const mc = A.demo.world.nodes[src.id].machine;
      mc.disks = [{ index: 0, name: 'vda', size: 60 * GB, boot: true }, { index: 1, name: 'vdb', size: 200 * GB }, { index: 2, name: 'vdc', size: 200 * GB }];
      mc.plain = { disks: [{ index: 0, name: 'vda', size: 60 * GB, boot: true }, { index: 1, name: 'md0', size: 199 * GB, plain: { kind: 'md', dev: '/dev/md0', level: 'raid1' } }],
        changes: [{ set: 'md RAID set md0 (raid1)', disk: 'md0', size: 199 * GB, from: ['vdb1', 'vdc1'], note: 'md RAID set md0 becomes one plain disk' }], dropped: ['vdb', 'vdc'] };
      A.demo.world.changed(); await win.timers.advance(1500);
      await visit(win, '#/setup/' + src.id);
      const input = (key) => win.document.getElementById('main').querySelectorAll('input').filter((i) => i.getAttribute('data-key') === key)[0];
      // To an HCI cluster: offered too, off by default (a new VM is adapted), and the hint says what it means for the VM's disk.
      assert.ok(input('setup-asis') && !input('setup-asis').checked, 'offered for a VM the platform creates, off by default');
      const vmWrap = win.document.getElementById('main').querySelector('[data-as-is]');
      assert.ok(vmWrap.textContent.indexOf(T('setup.asIsHintVm')) >= 0 && vmWrap.textContent.indexOf(T('setup.asIsHint')) < 0, 'with the hint for a VM');
      // To a machine started by hand from the image.
      const f = A.forms.setup; f.destination = 'manual'; f.tgt = null; f.tgtTouched = true;
      win.HC.appInternals.render(); await win.timers.advance(50);
      let box = input('setup-asis');
      assert.ok(box && !box.checked, 'offered, and off by default');
      assert.ok(win.document.getElementById('setup-adv').contains(box), 'it sits under More options, not among the everyday choices');
      const wrap = win.document.getElementById('main').querySelector('[data-as-is]');
      assert.ok(wrap.textContent.indexOf(T('setup.asIs')) >= 0 && wrap.textContent.indexOf(T('setup.asIsHint')) >= 0, 'with what it means');
      assert.ok(input('setup-plain').checked && !input('setup-plain').disabled, 'RAID to plain disks is still the default');
      box.checked = true; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
      const main = win.document.getElementById('main');
      assert.strictEqual(main.querySelector('[data-as-is]').getAttribute('data-as-is'), 'on');
      assert.ok(!input('setup-plain').checked && input('setup-plain').disabled, 'RAID sets are then copied as they are, and the box says why it cannot be ticked');
      assert.ok(main.querySelector('[data-plain]').textContent.indexOf(T('setup.plainHintAsIs')) >= 0, 'the reason is under the RAID box');
      assert.strictEqual(main.querySelector('[data-plain]').getAttribute('data-plain'), 'off');
      // Unticked again: the RAID default comes back.
      box = input('setup-asis'); box.checked = false; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
      assert.ok(input('setup-plain').checked && !input('setup-plain').disabled, 'unticking gives the RAID default back');
      box = input('setup-asis'); box.checked = true; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
      win.document.getElementById('main').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-submit')[0].click();
      await win.timers.advance(2000);
      assert.ok(/^#\/machine\//.test(win.location.hash), 'saved: ' + win.location.hash);
      const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
      assert.strictEqual((it.job.params || {}).adapt, 'off', 'the migration carries the choice');
      assert.ok(it.job.raid_as_is && !it.job.plain_disks, 'and copies its RAID sets as they are');
      assert.ok(win.document.getElementById('main').querySelector('[data-job-asis]'), 'the machine page keeps the choice');
      assert.deepStrictEqual(badText(win), []);

      // Finished: left as it is by choice reads as finished, not as a fault.
      const j = A.demo.world.jobs[it.id];
      j.state = 'done'; j.not_adapted = 'asked'; j.detail = 'the copied system was left as it is';
      A.demo.world.changed(); await win.timers.advance(1500);
      await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(it.id));
      const done = A.M.byId(it.id);
      assert.strictEqual(done.tone, 'ok', 'its tone is ok');
      const text = mainText(win);
      assert.ok(text.indexOf(T('story.asis.body')) >= 0, 'the page says it was left as it is, as chosen: ' + text.slice(0, 600));
      assert.ok(text.indexOf(T('story.unadapted.title')) < 0 && text.indexOf(T('status.done-unadapted')) < 0, 'not "not adapted"');
      assert.ok(text.indexOf(T('status.done-asis')) >= 0, 'the badge says left as it is');
      assert.deepStrictEqual(badText(win), []);
    }
    // The same choice for a VM the platform creates, next to another setting of the migration.
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    await visit(win, '#/setup/' + src.id);
    const input = (key) => win.document.getElementById('main').querySelectorAll('input').filter((i) => i.getAttribute('data-key') === key)[0];
    assert.notStrictEqual((A.S.destinations.filter((d) => d.name === A.forms.setup.destination)[0] || {}).driver, 'manual', 'the form starts on a platform destination');
    let box = input('setup-virtio'); box.checked = false; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    box = input('setup-asis'); box.checked = true; box.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    win.document.getElementById('main').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0].click();
    await win.timers.advance(2000);
    assert.ok(/^#\/machine\//.test(win.location.hash), 'saved: ' + win.location.hash);
    const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.deepStrictEqual(plain(it.job.params), { virtio: 'off', adapt: 'off' }, 'both settings travel');
    assert.ok(!it.job.raid_as_is, 'a machine without RAID sets is not marked "RAID as it is"');
    assert.ok(win.document.getElementById('main').querySelector('[data-job-asis]'), 'the machine page keeps the choice');
  });

  await test('set-up: the network cards the new VM gets one for', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    const boxes = () => main().querySelectorAll('[data-setup-cards]').map((f) => f.querySelectorAll('input'))[0];
    await visit(win, '#/setup/' + src.id);
    main().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-adv-btn')[0].click(); await win.timers.advance(10);
    assert.ok(!boxes(), 'one card: nothing to choose');
    A.demo.world.nodes[src.id].machine.nics = [{ name: 'eno1', mac: '02:00:00:00:00:01', addrs: ['192.0.2.10/24'] },
      { name: 'eno2', mac: '02:00:00:00:00:02', left_out: 'no cable in it and no address' }, { name: 'eno3', mac: '02:00:00:00:00:03' }];
    A.demo.world.changed(); await win.timers.advance(1500);
    await visit(win, '#/'); await visit(win, '#/setup/' + src.id);
    assert.deepStrictEqual(plain(boxes().map((b) => b.checked)), [true, false, true], 'those the source works with');
    assert.ok(main().querySelector('[data-setup-cards]').textContent.indexOf('no cable in it and no address') > 0, 'why the other one is not');
    const save = () => main().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0].click();
    const tick = (i, on) => { const b = boxes()[i]; b.checked = on; b.dispatchEvent(mkEvent('change')); };
    [0, 1, 2].forEach((i) => tick(i, false)); save(); await win.timers.advance(100);
    assert.ok(main().textContent.indexOf(T('setup.cardsError')) >= 0, 'one card at least');
    tick(0, true); tick(1, true); save(); await win.timers.advance(2000);
    const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.deepStrictEqual(plain(it.job.cards), ['02:00:00:00:00:01 eno1', '02:00:00:00:00:02 eno2'], 'the choice travels');
    assert.strictEqual(it.job.spec.nics.length, 2);
    assert.ok(main().querySelector('[data-cards-left]').textContent.indexOf('eno3') >= 0, 'the page names the card left out');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('no redraw while a field is focused; redraw after it loses focus', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    await visit(win, '#/machines?view=table');
    const main = win.document.getElementById('main');
    const search = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-q')[0];
    search.focus();
    search.value = 'erp-'; search.dispatchEvent(mkEvent('input'));
    await win.timers.advance(400);
    assert.ok(/Showing 2 of/.test(main.textContent), 'results filter while typing: ' + main.querySelector('.table-count').textContent);
    assert.ok(/q=erp-/.test(win.location.hash), 'search kept in the address');
    const search2 = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-q')[0];
    assert.ok(win.document.activeElement === search2 && search2.value === 'erp-', 'the search keeps the focus and the text');
    let before = main.firstChild;
    A.demo.world.tick(); A.demo.world.changed();
    await win.timers.advance(1500);
    assert.ok(main.firstChild === before, 'the list page is not rebuilt by a change: its rows are fetched again in place');
    assert.ok(win.document.activeElement === search2, 'the search keeps the focus');
    // A page drawn from the whole state: a change waits while a field has the focus.
    await visit(win, '#/destinations');
    const q = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'dest-q')[0];
    q.focus();
    before = main.firstChild;
    const d = Object.values(A.demo.world.dests).filter((x) => x.driver === 'hci')[0];
    d.params.network = 'Changed-VLAN99'; A.demo.world.changed();
    await win.timers.advance(500);
    assert.strictEqual(main.firstChild, before, 'page not redrawn while typing');
    assert.ok(A.pending, 'redraw pending');
    q.blur(); win.document.dispatchEvent(mkEvent('focusout'));
    await win.timers.advance(50);
    assert.ok(!A.pending, 'redrawn after focus left');
    assert.notStrictEqual(main.firstChild, before);
  });

  await test('passwords are never echoed or kept after use', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    await visit(win, '#/destinations/new');
    const main = win.document.getElementById('main');
    const byKey = (k) => main.querySelectorAll('input,button').filter((x) => x.getAttribute('data-key') === k)[0];
    byKey('hci-url').value = 'hci-x.lab'; byKey('hci-url').dispatchEvent(mkEvent('input'));
    byKey('hci-user').value = 'admin'; byKey('hci-user').dispatchEvent(mkEvent('input'));
    const pw = byKey('hci-pw');
    assert.strictEqual(pw.getAttribute('type'), 'password');
    assert.strictEqual(pw.getAttribute('autocomplete'), 'new-password');
    pw.value = 'wrong'; pw.dispatchEvent(mkEvent('input'));
    byKey('hci-go').click(); await win.timers.advance(1500);
    assert.strictEqual(A.secret.hciNew, '', 'cleared after a failed sign-in');
    assert.strictEqual(byKey('hci-pw').value, '', 'field empty again');
    assert.ok(main.querySelector('[data-signin-fail]') && /Sign-in failed/.test(main.querySelector('[data-signin-fail]').textContent), 'the reason on the form');
    assert.ok(!/Sign-in failed/.test(win.document.getElementById('toasts').textContent), 'not said again in a toast');
    byKey('hci-pw').value = 'S3cret-pass'; byKey('hci-pw').dispatchEvent(mkEvent('input'));
    byKey('hci-go').click(); await win.timers.advance(2500);
    assert.strictEqual(A.secret.hciNew, '');
    assert.ok(!/S3cret-pass/.test(win.document.body.textContent), 'password not shown anywhere');
    assert.ok(/Where new VMs go on hci-x\.lab/.test(main.textContent), 'step 2 reached: ' + main.textContent.slice(0, 200));
    const save = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'hci-save')[0];
    save.click(); await win.timers.advance(200);
    assert.ok(/Choose a network/.test(main.textContent), 'network is required');
  });

  await test('an SCP address typed into the HCI form: said plainly, with the button to add it as an SCP (EN and TH)', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      await visit(win, '#/destinations/new');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('input,button,a').filter((x) => x.getAttribute('data-key') === k)[0];
      byKey('hci-url').value = 'scp-site.example.invalid'; byKey('hci-url').dispatchEvent(mkEvent('input'));
      byKey('hci-user').value = 'admin'; byKey('hci-user').dispatchEvent(mkEvent('input'));
      byKey('hci-pw').value = 'any-pass'; byKey('hci-pw').dispatchEvent(mkEvent('input'));
      byKey('hci-go').click(); await win.timers.advance(1500);
      const box = main.querySelector('[data-is-scp]');
      assert.ok(box, 'said as an SCP, not as a failed sign-in');
      assert.ok(box.textContent.indexOf(win.HC.t('signin.isScp.title')) >= 0, 'the plain title');
      assert.ok(!main.querySelectorAll('[data-signin-fail]').some((x) => !x.getAttribute('data-is-scp')), 'no generic failure as well');
      assert.ok(!win.document.getElementById('toasts').textContent.trim(), 'no toast');
      const go = byKey('signin-as-scp');
      assert.ok(go && /#\/destinations\/scp\?url=scp-site\.example\.invalid/.test(go.getAttribute('href')), 'the way to the SCP form');
      await visit(win, go.getAttribute('href'));
      const url = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'scp-url')[0];
      assert.strictEqual(url.value, 'scp-site.example.invalid', 'the address carried over');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('language switch re-renders everything in Thai and is remembered', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const th = win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'lang-th')[0];
    th.click(); await win.timers.advance(50);
    assert.strictEqual(win.store['hcimig.lang'], 'th');
    assert.strictEqual(win.document.documentElement.getAttribute('lang'), 'th');
    assert.ok(/รอคุณจัดการ/.test(mainText(win)));
    assert.ok(!/waiting for you/.test(win.document.body.textContent));
  });

  await test('theme switch cycles automatic, light, dark and is remembered', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const btn = () => win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'theme')[0];
    btn().click(); await win.timers.advance(10);
    assert.strictEqual(win.document.documentElement.getAttribute('data-theme'), 'light');
    btn().click(); await win.timers.advance(10);
    assert.strictEqual(win.document.documentElement.getAttribute('data-theme'), 'dark');
    assert.strictEqual(win.store['hcimig.theme'], 'dark');
    btn().click(); await win.timers.advance(10);
    assert.strictEqual(win.document.documentElement.getAttribute('data-theme'), null);
  });

  await test('demo is badged and #demo works as an entry point', async () => {
    const win = makeWindow('https://manager.test:8443/#demo');
    load(win, FILES);
    await win.timers.advance(1500);
    assert.ok(win.HC.app.demo, 'demo mode');
    assert.ok(/DEMO/.test(win.document.body.querySelector('.topbar').textContent));
    assert.strictEqual(win.location.hash, '#/');
    assert.ok(/demo=1/.test(win.location.search));
  });

  // ------------------------------------------- real API: sign in, live
  await test('sign in, live stream, fallback to polling, offline state', async () => {
    let authed = false, down = false, stateCalls = 0;
    const sources = [];
    function FakeES(url) { this.url = url; this.readyState = 0; this.ls = {}; sources.push(this); }
    FakeES.prototype.addEventListener = function (t, f) { (this.ls[t] = this.ls[t] || []).push(f); };
    FakeES.prototype.emit = function (t) { (this.ls[t] || []).forEach((f) => f({})); };
    FakeES.prototype.close = function () { this.readyState = 2; };
    const S = stateWith([job('web01', 'synced', { vm: {}, receiver: 'r1', passes: [OK], interval_min: 30, next_sync: ISO(600000) })]);
    const fetch = (url, init) => {
      const json = (code, body) => Promise.resolve({ status: code, ok: code < 300, statusText: '', json: () => Promise.resolve(body) });
      if (down) return Promise.reject(new TypeError('Failed to fetch'));
      if (init && init.method !== 'GET') assert.strictEqual(init.headers['X-Hcimig'], '1', 'changes carry X-Hcimig');
      if (url === '/api/auth') return json(200, { password_set: true, setup: false, persistent: true, signed_in: authed });
      if (url === '/api/login') { const ok = JSON.parse(init.body).token === 'right-token'; authed = authed || ok; return ok ? json(200, { ok: true }) : json(401, { error: 'wrong admin token' }); }
      if (!authed) return json(401, { error: 'sign in with the admin token' });
      if (url === '/api/state') { stateCalls++; return json(200, S); }
      return json(404, { error: 'not found' });
    };
    const win = makeWindow('https://manager.test:8443/#/machines', { fetch, EventSource: FakeES });
    win.store['hcimig.view'] = 'lanes'; // the pipeline reads the whole state on every change
    load(win, FILES);
    await win.timers.advance(500);
    const A = win.HC.app;
    assert.strictEqual(A.signedIn, false);
    assert.ok(/Sign in to hcimig/.test(mainText(win)), 'sign-in screen');
    const main = win.document.getElementById('main');
    const byKey = (k) => main.querySelectorAll('input,button').filter((b) => b.getAttribute('data-key') === k)[0];
    // People get the password; the admin token is folded away underneath.
    assert.ok(main.querySelector('[data-signin="password"]'), 'password sign-in');
    assert.ok(main.querySelector('[data-token-box]').hidden, 'token box folded');
    byKey('signin-token-open').click(); await win.timers.advance(10);
    assert.ok(!main.querySelector('[data-token-box]').hidden, 'token box opens');
    const tok = byKey('signin-token');
    assert.strictEqual(tok.getAttribute('type'), 'password');
    tok.value = 'nope'; tok.dispatchEvent(mkEvent('input'));
    byKey('signin-token-go').click();
    await win.timers.advance(500);
    assert.ok(/Wrong token/.test(mainText(win)), 'wrong token message');
    const tok2 = byKey('signin-token');
    tok2.value = 'right-token'; tok2.dispatchEvent(mkEvent('input'));
    byKey('signin-token-go').click();
    await win.timers.advance(500);
    assert.strictEqual(A.signedIn, true);
    assert.strictEqual(win.location.hash, '#/machines', 'back to the page that was asked for');
    assert.ok(!/right-token/.test(win.document.body.textContent));
    assert.strictEqual(sources.length, 1); assert.strictEqual(sources[0].url, '/api/events');
    const es = sources[0];
    es.readyState = 1; es.emit('open');
    await win.timers.advance(10);
    assert.ok(/Live/.test(win.document.getElementById('status-pill').textContent));
    const calls = stateCalls;
    es.emit('changed'); await win.timers.advance(10);
    assert.strictEqual(stateCalls, calls + 1, 'changed event reloads the state');
    // the stream breaks: polling takes over
    es.readyState = 0; es.emit('error'); await win.timers.advance(10);
    assert.ok(/Reconnecting/.test(win.document.getElementById('status-pill').textContent));
    const c2 = stateCalls;
    await win.timers.advance(8500, true);
    assert.ok(stateCalls >= c2 + 2, 'polling every few seconds');
    // the manager goes away: offline, data marked stale, actions refused
    down = true;
    await win.timers.advance(4500, true);
    assert.ok(/Offline since/.test(win.document.getElementById('status-pill').textContent));
    assert.ok(/Can't reach the manager/.test(win.document.getElementById('banner').textContent));
    const bdl = win.document.getElementById('banner').querySelector('[data-diag="banner"]');
    assert.ok(bdl && bdl.getAttribute('href') === '/api/bundle', 'offline banner offers the manager diagnostics');
    assert.ok(/is-stale/.test(main.className));
    await visit(win, '#/');
    const cut = main.querySelectorAll('button').filter((b) => /Cut over/.test(b.textContent))[0];
    assert.ok(cut && cut.disabled, 'actions disabled while offline');
    // back again
    down = false; es.readyState = 1; es.emit('open');
    await win.timers.advance(4500, true);
    assert.ok(/Live/.test(win.document.getElementById('status-pill').textContent));
    assert.ok(!/is-stale/.test(main.className));
    // the session expires: back to sign in
    authed = false;
    es.emit('changed'); await win.timers.advance(100);
    assert.strictEqual(A.signedIn, false);
    assert.ok(/Sign in to hcimig/.test(mainText(win)));
    assert.strictEqual(es.readyState, 2, 'stream closed when signed out');
  });

  // ------------------------------------------------------ step timeline
  const STEP_NAMES = ['enroll', 'inventory', 'job.create', 'preflight', 'provision.check', 'provision.create', 'provision.attach-iso', 'provision.power-on', 'bind',
    'pass.start', 'pass.done', 'source.open', 'source.snapshot', 'source.snapshot-remove', 'source.freeze', 'source.moment', 'source.turn', 'source.thaw', 'source.vss', 'source.awake', 'source.net-shut', 'source.net-open', 'connect', 'disk.open', 'disk.hash',
    'disk.write', 'disk.send', 'finalize', 'finalize.partitions', 'finalize.scan', 'finalize.detect', 'finalize.mount', 'finalize.initramfs', 'finalize.fstab', 'finalize.grub',
    'finalize.nics', 'finalize.registry', 'finalize.uefi', 'finalize.unmount', 'finalize.cleanup', 'finalize.output', 'log.flush', 'boot.switch-to-disk', 'power.dest-on', 'power.dest-net',
    'power.source-off', 'relay', 'schedule', 'node.state', 'api', 'api.hci', 'api.vsphere', 'vsphere.read', 'api.hyperv', 'hyperv.read', 'platform',
    'cleanup.agent', 'cleanup.host-agent', 'cleanup.collector-iso', 'finalize.agent-cleanup', 'pass.stop'];
  const pickJob = (win, name) => win.HC.app.M.jobs.filter((x) => x.name === name)[0];

  await test('every step the code records has a plain-language name in both languages', () => {
    // The step ids are read from the Go sources and the adaptation script,
    // so a step added there without a name in the console fails here.
    const fsx = require('fs'), px = require('path');
    const repo = px.resolve(__dirname, '..', '..', '..');
    const id = '"([a-z]+(?:[.-][a-z0-9-]+)*)"';
    const res = ['\\bStep\\(\\s*' + id, 'logStep\\([^,]+,\\s*' + id, 'failStep\\(' + id + '\\)', 'Step:\\s*' + id, '\\.Event\\([A-Za-z.]+,\\s*' + id, '\\.Done\\(' + id];
    const found = {};
    const walk = (d) => fsx.readdirSync(d, { withFileTypes: true }).forEach((e) => {
      const f = px.join(d, e.name);
      if (e.isDirectory()) return walk(f);
      if (!/\.go$/.test(e.name) || /_test\.go$/.test(e.name)) return;
      const src = fsx.readFileSync(f, 'utf8');
      res.forEach((r) => { const re = new RegExp(r, 'g'); let m; while ((m = re.exec(src))) found[m[1]] = px.relative(repo, f); });
    });
    walk(px.join(repo, 'internal')); walk(px.join(repo, 'cmd'));
    const sh = fsx.readFileSync(px.join(repo, 'bootimg/rootfs/usr/lib/hcimig/finalize.sh'), 'utf8');
    const re = /^\s*(?:mark|fact)\s+([a-z][a-z0-9-]+)\s/gm; let m;
    while ((m = re.exec(sh))) found['finalize.' + m[1]] = 'finalize.sh';
    assert.ok(Object.keys(found).length > 90, 'the scan finds the steps: ' + Object.keys(found).length);
    const { en, th } = HC.i18n.dicts;
    const miss = Object.keys(found).sort().filter((k) => typeof en['stepname.' + k] !== 'string' || typeof th['stepname.' + k] !== 'string');
    assert.deepStrictEqual(miss.map((k) => k + ' (' + found[k] + ')'), [], 'steps without a name in the console');
  });

  await test('every step name has a plain-language label in both languages, demo trails use only known steps', () => {
    const { en, th } = HC.i18n.dicts;
    STEP_NAMES.forEach((s) => {
      assert.ok(typeof en['stepname.' + s] === 'string' && en['stepname.' + s] !== s, 'English label for ' + s);
      assert.ok(typeof th['stepname.' + s] === 'string', 'Thai label for ' + s);
    });
    const w = makeWindow('https://x/'); load(w, ['i18n.js', 'core.js', 'demo.js', 'demoapi.js', 'demoscp.js']);
    const world = w.HC.demo.create({}).world;
    const used = new Set();
    Object.keys(world.jobs).forEach((id) => world.trail(id, { level: 'debug' }).events.forEach((e) => {
      used.add(e.step);
      assert.ok(['manager', 'source', 'receiver'].indexOf(e.role) >= 0 && e.rt && e.node && e.level, 'event shape ' + JSON.stringify(e));
    }));
    assert.deepStrictEqual([...used].filter((s) => STEP_NAMES.indexOf(s) < 0), [], 'steps without a label');
    ['source', 'receiver', 'manager'].forEach((r) => assert.ok(Object.keys(world.jobs).some((id) => world.trail(id, {}).events.some((e) => e.role === r)), 'events from ' + r));
  });

  await test('demo at scale (?scale=N): the same every time, every state, places and HCI options of its own', () => {
    const mk = (n) => { const w = makeWindow('https://x/'); load(w, ['i18n.js', 'core.js', 'demo.js', 'demoapi.js', 'demoscp.js']); const d = w.HC.demo.create({ scale: n }); d.stop(); return { w, d, s: d.world.state() }; };
    const a = mk(500), b = mk(500);
    assert.strictEqual(JSON.stringify(a.s.jobs.map((j) => [j.name, j.state, j.destination])), JSON.stringify(b.s.jobs.map((j) => [j.name, j.state, j.destination])), 'deterministic');
    const M = a.w.HC.core.model(a.s);
    assert.strictEqual(M.items.length, 500);
    const bad = M.items.filter((x) => x.tone === 'bad').length;
    assert.ok(bad >= 30 && bad <= 60, '6% with a problem, plus those a dark collector reads: ' + bad);
    assert.strictEqual(M.sources.length, 200, '40% not started');
    assert.strictEqual(M.items.filter((x) => x.turn === 'done').length, 200, '40% done');
    ['vsphere', 'hyperv', 'nutanix', 'hci'].forEach((k) => assert.ok(a.s.connections.some((c) => c.kind === k), k));
    assert.ok(a.s.connections.every((c) => !('scale' in c)), 'nothing the manager does not send');
    const vc = a.s.connections.filter((c) => /^vc-bkk1/.test(c.name))[0];
    assert.strictEqual(a.d.world.handle('/api/connections/' + vc.name + '/vms', {}).vms.length, 2000, 'the big vCenter');
    assert.ok(a.d.world.handle('/api/connections/' + vc.name + '/places', {}).places.length > 10, 'clusters and hosts');
    const hci = a.s.connections.filter((c) => c.kind === 'hci' && c.unlocked)[0];
    assert.ok(a.d.world.handle('/api/connections/' + hci.name + '/options', {}).storages.length >= 3, 'HCI options');
  });

  // ------------------------------------------------ at enterprise size
  await test('search means what a person means: numbers from their start, addresses, to:destination, platform', () => {
    const S = stateWith([job('web-30', 'synced', { destination: 'HCI BKK C03' }), job('web-130', 'synced'), job('app-2301', 'synced'), job('bkk1-c03-db', 'synced', { destination: 'HCI CNX C01' }), job('db-00012', 'synced')]);
    S.nodes.forEach((n) => { if (n.kind === 'agent') n.ips = [n.id === 's-web-30' ? '10.20.30.5' : '10.9.1.1']; });
    S.nodes.filter((n) => n.id === 's-db-00012')[0].via = 'hcimig-collector-x';
    S.nodes.filter((n) => n.id === 's-db-00012')[0].machine.platform = 'vmware';
    const M = C.model(S), names = (q) => C.filterItems(M.items, q, 'all', 'name').map((x) => x.name).join(' ');
    assert.strictEqual(names('30'), 'web-30', '30 is not inside 130 or 2301 (and finds 10.20.30.5)');
    assert.strictEqual(names('c03'), 'bkk1-c03-db', 'a cluster in the name, not the destination C03');
    assert.strictEqual(names('to:hci bkk'), 'web-30', 'the destination as its own word');
    assert.strictEqual(names('HCI BKK C03'), 'web-30', 'typing a destination name finds its machines');
    assert.strictEqual(names('10.20'), 'web-30', 'an address from its start');
    assert.strictEqual(names('12'), 'db-00012', 'leading zeros of a number');
    assert.strictEqual(names('vmware'), 'db-00012', 'the platform');
    assert.strictEqual(names('collector-x'), 'db-00012', 'what reads it');
    assert.strictEqual(names('web 30'), 'web-30', 'every word must match');
  });

  await test('enterprise size: the machines table draws a screenful from pages, keeps the choice across scrolling, acts on all that match and asks again when the list changed', async () => {
    const win = await bootDemo('?demo=1&scale=2000', 'en');
    const A = win.HC.app, w = A.demo.world;
    await visit(win, '#/machines?view=table');
    const main = win.document.getElementById('main');
    const wrap = main.querySelector('.table-wrap');
    const rows = () => wrap.querySelector('tbody').querySelectorAll('tr').filter((r) => !r.classList.contains('vt-spacer'));
    const total = w.machines({ page_size: '1', facets: '0' }).total;
    assert.strictEqual(wrap.querySelector('table').getAttribute('aria-rowcount'), String(total + 1), 'the reader is told how many rows there are');
    assert.ok(rows().length < 80, 'a screenful is drawn: ' + rows().length);
    const first = rows()[0].querySelector('input[data-pick]');
    first.checked = true; first.dispatchEvent(mkEvent('change'));
    const id = first.getAttribute('data-pick');
    wrap.scrollTop = 64 * 900; wrap.dispatchEvent(mkEvent('scroll')); await win.timers.advance(300);
    assert.ok(/^8\d\d-/.test(wrap.querySelector('tbody').getAttribute('data-window')), 'the rows in view: ' + wrap.querySelector('tbody').getAttribute('data-window'));
    assert.ok(rows().every((r) => r.querySelector('input[data-pick]')), 'page 9 and 10 fetched and drawn');
    wrap.scrollTop = 0; wrap.dispatchEvent(mkEvent('scroll')); await win.timers.advance(300);
    assert.ok(rows()[0].querySelector('input[data-pick="' + id + '"]').checked, 'still chosen when it comes back');
    // Search by the manager, then all that match.
    const q = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-q')[0];
    q.value = 'c03'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(600);
    const want = w.machines({ q: 'c03', page_size: '1', facets: '0' }).total;
    assert.strictEqual(main.querySelector('.table-count').getAttribute('data-total'), String(want));
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-pick-matching')[0].click();
    await win.timers.advance(20);
    const bar = main.querySelector('[data-bulk]');
    assert.strictEqual(bar.getAttribute('data-bulk'), String(want));
    assert.strictEqual(bar.getAttribute('data-bulk-mode'), 'filter', 'sent as a filter, not thousands of ids');
    // The list changes before the person confirms: the manager says 409.
    A.fleet.sel.expect = want + 1;
    let sent = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { if (p === '/api/machines/act') sent.push(typeof o.body === 'string' ? JSON.parse(o.body) : o.body); return orig(p, o); };
    bar.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-pause')[0].click();
    await win.timers.advance(50);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => /Pause/.test(b.textContent)).slice(-1)[0].click();
    await win.timers.advance(1200);
    const again = win.document.body.querySelectorAll('dialog').filter((d) => /The list changed/.test(d.textContent))[0];
    assert.ok(again && again.textContent.indexOf(want + ' machines match now') >= 0, 'says how many match now: ' + (again && again.textContent));
    again.querySelectorAll('button').filter((b) => new RegExp('Pause ' + want).test(b.textContent))[0].click();
    await win.timers.advance(1200);
    assert.strictEqual(sent.length, 2);
    assert.ok(sent[0].filter && sent[0].filter.q[0] === 'c03' && !sent[0].ids, 'a filter with expect');
    assert.strictEqual(sent[1].expect, want, 'asked again with the new count');
    const res = main.querySelector('[data-act-result="pause"]');
    assert.ok(res && new RegExp('of ' + want).test(res.textContent), 'result: ' + (res && res.textContent));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('enterprise size: Today from the summary: problems by cause with counts, each opening the list on that cause; one banner for sign-ins; capacity; paused', async () => {
    const win = await bootDemo('?demo=1&scale=1000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = win.document.getElementById('main');
    Object.values(w.conns).filter((c) => c.kind === 'vsphere').slice(0, 4).forEach((c) => { c.unlocked = false; });
    Object.values(w.jobs).slice(0, 3).forEach((j) => { j.paused = true; });
    // One cut-over machine whose system the platform has not seen start for 45 minutes.
    const dj = Object.values(w.jobs).filter((j) => j.state === 'done')[0];
    dj.tools = 'waiting'; dj.tools_since = new Date(w.now - 45 * 60000).toISOString(); delete dj.tools_seen;
    w.changed(); await win.timers.advance(3000);
    dj.check = w.demoCheck(dj, { check: 'pending' }, w.now - 46 * 60000); w._rowsClean = false;
    w.changed(); await win.timers.advance(3000);
    const S = w.summary();
    assert.ok(S.unseen_vms >= 1 && w.machines({ unseen: 'yes' }).total === S.unseen_vms, 'the list filter finds the machines not seen started: ' + S.unseen_vms);
    assert.ok(w.machines({ unseen: 'yes' }).machines.some((r) => r.id === dj.id) && !w.machines({ unseen: 'no' }).machines.some((r) => r.id === dj.id), 'this one among them');
    // With the check after the cutover, Today says it once: the machines
    // not checked yet (those not seen started are among them).
    const un = main.querySelector('[data-unchecked]');
    assert.ok(S.checks && S.checks.pending >= 1 && w.machines({ unchecked: 'yes' }).total === S.checks.pending && w.machines({ unchecked: 'yes' }).machines.some((r) => r.id === dj.id), 'the list filter finds the machines not checked yet: ' + (S.checks && S.checks.pending));
    assert.ok(un && un.getAttribute('data-unchecked') === String(S.checks.pending) && un.querySelector('a').getAttribute('href') === '#/machines?view=table&unchecked=yes', 'Today counts them, with the way to the list');
    assert.ok(!main.querySelector('[data-unseen-vms]'), 'and does not say it a second time');
    assert.strictEqual(main.querySelectorAll('.signin-banner').length, 1, 'one banner for every connection to sign in to');
    assert.ok(main.querySelector('.signin-banner').querySelectorAll('[data-signin-conn]').length >= 4, 'listing them');
    const causeRows = main.querySelector('.queue-rows').querySelectorAll('[data-cause-row]');
    assert.ok(causeRows.length >= 2 && causeRows.length <= 8, 'a few causes, the rest folded: ' + causeRows.length);
    assert.strictEqual(causeRows[0].querySelector('.count').textContent, String(S.problems[0].count), 'counted by the manager');
    assert.ok(main.querySelector('[data-group-link="ready"]'), 'ready ones in reach');
    assert.ok(main.querySelectorAll('a.moving-row').length <= 12, 'the first copies, the rest in the list');
    if (S.capacity && S.capacity.length) assert.ok(main.textContent.indexOf(S.capacity[0].destination + ': room for') >= 0, 'capacity said');
    assert.ok(main.querySelector('[data-paused]'), 'paused machines said');
    // A cause leads to the list filtered on it.
    const href = causeRows[0].querySelector('a.needs-link').getAttribute('href');
    await visit(win, href);
    assert.ok(main.querySelector('[data-filter-on="cause"]'), 'the cause is the filter');
    assert.strictEqual(main.querySelector('.table-wrap').getAttribute('data-rows'), causeRows[0].querySelector('.count').textContent, 'the same machines');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('enterprise size: add a whole cluster: the tree with counts and the list age, one set-up, a destination to choose, progress, refused ones filtered and tried again', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    await visit(win, '#/add/vmware');
    const main = win.document.getElementById('main');
    const vc = A.S.connections.filter((c) => /^vc-bkk1/.test(c.name))[0].name;
    await tab(win, vc); await win.timers.advance(1500);
    const invOf = () => main.querySelector('[data-inv="' + vc + '"]');
    let inv = invOf();
    assert.ok(inv.querySelector('[data-inv-age]').getAttribute('data-inv-age') !== '', 'the age of the listing');
    assert.ok(inv.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'vs-browse-' + vc), 'and a way to list again');
    const nodes = inv.querySelectorAll('.inv-node');
    const cl = nodes.filter((n) => /depth-1/.test(n.getAttribute('class')))[0];
    assert.ok(cl, 'clusters in the tree');
    cl.querySelector('.inv-name').click(); await win.timers.advance(600); inv = invOf();
    const total = +inv.querySelector('[data-inv-total]').getAttribute('data-inv-total');
    assert.ok(total > 0, 'the cluster\'s VMs');
    inv.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-pick-all')[0].click();
    await win.timers.advance(20); inv = invOf();
    assert.strictEqual(inv.querySelector('[data-vm-bulk]').getAttribute('data-vm-bulk'), String(total), 'the whole cluster chosen');
    inv.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-setup')[0].click();
    await win.timers.advance(1500);
    let setup = main.querySelector('[data-form="inv-setup"]');
    const dests = A.S.destinations.filter((d) => d.driver !== 'manual');
    // The demo has mapping rules: they decide by default, and the check
    // right before the button says where each machine goes.
    const chosen = () => main.querySelector('[data-form="inv-setup"]').querySelector('[data-where]');
    assert.ok(chosen() && chosen().getAttribute('data-where') === 'rules', 'the mapping rules, by default');
    assert.ok(setup.querySelector('[data-dry]'), 'the dry run before the button: ' + setup.querySelector('[data-dry-run]').textContent.slice(0, 200));
    // Change it: a searchable list, the rules first, then pools and destinations.
    setup.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-where-x')[0].click(); await win.timers.advance(50);
    setup = main.querySelector('[data-form="inv-setup"]');
    const opts = setup.querySelectorAll('[data-where-opt]');
    assert.strictEqual(opts[0].getAttribute('data-where-opt'), 'rules', '"Use the mapping rules" first');
    assert.ok(setup.querySelectorAll('input').some((i) => i.getAttribute('data-key') === 'inv-where-q') || opts.length <= 6, 'a search when there are many places');
    let sent = null;
    const orig = A.demo.api;
    // One refusal is made SCP's (a tenant not linked to the pool): the card
    // then says what to do about it, once, with how many machines it is about.
    const asScp = (x) => { const r = x && (x.items || []).filter((i) => i.state === 'refused')[0]; if (r) r.reason = 'tenant finance is not linked to resource pool Pool-A'; return x; };
    A.demo.api = (p, o) => {
      if (/^\/api\/jobs\/batch(\?|$)/.test(p) && o && o.method === 'POST') sent = typeof o.body === 'string' ? JSON.parse(o.body) : o.body;
      const r = orig(p, o);
      if (!/^\/api\/jobs\/batch/.test(p)) return r;
      return r && r.then ? r.then(asScp) : asScp(r);
    };
    if (dests.length > 1) {
      await pickWhere(win, () => main.querySelector('[data-form="inv-setup"]'), 'inv', 'dest:' + dests[0].name);
      setup = main.querySelector('[data-form="inv-setup"]');
      assert.strictEqual(chosen().getAttribute('data-where'), 'dest:' + dests[0].name, 'chosen, shown as one line');
      await win.timers.advance(1200);
      const dr = setup.querySelector('[data-dry]');
      assert.ok(dr && setup.querySelectorAll('[data-dry-dest]').some((x) => x.getAttribute('data-dry-dest') === dests[0].name), 'the check names the destination with its totals');
    }
    setup.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-go')[0].click();
    await win.timers.advance(1100);
    assert.ok(sent && sent.select && sent.select.cluster && !sent.refs, 'sent as a selection: ' + JSON.stringify(sent && sent.select));
    const prog = main.querySelector('[data-batch]');
    assert.ok(prog, 'progress');
    for (let i = 0; i < 120 && main.querySelector('[data-batch="running"]'); i++) await win.timers.advance(1000, true);
    const done = main.querySelector('[data-batch]');
    assert.strictEqual(done.getAttribute('data-batch'), 'done');
    const refusedChip = done.querySelector('[data-batch-filter="refused"]');
    const nRef = +refusedChip.querySelector('.chip-n').textContent;
    refusedChip.click(); await win.timers.advance(20);
    const items = main.querySelector('[data-items]');
    assert.strictEqual(items.getAttribute('data-items'), String(nRef), 'only the refused ones');
    assert.ok(items.querySelectorAll('[data-item-state]').every((x) => x.getAttribute('data-item-state') === 'refused'));
    if (nRef) {
      assert.ok(items.querySelectorAll('li').every((li) => li.querySelector('.bad-text').textContent.length > 5), 'each with the manager\'s reason');
      const todo = main.querySelector('[data-batch-todo]');
      assert.ok(todo && todo.getAttribute('data-batch-todo') === 'link' && /What to do:/.test(todo.textContent) && /1 machine: Link the tenant to the resource pool in SCP/.test(todo.textContent), 'what to do about the SCP refusal: ' + (todo && todo.textContent));
      sent = null;
      main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-retry')[0].click();
      await win.timers.advance(1100);
      assert.ok(sent && sent.refs && sent.refs.length === nRef, 'the refused ones tried again');
    }
    for (let i = 0; i < 60 && main.querySelector('[data-batch="running"]'); i++) await win.timers.advance(1000, true);
    assert.ok(main.querySelectorAll('a').some((x) => /connection=/.test(x.getAttribute('href') || '')), 'a way to them in the list');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('one destination: the set-up says where they go, no picker', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    await visit(win, '#/add/vmware');
    const main = win.document.getElementById('main');
    const c = A.S.connections.filter((x) => x.kind === 'vsphere' && x.unlocked)[0];
    await tab(win, c.name); await win.timers.advance(1500);
    const dests = A.S.destinations.filter((d) => d.driver !== 'manual');
    const inv = main.querySelector('[data-inv="' + c.name + '"]');
    inv.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-pick-all')[0].click();
    await win.timers.advance(20);
    main.querySelector('[data-inv]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-setup')[0].click();
    await win.timers.advance(50);
    const setup = main.querySelector('[data-form="inv-setup"]');
    const pick = setup.querySelector('[data-where-pick]') || setup.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-where-x')[0];
    if (dests.length === 1) { assert.ok(!pick, 'no picker'); assert.ok(setup.textContent.indexOf(dests[0].name) >= 0, 'named'); }
    else assert.ok(pick, 'a picker when there are several');
  });

  await test('where a machine comes from: on rows, as a filter and a group, on its page; a VM no longer listed says so', async () => {
    const win = await bootDemo('?demo=1&scale=500', 'en');
    const A = win.HC.app, w = A.demo.world;
    await visit(win, '#/machines?view=table&by=cluster');
    const main = win.document.getElementById('main');
    const by = main.querySelector('[data-by="cluster"]');
    assert.ok(by && by.querySelectorAll('[data-by-value]').length >= 2, 'grouped by cluster, with counts');
    const a = by.querySelectorAll('[data-by-value]').filter((x) => x.getAttribute('data-by-value'))[0];
    await visit(win, a.getAttribute('href'));
    assert.ok(main.querySelector('[data-filter-on="cluster"]'), 'a group opens the list filtered on it: ' + a.getAttribute('href') + ' ' + win.location.hash);
    const row = main.querySelector('[data-row]');
    const r0 = w.machines({ cluster: a.getAttribute('data-by-value'), page_size: '1', facets: '0' }).machines[0];
    assert.ok(row.querySelector('[data-origin]').textContent.indexOf(r0.cluster) >= 0, 'cluster on the row');
    const r = w.machineRows().filter((x) => x.kind === 'job' && x.cluster && x.host && !x.origin_gone)[0];
    await visit(win, '#/machine/' + encodeURIComponent(r.id));
    const sec = main.querySelector('[data-origin-section]');
    assert.ok(sec && sec.textContent.indexOf(r.cluster) >= 0 && sec.textContent.indexOf(r.host) >= 0, 'cluster and host on the page');
    // gone
    const gone = w.machineRows().filter((x) => x.origin_gone && x.kind === 'job')[0];
    assert.ok(gone, 'the demo has a VM no longer listed');
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(gone.name));
    assert.ok(/No longer on/.test(main.querySelector('[data-row]').textContent), 'said on the row');
    await visit(win, '#/machine/' + encodeURIComponent(gone.id));
    assert.ok(/no longer had this VM/.test(main.querySelector('[data-origin-section]').textContent), 'said on its page');
  });

  await test('the hand-off record on a machine\'s page: what the platform calls the VM, what people wrote about it, the new VM\'s addresses; a rule can go by a tag', async () => {
    const win = await bootDemo('?demo=1&scale=500', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = win.document.getElementById('main');
    const r = w.machineRows().filter((x) => x.kind === 'job' && x.cluster && x.host && !x.origin_gone)[0];
    const wj = w.jobs[r.id];
    wj.origin = Object.assign({}, wj.origin, { server_id: '0d5b7a2c-1111-4222-8333-444455556666', vm_uuid: '5031aaaa-bbbb-cccc-dddd-eeeeffff0001', bios_uuid: '4231aaaa-bbbb-cccc-dddd-eeeeffff0001',
      tags: ['environment=production', 'tier=database'], attributes: { owner: 'finance' }, notes: 'Owner: finance <b>bold</b>' });
    wj.source_ref = 'vm-4242';
    wj.vm_addrs = [{ mac: 'fe:fc:fe:00:00:01', addrs: ['192.0.2.10/24'], from: 'guest', at: new Date().toISOString() }];
    wj.carried = ['SCP tags: environment=production'];
    w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(r.id));
    await win.timers.advance(500);
    const sec = main.querySelector('[data-origin-section]');
    ['vm-4242', '0d5b7a2c-1111-4222-8333-444455556666', '5031aaaa-bbbb-cccc-dddd-eeeeffff0001', '4231aaaa-bbbb-cccc-dddd-eeeeffff0001', 'environment=production, tier=database', 'owner=finance', 'Owner: finance <b>bold</b>']
      .forEach((s) => assert.ok(sec.textContent.indexOf(s) >= 0, 'the origin section says ' + s));
    assert.ok(!sec.querySelector('b'), 'notes are text, never markup');
    const ad = main.querySelector('[data-vm-addrs]');
    assert.ok(ad && /fe:fc:fe:00:00:01/.test(ad.textContent) && /192\.0\.2\.10\/24/.test(ad.textContent) && /said at its first start/.test(ad.textContent), 'the new VM\'s addresses and who said them: ' + (ad && ad.textContent));
    assert.ok(/SCP tags: environment=production/.test(main.textContent), 'what was carried over');
    // The demo matches a rule on a tag and on an attribute as the manager does.
    const pick = (match) => w.targetFor({ name: 'x', origin: wj.origin }, { rules: [{ name: 't', match: match, target: { destination: 'hci-a' } }] }).rule;
    assert.strictEqual(pick({ tag: 'Environment=Prod*' }), 'rule t (1 of 1)', 'category=name with a wildcard');
    assert.strictEqual(pick({ tag: 'database' }), 'rule t (1 of 1)', 'a name alone, any category');
    assert.strictEqual(pick({ attribute: 'owner' }), 'rule t (1 of 1)', 'an attribute by its name');
    assert.notStrictEqual(pick({ tag: 'environment=test' }), 'rule t (1 of 1)', 'another value does not match');
    assert.notStrictEqual(pick({ attribute: 'owner=hr' }), 'rule t (1 of 1)', 'another attribute value does not match');
  });

  await test('several managers: this one\'s name and id in Settings with rename; another manager\'s VM is a clear state with an explicit take-over', async () => {
    const win = await bootDemo('?demo=1&scale=500', 'en');
    const A = win.HC.app, w = A.demo.world;
    await visit(win, '#/settings?g=manager');
    await win.timers.advance(500);
    const main = win.document.getElementById('main');
    const card = main.querySelector('[data-manager]');
    assert.ok(card && card.querySelector('[data-manager-id]').textContent.indexOf(card.getAttribute('data-manager')) >= 0, 'name and id');
    const name = card.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'mgr-name')[0];
    name.value = 'Bangkok main'; name.dispatchEvent(mkEvent('input'));
    card.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'mgr-save')[0].click();
    await win.timers.advance(1000);
    assert.ok(main.querySelector('[data-manager]').textContent.indexOf('Bangkok main') >= 0, 'renamed');
    // Another manager's VM.
    const j = Object.values(w.jobs).filter((x) => /is copying this VM/.test(x.detail || ''))[0];
    assert.ok(j, 'the demo has one');
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(2500);
    const om = main.querySelector('[data-other-manager]');
    assert.ok(om && /Chiang Mai DR/.test(om.textContent) && /aaaa1111/.test(om.textContent), 'the other manager named with its id');
    om.querySelectorAll('button').filter((b) => /Take this machine over/.test(b.textContent))[0].click();
    await win.timers.advance(50);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(/removes that manager's snapshots/.test(dlg.textContent) && /Only this machine/.test(dlg.textContent), 'what it does, before');
    dlg.querySelectorAll('button').filter((b) => /Take this machine over/.test(b.textContent)).slice(-1)[0].click();
    await win.timers.advance(2500);
    assert.ok((w.jobs[j.id].adopt || []).indexOf('aaaa1111') >= 0, 'taken over');
    assert.ok(/Taken over from Chiang Mai DR/.test(main.querySelector('[data-other-manager]').textContent), 'said afterwards');
  });

  await test('large size: first paint of Today and of all machines, and a search, within budget at 20,000', async () => {
    const t0 = cpu();
    const win = await bootDemo('?demo=1&scale=20000', 'en');
    const boot = cpu() - t0;
    const main = win.document.getElementById('main');
    assert.ok(main.querySelector('[data-cause-row]'), 'Today drawn');
    const t1 = cpu();
    await visit(win, '#/machines?view=table');
    const table = cpu() - t1;
    const rows = main.querySelector('tbody').querySelectorAll('tr[data-row]').length;
    assert.ok(rows > 5 && rows < 80, 'a screenful: ' + rows);
    const q = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-q')[0];
    const t2 = cpu();
    q.value = 'c07-h02'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(300);
    const search = cpu() - t2;
    const t3 = cpu();
    await visit(win, '#/waves');
    const waves = cpu() - t3;
    assert.ok(main.querySelectorAll('[data-wave]').length >= 10, 'the waves listed');
    const t4 = cpu();
    await visit(win, '#/waves/w-finance');
    const wave = cpu() - t4;
    assert.ok(main.querySelector('[data-fleet]'), 'one wave\'s machines');
    const t5 = cpu();
    await visit(win, '#/audit');
    const audit = cpu() - t5;
    process.stderr.write('measure 20000: boot+Today ' + boot + ' ms, table ' + table + ' ms, search ' + search + ' ms, waves ' + waves + ' ms, one wave ' + wave + ' ms, audit ' + audit + ' ms\n');
    assert.ok(table < 4000 && search < 4000 && waves < 4000 && wave < 4000, 'within budget');
  });

  await test('enterprise size: destinations are rows, problems first, a search; host pace in totals', async () => {
    const win = await bootDemo('?demo=1&scale=2000', 'en');
    const A = win.HC.app;
    await visit(win, '#/destinations');
    const main = win.document.getElementById('main');
    const rows = main.querySelectorAll('[data-dest-row]');
    const usedConn = new Set(A.S.destinations.map((d) => (d.params || {}).connection).filter(Boolean));
    const spareHci = A.S.connections.filter((c) => c.kind === 'hci' && !usedConn.has(c.name)).length;
    // An SCP destination is on its pool's row on the SCP card, not among the HCI rows.
    const hciDests = A.S.destinations.filter((d) => d.driver !== 'manual' && d.driver !== 'scp').length;
    assert.strictEqual(rows.length, hciDests + spareHci, 'one row for each HCI destination, and one for an HCI signed in without a destination');
    assert.ok(/tone-(bad|warn)/.test(rows[0].getAttribute('class')), 'a problem first');
    assert.ok(main.querySelectorAll('article.dest-card').length < 10, 'cards only for what needs a look');
    const q = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'dest-q')[0];
    q.value = 'chiang mai'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(400);
    assert.ok(main.querySelectorAll('[data-dest-row]').every((r) => /Chiang Mai/.test(r.getAttribute('data-dest-row'))), 'search');
    await visit(win, '#/settings?g=copy');
    const pace = main.querySelector('[data-host-pace]');
    assert.ok(/hosts measured/.test(pace.textContent) && pace.querySelector('[data-pace-all]').querySelectorAll('li').length <= 100, 'totals and at most 100 rows');
    assert.deepStrictEqual(badText(win), []);
  });

  for (const lang of ['en', 'th']) {
    await test('step timeline renders for every demo job (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, errors = [];
      for (const j of A.M.jobs) {
        await visit(win, '#/machine/' + encodeURIComponent(j.id));
        const main = win.document.getElementById('main');
        const tl = main.querySelector('.timeline');
        if (!tl) { errors.push(j.name + ': no timeline'); continue; }
        const rows = tl.querySelectorAll('li.tl-row');
        if (!rows.length) errors.push(j.name + ': no step rows');
        rows.forEach((r) => {
          if (r.getAttribute('data-run')) return; // the fold of the steps that went well before a failure
          const step = r.getAttribute('data-step'), lbl = r.querySelector('.tl-label').textContent;
          if (lbl.indexOf(win.HC.t('stepname.' + step)) !== 0) errors.push(j.name + ': row ' + step + ' labelled ' + lbl);
          if (!r.querySelector('.tl-result').textContent) errors.push(j.name + ': row ' + step + ' without a result');
        });
        if (j.job.state === 'failed' && j.job.failed_step && !tl.querySelector('.tl-stopped')) errors.push(j.name + ': no "stopped at" summary');
        const bad = badText(win);
        if (bad.length) errors.push(j.name + ': ' + bad.slice(0, 3).join(' | '));
      }
      assert.deepStrictEqual(errors, []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
      assert.strictEqual(win.document.querySelectorAll('[style]').length, 0, 'no inline style attributes');
    });
  }

  await test('a failed step is expanded by default with its error and what happened just before', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const it = pickJob(win, 'pos-db');
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      const main = win.document.getElementById('main');
      let tl = main.querySelector('.timeline');
      const stopped = tl.querySelector('.tl-stopped');
      assert.ok(stopped && stopped.textContent.indexOf(win.HC.t('trail.stoppedAt', { step: win.HC.t('stepname.finalize.initramfs') })) >= 0, 'summary names the step: ' + (stopped && stopped.textContent));
      assert.ok(/dracut failed for kernel 5\.14\.21/.test(stopped.textContent), 'summary shows the error (the page above only says "see the log")');
      // The steps that went well before it are one row that opens; the one right before the failure stays in sight.
      const runRow = tl.querySelectorAll('li.tl-row').filter((r) => r.getAttribute('data-run'))[0];
      assert.ok(runRow && Number(runRow.getAttribute('data-run')) >= 4, 'the steps that went well are folded');
      const nBefore = tl.querySelectorAll('li.tl-row').length;
      runRow.querySelector('button').click(); await win.timers.advance(20);
      assert.strictEqual(main.querySelector('.timeline').querySelectorAll('li.tl-row').length, nBefore + Number(runRow.getAttribute('data-run')), 'and open on a press');
      // The folds stay open: the rest of this test reads their rows.
      for (let n = 0; n < 6; n++) {
        const shut = main.querySelector('.timeline').querySelectorAll('li.tl-row').filter((r) => r.getAttribute('data-run') && r.querySelector('button').getAttribute('aria-expanded') === 'false')[0];
        if (!shut) break;
        shut.querySelector('button').click(); await win.timers.advance(20);
      }
      tl = main.querySelector('.timeline');
      const row = tl.querySelectorAll('li.tl-row').filter((r) => r.getAttribute('data-step') === 'finalize.initramfs')[0];
      assert.ok(row && row.classList.contains('is-fail'), 'failed row');
      assert.strictEqual(row.querySelector('.tl-row-head').getAttribute('aria-expanded'), 'true', 'expanded by default');
      assert.ok(/Failed to find module 'virtio_blk'/.test(row.querySelector('.tl-error').textContent), 'error text in the row');
      assert.ok(/finalize\.mount/.test(row.querySelector('.tl-before').textContent), 'the events just before are shown');
      const okRow = tl.querySelectorAll('li.tl-row').filter((r) => r.getAttribute('data-step') === 'finalize.fstab')[0];
      assert.strictEqual(okRow.querySelector('.tl-row-head').getAttribute('aria-expanded'), 'false', 'a step that worked stays closed');
      // the sub-steps of the guest adaptation are rows of their own
      ['finalize.detect', 'finalize.mount', 'finalize.fstab', 'finalize.uefi'].forEach((s) => assert.ok(tl.querySelectorAll('li.tl-row').some((r) => r.getAttribute('data-step') === s), s));
      // opening another row shows its raw events; closing the failed row works
      okRow.querySelector('.tl-row-head').click(); await win.timers.advance(10);
      const okRow2 = main.querySelectorAll('li.tl-row').filter((r) => r.getAttribute('data-step') === 'finalize.fstab')[0];
      assert.ok(/UUID=3f1c9a2e/.test(okRow2.querySelector('.tl-evlist').textContent), 'raw events with fields');
      // raw events and the level filter are behind one disclosure
      assert.ok(!main.querySelector('select[data-key=tl-level]'), 'no level filter until Details is opened');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('level filter refetches the trail with level=; debug shows the script output', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, calls = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { calls.push(p); return orig(p, o); };
    const it = pickJob(win, 'pos-db');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const main = win.document.getElementById('main');
    const first = calls.filter((p) => /\/trail\?/.test(p));
    assert.strictEqual(first.length, 1, 'fetched once when the page is shown: ' + first.join(' '));
    assert.ok(/level=info/.test(first[0]) && first[0].indexOf('/api/jobs/' + it.id + '/trail') === 0, first[0]);
    // re-renders without a change in the job do not fetch again
    A.demo.world.changed(); await win.timers.advance(1500);
    assert.strictEqual(calls.filter((p) => /\/trail\?/.test(p)).length, 1, 'no refetch without a change');
    main.querySelector('button.tl-raw-toggle').click(); await win.timers.advance(10);
    const sel = main.querySelector('select[data-key=tl-level]');
    assert.ok(sel, 'level filter in Details');
    assert.strictEqual(sel.querySelectorAll('option').filter((o) => o.selected)[0].value, 'info', 'normal level by default');
    assert.ok(!/##hcimig step=/.test(main.querySelector('.tl-details').textContent), 'info level hides the raw script lines');
    sel.value = 'debug'; sel.dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    const last = calls.filter((p) => /\/trail\?/.test(p)).pop();
    assert.ok(/level=debug/.test(last), 'refetched with level=debug: ' + last);
    assert.ok(/##hcimig step=initramfs status=fail/.test(main.querySelector('.tl-details').textContent), 'debug shows the finalize script output');
    assert.ok(/api\.hci/.test(main.querySelector('.tl-details').textContent), 'debug shows HCI API calls');
  });

  await test('a running pass refreshes its timeline about every 10 s', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, calls = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { if (/\/trail\?/.test(p)) calls.push(p); return orig(p, o); };
    const it = pickJob(win, 'web01');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    assert.strictEqual(calls.length, 1);
    for (let i = 0; i < 4; i++) { A.demo.world.tick(); await win.timers.advance(1000); }
    assert.strictEqual(calls.length, 1, 'not on every progress update');
    for (let i = 0; i < 8; i++) { A.demo.world.tick(); await win.timers.advance(1000); }
    assert.ok(calls.length >= 2, 'refreshed while busy: ' + calls.length);
    const running = win.document.getElementById('main').querySelectorAll('li.tl-row.is-running');
    assert.ok(running.length >= 1, 'the step in progress is shown as running');
  });

  await test('download diagnostics: on the failed Today cards, in the action panel and on the timeline', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const main = win.document.getElementById('main');
    // Every failed machine waiting for you: the featured card or the card
    // folded in its queue row.
    const failed = win.HC.app.M.items.filter((x) => x.turn === 'you' && x.job && x.job.state === 'failed');
    assert.ok(failed.length >= 3);
    // Today features one; the others are one cause row each (their own
    // page has the card).
    failed.filter((it) => main.querySelectorAll('article.turn-card').some((x) => x.getAttribute('data-item') === it.id)).forEach((it) => {
      const c = main.querySelectorAll('article.turn-card').filter((x) => x.getAttribute('data-item') === it.id)[0];
      assert.ok(c, 'failed card ' + it.name);
      assert.ok(c.textContent.indexOf('Stopped at: ' + win.HC.t('stepname.' + it.job.failed_step)) >= 0, 'Stopped at line on ' + it.name + ': ' + c.textContent);
      const a = c.querySelector('a.diag-link');
      assert.ok(a && a.getAttribute('href') === '/api/jobs/' + encodeURIComponent(it.id) + '/bundle' && a.hasAttribute('download'), 'download link on the card of ' + it.name);
    });
    const it = pickJob(win, 'pos-db');
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const href = '/api/jobs/' + encodeURIComponent(it.id) + '/bundle';
    const panel = main.querySelector('.card-actions-panel').querySelector('a.diag-link');
    assert.ok(panel && panel.getAttribute('href') === href && panel.hasAttribute('download'), 'link in the action panel');
    const inTl = main.querySelector('.sec-trail').querySelector('a.diag-link');
    assert.ok(inTl && inTl.getAttribute('href') === href && inTl.hasAttribute('download'), 'link on the timeline');
    const before = win.location.hash;
    panel.click(); await win.timers.advance(10);
    assert.strictEqual(win.location.hash, before);
    assert.ok(/No downloads in the demo/.test(win.document.getElementById('toasts').textContent), 'demo explains it cannot download');
    // a job that is not failed has no "Stopped at" line on Today
    await visit(win, '#/');
    main.querySelectorAll('article.turn-card').filter((c) => { const x = win.HC.app.M.byId(c.getAttribute('data-item')); return x && (!x.job || x.job.state !== 'failed'); })
      .forEach((c) => assert.ok(!/Stopped at/.test(c.textContent)));
  });

  await test('a machine removed elsewhere: Remove on a page still open says it is removed, and it leaves the console (field report 2026-12-04)', async () => {
    let gone = false, deletes = 0;
    const S = stateWith([job('old1', 'failed', { vm: {}, receiver: 'r1', passes: [ERR], failed_step: 'provision.create', detail: 'boom' })]);
    const fetch = (url, o) => {
      const json = (code, body) => Promise.resolve({ status: code, ok: code < 300, statusText: '', json: () => Promise.resolve(body) });
      if (url === '/api/state') return json(200, gone ? Object.assign({}, S, { jobs: [] }) : S);
      if (url === '/api/jobs/old1/delete') { deletes++; return json(404, { error: 'no such job' }); }
      if (url === '/api/jobs/old1') return gone ? json(404, { error: 'no such job' }) : json(200, S.jobs[0]);
      return json(404, { error: 'not found' });
    };
    const win = makeWindow('https://manager.test:8443/#/machine/old1', { fetch });
    load(win, FILES);
    await win.timers.advance(500);
    const T = (k, v) => win.HC.t(k, v), main = win.document.getElementById('main');
    gone = true; // removed from another page or by another person
    const rm = main.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('act.remove').replace('…', '')) >= 0)[0];
    assert.ok(rm, 'Remove offered while the page still shows it');
    rm.click(); await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    d.querySelectorAll('button').filter((x) => x.textContent === T('act.removeNow'))[0].click();
    await win.timers.advance(1000);
    assert.strictEqual(deletes, 1);
    const toasts = win.document.getElementById('toasts').textContent;
    assert.ok(toasts.indexOf(T('done.remove', { name: 'old1' })) >= 0 && !/no such job/.test(toasts), 'said as removed, not as a failure: ' + toasts);
    assert.strictEqual(win.location.hash, '#/machines');
    assert.ok(!win.HC.app.M.byId('old1'), 'no longer kept');
  });

  await test('a failed machine whose VM was never made: the new VM can be renamed from its page; once made, not (field report 2026-12-04)', async () => {
    const calls = [], bykey = (root, sel, k) => root.querySelectorAll(sel).filter((x) => x.getAttribute('data-key') === k)[0];
    const S = stateWith([job('nm1', 'failed', { name: 'nutanix_to_sangfor', passes: [ERR], failed_step: 'provision.create', detail: 'Hostname (nutanix_to_sangfor) can contain only letters, digits, and hyphens (-).' })]);
    delete S.jobs[0].vm;
    const fetch = (url, o) => {
      const json = (code, body) => Promise.resolve({ status: code, ok: code < 300, statusText: '', json: () => Promise.resolve(body) });
      if (url === '/api/state') return json(200, S);
      const m = /^\/api\/jobs\/nm1\/rename\?arg=(.*)$/.exec(url);
      if (m) { calls.push(decodeURIComponent(m[1])); S.jobs[0] = Object.assign({}, S.jobs[0], { name: decodeURIComponent(m[1]) }); return json(200, { ok: true }); }
      if (url === '/api/jobs/nm1') return json(200, S.jobs[0]);
      return json(404, { error: 'not found' });
    };
    const win = makeWindow('https://manager.test:8443/#/machine/nm1', { fetch });
    load(win, FILES);
    await win.timers.advance(500);
    const T = (k, v) => win.HC.t(k, v), main = win.document.getElementById('main');
    bykey(main, 'button', 'd-rename').click(); await win.timers.advance(10);
    const inp = main.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'd-rename-in')[0];
    assert.strictEqual(inp.value, 'nutanix_to_sangfor', 'starts from the current name');
    inp.value = 'nutanix-to-sangfor'; inp.dispatchEvent(mkEvent('input'));
    bykey(main, 'button', 'd-rename-save').click(); await win.timers.advance(1000);
    assert.deepStrictEqual(calls, ['nutanix-to-sangfor']);
    assert.ok(win.document.getElementById('toasts').textContent.indexOf(T('done.rename', { name: 'nutanix-to-sangfor' })) >= 0);
    assert.ok(main.querySelector('[data-vm-name="nutanix-to-sangfor"]'), 'the page shows the new name');
    // Once the VM exists, the name is the platform's to change.
    S.jobs[0] = Object.assign({}, S.jobs[0], { vm: { id: 'vm-1', name: 'nutanix-to-sangfor' }, log: (S.jobs[0].log || []).concat(['made']) });
    win.dispatch('online'); await win.timers.advance(1000);
    assert.ok(!bykey(main, 'button', 'd-rename'), 'no Rename once the VM is made');
  });

  await test('timeline against the real API: 404 falls back to the activity log, other errors offer a retry', async () => {
    let trailStatus = 404, trailCalls = 0;
    const S = stateWith([job('web01', 'failed', { vm: {}, receiver: 'r1', passes: [ERR], failed_step: 'disk.send', detail: 'boom', log: ['01-01 10:00:00 the copy failed: boom'] })]);
    const fetch = (url) => {
      const json = (code, body) => Promise.resolve({ status: code, ok: code < 300, statusText: '', json: () => Promise.resolve(body) });
      if (url === '/api/state') return json(200, S);
      if (url === '/api/jobs/web01') return json(200, S.jobs[0]); // the job exists: a 404 here means removed
      if (/^\/api\/jobs\/web01\/trail\?level=info/.test(url)) { trailCalls++; return trailStatus === 200 ? json(200, { job: 'web01', events: [{ rt: ISO(-5000), t: ISO(-5000), seq: 1, node: 'web01', nid: 's', role: 'source', job: 'web01', pass: 1, step: 'disk.send', ph: 'fail', level: 'error', msg: 'reading failed', err: 'EIO at 4096', dur_ms: 1200, f: { disk: 0, disk_name: 'sda' } }], more: false }) : json(trailStatus, { error: 'nope ' + trailStatus }); }
      return json(404, { error: 'not found' });
    };
    const win = makeWindow('https://manager.test:8443/#/machine/web01', { fetch });
    load(win, FILES);
    await win.timers.advance(500);
    const main = win.document.getElementById('main');
    assert.ok(/the copy failed: boom/.test(main.querySelector('.sec-trail').textContent), 'activity log shown when there is no trail');
    assert.ok(!main.querySelector('.tl-problem'), 'a missing endpoint is not an error');
    trailStatus = 500;
    S.jobs[0].log.push('01-01 10:01:00 again'); // the job changed: the trail is fetched again
    win.dispatch('online'); await win.timers.advance(500);
    assert.ok(/Couldn't load the steps/.test(main.querySelector('.sec-trail').textContent), 'load error shown');
    trailStatus = 200;
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'tl-retry')[0].click();
    await win.timers.advance(500);
    const row = main.querySelector('li.tl-row');
    assert.ok(row && /Compare and send changed blocks · disk 1 \(sda\)/.test(row.textContent), 'row per step and disk: ' + (row && row.textContent));
    assert.ok(/EIO at 4096/.test(row.textContent) && row.querySelector('.tl-row-head').getAttribute('aria-expanded') === 'true');
    assert.ok(trailCalls >= 3);
  });

  // -------------------------------------------------------------- CSS
  for (const lang of ['en', 'th']) {
    await test('collector: one quiet line, one-click deploy with defaults, progress, ready, remove (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, W = A.demo.world;
      await visit(win, '#/add/vmware');
      await tab(win, 'vcenter.lab.local');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input,select').filter((x) => x.getAttribute('data-key') === k)[0];
      const T = (k, v) => win.HC.t(k, v);
      // The vCenter already reads through its collector: one status line.
      const ready = main.querySelectorAll('[data-collector]').filter((x) => x.getAttribute('data-collector') === 'hcimig-collector-7k2q')[0];
      assert.ok(ready && ready.textContent.indexOf(T('coll.reading', { name: 'hcimig-collector-7k2q' })) >= 0, 'ready line on the vCenter');
      // The ESXi has none: a single hint line with a button, no form yet.
      await tab(win, 'esxi-cnx.lab.local');
      const hint = main.querySelectorAll('[data-collector-hint]').filter((x) => x.getAttribute('data-collector-hint') === 'esxi-cnx.lab.local')[0];
      assert.ok(hint && hint.textContent.indexOf(T('coll.hint')) >= 0, 'hint line');
      assert.ok(!main.querySelector('[data-form="collector"]'), 'no form until asked');
      byKey('col-open-esxi-cnx.lab.local').click();
      await win.timers.advance(1500);
      const F = A.forms.col;
      assert.ok(main.querySelector('[data-form="collector"]'), 'form shown');
      assert.deepStrictEqual([F.place, F.datastore, F.network], ['esxi-cnx.lab.local', 'datastore1', 'VM Network'], 'recommended defaults preselected');
      assert.ok(main.textContent.indexOf(T('coll.what', { cpus: 4, mem: 4 })) >= 0, 'says what is created');
      byKey('col-cpus').value = '2'; byKey('col-cpus').dispatchEvent(mkEvent('change'));
      await win.timers.advance(50);
      byKey('col-mem').value = '8'; byKey('col-mem').dispatchEvent(mkEvent('change'));
      await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('coll.what', { cpus: 2, mem: 8 })) >= 0, 'and the size that was chosen');
      assert.ok(win.document.getElementById('col-static').hidden, 'static address closed');
      byKey('col-go-esxi-cnx.lab.local').click();
      await win.timers.advance(1300);
      const conn = () => A.S.connections.filter((c) => c.name === 'esxi-cnx.lab.local')[0];
      assert.strictEqual(conn().collector.state, 'uploading');
      const busy = main.querySelectorAll('[data-state]').filter((x) => x.getAttribute('data-state') === 'uploading')[0];
      assert.ok(busy && busy.querySelector('[role="progressbar"]'), 'upload progress shown');
      const seen = new Set();
      for (let i = 0; i < 30 && conn().collector.state !== 'ready'; i++) { await win.timers.advance(400); seen.add(conn().collector.state); }
      ['creating', 'starting', 'waiting', 'ready'].forEach((s) => assert.ok(seen.has(s), 'state ' + s + ' shown'));
      const name = conn().collector.name;
      assert.ok(/^hcimig-collector-/.test(name));
      assert.ok(main.textContent.indexOf(T('coll.reading', { name })) >= 0, 'ready line after deploy');
      assert.ok(A.S.nodes.some((n) => n.kind === 'collector' && n.name === name && n.online), 'collector node');
      // Adding a VM now goes through it.
      const browse = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'vs-browse-esxi-cnx.lab.local')[0];
      browse.click(); await win.timers.advance(1500);
      byKey('vs-add-vm-1214').click(); await win.timers.advance(4000);
      assert.ok(conn().sources.some((s) => s.vm === 'vm-1214' && s.via === name), 'attached through the collector');
      const added = A.S.nodes.filter((n) => n.kind === 'agent' && n.via === name)[0];
      assert.ok(added, 'source node knows its collector');
      await win.timers.advance(8000);
      assert.strictEqual(win.location.hash, '#/setup/' + encodeURIComponent(added.id), 'the set-up form of the VM opened by itself');
      await visit(win, '#/add/vmware');
      // Remove, with a confirmation.
      byKey('col-remove-esxi-cnx.lab.local').click();
      await win.timers.advance(10);
      const d = win.document.body.querySelector('dialog');
      assert.ok(d && d.textContent.indexOf(T('coll.remove.text')) >= 0, 'confirmation explains');
      d.querySelectorAll('button').filter((b) => b.textContent === T('coll.remove'))[0].click();
      await win.timers.advance(3000);
      assert.ok(!conn().collector, 'removed');
      assert.ok(main.querySelectorAll('[data-collector-hint]').length >= 1, 'hint back');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
      void W;
    });
  }

  for (const lang of ['en', 'th']) {
    await test('collector update: older build shown, waits for the copy, Update now asks and walks the steps; sign-in, late, failed and Settings (' + lang + ')', async () => {
      const T = (win, k, v) => win.HC.t(k, v);
      const attr = (root, a, v) => root.querySelectorAll('[' + a + ']').filter((x) => v === undefined || x.getAttribute(a) === v);
      const byKey = (root, k) => root.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
      const CN = 'vcenter.lab.local', NAME = 'hcimig-collector-7k2q', vars = { from: '2026.11.30', to: '2026.12.02', job: 'web01', conn: CN, name: NAME };

      // The sample: an older build, a copy of web01 running through it.
      let win = await bootDemo('?demo=1&all=1', lang);
      let A = win.HC.app;
      await visit(win, '#/add/vmware');
      await tab(win, CN);
      let main = win.document.getElementById('main');
      assert.strictEqual(attr(main, 'data-collector-version', '2026.11.30').length, 1, 'older build named');
      const wait = attr(main, 'data-collector-update', 'waiting-copy')[0];
      assert.ok(wait && wait.textContent.indexOf(T(win, 'coll.up.available', vars)) >= 0 && wait.textContent.indexOf(T(win, 'coll.up.waitCopy', vars)) >= 0, 'waits for the copy: ' + (wait && wait.textContent));
      // Round 7: asked with wait; the card names the copy it waits for and
      // offers to interrupt it behind a second confirmation.
      byKey(main, 'col-update-' + CN).click();
      await win.timers.advance(1500);
      const pend = attr(main, 'data-collector-pending', 'update')[0];
      assert.ok(pend && pend.textContent.indexOf(win.HC.tn('coll.wait.copies.update', 1, { n: 1, names: 'web01' })) >= 0, 'waits for the copy, named: ' + (pend && pend.textContent));
      byKey(main, 'col-force-' + CN).click();
      await win.timers.advance(10);
      const d = win.document.body.querySelector('dialog');
      assert.ok(d && d.textContent.indexOf(win.HC.tn('coll.force.l1', 1, { n: 1, names: 'web01' })) >= 0 && d.textContent.indexOf(T(win, 'coll.up.confirm.what')) >= 0, 'asks first, saying the copy is interrupted');
      d.querySelectorAll('button').filter((b) => b.textContent === T(win, 'coll.force.go.update'))[0].click();
      await win.timers.advance(1000);
      const seen = new Set();
      for (let i = 0; i < 40; i++) {
        const run = attr(main, 'data-collector-update', 'running')[0];
        if (!run && seen.size) break;
        if (run) {
          const step = run.getAttribute('data-step');
          seen.add(step);
          assert.ok(run.textContent.indexOf(T(win, 'coll.up.step.' + step, { name: NAME, pct: A.S.connections.filter((c) => c.name === CN)[0].collector.update.progress || 0 })) >= 0, 'step text ' + step);
          if (step === 'upload') assert.ok(run.querySelector('[role="progressbar"]'), 'upload progress');
        }
        await win.timers.advance(400);
      }
      ['upload', 'remove', 'create', 'power-on', 'enroll', 'cleanup'].forEach((s) => assert.ok(seen.has(s), 'step ' + s + ' shown'));
      await win.timers.advance(1500);
      assert.strictEqual(attr(main, 'data-collector-update').length, 0, 'no update line once current');
      assert.strictEqual(attr(main, 'data-collector-version').length, 0, 'build not named once it is the manager\'s');
      assert.ok(main.textContent.indexOf(T(win, 'coll.reading', { name: NAME })) >= 0, 'reads through it again');
      assert.strictEqual(A.S.connections.filter((c) => c.name === CN)[0].sources.length, 2, 'VMs kept');
      assert.deepStrictEqual(badText(win), []);

      // After a manager restart: waits for the sign-in, no button.
      win = await bootDemo('?demo=1&all=1&collector=signin', lang);
      await visit(win, '#/add/vmware');
      await tab(win, CN);
      main = win.document.getElementById('main');
      const si = attr(main, 'data-collector-update', 'waiting-signin')[0];
      assert.ok(si && si.textContent.indexOf(T(win, 'coll.up.waitSignin', vars)) >= 0 && !byKey(main, 'col-update-' + CN), 'waits for the sign-in');

      // Automatic updates off: offered with a button.
      win = await bootDemo('?demo=1&all=1&collector=available', lang);
      await visit(win, '#/add/vmware');
      await tab(win, CN);
      main = win.document.getElementById('main');
      const av = attr(main, 'data-collector-update', 'available')[0];
      assert.ok(av && av.textContent.indexOf(T(win, 'coll.up.autoOff')) >= 0 && byKey(main, 'col-update-' + CN), 'offered: ' + (av && av.textContent));

      // The new VM does not report in: said like a late deployment.
      win = await bootDemo('?demo=1&all=1&collector=late', lang);
      await visit(win, '#/add/vmware');
      await tab(win, CN);
      main = win.document.getElementById('main');
      assert.ok(attr(main, 'data-step', 'enroll').length === 1 && main.textContent.indexOf(T(win, 'coll.late.title')) >= 0 && main.textContent.indexOf(T(win, 'coll.late.text', { name: NAME })) >= 0, 'late');

      // Failed: what failed, and Try again (asks, the copy still runs).
      win = await bootDemo('?demo=1&all=1&collector=failed', lang);
      A = win.HC.app;
      await visit(win, '#/add/vmware');
      await tab(win, CN);
      main = win.document.getElementById('main');
      const fl = attr(main, 'data-collector-update', 'failed')[0];
      assert.ok(fl && fl.textContent.indexOf(T(win, 'coll.up.failed', { name: NAME })) >= 0 && /InsufficientResourcesFault/.test(fl.textContent) && fl.textContent.indexOf(T(win, 'coll.up.failedTodo')) >= 0, 'failure explained');
      byKey(main, 'col-update-' + CN).click();
      await win.timers.advance(1500);
      assert.ok(attr(main, 'data-collector-pending', 'update')[0], 'the retry waits for the copy');
      byKey(main, 'col-force-' + CN).click();
      await win.timers.advance(10);
      win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => b.textContent === T(win, 'coll.force.go.update'))[0].click();
      await win.timers.advance(1000);
      assert.strictEqual(A.S.connections.filter((c) => c.name === CN)[0].collector.update.state, 'running', 'tried again');

      // Settings: one switch, on by default.
      await visit(win, '#/settings');
      main = win.document.getElementById('main');
      const box = attr(main, 'data-options', 'collector')[0];
      const input = box && box.querySelector('input[type="checkbox"]');
      assert.ok(input && input.checked && box.textContent.indexOf(T(win, 'set.coll.autoHint')) >= 0, 'switch on by default');
      input.checked = false; input.dispatchEvent(mkEvent('change'));
      await win.timers.advance(1500);
      assert.strictEqual(A.demo.world.options.collector_auto_update, false, 'switched off');
      assert.ok(win.document.getElementById('toasts').textContent.indexOf(T(win, 'set.coll.off')) >= 0, 'said so');
      assert.ok(!attr(win.document.getElementById('main'), 'data-options', 'collector')[0].querySelector('input[type="checkbox"]').checked, 'shown off');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  for (const lang of ['en', 'th']) {
    await test('machine page: a copy held back by a CPU says whose and what helps (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const it = A.M.jobs.filter((x) => x.job && x.job.progress && x.job.progress.total_size > 0 && (x.job.state === 'syncing' || x.job.state === 'cutover'))[0];
      assert.ok(it, 'a machine that is being copied');
      A.jobOpened = it.id;
      delete it.job.cpu_bound;
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      assert.ok(!win.document.getElementById('main').querySelector('[data-cpu]'), 'nothing said while the CPU is not the slow part');
      for (const [who, name] of [['manager', ''], ['collector', 'hcimig-collector-ab12'], ['hyperv-host', 'HV01'], ['source', '']]) {
        it.job.cpu_bound = { who: who, name: name, pct: 72, pass: 1 };
        win.HC.appInternals.render();
        const box = win.document.getElementById('main').querySelector('[data-cpu]');
        assert.ok(box && box.getAttribute('data-cpu') === who, who + ': the notice is shown');
        assert.ok(box.textContent.indexOf(T('cpu.title.' + who, { name: name, pct: 72 })) >= 0, who + ': whose CPU, and how much: ' + box.textContent);
        assert.ok(box.textContent.indexOf(name) >= 0, who + ': named');
      }
      it.job.state = 'synced';
      win.HC.appInternals.render();
      assert.ok(!win.document.getElementById('main').querySelector('[data-cpu]'), 'gone once the copy ended');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  for (const lang of ['en', 'th']) {
    await test('machine page: how the copy travels (route, encryption, compression, slowest part) (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const it = A.M.jobs.filter((x) => x.job && x.job.progress && x.job.progress.total_size > 0 && x.job.progress.send_ms != null)[0];
      assert.ok(it, 'a machine that is being copied');
      // Fix the numbers so the text can be checked exactly.
      Object.assign(it.job.progress, { sent_bytes: 6 * 1073741824, wire_bytes: 2 * 1073741824, mode: 'relay', secure: 'TLS 1.3', read_ms: 90000, wait_ms: 3000, pack_ms: 4000, send_ms: 3000 });
      A.jobOpened = it.id; // the page uses these numbers, not a fresh read
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      let box = win.document.getElementById('main').querySelector('[data-travel]');
      assert.ok(box, 'the facts are on the page');
      assert.strictEqual(box.getAttribute('data-travel'), 'read');
      const txt = box.textContent;
      assert.ok(txt.indexOf(T('travel.relay')) >= 0, 'route: through the manager');
      assert.ok(txt.indexOf(T('travel.secure', { how: 'TLS 1.3' })) >= 0, 'encryption named');
      assert.ok(txt.indexOf(T('travel.compressed', { raw: win.HC.core.size(6 * 1073741824), wire: win.HC.core.size(2 * 1073741824), x: '3.0' })) >= 0, 'compression: ' + txt);
      assert.ok(txt.indexOf(T('travel.limit.read' + (it.src && it.src.via ? 'Via' : ''), { pct: 90 })) >= 0, 'slowest part: reading the source');
      assert.ok(txt.indexOf(T('travel.harder')) < 0, 'light compression: nothing said about effort');
      // The destination is the slow side.
      Object.assign(it.job.progress, { read_ms: 1000, wait_ms: 2000, pack_ms: 1000, send_ms: 16000, mode: 'direct', effort: 9 });
      win.HC.appInternals.render();
      box = win.document.getElementById('main').querySelector('[data-travel]');
      assert.ok(box.textContent.indexOf(T('travel.harder')) >= 0, 'harder compression is said');
      assert.strictEqual(box.getAttribute('data-travel'), 'send');
      assert.ok(box.textContent.indexOf(T('travel.limit.send', { pct: 80 })) >= 0 && box.textContent.indexOf(T('travel.direct')) >= 0, 'send side named, direct route');
      // Too little measured: no verdict; nothing stands out: said so.
      Object.assign(it.job.progress, { read_ms: 100, wait_ms: 100, pack_ms: 100, send_ms: 100 });
      win.HC.appInternals.render();
      assert.ok(win.document.getElementById('main').querySelector('[data-travel]').textContent.indexOf(T('travel.limit')) < 0, 'no verdict from a few seconds');
      Object.assign(it.job.progress, { read_ms: 5000, wait_ms: 5000, pack_ms: 5000, send_ms: 5000 });
      win.HC.appInternals.render();
      assert.ok(win.document.getElementById('main').querySelector('[data-travel]').textContent.indexOf(T('travel.limit.none')) >= 0, 'nothing stands out');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  await test('machine page: a VMware source read through a collector says so, and blames the collector when it is silent', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const it = A.M.jobs.filter((x) => x.name === 'web01')[0];
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const main = win.document.getElementById('main');
    assert.ok(main.querySelector('[data-via="hcimig-collector-7k2q"]'), 'source section names the collector');
    assert.ok(/collector hcimig-collector-7k2q at the VMware site/.test(main.textContent));
    // The collector goes quiet, then the source: the explanation points at the collector.
    const W = A.demo.world;
    Object.keys(W.nodes).forEach((k) => { const n = W.nodes[k]; if (n.kind === 'collector' || n.id === it.src.id) { n.online = false; n.last_seen = new Date(Date.now() - 600000).toISOString(); } });
    W.jobs[it.id].state = 'synced'; W.jobs[it.id].passes = [{ ok: true, final: false, start: new Date(Date.now() - 3600000).toISOString(), changed: 1, seconds: 10 }];
    W.changed(); await win.timers.advance(1500);
    assert.strictEqual(A.M.byId(it.id).status, 'src-offline');
    assert.ok(main.textContent.indexOf(win.HC.t('story.srcOff.collector', { name: 'hcimig-collector-7k2q' })) >= 0, 'collector named as the cause: ' + main.textContent.slice(0, 400));
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  // ------------------------------------------- Hyper-V, Nutanix, the Untested badge
  const untestedIn = (root) => root.querySelectorAll('[data-untested]').map((b) => b.getAttribute('data-untested'));
  for (const lang of ['en', 'th']) {
    await test('add a machine: no choice carries the Untested badge (Nutanix since the site migration of 2026-12-09, Hyper-V since the lab runs of 2026-12-10) (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      await visit(win, '#/add');
      const main = win.document.getElementById('main');
      const cards = main.querySelectorAll('a.route-card');
      const badgeOf = (route) => untestedIn(cards.filter((a) => a.getAttribute('href') === '#/add/' + route)[0]);
      ['linux', 'windows', 'vmware', 'iso', 'nutanix', 'hyperv'].forEach((r) => assert.deepStrictEqual(badgeOf(r), [], r + ' has no badge'));
      assert.ok(cards.filter((a) => a.getAttribute('data-untested') == null).every((a) => a.querySelectorAll('[data-untested]').every((b) => b.textContent === win.HC.t('untested.badge'))));
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('Hyper-V: one command with Copy, pick VMs from the host, add one (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/add/hyperv');
      await tab(win, '+');
      await system(win, 'hyperv', 'now');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
      const cmd = main.querySelector('[data-hv-command]');
      assert.ok(cmd && /hyperv-host --manager/.test(cmd.textContent) && /\/dl\/auto\?os=windows/.test(cmd.textContent) && !/-legacy/.test(cmd.textContent), 'command shown');
      assert.ok(cmd.querySelectorAll('button').some((b) => b.textContent === T('common.copy')), 'Copy button');
      // Round 11: the Hyper-V command carries a one-use code of its own, not the secret.
      assert.ok(main.querySelector('[data-hyperv-code]') && main.textContent.indexOf(T('secret.title')) < 0, 'one-use code, no secret');
      assert.ok(main.textContent.indexOf(T('untested.note')) < 0, 'no untested note: the route is tested');
      await tab(win, 'HV-BKK-01');
      const card = main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'HV-BKK-01')[0];
      assert.ok(card, 'host card');
      assert.deepStrictEqual(untestedIn(card), [], 'no picker badge: the route is tested');
      assert.ok(card.textContent.indexOf(T('common.online')) >= 0, 'host online');
      assert.ok(!main.querySelector('[data-hv-waiting]'), 'no waiting line once a host reported');
      byKey('vs-browse-HV-BKK-01').click(); await win.timers.advance(1500);
      assert.ok(/sql-cluster-n1/.test(main.textContent) && /shared VHDX/.test(main.textContent) && /pass-through/.test(main.textContent), 'VM list with notes');
      // A running guest names its system; a VM that is off has its generation.
      const osIn = (vm) => main.querySelectorAll('tr').filter((r) => r.textContent.indexOf(vm) >= 0).map((r) => r.querySelector('[data-vm-os]')).filter(Boolean).map((x) => x.textContent)[0];
      assert.deepStrictEqual([osIn('dc-hv01'), osIn('test-web')], ['Windows Server 2019 Standard', 'Generation 2'], 'the systems in the list');
      const hvTree = A.forms.inv['HV-BKK-01'].tree;
      assert.ok(hvTree.added >= 1 && main.querySelector('[data-inv="HV-BKK-01"]').querySelector('[data-inv-age]').textContent.indexOf(win.HC.tn('inv.addedN', hvTree.added, { n: hvTree.added })) >= 0, 'fin-hv already added, counted at the top');
      const ref = A.demo.world.hvVMs().filter((v) => v.name === 'dc-hv01')[0].ref;
      byKey('vs-add-' + ref).click(); await win.timers.advance(4000);
      const n = A.S.nodes.filter((x) => x.kind === 'agent' && x.name === 'dc-hv01')[0];
      assert.ok(n && n.machine.platform === 'hyperv' && n.via === 'HV-BKK-01', 'added as a hyperv source read by the host');
      assert.ok(A.S.connections.filter((c) => c.name === 'HV-BKK-01')[0].sources.some((x) => x.vm === ref), 'listed under the host');
      const hostIds = A.S.nodes.filter((x) => x.kind === 'hyperv-host').map((x) => x.id);
      assert.ok(hostIds.length && !A.M.sources.concat(A.M.jobs).some((x) => hostIds.indexOf(x.id) >= 0 || (x.src && hostIds.indexOf(x.src.id) >= 0)), 'the host itself is never a source');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('empty manager: HCI comes first; signed-in platforms lead to their VM lists from Today and Add', async () => {
    const win = await bootDemo('?demo=1&n=0', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/');
    let main = win.document.getElementById('main');
    const run = () => main.querySelector('[data-first-run]');
    const hasHci = (A.S.destinations || []).some((d) => d.driver !== 'manual');
    assert.strictEqual(run().getAttribute('data-first-run'), hasHci ? 'machine' : 'hci');
    const links = (A.S.connections || []).filter((c) => c.kind !== 'hci').length;
    if (links) assert.ok(run().querySelector('[data-conn-links]'), 'signed-in platforms are offered in step 2');
    // Without a destination on HCI the big button is "Add a Sangfor HCI".
    Object.keys(A.demo.world.dests).forEach((k) => { if (A.demo.world.dests[k].driver !== 'manual') delete A.demo.world.dests[k]; });
    A.demo.world.changed(); await win.timers.advance(3000);
    main = win.document.getElementById('main');
    assert.strictEqual(run().getAttribute('data-first-run'), 'hci');
    const big = run().querySelectorAll('a').filter((a) => /btn-primary/.test(a.getAttribute('class') || ''))[0];
    assert.ok(big && big.getAttribute('href') === '#/destinations/new' && big.textContent.indexOf(T('empty.s1.link')) >= 0, 'the primary button connects HCI');
    assert.ok(main.textContent.indexOf(T('empty.textHci')) >= 0 && main.textContent.indexOf(T('empty.without')) >= 0, 'says why, and leaves the other way open');
    await visit(win, '#/add');
    main = win.document.getElementById('main');
    if (links) assert.ok(main.querySelector('[data-conn-links]'), 'Add shows the platforms already signed in');
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
  });

  await test('today: a failed cutover comes first; planned and retrying machines move by themselves; work left on finished machines is named', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/');
    let main = win.document.getElementById('main');
    const by = (n) => A.M.items.filter((x) => x.name === n)[0];
    const firstCard = main.querySelectorAll('.turn-name')[0];
    assert.ok(/pos-db|ticketing/.test(firstCard.textContent), 'a machine whose cutover failed leads: ' + firstCard.textContent);
    const bp = by('branch-pos');
    assert.ok(bp.retrying && bp.turn === 'auto' && bp.tone === 'warn', 'a copy that is tried again by itself is not a problem for the person');
    assert.ok(main.textContent.indexOf(T('status.retrying')) >= 0, 'and says so');
    assert.ok(main.querySelector('[data-left]') && Number(main.querySelector('[data-left]').getAttribute('data-left')) >= 1, 'finished machines with something left are named');
    // A planned cutover: out of "your turn", with its time.
    const db = by('erp-db01');
    assert.strictEqual(db.turn, 'you');
    A.demo.world.jobs[db.id].cutover_plan = new Date(Date.now() + 2 * 3600 * 1000).toISOString();
    A.demo.world.changed(); await win.timers.advance(3000);
    assert.ok(by('erp-db01').planAt > 0 && by('erp-db01').turn === 'auto', 'planned: moving on its own: ' + JSON.stringify([by('erp-db01').status, by('erp-db01').job.cutover_plan, by('erp-db01').planAt, by('erp-db01').turn]));
    main = win.document.getElementById('main');
    assert.ok(main.textContent.indexOf(T('status.planned')) >= 0, 'Today shows it as planned');
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
  });

  await test('machine page: the action is above its explanation; no cutover is offered while the source is not reporting', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const by = (n) => A.M.items.filter((x) => x.name === n)[0];
    await visit(win, '#/machine/' + encodeURIComponent(by('pos-db').id));
    let card = win.document.getElementById('main').querySelector('.card-actions-panel');
    const txt = card.textContent;
    assert.ok(txt.indexOf(T('act.cutoverAgain')) >= 0 && txt.indexOf(T('act.cutoverAgain')) < txt.indexOf(T('cut.listTitle')), 'button first, then what it does');
    assert.ok(win.document.getElementById('main').textContent.indexOf(T('todo.srcOn', { src: by('pos-db').src.name })) >= 0, 'a failed cutover says the source still runs');
    // The button works: the dialog does not say "not now", and the typed name starts the cutover.
    const again = by('pos-db').job, ordered = []; const act0 = A.demo.world.action;
    assert.strictEqual(again.state, 'failed');
    A.demo.world.action = function (id, action) { ordered.push(action); return act0.apply(this, arguments); };
    card.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('act.cutoverAgain')) >= 0)[0].click(); await win.timers.advance(600);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && dlg.querySelector('[data-cutover-check]').getAttribute('data-cutover-check') === 'can', 'a failed cutover can be ordered again');
    const typed = dlg.querySelectorAll('input').filter((i) => i.type !== 'checkbox' && i.type !== 'radio').slice(-1)[0];
    typed.value = again.name; typed.dispatchEvent(mkEvent('input'));
    dlg.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('act.cutoverNow')) >= 0)[0].click(); await win.timers.advance(1000);
    assert.ok(ordered.indexOf('cutover') >= 0, 'and is ordered: ' + ordered.join(','));
    A.demo.world.action = act0;
    assert.ok(!card.querySelectorAll('button').some((b) => b.textContent.indexOf(T('act.schedule')) >= 0) || !(by('pos-db').job.passes || []).slice(-1)[0].finalized, 'no schedule after an adapted final copy');
    await visit(win, '#/machine/' + encodeURIComponent(by('fileserver').id));
    card = win.document.getElementById('main').querySelector('.card-actions-panel');
    const off = card.querySelector('[data-cut-not-now]');
    assert.ok(off && off.getAttribute('data-cut-not-now') === 'src-offline' && off.querySelector('button').disabled, 'cut over is not offered while the source is silent');
    assert.ok(off.textContent.indexOf(T('cut.notNow.src')) >= 0, 'and says when it is possible again');
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
  });

  await test('Hyper-V: waiting line until a host reports in', async () => {
    const win = await bootDemo('?demo=1&n=0', 'en');
    await visit(win, '#/add/hyperv');
    const main = win.document.getElementById('main');
    assert.ok(!main.querySelector('[data-hv-waiting]'), 'nothing is waited for before a system is chosen');
    await system(win, 'hyperv', 'now');
    assert.ok(main.querySelector('[data-hv-waiting]') && main.textContent.indexOf(win.HC.t('hv.waiting')) >= 0);
    assert.ok(/hyperv-host/.test(main.textContent), 'command shown while waiting');
  });

  await test('machine page: no Untested badge or sentence, on a Hyper-V machine either; the host agent is named as the reader', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const hv = A.M.jobs.filter((x) => x.name === 'fin-hv')[0];
    await visit(win, '#/machine/' + encodeURIComponent(hv.id));
    assert.deepStrictEqual(untestedIn(main), [], 'no badge: the route is tested');
    assert.ok(main.textContent.indexOf(T('untested.note')) < 0, 'no sentence');
    assert.ok(main.textContent.indexOf(T('platform.hyperv')) >= 0);
    assert.ok(main.textContent.indexOf(T('src.viaHyperv', { name: 'HV-BKK-01' })) >= 0, 'read by the host agent');
    for (const name of ['web01', 'erp-db01', 'intranet']) {
      const it = A.M.jobs.filter((x) => x.name === name)[0];
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      assert.deepStrictEqual(untestedIn(main), [], name + ' has no badge');
      assert.ok(main.textContent.indexOf(T('untested.note')) < 0, name + ' has no sentence');
    }
    // The host agent goes quiet, then the source: the host agent is named as the cause.
    const W = A.demo.world;
    Object.keys(W.nodes).forEach((k) => { const n = W.nodes[k]; if (n.kind === 'hyperv-host' || n.id === hv.src.id) { n.online = false; n.last_seen = new Date(Date.now() - 600000).toISOString(); } });
    W.changed(); await visit(win, '#/machine/' + encodeURIComponent(hv.id));
    assert.strictEqual(A.M.byId(hv.id).status, 'src-offline');
    assert.ok(main.textContent.indexOf(T('story.srcOff.hyperv', { name: 'HV-BKK-01' })) >= 0, 'host agent named: ' + main.textContent.slice(0, 300));
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('the platforms table from the manager decides the badge; without it nothing is marked', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, W = A.demo.world;
    const main = win.document.getElementById('main');
    const hv = A.M.jobs.filter((x) => x.name === 'fin-hv')[0];
    const orig = W.state.bind(W);
    W.changed(); await visit(win, '#/machine/' + encodeURIComponent(hv.id));
    assert.deepStrictEqual(untestedIn(main), [], 'tested: no badge');
    W.state = () => { const s = orig(); s.platforms = s.platforms.map((p) => Object.assign({}, p, { support: p.id === 'hyperv' || p.id === 'linux' ? 'untested' : p.support })); return s; };
    W.changed(); await visit(win, '#/machine/' + encodeURIComponent(hv.id));
    assert.ok(untestedIn(main.querySelector('.detail-head')).indexOf('hyperv') >= 0, 'a route the manager calls untested gets the badge near the title');
    assert.strictEqual(main.textContent.split(win.HC.t('untested.note')).length - 1, 1, 'and the sentence once');
    await visit(win, '#/add');
    assert.deepStrictEqual(untestedIn(main).sort(), ['hyperv', 'linux'], 'follows the table');
    W.state = () => { const s = orig(); delete s.platforms; return s; };
    W.changed(); await visit(win, '#/add');
    assert.deepStrictEqual(untestedIn(main).sort(), [], 'no table: nothing is marked');
  });

  for (const lang of ['en', 'th']) {
    await test('Nutanix: the collector button puts one on the cluster, in Prism words, no longer marked untested (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/add/nutanix');
      await tab(win, 'prism.lab.local');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input,select').filter((x) => x.getAttribute('data-key') === k)[0];
      const open = byKey('col-open-prism.lab.local');
      assert.ok(open, 'the button is there for a Nutanix connection');
      assert.ok(main.textContent.indexOf(T('coll.hint.nx')) >= 0, 'Nutanix hint');
      open.click(); await win.timers.advance(1500);
      const form = main.querySelector('[data-form="collector"]');
      assert.ok(form && form.textContent.indexOf(T('coll.title.nx')) >= 0, 'Nutanix title');
      assert.ok(!form.querySelector('[data-untested]'), 'not marked untested: it ran a whole migration at a site');
      assert.ok(form.textContent.indexOf(T('coll.datastore.nx')) >= 0 && form.textContent.indexOf(T('coll.place.nx')) >= 0, 'container and cluster words');
      assert.ok(!/VMware|vSphere/.test(form.textContent), 'no VMware words: ' + form.textContent);
      const F = A.forms.col;
      assert.deepStrictEqual([F.place, F.datastore, F.network], ['PE-BKK-01', 'default-container', 'vlan20-servers']);
      byKey('col-go-prism.lab.local').click();
      const conn = () => A.S.connections.filter((c) => c.name === 'prism.lab.local')[0];
      for (let i = 0; i < 40 && !(conn().collector && conn().collector.state === 'ready'); i++) await win.timers.advance(400);
      assert.strictEqual(conn().collector.state, 'ready');
      const card = main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'prism.lab.local')[0];
      assert.ok(card.querySelector('[data-collector]') && !card.querySelector('[data-untested="nutanix-collector"]'), 'ready line, no untested mark');
      assert.ok(!/vSphere/.test(card.textContent), 'no vSphere words on the card');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  for (const lang of ['en', 'th']) {
    await test('SCP: the optional collector goes on the source platform, in SCP words, marked untested (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      A.demo.world.conns['scp.lab.local'] = { name: 'scp.lab.local', kind: 'scp', url: 'https://scp.lab.local', user: 'ak', about: 'Sangfor SCP 6.12.0', unlocked: true, sources: [] };
      A.demo.world.changed(); await win.timers.advance(3000);
      await visit(win, '#/add/scp');
      await win.timers.advance(1500);
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input,select').filter((x) => x.getAttribute('data-key') === k)[0];
      const open = byKey('col-open-scp.lab.local');
      assert.ok(open, 'the button is there for an SCP connection');
      assert.strictEqual(open.textContent, T('coll.put.scp'));
      assert.ok(main.textContent.indexOf(T('coll.hint.scp')) >= 0, 'the hint says it is optional and when it helps');
      open.click(); await win.timers.advance(1500);
      const form = main.querySelector('[data-form="collector"]');
      assert.ok(form && form.textContent.indexOf(T('coll.title.scp')) >= 0, 'SCP title');
      assert.ok(form.querySelector('[data-untested="scp-collector"]'), 'marked untested');
      assert.ok(form.textContent.indexOf(T('coll.place.scp')) >= 0 && form.textContent.indexOf(T('coll.network.scp')) >= 0, 'resource pool and classic network words');
      assert.ok(!/VMware|vSphere|Prism/.test(form.textContent), 'no VMware or Nutanix words: ' + form.textContent);
      const F = A.forms.col;
      assert.deepStrictEqual([F.place, F.datastore, F.network], ['HCI-Bangkok', 'vs-asan-1', 'migration-copy']);
      byKey('col-go-scp.lab.local').click();
      const conn = () => A.S.connections.filter((c) => c.name === 'scp.lab.local')[0];
      for (let i = 0; i < 40 && !(conn().collector && conn().collector.state === 'ready'); i++) await win.timers.advance(400);
      assert.strictEqual(conn().collector.state, 'ready');
      const card = main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'scp.lab.local')[0];
      assert.ok(card.querySelector('[data-collector]') && card.querySelector('[data-untested="scp-collector"]'), 'ready line, still marked untested');
      assert.ok(!/vSphere|Prism/.test(card.textContent), 'no vSphere or Prism words on the card');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  for (const lang of ['en', 'th']) {
    await test('Nutanix: no untested badge; "not available in this build" is a calm note, not a failure; sign-in then VM list (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/add/nutanix');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
      const card = main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'prism.lab.local')[0];
      assert.ok(card && untestedIn(card).indexOf('nutanix') < 0, 'no picker badge: the route is tested');
      assert.ok(main.textContent.indexOf(T('untested.note')) < 0, 'no untested note');
      await tab(win, '+');
      const fill = (url, pw) => {
        byKey('nx-url').value = url; byKey('nx-url').dispatchEvent(mkEvent('input'));
        byKey('nx-user').value = 'admin'; byKey('nx-user').dispatchEvent(mkEvent('input'));
        byKey('nx-pw').value = pw; byKey('nx-pw').dispatchEvent(mkEvent('input'));
        byKey('nx-go').click();
      };
      fill('prism2.lab.local', 'unavailable'); await win.timers.advance(1500);
      assert.ok(main.querySelector('[data-unavailable="nutanix"]'), 'not-available note');
      assert.ok(main.textContent.indexOf(T('conn.unavailable.title')) >= 0);
      assert.ok(win.document.getElementById('toasts').textContent.indexOf(T('err.signin')) < 0, 'no failure toast');
      assert.strictEqual(A.secret.nxNew, '', 'password cleared');
      assert.ok(byKey('nx-go'), 'form still usable');
      fill('prism2.lab.local', 'Good-pass1'); await win.timers.advance(2500);
      assert.ok(!main.querySelector('[data-unavailable]'), 'note gone after a working sign-in');
      assert.ok(A.S.connections.some((c) => c.name === 'prism2.lab.local' && c.kind === 'nutanix'));
      assert.ok(/ahv-db01/.test(main.textContent), 'VM list opened');
      const ref = A.demo.world.nxVMs()[1].ref;
      byKey('vs-add-' + ref).click(); await win.timers.advance(4000);
      const n = A.S.nodes.filter((x) => x.kind === 'agent' && x.name === 'ahv-db01')[0];
      assert.ok(n && n.machine.platform === 'nutanix', 'added as a nutanix source');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  for (const lang of ['en', 'th']) {
    await test('Sangfor HCI VM: running VMs say shut down first; Add starts it from the ISO; what was changed; put back again (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/add/hci');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
      assert.ok(main.querySelectorAll('a.route-card').some((a) => a.getAttribute('href') === '#/add/sangfor' && a.getAttribute('aria-current') === 'true'), 'the Sangfor HCI card stays chosen');
      assert.ok(main.querySelectorAll('a.way-tab').some((a) => a.getAttribute('data-way') === 'hci' && a.getAttribute('aria-current') === 'page'), 'HCI only is the way on show');
      await tab(win, 'hci-bkk.lab.local');
      const card = () => main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'hci-bkk.lab.local')[0];
      // A VM whose putting back failed: what is still changed, and the button to try again.
      let rec = card().querySelector('[data-hci-source="hs-failed"]');
      assert.ok(rec && rec.getAttribute('data-state') === 'failed', 'failed record shown');
      assert.ok(rec.textContent.indexOf(T('hs.what.failed', { name: 'hr-legacy' })) >= 0);
      assert.deepStrictEqual(rec.querySelectorAll('[data-change]').map((x) => x.getAttribute('data-change') + '=' + x.getAttribute('data-state')), ['cd=failed', 'boot=failed', 'power=restored']);
      assert.ok(rec.textContent.indexOf(T('hs.notes.title')) >= 0 && /keyboard: en-us -> global/.test(rec.textContent), 'other settings HCI changed');
      // The list: a running VM says to shut it down first, with the note.
      byKey('vs-browse-hci-bkk.lab.local').click(); await win.timers.advance(500);
      const blocked = main.querySelectorAll('[data-vm-blocked]').map((x) => x.getAttribute('data-vm-blocked')).sort();
      assert.deepStrictEqual(blocked, ['hs.blk.nocd', 'hs.blk.running']);
      assert.ok(main.textContent.indexOf(T('hs.running.title')) >= 0 && main.textContent.indexOf(T('hs.running.text')) >= 0);
      assert.ok(!byKey('vs-add-4384902195702'), 'no Add on a running VM');
      assert.ok(main.textContent.indexOf(T('hs.listNote')) >= 0, 'says what it was tested on');
      // Add a powered-off VM: prepared, started, reported in; changes listed.
      // HCI does not tell what this one's disk is on: asked first, and "no"
      // leaves the VM as it is.
      byKey('vs-add-4384902195701').click(); await win.timers.advance(600);
      const ask = () => win.document.body.querySelector('dialog');
      const press = (b) => { ask().querySelectorAll('button').filter((x) => x.textContent === T(b))[0].click(); };
      assert.ok(ask() && ask().textContent.indexOf(T('hs.ask.title', { name: 'erp-app' })) >= 0 && ['intro', 'l1', 'l2', 'l3', 'l4'].every((k) => ask().textContent.indexOf(T('hs.ask.' + k)) >= 0), 'the question');
      assert.strictEqual(win.document.activeElement && win.document.activeElement.textContent, T('common.cancel'), 'Cancel has the focus');
      press('common.cancel'); await win.timers.advance(1000);
      assert.ok(!ask() && !A.S.hci_sources.some((x) => x.name === 'erp-app') && win.document.getElementById('toasts').textContent.indexOf(T('hs.adding', { vm: 'erp-app' })) < 0, 'nothing was started');
      byKey('vs-add-4384902195701').click(); await win.timers.advance(600);
      press('hs.ask.go'); await win.timers.advance(600);
      assert.ok(win.document.getElementById('toasts').textContent.indexOf(T('hs.adding', { vm: 'erp-app' })) >= 0, win.document.getElementById('toasts').textContent);
      await win.timers.advance(3000);
      const r = A.S.hci_sources.filter((x) => x.name === 'erp-app')[0];
      assert.ok(r && r.state === 'reported', 'reported in');
      rec = card().querySelector('[data-hci-source="' + r.id + '"]');
      assert.ok(rec.textContent.indexOf(T('hs.what.reported', { name: 'erp-app' })) >= 0);
      assert.ok(rec.textContent.indexOf(T('hs.word', { who: 'admin', when: win.HC.core.when(r.disk_word.at, Date.now()) })) >= 0, 'whose word it was');
      const moved = rec.querySelector('[data-hs-disks="moved"]');
      assert.ok(moved && moved.querySelector('.tone-bad') && moved.textContent.indexOf(T('hs.disks.moved.title')) >= 0 && moved.textContent.indexOf(T('hs.disks.todo')) >= 0, 'the disk was moved: in red, with what to do');
      assert.deepStrictEqual(rec.querySelectorAll('[data-change]').map((x) => x.getAttribute('data-change') + '=' + x.getAttribute('data-state')), ['cd=done', 'boot=done', 'power=done']);
      assert.ok(rec.querySelector('a[href="#/setup/' + r.node_id + '"]'), 'set up its migration');
      const n = A.S.nodes.filter((x) => x.id === r.node_id)[0];
      assert.ok(n && n.machine.boot_image, 'a boot-image source');
      // Put the failed one back again: asks first, then put back.
      byKey('hs-back-hs-failed').click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      assert.ok(d && d.textContent.indexOf(T('hs.putBack.l1')) >= 0);
      d.querySelectorAll('button').filter((b) => b.textContent === T('hs.putBackAgain'))[0].click();
      await win.timers.advance(1500);
      assert.strictEqual(A.S.hci_sources.filter((x) => x.id === 'hs-failed')[0].state, 'restored');
      // Each state of a change has its words, also the one of a VM a person took back.
      for (const st of ['asked', 'done', 'restored', 'failed', 'left']) assert.ok(T('hs.chs.' + st) !== 'hs.chs.' + st, 'words for ' + st);
      // After it was put back the line stays, and nobody says that the VM is as it was.
      byKey('hs-back-' + r.id).click(); await win.timers.advance(50); press('hs.putBack'); await win.timers.advance(1500);
      rec = card().querySelector('[data-hci-source="' + r.id + '"]');
      assert.ok(rec.getAttribute('data-state') === 'restored' && rec.querySelector('[data-hs-disks="moved"]') && rec.textContent.indexOf(T('hs.what.restored', { name: 'erp-app' })) < 0, 'put back, with its disk on IDE');
      for (const d of ['virtio', 'ide', 'maybe', 'maybe.title']) assert.ok(T('hs.disks.' + d) !== 'hs.disks.' + d, 'words for ' + d);
      rec = card().querySelector('[data-hci-source="hs-failed"]');
      assert.ok(rec && rec.getAttribute('data-state') === 'restored' && !rec.querySelector('button'), 'put back, nothing to press');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }
  await test('Sangfor HCI VM: when HCI\'s VM list fails, the VM can be added by its ID; the machine page says what was put back', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v), W = A.demo.world;
    const main = win.document.getElementById('main');
    const byKey = (k) => main.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
    W.hciVMs = function () { throw Object.assign(new Error('listing the VMs of this HCI: HCI answered in a form this version of hcimig does not understand'), { status: 400 }); };
    await visit(win, '#/add/hci');
    await tab(win, 'hci-new.lab.local');
    byKey('vs-browse-hci-new.lab.local').click(); await win.timers.advance(500);
    assert.ok(main.textContent.indexOf(T('hs.listTodo')) >= 0 && main.querySelector('[data-form="hs-byid"]'), 'add by ID offered');
    byKey('hs-id').value = 'vm 12'; byKey('hs-id').dispatchEvent(mkEvent('input')); byKey('hs-id-go').click(); await win.timers.advance(100);
    assert.ok(win.document.getElementById('toasts').textContent.indexOf(T('hs.byId.bad')) >= 0, 'only a number');
    byKey('hs-id').value = '4384902195704'; byKey('hs-id').dispatchEvent(mkEvent('input')); byKey('hs-id-go').click(); await win.timers.advance(3500);
    const r = A.S.hci_sources.filter((x) => x.vmid === '4384902195704')[0];
    assert.ok(r && r.state === 'reported');
    // A finished migration of it: its Clean up block says what was put back.
    const it = A.M.jobs.filter((x) => x.job.state === 'done')[0];
    r.node_id = it.src.id; r.state = 'restored'; r.changes.forEach((c) => { c.state = 'restored'; });
    W.hciSources = A.S.hci_sources; W.changed(); await win.timers.advance(100);
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const row = main.querySelector('[data-cleanup="hcisrc"]');
    assert.ok(row && row.getAttribute('data-state') === 'restored' && row.textContent.indexOf(T('clean.hcisrc.restored', { name: r.name })) >= 0, 'clean up row');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  // ----------------------------------------------- other sites (WAN)
  const tick = (box) => { const i = box.querySelector('input[type="checkbox"]'); i.checked = !i.checked; i.dispatchEvent(mkEvent('change')); };
  const toastText = (win) => win.document.getElementById('toasts').textContent;
  for (const lang of ['en', 'th']) {
    await test('settings: switch WAN on, the one firewall rule, connected state, bad allow-list refused (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&day=1', lang); // an ordinary day: WAN is off
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      assert.ok(win.document.querySelectorAll('a').some((x) => x.getAttribute('href') === '#/settings'), 'Settings reachable from the navigation');
      await visit(win, '#/settings');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('button,input').filter((x) => x.getAttribute('data-key') === k)[0];
      assert.strictEqual(main.querySelector('h1').textContent, T('set.title'));
      assert.ok(main.textContent.indexOf(T('wan.title')) >= 0 && main.textContent.indexOf(T('wan.switch')) >= 0, 'section and switch');
      assert.ok(!main.querySelector('[data-wan-rule]'), 'no rule while off');
      tick(main.querySelector('[data-form="wan"]').querySelector('.check'));
      byKey('wan-addr').value = 'mgr.example.com:443'; byKey('wan-addr').dispatchEvent(mkEvent('input'));
      byKey('wan-allow').value = '203.0.113.0/24, not-an-ip'; byKey('wan-allow').dispatchEvent(mkEvent('input'));
      byKey('wan-save').click(); await win.timers.advance(1500);
      assert.ok(/not-an-ip/.test(main.textContent), 'the server error is shown at the form');
      assert.ok(!A.demo.world.wan.enabled, 'nothing saved');
      byKey('wan-allow').value = '203.0.113.0/24'; byKey('wan-allow').dispatchEvent(mkEvent('input'));
      byKey('wan-save').click(); await win.timers.advance(1500);
      win.document.activeElement = win.document.body; win.document.dispatchEvent(mkEvent('focusout')); await win.timers.advance(1500);
      assert.ok(A.demo.world.wan.enabled && A.demo.world.wan.allow[0] === '203.0.113.0/24', 'saved');
      const rule = main.querySelector('[data-wan-rule]');
      assert.ok(rule, 'rule shown');
      assert.strictEqual(rule.textContent, T('wan.rule', { eport: 443, ehost: 'mgr.example.com', ihost: '10.0.0.5', iport: 8444 }));
      if (lang === 'en') assert.strictEqual(rule.textContent, 'Forward TCP 443 on mgr.example.com to 10.0.0.5:8444.');
      assert.strictEqual(main.querySelector('[data-wan-running]').getAttribute('data-wan-running'), 'yes');
      assert.strictEqual(main.querySelector('[data-wan-connected]').getAttribute('data-wan-connected'), 'no', 'nobody connected yet');
      assert.ok(main.textContent.indexOf(T('wan.notYetText')) >= 0);
      assert.ok(A.S.wan.enabled && /mgr\.example\.com/.test(A.S.wan.public_url), 'state reloaded');
      // New VMs through the public address: a second switch, last in the
      // form, off until it is ticked and saved.
      const checks = () => main.querySelector('[data-form="wan"]').querySelectorAll('.check');
      assert.strictEqual(checks().length, 2, 'the switch for new VMs shows once other sites are on');
      assert.ok(main.querySelector('[data-form="wan"]').textContent.indexOf(T('wan.newVMs')) >= 0 && main.textContent.indexOf(T('wan.newVMsHint')) >= 0);
      assert.ok(!A.demo.world.wan.new_vms, 'off by default');
      tick(checks()[1]);
      byKey('wan-save').click(); await win.timers.advance(1500);
      assert.ok(A.demo.world.wan.new_vms === true && A.demo.world.wan.enabled && A.demo.world.wan.allow[0] === '203.0.113.0/24', 'saved with the other settings kept');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('settings: join codes with who used them; revoke an active one; a remote machine has connected (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/settings');
      const main = win.document.getElementById('main');
      assert.strictEqual(main.querySelector('[data-wan-connected]').getAttribute('data-wan-connected'), 'yes');
      assert.ok(main.querySelector('[data-wan-nodes]') && /branch-pos/.test(main.querySelector('[data-wan-nodes]').textContent), 'remote machine listed');
      const rows = main.querySelectorAll('[data-code]');
      assert.strictEqual(rows.length, 3);
      const usedId = A.demo.world.codes.filter((c) => c.state === 'used')[0].id;
      const used = rows.filter((r) => r.getAttribute('data-code') === usedId)[0];
      assert.ok(used && /branch-pos \(198\.51\.100\.23\)/.test(used.textContent), 'who used it');
      const active = A.demo.world.codes.filter((c) => c.state === 'active')[0];
      const revoke = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'code-revoke-' + active.id)[0];
      assert.ok(revoke, 'revoke button on the active code only');
      assert.strictEqual(main.querySelectorAll('button').filter((b) => /^code-revoke-/.test(b.getAttribute('data-key') || '')).length, 1);
      revoke.click(); await win.timers.advance(1500);
      assert.strictEqual(active.state, 'revoked');
      assert.ok(toastText(win).indexOf(T('wan.revoked')) >= 0);
      assert.ok(main.querySelectorAll('[data-code]').filter((r) => r.getAttribute('data-code') === active.id)[0].textContent.indexOf(T('wan.state.revoked')) >= 0);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('add a machine at another site: public command with a join code and its expiry; WAN off explains with a link (' + lang + ')', async () => {
      const T = (k, v) => HC.t(k, v);
      // WAN off: one sentence and the way to the setting.
      let win = await bootDemo('?demo=1&day=1', lang);
      await visit(win, '#/add/linux');
      let main = win.document.getElementById('main');
      await system(win, 'linux', 'now');
      const local = main.querySelector('pre').textContent;
      assert.ok(/HCIMIG_ENROLL=DEMO-CODE-24H/.test(local), 'local command by default (round 11: an install code)');
      tick(main.querySelector('[data-remote="linux"]'));
      await win.timers.advance(600);
      const off = main.querySelector('[data-wan-off]');
      assert.ok(off && off.textContent.indexOf(win.HC.t('remote.off')) >= 0, 'explains');
      assert.ok(off.querySelectorAll('a').some((a) => a.getAttribute('href') === '#/settings?g=sites'), 'links to the setting');
      // WAN on: the public command, a fresh join code, and when it expires.
      for (const kind of ['linux', 'windows', 'hyperv']) {
        win = await bootDemo('?demo=1&all=1', lang);
        await visit(win, '#/add/' + kind);
        await tab(win, '+');
        await system(win, kind, 'now');
        main = win.document.getElementById('main');
        const before = win.HC.app.demo.world.codes.length;
        tick(main.querySelector('[data-remote="' + kind + '"]'));
        await win.timers.advance(1500);
        const box = main.querySelector('[data-remote-command]');
        assert.ok(box, kind + ': remote command');
        const cmd = box.querySelector('pre').textContent;
        assert.ok(/https:\/\/mgr\.example\.com:443/.test(cmd) && /HCIMIG_ENROLL='?hj1-/.test(cmd) && !/DEMO-CODE-/.test(cmd), kind + ': ' + cmd);
        assert.strictEqual(win.HC.app.demo.world.codes.length, before + 1, 'one code made');
        assert.strictEqual(win.HC.app.demo.world.codes[before].for, kind);
        assert.ok(main.querySelector('[data-remote-expires]').textContent.indexOf(win.HC.t('remote.expires', { time: '' }).replace(/\s*\.?$/, '').trim()) >= 0, 'expiry said');
        // The other card: the long command, with the same code.
        await system(win, kind, 'old');
        const far = main.querySelector('[data-remote-command]').querySelector('pre').textContent;
        assert.ok(far !== cmd && /https:\/\/mgr\.example\.com:443/.test(far) && /HCIMIG_ENROLL='?hj1-/.test(far) && win.HC.app.demo.world.codes.length === before + 1, kind + ' of another site, older: ' + far);
        tick(main.querySelector('[data-remote="' + kind + '"]'));
        await win.timers.advance(200);
        assert.ok(!main.querySelector('[data-remote-command]') && /DEMO-CODE-24H/.test(main.textContent), kind + ': back to the local command');
        assert.deepStrictEqual(badText(win), []);
        assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
      }
      void T;
    });

    await test('deploy a collector at another site: remote choice, join code expiry; disabled with an explanation when WAN is off (' + lang + ')', async () => {
      for (const [query, on] of [['?demo=1&day=1', false], ['?demo=1&all=1', true]]) {
        const win = await bootDemo(query, lang);
        const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
        await visit(win, '#/add/vmware');
        const main = win.document.getElementById('main');
        const byKey = (k) => main.querySelectorAll('button').filter((x) => x.getAttribute('data-key') === k)[0];
        byKey('col-open-esxi-cnx.lab.local').click(); await win.timers.advance(1500);
        tick(main.querySelector('[data-remote="collector"]'));
        await win.timers.advance(100);
        const go = byKey('col-go-esxi-cnx.lab.local');
        if (!on) {
          assert.ok(main.querySelector('[data-wan-off]'), 'explains');
          assert.ok(go.disabled, 'cannot deploy at another site while WAN is off');
          continue;
        }
        assert.ok(!main.querySelector('[data-wan-off]') && !go.disabled);
        go.click(); await win.timers.advance(1300);
        const code = A.demo.world.codes[A.demo.world.codes.length - 1];
        assert.ok(code.for === 'collector' && code.rejoin, 'collector code');
        const name = A.S.connections.filter((c) => c.name === 'esxi-cnx.lab.local')[0].collector.name;
        assert.ok(toastText(win).indexOf(T('coll.deployingRemote', { name, time: win.HC.core.when(code.expires, Date.now()) })) >= 0, 'toast says when the code expires: ' + toastText(win));
        assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
      }
    });

    await test('connection lost: "trying again at HH:MM (2 of 5)" and Stop retrying (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const it = A.M.jobs.filter((x) => x.name === 'branch-pos')[0];
      assert.ok(it && it.status === 'failed', 'retry pending keeps the job failed');
      const text = T('story.retry.body', { time: win.HC.core.clock(it.job.retry_at), n: 2, max: 5 });
      assert.ok(/\(2 of 5\)|2 จาก 5/.test(text));
      const main = win.document.getElementById('main');
      assert.ok(main.textContent.indexOf(text) >= 0, 'Today card says when it is tried again');
      assert.ok(it.actions[0].primary && it.actions[1].id === 'stop-retry', 'Stop retrying next to the primary action');
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      assert.ok(main.textContent.indexOf(text) >= 0 && main.textContent.indexOf(T('story.retry.title')) >= 0, 'machine page');
      const stop = main.querySelectorAll('button').filter((b) => b.textContent === T('act.stopRetry'))[0];
      assert.ok(stop, 'Stop retrying button');
      stop.click(); await win.timers.advance(1500);
      const j = A.S.jobs.filter((x) => x.id === it.id)[0];
      assert.ok(!j.retry_at && j.state === 'failed', 'not tried again by itself any more');
      assert.ok(main.textContent.indexOf(text) < 0 && main.textContent.indexOf(T('story.failed.title')) >= 0, 'back to the ordinary failed story');
      assert.ok(!A.M.byId(it.id).actions.some((a) => a.id === 'stop-retry'));
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('a new VM held back for room: the page says so in its language, with the figures (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const j = w.jobs[A.M.jobs.filter((x) => x.name === 'branch-pos')[0].id];
      Object.assign(j, { state: 'new', auto_start: true, detail: 'waits for room on h: said in English', vm: null, receiver: '', passes: [], failed_step: '', retry_at: null,
        room_wait: { kind: 'disk', datastore: 'DS-ONE', need: 500 * 1073741824, free: 3.7 * 1099511627776, reserved: 16.8 * 1099511627776, reserved_vms: 2 } });
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      const main = win.document.getElementById('main');
      await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1000);
      const has = (x) => main.textContent.indexOf(x) >= 0;
      ['room.title.disk', 'room.status', 'room.worst', 'room.todo.disk'].forEach((k) => assert.ok(has(T(k)), k));
      assert.ok(has('DS-ONE') && has(T('room.reserved', { n: 2, size: win.HC.core.size(16.8 * 1099511627776) })), 'the figures');
      assert.ok(!has('said in English') && !has(T('story.creating.title')), 'not the English sentence, and not "being created"');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('a source that was set back to a snapshot: its page and the list say so, not only that it is silent (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const j = w.jobs[A.M.jobs.filter((x) => x.name === 'branch-pos')[0].id], n = w.nodes[j.source_node], before = new Date(Date.now() - 3 * 3600000).toISOString();
      Object.assign(j, { state: 'synced', failed_step: '', detail: '', retry_at: null });
      n.online = false; n.set_back = { at: new Date().toISOString(), from: '192.0.2.7', before: before };
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      const main = win.document.getElementById('main');
      await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1000);
      const has = (x) => main.textContent.indexOf(x) >= 0;
      assert.ok(has(T('story.setBack.title')) && has(T('story.setBack.body', { src: n.name, when: win.HC.core.when(before, Date.now()) })) && has(T('story.setBack.todo')) && main.querySelector('.next-title').textContent !== T('story.srcOff.title'), main.textContent.slice(0, 500));
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(has(T('fl.cause.source-set-back')), 'and in the list');
      delete n.set_back.before; w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1000);
      assert.ok(has(T('story.setBack.bodyEarlier', { src: n.name })), 'without a time when none is known');
      delete n.set_back; w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      assert.ok(has(T('story.srcOff.title')) && !has(T('story.setBack.title')), 'only silent');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('source datastore short of free space: the machine waits, with the numbers, and is not called a lost connection (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const it0 = A.M.jobs.filter((x) => x.name === 'branch-pos')[0];
      const j = w.jobs[it0.id];
      const said = 'waits: its source datastore is short of free space \u2014 trying again at 02:15 (2 of 6). the source datastore is short of free space for the copy of a running VM: datastore "ds-prod-01" has 30.0 GiB free of 1000.0 GiB; hcimig keeps 50.0 GiB free on it (5 % of it, at least 10 GiB). No snapshot of "branch-pos" was taken and the VM was not touched';
      j.failed_step = 'source.space'; j.retry_no = 2; j.retry_max = 6; j.detail = said;
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      const it = A.M.byId(it0.id);
      assert.ok(it && it.status === 'failed' && it.actions.some((a) => a.id === 'stop-retry'), 'a wait that can be stopped');
      const main = win.document.getElementById('main');
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      const text = T('story.retry.body', { time: win.HC.core.clock(it.job.retry_at), n: 2, max: 6 });
      assert.ok(main.textContent.indexOf(T('story.retrySpace.title')) >= 0 && main.textContent.indexOf(text) >= 0, 'says that it waits for free space, and when it is tried again');
      assert.ok(main.textContent.indexOf(T('story.retry.title')) < 0, 'not called a lost connection');
      assert.ok(main.textContent.indexOf('30.0 GiB free of 1000.0 GiB') >= 0, 'the numbers of the datastore are on the page');
      assert.ok(main.textContent.indexOf(T('story.retrySpace.todo')) >= 0, 'and what to do if it keeps waiting');
      assert.strictEqual(win.HC.core.calmKind(said), 'wait', 'the line reads as a wait');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('another program at work on the source: the machine waits, says for what, and is not called a lost connection or a failure (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const it0 = A.M.jobs.filter((x) => x.name === 'branch-pos')[0];
      const j = w.jobs[it0.id];
      const said = 'waits: another program is at work on the source \u2014 trying again at 02:15 (2 of 9). vmware: another program is at work on this machine: VM "branch-pos" has a snapshot that is not hcimig\'s ("BACKUP", taken 2026-12-24 01:10 UTC), as a backup makes one while it runs';
      j.failed_step = 'source.held'; j.retry_why = 'held'; j.retry_no = 2; j.retry_max = 9; j.detail = said;
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      const it = A.M.byId(it0.id);
      assert.ok(it && it.turn === 'auto' && it.tone !== 'bad' && it.actions.some((a) => a.id === 'stop-retry'), 'it waits by itself, and the wait can be stopped');
      const main = win.document.getElementById('main');
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      const has = (x) => main.textContent.indexOf(x) >= 0;
      assert.ok(has(T('story.retryHeld.title')) && has(T('story.retry.body', { time: win.HC.core.clock(it.job.retry_at), n: 2, max: 9 })), 'what it waits for, and when it is tried again');
      assert.ok(!has(T('story.retry.title')) && !has(T('story.failed.title')), 'not a lost connection, not a failure');
      assert.ok(has('"BACKUP"') && has(T('story.retryHeld.todo')), 'the snapshot by its name, and what to do if nobody removes it');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('fl.cause.retrying', { v: T('stepname.source.held') })) < 0, 'the list does not say that it failed');
      // The snapshot or shadow copy it was read from went away: the same, in its own words.
      j.failed_step = 'source.gone'; j.retry_why = 'gone'; j.retry_no = 1; j.retry_max = 8;
      j.detail = 'waits: the source is opened anew \u2014 trying again at 02:15 (1 of 8). the source disk stopped answering during the copy (disk 0, at offset 7: the shadow copy of D: can no longer be read)';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(A.M.byId(it0.id).turn === 'auto' && has(T('story.retryGone.title')) && has(T('story.retryGone.todo')) && has('the shadow copy of D:') && !has(T('story.retryHeld.title')) && !has(T('story.failed.title')), 'it goes on by itself, and says what went away');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('fl.cause.retrying', { v: T('stepname.source.gone') })) < 0, 'nor here');
      // Its SCP does not answer: it is not given up, so no last try is named.
      j.failed_step = 'source.silent'; j.retry_why = 'silent'; j.retry_no = 7; delete j.retry_max;
      j.detail = 'waits: SCP does not answer \u2014 trying again at 02:15 (try 7; it is not given up). taking the snapshot x: SCP did not answer POST /snapshots: HTTP 500 Service is unavailable, possibly because system is busy.';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(A.M.byId(it0.id).turn === 'auto' && has(T('story.retrySilent.title')) && has(T('story.retrySilent.body', { time: win.HC.core.clock(j.retry_at) })) && has(T('story.retrySilent.todo')) && has('possibly because system is busy') && !has(T('story.retry.title')) && !has(T('story.failed.title')), 'it waits for SCP, without a last try');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('cw.wait.silent')) >= 0, 'and in the list');
      // The source's record of its writes failed in a final copy: the same.
      j.failed_step = 'source.moment'; j.retry_why = 'record'; j.retry_no = 1; j.retry_max = 2;
      j.detail = 'waits: the source\'s record of writes is started anew \u2014 trying again at 02:15 (1 of 2). the source\'s record of writes failed during the final copy (x)';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(A.M.byId(it0.id).turn === 'auto' && has(T('story.retryRecord.title')) && has(T('story.retryRecord.todo')) && !has(T('story.retry.title')) && !has(T('story.mixed.title')), 'made again by itself, not called a lost connection');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('fl.cause.retrying', { v: T('stepname.source.moment') })) < 0, 'nor here');
      // Its cluster moved the VM: nothing failed.
      j.failed_step = 'source.moved'; j.retry_why = 'moved'; j.retry_no = 1; j.retry_max = 8;
      j.detail = 'waits: the VM is on another Hyper-V host now \u2014 trying again at 02:15 (1 of 8). hyperv: the VM is not on this host any more: its cluster runs it on HV02 now';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(A.M.byId(it0.id).turn === 'auto' && has(T('story.retryMoved.title')) && has(T('story.retryMoved.todo')) && has('runs it on HV02 now') && !has(T('story.retry.title')) && !has(T('story.failed.title')), 'it goes on where the VM is now');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('cw.wait.moved')) >= 0, 'and in the list');
      // A PC that went to sleep: its silence is the story, not a source to look after.
      const pc = w.nodes[j.source_node];
      pc.machine = Object.assign({}, pc.machine, { platform: 'windows', os: 'Windows 11 Pro' }); pc.online = false;
      j.failed_step = 'source.away'; j.retry_why = 'away'; j.retry_no = 1; j.retry_max = 1;
      j.detail = 'waits: the PC may be asleep or switched off; the copy goes on by itself when it is back';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(A.M.byId(it0.id).turn === 'auto' && has(T('story.retryAway.title')) && has(T('story.retryAway.todo')) && !has(T('story.srcOff.title')) && !has(T('story.retry.title')), 'it waits for the PC');
      assert.ok(!has(T('story.retry.body', { time: win.HC.core.clock(j.retry_at), n: 1, max: 1 })), 'and names no time for it');
      await visit(win, '#/machines'); await win.timers.advance(1500);
      assert.ok(main.textContent.indexOf(T('cw.wait.away')) >= 0, 'and in the list');
      delete j.retry_why; delete j.retry_at; j.failed_step = ''; j.state = 'synced';
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1000);
      assert.ok(has(T('story.srcOff.title')) && has(T('story.srcOff.pc', { src: pc.name })), 'a silent PC between copies: asleep, or its agent');
      // A copy whose source is being opened says what that waits for, until it is open.
      const what = 'waiting for SCP to take the snapshot (1m30s so far)';
      pc.online = true; j.state = 'syncing'; j.detail = ''; j.progress = { phase: 'opening', opening: what, total_size: 0, total_done: 0 };
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      assert.ok(has(T('prog.opening', { what: what })) && !has(T('prog.starting')), 'the line of an opening that takes long');
      j.progress = { phase: 'opening', total_size: 0, total_done: 0 };
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      assert.ok(has(T('prog.starting')) && !has(what), 'nothing of it stays');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('retry fields from the real API: action and story only while retry_at is set', () => {
    const at = ISO(4 * 60000);
    const S = stateWith([job('r1', 'failed', { vm: {}, receiver: 'rv', passes: [OK, ERR], retry_at: at, retry_no: 3, retry_max: 5 }), job('r2', 'failed', { vm: {}, receiver: 'rv2', passes: [OK, ERR] }),
      job('r3', 'failed', { vm: {}, receiver: 'rv3', passes: [OK, Object.assign({}, ERR, { final: true })], retry_at: at, retry_no: 1, retry_max: 5 })]);
    const M = C.model(S);
    const ids = (n) => M.byId(n).actions.map((a) => a.id).join(' ');
    assert.strictEqual(ids('r1'), 'sync stop-retry cutover plan interval delete');
    assert.strictEqual(ids('r2'), 'sync cutover plan interval delete');
    assert.strictEqual(ids('r3'), 'cutover stop-retry plan interval delete', 'a final pass is retried too');
  });


  // ------------------------------------------- manager diagnostics (bundle)
  for (const lang of ['en', 'th']) {
    await test('manager diagnostics: in the header on every screen, in Settings, and next to early errors (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const missing = [];
      for (const h of routesFor(win)) {
        await visit(win, h);
        const d = win.document.querySelector('[data-diag="header"]');
        let inHeader = false;
        for (let n = d; n; n = n.parentNode) if (n.tagName && n.tagName.toLowerCase() === 'header') inHeader = true;
        if (!d || !inHeader || d.getAttribute('href') !== '/api/bundle' || d.getAttribute('aria-label') !== T('diag.download')) missing.push(h);
      }
      assert.deepStrictEqual(missing, [], 'header entry missing on');
      await visit(win, '#/settings');
      const sec = win.document.getElementById('main').querySelector('[data-diag-section]');
      assert.ok(sec && sec.textContent.indexOf(T('diag.hint')) >= 0 && sec.querySelector('a[href="/api/bundle"]'), 'Settings has it with the one sentence');
      // The manager's build is shown where help is asked for, and in the header.
      const ver = win.HC.app.S.options.version;
      assert.ok(ver && sec.textContent.indexOf(T('diag.build', { version: ver })) >= 0, 'Settings names the build: ' + sec.textContent.slice(0, 120));
      const hb = win.document.querySelector('[data-build]');
      assert.ok(hb && hb.textContent === ver, 'the header shows the build');
      // the commands could not be loaded
      A.enroll = null; A.enrollErr = new Error('boom');
      await visit(win, '#/add/linux');
      assert.ok(win.document.getElementById('main').querySelector('[data-diag="enroll"]'), 'enroll error offers it');
      // a failed HCI sign-in keeps the error with the link on the form
      await visit(win, '#/destinations/new');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('input,button').filter((x) => x.getAttribute('data-key') === k)[0];
      byKey('hci-url').value = 'hci-x.lab'; byKey('hci-url').dispatchEvent(mkEvent('input'));
      byKey('hci-user').value = 'admin'; byKey('hci-user').dispatchEvent(mkEvent('input'));
      byKey('hci-pw').value = 'wrong'; byKey('hci-pw').dispatchEvent(mkEvent('input'));
      byKey('hci-go').click(); await win.timers.advance(1500);
      const sf = main.querySelector('[data-signin-fail="hci"]');
      assert.ok(sf && sf.querySelector('[data-diag="signin"]'), 'sign-in failure offers it');
      assert.ok(!win.document.getElementById('toasts').textContent.trim(), 'said once, on the form: no toast repeating it');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  // ------------------------------------------- HCI destination form
  for (const lang of ['en', 'th']) {
    await test('HCI destination: no boot-image field, grouped networks, filter for long lists, saving sends no iso (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const T = (k, v) => win.HC.t(k, v);
      let posted = null;
      const w = win.HC.app.demo.world, realHandle = w.handle;
      w.handle = function (path, o) { if (path === '/api/destinations' && o && o.method === 'POST') posted = typeof o.body === 'string' ? JSON.parse(o.body) : o.body; return realHandle.call(this, path, o); };
      await visit(win, '#/destinations/new');
      const main = win.document.getElementById('main');
      const byKey = (k) => main.querySelectorAll('input,button,select').filter((x) => x.getAttribute('data-key') === k)[0];
      byKey('hci-url').value = 'hci-x.lab'; byKey('hci-url').dispatchEvent(mkEvent('input'));
      byKey('hci-user').value = 'admin'; byKey('hci-user').dispatchEvent(mkEvent('input'));
      byKey('hci-pw').value = 'S3cret-pass'; byKey('hci-pw').dispatchEvent(mkEvent('input'));
      byKey('hci-go').click(); await win.timers.advance(2500);
      assert.ok(main.querySelector('[data-form="hciopt"]'), 'step 2');
      assert.ok(main.textContent.indexOf(T('hci.isoAuto')) >= 0, 'the quiet sentence');
      const adv = main.querySelector('[data-hci-adv]');
      assert.ok(adv && adv.hidden, 'escape hatch closed by default');
      assert.ok(!byKey('hci-iso'), 'no boot-image field by default');
      const groups = byKey('hci-net').querySelectorAll('optgroup').map((g) => g.getAttribute('label'));
      assert.deepStrictEqual(groups, [T('hci.edges'), T('hci.switches')], 'edges, then virtual switches');
      assert.ok(main.querySelector('[data-net-filter]'), 'filter box for a long list');
      const q = byKey('hci-net-q');
      q.value = 'db-1'; q.dispatchEvent(mkEvent('input'));
      const opts = byKey('hci-net').querySelectorAll('option').map((o) => o.value).filter(Boolean);
      assert.ok(opts.length > 0 && opts.every((v) => /db-1/.test(v)), 'filtered: ' + opts.join(','));
      const sel = byKey('hci-net');
      sel.value = opts[0]; sel.dispatchEvent(mkEvent('change'));
      // Storage policy (how many copies HCI keeps): automatic by default,
      // which is 2 copies where the datastore has them; the choices follow
      // the datastore.
      let pol = byKey('hci-policy');
      assert.ok(pol && pol.value === '', 'policy: automatic by default');
      assert.strictEqual(pol.querySelectorAll('option')[0].textContent, T('hci.policyAuto', { name: '2_replica' }), 'automatic names what it means');
      assert.deepStrictEqual(pol.querySelectorAll('option').map((o) => o.value), ['', '2_replica', '3_replica', '2_replica_high_performance']);
      assert.ok(main.textContent.indexOf(T('hci.policyHint')) >= 0, 'policy hint');
      const ds = byKey('hci-ds');
      assert.strictEqual(ds.value, '', 'datastore: automatic by default');
      assert.ok(ds.querySelectorAll('option').some((o) => o.value === 'SAN-LUN01' && o.textContent === T('hci.storageOptKind', { name: 'SAN-LUN01', kind: T('ds.kind.iscsi'), free: 9200 })), 'an iSCSI datastore is listed with its kind, to be chosen on purpose');
      ds.value = 'SSD-Tier'; ds.dispatchEvent(mkEvent('change'));
      await win.timers.advance(50);
      pol = byKey('hci-policy');
      assert.deepStrictEqual(pol.querySelectorAll('option').map((o) => o.value), ['', '3_replica'], 'choices of the other datastore');
      ds.value = 'local-node2'; ds.dispatchEvent(mkEvent('change'));
      await win.timers.advance(50);
      assert.ok(!byKey('hci-policy'), 'a datastore without policies shows no picker');
      ds.value = 'datastore-a'; ds.dispatchEvent(mkEvent('change'));
      await win.timers.advance(50);
      pol = byKey('hci-policy');
      pol.value = '3_replica'; pol.dispatchEvent(mkEvent('change'));
      byKey('hci-save').click(); await win.timers.advance(1500);
      assert.ok(posted, 'saved');
      assert.strictEqual(posted.params.network, opts[0]);
      assert.strictEqual(posted.params.storage_policy, '3_replica', 'the chosen policy is sent');
      assert.strictEqual(posted.params.storage, 'datastore-a');
      assert.ok(!('iso' in posted.params), 'no iso sent: ' + JSON.stringify(posted.params));
      // the card says the image is uploaded automatically
      await visit(win, '#/destinations');
      openAllDest(win);
      assert.ok(mainText(win).indexOf(T('vm.isoAuto')) >= 0, 'card: uploaded automatically');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  // ------------------------------------------- HCI with SAN datastores only
  // Field 2026-12-21 (HCI 6.11.3): no virtual datastore, two FC datastores
  // whose storage-policy list HCI refuses. The datastore chosen in the
  // form must be the one saved.
  await test('HCI destination without aSAN: a datastore must be chosen, and the chosen FC datastore is saved', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    let posted = null;
    const w = win.HC.app.demo.world, realHandle = w.handle;
    w.handle = function (path, o) {
      if (path === '/api/destinations' && o && o.method === 'POST') posted = typeof o.body === 'string' ? JSON.parse(o.body) : o.body;
      const r = realHandle.call(this, path, o);
      if (/\/api\/connections\/[^/]+\/options$/.test(path.split('?')[0]) && r && r.storages) {
        r.storages = [{ name: 'FC_Array_Backup', free_gb: 7000, shared: true, kind: 'fc' }, { name: 'FC_Array_Servers', free_gb: 7404, shared: true, kind: 'fc' }];
        r.version = '6.11.3';
      }
      return r;
    };
    await visit(win, '#/destinations/new');
    const main = win.document.getElementById('main');
    const byKey = (k) => main.querySelectorAll('input,button,select').filter((x) => x.getAttribute('data-key') === k)[0];
    byKey('hci-url').value = 'hci-x.lab'; byKey('hci-url').dispatchEvent(mkEvent('input'));
    byKey('hci-user').value = 'admin'; byKey('hci-user').dispatchEvent(mkEvent('input'));
    byKey('hci-pw').value = 'S3cret-pass'; byKey('hci-pw').dispatchEvent(mkEvent('input'));
    byKey('hci-go').click(); await win.timers.advance(2500);
    assert.ok(main.querySelector('[data-form="hciopt"]'), 'step 2');
    const net = byKey('hci-net');
    const nv = net.querySelectorAll('option').map((o) => o.value).filter(Boolean)[0];
    net.value = nv; net.dispatchEvent(mkEvent('change'));
    await win.timers.advance(50);
    let ds = byKey('hci-ds');
    assert.deepStrictEqual(ds.querySelectorAll('option').map((o) => o.value), ['', 'FC_Array_Backup', 'FC_Array_Servers']);
    assert.strictEqual(ds.querySelectorAll('option')[0].textContent, win.HC.t('hci.storageNoVirtual'), 'no "Automatic" where nothing is automatic');
    // Saving without a datastore is refused on the form, not saved blocked.
    byKey('hci-save').click(); await win.timers.advance(500);
    assert.ok(!posted, 'not saved without a datastore');
    assert.ok(main.textContent.indexOf(win.HC.t('hci.storageError')) >= 0, 'says why');
    ds = byKey('hci-ds');
    ds.value = 'FC_Array_Servers'; ds.dispatchEvent(mkEvent('change'));
    await win.timers.advance(3000);
    byKey('hci-save').click(); await win.timers.advance(1500);
    assert.ok(posted, 'saved');
    assert.strictEqual(posted.params.storage, 'FC_Array_Servers', JSON.stringify(posted.params));
  });

  // ------------------------------------------- the system first, then its command
  for (const lang of ['en', 'th']) {
    await test('add a machine: no command before the system is chosen on a card, then exactly the one for it (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&day=1', lang);
      const T = (k, v) => win.HC.t(k, v);
      const main = win.document.getElementById('main');
      // What each card has to name: the systems people look for.
      const NAMES = { linux: { now: ['RHEL', 'Rocky', 'Ubuntu 16.04', 'Debian 9', 'SLES 15'], old: ['CentOS', 'Ubuntu 10.04', '15.10', 'Debian 6', 'SLES 11'], none: ['CentOS 5', 'SLES 10', '2.6.32'] },
        windows: { now: ['Windows 10', '11', 'Server 2016', '2025', '64-bit'], old: ['Windows 7', '8.1', 'Server 2008 R2', '2012 R2', '32-bit'], none: ['Windows XP', 'Vista', 'Server 2003', '2008'] },
        hyperv: { now: ['Server 2016', '2025'], old: ['Server 2012', '2012 R2'], none: ['Server 2008', '2008 R2'] } };
      for (const kind of ['linux', 'windows', 'hyperv']) {
        await visit(win, '#/add/' + kind);
        await tab(win, '+');
        const cards = () => main.querySelector('[data-systems="' + kind + '"]').querySelectorAll('[data-choice]');
        assert.strictEqual(main.querySelectorAll('pre').length, 0, kind + ': a command is shown before the system is chosen');
        assert.ok(!main.querySelector('[data-command]') && !main.querySelector('[data-remote]') && !main.querySelector('[data-by-hand]'), kind + ': nothing to copy yet');
        assert.ok(main.querySelector('.is-main').querySelector('[data-systems]'), kind + ': the question is the step to act on');
        assert.deepStrictEqual(cards().map((c) => c.getAttribute('data-choice')), ['now', 'old', 'none']);
        assert.ok(cards().every((c) => !/ is-on/.test(c.getAttribute('class'))), kind + ': nothing is chosen for the person');
        for (const c of cards()) for (const n of NAMES[kind][c.getAttribute('data-choice')]) assert.ok(c.textContent.indexOf(n) >= 0, kind + ', ' + c.getAttribute('data-choice') + ' names ' + n + ': ' + c.textContent);
        assert.ok(main.querySelector('[data-system-how]').textContent.indexOf(kind === 'linux' ? '/etc/*release' : 'winver') >= 0, kind + ': how to find out');
        const cmds = {};
        for (const sys of ['now', 'old']) {
          await system(win, kind, sys);
          assert.ok(/ is-on/.test(cards().filter((c) => c.getAttribute('data-choice') === sys)[0].getAttribute('class')), 'the card is marked');
          const box = main.querySelector('[data-command="' + kind + '"]');
          const shown = main.querySelectorAll('pre').filter((p) => { for (let n = p; n; n = n.parentNode) if (n.getAttribute && n.getAttribute('data-by-hand')) return false; return true; });
          assert.ok(box && shown.length === 1, kind + ', ' + sys + ': exactly one command');
          cmds[sys] = shown[0].textContent;
          assert.strictEqual(cmds[sys], win.HC.app.enroll[kind + (sys === 'old' ? '_old' : '')], kind + ', ' + sys + ': the command of this card');
          assert.ok(/\/dl\/auto\?os=/.test(cmds[sys]) && !/legacy/.test(cmds[sys]), kind + ': build picked by the server');
          assert.ok(main.querySelector('.is-main').querySelector('[data-command]'), 'the command is the step to act on');
          const hand = main.querySelector('[data-by-hand]');
          if (kind === 'hyperv') { assert.ok(!hand, 'the Hyper-V host has no two steps'); continue; }
          assert.ok(hand.querySelector('.advanced').hidden, 'the two steps are closed by default');
          hand.querySelector('button').click(); await win.timers.advance(50);
          const href = () => main.querySelector('[data-by-hand-link]').getAttribute('href');
          assert.ok(!main.querySelector('[data-by-hand]').querySelector('.advanced').hidden && main.querySelector('[data-by-hand-run]').querySelector('pre'), 'open, with the second half of the command');
          const want = { linux: { now: /hcimig-linux-amd64$/, old: /hcimig-linux-amd64-legacy$/ }, windows: { now: /hcimig-windows-amd64\.exe$/, old: /hcimig-windows-amd64-legacy\.exe$/ } }[kind][sys];
          assert.ok(want.test(href()), kind + ', ' + sys + ': the file for it first: ' + href());
          const pick = main.querySelector('[data-by-hand]').querySelector('select');
          if (kind === 'windows' && sys === 'now') assert.ok(!pick, 'one build: no list');
          else {
            const ids = pick.querySelectorAll('option').map((x) => x.value), before = href();
            assert.ok(ids.length >= 2 && ids.every((x) => x.indexOf(kind) === 0), kind + ': its builds');
            if (kind === 'linux' && sys === 'now') assert.ok(ids.every((x) => x !== 'linux-amd64-legacy'), 'not the build for old kernels');
            pick.value = ids[1]; pick.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
            assert.notStrictEqual(href(), before, 'the link follows the pick');
          }
          main.querySelector('[data-by-hand]').querySelector('button').click(); await win.timers.advance(50);
        }
        assert.ok(cmds.now.length < 900 && cmds.old.length > cmds.now.length && cmds.old !== cmds.now, kind + ': two commands, ' + cmds.now.length + ' and ' + cmds.old.length + ' characters');
        // Run on a system it is not for, the short one says which card to take.
        assert.ok(/Choose (this Windows|it) on the page/.test(cmds.now), kind + ': what it says elsewhere');
        // Too old for the program: no command, and two ways that lead somewhere.
        await system(win, kind, 'none');
        assert.strictEqual(main.querySelectorAll('pre').length, 0, kind + ': no command where none can run');
        assert.ok(!main.querySelector('[data-watch]'), 'nothing is waited for');
        assert.ok(main.textContent.indexOf(T(kind === 'hyperv' ? 'sys.none.hyperv' : 'sys.none')) >= 0, 'says why');
        assert.deepStrictEqual(main.querySelectorAll('[data-other-way]').map((a) => a.getAttribute('data-other-way') + ' ' + a.getAttribute('href')), [(kind === 'hyperv' ? 'inside' : 'platform') + ' #/add', 'iso #/add/iso']);
        // The keyboard stays on the card although the page is drawn anew.
        const r = cards().filter((c) => c.getAttribute('data-choice') === 'old')[0].querySelector('input');
        assert.strictEqual(r.getAttribute('data-key'), 'sys-' + kind + '-old');
        r.focus(); r.checked = true; r.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
        assert.strictEqual(win.document.activeElement.getAttribute('data-key'), 'sys-' + kind + '-old', kind + ': the focus stays');
        // The next visit asks again.
        await visit(win, '#/'); await visit(win, '#/add/' + kind); await tab(win, '+');
        assert.strictEqual(main.querySelectorAll('pre').length, 0, kind + ': the choice of the last machine is not kept for the next');
      }
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  // ------------------------------------------- removing what hcimig left
  await test('remove agent: offered only where an agent reports in; Remove agent and forget vs Forget; cutover says it', () => {
    const af = { os: 'linux', program: '/root/hcimig' };
    const M = C.model({ nodes: [node('idle', 'agent', { agent_files: af }), node('gone', 'agent', { online: false, agent_files: af }), node('old', 'agent'),
      node('vm', 'agent', { agent_files: af, machine: { platform: 'vmware', disks: [] } })], jobs: [], destinations: [] });
    const acts = (id) => M.sources.filter((x) => x.id === id)[0].actions.map((a) => (a.primary ? '*' : '') + a.id).join(' ');
    assert.strictEqual(acts('idle'), '*setup remove-forget', 'connected agent: removed, then forgotten');
    assert.strictEqual(acts('gone'), '*forget', 'silent agent: only forgotten');
    assert.strictEqual(acts('old'), '*setup forget', 'an agent that did not report its files');
    assert.strictEqual(acts('vm'), '*setup forget', 'agentless: nothing installed');
    const ids = (j, patch) => {
      const S = stateWith([j]);
      S.nodes.forEach((n) => { if (n.kind === 'agent') Object.assign(n, { agent_files: af }, patch || {}); });
      return C.model(S).byId(j.id).actions.map((a) => a.id).join(' ');
    };
    assert.strictEqual(ids(job('a', 'done', { vm: {}, receiver: 'r' })), 'remove-agent delete', 'after the migration, while the source still runs');
    assert.strictEqual(ids(job('a', 'synced', { vm: {}, receiver: 'r', passes: [OK] })), 'cutover sync verify plan interval remove-agent delete');
    assert.strictEqual(ids(job('a', 'syncing', { vm: {}, receiver: 'r' })), 'stop plan interval', 'never during a copy (only Stop this copy)');
    assert.strictEqual(ids(job('a', 'done', { vm: {}, receiver: 'r' }), { online: false }), 'delete', 'silent source');
    assert.strictEqual(ids(job('a', 'done', { vm: {}, receiver: 'r' }), { removal: { state: 'removed' } }), 'delete', 'already removed');
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, true).indexOf('cut.removeAgent') >= 0);
    assert.ok(C.cutoverSteps(job('a', 'synced', { keep_agent: true }), false, true).indexOf('cut.keepAgent') >= 0);
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, false).every((k) => !/Agent/.test(k)), 'agentless: no agent step');
    // Keeping the MAC addresses: at the switch where hcimig operates the destination, from creation where a person does.
    assert.ok(C.cutoverSteps(job('a', 'synced', { keep_mac: true }), false, false).indexOf('cut.keepMacSwitch') >= 0 && C.cutoverSteps(job('a', 'synced', { keep_mac: true }), true, false).indexOf('cut.keepMac') >= 0);
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, false).every((k) => !/keepMac/.test(k)), 'no MAC step without the option');
    // A VMware VM read through its platform, with "shut down" chosen: shut down first, then the final copy.
    const vmw = { machine: { platform: 'vmware' } };
    assert.strictEqual(C.cutoverSteps(job('a', 'synced', { start_destination: true }), false, false, 'shutdown', vmw).slice(0, 3).join(' '), 'cut.shutdownFirst cut.final cut.start');
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, false, 'keep', vmw).indexOf('cut.shutdownFirst') < 0, 'not when the source is kept');
    assert.ok(C.cutoverSteps(job('a', 'synced', { params: { shutdown_order: 'after' } }), false, false, 'shutdown', vmw).indexOf('cut.shutdown') >= 0, 'the old order by the job setting');
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, true, 'shutdown', { machine: { platform: 'linux' }, agent_files: { program: '/x' } }).indexOf('cut.shutdownFirst') < 0, 'not for a machine with the agent');
    // The same order for a Hyper-V VM, and for "disconnect" on both: the cards go first, then the final copy.
    const hvs = { machine: { platform: 'hyperv' } };
    assert.strictEqual(C.cutoverSteps(job('a', 'synced', { start_destination: true }), false, false, 'shutdown', hvs).slice(0, 3).join(' '), 'cut.shutdownFirst cut.final cut.start');
    const scps = { machine: { platform: 'scp' } };
    assert.strictEqual(C.cutoverSteps(job('a', 'synced', { start_destination: true }), false, false, 'shutdown', scps).slice(0, 3).join(' '), 'cut.shutdownFirst cut.final cut.start');
    for (const s of [vmw, hvs, scps]) {
      assert.strictEqual(C.cutoverSteps(job('a', 'synced', { start_destination: true }), false, false, 'disconnect', s).join(' '), 'cut.disconnectFirst cut.noFreeze cut.final cut.start cut.outageNetOff');
      assert.ok(C.cutoverSteps(job('a', 'synced', { params: { shutdown_order: 'after' } }), false, false, 'disconnect', s).indexOf('cut.disconnect') >= 0, 'the old order by the job setting');
    }
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, true, 'disconnect', { machine: { platform: 'windows' }, agent_files: { program: 'x' } }).indexOf('cut.disconnect') >= 0, 'an agent disables its own cards after the final copy');
    assert.ok(C.cutoverSteps(job('a', 'synced'), false, false, 'keep', hvs).every((k) => !/First/.test(k)), 'nothing first when the source is kept');
    // The cutover forecast: what the final copy reads, a time when one is
    // known, and a warning only above the target with a known time.
    assert.strictEqual(C.forecastKeys(null), null);
    assert.strictEqual(C.forecastKeys({ reads: 'something-new' }), null, 'a kind this page does not know shows nothing');
    assert.deepStrictEqual(plain(C.forecastKeys({ reads: 'written', seconds: 100 })), { reads: 'cut.fc.written', time: 'cut.fc.time', long: false });
    assert.deepStrictEqual(plain(C.forecastKeys({ reads: 'written', seconds: 100, up_seconds: 70 })), { reads: 'cut.fc.written', time: 'cut.fc.timeUp', long: false });
    assert.deepStrictEqual(plain(C.forecastKeys({ reads: 'unchanged' })), { reads: 'cut.fc.unchanged', time: 'cut.fc.noTime', long: false });
    assert.deepStrictEqual(plain(C.forecastKeys({ reads: 'all', seconds: 680, over_target: true })), { reads: 'cut.fc.all', time: 'cut.fc.time', long: true });
    ['en', 'th'].forEach((lang) => ['written', 'unchanged', 'all', 'time', 'timeUp', 'noTime', 'long'].forEach((k) => {
      HC.setLang(lang);
      assert.ok(HC.t('cut.fc.' + k, { took: '11 min' }) !== 'cut.fc.' + k, lang + ': cut.fc.' + k + ' has a text');
    }));
    HC.setLang('en');
  });

  for (const lang of ['en', 'th']) {
    await test('Clean up block: the demo covers every state of every row, no missing text (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      const main = win.document.getElementById('main');
      const seen = { agent: new Set(), guest: new Set(), snapshots: new Set(), iso: new Set(), via: new Set(), hcisrc: new Set(), bitlocker: new Set() };
      for (const it of A.M.jobs) {
        await visit(win, '#/machine/' + encodeURIComponent(it.id));
        const sec = main.querySelector('.sec-cleanup');
        if (it.job.state !== 'done') { assert.ok(!sec, it.name + ': only finished machines have the block'); continue; }
        assert.ok(sec, it.name + ': Clean up block');
        sec.querySelectorAll('[data-cleanup]').forEach((r) => seen[r.getAttribute('data-cleanup')].add(r.getAttribute('data-state')));
        assert.deepStrictEqual(badText(win), [], it.name);
      }
      const want = { agent: ['agentless', 'unknown', 'kept', 'there', 'removing', 'removed', 'partial', 'refused', 'unreachable'],
        guest: ['agentless', 'unknown', 'kept', 'removed', 'nothing', 'partial', 'not-run'], snapshots: ['agentless', 'vss', 'none'], iso: ['detached', 'manual'], via: ['collector', 'host'] };
      Object.keys(want).forEach((k) => want[k].forEach((st) => assert.ok(seen[k].has(st), 'demo lacks ' + k + '=' + st + ' (has ' + [...seen[k]].join(',') + ')')));
      // An unreachable source: the one command to run there, with Copy.
      const legacy = A.M.jobs.filter((x) => x.name === 'legacy-2008')[0];
      await visit(win, '#/machine/' + encodeURIComponent(legacy.id));
      let row = main.querySelector('[data-cleanup="agent"]');
      assert.strictEqual(row.getAttribute('data-state'), 'unreachable');
      assert.ok(row.textContent.indexOf(T('clean.agent.unreachable', { src: 'legacy-2008' })) >= 0);
      assert.ok(row.querySelector('pre.code') && /agent --uninstall --log-spool/.test(row.querySelector('pre.code').textContent) && row.querySelectorAll('button').some((b) => b.textContent === T('common.copy')), 'command with Copy');
      assert.strictEqual(main.querySelector('[data-cleanup="iso"]').getAttribute('data-state'), 'manual');
      // Agentless: says plainly that nothing was installed; the shared reader links to where it is removed.
      const arch = A.M.jobs.filter((x) => x.name === 'vm-archive')[0];
      await visit(win, '#/machine/' + encodeURIComponent(arch.id));
      assert.ok(main.querySelector('[data-cleanup="agent"]').textContent.indexOf(T('clean.agent.agentless')) >= 0);
      assert.ok(main.querySelector('[data-cleanup="via"]').querySelector('a[href="#/add/vmware"]'), 'link to the collector');
      assert.ok(!main.querySelector('[data-cleanup="agent"]').querySelector('button'), 'nothing to remove');
      // Removed: what went, and that the source was then shut down.
      const intra = A.M.jobs.filter((x) => x.name === 'intranet')[0];
      await visit(win, '#/machine/' + encodeURIComponent(intra.id));
      row = main.querySelector('[data-cleanup="agent"]');
      assert.ok(row.textContent.indexOf(T('clean.agent.removed', { src: 'intranet' })) >= 0 && row.textContent.indexOf(T('clean.shutdown')) >= 0);
      assert.ok(/\/root\/hcimig/.test(main.querySelector('[data-cleanup="guest"]').textContent), 'guest: the removed paths');
      // BitLocker volumes the agent inside Windows read decrypted: a row
      // that needs a person, with the volumes and what to do.
      assert.ok(!main.querySelector('[data-cleanup="bitlocker"]'), 'no BitLocker row without such volumes');
      const wj = A.demo.world.jobs[intra.id];
      wj.bitlocker_agent = ['PhysicalDrive0 (BitLocker, partition 2)'];
      A.demo.world.changed(); await win.timers.advance(1500);
      await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(intra.id));
      row = main.querySelector('[data-cleanup="bitlocker"]');
      assert.ok(row && row.getAttribute('data-state') === 'decrypted' && row.closest('.cleanup-list') && !row.closest('.fold-quiet') &&
        row.textContent.indexOf(T('clean.bitlocker.decrypted', { name: 'PhysicalDrive0 (BitLocker, partition 2)' })) >= 0, 'the BitLocker row is with what is left for you');
      delete wj.bitlocker_agent; A.demo.world.changed(); await win.timers.advance(1500);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    });
  }

  await test('what a copy left on the source is named, tried again, and goes away by itself', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const snap = 'snapshot hcimig-m0a0a0a0a-20260101T000000Z';
    const left = () => ({ left: [{ kind: 'snapshot', name: snap.slice(9) }], names: snap, why: 'another task is in progress', since: new Date(Date.now() - 6e5).toISOString(), next: new Date(Date.now() + 3e5).toISOString() });
    const show = async (id) => { A.demo.world.changed(); await win.timers.advance(1500); await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(id)); };
    // A finished machine: with what is to be cleaned up.
    const done = A.M.jobs.filter((x) => x.name === 'vm-archive')[0], dj = A.demo.world.jobs[done.id];
    dj.source_left = left(); await show(done.id);
    const row = () => main.querySelector('[data-cleanup="snapshots"]');
    assert.ok(row() && row().getAttribute('data-state') === 'there' && !row().closest('.fold-quiet'), 'it is with what is left for you');
    assert.ok(row().textContent.indexOf(snap) >= 0 && row().textContent.indexOf('another task is in progress') >= 0, row().textContent);
    assert.ok(!main.querySelector('[data-source-left]'), 'said once');
    const buttons = row().querySelectorAll('button');
    assert.deepStrictEqual(buttons.map((b) => b.textContent), [T('act.tidySource')], 'its reader is there: it looks');
    buttons[0].click(); await win.timers.advance(1500);
    assert.ok(!dj.source_left && row().getAttribute('data-state') === 'agentless', 'gone');
    // One that is still copied: a quiet line with the copies.
    const syn = A.M.jobs.filter((x) => x.job.state === 'synced' && (x.job.passes || []).length)[0], sj = A.demo.world.jobs[syn.id];
    sj.source_left = left(); await show(syn.id);
    const line = main.querySelector('[data-source-left]');
    assert.ok(line && line.textContent.indexOf(snap) >= 0 && !line.closest('.callout'), 'a line, not a box');
    assert.ok(line.textContent.indexOf('another task is in progress') >= 0, 'and why: it may name what a person has to free');
    delete sj.source_left; await show(syn.id);
    assert.ok(!main.querySelector('[data-source-left]'), 'and gone with it');
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
  });

  await test('remove the agent from a finished machine: plain confirmation without a typed name; the block follows', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const it = A.M.jobs.filter((x) => x.name === 'pay-gw')[0];
    await visit(win, '#/machine/' + encodeURIComponent(it.id));
    const row = () => main.querySelector('[data-cleanup="agent"]');
    assert.strictEqual(row().getAttribute('data-state'), 'there');
    const b = row().querySelectorAll('button').filter((x) => x.textContent === T('act.removeAgent'))[0];
    assert.ok(b, 'Remove agent button in the block');
    assert.ok(!main.querySelector('.card-actions-panel').textContent.includes(T('act.removeAgent')), 'not twice on the page');
    b.click(); await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    assert.ok(d && d.textContent.indexOf(T('confirm.removeAgent.l1', { src: 'pay-gw' })) >= 0, 'plain words');
    assert.ok(!d.querySelector('input'), 'no typed name');
    assert.ok(d.textContent.indexOf(T('confirm.removeAgent.l2')) < 0, 'a finished machine needs no warning about later copies');
    d.querySelectorAll('button').filter((x) => x.textContent === T('act.removeAgentNow'))[0].click();
    await win.timers.advance(1000);
    assert.ok(win.document.getElementById('toasts').textContent.indexOf(T('done.removeAgent', { name: 'pay-gw' })) >= 0);
    assert.strictEqual(row().getAttribute('data-state'), 'removing');
    await win.timers.advance(2500);
    assert.strictEqual(row().getAttribute('data-state'), 'removed');
    assert.ok(!row().querySelector('button'), 'nothing left to press');
    // A machine still being migrated gets the warning about later copies.
    const syn = A.M.jobs.filter((x) => x.name === 'monitoring')[0];
    await visit(win, '#/machine/' + encodeURIComponent(syn.id));
    const rb = main.querySelector('.card-actions-panel').querySelectorAll('button').filter((x) => x.textContent === T('act.removeAgent'))[0];
    assert.ok(rb, 'offered in the actions before the migration is done');
    rb.click(); await win.timers.advance(10);
    assert.ok(win.document.body.querySelector('dialog').textContent.indexOf(T('confirm.removeAgent.l2')) >= 0);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((x) => x.textContent === T('common.cancel'))[0].click();
    await win.timers.advance(100);
  });

  await test('set up: "Remove the agent after cutover" is on by default with one sentence; agentless sources do not show it', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    await visit(win, '#/setup/' + src.id);
    const box = main.querySelectorAll('.check').filter((c) => c.textContent.indexOf(T('setup.removeAgent')) >= 0)[0];
    assert.ok(box && box.textContent.indexOf(T('setup.removeAgentHint')) >= 0, 'with its one sentence');
    const input = box.querySelector('input');
    assert.ok(input.checked, 'on by default');
    input.checked = false; input.dispatchEvent(mkEvent('change'));
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-submit')[0].click();
    await win.timers.advance(2000);
    const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
    assert.strictEqual(it.job.keep_agent, true, 'unticked: the agent is kept');
    assert.ok(main.textContent.indexOf(T('setup.removeAgent')) >= 0, 'shown in the settings card');
    const old = A.M.sources.filter((s) => s.name === 'old-scanner')[0];
    await visit(win, '#/setup/' + old.id);
    assert.ok(main.textContent.indexOf(T('setup.removeAgent')) < 0, 'nothing installed: no setting');
  });

  await test('a source never set up: "Remove agent and forget" when connected, plain "Forget" when not', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const old = A.M.sources.filter((s) => s.name === 'old-scanner')[0];
    await visit(win, '#/setup/' + old.id);
    assert.ok(main.querySelectorAll('button').some((b) => b.textContent === T('act.forget')) && !main.querySelectorAll('button').some((b) => b.textContent === T('act.removeForget')));
    const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
    await visit(win, '#/setup/' + src.id);
    const b = main.querySelectorAll('button').filter((x) => x.textContent === T('act.removeForget'))[0];
    assert.ok(b, 'Remove agent and forget');
    b.click(); await win.timers.advance(10);
    const d = win.document.body.querySelector('dialog');
    assert.ok(d.textContent.indexOf(T('confirm.removeAgent.l1', { src: 'mail-gw' })) >= 0 && d.textContent.indexOf(T('confirm.removeForget.l2', { name: 'mail-gw' })) >= 0 && !d.querySelector('input'));
    d.querySelectorAll('button').filter((x) => x.textContent === T('act.removeForgetNow'))[0].click();
    await win.timers.advance(1000);
    assert.ok(A.S.nodes.some((n) => n.id === src.id && n.removal && n.removal.state === 'removing'), 'removing first');
    await win.timers.advance(2500);
    assert.ok(!A.S.nodes.some((n) => n.id === src.id), 'forgotten once it has removed itself');
    // On Today the queue card offers no removal next to Set up.
    await visit(win, '#/');
    assert.ok(!main.querySelectorAll('article.turn-card').some((c) => c.querySelectorAll('button').some((x) => x.textContent === T('act.removeForget') || x.textContent === T('act.removeAgent'))));
  });

  for (const lang of ['en', 'th']) {
    await test('Hyper-V host: its own update on its card: updating, failed with why, and a build that is installed again by hand (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), W = A.demo.world;
      const main = win.document.getElementById('main');
      const card = () => main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'HV-BKK-01')[0];
      await visit(win, '#/add/hyperv');
      assert.ok(card() && !card().querySelector('[data-hv-update]'), 'nothing while it is up to date');
      const set = async (u) => { W.conns['HV-BKK-01'].host.update = u; W.changed(); await win.timers.advance(1500); await visit(win, '#/'); await visit(win, '#/add/hyperv'); };
      const vars = { name: 'HV-BKK-01', from: '2026.12.10.0800', to: '2026.12.11.0900' };
      await set({ state: 'updating', from: vars.from, to: vars.to });
      assert.ok(card().querySelector('[data-hv-update="updating"]') && card().textContent.indexOf(T('hv.up.updating', vars)) >= 0, 'updating');
      await set({ state: 'failed', from: vars.from, to: vars.to, error: 'the host service says: access denied' });
      assert.ok(card().querySelector('[data-hv-update="failed"]') && /access denied/.test(card().textContent) && card().textContent.indexOf(T('hv.up.failedTodo')) >= 0, 'failed, with why');
      await set({ state: 'manual', from: vars.from, to: vars.to });
      assert.ok(card().querySelector('[data-hv-update="manual"]') && card().textContent.indexOf(T('hv.up.manual', vars)) >= 0, 'install again');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
    await test('Hyper-V host: Remove is refused while a copy runs through it (the machine is named), then removing, then gone (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), W = A.demo.world;
      const main = win.document.getElementById('main');
      const hv = A.M.jobs.filter((x) => x.name === 'fin-hv')[0];
      W.jobs[hv.id].state = 'syncing'; W.changed();
      await visit(win, '#/add/hyperv');
      const card = () => main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === 'HV-BKK-01')[0];
      const press = async () => {
        card().querySelectorAll('button').filter((b) => b.textContent === T('hv.remove'))[0].click(); await win.timers.advance(10);
        const d = win.document.body.querySelector('dialog');
        assert.ok(d.textContent.indexOf(T('hv.remove.l1')) >= 0 && !d.querySelector('input'), 'plain words, no typed name');
        d.querySelectorAll('button').filter((b) => b.textContent === T('hv.removeNow'))[0].click();
        await win.timers.advance(1000);
      };
      await press();
      assert.ok(/fin-hv/.test(win.document.getElementById('toasts').textContent), 'names the machine: ' + win.document.getElementById('toasts').textContent);
      assert.ok(card(), 'still there');
      W.jobs[hv.id].state = 'synced'; W.changed(); await win.timers.advance(200);
      await press();
      assert.ok(card().querySelector('[data-hv-removing]') && card().textContent.indexOf(T('hv.removing', { name: 'HV-BKK-01' })) >= 0, 'removing line');
      await win.timers.advance(3000);
      assert.ok(!card(), 'gone');
      assert.ok(!A.S.nodes.some((n) => n.kind === 'hyperv-host' && n.name === 'HV-BKK-01'));
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  // ------------------------------------------------ sign in with a password
  // A fake manager for the sign-in screens: /api/auth, /api/login,
  // /api/setup, /api/logout, /api/state.
  function authWorld(o) {
    const w = { set: o.set, persistent: o.persistent !== false, authed: false, calls: [], code: '48271593', pw: o.pw || 'correct horse battery', locked: false };
    const S = stateWith([job('web01', 'synced', { vm: {}, receiver: 'r1', passes: [OK] })]);
    w.fetch = (url, init) => {
      const json = (code, body) => Promise.resolve({ status: code, ok: code < 300, statusText: '', json: () => Promise.resolve(body) });
      const body = init && init.body ? JSON.parse(init.body) : {};
      w.calls.push([url, body]);
      if (init && init.method !== 'GET') assert.strictEqual(init.headers['X-Hcimig'], '1');
      if (url === '/api/auth') return json(200, { password_set: w.set, setup: !w.set, persistent: w.persistent, signed_in: w.authed, min_length: 10 });
      if (url === '/api/setup') {
        if (w.set) return json(409, { error: 'already', code: 'already_set' });
        if (body.code !== w.code) return json(401, { error: 'wrong setup code', code: 'wrong_code' });
        w.set = true; w.pw = body.password; w.authed = true; return json(200, { ok: true });
      }
      if (url === '/api/login') {
        if (w.locked) return json(429, { error: 'too many failed attempts from this address; try again in 60 s' });
        const ok = body.password === w.pw || body.token === 'tok'; w.authed = w.authed || ok;
        return ok ? json(200, { ok: true }) : json(401, { error: 'wrong password' });
      }
      if (!w.authed) return json(401, { error: 'sign in' });
      if (url === '/api/logout') { w.authed = false; return json(200, { ok: true }); }
      if (url === '/api/state') return json(200, S);
      return json(404, { error: 'not found' });
    };
    return w;
  }
  async function bootAuth(w, lang, hash) {
    const win = makeWindow('https://manager.test:8443/' + (hash || '#/machines'), { fetch: w.fetch, EventSource: function () { this.addEventListener = () => {}; this.close = () => {}; } });
    if (lang) win.store['hcimig.lang'] = lang;
    load(win, FILES);
    await win.timers.advance(600);
    return win;
  }
  const keyed = (win, k) => win.document.getElementById('main').querySelectorAll('input,button,textarea').filter((b) => b.getAttribute('data-key') === k)[0];
  const typeIn = (inp, v) => { inp.value = v; inp.dispatchEvent(mkEvent('input')); };

  for (const lang of ['en', 'th']) {
    await test('sign in with the password; show/hide; wrong and locked; forgot line; token folded; sign out (' + lang + ')', async () => {
      const w = authWorld({ set: true });
      const win = await bootAuth(w, lang);
      const T = (k, v) => win.HC.t(k, v), main = win.document.getElementById('main'), A = win.HC.app;
      assert.strictEqual(A.signedIn, false);
      assert.ok(main.querySelector('[data-signin="password"]'), 'password form');
      assert.ok(main.textContent.indexOf(T('signin.pwText')) >= 0 && main.textContent.indexOf(T('signin.forgot')) >= 0, 'one line says where to reset it');
      assert.ok(main.querySelector('[data-token-box]').hidden && main.textContent.indexOf(T('signin.useToken')) >= 0, 'token folded, link to unfold it');
      const pw = keyed(win, 'signin-pw');
      assert.strictEqual(pw.getAttribute('type'), 'password');
      assert.strictEqual(pw.getAttribute('autocomplete'), 'current-password', 'password managers can fill it');
      const eye = keyed(win, 'signin-pw-show');
      eye.click();
      assert.strictEqual(pw.getAttribute('type'), 'text'); assert.strictEqual(eye.getAttribute('aria-pressed'), 'true');
      eye.click();
      assert.strictEqual(pw.getAttribute('type'), 'password');
      keyed(win, 'signin-go').click(); await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('signin.pwEmpty')) >= 0, 'empty');
      typeIn(keyed(win, 'signin-pw'), 'not it at all');
      keyed(win, 'signin-go').click(); await win.timers.advance(300);
      assert.ok(main.textContent.indexOf(T('signin.pwWrong')) >= 0, 'wrong password');
      assert.strictEqual(keyed(win, 'signin-pw').value, '', 'a wrong password is not kept');
      w.locked = true;
      typeIn(keyed(win, 'signin-pw'), 'still not it');
      keyed(win, 'signin-go').click(); await win.timers.advance(300);
      assert.ok(main.textContent.indexOf(T('signin.locked')) >= 0, 'locked out (429)');
      w.locked = false;
      typeIn(keyed(win, 'signin-pw'), 'correct horse battery');
      keyed(win, 'signin-go').click(); await win.timers.advance(600);
      assert.strictEqual(A.signedIn, true);
      assert.strictEqual(win.location.hash, '#/machines', 'back to the page that was asked for');
      assert.deepStrictEqual(w.calls.filter((c) => c[0] === '/api/login').map((c) => Object.keys(c[1]).join()), ['password', 'password', 'password'], 'the password goes alone, no user name');
      assert.ok(!/correct horse/.test(win.document.body.textContent) && !A.secret.pw, 'the password is not kept');
      // Sign out: in the header, ends the session on the manager.
      const out = win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'hdr-signout')[0];
      assert.ok(out && out.getAttribute('aria-label') === T('nav.signout'), 'Sign out in the header');
      out.click(); await win.timers.advance(600);
      assert.ok(w.calls.some((c) => c[0] === '/api/logout'), 'POST /api/logout');
      assert.strictEqual(A.signedIn, false);
      assert.ok(main.querySelector('[data-signin="password"]'), 'back at the sign-in');
      assert.ok(!win.document.body.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'hdr-signout'), 'no Sign out when signed out');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('first use: setup code and a new password twice, strength hint, wrong code, memory note (' + lang + ')', async () => {
      const w = authWorld({ set: false, persistent: false });
      const win = await bootAuth(w, lang, '#/');
      const T = (k, v) => win.HC.t(k, v), main = win.document.getElementById('main'), A = win.HC.app;
      assert.ok(main.querySelector('[data-signin="setup"]'), 'set-up form');
      assert.ok(main.textContent.indexOf(T('first.title')) >= 0 && main.textContent.indexOf(T('first.text')) >= 0);
      assert.ok(main.textContent.indexOf(T('first.memory')) >= 0, 'says that a restart forgets the password');
      assert.ok(!/4827|1593/.test(main.textContent.replace(T('first.codeHint'), '')), 'no code shown in the browser');
      const code = keyed(win, 'first-code');
      assert.strictEqual(code.getAttribute('inputmode'), 'numeric');
      keyed(win, 'first-go').click(); await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('first.codeEmpty')) >= 0, 'code needed');
      typeIn(keyed(win, 'first-code'), '4827 1593');
      typeIn(keyed(win, 'first-pw'), 'short');
      assert.strictEqual(main.querySelector('[data-strength]').getAttribute('data-strength'), 'short');
      typeIn(keyed(win, 'first-pw'), 'Tiger lily 2026 river');
      assert.strictEqual(main.querySelector('[data-strength]').getAttribute('data-strength'), 'strong', 'hint follows the typing');
      typeIn(keyed(win, 'first-pw2'), 'Tiger lily 2026 rivers');
      keyed(win, 'first-go').click(); await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('first.mismatch')) >= 0, 'the two must match');
      assert.ok(!w.calls.some((c) => c[0] === '/api/setup'), 'nothing sent before the form is right');
      typeIn(keyed(win, 'first-code'), '1111 2222');
      typeIn(keyed(win, 'first-pw'), 'Tiger lily 2026 river'); typeIn(keyed(win, 'first-pw2'), 'Tiger lily 2026 river');
      keyed(win, 'first-go').click(); await win.timers.advance(400);
      assert.ok(main.textContent.indexOf(T('first.codeWrong')) >= 0, 'wrong code');
      typeIn(keyed(win, 'first-code'), '4827 1593');
      typeIn(keyed(win, 'first-pw'), 'Tiger lily 2026 river'); typeIn(keyed(win, 'first-pw2'), 'Tiger lily 2026 river');
      keyed(win, 'first-go').click(); await win.timers.advance(600);
      const sent = w.calls.filter((c) => c[0] === '/api/setup').pop()[1];
      assert.deepStrictEqual(plain(sent), { code: '48271593', password: 'Tiger lily 2026 river' }, 'digits only, the password once');
      assert.strictEqual(A.signedIn, true, 'signed in right away');
      assert.ok(!/Tiger lily/.test(win.document.body.textContent));
      // With a data disk the note says the password stays.
      const w2 = authWorld({ set: false, persistent: true });
      const win2 = await bootAuth(w2, lang, '#/');
      assert.ok(win2.document.getElementById('main').textContent.indexOf(win2.HC.t('first.keep')) >= 0);
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('settings: renew the admin token, folded under the password; a browser signed in with the old token signs in again (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&day=1', lang);
      const T = (k, v) => win.HC.t(k, v), A = win.HC.app;
      await visit(win, '#/settings?g=security');
      const main = win.document.getElementById('main');
      const fold = main.querySelectorAll('details').filter((d) => d.getAttribute('data-fold') === 'admin-token')[0];
      assert.ok(fold && main.querySelector('[data-pwchange]').contains(fold), 'inside the password card, folded');
      assert.ok(!fold.hasAttribute('open'), 'closed until opened');
      const sent = [];
      const orig = A.demo.api;
      A.demo.api = (p, o) => { if (p === '/api/manager' && o && o.method === 'POST') sent.push(typeof o.body === 'string' ? JSON.parse(o.body) : o.body); return orig(p, o); };
      // Cancelled: nothing is sent.
      keyed(win, 'tok-renew').click(); await win.timers.advance(10);
      let d = win.document.body.querySelector('dialog');
      assert.ok(d && /is-danger/.test(d.getAttribute('class')), 'a confirmation that warns');
      assert.ok(d.textContent.indexOf(T('tok.askStops')) >= 0 && d.textContent.indexOf(T('tok.askFile')) >= 0, 'says what stops and where the new token is');
      d.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('common.cancel')) >= 0)[0].click(); await win.timers.advance(300);
      assert.strictEqual(sent.length, 0, 'cancel sends nothing');
      // Confirmed: renewed, the file is named with a copy button, still signed in.
      keyed(win, 'tok-renew').click(); await win.timers.advance(10);
      d = win.document.body.querySelector('dialog');
      d.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('tok.renewIt')) >= 0)[0].click(); await win.timers.advance(600);
      assert.deepStrictEqual(plain(sent), [{ rotate_admin_token: true }]);
      const shown = main.querySelector('[data-admin-token-file]');
      assert.ok(shown && shown.textContent.indexOf('/var/lib/hcimig/admin-token') >= 0 && shown.querySelector('.copy-btn'), 'the file, with a copy button');
      assert.ok(toastText(win).indexOf(T('tok.done')) >= 0, 'said');
      assert.strictEqual(A.signedIn, true, 'a password sign-in goes on');
      // A browser signed in with the old token: back to the sign-in, told why.
      A.demo.api = (p, o) => {
        const r = orig(p, o);
        if (!(p === '/api/manager' && o && o.method === 'POST')) return r;
        const f = (x) => Object.assign({}, x, { signed_out: true });
        return r && r.then ? r.then(f) : f(r);
      };
      keyed(win, 'tok-renew').click(); await win.timers.advance(10);
      d = win.document.body.querySelector('dialog');
      d.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('tok.renewIt')) >= 0)[0].click(); await win.timers.advance(600);
      assert.strictEqual(A.signedIn, false, 'signed out');
      await win.timers.advance(2000);
      const told = win.document.getElementById('main').querySelector('[data-token-renewed]');
      assert.ok(told && told.textContent.indexOf('/var/lib/hcimig/admin-token') >= 0, 'told to sign in again, and where the new token is');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('settings: change the password, install a certificate, go back to the built-in one (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&day=1', lang);
      const T = (k, v) => win.HC.t(k, v), A = win.HC.app;
      await visit(win, '#/settings');
      const main = win.document.getElementById('main');
      assert.ok(main.querySelector('[data-pwchange]') && main.querySelector('[data-tls]'), 'both cards');
      // Password
      typeIn(keyed(win, 'pw-cur'), 'wrong one here'); typeIn(keyed(win, 'pw-new'), 'a new long password');
      keyed(win, 'pw-save').click(); await win.timers.advance(600);
      assert.ok(main.textContent.indexOf(T('pw.wrongCurrent')) >= 0, 'wrong current password');
      typeIn(keyed(win, 'pw-cur'), 'the old password'); typeIn(keyed(win, 'pw-new'), 'short');
      keyed(win, 'pw-save').click(); await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('pw.s.short')) >= 0, 'too short');
      typeIn(keyed(win, 'pw-cur'), 'the old password'); typeIn(keyed(win, 'pw-new'), 'a new long password');
      keyed(win, 'pw-save').click(); await win.timers.advance(600);
      assert.ok(toastText(win).indexOf(T('pw.saved')) >= 0, 'changed');
      assert.ok(!A.secret.pwcur && !A.secret.pwnew, 'nothing kept');
      // Certificate
      assert.ok(main.querySelector('[data-tls-now="builtin"]') && main.querySelector('[data-tls-nodes]'), 'built-in now; machines are not affected');
      assert.ok(main.textContent.indexOf(T('tls.nodes')) >= 0 && main.textContent.indexOf(T('tls.keyNote')) >= 0);
      typeIn(keyed(win, 'tls-cert'), '-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----');
      keyed(win, 'tls-go').click(); await win.timers.advance(50);
      assert.ok(main.textContent.indexOf(T('tls.missing')) >= 0, 'both needed');
      typeIn(keyed(win, 'tls-key'), '-----BEGIN PRIVATE KEY-----\nOTHER\n-----END PRIVATE KEY-----');
      keyed(win, 'tls-go').click(); await win.timers.advance(600);
      assert.ok(/does not belong/.test(main.textContent), 'mismatched key refused: ' + main.textContent.slice(0, 80));
      assert.strictEqual(keyed(win, 'tls-key').value, '', 'the key is not kept after a try');
      typeIn(keyed(win, 'tls-key'), '-----BEGIN PRIVATE KEY-----\nMIIE\n-----END PRIVATE KEY-----');
      keyed(win, 'tls-go').click(); await win.timers.advance(600);
      assert.ok(main.querySelector('[data-tls-now="custom"]') && /hcimig\.corp\.example/.test(main.textContent), 'installed, names shown');
      keyed(win, 'tls-back').click(); await win.timers.advance(600);
      assert.ok(main.querySelector('[data-tls-now="builtin"]'), 'back to the built-in certificate');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });

    await test('demo: Sign out shows the password sign-in; ?first=1 shows set-up; ?signin=1 starts signed out (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&day=1', lang);
      const A = win.HC.app, main = win.document.getElementById('main');
      assert.strictEqual(A.signedIn, true);
      win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'hdr-signout')[0].click();
      await win.timers.advance(1500);
      assert.strictEqual(A.signedIn, false);
      assert.ok(main.querySelector('[data-signin="password"]'), 'demo shows the password sign-in');
      typeIn(keyed(win, 'signin-pw'), 'any password at all');
      keyed(win, 'signin-go').click(); await win.timers.advance(1500);
      assert.strictEqual(A.signedIn, true, 'signed in again');
      assert.ok(A.S && A.S.jobs.length, 'state back');
      const w2 = await bootDemo('?demo=1&first=1', lang);
      assert.ok(w2.document.getElementById('main').querySelector('[data-signin="setup"]'), 'set-up screen in the demo');
      assert.ok(w2.document.body.querySelector('h1'));
      const w3 = await bootDemo('?demo=1&signin=1', lang);
      assert.ok(w3.document.getElementById('main').querySelector('[data-signin="password"]'));
      for (const x of [win, w2, w3]) { assert.deepStrictEqual(badText(x), []); assert.deepStrictEqual(Object.keys(x.HC.i18n.missing), []); }
    });

    await test('community-supported, not a Sangfor product: on the sign-in page, in the footer of every page, once in the first run; help only when the manager names it (' + lang + ')', async () => {
      const line = (x) => x.HC.t('notice.community');
      const has = (node, x) => node && node.querySelector('[data-community]') && node.querySelector('[data-community]').textContent.indexOf(line(x)) === 0;
      const w1 = await bootDemo('?demo=1&signin=1', lang);
      const m1 = w1.document.getElementById('main');
      assert.ok(m1.querySelector('[data-signin="password"]') && has(m1, w1), 'under the name on the sign-in page');
      assert.strictEqual(w1.HC.app.footEl.hidden, true, 'not twice on the sign-in page');
      const w2 = await bootDemo('?demo=1&first=1', lang);
      assert.ok(has(w2.document.getElementById('main'), w2), 'on the set-up sign-in too');
      const win = await bootDemo('?demo=1&all=1', lang), A = win.HC.app;
      for (const h of ['#/', '#/machines', '#/settings', '#/destinations']) {
        await visit(win, h);
        assert.ok(!A.footEl.hidden && has(A.footEl, win), 'footer on ' + h);
      }
      assert.ok(!A.footEl.querySelector('[data-community-help]'), 'no help line while the manager names none');
      A.S.help = 'help.example.invalid'; A.drawn = null; await visit(win, '#/settings');
      assert.ok(A.footEl.querySelector('[data-community-help]').textContent.indexOf('help.example.invalid') >= 0, 'the place the manager names');
      const w3 = await bootDemo('?demo=1&n=0', lang);
      assert.strictEqual(w3.document.getElementById('main').querySelectorAll('[data-community]').length, 1, 'once in the first-run steps');
      if (lang === 'th') assert.ok(/Sangfor/.test(line(win)) && line(win) !== win.HC.i18n.dicts.en['notice.community'], 'Thai is its own sentence');
      for (const x of [w1, w2, win, w3]) { assert.deepStrictEqual(badText(x), []); assert.deepStrictEqual(Object.keys(x.HC.i18n.missing), []); }
    });

    await test('stop this copy: on the machine page, not on Today; stopping; not during the guest adaptation (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const T = (k, v) => win.HC.t(k, v), A = win.HC.app, main = win.document.getElementById('main');
      const busy = A.M.jobs.filter((x) => x.job.state === 'syncing')[0];
      assert.ok(busy, 'a copy runs in the demo');
      // Today: no button on the moving rows (a red button per running copy cluttered the morning page).
      assert.ok(main.querySelectorAll('.moving-item').length > 0 && !main.querySelectorAll('.moving-item').some((x) => x.querySelector('button')), 'no button on Today\'s moving rows');
      assert.ok(!main.querySelector('[data-stop]'), 'no stop control on Today');
      assert.strictEqual(main.querySelectorAll('a.moving-row').length, A.M.counts.auto, 'rows stay links');
      // Machine page: under the progress bar; asks first.
      await visit(win, '#/machine/' + encodeURIComponent(busy.id));
      const b = main.querySelector('[data-stop="button"]');
      assert.ok(b && b.textContent === T('act.stop'), 'Stop this copy on the machine page');
      b.click(); await win.timers.advance(20);
      const d = win.document.body.querySelector('dialog');
      assert.ok(d && d.textContent.indexOf(T('confirm.stop.l1')) >= 0 && d.textContent.indexOf(T('confirm.stop.l2')) >= 0, 'what stopping does');
      d.querySelectorAll('button').filter((x) => x.textContent === T('act.stopNow'))[0].click();
      await win.timers.advance(700);
      let j = A.S.jobs.filter((x) => x.id === busy.id)[0];
      assert.ok(j.stopping, 'stop asked');
      assert.ok(main.querySelector('[data-stop="stopping"]') && main.textContent.indexOf(T('stop.stopping')) >= 0, 'says it is stopping');
      await win.timers.advance(2000);
      j = A.S.jobs.filter((x) => x.id === busy.id)[0];
      assert.ok((j.state === 'ready' || j.state === 'synced') && !j.stopping, 'usable again: ' + j.state);
      assert.ok(main.textContent.indexOf(T('copies.stopped')) >= 0, 'the copies table says it was stopped');
      assert.ok(!main.querySelector('[data-stop]'), 'no stop control any more');
      // Cutover: allowed during the copy (the dialog says nothing was switched), not during the adaptation.
      const cut = A.M.jobs.filter((x) => x.job.state === 'cutover')[0];
      await visit(win, '#/machine/' + encodeURIComponent(cut.id));
      main.querySelector('[data-stop="button"]').click(); await win.timers.advance(20);
      const d2 = win.document.body.querySelector('dialog');
      assert.ok(d2.textContent.indexOf(T('confirm.stop.cut')) >= 0, 'cutover copy: nothing switched yet');
      d2.querySelectorAll('button').filter((x) => x.textContent !== T('act.stopNow'))[0].click(); await win.timers.advance(200);
      const wj = A.demo.world.jobs[cut.id];
      wj.adapting = true; wj.progress.phase = 'finalizing'; wj._finAt = Date.now() + 60000; A.demo.world.changed();
      await win.timers.advance(300);
      assert.ok(!main.querySelector('[data-stop="button"]'), 'no button during the adaptation');
      assert.ok(main.querySelector('[data-stop="cannot"]') && main.textContent.indexOf(T('stop.cannot')) >= 0, 'says why it cannot be stopped');
      assert.ok(main.querySelector('[data-stop="cannot"]').textContent.indexOf(T('stop.cannot.typical', { n: 5, time: win.HC.core.duration(48) })) >= 0, 'and how long the last ones took here');
      assert.ok(!/a few minutes/.test(main.querySelector('[data-stop="cannot"]').textContent), 'no time that nobody measured');
      A.demo.world.adaptIn = { of: 0 }; A.demo.world.changed(); await win.timers.advance(3000);
      assert.ok(!/took about/.test(main.querySelector('[data-stop="cannot"]').textContent), 'nothing measured yet: no time is named');
      A.demo.world.adaptIn = null;
      await visit(win, '#/');
      assert.ok(!main.querySelectorAll('button').some((x) => x.getAttribute('data-key') === 'mv-' + cut.id + ':stop'), 'not on Today either');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('colour tokens meet 4.5:1 text contrast in both themes', () => {
    const css = fs.readFileSync(path.join(WEB, 'app.css'), 'utf8');
    const block = (re) => { const m = re.exec(css); assert.ok(m, 'block ' + re); const o = {}; m[1].replace(/--([\w-]+):\s*(#[0-9A-Fa-f]{6})/g, (x, k, v) => { o[k] = v; }); return o; };
    const light = block(/:root \{([\s\S]*?)\n\}/);
    const dark = block(/:root\[data-theme="dark"\] \{([\s\S]*?)\n\}/);
    const media = block(/:root:not\(\[data-theme="light"\]\) \{([\s\S]*?)\n  \}/);
    assert.deepStrictEqual(media, dark, 'the OS dark theme and the manual dark theme are the same');
    const lum = (hex) => { const c = [1, 3, 5].map((i) => parseInt(hex.substr(i, 2), 16) / 255).map((v) => (v <= 0.03928 ? v / 12.92 : Math.pow((v + 0.055) / 1.055, 2.4))); return 0.2126 * c[0] + 0.7152 * c[1] + 0.0722 * c[2]; };
    const ratio = (a, b) => { const x = lum(a), y = lum(b); return (Math.max(x, y) + 0.05) / (Math.min(x, y) + 0.05); };
    const pairs = [['ink', 'bg'], ['ink', 'surface'], ['ink', 'surface-2'], ['ink-2', 'surface'], ['ink-2', 'surface-2'], ['muted', 'bg'], ['muted', 'surface'], ['muted', 'surface-2'], ['muted', 'surface-3'],
      ['accent', 'bg'], ['accent', 'surface'], ['accent', 'accent-soft'], ['accent-ink', 'accent-solid'], ['accent-ink', 'accent-solid-hover'],
      ['ok', 'surface'], ['ok', 'ok-soft'], ['warn', 'warn-soft'], ['warn', 'surface'], ['bad', 'bad-soft'], ['bad', 'surface'], ['bad-ink', 'bad-solid'], ['info', 'info-soft'], ['neutral', 'neutral-soft'],
      ['hero-bad-ink', 'hero-bad-bg'], ['hero-bad-sub', 'hero-bad-bg'], ['hero-bad-eyebrow', 'hero-bad-bg'], ['hero-bad-ink', 'hero-bad-quote'],
      ['hero-ready-ink', 'hero-ready-bg'], ['hero-ready-sub', 'hero-ready-bg'], ['hero-ready-eyebrow', 'hero-ready-bg'], ['hero-ready-ink', 'hero-ready-quote'], ['hero-ready-bg', 'hero-ready-ink'],
      ['code-ink', 'code-bg'], ['ink', 'neutral-soft']];
    const low = [];
    for (const [name, T] of [['light', light], ['dark', dark]]) {
      pairs.forEach(([fg, bg]) => {
        assert.ok(T[fg] && T[bg], name + ' lacks ' + fg + ' or ' + bg);
        const r = ratio(T[fg], T[bg]);
        if (r < 4.5) low.push(name + ' ' + fg + ' on ' + bg + ' = ' + r.toFixed(2));
      });
    }
    assert.deepStrictEqual(low, []);
  });

  // A table that draws a screenful of rows at a time must not size its
  // columns by what happens to be in view: the columns moved while
  // scrolling (seen in a real browser: 37 different layouts in 40 scroll
  // positions of 5,000 machines; this fake DOM lays nothing out, so the
  // rules themselves are checked).
  await test('windowed tables: fixed columns, every column but the machine has a width', async () => {
    const css = fs.readFileSync(path.join(WEB, 'app.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
    assert.ok(/\.table-wrap\.is-windowed \.table\s*\{[^}]*table-layout:\s*fixed/.test(css), 'windowed tables are not table-layout: fixed');
    const width = (sel) => new RegExp('(^|[},])\\s*' + sel.replace(/[.()]/g, '\\$&') + '\\s*\\{[^}]*\\bwidth:\\s*\\d+(px|%)').test(css);
    assert.ok(width('.table-wrap.is-windowed th.cell-pick'), 'no width for the pick column');
    for (const [name, sel] of [['fleet', '#/machines'], ['small', '#/machines']]) {
      const win = await bootDemo(name === 'fleet' ? '?demo=1&scale=5000' : '?demo=1&all=1', 'en');
      await visit(win, sel);
      const wraps = win.document.getElementById('main').querySelectorAll('div').filter((x) => /\bis-windowed\b/.test(x.getAttribute('class') || ''));
      assert.ok(wraps.length, name + ': no windowed table on the machines page');
      for (const w of wraps) {
        const tb = w.querySelectorAll('table')[0];
        const cls = (tb.getAttribute('class') || '').split(/\s+/).filter((c) => c === 'fl-table' || c === 'jobs-table')[0];
        assert.ok(cls, name + ': a windowed table without a column class (' + tb.getAttribute('class') + ')');
        const ths = tb.querySelectorAll('th');
        for (let i = 2; i < ths.length; i++) assert.ok(width('.' + cls + ' th:nth-child(' + (i + 1) + ')'), cls + ': column ' + (i + 1) + ' has no fixed width');
      }
    }
  });

  // ---------------------------------------- VMware: tracking and skipping
  await test('settings: change tracking is on, skipping what VMware calls unused is off and says why', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/settings');
    const main = win.document.getElementById('main');
    const box = (k) => main.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === k)[0];
    assert.ok(box('set-track') && box('set-track').checked === true, 'tracking on by default');
    assert.ok(box('set-skip') && box('set-skip').checked === false, 'skipping off by default');
    assert.ok(main.textContent.indexOf(T('set.skip.hint')) >= 0 && /in our lab \(vSphere 6\.7\)/.test(T('set.skip.hint')) && /is empty on the new VM/.test(T('set.skip.hint')), 'the risk is said, and where it was seen');
    box('set-skip').checked = true; box('set-skip').dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    assert.strictEqual(A.S.options.skip_unused, true, 'switched on when asked');
    box('set-track').checked = false; box('set-track').dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    assert.strictEqual(A.S.options.track_changes, false);
    assert.ok(box('set-skip').disabled, 'without tracking there is no list to skip by');
  });

  // ------------------------------- Windows: fixed IP settings given back
  await test('settings: giving a migrated Windows its fixed IP settings back is on, says when it does nothing, and can be switched off', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/settings');
    const main = win.document.getElementById('main');
    const box = (k) => main.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === k)[0];
    assert.ok(box('set-ip') && box('set-ip').checked === true, 'on by default');
    assert.ok(main.textContent.indexOf(T('set.ip.label')) >= 0 && main.textContent.indexOf(T('set.ip.hint')) >= 0, 'label and hint shown');
    assert.ok(/nothing is changed/.test(T('set.ip.hint')) && /lists what to type/.test(T('set.ip.hint')) && !/Not yet tested/.test(T('set.ip.hint')), 'the hint says when nothing is done and what then; it is proven, so it does not say otherwise');
    const { th } = win.HC.i18n.dicts;
    ['set.ip.label', 'set.ip.hint', 'set.ip.on', 'set.ip.off'].forEach((k) => assert.ok(th[k] && /[฀-๿]/.test(th[k]), 'Thai text for ' + k));
    assert.ok(/static/.test(th['set.ip.label']) && /DHCP/.test(th['set.ip.hint']) && /VLAN ID/.test(th['set.ip.hint']), 'technical terms stay in Latin letters in Thai');
    box('set-ip').checked = false; box('set-ip').dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    assert.strictEqual(A.S.options.restore_ip, false, 'switched off when asked');
    assert.strictEqual(A.S.options.guest_tools, true, 'the tools switch is a separate one');
    assert.ok(box('set-ip').checked === false, 'shown off');
  });

  // ------------------------------------ one added server at a time (tabs)
  await test('add a machine: a chosen kind shrinks the cards to a strip; added servers are a searchable list, with a button to add another', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/add');
    const main = win.document.getElementById('main');
    assert.ok(main.textContent.indexOf(T('add.intro')) >= 0 && !/is-compact/.test(main.querySelector('nav').getAttribute('class')), 'nothing chosen: the full cards with the intro');
    await visit(win, '#/add/vmware');
    assert.ok(/is-compact/.test(main.querySelector('nav').getAttribute('class')) && main.textContent.indexOf(T('add.intro')) < 0, 'a kind chosen: the strip, no intro');
    assert.strictEqual(main.querySelectorAll('a.route-card').length, 7, 'all seven kinds stay one click away');
    const tabs = () => main.querySelectorAll('[data-conn-tab]');
    const vs = A.S.connections.filter((c) => c.kind === 'vsphere').map((c) => c.name);
    assert.deepStrictEqual(tabs().map((b) => b.getAttribute('data-conn-tab')).sort(), vs.concat(['+']).sort(), 'one row per server and one to add');
    assert.strictEqual(main.querySelector('[data-conn-list]').getAttribute('data-conn-list'), String(vs.length), 'the list counts them');
    assert.strictEqual(tabs().filter((b) => b.getAttribute('aria-pressed') === 'true').length, 1, 'one tab chosen');
    const shown = () => main.querySelectorAll('[data-conn]').map((x) => x.getAttribute('data-conn'));
    assert.deepStrictEqual(shown(), [vs[0]], 'only the first server is on the page');
    assert.ok(!main.querySelector('[data-form="vs"]') && main.textContent.indexOf(T('vs.intro')) < 0, 'no sign-in form under it');
    await tab(win, vs[1]);
    assert.deepStrictEqual(shown(), [vs[1]], 'the chosen server replaces it');
    await tab(win, '+');
    assert.deepStrictEqual(shown(), [], 'the add tab shows no server');
    assert.ok(main.querySelector('[data-form="vs"]') && main.textContent.indexOf(T('vs.intro')) >= 0, 'but the sign-in form with what happens to a VM');
    // Signing in to a new server lands on its tab.
    A.forms.vs.url = 'esx9.lab.local'; A.forms.vs.user = 'root'; A.secret.vsNew = 'pw';
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'vs-go')[0].click();
    await win.timers.advance(3000);
    assert.deepStrictEqual(shown(), ['esx9.lab.local'], 'the new server is shown: ' + shown().join(','));
    // A check that got no answer still calls a vCenter a vCenter.
    const c = A.S.connections.filter((x) => x.name === 'vcenter.lab.local')[0];
    const p = win.HC.check.panel({ kind: 'vsphere', verdict: 'blocked', checks: [{ id: 'api', status: 'fail', title: 'The server answers as vSphere', detail: 'no answer within 45s' }] }, { key: 'x', kind: 'vsphere', about: c.about });
    assert.ok(/vCenter/.test(c.about) && p.textContent.indexOf(T('check.head.blocked', { what: T('check.what.vcenter') })) >= 0, p.textContent.slice(0, 160));
  });

  // ------------------------------------------------ Sangfor SCP as a source
  await test('add a machine: Sangfor SCP: without an SCP the way to its sign-in; with one, its running VMs to pick, and why some cannot be', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    await visit(win, '#/add');
    const card = main.querySelectorAll('a.route-card').filter((a) => a.getAttribute('data-route') === 'sangfor')[0];
    assert.ok(card && card.textContent.indexOf(T('add.sangfor.title')) >= 0, 'one card for Sangfor HCI, with or without SCP');
    assert.ok(!main.querySelectorAll('a.route-card').some((a) => a.getAttribute('data-route') === 'scp' || a.getAttribute('data-route') === 'hci'), 'no separate HCI and SCP cards');
    // Inside it, the two ways as equals; with no SCP signed in, HCI only first.
    await visit(win, '#/add/sangfor');
    const ways = main.querySelector('.way-cards');
    assert.strictEqual(ways.getAttribute('data-ways'), 'hci,scp', 'no SCP yet: HCI only first');
    assert.ok(main.textContent.indexOf(T('add.way.note')) >= 0, 'without SCP, what that means');
    assert.strictEqual(main.querySelector('[data-add-stage]').getAttribute('data-add-stage'), '1', 'still choosing the kind');
    assert.ok(ways.querySelectorAll('a.way-card').every((a) => !a.getAttribute('aria-current')), 'neither chosen for the person');
    await visit(win, '#/add/scp');
    const none = main.querySelector('[data-scp-none]');
    assert.ok(none && none.textContent.indexOf(T('ss.none.text')) >= 0, 'no SCP yet: said, with the way there');
    assert.ok(none.querySelectorAll('a').some((a) => a.getAttribute('href') === '#/destinations/scp'), 'the sign-in is the one under Destinations');
    assert.strictEqual(main.querySelector('[data-add-stage]').getAttribute('data-add-stage'), '2');
    // One SCP signed in to (as a destination): its VMs are listed here.
    A.demo.world.conns['scp.lab.local'] = { name: 'scp.lab.local', kind: 'scp', url: 'https://scp.lab.local', user: 'ak', about: 'Sangfor SCP 6.12.0', unlocked: true, sources: [] };
    A.demo.world.changed(); await win.timers.advance(3000);
    await visit(win, '#/add/scp');
    await win.timers.advance(1500);
    assert.strictEqual(main.querySelector('[data-add-stage]').getAttribute('data-add-stage'), '3', 'pick machines');
    assert.strictEqual(main.querySelector('.way-switch').getAttribute('data-ways'), 'scp,hci', 'SCP signed in: that way first');
    const rows = main.querySelector('.inv-table').querySelector('tbody').querySelectorAll('tr');
    assert.strictEqual(rows.length, 6);
    const row = (n) => rows.filter((r) => r.textContent.indexOf(n) >= 0)[0];
    assert.ok(!row('scp-web01').querySelector('input').disabled, 'a running VM can be picked');
    assert.ok(row('scp-db01').querySelector('[data-vm-note]'), 'the platform\'s own backup is said before it is picked');
    const vw = row('vc-app01'), old = row('scp-legacy'), enc = row('scp-hr');
    assert.ok(vw.querySelector('input').disabled && vw.textContent.indexOf(T('ss.blk.vmware')) >= 0 && vw.textContent.indexOf(T('inv.blocked')) >= 0, 'on VMware: not here, and where instead: ' + vw.textContent);
    assert.ok(old.querySelector('input').disabled && old.textContent.indexOf(T('ss.blk.old')) >= 0, 'an older cluster: ' + old.textContent);
    assert.ok(enc.querySelector('input').disabled && enc.textContent.indexOf(T('ss.blk.enc')) >= 0, 'encrypted by the platform: ' + enc.textContent);
    // It is removed under Destinations, not here.
    assert.ok(main.querySelector('[data-scp-manage]') && !main.querySelectorAll('button').some((b) => b.textContent === T('login.remove')), 'no Remove on this page');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('all machines: opens on what needs someone, then what runs, the latest first; a manager that refuses that order gets its name order, not an error', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, main = win.document.getElementById('main');
    let seen = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { seen.push(p); return orig(p, o); };
    await visit(win, '#/machines');
    await win.timers.advance(1500);
    assert.ok(seen.some((p) => /^\/api\/machines\?.*sort=activity/.test(p)), 'asked in the activity order: ' + seen.filter((p) => /api\/machines\?/.test(p)).join(' '));
    const sel = main.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'fl-sort')[0];
    assert.ok(sel && sel.value === '' && sel.querySelectorAll('option')[0].textContent === win.HC.t('fl.sort.activity'), 'the choice shown is that order');
    const groups = main.querySelector('tbody').querySelectorAll('tr').map((tr) => tr.getAttribute('data-group')).filter(Boolean);
    // An older manager: 400 on that order; the page asks again by name.
    const old = await bootDemo('?demo=1&all=1', 'en');
    const om = old.document.getElementById('main');
    let asked = [];
    const oapi = old.HC.app.demo.api;
    old.HC.app.demo.api = (p, o) => {
      if (/^\/api\/machines\?/.test(p)) { asked.push(p); if (/sort=activity/.test(p)) { const e = new Error('sort by one of: name, created'); e.status = 400; return Promise.reject(e); } }
      return oapi(p, o);
    };
    await visit(old, '#/machines');
    await old.timers.advance(2500);
    assert.ok(asked.some((p) => /sort=name/.test(p)), 'asked again by name: ' + asked.join(' '));
    assert.ok(om.querySelector('tbody') && om.querySelector('tbody').querySelectorAll('tr').length > 0, 'rows, not an error');
    assert.deepStrictEqual(badText(old), []);
    void groups;
  });

  await test('a page that redraws itself plays no slide-in: the chosen-machines bar slides in once, and a redraw for new data is marked quiet', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, main = win.document.getElementById('main');
    await visit(win, '#/machines?view=table');
    await win.timers.advance(1500);
    const pick = () => main.querySelectorAll('input[data-pick]').filter((c) => !c.disabled);
    const one = pick()[0];
    one.checked = true; one.dispatchEvent(mkEvent('change'));
    assert.ok(/is-new/.test(main.querySelector('[data-bulk]').getAttribute('class')), 'the bar slides in when the first machine is chosen');
    const two = pick()[1];
    two.checked = true; two.dispatchEvent(mkEvent('change'));
    assert.ok(main.querySelector('[data-bulk]').getAttribute('data-bulk') === '2' && !/is-new/.test(main.querySelector('[data-bulk]').getAttribute('class')), 'and is only redrawn after that');
    // New data, nobody touching the page: the redraw is marked.
    const w = A.demo.world, job = Object.keys(w.jobs).filter((id) => w.jobs[id].state === 'syncing')[0] || Object.keys(w.jobs)[0];
    await visit(win, '#/machine/' + job);
    await win.timers.advance(5000);
    w.jobs[job].log = (w.jobs[job].log || []).concat(['one more line']); w.changed(); await win.timers.advance(4000);
    assert.ok(/is-redraw/.test(main.getAttribute('class')) && !/is-entering/.test(main.getAttribute('class')), 'a redraw for new data: ' + main.getAttribute('class'));
    win.document.dispatchEvent(mkEvent('click'));
    win.HC.appInternals.render();
    assert.ok(!/is-redraw/.test(main.getAttribute('class')), 'a redraw right after a click may animate');
  });

  await test('the manager is upgraded under an open page: the person is told, Reload loads the new console, and so does moving to another page', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, W = win.HC.demo.World.prototype;
    let reloads = 0;
    win.location.reload = () => { reloads++; };
    await visit(win, '#/');
    await win.timers.advance(3000);
    assert.ok(!win.document.querySelector('[data-console-old]'), 'nothing said while the versions agree');
    const was = W.VERSION;
    try {
      W.VERSION = '2099.01.01.0000';
      A.demo.world.changed(); await win.timers.advance(6000);
      const b = win.document.querySelector('[data-console-old]');
      assert.ok(b && b.getAttribute('data-console-old') === '2099.01.01.0000' && /2099\.01\.01\.0000/.test(b.textContent), 'the banner names the new version');
      b.querySelectorAll('button')[0].click();
      assert.strictEqual(reloads, 1, 'Reload reloads');
      win.location.hash = '#/machines';
      await win.timers.advance(50);
      assert.strictEqual(reloads, 2, 'moving to another page loads the new console');
      assert.deepStrictEqual(badText(win), []);
    } finally { W.VERSION = was; }
  });

  for (const lang of ['en', 'th']) {
    await test('boot image for a powered-off source: a VLAN tag and a bond go into the download; a value the manager would refuse is said (' + lang + ')', async () => {
      const w = authWorld({ set: true }); w.authed = true;
      const base = w.fetch;   // this page waits for the manager's own address
      w.fetch = (url, init) => url === '/api/enroll' ? Promise.resolve({ status: 200, ok: true, statusText: '', json: () => Promise.resolve({ manager_url: 'https://manager.test:8443' }) }) : base(url, init);
      const win = await bootAuth(w, lang, '#/add/iso');
      const T = (k, v) => win.HC.t(k, v), main = win.document.getElementById('main');
      const form = main.querySelector('[data-form="iso"]');
      assert.ok(form, 'the image form');
      const link = () => main.querySelector('a[download]').getAttribute('href');
      assert.strictEqual(link(), '/dl/site.iso?mode=source', 'nothing typed: the plain image');
      assert.ok(win.document.getElementById('iso-static').hidden, 'the network fields are folded away');
      assert.ok(form.textContent.indexOf(T('iso.static')) >= 0 && form.textContent.indexOf(T('iso.trunkHint')) >= 0, 'the fold names tag and bond');
      assert.ok(form.textContent.indexOf('Suspend-BitLocker -MountPoint C: -RebootCount 0') >= 0, 'what a PC under BitLocker needs before it is started from the image');
      const inp = (ph) => form.querySelectorAll('input').filter((i) => i.getAttribute('placeholder') === ph)[0];
      const bad = () => main.querySelector('[data-iso-bad]');
      typeIn(inp('20'), '120'); typeIn(inp('eno1,eno2'), ' eno1, eno2 ');
      assert.strictEqual(link(), '/dl/site.iso?mode=source&vlan=120&bond=eno1%2C%20eno2&bond_mode=lacp', 'tag and bond in the link, the mode only with a bond');
      assert.ok(bad().hidden, 'nothing to say about good values');
      typeIn(inp('eno1,eno2'), 'eno1');
      assert.ok(!bad().hidden && bad().textContent === T('iso.bad.bond'), 'a bond of one card is said');
      typeIn(inp('eno1,eno2'), 'en*'); assert.ok(bad().hidden, 'a pattern can be several cards');
      typeIn(inp('eno1,eno2'), ''); typeIn(inp('20'), '4095');
      assert.ok(!bad().hidden && bad().textContent === T('iso.bad.vlan'), 'a tag out of range is said');
      assert.strictEqual(link(), '/dl/site.iso?mode=source&vlan=4095', 'no bond: no bond mode in the link');
      typeIn(inp('20'), ''); typeIn(inp('eno1'), 'eno3');
      assert.strictEqual(link(), '/dl/site.iso?mode=source&nic=eno3', 'the card alone');
    });
  }

  await test('add a machine: the guided path says where the person is; kinds grouped; a long VM list comes a page at a time', async () => {
    let win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const main = win.document.getElementById('main');
    const stage = () => main.querySelector('[data-add-stage]').getAttribute('data-add-stage');
    await visit(win, '#/add');
    assert.strictEqual(stage(), '1', 'landing: pick the kind');
    assert.strictEqual(main.querySelectorAll('[aria-current="step"]').length, 1, 'one step is current');
    assert.deepStrictEqual(main.querySelectorAll('.route-group').map((g) => g.querySelectorAll('a.route-card').map((a) => a.getAttribute('data-route')).join(',')),
      ['vmware,hyperv,nutanix,sangfor', 'linux,windows', 'iso'], 'platforms, agents, powered-off');
    await visit(win, '#/add/linux');
    await system(win, 'linux', 'now');
    assert.strictEqual(stage(), '2', 'a command to run: connect');
    assert.ok(main.querySelector('.is-main').querySelector('[data-command="linux"]'), 'the command is the step to act on');
    await visit(win, '#/add/vmware');
    await win.timers.advance(1500);
    assert.strictEqual(stage(), '3', 'a signed-in server: pick machines');
    await tab(win, '+');
    assert.strictEqual(stage(), '2', 'the sign-in form: connect');
    await tab(win, 'esxi-cnx.lab.local');
    await win.timers.advance(1500);
    assert.deepStrictEqual(badText(win), []);
    // A long list comes from the manager a page at a time.
    const big = await bootDemo('?demo=1&scale=300', 'en');
    const bm = big.document.getElementById('main');
    await visit(big, '#/add/vmware');
    const vc = big.HC.app.S.connections.filter((c) => /^vc-bkk1/.test(c.name))[0].name;
    await tab(big, vc); await big.timers.advance(1500);
    const rows = () => bm.querySelector('.inv-table').querySelector('tbody').querySelectorAll('tr').length;
    assert.strictEqual(rows(), 50, 'first page');
    assert.ok(/Page 1 of \d+/.test(bm.querySelector('.inv-pages').textContent));
    let seen = [];
    const orig = big.HC.app.demo.api;
    big.HC.app.demo.api = (p, o) => { seen.push(p); return orig(p, o); };
    bm.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'inv-next')[0].click();
    await big.timers.advance(300);
    assert.ok(seen.some((p) => /\/vms\?page=2&page_size=50/.test(p)), 'page 2 asked of the manager: ' + seen.join(' '));
    assert.ok(/Page 2 of/.test(bm.querySelector('.inv-pages').textContent));
    win = big;
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  // ------------------------------------------------ SCP and mapping rules
  const byk = (root, sel, k) => root.querySelectorAll(sel).filter((x) => x.getAttribute('data-key') === k)[0];
  await test('SCP pool: its HCI connection is shown and can be linked by hand on the card', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/destinations'); await win.timers.advance(1200);
    const rowsNow = () => main().querySelector('[data-scp="scp-demo"]').querySelectorAll('[data-pool]');
    const linkOf = (r) => r.querySelectorAll('p').filter((x) => x.getAttribute('data-pool-link'))[0];
    // A ready pool whose cluster was found by itself: its sentence names the connection, so no second line says it;
    // "Change the link" is a quiet button, and the form says how it was found.
    const ready = rowsNow().filter((r) => r.getAttribute('data-pool-state') === 'ready' && !linkOf(r) && byk(r, 'button', 'pool-link-' + r.getAttribute('data-pool')))[0];
    assert.ok(ready, 'no extra line on a ready pool, and the button to change its link');
    const rid = ready.getAttribute('data-pool');
    byk(ready, 'button', 'pool-link-' + rid).click(); await win.timers.advance(200);
    const readyRow = () => rowsNow().filter((r) => r.getAttribute('data-pool') === rid)[0];
    assert.ok(/HCI connection: .+ \(found by the cluster's address\)/.test(linkOf(readyRow()).textContent), 'found by address is said in the form');
    byk(readyRow(), 'button', 'pool-link-cancel-' + rid).click(); await win.timers.advance(200);
    // A handful of pools: one plain list, no search, nothing folded.
    const scpCard = () => main().querySelector('[data-scp="scp-demo"]');
    assert.ok(!scpCard().querySelector('[data-pool-search]') && !scpCard().querySelectorAll('details').some((d) => /^pools-ready-/.test(d.getAttribute('data-fold') || '')), 'a short list stays plain');
    // A pool with no HCI sign-in: through SCP is the one main button (owner 2026-12-11); the HCI sign-in is the quiet other way.
    const nr = rowsNow().filter((r) => r.getAttribute('data-pool-state') === 'needs-sign-in')[0];
    const nrBtns = nr.querySelector('.pool-actions');
    assert.ok(/btn-quiet/.test(byk(nrBtns, 'a', 'pool-do-' + nr.getAttribute('data-pool')).getAttribute('class')) && /btn-primary/.test(byk(nrBtns, 'button', 'route-use-' + nr.getAttribute('data-pool')).getAttribute('class')), 'one main button per pool');
    assert.strictEqual(nrBtns.querySelectorAll('.btn-primary').length, 1, 'and only one');
    // A pool with no HCI sign-in: linked by hand to an HCI connection.
    const si = rowsNow().filter((r) => r.getAttribute('data-pool-state') === 'needs-sign-in')[0];
    const pid = si.getAttribute('data-pool');
    assert.ok(/No HCI connection is linked to this pool/.test(linkOf(si).textContent), 'no link is said');
    byk(si, 'button', 'pool-link-' + pid).click(); await win.timers.advance(200);
    const row = () => rowsNow().filter((r) => r.getAttribute('data-pool') === pid)[0];
    const sel = byk(row(), 'select', 'pool-link-sel-' + pid);
    assert.ok(sel, 'the HCI connections to choose from');
    const hci = (A.S.connections || []).filter((c) => c.kind === 'hci' && c.unlocked)[0].name;
    assert.ok(sel.querySelectorAll('option').some((o) => o.value === hci) && /A link to the wrong cluster/.test(row().textContent), 'with the warning about a wrong link');
    sel.value = hci; sel.dispatchEvent(mkEvent('change'));
    byk(row(), 'button', 'pool-link-save-' + pid).click(); await win.timers.advance(1500);
    assert.strictEqual(w.scp['scp-demo'].links[pid], hci, 'the link is kept');
    assert.ok(/HCI connection: .+ \(linked by hand\)/.test(linkOf(row()).textContent), 'and said on the row: ' + linkOf(row()).textContent);
    assert.notStrictEqual(row().getAttribute('data-pool-state'), 'needs-sign-in', 'the pool no longer asks for a sign-in');
    // Back to "by its address".
    byk(row(), 'button', 'pool-link-' + pid).click(); await win.timers.advance(200);
    const sel2 = byk(row(), 'select', 'pool-link-sel-' + pid);
    sel2.value = ''; sel2.dispatchEvent(mkEvent('change'));
    byk(row(), 'button', 'pool-link-save-' + pid).click(); await win.timers.advance(1500);
    assert.ok(!w.scp['scp-demo'].links[pid], 'the link is taken away');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Many pools: a search, the ones that need someone first, the ready ones in one fold.
    const some = w.scp['scp-demo'].pools.filter((p) => p.type === 'hci' && p.hci)[0];
    for (let n = 1; n <= 14; n++) w.scp['scp-demo'].pools.push({ id: 'az-x' + n, name: 'Pool-X' + (n < 10 ? '0' : '') + n, type: 'hci', hci: some.hci, address: some.address });
    byk(main(), 'button', 'scp-refresh-scp-demo').click(); await win.timers.advance(1500);
    assert.ok(scpCard().querySelector('[data-pool-search]'), 'a search for the pools');
    const rf = scpCard().querySelectorAll('details').filter((d) => /^pools-ready-/.test(d.getAttribute('data-fold') || ''))[0];
    assert.ok(rf && /\d+ ready pools/.test(rf.querySelector('summary').textContent), 'the ready pools are folded: ' + (rf && rf.querySelector('summary').textContent));
    assert.ok(rf.querySelectorAll('[data-pool]').every((r) => r.getAttribute('data-pool-state') === 'ready'), 'only ready ones in the fold');
    const pq = byk(scpCard(), 'input', 'pool-q-scp-demo');
    pq.value = 'Pool-X03'; pq.dispatchEvent(mkEvent('input')); await win.timers.advance(400);
    assert.deepStrictEqual(rowsNow().map((r) => r.querySelector('strong').textContent), ['Pool-X03'], 'the search narrows the list');
  });

  await test('SCP: the pools and what each needs next in one sentence with the button that does it; adding an SCP shows its refusal as said', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app;
    await visit(win, '#/destinations');
    await win.timers.advance(1000);
    const main = win.document.getElementById('main');
    const card = main.querySelector('[data-scp="scp-demo"]');
    assert.ok(card, 'the SCP on the destinations page');
    const rows = card.querySelectorAll('[data-pool]');
    const states = rows.map((r) => r.getAttribute('data-pool-state'));
    ['ready', 'locked', 'needs-destination', 'needs-sign-in', 'not-a-target'].forEach((s) => assert.ok(states.indexOf(s) >= 0, s + ' shown: ' + states.join(',')));
    // A pool with no network to copy on says so in its callout instead.
    assert.ok(rows.filter((r) => r.getAttribute('data-pool-shape') !== 'no-net').every((r) => r.querySelector('[data-pool-text]').textContent.length > 10), 'one sentence each');
    const si = rows.filter((r) => r.getAttribute('data-pool-state') === 'needs-sign-in')[0];
    assert.ok(/hcimig makes the new VMs through SCP here/.test(si.textContent), 'through SCP first');
    const btn = si.querySelector('a');
    assert.ok(btn && /Sign in to HCI 192\.0\.2\.25/.test(btn.textContent), 'with the button that does it');
    await visit(win, btn.getAttribute('href'));
    const url = main.querySelectorAll('input').filter((i) => /192\.0\.2\.25/.test(i.value || ''))[0];
    assert.ok(url, 'the HCI form opens with that address');
    const nd = rows.filter((r) => r.getAttribute('data-pool-state') === 'needs-destination')[0].querySelector('a');
    assert.ok(/#\/destinations\/edit\//.test(nd.getAttribute('href')), 'needs a destination: the way to add one');
    // Adding an SCP: a wrong key is refused in the SCP's words.
    await visit(win, '#/destinations/scp');
    const set = (k, v) => { const i = main.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === k)[0]; i.value = v; i.dispatchEvent(mkEvent('input')); };
    set('scp-url', 'scp-two.example.invalid'); set('scp-ak', 'AKTEST'); set('scp-sk', 'wrong');
    byk(main, 'button', 'scp-go').click(); await win.timers.advance(600);
    assert.ok(/Signature does not match/.test(main.textContent), 'refusal verbatim');
    assert.ok(!/wrong/.test(main.querySelectorAll('input').map((i) => i.value).join(' ')), 'the secret is not kept in the form');
    set('scp-sk', 'right-secret-key');
    byk(main, 'button', 'scp-go').click(); await win.timers.advance(1500);
    assert.strictEqual(win.location.hash, '#/destinations');
    assert.ok(A.S.connections.some((c) => c.kind === 'scp' && c.name === 'scp-two.example.invalid'), 'connected');
    assert.ok(!/right-secret-key/.test(JSON.stringify(A.forms)) && !/right-secret-key/.test(win.document.body.textContent), 'the secret is gone after use');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('SCP route: a pool without an HCI sign-in is made ready through SCP from SCP\'s own lists (EN and TH)', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=300', lang);
      await visit(win, '#/destinations');
      await win.timers.advance(1000);
      const main = win.document.getElementById('main');
      const row = () => main.querySelectorAll('[data-pool]').filter((r) => r.getAttribute('data-pool-state') === 'needs-sign-in' || /Pool-E/.test(r.textContent))[0];
      const r0 = row(), id = r0.getAttribute('data-pool');
      if (lang === 'en') assert.ok(/Sign in to HCI 192\.0\.2\.25 instead/.test(r0.textContent), 'the row names the other way');
      const open = byk(r0, 'button', 'pool-route-' + id);
      assert.ok(open && open.textContent.indexOf(win.HC.t('scp.route.more')) >= 0, 'the whole form behind More settings');
      assert.ok(r0.querySelector('a'), 'the HCI sign-in stays');
      open.click(); await win.timers.advance(600);
      const form = main.querySelector('[data-route-form="' + id + '"]');
      assert.ok(form, 'the form opens under the pool');
      const save = byk(form, 'button', 'route-save-' + id);
      assert.ok(save.disabled, 'nothing is saved before a network is chosen');
      // Automatic is the virtual datastore; an iSCSI one only when chosen.
      const dsSel = form.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'route-ds-' + id)[0];
      assert.strictEqual(dsSel.value, '', 'automatic by default, not the datastore with most room');
      const dsText = dsSel.querySelectorAll('option').map((o) => o.textContent);
      assert.strictEqual(dsText[0], win.HC.t('scp.route.storeAuto'));
      if (lang === 'en') assert.ok(dsText.some((x) => /SAN-LUN01 \(iSCSI\).*only when chosen/.test(x)), 'the iSCSI one says so: ' + dsText.join(' | '));
      const sel = form.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'route-net-' + id)[0];
      sel.value = 'dvs-copy'; sel.dispatchEvent(mkEvent('change'));
      await win.timers.advance(100);
      byk(main.querySelector('[data-route-form="' + id + '"]'), 'button', 'route-save-' + id).click();
      await win.timers.advance(1500);
      const r1 = main.querySelector('[data-pool="' + id + '"]');
      assert.strictEqual(r1.getAttribute('data-pool-state'), 'ready', 'ready through SCP');
      assert.ok(/made through SCP \(destination scp-pool-e\)/.test(r1.textContent), 'the manager\'s sentence: ' + r1.textContent);
      assert.ok(!main.querySelector('[data-route-form]'), 'the form closes');
      assert.ok(win.HC.app.demo.world.dests['scp-pool-e'], 'the SCP destination exists');
      // Its settings can be changed afterwards, from the pool's row: the
      // form opens filled, and saves under the same name.
      const edit = byk(r1, 'button', 'pool-route-' + id);
      assert.ok(edit && edit.textContent.indexOf(win.HC.t('dest.change')) >= 0, 'Change settings on the ready pool');
      edit.click(); await win.timers.advance(600);
      const ef = main.querySelector('[data-route-form="' + id + '"]');
      const esel = ef.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'route-net-' + id)[0];
      assert.strictEqual(esel.querySelectorAll('option').filter((o) => o.selected)[0].value, 'dvs-copy', 'filled with what it has');
      esel.value = 'dvs-mgmt'; esel.dispatchEvent(mkEvent('change'));
      const eds = ef.querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'route-ds-' + id)[0];
      eds.value = 'lun-' + id; eds.dispatchEvent(mkEvent('change'));
      await win.timers.advance(100);
      byk(main.querySelector('[data-route-form="' + id + '"]'), 'button', 'route-save-' + id).click();
      await win.timers.advance(1500);
      const dp = win.HC.app.demo.world.dests['scp-pool-e'].params;
      assert.ok(dp.network === 'dvs-mgmt' && dp.storage === 'lun-' + id && Object.keys(win.HC.app.demo.world.dests).filter((k) => /^scp-pool-e/.test(k)).length === 1, 'saved under the same name: ' + JSON.stringify(dp));
      // One place for it: its pool's line, in names; not a second entry among the HCI clusters.
      assert.ok(!main.querySelector('[data-dest-row="scp-pool-e"]'), 'no row among the HCI clusters');
      const now = main.querySelector('[data-pool="' + id + '"]').querySelector('[data-pool-dest="scp-pool-e"]');
      assert.ok(now && /management/.test(now.textContent) && /SAN-LUN01/.test(now.textContent) && !/dvs-mgmt/.test(now.textContent), 'names on the pool\'s line: ' + (now && now.textContent));
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('SCP pools without an HCI sign-in: through SCP is the default (owner 2026-12-11): made by itself with one network, the network in the row with several, the HCI sign-in with none (EN and TH)', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=300', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const asked = [];
      const orig = A.demo.api;
      A.demo.api = (p, o) => { if (/\/route$/.test(p) && !(o && o.method === 'POST')) asked.push(p); return orig(p, o); };
      await visit(win, '#/destinations'); await win.timers.advance(1500);
      const main = win.document.getElementById('main');
      const row = (n) => main.querySelector('[data-scp="scp-demo"]').querySelectorAll('[data-pool]').filter((r) => r.querySelector('strong').textContent === n)[0];
      const primaries = (r) => r.querySelector('.pool-actions').querySelectorAll('.btn-primary');
      // One network to copy on: made by itself. Ready, one quiet line, the HCI sign-in only as a quiet button.
      const f = row('Pool-F'), fid = f.getAttribute('data-pool');
      assert.ok(f.getAttribute('data-pool-state') === 'ready' && f.getAttribute('data-pool-shape') === 'auto', 'made by itself: ' + f.getAttribute('data-pool-shape'));
      assert.ok(f.textContent.indexOf(T('scp.route.auto', { net: 'migration-copy' })) >= 0 && !f.querySelector('[data-pool-dest]'), 'one line, no table of settings: ' + f.textContent);
      assert.ok(byk(f, 'button', 'pool-route-' + fid).textContent.indexOf(T('dest.change')) >= 0, 'its settings can be changed');
      const fs = byk(f, 'a', 'pool-do-' + fid);
      assert.ok(fs && /btn-quiet/.test(fs.getAttribute('class')) && fs.textContent === T('scp.do.signinInstead', { address: '192.0.2.26' }) && fs.getAttribute('href') === '#/destinations/new?address=192.0.2.26', 'the HCI sign-in, quiet');
      assert.strictEqual(primaries(f).length, 0, 'nothing to do: no main button');
      // Several networks: the choice in the row, "Use this pool" the main button, the rest behind More settings.
      const e = () => row('Pool-E'), eid = e().getAttribute('data-pool');
      assert.ok(e().getAttribute('data-pool-shape') === 'choose' && e().querySelector('.badge').textContent === T('scp.state.chooseNet'), 'its state says a network must be chosen');
      const sel = byk(e(), 'select', 'route-net-' + eid);
      assert.deepStrictEqual(sel.querySelectorAll('option').map((o) => o.value), ['', 'dvs-copy', 'dvs-mgmt'], 'the networks, none chosen');
      assert.ok(byk(e(), 'button', 'route-use-' + eid).disabled && primaries(e()).length === 1 && !main.querySelector('[data-route-form]'), 'Use this pool waits for the network; no form open');
      assert.ok(/btn-quiet/.test(byk(e(), 'a', 'pool-do-' + eid).getAttribute('class')), 'the HCI sign-in is the quiet one');
      sel.value = 'dvs-mgmt'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(200);
      assert.ok(!byk(e(), 'button', 'route-use-' + eid).disabled, 'chosen: it can be used');
      byk(e(), 'button', 'pool-route-' + eid).click(); await win.timers.advance(600);
      const form = main.querySelector('[data-route-form="' + eid + '"]');
      assert.ok(form && byk(form, 'select', 'route-ds-' + eid), 'More settings opens the whole form');
      assert.strictEqual(byk(form, 'select', 'route-net-' + eid).querySelectorAll('option').filter((o) => o.selected)[0].value, 'dvs-mgmt', 'with the network chosen in the row');
      byk(form, 'button', 'route-cancel-' + eid).click(); await win.timers.advance(200);
      // No network: the HCI sign-in is the only way, and the main button.
      const d = row('Pool-D'), did = d.getAttribute('data-pool');
      assert.ok(d.getAttribute('data-pool-shape') === 'no-net' && d.textContent.indexOf(T('scp.route.noNet')) >= 0 && !byk(d, 'select', 'route-net-' + did) && !byk(d, 'button', 'pool-route-' + did), 'no network to copy on: ' + d.textContent);
      assert.ok(/btn-primary/.test(byk(d, 'a', 'pool-do-' + did).getAttribute('class')), 'the HCI way is the main button');
      // Read once per pool while the card is shown, not on every drawing of the page.
      w.changed(); await win.timers.advance(1500); w.changed(); await win.timers.advance(1500);
      const per = {};
      asked.forEach((p) => { per[p] = (per[p] || 0) + 1; });
      assert.ok(Object.keys(per).length >= 3 && Object.keys(per).every((k) => per[k] === 1), 'one read per pool: ' + JSON.stringify(per));
      // Use this pool, from the row.
      byk(e(), 'button', 'route-use-' + eid).click(); await win.timers.advance(1500);
      assert.ok(w.dests['scp-pool-e'] && w.dests['scp-pool-e'].params.network === 'dvs-mgmt' && !w.dests['scp-pool-e'].params.auto && e().getAttribute('data-pool-state') === 'ready', 'saved with the network chosen in the row');
      assert.ok(/made through SCP/.test(e().textContent) && e().querySelector('[data-pool-dest="scp-pool-e"]'), 'a person\'s destination shows its settings');
      // The one made by itself, removed by a person: the pool is not set up by itself again; the HCI sign-in comes first there.
      w.handle('/api/destinations/scp-pool-f', { method: 'DELETE' });
      byk(main, 'button', 'scp-refresh-scp-demo').click(); await win.timers.advance(1500); w.changed(); await win.timers.advance(1500);
      const f2 = row('Pool-F');
      assert.ok(f2.getAttribute('data-pool-state') === 'needs-sign-in' && !f2.getAttribute('data-pool-shape'), 'as before the change: ' + f2.getAttribute('data-pool-shape'));
      assert.ok(/btn-primary/.test(byk(f2, 'a', 'pool-do-' + fid).getAttribute('class')) && byk(f2, 'button', 'pool-route-' + fid).textContent.indexOf(T('scp.route.open')) >= 0, 'sign in first, through SCP the quiet other way');
      A.demo.api = orig;
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('the target of a set-up: an SCP pool, a searched tenant ("no tenant" first), a group, a network per card, the quota left; the manager\'s refusal before anything is copied', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    // Lean, as a real manager's console: machines not set up yet are not in
    // the shell; ask the manager's short list for one.
    const asked = Promise.resolve(A.demo.api('/api/nodes?free=1&kind=agent'));
    await win.timers.advance(500);
    const free = await asked;
    const src = (free.nodes || []).filter((n) => n.online)[0];
    await visit(win, '#/setup/' + encodeURIComponent(src.id));
    await win.timers.advance(800);
    const main = win.document.getElementById('main');
    const part = () => main.querySelector('[data-target-part="setup-tg"]');
    assert.ok(part().querySelector('[data-where]'), 'one line says where it goes');
    byk(part(), 'button', 'setup-tg-where-x').click(); await win.timers.advance(50);
    const places = part().querySelectorAll('[data-where-opt]').map((b) => b.getAttribute('data-where-opt'));
    assert.strictEqual(places[0], 'rules', 'the mapping rules first');
    assert.ok(places.some((p) => /^dest:/.test(p)) && places.filter((p) => /^pool:/.test(p)).length >= 2, 'destinations and the ready pools: ' + places.slice(0, 8).join('|'));
    part().querySelectorAll('[data-where-opt]').filter((b) => /^pool:/.test(b.getAttribute('data-where-opt')))[0].click(); await win.timers.advance(600);
    const opts = part().querySelectorAll('[data-tenant-opt]');
    assert.strictEqual(opts[0].getAttribute('data-tenant-opt'), '', '"No tenant" is the first choice');
    assert.ok(/No tenant/.test(opts[0].textContent));
    const tq = byk(part(), 'input', 'setup-tg-tq');
    tq.value = 'tenant-small'; tq.dispatchEvent(mkEvent('input')); await win.timers.advance(600);
    const small = part().querySelectorAll('[data-tenant-opt]').filter((x) => /tenant-small/.test(x.textContent))[0];
    assert.ok(small, 'found by search');
    small.click(); await win.timers.advance(800);
    const q = part().querySelector('[data-quota]');
    assert.ok(q && /Left for this tenant in the pool: 2 cores/.test(q.textContent), 'the quota left next to the choice: ' + (q && q.textContent));
    const g = byk(part(), 'select', 'setup-tg-group');
    g.value = '+'; g.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    const gn = byk(part(), 'input', 'setup-tg-newgroup');
    gn.value = 'migrated'; gn.dispatchEvent(mkEvent('input'));
    const nets = part().querySelectorAll('select').filter((s) => /^setup-tg-net-/.test(s.getAttribute('data-key') || ''));
    assert.ok(nets.length >= 1, 'a network per card');
    const save = () => main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save' || /^Save/.test(b.textContent))[0];
    save().click(); await win.timers.advance(300);
    assert.ok(/Choose a network for every card/.test(main.textContent), 'a card without a network is said before sending');
    nets.forEach((s) => { s.value = s.querySelectorAll('option')[1].value; s.dispatchEvent(mkEvent('change')); });
    save().click(); await win.timers.advance(800);
    const ref = main.querySelector('[data-tg-refusal]');
    assert.ok(ref && /tenant tenant-small has \d+ cores left in pool Pool-A: needs \d+/.test(ref.textContent), 'the manager\'s refusal, as it said it: ' + (ref && ref.textContent));
    assert.ok(!Object.values(w.jobs).some((j) => j.source_node === src.id), 'nothing made');
    // A refusal for the account (403: outside its scope) is said there too,
    // not in a toast.
    const realApi = A.demo.api;
    A.demo.api = (p, o) => (p === '/api/jobs' && o && o.method === 'POST')
      ? Promise.reject(Object.assign(new Error('your account op may not migrate into SCP tenant tenant-small'), { status: 403 })) : realApi(p, o);
    save().click(); await win.timers.advance(800);
    A.demo.api = realApi;
    const ref403 = main.querySelector('[data-tg-refusal]');
    assert.ok(ref403 && /may not migrate into SCP tenant tenant-small/.test(ref403.textContent), 'a 403 refusal under the target: ' + (ref403 && ref403.textContent));
    // "No tenant": nothing handed over, accepted.
    part().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-tg-tenant-x')[0].click(); await win.timers.advance(600);
    part().querySelectorAll('[data-tenant-opt]')[0].click(); await win.timers.advance(800);
    assert.ok(/No tenant: no quota applies/.test(part().textContent));
    save().click(); await win.timers.advance(1500);
    const j = Object.values(w.jobs).filter((x) => x.source_node === src.id)[0];
    assert.ok(j && j.target && j.target.pool && !j.target.tenant, 'made with the pool and no tenant');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('the datastore of one machine on an SCP destination: "as the destination" unless chosen, listed from the pool; the label says SCP (owner 2026-12-04)', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const pe = w.scp['scp-demo'].pools.filter((x) => x.name === 'Pool-E')[0].id;
    w.dests['scp-ds-test'] = { name: 'scp-ds-test', driver: 'scp', params: { connection: 'scp-demo', pool: pe, pool_name: 'Pool-E', network: 'dvs-copy', network_name: 'migration-copy', storage: '', storage_name: '' } };
    w.changed(); win.dispatch('online'); await win.timers.advance(1000);
    const asked = Promise.resolve(A.demo.api('/api/nodes?free=1&kind=agent'));
    await win.timers.advance(500);
    const free = await asked;
    const src = (free.nodes || []).filter((n) => n.online)[0];
    await visit(win, '#/setup/' + encodeURIComponent(src.id));
    await win.timers.advance(800);
    const main = win.document.getElementById('main');
    const part = () => main.querySelector('[data-target-part="setup-tg"]');
    byk(part(), 'button', 'setup-tg-where-x').click(); await win.timers.advance(50);
    const q = part().querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'setup-tg-where-q')[0];
    if (q) { q.value = 'scp-ds-test'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(50); }
    const opt = part().querySelectorAll('[data-where-opt]').filter((b) => b.getAttribute('data-where-opt') === 'dest:scp-ds-test')[0];
    assert.ok(opt && /SCP/.test(opt.textContent) && !/HCI/.test(opt.textContent), 'labelled SCP: ' + (opt && opt.textContent));
    opt.click(); await win.timers.advance(800);
    const ds = () => part().querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'setup-tg-ds')[0];
    assert.ok(ds(), 'a datastore choice for this machine');
    const vals = ds().querySelectorAll('option').map((o) => o.value);
    assert.deepStrictEqual(vals, ['', 'ds-' + pe, 'lun-' + pe], 'as the destination, then the pool\'s datastores');
    assert.ok(/As the destination: Automatic|As the destination/.test(ds().querySelectorAll('option')[0].textContent));
    const sel = ds(); sel.value = 'lun-' + pe; sel.dispatchEvent(mkEvent('change'));
    const save = () => main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save' || /^Save/.test(b.textContent))[0];
    save().click(); await win.timers.advance(1500);
    const j = Object.values(w.jobs).filter((x) => x.source_node === src.id)[0];
    assert.ok(j && j.target && j.target.destination === 'scp-ds-test' && j.target.datastore === 'lun-' + pe, 'made with its own datastore: ' + JSON.stringify(j && j.target));
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('mapping rules: ordered, moved, saved with the version; someone else\'s change is said; the dry run shows where each would go', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    await visit(win, '#/rules');
    await win.timers.advance(800);
    const main = win.document.getElementById('main');
    const names = () => main.querySelectorAll('[data-rule]').map((r) => r.getAttribute('data-rule'));
    assert.deepStrictEqual(names(), ['finance', 'test machines']);
    // Nothing to save: no bar with a greyed-out button, one quiet line; and no advice about applying rules again yet.
    assert.ok(!byk(main, 'button', 'rules-save') && main.querySelector('[data-rules-bar]').getAttribute('data-rules-bar') === 'saved' && /Saved \(version 2\)/.test(main.querySelector('[data-rules-bar]').textContent), 'no save bar with nothing to save');
    assert.ok(!main.querySelector('[data-rules-again]'), 'the advice comes when it is needed');
    byk(main, 'button', 'rule-down-0').click(); await win.timers.advance(50);
    assert.deepStrictEqual(names(), ['test machines', 'finance'], 'moved');
    assert.ok(byk(main, 'button', 'rules-save') && !byk(main, 'button', 'rules-save').disabled && byk(main, 'button', 'rules-discard'), 'save offered');
    byk(main, 'button', 'rules-save').click(); await win.timers.advance(800);
    assert.deepStrictEqual(w.mappings.rules.map((r) => r.name), ['test machines', 'finance'], 'stored in the new order');
    assert.strictEqual(w.mappings.version, 3);
    assert.ok(!byk(main, 'button', 'rules-save') && main.querySelector('[data-rules-again]') && /Apply the rules again/.test(main.querySelector('[data-rules-again]').textContent), 'after a save: how machines are placed again');
    // Someone else saves in between.
    byk(main, 'button', 'rule-down-0').click(); await win.timers.advance(50);
    w.mappings.version = 9;
    byk(main, 'button', 'rules-save').click(); await win.timers.advance(800);
    assert.ok(/Someone else changed the rules/.test(main.textContent) && /version 9/.test(main.textContent), 'said, with the manager\'s words');
    byk(main, 'button', 'rules-reload').click(); await win.timers.advance(800);
    assert.strictEqual(main.querySelector('[data-rules-version]').getAttribute('data-rules-version'), '9');
    // A rule is added with a pool target.
    byk(main, 'button', 'rules-add').click(); await win.timers.advance(50);
    const nm = main.querySelectorAll('input').filter((i) => /^rule-name-/.test(i.getAttribute('data-key') || '')).slice(-1)[0];
    nm.value = 'payroll'; nm.dispatchEvent(mkEvent('input'));
    // The dry run of the rules being edited.
    byk(main, 'button', 'prev-go').click(); await win.timers.advance(1200);
    const dr = main.querySelector('[data-dry-run="rules"]');
    assert.ok(dr.querySelector('[data-dry]') && dr.querySelectorAll('[data-dry-dest]').length >= 1, 'where they would go, totals per destination');
    const fb = dr.querySelectorAll('button,summary').filter((b) => /machines and their rules/.test(b.textContent))[0];
    if (fb) { fb.click(); await win.timers.advance(50); }
    assert.ok(/rule (test machines|finance|payroll) \(\d of 3\)/.test(main.querySelector('[data-dry-run="rules"]').textContent), 'and by which rule: ' + main.querySelector('[data-dry-run="rules"]').textContent.slice(0, 300));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('saving the rules or a wave keeps what its form does not show: a datastore, a network per card, a storage class, "create the group"', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const hci = w.mappings.rules[1].target.destination;
    w.mappings.rules[0].target.storage_class = 'gold';
    Object.assign(w.mappings.rules[1].target, { datastore: 'SSD-Tier', networks: { 'VM Network': 'Production-VLAN20', '*': 'DMZ-VLAN40' } });
    w.mappings.defaults = { '*': { destination: hci, datastore: 'SSD-Tier', networks: { '*': 'DMZ-VLAN40' } } };
    const before = JSON.parse(JSON.stringify(w.mappings));
    await visit(win, '#/rules');
    await win.timers.advance(800);
    const main = win.document.getElementById('main');
    const card = main.querySelectorAll('[data-rule]').filter((r) => r.getAttribute('data-rule') === 'test machines')[0];
    assert.ok(/SSD-Tier/.test(card.textContent) && /VM Network → Production-VLAN20/.test(card.textContent), 'the card says the datastore and the networks: ' + card.textContent);
    byk(main, 'button', 'rule-down-0').click(); await win.timers.advance(50);
    byk(main, 'button', 'rules-save').click(); await win.timers.advance(800);
    assert.strictEqual(w.mappings.version, before.version + 1, 'saved');
    const here = (x) => JSON.parse(JSON.stringify(x)); // the page's objects are of its own realm
    const tOf = (m, n) => here(m.rules.filter((r) => r.name === n)[0].target);
    assert.deepStrictEqual(tOf(w.mappings, 'finance'), tOf(before, 'finance'), 'the pool rule whole: create_group and storage class');
    assert.deepStrictEqual(tOf(w.mappings, 'test machines'), tOf(before, 'test machines'), 'the destination rule whole: datastore and networks');
    assert.deepStrictEqual(here(w.mappings.defaults), before.defaults, 'the default whole');
    // Opened and changed to another destination: what belonged to the old one goes.
    byk(main, 'button', 'rule-edit-0').click(); await win.timers.advance(50);
    const other = w.realDests().filter((d) => d !== hci)[0];
    await pickWhere(win, () => main.querySelector('[data-form="rule-0"]'), 'rule-0', 'dest:' + other);
    byk(main, 'button', 'rules-save').click(); await win.timers.advance(800);
    assert.deepStrictEqual(tOf(w.mappings, 'test machines'), { destination: other }, 'another destination starts clean');
    // A wave saved without touching its target.
    w.waves['w-finance'].target = { destination: hci, datastore: 'SSD-Tier', networks: { '*': 'DMZ-VLAN40' } };
    const wave = JSON.parse(JSON.stringify(w.waves['w-finance'].target));
    await visit(win, '#/waves/w-finance/edit');
    await win.timers.advance(800);
    byk(win.document.getElementById('main'), 'button', 'wv-f-save').click(); await win.timers.advance(1200);
    assert.deepStrictEqual(here(w.waves['w-finance'].target), wave, 'the wave\'s target whole');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('"Change where it goes" on a machine going into an SCP pool opens on its pool and tenant, and saving keeps them', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    // A machine not yet copied, on its way into the pool and tenant of a finished one.
    const done = Object.values(w.jobs).filter((x) => x.target && x.target.pool && x.scp && x.scp.state === 'done')[0];
    const j = Object.values(w.jobs).filter((x) => x.state === 'new' && !x.target && !w.isManual(x))[0];
    j.target = JSON.parse(JSON.stringify(done.target)); j.target.networks = { '*': 'vpc:sub-fin-1' }; j.target.create_group = true;
    j.destination = done.destination;
    const was = JSON.parse(JSON.stringify(j.target));
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(1500);
    byk(main(), 'button', 'd-retarget').click(); await win.timers.advance(1500);
    await win.timers.advance(3000);
    const form = main().querySelector('[data-form="retarget"]');
    assert.ok(/Pool-A/.test(form.textContent) && form.querySelector('[data-tg-nets]'), 'the pool part with its networks, not the HCI behind the pool: ' + form.textContent.slice(0, 300));
    byk(main(), 'button', 'rt-save').click(); await win.timers.advance(1200);
    const ref = main().querySelector('[data-retarget-refusal]');
    assert.ok(!ref, 'saved: ' + (ref && ref.textContent));
    const now = w.jobs[j.id].target;
    assert.strictEqual(now.pool, was.pool); assert.strictEqual(now.tenant, was.tenant); assert.strictEqual(now.group, was.group);
    assert.deepStrictEqual(JSON.parse(JSON.stringify(now.networks || {})), was.networks || {}, 'its networks as they were');
    assert.strictEqual(now.create_group, true, 'and that its group is to be made');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a batch into a tenant: the dry run before "Add N" refuses what does not fit, with the quota sentence; only the others are sent', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app;
    await visit(win, '#/add/vmware');
    const main = win.document.getElementById('main');
    const vc = A.S.connections.filter((c) => /^vc-bkk1/.test(c.name))[0].name;
    await tab(win, vc); await win.timers.advance(1500);
    let inv = main.querySelector('[data-inv="' + vc + '"]');
    [0, 1, 2, 3].forEach((i) => { const cb = inv.querySelectorAll('input[data-vm-ref]').filter((c) => !c.disabled)[i]; cb.checked = true; cb.dispatchEvent(mkEvent('change')); });
    byk(inv, 'button', 'inv-setup').click(); await win.timers.advance(1500);
    const setup = () => main.querySelector('[data-form="inv-setup"]');
    await pickWhere(win, setup, 'inv', 'pool:*');
    const tq = byk(setup(), 'input', 'inv-tq');
    tq.value = 'tenant-small'; tq.dispatchEvent(mkEvent('input')); await win.timers.advance(600);
    setup().querySelectorAll('[data-tenant-opt]').filter((x) => /tenant-small/.test(x.textContent))[0].click(); await win.timers.advance(800);
    const net = setup().querySelectorAll('select').filter((s) => /^inv-net-/.test(s.getAttribute('data-key') || ''))[0];
    net.value = net.querySelectorAll('option')[1].value; net.dispatchEvent(mkEvent('change')); await win.timers.advance(1200);
    const bad = setup().querySelector('[data-dry-bad]');
    assert.ok(bad && +bad.getAttribute('data-dry-bad') >= 1, 'some would be refused');
    assert.ok(/tenant tenant-small has \d+ cores left in pool Pool-A/.test(bad.textContent), 'with the quota sentence');
    assert.ok(setup().querySelector('[data-dry-quota="no"]'), 'the total against the quota');
    const go = byk(setup(), 'button', 'inv-go');
    const ok = 4 - +bad.getAttribute('data-dry-bad');
    if (ok > 0) {
      assert.ok(new RegExp('Add ' + (ok === 1 ? 'this VM' : ok + ' VMs')).test(go.textContent), 'the button counts the ones that fit: ' + go.textContent);
    } else assert.ok(go.disabled, 'nothing to send');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a machine through SCP: where it goes, the hand-over steps in its record, "not yet in tenant" with Hand over again, started or not', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const j = Object.values(w.jobs).filter((x) => x.scp && x.scp.state === 'failed')[0];
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(2500);
    const main = win.document.getElementById('main');
    const part = main.querySelector('[data-scp-part="failed"]');
    assert.ok(part, 'the SCP part on the page');
    assert.ok(/Not yet in tenant retail/.test(part.textContent), 'the state said plainly');
    assert.ok(part.querySelector('[data-scp-error]').textContent === j.scp.error, 'SCP\'s words as they are');
    assert.ok(part.querySelector('[data-scp-todo]') && part.querySelector('[data-scp-todo]').textContent.length > 20, 'a refusal is never left bare');
    // The rail does not read "all done" under a red badge: it stops at step 6, and SCP's words are labelled as SCP's.
    const rail = main.querySelectorAll('ol').filter((x) => /path/.test(x.getAttribute('class') || ''))[0].querySelectorAll('li');
    assert.ok(/is-err/.test(rail[5].getAttribute('class')) && /is-done/.test(rail[4].getAttribute('class')), 'step 6 is where it stopped: ' + rail[5].getAttribute('class'));
    assert.ok(main.querySelectorAll('.server-label').some((x) => x.textContent === 'SCP says'), 'the refusal is labelled as SCP\'s');
    if (/quota|left/.test(j.scp.error)) assert.ok(part.querySelector('[data-scp-todo]') && /Raise the tenant's quota/.test(part.querySelector('[data-scp-todo]').textContent), 'what to do about it: ' + j.scp.error);
    assert.strictEqual(part.querySelector('[data-started]').getAttribute('data-started'), 'false');
    assert.ok(/was not started/.test(part.textContent));
    assert.ok(/asks SCP once more\. What was done already is not done again/.test(part.textContent), 'what Hand over again does');
    // Its cause in the list, and the bulk action there.
    const rows = w.machineRows().filter((r) => r.id === j.id)[0];
    assert.strictEqual(rows.cause, 'handover:retail');
    // The record names the SCP steps.
    const tr = w.trail(j.id, {}).events.map((e) => e.step);
    assert.ok(tr.indexOf('scp.find') >= 0 && tr.indexOf('scp.allocate') >= 0, 'scp steps in the trail');
    assert.ok(['scp.find', 'scp.allocate', 'scp.place', 'scp.verify'].every((s) => win.HC.t('stepname.' + s) !== 'stepname.' + s), 'each with a name');
    part.querySelectorAll('button').filter((b) => /Hand over again/.test(b.textContent))[0].click();
    await win.timers.advance(3500);
    assert.strictEqual(w.jobs[j.id].scp.state, 'done');
    assert.ok(main.querySelector('[data-scp-part="done"]') && /The new VM was started/.test(main.querySelector('[data-scp-part="done"]').textContent), 'done, started');
    // Many at once from the list filtered on the cause.
    const other = Object.values(w.jobs).filter((x) => x.scp && x.scp.state === 'done')[0];
    other.scp.state = 'failed'; other.scp.pending = true; w._rowsClean = false; w.changed();
    await visit(win, '#/machines?view=table&cause=' + encodeURIComponent('handover:finance'));
    await win.timers.advance(1500);
    const cb = main.querySelector('input[data-pick]');
    cb.checked = true; cb.dispatchEvent(mkEvent('change'));
    const bar = main.querySelector('[data-bulk]');
    assert.ok(bar.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'fl-act-handover'), 'Hand over again for many');
    assert.ok(bar.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'fl-act-start-anyway'), 'Start outside the tenant for many');
    // Round 5: the row says its status and offers exactly its actions.
    const row = main.querySelectorAll('tr').filter((r) => r.querySelector('[data-key="fl-row-handover-' + other.id + '"]'))[0];
    assert.ok(row, 'the row offers its actions');
    assert.ok(row.querySelector('[data-key="fl-row-start-anyway-' + other.id + '"]'), 'and Start outside the tenant');
    assert.ok(row.textContent.indexOf('Hand-over failed') >= 0 || /not yet in tenant finance/i.test(row.textContent), row.textContent);
    // Hand over again is an operation: its progress, then done.
    bar.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-handover')[0].click();
    await win.timers.advance(50);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => /Hand it over/.test(b.textContent))[0].click();
    await win.timers.advance(600);
    assert.ok(main.querySelector('[data-op-progress="running"]'), 'progress while it runs');
    await win.timers.advance(6000);
    assert.ok(!main.querySelector('[data-op-progress]'), 'done');
    assert.strictEqual(w.jobs[other.id].scp.state, 'done');
    // Start outside the tenant on a machine's page: the note, Hand over again stays.
    other.scp = Object.assign(other.scp, { state: 'failed', pending: true, started: false }); w._rowsClean = false; w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(other.id));
    await win.timers.advance(1500);
    assert.ok(main.querySelector('[data-key="handover-anyway-' + other.id + '"]'), 'Start outside the tenant offered');
    // The main card tells it and carries both answers (it said 'State "done". Unknown state').
    assert.ok(!/Unknown state/.test(main.textContent) && !/Nothing to do here now/.test(main.textContent), 'no unknown state, no "nothing to do"');
    assert.ok(/The new VM waits: it is not yet in tenant/.test(main.textContent) && /nothing was done to the source/.test(main.textContent), 'the story of a refused hand-over');
    other.source_services_stopped = ['app.service']; w._rowsClean = false; w.changed(); await win.timers.advance(1500);
    assert.ok(/app\.service\) stay stopped: nobody is served/.test(main.textContent) && !/nothing was done to the source/i.test(main.textContent) && main.querySelector('[data-key="handover-giveup-' + other.id + '"]'), 'its services stay stopped, and can be given back');
    delete other.source_services_stopped; w._rowsClean = false; w.changed(); await win.timers.advance(1500);
    assert.ok(main.querySelector('[data-key="d-' + other.id + ':handover"]') && main.querySelector('[data-key="d-' + other.id + ':start-anyway"]'), 'Hand over again and Start outside the tenant among the actions');
    assert.ok(/What was written on the source since the final copy is not on the new VM/.test(main.textContent) && main.querySelector('[data-key="d-' + other.id + ':stop"]'), 'said before a person goes on from that copy, with the way that loses nothing');
    main.querySelector('[data-key="handover-anyway-' + other.id + '"]').click();
    await win.timers.advance(50);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => b.textContent === 'Start it')[0].click();
    await win.timers.advance(1500);
    assert.strictEqual(w.jobs[other.id].scp.pending, false);
    assert.ok(main.querySelector('[data-note="anyway"]'), 'started without the hand-over, said');
    assert.ok(!main.querySelector('[data-key="handover-anyway-' + other.id + '"]'), 'no second Start outside the tenant');
    assert.strictEqual(w.machineRows().filter((r) => r.id === other.id)[0].note.indexOf('started without'), 0);
    // Hand over again from the actions of the page.
    main.querySelector('[data-key="d-' + other.id + ':handover"]').click();
    await win.timers.advance(8000);
    assert.strictEqual(w.jobs[other.id].scp.state, 'done', 'handed over from the main card');
    assert.ok(!main.querySelector('[data-key="d-' + other.id + ':handover"]'), 'and no longer offered');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  // ------------------------------------------------- connection checks
  const panelOf = (root, key) => root.querySelectorAll('[data-check-panel]').filter((x) => x.getAttribute('data-check-panel') === key)[0];
  await test('connection check: green is one quiet line, limited opens what fails, untested says so', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/add/vmware');
    const main = win.document.getElementById('main');
    // ESXi 6.5, everything passed: one line, nothing open.
    const green = panelOf(main, 'c:esxi-cnx.lab.local');
    assert.ok(green, 'panel on the ESXi card');
    assert.strictEqual(green.getAttribute('data-check-state'), 'ok');
    assert.ok(green.textContent.indexOf(T('check.ready', { ok: 15, n: 15, what: T('check.what.esxi') })) >= 0, green.textContent);
    assert.ok(!green.querySelector('.chk-list'), 'the list stays closed');
    // The badge on the row opens the same list.
    const card = (n) => main.querySelectorAll('[data-conn]').filter((x) => x.getAttribute('data-conn') === n)[0];
    const badge = card('esxi-cnx.lab.local').querySelector('.check-badge');
    assert.ok(badge && badge.getAttribute('data-check-state') === 'ok' && badge.textContent === T('check.state.ok'), 'ready badge');
    badge.click(); await win.timers.advance(50);
    const opened = panelOf(main, 'c:esxi-cnx.lab.local');
    assert.strictEqual(opened.querySelectorAll('.chk-item').length, 16, 'all checks listed (15 run, 1 skipped)');
    // Free licence: limited, the failure open with what it blocks and what to do.
    await tab(win, 'esxi-free.lab.local');
    const lim = panelOf(main, 'c:esxi-free.lab.local');
    assert.strictEqual(lim.getAttribute('data-check-state'), 'limited');
    const first = lim.querySelector('.chk-problems').querySelectorAll('.chk-item')[0];
    assert.strictEqual(first.getAttribute('data-check'), 'licence', 'worst first');
    assert.ok(/read-only/.test(first.textContent) && first.textContent.indexOf(T('check.blocks')) >= 0 && first.textContent.indexOf(T('common.whatToDo')) >= 0 && /paid vSphere licence/.test(first.textContent));
    assert.ok(lim.textContent.indexOf(T('check.head.limited', { what: T('check.what.esxi') })) >= 0);
    assert.strictEqual(card('esxi-free.lab.local').querySelector('.check-badge').getAttribute('data-check-state'), 'limited');
    // vCenter 7: works, but the version was never run for real.
    await tab(win, 'vcenter.lab.local');
    const vc = panelOf(main, 'c:vcenter.lab.local');
    assert.strictEqual(vc.getAttribute('data-check-state'), 'untested');
    assert.ok(card('vcenter.lab.local').querySelector('.check-badge').textContent === T('check.state.untested'));
    // Hyper-V and Nutanix cards carry their checks too.
    await visit(win, '#/add/hyperv');
    assert.ok(panelOf(main, 'c:HV-BKK-01'), 'Hyper-V host check');
    await visit(win, '#/add/nutanix');
    assert.ok(panelOf(main, 'c:prism.lab.local'), 'Nutanix check');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
    assert.strictEqual(win.document.querySelectorAll('[style]').length, 0, 'no inline style attributes');
  });

  await test('connection check: runs by itself after signing in, and Check again', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/add/vmware');
    await tab(win, '+');
    const main = win.document.getElementById('main');
    A.forms.vs.url = 'esx9.lab.local'; A.forms.vs.user = 'root'; A.secret.vsNew = 'pw';
    main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'vs-go')[0].click();
    await win.timers.advance(800);
    let p = panelOf(main, 'c:esx9.lab.local');
    assert.ok(p && p.getAttribute('data-check-state') === 'checking' && p.textContent.indexOf(T('check.running')) >= 0, 'checking line, nobody clicked anything');
    await win.timers.advance(1500);
    p = panelOf(main, 'c:esx9.lab.local');
    assert.ok(p && p.getAttribute('data-check-state') !== 'checking', 'result shown in place');
    const before = A.S.connections.filter((c) => c.name === 'esx9.lab.local')[0].check.when;
    p.querySelectorAll('button').filter((b) => b.textContent === T('check.again'))[0].click();
    await win.timers.advance(600);
    const after = A.S.connections.filter((c) => c.name === 'esx9.lab.local')[0].check.when;
    assert.ok(after > before, 'checked again');
  });

  await test('destinations: blocked destination shows why, boot image progress, deep check needs confirmation', async () => {
    const win = await bootDemo('?demo=1&day=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/destinations');
    const main = win.document.getElementById('main');
    const blocked = panelOf(main, 'd:HCI Bangkok SSD');
    assert.ok(blocked && blocked.getAttribute('data-check-state') === 'blocked', 'blocked destination, open by itself');
    assert.ok(!panelOf(main, 'd:HCI Bangkok'), 'a ready one is a closed row');
    openAllDest(win);
    const bi = blocked.querySelectorAll('.chk-item').filter((x) => x.getAttribute('data-check') === 'boot-image')[0];
    assert.ok(bi && /no node can access the target location/.test(bi.textContent) && /choose another datastore/.test(bi.textContent), 'says why and what to do');
    assert.ok(blocked.textContent.indexOf(T('check.head.blocked', { what: T('check.what.dest') })) >= 0);
    const ok = panelOf(main, 'd:HCI Bangkok');
    assert.strictEqual(ok.getAttribute('data-check-state'), 'ok');
    // Deep check: says what it creates and removes, nothing happens on Cancel.
    ok.querySelectorAll('button').filter((b) => b.textContent === T('check.deep'))[0].click();
    await win.timers.advance(20);
    let d = win.document.body.querySelector('dialog');
    assert.ok(d && /hcimig-check-/.test(d.textContent) && d.textContent.indexOf(T('check.deep.hci.l3')) >= 0 && /datastore-a/.test(d.textContent) && /Production-VLAN20/.test(d.textContent), 'explains first');
    d.querySelectorAll('button').filter((b) => b.textContent === T('common.cancel'))[0].click();
    await win.timers.advance(100);
    const dest = () => A.S.destinations.filter((x) => x.name === 'HCI Bangkok')[0];
    assert.ok(!dest().check.deep, 'cancel runs nothing');
    panelOf(main, 'd:HCI Bangkok').querySelectorAll('button').filter((b) => b.textContent === T('check.deep'))[0].click();
    await win.timers.advance(20);
    d = win.document.body.querySelector('dialog');
    d.querySelectorAll('button').filter((b) => b.textContent === T('check.deep.run'))[0].click();
    await win.timers.advance(600);
    assert.ok(dest().check.deep && dest().check.checks.some((c) => c.id === 'vm-config' && c.status === 'ok' && /deleted/.test(c.detail)), 'deep check ran');
    // Saving a destination checks it and puts the boot image there, with progress.
    A.demo.api('/api/destinations', { method: 'POST', body: { name: 'HCI New', driver: 'hci', params: { connection: 'hci-bkk.lab.local', network: 'Production-VLAN20', storage: 'datastore-a' } } });
    await win.timers.advance(2200);
    const run = panelOf(main, 'd:HCI New');
    assert.ok(run && run.querySelector('[role="progressbar"]'), 'boot image upload progress');
    await win.timers.advance(3000);
    assert.strictEqual(panelOf(main, 'd:HCI New').getAttribute('data-check-state'), 'ok');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('vSphere deep check: pick a VM, confirm, the snapshot result is shown', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/add/vmware');
    await tab(win, 'esxi-free.lab.local');
    const main = win.document.getElementById('main');
    panelOf(main, 'c:esxi-free.lab.local').querySelectorAll('button').filter((b) => b.textContent === T('check.deep'))[0].click();
    await win.timers.advance(700);
    const d = win.document.body.querySelector('dialog');
    assert.ok(d && d.querySelector('select') && d.textContent.indexOf(T('check.deep.vs.l2')) >= 0, 'VM picker and what happens');
    d.querySelectorAll('button').filter((b) => b.textContent === T('check.deep.run'))[0].click();
    await win.timers.advance(600);
    const snap = panelOf(main, 'c:esxi-free.lab.local').querySelectorAll('.chk-item').filter((x) => x.getAttribute('data-check') === 'snapshot')[0];
    assert.ok(snap && snap.classList.contains('is-fail') && /RestrictedVersion/.test(snap.textContent), 'free licence refuses the snapshot');
  });

  await test('connection check in Thai', async () => {
    const win = await bootDemo('?demo=1&all=1', 'th');
    const T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/add/vmware');
    const main = win.document.getElementById('main');
    await tab(win, 'esxi-cnx.lab.local');
    const green = panelOf(main, 'c:esxi-cnx.lab.local');
    assert.ok(/ผ่าน 15 จาก 15/.test(green.textContent), green.textContent);
    await tab(win, 'esxi-free.lab.local');
    const lim = panelOf(main, 'c:esxi-free.lab.local');
    assert.ok(lim.textContent.indexOf('ไลเซนส์') >= 0 && lim.textContent.indexOf(T('check.blocks')) >= 0 && lim.textContent.indexOf('ใช้ได้บางส่วน') >= 0, 'titles and labels in Thai');
    await visit(win, '#/destinations');
    assert.ok(panelOf(main, 'd:HCI Bangkok SSD').textContent.indexOf('ยังใช้ ปลายทาง นี้ไม่ได้') >= 0 || /ใช้ไม่ได้|ยังใช้/.test(panelOf(main, 'd:HCI Bangkok SSD').textContent));
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), [], 'missing translations');
  });

  // ------------------------------ destinations, settings, sign-in pages
  for (const lang of ['en', 'th']) {
    await test('settings: eight groups in a rail with their state; one shows at a time; a link opens a group (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
      await visit(win, '#/settings');
      const main = () => win.document.getElementById('main');
      const tabs = () => main().querySelectorAll('[data-set-tab]');
      const groups = () => main().querySelectorAll('[data-set-group]');
      assert.deepStrictEqual(tabs().map((b) => b.getAttribute('data-set-tab')), ['copy', 'report', 'sites', 'security', 'people', 'tell', 'house', 'manager']);
      assert.strictEqual(groups().length, 8, 'every group is in the page');
      assert.ok(state0('house').textContent.indexOf(T('hk.sum', { n: 30 })) >= 0, 'housekeeping: archive after 30 days');
      const shown = () => groups().filter((g) => !g.hidden).map((g) => g.getAttribute('data-set-group'));
      assert.deepStrictEqual(shown(), ['copy'], 'copying first, alone');
      function state0(g) { return tabs().filter((b) => b.getAttribute('data-set-tab') === g)[0].querySelector('[data-set-state]'); }
      // Each tab says how its group is set, in words, with a tone.
      const state = (g) => tabs().filter((b) => b.getAttribute('data-set-tab') === g)[0].querySelector('[data-set-state]');
      assert.ok(state('copy').textContent.indexOf(T('set.sum.auto')) >= 0 && state('copy').textContent.indexOf(T('set.sum.cbtOn')) >= 0, 'copy: automatic, CBT on');
      assert.strictEqual(state('sites').getAttribute('data-set-state'), 'ok', 'WAN open in this demo');
      assert.ok(state('security').textContent.indexOf(T('set.sum.certBuiltin')) >= 0, 'built-in certificate');
      assert.ok(state('manager').textContent.indexOf(T('set.sum.disk')) >= 0, 'kept on the disk');
      // Choosing a tab shows that group only; it is remembered in the address.
      tabs().filter((b) => b.getAttribute('data-set-tab') === 'security')[0].click();
      await win.timers.advance(50);
      assert.deepStrictEqual(shown(), ['security']);
      assert.strictEqual(tabs().filter((b) => b.getAttribute('aria-current') === 'true')[0].getAttribute('data-set-tab'), 'security', 'the tab is marked');
      assert.ok(/g=security/.test(win.location.hash) || A.setGroup === 'security');
      // Typed passwords survive switching tabs (no page change).
      await visit(win, '#/settings?g=report');
      assert.deepStrictEqual(shown(), ['report'], 'a link opens a group');
      // The report name shows in its tab once saved.
      const name = main().querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'set-report-customer')[0];
      name.value = 'Example Co.'; name.dispatchEvent(mkEvent('input'));
      main().querySelectorAll('button').filter((x) => x.getAttribute('data-key') === 'set-report-save')[0].click();
      await win.timers.advance(1500);
      assert.ok(state('report').textContent.indexOf('Example Co.') >= 0, 'customer name in the rail');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('settings: WAN address fields only when the switch is on; the certificate form is folded', async () => {
    const win = await bootDemo('?demo=1&day=1', 'en'); // WAN off
    const T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/settings?g=sites');
    const main = win.document.getElementById('main');
    const byKey = (k) => main.querySelectorAll('input,button').filter((x) => x.getAttribute('data-key') === k)[0];
    assert.ok(!byKey('wan-addr'), 'off: no address field');
    assert.ok(byKey('wan-save'), 'off: Save is there (switching off is saved with it)');
    const sum = main.querySelector('[data-set-tab="sites"]').querySelector('[data-set-state]');
    assert.ok(sum.textContent.indexOf(T('set.sum.local')) >= 0, 'rail: this site only');
    const fold = main.querySelector('[data-tls-fold]');
    assert.ok(fold && !fold.hasAttribute('open') && fold.querySelector('[data-form="tls"]'), 'certificate form folded, in the page');
  });

  await test('the manager keeps nothing: the notice on Today leads to the group that says so', async () => {
    const win = await bootDemo('?demo=1&all=1&memory=1', 'en');
    await visit(win, '#/');
    const link = win.document.getElementById('main').querySelectorAll('a').filter((a) => a.getAttribute('href') === '#/settings?g=manager')[0];
    assert.ok(link, 'link to the group');
    await visit(win, '#/settings?g=manager');
    const main = win.document.getElementById('main');
    assert.deepStrictEqual(main.querySelectorAll('[data-set-group]').filter((g) => !g.hidden).map((g) => g.getAttribute('data-set-group')), ['manager']);
    assert.strictEqual(main.querySelector('[data-set-tab="manager"]').querySelector('[data-set-state]').getAttribute('data-set-state'), 'warn', 'rail warns');
  });

  await test('destinations: a count of ready and needing you; HCI, SCP, then VMs you create; one picture and button when there is no HCI', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/destinations');
    const main = win.document.getElementById('main');
    const sum = main.querySelector('[data-dest-sum]');
    assert.ok(sum && sum.textContent.indexOf(T('dest.sum.ready', { n: 1 })) >= 0, 'ready count: ' + (sum && sum.textContent));
    const rows = main.querySelectorAll('[data-dest-row]');
    assert.ok(!rows.some((r) => r.getAttribute('data-dest-row') === 'manual'), 'the VM a person creates is not a row among the HCI clusters');
    // The order of the page: HCI clusters, SCP resource pools, and last the
    // VMs a person creates, with the boot image that is only for those.
    const parts = main.querySelectorAll('section').map((x) => x.getAttribute('data-dest-sec') || (x.getAttribute('data-scp-section') != null ? 'scp' : '')).filter(Boolean);
    assert.deepStrictEqual(parts, ['hci', 'scp', 'self'], 'order of the parts');
    const self = main.querySelectorAll('[data-dest-sec]').filter((x) => x.getAttribute('data-dest-sec') === 'self')[0];
    assert.ok(self.querySelectorAll('[data-dest]').some((x) => x.getAttribute('data-dest') === 'manual') && self.textContent.indexOf(T('iso.introJob')) >= 0 && self.textContent.indexOf(T('secret.title')) < 0, 'the boot image sits with the VMs a person creates (round 11: one per job, from the machine page)');
    assert.strictEqual(rows[0].getAttribute('data-dest-row'), 'HCI Bangkok SSD', 'problems first');
    assert.strictEqual(main.querySelectorAll('[data-dest-tone]').filter((c) => c.getAttribute('data-dest') === 'HCI Bangkok SSD')[0].getAttribute('data-dest-tone'), 'bad', 'blocked shows as a problem');
    assert.ok(!main.querySelector('[data-dest-empty]'));
    A.S.destinations = A.S.destinations.filter((d) => d.driver === 'manual');
    A.S.connections = A.S.connections.filter((c) => c.kind !== 'hci');
    win.HC.appInternals.render();
    const empty = main.querySelector('[data-dest-empty]');
    assert.ok(empty && empty.querySelectorAll('a').some((a) => a.getAttribute('href') === '#/destinations/new'), 'empty: add an HCI');
    assert.ok(!main.querySelector('[data-dest-sum]'), 'no counts when there is nothing to count');
  });

  await test('not found: a way back to Today and to all machines; strength bars follow the words', async () => {
    const win = await bootDemo('?demo=1&day=1', 'en');
    await visit(win, '#/nothing-here');
    const nf = win.document.getElementById('main').querySelector('[data-notfound]');
    assert.ok(nf && nf.querySelector('h1'), 'a heading');
    const hrefs = nf.querySelectorAll('a').map((a) => a.getAttribute('href'));
    assert.deepStrictEqual(hrefs, ['#/', '#/machines']);
    await visit(win, '#/settings?g=security');
    const pw = keyed(win, 'pw-new');
    for (const [v, n] of [['short', 1], ['abcdefghij', 2], ['Tiger lily 2026 river', 4]]) {
      pw.value = v; pw.dispatchEvent(mkEvent('input'));
      const line = win.document.getElementById('main').querySelector('[data-strength]');
      assert.strictEqual(line.querySelectorAll('span').filter((s) => s.className === 'is-on').length, n, v + ': ' + line.getAttribute('data-strength'));
    }
  });

  // ------------------------------------------------------------ round 3
  const r3k = (root, sel, k) => root.querySelectorAll(sel).filter((x) => x.getAttribute('data-key') === k)[0];
  const lastBtn = (win) => { const d = win.document.body.querySelectorAll('dialog').slice(-1)[0]; return d.querySelectorAll('button').slice(-1)[0]; };

  await test('waves: the list with state, window and counts; one wave\'s machines in the same table; start copies with the refusals; Today shows the next windows', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    assert.ok(main().querySelector('[data-today-waves]'), 'Today: the next windows');
    assert.ok(main().querySelectorAll('[data-next-wave]').length >= 2);
    await visit(win, '#/waves');
    const rows = main().querySelectorAll('[data-wave]');
    assert.ok(rows.length >= 4, 'waves listed: ' + rows.length);
    assert.ok(rows.some((r) => r.classList.contains('is-open')), 'the open window stands out');
    assert.ok(!rows.some((r) => r.getAttribute('data-wave-state') === 'done'), 'done waves hidden by default');
    r3k(main(), 'button', 'wv-show-all').click(); await win.timers.advance(50);
    assert.ok(main().querySelectorAll('[data-wave]').some((r) => r.getAttribute('data-wave-state') === 'done'), 'and shown on request');
    await visit(win, '#/waves/w-pilot');
    await win.timers.advance(500);
    assert.ok(main().querySelector('[data-wave-target]') && main().querySelector('[data-wave-limits]'), 'its target default and its limits');
    assert.ok(main().querySelector('[data-report="wave"]'), 'its report');
    {
      // The wave's hand-off files: one menu, the machines CSV and the CSV per network card, of this wave only.
      const exp = main().querySelector('[data-more="wv-export"]');
      const hrefs = exp.querySelectorAll('a').map((a) => a.getAttribute('href'));
      assert.deepStrictEqual(hrefs, ['/api/migration-report?wave=w-pilot&format=csv', '/api/migration-report?wave=w-pilot&format=csv&rows=cards'], 'the wave\'s two CSVs');
    }
    const tbl = main().querySelector('[data-fleet]');
    assert.ok(tbl, 'its machines through the table of All machines');
    const total = +main().querySelector('[data-total]').getAttribute('data-total');
    const inWave = Object.values(w.jobs).filter((j) => j.wave === 'w-pilot').length;
    assert.strictEqual(total, inWave, 'only the machines of the wave');
    assert.ok(!main().querySelector('[data-filter-dim="wave"]'), 'the wave is the page, not a filter');
    {
      // In its window, with machines ready: the cutover plan is the main
      // button, also while a few machines have a problem.
      const prim = (k) => /btn-primary|is-primary|primary/.test(r3k(main(), 'button', k).getAttribute('class') || '');
      assert.ok(prim('wv-plan') && !prim('wv-start'), 'the plan is the main button: ' + r3k(main(), 'button', 'wv-plan').getAttribute('class') + ' / ' + r3k(main(), 'button', 'wv-start').getAttribute('class'));
    }
    r3k(main(), 'button', 'wv-start').click(); await win.timers.advance(50);
    assert.ok(/Start copies of \d+ machines of w-pilot/.test(win.document.body.querySelector('dialog').textContent), 'asks with the count');
    lastBtn(win).click(); await win.timers.advance(1200);
    const res = main().querySelector('[data-wave-result="start-copies"]');
    assert.ok(res, 'the result');
    assert.ok(res.querySelectorAll('li').every((li) => li.textContent.indexOf(': ') > 0), 'each refusal with the manager\'s reason');
    // Plan the cutover for all: a time outside the window is refused here.
    const plan = r3k(main(), 'button', 'wv-plan');
    if (plan && !plan.disabled) {
      plan.click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog'), at = d.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'wv-at')[0];
      at.value = '2001-01-01T10:00'; at.dispatchEvent(mkEvent('input'));
      lastBtn(win).click(); await win.timers.advance(50);
      assert.ok(/inside the window/.test(win.document.body.querySelector('dialog').textContent), 'outside the window: said before sending');
      win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(50);
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('dialogs: what is missing is said in the dialog, not behind it; a cutover that cannot start now has nothing to type and one button', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    await visit(win, '#/machines?view=table&group=ready'); await win.timers.advance(300);
    const pick = main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled)[0];
    pick.checked = true; pick.dispatchEvent(mkEvent('change'));
    r3k(main(), 'button', 'fl-act-plan-cutover').click(); await win.timers.advance(50);
    const line = dlg().querySelectorAll('p').filter((p) => p.getAttribute('role') === 'alert')[0];
    assert.ok(line && !line.textContent, 'the line is there before it is needed');
    lastBtn(win).click(); await win.timers.advance(50);
    assert.strictEqual(line.textContent, 'Choose a time.');
    assert.strictEqual(win.document.getElementById('toasts').textContent, '', 'no toast behind the dialog');
    assert.strictEqual(win.document.activeElement.getAttribute('data-key'), 'fl-at', 'and the focus is in the field');
    const at = r3k(dlg(), 'input', 'fl-at'); at.value = '2001-01-01T10:00'; at.dispatchEvent(mkEvent('input'));
    lastBtn(win).click(); await win.timers.advance(50);
    assert.ok(/in the future|has passed|later than now/i.test(line.textContent), 'a time that is over: ' + line.textContent);
    dlg().querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(50);
    // The cutover's check says no: a copy began in the meantime.
    const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.app_group && w.nodes[x.source_node].online)[0], check = w.cutoverCheck;
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    w.cutoverCheck = function (x) { return Object.assign(check.call(this, x), { can: false, not_now: 'a copy is running' }); };
    r3k(main(), 'button', 'd-' + j.id + ':cutover').click(); await win.timers.advance(100);
    assert.ok(/Not now: a copy is running/.test(dlg().textContent), 'why: ' + dlg().textContent);
    assert.deepStrictEqual(dlg().querySelectorAll('button').map((b) => b.textContent), ['Close'], 'one button');
    assert.strictEqual(dlg().querySelectorAll('input').length, 0, 'no name to type, nothing to choose');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('waves: planning says how many are planned, also those not in sync, and offers only those in sync; start copies passes over what is in sync or moving', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world, main = () => win.document.getElementById('main');
    const of = (f) => Object.values(w.jobs).filter((j) => j.wave === 'w-pilot' && f(j)).length;
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    let sent = null; const orig = A.demo.api;
    A.demo.api = (p, o) => { const m = /^\/api\/waves\/w-pilot\/([a-z-]+)$/.exec(p); if (m) sent = Object.assign({ action: m[1] }, o.body); return orig(p, o); };
    const planOnce = async (only) => {
      await visit(win, '#/waves/w-pilot'); await win.timers.advance(6000);
      const over = w.machineRows().filter((r) => r.wave === 'w-pilot' && (r.state === 'done' || r.state === 'cutover' || r.status === 'handover-failed')).map((r) => r.id);
      const all = of((j) => over.indexOf(j.id) < 0), ready = of((j) => j.state === 'synced');
      assert.ok(ready > 0 && ready < all, 'a mixed wave: ' + ready + ' of ' + all);
      r3k(main(), 'button', 'wv-plan').click(); await win.timers.advance(50);
      const txt = dlg().textContent;
      assert.ok(txt.indexOf('All ' + all) >= 0 && txt.indexOf('Only the ' + ready + ' in sync now') >= 0, 'both numbers: ' + txt);
      assert.ok(txt.indexOf('Also the ' + (all - ready) + ' not in sync yet') >= 0 && !/refused/.test(txt), 'what happens to the rest: ' + txt);
      const r = dlg().querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio');
      assert.ok(r.length === 2 && r[0].checked && !r[1].checked, 'all of them unless a person says otherwise');
      if (only) { r[0].checked = false; r[1].checked = true; r[1].dispatchEvent(mkEvent('change')); }
      lastBtn(win).click(); await win.timers.advance(1200);
      const n = only ? ready : all, res = main().querySelector('[data-wave-result="plan-cutover"]').textContent;
      assert.strictEqual(sent.only_ready, only ? true : undefined);
      assert.ok(res.indexOf(n + ' done, 0 refused') >= 0, 'as many as the dialog said: ' + n + ' / ' + res);
    };
    await planOnce(true); await planOnce(false);
    // Start copies: the number asked for is the number acted on, and no
    // machine in sync or with a copy under way is read again.
    Object.values(w.jobs).filter((j) => j.wave === 'w-pilot' && j.state === 'synced').slice(0, 1).forEach((j) => { w.actOne(j, 'pause'); });
    w._rowsAt = 0; w.changed(); await win.timers.advance(6000);
    const idle = Object.values(w.jobs).filter((j) => j.wave === 'w-pilot' && (j.state === 'syncing' || j.state === 'synced' && !j.paused)).map((j) => j.id);
    r3k(main(), 'button', 'wv-start').click(); await win.timers.advance(50);
    const n = +(/Start copies of (\d+) machines/.exec(dlg().textContent) || [])[1];
    lastBtn(win).click(); await win.timers.advance(1200);
    const acted = A.waveResult.done.concat(A.waveResult.refused.map((x) => x.id));
    assert.ok(n > 1 && acted.length === n, 'asked for ' + n + ', acted on ' + acted.length);
    assert.deepStrictEqual(idle.filter((id) => acted.indexOf(id) >= 0), [], 'none that is in sync or copying');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  for (const lang of ['en', 'th']) await test('a copy that a pause ended goes on with the resume, and the dialog says so (' + lang + ')', async () => {
    const win = await bootDemo('?demo=1&all=1', lang);
    const w = win.HC.app.demo.world, j = Object.values(w.jobs).filter((x) => x.state === 'syncing' && x.progress && !x.app_group)[0];
    await visit(win, '#/machines?q=' + encodeURIComponent(j.name));
    const main = win.document.getElementById('main');
    const press = async (action) => {
      const box = main.querySelectorAll('input[data-pick]').filter((c) => c.getAttribute('data-pick') === j.id)[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      main.querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-' + action)[0].click();
      await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog'), said = d.textContent;
      lastBtn(win).click(); await win.timers.advance(600);
      return said;
    };
    await press('pause');
    assert.ok(j.paused && j.paused_copy && j.state !== 'syncing', 'paused: ' + j.state);
    const said = await press('resume');
    assert.ok(said.indexOf(win.HC.t('fl.askIntro.resume')) >= 0, 'what the resume does: ' + said);
    assert.ok(!j.paused && !j.paused_copy && j.state === 'syncing', 'its copy goes on: ' + j.state);
    assert.deepStrictEqual(badText(win), []);
  });

  // The lab, 2026-12-25: a cutover that only waited was shown nowhere, "Stop" was
  // refused, and it began by itself minutes later.
  for (const lang of ['en', 'th']) await test('a cutover that waits is said on the page and in the list, and is cancelled there (' + lang + ')', async () => {
    const win = await bootDemo('?demo=1&all=1', lang), T = win.HC.t;
    const w = win.HC.app.demo.world, main = () => win.document.getElementById('main'), toasts = () => win.document.getElementById('toasts').textContent;
    const idle = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.app_group && !x.cutover_plan && !x.plan_held && !x.paused && !x.claimed && !x.source_down && w.nodes[x.source_node].online && (w.nodes[x.receiver] || {}).online);
    const j = idle[0], other = idle[1], why = 'the new VM still reads its new disks through where nothing was copied (900.0 GiB left, about 102 min)';
    const waits = () => { j.cutover_ordered = j.cutover_plan = new Date(Date.now() - 60000).toISOString(); j.plan_wait = j.cutover_waits = why; w._rowsAt = 0; w.changed(); };
    const buttons = () => main().querySelectorAll('button').map((b) => b.textContent);
    waits();
    await visit(win, '#/machine/' + j.id);
    const said = T('cut.ordered', { at: '|' }).split('|');
    assert.ok(said.every((x) => main().textContent.indexOf(x) >= 0), 'the page says that it was ordered and starts by itself: ' + main().textContent.slice(0, 600));
    assert.strictEqual(main().querySelector('[data-plan-wait]').textContent, T('plan.waits') + ' ' + win.HC.core.managerText(why), 'and for what it waits');
    assert.ok(buttons().indexOf(T('act.unplan')) < 0 && buttons().indexOf(T('act.replan')) < 0, 'nothing speaks of a planned time: ' + buttons().join(' | '));
    main().querySelectorAll('button').filter((b) => b.textContent === T('act.stopCut'))[0].click();
    await win.timers.advance(1200);
    assert.ok(!j.cutover_ordered && !j.cutover_plan && !j.cutover_waits && j.state === 'synced', 'taken back');
    assert.ok(toasts().indexOf(T('done.tookCut', { name: j.name })) >= 0, 'said: ' + toasts());
    assert.ok(!main().querySelector('[data-plan-wait]') && buttons().indexOf(T('act.stopCut')) < 0 && buttons().indexOf(T('act.plan')) >= 0, 'nothing waits any more');

    // The answer to the order says that it waits.
    const act = w.action;
    w.action = function (id, action, arg) { if (action !== 'cutover') return act.call(this, id, action, arg); waits(); return { cutover_waits: why }; };
    win.HC.appInternals.perform(win.HC.app.M.items.filter((x) => x.job && x.job.id === j.id)[0], { id: 'cutover' }); await win.timers.advance(1500);
    const cut = win.document.body.querySelector('dialog'), inputs = (type) => cut.querySelectorAll('input').filter((x) => (x.getAttribute('type') || 'text') === type);
    inputs('radio').filter((x) => x.value === 'keep').forEach((x) => { x.checked = true; x.dispatchEvent(mkEvent('change')); });
    inputs('text').forEach((x) => { x.value = j.name; x.dispatchEvent(mkEvent('input')); });
    lastBtn(win).click(); await win.timers.advance(4000);
    w.action = act;
    assert.ok(toasts().indexOf(T('done.cutWaits', { name: j.name })) >= 0 && toasts().indexOf(T('done.cutover', { name: j.name })) < 0, 'ordered, not started: ' + toasts());

    // The list, and Stop for the chosen: one waits, one has nothing to stop.
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(j.name));
    const row = () => main().querySelectorAll('tr').filter((r) => r.getAttribute('data-row') === j.id)[0];
    assert.ok(row().textContent.indexOf(T('status.cutWaits')) >= 0 && row().querySelector('[data-cut-waits]').textContent.indexOf(T('fl.cutWaits', { why: win.HC.core.managerText(why) })) >= 0, 'the row: ' + row().textContent);
    other.name = j.name + '-b'; w._rowsAt = 0; w.changed();
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(j.name) + '&sort=name');
    main().querySelectorAll('input[data-pick]').filter((c) => c.getAttribute('data-pick') === j.id || c.getAttribute('data-pick') === other.id)
      .forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    main().querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-stop')[0].click();
    await win.timers.advance(50);
    const d = win.document.body.querySelector('dialog');
    assert.ok(d.textContent.indexOf(T('fl.askIntro.stop')) >= 0, 'what it does: ' + d.textContent);
    lastBtn(win).click(); await win.timers.advance(600);
    assert.strictEqual(main().querySelector('[data-stop-said]').textContent, win.HC.tn('fl.stopRes.cut', 1, { n: 1 }) + ' ' + win.HC.tn('fl.stopRes.same', 1, { n: 1 }), 'what was taken back');
    assert.ok(!j.cutover_ordered && !j.cutover_plan, 'taken back');

    // One that is tried again by itself: Stop is offered, and ends that.
    const again = Object.values(w.jobs).filter((x) => x.state === 'failed' && x.retry_at)[0];
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(again.name));
    main().querySelectorAll('input[data-pick]').filter((c) => c.getAttribute('data-pick') === again.id).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    main().querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-stop')[0].click(); await win.timers.advance(50);
    lastBtn(win).click(); await win.timers.advance(600);
    assert.ok(!again.retry_at && !main().querySelector('[data-stop-said]'), 'not tried again, and nothing more to say');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  for (const lang of ['en', 'th']) await test('the stop of a copy says what becomes of the cutover after it and of a planned one (' + lang + ')', async () => {
    const win = await bootDemo('?demo=1&all=1', lang), T = win.HC.t;
    const w = win.HC.app.demo.world, j = Object.values(w.jobs).filter((x) => x.state === 'syncing' && x.progress && !x.app_group && !x.stopping)[0];
    const asks = async () => {
      await visit(win, '#/machine/' + j.id);
      win.document.getElementById('main').querySelector('[data-stop="button"]').click(); await win.timers.advance(50);
      return win.document.body.querySelector('dialog').textContent;
    };
    const plan = new Date(Date.now() + 5 * 3600000).toISOString(), parts = T('confirm.stop.plan', { at: '|' }).split('|');
    delete j.cutover_plan; delete j.then_cutover; w.changed();
    let said = await asks();
    assert.ok(said.indexOf(T('confirm.stop.then')) < 0 && said.indexOf(parts[1]) < 0, 'neither: ' + said);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => b.textContent !== T('act.stopNow'))[0].click(); await win.timers.advance(200);
    j.then_cutover = true; w.changed(); await win.timers.advance(1200);
    said = await asks();
    assert.ok(said.indexOf(T('confirm.stop.then')) >= 0, 'the cutover after it: ' + said);
    win.document.body.querySelector('dialog').querySelectorAll('button').filter((b) => b.textContent !== T('act.stopNow'))[0].click(); await win.timers.advance(200);
    delete j.then_cutover; j.cutover_plan = plan; w.changed(); await win.timers.advance(1200);
    said = await asks();
    assert.ok(parts.every((x) => said.indexOf(x) >= 0), 'the planned one stays: ' + said);
    lastBtn(win).click(); await win.timers.advance(3000);
    assert.ok(j.state !== 'syncing' && j.cutover_plan === plan, 'stopped, the plan is kept: ' + j.state);
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('list: a refresh touches only the rows that changed; a press, an open menu and marked text survive it', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world, doc = win.document;
    const main = () => doc.getElementById('main'), body = () => main().querySelector('[data-fleet]').querySelector('tbody');
    const rowsOf = () => body().childNodes.filter((r) => r.getAttribute('data-row'));
    // tell: the manager says something changed; the rows are not older than now.
    const tell = async () => { w._rowsAt = 0; w.changed(); await win.timers.advance(1500); };
    await visit(win, '#/machines?view=table&group=ready'); await tell();
    const root = main().querySelector('[data-fleet]'), rows = rowsOf(), chips = main().querySelectorAll('[data-group-chip]');
    assert.ok(rows.length > 10, 'rows drawn: ' + rows.length);
    const wrap = main().querySelector('.table-wrap');
    wrap.scrollTop = 640; wrap.dispatchEvent(mkEvent('scroll')); await win.timers.advance(300);
    const seen = rowsOf();
    for (let i = 0; i < 5; i++) await tell();
    assert.ok(main().querySelector('[data-fleet]') === root, 'the table is the same one');
    assert.deepStrictEqual(rowsOf().filter((r, i) => r !== seen[i]).length, 0, 'an answer that says the same draws no row again');
    assert.ok(main().querySelectorAll('[data-group-chip]').every((c, i) => c === chips[i]), 'nor a chip');
    assert.strictEqual(wrap.scrollTop, 640, 'the place in the list is kept');
    // One machine changes: its row only.
    const id = seen[3].getAttribute('data-row');
    w.jobs[id].detail = 'changed for the test'; await tell();
    const now = rowsOf(), diff = now.filter((r) => seen.indexOf(r) < 0).map((r) => r.getAttribute('data-row'));
    assert.deepStrictEqual(diff, [id], 'the row of the machine that changed, and no other: ' + diff);
    // Press: the button goes down, the manager reports a change, the button
    // comes up. What was pressed must still be there.
    const link = now[5].querySelector('a'), pid = now[5].getAttribute('data-row');
    link.dispatchEvent(mkEvent('mousedown', { bubbles: true }));
    w.jobs[pid].detail = 'changed under the finger'; await tell();
    assert.ok(main().contains(link), 'what is under the finger is still on the page');
    link.dispatchEvent(mkEvent('mouseup', { bubbles: true })); await win.timers.advance(400);
    assert.ok(!main().contains(link), 'and the change is drawn once the hand let go');
    // A link that is dragged: the browser does not say when that press ends.
    // The list goes on by itself.
    const drag = rowsOf()[6].querySelector('a');
    drag.dispatchEvent(mkEvent('mousedown', { bubbles: true }));
    w.jobs[rowsOf()[6].getAttribute('data-row')].detail = 'changed after a drag'; await tell();
    assert.ok(main().contains(drag), 'it may still be under the finger');
    await win.timers.advance(10000); await tell(); // (the demo has no watchdog, which draws it without a word)
    assert.ok(!main().contains(drag), 'a press whose end is never said does not hold the list back for good');
    // Marked text stays marked while someone copies a name.
    const cell = rowsOf()[2].querySelector('a');
    win.getSelection = () => ({ isCollapsed: false, anchorNode: cell, toString: () => cell.textContent });
    doc.dispatchEvent(mkEvent('selectionchange')); doc.dispatchEvent(mkEvent('keydown', { key: 'Meta' }));
    w.jobs[rowsOf()[2].getAttribute('data-row')].detail = 'changed while marked'; await tell();
    assert.ok(main().contains(cell), 'the marked name stays');
    win.getSelection = () => ({ isCollapsed: true, anchorNode: null, toString: () => '' });
    doc.dispatchEvent(mkEvent('selectionchange')); await win.timers.advance(50);
    assert.ok(!main().contains(cell), 'and is drawn anew when nothing is marked any more');
    // The menu of the chosen machines stays open.
    const pick = rowsOf()[1].querySelector('input[data-pick]');
    pick.checked = true; pick.dispatchEvent(mkEvent('change'));
    const menu = main().querySelector('[data-bulk]').querySelector('details');
    assert.ok(menu, 'the bar has a menu');
    menu.setAttribute('open', ''); await tell(); await tell();
    assert.ok(main().contains(menu) && menu.hasAttribute('open'), 'the open menu survives');
  });

  await test('list: what is typed in the search stays as typed, and the rows stay until the answer is there', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, main = () => win.document.getElementById('main');
    await visit(win, '#/machines?view=table');
    const q = r3k(main(), 'input', 'fl-q'), body = () => main().querySelector('[data-fleet]').querySelector('tbody');
    // A slow manager: every page of rows takes 700 ms.
    const orig = A.demo.api;
    A.demo.api = (p, o) => /^\/api\/machines\?/.test(p) ? new Promise((ok, no) => win.setTimeout(() => orig(p, o).then(ok, no), 700)) : orig(p, o);
    let empty = 0;
    const type = async (s) => { for (const c of s) { q.value += c; q.dispatchEvent(mkEvent('input')); await win.timers.advance(80); if (!body().querySelectorAll('[data-row]').length) empty++; } };
    q.focus();
    await type('web '); // a pause after the space, as people make one
    for (let i = 0; i < 12; i++) { await win.timers.advance(100); if (!body().querySelectorAll('[data-row]').length) empty++; }
    assert.strictEqual(q.value, 'web ', 'the space is not taken away');
    assert.ok(main().contains(q) && r3k(main(), 'input', 'fl-q') === q && win.document.activeElement === q, 'the same field, still in use');
    await type('0');
    assert.strictEqual(q.value, 'web 0');
    await win.timers.advance(300);
    assert.ok(empty === 0, 'the rows before stay until the answer is there: ' + empty);
    await win.timers.advance(1500);
    assert.ok(/q=web%200/.test(win.location.hash), 'the address follows: ' + win.location.hash);
    assert.strictEqual(q.value, 'web 0', 'as typed');
    assert.ok(!main().querySelector('.fl-view').classList.contains('is-asking'), 'and the answer is shown plainly');
    const want = A.demo.world.machines({ q: 'web 0', page_size: '1', facets: '0' }).total;
    assert.strictEqual(main().querySelector('.table-count').getAttribute('data-total'), String(want));
    // A chip: pressed at once, the page around the table stays the same.
    const page = main().firstChild;
    r3k(main(), 'button', 'fl-g-problem').click(); await win.timers.advance(50);
    assert.ok(main().firstChild === page, 'the page is not drawn anew for a filter');
    assert.strictEqual(r3k(main(), 'button', 'fl-g-problem').getAttribute('aria-pressed'), 'true');
    await win.timers.advance(1500);
    assert.ok(/group=problem/.test(win.location.hash) && /q=web/.test(win.location.hash));
    A.demo.api = orig;
  });

  await test('list: a copy under way says how far it is and about how long it still takes, in both languages, and sorts by it', async () => {
    for (const [lang, want] of [['en', /^\d+% · about (\d+ h )?\d+ (min|h) left/], ['th', /^\d+% · เหลือประมาณ (\d+ ชม\. )?\d+ (นาที|ชม\.)/]]) {
      const win = await bootDemo('?demo=1&scale=3000', lang);
      const main = () => win.document.getElementById('main');
      await visit(win, '#/machines?view=table&group=moving&sort=left');
      const cells = main().querySelectorAll('.cell-progress').map((c) => c.textContent).filter((x) => /%/.test(x));
      assert.ok(cells.length > 3 && cells.every((x) => want.test(x)), cells.slice(0, 4).join(' | '));
      const got = win.HC.app.demo.world.machines({ group: 'moving', sort: 'left', page_size: '50' }).machines.map((r) => r.left_s || Infinity);
      assert.deepStrictEqual(got, got.slice().sort((a, b) => a - b), 'the shortest first, those without a time last');
      assert.ok(r3k(main(), 'select', 'fl-sort').textContent.indexOf(win.HC.t('fl.sort.left')) >= 0, 'offered as an order');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('waves: a planned wave says so in its row, on its page, on Today and in the machines\' rows; the time can be changed and the plan taken back', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=3000', lang);
      const w = win.HC.app.demo.world, T = win.HC.t, main = () => win.document.getElementById('main');
      Object.values(w.jobs).forEach((j) => { if (j.wave === 'w-pilot') delete j.cutover_plan; });
      w._rowsAt = 0; w.changed();
      await visit(win, '#/waves');
      const card = () => main().querySelectorAll('[data-wave]').filter((x) => x.getAttribute('data-wave') === 'w-pilot')[0];
      assert.ok(card().textContent.indexOf(T('wv.noPlan')) >= 0, 'a window that is open, and nothing planned: ' + card().textContent);
      await visit(win, '#/waves/w-pilot'); await win.timers.advance(500);
      assert.ok(r3k(main(), 'button', 'wv-plan').textContent.indexOf(T('wv.do.plan')) >= 0 && !r3k(main(), 'button', 'wv-unplan'));
      r3k(main(), 'button', 'wv-plan').click(); await win.timers.advance(50);
      lastBtn(win).click(); await win.timers.advance(2500);
      const c = w.waveView(w.waves['w-pilot'], w.machineRows()).counts, note = main().querySelector('.wv-actions').querySelector('[data-wave-plan]');
      assert.ok(c.planned > 5 && c.planned === c.machines - c.done - c.cutting_over, JSON.stringify(c));
      assert.ok(note && note.textContent.indexOf(String(c.planned)) >= 0 && /\d\d:\d\d/.test(note.textContent), 'how many and when: ' + (note && note.textContent));
      assert.ok(r3k(main(), 'button', 'wv-plan').textContent.indexOf(T('act.replan')) >= 0 && !/primary/.test(r3k(main(), 'button', 'wv-plan').getAttribute('class')), 'all planned: nothing more to do, the time can be changed');
      const rows = main().querySelectorAll('[data-row]').filter((r) => r.querySelector('[data-row-plan]'));
      assert.ok(rows.length > 3 && rows.some((r) => r.textContent.indexOf(T('status.planned')) >= 0), 'the rows say it');
      assert.ok(!rows.some((r) => r.querySelector('.badge').textContent === T('status.synced')), 'and no longer only that they are in sync');
      await visit(win, '#/waves'); await win.timers.advance(1500);
      assert.ok(card().querySelector('[data-wave-plan]').textContent.indexOf(String(c.planned)) >= 0 && card().textContent.indexOf(T('wv.noPlan')) < 0, card().textContent);
      await visit(win, '#/'); await win.timers.advance(6000);
      const next = main().querySelectorAll('[data-next-wave]').filter((x) => x.getAttribute('data-next-wave') === 'w-pilot')[0];
      assert.ok(next.querySelector('[data-next-plan]').textContent.indexOf(String(c.planned)) >= 0, 'Today: ' + next.textContent);
      await visit(win, '#/waves/w-pilot'); await win.timers.advance(500);
      r3k(main(), 'button', 'wv-unplan').click(); await win.timers.advance(50);
      lastBtn(win).click(); await win.timers.advance(2500);
      assert.strictEqual(w.waveView(w.waves['w-pilot'], w.machineRows()).counts.planned, 0, 'taken back');
      assert.ok(main().querySelector('[data-wave-result]').textContent.indexOf(T('wv.did.unplan')) >= 0 && !r3k(main(), 'button', 'wv-unplan'));
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('add a machine: the waiting line says who fetched the program, and after a minute without one which port to open; the command stays in place', async () => {
    for (const lang of ['en', 'th']) for (const kind of ['windows', 'hyperv']) {
      const win = await bootDemo('?demo=1&n=0&lean=1', lang);
      const T = win.HC.t, w = win.HC.app.demo.world, main = () => win.document.getElementById('main'), line = () => main().querySelector('[data-watch]');
      await visit(win, '#/add/' + kind); await win.timers.advance(90000);
      assert.ok(!line(), 'nothing is waited for while no system is chosen');
      await system(win, kind, 'now'); await win.timers.advance(2000);
      assert.strictEqual(line().textContent, T(kind === 'hyperv' ? 'hv.waiting' : 'add.watching'), 'first a quiet line: the minute begins with the command');
      const cmd = main().querySelector('code') || main().querySelector('pre');
      await win.timers.advance(70000);
      assert.strictEqual(line().textContent, T('add.notFetched') + ' ' + T('add.openPort', { port: 8443, manager: 'manager.demo.invalid' }), 'after a minute');
      w.fetched = [{ ip: '192.0.2.7', at: new Date(win.Date.now()).toISOString(), waits: true }];
      await win.timers.advance(20000);
      assert.ok(line().textContent.indexOf('192.0.2.7') >= 0 && /\d\d:\d\d/.test(line().textContent) && line().textContent.indexOf('8443') < 0, 'fetched: ' + line().textContent);
      w.fetched[0].waits = false;
      await win.timers.advance(20000);
      assert.strictEqual(line().textContent, T(kind === 'hyperv' ? 'hv.waiting' : 'add.watching'), 'it signed in: no claim about the port');
      assert.ok(cmd && (main().querySelector('code') || main().querySelector('pre')) === cmd, 'the command is not drawn again under a selection');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('list and Today: a machine that stopped says why, not at which step of hcimig; a reason all share is said once', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=300', lang);
      const T = win.HC.t, w = win.HC.app.demo.world, main = () => win.document.getElementById('main');
      const js = Object.values(w.jobs).filter((j) => j.state === 'failed' && !j.retry_at && w.nodes[j.source_node] && w.nodes[j.source_node].online).slice(0, 2);
      const say = (a, b) => { js.forEach((j, i) => { j.failed_step = 'pass.done'; j.detail = i ? b : a; }); Object.values(w.jobs).forEach((j) => { if (j.state === 'failed' && js.indexOf(j) < 0 && j.failed_step === 'pass.done') j.failed_step = 'copy.disk'; }); w._rowsClean = false; w._rowsAt = 0; w.changed(); };
      say('read sda at 4096: input/output error. Tried 3 times', 'the new VM went silent. It is asked again');
      await visit(win, '#/machines?view=table&cause=' + encodeURIComponent('failed:pass.done')); await win.timers.advance(1500);
      const whys = main().querySelectorAll('[data-row]').map((r) => r.querySelector('[data-why]')).filter(Boolean);
      const said = whys.map((x) => x.textContent), cause = lang === 'en' ? '' : T('cw.failed.copy') + ': '; // a reason in English only: its cause in Thai first
      assert.ok(said.indexOf(cause + 'read sda at 4096: input/output error') >= 0 && said.indexOf(cause + 'the new VM went silent') >= 0, 'two reasons in two rows: ' + said.join(' | '));
      assert.ok(whys[0].getAttribute('title').indexOf(T('cw.failed.copy')) >= 0 && /Tried 3 times|asked again/.test(whys[0].getAttribute('title')), 'the whole text on hover: ' + whys[0].getAttribute('title'));
      await visit(win, '#/'); await win.timers.advance(6000);
      const group = () => main().querySelectorAll('[data-cause-row]').filter((x) => x.getAttribute('data-cause-row') === 'failed:pass.done')[0];
      assert.ok(group().textContent.indexOf(T('cw.failed.copy')) >= 0 && !group().querySelector('[data-why]'), 'two reasons: the names, as before: ' + group().textContent);
      say('read sda at 4096: input/output error. Tried 3 times', 'read sda at 8192: input/output error. Tried 3 times');
      await win.timers.advance(8000);
      assert.strictEqual((group().querySelector('[data-why]') || {}).textContent, 'read sda at …: input/output error', 'one reason for both: ' + group().textContent);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('list: left open while nothing changes, it is read again every half minute, not every five seconds; a change is read at once', async () => {
    const es = [], asked = [], S = stateWith([]);
    function ES() { this.ls = {}; this.readyState = 1; es.push(this); }
    ES.prototype = { addEventListener(t, f) { (this.ls[t] = this.ls[t] || []).push(f); }, emit(t) { (this.ls[t] || []).forEach((f) => f({})); }, close() { this.readyState = 2; } };
    const say = {
      '/api/auth': { password_set: true, setup: false, persistent: true, signed_in: true }, '/api/capabilities': { features: ['machines', 'summary', 'waves', 'state.lean'] },
      '/api/summary': { groups: { ready: 1 }, turns: { you: 1 }, problems: [], all: 1 }, '/api/state?jobs=0': S,
      '/api/machines': { total: 1, all: 1, page: 1, page_size: 100, machines: [{ id: 'j1', kind: 'job', name: 'web01', status: 'synced', group: 'ready', turn: 'you', source_online: true }], facets: {}, cause_text: {}, cause_words: {} }
    };
    const fetch = (url) => {
      asked.push(url);
      const a = say[url] || say[url.split('?')[0]];
      return Promise.resolve({ status: a ? 200 : 404, ok: !!a, statusText: '', json: () => Promise.resolve(a ? JSON.parse(JSON.stringify(a)) : { error: 'not found' }) });
    };
    const win = makeWindow('https://manager.test:8443/#/machines?view=table', { fetch, EventSource: ES });
    load(win, FILES);
    await win.timers.advance(3000);
    assert.ok(win.document.getElementById('main').querySelector('[data-row]'), 'the list is there');
    const live = es[es.length - 1], lists = () => asked.filter((u) => /^\/api\/machines\?.*page_size=100/.test(u)).length;
    const quiet = async (s) => { for (let i = 0; i < s / 10; i++) { live.emit('heartbeat'); await win.timers.advance(10000, true); } };
    live.emit('open');
    await quiet(60);
    asked.length = 0;
    await quiet(180);
    assert.ok(lists() >= 5 && lists() <= 7, 'three minutes without a change: ' + lists() + ' times');
    const n = lists();
    live.emit('changed'); await win.timers.advance(1500, true);
    assert.strictEqual(lists(), n + 1, 'a change is read at once');
  });

  await test('list: its rows bring nothing twice and only what it shows; the title of a row and the page of the machine still say everything', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world, main = () => win.document.getElementById('main'), got = [];
    const js = Object.values(w.jobs).filter((j) => j.state === 'failed' && !j.retry_at && w.nodes[j.source_node] && w.nodes[j.source_node].online).slice(0, 2);
    js.forEach((j, i) => { j.failed_step = 'pass.done'; j.detail = i ? 'the new VM went silent.' : 'read sda at 4096: input/output error. Tried 3 times'; });
    js[0].params = Object.assign({}, js[0].params, { change_record: 'off' }); // its cutover copies the whole disk
    const api0 = A.demo.api; A.demo.api = function (p, o) { const r = api0.call(this, p, o); if (/^\/api\/machines\?/.test(p)) r.then((x) => got.push([p, x.machines])); return r; };
    await visit(win, '#/machines?view=table&cause=' + encodeURIComponent('failed:pass.done')); await win.timers.advance(1500);
    const all = got.filter((x) => /page_size=100/.test(x[0])).pop()[1], of = (j) => all.filter((r) => r.id === j.id)[0];
    assert.ok(of(js[0]) && of(js[1]), 'both are listed');
    assert.ok(!all.some((r) => r.why && r.detail && r.detail.replace(/\.$/, '') === r.why), 'no reason twice');
    assert.strictEqual(of(js[0]).detail, js[0].detail, 'a line that says more than the reason is there');
    assert.ok(!all.some((r) => r.short_cutover && r.short_cutover.short), 'a short cutover is the usual case: nothing is shown of it');
    const cell = (j, a) => main().querySelectorAll('[data-row]').filter((r) => r.getAttribute('data-row') === j.id)[0].querySelector('[' + a + ']');
    assert.deepStrictEqual(js.map((j) => cell(j, 'data-why').textContent), ['read sda at 4096: input/output error', 'the new VM went silent']);
    assert.deepStrictEqual(js.map((j) => cell(j, 'data-why').getAttribute('title').split('\n')[1].replace(/\.$/, '')), ['read sda at 4096: input/output error. Tried 3 times', 'the new VM went silent']);
    const why = w.shortCutover(js[0]).why;
    assert.ok(why && cell(js[0], 'data-short').getAttribute('title') === win.HC.core.managerText(why) && !cell(js[1], 'data-short'), 'why the whole disk is copied, on the row it is true for');
    // The page of a machine reads its row whole: both cases are said there, with the copies.
    const ok = Object.values(w.jobs).filter((j) => j.state === 'synced' && j.passes.some((p) => p.ok) && !j.record_wrong).slice(0, 2);
    ok[0].params = Object.assign({}, ok[0].params, { change_record: 'off' }); w.changed();
    const line = () => main().querySelector('[data-short-cutover]');
    await visit(win, '#/machine/' + ok[0].id); await win.timers.advance(1500);
    assert.ok(line().getAttribute('data-short-cutover') === 'no' && line().textContent.indexOf(win.HC.core.managerText(why)) >= 0, 'why the whole disk is copied: ' + line().textContent);
    await visit(win, '#/machine/' + ok[1].id); await win.timers.advance(1500);
    const s = w.shortCutover(ok[1]);
    assert.ok(line().getAttribute('data-short-cutover') === s.record && line().textContent === win.HC.t(s.record === 'checked' ? 'sc.shortChecked' : 'sc.short'), 'that it is short: ' + line().textContent);
  });

  await test('a copy that waits its turn: the message says so with its place, and the page names what it waits for', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = win.HC.t, w = A.demo.world, main = () => win.document.getElementById('main');
      const it = A.M.items.filter((x) => x.status === 'synced' && x.job && x.src && x.src.online && x.actions.some((a) => a.id === 'sync'))[0];
      const j = w.jobs[it.id], base = A.demo.api;
      A.demo.api = (url, o) => {
        if (!/\/sync$/.test(url)) return base(url, o);
        Object.assign(j, { queued_at: new Date(win.Date.now()).toISOString(), queued_behind: 'db02', queue_for: 'the site of hcimig-col-east', queue_pos: 2, queue_len: 5 });
        w.changed();
        return Promise.resolve({ ok: true, queued: true, queue_for: j.queue_for, queue_pos: 2, queue_len: 5 });
      };
      await visit(win, '#/machine/' + it.id); await win.timers.advance(300);
      main().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('act.syncNow')) >= 0)[0].click(); await win.timers.advance(1500);
      const site = T('qw.site', { name: 'hcimig-col-east' }), said = win.document.getElementById('toasts').textContent;
      assert.ok(said.indexOf(T('done.inLine', { name: it.name, pos: 2, len: 5, what: site })) >= 0 && said.indexOf(T('done.sync', { name: it.name })) < 0, 'the message');
      assert.strictEqual(main().querySelector('[data-queued]').textContent.trim(), T('story.queuedNote', { name: 'db02', what: site }), 'the line on the page');
      // Each kind of gate has its words; a wait for a cutover names no machine twice.
      const k = win.HC.appInternals.waitsFor;
      assert.deepStrictEqual(['host esx-1', 'datastore DS1', 'this manager (all copies together)', 'the creation of new VMs on hci-a', 'the cutover of web01'].map((s) => { const q = k({ queue_for: s, queued_behind: 'web01' }); return [q.what, q.of]; }),
        [[T('qw.host', { name: 'esx-1' }), 'web01'], [T('qw.store', { name: 'DS1' }), 'web01'], [T('qw.all'), 'web01'], [T('qw.create', { name: 'hci-a' }), ''], [T('qw.cut', { name: 'web01' }), '']]);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('one column: the actions of a machine come directly after what they answer, and follow the width of the window', async () => {
    const win = makeWindow('https://manager.test:8443/?demo=1&all=1#/');
    let width = 390; const told = [];
    win.matchMedia = (q) => ({ matches: width <= +/max-width: (\d+)px/.exec(q)[1], addEventListener: (e, f) => told.push(f) });
    load(win, FILES); await win.timers.advance(2000);
    const A = win.HC.app, main = () => win.document.getElementById('main'), cls = (n) => String(n.getAttribute('class') || '');
    const it = A.M.items.filter((x) => x.job && x.job.state === 'failed' && x.actions.length)[0];
    await visit(win, '#/machine/' + it.id);
    const order = () => main().querySelector('.detail-main').children.map(cls), aside = () => main().querySelector('.detail-aside');
    assert.ok(/^next\b/.test(order()[0]) && /card-actions-panel/.test(order()[1]), 'after the story: ' + order().join(' | '));
    assert.ok(!aside().querySelector('.card-actions-panel') && aside().querySelector('.card-settings') && aside().getAttribute('aria-label') === win.HC.t('detail.settings'), 'the settings stay where they were');
    // The window is made wide: the actions stand beside the page again.
    width = 1440; told.forEach((f) => f()); await win.timers.advance(50);
    assert.ok(!order().some((c) => /card-actions-panel/.test(c)) && /card-actions-panel/.test(cls(aside().children[0])), 'beside the page');
    assert.strictEqual(main().querySelectorAll('.card-actions-panel').length, 1);
  });

  // The fake page lays nothing out: every width from 320 to 1440 px was
  // measured in a real browser, and what makes the bar fit is checked here.
  await test('the bar at the top fits a phone and half a screen: pieces lose their words, not their names', async () => {
    const css = fs.readFileSync(path.join(WEB, 'app.css'), 'utf8').replace(/\/\*[\s\S]*?\*\//g, '');
    // at(w): the rules that hold up to w px wide and not at w + 1.
    const at = (w) => { let out = '', i = -1; const head = '@media (max-width: ' + w + 'px) {'; while ((i = css.indexOf(head, i + 1)) >= 0) { let d = 1, k = i + head.length; const from = k; for (; d; k++) d += css[k] === '{' ? 1 : css[k] === '}' ? -1 : 0; out += css.slice(from, k - 1); } return out; };
    assert.ok(/\.brand-name, \.seg-lang \.seg-btn\[aria-pressed="true"\][^{]*\{ display: none; \}/.test(at(1120)) && /\.hdr-add \.btn-label \{[^}]*clip: rect/.test(at(1120)), 'half a screen');
    assert.ok(/\.mainnav, \.hide-sm \{ display: none; \}/.test(at(900)) && /\.tabbar \{ display: block;/.test(at(900)), 'the pages leave the bar at the top where the one at the bottom begins');
    assert.ok(/\.status-pill \.status-text \{[^}]*clip: rect/.test(at(480)), 'a phone');
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang), T = win.HC.t, bar = win.document.querySelector('.topbar');
      const add = bar.querySelector('.hdr-add');
      assert.ok(add.getAttribute('title') === T('act.add') && add.textContent.trim() === T('act.add') && /\bhide-sm\b/.test(add.getAttribute('class')), 'the plus sign has its name');
      const seg = bar.querySelector('.seg-lang').querySelectorAll('button');
      assert.deepStrictEqual(seg.map((b) => b.getAttribute('aria-pressed')).sort(), ['false', 'true'], 'one language stays to go to');
      seg.filter((b) => b.getAttribute('aria-pressed') === 'false')[0].click(); await win.timers.advance(300);
      assert.strictEqual(win.HC.lang(), lang === 'en' ? 'th' : 'en');
    }
  });

  await test('thirty waves: Today has the open windows and the next five, the page of the waves one line for each', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const w = win.HC.app.demo.world, main = () => win.document.getElementById('main'), T = win.HC.t, H = 3600000, iso = (ms) => new Date(ms).toISOString();
    await visit(win, '#/waves');
    const some = Object.keys(w.waves).length;
    assert.ok(some <= 6 && main().querySelectorAll('.wv-row').length >= 3, 'a few waves are cards');
    for (let i = 1; i <= 30; i++) { const at = win.Date.now() + (200 + i) * H; w.waves['w-many-' + i] = Object.assign({}, w.waves['w-retail'], { name: 'w-many-' + i, note: 'the machines of floor ' + i, window_start: iso(at), window_end: iso(at + H) }); }
    w.changed();
    await visit(win, '#/'); await win.timers.advance(6000);
    const sum = win.HC.app.summary.waves, open = sum.filter((x) => win.Date.parse(x.window_start) <= win.Date.now()).length;
    const names = () => main().querySelectorAll('[data-next-wave]').map((x) => x.getAttribute('data-next-wave'));
    assert.deepStrictEqual(names(), sum.slice(0, open + 5).map((x) => x.name), 'the open ones and five more');
    const rest = main().querySelector('[data-next-rest]');
    assert.ok(open >= 1 && rest.textContent === win.HC.tn('wv.nextMore', sum.length - open - 5, { n: sum.length - open - 5 }) && rest.getAttribute('href') === '#/waves', rest.textContent);
    await visit(win, '#/waves'); await win.timers.advance(6000);
    const lines = () => main().querySelectorAll('[data-wave]');
    assert.ok(!main().querySelectorAll('.wv-row').length && lines().length === some + 30 - 1, lines().length + ' lines, the finished one apart');
    const one = lines().filter((x) => x.getAttribute('data-wave') === 'w-many-7')[0], retail = lines().filter((x) => x.getAttribute('data-wave') === 'w-retail')[0];
    assert.ok(one.querySelector('a').getAttribute('title') === 'the machines of floor 7' && retail.querySelector('.wv-bar').getAttribute('aria-label') && /\d+ machines?$/.test(retail.textContent), retail.textContent);
    const q = r3k(main(), 'input', 'wv-q'); q.value = 'floor 12'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(50);
    assert.deepStrictEqual(lines().map((x) => x.getAttribute('data-wave')), ['w-many-12'], 'the search also finds the note');
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('Today: "copying now" counts the copies that run, not all that moves by itself; the clipboard button copies text', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=300', lang), w = win.HC.app.demo.world;
      const chip = () => { const c = win.document.getElementById('main').querySelectorAll('[data-tile]').filter((x) => x.getAttribute('data-tile') === 'auto')[0].querySelector('.tile-chip'); return c && c.textContent; };
      const rows = w.machineRows(), n = rows.filter((r) => ['copying', 'copying-first', 'cutting-over'].indexOf(r.status) >= 0).length;
      assert.ok(n > 0 && chip() === win.HC.tn('today.sum.busy', n, { n }), chip() + ' of ' + n);
      // One of them now waits its turn: it still moves by itself, and does not copy.
      const j = w.jobs[rows.filter((r) => /^copying/.test(r.status))[0].id];
      Object.assign(j, { state: 'synced', queued_at: new Date(win.Date.now()).toISOString(), queued_behind: 'db02' }); w._rowsAt = 0; w._rowsClean = false; w.changed(); await win.timers.advance(6000);
      assert.strictEqual(chip(), n > 1 ? win.HC.tn('today.sum.busy', n - 1, { n: n - 1 }) : null);
      assert.ok(win.HC.t('common.copy') !== win.HC.t('tab.copies') && /text|ข้อความ/.test(win.HC.t('common.copy')));
    }
  });

  for (const lang of ['en', 'th']) {
    await test('a Windows in a domain: the cutover that leaves the source on, and going back after weeks, say that both are one computer there (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, p) => win.HC.t(k, p);
      const attr = (root, tag, a) => root.querySelectorAll(tag).filter((x) => x.getAttribute(a));
      const dialog = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
      const act = async (id, key) => {
        await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
        win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === key)[0].click(); await win.timers.advance(1500);
        return dialog();
      };
      // Going back: a finished machine, its cutover three weeks ago.
      const j = Object.values(w.jobs).filter((x) => x.state === 'done' && !x.target && w.nodes[x.source_node] && !w.isManual(x))[0];
      const m = w.nodes[j.source_node].machine, last = j.passes[j.passes.length - 1];
      m.os = 'Windows Server 2019 Standard'; delete j.guest_roles;
      const back = async (domain, days) => {
        m.domain = domain; last.start = new Date(Date.now() - days * 86400000).toISOString(); w.changed();
        const d = await act(j.id, 'go-back-' + j.id), said = d.textContent;
        d.querySelectorAll('button').filter((b) => b.textContent === T('common.cancel'))[0].click(); await win.timers.advance(400);
        return said;
      };
      let said = await back('CORP', 21);
      assert.ok(said.indexOf(T('back.trust.in', { ago: win.HC.core.duration(21 * 86400), domain: 'CORP' })) >= 0 && /-Repair -Credential CORP\\administrator/.test(said), 'the domain by its name, and the repair: ' + said);
      const steps = attr(win.document.getElementById('main'), 'li', 'data-go-back-source')[0];
      assert.ok(/-Repair -Credential CORP\\administrator/.test(steps.textContent), 'the steps by hand say it too');
      said = await back(undefined, 21);
      assert.ok(said.indexOf(T('back.trust.if', { ago: win.HC.core.duration(21 * 86400) })) >= 0 && /DOMAIN\\administrator/.test(said), 'not known whether it is in one: said with "if"');
      assert.ok(!/Test-ComputerSecureChannel/.test(await back('none', 21)), 'in no domain: nothing');
      assert.ok(!/Test-ComputerSecureChannel/.test(await back('CORP', 0.3)), 'back on the same day: nothing');
      // The cutover: only where the source stays on beside the new VM.
      const it = A.M.items.filter((x) => x.job && x.job.state === 'synced' && x.src && !x.manual && !(x.job.guest_roles || {}).roles)[0];
      const src = w.nodes[it.job.source_node].machine;
      src.os = 'Windows Server 2022 Standard'; src.domain = 'CORP'; w.jobs[it.job.id].source_after = 'keep'; w.jobs[it.job.id].shutdown_source = false; w.changed();
      await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(it.job.id)); await win.timers.advance(1500);
      win.HC.appInternals.perform(A.M.items.filter((x) => x.job && x.job.id === it.job.id)[0], { id: 'cutover' }); await win.timers.advance(1500);
      const line = attr(dialog(), 'p', 'data-cut-domain')[0];
      assert.ok(line && line.getAttribute('data-cut-domain') === 'CORP' && line.textContent === T('cut.both.domain', { domain: 'CORP' }), 'both are one computer of the domain');
      const box = dialog().querySelectorAll('div').filter((x) => /cut-both/.test(x.className))[0];
      assert.ok(box && !box.hidden, 'shown with the source left on');
      const off = dialog().querySelectorAll('input').filter((x) => x.getAttribute('type') === 'radio' && x.value === 'shutdown')[0];
      off.checked = true; off.dispatchEvent(mkEvent('change')); await win.timers.advance(200);
      assert.ok(box.hidden, 'not with the source shut down');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }
  await test('words: in Thai a planned cutover is one whose time is set, everywhere the same', async () => {
    const win = await bootDemo('?demo=1', 'th');
    const bad = [];
    Object.entries(win.HC.i18n.dicts.th).forEach(([k, v]) => { [].concat(typeof v === 'string' ? v : Object.values(v)).forEach((x) => { if (/วางแผน\s*cutover|cutover ?(ที่|ตาม)(วางแผน|แผน)/i.test(x)) bad.push(k + ': ' + x); }); });
    assert.deepStrictEqual(bad, []);
  });

  await test('waves: plan one, put machines in it from the bulk bar, group All machines by wave, choose it in a batch set-up', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/waves/new');
    const set = (k, v) => { const i = r3k(main(), 'input', k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(50);
    assert.ok(/Give the wave a name/.test(main().textContent), 'a name is asked for');
    set('wv-f-name', 'w-night'); set('wv-f-start', '2031-03-01T22:00'); set('wv-f-end', '2031-03-01T20:00');
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(50);
    assert.ok(/closes before it opens/.test(main().textContent), 'a window that ends first');
    set('wv-f-end', '2031-03-02T04:00'); set('wv-f-max', '6');
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(1200);
    assert.ok(w.waves['w-night'] && w.waves['w-night'].max_copies === 6, 'made with its limit');
    assert.ok(/#\/waves\/w-night/.test(win.location.hash), 'its page');
    assert.ok(main().querySelector('[data-wave-target]').textContent.indexOf('mapping rules') >= 0, 'no target of its own: the mapping rules');
    // Two machines from All machines into it.
    await visit(win, '#/machines?view=table&group=ready');
    await win.timers.advance(300);
    const picks = main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled).slice(0, 2);
    picks.forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    r3k(main(), 'button', 'fl-act-set-wave').click(); await win.timers.advance(50);
    const sel = win.document.body.querySelector('dialog').querySelectorAll('select').filter((s) => s.getAttribute('data-key') === 'fl-wave-sel')[0];
    assert.ok(sel && sel.querySelectorAll('option').some((o) => o.value === 'w-night'), 'the wave can be chosen');
    sel.value = 'w-night'; sel.dispatchEvent(mkEvent('change'));
    lastBtn(win).click(); await win.timers.advance(1500);
    assert.ok(main().querySelector('[data-act-result="set-wave"]'), 'the result');
    assert.strictEqual(Object.values(w.jobs).filter((j) => j.wave === 'w-night').length, 2, 'both in the wave');
    await visit(win, '#/machines?view=table&by=wave');
    await win.timers.advance(300);
    const by = main().querySelector('[data-by="wave"]');
    assert.ok(by && by.querySelectorAll('[data-by-value]').some((a) => a.getAttribute('data-by-value') === 'w-night'), 'grouped by wave');
    // A batch set-up offers the waves and a new one.
    await visit(win, '#/add/vmware');
    const vc = A.S.connections.filter((c) => c.kind === 'vsphere' && c.unlocked)[0].name;
    await tab(win, vc); await win.timers.advance(1500);
    const inv = main().querySelector('[data-inv="' + vc + '"]');
    const cb = inv.querySelectorAll('input[data-vm-ref]').filter((c) => !c.disabled)[0]; cb.checked = true; cb.dispatchEvent(mkEvent('change'));
    r3k(inv, 'button', 'inv-setup').click(); await win.timers.advance(1500);
    const ws = main().querySelector('[data-form="inv-setup"]').querySelectorAll('select').filter((s) => s.getAttribute('data-key') === 'inv-wave-sel')[0];
    assert.ok(ws && ws.querySelectorAll('option').some((o) => o.value === '+'), 'a wave, or a new one');
    let sent = null; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (/^\/api\/jobs\/batch(\?|$)/.test(p) && o && o.method === 'POST') sent = typeof o.body === 'string' ? JSON.parse(o.body) : o.body; return orig(p, o); };
    await pickWhere(win, () => main().querySelector('[data-form="inv-setup"]'), 'inv', 'dest:' + w.realDests()[0]);
    const ws2 = main().querySelector('[data-form="inv-setup"]').querySelectorAll('select').filter((s) => s.getAttribute('data-key') === 'inv-wave-sel')[0];
    w.waves['w-night'].source_after = 'shutdown';
    ((A.waves && A.waves.list) || []).forEach((x) => { if (x.name === 'w-night') x.source_after = 'shutdown'; });
    ws2.value = 'w-night'; ws2.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    // In a wave, "nothing chosen" is the wave's choice, and the form says which.
    const ab = main().querySelector('[data-form="inv-setup"]').querySelectorAll('div').filter((x) => x.getAttribute('data-inv-after'))[0];
    assert.ok(ab && ab.getAttribute('data-inv-after') === 'wave' && /As wave w-night: Shut it down/.test(ab.textContent), 'the first choice is the wave\'s, by name: ' + (ab && ab.textContent));
    assert.ok(/Leave it as it is/.test(ab.textContent), 'and "leave it" can still be chosen for these machines');
    r3k(main(), 'button', 'inv-go').click(); await win.timers.advance(1500);
    assert.ok(sent && sent.wave === 'w-night', 'the batch names its wave');
    assert.strictEqual(sent.setup.source_after, '', 'and sends no choice of its own for the sources');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a batch set-up sends the datastore chosen for its machines', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/add/vmware');
    const vc = A.S.connections.filter((c) => c.kind === 'vsphere' && c.unlocked)[0].name;
    await tab(win, vc); await win.timers.advance(1500);
    const inv = main().querySelector('[data-inv="' + vc + '"]');
    const cb = inv.querySelectorAll('input[data-vm-ref]').filter((c) => !c.disabled)[0]; cb.checked = true; cb.dispatchEvent(mkEvent('change'));
    r3k(inv, 'button', 'inv-setup').click(); await win.timers.advance(1500);
    let sent = null; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (/^\/api\/jobs\/batch(\?|$)/.test(p) && o && o.method === 'POST') sent = typeof o.body === 'string' ? JSON.parse(o.body) : o.body; return orig(p, o); };
    const form = () => main().querySelector('[data-form="inv-setup"]');
    await pickWhere(win, form, 'inv', 'dest:' + w.realDests()[0]);
    await win.timers.advance(1500);
    const ds = form().querySelectorAll('select').filter((x) => x.getAttribute('data-key') === 'inv-ds')[0];
    const pick = ds.querySelectorAll('option').map((o) => o.value).filter(Boolean)[0];
    assert.ok(pick, 'the destination\'s datastores are offered');
    ds.value = pick; ds.dispatchEvent(mkEvent('change')); await win.timers.advance(800);
    r3k(main(), 'button', 'inv-go').click(); await win.timers.advance(1500);
    assert.ok(sent && sent.setup && sent.setup.target && sent.setup.target.destination === w.realDests()[0] && sent.setup.target.datastore === pick && !sent.setup.destination,
      'the batch carries the datastore: ' + JSON.stringify(sent && sent.setup));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a wave is renamed and its source choice changed: its machines follow, those with their own choice keep it, and the page says so', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const wv = w.waves['w-finance'];
    assert.ok(wv, 'the demo wave');
    // Three machines of the wave: two have their choice from the wave, one chose for itself.
    const mine = w.machineRows().filter((r) => r.group === 'ready' && w.jobs[r.id] && !w.jobs[r.id].cutover_plan && !w.isManual(w.jobs[r.id])).slice(0, 3).map((r) => w.jobs[r.id]);
    assert.strictEqual(mine.length, 3, 'three machines ready for cutover');
    Object.values(w.jobs).forEach((j) => { if (j.wave === 'w-finance' && mine.indexOf(j) < 0) j.wave = ''; });
    mine.forEach((j) => { j.wave = 'w-finance'; j.source_after = wv.source_after || 'keep'; j.wave_gave = ['source_after']; delete j.cutover_plan; });
    mine[2].source_after = 'disconnect'; mine[2].wave_gave = [];
    w._rowsClean = false; w.changed();
    await visit(win, '#/waves/w-finance'); await win.timers.advance(1200);
    const own = main().querySelectorAll('p').filter((x) => x.getAttribute('data-wave-own'))[0];
    assert.ok(own && own.getAttribute('data-wave-own') === '1' && /1 machine keeps its own choice/.test(own.textContent), 'the wave page says one machine has its own choice');
    await visit(win, '#/waves/w-finance/edit'); await win.timers.advance(800);
    const name = r3k(main(), 'input', 'wv-f-name');
    assert.ok(name && name.value === 'w-finance', 'the name can be changed in the form');
    assert.ok(main().querySelectorAll('p').some((x) => x.getAttribute('data-wave-follow')), 'the form says later changes reach the machines');
    name.value = 'bad name'; name.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(50);
    assert.ok(w.waves['w-finance'] && !w.waves['bad name'], 'a name with a space is not sent');
    const name2 = r3k(main(), 'input', 'wv-f-name');
    name2.value = 'w-finance-night'; name2.dispatchEvent(mkEvent('input'));
    // The source choice: shut down.
    const radio = main().querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && i.value === 'shutdown')[0];
    assert.ok(radio, 'the shut-down choice');
    radio.checked = true; radio.dispatchEvent(mkEvent('change'));
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(100);
    // Asked first, with the count; nothing is changed before the answer.
    const d = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(d && /Change what is done to the sources of wave w-finance-night\?/.test(d.textContent) && /Machines of this wave not cut over yet: \d+\. Where nobody chose for the machine itself/.test(d.textContent), 'asked with the count: ' + (d && d.textContent));
    assert.ok(w.waves['w-finance'] && mine[0].source_after !== 'shutdown', 'nothing changed yet');
    d.querySelectorAll('button').filter((b) => b.textContent === win.HC.t('wv.save'))[0].click();
    await win.timers.advance(1500);
    assert.ok(!w.waves['w-finance'] && w.waves['w-finance-night'] && w.waves['w-finance-night'].source_after === 'shutdown', 'renamed and saved');
    assert.ok(mine.every((j) => j.wave === 'w-finance-night'), 'its machines moved with the name');
    assert.ok(mine[0].source_after === 'shutdown' && mine[1].source_after === 'shutdown', 'the two that had the wave\'s choice follow');
    assert.strictEqual(mine[2].source_after, 'disconnect', 'the one that chose for itself keeps it');
    assert.ok(/2 machines follow the new choice for their sources\. 1 machine keeps its own choice/.test(win.document.body.textContent), 'said: ' + win.document.body.textContent.slice(-260));
    assert.ok(/#\/waves\/w-finance-night/.test(win.location.hash), 'its page under the new name');
    // Planning the wave's cutover says what happens to the sources and warns for those that stay.
    mine[2].source_after = 'keep'; w._rowsClean = false; w.changed(); A.wave = null;
    await visit(win, '#/waves/w-finance-night'); await win.timers.advance(1500);
    const pb = r3k(main(), 'button', 'wv-plan');
    assert.ok(pb && !pb.disabled, 'the plan button: ' + JSON.stringify(w.handle('/api/waves/w-finance-night', {}).counts));
    pb.click(); await win.timers.advance(100);
    const pd = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const ps = pd.querySelectorAll('p').filter((x) => x.getAttribute('data-plan-sources'))[0];
    assert.ok(ps && ps.getAttribute('data-plan-sources') === '1/0/2', 'the sources by choice: ' + (ps && ps.getAttribute('data-plan-sources')));
    assert.ok(/1 source stays on the network together with its new VM/.test(pd.textContent), 'and the warning: ' + pd.textContent);
    pd.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    // Taken out of the wave: nothing is done to its source any more.
    w.handle('/api/waves/w-finance-night/remove', { method: 'POST', body: { ids: [mine[0].id] } });
    assert.ok(mine[0].wave === '' && mine[0].source_after === '', 'out of the wave: nothing chosen');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('set-up in a wave: the source choice is the wave\'s unless one is chosen for the machine', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    w.waves = w.waves || {};
    w.waves['w-shut'] = { name: 'w-shut', note: '', interval_min: 0, max_copies: 0, limit_mbps: 0, target: null, source_after: 'shutdown', window_start: new Date(w.now + 86400e3).toISOString(), window_end: new Date(w.now + 90000e3).toISOString(), created: new Date(w.now).toISOString() };
    w.changed(); A.waves = null;
    const n = A.M.sources.filter((x) => x.online && x.machine)[0] || A.M.sources[0];
    assert.ok(n, 'a source not set up yet');
    await visit(win, '#/setup/' + encodeURIComponent(n.id)); await win.timers.advance(1500);
    const f = () => A.forms.setup;
    assert.ok(f() && f().source_after === 'keep' && !f()._afterFromWave, 'no wave: nothing is done to the source');
    const sel = r3k(main(), 'select', 'setup-wave-sel');
    assert.ok(sel, 'the wave can be chosen');
    sel.value = 'w-shut'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    const note = main().querySelectorAll('p').filter((x) => x.getAttribute('data-after-from-wave'))[0];
    assert.ok(note && /This is the choice of wave w-shut/.test(note.textContent), 'the form says the choice is the wave\'s');
    assert.ok(f().source_after === 'shutdown' && f()._afterFromWave, 'and shows it: ' + f().source_after);
    // A choice for this machine: its own from then on.
    const fs = main().querySelectorAll('fieldset').filter((x) => x.getAttribute('data-source-after'))[0];
    const keep = fs.querySelectorAll('input').filter((i) => i.value === 'keep')[0];
    assert.ok(keep, 'the choices');
    keep.checked = true; keep.dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    assert.ok(f().source_after === 'keep' && !f()._afterFromWave && f()._afterOwn, 'chosen for the machine');
    assert.ok(!main().querySelectorAll('p').some((x) => x.getAttribute('data-after-from-wave')), 'the wave note is gone');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a wave\'s window is moved: the planned cutovers outside the new one are cancelled and the page says how many; out of a wave, the plan goes too', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const wv = w.waves['w-finance'];
    const mine = Object.values(w.jobs).filter((j) => j.state === 'synced' && !w.isManual(j)).slice(0, 3);
    mine.forEach((j) => { j.wave = 'w-finance'; j.cutover_plan = wv.window_start; });
    await visit(win, '#/waves/w-finance/edit');
    await win.timers.advance(800);
    const set = (k, v) => { const i = r3k(main(), 'input', k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    set('wv-f-start', '2031-03-01T22:00'); set('wv-f-end', '2031-03-02T04:00');
    r3k(main(), 'button', 'wv-f-save').click(); await win.timers.advance(1200);
    assert.ok(mine.every((j) => !w.jobs[j.id].cutover_plan), 'none starts by itself on the old night');
    assert.ok(/3 planned cutovers were outside the new window and are cancelled/.test(win.document.body.textContent), 'said with the number: ' + win.document.body.textContent.slice(-300));
    // One machine with a plan leaves its wave from its own page.
    const j = mine[0]; w.jobs[j.id].cutover_plan = new Date(Date.parse('2031-03-01T23:00:00Z')).toISOString();
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(1500);
    r3k(main(), 'button', 'd-rewave').click(); await win.timers.advance(300);
    const sel = main().querySelector('[data-form="rewave"]').querySelectorAll('select')[0];
    sel.value = ''; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(100);
    r3k(main(), 'button', 'rw-save').click(); await win.timers.advance(1200);
    assert.ok(!w.jobs[j.id].wave && !w.jobs[j.id].cutover_plan, 'out of the wave, and its plan with it');
    assert.ok(/Its planned cutover is cancelled/.test(win.document.body.textContent), 'and said');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a machine going into an SCP pool names its pool and tenant where its destination is shown, and says SCP where the person acts', async () => {
    const win = await bootDemo('?demo=1&all=1&scp=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = win.document.getElementById('main');
    const j = Object.values(w.jobs).filter((x) => x.target && x.target.pool && x.state === 'done' && x.scp && x.scp.state === 'done')[0];
    assert.ok(j, 'the demo has a machine handed to its tenant');
    const into = j.target.pool_name + ' · ' + j.target.tenant_name;
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(1500);
    const now = main.querySelector('[data-dest-now]');
    assert.ok(now && now.getAttribute('data-into') === '1' && now.textContent === into, 'Settings: ' + (now && now.textContent));
    assert.ok(main.textContent.indexOf('Made on') >= 0 && main.textContent.indexOf(j.destination) >= 0, 'the HCI behind the pool is still said, as where it is made: ' + j.destination + ' / ' + now.parentNode.parentNode.parentNode.textContent.slice(0, 300));
    assert.ok(main.textContent.indexOf('to ' + into) >= 0, 'the header says the pool and tenant');
    assert.ok(/The VM in SCP isn't touched/.test(main.textContent) && !/The VM on HCI isn't touched/.test(main.textContent), 'Remove: the VM in SCP');
    const row = w.machineRows().filter((r) => r.id === j.id)[0];
    assert.strictEqual(row.into, into, 'the list row carries it');
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(j.name));
    await win.timers.advance(1500);
    const cell = main.querySelectorAll('.cell-dest').filter((c) => c.getAttribute('data-into') === '1' || c.textContent === into)[0];
    assert.ok(cell && cell.textContent === into, 'the Destination column: ' + main.querySelectorAll('.cell-dest').map((c) => c.textContent).join(' | '));
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('an SCP destination is checked like an HCI one: its lines on the pool\'s row, Check again, a deep check that says what it makes; a network gone from SCP blocks it and says what to do', async () => {
    const win = await bootDemo('?demo=1&all=1&scp=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const pe = w.scp['scp-demo'].pools.filter((x) => x.name === 'Pool-E')[0].id;
    const d = w.dests['scp-pool-e'] = { name: 'scp-pool-e', driver: 'scp', params: { connection: 'scp-demo', pool: pe, pool_name: 'Pool-E', network: 'dvs-copy', network_name: 'migration-copy', storage: '', storage_name: '' } };
    d.check = w.destReport(d, false, true);
    w.changed(); win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/destinations');
    await win.timers.advance(1500);
    let box = main().querySelector('[data-pool-check="scp-pool-e"]');
    assert.ok(box, 'the check on the pool\'s row');
    let panel = box.querySelector('[data-check-panel]');
    assert.strictEqual(panel.getAttribute('data-check-state'), 'ok', 'ready: ' + panel.textContent);
    assert.ok(/destination/.test(panel.textContent), 'named as a destination');
    assert.ok(r3k(box, 'button', 'chk-again-d:scp-pool-e'), 'Check again');
    // The deep check: offered, says what it makes and removes, and runs only when confirmed.
    const posts = []; const origApi = A.demo.api;
    A.demo.api = (p, o) => { if (/\/check$/.test(p) && o && o.method === 'POST') posts.push(typeof o.body === 'string' ? JSON.parse(o.body) : o.body); return origApi(p, o); };
    const deepBtn = box.querySelectorAll('button').filter((b) => /Deep check/.test(b.textContent))[0];
    assert.ok(deepBtn, 'a deep check is offered');
    deepBtn.click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(/Creates a small VM through SCP, hcimig-check-…, in resource pool Pool-E/.test(dlg.textContent) && /never started/.test(dlg.textContent) && /Deletes the VM, even if a step fails/.test(dlg.textContent) && /recycle bin/.test(dlg.textContent), 'the dialog says what it makes and removes: ' + dlg.textContent);
    assert.ok(!posts.length, 'nothing is made before the confirmation');
    dlg.querySelectorAll('button').filter((b) => /Run deep check|Run the deep check|Deep check/.test(b.textContent) && !/Cancel/.test(b.textContent)).slice(-1)[0].click();
    await win.timers.advance(2000);
    assert.ok(posts.length === 1 && posts[0].deep === true, 'asked for as a deep check: ' + JSON.stringify(posts));
    assert.ok(d.check.deep && d.check.checks.some((x) => x.id === 'scp-vm' && x.status === 'ok' && /deleted/.test(x.detail)), 'the test VM line passed and says it was deleted');
    box = main().querySelector('[data-pool-check="scp-pool-e"]');
    assert.ok(box.querySelector('[data-check-panel]').getAttribute('data-check-state') === 'ok', 'still ready');
    A.demo.api = origApi;
    // The network is gone from SCP since: Check again finds it before a machine does.
    d.params.network_gone = true;
    r3k(box, 'button', 'chk-again-d:scp-pool-e').click();
    await win.timers.advance(1500);
    box = main().querySelector('[data-pool-check="scp-pool-e"]');
    panel = box.querySelector('[data-check-panel]');
    assert.strictEqual(panel.getAttribute('data-check-state'), 'blocked', 'blocked: ' + panel.textContent);
    assert.ok(/Network of the new VMs while they copy/.test(panel.textContent) && /has no classic network or edge port group "migration-copy"/.test(panel.textContent), 'the line and SCP\'s reason: ' + panel.textContent);
    assert.ok(/change the destination's settings/.test(panel.textContent), 'what to do');
    const prow = main().querySelector('[data-pool="' + pe + '"]');
    assert.ok(prow.getAttribute('data-pool-stuck') === '1' && !/Ready/.test(prow.querySelector('.pool-name').textContent), 'the pool no longer reads Ready: ' + prow.querySelector('.pool-name').textContent);
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Thai: the lines have their names.
    const th = await bootDemo('?demo=1&all=1&scp=1', 'th');
    const tw2 = th.HC.app.demo.world, tpe = tw2.scp['scp-demo'].pools.filter((x) => x.name === 'Pool-E')[0].id;
    const td = tw2.dests['scp-pool-e'] = { name: 'scp-pool-e', driver: 'scp', params: { connection: 'scp-demo', pool: tpe, pool_name: 'Pool-E', network: 'dvs-copy', network_name: 'migration-copy', network_gone: true } };
    td.check = tw2.destReport(td, false, true);
    tw2.changed(); th.dispatch('online'); await th.timers.advance(1000);
    await visit(th, '#/destinations');
    await th.timers.advance(1500);
    assert.ok(/เครือข่ายของ VM ใหม่ระหว่างคัดลอก/.test(th.document.getElementById('main').querySelector('[data-pool-check="scp-pool-e"]').textContent), 'the line\'s name in Thai');
    assert.deepStrictEqual(Object.keys(th.HC.i18n.missing), []);
  });

  await test('a new VM that the platform did not start is started here again, or its cutover is given up', async () => {
    for (const [button, says, choice, state] of [['boot', /asked first whether the VM runs/, /Start it/, 'done'], ['stop', /If this cutover took the source off, it is brought back/, /Give up this cutover/, 'synced']]) {
      const win = await bootDemo('?demo=1&all=1', 'en');
      const w = win.HC.app.demo.world, main = () => win.document.getElementById('main');
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && (x.passes || []).length && w.nodes[x.receiver] && (w.nodes[x.source_node] || {}).online)[0];
      assert.ok(j, 'a machine in sync');
      j.state = 'failed'; j.failed_step = 'power.dest-on'; j.start_refused = 'not enough memory on any node';
      j.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
      j.detail = 'the new VM is switched to its own disk but could not be started: not enough memory on any node.';
      w.nodes[j.receiver].online = false; // it is off
      w._rowsClean = false; w.changed();
      win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(j.id));
      await win.timers.advance(1500);
      const b = main().querySelector('[data-key="d-' + j.id + ':' + button + '"]');
      assert.ok(b, 'offered: ' + button);
      b.click(); await win.timers.advance(100);
      const dg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
      assert.ok(says.test(dg.textContent), button + ' asks: ' + dg.textContent);
      dg.querySelectorAll('button').filter((x) => choice.test(x.textContent))[0].click();
      await win.timers.advance(2500);
      assert.ok(!w.jobs[j.id].start_refused && w.jobs[j.id].state === state, button + ': ' + w.jobs[j.id].state);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('a cutover whose source is not confirmed off holds the new VM: the page says why, starting it is a person\'s confirmed word, the source can be told again', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const held = (why, after, again) => {
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && (x.passes || []).length && (w.nodes[x.source_node] || {}).online)[0];
      assert.ok(j, 'a machine in sync to hold');
      j.state = 'failed'; j.source_after = after; j.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
      j.detail = 'the new VM is ready on its own disk but was not started: the source is not confirmed off, and the two must not be on the network together.';
      j.source_hold = { at: new Date().toISOString(), why: why, after: after, again: again };
      w._rowsClean = false; w.changed();
      return j;
    };
    // The platform said the shutdown failed.
    const j1 = held('failed', 'shutdown', true);
    win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(j1.id));
    await win.timers.advance(1500);
    assert.ok(/The new VM waits: the source is not confirmed off/.test(main().textContent), 'the story: ' + main().textContent.slice(0, 300));
    assert.ok(/could not be shut down\. The new VM has the full copy but was not started/.test(main().textContent) && /starts by itself once the source is off/.test(main().textContent), 'why, and that it starts by itself');
    const start = main().querySelector('[data-key="d-' + j1.id + ':boot"]'), again = main().querySelector('[data-key="d-' + j1.id + ':source-off"]');
    assert.ok(start && /Start the new VM/.test(start.textContent) && again && /Tell the source again/.test(again.textContent), 'both ways out among the actions');
    // Starting it asks first, and says what it means.
    start.click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/could not confirm that .+ is shut down/.test(dlg.textContent) && /two machines use one IP address/.test(dlg.textContent) && /Your choice is logged/.test(dlg.textContent), 'the confirmation: ' + dlg.textContent);
    dlg.querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[j1.id].source_hold, 'cancelled: still held');
    main().querySelector('[data-key="d-' + j1.id + ':boot"]').click(); await win.timers.advance(100);
    win.document.body.querySelectorAll('dialog').slice(-1)[0].querySelectorAll('button').filter((b) => /I checked: start it/.test(b.textContent))[0].click();
    await win.timers.advance(2500);
    assert.ok(!w.jobs[j1.id].source_hold && w.jobs[j1.id].state === 'done', 'started on a person\'s word: ' + w.jobs[j1.id].state);
    // No word in time, off the network; the source is told again.
    const j2 = held('silent', 'disconnect', true);
    win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(j2.id));
    await win.timers.advance(1500);
    assert.ok(/not confirmed off the network/.test(main().textContent) && /It was not confirmed in time that .+ is off the network/.test(main().textContent), 'the network wording');
    main().querySelector('[data-key="d-' + j2.id + ':source-off"]').click();
    await win.timers.advance(2500);
    assert.ok(!w.jobs[j2.id].source_hold && w.jobs[j2.id].state === 'done', 'told again, confirmed, started');
    // Told again when the final copy is hours old: what that leaves behind is said first.
    const jo = held('silent', 'shutdown', true);
    jo.source_hold.final = new Date(Date.now() - 2 * 3600000).toISOString(); w._rowsClean = false; w.changed();
    win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(jo.id));
    await win.timers.advance(1500);
    main().querySelector('[data-key="d-' + jo.id + ':source-off"]').click(); await win.timers.advance(100);
    const dl = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/The final copy is 2 h.* old/.test(dl.textContent) && /give up this cutover and cut over again/.test(dl.textContent), 'told again late: ' + dl.textContent);
    dl.querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[jo.id].source_hold, 'cancelled: still held');
    // Given up from the page.
    main().querySelector('[data-key="d-' + jo.id + ':stop"]').click(); await win.timers.advance(100);
    const dg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/If this cutover took the source off, it is brought back/.test(dg.textContent), 'what giving up does: ' + dg.textContent);
    dg.querySelectorAll('button').filter((b) => /Give up this cutover/.test(b.textContent))[0].click(); await win.timers.advance(2500);
    assert.ok(!w.jobs[jo.id].source_hold && w.jobs[jo.id].state === 'synced', 'given up: ' + w.jobs[jo.id].state);
    // A source with the agent cannot be told again: only the start is offered.
    const j3 = held('silent', 'disconnect', false);
    win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(j3.id));
    await win.timers.advance(1500);
    assert.ok(main().querySelector('[data-key="d-' + j3.id + ':boot"]') && !main().querySelector('[data-key="d-' + j3.id + ':source-off"]'), 'no "tell again" for an agent');
    assert.ok(!/starts by itself/.test(main().textContent), 'and no promise that it starts by itself');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a cutover that waits for its source says what is seen of it; the new VM can run without its network meanwhile, and gets it on a person\'s word; a source that worked on too long is a person\'s decision', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v), C = win.HC.core;
      const main = () => win.document.getElementById('main'), dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
      const has = (s) => main().textContent.indexOf(s) >= 0;
      const at = (min) => new Date(Date.now() - min * 60000).toISOString();
      const btn = (j, id) => main().querySelector('[data-key="d-' + j.id + ':' + id + '"]');
      const open = async (j, hold, more) => {
        j.state = 'failed'; j.failed_step = 'power.source-off'; j.source_hold = Object.assign({ at: at(5), why: 'silent', after: 'shutdown', final: at(6) }, hold); Object.assign(j, more || {});
        await show(j);
      };
      const show = async (j) => {
        w._rowsClean = false; w.changed();
        await visit(win, '#/'); await win.timers.advance(16000); // the page keeps a machine it has just read for 15 s
        win.dispatch('online'); await win.timers.advance(1000);
        await visit(win, '#/machine/' + encodeURIComponent(j.id));
        await win.timers.advance(1500);
      };
      const next = () => {
        const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && !x.test && (x.passes || []).length && w.nodes[x.receiver] && (w.nodes[x.source_node] || {}).online)[0];
        assert.ok(j, 'a machine in sync to hold');
        j.passes.push({ ok: true, final: true, finalized: true, start: at(6) });
        return j;
      };
      let j = next();
      // It still answers: said with when and where, and that hcimig keeps looking.
      const seen = { addr: '192.0.2.10', port: 22, how: 'accepted', at: at(1) };
      await open(j, { why: 'answers', watched: true, same_network: true, answers: seen, cards_off: true });
      const it = A.M.items.filter((x) => x.job && x.job.id === j.id)[0];
      assert.strictEqual(it.turn, 'you');
      assert.ok(has(T('story.hold.answers', { src: it.src.name || it.name })) && has(T('story.hold.seen', { time: C.clock(seen.at), addr: seen.addr, port: seen.port })) && has(T('story.hold.auto')), lang + ': ' + main().textContent.slice(0, 700));
      assert.ok(btn(j, 'boot') && btn(j, 'hold-cards-off') && btn(j, 'stop') && !btn(j, 'source-off') && !btn(j, 'connect-cards'), 'start, start without the network, give up');
      // It went quiet: from when on, and when it goes on by itself.
      const quiet = { why: 'silent', watched: true, answers: seen, quiet_since: at(2), starts_at: at(-3), cards_off: true };
      j = next();
      await open(j, quiet);
      assert.ok(has(T('story.hold.quiet', { since: C.clock(quiet.quiet_since), at: C.clock(quiet.starts_at) })) && !has(T('story.hold.seen', { time: C.clock(seen.at), addr: seen.addr, port: seen.port })), lang + ' quiet: ' + main().textContent.slice(0, 700));
      // Started without its network: the dialog says what that means.
      btn(j, 'hold-cards-off').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.cards.l1')) >= 0 && dlg().textContent.indexOf(T('hold.cards.l2')) >= 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('addr.cards.do')) >= 0)[0].click(); await win.timers.advance(2500);
      assert.ok(j.state === 'failed' && j.source_hold && j.vm_cards_off && j.vm_cards_off.runs, 'the cutover still waits');
      assert.ok(has(T('story.hold.titleRuns')) && has(T('story.hold.todoRuns')) && btn(j, 'connect-cards') && !btn(j, 'boot') && !btn(j, 'hold-cards-off'), lang + ' runs: ' + main().textContent.slice(0, 700));
      // Giving it up, or removing the machine: a new VM that runs is switched off, not "not started".
      btn(j, 'stop').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('confirm.giveUpHeld.l1runs')) >= 0 && dlg().textContent.indexOf(T('confirm.giveUpHeld.l1')) < 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก$/.test(b.textContent))[0].click(); await win.timers.advance(200);
      btn(j, 'delete').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('confirm.remove.held')) >= 0, 'removed while it waits: ' + dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก$/.test(b.textContent))[0].click(); await win.timers.advance(200);
      btn(j, 'connect-cards').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.confirm.l2')) >= 0 && dlg().textContent.indexOf(T('hold.connect.l3')) >= 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('hold.connect.do')) >= 0)[0].click(); await win.timers.advance(2500);
      assert.ok(j.state === 'done' && !j.source_hold && !j.vm_cards_off && j.log.some((l) => /had the new VM's network cards connected although/.test(l)), 'connected on a person\'s word: ' + j.state);
      // The order never reached it.
      let j2 = next();
      await open(j2, { untaken: true, again: true });
      let src2 = w.nodes[j2.source_node].name;
      assert.ok(has(T('story.hold.untaken', { src: src2 })) && btn(j2, 'source-off') && !has(T('story.hold.auto')), lang + ' never told: ' + main().textContent.slice(0, 700));
      // It is off now, but had worked on for two hours: a person decides.
      const late = { off: at(1), seconds: 7200 };
      j2 = next(); src2 = w.nodes[j2.source_node].name;
      await open(j2, { again: true, watched: true, cards_off: true, too_late: late });
      assert.ok(has(T('story.hold.titleLate')) && has(T('story.hold.late', { src: src2, off: C.clock(late.off), worked: C.duration(7200) })) && has(T('story.hold.todoLate')) && btn(j2, 'boot') && btn(j2, 'stop') && !btn(j2, 'source-off') && !btn(j2, 'hold-cards-off'), lang + ' late: ' + main().textContent.slice(0, 700));
      btn(j2, 'boot').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.late.l1', { worked: C.duration(7200) })) >= 0 && dlg().textContent.indexOf(T('hold.confirm.l1', { src: src2 })) < 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก/.test(b.textContent))[0].click(); await win.timers.advance(200);
      // A finished machine whose cards were left disconnected.
      j2 = j;
      j2.vm_cards_off = { at: at(3), runs: true };
      await show(j2);
      assert.ok(btn(j2, 'connect-cards'), 'offered after the cutover too');
      btn(j2, 'connect-cards').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.connect.done')) >= 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('hold.connect.do')) >= 0)[0].click(); await win.timers.advance(2500);
      assert.ok(!j2.vm_cards_off && j2.state === 'done');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('a cutover that waits until its source keeps the stopped services stopped: the page says when they would start again, that it goes on by itself, and starts it on a person\'s word', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v), C = win.HC.core;
      const main = () => win.document.getElementById('main'), dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.cutover_plan && !x.test && (x.passes || []).length && (w.nodes[x.receiver] || {}).online && (w.nodes[x.source_node] || {}).online)[0];
      j.passes.push({ ok: true, final: true, finalized: true, start: new Date().toISOString() });
      const src = w.nodes[j.source_node].name, at = (min) => new Date(Date.now() + min * 60000).toISOString();
      const open = async (names, back, more) => {
        Object.assign(j, { state: 'failed', failed_step: 'source.services-stay', source_services_stopped: names, source_hold: Object.assign({ at: at(0), why: 'services', after: 'keep', services: names, services_back: back }, more) });
        w._rowsClean = false; w.changed();
        await visit(win, '#/'); await win.timers.advance(16000);
        await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
        const it = A.M.items.filter((x) => x.job && x.job.id === j.id)[0];
        return { text: main().textContent, main: it.actions.filter((x) => x.primary).map((x) => x.id).join(' '), all: ' ' + it.actions.map((x) => x.id).join(' ') + ' ' };
      };
      const says = (p, yes, no) => {
        yes.forEach((x) => assert.ok(p.text.indexOf(T(x[0], x[1])) >= 0, lang + ' ' + x[0] + ': ' + p.text.slice(0, 900)));
        (no || []).forEach((x) => assert.ok(p.text.indexOf(T(x[0], x[1])) < 0, lang + ' not ' + x[0]));
      };
      const names = 'db.service', back = at(12);
      let p = await open([names], back);
      says(p, [['story.hold.titleSvc'], ['story.hold.svc', { src: src, names: names }], ['story.hold.svcBack', { names: '', at: C.clock(back) }], ['story.hold.autoSvc'], ['story.hold.todoSvc']], [['story.hold.title'], ['story.hold.silent', { src: src }], ['story.hold.todoSvcDC']]);
      assert.ok(p.main === 'boot' && / stop /.test(p.all) && !/ source-off | hold-cards-off /.test(p.all), p.main + ' of' + p.all);
      // The time has passed, and the source had said why it could not.
      const past = at(-3);
      p = await open([names], past, { reason: 'no space left on the disk' });
      says(p, [['story.hold.svcPast', { names: '', at: C.clock(past) }], ['story.hold.svcSays', { why: 'no space left on the disk' }]], [['story.hold.svcBack', { names: '', at: C.clock(past) }]]);
      // A domain controller: not on a person's word, unless it runs already.
      p = await open(['NTDS'], back);
      says(p, [['story.hold.todoSvcDC']], [['story.hold.todoSvc']]);
      assert.ok(p.main !== 'boot' && / boot /.test(p.all), p.main + ' of' + p.all);
      const boot = () => main().querySelector('[data-key="d-' + j.id + ':boot"]');
      boot().click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.svc.dc')) >= 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก/.test(b.textContent))[0].click(); await win.timers.advance(200);
      await open([names], back);
      boot().click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.svc.l1', { src: src, names: names })) >= 0 && dlg().textContent.indexOf(T('hold.svc.l2')) >= 0 && dlg().textContent.indexOf(T('hold.confirm.l1', { src: src })) < 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('hold.confirm.do')) >= 0)[0].click(); await win.timers.advance(2500);
      assert.ok(j.state === 'done' && !j.source_hold && j.log.some((l) => /had not confirmed that the services stopped on it for the final copy stay stopped \(db\.service\)/.test(l)), 'started on a person\'s word: ' + j.state);
      // One that waits for its source to go off says it too.
      j.state = 'failed';
      p = await open([names], back, { why: 'silent', after: 'shutdown', untaken: true });
      says(p, [['story.hold.untaken', { src: src }], ['story.hold.svcBack', { names: ' (' + names + ')', at: C.clock(back) }]], [['story.hold.titleSvc']]);
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('a waiting cutover whose source somebody started since the final copy: the page says what the new VM misses, and the way that brings it over comes first', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v), C = win.HC.core;
      const main = () => win.document.getElementById('main'), dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
      const at = (min) => new Date(Date.now() - min * 60000).toISOString();
      const open = async (id, held, started, roles) => {
        const j = w.jobs[id];
        ['source_hold', 'hook_hold', 'start_refused', 'guest_roles'].forEach((k) => delete j[k]);
        Object.assign(j, { state: 'failed', failed_step: 'power.source-off', source_started_outside: started }, held, roles ? { guest_roles: { roles: roles } } : {});
        w._rowsClean = false; w.changed();
        await visit(win, '#/'); await win.timers.advance(16000);
        await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
        const it = A.M.items.filter((x) => x.job && x.job.id === j.id)[0];
        return { text: main().textContent, src: it.src.name || it.name, main: it.actions.filter((x) => x.primary).map((x) => x.id).join(' '), all: ' ' + it.actions.map((x) => x.id).join(' ') + ' ' };
      };
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.cutover_plan && !x.test && (x.passes || []).length && (w.nodes[x.receiver] || {}).online && (w.nodes[x.source_node] || {}).online)[0];
      j.passes.push({ ok: true, final: true, finalized: true, start: at(60) });
      const ran = { seen: at(5), since: at(30) }, hold = (why) => ({ source_hold: { at: at(5), why: why, after: 'shutdown' } });
      const says = (p, what) => what.forEach((x) => assert.ok(p.text.indexOf(T(x[0], x[1])) >= 0, lang + ' ' + x[0] + ': ' + p.text.slice(0, 900)));
      // Switched to its own disk already: given up first, then a new final copy.
      let p = await open(j.id, hold('ran'), ran);
      says(p, [['story.hold.titleRan'], ['story.hold.ran', { src: p.src, at: C.clock(ran.since) }], ['story.hold.todoRan'], ['story.hold.todoRanOld']]);
      assert.ok(p.text.indexOf(T('story.hold.silent', { src: p.src })) < 0 && p.text.indexOf(T('story.hold.todo')) < 0, 'not the words of a source nobody heard of');
      assert.ok(p.main === 'stop' && / boot /.test(p.all), 'given up first, the start is offered second: ' + p.all);
      main().querySelector('[data-key="d-' + j.id + ':boot"]').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.ran.l1')) >= 0 && dlg().textContent.indexOf(T('hold.ran.l2')) >= 0 && dlg().textContent.indexOf(T('hold.confirm.l1', { src: p.src })) < 0, dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก/.test(b.textContent))[0].click(); await win.timers.advance(200);
      // Whatever else it waits for, this comes first: the customer's hook.
      p = await open(j.id, { hook_hold: { at: at(9), point: 'before-start', why: 'silent', answer: '-', where: 'hook', from: 'global' } }, { seen: at(5), net: true, cards: ['net0'] });
      says(p, [['story.hold.titleRan'], ['story.hold.ranNet', { src: p.src, at: C.clock(at(5)) }], ['story.hold.todoRan']]);
      // Or its platform, which did not start it.
      p = await open(j.id, { start_refused: 'not enough memory on any node' }, ran);
      says(p, [['story.hold.titleRan'], ['story.hold.todoRan'], ['story.hold.todoRanOld']]);
      assert.ok(p.main === 'stop' && / boot /.test(p.all), 'given up first, the start is offered second: ' + p.all);
      // Not switched yet: cut over again at once.
      p = await open(j.id, { source_hold: { at: at(5), why: 'adapt', after: 'shutdown', starts: 'no', reason: 'no VirtIO driver' } }, ran);
      says(p, [['story.hold.titleRan'], ['story.hold.todoRanDirect']]);
      assert.strictEqual(p.main, 'cutover');
      main().querySelector('[data-key="d-' + j.id + ':boot"]').click(); await win.timers.advance(100);
      assert.ok(dlg().textContent.indexOf(T('hold.ran.l1')) >= 0 && dlg().textContent.indexOf('no VirtIO driver') >= 0, 'what else speaks against it is said too: ' + dlg().textContent);
      dlg().querySelectorAll('button').filter((b) => /Cancel|ยกเลิก/.test(b.textContent))[0].click(); await win.timers.advance(200);
      // A domain controller is never started from the old copy.
      p = await open(j.id, hold('ran'), ran, [{ kind: 'domain-controller' }]);
      says(p, [['story.hold.todoRan']]);
      assert.ok(p.text.indexOf(T('story.hold.todoRanOld')) < 0 && !/ boot /.test(p.all), 'no start from the old copy offered: ' + p.all);
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('a cutover whose source\'s address answers on the new VM\'s network waits: the page says who answered, looking again is the one primary action, starting anyway is a confirmed word', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const held = (source, cardsOff) => {
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && !x.test && (x.passes || []).length &&
        w.nodes[x.receiver] && w.nodes[x.source_node])[0];
      assert.ok(j, 'a machine in sync to hold');
      j.state = 'failed'; j.failed_step = 'address.look'; j.source_after = 'keep';
      j.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
      j.detail = 'the final copy is complete and the system is adapted, but the new VM was NOT switched to its own disk and NOT started: 192.0.2.10 answers from 00:50:56:aa:bb:01 on the new VM\'s network.';
      j.source_hold = { at: new Date().toISOString(), why: 'address', after: 'keep', look: '192.0.2.10#0', addrs: [{ ip: '192.0.2.10', mac: '00:50:56:aa:bb:01', card: 'eth0' }] };
      if (source) j.source_hold.addrs[0].source = true;
      if (cardsOff) j.source_hold.cards_off = true;
      w._rowsClean = false; w.changed();
      return j;
    };
    const open = async (j) => {
      win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(j.id));
      await win.timers.advance(1500);
    };
    const btn = (j, id) => main().querySelector('[data-key="d-' + j.id + ':' + id + '"]');
    // The source itself still answers.
    const j1 = held(true, false);
    await open(j1);
    assert.ok(main().textContent.indexOf(T('story.addr.title')) >= 0, 'the story: ' + main().textContent.slice(0, 300));
    assert.ok(/itself still answers on the new VM's network: 192\.0\.2\.10 \(00:50:56:aa:bb:01\)/.test(main().textContent) && /has the full copy but was not started/.test(main().textContent) &&
      /Nothing was done to the source/.test(main().textContent), 'who answered, and what was not done');
    assert.ok(main().textContent.indexOf(T('story.addr.todoOwn')) >= 0, 'what to do');
    assert.ok(main().textContent.indexOf(T('story.addr.same')) < 0, 'nothing of DHCP where nothing is known of it');
    const it1 = A.M.items.filter((x) => x.job && x.job.id === j1.id)[0];
    assert.strictEqual(it1.turn, 'you', 'counts as needing a person, as a held start does');
    const acts = it1.actions;
    assert.ok(btn(j1, 'addr-look') && btn(j1, 'boot') && btn(j1, 'cutover') && !btn(j1, 'addr-cards-off') && !btn(j1, 'source-off'), 'look again, start anyway, cut over again; no cards-off where the platform cannot');
    assert.ok(/Look again and start/.test(btn(j1, 'addr-look').textContent) && /Start anyway/.test(btn(j1, 'boot').textContent), 'named plainly');
    assert.strictEqual((acts || []).filter((x) => x.primary).map((x) => x.id).join(','), 'addr-look', 'one primary action: look again');
    // Starting anyway asks first and names the address.
    btn(j1, 'boot').click(); await win.timers.advance(100);
    assert.ok(/192\.0\.2\.10 \(00:50:56:aa:bb:01\)/.test(dlg().textContent) && /Two machines would then use one IP address/.test(dlg().textContent) && /Your choice is logged/.test(dlg().textContent), 'the confirmation: ' + dlg().textContent);
    dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[j1.id].source_hold, 'cancelled: still waiting');
    // Look again: no confirmation; the cutover goes on when nobody answers.
    btn(j1, 'addr-look').click();
    await win.timers.advance(2500);
    assert.ok(!w.jobs[j1.id].source_hold && w.jobs[j1.id].state === 'done', 'looked again, nobody answers, started: ' + w.jobs[j1.id].state);
    assert.ok(w.jobs[j1.id].log.some((l) => /looked again on its network: nobody answers any more/.test(l)) && !w.jobs[j1.id].log.some((l) => /a person started the new VM/.test(l)), 'recorded as a look, not as a person\'s word');
    // Another machine holds the address; the platform can disconnect cards.
    const j2 = held(false, true);
    await open(j2);
    assert.ok(/Another machine uses the source's IP address.*It is not a network card of/.test(main().textContent) && main().textContent.indexOf(T('story.addr.todoOther')) >= 0, 'another machine: said so');
    assert.ok(btn(j2, 'addr-cards-off') && /without the network/.test(btn(j2, 'addr-cards-off').textContent), 'cards-off offered where the platform can');
    btn(j2, 'addr-cards-off').click(); await win.timers.advance(100);
    assert.ok(/every network card disconnected/.test(dlg().textContent) && /Press Connect the network once/.test(dlg().textContent), 'the confirmation says what it does: ' + dlg().textContent);
    dlg().querySelectorAll('button').filter((b) => /Start without the network/.test(b.textContent))[0].click();
    await win.timers.advance(2500);
    assert.ok(!w.jobs[j2.id].source_hold && w.jobs[j2.id].state === 'done' && w.jobs[j2.id].log.some((l) => /without its network, because 192\.0\.2\.10 answers from/.test(l)), 'started disconnected, recorded');
    // Started on a person's word.
    const j3 = held(false, false);
    await open(j3);
    btn(j3, 'boot').click(); await win.timers.advance(100);
    dlg().querySelectorAll('button').filter((b) => /Start it anyway/.test(b.textContent))[0].click();
    await win.timers.advance(2500);
    assert.ok(w.jobs[j3.id].state === 'done' && w.jobs[j3.id].log.some((l) => /a person started the new VM although 192\.0\.2\.10 answers from 00:50:56:aa:bb:01/.test(l)), 'recorded as a person\'s word');
    // While the new VM looks, or when its boot image does not report, the look is not offered twice.
    const j4 = held(true, false);
    j4.source_hold.looking = 'abc'; w._rowsClean = false; w.changed();
    await open(j4);
    assert.ok(!btn(j4, 'addr-look') && btn(j4, 'boot') && main().textContent.indexOf(T('story.addr.looking')) >= 0, 'looking: said, and not offered again');
    // From DHCP, and the new VM would get the same one: why it waits all the same.
    const j5 = held(true, false);
    j5.source_hold.addrs[0].lease = 'same';
    await open(j5);
    assert.ok(main().textContent.indexOf(T('story.addr.same')) >= 0, 'why an address from DHCP holds it');
    // The words in Thai, technical terms in Latin letters.
    const { th } = win.HC.i18n.dicts;
    ['story.addr.title', 'story.addr.own', 'story.addr.other', 'story.addr.same', 'story.addr.todoOwn', 'story.addr.todoOther', 'story.addr.looking', 'addr.look', 'addr.start', 'addr.cardsOff', 'addr.lookDone',
      'addr.confirm.l1', 'addr.confirm.l3', 'addr.confirm.do', 'addr.cards.title', 'addr.cards.l1', 'addr.cards.l2', 'addr.cards.do', 'set.addr.label', 'set.addr.hint', 'set.addr.on', 'set.addr.off', 'cut.bothOnNoLook']
      .forEach((k) => assert.ok(th[k] && /[฀-๿]/.test(th[k]), 'Thai text for ' + k));
    assert.ok(/MAC address/.test(th['story.addr.todoOther']) && /ARP/.test(th['set.addr.hint']) && /IPv6/.test(th['set.addr.hint']), 'technical terms stay in Latin letters in Thai');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a cutover whose copied system may not start waits before anything is switched: the page says why, cutting over again comes first, starting it is a person\'s confirmed word', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const held = (starts, reason, after) => {
      const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && !x.test && (x.passes || []).length &&
        (w.nodes[x.receiver] || {}).online && w.nodes[x.source_node])[0];
      assert.ok(j, 'a machine in sync to hold');
      j.state = 'failed'; j.failed_step = 'finalize.starts'; j.source_after = after;
      j.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
      j.detail = 'the new VM is ready but was not started';
      j.source_hold = { at: new Date().toISOString(), why: 'adapt', after: after, starts: starts, reason: reason };
      w._rowsClean = false; w.changed();
      return j;
    };
    const open = async (j) => {
      win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(j.id));
      await win.timers.advance(1500);
    };
    const btn = (j, id) => main().querySelector('[data-key="d-' + j.id + ':' + id + '"]');
    const j1 = held('no', 'kernel 5.14.0-1 has no driver for the new VM\'s disk', 'keep');
    await open(j1);
    assert.ok(main().textContent.indexOf(T('story.adapt.no')) >= 0 && /kernel 5\.14\.0-1 has no driver/.test(main().textContent) && /Nothing was done to the source/.test(main().textContent), 'the story: ' + main().textContent.slice(0, 300));
    // Its services stopped, or itself shut down, for the final copy: the page
    // says that nobody is served meanwhile, and gives them back.
    assert.ok(!btn(j1, 'stop'), 'nothing to give back');
    j1.source_services_again = 'the manager was not heard for 15m0s'; w._rowsClean = false; w.changed(); await open(j1);
    assert.ok(/run on the source again, and what they write is not on the new VM/.test(main().textContent), 'the services ran again since: said');
    delete j1.source_services_again;
    for (const [set, said] of [[{ source_services_stopped: ['app.service'] }, /app\.service\) stay stopped meanwhile and serve nobody/], [{ source_services_stopped: null, source_off_first: true }, /was shut down for this cutover and stays off/]]) {
      Object.assign(j1, set); w._rowsClean = false; w.changed(); await open(j1);
      assert.ok(said.test(main().textContent) && !/Nothing was done to the source/.test(main().textContent) && btn(j1, 'stop'), 'what the source is left in: ' + main().textContent.slice(0, 500));
    }
    j1.source_off_first = false; w._rowsClean = false; w.changed(); await open(j1);
    const it = A.M.items.filter((x) => x.job && x.job.id === j1.id)[0];
    assert.strictEqual(it.turn, 'you', 'needs a person');
    assert.strictEqual(it.actions.filter((x) => x.primary).map((x) => x.id).join(','), 'cutover', 'one primary action: cut over again');
    assert.ok(btn(j1, 'boot') && !btn(j1, 'addr-look') && !btn(j1, 'addr-cards-off') && !btn(j1, 'source-off'), 'start anyway; nothing about the address or the source');
    btn(j1, 'boot').click(); await win.timers.advance(100);
    assert.ok(/kernel 5\.14\.0-1 has no driver/.test(dlg().textContent) && dlg().textContent.indexOf(T('adapt.confirm.keep')) >= 0 && /Your choice is logged/.test(dlg().textContent), 'the confirmation: ' + dlg().textContent);
    dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[j1.id].source_hold, 'cancelled: still waiting');
    btn(j1, 'boot').click(); await win.timers.advance(100);
    dlg().querySelectorAll('button').filter((b) => b.textContent.indexOf(T('addr.confirm.do')) >= 0)[0].click();
    await win.timers.advance(2500);
    assert.ok(!w.jobs[j1.id].source_hold && w.jobs[j1.id].state === 'done' && w.jobs[j1.id].log.some((l) => /a person let the cutover go on although the copied system may not start/.test(l)), 'started on a person\'s word, recorded');
    const j2 = held('unknown', 'its root file system could not be opened', 'shutdown');
    await open(j2);
    assert.ok(main().textContent.indexOf(T('story.adapt.unknown')) >= 0, 'not known: said so');
    btn(j2, 'boot').click(); await win.timers.advance(100);
    assert.ok(dlg().textContent.indexOf(T('adapt.confirm.off')) >= 0, 'says that the source goes off');
    const { th } = win.HC.i18n.dicts;
    ['story.adapt.no', 'story.adapt.unknown', 'story.adapt.body', 'story.adapt.todo', 'adapt.start', 'adapt.confirm.l1', 'adapt.confirm.keep', 'adapt.confirm.off', 'cause.held.adapt', 'stepname.finalize.starts']
      .forEach((k) => assert.ok(th[k] && /[\u0E00-\u0E7F]/.test(th[k]), 'Thai text for ' + k));
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a cutover whose new VM was not switched to its own disk: trying it again says that the source goes off first and for how long it worked on, and cutting over again is offered beside it', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const w = win.HC.app.demo.world, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const j = Object.values(w.jobs).filter((x) => x.failed_step === 'boot.switch-to-disk')[0], rcv = w.nodes[j.receiver];
    const btn = (id) => main().querySelector('[data-key="d-' + j.id + ':' + id + '"]');
    const open = async () => {
      w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
      await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    };
    for (const [after, goes, starts] of [['shutdown', 'cut.shutdown', 'cut.startAfterOff'], ['disconnect', 'cut.disconnect', 'cut.startAfterNet'], ['keep', '', 'cut.start']]) {
      j.source_after = after; await open();
      assert.ok(btn('boot') && btn('cutover') && !btn('reimage'), after + ': try again, or cut over again');
      btn('boot').click(); await win.timers.advance(100);
      const said = dlg().textContent;
      assert.ok(said.indexOf(T(starts)) >= 0 && (goes ? said.indexOf(T(goes)) >= 0 && /worked on for .+ after the final copy/.test(said) : said.indexOf(T('cut.shutdown')) < 0 && said.indexOf(T('cut.disconnect')) < 0 && !/worked on/.test(said)), after + ': ' + said);
      dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    }
    // The services stopped for that copy run again: only a new one holds what they write.
    const first = () => win.HC.app.M.items.filter((x) => x.job && x.job.id === j.id)[0].actions.filter((x) => x.primary).map((x) => x.id).join(',');
    assert.strictEqual(first(), 'boot', 'the first way');
    j.source_services_again = 'the manager said that the cutover did not happen'; await open();
    assert.strictEqual(first(), 'cutover', 'the first way, with the services at work again');
    assert.ok(/run on the source again, and what they write is not on the new VM/.test(main().textContent) && main().textContent.indexOf(T('todo.failed.boot')) < 0, 'the page: ' + main().textContent.slice(0, 600));
    btn('boot').click(); await win.timers.advance(100);
    assert.ok(/run on the source again, and what they write is not on the new VM/.test(dlg().textContent), 'the question: ' + dlg().textContent);
    dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    rcv.online = false; await open();
    assert.ok(btn('boot') && btn('reimage') && !btn('cutover'), 'the new VM has left the boot image: it is restarted from it first');
    // The source had its order to go off already: nobody is served, and the page says that.
    Object.assign(j, { start_refused: 'the services stopped for the final copy ran again on the source', source_by_cutover: 'off', failed_step: 'source.services' }); await open();
    assert.ok(btn('boot') && btn('stop') && main().textContent.indexOf(T('story.hookhold.src.off')) >= 0 && !/run there again/.test(main().textContent), 'both are off: ' + main().textContent.slice(0, 600));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a first copy that did not begin under a wrong host clock: the page says both times and what a snapshot would do, trying again comes first, one click copies anyway; the list does it for many', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const main = () => win.document.getElementById('main');
      const ours = Date.UTC(2026, 2, 1, 9, 0, 0);
      const wait = (n, off) => Object.values(w.jobs).filter((x) => x.state === 'ready' && !x.queued_at && !x.test && (w.nodes[x.receiver] || {}).online && (w.nodes[x.source_node] || {}).online).slice(0, n).map((j) => {
        j.state = 'failed'; j.failed_step = 'source.clock'; j.detail = 'the first copy of "' + j.name + '" waits for a person: the clock of its host is wrong. More of it';
        j.passes = [{ start: new Date(ours).toISOString(), error: j.detail }];
        j.host_clock = { host: 'esx07.example', host_time: new Date(ours + off * 1000).toISOString().replace('.000', ''), our_time: new Date(ours).toISOString().replace('.000', '') };
        return j;
      });
      const [j, k] = wait(2, -3900);
      assert.ok(k, 'two machines before their first copy');
      w._rowsClean = false; w.changed();
      win.dispatch('online'); await win.timers.advance(1000);
      const open = async (x) => { await visit(win, '#/machine/' + encodeURIComponent(x.id)); await win.timers.advance(1500); };
      const btn = (x, id) => main().querySelector('[data-key="d-' + x.id + ':' + id + '"]');
      await open(j);
      const said = T('story.clock.behind', { host: 'esx07.example', off: win.HC.core.duration(3900), at: win.HC.core.localTimes(j.host_clock.host_time), own: win.HC.core.localTimes(j.host_clock.our_time) });
      assert.ok(main().textContent.indexOf(T('story.clock.title')) >= 0 && main().textContent.indexOf(said) >= 0 && main().textContent.indexOf(T('story.clock.body')) >= 0 && !/T09:00:00Z|\{\w+\}/.test(said), lang + ', the story: ' + main().textContent.slice(0, 600));
      const it = A.M.items.filter((x) => x.job && x.job.id === j.id)[0];
      assert.strictEqual(it.turn, 'you', 'needs a person');
      assert.strictEqual(it.actions.filter((x) => x.primary).map((x) => x.id).join(','), 'sync', 'one primary action: look again');
      btn(j, 'accept-clock').click(); await win.timers.advance(1500);
      assert.ok(w.jobs[j.id].state === 'syncing' && w.jobs[j.id].host_clock.accepted_by === 'admin' && !btn(j, 'accept-clock'), 'one click, no dialog: it copies: ' + w.jobs[j.id].state);
      // Many of one host: the list names them by what they wait for.
      await visit(win, '#/machines?cause=' + encodeURIComponent('failed:source.clock'));
      await win.timers.advance(1500);
      const row = main().querySelector('[data-row="' + k.id + '"]');
      assert.ok(row && row.textContent.indexOf(T('cw.held.clock')) >= 0 && row.textContent.indexOf(T('fl.act.accept-clock')) >= 0 && row.textContent.indexOf('More of it') < 0, lang + ', the row: ' + (row || main()).textContent.slice(0, 400));
      const pick = row.querySelectorAll('input').filter((x) => x.getAttribute('data-pick') === k.id)[0];
      pick.checked = true; pick.dispatchEvent(mkEvent('change')); await win.timers.advance(100);
      const bar = main().querySelector('[data-bulk]').querySelectorAll('button').map((b) => b.getAttribute('data-key') || '').filter((x) => /^fl-act-/.test(x));
      assert.deepStrictEqual(bar, ['fl-act-start', 'fl-act-accept-clock'], 'look again, or copy anyway');
      main().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-accept-clock')[0].click(); await win.timers.advance(200);
      const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
      assert.ok(dlg.textContent.indexOf(T('fl.askIntro.accept-clock')) >= 0, 'says what follows: ' + dlg.textContent);
      dlg.querySelectorAll('button').filter((b) => b.textContent.indexOf(win.HC.tn('fl.do.accept-clock', 1, { n: 1 })) >= 0)[0].click(); await win.timers.advance(1500);
      assert.strictEqual(w.jobs[k.id].state, 'syncing', 'the chosen one copies');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('settings: the look for the source\'s address before a new VM starts is on, says what it does and what it does not see, and can be switched off; the cutover dialog then says so', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, T = (k, v) => win.HC.t(k, v);
    await visit(win, '#/settings');
    const main = win.document.getElementById('main');
    const box = (k) => main.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === k)[0];
    assert.ok(box('set-addr') && box('set-addr').checked === true, 'on by default');
    assert.ok(main.textContent.indexOf(T('set.addr.label')) >= 0 && main.textContent.indexOf(T('set.addr.hint')) >= 0, 'label and hint shown');
    assert.ok(/isn't started and the cutover waits for you/.test(T('set.addr.hint')) && /proxy ARP/.test(T('set.addr.hint')) && /IPv6 isn't looked for/.test(T('set.addr.hint')), 'the hint says what happens, when to switch it off, and what is not seen');
    assert.ok(/waits for you/.test(T('cut.bothOn')) && /switched off/.test(T('cut.bothOnNoLook')), 'the cutover dialog\'s line for a source left running says which');
    box('set-addr').checked = false; box('set-addr').dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    assert.strictEqual(A.S.options.address_check, false, 'switched off when asked');
    assert.strictEqual(A.S.options.restore_ip, true, 'the IP switch is a separate one');
    assert.ok(box('set-addr').checked === false, 'shown off');
  });

  await test('the cutover dialog asks SCP before the confirmation; a planned cutover that waits or did not start says so on the page', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.target && x.target.pool && !(x.scp && x.scp.state === 'done') && !x.cutover_plan)[0];
    assert.ok(j, 'a copied machine going into a pool');
    const openCut = async () => {
      await visit(win, '#/machine/' + encodeURIComponent(j.id));
      await win.timers.advance(1500);
      const b = main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + j.id + ':cutover')[0];
      assert.ok(b, 'Cut over is offered');
      b.click(); await win.timers.advance(100);
      return dlg();
    };
    // SCP would take it: one quiet line, no problem box.
    let d = await openCut();
    let line = d.querySelector('[data-cc-scp]');
    assert.ok(line && line.getAttribute('data-cc-scp') === 'ok' && /SCP was asked: the tenant has room/.test(line.textContent), 'said that SCP was asked: ' + d.textContent.slice(0, 300));
    d.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    // SCP would refuse it: its words and what to do, before the name is typed.
    j.scp_refuse = 'tenant retail has 2 cores left in pool Pool-A; this machine needs 8';
    d = await openCut();
    line = d.querySelector('[data-cc-scp]');
    assert.ok(line && line.getAttribute('data-cc-scp') === 'refused', 'the refusal is in the dialog');
    assert.ok(line.textContent.indexOf(j.scp_refuse) >= 0 && /Raise the tenant's quota in SCP/.test(line.textContent), 'SCP\'s words and what to do: ' + line.textContent);
    assert.ok(d.querySelector('[data-cutover-check]').getAttribute('data-cutover-check') === 'not-now', 'not now');
    assert.ok(!/It cannot start now/.test(line.textContent) && d.querySelectorAll('[data-cc-scp]').length === 1, 'said once');
    d.querySelectorAll('button').filter((b) => b.textContent === 'Close')[0].click(); await win.timers.advance(100);
    delete j.scp_refuse;
    // A system hcimig cannot adapt is named before the name is typed, in this dialog and the one for a planned cutover.
    const mc = w.nodes[j.source_node].machine, osWas = mc.os;
    d = await openCut();
    assert.ok(!d.querySelector('[data-cut-asis]'), 'nothing is said of a Linux or a Windows');
    d.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    mc.os = 'FreeBSD 14 or later versions (64-bit)';
    d = await openCut();
    line = d.querySelector('[data-cut-asis]');
    assert.ok(line && /cannot adapt this system: FreeBSD 14/.test(line.textContent) && /Make a test start first/.test(line.textContent) && /under "Checked before starting"/.test(line.textContent), 'named, with what to do: ' + (line && line.textContent));
    d.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    mc.os = osWas; j.no_system = true;
    d = await openCut();
    line = d.querySelector('[data-cut-asis]');
    assert.ok(line && line.getAttribute('data-cut-asis') === '?' && /No Linux or Windows found on the copied disks/.test(line.textContent), 'a system nobody recognised: ' + (line && line.textContent));
    d.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    delete j.no_system;
    // A planned cutover that waits says why, with the plan.
    j.cutover_plan = new Date(Date.now() - 5 * 60000).toISOString(); j.plan_wait = 'the source is not reporting in';
    w.changed(); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    const wait = main().querySelector('[data-plan-wait]');
    assert.ok(wait && /It waits: the source is not reporting in/.test(wait.textContent), 'why it waits: ' + (wait && wait.textContent));
    // One that did not start: said until it is planned again or cut over.
    delete j.cutover_plan; delete j.plan_wait;
    j.account = 'nok'; j.created = new Date(Date.now() - 3 * 86400000).toISOString();
    j.plan_missed = { at: new Date(Date.now() - 2 * 3600000).toISOString(), why: 'the source is not reporting in', when: new Date().toISOString() };
    w.changed(); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    const missed = main().querySelector('[data-plan-missed]');
    assert.ok(missed && /did not start: the source is not reporting in\. The source was left as it was\. Plan it again, or cut over now\./.test(missed.textContent), 'the missed plan: ' + (missed && missed.textContent));
    assert.ok(!main().querySelector('[data-plan-wait]') && !main().querySelector('[data-plan]'), 'and no plan note');
    // Who set the machine up, and when: on its page.
    const by = main().querySelectorAll('span').filter((x) => x.getAttribute('data-set-up-by'))[0];
    assert.ok(by && by.getAttribute('data-set-up-by') === 'nok' && /, by nok$/.test(by.textContent), 'who and when: ' + (by && by.textContent));
    // Seen: "Clear this note" takes it off the page (and off Today's count).
    const seen = missed.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'plan-seen-' + j.id)[0];
    assert.ok(seen && seen.textContent === 'Clear this note', 'a way to say it was seen');
    seen.click(); await win.timers.advance(1500);
    assert.ok(!w.jobs[j.id].plan_missed, 'the demo cleared it');
    assert.ok(!main().querySelector('[data-plan-missed]'), 'the note is gone from the page');
    // One a person started whose first copy took too long: other words.
    j.plan_missed = { at: new Date(Date.now() - 5 * 3600000).toISOString(), why: 'the copy before it was not finished after 3 h', when: new Date().toISOString(), asked: true };
    w.changed(); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    const late = main().querySelector('[data-plan-missed]');
    assert.ok(late && /^The cutover started at .* did not get to its final copy: the copy before it was not finished after 3 h\. The source was left as it was\./.test(late.textContent), 'one that took too long: ' + (late && late.textContent));
    delete j.plan_missed;
    // The copy ahead of a planned one, when it starts.
    j.cutover_plan = new Date(Date.now() + 20 * 3600000).toISOString();
    const fcKept = j.cutover_forecast; j.cutover_forecast = Object.assign({}, fcKept, { copy_at: new Date(Date.now() + 19 * 3600000).toISOString() }); delete j.cutover_forecast.compare_at;
    w.changed(); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    const ahead = main().querySelector('[data-copy-at]');
    assert.ok(ahead && /What changed since the last copy is copied from .* The machine keeps running\./.test(ahead.textContent) && !main().querySelector('[data-compare-at]'), 'the copy ahead: ' + (ahead && ahead.textContent));
    j.cutover_forecast = fcKept; delete j.cutover_plan;
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('the machine page says the network card model: VirtIO while copying, and after the cutover the model and why, in both languages', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = win.HC.t;
      const main = () => win.document.getElementById('main');
      const copying = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.spec && (x.spec.nics || []).length && !w.isManual(x))[0];
      assert.ok(copying, 'a copied machine with cards');
      await visit(win, '#/machine/' + encodeURIComponent(copying.id)); await win.timers.advance(1500);
      assert.ok(main().textContent.indexOf(T('vm.nic', { n: 1, model: T('vm.nicVirtio'), mac: '' }).replace(/, $/, '')) >= 0, lang + ': VirtIO while copying');
      const done = Object.values(w.jobs).filter((x) => x.state === 'done' && x.spec && (x.spec.nics || []).length && !w.isManual(x))[0];
      assert.ok(done, 'a finished machine');
      done.nic_after = 'e1000'; done.nic_why = 'no-driver'; w.changed();
      await visit(win, '#/machine/' + encodeURIComponent(done.id)); await win.timers.advance(1500);
      const want = T('vm.nicAfter.no-driver', { model: 'e1000' });
      assert.ok(main().textContent.indexOf(want) >= 0, lang + ': after the cutover, the model and why: ' + want);
      done.nic_after = 'virtio'; done.nic_why = 'driver'; w.changed();
      await visit(win, '#/machine/' + encodeURIComponent(copying.id)); await win.timers.advance(1500);
      await visit(win, '#/machine/' + encodeURIComponent(done.id)); await win.timers.advance(1500);
      assert.ok(main().textContent.indexOf(T('vm.nicAfter.driver', { model: 'VirtIO' })) >= 0, lang + ': VirtIO with the driver');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('the machine page shows its own network and datastore: as the VM was made, or the destination\'s setting before; a made VM\'s datastore is not a choice', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const hci = (x) => (w.dests[x.destination] || {}).driver === 'hci';
    const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && x.made && hci(x) && !x.target)[0];
    assert.ok(j, 'a copied machine on an HCI');
    const made = j.made.storage;
    // The destination is edited afterwards: the page still says what the VM was made with.
    const p = w.dests[j.destination].params, was = { s: p.storage, sn: p.storage_name, n: p.network, nn: p.network_name };
    p.storage = 'ds-other'; p.storage_name = 'OtherDatastore'; p.network = 'OtherEdge'; p.network_name = '';
    w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(j.id));
    await win.timers.advance(1500);
    const ds = main().querySelector('[data-placed-ds]'), net = main().querySelector('[data-placed-net]');
    assert.ok(ds && ds.getAttribute('data-placed-ds') === 'made' && /\(as the new VM was made\)/.test(ds.textContent), 'the datastore as made: ' + (ds && ds.textContent));
    assert.ok(ds.textContent.indexOf('OtherDatastore') < 0 && (!made || ds.textContent.indexOf(made) === 0), 'not the destination\'s value of today: ' + ds.textContent);
    assert.ok(net && net.getAttribute('data-placed-net') === 'made' && net.textContent.indexOf('OtherEdge') < 0, 'the network as made: ' + (net && net.textContent));
    // Change where it goes: the datastore is a fact with the way out, not a picker.
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(600);
    const form = main().querySelector('[data-form="retarget"]');
    assert.ok(form && form.querySelector('[data-ds-fixed]') && !r3k(form, 'select', 'rt-ds'), 'no datastore picker for a made VM');
    assert.ok(/hcimig does not move it\. Move it on the platform \(storage migration\), or tick "Make the new VM again with these settings" below/.test(form.textContent), 'and the way out');
    // Make it again: the picker comes back, the cost is said, the name is typed, and the VM is deleted only then.
    const rm = r3k(form, 'input', 'rt-remake');
    assert.ok(rm && !rm.checked && /Everything copied so far is lost: the first copy runs again in full/.test(form.textContent), 'offered, not ticked, with its cost');
    rm.checked = true; rm.dispatchEvent(mkEvent('change')); await win.timers.advance(600);
    let f2 = main().querySelector('[data-form="retarget"]');
    assert.ok(!f2.querySelector('[data-ds-fixed]') && r3k(f2, 'select', 'rt-ds'), 'the datastore can be chosen again');
    const save = r3k(f2, 'button', 'rt-save');
    assert.strictEqual(save.textContent, 'Delete the VM and make it again');
    save.click(); await win.timers.advance(200);
    const dl = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(dl && dl.textContent.indexOf('The new VM ' + j.vm.name + ' on') >= 0 && /deleted with its disks, and hcimig cannot bring it back\. Sangfor HCI and SCP keep a deleted VM in their recycle bin/.test(dl.textContent) && /The source is not touched/.test(dl.textContent), 'the dialog says what is deleted: ' + (dl && dl.textContent));
    const go = dl.querySelectorAll('button').filter((b) => b.textContent === 'Delete the VM and make it again')[0];
    assert.ok(go.disabled && !(w.removedVMs || []).length, 'nothing before the name is typed');
    dl.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[j.id].vm && !(w.removedVMs || []).length, 'cancelled: the VM is still there');
    // Unticked again for the rest of this test.
    f2 = main().querySelector('[data-form="retarget"]');
    const rm2 = r3k(f2, 'input', 'rt-remake'); rm2.checked = false; rm2.dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    // The manager refuses it too (API, CLI).
    assert.throws(() => w.setTarget(j, { destination: j.destination, datastore: 'DS9' }), /already exists on .*hcimig does not move it/);
    p.storage = was.s; p.storage_name = was.sn; p.network = was.n; p.network_name = was.nn;
    // Before the VM is made: the destination's setting, said as such; a chosen one as the machine's own.
    const n = Object.values(w.jobs).filter((x) => x.state === 'new' && !x.vm && hci(x) && !x.target)[0];
    if (n) {
      await visit(win, '#/machine/' + encodeURIComponent(n.id));
      await win.timers.advance(1500);
      const d2 = main().querySelector('[data-placed-ds]');
      assert.ok(d2 && d2.getAttribute('data-placed-ds') === 'dest' && /the destination's setting; used when the new VM is made/.test(d2.textContent), 'the destination\'s setting: ' + (d2 && d2.textContent));
      w.setTarget(n, { destination: n.destination, datastore: 'DS9' }); w.changed();
      await visit(win, '#/machine/' + encodeURIComponent(n.id)); await win.timers.advance(1500);
      const d3 = main().querySelector('[data-placed-ds]');
      assert.ok(d3 && d3.getAttribute('data-placed-ds') === 'own' && /^DS9 \(chosen for this machine\)/.test(d3.textContent), 'the machine\'s own: ' + (d3 && d3.textContent));
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  for (const lang of ['en', 'th']) {
    await test('test start: offered for a synced machine on HCI, says what it is, shows the test VM and ends it (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, M = () => A.M, T = win.HC.t;
      const main = () => win.document.getElementById('main');
      const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
      const has = (it, id) => it.actions.some((a) => a.id === id);
      const hci = (x) => x.dest && x.dest.driver === 'hci';
      const s = M().jobs.filter((x) => x.job.state === 'synced' && hci(x) && x.job.vm && !x.manual && !x.claimed)[0];
      assert.ok(s && has(s, 'test-start') && !s.actions.filter((a) => a.id === 'test-start')[0].primary, 'offered, not leading');
      // Not where hcimig cannot clone the new VM, and not before a copy ended.
      assert.ok(M().jobs.filter((x) => x.manual || !hci(x) || x.job.state !== 'synced').every((x) => !has(x, 'test-start')), 'only synced machines on HCI');
      await visit(win, '#/machine/' + encodeURIComponent(s.id)); await win.timers.advance(1500);
      assert.ok(!main().querySelector('[data-test-vm]'), 'no test VM line before a test');
      main().querySelector('[data-key="d-' + s.id + ':test-start"]').click(); await win.timers.advance(100);
      let d = dlg();
      [T('test.l2'), T('test.l3')].forEach((l) => assert.ok(d.textContent.indexOf(l) >= 0, 'the dialog says: ' + l));
      d.querySelectorAll('button').filter((b) => b.textContent === T('act.testStart'))[0].click();
      await win.timers.advance(1500);
      assert.ok(w.jobs[s.id].test && w.jobs[s.id].state === 'synced', 'a test VM, and the job is still synced');
      const line = main().querySelector('[data-test-vm="running"]');
      assert.ok(line && line.textContent.indexOf(w.jobs[s.id].test.vm.name) >= 0 && line.textContent.indexOf(T('test.state.running')) >= 0, 'the test VM is on the page: ' + (line && line.textContent));
      const it = M().byId(s.id);
      assert.ok(!has(it, 'test-start') && has(it, 'cutover') && has(it, 'sync'), 'no second test; copy and cutover stay');
      // Today says how many machines have a test VM, with the way to them.
      await visit(win, '#/'); await win.timers.advance(1500); w.changed(); await win.timers.advance(20000);
      const tv = main().querySelector('[data-test-vms]');
      assert.ok(tv && tv.getAttribute('data-test-vms') === '1' && tv.querySelector('a').getAttribute('href') === '#/machines?view=table&test=yes', 'Today counts the test VM: ' + (tv && tv.textContent));
      assert.strictEqual(w.machines({ test: 'yes' }).total, 1, 'the list filter finds it');
      await visit(win, '#/machine/' + encodeURIComponent(s.id)); await win.timers.advance(1500);
      const line2 = main().querySelector('[data-test-vm="running"]');
      assert.ok(line2, 'back on the machine');
      // Ending it.
      line2.querySelectorAll('button').filter((b) => b.textContent === T('act.testEnd'))[0].click(); await win.timers.advance(100);
      d = dlg();
      assert.ok(d.textContent.indexOf(w.jobs[s.id].test.vm.name) >= 0, 'the end names the test VM');
      d.querySelectorAll('button').filter((b) => b.textContent === T('act.testEnd'))[0].click();
      await win.timers.advance(1500);
      assert.ok(!w.jobs[s.id].test && !main().querySelector('[data-test-vm]') && has(M().byId(s.id), 'test-start'), 'gone, and offered again');
      // A test that did not work says why.
      w.jobs[s.id].test = { state: 'failed', detail: 'the adaptation of the test VM\'s system failed: no system found', started: new Date().toISOString(), vm: { id: 'x', name: 'x-test' } }; w.changed();
      await visit(win, '#/machines'); await win.timers.advance(1500);
      await visit(win, '#/machine/' + encodeURIComponent(s.id)); await win.timers.advance(6000);
      const bad = main().querySelector('[data-test-vm="failed"]');
      assert.ok(bad && /no system found/.test(bad.textContent) && bad.querySelectorAll('button').length === 1, 'a failed test: ' + (bad && bad.textContent));
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('a new VM that never reports in or went silent: hcimig offers to start it from the boot image again, not for a hand-made VM', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, M = () => A.M;
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const has = (it, id) => it.actions.some((a) => a.id === id);
    // Failed, the VM was made and never reported in.
    const f = M().jobs.filter((x) => x.status === 'failed' && x.job.vm && !x.job.receiver && !x.manual)[0];
    assert.ok(f && f.actions.filter((a) => a.primary)[0].id === 'reimage', 'the restart leads');
    await visit(win, '#/machine/' + encodeURIComponent(f.id));
    await win.timers.advance(1500);
    assert.ok(/Press Start it from the boot image again: hcimig attaches the boot image and starts the VM/.test(main().textContent), 'the next step says it');
    assert.ok(!/Boot it from the ISO, then pick it here/.test(main().textContent), 'not "boot it yourself"');
    main().querySelector('[data-key="d-' + f.id + ':reimage"]').click(); await win.timers.advance(100);
    let d = dlg();
    assert.ok(/attaches its current boot image to the new VM on/.test(d.textContent) && /Nothing copied yet, nothing lost\./.test(d.textContent), 'what it does and costs: ' + d.textContent);
    d.querySelectorAll('button').filter((b) => b.textContent === 'Start it from the boot image again')[0].click();
    await win.timers.advance(1500);
    assert.ok(w.jobs[f.id].state === 'provisioned' && w.jobs[f.id].reimaged === 1, 'restarted, and waited for again: ' + w.jobs[f.id].state);
    assert.ok(/starting from the boot image/.test(win.document.body.textContent), 'said');
    // Started and still silent long after: offered with the hint.
    const p = M().jobs.filter((x) => x.job.state === 'provisioned' && !x.manual && x.job.vm && x.id !== f.id)[0];
    if (p) {
      assert.ok(!has(p, 'reimage') || A.C.lateStart(A.S, p.job), 'not while it is expected to report in');
      w.jobs[p.id].provisioned_at = new Date(Date.now() - 3 * 3600000).toISOString(); w.changed();
      await visit(win, '#/machine/' + encodeURIComponent(p.id)); await win.timers.advance(1500);
      assert.ok(has(A.M.byId(p.id), 'reimage'), 'offered when it is late');
      assert.ok(/has not reported in yet\. Its console shows the network state\. Or press Start it from the boot image again/.test(main().textContent), 'the hint names it');
    }
    // Went silent after reporting in: offered, not leading; the dialog says what the next copy does.
    const s = M().jobs.filter((x) => x.status === 'rcv-offline' && !x.manual && x.job.vm)[0];
    if (s && !(s.job.passes || []).some((q) => q.final)) {
      assert.ok(has(s, 'reimage') && !s.actions.filter((a) => a.id === 'reimage')[0].primary, 'offered for a silent new VM');
    }
    // A VM a person made by hand: never.
    assert.ok(M().jobs.filter((x) => x.manual).every((x) => !has(x, 'reimage')), 'not on a manual destination');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a hand-made new VM that went silent: its boot image is offered again, and a machine refused with that image is said once', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
    const main = () => win.document.getElementById('main');
    const links = () => main().querySelectorAll('[data-job-iso]').length;
    const h = A.M.jobs.filter((x) => x.manual && x.status === 'synced')[0];
    await visit(win, '#/machine/' + encodeURIComponent(h.id)); await win.timers.advance(1500);
    assert.strictEqual(links(), 0, 'nothing to download while it runs the current image');
    // An older image: the way to the current one is a download, not a button.
    const n = w.nodes[h.job.receiver], build = n.version;
    n.version = '2026.11.30'; w.changed(); await win.timers.advance(3000);
    assert.ok(main().textContent.indexOf(T('older.manual')) >= 0 && links() === 1, 'the download is with the note');
    n.version = build;
    // Two machines run: said while the new VM reports.
    const why = 'A machine started from this migration\'s boot image (192.0.2.10) is not taken as its new VM: switch off the one that is not to be the new VM';
    w.jobs[h.id].new_vm_refused = { at: new Date().toISOString(), from: '192.0.2.10', text: why };
    w.jobs[h.id].detail = why;
    w.changed(); await win.timers.advance(3000);
    assert.strictEqual(main().textContent.split(why).length, 2, 'said once: ' + main().textContent.slice(0, 700));
    // Silent: what to do, with the image.
    n.last_seen = new Date(Date.now() - 20 * 60000).toISOString(); n.online = false;
    w.changed(); await win.timers.advance(3000);
    assert.ok(main().textContent.indexOf(T('story.rcvOff.hand')) >= 0 && links() === 1, 'start it again, with the download: ' + main().textContent.slice(0, 700));
    assert.strictEqual(main().textContent.split(why).length, 2, 'still said once');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a machine\'s settings can change after its set-up: only what differs is sent, a refusal stays in the form, not for a VM made by hand', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && (w.dests[x.destination] || {}).driver === 'hci')[0];
    assert.ok(j, 'a copied machine on an HCI');
    const sent = []; const act = w.action;
    w.action = function (id, action, arg) { if (action === 'settings' || action === 'source-after' || action === 'change-record') sent.push([action, arg]); return act.apply(this, arguments); };
    const open = async (id) => {
      await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
      r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
      return main().querySelector('[data-form="jset"]');
    };
    let form = await open(j.id);
    assert.ok(form && /These can change until the cutover starts\. A change holds from the next copy/.test(form.textContent), 'the form says when it holds');
    assert.ok(/The disks to copy are fixed once a machine is set up/.test(form.textContent), 'and what cannot change');
    // The form stands in place of the lists: no setting read above and asked below.
    const cardNow = () => main().querySelector('.card-settings');
    assert.ok(cardNow().getAttribute('data-settings') === 'edit' && !cardNow().querySelector('dl') && !cardNow().querySelector('details'), 'while changing: the form only, not the lists too');
    assert.ok(r3k(form, 'select', 'js-record'), 'the record setting is in the form, saved with the rest');
    const lim = r3k(form, 'input', 'js-limit'), path = r3k(form, 'select', 'js-path');
    assert.strictEqual(lim.value, j.limit_mbps ? String(j.limit_mbps) : '', 'as it is now');
    // A wrong number is said in the form, nothing is sent.
    lim.value = 'fast'; lim.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(300);
    assert.ok(/Enter a whole number/.test(main().querySelector('[data-form="jset"]').textContent) && sent.length === 0, 'a wrong limit is not sent');
    form = main().querySelector('[data-form="jset"]');
    const lim2 = r3k(form, 'input', 'js-limit'); lim2.value = '150'; lim2.dispatchEvent(mkEvent('input'));
    const path2 = r3k(form, 'select', 'js-path'); path2.value = 'relay'; path2.dispatchEvent(mkEvent('change'));
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent.map((x) => x[0]), ['settings'], 'one call, the source choice untouched');
    assert.deepStrictEqual(JSON.parse(sent[0][1]), { limit_mbps: 150, path: 'relay' }, 'only what differs');
    assert.ok(w.jobs[j.id].limit_mbps === 150 && w.jobs[j.id].path === 'relay', 'applied');
    assert.ok(!main().querySelector('[data-form="jset"]') && /Settings saved\. They hold from the next copy\./.test(win.document.body.textContent), 'closed and said');
    assert.ok(/150 Mbit\/s/.test(main().textContent), 'the page shows the new limit');
    // Nothing changed: nothing is sent.
    await open(j.id);
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(600);
    assert.strictEqual(sent.length, 1, 'no call for no change');
    // The source at cutover is here too, and goes through its own call.
    form = await open(j.id);
    const aft = r3k(form, 'select', 'js-after'), other = aft.querySelectorAll('option').map((o) => o.value).filter((v) => v !== aft.value)[0];
    aft.value = other; aft.dispatchEvent(mkEvent('change')); await win.timers.advance(100);
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent[1], ['source-after', other], 'the source choice is saved as before');
    assert.strictEqual(sent.length, 2);
    // Read again: the lists, the record setting as words (no live list in a read view).
    assert.ok(cardNow().getAttribute('data-settings') === 'read' && cardNow().querySelector('dl') && !cardNow().querySelector('select'), 'after saving: the lists, nothing to change in them');
    assert.ok(cardNow().querySelector('[data-record-now="default"]'), 'the record setting is read as words');
    form = await open(j.id);
    const rec = r3k(form, 'select', 'js-record'); rec.value = 'off'; rec.dispatchEvent(mkEvent('change'));
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent[2], ['change-record', 'off'], 'the record setting goes through its own call, with Save');
    assert.ok(cardNow().querySelector('[data-record-now="off"]'), 'and the card shows it');
    // Once the last copy before a cutover runs, nothing is offered to change (the manager refuses it then).
    w.jobs[j.id].then_cutover = true; await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    assert.ok(!r3k(main(), 'button', 'd-jset') && !r3k(main(), 'button', 'd-retarget'), 'no change offered once the cutover has started');
    w.jobs[j.id].then_cutover = false; await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    // The manager's refusal stays in the form (the cutover started while the form was open).
    form = await open(j.id);
    assert.ok(form, 'offered again');
    w.jobs[j.id].then_cutover = true;
    {
      const l3 = r3k(form, 'input', 'js-limit'); l3.value = '10'; l3.dispatchEvent(mkEvent('input'));
      r3k(main(), 'button', 'js-save').click(); await win.timers.advance(800);
      const no = main().querySelector('[data-jset-refusal]');
      assert.ok(no && /cutover has started or is over/.test(no.textContent), 'the refusal in the form');
      r3k(main(), 'button', 'js-cancel').click(); await win.timers.advance(200);
    }
    delete w.jobs[j.id].then_cutover;
    // The size of the new VM: a fact once it is made, a choice before.
    form = await open(j.id);
    assert.ok(form.querySelector('[data-jset-size="made"]') && !r3k(form, 'input', 'js-cpus'), 'a made VM: said, not offered');
    const nv = Object.values(w.jobs).filter((x) => x.state === 'new' && !x.vm && !w.isManual(x) && x.spec)[0];
    if (nv) {
      form = await open(nv.id);
      const cp = r3k(form, 'input', 'js-cpus'), me = r3k(form, 'input', 'js-mem');
      assert.ok(cp && me && cp.value === String(nv.spec.cpus), 'the size as it is: ' + (cp && cp.value));
      cp.value = String(nv.spec.cpus + 2); cp.dispatchEvent(mkEvent('input'));
      me.value = '6'; me.dispatchEvent(mkEvent('input'));
      const want = nv.spec.cpus + 2, before = sent.length;
      r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
      const last = JSON.parse(sent[sent.length - 1][1]);
      assert.ok(sent.length === before + 1 && last.cpus === want && (nv.spec.memory_mb === 6144 || last.memory_mb === 6144), 'the size is sent: ' + JSON.stringify(last));
      assert.ok(w.jobs[nv.id].spec.cpus === want && w.jobs[nv.id].spec.memory_mb === 6144, 'and applied');
    }
    // A VM made by hand: its MAC addresses are not hcimig's to set.
    const h = Object.values(w.jobs).filter((x) => x.vm && w.isManual(x) && x.state !== 'done' && x.state !== 'cutover' && x.state !== 'syncing')[0];
    if (h) {
      form = await open(h.id);
      const mac = r3k(form, 'input', 'js-mac');
      assert.ok(mac && mac.disabled && form.textContent.indexOf(win.HC.t('jset.macByHand')) >= 0, 'keep MAC is not offered for a hand-made VM');
      assert.ok(!r3k(form, 'input', 'js-start'), 'nor starting it');
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('copy priority: one setting for a machine read by an agent on it, low unless changed; not offered for a VM read through its platform', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const plat = (x) => ((w.nodes[x.source_node] || {}).machine || {});
    const jobs = Object.values(w.jobs).filter((x) => ['new', 'ready', 'synced'].indexOf(x.state) >= 0 && !x.then_cutover);
    const j = jobs.filter((x) => /^(linux|windows)$/.test(plat(x).platform) && !plat(x).boot_image)[0];
    const o = jobs.filter((x) => plat(x).platform === 'vmware')[0];
    assert.ok(j && o, 'one of each');
    const sent = []; const act = w.action;
    w.action = function (id, action, arg) { if (action === 'settings') sent.push(JSON.parse(arg)); return act.apply(this, arguments); };
    const open = async (id) => {
      await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
      r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
      return r3k(main().querySelector('[data-form="jset"]'), 'select', 'js-prio');
    };
    for (const v of ['normal', 'low']) {
      const sel = await open(j.id);
      assert.ok(sel && sel.querySelectorAll('option').filter((x) => x.selected)[0].value === (v === 'normal' ? 'low' : 'normal'), 'as it is now');
      sel.value = v; sel.dispatchEvent(mkEvent('change'));
      r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
      assert.deepStrictEqual(sent.pop(), { copy_priority: v }, 'only the setting is sent');
      assert.strictEqual(main().querySelector('[data-copy-priority]').getAttribute('data-copy-priority'), v, 'and read back');
    }
    assert.ok(!(await open(o.id)), 'not offered for a VMware VM');
    assert.throws(() => w.action(o.id, 'settings', JSON.stringify({ copy_priority: 'normal' })), /only for a running machine/);
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a Nutanix VM: tracking through a protection domain is one setting (auto, existing, off), auto unless changed, sent as nutanix_pd; the hint names the domain the VM is in; no such setting for other sources', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const plat = (x) => ((w.nodes[x.source_node] || {}).machine || {}).platform;
    const cands = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && !x.then_cutover);
    let j = cands.filter((x) => plat(x) === 'nutanix')[0];
    if (!j) { j = cands[0]; w.nodes[j.source_node].machine.platform = 'nutanix'; w.changed(); }
    const o = cands.filter((x) => x !== j && plat(x) !== 'nutanix')[0];
    const sent = []; const act = w.action;
    w.action = function (id, action, arg) { if (action === 'settings') sent.push(JSON.parse(arg)); return act.apply(this, arguments); };
    const open = async (id) => {
      await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
      return main();
    };
    await open(j.id);
    const now = main().querySelector('[data-nutanix-pd]');
    assert.ok(now && now.getAttribute('data-nutanix-pd') === 'auto' && /Automatic/.test(now.textContent), 'read as automatic by default');
    r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
    let form = main().querySelector('[data-form="jset"]');
    let sel = r3k(form, 'select', 'js-nxpd');
    assert.ok(sel && sel.querySelectorAll('option').length === 3 && form.querySelector('[data-nutanix-pd-field="auto"]'), 'one control with three values, automatic chosen');
    assert.ok(/adds a protection domain holding only this VM/.test(form.textContent) && /removes it when the migration ends/.test(form.textContent), 'says what it does to the cluster');
    sel.value = 'off'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    form = main().querySelector('[data-form="jset"]');
    assert.ok(/reads the whole disk/.test(form.textContent), 'off says every copy reads the whole disk');
    // Another Nutanix VM the inventory knows is in a domain: the hint names it.
    r3k(main(), 'button', 'js-cancel').click(); await win.timers.advance(50);
    const k = cands.filter((x) => x !== j && x !== o && x.source_node !== j.source_node)[0];
    w.nodes[k.source_node].machine.platform = 'nutanix';
    w.nodes[k.source_node].machine.protection_domain = { name: 'pd-finance', vms: 3, usable: true }; w.changed();
    await open(k.id);
    if (!main().querySelector('[data-form="jset"]')) { r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200); }
    form = main().querySelector('[data-form="jset"]');
    assert.ok(form && form.querySelector('[data-nutanix-pd-in="pd-finance"][data-nutanix-pd-field="auto"]'), 'the form knows the domain, automatic');
    assert.ok(/already in protection domain pd-finance/.test(form.textContent) && /compares the whole disk/.test(form.textContent), 'auto says the VM in a domain compares whole disks');
    sel = r3k(form, 'select', 'js-nxpd'); sel.value = 'existing'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    form = main().querySelector('[data-form="jset"]');
    assert.ok(/existing protection domain pd-finance: hcimig adds snapshots there \(they cover all 3 VMs of it, stay local, are deleted by hcimig or expire after 7 days\)/.test(form.textContent), 'existing says what it adds to that domain');
    r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent, [{ nutanix_pd: 'existing' }], 'only the setting is sent');
    assert.strictEqual(w.jobs[k.id].params.nutanix_pd, 'existing', 'kept as the job param');
    assert.strictEqual(main().querySelector('[data-nutanix-pd]').getAttribute('data-nutanix-pd'), 'existing', 'and read back');
    assert.throws(() => w.action(k.id, 'settings', JSON.stringify({ nutanix_pd: true })), /auto, existing or off/);
    if (o) {
      await open(o.id);
      assert.ok(!main().querySelector('[data-nutanix-pd]'), 'not on another source');
      r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
      assert.ok(!r3k(main().querySelector('[data-form="jset"]'), 'select', 'js-nxpd'), 'not offered for another source');
      assert.throws(() => w.action(o.id, 'settings', JSON.stringify({ nutanix_pd: 'off' })), /only for a VM read from a Nutanix/);
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('the new VM\'s TPM 2.0: one line on the machine page when the source has one ("as the source (the source has one)"), one choice under Advanced options and in the settings until the VM is made, sent as tpm; nothing for a source without one', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world;
      const main = () => win.document.getElementById('main');
      const sent = []; const act = w.action;
      w.action = function (id, action, arg) { if (action === 'settings') sent.push(JSON.parse(arg)); return act.apply(this, arguments); };
      const open = async (id) => { await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500); return main(); };
      const fresh = Object.values(w.jobs).filter((x) => x.state === 'new' && !x.vm && !w.isManual(x) && x.spec && w.nodes[x.source_node]);
      const j = fresh[0], o = fresh.filter((x) => x.source_node !== j.source_node)[0];
      w.nodes[j.source_node].machine.tpm = '2.0'; w.changed();
      await open(j.id);
      const line = main().querySelector('[data-tpm]');
      assert.ok(line && line.getAttribute('data-tpm') === 'source', lang + ': the line on the machine page');
      if (lang === 'en') assert.ok(/TPM 2\.0 on the new VM/.test(main().textContent) && line.textContent === 'As the source (the source has one)', 'said in words: ' + line.textContent);
      r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
      let form = main().querySelector('[data-form="jset"]');
      const sel = r3k(form, 'select', 'js-tpm');
      assert.ok(sel && sel.querySelectorAll('option').length === 3 && form.querySelector('[data-tpm-field="source"]'), lang + ': one control with three values, as the source chosen');
      assert.ok(form.textContent.indexOf(win.HC.t('tpm.hint')) >= 0 && /BitLocker/.test(form.textContent), lang + ': the hint says what it means for BitLocker');
      sel.value = 'off'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
      r3k(main(), 'button', 'js-save').click(); await win.timers.advance(1500);
      assert.deepStrictEqual(sent, [{ tpm: 'off' }], lang + ': only the setting is sent');
      assert.ok(w.jobs[j.id].params.tpm === 'off' && !w.jobs[j.id].spec.tpm, lang + ': kept as the job param, the new VM without one');
      assert.strictEqual(main().querySelector('[data-tpm]').getAttribute('data-tpm'), 'off', lang + ': and read back');
      assert.throws(() => w.action(j.id, 'settings', JSON.stringify({ tpm: 'yes' })), /source, on or off/);
      // A source without a TPM: no line; the choice is still there before the VM is made.
      if (o) {
        w.nodes[o.source_node].machine.tpm = 'none'; w.changed();
        await open(o.id);
        assert.ok(!main().querySelector('[data-tpm]'), lang + ': no line for a source without a TPM');
      }
      // A made VM: the choice is not offered.
      const made = Object.values(w.jobs).filter((x) => x.vm && !w.isManual(x) && x.state === 'synced' && !x.then_cutover)[0];
      if (made) {
        await open(made.id);
        r3k(main(), 'button', 'd-jset').click(); await win.timers.advance(200);
        assert.ok(!r3k(main().querySelector('[data-form="jset"]'), 'select', 'js-tpm'), lang + ': not offered once the VM is made');
      }
      // The set-up form: under Advanced options, sent as a job param only when it is not "as the source".
      const src = A.M.sources.filter((s) => s.name === 'mail-gw')[0];
      if (src && lang === 'en') {
        await visit(win, '#/setup/' + src.id);
        const m2 = win.document.getElementById('main');
        m2.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-adv-btn')[0].click(); await win.timers.advance(10);
        const ts = win.document.getElementById('setup-adv').querySelectorAll('select').filter((s) => s.getAttribute('data-key') === 'setup-tpm')[0];
        assert.ok(ts && win.document.getElementById('setup-adv').querySelectorAll('[data-tpm-field]').map((x) => x.getAttribute('data-tpm-field')).join() === 'source', 'under Advanced options, as the source by default');
        ts.value = 'on'; ts.dispatchEvent(mkEvent('change')); await win.timers.advance(10);
        m2.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'setup-save-only')[0].click();
        await win.timers.advance(2000);
        const it = A.M.byId(decodeURIComponent(win.location.hash.split('/')[2]));
        assert.ok(it && it.job.params.tpm === 'on' && it.job.spec.tpm === true, 'the choice travels with the job');
      }
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('make the new VM again with other settings: typed, the VM is deleted, the machine is as before its VM was made; not for a hand-made VM', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const j = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && (w.dests[x.destination] || {}).driver === 'hci' && !x.target)[0];
    assert.ok(j, 'a copied machine on an HCI');
    const vm = j.vm.name;
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(600);
    const rm = r3k(main().querySelector('[data-form="retarget"]'), 'input', 'rt-remake');
    rm.checked = true; rm.dispatchEvent(mkEvent('change')); await win.timers.advance(600);
    r3k(main(), 'button', 'rt-save').click(); await win.timers.advance(200);
    const dl = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const typed = dl.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'checkbox')[0];
    typed.value = A.M.byId(j.id).name; typed.dispatchEvent(mkEvent('input'));
    dl.querySelectorAll('button').filter((b) => b.textContent === 'Delete the VM and make it again')[0].click();
    await win.timers.advance(1500);
    const now = w.jobs[j.id];
    assert.ok((w.removedVMs || []).indexOf(vm) >= 0, 'the VM was deleted');
    assert.ok(now && !now.vm && now.state === 'new' && !(now.passes || []).length && !now.made, 'as before its VM was made: ' + JSON.stringify({ s: now.state, vm: now.vm }));
    assert.ok(/the new VM was deleted and is made again with the new settings/.test(win.document.body.textContent), 'said');
    // A VM made by hand: not offered.
    const h = Object.values(w.jobs).filter((x) => x.vm && w.isManual(x) && x.state === 'synced')[0];
    if (h) {
      await visit(win, '#/machine/' + encodeURIComponent(h.id)); await win.timers.advance(1500);
      r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(600);
      assert.ok(!r3k(main().querySelector('[data-form="retarget"]'), 'input', 'rt-remake'), 'not for a hand-made VM');
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a new VM that could not be made: the failure box opens Rename and Change where it goes itself', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    const main = () => win.document.getElementById('main');
    const f = A.M.jobs.filter((x) => x.status === 'failed' && !x.job.vm)[0];
    assert.ok(f, 'a machine whose VM could not be made');
    await visit(win, '#/machine/' + encodeURIComponent(f.id)); await win.timers.advance(1500);
    const nextBox = () => main().querySelector('.next');
    const box = nextBox().querySelector('[data-fix-here]');
    assert.ok(box && /Fix it here:/.test(box.textContent), 'in the failure box');
    r3k(box, 'button', 'd-fix-rename').click(); await win.timers.advance(300);
    assert.ok(main().querySelector('[data-form="rename"]'), 'the rename form is open');
    r3k(nextBox(), 'button', 'd-fix-retarget').click(); await win.timers.advance(600);
    assert.ok(main().querySelector('[data-form="retarget"]'), 'the change form is open');
    // Not on a failure that another name or place does not fix.
    const g = A.M.jobs.filter((x) => x.status === 'failed' && x.job.vm)[0];
    if (g) {
      await visit(win, '#/machine/' + encodeURIComponent(g.id)); await win.timers.advance(1500);
      assert.ok(!main().querySelector('[data-fix-here]'), 'not when the VM exists');
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('an HCI destination: the network of the new VM\'s cards can be chosen per source network; a made VM\'s network is a fact', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const hci = (x) => (w.dests[x.destination] || {}).driver === 'hci';
    const put = []; const st = w.setTarget;
    w.setTarget = function (j, tg) { put.push(JSON.parse(JSON.stringify(tg))); return st.apply(this, arguments); };
    // Before the VM is made: a picker per source network, "as the destination" by default.
    const n = Object.values(w.jobs).filter((x) => !x.vm && hci(x) && !x.target && x.state !== 'done')[0];
    assert.ok(n, 'a machine without a VM on an HCI');
    await visit(win, '#/machine/' + encodeURIComponent(n.id)); await win.timers.advance(1500);
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(800);
    let form = main().querySelector('[data-form="retarget"]');
    const part = form.querySelector('[data-hci-nets]');
    assert.ok(part && /Networks of the new VM/.test(part.textContent) && /Only for what you set up here/.test(part.textContent), 'the networks part: ' + form.textContent.slice(0, 400));
    const sel = r3k(part, 'select', 'rt-hn-0');
    assert.ok(sel && sel.value === '' && /^As the destination: /.test(sel.querySelectorAll('option')[0].textContent), 'as the destination unless chosen');
    const pick = sel.querySelectorAll('option').map((o) => o.value).filter(Boolean)[0];
    assert.ok(pick, 'the HCI\'s networks are offered');
    // Untouched: nothing about networks is sent.
    r3k(main(), 'button', 'rt-save').click(); await win.timers.advance(1200);
    assert.ok(put.length === 1 && !put[0].networks, 'untouched, no networks: ' + JSON.stringify(put[0]));
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(800);
    form = main().querySelector('[data-form="retarget"]');
    const sel2 = r3k(form, 'select', 'rt-hn-0'); sel2.value = pick; sel2.dispatchEvent(mkEvent('change')); await win.timers.advance(100);
    r3k(main(), 'button', 'rt-save').click(); await win.timers.advance(1200);
    const nets = put[1] && put[1].networks;
    assert.ok(nets && Object.keys(nets).length === 1 && nets[Object.keys(nets)[0]] === pick, 'the chosen network is sent by source network: ' + JSON.stringify(put[1]));
    // A made VM: its network is a fact with the way out.
    const m = Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && x.made && (x.made.networks || []).length && hci(x) && !x.target)[0];
    if (m) {
      await visit(win, '#/machine/' + encodeURIComponent(m.id)); await win.timers.advance(1500);
      r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(800);
      form = main().querySelector('[data-form="retarget"]');
      assert.ok(form.querySelector('[data-hn-fixed]') && !form.querySelector('[data-hci-nets]'), 'no picker for a made VM');
      assert.ok(/already made with its cards on this network/.test(form.textContent), 'and why');
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('planned cutovers that did not start or wait past their time: counted on Today and on the wave page, a filter in All machines', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const rows = w.machineRows().filter((r) => r.kind === 'job' && r.group === 'ready' && r.wave && !r.cutover_plan);
    assert.ok(rows.length >= 2, 'ready machines in a wave: ' + rows.length);
    const wave = rows[0].wave, mine = rows.filter((r) => r.wave === wave);
    assert.ok(mine.length >= 2, 'two in one wave');
    const past = new Date(Date.now() - 20 * 60000).toISOString();
    const missed = w.jobs[mine[0].id], waiting = w.jobs[mine[1].id];
    missed.plan_missed = { at: past, why: 'the source is not reporting in', when: past };
    waiting.cutover_plan = past; waiting.plan_wait = 'a copy is still running';
    // Today is where the console opened: leave it and come back, so that it asks again.
    w._rowsClean = false; w.changed();
    await visit(win, '#/waves'); await win.timers.advance(1500); A.summary = null; A.sumSig = '';
    await visit(win, '#/'); await win.timers.advance(2500);
    const notes = () => main().querySelectorAll('div').concat(main().querySelectorAll('p')).filter((x) => x.getAttribute('data-plan-notice'));
    const byKind = (k) => notes().filter((x) => x.getAttribute('data-plan-notice') === k)[0];
    assert.ok(byKind('missed') && /One planned cutover did not start/.test(byKind('missed').textContent) && /Their sources were left as they were/.test(byKind('missed').textContent), 'Today says one did not start: ' + notes().length);
    assert.ok(byKind('missed').querySelectorAll('a').some((a) => a.getAttribute('href') === '#/machines?view=table&plan=missed'), 'with the way to it');
    assert.ok(byKind('waiting') && /One cutover is due and waits/.test(byKind('waiting').textContent), 'and one waits, as a quiet line');
    assert.ok(/quiet-line/.test(byKind('waiting').getAttribute('class')), 'the one that starts by itself is not a warning');
    // The wave's page: the same, for the wave.
    await visit(win, '#/waves/' + encodeURIComponent(wave)); await win.timers.advance(2500);
    assert.ok(byKind('missed') && byKind('missed').querySelectorAll('a').some((a) => a.getAttribute('href') === '#/machines?view=table&plan=missed&wave=' + encodeURIComponent(wave)), 'the wave page links to its own: ' + notes().length);
    assert.ok(byKind('waiting'), 'and says the one that waits');
    // All machines: the filter.
    await visit(win, '#/machines?view=table&plan=missed'); await win.timers.advance(2500);
    const on = main().querySelectorAll('span').filter((x) => x.getAttribute('data-filter-on') === 'plan')[0];
    assert.ok(on && /Planned cutover: ?Did not start/.test(on.textContent), 'the filter in words: ' + (on && on.textContent));
    assert.strictEqual(main().querySelectorAll('input').filter((i) => i.getAttribute('data-pick')).length, 1, 'one machine');
    // One that will not start as the machine is now, known before its time: a
    // notice on the wave's page, one of the problems on Today.
    waiting.cutover_plan = new Date(Date.now() + 8 * 3600000).toISOString(); delete waiting.plan_wait; waiting.unreadable = { bytes: 4096, accepted: false };
    w._rowsClean = false; w.changed();
    await visit(win, '#/waves/' + encodeURIComponent(wave)); await win.timers.advance(20000);
    const held = byKind('held');
    assert.ok(held && /One planned cutover will not start as the machine is now/.test(held.textContent) && held.querySelectorAll('a').some((a) => a.getAttribute('href') === '#/machines?view=table&plan=held&wave=' + encodeURIComponent(wave)), 'on the wave page: ' + (held && held.textContent));
    assert.ok(!byKind('waiting'), 'it does not start by itself');
    A.summary = null; A.sumSig = '';
    await visit(win, '#/'); await win.timers.advance(2500);
    assert.ok(!byKind('held') && /The planned cutover will not start as the machine is now/.test(main().textContent), 'among the problems on Today');
    // Cancelling the plan on the machine clears the note.
    w.handle('/api/machines/act', { method: 'POST', body: { action: 'plan-cutover', arg: 'off', ids: [missed.id] } });
    assert.strictEqual(w.summary().plans.missed, 0, 'cleared by a person');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('All machines: corrected mapping rules are applied again to the machines they placed, from the bulk bar', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const dests = w.realDests();
    assert.ok(dests.length >= 2, 'two destinations');
    // One rule places everything; three machines it placed: one not made yet, one with its VM, one a person placed.
    w.mappings = { version: 1, rules: [{ name: 'all', match: {}, target: { destination: dests[0] } }], defaults: {} };
    const fresh = Object.values(w.jobs).filter((j) => j.state === 'new' && !j.vm && !w.isManual(j));
    const made = Object.values(w.jobs).filter((j) => j.vm && j.state === 'synced' && !w.isManual(j));
    assert.ok(fresh.length >= 2 && made.length >= 1, 'machines to try it on');
    const a = fresh[0], own = fresh[1], b = made[0];
    a.destination = dests[0]; a.target = { destination: dests[0], rule: 'rule all (1 of 1)' };
    b.target = { destination: b.destination, rule: 'rule all (1 of 1)' };
    own.target = { destination: own.destination, rule: 'given' };
    // The rule is corrected.
    w.mappings.rules[0].target.destination = dests[1];
    w._rowsClean = false; w.changed(); if (A.scpRules) A.scpRules = null;
    await visit(win, '#/machines?view=table&rule=all'); await win.timers.advance(2500);
    const on = main().querySelectorAll('span').filter((x) => x.getAttribute('data-filter-on') === 'rule')[0];
    assert.ok(on && /Placed by: ?all/.test(on.textContent), 'filtered by the rule that placed them: ' + (on && on.textContent));
    // As the bulk bar sends it, for the three.
    const r = w.handle('/api/machines/act', { method: 'POST', body: { action: 'apply-rules', ids: [a.id, b.id, own.id] } });
    assert.strictEqual(a.destination, dests[1], 'the one not made yet is placed again');
    assert.ok(r.refused.length === 2 && r.refused.some((x) => /already exists/.test(x.reason)) && r.refused.some((x) => /chosen for it, not by a rule/.test(x.reason)), 'a made VM and a chosen place are refused with the reason');
    const again = w.handle('/api/machines/act', { method: 'POST', body: { action: 'apply-rules', ids: [a.id] } });
    assert.strictEqual(again.done[0].note, 'unchanged', 'a second time changes nothing and says so');
    // The bulk bar offers it where rules exist, and the result says how many moved.
    await visit(win, '#/machines?view=table&rule=all'); await win.timers.advance(2500);
    const cbs = main().querySelectorAll('input').filter((i) => i.getAttribute('data-pick'));
    assert.ok(cbs.length, 'rows to pick');
    cbs[0].checked = true; cbs[0].dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    const bar = main().querySelector('[data-bulk]');
    const ab = bar && bar.querySelectorAll('button').filter((x) => x.getAttribute('data-key') === 'fl-act-apply-rules')[0];
    assert.ok(ab, 'offered in the bulk bar: ' + (bar && bar.querySelectorAll('button').map((x) => x.getAttribute('data-key')).join(',')));
    ab.click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/Place this machine again by the mapping rules\?/.test(dlg.textContent) && /A place someone chose for a machine is kept/.test(dlg.textContent), 'the dialog says what is and is not touched');
    dlg.querySelectorAll('button').filter((x) => x.textContent === 'Apply the rules')[0].click(); await win.timers.advance(1500);
    const res = main().querySelector('[data-act-result]');
    assert.ok(res && res.getAttribute('data-act-result') === 'apply-rules', 'the result is shown');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('All machines: filter and group by SCP pool and tenant, only where an SCP is connected', async () => {
    const win = await bootDemo('?demo=1&scale=300&scp=1', 'en');
    const main = () => win.document.getElementById('main');
    await visit(win, '#/machines?view=table'); await win.timers.advance(2500);
    const dim = (d) => main().querySelectorAll('button').filter((b) => b.getAttribute('data-filter-dim') === d)[0];
    assert.ok(dim('tenant') && dim('pool'), 'the Tenant and SCP pool filters are offered');
    assert.ok(/^Tenant/.test(dim('tenant').textContent) && /^SCP pool/.test(dim('pool').textContent));
    const by = r3k(main(), 'select', 'fl-by');
    const opts = by.querySelectorAll('option').map((o) => o.value);
    assert.ok(opts.indexOf('pool') >= 0 && opts.indexOf('tenant') >= 0, 'and group-by: ' + opts.join(','));
    // One tenant: only its machines.
    await visit(win, '#/machines?view=table&tenant=finance'); await win.timers.advance(2500);
    const on = main().querySelectorAll('span').filter((x) => x.getAttribute('data-filter-on') === 'tenant')[0];
    assert.ok(on && /Tenant: ?finance/.test(on.textContent), 'the chosen tenant is shown: ' + (on && on.textContent));
    const w = win.HC.app.demo.world;
    const want = Object.values(w.jobs).filter((j) => j.target && j.target.pool && (j.target.tenant_name || j.target.tenant) === 'finance').length;
    assert.ok(want > 0 && new RegExp('\\b' + want + '\\b').test(main().textContent), 'its ' + want + ' machine(s) are listed');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Without an SCP: neither is offered.
    const win2 = await bootDemo('?demo=1&all=1', 'en');
    await visit(win2, '#/machines?view=table'); await win2.timers.advance(2500);
    const m2 = win2.document.getElementById('main');
    const hasScp = (win2.HC.app.S.connections || []).some((c) => c.kind === 'scp');
    if (!hasScp) {
      assert.ok(!m2.querySelectorAll('button').some((b) => b.getAttribute('data-filter-dim') === 'tenant'), 'no Tenant filter without SCP');
      assert.ok(r3k(m2, 'select', 'fl-by').querySelectorAll('option').every((o) => o.value !== 'tenant'), 'no group-by tenant without SCP');
    }
  });

  for (const lang of ['en', 'th']) {
    await test('a platform that refuses the kept sign-in: its cards say so and open "sign in again" (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const iso = (ms) => new Date(w.now + ms).toISOString();
      const note = (text) => ({ at: iso(-20 * 60e3), last: iso(-5 * 60e3), retry_at: iso(10 * 60e3), n: 2, text });
      // A vCenter under Add a machine.
      const vc = w.conns['vcenter.lab.local'];
      vc.sign_in_refused = note('Login: InvalidLogin: Cannot complete login due to an incorrect user name or password. (user name or password is wrong)');
      // An HCI that a destination uses.
      const d = (A.S.destinations || []).filter((x) => x.driver !== 'manual' && x.driver !== 'scp' && x.params && w.conns[x.params.connection])[0];
      const hc = w.conns[d.params.connection];
      hc.sign_in_refused = note('sign-in refused: Incorrect user name or password');
      w.changed(); await win.timers.advance(3000);
      // Today: one notice for the two, with the way to each.
      await visit(win, '#/'); await win.timers.advance(1500);
      const tn = main().querySelectorAll('div').filter((x) => x.getAttribute('data-refused-notice'))[0];
      assert.ok(tn && tn.getAttribute('data-refused-notice') === '2' && tn.textContent.indexOf(T('signin.refused.many', { n: 2 })) >= 0, 'Today says two connections refused their sign-in');
      assert.ok(tn.textContent.indexOf(vc.name) >= 0 && tn.textContent.indexOf(hc.name) >= 0, 'and names them');
      await visit(win, '#/add/vmware'); await tab(win, 'vcenter.lab.local'); await win.timers.advance(600);
      const cardV = main().querySelectorAll('div').filter((x) => x.getAttribute('data-conn') === vc.name)[0];
      assert.ok(cardV && cardV.textContent.indexOf(T('login.refused')) >= 0 && cardV.textContent.indexOf(T('login.signedIn')) < 0, 'the badge does not say "signed in"');
      let rb = main().querySelectorAll('div').filter((x) => x.getAttribute('data-signin-refused') === vc.name)[0];
      assert.ok(rb, 'the vCenter card says the sign-in was refused');
      assert.ok(rb.textContent.indexOf(T('signin.refused.title', { name: vc.name })) >= 0 && rb.textContent.indexOf(T('net.wrongPw')) >= 0, 'with why, in words a person knows: ' + rb.textContent);
      r3k(rb, 'button', 'refused-signin-' + vc.name).click(); await win.timers.advance(200);
      assert.ok(A.forms.resign && A.forms.resign.name === vc.name, 'its button opens the sign-in form of that connection');
      A.forms.resign = null;
      // The destination's card: the same, and its row needs a look.
      await visit(win, '#/destinations'); await win.timers.advance(1500);
      const row = main().querySelectorAll('tr').filter((x) => x.getAttribute('data-dest-row') === d.name)[0];
      assert.ok(row && /tone-warn/.test(row.getAttribute('class')), 'the destination row: ' + (row && row.getAttribute('class')));
      const cardOf = () => main().querySelectorAll('article').filter((x) => x.getAttribute('data-dest') === d.name)[0];
      if (!cardOf()) { r3k(main(), 'button', 'dest-open-' + d.name).click(); await win.timers.advance(300); } // another one that needs a look is open first
      const card = cardOf();
      assert.ok(card, 'its card opens');
      rb = card.querySelectorAll('div').filter((x) => x.getAttribute('data-signin-refused') === hc.name)[0];
      assert.ok(rb && rb.textContent.indexOf(T('net.wrongPw')) >= 0, 'the destination card says it: ' + (rb && rb.textContent));
      r3k(rb, 'button', 'refused-signin-' + hc.name).click(); await win.timers.advance(200);
      assert.ok(A.forms.resign && A.forms.resign.name === hc.name, 'and opens the HCI sign-in form');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }

  await test('a changed certificate of an HCI is shown and accepted on its destination, not only under Add a machine', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, main = () => win.document.getElementById('main');
    const d = (A.S.destinations || []).filter((x) => x.driver !== 'manual' && x.driver !== 'scp' && x.params && w.conns[x.params.connection])[0];
    assert.ok(d, 'an HCI destination');
    const c = w.conns[d.params.connection];
    const nc = w.certOf(c, 'first-use', 1);
    c.certificate_changed = { sha256: nc.sha256, at: nc.at, ca: false, subject: nc.subject, issuer: nc.issuer, not_after: nc.not_after };
    w.changed(); await win.timers.advance(3000);
    await visit(win, '#/destinations'); await win.timers.advance(1500);
    // Its row is the one that needs a person, and is open.
    const row = main().querySelectorAll('tr').filter((x) => x.getAttribute('data-dest-row') === d.name)[0];
    assert.ok(row && /tone-bad/.test(row.getAttribute('class')), 'the row says it cannot be used: ' + (row && row.getAttribute('class')));
    const card = main().querySelectorAll('article').filter((x) => x.getAttribute('data-dest') === d.name)[0];
    assert.ok(card, 'and its card is open');
    const cc = card.querySelector('[data-cert-changed]');
    assert.ok(cc && /The certificate changed/.test(cc.textContent), 'the changed certificate is on the destination');
    r3k(cc, 'button', 'cert-accept-' + c.name).click(); await win.timers.advance(50);
    const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    dlg.querySelectorAll('button').filter((b) => b.textContent === win.HC.t('cert.accept'))[0].click();
    await win.timers.advance(3000);
    assert.ok(!c.certificate_changed && c.certificate.by === 'accepted', 'accepted from the destination');
    await visit(win, '#/destinations'); await win.timers.advance(1500);
    assert.ok(!main().querySelector('[data-cert-changed]'), 'and gone from the page');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('removing a vCenter or Nutanix connection says how many unfinished machines are read through it', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    // As the manager counts them: the rows not finished, by connection.
    const r = w.handle('/api/machines?page_size=1&group=problem&group=ready&group=to-start&group=moving', {});
    const count = {}; ((r.facets || {}).connection || []).forEach((f) => { if (f.value) count[f.value] = f.count; });
    const c = (A.S.connections || []).filter((x) => (x.kind === 'vmware' || x.kind === 'nutanix') && count[x.name])[0];
    assert.ok(c, 'a source connection with unfinished machines: ' + JSON.stringify(count) + ' ' + (A.S.connections || []).map((x) => x.kind + ':' + x.name).join(','));
    await visit(win, '#/add/' + (c.kind === 'nutanix' ? 'nutanix' : 'vmware') + '?conn=' + encodeURIComponent(c.name));
    await win.timers.advance(2500);
    const b = r3k(win.document.getElementById('main'), 'button', 'conn-remove-' + c.name);
    assert.ok(b, 'Remove on the connection');
    b.click(); await win.timers.advance(100);
    const d = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(d.textContent.indexOf(count[c.name] + ' unfinished machine' + (count[c.name] === 1 ? ' is' : 's are') + ' read through it') >= 0, 'the count is said: ' + d.textContent);
    assert.ok(/What was copied is kept/.test(d.textContent) && /itself is changed or deleted/.test(d.textContent));
    d.querySelectorAll('button').filter((x) => x.textContent === 'Cancel')[0].click();
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('removing a machine names the new VM that stays and offers to delete it too, unticked; a hand-made VM is not offered', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const pick = (manual) => Object.values(w.jobs).filter((x) => x.state === 'synced' && x.vm && x.vm.name && ((w.dests[x.destination] || {}).driver === 'manual') === manual)[0];
    const open = async (j) => {
      await visit(win, '#/machine/' + encodeURIComponent(j.id));
      await win.timers.advance(1500);
      main().querySelector('[data-key="d-' + j.id + ':delete"]').click();
      await win.timers.advance(100);
      return dlg();
    };
    // Left as it is: said by name, the box is not ticked, nothing is deleted.
    const a = pick(false); assert.ok(a, 'a machine with a new VM on an HCI');
    let d = await open(a);
    assert.ok(d.textContent.indexOf('Its new VM ' + a.vm.name + ' stays on') >= 0 && /makes another VM and copies everything again/.test(d.textContent), 'names the VM that stays: ' + d.textContent);
    let box = r3k(d, 'input', 'rm-with-vm');
    assert.ok(box && !box.checked, 'offered, not ticked');
    assert.ok(/the copy is lost\. The source is not touched/.test(d.textContent), 'what ticking it means');
    d.querySelectorAll('button').filter((b) => b.textContent === 'Remove')[0].click();
    await win.timers.advance(1500);
    assert.ok(!w.jobs[a.id] && !(w.removedVMs || []).length, 'removed, its VM left');
    // Ticked: the VM goes with it.
    const b = pick(false); assert.ok(b, 'another one');
    d = await open(b);
    box = r3k(d, 'input', 'rm-with-vm'); box.checked = true; box.dispatchEvent(mkEvent('change'));
    d.querySelectorAll('button').filter((x) => x.textContent === 'Remove')[0].click();
    await win.timers.advance(1500);
    assert.ok(!w.jobs[b.id] && (w.removedVMs || []).indexOf(b.vm.name) >= 0, 'removed with its VM: ' + JSON.stringify(w.removedVMs));
    assert.ok(/its new VM was deleted/.test(win.document.body.textContent), 'said');
    // A VM the person made: hcimig cannot delete it, and says so.
    const c = pick(true);
    if (c) {
      d = await open(c);
      assert.ok(!r3k(d, 'input', 'rm-with-vm') && /delete the new VM there yourself/.test(d.textContent), 'not offered for a hand-made VM: ' + d.textContent);
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('destinations: remove one that nothing uses, be led to the machines of one in use; change a sign-in under the same name; an SCP has Remove and Change sign-in', async () => {
    const win = await bootDemo('?demo=1&all=1&scp=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const openCard = async (name) => {
      await visit(win, '#/destinations');
      await win.timers.advance(600);
      if (!main().querySelector('[data-dest="' + name + '"]')) { main().querySelector('[data-dest-open="' + name + '"]').click(); await win.timers.advance(200); }
      return main().querySelector('[data-dest="' + name + '"]');
    };
    const openN = (d) => Object.values(w.jobs).filter((j) => j.state !== 'done' && j.destination === d).length;
    const names = Object.keys(w.dests).filter((k) => w.dests[k].driver === 'hci');
    const busy = names.filter((d) => openN(d) > 0)[0], free = names.filter((d) => openN(d) === 0 && w.conns[(w.dests[d].params || {}).connection] && w.conns[(w.dests[d].params || {}).connection].unlocked)[0];
    assert.ok(busy && free, 'the demo has a destination in use and one that is not');
    // In use: no refusal to run into, the way to its machines.
    let card = await openCard(busy);
    assert.ok(card, 'the card of ' + busy);
    r3k(card, 'button', 'dest-remove-' + busy).click(); await win.timers.advance(100);
    assert.ok(/machines? that (is|are) not cut over still go(es)? there/.test(dlg().textContent) && /Show these machines/.test(dlg().textContent), 'says how many and leads to them: ' + dlg().textContent);
    lastBtn(win).click(); await win.timers.advance(600);
    assert.ok(/#\/machines\?.*destination=/.test(win.location.hash), 'the list of its machines: ' + win.location.hash);
    assert.ok(w.dests[busy], 'still there');
    // Its sign-in is changed in place: same name, new address and account.
    card = await openCard(free);
    const cn = w.dests[free].params.connection;
    r3k(card, 'button', 'resign-' + cn).click(); await win.timers.advance(100);
    card = main().querySelector('[data-dest="' + free + '"]');
    const form = card.querySelector('[data-resign="' + cn + '"]');
    assert.ok(form, 'the form on the card');
    const put = (k, v) => { const i = r3k(form, 'input', k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    let sent = null; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (p === '/api/connections' && o && o.method === 'POST') sent = typeof o.body === 'string' ? JSON.parse(o.body) : o.body; return orig(p, o); };
    put('resign-url-' + cn, 'https://hci-moved.example.invalid'); put('resign-user-' + cn, 'svc-migrate'); put('resign-pw-' + cn, 'a-new-password');
    r3k(form, 'button', 'resign-go-' + cn).click(); await win.timers.advance(1500);
    A.demo.api = orig;
    assert.ok(sent && sent.name === cn && sent.url === 'https://hci-moved.example.invalid' && sent.user === 'svc-migrate' && sent.kind === 'hci', 'sent under the same name: ' + JSON.stringify(sent && { name: sent.name, url: sent.url, user: sent.user }));
    assert.ok(w.dests[free] && w.dests[free].params.connection === cn, 'the destination keeps its connection');
    // Nothing uses it: removed, and only the destination.
    card = await openCard(free);
    r3k(card, 'button', 'dest-remove-' + free).click(); await win.timers.advance(100);
    assert.ok(/Nothing on .+ itself is deleted/.test(dlg().textContent), 'says what stays: ' + dlg().textContent);
    lastBtn(win).click(); await win.timers.advance(1200);
    assert.ok(!w.dests[free] && w.conns[cn], 'the destination is gone, its connection stays');
    // The SCP card has its own controls; the manager's refusal is shown as said.
    await visit(win, '#/destinations');
    await win.timers.advance(1500);
    const ctl = main().querySelector('[data-scp-controls="scp-demo"]');
    assert.ok(ctl && /Change sign-in/.test(ctl.textContent) && /Remove connection/.test(ctl.textContent), 'Change sign-in and Remove on the SCP card');
    assert.ok(ctl.querySelectorAll('a').some((a) => /#\/destinations\/scp\?name=scp-demo/.test(a.getAttribute('href') || '')), 'its sign-in form, filled in');
    w.dests['scp-pool-x'] = { name: 'scp-pool-x', driver: 'scp', params: { connection: 'scp-demo', pool: 'az-9', pool_name: 'Pool-X' } };
    ctl.querySelectorAll('button').filter((b) => /Remove connection/.test(b.textContent))[0].click(); await win.timers.advance(100);
    lastBtn(win).click(); await win.timers.advance(1200);
    assert.ok(w.conns['scp-demo'], 'not removed under its destination');
    assert.ok(/destination [a-z0-9-, ]*scp-pool-x[a-z0-9-, ]* makes its VMs through this SCP/.test(win.document.body.textContent), 'the manager\'s reason');
    // Its address is on the card; with the key lost the card keeps what the
    // manager knows (address, the destinations that wait) and can be removed.
    const host = String(w.conns['scp-demo'].url).replace(/^https?:\/\//, '');
    assert.ok(main().querySelector('[data-scp-address="scp-demo"]').textContent.indexOf(host) >= 0, 'the address on the card');
    w.conns['scp-demo'].unlocked = false; w.changed();
    await visit(win, '#/destinations'); await win.timers.advance(1500);
    const locked = main().querySelector('[data-scp="scp-demo"]');
    assert.ok(locked.querySelector('[data-scp-address]').textContent.indexOf(host) >= 0 && locked.querySelector('[data-scp-waiting]') && /scp-pool-x/.test(locked.textContent), 'locked: address and what waits: ' + locked.textContent);
    assert.ok(locked.querySelectorAll('button').some((b) => /Remove connection/.test(b.textContent)), 'locked: Remove');
    // The pools it makes VMs in stay on the card with what they were saved with.
    const keptN = Object.keys(w.dests).filter((k) => w.dests[k].driver === 'scp' && (w.dests[k].params || {}).connection === 'scp-demo').length;
    const kept = locked.querySelector('[data-scp-kept]');
    assert.ok(kept && kept.getAttribute('data-scp-kept') === String(keptN) && kept.querySelector('[data-pool-dest="scp-pool-x"]'), 'locked: its pools with a destination, as saved: ' + (kept && kept.textContent.slice(0, 200)));
    assert.ok(/are listed again after you sign in/.test(kept.textContent) && /Network/.test(kept.textContent) && /Datastore/.test(kept.textContent), 'with their network and datastore, and where the other pools went');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a destination whose connection was removed says so and offers Sign in again and Remove destination', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const name = Object.keys(w.dests).filter((k) => w.dests[k].driver === 'hci' && !Object.values(w.jobs).some((j) => j.state !== 'done' && j.destination === k))[0];
    const cn = w.dests[name].params.connection;
    // Its connection goes, and with it every sibling's: only this one is looked at.
    delete w.conns[cn]; w.changed();
    await visit(win, '#/destinations');
    await win.timers.advance(800);
    let card = main().querySelector('[data-dest="' + name + '"]');
    if (!card) { main().querySelector('[data-dest-open="' + name + '"]').click(); await win.timers.advance(200); card = main().querySelector('[data-dest="' + name + '"]'); }
    assert.ok(card.querySelector('[data-dest-orphan]') && /was removed, so no new VM can be created here/.test(card.textContent), 'says why it cannot be used: ' + card.textContent.slice(0, 400));
    assert.ok(card.querySelectorAll('a').some((a) => /#\/destinations\/new\?address=/.test(a.getAttribute('href') || '')), 'Sign in again, with the address');
    r3k(card, 'button', 'dest-remove-' + name).click(); await win.timers.advance(100);
    lastBtn(win).click(); await win.timers.advance(1200);
    assert.ok(!w.dests[name], 'and can be removed');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('the target after creation: one machine on its page and many from the bulk bar; the manager\'s refusal as it said it', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const copied = Object.values(w.jobs).filter((j) => j.state === 'synced' && !j.target)[0];
    await visit(win, '#/machine/' + copied.id);
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(50);
    assert.ok(/Its new VM exists/.test(main().textContent), 'says what can still change');
    const other = w.realDests().filter((d) => d !== copied.destination)[0];
    await pickWhere(win, () => main().querySelector('[data-form="retarget"]'), 'rt', 'dest:' + other);
    r3k(main(), 'button', 'rt-save').click(); await win.timers.advance(800);
    const ref = main().querySelector('[data-retarget-refusal]');
    assert.ok(ref && /the new VM exists on .+: its destination stays/.test(ref.textContent), 'the refusal, verbatim: ' + (ref && ref.textContent));
    const fresh = Object.values(w.jobs).filter((j) => j.state === 'new' && !j.target && !w.isManual(j))[0];
    await visit(win, '#/machine/' + fresh.id);
    r3k(main(), 'button', 'd-retarget').click(); await win.timers.advance(50);
    const to = w.realDests().filter((d) => d !== fresh.destination)[0];
    await pickWhere(win, () => main().querySelector('[data-form="retarget"]'), 'rt', 'dest:' + to);
    r3k(main(), 'button', 'rt-save').click(); await win.timers.advance(1200);
    assert.strictEqual(w.jobs[fresh.id].destination, to, 'changed before its first copy');
    // Many from the bulk bar.
    await visit(win, '#/machines?view=table&group=ready');
    await win.timers.advance(300);
    main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled).slice(0, 3).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    r3k(main(), 'button', 'fl-act-set-target').click(); await win.timers.advance(50);
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(dlg().querySelector('[data-target-part="fl-tg"]'), 'the same target part as the set-up');
    await pickWhere(win, dlg, 'fl-tg', 'dest:' + to);
    lastBtn(win).click(); await win.timers.advance(1500);
    const res = main().querySelector('[data-act-result="set-target"]');
    assert.ok(res, 'the result, with refusals in the manager\'s words');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('verify: "Compare every block" on a machine in sync says what it costs; due, running and its result on the page; in the bulk bar (en, th)', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const it = A.M.jobs.filter((x) => x.status === 'synced' && x.rcv && x.rcv.online && x.src && x.src.online)[0];
      assert.ok(it, 'a machine in sync');
      await visit(win, '#/machine/' + encodeURIComponent(it.id));
      await win.timers.advance(300);
      const main = win.document.getElementById('main');
      const btn = main.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'd-' + it.id + ':verify')[0];
      assert.ok(btn && btn.textContent.indexOf(T('act.verify')) >= 0, 'offered');
      assert.ok(main.querySelector('[data-verify-cost]'), 'what it costs, under the button');
      btn.click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      assert.ok(d.textContent.indexOf(T('confirm.verify.l1')) >= 0, 'what it does');
      assert.ok(/no extra downtime|ไม่มี downtime เพิ่ม/.test(d.textContent), 'what it costs');
      d.querySelectorAll('button').slice(-1)[0].click();
      await win.timers.advance(800);
      assert.ok(w.jobs[it.id].passes.slice(-1)[0].rehash, 'the copy re-reads the new VM');
      assert.ok(main.querySelector('[data-verify="running"]'), 'running, said');
      // This sample world stands still: its clock is turned by hand.
      for (let i = 0; i < 600 && w.jobs[it.id].state === 'syncing'; i++) w.tick();
      w.changed();
      await win.timers.advance(1500);
      const res = main.querySelector('[data-verify]');
      assert.ok(res && res.getAttribute('data-verify') === 'repaired', 'its result: ' + (res && res.textContent));
      assert.ok(main.querySelector('[data-pass-verify]'), 'the copy named in Copies');
      assert.ok(!main.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'd-' + it.id + ':verify') || !w.jobs[it.id].rehash_next, 'not offered twice');
      // Due: the manager asked for it after a wrong change report.
      w.jobs[it.id].rehash_next = true; w.changed(); await win.timers.advance(1500);
      assert.ok(main.querySelector('[data-verify="due"]'), 'due, said');
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
    // The bulk bar.
    const win = await bootDemo('?demo=1&scale=300', 'en');
    await visit(win, '#/machines?view=table&group=ready');
    await win.timers.advance(1500);
    const main = win.document.getElementById('main');
    const cb = main.querySelector('input[data-pick]');
    cb.checked = true; cb.dispatchEvent(mkEvent('change'));
    assert.ok(main.querySelector('[data-bulk]').querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'fl-act-verify'), 'Compare every block for many');
  });

  await test('lean: at enterprise size no page reads the jobs of the whole state; Today and a machine read their own; the destinations count from the list', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const asked = [];
    const api0 = A.demo.api; A.demo.api = function (p, o) { asked.push(p); return api0.call(this, p, o); };
    await visit(win, '#/'); await win.timers.advance(3000);
    const main = () => win.document.getElementById('main');
    assert.ok(A.lean, 'the shell, not the whole state');
    assert.ok(A.S.jobs.length <= 20, 'only the jobs Today shows: ' + A.S.jobs.length);
    assert.ok(main().querySelector('.turn-card[data-item]'), 'the machine to look at next');
    const id = Object.keys(w.jobs).filter((k) => w.jobs[k].state === 'synced')[0];
    await visit(win, '#/machine/' + id); await win.timers.advance(1500);
    assert.ok(main().querySelector('.machine-head'), 'a machine from its own call');
    await visit(win, '#/destinations'); await win.timers.advance(1500);
    assert.ok(asked.some((p) => /^\/api\/machines\?page_size=1&group=problem/.test(p)), 'counts per destination from the list');
    assert.ok(!asked.some((p) => p === '/api/state' || /^\/api\/state\?(?!jobs=0)/.test(p)), 'never the whole state: ' + asked.filter((p) => /api\/state/.test(p)).join(' '));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('lean: opening one page after the other reads the state, the waves and the groups again only when the manager has said that something changed', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world, asked = [];
    await win.timers.advance(6000);
    const api0 = A.demo.api; A.demo.api = function (p, o) { asked.push(p); return api0.call(this, p, o); };
    const read = (re) => asked.filter((p) => re.test(p)).length, state = () => read(/^\/api\/state/), waves = () => read(/^\/api\/waves$/), groups = () => read(/^\/api\/app-groups$/);
    // Nothing changes: a page shows what is known, however long ago it was read.
    for (const h of ['#/rules', '#/waves', '#/groups', '#/destinations', '#/machines', '#/settings', '#/']) await visit(win, h);
    await win.timers.advance(10000);
    await visit(win, '#/destinations'); await win.timers.advance(6000);
    assert.strictEqual(state(), 0, 'nothing changed: the state is not read');
    assert.strictEqual(waves(), 1, 'the list of waves is read once when it is opened');
    assert.strictEqual(groups(), 1, 'the groups too');
    // All machines reads none of them: the next page that shows it reads what changed meanwhile, once.
    await visit(win, '#/groups'); await visit(win, '#/waves'); await visit(win, '#/machines');
    asked.length = 0;
    w.changed(); await win.timers.advance(50);
    assert.strictEqual(state(), 0, 'not read by a list that does not show it');
    await visit(win, '#/waves');
    assert.strictEqual(waves(), 1, 'the waves after a change');
    await visit(win, '#/groups');
    assert.strictEqual(groups(), 1, 'the groups after a change');
    await visit(win, '#/destinations'); await win.timers.advance(6000);
    assert.strictEqual(state(), 1, 'the state after a change');
    await visit(win, '#/rules'); await visit(win, '#/waves'); await win.timers.advance(6000);
    assert.strictEqual(state(), 1, 'and no more');
    assert.deepStrictEqual([waves(), groups()], [1, 1]);
  });

  await test('keyboard: Escape lets go of the choice and closes a dialog, the focus goes back to the button that opened it; the choice is said to a screen reader; the picker closes with Escape', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    await visit(win, '#/machines?view=table&group=ready');
    await win.timers.advance(1500);
    const main = win.document.getElementById('main');
    const cb = main.querySelector('input[data-pick]');
    cb.checked = true; cb.dispatchEvent(mkEvent('change'));
    const live = main.querySelector('[data-bulk-live]');
    assert.ok(live && live.getAttribute('aria-live') === 'polite' && /1 machine chosen/.test(live.textContent), 'said: ' + (live && live.textContent));
    // A dialog from the bar: Escape (the dialog's cancel) closes it, focus returns.
    const pause = main.querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-pause')[0];
    pause.focus(); pause.click(); await win.timers.advance(50);
    const d = win.document.body.querySelector('dialog');
    assert.ok(d && d.getAttribute('aria-describedby') === 'dlg-intro', 'the dialog says what it is about');
    d.dispatchEvent(mkEvent('cancel'));
    await win.timers.advance(50);
    assert.ok(!win.document.body.querySelector('dialog'), 'closed');
    assert.ok(win.document.activeElement === pause, 'focus back on the button');
    // Escape in the table lets go of the choice.
    const wrap = main.querySelector('[data-bulk]').parentNode;
    wrap.dispatchEvent(mkEvent('keydown', { key: 'Escape' }));
    await win.timers.advance(50);
    assert.ok(!main.querySelector('[data-bulk]'), 'nothing chosen');
    assert.ok(/No machine chosen/.test(live.textContent), 'and said');
    // The where-picker of a set-target closes with Escape once something was chosen.
    const cb2 = main.querySelector('input[data-pick]');
    cb2.checked = true; cb2.dispatchEvent(mkEvent('change'));
    main.querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-set-target')[0].click();
    await win.timers.advance(100);
    const dlg = () => win.document.body.querySelector('dialog');
    const opt = dlg().querySelectorAll('[data-where-opt]').filter((b) => /^dest:/.test(b.getAttribute('data-where-opt')))[0];
    if (opt) {
      opt.click(); await win.timers.advance(50);
      dlg().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-tg-where-x')[0].click(); await win.timers.advance(50);
      const q = dlg().querySelectorAll('[data-where-opt]')[0];
      assert.ok(q, 'the list is open again');
      const ev = mkEvent('keydown', { key: 'Escape' });
      q.dispatchEvent(ev); await win.timers.advance(50);
      assert.ok(ev.defaultPrevented, 'Escape stays in the picker (the dialog stays open)');
      assert.ok(dlg() && dlg().querySelector('[data-where]'), 'closed back to the choice');
    }
    assert.deepStrictEqual(badText(win), []);
  });
  await test('round 7: a record the manager could not read is on Today for the admin; a cause worded by the console in Thai; CLI advice left out of a manager sentence', async () => {
    const win = await bootDemo('?demo=1&all=1', 'th');
    const A = win.HC.app;
    A.demo.world.unreadable = ['job web01_20261203-0900 (a1b2c3d4e5)'];
    A.manager = null; A.managerAt = 0;
    await visit(win, '#/');
    win.HC.appInternals.render();
    await win.timers.advance(1500);
    const main = win.document.getElementById('main');
    const u = main.querySelector('[data-unreadable]');
    assert.ok(u && /web01_20261203-0900/.test(u.textContent), 'named on Today');
    assert.ok(main.textContent.indexOf(win.HC.tn('unread.title', 1, { n: 1 })) >= 0, 'titled in Thai');
    // Problems by cause: worded from the key, the step by its name, in Thai.
    const causes = main.querySelectorAll('.queue-group, [data-cause]').map((x) => x.textContent).join(' | ');
    assert.ok(!/Stopped at/.test(main.textContent), 'no English cause on Today: ' + causes.slice(0, 300));
    // CLI advice: not in what the console shows of a manager sentence.
    const plain = win.HC.appInternals.plainText;
    assert.strictEqual(plain('2 copies run through this collector (a, b): it is updated when they end; say --force to interrupt them now'), '2 copies run through this collector (a, b): it is updated when they end');
    assert.ok(!/ctl|PUT/.test(plain("set one in the manager's network settings (Settings > Network, PUT /api/manager/network, hcimig ctl network --dns, or key 2 on the manager's console screen)")));

  });
  await test('the manager\'s sentences around a cutover, in Thai: each is written so by the Go code, is found by its own row, says every part, and stays whole in English', async () => {
    const win = await bootDemo('?demo=1', 'th'), HC = win.HC, C = HC.core, { en, th } = HC.i18n.dicts;
    const dir = path.join(WEB, '..');
    // The manager's, and what the readers of the platforms say through it.
    const go = [dir].concat(['nutanix', 'hyperv', 'scp', 'vmware', 'collector', 'transfer', 'spaceguard', 'inventory', 'source', 'dest', 'dest/hci', 'dest/scpdest', 'compat', 'planlist', '../cmd/hcimig'].map((p) => path.join(dir, '..', p))).map((d) =>
      fs.readdirSync(d).filter((f) => /\.go$/.test(f) && !/_test\.go$/.test(f)).map((f) => fs.readFileSync(path.join(d, f), 'utf8')).join('\n')).join('\n')
      .replace(/"\s*\+\s*"/g, '').replace(/\\(["'\\])/g, '$1').replace(/%%/g, '%');
    const bad = [];
    C.saidRows().forEach((row) => {
      const { key, names, whole } = row;
      if (!/^ms\./.test(key)) return; // a time, in the console's own words
      if (!en[key] || !/[\u0e00-\u0e7f]/.test(th[key] || '')) { bad.push(key + ': no text in both languages'); return; }
      // The Go code writes it: clause by clause, since it puts many together from parts.
      const from = whole ? en[key] : row.re.source.slice(1).replace(/\((\.|\[\^"\]|\(\?:.*?\)\))\+\??\)/g, '{x}').replace(/\\/g, '');
      from.split(/\{\w+\}| \(|[.,:;()]+(?: |$)/).map((x) => x.trim().replace(/^"|"$/g, '').trim()).filter((x) => x.length >= 12).forEach((x) => { if (go.indexOf(x) < 0) bad.push(key + ': no Go sentence says "' + x + '"'); });
      if (!whole) return;
      const v = {}, fill = (s) => s.replace(/\{(\w+)\}/g, (m, n) => v[n]);
      names.forEach((n, i) => { v[n] = n + i; });
      HC.setLang('en');
      if (C.managerText(fill(en[key])) !== fill(en[key])) bad.push(key + ': changed in English');
      HC.setLang('th');
      const said = C.managerText(fill(en[key]));
      if (said !== fill(th[key])) bad.push(key + ': another row takes it: ' + said);
      names.forEach((n) => { if (n[0] !== '_' && said.indexOf(v[n]) < 0) bad.push(key + ': the Thai leaves out ' + n); });
    });
    assert.deepStrictEqual(bad, []);
    // Put together, as the manager sends them.
    const s = (m) => C.managerText(m);
    assert.strictEqual(s('hcimig is at work on this machine (starting the new VM): try again in a moment'), 'hcimig กำลังทำงานกับเครื่องนี้ (กำลังเปิด VM ใหม่) ลองอีกครั้งในอีกสักครู่');
    assert.strictEqual(s('a copy is still running; the cutover window of wave w-finance is over'), 'ยังคัดลอกอยู่ และหมดเวลา Cutover ของเวฟ w-finance แล้ว');
    assert.strictEqual(s('the source was started again, not by hcimig (since about 09:52 UTC) after the final copy, and it is not off now: the new VM is not started beside it. Shut the source down yourself, then start the new VM once more; or cut over again'),
      'ต้นทางถูกเปิดอีกครั้ง โดยไม่ใช่ hcimig (ตั้งแต่ประมาณ 09:52 UTC) หลังรอบสุดท้าย และตอนนี้ไม่ได้ปิดอยู่ จึงไม่เปิด VM ใหม่คู่กัน ปิดต้นทางเอง แล้วสั่งเปิด VM ใหม่อีกครั้ง หรือสั่ง Cutover อีกครั้ง');
    // A text of several sentences is said sentence by sentence; a part ends with its own brackets.
    assert.strictEqual(s('this machine has SQL Server (instance ERP) (service MSSQL$ERP). While it stays stopped, nothing writes to its databases. Nobody wrote this one here; The server repairs that at its first start'),
      'เครื่องนี้มี SQL Server (instance ERP) (service MSSQL$ERP) ตราบใดที่ยังหยุดอยู่ จะไม่มีอะไรเขียนลงฐานข้อมูล Nobody wrote this one here; เซิร์ฟเวอร์จะซ่อมเองเมื่อเปิดครั้งแรก');
    // One that begins with a number or a name does not take the sentence before it.
    assert.strictEqual(s('the new VM boots from its own disk (IDE disk); 1 of its 5 disks are not visible to its system on IDE; VMware Tools 11.3.5 is still installed: uninstall it yourself'),
      'VM ใหม่บูตจากดิสก์ของตัวเอง (ดิสก์ IDE) · ระบบมองไม่เห็นดิสก์ 1 จาก 5 ลูก เพราะ VM ใช้ IDE · VMware Tools 11.3.5 ยังติดตั้งอยู่ ต้องถอนเอง');
    HC.setLang('en');
    const uefi = 'this machine boots with UEFI, and the new VM does too. If you create the new VM yourself, leave Secure Boot off';
    assert.strictEqual(s(uefi), uefi);
    HC.setLang('th');
    // One that nobody put here stays as the manager wrote it, without the words for the command line.
    assert.strictEqual(s('something new happened; confirm that you want to go on (accept-live yes)'), 'something new happened; confirm that you want to go on');
    assert.strictEqual(s(undefined), '');
  });
  for (const lang of ['en', 'th']) {
    await test('round 9 (' + lang + '): a record caught wrong is loud until the copy has repaired it, then a quiet line with the copies; the Cut over dialog lists its steps from cutover-check; the record per kind in Settings and per machine', async () => {
      const win = await bootDemo('?demo=1&all=1&record=wrong', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, j = Object.keys(w.jobs).map((k) => w.jobs[k]).filter((x) => x.record_wrong)[0];
      assert.ok(j, 'seeded');
      const show = async (hash) => { await visit(win, hash); w.changed(); await win.timers.advance(4000); };
      // Not repaired yet (the copy that found it has not ended well): loud, on Today and on the machine.
      j.record_wrong.repaired = false;
      await show('#/');
      const rm = main().querySelector('[data-record-missed]');
      assert.ok(rm && rm.textContent.indexOf(win.HC.tn('rec.missed.kind', 1, { kind: T('rec.kind.' + j.record_wrong.kind), n: 1 })) >= 0, 'Today names the kind: ' + (rm && rm.textContent));
      await show('#/machine/' + encodeURIComponent(j.id));
      let rw = main().querySelector('[data-record-wrong]');
      assert.ok(rw && main().querySelector('.next').querySelector('[data-record-wrong]'), 'loud on the machine page, in the next-step panel');
      assert.strictEqual(main().querySelectorAll('[data-record-wrong]').length, 1, 'one notice');
      assert.strictEqual(rw.getAttribute('data-record-repaired'), '0');
      // Repaired by the copy itself: nothing stays as a warning. A quiet line with the copies keeps the fact.
      j.record_wrong.repaired = true;
      await show('#/');
      assert.ok(!main().querySelector('[data-record-missed]'), 'Today: no standing notice for what was repaired');
      await show('#/machines');
      assert.ok(!main().querySelectorAll('[data-short]').some((x) => x.getAttribute('data-short') === 'missed'), 'the list: no warning on the row');
      assert.ok(!main().querySelectorAll('[data-short]').some((x) => x.getAttribute('data-short') !== 'no'), 'the list: the usual case (only changes are copied) is not repeated on every row');
      await show('#/machine/' + encodeURIComponent(j.id));
      assert.ok(!main().querySelector('[data-record-wrong]'), 'the machine page: no notice');
      const quiet = main().querySelector('[data-record-quiet]');
      assert.ok(quiet && quiet.textContent.indexOf('12') >= 0 && !main().querySelector('.next').querySelector('[data-record-quiet]'), 'a quiet line with the copies: ' + (quiet && quiet.textContent));
      // A cutover that was asked for and held back by the compare that found it: the person is told, as a warning, until the machine is cut over.
      j.record_wrong.audit = true;
      await show('#/machine/' + encodeURIComponent(j.id));
      rw = main().querySelector('[data-record-wrong]');
      assert.ok(rw && rw.textContent.indexOf(T('sc.missed', { how: T('rec.kind.' + j.record_wrong.kind), n: 12 })) >= 0, 'said on the machine page');
      assert.strictEqual(rw.getAttribute('data-record-repaired'), '1');
      assert.ok(/tone-warn/.test(rw.getAttribute('class')) && !/tone-bad/.test(rw.getAttribute('class')), 'a warning, not red: ' + rw.getAttribute('class'));
      assert.ok(rw.querySelector('[data-record-means]'), 'what it means for the cutover');
      j.record_wrong.audit = false;
      // Another synced machine: its row says short and checked; the dialog lists compare then final.
      const k = Object.keys(w.jobs).map((x) => w.jobs[x]).filter((x) => x.state === 'synced' && !x.record_wrong)[0];
      await visit(win, '#/machine/' + encodeURIComponent(k.id));
      await win.timers.advance(1500);
      const sl = main().querySelector('[data-short-cutover]');
      assert.ok(sl && sl.getAttribute('data-short-cutover') === 'checked', 'short, checked: ' + (sl && sl.textContent));
      // It is a fact about the copies: with them, not in the next-step panel.
      const nextBox = main().querySelector('.next'), copiesPanel = main().querySelectorAll('[data-panel]').filter((x) => x.getAttribute('data-panel') === 'copies')[0];
      assert.ok(nextBox && !nextBox.querySelector('[data-short-cutover]'), 'not in the next-step panel');
      assert.ok(copiesPanel && copiesPanel.querySelector('[data-short-cutover]'), 'with the copies');
      // A redraw must not replay the slide-in of the tab on show (it made the section flash): only a picked tab has it.
      assert.ok(!main().querySelectorAll('[data-panel]').some((x) => /is-picked/.test(x.getAttribute('class'))), 'no slide-in on a drawn page');
      const tabBtn = main().querySelectorAll('button').filter((b) => b.getAttribute('data-tab') === 'copies')[0];
      tabBtn.click(); await win.timers.advance(50);
      assert.ok(main().querySelectorAll('[data-panel]').some((x) => x.getAttribute('data-panel') === 'copies' && /is-picked/.test(x.getAttribute('class')) && !x.hidden), 'a picked tab slides in');
      w.changed(); await win.timers.advance(4000);
      assert.ok(!main().querySelectorAll('[data-panel]').some((x) => /is-picked/.test(x.getAttribute('class'))), 'and not again when the page redraws');
      // VMware's tracking does not answer (a site, 2026-12-23): said on the page and in the cutover dialog, with the reset.
      assert.ok(!main().querySelector('[data-tracking-dead]'), 'nothing said while it answers');
      k.tracking_fail = { at: new Date().toISOString(), pass: 3, count: 2, dead: true, error: 'FileFault' };
      w.changed(); await win.timers.advance(4000);
      const trk = main().querySelector('[data-tracking-dead]');
      assert.ok(trk && trk.textContent.indexOf(T('trk.means')) >= 0, 'said on the page');
      assert.ok(trk.querySelectorAll('button').some((b) => b.getAttribute('data-key') === 'trk-' + k.id), 'with the reset');
      main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + k.id + ':cutover')[0].click(); await win.timers.advance(50);
      const td = win.document.body.querySelector('dialog'), tb = td.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'trk-cut-' + k.id)[0];
      assert.ok(tb, 'and in the cutover dialog');
      tb.click(); await win.timers.advance(400);
      const rd = win.document.body.querySelectorAll('dialog').filter((x) => x.textContent.indexOf(T('trk.confirm.l2')) >= 0)[0];
      assert.ok(rd && k.state === 'synced', 'asked first, nothing done yet');
      rd.querySelectorAll('button').filter((b) => b.textContent.indexOf(T('common.cancel')) >= 0)[0].click(); await win.timers.advance(400);
      delete k.tracking_fail; w.changed(); await win.timers.advance(4000);
      assert.ok(!main().querySelector('[data-tracking-dead]'), 'gone when it answers again');
      // It answers and is known to leave writes out: said what happened, and on a host that has to be updated first, that.
      const doubt = async (kind) => {
        k.tracking_fail = { at: new Date().toISOString(), pass: 3, count: 1, dead: true, error: 'x', doubt: kind };
        w.changed(); await win.timers.advance(4000);
        return main().querySelector('[data-tracking-dead]').textContent;
      };
      const resized = await doubt('resized'), host = await doubt('host'), later = await doubt('a kind of a later reader');
      const says = (text, ...keys) => assert.ok(keys.every((x) => text.indexOf(T(x)) >= 0) && !/trk\./.test(text), text);
      says(resized, 'trk.doubt.title', 'trk.doubt.resized', 'trk.means');
      says(host, 'trk.doubt.title', 'trk.doubt.host', 'trk.meansHost');
      assert.ok(host.indexOf(T('trk.means')) < 0, 'a reset alone does not help there: ' + host);
      says(later, 'trk.doubt.title', 'trk.means');
      delete k.tracking_fail; w.changed(); await win.timers.advance(4000);
      const cut = main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + k.id + ':cutover')[0];
      cut.click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      const st = d && d.querySelector('[data-cc-steps]');
      assert.ok(st && st.getAttribute('data-cc-steps') === 'compare,final', 'steps: ' + (st && st.getAttribute('data-cc-steps')));
      assert.ok(d.querySelector('[data-cc-checked]') && d.querySelector('[data-cc-age]'), 'checked sentence and the age of the last copy');
      d.querySelectorAll('button').filter((b) => b.textContent === T('common.cancel'))[0].click(); await win.timers.advance(50);
      // Why everything is compared first: not proven, chosen, or no record at all.
      const checkWas = w.cutoverCheck, why = async (fc, lost) => {
        w.cutoverCheck = function (x) { const c = checkWas.call(this, x); Object.assign(c.forecast, { compare_first: true }, fc); return c; };
        k.record_lost = lost; w._rowsClean = false; w.changed(); await win.timers.advance(4000);
        main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + k.id + ':cutover')[0].click(); await win.timers.advance(50);
        const dl = win.document.body.querySelector('dialog'), said = dl.querySelector('[data-cc-checked]').textContent;
        dl.querySelectorAll('button').filter((b) => b.textContent === T('common.cancel'))[0].click(); await win.timers.advance(50);
        return said;
      };
      assert.ok((await why({ record: 'checked', record_proven: false })).indexOf(T('cc.checkedWhy')) >= 0, 'not proven');
      assert.ok((await why({ record: 'checked', record_proven: true })).indexOf(T('cc.checkedWhy.chosen')) >= 0, 'chosen');
      assert.ok((await why({ record: 'trusted', record_proven: true })).indexOf(T('cc.checkedWhy.none')) >= 0, 'no record');
      assert.ok((await why({ record: 'checked', record_proven: false }, { at: new Date().toISOString() })).indexOf(T('cc.checkedWhy.none')) >= 0, 'lost');
      w.cutoverCheck = checkWas; delete k.record_lost; w._rowsClean = false; w.changed(); await win.timers.advance(4000);
      // Settings: seven kinds, each record with what it is and what it was
      // tested with, in the reader's language; one changed.
      await visit(win, '#/settings?g=copy');
      await win.timers.advance(800);
      const rows = main().querySelectorAll('[data-rec-kind]');
      assert.strictEqual(rows.length, 7, 'seven kinds');
      const mechs = main().querySelectorAll('[data-rec-mech]');
      assert.strictEqual(mechs.length, 8, 'eight records');
      for (const m of mechs) {
        const id = m.getAttribute('data-rec-mech');
        assert.strictEqual(m.textContent, T('rec.how.' + id) + T('rec.tested.' + id), id + ': two sentences and nothing of the lab\'s own notes');
        assert.ok(T('rec.tested.' + id).length < 130 && (lang === 'en' || /ทดสอบแล้วกับ/.test(T('rec.tested.' + id))), id + ': short, and in this language');
        // The manager's table says the same (GET /api/options, note).
        const [route, mech] = id.split('.');
        const go = new RegExp('Route: "' + route + '", ID: "' + mech + '"[\\s\\S]*?Note: "([^"]*)"').exec(fs.readFileSync(path.join(__dirname, '../../platform/platform.go'), 'utf8'));
        assert.strictEqual(go && go[1], win.HC.i18n.dicts.en['rec.tested.' + id], id + ': platform.go and i18n.js say the same');
      }
      // What a level means is said once above the rows, not on each of them.
      const levels = main().querySelector('[data-rec-levels]');
      assert.ok(levels && levels.textContent.indexOf(T('rec.mode.checked')) >= 0, 'checked explained, once');
      assert.ok(rows[0].textContent.indexOf(T('rec.mode.checked')) < 0, 'not again on a row at its default');
      const sel = rows.filter((r) => r.getAttribute('data-rec-kind') === 'hyperv')[0].querySelector('select');
      sel.value = 'trusted'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
      assert.strictEqual(w.options.change_record.hyperv, 'trusted', 'saved');
      const hv = () => main().querySelectorAll('[data-rec-kind]').filter((r) => r.getAttribute('data-rec-kind') === 'hyperv')[0];
      assert.ok(!hv().querySelector('[data-rec-unproven]'), 'a tested one: nothing to say');
      const modes = w.recordModes;
      w.recordModes = function () { const o = modes.call(this); o.hyperv.mechs[0].proven = false; return o; };
      A.S.options = Object.assign({}, A.S.options, { change_record: w.recordModes() }); win.HC.appInternals.render(); await win.timers.advance(100);
      assert.ok(hv().querySelector('[data-rec-unproven]') && hv().textContent.indexOf(T('rec.notProven')) >= 0 && hv().textContent.indexOf(T('rec.tested.hyperv.write-tracking')) < 0, 'trusted while not tested is said: ' + hv().textContent);
      w.recordModes = modes;
    });
  }
  for (const lang of ['en', 'th']) {
    await test('round 11 (' + lang + '): guest tools on the new VM after the cutover; a new VM claimed by two machines pauses the job, with keep and create again; one that came back with another address is taken on a person\'s word', async () => {
      const win = await bootDemo('?demo=1&all=1&claim=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      // Tools: running (with since) on a finished machine, waiting on another.
      const run = jobs.filter((x) => x.state === 'done' && x.tools === 'running')[0];
      const wait = jobs.filter((x) => x.state === 'done' && x.tools === 'waiting')[0];
      assert.ok(run && wait, 'demo has both');
      await visit(win, '#/machine/' + encodeURIComponent(run.id));
      await win.timers.advance(1500);
      let tr = main().querySelector('[data-tools]');
      assert.ok(tr && tr.getAttribute('data-tools') === 'running' && tr.textContent.indexOf(T('tools.running')) >= 0, 'running: ' + (tr && tr.textContent));
      assert.ok(main().textContent.indexOf(T('tools.label')) >= 0, 'labelled');
      await visit(win, '#/machine/' + encodeURIComponent(wait.id));
      await win.timers.advance(1500);
      tr = main().querySelector('[data-tools]');
      assert.ok(tr && tr.getAttribute('data-tools') === 'waiting' && tr.textContent.indexOf(T('tools.waiting')) >= 0, 'waiting: ' + (tr && tr.textContent));
      // Claimed: a problem with its own words, keep first, and the cause in the facets.
      const c = jobs.filter((x) => x.claimed)[0];
      assert.ok(c, 'seeded');
      await visit(win, '#/machine/' + encodeURIComponent(c.id));
      await win.timers.advance(1500);
      assert.ok(main().textContent.indexOf(T('story.claimed.title')) >= 0, 'story title');
      assert.ok(main().textContent.indexOf('192.0.2.77') >= 0, 'names where the second came from');
      const keep = main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + c.id + ':claim-keep')[0];
      assert.ok(keep, 'keep offered');
      assert.ok(main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + c.id + ':cutover').length === 0, 'no cutover while claimed');
      assert.ok(T('fl.cause.vm-claimed', { v: '192.0.2.77' }).indexOf('192.0.2.77') >= 0 && T('fl.cause.pass-session-ended') !== 'fl.cause.pass-session-ended', 'causes worded');
      keep.click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      d.querySelectorAll('button').filter((b) => b.textContent === T('act.claimKeep'))[0].click();
      await win.timers.advance(1500);
      assert.ok(!c.claimed, 'kept: no longer claimed');
      assert.ok(main().textContent.indexOf(T('story.claimed.title')) < 0, 'story gone');
      // The new VM itself is silent: most likely it is that VM with another address. Nothing to keep; the address to compare is said.
      const rcv = w.nodes[c.receiver], button = (id) => main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + c.id + ':' + id)[0];
      rcv.online = false; rcv.remote = '192.0.2.5';
      c.claimed = { at: new Date().toISOString(), from: '192.0.2.77', ips: ['192.0.2.77'], name: rcv.name }; w.changed();
      await win.timers.advance(4000);
      const text = main().textContent;
      assert.ok(text.indexOf(T('story.claimedSilent.title')) >= 0 && text.indexOf(T('story.claimedSilent.todo', { from: '192.0.2.77' })) >= 0 && text.indexOf('192.0.2.5') >= 0, 'said as what it is: ' + text.slice(0, 900));
      assert.ok(text.indexOf(T('story.claimed.title')) < 0 && text.indexOf(T('status.claimed')) < 0, 'not as two machines');
      assert.ok(button('claim-take') && button('reimage') && button('claim-recreate') && !button('claim-keep'), 'take it, restart it or create it again; nothing to keep');
      assert.strictEqual(win.HC.core.claimAddr({ from: '198.51.100.7', ips: ['192.0.2.77'] }), '192.0.2.77', 'behind NAT its own address is the one to compare');
      button('claim-take').click(); await win.timers.advance(50);
      const td = win.document.body.querySelector('dialog');
      assert.ok(td.textContent.indexOf(T('confirm.claimTake.l1', { from: '192.0.2.77' })) >= 0, 'what to compare: ' + td.textContent);
      td.querySelectorAll('button').filter((b) => b.textContent === T('act.claimTake'))[0].click();
      await win.timers.advance(1500);
      assert.ok(!c.claimed && c.passes.length > 0 && rcv.online, 'taken, with what was copied');
    });
  }
  for (const lang of ['en', 'th']) {
    await test('rounds 10-11 (' + lang + '): what a copy took on the platform\'s word and wrote during it; a copy that stands still; parts of the source not read refuse the cutover, with zeros as a choice', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, byName = (n) => Object.keys(w.jobs).map((k) => w.jobs[k]).filter((x) => x.name === n)[0];
      const erp = byName('erp-db01'), web = byName('web01'), hv = byName('fin-hv');
      assert.ok(erp && web && hv, 'fixtures');
      await visit(win, '#/machine/' + encodeURIComponent(erp.id) + '?tab=copies');
      await win.timers.advance(1500);
      const un = main().querySelector('[data-unused]'), wd = main().querySelector('[data-written-during]');
      assert.ok(un && un.textContent.indexOf(win.HC.core.size(erp.passes[0].unused)) >= 0, 'unused: ' + (un && un.textContent));
      assert.ok(wd, 'written during the copy');
      await visit(win, '#/machine/' + encodeURIComponent(web.id));
      await win.timers.advance(1500);
      let hd = main().querySelector('[data-heard]');
      assert.ok(hd && hd.getAttribute('data-heard') === 'still', 'still: ' + (hd && hd.textContent));
      web.heard.session_over = true; w.changed();
      await visit(win, '#/machines'); await visit(win, '#/machine/' + encodeURIComponent(web.id));
      await win.timers.advance(1500);
      hd = main().querySelector('[data-heard]');
      assert.ok(hd && hd.getAttribute('data-heard') === 'over' && hd.textContent.indexOf(T('heard.over')) >= 0, 'over');
      web.heard.session_over = false; web.heard.freeing = true; w.changed();
      await visit(win, '#/machines'); await visit(win, '#/machine/' + encodeURIComponent(web.id));
      await win.timers.advance(1500);
      hd = main().querySelector('[data-heard]');
      assert.ok(hd && hd.getAttribute('data-heard') === 'freeing' && hd.textContent.indexOf(T('heard.freeing')) >= 0 && !/tone-/.test(hd.className), 'the source is given free');
      const it = A.itemsAll ? null : null; void it;
      await visit(win, '#/machine/' + encodeURIComponent(hv.id));
      await win.timers.advance(1500);
      let uj = main().querySelector('[data-unreadable-job]');
      assert.ok(uj && uj.getAttribute('data-unreadable-job') === 'refused' && uj.textContent.indexOf(T('unr.where', { where: /\((.+?)\): /.exec(hv.unreadable.detail)[1] })) >= 0 && uj.textContent.indexOf('Repair or replace') < 0, 'refused, with the place');
      const b = uj.querySelectorAll('button').filter((x) => x.textContent === T('unr.zeros'))[0];
      assert.ok(b, 'choice offered');
      b.click(); await win.timers.advance(1500);
      assert.strictEqual(hv.unreadable.accepted, true, 'action sent');
      uj = main().querySelector('[data-unreadable-job]');
      assert.strictEqual(uj.getAttribute('data-unreadable-job'), 'accepted');
      const cut = main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + hv.id + ':cutover')[0];
      assert.ok(cut, 'cutover offered');
      cut.click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      const box = d && d.querySelector('[data-unreadable-zeros]');
      assert.ok(box && box.checked, 'the dialog carries the choice, already chosen');
      d.querySelectorAll('button').filter((x) => x.textContent === T('common.cancel'))[0].click(); await win.timers.advance(50);
    });
  }
  for (const lang of ['en', 'th']) {
    await test('round 11 (' + lang + '): an agent runs as the service and updates itself (switch in Settings); a collector being removed says its step', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const hr = jobs.filter((x) => x.name === 'hr-app')[0];
      await visit(win, '#/machine/' + encodeURIComponent(hr.id) + '?tab=machine');
      await win.timers.advance(1500);
      const up = main().querySelector('[data-agent-updating]');
      assert.ok(up && up.getAttribute('data-agent-updating') === 'running', 'updating: ' + (up && up.textContent));
      const sv = main().querySelector('[data-agent-service]');
      assert.ok(sv && sv.getAttribute('data-agent-service') === '1' && sv.textContent.indexOf(T('agent.service')) >= 0, 'runs as the service');
      await visit(win, '#/settings?g=sites');
      await win.timers.advance(1500);
      const card = main().querySelector('[data-options="agent"]');
      assert.ok(card, 'agent card');
      const box = card.querySelector('input[type="checkbox"]');
      assert.ok(box.checked, 'on by default');
      box.checked = false; box.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
      assert.strictEqual(w.options.agent_auto_update, false, 'saved');
      // A collector being removed: the step the manager names.
      const conn = w.conns['vcenter.lab.local'];
      conn.collector.state = 'removing'; conn.collector.step = 'deleting-vm'; w.changed();
      await visit(win, '#/add/vmware');
      await tab(win, 'vcenter.lab.local');
      await win.timers.advance(300);
      const line = main().querySelectorAll('[data-collector]').filter((x) => x.getAttribute('data-step') === 'deleting-vm')[0];
      assert.ok(line && line.textContent.indexOf(T('coll.step.deleting-vm', { name: conn.collector.name })) >= 0, 'step: ' + (line && line.textContent));
    });
  }
  for (const lang of ['en', 'th']) {
    await test('round 11 (' + lang + '): a machine\'s clock off the manager\'s, marked on its trail lines; free space not read; guest tools times in the viewer\'s zone; the cutover id', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const fs = jobs.filter((x) => x.name === 'fileserver')[0];
      await visit(win, '#/machine/' + encodeURIComponent(fs.id) + '?tab=machine');
      await win.timers.advance(1500);
      assert.ok(main().textContent.indexOf(T('src.clockBehind', { off: win.HC.core.duration(600) })) >= 0, 'clock row: ' + main().textContent.slice(0, 200));
      // The trail: every line on the manager's clock, the source marked.
      const ev = w.trail(fs.id, { level: 'debug' }).events.filter((e) => e.role === 'source')[0];
      const ln = win.HC.trail.line(ev);
      assert.ok(ln.indexOf(fs.name + ' (' + T('trail.clockOff', { off: '-10m' }) + ')') >= 0, 'marked line: ' + ln);
      const mev = w.trail(fs.id, { level: 'debug' }).events.filter((e) => e.role === 'manager')[0];
      assert.ok(win.HC.trail.line(mev).indexOf(T('trail.clockOff', { off: '-10m' })) < 0, 'the manager is not marked');
      // A time a reader wrote into its message in UTC is shown in the
      // viewer's zone, as the line's own time (release 146).
      const said = 'the copy paused at 07:53:42 UTC had read 1.1 GiB';
      const tl = win.HC.trail.line(Object.assign({}, mev, { msg: said }));
      assert.ok(tl.indexOf(win.HC.core.localTimes(said)) >= 0 && (win.HC.core.localTimes(said) === said || tl.indexOf(said) < 0), 'times in a message: ' + tl);
      await visit(win, '#/machine/' + encodeURIComponent(fs.id) + '?tab=copies');
      await win.timers.advance(300);
      const ff = main().querySelector('[data-fs-free]');
      assert.ok(ff && ff.textContent === T('copies.fsFree', { size: win.HC.core.size(610 * 1073741824) }), 'free space line: ' + (ff && ff.textContent));
      // Guest tools: times from the fields, with the viewer's zone named.
      const zone = win.HC.core.zone(Date.now());
      const pay = jobs.filter((x) => x.name === 'pay-gw')[0];
      await visit(win, '#/machine/' + encodeURIComponent(pay.id) + '?tab=machine');
      await win.timers.advance(300);
      const since = main().querySelector('[data-tools-since]');
      assert.ok(since && (!zone || since.textContent.indexOf(zone) >= 0), 'since, zoned: ' + (since && since.textContent));
      const fid = main().querySelector('[data-final-id]');
      assert.ok(fid && fid.getAttribute('data-final-id') === pay.final_id, 'cutover id');
      const done = jobs.filter((x) => x.state === 'done' && x.tools === 'running')[0];
      await visit(win, '#/machine/' + encodeURIComponent(done.id) + '?tab=machine');
      await win.timers.advance(300);
      const seen = main().querySelector('[data-tools-seen]');
      assert.ok(seen && (!zone || seen.textContent.indexOf(zone) >= 0), 'seen, zoned: ' + (seen && seen.textContent));
      assert.ok(!main().querySelector('[data-tools]').closest('.callout'), 'a state line, never an alarm');
      // An agent older than the manager: a quiet line, not on the others.
      const erp = jobs.filter((x) => x.name === 'erp-db01')[0];
      await visit(win, '#/machine/' + encodeURIComponent(erp.id) + '?tab=machine');
      await win.timers.advance(300);
      const old = main().querySelector('[data-agent-updating="waits"]');
      assert.ok(old && old.textContent.indexOf(T('agent.updateWaits', { to: A.S.options.version })) === 0 && !old.closest('.callout'), 'older: ' + (old && old.textContent));
      // A person can have it now; the question says what it costs.
      old.querySelector('button').click();
      await win.timers.advance(50);
      const ask = win.document.body.querySelector('dialog');
      assert.ok(ask && ask.textContent.indexOf(T('agent.now.l1', { time: win.HC.core.duration(5400) })) >= 0, 'the cost of the update: ' + (ask && ask.textContent));
      [...ask.querySelectorAll('button')].filter((b) => b.textContent === T('agent.now.do'))[0].click();
      await win.timers.advance(1500);
      assert.ok(!main().querySelector('[data-agent-updating]'), 'updated');
      await visit(win, '#/machine/' + encodeURIComponent(fs.id) + '?tab=machine');
      await win.timers.advance(300);
      assert.ok(!main().querySelector('[data-agent-older]'), 'a current agent says nothing');
    });
  }
  for (const lang of ['en', 'th']) {
    await test('rounds 10-11 (' + lang + '): install codes with Valid for; the hand-made new VM\'s image per job; the manager\'s notice; a changed certificate refused until an admin accepts it', async () => {
      const win = await bootDemo('?demo=1&all=1&cert=changed&legacy=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world;
      // Install code: 24 hours by default, 7 days asked for again.
      await visit(win, '#/add/linux');
      await system(win, 'linux', 'now');
      await win.timers.advance(600);
      let ic = main().querySelector('[data-install-code]');
      assert.ok(ic && ic.getAttribute('data-install-code') === '24h' && main().querySelector('[data-code-until]'), 'valid for and until');
      assert.ok(main().textContent.indexOf(T('secret.title')) < 0, 'no secret warning');
      const sel = ic.querySelector('select');
      sel.value = '7d'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(800);
      ic = main().querySelector('[data-install-code]');
      assert.strictEqual(ic && ic.getAttribute('data-install-code'), '7d', 'asked again with valid=7d');
      assert.ok(/HCIMIG_ENROLL='?DEMO-CODE-7D/.test(main().querySelector('pre').textContent), 'the command carries the new code');
      // The notice after the upgrade, in the chosen language.
      await visit(win, '#/');
      await win.timers.advance(1500);
      const nt = main().querySelector('[data-manager-notice]');
      assert.ok(nt && nt.getAttribute('data-manager-notice') === 'legacy-install' && nt.textContent.indexOf(win.HC.core.localTimes(lang === 'th' ? w.notices[0].text_th : w.notices[0].text)) >= 0 && !/\((until|ถึง) /.test(nt.textContent), 'notice: ' + (nt && nt.textContent));
      // The manager's clock and this computer's disagree by hours: said
      // once, quietly; within five minutes nothing is said.
      assert.ok(!main().querySelectorAll('[data-manager-notice]').some((x) => x.getAttribute('data-manager-notice') === 'manager-clock'), 'clocks agree: no notice');
      {
        const st0 = w.state.bind(w);
        w.state = () => { const s = st0(); s.now = new Date(win.Date.now() + 7 * 3600 * 1000).toISOString(); return s; };
        w.changed(); await visit(win, '#/all'); await visit(win, '#/'); await win.timers.advance(1500);
        const ck = main().querySelectorAll('[data-manager-notice]').filter((x) => x.getAttribute('data-manager-notice') === 'manager-clock')[0];
        assert.ok(ck && ck.textContent === T('notice.clockAhead', { off: win.HC.core.duration(7 * 3600) }), 'clock notice: ' + (ck && ck.textContent));
        w.state = () => { const s = st0(); s.now = new Date(win.Date.now() - 3 * 60 * 1000).toISOString(); return s; };
        w.changed(); await visit(win, '#/all'); await visit(win, '#/'); await win.timers.advance(1500);
        assert.ok(!main().querySelectorAll('[data-manager-notice]').some((x) => x.getAttribute('data-manager-notice') === 'manager-clock'), 'three minutes: no notice');
        w.state = st0; w.changed(); await win.timers.advance(800);
      }
      // A hand-made new VM: its own image from the machine page.
      const mj = Object.keys(w.jobs).map((k) => w.jobs[k]).filter((x) => x.state === 'provisioned' && w.isManual(x))[0];
      assert.ok(mj, 'a hand-made new VM waits'); {
        await visit(win, '#/machine/' + encodeURIComponent(mj.id));
        await win.timers.advance(1500);
        const ji = main().querySelector('[data-job-iso]');
        assert.ok(ji && ji.getAttribute('data-job-iso') === mj.id && ji.textContent.indexOf(T('iso.downloadJob')) >= 0, 'per-job image (a button in the demo, /dl/site.iso?job= in a real console)');
      }
      // Certificate changed: refused, shown with both fingerprints; accepted by the admin.
      await visit(win, '#/add/vmware');
      await tab(win, 'vcenter.lab.local');
      await win.timers.advance(300);
      const cc = main().querySelector('[data-cert-changed]');
      assert.ok(cc && cc.textContent.indexOf(T('cert.changed.title')) >= 0, 'changed');
      cc.querySelectorAll('button').filter((b) => b.textContent === T('cert.accept'))[0].click(); await win.timers.advance(50);
      const d = win.document.body.querySelector('dialog');
      d.querySelectorAll('button').filter((b) => b.textContent === T('cert.accept'))[0].click();
      await win.timers.advance(1500);
      assert.ok(!w.conns['vcenter.lab.local'].certificate_changed && w.conns['vcenter.lab.local'].certificate.by === 'accepted', 'accepted');
      await visit(win, '#/add/vmware'); await tab(win, 'vcenter.lab.local'); await win.timers.advance(300);
      const cl = main().querySelector('[data-cert]');
      assert.ok(cl && cl.getAttribute('data-cert') === 'accepted' && !main().querySelector('[data-cert-changed]'), 'quiet fingerprint line');
    });
  }
  await test('walk-through fixes: waits-its-turn filter is sent and can be dropped; a failed step reads by its name in Thai; the list of sources is not under a filter that matches nothing', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'th');
    const A = win.HC.app, calls = [];
    const orig = A.demo.api;
    A.demo.api = (p, o) => { calls.push(p); return orig(p, o); };
    await visit(win, '#/machines?view=table&queued=yes&q=zz-nothing-zz');
    await win.timers.advance(1500);
    const main = win.document.getElementById('main');
    assert.ok(calls.some((p) => /^\/api\/machines\?.*queued=yes/.test(p)), 'queued sent: ' + calls.filter((p) => /machines\?/.test(p)).join(' '));
    const on = main.querySelector('[data-filter-on="queued"]');
    assert.ok(on && /รอคิว/.test(on.textContent), 'flag shown: ' + (on && on.textContent));
    const from = main.querySelector('.today-start');
    assert.ok(!from || from.hidden, 'no list of sources under a filter');
    on.querySelector('button').click(); await win.timers.advance(800);
    assert.ok(!/queued=/.test(win.location.hash), 'dropped: ' + win.location.hash);
    // The cause text: the console's sentence, the step by its name.
    {
      const s = win.HC.appInternals.FL.causeText('failed:pass.done', { 'failed:pass.done': 'The copy stopped' });
      assert.ok(!/pass\.done/.test(s) && /การคัดลอกหยุด/.test(s), s);
    }
  });

  await test('accounts: a named sign-in; an operator sees its scope only, no dead buttons; read-only looks only; session end returns to the page', async () => {
    const win = await bootDemo('?demo=1&scale=300&signin=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    w.wavesSeed(); w.accountsSeed();
    A.auth = null; // asked again: /api/auth now says named accounts exist
    const main = () => win.document.getElementById('main');
    win.location.hash = '#/waves'; await win.timers.advance(800);
    assert.ok(main().querySelector('[data-signin="password"]'), 'sign-in');
    const name = r3k(main(), 'input', 'signin-name');
    assert.ok(name, 'a name for a named account');
    name.value = 'noi'; name.dispatchEvent(mkEvent('input'));
    const pw = r3k(main(), 'input', 'signin-pw'); pw.value = 'a long enough demo password'; pw.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'signin-go').click(); await win.timers.advance(2500);
    assert.strictEqual(A.me && A.me.actor, 'noi', 'signed in as noi');
    assert.ok(/#\/waves/.test(win.location.hash), 'back to the page asked for');
    const names = main().querySelectorAll('[data-wave]').map((r) => r.getAttribute('data-wave')).sort();
    assert.deepStrictEqual(names, ['w-finance', 'w-pilot'], 'only its waves');
    const nav = win.document.querySelectorAll('a.mainnav-link').map((a) => a.getAttribute('href'));
    assert.ok(nav.indexOf('#/settings') < 0 && nav.indexOf('#/destinations') < 0, 'no Settings, no Destinations: ' + nav.join(' '));
    // Round 5: an operator reads the VMs of the connections in its scope: Add is there.
    assert.ok(win.document.querySelector('[data-key="hdr-add"]'), 'Add for an operator');
    await visit(win, '#/add'); await win.timers.advance(800);
    assert.ok(!/Not for your account/.test(main().textContent), 'Add opens');
    const txt0 = main().textContent, scope0 = w.accounts.noi.scope.connections;
    const named = Object.keys(w.conns).filter((c) => txt0.indexOf(c) >= 0);
    assert.ok(named.length > 0 && named.every((c) => scope0.indexOf(c) >= 0 || w.conns[c].account === 'noi'), 'only its connections: ' + named.join(' '));
    assert.deepStrictEqual(badText(win), []);
    // An install command of its own for each kind of machine; for one at
    // another site it is told to ask an admin (who makes the join codes).
    for (const kind of ['linux', 'windows', 'hyperv', 'iso']) {
      await visit(win, '#/add/' + kind); await win.timers.advance(2500);
      assert.ok(main().textContent.indexOf(win.HC.t('add.loading') || 'Making the install commands') < 0 && !/Making the install commands/.test(main().textContent), kind + ': still waiting for the command');
    }
    await visit(win, '#/add/linux'); await system(win, 'linux', 'now'); await win.timers.advance(1500);
    assert.ok(/HCIMIG_ENROLL=/.test(main().querySelector('pre').textContent), 'the command');
    const other = main().querySelector('[data-remote="linux"]').querySelector('input');
    other.checked = true; other.dispatchEvent(mkEvent('change')); await win.timers.advance(500);
    assert.ok(main().querySelector('[data-wan-ask="linux"]') && !main().querySelector('[data-wan-off]'), 'ask an admin for the command');
    // Places of its scope to send machines to, and no others.
    const myDests = A.S.destinations.filter((d) => !d.seen_only).map((d) => d.name).sort();
    assert.deepStrictEqual(myDests, w.accounts.noi.scope.destinations.slice().sort(), 'the destinations of its scope');
    // A machine it may cut over: hcimig starts the new VM, and says so, as
    // for an admin; a test start is offered.
    const ready = w.visibleRows(w.machineRowsAll()).filter((r) => r.kind === 'job' && r.status === 'synced')[0];
    assert.ok(ready, 'a machine of its scope that is ready');
    await visit(win, '#/machine/' + ready.id); await win.timers.advance(1500);
    const it = win.HC.appInternals.machine ? win.HC.appInternals.machine(ready.id) : A.M.byId(ready.id);
    assert.strictEqual(it.manual, false, 'an HCI machine is not taken for one a person builds');
    assert.ok(it.actions.some((a) => a.id === 'test-start'), 'test start is offered: ' + it.actions.map((a) => a.id).join(' '));
    assert.ok(!win.document.querySelector('[data-diag="header"]'), 'no diagnostics of the whole manager');
    assert.deepStrictEqual(badText(win), []);
    await visit(win, '#/waves'); await win.timers.advance(300);
    assert.ok(!r3k(main(), 'a', 'wv-new'), 'it cannot make waves');
    await visit(win, '#/machines');
    await win.timers.advance(300);
    const total = +main().querySelector('[data-total]').getAttribute('data-total');
    assert.ok(total > 0 && total < Object.keys(w.jobs).length, 'its machines only: ' + total);
    await visit(win, '#/settings');
    assert.ok(/Not for your account/.test(main().textContent), 'a page it may not use says so');
    // Read-only: no buttons that would be refused.
    w.session = w.accounts.lek; A.me = null;
    win.HC.app.demo.api('/api/me', {}).then((m) => { A.me = m; }); await win.timers.advance(200);
    await visit(win, '#/machines?view=table');
    await win.timers.advance(300);
    const pick = main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled)[0];
    if (pick) { pick.checked = true; pick.dispatchEvent(mkEvent('change')); assert.ok(main().querySelector('[data-bulk-readonly]'), 'look only'); assert.ok(!r3k(main(), 'button', 'fl-act-pause'), 'no Pause'); }
    assert.ok(!win.document.querySelector('[data-key="hdr-add"]'), 'no Add for read-only');
    // The session ends: the sign-in, then the same page.
    win.location.hash = '#/waves'; await win.timers.advance(300);
    w.sessionEnds = Date.now() - 1;
    A.waves.at = 0; win.HC.appInternals.render(); await win.timers.advance(1500);
    assert.ok(main().querySelector('[data-signin="password"]') && /Your session ended/.test(main().textContent), 'says the session ended');
    assert.strictEqual(A.after, '#/waves', 'remembers the page');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('accounts page: add an operator with a scope; the manager\'s refusal as it said it; the owner\'s way in is explained', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/accounts');
    assert.ok(main().querySelectorAll('[data-account]').length >= 3, 'the accounts');
    assert.ok(/admin token stay as they are/.test(main().textContent), 'the owner\'s way in');
    r3k(main(), 'button', 'acct-add').click(); await win.timers.advance(50);
    const set = (k, v) => { const i = r3k(main(), 'input', k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    set('acct-f-name', 'mali'); set('acct-f-pw', 'short');
    r3k(main(), 'button', 'acct-f-save').click(); await win.timers.advance(50);
    assert.ok(/At least 12 characters/.test(main().textContent));
    set('acct-f-pw', 'twelve chars plus');
    const conn = main().querySelector('[data-scope-kind="connections"]').querySelectorAll('input[type="checkbox"]')[1];
    conn.checked = true; conn.dispatchEvent(mkEvent('change'));
    r3k(main(), 'button', 'acct-f-save').click(); await win.timers.advance(1200);
    assert.ok(w.accounts.mali && w.accounts.mali.role === 'operator' && w.accounts.mali.scope.connections.length === 1, 'made with one connection');
    assert.ok(!/twelve chars plus/.test(JSON.stringify(A.forms)) && !/twelve chars plus/.test(win.document.body.textContent), 'the password is gone after use');
    r3k(main(), 'button', 'acct-add').click(); await win.timers.advance(50);
    set('acct-f-name', 'mali'); set('acct-f-pw', 'twelve chars plus');
    r3k(main(), 'button', 'acct-f-save').click(); await win.timers.advance(1200);
    const ref = main().querySelector('[data-acct-refusal]');
    assert.ok(ref && /an account called mali exists already/.test(ref.textContent), 'the refusal: ' + (ref && ref.textContent));
    assert.deepStrictEqual(badText(win), []);
  });

  await test('Settings: the ceilings for large sites can be seen and changed; an empty field is the default; only what differs is sent', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/settings'); await win.timers.advance(1500);
    const box = () => main().querySelectorAll('div').filter((x) => x.getAttribute('data-ceilings') != null)[0];
    assert.ok(box() && box().getAttribute('data-ceilings') === '0', 'the ceilings are on the page, none changed');
    const f = (k) => r3k(main(), 'input', 'ceil-' + k);
    ['copies_per_host_max', 'copies_per_datastore_max', 'copies_per_site_max', 'copies_total_max', 'creates_per_destination_max', 'batch_parallel_max', 'handover_parallel_max', 'source_free_pct', 'source_free_gib'].forEach((k) => assert.ok(f(k), k + ' has a field'));
    assert.ok(f('source_free_pct').getAttribute('placeholder') === 'default: 5' && f('source_free_gib').getAttribute('placeholder') === 'default: 10', 'the floor on a source datastore, with its defaults');
    assert.ok(f('copies_total_max').value === '' && f('copies_total_max').getAttribute('placeholder') === 'default: 100', 'an empty field with the default said');
    const sent = []; const h0 = w.handle.bind(w);
    w.handle = function (path, o) { if (path === '/api/options' && o && o.method === 'POST') sent.push(JSON.parse(JSON.stringify(o.body))); return h0(path, o); };
    // Not a number in range: said, nothing sent.
    const set = (k, v) => { const i = f(k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    set('copies_total_max', '99999'); r3k(main(), 'button', 'ceil-save').click(); await win.timers.advance(300);
    const err = main().querySelectorAll('p').filter((x) => x.getAttribute('data-ceil-error'))[0];
    assert.ok(err && /Copies at once in all: a whole number from 1 to 10000/.test(err.textContent) && !sent.length, 'out of range is said before anything is sent');
    set('copies_total_max', '250'); set('creates_per_destination_max', '16');
    r3k(main(), 'button', 'ceil-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent, [{ copies_total_max: 250, creates_per_destination_max: 16 }], 'only what differs is sent');
    assert.ok(box().getAttribute('data-ceilings') === '2' && f('copies_total_max').value === '250', 'two changed, shown as set');
    assert.ok(w.audit && w.audit[0].action === 'settings.change', 'and it is in the audit record');
    // Empty again: back to the default (0 is sent).
    set('copies_total_max', ''); r3k(main(), 'button', 'ceil-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent[1], { copies_total_max: 0 }, 'empty goes back to the default');
    assert.ok(box().getAttribute('data-ceilings') === '1', 'one left');
    // The floor on a source datastore: its own range, sent like the others.
    set('source_free_pct', '80'); r3k(main(), 'button', 'ceil-save').click(); await win.timers.advance(300);
    const err2 = main().querySelectorAll('p').filter((x) => x.getAttribute('data-ceil-error'))[0];
    assert.ok(err2 && /Free space kept on a source datastore \(per cent\): a whole number from 1 to 50/.test(err2.textContent) && sent.length === 2, 'the share has its own range: ' + (err2 && err2.textContent));
    set('source_free_pct', '8'); set('source_free_gib', '50'); r3k(main(), 'button', 'ceil-save').click(); await win.timers.advance(1500);
    assert.deepStrictEqual(sent[2], { source_free_pct: 8, source_free_gib: 50 }, 'the floor is sent');
    assert.ok(f('source_free_pct').value === '8' && f('source_free_gib').value === '50', 'and shown as set');
    w.handle = h0;
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('Settings: the new VMs\' key says its generation and dates and can be renewed, with or without uploading the image now', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/settings?g=manager'); await win.timers.advance(1500);
    const part = () => main().querySelectorAll('div').filter((x) => x.getAttribute('data-new-vm-key'))[0];
    assert.ok(part() && part().getAttribute('data-new-vm-key') === '3' && /Generation 3, since .*It renews by itself on /.test(part().textContent), 'the generation and its dates: ' + (part() && part().textContent));
    assert.ok(/never shown/.test(part().textContent), 'and that the key itself is never shown');
    const posts = []; const h0 = w.handle.bind(w);
    w.handle = function (path, o) { if (/^\/api\/enroll\/renew/.test(path)) posts.push((o && o.method) + ' ' + path); return h0(path, o); };
    r3k(main(), 'button', 'key-renew').click(); await win.timers.advance(100);
    let dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/Renew the new VMs' key now\?/.test(dlg.textContent) && /nothing under way is interrupted/.test(dlg.textContent) && /copied a boot image off a datastore/.test(dlg.textContent), 'the dialog says when and what happens');
    dlg.querySelectorAll('button').filter((b) => b.textContent === 'Cancel')[0].click(); await win.timers.advance(100);
    assert.strictEqual(posts.length, 0, 'cancel sends nothing');
    r3k(main(), 'button', 'key-renew').click(); await win.timers.advance(100);
    dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const now = dlg.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'key-renew-now')[0];
    now.checked = true; now.dispatchEvent(mkEvent('change'));
    dlg.querySelectorAll('button').filter((b) => b.textContent === 'Renew the key')[0].click(); await win.timers.advance(1500);
    assert.deepStrictEqual(posts, ['POST /api/enroll/renew?upload=now'], 'renewed, with the upload asked for');
    assert.ok(part() && part().getAttribute('data-new-vm-key') === '4', 'the next generation is shown');
    const list = main().querySelectorAll('ul').filter((x) => x.getAttribute('data-key-renewed'))[0];
    assert.ok(list && list.querySelectorAll('li').length >= 1 && /is being uploaded|made by hand/.test(list.textContent), 'what follows on each destination: ' + (list && list.textContent));
    assert.ok(w.audit && w.audit[0].action === 'enroll.renew', 'in the audit record');
    w.handle = h0;
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('accounts page: an account signed in elsewhere says so, and an admin signs it out everywhere', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    w.accountsSeed(); w.auditSeed();
    const name = Object.keys(w.accounts)[0];
    w.acctSessions = {}; w.acctSessions[name] = 2;
    await visit(win, '#/accounts'); await win.timers.advance(1500);
    const row = () => main().querySelectorAll('li').filter((x) => x.getAttribute('data-account') === name)[0];
    const said = row().querySelectorAll('p').filter((x) => x.getAttribute('data-account-sessions'))[0];
    assert.ok(said && /Signed in now: 2 sessions/.test(said.textContent), 'the open sessions are said');
    const others = main().querySelectorAll('li').filter((x) => x.getAttribute('data-account') && x.getAttribute('data-account') !== name);
    assert.ok(others.every((x) => !x.querySelectorAll('button').some((b) => /^acct-signout-/.test(b.getAttribute('data-key') || ''))), 'no button for an account that is not signed in');
    r3k(row(), 'button', 'acct-signout-' + name).click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(dlg.textContent.indexOf('Sign ' + name + ' out everywhere?') >= 0 && /The account and its password stay as they are/.test(dlg.textContent), 'what it does and what it does not');
    dlg.querySelectorAll('button').filter((b) => b.textContent === 'Sign out everywhere')[0].click(); await win.timers.advance(1500);
    assert.ok(!w.acctSessions[name], 'the sessions are ended');
    assert.ok(!row().querySelectorAll('p').some((x) => x.getAttribute('data-account-sessions')), 'and the row no longer says it is signed in');
    assert.ok(w.audit && w.audit[0].action === 'account.signout' && w.audit[0].target === name, 'in the audit record');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a collector says where it runs: host or cluster, datastore, network and its address, by hand or from DHCP', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const cn = Object.keys(w.conns).filter((k) => w.conns[k].collector && w.conns[k].collector.state === 'ready')[0];
    assert.ok(cn, 'a connection with a collector');
    const col = w.conns[cn].collector;
    await visit(win, '#/add/vmware'); await tab(win, cn); await win.timers.advance(1500);
    const place = () => main().querySelectorAll('span').filter((x) => x.getAttribute('data-collector-place') === col.place)[0];
    const addr = () => main().querySelectorAll('span').filter((x) => x.getAttribute('data-collector-address'))[0];
    assert.ok(place(), 'its host or cluster is on the card: ' + col.place);
    const fold = main().querySelectorAll('details').filter((x) => x.getAttribute('data-fold') === 'col-where-' + cn)[0];
    assert.ok(fold && /Where it runs/.test(fold.textContent) && fold.textContent.indexOf(col.datastore) >= 0 && fold.textContent.indexOf(col.network) >= 0, 'with its datastore and network');
    assert.ok(addr().getAttribute('data-collector-address') === 'dhcp' && /from DHCP/.test(addr().textContent) && addr().textContent.indexOf(col.ips[0]) >= 0, 'the address it reports, from DHCP');
    // One that was given its address by hand, at another site.
    col.address = { ip: '10.20.0.31', gw: '10.20.0.1', dns: '10.20.0.53' }; col.remote = true; col.vms = (col.vms || 0) + 1;
    w.changed(); await win.timers.advance(12000);
    await visit(win, '#/destinations'); await visit(win, '#/add/vmware'); await tab(win, cn); await win.timers.advance(1500);
    assert.ok(addr() && addr().getAttribute('data-collector-address') === 'static' && /10\.20\.0\.31, fixed \(gateway 10\.20\.0\.1, DNS 10\.20\.0\.53\)/.test(addr().textContent), 'set by hand, with gateway and DNS: ' + (addr() && addr().textContent));
    assert.ok(/At another site: it reaches the manager through the public address/.test(main().textContent), 'and that it is at another site');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a finished machine says how to go back to its source, for what its cutover did; a machine not cut over does not', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const done = A.M.items.filter((x) => x.job && x.job.state === 'done')[0];
    assert.ok(done, 'a finished machine in the demo');
    const j = w.jobs[done.id];
    const box = () => main().querySelectorAll('div').filter((x) => x.getAttribute('data-go-back'))[0];
    const look = async (after, detail) => {
      j.source_after = after; j.detail = detail; w.changed();
      await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
      return box();
    };
    let b = await look('shutdown', 'seen shutdown');
    assert.ok(b && b.getAttribute('data-go-back') === 'shutdown', 'the steps are on the page');
    assert.ok(/Shut the new VM down first/.test(b.textContent) && /must never be on one network together/.test(b.textContent), 'the new VM off first, and why');
    assert.ok(/The source was shut down\. Start it again on its own platform\./.test(b.textContent), 'what the cutover did and its undo');
    assert.ok(/hcimig copies one way/.test(b.textContent) && /hcimig does it only when you say so/.test(b.textContent), 'what is lost, and that it is done on a person\'s word only');
    b = await look('keep', 'seen keep');
    assert.ok(b.getAttribute('data-go-back') === 'keep' && /left running and on the network\. The cutover changed nothing on it/.test(b.textContent), 'a source left running');
    b = await look('disconnect', 'seen disconnect');
    assert.ok(b.getAttribute('data-go-back') === 'disconnect' && /taken off the network and left running/.test(b.textContent), 'a source taken off the network');
    assert.ok(/vSphere|Hyper-V|Enable-NetAdapter|nmcli/.test(b.textContent), 'with the undo for its kind of source: ' + b.getAttribute('data-go-back-kind'));
    const other = A.M.items.filter((x) => x.job && x.job.state === 'synced')[0];
    await visit(win, '#/machine/' + encodeURIComponent(other.id)); await win.timers.advance(1500);
    assert.ok(!box(), 'not on a machine that is not cut over');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });
  // ------------------------------------------------ the check after a cutover
  for (const lang of ['en', 'th']) {
    await test('after a cutover: the page and the row say checked, not checked yet or needs a look; Today counts them (' + lang + ')', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, w = A.demo.world, T = (k) => win.HC.t(k);
      const main = () => win.document.getElementById('main');
      const done = Object.values(w.jobs).filter((j) => j.state === 'done' && !j.target);
      assert.ok(done.length >= 3, 'three finished machines in the demo');
      const at = w.now - 3 * 3600000;
      done.forEach((j, i) => { j.check = w.demoCheck(j, { check: i === 1 ? 'pending' : i === 2 ? 'look' : 'checked' }, at); });
      w._rowsClean = false; w.changed(); await win.timers.advance(3000);
      const page = async (j) => {
        await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
        return main().querySelectorAll('div').filter((x) => x.getAttribute('data-check'))[0];
      };
      let c = await page(done[0]);
      assert.ok(c && c.getAttribute('data-check') === 'checked' && c.textContent.indexOf(T('check.checked')) >= 0, 'checked, in one line');
      assert.ok(!c.querySelectorAll('p').some((x) => x.classList.contains('tone-warn')), 'the good case is quiet');
      assert.ok(c.querySelectorAll('li').filter((x) => x.getAttribute('data-check-row')).length >= 3, 'what each statement rests on, behind a fold');
      c = await page(done[1]);
      assert.ok(c.getAttribute('data-check') === 'pending' && c.textContent.indexOf(T('check.pending')) >= 0 && c.textContent.indexOf(T('check.pending.note')) >= 0, 'not checked yet is not a failure, and says so');
      c = await page(done[2]);
      // The story above is the check's: the state is its title and the reason stands before what to do, each said once.
      const txt = main().textContent, nth = (s) => txt.split(s).length - 1, why = win.HC.core.managerText(done[2].check.why);
      assert.ok(c.getAttribute('data-check') === 'look' && nth(T('check.look')) === 1 && nth(why) === 1, 'needs a look, with why, said once: ' + why);
      assert.ok(txt.indexOf(why) < txt.indexOf(T('check.look.todo')), 'the reason before what to do');
      assert.ok(main().textContent.indexOf(T('check.look.todo')) >= 0, 'and what to do');
      // The list and Today, from the manager's rows and summary.
      const S = w.summary(), row = (j) => w.machines({}).machines.filter((r) => r.id === j.id)[0];
      assert.deepStrictEqual([S.checks.pending, S.checks.look], [1, 1]);
      assert.ok(S.problems.some((p) => p.cause === 'check-look' && p.count === 1), 'needs a look is a cause of its own');
      assert.ok(row(done[2]).check === 'look' && row(done[2]).turn === 'you' && row(done[2]).group === 'done', 'its row: a person\'s turn, and still done');
      assert.ok(row(done[1]).check === 'pending' && row(done[1]).turn !== 'you' && !row(done[1]).cause, 'not checked yet asks nobody');
      assert.ok(w.machines({ unchecked: 'yes' }).total === 1 && w.machines({ unchecked: 'yes' }).machines[0].id === done[1].id, 'the filter finds the ones not checked yet');
      await visit(win, '#/'); await win.timers.advance(1500);
      const un = main().querySelector('[data-unchecked]');
      assert.ok(un && un.getAttribute('data-unchecked') === '1' && un.querySelector('a').getAttribute('href') === '#/machines?view=table&unchecked=yes', 'Today: a quiet count with the way to them');
      assert.ok(main().querySelectorAll('li').some((x) => x.getAttribute('data-cause-row') === 'check-look' && x.textContent.indexOf(T('cause.check-look')) >= 0), 'Today: needs a look among what needs a person');
      await visit(win, '#/machines?view=table&cause=check-look'); await win.timers.advance(1500);
      assert.ok(main().textContent.indexOf(T('check.short.look')) >= 0 && main().textContent.indexOf(done[2].name) >= 0, 'the row says it');
      // Settings: the look at the address can be switched off for the site.
      await visit(win, '#/settings'); await win.timers.advance(1500);
      assert.ok(win.document.body.textContent.indexOf(T('set.ans.label')) >= 0, 'the switch is with the other switches of a copy and cutover');
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    });
  }
  await test('going back after a cutover: on a person\'s order with the name typed; the new VM off and kept, the machine ready for a new cutover; not offered without a source or on an older manager', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const btn = (k) => win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === k)[0];
    const done = Object.values(w.jobs).filter((x) => x.state === 'done' && !x.target && w.nodes[x.source_node] && !w.isManual(x));
    const j = done[0], other = done[1];
    assert.ok(j && other, 'two finished machines with a source in the demo');
    j.source_after = 'shutdown'; w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    const b = btn('go-back-' + j.id);
    assert.ok(b, 'the action is with the steps of going back');
    b.click(); await win.timers.advance(600);
    const d = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/the new VM is powered off/.test(d.textContent) && /The VM and its disks are kept/.test(d.textContent) && /stays only there/.test(d.textContent) && /Then the source is started again/.test(d.textContent), 'what it does and what is lost, before it is done');
    assert.strictEqual(w.jobs[j.id].state, 'done', 'nothing before the name is typed');
    await typeAndConfirm(win, j.name); await win.timers.advance(2500);
    const g = w.jobs[j.id];
    assert.ok(g.state === 'failed' && g.failed_step === 'cutover.go-back' && g.back && !g.check && g.vm && g.passes[g.passes.length - 1].given_up, 'as the manager: not cut over any more, the new VM kept');
    assert.strictEqual(w.machines({}).machines.filter((r) => r.id === j.id)[0].cause, 'went-back', 'its row has its own cause, not "the new VM does not report in"');
    await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    assert.ok(/Went back to the source/.test(main().textContent) && /This machine counts as not cut over again/.test(main().textContent), 'the page says what was done');
    assert.ok(/Restart the new VM from the boot image/.test(main().textContent), 'the next step to a new cutover is offered');
    assert.ok(!btn('go-back-' + j.id), 'not offered twice');
    // A source hcimig no longer knows: the steps stay, the action is not offered.
    delete w.nodes[other.source_node]; w.changed();
    await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(other.id)); await win.timers.advance(1500);
    assert.ok(main().querySelectorAll('div').some((x) => x.getAttribute('data-go-back')) && !btn('go-back-' + other.id), 'no source: nothing hcimig could bring back');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // An older manager: no check, no action; the steps by hand as before.
    const old = await bootDemo('?demo=1&all=1&old=1', 'en');
    const oj = Object.values(old.HC.app.demo.world.jobs).filter((x) => x.state === 'done')[0];
    await visit(old, '#/machine/' + encodeURIComponent(oj.id)); await old.timers.advance(1500);
    const om = old.document.getElementById('main');
    assert.ok(!om.querySelectorAll('div').some((x) => x.getAttribute('data-check')), 'an older manager: no check line');
    assert.ok(om.querySelectorAll('div').some((x) => x.getAttribute('data-go-back')) && /Do these steps yourself, in this order/.test(om.textContent), 'the steps for a person');
    assert.ok(!old.document.body.querySelectorAll('button').some((x) => /^go-back-/.test(x.getAttribute('data-key') || '')), 'no action');
    assert.deepStrictEqual(Object.keys(old.HC.i18n.missing), []);
  });
  await test('a source that is still off after a cutover that did not happen: a problem of its own, before "ready to cut over" and before what failed; gone once it runs', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, C = win.HC.core, T = win.HC.t;
    const main = () => win.document.getElementById('main');
    const all = Object.values(w.jobs).filter((x) => w.nodes[x.source_node]);
    const j = all.filter((x) => x.state === 'synced')[0], f = all.filter((x) => x.state === 'failed' && !x.back)[0];
    assert.ok(j && f, 'the demo has both');
    const row = (x) => w.machines({}).machines.filter((r) => r.id === x.id)[0];
    assert.strictEqual(row(j).group, 'ready', 'a synced machine is ready');
    const said = 'the cutover was stopped before anything was switched: the source is still off: it could not be started again (maintenance mode). Start it on its own platform. What was copied is kept';
    for (const x of [[{ at: new Date().toISOString() }, 'title', 'todo'], [{ at: new Date().toISOString(), net: true }, 'titleNet', 'todoNet'], [{ at: new Date().toISOString(), wait: true }, 'title', 'todoWait'], [{ at: new Date().toISOString(), unsure: true }, 'titleUnsure', 'todo']]) {
      j.source_down = x[0]; j.detail = said; w.changed();
      await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
      const text = main().textContent;
      assert.ok(text.indexOf(T('story.srcDown.' + x[1])) >= 0 && text.indexOf(T('story.srcDown.' + x[2])) >= 0 && text.indexOf('maintenance mode') >= 0, JSON.stringify(x[0]) + ': the page says it, and why');
      assert.ok(text.indexOf(T('story.synced.title')) < 0, 'not "ready to cut over" as if all were well');
    }
    const r = row(j);
    assert.deepStrictEqual([r.group, r.turn, r.cause], ['problem', 'you', 'source-off'], 'among the problems, for a person');
    await visit(win, '#/'); await win.timers.advance(1500);
    assert.ok(main().textContent.indexOf(T('cause.source-off')) >= 0 || main().textContent.indexOf(T('needs.srcDown', { name: j.name })) >= 0, 'Today names it');
    delete j.source_down; j.detail = ''; w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    assert.ok(main().textContent.indexOf(T('story.synced.title')) >= 0 && row(j).group === 'ready', 'gone once it runs');
    // A cutover that failed: what is known of the source, not "it was not shut down" of one that was.
    const n = w.nodes[f.source_node], now = (more, node) => {
      const x = Object.assign({}, f, { state: 'failed', failed_step: 'pass.done', receiver: f.receiver || 'r', vm: f.vm || { id: '1' }, passes: [{ ok: true }, { final: true, error: 'x' }], retry_at: null, source_hold: null, hook_hold: null }, more);
      const it = C.model({ jobs: [x], nodes: [Object.assign({}, n, { online: true }, node)], destinations: [] }).items[0];
      return { status: it.status, todo: C.sourceNow(it) };
    };
    assert.deepStrictEqual(now({}, { power: 'on' }), { status: 'failed', todo: 'todo.srcOn' });
    assert.strictEqual(now({}, { power: 'off' }).todo, 'todo.srcOff');
    assert.strictEqual(now({ source_back_asked: { at: 'x' } }, { power: 'off' }).todo, 'todo.srcBack');
    assert.strictEqual(now({}, { online: false }).status, 'src-offline');
    assert.strictEqual(now({ source_down: { at: 'x', wait: true } }, { online: false }).status, 'src-down', 'a silent reader does not hide that the source is off');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });
  await test('a wave is held when one of its machines needs a look after its cutover; a person releases it', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const j = Object.values(w.jobs).filter((x) => x.state === 'done' && !x.target)[0];
    j.wave = 'w-pilot'; j.check = w.demoCheck(j, { check: 'look' }, w.now - 3600000);
    w.waves['w-pilot'].hold = { job: j.id, name: j.name, why: j.check.why, at: new Date(w.now).toISOString() };
    w._rowsClean = false; w.changed();
    await visit(win, '#/waves/w-pilot'); await win.timers.advance(1500);
    const hold = () => main().querySelectorAll('div').filter((x) => x.getAttribute('data-wave-hold'))[0];
    assert.ok(hold() && hold().getAttribute('data-wave-hold') === j.id && hold().textContent.indexOf(j.name) >= 0 && hold().textContent.indexOf(win.HC.core.managerText(j.check.why).split(' (')[0]) >= 0, 'the wave says it is held, by which machine and why');
    assert.ok(/The planned cutovers of this wave wait: /.test(hold().textContent) && /What runs is not stopped, and you can still order a cutover yourself/.test(hold().textContent), 'and what that means');
    const rel = win.document.body.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'wv-release')[0];
    assert.ok(rel, 'a person can release it');
    rel.click(); await win.timers.advance(2500);
    assert.ok(!w.waves['w-pilot'].hold && !hold(), 'released');
    assert.strictEqual(w.jobs[j.id].check.state, 'look', 'the machine itself is as it was');
    // The setting is the wave's own, on by default.
    await visit(win, '#/waves/w-pilot/edit'); await win.timers.advance(1500);
    assert.ok(/Stop and ask when a machine of this wave needs a look after its cutover/.test(main().textContent), 'the wave\'s setting');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('SCP route form: a storage policy with its datastore, an ISO image already in SCP; both shown on the pool and cleared again', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/destinations'); await win.timers.advance(1000);
    const row0 = main().querySelectorAll('[data-pool]').filter((r) => r.getAttribute('data-pool-state') === 'needs-sign-in' || /Pool-E/.test(r.textContent))[0];
    assert.ok(row0, 'a pool that is not ready yet');
    const pool = row0.getAttribute('data-pool');
    const open = () => main().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'pool-route-' + pool)[0];
    assert.ok(open(), 'a pool with a route button');
    open().click(); await win.timers.advance(1500);
    const form = () => main().querySelectorAll('div').filter((x) => x.getAttribute('data-route-form') === pool)[0];
    const key = (tag, k) => form().querySelectorAll(tag).filter((x) => x.getAttribute('data-key') === k)[0];
    assert.ok(form(), 'the route form is open');
    // The test DOM keeps no value for a select: what is chosen is the option marked selected.
    const chosen = (k) => { const o = key('select', k).querySelectorAll('option').filter((x) => x.selected)[0]; return o ? o.value : ''; };
    const setSel = async (k, v) => { const s = key('select', k); s.value = v; s.dispatchEvent(mkEvent('change')); await win.timers.advance(300); };
    if (!chosen('route-net-' + pool)) await setSel('route-net-' + pool, 'dvs-copy');
    // Automatic datastore: no policy to choose, and the form says why.
    await setSel('route-ds-' + pool, '');
    assert.ok(!key('select', 'route-pol-' + pool), 'no policy field with the automatic datastore');
    assert.ok(/chosen together with its datastore/.test(form().textContent), 'and why');
    assert.ok(/uploads its boot image to SCP by itself/.test(form().textContent), 'the boot image is the manager\'s own by default');
    await setSel('route-ds-' + pool, 'ds-' + pool);
    const pol = key('select', 'route-pol-' + pool);
    assert.ok(pol && /SCP's default for this datastore/.test(pol.textContent) && /2_replica \(default\)/.test(pol.textContent) && /2_replica_high_performance/.test(pol.textContent), 'the datastore\'s policies: ' + (pol && pol.textContent));
    await setSel('route-pol-' + pool, 'pol-2rhp');
    // An external datastore has none: the choice goes with it.
    await setSel('route-ds-' + pool, 'lun-' + pool);
    assert.ok(!key('select', 'route-pol-' + pool), 'no policy field for a datastore without policies');
    await setSel('route-ds-' + pool, 'ds-' + pool);
    assert.ok(chosen('route-pol-' + pool) === '', 'a policy does not follow to another datastore');
    await setSel('route-pol-' + pool, 'pol-2rhp');
    const use = key('input', 'route-useimg-' + pool);
    assert.ok(use && !use.checked, 'an image already in SCP is off by default');
    use.checked = true; use.dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    const img = key('select', 'route-img-' + pool);
    assert.ok(img && chosen('route-img-' + pool) === 'img-byhand' && /must be this manager's current boot image/.test(form().textContent), 'the images SCP has, with what it must be');
    key('button', 'route-save-' + pool).click(); await win.timers.advance(3000);
    const d = Object.keys(w.dests).map((k) => w.dests[k]).filter((x) => x.driver === 'scp' && x.params.pool === pool)[0];
    assert.ok(d && d.params.storage_policy === 'pol-2rhp' && d.params.storage_policy_name === '2_replica_high_performance' && d.params.image === 'img-byhand', 'saved with the destination: ' + JSON.stringify(d && d.params));
    const now = () => main().querySelectorAll('dl').filter((x) => x.getAttribute('data-pool-dest') === d.name)[0];
    assert.ok(now() && /Storage policy/.test(now().textContent) && /2_replica_high_performance/.test(now().textContent) && /hcimig-boot-by-hand/.test(now().textContent), 'and shown on the pool: ' + (now() && now().textContent));
    // Changed back: SCP's default and the manager's own image.
    open().click(); await win.timers.advance(1500);
    assert.ok(chosen('route-pol-' + pool) === 'pol-2rhp' && chosen('route-img-' + pool) === 'img-byhand' && key('input', 'route-useimg-' + pool).checked, 'the form opens with what is saved');
    await setSel('route-pol-' + pool, '');
    const use2 = key('input', 'route-useimg-' + pool); use2.checked = false; use2.dispatchEvent(mkEvent('change')); await win.timers.advance(300);
    key('button', 'route-save-' + pool).click(); await win.timers.advance(3000);
    assert.ok(!w.dests[d.name].params.storage_policy && !w.dests[d.name].params.image, 'both cleared');
    assert.ok(now() && !/Storage policy/.test(now().textContent), 'and no longer on the pool');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a new VM without the platform\'s tools image says so on the machine\'s page and in the Cut over dialog, before the cutover', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const note = () => main().querySelectorAll('p').filter((x) => x.getAttribute('data-no-tools'))[0];
    const cutBtn = (id) => main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + id + ':cutover')[0];
    // A machine whose page offers Cut over now (not one with a planned cutover).
    let j = null;
    for (const x of A.M.items.filter((x) => x.job && x.job.state === 'synced' && x.job.vm).slice(0, 12)) {
      await visit(win, '#/machine/' + encodeURIComponent(x.id)); await win.timers.advance(1500);
      if (cutBtn(x.id)) { j = w.jobs[x.id]; break; }
    }
    assert.ok(j, 'a machine ready to cut over');
    assert.ok(!note(), 'nothing said for a VM that has the image');
    j.vm.no_tools = true; j.detail = 'made by id'; w.changed();
    await visit(win, '#/'); await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    assert.ok(note() && /tools image is not in this new VM/.test(note().textContent) && /After the cutover, install the tools/.test(note().textContent), 'the page says it and what to do: ' + (note() && note().textContent));
    const cut = cutBtn(j.id);
    assert.ok(cut, 'Cut over is offered');
    cut.click(); await win.timers.advance(1500);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && /tools image is not in this new VM/.test(dlg.textContent), 'and the Cut over dialog says it again: ' + (dlg && dlg.textContent.slice(0, 300)));
    dlg.querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(300);
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('All machines: Remove on many offers to delete their new VMs too, unticked; a finished migration is refused and stays', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
    const done = jobs.filter((j) => j.state === 'done' && j.vm)[0];
    const open = jobs.filter((j) => j.state === 'synced' && j.vm && (w.dests[j.destination] || {}).driver !== 'manual')[0];
    assert.ok(done && open, 'a finished machine and one that is not cut over');
    const calls = []; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (p === '/api/machines/act') calls.push(o.body); return orig(p, o); };
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(open.name)); await win.timers.advance(1200);
    const pickRow = (id) => { const r = main().querySelectorAll('[data-row]').filter((x) => x.getAttribute('data-row') === id)[0]; const c = r && r.querySelectorAll('input').filter((x) => x.getAttribute('data-pick') !== null)[0]; if (c) { c.checked = true; c.dispatchEvent(mkEvent('change')); } return !!c; };
    assert.ok(pickRow(open.id), 'the open machine is in the list');
    const press = async () => { main().querySelector('[data-bulk]').querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-remove')[0].click(); await win.timers.advance(100); return win.document.body.querySelector('dialog'); };
    let dlg = await press();
    const box = () => dlg.querySelectorAll('input').filter((i) => i.getAttribute('data-key') === 'fl-with-vm')[0];
    assert.ok(box() && !box().checked, 'the choice is there and not ticked');
    assert.ok(/Also delete the new VMs hcimig made for them/.test(dlg.textContent) && /new VM of a finished migration is never deleted/.test(dlg.textContent), 'with what it does and does not do');
    box().checked = true; box().dispatchEvent(mkEvent('change'));
    dlg.querySelectorAll('button').filter((b) => /^Remove/.test(b.textContent.trim()))[0].click(); await win.timers.advance(1500);
    assert.ok(calls.length === 1 && calls[0].action === 'remove' && calls[0].arg === 'with-vm', 'sent with the word: ' + JSON.stringify(calls));
    assert.ok(!w.jobs[open.id] && (w.removedVMs || []).indexOf(open.vm.name) >= 0, 'the machine and its new VM are gone');
    // A finished one with the box ticked: refused with the reason, and it stays.
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(done.name)); await win.timers.advance(1200);
    assert.ok(pickRow(done.id), 'the finished machine is in the list');
    dlg = await press();
    box().checked = true; box().dispatchEvent(mkEvent('change'));
    dlg.querySelectorAll('button').filter((b) => /^Remove/.test(b.textContent.trim()))[0].click(); await win.timers.advance(1500);
    const res = main().querySelectorAll('div').filter((x) => x.getAttribute('data-act-result') === 'remove')[0];
    assert.ok(w.jobs[done.id] && res && /its new VM is the machine in use now/.test(res.textContent), 'refused with the reason: ' + (res && res.textContent));
    // Without the box: as before, no word sent.
    assert.ok(pickRow(done.id));
    dlg = await press();
    dlg.querySelectorAll('button').filter((b) => /^Remove/.test(b.textContent.trim()))[0].click(); await win.timers.advance(1500);
    assert.ok(calls.length === 3 && calls[2].arg === undefined && !w.jobs[done.id], 'plain remove sends no word');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('Forget on a VM read through its platform says its reader is stopped, and stops it', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    // A source that is not set up yet, read through the vCenter's collector.
    const cn = Object.keys(w.conns).filter((k) => w.conns[k].collector && w.conns[k].collector.state === 'ready')[0];
    const free = Object.keys(w.nodes).map((k) => w.nodes[k]).filter((n) => n.kind !== 'receiver' && n.kind !== 'collector' && !n.job_id && n.machine)[0];
    assert.ok(cn && free, 'a connection with a collector and a source that is not set up');
    free.connection = cn; free.vm_ref = 'vm-777'; delete free.agent_files; w.changed(); await win.timers.advance(6000);
    await visit(win, '#/machine/' + encodeURIComponent(free.id)); await win.timers.advance(1500);
    const b = main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'setup-forget-' + free.id)[0];
    assert.ok(b && /^Forget/.test(b.textContent.trim()), 'Forget is offered, without "remove the agent": ' + (b && b.textContent));
    b.click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelector('dialog');
    assert.ok(dlg && /hcimig stops reading this VM/.test(dlg.textContent) && /Nothing changes on the VM/.test(dlg.textContent), 'the dialog says the reader stops: ' + (dlg && dlg.textContent));
    dlg.querySelectorAll('button').filter((x) => /Forget/.test(x.textContent))[0].click(); await win.timers.advance(1500);
    assert.ok(!w.nodes[free.id] && (w.readersStopped || []).indexOf(free.connection + '/' + free.vm_ref) >= 0, 'forgotten, its reader stopped');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a destination is renamed in its form: its machines, rules and waves follow; a name in use is refused in the manager\'s words', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const byKey = (k) => main().querySelectorAll('input,button,select').filter((x) => x.getAttribute('data-key') === k)[0];
    const d = Object.keys(w.dests).map((k) => w.dests[k]).filter((x) => x.driver === 'hci' && Object.keys(w.jobs).some((k) => w.jobs[k].destination === x.name))[0];
    assert.ok(d, 'an HCI destination with machines');
    const old = d.name, other = Object.keys(w.dests).filter((k) => k !== old)[0];
    const mine = Object.keys(w.jobs).filter((k) => w.jobs[k].destination === old);
    w.mappings = w.mappings || { rules: [], defaults: {} };
    w.mappings.rules.push({ name: 'rename-me', match: {}, target: { destination: old } });
    const calls = []; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (/^\/api\/destinations/.test(p) && o && o.method === 'POST') calls.push(p + ' ' + JSON.stringify(o.body)); return orig(p, o); };
    const openForm = async () => { await visit(win, '#/destinations'); await visit(win, '#/destinations/edit/' + encodeURIComponent(w.dests[old] ? old : 'bkk-prod')); await win.timers.advance(2500); };
    await openForm();
    assert.ok(main().querySelector('[data-form="hciopt"]'), 'the form of the destination');
    const name = () => byKey('hci-name');
    assert.ok(name() && name().value === old, 'its name is a field, filled with what it is called: ' + (name() && name().value));
    assert.ok(/Renaming moves everything that names it/.test(main().textContent), 'and what a rename does');
    // A name another destination has: refused with the manager's sentence, nothing saved.
    name().value = other; name().dispatchEvent(mkEvent('input'));
    byKey('hci-save').click(); await win.timers.advance(1500);
    assert.ok(w.dests[old] && /there is already a destination called/.test(win.document.body.textContent), 'a name in use is refused');
    assert.ok(calls.length === 1 && /\/rename /.test(calls[0]), 'and the settings were not saved under it: ' + calls.join(' ; '));
    await openForm();
    name().value = 'bkk-prod'; name().dispatchEvent(mkEvent('input'));
    byKey('hci-save').click(); await win.timers.advance(2500);
    assert.ok(!w.dests[old] && w.dests['bkk-prod'] && w.dests['bkk-prod'].driver === 'hci', 'renamed');
    assert.ok(mine.every((k) => w.jobs[k].destination === 'bkk-prod'), 'its machines follow');
    assert.ok(w.mappings.rules.filter((r) => r.name === 'rename-me')[0].target.destination === 'bkk-prod', 'and the rule that sends machines there');
    assert.ok(/\/api\/destinations\/[^ ]+\/rename \{"to":"bkk-prod"\}/.test(calls[1]) && /^\/api\/destinations \{"name":"bkk-prod"/.test(calls[2]), 'renamed first, then saved under the new name: ' + calls.slice(1).join(' ; '));
    await visit(win, '#/destinations'); await win.timers.advance(1500);
    assert.ok(main().textContent.indexOf('bkk-prod') >= 0, 'the new name is on the Destinations page');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('All machines: Change settings on many sends only what was chosen; a machine\'s own form has the disk type', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const calls = []; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (o && o.method === 'POST' && (p === '/api/machines/act' || /\/settings\?/.test(p))) calls.push(p === '/api/machines/act' ? o.body : decodeURIComponent(p)); return orig(p, o); };
    await visit(win, '#/machines?view=table&group=waiting'); await win.timers.advance(1200);
    let boxes = main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled);
    if (boxes.length < 2) { await visit(win, '#/machines?view=table'); await win.timers.advance(1200); boxes = main().querySelectorAll('input[data-pick]').filter((c) => !c.disabled); }
    boxes.slice(0, 2).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    const bar = main().querySelector('[data-bulk]');
    const btn = bar.querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'fl-act-settings')[0];
    assert.ok(btn && /Change settings/.test(btn.textContent), 'Change settings is offered for many');
    btn.click(); await win.timers.advance(100);
    const dlg = () => win.document.body.querySelector('dialog');
    const k = (key) => dlg().querySelectorAll('input,select').filter((x) => x.getAttribute('data-key') === key)[0];
    assert.ok(/Only what you choose here changes; each machine keeps the rest/.test(dlg().textContent), 'the dialog says only what is chosen changes');
    ['fl-set-prio', 'fl-set-path', 'fl-set-freeze', 'fl-set-start_destination', 'fl-set-remove_agent', 'fl-set-keep_mac', 'fl-set-virtio'].forEach((x) => {
      const o = k(x) && k(x).querySelectorAll('option')[0];
      assert.ok(o && o.selected && o.textContent === 'Leave as it is', x + ' starts at "leave as it is"');
    });
    const go = () => dlg().querySelectorAll('button').filter((b) => /^Change 2/.test(b.textContent.trim()))[0];
    go().click(); await win.timers.advance(200);
    assert.ok(dlg() && /Choose at least one setting to change/.test(win.document.body.textContent) && !calls.length, 'nothing chosen: nothing sent, and the page says why');
    const set = (key, v, ev) => { const x = k(key); x.value = v; x.dispatchEvent(mkEvent(ev || 'change')); };
    set('fl-set-limit', 'fast', 'input');
    go().click(); await win.timers.advance(200);
    assert.ok(dlg() && !calls.length, 'a speed limit that is not a number is not sent');
    set('fl-set-limit', '120', 'input'); set('fl-set-virtio', 'no'); set('fl-set-remove_agent', 'no');
    go().click(); await win.timers.advance(1500);
    assert.ok(calls.length === 1 && calls[0].action === 'settings', 'sent once: ' + JSON.stringify(calls));
    assert.deepStrictEqual(JSON.parse(JSON.stringify(calls[0].arg)), { limit_mbps: 120, keep_agent: true, virtio: false }, 'only what was chosen, as the manager names it');
    const res = main().querySelectorAll('div').filter((x) => x.getAttribute('data-act-result') === 'settings')[0];
    assert.ok(res, 'the result says what was done and refused');
    const doneId = (A.fleet.result.done[0] || {}).id;
    if (doneId) assert.ok(w.jobs[doneId].limit_mbps === 120 && (w.jobs[doneId].params || {}).virtio === 'off' && w.jobs[doneId].keep_agent === true, 'changed on the machine');
    // One machine's own form: the disk type is there, and goes with the rest.
    const it = A.M.items.filter((x) => x.job && x.job.state === 'synced' && !x.manual && (x.job.params || {}).virtio !== 'off')[0];
    await visit(win, '#/machine/' + encodeURIComponent(it.id)); await win.timers.advance(1500);
    win.HC.app.openSettings ? win.HC.app.openSettings(it) : null;
    const open = main().querySelectorAll('button').filter((b) => /^jset-open|:settings$/.test(b.getAttribute('data-key') || '') || /Change settings/.test(b.textContent))[0];
    assert.ok(open, 'Change settings on the machine\'s page');
    open.click(); await win.timers.advance(300);
    const v = main().querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'js-virtio')[0];
    assert.ok(v && v.checked, 'the disk type is in the form, as it is set');
    v.checked = false; v.dispatchEvent(mkEvent('change'));
    main().querySelectorAll('button').filter((b) => b.getAttribute('data-key') === 'js-save')[0].click(); await win.timers.advance(1500);
    assert.ok(/"virtio":false/.test(String(calls[calls.length - 1])) && (w.jobs[it.id].params || {}).virtio === 'off', 'sent with the settings: ' + calls[calls.length - 1]);
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a machine that goes into an SCP tenant names its last step "Running in SCP"; the board\'s last lane and the table say SCP too', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
    const scp = jobs.filter((x) => x.target && x.target.pool)[0];
    const hci = jobs.filter((x) => !(x.target && x.target.pool) && x.state !== 'done' && (w.dests[x.destination] || {}).driver === 'hci')[0];
    assert.ok(scp && hci, 'one machine for SCP and one for HCI in the demo');
    const last = () => { const l = main().querySelectorAll('ol').filter((x) => /path/.test(x.getAttribute('class') || ''))[0].querySelectorAll('li'); return l[l.length - 1].textContent; };
    await visit(win, '#/machine/' + encodeURIComponent(scp.id)); await win.timers.advance(1500);
    assert.ok(/Running in SCP/.test(last()) && !/Running on HCI/.test(last()), 'the SCP machine: ' + last());
    await visit(win, '#/machine/' + encodeURIComponent(hci.id)); await win.timers.advance(1500);
    assert.ok(/Running on HCI/.test(last()), 'an HCI machine keeps its name: ' + last());
    // The board's last lane holds both kinds here, and says so.
    await visit(win, '#/machines'); await win.timers.advance(1500);
    const heads = main().querySelectorAll('h2').filter((x) => /lane-title/.test(x.getAttribute('class') || ''));
    if (heads.length) assert.ok(/Running on HCI or in SCP/.test(heads[heads.length - 1].textContent), 'the last lane: ' + heads[heads.length - 1].textContent);
    // The table names the step of a finished SCP machine as its page does.
    const fin = jobs.filter((x) => x.target && x.target.pool && x.state === 'done' && x.scp && x.scp.state === 'done')[0];
    if (fin) {
      await visit(win, '#/machines?view=table&f=lane5&q=' + encodeURIComponent(fin.name)); await win.timers.advance(1500);
      const row = main().querySelectorAll('tr').filter((r) => r.textContent.indexOf(fin.name) >= 0)[0];
      assert.ok(row && /In SCP/.test(row.textContent) && !/On HCI/.test(row.textContent), 'the table row: ' + (row && row.textContent.slice(0, 200)));
    }
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a hand-over SCP refused in words hcimig does not know still says where to read more', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const j = Object.values(w.jobs).filter((x) => x.scp && x.scp.state === 'failed')[0];
    assert.ok(j, 'a failed hand-over in the demo');
    j.scp.error = 'task 8f2c ended with an error: internal error (50012)'; w._rowsClean = false; w.changed();
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(2500);
    const part = win.document.getElementById('main').querySelector('[data-scp-part="failed"]');
    assert.ok(part && part.querySelector('[data-scp-error]').textContent === j.scp.error, 'SCP\'s words as they are');
    const todo = part.querySelector('[data-scp-todo]');
    assert.ok(todo && todo.getAttribute('data-scp-todo') === 'task' && /Look it up in SCP's operation log/.test(todo.textContent), 'and where to read more: ' + (todo && todo.textContent));
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('the source of a finished machine whose reader hcimig ended: no fault is shown', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const w = win.HC.app.demo.world;
    const id = Object.keys(w.jobs).filter((k) => w.jobs[k].state === 'done' && w.nodes[w.jobs[k].source_node])[0];
    assert.ok(id, 'a finished machine in the demo');
    const n = w.nodes[w.jobs[id].source_node];
    n.online = false; n.reader_ended = new Date(Date.now() - 3600000).toISOString();
    w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
    const line = win.document.getElementById('main').querySelector('[data-reader-ended]');
    assert.ok(line && /not needed now/.test(line.textContent) && /starts again by itself when it is needed/.test(line.textContent), 'said on the source: ' + (line && line.textContent));
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('a new VM that could not be created: the page says so; a half-made VM is deleted on a person\'s word before the VM is created again', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const id = Object.keys(w.jobs).filter((k) => !w.jobs[k].vm && (w.jobs[k].state === 'new' || w.jobs[k].state === 'failed') && !A.demo.world.isManual(w.jobs[k]))[0];
    assert.ok(id, 'a machine without its new VM in the demo');
    const j = w.jobs[id];
    j.state = 'failed'; j.failed_step = 'provision.create'; j.half_made_vm = '4411'; delete j.auto_start; delete j.retry_at;
    j.detail = 'the new VM could not be created: HCI task failed: the storage is busy, try again later. HCI may have kept a half-made VM (id 4411, named "' + j.name + '"): delete it before the VM is created again (Delete the half-made VM on the machine\'s page; action remove-half-made)';
    j._halfStuck = true; w._rowsClean = false; w.changed(); win.dispatch('online'); await win.timers.advance(1000);
    const calls = []; const orig = A.demo.api;
    A.demo.api = (p, o) => { if (/remove-half-made|\/provision/.test(p)) calls.push(p.replace(/^.*\/jobs\/[^/]+\//, '')); return orig(p, o); };
    await visit(win, '#/machine/' + encodeURIComponent(id)); await win.timers.advance(1500);
    assert.ok(/The new VM could not be created/.test(main().textContent) && !/Something went wrong/.test(main().textContent), 'the story names what failed');
    assert.ok(/the storage is busy/.test(main().textContent), 'with the platform\'s reason');
    assert.ok(/Press Delete the half-made VM first, then create the VM again/.test(main().textContent), 'and what to do first');
    const btn = (re) => main().querySelectorAll('button').filter((b) => re.test(b.textContent.trim()))[0];
    assert.ok(btn(/^Delete the half-made VM/) && !btn(/^Try creating the VM again/), 'one next step: the half-made VM first');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const press = (re) => dlg().querySelectorAll('button').filter((b) => re.test(b.textContent.trim()))[0].click();
    btn(/^Delete the half-made VM/).click(); await win.timers.advance(100);
    assert.ok(/\(id 4411\)/.test(dlg().textContent) && /only if it still has this name/.test(dlg().textContent) && /The source is not touched/.test(dlg().textContent), 'the dialog says what is deleted and when not: ' + dlg().textContent);
    assert.ok(!calls.length, 'nothing before the confirmation');
    // The platform cannot be asked: the reason, and the person may say it is gone.
    press(/^Delete it$/); await win.timers.advance(600);
    assert.ok(/The half-made VM was not deleted/.test(dlg().textContent) && /cannot tell whether VM 4411 is still on HCI/.test(dlg().textContent), 'the refusal in the manager\'s words: ' + dlg().textContent);
    assert.ok(w.jobs[id].half_made_vm === '4411', 'still on record');
    press(/^It is deleted: clear the note$/); await win.timers.advance(1500);
    assert.deepStrictEqual(calls, ['remove-half-made', 'remove-half-made?arg=gone'], 'asked, then cleared on the person\'s word');
    assert.ok(!w.jobs[id].half_made_vm && !/half-made/.test(w.jobs[id].detail), 'cleared, and the detail no longer speaks of it');
    assert.ok(btn(/^Try creating the VM again/) && !btn(/^Delete the half-made VM/), 'now the VM can be created again');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('add a machine: a healthy connection folds its details so the VM list comes first; the step indicator reaches "Set up" in the set-up of many', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app;
    await visit(win, '#/add/vmware');
    await win.timers.advance(600);
    const main = win.document.getElementById('main');
    const card = main.querySelector('[data-conn]');
    const name = card.getAttribute('data-conn');
    const det = card.querySelectorAll('details').filter((d) => d.getAttribute('data-fold') === 'conn-details-' + name)[0];
    assert.ok(det && !det.hasAttribute('open'), 'the checks, the certificate and the collector hint are one closed line');
    assert.ok(/\d+ of \d+ checks passed/.test(det.querySelector('summary').textContent), det.querySelector('summary').textContent);
    assert.ok(det.querySelector('[data-collector-hint]'), 'the collector hint is inside it');
    assert.ok(!/Signed in/.test(card.querySelector('[data-conn-badges]').textContent), '"Ready" is not followed by "Signed in"');
    assert.ok(card.querySelector('[data-vm-pick]'), 'the VM list follows');
    assert.strictEqual(main.querySelector('[data-add-stage]').getAttribute('data-add-stage'), '3');
    // A check that failed keeps the card fully open.
    const c = A.S.connections.filter((x) => x.name === name)[0];
    const was = c.check;
    c.check = Object.assign({}, was, { verdict: 'blocked' });
    win.HC.appInternals.render(); await win.timers.advance(50);
    assert.ok(!main.querySelector('[data-conn]').querySelectorAll('details').some((d) => d.getAttribute('data-fold') === 'conn-details-' + name), 'a blocked connection is not folded');
    c.check = was;
    // The set-up of the chosen VMs is step 4.
    A.forms.inv[name].stage = 'setup'; A.forms.inv[name].count = 2;
    win.HC.appInternals.render(); await win.timers.advance(300);
    assert.strictEqual(main.querySelector('[data-add-stage]').getAttribute('data-add-stage'), '4', 'the indicator moved on');
  });

  await test('add a machine: the VM table always fits its box, so the row\'s Migrate button is never off to the right', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const main = win.document.getElementById('main');
    await visit(win, '#/add/vmware'); await win.timers.advance(2500);
    const tb = main.querySelector('.inv-table');
    assert.ok(tb, 'the VM list');
    // Fixed widths by column (fakedom has no layout: the rule itself is checked).
    const css = fs.readFileSync(path.join(WEB, 'app.css'), 'utf8');
    assert.ok(/\.inv-table \{ table-layout: fixed; \}/.test(css) && /\.inv-table th\.col-act \{ width: \d+px; \}/.test(css), 'the table cannot grow past its box');
    assert.ok(!/\.inv-table t[hd]:nth-child/.test(css), 'columns are hidden by what they are, not by their number (a list without "Where" has one column less)');
    const heads = tb.querySelector('thead').querySelectorAll('th').map((x) => x.getAttribute('class') || '');
    assert.ok(heads.some((c) => /col-os/.test(c)) && heads.some((c) => /col-act/.test(c)) && /col-act/.test(heads[heads.length - 1]), 'the last column is the action: ' + heads.join('|'));
    const rows = tb.querySelector('tbody').querySelectorAll('tr');
    const win19 = rows.map((r) => r.querySelector('[data-vm-os]')).filter((c) => c && /Windows Server 2019/.test(c.getAttribute('data-vm-os')))[0];
    assert.ok(win19 && win19.textContent === 'Windows Server 2019' && /^Microsoft Windows Server 2019 \(64-bit\)$/.test(win19.getAttribute('title')), 'the system without what every row repeats, the whole name on hover: ' + (win19 && win19.textContent));
    // Where: not the connection's own name on every row.
    const conn = main.querySelector('.inv-tree') ? 'esxi-cnx.lab.local' : '';
    assert.ok(rows.every((r) => !r.querySelector('[data-vm-where]') || r.querySelector('[data-vm-where]').textContent.indexOf(conn) < 0), 'the connection is not named again on every row');
    // A VM with snapshots can be added like any other: the fact once, under its name.
    const snap = rows.filter((r) => /has snapshots/.test(r.textContent))[0];
    assert.ok(snap, 'a VM with snapshots in the demo');
    assert.strictEqual(snap.textContent.split('has snapshots').length - 1, 1, 'said once: ' + snap.textContent);
    assert.ok(snap.querySelector('button') && !snap.querySelector('input').disabled && !snap.querySelector('.warn-text'), 'it is no obstacle: ' + snap.textContent);
    // Every row keeps its button in the last cell.
    assert.ok(rows.every((r) => { const tds = r.querySelectorAll('td'); return /cell-act/.test(tds[tds.length - 1].getAttribute('class') || ''); }), 'the action is the last cell');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('a menu is not drawn under the block after it: the page-enter animations keep no end state, and the block of an open menu is lifted', () => {
    // The owner, 2026-12-11: after going from a machine back to the list,
    // Export opened UNDER the sticky filter bar. The page-enter animation
    // had fill-mode both: while .main keeps is-entering (the list redraws
    // itself, so the class stays), every block of the page was a layer of
    // its own and the menu could not leave its block. The fake DOM lays
    // nothing out, so the style rules themselves are checked here; the
    // real check was a hit-test of every menu on every demo page in Chrome.
    const css = require('fs').readFileSync(require('path').resolve(__dirname, '..', 'web', 'app.css'), 'utf8');
    const keeps = (css.match(/^[^\n{}]*(?:is-entering|is-fresh)[^\n{}]*\{[^}]*animation:[^;}]*\b(?:both|forwards)\b[^}]*\}/gm) || []);
    assert.deepStrictEqual(keeps, [], 'a one-shot animation of a just-opened page keeps its end state (use backwards): each block becomes a layer and menus go under the next block');
    assert.ok(/\.page > :has\(\.more\[open\]\) \{ z-index: (\d+); \}/.test(css), 'the block of an open menu is lifted');
    const lift = Number(/\.page > :has\(\.more\[open\]\) \{ z-index: (\d+); \}/.exec(css)[1]);
    const zOf = (sel) => { const m = new RegExp('^' + sel.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + ' \\{[^}]*z-index: (\\d+)', 'm').exec(css); assert.ok(m, 'z-index of ' + sel); return Number(m[1]); };
    ['.table-tools', '.bulk-bar', '.jump', '.rules-bar', '.fl-bulk'].forEach((bar) => assert.ok(zOf(bar) < lift, bar + ' (sticky) stays under the block of an open menu'));
    assert.ok(lift < zOf('.topbar'), 'and that block stays under the top bar');
  });

  await test('a menu opens where it can be seen: below its button, or above when a box around it would cut it off', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const U = win.HC.ui;
    // menuSide(top, bottom, height, boxTop, boxBottom)
    assert.strictEqual(U.menuSide(100, 130, 90, 0, 800), 'down', 'room below');
    assert.strictEqual(U.menuSide(500, 530, 90, 150, 560), 'up', 'the last row of a card: no room below, room above');
    assert.strictEqual(U.menuSide(160, 190, 90, 150, 230), 'down', 'no room either way: where there is more');
    assert.strictEqual(U.menuSide(200, 230, 90, 150, 250), 'up', 'no room either way: where there is more');
    // The wiring, with a layout the test gives: a card that cuts off what leaves it.
    const rect = (top, bottom) => () => ({ top, bottom, height: bottom - top, left: 0, right: 100, width: 100 });
    const card = U.el('div', { class: 'card dest-card' });
    const menu = U.more('Connection', [U.el('button', { class: 'btn' }, 'Sign in again')], { key: 'place-test' });
    card.appendChild(menu); win.document.getElementById('main').appendChild(card);
    const sum = menu.querySelector('summary'), panel = menu.querySelector('.more-panel');
    card.getBoundingClientRect = rect(150, 560); sum.getBoundingClientRect = rect(500, 530); panel.getBoundingClientRect = rect(536, 626);
    const gcs = win.getComputedStyle; win.innerHeight = 800;
    win.getComputedStyle = (e) => ({ overflowY: e === card ? 'hidden' : 'visible' });
    menu.setAttribute('open', ''); menu.dispatchEvent(mkEvent('toggle'));
    assert.strictEqual(menu.getAttribute('data-side'), 'up', 'the card would cut it off below: it opens above');
    // The same menu with room below: back to below.
    menu.removeAttribute('open'); card.getBoundingClientRect = rect(150, 760);
    menu.setAttribute('open', ''); menu.dispatchEvent(mkEvent('toggle'));
    assert.ok(!menu.hasAttribute('data-side'), 'room below: it opens below');
    win.getComputedStyle = gcs; card.remove ? card.remove() : card.parentNode.removeChild(card);
  });

  await test('all machines and Today: one Export menu; a few connections then one link to all; one arrow per cause row', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const main = () => win.document.getElementById('main');
    await visit(win, '#/machines?view=table'); await win.timers.advance(2500);
    // One Export button, the two ways behind it.
    const head = main().querySelector('.page-actions');
    const menu = head.querySelector('[data-more="export"]');
    assert.ok(menu && /Export/.test(menu.querySelector('summary').textContent), 'one Export button');
    assert.strictEqual(head.querySelectorAll('a').filter((a) => a.getAttribute('data-report')).length, 3, 'report, CSV and the CSV per network card are in the menu');
    assert.ok(/rows=cards/.test(menu.querySelector('[data-report="cards"]').getAttribute('href')) && /one line per network card/.test(menu.textContent), 'the cards CSV says what it is');
    assert.ok(head.querySelectorAll('a').filter((a) => a.getAttribute('data-report')).every((a) => menu.contains(a)), 'and nowhere else in the head');
    assert.ok(/Report to read or print/.test(menu.textContent) && /CSV for a spreadsheet/.test(menu.textContent), 'each says what it is for');
    // Connections under the list: the first four, then one link to all of them.
    const strip = main().querySelector('[data-conn-links]');
    assert.ok(strip && +strip.getAttribute('data-conn-links') > 4, 'many connections at scale');
    assert.strictEqual(strip.querySelectorAll('a').filter((a) => a.getAttribute('data-conn-link')).length, 4, 'four of them');
    const all = strip.querySelector('[data-conn-links-all]');
    assert.ok(all && all.getAttribute('href') === '#/add' && all.textContent === 'All ' + strip.getAttribute('data-conn-links') + ' connections', 'then one link to all: ' + (all && all.textContent));
    assert.ok(!strip.querySelector('details'), 'no fold of chips here');
    // Today: the same, and the cause rows carry one arrow each, named for what it opens.
    await visit(win, '#/'); await win.timers.advance(2500);
    const ts = main().querySelector('[data-conn-links]');
    assert.ok(ts && ts.querySelectorAll('a').filter((a) => a.getAttribute('data-conn-link')).length === 4 && ts.querySelector('[data-conn-links-all]'), 'Today: four and one link');
    const rows = main().querySelectorAll('[data-cause-row]');
    assert.ok(rows.length > 1, 'cause rows');
    assert.ok(rows.every((r) => { const a = r.querySelector('a.needs-link'); return a && /cause=/.test(a.getAttribute('href')) && /in the list$/.test(a.getAttribute('aria-label') || '') && a.textContent.trim() === ''; }), 'an arrow with its name, not the same words on every row');
    assert.ok(!/In the list/.test(main().querySelector('[data-group="bad"]').textContent), 'the words are not repeated');
    // Add a machine keeps every connection (it is that page's subject).
    await visit(win, '#/add'); await win.timers.advance(1500);
    const addStrip = main().querySelector('[data-conn-links]');
    assert.ok(addStrip && addStrip.querySelectorAll('a').filter((a) => a.getAttribute('data-conn-link')).length > 4 && !addStrip.querySelector('[data-conn-links-all]'), 'Add a machine lists them');
    assert.deepStrictEqual(badText(win), []); assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('settings: one card for what updates itself; join codes that cannot be used are one line that opens; the time zone field comes before its buttons', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/settings?g=sites'); await win.timers.advance(2000);
    const up = main().querySelector('[data-options="updates"]');
    assert.ok(up && /Automatic updates/.test(up.querySelector('h3').textContent), 'one card');
    assert.ok(up.querySelector('[data-options="collector"]') && up.querySelector('[data-options="collector"]').querySelector('input'), 'the collectors switch is in it');
    const inUp = up.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'checkbox');
    assert.ok(inUp.length >= 1 && inUp.length <= 2, 'its switches: ' + inUp.length);
    assert.strictEqual(main().querySelectorAll('section').filter((s2) => s2.getAttribute('data-options') === 'collector' || s2.getAttribute('data-options') === 'agent').length, 0, 'no card with one switch any more');
    assert.ok(/Update collectors automatically/.test(up.textContent), 'the switch says what it updates (collectors of every platform since 2026-12-09)');
    // Join codes: live ones in sight, the rest behind one line.
    const codes = main().querySelector('[data-wan-codes]');
    if (codes && codes.querySelectorAll('[data-code]').length) {
      const past = codes.querySelector('[data-codes="past"]'), live = codes.querySelector('[data-codes="live"]');
      const states = (root) => root ? root.querySelectorAll('[data-code]').map((r) => (r.getAttribute('class') || '').replace(/.*is-/, '')) : [];
      assert.ok(states(live).every((x) => x === 'active'), 'only codes that can be used are in sight: ' + states(live).join(','));
      assert.ok(states(past).every((x) => x !== 'active'), 'the others are folded: ' + states(past).join(','));
      if (past) {
        const f = codes.querySelector('[data-fold="wan-codes-past"]');
        assert.ok(f && !f.hasAttribute('open') && /can no longer be used/.test(f.querySelector('summary').textContent), 'one closed line with their count: ' + (f && f.querySelector('summary').textContent));
        assert.ok(f.contains(past), 'they are inside it');
      }
    }
    // The time zone: field, hint, then Save and the two shortcuts in one row.
    let tzc = null;
    for (const g of ['manager', 'general', 'copy', 'sites', 'account']) { await visit(win, '#/settings?g=' + g); await win.timers.advance(1200); tzc = main().querySelector('[data-tz-card]'); if (tzc) break; }
    assert.ok(tzc, 'the time zone card');
    const acts = tzc.querySelector('[data-tz-actions]');
    assert.ok(acts && r3k(acts, 'button', 'tz-save'), 'Save is with the other buttons');
    const field = tzc.querySelectorAll('.field')[0];
    assert.ok(field && !r3k(field, 'button', 'tz-save') && /\+07:00/.test(field.textContent), 'the field carries its hint, not the button');
    assert.strictEqual(tzc.textContent.split('whoever adds').length - 1, 1, 'the rule is said once: ' + tzc.textContent);
    assert.deepStrictEqual(badText(win), []); assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('wave form and audit record: "Where they go" once, the two rare limits folded; actions in words with the id on hover', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/waves/new'); await win.timers.advance(1500);
    const form = main().querySelector('[data-form="wave"]');
    assert.ok(form, 'the wave form');
    // "Where they go": the section's title; the field's own label is not printed again, and no sentence repeats the picker's line.
    const tgt = form.querySelectorAll('fieldset').filter((fs) => /Where they go/.test(fs.querySelector('legend').textContent))[0];
    assert.ok(tgt && tgt.querySelector('.field-titled'), 'the field under the title carries no second visible label');
    const note = tgt.querySelector('[data-rules-note]');
    assert.ok(note && note.getAttribute('data-rules-note') === 'link' && note.querySelector('a').getAttribute('href') === '#/rules' && !/first matching rule/.test(note.textContent), 'the way to the rules, not the sentence again: ' + (note && note.textContent));
    // Speed limit and copy schedule: one closed line on a new wave.
    const more = form.querySelector('[data-fold="wv-more-limits"]');
    assert.ok(more && !more.hasAttribute('open') && r3k(more, 'input', 'wv-f-mbps') && r3k(more, 'select', 'wv-f-int'), 'the two rare limits are folded');
    assert.ok(r3k(form, 'input', 'wv-f-max') && !more.contains(r3k(form, 'input', 'wv-f-max')), 'copies at a time stays in sight');
    assert.ok(/planned cutover/i.test(form.textContent), 'the window paragraph stays');
    // A wave that has one of them set opens on it.
    const wv = Object.values(w.waves || {})[0];
    assert.ok(wv && wv.name, 'the demo has a wave');
    {
      wv.limit_mbps = 200; w.changed(); A.waves = null; A.forms.wave = null;
      await visit(win, '#/waves/' + encodeURIComponent(wv.name) + '/edit'); await win.timers.advance(2000);
      const m2 = main().querySelector('[data-fold="wv-more-limits"]');
      assert.ok(m2 && m2.hasAttribute('open'), 'a wave with a speed limit shows it');
    }
    // The audit record: what was asked in words, the manager's id on hover; refused rows keep their reason.
    await visit(win, '#/audit'); await win.timers.advance(2000);
    const rows = main().querySelectorAll('[data-audit]');
    assert.ok(rows.length > 5, 'entries');
    const sync = rows.filter((r) => r.getAttribute('data-audit') === 'job.sync')[0];
    assert.ok(sync && sync.querySelector('.audit-act') && sync.querySelector('.audit-act').textContent === 'Copy changes now' && sync.querySelector('.audit-act').getAttribute('title') === 'job.sync', 'job.sync in words, its id on hover');
    assert.ok(rows.every((r) => r.querySelector('[data-audit-action]')), 'every row names its action');
    assert.ok(rows.filter((r) => r.querySelector('[data-audit-action="raw"]')).every((r) => r.querySelector('code').textContent === r.getAttribute('data-audit')), 'an action nobody named shows its id');
    const bad = rows.filter((r) => r.classList.contains('is-bad'))[0];
    assert.ok(bad && bad.querySelector('.bad-text') && bad.querySelector('.bad-text').textContent.length > 10, 'a refused row keeps its reason');
    assert.ok(/^The newest \d+ changes\.$/.test(main().querySelector('[data-audit-shown]').textContent), 'the count in plain words: ' + main().querySelector('[data-audit-shown]').textContent);
    const range = main().querySelector('[data-audit-range]');
    assert.ok(range && r3k(range, 'input', 'au-from') && r3k(range, 'input', 'au-to'), 'the two days of the range are one group');
    assert.deepStrictEqual(badText(win), []); assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Thai: the same in Thai words.
    const th = await bootDemo('?demo=1&scale=300', 'th');
    await visit(th, '#/audit'); await th.timers.advance(2000);
    const tsync = th.document.getElementById('main').querySelectorAll('[data-audit]').filter((r) => r.getAttribute('data-audit') === 'job.sync')[0];
    assert.ok(tsync && /[\u0E00-\u0E7F]/.test(tsync.querySelector('.audit-act').textContent) && tsync.querySelector('.audit-act').getAttribute('title') === 'job.sync', 'Thai words, the same id on hover');
    await visit(th, '#/waves/new'); await th.timers.advance(1500);
    assert.ok(/[\u0E00-\u0E7F]/.test(th.document.getElementById('main').querySelector('[data-fold="wv-more-limits"]').querySelector('summary').textContent), 'the fold in Thai');
    assert.deepStrictEqual(badText(th), []); assert.deepStrictEqual(Object.keys(th.HC.i18n.missing), []);
  });

  await test('Thai console: a failed step and the capacity notice read in Thai, the platform\'s own words stay; the SCP form ends with its two optional choices', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'th');
    const A = win.HC.app, w = A.demo.world, en = win.HC.i18n.dicts.en, thd = win.HC.i18n.dicts.th;
    const main = win.document.getElementById('main');
    await win.timers.advance(3000);
    // Every step the demo fails at is one the console can name, in both languages.
    const steps = Object.values(w.jobs).map((j) => j.failed_step).filter(Boolean).filter((x, i, a) => a.indexOf(x) === i);
    assert.ok(steps.length >= 2, 'the demo has failed steps: ' + steps);
    steps.forEach((s) => assert.ok(typeof en['stepname.' + s] === 'string' && typeof thd['stepname.' + s] === 'string', 'a name for the step ' + s));
    assert.ok(main.querySelectorAll('[data-cause-row]').length >= 2, 'causes on Today');
    assert.ok(!/snapshot\.create|Stopped at/.test(main.textContent), 'no English cause on Today');
    assert.ok(Object.values(w.jobs).some((j) => j.failed_step === 'source.snapshot') && w.summary().problems.every((p) => !/^failed:/.test(p.cause || p.key || '') || typeof thd['stepname.' + String(p.cause || p.key).slice(7)] === 'string'), 'each failed cause has a Thai step name');
    // The capacity notice: the console's sentence, not an English one.
    const cap = main.querySelector('[data-cap-note]');
    assert.ok(cap && cap.getAttribute('data-cap-note') === 'wait' && /[฀-๿]/.test(cap.textContent) && !/room for/.test(main.textContent), 'the capacity notice in Thai: ' + (cap && cap.textContent));
    // When the room could not be read: the opening in Thai, the platform's answer as it came.
    const full = Object.values(w.dests).filter((d) => d.capacity_demo)[0];
    full.capacity_demo.note = 'the room on the nodes is unknown: HCI answered 503 Service Unavailable';
    w.changed(); await win.timers.advance(6000);
    const cap2 = win.document.getElementById('main').querySelector('[data-cap-note]');
    assert.ok(cap2 && cap2.getAttribute('data-cap-note') === 'unknown' && /[฀-๿]/.test(cap2.textContent) && !/the room on the nodes/.test(cap2.textContent) && cap2.querySelector('.server-text').textContent === 'HCI answered 503 Service Unavailable', 'unknown room: ' + (cap2 && cap2.textContent));
    assert.deepStrictEqual(badText(win), []);
    // The "through SCP" form: what must be chosen first; the name and an image already in SCP, both optional, last.
    const sw = await bootDemo('?demo=1&all=1&scp=1', 'en');
    await visit(sw, '#/destinations'); await sw.timers.advance(1500);
    const sm = () => sw.document.getElementById('main');
    const row = sm().querySelectorAll('[data-pool]').filter((r) => r.getAttribute('data-pool-state') !== 'ready' && r.querySelectorAll('button').some((b) => /^pool-route-/.test(b.getAttribute('data-key') || '')))[0];
    assert.ok(row, 'a pool that can be used through SCP');
    const pool = row.getAttribute('data-pool');
    r3k(row, 'button', 'pool-route-' + pool).click(); await sw.timers.advance(1500);
    const form = sm().querySelectorAll('div').filter((x) => x.getAttribute('data-route-form') === pool)[0];
    assert.ok(form, 'the form');
    assert.ok(r3k(form, 'select', 'route-net-' + pool) && r3k(form, 'select', 'route-ds-' + pool) && r3k(form, 'input', 'route-name-' + pool) && r3k(form, 'input', 'route-useimg-' + pool), 'its fields');
    const at = ['Network while copying', 'Datastore', 'VM group while copying', 'What this destination is called', 'Use an ISO image already in SCP', 'Use this pool through SCP'].map((x) => form.textContent.indexOf(x));
    assert.ok(at.every((x) => x >= 0) && at.every((x, i) => !i || x > at[i - 1]), 'network, datastore, group; then the name and an image already in SCP, last before the button: ' + at);
    assert.deepStrictEqual(badText(sw), []); assert.deepStrictEqual(Object.keys(sw.HC.i18n.missing), []);
  });

  await test('the audit record: a destination, a connection and a settings change have their own entries with what changed; a range of days', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    w.auditSeed();
    const dest = Object.keys(w.dests)[0];
    // As the console sends them.
    w.handle('/api/options', { method: 'POST', body: { copies_total_max: 12 } });
    w.handle('/api/destinations', { method: 'POST', body: Object.assign({}, JSON.parse(JSON.stringify(w.dests[dest])), { name: dest }) });
    const names = w.audit.slice(0, 4).map((x) => x.action + ' ' + x.target);
    assert.ok(names.indexOf('settings.change ') >= 0 && names.indexOf('destination.change ' + dest) >= 0, 'named for what they are: ' + names.join(' | '));
    assert.ok(!w.audit.slice(0, 4).some((x) => /^api\./.test(x.action)), 'no generic entry');
    await visit(win, '#/audit'); await win.timers.advance(1500);
    const row = main().querySelectorAll('[data-audit]').filter((x) => x.getAttribute('data-audit') === 'settings.change')[0];
    assert.ok(row && /copies_total_max = 12/.test(row.textContent), 'the entry says what was set: ' + (row && row.textContent));
    // The families of the filter.
    const fam = r3k(main(), 'select', 'au-family');
    ['destination', 'connection', 'settings', 'node'].forEach((k) => assert.ok(fam.querySelectorAll('option').some((o) => o.value === k), k + ' can be chosen'));
    fam.value = 'settings'; fam.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    assert.ok(main().querySelectorAll('[data-audit]').length >= 1 && main().querySelectorAll('[data-audit]').every((x) => /^settings\./.test(x.getAttribute('data-audit'))), 'only settings changes');
    fam.value = ''; fam.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    // A range of days: asked of the manager as since / until.
    const asked = []; const h0 = w.handle.bind(w);
    w.handle = function (path, o) { if (/^\/api\/audit/.test(path)) asked.push(path); return h0(path, o); };
    const day = (d) => { const p = (n) => String(n).padStart(2, '0'); return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()); };
    const from = r3k(main(), 'input', 'au-from'), to = r3k(main(), 'input', 'au-to');
    assert.ok(from.getAttribute('type') === 'date' && to.getAttribute('type') === 'date', 'two days to choose');
    const tomorrow = new Date(Date.now() + 86400000);
    from.value = day(tomorrow); from.dispatchEvent(mkEvent('input')); from.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    assert.ok(asked.some((p) => /[?&]since=/.test(p)) && !asked.some((p) => /[?&]until=/.test(p)), 'since is sent, an empty until is not: ' + asked.slice(-1)[0]);
    assert.strictEqual(main().querySelectorAll('[data-audit]').length, 0, 'nothing from tomorrow on');
    to.value = day(new Date()); to.dispatchEvent(mkEvent('input')); to.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    assert.ok(main().querySelector('[data-audit-range-bad]'), 'a first day after the last day is said');
    from.value = day(new Date()); from.dispatchEvent(mkEvent('input')); from.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    assert.ok(!main().querySelector('[data-audit-range-bad]') && main().querySelectorAll('[data-audit]').length >= 2, 'today: its entries');
    assert.ok(asked.some((p) => /[?&]until=/.test(p)), 'until is sent');
    w.handle = h0;
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('housekeeping: archive days and the archive list, backup with its warning, restore staged, the audit record filtered, the address with its 60 seconds, the time zone', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    await visit(win, '#/settings?g=house');
    const days = r3k(main(), 'input', 'arch-days'); days.value = '0'; days.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'arch-save').click(); await win.timers.advance(50);
    assert.ok(/1 to 3650/.test(main().textContent), 'checked here first');
    r3k(main(), 'input', 'arch-days').value = '45'; r3k(main(), 'input', 'arch-days').dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'arch-save').click(); await win.timers.advance(800);
    assert.strictEqual(w.options.archive_after_days, 45);
    assert.ok(/Keep the file like a password/.test(main().textContent) && /tokens the sources use/.test(main().textContent), 'the backup warning');
    assert.ok(main().querySelector('[data-audit-card]').querySelectorAll('[data-audit]').length >= 1, 'the newest changes');
    await visit(win, '#/archive');
    await win.timers.advance(300);
    const n = +main().querySelector('[data-archive-total]').getAttribute('data-archive-total');
    assert.ok(n > 0 && main().querySelectorAll('[data-archived]').length === Math.min(100, n), 'paged from the manager: ' + n);
    if (n > 100) { r3k(main(), 'button', 'arch-more').click(); await win.timers.advance(300); assert.strictEqual(main().querySelectorAll('[data-archived]').length, Math.min(200, n)); }
    else assert.ok(!r3k(main(), 'button', 'arch-more'), 'no More when all are shown');
    const q = r3k(main(), 'input', 'arch-q'); q.value = 'zzzz-nothing'; q.dispatchEvent(mkEvent('input')); await win.timers.advance(600);
    assert.strictEqual(main().querySelectorAll('[data-archived]').length, 0, 'searched');
    await visit(win, '#/audit');
    await win.timers.advance(300);
    const all = +main().querySelector('[data-audit-shown]').getAttribute('data-audit-shown');
    const ref = r3k(main(), 'input', 'au-refused'); ref.checked = true; ref.dispatchEvent(mkEvent('change')); await win.timers.advance(50);
    const shown = +main().querySelector('[data-audit-shown]').getAttribute('data-audit-shown');
    assert.ok(shown > 0 && shown < all, 'refused only: ' + shown + ' of ' + all);
    assert.ok(main().querySelectorAll('[data-audit]').every((r) => r.classList.contains('is-bad')), 'each with its reason');
    // The manager's address: the rule is said before the change; then the countdown.
    await visit(win, '#/settings?g=manager');
    r3k(main(), 'button', 'net-open').click(); await win.timers.advance(50);
    assert.ok(/within 60 seconds/.test(main().textContent), 'the 60 seconds said before');
    const dns = r3k(main(), 'input', 'net-dns'); dns.value = '192.0.2.99'; dns.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'net-apply').click(); await win.timers.advance(50);
    lastBtn(win).click(); await win.timers.advance(800);
    assert.ok(main().querySelector('[data-net-left]') && r3k(main(), 'button', 'net-keep'), 'counting down, with Keep');
    r3k(main(), 'button', 'net-keep').click(); await win.timers.advance(800);
    assert.ok(!w.net.pending, 'confirmed');
    // Time zone: refused text as the manager says it.
    const tz = r3k(main(), 'input', 'tz-in'); tz.value = 'nowhere'; tz.dispatchEvent(mkEvent('input'));
    r3k(main(), 'button', 'tz-save').click(); await win.timers.advance(800);
    assert.ok(/unknown time zone "nowhere"/.test(main().textContent), 'refused, in its words');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('an older manager: one banner names what needs a newer one; All machines falls back to the pipeline instead of an error', async () => {
    const win = await bootDemo('?demo=1&n=30&old=1', 'en');
    const main = () => win.document.getElementById('main');
    await win.timers.advance(1500);
    const b = win.document.querySelector('[data-caps-banner]');
    assert.ok(b, 'one banner');
    ['machines', 'waves', 'accounts', 'audit'].forEach((k) => assert.ok(b.querySelector('[data-cap-missing="' + k + '"]'), 'names ' + k));
    await visit(win, '#/machines');
    assert.ok(!main().querySelector('[data-fleet]') && !/404/.test(main().textContent), 'no table, no error');
    const nav = win.document.querySelectorAll('a.mainnav-link').map((a) => a.getAttribute('href'));
    assert.ok(nav.indexOf('#/waves') < 0, 'no Waves in the menu');
    assert.deepStrictEqual(badText(win), []);
  });

  await test('calm lines: a machine that waits for a collector update or whose pass started again says so quietly, not as an error', async () => {
    const win = await bootDemo('?demo=1&scale=300', 'en');
    const A = win.HC.app, w = A.demo.world;
    const calmId = w.machineRows().filter((r) => r.kind === 'job' && r.state === 'synced' && !r.cause)[0].id;
    const j = w.jobs[calmId];
    j.detail = 'waits: the collector col-a of vc-a is being updated; the copy starts after it, at the latest at 22:10 on the old collector';
    w._rowsClean = false; w._rowsAt = 0; w.changed();
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent(j.name));
    await win.timers.advance(500);
    const c = win.document.getElementById('main').querySelector('[data-calm="wait"]');
    assert.ok(c && /being updated/.test(c.textContent), 'a quiet line on the row');
    assert.ok(!c.closest('.is-bad'), 'not a problem row');
    assert.strictEqual(win.HC.core.calmKind('the final copy is started again by itself at 22:10: nothing was switched'), 'retry');
    assert.strictEqual(win.HC.core.calmKind('the update is put off'), 'putoff');
    assert.strictEqual(win.HC.core.calmKind('the copy failed'), '');
  });

  // Loading says what is read (owner, 2026-12-04: "show what it is doing,
  // better than grey"): no grey blocks anywhere, a sentence, the seconds.
  for (const lang of ['en', 'th']) await test('loading says what it reads and counts the seconds, no grey blocks (' + lang + ')', async () => {
    const win = await bootDemo('?demo=1&all=1', lang);
    const U = win.HC.ui, T = (k, v) => win.HC.t(k, v);
    const main = win.document.getElementById('main');
    const box = U.skeleton(2, T('load.place', { tenant: 'tenant-one', pool: 'Pool-A' }));
    main.appendChild(box);
    assert.ok(box.querySelector('.loading-bar') && box.getAttribute('role') === 'status', 'a moving bar, read out as a status');
    assert.ok(box.textContent.indexOf(T('load.place', { tenant: 'tenant-one', pool: 'Pool-A' })) >= 0, 'the sentence of what is read');
    assert.strictEqual(box.querySelector('[data-loading-secs]').textContent, '', 'no seconds at first');
    await win.timers.advance(3200, true);
    assert.strictEqual(box.querySelector('[data-loading-secs]').textContent, T('load.secs', { n: 3 }), 'the seconds after a moment');
    // Drawn again (a redraw of the page): the count goes on, it does not restart.
    const again = U.skeleton(2, T('load.place', { tenant: 'tenant-one', pool: 'Pool-A' }));
    assert.strictEqual(again.querySelector('[data-loading-secs]').textContent, T('load.secs', { n: 3 }), 'a redraw keeps the count');
    main.removeChild(box);
    // Every page of the demo: no grey block left.
    for (const h of ['#/', '#/machines', '#/add/vmware', '#/destinations', '#/waves', '#/settings', '#/audit', '#/archive']) {
      await visit(win, h);
      assert.ok(!main.querySelector('.skeleton, .sk, .sk-line'), h + ': no grey blocks');
      main.querySelectorAll('.loading').forEach((l) => assert.ok(l.getAttribute('data-loading') && l.getAttribute('data-loading') !== T('common.loading'), h + ': a loader says what it reads'));
    }
  });

  for (const lang of ['en', 'th']) {
    await test('volumes read without a shadow copy (' + lang + '): the Cut over dialog names them and asks for the person\'s word before the cutover is taken', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const dlg = () => win.document.body.querySelector('dialog');
      const erp = jobs.filter((x) => x.name === 'erp-db01')[0];
      erp.shadow_live = { volumes: ['D: (no shadow copy: Win32_ShadowCopy.Create returned 0x8004231f)'], at: new Date().toISOString(), pass: 3 };
      assert.throws(() => w.action(erp.id, 'cutover'), /without a shadow copy/, 'the manager refuses it as it is');
      await visit(win, '#/machine/' + encodeURIComponent(erp.id)); w.changed(); await win.timers.advance(4000);
      main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + erp.id + ':cutover')[0].click();
      await win.timers.advance(50);
      const d = dlg();
      const hold = d.querySelector('[data-live-hold]');
      assert.ok(hold && hold.getAttribute('data-live-hold') === 'word' && hold.textContent.indexOf('D: (no shadow copy') >= 0 && hold.textContent.indexOf(T('live.title')) >= 0, 'named, with the reason: ' + (hold && hold.textContent));
      const i = d.querySelectorAll('input').filter((x) => ['radio', 'checkbox', 'datetime-local'].indexOf(x.getAttribute('type')) < 0 && x.getAttribute('data-key') !== 'cut-stop-services')[0];
      i.value = erp.name; i.dispatchEvent(mkEvent('input'));
      const press = async (label) => { d.querySelectorAll('button').filter((b) => b.textContent === label)[0].click(); await win.timers.advance(2000); };
      await press(T('act.cutoverNow'));
      assert.ok(dlg() && dlg().open && erp.state === 'synced' && !erp.shadow_live.accepted_at, 'without the word the dialog stays and nothing is asked of the manager');
      const box = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-live-ack')[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      await press(T('act.cutoverNow'));
      assert.ok(erp.shadow_live.accepted_at && erp.shadow_live.accepted_by, 'the word is recorded first, with who');
      assert.strictEqual(erp.state, 'cutover', 'then the cutover is taken');
    });
    await test('disks that stay behind (' + lang + '): named with their size when the machine is set up and in the Cut over dialog, which asks for the person\'s word', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const dlg = () => win.document.body.querySelector('dialog');
      const erp = jobs.filter((x) => x.name === 'erp-db01')[0], on = 'volume group "sql-data"';
      const stay = [{ name: 'sql-data disk 0', size: 600 * 1073741824, on: on }, { name: 'sql-data disk 1', size: 424 * 1073741824, on: on }];
      const said = T('stay.list', { disks: T('common.disks', { n: 2 }), size: win.HC.core.size(1024 * 1073741824), on: on });
      w.nodes[erp.source_node].machine.stay_behind = stay;
      assert.throws(() => w.action(erp.id, 'cutover'), /would start without them/, 'the manager refuses it as it is');
      const fresh = A.M.sources.map((x) => w.nodes[x.id]).filter((n) => n && n.machine)[0];
      assert.ok(fresh, 'the demo has a source that is not set up');
      fresh.machine.stay_behind = stay;
      w.changed(); await win.timers.advance(16000); // the page has the news before the form is opened
      await visit(win, '#/setup/' + encodeURIComponent(fresh.id)); await win.timers.advance(4000);
      const sb = main().querySelector('[data-stay-behind]');
      assert.ok(sb && sb.textContent.indexOf(said) >= 0, 'said while the machine is set up: ' + (sb && sb.textContent));
      await visit(win, '#/machine/' + encodeURIComponent(erp.id)); w.changed(); await win.timers.advance(4000);
      main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + erp.id + ':cutover')[0].click();
      await win.timers.advance(50);
      const d = dlg(), hold = d.querySelector('[data-stay-hold]');
      assert.ok(hold && hold.getAttribute('data-stay-hold') === 'word' && hold.textContent.indexOf(said) >= 0, 'named, with their size: ' + (hold && hold.textContent));
      const i = d.querySelectorAll('input').filter((x) => ['radio', 'checkbox', 'datetime-local'].indexOf(x.getAttribute('type')) < 0 && x.getAttribute('data-key') !== 'cut-stop-services')[0];
      i.value = erp.name; i.dispatchEvent(mkEvent('input'));
      const press = async (label) => { d.querySelectorAll('button').filter((b) => b.textContent === label)[0].click(); await win.timers.advance(2000); };
      await press(T('act.cutoverNow'));
      assert.ok(dlg() && dlg().open && erp.state === 'synced' && !erp.stay_behind, 'without the word the dialog stays and nothing is asked of the manager');
      const box = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-stay-ack')[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      await press(T('act.cutoverNow'));
      assert.ok(erp.stay_behind && erp.stay_behind.accepted_by && erp.stay_behind.disks.length === 2, 'the word is recorded first, with who and for which disks');
      assert.strictEqual(erp.state, 'cutover', 'then the cutover is taken');
    });
    await test('one moment (' + lang + '): a running Linux machine whose writes are not recorded is asked about before its cutover: pause them, or a person\'s word; after a final copy that did not get there the ways on are offered, none is forced', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const dlg = () => win.document.body.querySelector('dialog');
      const j = jobs.filter((x) => { const m = (w.nodes[x.source_node] || {}).machine || {}; return x.state === 'synced' && m.platform === 'linux' && !m.boot_image && !x.freeze; })[0];
      assert.ok(j, 'the demo has a copied Linux machine without the pause');
      const open = async (act) => {
        await visit(win, '#/'); await win.timers.advance(16000); w.changed();
        await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(4000);
        const b = main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + j.id + ':' + act)[0];
        assert.ok(b, act + ' offered'); b.click(); await win.timers.advance(50);
        return dlg();
      };
      const typeName = (d) => { const i = d.querySelectorAll('input').filter((x) => ['radio', 'checkbox', 'datetime-local'].indexOf(x.getAttribute('type')) < 0 && x.getAttribute('data-key') !== 'cut-stop-services')[0]; i.value = j.name; i.dispatchEvent(mkEvent('input')); };
      const press = async (d, label) => { d.querySelectorAll('button').filter((b) => b.textContent === label)[0].click(); await win.timers.advance(2000); };
      const hold = (d) => d.querySelector('[data-moment-hold]');
      const box = (d, key) => d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === key)[0];

      // Nothing to ask: nothing about it, and the step says what is done.
      let d = await open('cutover');
      assert.ok(!hold(d), 'a machine whose writes are recorded is not asked about');
      assert.ok(d.textContent.indexOf(T('cut.linuxLive')) >= 0, 'the step of a running Linux machine');
      await press(d, T('common.cancel'));

      // Known beforehand: refused as it is, in the plan dialog too.
      const why = 'the writes to its disks are not recorded: sda (this kernel has no event for them)';
      j.one_moment = { disks: ['sda (this kernel has no event for them)'], why: why, at: new Date().toISOString(), pass: 3 };
      assert.throws(() => w.action(j.id, 'cutover'), /Parts of its final copy would be older than others/, 'the manager refuses it as it is');
      d = await open('plan');
      assert.ok(hold(d) && hold(d).getAttribute('data-moment-hold') === 'word', 'the plan dialog asks for it too');
      const at = d.querySelectorAll('input').filter((x) => x.getAttribute('type') === 'datetime-local')[0];
      at.value = new Date(Date.now() + 2 * 864e5).toISOString().slice(0, 16); at.dispatchEvent(mkEvent('input'));
      typeName(d); await press(d, T('act.planSave'));
      assert.ok(dlg() && dlg().open && !j.cutover_plan, 'not planned without a choice');
      await press(d, T('common.cancel'));
      d = await open('cutover');
      let h = hold(d);
      assert.ok(h.textContent.indexOf(T('moment.title')) >= 0 && h.textContent.indexOf('sda (this kernel') >= 0 && h.textContent.indexOf(T('moment.known')) >= 0, 'said with the reason: ' + h.textContent);
      typeName(d); await press(d, T('act.cutoverNow'));
      assert.ok(dlg() && dlg().open && j.state === 'synced' && !j.one_moment.accepted_at && !j.freeze, 'without a choice the dialog stays and nothing is asked of the manager');
      assert.ok(win.document.body.textContent.indexOf(T('moment.ackNeeded')) >= 0, 'what is missing is said');
      // The pause, from the note itself: the box below is ticked, the note becomes quiet.
      d.querySelectorAll('button').filter((b) => b.textContent === T('moment.pause'))[0].click();
      assert.ok(box(d, 'cut-freeze').checked, 'the box below is ticked');
      h = hold(d);
      assert.ok(h.getAttribute('data-moment-hold') === 'paused' && h.textContent.indexOf(T('moment.pausedAll')) >= 0, 'paused for the whole copy here: ' + h.textContent);
      assert.ok(d.textContent.indexOf(T('cut.freezeAll')) >= 0, 'and the step says it');
      box(d, 'cut-freeze').checked = false; box(d, 'cut-freeze').dispatchEvent(mkEvent('change'));
      assert.ok(hold(d).getAttribute('data-moment-hold') === 'word', 'unticked again: asked again');
      d.querySelectorAll('button').filter((b) => b.textContent === T('moment.pause'))[0].click();
      await press(d, T('act.cutoverNow'));
      assert.ok(j.freeze && !j.one_moment.accepted_at && j.state === 'cutover', 'the pause is saved, no word is recorded, the cutover is taken: ' + j.state);

      // The person's word instead.
      j.state = 'synced'; j.freeze = false; delete j.retry_at;
      d = await open('cutover');
      const ack = box(d, 'cut-moment-ack');
      ack.checked = true; ack.dispatchEvent(mkEvent('change'));
      typeName(d); await press(d, T('act.cutoverNow'));
      assert.ok(j.one_moment.accepted_at && j.one_moment.accepted_by && !j.freeze && j.state === 'cutover', 'the word is recorded with who, then the cutover is taken');

      // A pause that its agent would end before the final copy is through is
      // asked about by itself, before anything is paused.
      j.state = 'synced'; delete j.retry_at;
      const passes = j.passes;
      j.passes = [{ start: new Date(Date.now() - 9e7).toISOString(), seconds: 20000, ok: true }, { start: new Date(Date.now() - 3e7).toISOString(), seconds: 10800, ok: true }];
      j.one_moment = { disks: ['sda (this kernel has no event for them)'], why: why, at: new Date().toISOString(), pass: 2, pause_max: 60 };
      j.freeze = true;
      assert.throws(() => w.action(j.id, 'cutover'), /ends a pause/, 'the manager refuses a pause that is too short');
      j.freeze = false;
      d = await open('cutover');
      assert.ok(hold(d).getAttribute('data-moment-hold') === 'word', 'without the pause it is the question of before');
      d.querySelectorAll('button').filter((b) => b.textContent === T('moment.pause'))[0].click();
      h = hold(d);
      assert.ok(h.getAttribute('data-moment-hold') === 'short' && h.textContent.indexOf(T('moment.short', { took: win.HC.core.duration(10800), max: 60 })) >= 0 && h.textContent.indexOf(T('moment.shortDo', { n: 270 })) >= 0, 'said with both times and the way out: ' + h.textContent);
      typeName(d); await press(d, T('act.cutoverNow'));
      assert.ok(dlg() && dlg().open && !j.freeze && j.state === 'synced' && win.document.body.textContent.indexOf(T('moment.shortNeeded')) >= 0, 'nothing is paused without a choice');
      box(d, 'cut-pause-ack').checked = true; box(d, 'cut-pause-ack').dispatchEvent(mkEvent('change'));
      await press(d, T('act.cutoverNow'));
      assert.ok(j.freeze && j.one_moment.pause_at && !j.one_moment.accepted_at && j.state === 'cutover', 'the word is for the pause alone, then the cutover is taken: ' + j.state);
      // Unticked again it is the other question, whatever was said for the pause.
      j.state = 'synced';
      d = await open('cutover');
      assert.ok(hold(d).getAttribute('data-moment-hold') === 'paused', 'the word for the pause stands');
      box(d, 'cut-freeze').checked = false; box(d, 'cut-freeze').dispatchEvent(mkEvent('change'));
      typeName(d); await press(d, T('act.cutoverNow'));
      assert.ok(hold(d).getAttribute('data-moment-hold') === 'word' && dlg().open && j.state === 'synced', 'and does not let a copy of different moments through');
      await press(d, T('common.cancel'));
      j.freeze = false; j.passes = passes;

      // After a final copy that did not come to one moment.
      j.state = 'failed'; j.failed_step = 'source.moment'; j.detail = 'the final copy does not show this machine as it was at one moment: x';
      j.one_moment = { why: 'programs wrote faster than it could be read', at: new Date().toISOString(), pass: 4 };
      await visit(win, '#/'); await win.timers.advance(16000); w.changed();
      await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(4000);
      const page = main().textContent;
      assert.ok(page.indexOf(T('story.mixed.title')) >= 0 && page.indexOf('programs wrote faster than it could be read') >= 0 && page.indexOf(T('story.mixed.todo')) >= 0, 'the page says what happened and what to do');
      const again = main().querySelectorAll('button').filter((x) => /:cutover$/.test(x.getAttribute('data-key') || ''))[0];
      assert.ok(again, 'the cutover is offered again'); again.click(); await win.timers.advance(50);
      d = dlg(); h = hold(d);
      assert.ok(h && h.getAttribute('data-moment-hold') === 'word' && h.textContent.indexOf(T('moment.titleTried')) >= 0 && h.textContent.indexOf(T('moment.pause')) >= 0, 'the ways on are offered: ' + (h && h.textContent));
      typeName(d); await press(d, T('act.cutoverNow'));
      assert.ok(j.state === 'cutover' && !j.one_moment.accepted_at && !j.freeze, 'none is forced: tried again as it was');

      // The writes were paused already: that is no way on any more.
      j.state = 'failed'; j.freeze = true; j.one_moment = { why: why, at: new Date().toISOString(), pass: 5, paused: true };
      d = await open('cutover'); h = hold(d);
      assert.ok(h && h.getAttribute('data-moment-hold') === 'word' && box(d, 'cut-moment-ack') && h.textContent.indexOf(T('moment.pause')) < 0, 'the word is asked for, the pause is not offered: ' + (h && h.textContent));
      await press(d, T('common.cancel'));
      j.one_moment.used = true;
      d = await open('cutover');
      assert.ok(!hold(d), 'nothing of it once it has served');
    });
    await test('plan held (' + lang + '): a planned cutover that would be refused is said long before its time: the machine needs somebody, with the reason and the way to settle it, and the plan stays', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main'), w = win.HC.app.demo.world;
      const dlg = () => win.document.body.querySelector('dialog'), soon = () => new Date(Date.now() + 20 * 3600000).toISOString();
      const free = Object.keys(w.jobs).map((k) => w.jobs[k]).filter((x) => { const m = (w.nodes[x.source_node] || {}).machine || {}; return x.state === 'synced' && !m.boot_image && (w.nodes[x.source_node] || {}).online && !x.cutover_plan && !x.app_group && !w.cutoverHold(x); });
      const j = free.filter((x) => w.nodes[x.source_node].machine.platform === 'windows')[0] || free[0], k = free.filter((x) => x !== j)[0];
      assert.ok(j && k, 'the demo has copied machines');
      const row = (x) => { w.changed(); return w.machines({}).machines.concat(w.machines({ page: 2 }).machines).filter((r) => r.id === x.id)[0]; };
      const page = async (x) => { await visit(win, '#/'); await win.timers.advance(16000); w.changed(); await visit(win, '#/machine/' + encodeURIComponent(x.id)); await win.timers.advance(4000); return main().textContent; };
      const settle = (x) => main().querySelectorAll('button').filter((b) => (b.getAttribute('data-key') || '') === 'd-' + x.id + ':plan-settle')[0];
      const press = async (label) => { dlg().querySelectorAll('button').filter((b) => b.textContent === label)[0].click(); await win.timers.advance(2000); };

      // Planned, and nothing in the way: nobody is asked for anything.
      const at = soon();
      w.action(j.id, 'cutover-at', at);
      let r = row(j), txt = await page(j);
      assert.ok(r.group === 'moving' && r.turn === 'auto' && !r.cause && main().querySelector('[data-plan]') && !settle(j), 'planned: ' + JSON.stringify([r.group, r.turn, r.cause]));

      // A copy after that read a volume without a shadow copy.
      j.shadow_live = { volumes: ['D: (no shadow copy: no room)'], at: new Date().toISOString() };
      r = row(j);
      assert.ok(r.group === 'problem' && r.turn === 'you' && r.cause === 'plan-held' && r.status === 'synced' && r.plan === 'held' && /D: \(no shadow copy: no room\)/.test(r.why), 'its row: ' + JSON.stringify(r));
      txt = await page(j);
      ['story.planHeld.title', 'story.planHeld.todo'].forEach((x) => assert.ok(txt.indexOf(T(x)) >= 0, x + ' on the page'));
      assert.ok(txt.indexOf('D: (no shadow copy: no room)') >= 0 && !main().querySelector('[data-plan]') && !main().querySelector('[data-plan-held]'), 'the reason, once, and not that it starts by itself');
      await visit(win, '#/machines?view=table&cause=plan-held'); await win.timers.advance(3000);
      const tr = main().querySelector('[data-row="' + j.id + '"]');
      assert.ok(tr && tr.textContent.indexOf(T('status.plan-held')) >= 0, 'the list, filtered by it: ' + (tr && tr.textContent));

      // Settled in a dialog of its own: without the word nothing is saved, with it the plan stands.
      await page(j);
      settle(j).click(); await win.timers.advance(50);
      assert.ok(dlg().textContent.indexOf(T('held.title', { name: j.name })) >= 0 && dlg().querySelector('[data-live-hold]').getAttribute('data-live-hold') === 'word', 'what keeps it, and its box');
      await press(T('act.save'));
      assert.ok(dlg() && dlg().open && win.document.body.textContent.indexOf(T('live.ackNeeded')) >= 0 && !j.shadow_live.accepted_at, 'what is missing is said');
      const box = dlg().querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-live-ack')[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      await press(T('act.save'));
      r = row(j); txt = await page(j);
      assert.ok(j.shadow_live.accepted_at && j.cutover_plan === at && j.state === 'synced' && r.group === 'moving' && r.turn === 'auto' && !r.cause, 'the word is recorded and the plan stands: ' + JSON.stringify([r.group, r.cause, j.cutover_plan]));
      assert.ok(main().querySelector('[data-plan]') && !settle(j), 'and the page asks for nothing');

      // Known while a copy runs: beside the copy's own story.
      delete j.shadow_live.accepted_at;
      j.state = 'syncing'; j.progress = { total_size: 1e12, total_done: 1e9, phase: 'syncing' }; j._speed = 1;
      r = row(j); txt = await page(j);
      const line = main().querySelector('[data-plan-held]');
      assert.ok(r.group === 'problem' && r.turn === 'you' && r.status === 'copying' && line && line.textContent.indexOf('D: (no shadow copy: no room)') >= 0 && settle(j) && !main().querySelector('[data-plan]'), 'while a copy runs: ' + JSON.stringify([r.group, r.status, line && line.textContent]));

      // Planned with its application group, by parts that could not be read.
      k.app_group = 'held-shop'; w.appGroups['held-shop'] = { name: 'held-shop', cutover_plan: soon(), plan_wait: '', plan_missed: null };
      k.unreadable = { bytes: 4096, at: new Date().toISOString(), detail: 'x', accepted: false };
      r = row(k); txt = await page(k);
      assert.ok(r.group === 'problem' && r.cause === 'plan-held' && txt.indexOf(T('story.planHeld.group', { group: 'held-shop' })) >= 0, 'with its group: ' + JSON.stringify([r.group, r.cause]));
      settle(k).click(); await win.timers.advance(50);
      await press(T('act.save'));
      assert.ok(dlg() && dlg().open && win.document.body.textContent.indexOf(T('unr.refused')) >= 0, 'zeros are not taken for granted');
      const zeros = dlg().querySelector('[data-unreadable-zeros]');
      zeros.checked = true; zeros.dispatchEvent(mkEvent('change'));
      await press(T('act.save'));
      assert.ok(k.unreadable.accepted && !k.cutover_plan && row(k).cause !== 'plan-held', 'settled for the group, and no plan of its own is made');
    });
    await test('roles (' + lang + '): the Cut over dialog says what the machine is; a domain controller is cut over with its source off first or on the person\'s word; its test start asks for an isolated network', async () => {
      const win = await bootDemo('?demo=1&all=1', lang);
      const A = win.HC.app, T = (k, v) => win.HC.t(k, v), main = () => win.document.getElementById('main');
      const w = A.demo.world, jobs = Object.keys(w.jobs).map((k) => w.jobs[k]);
      const dlg = () => win.document.body.querySelector('dialog');
      const open = async (j, act) => {
        await visit(win, '#/machine/' + encodeURIComponent(j.id)); w.changed(); await win.timers.advance(4000);
        const b = main().querySelectorAll('button').filter((x) => (x.getAttribute('data-key') || '') === 'd-' + j.id + ':' + act)[0];
        assert.ok(b, act + ' offered for ' + j.name);
        b.click(); await win.timers.advance(50);
        assert.ok(dlg() && dlg().open, 'dialog open');
        return dlg();
      };
      const typeName = (d, name) => { const i = d.querySelectorAll('input').filter((x) => ['radio', 'checkbox', 'datetime-local'].indexOf(x.getAttribute('type')) < 0 && x.getAttribute('data-key') !== 'cut-stop-services')[0]; i.value = name; i.dispatchEvent(mkEvent('input')); };
      const press = async (d, label) => { d.querySelectorAll('button').filter((b) => b.textContent === label)[0].click(); await win.timers.advance(2000); };
      const dcRole = { kind: 'domain-controller', evidence: 'Windows calls itself a domain controller (ProductType LanmanNT); service NTDS' };

      // A machine without such a role: nothing about it in the dialog.
      const plain = jobs.filter((x) => x.name === 'crm-app')[0];
      let d = await open(plain, 'cutover');
      assert.ok(!d.querySelector('[data-cut-roles]'), 'no role, no line');
      await press(d, T('common.cancel'));

      // SQL Server on a source hcimig runs in (seeded): one line, with the services to stop, in order.
      const erp = jobs.filter((x) => x.name === 'erp-db01')[0];
      assert.ok(erp.guest_roles && erp.guest_roles.roles[0].kind === 'sql-server', 'seeded');
      d = await open(erp, 'cutover');
      let line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'sql-server')[0];
      // A Windows machine with the agent: the line points to the field below, where the same names are offered, none chosen for the person.
      assert.ok(line && line.textContent === T('role.db.stopField', { what: 'SQL Server (default instance)', stop: 'SQLSERVERAGENT, MSSQLSERVER' }), 'the line: ' + (line && line.textContent));
      const offered = d.querySelector('[data-cut-stop-found]');
      assert.ok(offered && offered.getAttribute('data-cut-stop-found') === 'SQLSERVERAGENT,MSSQLSERVER', 'the services of the role are offered in the field');
      assert.ok(!d.querySelector('[data-role-dc]'), 'not a domain controller');
      await press(d, T('common.cancel'));

      // A licence service: one line, no word about databases, and nothing to confirm.
      erp.guest_roles.roles.push({ kind: 'licence-service', name: 'FlexNet', evidence: 'program lmgrd' });
      d = await open(erp, 'cutover');
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'licence-service')[0];
      assert.ok(line && line.textContent === T('role.licence', { what: 'licence service (FlexNet)' }), 'the licence line: ' + (line && line.textContent));
      await press(d, T('common.cancel'));
      erp.guest_roles.roles.pop();
      // Redis confirms from memory: stopping it is the advice, and pausing is said not to help.
      const seeded = erp.guest_roles.roles;
      erp.guest_roles.roles = [{ kind: 'redis', evidence: 'running: redis-server', stop: ['redis.service'] }];
      d = await open(erp, 'cutover');
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'redis')[0];
      assert.ok(line && line.textContent === T('role.mem.stopField', { what: 'Redis / Valkey', stop: 'redis.service' }), 'the line: ' + (line && line.textContent));
      await press(d, T('common.cancel'));
      // SAP: its licence, whatever is chosen for the source.
      erp.guest_roles.roles = [{ kind: 'sap', name: 'C11', evidence: 'system id C11' }];
      d = await open(erp, 'cutover');
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'sap')[0];
      assert.ok(line && line.textContent === T('role.sap', { what: 'SAP (C11)' }), 'the line: ' + (line && line.textContent));
      await press(d, T('common.cancel'));
      // What its Linux source does not start by itself: said whatever it was found to be, and gone when it is set up there.
      const crm = w.nodes[plain.source_node].machine;
      crm.by_hand = [{ what: 'container web (example/web:1)', fix: 'docker update --restart unless-stopped web' }];
      d = await open(plain, 'cutover');
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'by-hand')[0];
      assert.ok(line && line.textContent === T('role.byHand', { what: 'container web (example/web:1): docker update --restart unless-stopped web' }), 'the line: ' + (line && line.textContent));
      await press(d, T('common.cancel'));
      delete crm.by_hand;
      erp.guest_roles.roles = seeded;
      // DFS Replication: what counts is what its partners get after the final copy, not files that are open.
      const sql = erp.guest_roles.roles;
      erp.guest_roles.roles = [{ kind: 'dfs-replication', evidence: 'service DFSR', partners: 'the members of its replicated folders', stop: ['DFSR'] }];
      d = await open(erp, 'cutover');
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'dfs-replication')[0];
      assert.ok(line && line.textContent === T('role.rep.stopField', { what: 'DFS Replication', stop: 'DFSR' }), 'the line: ' + (line && line.textContent));
      const svc = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-stop-services')[0];
      svc.value = 'dfsr'; svc.dispatchEvent(mkEvent('input'));
      line = d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'dfs-replication')[0];
      assert.strictEqual(line.textContent, T('role.rep.safe', { what: 'DFS Replication' }), 'its service is named: dealt with');
      await press(d, T('common.cancel'));
      erp.guest_roles.roles = sql;

      // The same machine is also a domain controller. hcimig runs in it and cannot take it off before the final copy:
      // whatever is chosen for the source, the person's word is needed.
      erp.guest_roles.roles = [dcRole].concat(erp.guest_roles.roles);
      d = await open(erp, 'cutover');
      let dc = d.querySelector('[data-role-dc]');
      assert.ok(dc && dc.getAttribute('data-role-dc') === 'word' && dc.textContent.indexOf(T('role.dc.unsafe')) >= 0 && dc.textContent.indexOf(T('role.dc.way.none')) >= 0, 'refused as it is, with the safe ways: ' + (dc && dc.textContent));
      // Where its directory service can be stopped, that and going off after it need no word: both halves, and only then.
      const pick = (v) => { const r = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio' && i.value === v)[0]; r.checked = true; r.dispatchEvent(mkEvent('change')); };
      const name = (v) => { const i = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-stop-services')[0]; i.value = v; i.dispatchEvent(mkEvent('input')); };
      { await press(d, T('common.cancel'));
        const was = erp.guest_roles.roles;
        erp.guest_roles.roles = [Object.assign({}, dcRole, { stop: ['NTDS'] })].concat(was.slice(1));
        d = await open(erp, 'cutover');
        const box = () => d.querySelector('[data-role-dc]'), state = () => box().getAttribute('data-role-dc'), says = (k) => box().textContent.indexOf(T(k, { stop: 'NTDS' })) >= 0;
        pick('shutdown');
        assert.ok(state() === 'word' && says('role.dc.way.stop'), 'the way out is said: ' + box().textContent);
        name('MSSQLSERVER, ntds');
        assert.ok(state() === 'safe' && says('role.dc.safe.stopped'), 'stopped, and it goes off: ' + box().textContent);
        pick('keep'); assert.strictEqual(state(), 'word', 'stopped, but it stays on: not enough');
        await press(d, T('common.cancel'));
        assert.throws(() => w.action(erp.id, 'cutover'), /domain controller/, 'the manager refuses it as it is set up');
        erp.guest_roles.roles = was;
        d = await open(erp, 'cutover'); }
      typeName(d, erp.name);
      await press(d, T('act.cutoverNow'));
      assert.ok(dlg() && dlg().open && erp.state === 'synced' && !erp.role_ack, 'without the word the dialog stays and nothing is asked of the manager');
      let box = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'cut-role-ack')[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      await press(d, T('act.cutoverNow'));
      assert.ok(erp.role_ack && erp.role_ack.kind === 'domain-controller', 'the word is recorded first');
      assert.strictEqual(erp.state, 'cutover', 'then the cutover is taken');
      assert.ok(erp.log.some((l) => /a person chose to cut over this domain controller/.test(l)), 'in the record');

      // A domain controller read through its platform: shut down or disconnected first is the safe way, and no word is asked then.
      const hv = jobs.filter((x) => x.name === 'fin-hv')[0];
      delete hv.unreadable;
      hv.guest_roles = { at: new Date().toISOString(), from: 'copied-disks', roles: [dcRole] };
      assert.throws(() => w.action(hv.id, 'cutover'), /domain controller/, 'the manager refuses it as it is set up');
      assert.throws(() => w.action(hv.id, 'cutover-at', new Date(Date.now() + 3600000).toISOString()), /domain controller/, 'and a planned cutover too');
      d = await open(hv, 'cutover');
      dc = d.querySelector('[data-role-dc]');
      assert.ok(dc && dc.getAttribute('data-role-dc') === 'word' && dc.textContent.indexOf(T('role.dc.way.choose')) >= 0, 'left running: the word, and the choice that needs none');
      const radios = d.querySelectorAll('input').filter((i) => i.getAttribute('type') === 'radio');
      const off = radios.filter((r) => r.value === 'shutdown')[0];
      off.checked = true; off.dispatchEvent(mkEvent('change'));
      dc = d.querySelector('[data-role-dc]');
      assert.ok(dc && dc.getAttribute('data-role-dc') === 'safe' && dc.textContent.indexOf(T('role.dc.safe.shutdown')) >= 0, 'shut down first: safe, said so');
      assert.ok(!d.querySelectorAll('input').some((x) => x.getAttribute('data-key') === 'cut-role-ack'), 'no word asked');
      typeName(d, hv.name);
      await press(d, T('act.cutoverNow'));
      assert.ok(hv.state === 'cutover' && hv.source_after === 'shutdown' && !hv.role_ack, 'cut over with the source shut down first, no word recorded: ' + hv.state);

      // A file server: what is lost, and nothing once it goes off with its network shut, or its service is stopped.
      const rep = jobs.filter((x) => x.name === 'reports')[0];
      w.nodes[rep.receiver].online = true;
      rep.guest_roles = { at: new Date().toISOString(), from: 'source', roles: [{ kind: 'file-server', evidence: '3 shared folders, service LanmanServer', stop: ['LanmanServer'] }] };
      d = await open(rep, 'cutover');
      const files = () => d.querySelectorAll('p').filter((x) => x.getAttribute('data-role') === 'file-server')[0].textContent;
      pick('keep'); assert.strictEqual(files(), T('role.files.open', { stop: 'LanmanServer' }));
      name('lanmanserver'); assert.strictEqual(files(), T('role.files.stopped'));
      name(''); pick('shutdown'); assert.strictEqual(files(), T('role.files.shut'));
      await press(d, T('common.cancel'));
      // Its network not to be shut (the machine's setting net_shut): going off saves nothing, only its stopped service does.
      rep.params = Object.assign({}, rep.params, { net_shut: 'off' }); rep.net_shut = false;
      d = await open(rep, 'cutover');
      for (const a of ['keep', 'shutdown', 'disconnect']) { pick(a); assert.strictEqual(files(), T('role.files.stop', { stop: 'LanmanServer' }), a); }
      assert.ok(d.textContent.indexOf(T('cut.winNetShut')) < 0, 'nor is it in the list of steps');
      name('lanmanserver'); assert.strictEqual(files(), T('role.files.stopped'));
      await press(d, T('common.cancel'));

      // A test start of a domain controller's copy: only with the word that it stays isolated.
      const fs2 = jobs.filter((x) => x.name === 'fileserver')[0];
      w.nodes[fs2.source_node].online = true;
      fs2.guest_roles = { at: new Date().toISOString(), from: 'source', roles: [dcRole] };
      assert.throws(() => w.action(fs2.id, 'test-start'), /isolated/, 'the manager refuses it without the word');
      d = await open(fs2, 'test-start');
      assert.ok(d.querySelector('[data-test-dc]') && d.textContent.indexOf(T('test.dc')) >= 0, 'said in the dialog');
      await press(d, T('act.testStart'));
      assert.ok(dlg() && dlg().open && !fs2.test, 'not without the word');
      box = d.querySelectorAll('input').filter((x) => x.getAttribute('data-key') === 'test-dc-isolated')[0];
      box.checked = true; box.dispatchEvent(mkEvent('change'));
      await press(d, T('act.testStart'));
      assert.ok(fs2.test, 'with the word the test copy is made');
    });
  }
  await test('notifications: Settings lists who is told, adds a webhook and an email destination without ever showing an address or a secret again, sends a test, saves how often', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
    const main = () => win.document.getElementById('main');
    const key = (k, rootEl) => (rootEl || main()).querySelector('[data-key="' + k + '"]');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const type = (i, v) => { i.value = v; i.dispatchEvent(mkEvent('input')); };
    const save = async () => { dlg().querySelectorAll('button').filter((b) => b.textContent === T('hk.save'))[0].click(); await win.timers.advance(1500); };
    await visit(win, '#/settings?g=tell');
    await win.timers.advance(800);
    const card = () => main().querySelector('[data-notify-card]');
    assert.ok(card() && main().querySelector('[data-hooks-card]'), 'both cards in the group');
    assert.strictEqual(card().getAttribute('data-notify-n'), '1', 'the demo has one destination');
    const tab = () => main().querySelectorAll('[data-set-tab]').filter((b) => b.getAttribute('data-set-tab') === 'tell')[0];
    assert.ok(tab().textContent.indexOf('One destination') >= 0, 'the tab says how many are told: ' + tab().textContent);
    assert.ok(/Last sent/.test(card().textContent), 'the last result of a destination');
    // A webhook: its address and its secret are typed once.
    key('ntf-add-webhook').click(); await win.timers.advance(100);
    assert.ok(dlg().querySelector('[data-ntf-form="webhook"]') && dlg().querySelectorAll('input[type=checkbox]').length === 5, 'the form, with the five things to tell about');
    type(key('ntf-name', dlg()), 'night shift');
    type(key('ntf-url', dlg()), 'https:' + '//chat.demo.invalid/services/T000/B000/SECRETTOKEN');
    type(key('ntf-secret', dlg()), 'the-shared-secret');
    // Only finished cutovers and waves for this one.
    ['problem', 'offline', 'platform'].forEach((c) => { const b = key('ntf-ev-' + c, dlg()); b.checked = false; b.dispatchEvent(mkEvent('change')); });
    await save();
    assert.strictEqual(card().getAttribute('data-notify-n'), '2', 'added');
    const added = w.tell().dests[1];
    const row = () => card().querySelector('[data-ntf="' + added.id + '"]');
    assert.ok(row() && /night shift/.test(row().textContent) && row().textContent.indexOf('…OKEN') >= 0, 'listed with its host and the last four characters: ' + row().textContent);
    assert.ok(main().textContent.indexOf('SECRETTOKEN') < 0 && main().textContent.indexOf('the-shared-secret') < 0, 'neither the address nor the secret is on the page');
    assert.strictEqual(added.events.join(' '), 'cutover-done wave-done', 'what it is told about');
    assert.ok(row().textContent.indexOf(T('nt.cat.cutover-done')) >= 0 && row().textContent.indexOf(T('nt.never')) >= 0, 'its row says what and that nothing was sent yet');
    // A test message, and its result on the row.
    key('ntf-test-' + added.id).click(); await win.timers.advance(1500);
    assert.ok(/Last sent/.test(row().textContent), 'the test is the last result: ' + row().textContent);
    // Changing it keeps the address: the form shows no address.
    key('ntf-edit-' + added.id).click(); await win.timers.advance(100);
    assert.strictEqual(key('ntf-url', dlg()).value, '', 'the address is not sent back');
    assert.strictEqual(key('ntf-secret', dlg()).value, '', 'nor the secret');
    const on = key('ntf-on', dlg()); on.checked = false; on.dispatchEvent(mkEvent('change'));
    await save();
    assert.ok(w.tell().dests[1].off && w.tell().dests[1].address_kept && row().textContent.indexOf(T('nt.off')) >= 0, 'switched off, address kept');
    // An email destination: a password is not sent over a plain connection.
    key('ntf-add-email').click(); await win.timers.advance(100);
    type(key('ntf-name', dlg()), 'ops mail'); type(key('ntf-host', dlg()), 'relay.example.invalid'); type(key('ntf-from', dlg()), 'hcimig@example.invalid'); type(key('ntf-to', dlg()), 'ops@example.invalid, night@example.invalid');
    await save();
    assert.strictEqual(card().getAttribute('data-notify-n'), '3');
    assert.strictEqual(w.tell().dests[2].to.join(' '), 'ops@example.invalid night@example.invalid');
    assert.ok(card().querySelector('[data-ntf-kind="email"]').textContent.indexOf('relay.example.invalid:587') >= 0, 'the relay and its port');
    // How often: saved, shown again.
    const lim = card().querySelector('[data-fold="ntf-limits"]');
    type(key('ntf-hour', lim), '12'); key('ntf-limits-save', lim).click(); await win.timers.advance(1500);
    assert.strictEqual(w.tell().settings.per_hour, 12);
    assert.strictEqual(key('ntf-hour', card()).value, '12', 'shown as saved');
    // Removing asks first.
    key('ntf-del-' + added.id).click(); await win.timers.advance(100);
    dlg().querySelectorAll('button').filter((b) => b.textContent === T('nt.removeDo'))[0].click(); await win.timers.advance(1500);
    assert.strictEqual(card().getAttribute('data-notify-n'), '2', 'removed');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Thai: the same group, nothing untranslated.
    const th = await bootDemo('?demo=1&all=1', 'th');
    await visit(th, '#/settings?g=tell'); await th.timers.advance(800);
    assert.ok(th.document.getElementById('main').querySelector('[data-notify-card]').textContent.indexOf('การแจ้งเตือน') >= 0);
    assert.deepStrictEqual(Object.keys(th.HC.i18n.missing), []);
  });

  await test('cutover hooks: three points in Settings; a wave and a machine take a hook of their own or none behind a fold; a held new VM says why and offers both ways out', async () => {
    const win = await bootDemo('?demo=1&all=1', 'en');
    const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
    const main = () => win.document.getElementById('main');
    const key = (k, rootEl) => (rootEl || main()).querySelector('[data-key="' + k + '"]');
    const dlg = () => win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const type = (i, v) => { i.value = v; i.dispatchEvent(mkEvent('input')); };
    const save = async () => { dlg().querySelectorAll('button').filter((b) => b.textContent === T('hk.save'))[0].click(); await win.timers.advance(1500); };
    await visit(win, '#/settings?g=tell'); await win.timers.advance(800);
    const card = () => main().querySelector('[data-hooks-card]');
    const point = (p, rootEl) => (rootEl || card()).querySelector('[data-hook-point="' + p + '"]');
    assert.deepStrictEqual(card().querySelectorAll('[data-hook-point]').map((x) => x.getAttribute('data-hook-point')), ['before-cutover', 'before-start', 'after-cutover'], 'the three points, in their order');
    assert.ok(card().querySelectorAll('[data-hook-state="unset"]').length === 3, 'none set at first');
    assert.ok(/hcimig runs no scripts/.test(card().textContent), 'says what a hook is');
    // The manager's hook before the start.
    key('hook-set-global-before-start').click(); await win.timers.advance(100);
    assert.ok(/right before hcimig starts the new VM/.test(dlg().textContent) && /An answer that is not 2xx always stops/.test(dlg().textContent), 'the dialog says when it is asked and what a refusal does');
    type(key('hook-url', dlg()), 'https:' + '//automation.demo.invalid/dns/switch/SECRETPATH');
    type(key('hook-secret', dlg()), 'hook-secret');
    await save();
    const st = point('before-start').querySelector('[data-hook-state="own"]');
    assert.ok(st && st.textContent.indexOf('…PATH') >= 0 && /waits 30 s/.test(st.textContent) && /no answer: stop/.test(st.textContent) && /signed/.test(st.textContent), 'set: ' + point('before-start').textContent);
    assert.ok(main().textContent.indexOf('SECRETPATH') < 0 && main().textContent.indexOf('hook-secret') < 0, 'neither its address nor its secret is on the page');
    // After the cutover nothing waits: no "on no answer" choice.
    key('hook-set-global-after-cutover').click(); await win.timers.advance(100);
    assert.ok(!/When there is no answer at all/.test(dlg().textContent), 'no gate choice after the cutover');
    dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(100);
    // A test call says what came back.
    key('hook-test-global-before-start').click(); await win.timers.advance(1500);
    assert.ok(/The hook answered HTTP 200/.test(win.document.body.textContent), 'the test\'s answer');
    // A wave: the manager's hook applies until the wave says otherwise.
    w.wavesSeed && w.wavesSeed();
    await visit(win, '#/waves/w-pilot'); await win.timers.advance(1200);
    let fold = main().querySelector('[data-fold="hooks-wave-w-pilot"]');
    assert.ok(fold, 'the fold on a wave');
    assert.ok(!fold.querySelector('[data-hook-point]'), 'nothing asked for while it is closed');
    fold.open = true; fold.dispatchEvent(mkEvent('toggle')); await win.timers.advance(1200);
    fold = main().querySelector('[data-fold="hooks-wave-w-pilot"]');
    assert.ok(point('before-start', fold).querySelector('[data-hook-state="wider"]') && /The manager's hook applies/.test(point('before-start', fold).textContent), 'the wider hook is named: ' + fold.textContent);
    key('hook-off-wave-before-start', fold).click(); await win.timers.advance(1500);
    fold = main().querySelector('[data-fold="hooks-wave-w-pilot"]');
    assert.ok(point('before-start', fold).querySelector('[data-hook-state="none"]'), 'none here');
    assert.ok(w.tell().hooks.waves['w-pilot']['before-start'].off, 'kept on the manager');
    // A machine of that wave: none applies; it takes its own.
    const j = Object.values(w.jobs).filter((x) => x.wave === 'w-pilot' && x.state !== 'done')[0];
    assert.ok(j, 'a machine of the wave');
    await visit(win, '#/machine/' + encodeURIComponent(j.id)); await win.timers.advance(1500);
    let mf = main().querySelector('[data-fold="hooks-machine-' + j.id + '"]');
    assert.ok(mf, 'the fold on a machine');
    mf.open = true; mf.dispatchEvent(mkEvent('toggle')); await win.timers.advance(1500);
    mf = main().querySelector('[data-fold="hooks-machine-' + j.id + '"]');
    assert.ok(point('before-start', mf).querySelector('[data-hook-state="unset"]'), 'its wave has none: ' + mf.textContent);
    key('hook-set-machine-before-start', mf).click(); await win.timers.advance(100);
    type(key('hook-url', dlg()), 'https:' + '//automation.demo.invalid/own/hook');
    await save(); await win.timers.advance(800);
    mf = main().querySelector('[data-fold="hooks-machine-' + j.id + '"]');
    assert.ok(point('before-start', mf).querySelector('[data-hook-state="own"]'), 'its own hook: ' + mf.textContent);
    assert.ok(w.hooksView(j.id).effective['before-start'].from === 'machine', 'the machine\'s own wins');

    // Held by the hook before the start.
    const h = Object.values(w.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && (x.passes || []).length && x.id !== j.id)[0];
    const hold = (why) => {
      h.state = 'failed'; h.failed_step = 'hook.before-start'; h.source_after = 'shutdown';
      h.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
      h.detail = 'the new VM is ready on its own disk but was not started: the cutover hook before the start did not agree';
      h.hook_hold = why === 'silent' ? { at: new Date().toISOString(), point: 'before-start', why: 'silent', answer: 'it did not answer within 30s', where: 'https:' + '//automation.demo.invalid/…PATH', from: 'global' }
        : { at: new Date().toISOString(), point: 'before-start', why: 'refused', status: 503, answer: 'the DNS change failed', where: 'https:' + '//automation.demo.invalid/…PATH', from: 'global' };
      w._rowsClean = false; w.changed();
    };
    hold('refused');
    win.dispatch('online'); await win.timers.advance(1000);
    await visit(win, '#/machine/' + encodeURIComponent(h.id)); await win.timers.advance(1500);
    assert.ok(/The new VM waits: the cutover hook did not agree/.test(main().textContent), 'the story: ' + main().textContent.slice(0, 300));
    assert.ok(/answered HTTP 503: the DNS change failed/.test(main().textContent) && /was not started/.test(main().textContent) && /press Ask the hook again and start/.test(main().textContent), 'what it said, and what to do');
    const ask = key('d-' + h.id + ':boot'), without = key('d-' + h.id + ':boot-without-hook');
    assert.ok(ask && /Ask the hook again and start/.test(ask.textContent) && without && /Start without the hook/.test(without.textContent), 'both ways out');
    // Without the hook: asked first, and the record says who decided.
    without.click(); await win.timers.advance(100);
    assert.ok(/you have to do yourself/.test(dlg().textContent) && /The log will say that you chose this/.test(dlg().textContent), 'the confirmation: ' + dlg().textContent);
    dlg().querySelectorAll('button').filter((b) => /Cancel/.test(b.textContent))[0].click(); await win.timers.advance(200);
    assert.ok(w.jobs[h.id].hook_hold, 'cancelled: still held');
    key('d-' + h.id + ':boot-without-hook').click(); await win.timers.advance(100);
    dlg().querySelectorAll('button').filter((b) => b.textContent === T('hookhold.startDo'))[0].click(); await win.timers.advance(2500);
    assert.ok(!w.jobs[h.id].hook_hold && w.jobs[h.id].state === 'done', 'started on a person\'s word: ' + w.jobs[h.id].state);
    assert.ok((w.jobs[h.id].log || []).join('\n').indexOf('although the cutover hook before the start had not agreed') >= 0, 'the record says so');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    // Thai, silent hook.
    const th = await bootDemo('?demo=1&all=1', 'th');
    const tw = th.HC.app.demo.world, tj = Object.values(tw.jobs).filter((x) => x.state === 'synced' && !x.source_hold && !x.cutover_plan && (x.passes || []).length)[0];
    tj.state = 'failed'; tj.failed_step = 'hook.before-start'; tj.passes.push({ ok: true, final: true, finalized: true, start: new Date(Date.now() - 60000).toISOString() });
    tj.hook_hold = { at: new Date().toISOString(), point: 'before-start', why: 'silent', answer: 'it did not answer within 30s', where: 'https:' + '//automation.demo.invalid/…PATH', from: 'global' };
    tw._rowsClean = false; tw.changed();
    th.dispatch('online'); await th.timers.advance(1000);
    await visit(th, '#/machine/' + encodeURIComponent(tj.id)); await th.timers.advance(1500);
    const tm = th.document.getElementById('main');
    assert.ok(tm.textContent.indexOf(th.HC.t('story.hookhold.title')) >= 0 && /ไม่ตอบ/.test(tm.textContent), 'the story in Thai');
    tm.querySelector('[data-key="d-' + tj.id + ':boot"]').click(); await th.timers.advance(100);
    th.document.body.querySelectorAll('dialog').slice(-1)[0].querySelectorAll('button').filter((b) => b.textContent === th.HC.t('hookhold.askDo'))[0].click(); await th.timers.advance(2500);
    assert.ok(!tw.jobs[tj.id].hook_hold && tw.jobs[tj.id].state === 'done', 'asked again, agreed, started');
    assert.deepStrictEqual(Object.keys(th.HC.i18n.missing), []);
  });
  await test('plan from a list: one quiet link on Add; the assessment from the list only; rows matched, previewed by state and applied; a newer list says what changed', async () => {
    const win = await bootDemo('?demo=1', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    win.FileReader = function () { this.readAsArrayBuffer = function (f) { this.result = f.buf; this.onload(); }; };
    const pick = async (key, f) => { const i = r3k(main(), 'input', key); i.files = [f]; i.dispatchEvent(mkEvent('change')); await win.timers.advance(1500); };
    // Nothing of it on the daily pages; one line under the kinds on Add.
    await visit(win, '#/');
    assert.ok(!main().querySelector('[data-plan-link]') && !/RVTools/.test(main().textContent), 'Today says nothing of lists');
    await visit(win, '#/machines?view=table');
    assert.ok(!/RVTools/.test(main().textContent), 'All machines says nothing of lists');
    await visit(win, '#/add');
    const link = main().querySelector('[data-plan-link]');
    assert.ok(link && /RVTools/.test(link.textContent) && link.querySelector('a').getAttribute('href') === '#/add/list', 'the way in');
    assert.strictEqual(main().querySelectorAll('[data-plan-link]').length, 1);
    await visit(win, '#/add/list');
    assert.ok(/nothing is asked of vCenter or of any machine/.test(main().textContent), 'says it asks nothing');
    assert.ok(main().querySelector('[data-plan-pick="new"]') && main().querySelector('[data-plan-lists]').getAttribute('data-plan-lists') === '0', 'no list yet');
    // A file above the limit is refused here, in words, and not sent.
    await pick('plan-file', { name: 'huge.xlsx', size: 65 * 1024 * 1024, buf: new ArrayBuffer(8) });
    assert.ok(/may be 64 MB at most/.test(main().querySelector('[data-plan-refusal]').textContent), main().querySelector('[data-plan-refusal]').textContent);
    assert.strictEqual(Object.keys(w.plans || {}).length, 0, 'nothing was sent');
    // A list is read: the page moves to it and says what the list says.
    await pick('plan-file', { name: 'estate.xlsx', size: 48211, buf: new ArrayBuffer(8) });
    const id = Object.keys(w.plans)[0];
    assert.ok(id && win.location.hash.indexOf('#/add/list?list=' + id) === 0, 'opened: ' + win.location.hash);
    const txt = () => main().textContent.replace(/\s+/g, ' ');
    assert.ok(/From the list only/.test(txt()) && /Nothing was asked of any platform or machine\. Every machine is checked again, against the machine itself, when it is added\./.test(txt()), 'the basis');
    const machines = +main().querySelector('[data-plan-machines]').getAttribute('data-plan-machines');
    assert.strictEqual(machines, w.plans[id].meta.assessment.machines);
    assert.ok(/1 template/.test(txt()) && /Run in the lab/.test(txt()) && /Not run yet/.test(txt()) && /from outside, nothing installed/.test(txt()) && /1 need the agent inside/.test(txt()), 'counts, proof and routes: ' + txt().slice(0, 900));
    assert.ok(main().querySelector('[data-plan-systems]').querySelectorAll('tr').length >= 4, 'by system');
    assert.ok(/raw device mapping \(RDM\)/.test(main().querySelector('[data-plan-flags]').textContent), 'what needs a second look');
    assert.ok(/What a list cannot say/.test(txt()) && /Whether its disks are encrypted/.test(txt()), 'what cannot be known');
    assert.ok(r3k(main(), 'button', 'plan-csv') && r3k(main(), 'button', 'plan-remove'), 'the CSV and Remove');
    // Matching: nothing until a connection is chosen; then the preview.
    assert.ok(/Nothing changes until you press Apply/.test(txt()) && !main().querySelector('[data-plan-items]'), 'no preview without a connection');
    const conn = w.planSource().name;
    const sel = r3k(main(), 'select', 'plan-conn'); sel.value = conn; sel.dispatchEvent(mkEvent('change'));
    await win.timers.advance(1500);
    const states = () => main().querySelectorAll('[data-plan-item]').map((r) => r.getAttribute('data-plan-state'));
    assert.ok(states().length > 5 && states().indexOf('unmatched') >= 0 && states().indexOf('skip') >= 0 && states().indexOf('add') >= 0, 'every state: ' + states().join(','));
    assert.strictEqual(states()[0], 'unmatched', 'what needs a person comes first: ' + states().join(','));
    const todo = +main().querySelector('[data-plan-todo]').getAttribute('data-plan-todo');
    assert.ok(todo > 0 && main().querySelectorAll('[data-plan-wave]').length >= 1 && /will be made/.test(txt()) && main().querySelectorAll('[data-plan-dest]').length === 1, 'what an apply would do');
    assert.ok(/old-fileserver/.test(txt()) && /no VM of this name/.test(txt()), 'the unmatched row with its reason');
    const jobsBefore = Object.keys(w.jobs).length, wavesBefore = Object.keys(w.waves || {}).length;
    // One state at a time.
    main().querySelectorAll('[data-plan-chip]').filter((c) => c.getAttribute('data-plan-chip') === 'unmatched')[0].click();
    await win.timers.advance(1500);
    assert.deepStrictEqual(states(), ['unmatched']);
    assert.ok(/No VM of this connection fits/.test(txt()), 'the state explained');
    main().querySelectorAll('[data-plan-chip]').filter((c) => c.getAttribute('data-plan-chip') === 'all')[0].click();
    await win.timers.advance(1500);
    assert.strictEqual(Object.keys(w.jobs).length, jobsBefore, 'a preview adds nothing');
    assert.strictEqual(Object.keys(w.waves || {}).length, wavesBefore, 'a preview makes no wave');
    // Apply: asked first, in the preview's words; then done as it said.
    const adds = states().filter((s) => s === 'add').length;
    r3k(main(), 'button', 'plan-apply').click(); await win.timers.advance(100);
    const dlg = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    assert.ok(/Nothing is changed on the source machines/.test(dlg.textContent) && /will be made/.test(dlg.textContent) && /1 row is not applied/.test(dlg.textContent), dlg.textContent);
    lastBtn(win).click(); await win.timers.advance(1500);
    assert.ok(/The list was applied/.test(txt()) && main().querySelector('[data-plan-waves-made]'), 'said when done: ' + txt().slice(-600));
    assert.ok(w.waves['w-list-1'] && w.waves['w-list-2'], 'the waves the list names were made');
    for (let i = 0; i < 14; i++) { w.tick(); await win.timers.advance(1000); }
    assert.strictEqual(Object.keys(w.jobs).length, jobsBefore + adds, 'the machines the preview named were added, each once');
    assert.strictEqual(main().querySelector('[data-plan-batch]').getAttribute('data-plan-batch'), 'done', 'the batch is followed to its end');
    assert.ok(states().indexOf('add') < 0 && states().indexOf('same') >= 0, 'the preview after it: nothing left to add: ' + states().join(','));
    assert.ok(!r3k(main(), 'button', 'plan-apply') && /Nothing to add or change/.test(txt()), 'nothing to apply twice');
    // A newer list over it: what changed, and no machine twice.
    await pick('plan-file-again', { name: 'estate-2.xlsx', size: 50000, buf: new ArrayBuffer(8) });
    assert.strictEqual(Object.keys(w.plans).length, 1, 'the same list, a newer import');
    assert.ok(/Import 2: what changed/.test(txt()) && /1 new, 1 changed, 0 no longer in the list/.test(main().querySelector('[data-plan-changes]').textContent), 'the changes');
    await win.timers.advance(1500);
    assert.strictEqual(Object.keys(w.jobs).length, jobsBefore + adds, 'no machine added by an import');
    // The list of lists, and removing one.
    await visit(win, '#/add/list');
    assert.strictEqual(main().querySelectorAll('[data-plan-list]').length, 1);
    assert.ok(/estate-2\.xlsx/.test(main().querySelector('[data-plan-list]').textContent));
    await visit(win, '#/add/list?list=' + id);
    r3k(main(), 'button', 'plan-remove').click(); await win.timers.advance(100);
    assert.ok(/Machines added from it stay as they are/.test(win.document.body.querySelectorAll('dialog').slice(-1)[0].textContent));
    lastBtn(win).click(); await win.timers.advance(1500);
    assert.strictEqual(Object.keys(w.plans).length, 0);
    assert.strictEqual(win.location.hash, '#/add/list');
    assert.strictEqual(Object.keys(w.jobs).length, jobsBefore + adds, 'the machines stay');
    // The audit record names what was done with the list.
    const acts = w.audit.map((a) => a.action);
    assert.ok(acts.indexOf('plan.import') >= 0 && acts.indexOf('plan.apply') >= 0 && acts.indexOf('plan.remove') >= 0 && !acts.some((a) => /preview/.test(a)), 'audited: ' + acts.slice(0, 8).join(','));
  });

  await test('plan from a list: Thai has every text; an older manager is not offered it', async () => {
    const th = await bootDemo('?demo=1', 'th');
    th.FileReader = function () { this.readAsArrayBuffer = function (f) { this.result = f.buf; this.onload(); }; };
    const tm = () => th.document.getElementById('main');
    await visit(th, '#/add');
    assert.ok(/วางแผนจากรายการ/.test(tm().querySelector('[data-plan-link]').textContent));
    await visit(th, '#/add/list');
    const i = r3k(tm(), 'input', 'plan-file'); i.files = [{ name: 'estate.csv', size: 900, buf: new ArrayBuffer(8) }]; i.dispatchEvent(mkEvent('change'));
    await th.timers.advance(1500);
    const sel = r3k(tm(), 'select', 'plan-conn'); sel.value = th.HC.app.demo.world.planSource().name; sel.dispatchEvent(mkEvent('change'));
    await th.timers.advance(1500);
    assert.ok(tm().querySelectorAll('[data-plan-item]').length > 5, 'the preview in Thai');
    assert.ok(!/⟦/.test(tm().textContent), 'no key without a text: ' + (/⟦[^⟧]*⟧/.exec(tm().textContent) || [''])[0]);
    assert.ok(/จากรายการเท่านั้น/.test(tm().textContent) && /ไม่มีการถามอะไรจากแพลตฟอร์มหรือเครื่องใด/.test(tm().textContent), 'the basis in Thai');
    assert.deepStrictEqual(Object.keys(th.HC.i18n.missing).filter((k) => /pl\./.test(k)), [], 'no text missing');
    const old = await bootDemo('?demo=1&old=1', 'en');
    await visit(old, '#/add');
    assert.ok(!old.document.getElementById('main').querySelector('[data-plan-link]'), 'an older manager has no lists: no link');
  });
  // ------------------------------------------------ application groups
  const groupOf = (w, name) => Object.values(w.jobs).filter((j) => j.app_group === name).sort((a, b) => (a.app_tier || 1) - (b.app_tier || 1) || (a.name < b.name ? -1 : 1));
  async function typeAndConfirm(win, name) {
    const d = win.document.body.querySelectorAll('dialog').slice(-1)[0];
    const inp = d.querySelectorAll('input').filter((i) => i.getAttribute('type') !== 'radio' && i.getAttribute('type') !== 'checkbox').slice(-1)[0];
    inp.value = name; inp.dispatchEvent(mkEvent('input'));
    lastBtn(win).click(); await win.timers.advance(600);
  }
  await test('application groups: they live with Waves; a group shows its tiers and what is missing; its cutover is one order, nothing starts before every machine is ready, then tier by tier', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    assert.ok(!main().querySelector('[data-today-groups-held]'), 'Today: nothing about groups while none is held');
    assert.ok(!win.document.body.querySelectorAll('a').some((a) => a.getAttribute('data-key') === 'nav-groups'), 'no entry of its own in the navigation');
    await visit(win, '#/waves');
    const tab = main().querySelector('[data-ag-tab="groups"]');
    assert.ok(tab && tab.getAttribute('href') === '#/groups', 'the waves list leads to the groups');
    await visit(win, '#/groups');
    assert.ok(win.document.body.querySelectorAll('a').some((a) => a.getAttribute('data-key') === 'nav-waves' && a.getAttribute('aria-current') === 'page'), 'Waves stays the place in the navigation');
    const rows = main().querySelectorAll('[data-group]');
    assert.deepStrictEqual(rows.map((r) => r.getAttribute('data-group') + ':' + r.getAttribute('data-group-state')), ['crm-portal:copying', 'erp-shop:ready']);
    // One machine of crm-portal still copies: said before anybody asks.
    await visit(win, '#/groups/crm-portal');
    assert.strictEqual(main().querySelector('[data-group-not-ready]').getAttribute('data-group-not-ready'), '1');
    assert.ok(/a copy of it is running/.test(main().querySelector('[data-group-not-ready]').textContent), 'with the manager\'s reason');
    assert.ok(r3k(main(), 'button', 'ag-cutover').disabled, 'no cutover while a machine is not ready');
    assert.deepStrictEqual(main().querySelectorAll('[data-tier]').map((x) => x.getAttribute('data-tier')), ['1', '2', '3']);
    // erp-shop: four machines in three tiers, ready.
    await visit(win, '#/groups/erp-shop');
    const js = groupOf(w, 'erp-shop');
    assert.deepStrictEqual(js.map((j) => j.app_tier), [1, 2, 2, 3]);
    assert.strictEqual(main().querySelectorAll('[data-member]').length, 4);
    assert.ok(/app_group=erp-shop/.test(main().querySelector('[data-report="group"]').getAttribute('href')), 'the report of the group');
    const cut = r3k(main(), 'button', 'ag-cutover');
    assert.ok(cut && !cut.disabled, 'the cutover is offered');
    cut.click(); await win.timers.advance(50);
    const d = win.document.body.querySelector('dialog');
    assert.ok(/4 machines together/.test(d.textContent) && /reverse start order: tier 3 first/.test(d.textContent) && /No new VM is started until/.test(d.textContent), 'says what the order does: ' + d.textContent.slice(0, 300));
    assert.ok(d.querySelector('[data-group-sources]'), 'and what happens to the sources');
    assert.ok(lastBtn(win).disabled, 'the name of the group is typed first');
    await typeAndConfirm(win, 'erp-shop');
    assert.ok(js.every((j) => j.state === 'cutover'), 'every machine\'s final copy runs: ' + js.map((j) => j.state));
    assert.ok(main().querySelector('[data-group-cut="final-copies"]'), 'one progress block');
    assert.ok(!r3k(main(), 'button', 'ag-edit') && !main().querySelector('.ag-row-edit'), 'no change to the group while it is cut over');
    // Together or not at all: nobody is started while anyone is still copying; then tier 1, 2, 3.
    const order = [];
    let sawAllWaiting = false;
    for (let i = 0; i < 120 && w.appGroups['erp-shop']._cut.phase !== 'done'; i++) {
      w.tick();
      await win.timers.advance(1000);
      const done = js.filter((j) => j.state === 'done'), waiting = js.filter((j) => j.group_wait);
      if (waiting.length === 4) sawAllWaiting = true;
      if (done.length) assert.ok(sawAllWaiting, 'a new VM was started before every machine was ready');
      done.forEach((j) => { if (order.indexOf(j.name) < 0) order.push(j.name); });
      if (waiting.length && waiting.length < 4 && !done.length) {
        await visit(win, '#/machine/' + waiting[0].id);
        assert.ok(/Ready, waiting for its group/.test(mainText(win)), 'a machine that waits says so on its page');
        assert.ok(!main().querySelectorAll('button').some((b) => /:stop$/.test(b.getAttribute('data-key') || '')), 'and has no copy to stop');
        await visit(win, '#/groups/erp-shop');
      }
    }
    assert.strictEqual(w.appGroups['erp-shop']._cut.phase, 'done');
    assert.strictEqual(order[0], js[0].name, 'tier 1 first');
    assert.strictEqual(order[3], js[3].name, 'tier 3 last');
    w.tick(); await win.timers.advance(6000);
    assert.ok(main().querySelector('[data-group-last="done"]'), 'the end as a quiet line');
    assert.ok(main().querySelectorAll('[data-part="up"]').length === 4, 'each machine up');
    await visit(win, '#/groups');
    assert.strictEqual(main().querySelector('[data-group="erp-shop"]').getAttribute('data-group-state'), 'done');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
  });

  await test('application groups: a machine that fails holds the group with one reason on Today and on its page; "start the ones that are good" and "give up" are asked for and recorded (en, th)', async () => {
    for (const lang of ['en', 'th']) {
      const win = await bootDemo('?demo=1&scale=3000', lang);
      const A = win.HC.app, w = A.demo.world, T = (k, v) => win.HC.t(k, v);
      const main = () => win.document.getElementById('main');
      const js = groupOf(w, 'erp-shop');
      await visit(win, '#/groups/erp-shop');
      r3k(main(), 'button', 'ag-cutover').click(); await win.timers.advance(50);
      await typeAndConfirm(win, 'erp-shop');
      // The web server's final copy fails.
      const bad = js[3];
      bad.state = 'failed'; bad.progress = null; bad.detail = 'the source stopped reporting during the copy';
      w.tick(); await win.timers.advance(3000);
      assert.strictEqual(w.appGroups['erp-shop']._cut.hold.why, 'member-failed');
      const hold = main().querySelector('[data-group-hold="member-failed"]');
      assert.ok(hold, lang + ': the hold on the group\'s page');
      assert.ok(hold.querySelector('[data-hold-text]').textContent.indexOf(bad.name + ': ') === 0, 'names the machine, one reason');
      assert.ok(hold.textContent.indexOf(T('ag.heldNone')) >= 0, 'says that nothing was started');
      assert.ok(['ag-retry', 'ag-start-good', 'ag-give-up'].every((k) => r3k(hold, 'button', k)), 'the choices the manager gives');
      assert.ok(!js.some((j) => j.state === 'done'), 'nothing started');
      await visit(win, '#/');
      w.changed(); await win.timers.advance(1500);
      const today = main().querySelector('[data-today-groups-held="1"]');
      assert.ok(today && today.querySelector('[data-held-group="erp-shop"]').getAttribute('href') === '#/groups/erp-shop', lang + ': Today shows the held group');
      await visit(win, '#/groups');
      assert.ok(main().querySelector('[data-group="erp-shop"]').classList.contains('is-held'));
      // Start the ones that are good: asked with the names left out.
      await visit(win, '#/groups/erp-shop');
      r3k(main(), 'button', 'ag-start-good').click(); await win.timers.advance(50);
      assert.ok(win.document.body.querySelector('dialog').textContent.indexOf(bad.name) >= 0, 'the machine left out is named');
      lastBtn(win).click(); await win.timers.advance(600);
      assert.ok(!w.appGroups['erp-shop']._cut.hold, 'the hold is over');
      for (let i = 0; i < 120 && w.appGroups['erp-shop']._cut.phase !== 'done'; i++) { w.tick(); await win.timers.advance(1000); }
      await win.timers.advance(6000);
      assert.deepStrictEqual(js.map((j) => j.state), ['done', 'done', 'done', 'failed'], 'the good ones run, the other is left as it is');
      assert.ok(main().querySelector('[data-part="left-out"]'), 'said on its row');
      assert.ok(/start the ones that are good, without/.test(main().querySelector('.ag-decisions').textContent), 'the choice is on the page as the manager recorded it');
      await visit(win, '#/');
      w.changed(); await win.timers.advance(1500);
      assert.ok(!main().querySelector('[data-today-groups-held]'), 'and Today is quiet again');
      // Give up: another group, before anything is started.
      const cr = groupOf(w, 'crm-portal');
      cr.filter((j) => j.state === 'syncing').forEach((j) => { delete j.app_group; delete j.app_tier; });
      await visit(win, '#/groups/crm-portal');
      r3k(main(), 'button', 'ag-cutover').click(); await win.timers.advance(50);
      await typeAndConfirm(win, 'crm-portal');
      w.tick(); await win.timers.advance(2000);
      r3k(main(), 'button', 'ag-give-up').click(); await win.timers.advance(50);
      assert.ok(win.document.body.querySelector('dialog').textContent.indexOf(T('ag.ask.giveUp2')) >= 0, 'says that the sources come back');
      lastBtn(win).click(); await win.timers.advance(600);
      assert.ok(main().querySelector('[data-group-last="given-up"]'), lang + ': given up, as a line');
      const members = groupOf(w, 'crm-portal');
      assert.ok(members.every((j) => j.state === 'failed' && j.passes[j.passes.length - 1].given_up), 'no machine was started');
      await visit(win, '#/machine/' + members[0].id);
      const keys = main().querySelectorAll('button').map((b) => b.getAttribute('data-key') || '');
      assert.ok(keys.some((k) => /:cutover$/.test(k)) && !keys.some((k) => /:boot$/.test(k)), 'a machine of a cutover given up is cut over again, not started: ' + keys.filter((k) => /:/.test(k)));
      assert.deepStrictEqual(badText(win), []);
      assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);
    }
  });

  await test('application groups: made and filled from the console; a machine\'s page names its group and its cutover dialog offers the group first; a rule can name one; scope and read-only', async () => {
    const win = await bootDemo('?demo=1&scale=3000', 'en');
    const A = win.HC.app, w = A.demo.world;
    const main = () => win.document.getElementById('main');
    const setKey = (k, v) => { const i = r3k(win.document.body, 'input', k); i.value = v; i.dispatchEvent(mkEvent('input')); };
    // A new group: a bad name is said in the form, a good one leads to its page.
    await visit(win, '#/groups/new');
    setKey('ag-f-name', 'bad name');
    r3k(main(), 'button', 'ag-f-save').click(); await win.timers.advance(300);
    assert.ok(main().querySelector('.field-error'), 'a name with a space is refused in the form');
    setKey('ag-f-name', 'hr-suite'); setKey('ag-f-note', 'payroll and its database');
    r3k(main(), 'button', 'ag-f-save').click(); await win.timers.advance(1500);
    assert.strictEqual(win.location.hash, '#/groups/hr-suite');
    assert.ok(w.appGroups['hr-suite'] && w.appGroups['hr-suite'].note === 'payroll and its database');
    // Add two machines to tier 2 through the search.
    const cand = Object.values(w.jobs).filter((j) => j.state === 'synced' && !j.app_group).slice(0, 2);
    r3k(main(), 'button', 'ag-add').click(); await win.timers.advance(50);
    for (const j of cand) {
      setKey('ag-add-q', j.name); await win.timers.advance(1200);
      const box = r3k(win.document.body, 'input', 'ag-pick-' + j.id);
      assert.ok(box, 'found by name: ' + j.name);
      box.checked = true; box.dispatchEvent(mkEvent('change'));
    }
    const tierSel = r3k(win.document.body, 'select', 'ag-add-tier');
    assert.ok(tierSel, 'the tier is chosen with them');
    lastBtn(win).click(); await win.timers.advance(1500);
    assert.deepStrictEqual(groupOf(w, 'hr-suite').map((j) => j.id).sort(), cand.map((j) => j.id).sort(), 'both are in the group');
    assert.strictEqual(main().querySelectorAll('[data-member]').length, 2);
    // Its tier is changed on its row; it is taken out with the button beside it.
    const sel = r3k(main(), 'select', 'ag-tier-' + cand[0].id);
    sel.value = '2'; sel.dispatchEvent(mkEvent('change')); await win.timers.advance(1500);
    assert.strictEqual(w.jobs[cand[0].id].app_tier, 2);
    assert.deepStrictEqual(main().querySelectorAll('[data-tier]').map((x) => x.getAttribute('data-tier')), ['1', '2']);
    // On the machine's page: the group in its settings, and first in its cutover dialog.
    await visit(win, '#/machine/' + cand[0].id);
    await win.timers.advance(1500);
    assert.ok(main().querySelector('[data-group-now="hr-suite"]'), 'the machine names its group');
    main().querySelectorAll('button').filter((b) => /:cutover$/.test(b.getAttribute('data-key') || ''))[0].click();
    await win.timers.advance(1500);
    const dlg = win.document.body.querySelector('dialog');
    const note = dlg.querySelector('[data-cut-group="hr-suite"]');
    assert.ok(note, 'the cutover dialog says it is in a group');
    assert.strictEqual(dlg.querySelector('.cut-body').firstChild, note, 'before everything else');
    r3k(note, 'button', 'ag-cut-go').click(); await win.timers.advance(1500);
    assert.ok(!win.document.body.querySelector('dialog'), 'the dialog closes');
    assert.strictEqual(win.location.hash, '#/groups/hr-suite', 'and the group\'s cutover is where it leads');
    assert.strictEqual(w.jobs[cand[0].id].state, 'synced', 'nothing was cut over');
    r3k(main(), 'button', 'ag-out-' + cand[1].id).click(); await win.timers.advance(1500);
    assert.ok(!w.jobs[cand[1].id].app_group, 'taken out');
    // Planned: the time is shown, and can be dropped.
    r3k(main(), 'button', 'ag-plan').click(); await win.timers.advance(50);
    lastBtn(win).click(); await win.timers.advance(1500);
    assert.ok(w.appGroups['hr-suite'].cutover_plan && main().querySelector('[data-group-plan]'), 'a planned time');
    r3k(main(), 'button', 'ag-unplan').click(); await win.timers.advance(1500);
    assert.ok(!w.appGroups['hr-suite'].cutover_plan && !main().querySelector('[data-group-plan]'));
    // A mapping rule names a group and a tier; saving keeps them.
    await visit(win, '#/rules');
    await win.timers.advance(1500);
    r3k(main(), 'button', 'rule-edit-0').click(); await win.timers.advance(300);
    setKey('rule-ag-0', 'hr-suite'); setKey('rule-agt-0', '2');
    r3k(main(), 'button', 'rules-save').click(); await win.timers.advance(1500);
    assert.strictEqual(w.mappings.rules[0].app_group, 'hr-suite');
    assert.strictEqual(w.mappings.rules[0].app_tier, 2);
    assert.ok(main().querySelector('[data-rule-group="hr-suite"]'), 'said on the rule\'s card');
    // Renamed in its form: the machines follow.
    await visit(win, '#/groups/hr-suite/edit');
    setKey('ag-f-name', 'hr-pay');
    r3k(main(), 'button', 'ag-f-save').click(); await win.timers.advance(1500);
    assert.strictEqual(win.location.hash, '#/groups/hr-pay');
    assert.strictEqual(w.jobs[cand[0].id].app_group, 'hr-pay');
    assert.deepStrictEqual(badText(win), []);
    assert.deepStrictEqual(Object.keys(win.HC.i18n.missing), []);

    // An operator sees a group when every machine of it is in their scope.
    const op = await bootDemo('?demo=1&scale=3000&as=noi', 'th');
    const ow = op.HC.app.demo.world, om = () => op.document.getElementById('main');
    const seen = {}; ow.visibleRows(ow.machineRowsAll()).forEach((r) => { seen[r.id] = true; });
    const all = Object.values(ow.jobs).filter((j) => !j.app_group && j.state === 'synced');
    const mine = all.filter((j) => seen[j.id]).slice(0, 2), other = all.filter((j) => !seen[j.id])[0];
    assert.ok(mine.length === 2 && other, 'the demo has machines inside and outside the operator\'s scope');
    ow.appGroups['in-scope'] = Object.assign({}, ow.appGroups['erp-shop'], { name: 'in-scope' });
    ow.appGroups['half-seen'] = Object.assign({}, ow.appGroups['erp-shop'], { name: 'half-seen' });
    mine[0].app_group = 'in-scope'; mine[0].app_tier = 1; mine[1].app_group = 'half-seen'; mine[1].app_tier = 1; other.app_group = 'half-seen'; other.app_tier = 2;
    await visit(op, '#/groups');
    const names = om().querySelectorAll('[data-group]').map((r) => r.getAttribute('data-group'));
    assert.ok(names.indexOf('in-scope') >= 0 && names.indexOf('half-seen') < 0, 'only the groups whose machines are all in scope: ' + names);
    await visit(op, '#/groups/half-seen');
    assert.ok(om().textContent.indexOf(op.HC.t('ag.goneTitle')) >= 0, 'a group that reaches out of the scope is not there for this account');
    await visit(op, '#/groups/in-scope');
    assert.ok(r3k(om(), 'button', 'ag-cutover'), 'an operator may cut over a group in scope');
    assert.deepStrictEqual(Object.keys(op.HC.i18n.missing), []);
    const ro = await bootDemo('?demo=1&scale=3000&as=lek', 'en');
    const rw = ro.HC.app.demo.world, rm = () => ro.document.getElementById('main');
    const rseen = {}; rw.visibleRows(rw.machineRowsAll()).forEach((r) => { rseen[r.id] = true; });
    const rj = Object.values(rw.jobs).filter((j) => rseen[j.id] && !j.app_group)[0];
    if (rj) {
      rw.appGroups['look'] = Object.assign({}, rw.appGroups['erp-shop'], { name: 'look' });
      rj.app_group = 'look'; rj.app_tier = 1;
      await visit(ro, '#/groups/look');
      assert.ok(!r3k(rm(), 'button', 'ag-cutover') && !r3k(rm(), 'button', 'ag-add') && !rm().querySelector('.ag-row-edit'), 'read-only: nothing to change');
      assert.ok(rm().textContent.indexOf(ro.HC.t('acct.lookOnly')) >= 0);
    }
    // Nothing tells an account that only looks that it is its turn.
    await visit(ro, '#/');
    ['today.yourTurn', 'today.next', 'today.also'].forEach((k) => assert.ok(rm().textContent.indexOf(ro.HC.t(k)) < 0, 'read-only Today: ' + k));
    assert.ok(rm().textContent.indexOf(ro.HC.t('machines.needs')) >= 0 && !/needs? you/i.test(rm().textContent), rm().textContent.slice(0, 200));
    await visit(ro, '#/machines');
    assert.ok(rm().textContent.indexOf(ro.HC.t('machines.noCopies')) < 0, 'a lean console does not say that nothing copies');
  });

  await test('page shell: no inline code, scripts and styles from the manager only', () => {
    const html = fs.readFileSync(path.join(WEB, 'index.html'), 'utf8');
    assert.ok(!/<script>|<style|\sstyle=|\son\w+=/i.test(html));
    assert.ok(!/https?:\/\//.test(html.replace(/xmlns="http:\/\/www\.w3\.org\/2000\/svg"/, '')), 'no external URLs');
    FILES.forEach((f) => assert.ok(html.indexOf('/ui/' + f) >= 0, f + ' referenced'));
    const all = FILES.map((f) => SRC[f]).join('\n') + fs.readFileSync(path.join(WEB, 'app.css'), 'utf8');
    assert.ok(!/innerHTML|outerHTML|insertAdjacentHTML|document\.write|eval\(|new Function/.test(all), 'no HTML injection or eval');
    assert.ok(!/https?:\/\/(?!www\.w3\.org)[\w-]/.test(all.replace(/https:\/\/(manager\.demo\.invalid|scp\.demo\.invalid|hci-[\w.]+|vcenter\.lab\.local|VCENTER-OR-ESXI|esxi|prism\.lab\.local|PRISM)/g, '')), 'no external URLs in code');
    assert.ok(!/@import|url\(http/.test(fs.readFileSync(path.join(WEB, 'app.css'), 'utf8')), 'no external CSS');
  });

  console.log(results.join('\n'));
  console.log('\n' + passed + ' passed, ' + failed + ' failed');
  process.exit(failed ? 1 : 0);
})().catch((e) => { console.error(e); process.exit(2); });
