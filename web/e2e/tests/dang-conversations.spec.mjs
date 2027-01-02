import assert from 'node:assert/strict';
import { dang, engines, expect, test } from '../dang.mjs';

const reader = dang + '?page=conversations';
const alpha = reader + '&thread=A%2F1';
const transcript = p => p.getByRole('region', { name: 'Transcript' });
const rows = p => transcript(p).locator('article');
const preview = p => transcript(p).locator('.chat-preview');
const byTitle = (p, title) => p.locator('.chat-index').getByRole('link', { name: title, exact: true });
const gap = p => transcript(p).evaluate(h => Math.abs(h.scrollHeight - h.scrollTop - h.clientHeight));

test.describe('server compaction boundaries', () => {
  test.use({ demo: { held: true, seed: 'window', manual: true } });
  test('each earlier request anchors below the opener and Latest returns to the compaction', async ({ open }) => {
    const p = await open();
    await p.goto(reader);
    await p.locator('.chat-index').getByRole('link', { name: /Audit the quarterly export/ }).click();
    const h = transcript(p), earlier = h.getByRole('button', { name: /Show earlier/ });
    await p.getByRole('button', { name: /earlier links/ }).click();
    await expect(p.locator('.conversation-reader-links')).toContainText('atlas/manifest');
    for (const [before, after] of [['Only the archive is left', 'The second pass is finished.'], ['The second pass is finished.', 'Last quarter was smaller.'], ['Last quarter was smaller.', 'Reconcile the ledger first']]) {
      await earlier.scrollIntoViewIfNeeded();
      const top = () => h.getByText(before).first().evaluate(x => x.getBoundingClientRect().top);
      const y = await top();
      await earlier.click();
      await expect(h).toContainText(after);
      await expect.poll(async () => Math.abs(await top() - y)).toBeLessThanOrEqual(2);
    }
    await expect(earlier).toHaveCount(0);
    await p.getByRole('button', { name: /Latest/ }).click();
    await expect(h.getByText('Context compacted')).toHaveCount(1);
    await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  });
});

test.describe('stored conversations', () => {
  test.use({ demo: { held: true, seed: 'questions', manual: true } });
  test('real tool projections, decision, proposal and search without marking anything seen', async ({ open }) => {
    const p = await open();
    await p.goto(reader);
    const list = p.locator('.chat-index');
    await list.getByRole('link', { name: /Record a question about rounding/ }).click();
    await expect(transcript(p)).toContainText('How should totals be rounded?');
    await expect(transcript(p)).toContainText('After the total.');
    await list.getByRole('link', { name: /Compare the open export/ }).click();
    await expect(transcript(p).locator('.chat-document')).toContainText('What should the file be called?');
    await list.getByRole('searchbox').fill('Two blockers');
    await list.getByText('Two blockers', { exact: true }).click();
    await expect(transcript(p).locator('mark')).toHaveText('Two blockers');
    await expect(transcript(p)).toContainText('Which separator should the export use?');
  });
});

