// Opens the two pages in a real browser, through the lab's front (one origin with New API, as in production).
//
//   node pages.js [RUN_DIR]        after start.sh and checks.py
//
// Signs in to New API the way its own page does, then uses the pages; writes screenshots to RUN_DIR.
// Needs Playwright with Chromium.
const { chromium } = require('playwright');
const path = require('path');
const { execFileSync } = require('child_process');

const FRONT = 'http://127.0.0.1:18080';
const RUN = process.argv[2] || path.join(__dirname, 'run');
const DSN = 'postgresql://newapi_lab:newapi_lab@127.0.0.1:' + (process.env.PGPORT || '5432') + '/newapi_lab';
const results = [];

function record(name, pass, detail) {
  results.push(pass);
  console.log((pass ? 'PASS ' : 'FAIL ') + name + '  ' + JSON.stringify(detail || {}));
}

async function signedIn(browser, username, password, viewport) {
  const context = await browser.newContext({ viewport: viewport || { width: 1180, height: 900 }, deviceScaleFactor: 2 });
  const page = await context.newPage();
  const problems = [];
  // A refused request also shows in the console as "Failed to load resource"; the checks look at those themselves.
  page.on('console', m => { if (m.type() === 'error' && !m.text().startsWith('Failed to load resource')) problems.push(m.text()); });
  page.on('pageerror', e => problems.push(String(e)));
  if (username) {
    await page.goto(FRONT + '/quota/static/app.css'); // any page of the origin, to sign in from
    const ok = await page.evaluate(async ([u, p]) => {
      const r = await fetch('/api/user/login', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ username: u, password: p }) });
      return (await r.json()).success;
    }, [username, password]);
    if (!ok) throw new Error('sign-in failed for ' + username);
  }
  return { context, page, problems };
}

// fits says whether the page is no wider than the screen it is shown on.
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth);
const PHONE = { width: 390, height: 844 };

