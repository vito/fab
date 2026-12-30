// Live revisions under the owner's hands, a conversation's model, and what a
// proposal says of its note. The rest is by subject: composer, turns,
// transcript, proposals, proposal-starts, proposal-questions, conversation-*.
import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { expect, test } from '../chat.mjs';

const seen = req => req.url().endsWith('/proposals/seen');

test('keyboard focus stays on its proposal through a live revision', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  const { conversation } = await (await page.request.post('/v1/conversations', {data:{text:'Compare alternatives'}})).json();
  const path = `/v1/conversations/${conversation.id}`;
  await page.request.post(path + '/pause', {data:{}});
  const notes = ['first', 'second'].map(name => ({id:'anchored/' + name, kind:'TASK', text:'Review ' + name}));
  const initial = [];
  for (const note of notes) {
    const response = await page.request.post(path + '/proposals', {data:{turn:1, note}});
    assert(response.ok(), await response.text());
    initial.push(await response.json());
  }
  // Only the transcript is synthetic. The server names the current version in
  // each call, so a line stays with its proposal as the chief replaces it.
  await page.route('**' + path + '*', async route => {
    const response = await route.fetch();
    const detail = await response.json();
    detail.messages.push({role:'ASSISTANT', blocks:initial.map((_, i) => ({
      kind:'TOOL_CALL', toolName:'proposeNote', callId:String(i),
      activity: {proposal: detail.proposals[i].version},
    }))});
    await route.fulfill({response, json:detail});
  });
  const writes = [];
  page.on('request', req => { if (req.method() === 'POST' && !seen(req)) writes.push(req.url()); });
  await page.goto(path.slice(3));
  const panel = page.locator('#review-panel');
  const first = panel.locator('[data-draft="anchored/first"]');
  const accept = first.getByRole('button', {name:'Accept', exact:true});
  await accept.focus();
  await expect(page.locator('.chat-ref')).toHaveText([/^first/, /^second/]);
  const proposed = await page.request.post(path + '/proposals', {data:{turn:1, version:initial[0].version,
    note:{...notes[0], text:'Revised first'}}});
  assert(proposed.ok(), await proposed.text());
  await first.locator('.markdown').getByText('Revised first').waitFor();
  await expect(accept).toBeFocused();
  await expect(first).toHaveAttribute('data-fresh', 'false');
  const proposals = async () => (await page.request.get(path + '/proposals')).json();
  const states = async () => (await proposals()).map(p => p.state);
  assert.deepEqual(await states(), ['pending', 'pending']);
  assert.deepEqual(writes, []);
  // Both calls still lead to what they made, though one was replaced since.
  await expect(page.locator('.chat-ref')).toHaveText([/^first/, /^second/]);

  await page.keyboard.press('Enter');
  await first.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  assert.deepEqual(await states(), ['accepted', 'pending']);
  // The key that accepted it isn't on another decision now.
  await page.keyboard.press('Enter');
  await panel.getByRole('button', {name:'Next', exact:true}).press('Enter');
  await panel.locator('[data-draft="anchored/second"]').getByRole('button', {name:'Dismiss'}).press('Enter');
  await expect(panel.locator('.proposal-receipt')).toContainText('Dismissed');
  assert.deepEqual(await states(), ['accepted', 'dismissed']);
  const [saved] = await proposals();
  assert.equal(saved.acceptedFrom, (await proposed.json()).version);
  assert.equal(saved.note.text, 'Revised first');
});