async function openReader(open, options = {}, start = alpha) {
  const p = await open(options);
  // Keep obsolete producers callable even after cancellation, independent of GETs.
  await p.addInitScript(() => {
    const fetch = window.fetch;
    const updatedAt = '2026-12-20T12:00:00Z';
    const a = { id: 'A/1', title: 'Alpha', updatedAt, pinned: true, state: 'running', sidebar: {
      need: { kind: 'answer', text: 'Choose a route' }, updates: [{ turn: 3, state: 'idle', at: updatedAt }] } };
    const b = { id: 'B', title: 'Beta', updatedAt, state: 'idle' };
    const row = (text, i) => ({ role: i % 2 ? 'ASSISTANT' : 'USER', turnState: i % 2 ? '' : 'complete', blocks: [{ kind: 'TEXT', text }] });
    const messages = Array.from({ length: 101 }, (_, i) => row(`**Row${i}** Read the actual record before applying a change.`, i));
    const d = window.demo = { a, messages, replies: [], reads: [], active: 0, feeds: 0, writes: [], row };
    d.frame = (base, text) => d.replies.at(-1)({ base, blocks: [{ kind: 'TEXT', text }] });
    window.fetch = async (path, opts) => {
      const u = new URL(path, location.href);
      if (opts?.method && opts.method !== 'GET') { d.writes.push(path); throw Error('Unexpected write'); }
      if (!u.pathname.startsWith('/v1/')) return fetch(path, opts);
      if (u.pathname === '/v1/events' || u.pathname.endsWith('/live')) {
        const live = u.pathname.endsWith('/live'), count = live ? 'active' : 'feeds';
        d[count]++;
        let closed = false;
        const close = () => { if (!closed) d[count]--; closed = true; };
        opts.signal.addEventListener('abort', close, { once: true });
        return new Response(new ReadableStream({ cancel: close, start(c) {
          const write = text => c.enqueue(new TextEncoder().encode(text));
          if (live) {
            d.replies.push(frame => write(`data: ${JSON.stringify(frame)}\n\n`));
            d.cut = () => c.close();
          } else {
            d.event = (type, n, extra) => write(`id: ${n}\nevent: ${type}\ndata: ${JSON.stringify({ type, seq: n, ...extra })}\n\n`);
            d.event('cursor', 0);
          }
        } }), { headers: { 'Content-Type': 'text/event-stream' } });
      }
      switch (u.pathname) {
        case '/v1/models': return Response.json({ models: [] });
        case '/v1/conversations': return Response.json({ conversations: [a, b, { ...b, id: 'C', title: 'Gamma', archived: true }] });
        case '/v1/conversations/B': return Response.json({ conversation: b, messages: [row('Other thread', 0)] });
        case '/v1/conversations/search': {
          const term = u.searchParams.get('q');
          if (term === 'old') await new Promise(resolve => d.releaseSearch = resolve);
          return Response.json({ hits: [{ id: a.id, title: a.title, message: 4, block: 0, kind: 'user', match: term, before: '**', after: '**' }], more: false });
        }
        case '/v1/conversations/A%2F1': {
          d.reads.push(u.search);
          const body = Response.json(d.window && (!u.searchParams.has('omit') || +u.searchParams.get('omit') >= 2) ? d.window : { conversation: a, messages, ...d.extra });
          if (d.hold) { d.hold = false; await new Promise(resolve => d.release = resolve); }
          return body;
        }
        case '/v1/notes/team%2Fq': return Response.json({ note: { id: 'team/q', kind: 'QUESTION', status: 'OPEN', text: d.question || 'Pick a path' } });
        default: throw Error('Unexpected read: ' + path);
      }
    };
  });
  await p.goto(start);
  await expect(byTitle(p, 'Alpha')).toHaveCount(1);
  if (start === alpha) {
    await expect(rows(p)).toHaveCount(101);
    await p.waitForFunction(() => demo.active === 1);
  }
  return p;
}

test('typing through live replacements keeps the selection and the thread key', async ({ open }) => {
  const p = await openReader(open);
  const box = p.getByRole('textbox', { name: 'Message to chief' });
  await box.fill('abcdef');
  await box.evaluate(el => el.setSelectionRange(2, 4));
  for (let i = 0; i < 12; i++) {
    await p.evaluate(i => demo.frame(101, `Streaming step ${i}.`), i);
    await p.keyboard.press(i % 2 ? 'Backspace' : 'x');
    await expect(preview(p)).toContainText(`Streaming step ${i}.`);
    await expect(box).toBeFocused();
    const caret = i % 2 ? 2 : 3;
    assert.deepEqual(await box.evaluate(el => [el.selectionStart, el.selectionEnd]), [caret, caret]);
  }
  await expect(box).toHaveValue('abef');
  await byTitle(p, 'Beta').click();
  await expect(box).toHaveValue('');
  await p.goBack();
  await expect(box).toHaveValue('abef');
  assert.deepEqual(await p.evaluate(() => Object.keys(JSON.parse(sessionStorage.getItem('fab-conversation-drafts')))), ['/conversations/A%2F1']);
  assert.deepEqual(await p.evaluate(() => demo.writes), []);
});

test('old reads and late frames cannot re-enter a new visit, even to the same name', async ({ open }) => {
  const p = await openReader(open);
  await p.evaluate(() => { demo.hold = true; demo.messages[0] = demo.row('obsolete', 0); demo.frame(102, 'ahead'); });
  await p.waitForFunction(() => demo.release);
  await byTitle(p, 'Beta').click();
  await expect(transcript(p)).toHaveText(/Other thread/);
  await p.waitForFunction(() => demo.active === 0);
  await p.evaluate(() => { demo.messages[0] = demo.row('fresh', 0); });
  await p.goBack();
  await expect(rows(p).first()).toContainText('fresh');
  await p.waitForFunction(() => demo.active === 1 && demo.replies.length === 2);
  await p.evaluate(() => {
    demo.release(); demo.replies[0]({ base: 101, blocks: [{ kind: 'TEXT', text: 'late old visit' }] });
    demo.frame(101, 'current');
  });
  await expect(preview(p)).toContainText('current');
  await expect(transcript(p)).not.toContainText(/obsolete|late old visit|ahead|Other thread/);
  await p.evaluate(() => { demo.messages.push(demo.row('current', 101)); demo.frame(102, 'first ahead'); });
  await expect(preview(p)).toContainText('first ahead');
  await p.evaluate(() => { demo.frame(101, 'old base'); demo.messages.push(demo.row('first ahead', 103)); demo.a.state = 'idle'; demo.replies.at(-1)(null); });
  await expect(rows(p)).toHaveCount(103);
  await expect(preview(p)).toBeEmpty();
  await expect(transcript(p).getByText('first ahead', { exact: true })).toHaveCount(1);
  await p.waitForFunction(() => demo.active === 0 && demo.feeds === 1);
  assert.deepEqual(await p.evaluate(() => demo.writes), []);
});

