// A conversation's turns: interrupting, resuming, queueing, failing, and what
// organizes them in the list. The demo's chief answers, or mockThreads where a
// test needs a failure.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, mockThreads, saved, test } from '../chat.mjs';

test('follow-ups queue while paused, and count once confirmed', async ({ chat, clock }) => {
  const {
    page, posts, visit, reload, button, shot, focused, history, box, send, paths, noPaths, partialPath, pathStyle,
    checkInline, search, hits, related, toggleRelated,
  } = chat;
  const fresh = 'What needs attention today?';
  await visit('/conversations');
  await box.fill(fresh);
  await box.press('Control+Enter');
  await button('Interrupt').click();
  await button('Resume').waitFor();
  const id = new URL(page.url()).pathname.split('/').pop();
  const queued = page.waitForRequest(r => new URL(r.url()).pathname.endsWith(`/${id}/messages`) && r.method() === 'POST');
  await box.fill('Focus on the export.');
  await expect(send).toBeEnabled();
  await box.press('Control+Enter');
  assert.equal((await queued).postDataJSON().pausedTurn, 1);
  await history.getByText('You · #1 · Pending').waitFor();
  // Complete by pointer while paused. Only Send may queue this follow-up;
  // after confirmation follow its exact path through Related and Discussions.
  await box.fill('Check the CSV totals too for /imp');
  await checkInline('/imp');
  const draftStyle = await partialPath.evaluate(pathStyle);
  await paths.getByText('/atlas/import').click();
  await noPaths();
  assert(await box.evaluate(el => el === document.activeElement));
  await page.keyboard.type('.');
  await expect(box).toHaveValue('Check the CSV totals too for /atlas/import.');
  assert.deepEqual(posts, [api, `${api}/${id}/pause`, `${api}/${id}/messages`]);
  await send.click();
  await history.getByText('You · #2 · Pending').waitFor();
  await button('Resume').waitFor();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('interrupt-paused');
  await page.setViewportSize({ width: 375, height: 812 });
  await button('Resume').scrollIntoViewIfNeeded();
  await shot('interrupt-mobile');
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  await box.fill('And tomorrow?');
  await shot('demo-paused');
  await reload();
  await send.waitFor();
  await expect(button('Resume')).toHaveCount(0);
  await expect(box).toHaveValue('And tomorrow?');
  await expect(history.locator('strong')).toHaveText(['You', 'You · #1 · Pending', 'You · #2 · Pending']);
  await search.fill('CSV totals too');
  await hits.getByText('You').click();
  await focused('.mine #chat-match');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Pending', { useInnerText: true });
  await shot('queued-search');
  await expect(page.locator('.chat-related')).toHaveCount(0);
  await box.clear();
  await button('Resume').click();
  await history.getByText('You · #2 · Confirmed').waitFor();
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('confirmed-search');
  await page.emulateMedia({ colorScheme: 'light' });
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('CSV totals too');
  await search.clear();
  await clock.settle(id);
  await history.getByText(/Demo chief · turn 1/).waitFor();
  await box.fill('And tomorrow?');
  await send.click();
  await clock.settle(id);
  await history.getByText(/Demo chief · turn 2/).waitFor();
  await reload();
  await history.getByText(/Demo chief · turn 2/).waitFor();
  assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
    fresh, 'Focus on the export.', 'Check the CSV totals too for /atlas/import.', `Demo chief · turn 1. You started with: ${fresh}`,
    'And tomorrow?', `Demo chief · turn 2. You started with: ${fresh}`,
  ]);
  await expect(history.locator('.chat-source')).toHaveCount(2);
  await expect(history.locator(`#turn-${id}-2 .prose`)).toHaveText('And tomorrow?', { useInnerText: true });
  await expect(history.locator('.mine .chat-object')).toHaveText('/atlas/import', { useInnerText: true });
  assert.deepEqual(await history.locator('.mine .chat-object').evaluate(pathStyle), draftStyle);
  await toggleRelated.click();
  await related.getByText('Mentions · 1').click();
  await related.getByRole('link', {name: 'TASK /atlas/import', includeHidden:true}).click();
  await page.getByRole('link', { name: 'Discussions', exact: true }).click();
  await hits.getByText('Mentioned · Turn 1 · You').click();
  await focused(`#turn-${id}-1`);
  assert.equal(new URL(page.url()).pathname + new URL(page.url()).search, `/conversations/${id}?turn=1`);
  await shot('followup-discussions');
  await search.fill('CSV totals too');
  await hits.getByText('You', { exact: true }).click();
  await focused('.mine #chat-match');
  assert.equal(new URL(page.url()).search, '');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
  await button('Back to results').click();
  await focused('#chat-result');
  await search.clear();
});

