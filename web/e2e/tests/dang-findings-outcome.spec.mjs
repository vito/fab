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

const isSaved = async (finding, words) => {
  await expect(finding.getByText(words)).toBeVisible();
  await expect(finding.getByRole('button', { name: /Link existing|Promote to TASK/ })).toHaveCount(0);
};
const reading = 'Saved. Reading the link…', unread = 'Saved. The link can’t be shown, as reading it failed.';

test('each save stays one while the next finding is followed up, until its link is read', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  await page.goto(dang);
  const real = await seeded(fab, '');
  await answered(page, await lists(), { json: real });
  await search(page).fill('half-typed');
  const flickers = card(page, 'cursor flickers'), tabs = page.locator('.finding', { hasText: /Inactive tabs can still miss/ });
  const save = async (finding, action, path) => {
    await finding.getByRole('button', { name: action }).click();
    await finding.locator('form input').fill(path);
    await finding.locator('form input').press('Enter');
  };
  // One made, and another taken up before the list is read.
  await save(threads(page), 'Promote to TASK', 'atlas/expiry');
  const first = await lists();
  await isSaved(threads(page), reading);
  await flickers.getByRole('button', { name: 'Link existing' }).click();
  await isSaved(threads(page), reading);
  await answered(page, first, locked);
  await expect(page.getByRole('alert')).toContainText('database is locked');
  await isSaved(threads(page), unread);
  await expect(threads(page).locator('.scope-actions button')).toHaveText(['Check again']);
  await expect(flickers.locator('form input')).toHaveValue('atlas/cursor');
  // The other linked, and a third taken up: both are saved, whatever fails.
  await flickers.locator('form input').press('Enter');
  const second = await lists();
  await tabs.getByRole('button', { name: 'Promote to TASK' }).click();
  await tabs.locator('form input').fill('atlas/wake');
  await tabs.locator('form textarea').fill('Wake them\nall');
  for (const finding of [threads(page), flickers]) await isSaved(finding, reading);
  await answered(page, second, locked);
  for (const finding of [threads(page), flickers]) await isSaved(finding, unread);
  // Either can be looked up by itself.
  await button(page, 'Check again').click();
  const look = await looks();
  assert.equal(new URL(look.request().url()).searchParams.get('ref'), expired);
  await isSaved(threads(page), reading);
  await answered(page, look, locked);
  await isSaved(threads(page), unread);
  await button(page, 'Check again').click();
  await answered(page, await looks(), await alone(fab));
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await isSaved(flickers, unread);
  // Or all with the list.
  await again(page).click();
  await answered(page, await lists(), { json: await seeded(fab, '') });
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await expect(flickers.getByRole('link', { name: 'Linked · TASK atlas/cursor' })).toBeVisible();
  await expect(page.getByText(/^Saved\./)).toHaveCount(0);
  await expect(tabs.locator('form input')).toHaveValue('atlas/wake');
  await expect(tabs.locator('form textarea')).toHaveValue('Wake them\nall');
  await expect(search(page)).toHaveValue('half-typed');
  assert.deepEqual(posts.map(p => [p.action, p.task]), [['create', 'atlas/expiry'], ['link', 'atlas/cursor']]);
  await tabs.locator('form input').press('Enter');
  await answered(page, await lists(), { json: await seeded(fab, '') });
  await expect(tabs.getByRole('link', { name: 'Linked · TASK atlas/wake' })).toBeVisible();
  assert.equal(posts.length, 3);
  // Read since the save, a list with no link is the last word.
  await shown(page);
  await answered(page, await lists(), { json: real });
  await expect(button(page, 'Promote to TASK')).toBeVisible();
});

