// The app in Dang (web/dang/app): Findings and Usage in one document, under one header.
// Whichever is shown, the other goes on: what was typed in it, and what it has asked.
import assert from 'node:assert/strict';
import { again, answered, card, count, dang, elm, engines, expect, fields, hold, ledger, place, same, scroll, search, seeded, shown, test } from '../dang.mjs';
import { painted, quiet } from '../fixtures.mjs';
import { activity } from '../usage.mjs';

const summary = '**/v1/token-usage/summary?**';
const nav = (page, name) => page.locator('.topbar .nav').getByRole('link', { name, exact: true });
const columns = page => page.locator('.usage-column');
const windows = page => page.locator('.page-title-row .usage-period');

// Opens the page at `at`, noting what must outlast every move within the app: the
// document, and the header and what is in it.
async function begin(page, at) {
  await quiet(page);
  await page.goto(at);
  await page.locator('.topbar').waitFor();
  await page.evaluate(() => { window.shell = Array.from(document.querySelectorAll('.app, .topbar, .topbar .nav, .topbar .nav-link')); });
}
const kept = page => page.evaluate(() => window.shell?.every((el, i) => el === document.querySelectorAll('.app, .topbar, .topbar .nav, .topbar .nav-link')[i]) ?? false);

// The page shown, as the address, header, title and content each have it.
async function at(page, name, query) {
  const [title, heading, other] = name === 'Usage' ? ['Token usage · fab', '.usage', '.findings'] : ['Review findings · fab', '.findings', '.usage'];
  await expect(page.locator(heading)).toBeVisible();
  await expect(page.locator(other)).toHaveCount(0);
  await expect(page).toHaveTitle(title);
  await expect(page.locator('.nav-link.on')).toHaveText([name]);
  await expect(page.locator('[aria-current]')).toHaveText([name]);
  assert.equal(new URL(page.url()).pathname, dang);
  assert.deepEqual(Object.fromEntries(new URL(page.url()).searchParams), query);
  assert.ok(await kept(page), 'one document, one header');
}

const snapshots = async page => page.route(summary, route => route.fulfill({ json: activity() }));

test('a failed history push loads the requested document instead', async ({ open }) => {
  const page = await open();
  await snapshots(page);
  await begin(page, dang);
  await page.evaluate(() => {
    history.pushState = () => { throw new DOMException('History unavailable', 'SecurityError'); };
  });
  await nav(page, 'Usage').click();
  await expect(page).toHaveURL(new URL(dang + '?page=usage', page.url()).href);
  await expect(page.locator('.usage')).toBeVisible();
  assert.equal(await kept(page), false);
});

test('a follow-up begun, Usage and its filters, and back to it', async ({ open }) => {
  const page = await open();
  await snapshots(page);
  await begin(page, dang + '?scope=atlas&q=&all=1');
  const threads = card(page, 'Expired threads'), settled = page.locator('details.finding').first();
  await threads.locator('.finding-evidence > summary').click();
  await settled.locator(':scope > summary').click();
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  await search(page).fill('half-typed');
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form textarea').fill('Keep\ndrafts');
  const found = { scope: 'atlas', q: '', all: '1' };
  const same = async () => {
    await at(page, 'Findings', found);
    assert.deepEqual(await fields(page), { scope: 'atlas', words: 'half-typed', all: true });
    await expect(threads.locator('form input')).toHaveValue('atlas/expiry');
    await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
    await expect(threads.locator('.finding-evidence')).toHaveAttribute('open');
    await expect(settled).toHaveAttribute('open');
    await expect(count(page)).toHaveText(/^\d+ matching$/);
  };
  await same();
  await nav(page, 'Usage').click();
  await at(page, 'Usage', { page: 'usage' });
  await windows(page).getByRole('link', { name: '7d' }).click();
  await at(page, 'Usage', { page: 'usage', window: '7d', by: 'streams', scale: 'tokens' });
  await page.locator('.usage-filter select').selectOption('unknown');
  await expect(page.locator('.usage-controls h2')).toHaveText('2 workstreams');
  await at(page, 'Usage', { page: 'usage', window: '7d', by: 'streams', scale: 'tokens', route: 'unknown' });
  await page.goBack();
  await expect(page.locator('.usage-filter select')).toHaveValue('');
  await page.goBack();
  await at(page, 'Usage', { page: 'usage' });
  await page.goBack();
  await same();
  // Forward and Back again, all in one go.
  await page.evaluate(() => history.go(3));
  await expect(page.locator('.usage-filter select')).toHaveValue('unknown');
  await page.evaluate(() => history.go(-3));
  await same();
  // By the header it is another search: the draft stays, with its finding.
  await nav(page, 'Usage').click();
  await nav(page, 'Findings').click();
  await at(page, 'Findings', {});
  assert.deepEqual(await fields(page), { scope: '', words: '', all: false });
  await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
  await page.goBack();
  await page.goBack();
  await at(page, 'Findings', found);
  await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
});