test('Interrupt, Send and Resume take turns as the one primary action', async ({ chat }) => {
  const { page, visit, shot, history, box, send } = chat;
  const { writes } = await mockThreads(page);
  const primary = primaryAction(chat);
  await visit('/conversations');
  await box.fill('Review the migration plan');
  await box.press('Control+Enter');
  await page.waitForURL('/conversations/new-42');
  const blankAction = async name => {
    const action = await primary(name);
    await expect(action).toHaveAttribute('type', 'button');
    await box.press('Control+Enter');
    await box.fill('  \n');
    await box.press('Control+Enter');
    await box.evaluate(el => el.form.requestSubmit());
    await action.press('Control+Enter');
    await box.fill('One more thing');
    await primary('Send');
    await expect(action).toHaveCount(0);
    await box.clear();
    return primary(name);
  };
  const interrupt = await blankAction('Interrupt');
  await expect(interrupt).toHaveAttribute('title', 'Interrupt');
  await expect(interrupt).toHaveAttribute('aria-label', 'Interrupt');
  assert(await interrupt.evaluate(el => el.offsetWidth === el.offsetHeight && !!el.querySelector('svg')));
  assert.equal(writes.length, 1);
  const followup = 'Check the staging plan.';
  await box.fill(followup);
  await box.press('Control+Enter');
  await history.getByText('You · #1 · Pending').waitFor();
  await interrupt.click();
  await history.getByText('You · #1 · Interrupted').waitFor();
  await history.getByText(/Discarded before the chief read it/).waitFor();
  const resume = await blankAction('Resume');
  assert.equal(writes.length, 3);
  await box.fill('Start with rollback options.');
  await send.click();
  await history.getByText('You · #2 · Pending').waitFor();
  await resume.waitFor();
  await shot('interrupt-discarded');
  await resume.click();
  await primary('Interrupt');
  await history.getByText('You · #2 · Confirmed').waitFor();
  await expect(history.getByText('You · #1 · Interrupted')).toBeVisible();
  assert.deepEqual(writes.slice(1), [
    { id: 'new-42', action: 'messages', body: { text: followup } },
    { id: 'new-42', action: 'pause', body: {} },
    { id: 'new-42', action: 'messages', body: { text: 'Start with rollback options.', pausedTurn: 1 } },
    { id: 'new-42', action: 'resume', body: {} },
  ]);
  await expect(box).toHaveValue('');
});

test('a refused, lost or failed turn keeps the draft', async ({ chat }) => {
  const { page, visit, reload, button, link, entry, history, box, send } = chat;
  const mock = await mockThreads(page);
  const { msg, a, writes } = mock;
  const primary = primaryAction(chat);
  await visit('/conversations/b_2');
  await box.fill('Only integration tests');
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await box.fill('Include totals');
  mock.reject = true;
  await send.click();
  await page.getByText('Chief is already busy').waitFor();
  await expect(box).toHaveValue('Include totals');
  mock.reject = false;
  mock.hold = Promise.withResolvers();
  await send.click();
  await page.locator('.chat-composer textarea:disabled').waitFor();
  await link('b_2').click();
  await history.getByText(/slow test/).waitFor();
  mock.hold.resolve();
  const working = entry('a-1').getByLabel('Working now');
  await working.waitFor();
  await expect(box).toHaveValue('Only integration tests');
  assert(!(await history.innerText()).includes('totals'));
  assert.deepEqual(writes.at(-1), { id: 'a-1', action: 'messages', body: { text: 'Include totals' } });
  a.conversation.state = 'interrupted';
  a.messages.push({ ...msg('USER', 'What about the fees?'), sendState: 'uncertain', ref: '#4' });
  a.error = 'Connection closed';
  await working.waitFor({ state: 'detached' }); // polling, no SSE
  await link('a-1').click();
  await page.getByText(/Turn interrupted/).waitFor();
  await history.getByText('Include totals', { exact: true }).waitFor();
  await history.getByText(/Delivery uncertain/).waitFor();
  await expect(box).toHaveValue('');
  await box.fill('Check progress first');
  mock.lose = true;
  await send.click();
  await page.getByText(/Outcome unknown/).waitFor();
  mock.lose = false;
  await history.getByText('Check progress first').waitFor();
  await primary('Send');
  await expect(button('Interrupt')).toHaveCount(0);
  a.conversation.state = 'idle';
  await reload();
  await page.getByText(/Outcome unknown/).waitFor();
  await expect(box).toHaveValue('Check progress first');
  mock.offline = true;
  await page.getByText(/Showing last update/).waitFor();
  await expect(send).toBeDisabled();
  mock.offline = false;
  a.conversation.state = 'failed';
  a.error = 'stream error: stream ID 39; INTERNAL_ERROR; received from peer\n<provider> connection reset';
  const retry = button('Retry');
  const raw = page.locator('.chat-progress .chat-warning');
  await retry.waitFor();
  await expect(raw).toHaveText(a.error);
  await expect(box).toHaveValue('Check progress first');
  assert.equal(writes.length, 3);
  mock.hold = Promise.withResolvers();
  const failedAt = a.conversation.updatedAt;
  const retrying = page.waitForRequest(r => new URL(r.url()).pathname.endsWith('/a-1/retry'));
  await retry.click();
  assert.deepEqual((await retrying).postDataJSON(), { failedAt });
  await page.locator('.chat-composer textarea:disabled').waitFor();
  assert(await retry.isDisabled() && await send.isDisabled());
  mock.hold.resolve();
  await page.getByText(/Chief is working/).waitFor();
  await expect(retry).toHaveCount(0);
  await expect(raw).toHaveCount(0);
  a.conversation.state = 'idle';
  a.messages.push(msg('ASSISTANT', 'The export includes totals.'));
  await history.getByText('The export includes totals.').waitFor();
  await expect(box).toHaveValue('Check progress first');
  await expect(retry).toHaveCount(0);
});

