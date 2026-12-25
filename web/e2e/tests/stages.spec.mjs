import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// The parked stack is seeded by fab-dev/testdata/delivery_test.go, in the
// format saved before workstreams had stages.
test.use({ demo: { held: true, seed: 'delivery', manual: true } });

const labels = page => page.locator('.step-label');
const stage = (scope, name) => scope.locator('.stage-choice', { hasText: name }).locator('input');

async function detail(page, ws) {
  return (await page.request.get(`/v1/workstreams/${encodeURIComponent(ws)}`)).json();
}

async function shots(page, screens, name) {
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
  }
}

async function openEditor(page) {
  await page.getByRole('button', { name: 'more' }).click();
  await page.locator('#edit-stages').click();
  return page.locator('#stages-editor');
}

test('a parked review ends from Needs you, with its findings and PRs kept', async ({ browser, fab, clock, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 } });
  page.setDefaultTimeout(8000);
  const before = await detail(page, 'dang/restack');
  assert.deepEqual(before.workstream.stages, ['build', 'gate', 'deliver']);

  await page.goto('/');
  await page.locator('.floor-rail [data-queue="Needs you"]').click();
  await page.locator('.inbox-row', { hasText: 'dang/restack' }).click();
  await page.locator('.inbox-pane').getByRole('link', { name: 'Change stages…' }).click();
  const editor = page.locator('#stages-editor');
  await editor.waitFor();
  await expect(stage(editor, 'Build')).toBeDisabled();
  await expect(editor.getByRole('button', { name: 'Save', exact: true })).toBeDisabled();
  await stage(editor, 'Gate').uncheck();
  await expect(stage(editor, 'Deliver'), 'Deliver needs Gate').not.toBeChecked();
  await expect(editor.locator('.stages-effect')).toHaveText('This finishes the workstream now. Its 11 PRs stay as they are, unreviewed. The 4 important findings from the incomplete review are kept.');
  await shots(page, screens, 'parked');

  // Cancel changes nothing.
  await editor.getByRole('button', { name: 'Cancel' }).click();
  assert.equal((await detail(page, 'dang/restack')).workstream.phase, 'gate');
  // The same link works from the question on this page.
  await page.locator('.rail').getByRole('link', { name: 'Change stages…' }).click();
  await stage(editor, 'Gate').uncheck();
  await editor.getByRole('button', { name: 'Save and finish' }).click();

  await page.locator('.page-title-row .pill', { hasText: 'Done' }).waitFor();
  await expect(editor).toHaveCount(0);
  await expect(labels(page)).toHaveText(['Intake', 'Build', 'Done']);
  await expect(page.locator('.rail [data-q]')).toHaveCount(0);
  await page.locator('.rounds .round').getByText('INCOMPLETE · no verdict').waitFor();
  await clock.settle('dang/restack'); // its reporter
  await page.getByText('Show final report').waitFor();
  const after = await detail(page, 'dang/restack');
  assert.deepEqual(after.state.incomplete[0].review, before.state.incomplete[0].review);
  assert.deepEqual(after.state.prs, before.state.prs);
  assert.equal(after.task.status, 'DONE');
  assert(after.questions.every(q => q.closedAt && !q.answer));
  assert(!after.agents.some(a => a.role === 'gate'));
  // A late tick, with the editor gone from the menu.
  await page.request.post('/v1/workstreams/dang%2Frestack/tick', { data: {} });
  await page.getByRole('button', { name: 'more' }).click();
  await expect(page.locator('#edit-stages')).toHaveCount(0);
  assert.equal((await detail(page, 'dang/restack')).workstream.phase, 'done');
});

