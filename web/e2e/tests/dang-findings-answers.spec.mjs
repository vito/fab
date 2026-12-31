// What the Findings page in Dang makes of fab's answers: none, bad, late and out
// of turn.
import assert from 'node:assert/strict';
import { again, answered, count, dang, elm, endpoint, expect, hold, many, results, search, seeded, shown, test } from '../dang.mjs';
import { painted } from '../fixtures.mjs';

const alert = page => page.getByRole('alert');
const locked = { status: 500, json: { error: 'database is locked' } };

test('nothing found, and no list at all, are said as Elm says them', async ({ open, fab }) => {
  const page = await open();
  const [finding] = (await seeded(fab)).findings;
  const { response, checked, open: _, ...rest } = finding;
  const answers = {
    'empty': { json: { findings: [], gaps: [] } },
    'only gaps': { json: { findings: [], gaps: ['atlas/export · Round 1 · INCOMPLETE'] } },
    'left-out values': { json: { findings: [rest], gaps: [] } },
    '500': locked,
    '502': { status: 502, body: 'bad gateway' },
    'unreachable': null,
  };
  const said = {};
  for (const [name, answer] of Object.entries(answers)) for (const at of [elm, dang]) {
    await page.route(endpoint, route => answer ? route.fulfill(answer) : route.abort());
    await page.goto(at);
    const says = page.locator('.finding-count, .banner-error .prose').first();
    await says.waitFor();
    const sees = [await says.innerText(), (await page.locator('.finding-count').count()) ? await results(page) : null];
    if (at === elm) said[name] = sees;
    else assert.deepEqual(sees, said[name], name);
  }
  assert.equal(said['500'][0], 'database is locked');
  assert.equal(said['unreachable'][0], 'fab is unreachable');
});

test('an answer that isn’t all findings is an error, and trying again recovers', async ({ open, fab }) => {
  const page = await open();
  const real = await seeded(fab);
  const [finding] = real.findings;
  const long = many(real, 750);
  // The last of a long list, far out of the window.
  const last = over => ({ json: { ...long, findings: [...long.findings.slice(0, -1), { ...finding, ...over }] } });
  const number = text => ({ body: JSON.stringify({ findings: [{ ...finding, first: '@' }], gaps: [] }).replace('"@"', text) });
  const answers = {
    'cut short': { body: '{"findings":[{"ref":' },
    'HTML': { contentType: 'text/html', body: '<!doctype html><p>Sign in</p>' },
    'nothing': { body: '' },
    'null': { body: 'null' },
    'a list': { json: [] },
    'no gaps': { json: { findings: [] } },
    'gaps that aren’t text': { json: { findings: [], gaps: [1] } },
    'no claim': last({ claim: undefined }),
    'no TASKs': last({ tasks: null }),
    'a TASK that isn’t text': last({ tasks: [7] }),
    'open isn’t yes or no': last({ open: 'yes' }),
    'a response that isn’t text': last({ response: 3 }),
    'a round that is text': last({ first: '3' }),
    'half a round': number('1.5'),
    'a negative round': number('-1'),
    'a round no list has': number('12345678901234567890'),
    'a round no number holds': number('1e400'),
  };
  let answer;
  await page.route(endpoint, route => route.fulfill(answer));
  for (const [name, bad] of Object.entries(answers)) {
    answer = bad;
    await page.goto(dang);
    await expect(alert(page), name).toBeVisible();
    await expect(page.locator('.finding, .finding-count'), name).toHaveCount(0);
    await expect(page.locator('.review-history'), name).toHaveAttribute('aria-busy', 'false');
    answer = { json: real };
    await again(page).click();
    await expect(count(page), name).toHaveText('46 matching');
    await expect(alert(page), name).toHaveCount(0);
  }
});

test('all of a long list is there, in Elm’s order', async ({ open, fab }) => {
  const page = await open();
  const json = many(await seeded(fab), 750);
  await page.route(endpoint, route => route.fulfill({ json }));
  await page.goto(elm);
  const want = await results(page);
  await page.goto(dang);
  assert.deepEqual(await results(page), want);
  assert.equal(new Set(want.rows.map(r => r.claim[0])).size, 750);
});

