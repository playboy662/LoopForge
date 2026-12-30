import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp } from '../lib/load-app.mjs';

test('workflow input groups edit explicit sources, aliases and matching selections', async t => {
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.data.workflows.push({id:'raw-source',name:'Source',projectId:'project-1',status:'published',nodes:[{id:'writer',name:'Writer',type:'script',artifactOutputs:[{name:'doc',path:'some.txt',mediaType:'text/plain'}]},{id:'review',name:'Review',type:'approval',reviewDocuments:[{nodeId:'writer',name:'doc'}]}]});state.workflow={id:'custom-consumer',name:'Consumer',projectId:'project-1',status:'draft',autoSelectSandbox:true,nodes:[],edges:[]};renderWorkflowMeta()`);
  app.document.querySelector('#workflowInputAdd').click();
  let el=app.document.querySelector('[data-input-workflow]');el.value='raw-source';el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  el=app.document.querySelector('[data-input-file]');el.checked=true;el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  el=app.document.querySelector('[data-input-alias]');el.value='customer-note';el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  el=app.document.querySelector('[data-input-approval]');el.value='review';el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  assert.equal(app.evaluate('state.workflow.inputs[0].artifacts[0].as'),'customer-note');
  assert.equal(app.evaluate('state.workflow.inputs[0].approvalNodeId'),'review');
  app.router.put('/api/workflows',({body})=>body);
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.filter(x=>x.method==='PUT'&&x.path==='/api/workflows').at(-1);
  assert.equal(saved.body.inputs[0].artifacts[0].as,'customer-note');
  app.document.querySelector('#workflowInputAdd').click();
  el=app.document.querySelector('[data-input-match]');el.checked=true;el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  assert.equal(app.evaluate('state.workflow.inputs[1].matchInputs[0]'),'input1');
  el=app.document.querySelector('[data-input-name]');el.value='approved-document';el.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  assert.equal(app.evaluate('state.workflow.inputs[1].matchInputs[0]'),'approved-document');
  app.document.querySelector('[data-input-remove]').click();
  assert.equal(app.evaluate('state.workflow.inputs.length'),1);
  assert.equal(app.evaluate('state.workflow.inputs[0].matchInputs.length'),0);
});

test('requirement confirmation selects a source without bypassing preflight',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`state.data.workflows=[{id:'custom-input-consumer',name:'Custom consumer',projectId:'project-1',status:'published',inputs:[{name:'document',workflowId:'producer'}]}];state.data.issues=[{id:'custom-input-issue',projectId:'project-1',title:'Source selection',status:'todo',workflowId:'custom-input-consumer'}];globalThis.selectedInputRuns={}`);
  app.router.get('/api/runs',[
    {id:'source-a',workflowId:'producer',status:'succeeded',executionContext:{issueId:'custom-input-issue'}},
    {id:'source-b',workflowId:'producer',status:'succeeded',executionContext:{issueId:'custom-input-issue'}},
    {id:'child-source',workflowId:'producer',status:'succeeded',executionContext:{issueId:'custom-input-issue',parentRunId:'parent'}},
    {id:'foreign-source',workflowId:'producer',status:'succeeded',executionContext:{issueId:'other-issue'}}
  ]);
  app.router.post('/api/issues/custom-input-issue/dispatch-preflight',({body})=>({workflowId:'custom-input-consumer',steps:[],blocker:body.inputRunIds?.document?'':'Select a source'}));
  const pending=app.evaluate(`confirmIssueDispatch(state.data.issues[0],{workflowId:'custom-input-consumer',inputRunIds:selectedInputRuns})`);
  for(let i=0;i<8;i++)await new Promise(resolve=>setTimeout(resolve,0));
  const select=app.document.querySelector('[data-input-run]');
  assert.equal(select.options.length,3);
  assert.equal(app.document.querySelector('#confirmOkBtn').disabled,true);
  select.value='source-b';select.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  for(let i=0;i<8;i++)await new Promise(resolve=>setTimeout(resolve,0));
  assert.equal(app.document.querySelector('#confirmOkBtn').disabled,false);
  assert.equal(app.evaluate('selectedInputRuns.document'),'source-b');
  app.document.querySelector('#confirmOkBtn').click();
  assert.equal(await pending,true);
  assert.equal(app.document.querySelector('[data-workflow-input-selection]'),null);
  app.router.post('/api/issues/custom-input-issue/dispatch',{id:'task',issueId:'custom-input-issue',workflowId:'custom-input-consumer'});
  await app.evaluate(`dispatchIssueById('custom-input-issue',false,'custom-input-consumer',{inputRunIds:selectedInputRuns})`);
  const sent=app.router.calls.find(call=>call.path==='/api/issues/custom-input-issue/dispatch');
  assert.equal(sent.body.inputRunIds.document,'source-b');
});
