import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

// Keep the same mix of new material and occasional full reads of fresh
// context, but remove a recurring warm-call input cost halfway through.
function activity() {
  const since = '2026-12-17T18:00:00Z', until = '2026-12-18T18:00:00Z';
  const group = () => ({ uncached: 0, reads: 0, writes: 0, output: 0, agents: 0, covered: 0, calls: 0, missing: 0, warm: 0, warmInput: 0 });
  const total = group(), agents = [], streams = {};
  const paths = ['atlas/search', 'orbit/sync', 'atlas/exports', 'kite/logs', 'kite/onboarding', 'orbit/compiler',
    'orbit/retry', 'atlas/import', 'kite/metrics', 'atlas/filters', 'orbit/runner', 'kite/history'];
  for (let i = 0; i < 60; i++) {
    const ws = paths[Math.floor(i / 5)];
    const role = ['builder', 'finder', 'finder', 'editor', 'report'][i % 5];
    const round = ['editor', 'finder'].includes(role) ? 'r1' : '';
    const created = new Date(Date.parse(since) + i * 1300000).toISOString();
    const stream = streams[ws] ??= { total: group(), parts: {} };
    const part = stream.parts[round || role] ??= group();
    const agent = { ws, key: 'agent' + i, role, round, created, series: [], total: group() };
    agents.push(agent);
    const length = 10 + (i * 17 + i * i) % 27 + (i % 5 === 0 ? 16 : 0) + (i >= 30 ? 6 : 0);
    let context = 21000 + i * 1021 % 14000;
    for (let j = 0; j < length; j++) {
      const cold = !j || (j === 23 && i % 5 === 0);
      const fresh = 180 + (j * 907 + i * 1031) % 1120 + (j % 11 === 7 ? 4600 : 0);
      const writes = i % 13 === 3 ? (cold ? context : fresh) : 0;
      const input = cold ? context - writes : fresh - writes + (i < 30 ? 6000 : 0);
      const output = 100 + (j * 121 + i * 317) % 870;
      agent.series.push(i === 44 && j === 4 ? null : [input, cold ? 0 : context, writes, output]);
      context += fresh + output;
    }
    for (const g of [total, stream.total, part, agent.total]) {
      g.agents++; g.covered++;
      for (const call of agent.series) {
        if (!call) { g.missing++; continue; }
        const [input, reads, writes, output] = call;
        g.calls++; g.uncached += input; g.reads += reads; g.writes += writes; g.output += output;
        if (reads) { g.warm++; g.warmInput += input; }
      }
    }
  }
  return { since, until, total, agents, streams, archives: agents.length, omitted: 0, invalid: 0, live: 0, unavailable: 0 };
}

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
  const columns = page.locator('.usage-column');
  const metrics = page.locator('.usage-metrics strong');
  await parts.first().waitFor();
  assert.equal(await rows.count(), 1);
  assert.deepEqual(await metrics.allTextContents(), ['25,240', '72,000', '0', '2,768', '4,210']);
  assert.deepEqual(await parts.evaluateAll(els => els.map(el => el.firstChild.firstChild.textContent)),
    ['Build', 'Gate round 1', 'Gate round 2', 'Report']);
  for (const part of await parts.all()) {
    assert.deepEqual(await part.locator('.usage-number').allInnerTexts(), ['6,310', '18,000', '0', '692']);
  }
  assert.equal(await columns.count(), 4);
  await page.locator('.usage-column[aria-label*="Gate round 2"]').click();
  await page.getByText(/2 API calls/).waitFor();
  assert.equal(await columns.count(), 2);
  await page.mouse.move(1, 1);
  await columns.first().focus();
  await page.getByText(/#1 · No cache reads/).waitFor();
  assert.deepEqual(await metrics.allTextContents(), ['2,100', '0', '0', '80', '—']);
  await columns.last().hover();
  await page.getByText(/#2 · Warm call/).waitFor();
  assert.deepEqual(await metrics.allTextContents(), ['4,210', '18,000', '0', '612', '4,210']);

  let requests = 0;
  report = activity();
  await page.route('**/v1/token-usage/summary?**', route => {
    requests++;
    return route.fulfill({ json: report });
  });
  await page.getByRole('navigation').getByRole('link', { name: 'Usage' }).click();
  await page.getByText('60 agents', { exact: true }).waitFor();
  const warm = async () => columns.evaluateAll(els => els.map(el => el.querySelector('.usage-warm span').getBoundingClientRect().height));
  const before = await warm();
  assert.equal(before.length, 60);
  assert.ok(Math.min(...before.slice(0, 30)) > 3 * Math.max(...before.slice(30)));
  await page.getByText('100%', { exact: true }).first().click();
  await page.locator('.usage-period a.on').filter({ hasText: '100%' }).waitFor();
  assert.deepEqual(await warm(), before);
  const heights = await columns.nth(3).locator('.usage-stack:first-child').evaluate(el =>
    Array.from(el.children, part => part.getBoundingClientRect().height / el.getBoundingClientRect().height));
  const { uncached, reads, writes, output } = report.agents[3].total;
  [uncached, reads, writes, output].forEach((v, i) => assert.ok(Math.abs(heights[i] - v / (uncached + reads + writes + output)) < .001));
  await page.locator('.usage-period a').filter({ hasText: 'Workstreams' }).click();
  await page.locator('.usage-controls h2').filter({ hasText: '12 workstreams' }).waitFor();
  assert.match(await columns.first().getAttribute('aria-label'), /#1 · atlas\/search/);
  assert.equal(await columns.count(), 12);
  await columns.nth(8).click();
  await page.getByText('5 agents', { exact: true }).waitFor();
  await columns.last().click();
  await page.getByText(/API calls · Report/).waitFor();
  await columns.nth(4).focus();
  await page.getByText(/#5 · Counters unavailable/).waitFor();
  assert.deepEqual(await metrics.allTextContents(), Array(5).fill('—'));
  await page.goBack();
  await page.getByText('5 agents', { exact: true }).waitFor();
  await page.getByText('All workstreams', { exact: true }).click();
  await page.locator('.usage-controls h2').filter({ hasText: '12 workstreams' }).waitFor();
  assert.match(await columns.first().getAttribute('aria-label'), /#1 · atlas\/search/);
  assert.equal(await columns.count(), 12);
  assert.equal(await page.locator('.usage-period a.on').filter({ hasText: '100%' }).count(), 1);
  assert.equal(requests, 1);

  // Vary the rankings, including measured zero vs unknown and >int32 input.
  const stream = (uncached, reads, output, calls = 1) => {
    const total = { uncached, reads, output, writes: 0, warm: reads ? 1 : 0, warmInput: 0, calls, agents: 1, covered: calls, missing: 1 - calls };
    return { total, parts: { builder: total } };
  };
  report.streams = { a: stream(0, 0, 0, 0), b: stream(0, 100, 0), c: stream(1, 0, 10), d: stream(3000000000, 0, 0) };
  report.total = { ...report.total, uncached: 3000000001, reads: 100, writes: 0, output: 10, agents: 4, covered: 3, calls: 3, missing: 1, warm: 1, warmInput: 0 };
  report.agents = Object.entries(report.streams).map(([ws, { total }], i) => ({ ...report.agents[i], ws, total, series: [total.calls ? [total.uncached, total.reads, 0, total.output] : null] }));
  await page.getByRole('button', { name: 'Refresh', exact: true }).click();
  await page.locator('.usage-head strong').filter({ hasText: '4 workstreams' }).waitFor();
  const ids = page.locator('.usage-id strong');
  assert.deepEqual(await ids.allTextContents(), ['d', 'c', 'b', 'a']);
  assert.deepEqual(await rows.last().locator('summary .usage-number').allInnerTexts(), Array(4).fill('—'));
  assert.match(await rows.last().innerText(), /1 message without counters/);
  for (const [label, leader] of [['Cached reads', 'b'], ['Output', 'c'], ['Uncached input', 'd']]) {
    await page.locator('.usage-head').getByRole('button', { name: new RegExp(label) }).click();
    await ids.first().filter({ hasText: leader }).waitFor();
    assert.match(await columns.first().getAttribute('aria-label'), /#1 · a · Uncached input —/);
  }
  assert.match(await rows.first().innerText(), /3,000,000,000/);
  await page.setViewportSize({ width: 360, height: 740 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  console.log('Gate rerun, ordered calls, input floor, normalized stacks, drill-down, ranking and coverage passed.');
} finally {
  await browser.close();
}
