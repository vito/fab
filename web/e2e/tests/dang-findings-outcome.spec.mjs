// What the page in Dang says and does when it can't tell what came of a save, or
// when only the reading after it fails. It never posts again by itself.
import assert from 'node:assert/strict';
import { again, answered, card, count, dang, endpoint, expect, hold, ledger, search, seeded, shown, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

const expired = 'atlas/conversations/streaming@3:3';
const locked = { status: 500, json: { error: 'database is locked' } };
const threads = page => card(page, 'Expired threads');
const unknown = page => threads(page).getByText('Save outcome unknown. Check the current link before submitting again.');
const none = page => threads(page).getByText('No link at the last check. A late save can still appear.');
const linked = (page, path) => threads(page).getByRole('link', { name: `Linked · TASK ${path}` });
const button = (page, name) => threads(page).getByRole('button', { name, exact: true });
const field = page => threads(page).locator('form input');

// A new TASK's draft, sent.
async function submit(page, path = 'atlas/expiry', action = 'Promote to TASK') {
  await page.goto(dang + '?scope=atlas');
  await count(page).waitFor();
  await search(page).fill('half-typed');
  await button(page, action).click();
  await field(page).fill(path);
  await field(page).press('Enter');
}

// What becomes of the page's posts: `f` of each one's route.
const writes = (page, f) => page.route(endpoint, route => route.request().method() === 'POST' ? f(route) : route.fallback());

// Another's follow-up of the same finding.
const link = (page, task) => page.request.post('/v1/findings', { data: { rejected: [], ref: expired, action: 'link', task, text: '' } });

// The answer to a read of that finding, as it is now.
const alone = async fab => ({ json: await seeded(fab, `?ref=${encodeURIComponent(expired)}`) });

// The draft is as it was sent, and nothing sends it.
async function stands(page) {
  await expect(field(page)).toHaveValue('atlas/expiry');
  await expect(threads(page).locator('form textarea')).toHaveValue('Expired threads can lose unsent drafts on reload');
  await field(page).press('Enter');
  await threads(page).locator('form [type=submit]').click({ force: true });
  await button(page, 'Check again').click();
  await expect(search(page)).toHaveValue('half-typed');
  await painted(page);
}

test('saved, and the list can’t be read: both are said, and only the reading is tried again', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page);
  await page.goto(dang + '?scope=atlas');
  const real = await seeded(fab, '');
  await answered(page, await next(), { json: real });
  await search(page).fill('half-typed');
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await field(page).press('Enter');
  const read = await next();
  // What was searched for, not what is typed.
  assert.equal(new URL(read.request().url()).search, '?scope=atlas&q=');
  await expect(threads(page).getByText('Saved. Reading the link…')).toBeVisible();
  await expect(threads(page).locator('form')).toHaveCount(0);
  await answered(page, read, locked);
  await expect(threads(page).getByText('Saved. The link can’t be shown, as reading it failed.')).toBeVisible();
  await expect(page.getByRole('alert')).toContainText('database is locked');
  await expect(count(page)).toHaveText(`${real.findings.length} matching when last read`);
  // Nothing offers to do it again.
  await expect(threads(page).locator('.scope-actions button')).toHaveText(['Check again']);
  await again(page).click();
  await answered(page, await next(), { json: await seeded(fab, '') });
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await expect(page.getByRole('alert')).toHaveCount(0);
  await expect(search(page)).toHaveValue('half-typed');
  assert.equal(posts.length, 1);
});

test('a list read before the save doesn’t undo it', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page);
  const before = { json: await seeded(fab, '') };
  await page.goto(dang + '?scope=atlas');
  await answered(page, await next(), before);
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await shown(page);
  const early = await next();
  await field(page).press('Enter');
  await expect(threads(page).getByText('Saved. Reading the link…')).toBeVisible();
  // One read at a time: the next waits for this one, which then counts for nothing.
  assert.equal(next.waiting(), 0);
  await answered(page, early, before);
  await expect(threads(page).getByText('Saved. Reading the link…')).toBeVisible();
  await expect(button(page, 'Promote to TASK')).toHaveCount(0);
  await answered(page, await next(), { json: await seeded(fab, '') });
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.equal(posts.length, 1);
});

