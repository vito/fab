import assert from 'node:assert/strict';
import { expect, webkit } from '@playwright/test';
import { test } from '../chat.mjs';
import { dang, shown } from '../dang.mjs';
import { doubleClick } from '../fixtures.mjs';

const store = 'fab-conversation-drafts';
const at = '2026-12-20T12:00:00.123456789Z';
const root = dang + '?page=conversations';
const url = id => root + '&thread=' + id;
const key = id => '/conversations/' + id;
const box = p => p.getByRole('textbox', {name: 'Message to chief'});
const button = (p, name) => p.getByRole('button', {name, exact: true});
const stored = p => p.evaluate(k => JSON.parse(sessionStorage.getItem(k) || '{}'), store);
const thumbs = p => p.locator('.chat-composer .private-thumb');
const details = id => ({conversation: {id, title: id === 'A' ? 'Alpha' : 'Beta', state: 'idle', updatedAt: at},
  messages: [{role: 'USER', turnState: 'complete', blocks: [{kind: 'TEXT', text: 'Read ' + id}]}]});

async function switchTo(p, id) {
  await p.getByRole('link', {name: id === 'A' ? 'Alpha' : 'Beta', exact: true}).click();
  await expect(p.locator('.chat-composer [data-draft]')).toHaveAttribute('data-draft', key(id));
}

// Every write, including incidental ones, ends in this fixture. Don't retain
// request bodies containing private previews, even in an assertion failure.
async function fake(p, start = url('A'), state = 'idle') {
  const a = details('A'), b = details('B');
  a.conversation.state = state;
  const f = {writes: [], a, b, scopes: 0};
  await p.route('**/v1/**', async route => {
    const req = route.request(), path = new URL(req.url()).pathname;
    if (req.method() !== 'GET') {
      const {uploads, ...fields} = req.postDataJSON();
      const types = uploads?.map(x => x.type);
      f.writes.push({path, fields, types});
      if (path.endsWith('/model')) Object.assign(a.conversation, fields);
      if (f.write) return f.write(route);
      const json = path.endsWith('/model') ? fields : path.includes('/A/') ? a : b;
      const accepted = path === '/v1/conversations' || /\/(messages|retry)$/.test(path);
      return route.fulfill({status: accepted ? 202 : 200, json});
    }
    if (path === '/v1/conversations') return route.fulfill({json: {conversations: [a.conversation, b.conversation]}});
    if (path === '/v1/conversations/A') return route.fulfill({json: a});
    if (path === '/v1/conversations/B') return route.fulfill({json: b});
    if (path === '/v1/models') return route.fulfill({json: {models: [
      {model: 'sample', provider: 'fixture', group: 'fixture', groupName: 'Fixture', name: 'Sample', efforts: ['low', 'high']},
    ]}});
    if (path === '/v1/scopes') {
      f.scopes++;
      await f.holdScopes;
      return route.fulfill({json: {scopes: ['alpha/conver/other', 'atlas/gate/convergence', 'billing/gate/convergence', 'atlas/go.mod']
        .map(path => ({path, title: 'Check the record', kind: 'TASK'}))}});
    }
    return route.fallback();
  });
  await p.goto(start, {waitUntil: 'domcontentloaded'});
  await expect(box(p)).toBeEditable();
  return f;
}

test('independent tab drafts and immediate Elm rollback in both directions', async ({browser, fab}) => {
  const context = await browser.newContext({baseURL: fab});
  const p = await context.newPage();
  const f = await fake(p);
  const other = await context.newPage();
  const g = await fake(other);
  await box(p).fill('First tab');
  await box(other).fill('Second tab');
  await p.goto('/conversations/A', {waitUntil: 'domcontentloaded'});
  await expect(box(p)).toHaveValue('First tab');
  await box(p).fill('Edited in Elm');
  await p.goto(url('A'), {waitUntil: 'domcontentloaded'});
  await expect(box(p)).toHaveValue('Edited in Elm');
  await other.reload({waitUntil: 'domcontentloaded'});
  await expect(box(other)).toHaveValue('Second tab');
  assert.deepEqual([...f.writes, ...g.writes], []);
  await context.close();
});

test('Back restores the cached reader with the newer Elm draft and keeps ready previews', async ({chat: {page: p}}) => {
  const f = await fake(p);
  await box(p).fill('First draft');
  await attach(p, [png]);
  await expect(thumbs(p)).toHaveCount(1);
  await p.evaluate(() => addEventListener('pageshow', e => { window.restored = e.persisted; }));
  await p.goto('/conversations/A', {waitUntil: 'domcontentloaded'});
  await expect(box(p)).toHaveValue('First draft');
  await box(p).fill('Updated draft');
  await p.goBack({waitUntil: 'commit'});
  await p.waitForFunction(() => window.restored);
  await expect(box(p)).toHaveValue('Updated draft');
  await expect(thumbs(p)).toHaveCount(1);
  assert.equal(f.writes.length, 0);
});

for (const method of ['setItem', 'getItem']) {
  test(`storage ${method} denied keeps the only copy on pageshow`, async ({chat: {page: p}}) => {
    await p.addInitScript(({method, store}) => {
      const original = Storage.prototype[method];
      Storage.prototype[method] = function (name, ...args) {
        if (name === store) throw new DOMException('unavailable', method === 'getItem' ? 'SecurityError' : 'QuotaExceededError');
        return original.call(this, name, ...args);
      };
    }, {method, store});
    const f = await fake(p);
    await box(p).fill('Only in memory');
    await expect(p.getByText(/Can’t save drafts/)).toBeVisible();
    await switchTo(p, 'B');
    await shown(p);
    await switchTo(p, 'A');
    await expect(box(p)).toHaveValue('Only in memory');
    assert.equal(f.writes.length, 0);
  });
}

for (const restore of [false, true]) {
  test(`receipt ${restore ? 'after' : 'before'} pageshow cannot clear a replacement`, async ({chat: {page: p}}) => {
    const f = await fake(p);
    const hold = Promise.withResolvers();
    f.write = async route => { await hold.promise; await route.fulfill({json: f.a}); };
    await box(p).fill('Sent once');
    await box(p).evaluate(el => {
      for (const flags of [{isComposing: true}, {shiftKey: true}, {repeat: true}]) {
        el.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', ctrlKey: true, bubbles: true, cancelable: true, ...flags}));
      }
    });
    await expect(box(p)).toBeEditable();
    assert.equal((await stored(p))[key('A')].submission, '');
    await box(p).evaluate(el => {
      for (let i = 0; i < 2; i++) {
        el.dispatchEvent(new KeyboardEvent('keydown', {key: 'Enter', ctrlKey: true, bubbles: true, cancelable: true}));
      }
      el.form.requestSubmit();
    });
    await expect.poll(() => f.writes.length).toBe(1);
    const pending = (await stored(p))[key('A')];
    assert(pending.submission && pending.uncertain);
    await p.evaluate(([store, key]) => {
      const all = JSON.parse(sessionStorage.getItem(store));
      all[key] = {...all[key], submission: '', body: 'Edited after submit'};
      sessionStorage.setItem(store, JSON.stringify(all));
    }, [store, key('A')]);
    if (restore) await shown(p);
    hold.resolve();
    await expect(box(p)).toBeEditable();
    await expect(box(p)).toHaveValue('Edited after submit');
    assert.equal((await stored(p))[key('A')].body, 'Edited after submit');
    assert.deepEqual(f.writes, [{path: '/v1/conversations/A/messages', fields: {text: 'Sent once'}, types: undefined}]);
  });
}

