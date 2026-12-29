// What a conversation shows of its turns: replies, reasoning, tool calls and
// the notes they touched.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { api, mockThreads, test } from '../chat.mjs';

test('proposals show where the chief made them, once', async ({ chat }) => {
  const { page, visit, reload, history } = chat;
  await visit('/conversations');
  await page.locator('.chat-link').getByText('Why did the invoice retries spike?').click();
  await history.locator('.chat-document table').waitFor();
  const docs = history.locator('[data-draft]');
  assert.deepEqual(await docs.evaluateAll(nodes => nodes.map(n => n.dataset.draft)),
    ['ledger/audit/replay', 'ledger/retry', 'ledger/retry/provider']);
  await expect(history).toHaveText(/first patch[^]*120 invoices[^]*restore the window[^]*idempotency key[^]*1 error[^]*Test against which provider/, { useInnerText: true });
  await expect(history).not.toHaveText(/Do not save/, { useInnerText: true });
  await reload();
  await docs.nth(2).waitFor();
  await expect(docs).toHaveCount(3);
  await expect(docs.nth(0).locator('table')).toBeVisible();
});

test('36 turns group by outcome, mention and inspection', async ({ chat }) => {
  const { page, visit, shot, history, related, toggleRelated } = chat;
  await visit('/conversations');
  await page.locator('.chat-link').getByText('How long should we keep archived requests?').click();
  const longThread = history.locator('.chat-source');
  await longThread.nth(35).waitFor();
  const lastOwner = longThread.last();
  const lastChief = history.locator('article:not(.mine)').last();
  await expect(lastOwner.locator('code a')).toHaveAttribute('href', '/ws/fab/intake/triage-box');
  await expect(lastOwner.locator('strong a')).toHaveAttribute('href', '/notes?scope=inbox');
  await expect(lastChief.locator('code a')).toHaveAttribute('href', '#note=inbox%2Fretention');
  await expect(lastChief.locator('.chat-object')).toHaveText(['/fab/intake/triage-box', 'inbox/retention']);
  await lastChief.locator('.chat-object [aria-label="DECISION"]').waitFor();
  const firstChief = history.locator('article:not(.mine)').first();
  await expect(firstChief.locator('.chat-object')).toHaveText(['/inbox/limits']);
  await expect(firstChief.locator('pre a, a a')).toHaveCount(0);
  await toggleRelated.click();
  await expect(toggleRelated).toHaveText('5 referenced', { useInnerText: true });
  await expect(related.getByRole('link', {name:'DECISION /inbox/retention'})).toHaveCount(1);
  await expect(related.locator('a:visible').last()).toHaveText('Turn 35');
  await shot('inline-outcomes');
  await related.getByText('Mentions · 3').click();
  await related.getByText('Workstream', { exact: true }).waitFor();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('inline-mentions');
  await page.emulateMedia({ colorScheme: 'light' });
  await related.getByText('Mentions · 3').click();
  await related.getByText('Inspections · 1').click();
  const readsRow = related.locator('.row').filter({ has: page.getByRole('link', {name:'DECISION /inbox/archive'}) });
  await expect(readsRow).toHaveCount(1);
  await readsRow.getByText('+35 turns').click();
  await expect(readsRow.locator('a[href*="?turn="]')).toHaveCount(36);
  await readsRow.getByText('Turn 17', { exact: true }).click();
  await history.locator('.chat-source:focus').filter({ hasText: 'sample 17.' }).waitFor();
});

