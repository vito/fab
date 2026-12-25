import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// Keep the same mix of new material and occasional full reads of fresh
// context, but remove a recurring warm-call input cost halfway through.
function activity(sparse = false) {
  const since = '2026-12-17T18:00:00Z', until = '2026-12-18T18:00:00Z';
  const group = () => ({ uncached: 0, reads: 0, writes: 0, output: 0, agents: 0, covered: 0, calls: 0, missing: 0, warm: 0, warmInput: 0 });
  const total = group(), agents = [], streams = {};
  const paths = ['atlas/search', 'orbit/sync', 'atlas/exports', 'kite/logs', 'kite/onboarding', 'orbit/compiler',
    'orbit/retry', 'atlas/import', 'kite/metrics', 'atlas/filters', 'orbit/runner', 'kite/history'];
  const routes = [
    { provider: '', model: 'gpt-5' }, { provider: 'openai-codex', model: 'gpt-5' },
    { provider: '', model: '' }, null, { provider: 'openrouter', model: 'vendor/large+beta' },
    { provider: 'anthropic', model: 'claude-sonnet-4-5' },
  ];
  if (sparse) paths.push('cedar/paging', 'kite/editor', 'atlas/icons', 'orbit/links', 'cedar/jobs', 'atlas/mobile',
    'kite/queries', 'cedar/transfers', 'atlas/archive', 'orbit/reader', 'atlas/export/shipping-labels', 'cedar/cloud');
  const size = sparse ? 10 : 5;
  for (let i = 0; i < paths.length * size; i++) {
    const id = Math.floor(i / size), ws = paths[id];
    const configured = routes[id % routes.length];
    const role = ['builder', 'finder', 'finder', 'editor', 'report'][i % 5];
    const round = ['editor', 'finder'].includes(role) ? 'r1' : '';
    const created = new Date(Date.parse(since) + i * (sparse ? 350000 : 1300000)).toISOString();
    const stream = streams[ws] ??= { total: group(), parts: {}, configured };
    const part = stream.parts[round || role] ??= group();
    const agent = { ws, key: 'agent' + i, role, round, created, configured, series: [], total: group() };
    agents.push(agent);
    const length = 10 + (i * 17 + i * i) % 27 + (i % 5 === 0 ? 16 : 0) + (i >= 30 ? 6 : 0);
    const missing = sparse && (id === 20 || i % 7 < 4);
    let context = (i === 124 ? 500000 : 21000) + i * 1021 % 14000;
    for (let j = 0; j < length; j++) {
      if (missing) { agent.series.push(null); break; }
      const cold = !j || (j === 23 && i % 5 === 0);
      const fresh = 180 + (j * 907 + i * 1031) % 1120 + (j % 11 === 7 ? 4600 : 0);
      const writeCache = sparse ? id % 6 === 5 : i % 13 === 3;
      const writes = writeCache ? (cold ? context : fresh) : 0;
      const input = cold ? context - writes : fresh - writes + (id < paths.length / 2 ? 6000 : 0);
      const output = 100 + (j * 121 + i * 317) % 870;
      agent.series.push(i === 44 && j === 4 ? null : [input, cold ? 0 : context, writes, output]);
      context += fresh + output;
    }
    for (const g of [total, stream.total, part, agent.total]) {
      g.agents++; if (!missing) g.covered++;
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

test.use({ demo: { settle: '200ms' } });

test('compactions in Usage and the transcript', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1100, height: 1000 } });
  page.setDefaultTimeout(7000);
  const report = activity();
  const [long, short] = report.agents;
  // Context climbs to 402k twice. The last summary has no reply after it yet.
  const replies = (from, n) => Array.from({ length: n }, (_, i) => [900 + i * 40, from + Math.round(i * (400_600 - from) / (n - 1)), 0, 300 + i * 20]);
  const first = replies(31_000, 14), second = replies(28_000, 9);
  long.series = [...first, [309_000, 0, 0, 2812], ...second, null, [310_500, 0, 0, 3400]];
  long.compactions = [14, 25];
  const stream = report.streams[long.ws];
  for (const g of [long.total, stream.total, stream.parts.builder]) g.compactions = 2;
  await page.route('**/v1/token-usage/summary?**', route => route.fulfill({ json: report }));

  await page.goto('/usage?window=all&ws=' + encodeURIComponent(long.ws));
  const columns = page.locator('.usage-column');
  const readout = page.locator('.usage-context');
  await readout.filter({ hasText: '· 2 compactions' }).waitFor();
  await expect(page.locator('.usage-stream')).toHaveText(/· 2 compactions/, { useInnerText: true });
  assert.match(await columns.first().getAttribute('aria-label'), /· 2 compactions/);
  await columns.nth(1).hover();
  await readout.filter({ hasText: '#2 ·' }).waitFor();
  await expect(readout).not.toHaveText(/compaction/, { useInnerText: true });
  await columns.first().click();
  await page.locator('.usage-controls h2').filter({ hasText: '26 API calls' }).waitFor();
  const marked = page.locator('.usage-column.compaction');
  await expect(marked).toHaveCount(2);
  await marked.first().hover();
  await readout.filter({ hasText: '#15 · Compacted 402k → 29k · 2.8k summary' }).waitFor();
  await expect(page.locator('.usage-metrics strong')).toHaveText(['309,000', '0', '0', '2,812', '—']);
  await page.waitForTimeout(300);
  await page.screenshot({ path: screens + '/usage-light.png' });
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForTimeout(300);
  await page.screenshot({ path: screens + '/usage-dark.png' });
  // Neither neighbour can say: one has no counters, the other isn't there.
  await marked.last().hover();
  await readout.filter({ hasText: '#26 · Compacted · 3.4k summary' }).waitFor();
  await page.goto(`/usage?window=all&ws=${encodeURIComponent(short.ws)}&agent=${short.key}`);
  await columns.first().waitFor();
  await expect(marked).toHaveCount(0);
  await expect(page.locator('.usage-chart')).not.toHaveText(/ompact/, { useInnerText: true });

  // The transcript keeps both sides of a compaction, and folds its summary.
  const res = await page.request.post('/v1/workstreams', { data: { path: 'atlas/compact', title: 'Compact', repo: 'sample/atlas' } });
  assert.ok(res.ok(), await res.text());
  const text = (role, text, output = 0) => ({ role, text, blocks: [{ kind: 'TEXT', text }], tokenUsage: { inputTokens: 0, outputTokens: output, cachedTokenReads: 0, totalTokens: output } });
  await page.route('**/v1/agents/*', async route => {
    const detail = await (await route.fetch()).json();
    await route.fulfill({ json: { ...detail, messages: [text('USER', 'Export orders as CSV.'), text('ASSISTANT', 'Reading the exporter.', 40),
      text('SUMMARY', 'Goal: export orders as CSV.\nDone: the writer. Next: quote commas.', 2812), text('ASSISTANT', 'Quoting commas next.', 30)] } });
  });
  await page.goto('/ws/atlas/compact');
  await page.locator('[data-transcript]').first().click();
  const summary = page.locator('.messages > :nth-child(3)');
  await summary.getByText('Compacted · 2.8k token summary').waitFor();
  await expect(page.locator('.messages .msg')).toHaveCount(3);
  assert.equal(await page.getByText('Next: quote commas').isVisible(), false);
  await summary.locator('summary').click();
  await page.getByText('Next: quote commas').waitFor();
  await page.locator('.messages').scrollIntoViewIfNeeded();
  await page.screenshot({ path: screens + '/transcript-dark.png' });
  await page.emulateMedia({ colorScheme: 'light' });
  await page.waitForTimeout(300);
  await page.screenshot({ path: screens + '/transcript-light.png' });
});