test('a create settling while reading Usage clears only its target and never pulls the reader back', async ({chat: {page: p}}) => {
  const f = await fake(p, root);
  const hold = Promise.withResolvers();
  f.write = async route => { await hold.promise; await route.fulfill({status: 202, json: f.b}); };
  await box(p).fill('Start a conversation');
  await box(p).press('Control+Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  await p.locator('.topbar').getByRole('link', {name: 'Usage'}).click();
  await expect(p).toHaveURL(/page=usage/);
  hold.resolve();
  await expect.poll(async () => (await stored(p))['/conversations']).toBeUndefined();
  await expect(p).toHaveURL(/page=usage/);
  await p.goBack();
  await expect(box(p)).toHaveValue('');
  assert.equal(f.writes.length, 1);
});

test('missing receipt after commit never replays on reconnect or reload', async ({chat: {page: p}}) => {
  const f = await fake(p);
  f.write = route => {
    f.a.messages.push({role: 'USER', turnState: 'complete', blocks: [{kind: 'TEXT', text: 'Committed once'}]});
    return route.abort();
  };
  await box(p).fill('Committed once');
  await box(p).press('Control+Enter');
  await expect(p.getByText(/Outcome unknown/)).toBeVisible();
  await shown(p);
  await p.reload({waitUntil: 'domcontentloaded'});
  await expect(p.locator('.chat-history')).toContainText('Committed once');
  await expect(box(p)).toHaveValue('Committed once');
  await expect(p.getByText(/Outcome unknown/)).toBeVisible();
  assert.equal(f.writes.length, 1);
});

test('note suggestions stay with the field, caret and token that requested them', async ({chat: {page: p}}) => {
  const f = await fake(p);
  const hold = Promise.withResolvers();
  f.holdScopes = hold.promise;
  await box(p).fill('/conver');
  await expect.poll(() => f.scopes).toBe(1);
  await switchTo(p, 'B');
  await box(p).fill('Literal https://example.org?q=(/conver');
  const answer = p.waitForResponse('**/v1/scopes');
  hold.resolve();
  await answer;
  await expect(p.locator('#note-options')).toHaveCount(0);
  const before = 'Review 🔎 (', after = ').';
  await box(p).fill(before + 'obsolete' + after);
  await box(p).evaluate((el, n) => el.setSelectionRange(n, n), before.length);
  await box(p).pressSequentially('/conver');
  await expect(p.locator('#note-options [aria-selected=true]')).toContainText('/atlas/gate/convergence');
  await box(p).press('ArrowDown');
  await box(p).press('Enter');
  const completed = before + '/billing/gate/convergence';
  await expect(box(p)).toHaveValue(completed + after);
  await expect(box(p)).toBeFocused();
  assert.deepEqual(await box(p).evaluate(el => [el.selectionStart, el.selectionEnd]), [completed.length, completed.length]);
  await box(p).press('Control+z');
  await expect(box(p)).toHaveValue(before + '/converobsolete' + after);
  assert.equal(f.scopes, 2);
  assert.equal(f.writes.length, 0);
});

async function attach(p, types, paste = false) {
  await box(p).evaluate(async (el, {types, paste}) => {
    const data = new DataTransfer();
    const canvas = document.createElement('canvas');
    canvas.width = canvas.height = 2;
    for (const type of types) {
      const image = await new Promise(done => canvas.toBlob(done, type));
      data.items.add(new File([image], 'synthetic', {type}));
    }
    if (paste) el.dispatchEvent(new ClipboardEvent('paste', {clipboardData: data, bubbles: true, cancelable: true}));
    else {
      const input = el.form.querySelector('input[type=file]');
      input.files = data.files;
      input.dispatchEvent(new Event('change', {bubbles: true}));
    }
  }, {types, paste});
}

const png = 'image/png', jpeg = 'image/jpeg';
test('ordered private previews: remove, switch, interrupted upload, retry and offscreen receipt', async ({chat: {page: p}}) => {
  const f = await fake(p);
  await p.evaluate(() => {
    window.livePreviews = new Set();
    const {createObjectURL, revokeObjectURL} = URL;
    URL.createObjectURL = blob => {
      const url = createObjectURL(blob);
      window.livePreviews.add(url);
      return url;
    };
    URL.revokeObjectURL = url => { window.livePreviews.delete(url); revokeObjectURL(url); };
  });
  await box(p).fill('With pictures');
  await attach(p, [jpeg, png]);
  await expect(thumbs(p)).toHaveCount(2);
  await thumbs(p).first().click();
  await attach(p, [jpeg], true);
  await expect(thumbs(p)).toHaveCount(2);
  await shown(p);
  await expect(thumbs(p).first().locator('img')).toHaveAttribute('src', /^blob:/);
  assert.equal(await p.evaluate(() => window.livePreviews.size), 2);
  assert(!/blob:|data:image|uploads|synthetic/.test(JSON.stringify(await stored(p))));
  await switchTo(p, 'B');
  await expect(thumbs(p)).toHaveCount(0);
  await switchTo(p, 'A');
  await expect(thumbs(p)).toHaveCount(2);
  f.write = route => route.abort();
  await button(p, 'Send').click();
  await expect(p.getByText(/Outcome unknown/)).toBeVisible();
  await expect(thumbs(p)).toHaveCount(2);
  const hold = Promise.withResolvers();
  f.write = async route => { await hold.promise; await route.fulfill({json: f.a}); };
  // Deliberate retry, not a second pointer click on the same spot.
  await button(p, 'Send').press('Enter');
  await expect.poll(() => f.writes.length).toBe(2);
  await switchTo(p, 'B');
  await box(p).fill('My other draft');
  hold.resolve();
  await expect.poll(async () => (await stored(p))[key('A')]).toBeUndefined();
  await expect(box(p)).toHaveValue('My other draft');
  await expect(box(p)).toBeFocused();
  await switchTo(p, 'A');
  await expect(thumbs(p)).toHaveCount(0);
  assert.equal(await p.evaluate(() => window.livePreviews.size), 0);
  assert.deepEqual(f.writes, Array(2).fill({path: '/v1/conversations/A/messages', fields: {text: 'With pictures'}, types: [png, jpeg]}));
});

test('Discuss uses the Elm key and retains the explicit model rather than a highlighted result', async ({chat: {page: p}}) => {
  const f = await fake(p, root + '&kind=note&ref=atlas%2Forders');
  await expect(box(p)).toHaveValue(/note \/atlas\/orders/);
  await box(p).fill('Inspect this');
  const trigger = p.locator('.chat-composer .model-trigger');
  const filter = p.getByRole('combobox', {name: 'Chief model'});
  await trigger.click();
  await expect(filter).toBeFocused();
  await filter.fill('sample');
  await expect(p.locator('model-options [role=option]')).toHaveCount(1);
  await filter.press('Enter');
  await trigger.click();
  await p.getByLabel('Effort', {exact: true}).selectOption('high');
  const choice = {model: 'sample', provider: 'fixture', effort: 'high'};
  const record = (await stored(p))['/conversations?kind=note&ref=atlas%2Forders'];
  assert.deepEqual(record.choice, choice);
  assert.equal(record.body, 'Inspect this');
  await filter.press('Control+Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  await expect(p).toHaveURL(url('B'));
  await expect(box(p)).toHaveValue('');
  assert.equal((await stored(p))['/conversations?kind=note&ref=atlas%2Forders'], undefined);
  assert.deepEqual(f.writes, [{path: '/v1/conversations', fields: {...choice, text: record.body}, types: undefined}]);
});

test('New restores a legacy route, blocks unsupported effort, and keeps the draft on a malformed receipt', async ({chat: {page: p}}) => {
  await p.addInitScript(store => {
    sessionStorage.setItem(store, JSON.stringify({'/conversations': {body: 'Saved draft', model: 'sample', provider: 'fixture', effort: 'max', uncertain: false}}));
  }, store);
  const f = await fake(p, root);
  await expect(box(p)).toHaveValue('Saved draft');
  await expect(p.getByText(/doesn’t support the saved effort/)).toBeVisible();
  await expect(button(p, 'Send')).toBeDisabled();
  await p.locator('.chat-composer .model-trigger').click();
  await button(p, 'Reset model and effort').click();
  await expect(p.locator('model-menu')).toHaveCount(0);
  f.write = r => r.fulfill({json: {conversation: {id: 'unconfirmed'}}});
  // Reset can be directly over Send: don't ask a click-through to submit.
  await box(p).press('Control+Enter');
  await expect(p.getByText(/Outcome unknown/)).toBeVisible();
  await expect(box(p)).toHaveValue('Saved draft');
  assert.deepEqual(f.writes, [{path: '/v1/conversations', fields: {text: 'Saved draft'}, types: undefined}]);
});

test('thread model changes serialize and block sending until the last effort settles', async ({chat: {page: p}}) => {
  const f = await fake(p);
  await box(p).fill('After the choice');
  const trigger = p.locator('.chat-composer .model-trigger');
  await trigger.click();
  const filter = p.getByRole('combobox', {name: 'Chief model'});
  await filter.fill('sample');
  await expect(p.locator('model-options [role=option]')).toHaveCount(1);
  await filter.press('Enter');
  await expect(trigger).toHaveAttribute('title', 'sample via fixture');
  await expect(button(p, 'Send')).toBeEnabled();
  await trigger.click();
  const hold = Promise.withResolvers();
  f.write = async r => { await hold.promise; await r.fulfill({json: r.request().postDataJSON()}); };
  const effort = p.getByLabel('Effort', {exact: true});
  await effort.selectOption('low');
  await expect.poll(() => f.writes.length).toBe(2);
  await effort.selectOption('high');
  await filter.press('Control+Enter');
  await expect(button(p, 'Send')).toBeDisabled();
  hold.resolve();
  await expect(button(p, 'Send')).toBeEnabled();
  await expect(trigger).toHaveAttribute('title', /effort: high/);
  const route = {model: 'sample', provider: 'fixture'};
  assert.deepEqual(f.writes, [route, {...route, effort: 'low'}, {...route, effort: 'high'}]
    .map(fields => ({path: '/v1/conversations/A/model', fields, types: undefined})));
});

// Keep the periodic refresh from overtaking a read held by the test.
const noPoll = p => p.addInitScript(() => {
  const later = window.setTimeout;
  window.setTimeout = (fn, ms, ...args) => ms === 3000 ? 0 : later(fn, ms, ...args);
});

for (const origin of ['model failure', 'watch turn', 'detail failure']) {
  test(`an open picker stays closed after ${origin} while typing`, async ({chat: {page: p}}) => {
    await noPoll(p);
    const f = await fake(p);
    const trigger = p.locator('.chat-composer .model-trigger');
    await trigger.click();
    await expect(p.getByRole('combobox', {name: 'Chief model'})).toBeFocused();
    const recovery = Promise.withResolvers();
    if (origin === 'model failure') {
      await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, async r => { await recovery.promise; await r.fallback(); });
      f.write = r => r.fulfill({status: 503});
      await p.getByLabel('Effort', {exact: true}).selectOption('high');
    } else {
      if (origin === 'watch turn') {
        f.a.conversation.state = 'running';
        await p.route('**/v1/conversations/A/live', r => r.fulfill({status: 204}));
      } else {
        await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, r => r.fulfill({status: 503}), {times: 1});
      }
      await shown(p);
    }
    await expect(trigger).toBeDisabled();
    await box(p).fill('Start the task');
    f.write = null;
    if (origin === 'model failure') recovery.resolve();
    else { f.a.conversation.state = 'idle'; await shown(p); }
    await expect(trigger).toBeEnabled();
    await expect(box(p)).toBeFocused();
    await p.keyboard.press('Enter');
    await p.keyboard.type('only after I approve');
    await p.keyboard.press('Control+Enter');
    await expect(box(p)).toHaveValue('');
    assert.deepEqual(f.writes.map(w => w.path.split('/').at(-1)), origin === 'model failure' ? ['model', 'messages'] : ['messages']);
    assert.deepEqual(f.writes.at(-1), {path: '/v1/conversations/A/messages', fields: {text: 'Start the task\nonly after I approve'}, types: undefined});
  });
}