test('text is text, and paths stay paths, whatever is in them', async ({ open, fab }) => {
  const page = await open();
  const bad = `"><img src=x onerror="pwned=1"></div><script>pwned=1</script>&amp;&#x1F600;\u2028 {{x}} \${y} \\`;
  const [finding] = (await seeded(fab)).findings;
  const json = { gaps: [bad], findings: [true, false].map((open, i) => ({
    ...finding, ref: `${bad}${i}`, claim: bad, detail: bad, status: bad, severity: bad, last: bad, response: bad, phase: bad,
    ws: 'a"b/c?d#e&f', suggested: ['x/"y?z#w&v'], tasks: open ? ['x/"y?z#w&v'] : [], open,
  })) };
  await page.route(endpoint, route => route.fulfill({ json }));
  await page.goto(elm);
  const want = await results(page);
  await page.goto(dang);
  assert.deepEqual(await results(page), want);
  assert.equal(want.rows[0].claim[0], bad);
  assert.equal(await page.evaluate(() => window.pwned), undefined);
  await expect(page.locator('#app :is(img, script)')).toHaveCount(0);
  const [task] = await page.locator('.finding a:has(.note-ref)').evaluateAll(all => all.map(a => new URL(a.href)));
  assert.equal(task.pathname, elm);
  assert.equal(new URLSearchParams(task.hash.slice(1)).get('note'), 'x/"y?z#w&v');
});

test('typing goes on while the list comes, fails and comes again', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  await page.goto(dang + '?q=cursor');
  const first = await next();
  await expect(page.getByRole('status')).toHaveText('Loading review history…');
  await search(page).fill('stuck tabs');
  for (const _ of 'tabs') await page.keyboard.press('ArrowLeft');
  await answered(page, first, locked);
  await expect(alert(page)).toBeVisible();
  await page.keyboard.type('i');
  // Enter would search. The button takes the focus, and keeps it.
  await again(page).click();
  const trying = page.getByRole('button', { name: 'Trying again…' });
  await expect(trying).toBeFocused();
  await trying.click({ force: true });
  const second = await next();
  await painted(page);
  assert.equal(next.waiting(), 0, 'one read at a time');
  await search(page).focus();
  await search(page).evaluate(el => el.setSelectionRange(6, 7, 'backward'));
  await answered(page, second, { json: await seeded(fab) });
  await expect(count(page)).toHaveText('46 matching');
  await expect(search(page)).toBeFocused();
  assert.deepEqual(await search(page).evaluate(el => [el.value, el.selectionStart, el.selectionEnd]), ['stuck itabs', 6, 7]);
  await page.keyboard.type('T');
  await expect(search(page)).toHaveValue('stuck Ttabs');
  // What to follow up is what was asked for, not what is typed.
  await expect(page.getByRole('link', { name: 'Back to the current version' })).toHaveAttribute('href', '/findings?scope=&q=cursor');
});

test('trying again by keyboard leaves the focus on the results, unless it moved', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab);
  const failed = async () => {
    await page.goto(dang);
    await answered(page, await next(), locked);
    await again(page).press('Enter');
    return next();
  };
  const second = await failed();
  await answered(page, second, locked);
  await expect(again(page)).toBeFocused();
  await page.keyboard.press('Enter');
  await answered(page, await next(), { json: real });
  await expect(count(page)).toBeFocused();
  // On from there: the first finding, by the coverage above it or not.
  await page.keyboard.press('Tab');
  await expect(page.locator('.finding').first().locator('a.mono')).toBeFocused();
  // To a filter meanwhile, a link, or nothing at all.
  for (const move of [
    () => search(page).focus(),
    () => page.getByRole('link', { name: 'Back to the current version' }).focus(),
    () => page.evaluate(() => document.activeElement.blur()),
  ]) {
    const asked = await failed();
    await move();
    const there = await page.evaluateHandle(() => document.activeElement);
    await answered(page, asked, { json: real });
    await expect(count(page)).toHaveText('46 matching');
    assert(await there.evaluate(el => el === document.activeElement));
  }
});

