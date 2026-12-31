import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// The form that opens a pull request on someone else's project. What fab asks
// is replayed here: opening_test.go has the API, and fab-dev's forges case the
// factory and the forge.
test.use({ demo: { held: true, settle: '200ms', seed: 'delivery', manual: true } });

const ws = 'charts';
const passed = `Ready to open on harbor/tide-tables\n\nReview passed. This isn't your project, so you may want to add a few words of your own first.`;
const first = {
  repo: 'forge.test/harbor/tide-tables', name: 'harbor/tide-tables', head: 'a1b2c3d4e5f6', base: 'trunk', note: '', automatic: false, revision: 'one',
  title: 'Export tide tables by month',
  body: 'Adds a **monthly** export beside the yearly one.\n\n- `tides export --month 2031-04` writes one month.\n- The yearly file is unchanged, checked against the 2030 tables.',
};
const note = 'Hello! I sail out of Port Ellen and print these tables for the boat.\n\nA month fits on **one page**, a year does not.';

const shots = async (page, screens, name) => {
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png`, animations: 'disabled' });
  }
};
// Under the page's own header.
const toTop = locator => locator.evaluate(el => scrollBy(0, el.getBoundingClientRect().top - 70));
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

// A page on which fab asks. ask replaces the question, live.
async function asked(browser, fab, viewport = { width: 1320, height: 1080 }) {
  const page = await browser.newPage({ baseURL: fab, viewport });
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(url) { super(url); window.feed = this; }
    };
  });
  let q;
  const ask = async (opening, more = {}) => {
    q = opening && {
      instance: 71, id: `${ws}:Q-9`, ws, key: 'Q-9', kind: 'opening', text: passed, options: [], design: true,
      askedAt: new Date(Date.now() - 60000).toISOString(), opening, ...more,
    };
    if (page.url() !== 'about:blank') await page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  };
  await page.route('**/v1/needs*', route => route.fulfill({ json: { needs: q ? [{ kind: 'question', id: q.id, ws, question: q }] : [] } }));
  const form = page.locator('[data-opening]');
  const field = Object.fromEntries(['note', 'title', 'body'].map(name => [name, form.locator(`[data-field="${name}"]`)]));
  const sent = [];
  let answer = { json: {} };
  await page.route('**/v1/questions/*/open', async route => {
    sent.push(route.request().postDataJSON());
    await route.fulfill(answer);
  });
  await ask(first);
  return {
    page, ask, form, field, sent, reply: next => { answer = next; },
    open: form.getByRole('button', { name: /^Open / }), preview: form.locator('.opening-preview .prose'),
    home: () => page.goto(`/#answer-${ws}:Q-9`),
  };
}

test('the owner opens a pull request with a note of his own', async ({ browser, fab, screens }) => {
  const { page, form, field, sent, open, preview, home } = await asked(browser, fab);
  await home();
  await expect(page.getByText('Yours to open').first()).toBeVisible();
  await expect(page.getByText('Ready to open on harbor/tide-tables').last()).toBeVisible();
  await expect(page.locator('.inbox-pane').getByText('Review passed. This isn\'t your project')).toBeVisible();
  // Nothing is suggested, and nothing else answers it.
  await expect(field.note).toHaveValue('');
  await expect(field.note).not.toHaveAttribute('placeholder', /.+/);
  await expect(field.title).toHaveValue(first.title);
  await expect(field.body).toHaveValue(first.body);
  await expect(open).toHaveText('Open without a note');
  await expect(page.locator('.inbox-pane').getByRole('radio')).toHaveCount(0);
  await expect(preview.locator('p').first()).toHaveText('Adds a monthly export beside the yearly one.');
  await shots(page, screens, 'empty');

  await field.note.fill(note);
  await expect(open).toHaveText('Open pull request');
  await expect(preview.locator('p').first()).toHaveText('Hello! I sail out of Port Ellen and print these tables for the boat.');
  await expect(preview.locator('strong')).toHaveText(['one page', 'monthly']);
  await shots(page, screens, 'note');
  await page.setViewportSize({ width: 375, height: 800 });
  await page.goto(`/ws/${ws}`);
  await expect(field.note).toHaveValue(note);
  expect(await fits(page)).toBe(true);
  await toTop(page.locator('.need[data-q]'));
  await shots(page, screens, 'note-phone');
  await toTop(form.locator('.opening-preview'));
  await shots(page, screens, 'preview-phone');

  await field.title.fill('  ');
  await expect(open).toBeDisabled();
  await field.title.fill('Export one month of tides');
  await open.click();
  await expect(page.getByText('Fab is opening the pull request.')).toBeVisible();
  expect(sent).toEqual([{ instance: 71, revision: 'one', note, title: 'Export one month of tides', body: first.body, automatic: false }]);
  await expect(form).toHaveCount(0);
  // Sent, it is no longer kept for the next pull request here.
  expect(await page.evaluate(ws => JSON.parse(localStorage.getItem('fab-openings'))[ws], ws)).toEqual({});
});

