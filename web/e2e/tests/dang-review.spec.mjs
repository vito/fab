import assert from 'node:assert/strict';
import { test, expect } from '../chat.mjs';
import { dang, shown } from '../dang.mjs';
import { doubleClick, painted } from '../fixtures.mjs';

const root = dang + '?page=conversations';
const thread = root + '&thread=A%2F1';
const base = '/v1/conversations/A%2F1/';
const at = '2026-12-20T10:00:00Z';
const task = {slot: 7, version: 'v1', state: 'pending', turns: [1], startCandidate: true,
  note: {id: 'team/export', kind: 'TASK', by: 'AGENT', text: 'Export orders', status: 'OPEN', labels: ['repo:sample/atlas']}};
const saved = {...task, startCandidate: false, state: 'accepted', version: 'recorded', acceptedFrom: 'v1'};
const accept = [base + 'proposals/accept', {version: 'v1', note: {id: task.note.id}, rejected: []}];
const start = ['/v1/workstreams', {path: task.note.id, acceptedVersion: 'recorded'}];
const steer = {...task, operation: 'steer', startCandidate: false, note: {id: '', kind: '', text: ''},
  steer: {workstream: 'team/watch', text: 'Include refunds', images: []}};
const button = (p, name) => p.getByRole('button', {name, exact: true});
const message = p => p.getByRole('textbox', {name: 'Message to chief'});
const open = p => button(p, 'Review proposal').first().click();
const update = (p, type = 'note.changed') => p.evaluate(type => window.tick(type), type);

// Keep both streams open. Only a deliberate mutation can affect the fake
// ledger. A dropped response need not mean the mutation failed.
async function fixture(p, proposal = task, state = 'idle', url = thread) {
  const a = {id: 'A/1', title: 'Alpha', state, updatedAt: at};
  const b = {...a, id: 'B', title: 'Beta', state: 'idle'};
  const messages = [{role: 'USER', turnState: 'complete', text: 'Plan an export.'}];
  const detail = {conversation: a, messages, proposals: proposal ? [proposal] : []};
  const f = {detail, seen: [], writes: [], prompts: [], ready: {reasons: {v1: ''}, targets: {
    v1: {path: 'team/watch', title: 'Watch', phase: 'build', waiting: false},
  }}};
  await p.addInitScript(() => {
    const fetch = window.fetch;
    window.fetch = (path, options) => {
      const url = new URL(path, location.href);
      const live = url.pathname.endsWith('/live');
      if (!live && url.pathname !== '/v1/events') return fetch(path, options);
      return new Response(new ReadableStream({start(c) {
        const put = text => c.enqueue(new TextEncoder().encode(text));
        if (live) {
          window.frame = text => put(`data: ${JSON.stringify({base: 1, blocks: [{kind: 'TEXT', text}]})}\n\n`);
        } else {
          let seq = +(url.searchParams.get('seen') || 0);
          const event = type => put(`id: ${seq}\nevent: ${type}\ndata: ${JSON.stringify({type, seq})}\n\n`);
          event('cursor');
          window.tick = type => { seq++; event(type); };
        }
      }}), {headers: {'Content-Type': 'text/event-stream'}});
    };
  });
  await p.route('**/v1/**', async r => {
    const req = r.request(), path = new URL(req.url()).pathname;
    const send = json => r.fulfill({json});
    if (req.method() !== 'GET') {
      const body = req.postDataJSON();
      if (path === base + 'proposals/seen') { f.seen.push(body); return send({seen: body.version}); }
      if (body?.secret !== undefined) {
        f.writes.push([path, {onlySyntheticInput: body.secret === 'synthetic-input' && Object.keys(body).length === 1}]);
      } else f.writes.push([path, body]);
      if (f.write) return f.write(r, path, body);
      return r.fulfill({status: 403, json: {error: 'Not allowed'}});
    }
    if (path === '/v1/conversations') return send({conversations: [a, b]});
    if (path === base.slice(0, -1)) return send(detail);
    if (path === '/v1/conversations/B') return send({conversation: b, messages});
    if (path === base + 'proposals') return send(f.ready);
    if (path === base + 'prompts') return send({turn: 1, prompts: f.prompts});
    if (path === '/v1/workstreams') return send({workstreams: []});
    if (path === '/v1/ready') return send({ready: []});
    if (path === '/v1/activity') return send([]);
    if (path === '/v1/needs') return send({needs: (f.needs ?? f.prompts).map(prompt => ({
      id: prompt.ws + ':' + prompt.id, kind: 'prompt', ws: prompt.ws, at, prompt,
    }))});
    if (path === '/v1/notes/team%2Fq') return send(f.history);
    if (path === '/v1/models') return send({models: [
      {model: 'sample', provider: 'fixture', group: 'fixture', groupName: 'Fixture', name: 'Sample', efforts: ['low']},
    ]});
    return r.fulfill({status: 404, json: {error: 'Unknown fixture'}});
  });
  await p.goto(url, {waitUntil: 'domcontentloaded'});
  await expect(message(p)).toBeEditable();
  await p.waitForFunction(() => !!window.tick);
  return f;
}

// Keep the periodic clock from racing the deliberately reordered reads.
const noPoll = p => p.addInitScript(() => {
  const later = window.setTimeout;
  window.setTimeout = (fn, ms, ...args) => ms === 3000 ? 0 : later(fn, ms, ...args);
});
const detailPath = /\/v1\/conversations\/A%2F1(?:\?.*)?$/;

test('a first interruption retires follow-up and review actions before any prior control', async ({chat: {page: p}}) => {
  await p.setViewportSize({width: 375, height: 812});
  await noPoll(p);
  const f = await fixture(p, task, 'running');
  const old = structuredClone(f.detail);
  const heading = p.locator('.chat-heading');
  const toggle = p.getByRole('switch', {name: 'Keep going'});
  const held = Promise.withResolvers();
  let reads = 0;
  await p.route(detailPath, async r => {
    if (++reads === 1) { await held.promise; return r.fulfill({json: old}); }
    if (reads === 2) return r.fulfill({status: 503});
    return r.fallback();
  });
  await message(p).fill('A follow-up only');
  await expect(button(p, 'Send')).toBeEnabled();
  Object.assign(f.detail.conversation, {updatedAt: '2026-12-20T10:00:00.000000001Z', state: 'interrupted'});
  await update(p, 'transition');
  await expect(heading).toContainText('Last confirmed: interrupted');
  await expect(p.locator('.chat-foot')).not.toContainText('Send a follow-up');
  await expect(toggle).toHaveAttribute('aria-disabled', 'true');
  await message(p).press('Control+Enter');
  await expect(button(p, 'Send')).toBeDisabled();
  await open(p);
  await expect(button(p, 'Accept')).toBeDisabled();
  await button(p, 'Close').click();
  held.resolve();
  await expect(heading).toContainText('Stale conversation');
  await message(p).press('Control+Enter');
  await button(p, 'Retry').click();
  await expect(heading).toContainText('Read failed');
  await message(p).press('Control+Enter');
  await expect(button(p, 'Send')).toBeDisabled();
  await button(p, 'Retry').click();
  await expect(heading).toContainText('interrupted · Turn 1');
  await expect(message(p)).toHaveValue('A follow-up only');
  assert.equal(reads, 3);
  assert.deepEqual([f.writes, f.seen], [[], []]);
  f.write = r => r.fulfill({status: 202, json: f.detail});
  await message(p).press('Control+Enter');
  await expect(message(p)).toHaveValue('');
  assert.deepEqual(f.writes, [[base + 'messages', {text: 'A follow-up only'}]]);
});

for (const order of ['detail first', 'list first']) test(`returning via Usage: reconcile a newer first list once (${order})`, async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, task);
  await message(p).fill('Check first');
  await p.locator('.topbar').getByRole('link', {name: 'Usage'}).click();
  await expect(p).toHaveURL(/page=usage/);
  const heading = p.locator('.chat-heading');
  const old = structuredClone(f.detail);
  const current = {...old.conversation, updatedAt: '2026-12-20T10:00:01Z', state: 'waiting'};
  const list = Promise.withResolvers(), first = Promise.withResolvers(), second = Promise.withResolvers();
  let reads = 0;
  await p.route('**/v1/conversations', async r => {
    await list.promise;
    await r.fulfill({json: {conversations: [current, {...old.conversation, title: 'Beta', id: 'B'}]}});
  });
  await p.route(detailPath, async r => {
    if (++reads === 1) { await first.promise; return r.fulfill({json: old}); }
    if (reads === 2) { await second.promise; return r.fulfill({json: {...old, conversation: current}}); }
    return r.fulfill({status: 503});
  });
  await p.goBack();
  await expect.poll(() => reads).toBe(1);
  if (order === 'detail first') {
    first.resolve();
    await expect(heading).toContainText('idle · Turn 1');
    list.resolve();
    await expect(button(p, 'Send')).toBeDisabled();
    await message(p).press('Control+Enter');
  } else {
    list.resolve();
    await expect(heading).toContainText('Last confirmed: waiting');
    assert.equal(reads, 1);
    first.resolve();
  }
  await expect.poll(() => reads).toBe(2);
  await expect(heading).toContainText('Last confirmed: waiting');
  second.resolve();
  await expect(heading).toContainText('waiting · Turn 1');
  await expect(message(p)).toHaveValue('Check first');
  await expect(button(p, 'Send')).toBeEnabled();
  assert.equal(reads, 2);
  await p.getByRole('link', {name: 'Beta', exact: true}).click();
  await expect(heading).toContainText('Beta');
  Object.assign(current, {updatedAt: '2026-12-20T10:00:02Z', state: 'interrupted'});
  await update(p, 'transition');
  await expect(p.locator('[data-thread="A/1"]')).toContainText('interrupted');
  Object.assign(current, old.conversation);
  await p.getByRole('link', {name: 'Alpha', exact: true}).click();
  await expect(p.locator('.chat-main')).toContainText('Read failed');
  await expect(heading).toContainText('Last confirmed: interrupted');
  await expect(message(p)).toHaveCount(0);
  assert.deepEqual(f.writes, []);
});

const center = async control => {
  await control.scrollIntoViewIfNeeded();
  const {x, y, width, height} = await control.boundingBox();
  return {x: x + width / 2, y: y + height / 2};
};

// Deliver a real press to the old DOM and release it only after repaint.
// A touch browser can synthesize a click on an entirely different node.
async function heldPress(p, control, touch, repaint, {disabled = false} = {}) {
  if (disabled) await expect(control).toBeDisabled();
  else await expect(control).toBeEnabled();
  const {x, y} = await center(control);
  assert(await control.evaluate((el, {x, y}) => el.contains(el.getRootNode().elementFromPoint(x, y)), {x, y}));
  if (touch) {
    const cdp = await p.context().newCDPSession(p);
    const timestamp = Date.now() / 1000;
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [{x, y}], timestamp});
    await repaint();
    await cdp.send('Input.dispatchTouchEvent', {type: 'touchEnd', touchPoints: [], timestamp: timestamp + .145});
    await cdp.detach();
  } else {
    await p.mouse.move(x, y);
    await p.mouse.down();
    await repaint();
    await p.mouse.up();
  }
  await painted(p);
}

const phone = (browser, baseURL) => browser.newPage({baseURL, viewport: {width: 375, height: 812}, hasTouch: true, isMobile: true});

