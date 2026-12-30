// Coming back to the very document of the Findings page in Dang, which the
// browser kept in its back/forward cache.
import assert from 'node:assert/strict';
import http from 'node:http';
import { answered, card, count, dang, expect, fields, hold, leave, ledger, place, scroll, search, seeded, shown, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

test.use({ launchOptions: { ignoreDefaultArgs: ['--disable-back-forward-cache'] } });

// A kept page doesn't load again, which is what goBack waits for.
async function back(page) {
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(at => location.pathname === at, dang);
}

test('Back shows the page as it was left, then what has changed since', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab);
  await page.addInitScript(() => addEventListener('pageshow', e => { window.kept = e.persisted; }));
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: real });
  await search(page).fill('half-typed');
  const evidence = page.locator('.finding-evidence').nth(20);
  for (const times of [1, 2]) {
    await scroll(page, 2400 + 300 * times);
    await evidence.evaluate(el => { el.open = true; });
    const left = await leave(page);
    await back(page);
    assert.equal(await page.evaluate(() => window.kept), true, 'the browser kept the page');
    // Only now does it ask again, with the last list still there.
    const asked = await next();
    await expect(count(page)).toHaveText('46 matching · Checking for changes…');
    assert.deepEqual(await place(page), left);
    await answered(page, asked, { json: real });
    await expect(count(page)).toHaveText('46 matching');
    assert.deepEqual(await place(page), left);
    await expect(search(page)).toHaveValue('half-typed');
    await expect(evidence).toHaveAttribute('open');
  }
  await leave(page);
  await back(page);
  await answered(page, await next(), { json: { ...real, findings: real.findings.slice(1) } });
  await expect(count(page)).toHaveText('45 matching');
});

// The seeded findings, each with a workstream and a TASK that only it links to.
const told = async fab => {
  const { findings, gaps } = await seeded(fab);
  return { gaps, findings: findings.map((f, i) => ({ ...f, ws: `sample/ws-${i}`, tasks: i % 2 ? [`sample/task-${i}`, `sample/also-${i}`] : [], suggested: [] })) };
};
const row = (page, { ref }) => page.locator('.finding', { has: page.locator(`[data-fold="evidence ${ref}"]`) });
const folds = page => page.locator('details[open]').evaluateAll(all => all.map(el => el.dataset.fold).toSorted());
const settled = f => !f.open || (f.response === 'FIXED' && f.status !== 'Reopened');

// Reads again while the reader is where they are, for another answer.
async function changed(page, next, json) {
  await shown(page);
  await answered(page, await next(), { json });
  await expect(count(page)).toHaveText(`${json.findings.length} matching`);
}

// What Enter does where the focus is: the link it follows, held back, and the
// folds it opens or closes.
async function enter(page) {
  const before = await folds(page);
  await page.evaluate(() => {
    window.followed = null;
    addEventListener('click', e => {
      const link = e.target.closest('a');
      if (!link) return;
      e.preventDefault();
      window.followed = link.getAttribute('href');
    }, { capture: true, once: true });
  });
  await page.keyboard.press('Enter');
  await painted(page);
  const after = await folds(page);
  return {
    link: await page.evaluate(() => window.followed),
    folds: [...before.filter(f => !after.includes(f)), ...after.filter(f => !before.includes(f))],
  };
}

const controls = {
  evidence: { of: finding => finding.locator('.finding-evidence > summary'), does: f => ({ link: null, folds: [`evidence ${f.ref}`] }) },
  workstream: { of: finding => finding.locator('a.mono'), does: f => ({ link: `/ws/${f.ws}`, folds: [] }) },
  TASK: { of: finding => finding.locator('a:has(.note-ref)').last(), does: f => ({ link: `/findings?scope=&q=&all=1#note=${encodeURIComponent(f.tasks[1])}`, folds: [] }) },
  'settled finding': { of: finding => finding.locator(':scope > summary'), does: f => ({ link: null, folds: [`finding ${f.ref}`] }) },
};

const ways = {
  'rows before it gone': (findings, f) => findings.filter(other => other === f || findings.indexOf(other) > 2 && settled(other) === settled(f)),
  'rows put before it': findings => [...findings.slice(0, 4).map((f, i) => ({ ...f, ref: `sample/new@${i}:1`, severity: 'IMPORTANT' })), ...findings],
  'another order': findings => findings.toReversed(),
};

