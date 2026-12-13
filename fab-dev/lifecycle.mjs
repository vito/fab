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
  // A reopened note must supersede the old answer and its Ready receipt.
  await note({ id: question, kind: 'QUESTION', text: 'Still CSV?', options: ['CSV', 'JSON'], blocking: true });
  await card.getByText('Still CSV?').waitFor();
  await start.waitFor({ state: 'hidden' });
  assert.equal(await page.locator(`[data-answered="${question}"]`).count(), 0);
  await card.getByText('CSV', { exact: true }).click();
  // A second blocker makes the same task Ready again. Dismissing its
  // receipt must not restore the attribution to the first answer.
  const headers = `${task}/headers`;
  const ready = page.locator(`[data-ready="${task}"]`);
  await ready.getByText(question, { exact: true }).waitFor();
  await note({ id: headers, kind: 'QUESTION', text: 'Include headers?', options: ['Yes'], blocking: true });
  await start.waitFor({ state: 'hidden' });
  await page.locator(`[data-note="${headers}"]`).getByText('Yes', { exact: true }).click();
  await ready.getByText(headers, { exact: true }).waitFor();
  await page.locator(`[data-answered="${headers}"] [title=dismiss]`).click();
  await page.locator(`[data-answered="${headers}"]`).waitFor({ state: 'hidden' });
  assert.doesNotMatch(await ready.innerText(), /Just unblocked/);
  await start.click();
  assert.equal(await page.locator('[name=path]').inputValue(), task);
  assert.equal(await page.locator('[name=repo]').inputValue(), 'sample/atlas');
  assert(!(await read(task)).note.workstream);
  console.log('✔ blocked → answer under same ID → Ready → prefill without starting');
  await page.locator('#composer-start').click();
  await page.locator(`[data-ws="${task}"]`).click();
  assert((await read(task)).note.workstream);
  // The demo deliberately asks for a rerun and simulates the owner merge.
  await page.locator('.page-title-row').getByText('Export orders', { exact: true }).waitFor();
  await page.locator(`[data-q^="${task}:"]`).getByText('Rerun the gate', { exact: true }).click();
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
  // Removing one of two blockers is not the same as unblocking a task.
  const help = 'atlas/help', first = `${help}/language`;
  await note({ id: help, kind: 'TASK', text: 'Write help' });
  await note({ id: first, kind: 'QUESTION', text: 'Language?', options: ['English'], blocking: true });
  await note({ id: `${help}/length`, kind: 'QUESTION', text: 'Length?', blocking: true });
  await nav('Home');
  const language = page.locator(`[data-note="${first}"]`);
  await language.getByText('English', { exact: true }).click();
  await page.locator(`[data-answered="${first}"]`).getByText('Removed this blocker from:').waitFor();
  assert((await read(help)).note.blocked);
  await note({ id: first, kind: 'QUESTION', text: 'Language again?', options: ['English'] });
  await nav('Memory');
  await language.getByText('English', { exact: true }).click();
  await decisions.locator(`[data-note="${first}"]`).waitFor();
  await note({ id: first, kind: 'QUESTION', text: 'Translate too?', options: ['Yes'] });
  await language.getByRole('button', { name: 'Yes', exact: true }).waitFor();
  // Replay a stale Needs response after answering an edited revision. A
  // sentinel on the other question proves Elm rendered the older response.
  const stale = await (await page.request.get('/v1/needs')).json();
  stale.needs.find(n => n.id === `${help}/length`).note.text = 'Old snapshot';
  await nav('Home');
  await language.getByText('Translate too?').waitFor();
  await note({ id: first, kind: 'QUESTION', text: 'Translate to French?', options: ['Yes'] });
  await language.getByText('Translate to French?').waitFor();
  await language.getByRole('button', { name: 'Yes', exact: true }).click();
  const receipt = page.locator(`[data-answered="${first}"]`);
  await receipt.waitFor();
  await page.route('**/v1/needs*', route => route.fulfill({ json: stale }));
  await note({ id: `${help}/length`, kind: 'QUESTION', text: 'How long?' });
  await page.getByText('Old snapshot', { exact: true }).waitFor();
  assert.equal(await language.count(), 0);
  assert.match(await receipt.innerText(), /Translate to French/);
  assert.deepEqual(errors, []);
  console.log('✔ legacy evidence and answer history in Memory');
} finally {
  await browser.close();
}