for (const interrupted of [true, false]) test(`touch Send during refresh: ${interrupted ? 'interrupted' : 'same turn'}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  const text = 'Only a follow-up';
  await message(p).fill(text);
  const send = button(p, 'Send');
  const hold = Promise.withResolvers(), list = Promise.withResolvers();
  await p.route(detailPath, async r => { await hold.promise; await r.fallback(); });
  await p.route('**/v1/conversations', async r => { await list.promise; await r.fallback(); });
  const pending = Promise.all([p.waitForRequest(detailPath), p.waitForRequest('**/v1/conversations')]);
  await update(p);
  await pending;
  await heldPress(p, send, true, async () => {
    f.detail.messages[0].text = 'Repainted';
    if (interrupted) {
      Object.assign(f.detail.conversation, {state: 'interrupted', updatedAt: '2026-12-20T10:00:02Z'});
    }
    list.resolve();
    if (interrupted) await expect(p.locator('.chat-heading')).toContainText('Last confirmed: interrupted');
    hold.resolve();
    await expect(p.locator('#row-0')).toContainText('Repainted');
    await expect(p.locator('.chat-heading')).toContainText((interrupted ? 'interrupted' : 'running') + ' · Turn 1');
    await expect(send).toBeEnabled();
  });
  if (interrupted) {
    assert.deepEqual(f.writes, []);
    await expect(message(p)).toHaveValue(text);
    await send.tap();
  }
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'messages', {text}]]);
  await p.close();
});

for (const change of ['interruption', 'model']) test(`pinned reread retires authority from compacted detail: ${change}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  const text = 'Follow-up only';
  await message(p).fill(text);
  const send = button(p, 'Send');
  const history = p.locator('.chat-history');
  const messages = f.detail.messages.concat(Array.from({length: 60}, (_, i) => ({role: 'ASSISTANT', text: `Saved ${i}`})));
  f.detail.messages = messages;
  await update(p);
  await expect(p.locator('#row-60')).toBeInViewport();
  const changed = change === 'interruption' ? {state: 'interrupted', updatedAt: '2026-12-20T10:00:02Z'} : {model: 'sample', provider: 'fixture'};
  const conversation = {...f.detail.conversation, ...changed};
  const compact = Promise.withResolvers(), pinned = Promise.withResolvers();
  const reads = [];
  await p.route(detailPath, async r => {
    reads.push(new URL(r.request().url()).search);
    if (reads.length === 1) {
      await compact.promise;
      return r.fulfill({json: {conversation, omitted: {messages: 40, committed: 40, gap: 40},
        messages: [messages[0], ...messages.slice(41)]}});
    }
    if (reads.length === 2) { await pinned.promise; return r.fulfill({status: 503}); }
    if (reads.length === 3 && change === 'interruption') return r.fulfill({json: f.detail});
    return r.fulfill({json: {conversation, messages}});
  });
  await update(p);
  await expect.poll(() => reads.length).toBe(1);
  const anchor = p.locator('#row-12');
  await anchor.evaluate(el => el.scrollIntoView({block: 'center'}));
  await p.waitForFunction(() => document.querySelector('chat-position').value === 'below');
  const top = () => anchor.evaluate(el => el.getBoundingClientRect().top - el.closest('.chat-history').getBoundingClientRect().top);
  const y = await top();
  await heldPress(p, send, true, async () => {
    compact.resolve();
    await expect.poll(() => reads.length).toBe(2);
    await painted(p);
  });
  assert.deepEqual(reads, ['', '?omit=0']);
  assert.deepEqual(f.writes, []);
  const checkPinned = async () => {
    await expect(send).toBeDisabled();
    await message(p).press('Control+Enter');
    await expect(message(p)).toHaveValue(text);
    await expect(history.locator('article')).toHaveCount(messages.length);
    await expect.poll(async () => Math.abs(await top() - y)).toBeLessThanOrEqual(2);
    if (change === 'interruption') await expect(p.locator('.chat-heading')).toContainText('Last confirmed: interrupted');
    assert.deepEqual(f.writes, []);
  };
  await checkPinned();
  pinned.resolve();
  await expect(p.locator('.chat-heading')).toContainText('Read failed');
  await checkPinned();
  if (change === 'interruption') {
    await button(p, 'Retry').click();
    await expect(p.locator('.chat-heading')).toContainText('Stale conversation');
    await checkPinned();
  }
  await button(p, 'Retry').click();
  await expect(send).toBeEnabled();
  await expect(p.locator('.chat-counts')).toContainText(change === 'interruption' ? 'interrupted · Turn 1' : 'sample');
  assert.deepEqual(reads, ['', '?omit=0', '?omit=0', ...(change === 'interruption' ? ['?omit=0'] : [])]);
  await send.tap();
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'messages', {text}]]);
  await p.close();
});

for (const action of ['Retry', 'Send']) test(`touch on disabled ${action} cannot carry through model confirmation`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'failed');
  const gate = Promise.withResolvers();
  const choice = {model: 'sample', provider: 'fixture'};
  f.write = async (r, path) => {
    if (path !== base + 'model') return r.fulfill({status: 403, json: {error: 'Refused'}});
    await gate.promise;
    Object.assign(f.detail.conversation, choice);
    return r.fulfill({json: choice});
  };
  const text = 'Do not start yet';
  await message(p).fill(text);
  await p.locator('.chat-composer .model-trigger').click();
  const field = p.getByRole('combobox', {name: 'Chief model'});
  await field.fill('sample');
  await expect(p.locator('model-options [role=option]')).toHaveCount(1);
  await field.press('Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  const control = button(p, action);
  await heldPress(p, control, true, async () => {
    gate.resolve();
    await expect(p.locator('.chat-counts')).toContainText('sample');
    await expect(control).toBeEnabled();
  }, {disabled: true});
  assert.deepEqual(f.writes, [[base + 'model', choice]]);
  await expect(message(p)).toHaveValue(text);
  await control.tap();
  await expect.poll(() => f.writes.length).toBe(2);
  assert.deepEqual(f.writes, [[base + 'model', choice],
    action === 'Retry' ? [base + 'retry', {failedAt: at}] : [base + 'messages', {text}]]);
  await p.close();
});

for (const touch of [true, false]) test(`Retry cannot carry over to another model (touch=${touch})`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'failed');
  const retry = button(p, 'Retry');
  const hold = Promise.withResolvers();
  await p.route('**/v1/conversations', async r => { await hold.promise; await r.fallback(); });
  await heldPress(p, retry, touch, async () => {
    Object.assign(f.detail.conversation, {model: 'sample', provider: 'fixture'});
    await update(p);
    await expect(p.locator('.chat-heading')).toContainText('sample');
    await expect(retry).toBeEnabled();
  });
  assert.deepEqual(f.writes, []);
  hold.resolve();
  await retry.press('Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'retry', {failedAt: at}]]);
  await p.close();
});

for (const state of ['interrupted', 'paused', 'running']) test(`a held Send cannot change intent: running → ${state}`, async ({chat: {page: p}}) => {
  const f = await fixture(p, null, 'running');
  const send = button(p, 'Send');
  const text = 'Only a follow-up';
  await message(p).fill(text);
  const {x, y} = await center(send);
  await p.mouse.move(x, y);
  await p.mouse.down();
  f.detail.conversation.state = state;
  if (state === 'interrupted') f.detail.conversation.updatedAt = '2026-12-20T10:00:01Z';
  f.detail.messages[0].text = 'Updated';
  await update(p);
  await expect(p.locator('#row-0')).toContainText('Updated');
  await expect(send).toBeEnabled();
  await p.mouse.up();
  await painted(p);
  if (state !== 'running') {
    assert.deepEqual(f.writes, []);
    await expect(message(p)).toHaveValue(text);
    await send.click();
  }
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'messages', state === 'paused' ? {text, pausedTurn: 1} : {text}]]);
});

for (const covered of [false, true]) test(`same-stamp settings during a read: ${covered ? 'already covered' : 'one catch-up'}`, async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, null);
  await message(p).fill('Use the right model');
  const old = structuredClone(f.detail);
  const gate = Promise.withResolvers();
  let reads = 0;
  await p.route(detailPath, async r => {
    if (++reads === 1) { await gate.promise; if (!covered) return r.fulfill({json: old}); }
    return r.fallback();
  });
  await update(p);
  await expect.poll(() => reads).toBe(1);
  Object.assign(f.detail.conversation, {model: 'sample', provider: 'fixture', title: 'Other tab'});
  // Trigger a list read only. A transition without a phase independently
  // invalidates a pending transcript and would mask the stale model.
  await update(p, 'prompt.answered');
  await expect(p.locator('.chat-index')).toContainText('Other tab');
  await expect(button(p, 'Send')).toBeDisabled();
  await message(p).press('Control+Enter');
  assert.equal(reads, 1);
  gate.resolve();
  await expect(p.locator('.chat-heading')).toContainText('Other tab');
  await expect(p.locator('.chat-composer .model-trigger')).toHaveAttribute('title', 'sample via fixture');
  await expect(button(p, 'Send')).toBeEnabled();
  assert.equal(reads, covered ? 1 : 2);
  assert.deepEqual(f.writes, []);
});

test('a model seen first in detail also fences Send during same-stamp catch-up', async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, null);
  const text = 'Use the right model';
  await message(p).fill(text);
  const first = Promise.withResolvers(), second = Promise.withResolvers();
  let reads = 0;
  await p.route(detailPath, async r => {
    await (++reads === 1 ? first : second).promise;
    return r.fallback();
  });
  await update(p);
  await expect.poll(() => reads).toBe(1);
  f.detail.conversation.title = 'Rename only';
  await update(p, 'prompt.answered');
  await expect(p.locator('.chat-index')).toContainText('Rename only');
  Object.assign(f.detail.conversation, {model: 'sample', provider: 'fixture'});
  first.resolve();
  await expect.poll(() => reads).toBe(2);
  const send = button(p, 'Send');
  await expect(send).toBeDisabled();
  await message(p).press('Control+Enter');
  second.resolve();
  await expect(p.locator('.chat-composer .model-trigger')).toHaveAttribute('title', 'sample via fixture');
  await expect(send).toBeEnabled();
  assert.equal(reads, 2);
  assert.deepEqual(f.writes, []);
  await send.click();
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'messages', {text}]]);
});

test('a second tap leaving history cannot launch the current draft', async ({browser, fab}) => {
  const p = await browser.newPage({baseURL: fab, viewport: {width: 375, height: 812}, hasTouch: true, isMobile: true});
  const f = await fixture(p, {...task, seen: task.version});
  await p.route('**/proposals/7/versions', r => r.fulfill({json: {versions: [{version: 'old', note: task.note}]}}));
  await open(p);
  const launch = button(p, 'Accept and start');
  await expect(launch).toBeEnabled();
  await button(p, 'History').click();
  const back = button(p, 'Back to current draft');
  await doubleClick(p, await center(back), async () => {
    await expect(back).toHaveCount(0);
    await expect(launch).toBeVisible();
  }, {touch: true});
  await expect(launch).toBeEnabled();
  assert.deepEqual(f.writes, []);
  await button(p, 'History').press('Enter');
  await button(p, 'Latest').press('Enter');
  await expect(button(p, 'Accept')).toBeEnabled();
  await button(p, 'Accept').press('Enter');
  await expect(p.locator('.draft-foot')).toContainText('403: Not allowed');
  assert.deepEqual(f.writes, [accept]);
  await p.close();
});

