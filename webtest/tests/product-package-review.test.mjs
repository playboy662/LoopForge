import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {loadApp,settle} from '../lib/load-app.mjs';

const sha=s=>createHash('sha256').update(s).digest('hex');
const html='<html>\r\n<body><button onclick="this.textContent=42">Synthetic</button></body></html>';
function fixture(change=()=>{}){
  const ids=['start','product-stage','product-draft','ui','product-check','product-approval'];
  const run={id:'child',status:'waiting',workflowId:'custom',executionContext:{workspaceRunId:'owner'},
    workflowSnapshot:{nodes:ids.map(id=>({id,name:id,type:id==='product-approval'?'approval':'agent',
      artifactOutputs:id==='product-check'?[{name:'product-package'}]:[]})),
      edges:ids.slice(1).map((target,i)=>({source:ids[i],target}))},
    nodes:Object.fromEntries(ids.map(id=>[id,{attempt:3,status:id==='product-approval'?'waiting_approval':'succeeded'}])),artifacts:[]};
  const flow={flowId:'abc',workspaceRunId:'owner',issueKey:'TEST-1'};
  const draft={documents:{product:'Synthetic PRD <img src=x onerror=alert(1)>'},flowId:'abc',
    product:{acceptance:[{description:'示例',id:'demo'}]}};
  draft.productDigest=sha(JSON.stringify(draft));
  const proof={generation:4,prototypeSha256:sha(html)};
  const ui={flowId:'abc',productDigest:draft.productDigest,status:'ready',uiRequired:true,identity:{...flow,sourceRunId:'child'},
    prototype:{generation:4,sha256:sha(html)},verification:{browser:{...proof,receipts:[1280,1600].map((width,i)=>({
      sequence:15+i,viewport:{width},action:i?'prototype_click':'prototype_open',generation:4,sha256:sha(html),visibleText:i?'42':'Synthetic'}))}},acceptanceIds:['demo'],
    interactionEvidence:[{...proof,acceptanceId:'demo',action:'click',result:'42',verificationStatus:'verified',evidenceSequences:[15,16]}]};
  const pack={...structuredClone(draft),ui:structuredClone(ui),uiDocuments:{prototype:html}};
  change({run,flow,draft,ui,pack});
  const keys=new Set();
  JSON.stringify(pack,(k,v)=>{keys.add(k);return v});
  pack.productUIDigest=sha(JSON.stringify(pack,[...keys].sort()));
  const data={};
  for(const [nodeId,name,obj] of [['start','flow',flow],['product-draft','product-package',draft],['ui','ui-evidence',ui],['product-check','product-package',pack]]){
    const id=nodeId+'-new';
    data[id]=JSON.stringify(obj);
    const a={id,runId:run.id,nodeId,name,attempt:3,sha256:sha(data[id]),path:name+'.json'};
    run.artifacts.push({...a,id:id+'-old',attempt:2},{...a,id:id+'-stale',stale:true},a);
  }
  run.artifacts.push({id:'old-html',runId:run.id,nodeId:'ui',name:'prototype',path:'index.html',attempt:2});
  return {run,data};
}

