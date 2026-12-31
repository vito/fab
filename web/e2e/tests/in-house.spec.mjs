import { randomUUID } from 'node:crypto';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// A draft on a forge without drafts: a builder's own callbacks put it on the
// page, and the factory's later states are replayed. Seeded and held as in
// delivery.spec.mjs.
test.use({ demo: { held: true, settle: '200ms', seed: 'delivery', manual: true } });

const head = 'a1b2c3d4e5f60718293a4b5c6d7e8f9001122334';
const next = 'b2c3d4e5f60718293a4b5c6d7e8f900112233445';
const repo = 'forge.test/~team/atlas/repo';
const draft = {
  repo, headRepo: 'forge.test/~tester/atlas/repo', branch: 'fab/typo/topic', base: 'trunk', number: null, url: null,
  title: 'Export orders by month', body: 'Adds a **monthly** export.\n\nChecked against the March ledger.',
  state: 'OPEN', draft: true, head, inHouse: true, draftKey: 'KEY', shown: '',
};
const files = [
  { path: 'export/month.go', kind: 'ADDED', added: 3, removed: 0 },
  { path: 'export/orders and totals.go', kind: 'MODIFIED', added: 1, removed: 2 },
];
const patch = `diff --git a/export/month.go b/export/month.go
new file mode 100644
index 0000000..1111111
--- /dev/null
+++ b/export/month.go
@@ -0,0 +1,3 @@
+package export
+
+const months = 12
diff --git a/export/orders and totals.go b/export/orders and totals.go
index 2222222..3333333 100644
--- a/export/orders and totals.go
+++ b/export/orders and totals.go
@@ -1,3 +1,2 @@
 package export
-// TODO: months
-var rows int
+var rows, ${'very_long_name_'.repeat(12)} int
`;

