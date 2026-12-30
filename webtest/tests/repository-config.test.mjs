import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp } from '../lib/load-app.mjs';

test('repository policy and alternate node payload are edited as workflow configuration', async t => {
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.workflow={id:'custom-kit',name:'Custom kit',projectId:'project-1',status:'draft',repositoryPolicy:'optional',autoSelectSandbox:true,nodes:[{id:'make-paper',name:'Make paper',type:'script',scriptLanguage:'shell',script:'echo base',position:{x:20,y:20}}],edges:[]};state.selectedNode='make-paper';renderWorkflowMeta();renderProperties();`);
  const policy=app.document.querySelector('#workflowRepositoryPolicy');
  assert.equal(policy.value,'optional');
  const enabled=app.document.querySelector('#workspaceExecutionEnabled');
  assert.ok(enabled);enabled.checked=true;enabled.dispatchEvent(new app.window.Event('change'));
  assert.equal(app.evaluate('state.workflow.nodes[0].workspaceExecution.script'),'echo base');
  app.evaluate(`openCodeEditorModal=options=>options.onSave('print(42)','python')`);
  app.document.querySelector('#editWorkspaceScript').click();
  assert.equal(app.evaluate('state.workflow.nodes[0].workspaceExecution.script'),'print(42)');
  assert.equal(app.evaluate('state.workflow.nodes[0].script'),'echo base');
  app.document.querySelector('#addWorkspaceArtifact').click();
  const name=app.document.querySelector('#workspaceArtifactRows [data-ak="name"]');name.value='printout';name.dispatchEvent(new app.window.Event('input'));
  assert.equal(app.evaluate('state.workflow.nodes[0].workspaceExecution.artifactOutputs[0].name'),'printout');
  app.evaluate(`state.workflow.nodes[0].name='Renamed';renderProperties()`);
  assert.equal(app.evaluate('state.workflow.nodes[0].workspaceExecution.script'),'print(42)');
});
