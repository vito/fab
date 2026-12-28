// Accept and start: never a version the owner didn't see, never twice, and
// never in place of a write whose reply was lost.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { startDraft, test } from '../chat.mjs';

test('an unseen revision stops Accept and start', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, acceptStart, getJSON, postJSON, probe } = chat;
  const versionURL = await probe([startDraft]);
  const details = 'Match these log lines:\n\n[INFO]: completed\n[WARN]: skipped';
  await page.route('**/proposals/accept', async route => {
    await postJSON(versionURL + '/edit', { version: route.request().postDataJSON().version,
      note: { ...startDraft, text: startDraft.text + '\n\n' + details } });
    await route.continue();
  }, { times: 1 });
  await acceptStart.click();
  await history.getByText(/proposal changed/).waitFor();
  await button('Review update ↑').click();
  assert.deepEqual(otherWrites, []);
  assert.equal((await page.request.get('/v1/workstreams/orders%2Fsummary')).status(), 404);
  // Markdown can silently consume log lines as reference definitions.
  // Inspect the exact launch instructions without entering Edit.
  await history.getByText('Details', { exact: true }).click();
  await expect(history.locator('.proposal-source .prose')).not.toBeVisible();
  await history.getByText('Source', { exact: true }).click();
  await expect(history.locator('.proposal-source .prose')).toHaveText(startDraft.text + '\n\n' + details, { useInnerText: true });
  await acceptStart.click();
  await history.getByText('Workstream started →').waitFor();
  const summaryWS = (await getJSON('/v1/workstreams/orders%2Fsummary')).workstream;
  assert.deepEqual([summaryWS.id, summaryWS.title, summaryWS.brief, summaryWS.repo, summaryWS.base],
    [startDraft.id, startDraft.text, details, 'sample/atlas', 'main']);
  const startsURL = `${fab}/v1/workstreams`;
  assert.deepEqual(otherWrites.splice(0), [startsURL]);
});

test('readiness changes in place while it is reviewed', async ({ chat }) => {
  const { page, otherWrites, button, history, acceptStart, postJSON, probe } = chat;
  const prerequisite = { id: 'orders/before', kind: 'TASK', text: 'Before grouping' };
  await postJSON('/v1/notes', prerequisite);
  const blockedURL = await probe([{ ...startDraft, id: 'orders/after', blockedBy: [prerequisite.id] },
    { ...startDraft, id: 'orders/unknown', labels: [] }, { ...startDraft, id: 'orders/choice', labels: ['repo:a/b', 'repo:c/d'] }]);
  await history.getByText('Blocked by dependencies').waitFor();
  await expect(button('Accept')).toHaveCount(3);
  await expect(acceptStart).toHaveCount(1);
  await expect(acceptStart).toBeDisabled();
  // Leave the pointer on Edit while the live readiness projection changes.
  const editFirst = history.locator('[data-draft="orders/after"]').getByText('Edit', { exact: true });
  await editFirst.hover();
  const editPos = await editFirst.boundingBox();
  const polls = [];
  const observePoll = req => { if (req.url().includes(blockedURL.replace('/proposals', ''))) polls.push(req.url()); };
  page.on('request', observePoll);
  await postJSON('/v1/notes', { ...prerequisite, status: 'DONE', evidence: ['done'] });
  await history.getByText('Ready on main').waitFor();
  page.off('request', observePoll);
  assert(polls.length && polls.every(url => url.includes('/proposals?readiness=')), polls.join(', '));
  await expect(acceptStart).toBeEnabled();
  assert.deepEqual(await editFirst.boundingBox(), editPos);
  await page.mouse.down();
  await page.mouse.up();
  await history.getByLabel('Note text').waitFor();
  assert.deepEqual(otherWrites, []);
});

test('a failed start retries only the start', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, refs, acceptStart, getJSON, probe } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  const retryURL = await probe([{ ...startDraft, id: 'orders/group' }]);
  await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Try again shortly' } }), { times: 1 });
  await acceptStart.click();
  await history.getByText('Start failed: Try again shortly').waitFor();
  await history.getByRole('link', {name:/Accepted TASK/}).waitFor();
  const [acceptedDraft] = await getJSON(retryURL);
  assert.equal(acceptedDraft.state, 'accepted');
  await refs.getByText(/Check start/).click();
  await history.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  await history.getByText('Start failed: Try again shortly').waitFor();
  await button('Retry Start').click();
  await history.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
  assert.deepEqual(await getJSON(retryURL), [acceptedDraft]);
});