test('coming back, however often, reads once more after the read there is', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  await page.goto(dang);
  const real = await seeded(fab);
  const some = n => ({ json: { ...real, findings: real.findings.slice(0, n) } });
  // More often than HTTP lets a page read at once.
  const often = async () => {
    for (let i = 0; i < 5; i++) await shown(page);
    await painted(page);
    assert.equal(next.waiting(), 0, 'one read at a time');
  };
  const first = await next();
  await often();
  // It may be from before the reader came back, so it isn't what counts.
  await answered(page, first, some(1));
  await expect(page.getByRole('status')).toHaveText('Loading review history…');
  const second = await next();
  assert.equal(first.request().url(), second.request().url());
  await answered(page, second, some(2));
  await expect(count(page)).toHaveText('2 matching');
  assert.equal(next.waiting(), 0);
  // Nor is a failure of that one, but one of the next is, and can be tried again.
  await shown(page);
  const third = await next();
  await often();
  await answered(page, third, locked);
  await expect(alert(page)).toHaveCount(0);
  await expect(count(page)).toHaveText('2 matching · Checking for changes…');
  await answered(page, await next(), locked);
  await expect(count(page)).toHaveText('2 matching when last read');
  await again(page).click();
  const fifth = await next();
  await often();
  await answered(page, fifth, some(1));
  await expect(page.getByRole('button', { name: 'Trying again…' })).toBeFocused();
  await answered(page, await next(), some(3));
  await expect(count(page)).toHaveText('3 matching');
  await expect(alert(page)).toHaveCount(0);
  assert.equal(next.waiting(), 0);
  // A search that leaves its answer behind.
  await shown(page);
  await next();
  await search(page).fill('second');
  await search(page).press('Enter');
  const asked = await next();
  assert.equal(new URL(asked.request().url()).searchParams.get('q'), 'second');
  await answered(page, asked, some(0));
  await expect(count(page)).toHaveText('No matching structured findings');
});

test('reading again keeps the last list, what is open, selected and in focus', async ({ open, fab }) => {
  const page = await open();
  const next = await hold(page);
  const real = await seeded(fab);
  await page.goto(dang + '?all=1');
  await answered(page, await next(), { json: real });
  const settled = page.locator('.finding.settled').nth(2);
  await page.getByText('Limited coverage').click();
  await settled.locator(':scope > summary').click();
  await settled.locator('.finding-evidence > summary').click();
  const evidence = page.locator('.finding:not(.settled) .finding-evidence > summary').first();
  await evidence.click();
  await search(page).fill('half-typed');
  await evidence.focus();
  await page.evaluate(() => getSelection().selectAllChildren(document.querySelector('.finding-claim')));
  const kept = () => page.evaluate(() => [
    Array.from(document.querySelectorAll('details[open]'), el => el.querySelector('summary').textContent),
    getSelection().toString(), document.activeElement.textContent, document.querySelector('[type=search]').value,
  ]);
  const before = await kept();
  assert.equal(before[0].length, 4);
  await shown(page);
  const failing = await next();
  await expect(count(page)).toHaveText('46 matching · Checking for changes…');
  assert.deepEqual(await kept(), before);
  await answered(page, failing, locked);
  await expect(alert(page)).toContainText('database is locked');
  await expect(count(page)).toHaveText('46 matching when last read');
  assert.deepEqual(await kept(), before);
  await again(page).evaluate(button => button.click());
  await answered(page, await next(), { json: { ...real, findings: real.findings.toReversed() } });
  await expect(count(page)).toHaveText('46 matching');
  await expect(alert(page)).toHaveCount(0);
  // In another order, the same findings are open.
  const open_ = async () => (await kept())[0].toSorted();
  assert.deepEqual(await open_(), before[0].toSorted());
});
