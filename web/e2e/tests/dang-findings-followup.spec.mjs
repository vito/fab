// Following a finding up from the page in Dang, as from Elm's, with the keyboard,
// and while the list changes. What comes of a doubtful save is in
// dang-findings-outcome.spec.mjs.
import assert from 'node:assert/strict';
import { again, answered, card, count, dang, elm, expect, hold, ledger, search, seeded, shown, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

const cursor = 'atlas/conversations/streaming@1:3';
const expired = 'atlas/conversations/streaming@3:3';
const promote = finding => finding.getByRole('button', { name: 'Promote to TASK' });
const link = finding => finding.getByRole('button', { name: 'Link existing' });

for (const at of [elm, dang]) test(`linking and promoting, at ${at}`, async ({ open, fab, posts }) => {
  const page = await open();
  await page.goto(at);
  const flickers = card(page, 'cursor flickers');
  const path = flickers.locator('form input'), brief = flickers.locator('form textarea');
  const before = await ledger(fab);

  await link(flickers).click();
  await expect(path).toHaveValue('atlas/cursor');
  await expect(brief).toHaveCount(0);
  await expect(flickers.locator('form')).toContainText('Links this finding without changing the TASK.');
  await promote(flickers).click();
  await expect(path).toHaveValue('');
  await expect(brief).toHaveValue('The cursor flickers after a reconnect');
  const separate = flickers.getByRole('button', { name: 'Reject matches and create separate TASK' });
  await expect(separate).toBeDisabled();
  await path.fill('atlas/steady');
  await expect(separate).toBeEnabled();
  await brief.fill(' \n ');
  await expect(separate).toBeDisabled();
  await path.press('Enter');
  await flickers.getByRole('button', { name: 'Cancel' }).click();
  await expect(flickers.locator('form')).toHaveCount(0);
  assert.deepEqual(posts, []);

  await link(flickers).click();
  await path.fill('  ');
  await expect(flickers.getByRole('button', { name: 'Link TASK' })).toBeDisabled();
  await path.fill(' /atlas/cursor/');
  await path.press('Enter');
  await expect(flickers.getByRole('link', { name: 'Linked · TASK atlas/cursor' })).toBeVisible();
  await expect(flickers.locator('form, .scope-actions button')).toHaveCount(0);

  const threads = card(page, 'Expired threads');
  await promote(threads).click();
  await expect(threads.locator('form textarea')).toHaveValue('Expired threads can lose unsent drafts on reload');
  // What fab refuses is said, and stays to be put right.
  for (const [bad, why] of [['Not A Path', 'segment'], ['atlas/cursor', 'path taken; link existing work instead']]) {
    await threads.locator('form input').fill(bad);
    await threads.locator('form textarea').fill('Keep drafts\n\n"Quoted", <b>not</b> bold & é 😀');
    await threads.getByRole('button', { name: 'Create TASK', exact: true }).click();
    await expect(threads.locator('.banner-error')).toContainText(why);
    await expect(threads.locator('form input')).toHaveValue(bad);
  }
  await link(threads).click();
  await threads.locator('form input').fill('atlas/none');
  await threads.locator('form input').press('Enter');
  await expect(threads.locator('.banner-error')).toContainText('choose an existing TASK path');
  await promote(threads).click();
  await expect(threads.locator('.banner-error')).toHaveCount(0);
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form textarea').fill('Keep drafts\n\n"Quoted", <b>not</b> bold & é 😀');
  await threads.getByRole('button', { name: 'Create TASK', exact: true }).click();
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();

  const claim = 'Expired threads can lose unsent drafts on reload', text = 'Keep drafts\n\n"Quoted", <b>not</b> bold & é 😀';
  assert.deepEqual(posts, [
    { rejected: ['atlas/cursor'], ref: cursor, action: 'link', task: ' /atlas/cursor/', text: 'The cursor flickers after a reconnect' },
    { rejected: [], ref: expired, action: 'create', task: 'Not A Path', text },
    { rejected: [], ref: expired, action: 'create', task: 'atlas/cursor', text },
    { rejected: [], ref: expired, action: 'link', task: 'atlas/none', text: claim },
    { rejected: [], ref: expired, action: 'create', task: 'atlas/expiry', text },
  ]);
  const after = await ledger(fab);
  assert.deepEqual(after.links, { ...before.links, [cursor]: ['atlas/cursor'], [expired]: ['atlas/expiry'] });
  const made = after.tasks['atlas/expiry'];
  assert.equal(made.rev, 1);
  assert.equal(made.status, 'OPEN');
  assert(made.text.startsWith(text + '\n\nHistorical evidence'), made.text);
  assert(made.evidence.join().includes(expired), made.evidence.join());
  // The TASK linked to is as it was, and no work has started.
  delete after.tasks['atlas/expiry'];
  assert.deepEqual(after.tasks, before.tasks);
  assert.deepEqual(after.workstreams, before.workstreams);
});

test('matches are rejected only by the choice that says so, and only those shown', async ({ open, fab, posts }) => {
  const page = await open();
  await page.goto(dang);
  const flickers = card(page, 'cursor flickers');
  await promote(flickers).click();
  const path = flickers.locator('form input'), create = flickers.locator('form [type=submit]');
  await path.fill('atlas/steady');
  await flickers.locator('form textarea').fill('Steady it');
  // The suggested TASK is another by the time it is sent.
  const moved = await page.request.post('/v1/scopes/atlas%2Fcursor/move', { data: { to: 'atlas/caret' } });
  expect(moved.status()).toBe(200);
  await path.press('Enter');
  await expect(flickers.locator('.banner-error')).toContainText('review the latest suggested TASKs');
  const changed = flickers.getByText('The suggested TASKs changed since you began. Now: /atlas/caret.');
  await expect(changed).toBeVisible();
  await expect(flickers.getByRole('link', { name: 'Check deferral · TASK atlas/caret' })).toBeVisible();
  await expect(path).toBeFocused();
  // Not by sending it again.
  await path.press('Enter');
  await create.click({ force: true });
  await painted(page);
  assert.equal(posts.length, 1);
  await flickers.getByRole('button', { name: 'I checked these' }).click();
  await expect(changed).toHaveCount(0);
  await expect(flickers.locator('.banner-error')).toHaveCount(0);
  await expect(create).toHaveText('Reject matches and create separate TASK');
  await create.click();
  await expect(flickers.getByRole('link', { name: 'Linked · TASK atlas/steady' })).toBeVisible();
  assert.deepEqual(posts, ['atlas/cursor', 'atlas/caret'].map(rejected =>
    ({ rejected: [rejected], ref: cursor, action: 'create', task: 'atlas/steady', text: 'Steady it' })));
  assert.deepEqual((await ledger(fab)).links[cursor], ['atlas/steady']);
});

test('several suggestions are sent as they were shown, in order', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page), writes = await hold(page, { of: 'post' });
  const real = await seeded(fab);
  const with_ = suggested => ({ json: { ...real, findings: real.findings.map(f => f.ref === cursor ? { ...f, suggested } : f) } });
  await page.goto(dang);
  await answered(page, await next(), with_(['atlas/b', 'atlas/a', 'atlas/b']));
  const flickers = card(page, 'cursor flickers');
  await expect(flickers.getByRole('link', { name: 'Check deferral' })).toHaveCount(3);
  await link(flickers).click();
  await expect(flickers.locator('form input')).toHaveValue('atlas/b');
  await promote(flickers).click();
  await flickers.locator('form input').fill('atlas/steady');
  // Changed, and changed back, or into another order.
  const stale = flickers.getByText('The suggested TASKs changed');
  for (const [suggested, says] of [[['atlas/b', 'atlas/a', 'atlas/b'], 0], [[], 1], [['atlas/a', 'atlas/b', 'atlas/b'], 1], [['atlas/b', 'atlas/a', 'atlas/b'], 0]]) {
    await shown(page);
    await answered(page, await next(), with_(suggested));
    await expect(stale).toHaveCount(says);
    await expect(flickers.locator('form [type=submit]')).toHaveAttribute('aria-disabled', String(!!says));
    await expect(flickers.locator('form input')).toHaveValue('atlas/steady');
  }
  await flickers.locator('form input').press('Enter');
  await writes();
  assert.deepEqual(posts.map(p => p.rejected), [['atlas/b', 'atlas/a', 'atlas/b']]);
});

