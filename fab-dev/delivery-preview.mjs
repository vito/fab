import assert from 'node:assert/strict';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070', timezoneId: 'UTC', viewport: { width: 1320, height: 960 } });
  page.setDefaultTimeout(12000);
  const visit = path => page.goto(path, { waitUntil: 'domcontentloaded' });
  const post = async (path, data) => {
    const res = await page.request.post(path, { data });
    assert(res.ok(), `POST ${path} failed (${res.status()}): ${await res.text()}`);
    return res.json();
  };
  const read = async path => {
    const res = await page.request.get(path);
    assert(res.ok(), `GET ${path} failed (${res.status()}): ${await res.text()}`);
    return res.json();
  };
  const waitPreview = async ws => {
    for (let i = 0; i < 80; i++) {
      const res = await page.request.get(`/v1/workstreams/${encodeURIComponent(ws)}/delivery-preview`);
      if (res.ok()) return res.json();
      await new Promise(r => setTimeout(r, 100));
    }
    throw new Error(`timed out waiting for delivery preview on ${ws}`);
  };

  // 1. Seed a mixed Delivery Preview workstream (create + force-with-lease + retarget + edit metadata + close).
  const mixedWs = 'fab/delivery/ui-mixed';
  await post('/v1/workstreams', {
    path: mixedWs,
    title: 'Rebase external PR onto extracted helper',
    repo: 'vito/fab',
    brief: 'Exercise delivery preview for mixed stack, retarget, metadata edit, and close.',
  });
  const initialPreview = await waitPreview(mixedWs);
  assert.equal(initialPreview.ops.length, 3);

  // 2. Check the Delivery Preview card on the Workstream page (desktop + mobile).
  await visit(`/ws/${mixedWs}`);
  const wsCard = page.locator(`[data-delivery-preview="${mixedWs}"]`);
  await wsCard.locator('.dp-op').nth(2).waitFor();
  assert.equal(await wsCard.locator('.dp-op').count(), 3);
  for (const badge of ['create', 'force-with-lease', 'retarget', 'edit metadata', 'close']) {
    await wsCard.locator('.dp-badge', { hasText: badge }).first().waitFor();
  }
  await wsCard.getByText('vito/fab#15509').waitFor();
  await wsCard.getByText('vito/fork-fab:fix-inline-receiver').waitFor();
  await wsCard.getByText(/a1b2c3d → d1e2f3a/).waitFor();
  await wsCard.getByText(/main → fab\/fab\/delivery\/ui-mixed\/1-prereq/).waitFor();
  await wsCard.getByText('Reason: Superseded by the extracted helper PR.').waitFor();

  // Expandable title & body diff on the external PR op.
  const extOp = wsCard.locator('.dp-op').nth(1);
  await extOp.locator('.dp-meta-diff summary').click();
  await extOp.locator('.dp-diff-del', { hasText: 'Fix inline module receiver' }).waitFor();
  await extOp.locator('.dp-diff-add', { hasText: 'Fix inline module receiver on shared helper' }).waitFor();
  await extOp.locator('.dp-diff-block.dp-diff-del', { hasText: 'Original external PR description.' }).waitFor();
  await extOp.locator('.dp-diff-block.dp-diff-add', { hasText: 'Updated external PR description.' }).waitFor();
  console.log('✔ workstream Delivery Preview card renders all badges, SHAs, base change, diff, and close reason');

  // Verify Abandon button delegates to the existing Abandon preview modal and cancels cleanly.
  await wsCard.getByRole('button', { name: 'Abandon', exact: true }).click();
  const abandonModal = page.getByRole('dialog', { name: new RegExp(`^abandon workstream ${mixedWs}$`) });
  await abandonModal.waitFor();
  await abandonModal.getByRole('button', { name: 'Cancel', exact: true }).click();
  await abandonModal.waitFor({ state: 'hidden' });
  console.log('✔ Abandon button delegates to existing Abandon preview modal');

  // Verify narrow mobile viewport (375px) on workstream page has zero horizontal overflow.
  await page.setViewportSize({ width: 375, height: 800 });
  await page.evaluate(() => document.fonts.ready);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'horizontal overflow on workstream mobile viewport');
  assert(await wsCard.evaluate(el => el.scrollWidth <= el.clientWidth + 1), 'horizontal overflow inside Delivery Preview card on mobile');
  console.log('✔ workstream Delivery Preview card crisp at 375px mobile viewport');

  // 3. Verify Stale-preview conflict (409) updates the card with refreshed preview and blocks on drifted head.
  await page.setViewportSize({ width: 1320, height: 960 });
  let conflictCalls = 0;
  const previewEndpoint = `**/v1/workstreams/${encodeURIComponent(mixedWs)}/delivery-preview`;
  await page.route(previewEndpoint, async route => {
    if (route.request().method() === 'POST' && route.request().postDataJSON()?.action === 'deliver' && conflictCalls === 0) {
      conflictCalls++;
      const drifted = structuredClone(initialPreview);
      drifted.token = 'refreshed-drifted-token';
      drifted.blocked = true;
      drifted.warnings = ['PR #15509 remote head moved from a1b2c3d to 9999999 since review — steer to rebase onto the latest head'];
      drifted.ops[1].oldSha = '9999999999990000000000000000000000000099';
      drifted.ops[1].headDrifted = true;
      drifted.ops[1].stale = true;
      drifted.ops[1].warnings = [drifted.warnings[0]];
      await route.fulfill({
        status: 409,
        json: {
          error: 'delivery preview is stale; review the updated preview before confirming',
          preview: drifted,
        },
      });
      return;
    }
    await route.continue();
  });
  await wsCard.getByRole('button', { name: 'Deliver', exact: true }).click();
  await wsCard.locator('.dp-stale-banner').getByText(/delivery preview is stale/i).waitFor();
  await wsCard.getByText(/drifted from a1b2c3d/).waitFor();
  assert(await wsCard.getByRole('button', { name: 'Deliver', exact: true }).isDisabled(), 'Deliver must be disabled when drifted preview is blocked');
  await page.unroute(previewEndpoint);
  console.log('✔ stale-preview 409 conflict refreshes card with drift warning and disables Deliver');

  // 4. Steer from the Delivery Preview card returns cleanly to Build and rebuilds a fresh preview.
  await wsCard.getByRole('button', { name: 'Steer', exact: true }).click();
  const steerBox = wsCard.locator(`[data-steer-preview="${mixedWs}"]`);
  await steerBox.waitFor();
  await steerBox.fill('Rebase onto latest remote head and keep #15510 open.');
  const [steerResp] = await Promise.all([
    page.waitForResponse(r => r.url().includes('/delivery-preview') && r.request().method() === 'POST'),
    wsCard.getByRole('button', { name: 'Send steer', exact: true }).click(),
  ]);
  assert.equal(steerResp.status(), 202);
  // Wait for the rebuilt preview (new token / question instance).
  let rebuiltPreview;
  for (let i = 0; i < 80; i++) {
    const res = await page.request.get(`/v1/workstreams/${encodeURIComponent(mixedWs)}/delivery-preview`);
    if (res.ok()) {
      const p = await res.json();
      if (p.question.instance !== initialPreview.question.instance) {
        rebuiltPreview = p;
        break;
      }
    }
    await new Promise(r => setTimeout(r, 100));
  }
  assert(rebuiltPreview, 'expected rebuilt delivery preview after steer');
  assert.notEqual(rebuiltPreview.token, initialPreview.token);
  // Confirming with the old pre-steer token against the real server returns 409 Conflict!
  const staleRes = await page.request.post(`/v1/workstreams/${encodeURIComponent(mixedWs)}/delivery-preview`, {
    data: { action: 'deliver', token: initialPreview.token },
  });
  assert.equal(staleRes.status(), 409);
  console.log('✔ Steer from Delivery Preview returns to Build and invalidates previous token (409)');

  // 5. Exercise Delivery Preview in Needs You (Home page -> All work modal) on desktop AND narrow mobile (375px),
  //    then confirm Deliver on an external-only workstream -> Done!
  const extWs = 'fab/delivery/ui-ext';
  await post('/v1/workstreams', {
    path: extWs,
    title: 'Force-push rebased external PR',
    repo: 'dagger/dagger',
    brief: 'Exercise external-only delivery preview.',
  });
  await waitPreview(extWs);

  await visit('/');
  const needsData = await read('/v1/needs');
  assert(needsData.needs.some(n => n.ws === extWs && n.question?.kind === 'delivery-preview'), 'extWs missing from /v1/needs');
  assert(needsData.needs.some(n => n.ws === mixedWs && n.question?.kind === 'delivery-preview'), 'mixedWs missing from /v1/needs');
  // Mobile Needs You check (375px) before confirming on desktop.
  await page.setViewportSize({ width: 375, height: 800 });
  await page.locator('[data-shortcut="Needs you"]').click();
  await page.locator('.inbox-list [data-item^="q:' + extWs + ':"]').click();
  const inboxCard = page.locator(`[data-delivery-preview="${extWs}"]`);
  await inboxCard.locator('.dp-badge', { hasText: 'force-with-lease' }).waitFor();
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), 'horizontal overflow in Needs You modal at 375px');
  console.log('✔ Delivery Preview card in Needs You modal crisp at 375px mobile viewport');

  // Confirm Deliver from Needs You on desktop -> external-only workstream transitions to Done!
  await page.setViewportSize({ width: 1320, height: 960 });
  const [confirmResp] = await Promise.all([
    page.waitForResponse(r => r.url().includes(encodeURIComponent(extWs) + '/delivery-preview') && r.request().method() === 'POST'),
    inboxCard.getByRole('button', { name: 'Deliver', exact: true }).click(),
  ]);
  assert.equal(confirmResp.status(), 200);
  for (let i = 0; i < 80; i++) {
    const detail = await read(`/v1/workstreams/${encodeURIComponent(extWs)}`);
    if (detail.workstream.phase === 'done') break;
    await new Promise(r => setTimeout(r, 100));
  }
  const doneDetail = await read(`/v1/workstreams/${encodeURIComponent(extWs)}`);
  assert.equal(doneDetail.workstream.phase, 'done');
  console.log('✔ confirming Deliver from Needs You executes external-only ops and transitions to Done');

  // Confirm Deliver on mixed workstream on its workstream page -> opens draft, retires closed PR, stays in Deliver.
  await visit(`/ws/${mixedWs}`);
  const mixedCard = page.locator(`[data-delivery-preview="${mixedWs}"]`);
  await mixedCard.locator('.dp-op').nth(2).waitFor();
  const [mixedConfirm] = await Promise.all([
    page.waitForResponse(r => r.url().includes(encodeURIComponent(mixedWs) + '/delivery-preview') && r.request().method() === 'POST'),
    mixedCard.getByRole('button', { name: 'Deliver', exact: true }).click(),
  ]);
  assert.equal(mixedConfirm.status(), 200);
  await mixedCard.waitFor({ state: 'hidden' });
  const mixedDetail = await read(`/v1/workstreams/${encodeURIComponent(mixedWs)}`);
  assert.equal(mixedDetail.workstream.phase, 'deliver');
  assert.equal(mixedDetail.state.pendingOps?.length ?? 0, 0);
  console.log('✔ confirming Deliver on mixed workstream executes ops and stays in Deliver awaiting owned draft merge');
} finally {
  await browser.close();
}
