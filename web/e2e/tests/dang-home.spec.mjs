import assert from 'node:assert/strict';
import { card, dang, engines, expect, hold, shown, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

const home = dang + '?page=home';
const nav = (p, name) => p.locator('.topbar').getByRole('link', { name, exact: true });
const first = p => p.locator('[data-card="work/first"]');
const live = p => p.locator('.floor-status [role=status]');
const selected = p => p.locator('.inbox-tabs [aria-pressed=true] .inbox-count');
async function findWork(p) {
  await p.locator('#find-work').click();
  return p.getByRole('searchbox');
}

// Only replace the transport. Feed real frames into the packaged reader;
// keep the visit answer independent of the opening frame.
async function floor(open, { initial = {}, ...options } = {}) {
  const p = await open(options);
  await p.addInitScript(initial => {
    const fetch = window.fetch;
    const d = window.demo = { seen: [], active: 0, reads: [], version: 0, holds: [], ...initial };
    const work = { id: 'work/first', updatedAt: '2026-12-01T10:00:00Z', phase: 'build', repo: 'sample/project', agents: [{ role: 'builder', state: 'RUNNING', handle: 'A' }] };
    d.send = (n, type = 'transition') => {
      d.version = n;
      const body = ['cursor', 'resume'].includes(type) ? {} : { seq: n, type, ws: work.id };
      d.write(`id: ${n}\nevent: ${type}\ndata: ${JSON.stringify(body)}\n\n`);
    };
    window.fetch = async (url, opts) => {
      const u = new URL(url, location.href);
      switch (u.pathname) {
        case '/v1/events': {
          d.seen.push(u.searchParams.get('seen'));
          d.active++;
          let closed = false;
          const close = () => { if (!closed) d.active--; closed = true; };
          opts.signal.addEventListener('abort', close, { once: true });
          return new Response(new ReadableStream({ cancel: close, start(c) {
            d.write = text => c.enqueue(new TextEncoder().encode(text));
            d.write('retry: 2000\n: cursor 0\n\n');
          } }), { headers: { 'Content-Type': 'text/event-stream' } });
        }
        case '/v1/needs': return Response.json({ needs: d.empty ? [] : [{ id: 'work/first:q', kind: 'question', question: { text: `Choice ${d.version}`, instance: 1 } }] });
        case '/v1/ready': return d.fail ? new Response('', { status: 503 }) : Response.json({ ready: [{ id: 'work/task', title: 'Next', brief: 'A & B', repos: ['sample/project'] }] });
        case '/v1/activity': return Response.json([{ key: 'turn:1', id: 'chat', title: 'Discussion', state: 'idle' }]);
        case '/v1/workstreams': {
          const n = d.version;
          d.reads.push(n);
          if (d.long) {
            const workstreams = Array.from({ length: 24 }, (_, i) => ({ ...work, id: `work/${i}`, title: `Card ${i}` }));
            if (n) workstreams.unshift(workstreams.splice(15, 1)[0]);
            return Response.json({ workstreams });
          }
          const rows = [{ ...work, title: `Job ${n}`, phase: n === 3 ? 'gate' : 'build' }];
          if (n % 2 === 0 && n > 0) rows.unshift({ ...work, id: 'work/new', title: 'Job added' });
          rows.push({ ...work, title: 'Finished', phase: 'done', id: 'work/done', stages: ['build', 'gate'],
            round: { gate: 2 }, gates: [{ round: 1, verdict: 'BLOCK' }, { round: 2, verdict: 'PASS' }],
            prs: [{ number: 43, state: 'OPEN', url: 'https://github.com/sample/project/pull/43' }] });
          if (d.hold) await new Promise(resolve => d.holds.push(resolve));
          return Response.json({ workstreams: rows });
        }
        default: return fetch(url, opts);
      }
    };
  }, initial);
  return p;
}

async function enter(p) {
  await p.goto(home);
  await expect(first(p)).toContainText('Job 0');
  await p.waitForFunction(() => demo.write);
  await p.evaluate(() => demo.send(1, 'resume'));
  await expect(first(p)).toContainText('Job 1');
}

test('the floor paints SVG paths and live dots, including inside cards', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await expect(first(p).locator('.dot.pulse')).toBeVisible();
  // A broad :empty rule hid even non-empty icons by hiding each path.
  const path = first(p).locator('button svg path');
  await expect(path).toBeVisible();
  await first(p).locator('button svg').click();
  await expect(first(p).locator('.work-detail')).toBeVisible();
  await expect(p.locator('.floor-ready-main').getByRole('img', {name: 'TASK'})).toBeVisible();
});

