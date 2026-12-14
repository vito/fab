import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070', viewport: { width: 1320, height: 960 } });
  const visit = path => page.goto(path, {waitUntil:'domcontentloaded'});
  page.setDefaultTimeout(10000);
  const post = async (path, data) => {
    const res = await page.request.post(path, { data });
    assert(res.ok(), await res.text());
  };
  const cards = page.locator('.planned');
  const shots = async name => {
    for (const colorScheme of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({ path: `screens/${name}-${colorScheme}.png` });
    }
  };
  // Real callbacks into a seeded, unsettled build. No navigation or reload.
  await visit('/ws/typo');
  await page.getByRole('heading', { name: 'Delivery', exact: true }).waitFor({state:'hidden'});
  const submit = (id, data) => post(`/v1/workstreams/${id}/delivery/submit`, {
    token: `test-${id}`, attempt: '2:1', nonce: randomUUID(), ...data,
  });
  for (const title of ['Initial proposal', 'Revised proposal']) {
    await submit('typo', { layers: [{ layer: 1, branch: 'fab/typo/1-core', title, body: 'Proposal' }] });
    await cards.getByText(title).waitFor();
    assert.equal(await cards.count(), 1);
  }
  await submit('typo', { answer: {round: 1, finding: 1, status:'FIXED', commit:'1234abc', note:'Updated the default'} });
  await page.locator('.round summary').click();
  await page.locator('.answer').getByText('Missing default').waitFor();
  await page.locator('.answer').getByText('Updated the default').waitFor();
  await visit('/ws/sample');
  await submit('sample', { html: '<html>PRIVATE REPORT</html>' });
  await page.locator('.rail').getByText('Private report submitted').waitFor();
  assert(!(await page.content()).includes('PRIVATE REPORT'));
  console.log('✔ live revision, answer and private report');

  await post('/v1/workstreams', { path: 'atlas/export', title: 'Export orders', repo: 'sample/atlas', brief: 'Build a stack for the export service and the download panel.' });
  await visit('/ws/atlas/export');
  await cards.nth(1).waitFor();
  await cards.first().locator('summary').click();
  assert((await cards.first().innerText()).includes('Verified with the unit tests.'));
  assert((await cards.nth(1).innerText()).includes('fab/atlas/export/2-ui → fab/atlas/export/1-core'));
  assert.equal(await cards.locator('a').count(), 0);
  await shots('planned');
  await page.setViewportSize({width:375,height:800});
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await page.setViewportSize({width:1320,height:960});
  for (let i = 0; i < 80; i++) {
    const detail = await (await page.request.get('/v1/workstreams/atlas%2Fexport')).json();
    if (detail.questions?.length) {
      await post(`/v1/questions/${encodeURIComponent(detail.questions[0].id)}/answer`, {answer:'A'});
      break;
    }
    await new Promise(resolve => setTimeout(resolve, 150));
  }
  const drafts = page.locator('.rail a[href*="/pull/"]');
  await drafts.nth(1).waitFor();
  assert.equal(await drafts.count(), 2);
  assert.equal(await cards.count(), 0);
  await shots('drafts');
  console.log('✔ planned stack through two opened drafts');

  await visit('/');
  const column = page.locator('.column[data-phase="deliver"]');
  const card = id => column.locator(`[data-ws="atlas/${id}"]`);
  await card('export').getByText('Gate: PASS', { exact: true }).waitFor();
  assert.equal(await card('export').locator('a.chip-draft').count(), 2);

  // The demo can't return BLOCK. Replay board summaries for all three
  // deliveries, including an incomplete round after a prior PASS.
  const summary = (id, title, number, gates, draft = true) => ({
    id: `atlas/${id}`, title, phase: 'deliver', repo: 'sample/atlas', createdAt: new Date().toISOString(),
    round: { gate: 3 }, gates,
    prs: [{ repo: 'sample/atlas', state: 'OPEN', draft, number, url: `https://github.com/sample/atlas/pull/${number}` }],
  });
  const previous = { round: 2, verdict: 'PASS' };
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams: [
    summary('export', 'Export orders', 21, [{ round: 3, verdict: 'PASS' }], false),
    summary('import', 'Import customers', 22, [previous, { round: 3, verdict: 'BLOCK' }]),
    summary('totals', 'Show monthly totals', 23, [previous]),
  ] } }));
  await visit('/');
  await card('totals').waitFor();
  for (const [id, verdict] of [['export', 'PASS'], ['import', 'BLOCK'], ['totals', 'no verdict']]) {
    assert.equal(await card(id).locator('.tags').innerText(), `Gate: ${verdict}`);
  }
  assert.doesNotMatch(await column.innerText(), /ready to merge/i);
  await page.setViewportSize({width: 375, height: 800});
  const shot = async theme => {
    await page.evaluate(() => document.fonts.ready);
    await column.evaluate(el => el.scrollIntoView({ block: 'center' }));
    assert(await column.evaluate(el => el.scrollWidth <= el.clientWidth));
    await column.screenshot({ path: `screens/gate-${theme}.png` });
  };
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(colorScheme);
  }
  await page.getByLabel('colour scheme', { exact: true }).click();
  await page.locator('button[title="gruvbox-dark-hard"]').click();
  await page.locator('.menu-backdrop').click({ position: { x: 1, y: 1 } });
  await page.locator('.picker').waitFor({ state: 'hidden' });
  await shot('gruvbox');
  console.log('✔ open PRs show the current gate result, not merge readiness');
} finally {
  await browser.close();
}