test('the incoming writer can add repeat protection but never shrink the opener', async ({chat: {page: p}}) => {
  const f = await fake(p);
  // Exercise the bundled capture listeners with controlled fractional
  // rectangles. Nothing past capture can navigate or submit a form here.
  const failures = await p.evaluate(() => {
    const root = document.createElement('div');
    root.className = 'conversation-reader';
    root.innerHTML = `<div class="conversation-reader-row"><a href="?page=conversations&thread=A">Open</a></div>
      <button type="button" data-chat-action="send"><span>Send</span></button>`;
    document.body.append(root);
    const link = root.querySelector('a'), button = root.querySelector('button');
    link.addEventListener('click', e => { e.preventDefault(); e.stopPropagation(); });
    const failed = [];
    let time = 0;
    const click = (el, x, y, at) => {
      const e = new MouseEvent('click', {clientX: x, clientY: y, bubbles: true, cancelable: true, detail: 1});
      Object.defineProperty(e, 'timeStamp', {value: at});
      return !el.dispatchEvent(e);
    };
    link.parentElement.getBoundingClientRect = () => new DOMRect(0, 0, 400, 900);
    for (const [width, height] of [[330, 22], [330, 44], [70, 240]]) {
      link.getBoundingClientRect = () => new DOMRect(10.25, 20.25, width, height);
      for (const size of [16, 32, 60]) {
        const check = (x, y, blocked) => {
          time += 1000;
          button.getBoundingClientRect = () => new DOMRect(x - size / 2, y - size / 2, size, size);
          click(link, 12, 22, time);
          if (click(button.firstElementChild, x, y, time + 200) !== blocked) failed.push({width, height, size, x, y});
        };
        for (const x of [10, 11, 10 + width / 2, 10 + width, 11 + width]) {
          for (const y of [20, 21, 20 + height / 2, 20 + height, 21 + height]) check(x, y, true);
        }
        check(350, 650, false); // only the tall row covers this distinct click
      }
    }
    link.getBoundingClientRect = () => new DOMRect(10, 20, 300, 12);
    button.getBoundingClientRect = () => new DOMRect(10, 34, 60, 32);
    click(link, 12, 22, time + 1000);
    if (!click(button, 12, 38, time + 1200)) failed.push('padding gap');
    root.remove();
    return failed;
  });
  assert.deepEqual(failures, []);
  assert.deepEqual(f.writes, []);
});

// WebKit has no CDP touch timestamps. Fix the interval seen by the click
// guard, leaving both taps, their hit testing and click counts native.
async function driftTap(p, first, second, between, {interval = 180, blocked = true} = {}) {
  await p.evaluate(interval => {
    window.taps = [];
    const start = performance.now() + 1000;
    for (const type of ['mousedown', 'click']) window.addEventListener(type, e => {
      Object.defineProperty(e, 'timeStamp', {value: start + interval * window.taps.length});
      if (type === 'click') window.taps.push(e);
    }, true);
  }, interval);
  await p.touchscreen.tap(first.x, first.y);
  await between();
  await p.touchscreen.tap(second.x, second.y);
  await p.waitForFunction(() => window.taps.length >= 2);
  const taps = await p.evaluate(() => window.taps.map(e => ({detail: e.detail, x: e.clientX, y: e.clientY, prevented: e.defaultPrevented})));
  assert.deepEqual(taps.map(({detail, x, y}) => [detail, x, y]), [[1, first.x, first.y], [1, second.x, second.y]]);
  assert.equal(taps[1].prevented, blocked);
}

