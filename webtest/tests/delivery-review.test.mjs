import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

function sample(stage='product',step='review') {
  const id='generic-full-delivery-'+stage;
  const names=['design','prototype','review-pack',step];
  return {id:'sample',status:'waiting',workflowId:id,
    workflowSnapshot:{id,nodes:names.map(id=>({id,name:id,type:id==='review'?'approval':'agent',rejectTo:id==='review'?'design':''}))},
    nodes:Object.fromEntries(names.map(id=>[id,{attempt:2,status:id===step?'waiting_approval':'succeeded'}])),
    artifacts:[{id:'old',nodeId:'prototype',path:'delivery/prototype.html',attempt:1},
      {id:'html',nodeId:'prototype',path:'delivery/prototype.html',attempt:2,mediaType:'text/html'},
      {id:'prd',nodeId:'design',path:'delivery/prd.md',attempt:2}]};
}
function show(app,run){
  app.evaluate(`state.authRequired=false;state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];
    document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);
    bindWaitingActions(document.querySelector('#approvalList'))`);
  return app.document.querySelector('#approvalList');
}

test('product review previews without approving, rejects stale rounds, keeps prior versions and sends the reviewed attempt',async t=>{
  const app=await loadApp();t.after(app.close);
  const r=sample();
  r.nodes.design.gateResult={decision:'pass',summary:'仓库编号不能修改。\n删除前再次确认。'};
  app.router.route('GET','/api/runs/sample/artifacts/html','<html><button>新增</button></html>');
  app.router.route('GET','/api/runs/sample/artifacts/prd','# 需求说明');
  for(const parentRunId of ['', 'parent']){
    r.executionContext={parentRunId};
    const card=show(app,r);
    assert.match(card.textContent,parentRunId?/交回上级流程/:/不会自动开始开发/);
    assert.match(card.textContent,/仓库编号不能修改/);
    assert.ok(card.querySelector('[data-review-artifact=old]').closest('details'));
    assert.equal(card.querySelectorAll('[data-approve],[data-review-diff]').length,0);
    assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
    card.querySelector('[data-review-artifact=prd]').click();await settle();
    assert.equal(app.document.querySelector('[data-product-pass]'),null);
    card.querySelector('[data-review-artifact=html]').click();await settle();
    assert.ok(app.document.querySelector('[data-artifact-html]'));
    assert.ok(app.document.querySelector('[data-product-return]'));
    assert.ok(!app.router.calls.some(c=>c.method==='POST'&&c.path?.endsWith('/approve')));
    app.evaluate('state.activeRun.nodes.review.attempt++');
    app.document.querySelector('[data-product-pass]').click();await settle();
    assert.ok(!app.router.calls.some(c=>c.path.includes('/approve')));
    app.document.querySelector('#artifactModal').close();
  }
  show(app,r).querySelector('[data-review-artifact=html]').click();await settle();
  app.document.querySelector('[data-product-pass]').click();await settle();
  const posted=app.router.calls.filter(c=>c.path.endsWith('/approve'));
  assert.equal(posted.length,1);
  assert.equal(posted[0].body.expected.attempt,2);
});
test('missing, historical and blocked product nodes never imply approval',async t=>{
  const app=await loadApp();t.after(app.close);
  const r=sample();r.artifacts[1].stale=true;
  const card=show(app,r);
  assert.match(card.textContent,/没有可核对的本轮原型/);
  assert.equal(card.querySelector('[data-product-review]'),null);
  assert.ok(card.querySelector('[data-reject]'));
  r.nodes.review.status='pending';
  r.nodes.design={attempt:2,status:'waiting_approval',gateResult:{decision:'human',actionRequired:'删除仓库后能否复用编号 CK-001？'}};
  assert.match(show(app,r).textContent,/CK-001/);
  r.nodes.design.recoveryState='missing_result';
  assert.equal(show(app,r).querySelector('[data-product-review]'),null);
});
test('technical review preserves both decision records, keeps untrusted text inert and omits unverified code links',async t=>{
  const app=await loadApp();t.after(app.close);
  const run=sample('architecture','architecture');
  run.repository={name:'demo'};
  run.nodes.architecture.gateResult={decision:'human',summary:'<img src=x>仓库编号不能重复。',actionRequired:'核对 API 和 PostgreSQL。'};
  run.artifacts=['design','prototype'].map(nodeId=>({id:nodeId,nodeId,path:'decision.md',attempt:2}));
  run.artifacts.push({id:'plan',nodeId:'architecture',path:'delivery/architecture.md',attempt:2});
  const card=show(app,run);
  assert.equal(card.querySelector('img,[data-review-diff]'),null);
  assert.match(card.textContent,/design · 第 2 次 · decision.md/);
  assert.match(card.textContent,/prototype · 第 2 次 · decision.md/);
  assert.match(card.textContent,/核对 API/);
  assert.equal(card.querySelector('[data-review-artifact=plan]').textContent,'实现方案');
  for(const [stage,path,label] of [['development','implementation.md','开发完成情况'],['testing','defects.md','发现的问题'],['delivery','acceptance.md','验收报告']]){
    const r=sample(stage,'gate');
    r.artifacts=[{id:'result',nodeId:'gate',attempt:2,path}];
    assert.equal(show(app,r).querySelector('[data-review-artifact=result]').textContent,label);
  }
});

