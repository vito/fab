// Answering a waiting chief in its conversation. "Demo: ask approval secret"
// has the demo chief wait on such prompts in its own session, so the queue,
// the store, SSE and the turn that continues are fab's own.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { held: true } });

const PRIVATE = 'SENTINEL-private';

async function open(browser, fab, clock, options = {}) {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 }, colorScheme: 'light', ...options });
  page.setDefaultTimeout(10000);
  const sent = [];
  page.on('request', r => {
    if (r.method() !== 'GET') sent.push({ path: decodeURIComponent(new URL(r.url()).pathname), body: r.postDataJSON() });
  });
  const send = async (path, text) => {
    const res = await page.request.post('/v1/conversations' + path, { data: { text } });
    assert(res.ok(), await res.text());
    return (await res.json()).conversation.id;
  };
  const get = async path => (await page.request.get(path)).json();
  const region = page.getByRole('region', { name: 'Requests from the chief' });
  return {
    page, sent, get, region,
    // The chief works until it is settled. Then it asks.
    start: kinds => send('', 'Demo: ask ' + kinds),
    ask: async kinds => {
      const id = await send('', 'Demo: ask ' + kinds);
      await clock.settle(id);
      return id;
    },
    followUp: (id, text) => send(`/${id}/messages`, text),
    visit: id => page.goto('/conversations/' + id, { waitUntil: 'domcontentloaded' }),
    card: type => region.locator(`[data-type="${type}"]`),
    draft: page.getByLabel('Message to chief'),
    button: name => region.getByRole('button', { name, exact: true }),
    next: page.getByRole('button', { name: 'Next request' }),
    previous: page.getByRole('button', { name: 'Previous request' }),
    pending: async id => (await get(`/v1/conversations/${id}/prompts`)).prompts.map(p => p.id),
    // Answered, it works again until it replies.
    replied: async id => {
      await clock.settle(id);
      await page.locator('.chat-history').getByText(/^Demo chief · turn 1/).waitFor();
    },
  };
}

const path = (id, prompt, turn = 1) => `/v1/prompts/chief@${id}-${turn}/${prompt}`;

test('an approval arrives while typing and the turn goes on in place', async ({ browser, fab, clock, screens }) => {
  const { page, sent, get, region, start, followUp, visit, card, draft, button, pending, replied } = await open(browser, fab, clock);
  const id = await start('approval');
  await visit(id);
  await draft.fill('Also check the totals');
  await clock.settle(id);
  await card('approval').waitFor();
  await expect(draft).toHaveValue('Also check the totals');
  assert(await draft.evaluate(el => el === document.activeElement), 'the card took focus');
  await expect(region).toHaveText(/git-push[^]*Push to[^]*sample\/atlas @ refs\/tags\/v2\.4\.0[^]*chief[^]*Fab\.demo/, { useInnerText: true });
  assert.deepEqual(await region.locator('[data-decision]').evaluateAll(els => els.map(el => el.dataset.decision)), ['deny', 'once', 'session']);
  await expect(region.locator('a, [data-always-allow]')).toHaveCount(0);
  assert.equal(await region.evaluate(el => el.closest('details')), null);
  await page.getByText('Waiting for your answer.', { exact: true }).waitFor();
  await expect(page.locator('.chat-main').getByText('Needs you')).toHaveCount(0);
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({ path: `${screens}/approval-light.png` });

  // Another request must not move this one's buttons.
  await page.waitForTimeout(400);
  const before = await button('Allow once').boundingBox();
  await followUp(id, 'Demo: ask boolean');
  await page.getByText('Request 1 of 2').waitFor();
  assert.deepEqual(await button('Allow once').boundingBox(), before);

  // Nor may a double-click reach the one that takes its place.
  await button('Allow once').dblclick();
  await card('boolean').waitFor();
  await page.waitForTimeout(700); // past the double-click guard
  assert.deepEqual(sent, [{ path: path(id, 1), body: { approval: 'once' } }]);
  assert.deepEqual(await pending(id), ['2']);
  await expect(page.getByText(/^Request \d of/)).toHaveCount(0);
  await button('No').click();
  await region.waitFor({ state: 'detached' });
  await page.getByText(/Chief is working/).waitFor();
  await replied(id);

  await expect(draft).toHaveValue('Also check the totals');
  assert.deepEqual(sent.slice(1), [{ path: path(id, 2), body: { boolean: false } }]);
  const { messages } = await get('/v1/conversations/' + id);
  assert.deepEqual(messages.filter(m => m.role === 'USER').map(m => m.text), ['Demo: ask approval', 'Demo: ask boolean']);
  assert.equal(messages.filter(m => m.turnState).length, 1);
});

