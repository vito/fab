// Answering the chief's proposed questions: what was asked, what was chosen,
// and what is known to have been sent.
import assert from 'node:assert/strict';
import { api, expect, questionDraft, test } from '../chat.mjs';

test('a clarification stays a message, through revision to a recorded answer', async ({ chat, fab, clock }) => {
  const { page, otherWrites, messagesSent, reload, button, panel, box, send, row, openDraft, openMention, draftCard, noteText, getJSON, postJSON, probe } = chat;
  const csvTask = { id: 'shore/csv', kind: 'TASK', labels: ['repo:sample/shore'], text: 'Export orders\nArchive choice open.' };
  const csvPath = await probe([csvTask,
    { ...questionDraft, id: 'shore/csv/refunds', text: 'Refunds?' },
    { ...questionDraft, id: 'shore/csv/archive', text: 'Archived rows?' }]);
  await button('Edit').click();
  const ownerText = csvTask.text + '\nNo email. Keep cents.';
  await noteText.fill(ownerText);
  await button('Save draft').click();
  await button('Edited once').waitFor();
  await button('Resume').click();
  await clock.settle(new URL(page.url()).pathname.split('/').pop());
  await page.locator('.chat-heading').getByText('idle').waitFor();
  const clarification = 'Include archived rows, but keep the old header.';
  await box.fill(clarification);
  await send.click();
  await button('Interrupt').click();
  await page.locator('.chat-heading').getByText('paused').waitFor();
  const [edited, refunds, archived] = await getJSON(csvPath);
  const revise = version => ({ turn: 2, version, note: { id: csvTask.id }, edits: [
    { oldText: 'Archive choice open.', newText: 'Include archived rows. Verify the old header.' }] });
  await postJSON(csvPath, revise(edited.version));
  await postJSON(csvPath + '/withdraw', { turn: 2, version: archived.version, note: { id: archived.note.id }, reason: 'Folded into the brief.' },
    { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' });
  await expect(row(archived.note.id)).toContainText('Withdrawn');
  // What the owner wrote is what he last saw, so only the rest is new.
  const current = draftCard(csvTask.id);
  await current.locator('.draft-changed').click();
  await expect(current.locator('ins.diff').first()).toContainText('Include archived rows');
  await expect(current.locator('.diff').filter({ hasText: 'No email' })).toHaveCount(0);
  // Once seen, it isn't news.
  await reload();
  await expect(current.locator('.draft-history')).toHaveText('Edited 2 times');
  await expect(current.locator('.draft-changed')).toHaveCount(0);
  await expect(current.locator('.markdown')).toHaveText(/Include archived rows[^]*No email/, { useInnerText: true });
  const refund = await openDraft(refunds.note.id);
  await expect(refund.locator('textarea')).toHaveCount(0);
  await refund.locator('.review-needs').getByRole('button', { name: 'csv', exact: true }).click();
  await button('Accept').click();
  await panel.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  const noteAt = async id => (await getJSON('/v1/notes/' + encodeURIComponent(id))).note;
  assert.equal((await noteAt(csvTask.id)).text, ownerText.replace('Archive choice open.', 'Include archived rows. Verify the old header.'));
  assert.equal((await page.request.get('/v1/notes/shore%2Fcsv%2Frefunds')).status(), 404);
  await box.fill('Do not replace');
  await button('Next').click();
  await refund.getByText('Save question for later').click();
  const recorded = panel.locator('[data-question="shore/csv/refunds"]');
  await recorded.getByText('Other', { exact: true }).click();
  await recorded.getByLabel('Answer', { exact: true }).fill('Refunds since April only.');
  await recorded.getByRole('button', { name: 'Answer', exact: true }).click();
  await recorded.getByText(/Ready to start/).waitFor();
  assert.equal((await noteAt(refunds.note.id)).kind, 'DECISION');
  assert.equal((await noteAt(refunds.note.id)).rev, 2);
  await expect(box).toHaveValue('Do not replace');
  assert.deepEqual(messagesSent.splice(0), [clarification]);
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/shore%2Fcsv%2Frefunds/answer']);
  await reload();
  await openMention(refunds.note.id);
  await refund.locator('.answer-quote').getByText('Refunds since April only.').waitFor();
  assert.equal(await refund.locator('.answered-question').count(), 0); // original wording already visible
});

test('Save answer records the question it showed, then answers it once', async ({ chat, fab }) => {
  const { otherWrites, messagesSent, button, panel, row, openDraft, draftCard, getJSON, postJSON, probe, holdRequest } = chat;
  const book = { id: 'book', kind: 'TASK', text: 'Publish the book' };
  await postJSON('/v1/notes', book);
  const drafts = await probe([
    { ...book, text: 'Publish the second edition' },
    { id: 'book/intro', kind: 'TASK', text: 'Write an introduction' },
    { ...questionDraft, id: 'book/intro/count', text: 'Include an introduction?' },
    { ...questionDraft, id: 'book/color', text: 'Include color?' },
    { id: 'book/paper', kind: 'DECISION', text: 'Use recycled paper' },
  ]);
  const intro = draftCard('book/intro/count');
  const color = draftCard('book/color');
  const field = color.getByLabel('Answer', { exact: true });
  await openDraft('book/intro/count');
  await expect(intro.locator('textarea')).toHaveCount(0);
  // A pending amendment of an existing TASK is not a prerequisite.
  await openDraft('book/color');
  await field.fill('Blue');
  await openDraft('book/paper');
  await button('Accept').click();
  await expect(row('book/paper')).toContainText('Accepted');
  await openDraft('book/intro');
  await button('Dismiss').click();
  await expect(row('book/intro')).toContainText('Dismissed');
  await openDraft('book/intro/count');
  await expect(intro.getByText('Save answer', { exact: true })).toBeDisabled();
  await openDraft('book/color');
  await expect(field).toHaveValue('Blue');
  const saveAnswer = color.getByText('Save answer', { exact: true });
  await expect(saveAnswer).toBeEnabled();
  const refusal = await holdRequest('**/proposals/accept');
  await saveAnswer.click();
  const refused = await refusal.held;
  await color.getByText('Saving question and answer…').waitFor();
  await expect(field).toBeDisabled();
  await openDraft('book/intro/count');
  await expect(panel.getByText('Saving question and answer…')).toHaveCount(0);
  await expect(intro.getByLabel('Answer', { exact: true })).toBeDisabled();
  await openDraft('book/color');
  await refused.fulfill({ status: 409, json: { error: 'Question changed' } });
  await color.getByText(/Question changed/).waitFor();
  assert.deepEqual(otherWrites, []);
  await expect(field).toHaveValue('Blue');
  // A click and context input in the same animation frame must compose.
  await color.evaluate(el => {
    el.querySelector('input[value="Include"]').click();
    const field = el.querySelector('textarea');
    field.value = 'Green instead';
    field.dispatchEvent(new Event('input', { bubbles: true }));
  });
  // The refreshed ledger can show acceptance before the POST returns.
  // It must not allow an independent answer or send the second request.
  const acceptance = await holdRequest('**/proposals/accept');
  await saveAnswer.click();
  const first = await acceptance.held;
  const savedQuestion = await first.fetch();
  await color.getByText(/Waiting for confirmation/).waitFor();
  await expect(color.locator('textarea')).toHaveCount(0);
  assert.deepEqual(otherWrites, []);
  const delivery = await holdRequest('**/notes/*/answer');
  await first.fulfill({ response: savedQuestion });
  const route = await delivery.held;
  const payload = route.request().postDataJSON();
  assert.equal(payload.answer, 'Include\n\nGreen instead');
  const stored = (await getJSON('/v1/notes/book%2Fcolor')).note;
  assert.deepEqual(payload.expected, { rev: 1, createdAt: stored.createdAt });
  await route.fulfill({ status: 409, json: { error: 'Refresh this question' } });
  await color.getByText(/Refresh this question/).waitFor();
  await expect(field).toHaveValue('Green instead');
  await expect(saveAnswer).toHaveCount(0);
  await color.getByRole('button', { name: 'Answer', exact: true }).click();
  await color.locator('[data-answered="book/color"]').waitFor();
  await expect(color).toHaveText(/Green instead/, { useInnerText: true });
  assert.deepEqual((await getJSON(drafts)).map(p => p.state), ['pending', 'dismissed', 'pending', 'accepted', 'accepted']);
  assert.deepEqual(messagesSent, []);
  assert.deepEqual(otherWrites.splice(0), Array(2).fill(fab + '/v1/notes/book%2Fcolor/answer'));
});

test('an answer never lands under a parent the owner did not see', async ({ chat, fab }) => {
  const { otherWrites, messagesSent, draftCard, getJSON, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'book', kind: 'TASK', text: 'Publish the book' });
  await probe([{ ...questionDraft, id: 'book/intro/count', text: 'Include an introduction?' }]);
  const intro = draftCard('book/intro/count');
  // A nearer recorded parent can appear without changing the proposal
  // version. Reject the stale click and require a new choice.
  const saveIntro = intro.getByText('Save answer', { exact: true });
  await intro.getByLabel('Answer', { exact: true }).fill('Keep it under three pages');
  const staleParent = await holdRequest('**/proposals/accept');
  await saveIntro.click();
  const old = await staleParent.held;
  assert.equal(old.request().postDataJSON().parentTask, 'book');
  await postJSON('/v1/notes', { id: 'book/intro', kind: 'TASK', text: 'New task' });
  const stale = await old.fetch();
  assert.equal(stale.status(), 409);
  await old.fulfill({ response: stale });
  await intro.locator('.need-warn').getByText('Keep it under three pages').waitFor();
  await expect(saveIntro).toBeDisabled();
  await expect(intro.getByLabel('Answer', { exact: true })).toHaveValue('');
  assert.deepEqual(otherWrites, []);
  await intro.getByRole('radio', { name: 'Include' }).check();
  await saveIntro.click();
  await intro.locator('[data-answered="book/intro/count"]').waitFor();
  const result = await getJSON('/v1/notes/book%2Fintro%2Fcount');
  assert.deepEqual(result.history.map(n => n.kind).sort(), ['DECISION', 'QUESTION']);
  assert.equal(result.note.text, 'Include');
  assert.deepEqual(messagesSent, []);
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/book%2Fintro%2Fcount/answer']);
});

test('a mentioned question is answered in the reader', async ({ chat, fab, clock }) => {
  const { page, otherWrites, messagesSent, visit, history, panel, reader, getJSON, postJSON } = chat;
  // A mention is a link, not a request for an answer. The cards the
  // chief presents on purpose are in question-cards.spec.mjs.
  const q = { ...questionDraft, id: 'print/binding', text: 'Hard covers?' };
  await postJSON('/v1/notes', { id: 'print', kind: 'TASK', text: 'Print copies' });
  await postJSON('/v1/notes', q);
  const { conversation } = await postJSON(api, { text: 'Discuss /print/binding' });
  await visit('/conversations/' + conversation.id);
  const mention = history.locator('.mine .inline-note').filter({ hasText: 'print/binding' });
  await mention.waitFor();
  await clock.settle(conversation.id);
  await page.locator('.chat-heading').getByText('idle').waitFor();
  await postJSON('/v1/notes', { ...q, text: 'Hard covers for all copies?' });
  await expect(history.locator('[data-question], .chat-document')).toHaveCount(0);
  await expect(panel).toHaveCount(0);
  assert.equal((await getJSON('/v1/notes/print%2Fbinding')).note.kind, 'QUESTION');
  assert.deepEqual(otherWrites, []);
  await mention.click();
  await reader.getByText('Hard covers for all copies?').waitFor();
  await reader.getByRole('radio', { name: 'Include' }).check();
  await reader.getByText('Send answer').click();
  await reader.locator('[data-answered]').getByText(/Ready to start/).waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({ state: 'hidden' });
  assert.equal(new URL(page.url()).pathname, '/conversations/' + conversation.id);
  await expect(history.locator('[data-question]')).toHaveCount(0);
  assert.deepEqual(messagesSent, []);
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/print%2Fbinding/answer']);
});

test('a question made blocking says so where it is read', async ({ chat, fab }) => {
  const { page, otherWrites, reload, openDraft, openMention, getJSON, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'edition', kind: 'TASK', text: 'Prepare the print edition' });
  const wording = question('format', 'Include formatting?\n\n' + 'Example paragraph.\n\n'.repeat(30));
  const drafts = await probe([wording, question('cover', 'Print cover?')]);
  const [initial] = await getJSON(drafts);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.locator('#review-bar').click();
  const format = await openDraft(wording.id);
  const later = format.getByRole('button', { name: 'Save question for later' });
  await format.getByText('Nonblocking').waitFor();
  await postJSON(drafts, { turn: 1, version: initial.version, note: { ...wording, blocking: true } });
  await format.locator('.draft-changed').getByText('Updated just now: 1 change').waitFor();
  await expect(format.locator('.draft-fields')).toHaveText(/Blocking\s*No\s*Yes/, { useInnerText: true });
  await format.getByText('Blocks this task until answered').waitFor();
  await expect(format).toHaveAttribute('data-fresh', 'false');
  await later.click();
  await answer(format).waitFor();
  await postJSON('/v1/notes', { ...wording, text: 'Exclude formatting?' });
  await format.getByText('Exclude formatting?').waitFor();
  await format.getByRole('radio', { name: /Yes/ }).check();
  await answer(format).click();
  await format.locator('[data-answered]').waitFor();
  await reload();
  await openMention(wording.id);
  await format.locator('.answered-question').getByText('Exclude formatting?').waitFor();
  await expect(format.locator('.answer-quote')).toHaveText('Yes', { useInnerText: true });
  await postJSON('/v1/notes', { id: wording.id, kind: 'DECISION', text: 'Later policy change', by: 'USER' });
  await reload();
  await openMention(wording.id);
  await format.getByText(/Decision updated since/).waitFor();
  await expect(format).toHaveText(/Include formatting\?[^]*Exclude formatting\?[^]*Answered · r3[^]*Yes/, { useInnerText: true });
  await expect(format).not.toHaveText(/Later policy change/, { useInnerText: true });
  await page.setViewportSize({ width: 1280, height: 840 });
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Fformat/answer']);
});

