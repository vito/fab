// Which questions a conversation asks the owner to answer. The threads come
// from TestSeedQuestions (fab-dev/testdata/conversation_test.go): real notes,
// receipts and projection. Answers go through the live API.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '4s', seed: 'questions' } });

async function open(browser, fab, title) {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 900 }, colorScheme: 'light' });
  page.setDefaultTimeout(10000);
  const { conversations } = await (await page.request.get('/v1/conversations')).json();
  const { id } = conversations.find(c => c.title.startsWith(title));
  const path = '/v1/conversations/' + id;
  const writes = [];
  page.on('request', r => {
    const { pathname } = new URL(r.url());
    if (r.method() !== 'GET' && !pathname.endsWith('/proposals/seen')) writes.push(pathname);
  });
  const history = page.locator('.chat-history');
  const note = async key => (await page.request.get('/v1/notes/' + encodeURIComponent(key))).json();
  const post = async data => {
    const res = await page.request.post('/v1/notes', { data });
    assert(res.ok(), await res.text());
  };
  return {
    page, path, writes, history, note, post,
    visit: () => page.goto('/conversations/' + id, { waitUntil: 'domcontentloaded' }),
    card: q => history.locator(`[data-question="${q}"]`),
    answer: el => el.getByRole('button', { name: 'Answer', exact: true }),
    detail: async () => (await page.request.get(path)).json(),
  };
}

const settled = page => page.evaluate(() => document.fonts.ready);

test.describe('outstanding design questions', () => {
  test.use({ demo: { seed: 'questions', manual: true, held: true } });

  test('four answers leave a completed build and report alone', async ({ browser, fab, clock }) => {
    const { page, visit, note, card, answer, writes } = await open(browser, fab, 'What decisions remain');
    const study = async () => (await page.request.get('/v1/workstreams/study')).json();
    const res = await page.request.post('/v1/workstreams', { data: {
      path: 'study', title: 'Compare export formats', repo: 'sample/atlas', stages: ['build'],
    } });
    assert(res.ok(), await res.text());
    await visit();
    // The first form is already filled in when the work finishes.
    const questions = ['study/header', 'study/archive', 'study/zone', 'study/limits'];
    const field = id => card(id).getByLabel('Answer', { exact: true });
    await field(questions[0]).fill('Yes');
    await clock.settle('study');
    await expect.poll(async () => (await study()).workstream.phase).toBe('done');
    await clock.settle('study'); // reporter
    await expect.poll(async () => (await study()).state.report.status).toBe('done');
    const before = await study();
    assert.equal(before.task.status, 'DONE');
    for (const id of questions) {
      if (id !== questions[0]) await field(id).fill('Yes');
      const receipt = page.waitForResponse(r => r.url().endsWith('/answer'));
      await answer(card(id)).click();
      const response = await receipt;
      assert(response.ok(), await response.text());
      const { steered, sentTo } = await response.json();
      assert.deepEqual([steered, sentTo], [[], []]);
      await card(id).locator('[data-answered]').waitFor();
      await expect(card(id).locator('.outcome')).toHaveCount(0);
      const { history } = await note(id);
      assert.deepEqual(history.map(n => [n.kind, n.by]), [['QUESTION', 'AGENT'], ['DECISION', 'USER']]);
      assert.equal(history[1].text, 'Yes');
    }
    assert.deepEqual(writes, questions.map(id => `/v1/notes/${encodeURIComponent(id)}/answer`));
    const after = await study();
    for (const key of ['state', 'steers', 'task', 'reports', 'resultsSince']) assert.deepEqual(after[key], before[key], key);
    assert.deepEqual(after.agents.map(a => a.handle), before.agents.map(a => a.handle));
    assert.equal(after.workstream.phase, 'done');
    const log = await page.request.get('/v1/workstreams/study/events?kind=steer');
    assert.deepEqual((await log.json()).events, []);
  });
});