test('the answer lost after the save: what is linked now is shown, and it isn’t sent again', async ({ open, fab, posts }) => {
  const page = await open();
  await writes(page, async route => {
    expect((await route.fetch()).status()).toBe(200);
    await route.abort('connectionreset');
  });
  await submit(page);
  await expect(unknown(page)).toBeVisible();
  await expect(threads(page).getByText('Why: the connection was lost.')).toBeVisible();
  await expect(threads(page).getByText('This finding is now linked to /atlas/expiry, the path in this draft.')).toBeVisible();
  await stands(page);
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await expect(button(page, 'Edit and submit again')).toHaveCount(0);
  await button(page, 'Discard draft').click();
  await expect(threads(page).locator('form')).toHaveCount(0);
  await page.reload();
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.equal(posts.length, 1);
  assert.deepEqual((await ledger(fab)).links[expired], ['atlas/expiry']);
});

test('nothing saved: another submission only after a look, and by choice', async ({ open, fab, posts }) => {
  const page = await open();
  let lost = true;
  await writes(page, route => lost ? route.abort('connectionreset') : route.continue());
  await submit(page);
  await expect(none(page)).toBeVisible();
  await stands(page);
  await expect(none(page)).toBeVisible();
  // Nor is another finding's taken up while this one is open.
  await card(page, 'cursor flickers').getByRole('button', { name: 'Link existing' }).click({ force: true });
  await expect(threads(page).locator('form')).toHaveCount(1);
  assert.equal(posts.length, 1);
  lost = false;
  await button(page, 'Edit and submit again').press('Enter');
  await expect(unknown(page)).toHaveCount(0);
  // The button is gone, and Enter does nothing where it was.
  await page.keyboard.press('Enter');
  await painted(page);
  assert.equal(posts.length, 1);
  await threads(page).locator('form textarea').fill('Keep drafts');
  await button(page, 'Create TASK').click();
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.deepEqual(posts.map(p => p.text), ['Expired threads can lose unsent drafts on reload', 'Keep drafts']);
  assert((await ledger(fab)).tasks['atlas/expiry'].text.startsWith('Keep drafts'));
});

test('saved after the first look: the next one shows it, and so would sending it again', async ({ open, fab, posts }) => {
  for (const looks of [true, false]) {
    const page = await open();
    const ref = looks ? threads : page => card(page, 'Inactive tabs');
    const path = looks ? 'atlas/expiry' : 'atlas/wake';
    let late;
    await writes(page, async route => {
      if (late) return route.continue();
      late = route.request().postDataJSON();
      await route.abort('connectionreset');
    });
    await page.goto(dang + '?scope=atlas');
    await ref(page).getByRole('button', { name: 'Promote to TASK' }).click();
    await ref(page).locator('form input').fill(path);
    await ref(page).locator('form input').press('Enter');
    await expect(ref(page).getByText('No link at the last check. A late save can still appear.')).toBeVisible();
    if (!looks) await ref(page).getByRole('button', { name: 'Edit and submit again' }).click();
    expect((await page.request.post('/v1/findings', { data: late })).status()).toBe(200);
    if (looks) {
      await ref(page).getByRole('button', { name: 'Check again' }).click();
    } else {
      await ref(page).getByRole('button', { name: 'Create TASK', exact: true }).click();
      await expect(ref(page).locator('.banner-error')).toContainText(`already linked to /${path}`);
    }
    await expect(ref(page).getByText(`This finding is now linked to /${path}, the path in this draft.`)).toBeVisible();
    await expect(ref(page).getByRole('link', { name: `Linked · TASK ${path}` })).toBeVisible();
    await page.close();
  }
  assert.equal(posts.length, 3);
  const { tasks } = await ledger(fab);
  assert.deepEqual([tasks['atlas/expiry'].rev, tasks['atlas/wake'].rev], [1, 1]);
});

test('linked to something else meanwhile', async ({ open, posts }) => {
  const page = await open();
  await writes(page, async route => {
    expect((await link(page, 'atlas/cursor')).status()).toBe(200);
    await route.abort('connectionreset');
  });
  await submit(page);
  await expect(threads(page).getByText('This finding is now linked to /atlas/cursor, not to /atlas/expiry as in this draft.')).toBeVisible();
  await expect(unknown(page)).toBeVisible();
  await stands(page);
  assert.equal(posts.length, 1);
});

