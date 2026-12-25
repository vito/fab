import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { quiet, test } from '../fixtures.mjs';

const A = 'atlas/import', B = 'atlas/export';
const path = id => `/v1/workstreams/${encodeURIComponent(id)}`;
const pr = id => `https://github.com/sample/atlas/pull/${id === A ? 11 : 22}`;
const report = id => `/r/${id}/report.html`;
const title = id => id === A ? 'Import orders' : 'Export orders';
const now = new Date().toISOString();
const detail = (id, heading = title(id)) => ({
  workstream: { id, title: heading, phase: 'deliver', repo: 'sample/atlas', base: 'main', createdAt: now },
  state: { prs: [{ title: heading, repo: 'sample/atlas', number: id === A ? 11 : 22, url: pr(id), state: 'OPEN', draft: true }] },
  reports: [{ name: 'report.html', url: report(id), at: now, final: true, previous: false }],
});
const notes = id => ({ notes: [{ id: `${id}/format`, text: `Format for ${id}`, kind: 'DECISION' }] });
const preview = (root, token, count, kind = 'workstream') => ({ preview: {
  kind, root, token, counts: { notes: count },
  workstreams: kind === 'workstream' ? [{ id: root, title: title(root), phase: 'deliver' }] : [],
  github: { checked: true, branches: [{ name: `fab/${root}/1-orders`, deletable: true }] },
} });