test('a live move and text revision share one versioned review', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  const post = async (url, data) => {
    const r = await page.request.post(url, { data });
    assert(r.ok(), await r.text());
    return r.json();
  };
  const { conversation } = await post('/v1/conversations', { text: 'Share the focus rule' });
  const path = `/v1/conversations/${conversation.id}`;
  const proposals = path + '/proposals';
  await post(path + '/pause', {});
  const id = 'atlas/editor/focus', to = 'atlas/keep-focus';
  const oldText = 'Keep the editor selection stable.', newText = 'Keep keyboard focus stable in live views.';
  const keep = '\n\nApprove the **exact version**.';
  await post('/v1/notes', { id, kind: 'DECISION', text: oldText + keep });
  await post('/v1/notes', { id: id + '/child', kind: 'TASK', text: 'Examples' });
  await post('/v1/notes', { id: 'atlas/inbox', kind: 'TASK', text: 'Inbox', context: [id] });
  const move = await post(proposals, { turn: 1, note: { id }, operation: 'move', to, reason: 'Applies to the inbox too.' });
  await page.goto(path.slice(3));
  const card = page.locator('#review-panel .draft');
  const button = name => card.getByRole('button', { name, exact: true });
  await button('Accept move').focus();
  await post(proposals, { turn: 1, note: { id }, version: move.version, edits: [{oldText, newText}] });
  await button('Move and revise').waitFor();
  await expect(button('Accept move')).toHaveCount(0);
  await button('Edit').click();
  const editor = card.getByLabel('Note text');
  await expect(editor).toHaveValue(newText + keep);
  const corrected = newText + keep + ' Check reloads.';
  await editor.fill(corrected);
  await button('Save draft').click();
  await button('Move and revise').waitFor();
  await page.reload();
  await button('Move and revise').waitFor();
  await expect(page.locator('.review-row')).toHaveCount(1);
  await expect(card).toHaveText(/Inherited by briefs under \/atlas instead of \/atlas\/editor/, { useInnerText: true });
  await expect(card).toHaveText(/Applies to the inbox too/, { useInnerText: true });
  await expect(card).toHaveText(/\/atlas\/editor\/focus\/child → \/atlas\/keep-focus\/child/, { useInnerText: true });
  await expect(card).toHaveText(/Updates references in \/atlas\/inbox/, { useInnerText: true });
  await expect(card.locator('.markdown strong')).toHaveText('exact version', { useInnerText: true });
  await button('Revision of r1: compare').click();
  await expect(card.locator('del.diff').first()).toContainText('the editor selection');
  await expect(card.locator('ins.diff').last()).toContainText('Check reloads.');
  await button('Back to latest').click();
  const note = async key => (await (await page.request.get('/v1/notes/' + encodeURIComponent(key))).json()).note;
  assert.equal((await note(id)).text, oldText + keep);
  const version = await card.getAttribute('data-version');
  // A tab running the old UI can fetch the exact version but only confirm a plain move.
  const legacy = await page.request.post(proposals + '/accept', {data: {version, operation: 'move', note: {id}}});
  assert.equal(legacy.status(), 409);
  assert.match(await legacy.text(), /reload/);
  assert.equal((await note(id)).text, oldText + keep);
  await button('Move and revise').click();
  const receipt = card.locator('.proposal-receipt a');
  await expect(receipt).toHaveAttribute('href', '#note=' + encodeURIComponent(to));
  await expect(card.locator('.proposal-receipt')).toContainText(`Moved and revised to /${to}`);
  const saved = await (await page.request.get(proposals)).json();
  assert.equal(saved.length, 1);
  assert.equal(saved[0].acceptedFrom, version);
  assert.equal((await note(to)).text, corrected);
  assert.equal((await note(to)).rev, 2);
  assert.deepEqual((await note('atlas/inbox')).context, [to]);
});

function atLatest() {
  const h = document.querySelector('.chat-history');
  return h && h.scrollTop > 0 && h.scrollTop + h.clientHeight >= h.scrollHeight - 1;
}

test('the thread follows new proposals during a review, unless he reads further up', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 } });
  const { conversation } = await (await page.request.post('/v1/conversations', {data:{text:'Compare alternatives.\n\n' + 'Another option.\n\n'.repeat(40)}})).json();
  const path = `/v1/conversations/${conversation.id}`;
  await page.request.post(path + '/pause', {data:{}});
  const propose = async name => {
    const note = {id:'append/' + name, kind:'TASK', text:'Review ' + name + '\n\n' + 'Requirements.\n\n'.repeat(15)};
    const res = await page.request.post(path + '/proposals', {data:{turn:1, note}});
    assert(res.ok(), await res.text());
    await page.locator(`.chat-ref[data-ref="${note.id}"]`).waitFor();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  };
  await page.goto(path.slice(3));
  await propose('first');
  const panel = page.locator('#review-panel');
  const accept = panel.getByRole('button', {name:'Accept', exact:true});
  await page.waitForFunction(atLatest);
  await accept.hover();
  const before = await accept.boundingBox();
  await propose('second');
  await page.waitForFunction(atLatest);
  // The list grew above it, and the button is still under the pointer.
  assert.deepEqual(await accept.boundingBox(), before);
  await accept.click();
  await panel.locator('.proposal-receipt').waitFor();
  const saved = await (await page.request.get(path + '/proposals')).json();
  assert.deepEqual(saved.map(p => p.state), ['accepted', 'pending']);

  const viewport = await page.locator('.chat-history').boundingBox();
  await page.mouse.move(viewport.x + viewport.width / 2, viewport.y + 80);
  await page.mouse.wheel(0, -300);
  const latest = page.getByRole('button', {name:'Latest ↓'});
  await latest.waitFor();
  const top = () => page.locator('.chat-history').evaluate(el => el.scrollTop);
  const reading = await top();
  await propose('third');
  assert.equal(await top(), reading);
  // Nor does opening one from its line move it.
  await latest.click();
  await page.waitForFunction(atLatest);
  await page.locator('.chat-ref[data-ref="append/third"]').click();
  await panel.locator('[data-draft="append/third"]').waitFor();
  await propose('fourth');
  await page.waitForFunction(atLatest);
});