test('every kind of answer, kept out of the transcript and drafts', async ({ browser, fab, clock, screens }) => {
  const { page, sent, get, region, ask, visit, card, draft, button, next, previous, replied } = await open(browser, fab, clock, { colorScheme: 'dark' });
  const id = await ask('choice string text secret danger');
  await visit(id);
  await card('choice').waitFor();
  await region.getByLabel('notes').fill(PRIVATE + ' notes');
  await region.getByLabel('other answer').fill(PRIVATE + ' plan');
  await draft.fill('Next, the invoices');
  await next.click();
  await card('string').getByLabel('answer').fill(PRIVATE + ' name');
  // Ordinary refreshes keep what is typed, on screen or not.
  await page.waitForTimeout(5500);
  await expect(card('string').getByLabel('answer')).toHaveValue(PRIVATE + ' name');
  await previous.click();
  await expect(region.getByLabel('notes')).toHaveValue(PRIVATE + ' notes');
  await region.getByLabel('other answer').press('Enter');
  await card('string').getByLabel('answer').press('Enter');
  await card('string').getByText('Release notes').waitFor();
  await region.getByLabel('answer').fill(PRIVATE + '\ntext');
  await button('Send').click();

  const secret = card('secret').getByLabel('secret');
  await secret.waitFor();
  await expect(secret).toHaveAttribute('type', 'password');
  await secret.press('Enter'); // nothing to send yet
  await secret.fill(PRIVATE + ' token');
  await page.screenshot({ path: `${screens}/secret-dark.png` });
  await secret.press('Enter');
  await card('approval').getByText(/Destructive/).waitFor();
  assert(!(await page.content()).includes(PRIVATE));
  await page.screenshot({ path: `${screens}/danger-dark.png` });
  await button('Deny').click();
  await replied(id);

  assert.deepEqual(sent, [
    { path: path(id, 1), body: { choice: { other: PRIVATE + ' plan', notes: PRIVATE + ' notes' } } },
    { path: path(id, 2), body: { string: PRIVATE + ' name' } },
    { path: path(id, 3), body: { string: PRIVATE + '\ntext' } },
    { path: path(id, 4), body: { secret: PRIVATE + ' token' } },
    { path: path(id, 5), body: { approval: 'deny' } },
  ]);
  const session = encodeURIComponent(`chief@${id}-1`);
  for (const read of ['/v1/conversations/' + id, `/v1/prompts?resolved=1&ws=${session}`, `/v1/conversations/search?activity=true&q=${PRIVATE}`]) {
    assert(!JSON.stringify(await get(read)).includes(PRIVATE), read);
  }
  const stored = await page.evaluate(() => JSON.stringify([{ ...sessionStorage }, { ...localStorage }]));
  assert(!stored.includes(PRIVATE));
  assert(stored.includes('Next, the invoices'));
});

test('one queue in the conversation and in Needs you', async ({ browser, fab, clock }) => {
  const { page, sent, get, region, ask, visit, card, draft, button, pending, replied } = await open(browser, fab, clock);
  const id = await ask('approval boolean');
  const other = await ask('string');
  await visit(id);
  await draft.fill('My next question');
  await card('approval').waitFor();
  // Only this conversation's, though another and a workstream wait too,
  // the former under the same prompt ID.
  assert((await get('/v1/needs')).needs.filter(n => n.prompt).length > 3);
  await page.getByText('Request 1 of 2').waitFor();
  assert.deepEqual(await pending(other), ['1']);

  const inbox = await browser.newPage({ baseURL: fab });
  inbox.setDefaultTimeout(10000);
  await inbox.goto('/');
  await inbox.locator('[data-queue="Needs you"]').click();
  const item = n => inbox.locator(`[data-item="p:chief@${id}-1/${n}"]`);
  await item(1).click();
  await inbox.locator('.inbox-pane').getByRole('button', { name: 'Deny', exact: true }).click();

  // The next request doesn't slide under a click meant for this one.
  await region.getByText('This request was resolved elsewhere.').waitFor();
  await expect(card('boolean')).toHaveCount(0);
  await button('Review the other request').click();
  await item(2).waitFor();
  await button('Yes').click();
  await item(2).waitFor({ state: 'detached' });
  await replied(id);
  await expect(region).toHaveCount(0);
  await expect(draft).toHaveValue('My next question');
  assert.deepEqual(sent, [{ path: path(id, 2), body: { boolean: true } }]);
  assert.deepEqual(await pending(other), ['1']);
});

