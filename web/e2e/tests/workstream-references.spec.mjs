// Workstreams named in a conversation: a note's chip with the icon and color
// of the phase the work is in now, not when the page read the conversation.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, mockThreads, test } from '../chat.mjs';

// Part of each icon's shape that no other phase's has.
const phases = {
  intake: ['Intake', 'tone-muted', 'points="22 12 16 12'],
  build: ['Build', 'tone-blue', 'd="m18 15 4-4"'],
  gate: ['Gate', 'tone-purple', 'd="m9 12 2 2 4-4"'],
  deliver: ['Deliver', 'tone-cyan', 'd="M13 6h3a2'],
  done: ['Done', 'tone-green', 'd="m16 9-5.5 5.5L8 12"'],
  failed: ['Failed', 'tone-red', 'd="m15 9-6 6"'],
  abandoned: ['Abandoned', 'tone-muted', '<rect x="9" y="9"'],
};

// Every one of these links names the workstream and shows its phase.
async function shows(links, count, path, phase) {
  const [label, tone, shape] = phases[phase];
  const name = `Workstream /${path} · ${label}`;
  await expect.poll(() => links.evaluateAll(all => all.map(a => a.getAttribute('aria-label')))).toEqual(Array(count).fill(name));
  for (const [title, href, classes, icons] of await links.evaluateAll(all => all.map(a =>
    [a.title, a.getAttribute('href'), a.className, [...a.querySelectorAll('svg')].map(svg => svg.innerHTML)]))) {
    assert.equal(title, name);
    assert.equal(href, '/ws/' + path);
    assert(classes.split(' ').includes(tone), classes);
    assert(icons.length === 1 && icons[0].includes(shape), `${phase}: ${icons}`);
  }
}

const hide = (page, value) => page.evaluate(hidden => {
  Object.defineProperty(document, 'hidden', { configurable: true, value: hidden });
  document.dispatchEvent(new Event('visibilitychange'));
}, value);

const link = (path, phase, ...mentions) =>
  ({ turn: 1, path, kind: 'TASK', phase, relation: 'Mentioned', mentions: ['/' + path, ...mentions] });

test('each phase has its icon, and a chip like a note’s', async ({ chat }) => {
  const { page, visit, history, related, toggleRelated, shot } = chat;
  const { msg, thread, threads } = await mockThreads(page);
  const names = Object.keys(phases);
  const long = end => 'atlas/' + 'orders-export/'.repeat(5) + end;
  const review = thread('review', 'Where does the export stand?', 'idle', 1);
  review.related = [
    link('atlas/task'), ...names.map(p => link('atlas/' + p, p)), link('atlas/new-name', 'done', '/atlas/old-name'),
    link(long('task')), link(long('work'), 'gate'),
  ];
  review.messages.push(msg('ASSISTANT', [
    'Compare /atlas/task with /atlas/build here.',
    names.map(p => `/atlas/${p}`).join(' '),
    'It was /atlas/old-name then.',
    'Not ~~/atlas/task or /atlas/gate~~ now.',
    `First /${long('task')} then`,
    `Next /${long('work')} then`,
  ].join('\n\n')));
  threads.unshift(review);
  await visit('/conversations/review');
  const line = text => history.locator('p').filter({ hasText: text });
  for (const phase of names) {
    await shows(line('/atlas/intake').locator(`a[href="/ws/atlas/${phase}"]`), 1, 'atlas/' + phase, phase);
  }
  await shows(line('It was').locator('a'), 1, 'atlas/new-name', 'done');
  await expect(line('It was').locator('a')).toHaveText('/atlas/old-name');

  // Box, mark, type and hover: the TASK's, but for the mark's color.
  const look = a => a.evaluate(a => {
    const of = (el, ...names) => names.map(name => getComputedStyle(el)[name]);
    const box = a.getBoundingClientRect(), mark = a.querySelector('svg').getBoundingClientRect();
    const path = a.querySelector('.note-path'), text = path.getBoundingClientRect();
    return {
      y: box.y, height: box.height, mark: [mark.x - box.x, mark.y - box.y, mark.width, mark.height], text: [text.x - box.x, text.y - box.y, text.height],
      chip: of(a, 'border', 'borderRadius', 'padding', 'backgroundColor', 'boxShadow', 'color'),
      path: of(path, 'fontFamily', 'fontSize', 'fontWeight', 'lineHeight', 'color'),
    };
  });
  const pair = line('Compare').locator('a');
  assert.deepEqual(await look(pair.nth(1)), await look(pair.nth(0)));
  const colors = await pair.evaluateAll(all => all.map(a => [a.querySelector('svg'), a].map(el => getComputedStyle(el).color)));
  assert.equal(colors[0][0], colors[0][1]);
  assert.notEqual(colors[1][0], colors[1][1]);
  for (const a of await pair.all()) {
    await a.hover();
    await expect(a.locator('.note-path')).toHaveCSS('text-decoration-line', 'underline');
  }
  const struck = line('Not').locator('del .note-path');
  await expect(struck).toHaveCount(2);
  for (const path of await struck.all()) await expect(path).toHaveCSS('text-decoration-line', 'line-through');
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(`phases-${colorScheme}`);
  }

  await page.setViewportSize({ width: 375, height: 812 });
  const [task, work] = [await look(line('First').locator('a')), await look(line('Next').locator('a'))];
  assert(task.height > 40, 'the long path wraps');
  assert.deepEqual({ ...work, y: 0 }, { ...task, y: 0 });
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await line('First').scrollIntoViewIfNeeded();
  await shot('phases-phone-light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('phases-phone-dark');
  await toggleRelated.click();
  await related.getByText('Mentions · 11').click();
  await shows(related.locator('a[href="/ws/atlas/failed"]'), 1, 'atlas/failed', 'failed');
});

