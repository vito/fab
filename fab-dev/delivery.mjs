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
} finally {
  await browser.close();
}
