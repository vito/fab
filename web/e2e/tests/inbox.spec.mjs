import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { doubleClick, painted, quiet, test } from '../fixtures.mjs';

test.use({ demo: { settle: '200ms' } });

const id = 'fab/intake/region';
const path = '/v1/notes/' + encodeURIComponent(id);
const shape = 'fab/intake/triage-box/shape';
const unavailable = route => route.fulfill({status:503, json:{error:'Try later'}});
const ago = days => new Date(Date.now() - days * 86400000).toISOString();
const batch = (phase, n) => Array.from({length:n}, (_, i) => ({
  id: `app/${phase}-${i}`, title: `${phase} ${i}`, phase, updatedAt: ago(30 + i), createdAt: ago(40 + i),
}));
const cardIds = within => within.locator('.floor-card').evaluateAll(els => els.map(el => el.dataset.card));

// A page on a fab with an open question that holds up nothing. The page's
// refreshes are the test's to make (refresh), unless it follows the live feed.
async function home(browser, fab, { live = false } = {}) {
  const page = await browser.newPage({ baseURL: fab });
  page.setDefaultTimeout(8000);
  const ask = async text => {
    const res = await page.request.post('/v1/notes', { data: { id, kind: 'QUESTION', text, options: ['East', 'West'] } });
    assert(res.ok(), await res.text());
    return (await res.json()).note;
  };
  const original = await ask('Which region?');
  const read = async () => (await (await page.request.get(path)).json()).note;
  // The floor opens each queue on demand; the dialog switches between them.
  const open = name => page.locator(`[data-queue="${name}"]`).click();
  const tab = name => page.locator(`[data-tab="${name}"]`);
  const row = page.locator('.inbox-row');
  const pane = page.locator('.inbox-pane');
  const answer = pane.getByLabel('Answer', { exact: true });
  const send = pane.getByText('Send answer');
  const counts = {
    'Needs you': '#floor-needs .floor-heading .inbox-count',
    Ready: '.floor-ready .floor-heading .inbox-count',
    Done: '[data-queue="Done"] .inbox-count',
    Build: '[data-queue="Build"] .inbox-count',
  };
  const floorCount = name => page.locator(counts[name]).innerText();
  const waitCount = (name, n) => page.locator(counts[name]).filter({ hasText: new RegExp(`^${n}$`) }).waitFor();
  const writes = [];
  page.on('request', r => { if (r.method() === 'POST') writes.push(r.url()); });
  const reader = page.locator('dialog.reader');
  const card = page.locator(`.need[data-note="${id}"]`);
  const question = page.locator(`[id="answer-${shape}"]`);
  const closeDetail = page.getByRole('dialog', {name:'Details'}).getByRole('button', {name:'Close', exact:true});
  const failedDetail = pane.getByRole('alert').filter({hasText:'full waits unavailable'});
  const checkJump = async card => {
    await card.and(page.locator(':focus')).waitFor();
    assert.equal(await card.evaluate(el => getComputedStyle(el).outlineStyle), 'none');
    await page.keyboard.press('Tab');
    await card.locator(':focus-visible').waitFor();
    assert.notEqual(await card.locator(':focus-visible').evaluate(el => getComputedStyle(el).outlineStyle), 'none');
    assert.equal(await card.evaluate(el => getComputedStyle(el).outlineStyle), 'none');
  };
  const revise = async text => {
    const result = await page.request.post('/v1/notes', {data:{id, kind:'QUESTION', text,
      options:['Yes','No','Other'], recommended:'Yes'}});
    assert(result.ok(), await result.text());
  };
  await quiet(page);
  if (!live) {
    await page.addInitScript(() => { window.EventSource = class extends EventTarget {
      constructor() { super(); window.feed = this; }
      close() {}
    }; });
  }
  const refresh = () => page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  // start creates a workstream and waits for its gate's question: nothing
  // more happens to it then.
  const start = async data => {
    const res = await page.request.post('/v1/workstreams', { data });
    assert(res.ok(), await res.text());
    let asked;
    await expect.poll(async () => {
      const {needs} = await (await page.request.get('/v1/needs')).json();
      asked = needs.find(n => n.ws === data.path && n.question)?.question;
      return asked;
    }, { timeout: 30000 }).toBeTruthy();
    return asked;
  };
  return {
    page, original, ask, read, open, tab, row, pane, answer, send, floorCount, waitCount, writes,
    reader, card, question, closeDetail, failedDetail, checkJump, revise, refresh, start,
  };
}

