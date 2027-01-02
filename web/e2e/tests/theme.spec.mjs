// The same picker and preference in Elm and Dang.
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

const search = page => page.getByLabel('search schemes');
const selected = page => page.locator('.picker-item.on');

test('the same schemes, groups, names and swatches, searched by name or slug', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab, colorScheme: 'light' });
  async function catalogue(at) {
    await page.goto(at);
    await picker(page).click();
    const n = await page.evaluate(() => window.FAB_THEMES.length);
    await expect(search(page)).toHaveAttribute('placeholder', `Search ${n} schemes…`);
    await expect(selected(page)).toHaveText('Automatic · Rosé Pine Dawn');
    await expect(selected(page).locator(':scope > .icon')).toBeVisible();
    const labels = page.locator('.picker-label'), items = page.locator('.picker-group .picker-item');
    await expect(labels).toHaveText(['Light', 'Dark']);
    await expect(items).toHaveCount(n);
    const rows = await items.evaluateAll(all => all.map(button => [
      button.closest('.picker-group').querySelector('.picker-label').textContent,
      button.title, button.textContent,
      ...Array.from(button.querySelectorAll('.swatches, .swatch'), el => el.style.backgroundColor),
    ]));
    await search(page).fill('  ROSÉ PiNe DaWn ');
    await expect(labels).toHaveText(['Light']);
    await expect(items).toHaveText(['Rosé Pine Dawn']);
    await search(page).fill('  PINE-MOON  ');
    await expect(labels).toHaveText(['Dark']);
    await expect(items).toHaveText(['Rosé Pine Moon']);
    await search(page).fill('no-such-scheme');
    await expect(labels).toHaveCount(0);
    await expect(page.locator('.picker-item')).toHaveText(['Automatic · Rosé Pine Dawn']);
    return rows;
  }
  assert.deepEqual(await catalogue(dang), await catalogue('/findings'));
});

test('picking in Dang changes Elm and paints before either app starts', async ({ browser, fab }) => {
  const context = await browser.newContext({ baseURL: fab, colorScheme: 'light' });
  await context.addInitScript(() => {
    const set = CSSStyleDeclaration.prototype.setProperty;
    CSSStyleDeclaration.prototype.setProperty = function (key, value, ...args) {
      if (key === '--base00' && this === document.documentElement.style && !document.body) window.prepaint = value;
      return set.call(this, key, value, ...args);
    };
  });
  const page = await context.newPage(), elm = await context.newPage();
  await elm.goto('/findings');
  await picker(elm).click();
  await page.goto(dang);
  await picker(page).click();
  await search(page).fill('dracula');
  await page.locator('.picker-item[title=dracula]').click();
  await expect(selected(page)).toHaveText('Dracula');
  await expect(selected(elm)).toHaveText('Dracula');
  const dracula = await scheme(page);
  await expect.poll(() => scheme(elm)).toBe(dracula);
  await page.emulateMedia({ colorScheme: 'dark' });
  await expect(page.locator('.picker-item').first()).toHaveText('Automatic · Rosé Pine');
  await expect(search(page)).toHaveValue('dracula');
  assert.equal(await scheme(page), dracula);
  await page.reload();
  for (const app of ['Dang', 'Elm']) {
    assert.equal(await page.evaluate(() => window.prepaint), dracula.split(',')[1], app);
    await picker(page).click();
    await expect(selected(page)).toHaveAttribute('title', 'dracula');
    if (app === 'Dang') {
      await page.keyboard.press('Escape');
      await expect(search(page)).toBeHidden();
      await page.locator('.topbar .logo').click();
      await page.waitForURL('/');
    }
  }
  await page.locator('.picker-item').first().click();
  await expect(selected(elm)).toHaveText('Automatic · Rosé Pine Dawn');
  await expect(selected(page)).toHaveText('Automatic · Rosé Pine');
  assert.equal(await page.evaluate(() => localStorage.getItem('fab-theme')), null);
  await context.close();
});

test('on a narrow phone without storage, picks last for this document', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab, colorScheme: 'dark', hasTouch: true, viewport: { width: 320, height: 640 } });
  await page.addInitScript(() => Object.defineProperty(window, 'localStorage', {
    get() { throw new DOMException('Denied', 'SecurityError'); },
  }));
  await page.goto(dang);
  await picker(page).tap();
  await expect(search(page)).toBeFocused();
  await expect(selected(page)).toHaveText('Automatic · Rosé Pine');
  await page.emulateMedia({ colorScheme: 'light' });
  await expect(selected(page)).toHaveText('Automatic · Rosé Pine Dawn');
  await expect(page.locator('html')).toHaveAttribute('data-variant', 'light');
  await search(page).fill('Dracula');
  await page.locator('.picker-item[title=dracula]').tap();
  await expect(selected(page)).toHaveText('Dracula');
  await expect(page.locator('html')).toHaveAttribute('data-variant', 'dark');
  assert.ok(await page.locator('.picker').evaluate(el => {
    const { left, right, bottom } = el.getBoundingClientRect();
    return left >= 0 && right <= innerWidth && bottom <= innerHeight && document.documentElement.scrollWidth <= innerWidth;
  }));
  await page.touchscreen.tap(100, 450);
  await expect(search(page)).toBeHidden();
  await page.locator('.nav-link[title=Usage]').tap();
  await expect(page.locator('.usage')).toBeVisible();
  await picker(page).tap();
  await expect(selected(page)).toHaveText('Dracula');
  await page.reload();
  await expect(page.locator('html')).toHaveAttribute('data-variant', 'light');
});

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
  await picker(other).click();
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
  // Each app's model has it too: both open pickers say which is on.
  for (const page of [elm, other]) await expect(page.locator('.picker-item.on')).toContainText('Dracula');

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
  await expect(other.locator('.picker-item.on')).toContainText('Gruvbox');
  // Elm's may be a new document, which starts with it.
  await applied(elm, ...(await elm.evaluate(() => window.kept) ? [first, dracula, gruvbox] : [gruvbox]));
  assert.equal(await other.evaluate(() => 'Elm' in window), false);
  assert.deepEqual(errors, []);
  await context.close();
});
