// The Usage page in Dang (web/dang/usage) beside Elm's: the same snapshots, read,
// drawn and linked the same. usage.spec.mjs has both used by a reader; what only this
// one does is here.
import assert from 'node:assert/strict';
import { answered, expect, test } from '../dang.mjs';
import { painted, quiet } from '../fixtures.mjs';
import { activity } from '../usage.mjs';

const elm = query => '/usage' + (query && '?' + query);
const dang = query => '/static/dang/findings/?page=usage' + (query && '&' + query);
const summary = '**/v1/token-usage/summary?**';
const columns = page => page.locator('.usage-column');
const readout = page => page.locator('.usage-context');
const banner = page => page.locator('.usage .banner-error');

const group = (over = {}) => ({ uncached: 0, reads: 0, writes: 0, output: 0, agents: 0, covered: 0, calls: 0, missing: 0, warm: 0, warmInput: 0, ...over });

// A snapshot of one agent for each stream, each of the calls given: null is one
// without counters.
function snapshot(streams, configured = () => null) {
  const add = (a, b) => Object.fromEntries(Object.keys(a).map(key => [key, a[key] + b[key]]));
  const report = { since: '2026-12-17T18:00:00Z', until: '2026-12-18T18:00:00Z', total: group(), agents: [], streams: {}, archives: 0, omitted: 0, invalid: 0, live: 0, unavailable: 0 };
  for (const [i, [ws, series]] of Object.entries(streams).entries()) {
    const total = series.reduce((sum, call) => add(sum, call === null ? group({ missing: 1 }) : group({
      uncached: call[0], reads: call[1], writes: call[2], output: call[3], calls: 1,
      warm: call[1] ? 1 : 0, warmInput: call[1] ? call[0] : 0,
    })), group({ agents: 1, covered: series.some(Boolean) ? 1 : 0 }));
    report.agents.push({ ws, key: 'agent' + i, role: 'builder', round: '', created: `2026-12-17T19:${10 + i}:00Z`, configured: configured(i), series, total });
    report.streams[ws] = { total, parts: { builder: total }, configured: configured(i) };
    report.total = add(report.total, total);
    report.archives++;
  }
  return report;
}

const limit = Number.MAX_SAFE_INTEGER;
const long = 'atlas/' + 'a-very-long-name-for-what-this-is/'.repeat(4) + 'end';
const snapshots = {
  typical: [activity(), ['', 'window=7d&by=streams&scale=share', 'by=agents', 'window=30d&by=agents&scale=share', 'window=all&by=streams&route=openai-codex%2Fgpt-5',
    'ws=kite/logs', 'ws=kite/logs&scale=share&window=24h', 'ws=kite/logs&agent=agent16', 'ws=atlas/import&agent=agent36&scale=share', 'window=nonsense&scale=nonsense&by=nonsense']],
  sparse: [activity(true), ['', 'by=agents&scale=share', 'ws=atlas/archive', 'route=%2F', 'route=openrouter%2Fvendor%2Flarge%2Bbeta&by=agents', 'route=unknown&scale=share']],
  'nothing to show': [snapshot({}), ['', 'by=agents', 'ws=atlas/search', 'route=gone&scale=share']],
  'what isn’t there': [activity(), ['ws=no/such', 'ws=kite/logs&agent=nobody', 'ws=kite/logs&agent=agent0', 'route=gone', 'ws=kite/logs&route=gone']],
  // The same amounts throughout, so that only the names order them.
  'tied values': [snapshot({ 'b/two': [[5, 5, 5, 5]], 'a/one': [[5, 5, 5, 5]], 'c/three': [[5, 5, 5, 5]], 'B/two': [[5, 5, 5, 5]] }), ['', 'by=agents', 'scale=share&by=streams']],
  'long labels, and ones that look like something else': [
    snapshot({ [long]: [[1200, 3400, 0, 56]], '<b>bold</b>&amp;': [[1, 2, 3, 4]], 'ünï/çødé': [[10, 0, 0, 1]], 'a b/c?d&e=f#g+h%20i': [[7, 7, 7, 7]] },
      i => ({ provider: i ? 'p&=' + i : '', model: 'model/'.repeat(12) + i })),
    ['', 'by=agents', 'ws=' + encodeURIComponent(long), 'ws=' + encodeURIComponent('a b/c?d&e=f#g+h%20i'), 'by=streams&route=' + encodeURIComponent('p&=3/' + 'model/'.repeat(12) + '3')]],
  // Zero was measured, a dash wasn't, and the two never look alike.
  'zero and missing': [snapshot({ 'a/zero': [[0, 0, 0, 0]], 'b/missing': [null, null], 'c/some': [null, [0, 10, 0, 0], [3, 0, 0, 0]], 'd/none': [] }),
    ['', 'by=agents', 'by=agents&scale=share', 'ws=a/zero&agent=agent0', 'ws=b/missing&agent=agent1', 'ws=c/some&agent=agent2', 'ws=d/none&agent=agent3']],
  'the largest numbers there are': [snapshot({ 'a/most': [[limit - 3, 1, 1, 1]], 'b/none': [[0, 0, 0, 0]] }), ['', 'scale=share&by=streams', 'by=agents', 'ws=a/most&agent=agent0']],
  // Halves, and where one suffix goes over to the next.
  rounding: [snapshot({ 'a/half': [[1, 1, 0, 0], [2, 1, 0, 0]], 'b/k': [[999, 1, 0, 0]], 'c/k': [[999999, 1, 5, 0]], 'd/m': [[999999995, 1, 0, 1]], 'e/b': [[1234567890123, 45, 0, 0]] }),
    ['', 'by=agents&scale=share', 'ws=a/half', 'ws=b/k', 'ws=c/k', 'ws=d/m']],
};