test('a connected stream is not a count of outstanding needs', async ({ open }) => {
  const p = await floor(open, { initial: { hold: true } });
  await p.goto(home + '&queue=needs');
  await p.waitForFunction(() => demo.holds.length && demo.write);
  await p.evaluate(() => demo.send(1, 'resume'));
  await expect(live(p)).toContainText('Loading');
  await expect(selected(p)).toHaveText('…');
  await expect(p.locator('.inbox-tabs')).not.toContainText('0');
  await expect(p.locator('.inbox-list')).toContainText('Loading');
  await p.evaluate(() => { demo.hold = false; demo.holds.shift()(); });
  await expect(p.locator('[data-need]')).toContainText('Choice 1');
  await expect(selected(p)).toHaveText('1');
});

test('an unavailable queue is not empty until a successful read says so', async ({ open }) => {
  const p = await floor(open, { initial: { fail: true, empty: true } });
  await p.goto(home + '&queue=needs');
  await expect(live(p)).toContainText('ready: 503');
  await expect(selected(p)).toHaveText('—');
  await expect(p.locator('.inbox-list')).toContainText('Unavailable');
  await p.evaluate(() => { demo.fail = false; });
  await p.locator('dialog').getByText('Refresh', { exact: true }).click();
  await expect(selected(p)).toHaveText('0');
  await expect(p.locator('.floor-needs .floor-heading .inbox-count')).toHaveText('0');
});

test('restore rechecks before the new handshake without losing the mounted view', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await first(p).getByRole('button').press('Enter');
  await (await findWork(p)).fill('Job');
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })));
  await p.waitForFunction(() => demo.active === 0);
  await p.evaluate(() => { demo.version = 2; });
  await shown(p);
  await p.waitForFunction(() => demo.seen.length >= 2);
  await expect(live(p)).toHaveText('Reconnecting');
  await expect(first(p)).toContainText('Job 2');
  await expect(p.getByRole('searchbox')).toHaveValue('Job');
  await expect(first(p).locator('button')).toHaveAttribute('aria-expanded', 'true');
  await p.evaluate(() => demo.send(3, 'resume'));
  await expect(first(p)).toContainText('Job 3');
  await expect(live(p)).toHaveText('Live');
  assert.deepEqual(await p.evaluate(() => [demo.active, demo.seen, demo.reads]), [1, ['0', '1'], [0, 1, 2, 3]]);
});

test('filtering schemes during a live reorder keeps both searches and the disclosure', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  const button = first(p).getByRole('button');
  await button.press('Enter');
  await (await findWork(p)).fill('Job');
  await p.keyboard.press('Escape');
  await expect(p.locator('dialog')).toHaveCount(0);
  await p.getByLabel('colour scheme').click();
  const search = p.getByLabel('search schemes');
  await expect(search).toBeFocused();
  await p.keyboard.type('rose-pine');
  await search.evaluate(el => el.setSelectionRange(5, 9));
  await p.evaluate(() => demo.send(2));
  await expect(first(p)).toContainText('Job 2');
  await expect(search).toBeFocused();
  assert.deepEqual(await search.evaluate(el => [el.value, el.selectionStart, el.selectionEnd]), ['rose-pine', 5, 9]);
  await p.keyboard.type('pine-moon');
  await expect(p.locator('.picker-group button')).toHaveText(['Rosé Pine Moon']);
  await p.mouse.click(100, 250);
  await expect(search).toBeHidden();
  await expect(await findWork(p)).toHaveValue('Job');
  await p.keyboard.press('Escape');
  await expect(p.locator('dialog')).toHaveCount(0);
  await expect(button).toHaveAttribute('aria-expanded', 'true');
  await button.click();
  await expect(button).toHaveAttribute('aria-expanded', 'false');
});

test('a live reorder keeps the viewport, not the focused card, in place', async ({ open }) => {
  const p = await floor(open, { initial: { long: true }, viewport: { width: 375, height: 810 } });
  await p.goto(home);
  const cards = p.locator('[data-card]');
  await expect(cards).toHaveCount(24);
  await p.waitForFunction(() => demo.write);
  await p.evaluate(() => demo.send(0, 'cursor'));
  await expect(live(p)).toHaveText('Live');
  const button = cards.nth(15).getByRole('button');
  await button.evaluate(el => { window.focused = el; el.focus(); el.scrollIntoView({ block: 'center' }); });
  await painted(p);
  const before = await p.evaluate(() => scrollY);
  assert.ok(before > 1000);
  await p.evaluate(() => demo.send(1));
  await expect(cards.first()).toHaveAttribute('data-card', 'work/15');
  await painted(p);
  assert.equal(await p.evaluate(() => scrollY), before);
  await expect(p.locator('[data-card="work/16"]')).toBeInViewport();
  assert.ok(await cards.first().getByRole('button').evaluate(el => el === window.focused && el === document.activeElement));
  await p.keyboard.press('Enter');
  await expect(p.locator('[data-card]:has([aria-expanded=true])')).toHaveAttribute('data-card', 'work/15');
});

