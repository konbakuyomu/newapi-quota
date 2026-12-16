import {api, byId, el, kindNames, loginNeeded, money, onAccountChange, periodNames, when} from './common.js';

const note = byId('note'), cards = byId('cards'), rows = byId('entries');
let unit = 500000, zone = 'UTC', oldest = 0, busy = false;

function card(c) {
  const out = el('article', {class: 'card'});
  out.append(el('div', {class: 'name'}, [c.name, el('span', {class: 'tag'}, periodNames[c.period] + (c.period !== 'none' && c.carry ? ' · 结转' : ''))]));
  out.append(el('div', {class: 'balance' + (c.balance <= 0 || c.expired ? ' empty' : '')}, money(c.expired ? 0 : c.balance, unit)));
  if (c.share > 0) {
    const bar = el('progress', {max: c.share, value: Math.max(0, Math.min(c.balance, c.share))});
    bar.setAttribute('aria-label', c.name + ' 剩余');
    out.append(bar);
  }
  const list = el('dl');
  const line = (k, v) => list.append(el('dt', null, k), el('dd', null, v));
  line(c.period === 'none' ? '发放额度' : periodNames[c.period] + '发放', money(c.share, unit));
  line(c.period === 'none' ? '已使用' : '本期已使用', money(c.used, unit));
  if (c.period !== 'none') line(c.carry ? '下次发放（余额结转）' : '下次重置', when(c.period_end, zone));
  else if (c.period_end) line('有效期至', when(c.period_end, zone));
  out.append(list);
  let hint = '';
  if (c.expired) hint = '这个分类的额度已到期。';
  else if (c.balance <= 0) hint = c.period === 'none' ? '额度已用完。' : '本期额度已用完，' + when(c.period_end, zone) + ' 之后恢复。';
  else if (c.in_flight > 0) hint = '有 ' + c.in_flight + ' 个请求正在进行，结束后按实际用量扣除。';
  if (hint) out.append(el('p', {class: 'hint'}, hint));
  return out;
}

function entryRow(e) {
  return el('tr', null, [
    el('td', {class: 'time'}, when(e.at, zone, true)),
    el('td', null, e.category),
    el('td', null, kindNames[e.kind] || e.kind),
    el('td', {class: 'dim'}, e.model || e.note || ''),
    el('td', {class: 'num ' + (e.amount < 0 ? '' : 'good')}, (e.amount > 0 ? '+' : '') + money(e.amount, unit)),
    el('td', {class: 'num'}, money(e.balance, unit)),
  ]);
}

async function history(before) {
  const doc = await api('api/me/entries' + (before ? '?before=' + before : ''));
  if (!before) rows.replaceChildren();
  for (const e of doc.entries) rows.append(entryRow(e));
  if (doc.entries.length) oldest = doc.entries[doc.entries.length - 1].id;
  if (!rows.childElementCount) rows.append(el('tr', null, el('td', {class: 'empty', colspan: 6}, '还没有记录')));
  byId('more').hidden = doc.entries.length < 50;
}

function clear(message, login) {
  cards.replaceChildren();
  rows.replaceChildren();
  byId('history').hidden = true;
  byId('who').textContent = '';
  byId('admin').hidden = true;
  byId('login').hidden = !login;
  note.textContent = message;
  note.hidden = false;
}

async function refresh() {
  if (busy) return;
  busy = true;
  byId('refresh').disabled = true;
  try {
    const doc = await api('api/me');
    unit = doc.unit; zone = doc.zone;
    byId('who').textContent = doc.user.display_name || doc.user.username;
    byId('admin').hidden = !doc.admin;
    byId('login').hidden = true;
    cards.replaceChildren(...doc.categories.map(card));
    note.hidden = doc.categories.length > 0;
    note.textContent = doc.categories.length ? '' : '管理员还没有给你发放额度。';
    byId('updated').textContent = '更新于 ' + when(doc.now, zone, true);
    byId('history').hidden = false;
    await history(0);
  } catch (e) {
    if (e === loginNeeded) clear('请先登录 New API，再查看自己的额度。', true);
    else clear(e.message || '暂时无法查询额度，请稍后刷新。', false);
  } finally {
    busy = false;
    byId('refresh').disabled = false;
  }
}

byId('refresh').addEventListener('click', refresh);
byId('more').addEventListener('click', () => history(oldest).catch(e => { note.hidden = false; note.textContent = e.message || '读取失败'; }));
onAccountChange(() => { clear('正在核对当前账号…', false); refresh(); });
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
refresh();
