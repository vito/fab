import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { held: true } });

test('a change before the stream opens is not missed', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  page.setDefaultTimeout(8000);
  let reads = 0; // by the current document
  page.on('framenavigated', () => { reads = 0; });
  page.on('request', r => { if (new URL(r.url()).pathname === '/v1/needs') reads++; });
  // The page has read everything, but isn't listening yet.
  const late = async load => {
    const opening = Promise.withResolvers();
    await page.route('**/v1/events?*', route => opening.resolve(route), { times: 1 });
    await load();
    return opening.promise;
  };
  const ask = async (id, text) => {
    const res = await page.request.post('/v1/notes', { data: { id, kind: 'QUESTION', text, blocking: true, options: ['Yes', 'No'] } });
    assert(res.ok(), await res.text());
  };

  const waiting = page.locator('#floor-needs .floor-heading .inbox-count');
  const home = await late(() => page.goto('/'));
  const before = Number(await waiting.innerText());
  await ask('fab/demo/prompts/early', 'Ask early?');
  await home.continue();
  await expect(waiting).toHaveText(String(before + 1));

  // Nothing changed: the page is read once. The demo's workstreams may still
  // be starting, and what they record is a change: try again after it.
  const latest = async () => (await (await page.request.get('/')).text()).match(/name="fab-cursor" content="(\d+)"/)[1];
  await expect(async () => {
    await page.reload();
    await page.locator('.live.up').waitFor();
    await page.locator('.floor-need').first().waitFor();
    await page.waitForTimeout(500);
    assert.equal(await latest(), await page.locator('meta[name="fab-cursor"]').getAttribute('content'));
  }).toPass({ timeout: 60_000 });
  assert.equal(reads, 1);

  // Another page of the same document follows a stream of its own.
  const scoped = await late(() => page.locator('[data-card="fab/demo/prompts"]').click());
  await page.locator('.rail').getByText('Ask early?').first().waitFor();
  await ask('fab/demo/prompts/later', 'Ask later?');
  await scoped.continue();
  await expect(page.locator('.rail').getByText('Ask later?').first()).toBeVisible();
});