test('a saved conversation shows its blocks, and goes on after a reload', async ({ chat, clock }) => {
  const { page, messagesSent, visit, reload, shot, history, box, send } = chat;
  await visit('/conversations');
  await page.locator('.r-title').getByText(saved).click();
  await history.getByText(saved).waitFor();
  const savedID = new URL(page.url()).pathname.split('/').pop();
  const checkSaved = async () => {
    await history.getByText(saved).waitFor();
    assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
      saved, 'Reasoning', "I'll check both sources.", 'Read 1 brief, 1 event page', 'brief', 'events', 'Reasoning',
    ]);
    for (const label of await history.locator('summary').all()) await label.click();
    assert.deepEqual(await history.locator('pre').allTextContents(), [
      'Check the brief and recent activity.', '{"scope":"atlas/export"}', 'Include order totals.',
      '{"workstream":"atlas/export"}', 'The CSV build passed.', 'Compare the output with the totals requirement.',
    ]);
  };
  await checkSaved();
  await reload();
  await checkSaved();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await history.evaluate(el => { el.scrollTop = 0; });
  await shot('demo-blocks');
  await page.emulateMedia({ colorScheme: 'light' });
  await box.fill('Check the totals.');
  await box.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, repeat: true });
  await box.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, isComposing: true });
  await expect(send).toBeEnabled();
  await box.press('Control+Enter');
  await history.getByText('Check the totals.').waitFor();
  await clock.settle(savedID);
  await history.getByText(`Demo chief · turn 2. You started with: ${saved}`).waitFor();
  await expect(history).toHaveText(/interrupted/i, { useInnerText: true });
  assert.deepEqual(messagesSent, ['Check the totals.']);
});

