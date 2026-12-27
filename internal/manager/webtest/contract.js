// Contract run: the real console against the real manager.
//
//   node internal/manager/webtest/contract.js [--sizes 20,3000] [--big 20000] [--no-build] [--verbose]
//
// It builds the manager's test binary for this machine through
// scripts/go.sh (Go runs in Docker here), starts its contract server
// (internal/manager/contractserver_test.go: the real HTTP handler on
// 127.0.0.1 with the Go tests' fakes and a filled state), loads the console
// files (no demo) in the fake DOM with fetch pointed at that server, signs
// in with the admin token and then as a named account, and walks the pages.
//
// For every page: no script error, no call answered 4xx/5xx that the page
// did not expect, and every field the page reads is in the answer: the
// JSON each fetch returns is wrapped in a Proxy that records reads of
// missing keys ("console reads X.y, manager does not send it"). Fields the
// manager leaves out on purpose when empty are listed in
// contract-optional.txt. At the end the demo is asked the same calls and
// its answers are compared with the manager's, key by key and type by type,
// so the demo cannot drift from the contract (contract-demo-ok.txt lists
// what the demo may add).
//
// Exit status 1 on any mismatch. Nothing leaves 127.0.0.1.
'use strict';
const fs = require('fs');
const path = require('path');
const vm = require('vm');
const { spawn, execFileSync } = require('child_process');
const { makeWindow, mkEvent } = require('./fakedom');

const ROOT = path.join(__dirname, '..', '..', '..');
const WEB = path.join(__dirname, '..', 'web');
const BIN = path.join(ROOT, 'build', 'contract', 'manager.test');
const args = process.argv.slice(2);
const opt = (k, d) => { const i = args.indexOf('--' + k); return i >= 0 ? args[i + 1] : d; };
const flag = (k) => args.indexOf('--' + k) >= 0;
const SIZES = opt('sizes', '20,3000').split(',').map(Number).filter(Boolean);
const BIG = opt('big', '20000').split(',').map(Number).filter(Boolean);
const VERBOSE = flag('verbose');

