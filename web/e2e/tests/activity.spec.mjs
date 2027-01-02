import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '200ms' } });

test('question notices, activity history and answer links', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  // The page polls for notices every 3s. Clicking one then waits for Home to
  // render, which alone has taken over 4s in CI.
  page.setDefaultTimeout(20000);
  // A notice fades after 7s. Here it stays until the test ends the fade, so a
  // slow page can't lose one first.
  await page.addInitScript(() => {
    const css = new CSSStyleSheet();
    css.replaceSync('.activity-notice { animation-play-state: paused !important; }');
    document.adoptedStyleSheets = [css];
  });
  const post = async (path, data) => {
    const res = await page.request.post('/v1/' + path, { data });
    assert.ok(res.ok(), await res.text());
  };
  const ws = 'atlas/export';
  const activity = async () => (await (await page.request.get('/v1/activity')).json())
    .filter(e => e.title === '**CSV** export');
  const note = { id: ws + '/columns', kind: 'QUESTION', text: 'Which columns?', blocking: true, options: ['All', 'Visible'], labels: ['branch:fab/atlas/export/1-csv'] };
  const notice = page.locator('.activity-notice');
  const rows = page.locator('.activity-row');
  const focused = async id => {
    const card = page.locator(`[id="answer-${id}"]:focus`);
    await card.waitFor();
    await card.locator('.need-actions button').first().waitFor();
    assert.ok(await card.evaluate(el => el.getBoundingClientRect().top < innerHeight && el.getBoundingClientRect().bottom > 0));
  };

  // Replay actual ledger entries at controlled poll boundaries. The demo
  // reaches Gate and asks a question without leaving it.
  await post('workstreams', { path: ws, title: '**CSV** export', repo: 'sample/atlas' });
  let entries;
  for (let i = 0; i < 60; i++) {
    entries = await activity();
    if (entries[0]?.question) break;
    await page.waitForTimeout(100);
  }
  const [factory, ...steps] = entries;
  assert.equal(factory.question, 'factory');
  let snapshot = steps;
  await page.route('**/v1/activity?live=1', route => route.fulfill({ json: snapshot }));
  await page.goto('/memory');
  await rows.first().waitFor({ state: 'attached' });
  await expect(notice).toHaveCount(0);
  await expect(rows.first()).toHaveAttribute('title', 'CSV export');
  snapshot = entries;
  await notice.filter({ hasText: 'CSV export · Fab asked a question' }).click();
  await focused(ws + ':Q-1');
  await notice.dispatchEvent('animationend');

  await page.goBack();
  await post('notes', note);
  snapshot = await activity();
  await notice.filter({ hasText: 'CSV export · Builder asked a question' }).waitFor();
  await expect(notice).toHaveAttribute('title', 'CSV export · Builder asked a question');
  await notice.dispatchEvent('animationend');
  await notice.waitFor({ state: 'detached' });
  await post('notes', { ...note, text: 'Which CSV columns?' });
  snapshot = await activity();
  await page.waitForResponse('**/v1/activity?live=1');
  await page.locator('.live').click();
  await rows.first().click();
  await focused(note.id);
  await expect(notice).toHaveCount(0);

  // A newer transition wins the history sort, not the fading slot. The
  // demo doesn't exhaust its gate budget, so vary the kind for that case.
  const builder = snapshot[0];
  const [gate, intake] = steps;
  for (const [ask, label] of [[builder, 'Builder asked a question'], [{ ...factory, question: 'gate-cap' }, 'Fab reached the gate cap']]) {
    snapshot = [intake];
    await page.goto('/memory');
    await rows.first().waitFor({ state: 'attached' });
    await expect(notice).toHaveCount(0);
    snapshot = [{ ...gate, at: ask.at }, { ...ask, at: gate.at }, intake];
    await notice.filter({ hasText: label }).waitFor();
    await expect(rows.first()).toHaveText(/Build → Gate/);
    await expect(notice).toHaveAttribute('href', await rows.nth(1).getAttribute('href'));
    await notice.click();
    await focused(ask.id);
  }

  // Each blocker in a single poll gets the slot once. History keeps its
  // order, and a queued question that disappears must not be shown.
  snapshot = [intake];
  await page.goto('/memory');
  await rows.first().waitFor({ state: 'attached' });
  const extra = { ...note, id: ws + '/name', by: 'USER', text: 'File name?' };
  const withdrawn = { ...note, id: ws + '/delimiter', text: 'Delimiter?' };
  await post('notes', withdrawn);
  await post('notes', extra);
  snapshot = await activity();
  await notice.filter({ hasText: 'CSV export · Blocking question' }).waitFor();
  await notice.focus();
  // Resolve the next question between polls. Hold the refresh to make
  // sure no stale link is promoted even briefly at the fade boundary.
  const refresh = Promise.withResolvers();
  await page.route('**/v1/activity?live=1', route => refresh.resolve(route), { times: 1 });
  await post('notes', { ...withdrawn, status: 'DROPPED' });
  snapshot = await activity();
  await notice.dispatchEvent('animationend');
  const next = await refresh.promise;
  await notice.waitFor({ state: 'detached' });
  await next.fulfill({ json: snapshot });
  await notice.filter({ hasText: 'Builder asked' }).waitFor();
  await expect(notice).toHaveAttribute('href', await rows.nth(1).getAttribute('href'));
  for (const width of [390, 721, 1104, 1204, 1280, 1380]) {
    await page.setViewportSize({ width, height: 700 });
    assert.ok(await notice.locator('.ellipsis').evaluate(el => el.clientWidth >= el.scrollWidth), `title clipped at ${width}px`);
  }
  await notice.dispatchEvent('animationend');
  await notice.filter({ hasText: 'Fab asked' }).waitFor();
  await expect(notice).toHaveAttribute('href', await rows.nth(2).getAttribute('href'));
  await notice.dispatchEvent('animationend');
  await notice.waitFor({ state: 'detached' });

  await post('notes', { ...extra, status: 'DROPPED' });

  // A hidden tab catches up silently. Removing the newest question can
  // bring an older one back into the history window; it's not fresh.
  const hide = hidden => page.evaluate(value => {
    Object.defineProperty(document, 'hidden', { configurable: true, value });
    document.dispatchEvent(new Event('visibilitychange'));
  }, hidden);
  await hide(true);
  await notice.waitFor({ state: 'detached' });
  snapshot = [builder, ...steps];
  await hide(false);
  await rows.first().filter({ hasText: 'Builder asked' }).waitFor({ state: 'attached' });
  await expect(notice).toHaveCount(0);
  snapshot = entries;
  await rows.first().filter({ hasText: 'Fab asked' }).waitFor({ state: 'attached' });
  await expect(notice).toHaveCount(0);
  // An older Home read must neither consume a jump nor undo it later.
  const needs = await (await page.request.get('/v1/needs')).json();
  for (const staleFirst of [true, false]) {
    const reads = [];
    await page.route('**/v1/needs', route => { reads.push(route); });
    await page.goto('/');
    await rows.first().waitFor({ state: 'attached' });
    await page.locator('.live').click();
    await rows.first().click();
    for (let i = 0; i < 50 && reads.length < 2; i++) await page.waitForTimeout(20);
    assert.equal(reads.length, 2);
    const settle = async (route, json) => {
      await route.fulfill({ json });
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    };
    if (staleFirst) await settle(reads[0], { ...needs, needs: [] });
    await settle(reads[1], needs);
    await focused(factory.id);
    if (!staleFirst) {
      await settle(reads[0], { ...needs, needs: [] });
      await focused(factory.id);
    }
    await page.unroute('**/v1/needs');
  }

  // Hold a jump's actual response across an answer and a reopen. The
  // newer card must survive even without another navigation.
  const card = page.locator(`[data-note="${note.id}"]`);
  const held = Promise.withResolvers();
  await page.route('**/v1/needs', async route => {
    held.resolve({ route, response: await route.fetch() });
  }, { times: 1 });
  // Home's open queues are modal: follow the same link without the shell.
  await page.goto(await rows.first().getAttribute('href'));
  const delayed = await held.promise;
  const select = () => page.locator(`[data-item^="n:${note.id}@"]`).click();
  const answer = async () => {
    await card.getByRole('radio', { name: 'All' }).check();
    await card.getByText('Send answer').click();
  };
  await select();
  await answer();
  const receipt = page.locator(`[data-answered="${note.id}"]`);
  await receipt.waitFor();
  await post('notes', { ...note, text: 'Include hidden columns?' });
  await page.locator('.inbox-row').filter({ hasText: 'Include hidden columns?' }).click();
  await card.filter({ hasText: 'Include hidden columns?' }).waitFor();
  await delayed.route.fulfill({ response: delayed.response });
  await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
  await expect(card).toHaveText(/Include hidden columns/);
  snapshot = await activity();
  await notice.filter({ hasText: 'Builder asked' }).waitFor();
  await page.keyboard.press('Escape');
  await notice.filter({ hasText: 'Builder asked' }).click();
  await focused(note.id);
  await expect(receipt).toHaveCount(0);
  await notice.dispatchEvent('animationend');

  // Revision numbers restart on deletion. A brand new question at the
  // same path must not inherit a receipt, draft or sending state.
  await answer();
  await receipt.waitFor();
  const path = '/v1/notes/' + encodeURIComponent(note.id);
  const { preview } = await (await page.request.delete(path + '?preview=1', { data: {} })).json();
  const removed = await page.request.delete(path, { data: { token: preview.token } });
  assert.ok(removed.ok(), await removed.text());
  await post('notes', { ...note, text: 'Replace existing files?' });
  snapshot = await activity();
  await notice.filter({ hasText: 'Builder asked' }).waitFor();
  await page.keyboard.press('Escape');
  await notice.filter({ hasText: 'Builder asked' }).click();
  await focused(note.id);
  await expect(receipt).toHaveCount(0);
  await expect(card).toHaveText(/Replace existing files/);
  console.log('Question notices, answer cards, edits, reopening, stale reads, silent baseline and simultaneous transitions passed.');

  // Promotions are new waits, even when the note predates the whole
  // history window. Moving in and out of the window is not a new wait.
  const past = { ...builder, at: '2020-01-01T00:00:00Z' };
  const newer = Array.from({ length: 20 }, (_, i) => ({ ...gate, key: `step:${i}` }));
  snapshot = newer;
  await page.goto('/memory');
  await rows.first().waitFor({ state: 'attached' });
  snapshot = [{...gate, key:'step:fresh'}, ...newer.slice(1), past];
  await notice.filter({hasText:'Builder asked'}).waitFor();
  await expect(rows).toHaveCount(20);
  await notice.dispatchEvent('animationend');
  snapshot = [gate, past];
  await rows.nth(1).filter({hasText:'Builder asked'}).waitFor({state:'attached'});
  await expect(notice.filter({hasText:'Builder asked'})).toHaveCount(0);
  snapshot = [gate];
  await rows.nth(1).waitFor({state:'detached'});
  snapshot = [gate, past];
  await notice.filter({hasText:'Builder asked'}).waitFor();
  console.log('✔ old question promotions outside and inside history; no replay on backfill');

  // No local writes: changing a dependency elsewhere must move the
  // existing editor on both live rails, without interrupting typing.
  await page.unroute('**/v1/activity?live=1');
  const owner = 'fab/notes/dogfood';
  const naming = owner + '/naming';
  const input = `[data-note="${naming}"] textarea[data-answer-key]`;
  const reply = section => page.locator('.question-sections .section').filter({hasText:section}).locator(input);
  for (const [route, key] of [[`/ws/${owner}`, 'work'], [`/scopes?scope=${owner}`, 'scope']]) {
    const bridge = {id:`bridge/${key}`, kind:'TASK', text:'Bridge', blockedBy:[naming]};
    await post('notes', bridge);
    await page.goto(route);
    await page.locator('.activity-row').first().waitFor({state:'attached'});
    if (key === 'scope') {
      await page.getByRole('button', {name:'Manage scope'}).click();
      await page.getByRole('button', {name:'Needs you', exact:true}).click();
    }
    const quiet = reply('Open questions');
    const urgent = reply('Needs you');
    await quiet.fill('One two');
    await quiet.evaluate(el => el.setSelectionRange(4, 7));
    await post('workstreams', {path:`consumer/${key}`, title:'Consumer', repo:'sample/atlas', blockedBy:[bridge.id]});
    await urgent.waitFor();
    assert(await urgent.evaluate(el => el === document.activeElement));
    await page.keyboard.type('three');
    await expect(urgent).toHaveValue('One three');
    // A faster demo can reach Gate and ask a factory question in the
    // same poll. Finish that banner before checking the queued note.
    await notice.waitFor();
    if ((await notice.innerText()).includes('Fab asked')) await notice.dispatchEvent('animationend');
    await notice.filter({hasText:'Blocking question'}).waitFor();
    await expect(notice).toHaveAttribute('href', '/#answer-' + encodeURIComponent(naming));
    await post('notes', {...bridge, status:'DONE', evidence:['completed']});
    await quiet.waitFor();
    assert(await quiet.evaluate(el => el === document.activeElement));
    await page.keyboard.type('!');
    await expect(quiet).toHaveValue('One three!');
    await notice.filter({hasText:'Blocking question'}).waitFor({state:'detached'});
  }
  console.log('✔ cross-scope Live promotions and focused edits in both directions on both rails');
});
