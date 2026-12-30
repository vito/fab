// The message to the chief: drafts, note paths, images, and the model, before
// and between turns.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { height, inFooter, mockThreads, previewPNG, saved, test } from '../chat.mjs';

test('Discuss starts an editable draft of its own', async ({ chat }) => {
  const { page, posts, visit, reload, shot, box } = chat;
  await visit('/conversations?kind=note&ref=atlas%2Forders');
  await expect(box).toHaveValue(/note \/atlas\/orders/);
  await box.fill('Inspect the orders note');
  await reload();
  await expect(box).toHaveValue('Inspect the orders note');
  await page.getByRole('link', { name: 'New', exact: true }).click();
  await page.waitForURL('/conversations?new=1');
  await page.locator('.r-title').getByText(saved).waitFor();
  assert.deepEqual(posts, []);
  await shot('demo-new');
  await box.fill('Unrelated new draft');
  for (const kind of ['note', 'scope', 'workstream']) {
    await visit(`/conversations?kind=${kind}&ref=atlas%2Fexport`);
    assert((await box.inputValue()).includes(`${kind} /atlas/export`));
    await box.fill(`My ${kind} draft`);
    await reload();
    await expect(box).toHaveValue(`My ${kind} draft`);
  }
  await page.locator('nav [href="/conversations"]').click();
  await page.waitForFunction(() => document.querySelector('.chat-composer textarea')?.value === 'Unrelated new draft');
  assert.deepEqual(posts, []);
});

test('note paths complete in place, and literals stay literal', async ({ chat }) => {
  const { page, visit, reload, shot, box, paths, selectedPath, noPaths, checkInline } = chat;
  await convergence(chat);
  await visit('/conversations?new=1');
  await box.fill('/');
  await paths.waitFor();
  await expect(paths.getByText('/alpha/conver', { exact: true })).toHaveCount(0);
  await box.pressSequentially('conver');
  await expect(selectedPath).toHaveText(/\/atlas\/gate\/convergence[\s\S]*Review changes/, { useInnerText: true });
  await box.press('ArrowDown');
  await expect(selectedPath).toHaveText(/\/billing\/gate\/convergence[\s\S]*Reconcile account/, { useInnerText: true });
  await checkInline('/conver');
  await shot('note-paths');
  await box.press('Escape');
  await noPaths();
  await box.press('Enter');
  await expect(box).toHaveValue('/conver\n');
  const scopeReads = [];
  const trackScopes = req => {
    if (new URL(req.url()).pathname === '/v1/scopes') scopeReads.push(req);
  };
  page.on('request', trackScopes);
  await box.pressSequentially('/go');
  await paths.getByText('/atlas/go.mod').waitFor();
  await box.press('.');
  await noPaths();
  await box.pressSequentially('mod');
  await paths.getByText('/atlas/go.mod').waitFor();
  assert.equal(scopeReads.length, 1);
  await box.press('Enter');
  await noPaths();
  await box.press('.');
  await expect(box).toHaveValue('/conver\n/atlas/go.mod.');
  await noPaths();
  assert.equal(scopeReads.length, 1, 'punctuation after completion must not start a lookup');
  for (const literal of ['https://example.org/conver', '//example.org/conver', 'a/conver', '1/2',
                         'https://example.org?q=(/conver', 'See //example.org?q=(/conver']) {
    await box.fill(literal);
    await noPaths();
    await box.press('Enter');
    await expect(box).toHaveValue(literal + '\n');
  }
  page.off('request', trackScopes);
  assert.equal(scopeReads.length, 1, 'literal URLs must not start a lookup');
  await box.fill('Literal /conver');
  await paths.waitFor();
  await box.press('Home');
  await box.press('Enter');
  await expect(box).toHaveValue('\nLiteral /conver');
  const beforePath = 'Check /atlas/import first.\nThen 🔎 (';
  const afterPath = '). Keep this suffix.';
  await box.fill(beforePath + 'obsolete' + afterPath);
  await box.evaluate((el, n) => el.setSelectionRange(n, n), beforePath.length);
  await box.pressSequentially('/bill/verg');
  await selectedPath.getByText('/billing/gate/convergence').waitFor();
  await expect(paths.getByRole('option')).toHaveCount(1);
  await box.press('Enter');
  await noPaths();
  const completed = beforePath + '/billing/gate/convergence';
  await expect(box).toHaveValue(completed + afterPath);
  assert(await box.evaluate(el => el === document.activeElement));
  await box.press('Control+z');
  await checkDraft(chat, beforePath + '/bill/vergobsolete' + afterPath);
  await box.press('Control+y');
  await checkDraft(chat, completed + afterPath);
  await noPaths();
  await page.keyboard.type(' now');
  await checkDraft(chat, completed + ' now' + afterPath);
  await reload();
  await expect(box).toHaveValue(completed + ' now' + afterPath);
});

