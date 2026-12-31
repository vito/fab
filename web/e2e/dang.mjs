// What the specs of the Findings page in Dang (web/dang/findings) share: `open`,
// a page that must only ever read unless the test asks for its `posts`, its
// answers held for a test to give, and what a reader sees of the page, the same of
// Elm's.
import assert from 'node:assert/strict';
import { expect as playwright, firefox, webkit } from '@playwright/test';
import { painted, test as base } from './fixtures.mjs';

export const expect = playwright.configure({ timeout: 10000 });

export const dang = '/static/dang/findings/';
export const elm = '/findings';
export const endpoint = '**/v1/findings*';
export const engines = ['chromium', 'firefox', 'webkit'];

export const test = base.extend({
  // Gate histories, 46 findings of them, seeded by fab-dev/testdata/findings_test.go.
  // Held, for what works to change only if a page makes it.
  demo: [{ held: true, seed: 'findings', manual: true }, { option: true }],
  wrote: async ({}, use) => use({ posts: [], expected: false }),
  // What the pages post, in order: the bodies. A browser may deliver one twice.
  posts: async ({ wrote }, use) => {
    wrote.expected = true;
    await use(wrote.posts);
  },
  open: async ({ browser, fab, wrote }, use) => {
    const errors = [], others = [], launched = [];
    // In Chromium, or in another of `engines`, for what each does its own way.
    await use(async ({ engine = 'chromium', ...options } = {}) => {
      const type = { firefox, webkit }[engine];
      // The runner launches all as playwright.config.mjs has Chromium.
      if (type) launched.push(await type.launch({ channel: undefined }));
      const page = await (type ? launched.at(-1) : browser).newPage({ baseURL: fab, viewport: { width: 1320, height: 900 }, ...options });
      page.setDefaultTimeout(10000);
      page.setDefaultNavigationTimeout(60000);
      page.on('pageerror', e => errors.push(e.message));
      page.on('request', r => {
        if (r.method() === 'GET') return;
        if (r.method() === 'POST' && r.url() === `${options.baseURL ?? fab}/v1/findings`) wrote.posts.push(r.postDataJSON());
        else others.push(`${r.method()} ${r.url()}`);
      });
      return page;
    });
    await Promise.all(launched.map(other => other.close()));
    assert.deepEqual(errors, []);
    assert.deepEqual(others, []);
    if (!wrote.expected) assert.deepEqual(wrote.posts, []);
  },
});

export const count = page => page.locator('.finding-count');
export const search = page => page.getByRole('searchbox');
export const again = page => page.getByRole('button', { name: 'Try again', exact: true });

export const fields = page => page.locator('.filters').evaluate(form => {
  const [scope, words, all] = form.querySelectorAll('input');
  return { scope: scope.value, words: words.value, all: all.checked };
});

// What is there to read around the results, whatever they are.
export const around = page => page.locator('.findings').evaluate(el => {
  const texts = selector => Array.from(el.querySelectorAll(selector), e => e.textContent.trim());
  return {
    title: texts('h1'),
    warning: texts(':scope > .muted'),
    labels: texts('.filters label'),
    placeholders: Array.from(el.querySelectorAll('.filters input'), input => input.placeholder),
    buttons: texts('.filters button'),
  };
});

// The browser shows this same document again, from its back/forward cache.
export const shown = page => page.evaluate(() => dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })));

// Everything there is to read of the results.
export async function results(page) {
  await count(page).waitFor();
  return page.evaluate(() => {
    const texts = (el, selector) => Array.from(el.querySelectorAll(selector), e => e.textContent.trim());
    return {
      count: texts(document, '.finding-count'),
      coverage: texts(document, '.findings details.small.muted > summary'),
      gaps: texts(document, '.findings .small.muted > .prose'),
      rows: Array.from(document.querySelectorAll('.finding'), f => ({
        settled: f.matches('details.settled'),
        heading: texts(f, '.scope-actions.small > *'),
        tone: f.querySelector('.pill').className,
        workstream: decodeURIComponent(f.querySelector('a.mono').pathname),
        claim: texts(f, '.finding-claim'),
        last: texts(f, '.finding-last'),
        fold: texts(f, '.finding-evidence > summary'),
        evidence: texts(f, '.finding-evidence .prose'),
        actions: texts(f, '.scope-actions button'),
        tasks: texts(f, 'a:has(.note-ref)'),
      })),
    };
  });
}