test('a workstream follows its blockers over its own feed', async ({ browser, fab }) => {
  const { page, ask, read, row, answer, reader, refresh, start } = await home(browser, fab, { live: true });
  // Use the real filtered SSE feed: a blocker outside this workstream
  // sends needs.changed rather than a full workstream update.
  const blocker = 'fab/intake/repo-discovery';
  const rail = page.locator(`.need[data-note="${blocker}"]`);
  const prerequisite = 'shipping/rates';
  const checkout = 'shop/checkout';
  const updateRates = async (text, status = 'OPEN') => {
    const res = await page.request.post('/v1/notes', {data:{id:prerequisite, kind:'TASK', text, status}});
    assert(res.ok(), await res.text());
  };
  await updateRates('Estimate shipping');
  // Its own events would reload the whole page.
  await start({path:checkout, title:'Checkout', repo:'sample/shop', blockedBy:[blocker, prerequisite]});
  await page.goto('/ws/' + checkout);
  await page.locator('.live.up').waitFor();
  await page.locator('.rail').getByText('Rerun the gate', {exact:true}).waitFor();
  const transcript = page.waitForResponse(r => r.url().includes('/v1/agents/'));
  await page.locator('.agent-toggle').last().click();
  await transcript;
  const draft = page.locator('.steer-input');
  await draft.fill('Keep this draft');
  const rates = page.locator('.rail .dependency').filter({hasText:prerequisite});
  const badge = page.locator('.page-title-row [title^="blocked on "]');
  await rates.getByText('Estimate shipping').waitFor();
  const dependency = page.locator('.rail .dependency').filter({hasText:blocker});
  const originalBlocker = (await (await page.request.get('/v1/notes/' + encodeURIComponent(blocker))).json()).note;
  const setBlocker = async status => {
    const {kind, text, options, recommended} = originalBlocker;
    const res = await page.request.post('/v1/notes', {data:{id:blocker, kind, text, options, recommended, status}});
    assert(res.ok(), await res.text());
  };
  const checkoutNote = '**/v1/notes/' + encodeURIComponent(checkout);
  await page.locator('.task-link').click();
  await reader.getByText('Estimate shipping').waitFor();
  let taskReads = 0;
  await page.route(checkoutNote, route => { taskReads++; return route.continue(); });
  await updateRates('Estimate freight');
  await reader.getByText('Estimate freight').waitFor();
  await rates.getByText('Estimate freight').waitFor();
  assert.equal(taskReads, 1);
  await page.unroute(checkoutNote);
  // Closing the reader must not cancel the rail's share of the response.
  const pendingTask = Promise.withResolvers();
  await page.route(checkoutNote, route => pendingTask.resolve(route), {times:1});
  const taskRead = page.waitForRequest(checkoutNote);
  await updateRates('Estimate postage');
  await taskRead;
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'detached'});
  await (await pendingTask.promise).continue();
  await rates.getByText('Estimate postage').waitFor();
  await expect(reader).toHaveCount(0);
  console.log('✔ the live TASK reader shares one refresh with the rail and can close independently');
  await rates.press('Enter');
  await reader.locator('.reader-bar').getByText(prerequisite).waitFor();
  await setBlocker('DROPPED');
  await dependency.waitFor({state:'detached'});
  await page.keyboard.press('Escape');
  await rates.and(page.locator(':focus')).waitFor();
  await setBlocker('OPEN');
  await dependency.waitFor();
  console.log('✔ Escape returns to the surviving blocker after a preceding row disappears');
  await rail.locator('a[href^="#note="]').first().click();
  await reader.getByRole('radio', {name:'Always ask'}).check();
  await reader.getByLabel('Answer', {exact:true}).fill('Old context');
  const changedBlocker = await page.request.post('/v1/notes', {data:{id:blocker, kind:'QUESTION', blocking:true,
    text:'Ask before looking up the repo?', options:['Always ask','Never'], recommended:'Never'}});
  assert(changedBlocker.ok(), await changedBlocker.text());
  await rail.getByText('Ask before looking up the repo?').waitFor();
  await reader.locator('.history > .note-body').getByText('Ask before looking up the repo?').waitFor();
  await reader.getByText(/Question changed/).waitFor();
  await expect(reader.getByRole('radio', {checked:true})).toHaveCount(0);
  await expect(reader.getByLabel('Answer', {exact:true})).toHaveValue('');
  await expect(reader.getByText('Send answer')).toBeDisabled();
  await dependency.getByText('Ask before looking up the repo?').waitFor();
  console.log('✔ cross-scope revision reaches Needs you, Blocked by and reader over SSE and requires reselection');

  // The same filtered feed must not re-read a loaded immutable revision.
  await reader.getByText('Link to revision').first().click();
  await reader.getByText('pinned').waitFor();
  const pin = '/v1/notes/' + new URL(page.url()).hash.slice('#note='.length);
  let pinReads = 0;
  await page.route('**' + pin, route => {
    pinReads++;
    return route.fulfill({status:503, json:{error:'Unexpected pin refresh'}});
  });
  const fullReads = [];
  const watch = r => {
    if (/\/v1\/(workstreams|agents)\//.test(r.url())) fullReads.push(r.url());
  };
  page.on('request', watch);
  // Delay one real snapshot until after both its title and membership are stale.
  const pendingBlockers = Promise.withResolvers();
  await page.route(checkoutNote, route => pendingBlockers.resolve(route), {times:1});
  const invalidated = Promise.all([page.waitForRequest(checkoutNote), page.waitForResponse(r => r.url().includes('/v1/needs'))]);
  const unrelated = await page.request.post('/v1/notes', {data:{id:'elsewhere/choice', kind:'DECISION', text:'Unrelated'}});
  assert(unrelated.ok(), await unrelated.text());
  await invalidated;
  const delayed = await pendingBlockers.promise;
  const snapshot = await delayed.fetch();
  await updateRates('Calculate **shipping** costs');
  await rates.getByText('Calculate shipping costs').waitFor();
  const drop = await page.request.post('/v1/notes', {data:{id:blocker, kind:'QUESTION',
    text:'Ask before looking up the repo?', status:'DROPPED'}});
  assert(drop.ok(), await drop.text());
  await rail.waitFor({state:'detached'});
  await dependency.waitFor({state:'detached'});
  const delivered = page.waitForEvent('requestfinished', r => r === delayed.request());
  await delayed.fulfill({response:snapshot});
  await delivered;
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  await expect(dependency).toHaveCount(0);
  await expect(rates.getByText('Calculate shipping costs')).toBeVisible();
  await expect(badge).toHaveAttribute('title', 'blocked on ' + prerequisite);
  await updateRates('Calculate shipping costs', 'DROPPED');
  await rates.waitFor({state:'detached'});
  await expect(badge).toHaveCount(0);
  await expect(draft).toHaveValue('Keep this draft');
  page.off('request', watch);
  assert.deepEqual(fullReads, []);
  console.log('✔ filtered events update TASK titles and retire blockers and badge without reloading the workstream');
  assert.equal(pinReads, 0);
  await expect(reader.getByText('pinned')).toBeVisible();
  await page.unroute('**' + pin);
  // Full feed events still resolve the citation at its new path or retire it.
  const {note:source} = await (await page.request.get('/v1/notes/elsewhere%2Fchoice')).json();
  await page.goto('/ws/fab/notes/dogfood#note=' + encodeURIComponent(source.citation));
  await reader.getByText('pinned').waitFor();
  const moved = await page.request.post('/v1/scopes/elsewhere%2Fchoice/move', {data:{to:'elsewhere/moved'}});
  assert(moved.ok(), await moved.text());
  await reader.locator('.reader-bar').getByText('elsewhere/moved').waitFor();
  const movedPath = '/v1/notes/elsewhere%2Fmoved';
  const plan = await (await page.request.delete(movedPath + '?preview=1', {data:{}})).json();
  const removed = await page.request.delete(movedPath, {data:{token:plan.preview.token}});
  assert(removed.ok(), await removed.text());
  await reader.getByText('The cited revision or image is unavailable.').waitFor();
  console.log('✔ pinned evidence ignores unrelated needs changes but follows moves and deletion');
});

test('jumps focus the question', async ({ browser, fab }) => {
  const { page, answer, question, checkJump } = await home(browser, fab, { live: true });
  await page.goto('/#answer-' + shape);
  await checkJump(question);
  await page.goto('/ws/fab/intake/triage-box');
  await page.locator(`.waiting-on a[href="#answer-${shape}"]`).first().click();
  await checkJump(question);
  console.log('✔ Inbox and waiting-on jumps focus the question; Tab highlights only its control');
});

test('the reader keeps an answer through its scope and Back', async ({ browser, fab }) => {
  const { page, reader, question } = await home(browser, fab, { live: true });
  for (const boardClick of [true, false]) {
    await page.goto('/memory?' + (boardClick ? 'scope=' : 'note=') + encodeURIComponent(shape));
    if (boardClick) await question.locator('a[href^="#note="]').first().click();
    const pick = reader.getByRole('radio', {name:'A box per field'});
    const context = reader.getByLabel('Answer', {exact:true});
    await pick.check();
    await context.fill('Keep repo separate, please.');
    await reader.getByText('Open scope').click();
    await page.waitForURL('**/notes?*');
    await reader.waitFor({state:'detached'});
    await question.waitFor();
    await page.goBack();
    await reader.locator('a:focus').filter({hasText:'Open scope'}).waitFor();
    await expect(context).toHaveValue('Keep repo separate, please.');
    await expect(pick).toBeChecked();
  }
  console.log('✔ Memory reader → scope → Back keeps context and choice from board and deep link');
});

test('an answer survives arrivals, reorders and removals', async ({ browser, fab }) => {
  const { page, open, tab, row, pane, answer, send, waitCount, writes, question, refresh } = await home(browser, fab);
  const {needs, otherQuestions} = await (await page.request.get('/v1/needs')).json();
  const selected = otherQuestions.find(n => n.id === id);
  const other = needs.find(n => n.note && n.id !== id);
  let waiting = [];
  let quiet = [selected, otherQuestions.find(n => n.id !== id)];
  await page.route('**/v1/needs', route => route.fulfill({ json: { needs: waiting, otherQuestions: quiet } }));
  await page.goto('/');
  await page.locator('.floor-lane').first().waitFor();
  await waitCount('Needs you', 0);
  await expect(page.locator('dialog')).toHaveCount(0);
  // Questions that hold up nothing active stay out of Needs you, but in reach.
  await open('Questions');
  await tab('Questions').and(page.locator('[aria-pressed=true]')).waitFor();
  await row.nth(1).waitFor();
  await answer.fill('Draft');
  waiting = [selected];
  quiet = [];
  await refresh();
  await tab('Needs you').getByText('1').waitFor();
  await tab('Needs you').click();
  await expect(answer).toHaveValue('Draft');
  waiting = [];
  quiet = [selected];
  await refresh();
  await tab('Needs you').getByText('0').waitFor();
  await expect(answer).toHaveValue('Draft');
  await expect(tab('Questions')).toHaveAttribute('aria-pressed', 'true');
  console.log('✔ quiet floor and stable draft across promotion and demotion');
  waiting = [selected];
  quiet = [];
  await page.reload();
  await page.locator(`.floor-need[data-need="${id}"]`).click();
  await pane.getByRole('radio', { name: 'West' }).check();
  await answer.fill('only');
  await answer.press('/');
  waiting = [other, selected];
  await refresh();
  await row.nth(1).filter({ hasText: 'Which region?' }).waitFor();
  await page.locator('.floor-need').nth(1).filter({ hasText: 'Which region?' }).waitFor();
  await expect(answer).toHaveValue('only/');
  await expect(pane.getByRole('radio', { name: 'West' })).toBeChecked();
  assert(await answer.evaluate(el => el === document.activeElement));
  waiting = [selected, other];
  await refresh();
  await row.first().filter({ hasText: 'Which region?' }).waitFor();
  await expect(answer).toHaveValue('only/');
  await row.last().click();
  await pane.locator(`[data-note="${other.id}"]`).waitFor();
  await expect(answer).toHaveValue('');
  await row.first().click();
  await pane.locator(`[data-note="${id}"]`).waitFor();
  await expect(answer).toHaveValue('only/');
  const oldSend = await send.elementHandle();
  waiting = [other];
  await refresh();
  await pane.getByText(/No longer/).waitFor();
  await expect(send).toHaveCount(0);
  assert.equal(await oldSend.evaluate(el => el.isConnected), false);
  assert.deepEqual(writes, []);
  await page.keyboard.press('Escape');
  await page.locator('dialog').waitFor({ state: 'detached' });
  await page.locator(`.floor-need[data-need="${other.id}"]`).waitFor();
  console.log('✔ answer from the floor: arrival, reorder, switch, removal keep draft and radio with one question');
});

