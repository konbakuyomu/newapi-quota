import {api, arm, byId, clock, el, kindNames, loginNeeded, meter, moment, money, onAccountChange, periodNames, stamp, tally, units, when, zoneName} from './common.js';

const button = byId('refresh'), pageError = byId('page-error');
let data = null, unit = 500000, zone = 'UTC', loading = null;
let members = new Map(), channels = new Map();
let gates = null, gatesNote = ''; // per channel in a category: does the quota gate run on it (null: not known)

const usd = v => money(v, unit);
const signed = v => (v > 0 ? '+' : '') + usd(v);
const at = value => moment(value, zone, data.now);
const nameOf = id => { const m = members.get(id); return m ? m.display_name || m.username : '用户 #' + id; };
const handleOf = id => { const m = members.get(id); return m ? m.username + ' #' + id : '已不在 New API'; };
const who = id => el('td', null, [nameOf(id), el('span', {class: 'sub'}, handleOf(id))]);
const channelName = id => '#' + id + (channels.has(id) ? ' ' + channels.get(id).name : '（已不存在）');
const localInput = value => value ? when(value, zone).replace(' ', 'T') : '';
const expired = c => c.period === 'none' && !!c.expires && new Date(c.expires) <= new Date(data.now);
const table = (head, body, cls) => el('div', {class: 'scroll'}, el('table', {class: cls}, [el('thead', null, el('tr', null, head)), body]));
const th = (text, cls) => el('th', {class: cls}, text);

// gate replaces the page with one slip: loading, sign-in, or what went wrong.
function gate(message, login) {
  for (const dialog of document.querySelectorAll('dialog[open]')) dialog.close();
  byId('page').hidden = true;
  byId('gate').hidden = false;
  byId('note').textContent = message;
  byId('login').hidden = !login;
}

async function load() {
  button.disabled = true;
  button.classList.add('is-syncing');
  try {
    data = await api('api/admin/overview');
    unit = data.unit; zone = data.zone;
    members = new Map(data.members.map(m => [m.id, m]));
    channels = new Map(data.channels.map(c => [c.id, c]));
    render();
    loadGates();
  } catch (e) {
    if (e === loginNeeded) gate('请用管理员账号登录 New API', true);
    else if (byId('page').hidden) gate(e.message || '暂时读不到', false);
    else pageError.textContent = '刷新失败' + (e.message ? '：' + e.message : '');
  } finally {
    button.disabled = false;
    button.classList.remove('is-syncing');
  }
}

// loadGates asks, as the visitor, which channels in a category the quota gate covers. It never holds up the page.
async function loadGates() {
  try {
    const doc = await api('api/admin/gates');
    gates = doc.unknown ? null : doc.channels;
    gatesNote = doc.unknown || '';
  } catch (e) {
    if (e === loginNeeded) return;
    gates = null;
    gatesNote = e.message || '读不到';
  }
  if (data && !byId('page').hidden) paint();
}

const covered = g => g && (g.state === 'bound' || g.state === 'global');
const gateWords = {partial: '闸门只管一部分', off: '闸门已停用', unbound: '未绑闸门', missing: '没有闸门', unknown: '闸门状态不明'};

// bind puts the gate on one channel, as the signed-in administrator.
async function bind(id) {
  let failure = '';
  try {
    await api('api/admin/channel/' + id + '/gate', {method: 'POST'});
  } catch (e) {
    failure = channelName(id) + ' 没绑上闸门：' + (e === loginNeeded ? '登录已失效' : e.message || '没有成功');
  }
  if (loading) await loading;
  await refresh();
  pageError.textContent = failure; // after the refresh, which clears it
}

function refresh() {
  return loading ||= load().finally(() => { loading = null; });
}

// act makes one change and reads the page again. A failure stays visible where the change was asked for.
async function act(path, options, errorNode = pageError) {
  errorNode.textContent = '';
  try {
    await api(path, options);
  } catch (e) {
    errorNode.textContent = e === loginNeeded ? '登录已失效' : e.message || '没有成功';
    return false;
  }
  if (loading) await loading; // one that started before the change has not seen it
  await refresh();
  return true;
}

