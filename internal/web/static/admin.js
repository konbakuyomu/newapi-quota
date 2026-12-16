import {api, byId, el, kindNames, loginNeeded, money, onAccountChange, periodNames, units, when} from './common.js';

const note = byId('note');
let data = null, unit = 500000, zone = 'UTC', busy = false;
let members = new Map(), channels = new Map();

const usd = v => money(v, unit);
const memberName = id => {
  const m = members.get(id);
  return m ? (m.display_name || m.username) + '（' + m.username + ' #' + id + '）' : '用户 #' + id;
};
const channelName = id => '#' + id + (channels.has(id) ? ' ' + channels.get(id).name : '（已不存在）');
const localInput = value => value ? when(value, zone).replace(' ', 'T') : '';

function clear(message, login) {
  for (const id of ['alerts', 'categories', 'wallet-rows']) byId(id).replaceChildren();
  byId('wallets').hidden = true;
  byId('new-category').hidden = true;
  byId('who').textContent = '';
  byId('foot').textContent = '';
  byId('login').hidden = !login;
  note.textContent = message;
  note.className = 'note';
  note.hidden = false;
}

async function refresh() {
  if (busy) return;
  busy = true;
  byId('refresh').disabled = true;
  try {
    data = await api('api/admin/overview');
    unit = data.unit; zone = data.zone;
    members = new Map(data.members.map(m => [m.id, m]));
    channels = new Map(data.channels.map(c => [c.id, c]));
    render();
  } catch (e) {
    if (e === loginNeeded) clear('请先用管理员账号登录 New API。', true);
    else clear(e.message || '暂时无法读取，请稍后刷新。', false);
  } finally {
    busy = false;
    byId('refresh').disabled = false;
  }
}

// act runs one change and shows the result; failures stay visible in the open dialog or the page note.
async function act(path, options, errorNode) {
  try {
    await api(path, options);
    if (errorNode) errorNode.textContent = '';
    await refresh();
    return true;
  } catch (e) {
    const message = e === loginNeeded ? '登录已失效，请重新登录 New API。' : e.message || '操作失败';
    if (errorNode) errorNode.textContent = message;
    else { note.textContent = message; note.className = 'note bad'; note.hidden = false; }
    return false;
  }
}

function render() {
  byId('who').textContent = data.user.display_name || data.user.username;
  byId('login').hidden = true;
  byId('new-category').hidden = false;
  note.className = 'note';
  note.hidden = data.categories.length > 0;
  note.textContent = data.categories.length ? '' : '还没有分类。点「新建分类」，选上渠道，再给成员分份额。';
  renderAlerts();
  byId('categories').replaceChildren(...data.categories.map(categorySection));
  renderWallets();
  byId('foot').textContent = 'New API ' + (data.newapi_version || '') + ' · 已读到日志 #' + data.cursor +
    ' · 周期按 ' + zone + ' 计算 · 更新于 ' + when(data.now, zone, true);
}

function renderAlerts() {
  const out = [];
  const failed = data.wallet_ops.filter(op => op.state === 'failed');
  if (failed.length) {
    const body = el('tbody');
    for (const op of failed) {
      body.append(el('tr', null, [
        el('td', null, memberName(op.user_id)),
        el('td', {class: 'num'}, (op.amount > 0 ? '+' : '') + usd(op.amount)),
        el('td', {class: 'bad'}, op.error || '被 New API 拒绝'),
        el('td', {class: 'actions'}, [
          el('button', {class: 'small', onclick: () => act('api/admin/wallet/' + op.id + '/retry', {method: 'POST'})}, '重试'),
          el('button', {class: 'small danger', onclick: () => dropWalletChange(op)}, '放弃'),
        ]),
      ]));
    }
    out.push(el('section', {class: 'block alert'}, [
      el('header', null, [el('h2', null, '钱包变更被 New API 拒绝'), el('span', {class: 'meta'}, '账本里的余额已经改了，成员的钱包还没跟上；排除原因后点重试')]),
      el('div', {class: 'scroll'}, el('table', null, [el('thead', null, el('tr', null, [el('th', null, '成员'), el('th', {class: 'num'}, '应变更'), el('th', null, '原因'), el('th')])), body])),
    ]));
  }
  if (data.stray.length) {
    const names = new Map(data.categories.map(c => [c.id, c.name]));
    const body = el('tbody');
    for (const s of data.stray) {
      body.append(el('tr', null, [
        el('td', null, memberName(s.user_id)),
        el('td', null, names.get(s.category_id) || '分类 #' + s.category_id),
        el('td', {class: 'num'}, s.requests),
        el('td', {class: 'num'}, usd(s.amount)),
        el('td', {class: 'num'}, when(s.last, zone)),
      ]));
    }
    out.push(el('section', {class: 'block alert'}, [
      el('header', null, [el('h2', null, '没有份额的人用了分类里的渠道'), el('span', {class: 'meta'}, '闸门没绑到这个渠道或被关掉时会出现；这些用量只从他的钱包扣，不记到任何份额')]),
      el('div', {class: 'scroll'}, el('table', null, [el('thead', null, el('tr', null, [el('th', null, '用户'), el('th', null, '分类'), el('th', {class: 'num'}, '请求数'), el('th', {class: 'num'}, '金额'), el('th', {class: 'num'}, '最近一次')])), body])),
    ]));
  }
  byId('alerts').replaceChildren(...out);
}