test('a changed question refuses a stale answer', async ({ browser, fab }) => {
  const { page, original, ask, read, row, pane, answer, send, question, refresh } = await home(browser, fab);
  // Change the note before SSE catches up. A stale form can't answer the new revision.
  await page.setViewportSize({width:390,height:844});
  await page.goto('/#answer-' + id);
  await page.locator('dialog .inbox-question').waitFor();
  await answer.fill('Stale');
  const revised = await ask('Which fallback region?');
  assert(revised.rev > original.rev);
  const rejected = page.waitForResponse(r => r.url().endsWith('/answer'));
  await send.click();
  assert.equal((await rejected).status(), 409);
  assert.equal((await read()).kind, 'QUESTION');
  await refresh();
  await pane.getByText(/No longer/).waitFor();
  await page.keyboard.press('Escape');
  await row.filter({ hasText: revised.text }).click();
  await expect(answer).toHaveValue('');
  await pane.getByRole('radio', { name: 'East' }).check();
  await answer.fill('For backups');
  await send.click();
  await pane.locator(`[data-answered="${id}"]`).waitFor();
  assert.equal((await read()).text, 'East\n\nFor backups');
  console.log('✔ phone deep link, revision conflict, reselect and real answer receipt');
});

test('an indirect wait keeps the answer on a phone', async ({ browser, fab }) => {
  const { page, open, pane, answer, reader, question, closeDetail, failedDetail, checkJump } = await home(browser, fab);
  await page.setViewportSize({width:390,height:844});
  // Navigate a real indirect wait while drafting on the phone.
  await page.route('**/v1/notes/' + encodeURIComponent(shape), unavailable, {times:1});
  await page.goto('/#answer-' + shape);
  await closeDetail.waitFor();
  await checkJump(question);
  const header = await closeDetail.boundingBox();
  assert(header.height >= 44 && header.width >= 44);
  const choice = pane.getByRole('radio', {name:'A box per field'});
  await choice.check();
  await answer.fill('Still deciding');
  const editor = await answer.elementHandle();
  await failedDetail.getByRole('button', {name:'Retry'}).click();
  await pane.getByText('History & evidence').waitFor();
  await expect(failedDetail).toHaveCount(0);
  assert(await editor.evaluate(el => el.isConnected));
  await expect(choice).toBeChecked();
  await expect(answer).toHaveValue('Still deciding');
  await pane.getByText('1 more indirectly').click();
  const downstream = pane.locator('.indirect .dependency');
  await downstream.focus();
  const waitTop = await downstream.evaluate(el => el.closest('dialog').scrollTop);
  assert(waitTop > 0);
  assert.equal((await closeDetail.boundingBox()).y, header.y);
  await downstream.press('Enter');
  await reader.getByText(/Waiting on/).waitFor();
  await page.goBack();
  await pane.locator('.indirect[open] .dependency:focus').waitFor();
  assert.equal(await downstream.evaluate(el => el.closest('dialog').scrollTop), waitTop);
  await expect(choice).toBeChecked();
  await expect(answer).toHaveValue('Still deciding');
  await pane.getByText('History & evidence').click();
  await pane.getByText('Link to revision').click();
  await reader.getByText('pinned').waitFor();
  await expect(reader.getByText('Send answer')).toHaveCount(0);
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await expect(choice).toBeChecked();
  console.log('✔ phone question → indirect wait and pin → preserved selection and draft');
});

test('Ready details retry on their own', async ({ browser, fab }) => {
  const { page, open, row, pane, card, question, closeDetail, failedDetail } = await home(browser, fab);
  for (const name of ['refunds', 'totals']) {
    const res = await page.request.post('/v1/notes', { data: { id: 'atlas/' + name, kind: 'TASK', text: 'Export ' + name } });
    assert(res.ok(), await res.text());
  }
  await page.setViewportSize({width:390,height:844});
  await page.goto('/');
  await page.locator('[data-shortcut="Ready"]').click();
  await row.first().click();
  const disclosure = pane.getByText('History & evidence');
  await disclosure.waitFor();
  const readyTop = (await pane.locator('.ready-card').boundingBox()).y;
  await disclosure.press('Enter');
  await pane.getByText('Link to revision').waitFor();
  assert.equal((await pane.locator('.ready-card').boundingBox()).y, readyTop);
  await closeDetail.click();
  await row.first().waitFor();
  console.log('✔ phone close stays available and Ready history expands without moving the card');

  // The same local failure state belongs to Ready, not the next selection.
  await page.setViewportSize({width:1440,height:960});
  await page.goto('/');
  await page.route('**/v1/notes/*', unavailable, {times:1});
  await open('Ready');
  await failedDetail.waitFor();
  await row.first().click();
  await pane.getByText('History & evidence').waitFor();
  await expect(failedDetail).toHaveCount(0);
  const late = Promise.withResolvers();
  await page.route('**/v1/notes/*', route => { late.resolve(route); }, {times:1});
  await row.nth(1).click();
  const failed = await late.promise;
  await row.first().click();
  await pane.getByText('History & evidence').waitFor();
  await unavailable(failed);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  await expect(failedDetail).toHaveCount(0);
  console.log('✔ detail retry keeps the question draft; reselect retries Ready and ignores late failures');
});

test('a long question keeps its place and layout', async ({ browser, fab }) => {
  const { page, pane, answer, card, failedDetail, revise, refresh } = await home(browser, fab);
  // A refresh can replace the form before a click reaches Send. The
  // replacement's expected revision would pass the server's stale check.
  await page.setViewportSize({width:1440,height:960});
  await revise('Please consider this context. '.repeat(180) + 'Approve?');
  await page.route('**' + path, unavailable, {times:2});
  await page.goto('/#answer-' + id);
  await pane.getByRole('radio', {name:'No', exact:true}).check();
  await answer.fill('Needs work');
  const retryDetail = failedDetail.getByRole('button', {name:'Retry'});
  await retryDetail.hover();
  const position = () => pane.evaluate(el => el.scrollTop);
  const readingAt = await position();
  assert(readingAt > 300);
  for (const status of [503, 200]) {
    const response = page.waitForResponse(r => r.url().endsWith(path));
    await retryDetail.click();
    assert.equal((await response).status(), status);
    if (status === 200) await pane.getByText('History & evidence').waitFor();
    await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
    // Recovery may shorten the content when the error banner disappears.
    const end = await pane.evaluate(el => el.scrollHeight - el.clientHeight);
    assert.equal(await position(), Math.min(readingAt, end));
    await expect(answer).toHaveValue('Needs work');
    await expect(pane.getByRole('radio', {name:'No', exact:true})).toBeChecked();
  }
  console.log('✔ long desktop detail retains reading position and draft on failed and successful retry');
  const verbose = ['Keep each field separate, with defaults taken from the current scope',
    'Start with a single box. Ask for missing fields before proposing a workstream and let the owner adjust the defaults.'];
  const longChoice = await page.request.post('/v1/notes', {data:{id, kind:'QUESTION', text:'Which fields?',
    options:verbose, recommended:verbose[1]}});
  assert(longChoice.ok(), await longChoice.text());
  for (const [width, url, form] of [[390, '/#answer-' + id, pane], [1024, '/memory?scope=' + id, card]]) {
    await page.setViewportSize({width,height:844});
    await page.goto(url);
    await form.getByRole('radio', {name:/Start with/}).waitFor();
    await page.evaluate(() => document.fonts.ready);
    await form.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
    for (const label of await form.locator('.inbox-choices label').all()) {
      const radio = await label.locator('input').boundingBox();
      const copy = await label.locator('span').first().boundingBox();
      assert(radio.x + radio.width < copy.x && Math.abs(radio.y - copy.y) < 6);
    }
    const trash = await form.getByRole('button', {name:'Delete note…'}).boundingBox();
    const bounds = await form.boundingBox();
    assert(trash.width >= 44 && trash.height >= 44, JSON.stringify({width, trash}));
    assert(trash.x + trash.width > bounds.x + bounds.width - 24);
  }
  console.log('✔ wrapped answers stay beside their radios; Delete stays on the right with a touch target');
});

