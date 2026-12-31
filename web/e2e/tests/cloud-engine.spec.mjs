import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { quiet, test } from '../fixtures.mjs';

// The demo opens no engines: cloud_engine_test.go and the cloud-engine probe
// cover what fab does with one. These are the choice, and what the page shows.

async function shots(page, screens, name) {
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
  }
}

async function compose(page) {
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream' }).click();
  return page.getByRole('radiogroup', { name: 'Engine' });
}

test.describe('no pinned version', () => {
  test.use({ demo: { held: true, manual: true } });

  test('Cloud can’t be chosen, and says why', async ({ browser, fab }) => {
    const page = await browser.newPage({ baseURL: fab });
    const engine = await compose(page);
    await expect(engine.getByRole('radio', { name: 'Default' })).toBeChecked();
    await expect(engine.getByRole('radio', { name: 'Dagger Cloud' })).toBeDisabled();
    await expect(engine).toContainText('pin a version under [cloud_engine] in fab.toml');
  });
});

test.describe('a pinned version', () => {
  test.use({ demo: { held: true, manual: true, config: '[cloud_engine]\nversion = "v1.0.1"\n' } });

  test('Default unless chosen, and kept with the workstream', async ({ browser, fab, screens }) => {
    const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 1060 } });
    let sent;
    page.on('request', r => { if (r.method() === 'POST' && r.url().endsWith('/v1/workstreams')) sent = r.postDataJSON(); });
    let engine = await compose(page);
    await expect(engine.getByRole('radio', { name: 'Default' })).toBeChecked();
    await page.locator('[name=title]').fill('Run at home');
    await page.locator('[name=repo]').fill('sample/atlas');
    await page.locator('#composer-start').click();
    await page.locator('.composer-status a').click();
    await page.locator('.page-title').getByText('Run at home').waitFor();
    assert.equal(sent.engine, 'default');
    await expect(page.locator('.engine-pin')).toHaveCount(0);

    engine = await compose(page);
    await engine.getByRole('radio', { name: 'Dagger Cloud · v1.0.1' }).check();
    await expect(engine).toContainText('an engine of their own in Dagger Cloud');
    await page.locator('[name=title]').fill('Replay the benchmark');
    await page.locator('[name=repo]').fill('sample/atlas');
    await engine.scrollIntoViewIfNeeded();
    await shots(page, screens, 'start');
    await page.locator('#composer-start').click();
    await page.locator('.composer-status a').click();
    await expect(page.locator('.engine-pin')).toHaveText('Dagger Cloud · v1.0.1');
    assert.equal(sent.engine, 'cloud');
  });

  test('Details show the engine it got', async ({ browser, fab, screens }) => {
    const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 } });
    await quiet(page);
    const made = await page.request.post('/v1/workstreams', { data: { path: 'atlas/replay', title: 'Replay the benchmark', repo: 'sample/atlas', engine: 'cloud' } });
    assert(made.ok(), await made.text());
    let session = 'held';
    await page.route('**/v1/workstreams/atlas%2Freplay', async route => {
      const response = await route.fetch();
      const d = await response.json();
      const startedAt = d.workstream.createdAt;
      const engine = { pin: 'v1.0.1', version: 'v1.0.1', name: 'cloud-engine-7' };
      const ended = session === 'held' ? {} : { endedAt: startedAt };
      await route.fulfill({ response, json: { ...d, session, sessions: [{ ws: 'atlas/replay', traceId: '', housekeeping: false, startedAt, engine, ...ended }] } });
    });

    await page.goto('/ws/atlas/replay');
    await page.locator('.rail details.more > summary').click();
    await expect(page.locator('.engine-seen')).toHaveText('Dagger Cloud, pinned to v1.0.1; running v1.0.1 cloud-engine-7');
    await shots(page, screens, 'details');
    session = 'released';
    await page.reload();
    await page.locator('.rail details.more > summary').click();
    await expect(page.locator('.engine-seen')).toHaveText('Dagger Cloud, pinned to v1.0.1; none running');

    await page.setViewportSize({ width: 375, height: 800 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  });
});
