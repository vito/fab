// The image viewer over a question's screenshots, and images as evidence.
import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { doubleClick, test } from '../fixtures.mjs';
import { notesPage } from '../notes.mjs';

test('previews by keyboard, mouse and touch, back to the answer beneath', async ({ browser, fab: url }) => {
  const { page, errors, mutations, uploads, viewer, image, visit, note, read } = await gallery(browser, url);
  await note({ id: 'gallery', kind: 'TASK', text: 'Review screenshots' });
  // Give the choice list enough height to place Send under the
  // backdrop, not under the image, in the compact phone reader.
  await note({ id: 'gallery/layout', kind: 'QUESTION', text: 'Which layout?',
    options: ['First layout with separate tabs', 'Second layout with a sidebar', 'Third layout with cards', 'Last layout'],
    blocking: true, uploads });
  await page.setViewportSize({width: 390, height: 760});
  await visit('/');
  await page.locator('[data-queue="Questions"]').click();
  await page.locator('[data-item^="n:gallery/layout@"]').click();
  const question = page.locator('[data-note="gallery/layout"]');
  const thumb = question.locator('.private-thumb').first();
  await thumb.click();
  // Polling can reuse the same thumbnail elements for a newer revision.
  const originalSrc = await question.locator('.private-thumb img').last().evaluate(img => {
    const src = img.src;
    img.src = src + '#replacement';
    img.alt = 'Replacement';
    return src;
  });
  await page.keyboard.press('ArrowLeft');
  await image.waitFor();
  assert.equal(await image.evaluate(img => img.src), originalSrc);
  await expect(viewer).toHaveText(/16 \/ 16/, { useInnerText: true });
  await expect(viewer.locator('p')).toHaveText('Preview 16', { useInnerText: true });
  await viewer.getByRole('button', { name: 'Next' }).click();
  await image.waitFor();
  await expect(viewer.locator('p')).toHaveText('Preview 1', { useInnerText: true });

  // In reduced motion the rendered bounds are the final bounds. Check
  // the source pixel under an off-centre pointer, not just the zoom label.
  const fit = await image.boundingBox();
  const near = (actual, expected) => assert(Math.abs(actual - expected) < 1, `${actual} ≈ ${expected}`);
  const anchored = (box, x, y) => {
    assert(box.width > fit.width);
    near(box.x + (x - fit.x) * box.width / fit.width, x);
    near(box.y + (y - fit.y) * box.height / fit.height, y);
  };
  await page.mouse.click(128, 420);
  anchored(await image.boundingBox(), 128, 420);
  await page.mouse.click(128, 420);
  near((await image.boundingBox()).width, fit.width);
  await page.mouse.wheel(0, -160);
  await page.waitForFunction(w => document.querySelector('.private-viewer img').getBoundingClientRect().width > w, fit.width);
  const zoomed = await image.boundingBox();
  anchored(zoomed, 128, 420);
  await page.mouse.down();
  await page.mouse.move(200, 390, {steps: 4});
  await page.mouse.up();
  const crop = await image.boundingBox();
  near(crop.x, zoomed.x + 72);
  near(crop.y, zoomed.y - 30);
  await expect(viewer.locator('p')).toHaveText('Preview 1', { useInnerText: true });
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  await expect(viewer.locator('p')).toHaveText('Preview 2', { useInnerText: true });
  assert.deepEqual(await image.boundingBox(), crop, 'compare the same region');

  // Interrupt an animated return to fit at a deterministic frame.
  await page.emulateMedia({ reducedMotion: 'no-preference' });
  await page.waitForFunction(() => !matchMedia('(prefers-reduced-motion: reduce)').matches);
  const interrupted = await image.evaluate(img => {
    img.closest('dialog').querySelector('.viewer-zoom').click();
    const [motion] = img.getAnimations();
    motion.pause();
    motion.currentTime = 40;
    const before = img.getBoundingClientRect();
    img.dispatchEvent(new WheelEvent('wheel', {bubbles: true, deltaY: -120, clientX: 290, clientY: 360}));
    const after = img.getBoundingClientRect();
    return { before: before.toJSON(), after: after.toJSON() };
  });
  const { before, after } = interrupted;
  assert(before.width > fit.width && before.width < crop.width);
  assert(after.width > before.width);
  near(after.x + (290 - before.x) * after.width / before.width, 290);
  near(after.y + (360 - before.y) * after.height / before.height, 360);
  const cdp = await page.context().newCDPSession(page);
  const touch = (type, ...xs) => cdp.send('Input.dispatchTouchEvent', {
    type, touchPoints: xs.map((x, id) => ({ x, y: 375, id })),
  });

  // Touch down mid-zoom but don't spread until the transition finishes.
  // Even a small spread must enlarge the currently visible screenshot.
  await page.keyboard.press('0');
  await image.evaluate(img => {
    img.closest('dialog').querySelector('.viewer-zoom').click();
    const [motion] = img.getAnimations();
    motion.pause();
    motion.currentTime = 45;
  });
  await touch('touchStart', 115, 215);
  await image.evaluate(img => img.getAnimations()[0].finish());
  const settled = await image.boundingBox();
  await touch('touchMove', 110, 220);
  await touch('touchEnd');
  near((await image.boundingBox()).width, settled.width * 1.1);
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await page.keyboard.press('0');

  // Translation while contracting must not add zoom at the fit limit,
  // regardless of which pointer's move is delivered first.
  for (const direction of [-1, 1]) {
    await touch('touchStart', 130, 210);
    for (let i = 1; i <= 10; i++) {
      await touch('touchMove', 130 + (direction * 10 + 1) * i, 210 + direction * 10 * i);
    }
    await touch('touchEnd');
    near((await image.boundingBox()).width, fit.width);
  }
  await touch('touchStart', 115, 215);
  await touch('touchMove', 65, 265);
  await touch('touchEnd');
  const pinch = await image.boundingBox();
  anchored(pinch, 165, 375);
  near(pinch.width, 2 * fit.width);
  await touch('touchStart', 160);
  await touch('touchEnd');
  near((await image.boundingBox()).width, fit.width);
  await touch('touchStart', 80);
  await touch('touchMove', 270);
  await touch('touchEnd');
  await expect(viewer.locator('p')).toHaveText('Preview 1', { useInnerText: true });
  await page.keyboard.press('Escape');
  await viewer.waitFor({state: 'detached'});
  assert(await thumb.evaluate(el => el === document.activeElement));

  // Begin a pinch before the PNG arrives. Several moves must apply the
  // total span ratio just once, including motion while loading.
  const delayed = Promise.withResolvers();
  await page.route('**/delayed-preview.png', async route => {
    await delayed.promise;
    await route.fulfill({contentType: 'image/png', body: Buffer.from(uploads[0].data, 'base64')});
  });
  const thumbImage = thumb.locator('img');
  const src = await thumbImage.evaluate(img => {
    const src = img.src;
    img.src = '/delayed-preview.png';
    return src;
  });
  await thumb.click();
  await touch('touchStart', 115, 215);
  await touch('touchMove', 113, 217);
  assert(await image.evaluate(img => img.hidden));
  delayed.resolve();
  await image.waitFor();
  await thumbImage.evaluate((img, src) => img.src = src, src);
  await page.unroute('**/delayed-preview.png');
  for (let i = 2; i <= 6; i++) await touch('touchMove', 115 - 2 * i, 215 + 2 * i);
  // Chromium may coalesce the last pointer moves until the next frame.
  await page.waitForFunction(w => document.querySelector('.private-viewer img').getBoundingClientRect().width >= w - 1, fit.width * 1.24);
  const spread = await image.boundingBox();
  anchored(spread, 165, 375);
  near(spread.width, fit.width * 1.24);

  // Switching to a smaller crop under the same fingers starts a new baseline.
  await page.keyboard.press('ArrowRight');
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  await touch('touchMove', 103, 258);
  await touch('touchEnd');
  near((await image.boundingBox()).width, 320 * 155 / 124);
  await page.keyboard.press('0');
  await page.keyboard.press('+');
  assert((await image.boundingBox()).width > 320);
  await page.keyboard.press('1');
  near((await image.boundingBox()).width, 320);
  near((await image.boundingBox()).height, 200);

  // A shorter caption must not make a modest zoom fall below a new fit.
  await page.keyboard.press('ArrowRight');
  await image.waitFor();
  const portrait = await image.boundingBox();
  await image.dispatchEvent('wheel', {deltaY: -12, clientX: 190, clientY: 360});
  const detail = await image.boundingBox();
  assert(detail.width > portrait.width);
  for (const key of ['ArrowRight', 'ArrowLeft']) {
    await page.keyboard.press(key);
    await image.waitFor();
    assert.deepEqual(await image.boundingBox(), detail);
  }
  await page.mouse.click(10, 120);
  await viewer.waitFor({state: 'detached'});
  // Put a real answer under the backdrop, below the fitted image.
  await question.getByRole('radio', { name: /Last layout/ }).check();
  const lastLayout = question.getByText('Send answer');
  const spot = await lastLayout.evaluate(button => {
    button.closest('dialog').scrollBy(0, button.getBoundingClientRect().top - 610);
    const rect = button.getBoundingClientRect();
    const x = rect.left + rect.width / 2, y = rect.top + rect.height / 2;
    if (!button.contains(document.elementFromPoint(x, y))) throw Error('answer not exposed');
    return { x, y };
  });
  const beforeDismiss = mutations.length;
  const touchBackdrop = () => cdp.send('Input.dispatchTouchEvent', {type: 'touchStart', touchPoints: [spot]});
  // Dismissing guards the spot against a second click for 600ms (repeat-click.js).
  const unguarded = () => page.waitForTimeout(650);
  for (const reducedMotion of ['reduce', 'no-preference']) {
    await page.emulateMedia({ reducedMotion });
    await thumb.click();
    await image.waitFor();
    await image.evaluate(img => Promise.all(img.getAnimations().map(a => a.finished)));
    assert(await viewer.evaluate((el, {x,y}) => document.elementFromPoint(x, y) === el, spot));
    await touchBackdrop();
    await touch('touchEnd');
    if (reducedMotion === 'no-preference') {
      // Hold the second tap across the closing animation. Its synthesized
      // click would land on the answer once the dialog is gone.
      await touchBackdrop();
      assert(await viewer.evaluate(el => el.classList.contains('closing')));
    }
    await viewer.waitFor({state: 'detached'});
    assert(await lastLayout.evaluate((el, {x,y}) => el.contains(document.elementFromPoint(x, y)), spot));
    if (reducedMotion === 'no-preference') await touch('touchEnd');
    assert.equal((await read('gallery/layout')).note.kind, 'QUESTION');
    assert.deepEqual(mutations.slice(beforeDismiss), [], 'backdrop tap must not submit an answer');
    await unguarded();
  }
  await page.emulateMedia({ reducedMotion: 'reduce' });
  await cdp.detach();
  // Closed before the second click, which then lands on the answer itself.
  for (const touch of [false, true]) {
    await thumb.click();
    await image.waitFor();
    await doubleClick(page, spot, () => viewer.waitFor({state: 'detached'}), { touch });
    assert.equal((await read('gallery/layout')).note.kind, 'QUESTION');
    assert.deepEqual(mutations.slice(beforeDismiss), [], 'a double-click must not submit an answer');
    await unguarded();
  }
  await Promise.all([
    page.waitForResponse(r => r.url().endsWith('/answer') && r.ok()),
    lastLayout.click(),
  ]);
  await visit('/memory?note=gallery%2Flayout');
  await page.locator('.history .private-thumb').first().waitFor();
  await expect(page.locator('.history .private-thumb')).toHaveCount(32);
  assert.deepEqual(errors, []);
});

