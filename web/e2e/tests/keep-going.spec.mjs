// A chief that comes back on its own: its watches, the Fab events that wake it,
// and the owner's Keep going switch.
import assert from 'node:assert/strict';
import { expect as base } from '@playwright/test';
import { api, mockThreads, test } from '../chat.mjs';

// The page reads a conversation every five seconds.
const expect = base.configure({ timeout: 15000 });

const ws = 'atlas/export', reason = 'Check whether the review can start';

// A workstream, and a conversation whose demo chief watches it.
const watching = async ({ chat, clock }, data = {}, start = {}) => {
  await chat.postJSON('/v1/workstreams', { path: ws, title: 'Export orders', repo: 'sample/atlas', brief: 'Export orders.', ...data });
  const { conversation: { id } } = await chat.postJSON(api, { text: `Demo: watch ${ws} ${reason}`, ...start });
  await chat.visit('/conversations/' + id);
  await expect(chat.page.locator('.chat-watch')).toHaveText(/Watching.*atlas\/export.*until it ends.*Cancel.*Check whether the review can start/s);
  await clock.settle(id);
  await expect(chat.history).toContainText('Demo chief · turn 1');
  return id;
};
// What fab said of each stop, oldest first.
const wakes = page => page.locator('.fab-wake > .grow > div:first-child');
const toggle = page => page.getByRole('switch', { name: 'Keep going' });
const questions = async chat => (await chat.getJSON('/v1/questions?open=1')).questions.filter(q => q.ws === ws);
// The list as it reads: its headings in capitals, and each conversation.
const listed = page => page.locator('.chat-list').evaluate(list =>
  [...list.querySelectorAll('h3, .chat-subject')].map(el => el.matches('h3') ? el.textContent.toUpperCase() : el.textContent));
const expectList = (page, rows) => expect.poll(() => listed(page)).toEqual(rows);
const expectFirst = (page, ...rows) => expect.poll(async () => (await listed(page)).slice(0, rows.length)).toEqual(rows);
const modes = async (page, shot, name) => {
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(`${name}-${colorScheme}`);
  }
};

test('a watch brings the chief back, whoever is looking', async ({ chat, clock }) => {
  const { page, history, link, shot, box, send, reload } = chat;
  const id = await watching({ chat, clock }, { stages: ['build'] });
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await expect(toggle(page)).toHaveAccessibleDescription(/^Off: the chief checks back and recommends what to do/);
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');
  await expect(link(id).getByLabel('Watching 1 workstream')).toBeVisible();
  // A watch alone moves nothing.
  const title = await link(id).locator('.chat-subject').textContent();
  await expectFirst(page, title);

  await page.goto('about:blank');
  await clock.settle(ws);
  // The turn fab started, listed as such while it runs.
  await chat.visit('/conversations');
  await expect(link(id)).toHaveText(/running.*atlas\/export · Done$/s);
  await expectFirst(page, 'LAST TURN STARTED BY FAB · 1', title);
  await clock.settle(id);
  await expect(link(id)).toContainText('idle');
  await expect(link(id).getByLabel(/^Watching/)).toHaveCount(0);
  await link(id).click();
  const event = history.locator('.fab-event');
  await expect(event).toHaveText(/^Fab\w{3} \d+, \d\d:\d\d\/atlas\/export · Done.*Watched to: “Check whether the review can start” · Turn 1.*Not reviewed: no gate round ran\..*open draft/s);
  await expect(event.getByTitle('Turn 2')).toHaveAttribute('href', `/conversations/${id}?turn=2`);
  // The event isn't the owner's, and with the switch off nothing was done.
  await expect(history.getByText('You', { exact: true })).toHaveCount(1);
  await expect(history).toContainText('I haven’t started anything');
  await expect(history.locator('.chat-watch')).toHaveText(/Watched.*Done.*Came back in Turn 2 · Done/s);
  await expect(page.locator('.chat-delegated')).toHaveCount(0);
  await event.getByText('What the chief was told').click();
  await expect(event).toContainText('Fab event, not a message from the owner');
  await event.getByText('What the chief was told').click();
  await modes(page, shot, 'came-back');

  // Neither reading nor drafting is a turn. The owner's next message is.
  await box.fill('Thanks. Write it up.');
  await reload();
  await expect(box).toHaveValue('Thanks. Write it up.');
  await expectFirst(page, 'LAST TURN STARTED BY FAB · 1', title);
  await send.click();
  await expectFirst(page, title);
  await expect(link(id)).not.toContainText('Done');
});

