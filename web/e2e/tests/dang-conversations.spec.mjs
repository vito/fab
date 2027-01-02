import assert from 'node:assert/strict';
import { createServer } from 'node:http';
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

async function openReader(open, options = {}, start = alpha, cursor = 0) {
  const p = await open(options);
  // Keep obsolete producers callable even after cancellation, independent of GETs.
  await p.addInitScript(cursor => {
    const fetch = window.fetch;
    const updatedAt = '2026-12-20T12:00:00Z';
    const a = { id: 'A/1', title: 'Alpha', updatedAt, pinned: true, state: 'running', sidebar: {
      need: { kind: 'answer', text: 'Choose a route' }, updates: [{ turn: 3, state: 'idle', at: updatedAt }] } };
    const b = { id: 'B', title: 'Beta', updatedAt, state: 'idle' };
    const row = (text, i) => ({ role: i % 2 ? 'ASSISTANT' : 'USER', turnState: i % 2 ? '' : 'complete', blocks: [{ kind: 'TEXT', text }] });
    const messages = Array.from({ length: 101 }, (_, i) => row(`**Row${i}** Read the actual record before applying a change.`, i));
    const d = window.demo = { a, messages, cursor, lists: 0, replies: [], reads: [], active: 0, feeds: 0, writes: [], row };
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
            d.initial ??= [d.lists, d.reads.length];
            d.replies.push(frame => write(`data: ${JSON.stringify(frame)}\n\n`));
            d.cut = () => c.close();
          } else {
            d.event = (type, n, extra) => write(`id: ${n}\nevent: ${type}\ndata: ${JSON.stringify({ type, seq: n, ...extra })}\n\n`);
            d.disconnect = () => c.close();
            if (d.cursor !== null) d.event(d.cursor > +u.searchParams.get('seen') ? 'resume' : 'cursor', d.cursor);
          }
        } }), { headers: { 'Content-Type': 'text/event-stream' } });
      }
      switch (u.pathname) {
        case '/v1/models': return Response.json({ models: [] });
        case '/v1/conversations':
          d.lists++;
          return Response.json({ conversations: [a, b, { ...b, id: 'C', title: 'Gamma', archived: true }] });
        case '/v1/conversations/B': return Response.json({ conversation: b, messages: [row('Other thread', 0)] });
        case '/v1/conversations/search': {
          const term = u.searchParams.get('q');
          if (term === 'old') await new Promise(resolve => d.releaseSearch = resolve);
          return Response.json({ hits: [{ id: a.id, title: a.title, message: d.searchRow ?? 4, block: 0, kind: 'user', match: term, before: '**', after: '**' }], more: false });
        }
        case '/v1/conversations/A%2F1': {
          d.reads.push(u.search);
          if (d.fail) return new Response(null, { status: 503 });
          const body = Response.json(d.window && (!u.searchParams.has('omit') || +u.searchParams.get('omit') >= d.window.omitted.committed) ? d.window : { conversation: a, messages, ...d.extra });
          if (d.hold) { d.hold = false; await new Promise(resolve => d.release = resolve); }
          return body;
        }
        case '/v1/notes/team%2Fq': {
          const body = Response.json(d.noteHistory || { note: { id: 'team/q', kind: 'QUESTION', status: 'OPEN', text: d.question || 'Pick a path' } });
          if (d.holdNote) { d.holdNote = false; await new Promise(resolve => d.releaseNote = resolve); }
          return body;
        }
        default: throw Error('Unexpected read: ' + path);
      }
    };
  }, cursor);
  await p.goto(start);
  await expect(byTitle(p, 'Alpha')).toHaveCount(1);
  if (start === alpha) {
    await expect(rows(p)).toHaveCount(101);
    await p.waitForFunction(() => demo.active === 1);
  }
  return p;
}

const continuation = '4. Confirm accounts\n5. Process invoices';
const assertList = async (root, start, items) => {
  const list = root.locator('ol').first();
  await expect(list).toHaveJSProperty('start', start);
  await expect(list.locator(':scope > li')).toHaveText(items);
};

test('a saved continuation list leaves surrounding messages readable', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(text => {
    demo.messages[3] = demo.row(text, 3);
    demo.messages[5] = demo.row('0. Zero\n1. One', 5);
    demo.messages[7] = demo.row('1. Outer\n\n   8. Inner\n   9. More', 7);
  }, continuation);
  await byTitle(p, 'Alpha').click();
  await expect(rows(p)).toHaveCount(101);
  await expect(rows(p).nth(2)).toContainText('Row2');
  await assertList(rows(p).nth(3), 4, ['Confirm accounts', 'Process invoices']);
  await expect(rows(p).nth(4)).toContainText('Row4');
  await assertList(rows(p).nth(5), 0, ['Zero', 'One']);
  await expect(rows(p).nth(7).locator('ol').first()).toHaveJSProperty('start', 1);
  await assertList(rows(p).nth(7).locator('li').first(), 8, ['Inner', 'More']);
});

