// Reviewing what the chief proposes: drafts, revisions, moves and deletions.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, height, inFooter, saved, startDraft, test } from '../chat.mjs';

test('a draft reviewed elsewhere must be reviewed again', async ({ chat }) => {
  const { page, visit, reload, button, shot, history, box, checkGrowth, refs, draftCard, pendingCount, reference, getJSON } = chat;
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  const backupLink = page.locator('.chat-link').filter({ hasText: 'weekly snapshots?' });
  await exportsLink.getByText('2 pending').click();
  await backupLink.getByText('1 pending').waitFor();
  const taskCard = draftCard('atlas/export');
  await pendingCount(2);
  await reference('atlas/export').press('Enter');
  await taskCard.locator('.draft-heading:focus').waitFor();
  await taskCard.getByText('Revision of r1').waitFor();
  await expect(taskCard).toHaveText(/− atlas\/import/, { useInnerText: true });
  await expect(taskCard).toHaveText(/− Include all fields/, { useInnerText: true });
  assert(await taskCard.evaluate(el => el.contains(document.activeElement)));
  await expect(page.locator('.proposal-panel, #proposal-toggle')).toHaveCount(0);
  await shot('proposals-desktop');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await page.setViewportSize({ width: 375, height: 812 });
  assert(await refs.evaluate(el => el.scrollWidth <= el.clientWidth));
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await shot('proposals-phone');
  await taskCard.getByText('Collapse').click();
  await taskCard.locator('.draft-heading[aria-expanded=false]:focus').waitFor();
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  // A second reviewer changes the draft without changing the count.
  const exportsID = new URL(page.url()).pathname.split('/').pop();
  const proposalsURL = `${api}/${exportsID}/proposals`;
  const [pending] = await getJSON(proposalsURL);
  const changed = await page.request.post(proposalsURL + '/edit', { data: {
    version: pending.version, note: { ...pending.note, text: 'Changed title\n' + 'Requirement\n'.repeat(92) },
  } });
  assert.equal(changed.status(), 200);
  await taskCard.getByText('Draft changed').waitFor();
  await expect(taskCard.locator('.draft-review')).toHaveCount(0);
  await reference('atlas/export').press('Enter');
  await taskCard.getByText('Review update ↑').waitFor();
  await expect(taskCard.getByText('Accept', { exact: true })).toHaveCount(0);
  await taskCard.getByText('Review update ↑').click();
  await page.waitForFunction(() => {
    const heading = document.querySelector('.draft-heading');
    return heading === document.activeElement && heading.getBoundingClientRect().top >= 0;
  });
  assert((await taskCard.getByText('Accept', { exact: true }).boundingBox()).y > 840);
  await taskCard.getByText('Edit', { exact: true }).click();
  const noteText = taskCard.getByLabel('Note text');
  const restoredHeight = await height(noteText);
  await checkGrowth(noteText);
  assert(await height(noteText) < restoredHeight);
  await box.fill('Leave unsent');
  await noteText.fill('Local changes');
  await noteText.press('Control+Enter');
  await expect(box).toHaveValue('Leave unsent');
  await expect(noteText).toHaveValue('Local changes');
  await noteText.fill('Export orders\n\nInclude public orders only.\nKeep the totals.');
  await button('Save draft').click();
  await taskCard.locator('.proposal-text').getByText(/Keep the totals/).waitFor();
  await backupLink.click();
  await history.getByText(/weekly snapshots\?/).waitFor();
  await reload();
  await pendingCount(1);
  await button('Dismiss').click();
  await history.locator('.proposal-receipt').filter({hasText:'Dismissed /'}).waitFor();
  await backupLink.locator('.proposal-count').waitFor({ state: 'detached' });
  await exportsLink.getByText('2 pending').click();
  await pendingCount(2);
  await taskCard.locator('.proposal-text').getByText(/Keep the totals/).waitFor();
  const exportNote = () => getJSON('/v1/notes/atlas%2Fexport');
  assert.equal((await exportNote()).history.length, 1);
});