test('an equal opening cursor still repairs the visit read, and a gap invalidates', async ({ open }) => {
  const p = await floor(open);
  await p.goto(home);
  await expect(first(p)).toContainText('Job 0');
  await p.waitForFunction(() => demo.write);
  await p.evaluate(() => { demo.send(0, 'cursor'); demo.version = 1; });
  await expect(first(p)).toContainText('Job 1');
  await p.evaluate(() => demo.send(5, 'note.answered'));
  await expect(first(p)).toContainText('Job 5');
  await expect(p.locator('[data-need]')).toContainText('Choice 5');
});

test('advance during a burst, then one trailing read; reconnect from the applied floor', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await p.evaluate(() => { demo.hold = true; demo.send(2); });
  await p.waitForFunction(() => demo.holds.length);
  await p.evaluate(() => { demo.send(3); demo.send(3); demo.write(': ping\n\n'); });
  await p.waitForTimeout(350); // no overlapping group after cooldown
  assert.deepEqual(await p.evaluate(() => demo.reads), [0, 1, 2]);
  await p.evaluate(() => demo.holds.shift()());
  await expect(first(p)).toContainText('Job 2');
  await p.waitForFunction(() => demo.holds.length);
  await p.evaluate(() => demo.write('id: 4\nevent: transition\ndata: {bad}\n\n'));
  await expect(live(p)).toContainText('Offline');
  await p.waitForFunction(() => demo.seen.length >= 2);
  assert.deepEqual(await p.evaluate(() => demo.seen), ['0', '2']);
  await p.evaluate(() => { demo.hold = false; demo.holds.shift()(); });
  await expect(first(p)).toContainText('Job 3');
  await expect(p.locator('.floor-lane[aria-label="Gate"] [data-card="work/first"]')).toContainText('Reviewing');
  await expect(p.locator('[data-need]')).toContainText('Choice 3');
  assert.deepEqual(await p.evaluate(() => demo.reads), [0, 1, 2, 3]);
  // Gap, suspension, then a ledger restored behind the last applied cursor.
  await p.evaluate(() => demo.send(8, 'resume'));
  await expect(first(p)).toContainText('Job 8');
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })));
  await p.waitForFunction(() => demo.active === 0);
  await shown(p);
  await p.waitForFunction(() => demo.seen.at(-1) === '8');
  await p.evaluate(() => demo.send(0, 'cursor'));
  await expect(first(p)).toContainText('Job 0');
  await p.evaluate(() => demo.send(1, 'question.asked'));
  await expect(first(p)).toContainText('Job 1');
});

test('failed ready waits for workstreams, keeps the last floor and can be retried', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await p.evaluate(() => { demo.hold = demo.fail = true; demo.send(2); });
  await p.waitForFunction(() => demo.holds.length);
  await p.waitForTimeout(350);
  await expect(live(p)).not.toContainText('Stale');
  await p.evaluate(() => demo.holds.shift()());
  await expect(live(p)).toHaveText('Stale: ready: 503');
  await expect(first(p)).toContainText('Job 1');
  await p.waitForTimeout(350);
  assert.deepEqual(await p.evaluate(() => demo.reads), [0, 1, 2]);
  await p.evaluate(() => { demo.hold = demo.fail = false; });
  await p.getByText('Refresh', { exact: true }).click();
  await expect(first(p)).toContainText('Job 2');
  await expect(live(p)).toHaveText('Live');
});

