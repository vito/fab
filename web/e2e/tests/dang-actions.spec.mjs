import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test, painted, quiet } from '../fixtures.mjs';
import { dang } from '../dang.mjs';

test.use({ demo: { held: true, manual: true } });
const home = dang + '?page=home';
const button = (p, name) => p.getByRole('button', { name, exact: true });
const enter = async (browser, fab, path = home) => {
  const p = await browser.newPage({baseURL: fab});
  await quiet(p);
  await p.goto(path);
  await expect(p.locator('.floor-need').first()).toBeVisible();
  return p;
};

// Use Elm against the same catalogue and ledger as the request oracle.
test('review-only stage dependencies, keyboard model selection, default base and refusal match Elm', async ({browser, fab}) => {
  const writes = [];
  for (const path of ['/', home]) {
    const p = await enter(browser, fab, path);
    await p.route('**/v1/workstreams', r => {
      if (r.request().method() !== 'POST') return r.continue();
      writes.push(r.request().postDataJSON());
      return r.fulfill({status: 409, json: {error: 'Path already taken'}});
    });
    await button(p, 'New workstream').click();
    const form = p.locator('.composer');
    const launch = button(form, 'Start');
    await expect(launch).toBeDisabled();
    await form.getByLabel('Title').fill('  42 Add a parser! ');
    await form.getByLabel('Repo', {exact:true}).fill('demo/Tool.git');
    await expect(form.getByLabel('Path')).toHaveValue('tool/ws-42-add-a-parser');
    await form.getByLabel('Brief').fill('  Keep it small.  ');
    await form.getByRole('checkbox', {name:'Build'}).uncheck();
    await expect(launch).toBeDisabled();
    await expect(form.getByRole('checkbox', {name:'Gate'})).toBeDisabled();
    await expect(form.getByRole('checkbox', {name:'Deliver'})).not.toBeChecked();
    await expect(form.locator('[data-setting=build]')).toHaveCount(0);
    await form.getByLabel('Existing PRs').fill('demo/Tool#4, demo/Tool#5');
    const trigger = form.locator('[data-setting=gate] .model-trigger');
    await trigger.click();
    const picker = form.getByRole('combobox', {name:'Gate model', exact:true});
    await picker.fill('anthropic claude-sonnet-5');
    await expect(form.locator('model-options [role=option]').first()).toContainText('Anthropic');
    await picker.press('Enter');
    await expect(trigger).toContainText('Claude');
    await trigger.click();
    const effort = form.getByLabel('Effort', {exact:true});
    await effort.selectOption('high');
    await effort.press('Escape');
    await expect(picker).toHaveCount(0);
    await expect(trigger).toContainText('High');
    await launch.click();
    await expect(form).toContainText('Path already taken');
    await expect(launch).toBeEnabled();
    await p.close();
  }
  assert.equal(writes.length, 2);
  assert.deepEqual(writes[1], writes[0]);
  assert.deepEqual(writes[1].models, {gate:{model:'claude-sonnet-5', effort:'high'}});
  assert.equal(writes[1].base, '');
});