test('a save outlives a list from before it, and one its finding isn’t in', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  await page.goto(dang);
  const real = await seeded(fab, ''), without = { ...real, findings: real.findings.filter(f => f.ref !== expired) };
  await answered(page, await lists(), { json: real });
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await shown(page);
  const early = await lists();
  await field(page).press('Enter');
  await isSaved(threads(page), reading);
  const flickers = card(page, 'cursor flickers');
  await flickers.getByRole('button', { name: 'Link existing' }).click();
  await flickers.locator('form input').fill('atlas/draft');
  await answered(page, early, { json: real });
  await isSaved(threads(page), reading);
  // What the list doesn't have is looked up, with the other draft open.
  await answered(page, await lists(), { json: without });
  await isSaved(threads(page), reading);
  await answered(page, await looks(), locked);
  await isSaved(threads(page), unread);
  await button(page, 'Check again').click();
  await answered(page, await looks(), await alone(fab));
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  await expect(flickers.locator('form input')).toHaveValue('atlas/draft');
  await shown(page);
  await answered(page, await lists(), { json: without });
  await expect(threads(page)).toHaveCount(0);
  await expect(flickers.locator('form input')).toHaveValue('atlas/draft');
  assert.equal(looks.waiting(), 0);
  assert.equal(posts.length, 1);
});

test('what was typed since a save can’t be sent until its link is read, and leaves the save when it goes', async ({ open, fab, posts }) => {
  const page = await open();
  const lists = await hold(page), looks = await hold(page, { of: 'ref' }), next = await hold(page, { of: 'post' });
  await page.goto(dang);
  const real = await seeded(fab, ''), without = { json: { ...real, findings: real.findings.filter(f => f.ref !== expired) } };
  await answered(page, await lists(), { json: real });
  await button(page, 'Promote to TASK').click();
  await field(page).fill('atlas/expiry');
  await shown(page);
  await answered(page, await lists(), without);
  await answered(page, await looks(), await alone(fab));
  await field(page).press('Enter');
  const post = await next();
  await threads(page).locator('form textarea').evaluate(el => { el.value = 'More to say'; });
  await post.continue();
  await isSaved(threads(page), reading);
  await expect(threads(page).locator('form [type=submit]')).toHaveAttribute('aria-disabled', 'true');
  await field(page).press('Enter');
  await threads(page).locator('form [type=submit]').click({ force: true });
  await painted(page);
  assert.equal(posts.length, 1);
  await expect(threads(page).locator('form textarea')).toHaveValue('More to say');
  await button(page, 'Cancel').click();
  await expect(threads(page).locator('form')).toHaveCount(0);
  await isSaved(threads(page), reading);
  await answered(page, await lists(), without);
  await answered(page, await looks(), await alone(fab));
  await expect(linked(page, 'atlas/expiry')).toBeVisible();
  assert.equal(posts.length, 1);
});

const isSettled = f => !f.open || (f.response === 'FIXED' && f.status !== 'Reopened');

// A draft on a finding with others above and below it, or on the first, submitted,
// and both reads after that held. `where` makes the list's answer of what fab has:
// the finding is fixed in both.
async function sent(page, fab, { lost, where, first = false, y = 90 }) {
  const lists = await hold(page), looks = await hold(page, { of: 'ref' });
  if (lost) await writes(page, route => route.abort('connectionreset'));
  await page.goto(dang + '?all=1');
  const real = await seeded(fab);
  const about = { ...real.findings.find(f => f.ref === expired), severity: first ? 'IMPORTANT' : 'CONCERN' };
  const others = real.findings.filter(f => f.ref !== expired);
  real.findings = first ? [about, ...others] : [...others, about];
  const fixed = { ...about, response: 'FIXED' };
  const look = { json: { ...real, findings: [fixed] } }, list = { json: { ...real, findings: where(real.findings, fixed) } };
  await answered(page, await lists(), { json: real });
  await button(page, 'Promote to TASK').click();
  await field(page).fill('Not A Path');
  const brief = threads(page).locator('form textarea');
  await brief.fill('Keep\ndrafts');
  // Its warning takes more room than the draft has now.
  if (!first) await threads(page).locator('form').evaluate((el, y) => scrollBy(0, el.getBoundingClientRect().top - y), y);
  await threads(page).locator('form [type=submit]').click();
  const asked = { look: await looks() };
  if (!lost) await shown(page);
  asked.list = await lists();
  await brief.focus();
  await brief.evaluate(el => el.setSelectionRange(2, 6, 'backward'));
  await painted(page);
  const top = el => el.evaluate(el => el.getBoundingClientRect().top);
  return {
    brief, real, lists, looks,
    at: await top(threads(page).locator('form')),
    top: () => top(threads(page).locator('form')),
    says: lost ? unknown(page) : threads(page).locator('.banner-error').getByText('segment'),
    answers: {
      finding: () => answered(page, asked.look, look),
      list: () => answered(page, asked.list, list),
    },
    fail: async () => { for (const read of [asked.list, asked.look]) await answered(page, read, locked); },
    // Another list, the finding in it still open.
    listed: async how => answered(page, await lists(), { json: { ...real, findings: listings[how](real.findings, about) } }),
    index: () => page.locator('.finding').evaluateAll(all => all.findIndex(el => el.querySelector('.follow-up'))),
  };
}
// All of it in the window, under the bar that stays there.
const inWindow = async (el, said) => {
  const { top, bottom, height } = await el.evaluate(el => ({ ...el.getBoundingClientRect().toJSON(), height: innerHeight }));
  assert(top >= 56 && bottom <= height, `${said}: ${top} to ${bottom} of ${height}`);
};
const listings = {
  'still listed': (all, fixed) => all.map(f => f.ref === expired ? fixed : f),
  // As when a round fixes several: what is above it goes too, what is new comes.
  'listed with others fixed': (all, fixed) => all.map((f, i) => f.ref === expired ? fixed : i % 2 ? f : { ...f, response: 'FIXED', status: 'Open' }),
  'listed under new ones': (all, fixed) => [
    ...all.slice(0, 5).map((f, i) => ({ ...f, ref: `sample/new@${i}:1`, claim: `New ${i}`, severity: 'IMPORTANT', open: true, response: '' })),
    ...all.map(f => f.ref === expired ? fixed : f),
  ],
  'listed in another order': (all, fixed) => all.map(f => f.ref === expired ? fixed : f).toReversed(),
  'gone from the list': all => all.filter(f => f.ref !== expired),
};
const windows = { ordinary: { width: 1320, height: 720 }, narrow: { width: 375, height: 812 } };

