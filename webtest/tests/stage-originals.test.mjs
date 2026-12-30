import test from 'node:test';
import assert from 'node:assert/strict';
import {createHash} from 'node:crypto';
import {loadApp,settle} from '../lib/load-app.mjs';

const sha=s=>createHash('sha256').update(s).digest('hex');
function fixture(technical=true,noDatabaseChange=false){
  const source=technical?'technical':'testplan',gate=technical?'technical-approval':'test-plan-approval';
  const run={id:'stage',status:'running',approvalOnly:true,
    workflowSnapshot:{nodes:[...(technical?[{id:'database',type:'agent'}]:[]),{id:source,type:'agent'},{id:gate,type:'approval',reviewSource:source}]},
    nodes:{[source]:{status:'succeeded',attempt:3},[gate]:{status:'waiting_approval',attempt:2}},artifacts:[]};
  if(technical)run.nodes.database={status:'succeeded',attempt:4};
  const specs=technical?[
    ['database','database-design','dba/表设计.md','text/markdown','# 表设计'],
    ...(!noDatabaseChange?[['database','database-ddl','dba/建表.sql','text/plain','CREATE TABLE sample (id INT);']]:[]),
    ['database','database-evidence','dba/evidence.json','application/json','{"changesRequired":true}'],
    [source,'technical-evidence','tech/evidence.json','application/json','{"design":"技术方案"}'],
  ]:[[source,'test-plan','testplan/测试用例.md','text/markdown','# 测试用例'],[source,'test-plan-evidence','testplan/evidence.json','application/json','{"cases":[]}']];
  const data={};
  for(const [nodeId,name,path,mediaType,body] of specs){
    data[name]=body;
    run.artifacts.push({id:name,runId:run.id,nodeId,name,path:'.loopforge-delivery/draft/'+path,mediaType,attempt:run.nodes[nodeId].attempt,size:Buffer.byteLength(body),sha256:sha(body)});
  }
  const files=run.artifacts.map(a=>({id:a.id,sha256:a.sha256}));
  run.nodes[source].reviewBatch={kind:technical?'technical-originals':'case-originals-v2',digest:sha(JSON.stringify(files)),files,noDatabaseChange};
  return {run,data,source,gate};
}
function configuredFixture(noDB=false){
  const sample=fixture(true,noDB),{run,data,source,gate}=sample;
  const body='# 技术方案\n\n实现 **库存校验**。\n\n<script>window.compromised=true</script>\n\n[危险链接](javascript:alert(1))\n\n![外部图片](https://invalid.example/image.png)';
  const a={id:'technical-design',runId:run.id,nodeId:source,name:'technical-design',path:'.loopforge-delivery/draft/tech/技术方案.md',mediaType:'text/markdown',attempt:3,size:Buffer.byteLength(body),sha256:sha(body)};
  data[a.id]=body;run.artifacts.push(a);
  run.nodes[source].reviewBatch.files.push({id:a.id,sha256:a.sha256});
  const step=run.workflowSnapshot.nodes.find(n=>n.id===source),db=run.workflowSnapshot.nodes.find(n=>n.id==='database'),review=run.workflowSnapshot.nodes.find(n=>n.id===gate);
  step.artifactOutputs=[{name:a.name,path:a.path,mediaType:a.mediaType,required:true}];
  db.artifactOutputs=[{name:'database-ddl',path:'.loopforge-delivery/draft/dba/建表.sql',mediaType:'text/plain'}];
  review.reviewDocuments=[{nodeId:source,name:a.name},{nodeId:'database',name:'database-ddl'}];
  run.workflowSnapshot.edges=[{source:'database',target:source},{source,target:gate}];
  return sample;
}
async function setup(t){
  const app=await loadApp();t.after(app.close);
  Object.assign(app.window,{TextEncoder,TextDecoder});
  Object.defineProperty(app.window,'crypto',{value:{}});
  Object.defineProperty(app.window,'isSecureContext',{value:false});
  return app;
}
async function show(app,{run,data}){
  for(const [id,body] of Object.entries(data))app.router.get('/api/runs/'+encodeURIComponent(run.id)+'/artifacts/'+id,body);
  app.evaluate(`state.authRequired=false;state.projectFilter="";state.currentUser=null;state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0];state.approvalItems=[state.activeRun];
    document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun);
    bindWaitingActions(document.querySelector('#approvalList'))`);
  const card=app.document.querySelector('#approvalList');
  for(let i=0;i<80&&card.querySelector('[data-product-documents]')?.textContent.includes('正在');i++)await settle(1);
  return card;
}
// The Go HTTP test supplies its real authorized pending response here. Keep
// this boundary test separate from the hand-built full-run fixtures below.
test('restricted HTTP response renders ordered originals and approves the same receipt', {skip:!process.env.LOOPFORGE_PENDING_STAGE_FIXTURE}, async t=>{
  const sample=JSON.parse(process.env.LOOPFORGE_PENDING_STAGE_FIXTURE);
  sample.run.approvalOnly=true;
  const app=await setup(t),card=await show(app,sample);
  assert.deepEqual([...card.querySelectorAll('[data-product-documents] button')].map(b=>b.textContent),['技术方案.md','建表.sql']);
  assert.equal(app.router.calls.filter(c=>c.path.includes('/artifacts/')).length,5);
  assert.equal(card.querySelector('[data-approve]').disabled,false);
  assert.equal(card.textContent.includes('无法核对'),false);
  card.querySelector('[data-approve]').click();await settle();
  const posts=app.router.calls.filter(c=>c.path.endsWith('/approve'));
  assert.equal(posts.length,1);
  assert.deepEqual(posts[0].body.review,{digest:sample.run.nodes.technical.reviewBatch.digest,files:sample.run.nodes.technical.reviewBatch.files});
  assert.deepEqual(posts[0].body.expected,{status:'waiting_approval',attempt:2,reworkCount:0});
  assert.ok(!app.router.calls.some(c=>c.path==='/api/runs/run-stage'));
  const missingApp=await setup(t);
  sample.missing.approvalOnly=true;
  const missingCard=await show(missingApp,{run:sample.missing,data:sample.data});
  assert.equal(missingCard.querySelector('[data-approve]').disabled,true);
  assert.ok(!missingApp.router.calls.some(c=>c.path.endsWith('/approve')));
  const revokedApp=await setup(t),revokedCard=await show(revokedApp,sample);
  assert.equal(revokedCard.querySelector('[data-approve]').disabled,false);
  revokedApp.evaluate('state.assignedApprovals=[state.activeRun];state.activeRun=null;state.data.runs=[]');
  assert.equal(revokedApp.evaluate('approvalCardAllowed("run-stage","technical-approval")'),true);
  revokedApp.evaluate('state.assignedApprovals='+JSON.stringify(sample.revoked));
  revokedCard.querySelector('[data-approve]').click();await settle();
  assert.ok(!revokedApp.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('HTTP without subtle displays stage originals and approves the entire manifest',async t=>{
  for(const [technical,noDB,labels] of [[true,false,['表设计','SQL 原件','技术方案']],[true,true,['表设计','技术方案']],[false,false,['测试用例']]]){
    const app=await setup(t),sample=fixture(technical,noDB),card=await show(app,sample);
    assert.deepEqual([...card.querySelectorAll('[data-product-documents] button')].map(b=>b.textContent),labels);
    assert.equal(app.evaluate('approvalSelectable(state.activeRun)'),false);
    assert.equal(app.router.calls.filter(c=>c.path.includes('/artifacts/')).length,Object.keys(sample.data).length);
    assert.equal(card.querySelector('[data-approve]').disabled,false);
    card.querySelector('[data-approve]').click();await settle();
    const posts=app.router.calls.filter(c=>c.path.endsWith('/approve'));
    assert.equal(posts.length,1);
    const {digest,files}=sample.run.nodes[sample.source].reviewBatch;
    assert.deepEqual(posts[0].body.review,{digest,files});
    assert.deepEqual(posts[0].body.expected,{status:'waiting_approval',attempt:2,reworkCount:0});
  }
});
test('unreadable stage original cannot enable approval on HTTP',async t=>{
  const app=await setup(t),sample=fixture();
  delete sample.data['database-ddl'];
  app.router.get('/api/runs/stage/artifacts/database-ddl',{error:'missing'},404);
  const card=await show(app,sample);
  assert.equal(card.querySelector('[data-approve]').disabled,true);
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('stage cards reject partial, duplicate, outdated, or changed originals',async t=>{
  const app=await setup(t);
  for(const change of [
    (r,b)=>b.files.pop(),(r,b)=>b.files.reverse(),(r,b)=>b.files[1]={...b.files[0]},
    (r,b)=>b.kind='technical',(r,b)=>b.accepted=true,r=>r.nodes.database.attempt++,
    r=>r.artifacts[0].runId='parent',r=>r.artifacts[0].stale=true,
    r=>r.artifacts.push({...r.artifacts[0],id:'duplicate'}),
    (r,b,d)=>d['database-evidence']+=' ',(r,b)=>b.noDatabaseChange=true
  ]){
    const sample=fixture();change(sample.run,sample.run.nodes.technical.reviewBatch,sample.data);
    const card=await show(app,sample);
    assert.equal(card.querySelector('[data-approve]').disabled,true,String(change));
    assert.match(card.textContent,/无法核对/);
  }
});
test('preview changes and withdrawn stage access prevent approval requests',async t=>{
  const app=await setup(t);
  for(const change of ['nodes.database.attempt++','nodes.technical.reviewBatch.digest="other"','nodes["technical-approval"].attempt++','nodes.technical.reviewBatch.accepted=true']){
    const card=await show(app,fixture()),approve=card.querySelector('[data-approve]');
    assert.equal(approve.disabled,false);
    app.evaluate('state.activeRun.'+change);approve.click();await settle();
    assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
  }
  const card=await show(app,fixture());
  app.evaluate('state.assignedApprovals=[state.activeRun];state.activeRun=null;state.data.runs=[]');
  assert.equal(app.evaluate('approvalCardAllowed("stage","technical-approval")'),true);
  app.evaluate('state.assignedApprovals=[]');card.querySelector('[data-approve]').click();await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('configured review displays ordered Markdown and SQL while signing all evidence',async t=>{
  for(const noDB of [false,true]){
    const app=await setup(t),sample=configuredFixture(noDB),card=await show(app,sample);
    const buttons=[...card.querySelectorAll('[data-product-documents] button')];
    assert.deepEqual(buttons.map(b=>b.textContent),noDB?['技术方案.md']:['技术方案.md','建表.sql']);
    assert.equal(card.querySelector('[data-approve]').disabled,false);
    assert.equal(app.router.calls.filter(c=>c.path.includes('/artifacts/')).length,Object.keys(sample.data).length);
    buttons[0].click();
    const preview=app.document.querySelector('#artifactPreview');
    assert.equal(preview.querySelector('h1').textContent,'技术方案');
    assert.equal(preview.querySelector('strong').textContent,'库存校验');
    assert.equal(preview.querySelector('script,iframe,img,a,object,embed'),null);
    assert.equal(app.window.compromised,undefined);
    if(!noDB){
      buttons[1].click();
      assert.equal(preview.querySelector('[data-language="sql"]').textContent,sample.data['database-ddl']);
      assert.match(app.document.querySelector('#artifactModal').textContent,/SQL/);
    }
    card.querySelector('[data-approve]').click();await settle();
    const posts=app.router.calls.filter(c=>c.path.endsWith('/approve'));
    assert.equal(posts.length,1);
    const {digest,files}=sample.run.nodes.technical.reviewBatch;
    assert.deepEqual(posts[0].body.review,{digest,files});
  }
});
test('configured review rejects missing, tampered and undeclared originals and stale display selection',async t=>{
  const app=await setup(t);
  for(const change of [
    s=>s.run.artifacts.pop(),s=>s.data['technical-design']+=' changed',
    s=>s.run.artifacts.at(-1).attempt--,
    s=>s.run.workflowSnapshot.nodes.at(-1).reviewDocuments[0].name='undeclared',
    s=>s.run.workflowSnapshot.nodes[1].artifactOutputs[0].path='../secret.md',
    s=>s.run.workflowSnapshot.edges=[],
  ]){
    const sample=configuredFixture();change(sample);
    const card=await show(app,sample);
    assert.equal(card.querySelector('[data-approve]').disabled,true,String(change));
  }
  const card=await show(app,configuredFixture());
  assert.equal(card.querySelector('[data-approve]').disabled,false);
  app.evaluate('state.activeRun.workflowSnapshot.nodes.at(-1).reviewDocuments.reverse()');
  card.querySelector('[data-approve]').click();await settle();
  assert.ok(!app.router.calls.some(c=>c.path.endsWith('/approve')));
});
test('existing technical card can natively rework technical without rerunning DBA',async t=>{
  const app=await setup(t),sample=fixture();
  sample.run.workflowSnapshot.nodes.at(-1).rejectTo='database';
  const card=await show(app,sample),button=card.querySelector('[data-reject][data-target="technical"]');
  assert.equal(button.textContent,'退回技术方案');
  assert.ok(card.querySelector('[data-reject][data-target="database"]'));
  app.evaluate('afPrompt=async()=>"补交本轮技术方案Markdown"');
  await app.evaluate(`rejectRun('stage','technical-approval',document.querySelector('[data-reject][data-target="technical"]'),body=>{globalThis.technicalRejection=body})`);
  const body=app.evaluate('technicalRejection');
  assert.equal(body.nodeId,'technical-approval');
  assert.equal(body.targetId,'technical');
  assert.deepEqual(JSON.parse(JSON.stringify(body.expected)),{status:'waiting_approval',attempt:2,reworkCount:0});
});