test('a choice survives a lost acceptance, unsent', async ({ chat, fab }) => {
  const { page, otherWrites, openDraft, openMention, reader, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'edition', kind: 'TASK', text: 'Prepare the print edition' });
  await probe([question('cover', 'Print cover?'), question('index', 'Print index?')]);
  for (const id of ['cover', 'index']) {
    const card = await openDraft('edition/' + id);
    const context = 'Omit ' + id + ' this time.';
    await card.getByRole('radio', { name: 'No', exact: true }).check();
    await card.getByLabel('Answer', { exact: true }).fill(context);
    const held = await holdRequest('**/proposals/accept');
    await card.getByText('Save answer', { exact: true }).click();
    const route = await held.held;
    const response = await route.fetch();
    assert.equal(response.status(), 200);
    if (id === 'cover') {
      await route.abort('failed');
      await card.getByText(/Acceptance wasn’t confirmed/).waitFor();
    } else {
      await page.getByRole('link', { name: 'Notes', exact: true }).click();
      await page.waitForURL('**/notes');
      await route.fulfill({ response });
      await page.goBack();
      await openMention('edition/index');
      await card.getByText(/You left during acceptance/).waitFor();
    }
    await card.locator('.need-warn').getByText(new RegExp(context)).waitFor();
    await expect(card.locator('.need-warn')).toHaveText(/No/, { useInnerText: true });
    await answer(card).waitFor();
    await expect(answer(card)).toBeDisabled();
    await expect(card.locator('input:checked')).toHaveCount(0);
    await card.getByRole('link', { name: 'Open note →' }).click();
    await reader.getByText('Send answer').waitFor();
    await expect(reader.getByText('Send answer')).toBeDisabled();
    await page.keyboard.press('Escape');
    await reader.waitFor({ state: 'hidden' });
    assert.deepEqual(otherWrites, []);
  }
  const index = await openMention('edition/index');
  await index.getByRole('radio', { name: 'No', exact: true }).check();
  await index.getByLabel('Answer', { exact: true }).fill('Omit index this time.');
  await answer(index).click();
  await index.locator('[data-answered]').waitFor();
  await expect(index.locator('.need-warn')).toHaveCount(0);
  await expect(index.locator('.answer-quote')).toHaveText(/No[^]*Omit index this time/, { useInnerText: true });
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Findex/answer']);
});