function dropWalletChange(op) {
  if (confirm('放弃这条钱包变更？' + memberName(op.user_id) + ' 的钱包不会再按它调整，之后会和账本差 ' + usd(Math.abs(op.amount)) + '。')) {
    act('api/admin/wallet/' + op.id + '/drop', {method: 'POST'});
  }
}

function categorySection(c) {
  const meta = [];
  meta.push(c.channels.length ? '渠道 ' + c.channels.map(channelName).join('、') : '还没有渠道');
  if (c.period === 'none') meta.push('一次性' + (c.expires ? '，' + when(c.expires, zone) + ' 到期' : '，不到期'));
  else meta.push(periodNames[c.period] + (c.carry ? '发放，余额结转' : '重置') + '，下次 ' + when(c.period_end, zone));
  meta.push('已分 ' + usd(c.granted) + (c.total ? ' / 总额度 ' + usd(c.total) : '（不设上限）'));
  meta.push('每个进行中的请求预留 ' + usd(c.hold_size) + (c.hold ? '' : '（自动）'));

  const body = el('tbody');
  for (const a of c.accounts) {
    body.append(el('tr', null, [
      el('td', null, memberName(a.user_id)),
      el('td', {class: 'num'}, usd(a.share)),
      el('td', {class: 'num' + (a.balance <= 0 ? ' bad' : '')}, usd(a.balance)),
      el('td', {class: 'num'}, usd(a.used)),
      el('td', {class: 'num'}, a.in_flight || ''),
      el('td', {class: 'actions'}, [
        el('button', {class: 'small', onclick: () => askAmount('share', c, a)}, '改份额'),
        el('button', {class: 'small', onclick: () => askAmount('adjust', c, a)}, '加减余额'),
        el('button', {class: 'small', onclick: () => showEntries(c, a)}, '流水'),
        el('button', {class: 'small danger', onclick: () => removeAccount(c, a)}, '移除'),
      ]),
    ]));
  }
  if (!c.accounts.length) body.append(el('tr', null, el('td', {class: 'empty', colspan: 6}, '还没有成员持有这个分类的份额')));

  return el('section', {class: 'block'}, [
    el('header', null, [
      el('h2', null, c.name),
      el('span', {class: 'meta'}, meta.join(' · ')),
      el('button', {class: 'small primary', onclick: () => askAccount(c)}, '添加成员'),
      el('button', {class: 'small', onclick: () => askCategory(c)}, '编辑'),
      el('button', {class: 'small danger', onclick: () => removeCategory(c)}, '删除'),
    ]),
    el('div', {class: 'scroll'}, el('table', null, [
      el('thead', null, el('tr', null, [
        el('th', null, '成员'), el('th', {class: 'num'}, c.period === 'none' ? '份额' : periodNames[c.period] + '份额'),
        el('th', {class: 'num'}, '余额'), el('th', {class: 'num'}, c.period === 'none' ? '已使用' : '本期已使用'),
        el('th', {class: 'num'}, '进行中'), el('th'),
      ])),
      body,
    ])),
  ]);
}

function renderWallets() {
  const sums = new Map(), waiting = new Map();
  for (const c of data.categories) for (const a of c.accounts) sums.set(a.user_id, (sums.get(a.user_id) || 0) + a.balance);
  for (const op of data.wallet_ops) waiting.set(op.user_id, (waiting.get(op.user_id) || 0) + op.amount);
  const rows = [];
  for (const [id, sum] of [...sums].sort((a, b) => a[0] - b[0])) {
    const m = members.get(id), wait = waiting.get(id) || 0;
    const diff = m ? m.wallet - (sum - wait) : null;
    rows.push(el('tr', null, [
      el('td', null, memberName(id)),
      el('td', {class: 'num'}, usd(sum)),
      el('td', {class: 'num'}, m ? usd(m.wallet) : '—'),
      el('td', {class: 'num'}, wait ? (wait > 0 ? '+' : '') + usd(wait) : ''),
      el('td', {class: 'num' + (diff ? ' warn' : '')}, diff === null ? '—' : diff ? (diff > 0 ? '+' : '') + usd(diff) : '一致'),
    ]));
  }
  byId('wallet-rows').replaceChildren(...rows);
  byId('wallets').hidden = rows.length === 0;
}

