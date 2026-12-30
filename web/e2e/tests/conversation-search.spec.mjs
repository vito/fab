// Searching conversations, and landing on the match.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { mockThreads, test } from '../chat.mjs';

test('search opens matches in dialogue, tools and reasoning', async ({ chat }) => {
  const { page, posts, visit, button, shot, focused, history, search, include, hits, match } = chat;
  await visit('/conversations');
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
  // On a phone the results and the conversation take turns.
  const results = button('Back to results');
  await page.setViewportSize({ width: 375, height: 812 });
  await results.click();
  await hits.getByText('Reasoning').click();
  await focused('.reasoning[open] #chat-match');
  await expect(hits.first()).toBeHidden();
  await shot('search-mobile');
  await results.click();
  await focused('#chat-result');
  await expect(include).toBeChecked();
  await expect(search).toHaveValue('totals');
  await search.fill('workstream');
  await hits.getByText('Tool call · Arguments').click();
  await focused('.chat-detail[open] #chat-match');
  await expect(match).toHaveText('workstream');
  await results.click();
  await search.fill('events');
  await hits.getByText('Tool call', { exact: true }).click();
  await focused('.chat-detail[open] summary #chat-match');
  await results.click();
  await include.uncheck();
  await search.fill('the export going');
  await hits.getByText('Title').click();
  await focused('h1 #chat-match');
  await results.click();
  await hits.getByText('You').click();
  await focused('.mine #chat-match');
  await page.emulateMedia({ colorScheme: 'light' });
  await page.setViewportSize({ width: 1280, height: 840 });
  await search.clear();
  await page.getByRole('link', { name: 'New', exact: true }).click();
  await page.waitForURL('/conversations?new=1');
  await page.locator('.chat-new textarea').waitFor();
  assert.deepEqual(posts, []);
});

test('a late response cannot replace a newer search', async ({ chat }) => {
  const { page, visit, button, focused, search, include, hits } = chat;
  const mock = await mockThreads(page);
  const { a } = mock;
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
  await search.fill('?');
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
});

test('a hit follows its queued message past a new step', async ({ chat }) => {
  const { page, visit, focused, history, search, hits } = chat;
  const mock = await mockThreads(page);
  const { msg, thread, threads } = mock;
  await visit('/conversations');
  // The result was captured with two receipts immediately after the input.
  // By the time it opens a step has landed ahead of both identical sends.
  const moved = thread('moved', 'Check timings', 'idle', 1);
  const repeated = 'Check the slowest timing';
  moved.messages.push(msg('ASSISTANT', repeated),
    { ...msg('USER', repeated), sendState: 'uncertain' },
    { ...msg('USER', repeated), sendState: 'confirmed', ref: '#2' });
  threads.push(moved);
  await page.route('**/v1/conversations/search?*', route => route.fulfill({ json: { more: false, hits: [
    { ...moved.conversation, message: 2, block: 0, kind: 'user', followup: 2, match: repeated },
  ] } }), { times: 1 });
  await search.fill(repeated);
  await hits.click();
  await focused('.mine #chat-match');
  await expect(history.locator('article:has(#chat-match) strong')).toHaveText('You · #2 · Confirmed', { useInnerText: true });
});