// All there is to read and follow of the page, and where the chart is.
const seen = page => page.locator('.usage').evaluate(el => {
  const all = (selector, f) => Array.from(el.querySelectorAll(selector), f);
  const at = e => { const { x, y, width, height } = e.getBoundingClientRect(); return [x, y, width, height].map(n => Math.round(n * 10) / 10); };
  const moved = ['Try the Dang version', 'Back to the current version'];
  const text = e => { const copy = e.cloneNode(true); copy.querySelectorAll('a').forEach(a => { if (moved.includes(a.textContent)) a.remove(); }); return copy.textContent.replace(/\s+/g, ' ').trim(); };
  // Decoded: a space can be + or %20, and a path's & and = needn't be escaped.
  const where = a => {
    const href = a.getAttribute('href');
    if (href.startsWith('/ws/')) return decodeURIComponent(a.pathname);
    return [href.startsWith('/usage?') || href.startsWith('?page=usage&'), ...new URL(href, location).searchParams].map(String).filter(s => s !== 'page,usage');
  };
  return {
    text: text(el),
    labels: all('[aria-label]', e => [e.localName, e.ariaLabel, e.disabled ?? null, e.getAttribute('aria-pressed'), e.tabIndex]),
    buttons: all('button:not([aria-label])', e => [e.textContent.trim(), e.disabled, e.getAttribute('aria-pressed'), e.title, e.className.trim()]),
    links: all('a', e => [e.textContent.trim(), where(e), e.className]).filter(([words]) => !moved.includes(words)),
    options: all('option', e => [e.textContent, e.value, e.selected]),
    folds: all('details', e => [e.className, e.open]),
    drawn: all('.usage-stack span', e => [e.className, parseFloat(e.style.height).toFixed(3), e.style.background]),
    places: all('.usage-chart, .usage-readout, .usage-context, .usage-metrics, .usage-plot, .usage-column, .usage-axis span, .usage-list', e => [e.className.trim(), ...at(e)]),
  };
});

const settled = page => page.locator('.usage-chart, .usage > .usage-body > .usage-empty').first().waitFor();