test('an idle conversation follows its workstreams', async ({ chat, clock }) => {
  const { page, button, visit, shot, history, related, toggleRelated, noteText, getJSON, postJSON, idOf } = chat;
  const path = 'shipping/csv-2', other = 'shipping/labels';
  const at = id => '/v1/workstreams/' + encodeURIComponent(id);
  for (const id of [path, other]) {
    await postJSON('/v1/workstreams', { path: id, title: id, brief: 'Export shipping rules', repo: 'sample/atlas', stages: ['build', 'gate'] });
  }
  const id = await idOf('Review the shipping');
  await postJSON(`${api}/${id}/messages`, { text: `Is /${path} ready? And /${other}?` });
  await clock.settle(id);
  await visit('/conversations/' + id);
  // The action rows, what the owner typed, and Related.
  const all = target => page.locator(`.chat-thread a[href="/ws/${target}"]`);
  const both = (one, two) => Promise.all([shows(all(path), 4, path, one), shows(all(other), 2, other, two)]);
  await history.getByText(/Demo chief · turn 2/).waitFor();

  // Reading further up, with a proposal half edited and the details open.
  await button('Edit').click();
  await noteText.fill('Keep my unsaved rule');
  await history.locator('.chat-activity > summary').click();
  await history.evaluate(el => { el.scrollTop = 40; });
  // Last, as using the thread closes it.
  await toggleRelated.click();
  await related.getByText('Mentions · 1').click();
  await both('build', 'build');
  const place = () => page.evaluate(() => [
    document.querySelector('.chat-history').scrollTop, document.querySelector('.chat-history').scrollHeight,
    document.querySelectorAll('.chat-thread details[open]').length, document.querySelector('.review textarea').value,
  ]);
  const before = await place();
  assert.equal(before[0], 40);
  await expect(related.locator('.phase-link').first()).toBeVisible();
  const transcripts = [];
  page.on('request', r => { if (new URL(r.url()).pathname === `${api}/${id}`) transcripts.push(r.url()); });

  await clock.settle(path);
  await both('gate', 'build');
  await shot('live-gate');
  const { state } = await getJSON(at(other));
  await postJSON(`/v1/agents/${encodeURIComponent(state.waiting)}/stop`, {});
  await both('gate', 'failed');
  await postJSON(at(path) + '/stages', { stages: ['build'] }); // Gate off finishes it
  await both('done', 'failed');
  await shot('live-done');
  assert.deepEqual(await place(), before);

  // What the feed didn't say, because the tab was hidden.
  await hide(page, true);
  await postJSON(at(path) + '/steer', { text: 'Add the weight.' });
  await expect.poll(async () => (await getJSON(at(path))).workstream.phase).toBe('build');
  await shows(all(path), 4, path, 'done');
  await hide(page, false);
  await both('build', 'failed');
  assert.deepEqual(await place(), before);
  assert.deepEqual(transcripts, [], 'no transcript read for a phase');
});