test('new batch sends one frozen choice, never approves on preview, hides stale actions',async t=>{
  const app=await loadApp();t.after(app.close);
  const r=sample();
  r.workflowSnapshot.tags=['delivery-review-v1'];
  r.workflowSnapshot.nodes.at(-1).reviewSource='review-pack';
  r.artifacts=['prototypes/仓库/index.html','prototypes/站点/index.html','requirements/仓库.md'].map((path,i)=>({id:'f'+i,nodeId:'review-pack',attempt:2,sha256:'s'+i,path:'delivery/confirmed/'+path,mediaType:i<2?'text/html':'text/markdown'}));
  r.nodes['review-pack'].reviewBatch={kind:'product',digest:'batch2',files:r.artifacts.map(({id,sha256})=>({id,sha256}))};
  r.nodes.design.gateResult={summary:'[仓库](delivery/confirmed/requirements/仓库.md) [伪造](https://example.invalid/) <button data-approve>批准</button>'};
  const card=show(app,r);
  assert.equal(card.querySelectorAll('[data-approve]').length,1);
  assert.equal(card.querySelectorAll('[data-review-artifact]').length,3);
  assert.equal(card.querySelectorAll('a[href*="example.invalid"]').length,0);
  app.router.get('/api/runs/sample/artifacts/f0','<html>仓库</html>');
  card.querySelector('[data-review-artifact=f0]').click();await settle();
  assert.equal(app.router.calls.some(c=>c.method==='POST'&&c.path.endsWith('/approve')),false);
  assert.equal(card.querySelector('[data-keep]'),null);
  app.evaluate('state.approvalItems=[state.activeRun];state.projectFilter="";state.currentUser=null');
  const choice=()=>app.evaluate("JSON.stringify(reviewSelection(document.querySelector('#approvalList [data-approve]')))");
  assert.deepEqual(JSON.parse(choice()).review,{digest:'batch2',files:r.nodes['review-pack'].reviewBatch.files});
  app.evaluate('state.activeRun.nodes.review.attempt++');
  assert.throws(choice,/审核清单/);
  r.artifacts[0].attempt=1;
  assert.equal(show(app,r).querySelectorAll('[data-approve]').length,0);
});
test('list reveals linked issue only in same project and keeps steps separate from test outcomes',async t=>{
  const app=await loadApp();t.after(app.close);
  const r=sample('testing','test');
  r.executionContext={projectId:'p',issueId:'wh'};
  r.nodes.test.status='failed';r.status='failed';
  app.evaluate(`state.data.projects=[{id:'p',name:'物流',key:'LAB'}];state.data.issues=[{id:'wh',title:'仓库管理',number:1,projectId:'p',source:'tapd',description:'原始对话',clarification:{status:'ready',summary:'仓库编号不能重复。'}}];state.data.runs=[${JSON.stringify(r)}]`);
  const render=()=>app.evaluate('runRowHTML(state.data.runs[0],[])');
  assert.match(render(),/仓库管理/);assert.match(render(),/TAPD/);assert.doesNotMatch(render(),/原始对话|测试通过|正在执行/);
  app.evaluate("state.data.issues[0].projectId='other'");
  assert.doesNotMatch(render(),/仓库管理|TAPD|编号不能重复|data-run-issue/);
  app.evaluate('state.data.issues=[]');
  assert.doesNotMatch(render(),/data-run-issue/);
});

test('04 requests retesting and keeps agent summary in records, 05 calls for acceptance',async t=>{
  const app=await loadApp();t.after(app.close);
  for(const parentRunId of ['','parent']){
    const run=sample('testing','test');run.executionContext={parentRunId};
    run.nodes.test.gateResult={decision:'human',actionRequired:'请补测删除取消。',summary:'已归档'};
    const card=show(app,run);
    assert.match(card.textContent,/测试未完成/);assert.match(card.textContent,/请补测删除取消/);
    assert.match(card.textContent,parentRunId?/完整交付流程继续/:/不会自动进入 05/);
    assert.doesNotMatch(card.textContent,/通过后继续后续步骤/);
    assert.equal(app.evaluate("gateResultCardHTML(state.activeRun.nodes.test,'agent',state.activeRun.workflowSnapshot,{id:'test'})"),'');
    const final=sample('delivery','accept');final.workflowSnapshot.nodes.at(-1).type='approval';
    const accept=show(app,final);assert.match(accept.textContent,/05 最终验收/);
    assert.doesNotMatch(accept.textContent,/请查看原件/);
  }
});

test('assigned running gate exposes only the current receipt and requires matching files',async t=>{
  const app=await loadApp();t.after(app.close);
  const r=sample();
  r.status='running';
  r.approvalOnly=true;
  r.workflowSnapshot.nodes.at(-1).reviewSource='review-pack';
  r.artifacts=[{id:'file',runId:r.id,nodeId:'review-pack',attempt:2,sha256:'hash',path:'delivery/confirmed/cases/test.md'}];
  r.nodes['review-pack'].reviewBatch={kind:'cases',digest:'digest',files:[{id:'file',sha256:'hash'}]};
  const card=show(app,r);
  app.evaluate('state.projectFilter="";state.currentUser=null;state.assignedApprovals=[state.activeRun];state.data.runs=[]');
  assert.equal(app.evaluate('approvalItems().length'),1);
  assert.ok(card.querySelector('[data-review-artifact=file]'));
  assert.ok(card.querySelector('[data-approve]'));
  r.artifacts=[];
  assert.equal(show(app,r).querySelector('[data-approve]'),null);
});
