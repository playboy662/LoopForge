import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp} from '../lib/load-app.mjs';

test('arbitrary node result timing and selected originals survive editor save',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.workflow={id:'four-stage-custom',name:'排班',projectId:'project-1',status:'draft',autoSelectSandbox:true,nodes:[{id:'prepare-rota',name:'准备班表',type:'script',scriptLanguage:'shell',script:'true',artifactOutputs:[{name:'rota',path:'output/rota.html',mediaType:'text/html',required:true},{name:'notes',path:'output/notes.md',mediaType:'text/markdown'}],position:{x:20,y:20}}],edges:[]};state.selectedNode='prepare-rota';renderWorkflowMeta();renderProperties()`);
  let select=app.document.querySelector('#conversationResultWhen');
  select.value='run_succeeded';select.dispatchEvent(new app.window.Event('change'));
  const notes=app.document.querySelector('[data-result-name="notes"]');notes.checked=false;notes.dispatchEvent(new app.window.Event('change'));
  app.router.put('/api/workflows',({body})=>body);
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.filter(c=>c.method==='PUT'&&c.path==='/api/workflows').at(-1).body;
  assert.deepEqual(saved.nodes[0].conversationResult,{when:'run_succeeded',artifacts:[{nodeId:'prepare-rota',name:'rota'}]});
  select=app.document.querySelector('#conversationResultWhen');select.value='';select.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.evaluate('state.workflow.nodes[0].conversationResult'),undefined);
});

test('approval result configuration reuses review documents without exposing private evidence',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.workflow={id:'custom-signoff',projectId:'project-1',status:'draft',autoSelectSandbox:true,nodes:[{id:'writer',type:'script',artifactOutputs:[{name:'map',path:'view.html',mediaType:'text/html'},{name:'private-check',path:'check.txt',mediaType:'text/plain'}]},{id:'signoff',name:'业务确认',type:'approval',reviewSource:'writer',reviewDocuments:[{nodeId:'writer',name:'map'}],reviewEvidence:[{nodeId:'writer',name:'private-check'}],position:{x:20,y:20}}],edges:[{source:'writer',target:'signoff'}]};state.selectedNode='signoff';renderProperties()`);
  const select=app.document.querySelector('#conversationResultWhen');select.value='approved';select.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.document.querySelectorAll('[data-result-name="map"]').length,1);
  assert.equal(app.document.querySelectorAll('[data-result-name="private-check"]').length,0);
  assert.equal(app.evaluate('state.workflow.nodes[1].conversationResult.when'),'approved');
});

test('role-only artifact declarations become explicit node configuration without changing the role',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.data.agents=[{id:'rota-author',projectId:'project-1',name:'排班专员',artifactOutputs:[{name:'rota',path:'team/rota.html',mediaType:'text/html',required:true}]}];state.workflow={id:'role-flow',projectId:'project-1',status:'draft',autoSelectSandbox:true,nodes:[{id:'prepare',type:'agent',agentId:'rota-author',position:{x:0,y:0}}],edges:[]};state.selectedNode='prepare';renderProperties()`);
  const select=app.document.querySelector('#conversationResultWhen');select.value='succeeded';select.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.document.querySelector('[data-result-name="rota"]').checked,true);
  assert.equal(app.evaluate('state.workflow.nodes[0].artifactOutputs[0].path'),'team/rota.html');
  app.evaluate(`state.workflow.nodes[0].artifactOutputs[0].path='other.html'`);
  assert.equal(app.evaluate('state.data.agents[0].artifactOutputs[0].path'),'team/rota.html');
});