for (const [name, [report, queries]] of Object.entries(snapshots)) test(`the same as Elm’s: ${name}`, async ({ open }) => {
  const [was, page] = [await open(), await open()];
  for (const p of [was, page]) {
    await quiet(p);
    await p.route(summary, route => route.fulfill({ json: report }));
  }
  for (const query of queries) {
    await Promise.all([was.goto(elm(query)), page.goto(dang(query))]);
    await Promise.all([settled(was), settled(page)]);
    const same = async said => assert.deepEqual(await seen(page), await seen(was), `${name} ?${query} ${said}`);
    await same('as it comes');
    const n = await columns(page).count();
    if (!n) continue;
    // The readout grows with what it says: the columns stay where they are, or go
    // where Elm's do.
    for (const i of new Set([0, Math.floor(n / 2), n - 1])) {
      for (const p of [was, page]) await columns(p).nth(i).hover();
      await expect(readout(page)).toContainText(`#${i + 1} ·`);
      await expect(readout(was)).toContainText(`#${i + 1} ·`);
      await same(`over column ${i + 1}`);
      for (const p of [was, page]) {
        await p.mouse.move(1, 1);
        await columns(p).nth(i).focus();
        await expect(columns(p).nth(i)).toHaveAttribute('aria-pressed', 'true');
      }
      await same(`with column ${i + 1} pinned`);
    }
    for (const label of ['Cached reads', 'Cache writes', 'Output', 'Uncached input']) {
      const by = page => page.locator('.usage-head').getByRole('button', { name: label });
      if (!await by(page).count()) break;
      for (const p of [was, page]) {
        await by(p).click();
        await expect(by(p)).toHaveAttribute('aria-pressed', 'true');
      }
      await same(`ranked by ${label}`);
    }
  }
});

test('the same at any width, and while it changes', async ({ open }) => {
  const [was, page] = [await open(), await open()];
  for (const p of [was, page]) {
    await quiet(p);
    await p.route(summary, route => route.fulfill({ json: activity(true) }));
  }
  await Promise.all([was.goto(elm('by=agents')), page.goto(dang('by=agents'))]);
  for (const p of [was, page]) await columns(p).nth(200).click({ trial: true });
  for (const p of [was, page]) await columns(p).nth(200).focus();
  for (const width of [1320, 740, 360, 320, 900]) {
    for (const p of [was, page]) {
      await p.setViewportSize({ width, height: 800 });
      await painted(p);
      assert.ok(await p.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `fits ${width}`);
    }
    const [a, b] = [await seen(was), await seen(page)];
    // Down the page, what is above the chart may wrap elsewhere: the two links to
    // the other version aren't as long.
    const across = seen => seen.places.map(([name, x, , width, height]) => [name, x, width, height]);
    assert.deepEqual(across(b), across(a), `at ${width}`);
    await expect(readout(page)).toContainText('#201 ·');
  }
});

test('counts that JS can’t hold are an error, never a rounded number', async ({ open }) => {
  const page = await open();
  await quiet(page);
  let body;
  await page.route(summary, route => route.fulfill({ contentType: 'application/json', body }));
  const shown = async (json, query = '') => {
    body = json;
    await page.goto(dang(query));
    await expect(banner(page).or(page.locator('.usage-chart'))).toBeVisible();
    return await banner(page).count() ? banner(page).innerText() : null;
  };
  const text = report => JSON.stringify(report);
  const error = /^Token counts are out of range: \d+ can’t be shown exactly$/;
  // One count of fab's own. JSON has it whole: JS's reader is what rounds it.
  const one = snapshot({ 'a/most': [[7, 0, 0, 0]] });
  assert.equal(await shown(text(one).replaceAll('"uncached":7', `"uncached":${limit}`).replaceAll('[7,', `[${limit},`)), null);
  await expect(page.locator('.usage-metrics strong').first()).toHaveText('9,007,199,254,740,991');
  for (const past of ['9007199254740992', '9007199254740993', '123456789012345678901']) {
    assert.match(await shown(text(one).replaceAll('"uncached":7', `"uncached":${past}`)), error);
    // In one call alone.
    assert.match(await shown(text(one).replaceAll('[7,', `[${past},`)), error);
  }
  assert.match(await shown(text(one).replaceAll('"uncached":7', '"uncached":7.5')), /out of range: 7.5/);
  // Each can be held, and what the page adds up can't. A workstream by itself can.
  const both = text({ ...snapshot({ 'a/most': [[limit, 0, 0, 0]], 'b/more': [[2, 0, 0, 0]] }), total: group({ agents: 2 }) });
  assert.match(await shown(both), error);
  await expect(page.locator('.usage-chart')).toHaveCount(0);
  assert.equal(await shown(both, 'ws=b/more'), null);
  assert.match(await shown(both, 'by=agents'), error);
  // A column's own sum.
  assert.match(await shown(text(snapshot({ 'a/most': [[limit, 1, 0, 0]] })), 'ws=a/most&agent=agent0'), error);
});

