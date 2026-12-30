// Many proposals beside a conversation: finding one, reading it as the chief
// rewrites it, and accepting several at once.
import assert from 'node:assert/strict';
import { api, expect, previewPNG, test } from '../chat.mjs';

const chief = { 'X-Fab-Client': 'chief', 'X-Fab-Persistent': '1' };
const paragraphs = (n, of = i => `Paragraph ${i} says what the export keeps, and why it matters to those who read it.`) =>
  Array.from({ length: n }, (_, i) => of(i)).join('\n\n');
const long = { id: 'orders/export', kind: 'TASK', text: 'Export orders\n\n' + paragraphs(30) };
const task = (id, more = {}) => ({ id, kind: 'TASK', text: 'Plan ' + id, ...more });
const box = locator => locator.boundingBox();
const top = async locator => (await box(locator)).y;

// The chief's next version of a pending draft, whoever wrote the last.
const revise = async ({ getJSON, postJSON }, path, note) => {
  const { version } = (await getJSON(path)).find(p => p.note.id === note.id && p.state === 'pending');
  return postJSON(path, { turn: 1, version, note }, chief);
};
const passage = (panel, text) => panel.locator('.markdown').getByText(text);

test('a pile leaves room to read and decide, at every size', async ({ chat }) => {
  const { page, history, box: composer, panel, rows, openDraft, button, shot, probe } = chat;
  const notes = [long, ...Array.from({ length: 28 }, (_, i) => task(`orders/${i < 14 ? 'format' : 'delivery/retries'}/part-${i}`))];
  await probe(notes);
  await expect(panel.locator('.review-group')).toHaveText(['/orders/', '/orders/format/', '/orders/delivery/retries/']);
  const text = panel.locator('.draft-scroll'), accept = button('Accept');
  const readable = async least => {
    assert((await box(text)).height >= least, `${(await box(text)).height} to read in`);
    await expect(accept).toBeInViewport({ ratio: 1 });
    assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth));
    assert(await panel.evaluate(el => el.scrollWidth <= el.clientWidth));
  };
  for (const [width, height, least] of [[1920, 1080, 450], [1280, 720, 200]]) {
    await page.setViewportSize({ width, height });
    await expect(page.locator('.chat-index')).toBeVisible();
    await expect(composer).toBeInViewport();
    await readable(least);
    await panel.locator('.review-fold').click();
    await expect(rows).toHaveCount(0);
    await readable(least + 130);
    await panel.locator('.review-fold').click();
    await expect(rows).toHaveCount(29);
  }
  await page.setViewportSize({ width: 1000, height: 768 });
  await expect(history).toBeVisible();
  await page.locator('#review-toggle').click();
  await expect(history).toBeHidden();
  await expect(page.locator('.chat-index')).toBeVisible();
  await readable(200);
  await button('Close panel').click();
  await expect(history).toBeVisible();

  await page.setViewportSize({ width: 375, height: 740 });
  await page.locator('#review-bar').click();
  await expect(rows.nth(28)).toBeAttached();
  await expect(text).toBeHidden();
  await shot('pile-phone-list');
  await openDraft(long.id);
  await expect(rows.first()).toBeHidden();
  await readable(450);
  await shot('pile-phone-note');
  await button('Next proposal').click();
  await panel.locator('[data-draft="orders/format/part-0"]').waitFor();
});

