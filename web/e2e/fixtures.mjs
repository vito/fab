// Every spec gets its own `fab serve --demo`, with a fresh ledger, on a port of
// its own: specs answer questions, deliver, merge and delete, and their demos
// settle at different speeds, so they never share one server. (The playwright
// module's wired service is one server for every spec.)
//
//   import { test } from '../fixtures.mjs';
//   test.use({ demo: { settle: '200ms' } });
//   test('…', async ({ browser, fab, screens }) => {
//     const page = await browser.newPage({ baseURL: fab });
//   });
//
// demo options: settle (--demo-settle, default 8s), seed (a ledger from
// /fixtures, e.g. 'conversations'), config (its fab.toml), manual (no automatic
// ticks) and held: the
// demo's agents and chief run until the spec settles them, so a spec that needs
// one at work, or to see it finish, never races a timer:
//
//   test.use({ demo: { held: true } });
//   test('…', async ({ clock }) => { …; await clock.settle('atlas/export'); });
import { test as base } from '@playwright/test';
import { spawn } from 'node:child_process';
import { subscribe } from 'node:diagnostics_channel';
import { copyFile, mkdtemp, readdir, rm, writeFile } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { watchRunner } from './runner.mjs';

// Chromium never finishes a request that is being intercepted when a page's
// last route goes (unroute, or a route's times), so a page that has had a
// route keeps one.
function keepIntercepting(page) {
  const route = page.route.bind(page);
  let kept;
  page.route = async (...args) => {
    await (kept ??= route('**/no-such-request', r => r.continue()));
    return route(...args);
  };
  return page;
}

// Loading a page takes over 8s when every suite shares CI's 8 CPUs. How long it
// takes is never what a spec checks, so the limits specs set for the rest
// (page.setDefaultTimeout) leave out goto, reload and waitForURL. A context's
// own setDefaultTimeout already does: the test runner sets its contexts to load
// without a limit, which goes first. So the pages it opens (context.newPage, a
// popup) need this only once they are given a setDefaultTimeout themselves.
function patientLoads(page) {
  page.setDefaultNavigationTimeout(60_000);
  return page;
}

// page.request says only "read ECONNRESET". Which socket was it, and had an
// earlier request used it?
subscribe('http.client.request.error', ({ request, error }) => {
  if (error.code !== 'ECONNRESET') return;
  const { bytesWritten, bytesRead } = request.socket ?? {};
  console.log(`[http] ${request.method} ${request.path}: ${error.message} at ${new Date().toISOString()}, ${
    request.reusedSocket ? 'reused' : 'new'} socket, ${bytesWritten} bytes written, ${bytesRead} read`);
});

const tail = log => Buffer.concat(log).toString().split('\n').slice(-60).join('\n');