test('token rankings and individual gate rounds', async ({ browser, fab }) => {
  // Exercise both inputs on the same chart, independent of viewport size.
  const page = await browser.newPage({ baseURL: fab, hasTouch: true });
  page.setDefaultTimeout(7000);
  const post = async (path, data) => {
    const res = await page.request.post('/v1/' + path, { data });
    assert.ok(res.ok(), await res.text());
  };
  const ws = 'atlas/export';
  await post('workstreams', { path: ws, title: 'Order export', repo: 'sample/atlas', models: { gate: { provider: 'openrouter', model: 'vendor/model' } } });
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
  await expect(rows).toHaveCount(1);
  await expect(metrics).toHaveText(['25,240', '72,000', '0', '2,768', '4,210']);
  assert.deepEqual(await parts.evaluateAll(els => els.map(el => el.firstChild.firstChild.textContent)),
    ['Build', 'Gate round 1', 'Gate round 2', 'Report']);
  for (const part of await parts.all()) {
    await expect(part.locator('.usage-number')).toHaveText(['6,310', '18,000', '0', '692'], { useInnerText: true });
  }
  await expect(columns).toHaveCount(4);
  const gate = page.locator('.usage-column[aria-label*="Gate round 2"]');
  const inspector = page.locator('.usage-context');
  // Build and Report ran on the engine's default, the gate on its own.
  await expect(rows.first()).toHaveText(/Configured: Different models by stage/, { useInnerText: true });
  await gate.hover();
  await inspector.filter({ hasText: 'Gate round 2' }).waitFor();
  await expect(page.locator('.usage-actions')).toHaveText(/Click for calls/, { useInnerText: true });
  await expect(inspector).toHaveText(/Configured: openrouter \/ vendor\/model/, { useInnerText: true });
  await expect(gate).toHaveAttribute('aria-pressed', 'false');
  await gate.click();
  await page.getByText(/2 API calls/).waitFor();
  await expect(columns).toHaveCount(2);
  await expect(page.locator('.usage-order')).toHaveText(/Click or tap to pin/, { useInnerText: true });
  const callsURL = page.url();
  await columns.first().click();
  await page.mouse.move(1, 1);
  await page.getByText(/#1 · No cache reads/).waitFor();
  assert.equal(page.url(), callsURL);
  await expect(columns.first()).toHaveAttribute('aria-pressed', 'true');
  await expect(metrics).toHaveText(['2,100', '0', '0', '80', '—']);
  await columns.last().hover();
  await page.getByText(/#2 · Warm call/).waitFor();
  await expect(metrics).toHaveText(['4,210', '18,000', '0', '612', '4,210']);

  let requests = 0;
  report = activity();
  await page.route('**/v1/token-usage/summary?**', route => {
    requests++;
    return route.fulfill({ json: report });
  });
  await page.getByRole('navigation').getByRole('link', { name: 'Usage' }).click();
  await page.locator('.usage-controls h2').filter({ hasText: '12 workstreams' }).waitFor();
  await expect(inspector).toHaveText(/Mixed settings/, { useInnerText: true });
  await expect(page.locator('.usage-period a.on')).toHaveText(['24h', 'Workstreams', 'Tokens'], { useInnerText: true });
  await page.getByRole('link', { name: 'Agents', exact: true }).click();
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
  await expect(columns).toHaveCount(12);
  await expect(page.locator('.usage-order')).toHaveText(/Click to view agents · Tap to pin/, { useInnerText: true });

  // WebKit can label a tap's compatibility click as mouse. Only the
  // subsequent real mouse click on that same column should drill down.
  const streamsURL = page.url();
  await columns.nth(8).evaluate(el => el.addEventListener('click', event => {
    Object.defineProperty(event, 'pointerType', { value: 'mouse' });
    el.dataset.clicked = 'yes';
  }, { capture: true, once: true }));
  await columns.nth(8).tap();
  await page.locator('.usage-column[data-clicked=yes][aria-pressed=true]').waitFor();
  await page.getByRole('link', { name: 'View agents' }).waitFor();
  assert.equal(page.url(), streamsURL);
  await columns.nth(8).click();
  await page.getByText('5 agents', { exact: true }).waitFor();
  assert.equal(new URL(page.url()).searchParams.get('ws'), 'kite/metrics');
  await columns.first().tap();
  await page.getByRole('link', { name: 'View calls' }).waitFor();
  await columns.first().and(page.locator(':focus')).waitFor();
  await columns.last().hover();
  await inspector.filter({ hasText: '#5 · Report' }).waitFor();
  await columns.last().click();
  await page.getByText(/API calls · Report/).waitFor();
  await columns.nth(4).focus();
  await page.getByText(/#5 · Counters unavailable/).waitFor();
  await expect(metrics).toHaveText(Array(5).fill('—'));
  await page.goBack();
  await page.getByText('5 agents', { exact: true }).waitFor();
  await inspector.filter({ hasText: '#5 · Report' }).waitFor();
  await expect(columns.last()).toHaveAttribute('aria-pressed', 'true');
  await page.getByText('All workstreams', { exact: true }).click();
  await page.locator('.usage-controls h2').filter({ hasText: '12 workstreams' }).waitFor();
  assert.match(await columns.first().getAttribute('aria-label'), /#1 · atlas\/search/);
  await expect(columns).toHaveCount(12);
  await expect(page.locator('.usage-period a.on').filter({ hasText: '100%' })).toHaveCount(1);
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
  await expect(ids).toHaveText(['d', 'c', 'b', 'a']);
  await expect(rows.last().locator('summary .usage-number')).toHaveText(Array(4).fill('—'), { useInnerText: true });
  await expect(rows.last()).toHaveText(/1 message without counters/, { useInnerText: true });
  for (const [label, leader] of [['Cached reads', 'b'], ['Output', 'c'], ['Uncached input', 'd']]) {
    await page.locator('.usage-head').getByRole('button', { name: new RegExp(label) }).click();
    await ids.first().filter({ hasText: leader }).waitFor();
    assert.match(await columns.first().getAttribute('aria-label'), /#1 · a · Uncached input —/);
  }
  await expect(rows.first()).toHaveText(/3,000,000,000/, { useInnerText: true });
  await page.setViewportSize({ width: 360, height: 740 });
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  // Many more agents than counters. A filter includes missing agents and
  // distinguishes the same model ID with and without an explicit provider.
  report = activity(true);
  await page.goto('/usage');
  await columns.last().waitFor();
  await expect(columns).toHaveCount(24);
  // The large context in cedar/paging should stand out on landing, but
  // both measured stacks should fill the plot when comparing proportions.
  const stackHeight = i => columns.nth(i).locator('.usage-stack:first-child').evaluate(el =>
    Array.from(el.children).reduce((sum, part) => sum + part.getBoundingClientRect().height, 0));
  assert.ok(await stackHeight(12) > 2 * await stackHeight(0));
  // Narrow window, real mouse. Back should restore the clicked workstream
  // and the chart's horizontal scroll, not preview beneath a parked mouse.
  await columns.nth(6).hover();
  await inspector.filter({ hasText: '#7 · orbit/retry' }).waitFor();
  const left = await page.locator('.usage-scroll').evaluate(el => el.scrollLeft);
  assert.ok(left < 0);
  await columns.nth(6).click();
  await page.getByText('10 agents', { exact: true }).waitFor();
  await page.goBack();
  await page.waitForFunction(x => document.querySelector('.usage-scroll').scrollLeft === x, left);
  await inspector.filter({ hasText: '#7 · orbit/retry' }).waitFor();
  await expect(columns.nth(6)).toHaveAttribute('aria-pressed', 'true');
  await page.getByRole('link', { name: '100%', exact: true }).click();
  await page.locator('.usage-period a.on').filter({ hasText: '100%' }).waitFor();
  assert.ok(Math.abs(await stackHeight(12) - await stackHeight(0)) < 1);
  const filter = page.locator('.usage-filter select');
  const coverage = page.locator('.usage-sources summary');
  for (const [index, label] of [[0, 'gpt-5 (auto provider)'], [1, 'openai-codex / gpt-5'],
    [2, 'Engine default (unknown)'], [3, 'Unknown']]) {
    assert.ok((await columns.nth(index).getAttribute('aria-label')).includes('Configured: ' + label));
  }
  for (const route of ['/gpt-5', 'openai-codex/gpt-5', '/', 'unknown', 'openrouter/vendor/large+beta']) {
    const matches = Object.entries(report.streams).filter(([, { configured: c }]) =>
      (c ? c.provider + '/' + c.model : 'unknown') === route);
    const sum = key => matches.reduce((v, [, s]) => v + s.total[key], 0);
    await filter.selectOption(route);
    await page.waitForURL(url => url.searchParams.get('route') === route);
    await ids.filter({ hasText: matches[0][0] }).waitFor();
    await page.locator('.usage-controls h2').filter({ hasText: /^4 workstreams$/ }).waitFor();
    assert.deepEqual((await ids.allTextContents()).sort(), matches.map(([ws]) => ws).sort());
    await expect(columns).toHaveCount(4);
    for (const [i, [ws]] of matches.entries()) assert.ok((await columns.nth(i).getAttribute('aria-label')).startsWith(`#${i+1} · ${ws} ·`));
    assert.ok((await coverage.innerText()).includes(`${sum('covered')}/40 agents with counters · ${sum('calls')} measured calls · ${sum('missing')} messages without counters`));
    assert.deepEqual(await metrics.allTextContents(), [...['uncached', 'reads', 'writes', 'output'].map(sum),
      Math.round(sum('warmInput') / sum('warm'))].map(n => n.toLocaleString('en-US')));
  }
  await columns.last().focus();
  await page.keyboard.press('ArrowLeft');
  await inspector.filter({ hasText: '#3 · cedar/jobs' }).waitFor();
  await page.keyboard.press('Enter');
  await page.keyboard.press('Shift+Tab');
  await page.getByRole('link', { name: 'View agents' }).and(page.locator(':focus')).waitFor();
  await page.keyboard.press('Enter');
  await page.getByText('10 agents', { exact: true }).waitFor();
  await page.goBack();
  await inspector.filter({ hasText: '#3 · cedar/jobs' }).waitFor();
  await expect(filter).toHaveValue('openrouter/vendor/large+beta');
  await page.goBack();
  await inspector.filter({ hasText: 'Configured: Unknown' }).waitFor();
  await expect(filter).toHaveValue('unknown');

  // A fresh link can have a route no longer in the window. Clearing it
  // must work on the first selection, before any other option changes.
  await page.goto('/usage?window=24h&by=streams&scale=share&route=unavailable');
  await page.locator('.usage-empty').waitFor();
  await expect(columns).toHaveCount(0);
  await filter.selectOption({ label: 'All models' });
  await columns.last().waitFor();
  await expect(columns).toHaveCount(24);
  assert.equal(new URL(page.url()).searchParams.has('route'), false);

  // Scroll the chart under a stationary mouse, then reverse direction.
  await page.setViewportSize({ width: 740, height: 950 });
  await page.goto('/usage?by=agents&scale=share');
  const wrapping = columns.nth(221);
  await wrapping.hover();
  await inspector.filter({ hasText: '#222 · atlas/export/shipping-labels' }).waitFor();
  const width = (await wrapping.boundingBox()).width;
  const wheel = async (delta, number) => {
    await page.mouse.wheel(delta * width, 0);
    await columns.nth(number - 1).and(page.locator(':hover')).waitFor();
    await inspector.filter({ hasText: `#${number} ·` }).waitFor();
  };
  await wheel(-8, 214);
  await wheel(8, 222);

  // A long agent description expands on pin. Don't shift the plot out
  // from under a mouse press before the user releases the button.
  assert.ok(await inspector.evaluate(el => el.scrollHeight > el.clientHeight));
  await wrapping.click({ position: { x: width / 2, y: 12 }, delay: 100 });
  await page.getByText(/API calls · Gate/).waitFor();
  assert.equal(new URL(page.url()).searchParams.get('agent'), 'agent221');
  await page.goBack();
  await inspector.filter({ hasText: '#222 · atlas/export/shipping-labels' }).waitFor();
  await page.locator('.usage-context.pinned').waitFor();
  await wrapping.hover();
  await columns.nth(220).focus();
  await inspector.filter({ hasText: '#221 ·' }).waitFor();
  await wheel(-8, 214);

  // Old links omitted Agents and Tokens. A tap only pins, even on a
  // missing column. Step through neighbours without losing the cursor.
  const phone = await browser.newPage({ viewport: { width: 360, height: 740 }, hasTouch: true, isMobile: true });
  await phone.route('**/v1/token-usage/summary?**', route => route.fulfill({ json: report }));
  await phone.goto(`${fab}/usage?window=24h`);
  const bars = phone.locator('.usage-column');
  await bars.first().waitFor();
  await expect(bars).toHaveCount(240);
  await expect(phone.locator('.usage-period a.on')).toHaveText(['24h', 'Agents', 'Tokens'], { useInnerText: true });
  assert.ok((await bars.last().boundingBox()).width >= 24);
  const cursor = phone.locator('.usage-context');
  await bars.nth(122).tap();
  await cursor.filter({ hasText: '#123 · cedar/paging' }).waitFor();
  await expect(phone.locator('.usage-metrics strong')).toHaveText(Array(5).fill('—'));
  await phone.getByRole('button', { name: 'Next column' }).tap();
  await cursor.filter({ hasText: '#124 · cedar/paging' }).waitFor();
  await expect(cursor).toHaveText(/gpt-5 \(auto provider\)/, { useInnerText: true });
  await expect(cursor).toHaveText(/1\/1 agent with counters/, { useInnerText: true });
  const offset = () => phone.locator('.usage-scroll').evaluate(el => el.scrollLeft);
  const scroll = await offset();
  assert.ok(scroll < 0);
  await phone.getByRole('link', { name: 'View calls' }).tap();
  await phone.getByText(/API calls · Gate/).waitFor();
  await bars.last().tap();
  await cursor.filter({ hasText: 'Warm call' }).waitFor();
  await expect(cursor).toHaveText(/gpt-5 \(auto provider\)/, { useInnerText: true });
  await phone.goBack();
  await cursor.filter({ hasText: '#124 · cedar/paging' }).waitFor();
  await phone.waitForFunction(x => document.querySelector('.usage-scroll').scrollLeft === x, scroll);
  assert.ok(await phone.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await phone.close();
  console.log('Gate rerun, ordered calls, normalized stacks, drill-down, sparse coverage, model filters and touch passed.');
});
