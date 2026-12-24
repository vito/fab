import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

const heard = 'Cloud PR checks failed: its engine was too old. Ignore only those failures.';

async function detail(page, ws) {
  return (await page.request.get(`/v1/workstreams/${encodeURIComponent(ws)}`)).json();
}

async function start(page, path, body = {}) {
  const created = await page.request.post('/v1/workstreams', { data: { path, title: path, repo: 'sample/atlas', brief: 'Export orders', ...body } });
  assert(created.ok(), await created.text());
}

async function shots(page, screens, name) {
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
  }
}

test.describe(() => {
// Long enough that a slow machine still finds the builder running.
test.use({ demo: { settle: '30s', manual: true } });

test('Notify reaches the running builder and a later reviewer, and only that', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(15000);
  const ws = 'atlas/export';
  await start(page, ws);
  await page.goto(`/ws/${ws}`);
  await page.locator('.step-current .step-label', { hasText: 'Build' }).waitFor();
  const before = await detail(page, ws);

  const box = page.locator('#steer');
  const notify = box.getByRole('button', { name: 'Notify' });
  await expect(notify).toBeDisabled();
  await box.locator('input').fill(heard);
  await notify.click();
  await box.getByText('Notification recorded.').waitFor();
  await expect(box.locator('input')).toHaveValue('');

  const active = page.locator('.notices > div > [data-notification]');
  await expect(active).toHaveCount(1);
  await expect(active.locator('.hint')).toHaveText('In context: builder U1');
  const activity = page.locator('.timeline');
  await activity.getByText(`You notified: “${heard}”`).waitFor();
  await activity.locator('.event', { hasText: 'got your notification' }).first().waitFor();
  await shots(page, screens, 'workstream');

  // Context only: same brief, phase, agent and rounds, and no factory event.
  const after = await detail(page, ws);
  assert.equal(after.workstream.phase, 'build');
  assert.equal(after.workstream.brief, before.workstream.brief);
  assert.deepEqual(after.state.round, before.state.round);
  assert.equal(after.agents.length, 1);
  assert.equal(after.log.filter(e => e.type === 'event').length, before.log.filter(e => e.type === 'event').length);

  // A reload keeps it, and an edit replaces it.
  await page.reload();
  await active.getByRole('button', { name: 'Replace' }).click();
  const edit = page.getByLabel('Replacement notification');
  await expect(edit).toHaveValue(heard);
  await edit.fill(`${heard} Go checks still count.`);
  await page.locator('.notices').getByRole('button', { name: 'Replace' }).click();
  await expect(active).toHaveCount(1);
  await expect(active.locator('.prose')).toHaveText(`${heard} Go checks still count.`);
  await page.locator('.notices summary', { hasText: '1 no longer active' }).click();
  await page.locator('.notices details [data-notification]', { hasText: 'Replaced' }).waitFor();

  // It stays with the workstream: the gate's agent gets the current one, once.
  await page.locator('.step-current .step-label', { hasText: 'Gate' }).waitFor({ timeout: 60000 });
  await expect(active.locator('.hint')).toHaveText(/In context: .*gate/, { timeout: 15000 });
  const { notifications } = await detail(page, ws);
  assert(!notifications[1].deliveries.some(d => d.role === 'gate'));

  await active.getByRole('button', { name: 'Withdraw' }).click();
  await page.locator('.notices summary', { hasText: '2 no longer active' }).waitFor();
  await activity.getByText('You withdrew a notification').waitFor();

  await page.setViewportSize({ width: 375, height: 800 });
  await box.locator('input').fill('Another');
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await shots(page, screens, 'phone');
});
});

test.describe(() => {
test.use({ demo: { settle: '10s', manual: true } });

test('the floor notifies exactly the workstreams chosen, and names what finished first', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(20000);
  await start(page, 'atlas/import');
  await start(page, 'atlas/quick', { stages: ['build'] });
  await start(page, 'atlas/export');
  await page.goto('/');
  await page.locator('[data-card="atlas/quick"]').waitFor();
  await page.getByRole('button', { name: 'Notify workstreams' }).click();
  const dialog = page.locator('dialog[aria-label="Notify workstreams"]');
  const send = dialog.getByRole('button', { name: 'Notify', exact: true });
  await dialog.locator('[data-choice="atlas/quick"]').waitFor();
  const order = await dialog.locator('[data-choice]').evaluateAll(els => els.map(el => el.dataset.choice));
  await dialog.locator('textarea').fill(heard);
  await expect(send).toBeDisabled();
  await dialog.locator('[data-choice="atlas/quick"] input').check();
  await dialog.locator('[data-choice="atlas/export"] input').check();
  await dialog.getByText('Workstreams · 2 selected').waitFor();
  await shots(page, screens, 'floor');

  // Finishing meanwhile neither moves nor drops a choice under the pointer.
  await expect.poll(async () => {
    const d = await detail(page, 'atlas/quick');
    return `${d.workstream.phase} ${d.state.report?.status}`;
  }, { timeout: 60000 }).toBe('done done');
  assert.deepEqual(await dialog.locator('[data-choice]').evaluateAll(els => els.map(el => el.dataset.choice)), order);
  await send.click();
  await dialog.getByText('Recorded for 1 workstream.').waitFor();
  await dialog.getByText('Skipped, already finished:').waitFor();
  await dialog.getByRole('link', { name: 'atlas/quick' }).waitFor();
  await dialog.getByRole('button', { name: 'Done' }).click();
  await dialog.waitFor({ state: 'detached' });

  assert.deepEqual((await detail(page, 'atlas/export')).notifications.map(n => n.text), [heard]);
  for (const ws of ['atlas/import', 'atlas/quick']) {
    assert.deepEqual((await detail(page, ws)).notifications, []);
  }
  await page.goto('/ws/atlas/quick');
  await page.locator('.steer-input').fill('Too late');
  await expect(page.locator('#steer').getByRole('button', { name: 'Notify' })).toBeDisabled();
  await expect(page.locator('#steer').getByRole('button', { name: 'Steer' })).toBeEnabled();
});
});
