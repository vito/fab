// A conversation opens at its last compaction. Seeded by TestSeedWindow
// (fab-dev/testdata/conversation_test.go): one of three turns, with two
// compactions in the second and one in the last, and one whose last turn
// failed. What a response leaves out is up to the server, never a mock.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, test } from '../chat.mjs';

test.use({ demo: { held: true, seed: 'window' } });

const audit = 'Audit the quarterly export';

async function open(chat, query = '') {
  const { page, history, button, idOf, visit } = chat;
  const id = await idOf(audit);
  const said = text => history.getByText(text);
  const earlier = button('Show earlier messages');
  const dividers = history.getByText('Context compacted', { exact: true });
  await visit(`/conversations/${id}${query}`);
  await said('Only the archive is left').waitFor();
  return {
    id, said, earlier, dividers,
    path: `${api}/${id}`,
    // Where the last turn's compaction starts it, with its question above.
    atDefault: async () => {
      await said('Compare it with last quarter.').waitFor({ state: 'detached' });
      await expect(dividers).toHaveCount(1);
      await expect(earlier).toBeVisible();
      await expect(history.locator('.chat-source')).toHaveCount(1);
      await expect(said('What is left?')).toHaveCount(1);
      await expect(said('Checking the archive.')).toHaveCount(0);
    },
    atEnd: () => page.waitForFunction(() => {
      const h = document.querySelector('.chat-history');
      return h.scrollTop > 0 && h.scrollTop + h.clientHeight >= h.scrollHeight - 1;
    }),
    settled: () => page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done)))),
  };
}

const top = el => el.getBoundingClientRect().top;

for (const [device, viewport] of Object.entries({ desktop: { width: 1280, height: 840 }, phone: { width: 375, height: 812 } })) {
  test(`earlier messages arrive above what is being read, on a ${device}`, async ({ chat }) => {
    const { page, history, shot, button } = chat;
    await page.setViewportSize(viewport);
    const { said, earlier, dividers, atDefault, atEnd, settled } = await open(chat);
    await atDefault();
    await atEnd();
    for (const colorScheme of ['dark', 'light']) {
      await history.evaluate(h => { h.scrollTop = 0; });
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await shot(`window-${device}-${colorScheme}`);
    }

    // Reading the line below the divider, one compaction back at a time.
    const back = async (reading, arrives, count) => {
      await earlier.scrollIntoViewIfNeeded();
      const line = said(reading);
      const before = await line.evaluate(top);
      await earlier.click();
      await said(arrives).waitFor();
      await settled();
      const after = await line.evaluate(top);
      assert(Math.abs(after - before) <= 1, `moved from ${before} to ${after}`);
      await expect(dividers).toHaveCount(count);
    };
    await back('Only the archive is left', 'The second pass is finished.', 2);
    await expect(said('Checking the archive.')).toHaveCount(1);
    await expect(said('Last quarter was smaller.')).toHaveCount(0);
    await shot(`window-earlier-${device}`);
    await back('The second pass is finished.', 'Last quarter was smaller.', 3);
    await expect(said('Audit the quarterly export.')).toHaveCount(0);
    await back('Last quarter was smaller.', 'Reconcile the ledger first', 3);
    await expect(earlier).toHaveCount(0);
    await expect(history.locator('.chat-source')).toHaveText(['YouAudit the quarterly export.', 'YouCompare it with last quarter.', 'YouWhat is left?']);

    await button('Latest ↓').click();
    await atDefault();
    await atEnd();
  });
}

