// Accept and start: never a version the owner didn't see, never twice, and
// never in place of a write whose reply was lost.
import assert from 'node:assert/strict';
import { expect, startDraft, test } from '../chat.mjs';

test('an unseen revision stops Accept and start', async ({ chat, fab }) => {
  const { page, otherWrites, panel, acceptStart, getJSON, postJSON, probe } = chat;
  const versionURL = await probe([startDraft]);
  const details = 'Match these log lines:\n\n[INFO]: completed\n[WARN]: skipped';
  await page.route('**/proposals/accept', async route => {
    await postJSON(versionURL + '/edit', { version: route.request().postDataJSON().version,
      note: { ...startDraft, text: startDraft.text + '\n\n' + details } });
    await route.continue();
  }, { times: 1 });
  await acceptStart.click();
  await panel.getByText(/proposal changed/).waitFor();
  await panel.locator('.draft-changed').getByText(/^(Updated|Rewritten) /).waitFor();
  assert.deepEqual(otherWrites, []);
  assert.equal((await page.request.get('/v1/workstreams/orders%2Fsummary')).status(), 404);
  // Markdown can silently consume log lines as reference definitions.
  // Inspect the exact launch instructions without entering Edit.
  await panel.getByText('Details', { exact: true }).click();
  await expect(panel.locator('.proposal-source .prose')).not.toBeVisible();
  await panel.getByText('Source', { exact: true }).click();
  await expect(panel.locator('.proposal-source .prose')).toHaveText(startDraft.text + '\n\n' + details, { useInnerText: true });
  await expect(panel.locator('.draft')).toHaveAttribute('data-fresh', 'false');
  await acceptStart.click();
  await panel.getByText('Workstream started →').waitFor();
  const summaryWS = (await getJSON('/v1/workstreams/orders%2Fsummary')).workstream;
  assert.deepEqual([summaryWS.id, summaryWS.title, summaryWS.brief, summaryWS.repo, summaryWS.base],
    [startDraft.id, startDraft.text, details, 'sample/atlas', 'main']);
  const startsURL = `${fab}/v1/workstreams`;
  assert.deepEqual(otherWrites.splice(0), [startsURL]);
});

test('readiness changes in place while it is reviewed', async ({ chat }) => {
  const { page, otherWrites, button, panel, openDraft, noteText, acceptStart, postJSON, probe } = chat;
  const prerequisite = { id: 'orders/before', kind: 'TASK', text: 'Before grouping' };
  await postJSON('/v1/notes', prerequisite);
  const blockedURL = await probe([{ ...startDraft, id: 'orders/after', blockedBy: [prerequisite.id] },
    { ...startDraft, id: 'orders/unknown', labels: [] }, { ...startDraft, id: 'orders/choice', labels: ['repo:a/b', 'repo:c/d'] }]);
  for (const id of ['orders/unknown', 'orders/choice']) {
    await openDraft(id);
    await expect(button('Accept')).toBeEnabled();
    await expect(acceptStart).toHaveCount(0);
  }
  await openDraft('orders/after');
  await panel.getByText('Blocked by dependencies').waitFor();
  await expect(button('Accept')).toBeEnabled();
  await expect(acceptStart).toBeDisabled();
  // Leave the pointer on Edit while the live readiness projection changes.
  const editFirst = button('Edit');
  await editFirst.hover();
  const editPos = await editFirst.boundingBox();
  const polls = [];
  const observePoll = req => { if (req.url().includes(blockedURL.replace('/proposals', ''))) polls.push(req.url()); };
  page.on('request', observePoll);
  await postJSON('/v1/notes', { ...prerequisite, status: 'DONE', evidence: ['done'] });
  await panel.getByText('Ready on main').waitFor();
  page.off('request', observePoll);
  assert(polls.length && polls.every(url => url.includes('/proposals?readiness=')), polls.join(', '));
  await expect(acceptStart).toBeEnabled();
  assert.deepEqual(await editFirst.boundingBox(), editPos);
  await page.mouse.down();
  await page.mouse.up();
  await noteText.waitFor();
  assert.deepEqual(otherWrites, []);
});

test('a failed start retries only the start', async ({ chat, fab }) => {
  const { page, otherWrites, button, panel, row, acceptStart, getJSON, probe } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  const retryURL = await probe([{ ...startDraft, id: 'orders/group' }]);
  await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Try again shortly' } }), { times: 1 });
  await acceptStart.click();
  await panel.getByText('Start failed: Try again shortly').waitFor();
  await panel.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  const [acceptedDraft] = await getJSON(retryURL);
  assert.equal(acceptedDraft.state, 'accepted');
  await expect(row('orders/group')).toContainText('Check start');
  await panel.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  // It stays in the panel until it is finished.
  await panel.getByText('Start failed: Try again shortly').waitFor();
  await button('Retry Start').click();
  await panel.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
  assert.deepEqual(await getJSON(retryURL), [acceptedDraft]);
});

