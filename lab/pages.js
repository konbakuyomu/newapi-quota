// Opens the two pages in a real browser, through the lab's front (one origin with New API, as in production).
//
//   node pages.js [RUN_DIR]        after start.sh and checks.py
//
// Signs in to New API the way its own page does, then uses the pages; writes screenshots to RUN_DIR.
// Needs Playwright with Chromium.
const { chromium } = require('playwright');
const path = require('path');

const FRONT = 'http://127.0.0.1:18080';
const RUN = process.argv[2] || path.join(__dirname, 'run');
const results = [];

function record(name, pass, detail) {
  results.push(pass);
  console.log((pass ? 'PASS ' : 'FAIL ') + name + '  ' + JSON.stringify(detail || {}));
}

async function signedIn(browser, username, password) {
  const context = await browser.newContext({ viewport: { width: 1180, height: 900 }, deviceScaleFactor: 2 });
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

(async () => {
  const browser = await chromium.launch();

  // The administrator.
  const admin = await signedIn(browser, 'root', 'Lab-root-pw-1');
  await admin.page.goto(FRONT + '/quota/admin');
  await admin.page.waitForSelector('#categories section.block');
  const names = await admin.page.$$eval('#categories section.block h2', nodes => nodes.map(n => n.textContent));
  record('the administrator page lists the categories', names.includes('GPT') && names.includes('DeepSeek'), { names });
  await admin.page.screenshot({ path: path.join(RUN, 'admin.png'), fullPage: true });

  await admin.page.click('#new-category');
  await admin.page.fill('#category-form input[name=name]', '页面测试');
  await admin.page.selectOption('#category-form select[name=period]', 'week');
  await admin.page.fill('#category-form input[name=anchor]', '2026-12-14T00:00');
  await admin.page.fill('#category-form input[name=total]', '5');
  await admin.page.screenshot({ path: path.join(RUN, 'admin-new-category.png') });
  await admin.page.click('#category-form button[type=submit]');
  const section = admin.page.locator('#categories section.block', { has: admin.page.locator('h2', { hasText: '页面测试' }) });
  await section.waitFor();
  const meta = await section.locator('.meta').textContent();
  record('a category made on the page appears with its settings', meta.includes('每周') && meta.includes('$5.00'), { meta });

  await section.getByRole('button', { name: '添加成员' }).click();
  await admin.page.selectOption('#account-form select[name=user]', { index: 1 });
  await admin.page.fill('#account-form input[name=share]', '9');
  await admin.page.click('#account-form button[type=submit]');
  await admin.page.waitForFunction(() => document.getElementById('account-error').textContent !== '');
  const refused = await admin.page.textContent('#account-error');
  await admin.page.fill('#account-form input[name=share]', '2');
  await admin.page.click('#account-form button[type=submit]');
  await section.locator('tbody tr td.num').first().waitFor();
  const row = await section.locator('tbody tr').first().textContent();
  record('a share past the total is refused in the dialog; one within it is added', refused.includes('总额度不够') && row.includes('$2.00'), { refused, row });

  await section.getByRole('button', { name: '加减余额' }).click();
  await admin.page.fill('#amount-form input[name=amount]', '-0.5');
  await admin.page.fill('#amount-form input[name=note]', '页面上扣的');
  await admin.page.click('#amount-form button[type=submit]');
  await admin.page.waitForFunction(() => !document.getElementById('amount-dialog').open);
  await section.getByRole('button', { name: '流水' }).click();
  await admin.page.waitForSelector('#entries tr td');
  const journal = await admin.page.$$eval('#entries tr', rows => rows.map(r => r.textContent));
  record('the journal of a share shows the opening and the adjustment with who made it', journal.length === 2 && journal[0].includes('页面上扣的') && journal[0].includes('root'), { journal });
  await admin.page.screenshot({ path: path.join(RUN, 'admin-entries.png') });
  await admin.page.click('#entries-dialog [data-close]');

  admin.page.on('dialog', d => d.accept());
  await section.getByRole('button', { name: '移除' }).click();
  await section.locator('td.empty').waitFor();
  await section.getByRole('button', { name: '删除' }).click();
  await section.waitFor({ state: 'detached' });
  record('the share and the category can be removed again', true);
  record('the administrator page ran without script or content-policy errors', admin.problems.length === 0, { problems: admin.problems });

  // A member.
  const member = await signedIn(browser, 'u1', 'Lab-member-pw-1');
  await member.page.goto(FRONT + '/quota/');
  await member.page.waitForSelector('#cards .card');
  const cards = await member.page.$$eval('#cards .card .name', nodes => nodes.map(n => n.firstChild.textContent));
  const adminLink = await member.page.isVisible('#admin');
  await member.page.waitForSelector('#entries tr'); // the journal is fetched after the cards
  const rows = await member.page.$$eval('#entries tr', r => r.length);
  record('the member page shows his own categories and journal, and no way into the administration', cards.includes('GPT') && cards.includes('Gemini') && !adminLink && rows > 3, { cards, journal_rows: rows });
  await member.page.screenshot({ path: path.join(RUN, 'member.png'), fullPage: true });
  await member.page.goto(FRONT + '/quota/admin');
  await member.page.waitForFunction(() => document.getElementById('note').textContent.includes('管理员'));
  record('a member who opens the administrator page is told it is for administrators', (await member.page.$$('#categories section')).length === 0, { note: await member.page.textContent('#note') });
  record('the member page ran without script or content-policy errors', member.problems.length === 0, { problems: member.problems });

  // Nobody signed in.
  const guest = await signedIn(browser);
  await guest.page.goto(FRONT + '/quota/');
  await guest.page.waitForSelector('#login:not([hidden])');
  record('without a New API login the page asks to sign in and shows nothing', (await guest.page.$$('#cards .card')).length === 0, { note: await guest.page.textContent('#note') });

  await browser.close();
  console.log('\n' + results.length + ' checks, ' + results.filter(p => !p).length + ' failed');
  process.exit(results.every(Boolean) ? 0 : 1);
})().catch(e => { console.error(e); process.exit(1); });