for (const [what, lost] of [['a refusal', false], ['an unknown outcome', true]]) for (const order of [['finding', 'list'], ['list', 'finding']]) {
  for (const [how, where] of Object.entries(listings)) for (const [size, viewport] of Object.entries(windows)) {
    if (size === 'narrow' && how !== 'still listed') continue;
    test(`the draft and ${what} stay in the window when the finding is fixed: ${how}, the ${order[0]} read first, ${size}`, async ({ open, fab, posts }) => {
      const page = await open({ viewport });
      const draft = await sent(page, fab, { lost, where });
      const stays = async said => {
        await expect(draft.says).toBeVisible();
        await expect(draft.brief).toBeFocused();
        await inWindow(draft.says, `what is said, ${said}`);
        await inWindow(draft.brief, `the field, ${said}`);
        assert(Math.abs(await draft.top() - draft.at) <= 1, `${said}: from ${draft.at} to ${await draft.top()}`);
        await expect(draft.brief).toHaveValue('Keep\ndrafts');
        assert.deepEqual(await draft.brief.evaluate(el => [el.selectionStart, el.selectionEnd, el.selectionDirection]), [2, 6, 'backward']);
      };
      assert(await draft.index() > 3);
      await stays('before');
      for (const read of order) {
        await draft.answers[read]();
        await stays(`the ${read} read`);
      }
      await expect(page.locator('details.finding', { hasText: 'Expired threads' })).toHaveAttribute('open');
      assert.equal(posts.length, 1);
    });
  }
}

test('a fixed finding keeps its place while its draft is open, and goes to the settled ones after', async ({ open, fab, posts }) => {
  const page = await open();
  const draft = await sent(page, fab, { lost: true, where: listings['still listed'] });
  const order = () => page.locator('.finding-evidence').evaluateAll(all => all.map(el => el.dataset.fold.slice('evidence '.length)));
  const before = await order(), at = await draft.index();
  await draft.answers.list();
  assert.deepEqual(await order(), before);
  await draft.answers.finding();
  // The other of its drafts is there as well.
  await button(page, 'Edit and submit again').click();
  await button(page, 'Link existing').click();
  const listed = listings['still listed'](draft.real.findings, { ...draft.real.findings.find(f => f.ref === expired), response: 'FIXED' });
  const read = async () => { await shown(page); await answered(page, await draft.lists(), { json: { ...draft.real, findings: listed } }); };
  await read();
  assert.deepEqual(await order(), before);
  await button(page, 'Cancel').press('Enter');
  await expect(page.locator('.follow-up')).toHaveCount(0);
  const after = await order();
  const settled = new Set(listed.filter(isSettled).map(f => f.ref));
  assert(after.indexOf(expired) > at);
  assert(after.every((ref, i) => !i || settled.has(ref) || !settled.has(after[i - 1])), 'the settled ones are last');
  // Tab goes on from there, not from where the finding went.
  await page.keyboard.press('Enter');
  await page.keyboard.press('Tab');
  const to = await page.evaluate(() => Array.from(document.querySelectorAll('.finding')).indexOf(document.activeElement.closest('.finding')));
  assert(Math.abs(to - at) <= 1, `from finding ${at} to ${to}`);
  await read();
  assert.deepEqual(await order(), after);
  assert.equal(posts.length, 1);
});