for (const drift of [false, true]) test.describe(drift ? 'WebKit touch drift' : 'Chromium touch', () => {
  let webkitBrowser;
  if (drift) {
    test.beforeAll(async () => { webkitBrowser = await webkit.launch({channel: undefined}); });
    test.afterAll(async () => { await webkitBrowser?.close(); });
  }
  for (const [title, from, to] of [
    ['Can we run the integration suite today, or should we wait until next week instead?', 703, 737],
    ['Can we run the integration suite today? I would like coverage on all platforms.', 705, 738],
  ]) test(`two taps on a wrapped title cannot send the draft (${from} → ${to})`, async ({browser, fab}) => {
    const p = await (webkitBrowser ?? browser).newPage({baseURL: fab, viewport: {width: 375, height: 812}, hasTouch: true, isMobile: true});
    const f = await fake(p);
    const draft = 'Please hold off until I';
    await box(p).fill(draft);
    await p.evaluate(() => document.fonts.ready);
    f.a.conversation.title = title;
    await p.getByRole('link', {name: '← List'}).click();
    const link = p.getByRole('link', {name: title, exact: true});
    await expect(link).toBeVisible();
    const first = {x: 300, y: from}, second = {x: 300, y: to};
    const hit = (el, point) => el.evaluate((n, {x, y}) => n.contains(document.elementFromPoint(x, y)), point);
    assert(await hit(link, first));
    assert(await hit(link, second));
    await driftTap(p, first, second, async () => {
      const send = button(p, 'Send');
      await expect(send).toBeEnabled();
      assert(await hit(send, second));
      assert(!await hit(send, first));
      assert((await send.boundingBox()).height < to - from);
    });
    assert.deepEqual(f.writes, []);
    await expect(box(p)).toHaveValue(draft);
    assert.equal((await stored(p))[key('A')].body, draft);
    await p.close();
  });
  const cases = ['draft', 'paused', 'search'].map(opener => ({opener}));
  if (drift) cases.push(
    {opener: 'title edge', width: 360, height: 800, x: 289},
    {opener: 'title edge', width: 375, height: 812, x: 300, gap: true},
    {opener: 'title edge', width: 375, height: 812, x: 294, gap: true},
    {opener: 'title edge', width: 390, height: 816, x: 318, gap: true, dy: 9},
    {opener: 'paused edge'}, {opener: 'search edge'}, {opener: 'icon edge'},
    {opener: 'paused edge', width: 370, height: 814, gap: true},
    {opener: 'search edge', width: 385, height: 810, gap: true},
    {opener: 'distinct'}, {opener: 'tall row'}, {opener: 'later'},
  );
  for (const c of cases) test(`phone navigation and action boundaries ${JSON.stringify(c)}`, async ({browser, fab}) => {
    const {opener, width = 360, height = 800, gap = false} = c;
    const p = await (webkitBrowser ?? browser).newPage({baseURL: fab, viewport: {width, height}, hasTouch: true, isMobile: true});
    const state = opener.startsWith('paused') ? 'paused' : opener === 'icon edge' ? 'waiting' : 'idle';
    const f = await fake(p, url('A'), state);
    const draft = state === 'idle' ? 'Please hold off until I' : '';
    if (draft) await box(p).fill(draft);
    const action = button(p, draft ? 'Send' : state === 'paused' ? 'Resume' : 'Interrupt');
    await expect(action).toBeEnabled();
    await p.evaluate(() => document.fonts.ready);
    const dest = await action.boundingBox();
    const tall = opener === 'tall row';
    if (tall) f.a.conversation.sidebar = {need: {kind: 'answer', text: 'Review the question. '.repeat(200)}};
    if (opener === 'title edge') f.a.conversation.title = 'Can we run the integration suite today?';
    await p.getByRole('link', {name: '← List'}).click();
    const search = opener.startsWith('search');
    if (search) {
      await p.route('**/v1/conversations/search?*', r => r.fulfill({json: {hits: [
        {id: 'A', title: 'Alpha', message: 0, block: 0, kind: 'user', match: 'Read', before: '', after: ' A'},
      ], more: false}}));
      await p.getByRole('searchbox').fill('Read');
    }
    const link = search ? p.locator('.chat-results a') : p.getByRole('link', {name: f.a.conversation.title, exact: true});
    await expect(link).toBeVisible();
    const distinct = tall || opener === 'distinct';
    const blocked = !distinct && opener !== 'later';
    const edge = opener.endsWith('edge') || !blocked;
    if (tall) await expect(p.locator('[data-thread="A"]')).toContainText('Review the question.');
    // Reproduce the unscrolled title overlap. For the other controls,
    // line up the center or lower edge of the opener with the action.
    const title = opener === 'title edge';
    const x = c.x ?? Math.round(dest.x + dest.width / 2);
    const center = Math.round(dest.y + dest.height / 2);
    const y = title ? 716 : gap ? Math.round(dest.y) + 2 : center - (opener === 'icon edge' ? 5 : 0);
    const dx = drift && !edge ? 7 : 0, dy = edge ? c.dy ?? 7 : 0;
    const first = {x: opener === 'distinct' ? 60 : x - dx, y: tall ? 450 : y - dy};
    const second = {x: x + dx, y: y + dy};
    if (!title) {
      await link.evaluate((el, {y, edge}) => {
        const r = el.getBoundingClientRect();
        window.scrollBy(0, (edge ? r.bottom : r.top + r.height / 2) - y);
      }, {y: first.y + dy, edge});
    }
    const covers = (el, point) => el.evaluate((node, {x, y}) => node.contains(document.elementFromPoint(x, y)), point);
    assert(await covers(link, first), JSON.stringify({first, rect: await link.boundingBox()}));
    assert.equal(await covers(link, second), !edge, JSON.stringify({second, rect: await link.boundingBox()}));
    if ((gap || tall) && !search) assert(await covers(p.locator('[data-thread="A"]'), second));
    const opened = async () => {
      await expect(action).toBeEnabled();
      if (gap) assert(first.y < (await action.boundingBox()).y);
      assert.equal(await covers(action, first), !gap && !distinct);
      assert(await covers(action, second), JSON.stringify({second, rect: await action.boundingBox()}));
      if (opener === 'icon edge') {
        assert(!await covers(action.locator('svg'), first));
        assert(await covers(action.locator('svg'), second));
      }
    };
    if (drift) await driftTap(p, first, second, opened, {blocked, interval: opener === 'later' ? 650 : 205});
    else await doubleClick(p, first, opened, {touch: true});
    if (blocked) {
      assert.deepEqual(f.writes, []);
      await expect(box(p)).toHaveValue(draft);
      if (draft) assert.equal((await stored(p))[key('A')].body, draft);
    }
    // A deliberate keyboard activation remains available immediately.
    if (opener === 'draft') await action.press('Enter');
    if (opener === 'draft' || !blocked) {
      await expect(box(p)).toHaveValue('');
      assert.deepEqual(f.writes, [{path: '/v1/conversations/A/messages', fields: {text: draft}, types: undefined}]);
    }
    await p.close();
  });
});