test('a replaced question needs a fresh choice', async ({ browser, fab }) => {
  const { page, answer, writes, reader, card, revise, refresh } = await home(browser, fab);
  await page.setViewportSize({width:1440,height:960});
  await revise('Approve this?');
  const board = '/memory?scope=' + id;
  for (const [url, form] of [[board, card], ['/scopes?scope=' + id, card], ['/memory?note=' + id, reader]]) {
    await page.goto(url);
    const submit = form.getByText('Send answer');
    const no = form.getByRole('radio', {name:'No', exact:true});
    const context = form.getByLabel('Answer', {exact:true});
    await no.check();
    await context.fill('Not yet');
    const refreshed = page.waitForResponse(r => r.url().includes(url.startsWith('/scopes') ? '/v1/needs' : '/v1/notes'));
    await refresh();
    await refreshed;
    await expect(no).toBeChecked();
    await expect(context).toHaveValue('Not yet');
    await submit.hover();
    const box = await submit.boundingBox();
    const before = writes.length;
    await revise('Approve ' + url + '?');
    await refresh();
    await form.getByText(/Question changed/).waitFor();
    await page.mouse.click(box.x + box.width/2, box.y + box.height/2);
    await expect(submit).toBeDisabled();
    await expect(form.getByRole('radio', {checked:true})).toHaveCount(0);
    await expect(context).toHaveValue('');
    await context.fill('New context');
    await expect(submit).toBeDisabled();
    await no.check();
    await form.getByText(/Question changed/).waitFor({state:'detached'});
    await expect(submit).toBeEnabled();
    assert.equal(writes.length, before);
  }
  await reader.getByText('Open scope').click();
  await page.waitForURL('**/notes?*');
  await card.getByRole('radio', {name:'No', checked:true}).waitFor();
  await revise('Changed while away?');
  await refresh();
  await card.getByText(/Question changed/).waitFor();
  await page.goBack();
  await reader.getByText(/Question changed/).waitFor();
  await expect(reader.getByRole('radio', {checked:true})).toHaveCount(0);
  await expect(reader.getByLabel('Answer', {exact:true})).toHaveValue('');
  await expect(reader.getByText('Send answer')).toBeDisabled();
  console.log('✔ replacement questions require fresh selection on Memory, Scopes and reader, even across visits');
});

test('receipts retire when a question reopens', async ({ browser, fab }) => {
  const { page, read, answer, card, revise, refresh } = await home(browser, fab);
  await page.setViewportSize({width:1440,height:960});
  await revise('Approve this?');
  const board = '/memory?scope=' + id;
  await page.goto(board);
  const receipt = page.locator(`[data-answered="${id}"]`);
  const submit = card.getByText('Send answer');
  await card.getByRole('radio', {name:'Other', exact:true}).check();
  await submit.click();
  await receipt.waitFor();
  assert.equal((await read()).text, 'Other');
  await revise('Approve again?');
  await refresh();
  await card.getByText('Approve again?').waitFor();
  await expect(receipt).toHaveCount(0);
  // Reverse the ordering: hold the receipt until after the reopen.
  const held = Promise.withResolvers();
  await page.route('**/notes/*/answer', async route => {
    held.resolve({route, response:await route.fetch()});
  }, {times:1});
  await card.getByRole('radio', {name:'Write my own answer'}).check();
  await card.getByLabel('Answer', {exact:true}).fill('Only tomorrow');
  await submit.click();
  const pending = await held.promise;
  assert.equal((await read()).text, 'Only tomorrow');
  await revise('Another revision?');
  await refresh();
  await card.getByText('Another revision?').waitFor();
  const delivered = page.waitForEvent('requestfinished', r => r === pending.route.request());
  await pending.route.fulfill({response:pending.response});
  await delivered;
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  await expect(receipt).toHaveCount(0);
  await expect(submit).toBeDisabled();
  console.log('✔ literal Other vs free text; Memory retires early and late receipts on reopen');
});

test("the factory's questions need an explicit action", async ({ browser, fab }) => {
  const { page, row, pane, answer, send, writes, card, question, checkJump, refresh, start } = await home(browser, fab);
  await page.setViewportSize({width:390,height:844});
  // Keep the actual form mounted while replacing its workstream, even
  // reusing Q-1. No feed until after Send.
  const ws = 'shop/region';
  const create = () => start({path:ws, title:'Region', repo:'sample/shop'});
  const first = await create();
  await page.goto('/#answer-' + first.id);
  const rerun = pane.getByRole('radio', {name:/Rerun/});
  await rerun.waitFor();
  await expect(send).toBeDisabled();
  await expect(pane.getByRole('radio', {name:'Other'})).toHaveCount(0);
  await rerun.check();
  await expect(answer).toHaveCount(0);
  const endpoint = '/v1/workstreams/' + encodeURIComponent(ws);
  const {preview} = await (await page.request.delete(endpoint + '?preview=1', {data:{}})).json();
  const deleted = await page.request.delete(endpoint, {data:{token:preview.token}});
  assert(deleted.ok(), await deleted.text());
  const next = await create();
  assert.equal(first.id, next.id);
  assert.notEqual(first.instance, next.instance);
  const stale = page.waitForResponse(r => r.url().endsWith('/answer'));
  await send.click();
  assert.equal((await stale).status(), 409);
  await refresh();
  await pane.getByText(/No longer/).waitFor();
  await page.keyboard.press('Escape');
  await row.locator(`text=${ws}`).click();
  const action = pane.getByRole('radio').first();
  await action.waitFor();
  await expect(send).toBeDisabled();
  await expect(pane.getByRole('radio', {checked:true})).toHaveCount(0);
  if (next.kind === 'failed') {
    const abandon = endpoint + '/abandon';
    const {token} = await (await page.request.get(abandon)).json();
    assert(token);
    const staleStop = await page.request.post(abandon, {data: {token, question:next.key, answer:'Abandon', expected:first.instance}});
    assert.equal(staleStop.status(), 409);
  }
  await action.check();
  const current = page.waitForResponse(r => r.url().endsWith('/answer'));
  await send.click();
  const recorded = (await (await current).json()).question;
  assert.equal(recorded.instance, next.instance);
  assert.equal(recorded.answer, next.options[0]);
  // The next jump reuses this fragment. Let the answer refresh remove
  // the old card before the browser can focus it instead of the fixture.
  await pane.locator('[data-q]').waitFor({state:'detached'});
  console.log('✔ factory action required; reused Q-1 rejects stale Send, resets choice and accepts fresh reply');

  // A gate-cap repair accepts guidance. Switching to delivery must not
  // silently attach that guidance or turn it into the selected action.
  const cap = { ...first, kind:'gate-cap', options:['Keep fixing','Mark ready anyway','Leave as draft','Abandon'] };
  await page.route('**/v1/needs', route => route.fulfill({json:{needs:[{kind:'question',id:cap.id,ws,question:cap}]}}));
  await page.route('**/v1/questions/*/answer', route => route.fulfill({json:{}}));
  await page.goto('/#answer-' + cap.id);
  await checkJump(pane.locator('[data-q]'));
  await pane.getByRole('radio',{name:/Keep fixing/}).check();
  await answer.fill('Focus on API compatibility');
  await pane.getByRole('radio',{name:/Mark ready anyway/}).check();
  await answer.waitFor({state:'detached'});
  const delivery = page.waitForRequest(r => r.url().endsWith('/answer'));
  await send.click();
  assert.equal((await delivery).postDataJSON().answer, cap.options[1]);
  // An uncertain dispatch requires an explicit choice even for Retry.
  // Changing the choice must not carry text or submit either action.
  const lost = { ...first, kind:'dispatch-lost', text:'Dispatch outcome unknown', recommended:'', options:['Retry','Abandon'] };
  await page.unroute('**/v1/needs');
  await page.route('**/v1/needs', route => route.fulfill({json:{needs:[{kind:'question',id:lost.id,ws,question:lost}]}}));
  await page.reload(); // same deep link, fresh instance of the form
  const retry = pane.getByRole('radio',{name:'Retry'});
  await retry.waitFor();
  const beforeRetry = writes.length;
  await expect(send).toBeDisabled();
  await expect(pane.getByRole('radio')).toHaveCount(2);
  await pane.getByRole('radio',{name:'Abandon'}).check();
  await retry.check();
  await expect(pane.locator('textarea')).toHaveCount(0);
  assert.equal(writes.length, beforeRetry);
  const replay = page.waitForRequest(r => r.url().endsWith('/answer'));
  await send.click();
  assert.deepEqual((await replay).postDataJSON(), {answer:'Retry', expected:lost.instance});
  console.log('✔ uncertain dispatch requires selection and Send with the exact instance and no guidance');
  // Taking on someone else's push is the same: options only, none chosen
  // for you. It is a decision of its own, not one of the folded retries.
  const accept = 'Review the current change';
  const pushed = { ...first, kind:'changed', text:'Changed since Gate: #42 (topic) moved from aaa to bbb', recommended:'', design:true, options:[accept,'Abandon'] };
  await page.unroute('**/v1/needs');
  // The workstream's page scopes its query.
  await page.route('**/v1/needs*', route => route.fulfill({json:{needs:[{kind:'question',id:pushed.id,ws,question:pushed}]}}));
  await page.reload();
  await pane.getByRole('radio',{name:accept}).waitFor();
  await expect(send).toBeDisabled();
  await expect(pane.locator('textarea, input[type=text]')).toHaveCount(0);
  await pane.getByRole('radio',{name:accept}).check();
  const consent = page.waitForRequest(r => r.url().endsWith('/answer'));
  await send.click();
  assert.deepEqual((await consent).postDataJSON(), {answer:accept, expected:pushed.instance});
  await page.goto('/ws/' + ws);
  const pushedCard = page.locator(`[data-q="${pushed.id}"]`);
  await pushedCard.getByText(accept, {exact:true}).waitFor();
  await expect(pushedCard.locator('input, textarea')).toHaveCount(0);
  await page.goto('/');
  await page.locator(`[data-need="${pushed.id}"]`).getByText('#42 (topic) moved').waitFor();
  await expect(page.locator('[data-retries]')).toHaveCount(0);
  console.log('✔ accepting a change is its own card, with exact options and no free text');
  await page.unroute('**/v1/questions/*/answer');
  await page.unroute('**/v1/needs*');
});