test('what he typed survives live updates, a reload and another page', async ({ browser, fab, screens }) => {
  const { page, ask, form, field, sent, open, home } = await asked(browser, fab, { width: 375, height: 800 });
  await page.goto(`/ws/${ws}`);
  await expect(open).toHaveText('Open without a note');
  await toTop(page.locator('.need[data-q]'));
  expect(await fits(page)).toBe(true);
  await shots(page, screens, 'empty-phone');
  // Typed across refreshes, with the caret where he left it.
  await field.note.focus();
  for (const word of ['Hello ', 'from ', 'the ', 'harbor']) {
    await page.keyboard.type(word);
    await ask(first);
  }
  await expect(field.note).toHaveValue('Hello from the harbor');
  await expect(field.note).toBeFocused();
  // The last key and the reload in one breath.
  await page.evaluate(() => {
    const el = document.querySelector('[data-field="note"]');
    el.value += '!';
    el.dispatchEvent(new Event('input', { bubbles: true }));
    location.reload();
  });
  await expect(field.note).toHaveValue('Hello from the harbor!');
  await home();
  await expect(field.note).toHaveValue('Hello from the harbor!');

  // Back in Build, it is there when fab asks again, beside the new text.
  await ask(null);
  await expect(form).toHaveCount(0);
  await ask({ ...first, revision: 'two', title: 'Export tide tables by month or week' }, { instance: 72 });
  await page.goto(`/ws/${ws}`);
  await expect(field.note).toHaveValue('Hello from the harbor!');
  await expect(field.title).toHaveValue('Export tide tables by month or week');
  await expect(form.locator('.opening-changed')).toHaveCount(0);
  await open.click();
  await expect.poll(() => sent.length).toBe(1);
  expect(sent[0]).toMatchObject({ instance: 72, revision: 'two', note: 'Hello from the harbor!', title: 'Export tide tables by month or week' });
});

test('a refused submit keeps his text and shows what changed', async ({ browser, fab, screens }) => {
  const { page, ask, form, field, sent, reply, open, preview, home } = await asked(browser, fab);
  await home();
  await field.note.fill(note);
  reply({ status: 502, json: { error: 'the server is away' } });
  await open.click();
  await expect(page.getByText('the server is away')).toBeVisible();
  await expect(field.note).toHaveValue(note);

  // The draft changed under the form: his description is beside the new one.
  const mine = first.body + '\n\nI ran it for April.';
  await field.body.fill(mine);
  const body = 'Adds a monthly and a **weekly** export.';
  await page.route('**/v1/questions/*/open', async route => {
    sent.push(route.request().postDataJSON());
    await ask({ ...first, revision: 'two', body });
    await route.fulfill({ status: 409, json: { error: 'the pull request changed since this form was loaded' } });
  }, { times: 1 });
  await open.click();
  await expect(page.getByText('the pull request changed since this form was loaded')).toBeVisible();
  await expect(field.body).toHaveValue(body);
  await expect(field.note).toHaveValue(note);
  const changed = form.locator('.opening-changed');
  await expect(changed).toHaveCount(1);
  await expect(changed).toContainText('Description changed since you last had it here.');
  await expect(changed.locator('pre')).toHaveText(mine);
  await expect(preview).toContainText('weekly');
  await shots(page, screens, 'changed');
  await page.reload();
  await expect(changed.locator('pre')).toHaveText(mine);

  // His again, if he wants it. What opens is what the form shows.
  await changed.getByRole('button', { name: 'Use this instead' }).click();
  await expect(field.body).toHaveValue(mine);
  await expect(changed).toHaveCount(0);
  reply({ json: {} });
  await open.click();
  await expect(page.getByText('Fab is opening the pull request.')).toBeVisible();
  expect(sent.at(-1)).toEqual({ instance: 71, revision: 'two', note, title: first.title, body: mine, automatic: false });
});

test('not asking again is his choice, off until he ticks it', async ({ browser, fab }) => {
  const { page, ask, form, sent, reply, open, home } = await asked(browser, fab);
  await home();
  const always = form.getByRole('checkbox', { name: 'Next time, open pull requests on harbor/tide-tables without asking' });
  await expect(always).not.toBeChecked();
  await always.check();
  reply({ status: 502, json: { error: 'the server is away' } });
  await open.click();
  await expect(page.getByText('the server is away')).toBeVisible();
  await expect(always).toBeChecked();
  await always.uncheck();
  await always.check();
  reply({ json: {} });
  await open.click();
  await expect(page.getByText('Fab is opening the pull request.')).toBeVisible();
  expect(sent.map(s => s.automatic)).toEqual([true, true]);

  // Asked again after that, the box says that it is on, and can turn it off.
  await ask(null);
  await expect(page.getByText('Fab is opening the pull request.')).toHaveCount(0);
  await ask({ ...first, revision: 'two', automatic: true });
  await home();
  await expect(always).toBeChecked();
  await always.uncheck();
  await always.check();
  await always.uncheck();
  await open.click();
  await expect.poll(() => sent.length).toBe(3);
  expect(sent[2]).toMatchObject({ revision: 'two', automatic: false });
});

