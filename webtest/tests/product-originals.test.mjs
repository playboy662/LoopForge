import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {loadApp,settle} from '../lib/load-app.mjs';

const sha=s=>createHash('sha256').update(s).digest('hex');
const html='<html>\r\n<body><button onclick="this.textContent=42">Synthetic</button></body></html>';
function fixture(noUI=false){
  const ids=['product-stage','ui','product-check','product-approval'];
  const run={id:'child',status:'waiting',workflowId:'custom',
    workflowSnapshot:{nodes:ids.map(id=>id==='product-approval'?{id,type:'approval',reviewSource:'product-check'}:{id,type:'agent'}),
      edges:ids.slice(1).map((target,i)=>({source:ids[i],target}))},
    nodes:{'product-draft':{status:'failed',attempt:2}},artifacts:[]};
  ids.forEach((id,i)=>run.nodes[id]={attempt:i+1,status:i===3?'waiting_approval':'succeeded'});
  const data={prd:'Synthetic PRD <img src=x onerror=alert(1)>'};
  if(!noUI)data.html=html;
  const files=[];
  for(const [id,text] of Object.entries(data)){
    const [nodeId,name,path,mediaType]=id==='prd'?['product-stage','product','product/PRD.md','text/markdown']:['ui','prototype','prototype/index.html','text/html'];
    const a={id,runId:run.id,nodeId,name,path:'.loopforge-delivery/draft/'+path,mediaType,attempt:run.nodes[nodeId].attempt,size:Buffer.byteLength(text),sha256:sha(text)};
    run.artifacts.push(a,{...a,id:id+'-deleted',nodeId:'product-draft'},{...a,id:id+'-old',attempt:0});
    files.push({id,sha256:a.sha256});
  }
  run.nodes['product-check'].reviewBatch={kind:'product-originals',digest:sha(JSON.stringify(files)),files,...(noUI?{noUI:true}:{})};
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
  app.evaluate(`state.authRequired=false;state.projectFilter="";state.currentUser=null;state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];state.approvalItems=[state.activeRun];
    document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);
    bindWaitingActions(document.querySelector('#approvalList'))`);
  const card=app.document.querySelector('#approvalList');
  for(let i=0;i<80&&card.querySelector('[data-product-documents]')?.textContent.includes('正在');i++)await settle(1);
  return card;
}
test('HTTP without subtle shows safe current originals and approves the exact receipt',async t=>{
  const app=await setup(t),sample=fixture(),card=await show(app,sample);
  const docs=card.querySelectorAll('[data-product-documents] button');
  assert.deepEqual([...docs].map(b=>b.textContent),['需求说明','体验原型']);
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
  assert.deepEqual(app.router.calls.filter(c=>c.path.includes('/artifacts/')).map(c=>c.path.split('/').pop()),['prd','html']);
  docs[0].click();
  assert.equal(app.document.querySelector('#artifactPreview pre').textContent,sample.data.prd);
  assert.equal(app.document.querySelector('#artifactPreview img'),null);
  docs[1].click();
  const frame=app.document.querySelector('#artifactPreview iframe');
  assert.equal(frame.getAttribute('sandbox'),'allow-scripts');
  assert.equal(frame.getAttribute('src'),'/chatbot/preview.html');
  card.querySelector('[data-approve]').click();await settle();
  const posts=app.router.calls.filter(c=>c.path.endsWith('/approve'));
  assert.equal(posts.length,1);
  const {digest,files}=sample.run.nodes['product-check'].reviewBatch;
  assert.deepEqual(posts[0].body.review,{digest,files});
  assert.deepEqual(posts[0].body.expected,{status:'waiting_approval',attempt:4,reworkCount:0});
});
test('no prototype only with explicit noUI',async t=>{
  const app=await setup(t),card=await show(app,fixture(true));
  assert.match(card.textContent,/本轮不涉及界面/);
  assert.equal(card.querySelector('[data-approve]').disabled,false);
});
test('missing, ambiguous, historical, tampered and wrong-version originals block approval',async t=>{
  const app=await setup(t);
  for(const change of [
    (r,b)=>b.files.pop(),(r,b)=>{b.files.pop();b.noUI=true},(r,b)=>b.files.reverse(),(r,b)=>b.kind='product',(r,b)=>b.accepted=true,
    (r,b)=>b.files[1].id='html-deleted',r=>r.nodes.ui.attempt++,r=>r.workflowSnapshot.nodes.splice(1,1),
    r=>r.artifacts[0].runId='parent',r=>r.artifacts[0].path='PRD.md',r=>r.artifacts[0].stale=true,
    r=>r.artifacts.push({...r.artifacts[0],id:'duplicate'}),r=>delete r.nodes['product-check'].reviewBatch,
    (r,b,d)=>d.html+='changed'
  ]){
    const {run,data}=fixture();
    change(run,run.nodes['product-check'].reviewBatch,data);
    const card=await show(app,{run,data});
    assert.equal(card.querySelector('[data-approve]').disabled,true,String(change));
    assert.match(card.textContent,/无法核对/,String(change));
  }
});
test('unreadable originals remain blocked without subtle',async t=>{
  const app=await setup(t),sample=fixture();
  delete sample.data.html;
  app.router.get('/api/runs/child/artifacts/html',{error:'missing'},404);
  const card=await show(app,sample);
  assert.equal(card.querySelector('[data-approve]').disabled,true);
  assert.match(card.textContent,/无法核对/);
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('changes after preview invalidate the approval',async t=>{
  const app=await setup(t);
  for(const change of ['nodes.ui.attempt++','nodes["product-check"].reviewBatch.digest="other"','nodes["product-approval"].attempt++','nodes["product-check"].reviewBatch.accepted=true']){
    const card=await show(app,fixture());
    const approve=card.querySelector('[data-approve]');
    assert.equal(approve.disabled,false);
    app.evaluate('state.activeRun.'+change);
    approve.click();await settle();
    assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
  }
});
test('assigned running gate works with only current metadata and blocks withdrawn access',async t=>{
  const app=await setup(t),sample=fixture(),{run}=sample;
  run.status='running';
  run.approvalOnly=true;
  delete run.workflowSnapshot.edges;
  delete run.nodes['product-draft'];
  run.artifacts=run.artifacts.filter(a=>a.id in sample.data);
  const card=await show(app,sample);
  app.evaluate('state.assignedApprovals=[state.activeRun];state.activeRun=null;state.data.runs=[]');
  assert.equal(app.evaluate('approvalCardAllowed("child","product-approval")'),true);
  const approve=card.querySelector('[data-approve]');
  assert.equal(approve.disabled,false);
  app.evaluate('state.assignedApprovals=[]');
  approve.click();await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
