// What the Conversations specs share: `chat`, a page on a demo with seeded
// conversations (fab-dev/testdata/conversation_test.go), its controls, and the
// API behind it. The chief's turns run until clock.settle(conversationId).
//
//   import { test } from '../chat.mjs';
//   test('…', async ({ chat, clock }) => {
//     const { visit, box, send } = chat;
import assert from 'node:assert/strict';
import { expect as playwright } from '@playwright/test';
import { test as base } from './fixtures.mjs';

// The page reads what another client did to a paused conversation every 5s.
export const expect = playwright.configure({ timeout: 10000 });

export const api = '/v1/conversations';
// Seeded: one read notes and was interrupted, the other two have proposals.
export const saved = 'How is the export going?';
export const startDraft = { kind: 'TASK', id: 'orders/summary', labels: ['repo:sample/atlas'], text: 'Summarize orders' };
export const questionDraft = { kind: 'QUESTION', options: ['Include', 'Exclude'], recommended: 'Exclude', blocking: true };
export const previewPNG = {
  name: 'preview.png', mimeType: 'image/png',
  buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII=', 'base64'),
};

export const height = field => field.evaluate(el => el.clientHeight);
export const inFooter = el => el.getBoundingClientRect().bottom <= el.closest('.chat-foot').getBoundingClientRect().bottom;

export const test = base.extend({
  demo: [{ held: true, seed: 'conversations' }, { option: true }],
  // Back and Forward need the back/forward cache Playwright disables.
  launchOptions: [{ ignoreDefaultArgs: ['--disable-back-forward-cache'] }, { option: true, scope: 'worker' }],
  chat: async ({ browser, fab, screens }, use) => {
    const chat = await open(browser, fab, screens);
    await use(chat);
    assert.deepEqual(chat.errors, []);
  },
});