// The console files in the page's order; the demo files only for the demo check.
const ORDER = (fs.readFileSync(path.join(WEB, 'index.html'), 'utf8').match(/src="\/ui\/[^"]+\.js"/g) || []).map((s) => s.slice(9, -1));
const REAL_FILES = ORDER.filter((f) => !/^demo/.test(f));
const SRC = {};
ORDER.forEach((f) => { SRC[f] = fs.readFileSync(path.join(WEB, f), 'utf8'); });

// ------------------------------------------------------------ lists
function readList(name) {
  const p = path.join(__dirname, name);
  if (!fs.existsSync(p)) return [];
  return fs.readFileSync(p, 'utf8').split('\n').map((l) => l.replace(/#.*/, '').trim()).filter(Boolean).map((l) => {
    const re = new RegExp('^' + l.replace(/[.+?^${}()|[\]\\]/g, '\\$&').replace(/\*/g, '.*') + '$');
    return { line: l, re, used: 0 };
  });
}
const OPTIONAL = readList('contract-optional.txt');
// Mismatches on the manager's side, reported to it and not yet closed:
// printed as OPEN, they do not fail the run; a line no longer seen says so.
const OPEN = readList('contract-open.txt');
const DEMO_OK = readList('contract-demo-ok.txt');
const listed = (list, s) => { const x = list.filter((o) => o.re.test(s))[0]; if (x) x.used++; return !!x; };
// Answers the console expects and handles (a refusal it shows, a feature
// an older manager lacks).
const EXPECTED = [
  /^GET \/api\/manager\/network 40[49]$/,
  /^POST \/api\/login 401$/,
  /^GET \/api\/auth 401$/,
  // A machine's datastore choice reads the HCI's datastores; the contract
  // server's HCI cannot be reached. The form says so under the field and
  // keeps "as the destination".
  /^GET \/api\/connections\/\{name\}\/options 400$/
];

// ------------------------------------------------------------ build, server
function build() {
  if (flag('no-build') && fs.existsSync(BIN)) return;
  const env = Object.assign({}, process.env, { GOOS: process.platform === 'darwin' ? 'darwin' : 'linux', GOARCH: process.arch === 'arm64' ? 'arm64' : 'amd64' });
  process.stderr.write('building the contract server (scripts/go.sh test -c) …\n');
  execFileSync(path.join(ROOT, 'scripts', 'go.sh'), ['test', '-c', '-o', 'build/contract/manager.test', './internal/manager/'], { cwd: ROOT, env, stdio: ['ignore', 'inherit', 'inherit'] });
}
function startServer(n, extra) {
  return new Promise((resolve, reject) => {
    const p = spawn(BIN, ['-test.run', '^TestContractServer$', '-test.v', '-test.timeout', '0'], {
      cwd: ROOT, env: Object.assign({}, process.env, { HCIMIG_CONTRACT: '1', HCIMIG_CONTRACT_N: String(n) }, extra || {}), stdio: ['pipe', 'pipe', 'pipe']
    });
    let out = '', done = false;
    const t = setTimeout(() => { if (!done) { p.kill(); reject(new Error('the contract server did not start in 10 minutes')); } }, 600000);
    p.stdout.on('data', (d) => {
      out += d;
      const m = /CONTRACT-READY (\S+) (\S+)/.exec(out);
      if (m && !done) { done = true; clearTimeout(t); resolve({ url: m[1], token: m[2], stop: () => { p.stdin.end(); setTimeout(() => p.kill(), 2000).unref(); } }); }
    });
    p.stderr.on('data', (d) => { if (VERBOSE) process.stderr.write(d); });
    p.on('exit', (c) => { if (!done) { clearTimeout(t); reject(new Error('the contract server ended (' + c + '): ' + out.slice(-2000))); } });
  });
}
async function raw(base, token, method, p, body) {
  const r = await fetch(base + p, { method, headers: { Authorization: 'Bearer ' + token, 'X-Hcimig': '1', 'Content-Type': 'application/json' }, body: body === undefined ? undefined : JSON.stringify(body) });
  const text = await r.text();
  let j = null; try { j = JSON.parse(text); } catch (e) { /* not JSON */ }
  if (!r.ok) throw new Error(method + ' ' + p + ': ' + r.status + ' ' + text.slice(0, 300));
  return j;
}

// ------------------------------------------------------------ recording
function routeOf(method, url) {
  let p = new URL(url, 'http://x').pathname;
  p = p.replace(/^(\/api\/jobs\/batch\/)[^/]+/, '$1{id}')
    .replace(/^(\/api\/jobs\/)(?!batch(\/|$))[^/]+/, '$1{id}')
    .replace(/^(\/api\/(connections|destinations|waves|app-groups|accounts)\/)[^/]+/, '$1{name}')
    .replace(/^(\/api\/nodes\/)[^/]+/, '$1{id}')
    .replace(/^(\/api\/plans\/)[^/]+/, '$1{list}')
    .replace(/^(\/api\/wan\/codes\/)[^/]+/, '$1{id}');
  return method + ' ' + p;
}
const SKIP = new Set(['then', 'toJSON', 'constructor', '__proto__', 'valueOf', 'toString', 'nodeType', 'length', 'prototype', 'catch']);
function makeRecorder() {
  const R = { page: '', missing: new Map(), reads: new Map(), samples: new Map(), present: new Map(), calls: [], errors: [], scriptErrors: [], budget: [] };
  R.wrap = function (v, route, pth) {
    const cache = new WeakMap();
    const wrapIn = (x, p) => {
      if (x === null || typeof x !== 'object') return x;
      if (cache.has(x)) return cache.get(x);
      const isArr = Array.isArray(x);
      const px = new Proxy(x, {
        get(t, k, rcv) {
          const val = Reflect.get(t, k, rcv);
          if (typeof k === 'symbol' || SKIP.has(k)) return val;
          if (isArr && /^\d+$/.test(k)) return wrapIn(val, p + '[]');
          if (!Object.prototype.hasOwnProperty.call(t, k)) {
            if (k in t) return val; // a method of Array or Object
            const key = route + ' → ' + (p ? p + '.' : '') + k;
            if (!R.missing.has(key)) R.missing.set(key, new Set());
            R.missing.get(key).add(R.page);
            return val;
          }
          const rk = route + ' ' + (p ? p + '.' : '') + k;
          if (!R.reads.has(rk)) R.reads.set(rk, typeOf(val));
          return wrapIn(val, (p ? p + '.' : '') + k);
        }
      });
      cache.set(x, px);
      return px;
    };
    return wrapIn(v, pth);
  };
  return R;
}
function typeOf(v) { return v === null ? 'null' : Array.isArray(v) ? 'array' : typeof v; }

// ------------------------------------------------------------ the console
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
function bootReal(base, R, lang) {
  const jar = {};
  const inflight = new Set();
  const ss = {};
  const win = makeWindow(base + '/#/', {
    sessionStorage: { getItem: (k) => (k in ss ? ss[k] : null), setItem: (k, v) => { ss[k] = String(v); }, removeItem: (k) => { delete ss[k]; } }
  });
  if (lang) win.store['hcimig.lang'] = lang;
  win.console = Object.assign({}, console, { error: (...a) => { R.scriptErrors.push(R.page + ': console.error ' + a.map(String).join(' ').slice(0, 300)); } });
  win.fetch = function (p, init) {
    init = init || {};
    const method = init.method || 'GET';
    const url = new URL(p, base + '/').toString();
    const route = routeOf(method, url);
    const headers = Object.assign({}, init.headers || {});
    const cookie = Object.keys(jar).map((k) => k + '=' + jar[k]).join('; ');
    if (cookie) headers.Cookie = cookie;
    const t0 = Date.now(), page = R.page;
    if (process.env.CONTRACT_TRACE && method !== 'GET' && !/login/.test(route)) process.stderr.write('> ' + route + ' ' + String(init.body || '').slice(0, 600) + '\n');
    const pr = fetch(url, { method, headers, body: init.body, redirect: 'manual' }).then(async (r) => {
      const text = await r.text();
      (r.headers.getSetCookie ? r.headers.getSetCookie() : []).forEach((c) => {
        const m = /^([^=]+)=([^;]*)/.exec(c);
        if (m) { if (m[2] === '' || /max-age=0|expires=Thu, 01 Jan 1970/i.test(c)) delete jar[m[1]]; else jar[m[1]] = m[2]; }
      });
      R.calls.push({ page, route, query: new URL(url).search, status: r.status, ms: Date.now() - t0, bytes: text.length });
      if (process.env.CONTRACT_CALLS) process.stderr.write('  ' + page + ' | ' + method + ' ' + new URL(url).pathname + new URL(url).search + ' ' + r.status + ' ' + text.length + 'B ' + (r.status >= 400 || text.length < 200 ? text.slice(0, 200) : '') + '\n');
      // Not signed in yet: the console asks, is told 401 and shows the sign-in.
      const anon = !cookie && !headers.Authorization;
      if (!r.ok && !(anon && r.status === 401) && !EXPECTED.some((re) => re.test(route + ' ' + r.status))) {
        let msg = text.slice(0, 300); try { msg = JSON.parse(text).error || msg; } catch (e) { /* plain */ }
        R.errors.push({ page, route, status: r.status, msg, body: init.body ? String(init.body).slice(0, 300) : '' });
      }
      let json = null;
      try { json = JSON.parse(text); } catch (e) { /* not JSON */ }
      if (json && r.ok && method === 'GET' && !R.samples.has(route)) R.samples.set(route, { url: new URL(url).pathname + new URL(url).search, json });
      if (process.env.CONTRACT_TRACE && /resolve/.test(route)) process.stderr.write('< ' + text.slice(0, 1500) + '\n');
      if (json && r.ok) { const pr0 = R.present.get(route) || new Set(); for (const k of shapeOf(json, '', new Map()).keys()) pr0.add(k); R.present.set(route, pr0); }
      return {
        ok: r.ok, status: r.status, statusText: r.statusText, headers: { get: (n) => r.headers.get(n) },
        json: () => (json === null ? Promise.reject(new Error('not JSON')) : Promise.resolve(R.wrap(json, route, ''))),
        text: () => Promise.resolve(text), blob: () => Promise.resolve({ size: text.length, type: r.headers.get('content-type') || '' })
      };
    });
    inflight.add(pr);
    const drop = () => inflight.delete(pr);
    pr.then(drop, drop);
    return pr;
  };
  win.URL = Object.assign(function () { return URL.apply(this, arguments); }, URL, { createObjectURL: () => 'blob:contract', revokeObjectURL: () => {} });
  win.inflight = inflight;
  const ctx = vm.createContext(win);
  REAL_FILES.forEach((f) => vm.runInContext(SRC[f], ctx, { filename: f }));
  return win;
}
// settle: the page's calls answered and the virtual time it waits for gone.
async function settle(win, R, virt) {
  virt = virt || 1500;
  let spent = 0;
  for (let guard = 0; guard < 2000; guard++) {
    if (win.inflight.size) { await Promise.race([Promise.allSettled([...win.inflight]), sleep(60000)]); continue; }
    try { await win.timers.advance(100); } catch (e) { R.scriptErrors.push(R.page + ': ' + (e && e.stack || e).toString().split('\n').slice(0, 3).join(' / ')); }
    spent += 100;
    if (spent >= virt && !win.inflight.size) { await sleep(5); if (!win.inflight.size) return; }
  }
}
const main = (win) => win.document.getElementById('main');
const byKey = (root, k) => root.querySelectorAll('[data-key]').filter((x) => x.getAttribute('data-key') === k)[0];
function setVal(el, v) { el.value = v; el.dispatchEvent(mkEvent('input')); el.dispatchEvent(mkEvent('change')); }
function lastDialogButton(win) { const d = win.document.body.querySelectorAll('dialog').slice(-1)[0]; return d ? d.querySelectorAll('button').slice(-1)[0] : null; }
function alertsOf(win) { return win.document.body.querySelectorAll('[role="alert"]').map((a) => a.textContent.replace(/\s+/g, ' ').trim().slice(0, 160)); }

// Budgets: what one page may fetch in all, at any size, so that the whole
// state cannot creep back (docs/api-reference.md, "Following progress at scale").
// No single call above CALL_MAX except a deliberate export.
const BUDGETS = [
  // Paging reads two pages of 100 rows. In the default order the first
  // pages are the rows with the most to say (problems, copies under way),
  // about 1 KB each, so it gets a little more than the other list steps.
  // Sign-in reads the slim state once. At the size walked here (hundreds of
  // clusters) about 155 KB of it are the connections and destinations, the
  // same at 20 machines as at 20,000; the rest are settings, which grew by
  // a few hundred bytes with the functions of 2026-12-10 (address look,
  // free-space floor, roles, hand-off). Since 2026-12-14 every connection also
  // has the certificate it is held to (fingerprint and dates, about 180 bytes
  // each, 72 KB for the 402 connections here), which its page shows. 300 KB
  // leaves room for that and still fails when anything per machine comes back.
  [/^sign-in/, 300e3], [/Today$/, 100e3], [/All machines: paging/, 220e3], [/All machines/, 200e3], [/^Machine/, 150e3],
  [/^Add/, 600e3], [/[Ww]ave/, 200e3], [/^Destinations/, 300e3], [/.*/, 300e3]
];
const CALL_MAX = 1e6;
const EXPORTS = /\/(report|backup|diagnostics|export)\b|csv/;
const budgetOf = (page) => BUDGETS.filter((b) => b[0].test(page))[0][1];
const kb = (n) => Math.round(n / 1000) + ' KB';

// ------------------------------------------------------------ the walk
async function walk(n, base, token, opts) {
  const R = makeRecorder();
  CURRENT = R;
  const lines = [];
  const step = async (win, name, fn) => {
    R.page = name + ' @' + n;
    const c0 = R.calls.length, e0 = R.errors.length, s0 = R.scriptErrors.length, t0 = Date.now();
    try { await fn(); } catch (e) { R.scriptErrors.push(R.page + ': walk: ' + (e && e.message || e)); }
    await settle(win, R, 300);
    const calls = R.calls.slice(c0);
    const bytes = calls.reduce((a, c) => a + c.bytes, 0);
    lines.push({ n, page: name, ms: Date.now() - t0, calls: calls.length, bytes, errors: R.errors.length - e0, script: R.scriptErrors.length - s0, alerts: alertsOf(win) });
    const big = calls.filter((c) => c.bytes > CALL_MAX && !EXPORTS.test(c.route)).sort((a, b) => b.bytes - a.bytes);
    big.forEach((c) => R.budget.push('budget: call ' + c.route + c.query + ' on "' + name + '" is ' + kb(c.bytes) + ', above ' + kb(CALL_MAX) + ' (at ' + n + ')'));
    const most = calls.slice().sort((a, b) => b.bytes - a.bytes)[0];
    if (bytes > budgetOf(name)) R.budget.push('budget: "' + name + '" fetched ' + kb(bytes) + ', its budget is ' + kb(budgetOf(name)) + '; the largest: ' + most.route + most.query + ' ' + kb(most.bytes) + ' (at ' + n + ')');
  };
  const visit = async (win, hash, virt) => { win.location.hash = hash; await settle(win, R, virt || 1500); };

  // Test data through the API, as the console would make it.
  const st = await raw(base, token, 'GET', '/api/state');
  const jobs = st.jobs || [];
  const pick = (f) => (jobs.filter(f)[0] || {}).id;
  const ids = {
    copying: pick((j) => j.state === 'syncing'), insync: pick((j) => j.state === 'synced'), failed: pick((j) => j.state === 'failed'),
    done: pick((j) => j.state === 'done' && !j.scp), handover: pick((j) => j.scp && j.scp.state === 'failed'), new: pick((j) => j.state === 'new'),
    'verify due': pick((j) => j.rehash_next), 'verify result': pick((j) => j.state === 'synced' && (j.passes || []).some((p) => p.rehash))
  };
  const vsphere = (st.connections || []).filter((c) => c.collector && c.kind === 'vsphere').map((c) => c.name).sort()[0];
  const anyDest = (st.destinations || []).map((d) => d.name).sort()[0];
  const later = (h) => new Date(Date.now() + h * 3600e3).toISOString();
  if (!opts.lists) {
    await raw(base, token, 'POST', '/api/waves', { name: 'w-contract', note: 'contract run', window_start: later(1), window_end: later(7), max_copies: 5, times: { rest: 'limit', mbps: 500 } }).catch(() => {});
    const some = jobs.filter((j) => j.state === 'synced' || j.state === 'ready').slice(0, 5).map((j) => j.id);
    await raw(base, token, 'POST', '/api/machines/act', { action: 'set-wave', arg: 'w-contract', ids: some }).catch((e) => R.errors.push({ page: 'setup', route: 'POST /api/machines/act', status: 0, msg: e.message }));
    // An application group of three of them, in two tiers.
    await raw(base, token, 'POST', '/api/app-groups', { name: 'g-contract', note: 'contract run' }).catch(() => {});
    await raw(base, token, 'POST', '/api/app-groups/g-contract/add', { ids: some.slice(0, 3), tier: 1 }).catch((e) => R.errors.push({ page: 'setup', route: 'POST /api/app-groups/{name}/add', status: 0, msg: e.message }));
    await raw(base, token, 'POST', '/api/app-groups/g-contract/set-tier', { ids: some.slice(1, 2), tier: 2 }).catch(() => {});
    await raw(base, token, 'POST', '/api/accounts', { name: 'contract-op', role: 'operator', password: 'contract-run-password-1', scope: { connections: [vsphere], waves: ['w-contract'] } }).catch(() => {});
  }

  // --- the admin, with the token (the owner's second way in).
  const win = bootReal(base, R, opts.lang || 'en');
  await step(win, 'sign-in (admin token)', async () => {
    await settle(win, R, 2000);
    const open = byKey(main(win), 'signin-token-open'); if (open) { open.click(); await settle(win, R, 100); }
    const inp = byKey(main(win), 'signin-token');
    if (!inp) throw new Error('no admin-token field on the sign-in page: ' + main(win).textContent.slice(0, 200));
    setVal(inp, token);
    byKey(main(win), 'signin-token-go').click();
    await settle(win, R, 3000);
    if (!win.HC.app.signedIn) throw new Error('not signed in: ' + main(win).textContent.slice(0, 200));
  });
  await step(win, 'Today', () => visit(win, '#/', 2500));
  await step(win, 'All machines', () => visit(win, '#/machines?view=table'));
  await step(win, 'All machines: search', async () => { const q = byKey(main(win), 'fl-q'); setVal(q, 'app-0001'); await settle(win, R, 800); });
  for (const g of ['problem', 'ready', 'to-start', 'moving', 'done']) await step(win, 'All machines: ' + g, () => visit(win, '#/machines?view=table&group=' + g));
  await step(win, 'All machines: a facet', () => visit(win, '#/machines?view=table&destination=' + encodeURIComponent(anyDest || '')));
  await step(win, 'All machines: by cluster', () => visit(win, '#/machines?view=table&by=cluster'));
  await step(win, 'All machines: paging', async () => {
    await visit(win, '#/machines?view=table');
    const wrap = main(win).querySelector('[data-rows]');
    if (wrap) { wrap.scrollTop = 64 * 260; wrap.dispatchEvent(mkEvent('scroll')); }
    await settle(win, R, 1500);
  });
  if (opts.lists) return { R, lines };
  await step(win, 'All machines: choose all + pause', async () => {
    await visit(win, '#/machines?view=table&q=' + encodeURIComponent('app-0000'));
    const all = byKey(main(win), 'fl-pick-matching') || main(win).querySelectorAll('input[data-pick]').filter((c) => !c.disabled)[0];
    if (!all) throw new Error('nothing to choose');
    if (all.tagName === 'INPUT') { all.checked = true; all.dispatchEvent(mkEvent('change')); } else all.click();
    await settle(win, R, 100);
    const b = byKey(main(win), 'fl-act-pause'); if (!b) throw new Error('no Pause in the bulk bar');
    b.click(); await settle(win, R, 100);
    lastDialogButton(win).click(); await settle(win, R, 1500);
    const again = lastDialogButton(win); if (again) { again.click(); await settle(win, R, 1500); }
  });
  for (const k of Object.keys(ids)) if (ids[k]) await step(win, 'Machine: ' + k, () => visit(win, '#/machine/' + ids[k], 2000));
  await step(win, 'Machine: change where it goes', async () => {
    await visit(win, '#/machine/' + (ids.new || ids.insync));
    const b = byKey(main(win), 'd-retarget'); if (!b) throw new Error('no Change where it goes');
    b.click(); await settle(win, R, 300);
    const x = byKey(main(win), 'rt-where-x'); if (x) { x.click(); await settle(win, R, 200); }
    const o = main(win).querySelectorAll('[data-where-opt]').filter((e) => /^dest:/.test(e.getAttribute('data-where-opt')))[1];
    if (o) { o.click(); await settle(win, R, 600); }
    const s = byKey(main(win), 'rt-save'); if (s) { s.click(); await settle(win, R, 1500); }
  });
  // A machine not set up yet: the lean console lists it short; its set-up
  // page reads it whole and offers its disks (the lab found an empty page).
  await step(win, 'Set up a machine read through a collector', async () => {
    await visit(win, '#/setup/contract-free-vm', 2000);
    const txt = main(win).textContent;
    if (txt.indexOf('Hard disk 2') < 0 || txt.indexOf('Ubuntu 22.04') < 0) throw new Error('the source is not shown whole: ' + txt.replace(/\s+/g, ' ').slice(0, 400));
  });
  await step(win, 'Add: connections', () => visit(win, '#/add/vmware'));
  await step(win, 'Add: the tree of a vCenter', () => visit(win, '#/add/vmware?conn=' + encodeURIComponent(vsphere), 3000));
  await step(win, 'Add: batch set-up, the picker, the rules\' dry run', async () => {
    const inv = main(win).querySelector('[data-inv]');
    if (!inv) throw new Error('no inventory');
    inv.querySelectorAll('input[data-vm-ref]').filter((c) => !c.disabled).slice(0, 3).forEach((c) => { c.checked = true; c.dispatchEvent(mkEvent('change')); });
    const s = byKey(inv, 'inv-setup'); if (!s) throw new Error('no set-up button');
    s.click(); await settle(win, R, 1500);
    const x = byKey(main(win), 'inv-where-x'); if (x) { x.click(); await settle(win, R, 300); }
    const rules = main(win).querySelectorAll('[data-where-opt]').filter((e) => e.getAttribute('data-where-opt') === 'rules')[0];
    if (rules) { rules.click(); await settle(win, R, 1500); }
  });
  await step(win, 'Add: an SCP pool, a tenant searched, the place', async () => {
    const x = byKey(main(win), 'inv-where-x'); if (x) { x.click(); await settle(win, R, 300); }
    const pool = main(win).querySelectorAll('[data-where-opt]').filter((e) => /^pool:/.test(e.getAttribute('data-where-opt')))[0];
    if (!pool) throw new Error('no SCP pool in the picker');
    pool.click(); await settle(win, R, 1500);
    const tq = byKey(main(win), 'inv-tq'); if (tq) { setVal(tq, 'tenant'); await settle(win, R, 1200); }
    const t1 = main(win).querySelectorAll('[data-tenant-opt]').filter((e) => /tenant-one/.test(e.textContent))[0];
    if (t1) { t1.click(); await settle(win, R, 1500); }
  });
  await step(win, 'Add: send the batch', async () => {
    const x = byKey(main(win), 'inv-where-x'); if (x) { x.click(); await settle(win, R, 300); }
    const d = main(win).querySelectorAll('[data-where-opt]').filter((e) => /^dest:/.test(e.getAttribute('data-where-opt')))[0];
    if (d) { d.click(); await settle(win, R, 1500); }
    const go = byKey(main(win), 'inv-go'); if (!go || go.disabled) throw new Error('Add is not offered: ' + (main(win).querySelector('[data-form="inv-setup"]') || main(win)).textContent.replace(/\s+/g, ' ').slice(-700));
    go.click(); await settle(win, R, 4000);
  });
  // Planning from a list: the link on Add, a list read by the manager (a
  // CSV with hcimig's own columns, naming VMs of the fake vCenter and one
  // that is nowhere), its assessment, the preview against the connection,
  // one state, and the apply.
  await step(win, 'Add: from a list, the assessment', async () => {
    await visit(win, '#/add');
    if (!main(win).querySelector('[data-plan-link]')) throw new Error('Add has no link to planning from a list');
    await visit(win, '#/add/list');
    const vms = await raw(base, token, 'GET', '/api/connections/' + encodeURIComponent(vsphere) + '/vms?page_size=200');
    const free = (vms.vms || []).filter((v) => !v.added && !v.blocked).slice(0, 6);
    if (free.length < 3) throw new Error('the fake vCenter has no VMs left to add');
    const os = ['Ubuntu Linux (64-bit)', 'Microsoft Windows Server 2016 (64-bit)', 'Red Hat Enterprise Linux 9 (64-bit)', 'FreeBSD 13 (64-bit)', '', 'Debian GNU/Linux 12 (64-bit)'];
    const csv = 'name,ref,os,power,cpus,memory_mb,provisioned_mb,flags,wave,group,order,destination,owner,note\n' +
      free.map((v, i) => [v.name, v.ref, os[i], 'on', 2, 4096, 40960, i === 1 ? 'rdm' : '', i < 4 ? 'w-contract-list' : '', 'g1', i + 1, i < 4 ? anyDest : '', 'A. Person', 'from the contract run'].join(',')).join('\n') +
      '\nnot-there-01,,Debian GNU/Linux 12 (64-bit),on,2,4096,40960,,w-contract-list,,,' + anyDest + ',,\ntpl-contract,,Ubuntu Linux (64-bit),off,1,1024,10240,template,,,,,,\n';
    win.FileReader = function () { this.readAsArrayBuffer = function (f) { this.result = f.buf; this.onload(); }; };
    const inp = byKey(main(win), 'plan-file');
    if (!inp) throw new Error('no file field: ' + main(win).textContent.replace(/\s+/g, ' ').slice(0, 300));
    inp.files = [{ name: 'contract-list.csv', size: csv.length, buf: Buffer.from(csv) }]; inp.dispatchEvent(mkEvent('change'));
    await settle(win, R, 2500);
    if (!/list=/.test(win.location.hash) || !main(win).querySelector('[data-plan-assess]')) throw new Error('the list was not read: ' + alertsOf(win).join(' | ') + ' ' + win.location.hash);
  });
  await step(win, 'Add: from a list, matched, previewed and applied', async () => {
    const sel = byKey(main(win), 'plan-conn'); if (!sel) throw new Error('no connection to choose');
    setVal(sel, vsphere); await settle(win, R, 2500);
    if (!main(win).querySelector('[data-plan-items]')) throw new Error('no preview: ' + alertsOf(win).join(' | '));
    const chip = main(win).querySelectorAll('[data-plan-chip]').filter((c) => c.getAttribute('data-plan-chip') === 'unmatched')[0];
    if (!chip) throw new Error('the row that is nowhere is not listed as unmatched');
    chip.click(); await settle(win, R, 1500);
    main(win).querySelectorAll('[data-plan-chip]').filter((c) => c.getAttribute('data-plan-chip') === 'all')[0].click(); await settle(win, R, 1500);
    const ap = byKey(main(win), 'plan-apply');
    if (!ap || ap.disabled) throw new Error('Apply is not offered: ' + main(win).textContent.replace(/\s+/g, ' ').slice(-600));
    ap.click(); await settle(win, R, 200);
    lastDialogButton(win).click(); await settle(win, R, 5000);
    if (!main(win).querySelector('[data-plan-batch]')) throw new Error('the list was not applied: ' + alertsOf(win).join(' | '));
    await visit(win, '#/add/list');
  });
  await step(win, 'Mapping rules', () => visit(win, '#/rules'));
  await step(win, 'Waves', () => visit(win, '#/waves'));
  await step(win, 'One wave', () => visit(win, '#/waves/w-contract', 2000));
  await step(win, 'Plan a wave', async () => {
    await visit(win, '#/waves/new');
    setVal(byKey(main(win), 'wv-f-name'), 'w-contract-2');
    setVal(byKey(main(win), 'wv-f-start'), later(30).slice(0, 16));
    setVal(byKey(main(win), 'wv-f-end'), later(36).slice(0, 16));
    byKey(main(win), 'wv-f-save').click(); await settle(win, R, 1500);
    if (!/w-contract-2/.test(win.location.hash)) throw new Error('the wave was not made: ' + alertsOf(win).join(' | '));
  });
  await step(win, 'Application groups', () => visit(win, '#/groups'));
  await step(win, 'One application group', async () => {
    await visit(win, '#/groups/g-contract', 2000);
    if (!main(win).querySelector('[data-member]')) throw new Error('the group\'s machines are not shown: ' + main(win).textContent.replace(/\s+/g, ' ').slice(0, 300));
  });
  await step(win, 'Destinations (with SCP)', () => visit(win, '#/destinations', 2000));
  await step(win, 'Settings: copying', () => visit(win, '#/settings'));
  await step(win, 'Settings: times and speed', async () => {
    const has = (of) => main(win).querySelectorAll('[data-times-of]').some((x) => x.getAttribute('data-times-of') === of);
    if (!has('all:') || !has('source:' + vsphere) || !has('wave:w-contract')) throw new Error('what is set is not shown: ' + main(win).querySelectorAll('[data-times-of]').map((x) => x.getAttribute('data-times-of')).join(' '));
    byKey(main(win), 'times-new').click(); await settle(win, R, 800);
    const dlg = win.document.body.querySelector('dialog');
    setVal(byKey(dlg, 'tm-for'), 'destination:' + anyDest); await settle(win, R, 800);
    setVal(byKey(dlg, 'tm'), 'limit'); setVal(byKey(dlg, 'tm-mbps'), '900'); await settle(win, R, 1500);
    lastDialogButton(win).click(); await settle(win, R, 1500);
    if (!has('destination:' + anyDest)) throw new Error('not set: ' + alertsOf(win).join(' | '));
  });
  await step(win, 'Settings: report', () => visit(win, '#/settings?g=report'));
  await step(win, 'Settings: sites (WAN)', () => visit(win, '#/settings?g=sites'));
  await step(win, 'Settings: security', () => visit(win, '#/settings?g=security'));
  await step(win, 'Settings: notifications and hooks', () => visit(win, '#/settings?g=tell'));
  await step(win, 'Settings: housekeeping', () => visit(win, '#/settings?g=house'));
  await step(win, 'Settings: the manager, network read', () => visit(win, '#/settings?g=manager'));
  await step(win, 'Archive', () => visit(win, '#/archive'));
  await step(win, 'Audit record', () => visit(win, '#/audit'));
  await step(win, 'Accounts', () => visit(win, '#/accounts'));

  // --- a named account.
  const op = bootReal(base, R, 'th');
  await step(op, 'sign-in (named account)', async () => {
    await settle(op, R, 2000);
    const nm = byKey(main(op), 'signin-name'); if (!nm) throw new Error('no name field on the sign-in page');
    setVal(nm, 'contract-op');
    setVal(byKey(main(op), 'signin-pw'), 'contract-run-password-1');
    byKey(main(op), 'signin-go').click(); await settle(op, R, 3000);
    if (!op.HC.app.signedIn) throw new Error('not signed in: ' + main(op).textContent.slice(0, 200));
  });
  await step(op, 'operator: Today', () => visit(op, '#/', 2500));
  await step(op, 'operator: All machines', () => visit(op, '#/machines?view=table'));
  await step(op, 'operator: Waves', () => visit(op, '#/waves'));
  await step(op, 'operator: one wave', () => visit(op, '#/waves/w-contract', 2000));
  await step(op, 'operator: application groups', () => visit(op, '#/groups'));
  await step(op, 'operator: Add', () => visit(op, '#/add/vmware?conn=' + encodeURIComponent(vsphere), 3000));
  await step(op, 'operator: Add from a list', () => visit(op, '#/add/list', 2000));
  // An operator adds machines too: its own install command, and somewhere to
  // send them (it had neither until 2026-12-22, and no run noticed).
  await step(op, 'operator: Add a Linux machine', async () => {
    await visit(op, '#/add/linux', 2500);
    // The command comes with the card of the machine's system.
    if (main(op).querySelector('pre')) throw new Error('a command is shown before the system is chosen');
    const card = main(op).querySelector('[data-systems="linux"]').querySelectorAll('input').filter((x) => x.value === 'now')[0];
    card.checked = true; card.dispatchEvent(mkEvent('change')); await op.timers.advance(50);
    const cmd = main(op).querySelector('pre');
    if (!cmd || !/HCIMIG_ENROLL=/.test(cmd.textContent)) throw new Error('no install command for an operator: ' + main(op).textContent.slice(0, 300));
    if (!op.HC.app.S || !op.HC.app.S.scoped) throw new Error('the operator does not start from the scoped shell');
  });
  return { R, lines, demoIds: ids };
}

// ------------------------------------------------------------ the demo's shapes
// Each GET the console made against the manager is asked of the demo (with
// the demo's own names and ids where the path has one) and the two answers
// are compared, key by key, type by type.
function shapeOf(v, pth, out) {
  const t = typeOf(v);
  out.set(pth || '(root)', (out.get(pth || '(root)') || new Set()).add(t));
  if (t === 'array') v.slice(0, 200).forEach((x) => shapeOf(x, pth + '[]', out));
  else if (t === 'object') Object.keys(v).forEach((k) => { if (dictLike(v)) shapeOf(v[k], pth + '.*', out); else shapeOf(v[k], pth + (pth ? '.' : '') + k, out); });
  return out;
}
// A map keyed by names or ids (cause texts, counts per destination).
function dictLike(o) { const ks = Object.keys(o); return ks.length > 12 || ks.some((k) => /[^a-z0-9_]/.test(k)); }
async function demoCheck(samples, problems, known) {
  const win = makeWindow('https://manager.test:8443/?demo=1&scale=300#/');
  const ctx = vm.createContext(win);
  ORDER.forEach((f) => vm.runInContext(SRC[f], ctx, { filename: f }));
  await win.timers.advance(2500);
  const A = win.HC.app, w = A.demo.world;
  const jid = Object.keys(w.jobs).sort()[0];
  const conn = (A.S.connections.filter((c) => c.kind === 'vsphere' && c.unlocked)[0] || {}).name;
  const scpConn = (A.S.connections.filter((c) => c.kind === 'scp')[0] || {}).name;
  // A list of the demo's own, for the calls that name one.
  let demoList = '';
  {
    let got;
    A.demo.api('/api/plans?name=contract-list.csv', { method: 'POST' }).then((x) => { got = x; }, () => { got = null; });
    for (let i = 0; i < 40 && got === undefined; i++) await win.timers.advance(100);
    demoList = (got && got.id) || '';
  }
  const sub = (route, url) => {
    const p = url.replace(/^\/api\/jobs\/(?!batch)[^/?]+/, '/api/jobs/' + jid)
      .replace(/^\/api\/connections\/[^/?]+(?=\/scp)/, '/api/connections/' + encodeURIComponent(scpConn || ''))
      .replace(/^\/api\/connections\/[^/?]+(?!\/scp)(?=\/|$|\?)/, '/api/connections/' + encodeURIComponent(conn || ''))
      .replace(/^\/api\/waves\/[^/?]+/, '/api/waves/w-pilot')
      .replace(/^\/api\/app-groups\/[^/?]+/, '/api/app-groups/erp-shop')
      .replace(/^\/api\/plans\/[^/?]+/, '/api/plans/' + demoList);
    return /^\/api\/plans\//.test(p) ? p.replace(/([?&]connection=)[^&]*/, '$1' + encodeURIComponent(conn || '')) : p;
  };
  let compared = 0;
  for (const [route, s] of samples) {
    if (/\{id\}|batch|events|accounts\/\{|destinations\/\{|mappings\/\{|nodes/.test(route) && !/^GET \/api\/(jobs\/\{id\}|connections\/\{name\}\/(vms|tree)|waves\/\{name\}|app-groups\/\{name\})$/.test(route)) continue;
    let d;
    try {
      const pr = A.demo.api(sub(route, s.url), {});
      let got, err;
      pr.then((x) => { got = x; }, (e) => { err = e; });
      for (let i = 0; i < 40 && got === undefined && !err; i++) await win.timers.advance(100);
      if (err) { if (err.status === 404 && /page not found/.test(err.message)) problems.push('demo: ' + route + ' is not answered by the demo (404)'); continue; }
      d = got;
    } catch (e) { continue; }
    if (d === undefined) continue;
    compared++;
    const real = shapeOf(s.json, '', new Map()), demo = shapeOf(JSON.parse(JSON.stringify(d)), '', new Map());
    for (const [k, ts] of demo) {
      const rt = real.get(k);
      const what = route + ' ' + k;
      if (!rt) {
        // The manager has the field and this run had no data for it: fine.
        // A field the manager does not have at all is the demo's invention.
        const leaf = k.split(/\.|\[\]/).filter((x) => x && x !== '*').pop();
        if (!leaf || known.has(leaf) || /\*/.test(k.split('.').pop())) continue;
        if (!listed(DEMO_OK, what)) problems.push('demo sends ' + what + ', the manager has no such field');
        continue;
      }
      const a = [...ts].filter((x) => x !== 'null'), b = [...rt].filter((x) => x !== 'null');
      if (a.length && b.length && !a.some((x) => b.indexOf(x) >= 0) && !listed(DEMO_OK, what + ' :type')) problems.push('demo: ' + what + ' is ' + a.join('|') + ', the manager sends ' + b.join('|'));
    }
  }
  return compared;
}

// goFields: every field name the manager can send: json tags and the keys
// of maps it writes, in the Go sources it serves from.
function goFields() {
  const out = new Set();
  const walkDir = (d) => fs.readdirSync(d, { withFileTypes: true }).forEach((e) => {
    const p = path.join(d, e.name);
    if (e.isDirectory()) { if (!/^(web|webtest|testdata)$/.test(e.name)) walkDir(p); return; }
    if (!/\.go$/.test(e.name) || /_test\.go$/.test(e.name)) return;
    const s = fs.readFileSync(p, 'utf8');
    let m;
    const tag = /json:"([A-Za-z0-9_]+)/g; while ((m = tag.exec(s))) out.add(m[1]);
    const key = /"([a-z][a-z0-9_]*)":/g; while ((m = key.exec(s))) out.add(m[1]);
    const idx = /\["([a-z][a-z0-9_]*)"\]/g; while ((m = idx.exec(s))) out.add(m[1]);
  });
  walkDir(path.join(ROOT, 'internal'));
  return out;
}

// ------------------------------------------------------------ main
let CURRENT = null; // the recorder of the run under way
process.on('uncaughtException', (e) => { if (CURRENT) CURRENT.scriptErrors.push(CURRENT.page + ': ' + String(e && e.stack || e).split('\n').slice(0, 3).join(' / ')); else { console.error(e); process.exit(2); } });
process.on('unhandledRejection', (e) => { if (CURRENT) CURRENT.scriptErrors.push(CURRENT.page + ': unhandled rejection ' + String(e && e.stack || e).split('\n').slice(0, 3).join(' / ')); });
// The walk-through (walk.js) uses the same server and fake page.
module.exports = { setCurrent: (r) => { CURRENT = r; }, build, startServer, raw, bootReal, settle, makeRecorder, byKey, setVal, lastDialogButton, alertsOf, ROOT };
if (require.main === module) (async () => {
  build();
  const problems = [], table = [];
  let samples = new Map();
  const allMissing = new Map(), allPresent = new Map();
  const runs = SIZES.map((n) => ({ n, lists: false })).concat(BIG.map((n) => ({ n, lists: true })));
  for (const run of runs) {
    process.stderr.write('contract run at ' + run.n + ' machines' + (run.lists ? ' (list pages)' : '') + ' …\n');
    const t0 = Date.now();
    const srv = await startServer(run.n);
    process.stderr.write('  server ready in ' + Math.round((Date.now() - t0) / 1000) + ' s\n');
    let res;
    try { res = await walk(run.n, srv.url, srv.token, run); } finally { srv.stop(); }
    const { R, lines } = res;
    lines.forEach((l) => table.push(l));
    R.errors.forEach((e) => problems.push('call ' + e.route + ' answered ' + e.status + ' on "' + e.page + '": ' + e.msg + (e.body ? ' (sent ' + e.body + ')' : '')));
    R.scriptErrors.forEach((e) => problems.push('script error on ' + e));
    R.budget.forEach((e) => problems.push(e));
    for (const [k, pages] of R.missing) { if (!allMissing.has(k)) allMissing.set(k, new Set()); pages.forEach((p) => allMissing.get(k).add(p)); }
    for (const [k, set] of R.present) { const s = allPresent.get(k) || new Set(); set.forEach((x) => s.add(x)); allPresent.set(k, s); }
    if (!run.lists && run.n === SIZES[SIZES.length - 1]) samples = R.samples;
    if (!run.lists && !samples.size) samples = R.samples;
  }
  // A key read but missing is fine when the manager sent it in another
  // answer of that call (left out when empty), or when the manager has the
  // field (a json tag or a key it writes) and the run had no data for it.
  // A key the manager never has is a mismatch.
  const known = goFields();
  const notExercised = [];
  for (const [k, pages] of allMissing) {
    const [route, field] = k.split(' → ');
    const norm = field.replace(/^\./, '');
    if ((allPresent.get(route) || new Set()).has(norm)) continue;
    if (listed(OPTIONAL, k)) continue;
    const leaf = norm.split(/\.|\[\]/).filter(Boolean).pop();
    // The same key one level down in this answer (wave.name where the
    // console reads name): a different shape, not a field left out.
    const present = [...(allPresent.get(route) || new Set())];
    const parent = norm.split('.').slice(0, -1).join('.');
    const deeper = present.filter((x) => x !== norm && x.indexOf('[]') < 0 && x.split('.').pop() === leaf && x.split('.').slice(0, -2).join('.') === parent && x.split('.').length === norm.split('.').length + 1)[0];
    if (deeper) { problems.push('console reads ' + field + ' of ' + route + ', the manager sends it as ' + deeper + ' (' + [...pages].slice(0, 3).join(', ') + ')'); continue; }
    if (known.has(leaf)) { notExercised.push(field + ' of ' + route); continue; }
    problems.push('console reads ' + field + ' of ' + route + ', the manager does not send it (' + [...pages].slice(0, 3).join(', ') + ')');
  }
  const compared = await demoCheck(samples, problems, known);

  const pad = (s, n) => (String(s) + ' '.repeat(n)).slice(0, n);
  console.log(pad('machines', 9) + pad('page', 50) + pad('time', 9) + pad('calls', 7) + pad('bytes', 11) + 'problems');
  table.forEach((l) => console.log(pad(l.n, 9) + pad(l.page, 50) + pad(l.ms + ' ms', 9) + pad(l.calls, 7) + pad(l.bytes, 11) + (l.errors + l.script ? l.errors + ' calls, ' + l.script + ' script' : '') + (VERBOSE && l.alerts.length ? '  alerts: ' + l.alerts.join(' | ') : '')));
  console.log('demo answers compared with the manager\'s: ' + compared + ' calls');
  if (VERBOSE) notExercised.forEach((x) => console.log('not exercised (the manager has the field, this run had no data for it): ' + x));
  OPTIONAL.filter((o) => !o.used).forEach((o) => console.log('note: contract-optional.txt line no longer needed: ' + o.line));
  const all = [...new Set(problems)];
  const open = all.filter((p) => listed(OPEN, p));
  const uniq = all.filter((p) => open.indexOf(p) < 0);
  if (open.length) { console.log('\n' + open.length + ' open on the manager\'s side (contract-open.txt):'); open.forEach((p) => console.log('  OPEN ' + p)); }
  OPEN.filter((o) => !o.used).forEach((o) => console.log('note: contract-open.txt line no longer seen (fixed?): ' + o.line));
  if (uniq.length) {
    console.log('\n' + uniq.length + ' mismatches:');
    uniq.forEach((p) => console.log('  - ' + p));
    process.exit(1);
  }
  console.log('\nno mismatch');
})().catch((e) => { console.error(e && e.stack || e); process.exit(2); });