test('a revision keeps the passage being read where it is', async ({ chat }) => {
  const { panel, button, noteText, probe } = chat;
  const path = await probe([long]);
  await expect(panel.locator('.draft-history, .draft-changed')).toHaveCount(0);
  const reading = passage(panel, 'Paragraph 15 says');
  await reading.evaluate(el => el.scrollIntoView({ block: 'center' }));
  const place = await top(reading), accept = await box(button('Accept'));

  // One edit above what he reads, which makes it longer, and one below.
  const edited = long.text
    .replace('Paragraph 3 says', 'Paragraph 3, after a much longer look at every caller of it, says')
    .replace('Paragraph 14 says what', 'Paragraph 14 says exactly what') + '\n\nAnd a last word.';
  await revise(chat, path, { ...long, text: edited });
  const changed = panel.locator('.draft-changed');
  await expect(changed).toContainText(/Updated .+: 3 changes/);
  assert(Math.abs(await top(reading) - place) <= 1, `${place} → ${await top(reading)}`);
  assert.deepEqual(await box(button('Accept')), accept);
  // The text as it is, marked where it changed. The words are a click away.
  await expect(panel.locator('.chg')).toHaveCount(3);
  await expect(panel.locator('.diff')).toHaveCount(0);
  await changed.click();
  await expect(panel.locator('ins.diff')).toHaveText([', after a much longer look at every caller of it,', 'exactly', 'And a last word.']);
  assert(Math.abs(await top(reading) - place) <= 1, 'the edits in place');
  await changed.click();
  await expect(panel.locator('.diff')).toHaveCount(0);

  // Replaced whole: say so, not where.
  await revise(chat, path, { ...long, text: 'Drop the export\n\nNobody has asked for it since the spring. Remove its page, its job and its settings.' });
  await expect(changed).toContainText('Rewritten');
  await expect(panel.locator('.chg')).toHaveCount(0);
  await passage(panel, 'Nobody has asked for it').waitFor();
  await expect(noteText).toHaveCount(0);
});

test('a removed passage leaves a mark, not a hole', async ({ chat }) => {
  const { panel, probe } = chat;
  const note = { ...long, text: long.text + '\n\n- First bullet\n- Second bullet\n- Third bullet\n- Fourth bullet' };
  const path = await probe([note]);
  // Between two passages, and what is usual between two like them.
  const gap = async (from, to) => {
    const above = await box(passage(panel, from));
    return await top(passage(panel, to)) - above.y - above.height;
  };
  const usual = await gap('Paragraph 7 says', 'Paragraph 8 says'), bullets = await gap('First bullet', 'Second bullet');
  await revise(chat, path, { ...note, text: note.text.replace(/Paragraph 5 says.*\n\n/, '').replace('- Second bullet\n', '') });
  await expect(panel.locator('.draft-changed')).toContainText('2 changes');
  await expect(panel.locator('.chg-gone')).toHaveCount(2);
  assert(Math.abs(await gap('Paragraph 4 says', 'Paragraph 6 says') - usual) <= 1);
  assert(Math.abs(await gap('First bullet', 'Third bullet') - bullets) <= 1);
});

test('adding to a short draft marks what was added', async ({ chat }) => {
  const { panel, probe } = chat;
  const note = task('orders/short', { text: 'Export orders\n\nOne file a day.' });
  const path = await probe([note]);
  await revise(chat, path, { ...note, text: note.text + '\n\n' + paragraphs(4) });
  await expect(panel.locator('.draft-changed')).toContainText(/Updated .+: 4 changes/);
  await expect(panel.locator('.chg')).toHaveText([/^Paragraph 0/, /^Paragraph 1/, /^Paragraph 2/, /^Paragraph 3/]);
});

test('a revision that Markdown hides is shown all the same', async ({ chat }) => {
  const { panel, row, openDraft, probe } = chat;
  const a = { ...long, id: 'orders/a' }, b = { ...long, id: 'orders/b' };
  const path = await probe([a, b, task('orders/c')]);
  await openDraft('orders/b');
  await openDraft('orders/c');
  // Alone, and beside a change that he can see.
  await revise(chat, path, { ...a, text: a.text + '\n\n[INFO]: completed\n[WARN]: skipped' });
  await revise(chat, path, { ...b, text: b.text.replace('Paragraph 1 says', 'Paragraph 1 repeats') + '\n\n<!-- Drop the table first -->' });
  const changed = panel.locator('.draft-changed'), added = panel.locator('ins.diff');
  await expect(row('orders/a')).toContainText('Updated');
  await openDraft('orders/a');
  await expect(changed).toContainText('1 change since');
  await expect(panel.locator('.chg')).toHaveText(/\[INFO\]: completed\s+\[WARN\]: skipped/);
  await passage(panel, 'Paragraph 1 says').waitFor(); // the rest as ever
  await openDraft('orders/b');
  await expect(changed).toContainText('2 changes since');
  await changed.click();
  await expect(added).toHaveText(['repeats', /<!-- Drop the table first -->/]);
});