test('completion keeps to its line, and never to Send', async ({ chat }) => {
  const { page, posts, visit, box, send, thumb, pastePNG, paths, selectedPath, noPaths, partialPath, checkInline } = chat;
  await convergence(chat);
  await visit('/conversations?new=1');
  // Pasting an image moves the field even though the viewport hasn't changed.
  await box.fill('Look at /');
  await paths.waitFor();
  const beforePaste = await partialPath.boundingBox();
  await pastePNG();
  await thumb.waitFor();
  assert((await partialPath.boundingBox()).y > beforePaste.y);
  await checkInline('/');
  await thumb.click();
  await thumb.waitFor({ state: 'detached' });

  // Put the second suggestion over Send. Its removal after the first click
  // must not let the second click through to the exposed button.
  const widePrefix = 'W'.repeat(34) + ' ';
  await box.fill(widePrefix + '/conver');
  const secondOption = paths.getByRole('option').nth(1);
  await secondOption.waitFor();
  const sendRect = await send.boundingBox(), optionRect = await secondOption.boundingBox();
  const x = sendRect.x + sendRect.width / 2;
  const y = (Math.max(sendRect.y, optionRect.y) + Math.min(sendRect.y + sendRect.height, optionRect.y + optionRect.height)) / 2;
  assert(x > optionRect.x && x < optionRect.x + optionRect.width && y > sendRect.y && y < sendRect.y + sendRect.height);
  assert(y > optionRect.y && y < optionRect.y + optionRect.height);
  await page.mouse.dblclick(x, y, { delay: 75 });
  await noPaths();
  assert(await send.evaluate((el, [x,y]) => el.contains(document.elementFromPoint(x,y)), [x,y]));
  await checkDraft(chat, widePrefix + '/billing/gate/convergence');
  await box.clear();

  // Keep the last keyboard choice visible as the viewport shortens.
  await page.setViewportSize({ width: 375, height: 640 });
  await box.fill('See /');
  await paths.waitFor();
  await box.press('ArrowUp');
  const lastPath = await paths.getByRole('option').last().getAttribute('data-path');
  await expect(selectedPath).toHaveAttribute('data-path', lastPath);
  await page.setViewportSize({ width: 375, height: 360 });
  await page.waitForFunction(() => {
    const list = document.querySelector('#note-options');
    const bounds = list.getBoundingClientRect();
    const item = list.querySelector('[aria-selected=true]').getBoundingClientRect();
    return bounds.height < 110 && item.top >= bounds.top && item.bottom <= bounds.bottom;
  });
  await box.press('Enter');
  await expect(box).toHaveValue('See ' + lastPath);
  await box.clear();
  await page.setViewportSize({ width: 1280, height: 840 });
  assert.deepEqual(posts, []);
});

