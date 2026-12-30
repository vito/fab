// What the list of conversations says happened while the owner was away, and
// how he deals with it there: fab-dev/testdata/sidebar_test.go, the morning
// after. Its times are fixed, so the page's clock is too.
import assert from 'node:assert/strict';
import { doubleClick } from '../fixtures.mjs';
import { api, expect, startDraft, test } from '../chat.mjs';

const night = 'Get the map ready', alerts = 'Send tide alerts', style = 'House style', fridays = 'Why do the sync tests';
const morning = new Date('2025-06-04T07:40:00Z');

// The seeded page, with its conversations by title.
const open = async (chat, path = '/conversations') => {
  const { page, getJSON } = chat;
  await page.clock.setFixedTime(morning);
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
const count = entry => entry.locator('.r-count');
const act = entry => entry.locator('.r-foot .act');
// With the keyboard: a second click this soon would be a double click.
const press = locator => locator.press('Enter');
const lines = entry => entry.locator('.wlog li');
const listed = entry => entry.locator('.prop-open');
const order = page => page.locator('.chat-list .r').evaluateAll(all => all.map(r => r.dataset.thread));
const pill = (page, name) => page.locator('.chat-filters').getByRole('button', { name });
const near = (a, b) => Math.abs(a.x - b.x) < 1 && Math.abs(a.y - b.y) < 1;
// With that of everything around it.
const opacity = locator => locator.evaluate(el => {
  let o = 1;
  for (; el; el = el.parentElement) o *= getComputedStyle(el).opacity;
  return o;
});
const fits = page => page.evaluate(() => document.documentElement.scrollWidth <= innerWidth);

test.describe('the morning after', () => {
  test.use({ demo: { seed: 'sidebar', manual: true, held: true } });

  test('a long night is one entry, with its outcome and everything it moved', async ({ chat }) => {
    const { page, shot } = chat;
    await page.setViewportSize({ width: 1440, height: 900 });
    const { at, id } = await open(chat);
    const entry = at(night);
    await expect(page.locator(`[data-thread="${id(night)}"]`)).toHaveCount(1);
    await expect(count(entry)).toHaveText('19 updates');
    // Not only the last trigger, a small cleanup.
    await expect(entry.locator('.r-said')).toContainText('The map now works without a signal: tiles, storage and sending sightings are merged.');
    await expect(entry.locator('.r-said')).toContainText('Next: Merge the battery and download changes');
    await expect(entry.getByLabel('Keep going is on')).toBeVisible();
    await expect(lines(entry)).toHaveText([
      /^now.*recorder.*running/, /^now.*trial.*in review/,
      /^07:32.*limits.*to review/, /^07:29.*labels.*done/, /^05:36.*field-trial.*to review/, /^05:35.*onboarding.*to merge/, /^04:50.*battery.*to merge/,
      /^03:20.*zoom.*merged/, /^02:45.*sync.*merged/, /^01:12.*storage.*merged/, /^00:31.*tiles.*merged/, /^22:41.*survey.*done/,
      /^22:04You wrote$/,
    ]);
    await count(entry).click();
    await expect(count(entry)).toHaveAttribute('aria-expanded', 'true');
    const did = await entry.locator('.r-inside > div').innerText();
    assert.match(did, /Started 10 workstreams/);
    assert.equal(did.match(/\d+/g).reduce((sum, n) => sum + Number(n), 0), 46, did);
    await expect(entry.locator('.r-inside li')).toHaveCount(4);
    await expect(entry.getByRole('link', { name: 'All 19 in the conversation' })).toHaveAttribute('href', `/conversations/${id(night)}?turn=2`);
    await shot('night-expanded');

    // A step that failed and went on is history. The repeated wait is told once.
    const recovered = at(alerts);
    await expect(count(recovered)).toHaveText('4 updates');
    await expect(recovered.locator('.r-said')).toHaveText('It merged. Alerts now arrive an hour before the harbour closes.');
    await expect(recovered.locator('.lane > span, .wlog')).toHaveCount(0);
    // A chief that stopped is not one that finished.
    await expect(at('Move the old station list').locator('.r-need')).toContainText('Stopped. The chief’s last turn failed.');
    await expect(at('Check the spelling').locator('.r-need')).toContainText('Stopped. The chief was interrupted.');
    await expect(at(fridays).locator('.r-need')).toContainText('Needs your answer. Someone else pushed to the pull request.');
    await expect(at('Tidy the settings').locator('.r-said')).toContainText('No summary.');
    // The archive has its own.
    await expect(at('Retire the old photo')).toHaveCount(0);
    await expect(chat.archive).toHaveText('Archived1 new · 2');
  });

  test('proposals have lines of their own, whatever else there is', async ({ chat }) => {
    const { page } = chat;
    const { at } = await open(chat);
    for (const [title, names, more] of [
      [style, [], 0],
      ['Plan the field trial', ['trial/invite'], 0],
      ['Split the station', ['history', 'photos', 'tides', 'header'], 0],
      ['What would a winter', ['hours', 'battery', 'ice'], 2],
      ['Everything we could', ['theme-12', 'theme-11', 'theme-10'], 9],
    ]) {
      const entry = at(title);
      await expect(count(entry)).toHaveCount(0);
      await expect(listed(entry)).toHaveText([...names, ...more ? [`${more} more to review`] : []]);
      await expect(entry.locator('.node')).toHaveCount(names.length + (more ? 1 : 0));
    }
    await expect(at('Everything we could').locator('time')).toHaveText(['2d', '2d', '2d']);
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
    const height = (await entry.boundingBox()).height, place = await act(entry).boundingBox();
    await expect(pill(page, 'updated')).toHaveText('7 updated');
    await act(entry).click();
    await expect(act(entry)).toHaveText('Undo');
    await expect(act(entry)).toBeFocused();
    await expect(entry.getByRole('status')).toHaveText('Dismissed');
    await expect(pill(page, 'updated')).toHaveText('6 updated');
    // Its height and its button are where they were, so a second click undoes.
    const undo = await act(entry).boundingBox();
    assert.equal((await entry.boundingBox()).height, height);
    assert(near({ x: undo.x + undo.width, y: undo.y }, { x: place.x + place.width, y: place.y }));
    // What waits on him isn't dimmed.
    assert.equal(await opacity(listed(entry).first()), 1);
    assert.equal(await opacity(entry.locator('.lane .icon').first()), 1);
    assert(await opacity(entry.locator('.r-lead')) < 1);
    await shot('dismissed');
    await press(act(entry));
    await expect(count(entry)).toHaveText('19 updates');
    await expect(entry).not.toHaveClass(/cleared/);
    await expect(pill(page, 'updated')).toHaveText('7 updated');
    assert.deepEqual(posts, ['/dismiss', '/undo'].map(end => `${api}/${id(night)}/updates${end}`));

    await press(act(entry));
    await expect(act(entry)).toHaveText('Undo');
    await go(style);
    await expect(count(entry)).toHaveCount(0);
    await expect(listed(entry)).toHaveText(['offline/limits', 'field-trial']);
    await expect(lines(entry)).toHaveCount(2);
    await expect(entry.getByLabel('Keep going is on')).toBeVisible();
    await shot('shrunk');
    await reload();
    await expect(listed(entry)).toHaveText(['offline/limits', 'field-trial']);
    await expect(count(entry)).toHaveCount(0);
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
    const entry = at('Make the station'), need = entry.locator('.r-need'), news = entry.locator('.r-said');
    await expect(need).toHaveText('Needs your answer. The build failed twice on the same test. Try again?');
    await expect(news).toHaveText('Search ignores accents now.Next: Try it with a few station names.');
    await expect(entry.locator('.wlog')).toHaveCount(0);
    const [above, below] = [await need.boundingBox(), await news.boundingBox()];
    assert(above.y + above.height <= below.y);
    // Nor does a turn that stopped hide what came before it. What only says
    // the same as the need isn't told twice.
    await expect(at('Move the old station list').locator('.r-said')).toHaveText('The export is ready for you to merge.');
    for (const title of [fridays, 'Check the spelling']) {
      await expect(at(title).locator('.r-need')).toBeVisible();
      await expect(at(title).locator('.r-said')).toHaveCount(0);
    }
    await entry.scrollIntoViewIfNeeded();
    await shot('need-and-news');

    await act(entry).click();
    await expect(act(entry)).toHaveText('Undo');
    await expect(need).toContainText('Try again?');
    assert.equal(await opacity(need), 1);
    assert(await opacity(news.locator('.r-lead')) < 1);
    await go(style);
    for (const again of [() => {}, reload]) {
      await again();
      await expect(need).toHaveText('Needs your answer');
      await expect(entry.getByRole('img', { name: 'Needs your answer' })).toBeVisible();
      await expect(news).toHaveCount(0);
      await expect(count(entry)).toHaveCount(0);
    }
  });

  test('a dismissal on its way, one that fails, and a second click', async ({ chat }) => {
    const { page, posts, holdRequest, getJSON } = chat;
    const { at, go, id } = await open(chat);
    const entry = at(alerts);
    let held = await holdRequest('**/updates/dismiss');
    await act(entry).click();
    let route = await held.held;
    await expect(act(entry)).toHaveText('Undo');
    // A list read before it was saved doesn't bring it back.
    await page.evaluate(() => window.feed.dispatchEvent(new Event('open')));
    await go(style);
    await expect(count(entry)).toHaveCount(0);
    await route.fulfill({ status: 503, json: { error: 'The disk is full' } });
    await expect(entry.getByRole('alert')).toHaveText('Not dismissed: The disk is full');
    await expect(count(entry)).toHaveText('4 updates');

    // Undone before it arrived: nothing is dismissed.
    held = await holdRequest('**/updates/dismiss');
    await press(act(entry));
    route = await held.held;
    await expect(entry.getByRole('alert')).toHaveCount(0);
    await press(act(entry));
    await expect(act(entry)).toHaveText('Dismiss');
    await expect.poll(() => posts.at(-1)).toMatch(/undo$/);
    await route.continue();
    await expect(act(entry)).toHaveAttribute('aria-disabled', 'false');
    await page.reload();
    await expect(count(entry)).toHaveText('4 updates');
    const sidebar = (await getJSON(api)).conversations.find(c => c.id === id(alerts)).sidebar;
    assert.equal(sidebar.updates.count, 4);

    // A double click dismisses, though Undo is under the second one.
    await act(entry).scrollIntoViewIfNeeded();
    const box = await act(entry).boundingBox();
    await doubleClick(page, { x: box.x + box.width / 2, y: box.y + box.height / 2 }, () => expect(act(entry)).toHaveText('Undo'));
    await expect(act(entry)).toHaveText('Undo');
    assert.match(posts.at(-1), /dismiss$/);
  });

  test('another tab follows, and cannot undo what it did not dismiss', async ({ chat, browser }) => {
    const { at, id } = await open(chat);
    const other = await browser.newPage({ baseURL: new URL(chat.page.url()).origin });
    await other.clock.setFixedTime(morning);
    await other.goto('/conversations');
    const there = other.locator(`.r[data-thread="${id(alerts)}"]`);
    await expect(count(there)).toHaveText('4 updates');
    await act(at(alerts)).click();
    await expect(there).toHaveClass(/cleared/);
    await expect(there.locator('.r-foot .act')).toHaveCount(0);
    await expect(count(there)).toHaveText('4 updates'); // still where it was
    // A tab that hadn't heard dismisses the same again: Undo in the first
    // takes back only its own.
    const c = (await chat.getJSON(api)).conversations.find(c => c.id === id(night)).sidebar.through;
    await act(at(night)).click();
    await expect(act(at(night))).toHaveText('Undo');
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
    await expect(updated).toHaveText('7 updated');
    await updated.click();
    await expect(need).toHaveAttribute('aria-pressed', 'false');
    assert.equal((await order(page)).length, 7);
    // What he dismisses stays until he goes elsewhere.
    await act(at(alerts)).click();
    await expect(updated).toHaveText('6 updated');
    await expect(at(alerts)).toBeVisible();
    await updated.press('Enter');
    await expect(at(style)).toBeVisible();
    assert.equal(page.url(), url);
    await expect(box).toHaveValue('Half a thought');
    // Nothing left to show: the filter goes.
    await updated.press('Enter');
    for (const title of [night, fridays, 'Move the old', 'Check the', 'Make the station', 'Tidy the']) await press(act(at(title)));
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
    await expect(menu.getByRole('menuitem')).toHaveText(['Dismiss updates', 'Pin', 'Archive']);
    await expect(focus).toHaveText('Dismiss updates');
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
    await expect(focus).toHaveText('Dismiss updates');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await expect.poll(async () => (await order(page)).indexOf(id(alerts))).toBeLessThan(3);
    await expect(more).toBeFocused();
    await expect(count(entry)).toHaveText('4 updates');
    await go(alerts);
    await box.fill('Tell the harbour master');
    await go(style);
    await expect(entry.getByLabel('Unsent draft')).toBeVisible();
    await expect(entry.locator('.r-title')).toHaveAccessibleDescription(/Unsent draft/);
    await chat.organize(id(alerts), 'Archive');
    await expect(entry).toHaveCount(0);
    await expect(chat.archive).toHaveText('Archived2 new · 3');
    await chat.archive.click();
    await expect(count(entry)).toHaveText('4 updates');
    await chat.organize(id(alerts), 'Dismiss updates');
    await expect(act(entry)).toHaveText('Undo');
    await chat.organize(id(alerts), 'Restore');
    await reload();
    await expect(count(entry)).toHaveCount(0);
    await expect(entry.getByLabel('Unsent draft')).toBeVisible();
    await go(alerts);
    await expect(box).toHaveValue('Tell the harbour master');
    await expect(button('Send')).toBeEnabled();
  });

  test('nothing moves under the pointer', async ({ chat }) => {
    const { page, posts } = chat;
    const { at, id } = await open(chat);
    for (const title of [style, night, 'Everything we could', fridays]) {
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
    }
    // A double click on the title only opens it.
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
      await listed(at('Split the station')).getByText('tides').click();
      await page.waitForURL('/conversations/' + id('Split the station'));
      await expect(draftCard('tidepool/station/tides')).toBeVisible();
      await expect(draftCard('tidepool/station/history')).toHaveCount(0);
      if (width >= 800) await expect(page.locator('.chat-list')).toBeVisible();
      assert(await fits(page));
      await shot('proposal-' + name);
      if (width > 1200) {
        // Another in the same conversation, then all of a longer list.
        await listed(at('Split the station')).getByText('header').click();
        await expect(draftCard('tidepool/station/header')).toBeVisible();
        await listed(at('Everything we could')).getByText('9 more to review').click();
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
      await press(listed(entry).getByText(name));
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
    await expect(listed(entry)).toHaveText(['history', 'photos', 'header']);
    await expect(lines(entry)).toHaveCount(3);
    await look('photos');
    await page.route('**/v1/workstreams', route => route.fulfill({ status: 503, json: { error: 'Try again shortly' } }), { times: 1 });
    await acceptStart.click();
    await panel.getByText('Start failed: Try again shortly').waitFor();
    await expect(listed(entry)).toHaveText(['history', 'header']);
    await expect(entry.locator('.wlog li.work')).toHaveCount(0);
    await button('Retry Start').click();
    await expect(entry.locator('.wlog li.work')).toHaveText(/^now.*photos.*running$/);
    await expect(listed(entry)).toHaveText(['history', 'header']);

    // Dismissed by him, or withdrawn by the chief.
    await look('header');
    await panel.getByRole('button', { name: 'Dismiss', exact: true }).click();
    await expect(listed(entry)).toHaveText(['history']);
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

  test('on a phone the list and the thread take turns', async ({ chat, browser, fab }) => {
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
      assert(time.x + time.width <= more.x + 1 && more.width >= 40 && more.height >= 40);
      await expect(entry.locator('.r-more')).toHaveCSS('opacity', '1');
    }
    await entry.locator('.r-more').tap();
    const menu = await page.getByRole('menu').boundingBox();
    assert(menu.x >= 0 && menu.x + menu.width <= 375);
    await page.touchscreen.tap(20, 790);
    await expect(page.getByRole('menu')).toHaveCount(0);
    assert.equal(new URL(page.url()).pathname, '/conversations');
    await act(entry).tap();
    await expect(act(entry)).toHaveText('Undo');
    await press(act(entry));
    await expect(act(entry)).toHaveText('Dismiss');
    await entry.locator('.r-title').tap();
    await expect(composer).toBeVisible();
    await expect(entry).toBeHidden();
    await page.locator('.chat-back').tap();
    await expect(entry).toBeVisible();
    await expect(composer).toBeHidden();
    // The list is where he left it, by the arrow as by Back.
    const last = page.locator('.r').last(), top = () => page.evaluate(() => scrollY);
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
    await count(at(night)).click();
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
        const out = [];
        const walk = document.createTreeWalker(document.querySelector('.chat-index'), NodeFilter.SHOW_TEXT);
        while (walk.nextNode()) {
          const el = walk.currentNode.parentElement;
          if (!walk.currentNode.data.trim() || !el.checkVisibility({ opacityProperty: true })) continue;
          const behind = [];
          for (let p = el; p; p = p.parentElement) behind.unshift(getComputedStyle(p).backgroundColor);
          const [a, b] = [light(paint(behind)), light(paint([...behind, getComputedStyle(el).color]))].sort((a, b) => b - a);
          const ratio = (a + .05) / (b + .05);
          if (ratio < 4.5) out.push(`${ratio.toFixed(2)} ${el.className || el.tagName}: ${walk.currentNode.data.slice(0, 30)}`);
        }
        return out;
      });
      assert.deepEqual(low, [], colorScheme);
      await shot('sidebar-' + colorScheme);
    }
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
    await expect(count(entry)).toHaveText('1 update');
    // Dismissed as the next one runs: that one is news.
    await clock.settle(ws);
    await clock.settle(ws);
    await expect(working(entry)).toBeVisible();
    await act(entry).click();
    await expect(act(entry)).toHaveText('Undo');
    await clock.settle(id);
    await expect(count(entry)).toHaveText('1 update');
    await expect(entry).not.toHaveClass(/cleared/);
    await expect(act(entry)).toHaveText('Dismiss');

    // Dismissed, left, reloaded: a later one grows it again.
    await act(entry).click();
    await expect(act(entry)).toHaveText('Undo');
    await page.locator('.r-title').nth(1).click();
    await expect(count(entry)).toHaveCount(0);
    await reload();
    await expect(link(id)).toBeVisible();
    await expect(count(entry)).toHaveCount(0);
    await expect(working(entry)).toBeVisible({ timeout: 40000 }); // merged 20s after it opened
    await clock.settle(id);
    await expect(count(entry)).toHaveText('1 update');
    await expect(entry.locator('.wlog')).toHaveCount(0); // one workstream makes no timeline
  });
});
