import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '200ms', seed: 'compaction' } });

// Seeded by TestSeedCompaction (fab-dev/testdata/conversation_test.go).
async function open(browser, fab, screens) {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1280, height: 840 }, colorScheme: 'light' });
  page.setDefaultTimeout(10000);
  const errors = [];
  page.on('pageerror', e => errors.push(e.message));
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args);
        if (this.url.endsWith('/live')) window.reply = this;
      }
    };
  });
  const history = page.locator('.chat-history');
  const dividers = history.getByText('Context compacted', { exact: true });
  const headings = history.locator('.chat-message > strong:visible');
  const earlier = page.getByRole('button', { name: 'Show earlier messages' });
  const shot = async name => {
    await page.evaluate(() => document.fonts.ready);
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `overflow: ${name}`);
    await page.screenshot({ path: `${screens}/${name}.png`, animations: 'disabled' });
  };
  // Each view in the default schemes and on a phone.
  const shots = async name => {
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await shot(`${name}-${colorScheme}`);
    }
    await page.setViewportSize({ width: 375, height: 812 });
    await shot(`${name}-phone`);
    await page.setViewportSize({ width: 1280, height: 840 });
    await page.emulateMedia({ colorScheme: 'light' });
    await page.waitForSelector('html[data-variant="light"]');
  };
  const { conversations: [{ id }] } = await (await page.request.get('/v1/conversations')).json();
  const api = `/v1/conversations/${id}`;
  const read = async (query = '') => (await page.request.get(api + query)).json();
  const full = await read('?omit=0');
  assert.deepEqual(full.messages.map(m => m.role), [
    'USER', 'ASSISTANT', 'USER', 'SUMMARY', 'ASSISTANT', 'USER', 'USER', 'ASSISTANT', 'USER', 'SUMMARY', 'ASSISTANT',
    'USER', 'SUMMARY', 'ASSISTANT',
  ]);
  const order = (...parts) => expect(history).toHaveText(new RegExp(parts.map(p => p.replace('?', '\\?')).join('[^]*')), { useInnerText: true });
  // By default, the last turn: its question, the divider and the reply.
  const checkSaved = async () => {
    await history.getByText('Yes, on Saturday morning.').waitFor();
    await expect(dividers).toHaveCount(1);
    await expect(headings).toHaveText(['You', 'Chief'], { useInnerText: true });
    await expect(history.locator('.chat-activity')).toHaveCount(0);
    await order('Show earlier messages', 'been retried?', 'Context compacted', 'Saturday');
    await expect(page.locator('body')).not.toHaveText(/PRIVATE HANDOFF|Two failed|Interrupted|Outcome unknown/, { useInnerText: true });
  };
  await page.goto(`/conversations/${id}`);
  await checkSaved();
  return { page, id, api, read, full, history, dividers, headings, earlier, shots, order, checkSaved, errors };
}

test('a saved conversation goes back one compaction at a time', async ({ browser, fab, screens }) => {
  const { page, read, full, history, dividers, headings, earlier, shots, order, checkSaved, errors } = await open(browser, fab, screens);
  const saved = await read();
  assert.deepEqual(saved.messages, full.messages.slice(11));
  assert.equal(saved.omitted.messages, 11);
  assert.doesNotMatch(JSON.stringify([saved, full]), /PRIVATE HANDOFF|compacted/);
  await shots('saved');

  const back = async (count, ...parts) => {
    await earlier.click();
    await expect(dividers).toHaveCount(count);
    await order(...parts, 'been retried?', 'Context compacted', 'Saturday');
  };
  await back(2, 'Which exports failed', 'Context compacted', 'Two failed');
  await expect(history.getByText('Leaving those out.')).toHaveCount(0);
  await back(3, 'Which exports failed', 'Context compacted', 'Leave out', 'Leaving those out', 'Context compacted', 'Two failed');
  await expect(history.getByText('I\'ll start with the export notes.')).toHaveCount(0);
  await back(3, 'export notes', 'Context compacted', 'Leave out', 'Leaving those out', 'Context compacted', 'Two failed');
  await expect(earlier).toHaveCount(0);
  // One before the chief has said anything stands between the two of you.
  await expect(history.locator('.chat-message .chat-divider')).toHaveCount(2);
  await expect(headings).toHaveText(['You', 'Chief', 'You · Confirmed', 'Chief', 'You', 'Chief'], { useInnerText: true });
  // Activity on each side keeps its own count, and stays there to open.
  await expect(history.locator('.chat-activity > summary')).toHaveText(['Read 1 brief', 'Read 1 event page', 'Read 1 event page'], { useInnerText: true });
  await expect(page.locator('body')).not.toHaveText(/PRIVATE HANDOFF|Interrupted|Outcome unknown/, { useInnerText: true });
  await history.locator('.chat-activity > summary').first().click();
  await history.getByText('brief', { exact: true }).click();
  await history.getByText('Nightly exports feed billing.').waitFor();
  await shots('saved-earlier');
  await page.reload();
  await checkSaved();
  assert.deepEqual(errors, []);
});