test('a second tap or a repeated key sends nothing more', async ({ browser, fab }) => {
  // A finger can travel farther than the mouse proximity guard between taps.
  const posts = [];
  const touch = await browser.newPage({ baseURL: fab, viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true });
  const capture = req => { if (req.method() !== 'GET') posts.push(req.url()); };
  touch.on('request', capture);
  await touch.goto('/conversations?new=1', { waitUntil: 'domcontentloaded' });
  const touchBox = touch.locator('.chat-composer textarea');
  await touchBox.fill('Look at /');
  await touch.locator('#note-options').waitFor();
  await touch.evaluate(() => document.fonts.ready);
  const touchSend = touch.getByRole('button', { name: 'Send', exact: true });
  const rect = await touchSend.boundingBox();
  const tx = rect.x + rect.width / 2, ty = rect.y + rect.height / 2;
  // The browser counts two taps as one double tap by when they happened, so say
  // when: 100ms apart, however long a busy runner takes between them.
  const input = await touch.context().newCDPSession(touch);
  const start = Date.now() / 1000;
  const tap = (x, y, at) => Promise.all([
    input.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y }], timestamp: start + at }),
    input.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [], timestamp: start + at + 0.01 }),
  ]);
  await tap(tx, ty, 0);
  await expect(touchBox).toHaveValue(/^Look at \/.+/);
  await touch.waitForTimeout(100);
  assert(await touchSend.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [tx + 14, ty]));
  await touch.evaluate(() => document.addEventListener('submit', () => { window.submitted = true; }, true));
  await touch.evaluate(() => window.addEventListener('click', () => { window.tapped = true; }, { capture: true, once: true }));
  await tap(tx + 14, ty, 0.1);
  await touch.waitForFunction(() => window.tapped);
  assert.equal(await touch.evaluate(() => !!window.submitted), false);
  await expect(touchBox).toHaveValue(/^Look at \/.+/);

  // A lost reply must leave the warning uncovered, even if a repeated
  // Ctrl+Enter reaches the filter before the busy render removes it.
  assert.deepEqual(posts, []);
  await touch.setViewportSize({ width: 420, height: 640 });
  let attempts = 0;
  await touch.route('**/v1/conversations', route => {
    if (route.request().method() !== 'POST') return route.continue();
    attempts++;
    return route.abort();
  });
  await touchBox.fill('Check history first');
  await touch.locator('.model-trigger').press('Enter');
  const searchModel = touch.getByRole('combobox', { name: 'Chief model' });
  await searchModel.fill('gemini');
  await searchModel.evaluate(el => {
    for (const repeat of [false, true]) {
      el.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', ctrlKey: true, repeat, bubbles: true, cancelable: true }));
    }
  });
  const unknown = touch.getByText(/Outcome unknown/);
  await unknown.waitFor();
  assert.equal(attempts, 1);
  await expect(searchModel).toHaveCount(0);
  assert(await unknown.evaluate(el => {
    const r = el.getBoundingClientRect();
    return el.contains(document.elementFromPoint(r.x + r.width / 2, r.y + r.height / 2));
  }));
  await expect(touchBox).toHaveValue('Check history first');
});

test('the field grows, and the model menu fits beneath it', async ({ chat }) => {
  const { page, visit, reload, button, box, checkGrowth, trigger, picker, effort } = chat;
  await visit('/conversations?new=1');
  await checkGrowth(box);
  await box.press('Control+Enter'); // blank
  const wrapped = 'Next milestone and date. '.repeat(9);
  await box.fill(wrapped);
  const desktopHeight = await height(box);
  await page.setViewportSize({ width: 375, height: 640 });
  const mobileHeight = await height(box);
  assert(mobileHeight > desktopHeight);
  await reload();
  await expect(box).toHaveValue(wrapped);
  await page.evaluate(() => document.fonts.ready);
  assert.equal(await height(box), mobileHeight);
  await checkPicker(chat);
  await trigger.click();
  const menu = await page.getByRole('dialog', { name: 'Chief model and effort' }).boundingBox();
  assert(menu.x >= 0 && menu.x + menu.width <= 375 && menu.y >= 0 && menu.y + menu.height <= 640);
  await picker.press('Tab');
  assert(await effort.evaluate(el => el === document.activeElement));
  await page.keyboard.press('ArrowDown');
  await page.keyboard.press('ArrowDown');
  await expect(effort).toHaveValue('minimal');
  await button('Reset model and effort').click();
  await page.setViewportSize({ width: 1280, height: 840 });
  await checkPicker(chat);
});

test('a saved effort the model lost must be chosen again', async ({ chat, fab }) => {
  const { page, posts, visit, reload, button, box, send, trigger, picker, effort } = chat;
  await visit('/conversations?new=1');
  await box.fill('What needs attention today?');
  await page.waitForFunction(() => sessionStorage.getItem('fab-conversation-drafts'));
  // An older tab may restore an effort the current catalog doesn't allow.
  // Don't offer new levels while loading or silently send a hidden value.
  await page.evaluate(() => {
    const key = 'fab-conversation-drafts';
    const drafts = JSON.parse(sessionStorage.getItem(key));
    drafts['/conversations'].choice = { model: 'gpt-4.1', provider: '', effort: 'high' };
    sessionStorage.setItem(key, JSON.stringify(drafts));
  });
  let releaseCatalog;
  const delayedCatalog = new Promise(resolve => { releaseCatalog = resolve; });
  await page.route('**/v1/models', async route => { await delayedCatalog; await route.continue(); }, { times: 1 });
  await reload();
  await trigger.click();
  await expect(effort).toBeDisabled();
  await expect(effort).toHaveValue('high');
  releaseCatalog();
  await page.getByText(/doesn’t support the saved effort/).waitFor();
  await expect(send).toBeDisabled();
  await picker.press('Control+Enter');
  await effort.selectOption('');
  await expect(send).toBeEnabled();
  await expect(effort).toBeDisabled();
  await button('Reset model and effort').click();
  const [homeTab] = await Promise.all([
    page.context().waitForEvent('page'), page.locator('.chat-new a[href="/"]').press('Control+Enter'),
  ]);
  await homeTab.waitForURL(`${fab}/`);
  await homeTab.close();
  assert.deepEqual(posts, []);
});

