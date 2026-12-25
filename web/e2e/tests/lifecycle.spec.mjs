// Against a fresh demo ledger, never a live server. MACHINE, TRACE_PHASES and
// GATE_CHOICES come from the factory itself (fab-dev/browser-base).
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';
import { notesPage } from '../notes.mjs';

test.use({ demo: { settle: '1s' } });

test('How it works against the machine, then the demo through the owner merge', async ({ browser, fab: url, screens }) => {
  const { page, errors, mutations, reader, answered, visit, nav, manage, note, read } = await notesPage(browser, url);
  const guide = page.locator('.guide');
  await visit('/');
  await nav('How it works');
  await guide.waitFor();
  assert.equal(page.url(), url + '/how-it-works');
  await visit('/how-it-works');
  await guide.getByRole('heading', { name: 'How it works' }).waitFor();

  const btn = name => guide.getByRole('button', { name, exact: true });
  const press = async name => {
    await btn(name).press('Enter');
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow after ${name}`);
  };
  const choose = async name => {
    await guide.getByRole('radio', { name: new RegExp('^' + name) }).press('Space');
    await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))));
    await expect(btn('Send answer')).toBeEnabled();
    await press('Send answer');
  };
  const active = guide.locator('.station.active');
  const phase = async expected => {
    await expect(active).toHaveAttribute('data-phase', expected);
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
  await press('Accept');
  await expect(guide.locator('.deferred')).toHaveText(/not started.*CSV or JSON.*later.*proposes a blocking question.*Save question for later.*atlas\/export\/format/s, { useInnerText: true });
  await press('See in Atlas');
  const sampleBrief = guide.locator('.brief-sample');
  const scopeTask = guide.locator('.atlas [data-note="atlas/export"]');
  const checkBrief = async (title, detail) => {
    await expect(guide.locator('.atlas h2')).toHaveText(title, { useInnerText: true });
    const notes = await sampleBrief.innerText();
    assert(!notes.includes(title));
    assert.match(notes, /Use UTC/);
    assert(notes.includes(detail));
    assert.doesNotMatch(notes, /Skip blanks/);
  };
  await checkBrief('Export orders', 'Which format?');
  await expect(scopeTask.getByText('blocked', { exact: true })).toBeVisible();
  await expect(guide.locator('.atlas').getByText('blocking', { exact: true })).toBeVisible();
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
  await expect(answerCard).toHaveText(/blocking/, { useInnerText: true });
  await expect(guide.locator('.task-slot')).toHaveText(/blocked/, { useInnerText: true });
  const tether = async () => {
    const box = selector => guide.locator(selector).boundingBox();
    const [task, line, format, docs] = await Promise.all(['.task-slot', '.tether', '.answer-slot', '.dependent'].map(box));
    assert.equal(task.y + task.height, line.y);
    assert.equal(line.y + line.height, format.y);
    assert(docs.y >= format.y + format.height);
    await expect(guide.locator('.dependent')).toHaveText(/waits for atlas\/export.*blocked/s, { useInnerText: true });
  };
  await press('Show connections');
  await tether();
  await choose('CSV');
  await answerCard.getByRole('img', {name:'DECISION'}).waitFor();
  await expect(answerCard).toHaveText(/CSV.*you.*rev 2/s, { useInnerText: true });
  await expect(guide.locator('.task-slot')).toHaveText(/Ready.*Not started/s, { useInnerText: true });
  await tether();
  await expect(guide.locator('.scope-tree')).toHaveText(/proposes a blocking question.*Save question for later.*locale.*inherited.*import\/dates.*outside/s, { useInnerText: true });
  await press('rev 2 · just now');
  await expect(guide.locator('.leader:visible')).toHaveCount(5);
  await expect(guide.locator('.latest')).not.toHaveText(/OPEN/, { useInnerText: true });
  await press('Schema');
  const resolved = await schema();
  await press('1 · Question');
  assert.deepEqual(await schema(), asking);
  await press('2 · Decision');
  assert.deepEqual(await schema(), resolved);
  await press('Card');
  await press('rev 2 · just now');
  await expect(guide.locator('.prev-rev')).toHaveText(/Which format.*rev 1/s, { useInnerText: true });
  await expect(guide.locator('.anatomy [data-note="atlas/export/format"]')).toHaveCount(2);
  await press('Back to task');
  await press('Start…');
  await expect(active).toHaveCount(0);
  const selectRepo = async () => {
    const repo = guide.getByRole('combobox');
    await expect(repo).toHaveValue('');
    await expect(btn('Start')).toBeDisabled();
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
    await expect(guide.locator('.origin .evidence:visible')).toHaveCount(Number(i === 8));
    if (i === 8) await expect(guide.locator('.origin')).toHaveText(/done.*atlas#42/s, { useInnerText: true });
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
    if (from === 'gate') await expect(guide.locator('.hold')).toHaveText(/skip review without marking drafts ready/, { useInnerText: true });
    if (from === 'deliver') await expect(guide.locator('.hold')).toHaveText(/Already-ready PRs stay ready/, { useInnerText: true });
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
    await expect(edge(from, 'abandoned')).toHaveCount(1);
    await expect(guide.locator('path[data-to=abandoned]')).toHaveCount(1);
    await expect(guide.locator('path[data-from=abandoned]')).toHaveCount(0);
    assert((await pathLabels()).includes(cause));
    assert(!(await pathLabels()).includes('Retry'));
    await expect(guide.locator('.origin')).toHaveText(/dropped/, { useInnerText: true });
  };
  const override = async label => {
    await expect(edge('gate','deliver')).toHaveCount(1);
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
  const pullUrl = number => `https://github.com/sample/atlas/pull/${number}`;
  for (const [action, number] of [['Retry after reopening', 42]]) {
    await press('PR closed');
    await expect(activity.locator('.chip-closed')).toHaveText('atlas #42', { useInnerText: true });
    await press(action);
    await phase('deliver');
    await expect(activity.locator('.chip-open')).toHaveText(`atlas #${number}`, { useInnerText: true });
    await press('Merge on GitHub');
    await press('Next frame');
    await phase('done');
    await expect(guide.locator('.origin .evidence')).toHaveText(`sample/atlas#${number}`, { useInnerText: true });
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
    if (action === 'Retry') await expect(edge('failed','build')).toHaveCount(1);
    if (action === 'Yes') {
      await activity.getByRole('img', {name:'DECISION'}).waitFor();
      await expect(activity).toHaveText(/Include cancelled orders\?.*Yes/s, { useInnerText: true });
    }
  }
  await expect(activity).toHaveText(/Ready/, { useInnerText: true });
  await page.setViewportSize({width: 375, height: 800});
  await press('Scopes');
  await expect(scopeTask.getByText('dropped', { exact: true })).toBeVisible();
  await expect(guide.locator('.external-wait:visible')).toHaveText(/docs\/help.*Ready/s, { useInnerText: true });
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
  await expect(answerCard).toHaveText(/Which format.*JSON/s, { useInnerText: true });
  await press('Conversations');
  await expect(guide.getByLabel('Task title')).toHaveValue(title);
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
  await expect(guide.locator('.origin')).toHaveText(/Export orders.*done.*atlas#42/s, { useInnerText: true });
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
  await expect(guide.locator('.origin')).toHaveText(/you.*repo:sample\/atlas/s, { useInnerText: true });
  await press('Next frame');
  await expect(activity).toHaveText(/JSON.*export.json/s, { useInnerText: true });
  await press('Waiting on you');
  const cancelled = guide.locator('[data-note="atlas/export/cancelled"]');
  await expect(cancelled).toHaveText(/Include cancelled orders/, { useInnerText: true });
  await press('Explore routes');
  await press('Done');
  await press('Notes');
  await press('Answer');
  await phase('build');
  await choose('No');
  await phase('build');
  await cancelled.getByRole('img', {name:'DECISION'}).waitFor();
  await expect(cancelled).toHaveText(/Include cancelled orders\?.*No.*you/s, { useInnerText: true });
  await press('Notes');
  await cancelled.getByRole('img', {name:'DECISION'}).waitFor();
  await expect(cancelled).toHaveText(/Include cancelled orders\?.*No.*you/s, { useInnerText: true });
  await press('Workstreams');
  await phase('build');
  for (let i = 0; i < 3; i++) await press('Next frame');
  await press('Merge on GitHub');
  await press('Next frame');
  for (const chapter of ['Notes', 'Scopes', 'Workstreams']) {
    await press(chapter);
    await expect(guide.locator('[data-note="atlas/export"]')).toHaveText(/Download orders.*done.*atlas#42/s, { useInnerText: true });
  }
  await phase('done');
  await press('Steer · add refunds');
  await expect(activity).toHaveText(/Brief · add refunds/, { useInnerText: true });
  await expect(guide.locator('.origin .evidence')).toHaveCount(0);
  for (let i = 0; i < 3; i++) await press('Next frame');
  await press('Merge on GitHub');
  await press('Next frame');
  await phase('done');
  await press('Notes');
  const taskCard = guide.locator('[data-note="atlas/export"]');
  await expect(taskCard.locator('.note-card-text')).toHaveText(title, { useInnerText: true });
  await expect(taskCard).toHaveText(/done.*atlas#42.*atlas#43.*rev 5/s, { useInnerText: true });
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
  await expect(scopeTask.getByText('done', { exact: true })).toBeVisible();
  const branchLabel = 'branch:fab/atlas/export/1-download-orders-for-customers-in-every-r';
  await expect(cancelled.locator('.label')).toHaveText(branchLabel, { useInnerText: true });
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
  await expect(guide.locator('a')).toHaveCount(0);
  assert.deepEqual(mutations, []);

  // Follow the guide's example. The API stands in for the chief's writes.
  const task = 'atlas/export', question = `${task}/format`;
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
  await nav('Notes');
  await page.getByTitle('Expand atlas', {exact:true}).press('Enter');
  const scope = page.locator(`.branch-folder[data-scope="${task}"]`);
  await scope.waitFor();
  const results = page.getByTitle(`Results · ${task}`, {exact:true});
  await expect(results).toHaveText('1', { useInnerText: true });
  await results.press('Enter');
  await page.locator(`[data-note="${task}/sample"] .note-mark[aria-label="RESULT"]`).waitFor();
  await expect(page.locator('article.notes-row')).toHaveCount(1);
  await expect(page.locator('.notes-fields')).toHaveCount(0);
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
  await expect(brief).toHaveText(/Use UTC/, { useInnerText: true });
  await expect(brief).not.toHaveText(/Skip blanks|Export orders/, { useInnerText: true });
  await manage();
  await page.getByRole('button', {name:'Needs you', exact:true}).click();
  await page.locator('.question-sections .section').filter({hasText:'Open questions'}).locator(`[data-note="${question}"]`).waitFor();
  await nav('Home');
  // The question holds up a TASK, not active work: not in Needs you.
  await page.locator('[data-queue="Needs you"]').click();
  await page.locator('[data-tab="Needs you"][aria-pressed=true]').waitFor();
  const formatRow = page.locator(`[data-item^="n:${question}@"]`);
  await expect(formatRow).toHaveCount(0);
  await expect(page.locator(`.floor-need[data-need="${question}"]`)).toHaveCount(0);
  await page.locator('[data-tab="Questions"]').click();
  await formatRow.click();
  const card = page.locator(`[data-note="${question}"]`);
  await card.waitFor();
  assert((await read(task)).note.blocked);
  const start = page.locator(`.inbox-pane [data-start="${task}"]`);
  await expect(page.locator(`[data-start="${task}"]`)).toHaveCount(0);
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
  await expect(page.locator('[name=path]')).toHaveValue(task);
  await expect(page.locator('[name=repo]')).toHaveValue('');
  await expect(page.locator('[name=brief]')).toHaveValue('');
  await expect(page.locator('[name=base]')).toHaveValue('main');
  await page.locator('[name=repo]').fill('sample/atlas');
  assert(!(await read(task)).note.workstream);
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
  await expect(sampleCard).toHaveText(/4 of 120.*check:recount/s, { useInnerText: true });
  await expect(sampleCard).not.toHaveText(/open|done|blocked|answer/i, { useInnerText: true });
  const decisions = page.locator('.notes-collection');
  const decision = decisions.locator(`[data-note="${followUp}"]`);
  await decision.waitFor();
  const historyRequests = [];
  const trackHistory = req => { if (req.url().includes('/v1/notes/')) historyRequests.push(req.url()); };
  page.on('request', trackHistory);
  await page.reload();
  await expect(decision.locator('.prior-question')).toHaveText('Include cancelled orders?', { useInnerText: true });
  await expect(decision.locator('.scope-title')).toHaveText('Yes', { useInnerText: true });
  await page.getByRole('button', {name:'Filters'}).click();
  await page.getByLabel('Label', {exact:true}).selectOption(labels[0]);
  await decision.waitFor();
  await expect(decisions.locator('article')).toHaveCount(1);
  await page.getByLabel('Label', {exact:true}).selectOption('');
  const standalone = page.locator('.notes-collection [data-note="atlas/locale"]');
  await expect(standalone.locator('.scope-title')).toHaveText('Use UTC', { useInnerText: true });
  await expect(standalone.locator('.prior-question')).toHaveCount(0);
  assert.deepEqual(historyRequests, []);
  page.off('request', trackHistory);
  await note({ id: followUp, kind: 'DECISION', by: 'USER', text: 'Only partials' });
  await page.reload();
  await expect(decision.locator('.scope-title')).toHaveText('Only partials', { useInnerText: true });
  await expect(decision.locator('.prior-question')).toHaveCount(0);
  assert.equal((await read(followUp)).history[2].text, 'Yes');
  await decisions.locator('[data-note="fab/ui/theme-default"]').getByText('check:themes').waitFor();
  await decisions.locator(`[data-note="${question}"] .notes-read`).click();
  await page.locator('.history > .note-body').getByText('Which format?').waitFor();
  await expect(reader.locator('.history > .note-body .note-card-text')).toHaveText('CSV', { useInnerText: true });
  await reader.locator('.reader-bar').getByRole('img', {name:'DECISION'}).waitFor();
  await reader.locator('.rev summary').getByRole('img', {name:'QUESTION'}).waitFor();
  await page.keyboard.press('Escape');
  await decision.locator('.notes-read').click();
  await reader.getByText('Only partials', {exact:true}).waitFor();
  await expect(reader.locator('.history > .note-body .note-card-question')).toHaveCount(0);
  await answered.locator('summary').click();
  await expect(answered.locator('.note-card-question')).toHaveText('Include cancelled orders?', { useInnerText: true });
  await expect(answered.locator('.note-card-text')).toHaveText('Yes', { useInnerText: true });
  await reader.getByLabel('Close note').click();
  await standalone.locator('.notes-read').click();
  await reader.getByText('Use UTC', {exact:true}).waitFor();
  await expect(reader.locator('.note-card-question')).toHaveCount(0);
  await page.goBack();
  await reader.waitFor({state:'hidden'});
  assert.deepEqual(errors, []);
});

test('questions and TASKs read the same in cards, forms and the reader', async ({ browser, fab: url, screens }) => {
  const { page, errors, reader, current, answered, visit, nav, note, read } = await notesPage(browser, url);
  await note({ id: 'docs/help', kind: 'TASK', text: 'Document export' });
  await note({ id: 'atlas/locale', kind: 'DECISION', text: 'Use UTC' });
  const standalone = page.locator('.notes-collection [data-note="atlas/locale"]');
  // Read the same question in a button, the answer form and the reader.
  // The owner's choice is literal even after another edit supersedes it.
  const files = 'docs/help/files';
  const opening = 'Which **files** should we export? See the [guide](https://example.org/guide). Keep the existing names.';
  const prose = opening + '\n\nI recommend **all files**.\n\n## Examples\n\n- `orders.csv`\n- *Refunds*\n\n```txt\n*.*\n```';
  await note({ id: files, kind: 'QUESTION', text: prose, options: ['*.*', '*'], recommended: '*.*' });
  const checkProse = async container => {
    const body = container.locator('.markdown');
    await expect(body.locator('p').first()).toHaveText('Which files should we export? See the guide. Keep the existing names.', { useInnerText: true });
    await expect(body.locator('strong')).toHaveText(['files', 'all files']);
    await expect(container.getByRole('heading')).toHaveText(['Examples']);
    await expect(body.locator('a')).toHaveAttribute('href', 'https://example.org/guide');
    await expect(body.locator('li em')).toHaveText('Refunds', { useInnerText: true });
    assert.equal((await body.locator('pre code').innerText()).trim(), '*.*');
  };
  const wrapped = 'docs/help/wrapped';
  await note({ id: wrapped, kind: 'QUESTION', text: 'Should [we][link] **keep\nall files**?\n\n[link]: https://example.org' });
  await visit('/notes?q=' + wrapped);
  await expect(page.locator('.scope-title')).toHaveText('Should we keep', { useInnerText: true });
  await visit('/scopes?scope=' + files);
  const rail = page.locator(`.need[data-note="${files}"]`);
  await rail.getByRole('radio', {name:'*', exact:true}).check();
  await rail.getByLabel('Answer', {exact:true}).fill('context');
  await rail.getByRole('link', {name:'Read note & history'}).click();
  const field = reader.getByLabel('Answer', {exact:true});
  await expect(field).toHaveValue('context');
  await expect(reader.getByRole('radio', {name:'*', exact:true})).toBeChecked();
  await reader.getByRole('radio', {name:'Other'}).check();
  await field.fill('free text');
  await reader.getByText('Link to revision').click();
  await reader.getByText('pinned').waitFor();
  await expect(reader.locator('textarea, input, [data-delete]')).toHaveCount(0);
  await page.goBack();
  await expect(field).toHaveValue('free text');
  await expect(reader.getByRole('radio', {name:'Other'})).toBeChecked();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await expect(rail.getByLabel('Answer', {exact:true})).toHaveValue('free text');
  assert.equal((await read(files)).note.kind, 'QUESTION');
  await visit('/#answer-' + files);
  await expect(page.locator(`[data-item^="n:${wrapped}@"] strong`)).toHaveText('Should we keep', { useInnerText: true });
  const compact = page.locator(`[data-item^="n:${files}@"]`);
  await expect(compact).toHaveText(/Which files should we export\? See the guide/, { useInnerText: true });
  await expect(compact.locator('a, .markdown')).toHaveCount(0);
  const form = page.locator(`.inbox-question[data-note="${files}"]`);
  await checkProse(form);
  await form.getByRole('radio', { name: /^\*\.\*/ }).check();
  await form.getByText('Send answer').click();
  const receipt = page.locator(`[data-answered="${files}"]`);
  await checkProse(receipt);
  await expect(receipt.locator('.answer-quote')).toHaveText('*.*', { useInnerText: true });
  assert.equal((await read(files)).note.text, '*.*');
  await visit('/scopes?scope=' + files);
  await expect(page.locator('.scope-title')).toHaveText('*.*', { useInnerText: true });
  await visit('/memory?note=' + files);
  await checkProse(current.locator('.note-card-question'));
  await expect(current.locator('.note-card-text')).toHaveText('*.*', { useInnerText: true });
  await note({ id: files, kind: 'DECISION', by: 'USER', text: 'Include **everything**.' });
  await page.reload();
  await expect(current.locator('.note-card-text strong')).toHaveText('everything', { useInnerText: true });
  await answered.locator('summary').click();
  await checkProse(answered.locator('.note-card-question'));
  await expect(answered.locator('.note-card-text')).toHaveText('*.*', { useInnerText: true });
  await reader.getByLabel('Close note').click();
  await visit('/memory?note=' + wrapped);
  await field.fill('Use the defaults');
  const answeredHere = reader.getByText('Send answer');
  const recorded = page.waitForRequest(req => req.url().endsWith('/answer') && req.method() === 'POST');
  await answeredHere.click();
  assert.equal((await recorded).postDataJSON().answer, 'Use the defaults');
  await reader.locator('[data-answered]').waitFor();
  await reader.locator('.reader-bar [aria-label="DECISION"]').waitFor();
  await expect(answeredHere).toHaveCount(0);
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});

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
    await expect(el.locator('h2 strong')).toHaveText('monthly', { useInnerText: true });
    await expect(el.locator('h2 a')).toHaveAttribute('href', 'https://example.org/reports');
    assert.equal((await el.locator('pre code').innerText()).trimEnd(), 'orders.csv\nreturns.csv');
    await expect(el.locator('li em')).toHaveText('Exclude', { useInnerText: true });
  };
  await checkTask(current);
  await visit('/scopes?scope=' + monthly);
  await expect(page.locator('.scope-title')).toHaveText('Export monthly reports', { useInnerText: true });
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
  await expect(readyRow.locator('strong')).toHaveText('Export monthly reports', { useInnerText: true });
  await expect(readyRow.locator('a')).toHaveCount(0);
  await checkTask(page.locator(`.inbox-pane [data-ready="${monthly}"] .task-prose`));
  const pane = page.locator('.inbox-pane');
  await pane.getByText('3 waiting').waitFor();
  await pane.getByText('2 directly').waitFor();
  await pane.getByText('1 more indirectly').click();
  const indirect = pane.locator('.indirect .dependency');
  await expect(indirect.locator('.note-path')).toHaveText('docs/translate');
  await indirect.press('Enter');
  await reader.getByText('Waiting on 2').waitFor();
  await reader.locator('.dependency').filter({hasText:'docs/manual'}).click();
  await reader.getByText('docs/template', {exact:true}).waitFor();
  await page.goBack();
  await reader.locator('.dependency:focus').filter({hasText:'docs/manual'}).waitFor();
  await page.keyboard.press('Escape');
  await pane.locator('.indirect[open] .dependency:focus').waitFor();
  await expect(readyRow).toHaveAttribute('aria-pressed', 'true');
  await pane.getByText('History & evidence').click();
  await pane.getByText('Link to revision').waitFor();
  await expect(reader).toHaveCount(0);
  await expect(pane.locator('.task-prose')).toHaveCount(1);
  await page.locator(`.inbox-pane [data-start="${monthly}"]`).click();
  await expect(page.locator('[name=title]')).toHaveValue(taskTitle);
  await expect(page.locator('[name=brief]')).toHaveValue(taskBrief.trim());
  await visit('/notes?flat=1');
  await standalone.waitFor();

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
    await expect(dep(monthly).locator('strong')).toHaveText('Export monthly reports', { useInnerText: true });
    await dep(monthly).click();
    await reader.getByText('1 more indirectly').waitFor();
    if (await reader.locator('.indirect[open]').count()) await reader.getByText('1 more indirectly').click();
    await dep('docs/check').click();
    await dep(monthly).waitFor();
    await page.goBack();
    await dep('docs/check').and(reader.locator(':focus')).waitFor();
    await page.goForward();
    await dep(monthly).waitFor();
    await expect(reader.locator('[data-delete]')).toHaveCount(0);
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
      await expect(reader.locator('.indirect[open]')).toHaveCount(0);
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
      await expect(reader.locator('.indirect[open]')).toHaveCount(0);
    }
  }
  await note({ id:'docs/check/one', kind:'QUESTION', blocking:true, text:'May I ~~publish this\nnow~~ defer this?' });
  await note({ id:'docs/check/naming', kind:'QUESTION', text:'A long title '.repeat(60) });
  await visit('/memory?note=docs/check');
  await expect(dep('docs/check/one').locator('strong')).toHaveText('May I defer this?', { useInnerText: true });
  await visit('/scopes?scope=docs/check');
  const segment = page.locator('[data-note="docs/check/naming"] .note-path');
  assert(await segment.evaluate(el => el.scrollWidth <= el.clientWidth));

  await visit('/notes?flat=1');
  await standalone.waitFor();
  // The sticky nav stays available far down Notes. Start at the first still.
  await page.setViewportSize({ width: 375, height: 680 });
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  assert(await page.evaluate(() => scrollY > innerHeight), 'expected a long, scrolled Notes page');
  await nav('How it works');
  const heading = page.locator('.guide').getByRole('heading', { name: 'How it works' });
  await heading.waitFor();
  await page.waitForFunction(() => scrollY === 0);
  assert(await heading.evaluate(el => {
    const { top, bottom } = el.getBoundingClientRect();
    return top >= document.querySelector('.topbar').getBoundingClientRect().bottom && bottom <= innerHeight;
  }), 'guide heading must be visible below the mobile nav');
  await page.screenshot({ path: `${screens}/how-mobile.png` });
  assert.deepEqual(errors, []);
});