for (const reflow of ['parked move', 'ended watch']) test(`unchanged eligibility across list reflow: ${reflow}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  const proposal = (id, slot, version) => ({...task, startCandidate: false, slot, version, seen: version, note: {...task.note, id}});
  const move = (id, slot, version) => ({...proposal(id, slot, version), operation: 'move', base: {...task.note, id},
    move: {to: 'team/short', notes: [], references: []}});
  const parked = move('team/parked', 3, 'parked');
  const explore = proposal('team/explore', 4, 'v1');
  const other = move('team/export', 5, 'move1');
  const alpha = proposal('team/alpha', 6, 'alpha');
  const beta = move('team/beta', 7, 'beta');
  const watch = {id: 10, turn: 1, workstream: 'team/watch', reason: 'Report back'};
  const editing = reflow === 'parked move';
  const eligible = editing ? [other, explore] : [alpha, explore, beta];
  const intended = editing ? explore : alpha;
  f.detail.proposals = editing ? [parked, ...eligible] : eligible;
  f.detail.watches = editing ? [] : [watch];
  await update(p);
  await button(p, 'Review · 3 pending').click();
  if (editing) {
    await p.locator('.review-open').filter({hasText: 'team/parked'}).click();
    await button(p, 'Edit').click();
    await p.getByLabel('Note text').fill('Kept in Edit');
    await button(p, 'Drafts').click();
  }
  const select = q => p.getByLabel(`Select /${q.note.id}`, {exact: true});
  const panel = p.locator('.review-list');
  const check = async chosen => {
    const inputs = panel.locator('.review-row input');
    await expect(inputs).toHaveCount(eligible.length);
    for (const q of eligible) await expect(select(q)).toBeEnabled();
    // Compare the actual eligible and checked identities, not only counts.
    const keys = await inputs.evaluateAll(xs => xs.map(el => {
      const {path, slot, version, move} = JSON.parse(el.dataset.dangKey.slice(el.dataset.dangKey.indexOf('{')));
      return [path, slot, version, move?.to ?? '', el.checked];
    }));
    assert.deepEqual(keys, eligible.map(q => [q.note.id, q.slot, q.version, q.move?.to ?? '', q === chosen]));
    await expect(p.getByLabel('Select all eligible')).not.toBeChecked();
  };
  await check(null);
  const hold = Promise.withResolvers();
  await p.route(detailPath, async r => { await hold.promise; await r.fallback(); });
  const pending = p.waitForRequest(detailPath);
  await update(p);
  await pending;
  const box = select(intended);
  const start = await center(box);
  await heldPress(p, box, true, async () => {
    if (editing) {
      parked.move.to = 'team/' + 'destination-'.repeat(4) + 'replacement';
      parked.version = 'parked-2';
    } else { watch.ended = 'met'; }
    hold.resolve();
    if (editing) await expect(panel).toContainText(parked.move.to);
    else await expect(p.locator('.watches-row')).toHaveCount(0);
    await painted(p);
    // The gesture would land on a different move if the browser clicked
    // the new surface. Check the overlap instead of relying on the delay.
    assert(await select(editing ? other : beta).evaluate((el, {x, y}) => document.elementFromPoint(x, y) === el, start));
  });
  await check(null);
  await expect(button(p, 'Accept selected (0)')).toBeDisabled();
  assert.deepEqual([f.writes, f.seen], [[], []]);
  await box.tap();
  await check(intended);
  // Even a layout change must not discard a deliberate selection.
  f.detail.watches = [{...watch, id: 11, ended: ''}];
  await update(p);
  await expect(p.locator('.watches-row')).toHaveCount(1);
  await check(intended);
  await button(p, 'Accept selected (1)').tap();
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'proposals/accept', {version: intended.version, note: {id: intended.note.id}, rejected: []}]]);
  await p.close();
});

test('a focused proposal opener survives selection revalidation on a newer list', async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  f.detail.proposals = [{...task, slot: 2, version: 'other', note: {...task.note, id: 'team/other', text: 'Other task'}}, task];
  await update(p);
  await button(p, 'Review · 2 pending').click();
  const opener = p.locator('.review-open').filter({hasText: '/team/export'});
  const selection = p.getByLabel('Select /team/export');
  await expect(selection).toBeEnabled();
  await opener.focus();
  const original = await opener.elementHandle();
  const hold = Promise.withResolvers();
  await p.route(detailPath, async r => { await hold.promise; await r.fallback(); });
  f.detail.conversation.updatedAt = '2026-12-20T10:00:02Z';
  f.detail.messages.push({role: 'ASSISTANT', text: 'Next checkpoint'});
  await update(p, 'prompt.answered');
  await expect(selection).toBeDisabled();
  assert(await original.evaluate(el => el === document.activeElement));
  hold.resolve();
  await expect(p.locator('#row-1')).toContainText('Next checkpoint');
  await expect(selection).toBeEnabled();
  assert(await original.evaluate(el => el === document.activeElement));
  await p.keyboard.press('Enter');
  await expect(p.locator('.draft-body')).toContainText('Export orders');
  await expect.poll(() => f.seen).toEqual([{slot: task.slot, version: task.version}]);
  assert.deepEqual(f.writes, []);
});

test('a scrolled selection stays focused through unrelated streaming, not a reflow', async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  f.detail.proposals = Array.from({length: 36}, (_, slot) => ({...task, slot, startCandidate: false,
    version: `draft-${slot}`, note: {...task.note, id: `team/item-${slot}`}}));
  await update(p);
  await button(p, 'Review · 36 pending').click();
  const box = p.getByLabel('Select /team/item-30', {exact: true});
  await expect(box).toBeEnabled();
  await box.scrollIntoViewIfNeeded();
  await box.click();
  await expect(box).toBeFocused();
  const scroll = () => p.locator('.review-list .draft-scroll').evaluate(el => el.scrollTop);
  const y = await scroll();
  assert(y > 0);
  f.detail.messages[0].text = 'New checkpoint';
  await update(p);
  await expect(p.locator('#row-0')).toContainText('New checkpoint');
  await expect(box).toBeFocused();
  assert.equal(await scroll(), y);
  await p.keyboard.down('Space');
  f.detail.watches = [{id: 1, turn: 1, workstream: 'team/watch', reason: 'Waiting'}];
  await update(p);
  await expect(p.locator('.watches-row')).toHaveCount(1);
  await p.keyboard.up('Space');
  await expect(p.locator('.review-list input:focus')).toHaveCount(0);
  await expect(box).toBeChecked();
  await button(p, 'Accept selected (1)').press('Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[base + 'proposals/accept', {version: 'draft-30', note: {id: 'team/item-30'}, rejected: []}]]);
});

for (const all of [true, false]) test(`touch selection cannot transfer to a retargeted move (all=${all})`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const path = 'team/' + 'long-path-'.repeat(6) + 'source';
  const move = {to: 'team/alpha', notes: [], references: []};
  const original = {...task, startCandidate: false, operation: 'move', move, base: {...task.note, text: 'Original'}, note: {...task.note, id: path}};
  const f = await fixture(p, original, 'running');
  await button(p, 'Review · 1 pending').click();
  const checkbox = p.getByLabel(all ? 'Select all eligible' : `Select /${path}`);
  const hold = Promise.withResolvers();
  await p.route(detailPath, async r => { await hold.promise; await r.fallback(); });
  const pending = p.waitForRequest(detailPath);
  await update(p);
  await pending;
  await heldPress(p, checkbox, true, async () => {
    const to = 'team/' + 'destination-'.repeat(5) + 'beta';
    f.detail.proposals = [{...original, version: 'retargeted', move: {...move, to}}];
    hold.resolve();
    const row = p.locator('.review-row');
    await expect(row).toContainText('Move and revise to /' + to);
    await expect(row).toContainText('changed');
    assert(await row.evaluate(el => el.scrollWidth <= el.clientWidth && el.closest('.draft-scroll').scrollWidth <= el.closest('.draft-scroll').clientWidth));
  });
  await expect(checkbox).toBeEnabled();
  await expect(checkbox).not.toBeChecked();
  await expect(button(p, 'Accept selected (0)')).toBeDisabled();
  assert.deepEqual(f.writes, []);
  await checkbox.tap();
  await button(p, 'Accept selected (1)').tap();
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[accept[0], {note: {id: path}, rejected: [], operation: 'move', version: 'retargeted', revise: true}]]);
  await p.close();
});

for (const keyboard of [false, true]) test(`select all cannot transfer to a replacement move (${keyboard ? 'Space' : 'mouse'})`, async ({chat: {page: p}}) => {
  const f = await fixture(p, {...task, seen: task.version}, 'running');
  await button(p, 'Review · 1 pending').click();
  const all = p.getByLabel('Select all eligible');
  if (keyboard) {
    await all.focus();
    await p.keyboard.down('Space');
  } else {
    const {x, y} = await center(all);
    await p.mouse.move(x, y);
    await p.mouse.down();
  }
  f.detail.conversation.updatedAt = '2026-12-20T10:00:01Z';
  f.detail.proposals = [{...task, version: 'move', operation: 'move', base: {...task.note, text: 'Original'},
    move: {to: 'team/moved', notes: [], references: []}, startCandidate: false}];
  await update(p);
  const row = p.locator('.review-open');
  await expect(row).toContainText('Move and revise to /team/moved');
  await expect(row).toContainText('changed');
  if (keyboard) await p.keyboard.up('Space'); else await p.mouse.up();
  await painted(p);
  await expect(all).not.toBeChecked();
  await expect(button(p, 'Accept selected (0)')).toBeDisabled();
  assert.deepEqual(f.writes, []);
  await all.check();
  await button(p, 'Accept selected (1)').click();
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [[accept[0], {...accept[1], operation: 'move', version: 'move', revise: true}]]);
});

for (const touch of [true, false]) test(`one cancellation cannot cancel the next watch (touch=${touch})`, async ({browser, fab}) => {
  const p = await browser.newPage({baseURL: fab, ...(touch ? {viewport: {width: 375, height: 812}, hasTouch: true, isMobile: true} : {})});
  const f = await fixture(p, null);
  f.detail.watches = [10, 11].map(id => ({id, turn: 1, workstream: `team/w${id}`, reason: 'Report back'}));
  f.write = (r, path) => {
    const cancelled = Number(path.split('/').at(-2));
    f.detail.watches = f.detail.watches.filter(w => w.id !== cancelled);
    return r.fulfill({json: {cancelled}});
  };
  await update(p);
  await button(p, 'Review · 0 pending').click();
  const cancel = id => button(p, `Cancel watch on /team/w${id}`);
  await doubleClick(p, await center(cancel(10)), async () => {
    await expect(cancel(10)).toHaveCount(0);
    await expect(cancel(11)).toBeEnabled();
  }, {touch});
  assert.deepEqual(f.writes, [[base + 'watches/10/cancel', {}]]);
  await cancel(11).press('Enter');
  await expect(cancel(11)).toHaveCount(0);
  assert.deepEqual(f.writes, [10, 11].map(id => [base + `watches/${id}/cancel`, {}]));
  await p.close();
});

for (const version of ['v1', 'v2']) test(`disabled launch cannot inherit a touch when readiness arrives (${version})`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  const launch = button(p, 'Accept and start');
  if (version === 'v2') {
    f.detail.proposals = [{...task, seen: 'v1'}];
    await update(p);
    await open(p);
    await expect(launch).toBeEnabled();
  }
  const ready = Promise.withResolvers();
  await p.route('**/proposals?readiness=*', async r => {
    await ready.promise;
    await r.fulfill({json: {reasons: {[version]: ''}, targets: {}}});
  });
  const proposal = {...task, version, seen: version, note: {...task.note, text: `Review ${version}`}};
  f.detail.proposals = [proposal];
  f.write = (r, path) => {
    if (path === accept[0]) {
      const receipt = {...proposal, state: 'accepted', version: 'recorded', acceptedFrom: version, startCandidate: false};
      f.detail.proposals = [receipt];
      return r.fulfill({json: receipt});
    }
    return r.fulfill({status: 201, json: {workstream: {id: task.note.id}}});
  };
  await update(p);
  if (version === 'v1') await open(p);
  await expect(p.locator('.draft-body')).toContainText(proposal.note.text);
  await expect(button(p, 'Accept')).toBeEnabled();
  await heldPress(p, launch, true, async () => {
    ready.resolve();
    await expect(launch).toBeEnabled();
  }, {disabled: true});
  assert.deepEqual([f.seen, f.writes], [[], []]);
  await launch.tap();
  await expect(p.locator('.draft-foot')).toContainText('Started /team/export');
  assert.deepEqual(f.writes, [[accept[0], {...accept[1], version}], start]);
  await p.close();
});

test('disabled Send steer needs a fresh tap after the target becomes available', async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p, null, 'running');
  const ready = Promise.withResolvers();
  await p.route('**/proposals?readiness=*', async r => { await ready.promise; await r.fallback(); });
  f.detail.proposals = [{...steer, seen: 'v1'}];
  await update(p);
  await open(p);
  await expect(button(p, 'Dismiss')).toBeEnabled();
  const send = button(p, 'Send steer');
  await heldPress(p, send, true, async () => {
    ready.resolve();
    await expect(send).toBeEnabled();
  }, {disabled: true});
  assert.deepEqual([f.seen, f.writes], [[], []]);
  await send.tap();
  await expect(p.locator('.draft-foot')).toContainText('403: Not allowed');
  assert.deepEqual(f.writes, [[base + 'steers/send', {version: 'v1', workstream: 'team/watch'}]]);
  await p.close();
});

test('a revision under a press accepts nothing; keyboard acceptance does not launch', async ({chat: {page: p}}) => {
  const f = await fixture(p);
  await open(p);
  const launch = button(p, 'Accept and start');
  await expect(launch).toBeEnabled();
  await launch.focus();
  const box = await launch.boundingBox();
  await p.mouse.move(box.x + 8, box.y + 8);
  await p.mouse.down();
  f.detail.proposals = [{...task, slot: 2, version: 'other'}, {...task, version: 'v2', note: {...task.note, text: 'Amended'}}];
  f.ready.reasons.v2 = '';
  await update(p);
  await expect(p.locator('.draft-body')).toContainText('Amended');
  await p.mouse.up();
  await expect(launch).not.toBeFocused();
  await expect(launch).toBeEnabled();
  assert.deepEqual(f.writes, []);
  f.write = r => {
    const receipt = {...saved, acceptedFrom: 'v2'};
    f.detail.proposals = [receipt];
    return r.fulfill({json: receipt});
  };
  await button(p, 'Accept').press('Enter');
  await expect(p.locator('.draft-bar')).toContainText('accepted');
  assert.deepEqual(f.writes, [[accept[0], {...accept[1], version: 'v2'}]]);
  assert.deepEqual(f.seen[0], {slot: 7, version: 'v1'});
});

for (const lost of [true, false]) test(`accept and start: ${lost ? 'lost acceptance needs explicit start' : 'only the receipt can launch'}`, async ({chat: {page: p}}) => {
  const f = await fixture(p);
  await open(p);
  f.write = (r, path) => {
    if (path === accept[0]) {
      f.detail.proposals = [saved];
      return lost ? r.abort() : r.fulfill({json: saved});
    }
    return r.fulfill({status: 201, json: {workstream: {id: task.note.id}}});
  };
  await button(p, 'Accept and start').dblclick();
  if (lost) {
    await expect(p.locator('.draft-foot')).toContainText('No start was sent');
    assert.deepEqual(f.writes, [accept]);
    await button(p, 'Start accepted task').click();
  }
  await expect(p.locator('.draft-foot')).toContainText('Started /team/export');
  assert.deepEqual(f.writes, [accept, start]);
});

// The edit endpoint returns a proposal, not a threadProposal. Only the
// subsequent detail assigns slots and computes whether Start is available.
function editReceipt({slot, startCandidate, ...proposal}) { return proposal; }

for (const lost of [false, true]) test(`reverting a field during Save remains a correction (lost=${lost})`, async ({chat: {page: p}}) => {
  const f = await fixture(p);
  const hold = Promise.withResolvers();
  f.write = async (r, path, body) => {
    await hold.promise;
    const next = {...task, version: `saved-${f.writes.length}`, note: body.note};
    f.detail.proposals = [next];
    if (lost && f.writes.length === 1) return r.abort();
    return r.fulfill({json: editReceipt(next)});
  };
  await open(p);
  await button(p, 'Edit').click();
  const edit = p.getByLabel('Note text');
  await edit.fill('Export all orders');
  await button(p, 'Save draft').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await edit.fill(task.note.text);
  hold.resolve();
  await expect(p.locator('.draft-foot')).toContainText(lost ? 'Not confirmed' : 'Draft saved');
  await expect(button(p, lost ? 'Save mine on top' : 'Save draft')).toBeEnabled();
  await expect(edit).toBeFocused();
  await expect(edit).toHaveValue(task.note.text);
  assert.equal(f.writes.length, 1);
  if (!lost) {
    await expect(p.locator('.draft-body')).not.toContainText('Changed while you edited');
    // A further remote change must survive the correction too.
    f.detail.proposals = [{...task, version: 'later', note: {...task.note, text: 'Export all orders', labels: ['remote']}}];
    await update(p);
    await expect(p.locator('.draft-body')).toContainText('Changed while you edited');
  }
  await button(p, 'Save mine on top').click();
  await expect(edit).toHaveCount(0);
  assert.deepEqual(f.writes.map(([path, b]) => [path, b.version, b.note.text, b.note.labels]), [
    [base + 'proposals/edit', 'v1', 'Export all orders', task.note.labels],
    [base + 'proposals/edit', lost ? 'saved-1' : 'later', task.note.text, lost ? task.note.labels : ['remote']],
  ]);
});

for (const touch of [false, true]) test(`a held Remove cannot delete a replacement label during Save (touch=${touch})`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  await noPoll(p);
  const f = await fixture(p);
  const hold = Promise.withResolvers();
  f.write = async (r, path, body) => {
    await hold.promise;
    const next = {...task, version: `saved-${f.writes.length}`, note: body.note};
    f.detail.proposals = [next];
    return r.fulfill({json: editReceipt(next)});
  };
  await open(p);
  await button(p, 'Edit').click();
  const edit = p.getByLabel('Note text');
  const label = p.getByLabel('Labels 1');
  const labels = ['repo:changed/new'];
  await edit.fill('First change');
  f.detail.proposals = [{...task, version: 'v2', note: {...task.note, labels}}];
  await update(p);
  await button(p, 'Save mine on top').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await edit.fill('Second change');
  await expect(label).toHaveValue(task.note.labels[0]);
  await heldPress(p, button(p, 'Remove'), touch, async () => {
    hold.resolve();
    await expect(label).toHaveValue(labels[0]);
  });
  await expect(label).toHaveValue(labels[0]);
  await button(p, 'Save draft').click();
  await expect(edit).toHaveCount(0);
  assert.deepEqual(f.writes.map(([, b]) => [b.version, b.note.text, b.note.labels]), [
    ['v2', 'First change', labels], ['saved-1', 'Second change', labels],
  ]);
  await button(p, 'Edit').click();
  await button(p, 'Remove').click();
  await expect(label).toHaveCount(0);
  await p.close();
});

test('edit survives streaming, a conflicting revision and a round trip', async ({chat: {page: p}}) => {
  const f = await fixture(p, task, 'running');
  await open(p);
  await button(p, 'Edit').click();
  const edit = p.getByLabel('Note text');
  await edit.fill('My edit');
  await edit.press('ArrowLeft');
  await p.waitForFunction(() => !!window.frame);
  await p.evaluate(() => { for (let i = 0; i < 36; i++) window.frame('Writing ' + i); });
  await expect(p.locator('.chat-preview')).toContainText('Writing 35');
  f.detail.proposals = [{...task, version: 'new', note: {...task.note, text: 'Theirs', labels: ['new label']}}];
  await update(p);
  await expect(p.locator('.draft-body')).toContainText('Theirs');
  await expect(edit).toBeFocused();
  assert.equal(await edit.evaluate(el => el.selectionStart), 6);
  f.write = r => r.fulfill({status: 409, json: {error: 'Stale'}});
  await button(p, 'Save mine on top').click();
  await expect(p.locator('.draft-foot')).toContainText('409: Stale');
  await p.getByRole('link', {name: 'Beta', exact: true}).click();
  await expect(p.locator('.chat-title')).toContainText('Beta');
  await p.goBack();
  await open(p);
  await expect(edit).toHaveValue('My edit');
  assert.deepEqual(f.writes, [[base + 'proposals/edit', {version: 'new', rejected: [], note: {...task.note,
    text: 'My edit', labels: ['new label'], images: [], evidence: [], context: [], blockedBy: [],
    options: [], recommended: '', design: false, blocking: false}}]]);
});

test('completion cannot convert a steer into reopening; a lost send is not repeated', async ({chat: {page: p}}) => {
  const f = await fixture(p, steer);
  await open(p);
  await expect(button(p, 'Send steer')).toBeEnabled();
  f.ready.targets.v1.phase = 'done';
  await update(p);
  await expect(button(p, 'Review update')).toBeVisible();
  await expect(button(p, 'Reopen and steer')).toHaveCount(0);
  await button(p, 'Review update').click();
  f.write = r => {
    f.detail.proposals = [{...steer, version: 'sent', state: 'sent', acceptedFrom: 'v1'}];
    return r.abort();
  };
  await button(p, 'Reopen and steer').click();
  await expect(p.locator('.draft-foot')).toContainText('not a read receipt');
  assert.deepEqual(f.writes, [[base + 'steers/send', {version: 'v1', workstream: 'team/watch', reopen: true}]]);
});

test('a delayed reveal and a compacted wake preserve the open slot, focus and original turn', async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, {...task, seen: 'v1'});
  const reveal = Promise.withResolvers(), wake = Promise.withResolvers();
  const reads = [];
  await p.route(detailPath, async r => {
    reads.push(new URL(r.request().url()).searchParams);
    if (reads.length === 1) await reveal.promise;
    if (reads.length === 2) await wake.promise;
    return r.fallback();
  });
  await p.locator('#turn-1').click();
  await expect.poll(() => reads.length).toBe(1);
  await open(p);
  await button(p, 'Edit').click();
  const field = p.getByLabel('Note text');
  await field.fill('My own text');
  f.detail.messages[0].text = 'Revealed';
  reveal.resolve();
  await expect(p.locator('#row-0')).toContainText('Revealed');
  await expect(field).toBeFocused();
  await p.evaluate(() => {
    for (const value of [true, false]) {
      Object.defineProperty(document, 'hidden', {configurable: true, value});
      document.dispatchEvent(new Event('visibilitychange'));
    }
  });
  await expect.poll(() => reads.length).toBe(2);
  assert.equal(reads[1].get('slots'), '7');
  await expect(button(p, 'Save draft')).toBeDisabled();
  await p.keyboard.type(' continues');
  f.detail.omitted = {messages: 1, turns: 1, committed: 1};
  f.detail.messages = [{role: 'USER', text: 'Latest', turnState: 'complete'}];
  f.detail.proposals = [
    {...task, slot: 2, version: 'other', turns: [2], note: {...task.note, id: 'team/other'}},
    {...task, earlier: true, version: 'v2', note: {...task.note, text: 'New proposal text'}},
  ];
  wake.resolve();
  await expect(p.locator('.chat-heading')).toContainText('Turn 2');
  await expect(field).toBeFocused();
  await expect(field).toHaveValue('My own text continues');
  await expect(p.locator('.draft-body')).toContainText('New proposal text');
  const card = p.locator('.chat-document').filter({hasText: 'New proposal text'});
  await expect(card.getByRole('link', {name: 'Review proposal in Elm'})).toHaveAttribute('href', '/conversations/A%2F1?turn=1');
  await button(p, 'Close').click();
  await button(card, 'Review proposal').click();
  await expect(field).toHaveValue('My own text continues');
  await button(p, 'Save mine on top').click();
  await expect(p.locator('.draft-foot')).toContainText('403: Not allowed');
  assert.deepEqual(f.writes.map(([path, b]) => [path, b.version, b.note.id, b.note.text]),
    [[base + 'proposals/edit', 'v2', 'team/export', 'My own text continues']]);
  assert.deepEqual(f.seen, []);
});

test('a recorded question changes elsewhere without authorizing another action', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  const q = {kind: 'QUESTION', id: 'team/q', text: 'Which route?', status: 'OPEN', rev: 1, createdAt: at};
  f.detail.proposals = [{...saved, note: q}];
  f.history = {note: q};
  await update(p);
  await expect(p.locator('.chat-document')).toContainText('OPEN · r1');
  await expect(button(p, 'Save answer')).toHaveCount(0);
  f.history = {note: {...q, kind: 'DECISION', text: 'North', answeredQuestion: q.text, rev: 2}, history: [q]};
  await update(p, 'note.answered');
  await expect(p.locator('.chat-document')).toContainText('Answered · r2');
  await expect(p.locator('.chat-document')).toContainText('North');
  f.history = {note: {...q, createdAt: 'later'}};
  await update(p);
  await expect(p.locator('.chat-document')).toContainText('Original question no longer available');
  assert.deepEqual(f.writes, []);
});

for (const multiline of [true, false]) test(`an ordinary prompt survives wake and failed detail (multiline=${multiline})`, async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fixture(p, null, 'waiting');
  const prompt = {ws: 'chief@A/1-1', id: 'q', type: 'string', string: {multiline}};
  f.prompts = [prompt];
  await update(p, 'prompt.requested');
  const field = p.getByRole('textbox', {name: 'answer', exact: true});
  const send = button(p.locator('.chief-prompts'), 'Send');
  await field.fill('My guidance');
  const gate = Promise.withResolvers();
  let fail = false;
  await p.route(detailPath, async r => {
    await gate.promise;
    return fail ? r.fulfill({status: 503}) : r.fallback();
  });
  await shown(p);
  await expect(send).toBeDisabled();
  await expect(send).toBeVisible();
  await expect(field).toBeFocused();
  await p.keyboard.type(' continues');
  if (!multiline) await p.keyboard.press('Enter');
  gate.resolve();
  await expect(send).toBeEnabled();
  await expect(field).toBeFocused();
  await expect(field).toHaveValue('My guidance continues');
  fail = true;
  f.detail.conversation.updatedAt = '2026-12-20T10:00:02Z';
  await update(p, 'transition');
  await expect(p.locator('.chat-heading')).toContainText('Read failed');
  await expect(field).toBeFocused();
  if (!multiline) await p.keyboard.press('Enter');
  fail = false;
  await shown(p);
  await expect(send).toBeEnabled();
  await expect(field).toHaveValue('My guidance continues');
  await expect(field).toBeFocused();
  assert.deepEqual(f.writes, []);
  if (multiline) {
    await send.click();
    await expect.poll(() => f.writes.length).toBe(1);
    assert.deepEqual(f.writes, [['/v1/prompts/chief%40A%2F1-1/q', {string: 'My guidance continues'}]]);
  } else {
    f.prompts = [{...prompt, id: 'new'}];
    await update(p, 'prompt.requested');
    await button(p, 'Request 1').click();
    await expect(field).toHaveValue('');
    assert.deepEqual(f.writes, []);
  }
});

test('a disappearing chief prompt cannot transfer approval or private input', async ({chat: {page: p}}) => {
  const f = await fixture(p, null, 'waiting');
  const prompt = {ws: 'chief@A/1-1', id: 'first', type: 'approval', approval: {danger: true, decisions: ['deny', 'once', 'session', 'forever']}};
  await message(p).fill('Chat only');
  f.prompts = [prompt];
  await update(p, 'prompt.requested');
  await expect(button(p, 'Allow once')).toBeVisible();
  await expect(button(p, 'Always allow')).toHaveCount(0);
  await expect(button(p, 'Allow for session')).toHaveCount(0);
  f.prompts = [{ws: prompt.ws, id: 'second', type: 'secret', secret: {}}];
  await update(p, 'prompt.answered');
  await button(p, 'Request 1').click();
  const field = p.getByLabel('secret');
  await field.fill('synthetic-input');
  await field.press('Enter');
  await expect(p.locator('.chief-prompts')).toContainText('Answer refused');
  await expect(message(p)).toHaveValue('Chat only');
  assert.deepEqual(f.writes, [['/v1/prompts/chief%40A%2F1-1/second', {onlySyntheticInput: true}]]);
  assert.equal(await p.evaluate(() => [document.body.innerHTML, location.href, JSON.stringify(history.state),
    JSON.stringify(localStorage), JSON.stringify(sessionStorage)].some(s => s.includes('synthetic-input'))), false);
});

test('a chief approval in flight cannot be offered again on return', async ({chat: {page: p}}) => {
  const f = await fixture(p, null, 'waiting');
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; await r.fulfill({status: 200}); };
  f.prompts = [{ws: 'chief@A/1-1', id: '1', type: 'approval', requester: {module: 'sample'},
    approval: {danger: false, decisions: ['once', 'session', 'forever']}}];
  await update(p, 'prompt.requested');
  await expect(button(p, 'Allow for session')).toBeVisible();
  await expect(button(p, 'Always allow')).toHaveCount(0);
  await button(p, 'Allow once').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await p.getByRole('link', {name: 'Beta', exact: true}).click();
  await expect(p.locator('.chat-title')).toContainText('Beta');
  await p.goBack();
  await expect(button(p, 'Allow once')).toBeDisabled();
  hold.resolve();
  await expect(p.locator('.chief-prompts')).toContainText('Check this request in Elm');
  await expect(button(p, 'Allow once')).toHaveCount(0);
  f.prompts = [];
  await update(p, 'prompt.answered');
  await expect(p.locator('[data-prompt]')).toHaveCount(0);
  assert.deepEqual(f.writes, [['/v1/prompts/chief%40A%2F1-1/1', {approval: 'once'}]]);
});

const grant = {ws: 'chief@A/1-1', id: '1', createdAt: at, seenAt: at, type: 'approval',
  approval: {danger: true, decisions: ['once', 'deny', 'forever', 'session']}};
const posted = ['/v1/prompts/chief%40A%2F1-1/1', {approval: 'once'}];
// The resolved record has lost the live approval and its options.
const receipt = {prompt: {ws: grant.ws, id: grant.id, createdAt: at, seenAt: at, type: grant.type,
  resolvedAt: at, answeredBy: 'you', resolution: 'answered', message: 'Private chief prompt'}};
const decision = (p, d = 'once') => p.locator(`[data-prompt="1"] [data-decision=${d}]`);
async function waiting(p, prompt = grant) {
  await noPoll(p);
  const f = await fixture(p, null, 'waiting');
  f.prompts = [prompt];
  await update(p, 'prompt.requested');
  await expect(p.locator('[data-prompt="1"]')).toBeVisible();
  return f;
}
async function needs(p) {
  await p.locator('.topbar a[href="?page=home"]').press('Enter');
  await p.locator('[data-need="chief@A/1-1:1"]').press('Enter');
  await expect(p.locator('.inbox-pane')).toBeVisible();
}
async function backToThread(p) {
  await p.goBack();
  await expect(p.locator('.inbox-pane')).toHaveCount(0);
  await p.goBack();
  await expect(p.locator('.chat-title')).toContainText('Alpha');
}

for (const homeFirst of [false, true]) test(`one held chief answer from ${homeFirst ? 'Home' : 'chat'} across both queues`, async ({chat: {page: p, posts}}) => {
  const f = await waiting(p);
  const held = Promise.withResolvers();
  f.write = async r => { await held.promise; await r.fulfill({json: receipt}); };
  if (homeFirst) await needs(p);
  await expect(p.locator('[data-decision]')).toHaveCount(2);
  const post = p.waitForRequest(r => r.method() === 'POST');
  if (homeFirst) await decision(p).click(); else await decision(p).press('Enter');
  assert.equal((await post).postData(), '{"approval":"once"}');
  await expect(decision(p)).toBeDisabled();
  if (homeFirst) await backToThread(p); else await needs(p);
  for (const d of ['once', 'deny']) {
    await expect(decision(p, d)).toBeDisabled();
    // Bypass native disabled to exercise update too.
    await decision(p, d).dispatchEvent('click');
  }
  const pane = p.locator(homeFirst ? '.chief-prompts' : '.inbox-pane');
  await expect(pane).toContainText('Sending…');
  held.resolve();
  await expect(pane).toContainText('Answer received.');
  // Both reads keep returning the old queue even after confirmation.
  if (homeFirst) await needs(p); else await backToThread(p);
  await expect(p.locator(homeFirst ? '.inbox-pane' : '.chief-prompts')).toContainText('Answer received.');
  await expect(p.locator('[data-decision]')).toHaveCount(0);
  assert.deepEqual(posts, [posted[0]]);
  assert.deepEqual(f.writes, [posted]);
});

for (const [status, expected] of [[400, 'refused'], [404, 'not found'], [409, 'no longer pending'],
  [502, 'not confirmed'], [200, 'not confirmed'], [0, 'not confirmed']]) {
  test(`chief receipt ${status || 'lost after commit'} cannot be bypassed via Needs`, async ({chat: {page: p}}) => {
    const f = await waiting(p);
    f.write = r => {
      if (!status) { f.prompts = []; f.needs = [grant]; return r.abort(); }
      return r.fulfill({status, json: status === 200 ? {prompt: {...receipt.prompt, id: 'other'}} : {error: 'test'}});
    };
    await decision(p).click();
    await expect(p.locator(status ? '.chief-prompts' : '.chief-notices [role=alert]')).toContainText(expected);
    await needs(p);
    const pane = p.locator('.inbox-pane');
    await expect(pane).toContainText(expected);
    assert.deepEqual(f.writes, [posted]);
    if (status === 400) {
      await decision(p, 'deny').press('Enter');
      await expect.poll(() => f.writes.length).toBeGreaterThan(1);
      assert.deepEqual(f.writes, [posted, [posted[0], {approval: 'deny'}]]);
    } else {
      await expect(pane).toContainText('Check this request in Elm');
      await expect(p.locator('[data-decision]')).toHaveCount(0);
    }
  });
}

test('held address excludes a changed projection but not a different prompt', async ({chat: {page: p}}) => {
  const f = await waiting(p);
  const held = Promise.withResolvers();
  f.write = async r => { await held.promise; await r.fulfill({json: receipt}); };
  await decision(p).click();
  await expect(decision(p)).toBeDisabled();
  const replacement = {...grant, createdAt: '2026-12-20T10:00:01Z', approval: {danger: true, decisions: ['deny']}};
  const second = {...grant, id: '2'};
  f.needs = [replacement, second];
  await needs(p);
  await expect(decision(p, 'deny')).toBeDisabled();
  f.needs.reverse();
  await shown(p);
  await expect(p.locator('.inbox-row').first()).toHaveAttribute('data-item', 'chief@A/1-1:2');
  await expect(decision(p, 'deny')).toBeDisabled();
  await p.locator('.inbox-row').first().click();
  await p.locator('[data-prompt="2"] [data-decision=deny]').press('Enter');
  await expect.poll(() => f.writes.length).toBeGreaterThan(1);
  await p.locator('[data-item="chief@A/1-1:1"]').click();
  await expect(decision(p, 'deny')).toBeDisabled();
  held.resolve();
  await expect(decision(p, 'deny')).toBeEnabled();
  await expect(decision(p)).toHaveCount(0);
  await expect(p.locator('.inbox-pane')).not.toContainText('Answer received.');
  await decision(p, 'deny').click();
  await expect.poll(() => f.writes.length).toBeGreaterThan(2);
  assert.deepEqual(f.writes, [posted, ['/v1/prompts/chief%40A%2F1-1/2', {approval: 'deny'}], [posted[0], {approval: 'deny'}]]);
});

for (const home of [true, false]) test(`a held touch cannot retry a refused chief answer in ${home ? 'Needs' : 'chat'}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  const f = await waiting(p);
  const held = Promise.withResolvers();
  f.write = async r => { await held.promise; await r.fulfill({status: 400, json: {error: 'Refused'}}); };
  if (!home) await needs(p);
  await decision(p).press('Enter');
  await expect(decision(p)).toBeDisabled();
  if (home) await needs(p); else await backToThread(p);
  const deny = decision(p, 'deny');
  await deny.scrollIntoViewIfNeeded();
  await heldPress(p, deny, true, async () => {
    held.resolve();
    await expect(deny).toBeEnabled();
  }, {disabled: true});
  assert.deepEqual(f.writes, [posted]);
  await deny.tap();
  await expect.poll(() => f.writes.length).toBeGreaterThan(1);
  assert.deepEqual(f.writes, [posted, [posted[0], {approval: 'deny'}]]);
});

