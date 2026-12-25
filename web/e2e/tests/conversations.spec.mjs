// Exercise the real handlers first. Then intercept conversation requests for
// timing and failure cases. One mobile check also delays and expands the board.
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { randomUUID } from 'node:crypto';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// Conversations seeded by fab-dev/testdata/conversation_test.go. Back and
// Forward need the back/forward cache Playwright disables by default.
test.use({
  demo: { settle: '4s', seed: 'conversations' },
  launchOptions: { ignoreDefaultArgs: ['--disable-back-forward-cache'] },
});

test('keyboard focus cannot transfer to another proposal on live revision', async ({ browser, fab }) => {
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
  // Only the transcript is synthetic. The original call loses its current
  // anchor when the chief replaces its draft; the other call stays put.
  await page.route('**' + path, async route => {
    const response = await route.fetch();
    const detail = await response.json();
    detail.messages.push({role:'ASSISTANT', blocks:initial.map(({version}, i) => ({
      kind:'TOOL_CALL', toolName:'proposeNote', callId:String(i),
      activity: detail.proposals[i].version === version ? {proposal:version} : undefined,
    }))});
    await route.fulfill({response, json:detail});
  });
  const writes = [];
  page.on('request', req => { if (req.method() === 'POST') writes.push(req.url()); });
  await page.goto(path.slice(3));
  const first = page.locator('[data-draft="anchored/first"]');
  const second = page.locator('[data-draft="anchored/second"]');
  const accept = first.getByRole('button', {name:'Accept', exact:true});
  await accept.focus();
  assert(await accept.evaluate(el => el === document.activeElement));
  const proposed = await page.request.post(path + '/proposals', {data:{turn:1, version:initial[0].version,
    note:{...notes[0], text:'Revised first'}}});
  assert(proposed.ok(), await proposed.text());
  const reviewUpdate = first.getByText('Review update ↑');
  await reviewUpdate.waitFor();
  await expect(page.locator('.chat-message [data-draft]')).toHaveCount(1);
  await expect(accept).toHaveCount(0);
  assert(!await second.evaluate(el => el.contains(document.activeElement)));
  await page.keyboard.press('Enter');
  const proposals = async () => (await page.request.get(path + '/proposals')).json();
  const states = async () => (await proposals()).map(p => p.state);
  assert.deepEqual(await states(), ['pending', 'pending']);
  assert.deepEqual(writes, []);

  await second.getByRole('button', {name:'Dismiss'}).click();
  await second.locator('.proposal-receipt').waitFor();
  assert.deepEqual(await states(), ['pending', 'dismissed']);
  await reviewUpdate.press('Enter');
  await accept.press('Enter');
  await first.getByRole('link', {name:/Accepted TASK/}).waitFor();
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
  const card = page.locator('.chat-document');
  const button = name => card.getByRole('button', { name, exact: true });
  await button('Accept move').focus();
  await post(proposals, { turn: 1, note: { id }, version: move.version, edits: [{oldText, newText}] });
  await button('Review update ↑').waitFor();
  await expect(button('Move and revise')).toHaveCount(0);
  await button('Review update ↑').click();
  await button('Edit').click();
  const editor = card.getByLabel('Note text');
  await expect(editor).toHaveValue(newText + keep);
  const corrected = newText + keep + ' Check reloads.';
  await editor.fill(corrected);
  await button('Save draft').click();
  await button('Move and revise').waitFor();
  await page.reload();
  await button('Move and revise').waitFor();
  await expect(page.locator('.proposal-ref')).toHaveCount(1);
  await expect(card).toHaveCount(1);
  await expect(card).toHaveText(/Inherited by briefs under \/atlas instead of \/atlas\/editor/, { useInnerText: true });
  await expect(card).toHaveText(/Applies to the inbox too/, { useInnerText: true });
  await expect(card).toHaveText(/\/atlas\/editor\/focus\/child → \/atlas\/keep-focus\/child/, { useInnerText: true });
  await expect(card).toHaveText(/Updates references in \/atlas\/inbox/, { useInnerText: true });
  await expect(card.locator('.proposal-text strong')).toHaveText('exact version', { useInnerText: true });
  await expect(card.locator('.draft-changes')).toHaveText(/− Keep the editor selection stable\./, { useInnerText: true });
  await expect(card.locator('.draft-changes')).toHaveText(/Check reloads\./, { useInnerText: true });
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
  await expect(receipt).toHaveText(/Moved and revised/, { useInnerText: true });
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

test('live follow pauses during review and resumes on return to Latest', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 } });
  const { conversation } = await (await page.request.post('/v1/conversations', {data:{text:'Compare alternatives'}})).json();
  const path = `/v1/conversations/${conversation.id}`;
  await page.request.post(path + '/pause', {data:{}});
  const propose = async name => {
    const note = {id:'append/' + name, kind:'TASK', text:'Review ' + name + '\n\n' + 'Requirements.\n\n'.repeat(15)};
    const res = await page.request.post(path + '/proposals', {data:{turn:1, note}});
    assert(res.ok(), await res.text());
    await page.locator(`[data-draft="${note.id}"]`).waitFor();
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  };
  await page.goto(path.slice(3));
  await propose('first');
  const accept = page.locator('[data-draft="append/first"]').getByRole('button', {name:'Accept', exact:true});
  await page.getByRole('button', {name:'Latest ↓'}).click();
  await accept.hover();
  await propose('second');
  assert(!await page.evaluate(atLatest));
  await accept.click();
  await page.locator('.proposal-receipt').waitFor();
  const saved = await (await page.request.get(path + '/proposals')).json();
  assert.deepEqual(saved.map(p => p.state), ['accepted', 'pending']);
  await page.getByRole('button', {name:'Latest ↓'}).click();
  const next = page.locator('[data-draft="append/second"]').getByRole('button', {name:'Accept', exact:true});
  await page.mouse.move(0, 0);
  await next.focus();
  await propose('third');
  assert(await next.evaluate(el => el === document.activeElement));
  assert(!await page.evaluate(atLatest));
  await page.getByRole('button', {name:'Latest ↓'}).click();
  await page.waitForFunction(atLatest);

  // Scrolling away from a reference jump and back to the end opts into
  // following again, even though the old navigation target retains focus.
  await page.locator('.proposal-ref').first().press('Enter');
  const heading = page.locator('[data-draft="append/second"] .draft-heading:focus');
  await heading.waitFor();
  const viewport = await page.locator('.chat-history').boundingBox();
  await page.mouse.move(viewport.x + viewport.width - 100, viewport.y + 80);
  await page.mouse.wheel(0, 5000);
  await page.waitForFunction(atLatest);
  assert(await heading.evaluate(el => el.getBoundingClientRect().bottom < el.closest('.chat-history').getBoundingClientRect().top));
  await propose('fourth');
  assert(await page.evaluate(atLatest));
});

test('a conversation shows, keeps and changes its model', async ({ browser, fab, screens }) => {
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
  const writes = [];
  page.on('request', r => { if (r.method() === 'POST') writes.push([new URL(r.url()).pathname.split('/').pop(), r.postDataJSON()]); });

  await page.goto('/conversations');
  await expect(trigger).toHaveText(/Default model/, { useInnerText: true });
  await box.fill('Plan the release');
  await send.click();
  await heading.getByText('claude-opus-4-6 via anthropic', { exact: true }).waitFor();
  await heading.getByText('running').waitFor();
  await expect(trigger).toHaveText(/Claude Opus 4\.6\s+Anthropic\s+Default effort/, { useInnerText: true });
  await expect(trigger).toBeDisabled();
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
  await heading.getByText('claude-opus-4-6 via anthropic · effort: medium', { exact: true }).waitFor();
  assert(await menu.isVisible() && await effort.evaluate(el => el === document.activeElement));
  await expect(send).toBeEnabled();
  const route = { model: 'claude-opus-4-6', provider: 'anthropic' };
  assert.deepEqual(writes.splice(0), [['model', { ...route, effort: 'none' }], ['model', { ...route, effort: 'medium' }]]);
  await effort.selectOption('');
  await heading.getByText('claude-opus-4-6 via anthropic', { exact: true }).waitFor();
  assert.equal((await saved()).effort, undefined);
  await effort.selectOption('high');
  await heading.getByText(/effort: high/).waitFor();
  writes.length = 0;
  await shot('thread-model');

  // The menu covers Send. A double click must not reach through it.
  const target = await send.boundingBox();
  assert(await menu.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [target.x + 5, target.y + 5]));
  await picker.fill('claude opus 4.6 openrouter');
  await page.locator('model-menu [role=option]:only-child').dblclick();
  await heading.getByText('anthropic/claude-opus-4.6 via openrouter · effort: high', { exact: true }).waitFor();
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
  await heading.getByText('anthropic/claude-opus-4.6 via openrouter · effort: high', { exact: true }).waitFor();
  await send.click();
  await heading.getByText('running').waitFor();
  await expect(trigger).toBeDisabled();
  await heading.getByText('idle').waitFor();
  const { model, provider, effort: level } = await saved();
  assert.deepEqual({ model, provider, level }, { model: 'anthropic/claude-opus-4.6', provider: 'openrouter', level: 'high' });

  // Not in the catalogue on this route: any level the server would accept.
  await page.request.post('/v1' + new URL(page.url()).pathname + '/model', { data: { model: 'gpt-5.4', provider: 'openai-codex' } });
  await page.reload();
  await heading.getByText('gpt-5.4 via openai-codex', { exact: true }).waitFor();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.setViewportSize({ width: 375, height: 640 });
  await trigger.click();
  await effort.selectOption('max');
  await heading.getByText(/effort: max/).waitFor({ state: 'attached' });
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
  const card = page.locator('[data-draft="schedule/date"]');
  const later = card.getByText('Save question for later');
  await later.waitFor();
  await expect(card).toHaveText(/Blocked by: audit[^]*Save answer[^]*Blocks this task until answered/, { useInnerText: true });
  await expect(card.locator('fieldset')).toHaveText(/Use this week/, { useInnerText: true });
  await expect(card.getByLabel('Answer', {exact:true})).toHaveValue('');
  await card.getByText('Details', {exact:true}).click();
  const details = card.locator('.draft-details');
  await expect(details).toHaveText(/Use this week/, { useInnerText: true });
  await details.getByText('Previous draft').click();
  await expect(details).toHaveText(/Use last week/, { useInnerText: true });
  await later.click();
  await card.getByRole('link', {name:/Accepted QUESTION/}).waitFor();
  const saved = (await (await page.request.get('/v1/notes/schedule%2Fdate')).json()).note;
  assert.deepEqual(saved.blockedBy, ['audit']);
  assert.equal(saved.recommended, 'Use this week');

  const source = page.locator('[data-draft="schedule/old"]');
  await source.getByText('Source note').click();
  const file = source.locator('.note-file');
  await expect(file).toHaveText(/report.txt[^]*Original report/, { useInnerText: true });
  await expect(file.locator('a')).toHaveCount(0);
  await page.goto('/notes#note=schedule%2Fold');
  const url = await page.getByRole('link', {name:'Download report.txt'}).getAttribute('href');
  assert.equal(await (await page.request.get(url)).text(), report);
});

