/* hcimig console: times and speed (docs/operations.md, 8.6). How fast copies
   go, and when, is one setting for everything, a source, a site, a
   destination, a wave or a machine. Here is what says one in words, the
   control that sets it on every page, the dialog around it, its part of
   Settings, and the start time of a first copy. Nobody has to set anything:
   copies then go automatically. */
(function (root) {
  'use strict';
  var HC = root.HC, U = HC.ui, C = HC.core, el = U.el, button = U.button, icon = U.icon;
  var t = function (k, v) { return HC.t(k, v); }, tn = function (k, n, v) { return HC.tn(k, n, v); };
  function clear(n) { while (n.firstChild) n.removeChild(n.firstChild); return n; }
  var DAYS = ['mon', 'tue', 'wed', 'thu', 'fri', 'sat', 'sun'], OFFICE = DAYS.slice(0, 5);
  // What one choice fills in; its rows are then changed like any others.
  var PRESETS = {
    office: { rest: 'auto', rows: [{ days: OFFICE, from: '08:00', to: '18:00', do: 'limit', mbps: 50 }] },
    night: { rest: 'none', rows: [{ from: '20:00', to: '06:00', do: 'auto' }] },
    weekend: { rest: 'none', rows: [{ days: ['sat', 'sun'], from: '00:00', to: '00:00', do: 'auto' }] },
    rows: { rest: 'auto', rows: [{ days: OFFICE, from: '08:00', to: '18:00', do: 'none' }] }
  };

  // ------------------------------------------------------------- words
  // dayName: how: long, short or chip (as short as it goes; one letter is not enough in English).
  function dayName(d, how) {
    var th = HC.lang() === 'th', monday = Date.UTC(2024, 0, 1 + DAYS.indexOf(d));
    var s = new Date(monday).toLocaleDateString(th ? 'th-TH' : 'en-GB', { weekday: how === 'long' ? 'long' : how === 'chip' && th ? 'narrow' : 'short', timeZone: 'UTC' });
    return how === 'chip' && !th ? s.slice(0, 2) : s;
  }
  function daysText(days) {
    var on = DAYS.filter(function (d) { return (days || []).indexOf(d) >= 0; }), n = on.length;
    if (!n || n === 7) return '';
    if (n > 2 && DAYS.indexOf(on[n - 1]) - DAYS.indexOf(on[0]) === n - 1) return dayName(on[0]) + '–' + dayName(on[n - 1]);
    return on.map(function (d) { return dayName(d); }).join(', ');
  }
  function rowText(r) {
    var days = daysText(r.days), all = r.from === r.to || r.from === '00:00' && r.to === '24:00';
    return [days || (all ? t('tm.everyDay') : ''), all ? t('tm.allDay') : r.from + '–' + r.to, doText(r.do, r.mbps)].filter(Boolean).join(' ');
  }
  function doText(what, mbps) { return t('tm.w.' + (what || 'auto'), { n: mbps }); }
  function upper(s) { return s.charAt(0).toUpperCase() + s.slice(1); }
  // say: a setting in words; none is "Automatic". kind: for whom it is, where that is not said beside
  // it: a limit of a wave is for each of its copies, any other for all of them together.
  function say(v, kind) {
    v = v || {};
    var rows = v.rows || [], rest = doText(v.rest, v.mbps);
    var s = rows.map(rowText).concat(rows.length ? t('tm.w.rest', { what: rest }) : rest).join('; ');
    return upper(kind === 'wave' && says(v, 'limit') ? t('tm.each', { what: s }) : s);
  }
  // fromWords: what the manager wrote down of a setting (Times.Words in times.go) in the reader's words.
  // What cannot be read stays as it is.
  var SPEED = '(no copies|automatic|full speed|at most (\\d+) Mbit/s)', IN_DAYS = '[a-z]{3}(?:-[a-z]{3})?';
  function fromWords(s) {
    if (HC.lang() === 'en') return s;
    var x = new RegExp('^(?:(.+), the rest of the time )?' + SPEED + '(?: \\((.+)\\))?$').exec(s), v = { rows: [] }, read = 0, r;
    if (!x) return s;
    var set = function (o, to, word, n) { o[to] = n ? 'limit' : { 'no copies': 'none', 'full speed': 'full' }[word] || 'auto'; o.mbps = +n; return o; };
    var row = new RegExp('(?:every day|(' + IN_DAYS + '(?:, ' + IN_DAYS + ')*)) (\\d\\d:\\d\\d)-(\\d\\d:\\d\\d) ' + SPEED + '(?:, |$)', 'g');
    while (x[1] && (r = row.exec(x[1])) && r.index === read) {
      read = row.lastIndex;
      v.rows.push(set({ from: r[2], to: r[3], days: [].concat.apply([], (r[1] || '').split(', ').map(function (d) {
        var e = d.split('-'); return DAYS.slice(DAYS.indexOf(e[0]), DAYS.indexOf(e[e.length - 1]) + 1);
      })) }, 'do', r[4], r[5]));
    }
    return read < (x[1] || '').length ? s : say(set(v, 'rest', x[2], x[3])) + (x[4] ? ' (' + x[4] + ')' : '');
  }
  // who: for whom one is set, inside a sentence. whoNow: who says what holds now (speed_now).
  function who(kind, name) { return t('tm.who.' + kind, { name: name || '' }); }
  function whoNow(v) { return C.listWho((v.by || [v]).map(function (b) { return who(b.for, b.name); })); }
  // says: whether v has something like that, at any time.
  function says(v, what) { return !!v && (v.rest === what || (v.rows || []).some(function (r) { return r.do === what; })); }
  function till(v) { return v.until ? C.soon(v.until, Date.now()) : ''; }
  // ahead: when the last copy before a planned cutover starts or goes on before that.
  function ahead(v) { return v.ahead ? C.soon(v.ahead, Date.now()) : ''; }
  // whole: Mbit/s that were measured or reckoned, as fine as they are true.
  function whole(n) { return n >= 10 ? Math.round(n) : n; }
  // short: what holds the copy of a row back at the moment (speed_now), '' where nothing does.
  function short(v) {
    if (!v || v.later || !v.stands && v.do !== 'limit') return '';
    var at = ahead(v) || till(v);
    return t('tm.short.' + (v.stands ? 'stands' : 'limit') + (at ? 'Till' : ''), { n: v.mbps, time: at });
  }
  // nowLines: how fast the copy of a machine may go at the moment, for its page, where anybody has said
  // it. all: also what does not hold it back, and what one that does not run waits for.
  function nowLines(v, all) {
    if (!v || !all && (v.do === 'auto' || v.do === 'none' && !v.stands)) return [];
    var x = { n: v.mbps, time: till(v), at: ahead(v), who: whoNow(v) };
    if (v.later && !all) return [t('tm.now.later')]; // what is set does not hold for it: it stands among its settings
    return [t('tm.now.' + (v.stands ? 'stands' : v.do) + (v.until ? v.ahead ? 'Ahead' : 'Till' : ''), x),
      v.with > 1 && v.part_mbps ? tn('tm.now.with', v.with - 1, { n: v.with - 1, mbps: whole(v.part_mbps) }) : ''].filter(Boolean);
  }
  // forecast: what a first copy sends and when it is ready (first_copy of POST /api/times/ask), of
  // one machine or of n; '' where there is nothing to say. at: the start that a person asked for.
  function forecast(f, n, at) {
    if (!f) return '';
    if (f.never) return t('tm.fc.never');
    var a = (f.at || [])[0], b = (f.at || [])[1], ref = Date.now(), out = [];
    if (n && !a) return ''; // of many machines the size alone says nothing about the times
    var rate = function (x) {
      var s = x.least_mbps ? t('tm.fc.rates', { least: whole(x.least_mbps), n: whole(x.mbps) }) : t('setup.limitValue', { n: whole(x.mbps) });
      return f.by === 'seen' || f.by === 'limit' ? t('tm.fc.' + f.by, { rate: s }) : s;
    };
    if (f.bytes > 0) out.push(n ? tn('tm.fc.sizes', n, { n: n, size: C.size(f.bytes) }) : t('tm.fc.size', { size: C.size(f.bytes) }));
    if (f.start_at && !(at && Date.parse(at) === Date.parse(f.start_at))) out.push(t('tm.fc.start', { time: C.soon(f.start_at, ref) }));
    if (b) out.push(t('tm.fc.usual', { time: C.soon(a.at, ref), rate: rate(a), time2: C.soon(b.at, ref), rate2: rate(b) }));
    else if (a) out.push(t('tm.fc.' + (a.nights ? 'nights' : a.spells > 1 ? 'spells' : 'ready'), { time: C.soon(a.at, ref), rate: rate(a), n: a.spells }));
    return out.join(' ');
  }

  // ------------------------------------------------- what a form holds
  // A draft is a setting while a person changes it: {mode, mbps, rows, rest, restMbps, zone}. mode: ''
  // nothing is set; auto, full, limit; one of PRESETS, which goes by the clock; 'leave' (of many
  // machines: nothing is changed).
  function rowDraft(r) {
    var on = {};
    DAYS.forEach(function (d) { on[d] = !(r.days || []).length || r.days.indexOf(d) >= 0; });
    return { on: on, from: r.from, to: r.to === '24:00' ? '00:00' : r.to, what: r.do, mbps: r.mbps ? String(r.mbps) : '' };
  }
  function daysOf(r) { return DAYS.filter(function (d) { return r.on[d]; }); }
  function fill(D, v) { D.rows = (v.rows || []).map(rowDraft); D.rest = v.rest || 'auto'; D.restMbps = v.mbps ? String(v.mbps) : ''; }
  // presetOf: the one that these rows are, whatever its limit is.
  function presetOf(D) {
    return ['office', 'night', 'weekend'].filter(function (k) {
      var p = PRESETS[k], a = D.rows[0], b = rowDraft(p.rows[0]);
      return D.rows.length === 1 && D.rest === p.rest && a.from === b.from && a.to === b.to && a.what === b.what && daysOf(a).join() === daysOf(b).join();
    })[0] || 'rows';
  }
  function draft(v, leave) {
    var D = { mode: leave ? 'leave' : '', mbps: '', rows: [], rest: 'auto', restMbps: '', zone: (v && v.zone) || '' };
    if (v) fill(D, v);
    if (D.rows.length) D.mode = presetOf(D);
    else if (v) { D.mode = D.rest; D.mbps = D.restMbps; }
    return D;
  }
  // clash: what the manager would refuse of a setting that is complete: two rows for the same minute of
  // the week, or no time that is left; '' if there is nothing like that.
  function clash(v) {
    var of = {}, s = '', min = function (c) { return +c.slice(0, 2) * 60 + +c.slice(3); }, two = function (n) { return (n < 10 ? '0' : '') + n; };
    v.rows.forEach(function (r, i) {
      var a = min(r.from), long = (min(r.to) - a + 1440) % 1440 || 1440;
      (r.days || DAYS).forEach(function (d) {
        for (var k = 0, at; k < long && !s; k++) {
          at = (DAYS.indexOf(d) * 1440 + a + k) % 10080;
          if (of[at]) s = t('tm.e.overlap', { a: of[at], b: i + 1, day: dayName(DAYS[Math.floor(at / 1440)], 'long'), time: two(Math.floor(at % 1440 / 60)) + ':' + two(at % 60) });
          of[at] = i + 1;
        }
      });
    });
    return s || (v.rest === 'none' && v.rows.every(function (r) { return r.do === 'none'; }) ? t('tm.e.none') : '');
  }
  // value: what a draft stands for: {times} (null: nothing is set), or {err}: what is missing, or
  // (wrong) what does not go together.
  function value(D) {
    var err = '', clock = /^\d\d:\d\d$/, by = !!PRESETS[D.mode];
    var put = function (o, key, what, mbps) {
      o[key] = what;
      if (what === 'limit' && !(o.mbps = /^\s*\d{1,6}\s*$/.test(mbps) && +mbps <= 100000 ? +mbps : 0)) err = err || t('tm.e.mbps');
      return o;
    };
    if (!D.mode || D.mode === 'leave') return { times: null };
    var out = put({}, 'rest', by ? D.rest : D.mode, by ? D.restMbps : D.mbps);
    if (by) {
      out.rows = D.rows.map(function (r) {
        var days = daysOf(r), row = put({ from: r.from, to: r.to }, 'do', r.what, r.mbps);
        if (days.length < 7) row.days = days;
        if (!days.length || !clock.test(r.from) || !clock.test(r.to)) err = err || t('tm.e.time');
        return row;
      });
      if (D.zone) out.zone = D.zone; // of whoever set it: the times on the screen are those of that zone
      var no = err ? '' : clash(out);
      if (no) return { err: no, wrong: true };
    }
    return err ? { err: err } : { times: out };
  }

  // changed: whether a draft stands for something else than v.
  function changed(D, v) { return JSON.stringify(value(D).times) !== JSON.stringify(value(draft(v)).times); }

  HC.times = { say: say, fromWords: fromWords, who: who, whoNow: whoNow, says: says, short: short, nowLines: nowLines, forecast: forecast, draft: draft, value: value, changed: changed, make: function (K) {
    var A = K.A;
    function options() { return (A.S && A.S.options) || {}; }

    // ----------------------------------------------------- the control
    // control: the choice, its rows where it goes by the clock, and what comes of it. D: the draft, kept
    // by the form (a page is drawn anew while a person types). o: key; leave: "leave as it is" is the
    // first choice; one: it is for each copy (of a machine, of a wave), not for all of them together;
    // over: who else says something, where nothing is asked; ask: the body for POST /api/times/ask but
    // for the times (null: nothing is asked); told: called after a change, and when its answer is there.
    function control(D, o) {
      var under = el('div', { class: 'tm-under' }), hint = el('p', { class: 'field-hint', id: o.key + '-hint' });
      var err = el('p', { class: 'field-error', role: 'alert', 'data-times-error': '1' }), note = el('div', { class: 'tm-note small', role: 'status' });
      var sel = U.select(D, 'mode', [], { key: o.key, onChange: function (m) {
        if (PRESETS[m] && (m !== 'rows' || !D.rows.length)) { fill(D, PRESETS[m]); D.zone = ''; }
        draw(); changed();
      } });
      sel.setAttribute('aria-describedby', o.key + '-hint');
      var box = el('div', { class: 'tm' }, U.field(t('tm.title'), sel), hint, under, err, note);
      function changed() { D.refused = D.failed = ''; ask(); D.show(); }
      function holds() { return (D.answer && D.answer.holds.length ? D.answer.holds : o.over) || []; }
      // The choices. "Automatic" is what holds without a setting; only where somebody has set full
      // speed for this one too, it is a setting of its own.
      function choices(full) {
        var own = !!full || D.mode === 'auto';
        var list = [o.leave ? ['leave', t('fl.set.leave')] : null, full ? ['', t('tm.as', { who: who(full.for, full.name) })] : own ? null : ['', t('tm.auto')], own ? ['auto', t('tm.auto')] : null,
          ['full', t('tm.full')], ['limit', t('tm.limit')], { group: t('tm.byTime'), options: ['office', 'night', 'weekend', 'rows'].map(function (k) { return [k, t('tm.' + k)]; }) }].filter(Boolean);
        if (sel.__list !== JSON.stringify(list)) {
          sel.__list = JSON.stringify(list);
          var fresh = U.select(D, 'mode', list, {});
          clear(sel);
          while (fresh.firstChild) sel.appendChild(fresh.firstChild);
        }
        sel.value = D.mode;
        box.setAttribute('data-times', D.mode);
      }
      // What holds: a choice, and the Mbit/s beside it where it is a limit.
      function what(obj, key, mbps, k, label) {
        var n = U.input(obj, mbps, { inputmode: 'numeric', key: k + '-mbps', onInput: edited });
        n.setAttribute('aria-label', t('tm.mbps'));
        var unit = el('span', { class: 'tm-mbps', hidden: obj[key] !== 'limit' }, n, el('span', { class: 'small muted', 'aria-hidden': 'true' }, 'Mbit/s'));
        var s = U.select(obj, key, ['none', 'auto', 'full', 'limit'].map(function (x) { return [x, upper(t(x === 'limit' ? 'tm.atMost' : 'tm.w.' + x))]; }), { key: k, onChange: function () { unit.hidden = obj[key] !== 'limit'; edited(); } });
        s.setAttribute('aria-label', label);
        return [s, unit];
      }
      function edited() { D.mode = presetOf(D); changed(); }
      function row(r, i) {
        var k = o.key + '-' + i, part = function () { return !r.from || r.from !== r.to; }, all = el('span', { class: 'small muted', hidden: part() }, t('tm.allDay'));
        var time = function (key) {
          var x = U.input(r, key, { type: 'time', key: k + '-' + key, onInput: function () { all.hidden = part(); edited(); } });
          x.setAttribute('aria-label', t('tm.' + key));
          return x;
        };
        return el('li', { class: 'tm-row', 'data-times-row': String(i) },
          el('div', { class: 'tm-days', role: 'group', 'aria-label': t('tm.days') }, DAYS.map(function (d) {
            var b = el('button', { type: 'button', class: 'tm-day', 'aria-pressed': String(r.on[d]), 'aria-label': dayName(d, 'long'), key: k + '-' + d }, dayName(d, 'chip'));
            b.addEventListener('click', function () { r.on[d] = !r.on[d]; b.setAttribute('aria-pressed', String(r.on[d])); edited(); });
            return b;
          })),
          el('div', { class: 'tm-line' }, el('span', { class: 'tm-span' }, time('from'), el('span', { 'aria-hidden': 'true' }, '–'), time('to'), all), what(r, 'what', 'mbps', k + '-do', t('tm.then')),
            D.rows.length > 1 ? button(null, { variant: 'quiet', size: 'icon', icon: 'x', ariaLabel: t('tm.drop'), key: k + '-x', onClick: function () { D.rows.splice(i, 1); draw(); edited(); } }) : null));
      }
      function draw() {
        var by = !!PRESETS[D.mode], zone = D.zone || options().time_zone || K.browserZone();
        clear(under);
        if (D.mode === 'limit') under.appendChild(U.field(t('setup.limit'), U.input(D, 'mbps', { inputmode: 'numeric', key: o.key + '-mbps', onInput: changed })));
        if (!by) return;
        [el('ul', { class: 'tm-rows' }, D.rows.map(row)),
          el('div', null, button(t('tm.add'), { variant: 'quiet', size: 'sm', icon: 'plus', key: o.key + '-add', onClick: function () {
            D.rows.push({ on: Object.assign({}, D.rows[D.rows.length - 1].on), from: '', to: '', what: 'none', mbps: '' });
            draw(); edited();
            var from = under.querySelectorAll('input[type="time"]');
            from[from.length - 2].focus();
          } })),
          el('div', { class: 'tm-line' }, el('span', { class: 'field-label' }, t('tm.rest')), what(D, 'rest', 'restMbps', o.key + '-rest', t('tm.rest'))),
          el('p', { class: 'small muted' }, t('tm.zone', { zone: zone }))].forEach(function (x) { under.appendChild(x); });
      }
      // show: what is missing or was refused, what others have set for it, and when the first copy is ready.
      function show() {
        var r = D.answer || {}, v = value(D), no = D.refused || D.failed || D.missing || v.wrong && v.err, line = function (attr, s) { var a = {}; a[attr] = '1'; note.appendChild(el('p', a, s)); };
        var full = holds().filter(function (h) { return says(h.times, 'full'); })[0];
        // by: it goes by the clock; has: what its rows say, also while one of them is not complete.
        var by = !!PRESETS[D.mode], has = function (x) { return by && (D.rest === x || D.rows.some(function (r) { return r.what === x; })); };
        choices(full);
        hint.textContent = D.mode === 'leave' ? '' : t('tm.h.' + (by ? o.one || !has('limit') ? 'rowsOne' : 'rows' : D.mode === 'limit' ? o.one ? 'limitOne' : 'limit' : D.mode || (full ? 'full' : 'auto'))) + (has('none') ? ' ' + t('tm.h.none') : '');
        clear(err); clear(note);
        if (no) [icon('alert'), el('span', null, no)].forEach(function (x) { err.appendChild(x); });
        err.hidden = !no;
        over(holds(), true).forEach(function (s) { line('data-times-over', s); });
        var ready = D.mode === 'leave' || v.err ? '' : forecast(r.first_copy, r.machines, o.at);
        if (ready) line('data-times-ready', ready);
      }
      // ask: what it would come to, once a person has stopped for a moment.
      function ask() {
        var v = value(D), b = o.ask && o.ask();
        if (D.missing) D.missing = v.err || '';
        if (!b || v.err) return;
        b = Object.assign({}, b, { times: v.times });
        var k = JSON.stringify([b, Math.floor(Date.now() / 600000)]); // what is said of the time grows old
        if (D.asked === k) return;
        D.asked = k;
        root.clearTimeout(D.timer);
        D.timer = root.setTimeout(function () {
          var is = function () { return D.asked === k; };
          K.api('/api/times/ask', { method: 'POST', body: b }).then(function (r) { if (is()) { D.answer = r; D.show(); } }, function (e) { if (is() && e.status === 400) { D.refused = upper(C.managerText(e.message)); D.show(); } });
        }, D.answer ? 400 : 0);
      }
      D.show = function () { show(); if (o.told) o.told(); };
      D.again = ask; // what it is asked for has changed
      draw(); ask(); show();
      return box;
    }
    // over: what others have set (holds) that holds beside a setting of one's own, or instead of it.
    function over(holds, own) {
      return holds.filter(function (h) { return says(h.times, 'none') || says(h.times, 'limit') || !own && says(h.times, 'full'); })
        .map(function (h) { return t(own ? 'tm.over' : 'tm.of', { who: who(h.for, h.name), what: say(h.times) }); });
    }
    // lines: a draft in short, where its control is out of sight: what is set there, what others have
    // set, and when the first copy is ready. Nothing where there is nothing to say. at: as for forecast.
    function lines(D, at) {
      var r = D.answer || {}, v = value(D), own = v.times;
      return (own ? [t('tm.is', { what: say(own) })] : []).concat(over(r.holds || [], !!own), v.err ? [] : forecast(r.first_copy, 0, at) || []);
    }
    // setFor: what is set for everything, and for a source (conn), for a control that asks nothing.
    function setFor(conn) {
      var c = conn && (A.S.connections || []).filter(function (x) { return x.name === conn; })[0];
      return [c && { for: 'source', name: conn, times: c.times }, { for: 'all', times: options().times }].filter(function (h) { return h && h.times; });
    }
    // ready: what a draft stands for, or null where something is missing or was refused, which is then
    // said under its control.
    function ready(D) {
      var v = value(D);
      D.missing = v.err || '';
      D.failed = '';
      if (D.show) D.show();
      return v.err || D.refused ? null : v;
    }

    // -------------------------------------------- all but one machine
    function took(r) { A.times = { at: Date.now(), data: r }; return r; }
    function read() { return K.api('/api/times').then(took); }
    function setOf(r, kind, name) { return (r.times.filter(function (x) { return x.for === kind && (x.name || '') === (name || ''); })[0] || {}).times; }
    function post(kind, name, times) {
      return K.api('/api/times', { method: 'POST', body: { for: kind, name: name || '', times: times } }).then(function (r) {
        took(r);
        U.toast(t(times ? 'tm.of' : 'tm.removed', { who: who(kind, name), what: say(times, kind) }), 'ok');
        return K.load();
      });
    }
    // whom: all that can have one, for the dialog that sets a new one.
    function whom(r) {
      var group = function (kind, list) { var l = (list || []).map(function (x) { return x.name; }).sort(C.compareNames); return l.length ? { group: t('tm.g.' + kind), options: l.map(function (n) { return [kind + ':' + n, n]; }) } : null; };
      // An HCI is a source only where one of its VMs is read.
      var reads = function (c) { return c.kind !== 'hci' || (A.S.hci_sources || []).some(function (s) { return s.connection === c.name; }); };
      return [['all:', upper(who('all'))], group('source', A.S.connections.filter(reads)), group('site', r.places), group('destination', A.S.destinations),
        group('wave', (K.waves.list() || []).filter(function (w) { return w.state !== 'done'; }))].filter(Boolean);
    }
    // dialog: what is set for one of them (kind: all, source, site, destination or wave), or without a
    // kind for the one that is chosen in it. more: rows to begin with, beside those that are set.
    function dialog(kind, name, more) {
      return Promise.all([read(), kind ? null : K.waves.load()]).then(function (both) {
        var r = both[0], F = { of: (kind || 'all') + ':' + (name || '') }, D, part = el('div'), of = function () { var i = F.of.indexOf(':'); return [F.of.slice(0, i), F.of.slice(i + 1)]; };
        var begin = function () {
          var w = of(), is = setOf(r, w[0], w[1]);
          D = draft(more ? Object.assign({ rest: 'auto' }, is, { rows: ((is || {}).rows || []).concat(more) }) : is);
          more = null;
          clear(part).appendChild(control(D, { key: 'tm', one: w[0] === 'wave', over: w[0] === 'all' ? [] : setFor(), ask: function () { return { for: w[0], name: w[1] }; } }));
        };
        begin();
        var body = el('div', { class: 'stack' }, kind ? null : U.field(t('tm.for'), U.select(F, 'of', whom(r), { key: 'tm-for', onChange: begin })), part);
        var open = function () {
          return U.dialog({ title: kind ? t('tm.titleOf', { who: who(kind, name) }) : t('tm.title'), intro: t('tm.intro'), body: body, icon: 'clock', confirm: t('act.save'), validate: function () { return !ready(D); } }).then(function (ok) {
            var w = of();
            return ok ? post(w[0], w[1], value(D).times).then(null, function (e) { D.failed = upper(C.managerText(e.message)); D.show(); return open(); }) : null;
          });
        };
        return open();
      }, function (e) { K.failToast(e, 'err.action'); });
    }
    // way: the button to it among the settings of a source, a destination or a wave; line: what is set there.
    function way(kind, name) {
      return K.isAdmin() ? button(t('tm.title'), { variant: 'quiet', size: 'sm', icon: 'clock', key: 'times-' + kind + '-' + name, disabled: K.isOffline(), onClick: function () { return dialog(kind, name); } }) : null;
    }
    function line(times) { return times ? el('p', { class: 'quiet-line small', 'data-times-is': '1' }, icon('clock'), t('tm.is', { what: say(times) })) : null; }

    // -------------------------------------------------------- Settings
    // fold: what is set and what it says now, the hours in which another program was at work on the
    // sources, and the way to set one. It opens by itself only for such hours while nothing is set.
    function fold() {
      var T = A.times || (A.times = { at: 0 }), r = T.data || { times: [], seen: [] }, set = r.times, off = K.isOffline();
      if (!off && !T.busy && Date.now() - T.at > 20000) {
        T.busy = true;
        read().then(null, function () { A.times = { at: Date.now(), data: T.data }; }).then(K.requestRender);
      }
      A.folds = A.folds || {};
      if (A.folds.times === undefined && r.seen.length && !set.length) A.folds.times = true;
      var title = !set.length ? t('tm.title') : set.length > 1 ? t('tm.set.many', { n: set.length }) : t('tm.of', { who: who(set[0].for, set[0].name), what: say(set[0].times, set[0].for) });
      return K.fold('times', title, el('div', { class: 'stack', 'data-times-set': String(set.length) },
        el('p', { class: 'small muted' }, t('tm.set.intro')),
        r.seen.map(function (s) {
          return U.callout('info', (s.connection ? s.connection + ': ' : '') + tn('tm.seen', s.machines, { n: s.machines, from: s.from, to: s.to, days: s.days }), null, { cls: 'callout-sm', icon: 'clock',
            actions: [button(t('tm.seen.take'), { variant: 'secondary', size: 'sm', key: 'times-take-' + (s.connection || 'all'), disabled: off, onClick: function () { return take(r, s); } })] });
        }),
        set.length ? el('ul', { class: 'rec-list' }, set.map(function (x) {
          var id = x.for + '-' + (x.name || ''), v = { who: who(x.for, x.name) };
          return el('li', { class: 'row', 'data-times-of': x.for + ':' + (x.name || '') },
            el('div', { class: 'grow' }, el('strong', null, x.for === 'source' ? x.name : upper(v.who)), ': ', say(x.times, x.for), x.times.zone && x.times.zone !== r.zone ? ' (' + x.times.zone + ')' : '', nowOf(x)),
            button(t('tm.set.change'), { variant: 'quiet', size: 'sm', key: 'times-change-' + id, disabled: off, ariaLabel: t('tm.titleOf', v), onClick: function () { return dialog(x.for, x.name); } }),
            button(t('tm.set.remove'), { variant: 'quiet', size: 'sm', key: 'times-remove-' + id, disabled: off, ariaLabel: t('tm.set.removeOf', v), onClick: function () { return post(x.for, x.name, null).then(null, function (e) { K.failToast(e, 'err.action'); }); } }));
        })) : null,
        r.machines ? el('p', { class: 'small muted', 'data-times-own': String(r.machines) }, tn('tm.set.own', r.machines, { n: r.machines })) : null,
        el('div', { class: 'row' }, button(t('tm.set.new'), { variant: 'secondary', size: 'sm', key: 'times-new', disabled: off, onClick: function () { return dialog(); } }))), 'fold-quiet');
    }
    // nowOf: what a setting says now, and what the copies send that it holds for.
    function nowOf(x) {
      var s = [];
      if ((x.times.rows || []).length) s.push(t(x.until ? 'tm.set.nowTill' : 'tm.set.now', { what: doText(x.now, x.now_mbps), time: till(x) }));
      if (x.copies && x.uses_mbps) s.push(tn('tm.set.uses', x.copies, { n: x.copies, mbps: whole(x.uses_mbps) }));
      return s.length ? el('p', { class: 'small muted' }, s.join(' ')) : null;
    }
    // take: no copies in the hours of a proposal, beside what is set there. Where the two do not go
    // together by themselves (the hours of another zone, a time that is taken) the dialog shows both.
    function take(r, s) {
      var kind = s.connection ? 'source' : 'all', is = setOf(r, kind, s.connection), row = [{ from: s.from, to: s.to, do: 'none' }], ask = function () { return dialog(kind, s.connection, row); };
      if (((is || {}).rows || []).length && is.zone !== r.zone) return ask();
      return post(kind, s.connection, Object.assign({ rest: 'auto' }, is, { rows: ((is || {}).rows || []).concat(row) })).then(null, ask);
    }
    // keepsFree: somebody has said already when that source is not to be copied.
    function keepsFree(conn) { return says(options().times, 'none') || (A.S.connections || []).some(function (c) { return c.name === conn && says(c.times, 'none'); }); }

    // --------------------------------------------- the first copy later
    // evening: the coming one, to begin with, as a field takes it.
    function evening() {
      var d = new Date();
      if (d.getHours() >= 20) d.setDate(d.getDate() + 1);
      return C.localInput(d.setHours(20, 0, 0, 0));
    }
    // startAt asks for the time at which a first copy starts by itself: an ISO time, or null. o: at: the
    // one that is set; ask: the body for POST /api/times/ask but for the start; made: its new VM is
    // there already.
    function startAt(o) {
      var F = { at: o.at ? C.localInput(o.at) : evening() }, said = el('p', { class: 'small', role: 'status', 'data-start-ready': '1' }), timer = 0, no = 0;
      var at = function () { var x = Date.parse(F.at); return x > Date.now() ? new Date(x).toISOString() : ''; };
      var look = function () {
        var my = ++no;
        root.clearTimeout(timer);
        said.textContent = '';
        if (at()) timer = root.setTimeout(function () {
          K.api('/api/times/ask', { method: 'POST', body: Object.assign({}, o.ask, { first_copy_at: at() }) }).then(function (r) { if (my === no) said.textContent = forecast(r.first_copy, 0, at()); }, function () {});
        }, my > 1 ? 400 : 0);
      };
      look();
      return U.dialog({ title: t('fcopy.title'), intro: t(o.made ? 'fcopy.introMade' : 'fcopy.intro'), icon: 'clock', confirm: t(o.made ? 'act.save' : 'common.ok'),
        body: el('div', { class: 'stack' }, U.field(t('fcopy.label'), U.input(F, 'at', { type: 'datetime-local', key: 'first-at', onInput: look })), said),
        validate: function () { return at() ? '' : t('plan.past'); } }).then(function (ok) { return ok ? at() : null; });
    }

    return { control: control, lines: lines, setFor: setFor, ready: ready, dialog: dialog, way: way, line: line, fold: fold, keepsFree: keepsFree, evening: evening, startAt: startAt };
  } };
})(typeof window !== 'undefined' ? window : globalThis);
