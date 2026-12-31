// What the list of conversations says happened while the owner was away, and
// how he deals with it there: fab-dev/testdata/sidebar_test.go, the morning
// after. Its times are fixed, so the page's clock is too.
import assert from 'node:assert/strict';
import { doubleClick } from '../fixtures.mjs';
import { api, expect, startDraft, test } from '../chat.mjs';

const night = 'Get the map ready', alerts = 'Send tide alerts', style = 'House style', fridays = 'Why do the sync tests', harbour = 'Wake up the harbour', calibrate = 'Calibrate what';
const morning = new Date('2025-06-04T07:40:00Z');

// The seeded page, with its conversations by title.
const open = async (chat, path = '/conversations', set = clock => clock.setFixedTime(morning)) => {
  const { page, getJSON } = chat;
  await set(page.clock);
  const { conversations } = await getJSON(api);
  const id = title => conversations.find(c => c.title.startsWith(title)).id;
  await chat.visit(path);
  await page.locator('.r').first().waitFor();
  const at = title => chat.entry(id(title));
  return {
    id, at,
    go: async title => {
      await at(title).locator('.r-title').click();
      await page.waitForURL('/conversations/' + id(title));
      await expect(at(title)).toHaveClass(/current/);
    },
  };
};
const act = entry => entry.locator('.r-foot .act');
// It says what it does now: the other label is there too, unseen.
const offers = (entry, text) => expect(act(entry)).toHaveText(text, { useInnerText: true });
const dots = entry => entry.locator('.upd .mark');
// With the keyboard: a second click this soon would be a double click.
const press = locator => locator.press('Enter');
const lines = entry => entry.locator('.wlog li');
// As he reads them, without the space between columns.
const reads = (entry, want) => expect.poll(() => lines(entry).evaluateAll(all => all.map(li => li.innerText.trim().replace(/\s+/g, ' ')))).toEqual(want);
const line = (entry, text) => lines(entry).filter({ hasText: text });
const listed = entry => entry.locator('.prop:not(.rest) .name');
const opener = (entry, text) => line(entry, text).locator('.prop-open');
const order = page => page.locator('.chat-list .r').evaluateAll(all => all.map(r => r.dataset.thread));
const pill = (page, name) => page.locator('.chat-filters').getByRole('button', { name });
// With that of everything around it.
const opacity = locator => locator.evaluate(el => {
  let o = 1;
  for (; el; el = el.parentElement) o *= getComputedStyle(el).opacity;
  return o;
});
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test.describe('the morning after', () => {
  test.use({ demo: { seed: 'sidebar', manual: true, held: true } });

  test('a long night is a line for each update, in order', async ({ chat }) => {
    const { page, shot } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, id } = await open(chat);
    const entry = at(night);
    await expect(page.locator(`[data-thread="${id(night)}"]`)).toHaveCount(1);
    await reads(entry, [
      '22:11 Keep going switched on', '22:41 offline/survey done', '22:58 offline/tiles question', '00:02 offline/tiles repair limit',
      '00:31 offline/tiles merged', '01:12 offline/storage merged', '01:50 offline/sync step stuck', '02:20 offline/sync review passed',
      '02:45 offline/sync merged', '03:41 charts/zoom merged 03:20', '04:10 offline/battery question', '04:50 offline/battery to merge',
      '05:12 offline/battery no change', '05:35 offline/onboarding to merge', '05:36 tidepool/field-trial to review', '05:41 offline/onboarding no change',
      '06:20 offline/recorder question', '06:48 offline/trial question', '07:05 offline/onboarding no change', '07:31 charts/labels done',
      '07:32 offline/limits to review', 'now offline/recorder running', 'now offline/trial in review',
    ]);
    // Each dot is an update, and Dismiss counts them.
    await expect(dots(entry)).toHaveCount(19);
    await offers(entry, 'Dismiss 19 updates');
    await expect(act(entry)).toHaveAccessibleName(/^Dismiss 19 updates: Get the map ready/);
    await expect(entry.getByLabel('Keep going is on')).toBeVisible();
    await expect(entry.locator('.still .end')).toHaveText(['to merge', 'to merge']);
    await expect(chat.archive).toHaveText('Archived1 new · 2');

    // A line opens its update, and the name in it the workstream.
    await line(entry, 'merged 03:20').locator('.go').click();
    await page.waitForURL(`/conversations/${id(night)}?turn=11`);
    await expect(page.locator(`[id="turn-${id(night)}-11"]`)).toBeInViewport();
    await shot('night');
    const { x, y } = await line(entry, '05:12').boundingBox();
    await page.mouse.click(x + 14, y + 12); // its time, as anywhere on the line
    await page.waitForURL(`/conversations/${id(night)}?turn=14`);
    await line(entry, 'merged 03:20').getByRole('link', { name: 'Workstream /tidepool/charts/zoom' }).click();
    await page.waitForURL('/ws/tidepool/charts/zoom');
    await page.goBack();
    await line(entry, /recorderrunning/).locator('.go').click();
    await page.waitForURL('/ws/tidepool/offline/recorder');
  });

  // The page's clock ticks every ten seconds, so news can be ahead of it.
  test('what goes on stays last, whatever the page’s clock says', async ({ chat }) => {
    const { page } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at } = await open(chat, undefined, clock => clock.install({ time: new Date('2025-06-04T07:20:00Z') }));
    const entry = at(night), active = entry.getByTitle(/^Last active/);
    const end = ['07:31 charts/labels done', '07:32 offline/limits to review', 'now offline/recorder running', 'now offline/trial in review'];
    const last = async () => (await lines(entry).allInnerTexts()).slice(-4).map(s => s.trim().replace(/\s+/g, ' '));
    await expect(lines(entry)).toHaveCount(23);
    await page.clock.pauseAt(new Date('2025-06-04T07:30:55Z'));
    await page.clock.runFor(50); // to draw what that ticked
    assert.deepEqual(await last(), end);
    for (let tick = 0; tick < 10; tick++) {
      await page.clock.runFor(10_000);
      assert.deepEqual(await last(), end, `after tick ${tick + 1}`);
    }
    // It did tick, past both.
    await expect(active).not.toHaveText('8m');
    await page.clock.runFor('07:30');
    await expect(active).toHaveText('8m');
    assert.deepEqual(await last(), end);
  });

  test('updates, proposals and work share one timeline', async ({ chat }) => {
    await chat.page.setViewportSize({ width: 1440, height: 900 });
    const { at, id } = await open(chat);
    // One workstream has a line for each thing that happened to it.
    await reads(at(harbour), [
      '11:08 legend-review to review', '14:54 bounded-resampling to review',
      '15:08 harbour repair limit', '15:39 harbour review passed', '15:41 harbour merged', '15:42 harbour-spacing to review',
    ]);
    await expect(dots(at(harbour))).toHaveCount(3);
    await offers(at(harbour), 'Dismiss 3 updates');
    // A wait for the merge that a push ended is history, not advice.
    await reads(at(fridays), ['21:30 sync/clock review passed', '23:45 sync/retries merged', '06:12 sync/clock PR changed']);
    await expect(at(fridays).locator('.r-need')).toContainText('Needs your answer. Someone else pushed to the pull request.');
    await reads(at(alerts), ['23:10 tidepool/alerts step stuck', '00:40 tidepool/alerts review passed', '01:55 tidepool/alerts no change', '05:05 tidepool/alerts merged']);

    // One turn over two things is one update. What would read the same has
    // its folder too, and every full path is there to be found.
    await reads(at(calibrate), [
      '20:14 stations/…/drift merged 19:50', 'buoys/…/drift to merge',
      '20:40 interpolate-gaps-between-readings PR closed', 'now interpolate-gaps-between-readings running',
    ]);
    await expect(dots(at(calibrate))).toHaveCount(2);
    await offers(at(calibrate), 'Dismiss 2 updates');
    await expect(line(at(calibrate), 'buoys').locator('.go')).toHaveAccessibleName('/tidepool/buoys/calibration/drift, to merge: open the same update');
    await expect(line(at(calibrate), 'PR closed').getByRole('link', { name: 'Workstream /tidepool/observations/interpolate-gaps-between-readings' })).toBeVisible();

    // A chief that stopped is not one that finished, nor told of anything.
    const old = at('Move the old station list'), names = at('Check the spelling');
    await reads(old, ['02:30 stations/export to merge', '03:15 The chief stopped']);
    await expect(old.locator('.is-stopped .go')).toHaveAccessibleName('The chief stopped: its turn failed, on /tidepool/stations/export: open this update');
    await expect(old.locator('.is-stopped .go')).toHaveAttribute('href', `/conversations/${id('Move the old station list')}?turn=3`);
    await expect(old.locator('.r-need')).toContainText('Stopped. The chief’s last turn failed.');
    await reads(names, ['01:20 The chief stopped', '01:20 tidepool/names done']);
    await expect(names.locator('.is-stopped .go')).toHaveAccessibleName(/^The chief stopped: its turn was interrupted, on /);
    await expect(names.locator('.r-need')).toContainText('Stopped. The chief was interrupted.');
    await offers(names, 'Dismiss 1 update');
    const colour = mark => mark.evaluate(el => getComputedStyle(el).backgroundColor);
    assert.notEqual(await colour(dots(old).nth(1)), await colour(dots(old).nth(0)));
    // Quiet, or stated: never both.
    await expect(at(style).locator('.stack > *')).toHaveClass(['plain']);
    await expect(at(style).locator('.plain svg')).toHaveAttribute('aria-hidden', 'true');
    await expect(old.locator('.plain')).toHaveCount(0);
  });

  test('proposals have lines of their own, whatever else there is', async ({ chat }) => {
    const { at } = await open(chat);
    for (const [title, names, more] of [
      [style, [], 0],
      ['Plan the field trial', ['trial/invite'], 0],
      ['Split the station', ['station/header', 'station/tides', 'station/photos', 'station/history'], 0],
      ['What would a winter', ['winter/ice', 'winter/battery', 'winter/hours'], 2],
      ['Everything we could', ['season/theme-10', 'season/theme-11', 'season/theme-12'], 9],
      // From before their time was kept: none is made up.
      ['Draw every chart', ['render-section', 'chart-sections', 'on-error'], 0],
    ]) {
      const entry = at(title);
      await expect(act(entry)).toHaveCount(0);
      await expect(listed(entry)).toHaveText(names);
      await expect(entry.locator('.mark')).toHaveCount(names.length + (more ? 1 : 0));
      if (more) await expect(lines(entry).last()).toHaveText(`${more} more to review`);
    }
    await expect(at('Everything we could').locator('time')).toHaveText(['2d', '2d', '2d']);
    await expect(at('Draw every chart').locator('time:visible')).toHaveCount(0);
    // Two lines of title, and nothing over the edge.
    const title = at('Everything we could').locator('.r-title');
    const [height, line] = await title.evaluate(el => [el.clientHeight, parseFloat(getComputedStyle(el).lineHeight)]);
    assert(Math.abs(height - 2 * line) < 2, `${height} / ${line}`);
  });

  test('Dismiss dims in place with Undo, and shrinks on the way out', async ({ chat }) => {
    const { page, posts, reload, shot } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, go, id } = await open(chat);
    const entry = at(night), before = await order(page), url = page.url();
    const active = await entry.locator('.r-when').innerText();
    await act(entry).scrollIntoViewIfNeeded();
    const boxes = () => entry.evaluate(r => [r, ...r.querySelectorAll('.r-title, .wlog li, .act')].map(el => JSON.stringify(el.getBoundingClientRect())));
    const place = await boxes();
    await expect(pill(page, 'updated')).toHaveText('9 updated');
    // Pointing at it shows what it would clear.
    const proposed = line(entry, 'limits').locator('.end');
    const cleared = [line(entry, 'survey').locator('.end'), line(entry, '04:50').locator('.end'), line(entry, /recorderrunning/).locator('.end')];
    await act(entry).hover();
    for (const end of cleared) assert.equal(await opacity(end), .62);
    assert.equal(await opacity(proposed), 1);
    await act(entry).click();
    await offers(entry, 'Undo');
    await expect(act(entry)).toBeFocused();
    await expect(act(entry)).toHaveAccessibleName(/^Undo dismissing: Get the map/);
    await expect(entry.getByRole('status')).toHaveText('Dismissed');
    await expect(pill(page, 'updated')).toHaveText('8 updated');
    // Everything is where it was, so a second click undoes.
    assert.deepEqual(await boxes(), place);
    await expect(dots(entry)).toHaveCount(19);
    // What waits on him isn't dimmed.
    assert.equal(await opacity(proposed), 1);
    assert.equal(await opacity(entry.locator('.r-title')), 1);
    assert.equal(await opacity(entry.locator('.lane .icon').first()), 1);
    for (const end of cleared) assert.equal(await opacity(end), .5);
    await shot('dismissed');
    await press(act(entry));
    await offers(entry, 'Dismiss 19 updates');
    await expect(entry).not.toHaveClass(/cleared/);
    await expect(pill(page, 'updated')).toHaveText('9 updated');
    assert.deepEqual(posts, ['/dismiss', '/undo'].map(end => `${api}/${id(night)}/updates${end}`));

    await press(act(entry));
    await offers(entry, 'Undo');
    await go(style);
    await expect(act(entry)).toHaveCount(0);
    await reads(entry, ['05:36 tidepool/field-trial to review', '07:32 offline/limits to review']);
    await expect(entry.getByLabel('Keep going is on')).toBeVisible();
    await shot('shrunk');
    await reload();
    await reads(entry, ['05:36 tidepool/field-trial to review', '07:32 offline/limits to review']);
    await expect(act(entry)).toHaveCount(0);
    // Not activity, and nothing else of it changed.
    assert.deepEqual(await order(page), before);
    await expect(entry.locator('.r-when')).toHaveText(active);
    assert.notEqual(page.url(), url);
    assert.equal(posts.length, 3);
    const { conversations } = await chat.getJSON(api);
    const now = conversations.find(c => c.id === id(night));
    assert.deepEqual([now.keepGoing, now.pinned, now.pending], [true, true, 2]);
  });

  test('what needs him and other news stand side by side', async ({ chat }) => {
    const { page, reload, shot } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, go } = await open(chat);
    const entry = at('Make the station'), need = entry.locator('.r-need');
    await expect(need).toHaveText('Needs your answer. The build failed twice on the same test. Try again?');
    // What asks was no update, so nothing counts it.
    await reads(entry, ['16:30 search/typos question', '04:22 search/accents merged']);
    await expect(dots(entry)).toHaveCount(1);
    await offers(entry, 'Dismiss 1 update');
    await entry.scrollIntoViewIfNeeded();
    await shot('need-and-news');

    await act(entry).click();
    await offers(entry, 'Undo');
    await expect(need).toContainText('Try again?');
    assert.equal(await opacity(need), 1);
    assert(await opacity(line(entry, 'accents').locator('.end')) < 1);
    await go(style);
    for (const again of [() => {}, reload]) {
      await again();
      await expect(need).toHaveText('Needs your answer');
      await expect(entry.getByRole('img', { name: 'Needs your answer' })).toBeVisible();
      await expect(lines(entry)).toHaveCount(0);
      await expect(act(entry)).toHaveCount(0);
    }
  });

  test('a dismissal on its way, one that fails, and a second click', async ({ chat }) => {
    const { page, posts, holdRequest, getJSON } = chat;
    const { at, go, id } = await open(chat);
    const entry = at(alerts);
    let held = await holdRequest('**/updates/dismiss');
    await act(entry).click();
    let route = await held.held;
    await offers(entry, 'Undo');
    // A list read before it was saved doesn't bring it back.
    await page.evaluate(() => window.feed.dispatchEvent(new Event('open')));
    await go(style);
    await expect(act(entry)).toHaveCount(0);
    await route.fulfill({ status: 503, json: { error: 'The disk is full' } });
    await expect(entry.getByRole('alert')).toHaveText('Not dismissed: The disk is full');
    await offers(entry, 'Dismiss 4 updates');

    // Undone before it arrived: nothing is dismissed.
    held = await holdRequest('**/updates/dismiss');
    await press(act(entry));
    route = await held.held;
    await expect(entry.getByRole('alert')).toHaveCount(0);
    await press(act(entry));
    await offers(entry, 'Dismiss 4 updates');
    await expect.poll(() => posts.at(-1)).toMatch(/undo$/);
    await route.continue();
    await expect(act(entry)).toHaveAttribute('aria-disabled', 'false');
    await page.reload();
    await offers(entry, 'Dismiss 4 updates');
    const sidebar = (await getJSON(api)).conversations.find(c => c.id === id(alerts)).sidebar;
    assert.equal(sidebar.updates.length, 4);

    // A double click dismisses, though Undo is under the second one.
    await act(entry).scrollIntoViewIfNeeded();
    const box = await act(entry).boundingBox();
    await doubleClick(page, { x: box.x + box.width / 2, y: box.y + box.height / 2 }, () => offers(entry, 'Undo'));
    await offers(entry, 'Undo');
    assert.match(posts.at(-1), /dismiss$/);
  });

  test('another tab follows, and cannot undo what it did not dismiss', async ({ chat, browser }) => {
    const { at, id } = await open(chat);
    const other = await browser.newPage({ baseURL: new URL(chat.page.url()).origin });
    await other.clock.setFixedTime(morning);
    await other.goto('/conversations');
    const there = other.locator(`.r[data-thread="${id(alerts)}"]`);
    await offers(there, 'Dismiss 4 updates');
    await act(at(alerts)).click();
    await expect(there).toHaveClass(/cleared/);
    await expect(there.locator('.r-foot .act')).toHaveCount(0);
    await expect(dots(there)).toHaveCount(4); // still where they were
    // A tab that hadn't heard dismisses the same again: Undo in the first
    // takes back only its own.
    const c = (await chat.getJSON(api)).conversations.find(c => c.id === id(night)).sidebar.through;
    await act(at(night)).click();
    await offers(at(night), 'Undo');
    await chat.postJSON(`${api}/${id(night)}/updates/dismiss`, { key: 'stale-tab', ...c });
    await press(act(at(night)));
    await expect.poll(async () => (await chat.getJSON(api)).conversations.find(c => c.id === id(night)).sidebar.updates ?? null).toBeNull();
    await other.context().close();
  });

  test('the counts filter the list, and open nothing', async ({ chat }) => {
    const { page, box, posts } = chat;
    const { at, go, id } = await open(chat);
    await go(alerts);
    await box.fill('Half a thought');
    const url = page.url(), need = pill(page, 'need'), updated = pill(page, 'updated');
    await expect(need).toHaveText('4 need you');
    await need.click();
    await expect(need).toHaveAttribute('aria-pressed', 'true');
    assert.deepEqual((await order(page)).sort(), [fridays, 'Move the old station list', 'Check the spelling', 'Make the station'].map(id).sort());
    await expect(updated).toHaveText('9 updated');
    await updated.click();
    await expect(need).toHaveAttribute('aria-pressed', 'false');
    assert.equal((await order(page)).length, 9);
    // What he dismisses stays until he goes elsewhere.
    await act(at(alerts)).click();
    await expect(updated).toHaveText('8 updated');
    await expect(at(alerts)).toBeVisible();
    await updated.press('Enter');
    await expect(at(style)).toBeVisible();
    assert.equal(page.url(), url);
    await expect(box).toHaveValue('Half a thought');
    // Nothing left to show: the filter goes.
    await updated.press('Enter');
    for (const title of [night, fridays, harbour, calibrate, 'Move the old', 'Check the', 'Make the station', 'Tidy the']) await press(act(at(title)));
    await go(alerts);
    await go(night);
    await expect(updated).toHaveCount(0);
    await expect(at(style)).toBeVisible();
    await expect(need).toHaveText('4 need you'); // dismissing answers nothing
    assert(posts.every(p => p.endsWith('/updates/dismiss')));
  });

  test('the menu: by keyboard, in place, one at a time', async ({ chat }) => {
    const { page, button, box, reload } = chat;
    const { at, go, id } = await open(chat);
    await go(style);
    const entry = at(alerts), more = entry.locator('.r-more'), menu = page.getByRole('menu'), focus = page.locator(':focus');
    await entry.locator('.r-title').focus();
    await page.keyboard.press('Tab');
    await expect(more).toBeFocused();
    await expect(more).toHaveCSS('opacity', '1');
    await expect(more).toHaveAccessibleName('More: ' + (await entry.locator('.r-title').innerText()));
    await page.keyboard.press('Enter');
    await expect(menu.getByRole('menuitem')).toHaveText(['Dismiss 4 updates', 'Pin', 'Archive']);
    await expect(focus).toHaveText('Dismiss 4 updates');
    await page.keyboard.press('ArrowUp');
    await expect(focus).toHaveText('Archive');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('ArrowDown');
    await expect(focus).toHaveText('Pin');
    await page.keyboard.press('Escape');
    await expect(menu).toHaveCount(0);
    await expect(more).toBeFocused();
    // A click elsewhere closes it, and does nothing more.
    const url = page.url();
    await more.click();
    await menu.waitFor();
    await at(fridays).locator('.r-title').click({ position: { x: 5, y: 5 }, force: true });
    await expect(menu).toHaveCount(0);
    assert.equal(page.url(), url);

    // Pinned, it moves up and keeps the focus. A draft shows at the edge.
    await more.press('Enter');
    await expect(focus).toHaveText('Dismiss 4 updates');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect.poll(async () => (await order(page)).indexOf(id(alerts))).toBeLessThan(3);
    await expect(more).toBeFocused();
    await offers(entry, 'Dismiss 4 updates');
    await go(alerts);
    await box.fill('Tell the harbour master');
    await go(style);
    await expect(entry.getByLabel('Unsent draft')).toBeVisible();
    await expect(entry.locator('.r-title')).toHaveAccessibleDescription(/Unsent draft/);
    await chat.organize(id(alerts), 'Archive');
    await expect(entry).toHaveCount(0);
    await expect(chat.archive).toHaveText('Archived2 new · 3');
    await chat.archive.click();
    await offers(entry, 'Dismiss 4 updates');
    await chat.organize(id(alerts), 'Dismiss 4 updates');
    await offers(entry, 'Undo');
    await chat.organize(id(alerts), 'Restore');
    await reload();
    await expect(act(entry)).toHaveCount(0);
    await expect(entry.getByLabel('Unsent draft')).toBeVisible();
    await go(alerts);
    await expect(box).toHaveValue('Tell the harbour master');
    await expect(button('Send')).toBeEnabled();
  });

  test('nothing moves under the pointer', async ({ chat }) => {
    const { page, posts } = chat;
    await page.setViewportSize({ width: 1280, height: 1400 });
    const { at, id } = await open(chat);
    for (const title of [style, night, 'Everything we could', harbour]) {
      const entry = at(title);
      await entry.scrollIntoViewIfNeeded();
      await page.mouse.move(900, 400);
      const boxes = () => entry.evaluate(r => [r, ...r.querySelectorAll('.r-title, .r-end, .lane, .r-foot, .wlog li')].map(el => JSON.stringify(el.getBoundingClientRect())));
      const before = await boxes();
      await expect(entry.locator('.r-more')).toHaveCSS('opacity', '0');
      await entry.locator('.r-title').hover();
      await expect(entry.locator('.r-more')).toHaveCSS('opacity', '1');
      await expect(entry.locator('.r-when')).toHaveCSS('opacity', '0');
      assert.deepEqual(await boxes(), before);
      if (await act(entry).count()) await act(entry).hover();
      assert.deepEqual(await boxes(), before);
    }
    // A double click on the title only opens it.
    await at(style).scrollIntoViewIfNeeded();
    const { x, y } = await at(style).locator('.r-title').boundingBox();
    await doubleClick(page, { x: x + 20, y: y + 8 }, () => page.waitForURL('/conversations/' + id(style)));
    assert.deepEqual(posts, []);
    await expect(page.getByRole('menu')).toHaveCount(0);
  });

  for (const [name, width, height] of [['wide', 1440, 900], ['narrow', 1000, 800], ['phone', 375, 800]]) {
    test(`a proposal opens from another conversation, ${name}`, async ({ chat }) => {
      const { page, posts, draftCard, box, shot } = chat;
      await page.setViewportSize({ width, height });
      const { at, go, id } = await open(chat);
      await go(style);
      await box.fill('Not ready');
      if (width < 800) await page.locator('.chat-back').click();
      // Not the newest, which its conversation would open by itself.
      await line(at('Split the station'), 'tides').click();
      await page.waitForURL('/conversations/' + id('Split the station'));
      await expect(draftCard('tidepool/station/tides')).toBeVisible();
      await expect(draftCard('tidepool/station/history')).toHaveCount(0);
      if (width >= 800) await expect(page.locator('.chat-list')).toBeVisible();
      assert(await fits(page));
      await shot('proposal-' + name);
      if (width > 1200) {
        // Another in the same conversation, then all of a longer list.
        await line(at('Split the station'), 'header').click();
        await expect(draftCard('tidepool/station/header')).toBeVisible();
        await line(at('Everything we could'), '9 more to review').click();
        await expect(page.locator('.review-row')).toHaveCount(12);
      }
      assert.deepEqual(posts, []);
    });
  }

  test('a proposal leaves its line when it is decided', async ({ chat }) => {
    const { page, button, acceptStart, draftCard, panel, getJSON, postJSON, noteText } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, id } = await open(chat);
    const entry = at('Split the station');
    // Opened with the keyboard, a proposal takes the focus. The page's fixed
    // clock can put that well after it is drawn: wait for it, or it takes the
    // next key too.
    const look = async name => {
      await press(opener(entry, name));
      await expect(draftCard('tidepool/station/' + name).locator('.draft-scroll')).toBeFocused();
    };
    await look('tides');
    // An unsaved edit survives looking at another.
    await button('Edit').click();
    await noteText.fill('Tides first\n\nThen the rest.');
    await look('photos');
    await look('tides');
    await expect(noteText).toHaveValue('Tides first\n\nThen the rest.');
    await button('Discard edits').click();

    // Accepting starts nothing. Starting does, and takes its place.
    await button('Accept').click();
    await expect(listed(entry)).toHaveText(['station/header', 'station/photos', 'station/history']);
    await expect(lines(entry)).toHaveCount(3);
    await look('photos');
    await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Try again shortly' } }), { times: 1 });
    await acceptStart.click();
    await panel.getByText('Start failed: Try again shortly').waitFor();
    await expect(listed(entry)).toHaveText(['station/header', 'station/history']);
    await expect(entry.locator('.wlog li.work')).toHaveCount(0);
    await button('Retry Start').click();
    await expect(entry.locator('.wlog li.work')).toHaveText(/^now.*photos.*running$/);
    await expect(lines(entry).last()).toHaveClass(/work/); // after what waits
    await expect(dots(entry)).toHaveCount(0); // his own doing is no update
    await expect(listed(entry)).toHaveText(['station/header', 'station/history']);

    // Dismissed by him, or withdrawn by the chief.
    await look('header');
    await panel.getByRole('button', { name: 'Dismiss', exact: true }).click();
    await expect(listed(entry)).toHaveText(['station/history']);
    const path = `${api}/${id('Split the station')}/proposals`;
    const history = (await getJSON(path)).find(p => p.note.id.endsWith('/history'));
    await postJSON(`${api}/${id('Split the station')}/messages`, { text: 'Is history still worth it?' });
    await postJSON(path + '/withdraw', { turn: 2, note: { id: history.note.id }, version: history.version, reason: 'No longer needed' },
      { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' });
    await expect(listed(entry)).toHaveCount(0);

    // A new version isn't a second line.
    const review = id('Plan the field trial');
    const [invite] = await getJSON(`${api}/${review}/proposals`);
    await postJSON(`${api}/${review}/proposals/edit`, { version: invite.version, note: { id: invite.note.id, kind: 'TASK', text: 'Invite them all', labels: startDraft.labels } });
    await expect(listed(at('Plan the field trial'))).toHaveText(['trial/invite']);
    await expect(at('Plan the field trial').locator('time')).toHaveText('17:20'); // the owner's edit isn't the chief's
  });

  test('on a phone the list and the thread take turns', async ({ chat, browser, fab, screens }) => {
    const { getJSON } = chat;
    const id = (await getJSON(api)).conversations.find(c => c.title.startsWith(night)).id;
    const page = await browser.newPage({ baseURL: fab, viewport: { width: 375, height: 800 }, isMobile: true, hasTouch: true });
    page.setDefaultTimeout(10000);
    await page.clock.setFixedTime(morning);
    await page.goto('/conversations');
    const entry = page.locator(`.r[data-thread="${id}"]`), composer = page.locator('.chat-composer');
    await entry.waitFor();
    await expect(composer).toBeHidden();
    for (const width of [320, 375]) {
      await page.setViewportSize({ width, height: 800 });
      assert(await fits(page), String(width));
      // Beside the time, both there at once.
      const time = await entry.locator('.r-when').boundingBox(), more = await entry.locator('.r-more').boundingBox();
      assert(time.x + time.width <= more.x + 1 && more.width >= 44 && more.height >= 44);
      await expect(entry.locator('.r-more')).toHaveCSS('opacity', '1');
      assert((await act(entry).boundingBox()).height >= 44);
      const [field, card] = [await page.locator('.chat-query').boundingBox(), await entry.boundingBox()];
      assert(Math.abs(field.x - card.x) < 1 && Math.abs(field.width - card.width) < 1, String(width));
      // Every outcome is whole, and what tells names apart; a folder that
      // doesn't isn't worth cutting a name for.
      const cut = await page.locator('.wlog .end').evaluateAll(all => all.filter(el => el.scrollWidth > el.clientWidth || el.getBoundingClientRect().right > el.closest('.r').getBoundingClientRect().right).map(el => el.innerText));
      assert.deepEqual(cut, []);
      await expect(entry.locator('.dir').first()).toBeVisible({ visible: width > 320 });
      await page.screenshot({ path: `${screens}/phone-${width}.png` });
    }
    // A line and the name in it are two places to tap.
    await line(entry, 'merged 03:20').scrollIntoViewIfNeeded();
    const top = () => page.evaluate(() => scrollY), was = await top();
    await line(entry, 'merged 03:20').locator('.end').tap();
    await page.waitForURL(`/conversations/${id}?turn=11`);
    await expect(composer).toBeVisible();
    await page.goBack();
    await expect.poll(top).toBe(was);
    await line(entry, 'merged 03:20').locator('.name').tap();
    await page.waitForURL('/ws/tidepool/charts/zoom');
    await page.goBack();
    await expect.poll(top).toBe(was);
    await entry.locator('.r-more').tap();
    const menu = await page.getByRole('menu').boundingBox();
    assert(menu.x >= 0 && menu.x + menu.width <= 375);
    await page.touchscreen.tap(20, 790);
    await expect(page.getByRole('menu')).toHaveCount(0);
    assert.equal(new URL(page.url()).pathname, '/conversations');
    await act(entry).tap();
    await offers(entry, 'Undo');
    await press(act(entry));
    await offers(entry, 'Dismiss 19 updates');
    await entry.locator('.r-title').tap();
    await expect(composer).toBeVisible();
    await expect(entry).toBeHidden();
    await page.locator('.chat-back').tap();
    await expect(entry).toBeVisible();
    await expect(composer).toBeHidden();
    // The list is where he left it, by the arrow as by Back.
    const last = page.locator('.r').last();
    await last.scrollIntoViewIfNeeded();
    const left = await top();
    assert(left > 0);
    for (const back of [() => page.locator('.chat-back').tap(), () => page.goBack()]) {
      await last.locator('.r-title').tap();
      await expect(composer).toBeVisible();
      await expect.poll(top).toBe(0);
      await back();
      await expect(last).toBeInViewport();
      await expect.poll(top).toBe(left);
    }
    // Going to Conversations again starts at the top.
    await page.getByRole('link', { name: 'Conversations', exact: true }).tap();
    await expect.poll(top).toBe(0);
    await page.getByRole('link', { name: 'New', exact: true }).tap();
    await expect(composer).toBeVisible();
    assert(await fits(page));
    await page.context().close();
  });

  test('text stands out from each row, light and dark', async ({ chat }) => {
    const { page, shot } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, go } = await open(chat);
    await go(alerts);
    await page.addStyleTag({ content: '* { transition: none !important }' });
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.mouse.move(900, 400);
      const low = await page.evaluate(() => {
        const ctx = Object.assign(document.createElement('canvas'), { width: 1, height: 1 }).getContext('2d', { willReadFrequently: true });
        // What a stack of colours comes to, painted over each other.
        const paint = colors => {
          ctx.clearRect(0, 0, 1, 1);
          for (const c of colors) { ctx.fillStyle = c; ctx.fillRect(0, 0, 1, 1); }
          return [...ctx.getImageData(0, 0, 1, 1).data].slice(0, 3);
        };
        const light = rgb => rgb.map(v => v / 255).map(v => v <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4)
          .reduce((sum, v, i) => sum + v * [.2126, .7152, .0722][i], 0);
        const against = (el, colour) => {
          const behind = [];
          for (let p = el; p; p = p.parentElement) behind.unshift(getComputedStyle(p).backgroundColor);
          const [a, b] = [light(paint(behind)), light(paint([...behind, colour]))].sort((a, b) => b - a);
          return (a + .05) / (b + .05);
        };
        const out = [];
        for (const li of document.querySelectorAll('.wlog li:first-child')) {
          const ratio = against(li, getComputedStyle(li, '::before').backgroundColor);
          if (ratio < 3) out.push(`${ratio.toFixed(2)} line`);
        }
        const walk = document.createTreeWalker(document.querySelector('.chat-index'), NodeFilter.SHOW_TEXT);
        while (walk.nextNode()) {
          const el = walk.currentNode.parentElement;
          if (!walk.currentNode.data.trim() || !el.checkVisibility({ opacityProperty: true, visibilityProperty: true })) continue;
          const ratio = against(el, getComputedStyle(el).color);
          if (ratio < 4.5) out.push(`${ratio.toFixed(2)} ${el.className || el.tagName}: ${walk.currentNode.data.slice(0, 30)}`);
        }
        return out;
      });
      assert.deepEqual(low, [], colorScheme);
      await shot('sidebar-' + colorScheme);
    }
  });

  test('each conversation has one unbroken line, from its first icon to its last', async ({ chat, browser, fab }) => {
    const page = await browser.newPage({ baseURL: fab, viewport: { width: 1440, height: 2800 }, deviceScaleFactor: 2 });
    await page.clock.setFixedTime(morning);
    for (const colorScheme of ['dark', 'light']) {
      await page.emulateMedia({ colorScheme });
      await page.goto('/conversations');
      await page.locator('.r').first().waitFor();
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await page.evaluate(() => document.fonts.ready);
      const look = async () => page.evaluate(async png => {
        const img = new Image();
        img.src = 'data:image/png;base64,' + png;
        await img.decode();
        const c = Object.assign(document.createElement('canvas'), { width: img.width, height: img.height }).getContext('2d');
        c.drawImage(img, 0, 0);
        const at = (x, y) => [...c.getImageData(x, y, 1, 1).data].join();
        const out = [];
        let rails = 0;
        for (const r of document.querySelectorAll('.r')) {
          const b = r.getBoundingClientRect(), x = Math.round((b.left + 18) * 2), name = r.innerText.slice(0, 20);
          if (b.bottom > document.querySelector('.chat-list').getBoundingClientRect().bottom) continue;
          // Within an icon or a ring the line needn't show.
          const marks = [...r.querySelectorAll('.stack > span, .mark')].map(m => {
            const box = m.getBoundingClientRect();
            return { y: box.top + box.height / 2, x: box.left + box.width / 2 - b.left, inside: !m.matches('.mark') || m.closest('.rest') ? 7.5 : m.closest('.work') ? 3 : 1 };
          });
          for (const m of marks) if (Math.abs(m.x - 18) > .6) out.push([name, 'off centre', m.x]);
          const back = at((b.left + 4) * 2, (b.top + b.height / 2) * 2);
          const empty = y => at(x - 1, Math.round(y * 2)) === back && at(x, Math.round(y * 2)) === back;
          for (let y = marks[0].y; y <= marks.at(-1).y; y += .5) {
            if (empty(y) && !marks.some(m => Math.abs(m.y - y) <= m.inside)) out.push([name, 'gap', y - b.top]);
          }
          for (let y = b.top + 1; y < marks[0].y - 10; y++) if (!empty(y)) out.push([name, 'above', y - b.top]);
          for (let y = marks.at(-1).y + 10; y < b.bottom - 1; y++) if (!empty(y)) out.push([name, 'below', y - b.top]);
          if (marks.length > 1) rails++;
        }
        return { rails, out };
      }, (await page.screenshot({ animations: 'disabled' })).toString('base64'));
      const { rails, out } = await look();
      assert(rails >= 9, String(rails));
      assert.deepEqual(out, [], colorScheme);
      // It would notice: a halo around each mark is a gap.
      await page.addStyleTag({ content: '.mark { box-shadow: 0 0 0 4px var(--row); }' });
      assert((await look()).out.some(([, what]) => what === 'gap'));
    }
    await page.context().close();
  });

  for (const bars of ['classic', 'overlay']) {
    test(`rows end where the search field does, with ${bars} scrollbars`, async ({ playwright, fab, chat }) => {
      const { id } = await open(chat);
      const browser = await playwright.chromium.launch(bars === 'classic' ? { ignoreDefaultArgs: ['--hide-scrollbars'] } : {});
      const page = await browser.newPage({ baseURL: fab, viewport: { width: 1440, height: 800 } });
      await page.clock.setFixedTime(morning);
      await page.goto('/conversations/' + id(harbour));
      const entry = page.locator(`.r[data-thread="${id(harbour)}"]`);
      for (const [width, panel] of [[1440, true], [1440], [1920], [1200], [1000], [840]]) {
        await page.setViewportSize({ width, height: 800 });
        // Opening the conversation showed its newest proposal beside it.
        const reader = page.locator('.review');
        if (panel) await expect(reader).toBeVisible();
        await entry.hover();
        await entry.locator('.act').focus();
        const g = await page.evaluate(() => {
          const box = s => document.querySelector(s).getBoundingClientRect(), list = document.querySelector('.chat-list');
          const row = document.querySelector('.r.current'), inside = s => Math.max(...[...document.querySelectorAll(s)].map(el => el.getBoundingClientRect().right));
          const bar = list.offsetWidth - list.clientWidth;
          return {
            search: [box('.chat-query').left, box('.chat-query').right], rows: [...document.querySelectorAll('.r')].map(r => r.getBoundingClientRect()).map(b => [b.left, b.right]),
            bar, from: box('.chat-list').right - bar, edge: box('.chat-index').right, sideways: list.scrollWidth - list.clientWidth, inside: inside('.r :is(.r-more, .act, .end)'), row: row.getBoundingClientRect().right,
          };
        });
        const about = `${width}: ${JSON.stringify(g)}`;
        for (const [left, right] of g.rows) assert(Math.abs(left - g.search[0]) < .5 && Math.abs(right - g.search[1]) < .5, about);
        if (width === 1440 || width === 1920) assert.equal(g.search[1] - g.search[0], 303, about);
        assert(bars === 'classic' ? g.bar > 0 : g.bar === 0, about);
        assert(g.from - g.row >= (g.bar ? 4 : 5) && g.from + g.bar <= g.edge && g.inside <= g.row && g.sideways <= 0, about);
      }
      await browser.close();
    });
  }

  test('Tab goes through a timeline as he reads it', async ({ chat }) => {
    const { page } = chat;
    const { at, id } = await open(chat);
    await at(harbour).locator('.r-title').focus();
    const names = [];
    for (let i = 0; i < 12; i++) {
      names.push(await page.evaluate(() => document.activeElement.getAttribute('aria-label') ?? document.activeElement.innerText));
      await page.keyboard.press('Tab');
    }
    const ws = 'tidepool/observations/harbour';
    assert.deepEqual(names, [
      'Wake up the harbour sensors', 'More: Wake up the harbour sensors',
      'Review the proposal /tidepool/observations/legend-review', 'Review the proposal /tidepool/stations/bounded-resampling',
      'Workstream /' + ws, `/${ws}, repair limit: open this update`, 'Workstream /' + ws, `/${ws}, review passed: open this update`,
      'Workstream /' + ws, `/${ws}, merged: open this update`,
      'Review the proposal /tidepool/observations/harbour-spacing', 'Dismiss 3 updates: Wake up the harbour sensors',
    ]);
    await line(at(harbour), 'review passed').locator('.go').press('Enter');
    await page.waitForURL(`/conversations/${id(harbour)}?turn=3`);
    await expect(page.locator('.since-text')).toHaveText('3 updates since you wrote, 10:50');
    await expect(page.locator('.since .act')).toHaveText('Dismiss 3 updates');
    await page.locator('.since .act').press('Enter');
    await expect(page.locator('.since-text')).toHaveText('Caught up through 15:41');
    await offers(at(harbour), 'Undo');
  });
});