test('Enter in each field, line breaks, and a word being composed', async ({ open, posts }) => {
  const page = await open();
  await page.goto(dang + '?q=cursor');
  const url = page.url();
  const flickers = card(page, 'cursor flickers');
  await search(page).fill('not searched for');
  await promote(flickers).click();
  const path = flickers.locator('form input'), brief = flickers.locator('form textarea');
  // Nothing to send yet, and nowhere to go.
  await path.press('Enter');
  await brief.fill('');
  await brief.pressSequentially('\nPrivate\n\nwords');
  await expect(brief).toHaveValue('\nPrivate\n\nwords');
  await path.fill('atlas/steady');
  // A view after it leaves it as it is, the first line break too.
  const cdp = await page.context().newCDPSession(page);
  await brief.focus();
  await cdp.send('Input.imeSetComposition', { text: 'かん', selectionStart: 2, selectionEnd: 2 });
  await shown(page);
  await expect(count(page)).toHaveText(/^\d+ matching$/);
  await cdp.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', windowsVirtualKeyCode: 229, key: 'Process', code: 'Enter' });
  await cdp.send('Input.insertText', { text: '感' });
  await expect(brief).toHaveValue('\nPrivate\n\nwords感');
  await path.focus();
  await path.press('End');
  await cdp.send('Input.imeSetComposition', { text: 'か', selectionStart: 1, selectionEnd: 1 });
  await cdp.send('Input.dispatchKeyEvent', { type: 'rawKeyDown', windowsVirtualKeyCode: 229, key: 'Process', code: 'Enter' });
  await cdp.send('Input.insertText', { text: '蚊' });
  await expect(path).toHaveValue('atlas/steady蚊');
  await painted(page);
  assert.deepEqual(posts, []);
  // Without the app to take it, the form still goes nowhere.
  await page.evaluate(() => {
    addEventListener('submit', e => e.stopImmediatePropagation(), { capture: true, once: true });
    document.querySelector('.follow-up').requestSubmit();
  });
  await painted(page);
  assert.equal(page.url(), url);
  assert.deepEqual(posts, []);
  await path.fill('atlas/steady');
  await path.press('Enter');
  await expect(flickers.getByRole('link', { name: 'Linked · TASK atlas/steady' })).toBeVisible();
  assert.equal(posts.length, 1);
  assert.equal(posts[0].text, '\nPrivate\n\nwords感');
  assert.equal(page.url(), url);
  await expect(search(page)).toHaveValue('not searched for');
  // The search form's Enter still searches, for what it holds and nothing else.
  await search(page).press('Enter');
  await page.waitForURL(u => u.search === '?scope=&q=not+searched+for');
});