test('a change in front of him is not just now for ever', async ({ chat }) => {
  const { page, panel, probe } = chat;
  await page.clock.install();
  const path = await probe([long]);
  await revise(chat, path, { ...long, text: long.text + '\n\nAnd a last word.' });
  const changed = panel.locator('.draft-changed');
  await expect(changed).toContainText(/Updated .+: 1 change/);
  await page.clock.fastForward('03:00:30');
  await expect(changed).toContainText('Updated 3h ago: 1 change');
});

test('one that changed out of sight says so in the list, and since when inside', async ({ chat }) => {
  const { page, panel, row, openDraft, reload, probe } = chat;
  const a = { ...long, id: 'orders/a' }, b = { ...long, id: 'orders/b' };
  const path = await probe([a, b, task('orders/c')]);
  await openDraft('orders/b');
  await openDraft('orders/c');
  await revise(chat, path, { ...a, text: a.text.replace('Paragraph 2 says', 'Paragraph 2 repeats') });
  await revise(chat, path, { ...b, text: 'Start over\n\nWith something else entirely, in far fewer words.' });
  await expect(row('orders/a')).toContainText('Updated');
  await expect(row('orders/b')).toContainText('Rewritten');
  await openDraft('orders/a');
  const changed = panel.locator('.draft-changed');
  await expect(changed).toContainText('1 change since you last opened this');

  // The same in a page that wasn't open then.
  await reload();
  await expect(row('orders/b')).toContainText('Rewritten');
  await expect(row('orders/a')).not.toContainText('Updated');
  await openDraft('orders/b');
  await expect(changed).toContainText(/^Rewritten .*(ago|just now)/);
  await page.locator('.draft-history').click();
  await expect(panel.locator('.draft-version').last()).toContainText('you last saw this');
});

test('the history says who wrote each version and when', async ({ chat }) => {
  const { page, panel, button, noteText, reload, visit, getJSON, postJSON } = chat;
  const image = { type: 'image/png', data: previewPNG.buffer.toString('base64') };
  const { conversation, messages: [{ images }] } = await postJSON(api, { text: 'Draw it', uploads: [image] });
  const path = `${api}/${conversation.id}/proposals`;
  await postJSON(path.replace('/proposals', '/pause'), {});
  const drawn = { ...long, images: [{ ...images[0], caption: 'First sketch' }] };
  await postJSON(path, { turn: 1, note: drawn }, chief);
  await visit('/conversations/' + conversation.id);
  await button('Edit').click();
  await noteText.fill(long.text.replace('Paragraph 5 says', 'Paragraph 5 tells'));
  await button('Save draft').click();
  await button('Edited once').waitFor();
  const [{ note }] = await getJSON(path);
  await revise(chat, path, { ...drawn, text: note.text, images: [{ ...images[0], caption: 'Second sketch' }] });
  await panel.getByText('Edited 2 times').waitFor();
  await reload();

  const menu = panel.locator('.draft-history'), versions = panel.locator('.draft-version'), bar = panel.locator('.draft-viewing');
  await menu.click();
  await expect(versions).toHaveText([/^Chief\s*edited .*Latest$/, /^You\s*edited .*(ago|just now)/, /^Chief\s*proposed .*(ago|just now)/]);
  await page.keyboard.press('Escape');
  await expect(versions).toHaveCount(0);
  await menu.click();
  await versions.nth(1).click();
  await expect(bar).toContainText(/^You edited .*(ago|just now) · /);
  await expect(panel.locator('ins.diff')).toHaveText('tells');
  await expect(button('Accept')).toHaveCount(0); // it isn't what he'd accept
  await button('Newer').click();
  await expect(panel.locator('.draft-fields')).toHaveText(/Images\s*1\. First sketch[^]*1\. Second sketch/, { useInnerText: true });
  await expect(button('Newer')).toBeDisabled();
  await button('Older').click();
  await button('Older').click();
  await expect(bar).toContainText('Chief proposed');
  await expect(button('Older')).toBeDisabled();
  await passage(panel, 'Paragraph 5 says').waitFor();
  await button('Back to latest').click();
  await passage(panel, 'Paragraph 5 tells').waitFor();

  // Opening it again asks again.
  const { versions: kept } = await getJSON(`${path}/0/versions`);
  await page.route('**/proposals/0/versions', route => route.fulfill({ status: 503, json: { error: 'busy' } }), { times: 1 });
  await reload();
  await menu.click();
  await panel.getByText('Can’t load its history: busy').waitFor();
  await menu.press('Enter'); // clicks as quick as these would count as one
  await expect(menu).toHaveAttribute('aria-expanded', 'false');
  await menu.press('Enter');
  await expect(versions).toHaveCount(3);

  // A draft from before fab kept them.
  await page.route('**/proposals/0/versions', route => route.fulfill({ json: { versions: [{ ...kept[0], author: '', at: undefined }, kept[2]] } }));
  await reload();
  await menu.click();
  await expect(versions.last()).toHaveText(/^Not recorded\s*proposed at an unknown time/);
});