test('queues have addresses; actions keep their targets but no brief in history', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await p.getByText('Recent activity').click();
  await expect(p.locator('.inbox-pane')).toContainText('Reply ready');
  await p.keyboard.press('Escape');
  await p.locator('[data-need]').click();
  await expect(p.locator('.inbox-pane [data-q]')).toHaveAttribute('data-q', 'work/first:q');
  await p.keyboard.press('Escape');
  await p.getByText('Start…').click();
  await expect(p.getByLabel('Brief')).toHaveValue('A & B');
  await expect(p.getByLabel('Path')).toHaveValue('work/task');
  assert.ok(p.url().endsWith(home));
  await p.keyboard.press('Escape');
  await p.locator('[data-queue="Done"]').press('Enter');
  const done = p.locator('[data-item="work/done"]');
  await expect(done).toContainText('#43 · PASS');
  assert.equal(new URL(p.url()).searchParams.get('queue'), 'done');
  await p.locator('[data-tab="Open PRs"]').press('Enter');
  await expect(p.locator('[data-tab="Open PRs"]')).toHaveAttribute('aria-pressed', 'true');
  await done.press('Enter');
  await expect(p.locator('.inbox-pane a[href^="https:"]')).toHaveAttribute('href', 'https://github.com/sample/project/pull/43');
  await p.goBack();
  await expect(p.locator('[data-tab="Done"]')).toHaveAttribute('aria-pressed', 'true');
  assert.deepEqual(await p.evaluate(() => demo.seen), ['0']);
});

test('a late answer cannot take over a return from Usage', async ({ open }) => {
  const p = await floor(open);
  await enter(p);
  await p.evaluate(() => { demo.hold = true; demo.send(2); });
  await p.waitForFunction(() => demo.holds.length);
  // Simulate a queued frame whose transport ignores abort.
  await p.evaluate(() => { demo.previous = demo.write; });
  await nav(p, 'Usage').click();
  await p.waitForFunction(() => demo.active === 0);
  await p.evaluate(() => { demo.hold = false; demo.version = 3; });
  await p.goBack();
  await expect(first(p)).toContainText('Job 3');
  await p.evaluate(() => {
    demo.holds.shift()();
    demo.previous('id: 99\nevent: transition\ndata: {"seq":99,"type":"transition"}\n\n');
  });
  await painted(p);
  await expect(first(p)).toContainText('Job 3');
  await expect(live(p)).toContainText('Connecting');
  assert.deepEqual(await p.evaluate(() => [demo.active, demo.seen]), [1, ['0', '0']]);
});

for (const engine of engines) test(`keyboard disclosure, insertion and a pending click in ${engine}`, async ({ open }) => {
  const p = await floor(open, { engine, viewport: { width: 375, height: 810 } });
  await enter(p);
  const button = first(p).getByRole('button');
  await button.press('Enter');
  await expect(first(p).locator('[href*="agent=A"]')).toBeVisible();
  const search = await findWork(p);
  await search.focus();
  await p.keyboard.type('Job');
  await search.evaluate(el => el.setSelectionRange(1, 2));
  await p.evaluate(() => demo.send(2));
  await expect(first(p)).toContainText('Job 2');
  await expect(search).toBeFocused();
  assert.deepEqual(await search.evaluate(el => [el.value, el.selectionStart, el.selectionEnd]), ['Job', 1, 2]);
  await p.keyboard.press('Escape');
  await expect(p.locator('dialog')).toHaveCount(0);
  await expect(button).toHaveAttribute('aria-expanded', 'true');
  assert.ok(await p.evaluate(() => document.body.scrollWidth <= innerWidth));
  // Remove the preceding card, then put it back between press and release.
  await p.evaluate(() => demo.send(3));
  await expect(p.locator('[data-card]')).toHaveCount(1);
  await button.hover();
  await p.mouse.down();
  await p.evaluate(() => demo.send(4));
  await expect(p.locator('[data-card]')).toHaveCount(2);
  await p.mouse.up();
  await painted(p);
  await expect(p.locator('[data-card="work/new"] button')).toHaveAttribute('aria-expanded', 'false');
  assert.equal(p.url().endsWith(home), true);
});

test('a lost Findings answer is checked, not posted again, while Home is mounted', async ({ open, posts }) => {
  const p = await floor(open);
  const writes = await hold(p, { of: 'post' });
  await p.goto(dang);
  const threads = card(p, 'Expired threads');
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form textarea').fill('Keep this');
  await threads.locator('form input').press('Enter');
  const post = await writes();
  await nav(p, 'Home').click();
  await expect(first(p)).toBeVisible();
  const search = await findWork(p);
  await search.fill('Job');
  const checked = p.waitForResponse(r => new URL(r.url()).searchParams.has('ref'));
  await post.abort();
  await checked;
  await painted(p);
  await expect(search).toBeFocused();
  await expect(search).toHaveValue('Job');
  await p.goBack();
  await expect(threads.getByText('Save outcome unknown.')).toBeVisible();
  await expect(threads.locator('form textarea')).toHaveValue('Keep this');
  await threads.locator('form input').press('Enter');
  await painted(p);
  assert.equal(posts.length, 1);
});
