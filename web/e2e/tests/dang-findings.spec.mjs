// The Findings page in Dang beside Elm's, on the same ledger.
import assert from 'node:assert/strict';
import { again, around, count, dang, elm, endpoint, expect, fields, results, search, test } from '../dang.mjs';

const reader = page => page.locator('note-reader dialog[open]');

test('every search finds what Elm’s does, in its order and words', async ({ open }) => {
  const page = await open();
  const queries = ['', '?scope=atlas%2Fexport', '?scope=atlas%2Fexport&q=panoramic', '?scope=&q=stuck+tabs&all=1', '?scope=&q=&all=1',
    '?scope=atlas%2Fnone', '?q=round%203&scope=atlas', '?q=caf%C3%A9+%2B1', '?q=%ZZ&scope=atlas%2Fexport', '?all=1&scope=%2Fatlas%2Fconversations%2F'];
  const seen = [];
  for (const query of queries) {
    await page.goto(elm + query);
    const reads = async () => ({ ...await results(page), ...await around(page), fields: await fields(page) });
    const want = await reads();
    await page.goto(dang + query);
    assert.deepEqual(await reads(), want, query);
    seen.push(want.rows.length);
    if (!query) assert.deepEqual([want.warning.length, want.coverage.length, want.labels.length], [1, 1, 3]);
  }
  // Not ten empty lists.
  assert(seen[0] > 0 && seen[4] > seen[0] && seen[2] === 1 && seen[5] === 0, String(seen));
});

test('a search, Back, Forward and reload each restore their fields and results', async ({ open }) => {
  const page = await open();
  await page.goto(dang);
  await expect(count(page)).toHaveText('26 matching');
  await page.getByLabel('Scope').fill('  atlas/export ');
  await search(page).fill('panoramic');
  await search(page).press('Enter');
  await expect(count(page)).toHaveText('1 matching');
  const one = { scope: 'atlas/export', words: 'panoramic', all: false };
  expect(await fields(page)).toEqual(one);
  await page.getByLabel('Include settled').check();
  await search(page).fill('');
  await page.getByRole('button', { name: 'Search', exact: true }).click();
  await page.waitForURL(/all=1/);
  await expect(count(page)).toHaveText(/^\d\d matching$/);
  const every = { url: page.url(), count: await count(page).innerText() };
  await page.goBack();
  await expect(count(page)).toHaveText('1 matching');
  expect(await fields(page)).toEqual(one);
  await page.goBack();
  await expect(count(page)).toHaveText('26 matching');
  await page.goForward();
  await expect(count(page)).toHaveText('1 matching');
  await page.goForward();
  await expect(count(page)).toHaveText(every.count);
  await page.reload();
  await expect(count(page)).toHaveText(every.count);
  assert.equal(page.url(), every.url);
  expect(await fields(page)).toEqual({ scope: 'atlas/export', words: '', all: true });
});

test('each version leads to the other over the search it shows, and Back returns', async ({ open }) => {
  const page = await open();
  const at = (path, query) => page.waitForURL(url => url.pathname === path && url.search === query);
  const query = '?scope=atlas%2Fconversations%2Fstreaming&q=drafts&all=1';
  await page.goto(elm + query);
  await count(page).waitFor();
  await search(page).fill('typed, not searched for');
  await page.getByRole('link', { name: 'Try the Dang version' }).click();
  await at(dang, query);
  await count(page).waitFor();
  assert.equal(await page.evaluate(() => 'Elm' in window), false, 'one runtime at a time');
  await search(page).fill('typed, not searched for');
  await page.getByRole('link', { name: 'Back to the current version' }).click();
  await at(elm, query);
  await count(page).waitFor();
  assert.equal(await page.evaluate(() => 'Dang' in window), false, 'one runtime at a time');
  await page.goBack();
  await at(dang, query);
  await count(page).waitFor();
  await page.locator('.finding:not(.settled)').getByRole('link', { name: 'Follow up in the current UI' }).first().click();
  await at(elm, query);
  await page.getByRole('button', { name: 'Promote to TASK' }).first().waitFor();
  await page.goBack();
  await at(dang, query);
  await page.goBack();
  await at(elm, query);
  await count(page).waitFor();
});

test('every link answers, and a TASK opens in the reader', async ({ open }) => {
  const page = await open();
  await page.goto(dang + '?all=1');
  await count(page).waitFor();
  const links = await page.locator('a').evaluateAll(all => [...new Set(all.map(a => a.href))]);
  assert(links.length > 5, String(links));
  for (const link of links) expect((await page.request.get(link)).status(), link).toBe(200);
  await page.getByRole('link', { name: 'atlas/cursor' }).first().click();
  await expect(reader(page)).toContainText('atlas/cursor');
  assert.equal(new URL(page.url()).pathname, elm);
  await page.goBack();
  await page.waitForURL(url => url.pathname === dang);
  await count(page).waitFor();
});

test('reading the page and typing in it adds nothing to the history', async ({ open }) => {
  const page = await open();
  await page.route(endpoint, route => route.fulfill({ status: 500, json: { error: 'database is locked' } }), { times: 1 });
  await page.goto(dang);
  await page.evaluate(() => history.replaceState({ whose: 'the test' }, ''));
  const before = await page.evaluate(() => [history.length, location.href, history.state]);
  await search(page).pressSequentially('cursor');
  await again(page).click();
  await count(page).waitFor();
  await page.getByText('Limited coverage').click();
  await page.getByText('Evidence and round history').first().click();
  assert.deepEqual(await page.evaluate(() => [history.length, location.href, history.state]), before);
  await expect(search(page)).toHaveValue('cursor');
});

test('by keyboard: each fold in turn, and a search from its field', async ({ open }) => {
  const page = await open();
  await page.goto(dang + '?all=1');
  const finding = page.locator('.finding.settled').first();
  const title = finding.locator(':scope > summary');
  await title.focus();
  await page.keyboard.press('Enter');
  await expect(finding.locator('.finding-last')).toBeVisible();
  await page.keyboard.press('Tab');
  await expect(finding.locator('a.mono')).toBeFocused();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await expect(finding.locator('.finding-evidence .prose')).toBeVisible();
  await page.keyboard.press('Shift+Tab');
  await page.keyboard.press('Shift+Tab');
  await expect(title).toBeFocused();
  await page.keyboard.press('Space');
  await expect(finding.locator('.finding-last')).toBeHidden();
  await page.getByLabel('Scope').focus();
  await page.keyboard.press('Tab');
  await expect(search(page)).toBeFocused();
  await page.keyboard.type('panoramic');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await page.keyboard.press('Enter');
  await page.waitForURL(url => url.search === '?scope=&q=panoramic');
  await expect(count(page)).toHaveText('2 matching');
});

test('light, dark and narrow', async ({ open, screens }) => {
  const page = await open();
  await page.goto(dang + '?all=1');
  await count(page).waitFor();
  await page.getByText('Limited coverage').click();
  await page.locator('.finding-evidence > summary').first().click();
  for (const width of [1320, 375]) for (const colorScheme of ['light', 'dark']) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow at ${width}px`);
    await page.screenshot({ path: `${screens}/${width}-${colorScheme}.png` });
  }
});