test('archiving keeps a watch, and only Cancel ends it', async ({ chat, clock }) => {
  const { page, history, button } = chat;
  const id = await watching({ chat, clock });
  await page.locator('.chat-entry').filter({ has: chat.link(id) }).getByRole('button', { name: /^Archive/ }).click();
  const notice = page.locator('.chat-filed');
  await expect(notice).toContainText('still watches 1 workstream');
  await expect(notice).toContainText('Archiving cancels nothing');
  await notice.getByText('Restore').click();
  await expect(notice).toHaveCount(0);
  await expect(page.locator('.chat-watches')).toBeVisible();

  await history.getByRole('button', { name: `Cancel watch on /${ws}` }).click();
  await expect(history.locator('.chat-watch')).toHaveText(/Stopped watching/);
  await expect(page.locator('.chat-watches')).toHaveCount(0);
  await expect(button(`Cancel watch on /${ws}`)).toHaveCount(0);
  assert.equal((await chat.getJSON(`${api}/${id}/watches`)).watches[0].ended, 'cancelled');
});

// The same stops wake it, whatever it may do about them.
for (const on of [false, true]) {
  test(`one watch lasts from the repair limit to Done, Keep going ${on ? 'on' : 'off'}`, async ({ chat, clock }) => {
    const { page, history, link, shot, box, send } = chat;
    const id = await watching({ chat, clock }, { brief: 'Export orders. Demo: repair limit' }, on ? { keepGoing: true } : {});
    const group = () => expectFirst(page, 'LAST TURN STARTED BY FAB · 1');
    await clock.settle(ws); // build
    await clock.settle(ws); // a review that blocks after the last repair fab starts itself
    await expect(link(id)).toHaveText(/running.*atlas\/export · Gate · repair limit reached$/s);
    await group();
    await clock.settle(id);
    await expect(wakes(page)).toHaveText(['/atlas/export · Gate · repair limit reached']);
    if (on) {
      await expect(history).toContainText('I chose “Keep fixing” so it can go on');
    } else {
      await expect(history).toContainText('I’d choose “Keep fixing”');
      const [{ id: question }] = await questions(chat);
      await chat.postJSON(`/v1/questions/${encodeURIComponent(question)}/answer`, { answer: 'Keep fixing' });
    }
    assert.deepEqual(await questions(chat), []);

    await clock.settle(ws); // the repair
    await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');
    await clock.settle(ws); // and a review that passes
    await expect(link(id)).toHaveText(/running.*atlas\/export · Deliver · was waiting for your merge$/s);
    await group();
    // A follow-up joins the turn fab started.
    await box.fill('Does it handle refunds?');
    await send.click();
    await expect(history).toContainText('Does it handle refunds?');
    await group();
    await clock.settle(id);

    // The demo's owner merges it 20s after it opened. What stopped it before
    // stays as it was.
    await expect(wakes(page).last()).toHaveText('/atlas/export · Done', { timeout: 40000 });
    await clock.settle(id);
    await expect(link(id)).toHaveText(/idle.*atlas\/export · Done$/s);
    await group();
    await expect(wakes(page)).toHaveText([
      '/atlas/export · Gate · repair limit reached', '/atlas/export · Deliver · was waiting for your merge', '/atlas/export · Done',
    ]);
    await expect.poll(() => wakes(page).locator('a').evaluateAll(all => all.map(a => a.title))).toEqual(Array(3).fill('Workstream /atlas/export · Done'));
    await expect(history.locator('.chat-watch')).toHaveText(new RegExp([
      'Watched.*atlas/export · Done', 'Turn 2 · Gate · repair limit reached', 'Turn 3 · Deliver · was waiting for your merge', 'Turn 4 · Done',
    ].join('.*'), 's'));
    await expect(page.locator('.chat-delegated summary')).toHaveCount(on ? 1 : 0);
    if (on) {
      await page.locator('.chat-delegated summary').click();
      await expect(page.locator('.chat-delegated')).toHaveText(/1 decision.*Answered a factory question of.*atlas\/export/s);
      await expect(page.locator('.chat-delegated').getByLabel('Workstream /atlas/export · Done')).toBeVisible();
      await page.keyboard.press('Escape');
    }
    await history.evaluate(h => { h.scrollTop = 0; });
    await modes(page, shot, `one-watch-${on ? 'on' : 'off'}`);
  });
}