test('review goes on while the chief replies', async ({ chat, clock }) => {
  const { page, visit, button, link, history, box, send, pendingRefs, draftCard, pendingCount, getJSON } = chat;
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  await exportsLink.getByText('2 pending').click();
  await pendingCount(2);
  const exportsID = new URL(page.url()).pathname.split('/').pop();
  const taskCard = draftCard('atlas/export');
  const exportNote = () => getJSON('/v1/notes/atlas%2Fexport');
  await box.fill('What about returns?');
  await send.click();
  await button('Interrupt').waitFor();
  await page.waitForFunction(() => window.reply?.readyState === EventSource.CLOSED);
  await page.evaluate(() => {
    window.beforeReview = window.reply;
    const frame = { base: 3, tools: 0, blocks: [{ kind: 'TEXT', text: 'Checking returns…' }] };
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  });
  await history.getByText('Checking returns…').waitFor();
  // A long, unannounced continuation hides both documents, not their paths.
  const stream = count => page.evaluate(n => {
    const frame = { base: 3, tools: 0, blocks: [{ kind: 'TEXT', text: 'Checking returns…\n\n' + 'More on refunds.\n\n'.repeat(n) }] };
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  }, count);
  await stream(60);
  await page.waitForFunction(() => [...document.querySelectorAll('.chat-document')].every(el =>
    el.getBoundingClientRect().bottom < document.querySelector('.chat-history').getBoundingClientRect().top));
  await expect(pendingRefs).toHaveCount(2);
  await box.fill('Not sent');
  await pendingRefs.first().press('Enter');
  await taskCard.locator('.draft-heading:focus').waitFor();
  await stream(80);
  await history.locator('.chat-preview p').nth(80).waitFor();
  assert(await taskCard.evaluate(el => el.getBoundingClientRect().top >= el.closest('.chat-history').getBoundingClientRect().top));
  await button('Latest ↓').click();
  // Latest hands its focus to the thread in the next frame. A fill before that
  // would clear nothing: it presses Delete wherever the focus is.
  await expect(history).toBeFocused();
  await expect(box).toHaveValue('Not sent');
  await box.fill('');
  await expect(box).toHaveValue('');
  await button('Rename').click();
  const titleInput = page.getByRole('textbox', { name: 'Conversation title' });
  await titleInput.fill('Exports and returns');
  await titleInput.press('Enter');
  await link(exportsID).getByText('Exports and returns', { exact: true }).waitFor();
  await expect(button('Interrupt')).toBeEnabled();
  await expect(history.getByText('Checking returns…')).toBeVisible();
  assert(await page.evaluate(() => window.reply === window.beforeReview));
  await taskCard.getByText('Accept', { exact: true }).click();
  await link(exportsID).getByText('1 pending').waitFor();
  await history.getByRole('link', {name:/Accepted TASK/}).waitFor();
  await expect(history.getByText('Checking returns…')).toBeVisible();
  assert(await page.evaluate(() => window.reply === window.beforeReview));
  assert.equal((await exportNote()).history.length, 2);
  assert.deepEqual((await exportNote()).note.blockedBy, []);
  await button('Dismiss').click();
  await history.locator('.proposal-receipt').filter({hasText:'Dismissed /'}).waitFor();
  await clock.settle(exportsID);
  await history.getByText(/Demo chief · turn 2/).waitFor();
});

test('Discussions find what accepted a note, and what read it', async ({ chat }) => {
  const { page, visit, reload, button, shot, focused, history, search, hits, toggleRelated, draftCard, idOf } = chat;
  const savedID = await idOf(saved);
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  await exportsLink.getByText('2 pending').click();
  const exportsID = new URL(page.url()).pathname.split('/').pop();
  await draftCard('atlas/export').getByText('Accept', { exact: true }).click();
  await history.getByRole('link', {name:/Accepted TASK/}).waitFor();
  await toggleRelated.click();
  await shot('demo-related');
  await page.locator('.chat-related').getByRole('link', {name: 'TASK /atlas/export', includeHidden:true}).click();
  await page.getByRole('link', { name: 'Discussions', exact: true }).click();
  await page.waitForURL('/conversations?path=atlas%2Fexport');
  // The existing thread keeps its search field while the route changes.
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  await expect(search).toHaveValue('/atlas/export');
  const accepted = hits.filter({ hasText: 'Accepted proposal' });
  const inspected = hits.filter({ hasText: 'Inspected' });
  await accepted.waitFor();
  await inspected.waitFor();
  await expect(hits).toHaveCount(2);
  assert.equal((await reload()).status(), 200);
  await accepted.click();
  await page.waitForURL(`/conversations/${exportsID}?turn=1`);
  await focused(`#turn-${exportsID}-1`);
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('/atlas/export');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('demo-discussions');
  await inspected.click();
  await page.waitForURL(`/conversations/${savedID}?turn=1`);
  await focused(`#turn-${savedID}-1`);
  await page.emulateMedia({ colorScheme: 'light' });
  await button('Clear filter').click();
  await search.fill('Include order totals.'); // tool result only
  await page.getByText('No matches.').waitFor();
  await search.fill('private fields out');
  await hits.filter({ hasText: 'Chief' }).click();
  await focused('#chat-match');
  await search.clear();
});

