// Coming back to the very document of the Findings page in Dang, which the
// browser kept in its back/forward cache.
import assert from 'node:assert/strict';
import { answered, count, dang, expect, fields, hold, leave, place, scroll, search, seeded, test } from '../dang.mjs';

test.use({ launchOptions: { ignoreDefaultArgs: ['--disable-back-forward-cache'] } });

// A kept page doesn't load again, which is what goBack waits for.
async function back(page) {
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(at => location.pathname === at, dang);
}

test('Back shows the page as it was left, then what has changed since', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab);
  await page.addInitScript(() => addEventListener('pageshow', e => { window.kept = e.persisted; }));
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: real });
  await search(page).fill('half-typed');
  const evidence = page.locator('.finding-evidence').nth(20);
  for (const times of [1, 2]) {
    await scroll(page, 2400 + 300 * times);
    await evidence.evaluate(el => { el.open = true; });
    const left = await leave(page);
    await back(page);
    assert.equal(await page.evaluate(() => window.kept), true, 'the browser kept the page');
    // Only now does it ask again, with the last list still there.
    const asked = await next();
    await expect(count(page)).toHaveText('46 matching · Checking for changes…');
    assert.deepEqual(await place(page), left);
    await answered(page, asked, { json: real });
    await expect(count(page)).toHaveText('46 matching');
    assert.deepEqual(await place(page), left);
    await expect(search(page)).toHaveValue('half-typed');
    await expect(evidence).toHaveAttribute('open');
  }
  await leave(page);
  await back(page);
  await answered(page, await next(), { json: { ...real, findings: real.findings.slice(1) } });
  await expect(count(page)).toHaveText('45 matching');
});

test('Back from the next search, the fields say what this one was', async ({ open }) => {
  const page = await open();
  await page.goto(dang + '?scope=atlas&q=cursor');
  const before = await count(page).innerText();
  await search(page).fill('panoramic');
  await page.getByLabel('Include settled').check();
  await search(page).press('Enter');
  await page.waitForURL(/panoramic/);
  await count(page).waitFor();
  await back(page);
  await expect(count(page)).toHaveText(before);
  assert.deepEqual(await fields(page), { scope: 'atlas', words: 'cursor', all: false });
});