test('compaction in a running reply', async ({ browser, fab, screens }) => {
  const { page, api, full, history, dividers, headings, shots, order, checkSaved, errors } = await open(browser, fab, screens);
  const progress = page.locator('.chat-progress');
  // The first turn as it ran, one of its own checkpoints at a time, in the
  // API's shape: count messages, from the compaction at start.
  let count = 3, start = 0;
  const running = () => ({
    ...full, conversation: { ...full.conversation, state: 'running' },
    ...(start === 0 ? { messages: full.messages.slice(0, count) } : {
      messages: [full.messages[0], ...full.messages.slice(start, count)],
      omitted: { ...full.omitted, messages: start - 1, gap: start - 1, committed: start - 1,
        followups: full.messages.slice(0, start).filter(m => m.sendState).length },
    }),
  });
  await page.route(`**${api}*`, route => count === null ? route.continue() : route.fulfill({ json: running() }));
  const frame = (base, compaction, blocks = [], tools = 0) => page.evaluate(data => {
    window.reply.dispatchEvent(new MessageEvent('message', { data }));
  }, JSON.stringify({ base, blocks, tools, ...(compaction && { compaction }) }));
  const working = progress.getByText('Chief is working…');
  const auto = progress.getByText('Auto-compacting context…');
  await page.reload();
  await working.waitFor();
  await page.waitForFunction(() => window.reply?.readyState === EventSource.CLOSED);

  await frame(3, { mode: 'auto', before: 182000, seconds: 4 });
  await auto.waitFor();
  await expect(progress).toHaveText(/~182k tokens\s*4s/, { useInnerText: true });
  await expect(working).toHaveCount(0);
  // It is the turn's status: no reply, heading or divider of its own.
  await expect(headings).toHaveText(['You', 'Chief'], { useInnerText: true });
  await expect(history.locator('.chat-preview')).toHaveCount(0);
  await expect(dividers).toHaveCount(0);
  await expect(page.getByRole('button', { name: 'Interrupt' })).toBeEnabled();
  await frame(3, { mode: 'auto', before: 182000, seconds: 5 });
  await progress.getByText('5s').waitFor();
  await expect(auto).toHaveCount(1);
  await shots('live');

  await frame(3, null);
  await working.waitFor();
  // Older holders, or a span without the optional details.
  await frame(3, { mode: 'manual', seconds: 0 });
  await progress.getByText(/^Compacting context…/).waitFor();
  await expect(progress).not.toHaveText(/tokens/, { useInnerText: true });

  // The saved boundary replaces the status, and what it summarized goes.
  // Then the next step streams, at a base that still counts it.
  count = 4;
  start = 3;
  await frame(4, null);
  await dividers.waitFor();
  await working.waitFor();
  await expect(history.getByText('I\'ll start with the export notes.')).toHaveCount(0);
  const text = t => [{ kind: 'TEXT', text: t }];
  await frame(4, null, text('Checking the runs…'));
  await history.getByText('Checking the runs…').waitFor();
  await expect(headings).toHaveText(['You', 'Chief'], { useInnerText: true });
  await order('Which exports failed', 'Context compacted', 'Checking the runs…');
  // A late frame from before the boundary brings neither back.
  await frame(3, { mode: 'auto', before: 182000, seconds: 9 }, text('Stale'));
  await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))));
  await working.waitFor();
  await expect(page.locator('body')).not.toHaveText(/Stale|Auto-compacting/, { useInnerText: true });
  await expect(history.getByText('Checking the runs…')).toBeVisible();
  await expect(dividers).toHaveCount(1);

  // The saved steps replace their preview, once.
  await frame(7, null, text('Leaving those'));
  count = 8;
  await frame(8, null);
  await history.getByText('Leaving those out.').waitFor();
  await expect(history.getByText(/^Leaving those/)).toHaveCount(1);
  await expect(history.getByText('Checking the runs…')).toHaveCount(0);
  await expect(history.locator('.chat-preview')).toHaveCount(0);

  // A second compaction, first as a status and then as the new start.
  count = 9;
  await frame(9, { mode: 'auto', before: 175000, seconds: 1 });
  await auto.waitFor();
  await expect(dividers).toHaveCount(1);
  count = 10;
  start = 9;
  await frame(10, null, text('Two failed so far'));
  await history.locator('.chat-preview').getByText('Two failed so far').waitFor();
  await expect(history.getByText('Leaving those out.')).toHaveCount(0);
  await expect(dividers).toHaveCount(1);
  await order('Which exports failed', 'Context compacted', 'Two failed so far');

  // Then the turn ends with a status still up.
  await frame(10, { mode: 'auto', before: 175000, seconds: 1 });
  await auto.waitFor();
  count = null;
  await page.evaluate(() => window.reply.dispatchEvent(new MessageEvent('message', { data: 'null' })));
  await checkSaved();
  await expect(auto).toHaveCount(0);
  await expect(progress.locator('.spin')).toHaveCount(0);
  assert.deepEqual(errors, []);
});