for (const [way, change] of Object.entries(ways)) test(`the focus stays on its finding: ${way}`, async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const was = await told(fab);
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: was });
  await search(page).fill('half-typed');
  const linked = was.findings.filter(f => f.tasks.length);
  const targets = [linked.filter(f => !settled(f)).at(-2), linked.filter(settled).at(-2)];
  for (const f of targets) for (const [name, { of, does }] of Object.entries(controls)) {
    if (name === 'settled finding' && !settled(f)) continue;
    const said = `${name} of a ${settled(f) ? 'settled' : 'open'} finding`;
    await changed(page, next, was);
    // Open, to reach what is in it, and so is another's evidence.
    await page.evaluate(refs => document.querySelectorAll('details').forEach(el => { el.open = refs.includes(el.dataset.fold); }),
      [`finding ${f.ref}`, `evidence ${targets.find(other => other !== f).ref}`]);
    const opened = await folds(page);
    const control = of(row(page, f));
    await control.focus();
    const now = { ...was, findings: change(was.findings, f) };
    assert.notEqual(now.findings.indexOf(f), was.findings.indexOf(f));
    await changed(page, next, now);
    assert.deepEqual(await folds(page), opened.filter(fold => now.findings.some(other => fold.endsWith(' ' + other.ref))), said);
    await expect(control, said).toBeFocused();
    assert.deepEqual(await enter(page), does(f), said);
    await expect(search(page)).toHaveValue('half-typed');
  }
});

// What had the focus is gone: Enter does nothing, twice, and Tab goes on from
// there, in the finding `f` had been or the one before or after it.
const none = { link: null, folds: [] };
async function goesOn(page, at, said) {
  for (let times = 0; times < 2; times++) assert.deepEqual(await enter(page), none, said);
  await expect(page.locator('.follow-up'), said).toHaveCount(0);
  await page.keyboard.press('Tab');
  const to = await page.evaluate(() => Array.from(document.querySelectorAll('.finding')).indexOf(document.activeElement.closest('.finding')));
  assert(Math.abs(to - at) <= 1, `${said}: from finding ${at} to ${to}`);
}

// One of them far down the page, and where.
async function far(page, { findings }, which) {
  const refs = await page.locator('.finding-evidence').evaluateAll(all => all.map(el => el.dataset.fold.slice('evidence '.length)));
  const at = refs.findLastIndex((ref, i) => i < refs.length - 2 && which(findings.find(f => f.ref === ref)));
  assert(at > 10, String(at));
  return [findings.find(f => f.ref === refs[at]), at];
}

for (const deep of ['an open', 'a settled']) test(`the focus goes to no other finding, and stays about there, when what it was on is gone: ${deep} one`, async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const was = await told(fab);
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: was });
  // Not among the first, for the start of the list to be elsewhere.
  const [f, at] = await far(page, was, f => f.tasks.length && settled(f) === (deep === 'a settled'));
  const others = { ...was, findings: was.findings.filter(other => other !== f) };
  const but = over => ({ ...was, findings: was.findings.map(other => other === f ? { ...f, ...over } : other) });
  const start = async (of, from = was) => {
    await changed(page, next, from);
    await page.evaluate(ref => document.querySelectorAll('details').forEach(el => { el.open = el.dataset.fold === `finding ${ref}`; }), f.ref);
    await of(row(page, f)).focus();
  };
  for (const [name, { of }] of Object.entries(controls)) {
    if (name === 'settled finding' && !settled(f)) continue;
    await start(of);
    await changed(page, next, others);
    await goesOn(page, at, name);
  }
  // The finding stays, the TASK doesn't; then the one before it doesn't.
  await start(controls.TASK.of);
  await changed(page, next, but({ tasks: [] }));
  await goesOn(page, at, 'its TASK gone');
  await start(controls.TASK.of);
  await changed(page, next, but({ tasks: [f.tasks[1]] }));
  assert.deepEqual(await enter(page), controls.TASK.does(f));
  // More is said before the workstream's link.
  await start(controls.workstream.of);
  await changed(page, next, but(settled(f) ? { status: 'Dismissed', open: false, response: '', checked: 0 } : { response: 'DECLINED', checked: 9, status: 'Still open' }));
  assert.deepEqual(await enter(page), controls.workstream.does(f));
  // A TASK takes the place of the buttons to follow it up, or another suggestion
  // comes before them.
  const free = but({ tasks: [], suggested: ['sample/one'] });
  for (const name of ['Link existing', 'Promote to TASK']) {
    const of = finding => finding.getByRole('button', { name });
    await start(of, free);
    await changed(page, next, but({ tasks: [], suggested: ['sample/two', 'sample/one'] }));
    await expect(of(row(page, f))).toBeFocused();
    await changed(page, next, was);
    await goesOn(page, at, name);
  }
  // Settled or open again, it is another card, in another place.
  await start(controls.workstream.of);
  await changed(page, next, but(settled(f) ? { open: true, response: '' } : { open: false }));
  for (let times = 0; times < 2; times++) assert.deepEqual(await enter(page), none);
  await page.keyboard.press('Tab');
  assert(await page.evaluate(at => {
    const all = Array.from(document.querySelectorAll('.finding'));
    return Math.abs(all.indexOf(document.activeElement.closest('.finding')) - at) <= 1;
  }, at), 'Tab goes on from there');
});