test('tool calls that acted link to what they changed', async ({ chat }) => {
  const {
    page, visit, reload, shot, focused, history, search, include, hits, pendingCount, noteText, getJSON, postJSON,
    idOf,
  } = chat;
  // Stage just the in-flight snapshot. The next poll and the reload both
  // use the stored reply, including the server's per-call recognition.
  await postJSON('/v1/workstreams', { path: 'shipping/csv-2', title: 'Download CSV', brief: 'Export shipping rules', repo: 'sample/atlas' });
  const shipping = await idOf('Review the shipping');
  const endpoint = `${api}/${shipping}`, reads = endpoint + '*';
  const pendingCalls = await getJSON(endpoint);
  assert.doesNotMatch(JSON.stringify(pendingCalls), /private-key|private reply|private receipt/);
  pendingCalls.conversation.state = pendingCalls.messages[0].turnState = 'running';
  pendingCalls.messages.length = 3;
  for (const block of pendingCalls.messages[2].blocks) delete block.activity;
  await page.route(reads, route => route.fulfill({ json: pendingCalls }));
  await visit(`/conversations/${shipping}`);
  const actions = history.locator('.chat-action');
  await history.getByText('Worked through 40 tool calls').waitFor();
  await expect(actions).toHaveCount(0);
  await page.unroute(reads);
  const checkActions = async () => {
    await history.getByText('Read 32 notes, 1 note list · 4 other tool calls · 1 error').waitFor();
    assert.deepEqual(await actions.allTextContents(), [
      'Wrote · shipping/csv-2', 'Started · shipping/csv-2', 'Answered prompt · shipping/csv-2',
    ]);
    const targets = actions.locator('a.chat-object');
    await expect(targets.last()).toHaveAccessibleName('Workstream /shipping/csv-2 · Build');
    assert.deepEqual(await targets.evaluateAll(links => links.map(a => [a.getAttribute('href'), a.title, a.getAttribute('aria-label')])), [
      ['#note=shipping%2Fcsv-2', 'TASK /shipping/csv-2', 'TASK /shipping/csv-2'],
      ['/ws/shipping/csv-2', 'Workstream /shipping/csv-2 · Build', 'Workstream /shipping/csv-2 · Build'],
      ['/ws/shipping/csv-2', 'Workstream /shipping/csv-2 · Build', 'Workstream /shipping/csv-2 · Build'],
    ]);
    await expect(targets.locator('.icon')).toHaveCount(2); // the workstream's phase
    await expect(targets.first().locator('.note-mark')).toHaveAttribute('aria-label', 'TASK');
    await expect(history.locator('.chat-detail')).toHaveCount(40);
    await expect(history.locator('.chat-detail.errored summary')).toHaveText('writeNote · Error');
    await expect(history.getByText('No result recorded')).toHaveCount(1);
    assert.equal(await history.locator('.chat-detail').filter({ hasText: 'startWorkstream' }).locator('pre').last().textContent(),
      'started shipping/csv-2: Download CSV');
    assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  };
  await checkActions();
  await shot('actions-light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.setViewportSize({ width: 375, height: 812 });
  await reload();
  await checkActions();
  await shot('actions-dark');
  await page.setViewportSize({ width: 1280, height: 840 });
  await page.emulateMedia({ colorScheme: 'light' });
  await pendingCount(1);
  await history.getByText('Edit', { exact: true }).click();
  await noteText.fill('Keep my unsaved rule');
  await expect(actions.last().locator('a')).toHaveAttribute('target', '_blank');
  await actions.first().locator('a').click();
  await page.locator('dialog.reader .history').waitFor();
  await page.goBack();
  await page.locator('dialog.reader').waitFor({state:'hidden'});
  await expect(noteText).toHaveValue('Keep my unsaved rule');
  await reload();
  await search.fill('noted shipping');
  await page.getByText('No matches.', { exact: true }).waitFor();
  await include.check();
  await hits.getByText('Tool result').click();
  await focused('.chat-detail[open] #chat-match');
  await expect(history.locator('.chat-detail[open] summary')).toHaveText('writeNote', { useInnerText: true });
});

test('calls across steps group, and stay open through a poll', async ({ chat }) => {
  const { page, visit, button, shot, history } = chat;
  const { msg, thread, threads, call, output } = await mockThreads(page);
  const review = thread('review', 'How did the migration rehearsal go?', 'idle', 1);
  review.messages[0] = { ...msg('USER', 'How did the **migration rehearsal** go?'), turnState: 'idle' };
  for (let i = 0; i < 31; i += 2) {
    const pair = i === 30 ? [i] : [i, i + 1];
    review.messages.push(
      { role: 'ASSISTANT', blocks: [{ kind: 'THINKING', text: `Check batch ${i}.` }, ...pair.map(call)] },
      { role: 'USER', blocks: pair.reverse().map(output) },
    );
  }
  review.messages.push(msg('ASSISTANT', [
    'All **three batches** balanced. The retries succeeded.',
    '## Ready for staging',
    'Before switching the dashboard:',
    '- Check `order_id` against the [reference](https://example.org/orders).\n- Compare totals before cutover.',
    'Keep the *old* table until the next backup.',
    'Here are the results by region:',
    '| Batch | Orders | Difference |\n| --- | ---: | ---: |\n| North | 512 | 0 |\n| South | 384 | 0 |\n| West | 256 | 0 |',
    'Expect **1,152 orders** in the new table.',
    '### Verify the count',
    '```sql\nSELECT COUNT(*) FROM orders;\n```',
  ].join('\n\n')));
  threads.unshift(review);
  await visit('/conversations/review');
  await history.getByRole('heading', { name: 'Ready for staging' }).waitFor();
  await expect(history.locator('.mine p strong')).toHaveText('migration rehearsal');
  await expect(history.locator('em')).toHaveText('old');
  await expect(history.locator('li')).toHaveCount(2);
  await expect(history.locator('li code')).toHaveText('order_id');
  await expect(history.locator('tbody tr')).toHaveCount(3);
  await expect(history.locator('a')).toHaveAttribute('href', 'https://example.org/orders');
  assert.equal((await history.locator('pre code').textContent()).trim(), 'SELECT COUNT(*) FROM orders;');
  const activity = history.locator('.chat-activity > summary');
  const summary = 'Worked through 31 tool calls · 4 errors';
  await expect(history.locator('summary:visible')).toHaveText([summary], { useInnerText: true });
  await expect(history.locator('.chat-message > strong')).toHaveText(['You', 'Chief'], { useInnerText: true });
  await history.evaluate(el => { el.scrollTop = 0; });
  const mixed = history.locator('.chat-message:not(.mine) .markdown');
  for (const [size, width, height] of [['desktop', 1280, 1040], ['mobile', 375, 812]]) {
    await page.setViewportSize({ width, height });
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme });
      await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
      await mixed.evaluate(el => el.scrollIntoView({ block: 'start' }));
      await shot(`review-${size}-${colorScheme}`);
      assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
      await mixed.evaluate(el => {
        const gap = selector => {
          const block = el.querySelector(selector);
          return block.getBoundingClientRect().top - block.previousElementSibling.getBoundingClientRect().bottom;
        };
        const paragraph = gap('p + p');
        if (!(gap('p + h2') > paragraph && paragraph > gap('h2 + p') && gap('h2 + p') > 0 &&
              gap('p + ul') < paragraph && gap('ul + p') >= paragraph &&
              gap('p + .chat-table') >= paragraph && gap('.chat-table + p') >= paragraph)) {
          throw new Error('Mixed Markdown lost its block spacing');
        }
      });
    }
  }
  await page.setViewportSize({ width: 1280, height: 840 });
  await history.evaluate(el => { el.scrollTop = 0; });
  await activity.press('Enter');
  await page.keyboard.press('Tab');
  await page.keyboard.press('Space');
  await history.getByText('Check batch 0.').waitFor();
  await page.keyboard.press('Tab');
  await page.keyboard.press('Enter');
  const failure = history.locator('.chat-detail.errored').first();
  await expect(failure.locator('pre')).toHaveText([JSON.stringify(call(0).arguments), output(0).text]);
  await expect(failure.locator('strong')).toHaveCount(0);
  await shot('review-expanded');
  await page.emulateMedia({ colorScheme: 'light' });
  await page.waitForSelector('html[data-variant="light"]');

  // A new turn reuses an ID. Append a result while the reader is inside an
  // earlier call; both the nested disclosures and focus should survive polling.
  review.messages.push(
    { ...msg('USER', 'Check again.'), turnState: 'running' },
    { role: 'ASSISTANT', blocks: [call(0), { kind: 'TEXT', text: 'Checking again.' }, call(1)] },
  );
  review.conversation.state = 'running';
  await button('Interrupt').waitFor();
  await expect(activity).toHaveText([summary, 'Worked through 1 tool call', 'Worked through 1 tool call'], { useInnerText: true });
  await expect(history.getByText('No result recorded')).toHaveCount(2);
  review.messages.push({ role: 'USER', blocks: [output(1), output(0)] });
  await history.getByText('Worked through 1 tool call · 1 error').waitFor();
  assert.deepEqual(await history.locator('.chat-message:last-child > .prose, .chat-message:last-child > details > summary').allInnerTexts(),
    ['Worked through 1 tool call · 1 error', 'Checking again.', 'Worked through 1 tool call']);
  await expect(history.getByText('No result recorded')).toHaveCount(0);
  await expect(activity.first()).toHaveText(summary, { useInnerText: true });
  await expect(history.locator('details[open]')).toHaveCount(3);
  assert(await failure.locator('summary').evaluate(el => el === document.activeElement));
  assert.equal(await history.evaluate(el => el.scrollTop), 0);
  await expect(failure.locator('pre')).toHaveCount(2);
});