async function open(browser, fab, screens) {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 }, colorScheme: 'light' });
  page.setDefaultTimeout(10000);
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args);
        if (this.url.endsWith('/live')) window.reply = this;
        else window.feed = this;
      }
    };
  });
  // What the page itself writes: every path, the URLs outside Conversations,
  // and the messages it sends. Not that a proposal was on screen: with one
  // pending, it says so by itself.
  const errors = [], posts = [], otherWrites = [], messagesSent = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('request', r => {
    if (r.method() === 'GET' || r.url().endsWith('/proposals/seen')) return;
    posts.push(new URL(r.url()).pathname);
    if (!r.url().includes(api)) otherWrites.push(r.url());
    if (posts.at(-1).endsWith('/messages')) messagesSent.push(r.postDataJSON().text);
  });

  const visit = path => page.goto(path, { waitUntil: 'domcontentloaded' });
  const reload = () => page.reload({ waitUntil: 'domcontentloaded' });
  const button = name => page.getByRole('button', { name, exact: true });
  // A conversation in the list: the title that opens it, and all of its entry.
  const link = id => page.locator(`.r-title[href="/conversations/${id}"]`);
  const entry = id => page.locator(`.r[data-thread="${id}"]`);
  // Pin, Unpin, Archive, Restore or Dismiss its updates, from its menu.
  const organize = async (id, action) => {
    await entry(id).hover();
    await entry(id).locator('.r-more').click();
    await page.getByRole('menuitem', { name: action, exact: true }).click();
  };
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow: ${name}`);
    await page.screenshot({ path: `${screens}/${name}.png`, animations: 'disabled' });
  };
  const focused = selector => page.waitForSelector(`${selector}:focus`);
  const history = page.locator('.chat-history');

  const box = page.getByRole('textbox', { name: 'Message to chief' });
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
  const thumb = page.locator('.chat-composer .private-thumb');
  const pastePNG = () => box.evaluate((el, bytes) => {
    const clipboardData = new DataTransfer();
    clipboardData.items.add(new File([new Uint8Array(bytes)], 'paste.png', {type: 'image/png'}));
    el.dispatchEvent(new ClipboardEvent('paste', {bubbles: true, clipboardData}));
  }, [...previewPNG.buffer]);

  // Completing a note's path in the message.
  const paths = page.getByRole('listbox', { name: 'Note paths' });
  const selectedPath = paths.getByRole('option', { selected: true });
  const noPaths = () => paths.waitFor({ state: 'detached' });
  const partialPath = page.locator('.note-mirror .chat-object');
  const pathStyle = el => [getComputedStyle(el).color, getComputedStyle(el).textDecorationLine];
  const checkInline = async token => {
    await paths.waitFor();
    await expect(partialPath).toHaveText(token);
    assert.deepEqual(await partialPath.evaluate(pathStyle), await selectedPath.locator('.chat-object').evaluate(pathStyle));
    await expect(paths).not.toHaveText(/\b(DECISION|TASK|QUESTION)\b/, { useInnerText: true });
    const line = await partialPath.boundingBox(), list = await paths.boundingBox();
    assert(list.x <= line.x && line.x <= list.x + list.width);
    assert(Math.min(Math.abs(line.y - list.y - list.height), Math.abs(list.y - line.y - line.height)) < 10);
    assert(list.x >= 0 && list.x + list.width <= page.viewportSize().width);
  };

  const related = page.locator('.chat-related');
  // Proposals: a list and the open one in a panel, a line each in the thread.
  const panel = page.locator('#review-panel');
  const row = path => panel.locator('.review-row').filter({ has: page.locator(`.note-ref[title$=" /${path}"]`) });
  const mention = path => history.locator(`.chat-ref[data-ref="${path}"]`).last();
  const draftCard = path => panel.locator(`[data-draft="${path}"]`);
  const pendingCount = count => expect(panel.locator('.review-fold')).toHaveText(count === 0 ? /^\d+ reviewed$/ : count === 1 ? '1 proposal' : count + ' proposals');

  // The API, as another client would use it.
  const getJSON = async path => (await page.request.get(path)).json();
  const postJSON = async (path, data, headers) => {
    const res = await page.request.post(path, { data, headers });
    assert(res.ok(), await res.text());
    return res.json();
  };
  const withdraw = (path, { note, version }, reason) => postJSON(path + '/withdraw',
    { turn: 1, note: { id: note.id }, version, reason }, { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' });

  return {
    page, errors, posts, otherWrites, messagesSent,
    visit, reload, button, link, entry, organize, shot, focused, history,
    archive: page.locator('.chat-archive'), // there and back
    box, send, upload, checkFooter, checkGrowth, thumb, pastePNG,
    paths, selectedPath, noPaths, partialPath, pathStyle, checkInline,
    trigger: page.getByRole('button', { name: /^Chief model and effort/ }),
    picker: page.getByRole('combobox', { name: 'Chief model' }),
    effort: page.getByRole('combobox', { name: 'Effort' }),
    search: page.getByRole('searchbox', { name: 'Search conversations' }),
    include: page.getByLabel('Include tools and reasoning'),
    hits: page.locator('.chat-results button.chat-link'),
    match: page.locator('#chat-match'),
    related, toggleRelated: related.locator(':scope > summary'),
    panel, row, mention, draftCard, pendingCount,
    rows: panel.locator('.review-row'),
    // Opens a proposal from the list, or from the thread once it has left it.
    openDraft: async path => {
      await row(path).locator('.review-open').click();
      await draftCard(path).waitFor();
      return draftCard(path);
    },
    openMention: async path => {
      await mention(path).click();
      await draftCard(path).waitFor();
      return draftCard(path);
    },
    noteText: panel.getByLabel('Note text'),
    acceptStart: button('Accept and start'),
    reader: page.locator('dialog.reader'),
    getJSON, postJSON, withdraw,
    // A seeded conversation, by how it started.
    idOf: async title => (await getJSON(api)).conversations.find(c => c.title.startsWith(title)).id,
    // A paused conversation proposing these notes, the first of them open.
    // Returns the path of its proposals.
    probe: async (notes, text = 'Review ' + notes[0].id) => {
      const { conversation } = await postJSON(api, { text });
      const path = api + '/' + conversation.id;
      await postJSON(path + '/pause', {});
      for (const note of notes) await postJSON(path + '/proposals', { turn: 1, note });
      await visit('/conversations/' + conversation.id);
      await pendingCount(notes.length);
      await expect(panel.locator('.review-row .note-path')).toHaveText(notes.map(n => n.id.split('/').pop()));
      await draftCard(notes[0].id).waitFor();
      return path + '/proposals';
    },
    // The page's next request to pattern: await held for its route.
    holdRequest: async pattern => {
      let release;
      const held = new Promise((resolve, reject) => {
        const timer = setTimeout(() => reject(new Error(`Timed out waiting for ${pattern}`)), 10000);
        release = route => {
          clearTimeout(timer);
          resolve(route);
        };
      });
      held.catch(() => {}); // the test may have failed before awaiting it
      await page.route(pattern, release, { times: 1 });
      return { held };
    },
  };
}

// mockThreads answers the page's conversation requests from threads the test
// can change under it: `a` (idle, with reasoning and a tool call), `b`
// (running) and `c` (waiting). It records reads and writes, and refuses, loses,
// holds or drops requests while reject, lose, hold (withResolvers) or offline
// is set.
export async function mockThreads(page) {
  const msg = (role, text) => ({ role, text, blocks: [{ kind: 'TEXT', text }] });
  const thread = (id, title, state, age) => ({
    conversation: { id, title, state, model: 'gpt-5', updatedAt: new Date(Date.now() - age * 60000).toISOString() },
    messages: [msg('USER', title)],
  });
  const a = thread('a-1', 'How should we export orders?', 'idle', 3);
  const b = thread('b_2', 'Investigate the slow test suite', 'running', 8);
  const c = thread('c', 'Compare cache strategies', 'waiting', 18);
  const text = {
    result: 'SKU,quantity,total\n' + 'A-121,3,12.00\n'.repeat(300) + 'END OF EXPORT',
    reasoning: 'The export brief may specify a file format.',
    longReasoning: 'Compare <formats> for the sample order.\n'.repeat(300) + 'End of comparison.',
    signature: 'synthetic-replay-metadata',
    answer: 'Use CSV for the first version. The orders team wants to open exports in a spreadsheet.',
    question: 'Should the file include totals or just line items?',
  };
  a.messages.push(
    { role: 'ASSISTANT', text: '', blocks: [
      { kind: 'THINKING', text: text.reasoning, signature: text.signature },
      { kind: 'TOOL_CALL', callId: 'one', toolName: 'brief', arguments: { scope: 'atlas/export' } },
    ] },
    { role: 'USER', text: '', blocks: [{ kind: 'TOOL_RESULT', callId: 'one', text: text.result }] },
    { role: 'ASSISTANT', text: text.answer + text.question, blocks: [
      { kind: 'TEXT', text: text.answer },
      { kind: 'THINKING', text: text.longReasoning, signature: text.signature },
      { kind: 'TEXT', text: text.question },
      { kind: 'THINKING', signature: text.signature },
    ] },
  );
  b.messages.push(msg('ASSISTANT', 'Checking the test timings.'));
  const threads = [a, b, c], reads = [], writes = [];
  const mock = {
    msg, thread, a, b, c, text, threads, reads, writes,
    reject: false, lose: false, hold: undefined, offline: false,
    // A query's call and its result, every tenth a failure.
    call: i => ({ kind: 'TOOL_CALL', callId: `q${i}`, toolName: 'query', arguments: { batch: i } }),
    output: i => ({ kind: 'TOOL_RESULT', callId: `q${i}`, errored: i % 10 === 0,
      text: i % 10 === 0 ? `**Timeout** reading batch <${i}>` : `Batch ${i} balanced.` }),
  };
  await page.route('**/v1/conversations**', async route => {
    const request = route.request();
    const [, , , id, action] = new URL(request.url()).pathname.split('/');
    const item = threads.find(d => d.conversation.id === id);
    const reply = (json, status = 200) => route.fulfill({ status, json });
    if (request.method() === 'GET') {
      if (action === 'live') return route.fulfill({ status: 204 });
      if (action === 'prompts') return reply({ error: 'queue unavailable' }, 503);
      reads.push(id);
      if (mock.offline) return route.abort();
      if (!id) return reply({ conversations: threads.map(d => d.conversation) });
      return item ? reply(item) : reply({ error: 'No such conversation' }, 404);
    }
    assert.equal(request.method(), 'POST');
    const body = request.postDataJSON();
    writes.push({ id, action, body });
    if (mock.reject) return reply({ error: 'Chief is already busy' }, 409);
    if (!id) {
      const created = thread('new-42', body.text, 'running', 0);
      created.conversation.model = body.model || '';
      created.messages[0].turnState = 'running';
      threads.unshift(created);
      return reply(created, 202);
    }
    if (mock.hold) await mock.hold.promise;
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
    if (mock.lose) return route.abort(); // committed but delivery is unconfirmed
    return reply(item, action === 'messages' ? 202 : 200);
  });
  return mock;
}
