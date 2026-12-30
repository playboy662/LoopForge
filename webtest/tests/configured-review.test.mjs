import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {loadApp,settle} from '../lib/load-app.mjs';

const body='<html><body>Custom customer map</body></html>';
const sha=createHash('sha256').update(body).digest('hex');
function fixture(){
  return {id:'custom-audit-run',workflowId:'custom-audit',status:'waiting',executionContext:{projectId:'project-1'},
    workflowSnapshot:{id:'custom-audit',nodes:[
      {id:'draw-map',name:'绘图',type:'script',artifactOutputs:[{name:'map',path:'audit/view.html',mediaType:'text/html',required:true}]},
      {id:'script-check',type:'script',name:'核验'},
      {id:'customer-signoff',type:'approval',name:'客户确认',reviewSource:'script-check',rejectTo:'draw-map',reviewDocuments:[{nodeId:'draw-map',name:'map'}]}
    ],edges:[{source:'draw-map',target:'script-check'},{source:'script-check',target:'customer-signoff'}]},
    nodes:{'draw-map':{status:'succeeded',attempt:2},'script-check':{status:'succeeded',attempt:1,reviewBatch:{kind:'workflow-originals',digest:'batch-1',files:[{id:'map-id',sha256:sha}]}},'customer-signoff':{status:'waiting_approval',attempt:1}},
    artifacts:[{id:'map-id',runId:'custom-audit-run',nodeId:'draw-map',name:'map',path:'audit/view.html',mediaType:'text/html',size:Buffer.byteLength(body),sha256:sha,attempt:2}]};
}

test('HTTP without subtle shows configured originals and keeps its exact receipt',async t=>{
  const app=await loadApp();t.after(app.close);
  Object.assign(app.window,{TextEncoder,TextDecoder});Object.defineProperty(app.window,'crypto',{value:{}});
  Object.defineProperty(app.window,'isSecureContext',{value:false});
  app.router.get('/api/runs/custom-audit-run/artifacts/map-id',body);
  app.evaluate(`state.authRequired=false;state.data.runs=[${JSON.stringify(fixture())}];state.activeRun=state.data.runs[0];state.approvalItems=state.data.runs;approvalListReady=true;renderApprovals=async()=>{};document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);bindWaitingActions(document.querySelector('#approvalList'));`);
  for(let i=0;i<40&&app.document.querySelector('[data-approve]')?.disabled;i++)await settle(1);
  assert.equal(app.document.querySelector('[data-review-documents] button')?.textContent,'view.html');
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
  const button=app.document.querySelector('[data-approve]');assert.equal(button.disabled,false);
  const choice=JSON.parse(app.evaluate(`JSON.stringify(reviewSelection(document.querySelector('[data-approve]')))`));
  assert.deepEqual(choice.review,{digest:'batch-1',files:[{id:'map-id',sha256:sha}]});
  app.document.querySelector('[data-review-documents] button').click();
  assert.equal(app.document.querySelector('#artifactPreview iframe').getAttribute('sandbox'),'allow-scripts');
  button.click();await settle();
  assert.deepEqual(app.router.calls.find(c=>c.path.endsWith('/approve')).body.review,choice.review);
  app.evaluate(`state.activeRun.artifacts[0].sha256='changed'`);
  assert.throws(()=>app.evaluate(`reviewSelection(document.querySelector('[data-approve]'))`),/变化|changed/);
});

test('configured originals still require a successful read on HTTP',async t=>{
  const app=await loadApp();t.after(app.close);
  Object.assign(app.window,{TextEncoder,TextDecoder});Object.defineProperty(app.window,'crypto',{value:{}});
  app.router.get('/api/runs/custom-audit-run/artifacts/map-id',{error:'forbidden'},403);
  app.evaluate(`state.authRequired=false;state.data.runs=[${JSON.stringify(fixture())}];state.activeRun=state.data.runs[0];state.approvalItems=state.data.runs;document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);bindWaitingActions(document.querySelector('#approvalList'));`);
  await settle(15);
  assert.equal(app.document.querySelector('[data-approve]').disabled,true);
  assert.equal(app.document.querySelector('[data-review-documents] button'),null);
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});

test('review editor persists declared producer references without node-name assumptions',async t=>{
  const app=await loadApp();t.after(app.close);
  const workflow=fixture().workflowSnapshot;
  app.evaluate(`switchView('flow');state.workflow={...${JSON.stringify(workflow)},projectId:'project-1',name:'Custom',status:'draft'};state.workflow.nodes[2].reviewSource='';state.workflow.nodes[2].reviewDocuments=[];state.selectedNode='customer-signoff';renderProperties()`);
  const source=app.document.querySelector('[data-p="reviewSource"]');source.value='script-check';source.dispatchEvent(new app.window.Event('input'));
  const file=app.document.querySelector('[data-review-node="draw-map"]');assert.ok(file);file.checked=true;file.dispatchEvent(new app.window.Event('change'));
  const evidence=app.document.querySelector('[data-review-evidence-node="draw-map"]');assert.ok(evidence);evidence.checked=true;evidence.dispatchEvent(new app.window.Event('change'));
  assert.equal(file.checked,false);
  assert.deepEqual(JSON.parse(app.evaluate('JSON.stringify(state.workflow.nodes[2].reviewEvidence)')),[{nodeId:'draw-map',name:'map'}]);
  file.checked=true;file.dispatchEvent(new app.window.Event('change'));
  assert.equal(evidence.checked,false);
  assert.equal(app.evaluate('state.workflow.nodes[2].reviewEvidence.length'),0);
  app.router.put('/api/workflows',c=>({status:200,body:{...c.body,revision:1}}));
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.find(c=>c.path==='/api/workflows'&&c.method==='PUT').body.nodes[2];
  assert.equal(saved.reviewSource,'script-check');assert.deepEqual(saved.reviewDocuments,[{nodeId:'draw-map',name:'map'}]);
});