test('Markdown in a reply stays text, never markup', async ({ chat }) => {
  const { page, visit, history } = chat;
  const { msg, thread, threads } = await mockThreads(page);
  const review = thread('review', 'How did the migration rehearsal go?', 'idle', 1);
  threads.unshift(review);
  const remote = [];
  await page.route('https://example.org/**', route => { remote.push(route.request().url()); return route.abort(); });
  review.messages.push(
    msg('ASSISTANT', '![diagram](https://example.org/image) [unsafe](javascript:void) [file](data:text/plain,hello)'),
    msg('ASSISTANT', '<img src="https://example.org/raw">'),
    msg('ASSISTANT', '<b>not markup</b>'),
    msg('ASSISTANT', '3. Deploy\n4. ' + 'long'.repeat(200)),
    msg('ASSISTANT', 'Use `echo "a   b"`.'),
    msg('ASSISTANT', '| Region | Orders |\n| --- | ---: |\n| ' + 'region'.repeat(30) + ' | 100 |'),
    msg('ASSISTANT', '[INFO]: completed'),
    msg('ASSISTANT', '<!-- use a heading -->'),
  );
  await visit('/conversations/review');
  await history.locator('ol').waitFor();
  assert.equal(await history.locator('ol').evaluate(el => el.start), 3);
  await page.setViewportSize({ width: 375, height: 812 });
  assert(await history.locator('.chat-table').last().evaluate(el => {
    el.scrollLeft = 100;
    return el.scrollLeft > 0 && document.documentElement.scrollWidth <= innerWidth;
  }));
  assert(await history.evaluate(el => el.scrollWidth <= el.clientWidth));
  await page.setViewportSize({ width: 1280, height: 840 });
  await expect(history.locator('p code')).toHaveText('echo "a   b"', { useInnerText: true });
  assert.deepEqual((await history.locator('.prose').allInnerTexts()).slice(-2), ['[INFO]: completed', '<!-- use a heading -->']);
  await expect(history.locator('img, b')).toHaveCount(0);
  await expect(history.locator('a')).toHaveCount(0);
  await expect(history).toHaveText(/diagram/, { useInnerText: true });
  assert.deepEqual(remote, []);
});

