// What the specs that walk Notes share: a page, the notes API behind it, and
// the reader.
import assert from 'node:assert/strict';

export async function notesPage(browser, url, viewport = { width: 1280, height: 900 }) {
  const page = await browser.newPage({ baseURL: url, viewport, reducedMotion: 'reduce' });
  page.setDefaultTimeout(10000);
  const errors = [], mutations = [];
  page.on('pageerror', e => errors.push(e.message));
  page.on('request', req => { if (req.method() !== 'GET') mutations.push(req.url()); });
  const reader = page.locator('dialog.reader');
  return {
    page, errors, mutations, reader,
    // The note the reader shows, and the revision before it.
    current: reader.locator('.history > .note-body'),
    answered: reader.locator('.rev').first(),
    visit: path => page.goto(path, { waitUntil: 'domcontentloaded' }),
    nav: name => page.locator('nav').getByRole('link', { name, exact: true }).click(),
    manage: () => page.getByRole('button', { name: 'Manage scope' }).click(),
    note: async data => {
      const res = await page.request.post('/v1/notes', { data });
      assert.equal(res.status(), 201, await res.text());
    },
    read: async id => (await page.request.get('/v1/notes/' + encodeURIComponent(id))).json(),
  };
}