test('disconnect and persisted return reread durable history; leaving retires both feeds', async ({ open }) => {
  const p = await openReader(open);
  await p.evaluate(() => demo.frame(101, 'partial'));
  await expect(preview(p)).toContainText('partial');
  await p.evaluate(() => { demo.messages[0] = demo.row('caught up', 0); demo.cut(); });
  await expect(rows(p).first()).toContainText('caught up');
  await expect(preview(p)).toBeEmpty();
  await p.waitForFunction(() => demo.replies.length >= 2 && demo.active === 1);
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })));
  await p.waitForFunction(() => !demo.active && !demo.feeds);
  await p.evaluate(() => { demo.messages[0] = demo.row('restored', 0); dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })); });
  await expect(rows(p).first()).toContainText('restored');
  await p.waitForFunction(() => demo.active === 1 && demo.feeds === 1);
  await p.locator('.topbar').getByRole('link', { name: 'Conversations' }).click();
  await p.waitForFunction(() => demo.active === 0 && demo.feeds === 1);
  await p.locator('.topbar').getByRole('link', { name: 'Usage' }).click();
  await p.waitForFunction(() => demo.feeds === 0);
});

test('a growing preview keeps the selected passage and a turn reveal stops following', async ({ open }) => {
  const p = await openReader(open);
  await p.evaluate(() => demo.frame(101, 'this selection will be real'));
  await preview(p).locator('p span').evaluate(node => new Promise(resolve => {
    document.addEventListener('selectionchange', () => resolve(), { once: true });
    getSelection().setBaseAndExtent(node.firstChild, 5, node.firstChild, 14);
  }));
  await p.evaluate(() => demo.frame(101, 'this selection will be real long'));
  await expect(preview(p)).toContainText('long');
  assert.equal(await p.evaluate(() => getSelection().toString()), 'selection');
  await p.locator('.chat-index').getByText('Turn 3 · idle').click();
  const turn = transcript(p).getByRole('link', { name: 'Turn 3', exact: true });
  await expect(turn).toBeFocused();
  await p.evaluate(() => demo.frame(101, 'growth '.repeat(600)));
  await expect(preview(p)).toContainText('growth');
  await expect(turn).toBeInViewport();
  await expect(turn).toBeFocused();
  assert.equal(await p.evaluate(() => demo.replies.length), 1);
});

test('search by keyboard, stale hits, reveal, grouping and archive', async ({ open }) => {
  const p = await openReader(open);
  const box = p.getByRole('searchbox');
  await box.fill('old');
  await p.waitForFunction(() => demo.releaseSearch);
  await box.fill('Row4');
  await p.evaluate(() => { demo.releaseSearch(); demo.frame(101, 'still live'); });
  await expect(p.locator('.chat-results mark')).toHaveText('Row4');
  await expect(box).toBeFocused();
  await p.keyboard.press('Tab');
  await p.keyboard.press('Space');
  await expect(p.getByRole('checkbox')).toBeChecked();
  await expect(p.locator('.chat-results mark')).toHaveText('Row4');
  await p.keyboard.press('Tab');
  await expect(p.locator('.chat-results a')).toBeFocused();
  await p.keyboard.press('Enter');
  await expect(transcript(p).locator('mark')).toHaveText('Row4');
  await expect(transcript(p).locator('mark')).toBeInViewport();
  await box.fill('');
  await p.getByText('1 updated', { exact: true }).first().click();
  await expect(byTitle(p, 'Beta')).toHaveCount(0);
  await p.getByRole('button', { name: /Archived/ }).click();
  await expect(byTitle(p, 'Gamma')).toBeVisible();
  await p.getByRole('button', { name: /Back to conversations/ }).click();
  await expect(p.getByRole('heading', { name: 'Pinned' })).toBeVisible();
  await expect(p.getByRole('link', { name: /Reply and manage/ })).toHaveAttribute('href', '/conversations/A%2F1');
});

test('a compaction preserves the opener and counts pending receipts outside the live base', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(() => {
    demo.messages[1] = { role: 'SUMMARY', text: 'private summary' };
    demo.window = { conversation: demo.a, omitted: { turns: 0, messages: 2, gap: 2, committed: 2 },
      messages: [demo.messages[0], demo.messages[1], ...demo.messages.slice(4), { ...demo.row('queued', 1), role: 'USER', sendState: 'pending' }] };
  });
  await byTitle(p, 'Alpha').click();
  await expect(rows(p)).toHaveCount(100);
  await expect(rows(p).nth(1)).toHaveText('Context compacted');
  await p.waitForFunction(() => demo.active);
  await p.evaluate(() => demo.frame(101, 'in progress'));
  await expect(preview(p)).toContainText('in progress');
  await expect(rows(p).last()).toContainText('queued');
  await p.getByRole('button', { name: /earlier/ }).click();
  await expect(rows(p)).toHaveCount(101);
  await expect(rows(p).nth(2)).toContainText('Row2');
  await expect(transcript(p)).not.toContainText('private summary');
});