test('from the keyboard, deep in the list: a save, what follows it, and a second Enter', async ({ open, fab, posts }) => {
  const page = await open();
  const next = await hold(page), writes = await hold(page, { of: 'post' });
  const was = await told(fab);
  await page.goto(dang);
  await answered(page, await next(), { json: was });
  const [f, at] = await far(page, was, f => !f.tasks.length && !settled(f));
  const finding = row(page, f);
  const press = async (...keys) => { for (const key of keys) await page.keyboard.press(key); };
  await finding.getByRole('button', { name: 'Link existing' }).focus();
  await press('Enter');
  // The focus is where it was, and the form is next but one.
  await expect(finding.getByRole('button', { name: 'Link existing' })).toBeFocused();
  await press('Tab', 'Tab');
  await expect(finding.locator('form input')).toBeFocused();
  await page.keyboard.type('sample/linked');
  await press('Enter');
  const post = await writes();
  await expect(finding.locator('form input')).toBeFocused();
  await answered(page, post, { status: 400, json: { error: 'invalid note: no' } });
  // Refused, it goes on in the field.
  await expect(finding.locator('.banner-error')).toBeVisible();
  await expect(finding.locator('form input')).toBeFocused();
  await press('Tab');
  await expect(finding.locator('form [type=submit]')).toBeFocused();
  await press('Enter');
  await answered(page, await writes(), { json: 'sample/linked' });
  const saved = { ...was, findings: was.findings.map(o => o === f ? { ...f, tasks: ['sample/linked'] } : o) };
  await expect(finding.getByText('Saved. Reading the link…')).toBeVisible();
  for (let times = 0; times < 2; times++) assert.deepEqual(await enter(page), none);
  await answered(page, await next(), { json: saved });
  await expect(finding.getByRole('link', { name: 'Linked · TASK sample/linked' })).toBeVisible();
  await goesOn(page, at, 'after the save');
  assert.deepEqual(posts.map(p => [p.ref, p.task]), [[f.ref, 'sample/linked'], [f.ref, 'sample/linked']]);
  // Escape does nothing, and Cancel leaves the focus about there.
  const [g, there] = await far(page, was, o => o !== f && !o.tasks.length && !settled(o));
  await row(page, g).getByRole('button', { name: 'Promote to TASK' }).press('Enter');
  await row(page, g).getByRole('button', { name: 'Cancel' }).press('Enter');
  await goesOn(page, there, 'cancelled');
  assert.equal(posts.length, 2);
});

// fab, but for its answer to a POST, which waits: `give` passes it on, or cuts the
// connection, that of each delivery if the browser repeats it. Real requests, so it
// is as free as ever to keep the page with one on its way.
async function slow(fab) {
  const first = Promise.withResolvers(), given = Promise.withResolvers();
  const server = http.createServer((req, res) => {
    const up = http.request(fab + req.url, { method: req.method, headers: req.headers }, async answer => {
      if (req.method === 'POST') {
        first.resolve(answer.statusCode);
        if (await given.promise) return res.destroy();
      }
      res.writeHead(answer.statusCode, answer.headers);
      answer.pipe(res);
    });
    up.on('error', () => res.destroy());
    res.on('close', () => { if (req.method === 'GET') up.destroy(); });
    req.pipe(up);
  });
  await new Promise(resolve => server.listen(0, '127.0.0.1', resolve));
  return { url: `http://127.0.0.1:${server.address().port}`, posted: first.promise, give: given.resolve, close: () => { server.closeAllConnections(); server.close(); } };
}