test('one submission, however it is asked for, and nothing else meanwhile', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page, { of: 'post' });
  await page.goto(dang);
  const threads = card(page, 'Expired threads');
  await promote(threads).click();
  const path = threads.locator('form input'), submit = threads.locator('form [type=submit]');
  await path.fill('atlas/expiry');
  await page.evaluate(() => {
    const form = document.querySelector('.follow-up');
    form.requestSubmit();
    form.requestSubmit();
    form.querySelector('[type=submit]').click();
  });
  const post = await next();
  await expect(submit).toHaveText('Saving…');
  await submit.dblclick({ force: true });
  await path.press('Enter');
  await path.press('x');
  await expect(path).toHaveValue('atlas/expiry');
  await expect(path).toBeFocused();
  await threads.getByRole('button', { name: 'Cancel' }).click({ force: true });
  await promote(card(page, 'cursor flickers')).click({ force: true });
  await expect(page.locator('.follow-up')).toHaveCount(1);
  await expect(threads.locator('.follow-up')).toHaveCount(1);
  await expect(page.getByRole('button', { name: 'Search', exact: true })).toBeDisabled();
  await search(page).fill('typed while it saves');
  await search(page).press('Enter');
  await post.continue();
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  await expect(page.getByRole('button', { name: 'Search', exact: true })).toBeEnabled();
  await expect(search(page)).toHaveValue('typed while it saves');
  await painted(page);
  assert.equal(posts.length, 1);
  assert.equal(next.waiting(), 0);
  assert.deepEqual((await ledger(fab)).links[expired], ['atlas/expiry']);
});

