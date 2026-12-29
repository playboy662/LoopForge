import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

const machine = {
  id:'scan-mac', name:'Isolated Mac', ownerUserId:1, status:'online', runnerVersion:'0.13.14',
  runtimes:[{provider:'codex',status:'disabled',version:'1.0',binaryPath:'/shared/bin/codex',detectedAt:'2026-12-28T10:22:00Z'}]
};
async function page(t,runner=machine){
  const app=await loadApp();
  t.after(app.close);
  app.evaluate(`state.currentUser={id:1};state.data.users=[{id:1}];state.runners=[${JSON.stringify(runner)}];state.runnerBindCode={expiresAt:'2099-01-01'};renderRunnersView()`);
  return app;
}

test('owner rescans only the target and renders the fresh report',async t=>{
  const app=await page(t);
  const list=app.document.querySelector('#runnersList');
  assert.match(list.textContent,/已安装 · 已停用 · 认证未验证/);
  assert.match(list.textContent,/shared\/bin\/codex/);
  assert.ok(list.querySelector('time').textContent.includes('2026'));
  let finish,refresh;
  app.router.post('/api/runners/scan-mac/rescan',()=>new Promise(resolve=>{finish=resolve}));
  app.router.get('/api/runners',()=>new Promise(resolve=>{refresh=resolve}));
  const updated=[{...machine,runtimes:[{provider:'dsh',status:'online',binaryPath:'/trusted/dsh',version:'0.2.2-rc.1'}]}];
  app.router.get('/api/runners/default',{});
  list.querySelector('[data-runner-rescan]').click();
  const button=()=>list.querySelector('[data-runner-rescan]');
  assert.equal(button().textContent.trim(),'重新检测 CLI');
  assert.equal(button().getAttribute('aria-busy'),'true');
  assert.equal(button().getAttribute('aria-label'),'正在检测 CLI');
  assert.ok(button().querySelector('[data-icon-motion="busy"]'));
  assert.equal(list.querySelector('.runner-scan [role=status]'),null);
  app.evaluate("void rescanRunner('scan-mac')");
  assert.equal(app.router.calls.filter(c=>c.path.endsWith('/rescan')).length,1);
  assert.ok(list.querySelector('[data-runner-rescan]').disabled);
  finish({status:'scanned'});
  await settle();
  assert.ok(button().disabled);
  refresh(updated);
  await settle();
  assert.equal(button().getAttribute('aria-busy'),'false');
  assert.equal(button().disabled,false);
  assert.equal(button().querySelector('[data-icon-motion="busy"]'),null);
  assert.match(list.textContent,/trusted\/dsh/);
  assert.equal(list.querySelector('[data-runner-cli="scan-mac|codex"]'),null);
  assert.ok(list.querySelector('[data-runner-cli="scan-mac|dsh"]').checked);
});

test('install guidance names the host and never calls the platform installer',async t=>{
  const app=await page(t);
  const doc=app.document;
  doc.querySelector('.runner-install select').value='dsh';
  doc.querySelector('[data-runner-install]').click();
  assert.match(doc.querySelector('#confirmMessage').textContent,/Isolated Mac.*@deepseek-ai\/dsh@0.2.2-rc.1/s);
  doc.querySelector('#confirmCancelBtn').click();
  await settle();
  assert.equal(app.router.calls.filter(c=>c.path.includes('cli-install')||c.path.endsWith('/rescan')).length,0);
  app.router.post('/api/runners/scan-mac/rescan',{status:'failed'});
  doc.querySelector('[data-runner-install]').click();
  doc.querySelector('#confirmOkBtn').click();
  await settle();
  assert.match(doc.querySelector('#toastContainer').textContent,/未收到检测结果/);
  assert.equal(doc.querySelector('[data-runner-rescan]').disabled,false);
  assert.equal(app.router.calls.filter(c=>c.path.includes('cli-install')).length,0);
});

