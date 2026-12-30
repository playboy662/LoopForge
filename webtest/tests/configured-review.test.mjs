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
  assert.equal(app.document.querySelector('[data-product-documents] button')?.textContent,'view.html');
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
  const button=app.document.querySelector('[data-approve]');assert.equal(button.disabled,false);
  const choice=JSON.parse(app.evaluate(`JSON.stringify(reviewSelection(document.querySelector('[data-approve]')))`));
  assert.deepEqual(choice.review,{digest:'batch-1',files:[{id:'map-id',sha256:sha}]});
  app.document.querySelector('[data-product-documents] button').click();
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
  assert.equal(app.document.querySelector('[data-product-documents] button'),null);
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