// ---- dialogs ----

for (const button of document.querySelectorAll('[data-close]')) {
  button.addEventListener('click', () => button.closest('dialog').close());
}

let editing = null; // the category being edited, or null for a new one

function askCategory(c) {
  editing = c;
  const form = byId('category-form');
  byId('category-title').textContent = c ? '编辑分类「' + c.name + '」' : '新建分类';
  byId('category-error').textContent = '';
  form.name.value = c ? c.name : '';
  form.period.value = c ? c.period : 'none';
  form.anchor.value = c ? localInput(c.anchor) : '';
  form.expires.value = c ? localInput(c.expires) : '';
  form.carry.checked = c ? c.carry : false;
  form.total.value = c ? c.total / unit : 0;
  form.hold.value = c ? c.hold / unit : 0;
  const owner = new Map();
  for (const other of data.categories) for (const ch of other.channels) owner.set(ch, other);
  const list = byId('channel-list');
  list.replaceChildren();
  for (const ch of data.channels) {
    const taken = owner.has(ch.id) && owner.get(ch.id) !== c;
    const box = el('input', {type: 'checkbox', value: ch.id, disabled: taken});
    box.checked = !!c && c.channels.includes(ch.id);
    const models = ch.models.split(',').filter(Boolean);
    const text = '#' + ch.id + ' ' + ch.name + (ch.status === 1 ? '' : '（已停用）') +
      (taken ? ' — 已在「' + owner.get(ch.id).name + '」' : models.length ? ' — ' + models.slice(0, 3).join('、') + (models.length > 3 ? ' 等 ' + models.length + ' 个模型' : '') : '');
    list.append(el('label', {class: taken ? 'taken' : ''}, [box, el('span', null, text)]));
  }
  if (!data.channels.length) list.append(el('span', {class: 'dim'}, 'New API 里还没有渠道'));
  periodChanged();
  byId('category-dialog').showModal();
}

function periodChanged() {
  const periodic = byId('category-form').period.value !== 'none';
  byId('anchor-field').hidden = !periodic;
  byId('carry-field').hidden = !periodic;
  byId('expires-field').hidden = periodic;
}
byId('category-form').period.addEventListener('change', periodChanged);

byId('category-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.target, error = byId('category-error');
  const total = units(form.total.value || '0', unit), hold = units(form.hold.value || '0', unit);
  if (total === null || hold === null) { error.textContent = '总额度和预留要填数字'; return; }
  const periodic = form.period.value !== 'none';
  const body = {
    id: editing ? editing.id : 0,
    name: form.name.value,
    channels: [...byId('channel-list').querySelectorAll('input:checked')].map(box => Number(box.value)),
    period: form.period.value,
    carry: periodic && form.carry.checked,
    anchor_local: periodic ? form.anchor.value : '',
    expires_local: periodic ? '' : form.expires.value,
    total, hold,
  };
  if (await act('api/admin/category', {method: 'POST', body}, error)) byId('category-dialog').close();
});

function removeCategory(c) {
  if (confirm('删除分类「' + c.name + '」？它的渠道不再受额度限制，历史流水保留。')) {
    act('api/admin/category/' + c.id, {method: 'DELETE'});
  }
}

let target = null; // {category, account} of the open dialog

function askAccount(c) {
  target = {category: c};
  const form = byId('account-form');
  byId('account-title').textContent = '给「' + c.name + '」添加成员';
  byId('account-error').textContent = '';
  byId('share-label').firstChild.textContent = c.period === 'none' ? '份额（美元，一次性）' : periodNames[c.period] + '份额（美元）';
  const have = new Set(c.accounts.map(a => a.user_id));
  form.user.replaceChildren(el('option', {value: ''}, '请选择'));
  for (const m of data.members) {
    if (have.has(m.id) || m.status !== 1) continue;
    form.user.append(el('option', {value: m.id}, (m.display_name || m.username) + '（' + m.username + ' #' + m.id + '，分组 ' + m.group + '）'));
  }
  form.share.value = '';
  form.opening.value = '';
  form.in_wallet.checked = false;
  byId('account-dialog').showModal();
}