test('old, offline and shared cards do not offer a working rescan',async t=>{
  const app=await page(t,{...machine,runnerVersion:'0.13.13'});
  const list=app.document.querySelector('#runnersList');
  assert.match(list.textContent,/请升级/);
  assert.ok(list.querySelector('[data-runner-rescan]').disabled);
  app.evaluate("state.runners[0].status='offline';renderRunnersView()");
  assert.match(list.textContent,/机器离线/);
  assert.ok(list.querySelector('[data-runner-rescan]').disabled);
  const html=app.evaluate("runnerRuntimeHTML(state.runners[0],state.runners[0].runtimes[0],true)+runnerScanHTML(state.runners[0],true)");
  assert.doesNotMatch(html,/shared\/bin|data-runner-rescan|data-runner-install/);
});

test('auth is unverified until an explicit successful test of this scan',async t=>{
  const app=await page(t,{...machine,runtimes:[{...machine.runtimes[0],status:'online'}]});
  const list=app.document.querySelector('#runnersList');
  app.router.post('/api/runners/runtimes/test',{ok:true});
  app.evaluate("void testRunnerRuntime('scan-mac','codex')");
  await settle();
  assert.match(list.textContent,/本次认证测试通过/);
  app.evaluate("state.runners[0].runtimes[0].detectedAt='2026-12-28T10:30:00Z';renderRunnersView()");
  assert.match(list.textContent,/认证未验证/);
});

test('scan timeout releases only its own button and permits retry',async t=>{
  const app=await page(t);
  app.evaluate(`
    state.runners.push({...state.runners[0],id:'second'});
    renderRunnersView();
    const originalTimer=window.setTimeout;
    window.setTimeout=(fn,ms,...args)=>ms===90000?(window.fireScanTimeout=fn,0):originalTimer(fn,ms,...args);
  `);
  const buttons=()=>Array.from(app.document.querySelectorAll('[data-runner-rescan]'),b=>b.disabled);
  let finish;
  app.router.post('/api/runners/second/rescan',()=>new Promise(resolve=>{finish=resolve}));
  app.router.post('/api/runners/scan-mac/rescan',({options})=>new Promise((_,reject)=>{
    options.signal.addEventListener('abort',()=>reject(new Error('aborted')));
  }));
  const click=id=>app.document.querySelector('[data-runner-rescan="'+id+'"]').click();
  click('second');
  assert.deepEqual(buttons(),[false,true]);
  click('scan-mac');
  assert.deepEqual(buttons(),[true,true]);
  app.window.fireScanTimeout();
  await settle();
  assert.deepEqual(buttons(),[false,true]);
  assert.match(app.document.querySelector('#toastContainer').textContent,/检测超时/);
  assert.equal(app.document.querySelector("#toastContainer .toast-ok"),null);
  app.router.post('/api/runners/scan-mac/rescan',{status:'failed'});
  click('scan-mac');
  finish({status:'failed'});
  await settle();
  assert.deepEqual(buttons(),[false,false]);
  assert.equal(app.router.calls.filter(c=>c.path.endsWith('/scan-mac/rescan')).length,2);
});

test('only a confirmed manual scan with a fresh report toasts once, including disabled tools',async t=>{
  const app=await page(t);
  const success=()=>app.document.querySelectorAll('#toastContainer .toast-ok');
  const click=()=>app.document.querySelector('[data-runner-rescan]').click();
  app.router.get('/api/runners/default',{});
  app.router.get('/api/runners',[machine]);
  app.router.post('/api/runners/scan-mac/rescan',{status:'scanned'});
  click();
  await settle();
  assert.equal(success().length,0);
  const fresh={...machine,runtimes:[{provider:'mock'},{provider:'terminal'},{...machine.runtimes[0],detectedAt:'2026-12-28T10:23:00Z'}]};
  app.router.get('/api/runners',[fresh]);
  let finish;
  app.router.post('/api/runners/scan-mac/rescan',()=>new Promise(resolve=>{finish=resolve}));
  click();
  await app.evaluate('refreshRunners(true)');
  assert.equal(success().length,0);
  finish({status:'scanned'});
  await settle();
  assert.equal(success().length,1);
  assert.match(success()[0].textContent,/Isolated Mac 检测完成，发现 1 个 CLI/);
  await app.evaluate('refreshRunners(true)');
  assert.equal(success().length,1);
});
