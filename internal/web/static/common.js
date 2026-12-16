// Shared by the member page and the administrator page.
//
// The visitor is whoever is signed in to New API in this browser. The pages get a short-lived
// dashboard access token the way New API's own pages do (POST /api/user/auth/refresh with the
// HttpOnly refresh cookie, under the same Web Lock), keep it in memory only, and send it to the
// quota service, which asks New API whose it is.

export const loginNeeded = Symbol('login');

let auth = null; // {sid, token, until, user}
const listeners = [];
const seconds = () => Math.floor(Date.now() / 1000);
const sleep = ms => new Promise(done => setTimeout(done, ms));

async function rotate() {
  const delays = [80, 200, 500];
  let mismatched = false;
  for (;;) {
    const headers = {'Cache-Control': 'no-cache, no-store'};
    if (auth) headers['X-Auth-Session'] = auth.sid;
    const r = await fetch('/api/user/auth/refresh', {
      method: 'POST', cache: 'no-store', credentials: 'same-origin', redirect: 'error', headers,
      signal: AbortSignal.timeout(10000),
    });
    if (r.status === 401 || r.status === 403) throw loginNeeded;
    // New API allows a limited number of sign-ins and session renewals per address (20 in 20 minutes by default).
    if (r.status === 429) throw Error('刷新得太频繁了，请过几分钟再打开这个页面');
    let doc = null;
    try { doc = await r.json(); } catch {}
    if (r.status === 409 && doc?.code === 'AUTH_REFRESH_RACE' && delays.length) {
      await sleep(delays.shift()); // another tab is rotating the same cookie
      continue;
    }
    if (r.status === 409 && doc?.code === 'AUTH_SESSION_MISMATCH' && !mismatched) {
      mismatched = true; // someone else signed in here since: take the session the cookie names
      auth = null;
      continue;
    }
    const d = doc?.data;
    if (!r.ok || doc?.success !== true || d?.token_type !== 'Bearer' || typeof d.access_token !== 'string' ||
        !d.session?.sid || !Number.isInteger(d.user?.id) || !(d.access_expires_at > seconds())) {
      throw Error('暂时无法确认登录状态');
    }
    return {sid: d.session.sid, token: d.access_token, until: d.access_expires_at, user: d.user};
  }
}

async function session() {
  if (auth && auth.until > seconds() + 60) return auth;
  auth = await (navigator.locks
    ? navigator.locks.request('new-api:auth-refresh', {mode: 'exclusive'}, rotate)
    : rotate());
  return auth;
}

// api calls the quota service as the signed-in visitor. path is relative to the page.
export async function api(path, {method = 'GET', body} = {}) {
  const s = await session();
  const r = await fetch(path, {
    method, cache: 'no-store', credentials: 'omit', redirect: 'error',
    headers: body === undefined ? {Authorization: 'Bearer ' + s.token}
      : {Authorization: 'Bearer ' + s.token, 'Content-Type': 'application/json'},
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: AbortSignal.timeout(20000),
  });
  if (r.status === 401) { auth = null; throw loginNeeded; }
  let doc = null;
  try { doc = await r.json(); } catch {}
  if (!r.ok) throw Error(doc?.error || '额度服务暂时不可用（' + r.status + '）');
  return doc;
}

// onAccountChange runs fn when another tab signs out or signs in as someone else.
export function onAccountChange(fn) { listeners.push(fn); }

function received(data) {
  if (!data?.sid || !data.kind) return;
  if ((data.kind === 'signed_out' && (!auth || auth.sid === data.sid)) ||
      (data.kind === 'authenticated' && auth?.sid !== data.sid)) {
    auth = null;
    for (const fn of listeners) fn();
  }
}
if (typeof BroadcastChannel !== 'undefined') {
  new BroadcastChannel('new-api:auth-session').onmessage = e => received(e.data);
}
addEventListener('storage', e => {
  if (e.key === 'new-api:auth-session:event' && e.newValue) {
    try { received(JSON.parse(e.newValue)); } catch {}
  }
});

// el builds an element: el('td', {class: 'num'}, '12') or el('tr', null, [td1, td2]).
export function el(tag, attrs, children) {
  const node = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs || {})) {
    if (v === false || v == null) continue;
    if (k === 'class') node.className = v;
    else if (k.startsWith('on')) node.addEventListener(k.slice(2), v);
    else if (v === true) node.setAttribute(k, '');
    else node.setAttribute(k, v);
  }
  for (const c of [].concat(children ?? [])) node.append(c);
  return node;
}

export const byId = id => document.getElementById(id);

// money shows quota units as US dollars; small amounts keep more digits.
export function money(units, unit) {
  const v = units / unit, abs = Math.abs(v);
  const digits = abs === 0 || abs >= 1 ? 2 : abs >= 0.01 ? 3 : 4;
  return (v < 0 ? '−$' : '$') + abs.toLocaleString('en-US', {minimumFractionDigits: 2, maximumFractionDigits: digits});
}