for (const state of ['paused', 'waiting', 'lost']) {
  test(`a double-click on Send never activates the next action (${state})`, async ({chat: {page: p}}) => {
    const f = await fake(p, url('A'), state === 'lost' ? 'idle' : state);
    // Answer locally, without a Playwright round trip between clicks. Count
    // at dispatch, including a second POST whose answer hasn't arrived yet.
    await p.evaluate(({detail, lost}) => {
      const get = window.fetch;
      window.attempts = [];
      window.fetch = async (url, init) => {
        if (init?.method !== 'POST') return get(url, init);
        window.attempts.push(new URL(url, location.href).pathname);
        if (lost) throw new TypeError('Lost receipt');
        return Response.json(detail, {status: 202});
      };
    }, {detail: f.a, lost: state === 'lost'});
    await box(p).fill('Queue only once');
    await p.evaluate(() => document.fonts.ready);
    const rect = await button(p, 'Send').boundingBox();
    // Hold the browser's click timestamps, not the speed of the runner.
    // A changed target can make both events have clickCount 1.
    const spot = {x: rect.x + rect.width - 16, y: rect.y + rect.height / 2};
    await doubleClick(p, spot, async () => {
      if (state === 'lost') await expect(p.getByText(/Outcome unknown/)).toBeVisible();
      else await expect(box(p)).toHaveValue('');
      const next = state === 'paused' ? 'Resume' : state === 'waiting' ? 'Interrupt' : 'Send';
      assert(await button(p, next).evaluate((el, {x, y}) => el.contains(document.elementFromPoint(x, y)), spot));
    });
    const path = '/v1/conversations/A/';
    assert.deepEqual(await p.evaluate(() => window.attempts), [path + 'messages']);
    // A deliberate keyboard activation of the new action is still valid.
    if (state === 'paused') {
      await button(p, 'Resume').press('Enter');
      assert.deepEqual(await p.evaluate(() => window.attempts), [path + 'messages', path + 'resume']);
    }
  });
}

const followup = sendState => ({role: 'USER', sendState, blocks: [{kind: 'TEXT', text: 'Follow up'}]});

async function holdSend(p, f, snapshot) {
  const hold = Promise.withResolvers();
  f.write = async route => {
    await hold.promise;
    await route.fulfill({status: 202, json: snapshot});
  };
  await box(p).fill('Follow up');
  await box(p).press('Control+Enter');
  await expect.poll(() => f.writes.length).toBe(1);
  return hold.resolve;
}

for (const away of [false, true]) {
  test(`acceptance survives an unavailable A detail when the receipt arrives on ${away ? 'B' : 'A'}`, async ({chat: {page: p}}) => {
    const f = await fake(p, url('A'), 'waiting');
    const release = await holdSend(p, f, {...f.a, messages: [...f.a.messages, followup('pending')]});
    await switchTo(p, 'B');
    await box(p).fill('Draft for B');
    let fail = true;
    await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, r => fail ? r.fulfill({status: 503}) : r.fallback());
    const confirmation = p.getByText(/Message accepted/);
    if (away) {
      release();
      await expect.poll(async () => (await stored(p))[key('A')]).toBeUndefined();
      await expect(confirmation).toHaveCount(0);
      await expect(box(p)).toHaveValue('Draft for B');
    }
    await p.getByRole('link', {name: 'Alpha', exact: true}).click();
    await expect(p.getByText(/Read failed/)).toBeVisible();
    if (!away) {
      // A different document replaced this submission before the reply.
      await p.evaluate(([store, key]) => {
        const drafts = JSON.parse(sessionStorage.getItem(store));
        drafts[key] = {...drafts[key], submission: '', body: 'Newer A draft', uncertain: false};
        sessionStorage.setItem(store, JSON.stringify(drafts));
      }, [store, key('A')]);
      release();
    }
    await expect(confirmation).toBeVisible();
    await expect(button(p, 'Send')).toHaveCount(0);
    await switchTo(p, 'B');
    await expect(confirmation).toHaveCount(0);
    await expect(box(p)).toHaveValue('Draft for B');
    fail = false;
    f.a.messages.push(followup('confirmed'));
    await switchTo(p, 'A');
    await expect(box(p)).toHaveValue(away ? '' : 'Newer A draft');
    await expect(confirmation).toHaveCount(0);
    assert.equal(f.writes.length, 1);
  });
}

test('a delayed receipt cannot undo a later interruption at the same committed base', async ({chat: {page: p}}) => {
  const f = await fake(p, url('A'), 'waiting');
  const release = await holdSend(p, f, {
    conversation: {...f.a.conversation, updatedAt: '2026-12-20T12:00:00.123456790Z'},
    messages: [...f.a.messages, followup('pending')],
  });
  f.a.conversation.state = 'paused';
  f.a.conversation.updatedAt = '2026-12-20T12:00:00.123456791Z';
  f.a.messages.push(followup('interrupted'));
  await shown(p);
  const history = p.locator('.chat-history');
  await expect(history).toContainText('interrupted');
  await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, r => r.fulfill({status: 503}));
  release();
  await expect(box(p)).toHaveValue('');
  await expect(p.getByText(/Read failed/)).toBeVisible();
  await expect(history).toContainText('interrupted');
  await expect(history).not.toContainText('pending');
  await expect(button(p, 'Resume')).toBeVisible();
  assert.equal((await stored(p))[key('A')], undefined);
});

// Two earlier messages are outside the default window. The reply reflects
// the window at submit, not any changes made while the request was held.
async function compacted(p, state = 'waiting', choice = {}) {
  await noPoll(p);
  const f = await fake(p, url('A'), state);
  Object.assign(f.a.conversation, choice);
  const compact = {conversation: f.a.conversation, omitted: {committed: 2, messages: 2, gap: 2},
    messages: [...f.a.messages, {role: 'SUMMARY', text: 'Compacted'}]};
  const full = {conversation: f.a.conversation, messages: [...compact.messages,
    {role: 'ASSISTANT', text: 'Earlier context'}, {role: 'ASSISTANT', text: 'More context'}]};
  const reads = [];
  await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, async r => {
    const omit = new URL(r.request().url()).searchParams.get('omit');
    reads.push(omit);
    if (f.fail) return r.fulfill({status: 503});
    const json = structuredClone(omit == null || +omit >= 2 ? compact : full);
    await f.gate;
    await r.fulfill({json});
  });
  await p.reload({waitUntil: 'domcontentloaded'});
  const earlier = p.getByRole('button', {name: /Show earlier/});
  await expect(earlier).toBeVisible();
  const send = snapshot => holdSend(p, f, {...snapshot, messages: [...snapshot.messages, followup('pending')]});
  return {f, compact, full, reads, earlier, send, old: p.getByText('Earlier context', {exact: true})};
}

for (const reselect of [false, true]) {
  test(`a model receipt fences an older read before ${reselect ? 'reselecting low' : 'sending high'}`, async ({chat: {page: p}}) => {
    const low = {model: 'sample', provider: 'fixture', effort: 'low'};
    const high = {...low, effort: 'high'};
    const {f, earlier, old, reads, full} = await compacted(p, 'idle', low);
    const trigger = p.locator('.chat-composer .model-trigger');
    await expect(trigger).toHaveAttribute('title', /effort: low/);
    await box(p).fill('Use the chosen effort');
    // A changed summary would start an unrelated detail read and mask
    // the race. The list has not caught up to the model change yet.
    const list = structuredClone({conversations: [f.a.conversation, f.b.conversation]});
    await p.route('**/v1/conversations', r => r.fulfill({json: list}));
    const stale = Promise.withResolvers(), later = Promise.withResolvers();
    const start = reads.length;
    f.gate = stale.promise;
    await earlier.click();
    await expect.poll(() => reads[start]).toBe('1');
    f.gate = later.promise;
    await trigger.click();
    const effort = p.getByLabel('Effort', {exact: true});
    await effort.selectOption('high');
    await expect(button(p, 'Send')).toBeEnabled();
    await expect(trigger).toHaveAttribute('title', /effort: high/);
    const done = p.waitForResponse(/\/v1\/conversations\/A\?omit=1/);
    stale.resolve();
    await (await done).finished();
    await expect.poll(() => reads[start + 1]).toBe('1');
    await expect(trigger).toHaveAttribute('title', /effort: high/);
    if (reselect) {
      await effort.selectOption('low');
      await expect(button(p, 'Send')).toBeEnabled();
      await expect(trigger).toHaveAttribute('title', /effort: low/);
    }
    let used;
    f.write = r => {
      used = f.a.conversation.effort;
      return r.fulfill({status: 202, json: full});
    };
    await box(p).press('Control+Enter');
    await expect(box(p)).toHaveValue('');
    later.resolve();
    await expect(old).toBeVisible();
    assert.equal(used, reselect ? 'low' : 'high');
    const model = fields => ({path: '/v1/conversations/A/model', fields, types: undefined});
    assert.deepEqual(f.writes, [model(high), ...(reselect ? [model(low)] : []),
      {path: '/v1/conversations/A/messages', fields: {text: 'Use the chosen effort'}, types: undefined}]);
  });
}