test('a lost acceptance waits for an explicit start', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, acceptStart, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  const lostPath = (await probe([{ ...startDraft, id: 'orders/receipt' }])).replace('/proposals', '');
  const reconcile = await holdRequest('**' + lostPath + '*');
  await page.route('**/proposals/accept', async route => {
    assert.equal((await route.fetch()).status(), 200);
    await route.abort();
  }, { times: 1 });
  await acceptStart.click();
  await history.getByText(/Acceptance unconfirmed/).waitFor();
  for (const name of ['Edit', 'Accept', 'Accept and start', 'Dismiss']) await expect(button(name)).toBeDisabled();
  await (await reconcile.held).fulfill({ status: 503, json: { error: 'Refresh unavailable' } });
  await page.getByText(/Showing last update.*Refresh unavailable/).waitFor();
  await expect(acceptStart).toBeDisabled();
  await button('Refresh status').click();
  await history.getByText(/Acceptance confirmed after a lost reply/).waitFor();
  assert.deepEqual(otherWrites, []);
  // Let the explicit Start fail after navigating away from its thread.
  const heldStart = await holdRequest('**/v1/workstreams');
  await button('Retry Start').click();
  const pendingStart = await heldStart.held;
  await page.getByRole('link', { name: 'Notes', exact: true }).click();
  await page.waitForURL('**/notes');
  await pendingStart.fulfill({ status: 503, json: { error: 'Late start failure' } });
  await page.goBack();
  await history.getByText('Start failed: Late start failure').waitFor();
  await button('Retry Start').click();
  await history.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
});

test('a late acceptance keeps the rewrite typed meanwhile', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, refs, pendingRefs, acceptStart, postJSON, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  // A pending read can overtake a lost write. A rewrite begun in that
  // interval must survive the late receipt and following its links.
  const lateURL = await probe([{ ...startDraft, id: 'orders/late' }]);
  const delayedAccept = await holdRequest('**/proposals/accept');
  await acceptStart.click();
  const attempt = await delayedAccept.held;
  const body = attempt.request().postDataJSON();
  await attempt.abort();
  await history.getByText(/Still pending/).waitFor();
  await button('Edit').click();
  const rewrite = 'Unsaved rewrite\n\nExclude closed orders.';
  const rewriteField = history.getByLabel('Note text');
  await rewriteField.fill(rewrite);
  await postJSON(lateURL + '/accept', body);
  await history.getByText(/Acceptance confirmed after a lost reply/).waitFor();
  await expect(pendingRefs).toHaveCount(0);
  await expect(refs.locator('.recovery')).toHaveCount(2); // unsaved rewrite and failed start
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
  await followReceipt(history.getByText('Check readiness →'));
  await history.getByRole('link', {name:/Accepted TASK/}).click();
  await page.locator('dialog.reader .history').waitFor();
  await page.keyboard.press('Escape');
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  await expect(rewriteField).toHaveValue(rewrite);
  assert.deepEqual(otherWrites, []);
  await button('Retry Start').click();
  await followReceipt(history.getByText('Workstream started →'));
  assert.deepEqual(otherWrites.splice(0), [startsURL]);
});

test('accepting a blocking question holds its parent back', async ({ chat }) => {
  const { page, history, acceptStart, getJSON, postJSON, probe, holdRequest } = chat;
  const parentTask = { ...startDraft, id: 'orders/parent' };
  await postJSON('/v1/notes', parentTask);
  await probe([{ ...parentTask, text: 'Updated summary' },
    { id: 'orders/parent/date', kind: 'QUESTION', text: 'Which date?', blocking: true }]);
  await history.getByText('Ready on main').waitFor();
  // A projection from before the write must not re-enable the parent.
  const olderPoll = await holdRequest('**/proposals?readiness=*');
  const pollRoute = await olderPoll.held;
  const oldProjection = await getJSON(pollRoute.request().url().split('?')[0] + '?readiness');
  const projections = [];
  const countProjection = req => {
    if (req.url().endsWith('/proposals?readiness=')) projections.push(req.url());
  };
  page.on('request', countProjection);
  await history.getByText('Save question for later', { exact: true }).click();
  await history.locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
  await expect(acceptStart).toBeDisabled();
  await history.getByText('Blocked by dependencies').waitFor();
  await pollRoute.fulfill({ json: oldProjection });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(acceptStart).toBeDisabled();
  page.off('request', countProjection);
  assert.equal(projections.length, 1);
});

