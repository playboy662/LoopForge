import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp } from '../lib/load-app.mjs';

test('Git target and approved scope can be configured on an arbitrarily named script',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.workflow={id:'custom-kit',name:'Custom kit',projectId:'project-1',status:'draft',autoSelectSandbox:true,inputs:[{name:'review',workflowId:'source',approvalNodeId:'sign',artifacts:[{nodeId:'scope',name:'scope',as:'targets'}]}],nodes:[{id:'publish-at-will',name:'Publish',type:'script',scriptLanguage:'shell',script:'echo approved',position:{x:20,y:20}}],edges:[]};state.selectedNode='publish-at-will';renderWorkflowMeta();renderProperties()`);
  let target=app.document.querySelector('#gitWriteTarget');target.value='base';target.dispatchEvent(new app.window.Event('change'));
  const scope=app.document.querySelector('#gitWriteScope');scope.value='0';scope.dispatchEvent(new app.window.Event('change'));
  const policy=app.document.querySelector('#gitWriteCredentialPolicy');policy.value='http-token';policy.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.evaluate('state.workflow.nodes[0].gitWrite.target'),'base');
  assert.equal(app.evaluate('state.workflow.nodes[0].gitWrite.scope.nodeId'),'workflow-input-review');
  assert.equal(app.evaluate('state.workflow.nodes[0].gitWrite.scope.name'),'targets');
  app.router.put('/api/workflows',({body})=>body);
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.filter(call=>call.method==='PUT'&&call.path==='/api/workflows').at(-1);
  assert.equal(saved.body.nodes[0].gitWrite.target,'base');
  assert.equal(saved.body.nodes[0].gitWrite.credentialPolicy,'http-token');
  target=app.document.querySelector('#gitWriteTarget');target.value='';target.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.evaluate('state.workflow.nodes[0].gitWrite'),undefined);
});
