import assert from 'node:assert/strict';
import { expect } from '@playwright/test';
import { test, doubleClick, painted, quiet } from '../fixtures.mjs';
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

// Force overlap independent of fonts, viewport and the number of tasks.
async function doubleClickAcross(p, from, to, selectors) {
  await p.addStyleTag({content: `
    .floor * { animation:none !important; }
    ${selectors} { position:fixed; top:320px; left:800px; z-index:100; }
  `});
  const spot = {x:820, y:335};
  // The hit can be the button's SVG or one of its paths.
  const atSpot = el => el.evaluate((e, {x,y}) => e === document.elementFromPoint(x,y)?.closest('button'), spot);
  assert(await atSpot(from));
  await doubleClick(p, spot, async () => {
    await expect(to).toBeEnabled();
    assert(await atSpot(to));
  });
}

for (const queue of [false, true]) {
  test(`double-clicking Start… in the Ready ${queue ? 'reader' : 'lane'} never submits`, async ({browser, fab}) => {
    const p = await enter(browser, fab, home + (queue ? '&queue=ready' : ''));
    const opener = button(p.locator(queue ? '.inbox-pane' : '.floor-ready'), 'Start…').first();
    await expect(opener).toBeVisible();
    await p.evaluate(() => {
      window.submits = 0;
      document.addEventListener('submit', () => window.submits++, true);
    });
    const selector = queue ? '.ready-card button' : '.floor-ready-row:first-child .btn';
    const writes = [];
    await p.route('**/v1/workstreams', r => {
      if (r.request().method() !== 'POST') return r.continue();
      writes.push(r.request().postDataJSON());
      return r.fulfill({status:409,json:{error:'Fixture only'}});
    });
    const start = p.locator('#composer-start');
    await doubleClickAcross(p, opener, start, `${selector}, #composer-start`);
    await expect(start).toBeEnabled();
    assert.equal(await p.evaluate(() => window.submits), 0);
    assert.deepEqual(writes, []);
    await start.press('Enter');
    await expect(p.locator('form.composer')).toContainText('Fixture only');
    assert.equal(writes.length, 1);
  });
}

test('holding Enter through Ready prefill never launches the draft', async ({browser, fab}) => {
  const p = await browser.newPage({baseURL:fab});
  const task = {id:'probe/held',title:'Test',brief:'Review first',repos:['one/test','two/test'],rev:1};
  await p.route('**/v1/ready', r => r.fulfill({json:{ready:[task]}}));
  const writes = [];
  await p.route('**/v1/workstreams', r => {
    if (r.request().method() !== 'POST') return r.continue();
    writes.push(r.request().postDataJSON());
    return r.fulfill({status:409,json:{error:'Fixture only'}});
  });
  await p.goto(home);
  await button(p,'Start…').focus();
  await p.keyboard.down('Enter');
  const repo = p.getByLabel('Repo',{exact:true});
  const start = p.locator('#composer-start');
  await expect(start).toBeEnabled();
  await expect(repo).toBeFocused();
  await p.evaluate(() => {
    window.submits = 0;
    document.addEventListener('submit', () => window.submits++, true);
  });
  await p.keyboard.down('Enter');
  await start.focus();
  await p.keyboard.down('Enter');
  await p.keyboard.up('Enter');
  await painted(p);
  assert.equal(await p.evaluate(() => window.submits), 0);
  assert.deepEqual(writes, []);
  await repo.fill('two/test');
  await repo.press('Enter');
  await expect(p.locator('form.composer')).toContainText('Fixture only');
  assert.deepEqual(writes.map(w => w.repo), ['two/test']);
});