// What becomes of a save while the reader is on Usage: said when they come back, and
// nothing before that.
const ends = {
  saved: { give: route => route.continue(), says: 'Linked · TASK atlas/expiry', linked: true },
  'refused by fab': { give: route => route.fulfill({ status: 400, json: { error: 'invalid note: no' } }), says: 'invalid note: no', draft: true },
  'saved, and the answer lost': { give: async route => { await route.fetch(); await route.abort(); }, says: 'Save outcome unknown.', draft: true, linked: true, unsure: true },
  'lost before fab had it': { give: route => route.abort(), says: 'Save outcome unknown.', draft: true, unsure: true },
};
for (const [end, { give, says, draft, linked, unsure }] of Object.entries(ends)) for (const when of ['away', 'back']) {
  test(`${end}, once the reader is ${when}: sent once, and said where it belongs`, async ({ open, fab, posts }) => {
    const page = await open();
    await snapshots(page);
    const writes = await hold(page, { of: 'post' });
    await begin(page, dang);
    const threads = card(page, 'Expired threads');
    await threads.getByRole('button', { name: 'Promote to TASK' }).click();
    await threads.locator('form input').fill('atlas/expiry');
    await threads.locator('form textarea').fill('Keep\ndrafts');
    await threads.locator('form input').press('Enter');
    const post = await writes();
    await expect(threads.locator('form [type=submit]')).toHaveText('Saving…');
    await nav(page, 'Usage').click();
    await expect(columns(page)).toHaveCount(12);
    await scroll(page, 200);
    await columns(page).nth(3).focus();
    await expect(columns(page).nth(3)).toHaveAttribute('aria-pressed', 'true');
    const done = page.waitForEvent(says.startsWith('Save outcome') ? 'requestfailed' : 'requestfinished', r => r === post.request());
    const back = async () => {
      await page.goBack();
      await at(page, 'Findings', {});
    };
    if (when === 'away') {
      const before = await page.evaluate(() => [scrollY, document.querySelector('.usage').innerText]);
      await give(post);
      await done;
      await page.waitForTimeout(300);
      // Nothing of it reaches this page: not a word, the focus nor the scrolling.
      assert.deepEqual(await page.evaluate(() => [scrollY, document.querySelector('.usage').innerText]), before);
      await expect(columns(page).nth(3)).toBeFocused();
      await expect(page).toHaveTitle('Token usage · fab');
      await back();
    } else {
      await back();
      await expect(threads.locator('form [type=submit]')).toHaveText('Saving…');
      // Asked for again, and again after another visit, it isn't sent.
      await threads.locator('form input').press('Enter');
      await nav(page, 'Usage').click();
      await at(page, 'Usage', { page: 'usage' });
      await page.goBack();
      await threads.locator('form input').press('Enter');
      await painted(page);
      await give(post);
      await done;
    }
    if (says.startsWith('Linked')) await expect(threads.getByRole('link', { name: says })).toBeVisible();
    else await expect(threads.getByText(says)).toBeVisible();
    await expect(page.locator('.follow-up')).toHaveCount(draft ? 1 : 0);
    if (draft) await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
    if (unsure) {
      // What is there now, by looking: Enter sends nothing.
      await expect(threads.getByText(linked ? 'This finding is now linked to /atlas/expiry' : 'No link at the last check')).toBeVisible();
      await expect(threads.getByRole('button', { name: 'Check again' })).toBeVisible();
      await threads.locator('form input').press('Enter');
      // Nor does another visit forget that it isn't known.
      await nav(page, 'Usage').click();
      await at(page, 'Usage', { page: 'usage' });
      await page.goBack();
      await expect(threads.getByText(says)).toBeVisible();
      await threads.locator('form input').press('Enter');
      await painted(page);
    }
    assert.equal(posts.length, 1);
    assert.deepEqual((await ledger(fab)).links['atlas/conversations/streaming@3:3'], linked ? ['atlas/expiry'] : []);
  });
}

