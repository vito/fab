import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '20s' } });

const row = (scope, setting) => scope.locator(`[data-setting=${setting}]`);

async function pick(page, scope, setting, query, effort) {
  await row(scope, setting).locator('.model-trigger').click();
  await page.locator('#model-input').fill(query);
  await page.locator('model-options [role=option]').first().click();
  await page.waitForTimeout(650); // boot.js swallows a second click this soon
  if (!effort) return;
  await row(scope, setting).locator('.model-trigger').click();
  await page.getByRole('combobox', { name: 'Effort' }).selectOption(effort);
  await page.getByRole('combobox', { name: 'Effort' }).press('Escape');
}

async function shots(page, screens, name) {
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png`, animations: 'disabled' });
  }
}

test('defaults in Settings, overrides at Start, and edits while the builder works', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(8000);
  const saved = async ws => (await (await page.request.get('/v1/workstreams/' + encodeURIComponent(ws))).json()).workstream.models;

  await page.goto('/');
  await page.getByRole('link', { name: 'Settings' }).click();
  const settings = page.locator('.default-models');
  await expect(settings.getByText('Engine default')).toHaveCount(3);
  await expect(settings.getByRole('button', { name: 'Save' })).toBeDisabled();
  await pick(page, settings, 'build', 'anthropic claude-opus-4-6', 'high');
  await pick(page, settings, 'gate', 'gpt-5 openai');
  await shots(page, screens, 'settings');
  await settings.getByRole('button', { name: 'Save' }).click();
  await settings.getByText('Saved').waitFor();
  await page.reload();
  await row(settings, 'build').getByText('High').waitFor();
  const defaults = (await (await page.request.get('/v1/settings')).json()).models;
  assert.equal(defaults.build.model, 'claude-opus-4-6');
  assert.equal(defaults.build.effort, 'high');

  // Inherited unless overridden, and only for stages that run.
  await page.goto('/');
  await page.getByRole('button', { name: 'New workstream' }).click();
  const form = page.locator('form.composer');
  await expect(form.getByText('Fab default')).toHaveCount(2);
  await pick(page, form, 'gate', 'anthropic claude-sonnet-5');
  await row(form, 'gate').getByText('Use default').waitFor();
  await form.locator('[name=title]').fill('Trim the log');
  await form.locator('[name=repo]').fill('sample/atlas');
  await shots(page, screens, 'start-models');
  const gate = form.locator('.stage-choice', { hasText: 'Gate' }).locator('input');
  await gate.uncheck();
  await expect(row(form, 'gate')).toHaveCount(0);
  await gate.check();
  await form.locator('.stage-choice', { hasText: 'Deliver' }).locator('input').check();
  await page.locator('#composer-start').click();
  await page.locator('.composer-status a').click();
  const ws = 'atlas/trim-the-log';
  const first = await saved(ws);
  assert.deepEqual(first.build, defaults.build);
  assert.equal(first.gate.model, 'claude-sonnet-5');
  assert.equal(first.gate.effort ?? '', '');

  // The builder is at work: the gate's can change, the builder's can't.
  await page.locator('.step-current .step-label', { hasText: 'Build' }).waitFor();
  await page.locator('.agent', { hasText: 'builder' }).getByText('running').waitFor();
  const edit = page.getByRole('button', { name: /^Change models and effort/ });
  const panel = page.locator('.workstream-model');
  await edit.click();
  await pick(page, panel, 'gate', 'gpt-5 openai');
  await shots(page, screens, 'edit-models');
  await panel.getByRole('button', { name: 'Save' }).click();
  await panel.waitFor({ state: 'detached' });
  assert.equal((await saved(ws)).gate.model, 'gpt-5');
  await edit.click();
  await pick(page, panel, 'build', 'gpt-5 openai');
  await panel.getByRole('button', { name: 'Save' }).click();
  await panel.getByText(/Wait for the builder to finish/).waitFor();
  assert.deepEqual((await saved(ws)).build, defaults.build);

  // A new default reaches new workstreams only.
  await page.request.post('/v1/settings/models', { data: { build: { model: 'gpt-5' }, gate: {}, report: {} } });
  const later = await page.request.post('/v1/workstreams', { data: { path: 'atlas/later', title: 'Later', repo: 'sample/atlas' } });
  assert.equal((await later.json()).workstream.models.build.model, 'gpt-5');
  assert.deepEqual((await saved(ws)).build, defaults.build);

  for (const width of [320, 375]) {
    await page.setViewportSize({ width, height: 800 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  }
  await shots(page, screens, 'phone-models');
});