test('a mention follows its workstream to a new path', async ({ chat }) => {
  const { page, visit, history } = chat;
  const feed = (type, event) => page.evaluate(([type, data]) =>
    window.feed.dispatchEvent(new MessageEvent(type, { data })), [type, JSON.stringify(event)]);
  const { msg, thread, threads } = await mockThreads(page);
  const review = thread('review', 'Where does the export stand?', 'idle', 1);
  review.related = [link('atlas/export', 'done')];
  review.messages.push(msg('ASSISTANT', 'See /atlas/export here.'));
  threads.unshift(review);
  await visit('/conversations/review');
  const links = history.locator('.phase-link');
  await shows(links, 1, 'atlas/export', 'done');
  await feed('transition', { ws: 'atlas/export', data: { to: 'build' } });
  await shows(links, 1, 'atlas/export', 'build');

  review.related = [link('books/export', 'done', '/atlas/export')];
  await feed('scope.moved', { data: { from: 'atlas/export', to: 'books/export' } });
  await shows(links, 1, 'books/export', 'done');
  await feed('transition', { ws: 'books/export', data: { to: 'build' } });
  await shows(links, 1, 'books/export', 'build');
  await expect(links).toHaveText('/atlas/export');
});

test('what Fab records names a workstream like the rest', async ({ chat }) => {
  const { page, visit, history, panel, shot } = chat;
  const { msg, thread, threads, reads } = await mockThreads(page);
  const review = thread('review', 'Tell me when the export is ready', 'idle', 1);
  const path = 'atlas/export', at = '2026-01-05T10:00:00Z';
  // Nothing in the conversation mentions it.
  review.related = [];
  review.workstreams = [{ ...link(path, 'deliver'), turn: 0, relation: 'Followed', mentions: [path] }];
  review.watches = [{ id: 1, turn: 1, workstream: path, reason: 'Compare it with what we agreed', ended: '', delivered: 0,
    returns: [{ turn: 2, phase: 'gate', label: 'repair limit reached' }] }];
  review.grants = [{ onAt: at, actions: [{ turn: 2, at, verb: 'steer', target: path, workstream: path, reason: 'It drops a page' }] }];
  review.messages.push(msg('ASSISTANT', 'I’ll watch it.'), { ...msg('USER', 'Fab event'), event: { at: '2026-01-05T12:30:00Z', items: [
    { kind: 'question', watch: 1, workstream: path, phase: 'gate', label: 'repair limit reached', at, reason: 'Compare it with what we agreed', text: 'Repair it again?', options: ['Keep fixing', 'Leave as draft'], recommended: 'Keep fixing' },
    { kind: 'error', workstream: 'atlas/gone', phase: 'build', label: 'a step couldn’t run', at: '2026-01-05T12:30:00Z', text: 'No such repository' },
  ] } }, msg('ASSISTANT', 'I had it repaired.'));
  Object.assign(review.conversation, { automatic: true, watching: 1, cause: { workstream: path, phase: 'gate', label: 'repair limit reached', more: 1 } });
  threads.unshift(review);
  await visit('/conversations/review');

  // The event, the watch's line and panel, and the decision.
  const links = page.locator(`.chats a[href="/ws/${path}"]`);
  const event = history.locator('.fab-wake').first();
  const recorded = async () => {
    await expect(event).toHaveText(/^\/atlas\/export · Gate · repair limit reached · since \w+ \d+, \d\d:\d\d.*“Compare it with what we agreed” · Turn 1.*Repair it again\?.*Keep fixing · Leave as draft/s);
    await expect(history.locator('.chat-watch')).toHaveText(/^Watching.*atlas\/export · Back in Turn 2$/);
    await expect(panel.locator('.watches-row')).toContainText('Last back in Turn 2 · Gate · repair limit reached');
    await expect(page.locator('.chat-link.current')).toHaveText(/atlas\/export · Gate · repair limit reached · \+1 more$/s);
  };
  await shows(links, 4, path, 'deliver');
  await recorded();
  await expect(event.getByRole('link', { name: 'Turn 1' })).toHaveAttribute('href', '/conversations/review?turn=1');
  const gone = history.locator('.fab-wake').nth(1);
  await expect(gone).toHaveText(/^\/atlas\/gone · Build · a step couldn’t run/);
  await expect(gone).not.toContainText('since');
  await expect(gone.locator('a')).toHaveCount(0);
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(`event-${colorScheme}`);
  }
  await page.setViewportSize({ width: 375, height: 812 });
  await event.scrollIntoViewIfNeeded();
  await shot('event-phone-dark');
  await page.setViewportSize({ width: 1280, height: 840 });

  const feed = (type, event) => page.evaluate(([type, data]) =>
    window.feed.dispatchEvent(new MessageEvent(type, { data })), [type, JSON.stringify(event)]);
  await feed('transition', { ws: path, data: { to: 'build' } });
  await shows(links, 4, path, 'build');
  await recorded();

  // A path may name something else by now, and then nothing.
  const moved = () => feed('scope.moved', { data: { from: 'atlas/other', to: 'atlas/elsewhere' } });
  review.workstreams[0].phase = 'done';
  await moved();
  await shows(links, 4, path, 'done');
  review.workstreams = [];
  await moved();
  await expect(links).toHaveCount(0);
  await expect(event).toHaveText(/^\/atlas\/export · Gate · repair limit reached/);
  assert(reads.every(id => !id || id === 'review'));
});

