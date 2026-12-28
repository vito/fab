import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { held: true, manual: true } });

const ws = 'atlas/export';
const api = `/v1/workstreams/${encodeURIComponent(ws)}`;

test('More opens on screen, wherever the header wraps it', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 } });
  page.setDefaultTimeout(8000);
  const created = await page.request.post('/v1/workstreams', { data: { path: ws, title: 'Export all orders', repo: 'sample/atlas' } });
  assert(created.ok(), await created.text());

  // The demo has no held sessions, traces or accepted proposals. Add them for
  // every header action and the widest menu, with its Upgrade session section.
  await page.route(url => url.pathname === api, async route => {
    const response = await route.fetch();
    await route.fulfill({ response, json: {
      ...await response.json(),
      session: 'held',
      origin: '/conversations/export?turn=1',
      cloud: { org: 'sample', url: '' },
      sessions: [{ ws, traceId: '4bf92f3577b34da6a3ce929d0e0e4701', housekeeping: false, startedAt: '2026-12-15T02:51:22Z' }],
    } });
  });
  let refused;
  await page.route(url => url.pathname === `${api}/upgrade`, route => refused
    ? route.fulfill({ status: 409, json: { error: refused } })
    : route.fulfill({ json: { generation: 'held-1' } }));

  const row = page.locator('.page-title-row');
  const more = row.getByRole('button', { name: 'more' });
  const menu = row.locator('.menu');
  const open = async width => {
    await page.setViewportSize({ width, height: 900 });
    await page.goto(`/ws/${ws}`);
    for (const name of ['Discussions', 'Original conversation', 'Trace']) {
      await expect(row.getByRole('link', { name, exact: true })).toBeVisible();
    }
    await page.evaluate(() => document.fonts.ready);
    await more.click();
    await menu.getByText(refused ? `Can’t upgrade session: ${refused}` : 'Upgrade session', { exact: true }).waitFor();
    await menu.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
    return { button: await more.boundingBox(), box: await menu.boundingBox() };
  };

  for (refused of ['', 'builder has local changes or is not at the pushed head']) {
    for (const width of [320, 375, 390]) {
      const { button, box } = await open(width);
      if (width === 390) {
        const trace = await row.getByRole('link', { name: 'Trace', exact: true }).boundingBox();
        assert(button.y >= trace.y + trace.height, 'More is alone on its line');
      }
      expect.soft(box.x, `left edge at ${width}px`).toBeGreaterThanOrEqual(0);
      expect.soft(box.x + box.width, `right edge at ${width}px`).toBeLessThanOrEqual(width);
      if (width !== 390) continue;
      for (const colorScheme of ['dark', 'light']) {
        await page.emulateMedia({ colorScheme });
        await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
        await page.screenshot({ path: `${screens}/phone-${refused ? 'refused' : 'upgrade'}-${colorScheme}.png` });
      }
    }
  }

  // On one line, it still opens right under the button.
  const { button, box } = await open(1320);
  assert(Math.abs(box.x + box.width - button.x - button.width) < 1);
  assert(box.y >= button.y + button.height && box.y < button.y + button.height + 10);
});