// On a slow device, the page's timers and the commands that wait for them come
// after the paint. Holding the place must not.
test('a late command does not lose what is being read', async ({ chat }) => {
  const { page, history } = chat;
  await page.addInitScript(() => {
    const later = window.setTimeout;
    window.setTimeout = (f, ms, ...args) => later(f, ms || 200, ...args);
  });
  const { said, earlier, atEnd } = await open(chat);
  await atEnd();
  await history.evaluate(h => { h.scrollTop = 0; });
  const line = said('Only the archive is left');
  const before = await line.evaluate(top);
  await earlier.click();
  await said('The second pass is finished.').waitFor();
  assert(Math.abs(await line.evaluate(top) - before) <= 1);
  // Nor does a late one move it.
  await page.evaluate(() => new Promise(done => setTimeout(done, 500)));
  assert(Math.abs(await line.evaluate(top) - before) <= 1);
});

test('a hidden proposal is found, edited and accepted', async ({ chat }) => {
  const { page, history, documents, draftCard, reference, pendingRefs, button, noteText, reload, getJSON, shot } = chat;
  const { id, atDefault, settled, path } = await open(chat);
  await atDefault();
  // The dismissed one from the same turn stays behind.
  await expect(documents).toHaveCount(1);
  const card = draftCard('atlas/archive');
  const waiting = (await getJSON(path)).proposals;
  assert.deepEqual(waiting.map(p => [p.note.id, p.state, p.earlier]), [['atlas/archive', 'pending', true]]);
  await reference('atlas/archive').press('Enter');
  await card.locator('.draft-heading:focus').waitFor();
  await expect(history.locator('.chat-carried')).toContainText('From earlier messages');
  await shot('window-proposal');
  await card.getByRole('button', { name: 'Edit', exact: true }).click();
  await noteText.fill('Archive the quarterly export\n\nKeep it for seven years.');
  await button('Save draft').click();
  await card.locator('.proposal-text').getByText('Keep it for seven years.').waitFor();
  // By keyboard: a click here so soon after Save draft can be taken for its double.
  await card.getByRole('button', { name: 'Accept', exact: true }).press('Enter');
  const receipt = card.getByRole('link', { name: /Accepted TASK/ });
  await receipt.waitFor();
  await expect(pendingRefs).toHaveCount(0);
  assert.equal((await getJSON('/v1/notes/' + encodeURIComponent('atlas/archive'))).note.text, 'Archive the quarterly export\n\nKeep it for seven years.');
  // The receipt outlasts the next read, though its messages aren't here.
  const read = page.waitForResponse(r => new URL(r.url()).pathname === path);
  await chat.toggleRelated.click();
  await read;
  await settled();
  await expect(receipt).toBeVisible();
  await reload();
  await chat.history.getByText('Only the archive is left').waitFor();
  await expect(documents).toHaveCount(0);
  assert.equal(page.url().split('/').pop(), id);
});

// The page's view of the same turn before its last compaction, until land():
// the server's response, without what followed. The page asks again every
// 250ms, not 5 seconds, so waiting for another read never races that timer.
async function beforeCompaction({ page, idOf, getJSON }) {
  await page.addInitScript(() => {
    const every = window.setInterval;
    window.setInterval = (f, ms, ...args) => every(f, ms === 5000 ? 250 : ms, ...args);
  });
  const path = `${api}/${await idOf(audit)}`;
  const { omitted } = await getJSON(path);
  const views = [];
  let landed = false;
  await page.route(`**${path}*`, async route => {
    const url = new URL(route.request().url());
    if (!landed && !(Number(url.searchParams.get('omit') ?? Infinity) < omitted.committed)) url.searchParams.set('omit', omitted.committed - 1);
    const response = await route.fetch({ url: url.href });
    const json = await response.json();
    json.conversation.state = json.messages.findLast(m => m.turnState).turnState = 'running';
    if (!landed) json.messages.length = json.messages.findLastIndex(m => m.role === 'SUMMARY');
    else views.push(url.search);
    await route.fulfill({ response, json });
  });
  return { views, land: () => { landed = true; } };
}

async function openRunning(chat) {
  const { visit, idOf, history } = chat;
  const turn = await beforeCompaction(chat);
  await visit(`/conversations/${await idOf(audit)}`);
  await history.getByText('Checking the archive.').waitFor();
  await expect(history.getByText('Context compacted', { exact: true })).toHaveCount(1);
  return turn;
}