test('a click through a closing menu lands safely', async ({ chat }) => {
  const { page, posts, visit, button, box, send, trigger, picker, effort } = chat;
  const fresh = 'What needs attention today?';
  await visit('/conversations?new=1');
  // On a short viewport a filtered result sits over the message field.
  // Immediately click through its old footprint and start typing.
  await page.setViewportSize({ width: 1280, height: 720 });
  await box.clear();
  // Reopening and choosing another provider in the same spot is safe too.
  for (const provider of ['github-copilot', 'openai-codex']) {
    await trigger.click();
    await picker.fill(`gpt-5.3-codex ${provider}`);
    await page.locator('model-menu [role=option]:only-child').click();
    await expect(trigger).toHaveAttribute('title', `gpt-5.3-codex via ${provider}`);
    await box.click();
    await page.keyboard.type('Draft');
    await expect(box).toHaveValue('Draft');
    await box.clear();
  }
  await box.fill(fresh);

  // Reset sits over Send. The second click must not start a conversation
  // when the menu vanishes after the first.
  await trigger.click();
  await effort.selectOption('high');
  const resetPicker = button('Reset model and effort');
  const resetRect = await resetPicker.boundingBox();
  // WebKit reports two taps as independent clicks (detail 1). Drift
  // farther than the proximity guard, to the first pixel row of Reset.
  const resetX = resetRect.x + resetRect.width / 2, resetY = resetRect.y + resetRect.height / 2;
  const edgeY = Math.floor(resetRect.y);
  assert(resetRect.width > 14);
  await page.mouse.click(resetX + 7, resetY);
  await picker.waitFor({ state: 'hidden' });
  await page.waitForTimeout(100);
  assert(await send.evaluate((el, [x, y]) => el.contains(document.elementFromPoint(x, y)), [resetX - 7, edgeY]));
  await page.mouse.click(resetX - 7, edgeY);
  await expect(page.locator('.chat-composer textarea:disabled')).toHaveCount(0);
  await expect(box).toHaveValue(fresh);
  assert.deepEqual(posts, []);
});