for (const source of ['New', 'Ready']) {
  test(`${source}: holding Enter on Build model cannot choose an override`, async ({browser, fab}) => {
    const p = await enter(browser, fab);
    const writes = [];
    await p.route('**/v1/workstreams', r => {
      if (r.request().method() !== 'POST') return r.continue();
      writes.push(r.request().postDataJSON());
      return r.fulfill({status:409, json:{error:`Intercepted ${writes.length}`}});
    });
    if (source === 'Ready') {
      await button(p.locator('.floor-ready-row').filter({hasText:'fab/tools/browser'}), 'Start…').click();
    } else {
      await button(p,'New workstream').click();
      await p.getByLabel('Title').fill('Review models');
      const brief = p.getByLabel('Brief');
      await brief.focus();
      await p.keyboard.down('Enter');
      await p.keyboard.down('Enter');
      await p.keyboard.up('Enter');
      await expect(brief).toHaveValue('\n\n');
    }
    const build = p.locator('[data-setting=build]');
    const trigger = build.locator('.model-trigger');
    const picker = build.getByRole('combobox', {name:'Build model'});
    const start = p.locator('#composer-start');
    await expect(start).toBeEnabled();
    await expect(build).toContainText('Engine default');
    const holdEnter = async () => {
      await trigger.focus();
      await p.keyboard.down('Enter');
      await expect(picker).toBeFocused();
      await p.keyboard.down('Enter');
      await p.keyboard.up('Enter');
      await painted(p);
    };
    await holdEnter();
    const stayedOpen = await picker.isVisible();
    assert.deepEqual(writes, []);
    // Moving focus out dismisses the menu without committing its highlight.
    await start.focus();
    await expect(picker).toHaveCount(0);
    await start.press('Enter');
    await expect(p.locator('form.composer')).toContainText('Intercepted 1');
    assert.deepEqual(writes[0].models, {});
    assert(stayedOpen);
    await expect(build).toContainText('Engine default');

    await holdEnter();
    await expect(picker).toBeFocused();
    await picker.dispatchEvent('keydown', {key:'Enter', isComposing:true});
    await picker.press('ArrowDown');
    await expect(picker).toHaveAttribute('aria-activedescendant','model-option-1');
    await picker.fill('anthropic claude-sonnet-5');
    await picker.press('Enter');
    await expect(trigger).toContainText('Claude Sonnet 5');
    await start.press('Enter');
    await expect(p.locator('form.composer')).toContainText('Intercepted 2');
    assert.deepEqual(writes.map(w => w.models), [{}, {build:{model:'claude-sonnet-5'}}]);
  });
}

test('Escape returns to the same Ready action and scroll positions', async ({browser, fab}) => {
  const p = await enter(browser, fab, home + '&queue=ready');
  await p.setViewportSize({width:1280,height:640});
  // Exercise both scroll containers even with a small seed.
  await p.addStyleTag({content: '.inbox-row { min-height:220px } .ready-card .prose { min-height:650px }'});
  const row = p.locator('.inbox-row').last();
  await row.click();
  await expect(row).toHaveAttribute('aria-pressed','true');
  const start = button(p.locator('.inbox-pane'),'Start…');
  await start.scrollIntoViewIfNeeded();
  await start.focus();
  const positions = () => p.locator('.inbox-list,.inbox-pane').evaluateAll(els => els.map(el => el.scrollTop));
  const before = await positions();
  assert(before.length === 2 && before.every(y => y > 0));
  await p.keyboard.press('Enter');
  await expect(p.locator('#composer-start')).toBeEnabled();
  await p.keyboard.press('Escape');
  await expect(start).toBeFocused();
  await expect(row).toHaveAttribute('aria-pressed','true');
  assert.deepEqual(await positions(),before);
});

test('clearing a custom path resumes suggestions and unique starts as in Elm', async ({browser, fab}) => {
  for (const path of ['/', home]) {
    const p = await enter(browser, fab, path);
    await button(p,'New workstream').click();
    const form = p.locator('.composer');
    const title = form.getByLabel('Title');
    const repo = form.getByLabel('Repo', {exact:true});
    const dest = form.getByLabel('Path');
    await title.fill('Take one');
    await dest.fill('custom/path');
    await repo.fill('demo/atlas');
    await expect(dest).toHaveValue('custom/path');
    await dest.fill('');
    await title.fill('Take two');
    await expect(dest).toHaveValue('atlas/take-two');
    await dest.fill('   ');
    await repo.fill('demo/shop');
    await expect(dest).toHaveValue('shop/take-two');
    const post = p.waitForRequest(r => r.method() === 'POST');
    await button(form,'Start').click();
    const body = (await post).postDataJSON();
    assert.equal(body.path,'shop/take-two');
    assert.equal(body.unique,true);
    await p.close();
  }
});