function render() {
  byId('who').textContent = data.user.display_name || data.user.username;
  pageError.textContent = '';
  paint();
  renderWallets();
  byId('foot').textContent = 'New API ' + (data.newapi_version || '') + ' · 已读到日志 #' + data.cursor +
    ' · 更新于 ' + clock(data.now, zone) + '（' + zoneName(zone) + '）';
  byId('gate').hidden = true;
  byId('page').hidden = false;
  if (byId('member-dialog').open) fillMember();
}

// paint draws what the gate status changes: the alerts and the categories.
function paint() {
  renderAlerts();
  byId('categories').replaceChildren(...(data.categories.length ? data.categories.map(categorySlip) : [el('section', {class: 'slip blk empty-blk'}, [
    el('h2', null, '还没有分类'),
  ])]));
}

// What needs the administrator comes first: a name for it, how much, then the items.
function renderAlerts() {
  const out = [];
  if (data.token_problem) {
    const waiting = data.wallet_ops.filter(op => op.state !== 'failed').length;
    out.push(el('section', {class: 'slip notice'}, [
      el('h2', null, ['服务令牌失效', el('span', null, waiting + ' 笔待同步')]),
      el('p', {class: 'help'}, '闸门照常；钱包变更排队，换上新令牌、重启服务后自动补上'),
      el('p', {class: 'help'}, 'New API：' + data.token_problem),
    ]));
  }
  if (gates) {
    const body = el('tbody');
    let n = 0;
    for (const c of data.categories) for (const id of c.channels) {
      const g = gates[id];
      if (!g || covered(g)) continue;
      n++;
      body.append(el('tr', null, [
        el('td', null, [channelName(id), el('span', {class: 'sub'}, '「' + c.name + '」')]),
        el('td', null, [stamp(g.state === 'unknown' ? 'warn' : 'over', gateWords[g.state] || g.state), g.note ? el('span', {class: 'sub'}, g.note) : '']),
        el('td', {class: 'act'}, g.bind ? arm(el('button', {class: 'btn small', type: 'button'}, '绑上闸门'), '确认绑上？', () => bind(id)) : ''),
      ]));
    }
    if (n) out.push(el('section', {class: 'slip notice'}, [
      el('h2', null, ['渠道没有闸门', el('span', null, n + ' 个')]),
      el('p', {class: 'help'}, '没有闸门，份额用完也拦不住；绑上后，没有份额的人会被拒绝，所以先发份额再绑'),
      table([th('渠道'), th('状态'), th('')], body),
    ]));
  }
  const failed = data.wallet_ops.filter(op => op.state === 'failed');
  if (failed.length) {
    const body = el('tbody');
    for (const op of failed) {
      body.append(el('tr', null, [
        who(op.user_id),
        el('td', {class: 'num'}, signed(op.amount)),
        el('td', {class: 'hide-narrow'}, op.error || '被 New API 拒绝'),
        el('td', {class: 'act'}, [
          el('button', {class: 'btn small', type: 'button', onclick: () => act('api/admin/wallet/' + op.id + '/retry', {method: 'POST'})}, '重试'),
          arm(el('button', {class: 'btn small quiet', type: 'button'}, '放弃'), '确认放弃？', () => act('api/admin/wallet/' + op.id + '/drop', {method: 'POST'})),
        ]),
      ]));
    }
    out.push(el('section', {class: 'slip notice'}, [
      el('h2', null, ['钱包同步失败', el('span', null, failed.length + ' 笔')]),
      table([th('成员'), th('应变更', 'num'), th('原因', 'hide-narrow'), th('')], body),
    ]));
  }
  if (data.stray.length) {
    const names = new Map(data.categories.map(c => [c.id, c.name]));
    const body = el('tbody');
    for (const s of data.stray) {
      body.append(el('tr', null, [
        who(s.user_id),
        el('td', null, names.get(s.category_id) || '分类 #' + s.category_id),
        el('td', {class: 'num hide-narrow'}, s.requests + ' 次'),
        el('td', {class: 'num'}, usd(s.amount)),
        el('td', {class: 'num hide-narrow'}, at(s.last)),
      ]));
    }
    out.push(el('section', {class: 'slip notice'}, [
      el('h2', null, ['无份额用量', el('span', null, usd(data.stray.reduce((sum, s) => sum + s.amount, 0)))]),
      table([th('成员'), th('分类'), th('请求', 'num hide-narrow'), th('金额', 'num'), th('最近一次', 'num hide-narrow')], body),
    ]));
  }
  byId('alerts').replaceChildren(...out);
}