test.describe('while the chief works', () => {
  const ws = 'atlas/export';
  const working = entry => entry.getByLabel('Working now');

  test('what is dismissed is only what was there', async ({ chat, clock }) => {
    const { page, link, reload, postJSON } = chat;
    await postJSON('/v1/workstreams', { path: ws, title: 'Export orders', repo: 'sample/atlas', brief: 'Export orders. Demo: repair limit' });
    const { conversation: { id } } = await postJSON(api, { text: `Demo: watch ${ws} See it through`, keepGoing: true });
    const entry = chat.entry(id);
    await chat.visit('/conversations/' + id);
    await expect(working(entry)).toBeVisible();
    await clock.settle(id);
    await expect(working(entry)).toHaveCount(0);
    await clock.settle(ws); // build
    await expect(entry.locator('.r-when')).toHaveText(/\S/); // it runs, the chief doesn't
    await clock.settle(ws); // a review that stops at the repair limit
    await expect(working(entry)).toBeVisible();
    await clock.settle(id);
    await offers(entry, 'Dismiss 1 update');
    // Dismissed as the next one runs: that one is news.
    await clock.settle(ws);
    await clock.settle(ws);
    await expect(working(entry)).toBeVisible();
    await act(entry).click();
    await offers(entry, 'Undo');
    await clock.settle(id);
    await offers(entry, 'Dismiss 1 update');
    await expect(entry).not.toHaveClass(/cleared/);
    await expect(dots(entry)).toHaveCount(1);
    await expect(line(entry, 'review passed').or(line(entry, 'to merge'))).toHaveCount(1);

    // Dismissed, left, reloaded: a later one grows it again.
    await act(entry).click();
    await offers(entry, 'Undo');
    await page.locator('.r-title').nth(1).click();
    await expect(act(entry)).toHaveCount(0);
    await reload();
    await expect(link(id)).toBeVisible();
    await expect(act(entry)).toHaveCount(0);
    await expect(working(entry)).toBeVisible({ timeout: 40000 }); // merged 20s after it opened
    await clock.settle(id);
    await offers(entry, 'Dismiss 1 update');
    await expect(dots(entry)).toHaveCount(1);
    await expect(line(entry, 'merged')).toHaveCount(1);
  });
});
