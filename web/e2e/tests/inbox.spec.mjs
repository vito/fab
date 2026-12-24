import assert from 'node:assert/strict';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '200ms' } });

test("Home's factory floor and its queues", async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  page.setDefaultTimeout(8000);
  const id = 'fab/intake/region';
  const ask = async text => {
    const res = await page.request.post('/v1/notes', { data: { id, kind: 'QUESTION', text, options: ['East', 'West'] } });
    assert(res.ok(), await res.text());
    return (await res.json()).note;
  };
  const original = await ask('Which region?');
  const path = '/v1/notes/' + encodeURIComponent(id);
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

  // Use the real filtered SSE feed: a blocker outside this workstream
  // sends needs.changed rather than a full workstream update.
  const blocker = 'fab/intake/repo-discovery';
  const rail = page.locator(`.need[data-note="${blocker}"]`);
  const live = page.locator('dialog.reader');
  const prerequisite = 'shipping/rates';
  const checkout = 'shop/checkout';
  const updateRates = async (text, status = 'OPEN') => {
    const res = await page.request.post('/v1/notes', {data:{id:prerequisite, kind:'TASK', text, status}});
    assert(res.ok(), await res.text());
  };
  await updateRates('Estimate shipping');
  const started = await page.request.post('/v1/workstreams', {data:{path:checkout, title:'Checkout', repo:'sample/shop',
    blockedBy:[blocker, prerequisite]}});
  assert(started.ok(), await started.text());
  // Start from a settled gate. Otherwise the question can land between
  // the initial Needs you read and the filtered SSE subscription.
  const deadline = Date.now() + 8000;
  for (;;) {
    const activity = await (await page.request.get('/v1/activity')).json();
    if (activity.some(event => event.id === checkout + ':Q-1')) break;
    assert(Date.now() < deadline, 'checkout did not reach the gate question');
    await page.waitForTimeout(100);
  }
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
  await live.getByText('Estimate shipping').waitFor();
  let taskReads = 0;
  await page.route(checkoutNote, route => { taskReads++; return route.continue(); });
  await updateRates('Estimate freight');
  await live.getByText('Estimate freight').waitFor();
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
  await live.waitFor({state:'detached'});
  await (await pendingTask.promise).continue();
  await rates.getByText('Estimate postage').waitFor();
  assert.equal(await live.count(), 0);
  console.log('✔ the live TASK reader shares one refresh with the rail and can close independently');
  await rates.press('Enter');
  await live.locator('.reader-bar').getByText(prerequisite).waitFor();
  await setBlocker('DROPPED');
  await dependency.waitFor({state:'detached'});
  await page.keyboard.press('Escape');
  await rates.and(page.locator(':focus')).waitFor();
  await setBlocker('OPEN');
  await dependency.waitFor();
  console.log('✔ Escape returns to the surviving blocker after a preceding row disappears');
  await rail.locator('a[href^="#note="]').first().click();
  await live.getByRole('radio', {name:'Always ask'}).check();
  await live.getByLabel('Answer', {exact:true}).fill('Old context');
  const changedBlocker = await page.request.post('/v1/notes', {data:{id:blocker, kind:'QUESTION', blocking:true,
    text:'Ask before looking up the repo?', options:['Always ask','Never'], recommended:'Never'}});
  assert(changedBlocker.ok(), await changedBlocker.text());
  await rail.getByText('Ask before looking up the repo?').waitFor();
  await live.locator('.history > .note-body').getByText('Ask before looking up the repo?').waitFor();
  await live.getByText(/Question changed/).waitFor();
  assert.equal(await live.getByRole('radio', {checked:true}).count(), 0);
  assert.equal(await live.getByLabel('Answer', {exact:true}).inputValue(), '');
  assert(await live.getByText('Send answer').isDisabled());
  await dependency.getByText('Ask before looking up the repo?').waitFor();
  console.log('✔ cross-scope revision reaches Needs you, Blocked by and reader over SSE and requires reselection');

  // The same filtered feed must not re-read a loaded immutable revision.
  await live.getByText('Link to revision').first().click();
  await live.getByText('pinned').waitFor();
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
  assert.equal(await dependency.count(), 0);
  assert(await rates.getByText('Calculate shipping costs').isVisible());
  assert.equal(await badge.getAttribute('title'), 'blocked on ' + prerequisite);
  await updateRates('Calculate shipping costs', 'DROPPED');
  await rates.waitFor({state:'detached'});
  assert.equal(await badge.count(), 0);
  assert.equal(await draft.inputValue(), 'Keep this draft');
  page.off('request', watch);
  assert.deepEqual(fullReads, []);
  console.log('✔ filtered events update TASK titles and retire blockers and badge without reloading the workstream');
  assert.equal(pinReads, 0);
  assert(await live.getByText('pinned').isVisible());
  await page.unroute('**' + pin);
  // Full feed events still resolve the citation at its new path or retire it.
  const {note:source} = await (await page.request.get('/v1/notes/elsewhere%2Fchoice')).json();
  await page.goto('/ws/fab/notes/dogfood#note=' + encodeURIComponent(source.citation));
  await live.getByText('pinned').waitFor();
  const moved = await page.request.post('/v1/scopes/elsewhere%2Fchoice/move', {data:{to:'elsewhere/moved'}});
  assert(moved.ok(), await moved.text());
  await live.locator('.reader-bar').getByText('elsewhere/moved').waitFor();
  const movedPath = '/v1/notes/elsewhere%2Fmoved';
  const plan = await (await page.request.delete(movedPath + '?preview=1', {data:{}})).json();
  const removed = await page.request.delete(movedPath, {data:{token:plan.preview.token}});
  assert(removed.ok(), await removed.text());
  await live.getByText('The cited revision or image is unavailable.').waitFor();
  console.log('✔ pinned evidence ignores unrelated needs changes but follows moves and deletion');

  const shape = 'fab/intake/triage-box/shape';
  const question = page.locator(`[id="answer-${shape}"]`);
  const checkJump = async card => {
    await card.and(page.locator(':focus')).waitFor();
    assert.equal(await card.evaluate(el => getComputedStyle(el).outlineStyle), 'none');
    await page.keyboard.press('Tab');
    await card.locator(':focus-visible').waitFor();
    assert.notEqual(await card.locator(':focus-visible').evaluate(el => getComputedStyle(el).outlineStyle), 'none');
    assert.equal(await card.evaluate(el => getComputedStyle(el).outlineStyle), 'none');
  };
  await page.goto('/#answer-' + shape);
  await checkJump(question);
  await page.goto('/ws/fab/intake/triage-box');
  await page.locator(`.waiting-on a[href="#answer-${shape}"]`).first().click();
  await checkJump(question);
  console.log('✔ Inbox and waiting-on jumps focus the question; Tab highlights only its control');

  for (const boardClick of [true, false]) {
    await page.goto('/memory?' + (boardClick ? 'scope=' : 'note=') + encodeURIComponent(shape));
    if (boardClick) await question.locator('a[href^="#note="]').first().click();
    const pick = live.getByRole('radio', {name:'A box per field'});
    const context = live.getByLabel('Answer', {exact:true});
    await pick.check();
    await context.fill('Keep repo separate, please.');
    await live.getByText('Open scope').click();
    await page.waitForURL('**/notes?*');
    await live.waitFor({state:'detached'});
    await question.waitFor();
    await page.goBack();
    await live.locator('a:focus').filter({hasText:'Open scope'}).waitFor();
    assert.equal(await context.inputValue(), 'Keep repo separate, please.');
    assert(await pick.isChecked());
  }
  console.log('✔ Memory reader → scope → Back keeps context and choice from board and deep link');

  // Control refresh boundaries without changing the questions or answer endpoint.
  await page.addInitScript(() => { window.EventSource = class extends EventTarget {
    constructor() { super(); window.feed = this; }
    close() {}
  }; });
  const refresh = () => page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  const {needs, otherQuestions} = await (await page.request.get('/v1/needs')).json();
  const selected = otherQuestions.find(n => n.id === id);
  const other = needs.find(n => n.note && n.id !== id);
  let waiting = [];
  let quiet = [selected, otherQuestions.find(n => n.id !== id)];
  await page.route('**/v1/needs', route => route.fulfill({ json: { needs: waiting, otherQuestions: quiet } }));
  await page.goto('/');
  await page.locator('.floor-lane').first().waitFor();
  await waitCount('Needs you', 0);
  assert.equal(await page.locator('dialog').count(), 0);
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
  assert.equal(await answer.inputValue(), 'Draft');
  waiting = [];
  quiet = [selected];
  await refresh();
  await tab('Needs you').getByText('0').waitFor();
  assert.equal(await answer.inputValue(), 'Draft');
  assert.equal(await tab('Questions').getAttribute('aria-pressed'), 'true');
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
  assert.equal(await answer.inputValue(), 'only/');
  assert(await pane.getByRole('radio', { name: 'West' }).isChecked());
  assert(await answer.evaluate(el => el === document.activeElement));
  waiting = [selected, other];
  await refresh();
  await row.first().filter({ hasText: 'Which region?' }).waitFor();
  assert.equal(await answer.inputValue(), 'only/');
  await row.last().click();
  await pane.locator(`[data-note="${other.id}"]`).waitFor();
  assert.equal(await answer.inputValue(), '');
  await row.first().click();
  await pane.locator(`[data-note="${id}"]`).waitFor();
  assert.equal(await answer.inputValue(), 'only/');
  const oldSend = await send.elementHandle();
  waiting = [other];
  await refresh();
  await pane.getByText(/No longer/).waitFor();
  assert.equal(await send.count(), 0);
  assert.equal(await oldSend.evaluate(el => el.isConnected), false);
  assert.deepEqual(writes, []);
  await page.keyboard.press('Escape');
  await page.locator('dialog').waitFor({ state: 'detached' });
  await page.locator(`.floor-need[data-need="${other.id}"]`).waitFor();
  console.log('✔ answer from the floor: arrival, reorder, switch, removal keep draft and radio with one question');

  // Change the note before SSE catches up. A stale form can't answer the new revision.
  await page.unroute('**/v1/needs');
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
  assert.equal(await answer.inputValue(), '');
  await pane.getByRole('radio', { name: 'East' }).check();
  await answer.fill('For backups');
  await send.click();
  await pane.locator(`[data-answered="${id}"]`).waitFor();
  assert.equal((await read()).text, 'East\n\nFor backups');
  console.log('✔ phone deep link, revision conflict, reselect and real answer receipt');

  // Navigate a real indirect wait while drafting on the phone.
  const unavailable = route => route.fulfill({status:503, json:{error:'Try later'}});
  await page.route('**/v1/notes/' + encodeURIComponent(shape), unavailable, {times:1});
  await page.goto('/#answer-' + shape);
  const closeDetail = page.getByRole('dialog', {name:'Details'}).getByRole('button', {name:'Close', exact:true});
  await closeDetail.waitFor();
  await checkJump(question);
  const header = await closeDetail.boundingBox();
  assert(header.height >= 44 && header.width >= 44);
  const choice = pane.getByRole('radio', {name:'A box per field'});
  await choice.check();
  await answer.fill('Still deciding');
  const failedDetail = pane.getByRole('alert').filter({hasText:'full waits unavailable'});
  const editor = await answer.elementHandle();
  await failedDetail.getByRole('button', {name:'Retry'}).click();
  await pane.getByText('History & evidence').waitFor();
  assert.equal(await failedDetail.count(), 0);
  assert(await editor.evaluate(el => el.isConnected));
  assert(await choice.isChecked());
  assert.equal(await answer.inputValue(), 'Still deciding');
  await pane.getByText('1 more indirectly').click();
  const downstream = pane.locator('.indirect .dependency');
  await downstream.focus();
  const waitTop = await downstream.evaluate(el => el.closest('dialog').scrollTop);
  assert(waitTop > 0);
  assert.equal((await closeDetail.boundingBox()).y, header.y);
  await downstream.press('Enter');
  const reader = page.locator('dialog.reader');
  await reader.getByText(/Waiting on/).waitFor();
  await page.goBack();
  await pane.locator('.indirect[open] .dependency:focus').waitFor();
  assert.equal(await downstream.evaluate(el => el.closest('dialog').scrollTop), waitTop);
  assert(await choice.isChecked());
  assert.equal(await answer.inputValue(), 'Still deciding');
  await pane.getByText('History & evidence').click();
  await pane.getByText('Link to revision').click();
  await reader.getByText('pinned').waitFor();
  assert.equal(await reader.getByText('Send answer').count(), 0);
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  assert(await choice.isChecked());
  console.log('✔ phone question → indirect wait and pin → preserved selection and draft');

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
  assert.equal(await failedDetail.count(), 0);
  const late = Promise.withResolvers();
  await page.route('**/v1/notes/*', route => { late.resolve(route); }, {times:1});
  await row.nth(1).click();
  const failed = await late.promise;
  await row.first().click();
  await pane.getByText('History & evidence').waitFor();
  await unavailable(failed);
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  assert.equal(await failedDetail.count(), 0);
  console.log('✔ detail retry keeps the question draft; reselect retries Ready and ignores late failures');

  // A refresh can replace the form before a click reaches Send. The
  // replacement's expected revision would pass the server's stale check.
  await page.setViewportSize({width:1440,height:960});
  const revise = async text => {
    const result = await page.request.post('/v1/notes', {data:{id, kind:'QUESTION', text,
      options:['Yes','No','Other'], recommended:'Yes'}});
    assert(result.ok(), await result.text());
  };
  const card = page.locator(`.need[data-note="${id}"]`);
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
    assert.equal(await answer.inputValue(), 'Needs work');
    assert(await pane.getByRole('radio', {name:'No', exact:true}).isChecked());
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
    assert(await no.isChecked());
    assert.equal(await context.inputValue(), 'Not yet');
    await submit.hover();
    const box = await submit.boundingBox();
    const before = writes.length;
    await revise('Approve ' + url + '?');
    await refresh();
    await form.getByText(/Question changed/).waitFor();
    await page.mouse.click(box.x + box.width/2, box.y + box.height/2);
    assert(await submit.isDisabled());
    assert.equal(await form.getByRole('radio', {checked:true}).count(), 0);
    assert.equal(await context.inputValue(), '');
    await context.fill('New context');
    assert(await submit.isDisabled());
    await no.check();
    await form.getByText(/Question changed/).waitFor({state:'detached'});
    assert(await submit.isEnabled());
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
  assert.equal(await reader.getByRole('radio', {checked:true}).count(), 0);
  assert.equal(await reader.getByLabel('Answer', {exact:true}).inputValue(), '');
  assert(await reader.getByText('Send answer').isDisabled());
  console.log('✔ replacement questions require fresh selection on Memory, Scopes and reader, even across visits');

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
  assert.equal(await receipt.count(), 0);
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
  const reloaded = page.waitForResponse(r => new URL(r.url()).pathname === '/v1/notes');
  await pending.route.fulfill({response:pending.response});
  await reloaded;
  await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
  assert.equal(await receipt.count(), 0);
  assert(await submit.isDisabled());
  console.log('✔ literal Other vs free text; Memory retires early and late receipts on reopen');
  await page.setViewportSize({width:390,height:844});

  // Keep the actual form mounted while replacing its workstream, even
  // reusing Q-1. No feed until after Send.
  const ws = 'shop/region';
  const create = async () => {
    const res = await page.request.post('/v1/workstreams', { data: {path:ws, title:'Region', repo:'sample/shop'} });
    assert(res.ok(), await res.text());
    for (let i = 0; i < 60; i++) {
      const {needs} = await (await page.request.get('/v1/needs')).json();
      const q = needs.find(n => n.ws === ws && n.question)?.question;
      if (q) return q;
      await page.waitForTimeout(100);
    }
    assert.fail('no gate question');
  };
  const first = await create();
  await page.goto('/#answer-' + first.id);
  const rerun = pane.getByRole('radio', {name:/Rerun/});
  await rerun.waitFor();
  assert(await send.isDisabled());
  assert.equal(await pane.getByRole('radio', {name:'Other'}).count(), 0);
  await rerun.check();
  assert.equal(await answer.count(), 0);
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
  assert(await send.isDisabled());
  assert.equal(await pane.getByRole('radio', {checked:true}).count(), 0);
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
  assert(await send.isDisabled());
  assert.equal(await pane.getByRole('radio').count(), 2);
  await pane.getByRole('radio',{name:'Abandon'}).check();
  await retry.check();
  assert.equal(await pane.locator('textarea').count(), 0);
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
  assert(await send.isDisabled());
  assert.equal(await pane.locator('textarea, input[type=text]').count(), 0);
  await pane.getByRole('radio',{name:accept}).check();
  const consent = page.waitForRequest(r => r.url().endsWith('/answer'));
  await send.click();
  assert.deepEqual((await consent).postDataJSON(), {answer:accept, expected:pushed.instance});
  await page.goto('/ws/' + ws);
  const pushedCard = page.locator(`[data-q="${pushed.id}"]`);
  await pushedCard.getByText(accept, {exact:true}).waitFor();
  assert.equal(await pushedCard.locator('input, textarea').count(), 0);
  await page.goto('/');
  await page.locator(`[data-need="${pushed.id}"]`).getByText('#42 (topic) moved').waitFor();
  assert.equal(await page.locator('[data-retries]').count(), 0);
  console.log('✔ accepting a change is its own card, with exact options and no free text');
  await page.unroute('**/v1/questions/*/answer');
  await page.unroute('**/v1/needs*');

  const ago = days => new Date(Date.now() - days * 86400000).toISOString();
  const batch = (phase, n) => Array.from({length:n}, (_, i) => ({
    id: `app/${phase}-${i}`, title: `${phase} ${i}`, phase, updatedAt: ago(30 + i), createdAt: ago(40 + i),
  }));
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
  const start = pane.locator('[data-start="app/task-2"]');
  await start.click();
  const brief = page.locator('[name=brief]');
  await brief.fill('Keep this draft');
  await start.dispatchEvent('click'); // even an already queued event must not refill it
  await page.setViewportSize({width:390,height:844});
  await page.waitForFunction(() => !document.querySelector('.inbox-grid .inbox-pane'));
  assert.equal(await brief.inputValue(), 'Keep this draft');
  await brief.press('End');
  await brief.press('!');
  await page.setViewportSize({width:844,height:390});
  await start.waitFor();
  assert.equal(await brief.inputValue(), 'Keep this draft!');
  await page.getByText('Cancel', {exact:true}).click();
  await start.click();
  assert.equal(await brief.inputValue(), '');
  console.log('✔ Ready prefill survives rotation and duplicate Start… until cancelled');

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
  assert.equal(await page.locator('[data-card="atlas/tiles"] .floor-pr').innerText(), '#218 · PASS');
  assert.equal(await page.locator('[data-card="relay/filters"] .floor-pr').innerText(), '#74 · BLOCK');
  for (const el of await page.locator('.floor-pr').all()) await inView(el, 800);
  assert.match(await page.locator('[data-card="moss/index"]').innerText(), /Reviewing · R2/);
  assert.match(await page.locator('[data-card="atlas/export"]').innerText(), /Waiting for you/);
  // A Failed card alone is not a decision; fab's explicit retry questions are.
  assert.equal(await floorCount('Needs you'), '0');
  assert.equal(await page.locator('[data-retries]').count(), 0);
  floorNeeds = retries;
  await refresh();
  await waitCount('Needs you', 2);
  await page.locator('[data-retries]').getByText('2').waitFor();
  await page.locator('[data-retries]').click();
  await pane.locator('[data-q="Q-1"]').waitFor();
  assert.equal(await tab('Needs you').getAttribute('aria-pressed'), 'true');
  await page.keyboard.press('Escape');
  floorNeeds = [];
  console.log('✔ 3 Build, 2 Gate, 2 Deliver: every title and both current verdicts on one screen');

  // Grow Build and Done: lanes stay three deep and Ready stays in reach.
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
    assert.equal(await page.locator('[data-queue="Build"] .floor-more').innerText(), '+27');
    assert.equal(await page.locator('[data-queue="Build"]').locator('..').locator('.floor-card').count(), 3);
    assert.match(await page.locator('.floor-updates a').first().innerText(), /build 29/);
    if (width < 1000) {
      for (const q of ['Needs you', 'Open PRs', 'Ready']) await inView(page.locator(`[data-shortcut="${q}"]`), height);
    } else {
      await inView(page.locator('.floor-ready [data-start]').first(), height);
      await inView(page.locator('.floor-updates a').first(), height);
    }
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    await page.keyboard.press('/');
    await page.getByRole('searchbox').fill('restore');
    const result = page.locator('.inbox-hits a');
    assert.match(await result.innerText(), /21d ago/);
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
  // Start… only fills the composer; Start confirms.
  const unwritten = writes.length;
  await page.locator('.floor-ready [data-start="app/task-0"]').click();
  assert.equal(await page.locator('[name=path]').inputValue(), 'app/task-0');
  assert.equal(await page.locator('[name=repo]').inputValue(), 'sample/app');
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
  await trigger.click();
  await picker.fill('anthropic claude-sonnet-5');
  await matches.first().click();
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
  console.log('✔ 1280 Done + 30 Build: lanes capped, Ready in reach, search, older work and Start…');

  // A quiet workstream, via the real API (not the large-history routes).
  const settings = await browser.newPage({ baseURL: fab });
  settings.setDefaultTimeout(8000);
  const modelURL = '/v1/workstreams/' + encodeURIComponent(checkout) + '/model';
  const explicit = { model: 'gpt-5', provider: 'openai', effort: 'high' };
  const models = build => ({ build, gate: {}, report: {} });
  const set = await settings.request.post(modelURL, { data: { expected: models({}), choice: models(explicit) } });
  assert(set.ok(), await set.text());
  await settings.goto('/ws/' + checkout);
  const edit = settings.getByRole('button', { name: /^Change models and effort/ });
  const panel = settings.locator('.workstream-model');
  const choose = panel.locator('[data-setting=build] .model-trigger');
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
  assert.equal(await panel.locator('select').inputValue(), 'high');
  await panel.locator('select').selectOption('low');
  await save({ ...explicit, effort: 'low' });
  await settings.reload();
  await edit.click();
  await choose.click();
  assert.equal(await panel.locator('select').inputValue(), 'low');
  await panel.getByRole('combobox', { name: 'Build model' }).fill('gpt-5');
  await panel.getByRole('option').filter({ has: settings.getByText('OpenAI', { exact: true }) })
    .filter({ hasText: /gpt-5 ·/ }).first().click();
  await settings.waitForTimeout(650); // boot.js swallows a second click this soon
  await save({ model: 'gpt-5', effort: 'low' });
  await edit.click();
  await panel.getByText('Reset to engine defaults').click();
  await save({});
  await edit.filter({ hasText: 'Engine default' }).click();
  await choose.click();
  await panel.locator('select').selectOption('none');
  await panel.getByText('Cancel').click();
  await edit.filter({ hasText: 'Engine default' }).waitFor();
  console.log('✔ effort-only save, explicit → inferred, defaults and Cancel');
});