test('each page’s late answers are its own, however often the reader changes pages', async ({ open, fab }) => {
  const page = await open();
  const lists = await hold(page), real = await seeded(fab);
  const asked = [];
  await page.route(summary, route => { asked.push(route); });
  await begin(page, dang + '?all=1');
  const first = await lists();
  for (let i = 0; i < 6; i++) {
    await nav(page, 'Usage').click();
    await nav(page, 'Findings').click();
  }
  await at(page, 'Findings', {});
  await nav(page, 'Usage').click();
  await at(page, 'Usage', { page: 'usage' });
  // As many reads as are of use: one of each, and later what is wanted by then.
  await painted(page);
  assert.deepEqual([asked.length, lists.waiting()], [1, 0]);
  await expect(page.getByText('Loading…')).toBeVisible();
  // Findings' answer comes while Usage waits, and changes nothing here.
  await answered(page, first, { json: real });
  await at(page, 'Usage', { page: 'usage' });
  await expect(page.getByText('Loading…')).toBeVisible();
  const wanted = await lists();
  assert.equal(new URL(wanted.request().url()).searchParams.get('all'), null);
  // And Usage's comes while Findings waits.
  await nav(page, 'Findings').click();
  await answered(page, asked[0], { json: activity() });
  await at(page, 'Findings', {});
  await expect(page.getByText('Loading review history…')).toBeVisible();
  await answered(page, wanted, { json: { ...real, findings: real.findings.slice(0, 3) } });
  // It was asked again meanwhile, by the last visit.
  await answered(page, await lists(), { json: { ...real, findings: real.findings.slice(0, 5) } });
  await expect(count(page)).toHaveText('5 matching');
  await page.goBack();
  await at(page, 'Usage', { page: 'usage' });
  await expect(columns(page)).toHaveCount(12);
});

test('a read that fails while the reader is away is said once they are back', async ({ open, fab }) => {
  const page = await open();
  await snapshots(page);
  const lists = await hold(page);
  await begin(page, dang);
  const list = await lists();
  await nav(page, 'Usage').click();
  await expect(columns(page)).toHaveCount(12);
  await answered(page, list, { status: 500, json: { error: 'database is locked' } });
  await at(page, 'Usage', { page: 'usage' });
  await expect(page.locator('.banner-error')).toHaveCount(0);
  await page.goBack();
  await expect(page.getByRole('alert')).toContainText('database is locked');
  // Coming back asked again.
  await answered(page, await lists(), { json: await seeded(fab, '') });
  await expect(count(page)).toHaveText('26 matching');
  await expect(again(page)).toHaveCount(0);
});

test('Usage that couldn’t be read is read again on coming back, once each time', async ({ open }) => {
  const page = await open();
  const asked = [];
  await page.route(summary, route => { asked.push(route); });
  const next = async n => { await expect.poll(() => asked.length).toBe(n); return asked[n - 1]; };
  const failed = { status: 500, json: { error: 'database is locked' } };
  const banner = page.locator('.usage .banner-error');
  await begin(page, dang);
  await nav(page, 'Usage').click();
  await answered(page, await next(1), failed);
  await expect(banner).toHaveText('database is locked');
  await nav(page, 'Findings').click();
  await at(page, 'Findings', {});
  await page.goBack();
  await at(page, 'Usage', { page: 'usage' });
  // The error is gone while it tries, and there again if it fails again.
  await expect(page.getByText('Loading…')).toBeVisible();
  await expect(banner).toHaveCount(0);
  // Away and back meanwhile asks nothing more.
  await page.goForward();
  await at(page, 'Findings', {});
  await page.goBack();
  await at(page, 'Usage', { page: 'usage' });
  await answered(page, await next(2), failed);
  await expect(banner).toHaveText('database is locked');
  // It doesn't try by itself.
  await page.waitForTimeout(300);
  assert.equal(asked.length, 2);
  // The browser may show this very document again, too.
  await shown(page);
  const third = await next(3);
  await expect(banner).toHaveCount(0);
  await answered(page, third, { json: activity() });
  await expect(columns(page)).toHaveCount(12);
  await expect(banner).toHaveCount(0);
  // One that was read stays, and what was pinned in it.
  await columns(page).nth(3).focus();
  await page.goForward();
  await at(page, 'Findings', {});
  await page.goBack();
  await expect(columns(page).nth(3)).toHaveAttribute('aria-pressed', 'true');
  await shown(page);
  await expect(columns(page).nth(3)).toHaveAttribute('aria-pressed', 'true');
  await painted(page);
  assert.equal(asked.length, 3);
});