test('a brief changed after acceptance needs another look', async ({ chat }) => {
  const { page, otherWrites, visit, button, history, postJSON, probe } = chat;
  const reviewed = 'Include public orders only.\nKeep the totals.';
  const proposalsURL = await probe([{ ...startDraft, id: 'orders/export', text: 'Export orders\n\n' + reviewed }]);
  await button('Accept').click();
  await history.getByText('Check readiness →').click();
  await page.locator('[data-start="orders/export"]').click();
  await expect(page.getByLabel('Brief', { exact: true })).toHaveValue(reviewed);
  assert.deepEqual(otherWrites, []);
  await postJSON('/v1/notes', { id: 'orders/export', kind: 'TASK', text: 'Export orders\nAnother version' });
  await visit(proposalsURL.replace('/v1', '').replace('/proposals', ''));
  await history.getByText('Check readiness →').click();
  await page.setViewportSize({ width: 375, height: 812 });
  const selectedScope = page.locator('.selected[data-scope="orders/export"]');
  assert.match(await selectedScope.getAttribute('href'), /reviewed=/);
  await selectedScope.click();
  const staleReady = page.locator('[data-ready="orders/export"]');
  await staleReady.getByText(/brief changed after acceptance/).waitFor();
  await expect(staleReady.locator('[data-start]')).toHaveCount(0);
  assert.match(await staleReady.getByText('Review history').getAttribute('href'), /note=orders%2Fexport/i);

  await staleReady.getByText('Review history').click();
  await page.locator('dialog.reader').getByText('Open scope').click();
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  assert.match(page.url(), /reviewed=/);
  await staleReady.getByText(/brief changed after acceptance/).waitFor();
  await expect(staleReady.locator('[data-start]')).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 840 });
});

test('answering from the reader keeps a proposal edit', async ({ chat, fab }) => {
  const { page, otherWrites, history, documents, noteText, reader, probe } = chat;
  await probe([{ id: 'probe/csv', kind: 'TASK', text: 'Export CSV only' }], 'Review probe/csv and /fab/intake/triage-box/shape');
  await documents.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Unsaved words');
  // Inspection, including an answer receipt, must never throw away the editor.
  await history.locator('.mine .inline-note').filter({hasText:'triage-box/shape'}).click();
  await reader.getByRole('radio', {name:/One box/}).check();
  await reader.getByText('Send answer').click();
  const outcome = reader.locator('[data-answered]');
  const steered = outcome.locator('a[href="/ws/fab/intake/triage-box"]');
  await steered.waitFor();
  await expect(outcome.locator('a[href^="#note="]').first()).not.toHaveAttribute('target');
  const inspecting = page.context().waitForEvent('page');
  await steered.click();
  const work = await inspecting;
  await work.waitForURL('**/ws/fab/intake/triage-box');
  assert(await work.evaluate(() => window.opener === null));
  await work.close();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await expect(noteText).toHaveValue('Unsaved words');
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/fab%2Fintake%2Ftriage-box%2Fshape/answer']);
});