test('only a final report opens from a reply', async ({ chat, fab }) => {
  const { page, visit, history } = chat;
  const { msg, thread, threads } = await mockThreads(page);
  const review = thread('review', 'How did the migration rehearsal go?', 'idle', 1);
  threads.unshift(review);
  // Load a saved reply and follow its report in a new tab, as in Delivery.
  const reportPath = '/r/atlas/v2.1/order_export/check-totals/report.html';
  const reportURL = new URL(reportPath, fab).href;
  await page.context().route(reportURL, route => route.fulfill({
    contentType: 'text/html', body: '<h1>Order totals verified</h1>',
  }), { times: 1 });
  review.messages.push(msg('ASSISTANT', [
    `[Final report](${reportPath})`, '[Other](/settings)', '[Relative](report.html)',
    '[Wrong file](/r/atlas/log.html)', '[Traversal](/r/atlas/../orders/report.html)',
    '[Empty segment](/r/atlas//orders/report.html)', '[Branch](/r/atlas/1-orders/report.html)',
  ].join(' ')));
  await visit('/conversations/review');
  const reply = history.locator('p').filter({ hasText: 'Final report' });
  await expect(reply).toHaveText('Final report Other Relative Wrong file Traversal Empty segment Branch', { useInnerText: true });
  await expect(reply.locator('a')).toHaveText(['Final report']);
  const popup = page.waitForEvent('popup');
  await reply.getByRole('link', { name: 'Final report' }).click();
  const reportTab = await popup;
  await reportTab.waitForURL(reportURL);
  await expect(reportTab.locator('h1')).toHaveText('Order totals verified', { useInnerText: true });
  await reportTab.close();
});