test('what was typed since a save isn’t taken for saved', async ({ open, posts }) => {
  const page = await open();
  const next = await hold(page, { of: 'post' });
  await page.goto(dang);
  const threads = card(page, 'Expired threads');
  await promote(threads).click();
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form input').press('Enter');
  const post = await next();
  // The field takes no typing, but something else may write in it.
  await threads.locator('form textarea').evaluate(el => { el.value = 'More to say'; });
  await post.continue();
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  await expect(threads.locator('form textarea')).toHaveValue('More to say');
  await expect(threads.locator('form')).toContainText('This finding is now linked to /atlas/expiry, the path in this draft.');
  await threads.locator('form input').press('Enter');
  await painted(page);
  await threads.getByRole('button', { name: 'Discard draft' }).click();
  await expect(threads.locator('form')).toHaveCount(0);
  assert.equal(posts.length, 1);
});

test('a draft stays with its finding: moved, settled, gone, back and linked', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab, '');
  await page.goto(dang);
  await answered(page, await next(), { json: real });
  const about = /Inactive tabs can still miss/;
  const f = real.findings.find(f => about.test(f.claim));
  const tabs = page.locator('.finding', { hasText: about });
  const others = real.findings.filter(other => other !== f);
  await promote(tabs).click();
  await search(page).fill('half-typed');
  await tabs.locator('form input').fill('atlas/wake');
  const brief = tabs.locator('form textarea');
  await brief.fill('Wake them\nall');
  await brief.evaluate(el => el.setSelectionRange(5, 9, 'backward'));
  const draft = () => page.evaluate(() => {
    const [form] = document.querySelectorAll('.follow-up'), text = form.querySelector('textarea');
    return [document.querySelectorAll('.follow-up').length, form.closest('.finding').querySelector('.finding-claim').textContent,
      form.querySelector('input').value, text.value, text.selectionStart, text.selectionEnd, document.activeElement === text];
  });
  const want = [1, f.claim, 'atlas/wake', 'Wake them\nall', 5, 9, true];
  assert.deepEqual(await draft(), want);
  const now = async findings => {
    await shown(page);
    await answered(page, await next(), { json: { ...real, findings } });
    await expect(count(page)).toHaveText(findings.length ? `${findings.length} matching` : 'No matching structured findings');
    await expect(search(page)).toHaveValue('half-typed');
  };
  const gone = tabs.getByText('Not in the latest list. It stays here for your follow-up.');
  await now(real.findings.toReversed());
  assert.deepEqual(await draft(), want);
  await now([...others.slice(0, 5).map((o, i) => ({ ...o, ref: `sample/new@${i}:1`, severity: 'IMPORTANT' })), ...real.findings]);
  assert.deepEqual(await draft(), want);
  await expect(gone).toHaveCount(0);
  // Gone from the list, it is still what it was, and where it was.
  for (const left of [others, others.slice(4), []]) {
    await now(left);
    await expect(gone).toBeVisible();
    assert.deepEqual(await draft(), want);
    assert.equal(await page.locator('.finding').count(), left.length + 1);
  }
  await now(real.findings);
  await expect(gone).toHaveCount(0);
  assert.deepEqual(await draft(), want);
  // Settled, it is another card, open for the draft in it. The reader may close it.
  const settled = real.findings.map(o => o === f ? { ...f, open: false, status: 'Dismissed' } : o);
  await now(settled);
  await expect(brief).toBeVisible();
  assert.deepEqual((await draft()).slice(0, 4), want.slice(0, 4));
  await tabs.locator(':scope > summary').click({ position: { x: 5, y: 5 } });
  await now(settled);
  await expect(brief).toBeHidden();
  assert.deepEqual((await draft()).slice(0, 4), want.slice(0, 4));
  // Linked by someone else, there is nothing to send.
  await now(real.findings.map(o => o === f ? { ...f, tasks: ['atlas/other'] } : o));
  await expect(tabs.locator('form')).toContainText('This finding is now linked to /atlas/other, not to /atlas/wake as in this draft.');
  await tabs.locator('form input').press('Enter');
  await painted(page);
  await expect(brief).toHaveValue('Wake them\nall');
  assert.deepEqual(posts, []);
  // A card that was only there for its draft goes with it. The page has read the
  // finding by itself by then, and fab has no link for it.
  await now(others);
  await tabs.getByRole('button', { name: 'Cancel' }).click();
  await expect(tabs).toHaveCount(0);
  assert.equal(await page.locator('.finding').count(), others.length);
});

