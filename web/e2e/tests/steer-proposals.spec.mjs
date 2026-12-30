// Proposed steers: what the owner reads, edits and sends in a conversation is
// the message the factory and builder get, once.
import assert from 'node:assert/strict';
import { expect as base } from '@playwright/test';
import { test } from '../fixtures.mjs';

// The page checks the target's phase every 5s.
const expect = base.configure({ timeout: 12000 });

const steer = `Adopt the renames from the review, **except** keep \`messages(includeCompacted:)\`. Align \`transcript\` with it. Update this PR in place.

\`\`\`graphql
type LLM {
  messages(includeCompacted: Boolean = false): [LLMMessage!]!
  transcript(includeCompacted: Boolean = false): String!
}
\`\`\`

| Call | Compacted turns |
| --- | --- |
| \`transcript\` | Hidden |
| \`transcript(includeCompacted: true)\` | Shown |

This supersedes “rename every argument to \`all\`”. Everything else in the brief stays.

- [ ] Omitting the argument gives the same turns from both fields.
- [ ] Old names are gone from the generated clients.

Stop and ask if a client already uses \`transcript(all:)\`.`;

async function open(browser, fab, targets) {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 1400 }, colorScheme: 'light' });
  page.setDefaultTimeout(12000);
  const post = async (path, data, status = 200) => {
    const res = await page.request.post(path, { data });
    assert.equal(res.status(), status, await res.text());
    return res.json();
  };
  const ws = id => '/v1/workstreams/' + encodeURIComponent(id);
  for (const [path, title] of targets) await post('/v1/workstreams', { path, title, repo: 'sample/atlas', brief: 'Review the API names.' }, 201);
  await page.setContent('<div id="shot" style="font:20px sans-serif;padding:16px;width:260px;background:#dff">LLM · Agent</div>');
  const data = (await page.locator('#shot').screenshot()).toString('base64');
  const { conversation, messages } = await (await page.request.post('/v1/conversations', { data: {
    text: 'Adopt the renames except keep `messages(includeCompacted:)`; align `transcript` with it. Update this PR in place. Propose the steer first.',
    uploads: [{ type: 'image/png', data }],
  } })).json();
  const path = '/v1/conversations/' + conversation.id;
  await page.request.post(path + '/pause', { data: {} });
  const writes = [];
  page.on('request', r => {
    const to = new URL(r.url()).pathname.replace(path, '');
    if (r.method() !== 'GET' && to !== '/proposals/seen') writes.push(to);
  });
  const history = page.locator('.chat-history');
  const panel = page.locator('#review-panel');
  const card = (id, p = page) => p.locator(`#review-panel [data-draft="steer:${id}"]`);
  return {
    page, path, post, writes, history, panel, card, images: messages[0].images,
    // The latest for this workstream, from the list.
    openSteer: async id => {
      await panel.locator('.review-row', { has: page.locator(`[title="Steer /${id}"]`) }).last().locator('.review-open').click();
      await card(id).waitFor();
    },
    button: (id, name, p) => card(id, p).getByRole('button', { name, exact: true }),
    visit: (p = page) => p.goto('/conversations/' + conversation.id, { waitUntil: 'domcontentloaded' }),
    detail: async () => (await page.request.get(path)).json(),
    propose: (workstream, text, more = {}) => post(path + '/steers', { turn: 1, workstream, text, ...more }),
    events: async id => (await (await page.request.get(ws(id) + '/events?kind=steer')).json()).events.map(e => e.data),
    brief: async id => (await (await page.request.get(ws(id))).json()).state.workstream.brief,
    phase: async id => (await (await page.request.get(ws(id))).json()).workstream.phase,
    setStages: (id, stages) => post(ws(id) + '/stages', { stages }, 202),
    stop: async id => {
      const { state } = await (await page.request.get(ws(id))).json();
      await page.request.post('/v1/agents/' + encodeURIComponent(state.waiting) + '/stop', { data: {} });
    },
    abandon: async id => {
      const { token } = await (await page.request.get(ws(id) + '/abandon')).json();
      await post(ws(id) + '/abandon', { token });
    },
  };
}

async function shots(page, screens, name) {
  await page.evaluate(() => document.fonts.ready);
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.waitForTimeout(400); // color transitions
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
  }
}