test('a conflicting revision is shown before another answer', async ({ chat, fab }) => {
  const { page, otherWrites, messagesSent, draftCard, getJSON, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'edition', kind: 'TASK', text: 'Prepare the print edition' });
  const drafts = await probe([question('price', 'Show price?')]);
  // Deliver the revision event before the initial acceptance reaches Elm.
  // No SSE notification is available after the ensuing answer conflict.
  const price = draftCard('edition/price');
  await price.getByRole('radio', { name: 'No', exact: true }).check();
  await price.getByLabel('Answer', { exact: true }).fill('Ask before printing prices');
  // A coincident detail poll must not independently discover r2.
  const detailPath = drafts.replace(/\/proposals$/, '');
  const beforeSave = await getJSON(detailPath);
  let beforeRevision = true;
  const holdDetail = route => beforeRevision ? route.fulfill({ json: beforeSave }) : route.continue();
  await page.route('**' + detailPath + '*', holdDetail);
  const gate = await holdRequest('**/proposals/accept');
  await price.getByText('Save answer', { exact: true }).click();
  const accept = await gate.held;
  const saved = await accept.fetch();
  await page.evaluate(() => {
    const observe = e => {
      if (JSON.parse(e.data).data.text !== 'Hide price?') return;
      window.feed.removeEventListener('note.recorded', observe);
      window.revisionDelivered = true;
    };
    window.feed.addEventListener('note.recorded', observe);
  });
  await postJSON('/v1/notes', question('price', 'Hide price?'));
  await page.waitForFunction(() => window.revisionDelivered);
  beforeRevision = false;
  const [conflict] = await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/answer')),
    accept.fulfill({ response: saved }),
  ]);
  assert.equal(conflict.status(), 409);
  await price.getByText('Hide price?').waitFor();
  await price.locator('.need-warn').getByText(/Ask before printing prices/).waitFor();
  await expect(answer(price)).toBeDisabled();
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Fprice/answer']);
  assert.deepEqual(messagesSent, []);
});