test('a Ready task shows only matching history; Start adopts its exact path', async ({browser,fab}) => {
  const p = await enter(browser,fab);
  const row = p.locator('.floor-ready-row').filter({hasText:'dagger/engine/agent-events'});
  await row.locator('.floor-ready-main').click();
  const pane = p.locator('.inbox-pane');
  await expect(pane).toContainText('Revision 1');
  await expect(pane).toContainText('Waiting · 1');
  await button(pane,'Start…').click();
  await expect(p.getByLabel('Path')).toHaveValue('dagger/engine/agent-events');
  await expect(p.getByLabel('Repo', {exact:true})).toHaveValue('dagger/dagger');
  await p.getByLabel('Brief').fill('A revised brief');
  const post = p.waitForRequest(r => r.method() === 'POST');
  await button(p,'Start').click();
  const body = (await post).postDataJSON();
  assert.equal(body.path,'dagger/engine/agent-events');
  assert.equal(body.unique,false);
  assert.equal(body.brief,'A revised brief');
  assert.deepEqual(body.models,{});
  await expect(p.locator('dialog')).toHaveCount(0);
  await expect(p.locator('.composer-status')).toContainText(body.path);
  await expect(row).toHaveCount(0);
  await expect(p.locator(`[data-card="${body.path}"]`)).toBeVisible();
});

