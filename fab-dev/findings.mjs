import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070', viewport: { width: 1320, height: 1260 } });
  const ws = '/ws/atlas/conversations/streaming';
  const rows = page.locator('.finding');
  const reopened = rows.filter({ hasText: 'Inactive tabs' });
  const cursor = rows.filter({ hasText: 'cursor flickers' });
  page.setDefaultTimeout(8000);
  await page.goto(ws);
  await reopened.waitFor();
  assert.deepEqual(await page.locator('.round summary b').allTextContents(), ['Round 3', 'Round 2', 'Round 1']);
  assert.equal(await page.locator('.round .report:visible').count(), 0);
  assert.deepEqual(await rows.locator('.pill').allTextContents(), ['IMPORTANT · ADVISORY', 'CONCERN', 'NIT', 'IMPORTANT', 'NIT']);
  assert.match(await rows.first().innerText(), /DECLINED/);
  assert.match(await reopened.innerText(), /Reopened/);
  assert.match(await reopened.innerText(), /First found · Round 1/);
  assert.match(await reopened.innerText(), /Last observed · Round 3 #2 · PASS/);
  assert.equal(await page.locator('.finding.fixed:not([open])').count(), 2);
  assert.match(await rows.nth(3).innerText(), /FIXED · Resolved or answered in round 2/);
  assert.match(await rows.last().innerText(), /FIXED · unverified/);
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `screens/workstream-${colorScheme}.png` });
  }
  await page.locator('.round summary').first().click();
  await page.getByText('Latest review report', { exact: true }).waitFor();
  await reopened.locator('summary').click();
  assert.match(await reopened.innerText(), /Open five tabs/);
  assert.match(await reopened.innerText(), /Round 3 verifies 2:1: RESTATED/);
  await page.setViewportSize({ width: 375, height: 810 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await cursor.getByText('Link existing').click();
  assert.equal(await cursor.locator('input').inputValue(), 'atlas/cursor');
  await cursor.getByText('Link TASK').click();
  await cursor.getByText('Linked TASK · /atlas/cursor').waitFor();
  await page.getByRole('link', { name: 'Findings', exact: true }).click();
  await cursor.getByText('Linked TASK · /atlas/cursor').waitFor();
  assert.equal(await cursor.getByText('Promote to TASK').count(), 0);
  await page.getByPlaceholder('All scopes').fill('atlas/conversations');
  await page.getByRole('searchbox').fill('stuck tabs');
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await page.getByText('1 matching').waitFor();
  assert.equal(await rows.count(), 1);
  await reopened.getByText('Promote to TASK').click();
  await reopened.locator('input').fill('atlas/resume');
  await reopened.getByText('Create TASK', { exact: true }).click();
  await reopened.getByText('Linked TASK · /atlas/resume').waitFor();
  await page.goto(ws);
  await reopened.getByText('Linked TASK · /atlas/resume').waitFor();
  await reopened.getByText('Discuss').click();
  await page.waitForFunction(() => [...document.querySelectorAll('textarea')].some(t => t.value.includes('atlas/conversations/streaming@1:1')));
  console.log('✔ consolidated review, evidence, existing and new work, discussion draft');
} finally {
  await browser.close();
}
