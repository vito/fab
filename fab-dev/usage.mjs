import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070' });
  page.setDefaultTimeout(7000);
  const post = async (path, data) => {
    const res = await page.request.post('/v1/' + path, { data });
    assert.ok(res.ok(), await res.text());
  };
  const ws = 'atlas/export';
  await post('workstreams', { path: ws, title: 'Order export', repo: 'sample/atlas' });
  for (let i = 0; i < 60; i++) {
    const activity = await (await page.request.get('/v1/activity')).json();
    if (activity.some(e => e.id === ws + ':Q-1')) break;
    await page.waitForTimeout(100);
  }
  await post('questions/' + encodeURIComponent(ws + ':Q-1') + '/answer', { answer: 'Rerun the gate' });
  const endpoint = '/v1/token-usage/summary?window=all&ws=' + encodeURIComponent(ws);
  let report;
  for (let i = 0; i < 60; i++) {
    report = await (await page.request.get(endpoint)).json();
    if (report.total.covered === 4) break;
    await page.waitForTimeout(100);
  }
  assert.equal(report.total.covered, 4);
  await page.goto('/ws/' + ws);
  await page.getByRole('button', { name: 'more', exact: true }).click();
  await page.getByRole('link', { name: 'Token usage' }).click();
  const rows = page.locator('.usage-stream');
  const parts = page.locator('.usage-part');
  await parts.first().waitFor();
  assert.equal(await rows.count(), 1);
  assert.deepEqual(await page.locator('.usage-metrics strong').allTextContents(), ['25,240', '72,000', '2,768']);
  assert.deepEqual(await page.locator('.usage-key strong').allTextContents(), ['6,310', '12,620', '6,310']);
  assert.deepEqual(await page.locator('.usage-bar strong').allTextContents(), Array(4).fill('6,310'));
  assert.deepEqual(await parts.evaluateAll(els => els.map(el => el.firstChild.firstChild.textContent)),
    ['Build', 'Gate round 1', 'Gate round 2', 'Report']);
  for (const part of await parts.all()) {
    assert.deepEqual(await part.locator('.usage-number').allInnerTexts(), ['6,310', '18,000', '692']);
  }

  // After the rerun, Gate accounts for two of the four equal snapshots.
  const ring = page.locator('.usage-ring');
  assert.match(await ring.evaluate(el => getComputedStyle(el).backgroundImage), /conic-gradient.*25%.*75%/);
  await page.getByText('All workstreams', { exact: true }).click();
  const bars = page.locator('.usage-bar');
  await bars.first().filter({ hasText: ws }).waitFor();
  const widths = await bars.first().locator('.usage-stack').evaluate(el =>
    Array.from(el.children, part => Math.round(100 * part.getBoundingClientRect().width / el.getBoundingClientRect().width)));
  assert.deepEqual(widths, [25, 50, 25]);
  await page.locator('.usage-metrics button').nth(1).click();
  await bars.first().filter({ hasText: '72,000' }).click();
  await parts.first().waitFor();
  assert.equal(await ring.innerText(), 'Cached reads');
  assert.deepEqual(await page.locator('.usage-key strong').allTextContents(), ['18,000', '36,000', '18,000']);

  // The demo uses identical counters. Vary them to separate the rankings,
  // including measured zero vs unknown, and an input larger than int32.
  const stream = (uncached, reads, output, calls = 1) => {
    const total = { uncached, reads, output, calls, agents: 1, covered: calls, missing: 1 - calls };
    return { total, parts: { builder: total } };
  };
  report.streams = { a: stream(0, 0, 0, 0), b: stream(0, 100, 0), c: stream(1, 0, 10), d: stream(3000000000, 0, 0) };
  report.total = { uncached: 3000000001, reads: 100, output: 10, agents: 4, covered: 3, calls: 3, missing: 1 };
  await page.route('**/v1/token-usage/summary?window=24h', route => route.fulfill({ json: report }));
  await page.getByRole('navigation').getByRole('link', { name: 'Usage' }).click();
  await page.getByText('4 workstreams').waitFor();
  const ids = page.locator('.usage-id strong');
  assert.deepEqual(await ids.allTextContents(), ['d', 'c', 'b', 'a']);
  assert.deepEqual(await rows.last().locator('summary .usage-number').allInnerTexts(), ['—', '—', '—']);
  assert.match(await rows.last().innerText(), /1 message without counters/);
  for (const [label, leader] of [['Cached reads', 'b'], ['Output', 'c'], ['Uncached input', 'd']]) {
    await page.locator('.usage-metrics').getByRole('button', { name: new RegExp(label) }).click();
    await ids.first().filter({ hasText: leader }).waitFor();
    assert.equal(await bars.first().locator('.mono').textContent(), leader);
    assert.equal(await bars.count(), 3); // measured zeros, but not unknowns
  }
  assert.match(await rows.first().innerText(), /3,000,000,000/);
  await page.setViewportSize({ width: 360, height: 740 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  console.log('Workstream, both gate rounds, three rankings and coverage passed.');
} finally {
  await browser.close();
}