for (const when of ['while another search is read', 'after another search failed']) test(`cancelling ${when} takes the card kept for the draft`, async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page);
  const found = await seeded(fab, '?q=cursor');
  await page.goto(dang);
  await answered(page, await next(), { json: await seeded(fab, '') });
  const threads = card(page, 'Expired threads'), cancel = threads.getByRole('button', { name: 'Cancel' });
  await promote(threads).click();
  await threads.locator('form input').fill('atlas/expiry');
  await search(page).fill('cursor');
  await search(page).press('Enter');
  await page.waitForURL(/q=cursor/);
  const read = await next();
  const failed = { status: 500, json: { error: 'database is locked' } };
  if (when.startsWith('after')) await answered(page, read, failed);
  await expect(page.locator('.finding')).toHaveCount(1);
  await cancel.click();
  // Nothing of the last search is left to act on.
  await expect(page.locator('.finding')).toHaveCount(0);
  await expect(page.getByText(when.startsWith('after') ? 'database is locked' : 'Loading review history…')).toBeVisible();
  if (when.startsWith('after')) await again(page).click();
  await answered(page, when.startsWith('after') ? await next() : read, { json: found });
  await expect(count(page)).toHaveText(`${found.findings.length} matching`);
  await expect(threads).toHaveCount(0);
  assert.deepEqual(posts, []);
});

test('cancelling before another search is read leaves what a save is waiting to say', async ({ open, fab, posts }) => {
  const page = await open();
  await page.goto(dang + '?q=');
  await expect(count(page)).toBeVisible();
  const threads = card(page, 'Expired threads'), tabs = card(page, 'Inactive tabs can still miss');
  const next = await hold(page), looks = await hold(page, { of: 'ref' }), writes = await hold(page, { of: 'post' });
  await promote(threads).click();
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form input').press('Enter');
  const post = await writes();
  // On its way, it isn't cancelled, whatever is shown.
  await page.getByRole('link', { name: 'Findings', exact: true }).click();
  await threads.getByRole('button', { name: 'Cancel' }).click({ force: true });
  await expect(threads.getByText('Saving…')).toBeVisible();
  await post.continue();
  await expect(threads.getByText('Saved. Reading the link…')).toBeVisible();
  await answered(page, await next(), { json: await seeded(fab, '') });
  await promote(tabs).click();
  await search(page).fill('cursor');
  await search(page).press('Enter');
  await page.waitForURL(/q=cursor/);
  await tabs.getByRole('button', { name: 'Cancel' }).click();
  await expect(tabs).toHaveCount(0);
  await expect(threads).toBeVisible();
  assert.equal(posts.length, 1);
  assert.equal(looks.waiting(), 0);
});

test('from a finding the list no longer has, the save is of that finding', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab, '');
  await page.goto(dang);
  await answered(page, await next(), { json: real });
  const threads = card(page, 'Expired threads');
  const without = { json: { ...real, findings: real.findings.filter(f => f.ref !== expired) } };
  await promote(threads).click();
  await threads.locator('form input').fill('atlas/expiry');
  await shown(page);
  await answered(page, await next(), without);
  await threads.locator('form input').press('Enter');
  // The list doesn't say what became of it, so it is read by itself.
  await answered(page, await next(), without);
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  await expect(page.locator('.follow-up')).toHaveCount(0);
  assert.deepEqual(posts.map(p => [p.ref, p.task]), [[expired, 'atlas/expiry']]);
  assert.deepEqual((await ledger(fab)).links[expired], ['atlas/expiry']);
  await shown(page);
  await answered(page, await next(), without);
  await expect(threads).toHaveCount(0);
});

test('light, dark and narrow, with a draft', async ({ open, screens }) => {
  const page = await open();
  await page.goto(dang + '?q=cursor');
  const flickers = card(page, 'cursor flickers');
  await promote(flickers).click();
  await flickers.locator('form input').fill('atlas/' + 'a-long-path-'.repeat(12) + 'end');
  for (const width of [1320, 375]) for (const colorScheme of ['light', 'dark']) {
    await page.setViewportSize({ width, height: 900 });
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow at ${width}px`);
    await page.screenshot({ path: `${screens}/draft-${width}-${colorScheme}.png` });
  }
});