const shots = async (page, screens, name) => {
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/${name}-${colorScheme}.png` });
  }
};
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test('a builder’s draft shows where its pull request would be, with its diff', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  await page.addInitScript(() => {
    window.EventSource = class extends EventSource {
      constructor(url) { super(url); window.feed = this; }
    };
  });
  const post = async (op, data) => {
    const res = await page.request.post(`/v1/workstreams/typo/delivery/${op}`, { data: { token: 'test-typo', ...data } });
    expect(res.ok(), await res.text()).toBe(true);
  };
  const submit = receipt => post('submit', { attempt: '2:1', nonce: randomUUID(), receipt });
  await page.goto('/ws/typo');
  await page.waitForFunction(() => window.feed?.readyState === EventSource.OPEN);
  const card = page.locator('.draft-card');
  await expect(card).toHaveCount(0);

  await submit({ key: randomUUID(), kind: 'draft', actor: 'tester', target: draft, observed: draft });
  await post('diff', { diff: { head, files, patch } });
  await page.reload();
  await expect(card.locator('h3')).toHaveText(draft.title);
  await expect(card).toContainText('No pull request yet. fab opens it once review passes, or asks you first if the project isn\'t yours.');
  await expect(card.locator('.kv')).toContainText('fab/typo/topic → trunk');
  await expect(card.locator('.kv')).toContainText('forge.test/~tester/atlas/repo');
  await expect(card.locator('.kv')).toContainText(head.slice(0, 8));
  // No number, and nothing to follow.
  const chip = page.locator('.rail .chip').getByText('Draft in fab');
  await expect(chip).toBeVisible();
  await expect(page.locator('.rail a.chip, .page-sub a.chip')).toHaveCount(0);
  await expect(page.locator('body')).not.toContainText(/#(0|null)\b/);

  await card.getByText('Description').click();
  await expect(card.locator('.draft-description strong')).toHaveText('monthly');
  const diff = card.locator('.draft-diff');
  await expect(diff.locator('summary').first()).toHaveText('2 files, +4 −2');
  await diff.locator('summary').first().click();
  await diff.getByText('orders and totals.go').click();
  await expect(diff.locator('.draft-patch:visible')).toContainText('-// TODO: months');
  await expect(diff.locator('.draft-patch:visible .added')).toHaveCount(1);
  await shots(page, screens, 'draft');

  await page.setViewportSize({ width: 375, height: 800 });
  await card.scrollIntoViewIfNeeded();
  expect(await fits(page)).toBe(true);
  await shots(page, screens, 'draft-phone');

  // The next push's patch replaces the one on show.
  await submit({ key: randomUUID(), kind: 'push', actor: 'tester', sha: next, target: draft, push: { ref: 'refs/heads/' + draft.branch, sha: next }, observed: { ...draft, head: next } });
  await post('diff', { diff: { head: next, files: files.slice(0, 1), patch: patch.replace('months = 12', 'months = 13') } });
  await page.evaluate(() => window.feed.dispatchEvent(new Event('transition')));
  await expect(diff.locator('summary').first()).toHaveText('1 file, +3 −0');
  await diff.getByText('month.go').click();
  await expect(diff.locator('.draft-patch:visible')).toContainText('months = 13');
});

test('a conversation says its work’s draft is in fab, beside one to merge', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 800 } });
  const at = minute => new Date(Date.now() - minute * 60000).toISOString();
  const told = (turn, workstream, outcome, minute) => ({ turn, at: at(minute), state: 'idle', items: [{ workstream, outcome, at: at(minute) }] });
  const conversation = {
    id: 'a-1', title: 'Export orders from both repositories', state: 'idle', model: 'gpt-5', updatedAt: at(3),
    sidebar: {
      updates: [told(2, 'atlas/months', 'left in fab', 50), told(3, 'atlas/totals', 'to merge', 40)],
      since: { why: 'wrote', at: at(90) }, through: { turn: 3, ended: at(40), started: '' }, proposals: [],
      work: [{ workstream: 'atlas/export-by-month', state: 'draft', at: at(30) }, { workstream: 'atlas/totals-by-day', state: 'merge', at: at(20) }],
    },
  };
  await page.route('**/v1/conversations', route => route.fulfill({ json: { conversations: [conversation] } }));
  await page.goto('/conversations');
  const lines = page.locator('.r .wlog li');
  await expect(lines.locator('.end')).toHaveText(['left in fab', 'to merge', 'draft in fab', 'to merge']);
  await expect(lines.nth(2).locator('.go')).toHaveAccessibleName('/atlas/export-by-month, draft in fab: open the workstream');
  for (const [name, width] of [['sidebar', 1320], ['sidebar-phone', 375]]) {
    await page.setViewportSize({ width, height: 800 });
    expect(await fits(page)).toBe(true);
    // Its name stays whole beside the longest of these.
    expect(await lines.locator('.leaf').evaluateAll(all => all.filter(el => el.scrollWidth > el.clientWidth).length)).toBe(0);
    await shots(page, screens, name);
  }
});

test('from held to opened, revised and left in fab', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 960 } });
  const d = await (await page.request.get('/v1/workstreams/charts')).json();
  const w = (await (await page.request.get('/v1/workstreams')).json()).workstreams.find(w => w.id === 'charts');
  await page.route('**/v1/workstreams', route => route.fulfill({ json: { workstreams: [w] } }));
  await page.route('**/v1/workstreams/charts', route => route.fulfill({ json: d }));
  const url = `https://${repo}/changes/7`;
  const show = async (phase, pr, publication = '') => {
    d.workstream.phase = w.phase = phase;
    d.state.publication = w.publication = publication;
    d.state.prs = w.prs = [{ ...draft, ...pr }];
    await page.goto('/ws/charts');
    await page.locator('.page-title-row').getByText(phase[0].toUpperCase() + phase.slice(1), { exact: true }).waitFor({ timeout: 10_000 });
  };
  const card = page.locator('.draft-card');
  const link = page.locator('.rail a.chip');
  d.draftDiff = { head, files, hasPatch: false };
  d.agents = w.agents = [];

  // Home names it without a number, and never among the open pull requests.
  await show('deliver', {}, 'Leave as draft');
  await expect(card).toContainText('No pull request was opened.');
  await card.locator('.draft-diff > summary').click();
  await expect(card).toContainText('too large to keep here');
  await page.goto('/');
  await expect(page.locator('[data-card="charts"] .floor-states')).toContainText('Draft in fab');
  await page.locator('[data-queue="Deliver"]').click();
  await expect(page.locator('[data-ws="charts"] .chip')).toHaveText('Draft in fab');
  await expect(page.locator('[data-tab="Open PRs"]')).toHaveText(/0|^Open PRs$/);

  // Opened, it is an ordinary pull request.
  const opened = { number: 7, url, draft: false, shown: head };
  await show('deliver', opened);
  await expect(link).toHaveAttribute('href', url);
  await expect(link).toHaveText('repo #7');
  await expect(card).toHaveCount(0);

  // A later commit waits in fab, and the pull request says so.
  await show('gate', { ...opened, head: next });
  await expect(link).toHaveAttribute('href', url);
  await expect(card).toContainText(`#7 still shows ${head.slice(0, 8)}. It gets this version once review passes.`);
  await expect(card.locator('.draft-diff > summary')).toHaveText(`2 files, +4 −2 · as of ${head.slice(0, 8)}`);
  await shots(page, screens, 'next-version');
  await show('deliver', { ...opened, head: next }, 'Keep the last version');
  await expect(card).toContainText(`#7 still shows ${head.slice(0, 8)}.`);
  await expect(card).not.toContainText('It gets this version');

  // Abandoned before it was opened: nothing waits, and there is no link.
  await show('abandoned', { state: 'CLOSED' });
  await expect(card).toHaveCount(0);
  await expect(link).toHaveCount(0);
});