const identity = {ws: grant.ws, id: grant.id, createdAt: at, seenAt: at};
const multiline = {...identity, type: 'string', string: {multiline: true}};
const choices = {...identity, type: 'choice', choice: {choices: [{id: 'a'}], allowOther: true, allowNotes: true}};

for (const [where, disabled, prompt, name, answer] of [
  ['Needs', true, grant, 'Allow once', {approval: 'once'}],
  ['Needs', false, grant, 'Allow once', {approval: 'once'}],
  ['chat', false, grant, 'Allow once', {approval: 'once'}],
  ['chat', true, grant, 'Allow once', {approval: 'once'}],
  ['Needs', true, {...identity, type: 'boolean', boolean: {default: false}}, 'Yes', {boolean: true}],
  ['Needs', true, choices, 'a', {choice: {id: 'a'}}],
  ['chat', true, choices, 'a', {choice: {id: 'a'}}],
  ['Needs', true, choices, 'Answer', {choice: {other: 'Another'}}],
  ['Needs', true, multiline, 'Send', {string: ''}],
  ['Needs', true, {...identity, type: 'secret', secret: {}}, 'Send', {onlySyntheticInput: true}],
]) {
  test(`chief revalidation retires a held ${disabled ? 'disabled' : 'active'} ${prompt.type} ${name} in ${where}`, async ({browser, fab}) => {
    const p = await phone(browser, fab);
    const f = await waiting(p, prompt);
    if (where === 'Needs') await needs(p);
    if (name === 'Answer') await p.getByLabel('other answer').fill('Another');
    const allow = button(p.locator('[data-prompt]'), name);
    await allow.scrollIntoViewIfNeeded();
    const hold = Promise.withResolvers();
    await p.route(where === 'Needs' ? '**/v1/needs' : detailPath, async r => { await hold.promise; await r.fallback(); });
    const pause = async () => {
      await shown(p);
      if (prompt.type === 'secret') await expect(p.getByLabel('secret')).toBeDisabled();
      await expect(allow).toBeDisabled();
      await expect(allow).toBeVisible();
      if (where === 'chat' && prompt === choices) {
        await expect(allow).toHaveCSS('cursor', 'default');
        await expect(allow).toHaveCSS('opacity', '0.45');
      }
    };
    if (disabled) await pause();
    await heldPress(p, allow, true, async () => {
      if (!disabled) await pause();
      hold.resolve();
      if (prompt.type === 'secret') await p.getByLabel('secret').fill('synthetic-input');
      await expect(allow).toBeVisible();
      await expect(allow).toBeEnabled();
    }, {disabled});
    assert.deepEqual(f.writes, []);
    await allow.tap();
    await expect(p.locator(where === 'Needs' ? '.inbox-pane' : '.chief-prompts')).toContainText('Answer refused');
    assert.deepEqual(f.writes, [[posted[0], answer]]);
  });
}

