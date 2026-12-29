// Links between conversations, turns and notes, with unsaved work in the page.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, previewPNG, saved, test } from '../chat.mjs';

test('images and paths in a message, and the same in its turn', async ({ chat, clock }) => {
  const { page, button, history, box, send, postJSON, idOf, probe } = chat;
  const savedID = await idOf(saved);
  await postJSON('/v1/notes', { id: 'jump/here', kind: 'TASK', text: 'Move this later' });
  await probe([{ id: 'jump/draft', kind: 'TASK', text: 'First version' }], `Review /jump/here ([source](/conversations/${savedID}?turn=1))`);
  await button('Resume').click();
  const id = new URL(page.url()).pathname.split('/').pop();
  await clock.settle(id);
  await history.getByText(/Demo chief · turn 1/).waitFor();
  await box.fill('Another look ~~at /jump/here instead~~ and /fab/intake/triage-box');
  await page.locator('.private-upload input').setInputFiles(previewPNG);
  await page.locator('.chat-composer .private-thumb').waitFor();
  await send.click();
  await clock.settle(id);
  await history.getByText(/Demo chief · turn 2/).waitFor();
  const illustrated = history.locator('.mine').filter({ hasText: 'Another look' });
  await expect(illustrated.locator('a.inline-note.chat-object')).toHaveCount(2);
  await expect(illustrated.getByRole('link', { name: 'Workstream /fab/intake/triage-box · Build', exact: true })).toBeVisible();
  const struck = illustrated.locator('del .inline-note .note-path');
  await struck.hover();
  assert.match(await struck.evaluate(el => getComputedStyle(el).textDecorationLine), /line-through/);
  const photo = illustrated.locator('.private-thumb img');
  await photo.evaluate(img => img.decode());
  await expect(photo).toHaveAttribute('src', /^\/v1\/images\//);
});

test('links to notes and other turns leave a proposal edit in its tab', async ({ chat, clock }) => {
  const { page, history, box, related, toggleRelated, noteText } = chat;
  const { savedID } = await twoTurns(chat, clock);
  await history.getByText('Edit', { exact: true }).click();
  await noteText.fill('Not saved yet');
  await box.fill('Unsent follow-up');
  const original = page.url();
  const citation = history.getByRole('link', { name: 'source' }).first();
  const mentioned = related.getByRole('link', {name: 'TASK /jump/here', includeHidden:true});
  for (const object of [history.locator('.mine .chat-object').first(), history.locator('.mine .chat-object').last(), citation,
    mentioned, related.getByText('Workstream', { exact: true })]) {
    if (object === mentioned) {
      await toggleRelated.click();
      await related.getByText('Mentions · 2').click();
    }
    const destination = new URL(await object.getAttribute('href'), original).href;
    if (new URL(destination).hash.startsWith('#note=')) {
      await object.click();
      await page.locator('dialog.reader').getByText('Move this later').waitFor();
      await expect(page.locator('dialog.reader').getByText('Discussions', {exact:true})).toHaveAttribute('target', '_blank');
      await page.keyboard.press('Escape');
      await page.locator('dialog.reader').waitFor({state:'hidden'});
      assert.equal(page.url(), original);
      await expect(box).toHaveValue('Unsent follow-up');
      assert(await object.evaluate(el => document.activeElement === el));
      await expect(noteText).toHaveValue('Not saved yet');
      continue;
    }
    const opened = page.context().waitForEvent('page', { timeout: 5000 });
    await object.click();
    const tab = await opened;
    await tab.waitForURL(destination, { waitUntil: 'domcontentloaded' });
    if (object === citation) await tab.waitForSelector(`#turn-${savedID}-1:focus`);
    else await tab.getByRole('link', { name: 'Discussions', exact: true }).first().waitFor();
    assert(await tab.evaluate(() => window.opener === null));
    await tab.close();
    assert.equal(page.url(), original);
    await expect(noteText).toHaveValue('Not saved yet');
  }
});

test('jumps within a thread, and moved paths, keep a proposal edit', async ({ chat, clock }) => {
  const { page, history, related, toggleRelated, noteText, postJSON } = chat;
  await twoTurns(chat, clock);
  await history.getByText('Edit', { exact: true }).click();
  await noteText.fill('Not saved yet');
  await toggleRelated.click();
  await related.getByText('Mentions · 2').click();
  await related.getByText('Turn 2').first().click();
  await page.locator('.chat-source:focus').filter({ hasText: 'Another look' }).waitFor();
  await expect(noteText).toHaveValue('Not saved yet');
  await toggleRelated.click();
  await related.getByText('Turn 1').click();
  await page.locator('.chat-source:focus').filter({ hasText: 'Review /jump' }).waitFor();
  await page.goBack({ waitUntil: 'commit' });
  await page.locator('.chat-source:focus').filter({ hasText: 'Another look' }).waitFor();
  await expect(noteText).toHaveValue('Not saved yet');
  await postJSON('/v1/scopes/jump%2Fhere/move', { to: 'jump/there' });
  await toggleRelated.click();
  await related.getByRole('link', {name: 'TASK /jump/there', includeHidden:true}).first().waitFor();
  await expect(related.getByRole('link', {name: 'TASK /jump/here', includeHidden:true})).toHaveCount(0);
  const movedLink = history.locator('.mine .chat-object').first();
  await expect(movedLink).toHaveText('/jump/here');
  await expect(movedLink).toHaveAttribute('href', '#note=jump%2Fthere');
  await expect(noteText).toHaveValue('Not saved yet');
});

test('a late Save receipt keeps newer edits', async ({ chat, clock }) => {
  const { page, button, history, toggleRelated, noteText } = chat;
  await twoTurns(chat, clock);
  await history.getByText('Edit', { exact: true }).click();
  await noteText.fill('Not saved yet');
  // Save commits before the receipt reaches this tab. Opening Related
  // refreshes the version under the still-open editor.
  const savedVersion = Promise.withResolvers(), releaseSave = Promise.withResolvers();
  await page.route('**/proposals/edit', async route => {
    const response = await route.fetch();
    savedVersion.resolve((await response.json()).version);
    await releaseSave.promise;
    await route.fulfill({ response });
  }, { times: 1 });
  await button('Save draft').click();
  const version = await savedVersion.promise;
  await toggleRelated.click();
  await history.locator(`[data-version="${version}"]`).waitFor();
  await expect(noteText).toBeDisabled();
  await expect(history.getByText('Cancel', { exact: true })).toBeDisabled();
  // Even an input event already in flight must survive the late receipt.
  await noteText.evaluate(el => {
    el.value = 'Newer local changes';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  });
  releaseSave.resolve();
  await history.getByText(/The draft changed/).waitFor();
  await expect(noteText).toBeEnabled();
  await expect(noteText).toHaveValue('Newer local changes');
  await button('Cancel').click();
  await history.locator('.proposal-text').getByText('Not saved yet').waitFor();
});

test('Related reaches a turn the page has not loaded', async ({ chat, clock }) => {
  const { page, visit, focused, history, search, hits, postJSON } = chat;
  const { id } = await twoTurns(chat, clock);
  const jumpURL = `/conversations/${id}`;
  // Keep the index poll on the old summary. A second client adds a turn
  // that Related search can see but this transcript hasn't loaded yet.
  const index = await page.request.get(api);
  await page.route(api, route => route.fulfill({ response: index }));
  await visit('/conversations?path=jump%2Fhere');
  const turnHit = n => hits.filter({ hasText: `Turn ${n}` });
  const atTurn = n => focused(`#turn-${id}-${n}`);
  await turnHit(1).click();
  await atTurn(1);
  await postJSON(`/v1${jumpURL}/messages`, { text: 'Third look at /jump/here' });
  await search.press('Enter');
  await turnHit(3).waitFor();
  await expect(history.getByText(/Third look/)).toHaveCount(0);
  await turnHit(3).click();
  await atTurn(3);
  await page.waitForURL(`${jumpURL}?turn=3`);
});

test('a newer jump retires the one still loading', async ({ chat, clock }) => {
  const { page, visit, button, focused, history, search, hits, match, postJSON } = chat;
  const { id } = await twoTurns(chat, clock);
  const jumpURL = `/conversations/${id}`;
  const index = await page.request.get(api);
  await page.route(api, route => route.fulfill({ response: index }));
  await visit('/conversations?path=jump%2Fhere');
  const turnHit = n => hits.filter({ hasText: `Turn ${n}` });
  const atTurn = n => focused(`#turn-${id}-${n}`);
  await turnHit(1).click();
  await atTurn(1);
  // Switch away from the next jump while its detail is still in flight.
  const releaseDetail = Promise.withResolvers();
  await postJSON(`/v1${jumpURL}/messages`, { text: 'Third look at /jump/here' });
  await search.press('Enter');
  await turnHit(3).waitFor();
  await page.route(`/v1${jumpURL}*`, async route => {
    await releaseDetail.promise;
    await route.continue();
  }, { times: 1 });
  const requested = page.waitForRequest(`/v1${jumpURL}*`);
  await turnHit(3).click();
  await requested;
  await turnHit(1).click();
  await atTurn(1);
  releaseDetail.resolve();
  await history.getByText(/Third look/).waitFor();
  await atTurn(1);
  await page.waitForURL(`${jumpURL}?turn=1`);
  await search.fill('Another look');
  await hits.filter({ hasText: 'You' }).click();
  await focused('#chat-match');
  await expect(match).toHaveText('Another look');
  assert.equal(page.url(), new URL(jumpURL, page.url()).href);
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('Another look');
});

// A conversation with a proposal and two turns, each naming /jump/here.
async function twoTurns({ page, history, postJSON, idOf, visit }, clock) {
  const savedID = await idOf(saved);
  await postJSON('/v1/notes', { id: 'jump/here', kind: 'TASK', text: 'Move this later' });
  const { conversation: { id } } = await postJSON(api, { text: `Review /jump/here ([source](/conversations/${savedID}?turn=1))` });
  const path = `${api}/${id}`;
  await postJSON(path + '/proposals', { turn: 1, note: { id: 'jump/draft', kind: 'TASK', text: 'First version' } });
  await clock.settle(id);
  await visit(`/conversations/${id}`);
  await history.getByText(/Demo chief · turn 1/).waitFor();
  await postJSON(path + '/messages', { text: 'Another look ~~at /jump/here instead~~ and /fab/intake/triage-box' });
  await clock.settle(id);
  await history.getByText(/Demo chief · turn 2/).waitFor();
  return { id, savedID };
}
