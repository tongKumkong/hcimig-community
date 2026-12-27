/* hcimig console: the step timeline of a job ("what happened, step by step").
   The manager keeps every event of a migration, from the source agent, the
   destination VM and itself, in one trail (GET /api/jobs/<id>/trail). Here
   those events become one row per step: result, duration and where it ran.
   The step where it stopped opens by itself with its error, so nobody has
   to search for it; what happened just before it, raw events and the level
   filter are one click further down. Everything is inserted as text. */
(function (root) {
  'use strict';
  var HC = root.HC = root.HC || {};
  var t = function (k, v) { return HC.t(k, v); };
  var tn = function (k, n, v) { return HC.tn(k, n, v); };
  var END = { ok: 1, fail: 1, skip: 1 };
  var LEVELS = ['debug', 'info', 'warn', 'error'];

  // label: a step name in plain words; an unknown name is shown as it is.
  function hasKey(k) { return HC.i18n.dicts.en[k] !== undefined; }
  function label(step) { return step && hasKey('stepname.' + step) ? t('stepname.' + step) : String(step || '—'); }
  function pad(n) { return (n < 10 ? '0' : '') + n; }
  function clock(ts) {
    var d = new Date(ts);
    if (isNaN(d.getTime())) return '--:--:--';
    return pad(d.getHours()) + ':' + pad(d.getMinutes()) + ':' + pad(d.getSeconds());
  }
  function dur(ms) {
    if (ms == null || isNaN(+ms)) return '';
    if (ms < 1000) return t('trail.ms', { n: Math.max(0, Math.round(ms)) });
    return HC.core.duration(ms / 1000);
  }
  function fieldsText(f) {
    if (!f) return '';
    return Object.keys(f).map(function (k) {
      var v = f[k];
      if (v !== null && typeof v === 'object') v = JSON.stringify(v);
      return k + '=' + String(v);
    }).join(' ');
  }
  // clockOff: how far the machine's own clock (t) was from the manager's
  // (rt) on this event, in ms (negative: behind). Lines are put on the
  // manager's clock; a machine 2 minutes or more off is marked after its
  // name, "(clock -10m)", as the manager's own trail text does.
  function clockOff(e) {
    if (!e || !e.rt || !e.t) return 0;
    var a = Date.parse(e.t), b = Date.parse(e.rt);
    return isNaN(a) || isNaN(b) ? 0 : a - b;
  }
  function clockMark(off) {
    if (Math.abs(off) < 120000) return '';
    var m = Math.round(Math.abs(off) / 60000), txt = m >= 120 ? Math.round(m / 60) + 'h' : m + 'm';
    return ' (' + t('trail.clockOff', { off: (off < 0 ? '-' : '+') + txt }) + ')';
  }
  // One event as one line of text. say: puts its message into the reader's words; what Copy puts on
  // the clipboard goes to others, and stays as it was written.
  function line(e, say) {
    var s = clock(e.rt || e.t) + '  ' + String(e.level || 'info').toUpperCase() + '  ' + (e.role || '?') + '/' + (e.node || '?') + clockMark(clockOff(e)) + '  ' + (e.step || '-');
    if (e.ph) s += ' [' + e.ph + ']';
    // The times written into a message ("paused at 07:53:42 UTC", from a
    // reader that does not know the manager's zone) in this browser's zone,
    // as the line's own time (the lab, release 146).
    var lt = HC.core && HC.core.localTimes ? HC.core.localTimes : String;
    var words = function (m) { return lt(say ? say(m) : m); };
    s += '  ' + words(e.msg || '');
    if (e.err) s += ' — ' + words(e.err);
    if (e.dur_ms != null) s += '  (' + dur(e.dur_ms) + ')';
    var f = fieldsText(e.f);
    if (f) s += '  ' + f;
    return s;
  }
  function text(events) { return (events || []).map(function (e) { return line(e); }).join('\n'); }

  // build groups the events into sections (one per pass, newest first) and
  // rows (one per step and disk, in order of first appearance).
  function build(events, active) {
    var secs = {}, order = [];
    // Arrival order from the manager; sorted by time (not by string: Go trims
    // trailing zeros of RFC 3339 fractions), keeping that order for ties.
    (events || []).map(function (e, i) { return { e: e, i: i, ms: Date.parse(e.rt || e.t) || 0 }; })
      .sort(function (a, b) { return a.ms - b.ms || a.i - b.i; }).map(function (x) { return x.e; }).forEach(function (e) {
      var p = +e.pass || 0, s = secs[p];
      if (!s) { s = secs[p] = { pass: p, events: [], rows: {}, order: [], final: false }; order.push(p); }
      s.events.push(e);
      if (e.step === 'pass.start' && e.f && e.f.final) s.final = true;
      var f = e.f || {}, disk = f.disk != null && f.disk !== '' ? +f.disk : null;
      // The same step can run on several components (disk.open on the source
      // and on the new VM): one row each.
      var key = (e.step || '-') + (disk != null ? '#' + disk : '') + '@' + (e.role || '');
      var r = s.rows[key];
      if (!r) { r = s.rows[key] = { key: key, step: e.step || '-', disk: disk, diskName: f.disk_name || '', events: [], role: e.role, node: e.node, started: false, end: null }; s.order.push(key); }
      if (!r.diskName && f.disk_name) r.diskName = f.disk_name;
      if (!r.roleSet && e.ph) { r.role = e.role; r.node = e.node; r.roleSet = true; }
      var off = clockOff(e);
      if (Math.abs(off) > Math.abs(r.clockOff || 0)) r.clockOff = off;
      r.events.push(e);
      if (e.ph === 'start') { r.started = true; r.end = null; }
      if (END[e.ph]) r.end = e;
      // The copy was given up because its source was silent, and runs on: that end of it is over.
      var gone = e.step === 'pass.resumed' && e.ph === 'ok' && s.rows['pass.done@' + (e.role || '')];
      if (gone) { gone.end = null; gone.over = gone.events.length; }
    });
    var newest = order.length ? Math.max.apply(null, order) : 0;
    return order.sort(function (a, b) { return b - a; }).map(function (p) {
      var s = secs[p];
      s.rows = s.order.map(function (k) {
        var r = s.rows[k];
        r.firstErr = r.events.slice(r.over || 0).filter(function (e) { return e.ph === 'fail' || e.level === 'error'; })[0] || null;
        if (r.end) r.status = r.end.ph;
        else if (r.started) r.status = active && p === newest ? 'running' : 'unfinished';
        else if (r.firstErr) r.status = 'fail';
        else if (r.events.some(function (e) { return e.level === 'warn'; })) r.status = 'warn';
        else r.status = 'note';
        if (r.status === 'fail' && !r.firstErr) r.firstErr = r.end;
        r.dur = r.end && r.end.dur_ms != null ? r.end.dur_ms : null;
        r.visible = r.events.some(function (e) { return e.level !== 'debug'; });
        return r;
      });
      s.status = s.rows.some(function (r) { return r.visible && r.status === 'fail'; }) ? 'fail'
        : s.rows.some(function (r) { return r.status === 'running'; }) ? 'running'
        : s.rows.some(function (r) { return r.step === 'pass.done' && r.status === 'skip'; }) ? 'stopped' : 'ok';
      s.newest = p === newest;
      return s;
    });
  }
  // context: the events just before the first error of a row, any step.
  function context(sec, row, n) {
    var i = sec.events.indexOf(row.firstErr);
    if (i < 0) return [];
    return sec.events.slice(Math.max(0, i - (n || 5)), i);
  }
  // failure: the row whose failure stopped the job, for the summary at the top.
  function failure(sections, job) {
    if (!job || job.state !== 'failed') return null;
    var want = job.failed_step, hit = null;
    sections.forEach(function (s) {
      s.rows.forEach(function (r) {
        if (hit || r.status !== 'fail') return;
        if (!want || r.step === want) hit = { sec: s, row: r };
      });
    });
    return hit;
  }

  var TONE = { ok: 'ok', fail: 'bad', running: 'info', skip: 'neutral', stopped: 'neutral', unfinished: 'warn', warn: 'warn', note: 'neutral' };
  var ICON = { ok: 'check', fail: 'alert', running: 'clock', skip: 'next', unfinished: 'alert', warn: 'alert', note: 'info' };

  function rowLabel(r) {
    var s = label(r.step);
    if (r.disk != null) s += ' · ' + t(r.diskName ? 'trail.diskNamed' : 'trail.disk', { n: r.disk + 1, name: r.diskName });
    return s;
  }
  function component(r) { return t('trail.role.' + (r.role === 'source' || r.role === 'receiver' ? r.role : 'manager')) + (r.node && r.role !== 'manager' ? ' · ' + r.node + clockMark(r.clockOff || 0) : ''); }
  function sectionTitle(s) { return s.pass === 0 ? t('trail.pass0') : s.final ? t('trail.passFinal', { n: s.pass }) : t('trail.pass', { n: s.pass }); }

  // render(o): o.job, o.again (hcimig tries again by itself: it has not
  // stopped), o.events, o.active, o.ui (remembers what is open),
  // o.level, o.onLevel(level), o.fallback (old activity log lines),
  // o.rerender(). Returns the body of the timeline section.
  function render(o) {
    var U = HC.ui, el = U.el, icon = U.icon, ui = o.ui;
    ui.open = ui.open || {}; ui.passOpen = ui.passOpen || {};
    var secs = build(o.events, o.active);
    var visibleRows = 0;
    secs.forEach(function (s) { s.rows.forEach(function (r) { if (r.visible) visibleRows++; }); });
    var out = el('div', { class: 'timeline' });
    var fl = failure(secs, o.job);
    if (fl && !o.again) {
      var flErr = fl.row.firstErr && (fl.row.firstErr.err || fl.row.firstErr.msg) || '';
      out.appendChild(el('div', { class: 'tl-stopped', role: 'note' }, icon('alert', 'tl-stopped-icon'),
        // The error is printed here unless the page already says it above
        // ("The manager says"): then this line only says where it stopped.
        el('div', null, el('p', { class: 'tl-stopped-title' }, t('trail.stoppedAt', { step: rowLabel(fl.row) })),
          flErr && String(o.job.detail || '').indexOf(flErr) < 0 ? el('p', { class: 'server-text tl-err' }, flErr) : null,
          el('p', { class: 'muted small' }, t('trail.stoppedHint', { where: component(fl.row) })))));
    }
    var fb = o.fallback && o.fallback.length ? o.fallback : null;
    if (!visibleRows) {
      // No trail (yet, or a manager without one): the plain activity log.
      if (fb && !o.loading) out.appendChild(el('div', { class: 'log-box' }, U.copyBox(fb.join('\n'), { cls: 'log' }), el('p', { class: 'muted small' }, t('log.note'))));
      else out.appendChild(el('p', { class: 'quiet-line' }, t(o.loading ? 'common.loading' : 'trail.empty')));
    }
    secs.forEach(function (s) {
      var rows = s.rows.filter(function (r) { return r.visible; });
      if (!rows.length) return;
      var sk = 'p' + s.pass, open = ui.passOpen[sk] != null ? ui.passOpen[sk] : s.newest || s.status === 'fail';
      var head = el('button', { type: 'button', class: 'disclosure tl-pass-head', 'aria-expanded': open ? 'true' : 'false', key: 'tl-pass-' + s.pass,
        on: { click: function () { ui.passOpen[sk] = !open; o.rerender(); } } },
      icon('next', 'disclosure-icon'), el('span', null, sectionTitle(s)),
      U.badge(TONE[s.status], t('trail.res.' + s.status)),
      el('span', { class: 'muted small tl-when' }, s.events.length ? HC.core.when(s.events[0].rt, Date.now()) : ''));
      var box = el('div', { class: 'tl-pass' + (s.status === 'fail' ? ' is-bad' : ''), 'data-pass': String(s.pass) }, head);
      if (open) {
        // Where a step ran: written for the source and the new VM; a step
        // with no place written ran on the manager (said on every row to a
        // screen reader).
        // A copy that failed: the steps that went well before it fold into
        // one row (they are a record, not what the reader came for). The
        // step right before the failed one stays in sight.
        var quiet = function (r) { return r.status === 'ok' || r.status === 'skip'; };
        var items = [];
        if (s.status === 'fail') {
          var run = [];
          var flush = function () { if (run.length >= 4) items.push({ run: run, key: sk + ':run:' + run[0].key }); else run.forEach(function (x) { items.push({ row: x }); }); run = []; };
          rows.forEach(function (r, i) {
            var next = rows[i + 1];
            if (quiet(r) && !(next && next.status === 'fail')) run.push(r); else { flush(); items.push({ row: r }); }
          });
          flush();
        } else rows.forEach(function (r) { items.push({ row: r }); });
        var shown = [];
        items.forEach(function (x) {
          if (x.row) { shown.push(x.row); return; }
          var ro = !!ui.open[x.key];
          shown.push({ fold: x, open: ro });
          if (ro) x.run.forEach(function (r) { shown.push(r); });
        });
        // The step where it stopped opens by itself: the one named above, else the first that failed; of a step whose
        // own sub-step failed, the sub-step: it has the real error. What failed only because of it stays shut.
        var bad = rows.filter(function (r) { return r.status === 'fail'; });
        var deepest = function (r) { var sub = bad.filter(function (x) { return x !== r && String(x.step).indexOf(r.step + '.') === 0; })[0]; return sub ? deepest(sub) : r; };
        var stop = bad.length ? deepest(fl && fl.sec === s ? fl.row : bad[0]) : null;
        box.appendChild(el('ol', { class: 'tl-steps' }, shown.map(function (r) {
          if (r.fold) {
            return el('li', { class: 'tl-row tl-run', 'data-run': String(r.fold.run.length) },
              el('button', { type: 'button', class: 'tl-row-head', 'aria-expanded': r.open ? 'true' : 'false', key: 'tl-run-' + r.fold.key,
                on: { click: function () { ui.open[r.fold.key] = !r.open; o.rerender(); } } },
              el('span', { class: 'tl-icon tone-ok', 'aria-hidden': 'true' }, icon('check')),
              el('span', { class: 'tl-label muted' }, tn('trail.runOk', r.fold.run.length, { n: r.fold.run.length })),
              el('span', { class: 'tl-result muted' }, t(r.open ? 'trail.runHide' : 'trail.runShow'))));
          }
          // After the failure nothing ran: said quietly, it is not a second problem.
          var after = s.status === 'fail' && r.status === 'unfinished';
          var where = component(r), onManager = !(r.role === 'source' || r.role === 'receiver');
          var k = sk + ':' + r.key, isOpen = ui.open[k] != null ? ui.open[k] : r.status === 'fail' && r.step === stop.step;
          var li = el('li', { class: 'tl-row is-' + r.status, 'data-step': r.step },
            el('button', { type: 'button', class: 'tl-row-head', 'aria-expanded': isOpen ? 'true' : 'false', key: 'tl-row-' + k,
              on: { click: function () { ui.open[k] = !isOpen; o.rerender(); } } },
            el('span', { class: 'tl-icon tone-' + (after ? 'neutral' : TONE[r.status]), 'aria-hidden': 'true' }, icon(after ? 'next' : ICON[r.status])),
            el('span', { class: 'tl-label' + (after ? ' muted' : '') }, rowLabel(r)),
            el('span', { class: 'tl-result tone-' + (after ? 'neutral' : TONE[r.status]) }, t('trail.res.' + r.status)),
            el('span', { class: 'tl-dur' }, r.dur != null ? dur(r.dur) : ''),
            el('span', { class: 'tl-where' + (onManager ? ' sr-only' : '') }, where)));
          if (isOpen) {
            var body = el('div', { class: 'tl-detail' }), raw1 = el('div', { class: 'tl-raw' }, el('p', { class: 'tl-sub' }, t('trail.events', { n: r.events.length })), evList(r.events));
            if (r.status === 'fail' && r.firstErr) {
              body.appendChild(el('div', { class: 'tl-error' },
                el('p', { class: 'tl-error-title' }, t('trail.error') + ' · ' + clock(r.firstErr.rt || r.firstErr.t)),
                el('p', { class: 'server-text tl-err' }, r.firstErr.err || r.firstErr.msg || ''),
                r.firstErr.err && r.firstErr.msg ? el('p', { class: 'muted small server-text' }, r.firstErr.msg) : null,
                fieldsText(r.firstErr.f) ? el('p', { class: 'tl-fields' }, fieldsText(r.firstErr.f)) : null));
              // Its warnings say why ("see the WARN lines"). The lines before it are the steps above it once more: for who wants them.
              var warns = r.events.filter(function (e) { return e.level === 'warn' && e !== r.firstErr; });
              if (warns.length) body.appendChild(evList(warns));
              var ctx = context(s, r, 5), one = r.events.length === warns.length + 1, mk = k + ':before', more = !!ui.open[mk];
              if (ctx.length || !one) body.appendChild(el('div', { class: 'tl-before' },
                el('button', { type: 'button', class: 'disclosure', 'aria-expanded': more ? 'true' : 'false', key: 'tl-before-' + k,
                  on: { click: function () { ui.open[mk] = !more; o.rerender(); } } }, icon('next', 'disclosure-icon'), t(ctx.length ? 'trail.before' : 'trail.events', { n: r.events.length })),
                more ? [ctx.length ? evList(ctx) : null, one ? null : raw1] : null));
            } else body.appendChild(raw1);
            li.appendChild(body);
          }
          return li;
        })));
      }
      out.appendChild(box);
    });
    // Details: everything, with the level filter. Closed unless asked for.
    var raw = !!ui.raw;
    out.appendChild(el('button', { type: 'button', class: 'disclosure tl-raw-toggle', 'aria-expanded': raw ? 'true' : 'false', key: 'tl-raw',
      on: { click: function () { ui.raw = !raw; o.rerender(); } } }, icon('next', 'disclosure-icon'), t('trail.details')));
    if (raw) {
      var lv = { v: o.level || 'info' };
      var sel = U.select(lv, 'v', LEVELS.map(function (l) { return [l, t('trail.level.' + l)]; }), { key: 'tl-level', onChange: function (v) { o.onLevel(v); } });
      var adv = el('div', { class: 'advanced tl-details' },
        U.field(t('trail.level'), sel, { cls: 'field-inline', hint: t('trail.levelHint') }),
        (o.events || []).length ? U.copyBox(text(o.events), { cls: 'log' }) : el('p', { class: 'quiet-line' }, t('trail.empty')),
        o.more ? el('p', { class: 'muted small' }, t('trail.more')) : null);
      if (fb && visibleRows) adv.appendChild(U.copyBox(o.fallback.join('\n'), { cls: 'log', label: t('log.title') }));
      out.appendChild(adv);
    }
    return out;
  }
  function evList(evs) {
    var el = HC.ui.el;
    return el('ul', { class: 'tl-evlist' }, evs.map(function (e) {
      return el('li', { class: 'tl-ev lv-' + (e.level || 'info') }, line(e, HC.core.recordText));
    }));
  }

  HC.trail = { label: label, build: build, context: context, failure: failure, render: render, text: text, line: line, LEVELS: LEVELS };
})(typeof window !== 'undefined' ? window : globalThis);
