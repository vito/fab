// Coming back to the very document of the Findings page in Dang, which the
// browser kept in its back/forward cache.
import assert from 'node:assert/strict';
import { answered, count, dang, expect, fields, hold, leave, place, scroll, search, seeded, shown, test } from '../dang.mjs';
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

test('the focus goes to no other finding when its own, or what it was on, is gone', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const was = await told(fab);
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: was });
  const none = { link: null, folds: [] };
  const linked = was.findings.filter(f => f.tasks.length);
  for (const f of [linked.find(f => !settled(f)), linked.find(settled)]) {
    const others = was.findings.filter(other => other !== f);
    const but = over => ({ ...was, findings: was.findings.map(other => other === f ? { ...f, ...over } : other) });
    const start = async control => {
      await changed(page, next, was);
      await page.evaluate(ref => document.querySelectorAll('details').forEach(el => { el.open = el.dataset.fold === `finding ${ref}`; }), f.ref);
      await control.of(row(page, f)).focus();
    };
    for (const [name, control] of Object.entries(controls)) {
      if (name === 'settled finding' && !settled(f)) continue;
      await start(control);
      await changed(page, next, { ...was, findings: others });
      await expect(count(page), name).toBeFocused();
      assert.deepEqual(await enter(page), none, name);
    }
    // The finding stays, the TASK doesn't; then the one before it doesn't.
    await start(controls.TASK);
    await changed(page, next, but({ tasks: [] }));
    await expect(count(page)).toBeFocused();
    assert.deepEqual(await enter(page), none);
    await start(controls.TASK);
    await changed(page, next, but({ tasks: [f.tasks[1]] }));
    assert.deepEqual(await enter(page), controls.TASK.does(f));
    // More is said before the workstream's link.
    await start(controls.workstream);
    await changed(page, next, but(settled(f) ? { status: 'Dismissed', open: false, response: '', checked: 0 } : { response: 'DECLINED', checked: 9, status: 'Still open' }));
    assert.deepEqual(await enter(page), controls.workstream.does(f));
    // A TASK takes the place of the link to make one.
    await changed(page, next, but({ tasks: [] }));
    await page.evaluate(() => document.querySelectorAll('details').forEach(el => { el.open = true; }));
    await row(page, f).getByRole('link', { name: 'Follow up' }).focus();
    await changed(page, next, was);
    await expect(count(page)).toBeFocused();
    // Settled or open again, it is another card.
    await start(controls.workstream);
    await changed(page, next, but(settled(f) ? { open: true, response: '' } : { open: false }));
    await expect(count(page)).toBeFocused();
    assert.deepEqual(await enter(page), none);
  }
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