test('ready prefill is not consent; even before the next feed a changed revision fails closed', async ({browser, fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  const task = {id:'scope/task', title:'Review', brief:'Private fixture', repos:['one/test','two/test'], rev:1};
  const writes = [];
  p.on('request', r => { if (r.method() !== 'GET') writes.push(r.url()); });
  await p.route('**/v1/ready', r => r.fulfill({json:{ready:[task]}}));
  await p.goto(home);
  await button(p, 'Start…').press('Enter');
  await expect(p.getByLabel('Path')).toHaveValue(task.id);
  await expect(p.getByLabel('Repo', {exact:true})).toHaveValue('');
  await expect(p.getByLabel('Brief')).toHaveValue(task.brief);
  await expect(p.locator('#composer-start')).toBeEnabled();
  task.rev++;
  await p.locator('#composer-start').click();
  await expect(p.locator('dialog')).toContainText('TASK changed');
  await expect(p.locator('#composer-start')).toBeDisabled();
  assert.deepEqual(writes, []);
  assert.equal(p.url(), fab + home);
});

test('a committed unique start with lost response is not repeated on return', async ({browser, fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  await p.goto(dang + '?page=usage');
  await p.locator('.topbar').getByText('Home').click();
  const writes = [];
  let release;
  const hold = new Promise(r => { release = r; });
  await p.route('**/v1/workstreams', async r => {
    if (r.request().method() !== 'POST') return r.continue();
    writes.push(r.request().postDataJSON());
    const response = await r.fetch();
    assert.equal(response.status(), 201);
    await hold;
    await r.abort();
  });
  await button(p,'New workstream').click();
  await p.getByLabel('Title').fill('Only once');
  await p.getByLabel('Repo', {exact:true}).fill('test/shop');
  await expect(p.locator('#composer-start')).toBeEnabled();
  await p.locator('form.composer').evaluate(f => { f.requestSubmit(); f.requestSubmit(); });
  await expect(p.locator('#composer-start')).toBeDisabled();
  await expect(p.locator('[data-card="shop/only-once"]')).toHaveCount(1);
  await p.goBack();
  await expect(p.locator('.floor')).toHaveCount(0);
  release();
  await p.goForward();
  await expect(p.locator('dialog')).toContainText('Outcome unknown');
  await expect(p.locator('[data-card="shop/only-once"]')).toHaveCount(1);
  await p.getByLabel('Title').press('Enter');
  await painted(p);
  assert.equal(writes.length, 1);
  assert.equal(writes[0].unique, true);
  const {workstreams} = await (await p.request.get('/v1/workstreams')).json();
  assert.deepEqual(workstreams.filter(w => w.title === 'Only once').map(w => w.id), ['shop/only-once']);
});

test('notification selection is frozen; replacement is only for one receipt', async ({browser, fab}) => {
  const p = await enter(browser, fab);
  const writes = [];
  await p.route('**/v1/notifications', async r => {
    const body = r.request().postDataJSON();
    writes.push(body);
    const [ws, ...rest] = body.workstreams;
    await r.fulfill({status:201, json:{notifications:[{ws,id:19,text:body.text}],skipped:rest.map(ws => ({ws,reason:'done'}))}});
  });
  await button(p,'Notify…').click();
  const notify = button(p,'Notify');
  await p.locator('dialog textarea').fill('  One update  ');
  await expect(notify).toBeDisabled();
  await button(p,'Select all').click();
  const paths = await p.locator('[data-choice]').evaluateAll(rows => rows.map(r => r.dataset.choice).sort());
  assert.ok(paths.length > 1);
  assert.equal((await p.request.post('/v1/workstreams',{data:{path:'shop/new',title:'New',repo:'demo/shop'}})).status(),201);
  await expect(p.locator('[data-card="shop/new"]')).toHaveCount(1);
  await expect(p.locator('[data-choice]')).toHaveCount(paths.length);
  await notify.click();
  await expect(p.locator('dialog')).toContainText('Skipped, already finished');
  await expect(p.locator('dialog')).toContainText(paths[1]);
  await button(p,'Replace').click();
  await expect(button(p,'Replace')).toBeDisabled();
  await p.getByLabel('Replacement notification').fill('  Revised ');
  await button(p,'Replace').click();
  await expect(p.locator('dialog')).toContainText('Recorded for 1 workstream');
  assert.deepEqual(writes,[{workstreams:paths,text:'One update',replaces:0},{workstreams:[paths[0]],text:'Revised',replaces:19}]);
});

test('approval insertion and disappearance between press and release never change target', async ({browser,fab}) => {
  const p = await enter(browser, fab);
  const writes = [];
  p.on('request', r => { if (r.method() !== 'GET') writes.push(r.url()); });
  await p.locator('[data-need*=demo02]').click();
  const pane = p.locator('.inbox-pane');
  await expect(pane.locator('[data-decision]')).toHaveCount(2);
  await expect(pane.locator('.always')).toHaveCount(0);
  const once = button(pane,'Allow once');
  const {needs} = await (await p.request.get('/v1/needs')).json();
  const added = {...needs[0], id:'new:p',ws:'new',prompt:{...needs[0].prompt,id:'p',ws:'new',message:'New approval'}};
  let list = [added,...needs];
  await p.route('**/v1/needs', r => r.fulfill({json:{needs:list}}));
  const change = () => p.request.post('/v1/notes',{data:{id:'test/reorder',kind:'TASK',text:'Reload ' + list.length}});
  await once.focus();
  await change();
  await expect(p.locator('.inbox-row').first()).toHaveAttribute('data-item','new:p');
  await expect(once).toBeFocused();
  await once.hover();
  await p.mouse.down();
  list = [added];
  await change();
  await expect(pane).toContainText('No longer');
  await p.mouse.up();
  await p.keyboard.press('Enter');
  await painted(p);
  assert.deepEqual(writes,[]);
});

test('a secret goes only to the selected session, never to HTML or history', async ({browser,fab}) => {
  const p = await enter(browser, fab);
  await p.setViewportSize({width:375,height:800});
  const logs = [];
  p.on('console', m => logs.push(m.text()));
  await p.locator('[data-need*=demo06]').press('Enter');
  const field = p.getByLabel('secret');
  await expect(button(p,'Send')).toBeDisabled();
  const fixture = 'generated-test-input';
  await field.fill(fixture);
  const privateState = () => p.evaluate(() => [location.href, JSON.stringify(history.state), document.documentElement.outerHTML, JSON.stringify(localStorage), JSON.stringify(sessionStorage)].join(' '));
  assert.ok(!(await privateState()).includes(fixture));
  const sent = p.waitForRequest(r => r.method() === 'POST');
  await field.press('Enter');
  const request = await sent;
  assert.ok(request.url().includes('/v1/prompts/fab%2Fdemo%2Fprompts/demo06'));
  assert.deepEqual(request.postDataJSON(), {secret:fixture});
  await expect(p.locator('.inbox-pane')).toContainText('No longer');
  assert.ok(!(await privateState()).includes(fixture));
  assert.ok(!logs.join(' ').includes(fixture));
});