test('a dropped feed and a late read leave the current phase', async ({ chat, clock, browser, fab }) => {
  const { page, visit, history, getJSON, postJSON } = chat;
  const path = 'refs/export';
  const at = '/v1/workstreams/' + encodeURIComponent(path);
  await postJSON('/v1/workstreams', { path, title: 'Export', brief: 'Export', repo: 'sample/atlas', stages: ['build', 'gate'] });
  const phase = phase => expect.poll(async () => (await getJSON(at)).workstream.phase).toBe(phase);
  await phase('build');
  const { conversation: { id } } = await postJSON(api, { text: `Is /${path} ready?` });
  await clock.settle(id);
  await expect.poll(async () => (await getJSON(`${api}/${id}`)).conversation.state).toBe('idle');

  // The server's stream ends, and the browser's next one waits.
  const reconnect = Promise.withResolvers(), dropped = Promise.withResolvers();
  let streams = 0;
  await page.route('**/v1/events?*', async route => {
    if (++streams === 1) {
      const seen = new URL(route.request().url()).searchParams.get('seen');
      return route.fulfill({ contentType: 'text/event-stream', body: `retry: 100\nid: ${seen}\nevent: cursor\ndata: {}\n\n` });
    }
    dropped.resolve();
    await reconnect.promise;
    return route.continue();
  });
  await visit('/conversations/' + id);
  const links = history.locator(`a[href="/ws/${path}"]`);
  await shows(links, 2, path, 'build'); // the demo's reply repeats it
  // Another names it only in its watch.
  const { conversation: { id: watcher } } = await postJSON(api, { text: `Demo: watch ${path} Check it` });
  await clock.settle(watcher);
  const other = await browser.newPage({ baseURL: fab });
  await other.route('**/v1/events?*', async route => { await reconnect.promise; return route.continue(); });
  await other.goto('/conversations/' + watcher);
  const card = other.locator('.chat-watch a');
  await shows(card, 1, path, 'build');
  await dropped.promise;
  await clock.settle(path);
  await phase('gate');
  await shows(links, 2, path, 'build');
  await shows(card, 1, path, 'build');
  // The first attempt to catch up fails too.
  await page.route(`**${api}/${id}/related`, route => route.abort(), { times: 1 });
  reconnect.resolve();
  await shows(links, 2, path, 'gate');
  await shows(card, 1, path, 'gate');
  await other.close();

  // A read of the conversation from before a transition, answered after it.
  const reading = Promise.withResolvers();
  await page.route(url => url.pathname === `${api}/${id}`, route => reading.resolve(route), { times: 1 });
  await postJSON(`${api}/${id}/rename`, { title: 'Export status' });
  const read = await reading.promise;
  const stale = await read.fetch();
  assert.equal((await stale.json()).related[0].phase, 'gate');
  await postJSON(at + '/stages', { stages: ['build'] });
  await shows(links, 2, path, 'done');
  await read.fulfill({ response: stale });
  await expect(page.getByRole('heading', { name: 'Export status' })).toBeVisible();
  await shows(links, 2, path, 'done');
});

test.describe('with earlier turns left out', () => {
  test.use({ demo: { held: true, seed: 'window' } });

  test('Related follows their workstreams, and a TASK just started', async ({ chat, clock }) => {
    const { visit, related, toggleRelated, postJSON, idOf } = chat;
    await visit('/conversations/' + await idOf('Audit the quarterly export'));
    await toggleRelated.click();
    await related.getByText('Mentions · 2').click();
    const row = related.locator('.row').filter({ hasText: '/atlas/manifest' });
    await row.getByRole('link', { name: 'Turn 1' }).waitFor();
    await expect(row.locator('.phase-link')).toHaveCount(0);
    const path = 'atlas/manifest';
    await postJSON('/v1/workstreams', { path, title: 'Manifest', brief: 'Check it', repo: 'sample/atlas', stages: ['build', 'gate'] });
    await shows(row.locator('.phase-link'), 1, path, 'build');
    await clock.settle(path);
    await shows(row.locator('.phase-link'), 1, path, 'gate');
  });
});