async function reviewApp(t,run,data){
  const app=await loadApp();t.after(app.close);
  Object.assign(app.window,{TextEncoder,TextDecoder});
  Object.defineProperty(app.window,'crypto',{value:{}});
  Object.defineProperty(app.window,'isSecureContext',{value:false});
  for(const [id,text] of Object.entries(data))app.router.get(`/api/runs/${encodeURIComponent(run.id)}/artifacts/${encodeURIComponent(id)}`,text);
  app.evaluate(`state.authRequired=false;state.projectFilter='';state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];state.approvalItems=state.data.runs;approvalListReady=true;renderApprovals=async()=>{};document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);bindWaitingActions(document.querySelector('#approvalList'));`);
  for(let i=0;i<60&&app.document.querySelector('[data-review-documents]')?.textContent.includes('正在');i++)await settle(1);
  return app;
}

test('restricted HTTP response renders configured originals and submits only its receipt',{skip:!process.env.LOOPFORGE_PENDING_REVIEW_FIXTURE},async t=>{
  const {run,data}=JSON.parse(process.env.LOOPFORGE_PENDING_REVIEW_FIXTURE);
  run.approvalOnly=true;
  const app=await reviewApp(t,run,data);
  const review=run.workflowSnapshot.nodes.find(n=>n.reviewSource);
  const batch=run.nodes[review.reviewSource].reviewBatch;
  assert.deepEqual([...app.document.querySelectorAll('[data-review-documents] button')].map(b=>b.textContent),['view.html']);
  assert.equal(app.document.querySelector('[data-approve]').disabled,false);
  app.document.querySelector('[data-approve]').click();await settle();
  const posts=app.router.calls.filter(c=>c.path.endsWith('/approve'));
  assert.equal(posts.length,1);
  assert.deepEqual(posts[0].body.review,{digest:batch.digest,files:batch.files});
  assert.equal(posts[0].body.expected.attempt,run.nodes[review.id].attempt);
  assert.ok(!app.router.calls.some(c=>c.path===`/api/runs/${run.id}`));
  assert.equal(app.router.calls.filter(c=>c.path.includes('/artifacts/')).length,1);
});

test('configured review refuses missing, duplicate, foreign and outdated originals',async t=>{
  const changes=[
    r=>delete r.nodes['script-check'],
    r=>r.nodes['script-check'].reviewBatch.kind='other',
    r=>r.nodes['script-check'].reviewBatch.accepted=true,
    r=>r.nodes['script-check'].reviewBatch.files=[],
    r=>r.nodes['draw-map'].attempt++,
    r=>r.artifacts[0].stale=true,
    r=>r.artifacts[0].runId='foreign-run',
    r=>r.artifacts[0].path='different/view.html',
    r=>r.artifacts[0].mediaType='text/plain',
    r=>r.artifacts.push({...r.artifacts[0],id:'duplicate'}),
    r=>r.workflowSnapshot.nodes[2].reviewDocuments.push({nodeId:'draw-map',name:'map'}),
    r=>r.workflowSnapshot.nodes[0].artifactOutputs[0].path='../outside.html',
  ];
  for(const change of changes){
    const run=fixture();change(run);
    const app=await reviewApp(t,run,{'map-id':body});
    assert.equal(app.document.querySelector('[data-approve]').disabled,true,String(change));
    assert.match(app.document.querySelector('[data-review-documents]').textContent,/无法核对/);
    assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
  }
});

test('configured review renders declared Markdown safely and invalidates changed or detached cards',async t=>{
  const run=fixture(),text='# 任意交接说明\n\n| 项目 | 结果 |\n| --- | --- |\n| 检查 | 通过 |\n\n<script>window.compromised=true</script>\n\n[链接](javascript:alert(1))\n\n![外图](https://invalid.example/image.png)';
  const output=run.workflowSnapshot.nodes[0].artifactOutputs[0];
  output.path='custom/notes.md';output.mediaType='text/markdown';
  Object.assign(run.artifacts[0],{path:output.path,mediaType:output.mediaType,size:Buffer.byteLength(text),sha256:createHash('sha256').update(text).digest('hex')});
  run.nodes['script-check'].reviewBatch.files[0].sha256=run.artifacts[0].sha256;
  const app=await reviewApp(t,run,{'map-id':text});
  app.document.querySelector('[data-review-documents] button').click();
  assert.equal(app.document.querySelector('#artifactPreview h1')?.textContent,'任意交接说明');
  assert.ok(app.document.querySelector('#artifactPreview table'));
  assert.equal(app.document.querySelector('#artifactPreview').querySelector('script,a,img,iframe'),null);
  assert.equal(app.window.compromised,undefined);
  const approve=app.document.querySelector('[data-approve]');
  app.evaluate('state.activeRun.nodes["customer-signoff"].attempt++');
  approve.click();await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
  app.evaluate('state.activeRun.nodes["customer-signoff"].attempt--');
  approve.closest('.ap-card').remove();approve.click();await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