test('conversation handlers and HTTP edge cases', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 }, colorScheme: 'light' });
  page.setDefaultTimeout(10000);
  const errors = [], writes = [], otherWrites = [], reads = [];
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args);
        if (this.url.endsWith('/live')) window.reply = this;
        else window.feed = this;
      }
    };
  });
  page.on('pageerror', e => errors.push(e.message));
  page.on('request', r => {
    if (r.method() !== 'GET' && !r.url().includes('/v1/conversations')) otherWrites.push(r.url());
  });
  const visit = path => page.goto(path, { waitUntil: 'domcontentloaded' });
  const reload = () => page.reload({ waitUntil: 'domcontentloaded' });
  const box = page.getByRole('textbox', { name: 'Message to chief' });
  const button = name => page.getByRole('button', { name, exact: true });
  const send = button('Send');
  const upload = page.locator('.chat-composer .private-upload');
  const checkFooter = async action => {
    await expect(upload).toHaveText('');
    await expect(upload.locator('svg')).toBeVisible();
    await expect(upload.locator('input')).toHaveAttribute('aria-label', 'Attach or paste PNG/JPEG');
    const field = await box.boundingBox();
    const label = await upload.boundingBox();
    const control = await action.boundingBox();
    assert(label.y >= field.y + field.height && label.x === field.x);
    assert(Math.abs(control.x + control.width - field.x - field.width) < 1);
    assert(label.x + label.width < control.x || label.y + label.height < control.y);
  };
  const link = id => page.locator(`.chat-link[href="/conversations/${id}"]`);
  const history = page.locator('.chat-history');
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow: ${name}`);
    await page.screenshot({ path: `${screens}/${name}.png` });
  };
  // No routes installed: these requests go to the demo's real database.
  const posts = [];
  const capture = req => {
    if (req.method() !== 'GET') posts.push(new URL(req.url()).pathname);
  };
  page.on('request', capture);
  const api = '/v1/conversations';
  const saved = 'How is the export going?';
  const fresh = 'What needs attention today?';
  await visit('/conversations?kind=note&ref=atlas%2Forders');
  assert.match(await box.inputValue(), /note \/atlas\/orders/);
  await box.fill('Inspect the orders note');
  await reload();
  await expect(box).toHaveValue('Inspect the orders note');
  await page.getByRole('link', { name: 'New', exact: true }).click();
  await page.waitForURL('/conversations');
  await page.locator('.chat-link').getByText(saved).waitFor();
  assert.deepEqual(posts, []);
  await shot('demo-new');

  // Real current notes: prefer the basename to an earlier parent hit, and
  // distinguish identical basenames by path and title. Don't offer namespaces.
  for (const [id, text] of [
    ['alpha/conver/check', 'Check the inputs'],
    ['atlas/gate/convergence', 'Review changes since the last round'],
    ['billing/gate/convergence', 'Reconcile account totals'],
    ['atlas/go.mod', 'Dependency versions'],
  ]) {
    const note = await page.request.post('/v1/notes', { data: { id, text, kind: 'DECISION' } });
    assert.equal(note.status(), 201);
  }
  const paths = page.getByRole('listbox', { name: 'Note paths' });
  const selectedPath = paths.getByRole('option', { selected: true });
  const noPaths = () => paths.waitFor({ state: 'detached' });
  const partialPath = page.locator('.note-mirror .chat-object');
  const pathStyle = el => [getComputedStyle(el).color, getComputedStyle(el).textDecorationLine];
  async function checkInline(token) {
    await paths.waitFor();
    await expect(partialPath).toHaveText(token);
    assert.deepEqual(await partialPath.evaluate(pathStyle), await selectedPath.locator('.chat-object').evaluate(pathStyle));
    await expect(paths).not.toHaveText(/\b(DECISION|TASK|QUESTION)\b/, { useInnerText: true });
    const line = await partialPath.boundingBox(), list = await paths.boundingBox();
    assert(list.x <= line.x && line.x <= list.x + list.width);
    assert(Math.min(Math.abs(line.y - list.y - list.height), Math.abs(list.y - line.y - line.height)) < 10);
    assert(list.x >= 0 && list.x + list.width <= page.viewportSize().width);
  }
  await box.fill('/');
  await paths.waitFor();
  await expect(paths.getByText('/alpha/conver', { exact: true })).toHaveCount(0);
  await box.pressSequentially('conver');
  await expect(selectedPath).toHaveText(/\/atlas\/gate\/convergence[\s\S]*Review changes/, { useInnerText: true });
  await box.press('ArrowDown');
  await expect(selectedPath).toHaveText(/\/billing\/gate\/convergence[\s\S]*Reconcile account/, { useInnerText: true });
  await checkInline('/conver');
  await shot('note-paths');
  await box.press('Escape');
  await noPaths();
  await box.press('Enter');
  await expect(box).toHaveValue('/conver\n');
  const scopeReads = [];
  const trackScopes = req => {
    if (new URL(req.url()).pathname === '/v1/scopes') scopeReads.push(req);
  };
  page.on('request', trackScopes);
  await box.pressSequentially('/go');
  await paths.getByText('/atlas/go.mod').waitFor();
  await box.press('.');
  await noPaths();
  await box.pressSequentially('mod');
  await paths.getByText('/atlas/go.mod').waitFor();
  assert.equal(scopeReads.length, 1);
  await box.press('Enter');
  await noPaths();
  await box.press('.');
  await expect(box).toHaveValue('/conver\n/atlas/go.mod.');
  await noPaths();
  assert.equal(scopeReads.length, 1, 'punctuation after completion must not start a lookup');
  for (const literal of ['https://example.org/conver', '//example.org/conver', 'a/conver', '1/2',
                         'https://example.org?q=(/conver', 'See //example.org?q=(/conver']) {
    await box.fill(literal);
    await noPaths();
    await box.press('Enter');
    await expect(box).toHaveValue(literal + '\n');
  }
  page.off('request', trackScopes);
  assert.equal(scopeReads.length, 1, 'literal URLs must not start a lookup');
  await box.fill('Literal /conver');
  await paths.waitFor();
  await box.press('Home');
  await box.press('Enter');
  await expect(box).toHaveValue('\nLiteral /conver');
  const beforePath = 'Check /atlas/import first.\nThen 🔎 (';
  const afterPath = '). Keep this suffix.';
  await box.fill(beforePath + 'obsolete' + afterPath);
  await box.evaluate((el, n) => el.setSelectionRange(n, n), beforePath.length);
  await box.pressSequentially('/bill/verg');
  await selectedPath.getByText('/billing/gate/convergence').waitFor();
  await expect(paths.getByRole('option')).toHaveCount(1);
  await box.press('Enter');
  await noPaths();
  const completed = beforePath + '/billing/gate/convergence';
  await expect(box).toHaveValue(completed + afterPath);
  assert(await box.evaluate(el => el === document.activeElement));
  const checkDraft = async expected => {
    await expect(box).toHaveValue(expected);
    await page.waitForFunction(body => JSON.parse(sessionStorage.getItem('fab-conversation-drafts'))['/conversations'].body === body, expected);
  };
  await box.press('Control+z');
  await checkDraft(beforePath + '/bill/vergobsolete' + afterPath);
  await box.press('Control+y');
  await checkDraft(completed + afterPath);
  await noPaths();
  await page.keyboard.type(' now');
  await checkDraft(completed + ' now' + afterPath);
  await reload();
  await expect(box).toHaveValue(completed + ' now' + afterPath);

  // Pasting an image moves the field even though the viewport hasn't changed.
  const previewPNG = {
    name: 'preview.png', mimeType: 'image/png',
    buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64'),
  };
  const pastePNG = () => box.evaluate((el, bytes) => {
    const clipboardData = new DataTransfer();
    clipboardData.items.add(new File([new Uint8Array(bytes)], 'paste.png', {type: 'image/png'}));
    el.dispatchEvent(new ClipboardEvent('paste', {bubbles: true, clipboardData}));
  }, [...previewPNG.buffer]);
  const thumb = page.locator('.chat-composer .private-thumb');
  await box.fill('Look at /');
  await paths.waitFor();
  const beforePaste = await partialPath.boundingBox();
  await pastePNG();
  await thumb.waitFor();
  assert((await partialPath.boundingBox()).y > beforePaste.y);
  await checkInline('/');
  await thumb.click();
  await thumb.waitFor({ state: 'detached' });

  // Put the second suggestion over Send. Its removal after the first click
  // must not let the second click through to the exposed button.
  const widePrefix = 'W'.repeat(34) + ' ';
  await box.fill(widePrefix + '/conver');
  const secondOption = paths.getByRole('option').nth(1);
  await secondOption.waitFor();
  const sendRect = await send.boundingBox(), optionRect = await secondOption.boundingBox();
  const x = sendRect.x + sendRect.width / 2;
  const y = (Math.max(sendRect.y, optionRect.y) + Math.min(sendRect.y + sendRect.height, optionRect.y + optionRect.height)) / 2;
  assert(x > optionRect.x && x < optionRect.x + optionRect.width && y > sendRect.y && y < sendRect.y + sendRect.height);
  assert(y > optionRect.y && y < optionRect.y + optionRect.height);
  await page.mouse.dblclick(x, y, { delay: 75 });
  await noPaths();
  assert(await send.evaluate((el, [x,y]) => el.contains(document.elementFromPoint(x,y)), [x,y]));
  await checkDraft(widePrefix + '/billing/gate/convergence');
  await box.clear();

  // A finger can travel farther than the mouse proximity guard between taps.
  const touch = await browser.newPage({ viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  touch.on('request', capture);
  await touch.goto(page.url(), { waitUntil: 'domcontentloaded' });
  const touchBox = touch.locator('.chat-composer textarea');
  await touchBox.fill('Look at /');
  await touch.locator('#note-options').waitFor();
  await touch.evaluate(() => document.fonts.ready);
  const touchSend = touch.getByRole('button', { name: 'Send', exact: true });
  const rect = await touchSend.boundingBox();
  const tx = rect.x + rect.width / 2, ty = rect.y + rect.height / 2;
  await touch.touchscreen.tap(tx, ty);
  await touch.waitForTimeout(100);
  assert(await touchSend.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [tx + 14, ty]));
  await touch.evaluate(() => document.addEventListener('submit', () => { window.submitted = true; }, true));
  await touch.touchscreen.tap(tx + 14, ty);
  assert.equal(await touch.evaluate(() => !!window.submitted), false);
  assert.match(await touchBox.inputValue(), /^Look at \/.+/);

  // A lost reply must leave the warning uncovered, even if a repeated
  // Ctrl+Enter reaches the filter before the busy render removes it.
  touch.off('request', capture);
  await touch.setViewportSize({ width: 420, height: 640 });
  let attempts = 0;
  await touch.route('**/v1/conversations', route => {
    if (route.request().method() !== 'POST') return route.continue();
    attempts++;
    return route.abort();
  });
  await touchBox.fill('Check history first');
  await touch.locator('.model-trigger').press('Enter');
  const searchModel = touch.getByRole('combobox', { name: 'Chief model' });
  await searchModel.fill('gemini');
  await searchModel.evaluate(el => {
    for (const repeat of [false, true]) {
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, repeat, bubbles: true, cancelable: true }));
    }
  });
  const unknown = touch.getByText(/Outcome unknown/);
  await unknown.waitFor();
  assert.equal(attempts, 1);
  await expect(searchModel).toHaveCount(0);
  assert(await unknown.evaluate(el => {
    const r = el.getBoundingClientRect();
    return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
  }));
  await expect(touchBox).toHaveValue('Check history first');
  await touch.close();

  // Keep the last keyboard choice visible as the viewport shortens.
  await page.setViewportSize({ width: 375, height: 640 });
  await box.fill('See /');
  await paths.waitFor();
  await box.press('ArrowUp');
  const lastPath = await paths.getByRole('option').last().getAttribute('data-path');
  await expect(selectedPath).toHaveAttribute('data-path', lastPath);
  await page.setViewportSize({ width: 375, height: 360 });
  await page.waitForFunction(() => {
    const list = document.querySelector('#note-options');
    const bounds = list.getBoundingClientRect();
    const item = list.querySelector('[aria-selected=true]').getBoundingClientRect();
    return bounds.height < 110 && item.top >= bounds.top && item.bottom <= bounds.bottom;
  });
  await box.press('Enter');
  await expect(box).toHaveValue('See ' + lastPath);
  await box.clear();
  await page.setViewportSize({ width: 1280, height: 840 });
  assert.deepEqual(posts, []);
  console.log('✔ slash lookup, basename ranking, segment narrowing, Escape, literals and in-place draft insertion');

  // No transcript has been loaded yet. Search the saved dialogue, then
  // open matches in paired activity without losing the result list.
  const search = page.getByRole('searchbox', { name: 'Search conversations' });
  const include = page.getByLabel('Include tools and reasoning');
  const hits = page.locator('.chat-results button.chat-link');
  const match = page.locator('#chat-match');
  const focused = async selector => page.waitForSelector(`${selector}:focus`);
  await search.fill('existing orders');
  await hits.getByText('Chief').click();
  await focused('#chat-match');
  await expect(match).toHaveText('existing orders');
  await expect(hits).toHaveText(/before imports\?/, { useInnerText: true });
  await shot('search-dialogue');
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('existing orders');
  await search.fill('totals');
  await page.getByText('No matches.', { exact: true }).waitFor();
  await include.check();
  await hits.getByText('Tool result').click();
  await focused('#chat-match');
  await expect(history.locator('.chat-activity[open] .chat-detail[open] summary')).toHaveText('brief', { useInnerText: true });
  await expect(match).toHaveText('totals');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('search-result');
  await page.setViewportSize({ width: 375, height: 812 });
  await hits.getByText('Reasoning').click();
  await focused('.reasoning[open] #chat-match');
  await shot('search-mobile');
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(include).toBeChecked();
  await expect(search).toHaveValue('totals');
  await search.fill('workstream');
  await hits.getByText('Tool call · Arguments').click();
  await focused('.chat-detail[open] #chat-match');
  await expect(match).toHaveText('workstream');
  await search.fill('events');
  await hits.getByText('Tool call', { exact: true }).click();
  await focused('.chat-detail[open] summary #chat-match');
  await include.uncheck();
  await search.fill('the export going');
  await hits.getByText('Title').click();
  await focused('h1 #chat-match');
  await hits.getByText('You').click();
  await focused('.mine #chat-match');
  await search.clear();
  await page.emulateMedia({ colorScheme: 'light' });
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.getByRole('link', { name: 'New', exact: true }).click();
  await page.waitForURL('/conversations');
  await page.locator('.chat-new textarea').waitFor();
  assert.deepEqual(posts, []);
  console.log('✔ search: saved dialogue, nested result, reasoning, arguments, tool name, title and input; return on mobile');

  const height = field => field.evaluate(el => el.clientHeight);
  const checkGrowth = async field => {
    await field.fill('one');
    const short = await height(field);
    await field.press('Enter');
    await field.pressSequentially('two');
    await field.press('Enter');
    await expect(field).toHaveValue('one\ntwo\n');
    assert(await height(field) > short);
    await field.press('Control+a');
    await field.press('Backspace');
    assert.equal(await height(field), short);
  };
  await checkGrowth(box);
  await box.press('Control+Enter'); // blank
  const wrapped = 'Next milestone and date. '.repeat(9);
  await box.fill(wrapped);
  const desktopHeight = await height(box);
  await page.setViewportSize({ width: 375, height: 640 });
  const mobileHeight = await height(box);
  assert(mobileHeight > desktopHeight);
  await reload();
  await expect(box).toHaveValue(wrapped);
  await page.evaluate(() => document.fonts.ready);
  assert.equal(await height(box), mobileHeight);
  const trigger = page.getByRole('button', { name: /^Chief model and effort/ });
  const picker = page.getByRole('combobox', { name: 'Chief model' });
  const effort = page.getByRole('combobox', { name: 'Effort' });
  const checkPicker = async () => {
    await checkFooter(send);
    const card = await page.locator('.chat-new .card').boundingBox();
    const modelBox = await trigger.boundingBox();
    assert(modelBox.y > card.y + card.height && modelBox.height <= 36);
    assert(Math.abs(modelBox.x + modelBox.width - card.x - card.width) < 1);
    assert(!await picker.isVisible() && !await effort.isVisible());
  };
  await checkPicker();
  await trigger.click();
  const menu = await page.getByRole('dialog', { name: 'Chief model and effort' }).boundingBox();
  assert(menu.x >= 0 && menu.x + menu.width <= 375 && menu.y >= 0 && menu.y + menu.height <= 640);
  await picker.press('Tab');
  assert(await effort.evaluate(el => el === document.activeElement));
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await expect(effort).toHaveValue('minimal');
  await button('Reset model and effort').click();
  await page.setViewportSize({ width: 1280, height: 840 });
  await checkPicker();

  // An older tab may restore an effort the current catalog doesn't allow.
  // Don't offer new levels while loading or silently send a hidden value.
  await page.evaluate(() => {
    const key = 'fab-conversation-drafts';
    const drafts = JSON.parse(sessionStorage.getItem(key));
    drafts['/conversations'].choice = { model: 'gpt-4.1', provider: '', effort: 'high' };
    sessionStorage.setItem(key, JSON.stringify(drafts));
  });
  let releaseCatalog;
  const delayedCatalog = new Promise(resolve => { releaseCatalog = resolve; });
  await page.route('**/v1/models', async route => { await delayedCatalog; await route.continue(); }, { times: 1 });
  await reload();
  await trigger.click();
  await expect(effort).toBeDisabled();
  await expect(effort).toHaveValue('high');
  releaseCatalog();
  await page.getByText(/doesn’t support the saved effort/).waitFor();
  await expect(send).toBeDisabled();
  await picker.press('Control+Enter');
  await effort.selectOption('');
  await expect(send).toBeEnabled();
  await expect(effort).toBeDisabled();
  await button('Reset model and effort').click();
  await box.fill(fresh);
  const [homeTab] = await Promise.all([
    page.context().waitForEvent('page'), page.locator('.chat-new a[href="/"]').press('Control+Enter'),
  ]);
  await homeTab.waitForURL(`${fab}/`);
  await homeTab.close();
  assert.deepEqual(posts, []);

  // On a short viewport a filtered result sits over the message field.
  // Immediately click through its old footprint and start typing.
  await page.setViewportSize({ width: 1280, height: 720 });
  await box.clear();
  // Reopening and choosing another provider in the same spot is safe too.
  for (const provider of ['github-copilot', 'openai-codex']) {
    await trigger.click();
    await picker.fill(`gpt-5.3-codex ${provider}`);
    await page.locator('model-menu [role=option]:only-child').click();
    await expect(trigger).toHaveAttribute('title', `gpt-5.3-codex via ${provider}`);
    await box.click();
    await page.keyboard.type('Draft');
    await expect(box).toHaveValue('Draft');
    await box.clear();
  }
  await box.fill(fresh);

  // Reset sits over Send. The second click must not start a conversation
  // when the menu vanishes after the first.
  await trigger.click();
  await effort.selectOption('high');
  const resetPicker = button('Reset model and effort');
  const resetRect = await resetPicker.boundingBox();
  // WebKit reports two taps as independent clicks (detail 1). Drift
  // farther than the proximity guard, to the first pixel row of Reset.
  const resetX = resetRect.x + resetRect.width / 2, resetY = resetRect.y + resetRect.height / 2;
  const edgeY = Math.floor(resetRect.y);
  assert(resetRect.width > 14);
  await page.mouse.click(resetX + 7, resetY);
  await picker.waitFor({ state: 'hidden' });
  await page.waitForTimeout(100);
  assert(await send.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [resetX - 7, edgeY]));
  await page.mouse.click(resetX - 7, edgeY);
  await expect(page.locator('.chat-composer textarea:disabled')).toHaveCount(0);
  await expect(box).toHaveValue(fresh);
  assert.deepEqual(posts, []);
  await page.setViewportSize({ width: 1280, height: 840 });
  await box.press('Control+Enter');
  await button('Interrupt').waitFor();
  await shot('interrupt-running');
  await box.fill('Include the sales totals.');
  await send.waitFor();
  await shot('interrupt-draft');
  await box.clear();
  await button('Interrupt').waitFor();
  await page.setViewportSize({ width: 320, height: 568 });
  await checkFooter(button('Interrupt'));
  await button('Interrupt').click();
  await page.setViewportSize({ width: 1280, height: 840 });
  await button('Resume').waitFor();
  const id = new URL(page.url()).pathname.split('/').pop();
  await checkGrowth(box);
  await page.setViewportSize({ width: 375, height: 640 });
  await box.fill('a line\n'.repeat(60));
  await box.press('Control+a');
  await box.press('Control+x');
  await box.press('Control+v');
  await expect(box).toHaveValue('a line\n'.repeat(60));
  await page.waitForFunction(() => {
    const el = document.querySelector('.chat-composer textarea');
    // Chromium can leave a few pixels of leading below the visible caret.
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 8;
  });
  await box.pressSequentially('Review /conver');
  await checkInline('/conver');
  assert.equal(await page.locator('.note-mirror').evaluate(el => el.scrollTop), await box.evaluate(el => el.scrollTop));
  await box.evaluate(el => { el.scrollTop = 0; });
  await partialPath.waitFor({ state: 'detached' });
  await box.press('ArrowUp');
  assert(await box.evaluate(el => el.selectionStart < el.value.length && el.scrollTop > 0));
  const inFooter = el => el.getBoundingClientRect().bottom <= el.closest('.chat-foot').getBoundingClientRect().bottom;
  assert(await send.evaluate(inFooter));
  // A draft with images can't queue. Don't strand the paused turn behind
  // a disabled Send, even with a full textarea and a narrow viewport.
  await checkFooter(send);
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), upload.click()]);
  await chooser.setFiles(previewPNG);
  await button('Resume').waitFor();
  assert(await button('Resume').evaluate(inFooter));
  await page.setViewportSize({ width: 320, height: 568 });
  await checkFooter(button('Resume'));
  assert(await button('Resume').evaluate(inFooter));
  await page.locator('.chat-composer .private-thumb').click();
  await send.waitFor();
  // A pasted image lowers the reply height cap. Unlike deliberate scrolling,
  // that resize must keep both the focused line and completion visible.
  await box.fill('hello\n'.repeat(25) + '/conver');
  await checkInline('/conver');
  const beforeShrink = await box.boundingBox();
  await pastePNG();
  await thumb.waitFor();
  await checkInline('/conver');
  const afterShrink = await box.boundingBox(), anchor = await partialPath.boundingBox();
  assert(afterShrink.height < beforeShrink.height);
  assert(anchor.y >= afterShrink.y && anchor.y + anchor.height <= afterShrink.y + afterShrink.height + 1);
  await box.press('Enter');
  await expect(box).toHaveValue('hello\n'.repeat(25) + '/atlas/gate/convergence');
  await thumb.click();
  await send.waitFor();
  // Two pastes in one event loop turn: the second arrives before FileReader completes.
  let pasteWarning;
  page.once('dialog', async dialog => {
    pasteWarning = dialog.message();
    await dialog.dismiss();
  });
  await box.evaluate(el => {
    const clipboardData = new DataTransfer();
    clipboardData.items.add(new File(['preview'], 'paste.png', {type: 'image/png'}));
    for (let i = 0; i < 2; i++) {
      el.dispatchEvent(new ClipboardEvent('paste', {bubbles: true, clipboardData}));
    }
  });
  assert.match(pasteWarning, /paste again/i);
  await page.locator('.chat-composer .private-thumb').click();
  await send.waitFor();
  await page.setViewportSize({ width: 1280, height: 840 });
  const queued = page.waitForRequest(r => r.url().endsWith(`/${id}/messages`) && r.method() === 'POST');
  await box.fill('Focus on the export.');
  await expect(send).toBeEnabled();
  await box.press('Control+Enter');
  assert.equal((await queued).postDataJSON().pausedTurn, 1);
  await history.getByText('You · #1 · Pending').waitFor();
  // Complete by pointer while paused. Only Send may queue this follow-up;
  // after confirmation follow its exact path through Related and Discussions.
  await box.fill('Check the CSV totals too for /imp');
  await checkInline('/imp');
  const draftStyle = await partialPath.evaluate(pathStyle);
  await paths.getByText('/atlas/import').click();
  await noPaths();
  assert(await box.evaluate(el => el === document.activeElement));
  await page.keyboard.type('.');
  await expect(box).toHaveValue('Check the CSV totals too for /atlas/import.');
  assert.deepEqual(posts, [api, `${api}/${id}/pause`, `${api}/${id}/messages`]);
  await send.click();
  await history.getByText('You · #2 · Pending').waitFor();
  await button('Resume').waitFor();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('interrupt-paused');
  await page.setViewportSize({ width: 375, height: 812 });
  await button('Resume').scrollIntoViewIfNeeded();
  await shot('interrupt-mobile');
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  await box.fill('And tomorrow?');
  await shot('demo-paused');
  const titleInput = page.getByRole('textbox', { name: 'Conversation title' });
  const rename = button('Rename');
  const renamed = 'Today’s priorities';
  const checkTitle = async (name, title) => {
    await page.locator('.chat-heading').getByRole('heading', { name: title, exact: true }).waitFor({ timeout: 2000 });
    await link(name).getByText(title, { exact: true }).waitFor({ timeout: 2000 });
    assert.equal(new URL(page.url()).pathname, `/conversations/${name}`);
  };
  await rename.click();
  await page.waitForSelector('#chat-title:focus');
  await expect(titleInput).toHaveValue(fresh);
  await titleInput.fill('   ');
  await expect(button('Save')).toBeDisabled();
  await titleInput.press('Enter');
  await titleInput.fill('Not this one');
  await titleInput.press('Escape');
  await checkTitle(id, fresh);
  await rename.click();
  await expect(titleInput).toHaveValue(fresh);
  await titleInput.fill(`  ${renamed}  `);
  await titleInput.press('Enter');
  await checkTitle(id, renamed);
  await search.fill('priorities');
  await hits.getByText('Title').click();
  await focused('h1 #chat-match');
  await rename.click();
  await expect(titleInput).toHaveValue(renamed);
  await titleInput.press('Escape');
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('priorities');
  await search.clear();
  await expect(box).toHaveValue('And tomorrow?');
  await page.locator('.chat-link').getByText(saved).click();
  await history.getByText(saved).waitFor();
  const savedID = new URL(page.url()).pathname.split('/').pop();
  await expect(box).toHaveValue('');
  const checkSaved = async () => {
    await history.getByText(saved).waitFor();
    assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
      saved, 'Reasoning', "I'll check both sources.", 'Read 1 brief, 1 event page', 'brief', 'events', 'Reasoning',
    ]);
    for (const label of await history.locator('summary').all()) await label.click();
    assert.deepEqual(await history.locator('pre').allTextContents(), [
      'Check the brief and recent activity.', '{"scope":"atlas/export"}', 'Include order totals.',
      '{"workstream":"atlas/export"}', 'The CSV build passed.', 'Compare the output with the totals requirement.',
    ]);
  };
  await checkSaved();
  await reload();
  await checkSaved();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await history.evaluate(el => { el.scrollTop = 0; });
  await shot('demo-blocks');
  await page.emulateMedia({ colorScheme: 'light' });
  await box.fill('Check the totals.');
  await box.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, repeat: true });
  await box.dispatchEvent('keydown', { key: 'Enter', ctrlKey: true, isComposing: true });
  await expect(send).toBeEnabled();
  await box.press('Control+Enter');
  await history.getByText('Check the totals.').waitFor();
  await link(id).click();
  await page.waitForURL(`/conversations/${id}`);
  await reload();
  await send.waitFor();
  await expect(button('Resume')).toHaveCount(0);
  await checkTitle(id, renamed);
  await expect(box).toHaveValue('And tomorrow?');
  await expect(history.locator('strong')).toHaveText(['You', 'You · #1 · Pending', 'You · #2 · Pending']);
  await search.fill('CSV totals too');
  await hits.getByText('You').click();
  await focused('.mine #chat-match');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Pending', { useInnerText: true });
  await shot('queued-search');
  const lookup = async query => (await (await page.request.get(`${api}/search?${query}`)).json()).hits;
  assert.deepEqual(await lookup('path=atlas/import'), []);
  assert.deepEqual(await lookup('recall=true&q=CSV%20totals%20too'), []);
  assert.deepEqual(await lookup('recall=true&q=tomorrow'), []); // unsent composer
  await expect(page.locator('.chat-related')).toHaveCount(0);
  await box.clear();
  await button('Resume').click();
  await history.getByText('You · #2 · Confirmed').waitFor();
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('confirmed-search');
  await page.emulateMedia({ colorScheme: 'light' });
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('CSV totals too');
  await search.clear();
  await history.getByText(/Demo chief · turn 1/).waitFor();
  await box.fill('And tomorrow?');
  await send.click();
  await history.getByText(/Demo chief · turn 2/).waitFor();
  await reload();
  await history.getByText(/Demo chief · turn 2/).waitFor();
  await checkTitle(id, renamed);
  assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
    fresh, 'Focus on the export.', 'Check the CSV totals too for /atlas/import.', `Demo chief · turn 1. You started with: ${fresh}`,
    'And tomorrow?', `Demo chief · turn 2. You started with: ${fresh}`,
  ]);
  await expect(history.locator('.chat-source')).toHaveCount(2);
  await expect(history.locator(`#turn-${id}-2 .prose`)).toHaveText('And tomorrow?', { useInnerText: true });
  const [recalled] = await lookup('recall=true&q=CSV%20totals%20too');
  assert.equal(recalled.kind, 'user');
  assert.equal(recalled.source, `/conversations/${id}?turn=1`);
  const excerpt = await (await page.request.get(`${api}/excerpt?id=${id}&turn=1`)).json();
  assert.deepEqual(excerpt.messages[2], { kind: 'user', text: 'Check the CSV totals too for /atlas/import.' });
  const related = page.locator('.chat-related');
  const toggleRelated = related.locator(':scope > summary');
  await expect(history.locator('.mine .chat-object')).toHaveText('/atlas/import', { useInnerText: true });
  assert.deepEqual(await history.locator('.mine .chat-object').evaluate(pathStyle), draftStyle);
  assert.deepEqual(await lookup('path=imp'), []);
  await toggleRelated.click();
  await related.getByText('Mentions · 1').click();
  await related.getByRole('link', {name: 'TASK /atlas/import', includeHidden:true}).click();
  await page.getByRole('link', { name: 'Discussions', exact: true }).click();
  await hits.getByText('Mentioned · Turn 1 · You').click();
  await focused(`#turn-${id}-1`);
  assert.equal(new URL(page.url()).pathname + new URL(page.url()).search, recalled.source);
  await shot('followup-discussions');
  await search.fill('CSV totals too');
  await hits.getByText('You', { exact: true }).click();
  await focused('.mine #chat-match');
  assert.equal(new URL(page.url()).search, '');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
  await button('Back to results').click();
  await focused('#chat-result');
  await search.clear();
  console.log('✔ only confirmed follow-ups enter Related, Discussions and recall; phrase jumps keep send identity');
  await link(savedID).click();
  await history.getByText(`Demo chief · turn 2. You started with: ${saved}`).waitFor();
  await expect(history).toHaveText(/interrupted/i, { useInnerText: true });
  assert.deepEqual(posts, [api, `${api}/${id}/pause`, `${api}/${id}/messages`, `${api}/${id}/messages`,
    `${api}/${id}/rename`, `${api}/${savedID}/messages`, `${api}/${id}/resume`, `${api}/${id}/messages`]);
  page.off('request', capture);

  // Fail just the first attempt; retry against the real handler.
  await page.route(`${api}/${savedID}/rename`, route => route.fulfill({ status: 503, json: { error: 'Try again' } }), { times: 1 });
  await rename.click();
  await titleInput.fill('Export status');
  await button('Save').click();
  await page.getByRole('alert').filter({ hasText: 'Try again' }).waitFor();
  await expect(titleInput).toHaveValue('Export status');
  await expect(link(savedID).locator('.chat-subject')).toHaveText(saved);
  await search.fill('export status');
  await page.getByText('No matches.', { exact: true }).waitFor();
  await button('Save').click();
  await hits.getByText('Title').waitFor();
  await expect(hits.locator('.chat-subject')).toHaveText('Export status');
  await search.clear();
  await checkTitle(savedID, 'Export status');
  console.log('✔ rename: blank, Escape, Enter, retained draft, reload, later turn and retry');
  console.log('✔ real handlers: unsent Discuss, create, pause, switch, mixed blocks, resume, continue both threads and reload');

  // The older thread is open. Keep the draft and the URL even when its
  // own row disappears; restore it through search from another thread.
  const sidebarOrder = () => page.locator('.chat-list a.chat-link').evaluateAll(links => links.map(a => a.pathname));
  const unpinnedOrder = await sidebarOrder();
  const older = `/conversations/${savedID}`;
  assert(unpinnedOrder.indexOf(older) > unpinnedOrder.indexOf(`/conversations/${id}`));
  const pinnedOrder = [older, ...unpinnedOrder.filter(p => p !== older)];
  await box.fill('Not ready to send');
  await button('Pin: Export status').click();
  await button('Unpin: Export status').waitFor();
  assert.deepEqual(await sidebarOrder(), pinnedOrder);
  await button('Archive: Export status').click();
  await link(savedID).waitFor({ state: 'detached' });
  await page.locator('.chat-heading').getByText('Archived').waitFor();
  assert.equal(new URL(page.url()).pathname, older);
  await expect(box).toHaveValue('Not ready to send');
  await reload();
  await page.locator('.chat-heading').getByText('Archived').waitFor();
  await expect(box).toHaveValue('Not ready to send');
  await box.clear();
  await link(id).waitFor();
  await expect(link(savedID)).toHaveCount(0);
  await button('Archived').click();
  await button('Restore: Export status').waitFor();
  assert.deepEqual(await sidebarOrder(), [older]);
  await button('Inbox').click();
  await link(id).click();
  await checkTitle(id, renamed);
  await search.fill('export status');
  await hits.getByText(/Archived/).waitFor();
  await button('Restore: Export status').click();
  await button('Archive: Export status').waitFor();
  await expect(hits.getByText(/Archived/)).toHaveCount(0);
  assert.equal(new URL(page.url()).pathname, `/conversations/${id}`);
  await search.clear();
  assert.deepEqual(await sidebarOrder(), pinnedOrder);
  await button('Unpin: Export status').click();
  await button('Pin: Export status').waitFor();
  assert.deepEqual(await sidebarOrder(), unpinnedOrder);
  console.log('✔ pin and archive with draft; direct link, Archived view, restore from search, unpin to activity order');

  await page.locator('.chat-link').getByText('Why did the invoice retries spike?').click();
  await history.locator('.chat-document table').waitFor();
  const docs = history.locator('[data-draft]');
  assert.deepEqual(await docs.evaluateAll(nodes => nodes.map(n => n.dataset.draft)),
    ['ledger/audit/replay', 'ledger/retry', 'ledger/retry/provider']);
  await expect(history).toHaveText(/first patch[^]*120 invoices[^]*restore the window[^]*idempotency key[^]*1 error[^]*Test against which provider/, { useInnerText: true });
  await expect(history).not.toHaveText(/Do not save/, { useInnerText: true });
  await reload();
  await docs.nth(2).waitFor();
  await expect(docs).toHaveCount(3);
  await expect(docs.nth(0).locator('table')).toBeVisible();
  console.log('✔ interleaved stored Markdown, failed attempt and interrupted turn fallback once after reload');

  // Review against the real ledger, including another conversation at rest.
  const exportsLink = page.locator('.chat-link').filter({ hasText: 'before imports?' });
  const backupLink = page.locator('.chat-link').filter({ hasText: 'weekly snapshots?' });
  await exportsLink.getByText('2 pending').click();
  await backupLink.getByText('1 pending').waitFor();
  const refs = page.locator('.chat-foot .proposal-refs');
  const pendingRefs = refs.locator('.proposal-ref:not(.recovery)');
  const documents = history.locator('[data-draft]');
  const draftCard = path => history.locator(`[data-draft="${path}"]`);
  const reference = path => refs.locator('.proposal-ref').filter({ has: page.getByText('/' + path, { exact: true }) });
  const pendingCount = count => page.waitForFunction(n => document.querySelectorAll('.chat-foot .proposal-ref:not(.recovery)').length === n, count);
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
  const [pending] = await (await page.request.get(proposalsURL)).json();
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
  const reviewed = 'Include public orders only.\nKeep the totals.';
  await noteText.fill('Export orders\n\n' + reviewed);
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
  const exportNote = async () => (await page.request.get('/v1/notes/atlas%2Fexport')).json();
  assert.equal((await exportNote()).history.length, 1);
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
  await button('Latest ↓').click();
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
  await expect(box).toHaveValue('Not sent');
  await box.fill('');
  await rename.click();
  await titleInput.fill('Exports and returns');
  await titleInput.press('Enter');
  await checkTitle(exportsID, 'Exports and returns');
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
  await history.getByText(/Demo chief · turn 2/).waitFor();
  await reload();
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
  console.log('✔ accepted proposal and tool reference → note → related turns in Conversations → dialogue search');
  await history.getByText('Check readiness →').click();
  await page.locator('[data-start="atlas/export"]').click();
  await expect(page.getByLabel('Brief', { exact: true })).toHaveValue(reviewed);
  assert.deepEqual(otherWrites, []);
  console.log('✔ independent counts, desktop and phone, metadata diff, edit and reload, accept during chat, dismiss, prefill only');

  const postJSON = async (path, data, headers) => {
    const res = await page.request.post(path, { data, headers });
    assert(res.ok(), await res.text());
    return res.json();
  };
  await postJSON('/v1/notes', { id: 'atlas/export', kind: 'TASK', text: 'Export orders\nAnother version' });
  await visit(proposalsURL.replace('/v1', '').replace('/proposals', ''));
  await history.getByText('Check readiness →').click();
  await page.setViewportSize({ width: 375, height: 812 });
  const selectedScope = page.locator('.selected[data-scope="atlas/export"]');
  assert.match(await selectedScope.getAttribute('href'), /reviewed=/);
  await selectedScope.click();
  const staleReady = page.locator('[data-ready="atlas/export"]');
  await staleReady.getByText(/brief changed after acceptance/).waitFor();
  await expect(staleReady.locator('[data-start]')).toHaveCount(0);
  assert.match(await staleReady.getByText('Review history').getAttribute('href'), /note=atlas%2Fexport/i);

  await staleReady.getByText('Review history').click();
  await page.locator('dialog.reader').getByText('Open scope').click();
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  assert.match(page.url(), /reviewed=/);
  await staleReady.getByText(/brief changed after acceptance/).waitFor();
  await expect(staleReady.locator('[data-start]')).toHaveCount(0);
  await page.setViewportSize({ width: 1280, height: 840 });
  const probe = async (notes, text = 'Review ' + notes[0].id) => {
    const { conversation } = await postJSON(api, { text });
    const path = api + '/' + conversation.id;
    await postJSON(path + '/pause', {});
    for (const note of notes) await postJSON(path + '/proposals', { turn: 1, note });
    await visit('/conversations/' + conversation.id);
    await pendingCount(notes.length);
    await expect(pendingRefs.locator('.note-path')).toHaveText(notes.map(n => '/' + n.id));
    await pendingRefs.first().press('Enter');
    await draftCard(notes[0].id).locator('.draft-heading:focus').waitFor();
    return path + '/proposals';
  };
  // Race the *displayed* version, not the next detail poll. A conflict
  // must stop before even attempting the workstream POST.
  const startDraft = { kind: 'TASK', id: 'orders/summary', labels: ['repo:sample/atlas'], text: 'Summarize orders' };
  const acceptStart = button('Accept and start');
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
  const summaryWS = (await (await page.request.get('/v1/workstreams/orders%2Fsummary')).json()).workstream;
  assert.deepEqual([summaryWS.id, summaryWS.title, summaryWS.brief, summaryWS.repo, summaryWS.base],
    [startDraft.id, startDraft.text, details, 'sample/atlas', 'main']);
  const startsURL = `${fab}/v1/workstreams`;
  assert.deepEqual(otherWrites.splice(0), [startsURL]);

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

  const retryURL = await probe([{ ...startDraft, id: 'orders/group' }]);
  await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Try again shortly' } }), { times: 1 });
  await acceptStart.click();
  await history.getByText('Start failed: Try again shortly').waitFor();
  await history.getByRole('link', {name:/Accepted TASK/}).waitFor();
  const [acceptedDraft] = await (await page.request.get(retryURL)).json();
  assert.equal(acceptedDraft.state, 'accepted');
  await refs.getByText(/Check start/).click();
  await history.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  await history.getByText('Start failed: Try again shortly').waitFor();
  await button('Retry Start').click();
  await history.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
  assert.deepEqual(await (await page.request.get(retryURL)).json(), [acceptedDraft]);
  console.log('✔ accept and start checks readiness, fences stale versions and retries only the start');

  const lostPath = (await probe([{ ...startDraft, id: 'orders/receipt' }])).replace('/proposals', '');
  const holdRequest = async pattern => {
    let release;
    const held = new Promise((resolve, reject) => {
      const timer = setTimeout(() => reject(new Error(`Timed out waiting for ${pattern}`)), 10000);
      release = route => {
        clearTimeout(timer);
        resolve(route);
      };
    });
    await page.route(pattern, release, { times: 1 });
    return { held };
  };
  const reconcile = await holdRequest('**' + lostPath);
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
  console.log('✔ lost acceptance needs explicit Start; late failure and retry follow the thread across navigation');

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
  assert.equal(await refs.locator('.recovery').count(), 2); // unsaved rewrite and failed start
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
  console.log('✔ late acceptance preserves the typed rewrite through receipt links and explicit Start');

  const parentTask = { ...startDraft, id: 'orders/parent' };
  await postJSON('/v1/notes', parentTask);
  await probe([{ ...parentTask, text: 'Updated summary' },
    { id: 'orders/parent/date', kind: 'QUESTION', text: 'Which date?', blocking: true }]);
  await history.getByText('Ready on main').waitFor();
  // A projection from before the write must not re-enable the parent.
  const olderPoll = await holdRequest('**/proposals?readiness=*');
  const pollRoute = await olderPoll.held;
  const oldProjection = await (await page.request.get(pollRoute.request().url().split('?')[0] + '?readiness')).json();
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
  console.log('✔ accepting a blocking question refreshes readiness once and fences the older projection');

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
  // Keep request interception active while both one-shot routes are held.
  const keepInterception = route => route.continue();
  await page.route('**/proposals/accept', keepInterception);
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
  await page.unroute('**/proposals/accept', keepInterception);
  await raceCard.getByText('Check readiness →').click();
  await page.waitForURL('**/notes?*');
  await page.goBack();
  await raceCard.getByText('Retry Start').waitFor();
  assert.equal(await documents.count(), 3); // including the dismissal
  await expect(button('Review update ↑')).toHaveCount(0);
  await button('Accept').waitFor();
  await refs.getByText(/Check start/).click();
  await raceCard.locator('.draft-heading:focus').waitFor();
  await button('Retry Start').click();
  await raceCard.getByText('Workstream started →').waitFor();
  assert.deepEqual(otherWrites.splice(0), [startsURL, startsURL]);
  console.log('✔ old conflict cannot swallow a newer Start; Back restores history and a jump to the failed start');

  await postJSON('/v1/notes', { id: 'jump/here', kind: 'TASK', text: 'Move this later' });
  await probe([{ id: 'jump/draft', kind: 'TASK', text: 'First version' }], `Review /jump/here ([source](/conversations/${savedID}?turn=1))`);
  await button('Resume').click();
  await history.getByText(/Demo chief · turn 1/).waitFor();
  await box.fill('Another look ~~at /jump/here instead~~ and /fab/intake/triage-box');
  await page.locator('.private-upload input').setInputFiles(previewPNG);
  await page.locator('.chat-composer .private-thumb').waitFor();
  await send.click();
  await history.getByText(/Demo chief · turn 2/).waitFor();
  const illustrated = history.locator('.mine').filter({ hasText: 'Another look' });
  await expect(illustrated.locator('.chat-object')).toHaveCount(2);
  const struck = illustrated.locator('del .inline-note .note-path');
  await struck.hover();
  assert.match(await struck.evaluate(el => getComputedStyle(el).textDecorationLine), /line-through/);
  const photo = illustrated.locator('.private-thumb img');
  await photo.evaluate(img => img.decode());
  const illustratedID = new URL(page.url()).pathname.split('/').pop();
  const illustratedPage = await (await page.request.get(`${api}/excerpt?id=${illustratedID}&turn=2`)).json();
  await expect(photo).toHaveAttribute('src', `/v1/images/${illustratedPage.images[0].id}`);
  console.log('✔ the owner gallery, inline paths and recalled attachment agree on the source turn');
  await history.getByText('Edit', { exact: true }).click();
  const unsaved = history.getByLabel('Note text');
  await unsaved.fill('Not saved yet');
  await toggleRelated.click();
  await related.getByText('Mentions · 2').click();
  const original = page.url();
  await box.fill('Unsent follow-up');
  const citation = history.getByRole('link', { name: 'source' }).first();
  for (const object of [related.getByRole('link', {name: 'TASK /jump/here', includeHidden:true}), related.getByText('Workstream', { exact: true }),
    history.locator('.mine .chat-object').first(), history.locator('.mine .chat-object').last(), citation]) {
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
      await expect(unsaved).toHaveValue('Not saved yet');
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
    await expect(unsaved).toHaveValue('Not saved yet');
  }
  console.log('✔ Related, inline objects and cross-thread citations keep proposal edits in the original tab');
  await related.getByText('Turn 2').first().click();
  await page.locator('.chat-source:focus').filter({ hasText: 'Another look' }).waitFor();
  await expect(unsaved).toHaveValue('Not saved yet');
  await related.getByText('Turn 1').click();
  await page.locator('.chat-source:focus').filter({ hasText: 'Review /jump' }).waitFor();
  await page.goBack({ waitUntil: 'commit' });
  await page.locator('.chat-source:focus').filter({ hasText: 'Another look' }).waitFor();
  await expect(unsaved).toHaveValue('Not saved yet');
  await toggleRelated.click();
  await postJSON('/v1/scopes/jump%2Fhere/move', { to: 'jump/there' });
  await toggleRelated.click();
  await related.getByRole('link', {name: 'TASK /jump/there', includeHidden:true}).first().waitFor();
  await expect(related.getByRole('link', {name: 'TASK /jump/here', includeHidden:true})).toHaveCount(0);
  const movedLink = history.locator('.mine .chat-object').first();
  await expect(movedLink).toHaveText('/jump/here');
  await expect(movedLink).toHaveAttribute('href', '#note=jump%2Fthere');
  await expect(unsaved).toHaveValue('Not saved yet');
  console.log('✔ same-thread jumps, Back and refreshed paths preserve proposal edits');

  // Save commits before the receipt reaches this tab. Opening Related
  // refreshes the version under the still-open editor.
  await toggleRelated.click();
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
  await expect(unsaved).toBeDisabled();
  await expect(history.getByText('Cancel', { exact: true })).toBeDisabled();
  // Even an input event already in flight must survive the late receipt.
  await unsaved.evaluate(el => {
    el.value = 'Newer local changes';
    el.dispatchEvent(new Event('input', { bubbles: true }));
  });
  releaseSave.resolve();
  await history.getByText(/The draft changed/).waitFor();
  await expect(unsaved).toBeEnabled();
  await expect(unsaved).toHaveValue('Newer local changes');
  await button('Cancel').click();
  await history.locator('.proposal-text').getByText('Not saved yet').waitFor();
  console.log('✔ Related refresh keeps Save busy and a late receipt preserves newer edits');

  // Keep the index poll on the old summary. A second client adds a turn
  // that Related search can see but this transcript hasn't loaded yet.
  const jumpURL = new URL(page.url()).pathname;
  const jumpID = jumpURL.split('/').pop();
  let index = await page.request.get(api);
  await page.route(api, route => route.fulfill({ response: index }));
  await visit('/conversations?path=jump%2Fthere');
  const turnHit = n => hits.filter({ hasText: `Turn ${n}` });
  const atTurn = n => focused(`#turn-${jumpID}-${n}`);
  await turnHit(1).click();
  await atTurn(1);
  await postJSON(`/v1${jumpURL}/messages`, { text: 'Third look at /jump/there' });
  await search.press('Enter');
  await turnHit(3).waitFor();
  await expect(history.getByText(/Third look/)).toHaveCount(0);
  await turnHit(3).click();
  await atTurn(3);
  await page.waitForURL(`${jumpURL}?turn=3`);
  console.log('✔ Related fetches and focuses a turn newer than the open transcript');

  // Switch away from the next jump while its detail is still in flight.
  await history.getByText(/Demo chief · turn 3/).waitFor();
  index = await page.request.get(api);
  const releaseDetail = Promise.withResolvers();
  await postJSON(`/v1${jumpURL}/messages`, { text: 'Fourth look at /jump/there' });
  await search.press('Enter');
  await turnHit(4).waitFor();
  await page.route(`/v1${jumpURL}`, async route => {
    await releaseDetail.promise;
    await route.continue();
  }, { times: 1 });
  const requested = page.waitForRequest(`/v1${jumpURL}`);
  await turnHit(4).click();
  await requested;
  await turnHit(1).click();
  await atTurn(1);
  releaseDetail.resolve();
  await history.getByText(/Fourth look/).waitFor();
  await atTurn(1);
  await page.unroute(api);
  await page.waitForURL(`${jumpURL}?turn=1`);
  await search.fill('Another look');
  await hits.filter({ hasText: 'You' }).click();
  await focused('#chat-match');
  await expect(match).toHaveText('Another look');
  assert.equal(page.url(), new URL(jumpURL, page.url()).href);
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('Another look');
  console.log('✔ navigation retires pending jumps; phrase replaces turn URL without exposing search');

  const drafts = await probe([
    { id: 'probe/csv', kind: 'TASK', text: 'Export CSV only' },
    { id: 'probe/export', kind: 'TASK', text: 'Support both formats' },
  ], 'Review probe/csv and /fab/intake/triage-box/shape');
  const [csv] = await (await page.request.get(drafts)).json();
  await documents.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Unsaved words');
  // Inspection, including an answer receipt, must never throw away the editor.
  const questionReader = page.locator('dialog.reader');
  await history.locator('.mine .inline-note').filter({hasText:'triage-box/shape'}).click();
  await questionReader.getByRole('radio', {name:/One box/}).check();
  await questionReader.getByText('Send answer').click();
  const outcome = questionReader.locator('[data-answered]');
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
  await questionReader.waitFor({state:'hidden'});
  await expect(unsaved).toHaveValue('Unsaved words');
  assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/fab%2Fintake%2Ftriage-box%2Fshape/answer']);
  console.log('✔ steered receipt opens separately without losing proposal edits');
  const withdraw = async (path, { note, version }, reason) => {
    const res = await page.request.post(path + '/withdraw', {
      headers: { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' },
      data: { turn: 1, note: { id: note.id }, version, reason },
    });
    assert(res.ok(), await res.text());
  };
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
  console.log('✔ chief withdrawal keeps unsaved edits and draft history; only the replacement awaits review');

  // Appending and retiring drafts must not replace the composer or hide the
  // survivors behind a count. Include a path wider than the phone.
  const alternatives = ['csv', 'receipts', 'archive-' + 'a'.repeat(48)].map(name =>
    ({ id: 'shipping-options/' + name, kind: 'TASK', text: 'Explore ' + name }));
  const pile = await probe(alternatives);
  await page.setViewportSize({ width: 375, height: 740 });
  const deciding = 'Still deciding\nFirst option\nSecond option\nThird option\nMore later';
  await box.fill(deciding);
  const originalDrafts = await (await page.request.get(pile)).json();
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
  console.log('✔ every pending path stays above the composer; withdrawal closes gaps and retains history');

  const oldPath = 'atlas/factory/flexible-lifecycle';
  const newPath = 'atlas/gate/review-existing-pr';
  const moving = await probe([
    { ...startDraft, id: oldPath, text: 'Review an existing PR' },
    { id: oldPath + '/mode', kind: 'QUESTION', text: 'Which review mode?' },
    { id: oldPath + '/run', kind: 'RESULT', text: 'First comparison' },
  ]);
  const relocate = async (slot, to, reason) => {
    const { note, moveVersion } = (await (await page.request.get(moving)).json())[slot];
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
  console.log('✔ stale start refused; review links, counts and prerequisites follow moved drafts after reload');

  const double = await probe([
    { id: 'probe/one', kind: 'TASK', text: 'Small task\nShort brief' },
    { id: 'probe/two', kind: 'DECISION', text: 'Use red.' },
  ]);
  const noteCards = documents;
  await noteCards.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Edited Small task\nShort brief');
  await button('Save draft').scrollIntoViewIfNeeded();
  const saveBox = await button('Save draft').boundingBox();
  await page.mouse.dblclick(saveBox.x + 27, saveBox.y + 15, { delay: 120 });
  await history.locator('.proposal-text').getByText(/Edited Small task/).waitFor();
  const readDouble = async () => (await page.request.get(double)).json();
  const afterSave = await readDouble();
  assert.deepEqual(afterSave.map(p => p.state), ['pending', 'pending']);
  const editRemote = (p, text) => postJSON(double + '/edit', { version: p.version, note: { ...p.note, text } });
  const blue = await editRemote(afterSave[1], 'Use blue.');
  await button('Review update ↑').dblclick({ delay: 120 });
  await noteCards.last().getByText('Accept').waitFor();
  assert.deepEqual((await readDouble()).map(p => p.state), ['pending', 'pending']);

  await noteCards.first().getByText('Edit', { exact: true }).click();
  await history.getByLabel('Note text').fill('Keep these local edits');
  await editRemote(blue, 'Long brief\n' + 'Requirement\n'.repeat(92));
  await postJSON(double + '/dismiss', afterSave[0]);
  const warning = noteCards.first().getByRole('alert');
  await warning.filter({ hasText: 'reviewed elsewhere' }).waitFor();
  await noteCards.first().getByText('Collapse').click();
  await pendingCount(1);
  await refs.getByText(/Unsaved edits/).click();
  await noteCards.first().locator('.draft-heading:focus[aria-expanded=true]').waitFor();
  await expect(noteCards.first().getByLabel('Note text')).toHaveValue('Keep these local edits');
  assert(await warning.evaluate(el => el.getBoundingClientRect().top >= 0 && el.getBoundingClientRect().bottom <= innerHeight));
  await button('Discard local edits').click();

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
  assert.deepEqual((await (await page.request.get(labelsPath)).json())[0].note.labels, ['repo:sample/atlas', 'branch:new']);
  console.log('✔ repeat clicks on Save and Review update, in-place recovery with pending work, retained labels and branch replacement');

  const pair = await probe(['a', 'b'].map(id => ({ kind: 'TASK', id: 'probe/' + id, text: 'Small task' })));
  await history.waitFor();
  const [firstCard, nextCard] = await documents.all();
  assert.equal((await firstCard.boundingBox()).height, (await nextCard.boundingBox()).height);
  await firstCard.getByText('Accept').scrollIntoViewIfNeeded();
  const acceptBox = await firstCard.getByText('Accept').boundingBox();
  await page.mouse.dblclick(acceptBox.x + 25, acceptBox.y + 15, { delay: 120 });
  await history.locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
  const pairAfter = await (await page.request.get(pair)).json();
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
  assert.deepEqual((await (await page.request.get('/v1/notes/probe%2Fa%2Fformat')).json()).note.options, ['CSV\nJSON']);
  await probe([{ kind: 'TASK', id: 'probe/b/child', text: 'Export' },
    { kind: 'QUESTION', id: 'probe/b/child/q', text: 'Format?', blocking: true }]);
  const questionCard = history.locator('[data-draft="probe/b/child/q"]');
  await questionCard.getByText('Accept TASK /probe/b/child first.').waitFor();
  await expect(questionCard.getByRole('button', { name: 'Save question for later' })).toBeDisabled();
  console.log('✔ changed brief, double-click isolation, external acceptance during edits, multiline options and prerequisite');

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
  assert.deepEqual((await (await page.request.get(ops + '/proposals')).json()).map(p => p.state), ['accepted', 'accepted']);
  await related.getByRole('link', {name: 'TASK /reports/orders', includeHidden:true}).waitFor({ state: 'attached' });
  await expect(related.getByRole('link', {name: 'TASK /orders/draft', includeHidden:true})).toHaveCount(0);
  console.log('✔ subtree move and owner-confirmed single-note deletion');

  await postJSON('/v1/notes', { id: 'reports/ship', kind: 'TASK', text: 'Publish reports', blockedBy: ['reports/orders'] });
  const renameDraft = await postJSON(ops + '/proposals', {
    turn: 1, note: { id: 'reports/orders' }, operation: 'move', to: 'reports/sales', reason: 'Use the sales team name.',
  });
  await withdraw(ops + '/proposals', renameDraft, 'Keep the original report name.');
  // Both paths have changed by the time the owner opens the saved preview.
  await postJSON('/v1/scopes/reports%2Forders%2Fprivacy/move', { to: 'reports/orders/redaction' });
  await postJSON('/v1/scopes/reports%2Fship/move', { to: 'reports/publish' });
  await page.reload();
  await withdrawn.getByText('Keep the original report name.').waitFor();
  await withdrawn.getByText('Use the sales team name.').waitFor();
  await withdrawn.getByText('/reports/orders/privacy → /reports/sales/privacy').waitFor();
  await withdrawn.getByText('/reports/ship', { exact: true }).waitFor();
  await expect(withdrawn).not.toHaveText(/redaction|publish/, { useInnerText: true });
  await expect(withdrawn.locator('button:not(.draft-heading,.draft-collapse)')).toHaveCount(0);
  console.log('✔ withdrawn rename retains the original subtree and references after changes and reload');

  await page.locator('.chat-link').getByText('How long should we keep archived requests?').click();
  const longThread = history.locator('.chat-source');
  await longThread.nth(35).waitFor();
  const lastOwner = longThread.last();
  const lastChief = history.locator('article:not(.mine)').last();
  await expect(lastOwner.locator('code a')).toHaveAttribute('href', '/ws/fab/intake/triage-box');
  await expect(lastOwner.locator('strong a')).toHaveAttribute('href', '/notes?scope=inbox');
  await expect(lastChief.locator('code a')).toHaveAttribute('href', '#note=inbox%2Fretention');
  await expect(lastChief.locator('.chat-object')).toHaveText(['/fab/intake/triage-box', 'inbox/retention']);
  await lastChief.locator('.chat-object [aria-label="DECISION"]').waitFor();
  const [branchIcon] = await lastChief.locator('.chat-object .icon').evaluateAll(icons => icons.map(icon => icon.outerHTML));
  const firstChief = history.locator('article:not(.mine)').first();
  await expect(firstChief.locator('.chat-object')).toHaveText(['/inbox/limits']);
  await expect(firstChief.locator('pre a, a a')).toHaveCount(0);
  await toggleRelated.click();
  await expect(toggleRelated).toHaveText('Related · 1 outcome · 4 referenced', { useInnerText: true });
  await expect(related.getByRole('link', {name:'DECISION /inbox/retention'})).toHaveCount(1);
  await expect(related.locator('a:visible').last()).toHaveText('Turn 35');
  await button('Latest ↓').click();
  await shot('inline-outcomes');
  await related.getByText('Mentions · 3').click();
  await related.getByText('Workstream', { exact: true }).waitFor();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('inline-mentions');
  await page.emulateMedia({ colorScheme: 'light' });
  await related.getByText('Mentions · 3').click();
  await related.getByText('Inspections · 1').click();
  const readsRow = related.locator('.row').filter({ has: page.getByRole('link', {name:'DECISION /inbox/archive'}) });
  await expect(readsRow).toHaveCount(1);
  await readsRow.getByText('+35 turns').click();
  await expect(readsRow.locator('a[href*="?turn="]')).toHaveCount(36);
  await readsRow.getByText('Turn 17', { exact: true }).click();
  await history.locator('.chat-source:focus').filter({ hasText: 'sample 17.' }).waitFor();
  console.log('✔ inline owner and chief paths; 36 turns grouped by outcome, mention and inspection');

  // Stage just the in-flight snapshot. The next poll and the reload both
  // use the stored reply, including the server's per-call recognition.
  await postJSON('/v1/workstreams', { path: 'shipping/csv-2', title: 'Download CSV', brief: 'Export shipping rules', repo: 'sample/atlas' });
  const shipping = (await (await page.request.get(api)).json()).conversations.find(item => item.title.startsWith('Review the shipping'));
  const endpoint = `${api}/${shipping.id}`;
  const pendingCalls = await (await page.request.get(endpoint)).json();
  assert.doesNotMatch(JSON.stringify(pendingCalls), /private-key|private reply|private receipt/);
  pendingCalls.conversation.state = pendingCalls.messages[0].turnState = 'running';
  pendingCalls.messages.length = 3;
  for (const block of pendingCalls.messages[2].blocks) delete block.activity;
  await page.route(endpoint, route => route.fulfill({ json: pendingCalls }));
  await visit(`/conversations/${shipping.id}`);
  const actions = history.locator('.chat-action');
  await history.getByText('Worked through 40 tool calls').waitFor();
  await expect(actions).toHaveCount(0);
  await page.unroute(endpoint);
  const checkActions = async () => {
    await history.getByText('Read 32 notes, 1 note list · 4 other tool calls · 1 error').waitFor();
    assert.deepEqual(await actions.allTextContents(), [
      'Wrote · shipping/csv-2', 'Started · shipping/csv-2', 'Answered prompt · shipping/csv-2',
    ]);
    const targets = actions.locator('a.chat-object');
    assert.deepEqual(await targets.evaluateAll(links => links.map(a => [a.getAttribute('href'), a.title, a.getAttribute('aria-label')])), [
      ['#note=shipping%2Fcsv-2', 'TASK /shipping/csv-2', 'TASK /shipping/csv-2'],
      ['/ws/shipping/csv-2', 'Workstream /shipping/csv-2', 'Workstream /shipping/csv-2'],
      ['/ws/shipping/csv-2', 'Workstream /shipping/csv-2', 'Workstream /shipping/csv-2'],
    ]);
    assert.deepEqual(await targets.locator('.icon').evaluateAll(icons => icons.map(icon => icon.outerHTML)),
      [branchIcon, branchIcon]);
    await expect(targets.first().locator('.note-mark')).toHaveAttribute('aria-label', 'TASK');
    await expect(history.locator('.chat-detail')).toHaveCount(40);
    await expect(history.locator('.chat-detail.errored summary')).toHaveText('writeNote · Error');
    await expect(history.getByText('No result recorded')).toHaveCount(1);
    assert.equal(await history.locator('.chat-detail').filter({ hasText: 'startWorkstream' }).locator('pre').last().textContent(),
      'started shipping/csv-2: Download CSV');
    assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  };
  await checkActions();
  await shot('actions-light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.setViewportSize({ width: 375, height: 812 });
  await reload();
  await checkActions();
  await shot('actions-dark');
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  await pendingCount(1);
  await history.getByText('Edit', { exact: true }).click();
  await unsaved.fill('Keep my unsaved rule');
  await expect(actions.last().locator('a')).toHaveAttribute('target', '_blank');
  await actions.first().locator('a').click();
  await page.locator('dialog.reader .history').waitFor();
  await page.goBack();
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  await expect(unsaved).toHaveValue('Keep my unsaved rule');
  await reload();
  await search.fill('noted shipping');
  await page.getByText('No matches.', { exact: true }).waitFor();
  await include.check();
  await hits.getByText('Tool result').click();
  await focused('.chat-detail[open] #chat-match');
  await expect(history.locator('.chat-detail[open] summary')).toHaveText('writeNote', { useInnerText: true });
  console.log('✔ per-call actions, private prompt, reads vs lists, errors and draft; poll, reload, search and safe links');

  // An ordinary clarification remains a chat message. The chief callbacks
  // below are fixtures; the UI must never generate a message for a selection.
  const questionDraft = { kind: 'QUESTION', options: ['Include', 'Exclude'], recommended: 'Exclude', blocking: true };
  const messagesSent = [];
  const observeReply = req => { if (req.method() === 'POST' && req.url().endsWith('/messages')) messagesSent.push(req.postDataJSON().text); };
  page.on('request', observeReply);
  {
    const csvTask = { id: 'shore/csv', kind: 'TASK', labels: ['repo:sample/shore'], text: 'Export orders\nArchive choice open.' };
    const csvPath = await probe([csvTask,
      { ...questionDraft, id: 'shore/csv/refunds', text: 'Refunds?' },
      { ...questionDraft, id: 'shore/csv/archive', text: 'Archived rows?' }]);
    const csvDrafts = await (await page.request.get(csvPath)).json();
    await history.getByText('Edit', { exact: true }).first().click();
    const ownerText = csvTask.text + '\nNo email. Keep cents.';
    await history.getByLabel('Note text').fill(ownerText);
    await button('Save draft').click();
    await history.getByText(/Edited by owner/).waitFor();
    await button('Resume').click();
    await page.locator('.chat-heading').getByText('idle').waitFor({ timeout: 15000 });
    const clarification = 'Include archived rows, but keep the old header.';
    await box.fill(clarification);
    await send.click();
    await button('Interrupt').click();
    await page.locator('.chat-heading').getByText('paused').waitFor();
    const [edited, refunds, archived] = await (await page.request.get(csvPath)).json();
    const revise = version => ({ turn: 2, version, note: { id: csvTask.id }, edits: [
      { oldText: 'Archive choice open.', newText: 'Include archived rows. Verify the old header.' }] });
    assert.equal((await page.request.post(csvPath, { data: revise(csvDrafts[0].version) })).status(), 409);
    assert.equal((await (await page.request.get(csvPath)).json())[2].version, archived.version);
    await postJSON(csvPath, revise(edited.version));
    await postJSON(csvPath + '/withdraw', { turn: 2, version: archived.version, note: { id: archived.note.id }, reason: 'Folded into the brief.' },
      { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' });
    await history.getByText('Folded into the brief.').waitFor();
    await reload();
    const current = draftCard(csvTask.id);
    await current.locator('ins').getByText(/old header/).waitFor();
    await expect(current).toHaveCount(1);
    await history.getByText(/Earlier draft .*shore\/csv ↓/).click();
    await expect(current.locator('.markdown')).toHaveText(/Include archived rows[^]*No email/, { useInnerText: true });
    const refund = draftCard(refunds.note.id);
    await expect(refund.locator('textarea')).toHaveCount(0);
    await refund.getByText('Review TASK /shore/csv').click();
    await button('Accept').click();
    await history.locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
    const noteAt = async id => (await (await page.request.get('/v1/notes/' + encodeURIComponent(id))).json()).note;
    assert.equal((await noteAt(csvTask.id)).text, ownerText.replace('Archive choice open.', 'Include archived rows. Verify the old header.'));
    assert.equal((await page.request.get('/v1/notes/shore%2Fcsv%2Frefunds')).status(), 404);
    await box.fill('Do not replace');
    await refund.getByText('Save question for later').click();
    const recorded = history.locator('[data-question="shore/csv/refunds"]');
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
    await refund.locator('.answer-quote').getByText('Refunds since April only.').waitFor();
    assert.equal(await refund.locator('.answered-question').count(), 0); // original wording already visible
    console.log('✔ ordinary clarification, owner edit, revision before withdrawal, parent approval, save for later and recorded answer');
  }

  {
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
    await expect(intro.locator('textarea')).toHaveCount(0);
    // A pending amendment of an existing TASK is not a prerequisite.
    await field.fill('Blue');
    await color.getByText('Collapse').click();
    await reference('book/color').press('Enter');
    await draftCard('book/paper').getByText('Accept', { exact: true }).click();
    await draftCard('book/paper').locator('.draft-heading').getByText('Accepted', { exact: true }).waitFor();
    await draftCard('book/intro').getByText('Dismiss').click();
    await draftCard('book/intro').getByText('Dismissed', { exact: true }).waitFor();
    await expect(intro.getByText('Save answer', { exact: true })).toBeDisabled();
    await expect(field).toHaveValue('Blue');
    const saveAnswer = color.getByText('Save answer', { exact: true });
    await expect(saveAnswer).toBeEnabled();
    // As above: a one-shot route must not end interception mid-refresh.
    await page.route('**/proposals/accept', keepInterception);
    const refusal = await holdRequest('**/proposals/accept');
    await saveAnswer.click();
    const refused = await refusal.held;
    await color.getByText('Saving question and answer…').waitFor();
    await expect(history.getByText('Saving question and answer…')).toHaveCount(1);
    await expect(intro.getByLabel('Answer', { exact: true })).toBeDisabled();
    await expect(field).toBeDisabled();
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
    const stored = (await (await page.request.get('/v1/notes/book%2Fcolor')).json()).note;
    assert.deepEqual(payload.expected, { rev: 1, createdAt: stored.createdAt });
    await route.fulfill({ status: 409, json: { error: 'Refresh this question' } });
    await color.getByText(/Refresh this question/).waitFor();
    await expect(field).toHaveValue('Green instead');
    await expect(saveAnswer).toHaveCount(0);
    await color.getByRole('button', { name: 'Answer', exact: true }).click();
    await color.locator('[data-answered="book/color"]').waitFor();
    await expect(color).toHaveText(/Green instead/, { useInnerText: true });
    assert.deepEqual((await (await page.request.get(drafts)).json()).map(p => p.state), ['pending', 'dismissed', 'pending', 'accepted', 'accepted']);
    assert.deepEqual(messagesSent, []);
    assert.deepEqual(otherWrites.splice(0), Array(2).fill(fab + '/v1/notes/book%2Fcolor/answer'));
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
    const result = await (await page.request.get('/v1/notes/book%2Fintro%2Fcount')).json();
    assert.deepEqual(result.history.map(n => n.kind).sort(), ['DECISION', 'QUESTION']);
    assert.equal(result.note.text, 'Include');
    assert.deepEqual(messagesSent, []);
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/book%2Fintro%2Fcount/answer']);
    await page.unroute('**/proposals/accept', keepInterception);
    console.log('✔ amendment and sibling review, refused acceptance, Save answer with exact parent and version, retry only the answer');
  }

  {
    // A mention is a link, not a request for an answer. The cards the
    // chief presents on purpose are in question-cards.spec.mjs.
    const q = { ...questionDraft, id: 'print/binding', text: 'Hard covers?' };
    await postJSON('/v1/notes', { id: 'print', kind: 'TASK', text: 'Print copies' });
    await postJSON('/v1/notes', q);
    const { conversation } = await postJSON(api, { text: 'Discuss /print/binding' });
    await visit('/conversations/' + conversation.id);
    const mention = history.locator('.mine .inline-note').filter({ hasText: 'print/binding' });
    await mention.waitFor();
    await page.locator('.chat-heading').getByText('idle').waitFor({ timeout: 15000 });
    await postJSON('/v1/notes', { ...q, text: 'Hard covers for all copies?' });
    await expect(history.locator('[data-question], .chat-document')).toHaveCount(0);
    assert.equal((await (await page.request.get('/v1/notes/print%2Fbinding')).json()).note.kind, 'QUESTION');
    assert.deepEqual(otherWrites, []);
    await mention.click();
    await questionReader.getByText('Hard covers for all copies?').waitFor();
    await questionReader.getByRole('radio', { name: 'Include' }).check();
    await questionReader.getByText('Send answer').click();
    await questionReader.locator('[data-answered]').getByText(/Ready to start/).waitFor();
    await page.keyboard.press('Escape');
    await questionReader.waitFor({ state: 'hidden' });
    assert.equal(new URL(page.url()).pathname, '/conversations/' + conversation.id);
    await expect(history.locator('[data-question]')).toHaveCount(0);
    assert.deepEqual(messagesSent, []);
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/print%2Fbinding/answer']);
    console.log('✔ a mentioned question stays a link, answered in the reader without leaving the conversation');
  }

  {
    await postJSON('/v1/notes', { id: 'edition', kind: 'TASK', text: 'Prepare the print edition' });
    const question = (id, text) => ({ id: 'edition/' + id, text, kind: 'QUESTION', options: ['Yes', 'No'], recommended: 'Yes', blocking: false });
    const wording = question('format', 'Include formatting?\n\n' + 'Example paragraph.\n\n'.repeat(30));
    const drafts = await probe([wording, question('cover', 'Print cover?'), question('index', 'Print index?'),
      question('price', 'Show price?'), question('tax', 'Show tax?')]);
    const [initial] = await (await page.request.get(drafts)).json();
    const format = draftCard(wording.id);
    const later = format.getByRole('button', { name: 'Save question for later' });
    const answer = card => card.getByRole('button', { name: 'Answer', exact: true });
    await page.setViewportSize({ width: 375, height: 812 });
    await later.scrollIntoViewIfNeeded();
    await format.getByText('Nonblocking').waitFor();
    await postJSON(drafts, { turn: 1, version: initial.version, note: { ...wording, blocking: true } });
    const reviewUpdate = format.getByText('Review update ↑');
    await reviewUpdate.waitFor();
    await expect(later).toHaveCount(0);
    await expect(format.getByText('Save answer', { exact: true })).toHaveCount(0);
    await reference('edition/cover').click();
    await reference(wording.id).press('Enter');
    await expect(later).toHaveCount(0);
    await reviewUpdate.click();
    await format.locator('.draft-heading:focus').waitFor();
    await format.getByText('Blocks this task until answered').waitFor();
    await later.click();
    await answer(format).waitFor();
    await postJSON('/v1/notes', { ...wording, text: 'Exclude formatting?' });
    await format.getByText('Exclude formatting?').waitFor();
    await format.getByRole('radio', { name: /Yes/ }).check();
    await answer(format).click();
    await format.locator('[data-answered]').waitFor();
    await reload();
    await format.locator('.answered-question').getByText('Exclude formatting?').waitFor();
    await expect(format.locator('.answer-quote')).toHaveText('Yes', { useInnerText: true });
    await postJSON('/v1/notes', { id: wording.id, kind: 'DECISION', text: 'Later policy change', by: 'USER' });
    await reload();
    await format.getByText(/Decision updated since/).waitFor();
    await expect(format).toHaveText(/Include formatting\?[^]*Exclude formatting\?[^]*Answered · r3[^]*Yes/, { useInnerText: true });
    await expect(format).not.toHaveText(/Later policy change/, { useInnerText: true });
    await page.setViewportSize({ width: 1280, height: 840 });
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Fformat/answer']);
    console.log('✔ live blocking replacement needs its own review; reload pairs the exact answer and question, not a later policy');

    for (const id of ['cover', 'index']) {
      const card = draftCard('edition/' + id);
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
        await card.getByText(/You left during acceptance/).waitFor();
      }
      await card.locator('.need-warn').getByText(new RegExp(context)).waitFor();
      await expect(card.locator('.need-warn')).toHaveText(/No/, { useInnerText: true });
      await answer(card).waitFor();
      await expect(answer(card)).toBeDisabled();
      await expect(card.locator('input:checked')).toHaveCount(0);
      await card.getByRole('link', { name: /Accepted QUESTION/ }).click();
      await questionReader.getByText('Send answer').waitFor();
      await expect(questionReader.getByText('Send answer')).toBeDisabled();
      await page.keyboard.press('Escape');
      await questionReader.waitFor({ state: 'hidden' });
      assert.deepEqual(otherWrites, []);
    }
    const index = draftCard('edition/index');
    await index.getByRole('radio', { name: 'No', exact: true }).check();
    await index.getByLabel('Answer', { exact: true }).fill('Omit index this time.');
    await answer(index).click();
    await index.locator('[data-answered]').waitFor();
    await expect(index.locator('.need-warn')).toHaveCount(0);
    await expect(index.locator('.answer-quote')).toHaveText(/No[^]*Omit index this time/, { useInnerText: true });
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Findex/answer']);
    console.log('✔ lost acceptance and navigation retain the submitted choice without sending or defaulting');

    // Deliver the revision event before the initial acceptance reaches Elm.
    // No SSE notification is available after the ensuing answer conflict.
    const price = draftCard('edition/price');
    await price.getByRole('radio', { name: 'No', exact: true }).check();
    await price.getByLabel('Answer', { exact: true }).fill('Ask before printing prices');
    // A coincident detail poll must not independently discover r2.
    const detailPath = drafts.replace(/\/proposals$/, '');
    const beforeSave = await (await page.request.get(detailPath)).json();
    let beforeRevision = true;
    const holdDetail = route => beforeRevision ? route.fulfill({ json: beforeSave }) : route.continue();
    await page.route('**' + detailPath, holdDetail);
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
    // Only now: ending interception can strand the refresh above.
    await page.unroute('**' + detailPath, holdDetail);
    await price.locator('.need-warn').getByText(/Ask before printing prices/).waitFor();
    await expect(answer(price)).toBeDisabled();
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Fprice/answer']);
    assert.deepEqual(messagesSent, []);
    console.log('✔ answer conflict refreshes the recorded revision without repeating the write');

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
    await tax.getByText(/You left while this answer was sending/).waitFor();
    await expect(tax).toHaveText(/No[^]*Omit taxes too/, { useInnerText: true });
    await expect(answer(tax)).toBeDisabled();
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/edition%2Ftax/answer']);
    console.log('✔ navigation after dispatch retains the unconfirmed answer without resubmitting');
  }

  {
    const background = color => page.evaluate(color => {
      const canvas = document.createElement('canvas');
      const ctx = canvas.getContext('2d');
      ctx.fillStyle = color;
      ctx.fillRect(0, 0, canvas.width, canvas.height);
      return { type: 'image/png', data: canvas.toDataURL().split(',')[1], caption: color + ' version' };
    }, color);
    const question = (id, text) => ({ id: 'proof/' + id, text, kind: 'QUESTION', options: ['Yes', 'No'], recommended: 'Yes' });
    await postJSON('/v1/notes', { id: 'proof', kind: 'TASK', text: 'Review the proofs' });
    const sibling = await postJSON(api, { text: 'Another proof' });
    await postJSON(`${api}/${sibling.conversation.id}/pause`, {});
    const thread = await postJSON(api, { text: 'Review the design', uploads: [await background('red')] });
    const path = `${api}/${thread.conversation.id}`;
    await postJSON(path + '/pause', {});
    const image = question('image', 'Use the background shown here?');
    for (const note of [question('a', 'Include A?'), question('b', 'Include B?'), question('c', 'Include C?'),
      question('legacy', 'Change behavior?'), { ...image, images: thread.messages[0].images }]) {
      await postJSON(path + '/proposals', { turn: 1, note });
    }
    await visit(`/conversations/${thread.conversation.id}`);
    const card = id => draftCard('proof/' + id);
    const field = el => el.getByLabel('Answer', { exact: true });
    const no = el => el.getByRole('radio', { name: 'No', exact: true });
    const answer = el => el.getByRole('button', { name: 'Answer', exact: true });
    const record = async el => {
      await el.getByText('Save question for later').click();
      await answer(el).waitFor();
    };
    const switchThread = async () => {
      await link(sibling.conversation.id).click();
      await history.getByText('Another proof', { exact: true }).waitFor();
    };
    await record(card('a'));
    await field(card('a')).fill('No, skip A entirely.');
    await expect(answer(card('a'))).toBeDisabled();
    await card('a').getByRole('link', { name: /Accepted QUESTION/ }).click();
    await questionReader.getByText('Open scope').click();
    const inScope = page.locator('.need[data-note="proof/a"]');
    await expect(field(inScope)).toHaveValue('No, skip A entirely.');
    await expect(inScope.getByText('Send answer')).toBeDisabled();
    await expect(inScope.locator('input:checked')).toHaveCount(0);
    await page.goBack();
    await questionReader.getByText('Send answer').waitFor();
    await expect(questionReader.getByText('Send answer')).toBeDisabled();
    await page.keyboard.press('Escape');
    await questionReader.waitFor({ state: 'hidden' });
    assert.deepEqual(otherWrites, []);
    console.log('✔ an unselected answer stays unselected in Notes and back in the reader');

    const legacy = card('legacy');
    await record(legacy);
    await no(legacy).check();
    await field(legacy).fill('Keep legacy behavior');
    const pending = await holdRequest('**/notes/*/answer');
    await answer(legacy).click();
    const submitted = await pending.held;
    assert.equal(submitted.request().postDataJSON().answer, 'No\n\nKeep legacy behavior');
    await switchThread();
    await submitted.fulfill({ status: 409, json: { error: 'Conflict' } });
    await expect(history).not.toHaveText(/Keep legacy behavior/, { useInnerText: true });
    await page.goBack();
    await answer(legacy).waitFor();
    await expect(legacy).toHaveText(/You left while this answer was sending[^]*No[^]*Keep legacy behavior/, { useInnerText: true });
    await expect(answer(legacy)).toBeDisabled();
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/proof%2Flegacy/answer']);
    console.log('✔ sidebar switch parks the submitted choice in its thread, without retrying after 409');

    for (const id of ['b', 'c']) {
      const el = card(id);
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
      await el.getByRole('link', { name: /Accepted QUESTION/ }).click();
      await no(questionReader).check();
      await field(questionReader).fill('B exception');
      await questionReader.getByText('Send answer').click();
      await questionReader.locator('[data-answered]').waitFor();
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
      await el.getByText('Answered · r2').waitFor();
      await checkRecovery();
      assert.deepEqual(otherWrites.splice(0), [`${fab}/v1/notes/proof%2F${id}/answer`]);
    }
    console.log('✔ reader confirmation retires only matching recovery text, including after returning');

    const design = card('image');
    await record(design);
    await postJSON('/v1/notes', { ...image, uploads: [await background('blue')] });
    const blue = design.locator('.recorded-question img[alt="blue version"]');
    await blue.waitFor();
    const src = await blue.getAttribute('src');
    await design.getByRole('radio', { name: /Yes/ }).check();
    await answer(design).click();
    await design.locator('[data-answered]').waitFor();
    await reload();
    const quote = design.locator('.answered-question');
    await quote.getByText(image.text).waitFor();
    await expect(quote).toHaveText(/blue version/, { useInnerText: true });
    await expect(quote.locator('img')).toHaveAttribute('src', src);
    await expect(design.locator('img[alt="red version"]')).toHaveCount(1);
    await expect(design.locator('.answer-quote')).toHaveText('Yes', { useInnerText: true });
    await postJSON('/v1/notes', { id: image.id, kind: 'DECISION', by: 'USER', text: 'Later design', uploads: [await background('green')] });
    await reload();
    await design.getByText(/Decision updated since/).waitFor();
    await expect(quote.locator('img')).toHaveAttribute('src', src);
    assert.deepEqual(otherWrites.splice(0), [fab + '/v1/notes/proof%2Fimage/answer']);
    assert.deepEqual(messagesSent, []);
    console.log('✔ historical Yes quotes blue after an attachment-only revision, not original red or later green');

    await postJSON('/v1/notes', question('fresh', 'Include endnotes?'));
    await visit('/notes?scope=proof%2Ffresh');
    const freshCard = page.locator('.need[data-note="proof/fresh"]');
    const recommended = freshCard.getByRole('radio', { name: /Yes/ });
    await expect(recommended).toBeChecked();
    await field(freshCard).fill('At the very end');
    await expect(recommended).toBeChecked();
    await expect(freshCard.getByText('Send answer')).toBeEnabled();
    assert.deepEqual(otherWrites, []);
    console.log('✔ fresh Notes cards retain their recommended default while adding context');
  }

  const msg = (role, text) => ({ role, text, blocks: [{ kind: 'TEXT', text }] });
  const thread = (id, title, state, age) => ({
    conversation: { id, title, state, model: 'gpt-5', updatedAt: new Date(Date.now() - age * 60000).toISOString() },
    messages: [msg('USER', title)],
  });
  const a = thread('a-1', 'How should we export orders?', 'idle', 3);
  const b = thread('b_2', 'Investigate the slow test suite', 'running', 8);
  const c = thread('c', 'Compare cache strategies', 'waiting', 18);
  const result = 'SKU,quantity,total\n' + 'A-121,3,12.00\n'.repeat(300) + 'END OF EXPORT';
  const reasoning = 'The export brief may specify a file format.';
  const longReasoning = 'Compare <formats> for the sample order.\n'.repeat(300) + 'End of comparison.';
  const signature = 'synthetic-replay-metadata';
  const answer = 'Use CSV for the first version. The orders team wants to open exports in a spreadsheet.';
  const question = 'Should the file include totals or just line items?';
  a.messages.push(
    { role: 'ASSISTANT', text: '', blocks: [
      { kind: 'THINKING', text: reasoning, signature },
      { kind: 'TOOL_CALL', callId: 'one', toolName: 'brief', arguments: { scope: 'atlas/export' } },
    ] },
    { role: 'USER', text: '', blocks: [{ kind: 'TOOL_RESULT', callId: 'one', text: result }] },
    { role: 'ASSISTANT', text: answer + question, blocks: [
      { kind: 'TEXT', text: answer },
      { kind: 'THINKING', text: longReasoning, signature },
      { kind: 'TEXT', text: question },
      { kind: 'THINKING', signature },
    ] },
  );
  b.messages.push(msg('ASSISTANT', 'Checking the test timings.'));
  const threads = [a, b, c];
  let reject = false, lose = false, hold, offline = false;
  await page.route('**/v1/conversations**', async route => {
    const request = route.request();
    const [, , , id, action] = new URL(request.url()).pathname.split('/');
    const item = threads.find(d => d.conversation.id === id);
    const reply = (json, status = 200) => route.fulfill({ status, json });
    if (request.method() === 'GET') {
      if (action === 'live') return route.fulfill({ status: 204 });
      if (action === 'prompts') return reply({ error: 'queue unavailable' }, 503);
      reads.push(id);
      if (offline) return route.abort();
      if (!id) return reply({ conversations: threads.map(d => d.conversation) });
      return item ? reply(item) : reply({ error: 'No such conversation' }, 404);
    }
    assert.equal(request.method(), 'POST');
    const body = request.postDataJSON();
    writes.push({ id, action, body });
    if (reject) return reply({ error: 'Chief is already busy' }, 409);
    if (!id) {
      const created = thread('new-42', body.text, 'running', 0);
      created.conversation.model = body.model || '';
      created.messages[0].turnState = 'running';
      threads.unshift(created);
      return reply(created, 202);
    }
    if (hold) await hold.promise;
    assert(['messages', 'pause', 'resume', 'retry'].includes(action));
    if (action === 'retry') delete item.error;
    if (id === 'new-42' && action === 'messages') {
      item.messages.push({ ...msg('USER', body.text), sendState: 'pending', ref: `#${item.messages.length}` });
    } else {
      if (action === 'messages') item.messages.push(msg('USER', body.text));
      item.conversation.state = action === 'pause' ? 'paused' : 'running';
      for (const m of item.messages) {
        if (m.sendState === 'pending') m.sendState = action === 'pause' ? 'interrupted' : 'confirmed';
      }
    }
    item.conversation.updatedAt = new Date().toISOString();
    if (lose) return route.abort(); // committed but delivery is unconfirmed
    return reply(item, action === 'messages' ? 202 : 200);
  });

  // Late search responses must not replace a newer query. Opening a hit
  // deep inside a long tool result scrolls both the history and the result.
  const delayed = Promise.withResolvers();
  const searchPath = '**/v1/conversations/search?*';
  await page.route(searchPath, async route => {
    if (new URL(route.request().url()).searchParams.get('q') === 'old') {
      await delayed.promise;
      return route.fulfill({ json: { hits: [], more: false } });
    }
    const hit = { ...a.conversation, message: 2, block: 0, kind: 'result', match: 'END OF EXPORT' };
    return route.fulfill({ json: { hits: [hit], more: false } });
  });
  await visit('/conversations');
  await include.check();
  const oldRequest = page.waitForRequest('**/search?q=old&*');
  await search.fill('old');
  await oldRequest;
  await search.fill('end of export');
  await hits.click();
  await focused('#chat-match');
  const late = page.waitForResponse('**/search?q=old&*');
  delayed.resolve();
  await late;
  await page.waitForFunction(() => {
    const mark = document.getElementById('chat-match');
    if (!mark) return false;
    const pos = mark.getBoundingClientRect();
    return ['pre', '.chat-history'].every(selector => {
      const rect = mark.closest(selector).getBoundingClientRect();
      return pos.top >= rect.top && pos.bottom <= rect.bottom;
    });
  });
  await button('Back to results').click();
  await focused('#chat-result');
  await expect(search).toHaveValue('end of export');
  await page.unroute(searchPath);

  // The result was captured with two receipts immediately after the input.
  // By the time it opens a step has landed ahead of both identical sends.
  const moved = thread('moved', 'Check timings', 'idle', 1);
  const repeated = 'Check the slowest timing';
  moved.messages.push(msg('ASSISTANT', repeated),
    { ...msg('USER', repeated), sendState: 'uncertain' },
    { ...msg('USER', repeated), sendState: 'confirmed', ref: '#2' });
  threads.push(moved);
  await page.route(searchPath, route => route.fulfill({ json: { more: false, hits: [
    { ...moved.conversation, message: 2, block: 0, kind: 'user', followup: 2, match: repeated },
  ] } }), { times: 1 });
  await search.fill(repeated);
  await hits.click();
  await focused('.mine #chat-match');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
  threads.pop();
  console.log('✔ search follows a queued message past a new step and an identical uncertain send');

  const review = thread('review', 'How did the migration rehearsal go?', 'idle', 1);
  review.messages[0] = { ...msg('USER', 'How did the **migration rehearsal** go?'), turnState: 'idle' };
  const call = i => ({ kind: 'TOOL_CALL', callId: `q${i}`, toolName: 'query', arguments: { batch: i } });
  const output = i => ({ kind: 'TOOL_RESULT', callId: `q${i}`, errored: i % 10 === 0,
    text: i % 10 === 0 ? `**Timeout** reading batch <${i}>` : `Batch ${i} balanced.` });
  for (let i = 0; i < 31; i += 2) {
    const pair = i === 30 ? [i] : [i, i + 1];
    review.messages.push(
      { role: 'ASSISTANT', blocks: [{ kind: 'THINKING', text: `Check batch ${i}.` }, ...pair.map(call)] },
      { role: 'USER', blocks: pair.reverse().map(output) },
    );
  }
  review.messages.push(msg('ASSISTANT', [
    'All **three batches** balanced. The retries succeeded.',
    '## Ready for staging',
    'Before switching the dashboard:',
    '- Check `order_id` against the [reference](https://example.org/orders).\n- Compare totals before cutover.',
    'Keep the *old* table until the next backup.',
    'Here are the results by region:',
    '| Batch | Orders | Difference |\n| --- | ---: | ---: |\n| North | 512 | 0 |\n| South | 384 | 0 |\n| West | 256 | 0 |',
    'Expect **1,152 orders** in the new table.',
    '### Verify the count',
    '```sql\nSELECT COUNT(*) FROM orders;\n```',
  ].join('\n\n')));
  threads.unshift(review);
  await visit('/conversations/review');
  await history.getByRole('heading', { name: 'Ready for staging' }).waitFor();
  await expect(history.locator('.mine p strong')).toHaveText('migration rehearsal');
  await expect(history.locator('em')).toHaveText('old');
  await expect(history.locator('li')).toHaveCount(2);
  await expect(history.locator('li code')).toHaveText('order_id');
  await expect(history.locator('tbody tr')).toHaveCount(3);
  await expect(history.locator('a')).toHaveAttribute('href', 'https://example.org/orders');
  assert.equal((await history.locator('pre code').textContent()).trim(), 'SELECT COUNT(*) FROM orders;');
  const activity = history.locator('.chat-activity > summary');
  const summary = 'Worked through 31 tool calls · 4 errors';
  await expect(history.locator('summary:visible')).toHaveText([summary], { useInnerText: true });
  await expect(history.locator('.chat-message > strong')).toHaveText(['You', 'Chief'], { useInnerText: true });
  await history.evaluate(el => { el.scrollTop = 0; });
  const mixed = history.locator('.chat-message:not(.mine) .markdown');
  for (const [size, width, height] of [['desktop', 1280, 1040], ['mobile', 375, 812]]) {
    await page.setViewportSize({ width, height });
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await mixed.evaluate(el => el.scrollIntoView({ block: 'start' }));
      await shot(`review-${size}-${colorScheme}`);
      assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
      await mixed.evaluate(el => {
        const gap = selector => {
          const block = el.querySelector(selector);
          return block.getBoundingClientRect().top - block.previousElementSibling.getBoundingClientRect().bottom;
        };
        const paragraph = gap('p + p');
        if (!(gap('p + h2') > paragraph && paragraph > gap('h2 + p') && gap('h2 + p') > 0 &&
              gap('p + ul') < paragraph && gap('ul + p') >= paragraph &&
              gap('p + .chat-table') >= paragraph && gap('.chat-table + p') >= paragraph)) {
          throw new Error('Mixed Markdown lost its block spacing');
        }
      });
    }
  }
  await page.setViewportSize({ width: 1280, height: 840 });
  await history.evaluate(el => { el.scrollTop = 0; });
  await activity.press('Enter');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await history.getByText('Check batch 0.').waitFor();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Enter');
  const failure = history.locator('.chat-detail.errored').first();
  await expect(failure.locator('pre')).toHaveText([JSON.stringify(call(0).arguments), output(0).text]);
  await expect(failure.locator('strong')).toHaveCount(0);
  await shot('review-expanded');
  await page.emulateMedia({ colorScheme: 'light' });
  await page.waitForSelector('html[data-variant="light"]');

  // A new turn reuses an ID. Append a result while the reader is inside an
  // earlier call; both the nested disclosures and focus should survive polling.
  review.messages.push(
    { ...msg('USER', 'Check again.'), turnState: 'running' },
    { role: 'ASSISTANT', blocks: [call(0), { kind: 'TEXT', text: 'Checking again.' }, call(1)] },
  );
  review.conversation.state = 'running';
  await button('Interrupt').waitFor();
  await expect(activity).toHaveText([summary, 'Worked through 1 tool call', 'Worked through 1 tool call'], { useInnerText: true });
  await expect(history.getByText('No result recorded')).toHaveCount(2);
  review.messages.push({ role: 'USER', blocks: [output(1), output(0)] });
  await history.getByText('Worked through 1 tool call · 1 error').waitFor();
  assert.deepEqual(await history.locator('.chat-message:last-child > .prose, .chat-message:last-child > details > summary').allInnerTexts(),
    ['Worked through 1 tool call · 1 error', 'Checking again.', 'Worked through 1 tool call']);
  await expect(history.getByText('No result recorded')).toHaveCount(0);
  await expect(activity.first()).toHaveText(summary, { useInnerText: true });
  await expect(history.locator('details[open]')).toHaveCount(3);
  assert(await failure.locator('summary').evaluate(el => el === document.activeElement));
  assert.equal(await history.evaluate(el => el.scrollTop), 0);
  await expect(failure.locator('pre')).toHaveCount(2);
  console.log('✔ 31 calls across steps, paired errors, keyboard, focus, poll, prose boundaries and reused IDs');

  const remote = [];
  await page.route('https://example.org/**', route => { remote.push(route.request().url()); return route.abort(); });
  review.messages.push(
    msg('ASSISTANT', '![diagram](https://example.org/image) [unsafe](javascript:void) [file](data:text/plain,hello)'),
    msg('ASSISTANT', '<img src="https://example.org/raw">'),
    msg('ASSISTANT', '<b>not markup</b>'),
    msg('ASSISTANT', '3. Deploy\n4. ' + 'long'.repeat(200)),
    msg('ASSISTANT', 'Use `echo "a   b"`.'),
    msg('ASSISTANT', '| Region | Orders |\n| --- | ---: |\n| ' + 'region'.repeat(30) + ' | 100 |'),
    msg('ASSISTANT', '[INFO]: completed'),
    msg('ASSISTANT', '<!-- use a heading -->'),
  );
  await reload();
  assert.equal(await history.locator('ol').evaluate(el => el.start), 3);
  await page.setViewportSize({ width: 375, height: 812 });
  assert(await history.locator('.chat-table').last().evaluate(el => {
    el.scrollLeft = 100;
    return el.scrollLeft > 0 && document.documentElement.scrollWidth <= innerWidth;
  }));
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.setViewportSize({ width: 1280, height: 840 });
  await expect(history.locator('p code')).toHaveText('echo "a   b"', { useInnerText: true });
  assert.deepEqual((await history.locator('.prose').allInnerTexts()).slice(-2), ['[INFO]: completed', '<!-- use a heading -->']);
  await expect(history.locator('img, b')).toHaveCount(0);
  await expect(history.locator('a')).toHaveCount(1);
  await expect(history).toHaveText(/diagram/, { useInnerText: true });
  assert.deepEqual(remote, []);
  await page.unroute('https://example.org/**');
  console.log('✔ Markdown in both roles, numbering, code spacing, table, literal fallback and no raw HTML, unsafe links or image requests');

  // Load a saved reply and follow its report in a new tab, as in Delivery.
  const reportPath = '/r/atlas/v2.1/order_export/check-totals/report.html';
  const reportURL = new URL(reportPath, page.url()).href;
  await page.context().route(reportURL, route => route.fulfill({
    contentType: 'text/html', body: '<h1>Order totals verified</h1>',
  }), { times: 1 });
  review.messages.push(msg('ASSISTANT', [
    `[Final report](${reportPath})`, '[Other](/settings)', '[Relative](report.html)',
    '[Wrong file](/r/atlas/log.html)', '[Traversal](/r/atlas/../orders/report.html)',
    '[Empty segment](/r/atlas//orders/report.html)', '[Branch](/r/atlas/1-orders/report.html)',
  ].join(' ')));
  await reload();
  const reply = history.locator('p').filter({ hasText: 'Final report' });
  await expect(reply).toHaveText('Final report Other Relative Wrong file Traversal Empty segment Branch', { useInnerText: true });
  await expect(reply.locator('a')).toHaveText(['Final report']);
  const popup = page.waitForEvent('popup');
  await reply.getByRole('link', { name: 'Final report' }).click();
  const reportTab = await popup;
  await reportTab.waitForURL(reportURL);
  await expect(reportTab.locator('h1')).toHaveText('Order totals verified', { useInnerText: true });
  await reportTab.close();
  console.log('✔ saved Markdown opens the nested final report alone, not arbitrary relative paths');

  // One structured reply exceeding both former cutoffs: 32,768 characters and 512 delimiters.
  const batches = Array.from({ length: 160 }, (_, i) => [
    `## Batch ${i + 1}`,
    `All **${500 + i} orders** matched the source records. The totals include refunds and exclude cancelled orders.`,
    '- Compare `order_id` values against the export.\n- Keep the staging copy until the next backup finishes.',
  ].join('\n\n'));
  review.messages.push(msg('ASSISTANT', batches.join('\n\n')));
  const checkReport = async () => {
    await button('Interrupt').waitFor();
    const report = history.locator('.chat-message:not(.mine) .prose').last();
    await expect(report.locator('h2')).toHaveCount(batches.length);
    await expect(report.locator('p strong').last()).toHaveText('659 orders', { useInnerText: true });
    await expect(report.locator('li code').last()).toHaveText('order_id', { useInnerText: true });
    assert(await box.isEditable());
  };
  await reload();
  await checkReport();
  await link('a-1').click();
  await history.getByText(answer).waitFor();
  await link('review').click();
  await checkReport();
  threads.shift();
  console.log('✔ long structured reply renders as Markdown after reload and reopening a running thread');

  // Synthetic snapshots, dispatched on the actual EventSource after the
  // 204 fallback. The recording check covers Dagger's exporter separately.
  await visit('/conversations/b_2');
  await page.waitForFunction(() => window.reply?.readyState === EventSource.CLOSED);
  const preview = history.locator('.chat-preview');
  const thought = { kind: 'THINKING', text: 'Compare the timing samples.' };
  const partial = 'The **longest test** takes `12 seconds`.';
  const update = (text, base = 2) => page.evaluate(frame => {
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  }, base === 2
    ? { base, tools: 2, blocks: [thought, { kind: 'TEXT', text }] }
    : { base, tools: 0, blocks: [{ kind: 'TEXT', text }] });
  await update('The **longest');
  await preview.getByText('The **longest').waitFor();
  await preview.getByText('Reasoning').click();
  await update(partial);
  await expect(preview.locator('p strong')).toHaveText('longest test', { useInnerText: true });
  await expect(preview.locator('p code')).toHaveText('12 seconds', { useInnerText: true });
  await preview.getByText(thought.text).waitFor();
  await preview.getByText('2 tool calls', { exact: true }).waitFor();
  await expect(history.locator('.chat-message > strong:visible')).toHaveText(['You', 'Chief'], { useInnerText: true });
  await expect(history).not.toHaveText(/live preview/i, { useInnerText: true });
  await expect(preview.locator('summary')).toHaveText(['Reasoning']);
  await shot('reply-light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('reply-dark');
  await page.emulateMedia({ colorScheme: 'light' });
  await page.evaluate(() => window.reply.dispatchEvent(new Event('error')));
  await preview.waitFor({ state: 'detached' });
  await update(partial);
  await preview.locator('p code').waitFor();
  b.messages.push(
    { role: 'ASSISTANT', blocks: [thought, { kind: 'TEXT', text: partial + ' Confirmed.' }, call(1), call(2)] },
    { role: 'USER', blocks: [output(2), output(1)] },
  );
  await update('Another step.', b.messages.length);
  await preview.getByText('Another step.').waitFor();
  await update('Stale');
  assert.deepEqual(await history.locator('.prose').allTextContents(), [
    b.conversation.title, 'Checking the test timings.', 'The longest test takes 12 seconds. Confirmed.', 'Another step.',
  ]);
  await expect(history.locator('p strong')).toHaveText('longest test', { useInnerText: true });
  await history.getByText('Reasoning').click();
  await history.getByText(thought.text).waitFor();
  await expect(activity).toHaveText(['Worked through 2 tool calls'], { useInnerText: true });
  await activity.click();
  await history.getByText('query', { exact: true }).first().click();
  await history.getByText(output(1).text).waitFor();
  await expect(history).not.toHaveText(/Stale/, { useInnerText: true });
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await update('Wrong thread');
  await expect(history).not.toHaveText(/Wrong thread|Another step/, { useInnerText: true });
  b.messages.splice(2);
  console.log('✔ partial Markdown, reasoning, disconnect, saved prose and grouped calls without duplicates, navigation');

  // These are separate documents, not SPA transitions. Back restores A's
  // frozen Elm app, which hasn't seen B's edits.
  await visit('/conversations/a-1');
  await box.fill('Draft A');
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  await visit('/conversations/b_2');
  await box.fill('Draft B');
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await expect(box).toHaveValue('Draft A');
  await box.fill('Edit A');
  await link('b_2').click();
  await history.getByText(/slow test/).waitFor();
  await expect(box).toHaveValue('Draft B');
  await reload();
  await expect(box).toHaveValue('Draft B');
  await box.fill('');
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await expect(box).toHaveValue('Edit A');
  await box.fill('');
  console.log('✔ cross-document Back preserves both drafts in memory and storage');

  await visit('/');
  const dot = page.locator('nav .working[href="/conversations"]');
  await dot.waitFor();
  // Let the initial index read finish before EventSource opens.
  const openFeed = Promise.withResolvers();
  await page.route('**/v1/events?*', async route => { await openFeed.promise; await route.continue(); });
  reads.length = 0;
  await reload();
  await dot.waitFor();
  openFeed.resolve();
  await page.locator('.live.up').waitFor();
  await page.unroute('**/v1/events?*');
  assert.deepEqual(reads, [undefined], 'one startup summary request');
  const states = threads.map(t => t.conversation.state);
  threads.forEach(t => { t.conversation.state = 'idle'; });
  await page.evaluate(() => {
    window.feed.dispatchEvent(new Event('error'));
    window.feed.dispatchEvent(new Event('open'));
  });
  await dot.waitFor({ state: 'detached' });
  threads.forEach((t, i) => { t.conversation.state = states[i]; });
  console.log('✔ one startup read, activity on Home load, reload and reconnect');

  // Home's feed is closed while the document is frozen. No later event
  // should be necessary to see a TASK created in the meantime.
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  await visit('/how-it-works');
  const note = await page.request.post('/v1/notes', { data: {
    id: 'atlas/while-away', kind: 'TASK', text: 'Ready while away', labels: ['repo:sample/atlas'],
  } });
  assert.equal(note.status(), 201);
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await page.locator('[data-queue="Ready"]').click();
  await page.locator('[data-item="ready:atlas/while-away"]').waitFor();
  await page.keyboard.press('Escape');
  await dot.waitFor();
  console.log('✔ cached Home refreshes both Ready and chief activity on Back');
  await page.locator('.chief-link').click();
  await link('a-1').waitFor();
  await trigger.waitFor();
  await shot('starter');
  await box.fill('Unrelated new draft');
  for (const kind of ['note', 'scope', 'workstream']) {
    await visit(`/conversations?kind=${kind}&ref=atlas%2Fexport`);
    assert((await box.inputValue()).includes(`${kind} /atlas/export`));
    await box.fill(`My ${kind} draft`);
    await reload();
    await expect(box).toHaveValue(`My ${kind} draft`);
  }
  await page.locator('nav [href="/conversations"]').click();
  await page.waitForFunction(() => document.querySelector('.chat-composer textarea')?.value === 'Unrelated new draft');
  assert.deepEqual([...writes, ...otherWrites], []);
  console.log('✔ editable, independent Discuss drafts, no actions on visit or reload');

  await box.fill('Review the migration plan');
  const model = 'anthropic/claude-opus-4.6';
  await trigger.press('Enter');
  assert(await picker.evaluate(el => el === document.activeElement));
  await picker.fill(model);
  await page.getByRole('option', { name: /OpenRouter/ }).first().waitFor();
  await picker.press('Enter');
  assert(await trigger.evaluate(el => el === document.activeElement));
  await trigger.click();
  await effort.selectOption('high');
  await picker.fill('not-in-the-catalogue');
  await page.getByText('No matching models').waitFor();
  await picker.press('Enter');
  await picker.press('Escape');
  await checkPicker();
  await reload();
  await trigger.filter({ hasText: /Claude Opus 4.6.*OpenRouter.*High/ }).waitFor();
  await trigger.click();
  await expect(picker).toHaveValue('');
  await expect(effort).toHaveValue('high');
  await box.click();
  await picker.waitFor({ state: 'hidden' });
  assert.deepEqual(writes, []);
  await trigger.click();
  await picker.fill('gemini-2.5-flash');
  await page.locator('model-options [role=option]').first().waitFor();
  await picker.press('Control+Enter'); // Send the saved choice, not the highlighted result.
  await page.waitForURL('/conversations/new-42');
  await button('Interrupt').waitFor();
  assert.deepEqual(writes, [{ id: undefined, action: undefined, body: { text: 'Review the migration plan', model, provider: 'openrouter', effort: 'high' } }]);
  const primary = async name => {
    const action = button(name);
    await action.waitFor();
    await expect(action).toBeEnabled();
    await expect(page.locator('.chat-box button')).toHaveCount(1);
    assert(await action.evaluate(el => el.matches('.chat-composer .btn-primary')));
    await expect(button('Pause')).toHaveCount(0);
    return action;
  };
  const blankAction = async name => {
    const action = await primary(name);
    await expect(action).toHaveAttribute('type', 'button');
    await box.press('Control+Enter');
    await box.fill('  \n');
    await box.press('Control+Enter');
    await box.evaluate(el => el.form.requestSubmit());
    await action.press('Control+Enter');
    await box.fill('One more thing');
    await primary('Send');
    await expect(action).toHaveCount(0);
    await box.clear();
    return primary(name);
  };
  const interrupt = await blankAction('Interrupt');
  await expect(interrupt).toHaveAttribute('title', 'Interrupt');
  await expect(interrupt).toHaveAttribute('aria-label', 'Interrupt');
  assert(await interrupt.evaluate(el => el.offsetWidth === el.offsetHeight && !!el.querySelector('svg')));
  assert.equal(writes.length, 1);
  const followup = 'Check the staging plan.';
  await box.fill(followup);
  await box.press('Control+Enter');
  await history.getByText('You · #1 · Pending').waitFor();
  await interrupt.click();
  await history.getByText('You · #1 · Interrupted').waitFor();
  await history.getByText(/Discarded before the chief read it/).waitFor();
  const resume = await blankAction('Resume');
  assert.equal(writes.length, 3);
  await box.fill('Start with rollback options.');
  await send.click();
  await history.getByText('You · #2 · Pending').waitFor();
  await resume.waitFor();
  await shot('interrupt-discarded');
  await resume.click();
  await primary('Interrupt');
  await history.getByText('You · #2 · Confirmed').waitFor();
  await expect(history.getByText('You · #1 · Interrupted')).toBeVisible();
  assert.deepEqual(writes.slice(1), [
    { id: 'new-42', action: 'messages', body: { text: followup } },
    { id: 'new-42', action: 'pause', body: {} },
    { id: 'new-42', action: 'messages', body: { text: 'Start with rollback options.', pausedTurn: 1 } },
    { id: 'new-42', action: 'resume', body: {} },
  ]);
  await expect(box).toHaveValue('');
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  const checkBlocks = async () => {
    await history.getByText(answer).waitFor();
    assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
      a.conversation.title, 'Worked through 1 tool call', 'Reasoning', 'brief', answer, 'Reasoning', question,
    ]);
    assert(!(await history.innerHTML()).includes(signature));
    await expect(history.locator('details[open]')).toHaveCount(0);
  };
  const reasoningLabels = history.getByText('Reasoning', { exact: true });
  await checkBlocks();
  await history.locator('.chat-activity > summary').click();
  await reasoningLabels.first().click();
  await history.getByText(reasoning).waitFor();
  await shot('reasoning');
  await reload();
  await checkBlocks();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await history.locator('.chat-activity > summary').click();
  await reasoningLabels.first().click();
  await history.getByText(reasoning).waitFor();
  await history.getByText('brief', { exact: true }).click();
  await history.getByText(/atlas\/export/).waitFor();
  await shot('thread');
  await reasoningLabels.last().click();
  const longBlock = history.locator('pre').filter({ hasText: 'End of comparison.' });
  await longBlock.waitFor();
  await expect(longBlock).toHaveText(longReasoning);
  assert(await longBlock.evaluate(el => {
    el.scrollTop = el.scrollHeight;
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 1;
  }));
  await expect(history.locator('pre').filter({ hasText: 'END OF EXPORT' })).toHaveText(result);
  await box.fill('Include totals');
  await link('b_2').click();
  await history.getByText(/slow test/).waitFor();
  await expect(box).toHaveValue('');
  await box.fill('Only integration tests');
  await reload();
  await expect(box).toHaveValue('Only integration tests');
  await history.getByText('Checking the test timings.').waitFor();
  await expect(reasoningLabels).toHaveCount(0);
  assert(!(await history.innerText()).includes('CSV'));
  console.log('✔ ordered reasoning, full text after reload, no signatures or placeholders');
  await page.setViewportSize({ width: 375, height: 812 });
  await shot('mobile');
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await expect(box).toHaveValue('Include totals');
  await page.setViewportSize({ width: 1280, height: 840 });
  console.log('✔ model, create, pause/resume without send, full tool blocks, isolated threads and reload');

  reject = true;
  await send.click();
  await page.getByText('Chief is already busy').waitFor();
  await expect(box).toHaveValue('Include totals');
  reject = false;
  hold = Promise.withResolvers();
  await send.click();
  await page.locator('.chat-composer textarea:disabled').waitFor();
  await link('b_2').click();
  await history.getByText(/slow test/).waitFor();
  hold.resolve();
  await link('a-1').getByText('running', { exact: true }).waitFor();
  await expect(box).toHaveValue('Only integration tests');
  assert(!(await history.innerText()).includes('totals'));
  assert.deepEqual(writes.at(-1), { id: 'a-1', action: 'messages', body: { text: 'Include totals' } });
  a.conversation.state = 'interrupted';
  a.messages.push({ ...msg('USER', 'What about the fees?'), sendState: 'uncertain', ref: '#4' });
  a.error = 'Connection closed';
  await link('a-1').getByText('interrupted').waitFor(); // polling, no SSE
  await link('a-1').click();
  await page.getByText(/Turn interrupted/).waitFor();
  await history.getByText('Include totals', { exact: true }).waitFor();
  await history.getByText(/Delivery uncertain/).waitFor();
  await expect(box).toHaveValue('');
  await box.fill('Check progress first');
  lose = true;
  await send.click();
  await page.getByText(/Outcome unknown/).waitFor();
  lose = false;
  await history.getByText('Check progress first').waitFor();
  await primary('Send');
  await expect(button('Interrupt')).toHaveCount(0);
  a.conversation.state = 'idle';
  await reload();
  await page.getByText(/Outcome unknown/).waitFor();
  await expect(box).toHaveValue('Check progress first');
  offline = true;
  await page.getByText(/Showing last update/).waitFor();
  await expect(send).toBeDisabled();
  offline = false;
  a.conversation.state = 'failed';
  a.error = 'stream error: stream ID 39; INTERNAL_ERROR; received from peer\n<provider> connection reset';
  const retry = button('Retry');
  const raw = page.locator('.chat-progress .chat-warning');
  await retry.waitFor();
  await expect(raw).toHaveText(a.error);
  await expect(box).toHaveValue('Check progress first');
  assert.equal(writes.length, 8);
  hold = Promise.withResolvers();
  const failedAt = a.conversation.updatedAt;
  const retrying = page.waitForRequest(r => r.url().endsWith('/a-1/retry'));
  await retry.click();
  assert.deepEqual((await retrying).postDataJSON(), { failedAt });
  await page.locator('.chat-composer textarea:disabled').waitFor();
  assert(await retry.isDisabled() && await send.isDisabled());
  hold.resolve();
  await page.getByText(/Chief is working/).waitFor();
  await expect(retry).toHaveCount(0);
  await expect(raw).toHaveCount(0);
  a.conversation.state = 'idle';
  a.messages.push(msg('ASSISTANT', 'The export includes totals.'));
  await history.getByText('The export includes totals.').waitFor();
  await expect(box).toHaveValue('Check progress first');
  await expect(retry).toHaveCount(0);
  console.log('✔ interrupted, uncertain delivery, reconnect, raw failure and retry without sending the draft');

  // Don't move a reader inspecting earlier tool results. Latest opts back in.
  await history.locator('.chat-activity > summary').click();
  await history.getByText('brief', { exact: true }).click();
  await history.evaluate(el => { el.scrollTop = 0; });
  const append = text => {
    a.messages.push(msg('ASSISTANT', text));
    a.conversation.updatedAt = new Date().toISOString();
  };
  append('```sql\n' + 'SELECT total FROM orders;\n'.repeat(60) + '```\nReady for review.');
  await history.locator('.chat-code').waitFor();
  assert(await history.locator('details[open]').count());
  assert.equal(await history.evaluate(el => el.scrollTop), 0);
  await button('Latest ↓').click();
  await page.waitForFunction(() => {
    const el = document.querySelector('.chat-history');
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 1;
  });
  await visit('/conversations/c');
  const fallback = page.locator('.chat-prompts').getByRole('link', { name: 'Needs you' });
  await fallback.waitFor();
  await page.locator('.live.up').waitFor();
  await link('c').waitFor();
  reads.length = 0;
  await page.evaluate(async () => {
    for (let n = 0; n < 4; n++) {
      window.feed.dispatchEvent(new Event('agent.state'));
      await new Promise(resolve => setTimeout(resolve, 350));
    }
  });
  // At most one scheduled poll, never a refresh per unrelated SSE entry.
  assert(reads.length <= 2, `unexpected conversation reads: ${JSON.stringify(reads)}`);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.route('**/v1/workstreams', async route => {
    const { workstreams } = await (await route.fetch()).json();
    await new Promise(resolve => setTimeout(resolve, 400));
    await route.fulfill({ json: { workstreams: Array.from({ length: 16 }, (_, i) =>
      ({ ...workstreams[0], id: `board-${i}`, phase: 'build' })) } });
  });
  await fallback.click();
  await page.waitForURL('/#needs-you');
  await page.locator('[data-queue="Build"]').getByText('16').waitFor();
  await page.locator('[data-tab="Needs you"][aria-pressed=true]').waitFor();
  await page.waitForFunction(() => {
    const top = document.querySelector('#needs-you').getBoundingClientRect().top;
    return top >= 56 && top < innerHeight / 2;
  });
  await page.unroute('**/v1/workstreams');
  await page.setViewportSize({ width: 1280, height: 840 });
  console.log('✔ unrelated SSE does not refetch conversations; delayed board leaves mobile prompts in view');
  await visit('/conversations/missing');
  await page.getByText(/No such conversation/).waitFor();
  assert.deepEqual(otherWrites, []);
  await page.getByLabel('colour scheme').click();
  await page.locator('.menu button').last().click();
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await shot('alternate');
  await page.locator('nav [href="/"]').click();
  await button('New workstream').click();
  await page.locator('[name=title]').fill('Keep ordinary Start');
  await page.locator('#composer-repo').fill('sample/atlas');
  await page.locator('#composer-start').click();
  await page.locator('.composer-status').getByText(/Started/).waitFor();
  assert.equal(writes.length, 9);

  // The first document's send must not clear a newer edit to the same key.
  await visit('/conversations/a-1?first');
  await box.fill('Slow send');
  hold = Promise.withResolvers();
  const started = page.waitForRequest(r => r.url().endsWith('/a-1/messages') && r.method() === 'POST');
  await send.click();
  await started;
  await visit('/conversations/a-1');
  await expect(box).toHaveValue('Slow send');
  await box.fill('Unsent after submit');
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  hold.resolve();
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => location.search === '?first');
  await history.getByText('Slow send').waitFor();
  await expect(box).toHaveValue('Unsent after submit');
  await page.goForward({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await expect(box).toHaveValue('Unsent after submit');
  await reload();
  await expect(box).toHaveValue('Unsent after submit');
  assert.equal(writes.length, 10);
  console.log('✔ delayed receipt preserves the next draft across Back, Forward and reload');
  assert.deepEqual(errors, []);
  console.log('✔ pending prompt link, missing conversation, alternate scheme, real demo Start');
  await liveTabs(browser, fab);
});

// Real, long-lived HTTP/1.1 responses sharing one browser connection pool.
// Headless pages don't background each other, so drive visibility explicitly.
async function liveTabs(browser, fab) {
  const context = await browser.newContext();
  context.setDefaultTimeout(5000);
  const conversation = { id: 'stream', title: 'Timing', state: 'running', model: 'fixture', updatedAt: new Date().toISOString() };
  const input = { role: 'USER', text: 'Check timings', turnState: 'running' };
  const messages = [input];
  const activity = [];
  const feeds = new Set(), replies = new Set();
  const pauses = [];
  let delay = false, subscriptions = 0;
  const workstream = { id: 'atlas/export', title: 'Export', phase: 'build', createdAt: conversation.updatedAt };
  const push = (res, frame) => res.write(`data: ${JSON.stringify(frame)}\n\n`);
  const frame = text => ({ base: messages.length, blocks: [{ kind: 'TEXT', text }], tools: 0 });
  const server = createServer(async (req, res) => {
    const path = req.url.split('?')[0];
    if (path === '/v1/events' || path.endsWith('/live')) {
      const streams = path.endsWith('/live') ? replies : feeds;
      streams.add(res);
      res.on('close', () => streams.delete(res));
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.write(': held open\n\n');
      if (streams === replies) push(res, frame(`Preview ${++subscriptions}`));
      return;
    }
    if (path === '/v1/activity') {
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(activity));
      return;
    }
    if (path === `/v1/workstreams/${encodeURIComponent(workstream.id)}`) {
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify({ workstream }));
      return;
    }
    if (path.startsWith('/v1/conversations')) {
      if (path === '/v1/conversations/stream/messages' && req.method === 'POST') {
        let body = '';
        for await (const chunk of req) body += chunk;
        messages.push({ role: 'USER', text: JSON.parse(body).text, sendState: 'pending', ref: '#1' });
        res.statusCode = 202;
      }
      if (path === '/v1/conversations/stream/pause' && req.method === 'POST') {
        pauses.push({ feeds: feeds.size, replies: replies.size });
        conversation.state = 'paused';
      }
      if (delay && path.endsWith('/stream')) await new Promise(resolve => setTimeout(resolve, 250));
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(path === '/v1/conversations' ? { conversations: [conversation] } : { conversation, messages }));
      return;
    }
    const upstream = await fetch(`${fab}${req.url}`);
    res.writeHead(upstream.status, { 'Content-Type': upstream.headers.get('content-type') || 'application/octet-stream' });
    res.end(Buffer.from(await upstream.arrayBuffer()));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const hide = (tab, value) => tab.evaluate(hidden => {
    Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
    document.dispatchEvent(new Event('visibilitychange'));
  }, value);
  try {
    let tab;
    for (let i = 0; i < 5; i++) {
      if (tab) {
        await hide(tab, true);
        await tab.locator('.chat-preview').waitFor({ state: 'detached' });
      }
      tab = await context.newPage();
      await tab.goto(`http://127.0.0.1:${server.address().port}/conversations/stream`);
      await tab.locator('.live.up').waitFor();
      await tab.locator('.chat-preview').getByText(`Preview ${i + 1}`).waitFor();
    }
    // Five feeds plus a live reply used to queue this POST inside Chromium.
    // Count the streams at the server before it acknowledges Interrupt.
    await tab.getByRole('button', { name: 'Interrupt' }).click();
    await tab.getByRole('button', { name: 'Resume' }).waitFor();
    assert.deepEqual(pauses, [{ feeds: 1, replies: 1 }]);
    await hide(tab, true);
    conversation.state = 'running';
    tab = context.pages()[0];
    await tab.bringToFront();
    await hide(tab, false);
    await tab.locator('.live.up').waitFor();
    await tab.getByText('Preview 6').waitFor();
    assert.equal(feeds.size, 1);
    assert.equal(replies.size, 1);

    const history = tab.locator('.chat-history');
    await expect(history.locator('.chat-message > strong:visible')).toHaveText(['You', 'Chief'], { useInnerText: true });
    await expect(history.locator('.chat-preview')).toHaveText(/^Chief\s+Preview 6$/, { useInnerText: true });
    delay = true;
    for (const terminal of [false, true]) {
      // Markdown folds soft breaks, so use a list for a tall reply.
      const text = `${terminal ? 'Final' : 'First'} line\n\n` + '- Sample timing\n'.repeat(120);
      const [stream] = replies;
      push(stream, frame(text));
      await tab.waitForFunction(() => document.querySelector('.chat-preview')?.offsetHeight > 2000);
      // The initial preview requests Latest on the next animation frame.
      // Start reading only once that scroll has actually happened.
      if (!terminal) await tab.waitForFunction(() => document.querySelector('.chat-history').scrollTop > 1000);
      const offset = await history.evaluate(h => {
        const preview = h.querySelector('.chat-preview');
        h.scrollTop += preview.getBoundingClientRect().top - h.getBoundingClientRect().top + 100;
        return h.scrollTop;
      });
      await tab.waitForTimeout(80);
      if (!terminal) {
        const top = () => history.locator('.chat-preview').evaluate(el => el.getBoundingClientRect().top);
        const before = await top();
        const composer = tab.getByRole('textbox', { name: 'Message to chief' });
        await composer.fill('Check the slowest timing');
        await composer.press('Control+Enter');
        await history.getByText('You · #1 · Pending').waitFor();
        await tab.waitForTimeout(100);
        assert.equal(await history.evaluate(h => h.scrollTop), offset);
        assert.equal(await top(), before);
        assert.equal(subscriptions, 6);
        const receipt = messages.pop();
        messages.push({ role: 'ASSISTANT', text }, { ...receipt, sendState: 'confirmed' });
      } else {
        messages.push({ role: 'ASSISTANT', text });
      }
      if (terminal) {
        // Another device sent the next turn before we saw idle.
        input.turnState = 'idle';
        messages.push({ ...input, text: 'Follow up', turnState: 'running' });
      }
      push(stream, terminal ? null : frame('Next step'));
      await tab.waitForTimeout(100);
      assert.equal(await history.evaluate(h => h.scrollTop), offset);
      await tab.locator('.chat-preview').getByText(terminal ? 'Preview 7' : 'Next step').waitFor();
      await tab.waitForTimeout(80);
      assert.equal(await history.evaluate(h => h.scrollTop), offset);
    }
    assert.equal(subscriptions, 7);
    console.log('✔ HTTP/1.1 five-tab Pause, visibility, live send without scroll or reconnect, remote follow-up and delayed preview handoff');

    // Navigate while hidden. Catch up without a new event, then check that
    // the replacement feed follows the new page and still delivers events.
    await hide(tab, true);
    await tab.evaluate(id => {
      history.pushState(null, '', `/ws/${id}`);
      dispatchEvent(new PopStateEvent('popstate'));
    }, workstream.id);
    const heading = title => tab.getByRole('heading', { name: title, exact: true }).waitFor();
    const dot = tab.locator('nav .working[href="/conversations"]');
    await heading(workstream.title);
    await dot.waitFor();
    assert.equal(feeds.size, 0);
    assert.equal(replies.size, 0);
    workstream.title = 'Updated while hidden';
    conversation.state = 'idle';
    const at = new Date().toISOString();
    activity.push({ key: 'stream:1', at, id: 'stream', title: 'Timing', state: 'idle' },
      { key: 'step:1', at, id: 'other/path', title: 'Import', from: 'build', to: 'gate' });
    await hide(tab, false);
    await heading(workstream.title);
    await dot.waitFor({ state: 'detached' });
    assert.equal(feeds.size, 1);
    assert.equal(replies.size, 0);
    const [feed] = feeds;
    assert(feed.req.url.startsWith(`/v1/events?ws=${encodeURIComponent(workstream.id)}&`), feed.req.url);
    workstream.title = 'Updated while visible';
    feed.write('event: transition\ndata: {}\n\n');
    await heading(workstream.title);
    console.log('✔ hidden navigation, missed workstream and chief activity, live updates after return');

    // The scoped feed never saw these changes. The first snapshot is silent;
    // only a new completion gets a temporary link, even across another poll.
    const live = tab.getByRole('button', { name: 'Live · Recent activity' });
    const notice = tab.locator('.activity-notice');
    const rows = tab.locator('.activity-row');
    await tab.setViewportSize({ width: 320, height: 600 });
    await live.press('Enter');
    await rows.last().waitFor();
    assert.deepEqual(await rows.evaluateAll(as => as.map(a => a.pathname)), ['/conversations/stream', '/ws/other/path']);
    await expect(rows.first().locator('.event-icon.tone-green')).toHaveCount(1);
    await expect(rows.last().locator('.event-icon.tone-purple')).toHaveCount(1);
    await expect(notice).toHaveCount(0);
    await tab.keyboard.press('Tab');
    assert(await rows.first().evaluate(a => a === document.activeElement));
    await tab.keyboard.press('Escape');
    assert(await live.evaluate(b => b === document.activeElement));
    activity.unshift({ ...activity[0], key: 'stream:2', at: new Date().toISOString(), state: 'failed' });
    await notice.waitFor();
    await expect(notice).toHaveText(/Turn failed/, { useInnerText: true });
    assert.equal(await notice.locator('.icon').evaluate(icon => getComputedStyle(icon).color),
      await rows.first().locator('.event-icon.tone-red').evaluate(icon => getComputedStyle(icon).color));
    await expect(notice).toHaveAttribute('href', '/conversations/stream');
    assert(await live.evaluate(b => b === document.activeElement));
    await tab.keyboard.press('Shift+Tab');
    activity.unshift({ ...activity[2], key: 'step:2', at: new Date().toISOString(), from: 'gate', to: 'deliver' });
    await rows.nth(3).waitFor({ state: 'attached' });
    assert(await notice.evaluate(a => a === document.activeElement));
    await expect(notice).toHaveAttribute('href', '/conversations/stream');
    await tab.keyboard.press('Tab');
    await notice.waitFor({ state: 'detached', timeout: 9000 });
    await live.click();
    await expect(rows).toHaveCount(4);
    assert(await rows.first().evaluate(a => a.getBoundingClientRect().right <= innerWidth));
    await rows.last().click();
    await tab.waitForURL('**/ws/other/path');
    await tab.locator('#recent-activity').waitFor({ state: 'hidden' });
    console.log('✔ quiet activity catch-up, linked failure, expiry and keyboard access on a narrow screen');
  } finally {
    await context.close();
    server.close();
    server.closeAllConnections();
  }
}