test('a live continuation list keeps its numbering through commit and Retry', async ({ open }) => {
  const p = await openReader(open);
  const items = ['Confirm accounts', 'Process invoices'];
  await p.evaluate(text => demo.frame(101, text), continuation);
  await assertList(preview(p), 4, items);
  await p.evaluate(text => { demo.messages.push(demo.row(text, 101)); demo.frame(102, 'next'); }, continuation);
  await assertList(rows(p).last(), 4, items);
  await byTitle(p, 'Beta').click();
  await expect(transcript(p)).toContainText('Other thread');
  await p.evaluate(() => { demo.fail = true; });
  await byTitle(p, 'Alpha').click();
  await p.getByRole('button', { name: 'Retry' }).evaluate(button => { demo.fail = false; button.click(); });
  await assertList(rows(p).last(), 4, items);
  await expect(rows(p).nth(100)).toContainText('Row100');
});

test('a populated ledger opens with one snapshot; reconnects still resync', async ({ open }) => {
  const p = await openReader(open, {}, alpha, 89);
  assert.deepEqual(await p.evaluate(() => demo.initial), [1, 1]);
  await p.evaluate(() => { demo.messages[0] = demo.row('resumed', 0); demo.cursor++; demo.disconnect(); });
  await expect(rows(p).first()).toContainText('resumed');
  await p.evaluate(() => { demo.messages[0] = demo.row('unchanged cursor', 0); demo.disconnect(); });
  await expect(rows(p).first()).toContainText('unchanged cursor');
});

test('a stalled handshake cannot prevent reading or suppress a late resume', async ({ open }) => {
  const p = await openReader(open, {}, alpha, null);
  await expect(p.getByText('Reconnecting…')).toBeVisible();
  await p.evaluate(() => { demo.messages[0] = demo.row('late resume', 0); demo.event('resume', 89); });
  await expect(rows(p).first()).toContainText('late resume');
});

test('a delayed same-thread search reveal cannot interrupt composition in the editor', async ({ open }) => {
  const p = await openReader(open);
  await p.getByRole('searchbox').fill('Row4');
  await p.evaluate(() => { demo.hold = true; });
  await p.locator('.chat-results a').click();
  await p.waitForFunction(() => demo.release);
  const box = p.getByRole('textbox', { name: 'Message to chief' });
  await box.fill('Read: ');
  const ime = await p.context().newCDPSession(p);
  await ime.send('Input.imeSetComposition', { text: 'よむ', selectionStart: 2, selectionEnd: 2 });
  await expect(box).toHaveValue('Read: よむ');
  await p.evaluate(() => demo.release());
  await expect(transcript(p).locator('mark')).toBeInViewport();
  await p.evaluate(() => demo.frame(101, 'Streaming during composition'));
  await expect(preview(p)).toContainText('Streaming during composition');
  await expect(box).toBeFocused();
  await p.evaluate(() => {
    demo.extra = { watches: [{ turn: 51, workstream: 'team/task', reason: 'Wait for completion',
      returns: [{ turn: 52, phase: 'done', label: 'Review finished' }] }] };
    demo.messages.push(demo.row('Watching now', 101), { ...demo.row('Review finished', 102), event: true });
    demo.frame(103, 'next turn');
  });
  await expect(p.locator('.chat-heading')).toContainText('Turn 52');
  await expect(box).toBeFocused();
  await ime.send('Input.insertText', { text: '読む' });
  await p.keyboard.type('!');
  await expect(box).toHaveValue('Read: 読む!');
  await expect.poll(() => p.evaluate(() => Object.entries(JSON.parse(sessionStorage.getItem('fab-conversation-drafts')))
    .map(([key, draft]) => [key, draft.body]))).toEqual([['/conversations/A%2F1', 'Read: 読む!']]);
  assert.deepEqual(await p.evaluate(() => demo.writes), []);
});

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

test('selection across saved and streaming text survives appends and commitment in both directions', async ({ open }) => {
  const p = await openReader(open);
  for (const reverse of [false, true]) {
    const base = reverse ? 102 : 101;
    await p.evaluate(base => demo.frame(base, 'this selection will be real'), base);
    await expect(preview(p)).toContainText('this selection');
    const before = await preview(p).locator('p span').evaluate((node, reverse) => new Promise(resolve => {
      const saved = document.querySelector('#row-100 p strong span').firstChild;
      document.addEventListener('selectionchange', () => resolve(getSelection().toString()), { once: true });
      if (reverse) getSelection().setBaseAndExtent(node.firstChild, 14, saved, 0);
      else getSelection().setBaseAndExtent(saved, 0, node.firstChild, 14);
    }), reverse);
    assert.match(before, /^Row100[^]*this selection$/);
    const longer = 'this selection will be real' + (reverse ? ' even longer' : ' long');
    await p.evaluate(([base, text]) => demo.frame(base, text), [base, longer]);
    await expect(preview(p)).toContainText(longer);
    assert.equal(await p.evaluate(() => getSelection().toString()), before);
    if (reverse) {
      await p.evaluate(() => demo.replies.at(-1)({ base: 102, blocks: [], tools: 0 }));
      await expect(preview(p)).toBeEmpty();
    }
    await p.evaluate(([base, text]) => {
      demo.messages.push(demo.row(text + ' and more', 101));
      demo.frame(base + 1, 'next step');
    }, [base, longer]);
    await expect(preview(p)).toContainText('next step');
    assert.equal(await p.evaluate(() => getSelection().toString()), before);
    assert.equal(await p.evaluate(reverse => (reverse ? getSelection().anchorNode : getSelection().focusNode)
      .parentElement.closest('article').id, reverse), `row-${base}`);
  }
});