test('a look that fails proves nothing, and one that comes late isn’t the last word', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  await writes(page, route => route.abort('connectionreset'));
  const real = { json: await seeded(fab, '') };
  await page.goto(dang + '?scope=atlas');
  await answered(page, await lists(), real);
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await field(page).press('Enter');
  const look = await looks(), list = await lists();
  // By the finding itself, whatever is searched for.
  assert.equal(new URL(look.request().url()).searchParams.get('ref'), expired);
  await expect(threads(page).getByText('Checking the current link…')).toBeVisible();
  await expect(button(page, 'Edit and submit again')).toHaveCount(0);
  await answered(page, list, locked);
  await answered(page, look, locked);
  await expect(threads(page).getByText('The link couldn’t be checked: database is locked.')).toBeVisible();
  await expect(button(page, 'Edit and submit again')).toHaveCount(0);
  await field(page).press('Enter');
  // The list and the finding are read at once, and the list is the later one to
  // answer with what was there first.
  await again(page).click();
  await button(page, 'Check again').click();
  const second = await looks(), late = await lists();
  expect((await link(page, 'atlas/cursor')).status()).toBe(200);
  await answered(page, second, await alone(fab));
  await expect(linked(page, 'atlas/cursor')).toBeVisible();
  await answered(page, late, real);
  await expect(linked(page, 'atlas/cursor')).toBeVisible();
  await expect(button(page, 'Edit and submit again')).toHaveCount(0);
  // Nor is a finding fab doesn't have.
  await button(page, 'Check again').click();
  await answered(page, await looks(), { json: { findings: [], gaps: [] } });
  await expect(threads(page).getByText('The link couldn’t be checked: fab doesn’t have this finding.')).toBeVisible();
  assert.equal(posts.length, 1);
});

test('a look changes the buttons, and Enter is for none that took another’s place', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  await writes(page, route => route.abort('connectionreset'));
  const real = { json: await seeded(fab, '') };
  await page.goto(dang + '?scope=atlas');
  await answered(page, await lists(), real);
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await field(page).press('Enter');
  const look = await looks(), list = await lists();
  // One more comes before it.
  await button(page, 'Discard draft').focus();
  await answered(page, look, await alone(fab));
  await expect(button(page, 'Edit and submit again')).toBeVisible();
  await expect(button(page, 'Discard draft')).toBeFocused();
  // And goes, with the focus on it.
  await button(page, 'Edit and submit again').focus();
  expect((await link(page, 'atlas/cursor')).status()).toBe(200);
  await answered(page, list, { json: await seeded(fab, '') });
  await expect(linked(page, 'atlas/cursor')).toBeVisible();
  await expect(button(page, 'Edit and submit again')).toHaveCount(0);
  for (let times = 0; times < 2; times++) await page.keyboard.press('Enter');
  await painted(page);
  await expect(field(page)).toHaveValue('atlas/expiry');
  await expect(unknown(page)).toBeVisible();
  assert.equal(looks.waiting(), 0);
  assert.equal(posts.length, 1);
});

test('only fab’s own word is a save or a refusal', async ({ open, posts }) => {
  const page = await open();
  let answer;
  await writes(page, route => route.fulfill(answer));
  const doubtful = {
    'an empty answer': { body: '' },
    'null': { body: 'null' },
    'a row, not a path': { json: { task: 'atlas/expiry' } },
    'another path': { json: 'atlas/other' },
    'HTML': { contentType: 'text/html', body: '<!doctype html><p>Sign in</p>' },
    'a proxy’s 403': { status: 403, body: 'no' },
    'a proxy’s 502': { status: 502, body: 'bad gateway' },
    'a 500': locked,
    'another 2xx': { status: 202, json: 'atlas/expiry' },
    'a redirect': { status: 302, headers: { Location: '/' } },
  };
  let sent = 0;
  for (const [name, bad] of Object.entries(doubtful)) {
    answer = bad;
    await submit(page);
    await expect(unknown(page), name).toBeVisible();
    await expect(none(page), name).toBeVisible();
    assert.equal(posts.length, ++sent, name);
  }
  answer = { status: 400, json: { error: 'invalid note: no' } };
  await submit(page);
  await expect(threads(page).locator('.banner-error')).toHaveText('invalid note: no');
  await expect(unknown(page)).toHaveCount(0);
  await expect(threads(page).locator('form [type=submit]')).toHaveAttribute('aria-disabled', 'false');
  assert.equal(posts.length, sent + 1);
});

test('what never left the page is not sent, rather than not known', async ({ open, fab, posts }) => {
  const page = await open();
  // Http checks what it is to send, and this makes the check fail, once.
  await page.addInitScript(() => {
    const { parse } = JSON;
    JSON.parse = (...args) => {
      const value = parse(...args);
      if (!value?.rejected) return value;
      JSON.parse = parse;
      throw new SyntaxError();
    };
  });
  await submit(page);
  await expect(threads(page).locator('.banner-error')).toContainText('Not sent: ');
  await expect(unknown(page)).toHaveCount(0);
  assert.deepEqual(posts, []);
  // Nothing to check first.
  await field(page).press('Enter');
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.equal(posts.length, 1);
  assert.equal((await ledger(fab)).tasks['atlas/expiry'].rev, 1);
});

