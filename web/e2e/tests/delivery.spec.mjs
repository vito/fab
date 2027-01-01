import assert from 'node:assert/strict';
import { randomUUID } from 'node:crypto';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// Delivery fixtures seeded by fab-dev/testdata/delivery_test.go. Held, so the
// demo's own workstreams don't move ahead of them on Home, and a builder is at
// work until the test stops it.
test.use({ demo: { held: true, settle: '200ms', seed: 'delivery', manual: true } });

test('Gate activity shows the checkpointed attempt, history only recorded rounds', async ({ browser, fab }) => {
  const home = await browser.newPage({ baseURL: fab });
  const detail = await browser.newPage({ baseURL: fab });
  const states = home.locator('[data-card="charts"] .floor-states');
  const gate = detail.locator('.stepper .step').filter({ hasText: 'Gate' });
  const history = detail.locator('.rounds .round');
  const check = async (activity, displayed, recorded) => {
    await states.waitFor();
    await gate.waitFor();
    assert.deepEqual([await states.textContent(), await gate.locator('.step-round').allTextContents()],
      [activity, displayed ? [`round ${displayed}`] : []]);
    await expect(history).toHaveCount(recorded);
    if (recorded) await expect(history.first().locator('summary b')).toHaveText(`Round ${recorded}`);
  };
  const reload = () => Promise.all([home.reload(), detail.reload()]);
  for (const page of [home, detail]) {
    page.setDefaultTimeout(8000);
    await page.addInitScript(() => {
      window.EventSource = class extends EventSource {
        constructor(url) { super(url); window.feed = this; }
      };
    });
  }
  // Both pages read the real seeded checkpoint through their respective APIs.
  await Promise.all([home.goto('/'), detail.goto('/ws/charts')]);
  await check('Reviewing · R12', 12, 11);
  await expect(history.first()).toHaveText(/BLOCK/, { useInnerText: true });
  const d = await (await detail.request.get('/v1/workstreams/charts')).json();
  const list = await (await home.request.get('/v1/workstreams')).json();
  const w = list.workstreams.find(w => w.id === 'charts');
  assert.equal(w.round.gate, 11);
  assert.equal(w.gateWork, undefined);

  // Replay the handoff, including the gap with no running seats.
  await home.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams: [w] } }));
  await detail.route('**/v1/workstreams/charts', route => route.fulfill({ json: d }));
  const refresh = () => Promise.all([home, detail].map(page =>
    page.evaluate(() => window.feed.dispatchEvent(new Event('transition')))));
  d.agents = w.agents = [];
  d.state.gateWork.agents = [];
  await refresh();
  await states.getByText('Review pending · R12').waitFor();
  await detail.getByText('No agents yet.').waitFor();
  await check('Review pending · R12', 12, 11);
  d.agents = w.agents = [{ handle: 'editor', role: 'gate', name: 'r12/editor', state: 'RUNNING' }];
  d.state.gateWork.agents = [{ handle: 'editor', waiting: true }];
  await refresh();
  await states.getByText('Reviewing · R12').waitFor();
  await detail.getByText('r12/editor').first().waitFor();
  await check('Reviewing · R12', 12, 11);
  await reload();
  await check('Reviewing · R12', 12, 11);

  // An interrupted review returns to Build without consuming an attempt.
  d.state.gateWork = null;
  w.hasGateWork = false;
  d.workstream.phase = w.phase = 'build';
  await reload();
  await check('Builder working · R4', 11, 11);

  // A saved BLOCK can leave Gate highlighted, with the old agent still listed.
  d.workstream.phase = w.phase = 'gate';
  d.state.round.gate = w.round.gate = 12;
  d.state.gates.push({ round: 12, verdict: 'BLOCK' });
  w.openQuestions = 1;
  await reload();
  await check('Waiting for you · R12', 12, 12);

  // No review number before the first checkpoint, or after a skipped review.
  d.state.round.gate = w.round.gate = 0;
  d.state.gates = w.gates = [];
  w.openQuestions = 0;
  d.agents = w.agents = [];
  await reload();
  await check('Review pending', 0, 0);
  d.state.gateWork = { run: 'first', agents: [{ handle: 'finder', waiting: true }] };
  w.hasGateWork = true;
  d.agents = w.agents = [{ handle: 'finder', role: 'gate', state: 'RUNNING' }];
  await reload();
  await check('Reviewing · R1', 1, 0);
  d.agents = w.agents = [];
  delete d.state.gateWork;
  delete w.hasGateWork;
  d.workstream.phase = w.phase = 'deliver';
  d.state.publication = w.publication = 'No code changes';
  await reload();
  await check('Opening PRs', 0, 0);
});

