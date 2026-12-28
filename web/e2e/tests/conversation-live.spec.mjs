// What reaches a page on its own: the feed, streamed replies, and what it
// missed while hidden.
import assert from 'node:assert/strict';
import { createServer } from 'node:http';
import { expect } from '@playwright/test';
import { mockThreads, saved, test } from '../chat.mjs';
import { quiet } from '../fixtures.mjs';

test('Home reads the summary once, then follows the feed', async ({ chat }) => {
  const { page, visit, reload } = chat;
  const { threads, reads } = await mockThreads(page);
  await quiet(page);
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
  threads.forEach(t => { t.conversation.state = 'idle'; });
  await page.evaluate(() => {
    window.feed.dispatchEvent(new Event('error'));
    window.feed.dispatchEvent(new Event('open'));
  });
  await dot.waitFor({ state: 'detached' });
});

test('Back to a cached Home catches up', async ({ chat }) => {
  const { page, visit, postJSON } = chat;
  await mockThreads(page);
  await visit('/');
  const dot = page.locator('nav .working[href="/conversations"]');
  await dot.waitFor();
  // Home's feed is closed while the document is frozen. No later event
  // should be necessary to see a TASK created in the meantime.
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  await visit('/how-it-works');
  await postJSON('/v1/notes', { id: 'atlas/while-away', kind: 'TASK', text: 'Ready while away', labels: ['repo:sample/atlas'] });
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await page.locator('[data-queue="Ready"]').click();
  await page.locator('[data-item="ready:atlas/while-away"]').waitFor();
  await page.keyboard.press('Escape');
  await dot.waitFor();
});

test('events about other things read no conversation again', async ({ chat }) => {
  const { page, visit, link } = chat;
  const { reads } = await mockThreads(page);
  await quiet(page);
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
});

test('Needs you stays in view while the board loads', async ({ chat }) => {
  const { page, visit } = chat;
  await mockThreads(page);
  await page.setViewportSize({ width: 375, height: 812 });
  await page.route('**/v1/workstreams', async route => {
    const { workstreams } = await (await route.fetch()).json();
    await new Promise(resolve => setTimeout(resolve, 400));
    await route.fulfill({ json: { workstreams: Array.from({ length: 16 }, (_, i) =>
      ({ ...workstreams[0], id: `board-${i}`, phase: 'build' })) } });
  });
  await visit('/conversations/c');
  const fallback = page.locator('.chat-prompts').getByRole('link', { name: 'Needs you' });
  await fallback.waitFor();
  await fallback.click();
  await page.waitForURL('/#needs-you');
  await page.locator('[data-queue="Build"]').getByText('16').waitFor();
  await page.locator('[data-tab="Needs you"][aria-pressed=true]').waitFor();
  await page.waitForFunction(() => {
    const top = document.querySelector('#needs-you').getBoundingClientRect().top;
    return top >= 56 && top < innerHeight / 2;
  });
});

test('a conversation that is gone says so', async ({ chat }) => {
  const { page, visit, link, history, idOf } = chat;
  await visit('/conversations/missing');
  await page.getByText(/not found/i).waitFor();
  await link(await idOf(saved)).click();
  await history.getByText(saved).waitFor();
});

test('five tabs hold one stream each, and leave room to Interrupt', async ({ browser, fab }) => {
  const { context, url, conversation, pauses, feeds, replies, close } = await streams(browser, fab);
  try {
    let tab;
    for (let i = 0; i < 5; i++) {
      if (tab) {
        await hide(tab, true);
        await tab.locator('.chat-preview').waitFor({ state: 'detached' });
      }
      tab = await context.newPage();
      await tab.goto(url);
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
  } finally {
    await close();
  }
});

test('a reply grows without moving its reader', async ({ browser, fab }) => {
  const live = await streams(browser, fab);
  const { context, url, input, messages, push, frame, replies, close } = live;
  try {
    const tab = await context.newPage();
    await tab.goto(url);
    await tab.locator('.live.up').waitFor();
    await tab.locator('.chat-preview').getByText('Preview 1').waitFor();
    const history = tab.locator('.chat-history');
    await expect(history.locator('.chat-message > strong:visible')).toHaveText(['You', 'Chief'], { useInnerText: true });
    await expect(history.locator('.chat-preview')).toHaveText(/^Chief\s+Preview 1$/, { useInnerText: true });
    live.delay = true;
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
        assert.equal(live.subscriptions, 1);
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
      await tab.locator('.chat-preview').getByText(terminal ? 'Preview 2' : 'Next step').waitFor();
      await tab.waitForTimeout(80);
      assert.equal(await history.evaluate(h => h.scrollTop), offset);
    }
    assert.equal(live.subscriptions, 2);
  } finally {
    await close();
  }
});