test('a link to where the reader is adds nothing to the history', async ({ open }) => {
  const page = await open();
  await snapshots(page);
  await begin(page, dang + '?page=usage');
  await expect(columns(page)).toHaveCount(12);
  const entries = () => page.evaluate(() => history.length);
  const first = await entries();
  await nav(page, 'Findings').click();
  await at(page, 'Findings', {});
  assert.equal(await entries(), first + 1);
  for (let i = 0; i < 3; i++) await nav(page, 'Findings').click();
  await at(page, 'Findings', {});
  assert.equal(await entries(), first + 1);
  await page.goBack();
  await at(page, 'Usage', { page: 'usage' });
  for (let i = 0; i < 2; i++) await nav(page, 'Usage').click();
  assert.equal(await entries(), first + 1);
  // As it is on a first load, with no address of its own yet.
  await page.goto(dang);
  await expect(count(page)).toBeVisible();
  const loaded = await entries();
  await nav(page, 'Findings').click();
  await expect(count(page)).toHaveText('26 matching');
  assert.equal(await entries(), loaded);
  // Another search is another entry, and so is the way out of it.
  await search(page).fill('cursor');
  await search(page).press('Enter');
  await page.waitForURL(/q=cursor/);
  await expect(count(page)).toHaveText(/^\d matching$/);
  await nav(page, 'Findings').click();
  await expect(count(page)).toHaveText('26 matching');
  assert.deepEqual(await fields(page), { scope: '', words: '', all: false });
  assert.equal(await entries(), loaded + 2);
  await page.goBack();
  await expect(count(page)).toHaveText(/^\d matching$/);
  assert.equal((await fields(page)).words, 'cursor');
  await page.goBack();
  await expect(count(page)).toHaveText('26 matching');
  assert.equal(new URL(page.url()).search, '');
});

// One read of the list at a time: another search waits for the one before it.
for (const [end, answer] of Object.entries({
  answered: real => ({ json: real }), refused: () => ({ status: 500, json: { error: 'database is locked' } }), 'cut off': () => null,
})) test(`searches made while a slow one is read: the last is what shows, that one ${end}`, async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), all = await seeded(fab), found = await seeded(fab, '?q=cursor');
  await begin(page, dang);
  await answered(page, await lists(), { json: await seeded(fab, '') });
  // One finding saved, and another's draft.
  const threads = card(page, 'Expired threads'), other = card(page, 'Legend disappears');
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  await threads.locator('form input').fill('atlas/expiry');
  await page.getByLabel('Include settled').check();
  await search(page).press('Enter');
  await page.waitForURL(/all=1/);
  const slow = await lists();
  await threads.locator('form input').press('Enter');
  await expect(threads.getByText('Saved. Reading the link…')).toBeVisible();
  await expect(threads.locator('form')).toHaveCount(0);
  await page.evaluate(() => {
    window.said = new Set();
    const note = () => document.querySelectorAll('.finding-count, .finding-notice').forEach(el => { if (el.textContent) window.said.add(el.textContent); });
    new MutationObserver(note).observe(document.querySelector('.page'), { subtree: true, childList: true, characterData: true });
    note();
  });
  for (const [words, settled] of [['panoramic', true], ['cursor', false]]) {
    await page.getByLabel('Include settled').setChecked(settled);
    await search(page).fill(words);
    await search(page).press('Enter');
    await page.waitForURL(new RegExp('q=' + words));
    // It says that it is reading, and has no results of another search.
    await expect(page.getByText('Loading review history…')).toBeVisible();
    await expect(count(page)).toHaveCount(0);
    await expect(threads.getByText('Saved. Reading the link…')).toBeVisible();
  }
  await expect(other).toHaveCount(0);
  assert.equal(lists.waiting(), 0);
  const response = answer(all);
  if (response) await answered(page, slow, response);
  else await slow.abort();
  const last = await lists();
  assert.deepEqual(Object.fromEntries(new URL(last.request().url()).searchParams), { scope: '', q: 'cursor' });
  await expect(page.getByText('Loading review history…')).toBeVisible();
  await answered(page, last, { json: found });
  await expect(count(page)).toHaveText(`${found.findings.length} matching`);
  await painted(page);
  assert.deepEqual(await page.evaluate(() => Array.from(window.said)), ['Loading review history…', `${found.findings.length} matching`]);
  assert.equal(lists.waiting(), 0);
  // The save's own read says what is linked, though this search hasn't the finding.
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  assert.equal(posts.length, 1);
});