test('a conversation shows, keeps and changes its model', async ({ browser, fab, clock, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 }, colorScheme: 'light' });
  page.setDefaultTimeout(10000);
  const button = name => page.getByRole('button', { name, exact: true });
  const send = button('Send');
  const box = page.getByRole('textbox', { name: 'Message to chief' });
  const heading = page.locator('.chat-heading');
  const trigger = page.locator('.model-trigger');
  const menu = page.locator('model-menu');
  const picker = page.getByRole('combobox', { name: 'Chief model' });
  const effort = page.getByRole('combobox', { name: 'Effort' });
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}.png` });
  };
  const chosen = title => trigger.and(page.getByTitle(title, { exact: true })).waitFor();
  const writes = [];
  page.on('request', r => { if (r.method() === 'POST') writes.push([new URL(r.url()).pathname.split('/').pop(), r.postDataJSON()]); });

  await page.goto('/conversations');
  await expect(trigger).toHaveText(/Default model/, { useInnerText: true });
  await box.fill('Plan the release');
  await send.click();
  await chosen('claude-opus-4-6 via anthropic');
  await heading.getByText('running').waitFor();
  await expect(trigger).toHaveText(/Claude Opus 4\.6\s+Anthropic\s+Default effort/, { useInnerText: true });
  await expect(trigger).toBeDisabled();
  await clock.settle(new URL(page.url()).pathname.split('/').pop());
  await heading.getByText('idle').waitFor();
  await expect(trigger).toBeEnabled();
  assert.deepEqual(writes.splice(0), [['conversations', { text: 'Plan the release' }]]);
  const saved = async () => (await (await page.request.get('/v1' + new URL(page.url()).pathname)).json()).conversation;

  // The catalogue lists this route without a provider. It is still the
  // selected one, with its own levels. The footer must not clip the menu.
  await trigger.click();
  await expect(page.getByRole('option').first()).toHaveText(/Claude Opus 4\.6/, { useInnerText: true });
  await expect(page.getByRole('option').first().locator('.model-provider svg')).toHaveCount(1);
  await expect(effort.locator('option')).toHaveText(['Default', 'None', 'Low', 'Medium', 'High', 'Max']);
  await expect(button('Reset model and effort')).toHaveCount(0);
  assert(await menu.evaluate(el => {
    const r = el.getBoundingClientRect();
    return [[r.left + 20, r.top + 3], [r.right - 20, r.bottom - 3]].every(([x, y]) => el.contains(document.elementFromPoint(x, y)));
  }));
  await page.keyboard.press('Enter'); // the current model: nothing to save
  await menu.waitFor({ state: 'detached' });
  assert.deepEqual(writes, []);

  // Each arrow key is a change. Keep the menu open, save one at a time and
  // finish on the last. No turn can start in between.
  await box.fill('Then the notes');
  await trigger.click();
  const held = Promise.withResolvers();
  await page.route('**/model', async route => { await held.promise; await route.continue(); }, { times: 1 });
  await effort.focus();
  for (const level of ['none', 'low', 'medium']) await effort.selectOption(level);
  assert(await menu.isVisible() && await send.isDisabled());
  await box.evaluate(el => el.form.requestSubmit());
  held.resolve();
  await chosen('claude-opus-4-6 via anthropic · effort: medium');
  assert(await menu.isVisible() && await effort.evaluate(el => el === document.activeElement));
  await expect(send).toBeEnabled();
  const route = { model: 'claude-opus-4-6', provider: 'anthropic' };
  assert.deepEqual(writes.splice(0), [['model', { ...route, effort: 'none' }], ['model', { ...route, effort: 'medium' }]]);
  await effort.selectOption('');
  await chosen('claude-opus-4-6 via anthropic');
  await expect(send).toBeEnabled(); // saved
  assert.equal((await saved()).effort, undefined);
  await effort.selectOption('high');
  await chosen(/effort: high/);
  await expect(send).toBeEnabled();
  writes.length = 0;
  await shot('thread-model');

  // The menu covers Send. A double click must not reach through it.
  const target = await send.boundingBox();
  assert(await menu.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [target.x + 5, target.y + 5]));
  await picker.fill('claude opus 4.6 openrouter');
  await page.locator('model-menu [role=option]:only-child').dblclick();
  await chosen('anthropic/claude-opus-4.6 via openrouter · effort: high');
  await trigger.and(page.locator('[aria-disabled=false]')).waitFor();
  assert.deepEqual(writes.splice(0).map(([path]) => path), ['model']);
  await expect(box).toHaveValue('Then the notes');

  // A refused save keeps the draft and what was really saved.
  await page.route('**/model', r => r.fulfill({ status: 409, json: { error: 'Already busy' } }), { times: 1 });
  await trigger.click();
  await picker.fill('gemini-2.5-flash');
  await picker.press('Enter');
  await page.getByText('Could not change the model: Already busy').waitFor();
  await expect(trigger).toHaveText(/Claude Opus 4\.6\s+OpenRouter\s+High/, { useInnerText: true });
  await expect(box).toHaveValue('Then the notes');

  await page.reload();
  await chosen('anthropic/claude-opus-4.6 via openrouter · effort: high');
  await send.click();
  await heading.getByText('running').waitFor();
  await expect(trigger).toBeDisabled();
  await clock.settle(new URL(page.url()).pathname.split('/').pop());
  await heading.getByText('idle').waitFor();
  const { model, provider, effort: level } = await saved();
  assert.deepEqual({ model, provider, level }, { model: 'anthropic/claude-opus-4.6', provider: 'openrouter', level: 'high' });

  // Not in the catalogue on this route: any level the server would accept.
  await page.request.post('/v1' + new URL(page.url()).pathname + '/model', { data: { model: 'gpt-5.4', provider: 'openai-codex' } });
  await page.reload();
  await chosen('gpt-5.4 via openai-codex');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.setViewportSize({ width: 375, height: 640 });
  await trigger.click();
  await effort.selectOption('max');
  await chosen(/effort: max/);
  const bounds = await menu.boundingBox();
  assert(bounds.x >= 0 && bounds.x + bounds.width <= 375 && bounds.y >= 0 && bounds.y + bounds.height <= 640);
  await shot('thread-model-mobile');
});

test('proposal metadata before approval and in historical snapshots', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  const post = async (path, data) => {
    const res = await page.request.post(path, { data });
    assert(res.ok(), await res.text());
    return res;
  };
  for (const id of ['schedule', 'audit']) await post('/v1/notes', { kind: 'TASK', id, text: id });
  const note = {kind:'TASK', id:'schedule/old', text:'Archive draft'};
  const report = 'initial schedule';
  const manifest = {note, files:[{name:'report.txt', size:report.length, caption:'Original report'}]};
  await post(`/v1/note-uploads/${randomUUID()}`, Buffer.from(JSON.stringify(manifest) + '\n' + report));
  const { conversation } = await (await post('/v1/conversations', {text:'Plan the schedule'})).json();
  const path = `/v1/conversations/${conversation.id}`;
  await post(path + '/pause', {});
  const question = {kind:'QUESTION', id:'schedule/date', text:'Which date?', blockedBy:['audit'], blocking:true, recommended:'Use last week'};
  const { version } = await (await post(path + '/proposals', {turn:1, note:question})).json();
  await post(path + '/proposals', {turn:1, version, note:{...question, recommended:'Use this week'}});
  await post(path + '/proposals', {turn:1, operation:'deletion', note:{id:note.id}, reason:'Old schedule'});
  await page.goto(path.slice(3));
  const panel = page.locator('#review-panel');
  const card = panel.locator('[data-draft="schedule/date"]');
  const later = card.getByText('Save question for later');
  await later.waitFor();
  await expect(card).toHaveText(/Save answer[^]*Blocks this task until answered[^]*Blocked by: audit/, { useInnerText: true });
  await expect(card.locator('fieldset')).toHaveText(/Use this week/, { useInnerText: true });
  await expect(card.getByLabel('Answer', {exact:true})).toHaveValue('');
  await card.getByText('Details', {exact:true}).click();
  await expect(card.locator('.draft-details')).toHaveText(/Use this week/, { useInnerText: true });
  await card.locator('.draft-history').click();
  await card.locator('.draft-version').first().click();
  await expect(card.locator('.draft-fields')).toHaveText(/Recommended\s*Use last week\s*Use this week/, { useInnerText: true });
  await card.getByRole('button', {name:'Back to latest'}).click();
  await later.click();
  await card.locator('.proposal-receipt').getByText('Accepted as r1').waitFor();
  const saved = (await (await page.request.get('/v1/notes/schedule%2Fdate')).json()).note;
  assert.deepEqual(saved.blockedBy, ['audit']);
  assert.equal(saved.recommended, 'Use this week');

  await panel.locator('.review-open').filter({ hasText: 'old' }).click();
  const source = panel.locator('[data-draft="schedule/old"]');
  await source.getByText('Source note').click();
  await source.getByText('Details', {exact:true}).click();
  const file = source.locator('.note-file');
  await expect(file).toHaveText(/report.txt[^]*Original report/, { useInnerText: true });
  await expect(file.locator('a')).toHaveCount(0);
  await page.goto('/notes#note=schedule%2Fold');
  const url = await page.getByRole('link', {name:'Download report.txt'}).getAttribute('href');
  assert.equal(await (await page.request.get(url)).text(), report);
});