test('refused over and over while the reads take long, a save still goes', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  await page.goto(dang + '?scope=atlas');
  const real = { json: await seeded(fab, '') };
  await answered(page, await lists(), real);
  await button(page, 'Promote to TASK').click();
  await shown(page);
  // With the list's, as many reads as Http takes. The third refusal's isn't sent.
  const list = await lists(), reads = [], bad = ['Not A Path', 'atlas/cursor', 'Nor This'];
  const before = await alone(fab);
  for (const [i, path] of bad.entries()) {
    await field(page).fill(path);
    await field(page).press('Enter');
    await expect.poll(() => posts.length).toBe(i + 1);
    await expect(threads(page).locator('.banner-error')).toBeVisible();
    if (i < 2) reads.push(await looks());
  }
  await field(page).fill('atlas/expiry');
  await field(page).press('Enter');
  await expect(threads(page).getByText('Saved. Reading the link…')).toBeVisible();
  for (const read of reads) await answered(page, read, before);
  await answered(page, list, real);
  await expect(threads(page).getByText('Saved. Reading the link…')).toBeVisible();
  await answered(page, await lists(), { json: await seeded(fab, '') });
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.deepEqual(posts.map(p => p.task), [...bad, 'atlas/expiry']);
});

test('no answer in time is no answer, and one that comes after changes nothing', async ({ open, posts }) => {
  const page = await open();
  const next = await hold(page, { of: 'post' });
  await page.clock.install();
  await submit(page);
  await next();
  await page.clock.fastForward(29_000);
  await expect(threads(page).locator('form [type=submit]')).toHaveText('Saving…');
  await page.clock.fastForward(2_000);
  await expect(unknown(page)).toBeVisible();
  await expect(threads(page).getByText('Why: fab didn’t answer in time.')).toBeVisible();
  assert.equal(posts.length, 1);
});

for (const [action, path] of [['Promote to TASK', 'atlas/expiry'], ['Link existing', 'atlas/cursor']]) {
  test(`delivered twice by the browser, the second answered: ${action}`, async ({ open, fab, posts }) => {
    const page = await open();
    const before = await ledger(fab);
    const statuses = [];
    // Chromium does this where a connection it used before is cut.
    await writes(page, async route => {
      statuses.push((await route.fetch()).status());
      const second = await route.fetch();
      statuses.push(second.status());
      await route.fulfill({ response: second });
    });
    await submit(page, path, action);
    // What fab says is true, and so is that it is linked, as was asked for.
    await expect(threads(page).locator('.banner-error')).toContainText(`already linked to /${path}`);
    await expect(threads(page).getByText(`This finding is now linked to /${path}, the path in this draft.`)).toBeVisible();
    await expect(linked(page, path)).toBeVisible();
    assert.deepEqual(statuses, [200, 400]);
    assert.equal(posts.length, 1);
    const after = await ledger(fab);
    assert.deepEqual(after.links, { ...before.links, [expired]: [path] });
    assert.equal(after.tasks[path].rev, 1);
    assert.equal(Object.keys(after.tasks).length, Object.keys(before.tasks).length + (path in before.tasks ? 0 : 1));
    assert.deepEqual(after.workstreams, before.workstreams);
  });
}

test('left while it saves, and Back: read again, not sent again', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page, { of: 'post' });
  await submit(page);
  const post = await next();
  await threads(page).locator('a.mono').click();
  await page.waitForURL(/\/ws\//);
  // It arrives though the page is gone.
  expect((await page.request.post('/v1/findings', { data: post.request().postDataJSON() })).status()).toBe(200);
  await page.goBack();
  await page.waitForURL(url => url.pathname === dang);
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await expect(page.locator('.follow-up')).toHaveCount(0);
  await page.reload();
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.equal(posts.length, 1);
  assert.equal((await ledger(fab)).tasks['atlas/expiry'].rev, 1);
});

test('light, dark and narrow, not knowing', async ({ open, screens, posts }) => {
  const page = await open();
  await writes(page, route => route.abort('connectionreset'));
  const flickers = card(page, 'cursor flickers');
  await page.goto(dang + '?q=cursor');
  await flickers.getByRole('button', { name: 'Promote to TASK' }).click();
  await flickers.locator('form input').fill('atlas/steady');
  await flickers.locator('form input').press('Enter');
  await expect(flickers.getByText('No link at the last check.')).toBeVisible();
  for (const width of [1320, 375]) for (const colorScheme of ['light', 'dark']) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow at ${width}px`);
    await page.screenshot({ path: `${screens}/unknown-${width}-${colorScheme}.png` });
  }
  assert.equal(posts.length, 1);
});
