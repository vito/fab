// A chief that comes back on its own: its watches, the Fab events that wake it,
// and the owner's Keep going switch.
import assert from 'node:assert/strict';
import { expect as base } from '@playwright/test';
import { api, test } from '../chat.mjs';

// The page reads a conversation every five seconds.
const expect = base.configure({ timeout: 15000 });

const ws = 'atlas/export', reason = 'Check whether the review can start';

// A workstream, and a conversation whose demo chief watches it.
const watching = async ({ chat, clock }, data = {}, until = '') => {
  await chat.postJSON('/v1/workstreams', { path: ws, title: 'Export orders', repo: 'sample/atlas', brief: 'Export orders.', ...data });
  const { conversation: { id } } = await chat.postJSON(api, { text: `Demo: watch ${ws} ${until}${reason}` });
  await chat.visit('/conversations/' + id);
  await expect(chat.page.locator('.chat-watch')).toHaveText(/Watching.*atlas\/export.*Cancel.*Check whether the review can start/s);
  await clock.settle(id);
  await expect(chat.history).toContainText('Demo chief · turn 1');
  return id;
};
const said = (page, text) => page.locator('.fab-wake').getByText(text);
const toggle = page => page.getByRole('switch', { name: 'Keep going' });
const questions = async chat => (await chat.getJSON('/v1/questions?open=1')).questions.filter(q => q.ws === ws);

test('a watch brings the chief back, whoever is looking', async ({ chat, clock }) => {
  const { page, history, link, shot } = chat;
  const id = await watching({ chat, clock }, { stages: ['build'] });
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await expect(toggle(page)).toHaveAccessibleDescription(/^Off: the chief checks back and recommends what to do/);
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');
  await expect(link(id).getByLabel('Watching 1 workstream')).toBeVisible();

  await page.goto('about:blank');
  await clock.settle(ws);
  await clock.settle(id); // the turn fab started

  await chat.visit('/conversations');
  await expect(link(id)).toContainText('Checked back');
  await expect(link(id).getByLabel(/^Watching/)).toHaveCount(0);
  await link(id).click();
  const event = history.locator('.fab-event');
  await expect(event).toHaveText(/atlas\/export is done.*came back to: “Check whether the review can start”.*Not reviewed: no gate round ran\..*open draft/s);
  // The event isn't the owner's, and with the switch off nothing was done.
  await expect(history.getByText('You', { exact: true })).toHaveCount(1);
  await expect(history).toContainText('I haven’t started anything');
  await expect(history.locator('.chat-watch')).toHaveText(/Watched.*came back/);
  await expect(page.locator('.chat-delegated')).toHaveCount(0);
  await event.getByText('What the chief was told').click();
  await expect(event).toContainText('Fab event, not a message from the owner');
  await event.getByText('What the chief was told').click();
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(`checked-back-${colorScheme}`);
  }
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

test('Keep going answers a blocked builder, then returns for the hand-off', async ({ chat, clock }) => {
  const { page, history, link, shot } = chat;
  const id = await watching({ chat, clock }, {}, 'handoff ');
  await clock.settle(ws); // build
  await clock.settle(ws); // the first review, without a verdict
  await expect.poll(async () => (await questions(chat)).length).toBe(1);

  await toggle(page).press('Space');
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'true');
  await expect(toggle(page)).toHaveAccessibleDescription(/^On: .*without asking you first\. Only you can merge/);
  await expect(link(id)).toContainText('Keep going');
  await expect(said(page, 'You switched on Keep going')).toBeVisible();
  await expect(said(page, 'is waiting on an answer')).toBeVisible();
  await clock.settle(id);
  await expect(history).toContainText('I chose “Rerun the gate” so it can go on');
  assert.deepEqual(await questions(chat), []);
  // Answering it leaves the watch for the hand-off.
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');

  await page.locator('.chat-delegated summary').click();
  await expect(page.locator('.chat-delegated')).toHaveText(/1 decision.*still on.*Answered a factory question of.*atlas\/export.*It is what was recommended/s);
  for (const colorScheme of ['light', 'dark']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot(`keep-going-${colorScheme}`);
  }
  await page.setViewportSize({ width: 375, height: 800 });
  await shot('keep-going-phone');
  await page.setViewportSize({ width: 1280, height: 840 });

  await clock.settle(ws); // the review it asked for passes
  await expect(said(page, 'is waiting for your merge')).toBeVisible();
  await expect(history).toContainText('PASS');
  await clock.settle(id);

  await chat.visit('/ws/' + ws);
  await expect(page.getByText('The chief answered:')).toBeVisible();
  await expect(page.getByText('The chief’s own decision:')).toBeVisible();
  await expect(page.getByText('You answered:')).toHaveCount(0);
});

test('what the chief did is never yours', async ({ chat, clock }) => {
  const { page, reader } = chat;
  const id = await watching({ chat, clock });
  await clock.settle(ws);
  await clock.settle(ws);
  await expect.poll(async () => (await questions(chat)).length).toBe(1);
  await toggle(page).click();
  await expect(said(page, 'is waiting on an answer')).toBeVisible();
  const chief = (path, data) => chat.postJSON(path, data, {
    'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1', 'X-Fab-Turn': `${id}/2`, 'X-Fab-Decision': encodeURIComponent('Exports can wait'),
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
  const id = await watching({ chat, clock });
  await clock.settle(ws);
  await clock.settle(ws);
  await expect.poll(async () => (await questions(chat)).length).toBe(1);
  await toggle(page).click();
  await expect(said(page, 'is waiting on an answer')).toBeVisible();

  await toggle(page).click();
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await clock.settle(id);
  await expect(history).toContainText('Keep going is off');
  assert.equal((await questions(chat)).length, 1);
  await expect(link(id).getByText('Keep going', { exact: true })).toHaveCount(0);
  await expect(page.locator('.chat-delegated')).toHaveCount(0);
  await expect(page.locator('.chat-watches summary')).toHaveText('1 watching');
});

test('a conversation can start with it on, one at a time', async ({ chat, clock }) => {
  const { page, box, send, link, reload, shot } = chat;
  const bodies = [];
  page.on('request', r => { if (r.method() === 'POST' && new URL(r.url()).pathname === api) bodies.push(r.postDataJSON()); });
  await chat.visit('/conversations');
  await expect(toggle(page)).toHaveAttribute('aria-checked', 'false');
  await toggle(page).click();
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