for (const [how, { back: late, cut }] of Object.entries({
  'answered meanwhile': {}, 'answered after': { back: true }, 'cut off after': { back: true, cut: true },
})) test(`left while it saves, and Back, ${how}: sent once, and the truth about it`, async ({ open, fab, posts }, testInfo) => {
  const slowly = await slow(fab);
  try {
    const page = await open({ baseURL: slowly.url });
    await page.addInitScript(() => addEventListener('pageshow', e => { window.kept = e.persisted; }));
    await page.goto(dang);
    const threads = card(page, 'Expired threads');
    await search(page).fill('half-typed');
    await threads.getByRole('button', { name: 'Promote to TASK' }).click();
    await threads.locator('form input').fill('atlas/expiry');
    await threads.locator('form textarea').fill('Keep\ndrafts');
    await threads.locator('form input').press('Enter');
    assert.equal(await slowly.posted, 200);
    await expect(threads.locator('form [type=submit]')).toHaveText('Saving…');
    await threads.locator('a.mono').click();
    await page.waitForURL(/\/ws\//);
    await page.locator('.nav-link').first().waitFor();
    if (!late) slowly.give(cut);
    await back(page);
    const kept = await page.waitForFunction(() => 'kept' in window && { kept: window.kept }).then(async seen => (await seen.jsonValue()).kept);
    testInfo.annotations.push({ type: 'kept', description: String(kept) });
    console.log(`[kept] ${how}: ${kept}`);
    const link = threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' });
    // The browser decides. Another document has the link, and no draft.
    if (kept) await expect(search(page)).toHaveValue('half-typed');
    if (late) {
      await expect(link).toBeVisible();
      await expect(threads.locator('form [type=submit]')).toHaveText(kept ? ['Saving…'] : []);
      slowly.give(cut);
    }
    await expect(link).toBeVisible();
    if (kept && cut) {
      await expect(threads.getByText('Save outcome unknown.')).toBeVisible();
      await expect(threads.getByText('This finding is now linked to /atlas/expiry, the path in this draft.')).toBeVisible();
      await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
      await threads.locator('form input').press('Enter');
      await painted(page);
    } else {
      await expect(page.locator('.follow-up')).toHaveCount(0);
      await expect(threads.getByText('Save outcome unknown.')).toHaveCount(0);
    }
    assert.equal(posts.length, 1);
    const { links, tasks } = await ledger(fab);
    assert.deepEqual(links['atlas/conversations/streaming@3:3'], ['atlas/expiry']);
    assert.equal(tasks['atlas/expiry'].rev, 1);
  } finally {
    slowly.close();
  }
});

test('a draft, and then its saved link, are there on Back to the kept page', async ({ open, fab, posts }) => {
  const page = await open();
  await page.addInitScript(() => addEventListener('pageshow', e => { window.kept = e.persisted; }));
  await page.goto(dang);
  const threads = card(page, 'Expired threads');
  await search(page).fill('half-typed');
  await threads.getByRole('button', { name: 'Promote to TASK' }).click();
  await threads.locator('form input').fill('atlas/expiry');
  await threads.locator('form textarea').fill('Keep\ndrafts');
  // Kept, a page has its drafts, and what isn't searched for.
  await leave(page);
  await back(page);
  assert.equal(await page.evaluate(() => window.kept), true, 'the browser kept the page');
  await expect(count(page)).toHaveText(/^\d+ matching$/);
  await expect(threads.locator('form textarea')).toHaveValue('Keep\ndrafts');
  await threads.locator('form input').press('Enter');
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  await leave(page);
  await back(page);
  assert.equal(await page.evaluate(() => window.kept), true, 'the browser kept the page');
  // A save isn't a search, which would have put the fields back.
  await expect(search(page)).toHaveValue('half-typed');
  await expect(threads.getByRole('link', { name: 'Linked · TASK atlas/expiry' })).toBeVisible();
  assert.equal(posts.length, 1);
  assert.equal((await ledger(fab)).tasks['atlas/expiry'].rev, 1);
});

test('Back from the next search, the fields say what this one was', async ({ open }) => {
  const page = await open();
  await page.goto(dang + '?scope=atlas&q=cursor');
  const before = await count(page).innerText();
  await search(page).fill('panoramic');
  await page.getByLabel('Include settled').check();
  await search(page).press('Enter');
  await page.waitForURL(/panoramic/);
  await count(page).waitFor();
  await back(page);
  await expect(count(page)).toHaveText(before);
  assert.deepEqual(await fields(page), { scope: 'atlas', words: 'cursor', all: false });
});