export const test = base.extend({
  browser: [async ({ browser }, use) => {
    const newPage = browser.newPage.bind(browser);
    browser.newPage = async options => patientLoads(keepIntercepting(await newPage(options)));
    await use(browser);
    browser.newPage = newPage;
  }, { scope: 'worker' }],

  demo: [{ settle: '8s' }, { option: true }],

  // fab's base URL, e.g. http://127.0.0.1:7071.
  fab: async ({ demo, browser }, use, testInfo) => {
    const home = await mkdtemp(join(tmpdir(), 'fab-'));
    if (demo.seed) await copyFile(`/fixtures/${demo.seed}.db`, join(home, 'fab.db'));
    if (demo.config) await writeFile(join(home, 'fab-demo.toml'), demo.config);
    const port = 7071 + testInfo.parallelIndex;
    const url = `http://127.0.0.1:${port}`;
    // The owner merges a delivered PR 20s after it opens, seen within 5s.
    const args = ['serve', '--demo', '--demo-settle', demo.settle ?? '8s', '--demo-merge-after', '20s',
      '--tick-deliver', '5s', '--listen', `127.0.0.1:${port}`];
    if (demo.manual) args.push('--tick=0s', '--tick-deliver=0s');
    if (demo.held) args.push('--demo-hold');
    const log = [];
    const server = spawn('fab', args, { env: { ...process.env, FAB_HOME: home }, stdio: ['ignore', 'pipe', 'pipe'] });
    server.stdout.on('data', chunk => log.push(chunk));
    server.stderr.on('data', chunk => log.push(chunk));
    const exited = new Promise(resolve => server.once('exit', resolve));
    const starved = await watchRunner();
    try {
      await up(url, server);
      await use(url);
    } finally {
      console.log(`[runner] ${testInfo.titlePath[0]}: ${await starved()}`);
      // CI keeps no attachments, so fab's side of a failure goes in the output.
      if (testInfo.status !== testInfo.expectedStatus) {
        const state = server.signalCode ?? server.exitCode;
        console.log(`[fab] ${state === null ? 'still running' : `exited with ${state}`} at ${new Date().toISOString()}; its last output:\n${tail(log)}`);
      }
      // The spec's pages, before their server goes. A route still fetching for
      // a page's own refresh is not the spec's failure.
      await Promise.all(browser.contexts().map(async context => {
        await Promise.all([context, ...context.pages()].map(on => on.unrouteAll({ behavior: 'ignoreErrors' })));
        await context.close();
      }));
      server.kill('SIGTERM');
      await exited;
      await testInfo.attach('fab serve', { body: Buffer.concat(log), contentType: 'text/plain' });
      await rm(home, { recursive: true, force: true });
    }
  },

  // A held demo's time (see democlock.go). settle ends what runs in a
  // workstream or conversation, once it has started; run lets time pass, until
  // hold.
  clock: async ({ fab }, use) => {
    const post = data => fetch(`${fab}/v1/demo`, {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(data),
    });
    const hold = async hold => {
      const res = await post({ hold });
      if (!res.ok) throw new Error(`hold ${hold}: ${await res.text()}`);
    };
    await use({
      settle: async id => {
        for (let i = 0; i < 300; i++) {
          const res = await post({ settle: id });
          if (res.ok) return;
          if (res.status !== 409) throw new Error(`settle ${id}: ${await res.text()}`);
          await sleep(100);
        }
        throw new Error(`nothing started in ${id}`);
      },
      run: () => hold(false),
      hold: () => hold(true),
    });
  },

  // A directory for the spec's screenshots, attached to its report.
  screens: async ({}, use, testInfo) => {
    const dir = testInfo.outputPath('screens');
    await use(dir);
    const names = await readdir(dir).catch(() => []);
    for (const name of names.sort()) {
      await testInfo.attach(name, { path: join(dir, name), contentType: 'image/png' });
    }
  },
});

// quiet stops the page's own refresh, every 30 seconds (Main.elm), in pages
// opened from now on: for specs that count, hold or time what the page reads.
export const quiet = page => page.addInitScript(() => {
  const every = window.setInterval;
  window.setInterval = (f, ms, ...args) => ms === 30000 ? 0 : every(f, ms, ...args);
});

// Two clicks (or taps) at one spot, 300ms apart by the browser's own event
// clock however long `between` waits for the first to take effect. Like a
// browser whose target changed, the second starts a new click count.
export async function doubleClick(page, { x, y }, between, { touch = false } = {}) {
  const cdp = await page.context().newCDPSession(page);
  const start = Date.now() / 1000;
  for (const timestamp of [start, start + .3]) {
    if (timestamp > start) await between();
    if (touch) {
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }], timestamp });
      await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [], timestamp: timestamp + .02 });
    } else {
      for (const type of ['mousePressed', 'mouseReleased']) {
        await cdp.send('Input.dispatchMouseEvent', { type, x, y, button: 'left', clickCount: 1, timestamp });
      }
    }
  }
  await cdp.detach();
  await painted(page);
}

// What a click changed is on the page by now, before asserting that nothing did.
export const painted = page => page.evaluate(() => new Promise(r => requestAnimationFrame(() => requestAnimationFrame(r))));

async function up(url, server) {
  for (let i = 0; i < 600; i++) {
    if (server.exitCode !== null) throw new Error(`fab serve exited with ${server.exitCode}`);
    try {
      if ((await fetch(`${url}/v1/workstreams`)).ok) return;
    } catch {}
    await sleep(100);
  }
  throw new Error(`fab serve did not answer on ${url}`);
}