test('overlapping reads and a Ready prefill', async ({ browser, fab }) => {
  const { page, open, row, pane, floorCount, waitCount, refresh, start } = await home(browser, fab);
  const {needs} = await (await page.request.get('/v1/needs')).json();
  // All three reads overlap. Let the first through with newer requests
  // pending, then deliver the newest before its predecessor.
  await page.setViewportSize({width:844,height:390});
  const routes = {ready:[], workstreams:[], needs:[]};
  for (const [source, list] of Object.entries(routes)) {
    await page.route('**/v1/' + source, route => { list.push(route); });
  }
  await page.goto('/');
  for (let i = 1; i <= 3; i++) {
    if (i > 1) await refresh();
    for (let j = 0; j < 100 && Object.values(routes).some(rs => rs.length < i); j++) await page.waitForTimeout(20);
    assert(Object.values(routes).every(rs => rs.length === i));
  }
  const reply = async (index, size) => {
    await routes.ready[index].fulfill({json:{ ready:batch('task',size) }});
    await routes.workstreams[index].fulfill({json:{ workstreams:batch('done',size) }});
    await routes.needs[index].fulfill({json:{ needs:needs.slice(0,size) }});
    await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  };
  const allCounts = async n => {
    for (const q of ['Ready','Needs you','Done']) assert.equal(await floorCount(q), String(n));
  };
  await reply(0,1);
  await waitCount('Done', 1);
  await allCounts(1);
  await reply(2,3);
  await waitCount('Ready', 3);
  await reply(1,2);
  await allCounts(3);
  for (const source of Object.keys(routes)) await page.unroute('**/v1/' + source);
  console.log('✔ overlapping reads make progress independently without rolling back');

  await open('Ready');
  await row.last().click();
  const begin = pane.locator('[data-start="app/task-2"]');
  await begin.click();
  const brief = page.locator('[name=brief]');
  await brief.fill('Keep this draft');
  await begin.dispatchEvent('click'); // even an already queued event must not refill it
  await page.setViewportSize({width:390,height:844});
  await page.waitForFunction(() => !document.querySelector('.inbox-grid .inbox-pane'));
  await expect(brief).toHaveValue('Keep this draft');
  await brief.press('End');
  await brief.press('!');
  await page.setViewportSize({width:844,height:390});
  await begin.waitFor();
  await expect(brief).toHaveValue('Keep this draft!');
  await page.getByText('Cancel', {exact:true}).click();
  await begin.click();
  await expect(brief).toHaveValue('');
  console.log('✔ Ready prefill survives rotation and duplicate Start… until cancelled');
});

test('jumps scroll the queue, refreshes do not', async ({ browser, fab }) => {
  const { page, open, tab, row, pane, answer, question, refresh } = await home(browser, fab);
  // Same-page jumps may need to scroll in either direction. A feed
  // refresh, in contrast, must not scroll back to the selected question.
  const questions = Array.from({length:14}, (_,i) => {
    const id = 'example/q' + i;
    return {kind:'note',id,note:{id,text:`Ask ${i}?`}};
  });
  await page.route('**/v1/needs', route => route.fulfill({json:{needs:questions}}));
  await page.goto('/');
  await open('Needs you');
  await row.last().click();
  const jump = hash => page.goto('/#' + hash);
  const visibleRow = () => page.waitForFunction(() => {
    const row = document.querySelector('#inbox-selection').getBoundingClientRect();
    return row.top >= document.querySelector('#needs-you').getBoundingClientRect().bottom - 1 &&
      row.bottom <= document.querySelector('#inbox-list').getBoundingClientRect().bottom + 1;
  }).catch(async error => {
    // Seen once, unexplained: say where everything was.
    console.log('[inbox] row out of view:', await page.evaluate(() => JSON.stringify({
      at: location.href, focus: document.activeElement.outerHTML.slice(0, 120), scrollTop: document.querySelector('#inbox-list').scrollTop,
      ...Object.fromEntries(['inbox-selection', 'needs-you', 'inbox-list'].map(id => [id, document.getElementById(id)?.getBoundingClientRect()])),
      row: document.getElementById('inbox-selection')?.innerText,
    })));
    throw error;
  });
  for (const i of [0,12]) {
    await jump('answer-example/q' + i);
    await pane.locator(`[data-note="example/q${i}"]:focus`).waitFor();
    await visibleRow();
  }
  await page.setViewportSize({width:390,height:844});
  await page.getByRole('dialog', { name: 'Details' }).waitFor();
  await page.keyboard.press('Escape');
  await jump('needs-you');
  await row.first().locator('..').waitFor();
  await page.waitForFunction(() => document.querySelector('#inbox-list').scrollTop === 0);
  await visibleRow();
  await row.last().scrollIntoViewIfNeeded();
  const scroll = () => page.locator('#inbox-list').evaluate(el => el.scrollTop);
  const before = await scroll();
  assert(before > 0);
  questions.push({...questions[0], id:'example/extra', note:{id:'example/extra',text:'Extra?'}});
  await refresh();
  await tab('Needs you').getByText('15').waitFor();
  assert.equal(await scroll(), before);
  await page.unroute('**/v1/needs');
  console.log('✔ explicit answer and queue jumps reveal the row; live refresh preserves scroll');
});