test('reads and mentions stay links; only the proposal has a form', async ({ browser, fab, screens }) => {
  const { page, path, writes, history, note, visit, detail } = await open(browser, fab, 'Compare the open');
  const noteReads = [];
  page.on('request', r => { if (r.url().includes('/v1/notes/')) noteReads.push(r.url()); });
  await visit();
  const draft = page.locator('#review-panel [data-draft="export/name"]');
  await draft.getByRole('button', { name: 'Save question for later' }).waitFor();
  const related = (await detail()).related.filter(r => r.kind === 'QUESTION');
  assert.equal(related.length, 5);
  await expect(history.locator('.chat-document')).toHaveCount(0);
  await expect(page.locator('[data-question]')).toHaveCount(0);
  assert.deepEqual(noteReads, []); // links need no question histories
  await history.getByText('Read 5 notes').waitFor();
  await page.locator('.chat-related > summary').click();
  await expect(page.locator('.chat-related')).toHaveText(/5 referenced/, { useInnerText: true });
  await page.locator('.chat-related > summary').click();
  await settled(page);
  await page.screenshot({ path: `${screens}/references.png` });

  // The reader answers a linked question in place, without a chat message.
  const thread = page.url();
  const link = history.locator('.inline-note').filter({ hasText: 'export/header' });
  await link.click();
  const reader = page.locator('dialog.reader');
  await reader.getByRole('radio', { name: 'Drop' }).check();
  assert.deepEqual(writes, []);
  assert.equal((await note('export/header')).note.kind, 'QUESTION');
  await reader.getByRole('button', { name: 'Send answer' }).click();
  await reader.locator('[data-answered]').waitFor();
  await page.keyboard.press('Escape');
  await reader.waitFor({ state: 'hidden' });
  assert.equal(page.url(), thread);
  assert.deepEqual(writes, ['/v1/notes/export%2Fheader/answer']);
  assert.equal((await note('export/header')).note.text, 'Drop');

  // A proposal saved for later keeps its one form, and says why it's there.
  await draft.getByRole('button', { name: 'Save question for later' }).click();
  await draft.getByText(/^Saved for later here · r1/).waitFor();
  await page.reload();
  const mention = history.locator('.chat-ref[data-ref="export/name"]');
  await expect(mention).toContainText('Unanswered');
  await mention.click();
  await draft.getByText(/^Saved for later here · r1/).waitFor();
  await expect(page.locator('[data-question]')).toHaveCount(1);
  assert.deepEqual(writes.slice(1), [new URL(path + '/proposals/accept', fab).pathname]);
});

test('a presented question is live beside its reason, then moves to the latest request', async ({ browser, fab, screens }) => {
  const q = 'export/format';
  const { page, path, writes, history, note, post, visit, card, answer, detail } = await open(browser, fab, 'Which export choice');
  const before = await note(q);
  // Hold back the last turn, where the chief asks again. The server marks
  // the first request as moved only once there is a later one.
  let full = false;
  const cut = 'Ask me again.';
  await page.route('**' + path + '*', async route => {
    const response = await route.fetch();
    const json = await response.json();
    if (!full) {
      json.messages.length = json.messages.findIndex(m => m.text === cut);
      for (const b of json.messages.flatMap(m => m.blocks)) if (b.activity) delete b.activity.later;
      json.conversation.updatedAt = '2026-01-01T00:00:00Z';
    }
    await route.fulfill({ response, json });
  });
  await visit();
  await card(q).getByText('Which separator should the export use?').waitFor();
  await expect(history.locator('.chat-document')).toHaveCount(1);
  // Between the explanation and the rest of the reply, outside tool details.
  const [reason, rest] = await card(q).evaluate(el => {
    const section = el.closest('.chat-document'), near = n => n && (n.matches('.prose') ? n.textContent : null);
    const walk = (n, dir) => { while (n && near(n) === null) n = n[dir]; return near(n); };
    return [walk(section.previousElementSibling, 'previousElementSibling'), walk(section.nextElementSibling, 'nextElementSibling')];
  });
  assert.match(reason, /can settle now:$/);
  assert.match(rest, /can wait/);
  assert.equal(await card(q).evaluate(el => el.closest('details')), null);
  await history.getByText('Presented by the chief').waitFor();
  await expect(card(q)).toHaveText(/Comma\s*Recommended[^]*Semicolon[^]*Other/, { useInnerText: true });
  await expect(card(q).locator('input:checked')).toHaveCount(0);
  await expect(answer(card(q))).toBeDisabled();
  // The other reference is only a link. So are the later read and mention,
  // and neither failed call has a form.
  assert(await history.locator('.inline-note').filter({ hasText: 'export/header' }).count() >= 2);
  await expect(history.locator('.inline-note').filter({ hasText: q })).toHaveCount(1);
  await history.getByText(/2 errors/).waitFor();
  await settled(page);
  await card(q).scrollIntoViewIfNeeded();
  await page.screenshot({ path: `${screens}/presented-light.png` });

  // Presenting wrote nothing.
  assert.deepEqual(await note(q), before);
  assert.deepEqual((await detail()).proposals, []);
  assert.deepEqual(writes, []);

  // An earlier choice must not answer a revised question.
  await card(q).getByRole('radio', { name: 'Semicolon' }).check();
  await card(q).getByLabel('Answer', { exact: true }).fill('Excel needs it');
  await post({ id: q, kind: 'QUESTION', text: 'Which separator for European exports?', options: ['Comma', 'Semicolon'], recommended: 'Semicolon', blocking: true });
  await card(q).getByText('Which separator for European exports?').waitFor();
  await expect(card(q)).toHaveText(/not applied to this revision:[^]*Semicolon[^]*Excel needs it/, { useInnerText: true });
  await expect(card(q).locator('input:checked')).toHaveCount(0);
  await expect(answer(card(q))).toBeDisabled();

  // Asked again while typing: one form, further down, with the same input.
  await card(q).getByRole('radio', { name: 'Semicolon' }).check();
  await card(q).getByLabel('Answer', { exact: true }).fill('For Europe only');
  full = true;
  await history.getByText('Here it is, with nothing changed since:').waitFor();
  await expect(card(q)).toHaveCount(1);
  await expect(card(q).getByRole('radio', { name: 'Semicolon' })).toBeChecked();
  await expect(card(q).getByLabel('Answer', { exact: true })).toHaveValue('For Europe only');
  const earlier = history.getByRole('button', { name: `Asked again · /${q} →` });
  await expect(earlier).toHaveCount(1);
  assert(await earlier.evaluate((el, id) => !!(el.compareDocumentPosition(document.getElementById(id)) & Node.DOCUMENT_POSITION_FOLLOWING), 'question-' + q));
  await earlier.click();
  await page.waitForFunction(id => document.activeElement?.id === id, 'question-' + q);
  await page.screenshot({ path: `${screens}/presented-again.png` });

  // The note becomes a DECISION before the routing receipt arrives.
  const delivery = Promise.withResolvers();
  await page.route('**/notes/*/answer', route => delivery.resolve(route), { times: 1 });
  await answer(card(q)).click();
  const route = await delivery.promise;
  const response = await route.fetch();
  assert.deepEqual((await response.json()).ready, ['export']);
  const fresh = page.waitForResponse(r => new URL(r.url()).pathname === path);
  await page.locator('.chat-related > summary').click();
  assert((await (await fresh).json()).related.some(r => r.path === q && r.kind === 'DECISION'));
  await card(q).getByText('Sending…').waitFor();
  await expect(card(q)).toHaveCount(1);
  await expect(answer(card(q))).toHaveCount(0);
  await route.fulfill({ response });
  await card(q).getByText(/Ready to start/).waitFor();
  await page.waitForTimeout(300);
  const reads = [];
  page.on('request', r => { if (r.method() === 'GET' && r.url().includes('/v1/notes/')) reads.push(r.url()); });
  await post({ id: 'elsewhere', kind: 'DECISION', text: 'Unrelated change' });
  await page.waitForTimeout(5500);
  assert.deepEqual(reads, []);
  await expect(card(q).locator('[data-answered]')).toHaveCount(1);

  // The answer outlives its receipt, with no form.
  const answered = async () => {
    await card(q).locator('.answer-quote').getByText('For Europe only').waitFor();
    await card(q).locator('.answered-question').getByText('Which separator for European exports?').waitFor();
    await expect(card(q).locator('textarea, input')).toHaveCount(0);
  };
  await card(q).locator('[title="dismiss"]').click();
  await answered();
  await page.reload();
  await answered();
  assert.deepEqual(writes, ['/v1/notes/export%2Fformat/answer']);
  assert.equal((await note(q)).note.text, 'Semicolon\n\nFor Europe only');
});