// Holds the page's reads of the list, or with `of: 'ref'` those of one finding, or
// with `of: 'post'` its writes: each call gives the next one's route, to fulfill.
// Not those of a workstream's page, which are exact.
const kind = request => {
  if (request.method() === 'POST') return 'post';
  const { searchParams } = new URL(request.url());
  return ['exact', 'ref'].find(name => searchParams.has(name)) ?? 'list';
};
export async function hold(page, { of = 'list' } = {}) {
  const asked = [], waiting = [];
  await page.route(endpoint, route => {
    if (kind(route.request()) !== of) return route.fallback();
    const next = waiting.shift();
    if (next) next(route);
    else asked.push(route);
  });
  const next = () => asked.length ? Promise.resolve(asked.shift()) : new Promise(resolve => waiting.push(resolve));
  return Object.assign(next, { waiting: () => asked.length });
}

// An answer the page has by now, and has done with.
export async function answered(page, route, response) {
  const finished = page.waitForEvent('requestfinished', r => r === route.request());
  await route.fulfill(response);
  await finished;
  await painted(page);
}

export const seeded = async (fab, query = '?all=1') => (await fetch(`${fab}/v1/findings${query}`)).json();

// The finding saying `words`.
export const card = (page, words) => page.locator('.finding', { hasText: words });

// What fab keeps of follow-ups: each finding's links, every TASK, and what works.
export async function ledger(fab) {
  const get = async path => (await fetch(fab + path)).json();
  const { findings } = await seeded(fab);
  const { notes } = await get('/v1/notes?kind=TASK');
  const { workstreams } = await get('/v1/workstreams');
  return {
    links: Object.fromEntries(findings.map(f => [f.ref, f.tasks])),
    tasks: Object.fromEntries(notes.map(({ id, rev, text, status, evidence }) => [id, { rev, text, status, evidence }])),
    workstreams: workstreams.map(w => [w.id, w.phase]),
  };
}

// As many findings as asked for, all different.
export const many = ({ findings, gaps }, n) => ({
  gaps, findings: Array.from({ length: n }, (_, i) => ({ ...findings[i % findings.length], ref: `sample/row@${i}:1`, claim: `Claim ${i}` })),
});

// How far down the page is, and the first finding in the window and where.
export const place = page => page.evaluate(() => {
  const rows = Array.from(document.querySelectorAll('.finding'));
  const row = rows.find(f => f.getBoundingClientRect().bottom > 0);
  return { y: Math.round(scrollY), row: rows.indexOf(row), top: row && Math.round(row.getBoundingClientRect().top) };
});

// One place and another, to the pixel, which each is rounded to.
export const same = (got, want) => {
  assert(Math.abs(got.y - want.y) <= 1 && got.row === want.row && Math.abs(got.top - want.top) <= 1, `at ${JSON.stringify(got)}, left ${JSON.stringify(want)}`);
};

export async function scroll(page, y) {
  await page.evaluate(y => scrollTo(0, y), y);
  await painted(page);
}

// Follows the workstream link of a finding in the window, to Elm's page.
export async function leave(page) {
  const at = await place(page);
  const link = await page.evaluateHandle(() => Array.from(document.querySelectorAll('.finding a.mono'))
    .find(a => a.getBoundingClientRect().top > 100));
  await link.click();
  await page.waitForURL(/\/ws\//);
  await page.locator('.nav-link').first().waitFor();
  return at;
}