test('a read from before a saved step does not replace its reply', async ({ browser, fab }) => {
  const { context, url, messages, push, frame, replies, close } = await streams(browser, fab);
  try {
    const tab = await context.newPage();
    await tab.goto(url);
    await tab.locator('.chat-preview').getByText('Preview 1').waitFor();
    const text = 'First line\n\n' + '- Sample timing\n'.repeat(120);
    const [stream] = replies;
    push(stream, frame(text));
    const history = tab.locator('.chat-history');
    await tab.waitForFunction(() => document.querySelector('.chat-history').scrollTop > 1000);
    const offset = await history.evaluate(h => h.scrollTop = 200);
    // A poll reads the conversation, the step is saved and the next begins,
    // and only then does the poll answer.
    const polling = Promise.withResolvers();
    await tab.route('**/v1/conversations/stream*', route => polling.resolve(route), { times: 1 });
    const poll = await polling.promise;
    const before = await poll.fetch();
    messages.push({ role: 'ASSISTANT', text });
    push(stream, frame('Next step'));
    await tab.waitForTimeout(200);
    await poll.fulfill({ response: before }).catch(() => {}); // the page may have given up on it
    await tab.waitForTimeout(100);
    await history.locator('.chat-preview').getByText('Next step').waitFor();
    await expect(history.getByText('First line')).toHaveCount(1);
    assert.equal(await history.evaluate(h => h.scrollTop), offset);
  } finally {
    await close();
  }
});

test('a hidden tab catches up on another page', async ({ browser, fab }) => {
  const { context, url, conversation, workstream, activity, feeds, replies, close } = await streams(browser, fab);
  try {
    const tab = await context.newPage();
    await tab.goto(url);
    await tab.locator('.live.up').waitFor();
    await tab.locator('.chat-preview').getByText('Preview 1').waitFor();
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
  } finally {
    await close();
  }
});

test('recent activity notices what finished, by keyboard on a phone', async ({ browser, fab }) => {
  const { context, url, conversation, activity, close } = await streams(browser, fab);
  try {
    conversation.state = 'idle';
    const at = new Date().toISOString();
    activity.push({ key: 'stream:1', at, id: 'stream', title: 'Timing', state: 'idle' },
      { key: 'step:1', at, id: 'other/path', title: 'Import', from: 'build', to: 'gate' });
    const tab = await context.newPage();
    await tab.goto(url);
    await tab.locator('.live.up').waitFor();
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
  } finally {
    await close();
  }
});

const hide = (tab, value) => tab.evaluate(hidden => {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
  document.dispatchEvent(new Event('visibilitychange'));
}, value);

// One running conversation and a workstream, on real long-lived HTTP/1.1
// responses that share one browser connection pool. Headless pages don't
// background each other, so tests drive visibility with hide.
async function streams(browser, fab) {
  const context = await browser.newContext();
  context.setDefaultTimeout(5000);
  const conversation = { id: 'stream', title: 'Timing', state: 'running', model: 'fixture', updatedAt: new Date().toISOString() };
  const input = { role: 'USER', text: 'Check timings', turnState: 'running' };
  const messages = [input];
  const activity = [];
  const feeds = new Set(), replies = new Set();
  const pauses = [];
  const live = { delay: false, subscriptions: 0 };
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
      if (streams === replies) push(res, frame(`Preview ${++live.subscriptions}`));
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
      if (live.delay && path.endsWith('/stream')) await new Promise(resolve => setTimeout(resolve, 250));
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify(path === '/v1/conversations' ? { conversations: [conversation] } : { conversation, messages }));
      return;
    }
    const upstream = await fetch(`${fab}${req.url}`);
    res.writeHead(upstream.status, { 'Content-Type': upstream.headers.get('content-type') || 'application/octet-stream' });
    res.end(Buffer.from(await upstream.arrayBuffer()));
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  return Object.assign(live, {
    context, url: `http://127.0.0.1:${server.address().port}/conversations/stream`,
    conversation, input, messages, activity, workstream, pauses, feeds, replies, push, frame,
    close: async () => {
      await context.close();
      server.close();
      server.closeAllConnections();
    },
  });
}
