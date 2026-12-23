import assert from 'node:assert/strict';
import { test } from '../fixtures.mjs';

test.use({ demo: { seed: 'parked', manual: true } });

test('finish an existing Gate wait without delivery', async ({ browser, fab }) => {
  const page = await browser.newPage({ baseURL: fab });
  for (const id of ['atlas/restack', 'atlas/draft', 'atlas/capped']) {
    const capped = id === 'atlas/capped';
    const path = encodeURIComponent(id);
    const get = async () => (await page.request.get('/v1/workstreams/' + path)).json();
    const before = await get();
    if (!capped) assert.deepEqual(before.questions[0].options, ['Rerun the gate']);
    await page.goto(id === 'atlas/draft' ? '/#answer-' + id + ':Q-1' : '/ws/' + id);
    const card = page.locator(`[data-q="${id}:Q-1"]`);
    await card.getByText('Finish without review', { exact: true }).click();
    assert.match(await card.innerText(), /IMPORTANT/);
    assert.match(await card.innerText(), capped ? /BLOCK/ : /incomplete · no verdict/);
    assert.equal((await get()).workstream.phase, 'gate');
    const response = page.waitForResponse(r => r.url().endsWith('/finish-without-review'));
    await card.getByRole('button', { name: 'Confirm finish without review' }).click();
    assert.equal((await response).status(), 200);
    await card.waitFor({ state: 'detached' });
    await page.goto('/ws/' + id);
    await page.getByText('Finished without review · Owner decision').waitFor();
    const after = await get();
    assert.equal(after.task.status, 'DONE');
    assert.equal(after.workstream.phase, 'done');
    assert.equal(after.questions[0].answer, 'Finish without review');
    assert.deepEqual(after.state.prs, before.state.prs);
    assert.deepEqual(after.state.incomplete, before.state.incomplete);
    assert.deepEqual(after.state.lastBuild, before.state.lastBuild);
    assert.equal(after.agents.length, before.agents.length);
    assert.deepEqual(after.log.filter(e => e.type === 'transition').map(e => e.data.to), ['done','gate','build']);
    const html = await (await page.request.get(after.reports[0].url)).text();
    assert.match(html, /Integration failed/);
    assert.match(html, /Empty exports overwrite/);
    assert.match(html, /Delivery skipped/);
  }
  await page.goto('/');
  await page.locator('[data-queue="Done"]').click();
  for (const tab of ['Done', 'Open PRs']) {
    await page.locator(`[data-tab="${tab}"]`).click();
    for (const [id, verdict] of [['capped', 'BLOCK'], ['draft', 'No verdict']]) {
      const row = page.locator(`[data-item="ws:atlas/${id}"]`);
      await row.click();
      const expected = `${verdict} · delivery skipped`;
      assert((await row.innerText()).includes(expected), await row.innerText());
      assert.equal(await page.locator(`.work-detail[data-ws="atlas/${id}"] .tags`).innerText(), expected);
    }
  }
});
