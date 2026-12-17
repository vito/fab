import assert from 'node:assert/strict';
import { setTimeout as sleep } from 'node:timers/promises';
import { chromium } from 'playwright-core';

const browser = await chromium.launch({ executablePath: '/usr/bin/chromium', args: ['--no-sandbox'] });
try {
  const page = await browser.newPage({ baseURL: 'http://fab:7070' });
  page.setDefaultTimeout(7000);
  const post = async (url, data) => {
    const res = await page.request.post(url, { data });
    assert(res.ok(), `${url}: ${await res.text()}`);
  };
  async function deliver(title) {
    await post('/v1/workstreams', { title, brief: `report: ${title}`, repo: 'vito/fab' });
    let answered = false;
    for (let i = 0; i < 100; i++) {
      const d = await (await page.request.get(`/v1/workstreams/${title}`)).json();
      if (!answered && d.questions?.length) {
        await post(`/v1/questions/${encodeURIComponent(d.questions[0].id)}/answer`, { answer: 'A' });
        answered = true;
      }
      const report = d.reports?.find(r => r.final);
      if (report) {
        assert.equal(report.previous, false);
        assert.equal(report.result.kind, 'RESULT');
        const download = await page.request.get(`/v1/note-files/${report.result.citation}/1`);
        assert.match(download.headers()['content-disposition'], /^attachment/);
        assert.deepEqual(await download.body(), await (await page.request.get(report.url)).body());
        return report.url;
      }
      await sleep(150);
    }
    assert.fail(`No report for ${title}`);
  }
  const unexpected = [];
  await page.route('**/*', route => {
    const req = route.request();
    if (req.isNavigationRequest() && req.url().startsWith('http://fab:7070/r/')) return route.continue();
    unexpected.push(req.url());
    return route.abort();
  });
  for (const name of ['structured-findings', 'page-width']) {
    const path = await deliver(name);
    assert.equal(path, `/r/${name}/report.html`);
    await page.goto(path);
    assert.equal(await page.evaluate(() => self.origin), 'null', 'report should have an opaque origin');
    for (const width of [1280, 375]) {
      await page.setViewportSize({ width, height: 900 });
      const fits = async () => assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth), `${name} overflows at ${width}`);
      await fits();
      if (name === 'structured-findings') {
        for (const [id, text] of [['one', 'ac01ded'], ['three', 'b02feed'], ['two', 'restated in round 2']]) {
          await page.locator(`#${id}`).check();
          const panel = page.locator('article:visible');
          assert.equal(await panel.count(), 1);
          assert((await panel.innerText()).includes(text));
          await fits();
        }
        const summary = page.locator('summary').filter({ hasText: 'Record evidence' });
        await summary.click();
        assert(await page.getByText(/recordFinding\(claim/).isVisible());
        await fits();
        await summary.click();
      } else {
        const widths = await page.locator('.page > *').evaluateAll(els => els.map(el => el.getBoundingClientRect().width));
        assert(Math.abs(widths[1] - widths[3]) < 1 && widths[2] > widths[0], 'only the main track grows');
      }
      await page.screenshot({ path: `screens/${name}-${width}.png`, fullPage: true });
    }
    console.log(`${name}: delivered, sandboxed and exercised at desktop and mobile widths`);
  }
  assert.deepEqual(unexpected, []);

  // Exercise the actual response policy, including the ancestor restriction.
  // Substitute only the body to probe even a historical document that didn't
  // go through current authoring checks. No probe should leave this browser.
  const path = '/r/page-width/report.html';
  await page.route('**/probe*', route => {
    unexpected.push(route.request().url());
    return route.abort();
  });
  await page.route('**' + path, async route => {
    const response = await route.fetch();
    assert(response.ok());
    await route.fulfill({ response, body: `<script>document.title = 'ran'</script>
      <style>body{background-image:url(/probe-style)}</style><img src="/probe-image">
      <form action="/probe-form"><button>Submit</button></form>
      <details><summary>Inspect</summary>Inside</details>` });
  });
  for (const origin of ['http://fab:7070', 'http://other.test']) {
    const parent = origin + '/parent';
    await page.route(parent, route => route.fulfill({ contentType: 'text/html',
      body: `<iframe src="http://fab:7070${path}"></iframe>` }));
    const denied = origin !== 'http://fab:7070';
    const refusal = denied && page.waitForEvent('console', {predicate: msg => msg.text().includes('frame-ancestors')});
    await page.goto(parent);
    const frame = page.frames()[1];
    if (denied) {
      await refusal;
      assert.equal(await frame.locator('summary').count(), 0);
    } else {
      await frame.locator('summary').click();
      assert.match(await frame.locator('details').innerText(), /Inside/);
      await frame.locator('button').click();
      assert.equal(await frame.title(), '');
      assert.equal(await frame.evaluate(() => self.origin), 'null');
      for (const probe of [() => parent.document.title, () => localStorage.length]) {
        await assert.rejects(frame.evaluate(probe), /SecurityError|denied|Blocked/);
      }
    }
  }
  assert.deepEqual(unexpected, []);
  console.log('✔ final report allows same-origin ancestors only, with opaque origin and no scripts or subrequests');
} finally {
  await browser.close();
}
