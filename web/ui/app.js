'use strict';
// Everything on screen goes through h(), which only ever sets text, so nothing
// an agent writes can run as part of this page.
const $ = s => document.querySelector(s);
function h(tag, props, ...kids) {
  const [t, ...cls] = tag.split('.');
  const e = document.createElement(t || 'div');
  if (cls.length) e.className = cls.join(' ');
  for (const [k, v] of Object.entries(props || {})) {
    if (v == null || v === false) continue;
    if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else if (k === 'style') e.style.cssText = v;
    else if (k in e && k !== 'list' && k !== 'form') e[k] = v;
    else e.setAttribute(k, v === true ? '' : v);
  }
  e.append(...kids.flat(9).filter(x => x != null && x !== false));
  return e;
}
// fill swaps what an element holds, skipping the gaps conditions leave.
const fill = (e, ...kids) => e.replaceChildren(...kids.flat(9).filter(x => x != null && x !== false));
const svg = (t, a, ...kids) => {
  const e = document.createElementNS('http://www.w3.org/2000/svg', t);
  for (const k in a || {}) e.setAttribute(k, a[k]);
  e.append(...kids.flat()); return e;
};

let S = null, page = 'agents', openId = null, tab = 'Timeline', offline = false;
const picks = {}, drafts = {};

async function api(path, body) {
  const r = await fetch('/api/' + path, body === undefined ? {} : {method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify(body)});
  const j = await r.json().catch(() => ({}));
  if (r.status === 401) { signin(); throw Error('Sign in first'); }
  if (!r.ok) throw Error(j.error || r.statusText);
  return j;
}
function signin() {
  document.body.replaceChildren(h('main', {style: 'margin:18vh auto;padding:24px;max-width:420px'},
    h('h1', {}, 'Sign in on this device'), h('p', {style: 'margin-top:10px'}, 'On your Mac, run ', h('code.mono', {}, 'muster url'), ' and open the link it prints here.')));
}
let toastT;
function toast(text, bad) {
  clearTimeout(toastT);
  $('#toast').replaceChildren(h(bad ? 'div.bad' : 'div', {}, text));
  toastT = setTimeout(() => $('#toast').replaceChildren(), bad ? 9000 : 4500);
}
// act runs one change with its button off, so a double tap can't do it twice.
async function act(btn, path, body, good, then) {
  if (btn) btn.disabled = true;
  try {
    const r = await api(path, body || {});
    toast(r.text || good || 'Done');
    if (then) then(r);
    return r;
  } catch (e) { toast(e.message, true); } finally { if (btn) btn.disabled = false; }
}

const dur = ms => {
  const s = Math.max(0, ms / 1000);
  return s < 60 ? Math.floor(s) + 's' : s < 3600 ? Math.floor(s / 60) + 'm' : s < 86400 ? Math.floor(s / 3600) + 'h ' + Math.floor(s % 3600 / 60) + 'm' : Math.floor(s / 86400) + 'd';
};
const ago = t => t ? dur(Date.now() - t) : '';
const clock = t => new Date(t).toLocaleTimeString([], {hour: 'numeric', minute: '2-digit'});
const day = t => t ? new Date(t).toLocaleDateString([], {month: 'short', day: 'numeric'}) : '';
const when = t => Math.abs(t - Date.now()) > 20 * 3600e3 ? new Date(t).toLocaleDateString([], {weekday: 'short'}) + ' ' + clock(t) : clock(t);
const usd = n => '$' + (n >= 100 ? n.toFixed(0) : n.toFixed(2));
const num = n => n >= 1e9 ? (n / 1e9).toFixed(1) + 'B' : n >= 1e6 ? (n / 1e6).toFixed(1) + 'M' : n >= 1e3 ? Math.round(n / 1e3) + 'K' : '' + Math.round(n);
const pct = p => p.source === 'none' ? '' : (p.source === 'estimate' ? '~' : '') + Math.round(p.pct) + '%';
const share = n => n >= .05 ? '~' + n.toFixed(1) + '%' : '';
const bar = (p, cls) => h('div.bar' + (cls ? '.' + cls : ''), {}, h('i', {style: `width:${Math.max(0, Math.min(100, p))}%`}));
const heat = p => p >= 90 ? 'hot' : p >= 70 ? 'warm' : '';
const dateVal = t => { if (!t) return ''; const d = new Date(t); return new Date(d - d.getTimezoneOffset() * 6e4).toISOString().slice(0, 10); };
const fromDate = v => v ? new Date(v + 'T12:00').getTime() : 0;

const PAGES = [['agents', 'Agents'], ['usage', 'Usage'], ['queue', 'Queue'], ['automations', 'Automations'], ['jobs', 'Jobs'], ['money', 'Money'], ['machine', 'Machine'], ['wall', 'Wall'], ['activity', 'Activity'], ['search', 'Search'], ['settings', 'Settings']];

function nav() {
  const n = S ? S.agents.filter(a => a.state === 'needs').length : 0;
  const all = $('#nav').classList.contains('all');
  $('#nav').replaceChildren(h('b', {}, 'muster'),
    ...PAGES.concat((S && S.panels || []).map(p => ['panel:' + p.name, p.name])).map(([id, t], i) =>
      h('a' + (i > 3 ? '.extra' : ''), {href: '#' + id, 'aria-current': page === id ? 'page' : null}, t, id === 'agents' && n ? h('span.count', {'aria-label': n + ' need you'}, n) : null)),
    h('div.theme', {role: 'group', 'aria-label': 'Theme'}, [['light', 'Light'], ['dark', 'Dark'], ['auto', 'Auto']].map(([v, t]) => h('button', {'aria-pressed': '' + (theme.get() === v), onclick: () => { theme.set(v); nav(); }}, t))),
    h('button#more', {id: 'more', onclick: () => { $('#nav').classList.toggle('all'); nav(); }}, all ? 'Less' : 'More'));
  document.title = n ? `(${n}) muster` : 'muster';
}

const LIMIT = {'5h': '5-hour limit', '7d': 'Weekly limit'};
function limitBox(l, many) {
  return h('div.limit', {title: l.expired ? '' : `Read ${ago(l.seen)} ago`},
    h('div.row', {}, h('span', {}, LIMIT[l.window] + (many ? ' · ' + l.account : '')), h('b.num', {}, Math.round(l.pct) + '%')),
    bar(l.pct, heat(l.pct)),
    h('div.soft.small', {}, l.expired ? 'Has reset. New reading with your next reply' : l.hits ? h('span', {style: 'color:var(--bad)'}, `Runs out ${when(l.hits)}, resets ${when(l.resets)}`) : `Resets ${when(l.resets)}, in ${dur(l.resets - Date.now())}`));
}
function top() {
  const ls = S.limits || [], many = new Set(ls.map(l => l.account)).size > 1;
  $('#top').replaceChildren(
    ...(ls.length ? ls.map(l => limitBox(l, many)) : [h('div.soft.small', {}, 'Your plan usage shows here after your next Claude Code reply.')]),
    h('div', {title: 'What today would have cost on the API. Your plan is a flat price.'}, h('b.num', {}, usd(S.today_usd)), h('div.soft.small', {}, 'today, at API prices')),
    h('div.grow'),
    h('button.main', {onclick: () => startDialog()}, 'New agent'));
}

// ---- agents ----