test('focused links keep their destination', async ({ browser, fab }) => {
  const { page, waitCount, refresh } = await home(browser, fab);
  const pair = batch('done',2);
  await page.route('**/v1/workstreams', route => route.fulfill({json:{workstreams:pair}}));
  await page.setViewportSize({width:1280,height:800});
  for (const list of ['.floor-updates','.inbox-hits']) {
    await page.goto('/');
    await waitCount('Done', 2);
    if (list === '.inbox-hits') {
      await page.keyboard.press('/');
      await page.getByRole('searchbox').fill('done');
    }
    const link = page.locator(list + ' a').first();
    await link.focus();
    for (const i of [1,0]) {
      pair[i].updatedAt = ago(i + 1);
      await refresh();
      await link.filter({hasText:'done ' + i}).waitFor();
      assert.equal(await page.evaluate(() => document.activeElement.pathname), '/ws/app/done-0');
    }
    await page.keyboard.press('Enter');
    await page.waitForURL('/ws/app/done-0');
    pair[0].updatedAt = ago(30);
    pair[1].updatedAt = ago(31);
  }
  await page.unroute('**/v1/workstreams');
  console.log('✔ focused Latest and search links retain their destination through both reorder directions');
});

test('the floor at a busy scale', async ({ browser, fab }) => {
  const { page, open, tab, row, pane, floorCount, waitCount, card, question, refresh, start } = await home(browser, fab);
  // A day on the floor: every active title and both current verdicts at
  // once. Gate rounds and waits show on the cards themselves.
  const mins = m => new Date(Date.now() - m * 60000).toISOString();
  const flying = [
    { id:'atlas/uploads', title:'Resume interrupted uploads', phase:'build', updatedAt:mins(3), agents:[{handle:'b1', role:'builder', state:'RUNNING'}] },
    { id:'relay/logs', title:'Add a compact log view', phase:'build', updatedAt:mins(44), agents:[{handle:'b2', role:'builder', state:'RUNNING'}] },
    { id:'atlas/export', title:'Stream large CSV exports', phase:'build', updatedAt:mins(420), waitingOn:['atlas/export/split'] },
    { id:'moss/index', title:'Retry stale index reads', phase:'gate', updatedAt:mins(9), round:{build:2, gate:2}, agents:[{handle:'g1', role:'gate', state:'RUNNING'}] },
    { id:'atlas/conflicts', title:'Show sync conflicts inline', phase:'gate', updatedAt:mins(60), round:{build:1, gate:1}, agents:[{handle:'g2', role:'gate', state:'RUNNING'}] },
    { id:'atlas/tiles', title:'Cache map tiles offline', phase:'deliver', updatedAt:mins(24), round:{build:1, gate:1}, gates:[{round:1, verdict:'PASS'}],
      prs:[{repo:'sample/atlas', number:218, state:'OPEN', draft:true, url:'https://github.com/sample/atlas/pull/218'}] },
    { id:'relay/filters', title:'Pin filters in the sidebar', phase:'deliver', updatedAt:mins(1440), round:{build:3, gate:3}, gates:[{round:2, verdict:'PASS'}, {round:3, verdict:'BLOCK'}],
      prs:[{repo:'sample/relay', number:74, state:'OPEN', draft:true, url:'https://github.com/sample/relay/pull/74'}] },
  ];
  const ready = batch('task', 36).map(w => ({ ...w, at:w.createdAt, repos:['sample/app'] }));
  const failures = batch('failed', 12);
  let workstreams = [...flying, ...batch('done', 128), ...failures];
  const retries = failures.slice(0, 2).map((w, i) => ({kind:'question', id:'Q-1', ws:w.id, question:{instance:i + 1, id:'Q-1', ws:w.id, kind:'failed', text:'build failed', options:['Retry','Abandon']}}));
  let floorNeeds = [];
  await page.route('**/v1/needs', route => route.fulfill({ json: { needs: floorNeeds } }));
  await page.route('**/v1/ready', route => route.fulfill({ json: { ready } }));
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams } }));
  const inView = async (el, height) => {
    const b = await el.boundingBox();
    assert(b && b.y >= 0 && b.y + b.height <= height, `${await el.innerText()} at ${JSON.stringify(b)}`);
  };
  await page.goto('/');
  await waitCount('Done', 128);
  for (const w of flying) await inView(page.locator(`[data-card="${w.id}"] strong`), 800);
  await expect(page.locator('[data-card="atlas/tiles"] .floor-pr')).toHaveText('#218 · PASS', { useInnerText: true });
  await expect(page.locator('[data-card="relay/filters"] .floor-pr')).toHaveText('#74 · BLOCK', { useInnerText: true });
  for (const el of await page.locator('.floor-pr').all()) await inView(el, 800);
  await expect(page.locator('[data-card="moss/index"]')).toHaveText(/Reviewing · R2/, { useInnerText: true });
  await expect(page.locator('[data-card="atlas/export"]')).toHaveText(/Waiting for you/, { useInnerText: true });
  // A Failed card alone is not a decision; fab's explicit retry questions are.
  assert.equal(await floorCount('Needs you'), '0');
  await expect(page.locator('[data-retries]')).toHaveCount(0);
  floorNeeds = retries;
  await refresh();
  await waitCount('Needs you', 2);
  await page.locator('[data-retries]').getByText('2').waitFor();
  await page.locator('[data-retries]').click();
  await pane.locator('[data-q="Q-1"]').waitFor();
  await expect(tab('Needs you')).toHaveAttribute('aria-pressed', 'true');
  await page.keyboard.press('Escape');
  floorNeeds = [];
  console.log('✔ 3 Build, 2 Gate, 2 Deliver: every title and both current verdicts on one screen');

  // Grow Build, Ready and Done: every active row is on the page, which
  // scrolls as a whole. History stays a summary.
  workstreams = [...batch('done', 1280), ...failures, ...batch('build', 30)];
  Object.assign(workstreams[725], { id:'fab/notes/dogfood', title:'Restore backups', updatedAt:ago(21) });
  workstreams.at(-1).updatedAt = ago(0);
  for (const [width, height] of [[390,844],[1280,800]]) {
    await page.setViewportSize({width,height});
    await page.goto('/');
    await waitCount('Ready', 36);
    await waitCount('Done', 1280);
    await waitCount('Build', 30);
    assert.equal(await floorCount('Needs you'), '0');
    await expect.poll(() => cardIds(page)).toEqual(['app/build-29', ...batch('build', 29).map(w => w.id)]);
    const starts = page.locator('.floor-ready [data-start]');
    await expect(starts).toHaveCount(36);
    assert.deepEqual(await starts.evaluateAll(els => els.map(el => el.dataset.start)), ready.map(r => r.id));
    for (const lane of ['Gate', 'Deliver']) await page.getByText('Nothing in ' + lane).waitFor();
    await expect(page.locator('.floor-updates a')).toHaveCount(5);
    await expect(page.locator('.floor-updates a').first()).toHaveText(/build 29/, { useInnerText: true });
    await expect(page.locator('[data-latest]')).toHaveCount(2);
    for (const q of ['Needs you', 'Open PRs', 'Ready']) {
      const shortcut = page.locator(`[data-shortcut="${q}"]`);
      if (width < 1000) await inView(shortcut, height);
      else await expect(shortcut).toBeHidden();
    }
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    // No list hides rows in a scroll area of its own.
    assert.deepEqual(await page.locator('.floor-grid, .floor-grid :is(div, section, aside)').evaluateAll(els =>
      els.filter(el => /auto|scroll/.test(getComputedStyle(el).overflowY)).map(el => el.className)), []);
    await starts.last().scrollIntoViewIfNeeded();
    await inView(starts.last(), height);
    await page.keyboard.press('/');
    await page.getByRole('searchbox').fill('restore');
    const result = page.locator('.inbox-hits a');
    await expect(result).toHaveText(/21d ago/, { useInnerText: true });
    await result.click();
    await page.waitForURL('/ws/fab/notes/dogfood');
    await page.locator('.page-title-row').waitFor();
  }
  // Older work is a click away: the full Done list, scrolled to its end.
  await page.goto('/');
  await open('Done');
  await tab('Done').and(page.locator('[aria-pressed=true]')).waitFor();
  const oldest = row.filter({ hasText: 'done 1279' });
  await oldest.scrollIntoViewIfNeeded();
  await oldest.click();
  await pane.locator('[data-ws="app/done-1279"]').waitFor();
  await page.keyboard.press('Escape');
});

