// Walk-through: a junior engineer's first migration at enterprise size,
// through the real console against the real manager (the contract server,
// 127.0.0.1 only).
//
//   node internal/manager/webtest/walk.js [--lang en|th] [--no-build] [--out DIR]
//
// Two managers: a new one (HCIMIG_CONTRACT_EMPTY=1: the HCI connection and
// its destination are there, SCP is to be added, a vCenter with 3,000 VMs is
// to be signed in to), then one filled with 3,000 machines in every state
// (scaleFill) for the problems, the cutover night and the report.
//
// Each stage prints the clicks and the decisions (a value typed or chosen)
// it took, the time, the calls and bytes, what the page said in an alert,
// and writes the text of the page to DIR/walk-<lang>.txt for reading.
'use strict';
const fs = require('fs');
const path = require('path');
const { mkEvent } = require('./fakedom');
const K = require('./contract');

const args = process.argv.slice(2);
const opt = (k, d) => { const i = args.indexOf('--' + k); return i >= 0 ? args[i + 1] : d; };
const LANG = opt('lang', 'en');
const OUT = path.resolve(opt('out', path.join(K.ROOT, 'build', 'design', 'r5')));
const main = (win) => win.document.getElementById('main');
const textOf = (win) => main(win).textContent.replace(/\s+/g, ' ').trim();

