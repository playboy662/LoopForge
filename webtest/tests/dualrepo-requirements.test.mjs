import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp} from '../lib/load-app.mjs';

test('declared requirements retain their text and unverified conditions stay neutral',async t=>{
  const app=await loadApp();t.after(app.close);
  const definition={id:'custom-inspection',requirements:[{key:'custom-device',label:'现场设备',hint:'按本项目设备清单核对。'}]};
  const rows=JSON.parse(app.evaluate(`JSON.stringify(genericRequirementRows(${JSON.stringify(definition)}))`));
  assert.equal(rows[0].label,'现场设备');
  assert.equal(rows[0].hint,'按本项目设备清单核对。');
  assert.equal(rows[0].ok,null);
  const chips=app.evaluate(`genericRequirementChips(${JSON.stringify(definition)})`);
  assert.match(chips,/tone-neutral/);
  assert.doesNotMatch(chips,/tone-warn/);
});

test('flow editor saves explicit review and requirement policy for arbitrary nodes', async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.workflow={id:'custom-inspection',projectId:'project-1',name:'Review',status:'draft',nodes:[{id:'customer-signoff',name:'客户确认',type:'approval',position:{x:20,y:30}}],edges:[]};state.selectedNode='customer-signoff';renderCanvas();renderProperties();renderWorkflowMeta()`);
  const requirement=app.document.querySelector('[data-p="requireApprovers"]');
  requirement.checked=true;requirement.dispatchEvent(new app.window.Event('input',{bubbles:true}));
  for(const id of ['workflowRequiresIssue','workflowPrivateDependencies']){
    const field=app.document.querySelector('#'+id);field.checked=true;field.dispatchEvent(new app.window.Event('change',{bubbles:true}));
  }
  const summary=app.document.querySelector('#workflowExecutionSummary');
  summary.value='只审设备清单';summary.dispatchEvent(new app.window.Event('input',{bubbles:true}));
  app.router.put('/api/workflows',call=>({status:200,body:{...call.body,revision:1}}));
  await app.evaluate('saveWorkflow()');
  const saved=app.router.calls.find(c=>c.method==='PUT'&&c.path==='/api/workflows').body;
  assert.equal(saved.nodes[0].requireApprovers,true);
  assert.equal(saved.requiresIssue,true);
  assert.equal(saved.requirePrivateProjectDependencies,true);
  assert.equal(saved.executionSummary,'只审设备清单');
});