test('a compaction moves the start while following the end', async ({ chat }) => {
  const { history } = chat;
  const turn = await openRunning(chat);
  await history.getByText('The second pass is finished.').waitFor();
  turn.land();
  await history.getByText('Only the archive is left').waitFor();
  await expect(history.getByText('The second pass is finished.')).toHaveCount(0);
  await expect(history.getByText('Context compacted', { exact: true })).toHaveCount(1);
  await expect(history.getByText('What is left?')).toHaveCount(1);
  await chat.page.waitForFunction(() => {
    const h = document.querySelector('.chat-history');
    return h.scrollTop + h.clientHeight >= h.scrollHeight - 1;
  });
});

test('a compaction leaves what is being read', async ({ chat }) => {
  const { page, history, button } = chat;
  const turn = await openRunning(chat);
  const line = history.getByText('Third pass, part 9.');
  await line.evaluate(el => el.scrollIntoView({ block: 'center' }));
  const before = await line.evaluate(top);
  turn.land();
  await history.getByText('Only the archive is left').waitFor();
  await expect(history.getByText('Context compacted', { exact: true })).toHaveCount(2);
  // The next read stays there too: it's in once the page asks a third time.
  await expect.poll(() => turn.views.length).toBeGreaterThan(2);
  assert(Math.abs(await line.evaluate(top) - before) <= 1);
  await button('Latest ↓').click();
  await line.waitFor({ state: 'detached' });
  await expect(history.getByText('Context compacted', { exact: true })).toHaveCount(1);
  assert.equal(new URL(page.url()).search, '');
});

test('an unsaved edit outlives a compaction and earlier messages', async ({ chat }) => {
  const { history, draftCard, noteText, button, reference } = chat;
  const turn = await openRunning(chat);
  const card = draftCard('atlas/archive');
  await reference('atlas/archive').press('Enter');
  await card.getByRole('button', { name: 'Edit', exact: true }).click();
  await noteText.fill('Archive it\n\nNot saved yet');
  await button('Latest ↓').click();
  turn.land();
  await history.getByText('Only the archive is left').waitFor();
  // At the end, but the edit holds the start.
  await expect(history.getByText('The second pass is finished.')).toHaveCount(1);
  await expect(noteText).toHaveValue('Archive it\n\nNot saved yet');
  for (const text of ['Last quarter was smaller.', 'Reconcile the ledger first']) {
    await button('Show earlier messages').click();
    await history.getByText(text).waitFor();
    await expect(noteText).toHaveValue('Archive it\n\nNot saved yet');
  }
  // Now in its own turn, and still the only one.
  await expect(card).toHaveCount(1);
  await expect(history.locator('.chat-carried')).toHaveCount(0);
  await button('Cancel').click();
  await button('Latest ↓').click();
  await history.getByText('Last quarter was smaller.').waitFor({ state: 'detached' });
  await expect(history.locator('.chat-carried')).toHaveCount(1);
});

test('search opens matches from before the start', async ({ chat }) => {
  const { button, search, hits, include, match, focused, history, reload } = chat;
  const { atDefault, said, settled } = await open(chat);
  const withTools = async () => {
    await include.check();
    await settled(); // typing keeps the choice it was rendered with
  };
  const find = async (text, hit, where) => {
    await search.fill(text);
    await hits.filter({ hasText: hit }).click();
    await focused(where + ' #chat-match');
    await expect(match).toHaveText(new RegExp(text, 'i'));
    await expect(match).toBeInViewport();
  };
  const latest = async () => {
    await button('Latest ↓').click();
    await atDefault();
  };
  await find('reconcile the ledger', 'Chief', '.chat-message');
  await latest();
  await find('sandbox accounts', 'You', '.mine');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #1 · Confirmed');
  await latest();
  await withTools();
  await find('cobalt manifest', 'Tool result', '.chat-detail[open]');
  // From the middle, it loads no more than the match needs.
  await latest();
  await find('Last quarter was smaller', 'Chief', '.chat-message');
  await expect(said('Audit the quarterly export.')).toHaveCount(0);
  await reload();
  await atDefault();
  await withTools();
  await find('cobalt manifest', 'Tool result', '.chat-detail[open]');
});