test('a selected paragraph opener keeps its boundary on commit', async ({ open }) => {
  const p = await openReader(open);
  const words = 'Alpha\n\nBravo\n\nCharlie';
  await p.evaluate(text => demo.frame(101, text), words);
  await preview(p).getByText('Bravo').dblclick();
  await p.waitForFunction(() => getSelection().toString() === 'Bravo' && document.querySelector('chat-position').value === 'below');
  await p.evaluate(text => { demo.messages.push(demo.row(text, 101)); demo.frame(102, 'next step'); }, words);
  await expect(preview(p)).toContainText('next step');
  assert.equal(await p.evaluate(() => getSelection().toString()), 'Bravo');
});

test('a new selection during a preview gap wins over the old one', async ({ open }) => {
  const p = await openReader(open);
  await p.evaluate(() => demo.frame(101, 'First choice'));
  await preview(p).getByText('First choice').dblclick();
  await p.waitForFunction(() => !getSelection().isCollapsed && document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => demo.replies.at(-1)({ base: 101, blocks: [], tools: 0 }));
  await expect(preview(p)).toBeEmpty();
  await rows(p).nth(98).locator('p strong').dblclick();
  await p.evaluate(() => { demo.messages.push(demo.row('First choice', 101)); demo.frame(102, 'next step'); });
  await expect(preview(p)).toContainText('next step');
  assert.equal(await p.evaluate(() => getSelection().toString()), 'Row98');
});

for (const reverse of [false, true]) test(`selection across a watch survives commit, reverse=${reverse}`, async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(() => {
    demo.messages.push(demo.row('Watching', 101), { role: 'USER', blocks: [{ kind: 'TOOL_RESULT', text: 'Saved result' }] });
    demo.extra = { watches: [{ turn: 51, workstream: 'team/task', reason: 'Wait for completion' }] };
  });
  await byTitle(p, 'Alpha').click();
  await expect(transcript(p)).toContainText('Wait for completion');
  await p.waitForFunction(() => demo.active);
  const text = 'I am watching team/task for you. More words.';
  await p.evaluate(text => demo.frame(103, text), text);
  const before = await preview(p).locator('p span').evaluate((node, reverse) => new Promise(resolve => {
    const saved = document.querySelector('#row-102 code').firstChild;
    const end = 'I am watching team/task'.length;
    document.addEventListener('selectionchange', () => resolve(getSelection().toString()), { once: true });
    if (reverse) getSelection().setBaseAndExtent(node.firstChild, end, saved, 0);
    else getSelection().setBaseAndExtent(saved, 0, node.firstChild, end);
  }), reverse);
  assert.match(before, /^Saved result[^]*I am watching team\/task$/);
  assert.doesNotMatch(before, /Wait for completion/);
  await p.evaluate(text => { demo.messages.push(demo.row(text, 103)); demo.frame(104, 'tool step'); }, text);
  await expect(rows(p)).toHaveCount(104);
  assert.equal(await p.evaluate(() => getSelection().toString()), before);
  await p.evaluate(() => {
    demo.messages.push({ role: 'USER', blocks: [{ kind: 'TOOL_RESULT', arguments: 'list arguments', text: 'Next result' }] });
    demo.a.state = 'idle';
    demo.replies.at(-1)(null);
  });
  await expect(rows(p)).toHaveCount(105);
  await expect(preview(p)).toBeEmpty();
  await expect(transcript(p).getByText('Wait for completion')).toHaveCount(1);
  assert.equal(await p.evaluate(() => getSelection().toString()), before);
  assert.deepEqual(await p.evaluate(() => {
    const s = getSelection();
    return [s.anchorNode, s.focusNode].map(n => n.parentElement.closest('article').id);
  }), reverse ? ['row-103', 'row-102'] : ['row-102', 'row-103']);
});

test('a watch does not replace a selected saved result at the next checkpoint', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(() => {
    demo.messages.push(demo.row('Watching', 101), { role: 'USER', blocks: [{ kind: 'TOOL_RESULT', text: 'Saved result' }] });
    demo.extra = { watches: [{ turn: 51, workstream: 'team/task', reason: 'Wait for completion' }] };
  });
  await byTitle(p, 'Alpha').click();
  await p.waitForFunction(() => demo.active);
  await p.locator('#row-102 code').evaluate(x => getSelection().setBaseAndExtent(x.firstChild, 0, x.firstChild, 5));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => { demo.messages.push(demo.row('Watching now', 103)); demo.frame(104, 'next'); });
  await expect(preview(p)).toContainText('next');
  assert.equal(await p.evaluate(() => getSelection().toString()), 'Saved');
});