test('double-clicking the viewer closed keeps the reader beneath', async ({ browser, fab: url }) => {
  const { page, uploads, viewer, image, reader, visit, note } = await gallery(browser, url);
  await note({ id: 'gallery', kind: 'TASK', text: 'Review screenshots', uploads: uploads.slice(0, 1) });
  await visit('/memory?note=gallery');
  for (const place of ['backdrop', 'Close']) {
    await reader.locator('.private-thumb').click();
    await image.waitFor();
    const close = await viewer.getByRole('button', { name: 'Close' }).boundingBox();
    const spot = place === 'Close' ? { x: close.x + close.width / 2, y: close.y + close.height / 2 } : { x: 60, y: 940 };
    await doubleClick(page, spot, () => viewer.waitFor({state: 'detached'}));
    await expect(reader).toBeVisible();
  }
  // Not a double-click: the reader's own backdrop still closes it.
  await page.mouse.click(60, 300);
  await reader.waitFor({state: 'detached'});
});

test('an image stays evidence after its note is revised and moved', async ({ browser, fab: url }) => {
  const { page, errors, uploads, viewer, image, reader, visit, note, read } = await gallery(browser, url);
  await page.setViewportSize({width: 390, height: 760});
  // Evidence remains navigable from another scope after a move. The
  // selected caption belongs to revision 3, even for identical pixels.
  const output = { id: 'gallery/export/check', kind: 'RESULT', text: 'Menu' };
  await note({ id: 'gallery/export', kind: 'TASK', text: 'Review export' });
  await note(output);
  await note(output);
  await note({ ...output, text: 'Menu details.\n\n'.repeat(100), uploads: uploads.slice(0, 2) });
  const selection = (await read(output.id)).note.citation + ':image:2';
  await note({ id: 'docs/view', kind: 'DECISION', text: 'Use the menu', evidence: [selection] });
  const chosen = (await read('docs/view')).note.citation;
  await note({ id: 'gallery/export', kind: 'TASK', text: 'Review export', status: 'DONE', evidence: [output.id, chosen] });
  await note({ ...output, text: 'Replacement', uploads: uploads.slice(2, 3) });
  const moved = await page.request.post('/v1/scopes/gallery%2Fexport/move', { data: { to: 'archive/export' } });
  assert.equal(moved.status(), 200, await moved.text());
  await visit('/memory?note=archive%2Fexport');
  await reader.getByRole('link', { name: 'DECISION docs/view · rev 1' }).click();
  await reader.getByRole('link', { name: /archive\/export\/check · rev 3 · image #2/ }).click();
  const checkLanding = async () => {
    await reader.locator('.pinned-image img').evaluate(img => img.decode());
    assert(await reader.evaluate(el => {
      const frame = el.querySelector('.pinned-image').getBoundingClientRect();
      return frame.top >= el.querySelector('.reader-bar').getBoundingClientRect().bottom &&
        frame.bottom <= el.getBoundingClientRect().bottom;
    }), 'selected image and caption above the fold');
    await expect(reader.locator('.reader-actions .mono')).toHaveText(selection, { useInnerText: true });
  };
  await checkLanding();
  await page.reload();
  await checkLanding();
  await expect(reader).toHaveText(/Image #2 · Preview 2/, { useInnerText: true });
  await expect(reader).not.toHaveText(/Replacement|Preview 1|Preview 3/, { useInnerText: true });
  await expect(reader.locator('.private-thumb')).toHaveCount(1);
  await reader.locator('.private-thumb').click();
  await image.waitFor();
  await expect(viewer.getByRole('button', { name: 'Next' })).toHaveCount(0);
  await page.keyboard.press('Escape');
  await viewer.waitFor({state: 'detached'});
  await expect(reader).toBeVisible();
  await reader.getByText('View full revision').click();
  await reader.getByText('1 · Preview 1', {exact: true}).waitFor();
  await expect(reader.locator('.private-thumb')).toHaveCount(2);
  assert(await reader.evaluate(el => el.scrollWidth <= el.clientWidth));
  await visit('/memory?note=archive%2Fexport%2Fcheck');
  await reader.locator('[data-delete="note:archive/export/check"]').click();
  await page.locator('.modal-body').getByText('docs/view · rev 1 will lose access to archive/export/check · rev 3 · image #2', {exact: true}).waitFor();
  assert.deepEqual(errors, []);
});

// A page with sixteen screenshots to upload, of different sizes.
async function gallery(browser, url) {
  const notes = await notesPage(browser, url, { width: 1440, height: 960 });
  const { page, visit } = notes;
  await visit('/');
  await page.locator('[data-queue="Questions"]').waitFor();
  const preview = (await page.screenshot()).toString('base64');
  const uploads = Array.from({length: 16}, (_, i) => ({
    type: 'image/png', caption: `Preview ${i + 1}`, data: preview,
  }));
  const clip = async (width, height) => (await page.screenshot({clip: {x: 0, y: 0, width, height}})).toString('base64');
  uploads[2].data = await clip(320, 200);
  uploads[3].data = uploads[4].data = await clip(390, 844);
  uploads[3].caption = 'A longer explanation of the first alternative that wraps across multiple lines on a phone.';
  const viewer = page.locator('dialog.private-viewer');
  return { ...notes, uploads, viewer, image: viewer.locator('img') };
}