function askBox(a) {
  const k = a.ask, path = `agents/${a.id}/answer`;
  if (!k) return [];
  if (k.kind === 'question') {
    const got = picks[k.id] ||= {};
    const ready = () => k.questions.every(q => got[q.q]);
    const go = h('button.main', {disabled: !ready(), onclick: e => act(e.target, path, {ask: k.id, allow: true, answers: got}, 'Answered')}, 'Send answer');
    return [k.questions.map(q => {
      const own = h('input', {placeholder: 'Or type your own answer', 'aria-label': 'Your own answer', value: got[q.q] && !q.options.some(o => got[q.q].split(', ').includes(o.label)) ? got[q.q] : '',
        oninput: e => { got[q.q] = e.target.value.trim(); box.querySelectorAll('.opt').forEach(b => b.setAttribute('aria-pressed', 'false')); go.disabled = !ready(); }});
      const box = h('div.opts', {}, q.options.map(o => h('button.opt', {'aria-pressed': '' + (got[q.q] || '').split(', ').includes(o.label), onclick: e => {
        let set = (got[q.q] || '').split(', ').filter(x => q.options.some(y => y.label === x));
        set = q.multi ? (set.includes(o.label) ? set.filter(x => x !== o.label) : [...set, o.label]) : [o.label];
        got[q.q] = set.join(', '); own.value = '';
        box.querySelectorAll('.opt').forEach((b, i) => b.setAttribute('aria-pressed', '' + set.includes(q.options[i].label)));
        go.disabled = !ready();
      }}, o.label, h('span', {}, o.desc))));
      return h('div', {}, h('p', {style: 'margin-top:8px'}, h('b', {}, q.q), q.multi ? h('span.soft', {}, '  Pick any') : null), box, own);
    }), h('div.row', {style: 'margin-top:12px'}, go, h('button.plain', {onclick: e => act(e.target, path, {ask: k.id, message: 'The user declined to answer. Use your judgement or ask differently.'}, 'Declined')}, 'Decline'))];
  }
  const why = h('input', {placeholder: 'If no, what should it do instead?', 'aria-label': 'Reason', value: drafts[k.id] || '', oninput: e => drafts[k.id] = e.target.value});
  return [h('p', {}, k.title), h('pre', {}, k.detail),
    h('div.row', {},
      h('button.main', {onclick: e => act(e.target, path, {ask: k.id, allow: true}, 'Approved')}, k.kind === 'plan' ? 'Approve plan' : 'Approve once'),
      h('button', {onclick: e => act(e.target, path, {ask: k.id, message: why.value}, 'Denied')}, 'Deny'),
      h('div.grow', {style: 'min-width:180px'}, why)),
    (k.always || []).length ? h('div.row', {style: 'margin-top:6px'}, k.always.map((t, i) => h('button.plain.small', {onclick: e => act(e.target, path, {ask: k.id, allow: true, always: i + 1}, 'Approved')}, t))) : null];
}
function needCard(a) {
  return h('section.ask', {}, h('header', {}, h('button', {onclick: () => show(a.id)}, a.name), h('span.soft', {}, `${a.reason}, ${ago(a.since)} ago`), h('span.grow'), h('span.soft.small', {}, a.project)),
    a.ask ? askBox(a) : [a.last_text ? h('p', {style: 'white-space:pre-wrap;max-height:180px;overflow:auto;margin:6px 0'}, a.last_text) : null,
      h('div.row', {}, a.live && a.reason !== 'ended with a question' ? h('button.main', {onclick: () => show(a.id)}, 'Look') : h('button.main', {onclick: () => { to.clear(); pick(a.handle); }}, 'Reply'), h('button.plain', {onclick: e => act(e.target, `agents/${a.id}/ack`, {}, 'Marked as read')}, 'Mark as read'))],
    (a.flags || []).map(f => h('p.flag', {}, f.text)));
}
const progBits = p => p.source === 'none' ? null : [h('div.row.small', {style: 'justify-content:space-between'}, h('span.num', {title: {estimate: 'Estimated from your past tasks', checklist: 'From its checklist', reported: 'The agent reported this'}[p.source] || ''}, pct(p)), p.total ? h('span.soft', {}, `${p.done} of ${p.total}`) : null), bar(p.pct)];
// lineOf adds a Message button beside a row, so you never have to open it.
const lineOf = (a, row) => h('div.line' + (to.has(a.handle) ? '.picked' : ''), {}, row, h('button.plain.small', {'aria-label': 'Message ' + a.name, onclick: () => pick(a.handle)}, to.has(a.handle) ? 'Remove' : 'Message'));
function workRow(a) {
  return lineOf(a, h('button.item', {onclick: () => show(a.id)},
    h('div', {}, h('b.cut', {}, a.name), h('span.soft.small.cut', {}, a.project + (a.provider !== 'claude' ? ' · ' + a.provider : ''))),
    h('div.what', {}, h('div.cut', {}, a.step || 'Thinking'), (a.flags || []).map(f => h('div.flag', {}, f.text)), (a.subs || []).some(s => s.live) ? h('div.soft.small', {}, a.subs.filter(s => s.live).length + ' subagents running') : null),
    h('div.prog', {}, progBits(a.progress)),
    h('div.share.right.num.small', {title: 'Estimated share of your 5-hour limit'}, share(a.share_5h)),
    h('div.right.soft.num.small', {}, ago(a.since))));
}
const doneRow = a => lineOf(a, h('button.item.done', {onclick: () => show(a.id)},
  h('div', {}, h('b.cut', {}, a.name), h('span.soft.small.cut', {}, a.project)),
  h('div.what.soft.cut', {}, a.reason === 'finished' ? a.last_text || 'Finished' : a.reason),
  h('div.share.right.num.small', {}, share(a.share_5h)), h('div.right.soft.num.small', {}, ago(a.last))));

const alerts = () => (S.alerts || []).filter(a => !['stuck', 'clash', 'burn'].includes(a.kind) && !a.key.startsWith('pace:')).map(a => h('div.alert' + (a.kind === 'automation' ? '.bad' : ''), {}, h('span.grow', {}, a.go ? h('a', {href: '#' + a.go}, a.text) : a.text), h('button.plain', {'aria-label': 'Dismiss', onclick: e => act(e.target, 'alerts/dismiss', {key: a.key}, 'Dismissed')}, 'Dismiss')));
let allDone = false;
const R = {};
R.agents = () => {
  const by = s => S.agents.filter(a => a.state === s), need = by('needs'), work = by('working'), fin = by('done');
  return [
    !S.hooks && h('div.alert', {}, h('span.grow', {}, 'You can watch, but not answer yet. In a terminal, run ', h('code.mono', {}, 'muster install'), ' to connect Claude Code.')),
    need.length ? [h('h2', {}, 'Needs you'), need.map(needCard)] : null,
    alerts(),
    h('h2', {}, 'Working', work.length ? h('small', {}, 'share of 5-hour limit is an estimate') : null),
    work.length ? h('div.list', {}, work.map(workRow)) : h('div.empty', {}, need.length ? 'Nothing else is running.' : 'No agents are running. Start one here, or run claude in any terminal.'),
    fin.length ? [h('h2', {}, 'Finished'), h('div.list', {}, fin.slice(0, allDone ? 999 : 8).map(doneRow)), fin.length > 8 ? h('button.plain', {onclick: () => { allDone = !allDone; draw(true); }}, allDone ? 'Show fewer' : `Show all ${fin.length}`) : null] : null];
};

// ---- message any chat from here ----

// to holds the names a message goes to: handles, or "all" and "working".
const to = new Set();
function pick(n) { to.has(n) ? to.delete(n) : to.add(n); drawBar(); draw(true); if (to.size) $('#say-all').focus(); }
function reached() {
  const l = S.agents.filter(a => to.has(a.handle) || (to.has('all') && a.live) || (to.has('working') && a.state === 'working'));
  return l.length;
}
function drawBar() {
  const bar = $('#bar'), box = $('#say-all');
  bar.hidden = !['agents', 'wall'].includes(page);
  if (!box) {
    const t = h('textarea', {id: 'say-all', rows: 1, placeholder: 'Message, or @ to choose who', 'aria-label': 'Message', oninput: () => { t.style.height = '38px'; t.style.height = Math.min(180, t.scrollHeight) + 'px'; drawBar(); }, onkeydown: e => {
      const m = at();
      if (m && m.list.length && (e.key === 'Enter' || e.key === 'Tab')) { e.preventDefault(); take(m.list[0]); }
      else if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) { e.preventDefault(); bar.requestSubmit(); }
      else if (e.key === 'Backspace' && !t.value && to.size) { to.delete([...to].pop()); drawBar(); draw(true); }
    }});
    bar.onsubmit = e => { e.preventDefault(); say(); };
    bar.append(h('div.to', {id: 'to'}), h('div.row', {}, h('div.grow', {}, t), h('button.main', {id: 'say-go'}, 'Send')), h('div.said', {id: 'said', role: 'status'}));
    return drawBar();
  }
  const m = at(), chip = (n, on) => h('button', {type: 'button', 'aria-pressed': '' + on, 'aria-label': (on ? 'Remove ' : 'Send to ') + n, onclick: () => m && !on ? take(n) : pick(n)}, '@' + n + (on ? '  ×' : ''));
  const k = reached(), names = [...to];
  fill($('#to'), names.length ? 'To' : null, names.map(n => chip(n, true)),
    m ? (m.list.length ? m.list.slice(0, 6).map(n => chip(n, false)) : 'No agent has that name') : ['all', 'working'].filter(n => !to.size && S.agents.some(a => n === 'all' ? a.live : a.state === 'working')).map(n => chip(n, false)));
  $('#say-go').textContent = k > 1 ? `Send to ${k}` : 'Send';
  $('#say-go').disabled = !k || !box.value.trim() || !!m || sending;
}
// at finds an @name being typed at the start of the message.
function at() {
  const r = /^@(\S*)$/.exec($('#say-all').value);
  return r && {list: [...S.agents.map(a => a.handle), 'all', 'working'].filter(n => n.startsWith(r[1].toLowerCase()) && !to.has(n))};
}
function take(n) { $('#say-all').value = ''; to.add(n); drawBar(); draw(true); $('#say-all').focus(); }
let sending = false;
async function say() {
  const box = $('#say-all'), text = box.value.trim();
  if (sending || !text || at() || !reached()) return;
  sending = true; drawBar(); fill($('#said'), 'Sending…');
  try {
    const r = await api('say', {to: [...to], text});
    fill($('#said'), r.map(x => h('div' + (x.ok ? '' : '.no'), {}, x.name + ': ' + x.text)));
    if (r.every(x => x.ok)) { box.value = ''; box.style.height = '38px'; to.clear(); }
    else to.clear(), r.filter(x => !x.ok).forEach(x => { const a = S.agents.find(y => y.id === x.id); if (a) to.add(a.handle); });
  } catch (e) { fill($('#said'), h('div.no', {}, e.message)); }
  sending = false; drawBar(); draw(true);
}

