// Markdown links lead where they say, or are no links. Paths of notes and
// workstreams in prose are fab's own references.
import assert from 'node:assert/strict';
import { api, expect, mockThreads, test } from '../chat.mjs';
import { painted } from '../fixtures.mjs';

const repair = 'demo/web/repair-updates', report = `/r/${repair}/report.html`;
const hrefs = links => links.evaluateAll(all => all.map(a => a.getAttribute('href')));

test('a destination is used as written, or not at all', async ({ chat }) => {
  const { page, visit, history } = chat;
  const { msg, thread, threads } = await mockThreads(page);
  const review = thread('review', 'Where is everything?', 'idle', 1);
  const inside = [
    '/', '/settings', '/usage?window=7d&ws=a%2Fb#top', '/notes?q=50%25&scope=demo/web', '/ws/demo/r', '#note=demo%2Fweb', '#part',
    '/conversations/review?from=x&turn=1', '?turn=1', 'docs/readme.md', './a:b', '../settings?next=//example.org/r/x',
    // Not pages. Fab doesn't guess what was meant, even if it knows the path.
    '/notes/demo/web', '/workstreams/demo/web',
  ];
  const outside = ['https://example.org/r/x?a=b#c', 'http://example.org/v1/x', report, report + '#totals'];
  const nowhere = [
    'javascript:alert%281%29', 'JavaScript:void', '&#106;avascript:void', 'javascript&#58;void', 'data:text/html,hi', 'file:///etc/passwd', 'mailto:a@example.org',
    'https:example.org', 'https://fab@example.org/', '//example.org/x', '&#47;/example.org/x', '/\\example.org', '\\\\example.org', '/&#9;/example.org', '<\u0001//example.org>',
    '/r/atlas/log.html', '/r/report.html', '/r/atlas/1-orders/report.html', '/r/atlas/%2e%2e/orders/report.html', '/%72/atlas/log.html',
    '/ws/../r/atlas/log.html', '/ws/%2E%2e/r/atlas/log.html', '../r/atlas/log.html', './r/atlas/log.html?x#y',
    '/v1/workstreams/demo%2Fweb/preflight', '../v1/workstreams/demo%2Fweb/preflight', '/%zz', '',
  ];
  const each = list => list.map(to => `[link](${to})`).join('\n\n');
  const read = [];
  page.on('request', r => read.push(r.url()));
  review.messages.push(
    msg('ASSISTANT', each(inside)), msg('ASSISTANT', each(outside)), msg('ASSISTANT', each(nowhere)),
    msg('ASSISTANT', [
      '[*soft* `code` /demo/web](/settings), [a reference][one] and [one <https://example.org/two> inside](/findings)',
      '| Page |\n| --- |\n| [Usage](/usage) |',
      '![image](https://example.org/image) <javascript:void>',
      'Just /demo/web here.',
      '[one]: /usage?window=7d',
    ].join('\n\n')),
  );
  review.related = [{ turn: 1, path: 'demo/web', kind: 'TASK', phase: 'build', relation: 'Mentioned', mentions: ['/demo/web'] }];
  threads.unshift(review);
  await visit('/conversations/review');
  const links = n => history.locator('.chat-message:not(.mine) .prose').nth(n).locator('a');
  await expect(links(3).last()).toHaveText('/demo/web');
  assert.deepEqual(await hrefs(links(0)), inside);
  assert.deepEqual(await hrefs(links(1)), outside);
  assert.deepEqual(await hrefs(links(2)), []);
  await expect(history.locator('.chat-message:not(.mine) .prose').nth(2).locator('p')).toHaveText(nowhere.map(() => 'link'));
  for (const a of await links(1).all()) {
    await expect(a).toHaveAttribute('target', '_blank');
    await expect(a).toHaveAttribute('rel', 'noreferrer noopener');
  }
  await expect(links(0).and(page.locator('[target]'))).toHaveCount(0);
  await expect(history.locator('a a, img')).toHaveCount(0);
  await expect(links(3).first().locator('em')).toHaveText('soft');
  await expect(links(3).first().locator('code')).toHaveText('code');
  await expect(links(3).and(page.locator('.chat-object'))).toHaveCount(1); // the bare one
  assert.deepEqual(read.filter(url => /example\.org|preflight|\/r\//.test(url)), []);
});

test('a saved reply names a workstream and links its report', async ({ chat, clock }) => {
  const { page, visit, history, postJSON, getJSON, shot } = chat;
  await postJSON('/v1/workstreams', { path: repair, title: 'Repair live updates', brief: 'Keep [the list](#list) current.', repo: 'sample/atlas', stages: ['build'] });
  const reports = async () => (await getJSON('/v1/workstreams/' + encodeURIComponent(repair))).reports ?? [];
  await clock.settle(repair); // the builder, then the reporter
  await clock.settle(repair);
  await expect.poll(async () => (await reports()).filter(r => r.final).map(r => r.url)).toEqual([report]);
  const { conversation: { id } } = await postJSON(api, { text: `/${repair} is finished: [Final report](${report})` });
  await clock.settle(id);
  await visit('/conversations/' + id);
  const reply = history.locator('article:not(.mine)').last();
  const work = reply.getByRole('link', { name: `Workstream /${repair} · Done`, exact: true });
  await expect(work).toHaveClass(/tone-green/);
  await expect(work).toHaveAttribute('href', '/ws/' + repair);
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    await page.waitForSelector(`html[data-variant="${colorScheme}"]`);
    await shot('reply-' + colorScheme);
  }
  const popup = page.waitForEvent('popup');
  await reply.getByRole('link', { name: 'Final report' }).click();
  const tab = await popup;
  await tab.waitForURL('**' + report);
  await expect(tab.locator('h1').first()).toBeVisible();
  assert(await tab.evaluate(() => window.opener === null));
  await tab.close();
  await work.click();
  await page.waitForURL('**/ws/' + repair);

  // A place on the page leaves what is typed there alone.
  const steer = page.getByRole('textbox', { name: 'steer' });
  await steer.fill('Also the count');
  const list = page.getByRole('link', { name: 'the list' });
  if (!await list.isVisible()) await page.getByText('Original request', { exact: true }).first().click();
  for (let i = 0; i < 2; i++) { // the second time, the page is already there
    await list.click();
    await page.waitForURL(`**/ws/${repair}#list`);
    await painted(page);
    await expect(steer).toHaveValue('Also the count');
  }
  for (const url of [`**/ws/${repair}#list`, '**/ws/' + repair]) {
    await page.goBack();
    await page.waitForURL(url);
    await painted(page);
    await expect(steer).toHaveValue('Also the count');
  }
});

test('links keep the open note, a message and an edit', async ({ chat }) => {
  const { page, button, history, panel, box, reader, noteText, postJSON, probe } = chat;
  await postJSON('/v1/notes', { id: 'demo/web', kind: 'TASK', text: 'Usage page' });
  await postJSON('/v1/notes', { id: 'demo/web/parity', kind: 'RESULT', text: 'Both pages agree\n\nSee [the findings](#findings), [the task](#note=demo%2Fweb) and [usage](/usage?window=7d).\n\n## Findings' });
  const proposals = await probe([{ id: 'demo/plan', kind: 'TASK', text: 'Plan\n\nAfter [the usage page](/usage?window=7d).' }], 'See [parity](#note=demo%2Fweb%2Fparity) and [usage](/usage?window=7d)');
  await box.fill('Unsent follow-up');
  const here = page.url(), parity = history.getByRole('link', { name: 'parity' });
  await parity.click();
  await reader.getByText('Both pages agree').waitFor();
  const open = page.url(), findings = reader.getByRole('link', { name: 'the findings' });
  assert.equal(open, here + '#note=demo%2Fweb%2Fparity');
  await findings.click();
  await findings.press('Enter');
  await reader.getByRole('link', { name: 'the task' }).click();
  await reader.getByText('Usage page').waitFor();
  await page.goBack(); // one step: the findings left none
  await reader.getByText('Both pages agree').waitFor();
  assert.equal(page.url(), open);
  await page.keyboard.press('Escape');
  await reader.waitFor({ state: 'hidden' });
  assert.equal(page.url(), here);
  await expect(parity).toBeFocused();
  await expect(box).toHaveValue('Unsent follow-up');

  await button('Edit').click();
  await noteText.fill('Not saved yet');
  const [tab] = await Promise.all([page.context().waitForEvent('page'), history.getByRole('link', { name: 'usage' }).click()]);
  await tab.waitForURL('**/usage?window=7d');
  assert(await tab.evaluate(() => window.opener === null));
  await tab.close();
  assert.equal(page.url(), here);
  await expect(noteText).toHaveValue('Not saved yet');
  await button('Discard edits').click();
  // A proposal's own links, a steer's too, never leave it.
  await expect(panel.getByRole('link', { name: 'the usage page' })).toHaveAttribute('target', '_blank');
  await postJSON(proposals.replace(/proposals$/, 'steers'), { turn: 1, workstream: 'fab/intake/triage-box', text: 'Match [the findings page](/findings).' });
  await panel.locator('.review-row', { has: page.locator('[title="Steer /fab/intake/triage-box"]') }).locator('.review-open').click();
  await expect(panel.getByRole('link', { name: 'the findings page' })).toHaveAttribute('target', '_blank');

  await parity.click();
  await reader.getByRole('link', { name: 'usage' }).click();
  await page.waitForURL('**/usage?window=7d');
  await page.goBack();
  await reader.getByText('Both pages agree').waitFor();
});

test('a reply links while it streams', async ({ chat }) => {
  const { page, visit, history } = chat;
  const { b } = await mockThreads(page);
  b.messages[0].turnState = 'running';
  await visit('/conversations/b_2');
  await page.waitForFunction(() => window.reply?.readyState === EventSource.CLOSED);
  const links = history.locator('.chat-preview a');
  const update = text => page.evaluate(frame => {
    window.reply.dispatchEvent(new MessageEvent('message', { data: JSON.stringify(frame) }));
  }, { base: 2, tools: 0, blocks: [{ kind: 'TEXT', text }] });
  await update(`See [Final report](${report.slice(0, 9)}`);
  await history.locator('.chat-preview').getByText(/See/).waitFor();
  await expect(links).toHaveCount(0);
  await update(`See [Final report](${report}), [usage](/usage?window=7d) or [the question](/conversations/b_2?turn=1).`);
  await expect(links).toHaveCount(3);
  assert.deepEqual(await hrefs(links), [report, '/usage?window=7d', '/conversations/b_2?turn=1']);
  await links.last().click();
  await page.waitForSelector('#turn-b_2-1:focus');
  await links.nth(1).click();
  await page.waitForURL('**/usage?window=7d');
});