function categorySlip(c) {
  const gone = expired(c);
  const facts = el('dl', {class: 'facts'});
  const fact = (k, v) => facts.append(el('div', null, [el('dt', null, k), el('dd', null, v)]));
  const list = [];
  for (const id of c.channels) {
    if (list.length) list.push('、');
    list.push(channelName(id));
    if (gates && gates[id] && !covered(gates[id])) list.push(' ', stamp('over', gateWords[gates[id].state] || gates[id].state));
  }
  fact('渠道', list.length ? list : '未选');
  if (c.channels.length) {
    const open = gates ? c.channels.filter(id => gates[id] && !covered(gates[id])).length : 0;
    fact('闸门', !gates ? el('span', {class: 'dim'}, gatesNote ? '看不到：' + gatesNote : '核对中…')
      : open ? stamp('over', open + ' 个渠道没有')
      : c.channels.some(id => !gates[id]) ? el('span', {class: 'dim'}, '核对中…') : '全部渠道都有');
  }
  if (c.period === 'none') fact('发放', '一次性' + (c.expires ? '' : ' · 长期有效'));
  else fact('发放', periodNames[c.period] + (c.carry ? ' · 结转' : ' · 重置'));
  if (c.period !== 'none') fact(c.carry ? '下次发放' : '下次重置', at(c.period_end));
  else if (c.expires) fact(gone ? '已到期' : '到期', at(c.expires));
  fact('已分配', usd(c.granted) + (c.total ? ' / ' + usd(c.total) : ''));

  const body = el('tbody');
  for (const a of c.accounts) {
    const t = tally(a.share, a.balance, a.used, c.carry, gone);
    body.append(el('tr', null, [
      who(a.user_id),
      el('td', {class: 'num figure' + (t.state === 'over' ? ' is-over' : '')}, usd(t.left)),
      el('td', {class: 'bar hide-narrow'}, t.whole > 0 ? meter(t.spent / t.whole, t.state, '已用 ' + Math.round(100 * t.spent / t.whole) + '%') : ''),
      el('td', {class: 'num hide-narrow'}, usd(a.share)),
      el('td', {class: 'num hide-narrow'}, usd(t.spent)),
      el('td', null, [stamp(t.state, t.word), a.in_flight ? el('span', {class: 'sub'}, a.in_flight + ' 个请求进行中') : '']),
      el('td', {class: 'act'}, el('button', {class: 'btn small', type: 'button', onclick: () => openMember(c, a)}, '管理')),
    ]));
  }
  if (!c.accounts.length) body.append(el('tr', null, el('td', {class: 'empty', colspan: 7}, '还没有成员')));

  return el('section', {class: 'slip blk', 'data-category': c.name}, [
    el('div', {class: 'blk-head'}, [
      el('h2', null, c.name),
      el('button', {class: 'btn small', type: 'button', onclick: () => askCategory(c)}, '编辑'),
      el('button', {class: 'btn small', type: 'button', onclick: () => askAccount(c)}, '添加成员'),
    ]),
    facts,
    table([th('成员'), th('剩余', 'num w-fig'), th('', 'w-bar hide-narrow'), th(c.period === 'none' ? '份额' : periodNames[c.period] + '份额', 'num w-fig hide-narrow'),
      th('已用', 'num w-fig hide-narrow'), th('状态', 'w-state'), th('', 'w-act')], body, 'shares'),
  ]);
}