test('Keep going answers what the chief could only recommend', async ({ chat, clock }) => {
  const { page, history, link, shot } = chat;
  const id = await watching({ chat, clock });
  await clock.settle(ws); // build
  await clock.settle(ws); // the first review, without a verdict
  await clock.settle(id);
  await expect(wakes(page)).toHaveText(['/atlas/export · Gate · review incomplete']);
  await expect(history).toContainText('I’d choose “Rerun the gate”');
  assert.equal((await questions(chat)).length, 1);

  await toggle(page).press('Space');
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'true');
  await expect(toggle(page)).toHaveAccessibleDescription(/^On: .*without asking you first\. Only you can merge/);
  await expect(link(id)).toHaveText(/Keep going.*Keep going enabled$/s);
  // The question isn't news.
  await expect(wakes(page)).toHaveText(['/atlas/export · Gate · review incomplete', 'You switched on Keep going']);
  await clock.settle(id);
  await expect(history).toContainText('I chose “Rerun the gate” so it can go on');
  assert.deepEqual(await questions(chat), []);
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');

  await page.locator('.chat-delegated summary').click();
  await expect(page.locator('.chat-delegated')).toHaveText(/1 decision.*still on.*Answered a factory question of.*atlas\/export.*It is what was recommended/s);
  await modes(page, shot, 'keep-going');
  await page.setViewportSize({ width: 375, height: 800 });
  await shot('keep-going-phone');
  await page.setViewportSize({ width: 1280, height: 840 });

  await clock.settle(ws); // the review it asked for passes
  await expect(wakes(page).nth(2)).toHaveText('/atlas/export · Deliver · was waiting for your merge');
  await expect(history).toContainText('PASS');
  await clock.settle(id);

  await chat.visit('/ws/' + ws);
  await expect(page.getByText('The chief answered:')).toBeVisible();
  await expect(page.getByText('The chief’s own decision:')).toBeVisible();
  await expect(page.getByText('You answered:')).toHaveCount(0);
});

// Blocked and reported on, with Keep going just switched on: turn 3, held.
const deciding = async ({ chat, clock }) => {
  const id = await watching({ chat, clock });
  await clock.settle(ws);
  await clock.settle(ws);
  await clock.settle(id);
  await expect(chat.history).toContainText('I’d choose “Rerun the gate”');
  await toggle(chat.page).click();
  await expect(wakes(chat.page).last()).toHaveText('You switched on Keep going');
  return id;
};