for (const [device, width, height] of [['desktop',1280,800], ['phone',390,844]]) {
  test(`all active work is within reach on a ${device}`, async ({ browser, fab }) => {
    const { page, read, pane, answer, send, writes, waitCount, refresh } = await home(browser, fab);
    await page.setViewportSize({width,height});
    // The oldest build is a real workstream and the last question a real
    // note: open one and answer the other straight from the floor.
    const older = { id:'fab/notes/dogfood', title:'Dogfood the notes', phase:'build', updatedAt:ago(90), createdAt:ago(91) };
    let workstreams = [...batch('build', 12), older, ...batch('gate', 5), ...batch('deliver', 4), ...batch('done', 8)];
    const {otherQuestions} = await (await page.request.get('/v1/needs')).json();
    const last = otherQuestions.find(n => n.id === id);
    const asks = Array.from({length:5}, (_, i) => ({ ...last, id:'app/ask-' + i, note:{ ...last.note, id:'app/ask-' + i, text:`Ask ${i}?` } }));
    const retries = batch('failed', 2).map((w, i) => ({kind:'question', id:'Q-1', ws:w.id, question:{instance:i + 1, id:'Q-1', ws:w.id, kind:'failed', text:'build failed', options:['Retry','Abandon']}}));
    const unrelated = { ...last, id:'app/someday', note:{ ...last.note, id:'app/someday', text:'Someday?' } };
    let needs = [asks[0], retries[0], ...asks.slice(1), retries[1], last];
    const ready = batch('task', 9).map(w => ({ ...w, at:w.createdAt, repos:['sample/app'] }));
    await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams } }));
    await page.route('**/v1/needs', route => route.fulfill({ json: { needs, otherQuestions: [unrelated] } }));
    await page.route('**/v1/ready', route => route.fulfill({ json: { ready } }));
    // Each lane holds its own phase, newest first, and its count agrees.
    const lanesMatch = async () => {
      for (const label of ['Build', 'Gate', 'Deliver']) {
        const ids = workstreams.filter(w => w.phase === label.toLowerCase())
          .sort((a, b) => b.updatedAt.localeCompare(a.updatedAt)).map(w => w.id);
        const lane = page.getByRole('region', { name: label, exact: true });
        await expect.poll(() => cardIds(lane)).toEqual(ids);
        await expect(lane.locator('.inbox-count')).toHaveText(String(ids.length));
      }
      const shown = await cardIds(page);
      assert.equal(new Set(shown).size, shown.length);
    };
    await page.goto('/');
    await lanesMatch();
    await waitCount('Needs you', 8);
    const needIds = () => page.locator('.floor-need').evaluateAll(els => els.map(el => el.dataset.need));
    await expect.poll(needIds).toEqual([...asks.map(n => n.id), id]);
    await expect(page.locator('[data-retries] .inbox-count')).toHaveText('2');

    // An older card opens from the floor, and Back returns to it.
    const card = page.locator(`[data-card="${older.id}"]`);
    await expect(card).not.toBeInViewport();
    await card.click();
    await page.waitForURL('/ws/' + older.id);
    await page.locator('.page-title-row').waitFor();
    await page.goBack();
    await expect(card).toBeFocused();
    await expect(card).toBeInViewport({ ratio: 1 });

    // It moves to the top under focus. The page stays where it is.
    const beside = page.locator('[data-card="app/build-11"]');
    await expect(beside).toBeInViewport();
    workstreams = workstreams.map(w => w.id === older.id ? { ...w, updatedAt: ago(0) } : w);
    await refresh();
    await lanesMatch();
    await expect(card).toBeFocused();
    await expect(beside).toBeInViewport();
    // Work moves on between lanes, finishes and arrives in one update.
    const moves = { 'app/build-2':'gate', 'app/build-9':'deliver', 'app/gate-4':'deliver', 'app/deliver-0':'done', 'app/done-3':'build' };
    workstreams = [...workstreams.map(w => moves[w.id] ? { ...w, phase: moves[w.id], updatedAt: ago(1) } : w),
      { id:'app/new', title:'New', phase:'build', updatedAt:ago(2), createdAt:ago(2) }];
    await refresh();
    await lanesMatch();

    // Start… on a later Ready row only fills the composer.
    await page.locator('.floor-ready [data-start="app/task-8"]').click();
    await expect(page.locator('[name=path]')).toHaveValue('app/task-8');
    await page.getByText('Cancel', {exact:true}).click();
    assert.deepEqual(writes, []);

    // The lowest-ranked question can be answered without going through the queue.
    await page.locator(`.floor-need[data-need="${id}"]`).click();
    await pane.getByRole('radio', { name: 'West' }).check();
    await answer.fill('For now');
    needs = needs.filter(n => n.id !== id);
    await send.click();
    await pane.locator(`[data-answered="${id}"]`).waitFor();
    assert.equal((await read()).text, 'West\n\nFor now');
    await waitCount('Needs you', 7);
    await expect.poll(needIds).toEqual(asks.map(n => n.id));
  });
}

test('Start… fills the composer, with a model per role', async ({ browser, fab }) => {
  const { page, open, writes, start } = await home(browser, fab);
  const ready = batch('task', 1).map(w => ({ ...w, at:w.createdAt, repos:['sample/app'] }));
  await page.route('**/v1/ready', route => route.fulfill({ json: { ready } }));
  await page.goto('/');
  // Start… only fills the composer; Start confirms.
  const unwritten = writes.length;
  await page.locator('.floor-ready [data-start="app/task-0"]').click();
  await expect(page.locator('[name=path]')).toHaveValue('app/task-0');
  await expect(page.locator('[name=repo]')).toHaveValue('sample/app');
  const build = page.locator('.composer [data-setting=build]');
  const trigger = build.locator('.model-trigger');
  const picker = page.getByRole('combobox', { name: 'Build model', exact: true });
  await trigger.click();
  const effort = page.getByRole('combobox', { name: 'Effort' });
  await effort.selectOption('none'); // legal even with the default model
  await picker.fill('claude-sonnet-5');
  const matches = page.locator('model-options [role=option]');
  const duplicate = matches.filter({ hasText: 'GitHub Copilot' }).first();
  await duplicate.waitFor();
  assert((await matches.first().innerText()).includes('Anthropic'));
  const index = await duplicate.evaluate(el => Array.from(el.parentNode.children).indexOf(el));
  for (let i = 0; i < index; i++) await picker.press('ArrowDown');
  await picker.press('Enter');
  await trigger.getByText(/GitHub Copilot/).waitFor();
  await trigger.click();
  assert.equal(await effort.inputValue(), ''); // Copilot lists no efforts for this ID
  await picker.fill('no-such-model');
  await page.getByText('No matching models').waitFor();
  await picker.press('Escape');
  await picker.waitFor({ state: 'detached' });
  await trigger.click();
  await picker.fill('anthropic claude-sonnet-5');
  await matches.first().click();
  await picker.waitFor({ state: 'detached' });
  await trigger.click();
  await effort.selectOption('high');
  // Escape in the menu leaves the form open.
  await effort.press('Escape');
  await picker.waitFor({ state: 'detached' });
  await build.getByText('Use default').click();
  await trigger.getByText('Default effort').waitFor();
  await build.getByText('Engine default').waitFor();
  assert.equal(writes.length, unwritten);
  await page.getByText('Cancel', {exact:true}).click();
});

// Spots above every dialog, even on a phone. Close at alternate ones: a
// second click at the same one within 600ms is half of a double-click.
const [left, release, press, right] = [60, 140, 220, 300].map(x => ({ x, y: 8 }));
const clickAt = (page, { x, y }) => page.mouse.click(x, y);
const drag = async (page, from, to) => {
  await page.mouse.move(from.x, from.y);
  await page.mouse.down();
  await page.mouse.move(to.x, to.y, { steps: 4 });
  await page.mouse.up();
  await painted(page);
};
const middle = async locator => {
  const { x, y, width, height } = await locator.boundingBox();
  return { x: x + width / 2, y: y + height / 2 };
};

