import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { held: true, manual: true } });

const ws = 'atlas/export';
const path = `/v1/workstreams/${encodeURIComponent(ws)}/diffstat`;

test('a builder’s row says how much it has changed while it works', async ({ browser, fab, screens, clock }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 } });
  const created = await page.request.post('/v1/workstreams', { data: { path: ws, title: 'Export all orders', repo: 'sample/atlas' } });
  expect(created.ok(), await created.text()).toBe(true);
  await page.goto(`/ws/${ws}`);
  const stat = page.locator('.agent-row .diffstat');
  await expect(stat).toHaveText('6 files, +412 −3');

  for (const [name, width] of [['desktop', 1320], ['phone', 375]]) {
    await page.setViewportSize({ width, height: 900 });
    await stat.scrollIntoViewIfNeeded();
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
    }
  }

  // Not being able to read it is no error on the page.
  const read = url => url.pathname === path;
  await page.route(read, route => route.fulfill({ status: 502, json: { error: 'no session' } }));
  const failed = page.waitForResponse(res => read(new URL(res.url())));
  await page.reload();
  await failed;
  await expect(page.locator('.agent-row')).toHaveCount(1);
  await expect(stat).toHaveCount(0);
  await expect(page.locator('body')).not.toContainText('no session');
  await page.unroute(read);
  await page.reload();
  await expect(stat).toBeVisible();

  // Once it has handed off, there is no builder at work.
  await clock.settle(ws);
  await expect(stat).toHaveCount(0);
  await expect(page.locator('.agent-row').first()).toBeVisible();
});
