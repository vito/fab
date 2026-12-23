// Against a fresh demo ledger, never a live server. MACHINE, TRACE_PHASES and
// GATE_CHOICES come from the factory itself (fab-dev/browser-base).
import assert from 'node:assert/strict';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '1s' } });

test('How it works against the machine, then the demo through the owner merge', async ({ browser, fab: url, screens }) => {
  const page = await browser.newPage({ baseURL: url, viewport: { width: 1280, height: 900 } });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  const visit = path => page.goto(path, { waitUntil: 'domcontentloaded' });
  const nav = name => page.locator('nav').getByRole('link', { name, exact: true }).click();
  const guide = page.locator('.guide');
  await visit('/');
  await nav('How it works');
  await guide.waitFor();
  assert.equal(page.url(), url + '/how-it-works');
  await visit('/how-it-works');
  await guide.getByRole('heading', { name: 'How it works' }).waitFor();

  const mutations = [];
  page.on('request', req => { if (req.method() !== 'GET') mutations.push(req.url()); });
  const btn = name => guide.getByRole('button', { name, exact: true });
  const press = async name => {
    await btn(name).press('Enter');
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow after ${name}`);
  };
  const choose = async name => {
    await guide.getByRole('radio', { name: new RegExp('^' + name) }).press('Space');
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert(await btn('Send answer').isEnabled());
    await press('Send answer');
  };
  const active = guide.locator('.station.active');
  const phase = async expected => {
    assert.equal(await active.getAttribute('data-phase'), expected);
    assert.equal((await active.innerText()).toLowerCase(), expected);
  };
  const activity = guide.locator('.pointer');
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/how-${colorScheme}.png`, fullPage: true });
  }
  // Walk with just the keyboard. Check results on the linked views, including
  // the no-phase-change steps, before writing anything to the demo ledger.
  await page.setViewportSize({ width: 375, height: 800 });
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await press('Accept');
  assert.match(await guide.locator('.deferred').innerText(), /not started.*CSV or JSON.*later.*proposes a blocking question.*Save question for later.*atlas\/export\/format/s);
  await press('See in Atlas');
  const sampleBrief = guide.locator('.brief-sample');
  const scopeTask = guide.locator('.atlas [data-note="atlas/export"]');
  const checkBrief = async (title, detail) => {
    assert.equal(await guide.locator('.atlas h2').innerText(), title);
    const notes = await sampleBrief.innerText();
    assert(!notes.includes(title));
    assert.match(notes, /Use UTC/);
    assert(notes.includes(detail));
    assert.doesNotMatch(notes, /Skip blanks/);
  };
  await checkBrief('Export orders', 'Which format?');
  assert(await scopeTask.getByText('blocked', { exact: true }).isVisible());
  assert(await guide.locator('.atlas').getByText('blocking', { exact: true }).isVisible());
  await press('Next: Notes');
  // Read the displayed JSON examples, not a second test fixture. Compare
  // them below with the stored revision and the matching demo NoteView.
  const schema = async () => {
    const groups = await guide.locator('.schema tbody').evaluateAll(groups => groups.map(group => {
      const values = {};
      for (const row of group.querySelectorAll('[data-field]')) {
        const [field, type, example] = row.cells;
        const key = field.querySelector('.mono').textContent;
        if (example.textContent === 'omitted') {
          if (!type.textContent.endsWith('?')) throw new Error(`Required ${key} missing`);
        } else {
          values[key] = JSON.parse(example.textContent);
        }
      }
      return values;
    }));
    assert.equal(groups.length, 2);
    return { stored: groups[0], computed: groups[1] };
  };
  const inspect = async id => {
    await guide.locator(`.kind-item:has([data-note="${id}"])`).getByText('Inspect').click();
    await press('Schema');
    return schema();
  };
  const sample = await inspect('atlas/export/sample');
  assert.equal(sample.stored.kind, 'RESULT');
  await press('Notes');
  const blockedTask = await inspect('atlas/export');
  await press('Notes');
  const asking = await inspect('atlas/export/format');
  await press('Card');
  await press('Answer');
  const answerCard = guide.locator('.answer-slot [data-note="atlas/export/format"]');
  await answerCard.getByRole('img', {name:'QUESTION'}).waitFor();
  assert.match(await answerCard.innerText(), /blocking/);
  assert.match(await guide.locator('.task-slot').innerText(), /blocked/);
  const tether = async () => {
    const box = selector => guide.locator(selector).boundingBox();
    const [task, line, format, docs] = await Promise.all(['.task-slot', '.tether', '.answer-slot', '.dependent'].map(box));
    assert.equal(task.y + task.height, line.y);
    assert.equal(line.y + line.height, format.y);
    assert(docs.y >= format.y + format.height);
    assert.match(await guide.locator('.dependent').innerText(), /waits for atlas\/export.*blocked/s);
  };
  await press('Show connections');
  await tether();
  await choose('CSV');
  await answerCard.getByRole('img', {name:'DECISION'}).waitFor();
  assert.match(await answerCard.innerText(), /CSV.*you.*rev 2/s);
  assert.match(await guide.locator('.task-slot').innerText(), /Ready.*Not started/s);
  await tether();
  assert.match(await guide.locator('.scope-tree').innerText(), /proposes a blocking question.*Save question for later.*locale.*inherited.*import\/dates.*outside/s);
  await press('rev 2 · just now');
  assert.equal(await guide.locator('.leader:visible').count(), 5);
  assert.doesNotMatch(await guide.locator('.latest').innerText(), /OPEN/);
  await press('Schema');
  const resolved = await schema();
  await press('1 · Question');
  assert.deepEqual(await schema(), asking);
  await press('2 · Decision');
  assert.deepEqual(await schema(), resolved);
  await press('Card');
  await press('rev 2 · just now');
  assert.match(await guide.locator('.prev-rev').innerText(), /Which format.*rev 1/s);
  assert.equal(await guide.locator('.anatomy [data-note="atlas/export/format"]').count(), 2);
  await press('Back to task');
  await press('Start…');
  assert.equal(await active.count(), 0);
  const selectRepo = async () => {
    const repo = guide.getByRole('combobox');
    assert.equal(await repo.inputValue(), '');
    assert(await btn('Start').isDisabled());
    await repo.selectOption('sample/atlas');
    await page.waitForSelector('.guide .btn-primary:enabled');
  };
  await selectRepo();
  const trace = JSON.parse(process.env.TRACE_PHASES);
  const frames = [/adopted/, /Builder/, /Lee.*Jo.*42.*Automatic kick-back/s, /"Lee, Jo"/, /PASS/,
    /Mark ready/, /Merge on GitHub/, /Merged/, /docs\/help.*Ready/s, /#42 in history.*blocked/s];
  assert.equal(trace.length, frames.length);
  for (const [i, expected] of frames.entries()) {
    await press(({0:'Start', 7:'Merge on GitHub', 9:'Steer · add refunds'})[i] || 'Next frame');
    await phase(trace[i]);
    assert.match(await activity.innerText(), expected);
    assert.equal(await guide.locator('.origin .evidence:visible').count(), Number(i === 8));
    if (i === 8) assert.match(await guide.locator('.origin').innerText(), /done.*atlas#42/s);
  }
  await press('Previous frame');
  await phase('done');
  await page.setViewportSize({ width: 1280, height: 900 });

  // Select each phase. Verify the actual SVG strokes connect its pill to
  // each labelled destination (even horizontal/vertical zero-area paths).
  const machine = JSON.parse(process.env.MACHINE);
  await press('Explore routes');
  assert.deepEqual(await guide.locator('.station:visible').evaluateAll(ns => ns.map(n => n.dataset.phase).sort()), [...machine.phases].sort());
  const edges = [];
  for (const from of machine.phases) {
    await press(from[0].toUpperCase() + from.slice(1));
    await phase(from);
    const paths = await guide.locator('svg path[data-from]').evaluateAll(paths => paths.map(p => {
      const near = (dist, key) => {
        const {x,y} = p.getPointAtLength(dist).matrixTransform(p.getScreenCTM());
        const b = document.querySelector(`[data-phase="${key}"]`).getBoundingClientRect();
        return Math.max(b.left-x, x-b.right, b.top-y, y-b.bottom) < 12;
      };
      const len = p.getTotalLength();
      return { ...p.dataset, drawn: len > 10 && getComputedStyle(p).stroke !== 'none' &&
        near(0, p.dataset.from) && near(len, p.dataset.to) };
    }));
    assert.equal(paths.length, await guide.locator('.cause:visible').count());
    assert(await guide.locator('.hold').innerText());
    if (from === 'gate') assert.match(await guide.locator('.hold').innerText(), /skip review without marking drafts ready/);
    if (from === 'deliver') assert.match(await guide.locator('.hold').innerText(), /Already-ready PRs stay ready/);
    for (const p of paths) {
      assert.equal(p.from, from);
      assert(p.drawn, `${from} → ${p.to} disconnected`);
      const cause = guide.locator(`[data-destination="${p.to}"]:visible`);
      assert.equal((await cause.locator('.pill').innerText()).toLowerCase(), p.to);
      const label = await cause.locator('span').first().innerText();
      assert(label);
      if (from === 'failed') assert.match(label, /Retry/);
      if (from === 'failed' && p.to === 'gate') assert.match(label, /Retry review.*saved BLOCK.*repair/);
      if (p.to === 'build' && from !== 'intake') assert.match(label, /Steer/);
      edges.push(`${from}:${p.to}`);
    }
  }
  assert.deepEqual(edges.sort(), machine.transitions.map(t => `${t.from}:${t.to}`).sort());
  await press('Back to example');
  await phase('done');
  const edge = (from, to) => guide.locator(`path[data-from="${from}"][data-to="${to}"]`);
  const pathLabels = () => guide.locator('.path-label:visible').allTextContents();
  const dropped = async (from, cause) => {
    assert.equal(await edge(from, 'abandoned').count(), 1);
    assert.equal(await guide.locator('path[data-to=abandoned]').count(), 1);
    assert.equal(await guide.locator('path[data-from=abandoned]').count(), 0);
    assert((await pathLabels()).includes(cause));
    assert(!(await pathLabels()).includes('Retry'));
    assert.match(await guide.locator('.origin').innerText(), /dropped/);
  };
  const override = async label => {
    assert.equal(await edge('gate','deliver').count(), 1);
    const labels = await pathLabels();
    assert(labels.includes(label) && !labels.includes('PASS'));
  };
  for (const {action, to} of JSON.parse(process.env.GATE_CHOICES)) {
    await press('Third BLOCK');
    await phase('gate');
    await press(action);
    await phase(to);
    if (to === 'abandoned') await dropped('gate', 'Abandon');
    if (to === 'deliver') await override('Owner choice · BLOCK');
    if (to === 'build') assert((await pathLabels()).includes('Kick back'));
  }
  for (const [scenario, outcome] of [['Third BLOCK', 'BLOCK stands'], ['No verdict', 'No verdict']]) {
    await press(scenario);
    await press('Finish without review');
    await phase('done');
    assert.equal(await edge('gate','done').count(), 1);
    assert.equal(await edge('gate','deliver').count(), 0);
    assert((await activity.innerText()).includes(outcome));
    assert.match(await activity.innerText(), /Draft #42 unchanged/);
  }
  const pullUrl = number => `https://github.com/sample/atlas/pull/${number}`;
  for (const [action, number] of [['Retry after reopening', 42]]) {
    await press('PR closed');
    assert.equal(await activity.locator('.chip-closed').innerText(), 'atlas #42');
    await press(action);
    await phase('deliver');
    assert.equal(await activity.locator('.chip-open').innerText(), `atlas #${number}`);
    await press('Merge on GitHub');
    await press('Next frame');
    await phase('done');
    assert.equal(await guide.locator('.origin .evidence').innerText(), `sample/atlas#${number}`);
    await press('Notes');
    assert.deepEqual((await inspect('atlas/export')).stored.evidence, [pullUrl(number)]);
    await press('Workstreams');
  }
  for (const [scenario, action, to] of [['Waiting on you','Yes','build'], ['No verdict','Rerun the gate','gate'],
      ['PR closed','Abandon','abandoned'], ['Failure','Retry','build'], ['Failure','Abandon','abandoned']]) {
    await press(scenario);
    if (action === 'Yes') await choose(action); else await press(action);
    await phase(to);
    if (scenario === 'PR closed' && to === 'abandoned') await dropped('deliver','Abandon');
    if (scenario === 'Failure' && to === 'abandoned') await dropped('failed','Abandon');
    if (action === 'Retry') assert.equal(await edge('failed','build').count(), 1);
    if (action === 'Yes') {
      await activity.getByRole('img', {name:'DECISION'}).waitFor();
      assert.match(await activity.innerText(), /Include cancelled orders\?.*Yes/s);
    }
  }
  assert.match(await activity.innerText(), /Ready/);
  await page.setViewportSize({width: 375, height: 800});
  await press('Scopes');
  assert(await scopeTask.getByText('dropped', { exact: true }).isVisible());
  assert.match(await guide.locator('.external-wait:visible').innerText(), /docs\/help.*Ready/s);
  await checkBrief('Export orders', 'CSV');
  await page.setViewportSize({width: 1280, height: 900});
  await press('Workstreams');
  await press('Review blocks');
  await press('Pause');
  await page.waitForTimeout(3600);
  await phase('gate');
  await press('Play');
  await guide.getByText('Quote the customer name').waitFor();
  await phase('build');
  await press('Reset example');
  await press('Edit');
  const title = 'Download orders for customers in every region';
  await guide.getByLabel('Task title').fill(title);
  await press('Notes');
  await press('Answer');
  await choose('JSON');
  await answerCard.getByRole('img', {name:'DECISION'}).waitFor();
  assert.match(await answerCard.innerText(), /Which format.*JSON/s);
  await press('Conversations');
  assert.equal(await guide.getByLabel('Task title').inputValue(), title);
  // Previewing a run with a pending edit must not attach its evidence to
  // the edited task. Saving alone leaves the preview intact.
  await press('Workstreams');
  await selectRepo();
  await press('Start');
  await press('Steer after merge');
  await press('Conversations');
  await press('Save draft');
  await press('Workstreams');
  await phase('done');
  assert.match(await guide.locator('.origin').innerText(), /Export orders.*done.*atlas#42/s);
  await press('Conversations');
  await press('Accept & restart preview');
  await press('Notes');
  const restarted = await inspect('atlas/export');
  assert.equal(restarted.stored.text, title);
  assert.equal(restarted.stored.rev, 1);
  assert.deepEqual(restarted.stored.evidence, []);
  assert.equal(restarted.computed.workstream, undefined);
  await press('Conversations');
  await press('See in Atlas');
  await checkBrief(title, 'JSON');
  await press('Workstreams');
  await selectRepo();
  await press('Start');
  assert.match(await guide.locator('.origin').innerText(), /you.*repo:sample\/atlas/s);
  await press('Next frame');
  assert.match(await activity.innerText(), /JSON.*export.json/s);
  await press('Waiting on you');
  const cancelled = guide.locator('[data-note="atlas/export/cancelled"]');
  assert.match(await cancelled.innerText(), /Include cancelled orders/);
  await press('Explore routes');
  await press('Done');
  await press('Notes');
  await press('Answer');
  await phase('build');
  await choose('No');
  await phase('build');
  await cancelled.getByRole('img', {name:'DECISION'}).waitFor();
  assert.match(await cancelled.innerText(), /Include cancelled orders\?.*No.*you/s);
  await press('Notes');
  await cancelled.getByRole('img', {name:'DECISION'}).waitFor();
  assert.match(await cancelled.innerText(), /Include cancelled orders\?.*No.*you/s);
  await press('Workstreams');
  await phase('build');
  for (let i = 0; i < 3; i++) await press('Next frame');
  await press('Merge on GitHub');
  await press('Next frame');
  for (const chapter of ['Notes', 'Scopes', 'Workstreams']) {
    await press(chapter);
    assert.match(await guide.locator('[data-note="atlas/export"]').innerText(), /Download orders.*done.*atlas#42/s);
  }
  await phase('done');
  await press('Steer · add refunds');
  assert.match(await activity.innerText(), /Brief · add refunds/);
  assert.equal(await guide.locator('.origin .evidence').count(), 0);
  for (let i = 0; i < 3; i++) await press('Next frame');
  await press('Merge on GitHub');
  await press('Next frame');
  await phase('done');
  await press('Notes');
  const taskCard = guide.locator('[data-note="atlas/export"]');
  assert.equal(await taskCard.locator('.note-card-text').innerText(), title);
  assert.match(await taskCard.innerText(), /done.*atlas#42.*atlas#43.*rev 5/s);
  await guide.locator('.kind-item').filter({hasText: title}).getByText('Inspect').click();
  await guide.locator('.latest').waitFor();
  for (const width of [1090, 375, 320]) {
    await page.setViewportSize({width, height: 820});
    const aligned = await guide.locator('.leader').evaluateAll(labels => labels.map(label => {
      const field = label.parentElement.getBoundingClientRect(), box = label.getBoundingClientRect();
      if (box.left < 0 || box.right > innerWidth) return false;
      if (label.matches('.path')) return box.bottom < field.top;
      if (label.matches('.history-label')) return box.top > field.bottom;
      return Math.abs(box.top + box.height/2 - field.top - field.height/2) < 1;
    }));
    assert.deepEqual(aligned, Array(5).fill(true), `leaders at ${width}: ${aligned}`);
  }
  await press('Schema');
  const completedTask = await schema();
  assert.equal(completedTask.stored.text, title);
  assert.equal(completedTask.computed.workstream, true);
  assert.deepEqual(completedTask.stored.evidence, [pullUrl(42), pullUrl(43)]);
  await page.setViewportSize({width: 375, height: 800});
  await press('Scopes');
  assert(await scopeTask.getByText('done', { exact: true }).isVisible());
  const branchLabel = 'branch:fab/atlas/export/1-download-orders-for-customers-in-every-r';
  assert.equal(await cancelled.locator('.label').innerText(), branchLabel);
  assert(await cancelled.evaluate(card => card.scrollWidth <= card.clientWidth));
  await press('Notes');
  const builderAnswer = await inspect('atlas/export/cancelled');
  assert.equal(builderAnswer.computed.answeredQuestion, 'Include cancelled orders?');
  assert.equal(builderAnswer.stored.text, 'No');
  assert.deepEqual(builderAnswer.stored.labels, [branchLabel]);
  await press('1 · Question');
  const builderQuestion = await schema();
  assert.deepEqual(builderQuestion.stored.options, ['Yes', 'No']);
  assert.deepEqual(builderQuestion.stored.labels, [branchLabel]);
  await page.setViewportSize({width: 1280, height: 900});
  await press('Reset example');
  assert.equal(await guide.locator('a').count(), 0);
  assert.deepEqual(mutations, []);
  console.log('✔ rendered machine, gate choices, mobile keyboard trace, automatic repair and reset without writes');

  // Follow the guide's example. The API stands in for the chief's writes.
  const task = 'atlas/export', question = `${task}/format`;
  const note = async data => {
    const res = await page.request.post('/v1/notes', { data });
    assert.equal(res.status(), 201, await res.text());
  };
  const read = async id => (await page.request.get('/v1/notes/' + encodeURIComponent(id))).json();
  await note({ id: task, kind: 'TASK', text: 'Export orders' });
  await note({ id: question, kind: 'QUESTION', text: 'Which format?', options: ['CSV', 'JSON'], recommended: 'CSV', blocking: true });
  await note({ id: 'atlas/locale', kind: 'DECISION', text: 'Use UTC' });
  await note({ id: 'atlas/import/dates', kind: 'DECISION', text: 'Skip blanks' });
  await note({ id: 'docs/help', kind: 'TASK', text: 'Document export', blockedBy: [task] });
  const compareSchema = ({stored, computed}, {note, history}) => {
    const {createdAt, updatedAt} = note;
    assert(Number.isFinite(Date.parse(stored.createdAt)) && Number.isFinite(Date.parse(stored.updatedAt)));
    assert.match(note.citation, /^note:\d+@\d+$/);
    const record = {...stored, createdAt, updatedAt, citation: note.citation};
    assert.deepEqual(record, history.at(-1));
    assert.deepEqual({...record, ...computed}, note);
  };
  await note({ id: `${task}/sample`, kind: 'RESULT', text: '3 of 120 sample orders were cancelled.', evidence: ['check:sample'] });
  compareSchema(sample, await read(`${task}/sample`));
  compareSchema(blockedTask, await read(task));
  compareSchema(asking, await read(question));
  await note({ id: `${task}/previous`, kind: 'RESULT', text: 'Earlier sample', status: 'DROPPED' });
  const manage = () => page.getByRole('button', {name:'Manage scope'}).click();
  await nav('Notes');
  await page.getByTitle('Expand atlas', {exact:true}).press('Enter');
  const scope = page.locator(`.branch-folder[data-scope="${task}"]`);
  await scope.waitFor();
  const results = page.getByTitle(`Results · ${task}`, {exact:true});
  assert.equal(await results.innerText(), '1');
  await results.press('Enter');
  await page.locator(`[data-note="${task}/sample"] .note-mark[aria-label="RESULT"]`).waitFor();
  assert.equal(await page.locator('article.notes-row').count(), 1);
  assert.equal(await page.locator('.notes-fields').count(), 0);
  await page.getByRole('button', {name:'Filters'}).click();
  await page.getByLabel('Stored state').selectOption('DROPPED');
  await page.locator(`[data-note="${task}/previous"] .pill:text-is("dropped")`).waitFor();
  await page.goBack();
  await results.and(page.locator(':focus')).waitFor();
  await scope.click();
  await page.locator(`[data-note="${task}"]`).getByText('blocked', { exact: true }).waitFor();
  await page.getByRole('button', {name:'Scope brief'}).click();
  const brief = page.locator('pre.brief').filter({ hasText: 'Which format?' });
  await brief.waitFor();
  assert.match(await brief.innerText(), /Use UTC/);
  assert.doesNotMatch(await brief.innerText(), /Skip blanks|Export orders/);
  await manage();
  await page.getByRole('button', {name:'Needs you', exact:true}).click();
  await page.locator('.question-sections .section').filter({hasText:'Open questions'}).locator(`[data-note="${question}"]`).waitFor();
  await nav('Home');
  // The question holds up a TASK, not active work: not in Needs you.
  await page.locator('[data-queue="Needs you"]').click();
  await page.locator('[data-tab="Needs you"][aria-pressed=true]').waitFor();
  const formatRow = page.locator(`[data-item^="n:${question}@"]`);
  assert.equal(await formatRow.count(), 0);
  assert.equal(await page.locator(`.floor-need[data-need="${question}"]`).count(), 0);
  await page.locator('[data-tab="Questions"]').click();
  await formatRow.click();
  const card = page.locator(`[data-note="${question}"]`);
  await card.waitFor();
  assert((await read(task)).note.blocked);
  const start = page.locator(`.inbox-pane [data-start="${task}"]`);
  assert.equal(await page.locator(`[data-start="${task}"]`).count(), 0);
  await card.getByRole('radio', { name: /^CSV/ }).check();
  await card.getByText('Send answer').click();
  await page.locator('[data-tab="Ready"]').click();
  await page.locator(`[data-item="ready:${task}"]`).click();
  await start.waitFor();
  const answer = await read(question);
  compareSchema(resolved, answer);
  assert.deepEqual(answer.history.map(n => n.kind), ['QUESTION', 'DECISION']);
  assert.equal(answer.note.text, 'CSV');
  assert.equal(answer.note.by, 'USER');
  assert.equal(answer.note.status, 'OPEN');
  assert(!(await read(task)).note.blocked);
  assert((await read('docs/help')).note.blocked);
  await start.click();
  assert.equal(await page.locator('[name=path]').inputValue(), task);
  assert.equal(await page.locator('[name=repo]').inputValue(), '');
  assert.equal(await page.locator('[name=brief]').inputValue(), '');
  assert.equal(await page.locator('[name=base]').inputValue(), 'main');
  await page.locator('[name=repo]').fill('sample/atlas');
  assert(!(await read(task)).note.workstream);
  console.log('✔ blocked → answer under same ID → Ready → prefill without starting');
  await page.locator('#composer-start').click();
  await page.locator('.composer-status a').click();
  await page.waitForURL(`/ws/${task}`);
  await page.locator('.page-title-row').getByText('Gate', { exact: true }).waitFor();
  const adopted = await read(task);
  assert(adopted.note.workstream);
  assert((await read('docs/help')).note.blocked, 'starting work does not release dependents');
  assert.deepEqual(adopted.history.map(n => [n.rev, n.by, n.labels]), [[1, 'AGENT', []], [2, 'USER', ['repo:sample/atlas']]]);
  // The demo deliberately asks for a rerun and simulates the owner merge.
  await page.locator('[data-q]').getByText('Rerun the gate', { exact: true }).click();
  await page.locator('.page-title-row').getByText('Deliver', { exact: true }).waitFor();
  await page.locator('.page-title-row').getByText('Done', { exact: true }).waitFor({ timeout: 35000 });
  const completed = (await read(task)).note;
  assert.equal(completed.status, 'DONE');
  assert.equal(completed.by, 'USER');
  assert(!(await read('docs/help')).note.blocked);
  assert(completed.evidence.length > 0);
  for (const url of completed.evidence) assert.match(url, /^https:\/\/github\.com\/sample\/atlas\/pull\/\d+$/);
  console.log('✔ explicit Start → adoption → gate rerun → delivery → simulated owner merge → DONE with evidence');
  // Correcting the result after delivery neither steers nor reopens work.
  await note({ id: `${task}/sample`, kind: 'RESULT', text: '4 of 120 orders were cancelled.', evidence: ['check:recount'] });
  assert.deepEqual((await read(task)).note, completed);
  const followUp = 'docs/help/cancelled';
  await note({ id: followUp, kind: 'QUESTION', text: 'Export cancelled?' });
  const labels = ['branch:fab/docs/help/1-document-export'];
  await note({ id: followUp, kind: 'QUESTION', text: 'Include cancelled orders?', options: ['Yes', 'No'], labels });
  await visit('/notes?scope=' + followUp);
  const notesForm = page.locator(`[data-note="${followUp}"]`);
  await notesForm.getByRole('radio', {name:'Yes'}).check();
  assert.equal((await read(followUp)).note.kind, 'QUESTION');
  await notesForm.getByText('Send answer').click();
  await page.locator('.notes-row .scope-title').filter({hasText:'Yes'}).waitFor();
  await visit('/notes?flat=1');
  const sampleCard = page.locator('.notes-collection [data-note="atlas/export/sample"]');
  assert.match(await sampleCard.innerText(), /4 of 120.*check:recount/s);
  assert.doesNotMatch(await sampleCard.innerText(), /open|done|blocked|answer/i);
  const decisions = page.locator('.notes-collection');
  const decision = decisions.locator(`[data-note="${followUp}"]`);
  await decision.waitFor();
  const historyRequests = [];
  const trackHistory = req => { if (req.url().includes('/v1/notes/')) historyRequests.push(req.url()); };
  page.on('request', trackHistory);
  await page.reload();
  assert.equal(await decision.locator('.prior-question').innerText(), 'Include cancelled orders?');
  assert.equal(await decision.locator('.scope-title').innerText(), 'Yes');
  await page.getByRole('button', {name:'Filters'}).click();
  await page.getByLabel('Label', {exact:true}).selectOption(labels[0]);
  await decision.waitFor();
  assert.equal(await decisions.locator('article').count(), 1);
  await page.getByLabel('Label', {exact:true}).selectOption('');
  const standalone = page.locator('.notes-collection [data-note="atlas/locale"]');
  assert.equal(await standalone.locator('.scope-title').innerText(), 'Use UTC');
  assert.equal(await standalone.locator('.prior-question').count(), 0);
  assert.deepEqual(historyRequests, []);
  page.off('request', trackHistory);
  await note({ id: followUp, kind: 'DECISION', by: 'USER', text: 'Only partials' });
  await page.reload();
  assert.equal(await decision.locator('.scope-title').innerText(), 'Only partials');
  assert.equal(await decision.locator('.prior-question').count(), 0);
  assert.equal((await read(followUp)).history[2].text, 'Yes');
  await decisions.locator('[data-note="fab/ui/theme-default"]').getByText('check:themes').waitFor();
  await decisions.locator(`[data-note="${question}"] .notes-read`).click();
  await page.locator('.history > .note-body').getByText('Which format?').waitFor();
  const reader = page.locator('dialog.reader');
  assert.equal(await reader.locator('.history > .note-body .note-card-text').innerText(), 'CSV');
  await reader.locator('.reader-bar').getByRole('img', {name:'DECISION'}).waitFor();
  await reader.locator('.rev summary').getByRole('img', {name:'QUESTION'}).waitFor();
  await page.keyboard.press('Escape');
  await decision.locator('.notes-read').click();
  await reader.getByText('Only partials', {exact:true}).waitFor();
  assert.equal(await reader.locator('.history > .note-body .note-card-question').count(), 0);
  const answered = reader.locator('.rev').first();
  await answered.locator('summary').click();
  assert.equal(await answered.locator('.note-card-question').innerText(), 'Include cancelled orders?');
  assert.equal(await answered.locator('.note-card-text').innerText(), 'Yes');
  await reader.getByLabel('Close note').click();
  await standalone.locator('.notes-read').click();
  await reader.getByText('Use UTC', {exact:true}).waitFor();
  assert.equal(await reader.locator('.note-card-question').count(), 0);
  await page.goBack();
  await reader.waitFor({state:'hidden'});
  console.log('✔ legacy evidence and answer history in Notes');

  // Read the same question in a button, the answer form and the reader.
  // The owner's choice is literal even after another edit supersedes it.
  const files = 'docs/help/files';
  const opening = 'Which **files** should we export? See the [guide](https://example.org/guide). Keep the existing names.';
  const prose = opening + '\n\nI recommend **all files**.\n\n## Examples\n\n- `orders.csv`\n- *Refunds*\n\n```txt\n*.*\n```';
  await note({ id: files, kind: 'QUESTION', text: prose, options: ['*.*', '*'], recommended: '*.*' });
  const checkProse = async container => {
    const body = container.locator('.markdown');
    assert.equal(await body.locator('p').first().innerText(), 'Which files should we export? See the guide. Keep the existing names.');
    assert.deepEqual(await body.locator('strong').allTextContents(), ['files', 'all files']);
    assert.deepEqual(await container.getByRole('heading').allTextContents(), ['Examples']);
    assert.equal(await body.locator('a').getAttribute('href'), 'https://example.org/guide');
    assert.equal(await body.locator('li em').innerText(), 'Refunds');
    assert.equal((await body.locator('pre code').innerText()).trim(), '*.*');
  };
  const wrapped = 'docs/help/wrapped';
  await note({ id: wrapped, kind: 'QUESTION', text: 'Should [we][link] **keep\nall files**?\n\n[link]: https://example.org' });
  await visit('/notes?q=' + wrapped);
  assert.equal(await page.locator('.scope-title').innerText(), 'Should we keep');
  await visit('/scopes?scope=' + files);
  const rail = page.locator(`.need[data-note="${files}"]`);
  await rail.getByRole('radio', {name:'*', exact:true}).check();
  await rail.getByLabel('Answer', {exact:true}).fill('context');
  await rail.getByRole('link', {name:'Read note & history'}).click();
  const field = reader.getByLabel('Answer', {exact:true});
  assert.equal(await field.inputValue(), 'context');
  assert(await reader.getByRole('radio', {name:'*', exact:true}).isChecked());
  await reader.getByRole('radio', {name:'Other'}).check();
  await field.fill('free text');
  await reader.getByText('Link to revision').click();
  await reader.getByText('pinned').waitFor();
  assert.equal(await reader.locator('textarea, input, [data-delete]').count(), 0);
  await page.goBack();
  assert.equal(await field.inputValue(), 'free text');
  assert(await reader.getByRole('radio', {name:'Other'}).isChecked());
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  assert.equal(await rail.getByLabel('Answer', {exact:true}).inputValue(), 'free text');
  assert.equal((await read(files)).note.kind, 'QUESTION');
  await visit('/#answer-' + files);
  assert.equal(await page.locator(`[data-item^="n:${wrapped}@"] strong`).innerText(), 'Should we keep');
  const compact = page.locator(`[data-item^="n:${files}@"]`);
  assert.match(await compact.innerText(), /Which files should we export\? See the guide/);
  assert.equal(await compact.locator('a, .markdown').count(), 0);
  const form = page.locator(`.inbox-question[data-note="${files}"]`);
  await checkProse(form);
  await form.getByRole('radio', { name: /^\*\.\*/ }).check();
  await form.getByText('Send answer').click();
  const receipt = page.locator(`[data-answered="${files}"]`);
  await checkProse(receipt);
  assert.equal(await receipt.locator('.answer-quote').innerText(), '*.*');
  assert.equal((await read(files)).note.text, '*.*');
  await visit('/scopes?scope=' + files);
  assert.equal(await page.locator('.scope-title').innerText(), '*.*');
  await visit('/memory?note=' + files);
  const current = reader.locator('.history > .note-body');
  await checkProse(current.locator('.note-card-question'));
  assert.equal(await current.locator('.note-card-text').innerText(), '*.*');
  await note({ id: files, kind: 'DECISION', by: 'USER', text: 'Include **everything**.' });
  await page.reload();
  assert.equal(await current.locator('.note-card-text strong').innerText(), 'everything');
  await answered.locator('summary').click();
  await checkProse(answered.locator('.note-card-question'));
  assert.equal(await answered.locator('.note-card-text').innerText(), '*.*');
  await reader.getByLabel('Close note').click();
  await visit('/memory?note=' + wrapped);
  await field.fill('Use the defaults');
  const answeredHere = reader.getByText('Send answer');
  const recorded = page.waitForRequest(req => req.url().endsWith('/answer') && req.method() === 'POST');
  await answeredHere.click();
  assert.equal((await recorded).postDataJSON().answer, 'Use the defaults');
  await reader.locator('[data-answered]').waitFor();
  await reader.locator('.reader-bar [aria-label="DECISION"]').waitFor();
  assert.equal(await answeredHere.count(), 0);
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  console.log('✔ Markdown questions, literal wildcard choices, shared reader draft and live answer receipt');

  const monthly = 'docs/monthly';
  const taskTitle = 'Export **monthly** [reports][guide]';
  const taskBrief = '    orders.csv\n    returns.csv\n\n- *Exclude* refunds\n\n[guide]: https://example.org/reports';
  await note({ id: monthly, kind: 'TASK', text: `${taskTitle}\n\n${taskBrief}` });
  // Two direct waits converge on one indirect wait. The help task has a
  // second independent blocker. Don't double-count or guess a route.
  const relatedTask = (id, blockedBy) => note({ id, kind: 'TASK', text: 'Follow-up: ' + id, blockedBy });
  await relatedTask('docs/template', []);
  await relatedTask('docs/manual', [monthly, 'docs/template']);
  await relatedTask('docs/check', [monthly]);
  await relatedTask('docs/translate', ['docs/manual', 'docs/check']);
  await visit('/memory?note=' + monthly);
  const checkTask = async el => {
    assert.equal(await el.locator('h2 strong').innerText(), 'monthly');
    assert.equal(await el.locator('h2 a').getAttribute('href'), 'https://example.org/reports');
    assert.equal((await el.locator('pre code').innerText()).trimEnd(), 'orders.csv\nreturns.csv');
    assert.equal(await el.locator('li em').innerText(), 'Exclude');
  };
  await checkTask(current);
  await visit('/scopes?scope=' + monthly);
  assert.equal(await page.locator('.scope-title').innerText(), 'Export monthly reports');
  const scoped = page.locator(`[data-ready="${monthly}"] .notes-read`);
  await scoped.click();
  await checkTask(current);
  await reader.getByText('3 waiting').waitFor();
  await page.keyboard.press('Escape');
  await page.locator(`[data-ready="${monthly}"] a:focus`).waitFor();
  await visit('/');
  await page.locator('[data-queue="Ready"]').first().click();
  const readyRow = page.locator(`[data-item="ready:${monthly}"]`);
  await readyRow.click();
  assert.equal(await readyRow.locator('strong').innerText(), 'Export monthly reports');
  assert.equal(await readyRow.locator('a').count(), 0);
  await checkTask(page.locator(`.inbox-pane [data-ready="${monthly}"] .task-prose`));
  const pane = page.locator('.inbox-pane');
  await pane.getByText('3 waiting').waitFor();
  await pane.getByText('2 directly').waitFor();
  await pane.getByText('1 more indirectly').click();
  const indirect = pane.locator('.indirect .dependency');
  assert.equal(await indirect.locator('.note-path').textContent(), 'docs/translate');
  await indirect.press('Enter');
  await reader.getByText('Waiting on 2').waitFor();
  await reader.locator('.dependency').filter({hasText:'docs/manual'}).click();
  await reader.getByText('docs/template', {exact:true}).waitFor();
  await page.goBack();
  await reader.locator('.dependency:focus').filter({hasText:'docs/manual'}).waitFor();
  await page.keyboard.press('Escape');
  await pane.locator('.indirect[open] .dependency:focus').waitFor();
  assert.equal(await readyRow.getAttribute('aria-pressed'), 'true');
  await pane.getByText('History & evidence').click();
  await pane.getByText('Link to revision').waitFor();
  assert.equal(await reader.count(), 0);
  assert.equal(await pane.locator('.task-prose').count(), 1);
  await page.locator(`.inbox-pane [data-start="${monthly}"]`).click();
  assert.equal(await page.locator('[name=title]').inputValue(), taskTitle);
  assert.equal(await page.locator('[name=brief]').inputValue(), taskBrief.trim());
  await visit('/notes?flat=1');
  await standalone.waitFor();
  console.log('✔ Ready renders the TASK title and brief separately and preserves both in the composer');

  // A repeat visit to the same note must not overwrite the original
  // entry's focus, folds and scroll. Forward is still nested inspection.
  const dep = id => reader.locator('.dependency').filter({hasText:id});
  for (const source of ['deep link', 'board']) {
    if (source === 'board') {
      await visit('/notes?flat=1');
      await page.locator(`[data-note="${monthly}"] .notes-read`).click();
    } else {
      await visit('/memory?note=' + encodeURIComponent(monthly));
    }
    await reader.getByText('1 more indirectly').click();
    await dep('docs/translate').focus();
    const top = await reader.evaluate(el => el.scrollTop);
    await page.keyboard.press('Enter');
    await dep('docs/manual').click();
    assert.equal(await dep(monthly).locator('strong').innerText(), 'Export monthly reports');
    await dep(monthly).click();
    await reader.getByText('1 more indirectly').waitFor();
    if (await reader.locator('.indirect[open]').count()) await reader.getByText('1 more indirectly').click();
    await dep('docs/check').click();
    await dep(monthly).waitFor();
    await page.goBack();
    await dep('docs/check').and(reader.locator(':focus')).waitFor();
    await page.goForward();
    await dep(monthly).waitFor();
    assert.equal(await reader.locator('[data-delete]').count(), 0);
    await reader.getByRole('button', {name:'Back'}).waitFor();
    await page.keyboard.press('Escape');
    await dep('docs/check').waitFor();
    for (const focus of [monthly, 'docs/manual', 'docs/translate']) {
      await page.goBack();
      await reader.locator('.dependency:focus').filter({hasText:focus}).waitFor();
    }
    await reader.locator('.indirect[open]').waitFor();
    assert.equal(await reader.evaluate(el => el.scrollTop), top);
    await reader.locator('[data-delete]').waitFor();
    if (source === 'deep link') {
      // Leaving through an ordinary page link pushes, unlike Back/Escape.
      await reader.locator('.indirect summary').click();
      const scope = reader.getByRole('link', {name:'Open scope'});
      await scope.focus();
      const latest = await reader.evaluate(el => el.scrollTop);
      await scope.press('Enter');
      await page.locator(`.selected[data-scope="${monthly}"]`).waitFor();
      await page.goBack();
      await scope.and(reader.locator(':focus')).waitFor();
      assert.equal(await reader.locator('.indirect[open]').count(), 0);
      assert.equal(await reader.evaluate(el => el.scrollTop), latest);
    } else {
      const fold = reader.locator('.indirect summary');
      await fold.click();
      await reader.locator('.indirect:not([open])').waitFor();
      await page.goBack();
      await reader.waitFor({state:'hidden'});
      await page.goForward();
      await reader.locator('.indirect:not([open]) summary:focus').waitFor();
      // Forward should also reflect a later visit ending on a direct
      // dependency without activating it or changing any disclosure.
      await dep('docs/manual').focus();
      await reader.evaluate(el => { el.scrollTop = 0; });
      await page.goBack();
      await reader.waitFor({state:'hidden'});
      await page.goForward();
      await reader.locator('.dependency:focus').filter({hasText:'docs/manual'}).waitFor();
      assert.equal(await reader.evaluate(el => el.scrollTop), 0);
      assert.equal(await reader.locator('.indirect[open]').count(), 0);
    }
  }
  await note({ id:'docs/check/one', kind:'QUESTION', blocking:true, text:'May I ~~publish this\nnow~~ defer this?' });
  await note({ id:'docs/check/naming', kind:'QUESTION', text:'A long title '.repeat(60) });
  await visit('/memory?note=docs/check');
  assert.equal(await dep('docs/check/one').locator('strong').innerText(), 'May I defer this?');
  await visit('/scopes?scope=docs/check');
  const segment = page.locator('[data-note="docs/check/naming"] .note-path');
  assert(await segment.evaluate(el => el.scrollWidth <= el.clientWidth));
  console.log('✔ history entry isolation, Back/Forward controls, dependency Markdown and scope truncation');

  await visit('/notes?flat=1');
  await standalone.waitFor();
  // The sticky nav stays available far down Notes. Start at the first still.
  await page.setViewportSize({ width: 375, height: 680 });
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  assert(await page.evaluate(() => scrollY > innerHeight), 'expected a long, scrolled Notes page');
  await nav('How it works');
  const heading = guide.getByRole('heading', { name: 'How it works' });
  await heading.waitFor();
  await page.waitForFunction(() => scrollY === 0);
  assert(await heading.evaluate(el => {
    const { top, bottom } = el.getBoundingClientRect();
    return top >= document.querySelector('.topbar').getBoundingClientRect().bottom && bottom <= innerHeight;
  }), 'guide heading must be visible below the mobile nav');
  await page.screenshot({ path: `${screens}/how-mobile.png` });
  console.log('✔ scrolled mobile Notes → How it works opens at the top');

  await page.setViewportSize({ width: 1280, height: 900 });
  // Move is a separate operation in Notes, not part of the worked example.
  await note({ id: 'design', kind: 'TASK', text: 'Design the export screen' });
  await note({ id: 'design/layout', kind: 'DECISION', text: 'Show totals above the table.' });
  await nav('Notes');
  const design = page.locator('[data-scope="design"]');
  await design.click();
  await manage();
  await page.getByRole('button', { name: 'Move…' }).click();
  const path = page.getByLabel('New full path');
  const move = page.getByRole('button', { name: 'Move scope' });
  assert(await move.isDisabled());
  await path.fill('atlas');
  await move.click();
  await page.getByText(/atlas already exists/).waitFor();
  assert(await design.isVisible());
  const destination = 'atlas/ui/design';
  await path.fill(destination);
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.screenshot({ path: `${screens}/move-${colorScheme}.png` });
  }
  await move.click();
  await page.waitForURL(u => u.searchParams.get('scope') === destination);
  await page.locator(`.selected[data-scope="${destination}"]`).waitFor();
  await page.locator(`[data-note="${destination}/layout"]`).waitFor();
  assert.equal(await design.count(), 0);
  assert.deepEqual(errors, []);
  console.log('✔ Move refuses a collision, follows the new path and moves the subtree');

  // Discussions stops at navigation. The same path is a TASK, scope and workstream.
  const triage = 'fab/intake/triage-box';
  const writes = [];
  const recordWrite = req => { if (req.method() !== 'GET') writes.push(req.url()); };
  page.on('request', recordWrite);
  for (const [source, kind, ref] of [
    [`/memory?note=${triage}`, 'note', triage],
    [`/memory?note=${triage}/shape`, 'note', `${triage}/shape`],
    [`/memory?note=${triage}/keyed`, 'note', `${triage}/keyed`],
    [`/scopes?scope=${triage}`, 'scope', triage],
    [`/ws/${triage}`, 'workstream', triage],
  ]) {
    await visit(source);
    if (kind === 'scope') await manage();
    const link = page.getByRole('link', { name: 'Discussions', exact: true });
    const target = `/conversations?path=${encodeURIComponent(ref)}`;
    assert.equal(await link.getAttribute('href'), target);
    await link.click();
    await page.waitForURL(target);
  }
  page.off('request', recordWrite);
  assert.deepEqual(writes, []);
  console.log('✔ Discussions links for TASK, QUESTION, DECISION, scope and workstream navigate without writes');

  // A detour can unmount the whole queue, not just the reader.
  await visit('/notes?scope=fab');
  await manage();
  await page.getByRole('button', {name:'Needs you', exact:true}).click();
  const queueCard = page.locator('.notes-panel [data-note="fab/notes/follow-up"]');
  await queueCard.getByText('Other', {exact:true}).click();
  await queueCard.locator('textarea').fill('Not yet');
  const queueLink = queueCard.locator('.need-head a').first();
  await queueLink.evaluate(a => a.scrollIntoView({block:'center'}));
  const queueTop = await page.evaluate(() => scrollY);
  await queueLink.press('Enter');
  await reader.getByText('Open scope').click();
  await reader.waitFor({state:'hidden'});
  await page.goBack();
  await reader.locator('.history').waitFor();
  await page.keyboard.press('Escape');
  await queueLink.and(page.locator(':focus')).waitFor();
  assert.equal(await queueCard.locator('textarea').inputValue(), 'Not yet');
  assert.equal(await page.evaluate(() => scrollY), queueTop);
  // Ready elsewhere follows a tall queue. Force Ready to arrive first on
  // Back and check both automatic restoration and a user moving on.
  await page.setViewportSize({width:360, height:800});
  const elsewhere = page.locator('.notes-panel [data-start="dagger/engine/agent-events"]');
  for (const moveFocus of [false, true]) {
    await visit('/notes?scope=fab&panel=inbox');
    await elsewhere.scrollIntoViewIfNeeded();
    const top = await page.evaluate(() => scrollY);
    assert(top > 800);
    await elsewhere.press('Enter');
    await page.locator('#composer-start').waitFor();
    const resume = Promise.withResolvers();
    await page.route('**/v1/needs?scope=fab', async route => {
      await resume.promise;
      await route.continue();
    }, {times:1});
    const ready = page.waitForResponse('**/v1/ready?scope=fab');
    await page.goBack();
    await (await ready).finished();
    const back = page.getByText('Back to notes', {exact:true});
    await back.waitFor();
    if (moveFocus) await back.focus();
    resume.resolve();
    await elsewhere.waitFor();
    if (moveFocus) {
      assert(await back.evaluate(el => el.matches(':focus')));
    } else {
      await elsewhere.and(page.locator(':focus')).waitFor();
      assert.equal(await page.evaluate(() => scrollY), top);
      assert(await elsewhere.evaluate(el => el.getBoundingClientRect().bottom <= innerHeight));
    }
  }
  console.log('✔ Ready elsewhere restores after delayed questions unless focus moved');

  for (const sep of ['?', '#', '?scope=fab&kind=QUESTION#']) {
    await visit(`/notes${sep}note=fab%2Fnotes%2Ffollow-up`);
    await reader.getByText('Open scope').click();
    await reader.waitFor({state:'hidden'});
    await page.goBack();
    await reader.locator('.history').waitFor();
    await page.keyboard.press('Escape');
    await reader.waitFor({state:'hidden'});
    const filtered = sep.includes('kind');
    await page.locator(`.selected[data-scope="${filtered ? 'fab' : 'fab/notes'}"]`).waitFor();
    await page.locator('.notes-row[data-note="fab/notes/follow-up"]').waitFor();
    if (filtered) assert.equal(new URL(page.url()).searchParams.get('kind'), 'QUESTION');
  }
  console.log('✔ Needs you and cold readers retain parent or explicit filters after a scope detour');

  await visit('/notes?scope=fab');
  const shortcut = page.getByTitle('Ready to start', {exact:true});
  await shortcut.click();
  await page.getByRole('button', {name:'Filters'}).click();
  for (const state of ['DONE', 'DROPPED']) {
    await page.getByLabel('Stored state').selectOption(state);
    await page.locator('.notes-quick .on:text-is("All")').waitFor();
    assert.equal(new URL(page.url()).searchParams.has('ready'), false);
    assert.equal(new URL(page.url()).searchParams.get('status'), state);
    const total = Number((await shortcut.innerText()).split(' ').pop());
    await shortcut.click();
    await page.getByLabel('Stored state').selectOption('OPEN');
    await shortcut.and(page.locator('.on')).waitFor();
    assert.equal(await page.locator('.notes-row').count(), total);
    const before = page.url();
    await shortcut.click();
    assert.equal(page.url(), before);
    assert.equal(await page.locator('.notes-row').count(), total);
  }
  console.log('✔ Ready preserves Open, releases Done and Dropped and agrees with its target');

  // A waiting builder links to the same answer card on both pages.
  await page.setViewportSize({ width: 1440, height: 960 });
  await visit('/');
  const shape = page.locator(`[data-note="${triage}/shape"]`);
  await page.locator('[data-queue="Build"]').click();
  await page.locator(`[data-item="ws:${triage}"]`).click();
  for (const view of ['inbox', 'workstream']) {
    const link = page.locator('.waiting-on').getByRole('link', { name: 'shape', exact: true });
    await link.waitFor();
    if (view === 'workstream') await shape.waitFor();
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.screenshot({ path: `${screens}/${view}-${colorScheme}.png`, animations: 'disabled' });
    }
    await link.click();
    if (view === 'inbox') {
      await page.locator(`[id="answer-${triage}/shape"]:focus`).waitFor();
      await page.getByText('Open workstream').click();
      continue;
    }
    await page.locator('.need:target').waitFor();
    assert.equal(await page.locator('.need:target').getAttribute('data-note'), `${triage}/shape`);
  }
  await shape.getByRole('radio', { name: /One box/ }).check();
  assert.equal((await read(triage + '/shape')).note.kind, 'QUESTION');
  await shape.getByText('Send answer').click();
  await page.locator('.page-title-row').getByText('Gate', { exact: true }).waitFor();
  assert.equal(await page.locator('.waiting-on').count(), 0);
  assert.deepEqual(errors, []);
  console.log('✔ waiting in Build → Needs you from Home and workstream → answer → Gate');

  const preview = (await page.screenshot()).toString('base64');
  const uploads = Array.from({length: 16}, (_, i) => ({
    type: 'image/png', caption: `Preview ${i + 1}`, data: preview,
  }));
  const clip = async (width, height) => (await page.screenshot({clip: {x: 0, y: 0, width, height}})).toString('base64');
  uploads[2].data = await clip(320, 200);
  uploads[3].data = uploads[4].data = await clip(390, 844);
  uploads[3].caption = 'A longer explanation of the first alternative that wraps across multiple lines on a phone.';
  await note({ id: 'gallery', kind: 'TASK', text: 'Review screenshots' });
  // Give the choice list enough height to place Send under the
  // backdrop, not under the image, in the compact phone reader.
  await note({ id: 'gallery/layout', kind: 'QUESTION', text: 'Which layout?',
    options: ['First layout with separate tabs', 'Second layout with a sidebar', 'Third layout with cards', 'Last layout'],
    blocking: true, uploads });
  await page.setViewportSize({width: 390, height: 760});
  await visit('/');
  await page.locator('[data-queue="Questions"]').click();
  await page.locator('[data-item^="n:gallery/layout@"]').click();
  const gallery = page.locator('[data-note="gallery/layout"]');
  const thumb = gallery.locator('.private-thumb').first();
  await thumb.click();
  // Polling can reuse the same thumbnail elements for a newer revision.
  const originalSrc = await gallery.locator('.private-thumb img').last().evaluate(img => {
    const src = img.src;
    img.src = src + '#replacement';
    img.alt = 'Replacement';
    return src;
  });
  await page.keyboard.press('ArrowLeft');
  const viewer = page.locator('dialog.private-viewer');
  const image = viewer.locator('img');
  await image.waitFor();
  assert.equal(await image.evaluate(img => img.src), originalSrc);
  assert.match(await viewer.innerText(), /16 \/ 16/);
  assert.equal(await viewer.locator('p').innerText(), 'Preview 16');
  await viewer.getByRole('button', { name: 'Next' }).click();
  await image.waitFor();
  assert.equal(await viewer.locator('p').innerText(), 'Preview 1');

  // In reduced motion the rendered bounds are the final bounds. Check
  // the source pixel under an off-centre pointer, not just the zoom label.
  const fit = await image.boundingBox();
  const near = (actual, expected) => assert(Math.abs(actual - expected) < 1, `${actual} ≈ ${expected}`);
  const anchored = (box, x, y) => {
    assert(box.width > fit.width);
    near(box.x + (x - fit.x) * box.width / fit.width, x);
    near(box.y + (y - fit.y) * box.height / fit.height, y);
  };
  await page.mouse.click(128, 420);
  anchored(await image.boundingBox(), 128, 420);
  await page.mouse.click(128, 420);
  near((await image.boundingBox()).width, fit.width);
  await page.mouse.wheel(0, -160);
  await page.waitForFunction(w => document.querySelector('.private-viewer img').getBoundingClientRect().width > w, fit.width);
  const zoomed = await image.boundingBox();
  anchored(zoomed, 128, 420);
  await page.mouse.down();
  await page.mouse.move(200, 390, {steps: 4});
  await page.mouse.up();
  const crop = await image.boundingBox();
  near(crop.x, zoomed.x + 72);
  near(crop.y, zoomed.y - 30);
  assert.equal(await viewer.locator('p').innerText(), 'Preview 1');
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  assert.equal(await viewer.locator('p').innerText(), 'Preview 2');
  assert.deepEqual(await image.boundingBox(), crop, 'compare the same region');

  // Interrupt an animated return to fit at a deterministic frame.
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.waitForFunction(() => !matchMedia('(prefers-reduced-motion: reduce)').matches);
  const interrupted = await image.evaluate(img => {
    img.closest('dialog').querySelector('.viewer-zoom').click();
    const [motion] = img.getAnimations();
    motion.pause();
    motion.currentTime = 40;
    const before = img.getBoundingClientRect();
    img.dispatchEvent(new WheelEvent('wheel', {bubbles: true, deltaY: -120, clientX: 290, clientY: 360}));
    const after = img.getBoundingClientRect();
    return { before: before.toJSON(), after: after.toJSON() };
  });
  const { before, after } = interrupted;
  assert(before.width > fit.width && before.width < crop.width);
  assert(after.width > before.width);
  near(after.x + (290 - before.x) * after.width / before.width, 290);
  near(after.y + (360 - before.y) * after.height / before.height, 360);
  const cdp = await page.context().newCDPSession(page);
  const touch = (type, ...xs) => cdp.send('Input.dispatchTouchEvent', {
    type, touchPoints: xs.map((x, id) => ({ x, y: 375, id })),
  });

  // Touch down mid-zoom but don't spread until the transition finishes.
  // Even a small spread must enlarge the currently visible screenshot.
  await page.keyboard.press('0');
  await image.evaluate(img => {
    img.closest('dialog').querySelector('.viewer-zoom').click();
    const [motion] = img.getAnimations();
    motion.pause();
    motion.currentTime = 45;
  });
  await touch('touchStart', 115, 215);
  await image.evaluate(img => img.getAnimations()[0].finish());
  const settled = await image.boundingBox();
  await touch('touchMove', 110, 220);
  await touch('touchEnd');
  near((await image.boundingBox()).width, settled.width * 1.1);
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await page.keyboard.press('0');

  // Translation while contracting must not add zoom at the fit limit,
  // regardless of which pointer's move is delivered first.
  for (const direction of [-1, 1]) {
    await touch('touchStart', 130, 210);
    for (let i = 1; i <= 10; i++) {
      await touch('touchMove', 130 + (direction * 10 + 1) * i, 210 + direction * 10 * i);
    }
    await touch('touchEnd');
    near((await image.boundingBox()).width, fit.width);
  }
  await touch('touchStart', 115, 215);
  await touch('touchMove', 65, 265);
  await touch('touchEnd');
  const pinch = await image.boundingBox();
  anchored(pinch, 165, 375);
  near(pinch.width, 2 * fit.width);
  await touch('touchStart', 160);
  await touch('touchEnd');
  near((await image.boundingBox()).width, fit.width);
  await touch('touchStart', 80);
  await touch('touchMove', 270);
  await touch('touchEnd');
  assert.equal(await viewer.locator('p').innerText(), 'Preview 1');
  await page.keyboard.press('Escape');
  await viewer.waitFor({state: 'detached'});
  assert(await thumb.evaluate(el => el === document.activeElement));

  // Begin a pinch before the PNG arrives. Several moves must apply the
  // total span ratio just once, including motion while loading.
  const delayed = Promise.withResolvers();
  await page.route('**/delayed-preview.png', async route => {
    await delayed.promise;
    await route.fulfill({contentType: 'image/png', body: Buffer.from(preview, 'base64')});
  });
  const thumbImage = thumb.locator('img');
  const src = await thumbImage.evaluate(img => {
    const src = img.src;
    img.src = '/delayed-preview.png';
    return src;
  });
  await thumb.click();
  await touch('touchStart', 115, 215);
  await touch('touchMove', 113, 217);
  assert(await image.evaluate(img => img.hidden));
  delayed.resolve();
  await image.waitFor();
  await thumbImage.evaluate((img, src) => img.src = src, src);
  await page.unroute('**/delayed-preview.png');
  for (let i = 2; i <= 6; i++) await touch('touchMove', 115 - 2 * i, 215 + 2 * i);
  // Chromium may coalesce the last pointer moves until the next frame.
  await page.waitForFunction(w => document.querySelector('.private-viewer img').getBoundingClientRect().width >= w - 1, fit.width * 1.24);
  const spread = await image.boundingBox();
  anchored(spread, 165, 375);
  near(spread.width, fit.width * 1.24);

  // Switching to a smaller crop under the same fingers starts a new baseline.
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  await touch('touchMove', 103, 258);
  await touch('touchEnd');
  near((await image.boundingBox()).width, 320 * 155 / 124);
  await page.keyboard.press('0');
  await page.keyboard.press('+');
  assert((await image.boundingBox()).width > 320);
  await page.keyboard.press('1');
  near((await image.boundingBox()).width, 320);
  near((await image.boundingBox()).height, 200);

  // A shorter caption must not make a modest zoom fall below a new fit.
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  const portrait = await image.boundingBox();
  await image.dispatchEvent('wheel', {deltaY: -12, clientX: 190, clientY: 360});
  const detail = await image.boundingBox();
  assert(detail.width > portrait.width);
  for (const key of ['ArrowRight', 'ArrowLeft']) {
    await page.keyboard.press(key);
    await image.waitFor();
    assert.deepEqual(await image.boundingBox(), detail);
  }
  await page.mouse.click(10, 120);
  await viewer.waitFor({state: 'detached'});
  // Put a real answer under the backdrop, below the fitted image.
  await gallery.getByRole('radio', { name: /Last layout/ }).check();
  const lastLayout = gallery.getByText('Send answer');
  const spot = await lastLayout.evaluate(button => {
    button.closest('dialog').scrollBy(0, button.getBoundingClientRect().top - 610);
    const rect = button.getBoundingClientRect();
    const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2;
    if (!button.contains(document.elementFromPoint(x, y))) throw Error('answer not exposed');
    return { x, y };
  });
  const beforeDismiss = mutations.length;
  const touchBackdrop = () => cdp.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [spot]});
  for (const reducedMotion of ['reduce', 'no-preference']) {
    await page.emulateMedia({ reducedMotion });
    await thumb.click();
    await image.waitFor();
    await image.evaluate(img => Promise.all(img.getAnimations().map(a => a.finished)));
    assert(await viewer.evaluate((el, {x,y}) => document.elementFromPoint(x, y) === el, spot));
    await touchBackdrop();
    await touch('touchEnd');
    if (reducedMotion === 'no-preference') {
      // Hold the second tap across the closing animation. Its synthesized
      // click would land on the answer once the dialog is gone.
      await touchBackdrop();
      assert(await viewer.evaluate(el => el.classList.contains('closing')));
    }
    await viewer.waitFor({state: 'detached'});
    assert(await lastLayout.evaluate((el, {x,y}) => el.contains(document.elementFromPoint(x, y)), spot));
    if (reducedMotion === 'no-preference') await touch('touchEnd');
    assert.equal((await read('gallery/layout')).note.kind, 'QUESTION');
    assert.deepEqual(mutations.slice(beforeDismiss), [], 'backdrop tap must not submit an answer');
  }
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await cdp.detach();
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/answer') && r.ok()),
    lastLayout.click(),
  ]);
  await visit('/memory?note=gallery%2Flayout');
  await page.locator('.history .private-thumb').first().waitFor();
  assert.equal(await page.locator('.history .private-thumb').count(), 32);
  assert.deepEqual(errors, []);
  console.log('✔ keyboard and mobile previews, return to answer and revisit both revisions');

  // Evidence remains navigable from another scope after a move. The
  // selected caption belongs to revision 3, even for identical pixels.
  const output = { id: 'gallery/export/check', kind: 'RESULT', text: 'Menu' };
  await note({ id: 'gallery/export', kind: 'TASK', text: 'Review export' });
  await note(output);
  await note(output);
  await note({ ...output, text: 'Menu details.\n\n'.repeat(100), uploads: uploads.slice(0, 2) });
  const selection = (await read(output.id)).note.citation + ':image:2';
  await note({ id: 'docs/view', kind: 'DECISION', text: 'Use the menu', evidence: [selection] });
  const chosen = (await read('docs/view')).note.citation;
  await note({ id: 'gallery/export', kind: 'TASK', text: 'Review export', status: 'DONE', evidence: [output.id, chosen] });
  await note({ ...output, text: 'Replacement', uploads: uploads.slice(2, 3) });
  const moved = await page.request.post('/v1/scopes/gallery%2Fexport/move', { data: { to: 'archive/export' } });
  assert.equal(moved.status(), 200, await moved.text());
  await visit('/memory?note=archive%2Fexport');
  await reader.getByRole('link', { name: 'DECISION docs/view · rev 1' }).click();
  await reader.getByRole('link', { name: /archive\/export\/check · rev 3 · image #2/ }).click();
  const checkLanding = async () => {
    await reader.locator('.pinned-image img').evaluate(img => img.decode());
    assert(await reader.evaluate(el => {
      const frame = el.querySelector('.pinned-image').getBoundingClientRect();
      return frame.top >= el.querySelector('.reader-bar').getBoundingClientRect().bottom &&
        frame.bottom <= el.getBoundingClientRect().bottom;
    }), 'selected image and caption above the fold');
    assert.equal(await reader.locator('.reader-actions .mono').innerText(), selection);
  };
  await checkLanding();
  await page.reload();
  await checkLanding();
  assert.match(await reader.innerText(), /Image #2 · Preview 2/);
  assert.doesNotMatch(await reader.innerText(), /Replacement|Preview 1|Preview 3/);
  assert.equal(await reader.locator('.private-thumb').count(), 1);
  await reader.locator('.private-thumb').click();
  await image.waitFor();
  assert.equal(await viewer.getByRole('button', { name: 'Next' }).count(), 0);
  await page.keyboard.press('Escape');
  await viewer.waitFor({state: 'detached'});
  assert(await reader.isVisible());
  await reader.getByText('View full revision').click();
  await reader.getByText('1 · Preview 1', {exact: true}).waitFor();
  assert.equal(await reader.locator('.private-thumb').count(), 2);
  assert(await reader.evaluate(el => el.scrollWidth <= el.clientWidth));
  console.log('✔ moved TASK → decision → pinned image, reload and full revision');
  await visit('/memory?note=archive%2Fexport%2Fcheck');
  await reader.locator('[data-delete="note:archive/export/check"]').click();
  await page.locator('.modal-body').getByText('docs/view · rev 1 will lose access to archive/export/check · rev 3 · image #2', {exact: true}).waitFor();
  console.log('✔ deletion preview warns about the surviving decision’s image citation');

  const download = 'atlas/download', titleText = 'Do **~~not~~** download orders';
  const diagram = 'Orders ──→ Date filter ──→ ' + ' '.repeat(42) + 'CSV';
  const original = `**Monthly export**\n\n\`\`\`text\n${diagram}\n\`\`\`\n\n` + 'Keep this paragraph.\n\n'.repeat(75) + 'End of task.';
  const create = await page.request.post('/v1/workstreams', { data: { path: download, title: titleText, repo: 'sample/atlas', brief: original } });
  assert.equal(create.status(), 201, await create.text());
  await visit(`/scopes?scope=${download}`);
  const openTask = page.locator(`[data-note="${download}"] .notes-read`);
  assert.match(await openTask.innerText(), /Do download orders/);
  await openTask.click();
  await reader.getByText('End of task.').waitFor();
  assert.equal(await reader.locator('pre code').innerText().then(s => s.trim()), diagram);
  assert(await reader.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.reload();
  await reader.getByText('Monthly export').waitFor();
  await reader.getByLabel('Close note').click();
  await page.locator(`[data-scope="${download}"].selected`).waitFor();
  await visit(`/ws/${download}`);
  assert.equal(await page.locator('h1.page-title strong del').innerText(), 'not');
  const instructions = page.locator('.instructions');
  await instructions.locator('summary').click();
  assert.equal(await instructions.locator('.instruction').count(), 1);
  for (const text of ['Full steer. '.repeat(60) + '**End of first steer**', '```\nSteer from the owner: example\n```\n\nSecond steer.']) {
    const res = await page.request.post(`/v1/workstreams/${encodeURIComponent(download)}/steer`, {data: {text}});
    assert.equal(res.status(), 202, await res.text());
  }
  await instructions.getByText('2 steers').waitFor();
  assert.deepEqual(await instructions.locator('.instruction-label').allTextContents(), ['Original request', 'Steer 1', 'Steer 2']);
  assert.equal(await instructions.getByText('End of task.').count(), 1);
  await instructions.locator('strong').filter({hasText: 'End of first steer'}).waitFor();
  await instructions.getByText('Second steer.').waitFor();
  assert(await instructions.evaluate(el => el.scrollWidth <= el.clientWidth));
  const steerDraft = page.locator('.steer-input');
  await steerDraft.fill('Keep this draft');
  await instructions.locator('.task-link').click();
  await reader.getByText('End of task.').waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  assert.equal(await steerDraft.inputValue(), 'Keep this draft');
  assert(await instructions.locator('details[open]').count());
  const relay = async (key, text, choice) => {
    const id = `${download}/${key}`;
    await note({ id, kind: 'QUESTION', text, options: [choice, 'Other files'] });
    const result = await page.request.post(`/v1/notes/${encodeURIComponent(id)}/answer`, {data: { answer: choice }});
    assert(result.ok(), await result.text());
  };
  await relay('pattern', 'Which **files**?', '*.*');
  await instructions.getByText('Answer: *.*', {exact:true}).waitFor();
  await instructions.locator('.instruction:last-child strong').getByText('files').waitFor();
  await relay('ambiguous', 'Example:\nAnswer: *.*\n\nWhat else?', '**/cache/**');
  await instructions.getByText('4 steers').waitFor();
  assert.match(await instructions.locator('.instruction').last().innerText(), /Answer: \*\.\*.*Answer: \*\*\/cache\/\*\*/s);
  await instructions.locator('strong').filter({hasText: 'End of first steer'}).waitFor();
  await visit('/memory?scope=' + download);
  assert.equal(await page.locator(`[data-note="${download}"] .scope-title`).innerText(), 'Do download orders');
  assert.deepEqual(errors, []);
  console.log('✔ mobile long TASK, deep link, diagrams, two full steers and retained draft');

  await visit('/notes?kind=DECISION&q=' + encodeURIComponent('**/cache/**'));
  assert.equal(await page.locator(`[data-note="${download}/ambiguous"] .scope-title`).innerText(), '**/cache/**');

  // A historical hit is not a current hit. A label must narrow the branch,
  // not replace it, and a shared string prefix is not a parent path.
  const finance = ['finance'];
  const record = (id, text, labels = finance) => note({id, kind:'DECISION', text, labels});
  const cents = 'ledger/sales/us/rule';
  await record(cents, 'Invoice totals\n' + 'An example. '.repeat(90) + 'Keep fractional cents until rounding.');
  await record('ledger/sales/old', 'Old rounding');
  await record('ledger/sales/old', 'Replaced');
  await record('ledger/sales/eu/rule', 'Transfer rounding', ['bank']);
  await record('ledger/sales-tax/us/rule', 'Tax rounding');
  await record('ledger/shared', 'Inherited rounding');
  // Both delimiters would be outside a raw-source excerpt. The live
  // sentence must still match without reviving any of the deleted text.
  await record('ledger/sales/withdrawn', 'New policy\n\n~~' + 'Old. '.repeat(50) + 'Apply rounding immediately. ' + 'Old. '.repeat(50) + '~~ Keep **precision**.');
  await visit('/notes?kind=DECISION&q=precision');
  const withdrawn = page.locator('[data-note="ledger/sales/withdrawn"] .hit-context');
  assert.match(await withdrawn.innerText(), /Keep precision/);
  assert.doesNotMatch(await withdrawn.innerText(), /Old|rounding|\*\*/);
  await visit('/notes?kind=DECISION&q=always+suggested');
  const pathField = page.locator('[data-note="fab/intake/one-box/path-field"]');
  await pathField.getByText('you', {exact:true}).waitFor();
  assert.match(await pathField.locator('.prior-question').innerText(), /always suggested/);
  await page.locator('#note-search').fill('brief');
  const questions = page.getByTitle('Questions', {exact:true}).and(page.locator('.notes-quick a'));
  const count = Number((await questions.innerText()).split(' ').pop());
  await questions.click();
  await page.getByLabel('Remove kind: Question', {exact:true}).waitFor();
  assert.equal(await page.locator('#note-search').inputValue(), 'brief');
  assert.equal(await page.locator('.notes-row').count(), count);
  await visit('/notes?scope=ledger/sales');
  await page.locator('#note-search').waitFor();
  await page.keyboard.press('/');
  await page.keyboard.type('ROUNDING');
  await page.getByRole('button', {name:'Filters'}).click();
  await page.getByLabel('Kind', {exact:true}).selectOption('DECISION');
  const matches = page.locator('.notes-row');
  assert.deepEqual((await matches.evaluateAll(els => els.map(el => el.dataset.note))).sort(), ['ledger/sales/eu/rule', cents]);
  await page.getByLabel('Label', {exact:true}).selectOption('finance');
  await page.getByLabel('Stored state').selectOption('OPEN');
  const context = matches.locator('.hit-context');
  assert.match(await context.innerText(), /Keep fractional cents until rounding/);
  assert.equal(await context.locator('mark').innerText(), 'rounding');
  await matches.locator('.notes-read').press('Enter');
  await reader.getByText('Link to revision').waitFor();
  await page.reload();
  await reader.getByText('Link to revision').waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await context.waitFor();
  assert.equal(await matches.getAttribute('data-note'), cents);
  await page.getByLabel('Stored state').selectOption('DONE');
  await page.getByText('No matching notes.').waitFor();
  await page.getByLabel('Stored state').selectOption('OPEN');
  await page.getByText('Search all projects').click();
  await page.getByText('3 matches').waitFor();
  assert.equal(await matches.count(), 3);
  // Type before the root has painted. The old field must not put the
  // previous scope back in the URL or drop hits in a sibling branch.
  await page.goBack();
  await page.locator('.selected[data-scope="ledger/sales"]').waitFor();
  await context.waitFor();
  await page.evaluate(() => {
    document.querySelector('.notes h1 a').click();
    const input = document.getElementById('note-search');
    input.value = 'tax rounding';
    input.dispatchEvent(new Event('input', {bubbles:true}));
  });
  await page.locator('[data-note="ledger/sales-tax/us/rule"]').waitFor();
  assert.equal(new URL(page.url()).searchParams.has('scope'), false);
  assert.deepEqual(errors, []);
  console.log('✔ complete current-body search, scoped label intersection, excerpts and cold reader return');
});