test('an image resizing above a manual anchor does not take the reader with it', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.route('**/v1/images/sample', r => r.fulfill({ contentType: 'image/svg+xml',
    body: '<svg xmlns="http://www.w3.org/2000/svg" width="240" height="180"><rect width="240" height="180" fill="teal"/></svg>' }));
  await p.evaluate(() => { demo.messages[14].images = [{ id: 'sample', caption: 'A map' }]; });
  await byTitle(p, 'Alpha').click();
  const row = rows(p).nth(20);
  await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  const img = p.getByAltText('A map');
  await expect.poll(() => img.evaluate(x => x.naturalWidth)).toBe(240);
  const start = await row.evaluate(x => x.getBoundingClientRect().top);
  const height = await img.evaluate(x => x.closest('.private-gallery').offsetHeight);
  await img.evaluate(x => { x.closest('.private-gallery').style.height = '246px'; });
  assert.ok(height < 200);
  await expect.poll(() => row.evaluate((x, y) => Math.abs(y - x.getBoundingClientRect().top), start)).toBeLessThanOrEqual(2);
});

test('cards refresh without activating hostile Markdown or fetching its images', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  const foreign = [];
  await p.route('https://example.invalid/**', r => { foreign.push(r.request().url()); return r.abort(); });
  await p.evaluate(() => {
    const m = demo.messages[0];
    m.blocks[0].text = '<img onerror="window.bad=true" src="https://example.invalid/img"> ![description](https://example.invalid/remote) [bad](javascript:alert) [api](/v1/notes) [ok](https://example.invalid/doc) `team/task`\n\n```js\ncode\n```';
    m.blocks.push({ kind: 'TOOL_CALL', activity: { path: 'team/q', question: 'recorded' } });
    m.images = [{ id: '../bad', caption: 'unsafe' }];
    demo.extra = { related: [{ path: 'team/task', turn: 1, phase: 'build', mentions: ['team/task'] }],
      proposals: [{ slot: 1, version: 'one', turns: [1], state: 'pending', note: { kind: 'TASK', id: 'team/task', text: 'Proposed text' } }] };
  });
  await byTitle(p, 'Alpha').click();
  const h = transcript(p);
  await expect(h).toContainText('Pick a path');
  await expect(h).toContainText('Proposed text');
  await expect(h.locator('script,iframe,img,[onerror],a[href^="javascript:"],a[href^="/v1/"]')).toHaveCount(0);
  await expect(h.getByRole('link', { name: 'ok', exact: true })).toHaveAttribute('rel', /noreferrer/);
  await expect(h.locator('code a')).toHaveAttribute('href', '/ws/team/task');
  await expect(h.locator('pre code').first()).toHaveText('code');
  await p.evaluate(() => {
    demo.event('transition', 1, { ws: 'team/task', data: { to: 'gate' } });
    demo.question = 'Next question'; demo.event('note', 2);
  });
  await expect(h).toContainText('Next question');
  await expect(p.locator('.conversation-reader-links')).toContainText('/team/task gate');
  assert.deepEqual(foreign, []);
  assert.deepEqual(await p.evaluate(() => demo.writes), []);
});

for (const engine of engines) test(`manual anchor, selection, Latest and phone in ${engine}`, async ({ open }) => {
  const p = await openReader(open, { engine });
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  const row = rows(p).nth(20);
  await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  const y = () => row.evaluate(x => x.getBoundingClientRect().top);
  const start = await y();
  const select = await rows(p).evaluateAll(xs => {
    const range = new Range(), sel = getSelection();
    range.setStartBefore(xs[0].querySelector('p')); range.setEndAfter(xs.at(-1).querySelector('p'));
    sel.removeAllRanges(); sel.addRange(range); return sel.toString();
  });
  await p.evaluate(() => demo.frame(101, 'new text '.repeat(600)));
  await expect(preview(p)).toContainText('new text');
  assert.equal(await p.evaluate(() => getSelection().toString()), select);
  assert.ok(Math.abs(await y() - start) <= 2);
  await p.evaluate(() => getSelection().removeAllRanges());
  await p.getByRole('button', { name: /Latest/ }).press('Enter');
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  await p.setViewportSize({ width: 375, height: 760 });
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await p.getByRole('link', { name: '← List' }).click();
  await expect(byTitle(p, 'Alpha')).toBeVisible();
});
