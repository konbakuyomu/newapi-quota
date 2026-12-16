import {api, byId, clock, dayKey, dayTitle, el, kindNames, loginNeeded, meter, moment, money, onAccountChange, stamp, tally, zoneName} from './common.js';

const lines = byId('lines'), button = byId('refresh');
let unit = 500000, zone = 'UTC', now = Date.now(), oldest = 0, lastDay = '', busy = false;

const usd = v => money(v, unit);
const at = value => moment(value, zone, now);

// One window per category: what is left, how much of it is gone, and when it changes next.
function win(c) {
  const t = tally(c.share, c.balance, c.used, c.carry, c.expired);
  const foot = [];
  if (c.expired) foot.push('已在 ' + at(c.period_end) + ' 到期');
  else if (c.period === 'none') foot.push(c.period_end ? at(c.period_end) + ' 到期' : '长期有效');
  else if (c.carry) foot.push(at(c.period_end) + ' 再发 ' + usd(c.share) + '，没用完的留到下一期');
  else foot.push(at(c.period_end) + ' 重置为 ' + usd(c.share));
  if (c.in_flight > 0) foot.push('有 ' + c.in_flight + ' 个请求进行中，结束后按实际用量扣');
  return el('section', {class: 'win' + (t.state ? ' is-' + t.state : '')}, [
    el('div', {class: 'win-top'}, [el('h3', {class: 'win-title'}, c.name), stamp(t.state, t.word)]),
    el('div', {class: 'win-figs num'}, [
      el('span', {class: 'win-lead'}, '剩'),
      el('b', {class: 'win-left'}, usd(t.left)),
      t.whole > 0 ? el('span', {class: 'win-used'}, '已用 ' + usd(t.spent) + ' / ' + usd(t.whole)) : '',
    ]),
    t.whole > 0 ? meter(t.spent / t.whole, t.state, c.name + '已用 ' + Math.round(100 * t.spent / t.whole) + '%') : '',
    ...foot.map(text => el('p', {class: 'win-foot'}, text)),
  ]);
}

// The headline answers "can I use it now", leading with whatever is refused first.
function verdict(list) {
  if (!list.length) return ['', '还没有额度', '管理员给你发放之后，会显示在这里。'];
  const read = list.map(c => ({c, ...tally(c.share, c.balance, c.used, c.carry, c.expired)}));
  const over = read.filter(r => r.state === 'over'), warn = read.filter(r => r.state === 'warn');
  const name = rows => rows.length === 1 && list.length > 1 ? '「' + rows[0].c.name + '」' : rows.length === list.length ? '额度' : rows.length + ' 项额度';
  if (over.length) {
    const word = over.every(r => r.c.expired) ? '已到期' : list.length > 1 && over.length === list.length ? '都用完了' : '用完了';
    if (over.length < list.length) return ['over', name(over) + word, '其余的可以照常使用。'];
    const back = over.filter(r => r.c.period !== 'none').map(r => r.c.period_end).sort()[0];
    return ['over', name(over) + word, back ? at(back) + ' 恢复。' : '需要更多额度，请联系管理员。'];
  }
  if (warn.length) return ['warn', name(warn) + '快用完了', warn.length === 1 ? '还剩 ' + usd(warn[0].left) + '。' : ''];
  return ['', '现在可以使用', ''];
}

// One line per use, grant or change, newest first, grouped by day.
function line(e) {
  const usage = e.kind === 'usage';
  const what = [];
  if (e.model) what.push(el('span', {class: 'line-model'}, e.model));
  if (!usage || !e.model) what.push(el('span', {class: 'line-word'}, kindNames[e.kind] || e.kind));
  const meta = [e.category];
  if ((e.kind === 'adjust' || e.kind === 'reset') && e.note) meta.push(e.note);
  what.push(el('span', {class: 'line-meta'}, meta.join(' · ')));
  return el('div', {class: 'line'}, [
    el('span', {class: 'line-time num'}, clock(e.at, zone)),
    el('span', {class: 'line-what'}, what),
    el('span', {class: 'line-amt num'}, usage ? usd(-e.amount) : (e.amount > 0 ? '+' : '') + usd(e.amount)),
  ]);
}

async function history(before) {
  const doc = await api('api/me/entries' + (before ? '?before=' + before : ''));
  if (!before) { lines.replaceChildren(); lastDay = ''; }
  for (const e of doc.entries) {
    const day = dayKey(e.at, zone);
    if (day !== lastDay) {
      lastDay = day;
      lines.append(el('div', {class: 'day'}, el('h3', null, dayTitle(e.at, zone, now))));
    }
    lines.append(line(e));
  }
  if (doc.entries.length) oldest = doc.entries[doc.entries.length - 1].id;
  if (!lines.childElementCount) lines.append(el('p', {class: 'lines-empty'}, '还没有记录'));
  byId('more').hidden = doc.entries.length < 50;
}

function show(doc) {
  const list = doc.categories;
  byId('who').textContent = doc.user.display_name || doc.user.username;
  byId('admin').hidden = !doc.admin;
  const [state, title, detail] = verdict(list);
  byId('verdict').className = 'verdict' + (state ? ' is-' + state : '');
  byId('verdict-title').textContent = title;
  byId('verdict-detail').textContent = detail;
  byId('windows').replaceChildren(...list.map(win));
  byId('windows').hidden = !list.length;
  byId('sum').hidden = list.length < 2;
  byId('total').textContent = usd(list.reduce((sum, c) => sum + (c.expired ? 0 : c.balance), 0));
  byId('fine').hidden = doc.admin; // an administrator's wallet usually holds other money too
  byId('synced').textContent = '更新于 ' + clock(doc.now, zone);
  byId('scope').textContent = '时间为' + zoneName(zone);
  byId('gate').hidden = true;
  byId('desk').hidden = false;
}

// gate replaces the page with one slip: loading, sign-in, or what went wrong.
function gate(message, login) {
  byId('desk').hidden = true;
  byId('gate').hidden = false;
  byId('note').textContent = message;
  byId('login').hidden = !login;
}

async function refresh() {
  if (busy) return;
  busy = true;
  button.disabled = true;
  button.classList.add('is-syncing');
  try {
    const doc = await api('api/me');
    unit = doc.unit; zone = doc.zone; now = doc.now;
    show(doc);
    await history(0);
  } catch (e) {
    if (e === loginNeeded) gate('登录 New API 之后，就能看到自己的额度。', true);
    else if (byId('desk').hidden) gate(e.message || '暂时查不到，请稍后再试。', false);
    else byId('synced').textContent = '没有刷新成功：' + (e.message || '请稍后再试');
  } finally {
    busy = false;
    button.disabled = false;
    button.classList.remove('is-syncing');
  }
}

button.addEventListener('click', refresh);
byId('more').addEventListener('click', () => history(oldest).catch(e => { byId('synced').textContent = '没有读到更早的记录：' + (e.message || '请稍后再试'); }));
onAccountChange(() => { gate('正在核对当前账号…', false); refresh(); });
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
refresh();