test('a turn link opens hidden history, and again after a reload', async ({ chat }) => {
  const { page, button, focused, reload, toggleRelated, related } = chat;
  const { id, said, atDefault } = await open(chat, '?turn=1');
  const atFirst = async () => {
    await focused(`#turn-${id}-1`);
    await expect(said('The first pass is finished.')).toHaveCount(1);
  };
  await atFirst();
  await reload();
  await atFirst();
  await page.goto(`/conversations/${id}?turn=2`);
  await focused(`#turn-${id}-2`);
  await expect(said('Last quarter was smaller.')).toHaveCount(1);
  await expect(said('The first pass is finished.')).toHaveCount(0);
  await button('Latest ↓').click();
  await atDefault();

  // Related lists every turn's, once it's open.
  await expect(toggleRelated).toHaveText('Related');
  await toggleRelated.click();
  await expect(toggleRelated).toHaveText('Related · 2 referenced');
  await related.getByText('Mentions · 2').click();
  await related.locator('.row').filter({ hasText: '/atlas/manifest' }).getByRole('link', { name: 'Turn 1' }).click();
  await atFirst();
});

test('a windowed conversation runs, waits and pauses in the right turn', async ({ chat, clock }) => {
  const { page, box, send, button, posts, history } = chat;
  const { id, said, atDefault: opened, dividers } = await open(chat);
  await opened();
  const bodies = [];
  page.on('request', r => { if (r.method() === 'POST' && r.url().includes('/messages')) bodies.push(r.postDataJSON()); });
  await box.fill('Demo: ask boolean');
  await send.click();
  await page.getByText(/Chief is working/).waitFor();
  await history.locator(`#turn-${id}-4`).waitFor();
  await button('Interrupt').click();
  await button('Resume').waitFor();
  await box.fill('Include last year too');
  await send.click();
  await said('You · #1 · Pending').waitFor();
  assert.deepEqual(bodies, [{ text: 'Demo: ask boolean' }, { text: 'Include last year too', pausedTurn: 4 }]);
  await button('Resume').click();
  // The first turn's send is hidden, and this turn's numbering is its own.
  await said('You · #1 · Confirmed').waitFor();
  await clock.settle(id);
  const region = page.getByRole('region', { name: 'Requests from the chief' });
  await region.getByRole('button', { name: 'Yes', exact: true }).click();
  await region.waitFor({ state: 'detached' });
  assert.equal(decodeURIComponent(posts.at(-1)), `/v1/prompts/chief@${id}-4/1`);
  await clock.settle(id);
  await said(/^Demo chief · turn 4/).waitFor();
  await expect(dividers).toHaveCount(1);
  await expect(said('Compare it with last quarter.')).toHaveCount(0);
  await expect(history.locator('.chat-source')).toHaveCount(2);
});

test('Retry continues a failed turn from the last compaction', async ({ chat, clock }) => {
  const { page, visit, idOf, history, button } = chat;
  const id = await idOf('Fix the nightly upload');
  await visit(`/conversations/${id}`);
  await page.getByText('provider connection reset').waitFor();
  await expect(history.getByText('The bucket was renamed.')).toHaveCount(1);
  await expect(history.getByText('Reading the upload log.')).toHaveCount(0);
  await button('Retry').click();
  await page.getByText(/Chief is working/).waitFor();
  await clock.settle(id);
  await history.getByText(/^Demo chief · turn 3/).waitFor();
  await expect(history.locator(`#turn-${id}-3`)).toHaveCount(1);
  await expect(history.getByText('Reading the upload log.')).toHaveCount(0);
});