test('a draft stays through searches made while a slow one is read', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page);
  await begin(page, dang);
  await answered(page, await lists(), { json: await seeded(fab, '') });
  const threads = card(page, 'Expired threads');
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form textarea').fill('Keep\ndrafts');
  await page.getByLabel('Include settled').check();
  await search(page).press('Enter');
  const slow = await lists();
  await search(page).fill('cursor');
  await search(page).press('Enter');
  await page.waitForURL(/q=cursor/);
  const same = async () => {
    await expect(threads.locator('form input')).toHaveValue('atlas/expiry');
    await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
  };
  await same();
  await answered(page, slow, { json: await seeded(fab) });
  await same();
  await answered(page, await lists(), { json: await seeded(fab, '?q=cursor&all=1') });
  await expect(count(page)).toHaveText(/^\d+ matching$/);
  await same();
  assert.deepEqual(posts, []);
});

for (const engine of engines) test(`Back is where the reader was, a link is the top, on each page and between searches, in ${engine}`, async ({ open }) => {
  const page = await open({ engine, viewport: { width: 1000, height: 600 } });
  await page.route(summary, route => route.fulfill({ json: activity(true) }));
  await begin(page, dang + '?all=1');
  await expect(count(page)).toHaveText('46 matching');
  await scroll(page, 2500);
  const deep = await place(page);
  await nav(page, 'Usage').click();
  await expect(columns(page)).toHaveCount(24);
  assert.equal(await page.evaluate(() => scrollY), 0);
  await page.getByRole('link', { name: 'Agents', exact: true }).click();
  await expect(columns(page)).toHaveCount(240);
  await page.locator('.usage-scroll').evaluate(el => { el.scrollLeft = -700; });
  await columns(page).nth(150).focus();
  await scroll(page, 150);
  const across = await page.locator('.usage-scroll').evaluate(el => el.scrollLeft);
  await nav(page, 'Findings').click();
  await expect(count(page)).toHaveText('26 matching');
  assert.equal(await page.evaluate(() => scrollY), 0);
  // By the button, for the field would come into sight to be typed in.
  await search(page).fill('cursor');
  await scroll(page, 900);
  const near = await place(page);
  await page.getByRole('button', { name: 'Search' }).evaluate(el => el.click());
  await page.waitForURL(/q=cursor/);
  await expect(count(page)).toHaveText(/^\d matching$/);
  await page.goBack();
  await expect(count(page)).toHaveText('26 matching');
  same(await place(page), near);
  await page.goBack();
  await expect(columns(page).nth(150)).toHaveAttribute('aria-pressed', 'true');
  assert.deepEqual(await page.evaluate(() => [scrollY, document.querySelector('.usage-scroll').scrollLeft]), [150, across]);
  await page.goBack();
  await expect(columns(page)).toHaveCount(24);
  await page.goBack();
  await expect(count(page)).toHaveText('46 matching');
  same(await place(page), deep);
});