for (const [width, height, count] of [[375, 720, 3], [1320, 900, 6]]) test(`Latest keeps live text above ${count} watches at ${width}px`, async ({ open }) => {
  const p = await openReader(open, { viewport: { width, height } }, reader);
  await p.evaluate(count => {
    const watches = Array.from({ length: count }, (_, i) => ({ turn: 51, workstream: `team/w${i}`, reason: `Reason ${i} ` + 'Wait for the review. '.repeat(6) }));
    watches.push({ turn: 4, workstream: 'team/past', reason: 'Earlier watch' });
    demo.extra = { watches, grants: [{ actions: [
      { turn: 51, verb: 'started', workstream: 'team/task', target: 'Export', reason: 'Started task' },
      { turn: 51, verb: 'answered', target: 'team/q', reason: 'Granted action' },
    ] }] };
  }, count);
  await byTitle(p, 'Alpha').click();
  await p.waitForFunction(() => demo.active);
  const latest = p.getByRole('button', { name: /Latest/ });
  await p.evaluate(() => demo.frame(101, 'Live answer'));
  await latest.click();
  await expect(preview(p).getByText('Live answer')).toBeInViewport({ ratio: 0.99 });
  await p.evaluate(() => demo.frame(101, 'Live answer\n\nNewest line'));
  await expect(preview(p).getByText('Newest line')).toBeInViewport({ ratio: 0.99 });
  const footer = transcript(p).getByRole('region', { name: 'Turn 51 activity' });
  await expect(footer.getByRole('link', { name: /team\/w/ })).toHaveCount(count);
  await expect(footer.getByRole('link', { name: '/team/task' })).toHaveAttribute('href', '/ws/team/task');
  await expect(footer.getByRole('link')).toHaveCount(count + 1);
  await expect(transcript(p).getByText('Earlier watch')).toHaveCount(1);
  await footer.focus();
  await p.keyboard.press('End');
  await expect(footer.getByText('Granted action')).toBeInViewport();
  await latest.click();
  await p.evaluate(() => demo.frame(101, 'Long answer\n\n'.repeat(60) + 'Last line'));
  await expect(preview(p).getByText('Last line')).toBeInViewport({ ratio: 0.99 });
  const row = rows(p).nth(16);
  await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  const y = await row.evaluate(x => x.getBoundingClientRect().top);
  await p.evaluate(() => demo.replies.at(-1)({ base: 101, blocks: [], tools: 0 }));
  await expect(preview(p)).toBeEmpty();
  await p.evaluate(() => { demo.messages.push(demo.row('Last line', 101)); demo.frame(102, 'next'); });
  await expect(preview(p)).toContainText('next');
  await expect.poll(() => row.evaluate((x, y) => Math.abs(x.getBoundingClientRect().top - y), y)).toBeLessThanOrEqual(2);
  await latest.click();
  await expect(preview(p).getByText('next')).toBeInViewport();
  await p.evaluate(() => { demo.messages.push(demo.row('finished', 103)); demo.a.state = 'idle'; demo.replies.at(-1)(null); });
  await expect(rows(p).last().getByText('finished')).toBeInViewport();
  await expect(transcript(p).getByText(/^Reason /)).toHaveCount(count);
});

const hide = (p, value) => p.evaluate(hidden => {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
  document.dispatchEvent(new Event('visibilitychange'));
}, value);