test('a long structured reply renders whole', async ({ chat }) => {
  const { page, visit, button, link, history, box } = chat;
  const { msg, thread, text, threads } = await mockThreads(page);
  const review = thread('review', 'How did the migration rehearsal go?', 'running', 1);
  threads.unshift(review);
  // One structured reply exceeding both former cutoffs: 32,768 characters and 512 delimiters.
  const batches = Array.from({ length: 160 }, (_, i) => [
    `## Batch ${i + 1}`,
    `All **${500 + i} orders** matched the source records. The totals include refunds and exclude cancelled orders.`,
    '- Compare `order_id` values against the export.\n- Keep the staging copy until the next backup finishes.',
  ].join('\n\n'));
  review.messages.push(msg('ASSISTANT', batches.join('\n\n')));
  const checkReport = async () => {
    await button('Interrupt').waitFor();
    const report = history.locator('.chat-message:not(.mine) .prose').last();
    await expect(report.locator('h2')).toHaveCount(batches.length);
    await expect(report.locator('p strong').last()).toHaveText('659 orders', { useInnerText: true });
    await expect(report.locator('li code').last()).toHaveText('order_id', { useInnerText: true });
    assert(await box.isEditable());
  };
  await visit('/conversations/review');
  await checkReport();
  await link('a-1').click();
  await history.getByText(text.answer).waitFor();
  await link('review').click();
  await checkReport();
});

test('a reply streams as Markdown, then gives way to what was saved', async ({ chat }) => {
  const { page, visit, link, shot, history } = chat;
  const { b, call, output } = await mockThreads(page);
  const activity = history.locator('.chat-activity > summary');
  // Synthetic snapshots, dispatched on the actual EventSource after the
  // 204 fallback. The recording check covers Dagger's exporter separately.
  await visit('/conversations/b_2');
  await page.waitForFunction(() => window.reply?.readyState === EventSource.CLOSED);
  const preview = history.locator('.chat-preview');
  const thought = { kind: 'THINKING', text: 'Compare the timing samples.' };
  const partial = 'The **longest test** takes `12 seconds`.';
  const update = (text, base = 2) => page.evaluate(frame => {
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  }, base === 2
    ? { base, tools: 2, blocks: [thought, { kind: 'TEXT', text }] }
    : { base, tools: 0, blocks: [{ kind: 'TEXT', text }] });
  await update('The **longest');
  await preview.getByText('The **longest').waitFor();
  await preview.getByText('Reasoning').click();
  await update(partial);
  await expect(preview.locator('p strong')).toHaveText('longest test', { useInnerText: true });
  await expect(preview.locator('p code')).toHaveText('12 seconds', { useInnerText: true });
  await preview.getByText(thought.text).waitFor();
  await preview.getByText('2 tool calls', { exact: true }).waitFor();
  await expect(history.locator('.chat-message > strong:visible')).toHaveText(['You', 'Chief'], { useInnerText: true });
  await expect(history).not.toHaveText(/live preview/i, { useInnerText: true });
  await expect(preview.locator('summary')).toHaveText(['Reasoning']);
  await shot('reply-light');
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await shot('reply-dark');
  await page.emulateMedia({ colorScheme: 'light' });
  await page.evaluate(() => window.reply.dispatchEvent(new Event('error')));
  await preview.waitFor({ state: 'detached' });
  await update(partial);
  await preview.locator('p code').waitFor();
  b.messages.push(
    { role: 'ASSISTANT', blocks: [thought, { kind: 'TEXT', text: partial + ' Confirmed.' }, call(1), call(2)] },
    { role: 'USER', blocks: [output(2), output(1)] },
  );
  await update('Another step.', b.messages.length);
  await preview.getByText('Another step.').waitFor();
  await update('Stale');
  assert.deepEqual(await history.locator('.prose').allTextContents(), [
    b.conversation.title, 'Checking the test timings.', 'The longest test takes 12 seconds. Confirmed.', 'Another step.',
  ]);
  await expect(history.locator('p strong')).toHaveText('longest test', { useInnerText: true });
  await history.getByText('Reasoning').click();
  await history.getByText(thought.text).waitFor();
  await expect(activity).toHaveText(['Worked through 2 tool calls'], { useInnerText: true });
  await activity.click();
  await history.getByText('query', { exact: true }).first().click();
  await history.getByText(output(1).text).waitFor();
  await expect(history).not.toHaveText(/Stale/, { useInnerText: true });
  await link('a-1').click();
  await history.getByText(/Use CSV/).waitFor();
  await update('Wrong thread');
  await expect(history).not.toHaveText(/Wrong thread|Another step/, { useInnerText: true });
});

