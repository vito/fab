import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// The demo's people and their servers are made up in demo_account.go. fab
// logs in to them as it does to real ones.
const account = page => page.locator('[data-account=tangled]');
const saved = async page => (await (await page.request.get('/v1/settings')).json()).tangled;

async function connect(page, handle, password) {
  await account(page).getByLabel('Handle').fill(handle);
  await account(page).getByLabel('App password').fill(password);
  await account(page).getByRole('button', { name: 'Connect' }).click();
}

async function shots(page, screens, name) {
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png`, animations: 'disabled' });
  }
}

test('connects, changes and removes the Tangled account', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1100, height: 760 } });
  page.setDefaultTimeout(8000);
  await page.goto('/settings');
  const tangled = account(page);
  await expect(tangled).toContainText('Connected as alice.example');
  await expect(tangled.getByLabel('App password')).toHaveCount(0);
  await shots(page, screens, 'connected');

  await tangled.getByRole('button', { name: 'Remove' }).click();
  await expect(tangled).toContainText('Work on Tangled stops until you connect again.');
  await tangled.getByRole('button', { name: 'Cancel' }).click();
  await expect(tangled.getByRole('button', { name: 'Change' })).toBeVisible();
  await tangled.getByRole('button', { name: 'Remove' }).click();
  await tangled.getByRole('group').getByRole('button', { name: 'Remove' }).click();
  await expect(tangled.getByLabel('Handle')).toHaveValue('');
  expect(await saved(page)).toEqual({ handle: '', connected: false });
  await expect(tangled.getByRole('button', { name: 'Connect' })).toBeDisabled();
  await expect(tangled.getByRole('link', { name: 'Create an app password' })).toHaveAttribute('href', 'https://bsky.app/settings/app-passwords');
  await shots(page, screens, 'not-connected');

  // Typed as people write one.
  await connect(page, ' @Bob.example ', 'one-app-password');
  await expect(tangled).toContainText('Connected as bob.example');
  await page.reload();
  await expect(tangled).toContainText('Connected as bob.example');

  await page.setViewportSize({ width: 320, height: 700 });
  await tangled.getByRole('button', { name: 'Change' }).click();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBe(true);
});

test('says who gh is signed in as, with nothing to enter', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1100, height: 760 } });
  page.setDefaultTimeout(8000);
  const github = page.locator('[data-account=github]');
  await page.goto('/settings');
  await expect(github).toHaveText('GitHubSigned in as alice through gh');
  await expect(github.locator('input, button')).toHaveCount(0);
  // Changing Tangled's doesn't touch it.
  await account(page).getByRole('button', { name: 'Remove' }).click();
  await account(page).getByRole('group').getByRole('button', { name: 'Remove' }).click();
  await expect(account(page).getByLabel('Handle')).toHaveValue('');
  await expect(github).toContainText('Signed in as alice');

  for (const [json, says] of [
    [{ login: '' }, 'Not signed in. Run gh auth login on the machine Fab runs on.'],
    [{ login: '', error: 'gh: Bad credentials (HTTP 401)' }, 'gh: Bad credentials (HTTP 401)'],
  ]) {
    await page.route('**/v1/settings/github', route => route.fulfill({ json }));
    await page.reload();
    await expect(github).toContainText(says);
    await expect(account(page).getByLabel('Handle')).toBeVisible();
  }
});

test('says why it can’t connect, and keeps the account it has', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1100, height: 760 } });
  page.setDefaultTimeout(8000);
  const seen = [];
  page.on('response', async r => { if (r.url().includes('/v1/')) seen.push(await r.text().catch(() => '')); });
  await page.goto('/settings');
  const tangled = account(page);
  await tangled.getByRole('button', { name: 'Change' }).click();
  await expect(tangled.getByLabel('Handle')).toHaveValue('alice.example');
  await expect(tangled.getByLabel('App password')).toHaveValue('');
  // Another handle needs a password of its own.
  await tangled.getByLabel('Handle').fill('bob.example');
  await expect(tangled.getByRole('button', { name: 'Connect' })).toBeDisabled();

  for (const [handle, password, why] of [
    ['alice.example', 'wrong', 'alice.example\'s account server refused this app password.'],
    ['nobody.example', 'made-up-password', 'There is no account called nobody.example. Check the handle.'],
    ['offline.example', 'made-up-password', 'Can\'t reach offline.example\'s account server'],
  ]) {
    await connect(page, handle, password);
    await expect(tangled.getByRole('alert')).toContainText(why);
    await expect(tangled.getByLabel('Handle')).toHaveValue(handle);
    await expect(tangled.getByLabel('App password')).toHaveValue(password);
    if (password === 'wrong') await shots(page, screens, 'refused');
    expect(await saved(page)).toEqual({ handle: 'alice.example', connected: true });
  }
  await tangled.getByRole('button', { name: 'Cancel' }).click();
  await expect(tangled).toContainText('Connected as alice.example');
  await tangled.getByRole('button', { name: 'Change' }).click();
  await expect(tangled.getByLabel('App password')).toHaveValue('');
  await connect(page, 'alice.example', 'made-up-password');
  await expect(tangled.getByRole('button', { name: 'Change' })).toBeVisible();
  await page.reload();
  await expect(tangled).toContainText('Connected as alice.example');
  expect(seen.length).toBeGreaterThan(5);
  expect(seen.filter(body => body.includes('made-up-password'))).toEqual([]);
});
