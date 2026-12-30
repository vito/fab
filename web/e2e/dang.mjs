// What the specs of the Findings page in Dang (web/dang/findings) share: `open`,
// a page that must only ever read, its answers held for a test to give, and what
// a reader sees of the page, the same of Elm's.
import assert from 'node:assert/strict';
import { expect as playwright } from '@playwright/test';
import { painted, test as base } from './fixtures.mjs';

export const expect = playwright.configure({ timeout: 10000 });

export const dang = '/static/dang/findings/';
export const elm = '/findings';
export const endpoint = '**/v1/findings*';

export const test = base.extend({
  // Gate histories, 46 findings of them, seeded by fab-dev/testdata/findings_test.go.
  demo: [{ settle: '2s', seed: 'findings', manual: true }, { option: true }],
  open: async ({ browser, fab }, use) => {
    const errors = [], writes = [];
    await use(async (options = {}) => {
      const page = await browser.newPage({ baseURL: fab, viewport: { width: 1320, height: 900 }, ...options });
      page.setDefaultTimeout(10000);
      page.on('pageerror', e => errors.push(e.message));
      page.on('request', r => { if (r.method() !== 'GET') writes.push(`${r.method()} ${r.url()}`); });
      return page;
    });
    assert.deepEqual(errors, []);
    assert.deepEqual(writes, []);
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

// Everything there is to read of the results, but for what follows one up.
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
        evidence: texts(f, '.finding-evidence .prose'),
        tasks: texts(f, 'a:has(.note-ref)'),
      })),
    };
  });
}

// Holds the page's reads: each call gives the next one's route, to fulfill. Not
// those of a workstream's page, which are exact.
export async function hold(page) {
  const asked = [], waiting = [];
  await page.route(endpoint, route => {
    if (new URL(route.request().url()).searchParams.has('exact')) return route.fallback();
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