async function setup(t){
  const app=await loadApp();t.after(app.close);
  Object.assign(app.window,{TextEncoder,TextDecoder});
  Object.defineProperty(app.window,'crypto',{value:{}});
  Object.defineProperty(app.window,'isSecureContext',{value:false});
  return app;
}
async function show(app,{run,data}){
  for(const [id,body] of Object.entries(data))app.router.get('/api/runs/child/artifacts/'+id,body);
  app.evaluate(`state.authRequired=false;state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];
    document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);
    bindWaitingActions(document.querySelector('#approvalList'))`);
  const card=app.document.querySelector('#approvalList');
  for(let i=0;i<80&&card.querySelector('[data-product-documents]')?.textContent.includes('正在');i++)await settle(1);
  return card;
}
test('package only, immutable handoff, no automatic approval or stale action',async t=>{
  const app=await setup(t);
  const card=await show(app,fixture());
  const files=card.querySelectorAll('[data-product-documents] button');
  assert.deepEqual([...files].map(b=>b.textContent),['需求说明','体验原型']);
  assert.doesNotMatch(card.textContent,/json|old-html|loop-retro/);
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
  files[0].click();
  assert.match(app.document.querySelector('#artifactPreview').textContent,/Synthetic PRD/);
  assert.equal(app.document.querySelector('#artifactPreview img'),null);
  files[1].click();
  const frame=app.document.querySelector('#artifactPreview iframe');
  assert.equal(frame.getAttribute('sandbox'),'allow-scripts');
  assert.equal(frame.getAttribute('src'),'/chatbot/preview.html');
  const approve=card.querySelector('[data-approve]');
  assert.equal(approve.disabled,false);
  app.evaluate('state.activeRun.nodes.ui.attempt++');
  approve.click();files[1].click();
  assert.equal(approve.disabled,true);
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('missing, ambiguous, out-of-scope or altered originals fail closed',async t=>{
  const app=await setup(t);
  for(const change of [
    ({run})=>run.artifacts.splice(-2,1),({run})=>run.artifacts.push({...run.artifacts.at(-2),id:'duplicate'}),
    ({run})=>run.artifacts.at(-2).runId='elsewhere',({run})=>run.nodes.ui.status='failed',
    ({data})=>data['product-check-new']='invalid JSON',
  ]){
    const x=fixture(); change(x);
    const card=await show(app,x);
    assert.equal(card.querySelector('[data-approve]').disabled,true);
    assert.equal(card.querySelectorAll('[data-product-documents] button').length,0);
  }
  for(const x of [fixture(({pack})=>delete pack.uiDocuments.prototype),
    fixture(({pack})=>delete pack.documents.product),
    fixture(({pack})=>pack.documents.product='unrelated requirement'),
    fixture(({pack})=>pack.productDigest='wrong'),
    fixture(({pack})=>pack.ui.identity.issueKey='other'),
    fixture(({pack})=>pack.ui.identity.workspaceRunId='other'),
    fixture(({ui,pack})=>ui.verification.browser.generation=pack.ui.verification.browser.generation=1),
    fixture(({pack})=>pack.uiDocuments.prototype='not HTML'),fixture(({draft})=>draft.documents.product='changed'),
    fixture(({flow})=>flow.issueKey='other'),
    fixture(({ui,pack})=>delete ui.verification.browser.receipts&&delete pack.ui.verification.browser.receipts),
    fixture(({ui,pack})=>ui.verification.browser.receipts[1].sequence=pack.ui.verification.browser.receipts[1].sequence=15),
    fixture(({ui,pack})=>ui.verification.browser.receipts[0].sha256=pack.ui.verification.browser.receipts[0].sha256='different'),
    fixture(({ui,pack})=>ui.interactionEvidence[0].evidenceSequences=pack.ui.interactionEvidence[0].evidenceSequences=[999]),
    fixture(({ui,pack})=>ui.verification.browser.receipts[1].viewport.width=pack.ui.verification.browser.receipts[1].viewport.width=1280),
    fixture(({ui,pack})=>ui.interactionEvidence[0].acceptanceId=pack.ui.interactionEvidence[0].acceptanceId='unknown'),
    fixture(({ui,pack})=>ui.interactionEvidence[0].evidenceSequences=pack.ui.interactionEvidence[0].evidenceSequences=[]),
    fixture(({ui,pack})=>ui.identity.sourceRunId=pack.ui.identity.sourceRunId='old'),fixture(({ui,pack})=>ui.interactionEvidence[0].generation=pack.ui.interactionEvidence[0].generation=2)]){
    const card=await show(app,x);
    assert.equal(card.querySelector('[data-approve]').disabled,true);
    assert.equal(card.querySelectorAll('[data-product-documents] button').length,0);
  }
});
test('UI question does not present JSON or prior attempts as approved originals',async t=>{
  const app=await setup(t),x=fixture();
  x.run.nodes.ui.status='waiting_approval';
  x.run.nodes['product-approval'].status='pending';
  x.run.artifacts.push({id:'current',runId:'child',nodeId:'product-stage',name:'product',path:'PRD.md',attempt:3});
  const card=await show(app,x);
  assert.deepEqual([...card.querySelectorAll('[data-review-artifact]')].map(b=>b.textContent),['PRD.md']);
});

test('only an explicit no-UI package can offer requirements alone',async t=>{
  const app=await setup(t);
  const card=await show(app,fixture(({ui,pack})=>{
    Object.assign(ui,{uiRequired:false,reason:'No page',interactionEvidence:[],acceptanceIds:[]});
    delete ui.prototype;delete ui.verification;
    pack.ui=ui;pack.uiDocuments={};
  }));
  assert.equal(card.querySelectorAll('[data-product-documents] button').length,1);
  assert.match(card.textContent,/本轮不涉及界面/);
  assert.equal(card.querySelector('[data-approve]').disabled,false);
});
test('a detached card cannot receive documents or submit a prior approval',async t=>{
  const app=await setup(t);
  const card=await show(app,fixture());
  const button=card.querySelector('[data-approve]');
  app.evaluate("state.activeRun=null;state.data.runs=[];document.querySelector('#approvalList').replaceChildren()");
  button.click();
  await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('HTTP without subtle submits the current package and displayed attempt only',async t=>{
  const app=await setup(t),card=await show(app,fixture());
  app.evaluate('approvalListReady=true;renderApprovals=async()=>{}');
  card.querySelector('[data-approve]').click();
  await settle();
  const approvals=app.router.calls.filter(c=>c.path.endsWith('/approve'));
  assert.equal(approvals.length,1);
  assert.deepEqual(JSON.parse(JSON.stringify(approvals[0].body.expected)),{status:'waiting_approval',attempt:3,reworkCount:0});
});
test('server version and permission failures remain visible without approving locally',async t=>{
  for(const status of [409,403]){
    const app=await setup(t),card=await show(app,fixture());
    app.router.post('/api/runs/child/approve',{error:'Original version or permission rejected'},status);
    app.evaluate('globalThis.approvalToasts=[];globalThis.approvalRefreshes=0;toast=(message,type)=>approvalToasts.push({message,type});renderApprovals=async()=>approvalRefreshes++');
    card.querySelector('[data-approve]').click();await settle();
    assert.equal(app.router.calls.filter(c=>c.path.endsWith('/approve')).length,1);
    assert.equal(app.evaluate('state.activeRun.nodes["product-approval"].status'),'waiting_approval');
    assert.equal(app.evaluate('approvalRefreshes'),0);
    assert.equal(app.evaluate('approvalToasts.at(-1).type'),'err');
  }
});
test('late response cannot enable a replaced product card',async t=>{
  const app=await setup(t),{run,data}=fixture();
  let resolve;
  const delayed=new Promise(r=>{resolve=r});
  for(const [id,body] of Object.entries(data))app.router.get('/api/runs/child/artifacts/'+id,()=>id==='product-check-new'?delayed:body);
  app.evaluate(`state.authRequired=false;state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];
    document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);
    bindWaitingActions(document.querySelector('#approvalList'))`);
  app.evaluate('state.activeRun=null;state.data.runs=[]');
  resolve(data['product-check-new']);
  await settle(12);
  assert.equal(app.document.querySelector('#approvalList [data-approve]').disabled,true);
  assert.equal(app.document.querySelector('#approvalList [data-product-documents] button'),null);
});