test('a recorded question keeps its form; an answered one keeps its answer', async ({ browser, fab, screens }) => {
  const { page, writes, history, note, visit, card, answer, post } = await open(browser, fab, 'Record a question');
  await page.emulateMedia({ colorScheme: 'dark' });
  await visit();
  const rounding = card('export/rounding');
  await rounding.getByText('How should totals be rounded?').waitFor();
  await history.getByText('Recorded here', { exact: true }).waitFor();
  await rounding.getByText('Recommended: Half up, to cents').waitFor();
  // The forms load after the transcript, without pushing its end off screen.
  await card('export/currency').locator('.answer-quote').waitFor();
  await page.waitForFunction(() => {
    const h = document.querySelector('.chat-history');
    return h.scrollTop > 0 && h.scrollTop + h.clientHeight >= h.scrollHeight - 1;
  });
  await expect(history.locator('.chat-action')).toHaveText(/Wrote ·\s+export\/rounding/, { useInnerText: true });
  await expect(rounding).toHaveCount(1);
  assert(await rounding.evaluate(el => !!(el.compareDocumentPosition(document.querySelectorAll('.chat-source')[1]) & Node.DOCUMENT_POSITION_FOLLOWING)));

  const currency = card('export/currency');
  await currency.locator('.answered-question').getByText('Show the currency code?').waitFor();
  await expect(currency.locator('.answer-quote')).toHaveText(/Yes[^]*After the total\./, { useInnerText: true });
  await expect(currency.locator('textarea, input, button')).toHaveCount(0);
  await settled(page);
  await page.screenshot({ path: `${screens}/recorded-dark.png` });

  // On a phone, typed text survives a reload of the data behind it.
  await page.setViewportSize({ width: 375, height: 812 });
  await rounding.getByLabel('Answer', { exact: true }).fill('Half even');
  await post({ id: 'export/zone', kind: 'QUESTION', text: 'Which time zone for dates and times?' });
  await page.waitForTimeout(500);
  await expect(rounding.getByLabel('Answer', { exact: true })).toHaveValue('Half even');
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await rounding.scrollIntoViewIfNeeded();
  await page.screenshot({ path: `${screens}/recorded-mobile.png` });
  await answer(rounding).click();
  await rounding.locator('[data-answered]').waitFor();
  assert.deepEqual(writes, ['/v1/notes/export%2Frounding/answer']);
  assert.equal((await note('export/rounding')).note.text, 'Half even');

  // Dropped or no longer a question: history, not a form.
  await post({ id: 'export/currency', kind: 'TASK', text: 'Show the currency code' });
  await currency.getByText('No longer open').waitFor();
  await expect(currency.locator('textarea, input')).toHaveCount(0);
});