test('what the chief did is never yours', async ({ chat, clock }) => {
  const { page, reader } = chat;
  const id = await deciding({ chat, clock });
  const chief = (path, data) => chat.postJSON(path, data, {
    'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1', 'X-Fab-Turn': `${id}/3`, 'X-Fab-Decision': encodeURIComponent('Exports can wait'),
  });

  const { notifications: [note] } = await chief('/v1/notifications', { workstreams: [ws], text: 'The feed is down.' });
  await chief(`/v1/notifications/${note.id}/withdraw`, {});
  const question = `${ws}/format`, path = '/v1/notes/' + encodeURIComponent(question);
  await chat.postJSON('/v1/notes', { id: question, kind: 'QUESTION', text: 'Which format?', options: ['CSV', 'JSON'] });
  await chat.postJSON('/v1/notes', { id: `${ws}/import`, kind: 'TASK', text: 'Import orders', blockedBy: [question] });
  await chief(path + '/answer', { answer: 'CSV' });
  await chat.postJSON('/v1/notes', { id: question, kind: 'DECISION', by: 'AGENT', text: 'CSV, with a header row.' });

  await chat.visit('/ws/' + ws);
  await expect(page.getByText('The chief notified:')).toBeVisible();
  await expect(page.getByText('The chief withdrew a notification:')).toBeVisible();
  await expect(page.getByText('is ready to start, unblocked by the chief’s answer')).toBeVisible();
  await expect(page.getByText(/^You (notified|withdrew|answered)|by your answer/)).toHaveCount(0);

  // The revision that answered keeps its question.
  await chat.visit(`/ws/${ws}#note=${encodeURIComponent(question)}`);
  const answered = reader.locator('details.rev').first();
  await expect(answered.locator('summary')).toContainText('rev 2');
  await answered.locator('summary').click();
  await expect(answered.locator('.note-card-question')).toContainText('Which format?');
});

test('switching off stops a turn already deciding', async ({ chat, clock }) => {
  const { page, history, link } = chat;
  const id = await deciding({ chat, clock });

  await toggle(page).click();
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await clock.settle(id);
  await expect(history).toContainText('Keep going is off');
  assert.equal((await questions(chat)).length, 1);
  await expect(link(id).getByText('Keep going', { exact: true })).toHaveCount(0);
  await expect(page.locator('.chat-delegated')).toHaveCount(0);
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');
});

// A mocked conversation whose last turn Fab started.
const startedByFab = ({ thread, msg }) => (id, title, state, age, cause) => {
  const t = thread(id, title, state, age);
  t.messages.push(msg('ASSISTANT', 'Looked at it.'));
  Object.assign(t.conversation, { automatic: true, cause });
  return t;
};

test('the open conversation stays listed when others come back', async ({ chat }) => {
  const { page, visit, link, button, history } = chat;
  const mock = await mockThreads(page), { threads } = mock;
  const wake = { kind: 'watch', workstream: ws, phase: 'done' };
  const [one, two, open, four, five] = ['One', 'Two', 'Open', 'Four', 'Five'].map((title, i) => startedByFab(mock)(title.toLowerCase(), title, 'idle', 10 * (i + 1), wake));
  threads.splice(0, 3, one, two, open, four, five);
  const newest = t => {
    t.conversation.updatedAt = new Date().toISOString();
    threads.splice(threads.indexOf(t), 1);
    threads.unshift(t);
  };
  const heading = n => 'LAST TURN STARTED BY FAB · ' + n;
  const more = page.locator('.chat-more');

  await visit('/conversations');
  await expectList(page, [heading(5), 'One', 'Two', 'Open']);
  await link('open').click();
  await expect(history).toContainText('Looked at it.');
  await expect(more).toHaveText('Show 2 more');

  // Another wakes: the open one is fourth now, still there with its controls.
  newest(five);
  await expectList(page, [heading(5), 'Five', 'One', 'Two', 'Open']);
  await expect(link('open')).toHaveClass(/current/);
  await expect(button('Pin: Open')).toBeVisible();
  await expect(button('Archive: Open')).toBeVisible();
  await expect(more).toHaveText('Show 1 more');
  // Fifth, it keeps its place in the order.
  newest(four);
  await expectList(page, [heading(5), 'Four', 'Five', 'One', 'Open']);
  await more.click();
  await expectList(page, [heading(5), 'Four', 'Five', 'One', 'Two', 'Open']);
  await more.click();
  await expectList(page, [heading(5), 'Four', 'Five', 'One', 'Open']);

  // With nothing left out, there is nothing more to show.
  threads.splice(threads.indexOf(two), 1);
  await expectList(page, [heading(4), 'Four', 'Five', 'One', 'Open']);
  await expect(more).toHaveCount(0);
  await link('one').click();
  await expectList(page, [heading(4), 'Four', 'Five', 'One']);
  await expect(more).toHaveText('Show 1 more');
});