const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test.describe('while the builder works', () => {
  test.use({ demo: { settle: '1h', manual: true } });

  test('the message reviewed is the message sent', async ({ browser, fab, screens }) => {
    const id = 'atlas/api';
    const { page, path, post, writes, history, panel, card, openSteer, button, visit, detail, propose, events, brief, images } =
      await open(browser, fab, [[id, 'API review']]);
    const advice = 'I’d do this before the docs change. The regression checks cover the exception.';
    let first;
    // The transcript a chief would leave: advice, then the confirmed call.
    let checkpointed = true;
    await page.route('**' + path + '*', async route => {
      const response = await route.fetch();
      const json = await response.json();
      if (checkpointed && json.proposals.length > 0) {
        json.messages.push({ role: 'ASSISTANT', text: advice, blocks: [{ kind: 'TEXT', text: advice },
          { kind: 'TOOL_CALL', toolName: 'proposeSteer', callId: 'steer', activity: { proposal: json.proposals[0].version } }] });
      }
      await route.fulfill({ response, json });
    });
    await visit();
    await history.getByText('Propose the steer first.').waitFor();
    first = await propose(id, steer, { images: [{ ...images[0], caption: 'Names under review' }] });

    // Live: the complete message, where it goes and what sending does.
    await card(id).waitFor();
    await expect(card(id).locator('.draft-head')).toContainText('/atlas/api');
    await expect(card(id).locator('.draft-bar')).toContainText('Steer');
    const message = card(id).locator('.steer-message');
    await expect(message.locator('pre')).toContainText('messages(includeCompacted: Boolean = false)');
    await expect(message.locator('table tr')).toHaveCount(3);
    await expect(message).toContainText('Old names are gone from the generated clients.');
    await expect(message.locator('img')).toHaveCount(1);
    await expect(message).not.toContainText('before the docs change');
    await expect(card(id).locator('.steer-target')).toContainText('API review');
    await expect(card(id).locator('.steer-target')).toContainText('Build');
    await expect(card(id).locator('.steer-target .icon')).toHaveCount(1);
    await expect(card(id).locator('.steer-effect')).toHaveText('Send adds this to the brief and passes it to the builder.');
    await expect(button(id, 'Send steer')).toBeEnabled();
    const mention = history.locator('.chat-ref');
    await expect(history.locator('.chat-message .chat-ref')).toHaveCount(1);
    await expect(mention).toContainText('Proposed');
    await expect(panel.locator('.review-row')).toHaveCount(1);
    await shots(page, screens, 'proposed');

    // The owner's edit, then the chief's clarification on top of it.
    await button(id, 'Edit').click();
    const box = card(id).getByLabel('Message');
    assert.equal(await box.inputValue(), steer);
    assert.equal(await button(id, 'Send steer').count(), 0, 'nothing hidden can be sent while editing');
    const edited = steer.replace('Update this PR in place.', 'Update this PR in place, no second PR.');
    await box.fill(edited);
    await button(id, 'Save draft').click();
    await expect(card(id).locator('.draft-history')).toHaveText('Edited once');
    const [saved] = (await detail()).proposals;
    assert.equal(saved.steer.text, edited);
    const agent = edited.replace('Align `transcript` with it.', 'Align `transcript` with it, on both LLM and Agent.');
    await post(path + '/steers', { turn: 1, version: saved.version, workstream: id, edits: [
      { oldText: 'Align `transcript` with it.', newText: 'Align `transcript` with it, on both LLM and Agent.' }] });
    await expect(message).toContainText('on both LLM and Agent. Update this PR in place, no second PR.');
    await expect(message).toContainText('keep messages(includeCompacted:)');
    await card(id).locator('.draft-changed').getByText('Updated just now: 1 change').click();
    await expect(message.locator('ins.diff')).toContainText('on both LLM and Agent');
    await expect(message.locator('.diff').filter({ hasText: 'no second PR' })).toHaveCount(0);
    await shots(page, screens, 'revised');

    // The call can miss its checkpoint. The draft still has a place, on a
    // phone too, and none of this is a send.
    checkpointed = false;
    await page.reload();
    await button(id, 'Send steer').waitFor();
    await expect(mention).toHaveCount(1);
    await page.setViewportSize({ width: 375, height: 800 });
    assert(await fits(page));
    await shots(page, screens, 'phone');
    await page.locator('#review-bar').click();
    await openSteer(id);
    assert(await fits(page));
    await expect(button(id, 'Send steer')).toBeInViewport();
    await shots(page, screens, 'phone-actions');
    assert.deepEqual(await events(id), []);
    assert.deepEqual(writes, ['/steers/edit']);

    // Two activations before the button repaints.
    await button(id, 'Send steer').evaluate(el => { el.click(); el.click(); });
    const receipt = card(id).locator('.proposal-receipt');
    const [event] = await expect.poll(() => events(id)).toHaveLength(1).then(() => events(id));
    await expect(receipt).toContainText(`Sent to the factory · event ${event.seq}`);
    assert.equal(await receipt.getByRole('link', { name: 'Open workstream →' }).getAttribute('href'), '/ws/' + id);
    assert.equal(event.body.text, agent);
    assert.deepEqual(event.body.images, [{ ...images[0], caption: 'Names under review' }]);
    await expect.poll(() => brief(id)).toBe('Review the API names.\n\nSteer from the owner: ' + agent);
    assert.deepEqual(writes, ['/steers/edit', '/steers/send']);
    assert((await detail()).messages.every(m => m.role !== 'USER' || m.text.startsWith('Adopt the renames')), 'no message to the chief');
    await page.setViewportSize({ width: 1280, height: 1400 });
    await page.reload();
    await expect(mention).toContainText('Sent');
    await expect(panel).toHaveCount(0);
    await mention.click();
    await expect(receipt).toContainText('Sent to the factory');
    await expect(message).toContainText('on both LLM and Agent');
    for (const name of ['Send steer', 'Edit', 'Dismiss']) assert.equal(await button(id, name).count(), 0);
    await shots(page, screens, 'sent');

    // More direction is a new draft beside the old receipt.
    const [sent] = (await detail()).proposals;
    await propose(id, 'Also update the changelog.', { version: sent.version });
    await expect(panel.locator('.review-row')).toHaveCount(2);
    await expect(receipt).toContainText('Sent to the factory');
    await openSteer(id);
    await button(id, 'Send steer').click();
    await expect.poll(async () => (await events(id)).map(e => e.body.text)).toEqual([agent, 'Also update the changelog.']);
  });

  test('two targets, lost replies and competing tabs', async ({ browser, fab }) => {
    const [api, docs] = ['atlas/api', 'atlas/docs'];
    const { page, path, writes, panel, card, openSteer, button, visit, detail, propose, events } =
      await open(browser, fab, [[api, 'API review'], [docs, 'Guides']]);
    const draft = await propose(api, 'Keep the exception.');
    await propose(docs, 'Document the exception.');
    await visit();
    await expect(panel.locator('.review-row')).toHaveCount(2);

    // Dismissing one never sends, nor touches the other.
    await openSteer(docs);
    await button(docs, 'Dismiss').click();
    await expect(card(docs).locator('.proposal-receipt')).toHaveText('Dismissed. Nothing was sent.');
    assert.deepEqual(await events(docs), []);

    // A revision under unsaved words: he can read both, neither is lost.
    await openSteer(api);
    await button(api, 'Edit').click();
    const box = card(api).getByLabel('Message');
    await box.fill('My unsaved words');
    const revised = await propose(api, 'Keep the exception on Agent too.', { version: draft.version });
    await card(api).getByText('The chief changed this while you were editing.').waitFor();
    await button(api, 'Show their change').click();
    await expect(card(api).locator('.draft-theirs ins')).toHaveText('on Agent too');
    await expect(button(api, 'Save mine on top')).toBeEnabled();
    assert.equal(await box.inputValue(), 'My unsaved words');

    // Another tab sends the saved version, and loses the reply.
    const other = await browser.newPage({ baseURL: fab });
    await visit(other);
    let lost = 0;
    await other.route('**/steers/send', async route => {
      await route.fetch();
      lost++;
      await route.abort('connectionreset');
    });
    await button(api, 'Send steer', other).click();
    await expect(card(api, other).locator('.proposal-receipt')).toContainText('Sent to the factory');
    assert.equal(lost, 1);
    // This tab learns of it without dropping what was typed.
    await card(api).getByText('This steer was sent without your unsaved edits.').waitFor();
    assert.equal(await box.inputValue(), 'My unsaved words');
    assert.equal(await button(api, 'Save mine on top').count(), 0);
    const sent = await events(api);
    assert.deepEqual(sent.map(e => e.body.text), ['Keep the exception on Agent too.']);
    // Checking the uncertain version again gives the same receipt.
    const again = await page.request.post(path + '/steers/send', { data: { version: revised.version, workstream: api } });
    assert.equal((await again.json()).steer.event, sent[0].seq);
    assert.equal((await events(api)).length, 1);
    await button(api, 'Discard local edits').click();
    await expect(card(api).locator('.proposal-receipt')).toContainText(`event ${sent[0].seq}`);
    assert.deepEqual(writes, ['/steers/dismiss']);
    assert.equal((await detail()).conversation.pending ?? 0, 0);

    // The request itself fails: say so, keep the draft, and let Send retry.
    await propose(api, 'One more check.', { version: (await detail()).proposals.find(p => p.steer.workstream === api).version });
    await expect(panel.locator('.review-row')).toHaveCount(3);
    await openSteer(api);
    await page.route('**/steers/send', route => route.abort('connectionrefused'), { times: 1 });
    await button(api, 'Send steer').click();
    await card(api).getByText(/^Not confirmed: .* can’t send it twice\.$/).waitFor();
    assert.equal((await events(api)).length, 1);
    await page.waitForTimeout(700); // not the second half of a double-click
    await button(api, 'Send steer').click();
    await expect.poll(async () => (await events(api)).length).toBe(2);
  });
});