test('a withdrawn draft keeps unsaved edits and its history', async ({ chat }) => {
  const { page, button, history, refs, draftCard, pendingCount, documents, getJSON, withdraw, probe } = chat;
  const drafts = await probe([
    { id: 'probe/csv', kind: 'TASK', text: 'Export CSV only' },
    { id: 'probe/export', kind: 'TASK', text: 'Support both formats' },
  ]);
  const [csv] = await getJSON(drafts);
  await documents.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Unsaved words');
  await withdraw(drafts, csv, 'Covered by the combined export.');
  await history.getByRole('alert').filter({ hasText: 'Withdrawn by chief' }).waitFor();
  await expect(history.getByLabel('Note text')).toHaveValue('Unsaved words');
  await expect(button('Save draft')).toHaveCount(0);
  await button('Discard local edits').click();
  await refs.locator('.recovery').waitFor({state: 'detached'});
  const receipt = draftCard('probe/csv');
  await receipt.locator('.proposal-receipt').getByText(/Covered by/).waitFor();
  await expect(receipt.locator('button:not(.draft-heading,.draft-collapse)')).toHaveCount(0);
  await page.reload();
  await pendingCount(1);
  const withdrawn = documents.filter({hasText:'Withdrawn by chief'});
  await withdrawn.locator('.note-path').getByText('/probe/csv').waitFor();
  await withdrawn.getByText('Covered by the combined export.').waitFor();
  await history.locator('[data-draft="probe/csv"] .markdown').getByText('Export CSV only').waitFor();
  await expect(withdrawn.locator('button:not(.draft-heading,.draft-collapse)')).toHaveCount(0);
  await pendingCount(1);
  await history.locator('.proposal-text').getByText('Support both formats').waitFor();
  await expect(documents).toHaveCount(2);
});

test('every pending path stays above the composer', async ({ chat }) => {
  const { page, box, send, upload, refs, pendingRefs, draftCard, pendingCount, documents, getJSON, postJSON, withdraw, probe } = chat;
  // Appending and retiring drafts must not replace the composer or hide the
  // survivors behind a count. Include a path wider than the phone.
  const alternatives = ['csv', 'receipts', 'archive-' + 'a'.repeat(48)].map(name =>
    ({ id: 'shipping-options/' + name, kind: 'TASK', text: 'Explore ' + name }));
  const pile = await probe(alternatives);
  await page.setViewportSize({ width: 375, height: 740 });
  const deciding = 'Still deciding\nFirst option\nSecond option\nThird option\nMore later';
  await box.fill(deciding);
  const originalDrafts = await getJSON(pile);
  const combined = { id: 'shipping-options/together', kind: 'TASK', text: 'Share one implementation' };
  await postJSON(pile, { turn: 1, note: combined });
  const remaining = [...alternatives, combined].map(n => '/' + n.id);
  const checkPile = async () => {
    await pendingCount(remaining.length);
    await expect(pendingRefs.locator('.note-path')).toHaveText(remaining);
    assert(await refs.evaluate(el => el.scrollWidth <= el.clientWidth && el.nextElementSibling.classList.contains('chat-composer')));
    assert(await box.evaluate(el => document.activeElement === el && el.getBoundingClientRect().bottom <= innerHeight));
    assert(await send.evaluate(inFooter));
    assert(await upload.evaluate(inFooter));
    assert(await refs.evaluate(el => el.clientHeight >= 38 && el.closest('.chat-foot').scrollTop === 0));
    await expect(documents).toHaveCount(4);
  };
  await checkPile();
  assert(await refs.evaluate(el => el.scrollHeight > el.clientHeight));
  for (const draft of originalDrafts) {
    await withdraw(pile, draft, 'Covered by the shared implementation.');
    remaining.shift();
    await checkPile();
  }
  await pendingRefs.first().press('Enter');
  await draftCard(combined.id).getByText('Dismiss', { exact: true }).click();
  await refs.waitFor({state:'detached'});
  await expect(box).toHaveValue(deciding);
  await expect(documents).toHaveCount(4);
  await page.setViewportSize({ width: 1280, height: 840 });
});

test('a double click reviews nothing it did not show', async ({ chat }) => {
  const { page, button, history, documents, getJSON, postJSON, probe } = chat;
  const double = await probe([
    { id: 'probe/one', kind: 'TASK', text: 'Small task\nShort brief' },
    { id: 'probe/two', kind: 'DECISION', text: 'Use red.' },
  ]);
  await documents.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Edited Small task\nShort brief');
  await button('Save draft').scrollIntoViewIfNeeded();
  const saveBox = await button('Save draft').boundingBox();
  await page.mouse.dblclick(saveBox.x + 27, saveBox.y + 15, { delay: 120 });
  await history.locator('.proposal-text').getByText(/Edited Small task/).waitFor();
  const readDouble = () => getJSON(double);
  const afterSave = await readDouble();
  assert.deepEqual(afterSave.map(p => p.state), ['pending', 'pending']);
  await postJSON(double + '/edit', { version: afterSave[1].version, note: { ...afterSave[1].note, text: 'Use blue.' } });
  await button('Review update ↑').dblclick({ delay: 120 });
  await documents.last().getByText('Accept').waitFor();
  assert.deepEqual((await readDouble()).map(p => p.state), ['pending', 'pending']);
});