test('a paused turn keeps its composer in reach', async ({ chat }) => {
  const {
    page, visit, button, shot, box, send, upload, checkFooter, checkGrowth, thumb, pastePNG, partialPath,
    checkInline,
  } = chat;
  await convergence(chat);
  await visit('/conversations?new=1');
  await box.fill('What needs attention today?');
  await box.press('Control+Enter');
  await button('Interrupt').waitFor();
  await shot('interrupt-running');
  await box.fill('Include the sales totals.');
  await send.waitFor();
  await shot('interrupt-draft');
  await box.clear();
  await button('Interrupt').waitFor();
  await page.setViewportSize({ width: 320, height: 568 });
  await checkFooter(button('Interrupt'));
  await button('Interrupt').click();
  await page.setViewportSize({ width: 1280, height: 840 });
  await button('Resume').waitFor();
  await checkGrowth(box);
  await page.setViewportSize({ width: 375, height: 640 });
  await box.fill('a line\n'.repeat(60));
  await box.press('Control+a');
  await box.press('Control+x');
  await box.press('Control+v');
  await expect(box).toHaveValue('a line\n'.repeat(60));
  await page.waitForFunction(() => {
    const el = document.querySelector('.chat-composer textarea');
    // Chromium can leave a few pixels of leading below the visible caret.
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 8;
  });
  await box.pressSequentially('Review /conver');
  await checkInline('/conver');
  assert.equal(await page.locator('.note-mirror').evaluate(el => el.scrollTop), await box.evaluate(el => el.scrollTop));
  await box.evaluate(el => { el.scrollTop = 0; });
  await partialPath.waitFor({ state: 'detached' });
  await box.press('ArrowUp');
  assert(await box.evaluate(el => el.selectionStart < el.value.length && el.scrollTop > 0));
  assert(await send.evaluate(inFooter));
  // A draft with images can't queue. Don't strand the paused turn behind
  // a disabled Send, even with a full textarea and a narrow viewport.
  await checkFooter(send);
  const [chooser] = await Promise.all([page.waitForEvent('filechooser'), upload.click()]);
  await chooser.setFiles(previewPNG);
  await button('Resume').waitFor();
  assert(await button('Resume').evaluate(inFooter));
  await page.setViewportSize({ width: 320, height: 568 });
  await checkFooter(button('Resume'));
  assert(await button('Resume').evaluate(inFooter));
  await thumb.click();
  await send.waitFor();
  // A pasted image lowers the reply height cap. Unlike deliberate scrolling,
  // that resize must keep both the focused line and completion visible.
  await box.fill('hello\n'.repeat(25) + '/conver');
  await checkInline('/conver');
  const beforeShrink = await box.boundingBox();
  await pastePNG();
  await thumb.waitFor();
  await checkInline('/conver');
  const afterShrink = await box.boundingBox(), anchor = await partialPath.boundingBox();
  assert(afterShrink.height < beforeShrink.height);
  assert(anchor.y >= afterShrink.y && anchor.y + anchor.height <= afterShrink.y + afterShrink.height + 1);
  await box.press('Enter');
  await expect(box).toHaveValue('hello\n'.repeat(25) + '/atlas/gate/convergence');
  await thumb.click();
  await send.waitFor();
  // Two pastes in one event loop turn: the second arrives before FileReader completes.
  let pasteWarning;
  page.once('dialog', async dialog => {
    pasteWarning = dialog.message();
    await dialog.dismiss();
  });
  await box.evaluate(el => {
    const clipboardData = new DataTransfer();
    clipboardData.items.add(new File(['preview'], 'paste.png', {type: 'image/png'}));
    for (let i = 0; i < 2; i++) {
      el.dispatchEvent(new ClipboardEvent('paste', {bubbles: true, clipboardData}));
    }
  });
  assert.match(pasteWarning, /paste again/i);
  await thumb.click();
  await send.waitFor();
  await page.setViewportSize({ width: 1280, height: 840 });
});

test('a model for a new conversation, saved with its draft', async ({ chat }) => {
  const { page, visit, reload, button, box, trigger, picker, effort } = chat;
  const { writes } = await mockThreads(page);
  await visit('/conversations?new=1');
  await box.fill('Review the migration plan');
  const model = 'anthropic/claude-opus-4.6';
  await trigger.press('Enter');
  assert(await picker.evaluate(el => el === document.activeElement));
  await picker.fill(model);
  await page.getByRole('option', { name: /OpenRouter/ }).first().waitFor();
  await picker.press('Enter');
  assert(await trigger.evaluate(el => el === document.activeElement));
  await trigger.click();
  await effort.selectOption('high');
  await picker.fill('not-in-the-catalogue');
  await page.getByText('No matching models').waitFor();
  await picker.press('Enter');
  await picker.press('Escape');
  await checkPicker(chat);
  await reload();
  await trigger.filter({ hasText: /Claude Opus 4.6.*OpenRouter.*High/ }).waitFor();
  await trigger.click();
  await expect(picker).toHaveValue('');
  await expect(effort).toHaveValue('high');
  await box.click();
  await picker.waitFor({ state: 'hidden' });
  assert.deepEqual(writes, []);
  await trigger.click();
  await picker.fill('gemini-2.5-flash');
  await page.locator('model-options [role=option]').first().waitFor();
  await picker.press('Control+Enter'); // Send the saved choice, not the highlighted result.
  await page.waitForURL('/conversations/new-42');
  await button('Interrupt').waitFor();
  assert.deepEqual(writes, [{ id: undefined, action: undefined, body: { text: 'Review the migration plan', model, provider: 'openrouter', effort: 'high' } }]);
});

