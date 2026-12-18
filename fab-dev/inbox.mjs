import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070' });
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
  const tab = name => page.locator(`[data-queue="${name}"]`);
  const row = page.locator('.inbox-row');
  const pane = page.locator('.inbox-pane');
  const answer = pane.getByLabel('Answer', { exact: true });
  const send = pane.getByText('Send answer');
  const writes = [];
  page.on('request', r => { if (r.method() === 'POST') writes.push(r.url()); });

  // Control refresh boundaries without changing the questions or answer endpoint.
  await page.addInitScript(() => { window.EventSource = class extends EventTarget {
    constructor() { super(); window.feed = this; }
    close() {}
  }; });
  const refresh = () => page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  const needs = (await (await page.request.get('/v1/needs')).json()).needs;
  const selected = needs.find(n => n.id === id);
  const other = needs.find(n => n.note && n.id !== id);
  let waiting = [selected];
  await page.route('**/v1/needs', route => route.fulfill({ json: { needs: waiting } }));
  await page.goto('/');
  await pane.getByRole('radio', { name: 'West' }).check();
  await answer.fill('only');
  await answer.press('/');
  waiting = [other, selected];
  await refresh();
  await row.nth(1).filter({ hasText: 'Which region?' }).waitFor();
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
  console.log('✔ arrival, reorder, switch, removal: draft and radio stay with one question');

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
  console.log('✔ factory action required; reused Q-1 rejects stale Send, resets choice and accepts fresh reply');

  // A gate-cap repair accepts guidance. Switching to delivery must not
  // silently attach that guidance or turn it into the selected action.
  const cap = { ...first, kind:'gate-cap', options:['Kick back once more','Accept risk and deliver a draft','Stop'] };
  await page.route('**/v1/needs', route => route.fulfill({json:{needs:[{kind:'question',id:cap.id,ws,question:cap}]}}));
  await page.route('**/v1/questions/*/answer', route => route.fulfill({json:{}}));
  await page.goto('/#answer-' + cap.id);
  await pane.getByRole('radio',{name:/Kick back/}).check();
  await answer.fill('Focus on API compatibility');
  await pane.getByRole('radio',{name:/Accept risk/}).check();
  await answer.waitFor({state:'detached'});
  const delivery = page.waitForRequest(r => r.url().endsWith('/answer'));
  await send.click();
  assert.equal((await delivery).postDataJSON().answer, cap.options[1]);
  await page.unroute('**/v1/questions/*/answer');
  await page.unroute('**/v1/needs');

  const ago = days => new Date(Date.now() - days * 86400000).toISOString();
  const batch = (phase, n) => Array.from({length:n}, (_, i) => ({
    id: `app/${phase}-${i}`, title: `${phase} ${i}`, phase, updatedAt: ago(30 + i), createdAt: ago(40 + i),
  }));
  const ready = batch('task', 36).map(w => ({ ...w, at:w.createdAt, repos:['sample/app'] }));
  const workstreams = [...batch('done', 1280), ...batch('failed', 12), ...batch('build', 30)];
  Object.assign(workstreams[725], { id:'fab/notes/dogfood', title:'Restore backups', updatedAt:ago(21) });
  workstreams.at(-1).updatedAt = ago(0);
  await page.route('**/v1/needs', route => route.fulfill({ json: { needs: [] } }));
  await page.route('**/v1/ready', route => route.fulfill({ json: { ready } }));
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams } }));
  for (const [width, height] of [[390,844],[1280,800]]) {
    await page.setViewportSize({width,height});
    await page.goto('/');
    await tab('Ready').getByText('36').waitFor();
    await row.first().filter({hasText:'task 0'}).waitFor();
    await tab('Done').getByText('1280').waitFor();
    assert.equal(await tab('Needs you').locator('.inbox-count').innerText(), '0');
    const latest = page.locator('.inbox-strip a').first();
    assert.match(await latest.innerText(), /build 29/);
    for (const el of [latest, tab('Ready')]) {
      const b = await el.boundingBox();
      assert(b.y >= 0 && b.y + b.height <= height);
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
  console.log('✔ 1280 Done + 30 Build: quiet arrival, latest, search and workstream route');
} finally {
  await browser.close();
}