test('local edits outlive a review elsewhere', async ({ chat }) => {
  const { button, history, refs, pendingCount, documents, getJSON, postJSON, probe } = chat;
  const path = await probe([
    { id: 'probe/one', kind: 'TASK', text: 'Small task\nShort brief' },
    { id: 'probe/two', kind: 'DECISION', text: 'Use red.' },
  ]);
  const [one, two] = await getJSON(path);
  await documents.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Keep these local edits');
  await postJSON(path + '/edit', { version: two.version, note: { ...two.note, text: 'Long brief\n' + 'Requirement\n'.repeat(92) } });
  await postJSON(path + '/dismiss', one);
  const warning = documents.first().getByRole('alert');
  await warning.filter({ hasText: 'reviewed elsewhere' }).waitFor();
  await documents.first().getByText('Collapse').click();
  await pendingCount(1);
  await refs.getByText(/Unsaved edits/).click();
  await documents.first().locator('.draft-heading:focus[aria-expanded=true]').waitFor();
  await expect(documents.first().getByLabel('Note text')).toHaveValue('Keep these local edits');
  assert(await warning.evaluate(el => el.getBoundingClientRect().top >= 0 && el.getBoundingClientRect().bottom <= innerHeight));
  await button('Discard local edits').click();
});

test('labels are kept, and a new branch replaces the old', async ({ chat }) => {
  const { button, history, getJSON, postJSON, probe } = chat;
  const labeled = { id: 'probe/labels', kind: 'TASK', text: 'Example', labels: ['repo:sample/atlas', 'branch:old'] };
  await postJSON('/v1/notes', labeled);
  const labelsPath = await probe([{ ...labeled, text: 'Revised task' }]);
  await button('Edit').click();
  await history.locator('.retained-labels').getByText('repo:sample/atlas').waitFor();
  await expect(button('Remove')).toHaveCount(0);
  await button('+ Labels').click();
  await history.getByLabel('Labels 1').fill('branch:new');
  await button('Save draft').click();
  await history.locator('.proposal-diff').filter({hasText:'Changes from recorded note'}).locator('ins').getByText(/branch:new/).waitFor();
  assert.deepEqual((await getJSON(labelsPath))[0].note.labels, ['repo:sample/atlas', 'branch:new']);
});

test('a double click accepts one of two proposals', async ({ chat }) => {
  const { page, button, history, refs, documents, getJSON, postJSON, probe } = chat;
  const pair = await probe(['a', 'b'].map(id => ({ kind: 'TASK', id: 'probe/' + id, text: 'Small task' })));
  await history.waitFor();
  const [firstCard, nextCard] = await documents.all();
  assert.equal((await firstCard.boundingBox()).height, (await nextCard.boundingBox()).height);
  await firstCard.getByText('Accept').scrollIntoViewIfNeeded();
  const acceptBox = await firstCard.getByText('Accept').boundingBox();
  await page.mouse.dblclick(acceptBox.x + 25, acceptBox.y + 15, { delay: 120 });
  await history.locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
  const pairAfter = await getJSON(pair);
  assert.deepEqual(pairAfter.map(p => p.state), ['accepted', 'pending']);
  await button('Edit').click();
  await history.getByLabel('Note text').fill('More unsaved words');
  await postJSON(pair + '/accept', pairAfter[1]);
  await history.getByRole('alert').filter({ hasText: 'reviewed elsewhere' }).waitFor();
  await refs.getByText(/Unsaved edits/).click();
  await expect(history.getByLabel('Note text')).toHaveValue('More unsaved words');
  await button('Discard local edits').click();
  await refs.waitFor({state:'detached'});
  await expect(documents).toHaveCount(2);
});