byId('account-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.target, error = byId('account-error');
  const share = units(form.share.value, unit);
  const opening = form.opening.value.trim() === '' ? null : units(form.opening.value, unit);
  if (!form.user.value) { error.textContent = '请选择成员'; return; }
  if (share === null || share < 0) { error.textContent = '份额要填不小于 0 的数字'; return; }
  const body = {category_id: target.category.id, user_id: Number(form.user.value), share, opening, in_wallet: form.in_wallet.checked};
  if (await act('api/admin/account', {method: 'POST', body}, error)) byId('account-dialog').close();
});

function askAmount(kind, c, a) {
  target = {category: c, account: a, kind};
  const form = byId('amount-form');
  byId('amount-error').textContent = '';
  form.note.value = '';
  if (kind === 'share') {
    byId('amount-title').textContent = '改份额：' + memberName(a.user_id);
    byId('amount-help').textContent = '「' + c.name + '」现在的份额是 ' + usd(a.share) + '。差额会立刻加到余额上（调低则立刻扣掉），以后每期按新份额发放。';
    byId('amount-label').textContent = '新的份额（美元）';
    byId('amount-note-field').hidden = true;
    form.amount.value = a.share / unit;
    form.amount.min = 0;
  } else {
    byId('amount-title').textContent = '加减余额：' + memberName(a.user_id);
    byId('amount-help').textContent = '「' + c.name + '」现在的余额是 ' + usd(a.balance) + '。只改这一次，不影响份额；填负数是扣减。';
    byId('amount-label').textContent = '增加的金额（美元，负数为扣减）';
    byId('amount-note-field').hidden = false;
    form.amount.value = '';
    form.amount.removeAttribute('min');
  }
  byId('amount-dialog').showModal();
}

byId('amount-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.target, error = byId('amount-error');
  const amount = units(form.amount.value, unit);
  if (amount === null) { error.textContent = '请填数字'; return; }
  const base = 'api/admin/account/' + target.account.id;
  const ok = target.kind === 'share'
    ? await act(base + '/share', {method: 'POST', body: {share: amount}}, error)
    : await act(base + '/adjust', {method: 'POST', body: {amount, note: form.note.value}}, error);
  if (ok) byId('amount-dialog').close();
});

function removeAccount(c, a) {
  const left = a.balance > 0 ? '剩下的 ' + usd(a.balance) + ' 会同时从他的 New API 钱包里扣掉。' : '';
  if (confirm('移除 ' + memberName(a.user_id) + ' 在「' + c.name + '」的份额？' + left + '流水保留。')) {
    act('api/admin/account/' + a.id, {method: 'DELETE'});
  }
}

let oldest = 0;

async function loadEntries(before) {
  const doc = await api('api/admin/account/' + target.account.id + '/entries' + (before ? '?before=' + before : ''));
  const rows = byId('entries');
  if (!before) rows.replaceChildren();
  for (const e of doc.entries) {
    rows.append(el('tr', null, [
      el('td', {class: 'time'}, when(e.at, zone, true)),
      el('td', null, kindNames[e.kind] || e.kind),
      el('td', {class: 'dim'}, e.model || e.note || ''),
      el('td', {class: 'num ' + (e.amount < 0 ? '' : 'good')}, (e.amount > 0 ? '+' : '') + usd(e.amount)),
      el('td', {class: 'num'}, usd(e.balance)),
      el('td', {class: 'dim'}, e.actor ? (members.get(e.actor)?.username || '#' + e.actor) : ''),
    ]));
  }
  if (doc.entries.length) oldest = doc.entries[doc.entries.length - 1].id;
  if (!rows.childElementCount) rows.append(el('tr', null, el('td', {class: 'empty', colspan: 6}, '还没有记录')));
  byId('entries-more').hidden = doc.entries.length < 100;
}

function showEntries(c, a) {
  target = {category: c, account: a};
  byId('entries-title').textContent = memberName(a.user_id) + ' ·「' + c.name + '」的流水';
  byId('entries').replaceChildren();
  byId('entries-dialog').showModal();
  loadEntries(0).catch(e => { byId('entries').replaceChildren(el('tr', null, el('td', {class: 'empty', colspan: 6}, e.message || '读取失败'))); });
}
byId('entries-more').addEventListener('click', () => loadEntries(oldest).catch(() => {}));

byId('new-category').addEventListener('click', () => askCategory(null));
byId('refresh').addEventListener('click', refresh);
onAccountChange(() => { clear('正在核对当前账号…', false); refresh(); });
refresh();