test('hidden readers leave the HTTP/1.1 pool free, including the list and a delayed detail', async ({ browser, fab }) => {
  const context = await browser.newContext();
  const conversation = { id: 'A/1', title: 'Alpha', updatedAt: new Date().toISOString(), state: 'running' };
  const messages = [{ role: 'USER', text: 'Saved', turnState: 'running' }];
  const feeds = new Set(), replies = new Set();
  const counts = () => [feeds.size, replies.size];
  let hold, release;
  const server = createServer(async (req, res) => {
    const path = req.url.split('?')[0];
    if (path === '/v1/events' || path.endsWith('/live')) {
      const set = path.endsWith('/live') ? replies : feeds;
      set.add(res);
      res.on('close', () => set.delete(res));
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      res.write(set === feeds ? 'id: 89\nevent: resume\ndata: {}\n\n' :
        'data: {"base":1,"blocks":[{"kind":"TEXT","text":"Streaming"}]}\n\n');
    } else if (path.startsWith('/v1/conversations')) {
      const list = path === '/v1/conversations';
      if (hold && !list) await new Promise(resolve => { release = resolve; });
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(list ? { conversations: [conversation] } : { conversation, messages }));
    } else {
      const upstream = await fetch(fab + req.url);
      res.writeHead(upstream.status, { 'Content-Type': upstream.headers.get('content-type') || 'application/octet-stream' });
      res.end(Buffer.from(await upstream.arrayBuffer()));
    }
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  const url = `http://127.0.0.1:${server.address().port}`;
  try {
    for (const route of [alpha, alpha, alpha, reader]) {
      const tab = await context.newPage();
      await tab.addInitScript(() => Object.defineProperty(document, 'hidden', { configurable: true, value: true }));
      await tab.goto(url + route);
      await expect(byTitle(tab, 'Alpha')).toBeVisible();
      if (route === alpha) await expect(transcript(tab)).toContainText('Saved');
    }
    assert.deepEqual(counts(), [0, 0]);
    const tab = await context.newPage();
    hold = true;
    await tab.goto(url + alpha);
    await expect.poll(() => !!release).toBe(true);
    await hide(tab, true);
    hold = false;
    release();
    await expect(transcript(tab)).toContainText('Saved');
    await expect.poll(counts).toEqual([0, 0]);
    await tab.getByRole('link', { name: 'All conversations' }).click();
    await byTitle(tab, 'Alpha').click();
    await expect(transcript(tab)).toContainText('Saved');
    assert.deepEqual(counts(), [0, 0]);
    await hide(tab, false);
    await expect(preview(tab)).toContainText('Streaming');
    assert.deepEqual(counts(), [1, 1]);
    assert.equal(await tab.evaluate(async () => (await fetch('/v1/conversations')).status), 200);
    await tab.getByRole('link', { name: 'All conversations' }).click();
    await expect.poll(counts).toEqual([1, 0]);
    await hide(tab, true);
    await expect.poll(counts).toEqual([0, 0]);
  } finally {
    await context.close();
    server.close();
    server.closeAllConnections();
  }
});

for (const [finish, engine] of [
  ['next step', 'chromium'], ['truncated', 'chromium'], ['terminal', 'chromium'],
  ...engines.map(engine => ['empty', engine]),
]) test(`reading halfway through a reply survives commit: ${finish} in ${engine}`, async ({ open }) => {
  const p = await openReader(open, { engine });
  const long = Array.from({ length: 80 }, (_, i) => `Paragraph ${i}`).join('\n\n');
  await p.evaluate(text => demo.frame(101, text), long);
  const paragraph = transcript(p).getByText('Paragraph 30', { exact: true });
  await expect(paragraph).toBeAttached();
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  await paragraph.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  const y = () => paragraph.evaluate(x => x.getBoundingClientRect().top);
  const start = await y();
  if (finish === 'next step') {
    await hide(p, true);
    await expect(preview(p)).toBeEmpty();
    await hide(p, false);
    await p.waitForFunction(() => demo.active && demo.replies.length >= 2);
    await p.evaluate(text => demo.frame(101, text), long);
    await expect.poll(async () => Math.abs(await y() - start)).toBeLessThanOrEqual(2);
  } else if (finish === 'empty' || finish === 'truncated') {
    // Telemetry can advance before the checkpoint. Wait for the browser
    // to clamp the scroll range before letting the saved article arrive.
    if (finish === 'empty') {
      await p.evaluate(() => demo.replies.at(-1)({ base: 101, blocks: [], tools: 0 }));
      await expect(preview(p)).toBeEmpty();
    } else {
      await p.evaluate(() => demo.frame(101, 'Paragraph 0'));
      await expect(preview(p).locator('p')).toHaveCount(1);
    }
    await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
    await expect(p.getByRole('button', { name: /New · Latest/ })).toBeVisible();
  }
  if (finish !== 'terminal') {
    await p.evaluate(text => { demo.messages.push(demo.row(text, 101)); demo.frame(102, 'next step'); }, long);
    await expect(preview(p)).toContainText('next step');
    await expect.poll(async () => Math.abs(await y() - start)).toBeLessThanOrEqual(2);
    await p.evaluate(() => demo.frame(102, 'next step '.repeat(500)));
    await expect(preview(p)).toContainText('next step next step');
  } else {
    await p.evaluate(text => { demo.a.state = 'idle'; demo.messages.push(demo.row(text, 101)); demo.replies.at(-1)(null); }, long);
    await expect(preview(p)).toBeEmpty();
  }
  await expect(rows(p)).toHaveCount(102);
  await expect.poll(async () => Math.abs(await y() - start)).toBeLessThanOrEqual(2);
  await p.getByRole('button', { name: /New · Latest/ }).click();
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
});

for (const engine of engines) test(`a saved anchor survives a shrinking live tail in ${engine}`, async ({ open }) => {
  const p = await openReader(open, { engine });
  for (const mode of ['direct', 'empty', 'wheel', 'short']) {
    if (mode !== 'direct') {
      await p.reload();
      await p.waitForFunction(() => demo.active === 1);
    }
    const base = 101;
    const long = Array.from({ length: mode === 'wheel' ? 30 : 80 }, (_, j) => `${mode} paragraph ${j}`).join('\n\n');
    await p.evaluate(([base, text]) => demo.frame(base, text), [base, long]);
    const paragraph = transcript(p).getByText(`${mode} paragraph 3`, { exact: true });
    await expect(paragraph).toBeAttached();
    await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
    if (mode === 'wheel') {
      await transcript(p).hover();
      // Firefox caps one wheel event at a page.
      if (engine === 'firefox') {
        await p.mouse.wheel(0, -400);
        await p.mouse.wheel(0, -400);
      } else await p.mouse.wheel(0, -800);
      await expect.poll(() => gap(p)).toBeGreaterThanOrEqual(798);
    } else await paragraph.evaluate(x => x.scrollIntoView({ block: 'center' }));
    await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
    const y = () => paragraph.evaluate(x => x.getBoundingClientRect().top);
    const start = await y();
    await expect(rows(p).last()).toBeInViewport();
    if (mode !== 'direct') {
      await p.evaluate(([base, mode]) => demo.replies.at(-1)({ base, tools: 0,
        blocks: mode === 'short' ? [{ kind: 'TEXT', text: 'short paragraph 0' }] : [] }), [base, mode]);
      await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
      await expect(p.getByRole('button', { name: /New · Latest/ })).toBeVisible();
    }
    await p.evaluate(([base, text]) => { demo.messages.push(demo.row(text, 101)); demo.frame(base + 1, 'next step'); }, [base, long]);
    await expect(preview(p)).toContainText('next step');
    await expect.poll(async () => Math.abs(await y() - start)).toBeLessThanOrEqual(2);
    await p.getByRole('button', { name: /New · Latest/ }).click();
    await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  }
});

for (const action of ['scroll', 'Latest', 'finish']) test(`a clamped tail yields to ${action}`, async ({ open }) => {
  const p = await openReader(open);
  const text = Array.from({ length: 80 }, (_, i) => `Line ${i}`).join('\n\n');
  await p.evaluate(text => demo.frame(101, text), text);
  const line = preview(p).getByText('Line 3', { exact: true });
  await expect(line).toBeAttached();
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  await line.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => demo.replies.at(-1)({ base: 101, blocks: [], tools: 0 }));
  await expect(preview(p)).toBeEmpty();
  const latest = p.getByRole('button', { name: /New · Latest/ });
  await expect(latest).toBeVisible();
  const row = rows(p).nth(15);
  if (action === 'scroll') await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  if (action === 'Latest') await latest.click();
  if (action === 'finish') {
    await p.evaluate(() => { demo.a.state = 'idle'; demo.replies.at(-1)(null); });
    await expect(p.locator('.chat-counts')).toContainText('idle');
  } else {
    await p.evaluate(text => { demo.messages.push(demo.row(text, 101)); demo.frame(102, 'more'); }, text);
    await expect(preview(p)).toContainText('more');
  }
  if (action === 'scroll') {
    await expect(row).toBeInViewport();
    await expect(latest).toBeVisible();
  } else {
    await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
    await expect(latest).toHaveCount(0);
  }
});