test('renaming keeps the draft, and what was typed when it fails', async ({ chat }) => {
  const { page, visit, reload, button, link, focused, box, search, hits, idOf } = chat;
  const id = await idOf(saved);
  await visit(`/conversations/${id}`);
  await box.fill('And tomorrow?');
  const titleInput = page.getByRole('textbox', { name: 'Conversation title' });
  const rename = button('Rename');
  const renamed = 'Today’s priorities';
  const checkTitle = async (name, title) => {
    await page.locator('.chat-heading').getByRole('heading', { name: title, exact: true }).waitFor({ timeout: 2000 });
    await expect(link(name)).toHaveText(title, { timeout: 2000 });
    assert.equal(new URL(page.url()).pathname, `/conversations/${name}`);
  };
  await rename.click();
  await page.waitForSelector('#chat-title:focus');
  await expect(titleInput).toHaveValue(saved);
  await titleInput.fill('   ');
  await expect(button('Save')).toBeDisabled();
  await titleInput.press('Enter');
  await titleInput.fill('Not this one');
  await titleInput.press('Escape');
  await checkTitle(id, saved);
  await rename.click();
  await expect(titleInput).toHaveValue(saved);
  await titleInput.fill(`  ${renamed}  `);
  await titleInput.press('Enter');
  await checkTitle(id, renamed);
  await search.fill('priorities');
  await hits.getByText('Title').click();
  await focused('h1 #chat-match');
  await rename.click();
  await expect(titleInput).toHaveValue(renamed);
  await titleInput.press('Escape');
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('priorities');
  await search.clear();
  await expect(box).toHaveValue('And tomorrow?');
  await reload();
  await checkTitle(id, renamed);
  // Fail just the first attempt; retry against the real handler.
  await page.route(`${api}/${id}/rename`, route => route.fulfill({ status: 503, json: { error: 'Try again' } }), { times: 1 });
  await rename.click();
  await titleInput.fill('Export status');
  await button('Save').click();
  await page.getByRole('alert').filter({ hasText: 'Try again' }).waitFor();
  await expect(titleInput).toHaveValue('Export status');
  await expect(link(id)).toHaveText(renamed);
  await search.fill('export status');
  await page.getByText('No matches.', { exact: true }).waitFor();
  await button('Save').click();
  await hits.getByText('Title').waitFor();
  await expect(hits.locator('.chat-subject')).toHaveText('Export status');
  await search.clear();
  await checkTitle(id, 'Export status');
});

test('pin and archive, with a draft open', async ({ chat }) => {
  const { page, visit, reload, link, entry, organize, archive, history, box, search, hits, idOf } = chat;
  const savedID = await idOf(saved);
  await visit(`/conversations/${savedID}`);
  await history.getByText(saved).waitFor();
  await link(savedID).waitFor();
  // The older thread is open. Keep the draft and the URL even when its
  // own row disappears; restore it through search from another thread.
  const sidebarOrder = () => page.locator('.chat-list .r-title').evaluateAll(links => links.map(a => a.pathname));
  const unpinnedOrder = await sidebarOrder();
  const older = `/conversations/${savedID}`;
  const newer = unpinnedOrder[0];
  assert(newer !== older);
  const pinnedOrder = [older, ...unpinnedOrder.filter(p => p !== older)];
  await box.fill('Not ready to send');
  await organize(savedID, 'Pin');
  await expect.poll(sidebarOrder).toEqual(pinnedOrder);
  // The menu has what applies now, and gives the focus back.
  await expect(entry(savedID).locator('.r-more')).toBeFocused();
  await organize(savedID, 'Archive');
  await link(savedID).waitFor({ state: 'detached' });
  await page.locator('.chat-heading').getByText('Archived').waitFor();
  assert.equal(new URL(page.url()).pathname, older);
  await expect(box).toHaveValue('Not ready to send');
  await reload();
  await page.locator('.chat-heading').getByText('Archived').waitFor();
  await expect(box).toHaveValue('Not ready to send');
  await box.clear();
  await page.locator(`.r-title[href="${newer}"]`).waitFor();
  await expect(link(savedID)).toHaveCount(0);
  await expect(archive).toHaveText('Archived1');
  await archive.click();
  await expect.poll(sidebarOrder).toEqual([older]);
  await expect(archive).toHaveText('Back to conversations');
  // A second click this soon would count as a double click.
  await archive.press('Enter');
  await page.locator(`.r-title[href="${newer}"]`).click();
  await page.waitForURL(newer);
  await search.fill('the export going');
  await hits.getByText(/Archived/).first().waitFor();
  // Both the title and the first message match.
  const found = page.locator('.r-hit').first();
  await found.hover();
  await found.locator('.r-more').click();
  await page.getByRole('menuitem', { name: 'Restore', exact: true }).click();
  await expect(hits.getByText(/Archived/)).toHaveCount(0);
  assert.equal(new URL(page.url()).pathname, newer);
  await search.clear();
  assert.deepEqual(await sidebarOrder(), pinnedOrder);
  await organize(savedID, 'Unpin');
  await expect.poll(sidebarOrder).toEqual(unpinnedOrder);
});

// Beside Keep going, the composer has one button, and it is name's.
const primaryAction = ({ page, button }) => async name => {
  const action = button(name);
  await action.waitFor();
  await expect(action).toBeEnabled();
  await expect(page.locator('.chat-box button:not([role=switch])')).toHaveCount(1);
  assert(await action.evaluate(el => el.matches('.chat-composer .btn-primary')));
  await expect(button('Pause')).toHaveCount(0);
  return action;
};