test('a backdrop click closes each dialog and nothing less does', async ({ browser, fab }) => {
  const { page, card, reader } = await home(browser, fab);
  await page.goto('/');
  const button = name => page.getByRole('button', { name, exact: true });
  const dialogs = [
    ['All work', page.locator('[data-queue="Questions"]')],
    ['All workstreams', button('Find work')],
    ['New workstream', button('New workstream')],
    ['Notify workstreams', button('Notify workstreams')],
  ];
  const check = async (dialog, opener, outside) => {
    await dialog.waitFor();
    await dialog.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
    const box = await dialog.boundingBox();
    const padding = { x: box.x + 6, y: box.y + box.height / 2 };
    assert(await dialog.evaluate((el, { x, y }) => document.elementFromPoint(x, y) === el || el.matches('.reader'), padding));
    await clickAt(page, padding);
    await drag(page, padding, release);
    await drag(page, press, padding);
    await expect(dialog).toBeVisible();
    await clickAt(page, outside);
    await dialog.waitFor({ state: 'detached' });
    await expect(opener).toBeFocused();
  };
  for (const [i, [name, opener]] of dialogs.entries()) {
    await opener.click();
    await check(page.locator(`dialog[aria-label="${name}"]`), opener, i % 2 ? right : left);
  }
  await page.goto('/memory?scope=' + id);
  const link = card.getByRole('link', { name: 'Read note & history' });
  await link.click();
  await check(reader, link, left);

  // Following a citation adds a visit: the backdrop goes back one, as X does.
  await link.click();
  await reader.getByText('Link to revision').first().click();
  await reader.getByText('pinned').waitFor();
  await clickAt(page, right);
  await reader.getByText('pinned').waitFor({ state: 'detached' });
  await expect(reader).toBeVisible();
  await clickAt(page, left);
  await reader.waitFor({ state: 'detached' });
});

test('dragging out of a text field keeps the form', async ({ browser, fab }) => {
  const { page } = await home(browser, fab);
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream', exact: true }).click();
  const brief = page.locator('[name=brief]');
  await brief.fill('Export orders');
  await drag(page, await middle(brief), release);
  await expect(brief).toHaveValue('Export orders');

  await page.goto('/memory?scope=' + id);
  await page.getByRole('button', { name: 'Manage scope' }).click();
  await page.locator(`[data-delete="scope:${id}"]`).click();
  const modal = page.locator('.modal');
  const typed = modal.getByLabel('type the path to confirm');
  await typed.fill(id);
  await modal.evaluate(el => Promise.all(el.getAnimations().map(a => a.finished)));
  const field = await middle(typed);
  await drag(page, field, release);
  await expect(typed).toHaveValue(id);
  await drag(page, press, { x: field.x, y: field.y + 40 });
  await expect(typed).toHaveValue(id);
  await clickAt(page, right);
  await modal.waitFor({ state: 'detached' });
});

test('one backdrop click closes one phone dialog', async ({ browser, fab }) => {
  const { page, row } = await home(browser, fab);
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto('/#answer-' + id);
  const details = page.getByRole('dialog', { name: 'Details' });
  await details.waitFor();
  await doubleClick(page, left, () => details.waitFor({ state: 'detached' }));
  await expect(row.first()).toBeVisible();
  await clickAt(page, right);
  await expect(page.locator('dialog')).toHaveCount(0);
});

test('the backdrop closes an open model menu first, and never a pending Start', async ({ browser, fab }) => {
  const { page } = await home(browser, fab);
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream', exact: true }).click();
  const dialog = page.locator('dialog[aria-label="New workstream"]');
  const brief = page.locator('[name=brief]');
  await page.locator('[name=title]').fill('Export orders');
  await page.locator('[name=repo]').fill('sample/atlas');
  await brief.fill('Keep this draft');
  const trigger = page.locator('.composer [data-setting=build] .model-trigger');
  const menu = page.locator('model-menu');
  await trigger.click();
  await menu.waitFor();
  await doubleClick(page, left, () => menu.waitFor({ state: 'detached' }));
  await expect(brief).toHaveValue('Keep this draft');

  const held = Promise.withResolvers();
  await page.route('**/v1/workstreams', route => route.request().method() === 'POST' ? held.resolve(route) : route.continue());
  await dialog.getByRole('button', { name: 'Start', exact: true }).click();
  const request = await held.promise;
  await clickAt(page, right);
  await painted(page);
  await expect(dialog).toBeVisible();
  await expect(brief).toBeDisabled();
  await unavailable(request);
  await expect(brief).toBeEnabled();
  await expect(brief).toHaveValue('Keep this draft');
  await clickAt(page, left);
  await dialog.waitFor({ state: 'detached' });
  await page.getByRole('button', { name: 'New workstream', exact: true }).click();
  await expect(brief).toHaveValue('');
});

test('a double-click neither reaches past a dialog nor closes the one it opened', async ({ browser, fab }) => {
  const { page, card, reader } = await home(browser, fab);
  const search = page.locator('dialog[aria-label="All workstreams"]');
  await page.goto('/');
  const opener = await middle(page.locator('#find-work'));
  await doubleClick(page, opener, () => search.waitFor());
  await expect(search).toBeVisible();

  const board = '/memory?scope=' + id;
  for (const touch of [false, true]) {
    await page.goto(board);
    await card.getByRole('link', { name: 'Read note & history' }).click();
    await reader.waitFor();
    const under = page.locator('nav a').first();
    const spot = await middle(under);
    await doubleClick(page, spot, () => reader.waitFor({ state: 'detached' }), { touch });
    assert(await under.evaluate((el, { x, y }) => el.contains(document.elementFromPoint(x, y)), spot));
    await expect(card).toBeVisible();
    assert.equal(new URL(page.url()).searchParams.get('scope'), id);
  }
});

test("a workstream's models and effort", async ({ browser, fab }) => {
  const { start } = await home(browser, fab);
  // A quiet workstream, via the real API (not the large-history routes).
  const settings = await browser.newPage({ baseURL: fab });
  settings.setDefaultTimeout(8000);
  const checkout = 'shop/checkout';
  await start({path:checkout, title:'Checkout', repo:'sample/shop'});
  const modelURL = '/v1/workstreams/' + encodeURIComponent(checkout) + '/model';
  const explicit = { model: 'gpt-5', provider: 'openai', effort: 'high' };
  const models = build => ({ build, gate: {}, report: {} });
  const set = await settings.request.post(modelURL, { data: { expected: models({}), choice: models(explicit) } });
  assert(set.ok(), await set.text());
  await settings.goto('/ws/' + checkout);
  const edit = settings.getByRole('button', { name: /^Change models and effort/ });
  const panel = settings.locator('.workstream-model');
  const choose = panel.locator('[data-setting=build] .model-trigger');
  // The menu lies over Save and Cancel until it is closed.
  const closeMenu = async () => {
    await panel.locator('select').press('Escape');
    await panel.locator('select').waitFor({ state: 'detached' });
  };
  const save = async choice => {
    const response = settings.waitForResponse(r => r.url().endsWith(modelURL));
    await panel.getByText('Save', { exact: true }).click();
    const result = await response;
    assert(result.ok(), await result.text());
    assert.deepEqual(result.request().postDataJSON().choice, models(choice));
    await edit.waitFor();
  };
  await edit.click();
  await choose.getByText('OpenAI (explicit)').waitFor();
  await choose.click();
  await expect(panel.locator('select')).toHaveValue('high');
  await panel.locator('select').selectOption('low');
  await closeMenu();
  await save({ ...explicit, effort: 'low' });
  await settings.reload();
  await edit.click();
  await choose.click();
  await expect(panel.locator('select')).toHaveValue('low');
  await panel.getByRole('combobox', { name: 'Build model' }).fill('gpt-5');
  await panel.getByRole('option').filter({ has: settings.getByText('OpenAI', { exact: true }) })
    .filter({ hasText: /gpt-5 ·/ }).first().click();
  // Choosing a model guards what lay under it from a second tap (boot.js).
  await settings.waitForTimeout(650);
  await save({ model: 'gpt-5', effort: 'low' });
  await edit.click();
  await panel.getByText('Reset to engine defaults').click();
  await save({});
  await edit.filter({ hasText: 'Engine default' }).click();
  await choose.click();
  await panel.locator('select').selectOption('none');
  await closeMenu();
  await panel.getByText('Cancel').click();
  await edit.filter({ hasText: 'Engine default' }).waitFor();
  console.log('✔ effort-only save, explicit → inferred, defaults and Cancel');
});