// Nothing in the demo moves here until the test says so: an arrival would move
// the page whose place it checks.
test.describe(() => {
test.use({ demo: { held: true } });
test('Notes moves scopes, keeps its place across detours and answers a waiting builder', async ({ browser, fab: url, clock, screens }) => {
  const { page, errors, reader, visit, nav, manage, note, read } = await notesPage(browser, url);
  await note({ id: 'atlas', kind: 'TASK', text: 'Sell maps' });
  await visit('/');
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
  await expect(move).toBeDisabled();
  await path.fill('atlas');
  await move.click();
  await page.getByText(/atlas already exists/).waitFor();
  await expect(design).toBeVisible();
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
  await expect(design).toHaveCount(0);
  assert.deepEqual(errors, []);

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
    await expect(link).toHaveAttribute('href', target);
    await link.click();
    await page.waitForURL(target);
  }
  page.off('request', recordWrite);
  assert.deepEqual(writes, []);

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
  await expect(queueCard.locator('textarea')).toHaveValue('Not yet');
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
    await expect(page.locator('.notes-row')).toHaveCount(total);
    const before = page.url();
    await shortcut.click();
    assert.equal(page.url(), before);
    await expect(page.locator('.notes-row')).toHaveCount(total);
  }

  // A waiting builder links to the same answer card on both pages.
  await clock.settle(triage);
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
    await expect(page.locator('.need:target')).toHaveAttribute('data-note', `${triage}/shape`);
  }
  await shape.getByRole('radio', { name: /One box/ }).check();
  assert.equal((await read(triage + '/shape')).note.kind, 'QUESTION');
  await shape.getByText('Send answer').click();
  await clock.settle(triage);
  await page.locator('.page-title-row').getByText('Gate', { exact: true }).waitFor();
  await expect(page.locator('.waiting-on')).toHaveCount(0);
  assert.deepEqual(errors, []);
});
});