for (const window of ['poll', 'earlier', 'latest']) {
  test(`Interrupt reconciles outstanding rows across ${window} before Resume`, async ({chat: {page: p}}) => {
    const {f, compact, full, earlier, old, reads} = await compacted(p);
    const sent = (i, state) => ({role: 'USER', sendState: state, ref: '#' + i, sendIndex: i, text: `Correction ${i}`});
    for (const d of [compact, full]) d.messages.push(sent(1, 'pending'), sent(2, 'pending'));
    await shown(p);
    const history = p.locator('.chat-history');
    await expect(history).toContainText('#2 · pending');
    if (window === 'latest') {
      await earlier.click();
      await expect(old).toBeVisible();
    }
    const gate = Promise.withResolvers();
    if (window === 'poll') {
      const start = reads.length;
      f.gate = gate.promise;
      await shown(p);
      await expect.poll(() => reads.length).toBeGreaterThan(start);
    }
    const before = window === 'latest' ? full : compact;
    const paused = {...before, conversation: {...before.conversation, state: 'paused', updatedAt: '2026-12-20T12:00:01Z'},
      messages: [...before.messages.slice(0, -2), sent(2, 'confirmed'), sent(1, 'interrupted')]};
    const receipt = Promise.withResolvers();
    f.write = async r => { await receipt.promise; await r.fulfill({json: paused}); };
    await button(p, 'Interrupt').click();
    await expect.poll(() => f.writes.length).toBe(1);
    if (window === 'latest') {
      await p.getByRole('button', {name: /Latest/}).click();
      await expect(earlier).toBeVisible();
    } else if (window === 'earlier') {
      await earlier.click();
      await expect(old).toBeVisible();
    }
    const refresh = Promise.withResolvers();
    f.gate = refresh.promise;
    receipt.resolve();
    await expect(button(p, 'Resume')).toBeEnabled();
    await expect(history.locator('article').filter({hasText: 'Correction 1'})).toContainText('#1 · interrupted');
    await expect(history.locator('article').filter({hasText: 'Correction 2'})).toContainText('#2 · confirmed');
    if (window === 'poll') await expect(history.locator('article.committed-4')).toContainText('Correction 2');
    await expect(history).not.toContainText('pending');
    if (window === 'earlier') await expect(old).toBeVisible();
    else await expect(old).toHaveCount(0);
    gate.resolve();
    refresh.resolve();
    await expect(p.getByText('Stale conversation')).toBeVisible();
    await expect(history).not.toContainText('pending');
    assert.deepEqual(f.writes.map(w => w.path), ['/v1/conversations/A/pause']);
  });
}

for (const away of [false, true]) {
  test(`Resume arriving on ${away ? 'B' : 'A'} before returning detail prevents stale actions`, async ({chat: {page: p}}) => {
    await noPoll(p);
    const f = await fake(p, url('A'), 'paused');
    const hold = Promise.withResolvers(), stale = Promise.withResolvers();
    const resumed = {...f.a, conversation: {...f.a.conversation, state: 'waiting', updatedAt: '2026-12-20T12:00:01Z'}};
    f.write = async r => { await hold.promise; await r.fulfill({json: resumed}); };
    await button(p, 'Resume').click();
    await expect.poll(() => f.writes.length).toBe(1);
    await switchTo(p, 'B');
    await box(p).fill('For B only');
    let reads = 0, recovered = false;
    await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, async r => {
      if (recovered) return r.fulfill({json: resumed});
      if (++reads > 1) return r.fulfill({status: 503});
      await stale.promise;
      await r.fulfill({json: f.a});
    });
    if (away) {
      hold.resolve();
      await expect(p.locator('[data-thread="A"]')).not.toContainText('Sending');
      await expect(box(p)).toHaveValue('For B only');
      await expect(p.locator('.chat-heading')).toContainText('idle');
    }
    await p.getByRole('link', {name: 'Alpha', exact: true}).click();
    await expect.poll(() => reads).toBeGreaterThan(0);
    if (!away) hold.resolve();
    await expect(p.locator('[data-thread="A"]')).not.toContainText('Sending');
    stale.resolve();
    // On B the receipt predates this read, so only the saved revision
    // can reject it. On A the receipt fences it and requests a fresh GET.
    if (away) await expect(p.getByText('Stale conversation')).toBeVisible();
    else await expect(p.getByText(/Read failed/)).toBeVisible();
    await expect(p.locator('.chat-heading')).toContainText('waiting');
    await expect(button(p, 'Resume')).toHaveCount(0);
    if (away) await shown(p);
    await expect(p.getByText(/Read failed/)).toBeVisible();
    await expect(p.locator('.chat-heading')).toContainText('waiting');
    recovered = true;
    await shown(p);
    await expect(button(p, 'Interrupt')).toBeEnabled();
    await switchTo(p, 'B');
    await expect(box(p)).toHaveValue('For B only');
    assert.deepEqual(f.writes.map(w => w.path), ['/v1/conversations/A/resume']);
  });
}

for (const order of ['list first', 'receipt first', 'detail first']) {
  test(`a newer observation supersedes the loaded turn without authorizing a write (${order})`, async ({chat: {page: p}}) => {
    await p.setViewportSize({width: 375, height: 812});
    await noPoll(p);
    const f = await fake(p, url('A'), 'paused');
    const hold = Promise.withResolvers(), reads = Promise.withResolvers();
    const resumed = {...f.a.conversation, state: 'running', updatedAt: '2026-12-20T12:00:01Z'};
    const state = order === 'list first' ? 'running' : 'interrupted';
    const latest = {...resumed, state, updatedAt: '2026-12-20T12:00:02Z'};
    const heading = p.locator('.chat-heading');
    const row = p.locator('[data-thread="A"]');
    let list = f.a.conversation;
    let detail = order === 'detail first' ? latest : null;
    await p.route('**/v1/conversations', r => r.fulfill({json: {conversations: [list, f.b.conversation]}}));
    await p.route('**/v1/conversations/A/live', r => r.fulfill({status: 204}));
    await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, async r => {
      const snapshot = detail;
      await reads.promise;
      await r.fulfill(snapshot ? {json: {...f.a, conversation: snapshot}} : {status: 503});
    });
    f.write = async r => { await hold.promise; await r.fulfill({json: {...f.a, conversation: resumed}}); };
    await button(p, 'Resume').click();
    await expect.poll(() => f.writes.length).toBe(1);
    if (order === 'receipt first') {
      hold.resolve();
      await expect(heading).toContainText('running · Turn 1');
    }
    list = latest;
    await shown(p);
    await expect(row).toContainText(state);
    await expect(row).not.toBeVisible();
    if (order === 'detail first') {
      reads.resolve();
      await expect(heading).toContainText('interrupted · Turn 1');
      detail = null;
    }
    hold.resolve();
    await expect(row).not.toContainText('Sending');
    const verify = async () => {
      await expect(heading).toContainText(state);
      await expect(heading).not.toContainText('paused');
      await expect(p.locator('.chat-foot')).not.toContainText('Resume continues');
      await expect(button(p, 'Resume')).toHaveCount(0);
      await expect(button(p, 'Interrupt')).toHaveCount(0);
    };
    await verify();
    if (order !== 'detail first') {
      await expect(p.locator('.chat-counts')).toContainText(`Last confirmed: ${state}`);
      await box(p).fill('Keep this draft');
      await expect(button(p, 'Send')).toBeDisabled();
      await box(p).press('Control+Enter');
    }
    reads.resolve();
    await expect(p.getByText(/Read failed/)).toBeVisible();
    await verify();
    if (order === 'detail first') await box(p).fill('Keep this draft');
    await box(p).press('Control+Enter');
    await expect(button(p, 'Send')).toBeDisabled();
    detail = latest;
    await shown(p);
    await expect(heading).toContainText(`${state} · Turn 1`);
    await expect(button(p, 'Send')).toBeEnabled();
    await expect(box(p)).toHaveValue('Keep this draft');
    assert.deepEqual(f.writes.map(w => w.path), ['/v1/conversations/A/resume']);
  });
}