for (const kind of ['TOOL_RESULT', 'THINKING']) test(`search reveals a deep ${kind} hit through both scrollers`, async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(kind => {
    demo.searchRow = 102;
    demo.messages.push(demo.row('Watching', 101), { role: 'USER', blocks: [{ kind, text: 'some output\n'.repeat(60) + 'FoundHere\nlast line' }] });
    demo.extra = { watches: [{ turn: 51, workstream: 'team/task', reason: 'Wait for completion' }] };
  }, kind);
  await p.getByRole('checkbox').check();
  await p.getByRole('searchbox').fill('FoundHere');
  await p.locator('.chat-results a').click();
  const hit = transcript(p).locator('.conversation-reader-activity mark');
  await expect(hit).toHaveText('FoundHere');
  await expect(hit).toBeInViewport({ ratio: 0.99 });
  assert.ok(await hit.evaluate(x => x.closest('.conversation-reader-activity').scrollTop > 0 && x.closest('.chat-history').scrollTop > 0));
  await p.waitForFunction(() => demo.active);
  const y = await hit.evaluate(x => x.getBoundingClientRect().top);
  await p.evaluate(() => { demo.messages.push(demo.row('Watching now', 103)); demo.frame(104, 'next'); });
  await expect(preview(p)).toContainText('next');
  await expect(hit).toBeInViewport({ ratio: 0.99 });
  await expect(hit).toBeFocused();
  await expect.poll(() => hit.evaluate((x, y) => Math.abs(x.getBoundingClientRect().top - y), y)).toBeLessThanOrEqual(2);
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
  await expect(transcript(p).locator('mark')).toBeFocused();
  await expect(transcript(p).locator('mark')).toHaveAttribute('tabindex', '-1');
  const start = await transcript(p).evaluate(h => h.scrollTop);
  await p.keyboard.press('PageDown');
  await expect.poll(() => transcript(p).evaluate(h => h.scrollTop)).toBeGreaterThan(start + 100);
  await box.fill('');
  await p.getByText('1 updated', { exact: true }).first().click();
  await expect(byTitle(p, 'Beta')).toHaveCount(0);
  await p.getByRole('button', { name: /Archived/ }).click();
  await expect(byTitle(p, 'Gamma')).toBeVisible();
  await p.getByRole('button', { name: /Back to conversations/ }).click();
  await expect(p.getByRole('heading', { name: 'Pinned' })).toBeVisible();
  await expect(p.getByRole('link', { name: /Reply and manage/ })).toHaveAttribute('href', '/conversations/A%2F1');
});

const compact = (p, hold = false) => p.evaluate(hold => {
  demo.hold = hold;
  demo.messages.push({ role: 'SUMMARY', text: 'private' }, demo.row('After compaction', 103));
  demo.window = { conversation: demo.a, omitted: { messages: 100, committed: 100, turns: 50 }, messages: demo.messages.slice(100) };
  demo.frame(103, 'After checkpoint');
}, hold);