const aside = {
  'searching': page => search(page).click(),
  'scrolled on, the focus left in the draft': page => page.evaluate(() => scrollTo(0, document.documentElement.scrollHeight / 2)),
  'at another finding': page => page.locator('.finding-evidence > summary').nth(30).focus(),
  'scrolled back to the top': page => page.evaluate(() => scrollTo(0, 0)),
};
for (const order of [['finding', 'list'], ['list', 'finding']]) for (const [how, go] of Object.entries(aside)) {
  test(`a reader who went on from the draft isn’t brought back: ${how}, the ${order[0]} read first`, async ({ open, fab, posts }) => {
    const page = await open({ viewport: windows.ordinary });
    const draft = await sent(page, fab, { lost: true, where: listings['still listed'] });
    await go(page);
    await painted(page);
    // A row the reader sees, in no other place after, and what has the focus.
    const seen = () => page.evaluate(() => {
      const all = Array.from(document.querySelectorAll('.finding'));
      const row = window.row ??= all.find(f => !f.querySelector('.follow-up') && f.getBoundingClientRect().top > 64 && f.getBoundingClientRect().bottom < innerHeight);
      const on = document.activeElement;
      return [Math.round(row.getBoundingClientRect().top), on.localName, on.closest('.finding') && all.indexOf(on.closest('.finding'))];
    });
    const was = await seen();
    for (const read of order) {
      await draft.answers[read]();
      const now = await seen();
      // Settled, a card is a few pixels taller, and may be above the window.
      assert(Math.abs(now[0] - was[0]) <= 8, `${read}: a row from ${was[0]} to ${now[0]}`);
      assert.deepEqual(now.slice(1), was.slice(1));
    }
    await expect(draft.brief).toHaveValue('Keep\ndrafts');
    assert.equal(posts.length, 1);
  });
}

for (const [how, first] of [['searching, the draft still in the window', true], ['back at the top, the focus left in the draft', false]]) {
  test(`new findings above the draft don’t move the page from a reader who is ${how}`, async ({ open, fab, posts }) => {
    const page = await open({ viewport: windows.ordinary });
    const draft = await sent(page, fab, { lost: true, where: listings['listed under new ones'], first });
    if (first) await search(page).click();
    else await page.evaluate(() => scrollTo(0, 0));
    await painted(page);
    assert.equal(await draft.top() < windows.ordinary.height, first);
    const at = () => search(page).evaluate(el => [scrollY, el.getBoundingClientRect().top, document.activeElement === el]);
    const was = await at();
    await draft.answers.list();
    await expect(page.getByText('New 4')).toHaveCount(1);
    assert.deepEqual(await at(), was);
    assert.equal(posts.length, 1);
  });
}