test('out-of-order workstream and deletion responses', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(6000);
  const unexpected = [];
  page.on('pageerror', e => unexpected.push(e.message));
  await quiet(page);
  // Keep real Elm requests, URL changes and feed debounce. Drive just the event
  // source and HTTP responses; no writes ever reach the demo.
  await page.addInitScript(() => {
    window.EventSource = class extends EventTarget {
      constructor(url) {
        super();
        window.feed = this;
        this.url = url;
        queueMicrotask(() => this.onopen());
      }
      close() {}
    };
    window.delivered = new Set();
    const send = XMLHttpRequest.prototype.send;
    XMLHttpRequest.prototype.send = function (...args) {
      this.addEventListener('loadend', () => {
        // Elm has handled load but hasn't painted the receipt yet. Insert the
        // next character synchronously, in the same browser task.
        const data = this.getResponseHeader('x-type-before-paint');
        if (data) {
          const input = document.querySelector('#steer input');
          input.value += data;
          input.dispatchEvent(new InputEvent('input', { bubbles: true, inputType: 'insertText', data }));
        }
        window.delivered.add(this.getResponseHeader('x-response'));
      });
      return send.apply(this, args);
    };
  });
  const pending = new Map();
  await page.route('**/v1/**', route => {
    const request = route.request();
    const { pathname, search, searchParams } = new URL(request.url());
    const key = `${request.method()} ${pathname}${search}`;
    if (pending.has(key)) {
      pending.get(key)(route);
      pending.delete(key);
      return;
    }
    if (request.method() !== 'GET') {
      unexpected.push(key);
      return route.abort();
    }
    const id = searchParams.get('scope');
    const note = { id: `${id}/review`, text: `Review ${id}?`, kind: 'QUESTION', status: 'OPEN', createdAt: now };
    const data = {
      [path(A)]: detail(A), [path(B)]: detail(B), '/v1/notes': notes(id),
      '/v1/needs': { needs: [{ kind: 'note', note }] }, '/v1/prompt-queues': { queues: [] },
      '/v1/conversations': { conversations: [] }, '/v1/scopes': { scopes: [{ path: A }, { path: B }] },
      '/v1/workstreams': { workstreams: [] },
    };
    return route.fulfill({ json: data[pathname] ?? {} });
  });

  // Match the actual method and escaped target before releasing anything.
  let seq = 0;
  async function hold(key, trigger = () => {}, body) {
    const { promise, resolve, reject } = Promise.withResolvers();
    pending.set(key, resolve);
    const timer = setTimeout(() => reject(new Error(`Missing ${key}; unexpected: ${unexpected}`)), 6000);
    const [route] = await Promise.all([promise, trigger()]).finally(() => clearTimeout(timer));
    if (body) assert.deepEqual(route.request().postDataJSON(), body);
    return async (json, status = 200, typeBeforePaint) => {
      const tag = String(++seq);
      const headers = { 'x-response': tag };
      if (typeBeforePaint) headers['x-type-before-paint'] = typeBeforePaint;
      await route.fulfill({ json, status, headers });
      // Wait for this XHR and Elm's paint before checking that nothing changed.
      await page.waitForFunction(t => window.delivered.has(t), tag);
      await page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));
    };
  }
  const navigate = url => page.evaluate(url => {
    history.pushState(null, '', url);
    dispatchEvent(new PopStateEvent('popstate'));
  }, url);
  const visit = id => navigate(`/ws/${id}`);
  const refresh = () => page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  const steer = page.locator('#steer input');
  const menu = async action => {
    await page.getByLabel('more', { exact: true }).click();
    await page.locator(`#${action}`).click();
  };
  const send = async text => {
    await steer.fill(text);
    await steer.press('Enter');
  };
  const heading = text => page.getByRole('heading', { name: text, exact: true }).waitFor();
  async function checkB(expected = title(B)) {
    assert.equal(new URL(page.url()).pathname, `/ws/${B}`);
    await expect(page.locator('h1')).toHaveText(expected, { useInnerText: true });
    await expect(page.getByRole('link', { name: 'Final report · open in new tab' })).toHaveAttribute('href', report(B));
    await expect(page.locator('.page-head a[href*="/pull/"]')).toHaveAttribute('href', pr(B));
    await expect(page.locator('.rail a[href*="/pull/"]')).toHaveAttribute('href', pr(B));
    await expect(page.locator('.note-line')).toHaveAttribute('title', `Format for ${B}`);
    await expect(page.locator('.need-text')).toHaveText(`Review ${B}?`, { useInnerText: true });
  }
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}.png` });
  };

  const first = await hold(`GET ${path(A)}`, () => page.goto(`/ws/${A}`, { waitUntil: 'domcontentloaded' }));
  await visit(B);
  await heading(title(B));
  await first(detail(A));
  await checkB();
  console.log('✔ late initial detail cannot change heading or PR/report targets');

  const oldSteer = await hold(`POST ${path(B)}/steer`, () => send('First draft'), { text: 'First draft' });
  const oldTick = await hold(`POST ${path(B)}/tick`, () => menu('tick'), {});
  const oldRead = await hold(`GET ${path(B)}`, refresh);
  await visit(A);
  await heading(title(A));
  const lateNotes = await hold(`GET /v1/notes?scope=${encodeURIComponent(A)}`, refresh);
  const lateDetail = await hold(`GET ${path(A)}`, refresh);
  await visit(B);
  await heading(title(B));
  await steer.fill('Keep this edit');
  await lateDetail(detail(A));
  await lateNotes(notes(A));
  await oldRead({ error: 'gone' }, 404);
  await oldSteer({});
  await oldTick({ error: 'previous tick' }, 500);
  await checkB();
  await expect(steer).toHaveValue('Keep this edit');
  await expect(page.locator('main')).not.toHaveText(/previous tick|Sent to the factory/, { useInnerText: true });
  console.log('✔ live reads, 404, steer success and tick failure across visits, including B → A → B');

  const staleError = await hold(`GET ${path(B)}`, refresh);
  const stale = await hold(`GET ${path(B)}`, refresh);
  const fresh = await hold(`GET ${path(B)}`, refresh);
  await fresh(detail(B, 'Export orders (updated)'));
  await stale(detail(B));
  await staleError({ error: 'gone' }, 404);
  await checkB('Export orders (updated)');
  await expect(steer).toHaveValue('Keep this edit');
  const bad = await hold(`GET ${path(B)}`, refresh);
  await bad(detail(A));
  await checkB('Export orders (updated)');

  const submit = text => hold(`POST ${path(B)}/steer`, () => send(text), { text });
  const receipt = page.locator('#steer .hint');
  async function keepTyping(message) {
    await expect(steer).toHaveValue('Next dra');
    await expect(receipt).toBeVisible();
    await expect(receipt).toHaveText(message, { useInnerText: true });
    await steer.pressSequentially('ft');
    await expect(steer).toHaveValue('Next draft');
    await expect(receipt).toHaveText(message, { useInnerText: true });
  }
  const desktop = page.viewportSize();
  const phone = width => page.setViewportSize({ width, height: 740 });
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await page.evaluate(() => document.fonts.ready);
  const widths = new Map();
  for (const width of [320, 360]) {
    await phone(width);
    widths.set(width, (await steer.boundingBox()).width);
  }
  const failed = await submit('First instruction');
  await steer.fill('Next dr');
  const error = 'The runner is shutting down. Please try again after the runner restarts.';
  await failed({ error }, 503, 'a');
  await keepTyping(error);
  for (const [width, before] of widths) {
    await phone(width);
    const input = await steer.boundingBox();
    const status = await receipt.boundingBox();
    assert(input.width >= 140 && input.width >= before - 1, `${width}px: input ${before} → ${input.width}`);
    assert(status.y >= input.y + input.height && status.x + status.width <= width);
    assert(await receipt.evaluate(el => el.scrollWidth <= el.clientWidth));
  }
  await shot('steer-error');
  await page.setViewportSize(desktop);
  await page.emulateMedia({ colorScheme: 'light' });

  const sent = await submit('Send this');
  await steer.fill('Next dr');
  await expect(receipt).toHaveText('Sending…', { useInnerText: true });
  const afterSend = await hold(`GET ${path(B)}`, () => sent({}, 200, 'a'));
  await afterSend(detail(B, 'Export orders (steered)'));
  await checkB('Export orders (steered)');
  await keepTyping('Sent to the factory.');
  await shot('steer-success');
  await page.getByRole('button', { name: 'Dismiss Steer status' }).click();
  await receipt.waitFor({ state: 'hidden' });
  await expect(steer).toHaveValue('Next draft');

  // No input after this response: a later keystroke mustn't be what restores the draft.
  const silent = await submit('Send again');
  await steer.fill('Keep this draft');
  const afterQuiet = await hold(`GET ${path(B)}`, () => silent({}));
  await afterQuiet(detail(B, 'Export orders (steered)'));
  await expect(steer).toHaveValue('Keep this draft');
  await expect(receipt).toHaveText('Sent to the factory.', { useInnerText: true });

  const superseded = await submit('Earlier instruction');
  const latestSend = await submit('Later instruction');
  await latestSend({ error: 'Later instruction failed' }, 500);
  await superseded({});
  await expect(receipt).toHaveText('Later instruction failed', { useInnerText: true });
  await expect(steer).toHaveValue('Later instruction');
  await checkB('Export orders (steered)');
  const retry = await submit('Later instruction');
  const afterRetry = await hold(`GET ${path(B)}`, () => retry({}));
  await afterRetry(detail(B, 'Export orders (retried)'));
  await expect(steer).toHaveValue('');
  await expect(receipt).toHaveText('Sent to the factory.', { useInnerText: true });
  console.log('✔ Steer acknowledges edits on success and failure, refreshes on success and ignores superseded submissions');

  const tick = await hold(`POST ${path(B)}/tick`, () => menu('tick'), {});
  await tick({});
  await heading(title(B));
  await checkB();
  await shot('workstream-light');
  console.log('✔ latest live refresh wins, wrong payload rejected, new edit survives and Tick reloads');

  // Keep one more refresh outstanding at every paint, including initial load.
  // The rail and the transcript can lag behind detail independently.
  const agent = { handle: 'builder-1', ws: B, role: 'builder', state: 'RUNNING' };
  const blocker = 'atlas/format';
  const blockers = n => [
    { id: blocker, kind: 'TASK', title: `Blocker ${n}` },
    ...(n === 5 ? [{ id: 'atlas/temporary', kind: 'TASK', title: 'Temporary wait' }] : []),
  ];
  const liveDetail = n => ({ ...detail(B, `Export ${n}`), agents: [agent],
    task: { id: B, blockedBy: [blocker, 'atlas/question'], blockedOn: blockers(n).map(b => b.id) } });
  const transcript = n => ({ agent, messages: [{ role: 'assistant', blocks: [{ kind: 'TEXT', text: `Message ${n}` }] }] });
  const agentRead = `GET /v1/agents/${agent.handle}`;
  const loadBlocker = async (release, n) => {
    const respond = await hold(`GET /v1/notes/${encodeURIComponent(B)}`, () => release(liveDetail(n)));
    return () => respond({ note: { id: B, kind: 'TASK' }, blockers: blockers(n) });
  };
  const initial = await hold(`GET ${path(B)}`, () => visit(B));
  const nextRead = await hold(`GET ${path(B)}`, refresh);
  const initialBlocker = await loadBlocker(initial, 0);
  await heading('Export 0');
  const nextBlocker = await loadBlocker(nextRead, 1);
  await nextBlocker();
  await heading('Export 1');
  const toggle = page.locator(`[data-transcript="${agent.handle}"]`);
  const beforeClose = await hold(agentRead, () => toggle.click());
  await toggle.click();
  const reopened = await hold(agentRead, () => toggle.click());
  await beforeClose(transcript('closed'));
  await expect(page.locator('.msg-body')).toHaveCount(0);
  await reopened(transcript(1));
  await steer.fill('Draft through live updates');

  async function liveRead(n) {
    const [ws, ns, needs, queues, messages] = await Promise.all([
      hold(`GET ${path(B)}`),
      hold(`GET /v1/notes?scope=${encodeURIComponent(B)}`),
      hold(`GET /v1/needs?scope=${encodeURIComponent(B)}`),
      hold('GET /v1/prompt-queues'),
      hold(agentRead),
      refresh(),
    ]);
    return {
      detail: () => loadBlocker(ws, n),
      async rest() {
        await ns({ notes: [{ id: `${B}/format`, text: `Format ${n}`, kind: 'DECISION' }] });
        await needs({ needs: [{ kind: 'note', note: { id: `${B}/review`, text: `Review ${n}?`, kind: 'QUESTION', status: 'OPEN' } }] });
        await queues({ queues: [{ ws: B, state: `Queue ${n}` }] });
        await messages(transcript(n));
      },
    };
  }
  async function checkLive(n) {
    await expect(page.locator('h1')).toHaveText(`Export ${n}`, { useInnerText: true });
    await expect(page.locator('.note-line')).toHaveAttribute('title', `Format ${n}`);
    await expect(page.locator('.need-text')).toHaveText(`Review ${n}?`, { useInnerText: true });
    assert((await page.locator('details.more .kv').textContent()).includes(`Queue ${n}`));
    await expect(page.locator('.msg-body')).toHaveText(`Message ${n}`, { useInnerText: true });
    await expect(page.getByText(`Blocker ${n}`, { exact: true })).toHaveCount(1);
    await expect(steer).toHaveValue('Draft through live updates');
  }
  let older = await liveRead(2);
  for (const n of [2, 3, 4]) {
    const newer = await liveRead(n + 1);
    const finishBlocker = await older.detail();
    await older.rest();
    await finishBlocker();
    await checkLive(n);
    older = newer;
  }
  const olderBlocker = await older.detail();
  await expect(page.locator('.rail .dependency')).toHaveCount(2);
  const newest = await liveRead(6);
  const newestBlocker = await newest.detail();
  // New detail must not invalidate the previous blocker while its own is pending.
  await olderBlocker();
  await expect(page.getByText('Blocker 5', { exact: true })).toHaveCount(1);
  await expect(page.locator('.rail .dependency')).toHaveCount(1);
  await expect(page.locator('.page-head [title^="blocked on "]')).toHaveAttribute('title', 'blocked on ' + blocker);
  await newest.rest();
  await newestBlocker();
  await older.rest();
  await initialBlocker();
  await checkLive(6);
  await shot('live-refresh');

  // A successful Needs read can refresh wording, never membership. Try
  // both response orders and a delayed Need after a newer TASK snapshot.
  const filtered = async () => {
    const [task, needs] = await Promise.all([
      hold(`GET /v1/notes/${encodeURIComponent(B)}`),
      hold(`GET /v1/needs?scope=${encodeURIComponent(B)}`),
      page.evaluate(() => window.feed.dispatchEvent(new Event('needs.changed'))),
    ]);
    return {task, needs};
  };
  const blockingQuestion = {id:'atlas/question', kind:'QUESTION', status:'OPEN'};
  const ask = text => ({needs:[{kind:'note', note:{...blockingQuestion, text}}]});
  const taskSnapshot = title => ({note:{id:B, kind:'TASK'}, blockers:[...blockers(6), {...blockingQuestion, title}]});
  const added = await filtered();
  await added.task(taskSnapshot('Original?'));
  await added.needs(ask('Original?'));
  const revised = await filtered();
  await revised.task({error:'Unavailable'}, 503);
  await revised.needs(ask('Revised?'));
  const dependencies = page.locator('.rail .dependency');
  await expect(dependencies.getByText('Revised?')).toHaveCount(1);
  await expect(dependencies.getByText('Blocker 6')).toHaveCount(1);
  const slow = await filtered();
  await slow.needs(ask('Again?'));
  await slow.task({error:'Unavailable'}, 503);
  await expect(dependencies.getByText('Again?')).toHaveCount(1);
  const late = await filtered();
  const currentTask = await filtered();
  await currentTask.task(taskSnapshot('Latest?'));
  await late.needs(ask('Older?'));
  await late.task(taskSnapshot('Older?'));
  await expect(dependencies.getByText('Latest?')).toHaveCount(1);
  await currentTask.needs(ask('Latest?'));
  console.log('✔ independent question summaries survive a failed TASK read without overwriting newer titles');
  await visit(B);
  await heading(title(B));
  await page.locator('.need-text').waitFor();
  await checkB();
  console.log('✔ overlapping reads progress independently; reversed responses and a closed transcript cannot roll them back');

  const dialog = page.getByRole('dialog');
  const close = () => dialog.getByLabel('close', { exact: true }).click();
  const confirm = dialog.locator('[data-confirm-delete]');
  const typed = dialog.getByLabel('type the path to confirm');
  const open = () => hold(`DELETE ${path(B)}?preview=1`, () => menu('delete'), {});
  const noteId = `${B}/review`;
  const notePath = `/v1/notes/${encodeURIComponent(noteId)}`;
  const openNote = () => hold(`DELETE ${notePath}?preview=1`, () => page.getByTitle('delete this note: a preview first').click(), {});
  const token = (token, deleteBranches = false) => ({ token, closeDraftPRs: false, deleteBranches });
  const delayed = await open();
  await close();
  const current = await openNote();
  await current(preview(noteId, 'note', 1, 'note'));
  await delayed(preview(B, 'wrong', 16));
  await expect(dialog).toHaveAttribute('aria-label', `delete note ${noteId}`);
  await expect(dialog).toHaveText(/1 note\./, { useInnerText: true });
  await expect(typed).toHaveCount(0);
  const deleted = await hold(`DELETE ${notePath}`, () => confirm.click(), token('note'));
  await close();
  const earlier = await open();
  await close();
  const latest = await open();
  await earlier(preview(B, 'earlier', 2));
  await expect(confirm).toHaveCount(0);
  await latest(preview(B, 'latest', 3));
  await deleted({ result: {} });
  await expect(dialog).toHaveAttribute('aria-label', `delete workstream ${B}`);
  await expect(dialog).toHaveText(/3 notes/, { useInnerText: true });
  await typed.fill(A);
  await expect(confirm).toBeDisabled();
  await typed.fill(B);
  const branches = dialog.locator('[data-opt="deleteBranches"]');
  await branches.check();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('preview-dark');
  console.log('✔ delayed workstream preview cannot turn note confirmation into workstream deletion; same-target reopen and late completion');

  const refused = await hold(`DELETE ${path(B)}`, () => confirm.click(), token('latest', true));
  await refused(preview(B, 'changed', 4), 409);
  await expect(dialog).toHaveText(/4 notes/, { useInnerText: true });
  await expect(typed).toHaveValue('');
  await expect(branches).not.toBeChecked();
  await expect(confirm).toBeDisabled();
  await typed.fill(B);
  const retried = await hold(`DELETE ${path(B)}`, () => confirm.click(), token('changed'));
  await retried(preview(B, 'wrong-kind', 1, 'note'), 409);
  await expect(confirm).toHaveCount(0);
  await close();
  const wrong = await open();
  await wrong(preview(A, 'wrong-root', 5));
  await expect(confirm).toHaveCount(0);
  await close();
  await page.getByLabel('colour scheme', { exact: true }).click();
  await page.locator('button[title="gruvbox-dark-hard"]').click();
  await checkB();
  await shot('workstream-gruvbox');
  console.log('✔ fresh confirmation and token on 409, wrong root/kind fail closed');

  // Scopes keeps the page model on history navigation. An old error must
  // not displace a new dialog there either.
  const scopePath = id => `/v1/scopes/${encodeURIComponent(id)}`;
  const openScope = id => hold(`DELETE ${scopePath(id)}?preview=1`, () => page.locator(`[data-delete="scope:${id}"]`).click(), {});
  await navigate(`/scopes?scope=${A}`);
  await page.getByRole('button', {name:'Manage scope'}).click();
  const oldScope = await openScope(A);
  await navigate(`/scopes?scope=${B}`);
  await dialog.waitFor({ state: 'hidden' });
  await page.getByRole('button', {name:'Manage scope'}).click();
  const newScope = await openScope(B);
  await newScope(preview(B, 'scope', 6, 'scope'));
  await oldScope({ error: 'old scope' }, 500);
  await expect(dialog).toHaveAttribute('aria-label', `delete scope ${B}`);
  await expect(dialog).toHaveText(/6 notes/, { useInnerText: true });
  await typed.fill(B);
  const done = await hold(`DELETE ${scopePath(B)}`, () => confirm.click(), token('scope'));
  await done({ result: { deleted: { counts: { notes: 6 } } } });
  await dialog.getByText('Done', { exact: true }).click();
  await dialog.waitFor({ state: 'hidden' });
  assert.deepEqual(unexpected, []);
  console.log('✔ scope selection change, late preview error and successful confirmation; only expected writes');

  // A busy feed shouldn't invalidate every inventory before it arrives.
  // Keep the second read pending across scope changes and Back, too.
  await visit(B);
  await heading(title(B));
  let inventories = 0;
  page.on('request', req => { if (req.url().endsWith('/v1/notes')) inventories++; });
  const [firstQueue, firstInventory] = await Promise.all([
    hold('GET /v1/ready'), hold('GET /v1/notes', () => navigate('/notes?flat=1')),
  ]);
  await firstQueue({ready:[]});
  const refreshQueues = await hold('GET /v1/ready', refresh);
  await refreshQueues({ready:[]});
  assert.equal(inventories, 1);
  const trailing = await hold('GET /v1/notes', () => firstInventory(notes(A)));
  const folder = page.getByTitle(`Explore ${A}`, {exact:true});
  await folder.press('Enter');
  await page.locator(`.selected[data-scope="${A}"]`).waitFor();
  await page.goBack();
  await folder.and(page.locator(':focus')).waitFor();
  await trailing(notes(B));
  await page.getByTitle(`Explore ${B}`, {exact:true}).waitFor();
  assert.equal(inventories, 2);
  await expect(folder).toHaveCount(0);
  assert.deepEqual(unexpected, []);
  console.log('✔ Notes makes progress during refresh and reuses pending inventory across navigation');

  // A feed refresh isn't a new visit. Never lose the active form or the
  // last known Ready links on failure, even while a retry is in flight.
  const inbox = id => `/notes?scope=${id}&panel=inbox`;
  const queues = (id, trigger) => Promise.all([
    hold(`GET /v1/needs?scope=${encodeURIComponent(id)}`),
    hold(`GET /v1/ready?scope=${encodeURIComponent(id)}`, trigger),
  ]);
  const question = { id:`${A}/check`, kind:'QUESTION', status:'OPEN', rev:1, text:'Which?', options:['One','Two'] };
  const snapshot = { needs:[{ kind:'note', note:question }] };
  const prerequisite = { ready:[{ id:B, title:'Before import', brief:'Export first' }] };
  const [loadNeeds, loadReady] = await queues(A, () => navigate(inbox(A)));
  await loadNeeds(snapshot);
  await loadReady(prerequisite);
  const pick = page.getByRole('radio', {name:'Two'});
  const draft = page.locator('.notes-panel textarea');
  const outside = page.locator(`[data-start="${B}"]`);
  await pick.check();
  await draft.fill('Keep this context');
  const original = await draft.elementHandle();
  const checkForm = async () => {
    assert(await original.evaluate(el => el === document.activeElement));
    await expect(pick).toBeChecked();
    await expect(draft).toHaveValue('Keep this context');
    await expect(outside).toHaveCount(1);
    await expect(page.locator('.all-clear')).toHaveCount(0);
  };
  const fail = reply => reply({error:'offline'}, 503);
  await Promise.all((await queues(A, refresh)).map(fail));
  await checkForm();
  const [retryNeeds, retryReady] = await queues(A, refresh);
  const warnings = page.locator('.notes .banner-error');
  await expect(warnings.filter({hasText:'out of date'})).toHaveCount(2);
  await checkForm();
  await retryNeeds(snapshot);
  await expect(warnings).toHaveText(/Ready/, { useInnerText: true });
  await retryReady(prerequisite);
  await expect(warnings).toHaveCount(0);
  await checkForm();

  // A newer revision still invalidates an old pick under a stale queue.
  const [inventory, failedNeeds] = await Promise.all([
    hold('GET /v1/notes'), hold(`GET /v1/needs?scope=${encodeURIComponent(A)}`, refresh),
  ]);
  await fail(failedNeeds);
  await inventory({notes:[{...question, rev:2}]});
  await expect(draft).toHaveCount(0);
  await expect(page.locator('.notes-panel')).toHaveText(/newer revision/, { useInnerText: true });
  await Promise.all((await queues(B, () => navigate(inbox(B)))).map(fail));
  await expect(warnings.filter({hasText:'unavailable'})).toHaveCount(2);
  await expect(page.locator('.notes-panel .need, .notes-panel .all-clear, .notes-panel [data-start]')).toHaveCount(0);
  const [emptyNeeds, emptyReady] = await queues(B, refresh);
  await emptyNeeds({needs:[]});
  await emptyReady({ready:[]});
  await page.locator('.notes-panel .all-clear').waitFor();
  await expect(warnings).toHaveCount(0);
  assert.deepEqual(unexpected, []);
  console.log('✔ scoped queues distinguish failure from empty, preserve focus through retry and respect revisions');
});