test('confirming detail retires the control fence without rolling back the sidebar', async ({chat: {page: p}}) => {
  await noPoll(p);
  const f = await fake(p, url('A'), 'paused');
  const hold = Promise.withResolvers();
  const paused = structuredClone(f.a.conversation);
  const waiting = {...paused, state: 'waiting', updatedAt: '2026-12-20T12:00:01Z'};
  f.write = async r => { await hold.promise; await r.fulfill({json: {...f.a, conversation: waiting}}); };
  await button(p, 'Resume').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await switchTo(p, 'B');
  const row = p.locator('[data-thread="A"]');
  let list;
  await p.route('**/v1/conversations', r => list ? r.fulfill({json: {conversations: [list, f.b.conversation]}}) : r.fulfill({status: 503}));
  hold.resolve();
  await expect(row).toContainText('waiting');
  await expect(p.locator('.chat-index')).toContainText('Read failed');
  f.a.conversation = waiting;
  await switchTo(p, 'A');
  await expect(button(p, 'Interrupt')).toBeEnabled();
  await expect(row).toContainText('waiting');
  await switchTo(p, 'B');
  await expect(row).toContainText('waiting');
  await expect(p.locator('.chat-heading')).toContainText('idle');
  list = {...paused, title: 'Delayed list'};
  await shown(p);
  await expect(row).toContainText('Delayed list');
  await expect(row).toContainText('waiting');
  list = {...waiting, state: 'idle', updatedAt: '2026-12-20T12:00:02Z'};
  await shown(p);
  await expect(row).toContainText('idle');
  // A still newer detail should supersede the list even after Leave.
  f.a.conversation = {...waiting, state: 'interrupted', updatedAt: '2026-12-20T12:00:02.000000001Z'};
  await switchTo(p, 'A');
  await expect(row).toContainText('interrupted');
  await p.locator('.topbar').getByRole('link', {name: 'Usage'}).click();
  await expect(p).toHaveURL(/page=usage/);
  await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, r => r.fulfill({status: 503}));
  await p.goBack();
  await expect(p.getByText(/Read failed/)).toBeVisible();
  await expect(row).toContainText('interrupted');
  await expect(p.locator('.chat-heading')).toHaveText('Last confirmed: interrupted · Turn 1');
  await expect(box(p)).toHaveCount(0);
  assert.deepEqual(f.writes.map(w => w.path), ['/v1/conversations/A/resume']);
});

for (const order of ['before receipt', 'before return', 'after return']) {
  test(`a newer list status arriving ${order} survives Usage and stale replies`, async ({chat: {page: p}}) => {
    await noPoll(p);
    const f = await fake(p, url('A'), 'paused');
    const hold = Promise.withResolvers();
    const resumed = {...f.a, conversation: {...f.a.conversation, state: 'running', updatedAt: '2026-12-20T12:00:01.000000001Z'}};
    f.write = async r => { await hold.promise; await r.fulfill({json: resumed}); };
    await button(p, 'Resume').click();
    await expect.poll(() => f.writes.length).toBe(1);
    await switchTo(p, 'B');
    const row = p.locator('[data-thread="A"]');
    let unavailable = true, listing = f.a.conversation;
    await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, r => unavailable ? r.fulfill({status: 503}) : r.fallback());
    await p.route('**/v1/conversations', r => listing ? r.fulfill({json: {conversations: [listing, f.b.conversation]}}) : r.fulfill({status: 503}));
    const finish = async () => {
      listing = {...resumed.conversation, state: 'idle', updatedAt: '2026-12-20T12:00:01.000000002Z'};
      await shown(p);
      await expect(row).toContainText('idle');
    };
    if (order === 'before receipt') await finish();
    hold.resolve();
    await expect(row).not.toContainText('Sending');
    await expect(p.locator('.chat-heading')).toContainText('Beta');
    if (order === 'before return') await finish();
    await p.getByRole('link', {name: 'Alpha', exact: true}).click();
    await expect(p.getByText(/Read failed/)).toBeVisible();
    const heading = p.locator('.chat-heading');
    if (order === 'after return') {
      await expect(heading).toContainText('running · Turn 1');
      await finish();
    }
    await expect(heading).toHaveText('Last confirmed: idle');
    await p.locator('.topbar').getByRole('link', {name: 'Usage'}).click();
    await expect(p).toHaveURL(/page=usage/);
    listing = null;
    await p.goBack();
    await expect(p.getByText(/Read failed/)).toHaveCount(2);
    await expect(heading).toHaveText('Last confirmed: idle');
    await expect(box(p)).toHaveCount(0);
    await expect(p.locator('.chat-history')).toHaveCount(0);
    // An old list cannot roll back the heading. A newer list status is
    // not permission to accept pre-Resume rows.
    listing = resumed.conversation;
    unavailable = false;
    // One late GET even covers the receipt but predates the list update.
    if (order === 'before receipt') Object.assign(f.a.conversation, resumed.conversation);
    await shown(p);
    await expect(p.getByText('Stale conversation')).toBeVisible();
    await expect(row).toContainText('idle');
    await expect(heading).toHaveText('Last confirmed: idle');
    await expect(box(p)).toHaveCount(0);
    await expect(button(p, 'Resume')).toHaveCount(0);
    f.a.conversation.state = 'idle';
    f.a.conversation.updatedAt = '2026-12-20T12:00:01.000000002Z';
    listing = f.a.conversation;
    await shown(p);
    await expect(box(p)).toBeEditable();
    await expect(heading).toContainText('idle · Turn 1');
    assert.deepEqual(f.writes.map(w => w.path), ['/v1/conversations/A/resume']);
  });
}