// ---- charts ----

const COLORS = ['var(--s1)', 'var(--s2)', 'var(--s3)', 'var(--s4)', 'var(--s5)'];
function tipFor(box) {
  const t = h('div.tip', {hidden: true}); box.append(t);
  return (x, y, text) => { t.hidden = text == null; if (text != null) { t.textContent = text; t.style.left = Math.max(70, Math.min(box.clientWidth - 70, x)) + 'px'; t.style.top = Math.max(44, y) + 'px'; } };
}
const nice = m => { if (m <= 0) return 1; const p = 10 ** Math.floor(Math.log10(m)); return [1, 2, 2.5, 5, 10].map(x => x * p).find(x => x >= m); };
// Stacked columns. Series keep one color each; the sixth and later fold into Other.
function columns(rows, names, fmt, title, whole) {
  const W = Math.min(760, innerWidth - 30), H = 210, L = 44, B = 22, T = 8, max = nice(Math.max(...rows.map(r => names.reduce((s, n) => s + (r.by[n] || 0), 0)), whole ? 2 : .01));
  const bw = Math.min(26, (W - L) / rows.length * .72), x = i => L + (W - L) * (i + .5) / rows.length, y = v => T + (H - T - B) * (1 - v / max);
  const box = h('div.chart', {}), tip = tipFor(box), g = svg('svg', {viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': title});
  for (const f of whole && max / 2 % 1 ? [0, 1] : [0, .5, 1]) g.append(svg('line', {x1: L, x2: W, y1: y(max * f), y2: y(max * f), stroke: 'var(--line)'}), svg('text', {x: L - 7, y: y(max * f) + 4, 'text-anchor': 'end'}, fmt(max * f)));
  rows.forEach((r, i) => {
    let at = 0; const live = names.filter(n => r.by[n] > 0);
    live.forEach((n, k) => {
      const v = r.by[n], y1 = y(at + v), hh = Math.max(.6, y(at) - y1 - (k ? 2 : 0)), rad = k === live.length - 1 ? Math.min(4, hh) : 0; at += v;
      const x0 = x(i) - bw / 2;
      g.append(svg('path', {d: `M${x0},${y1 + hh}V${y1 + rad}q0,${-rad} ${rad},${-rad}h${bw - 2 * rad}q${rad},0 ${rad},${rad}V${y1 + hh}z`, fill: n === 'Other' ? 'var(--rest)' : COLORS[names.indexOf(n)]}));
    });
    if (rows.length <= 10 || i % Math.ceil(rows.length * 90 / W) === 0) g.append(svg('text', {x: x(i), y: H - 5, 'text-anchor': 'middle'}, r.label));
    const hit = svg('rect', {x: L + (W - L) * i / rows.length, y: 0, width: (W - L) / rows.length, height: H, fill: 'transparent'});
    hit.addEventListener('pointerenter', () => { const k = box.querySelector('svg').clientWidth / W; tip(x(i) * k + 14, y(at) * k + 14, r.label + '  ' + fmt(at) + (names.length > 1 ? '\n' + live.map(n => n + '  ' + fmt(r.by[n])).join('\n') : '')); });
    hit.addEventListener('pointerleave', () => tip());
    g.append(hit);
  });
  if (names.length > 1) box.append(h('div.legend', {}, names.map((n, i) => h('span', {}, h('i', {style: `background:${n === 'Other' ? 'var(--rest)' : COLORS[i]}`}), n))));
  box.append(g); return box;
}
function limitChart(pts, win) {
  const span = win === '5h' ? 5 * 3600e3 : 7 * 86400e3, last = pts[pts.length - 1], end = last.resets, start = end - span;
  const p = pts.filter(q => q.seen >= start), W = Math.min(500, innerWidth - 30), H = 170, L = 40, B = 22, T = 8;
  const x = t => L + (W - L) * (t - start) / span, y = v => T + (H - T - B) * (1 - v / 100);
  const box = h('div.chart', {}), tip = tipFor(box), g = svg('svg', {viewBox: `0 0 ${W} ${H}`, role: 'img', 'aria-label': LIMIT[win] + ' over the current window'});
  for (const f of [0, 50, 100]) g.append(svg('line', {x1: L, x2: W, y1: y(f), y2: y(f), stroke: 'var(--line)'}), svg('text', {x: L - 7, y: y(f) + 4, 'text-anchor': 'end'}, f + '%'));
  for (let i = 0; i <= 4; i++) { const t = start + span * i / 4; g.append(svg('text', {x: x(t), y: H - 5, 'text-anchor': i === 4 ? 'end' : i ? 'middle' : 'start'}, win === '5h' ? clock(t) : day(t))); }
  g.append(svg('polyline', {points: p.map(q => `${x(q.seen)},${y(q.pct)}`).join(' '), fill: 'none', stroke: 'var(--s1)', 'stroke-width': 2, 'stroke-linejoin': 'round'}));
  const l = p[p.length - 1], first = p.find(q => q.seen > l.seen - span / 10) || p[0];
  if (l.pct > first.pct && l.seen > first.seen) { // where it goes at the recent pace
    const rate = (l.pct - first.pct) / (l.seen - first.seen), t2 = Math.min(end, l.seen + (100 - l.pct) / rate);
    g.append(svg('line', {x1: x(l.seen), y1: y(l.pct), x2: x(t2), y2: y(l.pct + rate * (t2 - l.seen)), stroke: 'var(--soft)', 'stroke-width': 1.5, 'stroke-dasharray': '4 4'}));
  }
  g.append(svg('circle', {cx: x(l.seen), cy: y(l.pct), r: 4.5, fill: 'var(--s1)', stroke: 'var(--card)', 'stroke-width': 2}));
  g.addEventListener('pointermove', e => { const k = g.clientWidth / W, r = g.getBoundingClientRect(), t = start + ((e.clientX - r.left) / k - L) / (W - L) * span; const q = p.reduce((a, b) => Math.abs(b.seen - t) < Math.abs(a.seen - t) ? b : a); tip(x(q.seen) * k + 14, y(q.pct) * k + 10, `${when(q.seen)}  ${Math.round(q.pct)}%`); });
  g.addEventListener('pointerleave', () => tip());
  box.append(h('div.legend', {}, h('span', {}, LIMIT[win]), h('span', {}, '┄ at the recent pace')), g); return box;
}
const sliceTable = (title, rows, first) => [h('h2', {}, title), h('div.wide', {}, h('table', {}, h('tr', {}, h('th', {}, first), h('th.right', {}, 'API price'), h('th.right', {}, 'Tokens')),
  rows.slice(0, 8).map(s => h('tr', {}, h('td', {}, h('div', {}, s.name, s.extra ? h('span.soft', {}, '  ' + s.extra) : null), bar(100 * s.usd / Math.max(.001, ...rows.map(r => r.usd)))), h('td.right', {}, s.priced || s.usd ? usd(s.usd) : 'unpriced'), h('td.right', {}, num(s.tokens))))))];

let usageDays = 7;
R.usage = async () => {
  const u = await api('usage?days=' + usageDays);
  const names = u.projects.slice(0, 5).map(p => p.name), other = u.projects.length > 5;
  const rows = u.by_day.map(d => { const by = {}; for (const [k, v] of Object.entries(d.by)) { const n = names.includes(k) ? k : 'Other'; by[n] = (by[n] || 0) + v; } return {label: new Date(d.day + 'T12:00').toLocaleDateString([], {month: 'short', day: 'numeric'}), by}; });
  const lines = {}; (u.limit_line || []).forEach(l => (lines[l.account + '|' + l.window] ||= []).push(l));
  const hot = Math.max(.001, ...u.heat.flat());
  return [
    h('div.row', {}, h('h1.grow', {}, 'Usage'), h('select', {style: 'width:auto', 'aria-label': 'Period', onchange: e => { usageDays = +e.target.value; draw(true); }}, [[1, 'Today'], [7, '7 days'], [30, '30 days'], [90, '90 days']].map(([v, t]) => h('option', {value: v, selected: v === usageDays}, t)))),
    (u.limits || []).filter(l => !l.expired).map(l => h('p.small', {style: 'margin-top:8px'}, h('b', {}, `${LIMIT[l.window]}: ${Math.round(l.pct)}% used. `), `About ${Math.round(l.here)} of those points came from agents on this Mac`, l.pct - l.here > 2 ? `, and ${Math.round(l.pct - l.here)} from elsewhere, such as claude.ai or another computer.` : '.')),
    h('div.cols', {style: 'margin-top:14px;row-gap:14px'}, Object.entries(lines).sort().filter(([, v]) => v[v.length - 1].resets > Date.now()).map(([k, v]) => limitChart(v, k.split('|')[1]))),
    h('h2', {}, 'Which task used what', h('small', {}, 'subagents are counted with the task that started them')),
    h('div.wide', {}, h('table', {}, h('tr', {}, h('th', {}, 'Task'), h('th.right', {}, 'Of 5-hour'), h('th.right', {}, 'Of week'), h('th.right', {}, 'API price'), h('th.right', {}, 'Tokens')),
      [...u.sessions].sort((a, b) => (b.share_5h || 0) - (a.share_5h || 0) || (b.share_7d || 0) - (a.share_7d || 0) || b.usd - a.usd).slice(0, 15).map(s => h('tr', {}, h('td', {}, h('a', {href: '#' + s.extra, style: 'color:inherit'}, s.name)), h('td.right', {}, share(s.share_5h || 0) || '–'), h('td.right', {}, share(s.share_7d || 0) || '–'), h('td.right', {}, s.priced || s.usd ? usd(s.usd) : 'unpriced'), h('td.right', {}, num(s.tokens)))))),
    h('p.soft.small', {style: 'margin-top:8px'}, 'Claude reports only the total for your whole account. muster splits each rise between the tasks that were running, by how much they used, so these shares are estimates.'),
    h('h2', {}, 'Cost at API prices', h('small', {}, 'for comparison: your plan is a flat price')),
    h('div.row', {style: 'gap:34px;margin-bottom:12px'}, h('div', {}, h('div.big.num', {}, usd(u.usd)), h('div.soft.small', {}, u.days === 1 ? 'today' : `over ${u.days} days`)),
      u.plan_usd_month ? h('div', {}, h('div.big.num', {}, usd(u.plan_usd_month * u.days / 30)), h('div.soft.small', {}, 'your plan, same period')) : null,
      h('div', {}, h('div.big.num', {}, num(u.tokens)), h('div.soft.small', {}, `tokens: ${num(u.read)} reread from cache, ${num(u.write)} cached, ${num(u.in)} new, ${num(u.out)} written`))),
    u.unpriced_msgs ? h('p.small', {style: 'color:var(--need);margin-bottom:10px'}, `${u.unpriced_msgs} replies used a model with no known price, so this is a minimum.`) : null,
    u.days > 1 ? columns(rows, [...names, ...(other ? ['Other'] : [])], usd, 'Cost per day by project') : columns(u.hours.map((x, i) => ({label: i + ':00', by: {all: x.usd}})), ['all'], usd, 'Cost per hour today'),
    h('div.cols', {}, h('div', {}, sliceTable('By project', u.projects, 'Project')), h('div', {}, sliceTable('By model', u.models, 'Model')), h('div', {}, sliceTable('By login', u.accounts, 'Login')), h('div', {}, sliceTable('Main agents and subagents', u.subs, 'Kind'))),
    h('h2', {}, 'When you use it'), h('div.chart', {}, h('div.heat', {}, h('span'), Array.from({length: 24}, (_, i) => h('span', {}, i % 6 ? '' : i)), ['Sun', 'Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat'].map((d, i) => [h('span', {}, d), u.heat[i].map((v, k) => h('i', {style: `--v:${v ? .12 + .88 * v / hot : 0}`, title: `${d} ${k}:00  ${usd(v)}`}))])))];
};

R.queue = async () => {
  const [ts, cs, cl] = await Promise.all([api('tasks'), api('crews'), api('claims')]);
  const c = await api('config');
  return [h('div.row', {}, h('h1.grow', {}, 'Queue'), h('button', {onclick: () => crewDialog()}, 'New crew'), h('button.main', {onclick: () => taskDialog()}, 'Add task')),
    h('p.soft', {style: 'margin:6px 0 14px'}, c.autopilot.on ? `Autopilot is on: it starts marked tasks, up to ${c.autopilot.max} at a time, while your 5-hour limit is under ${c.autopilot.below_pct}%.` : 'Autopilot is off, so tasks start only when you start them. Turn it on in Settings to use up your plan while you are away.'),
    ts.length ? h('div.wide', {}, h('table', {}, ts.map(t => h('tr', {}, h('td.soft.num', {style: 'width:1%'}, t.id), h('td', {}, h('b', {}, t.title), t.detail ? h('div.soft.small', {}, t.detail) : null, t.result ? h('div.small', {}, t.result) : null),
      h('td.small', {}, t.state === 'claimed' ? 'Running' : t.state === 'open' ? (t.auto && c.autopilot.on ? 'Waiting for autopilot' : 'Waiting') : t.state === 'done' ? 'Done' : 'Dropped'),
      h('td.right', {}, t.state === 'open' ? [h('button', {onclick: e => act(e.target, `tasks/${t.id}/start`, {}, 'Started', () => draw(true))}, 'Start'), h('button.plain', {onclick: e => act(e.target, `tasks/${t.id}/state`, {state: 'dropped'}, 'Dropped', () => draw(true))}, 'Drop')] : t.state === 'claimed' ? h('button.plain', {onclick: e => act(e.target, `tasks/${t.id}/state`, {state: 'open'}, 'Back in the queue', () => draw(true))}, 'Put back') : null)))))
      : h('div.empty', {}, 'Nothing is waiting. Agents can add work they find here too.'),
    h('h2', {}, 'Crews', h('small', {}, 'one agent hands over to the next through a file you can read first')),
    cs.length ? cs.map(c => h('section.list', {style: 'padding:14px 16px;margin-bottom:12px'}, h('b', {}, c.task), h('div.soft.small', {}, `${c.size}: ${c.why}`), h('div.row', {style: 'margin-top:10px;gap:20px'}, c.roles.map(r => h('div', {}, r.name, h('div.st.small.' + r.state, {}, r.state), r.state === 'done' ? h('button.plain.small', {onclick: async () => { const t = await api(`crews/${c.slug}/${r.name}`); read(r.name + "'s handover", t.text); }}, 'Read') : null)), c.roles.some(r => r.state === 'ready') ? h('button', {onclick: e => act(e.target, `crews/${c.slug}/next`, {}, 'Started', () => draw(true))}, 'Start the ' + c.roles.find(r => r.state === 'ready').name) : null)))
      : h('div.empty', {}, 'No crews yet. A crew plans, builds, checks and reviews one larger task.'),
    cl.length ? [h('h2', {}, 'Claimed files', h('small', {}, 'other agents are stopped from editing these')), h('div.wide', {}, h('table', {}, cl.map(x => h('tr', {}, h('td.mono', {}, x.path), h('td', {}, x.name), h('td.right', {}, h('button.plain', {onclick: e => act(e.target, 'claims/release', {session: x.session}, 'Released', () => draw(true))}, 'Release'))))))] : null];
};

R.automations = async () => {
  const hs = await api('automations');
  return [h('h1', {}, 'Automations'), h('p.soft', {style: 'margin:6px 0 14px'}, 'Checked by what each job delivered, not by whether it ran. One that goes quiet shows up as late.'),
    hs.length ? h('div.wide', {}, h('table', {}, h('tr', {}, ['Status', 'Job', 'Recent runs', 'Last', ''].map(t => h('th', {}, t))), hs.map(x => h('tr', {}, h('td.st.' + x.status, {}, x.status), h('td', {}, h('b', {}, x.name), h('div.soft.small', {}, x.what), x.status !== 'ok' ? h('div.small', {}, x.note) : null),
      h('td', {}, h('div.runs', {}, x.runs.slice(0, 20).reverse().map(r => h('i' + (r.ok ? '' : '.no'), {title: `${when(r.ts)} ${r.ok ? 'worked' : 'failed'} ${r.note}`}))), x.runs.some(r => !r.ok) ? h('span.soft.small', {}, x.runs.filter(r => !r.ok).length + ' failed') : null),
      h('td.num.small', {}, x.last ? ago(x.last) + ' ago' : 'never'), h('td.right', {}, x.home ? [x.status !== 'ok' ? h('button', {onclick: e => act(e.target, `automations/${encodeURIComponent(x.name)}/fix`, {}, 'Started an agent on it')}, 'Send an agent') : null, h('button.plain', {onclick: e => act(e.target, `automations/${encodeURIComponent(x.name)}/shell`, {}, 'Opened')}, 'Terminal')] : null)))))
      : h('div.empty', {}, 'No automations yet. Run ', h('code.mono', {}, 'muster automations init'), ' to find the scheduled jobs on this Mac.')];
};

let jobQ = '';
R.jobs = async () => {
  const all = await api('jobs'), js = all.filter(j => (j.company + ' ' + j.role + ' ' + j.status).toLowerCase().includes(jobQ.toLowerCase()));
  const order = ['applied', 'assessment', 'interview', 'offer', 'rejected', 'withdrawn'], n = {}; all.forEach(j => n[j.status] = (n[j.status] || 0) + 1);
  const days = Array.from({length: 30}, (_, i) => { const d = new Date(); d.setHours(0, 0, 0, 0); d.setDate(d.getDate() - 29 + i); const e = new Date(d); e.setDate(e.getDate() + 1); return {label: day(d), by: {all: all.filter(j => j.applied >= d && j.applied < e).length}}; });
  const save = (j, x) => act(null, 'jobs', {key: j.key, ...x}, 'Saved', () => draw(true));
  return [h('div.row', {}, h('h1.grow', {}, 'Jobs'), h('button', {onclick: e => { toast('Claude is reading your mail. This can take a few minutes.'); act(e.target, 'jobs/sync', {source: 'gmail'}, 'Read from Gmail', () => draw(true)); }}, 'Read from Gmail'), h('button', {onclick: e => { toast('Claude is reading Notion. This can take a few minutes.'); act(e.target, 'jobs/sync', {source: 'notion'}, 'Read from Notion', () => draw(true)); }}, 'Read from Notion'), h('button.main', {onclick: () => jobDialog()}, 'Add')),
    all.length ? [h('div.row', {style: 'gap:30px;margin:16px 0'}, order.filter(s => n[s]).map(s => h('div', {}, h('div.big.num', {}, n[s]), h('div.soft.small', {}, s)))), columns(days, ['all'], v => '' + v, 'Applications sent per day', true),
      h('input', {placeholder: 'Filter by company, role or status', 'aria-label': 'Filter', value: jobQ, style: 'margin:16px 0 10px;max-width:360px', onchange: e => { jobQ = e.target.value; draw(true); }}),
      h('div.wide', {}, h('table', {}, h('tr', {}, ['Company', 'Role', 'Status', 'Sent', 'Follow up', ''].map(t => h('th', {}, t))), js.map(j => h('tr', {}, h('td', {}, j.url ? h('a', {href: j.url, target: '_blank', rel: 'noreferrer', style: 'color:inherit'}, h('b', {}, j.company)) : h('b', {}, j.company), h('div.soft.small', {}, j.location)), h('td', {}, j.role),
        h('td', {}, h('select', {'aria-label': 'Status', style: 'width:auto', onchange: e => save(j, {status: e.target.value})}, order.map(s => h('option', {selected: s === j.status}, s)))), h('td.num.small', {}, day(j.applied)),
        h('td', {}, h('input', {type: 'date', 'aria-label': 'Follow up', style: 'width:auto' + (j.follow && j.follow < Date.now() ? ';border-color:var(--need-line)' : ''), value: dateVal(j.follow), onchange: e => save(j, {follow: fromDate(e.target.value) || -1})})), h('td.right', {}, h('button.plain', {onclick: e => confirm2(`Delete ${j.company}?`, 'Delete', () => act(null, 'jobs/drop', {key: j.key}, 'Deleted', () => draw(true)))}, 'Delete'))))))]
      : h('div.empty', {style: 'margin-top:16px'}, 'No applications yet. Add one, or let Claude read them from your mail.')];
};

R.money = async () => {
  const [ss, u] = await Promise.all([api('services'), api('usage?days=30')]);
  const mo = ss.reduce((s, x) => s + (x.cycle === 'month' ? x.usd : x.cycle === 'year' ? x.usd / 12 : 0), 0);
  return [h('div.row', {}, h('h1.grow', {}, 'Money'), h('button', {onclick: e => { toast('Claude is reading your receipts. This can take a few minutes.'); act(e.target, 'services/scan', {}, 'Read your receipts', () => draw(true)); }}, 'Read receipts from Gmail'), h('button.main', {onclick: () => serviceDialog({})}, 'Add')),
    h('div.row', {style: 'gap:34px;margin:16px 0'}, h('div', {}, h('div.big.num', {}, usd(mo)), h('div.soft.small', {}, 'a month in subscriptions')), h('div', {}, h('div.big.num', {}, usd(u.usd)), h('div.soft.small', {}, 'of agent work in 30 days, at API prices'))),
    ss.length ? h('div.wide', {}, h('table', {}, h('tr', {}, ['Service', 'Price', 'Renews', 'Trial ends', 'Credit left', ''].map(t => h('th', {}, t))), ss.map(s => h('tr', {}, h('td', {}, h('b', {}, s.name), s.note ? h('div.soft.small', {}, s.note) : null), h('td.num', {}, usd(s.usd) + (s.cycle === 'once' ? ' once' : ' a ' + s.cycle)), h('td', {}, day(s.renews)), h('td', {}, s.trial_ends ? h('span', {style: s.trial_ends - Date.now() < 3 * 864e5 ? 'color:var(--need);font-weight:600' : ''}, day(s.trial_ends)) : ''), h('td.num', {}, s.credits == null ? '' : usd(s.credits)),
      h('td.right', {}, s.source === 'LooseAPI' ? null : [h('button.plain', {onclick: () => serviceDialog(s)}, 'Edit'), h('button.plain', {onclick: () => confirm2(`Delete ${s.name}?`, 'Delete', () => act(null, 'services/drop', {id: s.id}, 'Deleted', () => draw(true)))}, 'Delete')])))))
      : h('div.empty', {}, 'Add your subscriptions, trials and credits to be warned before they renew or run out.'),
    h('div.cols', {}, h('div', {}, sliceTable('Agent work by project, 30 days', u.projects, 'Project')), h('div', {}, sliceTable('By model, 30 days', u.models, 'Model')))];
};

R.machine = async () => {
  const m = await api('machine'), g = (t, a, b, u) => h('div.limit', {}, h('div.row', {}, h('span', {}, t), h('b.num', {}, `${a.toFixed(1)} of ${b.toFixed(0)} ${u}`)), bar(b ? 100 * a / b : 0, heat(b ? 100 * a / b : 0)));
  const procs = (t, p) => p && p.length ? [h('h2', {}, t), h('table', {}, p.map(x => h('tr', {}, h('td', {}, x.name), h('td.right', {}, x.mb >= 1024 ? (x.mb / 1024).toFixed(1) + ' GB' : Math.round(x.mb) + ' MB'), h('td.right', {}, x.cpu.toFixed(0) + '% cpu'))))] : null;
  return [h('h1', {}, 'Machine'), h('div.row', {style: 'gap:18px 34px;margin:16px 0'}, g('Memory', m.mem_used_gb, m.mem_total_gb, 'GB'), g('Swap', m.swap_used_gb, m.swap_total_gb, 'GB'), g('Disk', m.disk_total_gb - m.disk_free_gb, m.disk_total_gb, 'GB'), g('Load', m.load, m.cpus, 'cores')),
    m.parts.length ? h('p.soft.small', {}, 'Memory: ' + m.parts.map(p => `${p.name} ${p.usd.toFixed(1)} GB`).join(', ')) : null,
    m.advice.map(t => h('div.alert', {style: 'margin-top:10px'}, t)),
    m.idle_tmux.length ? [h('h2', {}, 'Idle terminals', h('small', {}, 'tmux sessions nobody has touched for 8 hours')), h('table', {}, m.idle_tmux.map(n => h('tr', {}, h('td', {}, n), h('td.right', {}, h('button.plain', {onclick: () => confirm2(`Close ${n}? Anything running in it ends.`, 'Close it', () => act(null, 'machine/close', {name: n}, 'Closed', () => draw(true)))}, 'Close')))))] : null,
    h('div.cols', {}, h('div', {}, procs('Agents', m.agents)), h('div', {}, procs('Largest processes', m.procs)))];
};
R.wall = async () => {
  const w = await api('wall'), ids = Object.keys(w);
  return [h('h1', {}, 'Wall'), h('p.soft', {style: 'margin:6px 0 14px'}, 'Live screens of agents in tmux or the background.'),
    ids.length ? h('div.wall', {}, ids.map(i => { const a = S.agents.find(x => x.id === i) || {name: i}; return h('div', {}, h('button.plain', {onclick: () => show(i)}, h('b', {}, a.name)), h('pre', {}, w[i])); })) : h('div.empty', {}, 'No agent here has a screen muster can mirror right now.')];
};
R.activity = async () => {
  const [r, ev, sg, fo] = await Promise.all([api('recap'), api('events?limit=150'), api('suggest'), api('focus')]);
  return [h('h1', {}, 'Activity'), h('h2', {}, 'Today'), h('p', {}, r.text + '.'), r.prompts || r.answers ? h('p.soft', {}, `You sent ${r.prompts} prompts and answered ${r.answers} requests.` + (r.wait_mins ? ` Agents waited ${r.wait_mins} minutes for you.` : '')) : null,
    r.commits.length ? h('ul', {}, r.commits.map(c => h('li', {}, c))) : null,
    fo.length ? [h('h2', {}, 'Your focus today'), h('p', {}, fo.map(f => `${f.name} ${Math.round(f.usd)} min`).join(', '))] : null,
    sg.length ? [h('h2', {}, 'Habits worth automating'), h('table', {}, sg.map(s => h('tr', {}, h('td', {}, h('b', {}, s.title), h('div.soft.small', {}, s.why), h('div.small', {}, s.how)))))] : null,
    h('h2', {}, 'Log'), h('table', {}, ev.map(e => h('tr', {}, h('td.soft.small.num', {style: 'width:1%;white-space:nowrap'}, when(e.ts)), h('td', {}, e.title))))];
};
let q = '';
R.search = async () => {
  const hits = q ? await api('search?q=' + encodeURIComponent(q)) : [];
  const mark = t => t.split(/(\[\[.*?\]\])/).map(p => p.startsWith('[[') ? h('mark', {}, p.slice(2, -2)) : p);
  return [h('h1', {}, 'Search'), h('form.row', {style: 'margin:14px 0', onsubmit: e => { e.preventDefault(); q = e.target.q.value; draw(true); }}, h('input.grow', {name: 'q', value: q, placeholder: 'What you asked, what agents said, what they ran', 'aria-label': 'Search', style: 'flex:1'}), h('button.main', {}, 'Search')),
    q ? hits.length ? h('table', {}, hits.map(x => h('tr', {}, h('td', {}, h('a', {href: '#' + x.session, style: 'color:inherit'}, h('b', {}, x.name)), h('span.soft.small', {}, `  ${{you: 'you', agent: 'agent', command: 'command'}[x.kind]}, ${when(x.ts)}`), h('div', {}, mark(x.text)))))) : h('div.empty', {}, 'Nothing found.') : null];
};
R.settings = async () => {
  const [c, w] = await Promise.all([api('config'), api('wires')]);
  const f = h('form', {onsubmit: async e => {
    e.preventDefault(); const v = n => f.elements[n], n = k => +v(k).value || 0;
    await act(e.submitter, 'config', {ask_hold: v('hold').checked, bind: v('phone').checked ? 'tailnet' : 'local', daily_usd: n('daily'), warn_pct: n('warn'), burn_pct_hour: n('burn'), plan_usd_month: n('plan'),
      autopilot: {on: v('auto').checked, max: n('max'), below_pct: n('below')}, notify: {mac: v('mac').checked, skip_focused: v('skip').checked, ntfy_url: v('ntfy').value.trim(), discord_webhook: v('disc').value.trim(), recap_hour: v('recap').checked ? n('hour') : -1},
      observer: {on: v('obs').checked, allow: v('apps').value.split(',').map(s => s.trim()).filter(Boolean)}, panels: v('panels').value.split('\n').map(l => l.split('=')).filter(p => p.length > 1).map(p => ({name: p[0].trim(), url: p.slice(1).join('=').trim()}))}, 'Saved');
    if (v('phone').checked !== (c.bind === 'tailnet')) toast('Saved. Run muster install again to restart it with this change.');
  }},
    h('h2', {}, 'Answering'), tick('hold', 'Answer permission prompts from here (they stay open in the terminal too)', c.ask_hold), tick('phone', 'Reach it from my phone, through Tailscale only', c.bind === 'tailnet'),
    h('h2', {}, 'Warnings'), h('div.form', {}, field('warn', 'Warn when a limit passes (%)', c.warn_pct, 'number'), field('burn', 'Warn when one agent uses this much of the 5-hour limit per hour (%)', c.burn_pct_hour, 'number'), field('daily', 'Daily budget at API prices ($, 0 for none)', c.daily_usd, 'number'), field('plan', 'What your plan costs a month ($)', c.plan_usd_month, 'number')),
    h('h2', {}, 'Autopilot'), tick('auto', 'Start marked tasks from the queue by itself', c.autopilot.on), h('div.form', {}, field('max', 'Agents at once', c.autopilot.max, 'number'), field('below', 'Only while the 5-hour limit is under (%)', c.autopilot.below_pct, 'number')),
    h('h2', {}, 'Notifications'), tick('mac', 'On this Mac', c.notify.mac), tick('skip', 'Not for the terminal tab I am looking at', c.notify.skip_focused), tick('recap', 'A daily recap', c.notify.recap_hour >= 0),
    h('div.form', {}, field('hour', 'Recap hour (0 to 23)', Math.max(0, c.notify.recap_hour), 'number'), field('ntfy', 'Phone, through ntfy (topic address)', c.notify.ntfy_url || ''), field('disc', 'Discord webhook', c.notify.discord_webhook || '')),
    h('p.soft.small', {}, 'Phone and Discord messages contain the agent name and what it asks, and pass through those services.'),
    h('h2', {}, 'More'), tick('obs', 'Track time in these apps (names only, never the screen)', c.observer.on), h('div.form', {}, field('apps', 'Apps, separated by commas', (c.observer.allow || []).join(', ')), h('label', {}, 'Other local dashboards as tabs, one per line: Name = http://localhost:3000', h('textarea', {name: 'panels', rows: 2, value: (c.panels || []).map(p => p.name + ' = ' + p.url).join('\n')}))),
    h('div', {style: 'margin-top:18px'}, h('button.main', {}, 'Save')));
  return [h('h1', {}, 'Settings'), f, h('h2', {}, 'Connections'), h('table', {}, w.map(x => h('tr', {}, h('td', {}, h('b', {}, x.account)), h('td', {}, x.hooks ? 'Signals connected' : 'Not connected. Run muster install'), h('td', {}, x.limits ? 'Plan usage connected' + (x.seen ? ', read ' + ago(x.seen) + ' ago' : ', no reading yet') : 'No plan usage')))), (S.problems || []).map(p => h('p.flag', {style: 'margin-top:8px'}, p))];
};
const tick = (n, t, v) => h('label.tick', {}, h('input', {type: 'checkbox', name: n, checked: !!v}), t);
const field = (n, t, v, type) => h('label', {}, t, h('input', {name: n, value: v ?? '', type: type || 'text', step: 'any'}));

// ---- dialogs ----

function dialog(title, body, ok, submit) {
  const d = $('#dialog');
  d.replaceChildren(h('form', {onsubmit: async e => { e.preventDefault(); if (await submit(e.target.elements, e.submitter) !== undefined) d.close(); }}, h('h1', {}, title), body, h('div.row', {style: 'justify-content:flex-end'}, h('button', {type: 'button', onclick: () => d.close()}, 'Cancel'), h('button.main', {}, ok))));
  d.showModal();
}
const confirm2 = (text, ok, f) => dialog(text, null, ok, async () => { f(); return true; });
const read = (title, text) => dialog(title, h('pre', {style: 'max-height:60vh'}, text), 'Close', async () => true);
const folders = () => [...new Set(S.agents.map(a => a.cwd).filter(Boolean))];
const folderField = () => [h('label', {}, 'Folder', h('input', {name: 'dir', value: folders()[0] || '~', list: 'folders', required: true})), h('datalist', {id: 'folders'}, folders().map(f => h('option', {value: f})))];
async function startDialog() {
  const mk = (await api('makers')).filter(m => m.found || m.name === 'claude');
  dialog('New agent', [h('label', {}, 'What should it do?', h('textarea', {name: 'prompt', rows: 4, required: true})), folderField(), h('div.form', {style: 'margin:0'},
    h('label', {}, 'Tool', h('select', {name: 'agent'}, mk.map(m => h('option', {value: m.name}, m.label)))), h('label', {}, 'Model (Claude Code)', h('select', {name: 'model'}, [['', 'Your default'], ['opus', 'Opus'], ['sonnet', 'Sonnet'], ['haiku', 'Haiku']].map(([v, t]) => h('option', {value: v}, t)))))],
    'Start', (f, b) => act(b, 'start', {prompt: f.prompt.value, dir: f.dir.value, agent: f.agent.value, model: f.model.value}, 'Started'));
}
const taskDialog = () => dialog('Add a task', [field('title', 'Task'), h('label', {}, 'Details', h('textarea', {name: 'detail', rows: 3})), folderField(), tick('auto', 'Autopilot may start this', false)], 'Add', (f, b) => act(b, 'tasks', {title: f.title.value, detail: f.detail.value, dir: f.dir.value, auto: f.auto.checked}, 'Added', () => draw(true)));
const crewDialog = () => dialog('New crew', [h('label', {}, 'Task', h('textarea', {name: 'task', rows: 4, required: true})), folderField(), h('label', {}, 'Size', h('select', {name: 'size'}, [['', 'Let muster choose'], ['solo', 'Solo: executor'], ['pair', 'Pair: executor, reviewer'], ['team', 'Team: planner, executor, verifier, reviewer']].map(([v, t]) => h('option', {value: v}, t)))), tick('auto', 'Start each role as soon as the last one hands over', false)], 'Lay it out', (f, b) => act(b, 'crews', {task: f.task.value, dir: f.dir.value, size: f.size.value, auto: f.auto.checked}, 'Ready. Start the first role when you like', () => draw(true)));
const jobDialog = () => dialog('Add an application', [field('company', 'Company'), field('role', 'Role'), field('url', 'Link'), field('location', 'Location'), field('follow', 'Follow up on', '', 'date')], 'Add', (f, b) => act(b, 'jobs', {company: f.company.value, role: f.role.value, url: f.url.value, location: f.location.value, follow: fromDate(f.follow.value)}, 'Added', () => draw(true)));
const serviceDialog = s => dialog(s.id ? 'Edit ' + s.name : 'Add a subscription', [field('name', 'Name', s.name), h('div.form', {style: 'margin:0'}, field('usd', 'Price ($)', s.usd, 'number'), h('label', {}, 'Every', h('select', {name: 'cycle'}, ['month', 'year', 'once'].map(c => h('option', {selected: c === s.cycle}, c)))), field('renews', 'Renews', dateVal(s.renews), 'date'), field('trial', 'Trial ends', dateVal(s.trial_ends), 'date'), field('credits', 'Credit left ($)', s.credits, 'number'))], 'Save', (f, b) => act(b, 'services', {id: s.id || '', name: f.name.value, usd: +f.usd.value || 0, cycle: f.cycle.value, renews: fromDate(f.renews.value), trial_ends: fromDate(f.trial.value), credits: f.credits.value === '' ? null : +f.credits.value, note: s.note || '', source: s.source || 'you'}, 'Saved', () => draw(true)));

// ---- one agent ----

const TABS = ['Timeline', 'Changes', 'Files', 'Screen', 'Checklist', 'Details'];
let replay = null, steps = [], dir = '';
function show(id) { location.hash = id; }
function openDrawer(id) {
  openId = id; tab = 'Timeline'; replay = null; steps = []; dir = '';
  const d = $('#drawer'); d.hidden = false;
  const box = h('textarea', {placeholder: 'Message this agent', 'aria-label': 'Message', value: drafts[id] || '', oninput: e => drafts[id] = e.target.value, onkeydown: e => { if (e.key === 'Enter' && (e.metaKey || e.ctrlKey)) go(); }});
  const btn = h('button.main', {onclick: () => go()}, 'Send');
  const go = () => box.value.trim() && act(btn, `agents/${id}/send`, {text: box.value}, 'Sent', () => { box.value = drafts[id] = ''; });
  d.replaceChildren(h('header', {id: 'dhead'}), h('div', {id: 'body'}), h('div', {id: 'say'}, h('div.row', {style: 'flex-wrap:nowrap;align-items:flex-end'}, h('div.grow', {}, box), btn), h('div.row', {id: 'acts', style: 'margin-top:8px'})));
  drawHead(); drawBody();
}
function closeDrawer() { openId = null; $('#drawer').hidden = true; clearInterval(replay); if (!PAGES.some(p => '#' + p[0] === location.hash)) history.replaceState(null, '', '#' + page); }
let headSig = '';
function drawHead(force) {
  const a = S && S.agents.find(x => x.id === openId), hd = $('#dhead');
  if (!hd) return;
  if (!a) { hd.replaceChildren(h('div.row', {}, h('h1.grow', {}, 'Older session'), h('button.plain', {onclick: closeDrawer}, 'Close'))); $('#body').replaceChildren(h('p.soft', {}, 'This one is more than a day old, so only its cost and search results are kept here.')); $('#say').hidden = true; return; }
  const sig = JSON.stringify([a.ask, a.state, a.step, a.progress, a.flags, tab, a.reach]);
  if (!force && (sig === headSig || (hd.contains(document.activeElement) && document.activeElement.tagName === 'INPUT'))) return;
  headSig = sig;
  fill(hd, h('div.row', {}, h('h1.grow.cut', {}, a.name), h('button.plain', {onclick: closeDrawer}, 'Close')),
    h('p.soft.small', {}, [a.provider, a.model, a.project, a.branch, `$${a.usd.toFixed(2)} at API prices`, a.share_5h >= .05 ? share(a.share_5h) + ' of 5-hour limit' : ''].filter(Boolean).join(' · ')),
    a.ask ? h('div.ask', {style: 'margin:12px 0 0'}, askBox(a)) : h('p', {style: 'margin-top:8px'}, a.state === 'working' ? a.step : a.reason), a.state === 'working' ? progBits(a.progress) : null, (a.flags || []).map(f => h('p.flag', {}, f.text)),
    h('div.tabs', {role: 'tablist'}, TABS.map(t => h('button', {role: 'tab', 'aria-selected': '' + (t === tab), onclick: () => { tab = t; clearInterval(replay); replay = null; drawHead(true); drawBody(); }}, t))));
  const p = `agents/${a.id}/`;
  $('#acts').replaceChildren(...[a.state === 'working' && ['tmux', 'attach'].includes(a.reach) ? h('button.plain', {onclick: e => act(e.target, p + 'interrupt', {}, 'Interrupted. It keeps its place')}, 'Interrupt') : null,
    h('button.plain', {onclick: e => act(e.target, p + 'open', {}, 'Opened')}, 'Open on the Mac'), !a.live && a.provider === 'claude' ? h('button.plain', {onclick: e => act(e.target, p + 'resume', {}, 'Resumed')}, 'Resume') : null,
    a.live ? h('button.plain.danger', {onclick: () => confirm2(`Stop ${a.name}? The conversation is kept, so you can resume it.`, 'Stop it', () => act(null, p + 'stop', {}, 'Stopped'))}, 'Stop') : null].filter(Boolean));
}
const stepRow = s => h('div.step.' + s.kind + (s.sub ? '.sub' : '') + (s.kind === 'tool' && !s.ok ? '.fail' : ''), {}, h('time', {}, new Date(s.ts).toLocaleTimeString([], {hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false})), h('div', {}, (s.kind === 'prompt' ? 'You: ' : s.kind === 'error' ? 'Failed: ' : '') + s.text + (s.secs > 1 ? `  (${s.secs}s)` : '')));
async function drawBody(quiet) {
  const a = S && S.agents.find(x => x.id === openId), b = $('#body'), t = tab, id = openId;
  if (!a || !b) return;
  const put = (...x) => { if (t === tab && id === openId) b.replaceChildren(...x.flat(3).filter(Boolean)); };
  const p = `agents/${a.id}/`;
  try {
    if (t === 'Timeline') {
      if (replay) return;
      const st = await api(p + 'timeline'), low = b.scrollTop + b.clientHeight > b.scrollHeight - 60 || !quiet;
      if (quiet && st.length === steps.length && st.length && st[st.length - 1].secs === steps[steps.length - 1].secs) return;
      steps = st;
      const list = h('div', {}, st.map(stepRow));
      const play = () => { let i = 0; clearInterval(replay); list.replaceChildren(); btn.textContent = 'Stop replay'; replay = setInterval(() => { if (i >= steps.length) return done(); list.append(stepRow(steps[i++])); b.scrollTop = b.scrollHeight; }, Math.max(30, Math.min(400, 15000 / steps.length))); };
      const done = () => { clearInterval(replay); replay = null; btn.textContent = 'Replay'; list.replaceChildren(...steps.map(stepRow)); };
      const btn = h('button.small', {onclick: () => replay ? done() : play()}, 'Replay');
      put(st.length ? [h('div.right', {style: 'position:sticky;top:0'}, btn), list] : h('p.soft', {}, 'Nothing yet.'));
      if (low) b.scrollTop = b.scrollHeight;
    } else if (t === 'Changes') {
      if (quiet) return;
      const d = (await api(p + 'diff')).text;
      put(d ? h('pre.diff', {style: 'max-height:none'}, d.split('\n').map(l => h('span' + (l.startsWith('diff ') ? '.f' : l.startsWith('@@') ? '.h' : l.startsWith('+') ? '.a' : l.startsWith('-') ? '.d' : ''), {}, l || ' '))) : h('p.soft', {}, 'No uncommitted changes.'));
    } else if (t === 'Files') {
      if (quiet) return;
      const fs = await api(p + 'files?path=' + encodeURIComponent(dir)), up = dir.split('/').slice(0, -1).join('/');
      put(h('p.mono.soft', {}, a.cwd + (dir ? '/' + dir : '')), dir ? h('button.plain', {onclick: () => { dir = up; drawBody(); }}, 'Up') : null, fs.map(f => h('div', {}, h('button.plain', {style: 'color:var(--ink)', onclick: async () => {
        const path = dir ? dir + '/' + f.name : f.name; if (f.dir) { dir = path; return drawBody(); }
        try { const x = await api(p + 'file?path=' + encodeURIComponent(path)); put(h('button.plain', {onclick: () => drawBody()}, 'Back'), h('p.mono', {}, path), h('pre', {style: 'max-height:none'}, x.text)); } catch (e) { toast(e.message, true); }
      }}, f.name + (f.dir ? '/' : '')))));
    } else if (t === 'Screen') {
      const s = (await api(p + 'pane')).text;
      put(h('pre', {style: 'white-space:pre;max-height:none;font-size:11px'}, s), h('p.soft.small', {}, 'This is its real screen. These keys go straight to it.'), h('div.row', {}, ['1', '2', '3', 'up', 'down', 'enter', 'tab', 'escape'].map(k => h('button', {onclick: e => act(e.target, p + 'key', {key: k}, 'Pressed ' + k, () => drawBody(true))}, k))));
    } else if (t === 'Checklist') {
      put((a.checklist || []).length ? a.checklist.map(i => h('p', {style: 'padding:5px 0'}, {completed: '✓ ', in_progress: '◐ '}[i.state] || '○ ', i.state === 'completed' ? h('span.soft', {}, i.text) : i.text)) : h('p.soft', {}, "This agent isn't keeping a checklist."));
    } else {
      const cmd = await api(p + 'command'), kv = [['Folder', a.cwd], ['Login', a.account], ['Started', when(a.started)], ['Tokens', num(a.tokens)], ['Memory used', Math.round(a.ctx_pct || 0) + '%'], ['Share of 5-hour limit', share(a.share_5h) || 'under 0.1%'], ['Share of weekly limit', share(a.share_7d) || 'under 0.1%'], ['Step into it', cmd.text]];
      put(h('table', {}, kv.map(([k, v]) => h('tr', {}, h('td.soft', {}, k), h('td', {style: 'overflow-wrap:anywhere'}, v)))), (a.subs || []).length ? [h('h2', {}, 'Subagents'), h('table', {}, a.subs.map(s => h('tr', {}, h('td', {}, s.name || s.id), h('td.soft', {}, s.live ? 'running' : 'done'), h('td.right', {}, usd(s.usd)))))] : null, (a.files || []).length ? [h('h2', {}, 'Files it changed'), a.files.map(f => h('p.mono', {}, f))] : null);
    }
  } catch (e) { put(h('p.soft', {}, e.message)); }
}

// ---- keeping current ----

let sig = '', drawing = 0;
const typing = () => { const e = document.activeElement; return $('#page').contains(e) && ['INPUT', 'TEXTAREA', 'SELECT'].includes(e.tagName); };
async function draw(force) {
  if (!S) return;
  nav(); top(); drawBar();
  if (offline) $('#top').prepend(h('div.alert.bad', {style: 'width:100%'}, 'Lost touch with muster. Showing the last thing it said.'));
  if (openId) drawHead();
  if (!force && (typing() || $('#page').matches(':has(pre:hover)'))) return;
  if (!force && page !== 'agents') return;
  const me = ++drawing, name = page;
  if (page === 'agents') { // redraw only when something a person can see has changed
    const s = JSON.stringify([S.agents.map(a => [a.id, a.name, a.state, a.reason, a.step, a.progress, a.flags, a.ask, a.last_text, Math.round(a.share_5h * 10)]), S.alerts, Math.floor(Date.now() / 15000)]);
    if (!force && s === sig) return;
    sig = s;
  }
  try {
    const panel = (S.panels || []).find(p => 'panel:' + p.name === page);
    const x = panel ? [h('iframe', {src: panel.url, title: panel.name, sandbox: 'allow-scripts allow-forms allow-same-origin'})] : S.ready || page !== 'agents' ? await R[page]() : [h('div.empty', {}, "Reading your agents' history…")];
    if (me === drawing && name === page) $('#page').replaceChildren(...x.flat(9).filter(Boolean));
  } catch (e) { if (me === drawing) $('#page').replaceChildren(h('div.empty', {}, e.message)); }
}
function route() {
  const k = decodeURIComponent(location.hash.slice(1)) || 'agents';
  if (R[k] || k.startsWith('panel:')) { if (openId) closeDrawer(); page = k; $('#nav').classList.remove('all'); $('#page').replaceChildren(h('div.empty', {}, 'Loading…')); draw(true); scrollTo(0, 0); }
  else { if (!$('#page').children.length) draw(true); openDrawer(k); }
}
addEventListener('hashchange', route);
addEventListener('keydown', e => {
  if (e.key === 'Escape' && openId && !$('#dialog').open) return closeDrawer();
  if (e.metaKey || e.ctrlKey || e.altKey || /INPUT|TEXTAREA|SELECT/.test(e.target.tagName) || $('#dialog').open) return;
  if (e.key === '/') { e.preventDefault(); location.hash = 'search'; } else if (e.key === '@') { e.preventDefault(); if ($('#bar').hidden) location.hash = 'agents'; setTimeout(() => { $('#say-all').value = '@'; $('#say-all').focus(); drawBar(); }, 50); } else if (e.key === 'n') { e.preventDefault(); startDialog(); } else if (+e.key >= 1 && +e.key <= 9) location.hash = PAGES[e.key - 1][0];
});
setInterval(() => { if (document.hidden) return; if (openId) drawBody(true); if (page === 'wall' || page === 'machine') draw(true); }, 3000);
(async () => {
  try { S = await api('state'); } catch (e) { return; }
  route();
  const es = new EventSource('/api/stream');
  es.onmessage = e => { S = JSON.parse(e.data); offline = false; draw(); };
  es.onerror = () => { offline = true; draw(); };
})();