async function run() {
  if (args.indexOf('--no-build') < 0) K.build();
  fs.mkdirSync(OUT, { recursive: true });
  const rows = [], dump = [];
  const R = K.makeRecorder();
  K.setCurrent(R);
  let cur = null;
  const stage = async (win, name, fn) => {
    R.page = name;
    cur = { name, clicks: 0, decisions: 0, notes: [] };
    const c0 = R.calls.length, e0 = R.errors.length, s0 = R.scriptErrors.length, t0 = Date.now();
    try { await fn(); } catch (e) { cur.notes.push('DEAD END: ' + (e && e.message || e)); }
    await K.settle(win, R, 300);
    const calls = R.calls.slice(c0);
    calls.filter((c) => c.bytes > 300e3).forEach((c) => cur.notes.push('large: ' + c.route + c.query + ' ' + Math.round(c.bytes / 1000) + ' KB'));
    rows.push(Object.assign(cur, { ms: Date.now() - t0, calls: calls.length, bytes: calls.reduce((a, c) => a + c.bytes, 0),
      errors: R.errors.slice(e0).map((e) => e.route + ' ' + e.status + ': ' + e.msg), script: R.scriptErrors.slice(s0), alerts: K.alertsOf(win) }));
    dump.push('==== ' + name + ' (' + win.location.hash + ')\n' + textOf(win).slice(0, 4000) + '\n');
  };
  const click = async (win, el, wait) => { if (!el) throw new Error('nothing to click'); cur.clicks++; el.click(); await K.settle(win, R, wait || 600); };
  const type = (el, v) => { if (!el) throw new Error('no field to fill'); cur.decisions++; K.setVal(el, v); };
  const key = (win, k) => K.byKey(main(win), k);
  const go = async (win, hash, wait) => { cur.clicks++; win.location.hash = hash; await K.settle(win, R, wait || 1500); };
  const note = (s) => cur.notes.push(s);

  // ---------------------------------------------------- a new manager
  process.stderr.write('walk: a new manager, a vCenter with 3,000 VMs …\n');
  const a = await startEmpty();
  try {
    const win = K.bootReal(a.url, R, LANG);
    await stage(win, '1. First look and sign-in', async () => {
      await K.settle(win, R, 2000);
      const open = key(win, 'signin-token-open'); if (open) await click(win, open, 100);
      type(key(win, 'signin-token'), a.token);
      await click(win, key(win, 'signin-token-go'), 3000);
      if (!win.HC.app.signedIn) throw new Error('not signed in');
    });
    await stage(win, '2. The SCP connection', async () => {
      await go(win, '#/destinations');
      const add = main(win).querySelectorAll('a').filter((x) => x.getAttribute('href') === '#/destinations/scp')[0];
      if (!add) { note('no way to SCP on Destinations: typed the address #/destinations/scp'); }
      await go(win, '#/destinations/scp');
      type(key(win, 'scp-url'), a.scpURL);
      type(key(win, 'scp-ak'), '0123456789abcdef0123456789abcdef'); // the fake's test keys
      type(key(win, 'scp-sk'), 'fedcba9876543210fedcba9876543210');
      await click(win, key(win, 'scp-go'), 4000);
      const err = main(win).querySelector('.problem, [role="alert"]');
      if (/destinations\/scp/.test(win.location.hash)) throw new Error('SCP not added: ' + (err ? err.textContent.replace(/\s+/g, ' ').slice(0, 300) : textOf(win).slice(0, 300)));
    });
    await stage(win, '3. The first vCenter (3,000 VMs)', async () => {
      await go(win, '#/add');
      const vm = main(win).querySelectorAll('a').filter((x) => /#\/add\/vmware/.test(x.getAttribute('href') || ''))[0];
      if (vm) await click(win, vm, 800); else await go(win, '#/add/vmware');
      type(key(win, 'vs-url'), 'vc01.example.local');
      type(key(win, 'vs-user'), 'reader@example.local');
      type(key(win, 'vs-pw'), 'walk-through-password');
      await click(win, key(win, 'vs-go'), 5000);
      if (!main(win).querySelector('[data-inv]')) throw new Error('no inventory after signing in');
    });
    await stage(win, '4. Mapping rules', async () => {
      await go(win, '#/rules');
      note('rules page read; no rule written by the walk (the rule editor is a form of its own)');
    });
    await stage(win, '5. One cluster (500 VMs) set up and added', async () => {
      await go(win, '#/add/vmware?conn=vc01.example.local', 3000);
      const node = main(win).querySelectorAll('[data-node]').filter((x) => /\/cl-0\/?$/.test(x.getAttribute('data-node')))[0];
      if (!node) throw new Error('no cluster cl-0 in the tree: ' + main(win).querySelectorAll('[data-node]').map((x) => x.getAttribute('data-node')).slice(0, 8).join(' '));
      await click(win, node.querySelector('.inv-name'), 1500);
      await click(win, key(win, 'inv-pick-all'), 600);
      await click(win, key(win, 'inv-setup'), 1500);
      const x = key(win, 'inv-where-x'); if (x) await click(win, x, 300);
      const d = main(win).querySelectorAll('[data-where-opt]').filter((e) => /^dest:/.test(e.getAttribute('data-where-opt')))[0];
      if (d) { cur.decisions++; await click(win, d, 1500); }
      const goBtn = key(win, 'inv-go');
      if (!goBtn || goBtn.disabled) throw new Error('Add not offered: ' + textOf(win).slice(-500));
      await click(win, goBtn, 8000);
      for (let i = 0; i < 30 && main(win).querySelector('[data-batch="running"]'); i++) await K.settle(win, R, 2000);
      const b = main(win).querySelector('[data-batch]');
      note('batch: ' + (b ? b.getAttribute('data-batch') + ' · ' + b.textContent.replace(/\s+/g, ' ').slice(0, 200) : 'no batch card'));
    });
  } finally { a.stop(); }

  // ------------------------------------------ 3,000 machines under way
  process.stderr.write('walk: 3,000 machines in every state …\n');
  const b = await K.startServer(3000);
  try {
    const win = K.bootReal(b.url, R, LANG);
    await stage(win, '6. Sign in to a manager with 3,000 machines', async () => {
      await K.settle(win, R, 2000);
      const open = key(win, 'signin-token-open'); if (open) await click(win, open, 100);
      type(key(win, 'signin-token'), b.token);
      await click(win, key(win, 'signin-token-go'), 3000);
    });
    // The wave of the night: about 200 machines whose first copy is done,
    // one cluster (chosen from its count in the list's filter).
    // Round 9: a machine saved with "start" counts as copying, so the
    // fixture may have none "to start"; problems are started again too.
    const GROUPS = 'group=ready&group=to-start&group=problem';
    const fac = await K.raw(b.url, b.token, 'GET', '/api/machines?page_size=1&facets=1&' + GROUPS);
    const cls = ((fac.facets || {}).cluster || []).filter((f) => f.value).sort((x, y) => Math.abs(x.count - 200) - Math.abs(y.count - 200))[0] || {};
    await stage(win, '7. A wave of the night', async () => {
      await go(win, '#/waves/new');
      const at = (h) => new Date(Date.now() + h * 3600e3).toISOString().slice(0, 16);
      type(key(win, 'wv-f-name'), 'w-night');
      type(key(win, 'wv-f-start'), at(8));
      type(key(win, 'wv-f-end'), at(14));
      await click(win, key(win, 'wv-f-save'), 1500);
      if (!/w-night/.test(win.location.hash)) note('the wave was not saved: ' + (main(win).querySelector('.problem, [role="alert"]') || main(win)).textContent.replace(/\s+/g, ' ').slice(0, 300));
      cur.decisions++; // the cluster, from the filter
      await go(win, '#/machines?view=table&' + GROUPS + '&cluster=' + encodeURIComponent(cls.value || ''), 2000);
      const all = key(win, 'fl-pick-matching') || main(win).querySelector('input[data-pick-all]');
      if (!all) throw new Error('no way to choose all that match');
      if (all.tagName === 'INPUT') { cur.clicks++; all.checked = true; all.dispatchEvent(mkEvent('change')); await K.settle(win, R, 300); } else await click(win, all, 300);
      const bar = main(win).querySelector('[data-bulk]');
      note('chosen for the wave: ' + (bar ? bar.getAttribute('data-bulk') : 'nothing'));
      await click(win, key(win, 'fl-act-set-wave'), 300);
      const d = win.document.body.querySelector('dialog'), sel = d && d.querySelector('select');
      if (sel) { cur.decisions++; sel.value = 'w-night'; sel.dispatchEvent(mkEvent('change')); await K.settle(win, R, 100); }
      await click(win, K.lastDialogButton(win), 2500);
      const res = main(win).querySelector('[data-act-result]');
      note(res ? 'result: ' + res.textContent.replace(/\s+/g, ' ').slice(0, 200) : 'no result shown');
    });
    await stage(win, '8. Start the copies of the wave', async () => {
      await go(win, '#/waves/w-night', 2000);
      const st = key(win, 'wv-start');
      if (st && st.disabled) { note('Start copies is not offered: ' + textOf(win).slice(0, 160)); return; }
      await click(win, st, 300);
      await click(win, K.lastDialogButton(win), 3000);
      const res = main(win).querySelector('[data-wave-result], [role="status"]');
      note(res ? 'said: ' + res.textContent.replace(/\s+/g, ' ').slice(0, 200) : 'nothing said after the start');
    });
    await stage(win, '9. Problems: from Today to the failed copies', async () => {
      await go(win, '#/', 2500);
      const cause = main(win).querySelectorAll('a').filter((x) => /cause=/.test(x.getAttribute('href') || ''))[0];
      if (!cause) throw new Error('no problem by cause on Today');
      await click(win, cause, 2000);
      const row = main(win).querySelectorAll('a').filter((x) => /^#\/machine\//.test(x.getAttribute('href') || ''))[0];
      if (row) await click(win, row, 2000);
    });
    await stage(win, '10. Problems: hand-over failed, sign-in needed, waits its turn', async () => {
      await go(win, '#/machines?view=table&group=problem', 2000);
      await go(win, '#/machines?view=table&queued=yes', 2000);
      const signin = main(win).querySelector('[data-signin-conn]');
      note(signin ? 'a sign-in is asked for' : 'no sign-in banner on this list');
    });
    await stage(win, '11. The cutover night', async () => {
      await go(win, '#/machines?view=table&group=ready', 2000);
      const all = key(win, 'fl-pick-matching') || main(win).querySelector('input[data-pick-all]');
      if (all && all.tagName === 'INPUT') { cur.clicks++; all.checked = true; all.dispatchEvent(mkEvent('change')); await K.settle(win, R, 300); } else if (all) await click(win, all, 300);
      await click(win, key(win, 'fl-act-plan-cutover'), 300);
      const dl = win.document.body.querySelector('dialog'), at = dl && dl.querySelector('input');
      if (at) { cur.decisions++; K.setVal(at, new Date(Date.now() + 20 * 3600e3).toISOString().slice(0, 16)); }
      await click(win, K.lastDialogButton(win), 2500);
      const again = K.lastDialogButton(win); if (again) await click(win, again, 2500);
    });
    await stage(win, '12. The report', async () => {
      await go(win, '#/machines?view=table', 1500);
      const to = main(win).querySelector('[data-key="report"]');
      if (!to) { note('no report button on All machines'); return; }
      await go(win, to.getAttribute('href'), 1500);
      const rep = main(win).querySelector('[data-report="page"]'), st = main(win).querySelector('[data-rp-state]');
      note(rep ? 'report: ' + rep.getAttribute('href') + ', ' + st.getAttribute('data-rp-state') + ' (' + (st.getAttribute('data-rp-open') || 0) + ' open)' : 'no report on its page');
    });
  } finally { b.stop(); }

  // ------------------------------------------------------------ out
  console.log('stage'.padEnd(58) + 'clicks  decisions  time      calls  KB');
  rows.forEach((r) => console.log(r.name.padEnd(58) + String(r.clicks).padEnd(8) + String(r.decisions).padEnd(11) + (r.ms + ' ms').padEnd(10) + String(r.calls).padEnd(7) + Math.round(r.bytes / 1000)));
  rows.forEach((r) => {
    const all = r.notes.concat(r.errors.map((e) => 'call: ' + e), r.script.map((e) => 'script: ' + e), r.alerts.map((e) => 'said: ' + e));
    if (all.length) { console.log('\n' + r.name); all.forEach((x) => console.log('  - ' + x)); }
  });
  fs.writeFileSync(path.join(OUT, 'walk-' + LANG + '.txt'), dump.join('\n'));
  console.log('\npage texts: ' + path.join(OUT, 'walk-' + LANG + '.txt'));
}

// The new manager: the contract server without machines, SCP to be added.
function startEmpty() {
  const { spawn } = require('child_process');
  return new Promise((resolve, reject) => {
    const p = spawn(path.join(K.ROOT, 'build', 'contract', 'manager.test'), ['-test.run', '^TestContractServer$', '-test.timeout', '0'], {
      cwd: K.ROOT, env: Object.assign({}, process.env, { HCIMIG_CONTRACT: '1', HCIMIG_CONTRACT_EMPTY: '1', HCIMIG_CONTRACT_VMS: '3000' }), stdio: ['pipe', 'pipe', 'ignore']
    });
    let out = '', done = false;
    p.stdout.on('data', (d) => {
      out += d;
      const m = /CONTRACT-READY (\S+) (\S+)/.exec(out), s = /CONTRACT-SCP (\S+)/.exec(out);
      if (m && s && !done) { done = true; resolve({ url: m[1], token: m[2], scpURL: s[1], stop: () => { p.stdin.end(); setTimeout(() => p.kill(), 2000).unref(); } }); }
    });
    p.on('exit', (c) => { if (!done) reject(new Error('the walk server ended (' + c + ')')); });
  });
}

run().then(() => process.exit(0), (e) => { console.error(e && e.stack || e); process.exit(2); });