for (const newer of [false, true]) {
  test(`a Resume receipt preserves Latest and ${newer ? 'a later interruption' : 'the resumed state'} when refresh fails`, async ({chat: {page: p}}) => {
    const {f, full, earlier, old} = await compacted(p, 'paused');
    await earlier.click();
    await expect(old).toBeVisible();
    const hold = Promise.withResolvers();
    const resumed = {...full, conversation: {...full.conversation, state: 'running', updatedAt: '2026-12-20T12:00:00.123456790Z'}};
    await p.route('**/v1/conversations/A/live', r => r.fulfill({status: 204}));
    f.write = async r => { await hold.promise; await r.fulfill({json: resumed}); };
    await button(p, 'Resume').click();
    await expect.poll(() => f.writes.length).toBe(1);
    if (newer) Object.assign(f.a.conversation, {state: 'interrupted', updatedAt: '2026-12-20T12:00:00.123456791Z'});
    await p.getByRole('button', {name: /Latest/}).click();
    await expect(earlier).toBeVisible();
    f.fail = true;
    hold.resolve();
    await expect(p.getByText(/Read failed/)).toBeVisible();
    const expected = newer ? 'interrupted' : 'running';
    await expect(p.locator('.chat-heading')).toContainText(expected);
    await expect(button(p, 'Resume')).toHaveCount(0);
    await expect(old).toHaveCount(0);
    await expect(earlier).toBeVisible();
    // Even a successful subsequent read may still be one nanosecond behind.
    f.fail = false;
    await shown(p);
    await expect(p.getByText(/Read failed/)).toHaveCount(0);
    await expect(p.locator('.chat-heading')).toContainText(expected);
    assert.deepEqual(f.writes, [{path: '/v1/conversations/A/resume', fields: {}, types: undefined}]);
  });
}

test('a narrow receipt still confirms the send after expanding when refresh fails', async ({chat: {page: p}}) => {
  const {f, compact, full, earlier, send, old} = await compacted(p);
  const release = await send(compact);
  await earlier.click();
  await expect(old).toBeVisible();
  f.fail = true;
  release();
  await expect(p.getByText(/Read failed/)).toBeVisible();
  await expect(box(p)).toHaveValue('');
  await expect(old).toBeVisible();
  await expect(p.getByText(/Message accepted/)).toBeVisible();
  f.fail = false;
  await shown(p);
  await expect(p.getByText(/Read failed/)).toHaveCount(0);
  await expect(p.getByText(/Message accepted/)).toBeVisible();
  full.messages.push(followup('confirmed'));
  await shown(p);
  await expect(p.locator('.chat-history')).toContainText('Follow up');
  await expect(p.getByText(/Message accepted/)).toHaveCount(0);
});

test('a wide receipt cannot reopen earlier history after Latest finishes', async ({chat: {page: p}}) => {
  const {full, earlier, send, old, reads} = await compacted(p);
  await earlier.click();
  await expect(old).toBeVisible();
  const release = await send(full);
  await p.getByRole('button', {name: /Latest/}).click();
  await expect(earlier).toBeVisible();
  const start = reads.length;
  release();
  await expect(box(p)).toHaveValue('');
  await expect.poll(() => reads[start]).toBeNull(); // following, no pinned omit bound
  await expect(old).toHaveCount(0);
  await expect(earlier).toBeVisible();
});

for (const latest of [false, true]) {
  test(`a late send cannot undo a pending ${latest ? 'Latest' : 'Show earlier'}`, async ({chat: {page: p}}) => {
    const {f, compact, full, reads, earlier, send, old} = await compacted(p);
    if (latest) {
      await earlier.click();
      await expect(old).toBeVisible();
    }
    const release = await send(latest ? full : compact);
    const gate = Promise.withResolvers();
    f.gate = gate.promise;
    const start = reads.length;
    if (latest) await p.getByRole('button', {name: /Latest/}).click();
    else await earlier.click();
    await expect.poll(() => reads[start]).toBe(latest ? null : '1');
    release();
    await expect(box(p)).toHaveValue('');
    gate.resolve();
    if (latest) await expect(earlier).toBeVisible();
    else await expect(old).toBeVisible();
    await expect.poll(() => reads.length).toBeGreaterThan(start + 1);
    assert(!reads.slice(start + 1).includes(latest ? '0' : '2'));
    assert.equal(f.writes.length, 1);
  });
}

test('an accepted follow-up is visible even when the next detail read fails', async ({chat: {page: p}}) => {
  const f = await fake(p, url('A'), 'waiting');
  f.write = async r => {
    f.a.messages.push({role: 'USER', sendState: 'pending', blocks: [{kind: 'TEXT', text: 'Also check the order'}]});
    await p.route(/\/v1\/conversations\/A(?:\?.*)?$/, read => read.fulfill({status: 503}));
    await r.fulfill({status: 202, json: f.a});
  };
  await box(p).fill('Also check the order');
  await box(p).press('Control+Enter');
  await expect(box(p)).toHaveValue('');
  await expect(p.locator('.chat-history')).toContainText('Also check the order');
  await expect(p.getByText(/Read failed/)).toBeVisible();
  await expect(p.locator('.chat-history')).toContainText('Also check the order');
  assert.equal(f.writes.length, 1);
});

test('an interrupt has no message and a wrong-thread receipt keeps text', async ({chat: {page: p}}) => {
  const f = await fake(p, url('A'), 'waiting');
  await button(p, 'Interrupt').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await expect(box(p)).toBeEditable();
  await box(p).fill('Queue here');
  f.write = r => r.fulfill({json: f.b});
  await box(p).press('Control+Enter');
  await expect(p.getByText(/Outcome unknown/)).toBeVisible();
  await expect(box(p)).toHaveValue('Queue here');
  assert.deepEqual(f.writes, [
    {path: '/v1/conversations/A/pause', fields: {}, types: undefined},
    {path: '/v1/conversations/A/messages', fields: {text: 'Queue here'}, types: undefined},
  ]);
});

test('paused followups name the exact turn and only text queues', async ({chat: {page: p}}) => {
  const f = await fake(p, url('A'), 'paused');
  await expect(button(p, 'Resume')).toBeEnabled();
  await box(p).fill('One queued message');
  await attach(p, [png]);
  await expect(button(p, 'Resume')).toBeEnabled();
  await box(p).press('Control+Enter');
  await button(p, 'Resume').click();
  await expect(thumbs(p)).toBeEnabled();
  await thumbs(p).click();
  await box(p).press('Control+Enter');
  await expect(box(p)).toHaveValue('');
  assert.deepEqual(f.writes, [
    {path: '/v1/conversations/A/resume', fields: {}, types: undefined},
    {path: '/v1/conversations/A/messages', fields: {text: 'One queued message', pausedTurn: 1}, types: undefined},
  ]);
});

test('retry targets the raw failure revision without consuming the draft', async ({chat: {page: p}}) => {
  const f = await fake(p, url('A'), 'failed');
  await box(p).fill('Unsent');
  await button(p, 'Retry').click();
  await expect.poll(() => f.writes.length).toBe(1);
  await expect(box(p)).toBeEditable();
  await expect(box(p)).toHaveValue('Unsent');
  assert.deepEqual(f.writes, [{path: '/v1/conversations/A/retry', fields: {failedAt: at}, types: undefined}]);
});

test('late image read cannot attach to a replacement field or race Send', async ({chat: {page: p}}) => {
  const f = await fake(p);
  await box(p).fill('Hold the images');
  await p.evaluate(() => {
    const read = FileReader.prototype.readAsArrayBuffer;
    FileReader.prototype.readAsArrayBuffer = function (file) {
      window.finish = () => new Promise(done => {
        this.addEventListener('loadend', done, {once: true});
        read.call(this, file);
      });
    };
  });
  await attach(p, [jpeg]);
  await box(p).pressSequentially('!');
  await box(p).press('Control+Enter');
  await switchTo(p, 'B');
  await p.evaluate(() => window.finish());
  await expect(thumbs(p)).toHaveCount(0);
  await switchTo(p, 'A');
  await expect(box(p)).toHaveValue('Hold the images!');
  await expect(p.getByText(/Select or paste those images again/)).toBeVisible();
  await expect(thumbs(p)).toHaveCount(0);
  assert.equal(f.writes.length, 0);
});