for (const engine of engines) test(`Back before the list is there: at once, and never again, in ${engine}`, async ({ open, fab }) => {
  const page = await open({ engine, viewport: { width: 1000, height: 600 } });
  await page.route(summary, route => route.fulfill({ json: activity() }));
  const lists = await hold(page), all = await seeded(fab), found = await seeded(fab, '?q=cursor');
  const y = () => page.evaluate(() => Math.round(scrollY));
  const list = async json => {
    await answered(page, await lists(), { json });
    await expect(count(page)).toHaveText(`${json.findings.length} matching`);
  };
  const loading = page.getByText('Loading review history…');
  await begin(page, dang + '?all=1');
  await list(all);
  await scroll(page, 1500);
  // What else is kept in the entry stays there.
  await page.evaluate(() => history.replaceState({ ...history.state, other: 'kept' }, ''));
  const left = await place(page);
  await page.getByLabel('Include settled').evaluate(el => { el.checked = false; });
  await search(page).evaluate(el => { el.value = 'cursor'; el.form.requestSubmit(); });
  await page.waitForURL(/q=cursor/);
  assert.equal(await y(), 0);
  await list(found);
  await page.goBack();
  await expect(loading).toBeInViewport();
  assert.equal(await y(), 1500);
  await list(all);
  same(await place(page), left);
  assert.equal(await page.evaluate(() => history.state.other), 'kept');
  // A reader who goes on from there isn't put back by the answer.
  await page.goForward();
  await page.waitForURL(/q=cursor/);
  await list(found);
  await page.goBack();
  await expect(loading).toBeInViewport();
  await page.mouse.move(500, 300);
  await page.mouse.wheel(0, -400);
  await expect.poll(y).toBe(1100);
  await list(all);
  assert.equal(await y(), 1100);
  // Nor by one that comes once they are elsewhere: each entry has its own place.
  await nav(page, 'Usage').click();
  await expect(columns(page)).toHaveCount(12);
  await scroll(page, 60);
  await page.goBack();
  assert.equal(await y(), 1100);
  await page.goForward();
  await at(page, 'Usage', { page: 'usage' });
  assert.equal(await y(), 60);
  await answered(page, await lists(), { json: all });
  await painted(page);
  assert.equal(await y(), 60);
  // Another document has the places too. Playwright's own reload adds an entry in Firefox.
  const loaded = page.waitForEvent('load');
  await page.evaluate(() => { location.reload(); });
  await loaded;
  await expect(columns(page)).toHaveCount(12);
  await page.goBack();
  await expect(loading).toBeInViewport();
  assert.equal(await y(), 1100);
  await list(all);
  assert.equal(await y(), 1100);
});

for (const engine of engines) test(`Back to a chart that is read again: there once it can be, in ${engine}`, async ({ open }) => {
  const page = await open({ engine, viewport: { width: 1000, height: 600 } });
  const asked = [];
  await page.route(summary, route => { asked.push(route); });
  const chart = async n => {
    await expect.poll(() => asked.length).toBe(n);
    await answered(page, asked[n - 1], { json: activity() });
    await expect(columns(page)).toHaveCount(12);
  };
  const y = () => page.evaluate(() => Math.round(scrollY));
  await begin(page, dang + '?page=usage');
  await chart(1);
  await scroll(page, 120);
  await windows(page).getByRole('link', { name: '7d' }).evaluate(el => el.click());
  await chart(2);
  assert.equal(await y(), 0);
  await page.goBack();
  await expect(page.getByText('Loading…')).toBeVisible();
  await chart(3);
  await expect.poll(y).toBe(120);
  await page.goForward();
  await chart(4);
  await page.goBack();
  await expect(page.getByText('Loading…')).toBeVisible();
  // The reader does something first.
  await page.keyboard.press('Home');
  await chart(5);
  await painted(page);
  assert.equal(await y(), 0);
});