test('an answer still sending when the page changes is not sent again', async ({ chat, fab }) => {
  const { page, otherWrites, openMention, draftCard, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'edition', kind: 'TASK', text: 'Prepare the print edition' });
  await probe([question('tax', 'Show tax?')]);
  // Distinguish leaving during acceptance from leaving after dispatch.
  const tax = draftCard('edition/tax');
  await tax.getByRole('radio', { name: 'No', exact: true }).check();
  await tax.getByLabel('Answer', { exact: true }).fill('Omit taxes too.');
  const posting = await holdRequest('**/notes/*/answer');
  await tax.getByText('Save answer', { exact: true }).click();
  const submitted = await posting.held;
  await page.getByRole('link', { name: 'Notes', exact: true }).click();
  await page.waitForURL('**/notes');
  await submitted.fulfill({ status: 409, json: { error: 'Conflict' } });
  await page.goBack();
  await openMention('edition/tax');
  await tax.getByText(/You left while this answer was sending/).waitFor();
  await expect(tax).toHaveText(/No[^]*Omit taxes too/, { useInnerText: true });
  await expect(answer(tax)).toBeDisabled();
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Ftax/answer']);
});

test('an unselected answer stays unselected everywhere', async ({ chat }) => {
  const { page, otherWrites, draftCard, reader, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
  await probe([proof('a', 'Include A?')]);
  const a = draftCard('proof/a');
  await record(a);
  await field(a).fill('No, skip A entirely.');
  await expect(answer(a)).toBeDisabled();
  await a.getByRole('link', { name: 'Open note →' }).click();
  await reader.getByText('Open scope').click();
  const inScope = page.locator('.need[data-note="proof/a"]');
  await expect(field(inScope)).toHaveValue('No, skip A entirely.');
  await expect(inScope.getByText('Send answer')).toBeDisabled();
  await expect(inScope.locator('input:checked')).toHaveCount(0);
  await page.goBack();
  await reader.getByText('Send answer').waitFor();
  await expect(reader.getByText('Send answer')).toBeDisabled();
  await page.keyboard.press('Escape');
  await reader.waitFor({ state: 'hidden' });
  assert.deepEqual(otherWrites, []);
});

test('switching conversations parks a submitted choice', async ({ chat, fab }) => {
  const { page, otherWrites, link, history, openMention, draftCard, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
  const sibling = await postJSON(api, { text: 'Another proof' });
  await postJSON(`${api}/${sibling.conversation.id}/pause`, {});
  await probe([proof('legacy', 'Change behavior?')]);
  const switchThread = async () => {
    await link(sibling.conversation.id).click();
    await history.getByText('Another proof', { exact: true }).waitFor();
  };
  const legacy = draftCard('proof/legacy');
  await record(legacy);
  await no(legacy).check();
  await field(legacy).fill('Keep legacy behavior');
  const pending = await holdRequest('**/notes/*/answer');
  await answer(legacy).click();
  const submitted = await pending.held;
  assert.equal(submitted.request().postDataJSON().answer, 'No\n\nKeep legacy behavior');
  await switchThread();
  await submitted.fulfill({ status: 409, json: { error: 'Conflict' } });
  await expect(page.locator('.chats')).not.toHaveText(/Keep legacy behavior/, { useInnerText: true });
  await page.goBack();
  await openMention('proof/legacy');
  await answer(legacy).waitFor();
  await expect(legacy).toHaveText(/You left while this answer was sending[^]*No[^]*Keep legacy behavior/, { useInnerText: true });
  await expect(answer(legacy)).toBeDisabled();
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/proof%2Flegacy/answer']);
});

test('an answer in the reader retires only the matching recovery', async ({ chat, fab }) => {
  const { page, otherWrites, link, history, openMention, reader, postJSON, probe, holdRequest } = chat;
  await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
  const sibling = await postJSON(api, { text: 'Another proof' });
  await postJSON(`${api}/${sibling.conversation.id}/pause`, {});
  await probe([proof('b', 'Include B?'), proof('c', 'Include C?')]);
  const switchThread = async () => {
    await link(sibling.conversation.id).click();
    await history.getByText('Another proof', { exact: true }).waitFor();
  };
  for (const id of ['b', 'c']) {
    const el = await openMention('proof/' + id);
    await no(el).check();
    await field(el).fill(id === 'b' ? 'B exception' : 'Different unsent text');
    const pendingAccept = await holdRequest('**/proposals/accept');
    await el.getByText('Save answer', { exact: true }).click();
    const accept = await pendingAccept.held;
    assert.equal((await accept.fetch()).status(), 200);
    await accept.abort('failed');
    await answer(el).waitFor();
    await el.getByText(/Your answer was not sent/).waitFor();
    await expect(el.locator('[data-answered]')).toHaveCount(0);
    assert.deepEqual(otherWrites, []);
    await el.getByRole('link', { name: 'Open note →' }).click();
    await no(reader).check();
    await field(reader).fill('B exception');
    await reader.getByText('Send answer').click();
    await reader.locator('[data-answered]').waitFor();
    await page.keyboard.press('Escape');
    await el.locator('[data-answered]').waitFor();
    const checkRecovery = async () => {
      await expect(el.locator('.answer-quote')).toHaveText(/No[^]*B exception/, { useInnerText: true });
      if (id === 'b') await expect(el.locator('.need-warn')).toHaveCount(0);
      else await expect(el.locator('.need-warn')).toHaveText(/Different unsent text/, { useInnerText: true });
      await expect(el).not.toHaveText(/answering again|retry/i, { useInnerText: true });
    };
    await checkRecovery();
    await switchThread();
    await page.goBack();
    await openMention('proof/' + id);
    await el.getByText('Answered · r2').waitFor();
    await checkRecovery();
    assert.deepEqual(otherWrites.splice(0), [`${fab}/v1/notes/proof%2F${id}/answer`]);
  }
});

test('an answer keeps the image it was given for', async ({ chat, fab }) => {
  const { page, otherWrites, messagesSent, visit, reload, openMention, draftCard, postJSON } = chat;
  const background = color => page.evaluate(color => {
    const canvas = document.createElement('canvas');
    const ctx = canvas.getContext('2d');
    ctx.fillStyle = color;
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    return { type: 'image/png', data: canvas.toDataURL().split(',')[1], caption: color + ' version' };
  }, color);
  await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
  const thread = await postJSON(api, { text: 'Review the design', uploads: [await background('red')] });
  const path = `${api}/${thread.conversation.id}`;
  await postJSON(path + '/pause', {});
  const image = proof('image', 'Use the background shown here?');
  await postJSON(path + '/proposals', { turn: 1, note: { ...image, images: thread.messages[0].images } });
  await visit(`/conversations/${thread.conversation.id}`);
  const design = draftCard('proof/image');
  await record(design);
  await postJSON('/v1/notes', { ...image, uploads: [await background('blue')] });
  const blue = design.locator('.recorded-question img[alt="blue version"]');
  await blue.waitFor();
  const src = await blue.getAttribute('src');
  await design.getByRole('radio', { name: /Yes/ }).check();
  await answer(design).click();
  await design.locator('[data-answered]').waitFor();
  await reload();
  await openMention('proof/image');
  const quote = design.locator('.answered-question');
  await quote.getByText(image.text).waitFor();
  await expect(quote).toHaveText(/blue version/, { useInnerText: true });
  await expect(quote.locator('img')).toHaveAttribute('src', src);
  await expect(design.locator('img[alt="red version"]')).toHaveCount(1);
  await expect(design.locator('.answer-quote')).toHaveText('Yes', { useInnerText: true });
  await postJSON('/v1/notes', { id: image.id, kind: 'DECISION', by: 'USER', text: 'Later design', uploads: [await background('green')] });
  await reload();
  await openMention('proof/image');
  await design.getByText(/Decision updated since/).waitFor();
  await expect(quote.locator('img')).toHaveAttribute('src', src);
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/proof%2Fimage/answer']);
  assert.deepEqual(messagesSent, []);
});

test('a fresh question keeps its recommended default', async ({ chat }) => {
  const { page, otherWrites, visit, postJSON } = chat;
  await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
  await postJSON('/v1/notes', proof('fresh', 'Include endnotes?'));
  await visit('/notes?scope=proof%2Ffresh');
  const freshCard = page.locator('.need[data-note="proof/fresh"]');
  const recommended = freshCard.getByRole('radio', { name: /Yes/ });
  await expect(recommended).toBeChecked();
  await field(freshCard).fill('At the very end');
  await expect(recommended).toBeChecked();
  await expect(freshCard.getByText('Send answer')).toBeEnabled();
  assert.deepEqual(otherWrites, []);
});

const yesNo = { kind: 'QUESTION', options: ['Yes', 'No'], recommended: 'Yes' };
const question = (id, text) => ({ ...yesNo, id: 'edition/' + id, text, blocking: false });
const proof = (id, text) => ({ ...yesNo, id: 'proof/' + id, text });
const field = card => card.getByLabel('Answer', { exact: true });
const no = card => card.getByRole('radio', { name: 'No', exact: true });
const answer = card => card.getByRole('button', { name: 'Answer', exact: true });
// Records a proposed question without answering it.
const record = async el => {
  await el.getByText('Save question for later').click();
  await answer(el).waitFor();
};