(async () => {
  const browser = await chromium.launch();

  // The administrator.
  const admin = await signedIn(browser, 'root', 'Lab-root-pw-1');
  await admin.page.goto(FRONT + '/quota/admin');
  await admin.page.waitForSelector('#categories .blk');
  const names = await admin.page.$$eval('#categories .blk h2', nodes => nodes.map(n => n.textContent));
  record('the administrator page lists the categories', names.includes('GPT') && names.includes('DeepSeek'), { names });
  await admin.page.screenshot({ path: path.join(RUN, 'admin.png'), fullPage: true });

  await admin.page.click('#new-category');
  await admin.page.fill('#category-form input[name=name]', '页面测试');
  await admin.page.selectOption('#category-form select[name=period]', 'week');
  await admin.page.fill('#category-form input[name=anchor]', '2026-12-14T00:00');
  await admin.page.fill('#category-form input[name=total]', '5');
  await admin.page.screenshot({ path: path.join(RUN, 'admin-new-category.png') });
  await admin.page.click('#category-form button[type=submit]');
  const section = admin.page.locator('#categories .blk', { has: admin.page.locator('h2', { hasText: '页面测试' }) });
  await section.waitFor();
  const facts = await section.locator('.facts').textContent();
  record('a category made on the page appears with its settings', facts.includes('每周') && facts.includes('$5.00'), { facts });

  await section.getByRole('button', { name: '添加成员' }).click();
  await admin.page.locator('#member-list input[name=member]').first().check();
  await admin.page.fill('#account-form input[name=share]', '9');
  await admin.page.click('#account-form button[type=submit]');
  await admin.page.waitForFunction(() => document.getElementById('account-error').textContent !== '');
  const refused = await admin.page.textContent('#account-error');
  await admin.page.fill('#account-form input[name=share]', '2');
  await admin.page.click('#account-form button[type=submit]');
  await section.locator('tbody tr td.figure').first().waitFor();
  const row = await section.locator('tbody tr').first().textContent();
  record('a share past the total is refused in the dialog; one within it is added', refused.includes('总额度不够') && row.includes('$2.00'), { refused, row });

  // Everything about one member's share is behind one button.
  const text = id => admin.page.textContent(id);
  await section.getByRole('button', { name: '管理' }).click();
  await admin.page.waitForSelector('#entries tr td.time');
  await admin.page.fill('#adjust-form input[name=amount]', '-0.5');
  await admin.page.fill('#adjust-form input[name=note]', '页面上扣的');
  await admin.page.click('#adjust-form button[type=submit]');
  await admin.page.waitForFunction(() => document.getElementById('adjust-saved').textContent !== '');
  await admin.page.fill('#share-form input[name=share]', '3');
  await admin.page.click('#share-form button[type=submit]');
  await admin.page.waitForFunction(() => document.getElementById('share-saved').textContent !== '');
  await admin.page.waitForFunction(() => document.querySelectorAll('#entries tr').length === 3);
  const journal = await admin.page.$$eval('#entries tr', rows => rows.map(r => r.textContent));
  const figures = await text('#member-facts');
  record('the member dialog adjusts once, changes the share, and shows both in the journal with who made them',
    journal[1].includes('页面上扣的') && journal[1].includes('root') && journal[0].includes('份额 $2 → $3') &&
    figures.includes('$2.50') && figures.includes('$3.00') && await admin.page.isVisible('#member-dialog'), { journal, figures });
  await admin.page.screenshot({ path: path.join(RUN, 'admin-member.png') });

  // Removing asks first: one click only arms the button.
  await admin.page.click('#member-remove');
  const armed = await text('#member-remove');
  const still = await admin.page.isVisible('#member-dialog') && await section.locator('tbody tr td.figure').count() === 1;
  await admin.page.click('#member-remove');
  await section.locator('td.empty').waitFor();
  const closed = !(await admin.page.isVisible('#member-dialog'));
  await section.getByRole('button', { name: '编辑' }).click();
  await admin.page.click('#category-remove');
  const armedCategory = await text('#category-remove');
  await admin.page.click('#category-remove');
  await section.waitFor({ state: 'detached' });
  record('removing a share or a category takes a second click on the same button', armed === '确认移除？' && still && closed && armedCategory === '确认删除？',
    { armed, still, closed, armedCategory });
  // A whole user group at once: choosing the group ticks its members, and each gets the same share.
  await admin.page.click('#new-category');
  await admin.page.fill('#category-form input[name=name]', '按组添加');
  await admin.page.fill('#category-form input[name=total]', '5');
  await admin.page.click('#category-form button[type=submit]');
  const team = admin.page.locator('#categories .blk', { has: admin.page.locator('h2', { hasText: '按组添加' }) });
  await team.waitFor();
  await team.getByRole('button', { name: '添加成员' }).click();
  const tickedAtFirst = await admin.page.locator('#member-list input[name=member]:checked').count();
  const groups = await admin.page.$$eval('#account-form select[name=group] option', options => options.map(o => o.textContent));
  await admin.page.selectOption('#account-form select[name=group]', 'team-b');
  const ticked = await admin.page.$$eval('#member-list input[name=member]:checked', boxes => boxes.map(b => b.closest('label').textContent));
  await admin.page.fill('#account-form input[name=share]', '3');
  const sum = await text('#account-sum'), submit = await text('#account-submit');
  const takeover = await admin.page.isVisible('#takeover');
  await admin.page.click('#account-form button[type=submit]'); // two shares of $3 pass the total of $5
  await admin.page.waitForFunction(() => document.getElementById('account-error').textContent !== '');
  const tooMuch = await text('#account-error');
  const addedAnyway = await team.locator('tbody tr td.figure').count();
  await admin.page.fill('#account-form input[name=share]', '2');
  await admin.page.screenshot({ path: path.join(RUN, 'admin-add-group.png') });
  await admin.page.click('#account-form button[type=submit]');
  await team.locator('tbody tr td.figure').nth(1).waitFor();
  const added = await team.locator('tbody tr').allTextContents();
  record('choosing a user group ticks its members and gives each the same share, all of them or none',
    tickedAtFirst === 0 && groups.some(g => g.startsWith('team-b（2 人）')) && ticked.length === 2 && ticked.every(t => /U[34]/.test(t)) &&
    sum.includes('2 人合计 $6.00') && submit === '添加 2 人' && !takeover && tooMuch.includes('还想分 $6') && addedAnyway === 0 &&
    added.length === 2 && added.every(row => row.includes('$2.00')),
    { tickedAtFirst, groups, ticked, sum, submit, takeover, tooMuch, addedAnyway, added });
  // Choosing the group again offers only who has no share yet; here nobody, so the group cannot be chosen.
  await team.getByRole('button', { name: '添加成员' }).click();
  const again = await admin.page.$eval('#account-form select[name=group]', s =>
    [...s.options].filter(o => o.value === 'team-b').map(o => ({ text: o.textContent, disabled: o.disabled }))[0]);
  await admin.page.click('#account-dialog [data-close]');
  record('a user group whose members all have a share is shown as such and cannot be chosen again',
    again && again.text === 'team-b（都已有份额）' && again.disabled, { again });
  for (let left = 1; left >= 0; left--) {
    await team.getByRole('button', { name: '管理' }).first().click();
    await admin.page.waitForSelector('#entries tr td.time');
    await admin.page.click('#member-remove');
    await admin.page.click('#member-remove');
    await admin.page.waitForFunction(n => document.querySelectorAll('#categories .blk[data-category="按组添加"] tbody td.figure').length === n, left);
  }
  await team.getByRole('button', { name: '编辑' }).click();
  await admin.page.click('#category-remove');
  await admin.page.click('#category-remove');
  await team.waitFor({ state: 'detached' });
  // The gate: a channel saved into a category without it is shown at the top, with a button that asks first.
  await admin.page.click('#new-category');
  await admin.page.fill('#category-form input[name=name]', '闸门按钮');
  await admin.page.locator('#channel-list label', { hasText: 'ch-page' }).locator('input').check();
  await admin.page.click('#category-form button[type=submit]');
  const gated = admin.page.locator('#categories .blk', { has: admin.page.locator('h2', { hasText: '闸门按钮' }) });
  const notice = admin.page.locator('#alerts .notice', { hasText: '渠道没有闸门' });
  await notice.waitFor();
  const noticeText = await notice.textContent();
  await gated.locator('.facts', { hasText: '1 个渠道没有' }).waitFor();
  await admin.page.screenshot({ path: path.join(RUN, 'admin-gate.png') });
  const bindButton = notice.getByRole('button', { name: '绑上闸门' });
  await bindButton.click();
  const asked = await notice.locator('button').textContent();
  const stillShown = await notice.count() === 1;
  await notice.getByRole('button', { name: '确认绑上？' }).click();
  await notice.waitFor({ state: 'detached' });
  await gated.locator('.facts', { hasText: '全部渠道都有' }).waitFor();
  const afterButton = await gated.locator('.facts').textContent();
  const errorShown = await admin.page.textContent('#page-error');
  record('a channel in a category without the gate is shown at the top; its button asks once more, then binds it',
    noticeText.includes('ch-page') && noticeText.includes('未绑闸门') && noticeText.includes('闸门按钮') && noticeText.includes('先发份额再绑') &&
    asked === '确认绑上？' && stillShown && afterButton.includes('全部渠道都有') && errorShown === '',
    { noticeText, asked, afterButton, errorShown });
  await gated.getByRole('button', { name: '编辑' }).click();
  await admin.page.click('#category-remove');
  await admin.page.click('#category-remove');
  await gated.waitFor({ state: 'detached' });
  // The service's own token: when New API turns it away, the next wallet change puts a notice at the top.
  const lab = (file, args) => execFileSync(file, args, { env: { ...process.env, RUN } });
  const token = expires => lab('psql', ['-q', '-v', 'ON_ERROR_STOP=1', DSN, '-c', 'UPDATE user_access_tokens SET expires_at = ' + expires + " WHERE name = 'quota-lab'"]);
  const nudge = amount => admin.page.evaluate(async amount => {
    const { api } = await import('./static/common.js');
    const view = await api('api/admin/overview');
    const account = view.categories.find(c => c.name === 'Later').accounts[0];
    await api('api/admin/account/' + account.id + '/adjust', { method: 'POST', body: { amount, note: '页面检查' } });
  }, amount);
  token(Math.floor(Date.now() / 1000) - 60);
  await nudge(5000);
  const tokenNotice = admin.page.locator('#alerts .notice', { hasText: '服务令牌失效' });
  for (let i = 0; i < 20 && await tokenNotice.count() === 0; i++) {
    await admin.page.waitForTimeout(500);
    await admin.page.click('#refresh');
  }
  const tokenText = await tokenNotice.count() ? await tokenNotice.textContent() : '';
  await admin.page.screenshot({ path: path.join(RUN, 'admin-token.png') });
  await nudge(-5000);
  token(0);
  lab(path.join(__dirname, 'service.sh'), ['stop']);
  lab(path.join(__dirname, 'service.sh'), ['start']); // a new token takes a restart; the waiting changes go through
  await admin.page.click('#refresh');
  await tokenNotice.waitFor({ state: 'detached' });
  record('when New API turns the service\'s token away, the administrator page says so at the top in New API\'s words; after a restart with a good token it is gone',
    tokenText.includes('服务令牌失效') && tokenText.includes('1 笔待同步') && tokenText.includes('闸门照常') && tokenText.includes('expired'), { tokenText });
  record('the administrator page ran without script or content-policy errors', admin.problems.length === 0, { problems: admin.problems });

  // A member.
  const member = await signedIn(browser, 'u1', 'Lab-member-pw-1');
  await member.page.goto(FRONT + '/quota/');
  await member.page.waitForSelector('#windows .win');
  const wins = await member.page.$$eval('#windows .win-title', nodes => nodes.map(n => n.textContent));
  const adminLink = await member.page.isVisible('#admin');
  await member.page.waitForSelector('#lines .line'); // the journal is fetched after the windows
  const lines = await member.page.$$eval('#lines .line', r => r.length);
  const headline = await member.page.textContent('#verdict-title');
  record('the member page says whether he can use it, shows his own categories and journal, and no way into the administration',
    wins.includes('GPT') && wins.includes('Gemini') && !adminLink && lines > 3 && headline !== '', { headline, wins, journal_lines: lines });
  await member.page.screenshot({ path: path.join(RUN, 'member.png'), fullPage: true });
  await member.page.goto(FRONT + '/quota/admin');
  await member.page.waitForFunction(() => document.getElementById('note').textContent.includes('管理员'));
  record('a member who opens the administrator page is told it is for administrators', !(await member.page.isVisible('#page')), { note: await member.page.textContent('#note') });
  record('the member page ran without script or content-policy errors', member.problems.length === 0, { problems: member.problems });

  // On a phone.
  const phone = await signedIn(browser, 'u1', 'Lab-member-pw-1', PHONE);
  await phone.page.goto(FRONT + '/quota/');
  await phone.page.waitForSelector('#lines .line');
  const memberFits = await fits(phone.page);
  await phone.page.screenshot({ path: path.join(RUN, 'member-phone.png'), fullPage: true });
  const phoneAdmin = await signedIn(browser, 'root', 'Lab-root-pw-1', PHONE);
  await phoneAdmin.page.goto(FRONT + '/quota/admin');
  await phoneAdmin.page.waitForSelector('#categories .blk');
  const adminFits = await fits(phoneAdmin.page);
  await phoneAdmin.page.locator('#categories .blk').first().getByRole('button', { name: '管理' }).first().click();
  await phoneAdmin.page.waitForSelector('#entries tr td.time');
  const dialogFits = await phoneAdmin.page.$eval('#member-dialog', d => d.scrollWidth <= d.clientWidth && d.getBoundingClientRect().right <= window.innerWidth);
  record('both pages and the member dialog fit a phone screen without sideways scrolling', memberFits && adminFits && dialogFits, { memberFits, adminFits, dialogFits });

  // Inside New API's console: a chat link in its sidebar shows the page in a frame of the same origin
  // (the frame below is the one New API rc.52 writes), and the console's theme may differ from the system's.
  const framed = await signedIn(browser, 'u1', 'Lab-member-pw-1');
  await framed.page.route(FRONT + '/chat/0', route => route.fulfill({
    contentType: 'text/html',
    body: '<!doctype html><html class="dark"><body><iframe src="' + FRONT + '/quota/" class="h-full w-full border-0" allow="camera; microphone" title="Chat preset"></iframe></body></html>',
  }));
  await framed.page.goto(FRONT + '/chat/0');
  const inner = framed.page.frameLocator('iframe');
  await inner.locator('#windows .win').first().waitFor();
  const paper = () => inner.locator('.balance').evaluate(e => [document.documentElement.dataset.theme, getComputedStyle(e).backgroundColor]);
  const dark = await paper();
  await framed.page.evaluate(() => { document.documentElement.className = 'light'; });
  await framed.page.waitForFunction(() => document.querySelector('iframe').contentDocument.documentElement.dataset.theme === 'light');
  const light = await paper();
  record('inside New API\'s console the page signs in as on its own and follows the console\'s theme',
    (await inner.locator('#who').textContent()) === 'U1' && dark[0] === 'dark' && light[0] === 'light' && dark[1] !== light[1] && framed.problems.length === 0,
    { who: await inner.locator('#who').textContent(), dark, light, problems: framed.problems });

  // Nobody signed in.
  const guest = await signedIn(browser);
  await guest.page.goto(FRONT + '/quota/');
  await guest.page.waitForSelector('#login:not([hidden])');
  record('without a New API login the page asks to sign in and shows nothing', !(await guest.page.isVisible('#desk')) && (await guest.page.$$('#windows .win')).length === 0, { note: await guest.page.textContent('#note') });

  await browser.close();
  console.log('\n' + results.length + ' checks, ' + results.filter(p => !p).length + ' failed');
  process.exit(results.every(Boolean) ? 0 : 1);
})().catch(e => { console.error(e); process.exit(1); });