test('reasoning keeps its order and its full text, without signatures', async ({ chat }) => {
  const { page, visit, reload, shot, history } = chat;
  const { a, text } = await mockThreads(page);
  const { answer, question, reasoning, longReasoning, signature, result } = text;
  await visit('/conversations/a-1');
  const checkBlocks = async () => {
    await history.getByText(answer).waitFor();
    assert.deepEqual(await history.locator('.prose, summary').allTextContents(), [
      a.conversation.title, 'Worked through 1 tool call', 'Reasoning', 'brief', answer, 'Reasoning', question,
    ]);
    assert(!(await history.innerHTML()).includes(signature));
    await expect(history.locator('details[open]')).toHaveCount(0);
  };
  const reasoningLabels = history.getByText('Reasoning', { exact: true });
  await checkBlocks();
  await history.locator('.chat-activity > summary').click();
  await reasoningLabels.first().click();
  await history.getByText(reasoning).waitFor();
  await shot('reasoning');
  await reload();
  await checkBlocks();
  await page.emulateMedia({ colorScheme: 'dark' });
  await page.waitForSelector('html[data-variant="dark"]');
  await history.locator('.chat-activity > summary').click();
  await reasoningLabels.first().click();
  await history.getByText(reasoning).waitFor();
  await history.getByText('brief', { exact: true }).click();
  await history.getByText(/atlas\/export/).waitFor();
  await shot('thread');
  await reasoningLabels.last().click();
  const longBlock = history.locator('pre').filter({ hasText: 'End of comparison.' });
  await longBlock.waitFor();
  await expect(longBlock).toHaveText(longReasoning);
  assert(await longBlock.evaluate(el => {
    el.scrollTop = el.scrollHeight;
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 1;
  }));
  await expect(history.locator('pre').filter({ hasText: 'END OF EXPORT' })).toHaveText(result);
});

test('new output leaves a reader where they are', async ({ chat }) => {
  const { page, visit, button, history } = chat;
  const { msg, a } = await mockThreads(page);
  await visit('/conversations/a-1');
  // Don't move a reader inspecting earlier tool results. Latest opts back in.
  await history.locator('.chat-activity > summary').click();
  await history.getByText('brief', { exact: true }).click();
  await history.evaluate(el => { el.scrollTop = 0; });
  const append = text => {
    a.messages.push(msg('ASSISTANT', text));
    a.conversation.updatedAt = new Date().toISOString();
  };
  append('```sql\n' + 'SELECT total FROM orders;\n'.repeat(60) + '```\nReady for review.');
  await history.locator('.chat-code').waitFor();
  await expect(history.locator('details[open]')).not.toHaveCount(0);
  assert.equal(await history.evaluate(el => el.scrollTop), 0);
  await button('Latest ↓').click();
  await page.waitForFunction(() => {
    const el = document.querySelector('.chat-history');
    return el.scrollTop > 0 && el.scrollTop + el.clientHeight >= el.scrollHeight - 1;
  });
});