test('an edit survives the chief’s own, and goes on top of it', async ({ chat }) => {
  const { page, panel, button, noteText, getJSON, probe } = chat;
  const path = await probe([{ ...long, blockedBy: [] }]);
  await button('Edit').click();
  const mine = long.text.replace('Paragraph 0 says', 'Paragraph 0 must say');
  await noteText.fill(mine);
  await noteText.evaluate(el => { el.setSelectionRange(20, 20); });
  await revise(chat, path, { ...long, text: long.text.replace('Paragraph 9 says', 'Paragraph 9 denies') });
  await expect(panel.locator('.review-needs')).toContainText('The chief changed this while you were editing. Your text is untouched.');
  await expect(noteText).toHaveValue(mine);
  await expect(noteText).toBeFocused();
  assert.equal(await noteText.evaluate(el => el.selectionStart), 20);
  await button('Show their change').click();
  await expect(panel.locator('.draft-theirs ins')).toHaveText('denies');
  await button('Save mine on top').click();
  await panel.getByText('Edited 2 times').waitFor();
  await passage(panel, 'Paragraph 0 must say').waitFor();
  await passage(panel, 'Paragraph 9 says').waitFor();
  assert.equal((await getJSON(path))[0].note.text, mine);
  // Theirs is one step back.
  await panel.locator('.draft-history').click();
  await panel.locator('.draft-version').nth(1).click();
  await expect(panel.locator('ins.diff')).toHaveText('denies');
  await page.keyboard.press('Escape');
});

test('several are accepted in the order they need, whatever the chief’s', async ({ chat }) => {
  const { page, otherWrites, panel, rows, row, button, noteText, openDraft, pendingCount, getJSON, postJSON, shot } = chat;
  await postJSON('/v1/notes', task('orders/old'));
  await postJSON('/v1/notes', task('orders/moving'));
  const { conversation } = await postJSON(api, { text: 'Split the export' });
  const path = `${api}/${conversation.id}/proposals`;
  await postJSON(path.replace('/proposals', '/pause'), {});
  for (const data of [
    { note: task('orders/page', { blockedBy: ['orders/file'] }) },
    { note: { id: 'orders/file/kind', kind: 'QUESTION', text: 'Which kind?', options: ['CSV', 'JSON'] } },
    { note: task('orders/file', { blockedBy: ['orders/query'] }) },
    { note: { id: 'orders/old' }, operation: 'deletion', reason: 'Superseded.' },
    { note: { id: 'orders/moving' }, operation: 'move', to: 'orders/moved', reason: 'A better name.' },
    { note: task('orders/query') },
    { note: task('orders/edited') },
  ]) await postJSON(path, { turn: 1, ...data }, chief);
  await chat.visit('/conversations/' + conversation.id);
  await pendingCount(7);
  await openDraft('orders/edited');
  await button('Edit').click();
  await noteText.fill('Not done with this');

  // It names what is missing, whatever that is waiting on in turn.
  const pick = id => row(id).getByRole('checkbox'), foot = panel.locator('.review-bulk');
  await pick('orders/page').check();
  await expect(foot).toContainText('This waits for file, query, not selected.');
  await expect(button('Accept 1')).toBeDisabled();
  await button('Select them too').click();
  await expect(foot).not.toContainText('waits for');
  await expect(button('Accept 3')).toBeEnabled();
  await button('Clear').click();
  await expect(foot).toHaveCount(0);

  // What needs its own decision isn't among them, and is named.
  await expect(pick('orders/old')).toHaveCount(0);
  await panel.getByLabel('Select all 5').check();
  await expect(foot).toContainText('1 question is saved for later, unanswered. 1 note moves. Accepted in the order they depend on each other. Nothing starts.');
  await expect(foot).toContainText('Left out, each needs its own decision: old (deletion), edited (unsaved edits).');
  await shot('bulk');
  const sent = [];
  page.on('request', r => { if (r.url().endsWith('/proposals/accept')) sent.push(r.postDataJSON().note.id); });
  await button('Accept 5').click();
  await expect(foot).toContainText('5 accepted. Nothing was started.');
  assert.deepEqual(sent, ['orders/query', 'orders/file', 'orders/page', 'orders/file/kind', 'orders/moving']);
  await expect(row('orders/file/kind')).toContainText('Unanswered');
  await expect(noteText).toHaveValue('Not done with this');
  assert.deepEqual((await getJSON(path)).map(p => p.state), ['accepted', 'accepted', 'accepted', 'pending', 'accepted', 'accepted', 'pending']);
  assert.deepEqual(otherWrites, []);
  await button('Done').click();
  await expect(rows).toHaveCount(2);
});