for (const [turn, engine] of [[40, 'chromium'], [51, 'chromium'], [51, 'webkit']]) test(`an earlier pending proposal stays at the gap until its turn ${turn} is shown in ${engine}`, async ({ open }) => {
  const p = await openReader(open, { engine }, reader);
  await p.evaluate(turn => {
    const text = Array.from({ length: 6 }, (_, i) => `Review section ${i}. ` + 'Check this proposal. '.repeat(6)).join('\n\n');
    const proposal = { slot: 7, version: 'draft-v2', turns: [turn], state: 'pending', note: { kind: 'TASK', id: 'team/draft', text } };
    demo.messages.push(demo.row('Hidden step', 101), { role: 'SUMMARY' },
      { role: 'USER', blocks: [{ kind: 'TOOL_RESULT', text: 'Saved result' }] });
    demo.messages[turn === 40 ? 79 : 101].blocks.push({ kind: 'TOOL_CALL', activity: { proposal: proposal.version } });
    demo.extra = { proposals: [proposal] };
    demo.window = { conversation: demo.a, omitted: { messages: 101, committed: 101, turns: 50, gap: 1 },
      messages: [demo.messages[100], ...demo.messages.slice(102)], proposals: [{ ...proposal, earlier: true }] };
  }, turn);
  await byTitle(p, 'Alpha').click();
  await p.waitForFunction(() => demo.active);
  const text = Array.from({ length: 60 }, (_, i) => `Paragraph ${i}`).join('\n\n');
  await p.evaluate(text => demo.frame(104, text), text);
  const h = transcript(p), paragraph = h.getByText('Paragraph 3', { exact: true });
  await expect(paragraph).toBeAttached();
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  await paragraph.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  const top = () => paragraph.evaluate(x => x.getBoundingClientRect().top);
  const y = await top();
  const before = await preview(p).locator('p span').nth(3).evaluate(x => new Promise(resolve => {
    document.addEventListener('selectionchange', () => resolve(getSelection().toString()), { once: true });
    getSelection().setBaseAndExtent(document.querySelector('#row-103 code').firstChild, 0, x.firstChild, 11);
  }));
  await p.evaluate(text => {
    const saved = demo.row(text, 105);
    demo.messages.push(saved); demo.window.messages.push(saved); demo.frame(105, 'next');
  }, text);
  await expect(preview(p)).toContainText('next');
  await expect.poll(async () => Math.abs(await top() - y)).toBeLessThanOrEqual(2);
  assert.equal(await p.evaluate(() => getSelection().toString()), before);
  assert.match(before, /^Saved result[^]*Paragraph 3$/);
  assert.doesNotMatch(before, /Review section/);
  const review = h.getByRole('link', { name: 'Review proposal in Elm' });
  const path = `/conversations/A%2F1?turn=${turn}`;
  await expect(review).toHaveAttribute('href', path);
  assert.ok(await review.evaluate(a => !!(a.compareDocumentPosition(document.querySelector('#row-100')) & Node.DOCUMENT_POSITION_FOLLOWING)));
  await h.getByRole('button', { name: /Show earlier messages/ }).evaluate(button => button.click());
  await expect(rows(p)).toHaveCount(105);
  await expect.poll(async () => Math.abs(await top() - y)).toBeLessThanOrEqual(2);
  assert.equal(await p.evaluate(() => getSelection().toString()), before);
  await expect(review).toHaveAttribute('href', path);
  await expect(h.getByText(/^Review section/)).toHaveCount(6);
});

test('following the end picks up a new compaction without a return visit', async ({ open }) => {
  const p = await openReader(open);
  await compact(p);
  await expect(preview(p)).toContainText('After checkpoint');
  await expect(rows(p)).toHaveCount(3);
  await expect(transcript(p)).toContainText('Show earlier messages · 100');
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
});

for (const held of [false, true]) test(`an omitted question's ${held ? 'pending read' : 'cached answer'} expires on invalidation`, async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(held => {
    const note = { id: 'team/q', createdAt: demo.a.updatedAt, kind: 'QUESTION', status: 'OPEN', rev: 1, text: 'Continue?' };
    demo.noteHistory = { note };
    demo.holdNote = held;
    demo.extra = { proposals: [{ version: 'one', turns: [1], state: 'accepted', note }] };
  }, held);
  await byTitle(p, 'Alpha').click();
  const card = transcript(p).locator('.chat-document');
  if (held) await p.waitForFunction(() => demo.releaseNote);
  else await expect(card).toContainText('OPEN · r1');
  await p.waitForFunction(() => demo.active);
  await compact(p);
  await expect(rows(p)).toHaveCount(3);
  await expect(card).toHaveCount(0);
  await p.evaluate(() => {
    const { note } = demo.noteHistory;
    demo.noteHistory = { note: { ...note, rev: 2, kind: 'DECISION', answeredQuestion: note.text, text: 'No' } };
    demo.window.messages[2] = demo.row('Refreshed checkpoint', 103);
    demo.event('note.answered', 1);
  });
  await expect(rows(p).last()).toContainText('Refreshed checkpoint');
  if (held) await p.evaluate(() => demo.releaseNote());
  await p.getByRole('button', { name: /Show earlier messages/ }).click();
  await expect(card).toHaveText(/Answered · r2[^]*No/);
});

test('related phases stay current through automatic compaction and expansion', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(() => {
    demo.extra = { related: [{ path: 'team/task', turn: 1, phase: 'build' }] };
  });
  await byTitle(p, 'Alpha').click();
  const links = p.locator('.conversation-reader-links');
  await expect(links).toContainText('/team/task build');
  await p.evaluate(() => demo.event('transition', 1, { ws: 'team/task', data: { to: 'gate' } }));
  await expect(links).toContainText('/team/task gate');
  await p.waitForFunction(() => demo.active);
  await compact(p);
  await expect(rows(p)).toHaveCount(3);
  await expect(links).not.toContainText('team/task');
  await p.evaluate(() => {
    demo.extra.related[0].phase = 'done';
    demo.event('transition', 2, { ws: 'team/task', data: { to: 'done' } });
    demo.window.messages[2] = demo.row('Latest checkpoint', 103);
    demo.event('note', 3);
  });
  await expect(rows(p).last()).toContainText('Latest checkpoint');
  await p.getByRole('button', { name: /Show earlier messages/ }).click();
  await expect(links).toContainText('/team/task done');
});