test('a chain GitHub has not stacked is named before anyone merges it', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  const d = await (await page.request.get('/v1/workstreams/charts')).json();
  const w = (await (await page.request.get('/v1/workstreams')).json()).workstreams.find(w => w.id === 'charts');
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams: [w] } }));
  await page.route('**/v1/workstreams/charts', route => route.fulfill({ json: d }));
  const prs = [{ repo: 'sample/atlas', branch: 'charts', base: 'totals', number: 32, state: 'OPEN', url: 'https://github.com/sample/atlas/pull/32' }];
  d.state.prs = w.prs = prs;
  d.workstream.phase = w.phase = 'deliver';
  d.state.stackLink = { status: 'unlinked', chain: [31, 32], base: 'main', why: '#31 is already in another stack.' };
  const notice = page.locator('.unstacked');
  const open = async stack => {
    d.state.stack = w.stack = stack;
    await page.goto('/ws/charts');
    await page.locator('.rail a.chip').first().waitFor();
  };
  await open('linked');
  await expect(notice).toHaveCount(0);
  await open('unlinked');
  await expect(notice).toContainText('#31 → #32 on main');
  await expect(notice).toContainText('#31 is already in another stack.');
  await open('unsupported');
  await expect(notice).toContainText('This repository has no GitHub stacks.');
  await page.goto('/');
  await page.locator('[data-queue="Deliver"]').click();
  await expect(page.locator('[data-ws="charts"]')).toContainText('Not stacked');
});

