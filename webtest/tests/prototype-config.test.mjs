import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp } from '../lib/load-app.mjs';

test('renamed agent selects an effective HTML output and preserves it through edits', async t => {
  const app=await loadApp();t.after(app.close);
  app.evaluate(`switchView('flow');state.data.agents=[{id:'cartographer',projectId:'project-1',name:'Cartographer',artifactOutputs:[{name:'map',path:'reports/map.htm',mediaType:'text/html'},{name:'notes',path:'reports/notes.md',mediaType:'text/markdown'}]}];
    state.workflow={id:'custom',name:'Custom',projectId:'project-1',status:'draft',browserVerification:true,nodes:[{id:'draw-map',name:'Map',type:'agent',agentId:'cartographer',position:{x:20,y:20}}],edges:[]};state.selectedNode='draw-map';renderProperties();`);
  const select=app.document.querySelector('[data-p="prototypeArtifact"]');
  assert.ok(select);
  assert.deepEqual(Array.from(select.options,o=>o.value),['','map']);
  select.value='map';select.dispatchEvent(new app.window.Event('input'));
  assert.equal(app.evaluate('state.workflow.nodes[0].prototypeArtifact'),'map');
  app.evaluate(`state.workflow.nodes[0].name='Renamed';renderProperties()`);
  assert.equal(app.document.querySelector('[data-p="prototypeArtifact"]').value,'map');
  app.evaluate(`state.workflow.nodes[0].artifactOutputs=[{name:'map',path:'new/layout.html',mediaType:'text/html'}];renderProperties()`);
  assert.match(app.document.querySelector('[data-p="prototypeArtifact"]').selectedOptions[0].textContent,/new\/layout.html/);
  app.document.querySelector('[data-p="prototypeArtifact"]').value='';
  app.document.querySelector('[data-p="prototypeArtifact"]').dispatchEvent(new app.window.Event('input'));
  assert.equal(app.evaluate('state.workflow.nodes[0].prototypeArtifact'),'');
});