test('a changed box survives another page and a reload, until he submits', async ({ browser, fab }) => {
  const { page, ask, form, field, sent, open } = await asked(browser, fab);
  await ask({ ...first, automatic: true });
  await page.goto(`/ws/${ws}`);
  const always = form.getByRole('checkbox');
  await expect(always).toBeChecked();
  await field.note.fill(note);
  await always.uncheck();
  await page.getByRole('link', { name: 'Settings' }).first().click();
  await expect(page).toHaveURL(/\/settings/);
  await expect(form).toHaveCount(0);
  await page.goBack();
  await expect(always).not.toBeChecked();
  await expect(field.note).toHaveValue(note);
  await page.reload();
  await expect(field.note).toHaveValue(note);
  await expect(always).not.toBeChecked();
  // The last click and the reload in one breath.
  for (const on of [true, false]) {
    await page.evaluate(() => {
      document.querySelector('[data-field="automatic"]').click();
      location.reload();
    });
    await expect(field.note).toHaveValue(note);
    await expect(always).toBeChecked({ checked: on });
  }
  await open.click();
  await expect(page.getByText('Fab is opening the pull request.')).toBeVisible();
  expect(sent.map(s => [s.automatic, s.note])).toEqual([[false, note]]);
  expect(await page.evaluate(ws => JSON.parse(localStorage.getItem('fab-openings'))[ws], ws)).toEqual({});
  // The next one asks afresh.
  await ask(null);
  await expect(page.getByText('Fab is opening the pull request.')).toHaveCount(0);
  await ask({ ...first, revision: 'two', automatic: true });
  await expect(always).toBeChecked();
});

test('the box follows the setting, and his text stays', async ({ browser, fab }) => {
  const { page, ask, form, field, sent, reply, open, home } = await asked(browser, fab);
  await home();
  const always = form.getByRole('checkbox');
  await field.note.fill(note);
  await always.check();
  await always.uncheck();
  await page.reload();
  await expect(field.note).toHaveValue(note);
  // Another form turned it on since this one was loaded.
  await page.route('**/v1/questions/*/open', async route => {
    sent.push(route.request().postDataJSON());
    await ask({ ...first, revision: 'two', automatic: true });
    await route.fulfill({ status: 409, json: { error: 'whether fab asks changed since this form was loaded' } });
  }, { times: 1 });
  await open.click();
  await expect(page.getByText('whether fab asks changed since this form was loaded')).toBeVisible();
  await expect(always).toBeChecked();
  await expect(field.note).toHaveValue(note);
  await page.reload();
  await expect(always).toBeChecked();
  // Turned off again in Settings.
  await ask({ ...first, revision: 'three' });
  await expect(always).not.toBeChecked();
  reply({ json: {} });
  await open.click();
  await expect(page.getByText('Fab is opening the pull request.')).toBeVisible();
  expect(sent.map(s => [s.revision, s.automatic, s.note])).toEqual([['one', false, note], ['three', false, note]]);
});

test('Settings lists where fab does not ask, and asks again', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 800 } });
  const settings = await (await page.request.get('/v1/settings')).json();
  expect(settings.automaticOpening).toEqual([]);
  let on = ['forge.test/harbor/tide-tables', 'forge.test/lighthouse-keepers.example/lamp-and-foghorn-schedules'].map(repo => ({ repo, id: '' }));
  await page.route('**/v1/settings', route => route.fulfill({ json: { ...settings, automaticOpening: on } }));
  let refuse = true;
  await page.route('**/v1/settings/automatic-opening', async route => {
    expect(route.request().method()).toBe('DELETE');
    if (refuse) return route.fulfill({ status: 502, json: { error: 'the server is away' } });
    const { repo } = route.request().postDataJSON();
    on = on.filter(r => r.repo !== repo);
    await route.fulfill({ json: { automaticOpening: on } });
  });
  await page.goto('/settings');
  const rows = page.locator('[data-automatic]');
  await expect(rows).toHaveCount(2);
  await shots(page, screens, 'settings');
  await page.setViewportSize({ width: 375, height: 800 });
  expect(await fits(page)).toBe(true);
  await toTop(page.getByText('Pull requests on others’ projects'));
  await shots(page, screens, 'settings-phone');

  const again = page.getByRole('button', { name: 'Ask again on forge.test/harbor/tide-tables' });
  await again.click();
  await expect(page.getByText('the server is away')).toBeVisible();
  await expect(rows).toHaveCount(2);
  refuse = false;
  await again.click();
  await expect(rows).toHaveText([/lamp-and-foghorn-schedules/]);
  await expect(page.getByText('the server is away')).toHaveCount(0);
});
