// The colour scheme, picked in one tab, in the others: Elm's and the page in
// Dang, which has no picker of its own.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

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
    window.listening = [];
    const add = window.addEventListener;
    window.addEventListener = function (type, ...args) {
      if (type === 'storage') window.listening.push(type);
      return add.call(this, type, ...args);
    };
    add.call(window, 'pageshow', e => { window.kept = e.persisted; });
  });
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
    assert.deepEqual(await page.evaluate(() => window.listening), ['storage']);
  }
  await picker(elm).click();
  const pick = async title => {
    if (!await picking.getByLabel('search schemes').isVisible()) await picker(picking).click();
    await picking.locator('.picker-item').filter({ hasText: title }).first().click();
  };
  await pick('Dracula');
  await expect.poll(() => scheme(picking)).not.toBe(first);
  const dracula = await scheme(picking);
  for (const page of [elm, other]) await expect.poll(() => scheme(page)).toBe(dracula);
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
  assert.equal(await other.evaluate(() => 'Elm' in window), false);
  assert.deepEqual(errors, []);
  await context.close();
});