test('an old conflict cannot cancel a newer start', async ({ chat, fab }) => {
  const { page, otherWrites, button, history, refs, pendingCount, documents, probe, holdRequest } = chat;
  const startsURL = `${fab}/v1/workstreams`;
  // Back starts a fresh review. A conflict from the previous visit must
  // not cancel a newer acceptance of the very same version.
  await probe([{ ...startDraft, id: 'orders/old' }, { ...startDraft, id: 'orders/later' },
    { ...startDraft, id: 'orders/race' }]);
  // Wheel the next Edit under the mouse and click without moving it.
  const edits = button('Edit');
  await edits.first().hover();
  const firstEdit = await edits.first().boundingBox();
  await page.mouse.wheel(0, (await edits.nth(1).boundingBox()).y - firstEdit.y);
  await page.waitForFunction(({ x, y }) => document.elementFromPoint(x, y)?.closest('[data-draft="orders/later"] button')?.textContent === 'Edit',
    { x: firstEdit.x + firstEdit.width / 2, y: firstEdit.y + firstEdit.height / 2 });
  await page.mouse.down();
  await page.mouse.up();
  await history.locator('[data-draft="orders/later"]').getByLabel('Note text').waitFor();
  await button('Cancel').click();
  await button('Dismiss').first().click();
  await history.getByText('Dismissed', { exact: true }).waitFor();
  const raceCard = history.locator('[data-draft="orders/race"]');
  const plain = await holdRequest('**/proposals/accept');
  await raceCard.getByText('Accept', { exact: true }).click();
  const oldAccept = await plain.held;
  await page.getByRole('link', { name: 'Notes', exact: true }).click();
  await page.waitForURL('**/notes');
  await page.goBack();
  await pendingCount(2);
  const newer = await holdRequest('**/proposals/accept');
  await raceCard.getByText('Accept and start').click();
  const newAccept = await newer.held;
  const committedAccept = await newAccept.fetch();
  assert.equal(committedAccept.status(), 200);
  const conflict = await oldAccept.fetch();
  assert.equal(conflict.status(), 409);
  await oldAccept.fulfill({ response: conflict });
  await raceCard.locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
  await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Busy' } }), { times: 1 });
  await newAccept.fulfill({ response: committedAccept });
  await raceCard.getByText('Start failed: Busy').waitFor();
  await raceCard.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  await raceCard.getByText('Retry Start').waitFor();
  await expect(documents).toHaveCount(3); // including the dismissal
  await expect(button('Review update ↑')).toHaveCount(0);
  await button('Accept').waitFor();
  await refs.getByText(/Check start/).click();
  await raceCard.locator('.draft-heading:focus').waitFor();
  await button('Retry Start').click();
  await raceCard.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
});

test('a draft moved under the click neither accepts nor starts', async ({ chat }) => {
  const { page, otherWrites, reload, history, pendingCount, reference, acceptStart, getJSON, probe } = chat;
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
  const movedCard = history.locator(`[data-draft="${newPath}"]`);
  await movedCard.getByText('Review update ↑').waitFor();
  await expect(acceptStart).toHaveCount(0);
  await relocate(1, newPath + '/depth', 'Clarify the choice.');
  await reload();
  await pendingCount(3);
  await reference(newPath + '/depth').click();
  const child = history.locator(`[data-draft="${newPath}/depth"]`);
  await child.getByText(`Draft moved from /${newPath}/mode: Clarify the choice.`).waitFor();
  await expect(child.getByText('Save question for later', { exact: true })).toBeDisabled();
  await expect(history.getByText(`Accept TASK /${newPath} first.`)).toHaveCount(2);
  assert.deepEqual(otherWrites, []);
  for (const id of [oldPath, newPath]) assert.equal((await page.request.get('/v1/notes/' + encodeURIComponent(id))).status(), 404);
  await movedCard.getByText('Accept', { exact: true }).click();
  await history.getByRole('link', {name:`Accepted TASK /${newPath}`}).waitFor();
  await child.getByText('Save question for later', { exact: true }).click();
  await history.getByRole('link', {name:`Accepted QUESTION /${newPath}/depth`}).waitFor();
  assert.deepEqual(otherWrites, []);
});
