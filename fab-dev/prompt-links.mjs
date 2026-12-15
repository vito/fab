import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070' });
  page.setDefaultTimeout(6000);
  const ws = 'fab/demo/prompts';
  const card = n => page.locator(`[data-prompt^="demo0${n}"]`);
  const request = n => card(n).locator('.requester a');
  const trace = n => `https://cloud.example/base/an%20org/traces/4bf92f3577b34da6a3ce929d0e0e470${n}`;
  const call = n => `${trace(n)}?viewMode=conversation#00f067aa0ba9020${n}`;

  // The unconfigured demo still has queue IDs. No Cloud links yet.
  await page.goto('/');
  await card(1).waitFor();
  assert.equal(await page.locator('[data-prompt] .requester a').count(), 0);

  // Keep the demo queue and activity, supplying Cloud settings, missing
  // provenance cases and a different session trace to catch substitutions.
  const cloud = { org: 'an org', url: 'https://cloud.example/base///' };
  await page.route('**/v1/needs*', async route => {
    const json = await (await route.fetch()).json();
    for (const { prompt } of json.needs) {
      if (prompt?.approval?.danger) prompt.spanId += ':L3'; // Not a Conversation anchor.
      if (prompt?.type === 'choice') delete prompt.spanId;
      if (prompt?.type === 'boolean') delete prompt.traceId;
      if (prompt?.type === 'string') prompt.spanId = '0000000000000000';
    }
    await route.fulfill({ json: { ...json, cloud } });
  });
  await page.route(`**/v1/workstreams/${encodeURIComponent(ws)}`, async route => {
    const json = await (await route.fetch()).json();
    const ref = { traceId: '4bf92f3577b34da6a3ce929d0e0e4708', spanId: '00f067aa0ba90208' };
    json.log.push({ ...ref, seq: 9001, type: 'delivery.plan' }, { ...ref, seq: 9002, type: 'step' });
    await route.fulfill({ json: { ...json, cloud, sessions: [{ ws, traceId: ref.traceId }] } });
  });
  for (const path of ['/', `/scopes?scope=${ws}`, `/ws/${ws}`]) {
    await page.goto(path);
    assert.equal(await request(1).innerText(), 'View call');
    assert.equal(await request(1).getAttribute('href'), call(1));
    assert.equal(await request(2).getAttribute('href'), trace(2));
    assert.equal(await request(3).innerText(), 'View trace');
    assert.equal(await request(3).getAttribute('href'), trace(3));
    await card(4).waitFor();
    assert.equal(await request(4).count(), 0);
    assert.equal(await request(5).getAttribute('href'), trace(5));
    await card(6).getByLabel('secret').fill('unsent draft');
    assert.equal(await request(6).getAttribute('href'), call(6));
  }
  const activity = type => page.locator(`.event a[title^="Dagger Cloud: ${type}"]`);
  // The demo rule already answered prompt 7. Both links remain on the call.
  assert.equal(await activity('prompt.removed').getAttribute('href'), call(7));
  assert.ok((await activity('prompt.added').evaluateAll(links => links.map(a => a.href))).includes(call(7)));
  assert.equal(await activity('delivery.plan').getAttribute('href'), call(8));
  assert.equal(await page.locator('.page-head').getByText('Trace', { exact: true }).getAttribute('href'), trace(8));
  await page.locator('#raw-toggle').click();
  await page.locator(`.event a[href="${trace(8)}?span=00f067aa0ba90208"]`).waitFor();
  console.log('Prompt request links, trace fallbacks and resolved activity passed.');
} finally {
  await browser.close();
}