function renderWallets() {
  const sums = new Map(), waiting = new Map();
  for (const c of data.categories) for (const a of c.accounts) sums.set(a.user_id, (sums.get(a.user_id) || 0) + a.balance);
  for (const op of data.wallet_ops) waiting.set(op.user_id, (waiting.get(op.user_id) || 0) + op.amount);
  const rows = [];
  let short = 0, extra = 0;
  for (const [id, sum] of [...sums].sort((a, b) => a[0] - b[0])) {
    const m = members.get(id), wait = waiting.get(id) || 0;
    const diff = m ? m.wallet - (sum - wait) : null;
    if (diff < 0) short++;
    if (diff > 0) extra++;
    rows.push(el('tr', null, [
      who(id),
      el('td', {class: 'num'}, usd(sum)),
      el('td', {class: 'num'}, m ? usd(m.wallet) : '—'),
      el('td', {class: 'num hide-narrow'}, wait ? signed(wait) : ''),
      el('td', {class: 'num' + (diff < 0 ? ' figure is-over' : '')}, diff === null ? '—' : diff ? signed(diff) : '一致'),
    ]));
  }
  byId('wallet-rows').replaceChildren(...rows);
  byId('wallet-summary').textContent = short ? short + ' 人偏少' : extra ? extra + ' 人偏多' : '一致';
  byId('wallets').hidden = rows.length === 0;
}

// ---- dialogs ----

for (const close of document.querySelectorAll('[data-close]')) {
  close.addEventListener('click', () => close.closest('dialog').close());
}

let editing = null; // the category being edited, or null for a new one

