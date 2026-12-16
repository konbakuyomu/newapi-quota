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

// Inside New API's own page (a custom menu entry shows this page in a frame) follow its light or dark theme.
if (parent !== window) {
  try {
    const root = parent.document.documentElement;
    const sync = () => {
      document.documentElement.dataset.theme =
        root.classList.contains('dark') ? 'dark' : root.classList.contains('light') ? 'light' : '';
    };
    sync();
    new MutationObserver(sync).observe(root, {attributes: true, attributeFilter: ['class']});
  } catch {}
}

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

// when shows an instant in the service's time zone.
export function when(value, zone, withSeconds) {
  if (!value) return '';
  return new Date(value).toLocaleString('sv-SE', {timeZone: zone}).slice(0, withSeconds ? 19 : 16);
}

export const periodNames = {none: '一次性', day: '每天', week: '每周', month: '每月'};
export const kindNames = {opening: '开户', grant: '周期发放', adjust: '管理员调整', reset: '清零', usage: '使用', refund: '退款'};