test('the last words typed survive leaving a busy page', async ({ chat }) => {
  const { page, posts, visit, reload, box, send, trigger, picker, effort, idOf } = chat;
  const thread = '/conversations/' + await idOf(saved);
  const stored = () => page.evaluate(() => sessionStorage.getItem('fab-conversation-drafts') ?? '');
  await visit('/conversations?new=1');
  await trigger.click();
  await effort.selectOption('high');
  await picker.press('Escape');
  await expect.poll(stored).toContain('high');
  // Elm's ports wait for a timer, which a busy page runs late: here, never.
  await page.addInitScript(() => {
    const later = window.setTimeout;
    window.setTimeout = (f, ms, ...args) => ms ? later(f, ms, ...args) : 0;
  });
  await reload();
  // One with a model saved, one with nothing saved yet.
  for (const path of ['/conversations', thread]) {
    await visit(path);
    await box.pressSequentially('Work through these');
    assert(!(await stored()).includes('Work'));
    await reload();
    await expect(box).toHaveValue('Work through these');
    await box.fill('');
    await reload();
    await expect(box).toHaveValue('');
  }
  await visit('/conversations?new=1');
  await expect(trigger).toHaveText(/High/);
  // Sent, but the page went before it heard so: a warning, not a retry.
  await page.route('**/v1/conversations', route => route.request().method() === 'POST' ? undefined : route.fallback());
  await box.pressSequentially('Send this once');
  await send.click();
  await expect.poll(() => posts.length).toBe(1);
  await reload();
  await expect(box).toHaveValue('Send this once');
  await page.getByText(/Outcome unknown/).waitFor();
});

test('Back keeps the drafts of both conversations', async ({ chat }) => {
  const { page, visit, reload, link, history, box } = chat;
  await mockThreads(page);
  // These are separate documents, not SPA transitions. Back restores A's
  // frozen Elm app, which hasn't seen B's edits.
  await visit('/conversations/a-1');
  await box.fill('Draft A');
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  await visit('/conversations/b_2');
  await box.fill('Draft B');
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await expect(box).toHaveValue('Draft A');
  await box.fill('Edit A');
  await link('b_2').click();
  await history.getByText(/slow test/).waitFor();
  await expect(box).toHaveValue('Draft B');
  await reload();
  await expect(box).toHaveValue('Draft B');
  await box.fill('');
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await expect(box).toHaveValue('Edit A');
  await box.fill('');
});

test('a late receipt leaves the next draft alone', async ({ chat }) => {
  const { page, visit, reload, history, box, send } = chat;
  const mock = await mockThreads(page);
  const { writes } = mock;
  // The first document's send must not clear a newer edit to the same key.
  await visit('/conversations/a-1?first');
  await box.fill('Slow send');
  mock.hold = Promise.withResolvers();
  const started = page.waitForRequest(r => new URL(r.url()).pathname.endsWith('/a-1/messages') && r.method() === 'POST');
  await send.click();
  await started;
  await visit('/conversations/a-1');
  await expect(box).toHaveValue('Slow send');
  await box.fill('Unsent after submit');
  await page.evaluate(() => window.addEventListener('pageshow', e => { window.restored = e.persisted; }));
  mock.hold.resolve();
  await page.goBack({ waitUntil: 'commit' });
  await page.waitForFunction(() => location.search === '?first');
  await history.getByText('Slow send').waitFor();
  await expect(box).toHaveValue('Unsent after submit');
  await page.goForward({ waitUntil: 'commit' });
  await page.waitForFunction(() => window.restored);
  await expect(box).toHaveValue('Unsent after submit');
  await reload();
  await expect(box).toHaveValue('Unsent after submit');
  assert.equal(writes.length, 1);
});

// Two notes with one basename, an earlier hit on a parent, and a dotted name.
async function convergence({ postJSON }) {
  for (const [id, text] of [
    ['alpha/conver/check', 'Check the inputs'],
    ['atlas/gate/convergence', 'Review changes since the last round'],
    ['billing/gate/convergence', 'Reconcile account totals'],
    ['atlas/go.mod', 'Dependency versions'],
  ]) {
    await postJSON('/v1/notes', { id, text, kind: 'DECISION' });
  }
}

// The message, on the page and in the storage a reload reads.
async function checkDraft({ page, box }, expected) {
  await expect(box).toHaveValue(expected);
  await page.waitForFunction(body => JSON.parse(sessionStorage.getItem('fab-conversation-drafts'))['/conversations'].body === body, expected);
}

// The model's button sits right below the new message, its menu closed.
async function checkPicker({ page, send, trigger, picker, effort, checkFooter }) {
  await checkFooter(send);
  const card = await page.locator('.chat-new .card').boundingBox();
  const modelBox = await trigger.boundingBox();
  assert(modelBox.y > card.y + card.height && modelBox.height <= 36);
  assert(Math.abs(modelBox.x + modelBox.width - card.x - card.width) < 1);
  assert(!await picker.isVisible() && !await effort.isVisible());
}