test('conversations whose last turn Fab started come first', async ({ chat }) => {
  const { page, visit, link, shot, button, history } = chat;
  const mock = await mockThreads(page);
  const { a, b, c, threads } = mock, started = startedByFab(mock);
  const generics = 'lang/checker/boolean-assert';
  const cap = started('cap', 'Web playground', 'running', 0, { kind: 'question', workstream: 'web/385', phase: 'gate', label: 'repair limit reached' });
  const merge = started('merge', 'Continuing the generics', 'idle', 12, { kind: 'watch', workstream: generics, phase: 'deliver', label: 'was waiting for your merge', more: 2 });
  const on = started('on', 'Tidy the examples', 'failed', 30, { kind: 'on', label: 'Keep going enabled' });
  const done = started('done', 'Faster startup', 'idle', 50, { kind: 'watch', workstream: 'web/390', phase: 'done' });
  const paused = started('paused', 'Release notes', 'paused', 70, { kind: 'error', workstream: 'web/391', phase: 'build', label: 'a step couldn’t run' });
  merge.conversation.pinned = c.conversation.pinned = true;
  threads.splice(0, 3, cap, a, b, merge, c, on, done, paused);
  const heading = n => 'LAST TURN STARTED BY FAB · ' + n;
  const titles = (...threads) => threads.map(t => t.conversation.title);
  const others = ['PINNED', ...titles(c), 'RECENT', ...titles(a, b)];

  await visit('/conversations');
  await expect(link('cap')).toHaveText(/running.*web\/385 · Gate · repair limit reached$/s);
  await expect(link('merge')).toHaveText(/idle.*boolean-assert · Deliver · was waiting for your merge · \+2 more$/s);
  await expect(link('on')).toHaveText(/failed.*Keep going enabled$/s);
  await expect(page.locator('.chat-list')).toContainText('Stays here until you start a new turn.');
  await expectList(page, [heading(5), ...titles(cap, merge, on), ...others]);
  await expect(page.locator('.chat-link').locator('a, button')).toHaveCount(0);
  await modes(page, shot, 'started-by-fab');
  await page.setViewportSize({ width: 375, height: 812 });
  await modes(page, shot, 'started-by-fab-phone');
  await page.setViewportSize({ width: 1280, height: 840 });

  await button('Show 2 more').click();
  await expect(button('Show fewer')).toHaveAttribute('aria-expanded', 'true');
  await expectList(page, [heading(5), ...titles(cap, merge, on, done, paused), ...others]);
  await button('Show fewer').click();

  // Opened, it stays where it was. Another wake updates the same row.
  await link('merge').click();
  await expect(history).toContainText('Looked at it.');
  await expectList(page, [heading(5), ...titles(cap, merge, on), ...others]);
  Object.assign(merge.conversation, { state: 'running', updatedAt: new Date().toISOString(), cause: { kind: 'watch', workstream: generics, phase: 'done' } });
  threads.splice(threads.indexOf(merge), 1);
  threads.unshift(merge);
  await expect(link('merge')).toHaveText(/running.*boolean-assert · Done$/s);
  await expectList(page, [heading(5), ...titles(merge, cap, on), ...others]);

  // The owner's turn takes each back to where it belongs.
  for (const t of [merge, cap]) {
    t.conversation.automatic = false;
    delete t.conversation.cause;
  }
  await expectList(page, [heading(3), ...titles(on, done, paused), 'PINNED', ...titles(merge, c), 'RECENT', ...titles(cap, a, b)]);
  await expect(link('merge')).not.toContainText('Done');
  await expect(page.locator('.chat-more')).toHaveCount(0);

  // Archived, they say why, and are under no heading.
  on.conversation.archived = done.conversation.archived = true;
  paused.conversation.automatic = false;
  await expectList(page, ['PINNED', ...titles(merge, c), 'RECENT', ...titles(cap, a, b, paused)]);
  await button('Archived').click();
  await expect(link('done')).toHaveText(/web\/390 · Done$/s);
  await expectList(page, titles(on, done));
  on.conversation.archived = false;
  await button('Inbox').click();
  await expectFirst(page, heading(1), ...titles(on), 'PINNED');
});