test('a refusal and a lost reply are told apart, and only the first is tried again', async ({ chat }) => {
  const { page, panel, row, button, openDraft, getJSON, probe } = chat;
  const path = await probe([task('orders/lost'), task('orders/refused'), task('orders/after', { blockedBy: ['orders/refused'] }), task('orders/last')]);
  const sent = [], reading = Promise.withResolvers();
  let refuse = true;
  await page.route('**/proposals/accept', async route => {
    const { id } = route.request().postDataJSON().note;
    sent.push(id);
    if (id === 'orders/refused' && refuse) return route.fulfill({ status: 409, json: { error: 'Its scope is being moved' } });
    if (id !== 'orders/lost') return route.continue();
    // Nothing says yet what came of it.
    await page.route(url => url.pathname === path.replace('/proposals', ''), async r => { await reading.promise; await r.continue(); });
    await route.fetch();
    return route.abort('connectionreset');
  });
  await panel.getByLabel('Select all 4').check();
  await button('Accept 4').click();
  const foot = panel.locator('.review-bulk');
  await expect(foot).toContainText('1 accepted. 1 needs another look. 1 waits for another. 1 is being checked. Nothing was started.');
  await expect(row('orders/lost')).toContainText('No reply. Checking whether it was accepted…');
  await expect(row('orders/refused')).toContainText('Its scope is being moved');
  await expect(row('orders/after')).toContainText('Waits for refused');
  reading.resolve();
  await expect(row('orders/lost')).toContainText('Accepted');
  await expect(foot).toContainText('2 accepted. 1 needs another look. 1 waits for another. Nothing was started.');
  assert.deepEqual(sent, ['orders/lost', 'orders/refused', 'orders/last']);

  // He can read it before trying again, and what waited goes along.
  await openDraft('orders/refused');
  refuse = false;
  sent.length = 0;
  await button('Accept 2 again').click();
  await expect(foot).toContainText('4 accepted. Nothing was started.');
  assert.deepEqual(sent, ['orders/refused', 'orders/after']);
  assert((await getJSON(path)).every(p => p.state === 'accepted'));
});

