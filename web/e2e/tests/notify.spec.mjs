import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { painted, quiet, test } from '../fixtures.mjs';

test.use({ demo: { held: true, manual: true } });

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

test('Notify reaches the running builder and a later reviewer, and only that', async ({ browser, clock, fab, screens }) => {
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
  await page.route('**/v1/notifications', async route => {
    await new Promise(done => setTimeout(done, 500));
    await route.continue();
  });
  await notify.dblclick();
  await box.getByText('Notification recorded.').waitFor();
  await expect(box.locator('input')).toHaveValue('');
  await page.unroute('**/v1/notifications');
  assert.equal((await detail(page, ws)).notifications.length, 1, 'a double-click records one');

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
  await clock.settle(ws);
  await page.locator('.step-current .step-label', { hasText: 'Gate' }).waitFor();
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

test('an open page follows what others record, and says who is out of reach', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  page.setDefaultTimeout(15000);
  await quiet(page); // only the feed tells it
  const ws = 'atlas/export';
  await start(page, ws);
  await page.goto(`/ws/${ws}`);
  await page.locator('.live.up').waitFor();
  await page.locator('.agent-toggle').waitFor();
  const active = page.locator('.notices > div > [data-notification]');

  const sent = await page.request.post('/v1/notifications', { data: { workstreams: [ws], text: heard } });
  assert.equal(sent.status(), 201);
  await expect(active.locator('.hint')).toHaveText('In context: builder U1', { timeout: 15000 });
  const [{ id }] = (await sent.json()).notifications;
  assert((await page.request.post(`/v1/notifications/${id}/withdraw`, { data: {} })).ok());
  await page.locator('.notices summary', { hasText: '1 no longer active' }).waitFor();

  // As v1.0.0 answers, and as it is once the work is done.
  await page.route(`**/v1/workstreams/${encodeURIComponent(ws)}`, async route => {
    const response = await route.fetch();
    const json = await response.json();
    const [was] = json.notifications;
    json.notifyRefused = json.agents.map(a => a.handle);
    json.notifications = [{ ...was, id: 8, withdrawnAt: undefined, deliveries: [] }, { ...was, finished: true }];
    await route.fulfill({ response, json });
  });
  await page.reload();
  await expect(active.locator('.hint')).toHaveText('Can’t reach while running on this Dagger: builder U1');
  await page.locator('.notices summary').click();
  await expect(page.locator('.notices details .hint')).toHaveText('Ended with the work · In context: builder U1');
});

test('the floor notifies exactly the workstreams chosen, and names what finished first', async ({ browser, clock, fab, screens }) => {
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
  await clock.settle('atlas/quick');
  await clock.settle('atlas/quick'); // its reporter
  await expect.poll(async () => {
    const d = await detail(page, 'atlas/quick');
    return `${d.workstream.phase} ${d.state.report?.status}`;
  }, { timeout: 60000 }).toBe('done done');
  assert.deepEqual(await dialog.locator('[data-choice]').evaluateAll(els => els.map(el => el.dataset.choice)), order);
  // A send in flight owns the dialog: its backdrop can't discard the answer.
  const held = Promise.withResolvers();
  await page.route('**/v1/notifications', route => held.resolve(route));
  await send.click();
  const request = await held.promise;
  await page.mouse.click(8, 8);
  await painted(page);
  await expect(dialog.locator('textarea')).toBeDisabled();
  await request.continue();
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
