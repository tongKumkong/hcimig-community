/* hcimig console: the demo's times and speed, as the manager has them
   (times.go, timesfor.go, copyhours.go, timesahead.go), by the clock of this
   browser. Every name and address here is invented. */
(function (root) {
  'use strict';
  var HC = root.HC, W = HC.demo.World.prototype;
  function fail(msg, status) { var e = new Error(msg); e.status = status || 400; return e; }
  function iso(t) { return new Date(t).toISOString(); }
  function two(n) { return (n < 10 ? '0' : '') + n; }
  function round(n) { return Math.round(n * 10) / 10; }
  var DAYS = ['sun', 'mon', 'tue', 'wed', 'thu', 'fri', 'sat'], WEEK = DAYS.slice(1).concat('sun'), DAY = 1440, DAY_MS = 86400000;
  var WAITS = 'a time for its copies';
  // A copy of the demo takes minutes whatever its size: this is what one without a limit is said
  // to send (Mbit/s). FAR: the place from which the demo's machines at another site report.
  var FREE = 400, FAR = '198.51.100.0';
  function zone() { return new Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC'; }

  // ---------------------------------------------------- one setting
  function minute(s) {
    var m = /^(\d{1,2}):([0-5]\d)$/.exec(String(s || '').trim());
    if (!m || +m[1] > 23 && m[0] !== '24:00') throw fail('"' + (s || '') + '" is no time of the day: give it as 22:00');
    return +m[1] * 60 + +m[2];
  }
  function clock(n) { return two(Math.floor(n / 60)) + ':' + two(n % 60); }
  function long(r) { return (minute(r.to) - minute(r.from) + DAY) % DAY || DAY; }
  function on(r, day) { return !(r.days || []).length || r.days.indexOf(day) >= 0; }
  function speed(what, mbps) {
    what = what || 'auto';
    if (['auto', 'full', 'limit', 'none'].indexOf(what) < 0) throw fail('"' + what + '": auto, full, limit or none');
    if (what !== 'limit') return { do: what };
    if (!(mbps >= 1 && mbps <= 100000 && Math.floor(mbps) === mbps)) throw fail('"limit" needs mbps, the Mbit/s: a whole number from 1 to 100000');
    return { do: what, mbps: mbps };
  }
  function check(v) {
    if (!v) return null;
    var rest = speed(v.rest, v.mbps), left = rest.do !== 'none', of = {};
    var out = Object.assign({ rest: rest.do }, rest.mbps ? { mbps: rest.mbps } : {}, { set: iso(Date.now()) });
    var rows = (v.rows || []).map(function (r, i) {
      try {
        var s = speed(r.do, r.mbps), days = WEEK.filter(function (d) { return (r.days || []).indexOf(d) >= 0; });
        left = left || s.do !== 'none';
        return Object.assign(days.length % 7 ? { days: days } : {}, { from: clock(minute(r.from) % DAY), to: clock(minute(r.to)) }, s);
      } catch (e) { throw fail('row ' + (i + 1) + ': ' + e.message); }
    });
    if (!left) throw fail('this leaves no time for copies. To keep copies back until you want them, pause the machines');
    if (!rows.length) return out;
    rows.forEach(function (r, i) {
      DAYS.forEach(function (d, n) {
        for (var k = 0, a = minute(r.from), m = long(r); on(r, d) && k < m; k++) {
          var at = (n * DAY + a + k) % (7 * DAY);
          if (of[at]) throw fail('rows ' + of[at] + ' and ' + (i + 1) + ' both say something for ' + DAYS[Math.floor(at / DAY)] + ' ' + clock(at % DAY) + ': end one of them where the other begins');
          of[at] = i + 1;
        }
      });
    });
    return Object.assign(out, { rows: rows, zone: v.zone || zone() });
  }
  // at: what v says at t, since when and until when ({do, mbps, from, until}; no until: always).
  function at(v, t) {
    if (!(v.rows || []).length) return { do: v.rest, mbps: v.mbps };
    var L = v.line;
    if (!L || t < L.at - DAY_MS || t > L.at + 7 * DAY_MS) {
      L = { at: t, list: line(v, t) };
      Object.defineProperty(v, 'line', { value: L, configurable: true }); // hidden: no answer has it
    }
    return L.list.filter(function (s) { return !s.until || t < s.until; })[0];
  }
  function line(v, t) {
    var rows = [], out = [], upTo = 0, d0 = new Date(t);
    var add = function (s) {
      var l = out[out.length - 1];
      if (l && l.do === s.do && l.mbps === s.mbps) l.until = s.until; else out.push(s);
    };
    for (var n = -9; n <= 16; n++) v.rows.forEach(function (r) {
      var day = new Date(d0.getFullYear(), d0.getMonth(), d0.getDate() + n), a = minute(r.from), when = function (m) { return new Date(day.getFullYear(), day.getMonth(), day.getDate(), 0, m).getTime(); };
      if (on(r, DAYS[day.getDay()])) rows.push({ do: r.do, mbps: r.mbps, from: when(a), until: when(a + long(r)) });
    });
    rows.sort(function (a, b) { return a.from - b.from; }).forEach(function (r) {
      if (r.from > upTo) add({ do: v.rest, mbps: v.mbps, from: upTo, until: upTo = r.from });
      if (r.until > upTo) add({ do: r.do, mbps: r.mbps, from: upTo, until: upTo = r.until });
    });
    add({ do: v.rest, mbps: v.mbps, from: upTo });
    return out;
  }

  // ----------------------------------------------- all for one copy
  W.timesOf = function (j) {
    var n = this.nodes[j.source_node], conn = this.conns[this.originOf(n, this.conns).connection], out = [];
    var add = function (kind, name, v) { if (v) out.push({ for: kind, name: name, times: v }); };
    add('machine', '', j.times);
    add('wave', j.wave, ((this.waves || {})[j.wave] || {}).times);
    if (conn) add('source', conn.name, conn.times);
    else if (n && n.far) add('site', FAR, (this.options.site_times || {})[FAR]);
    add('destination', j.destination, (this.dests[j.destination] || {}).times);
    add('all', '', this.options.times);
    return out;
  };
  function named(b) { return b.name ? { for: b.for, name: b.name } : { for: b.for }; }
  function whose(b) { return { machine: 'this machine', wave: 'wave ' + b.name, site: 'the machines at ' + b.name, destination: 'destination ' + b.name, all: 'all copies' }[b.for] || b.name; }
  function whoSays(by) { var s = by.map(whose); return s.length > 1 ? s.slice(0, -1).join(', ') + ' and ' + s[s.length - 1] : s[0]; }
  function sayAt(by, t) {
    var c = { none: [], from: 0, totals: [], next: 0 };
    by.forEach(function (b) {
      var s = at(b.times, t);
      if (s.until && !(c.next && c.next <= s.until)) c.next = s.until;
      if (s.do === 'none') { c.none.push(b); c.from = Math.max(c.from, s.from || 0, Date.parse(b.times.set)); }
      else if (s.do !== 'limit') c.said = c.said || { do: s.do, by: b };
      else if (b.for !== 'machine' && b.for !== 'wave') c.totals.push({ do: 'limit', mbps: s.mbps, by: b });
      else if (!c.own || s.mbps < c.own.mbps) c.own = { do: 'limit', mbps: s.mbps, by: b };
    });
    return c;
  }
  // noCopies: whether the copy of j waits at t: {from, until (0: there is no such time), by, ahead (before
  // until: from then on its planned cutover needs this copy)}, or null.
  W.noCopies = function (j, t) {
    var by = this.timesOf(j), plan = Date.parse(j.cutover_plan || j.group_plan || ''), start = !j.passes.length && Date.parse(j.first_copy_at || '') || 0;
    if (plan <= start) start = 0; // only its start time gives way to it
    var c = by.length ? sayAt(by, t) : { none: [], from: 0 };
    if (!c.none.length && !(t < start) || j.then_cutover) return null;
    var keeps = [], n = { from: c.from, until: 0 }, now = Math.max(t, start);
    for (var last = (t = Math.max(t, start)) + 21 * DAY_MS, next; t < last; t = next) {
      next = t;
      by.forEach(function (b) { var s = at(b.times, t); if (s.do === 'none') { if (keeps.indexOf(b) < 0) keeps.push(b); next = Math.max(next, s.until || last); } });
      if (next === t) { n.until = t; break; }
    }
    n.by = by.filter(function (b) { return keeps.indexOf(b) >= 0; });
    // The last copy before a planned cutover: half as much again as the one before it took, and a quarter
    // of an hour, before that time. Not where that one is no hour old then.
    var ok = j.passes.filter(function (p) { return p.ok && !p.final; }).pop(), took = ok ? ok.seconds || 60 : 600;
    var ahead = Math.floor((plan - 900000 - took * 1500) / 300000) * 300000;
    if (!plan || ok && plan - Date.parse(ok.start) <= 3600000 || n.until && ahead >= n.until) return n;
    if (ahead > now) return Object.assign(n, { ahead: ahead });
    return start ? { from: n.from, until: start, by: [] } : null;
  };
  W.waitTimes = function (j, n, now) {
    var lp = j.passes[j.passes.length - 1], ends = n.ahead || n.until;
    var clock = function (t) { var day = iso(t); return t - now < 20 * 3600000 ? day.slice(11, 16) + ' UTC' : day.slice(0, 16).replace('T', ' ') + ' UTC'; };
    ['queued_behind', 'queue_pos', 'queue_len', 'queue_until'].forEach(function (k) { delete j[k]; });
    j.queued_at = j.queued_at || iso(now); j.queue_for = WAITS;
    if (ends) j.queue_until = iso(ends);
    var said = 'waits: ' + (!n.until ? 'no time is left for copies of this machine: Times and speed of ' + whoSays(n.by) + ' leave it none together. Change one of them' : n.by.length ? 'no copies until ' + clock(n.until) + ' (Times and speed of ' + whoSays(n.by) + ')' : 'its first copy is to start at ' + clock(n.until)) +
      (!ends ? '' : (lp && lp.paused ? '; this copy goes on by itself ' : '; this copy starts by itself ') + (n.ahead ? 'at ' + clock(ends) + ', in time for its planned cutover' : 'then') + (lp && lp.paused ? ', and what it copied is kept' : ''));
    if (j.detail !== said) { j.detail = said; this.jobLog(j, now, 'this copy ' + said); }
  };
  W.timesTick = function (now) {
    var self = this;
    Object.keys(this.jobs).forEach(function (k) {
      var j = self.jobs[k], p = j.passes[j.passes.length - 1], waits = j.queue_for === WAITS;
      if (!waits && !j.queued_at && j.state !== 'syncing') return;
      var n = self.noCopies(j, now);
      if (waits && !n) {
        if (self.away(j)) self.waitsBack(j, self.away(j)); else self.startPass(j, false);
      } else if (n && j.state === 'syncing' && Date.parse(p.start) < n.from) {
        p.paused = p.stopped = true; p.error = 'paused by the manager'; p.seconds = (now - Date.parse(p.start)) / 1000;
        j.state = j.passes.some(function (x) { return x.ok && !x.final; }) ? 'synced' : 'ready';
        delete j.progress; delete j.left_s;
        self.waitTimes(j, n, now);
      } else if (n && j.queued_at) { // the time may have been changed, and a turn in the line waits as well
        var was = j.detail;
        self.waitTimes(j, n, now);
        if (j.detail === was) return;
      } else return;
      self.changed();
    });
  };
  // sharing: so many copies run that b holds for.
  W.sharing = function (b) {
    var self = this;
    return Object.keys(this.jobs).filter(function (k) {
      return self.jobs[k].state === 'syncing' && self.timesOf(self.jobs[k]).some(function (x) { return x.for === b.for && x.name === b.name; });
    }).length;
  };
  // speedNow: speed_now of a machine.
  W.speedNow = function (j) {
    var by = j.state === 'done' || j.state === 'cutover' ? [] : this.timesOf(j), now = Date.now(), runs = j.state === 'syncing', self = this;
    if (!by.length) return undefined;
    var n = runs ? null : this.noCopies(j, now);
    if (n && n.by.length) return Object.assign({ do: 'none' }, named(n.by[0]), n.by.length > 1 ? { by: n.by.map(named) } : {}, n.until ? { until: iso(n.until) } : {}, n.ahead ? { ahead: iso(n.ahead) } : {});
    var c = sayAt(by, now), v = c.own || c.said;
    c.totals.forEach(function (x) {
      x.with = runs ? self.sharing(x.by) : 0;
      if (!v || v.do !== 'limit' || x.mbps / (x.with || 1) < v.mbps / (v.with || 1)) v = x;
    });
    if (!v) return undefined;
    var out = Object.assign({ do: v.do }, v.mbps ? { mbps: v.mbps } : {}, named(v.by)), till = at(v.by.times, now).until;
    if (till) out.until = iso(till);
    if (v.with) { out.with = v.with; out.part_mbps = round(v.mbps / v.with); }
    return out;
  };
  // most: the bytes that the limits of the moment let a copy send in a second.
  W.most = function (j) {
    var v = this.speedNow(j);
    return v && v.do === 'limit' ? v.mbps / (v.with || 1) * 125000 : Infinity;
  };

  // ------------------------------------------------------ the calls
  // giveTimes: what a machine or a wave is told (o), in the new words or the older ones: a limit, or a
  // priority, is what holds in the time that no row names.
  W.giveTimes = function (to, o) {
    var is = to.times, none = { rest: 'auto' };
    if ('times' in o) to.times = check(o.times);
    else if ('limit_mbps' in o || 'copy_priority' in o) {
      var rest = o.limit_mbps ? { rest: 'limit', mbps: o.limit_mbps } : o.copy_priority === 'normal' ? { rest: 'full' } : none;
      to.times = check(is && is.rows ? { rest: rest.rest, mbps: rest.mbps, rows: is.rows, zone: is.zone } : rest === none ? null : rest);
    }
    if (!to.times) delete to.times;
    to.limit_mbps = to.times && to.times.rest === 'limit' ? to.times.mbps : 0;
  };
  W.setTimes = function (b) {
    var v = check(b.times), of = { source: this.conns, destination: this.dests, wave: this.waves || {} }[b.for], name = b.name || '';
    if (b.for === 'all') { if (v) this.options.times = v; else delete this.options.times; }
    else if (b.for === 'site') { this.options.site_times = Object.assign({}, this.options.site_times); if (v) this.options.site_times[name] = v; else delete this.options.site_times[name]; }
    else if (!of) throw fail('for: all, source, site, destination or wave (a machine has its own in its settings)');
    else if (!of[name]) throw fail('there is no ' + (b.for === 'source' ? 'connection' : b.for) + ' named "' + name + '"', 404);
    else this.giveTimes(of[name], { times: v });
    this.timesTick(Date.now());
    this.changed();
  };
  W.timesNow = function () {
    var self = this, now = Date.now(), list = [], jobs = Object.keys(this.jobs).map(function (k) { return self.jobs[k]; });
    var add = function (kind, name, v) {
      if (!v) return;
      var s = at(v, now), n = self.sharing({ for: kind, name: name });
      list.push(Object.assign({ for: kind }, name ? { name: name } : {}, { times: v, now: s.do }, s.mbps ? { now_mbps: s.mbps } : {}, s.until ? { until: iso(s.until) } : {}, { copies: n, uses_mbps: round(s.do === 'limit' && kind !== 'wave' ? Math.min(s.mbps, n * FREE) : n * Math.min(FREE, s.mbps || FREE)) }));
    };
    var each = function (kind, of) { Object.keys(of || {}).sort().forEach(function (k) { add(kind, k, kind === 'site' ? of[k] : of[k].times); }); };
    add('all', '', this.options.times);
    each('source', this.conns); each('site', this.options.site_times); each('destination', this.dests); each('wave', this.waves);
    var vc = Object.keys(this.conns).filter(function (k) { return self.conns[k].kind === 'vsphere'; })[0], says = function (v) { return !!v && (v.rest === 'none' || (v.rows || []).some(function (r) { return r.do === 'none'; })); };
    var far = Object.keys(this.nodes).filter(function (k) { return self.nodes[k].far; }).length;
    return { times: list, machines: jobs.filter(function (j) { return j.times && j.state !== 'done'; }).length, places: far ? [{ name: FAR, machines: far }] : [], zone: zone(),
      seen: vc && !says(this.options.times) && !says(this.conns[vc].times) ? [{ connection: vc, machines: 3, days: 2, from: '22:00', to: '02:30' }] : [] };
  };

  // ------------------------------------------------ what is to come
  function goesThrough(by, t, mbit, rate) {
    for (var last = t + 366 * DAY_MS, out = []; t < last;) {
      var c = sayAt(by, t), l = out[out.length - 1];
      if (!c.none.length) {
        var r = rate(c), end = r > 0 ? t + mbit / r * 1000 : 0, over = c.next && end > c.next;
        if (!end) return null;
        if (over) { end = c.next; mbit -= r * (end - t) / 1000; }
        if (l && l.until === t) l.until = end; else out.push({ from: t, until: end });
        if (!over) return out;
      }
      if (!c.next) return null;
      t = c.next;
    }
    return null;
  }
  // firstCopy: first_copy of an answer. far: how fast copies from there were (bytes/s; 0: not known);
  // undefined: it is near. share: so many copies divide a limit.
  function firstCopy(by, start, bytes, far, share) {
    var now = Date.now(), t = Math.max(now, start), out = { bytes: bytes }, any = goesThrough(by, t, 0, function () { return 1; });
    if (!any) return Object.assign(out, { never: true });
    if (any[0].from > now) out.start_at = iso(any[0].from);
    var night = function (s) { var h = new Date((s.from + s.until) / 2).getHours(); return s.until - s.from <= 16 * 3600000 && (h >= 20 || h < 6); };
    (far === 0 ? [0, 20, 100] : [(far || 0) * 8 / 1e6]).some(function (free) {
      var least = 1e9, most = 0, limited = true;
      var spans = goesThrough(by, t, bytes * 8 / 1e6, function (c) {
        var is = [c.own].concat(c.totals).filter(Boolean).map(function (x) { return x === c.own ? x.mbps : x.mbps / share(x.by); }).sort(function (a, b) { return a - b; })[0] || 0, r = is * 0.95;
        if (!is || free && r >= free) { is = r = free; limited = false; }
        least = Math.min(least, is); most = Math.max(most, is);
        return r;
      });
      if (!spans) return false;
      (out.at = out.at || []).push(Object.assign({ mbps: round(most) }, least < most ? { least_mbps: round(least) } : {}, { at: iso(spans[spans.length - 1].until), spells: spans.length }, spans.length > 1 && spans.every(night) ? { nights: true } : {}));
      out.by = limited ? 'limit' : far ? 'seen' : 'usual';
      return limited;
    });
    return out;
  }
  W.timesAsk = function (b) {
    var self = this, v = check(b.times), out = { first_copy: null, holds: [] };
    var most = function (n, want, empty) {
      return ((n && n.machine && n.machine.disks) || []).reduce(function (a, d) { return a + (want && want.length && want.indexOf(d.name) < 0 || (empty || []).indexOf(d.name) >= 0 ? 0 : d.size - (d.free || 0)); }, 0);
    };
    if (b.for) {
      var bytes = 0, of = [{ for: b.for, name: b.name || '', times: v }].concat(b.for === 'all' ? [] : { for: 'all', name: '', times: this.options.times }).filter(function (x) { return x.times; });
      Object.keys(this.jobs).forEach(function (k) {
        var j = self.jobs[k], n = self.nodes[j.source_node];
        if (j.state === 'done' || j.passes.some(function (p) { return p.ok; })) return;
        if (b.for !== 'all' && b.name !== (b.for === 'wave' ? j.wave : b.for === 'destination' ? j.destination : b.for === 'site' ? n && n.far && FAR : self.originOf(n, self.conns).connection)) return;
        out.machines = (out.machines || 0) + 1;
        bytes += j.progress ? j.progress.total_size - j.progress.total_done : most(n, j.disks, j.empty_disks);
      });
      if (out.machines && of.length) out.first_copy = firstCopy(of, 0, bytes, undefined, function () { return 1; });
      return out;
    }
    var is = b.job && this.jobs[b.job], node = this.nodes[is ? is.source_node : b.node];
    if (!node) throw fail('no such machine', 404);
    var j = Object.assign({ source_node: node.id, destination: b.destination || (b.target || {}).destination, wave: b.wave }, is, { times: null }), by = this.timesOf(j);
    out.holds = by.map(function (x) { var s = at(x.times, Date.now()); return Object.assign(named(x), { times: x.times, now: s.do }, s.mbps ? { now_mbps: s.mbps } : {}, s.until ? { until: iso(s.until) } : {}); });
    if (is && is.passes.some(function (p) { return p.ok; })) return out;
    if (v) by.unshift({ for: 'machine', name: '', times: v });
    var all = most(node, b.disks || is && is.disks, b.empty_disks || is && is.empty_disks), p = is && is.progress, runs = is && is.state === 'syncing' ? 1 : 0;
    if (by.length || node.far || b.first_copy_at) out.first_copy = Object.assign(firstCopy(by, Date.parse(b.first_copy_at || '') || 0, p ? p.total_size - p.total_done : all, node.far ? node.far.rate || 0 : undefined, function (x) { return self.sharing(x) + 1 - runs; }), { bytes: all });
    return out;
  };
})(typeof window !== 'undefined' ? window : globalThis);