test('a lost acceptance waits for an explicit start', async ({ chat, fab }) => {
  const { page, otherWrites, button, panel, acceptStart, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  const lostPath = (await probe([{ ...startDraft, id: 'orders/receipt' }])).replace('/proposals', '');
  const reconcile = await holdRequest('**' + lostPath + '*');
  await page.route('**/proposals/accept', async route => {
    assert.equal((await route.fetch()).status(), 200);
    await route.abort();
  }, { times: 1 });
  await acceptStart.click();
  await panel.getByText(/Acceptance unconfirmed/).waitFor();
  for (const name of ['Edit', 'Accept', 'Accept and start', 'Dismiss']) await expect(button(name)).toBeDisabled();
  await (await reconcile.held).fulfill({ status: 503, json: { error: 'Refresh unavailable' } });
  await page.getByText(/Showing last update.*Refresh unavailable/).waitFor();
  await expect(acceptStart).toBeDisabled();
  await button('Refresh status').click();
  await panel.getByText(/Acceptance confirmed after a lost reply/).waitFor();
  assert.deepEqual(otherWrites, []);
  // Let the explicit Start fail after navigating away from its thread.
  const heldStart = await holdRequest('**/v1/workstreams');
  await button('Retry Start').click();
  const pendingStart = await heldStart.held;
  await page.getByRole('link', { name: 'Notes', exact: true }).click();
  await page.waitForURL('**/notes');
  await pendingStart.fulfill({ status: 503, json: { error: 'Late start failure' } });
  await page.goBack();
  await panel.getByText('Start failed: Late start failure').waitFor();
  await button('Retry Start').click();
  await panel.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
});

test('a late acceptance keeps the rewrite typed meanwhile', async ({ chat, fab }) => {
  const { page, otherWrites, button, panel, row, noteText: rewriteField, pendingCount, acceptStart, postJSON, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  // A pending read can overtake a lost write. A rewrite begun in that
  // interval must survive the late receipt and following its links.
  const lateURL = await probe([{ ...startDraft, id: 'orders/late' }]);
  const delayedAccept = await holdRequest('**/proposals/accept');
  await acceptStart.click();
  const attempt = await delayedAccept.held;
  const body = attempt.request().postDataJSON();
  await attempt.abort();
  await panel.getByText(/Still pending/).waitFor();
  await button('Edit').click();
  const rewrite = 'Unsaved rewrite\n\nExclude closed orders.';
  await rewriteField.fill(rewrite);
  await postJSON(lateURL + '/accept', body);
  await panel.getByText(/Acceptance confirmed after a lost reply/).waitFor();
  await pendingCount(0);
  await expect(row('orders/late')).toContainText('Unsaved edits');
  const followReceipt = async link => {
    const originalURL = page.url();
    const destination = new URL(await link.getAttribute('href'), originalURL).href;
    const opened = page.context().waitForEvent('page', { timeout: 5000 });
    await link.click();
    const tab = await opened;
    await tab.waitForURL(destination, { waitUntil: 'domcontentloaded' });
    assert(await tab.evaluate(() => window.opener === null));
    await tab.close();
    assert.equal(page.url(), originalURL);
    await expect(rewriteField).toHaveValue(rewrite);
  };
  await followReceipt(panel.getByText('Check readiness →'));
  await panel.getByRole('link', { name: 'Open note →' }).click();
  await page.locator('dialog.reader .history').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  await expect(rewriteField).toHaveValue(rewrite);
  assert.deepEqual(otherWrites, []);
  await button('Retry Start').click();
  await followReceipt(panel.getByText('Workstream started →'));
  assert.deepEqual(otherWrites.splice(0), [startsURL]);
});

test('accepting a blocking question holds its parent back', async ({ chat }) => {
  const { page, button, panel, row, openDraft, acceptStart, getJSON, postJSON, probe, holdRequest } = chat;
  const parentTask = { ...startDraft, id: 'orders/parent' };
  await postJSON('/v1/notes', parentTask);
  await probe([{ ...parentTask, text: 'Updated summary' },
    { id: 'orders/parent/date', kind: 'QUESTION', text: 'Which date?', blocking: true }]);
  await panel.getByText('Ready on main').waitFor();
  await openDraft('orders/parent/date');
  // A projection from before the write must not re-enable the parent.
  const olderPoll = await holdRequest('**/proposals?readiness=*');
  const pollRoute = await olderPoll.held;
  const oldProjection = await getJSON(pollRoute.request().url().split('?')[0] + '?readiness');
  const projections = [];
  const countProjection = req => {
    if (req.url().endsWith('/proposals?readiness=')) projections.push(req.url());
  };
  page.on('request', countProjection);
  await button('Save question for later').click();
  await expect(row('orders/parent/date')).toContainText('Unanswered');
  await openDraft('orders/parent');
  await expect(acceptStart).toBeDisabled();
  await panel.getByText('Blocked by dependencies').waitFor();
  await pollRoute.fulfill({ json: oldProjection });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(acceptStart).toBeDisabled();
  page.off('request', countProjection);
  assert.equal(projections.length, 1);
});

test('an old conflict cannot cancel a newer start', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, row, openDraft, noteText, pendingCount, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  // Back starts a fresh review. A conflict from the previous visit must
  // not cancel a newer acceptance of the very same version.
  await probe([{ ...startDraft, id: 'orders/old' }, { ...startDraft, id: 'orders/later' },
    { ...startDraft, id: 'orders/race' }]);
  await button('Edit').click();
  await noteText.waitFor();
  await button('Discard edits').click();
  await button('Dismiss').click();
  await expect(row('orders/old')).toContainText('Dismissed');
  const raceCard = await openDraft('orders/race');
  const plain = await holdRequest('**/proposals/accept');
  await raceCard.getByText('Accept', { exact: true }).click();
  const oldAccept = await plain.held;
  await page.getByRole('link', { name: 'Notes', exact: true }).click();
  await page.waitForURL('**/notes');
  await page.goBack();
  await pendingCount(2);
  await openDraft('orders/race');
  const newer = await holdRequest('**/proposals/accept');
  await raceCard.getByText('Accept and start').click();
  const newAccept = await newer.held;
  const committedAccept = await newAccept.fetch();
  assert.equal(committedAccept.status(), 200);
  const conflict = await oldAccept.fetch();
  assert.equal(conflict.status(), 409);
  await oldAccept.fulfill({ response: conflict });
  await expect(row('orders/race')).toContainText('Accepted');
  await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Busy' } }), { times: 1 });
  await newAccept.fulfill({ response: committedAccept });
  await raceCard.getByText('Start failed: Busy').waitFor();
  await raceCard.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  await expect(history.locator('.chat-ref')).toHaveCount(3); // including the dismissal
  await openDraft('orders/later');
  await expect(button('Accept')).toBeEnabled();
  await expect(row('orders/race')).toContainText('Check start');
  await openDraft('orders/race');
  await button('Retry Start').click();
  await raceCard.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
});

test('a draft moved under the click neither accepts nor starts', async ({ chat }) => {
  const { page, otherWrites, reload, button, row, openDraft, draftCard, pendingCount, acceptStart, getJSON, probe } = chat;
  const oldPath = 'atlas/factory/flexible-lifecycle';
  const newPath = 'atlas/gate/review-existing-pr';
  const moving = await probe([
    { ...startDraft, id: oldPath, text: 'Review an existing PR' },
    { id: oldPath + '/mode', kind: 'QUESTION', text: 'Which review mode?' },
    { id: oldPath + '/run', kind: 'RESULT', text: 'First comparison' },
  ]);
  const relocate = async (slot, to, reason) => {
    const { note, moveVersion } = (await getJSON(moving))[slot];
    const res = await page.request.post(moving + '/move', {
      headers: { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' },
      data: { turn: 1, note: { id: note.id }, version: moveVersion, to, reason },
    });
    assert(res.ok(), await res.text());
  };
  // Rename between the click and the write. The old review must neither
  // accept at the new path nor send the second half of Accept and start.
  await page.route('**/proposals/accept', async route => {
    assert.equal(route.request().postDataJSON().note.id, oldPath);
    await relocate(0, newPath, 'Review belongs under gate.');
    await route.continue();
  }, { times: 1 });
  const staleAccept = page.waitForResponse(r => r.url().endsWith('/proposals/accept'));
  await acceptStart.click();
  assert.equal((await staleAccept).status(), 409);
  const movedCard = draftCard(newPath);
  await expect(movedCard.locator('.draft-fields')).toContainText('/' + newPath);
  await movedCard.getByText(`Draft moved from /${oldPath}: Review belongs under gate.`).waitFor();
  await relocate(1, newPath + '/depth', 'Clarify the choice.');
  await reload();
  await pendingCount(3);
  for (const id of ['depth', 'run']) await expect(row(newPath + '/' + id).getByLabel('Waits for review-existing-pr')).toBeVisible();
  const child = await openDraft(newPath + '/depth');
  await child.getByText(`Draft moved from /${newPath}/mode: Clarify the choice.`).waitFor();
  await expect(child.getByText('Save question for later', { exact: true })).toBeDisabled();
  await expect(child.locator('.review-needs')).toContainText('Accept review-existing-pr first.');
  assert.deepEqual(otherWrites, []);
  for (const id of [oldPath, newPath]) assert.equal((await page.request.get('/v1/notes/' + encodeURIComponent(id))).status(), 404);
  await openDraft(newPath);
  await button('Accept').click();
  await expect(row(newPath)).toContainText('Accepted');
  await openDraft(newPath + '/depth');
  await button('Save question for later').click();
  await child.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  assert.deepEqual(otherWrites, []);
});
