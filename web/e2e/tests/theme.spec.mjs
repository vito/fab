// The colour scheme, picked in one tab, in the others: Elm's and the page in
// Dang, which has no picker of its own.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { painted, test } from '../fixtures.mjs';

test.use({
  demo: { settle: '2s', seed: 'findings', manual: true },
  // Back needs the back/forward cache Playwright disables.
  launchOptions: { ignoreDefaultArgs: ['--disable-back-forward-cache'] },
});

const dang = '/static/dang/findings/';
const scheme = page => page.evaluate(() => [document.documentElement.dataset.variant, getComputedStyle(document.documentElement).getPropertyValue('--base00')].join());
const picker = page => page.getByRole('button', { name: 'colour scheme' });

test('a scheme picked in one tab is in every other, and in one gone back to', async ({ browser, fab }) => {
  const context = await browser.newContext({ baseURL: fab, colorScheme: 'light' });
  await context.addInitScript(() => {
    // Each scheme put on the page, by its background: a page hears of more in
    // storage than the scheme.
    window.applied = [];
    const set = CSSStyleDeclaration.prototype.setProperty;
    CSSStyleDeclaration.prototype.setProperty = function (name, value, ...args) {
      if (name === '--base00' && this === document.documentElement.style) window.applied.push(value);
      return set.call(this, name, value, ...args);
    };
    window.addEventListener('pageshow', e => { window.kept = e.persisted; });
  });
  // Once for each, and no more once the page has done with it.
  const applied = async (page, ...schemes) => {
    await painted(page);
    assert.deepEqual(await page.evaluate(() => window.applied), schemes.map(s => s.split(',')[1]));
  };
  const [picking, elm, other] = [await context.newPage(), await context.newPage(), await context.newPage()];
  const errors = [];
  for (const page of [picking, elm, other]) page.on('pageerror', e => errors.push(e.message));
  await picking.goto('/findings');
  await elm.goto('/findings');
  await other.goto(dang);
  await other.locator('.finding-count').waitFor();
  const first = await scheme(picking);
  for (const page of [elm, other]) {
    await expect.poll(() => scheme(page)).toBe(first);
    await applied(page, first);
  }
  await picker(elm).click();
  const pick = async title => {
    if (!await picking.getByLabel('search schemes').isVisible()) await picker(picking).click();
    await picking.locator('.picker-item').filter({ hasText: title }).first().click();
  };
  await pick('Dracula');
  await expect.poll(() => scheme(picking)).not.toBe(first);
  const dracula = await scheme(picking);
  for (const page of [elm, other]) {
    await expect.poll(() => scheme(page)).toBe(dracula);
    await applied(page, first, dracula);
  }
  // Elm's own model has it too: its open picker says which is on.
  await expect(elm.locator('.picker-item.on')).toContainText('Dracula');

  // Away while the next is picked, then back to the very same documents.
  for (const page of [elm, other]) await page.goto('/how-it-works');
  await pick('Gruvbox');
  await expect.poll(() => scheme(picking)).not.toBe(dracula);
  const gruvbox = await scheme(picking);
  for (const [page, path] of [[elm, '/findings'], [other, dang]]) {
    await page.goBack({ waitUntil: 'commit' });
    await page.waitForFunction(at => location.pathname === at, path);
    await expect.poll(() => scheme(page)).toBe(gruvbox);
  }
  assert.equal(await other.evaluate(() => window.kept), true, 'the browser kept the page');
  await applied(other, first, dracula, gruvbox);
  // Elm's may be a new document, which starts with it.
  await applied(elm, ...(await elm.evaluate(() => window.kept) ? [first, dracula, gruvbox] : [gruvbox]));
  assert.equal(await other.evaluate(() => 'Elm' in window), false);
  assert.deepEqual(errors, []);
  await context.close();
});