test('stages at Start, and turned off while the builder works', async ({ browser, fab, clock, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(12000);
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream' }).click();
  const form = page.locator('form.composer');
  const effect = form.locator('.stages-effect');
  const start = page.locator('#composer-start');
  await expect(effect).toHaveText('Done when the PR merges.');
  await stage(form, 'Deliver').uncheck();
  await expect(effect).toHaveText('Done when review passes. PRs are left as they are.');
  await stage(form, 'Gate').uncheck();
  await expect(effect).toHaveText('Done when the builder finishes. PRs are left as they are, unreviewed.');
  await expect(stage(form, 'Build')).toBeDisabled();
  // Reviewing alone needs something to review.
  await stage(form, 'Gate').check();
  await stage(form, 'Build').uncheck();
  await expect(effect).toHaveText('Reviews these PRs and reports. Changes nothing.');
  await form.locator('[name=title]').fill('Bump the parser');
  await expect(start).toBeDisabled();
  await shots(page, screens, 'start');
  await stage(form, 'Deliver').check();
  await expect(stage(form, 'Build'), 'Deliver brings Build back').toBeChecked();
  await form.locator('[name=repo]').fill('sample/atlas');
  await start.click();
  await page.locator('.composer-status a').click();

  // All stages, then neither review nor delivery, mid-build.
  await page.locator('.step-current .step-label', { hasText: 'Build' }).waitFor();
  await expect(labels(page)).toHaveText(['Intake', 'Build', 'Gate', 'Deliver', 'Done']);
  let editor = await openEditor(page);
  await stage(editor, 'Gate').uncheck();
  await expect(editor.locator('.stages-effect')).toHaveText('The builder keeps working. When it finishes, the workstream is done. PRs are left as they are, unreviewed.');
  await shots(page, screens, 'mid-build');
  await editor.getByRole('button', { name: 'Save', exact: true }).click();
  await page.waitForFunction(() => document.querySelectorAll('.step').length === 3);
  const ws = 'atlas/bump-the-parser';
  const running = await detail(page, ws);
  assert.equal(running.agents.length, 1);
  assert.equal(running.log.filter(e => e.type === 'agent.sent').length, 1);
  await page.goto('/');
  await page.locator(`[data-card="${ws}"] .floor-route`, { hasText: 'Build' }).waitFor();
  await page.goto(`/ws/${ws}`);
  await clock.settle(ws);
  await page.locator('.page-title-row').getByText('Not reviewed').waitFor();
  await clock.settle(ws); // its reporter
  await page.getByText('Show final report').waitFor();
  const done = await detail(page, ws);
  assert.equal(done.agents.filter(a => a.role === 'gate').length, 0);
  assert(done.state.prs.every(pr => pr.draft && pr.state === 'OPEN'));
  await shots(page, screens, 'unreviewed');
});

test('a running review stops, and Gate alone reviews an existing PR', async ({ browser, fab, clock, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(15000);
  const created = await page.request.post('/v1/workstreams', { data: { path: 'atlas/first', title: 'First', repo: 'sample/atlas' } });
  assert(created.ok(), await created.text());
  await page.goto('/ws/atlas/first');
  await clock.settle('atlas/first');
  await page.locator('.step-current .step-label', { hasText: 'Gate' }).waitFor();
  await page.locator('.agent', { hasText: 'reviewer' }).getByText('running').waitFor();
  const editor = await openEditor(page);
  await stage(editor, 'Gate').uncheck();
  await expect(editor.locator('.stages-effect')).toHaveText(/^This stops the review and finishes the workstream now\. Findings recorded so far are kept\./);
  await editor.getByRole('button', { name: 'Stop review and finish' }).click();
  await page.locator('.page-title-row .pill', { hasText: 'Done' }).waitFor();

  const [pr] = (await detail(page, 'atlas/first')).state.prs;
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream' }).click();
  const form = page.locator('form.composer');
  await form.locator('[name=title]').fill('Review the first change');
  await form.locator('[name=path]').fill('atlas/review');
  await stage(form, 'Build').uncheck();
  await form.locator('[name=prs]').fill(pr.url);
  await page.locator('#composer-start').click();
  await page.locator('.composer-status a').click();
  await page.locator('.step-current .step-label', { hasText: 'Gate' }).waitFor();
  await expect(labels(page)).toHaveText(['Intake', 'Gate', 'Done']);
  // Nothing to turn off: the editor says how to add a build.
  const fixed = await openEditor(page);
  await fixed.getByText('Steer the workstream to start a build.').waitFor();
  await expect(fixed.getByRole('button', { name: /Save/ })).toHaveCount(0);
  await fixed.getByRole('button', { name: 'Cancel' }).click();
  await clock.settle('atlas/review');
  await page.locator('.page-title-row .pill', { hasText: 'Done' }).waitFor();
  assert(!(await detail(page, 'atlas/review')).agents.some(a => a.role === 'builder'));
  await page.locator('.steer-input').fill('Fix what you found');
  await page.locator('#steer').getByRole('button', { name: 'Steer' }).click();
  await page.locator('.step-current .step-label', { hasText: 'Build' }).waitFor();
  await expect(labels(page)).toHaveText(['Intake', 'Build', 'Gate', 'Done']);
  await page.setViewportSize({ width: 375, height: 800 });
  await openEditor(page);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await shots(page, screens, 'phone');
});