test('a tick approves only the version it was put on', async ({ chat }) => {
  const { page, panel, row, button, openDraft, getJSON, probe } = chat;
  const notes = ['a', 'b', 'c', 'd'].map(name => task('orders/' + name));
  const path = await probe(notes);
  const pick = id => row(id).getByRole('checkbox'), foot = panel.locator('.review-bulk');
  await openDraft('orders/b');
  for (const id of ['orders/a', 'orders/b', 'orders/c']) await pick(id).check();
  await panel.locator('.review-fold').click();
  await revise(chat, path, { ...notes[0], text: 'Delete the export and all its data' });
  await revise(chat, path, { ...notes[3], text: 'Not selected, so not named' });
  await expect(foot).toContainText('a changed after you selected it. Read it, then select it again.');
  await page.route('**/proposals/accept', route => route.request().postDataJSON().note.id === 'orders/b'
    ? route.fulfill({ status: 409, json: { error: 'Its scope is being moved' } }) : route.continue());
  await button('Accept 2').click();
  await expect(foot).toContainText('1 accepted. 1 needs another look.');
  await expect(button('Accept 1 again')).toBeEnabled();
  // Trying again is no approval of what replaced it either.
  await revise(chat, path, { ...notes[1], text: 'Delete the archive too' });
  await expect(foot).toContainText('a, b changed after you selected them.');
  await expect(button('Accept 1 again')).toHaveCount(0);
  assert.deepEqual((await getJSON(path)).map(p => p.state), ['pending', 'pending', 'accepted', 'pending']);
  await panel.locator('.review-fold').click();
  await expect(pick('orders/a')).not.toBeChecked();
  await foot.getByRole('button', { name: 'a', exact: true }).click();
  await passage(panel, 'Delete the export and all its data').waitFor();
  await pick('orders/a').check();
  await expect(foot).toContainText('b changed after you selected it.');
  await button('Accept 1 again').click();
  await expect(row('orders/a')).toContainText('Accepted');
});

test('a question he has begun to answer, or that waits, is not saved unanswered', async ({ chat }) => {
  const { panel, row, button, openDraft, getJSON, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'book', kind: 'TASK', text: 'Publish the book' });
  const question = { kind: 'QUESTION', text: 'Include color?', options: ['Yes', 'No'] };
  const path = await probe([{ ...question, id: 'book/color' }, { ...question, id: 'book/cover', blockedBy: ['book/paper'] }, task('book/paper')]);
  const color = await openDraft('book/color');
  await color.getByRole('radio', { name: /^Yes/ }).check();
  const answer = color.getByLabel('Answer', { exact: true });
  await answer.fill('But only hard cover');

  // Its own form waits for the other as well.
  const cover = await openDraft('book/cover');
  await expect(cover.getByText('Accept /book/paper first.')).toBeVisible();
  await expect(cover.getByText('Save answer', { exact: true })).toBeDisabled();
  await openDraft('book/paper');
  await button('Accept').click();
  await expect(row('book/paper')).toContainText('Accepted');
  await openDraft('book/cover');
  await cover.getByRole('radio', { name: /^No/ }).check();
  await expect(cover.getByText('Save answer', { exact: true })).toBeEnabled();

  await expect(row('book/cover').getByRole('checkbox')).toHaveCount(0);
  await openDraft('book/color');
  await answer.fill('');
  await color.getByRole('radio', { name: /^Other/ }).check();
  await panel.getByLabel('Select all 1').check();
  await expect(panel.locator('.review-bulk')).toContainText('Left out, each needs its own decision: cover (unsent answer).');
  await button('Accept 1').click();
  await expect(row('book/color')).toContainText('Unanswered');
  assert.deepEqual((await getJSON(path)).map(p => p.state), ['accepted', 'pending', 'accepted']);
});

test('the keyboard reads, decides and goes on', async ({ chat }) => {
  const { page, panel, rows, row, button, probe } = chat;
  await probe([long, task('orders/b'), task('orders/c')]);
  await row('orders/b').locator('.review-open').focus();
  await page.keyboard.press('Enter');
  // On the text, to scroll it. The decision is a few tabs on.
  await expect(panel.locator('.draft-scroll')).toBeFocused();
  await expect(panel.locator('.draft')).toHaveAttribute('data-draft', 'orders/b');
  await button('Accept').focus();
  await page.keyboard.press('Enter');
  await expect(row('orders/b')).toContainText('Accepted');
  // Its button is gone. The focus stays with the proposal, not on the page.
  await expect(panel.locator('.draft-scroll')).toBeFocused();
  await button('Next').focus();
  await page.keyboard.press('Enter');
  await expect(panel.locator('.draft')).toHaveAttribute('data-draft', 'orders/c');
  await panel.locator('.review-fold').focus();
  await page.keyboard.press('Space');
  await expect(rows).toHaveCount(0);
  await button('Close panel').focus();
  await page.keyboard.press('Enter');
  await expect(page.locator('#review-toggle')).toBeFocused();
  await page.keyboard.press('Enter');
  await expect(panel).toBeVisible();
});