test('a pending chief answer does not freeze a normal session or own its receipt', async ({chat: {page: p}}) => {
  const f = await waiting(p);
  const held = Promise.withResolvers();
  f.write = async (r, path) => {
    if (path === posted[0]) { await held.promise; return r.fulfill({json: receipt}); }
    return r.fulfill({status: 400, json: {error: 'Normal session refused'}});
  };
  f.needs = [grant, {...grant, ws: 'other/ws'}];
  await decision(p).click();
  await expect(decision(p)).toBeDisabled();
  await needs(p);
  await p.locator('[data-item="other/ws:1"]').click();
  await decision(p, 'deny').press('Enter');
  const pane = p.locator('.inbox-pane');
  await expect(pane).toContainText('Normal session refused');
  held.resolve();
  await p.locator('[data-item="chief@A/1-1:1"]').click();
  await expect(pane).toContainText('Answer received.');
  assert.deepEqual(f.writes, [posted, ['/v1/prompts/other%2Fws/1', {approval: 'deny'}]]);
});

for (const prompt of [multiline, choices]) test(`Home accepts chief ${prompt.type} edits during an unrelated write`, async ({chat: {page: p}}) => {
  const f = await waiting(p, prompt);
  const hold = Promise.withResolvers();
  f.needs = [prompt, {...grant, ws: 'other/ws'}];
  f.write = async r => { await hold.promise; await r.fulfill({status: 400, json: {error: 'Refused'}}); };
  await needs(p);
  await p.locator('[data-item="other/ws:1"]').click();
  await decision(p).click();
  await expect(decision(p)).toBeDisabled();
  await p.locator('[data-item="chief@A/1-1:1"]').click();
  const card = p.locator('[data-prompt]');
  const field = prompt === choices ? card.getByLabel('other answer') : card.locator('textarea');
  const submit = button(card, prompt === choices ? 'Answer' : 'Send');
  if (prompt === choices) await card.getByLabel('notes').fill('context');
  await field.fill('Go ahead');
  await field.evaluate(el => el.setSelectionRange(1, 3, 'backward'));
  await expect(submit).toBeDisabled();
  const ime = await p.context().newCDPSession(p);
  await ime.send('Input.imeSetComposition', {text: 'かな', selectionStart: 2, selectionEnd: 2});
  f.needs.push({...grant, id: 'marker'});
  await shown(p);
  await expect(p.locator('[data-item="chief@A/1-1:marker"]')).toBeVisible();
  await expect(submit).toBeDisabled();
  await submit.dispatchEvent('click');
  hold.resolve();
  await expect(submit).toBeEnabled();
  await expect(field).toBeFocused();
  await expect(field).toHaveValue('Gかなahead');
  await field.dispatchEvent('keydown', {key: 'Enter', isComposing: true});
  await ime.send('Input.insertText', {text: 'o '});
  await ime.detach();
  await expect(field).toHaveValue('Go ahead');
  assert.deepEqual(await field.evaluate(el => [el.selectionStart, el.selectionEnd]), [3, 3]);
  assert.equal(f.writes.length, 1);
  await submit.press('Enter');
  await expect(card.locator('..')).toContainText('Answer refused');
  assert.deepEqual(f.writes, [['/v1/prompts/other%2Fws/1', {approval: 'once'}], [posted[0],
    prompt === choices ? {choice: {other: 'Go ahead', notes: 'context'}} : {string: 'Go ahead'}]]);
});