test('Latest leaves selection review and a subsequent scroll pins history again', async ({ open }) => {
  const p = await openReader(open);
  await rows(p).nth(98).locator('p strong').dblclick();
  await p.waitForFunction(() => !getSelection().isCollapsed && document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => demo.frame(101, 'Long reply '.repeat(500)));
  await p.getByRole('button', { name: /New · Latest/ }).click();
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  await p.evaluate(() => demo.frame(101, 'Longer reply '.repeat(1000)));
  await expect(preview(p)).toContainText('Longer reply');
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  const row = rows(p).nth(15);
  await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => demo.frame(101, 'More output'));
  await expect(p.getByRole('button', { name: /New · Latest/ })).toBeVisible();
  await compact(p);
  await expect(preview(p)).toContainText('After checkpoint');
  await expect(row).toBeInViewport();
  assert.equal(await p.evaluate(() => demo.reads.at(-1)), '?omit=0');
});

test('a selection reaching into history pins it even at the bottom', async ({ open }) => {
  const p = await openReader(open);
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
  const selected = await rows(p).evaluateAll(xs => {
    getSelection().setBaseAndExtent(xs[10].querySelector('p'), 0, xs[100].querySelector('p'), 1);
    return getSelection().toString();
  });
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  await compact(p);
  await expect(preview(p)).toContainText('After checkpoint');
  await expect(rows(p)).toHaveCount(103);
  assert.equal(await p.evaluate(() => getSelection().toString()), selected);
});

test('a scroll racing compaction pins the earlier window only until Latest', async ({ open }) => {
  const p = await openReader(open);
  await compact(p, true);
  await p.waitForFunction(() => demo.release);
  const row = rows(p).nth(20);
  await row.evaluate(x => x.scrollIntoView({ block: 'center' }));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  await p.evaluate(() => demo.release());
  await expect(preview(p)).toContainText('After checkpoint');
  await expect(row).toBeInViewport();
  await expect(rows(p)).toHaveCount(103);
  assert.equal(await p.evaluate(() => demo.reads.at(-1)), '?omit=0');
  await p.getByRole('button', { name: /New · Latest/ }).click();
  await expect(rows(p)).toHaveCount(3);
  await expect.poll(() => gap(p)).toBeLessThanOrEqual(2);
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

test('a decision belongs to the question revision answered, not the proposal or a later edit', async ({ open }) => {
  const p = await openReader(open, {}, reader);
  await p.evaluate(() => {
    const original = { id: 'team/q', createdAt: demo.a.updatedAt, kind: 'QUESTION', status: 'OPEN', rev: 1, text: 'Include formatting?' };
    const revised = { ...original, rev: 2, text: 'Exclude formatting?' };
    const answer = { ...original, kind: 'DECISION', rev: 3, text: 'Yes' };
    demo.extra = { proposals: [{ version: 'one', turns: [1], state: 'accepted', note: original }] };
    demo.noteHistory = { note: { ...answer, answeredQuestion: revised.text }, history: [original, revised, answer] };
  });
  await byTitle(p, 'Alpha').click();
  const card = transcript(p).locator('.chat-document');
  const pair = /Include formatting\?[^]*Question answered · r2[^]*Exclude formatting\?[^]*Answered · r3[^]*Yes/;
  await expect(card).toHaveText(pair);
  await p.evaluate(() => {
    const h = demo.noteHistory;
    h.note = { ...h.history.at(-1), rev: 4, text: 'Later policy change' };
    h.history.push(h.note);
    demo.event('note', 1);
  });
  await expect(card).toContainText('Decision updated since · r4');
  await expect(card).toHaveText(pair);
  await expect(card).not.toContainText('Later policy change');
  await p.evaluate(() => { demo.noteHistory.history.splice(1, 1); demo.event('note', 2); });
  await expect(card).toContainText('Check the answer in Elm');
  await expect(card).not.toContainText('Yes');
  await p.evaluate(() => { demo.noteHistory.note.createdAt = 'another'; demo.event('note', 3); });
  await expect(card).toContainText('Original question no longer available');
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
  await expect(h.locator('code a svg.icon')).toBeVisible();
  const phase = p.locator('.conversation-reader-links .phase-link');
  await expect(phase.locator('svg.icon')).toBeVisible();
  const build = await phase.locator('path').first().getAttribute('d');
  await expect(h.locator('pre code').first()).toHaveText('code');
  await p.evaluate(() => {
    demo.event('transition', 1, { ws: 'team/task', data: { to: 'gate' } });
    demo.question = 'Next question'; demo.event('note', 2);
  });
  await expect(h).toContainText('Next question');
  await expect(p.locator('.conversation-reader-links')).toContainText('/team/task gate');
  await expect(phase).toHaveAccessibleName('gate');
  await expect(phase.locator('path').first()).not.toHaveAttribute('d', build);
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
  await p.getByRole('link', { name: 'All conversations' }).click();
  await expect(byTitle(p, 'Alpha')).toBeVisible();
});