test('a long TASK with its steers, then search over current notes', async ({ browser, fab: url }) => {
  const { page, errors, reader, visit, note } = await notesPage(browser, url, { width: 390, height: 760 });
  const download = 'atlas/download', titleText = 'Do **~~not~~** download orders';
  const diagram = 'Orders ──→ Date filter ──→ ' + ' '.repeat(42) + 'CSV';
  const original = `**Monthly export**\n\n\`\`\`text\n${diagram}\n\`\`\`\n\n` + 'Keep this paragraph.\n\n'.repeat(75) + 'End of task.';
  const create = await page.request.post('/v1/workstreams', { data: { path: download, title: titleText, repo: 'sample/atlas', brief: original } });
  assert.equal(create.status(), 201, await create.text());
  await visit(`/scopes?scope=${download}`);
  const openTask = page.locator(`[data-note="${download}"] .notes-read`);
  await expect(openTask).toHaveText(/Do download orders/, { useInnerText: true });
  await openTask.click();
  await reader.getByText('End of task.').waitFor();
  assert.equal(await reader.locator('pre code').innerText().then(s => s.trim()), diagram);
  assert(await reader.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.reload();
  await reader.getByText('Monthly export').waitFor();
  await reader.getByLabel('Close note').click();
  await page.locator(`[data-scope="${download}"].selected`).waitFor();
  await visit(`/ws/${download}`);
  await expect(page.locator('h1.page-title strong del')).toHaveText('not', { useInnerText: true });
  const instructions = page.locator('.instructions');
  await instructions.locator('summary').click();
  await expect(instructions.locator('.instruction')).toHaveCount(1);
  for (const text of ['Full steer. '.repeat(60) + '**End of first steer**', '```\nSteer from the owner: example\n```\n\nSecond steer.']) {
    const res = await page.request.post(`/v1/workstreams/${encodeURIComponent(download)}/steer`, {data: {text}});
    assert.equal(res.status(), 202, await res.text());
  }
  await instructions.getByText('2 steers').waitFor();
  await expect(instructions.locator('.instruction-label')).toHaveText(['Original request', 'Steer 1', 'Steer 2']);
  await expect(instructions.getByText('End of task.')).toHaveCount(1);
  await instructions.locator('strong').filter({hasText: 'End of first steer'}).waitFor();
  await instructions.getByText('Second steer.').waitFor();
  assert(await instructions.evaluate(el => el.scrollWidth <= el.clientWidth));
  const steerDraft = page.locator('.steer-input');
  await steerDraft.fill('Keep this draft');
  await instructions.locator('.task-link').click();
  await reader.getByText('End of task.').waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await expect(steerDraft).toHaveValue('Keep this draft');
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
  await expect(instructions.locator('.instruction').last()).toHaveText(/Answer: \*\.\*.*Answer: \*\*\/cache\/\*\*/s, { useInnerText: true });
  await instructions.locator('strong').filter({hasText: 'End of first steer'}).waitFor();
  await visit('/memory?scope=' + download);
  await expect(page.locator(`[data-note="${download}"] .scope-title`)).toHaveText('Do download orders', { useInnerText: true });
  assert.deepEqual(errors, []);

  await visit('/notes?kind=DECISION&q=' + encodeURIComponent('**/cache/**'));
  await expect(page.locator(`[data-note="${download}/ambiguous"] .scope-title`)).toHaveText('**/cache/**', { useInnerText: true });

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
  await expect(withdrawn).toHaveText(/Keep precision/, { useInnerText: true });
  await expect(withdrawn).not.toHaveText(/Old|rounding|\*\*/, { useInnerText: true });
  await visit('/notes?kind=DECISION&q=always+suggested');
  const pathField = page.locator('[data-note="fab/intake/one-box/path-field"]');
  await pathField.getByText('you', {exact:true}).waitFor();
  await expect(pathField.locator('.prior-question')).toHaveText(/always suggested/, { useInnerText: true });
  await page.locator('#note-search').fill('brief');
  const questions = page.getByTitle('Questions', {exact:true}).and(page.locator('.notes-quick a'));
  const count = Number((await questions.innerText()).split(' ').pop());
  await questions.click();
  await page.getByLabel('Remove kind: Question', {exact:true}).waitFor();
  await expect(page.locator('#note-search')).toHaveValue('brief');
  await expect(page.locator('.notes-row')).toHaveCount(count);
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
  await expect(context).toHaveText(/Keep fractional cents until rounding/, { useInnerText: true });
  await expect(context.locator('mark')).toHaveText('rounding', { useInnerText: true });
  await matches.locator('.notes-read').press('Enter');
  await reader.getByText('Link to revision').waitFor();
  await page.reload();
  await reader.getByText('Link to revision').waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({state:'hidden'});
  await context.waitFor();
  await expect(matches).toHaveAttribute('data-note', cents);
  await page.getByLabel('Stored state').selectOption('DONE');
  await page.getByText('No matching notes.').waitFor();
  await page.getByLabel('Stored state').selectOption('OPEN');
  await page.getByText('Search all projects').click();
  await page.getByText('3 matches').waitFor();
  await expect(matches).toHaveCount(3);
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
});
