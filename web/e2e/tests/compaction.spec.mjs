import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

test.use({ demo: { settle: '200ms', seed: 'compaction' } });

// Seeded by TestSeedCompaction (fab-dev/testdata/conversation_test.go). The
// live turn replays the saved one's own checkpoints, in the API's shape.
test('compaction in a saved and a running reply', async ({ browser, fab, screens }) => {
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
  const progress = page.locator('.chat-progress');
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
  const saved = await (await page.request.get(api)).json();
  assert.deepEqual(saved.messages.map(m => m.role), [
    'USER', 'ASSISTANT', 'USER', 'SUMMARY', 'ASSISTANT', 'USER', 'USER', 'ASSISTANT', 'USER', 'SUMMARY', 'ASSISTANT',
    'USER', 'SUMMARY', 'ASSISTANT',
  ]);
  assert.doesNotMatch(JSON.stringify(saved), /PRIVATE HANDOFF|compacted/);

  const order = async (...parts) => {
    const text = await history.innerText();
    const at = parts.map((part, i) => text.indexOf(part, i && text.indexOf(parts[i - 1]) + 1));
    assert(at.every((n, i) => n >= 0 && (!i || n > at[i - 1])), `${at}\n${text}`);
  };
  const checkSaved = async () => {
    await history.getByText('Yes, on Saturday morning.').waitFor();
    await expect(dividers).toHaveCount(3);
    // One before the chief has said anything stands between the two of you.
    await expect(history.locator('.chat-message .chat-divider')).toHaveCount(2);
    await expect(headings).toHaveText(['You', 'Chief', 'You · Confirmed', 'Chief', 'You', 'Chief'], { useInnerText: true });
    // Activity on each side keeps its own count, and stays there to open.
    await expect(history.locator('.chat-activity > summary')).toHaveText(['Read 1 brief', 'Read 1 event page', 'Read 1 event page'], { useInnerText: true });
    await order('export notes', 'Context compacted', 'Leave out', 'Leaving those out', 'Context compacted', 'Two failed', 'been retried?', 'Context compacted', 'Saturday');
    await expect(page.locator('body')).not.toHaveText(/PRIVATE HANDOFF|Interrupted|Outcome unknown/, { useInnerText: true });
  };
  await page.goto(`/conversations/${id}`);
  await checkSaved();
  await history.locator('.chat-activity > summary').first().click();
  await history.getByText('brief', { exact: true }).click();
  await history.getByText('Nightly exports feed billing.').waitFor();
  await page.reload();
  await checkSaved();
  await shots('saved');

  // The same turn as it ran, one checkpoint at a time.
  let count = 3;
  await page.route(`**${api}`, route => count === null ? route.continue() : route.fulfill({ json: {
    ...saved,
    conversation: { ...saved.conversation, state: 'running' },
    messages: saved.messages.slice(0, count),
  } }));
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

  // The saved boundary replaces the status. Then the next step streams.
  count = 4;
  await frame(4, null);
  await dividers.waitFor();
  await working.waitFor();
  const text = t => [{ kind: 'TEXT', text: t }];
  await frame(4, null, text('Checking the runs…'));
  await history.getByText('Checking the runs…').waitFor();
  await expect(headings).toHaveText(['You', 'Chief'], { useInnerText: true });
  await order('export notes', 'Context compacted', 'Checking the runs…');
  // A late frame from before the boundary brings neither back.
  await frame(3, { mode: 'auto', before: 182000, seconds: 9 }, text('Stale'));
  await page.evaluate(() => new Promise(done => requestAnimationFrame(() => requestAnimationFrame(done))));
  await working.waitFor();
  await expect(page.locator('body')).not.toHaveText(/Stale|Auto-compacting/, { useInnerText: true });
  await expect(history.getByText('Checking the runs…')).toBeVisible();
  await expect(dividers).toHaveCount(1);

  // A second compaction, then the turn ends with its status still up.
  count = 9;
  await frame(9, { mode: 'auto', before: 175000, seconds: 1 });
  await auto.waitFor();
  await expect(dividers).toHaveCount(1);
  count = null;
  await page.evaluate(() => window.reply.dispatchEvent(new MessageEvent('message', { data: 'null' })));
  await checkSaved();
  await expect(auto).toHaveCount(0);
  await expect(progress.locator('.spin')).toHaveCount(0);
  assert.deepEqual(errors, []);
});