test('no answer, a refusal or half an answer is said, and Refresh recovers', async ({ open }) => {
  const page = await open();
  await quiet(page);
  let answer;
  await page.route(summary, route => answer(route));
  const refresh = page.getByRole('button', { name: 'Refresh' });
  const good = route => route.fulfill({ json: activity() });
  const failures = [
    [route => route.fulfill({ status: 500, json: { error: 'database is locked' } }), 'database is locked'],
    [route => route.fulfill({ status: 502, contentType: 'text/html', body: '<h1>Bad Gateway</h1>' }), '502 Bad Gateway'],
    [route => route.abort(), 'fab is unreachable'],
    [route => route.fulfill({ contentType: 'application/json', body: '{"since": "2026' }), /./],
    [route => route.fulfill({ json: { ...activity(), agents: undefined } }), /./],
    [route => route.fulfill({ json: { ...activity(), agents: [{ ...activity().agents[0], series: [[1, 2]] }] } }), 'fab’s answer has a call without all of its counters'],
  ];
  answer = failures[0][0];
  await page.goto(dang('by=agents'));
  for (const [fail, why] of failures) {
    answer = fail;
    if (await columns(page).count()) await refresh.click();
    else if (fail !== failures[0][0]) await refresh.click();
    await expect(banner(page)).toHaveText(why);
    await expect(columns(page)).toHaveCount(0);
    answer = good;
    await refresh.click();
    await expect(columns(page)).toHaveCount(60);
    await expect(banner(page)).toHaveCount(0);
  }
});

test('however fast the choices change, the page ends with the last one’s answer', async ({ open }) => {
  const page = await open();
  await quiet(page);
  const asked = [];
  await page.route(summary, route => { asked.push(route); });
  const of = route => new URL(route.request().url()).searchParams.get('window');
  const answer = async (route, n) => answered(page, route, { json: snapshot(Object.fromEntries(Array.from({ length: n }, (_, i) => [`w/${n}-${i}`, [[1, 1, 0, 1]]]))) });
  await page.goto(dang('by=agents'));
  const choose = name => page.locator('.usage-period').first().getByRole('link', { name, exact: true }).click();
  await expect.poll(() => asked.length).toBe(1);
  for (const name of ['7d', '30d', 'All time', '7d', '24h', '30d']) await choose(name);
  // One read at a time: then only what is wanted by now.
  await painted(page);
  assert.deepEqual(asked.map(of), ['24h']);
  await answer(asked[0], 1);
  await expect.poll(() => asked.length).toBe(2);
  assert.equal(of(asked[1]), '30d');
  await expect(columns(page)).toHaveCount(0);
  await choose('24h');
  await choose('30d');
  await answer(asked[1], 3);
  await expect(columns(page)).toHaveCount(3);
  await expect(page.locator('.usage-period').first().locator('.on')).toHaveText('30d');
  // What it was before this one isn't kept: Back reads again, as Elm's does.
  await page.goBack();
  await expect.poll(() => asked.length).toBe(3);
  assert.equal(of(asked[2]), '24h');
  await answer(asked[2], 2);
  await expect(columns(page)).toHaveCount(2);
  assert.equal(asked.length, 3);
});

test('open folds and the reader’s place stay through a preview, a pin and a ranking', async ({ open }) => {
  const page = await open({ viewport: { width: 900, height: 700 } });
  await quiet(page);
  await page.route(summary, route => route.fulfill({ json: activity(true) }));
  await page.goto(dang('by=agents'));
  const stream = page.locator('.usage-stream').nth(2);
  await stream.locator('summary').click();
  await page.locator('.usage-sources summary').click();
  const id = await stream.locator('.usage-id strong').innerText();
  const open_ = () => page.locator('details[open]').evaluateAll(all => all.map(el => el.dataset.fold).toSorted());
  const folds = [`stream ${id}`, 'sources'].toSorted();
  assert.deepEqual(await open_(), folds);
  const scroller = page.locator('.usage-scroll');
  await scroller.evaluate(el => { el.scrollLeft = -1500; });
  await columns(page).nth(120).scrollIntoViewIfNeeded();
  const place = () => page.evaluate(() => [scrollX, scrollY, document.querySelector('.usage-scroll').scrollLeft]);
  await columns(page).nth(120).hover();
  await expect(readout(page)).toContainText('#121 ·');
  const at = await place();
  for (const i of [119, 122, 118]) {
    await columns(page).nth(i).hover();
    await expect(readout(page)).toContainText(`#${i + 1} ·`);
  }
  assert.deepEqual(await place(), at);
  await page.mouse.move(1, 1);
  await expect(readout(page)).toContainText('Total');
  await page.locator('.usage-head').getByRole('button', { name: 'Output' }).click();
  await expect(page.locator('.usage-list')).toContainText('Ranked by output');
  assert.deepEqual(await open_(), folds);
  assert.equal(await scroller.evaluate(el => el.scrollLeft), at[2]);
});