test.describe('while the work moves on', () => {
  // The first review stops at a question, so the workstream waits in Gate.
  test.use({ demo: { settle: '100ms', manual: true } });

  test('finishing during review needs a new approval', async ({ browser, fab, screens }) => {
    const api = 'atlas/api';
    const { page, card, button, visit, propose, events, phase, setStages, writes } =
      await open(browser, fab, [[api, 'API review']]);
    await expect.poll(() => phase(api)).toBe('gate');
    await propose(api, 'Keep the exception.');
    await visit();
    await expect(card(api).locator('.steer-effect')).toHaveText('Send adds this to the brief and returns the work from Gate to Build.');
    await expect(button(api, 'Send steer')).toBeEnabled();

    // A click on the old button, before this page has heard: refused.
    let hold = true;
    await page.route('**/proposals?readiness*', async route => hold ? route.fulfill({ json: null }) : route.continue());
    await setStages(api, ['build']);
    await expect.poll(() => phase(api)).toBe('done');
    await button(api, 'Send steer').click();
    await card(api).getByRole('alert').waitFor();
    assert.deepEqual(await events(api), []);
    assert.equal(await phase(api), 'done');
    // Once it has, the reopening button isn't put where Send was.
    hold = false;
    await card(api).getByText('Workstream finished').waitFor();
    assert.equal(await button(api, 'Send steer').count() + await button(api, 'Reopen and steer').count(), 0);
    await button(api, 'Review update').click();
    await expect(card(api).locator('.steer-effect')).toHaveText('This workstream is done. Sending adds this to the brief and reopens it in Build.');
    await expect(card(api).getByRole('alert')).toHaveCount(0);
    await shots(page, screens, 'reopen');
    await button(api, 'Reopen and steer').click();
    await expect(card(api).locator('.proposal-receipt')).toContainText('Sent to the factory');
    assert.deepEqual((await events(api)).map(e => e.body.text), ['Keep the exception.']);
    assert.deepEqual(writes, ['/steers/send', '/steers/send']);
  });
});

test.describe('after the builder stops', () => {
  test.use({ demo: { settle: '1h', manual: true } });

  test('abandoned work can’t be steered', async ({ browser, fab }) => {
    const docs = 'atlas/docs';
    const { card, button, visit, propose, events, phase, stop, abandon } = await open(browser, fab, [[docs, 'Guides']]);
    await propose(docs, 'Document the exception.');
    await visit();
    await stop(docs);
    await expect.poll(() => phase(docs)).toBe('failed');
    await expect(card(docs).locator('.steer-effect')).toHaveText('Send adds this to the brief and resumes Build.');
    await expect(button(docs, 'Send steer')).toBeEnabled();
    await abandon(docs);
    await expect(card(docs).locator('.steer-effect')).toHaveText('This workstream was abandoned and can’t be restarted. This can’t be sent.');
    await expect(button(docs, 'Send steer')).toBeDisabled();
    await button(docs, 'Dismiss').click();
    await expect(card(docs).locator('.proposal-receipt')).toHaveText('Dismissed. Nothing was sent.');
    assert.deepEqual(await events(docs), []);
  });
});