test('a conversation can start with it on, one at a time', async ({ chat, clock }) => {
  const { page, box, send, link, reload, shot } = chat;
  const bodies = [];
  page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === api) bodies.push(r.postDataJSON()); });
  await chat.visit('/conversations');
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await toggle(page).click();
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'true');
  await box.fill('Work through these tonight');
  // It belongs to the draft, like the model.
  await reload();
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'true');
  await expect(box).toHaveValue('Work through these tonight');
  await shot('keep-going-new');
  await send.click();
  await page.waitForURL(/conversations\/./);
  const id = page.url().split('/').pop();
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'true');
  await expect(link(id)).toContainText('Keep going');
  assert.equal((await chat.getJSON(`${api}/${id}`)).conversation.keepGoing, true);
  await clock.settle(id);

  await chat.visit('/conversations');
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await box.fill('Just look');
  await send.click();
  await page.waitForURL(/conversations\/./);
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  assert.deepEqual(bodies, [{ text: 'Work through these tonight', keepGoing: true }, { text: 'Just look' }]);
});

test('what the header counts opens over the thread', async ({ chat, clock }) => {
  const { page, history, box, focused } = chat;
  await watching({ chat, clock });
  const panel = name => page.locator(`.chat-${name} > div`), count = name => page.locator(`.chat-${name} > summary`);
  const place = async () => JSON.stringify([await page.locator('.chat-heading').boundingBox(), await history.boundingBox()]);
  for (const width of [1280, 375]) {
    await page.setViewportSize({ width, height: 800 });
    const before = await place();
    await count('watches').click();
    await expect(panel('watches')).toContainText(reason);
    assert.equal(await place(), before);
    const thread = await history.boundingBox(), over = await panel('watches').boundingBox();
    // It starts on the line between them.
    assert(over.y >= thread.y - 1 && over.x >= 0 && over.x + over.width <= width);
    // One at a time, until Escape or something else is used.
    await count('related').click();
    await expect(panel('related')).toBeVisible();
    await expect(panel('watches')).toBeHidden();
    await page.keyboard.press('Escape');
    await expect(panel('related')).toBeHidden();
    await focused('.chat-related > summary');
    await count('watches').click();
    await box.click();
    await expect(panel('watches')).toBeHidden();
    assert(await page.locator('.chat-heading').evaluate(el => el.scrollWidth <= el.clientWidth && el.clientHeight < 80));
  }
});

test('Latest is there only while something is below', async ({ chat }) => {
  const { page, history, button } = chat;
  await chat.visit('/conversations/' + await chat.idOf('How long should we keep archived requests?'));
  const end = () => history.evaluate(h => h.scrollTop > 0 && h.scrollTop + h.clientHeight >= h.scrollHeight - 1);
  await expect.poll(end).toBe(true);
  await expect(button('Latest ↓')).toBeHidden();
  const height = (await history.boundingBox()).height;
  await history.evaluate(h => { h.scrollTop = h.scrollHeight / 2; });
  await button('Latest ↓').press('Enter');
  await expect.poll(end).toBe(true);
  await expect(button('Latest ↓')).toBeHidden();
  assert.equal((await history.boundingBox()).height, height);
  // The keyboard goes on from the thread, not from the top of the page.
  await expect(history).toBeFocused();
});
