// Run by fab-dev/lifecycle against a fresh demo ledger, never a live server.
import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const url = 'http://fab:7070';
const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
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

  // Compare rendered explanations, including folded exceptions, to factory.machine.
  const covered = await guide.locator('[data-explains]').evaluateAll(nodes =>
    nodes.filter(n => n.querySelector('p')?.textContent.trim()).map(n => n.dataset.explains));
  assert.deepEqual(covered, JSON.parse(process.env.PHASES), 'Update How it works for factory phases');
  console.log('✔ direct link, navigation and factory phase coverage:', covered.join(', '));
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `screens/how-${colorScheme}.png`, fullPage: true });
  }
  await guide.locator('summary').filter({ hasText: 'Failed' }).click();
  await guide.locator('[data-explains="failed"]').waitFor();
  await page.setViewportSize({ width: 375, height: 800 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'guide overflows on mobile');
  await page.setViewportSize({ width: 1280, height: 900 });

  // Follow the guide's example. The API stands in for the chief's writes.
  const task = 'atlas/export', question = `${task}/format`;
  const note = async data => {
    const res = await page.request.post('/v1/notes', { data });
    assert.equal(res.status(), 201, await res.text());
  };
  const read = async id => (await page.request.get('/v1/notes/' + encodeURIComponent(id))).json();
  await note({ id: task, kind: 'TASK', text: 'Export orders\nInclude totals.', labels: ['repo:sample/atlas'] });
  await note({ id: question, kind: 'QUESTION', text: 'Which format?', options: ['CSV', 'JSON'], blocking: true });
  await guide.getByRole('link', { name: 'Scopes' }).click();
  const scope = page.locator(`[data-scope="${task}"]`);
  await scope.getByText('blocked', { exact: true }).waitFor();
  await scope.click();
  await page.locator('summary').filter({ hasText: 'Brief' }).click();
  await page.locator('pre.brief').filter({ hasText: 'Which format?' }).waitFor();
  await nav('Home');
  const card = page.locator(`[data-note="${question}"]`);
  await card.waitFor();
  assert((await read(task)).note.blocked);
  const start = page.locator(`[data-start="${task}"]`);
  assert.equal(await start.count(), 0);
  await card.getByText('CSV', { exact: true }).click();
  await start.waitFor();
  const answer = await read(question);
  assert.deepEqual(answer.history.map(n => n.kind), ['QUESTION', 'DECISION']);
  assert.equal(answer.note.text, 'CSV');
  assert.equal(answer.note.by, 'USER');
  assert(!(await read(task)).note.blocked);
  await start.click();
  assert.equal(await page.locator('[name=path]').inputValue(), task);
  assert.equal(await page.locator('[name=repo]').inputValue(), 'sample/atlas');
  assert(!(await read(task)).note.workstream);
  console.log('✔ blocked → answer under same ID → Ready → prefill without starting');
  await page.locator('#composer-start').click();
  await page.locator(`[data-ws="${task}"]`).click();
  await page.waitForURL(`/ws/${task}`);
  await page.locator('.page-title-row').getByText('Gate', { exact: true }).waitFor();
  assert((await read(task)).note.workstream);
  // The demo deliberately asks for a rerun and simulates the owner merge.
  await page.locator('[data-q]').getByText('Rerun the gate', { exact: true }).click();
  await page.locator('.page-title-row').getByText('Deliver', { exact: true }).waitFor();
  await page.locator('.page-title-row').getByText('Done', { exact: true }).waitFor({ timeout: 35000 });
  const completed = (await read(task)).note;
  assert.equal(completed.status, 'DONE');
  assert(completed.evidence.length > 0);
  console.log('✔ explicit Start → adoption → gate rerun → delivery → simulated owner merge → DONE with evidence');
  await nav('Memory');
  const decisions = page.locator('[data-col=decisions]');
  await decisions.locator('[data-note="fab/ui/theme-default"]').getByText('check:themes').waitFor();
  await decisions.locator(`[data-note="${question}"]`).click();
  await page.locator('.history').getByText('Which format?').waitFor();
  console.log('✔ legacy evidence and answer history in Memory');

  // The sticky nav stays available far down Memory. Don't open at the last FAQ.
  await page.setViewportSize({ width: 375, height: 680 });
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  assert(await page.evaluate(() => scrollY > innerHeight), 'expected a long, scrolled Memory page');
  await nav('How it works');
  const heading = guide.getByRole('heading', { name: 'How it works' });
  await heading.waitFor();
  await page.waitForFunction(() => scrollY === 0);
  assert(await heading.evaluate(el => {
    const { top, bottom } = el.getBoundingClientRect();
    return top >= document.querySelector('.topbar').getBoundingClientRect().bottom && bottom <= innerHeight;
  }), 'guide heading must be visible below the mobile nav');
  await page.screenshot({ path: 'screens/how-mobile.png' });
  console.log('✔ scrolled mobile Memory → How it works opens at the top');

  await page.setViewportSize({ width: 1280, height: 900 });
  await guide.getByText('How do I move a scope?').click();
  await guide.getByText('Before moving.', { exact: true }).waitFor();
  await note({ id: 'design', kind: 'TASK', text: 'Design the export screen' });
  await note({ id: 'design/layout', kind: 'DECISION', text: 'Show totals above the table.' });
  await nav('Scopes');
  const design = page.locator('[data-scope="design"]');
  await design.click();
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
    await page.screenshot({ path: `screens/move-${colorScheme}.png` });
  }
  await move.click();
  await page.waitForURL(u => u.searchParams.get('scope') === destination);
  await page.locator(`.selected[data-scope="${destination}"]`).waitFor();
  await page.locator(`[data-scope="${destination}/layout"]`).waitFor();
  assert.equal(await design.count(), 0);
  assert.deepEqual(errors, []);
  console.log('✔ Move refuses a collision, follows the new path and moves the subtree');

  // Discuss stops at navigation. The same path is a TASK, scope and workstream.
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
    const link = page.getByRole('link', { name: 'Discuss', exact: true });
    const target = `/conversations?kind=${kind}&ref=${encodeURIComponent(ref)}`;
    assert.equal(await link.getAttribute('href'), target);
    await link.click();
    await page.waitForURL(target);
  }
  page.off('request', recordWrite);
  assert.deepEqual(writes, []);
  console.log('✔ Discuss links for TASK, QUESTION, DECISION, scope and workstream navigate without writes');

  // A waiting builder links to the same answer card on both pages.
  await page.setViewportSize({ width: 1440, height: 960 });
  await visit('/');
  const shape = page.locator(`[data-note="${triage}/shape"]`);
  for (const view of ['board', 'workstream']) {
    const link = page.locator('.waiting-on').getByRole('link', { name: 'shape', exact: true });
    await link.waitFor();
    await shape.waitFor();
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.screenshot({ path: `screens/${view}-${colorScheme}.png`, animations: 'disabled' });
    }
    await link.click();
    await page.locator('.need:target').waitFor();
    assert.equal(await page.locator('.need:target').getAttribute('data-note'), `${triage}/shape`);
    if (view === 'board') await page.locator(`[data-ws="${triage}"] .ws-card-title`).click();
  }
  await shape.getByText('One box', { exact: true }).click();
  await page.locator('.page-title-row').getByText('Gate', { exact: true }).waitFor();
  assert.equal(await page.locator('.waiting-on').count(), 0);
  assert.deepEqual(errors, []);
  console.log('✔ waiting in Build → Needs you from board and workstream → answer → Gate');
} finally {
  await browser.close();
}
