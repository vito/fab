import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import { expect } from '@playwright/test';
import { test } from '../fixtures.mjs';

// A builder and round 1's finders in one trace, then a later session, seeded
// by TestSeedAgentLinks in fab-dev/testdata/findings_test.go.
test.use({ demo: { settle: '2s', seed: 'links', manual: true } });

const ws = 'atlas/links';
const trace = n => `https://cloud.example/base/an%20org/traces/4bf92f3577b34da6a3ce929d0e0e470${n}`;
const handles = { builder: 'BUILDERQQCNGSTGIWZVZLPHYD6', general: 'GENERALQQCNGSTGIWZVZLPHYD6', behavior: 'BEHAVIORQCNGSTGIWZVZLPHYD6' };
const transcript = name => `${trace(1)}?agent=${handles[name]}`;

// The demo has no Cloud org of its own: give the page the fixture's.
const serve = (page, change = json => json) => page.route(`**/v1/workstreams/${encodeURIComponent(ws)}`, async route => {
  const json = await (await route.fetch()).json();
  await route.fulfill({ json: change({ ...json, cloud: { org: 'an org', url: 'https://cloud.example/base/' } }) });
});
const row = (page, handle) => page.locator(`[id="agent-${handle}"] .agent-row`);

test('agent rows, finder pills and the PR footer open the same transcripts', async ({ browser, fab, screens }) => {
  const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 } });
  await serve(page);
  await page.goto(`/ws/${ws}`);
  const link = name => row(page, handles[name]).locator('a.cloud-link');
  for (const name of Object.keys(handles)) await expect(link(name)).toHaveAttribute('href', transcript(name));
  await expect(link('builder')).toHaveAttribute('title', 'Dagger Cloud: builder’s transcript');
  await expect(link('general')).toHaveAttribute('title', 'Dagger Cloud: r1/general’s transcript');

  const round = page.locator('.round').filter({ hasText: 'Round 1' });
  await round.locator('summary').first().click();
  const pill = name => round.locator('.finders .pill').filter({ hasText: name }).locator('a');
  for (const name of ['general', 'behavior']) await expect(pill(name)).toHaveAttribute('href', transcript(name));

  // The session's own link is its trace, the latest one.
  await expect(page.locator('.page-head').getByText('Trace', { exact: true })).toHaveAttribute('href', trace(2));

  // The toggle still opens the transcript inside fab.
  const toggle = page.locator(`[data-transcript="${handles.builder}"]`);
  await toggle.click();
  await expect(toggle).toHaveAttribute('aria-expanded', 'true');
  await toggle.click();
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await page.evaluate(() => document.fonts.ready);
    await page.screenshot({ path: `${screens}/agent-links-${colorScheme}.png` });
  }

  // The footer the factory wrote from the same ledger.
  const footer = await readFile('/fixtures/links-footer.md', 'utf8');
  const line = footer.split('\n').find(l => l.startsWith('Traces: '));
  const [builder, first, second] = line.slice('Traces: '.length).split(' · ');
  assert.equal(builder, `builder [builder](${transcript('builder')})`);
  assert(first.startsWith('gate round 1 '), line);
  assert.deepEqual(first.slice('gate round 1 '.length).split(', ').sort(), ['behavior', 'general'].map(name => `[${name}](${transcript(name)})`));
  assert.equal(second, `gate round 2 [session trace](${trace(2)})`);
  assert(line.includes(`](${trace(1)})`), line);
  const hosts = [...footer.matchAll(/\]\((https?:\/\/[^/)]+)/g)].map(m => m[1]);
  assert.deepEqual([...new Set(hosts)].filter(h => h !== 'https://github.com'), ['https://cloud.example'], footer);
});

test('an agent without a handle links to its trace, one without a trace or a Cloud org to nothing', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  await serve(page, json => {
    const [a] = json.agents;
    const extra = [{ handle: 'a/b&c=d#e' }, { handle: '', name: 'unnamed' }, { handle: 'LOSTTRACE', traceId: '' }];
    return { ...json, agents: [...json.agents, ...extra.map(x => ({ ...a, spanId: '00f067aa0ba90201', ...x }))] };
  });
  await page.goto(`/ws/${ws}`);
  await expect(row(page, 'a/b&c=d#e').locator('a.cloud-link')).toHaveAttribute('href', `${trace(1)}?agent=a%2Fb%26c%3Dd%23e`);
  await expect(row(page, '').locator('a.cloud-link')).toHaveAttribute('href', trace(1));
  await expect(row(page, '').locator('a.cloud-link')).toHaveAttribute('title', 'Dagger Cloud: the trace unnamed ran in');
  await expect(row(page, 'LOSTTRACE')).toBeVisible();
  await expect(row(page, 'LOSTTRACE').locator('a.cloud-link')).toHaveCount(0);

  const plain = await browser.newPage({ baseURL: fab });
  await plain.goto(`/ws/${ws}`);
  await expect(row(plain, handles.builder)).toBeVisible();
  await expect(plain.locator('a.cloud-link')).toHaveCount(0);
});