const ways = {
  'a reload': async page => {
    const loaded = page.waitForEvent('load');
    await page.evaluate(() => { location.reload(); });
    await loaded;
  },
  'Back from another document': async page => {
    await page.goto('/how-it-works');
    await page.goBack();
  },
};
for (const engine of engines) for (const [way, go] of Object.entries(ways)) test(`a chart read late after ${way}: where it was left, in ${engine}`, async ({ open }) => {
  const page = await open({ engine, viewport: { width: 1000, height: 400 } });
  const asked = [];
  await page.route(summary, route => { asked.push(route); });
  const y = () => page.evaluate(() => Math.round(scrollY));
  const chart = async n => {
    await expect.poll(() => asked.length).toBe(n);
    await expect(page.getByText('Loading…')).toBeVisible();
    await answered(page, asked[n - 1], { json: activity() });
    await expect(columns(page)).toHaveCount(12);
    await painted(page);
  };
  await begin(page, dang + '?page=usage');
  await chart(1);
  assert.equal(await y(), 0);
  await scroll(page, 300);
  assert.equal(await y(), 300);
  for (const n of [2, 3]) {
    await go(page);
    await chart(n);
    assert.equal(await y(), 300);
  }
  // Another entry of the same address has no place yet.
  await page.goto('/how-it-works');
  await page.goto(dang + '?page=usage');
  await chart(4);
  assert.equal(await y(), 0);
  // A reader who does something first stays, and that is then where it was left.
  // Firefox itself puts them back in a new document, unless what they do scrolls.
  if (engine === 'firefox') return;
  await scroll(page, 300);
  await go(page);
  await expect(page.getByText('Loading…')).toBeVisible();
  await page.keyboard.press('Home');
  await chart(5);
  assert.equal(await y(), 0);
  await go(page);
  await chart(6);
  assert.equal(await y(), 0);
});

test('the links are links: a new tab, a copy, a reload and a direct load', async ({ open }) => {
  const page = await open();
  await page.context().route(summary, route => route.fulfill({ json: activity() }));
  await begin(page, dang + '?scope=atlas&q=');
  await expect(count(page)).toBeVisible();
  const there = page.url();
  // With a key for a tab of its own, this one stays.
  for (const [name, title] of [['Usage', 'Token usage · fab'], ['Findings', 'Review findings · fab']]) {
    const opened = page.context().waitForEvent('page');
    await nav(page, name).click({ modifiers: ['ControlOrMeta'] });
    const tab = await opened;
    await expect(tab).toHaveTitle(title);
    await expect(tab.locator('.nav-link.on')).toHaveText([name]);
    await tab.close();
  }
  assert.equal(page.url(), there);
  await at(page, 'Findings', { scope: 'atlas', q: '' });
  const href = await nav(page, 'Usage').evaluate(a => a.href);
  assert.equal(href, new URL(dang + '?page=usage', there).href);
  // The rest of the header is the current UI's.
  assert.deepEqual(await page.locator('.topbar a').evaluateAll(all => all.map(a => [a.textContent, a.getAttribute('href')])), [
    ['fab', '/'], ['Home', '?page=home'], ['Conversations', '?page=conversations'], ['Notes', '/notes'], ['Sessions', '/sessions'],
    ['Usage', '?page=usage'], ['Findings', '?'], ['Settings', '/settings'], ['How it works', '/how-it-works'],
  ]);
  await page.goto(href + '&window=7d&by=agents&scale=share');
  await expect(columns(page)).toHaveCount(60);
  const shown = await page.locator('.usage').innerText();
  await page.reload();
  await expect(columns(page)).toHaveCount(60);
  assert.equal(await page.locator('.usage').innerText(), shown);
  // Leaving for the current UI is a load, and Back to here is right.
  await nav(page, 'Settings').click();
  await page.waitForURL(url => url.pathname === '/settings');
  await page.goBack();
  await expect(columns(page)).toHaveCount(60);
  await expect(page.locator('.nav-link.on')).toHaveText(['Usage']);
  // An address with no page, or one there isn't, is Findings.
  for (const query of ['', '?q=cursor', '?page=', '?page=nothing&q=cursor', '?page=findings']) {
    await page.goto(dang + query);
    await expect(count(page)).toBeVisible();
    await expect(page.locator('.nav-link.on')).toHaveText(['Findings']);
    assert.equal((await fields(page)).words, query.includes('cursor') ? 'cursor' : '');
  }
});