// units reads a dollar amount typed by a person; null when it is not a number.
export function units(text, unit) {
  const v = Number(String(text).trim());
  return String(text).trim() === '' || !Number.isFinite(v) ? null : Math.round(v * unit);
}

// when shows an instant in the service's time zone, for tables: 2026-01-02 00:00.
export function when(value, zone, withSeconds) {
  if (!value) return '';
  return new Date(value).toLocaleString('sv-SE', {timeZone: zone}).slice(0, withSeconds ? 19 : 16);
}

const formats = new Map();
const weekdays = {Mon: '周一', Tue: '周二', Wed: '周三', Thu: '周四', Fri: '周五', Sat: '周六', Sun: '周日'};

// fields splits an instant into the calendar fields of the service's time zone.
function fields(value, zone) {
  let format = formats.get(zone);
  if (!format) {
    formats.set(zone, format = new Intl.DateTimeFormat('en-US', {
      timeZone: zone, year: 'numeric', month: 'numeric', day: 'numeric', weekday: 'short',
      hour: '2-digit', minute: '2-digit', hourCycle: 'h23',
    }));
  }
  const out = {};
  for (const part of format.formatToParts(new Date(value))) out[part.type] = part.value;
  return out;
}

// clock is the time of day: 21:59.
export function clock(value, zone) {
  const f = fields(value, zone);
  return f.hour + ':' + f.minute;
}

// moment says an instant the way a person would: 1 月 2 日 00:00, with the year when it is far from now.
export function moment(value, zone, now) {
  const f = fields(value, zone);
  const far = Math.abs(new Date(value) - new Date(now)) > 180 * 86400000;
  return (far ? f.year + ' 年 ' : '') + f.month + ' 月 ' + f.day + ' 日 ' + f.hour + ':' + f.minute;
}

// dayKey groups instants by calendar day; dayTitle names that day.
export function dayKey(value, zone) {
  const f = fields(value, zone);
  return f.year + '-' + f.month + '-' + f.day;
}
export function dayTitle(value, zone, now) {
  const f = fields(value, zone), key = dayKey(value, zone);
  const date = f.month + ' 月 ' + f.day + ' 日';
  if (key === dayKey(now, zone)) return '今天 · ' + date;
  if (key === dayKey(new Date(now) - 86400000, zone)) return '昨天 · ' + date;
  return (f.year === fields(now, zone).year ? '' : f.year + ' 年 ') + date + ' ' + weekdays[f.weekday];
}

export const zoneName = zone => zone === 'Asia/Shanghai' ? '北京时间' : zone;

export const periodNames = {none: '一次性', day: '每天', week: '每周', month: '每月'};
export const kindNames = {opening: '开通', grant: '发放', adjust: '调整', reset: '清零', usage: '使用', refund: '退款'};

// tally reads a share: what is left, what it has used, out of how much, and where that puts it.
// A share that carries its balance over holds more than one grant, so only this period's use counts
// there; otherwise whatever is missing from the share counts, which also covers what was used before
// this service took the share over. state is 'over' when a request would be refused right now
// (nothing left, or expired), 'warn' when a tenth or less is left, '' otherwise.
export function tally(share, balance, used, carry, expired) {
  const left = expired ? 0 : balance;
  const spent = Math.max(used, carry ? 0 : share - balance, 0);
  const whole = Math.max(share, spent + Math.max(left, 0));
  const state = expired || left <= 0 ? 'over' : whole > 0 && left * 10 <= whole ? 'warn' : '';
  const word = expired ? '已到期' : state === 'over' ? '已用完' : state === 'warn' ? '快用完了' : '正常';
  return {left, spent, whole, state, word};
}

// stamp prints a state as words; anything but the plain one is outlined in its colour.
export function stamp(state, word) {
  return el('b', {class: 'state' + (state ? ' is-' + state : '')}, word);
}

// meter is a 5px bar filled to a fraction between 0 and 1.
export function meter(fraction, state, label) {
  const fill = el('span');
  fill.style.setProperty('--p', Math.round(Math.max(0, Math.min(1, fraction)) * 1000) / 10 + '%');
  return el('span', {class: 'meter' + (state ? ' is-' + state : ''), role: 'img', 'aria-label': label}, fill);
}

// arm makes a button that removes something ask first: the first click turns it into the question,
// a second click within four seconds runs it.
export function arm(button, question, run) {
  const idle = button.textContent;
  let timer = 0;
  const disarm = () => {
    clearTimeout(timer);
    timer = 0;
    button.textContent = idle;
    button.classList.remove('is-armed');
  };
  button.addEventListener('click', () => {
    if (timer) { disarm(); run(); return; }
    button.textContent = question;
    button.classList.add('is-armed');
    timer = setTimeout(disarm, 4000);
  });
  return button;
}