test('live delivery submissions and a demo stack through draft creation', async ({ browser, fab, clock, screens }) => {
  const page = await browser.newPage({ baseURL: fab, timezoneId: 'UTC', viewport: { width: 1320, height: 960 } });
  const visit = path => page.goto(path, {waitUntil:'domcontentloaded'});
  page.setDefaultTimeout(10000);
  const post = async (path, data) => {
    const res = await page.request.post(path, { data });
    assert(res.ok(), await res.text());
  };
  const checkStepperEnd = async () => {
    const gap = await page.locator('.stepper').evaluate(bar => {
      const style = getComputedStyle(bar);
      const end = bar.getBoundingClientRect().right - parseFloat(style.borderRightWidth) - parseFloat(style.paddingRight);
      return end - bar.querySelector('.step:last-child .step-label').getBoundingClientRect().right;
    });
    assert(Math.abs(gap) < 1, `Unexpected space after final step: ${gap}px`);
  };
  const shots = async name => {
    for (const colorScheme of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.evaluate(() => document.fonts.ready);
      await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
    }
  };
  // Replay the direct finish projection. Unlike the demo stack below,
  // this workstream never had a review round or a pull request.
  const direct = await (await page.request.get('/v1/workstreams/orders')).json();
  direct.workstream.phase = direct.state.workstream.phase = 'done';
  direct.state.resultEvidence = ['note:9@2', 'note:10@2:image:1'];
  direct.state.report = {round: 0, status: 'done'};
  const result = (name, text) => ({ id: 'orders/' + name, kind: 'RESULT', rev: 2, text });
  const lead = result('published', '**Gross sales** match the CSV.\n\nCheck the ledger for refunds.');
  const rows = [lead, result('one', 'First check\n\n**March** matches.'), result('two', 'Second check\n\nApril matches.'),
    {id:'orders/child',kind:'TASK'}, result('child/output','Another task')];
  rows[1].images = [{id:'demo',caption:'CSV totals'}];
  rows[2].images = [{id:'demo',caption:'April totals'}];
  direct.task = {id:'orders',kind:'TASK', evidence:direct.state.resultEvidence, links:[
    {id:rows[1].id,ref:'note:9@2',rev:2}, {id:rows[2].id,ref:'note:10@2:image:1',rev:2,image:1},
  ]};
  direct.reports = [{name: 'report.html', url: '/report.html', at: direct.workstream.updatedAt,
    final: true, previous: false, result: lead}];
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(url) { super(url); window.feed = this; }
    };
  });
  let loads = 0;
  await page.route('**/report.html', route => {
    loads++;
    return route.fulfill({contentType:'text/html',body:'<details><summary>Figures</summary>Report only</details>'});
  });
  await page.route('**/v1/images/demo', route => route.fulfill({contentType:'image/svg+xml',body:'<svg xmlns="http://www.w3.org/2000/svg"/>'}));
  await page.route('**/v1/notes?scope=orders', route => route.fulfill({json:{notes:rows}}));
  await page.route('**/v1/workstreams/orders', route => route.fulfill({json:direct}));
  const finished = structuredClone(direct);
  rows[1].updatedAt = '2026-01-01T00:00:00Z';
  rows[2].updatedAt = '2026-01-01T00:00:00Z';
  direct.workstream.phase = 'build';
  direct.state = {};
  direct.task = {id:'orders', kind:'TASK'};
  direct.reports = [];
  const refresh = () => page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  await visit('/ws/orders');
  await page.getByText('First check').waitFor();
  await expect(page.locator('.result-toggle')).toHaveCount(3);
  await expect(page.getByText('Stale')).toHaveCount(0);
  await page.locator('.steer-input').fill('Check May');
  direct.resultsSince = '2026-02-01T00:00:00Z';
  direct.reports = [{...finished.reports[0], previous:true}];
  await refresh();
  await page.locator('.result-report').getByText('Stale').waitFor();
  const stale = page.locator('.result-row').getByText('Stale');
  await stale.nth(1).waitFor();
  // A whole revision reaffirms the first result; an image alone doesn't
  // reaffirm the second result's conclusion.
  Object.assign(direct, finished, {resultsSince:direct.resultsSince});
  await refresh();
  await expect(page.getByRole('link', {name:'Final report · open in new tab'})).toHaveAttribute('href', '/report.html');
  await expect(stale).toHaveCount(1);
  await expect(page.locator('.result-row').nth(1).getByText('Stale')).toBeVisible();
  rows[2].updatedAt = '2026-03-01T00:00:00Z';
  rows[2].rev++;
  await refresh();
  await page.getByText('Stale').first().waitFor({state:'hidden'});
  await expect(page.locator('.steer-input')).toHaveValue('Check May');
  await expect(page.locator('.step-dot:visible')).toHaveCount(3);
  await expect(page.locator('.step-label')).toHaveText(['Intake','Build','Done']);
  await checkStepperEnd();
  await expect(page.locator('.rounds, a[href*="/pull/"]')).toHaveCount(0);
  await page.locator('.task-evidence .list-item').getByText('orders/one · rev 2').waitFor();
  await page.locator('.result-toggle').nth(1).waitFor();
  await expect(page.locator('.result-toggle')).toHaveCount(2);
  await expect(page.locator('.expanded-result, iframe, .result-row img')).toHaveCount(0);
  await page.getByText('Read full note').click();
  await page.getByText('Check the ledger for refunds.').waitFor();
  await page.getByText('Expand all notes').click();
  await page.locator('.expanded-result strong').getByText('March').waitFor();
  await page.locator('.expanded-result').getByText(/CSV totals/).waitFor();
  await page.getByText('Collapse all notes').click();
  for (const row of await page.locator('.result-toggle').all()) await row.click();
  assert.equal(loads, 0);
  await page.getByText('Show final report').click();
  const frame = page.frameLocator('.result-report iframe');
  await frame.locator('summary').press('Enter');
  await expect(frame.locator('details[open]')).toHaveCount(1);
  await expect(page.locator('iframe')).toHaveAttribute('sandbox', '');
  assert(!((await page.content()).includes('Report only')));
  rows[2].text += ' Updated in place.';
  await page.evaluate(() => window.feed.dispatchEvent(new Event('note.recorded')));
  await page.locator('.expanded-result').getByText(/Updated in place/).waitFor();
  await expect(page.locator('.expanded-result')).toHaveCount(2);
  await expect(frame.locator('details[open]')).toHaveCount(1);
  assert.equal(loads, 1);
  await page.getByText('Hide final report').click();
  await page.locator('#raw-toggle').click();
  await expect(page.locator('.steer-input')).toHaveValue('Check May');
  console.log('✔ private results, note comparison and open report through refresh');

  await page.setViewportSize({width:375,height:780});
  const paragraph = 'March sales match the export, excluding refunds. '.repeat(12).trim();
  rows[1].text = paragraph + '\n\nWithdrawn after checking April.';
  rows[1].status = 'DROPPED';
  rows[2].text = '## ' + paragraph + '\n\nStill current.';
  rows.push(result('three', 'Title\n===\n\nResults.'), result('four', paragraph + '\n---\n\nMore results.'));
  await page.reload({waitUntil:'domcontentloaded'});
  const withdrawn = page.locator('.result-row').first();
  const toggle = withdrawn.locator('.result-toggle');
  await toggle.getByText('Dropped').waitFor();
  await page.evaluate(() => document.fonts.ready);
  await expect(toggle.locator('.note-ref:has([aria-label="RESULT"])')).toHaveText('orders/one', { useInnerText: true });
  await expect(toggle.locator('.result-excerpt')).toHaveText(/March sales/, { useInnerText: true });
  assert((await toggle.boundingBox()).height < 130);
  const headings = page.locator('.result-toggle strong');
  const excerpts = page.locator('.result-toggle .result-excerpt');
  await expect(headings).toHaveText([paragraph, 'Title', paragraph]);
  assert.deepEqual((await excerpts.allTextContents()).slice(1), ['Still current.', 'Results.', 'More results.']);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await toggle.click();
  await withdrawn.getByText('Withdrawn after checking April.').waitFor();
  await expect(toggle.getByText('Dropped')).toBeVisible();
  await page.setViewportSize({width:1320,height:960});
  console.log('✔ dropped status, compact prose and explicit headings at 375px');

  // Real callbacks into a seeded, unsettled build. No navigation or reload.
  await visit('/ws/typo');
  await page.locator('#steer').waitFor();
  await page.waitForFunction(() => window.feed?.readyState === EventSource.OPEN);
  const note = {id:'typo/metrics/count', kind:'RESULT', text:'Count was 422'};
  const csv = 'count\n422\n';
  const manifest = {note, files:[{name:'study.csv', size:csv.length}]};
  await post(`/v1/note-uploads/${randomUUID()}`, Buffer.from(JSON.stringify(manifest) + '\n' + csv));
  await page.locator('.result-toggle').getByText(note.text).click();
  const download = await page.getByRole('link', {name:'Download study.csv'}).getAttribute('href');
  assert.match(download, /^\/v1\/note-files\/note:\d+@1\/1$/);
  assert.equal(await (await page.request.get(download)).text(), csv);
  // Creating a nearer TASK and revising its result must update the parent tab.
  await post('/v1/workstreams', {path:'typo/metrics', title:'Count orders', repo:'sample/atlas'});
  await page.locator('.rail .note-line').getByText(note.text).waitFor();
  await expect(page.locator('.result-row')).toHaveCount(0);
  await post('/v1/notes', {...note, text:'Count was actually 678'});
  await page.locator('.rail .note-line').getByText('Count was actually 678').waitFor();
  await expect(page.locator('.result-row')).toHaveCount(0);
  console.log('✔ revision download and live transfer of results to a child task');
  const submit = (id, data) => post(`/v1/workstreams/${id}/delivery/submit`, {
    token: `test-${id}`, attempt: '2:1', nonce: randomUUID(), ...data,
  });
  // A Build tool's observed PR reaches the live rail before settlement.
  const observed = {number:42,repo:'vito/fab',branch:'fab/typo/topic',base:'main',head:'h1',draft:true,state:'OPEN',url:'https://github.com/vito/fab/pull/42',title:'Early draft'};
  const receipt = {key:randomUUID(),kind:'open',actor:'operator',target:{branch:observed.branch}};
  await submit('typo', {receipt:{...receipt,key:randomUUID(),rejected:true}});
  await page.getByText('Open rejected', {exact:true}).waitFor();
  await expect(page.locator('.rail a.chip-draft')).toHaveCount(0);
  await submit('typo', {receipt});
  await submit('typo', {receipt:{...receipt,observed}});
  await page.locator('.rail a.chip-draft[href$="/pull/42"]').waitFor();
  await expect(page.getByText('Open started', {exact:true})).toBeVisible();
  await expect(page.getByText('Open confirmed', {exact:true})).toBeVisible();
  await page.getByText('Review pending').waitFor();
  await submit('typo', { answer: {round: 1, finding: 1, status:'FIXED', commit:'1234abc', note:'Updated the default'} });
  await page.locator('.round summary').click();
  await page.locator('.answer').getByText('Missing default').waitFor();
  await page.locator('.answer').getByText('Updated the default').waitFor();
  await visit('/ws/sample');
  await page.locator('.report-status').getByText(/writing the final report/).waitFor();
  await submit('sample', { html: '<html>PRIVATE REPORT</html>' });
  await page.locator('.report-status').getByText('Private report submitted').waitFor();
  assert(!(await page.content()).includes('PRIVATE REPORT'));
  console.log('✔ live revision, answer and private report');

  await post('/v1/workstreams', { path: 'atlas/export', title: 'Export orders', repo: 'sample/atlas', brief: 'Build a stack for the export service and the download panel.' });
  await visit('/ws/atlas/export');
  await page.locator('.rail a.chip-draft').nth(1).waitFor();
  await page.getByText('Review pending').waitFor();
  await shots('drafts');
  await page.setViewportSize({width:375,height:800});
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await page.setViewportSize({width:1320,height:960});
  await clock.run();
  let asked;
  await expect.poll(async () => {
    [asked] = (await (await page.request.get('/v1/workstreams/atlas%2Fexport')).json()).questions ?? [];
    return asked;
  }, { timeout: 30000 }).toBeTruthy();
  await post(`/v1/questions/${encodeURIComponent(asked.id)}/answer`, {answer:'A'});
  const drafts = page.locator('.rail a[href*="/pull/"]');
  await drafts.nth(1).waitFor();
  await expect(drafts).toHaveCount(2);
  await page.locator('.main').getByText('Show final report').waitFor();
  await expect(page.locator('.step-dot:visible')).toHaveCount(5);
  await expect(page.locator('.result-row, iframe')).toHaveCount(0);
  await shots('ready');
  await page.getByRole('link', {name: /Final report note/}).click();
  await page.getByRole('link', {name: /Download report.html/}).first().waitFor();
  console.log('✔ early drafts through ready');

  // Source links alone don't put any of the open drafts in Task evidence.
  const stackPath = '/v1/workstreams/atlas%2Fexport';
  const stack = await (await page.request.get(stackPath)).json();
  const source = 'https://github.com/sample/atlas/blob/main/export.go';
  stack.task.evidence = [source];
  await page.route('**' + stackPath, route => route.fulfill({ json: stack }));
  await visit('/ws/atlas/export');
  await page.locator(`.task-evidence a[href="${source}"]`).waitFor();
  const delivery = page.locator('.rail section:has(.list:not(.task-evidence) a.chip)');
  await expect(delivery.locator('.section-title')).toHaveText('Delivery', { useInnerText: true });
  await expect(delivery.locator('a.chip-open')).toHaveCount(2);

  // Replay merge using this stack's actual report publication and revision URL.
  stack.workstream.phase = stack.state.workstream.phase = 'done';
  for (const pr of stack.state.prs) pr.state = 'MERGED';
  stack.task.evidence = stack.state.prs.map(pr => pr.url);
  await visit('/ws/atlas/export');
  await page.locator('.step-done .step-dot').nth(4).waitFor();
  await expect(page.locator('.task-evidence a')).toHaveCount(2);
  await expect(page.locator('.step-label')).toHaveText(['Intake','Build','Gate','Deliver','Done']);
  await expect(page.locator('.step').filter({ hasText: 'Gate' }).locator('.step-round')).toHaveText(`round ${stack.state.round.gate}`);
  await checkStepperEnd();
  await page.getByText('Show final report').click();
  await frame.getByText('Export orders', {exact:true}).waitFor();
  assert.equal(await page.frames()[1].evaluate(() => self.origin), 'null');
  await page.setViewportSize({width:375,height:800});
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  assert(await page.locator('.stepper').evaluate(el => el.scrollWidth <= el.clientWidth &&
    el.querySelector('.step:last-child .step-label').getBoundingClientRect().right <= el.getBoundingClientRect().right));
  const widths = await page.locator('.stepper > .step').evaluateAll(steps => steps.map(step => step.getBoundingClientRect().width));
  assert(Math.max(...widths) - Math.min(...widths) < 1, 'Mobile steps should be equally wide');
  await expect(page.locator('.step-round:visible')).toHaveCount(2);
  const shortcut = page.getByRole('link', {name:'Task & evidence'});
  assert((await shortcut.boundingBox()).y < (await page.locator('.results-card').boundingBox()).y);
  stack.workstream.title = 'Verify refunds for ' + 'an-unusually-long-order-identifier'.repeat(5);
  stack.reports[0].previous = true;
  stack.state.report = {status:'failed'};
  await page.reload({waitUntil:'domcontentloaded'});
  await page.getByText('No final report was published.').waitFor();
  await page.getByText('Show previous report').waitFor();
  await expect(page.locator('iframe')).toHaveCount(0);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  // A replacement is not another layer, and the closed PR isn't evidence.
  const [first, replacement] = stack.state.prs;
  Object.assign(replacement, {branch:first.branch, layer:1});
  first.state = 'CLOSED';
  stack.task.evidence = ['Unit tests passed', replacement.url, 'Smoke check passed'];
  await page.reload({waitUntil:'domcontentloaded'});
  const single = page.locator('.task-evidence .chip-merged').first();
  await single.waitFor();
  const proofs = page.locator('.task-evidence .list-item');
  await expect(proofs).toHaveCount(3);
  await expect(proofs.nth(0)).toHaveText('Unit tests passed', { useInnerText: true });
  await expect(proofs.nth(1).locator('a.chip-merged')).toHaveAttribute('href', replacement.url);
  await expect(proofs.nth(2)).toHaveText('Smoke check passed', { useInnerText: true });
  await expect(delivery.locator('.section-title')).toHaveText('Other pull requests', { useInnerText: true });
  await expect(delivery.locator('a.chip-closed')).toHaveAttribute('href', first.url);
  await expect(page.locator('.rail a.chip-merged')).toHaveCount(1);

  // A steer can also leave two *merged* PRs on a single branch.
  first.state = 'MERGED';
  stack.task.evidence = [replacement.url, first.url];
  await page.reload({waitUntil:'domcontentloaded'});
  await single.waitFor();
  assert.deepEqual(await proofs.locator('a.chip-merged').evaluateAll(links => links.map(a => a.href)), stack.task.evidence);
  await expect(page.locator('.rail .chip-merged')).toHaveCount(2);
  await page.setViewportSize({width:1320,height:960});
  await page.unroute('**' + stackPath);
  console.log('✔ merged stack, sandboxed publication and mobile layout');

  await visit('/');
  const column = page.locator('.inbox-list');
  const card = id => page.locator(`[data-ws="atlas/${id}"]`);
  const row = id => column.locator(`[data-item="ws:atlas/${id}"]`);
  // The floor's lane opens the queues; once open, switch with their tabs.
  const deliver = async () => {
    const tab = page.locator('[data-tab="Deliver"]');
    await (await tab.count() ? tab : page.locator('[data-queue="Deliver"]')).click();
  };
  await deliver();
  await row('export').click();
  await card('export').getByText('Gate: PASS', { exact: true }).waitFor();
  await expect(card('export').locator('a.chip-open')).toHaveCount(2);

  // Ready PRs are protected. Exercise draft cleanup on a separate
  // interrupted Build, before promotion.
  await clock.hold();
  await post('/v1/workstreams', {path:'atlas/paused', title:'Paused stack', repo:'sample/atlas', brief:'Build a stack'});
  const pausedPath = '/v1/workstreams/atlas%2Fpaused';
  await visit('/ws/atlas/paused');
  await page.locator('.rail a.chip-draft').nth(1).waitFor();
  const stopBuilder = async path => post('/v1/agents/' + encodeURIComponent((await read(path)).state.waiting) + '/stop', {});
  const open = page.getByRole('button', {name:'Abandon…', exact:true});
  const preview = page.getByRole('dialog', {name:/^abandon workstream /});
  const cleanup = preview.getByRole('checkbox');
  const confirm = preview.getByRole('button', {name:'Abandon', exact:true});
  const read = async path => (await page.request.get(path)).json();
  await stopBuilder(pausedPath);
  await page.locator('.step-failed').waitFor();
  await open.click();
  await cleanup.waitFor();
  await expect(preview.getByText('Pull requests and branches', {exact:true})).toBeVisible();
  await expect(preview.locator('a')).toHaveCount(2);
  await expect(cleanup).toBeChecked();
  await cleanup.uncheck();
  await preview.getByText('Cancel').click();
  await preview.waitFor({state:'hidden'});
  assert.equal((await read(pausedPath)).workstream.phase, 'failed');
  await open.click();
  await expect(cleanup).toBeChecked();
  await cleanup.press('Space');
  await Promise.all([page.waitForResponse('**' + pausedPath), refresh()]);
  await confirm.click();
  await page.getByText('Task dropped. This workstream cannot be restarted.').waitFor();
  const kept = await read(pausedPath);
  assert.equal(kept.task.status, 'DROPPED');
  assert.deepEqual(kept.state.prs.map(pr => pr.state), ['OPEN', 'OPEN']);
  console.log('✔ Abandon cancels cleanly and can leave the entire stack open');

  // A stopped builder during Build has both a failed question and an
  // open draft. Exercise the answer path against the demo ledger too.
  const path = '/v1/workstreams/atlas%2Fsearch';
  await post('/v1/workstreams', {path:'atlas/search', title:'Search orders', repo:'sample/atlas'});
  await visit('/ws/atlas/search');
  await page.locator('.rail a.chip-draft').waitFor();
  await stopBuilder(path);
  // Stop returns before settlement. Wait for the failure to commit so the
  // mocked initial Needs response cannot race the SSE subscription.
  await page.locator('.step-failed').waitFor();
  // Present the demo failure as an uncertain dispatch. There must be no
  // free-form retry path, and Abandon must still use the shared preview.
  const failed = page.locator('[data-q^="atlas/search:"]');
  await page.route('**/v1/needs*', async route => {
    const json = await (await route.fetch()).json();
    for (const need of json.needs) {
      if (need.question?.ws === 'atlas/search') {
        Object.assign(need.question, {kind:'dispatch-lost', text:'Dispatch outcome unknown', recommended:'', options:['Retry','Abandon']});
      }
    }
    await route.fulfill({json});
  });
  await visit('/ws/atlas/search');
  await failed.getByText('Dispatch outcome unknown').waitFor();
  await page.locator('.step-failed').waitFor();
  await checkStepperEnd();
  await expect(failed.locator('textarea, input')).toHaveCount(0);
  await failed.getByText('Retry', {exact:true}).waitFor();
  await failed.getByText('Abandon', {exact:true}).click();
  await expect(cleanup).toBeChecked();
  await preview.getByText('Cancel').click();
  await page.setViewportSize({width:390,height:844});
  await visit('/');
  await page.locator('[data-shortcut="Needs you"]').click();
  await column.locator('[data-item^="q:atlas/search:"]').click();
  await failed.getByRole('radio', {name:'Abandon'}).check();
  await expect(preview).toHaveCount(0);
  await failed.getByRole('button', {name:'Send answer'}).click();
  await expect(cleanup).toBeChecked();
  await preview.getByText('Cancel').click();
  await page.unroute('**/v1/needs*');
  await visit('/');
  await page.locator('[data-shortcut="Needs you"]').click();
  await column.locator('[data-item^="q:atlas/search:"]').click();
  await failed.getByText('Abandon', {exact:true}).click();
  await failed.getByRole('button', {name:'Send answer'}).click();
  await expect(cleanup).toBeChecked();
  await expect(page.getByRole('dialog')).toHaveCount(1);
  // Home's modal queues make way for the preview; the floor stays inert.
  await expect(column).toHaveCount(0);
  assert(await page.locator('.floor').evaluate(el => el.inert));
  await cleanup.uncheck();
  // A newly obsolete question invalidates even an unchecked confirmation.
  await post('/v1/notes', {id:'atlas/search/order', kind:'QUESTION', text:'Which order?'});
  const [conflict] = await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/abandon') && r.request().method() === 'POST'),
    confirm.click(),
  ]);
  const {needs} = await read('/v1/needs');
  const question = needs.find(n => n.ws === 'atlas/search' && n.question).question;
  assert.equal(conflict.request().postDataJSON().expected, question.instance);
  assert.equal(conflict.request().postDataJSON().closeDraftPRs, false);
  assert.equal(conflict.status(), 409);
  await preview.getByText('Preview again').click();
  await preview.getByText('atlas/search/order').waitFor();
  await expect(cleanup).toBeChecked();
  await preview.getByText('Cancel').click();

  await failed.getByRole('button', {name:'Send answer'}).waitFor();
  await page.setViewportSize({width:1320,height:960});

  // Both entry points exist on the failed workstream. A late header
  // preview must not replace the card's unchecked choice or its answer.
  await visit('/ws/atlas/search');
  const answer = failed.getByText('Abandon', {exact:true});
  await answer.click();
  await expect(cleanup).toBeChecked();
  await cleanup.uncheck();
  await expect(page.getByRole('dialog')).toHaveCount(1);
  await expect(page.locator('[data-opt="closeDraftPRs"]')).toHaveCount(1);
  assert(await open.evaluate(el => !!el.closest('[inert]')));
  await open.dispatchEvent('click'); // even a queued second trigger cannot replace it
  await expect(cleanup).not.toBeChecked();
  await preview.getByText('Cancel').click();
  const unchanged = await read(path);
  assert.equal(unchanged.workstream.phase, 'failed');
  assert.deepEqual(unchanged.state.prs.map(pr => pr.state), ['OPEN']);
  const endpoint = '**' + path + '/abandon';
  const {promise:delayed, resolve:hold} = Promise.withResolvers();
  await page.route(endpoint, hold, {times:1});
  await open.click();
  const held = await delayed;
  const original = await held.fetch();
  await preview.getByLabel('close', {exact:true}).click();
  await answer.click();
  await cleanup.uncheck();
  await held.fulfill({response:original});
  await Promise.all([page.waitForResponse('**' + path), refresh()]);
  await expect(cleanup).not.toBeChecked();
  await page.locator('.modal-backdrop').click({position:{x:5,y:5}});
  await open.click();
  await expect(cleanup).toBeChecked();
  await preview.getByText('Cancel').click();

  // A second tab must retire its header dialog on the terminal feed
  // refresh, even though it did not submit the answer.
  const other = await browser.newPage();
  await other.goto(page.url());
  await other.getByRole('button', {name:'Abandon…', exact:true}).click();
  await other.getByRole('dialog').getByRole('checkbox').waitFor();
  await answer.click();
  await expect(cleanup).toBeChecked();
  const [submitted] = await Promise.all([page.waitForResponse(endpoint), confirm.click()]);
  assert.equal(submitted.status(), 200);
  assert.equal(submitted.request().postDataJSON().answer, 'Abandon');
  for (const tab of [page, other]) {
    await tab.getByText('Task dropped. This workstream cannot be restarted.').waitFor();
    await expect(tab.locator('.modal-backdrop')).toHaveCount(0);
    await expect(tab.getByRole('button', {name:/^Abandon/})).toHaveCount(0);
  }
  await other.close();
  const closed = await read(path);
  assert.equal(closed.workstream.phase, 'abandoned');
  assert.deepEqual(closed.state.prs.map(pr => pr.state), ['CLOSED']);
  console.log('✔ one Abandon dialog; cancellation, delayed preview, confirmed answer and terminal refresh');

  // A parked first build has questions to drop and an early draft.
  await post('/v1/notes', {id:'atlas/tax', kind:'TASK', text:'Calculate tax'});
  await post('/v1/notes', {id:'atlas/tax/rate', kind:'QUESTION', blocking:true, text:'Which rate?'});
  await post('/v1/workstreams', {path:'atlas/tax', title:'Calculate tax', repo:'sample/atlas'});
  await visit('/ws/atlas/tax');
  await clock.settle('atlas/tax');
  await open.click();
  await preview.getByText('atlas/tax/rate').waitFor();
  await expect(cleanup).toHaveCount(1);
  await confirm.click();
  await page.getByText('Task dropped. This workstream cannot be restarted.').waitFor();
  assert.equal((await read('/v1/workstreams/atlas%2Ftax')).task.status, 'DROPPED');
  console.log('✔ draft cleanup on a parked first build');

  // The demo can't return BLOCK. Replay board summaries for all three
  // deliveries, including an incomplete round after a prior PASS.
  await page.clock.setFixedTime(new Date('2026-12-15T14:00:00Z'));
  const summary = (id, title, number, createdAt, gates, draft = true) => ({
    id: `atlas/${id}`, title, phase: 'deliver', repo: 'sample/atlas', createdAt, updatedAt: createdAt,
    round: { gate: 3 }, gates,
    prs: [{ repo: 'sample/atlas', state: 'OPEN', draft, number, url: `https://github.com/sample/atlas/pull/${number}` }],
  });
  const previous = { round: 2, verdict: 'PASS' };
  // Keep the API's creation order even when the oldest workstream returns to Deliver.
  const oldest = summary('export', 'Export orders', 21, '2026-12-15T03:30:00Z', [{ round: 3, verdict: 'PASS' }], false);
  const workstreams = [
    summary('totals', 'Show monthly totals', 23, '2026-12-15T13:45:00Z', [previous]),
    summary('import', 'Import customers', 22, '2026-12-15T12:00:00Z', [previous, { round: 3, verdict: 'BLOCK' }]),
    oldest,
  ];
  oldest.phase = 'build';
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams } }));
  await visit('/');
  // The floor shows only the current round's verdict for each open PR.
  await page.locator('[data-card="atlas/import"] .floor-pr').getByText('#22 · BLOCK').waitFor();
  await expect(page.locator('[data-card="atlas/totals"] .floor-pr')).toHaveText('#23 · no verdict', { useInnerText: true });
  await page.locator('[data-queue="Build"]').click();
  const checkPending = async () => {
    await row('export').click();
    await expect(row('export')).toHaveText(/#21 · no verdict/, { useInnerText: true });
    await expect(card('export').locator('.tags')).toHaveText('Gate: no verdict', { useInnerText: true });
    await expect(card('export').locator('a.chip')).toHaveAttribute('href', oldest.prs[0].url);
  };
  await checkPending();
  oldest.phase = 'gate'; // a steer retains the previous PASS until review finishes
  oldest.round.build = 4;
  await page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  await page.locator('[data-tab="Gate"]').getByText('1').waitFor();
  await page.locator('[data-tab="Open PRs"]').click();
  await checkPending();
  await deliver();
  await row('totals').waitFor();
  oldest.phase = 'deliver';
  oldest.updatedAt = '2026-12-15T13:56:00Z';
  await page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  const checkRecency = async () => {
    await row('export').click();
    assert.deepEqual(await column.locator('[data-item]').evaluateAll(cards => cards.map(c => c.dataset.item.slice(3))),
      ['atlas/export', 'atlas/totals', 'atlas/import']);
    await expect(card('export').locator('.time')).toHaveText('4m ago', { useInnerText: true });
    assert.match(await card('export').getAttribute('title'), /started Dec 15, 03:30 · elapsed 10h 30m/);
  };
  await checkRecency();
  await page.reload({ waitUntil: 'domcontentloaded' });
  await deliver();
  await checkRecency();
  console.log('✔ older workstream leads Deliver by last update, live and after reload');
  for (const [id, verdict] of [['export', 'PASS'], ['import', 'BLOCK'], ['totals', 'no verdict']]) {
    await row(id).click();
    assert((await row(id).innerText()).includes(verdict));
    await expect(card(id).locator('.tags')).toHaveText(`Gate: ${verdict}`, { useInnerText: true });
  }
  // A skip keeps round 3 in history, not as this handoff's verdict.
  for (const id of ['export', 'import']) {
    workstreams.find(w => w.id === `atlas/${id}`).publication = 'No code changes';
  }
  await refresh();
  for (const [id, number] of [['export', 21], ['import', 22]]) {
    await row(id).getByText(`#${number} · no verdict`, {exact:true}).waitFor();
    await row(id).click();
    await expect(card(id).locator('.tags')).toHaveText('Gate: no verdict', { useInnerText: true });
    await expect(page.locator(`[data-card="atlas/${id}"] .floor-pr`)).toHaveText(`#${number} · no verdict`, { useInnerText: true });
  }
  await expect(column).not.toHaveText(/ready to merge/i, { useInnerText: true });
  await page.setViewportSize({width: 375, height: 800});
  await page.getByRole('dialog', {name:'Details'}).getByLabel('Close', {exact:true}).click();
  const shot = async theme => {
    await page.evaluate(() => document.fonts.ready);
    await column.evaluate(el => el.scrollIntoView({ block: 'center' }));
    assert(await column.evaluate(el => el.scrollWidth <= el.clientWidth));
    await column.screenshot({ path: `${screens}/gate-${theme}.png` });
  };
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(colorScheme);
  }
  await page.keyboard.press('Escape'); // the shell is behind Home's modal queues
  await page.getByLabel('colour scheme', { exact: true }).click();
  await page.locator('button[title="gruvbox-dark-hard"]').click();
  await page.locator('.menu-backdrop').click({ position: { x: 1, y: 1 } });
  await page.locator('.picker').waitFor({ state: 'hidden' });
  await deliver();
  await shot('gruvbox');
  console.log('✔ open PRs show the current gate result, not merge readiness');
});