for (const engine of engines) test(`the scheme menu by keyboard, then Back to a draft in ${engine}`, async ({ open }) => {
  const page = await open({ engine });
  await snapshots(page);
  await begin(page, dang);
  const threads = card(page, 'Expired threads');
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  const draft = threads.locator('form textarea');
  await draft.fill('Keep drafts');
  await draft.evaluate(el => el.setSelectionRange(2, 6));
  const trigger = page.getByLabel('colour scheme'), filter = page.getByLabel('search schemes');
  const palette = trigger.locator('svg[aria-hidden=true]');
  await expect(palette).toBeVisible();
  const stroke = await palette.evaluate(el => getComputedStyle(el).stroke);
  await trigger.press('Enter');
  await expect(filter).toBeFocused();
  await filter.fill('dracula');
  await page.keyboard.press('Tab'); // Automatic
  await page.keyboard.press('Tab');
  const dracula = page.locator('.picker-item[title=dracula]');
  await expect(dracula).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(dracula).toHaveAttribute('aria-pressed', 'true');
  await expect(dracula.locator('svg.icon')).toBeVisible();
  await expect(palette).not.toHaveCSS('stroke', stroke);
  await expect(dracula).toBeFocused();
  await page.keyboard.press('Escape');
  await expect(filter).toBeHidden();
  await expect(trigger).toBeFocused();
  assert.deepEqual(await draft.evaluate(el => [el.value, el.selectionStart, el.selectionEnd]), ['Keep drafts', 2, 6]);
  await nav(page, 'Usage').click();
  await expect(columns(page).first()).toBeVisible();
  await trigger.click();
  await expect(filter).toBeFocused();
  await expect(filter).toHaveValue('');
  await expect(dracula).toHaveAttribute('aria-pressed', 'true');
  await page.locator('.picker-label').first().click();
  await page.keyboard.press('Escape');
  await expect(trigger).toBeFocused();
  await trigger.click();
  await expect(filter).toBeFocused();
  await page.goBack();
  await expect(draft).toHaveValue('Keep drafts');
  await expect(palette).toBeVisible();
  await expect(palette).not.toHaveCSS('stroke', stroke);
  await expect(filter).toBeHidden();
  assert.ok(await kept(page));
});

test('the header by keyboard, in both versions', async ({ open }) => {
  const page = await open();
  await snapshots(page);
  const pages = ['Home', 'Conversations', 'Notes', 'Sessions', 'Usage', 'Findings', 'Settings', 'How it works'];
  const tabbed = async () => {
    await page.locator('.topbar .logo').focus();
    const names = [];
    for (const _ of pages) {
      await page.keyboard.press('Tab');
      names.push(await page.evaluate(() => document.activeElement.ariaLabel ?? document.activeElement.textContent));
    }
    return names;
  };
  for (const url of [elm, '/usage', dang, dang + '?page=usage']) {
    await page.goto(url);
    await page.locator('.topbar .nav-link').first().waitFor();
    assert.deepEqual(await tabbed(), pages, url);
  }
  await begin(page, dang);
  await nav(page, 'Usage').focus();
  await page.keyboard.press('Enter');
  await at(page, 'Usage', { page: 'usage' });
  // The reader goes on in the header.
  await expect(nav(page, 'Usage')).toBeFocused();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Enter');
  await at(page, 'Findings', {});
  await expect(nav(page, 'Findings')).toBeFocused();
});

for (const width of [320, 360, 740, 1201]) test(`the header fits ${width} pixels, in both versions`, async ({ open, screens }) => {
  const page = await open({ viewport: { width, height: 740 }, hasTouch: true });
  await snapshots(page);
  for (const [name, url] of [['Findings', elm], ['Usage', '/usage'], ['Findings', dang], ['Usage', dang + '?page=usage']]) {
    await page.goto(url);
    await page.locator('.nav-link.on').waitFor();
    await expect(page.locator('.nav-link.on')).toHaveAccessibleName(name);
    const spots = await page.locator('.topbar .nav-link').evaluateAll(all => all.map(el => {
      const { left, right, width, height } = el.getBoundingClientRect();
      return { left, right, width, height, hit: el.contains(document.elementFromPoint(left + width / 2, el.getBoundingClientRect().top + height / 2)) };
    }));
    assert.equal(spots.length, 8);
    for (const { left, right, width: w, hit } of spots) assert.ok(left >= 0 && right <= width && w > 19 && hit, `${url}: ${JSON.stringify(spots)}`);
    assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), url);
    // Its labels are whole, or not there.
    assert.ok(await page.locator('.topbar .nav').evaluate(el => el.scrollWidth <= el.clientWidth && el.clientHeight < 40), url);
  }
  await nav(page, 'Findings').tap();
  await expect(page.locator('.findings')).toBeVisible();
  await page.screenshot({ path: `${screens}/header-${width}.png` });
});