test('options of several lines, compared and edited', async ({ chat }) => {
  const { page, button, history, checkGrowth, getJSON, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'probe/a', kind: 'TASK', text: 'Small task' });
  const format = { kind: 'QUESTION', id: 'probe/a/format', text: 'Format?' };
  await postJSON('/v1/notes', { ...format, options: ['CSV', 'JSON'] });
  await probe([{ ...format, options: ['CSV\nJSON'] }]);
  await history.locator('ins .proposal-item').waitFor();
  await expect(history.locator('del .proposal-item')).toHaveCount(2);
  await button('Edit').click();
  const option = history.getByLabel('Options 1');
  await expect(option).toHaveValue('CSV\nJSON');
  await page.setViewportSize({ width: 375, height: 640 });
  await checkGrowth(option);
  await option.fill('CSV\nJSON');
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.setViewportSize({ width: 1280, height: 840 });
  await history.getByLabel('Note text').fill('Which ~~old~~ **format**?');
  await button('Save draft').click();
  await expect(history.locator('.proposal-text p strong')).toHaveText('format', { useInnerText: true });
  const strike = history.locator('.proposal-text del');
  assert.equal(await strike.evaluate(el => getComputedStyle(el).display), 'inline');
  assert.equal(await strike.evaluate(el => getComputedStyle(el).textDecorationLine), 'line-through');
  assert.equal(await history.locator('.draft-changes del').last().evaluate(el => getComputedStyle(el).display), 'block');
  assert.equal((await history.locator('.draft-changes ins').last().innerText()).trim(), '+ Which ~~old~~ **format**?');
  await button('Accept').press('Enter'); // where Save draft was just clicked
  await history.getByRole('link', {name:/Accepted QUESTION/}).waitFor();
  assert.deepEqual((await getJSON('/v1/notes/probe%2Fa%2Fformat')).note.options, ['CSV\nJSON']);
});

test('a question waits for the task it belongs to', async ({ chat }) => {
  const { history, probe } = chat;
  await probe([{ kind: 'TASK', id: 'probe/b/child', text: 'Export' },
    { kind: 'QUESTION', id: 'probe/b/child/q', text: 'Format?', blocking: true }]);
  const questionCard = history.locator('[data-draft="probe/b/child/q"]');
  await questionCard.getByText('Accept TASK /probe/b/child first.').waitFor();
  await expect(questionCard.getByRole('button', { name: 'Save question for later' })).toBeDisabled();
});

test('moves a subtree, and deletes one note after a preview', async ({ chat, fab }) => {
  const { page, otherWrites, visit, button, history, related, refs, draftCard, pendingCount, reference, getJSON, postJSON } = chat;
  const { conversation: cleanup } = await postJSON(api, { text: 'Organize the order notes' });
  const ops = `${api}/${cleanup.id}`;
  await postJSON(ops + '/pause', {});
  for (const [id, text, blockedBy] of [['orders/export', 'Export orders'], ['orders/export/privacy', 'Hide private fields'],
    ['orders/draft', 'Try spreadsheet export'], ['orders/ship', 'Ship the export', ['orders/draft']]]) {
    await postJSON('/v1/notes', { id, text, blockedBy, kind: 'TASK' });
  }
  await postJSON(ops + '/proposals', { turn: 1, note: { id: 'orders/export' }, operation: 'move', to: 'reports/orders', reason: 'Keep the export task with reporting.' });
  await postJSON(ops + '/proposals', { turn: 1, note: { id: 'orders/draft' }, operation: 'deletion', reason: 'The spreadsheet experiment was superseded by CSV.' });
  await visit('/conversations/' + cleanup.id);
  await pendingCount(2);
  await reference('orders/draft').click();
  await draftCard('orders/draft').locator('.draft-heading:focus').waitFor();
  await history.getByText('/orders/export/privacy → /reports/orders/privacy').waitFor();
  await expect(draftCard('orders/draft').getByText('Edit')).toHaveCount(0);
  await expect(button('Accept and delete')).toHaveCount(0);
  await button('Preview deletion').click();
  await history.getByText('orders/ship stops waiting on orders/draft').waitFor();
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/orders%2Fdraft?preview=1']);
  assert.equal((await page.request.get('/v1/notes/orders%2Fdraft')).status(), 200);
  await button('Accept and delete').click();
  await pendingCount(1);
  assert.equal((await page.request.get('/v1/notes/orders%2Fdraft')).status(), 404);
  await button('Accept move').click();
  await refs.waitFor({state:'detached'});
  assert.equal((await page.request.get('/v1/notes/reports%2Forders%2Fprivacy')).status(), 200);
  assert.deepEqual((await getJSON(ops + '/proposals')).map(p => p.state), ['accepted', 'accepted']);
  await related.getByRole('link', {name: 'TASK /reports/orders', includeHidden:true}).waitFor({ state: 'attached' });
  await expect(related.getByRole('link', {name: 'TASK /orders/draft', includeHidden:true})).toHaveCount(0);
});