// The same pager sits above a growing composer and a collapsing request.
// Let the browser deliver the tap; it should still select the second card.
for (const lost of [true, false]) test(`tap Request 2 through ${lost ? 'a lost follow-up' : 'an answer receipt'}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  const height = lost ? 932 : 852;
  await p.setViewportSize({width: 393, height});
  const f = await waiting(p, {...choices, choice: {...choices.choice, choices: [
    {id: 'wait', label: 'Wait'}, {id: 'go', label: 'Proceed'}, {id: 'cancel', label: 'Cancel'},
  ]}});
  f.prompts.push({...multiline, id: '2'});
  f.detail.messages.push({role: 'ASSISTANT', text: `[${'Read conversation B '.repeat(100)}](/conversations/B)`});
  await update(p);
  await expect(p.locator('.chat-history a[href$="thread=B"]')).toBeVisible();
  await expect(button(p, 'Request 2')).toBeEnabled();
  const second = p.locator('[data-prompt="2"]');
  await button(p, 'Request 2').tap();
  await second.locator('textarea').fill('Only this reply');
  await button(p, 'Request 1').tap();
  const pane = p.locator('.chief-prompts');
  await pane.evaluate(el => { el.scrollTop = el.scrollHeight; });

  const hold = Promise.withResolvers(), queue = Promise.withResolvers();
  const first = lost ? [base + 'messages', {text: 'Follow up'}] : [posted[0], {choice: {id: 'wait'}}];
  f.write = async r => {
    await hold.promise;
    return lost ? r.abort() : r.fulfill({json: {prompt: {...receipt.prompt, type: 'choice'}}});
  };
  if (lost) {
    await message(p).fill('Follow up');
    await button(p.locator('.chat-composer'), 'Send').tap();
  } else {
    await button(p, 'Wait').tap();
    await p.route('**/conversations/A%2F1/prompts', async r => { await queue.promise; await r.fallback(); });
  }
  await expect.poll(() => f.writes).toEqual([first]);
  await heldPress(p, button(p, 'Request 2'), true, async () => {
    hold.resolve();
    if (lost) await expect(p.getByText(/Outcome unknown/)).toBeVisible();
    else await expect(pane).toContainText('Answer received.');
  });
  assert.deepEqual(f.writes, [first]);
  assert.equal(new URL(p.url()).searchParams.get('thread'), 'A/1');
  await expect(second.locator('textarea')).toHaveValue('Only this reply');
  queue.resolve();
  f.write = r => r.fulfill({json: {prompt: {...receipt.prompt, id: '2', type: 'string'}}});
  await button(second, 'Send').tap();
  await expect(pane).toContainText('Answer received.');
  assert.deepEqual(f.writes, [first, ['/v1/prompts/chief%40A%2F1-1/2', {string: 'Only this reply'}]]);
  await p.close();
});

for (const [removeFirst, editor, width] of [
  [true], [false], [true, 'other answer', 393], [false, 'other answer', 430],
  [true, 'notes', 430], [false, 'notes', 393],
]) test(`a departed warning during a tap on ${editor ?? 'Wait'}, removal first=${removeFirst}`, async ({browser, fab}) => {
  const p = await phone(browser, fab);
  if (editor) await p.setViewportSize({width, height: 932});
  const f = await waiting(p);
  const second = {...identity, id: '2', type: 'choice', choice: {
    allowOther: editor === 'other answer' || (editor === 'notes' && !removeFirst),
    allowNotes: editor === 'notes',
    choices: [{id: 'go', label: 'Proceed'}, {id: 'wait', label: 'Wait'}],
  }};
  f.prompts.push(second);
  await update(p, 'prompt.requested');
  // The two-row layout replaces Request 1's decision buttons.
  await expect(button(p, 'Request 2')).toBeEnabled();
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; await r.fulfill({status: 502, json: {error: 'Lost'}}); };
  await decision(p).press('Enter');
  await expect(decision(p)).toBeDisabled();
  await button(p, 'Request 2').press('Enter');
  const remove = async () => {
    f.prompts = [second];
    await update(p, 'prompt.answered');
    await expect(button(p, 'Request 2')).toHaveCount(0);
  };
  const fail = async () => {
    const read = p.waitForRequest('**/conversations/A%2F1/prompts');
    hold.resolve();
    await read;
  };
  await (removeFirst ? remove() : fail());
  const wait = button(p, 'Wait');
  const target = editor ? p.getByLabel(editor, {exact: true}) : wait;
  if (editor) {
    await target.fill('Something different');
    await target.blur();
  }
  const before = await center(target);
  const stillUnderFinger = () => target.evaluate((el, {x, y}) => document.elementFromPoint(x, y) === el, before);
  await heldPress(p, target, true, async () => {
    await (removeFirst ? fail() : remove());
    await expect(p.locator('.chief-notices [role=alert]')).toContainText('Answer not confirmed');
  });
  assert.deepEqual(f.writes, [posted]);
  if (editor) {
    await expect(target).toBeFocused();
    await expect(target).toHaveValue('Something different');
    assert(await stillUnderFinger());
  }
  // The reverse shift matters too: a stale queue can show 1 again.
  await heldPress(p, target, true, async () => {
    f.prompts = [grant, second];
    await update(p, 'prompt.requested');
    await expect(button(p, 'Request 2')).toBeDisabled();
    await expect(p.locator('.chief-notices [role=alert]')).toHaveCount(0);
  });
  assert.deepEqual(f.writes, [posted]);
  if (editor) {
    await expect(target).toBeFocused();
    await expect(target).toHaveValue('Something different');
    assert(await stillUnderFinger());
    return;
  }
  await wait.tap();
  await expect.poll(() => f.writes.length).toBeGreaterThan(1);
  assert.deepEqual(f.writes, [posted, ['/v1/prompts/chief%40A%2F1-1/2', {choice: {id: 'wait'}}]]);
});

for (const removeFirst of [true, false]) test(`departed chief answer remains checkable, removal first=${removeFirst}`, async ({chat: {page: p}}) => {
  const f = await waiting(p);
  const second = {...multiline, id: '2'};
  f.prompts.push(second);
  await update(p, 'prompt.requested');
  // The two-row layout replaces Request 1's decision buttons.
  await expect(button(p, 'Request 2')).toBeEnabled();
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; return removeFirst ? r.fulfill({status: 502, json: {error: 'Lost'}}) : r.abort(); };
  await decision(p).click();
  await expect(decision(p)).toBeDisabled();
  await button(p, 'Request 2').click();
  const field = p.locator('[data-prompt="2"] textarea');
  await field.fill('Keep this');
  const remove = async () => {
    f.prompts = [second];
    await update(p, 'prompt.answered');
    await expect(button(p, 'Request 2')).toHaveCount(0);
  };
  if (removeFirst) await remove();
  const refreshed = p.waitForRequest('**/conversations/A%2F1/prompts');
  hold.resolve();
  await refreshed;
  if (!removeFirst) await remove();
  const warning = p.locator('.chief-notices [role=alert]');
  await expect(warning).toContainText('Answer not confirmed');
  await expect(warning).toContainText('Check this request in Elm');
  await expect(field).toHaveValue('Keep this');
  await expect(field).toBeFocused();
  await expect(button(p.locator('[data-prompt="2"]'), 'Send')).toBeEnabled();
  f.prompts = [];
  await update(p, 'prompt.answered');
  await expect(field).toHaveCount(0);
  await expect(warning).toBeVisible();
  await p.getByRole('link', {name: 'Beta', exact: true}).click();
  await expect(p.locator('.chat-title')).toContainText('Beta');
  await expect(warning).toHaveCount(0);
  if (removeFirst) f.detail.conversation.state = 'idle';
  await p.goBack();
  await expect(warning).toContainText('Earlier request · turn 1, attempt 1');
  await expect(warning).toContainText('Answer not confirmed');
  f.detail.messages.push({role: 'USER', turnState: 'waiting', text: 'Next turn'});
  Object.assign(f.detail.conversation, {state: 'waiting', updatedAt: '2026-12-20T10:00:02Z'});
  await p.route('**/conversations/A%2F1/prompts', r => r.fulfill({json: {turn: 2, prompts: [{...grant, ws: 'chief@A/1-2'}]}}));
  await shown(p);
  await expect(decision(p)).toBeEnabled();
  await expect(warning).toHaveCount(0);
  assert.deepEqual(f.writes, [posted]);
});

const tombstone = {...identity, type: 'string', message: 'Private chief prompt'};
for (const restoreFirst of [true, false]) test(`a chief tombstone keeps the visible receipt, restore first=${restoreFirst}`, async ({chat: {page: p}}) => {
  const f = await waiting(p);
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; await r.abort(); };
  await needs(p);
  await decision(p).press('Enter');
  await expect(decision(p)).toBeDisabled();
  const pane = p.locator('.inbox-pane');
  const warning = pane.getByText(/Answer not confirmed.*Check this request in Elm/).filter({visible: true});
  if (!restoreFirst) { hold.resolve(); await expect(warning).toBeVisible(); }
  f.needs = [{...tombstone, type: 'approval'}, {...grant, id: '2'}];
  await shown(p);
  await expect(pane).toContainText('Restoring request');
  hold.resolve();
  await expect(warning).toBeVisible();
  await expect(pane.locator('[data-decision]')).toHaveCount(0);
  await p.locator('[data-item="chief@A/1-1:2"]').press('Enter');
  await expect(warning).not.toBeVisible();
  await p.locator('[data-item="chief@A/1-1:1"]').press('Enter');
  await expect(warning).toBeVisible();
  await backToThread(p);
  await needs(p);
  await expect(pane).toContainText('Restoring request');
  await expect(warning).toBeVisible();
  await expect(pane.locator('[data-decision]')).toHaveCount(0);
  f.needs = [];
  await shown(p);
  await expect(pane).toContainText('No longer in this queue');
  await expect(warning).toBeVisible();
  await backToThread(p);
  f.needs = [{...tombstone, type: 'approval', seenAt: '2026-12-20T11:00:00Z'}];
  await needs(p);
  await expect(pane).toContainText('Restoring request');
  await expect(warning).not.toBeVisible();
  assert.deepEqual(f.writes, [posted]);
});

test('a background read failure retires private Send, not the Home field', async ({browser, fab}) => {
  const p = await phone(browser, fab);
  const f = await waiting(p, {...identity, type: 'secret', secret: {multiline: true}});
  await needs(p);
  const field = p.getByLabel('secret');
  const send = button(p.locator('private-entry'), 'Send');
  await field.fill('synthetic-input');
  await expect(send).toBeEnabled();
  let offline = true;
  await p.route('**/v1/needs', r => offline ? r.fulfill({status: 503}) : r.fallback());
  await update(p, 'prompt.requested');
  await expect(field).toBeDisabled();
  await heldPress(p, send, true, async () => {
    offline = false;
    await update(p, 'prompt.requested');
    await expect(field).toBeEditable();
    assert.equal(await field.evaluate(el => el.value.length), 15);
    await expect(send).toBeEnabled();
  }, {disabled: true});
  assert.deepEqual(f.writes, []);
  await heldPress(p, send, true, async () => {
    offline = true;
    await update(p, 'prompt.requested');
    await expect(field).toBeDisabled();
    offline = false;
    await update(p, 'prompt.requested');
    await expect(send).toBeEnabled();
  });
  assert.deepEqual(f.writes, []);
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', {persisted: true})));
  assert.equal(await field.evaluate(el => el.value.length), 0);
  await expect(send).toBeDisabled();
  assert.deepEqual(f.writes, []);
});

test('Home keeps the exact chief draft through repeated restart records', async ({chat: {page: p}}) => {
  const f = await waiting(p, multiline);
  await needs(p);
  const field = p.locator('[data-prompt="1"] textarea');
  await field.fill('Go ahead');
  for (const n of [1, 2]) {
    f.needs = [tombstone, {...grant, id: 'marker' + n}];
    await shown(p);
    await expect(p.locator(`[data-item="chief@A/1-1:marker${n}"]`)).toBeVisible();
    await expect(p.locator('.inbox-pane')).toContainText('Restoring request');
    await expect(p.locator('.inbox-pane [data-prompt]')).toHaveCount(0);
  }
  f.needs = [multiline];
  await shown(p);
  await expect(field).toHaveValue('Go ahead');
  assert.deepEqual(f.writes, []);
});

for (const change of ['offer', 'instance', 'removal', 'leave']) test(`Home restart draft does not survive ${change}`, async ({chat: {page: p}}) => {
  const f = await waiting(p, choices);
  await needs(p);
  const field = p.getByLabel('other answer');
  await field.fill('Only my original request');
  f.needs = [{...tombstone, type: 'choice'}];
  await shown(p);
  const row = p.locator('[data-item="chief@A/1-1:1"]');
  await expect(row).toContainText('Private chief prompt');
  await row.click();
  await expect(p.locator('.inbox-pane')).toContainText('Restoring request');
  await expect(p.locator('[data-prompt]')).toHaveCount(0);
  if (change === 'leave') {
    await backToThread(p);
    f.needs = [choices];
    await needs(p);
  } else {
    if (change === 'removal') {
      f.needs = [];
      await shown(p);
      await expect(row).toHaveCount(0);
    }
    const next = {...choices};
    if (change === 'instance') next.createdAt = '2026-12-20T10:00:01Z';
    if (change === 'offer') next.choice = {...choices.choice, choices: [{id: 'b'}]};
    f.needs = [change === 'removal' ? choices : next];
    await shown(p);
    await expect(row).toBeVisible();
    await expect(row).not.toContainText('Private chief prompt');
    // A second pointer click at the old row's position is deliberately guarded.
    await row.press('Enter');
  }
  await expect(field).toHaveValue('');
  assert.deepEqual(f.writes, []);
});

test('ordinary chief drafts stay with their respective visits', async ({chat: {page: p}}) => {
  const f = await waiting(p, {ws: grant.ws, id: grant.id, type: 'string', string: {multiline: true}});
  const field = p.locator('[data-prompt="1"] textarea');
  await field.fill('thread');
  await needs(p);
  await expect(field).toHaveValue('');
  await field.fill('floor');
  await backToThread(p);
  await expect(field).toHaveValue('');
  await needs(p);
  await expect(field).toHaveValue('floor');
  await field.focus();
  await field.evaluate(el => el.setSelectionRange(2, 4, 'backward'));
  let offline = true;
  await p.route('**/v1/needs', r => offline ? r.fulfill({status: 503}) : r.fallback());
  await shown(p);
  const send = button(p.locator('[data-prompt]'), 'Send');
  await expect(p.locator('.inbox-pane')).toContainText('Stale');
  await expect(send).toBeDisabled();
  await send.dispatchEvent('click');
  offline = false;
  await shown(p);
  await expect(send).toBeEnabled();
  await expect(field).toBeFocused();
  assert.deepEqual(await field.evaluate(el => [el.value, el.selectionStart, el.selectionEnd, el.selectionDirection]),
    ['floor', 2, 4, 'backward']);
  assert.deepEqual(f.writes, []);
});

test('a held chief gets just its own approval and leaves the chat draft intact', async ({chat, clock}) => {
  const {page: p, postJSON, getJSON, posts} = chat;
  const {conversation: {id}} = await postJSON('/v1/conversations', {text: 'Demo: ask approval'});
  await chat.visit(root + '&thread=' + id);
  await message(p).fill('Ship the manifest too');
  await clock.settle(id);
  const approval = p.locator('.chief-prompts [data-type=approval]');
  await expect(approval).toContainText('sample/atlas');
  await expect(message(p)).toBeFocused();
  await expect(approval.locator('[data-decision=forever]')).toHaveCount(0);
  await button(p, 'Allow once').dblclick();
  await expect.poll(async () => (await getJSON(`/v1/conversations/${id}/prompts`)).prompts.length).toBe(0);
  await expect(approval).toHaveCount(0);
  await expect(message(p)).toHaveValue('Ship the manifest too');
  assert.deepEqual(posts.map(decodeURIComponent), [`/v1/prompts/chief@${id}-1/1`]);
});

test('a held demo records the edit, then starts exactly the accepted task', async ({chat}) => {
  const {page: p, getJSON, postJSON, posts} = chat;
  const {conversation} = await postJSON('/v1/conversations', {text: 'Discuss the export'});
  const path = '/v1/conversations/' + conversation.id;
  await postJSON(path + '/pause', {});
  await postJSON(path + '/proposals', {turn: 1, note: task.note});
  await chat.visit(root + '&thread=' + conversation.id);
  await p.getByRole('button', {name: /Review · 1 pending/}).click();
  await p.locator('.review-open').click();
  await button(p, 'Edit').click();
  await p.getByLabel('Note text').fill('Export a project\n\nPreserve quotes.');
  await button(p, 'Save draft').click();
  await expect(p.locator('.draft-body')).toContainText('Preserve quotes.');
  const [draft] = (await getJSON(path)).proposals;
  assert.equal(draft.state, 'pending');
  await button(p, 'Accept and start').click();
  await expect(p.locator('.draft-foot')).toContainText('Started /team/export.');
  const [record] = (await getJSON(path)).proposals;
  assert.equal(record.acceptedFrom, draft.version);
  const {workstream: ws} = await getJSON('/v1/workstreams/team%2Fexport');
  assert.deepEqual([ws.id, ws.title, ws.repo, ws.base, ws.brief], ['team/export', 'Export a project', 'sample/atlas', 'main', 'Preserve quotes.']);
  assert.deepEqual(posts, [path + '/proposals/edit', path + '/proposals/accept', '/v1/workstreams']);
});

test('watch cancellation is not authorization, nor is a denied switch', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  f.detail.watches = [{id: 13, turn: 1, workstream: 'team/watch', reason: 'Report back'}];
  await update(p);
  await button(p, 'Review · 0 pending').click();
  await button(p, 'Cancel watch on /team/watch').click();
  await expect(p.getByText('403: Not allowed')).toBeVisible();
  await button(p, 'Close').click();
  const toggle = p.getByRole('switch', {name: 'Keep going'});
  await expect(toggle).toBeEnabled();
  await toggle.press('Space');
  await expect.poll(() => f.writes.length).toBe(2);
  await expect(toggle).toBeEnabled();
  await expect(toggle).toHaveAttribute('aria-checked', 'false');
  assert.deepEqual(f.writes, [[base + 'watches/13/cancel', {}], [base + 'keep-going', {on: true}]]);
});

for (const newer of [false, true]) test(`a confirmed grant survives detail failure unless superseded (newer=${newer})`, async ({chat: {page: p}}) => {
  await p.setViewportSize({width: 375, height: 812});
  await noPoll(p);
  const f = await fixture(p, null);
  const toggle = p.getByRole('switch', {name: 'Keep going'});
  const grant = {...f.detail.conversation, keepGoing: true, updatedAt: '2026-12-20T10:00:01Z'};
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; return r.fulfill({json: {...f.detail, conversation: grant}}); };
  let fail = true;
  await p.route(detailPath, r => fail ? r.fulfill({status: 503}) : r.fallback());
  await toggle.click();
  await expect.poll(() => f.writes.length).toBe(1);
  if (newer) {
    f.detail.conversation.updatedAt = '2026-12-20T10:00:02Z';
    await update(p, 'transition');
    await expect(p.locator('.chat-heading')).toContainText('Read failed');
  }
  const refresh = p.waitForResponse(detailPath);
  hold.resolve();
  await refresh;
  await expect(p.locator('.chat-heading')).toContainText('Read failed');
  await expect(toggle).toHaveAttribute('aria-checked', String(!newer));
  await expect(toggle).toHaveAttribute('aria-disabled', 'true');
  if (!newer) Object.assign(f.detail.conversation, grant);
  fail = false;
  await button(p, 'Retry').click();
  await expect(toggle).toHaveAttribute('aria-disabled', 'false');
  await expect(toggle).toHaveAttribute('aria-checked', String(!newer));
  assert.deepEqual(f.writes, [[base + 'keep-going', {on: true}]]);
});

test('a repeated click turning Keep going off cannot switch it back on', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  const toggle = p.getByRole('switch', {name: 'Keep going'});
  f.detail.conversation.keepGoing = true;
  await update(p);
  await expect(toggle).toHaveAttribute('aria-checked', 'true');
  f.write = (r, path, body) => {
    f.detail.conversation.keepGoing = body.on;
    return r.fulfill({json: f.detail});
  };
  await toggle.dblclick();
  await expect(toggle).toHaveAttribute('aria-checked', 'false');
  await expect(toggle).toHaveAttribute('aria-disabled', 'false');
  assert.deepEqual(f.writes, [[base + 'keep-going', {on: false}]]);
});

test('a new conversation delegates only on explicit Send, never on toggle', async ({chat: {page: p}}) => {
  await p.setViewportSize({width: 375, height: 812});
  const f = await fixture(p, null, 'idle', root);
  await expect(message(p)).toBeInViewport();
  await message(p).fill('Consider the next changes');
  await p.getByRole('switch', {name: 'Keep going'}).click();
  await expect(p.getByText(/Keep going is on/)).toBeVisible();
  assert.deepEqual(f.writes, []);
  await message(p).press('Control+Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  assert.deepEqual(f.writes, [['/v1/conversations', {text: 'Consider the next changes', keepGoing: true}]]);
});

test('a title edit and dismissal keep their thread and dismissal boundary', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  const through = {turn: 1, ended: at, started: ''};
  f.detail.conversation.sidebar = {through};
  f.write = (r, path, body) => {
    if (path.endsWith('rename')) {
      Object.assign(f.detail.conversation, body);
      return r.fulfill({json: body});
    }
    return r.fulfill({json: {key: body.key, undone: path.endsWith('undo')}});
  };
  await button(p, 'Rename').click();
  const title = p.getByRole('textbox', {name: 'Conversation title'});
  await title.fill('My name');
  f.detail.conversation.title = 'Changed';
  await update(p);
  await expect(p.locator('.chat-index')).toContainText('Changed');
  await expect(title).toBeFocused();
  await title.press('Enter');
  await expect(p.locator('.chat-title')).toContainText('My name');
  const row = p.locator('[data-thread="A/1"]');
  await row.locator('summary').click();
  await button(p, 'Dismiss updates').click();
  await expect(row.getByText('Undo')).toHaveCount(1);
  if (!(await button(p, 'Undo').isVisible())) await row.locator('summary').click();
  await button(p, 'Undo').click();
  await expect(row.getByText('Undo')).toHaveCount(0);
  const key = f.writes[1][1].key;
  assert.ok(key);
  assert.deepEqual(f.writes, [[base + 'rename', {title: 'My name'}], [base + 'updates/dismiss', {key, ...through}], [base + 'updates/undo', {key}]]);
});

test('bulk accept orders dependencies and excludes steers', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  const parent = {...task, slot: 9, version: 'parent', note: {...task.note, id: 'team/parent'}};
  f.detail.proposals = [{...task, note: {...task.note, blockedBy: [parent.note.id]}}, parent, {...steer, slot: 13, version: 'steer'}];
  await update(p);
  await button(p, 'Review · 3 pending').click();
  await p.getByLabel('Select /team/export').check();
  await expect(button(p, 'Accept selected (1)')).toBeDisabled();
  await p.getByLabel('Select all eligible').check();
  f.write = (r, path, b) => {
    const idx = f.detail.proposals.findIndex(x => x.version === b.version);
    const next = {...f.detail.proposals[idx], version: 'saved-' + b.version, state: 'accepted', acceptedFrom: b.version};
    f.detail.proposals[idx] = next;
    return r.fulfill({json: next});
  };
  await button(p, 'Accept selected (2)').click();
  await expect(button(p, 'Review · 1 pending')).toBeVisible();
  assert.deepEqual(f.writes, [[accept[0], {...accept[1], version: 'parent', note: {id: parent.note.id}}], accept]);
});

test('existing thread and new draft use a single model writer', async ({chat: {page: p}}) => {
  const f = await fixture(p, null);
  const choice = {model: 'sample', provider: 'fixture'};
  f.write = (r, path, body) => {
    Object.assign(f.detail.conversation, body);
    return r.fulfill({json: body});
  };
  for (const fresh of [false, true]) {
    if (fresh) await p.getByRole('link', {name: 'New', exact: true}).click();
    const trigger = p.locator('.chat-composer .model-trigger');
    await trigger.click();
    const field = p.getByRole('combobox', {name: 'Chief model'});
    await field.fill('sample');
    await expect(p.locator('model-options [role=option]')).toHaveCount(1);
    await field.press('Enter');
    await expect(trigger).toHaveAttribute('title', 'sample via fixture');
    if (!fresh) await expect(p.locator('.chat-counts')).toContainText('sample');
    assert.deepEqual(f.writes, [[base + 'model', choice]]);
  }
});
