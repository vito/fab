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
// /fixtures, e.g. 'conversations') and manual (no automatic ticks).
import { test as base } from '@playwright/test';
import { spawn } from 'node:child_process';
import { copyFile, mkdtemp, readdir, rm } from 'node:fs/promises';
import { tmpdir } from 'node:os';
import { join } from 'node:path';
import { setTimeout as sleep } from 'node:timers/promises';
import { watchRunner } from './runner.mjs';

export const test = base.extend({
  demo: [{ settle: '8s' }, { option: true }],

  // fab's base URL, e.g. http://127.0.0.1:7071.
  fab: async ({ demo, browser }, use, testInfo) => {
    const home = await mkdtemp(join(tmpdir(), 'fab-'));
    if (demo.seed) await copyFile(`/fixtures/${demo.seed}.db`, join(home, 'fab.db'));
    const port = 7071 + testInfo.parallelIndex;
    const url = `http://127.0.0.1:${port}`;
    // The owner merges a delivered PR 20s after it opens, seen within 5s.
    const args = ['serve', '--demo', '--demo-settle', demo.settle ?? '8s', '--demo-merge-after', '20s',
      '--tick-deliver', '5s', '--listen', `127.0.0.1:${port}`];
    if (demo.manual) args.push('--tick=0s', '--tick-deliver=0s');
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
      // The spec's pages, before their server goes.
      await Promise.all(browser.contexts().map(context => context.close()));
      server.kill('SIGTERM');
      await exited;
      await testInfo.attach('fab serve', { body: Buffer.concat(log), contentType: 'text/plain' });
      await rm(home, { recursive: true, force: true });
    }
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