const changes = ['listed with others fixed', 'listed under new ones'];
for (const [i, how] of changes.entries()) {
  test(`the draft stays in the window when the reads fail, and when trying again finds it ${how}`, async ({ open, fab, posts }) => {
    const page = await open({ viewport: windows.ordinary });
    const draft = await sent(page, fab, { lost: true, where: listings[how], y: 200 });
    const stays = async said => {
      await inWindow(draft.says, `what is said, ${said}`);
      await inWindow(draft.brief, `the field, ${said}`);
      assert(Math.abs(await draft.top() - draft.at) <= 1, `${said}: from ${draft.at} to ${await draft.top()}`);
      await expect(draft.brief).toHaveValue('Keep\ndrafts');
    };
    await draft.fail();
    await inWindow(again(page), 'Try again');
    await expect(draft.brief).toBeFocused();
    await stays('failed');
    // By mouse or keyboard, and failing once more.
    const retry = () => i ? again(page).press('Enter') : again(page).click();
    await retry();
    await answered(page, await draft.lists(), locked);
    await stays('failed again');
    await retry();
    await draft.listed(how);
    await expect(page.getByRole('alert').filter({ hasText: 'database is locked' })).toHaveCount(0);
    await expect(count(page)).toBeFocused();
    await stays('listed');
    // Where the page itself left the focus isn't somewhere the reader went.
    await shown(page);
    await draft.listed(changes[1 - i]);
    await stays('listed once more');
    assert.equal(posts.length, 1);
  });
}

for (const [how, first] of [['searching, the draft still in the window', true], ['back at the top', false]]) {
  test(`reads that fail, and trying again, don’t bring back a reader who is ${how}`, async ({ open, fab, posts }) => {
    const page = await open({ viewport: windows.ordinary });
    const draft = await sent(page, fab, { lost: true, where: listings['still listed'], first });
    if (first) await search(page).click();
    else await page.evaluate(() => scrollTo(0, 0));
    await painted(page);
    const at = () => search(page).evaluate(el => [scrollY, el.getBoundingClientRect().top]);
    const was = await at();
    await draft.fail();
    assert.deepEqual(await at(), was);
    if (first) {
      await expect(search(page)).toBeFocused();
    } else {
      await again(page).click();
      await draft.listed('listed under new ones');
      await expect(page.getByText('New 4')).toHaveCount(1);
      assert.deepEqual(await at(), was);
    }
    assert.equal(posts.length, 1);
  });
}

for (const [what, lost] of [['a refusal', false], ['an unknown outcome', true]]) for (const first of ['finding', 'list']) {
  test(`${what} stays in sight when the finding turns out fixed, the ${first} read first`, async ({ open, fab, posts }) => {
    const page = await open();
    const lists = await hold(page), looks = await hold(page, { of: 'ref' });
    if (lost) await writes(page, route => route.abort('connectionreset'));
    await page.goto(dang);
    const real = await seeded(fab, ''), without = { json: { ...real, findings: real.findings.filter(f => f.ref !== expired) } };
    const fixed = { json: { ...real, findings: [{ ...real.findings.find(f => f.ref === expired), response: 'FIXED' }] } };
    await answered(page, await lists(), { json: real });
    await button(page, 'Promote to TASK').click();
    await field(page).fill('Not A Path');
    const brief = threads(page).locator('form textarea');
    await brief.fill('Keep\ndrafts');
    await field(page).press('Enter');
    const look = await looks();
    if (!lost) await shown(page);
    const list = await lists();
    await brief.focus();
    await brief.evaluate(el => el.setSelectionRange(2, 6, 'backward'));
    const inSight = async () => {
      const says = lost ? unknown(page) : threads(page).locator('.banner-error').getByText('segment');
      await expect(says).toBeVisible();
      await expect(brief).toHaveValue('Keep\ndrafts');
      await expect(brief).toBeFocused();
      assert.deepEqual(await brief.evaluate(el => [el.selectionStart, el.selectionEnd, el.selectionDirection]), [2, 6, 'backward']);
    };
    if (first === 'finding') {
      await answered(page, look, fixed);
      await inSight();
      await answered(page, list, without);
      await answered(page, await looks(), fixed);
    } else {
      await answered(page, list, without);
      await inSight();
      await answered(page, look, fixed);
    }
    await inSight();
    const fold = page.locator('details.finding', { hasText: 'Expired threads' });
    await expect(fold).toHaveCount(1);
    await expect(threads(page).getByText('Not in the latest list.')).toBeVisible();
    // Closed by the reader, it stays closed, as others do.
    const settled = page.locator('details.finding[open]');
    await expect(settled).toHaveCount(1);
    await fold.locator(':scope > summary').click({ position: { x: 5, y: 5 } });
    await shown(page);
    await answered(page, await lists(), without);
    await expect(settled).toHaveCount(0);
    await expect(brief).toHaveValue('Keep\ndrafts');
    assert.equal(posts.length, 1);
  });
}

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