function askCategory(c) {
  editing = c;
  const form = byId('category-form');
  byId('category-title').textContent = c ? '编辑「' + c.name + '」' : '新建分类';
  byId('category-error').textContent = '';
  byId('category-remove').hidden = !c;
  form.name.value = c ? c.name : '';
  form.period.value = c ? c.period : 'none';
  form.anchor.value = c ? localInput(c.anchor) : '';
  form.expires.value = c ? localInput(c.expires) : '';
  form.carry.checked = c ? c.carry : false;
  form.total.value = c ? c.total / unit : 0;
  form.hold.value = c ? c.hold / unit : 0;
  form.querySelector('details').open = !!c && c.hold > 0;
  const owner = new Map();
  for (const other of data.categories) for (const ch of other.channels) owner.set(ch, other);
  const list = byId('channel-list');
  list.replaceChildren();
  for (const ch of data.channels) {
    const taken = owner.has(ch.id) && owner.get(ch.id) !== c;
    const box = el('input', {type: 'checkbox', value: ch.id, disabled: taken});
    box.checked = !!c && c.channels.includes(ch.id);
    const models = ch.models.split(',').filter(Boolean);
    const more = taken ? '已在「' + owner.get(ch.id).name + '」'
      : models.slice(0, 3).join('、') + (models.length > 3 ? ' 等 ' + models.length + ' 个模型' : '');
    const g = gates && gates[ch.id];
    list.append(el('label', {class: taken ? 'taken' : ''}, [box, el('span', null, [
      '#' + ch.id + ' ' + ch.name + (ch.status === 1 ? '' : '（已停用）'),
      g && !covered(g) && !taken ? [' ', stamp('over', gateWords[g.state] || g.state)] : '',
      more ? el('span', {class: 'sub'}, more) : '',
    ])]));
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

arm(byId('category-remove'), '确认删除？', async () => {
  if (await act('api/admin/category/' + editing.id, {method: 'DELETE'}, byId('category-error'))) byId('category-dialog').close();
});

let adding = null; // the category members are being added to

// candidates are the members who can still be given a share of that category; holders have one already.
const holding = () => new Set(adding.accounts.map(a => a.user_id));
function candidates() {
  const have = holding();
  return data.members.filter(m => m.status === 1 && !have.has(m.id));
}
function holders(group) {
  const have = holding();
  return data.members.filter(m => m.status === 1 && m.group === group && have.has(m.id));
}

function askAccount(c) {
  adding = c;
  const form = byId('account-form');
  byId('account-title').textContent = '给「' + c.name + '」添加成员';
  byId('account-error').textContent = '';
  byId('share-label').textContent = c.period === 'none' ? '每人份额（美元，一次性）' : '每人' + periodNames[c.period] + '份额（美元）';
  // Every user group is listed; one whose members all have a share already cannot be chosen.
  const groups = new Map(), have = holding();
  for (const m of data.members) {
    if (m.status !== 1) continue;
    const g = groups.get(m.group) || {fresh: 0, held: 0};
    have.has(m.id) ? g.held++ : g.fresh++;
    groups.set(m.group, g);
  }
  form.group.replaceChildren(el('option', {value: ''}, '全部分组'),
    ...[...groups].sort((a, b) => a[0].localeCompare(b[0])).map(([name, g]) => el('option', {value: name, disabled: !g.fresh},
      name + (g.fresh ? '（' + g.fresh + ' 人' + (g.held ? '，另有 ' + g.held + ' 人已有份额' : '') + '）' : '（都已有份额）'))));
  form.share.value = '';
  form.opening.value = '';
  form.in_wallet.checked = false;
  byId('takeover').open = false;
  listMembers();
  byId('account-dialog').showModal();
}

// A user group brings all its members, ticked. "All groups" lists everyone and ticks nobody.
function listMembers() {
  const group = byId('account-form').group.value, list = byId('member-list');
  const rows = candidates().filter(m => !group || m.group === group);
  list.replaceChildren();
  if (rows.length > 1) list.append(el('label', {class: 'all'}, [el('input', {type: 'checkbox', id: 'member-all'}), el('span', null, '全选')]));
  for (const m of rows) {
    const box = el('input', {type: 'checkbox', name: 'member', value: m.id});
    box.checked = !!group;
    list.append(el('label', null, [box, el('span', null, [
      m.display_name || m.username, el('span', {class: 'sub'}, m.username + ' #' + m.id + (group ? '' : ' · 分组 ' + m.group)),
    ])]));
  }
  // Choosing the group again later adds only who joined it since: the others are shown, not ticked.
  const held = group ? holders(group) : [];
  for (const m of held) {
    list.append(el('label', {class: 'taken'}, [el('input', {type: 'checkbox', checked: true, disabled: true}), el('span', null, [
      m.display_name || m.username, el('span', {class: 'sub'}, m.username + ' #' + m.id + ' · 已有份额'),
    ])]));
  }
  if (!rows.length) list.prepend(el('span', {class: 'dim'}, held.length ? '这个分组的人都已有份额' : '没有可以添加的成员'));
  chosenChanged();
}

const memberBoxes = () => [...byId('member-list').querySelectorAll('input[name=member]')];
const chosen = () => memberBoxes().filter(box => box.checked).map(box => Number(box.value));

function chosenChanged() {
  const form = byId('account-form'), n = chosen().length, all = byId('member-all');
  if (all) {
    all.checked = n === memberBoxes().length;
    all.indeterminate = n > 0 && !all.checked;
  }
  const share = units(form.share.value, unit);
  byId('account-sum').textContent = n > 1 && share > 0 ? n + ' 人合计 ' + usd(n * share) : '';
  byId('account-submit').textContent = n > 1 ? '添加 ' + n + ' 人' : '添加';
  byId('takeover').hidden = n > 1; // a balance taken over belongs to one member
  byId('account-error').textContent = ''; // what was refused has been changed
}

byId('account-form').group.addEventListener('change', listMembers);
byId('account-form').share.addEventListener('input', chosenChanged);
byId('member-list').addEventListener('change', event => {
  if (event.target.id === 'member-all') for (const box of memberBoxes()) box.checked = event.target.checked;
  chosenChanged();
});

byId('account-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.target, error = byId('account-error'), users = chosen();
  const share = units(form.share.value, unit);
  if (!users.length) { error.textContent = '请选择成员'; return; }
  if (share === null || share < 0) { error.textContent = '份额要填不小于 0 的数字'; return; }
  let request;
  if (users.length === 1) {
    const opening = form.opening.value.trim() === '' ? null : units(form.opening.value, unit);
    request = ['api/admin/account', {category_id: adding.id, user_id: users[0], share, opening, in_wallet: form.in_wallet.checked}];
  } else {
    request = ['api/admin/accounts', {category_id: adding.id, share, user_ids: users}]; // all of them or none
  }
  if (await act(request[0], {method: 'POST', body: request[1]}, error)) byId('account-dialog').close();
});

// ---- one member's share: figures, the two changes, the journal, removal ----

let target = null; // {category, account}: ids of the share the member dialog shows
let oldest = 0;

function openMember(c, a) {
  target = {category: c.id, account: a.id};
  for (const id of ['share-saved', 'share-error', 'adjust-saved', 'adjust-error', 'member-error']) byId(id).textContent = '';
  byId('share-form').share.value = a.share / unit;
  byId('adjust-form').reset();
  byId('entries').replaceChildren();
  byId('entries-more').hidden = true;
  fillMember();
  byId('member-dialog').showModal();
  loadEntries(0);
}

function fillMember() {
  const c = data.categories.find(c => c.id === target.category);
  const a = c && c.accounts.find(a => a.id === target.account);
  if (!a) { byId('member-dialog').close(); return; }
  const t = tally(a.share, a.balance, a.used, c.carry, expired(c));
  byId('member-title').textContent = nameOf(a.user_id);
  byId('member-sub').textContent = '「' + c.name + '」 · ' + handleOf(a.user_id);
  byId('member-share-label').textContent = c.period === 'none' ? '份额（美元，一次性）' : periodNames[c.period] + '份额（美元）';
  const fact = (k, v) => el('div', null, [el('dt', null, k), el('dd', {class: 'num'}, v)]);
  byId('member-facts').replaceChildren(
    el('div', null, [el('dt', null, '状态'), el('dd', null, stamp(t.state, t.word))]),
    fact('剩余', usd(a.balance)), fact('份额', usd(a.share)), fact('已用', usd(t.spent)),
  );
  byId('member-remove-help').textContent = a.balance > 0 ? '移除会从他的钱包扣回 ' + usd(a.balance) : '';
}

function saved(id, text) {
  const node = byId(id);
  node.textContent = text;
  setTimeout(() => { if (node.textContent === text) node.textContent = ''; }, 4000);
}

byId('share-form').addEventListener('submit', async event => {
  event.preventDefault();
  const share = units(event.target.share.value, unit), error = byId('share-error');
  if (share === null || share < 0) { error.textContent = '份额要填不小于 0 的数字'; return; }
  if (await act('api/admin/account/' + target.account + '/share', {method: 'POST', body: {share}}, error)) {
    saved('share-saved', '已保存');
    loadEntries(0);
  }
});

byId('adjust-form').addEventListener('submit', async event => {
  event.preventDefault();
  const form = event.target, amount = units(form.amount.value, unit), error = byId('adjust-error');
  if (amount === null || amount === 0) { error.textContent = '请填不是 0 的数字'; return; }
  if (await act('api/admin/account/' + target.account + '/adjust', {method: 'POST', body: {amount, note: form.note.value}}, error)) {
    form.reset();
    saved('adjust-saved', '已记上');
    loadEntries(0);
  }
});

arm(byId('member-remove'), '确认移除？', () => act('api/admin/account/' + target.account, {method: 'DELETE'}, byId('member-error')));

async function loadEntries(before) {
  const rows = byId('entries'), account = target.account;
  let doc;
  try {
    doc = await api('api/admin/account/' + account + '/entries' + (before ? '?before=' + before : ''));
  } catch (e) {
    if (!before) rows.replaceChildren(el('tr', null, el('td', {class: 'empty', colspan: 4}, e === loginNeeded ? '登录已失效' : e.message || '读取失败')));
    return;
  }
  if (!target || target.account !== account) return;
  if (!before) rows.replaceChildren();
  for (const e of doc.entries) {
    const more = [e.model || e.note, e.actor && (members.get(e.actor)?.username || '#' + e.actor)].filter(Boolean).join(' · ');
    rows.append(el('tr', null, [
      el('td', {class: 'time'}, when(e.at, zone)),
      el('td', null, e.kind === 'usage' && e.model ? el('span', {class: 'mono'}, e.model)
        : [kindNames[e.kind] || e.kind, more ? el('span', {class: 'sub'}, more) : '']),
      el('td', {class: 'num'}, signed(e.amount)),
      el('td', {class: 'num hide-narrow'}, usd(e.balance)),
    ]));
  }
  if (doc.entries.length) oldest = doc.entries[doc.entries.length - 1].id;
  if (!rows.childElementCount) rows.append(el('tr', null, el('td', {class: 'empty', colspan: 4}, '还没有记录')));
  byId('entries-more').hidden = doc.entries.length < 100;
}
byId('entries-more').addEventListener('click', () => loadEntries(oldest));

byId('new-category').addEventListener('click', () => askCategory(null));
button.addEventListener('click', refresh);
onAccountChange(() => { gate('正在核对当前账号…', false); refresh(); });
refresh();
