// Reviewing what the chief proposes: drafts, revisions, moves and deletions.
import assert from 'node:assert/strict';
import { api, expect, height, inFooter, saved, startDraft, test } from '../chat.mjs';

test('a draft changed elsewhere is read as it is now', async ({ chat }) => {
  const { page, visit, reload, button, shot, history, box, checkGrowth, panel, openDraft, noteText, pendingCount, getJSON } = chat;
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  const backupLink = page.locator('.chat-link').filter({ hasText: 'weekly snapshots?' });
  await exportsLink.getByText('2 pending').click();
  await backupLink.getByText('1 pending').waitFor();
  await pendingCount(2);
  const taskCard = await openDraft('atlas/export');
  await button('Revision of r1: compare').click();
  await taskCard.locator('del.diff').getByText('/atlas/import').waitFor();
  await taskCard.locator('del.diff').getByText('Include all fields').waitFor();
  await expect(button('Accept')).toHaveCount(0);
  await shot('proposals-desktop');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await page.setViewportSize({ width: 375, height: 812 });
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  assert(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
  await shot('proposals-phone');
  await button('All proposals').click();
  await button('Close panel').click();
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  await expect(button('Back to latest')).toHaveCount(0); // closing it ended that look
  const accept = await button('Accept').boundingBox();
  // A second reviewer changes the draft without changing the count.
  const exportsID = new URL(page.url()).pathname.split('/').pop();
  const proposalsURL = `${api}/${exportsID}/proposals`;
  const [pending] = await getJSON(proposalsURL);
  const changed = await page.request.post(proposalsURL + '/edit', { data: {
    version: pending.version, note: { ...pending.note, text: 'Changed title\n' + 'Requirement\n'.repeat(92) },
  } });
  assert.equal(changed.status(), 200);
  await taskCard.locator('.markdown').getByText('Changed title').waitFor();
  await taskCard.locator('.draft-changed').getByText('Rewritten just now').waitFor();
  assert.deepEqual(await button('Accept').boundingBox(), accept);
  await button('Edit').click();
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
  await taskCard.locator('.markdown').getByText(/Keep the totals/).waitFor();
  await backupLink.click();
  await history.getByText(/weekly snapshots\?/).waitFor();
  await reload();
  await pendingCount(1);
  await button('Dismiss').click();
  await panel.locator('.proposal-receipt').getByText('Dismissed /').waitFor();
  await backupLink.locator('.proposal-count').waitFor({ state: 'detached' });
  await exportsLink.getByText('2 pending').click();
  await pendingCount(2);
  await openDraft('atlas/export');
  await taskCard.locator('.markdown').getByText(/Keep the totals/).waitFor();
  assert.equal((await getJSON('/v1/notes/atlas%2Fexport')).history.length, 1);
});

test('review goes on while the chief replies', async ({ chat, clock }) => {
  const { page, visit, button, link, history, box, send, panel, mention, openDraft, pendingCount, getJSON } = chat;
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  await exportsLink.getByText('2 pending').click();
  await pendingCount(2);
  const exportsID = new URL(page.url()).pathname.split('/').pop();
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
  // A long, unannounced continuation. The thread follows it, whatever happens
  // in the panel.
  const stream = count => page.evaluate(n => {
    const frame = { base: 3, tools: 0, blocks: [{ kind: 'TEXT', text: 'Checking returns…\n\n' + 'More on refunds.\n\n'.repeat(n) }] };
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  }, count);
  await stream(60);
  const atEnd = () => page.waitForFunction(() => {
    const el = document.querySelector('.chat-history');
    return el.scrollHeight - el.scrollTop - el.clientHeight < 2;
  });
  await expect(mention('atlas/export')).not.toBeInViewport();
  await box.fill('Not sent');
  await openDraft('atlas/export');
  await stream(80);
  await history.locator('.chat-preview p').nth(80).waitFor();
  await atEnd();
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
  await button('Accept').click();
  await link(exportsID).getByText('1 pending').waitFor();
  await panel.locator('.proposal-receipt').getByText('Accepted as r2').waitFor();
  await expect(mention('atlas/export')).toContainText('Accepted');
  await stream(90);
  await history.locator('.chat-preview p').nth(90).waitFor();
  await atEnd();
  assert(await page.evaluate(() => window.reply === window.beforeReview));
  assert.equal((await exportNote()).history.length, 2);
  assert.deepEqual((await exportNote()).note.blockedBy, []);
  await button('Next').click();
  await button('Dismiss').click();
  await panel.locator('.proposal-receipt').getByText('Dismissed /').waitFor();
  await clock.settle(exportsID);
  await history.getByText(/Demo chief · turn 2/).waitFor();
});

test('Discussions find what accepted a note, and what read it', async ({ chat }) => {
  const { page, visit, reload, button, shot, focused, panel, search, hits, toggleRelated, openDraft, idOf } = chat;
  const savedID = await idOf(saved);
  await visit('/conversations');
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  await exportsLink.getByText('2 pending').click();
  const exportsID = new URL(page.url()).pathname.split('/').pop();
  await openDraft('atlas/export');
  await button('Accept').click();
  await panel.getByRole('link', { name: 'Open note →' }).waitFor();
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
  const { page, otherWrites, visit, button, panel, openMention, postJSON, probe } = chat;
  const reviewed = 'Include public orders only.\nKeep the totals.';
  const proposalsURL = await probe([{ ...startDraft, id: 'orders/export', text: 'Export orders\n\n' + reviewed }]);
  await button('Accept').click();
  await panel.getByText('Check readiness →').click();
  await page.locator('[data-start="orders/export"]').click();
  await expect(page.getByLabel('Brief', { exact: true })).toHaveValue(reviewed);
  assert.deepEqual(otherWrites, []);
  await postJSON('/v1/notes', { id: 'orders/export', kind: 'TASK', text: 'Export orders\nAnother version' });
  await visit(proposalsURL.replace('/v1', '').replace('/proposals', ''));
  await openMention('orders/export');
  await panel.getByText('Check readiness →').click();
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
  const { page, otherWrites, button, history, noteText, reader, probe } = chat;
  await probe([{ id: 'probe/csv', kind: 'TASK', text: 'Export CSV only' }], 'Review probe/csv and /fab/intake/triage-box/shape');
  await button('Edit').click();
  await noteText.fill('Unsaved words');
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
  const { page, button, history, panel, rows, row, mention, openMention, noteText, pendingCount, getJSON, withdraw, probe } = chat;
  const drafts = await probe([
    { id: 'probe/csv', kind: 'TASK', text: 'Export CSV only' },
    { id: 'probe/export', kind: 'TASK', text: 'Support both formats' },
  ]);
  const [csv] = await getJSON(drafts);
  await button('Edit').click();
  await noteText.fill('Unsaved words');
  await withdraw(drafts, csv, 'Covered by the combined export.');
  await panel.getByRole('alert').filter({ hasText: 'Withdrawn by chief' }).waitFor();
  await expect(noteText).toHaveValue('Unsaved words');
  await expect(button('Save draft')).toHaveCount(0);
  await expect(row('probe/csv')).toContainText('Unsaved edits');
  await button('Discard local edits').click();
  await expect(row('probe/csv')).toContainText('Withdrawn');
  await panel.locator('.proposal-receipt').getByText(/Covered by/).waitFor();
  await expect(panel.locator('.draft-acts button')).toHaveText(['Next']);
  await page.reload();
  await pendingCount(1);
  await expect(rows).toHaveCount(1);
  await panel.locator('.markdown').getByText('Support both formats').waitFor();
  await expect(mention('probe/csv')).toContainText('Withdrawn');
  const withdrawn = await openMention('probe/csv');
  await withdrawn.getByText('Withdrawn by chief. Covered by the combined export.').waitFor();
  await withdrawn.locator('.markdown').getByText('Export CSV only').waitFor();
  await expect(panel.locator('.draft-acts button')).toHaveText(['Next']);
  await pendingCount(1);
  await expect(history.locator('.chat-ref')).toHaveCount(2);
});

test('a pile of proposals leaves the composer alone', async ({ chat }) => {
  const { page, button, box, send, upload, panel, history, openDraft, getJSON, postJSON, withdraw, probe } = chat;
  // Appending and retiring drafts must not replace the composer or take its
  // room. Include a path wider than the phone.
  const alternatives = ['csv', 'receipts', 'archive-' + 'a'.repeat(48)].map(name =>
    ({ id: 'shipping-options/' + name, kind: 'TASK', text: 'Explore ' + name }));
  const pile = await probe(alternatives);
  await page.setViewportSize({ width: 375, height: 740 });
  const deciding = 'Still deciding\nFirst option\nSecond option\nThird option\nMore later';
  await box.fill(deciding);
  const originalDrafts = await getJSON(pile);
  const combined = { id: 'shipping-options/together', kind: 'TASK', text: 'Share one implementation' };
  await postJSON(pile, { turn: 1, note: combined });
  const bar = page.locator('#review-bar');
  const checkPile = async label => {
    await expect(bar).toHaveText(label);
    assert(await box.evaluate(el => document.activeElement === el && el.getBoundingClientRect().bottom <= innerHeight));
    assert(await send.evaluate(inFooter));
    assert(await upload.evaluate(inFooter));
    assert(await bar.evaluate(el => el.clientHeight >= 38 && el.closest('.chat-foot').scrollTop === 0));
    assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
    await expect(panel).toBeHidden();
  };
  await checkPile('4 proposals');
  let left = 4;
  for (const draft of originalDrafts) {
    await withdraw(pile, draft, 'Covered by the shared implementation.');
    left--;
    await checkPile(left === 1 ? '1 proposal' : left + ' proposals');
  }
  await bar.click();
  assert(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
  await openDraft(combined.id);
  await panel.getByLabel('Edit or dismiss').click();
  await button('Dismiss').click();
  await panel.locator('.proposal-receipt').getByText('Dismissed /').waitFor();
  await button('All proposals').click();
  await button('Close panel').click();
  await expect(bar).toHaveText('4 reviewed');
  await expect(box).toHaveValue(deciding);
  await expect(history.locator('.chat-ref')).toHaveCount(4);
});

test('a double click reviews nothing it did not show', async ({ chat }) => {
  const { page, button, panel, noteText, getJSON, probe } = chat;
  const double = await probe([
    { id: 'probe/one', kind: 'TASK', text: 'Small task\nShort brief' },
    { id: 'probe/two', kind: 'DECISION', text: 'Use red.' },
  ]);
  await button('Edit').click();
  await noteText.fill('Edited Small task\nShort brief');
  const saveBox = await button('Save draft').boundingBox();
  await page.mouse.dblclick(saveBox.x + 27, saveBox.y + 15, { delay: 120 });
  await panel.locator('.markdown').getByText(/Edited Small task/).waitFor();
  const pending = async () => assert.deepEqual((await getJSON(double)).map(p => p.state), ['pending', 'pending']);
  await pending();
  // On a phone the note replaces the list under the pointer.
  await page.setViewportSize({ width: 375, height: 740 });
  await page.locator('#review-bar').click();
  await panel.locator('.review-open').last().dblclick({ delay: 120 });
  await expect(button('Accept')).toBeEnabled();
  await pending();
});

test('a click as the text changes accepts nothing', async ({ chat }) => {
  const { page, button, panel, getJSON, postJSON, probe } = chat;
  const path = await probe([{ id: 'probe/one', kind: 'DECISION', text: 'Use red.' }]);
  const [one] = await getJSON(path);
  // The click he was already making when the new text replaced the old.
  await page.evaluate(() => new MutationObserver((_, watch) => {
    if (!document.querySelector('.draft[data-fresh="true"]')) return;
    watch.disconnect();
    [...document.querySelectorAll('.draft-acts button')].find(b => b.textContent === 'Accept').click();
  }).observe(document.body, { subtree: true, childList: true, attributes: true, attributeFilter: ['data-fresh'] }));
  await postJSON(path + '/edit', { version: one.version, note: { ...one.note, text: 'Use blue.' } });
  await panel.getByRole('alert').getByText('Changed as you clicked. The latest is shown.').waitFor();
  assert.deepEqual((await getJSON(path)).map(p => p.state), ['pending']);
  await panel.locator('.draft[data-fresh="false"] .markdown').getByText('Use blue.').waitFor();
  await button('Accept').click();
  await panel.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
});

test('local edits outlive a review elsewhere', async ({ chat }) => {
  const { button, panel, row, openDraft, noteText, pendingCount, getJSON, postJSON, probe } = chat;
  const path = await probe([
    { id: 'probe/one', kind: 'TASK', text: 'Small task\nShort brief' },
    { id: 'probe/two', kind: 'DECISION', text: 'Use red.' },
  ]);
  const [one, two] = await getJSON(path);
  await button('Edit').click();
  await noteText.fill('Keep these local edits');
  await postJSON(path + '/edit', { version: two.version, note: { ...two.note, text: 'Long brief\n' + 'Requirement\n'.repeat(92) } });
  await postJSON(path + '/dismiss', one);
  const warning = panel.getByRole('alert').filter({ hasText: 'reviewed elsewhere' });
  await warning.waitFor();
  await pendingCount(1);
  await openDraft('probe/two');
  await expect(noteText).toHaveCount(0);
  await expect(row('probe/one')).toContainText('Unsaved edits');
  await openDraft('probe/one');
  await expect(noteText).toHaveValue('Keep these local edits');
  await expect(warning).toBeInViewport();
  await button('Discard local edits').click();
  await expect(row('probe/one')).toContainText('Dismissed');
});

test('labels are kept, and a new branch replaces the old', async ({ chat }) => {
  const { button, panel, getJSON, postJSON, probe } = chat;
  const labeled = { id: 'probe/labels', kind: 'TASK', text: 'Example', labels: ['repo:sample/atlas', 'branch:old'] };
  await postJSON('/v1/notes', labeled);
  const labelsPath = await probe([{ ...labeled, text: 'Revised task' }]);
  await button('Edit').click();
  await panel.locator('.retained-labels').getByText('repo:sample/atlas').waitFor();
  await expect(button('Remove')).toHaveCount(0);
  await button('+ Labels').click();
  await panel.getByLabel('Labels 1').fill('branch:new');
  await button('Save draft').click();
  await button('Revision of r1: compare').click();
  await panel.locator('.draft-fields ins').getByText('branch:new').waitFor();
  assert.deepEqual((await getJSON(labelsPath))[0].note.labels, ['repo:sample/atlas', 'branch:new']);
});

test('a double click accepts one of two proposals', async ({ chat }) => {
  const { page, button, panel, row, draftCard, noteText, pendingCount, getJSON, postJSON, probe } = chat;
  const pair = await probe(['a', 'b'].map(id => ({ kind: 'TASK', id: 'probe/' + id, text: 'Small task' })));
  const acceptBox = await button('Accept').boundingBox();
  await page.mouse.dblclick(acceptBox.x + 25, acceptBox.y + 15, { delay: 120 });
  await panel.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  // Next is the only way on, and out from under the click.
  await expect(row('probe/a')).toContainText('Accepted');
  await draftCard('probe/a').waitFor();
  assert((await button('Next').boundingBox()).x > acceptBox.x + acceptBox.width);
  const pairAfter = await getJSON(pair);
  assert.deepEqual(pairAfter.map(p => p.state), ['accepted', 'pending']);
  await button('Next').click();
  await draftCard('probe/b').waitFor();
  await button('Edit').click();
  await noteText.fill('More unsaved words');
  await postJSON(pair + '/accept', pairAfter[1]);
  await panel.getByRole('alert').filter({ hasText: 'reviewed elsewhere' }).waitFor();
  await expect(noteText).toHaveValue('More unsaved words');
  await button('Discard local edits').click();
  await pendingCount(0);
  await expect(row('probe/b')).toContainText('Accepted');
  await expect(button('Next')).toHaveCount(0);
});

test('options of several lines, compared and edited', async ({ chat }) => {
  const { page, button, panel, openDraft, noteText, checkGrowth, getJSON, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'probe/a', kind: 'TASK', text: 'Small task' });
  const format = { kind: 'QUESTION', id: 'probe/a/format', text: 'Format?' };
  await postJSON('/v1/notes', { ...format, options: ['CSV', 'JSON'] });
  await probe([{ ...format, options: ['CSV\nJSON'] }]);
  const compare = button('Revision of r1: compare');
  await compare.click();
  await panel.locator('.draft-fields ins .proposal-item').waitFor();
  await expect(panel.locator('.draft-fields del .proposal-item')).toHaveCount(2);
  await button('Back to latest').click();
  await button('Edit').click();
  const option = panel.getByLabel('Options 1');
  await expect(option).toHaveValue('CSV\nJSON');
  await page.setViewportSize({ width: 375, height: 640 });
  await page.locator('#review-bar').click();
  await openDraft(format.id);
  await checkGrowth(option);
  await option.fill('CSV\nJSON');
  assert(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.setViewportSize({ width: 1280, height: 840 });
  await noteText.fill('Which ~~old~~ **format**?');
  await button('Save draft').click();
  await expect(panel.locator('.markdown p strong')).toHaveText('format', { useInnerText: true });
  // A word the note strikes out is not one it lost.
  const strike = panel.locator('.markdown del');
  await expect(strike).toHaveText('old');
  await expect(strike).not.toHaveClass(/diff/);
  assert.equal(await strike.evaluate(el => getComputedStyle(el).textDecorationLine), 'line-through');
  await compare.click();
  await expect(panel.locator('.markdown ins.diff').first()).toBeVisible();
  await button('Back to latest').click();
  await button('Accept').press('Enter'); // where Save draft was just clicked
  await panel.locator('.proposal-receipt').getByText('Accepted as r2').waitFor();
  assert.deepEqual((await getJSON('/v1/notes/probe%2Fa%2Fformat')).note.options, ['CSV\nJSON']);
});

test('a question waits for the task it belongs to', async ({ chat }) => {
  const { button, row, openDraft, draftCard, probe } = chat;
  await probe([{ kind: 'TASK', id: 'probe/b/child', text: 'Export' },
    { kind: 'QUESTION', id: 'probe/b/child/q', text: 'Format?', blocking: true }]);
  await expect(row('probe/b/child/q').getByLabel('Waits for child')).toHaveText('1');
  const questionCard = await openDraft('probe/b/child/q');
  await expect(questionCard.locator('.review-needs')).toContainText('Accept child first.');
  await expect(button('Save question for later')).toBeDisabled();
  await questionCard.getByRole('button', { name: 'child', exact: true }).click();
  await draftCard('probe/b/child').waitFor();
});

test('moves a subtree, and deletes one note after a preview', async ({ chat, fab }) => {
  const { page, otherWrites, visit, button, related, openDraft, pendingCount, getJSON, postJSON } = chat;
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
  const move = await openDraft('orders/export');
  await move.getByText('/orders/export/privacy → /reports/orders/privacy').waitFor();
  const deletion = await openDraft('orders/draft');
  await expect(button('Edit')).toHaveCount(0);
  await expect(button('Accept and delete')).toHaveCount(0);
  await button('Preview deletion').click();
  await deletion.getByText('orders/ship stops waiting on orders/draft').waitFor();
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/orders%2Fdraft?preview=1']);
  assert.equal((await page.request.get('/v1/notes/orders%2Fdraft')).status(), 200);
  await button('Accept and delete').click();
  await pendingCount(1);
  assert.equal((await page.request.get('/v1/notes/orders%2Fdraft')).status(), 404);
  await openDraft('orders/export');
  await button('Accept move').click();
  await pendingCount(0);
  assert.equal((await page.request.get('/v1/notes/reports%2Forders%2Fprivacy')).status(), 200);
  assert.deepEqual((await getJSON(ops + '/proposals')).map(p => p.state), ['accepted', 'accepted']);
  await related.getByRole('link', {name: 'TASK /reports/orders', includeHidden:true}).waitFor({ state: 'attached' });
  await expect(related.getByRole('link', {name: 'TASK /orders/draft', includeHidden:true})).toHaveCount(0);
});