test('from the keyboard: along the chart, out of it, and to what a column is of', async ({ open }) => {
  const page = await open();
  await quiet(page);
  await page.route(summary, route => route.fulfill({ json: activity() }));
  await page.goto(dang(''));
  await page.getByRole('link', { name: '100%', exact: true }).focus();
  const press = async (...keys) => { for (const key of keys) await page.keyboard.press(key); };
  await press('Tab', 'Tab');
  await expect(page.getByRole('button', { name: 'Next column' })).toBeFocused();
  // One stop for all of the columns: the last, until one is pinned.
  await press('Tab');
  await expect(columns(page).nth(11)).toBeFocused();
  await press('ArrowRight');
  await expect(readout(page)).toContainText('#12 ·');
  await press('ArrowLeft', 'ArrowLeft');
  await expect(columns(page).nth(9)).toBeFocused();
  await expect(readout(page)).toContainText('#10 ·');
  await expect(page.locator('.usage-column[tabindex="0"]')).toHaveCount(1);
  for (let i = 0; i < 12; i++) await press('ArrowLeft');
  await expect(columns(page).first()).toBeFocused();
  await press('Escape');
  await expect(readout(page)).toContainText('Total');
  await expect(columns(page).first()).toBeFocused();
  // Enter pins again, and the way on is a link.
  await press('Enter');
  await expect(readout(page)).toContainText('#1 ·');
  await page.getByRole('link', { name: 'View agents' }).focus();
  await press('Enter');
  await expect(page.getByText('5 agents', { exact: true })).toBeVisible();
  assert.equal(new URL(page.url()).searchParams.get('ws'), 'atlas/search');
});

test('each version leads to the other over the same choice, and Back returns', async ({ open }) => {
  const page = await open();
  await quiet(page);
  await page.route(summary, route => route.fulfill({ json: activity() }));
  for (const query of ['window=24h&by=streams&scale=tokens', 'window=7d&ws=kite%2Flogs&agent=agent16&by=streams&scale=share&route=unknown', 'window=all&by=agents&scale=tokens&route=openai-codex%2Fgpt-5']) {
    await page.goto(elm(query));
    await page.getByRole('link', { name: 'Try the Dang version' }).click();
    await page.waitForURL(url => url.pathname === '/static/dang/findings/' && url.searchParams.get('page') === 'usage');
    await settled(page);
    const { page: _, ...choice } = Object.fromEntries(new URL(page.url()).searchParams);
    assert.deepEqual(choice, Object.fromEntries(new URLSearchParams(query)));
    const there = await seen(page);
    await page.getByRole('link', { name: 'Back to the current version' }).click();
    await page.waitForURL(url => url.pathname === '/usage');
    await settled(page);
    assert.deepEqual(Object.fromEntries(new URL(page.url()).searchParams), choice);
    assert.deepEqual(await seen(page), there);
    await page.goBack();
    await page.getByRole('link', { name: 'Back to the current version' }).waitFor();
  }
});

test('light, dark and narrow', async ({ open, screens }) => {
  const page = await open();
  await quiet(page);
  await page.route(summary, route => route.fulfill({ json: activity(true) }));
  await page.goto(dang(''));
  await columns(page).nth(12).hover();
  await expect(readout(page)).toContainText('#13 ·');
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForTimeout(300);
    await page.screenshot({ path: `${screens}/usage-${colorScheme}.png` });
  }
  await page.setViewportSize({ width: 360, height: 740 });
  await page.waitForTimeout(300);
  assert.ok(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
  await page.screenshot({ path: `${screens}/usage-narrow.png` });
});