test('a factory recommendation is inert, and retirement needs the matching preview', async ({browser,fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  const q = {id:'shop/task:Q1',ws:'shop/task',instance:73,key:'Q1',kind:'gate-cap',text:'Gate cap reached',options:['Retry','Abandon'],recommended:'Retry'};
  const writes = [];
  await p.route('**/v1/needs', r => r.fulfill({json:{needs:[{id:q.id,ws:q.ws,kind:'question',question:q}]}}));
  await p.route('**/v1/workstreams/shop%2Ftask/abandon', r => {
    if (r.request().method() === 'GET') return r.fulfill({json:{token:'preview',pulls:[{number:1,repo:'test/shop',branch:'work',state:'OPEN',closable:true}],questions:['drop'],shared:['keep']}});
    return r.fulfill({json:{abandoned:true}});
  });
  p.on('request', r => { if (r.method()==='POST') writes.push(r.postDataJSON()); });
  await p.goto(home+'&queue=needs');
  const send = button(p,'Send answer');
  await expect(send).toBeDisabled();
  await p.getByRole('radio',{name:/Retry/}).check();
  await p.getByLabel('Answer',{exact:true}).fill('Only for a retry');
  await p.getByRole('radio',{name:'Abandon'}).check();
  await send.click();
  const preview = p.getByRole('dialog',{name:'Abandon workstream'});
  await expect(preview).toContainText('Drop without answering: drop');
  await expect(preview).toContainText('Keep open for other work: keep');
  await preview.getByRole('checkbox').uncheck();
  assert.deepEqual(writes,[]);
  await button(preview,'Abandon').click();
  await expect(p.locator('.need-sent')).toHaveText('Workstream abandoned.');
  assert.deepEqual(writes,[{token:'preview',closeDraftPRs:false,question:q.key,expected:q.instance,answer:'Abandon'}]);
});

test('only the recommended option says so; a live change preserves the selected draft', async ({browser,fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  const q = {id:'shop/task:Q1',ws:'shop/task',instance:4,key:'Q1',kind:'gate-cap',text:'Try again?',options:['Yes','No','Other'],recommended:'Yes'};
  const writes = [];
  await p.route('**/v1/needs', r => r.fulfill({json:{needs:[{id:q.id,ws:q.ws,kind:'question',question:q}]}}));
  p.on('request', r => { if (r.method()==='POST') writes.push(r.url()); });
  await p.goto(home+'&queue=needs');
  const choices = p.locator('.inbox-choices');
  const labels = async () => {
    const expected = q.options.map(s => s === q.recommended ? s + ' Recommended' : s);
    await expect.poll(() => choices.locator('label').evaluateAll(nodes => nodes.map(n => n.innerText.trim().replace(/\s+/g,' ')))).toEqual(expected);
    for (const name of expected) await expect(choices.getByRole('radio',{name,exact:true})).toBeVisible();
    // Shared controls are also used outside .floor, where hidden pills can display flex.
    await expect(choices.locator('.pill')).toHaveCount(q.recommended ? 1 : 0);
  };
  await labels();
  await expect(button(p,'Send answer')).toBeDisabled();
  const yes = choices.getByRole('radio').first();
  await yes.check();
  const draft = p.getByLabel('Answer',{exact:true});
  await draft.fill('Once only');
  for (const recommended of ['No','']) {
    q.recommended = recommended;
    const changed = await p.request.post('/v1/notes',{data:{id:'test/recommendation',kind:'TASK',text:'Update: '+recommended}});
    assert.equal(changed.ok(),true);
    await labels();
    await expect(draft).toBeFocused();
    await expect(draft).toHaveValue('Once only');
    await expect(yes).toBeChecked();
  }
  assert.deepEqual(writes,[]);
});

test('a replacement question cannot inherit consent, even when it reuses the path', async ({browser,fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  const question = {id:'shop/task:Q1',ws:'shop/task',instance:4,key:'Q1',kind:'gate-cap',text:'Gate cap reached',options:['Retry','Abandon'],recommended:'Retry'};
  const writes = [];
  let open = true;
  await p.route('**/v1/needs', r => r.fulfill({json:{needs:open ? [{id:question.id,ws:question.ws,kind:'question',question}] : []}}));
  await p.route('**/v1/questions/**/answer', r => {
    writes.push(r.request().postDataJSON());
    open = false;
    return r.fulfill({json:{question}});
  });
  await p.goto(home+'&queue=needs');
  const send = button(p,'Send answer');
  await p.getByRole('radio',{name:/Retry/}).check();
  await p.getByLabel('Answer',{exact:true}).fill('Old guidance');
  await send.hover();
  await p.mouse.down();
  question.instance++;
  await p.request.post('/v1/notes',{data:{id:'test/changed',kind:'TASK',text:'Refresh'}});
  await expect(p.locator('.inbox-pane')).toContainText('No longer');
  await p.mouse.up();
  await p.locator('.inbox-row').click();
  await expect(send).toBeDisabled();
  assert.deepEqual(writes,[]);
  await p.getByRole('radio',{name:/Retry/}).check();
  await expect(p.getByLabel('Answer',{exact:true})).toHaveValue('');
  await p.getByLabel('Answer',{exact:true}).fill(' New guidance ');
  await send.click();
  const pane = p.locator('.inbox-pane');
  await expect(pane).toContainText('No longer');
  await expect(pane.getByText('Answer sent.')).toBeVisible();
  // FailStep can reopen the very same instance.
  open = true;
  await p.request.post('/v1/notes',{data:{id:'test/reopened',kind:'TASK',text:'Refresh'}});
  await p.locator('.inbox-row').click();
  await expect(send).toBeDisabled();
  await expect(pane.getByRole('radio',{checked:true})).toHaveCount(0);
  await p.getByRole('radio',{name:/Retry/}).check();
  await expect(p.getByLabel('Answer',{exact:true})).toHaveValue('');
  assert.deepEqual(writes,[{answer:'Retry\n\nNew guidance',expected:5}]);
  await send.click();
  await expect(pane).toContainText('No longer');
  assert.deepEqual(writes[1],{answer:'Retry',expected:5});
});

test('a factory question can reopen between reads without inheriting the accepted answer', async ({browser,fab}) => {
  const p = await browser.newPage({baseURL:fab});
  await quiet(p);
  const question = {id:'shop/task:Q1',ws:'shop/task',instance:73,key:'Q1',kind:'gate-cap',text:'Try again?',options:['Retry','Abandon']};
  const writes = [];
  let hold = false;
  const pending = [];
  await p.route('**/v1/needs', async r => {
    const text = writes.length ? 'Reopened' : hold ? 'Older snapshot' : question.text;
    if (hold) await new Promise(resolve => pending.push(resolve));
    await r.fulfill({json:{needs:[{id:question.id,ws:question.ws,kind:'question',question:{...question,text}}]}});
  });
  await p.route('**/v1/questions/**/answer', r => {
    writes.push(r.request().postDataJSON());
    return r.fulfill({json:{question}});
  });
  await p.goto(home+'&queue=needs');
  await p.getByRole('radio',{name:'Retry'}).check();
  hold = true;
  await p.request.post('/v1/notes',{data:{id:'test/older',kind:'TASK',text:'Refresh'}});
  await expect.poll(() => pending.length).toBe(1);
  const send = button(p,'Send answer');
  await send.click();
  await expect(p.locator('.need-sent')).toHaveText('Answer sent.');
  pending.shift()();
  await expect(p.locator('.inbox-pane')).toContainText('Older snapshot');
  await expect(p.locator('.need-sent')).toHaveText('Answer sent.');
  await expect.poll(() => pending.length).toBe(1);
  hold = false;
  pending.shift()();
  await expect(p.locator('.inbox-pane')).toContainText('Reopened');
  await expect(p.getByRole('radio',{name:'Retry'})).toBeEnabled();
  await expect(send).toBeDisabled();
  assert.deepEqual(writes,[{answer:'Retry',expected:73}]);
});

for (const [action, dismiss, selector] of [
  ['Notify…', 'Cancel', 'form.composer > .row > button[type=button]'],
  ['New workstream', 'Cancel', 'form.composer > .row > button[type=button]'],
  ['New workstream', 'Close', 'dialog:not(.inbox-queues) .inbox-close'],
  ['Notify…', 'Done', '.composer[role=status] > button'],
]) {
  test(`double-clicking ${action} ${dismiss} after Back cannot approve the revealed request`, async ({browser,fab}) => {
    const p = await enter(browser,fab);
    const grants = [];
    await p.route('**/v1/prompts/**', r => {
      grants.push(r.request().postDataJSON());
      return r.fulfill({status:409,json:{error:'Fixture only'}});
    });
    await button(p,'All work').press('Enter');
    const approve = p.locator('.inbox-pane [data-decision=forever]');
    await expect(approve).toBeEnabled();
    await button(p,'Close').press('Enter');
    await button(p,action).press('Enter');
    if (dismiss === 'Done') {
      await p.locator('dialog textarea').fill('Demo only');
      await p.locator('[data-choice] input').first().check();
      await button(p,'Notify').press('Enter');
    }
    const exit = button(p,dismiss);
    await expect(exit).toBeEnabled();
    await p.goBack();
    await expect(p).toHaveURL(/queue=needs/);
    await painted(p);
    await doubleClickAcross(p, exit, approve, `${selector}, [data-decision=forever]`);
    assert.deepEqual(grants, []);
    await button(p,'Allow once').press('Enter');
    await expect(p.locator('.inbox-pane')).toContainText('Fixture only');
    assert.deepEqual(grants, [{approval:'once'}]);
  });
}

for (const action of ['New workstream','Notify…']) {
  test(`Back keeps ${action} above All work until the draft is dismissed`, async ({browser,fab}) => {
    const p = await enter(browser,fab);
    await button(p,'All work').click();
    await button(p,'Close').click();
    await expect(p.getByRole('dialog')).toHaveCount(0);
    await button(p,action).click();
    const draft = p.locator('dialog textarea').first();
    await draft.fill('Preserve this draft');
    await p.goBack();
    await expect(p).toHaveURL(/queue=needs/);
    await painted(p);
    await expect(p.locator('dialog')).toHaveCount(1);
    await expect(draft).toHaveValue('Preserve this draft');
    await button(p,'Cancel').click();
    await p.locator('[data-item*=demo06]').click();
    const field = p.getByLabel('secret');
    await field.fill('test-input');
    const post = p.waitForRequest(r => r.method() === 'POST');
    await field.press('Enter');
    assert.deepEqual((await post).postDataJSON(),{secret:'test-input'});
    await expect(p.locator('.inbox-pane')).toContainText('No longer');
  });
}

test('chief approvals link to the conversation and cannot grant persistent access', async ({browser,fab,clock}) => {
  const p = await enter(browser,fab);
  const res = await p.request.post('/v1/conversations',{data:{text:'Demo: ask approval choice'}});
  const {conversation:{id}} = await res.json();
  await clock.settle(id);
  const session = `chief@${id}-1`;
  await p.locator(`[data-need="${session}:1"]`).click();
  const pane = p.locator('.inbox-pane');
  await expect(pane.getByRole('link',{name:'Open conversation'})).toHaveAttribute('href','/conversations/'+id);
  await expect(pane.locator('a[href^="/ws/"], .always, [data-decision=forever]')).toHaveCount(0);
  const post = p.waitForRequest(r => r.method() === 'POST');
  await button(pane,'Allow once').click();
  const req = await post;
  assert.equal(decodeURIComponent(new URL(req.url()).pathname), `/v1/prompts/${session}/1`);
  assert.deepEqual(req.postDataJSON(),{approval:'once'});
  await expect(pane).toContainText('No longer');
});

test('rules require a preview and explicit save; cancel grants nothing', async ({browser,fab}) => {
  const p = await enter(browser,fab);
  const writes = [];
  p.on('request', r => { if (r.method()==='POST') writes.push(r.postDataJSON()); });
  await p.locator('[data-need*=demo01]').click();
  await p.locator('.always').click();
  await expect(p.locator('.rulebox pre')).toContainText('[[prompts.rules]]');
  await p.locator('.rulebox').getByRole('radio',{name:/exact version/}).check();
  await expect(p.locator('.rulebox').getByRole('radio',{name:/exact version/})).toBeChecked();
  await button(p,'Cancel').click();
  assert.deepEqual(writes,[{scope:'',save:false},{scope:'moduleRef',save:false}]);
  await p.locator('[data-item*=demo03]').click();
  await p.getByLabel('notes',{exact:true}).fill('  context ');
  await p.getByLabel('other answer').fill(' Selected ');
  await button(p,'Answer').click();
  await expect(p.locator('[data-item*=demo03]')).toHaveCount(0);
  assert.deepEqual(writes[2],{choice:{other:'Selected',notes:'context'}});
});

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

test('a failed settings read retains the draft; a cloud engine requires an explicit choice', async ({browser,fab}) => {
  const p = await enter(browser,fab);
  let failing = true;
  await p.route('**/v1/settings', r => failing ? r.fulfill({status:503,body:''}) : r.fulfill({json:{
    models:{build:{}, gate:{}, report:{}},cloudEngine:{version:'demo'}
  }}));
  const writes = [];
  await p.route('**/v1/workstreams', r => {
    if (r.request().method() !== 'POST') return r.continue();
    writes.push(r.request().postDataJSON());
    return r.fulfill({status:400,json:{error:'Fixture only'}});
  });
  await button(p,'New workstream').click();
  await p.getByLabel('Title').fill('Keep me');
  await expect(p.locator('dialog')).toContainText('Could not load settings');
  await expect(button(p,'Start')).toBeDisabled();
  failing = false;
  await button(p,'Retry settings and models').click();
  await expect(button(p,'Start')).toBeEnabled();
  await expect(p.getByLabel('Title')).toHaveValue('Keep me');
  await expect(p.getByRole('radio',{name:'Default'})).toBeChecked();
  await p.getByRole('radio',{name:/Dagger Cloud/}).check();
  await expect(p.locator('dialog')).toContainText('same model keys and Git access');
  assert.deepEqual(writes,[]);
  await button(p,'Start').click();
  await expect(p.locator('dialog')).toContainText('Fixture only');
  assert.equal(writes[0].engine,'cloud');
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

test('a frozen notification cannot follow a reused workstream path on refresh', async ({browser, fab}) => {
  const p = await enter(browser, fab);
  const path = 'probe/reused';
  const create = async title => {
    const res = await p.request.post('/v1/workstreams',{data:{path,title,repo:'test/probe'}});
    assert.equal(res.status(),201);
  };
  await create('Original work');
  // The replacement can settle out of Build before the next snapshot.
  const latest = p.locator(`.floor-updates a[href="/ws/${path}"]`);
  await expect(latest).toContainText('Original work');
  await button(p,'Notify…').click();
  const choice = p.locator(`[data-choice="${path}"] input`);
  await choice.check();
  await p.locator('dialog textarea').fill('Just for the original');
  await expect(button(p,'Notify')).toBeEnabled();
  const endpoint = '/v1/workstreams/' + encodeURIComponent(path);
  const {preview} = await (await p.request.delete(endpoint + '?preview=1',{data:{}})).json();
  const deleted = await p.request.delete(endpoint,{data:{token:preview.token}});
  assert(deleted.ok(),await deleted.text());
  await create('Other work');
  await expect(latest).toContainText('Other work');
  await expect(button(p,'Notify')).toBeDisabled();
  await expect(p.locator('[role=alert]:visible')).toContainText('deleted or replaced');
  await expect(choice).toBeChecked();
  await choice.uncheck();
  await button(p,'Select all').click();
  await expect(choice).toBeDisabled();
  await expect(choice).not.toBeChecked();
  await expect(button(p,'Notify')).toBeEnabled();
});

test('Notify rechecks frozen identities even before a refresh; finished work still goes to the server', async ({browser, fab}) => {
  const p = await enter(browser, fab);
  const writes = [];
  await p.route('**/v1/notifications', r => {
    const body = r.request().postDataJSON();
    writes.push(body);
    return r.fulfill({status:409,json:{error:'Already finished'}});
  });
  await button(p,'Notify…').click();
  await p.locator('dialog textarea').fill('Keep me');
  const choices = p.locator('[data-choice]');
  const [old, done] = await choices.evaluateAll(nodes => nodes.slice(0,2).map(n => n.dataset.choice));
  const first = choices.nth(0).locator('input');
  await first.check();
  await choices.nth(1).locator('input').check();
  const {workstreams} = await (await p.request.get('/v1/workstreams')).json();
  workstreams.find(w => w.id === old).createdAt = '2022-01-01T00:00:00Z';
  workstreams.find(w => w.id === done).phase = 'abandoned';
  // Change the GET answer at submit, never on an earlier SSE refresh.
  await p.evaluate(workstreams => {
    document.addEventListener('submit', () => {
      const fetch = window.fetch;
      window.fetch = (url, opts) => url === '/v1/workstreams'
        ? Promise.resolve(Response.json({workstreams})) : fetch(url, opts);
    }, {capture:true,once:true});
  }, workstreams);
  await button(p,'Notify').click();
  await expect(p.locator('dialog [role=alert]:visible')).toContainText('deleted or replaced');
  await expect(button(p,'Notify')).toBeDisabled();
  assert.deepEqual(writes,[]);
  await first.uncheck();
  await button(p,'Notify').click();
  await expect(p.locator('dialog')).toContainText('Already finished');
  assert.deepEqual(writes,[{workstreams:[done],text:'Keep me',replaces:0}]);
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
  await expect(p.locator('.inbox-pane')).toBeFocused();
  const field = p.getByLabel('secret');
  await expect(button(p,'Send')).toBeDisabled();
  await field.fill('unsent-fixture');
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pagehide', {persisted:true})));
  await expect(field).toHaveValue('');
  await p.evaluate(() => dispatchEvent(new PageTransitionEvent('pageshow', {persisted:true})));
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