test('restoring, failing, stale and canceled requests', async ({ browser, fab, clock }) => {
  const { page, sent, get, region, ask, visit, card, draft, button, pending } = await open(browser, fab, clock);
  const id = await ask('string');
  const queue = `**/v1/conversations/${id}/prompts`;
  const main = page.locator('.chat-main');
  while (!(await pending(id)).length) await page.waitForTimeout(100);

  // The queue can't be read. Needs you is there meanwhile.
  await page.route(queue, route => route.fulfill({ status: 500, json: { error: 'queue unavailable' } }));
  await visit(id);
  await region.getByText(/Could not load the chief’s requests: .*queue unavailable/).waitFor();
  await expect(region.getByRole('link', { name: 'Needs you' })).toHaveAttribute('href', '/#needs-you');

  // Only a tombstone, as after a restart. No feed entry says it's back.
  await page.unroute(queue);
  await page.route(queue, route => route.fulfill({ json: { turn: 1, restoring: true, prompts: [] } }));
  await button('Retry').click();
  await main.getByText('Loading the request…').waitFor();
  await expect(region).toHaveCount(0);
  await page.unroute(queue);
  const answer = card('string').getByLabel('answer');
  await answer.waitFor();

  // A refusal keeps the card and the input, and nothing is sent again.
  await answer.fill(PRIVATE);
  await draft.fill('Keep me');
  const answers = '**/v1/prompts/**';
  await page.route(answers, route => route.fulfill({ status: 502, json: { error: 'session did not answer' } }));
  await button('Send').click();
  await region.getByText(/session did not answer/).waitFor();
  await expect(answer).toHaveValue(PRIVATE);
  await page.waitForTimeout(500);
  assert.equal(sent.length, 1);
  await page.unroute(answers);

  // Someone else's answer, unseen here: this one isn't claimed as taken.
  const held = Promise.withResolvers();
  await page.route(queue, async route => { await held.promise; await route.continue(); });
  const res = await page.request.post(path(id, 1).replace('@', '%40'), { data: { string: 'elsewhere' } });
  assert(res.ok(), await res.text());
  await button('Send').click();
  await region.getByText(/no longer pending/).first().waitFor();
  held.resolve();
  await region.getByText('Your last answer wasn’t confirmed.').waitFor();
  await expect(card('string')).toHaveCount(0);
  assert(!(await page.content()).includes(PRIVATE));
  await expect(draft).toHaveValue('Keep me');
  await page.unroute(queue);

  // An interrupt cancels the call that asked.
  const canceled = await ask('approval');
  await visit(canceled);
  await card('approval').waitFor();
  await page.getByText('Waiting for your answer.', { exact: true }).waitFor();
  await page.getByRole('button', { name: 'Interrupt' }).click();
  await region.waitFor({ state: 'detached' });
  assert.deepEqual(await pending(canceled), []);
  assert.equal((await get('/v1/conversations/' + canceled)).conversation.state, 'paused');
});

test('a late answer belongs to the conversation it left', async ({ browser, fab, clock }) => {
  const { page, sent, region, ask, visit, card, pending } = await open(browser, fab, clock);
  const [one, two] = [await ask('secret'), await ask('secret string')];
  const field = card('secret').getByLabel('secret');
  const shown = async title => {
    await page.getByRole('heading', { name: title, exact: true, level: 1 }).waitFor();
    await field.waitFor();
  };
  await visit(one);
  await field.fill(PRIVATE);
  await page.locator(`.chat-link[href="/conversations/${two}"]`).click();
  await shown('Demo: ask secret string');
  await expect(field).toHaveValue('');
  await page.goBack();
  await shown('Demo: ask secret');
  assert.equal(await field.inputValue(), ''); // cleared on leaving

  // Leave while the answer is on its way, and it fails.
  await field.fill(PRIVATE);
  const inFlight = Promise.withResolvers();
  await page.route('**/v1/prompts/**', route => inFlight.resolve(route), { times: 1 });
  await field.press('Enter');
  const route = await inFlight.promise;
  await page.locator(`.chat-link[href="/conversations/${two}"]`).click();
  await shown('Demo: ask secret string');
  await field.fill('still typing');
  await route.fulfill({ status: 502, json: { error: 'late failure' } });
  await page.waitForTimeout(500);
  await expect(region.getByText(/late failure|Sending|confirmed/)).toHaveCount(0);
  await expect(field).toHaveValue('still typing');
  assert.deepEqual(await pending(two), ['1', '2']);
  assert.equal(sent.length, 1);
});

test('long choices leave the composer on a phone', async ({ browser, fab, clock, screens }) => {
  const { page, region, ask, visit, card, draft, button, sent, next } = await open(browser, fab, clock, { viewport: { width: 375, height: 720 } });
  const id = await ask('choice danger');
  await visit(id);
  await card('choice').waitFor();
  await draft.fill('A long follow-up about the export.\n'.repeat(12));
  await page.waitForTimeout(400);
  const fits = async () => {
    const size = page.viewportSize();
    for (const el of [draft, page.getByRole('button', { name: 'Send', exact: true }).last(), next]) {
      const box = await el.boundingBox();
      assert(box.y >= 0 && box.y + box.height <= size.height && box.x + box.width <= size.width, JSON.stringify(box));
    }
    const card = await region.locator('.need').evaluate(el => [el.clientHeight, el.scrollWidth - el.clientWidth]);
    assert(card[0] >= 110 && card[1] <= 0, String(card));
    assert((await page.locator('.chat-history').boundingBox()).height >= 48);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  };
  await fits();
  await page.screenshot({ path: `${screens}/choice-mobile.png` });
  await page.setViewportSize({ width: 320, height: 640 });
  await fits();
  await page.screenshot({ path: `${screens}/choice-small.png` });
  await page.setViewportSize({ width: 375, height: 720 });
  await button('Export plan 9 Split the orders by month, then join the totals once every part has finished uploading.').click();
  await card('approval').waitFor();
  assert.deepEqual(sent, [{ path: path(id, 1), body: { choice: { id: '9' } } }]);
});
