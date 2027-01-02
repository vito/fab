// Coming back to the Findings page in Dang as a new document, its list late: the
// browser's own scroll position, with room for it. Playwright turns the
// back/forward cache off; dang-findings-kept.spec.mjs has it on.
import assert from 'node:assert/strict';
import { again, answered, count, dang, engines, expect, hold, leave, place, same, scroll, seeded, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

const list = page => page.locator('.review-history');
const loading = page => page.getByText('Loading review history…');

// Opens the page deep in its list, whose answers wait from then on.
async function deep(page, fab, y = 3000) {
  const next = await hold(page);
  const real = await seeded(fab);
  const give = async () => {
    await answered(page, await next(), { json: real });
    await count(page).waitFor();
  };
  await page.goto(dang + '?all=1');
  await give();
  await scroll(page, y);
  return { next, give };
}

test('Back and reload, before the list is there', async ({ open, fab }) => {
  const page = await open();
  const { give } = await deep(page, fab);
  for (const go of ['goBack', 'goBack', 'reload']) {
    const left = go === 'reload' ? await place(page) : await leave(page);
    await page[go]();
    await expect(loading(page)).toBeInViewport();
    assert.equal((await place(page)).y, left.y, 'there before the list');
    await give();
    same(await place(page), left);
    await expect(list(page)).not.toHaveAttribute('style', /./);
    await scroll(page, left.y + 700);
  }
});

test('a new load asks for no room, and starts at the top', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  await page.goto(dang);
  await expect(loading(page)).toBeVisible();
  assert(await page.evaluate(() => document.documentElement.scrollHeight <= innerHeight + 1));
  await answered(page, await next(), { json: await seeded(fab) });
  assert.equal((await place(page)).y, 0);
});

test('left again before the list came', async ({ open, fab }) => {
  const page = await open();
  const { next, give } = await deep(page, fab);
  const left = await leave(page);
  await page.goBack();
  await expect(loading(page)).toBeInViewport();
  await next();
  await page.goForward();
  await page.waitForURL(/\/ws\//);
  await page.locator('.nav-link').first().waitFor();
  await page.goBack();
  await expect(loading(page)).toBeInViewport();
  await give();
  same(await place(page), left);
});

test('one search twice in the history, each at its own place', async ({ open, fab }) => {
  const page = await open();
  const { give } = await deep(page, fab, 1500);
  const one = await leave(page);
  await page.goto(dang + '?all=1');
  await give();
  assert.equal((await place(page)).y, 0);
  await scroll(page, 4000);
  const two = await leave(page);
  const back = async want => {
    await page.goBack();
    await page.waitForURL(url => url.pathname === dang);
    await give();
    same(await place(page), want);
  };
  await back(two);
  await page.goBack();
  await page.waitForURL(/\/ws\//);
  await back(one);
  await page.goForward();
  await page.waitForURL(/\/ws\//);
  await page.goForward();
  await page.waitForURL(url => url.pathname === dang);
  await give();
  same(await place(page), two);
});

test('the read fails where the reader was, and trying again shows the list there', async ({ open, fab }) => {
  const page = await open();
  const { next, give } = await deep(page, fab);
  const left = await leave(page);
  await page.goBack();
  await answered(page, await next(), { status: 500, json: { error: 'database is locked' } });
  await expect(page.getByRole('alert')).toBeInViewport({ ratio: 1 });
  assert.equal((await place(page)).y, left.y);
  // Left and back again in that state, too.
  await page.goto('/how-it-works');
  await page.goBack();
  await answered(page, await next(), { status: 500, json: { error: 'database is locked' } });
  assert.equal((await place(page)).y, left.y);
  await again(page).click();
  await give();
  same(await place(page), left);
});

for (const engine of engines) test(`scrolling while trying again by keyboard in ${engine}`, async ({ open, fab }) => {
  const page = await open({ engine });
  const { next, give } = await deep(page, fab, 2100);
  await page.evaluate(() => document.fonts.ready);
  const want = await place(page);
  const height = () => page.evaluate(() => document.documentElement.scrollHeight);
  const full = await height();
  await scroll(page, 3000);
  await leave(page);
  await page.goBack();
  await expect(loading(page)).toBeInViewport();
  await answered(page, await next(), { status: 500, json: { error: 'database is locked' } });
  await expect(again(page)).toBeInViewport();
  assert.equal((await place(page)).y, 3000);
  // Removing the focused button can force layout before the rows are mounted.
  await again(page).evaluate(button => button.addEventListener('focusout', () => {
    void document.documentElement.scrollHeight;
  }));
  await again(page).press('Enter');
  await expect(page.getByRole('button', { name: 'Trying again…' })).toBeFocused();
  await scroll(page, want.y);
  await give();
  await expect(count(page)).toBeFocused();
  await page.evaluate(() => document.fonts.ready);
  same(await place(page), want);
  assert.equal(await height(), full);
});

test('a reader who scrolls first stays where they went', async ({ open, fab }) => {
  const page = await open();
  const { give } = await deep(page, fab);
  await leave(page);
  await page.goBack();
  await expect(loading(page)).toBeInViewport();
  const before = (await place(page)).y;
  await page.mouse.move(600, 500);
  await page.mouse.wheel(0, -900);
  await expect.poll(async () => (await place(page)).y).toBe(before - 900);
  await painted(page);
  await give();
  assert.equal((await place(page)).y, before - 900);
});

test('a list shorter than it was ends the page', async ({ open, fab }) => {
  const page = await open();
  const { next } = await deep(page, fab);
  await leave(page);
  await page.goBack();
  const real = await seeded(fab);
  await answered(page, await next(), { json: { ...real, findings: real.findings.slice(0, 8) } });
  await expect(count(page)).toHaveText('8 matching');
  const [y, end] = await page.evaluate(() => [scrollY, document.documentElement.scrollHeight - innerHeight]);
  assert(Math.abs(y - end) <= 1, `at ${y}, the end is ${end}`);
});
