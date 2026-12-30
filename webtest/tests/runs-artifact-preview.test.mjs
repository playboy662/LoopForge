import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp,settle} from '../lib/load-app.mjs';

test('inline HTML opens once through the existing preview after redraws, tabs and node changes',async t=>{
  const app=await loadApp();t.after(app.close);
  const source='<html>\r\n<body><button>Original</button></body></html>'+' '.repeat(127*1024);
  const run={id:'inline-preview',workflowId:'custom-preview',status:'succeeded',
    createdAt:'2026-12-30T00:00:00Z',executionContext:{projectId:'project-1'},
    workflowSnapshot:{id:'custom-preview',name:'Custom preview',nodes:[
      {id:'draft-a',name:'Draft A',type:'agent'},{id:'draft-b',name:'Draft B',type:'agent'}],edges:[]},
    nodes:{'draft-a':{status:'succeeded',attempt:1},'draft-b':{status:'succeeded',attempt:1}},
    artifacts:[['first','draft-a'],['second','draft-a'],['third','draft-b']].map(([id,nodeId])=>({
      id,nodeId,runId:'inline-preview',name:id,path:id+'.html',mediaType:'text/html',attempt:1,size:source.length}))};
  for(const a of run.artifacts)app.router.get('/api/runs/'+run.id+'/artifacts/'+a.id,source);
  app.evaluate(`state.activeRun=${JSON.stringify(run)};state.data.runs=[state.activeRun];
    state.selectedRunNode='draft-a';state.runDetailTab='overview';renderRunDetail(state.activeRun)`);
  const inline=()=>app.document.querySelector('.run-node-proto-section');
  const requests=()=>app.router.calls.filter(c=>c.path.includes('/artifacts/'));
  async function open(id){
    const before=requests().length;
    assert.equal(inline().querySelector('[data-artifact]').dataset.artifact,id);
    inline().querySelector('[data-artifact]').click();await settle();
    assert.equal(requests().length,before+1,'one click fetches one original');
    assert.equal(requests().at(-1).path,'/api/runs/inline-preview/artifacts/'+id);
    const frame=app.document.querySelector('#artifactPreview iframe');
    assert.equal(frame.getAttribute('sandbox'),'allow-scripts allow-forms');
    assert.equal(frame.getAttribute('src'),'/api/runs/inline-preview/artifacts/'+id);
    assert.equal(frame.getAttribute('referrerpolicy'),'no-referrer');
    assert.equal(frame.hasAttribute('allow'),false);
    assert.equal(app.document.querySelector('#artifactModal').open,true);
    assert.equal(inline().querySelector('a[download]').getAttribute('href'),'/api/runs/inline-preview/artifacts/'+id+'?download=1');
    app.document.querySelector('#artifactPreview [data-mode="source"]').click();
    assert.equal(app.document.querySelector('#artifactPreview pre').textContent,source.replaceAll('\r\n','\n'));
  }
  await open('first');
  app.evaluate('renderRunDetail(state.activeRun);renderRunDetail(state.activeRun)');
  await open('first');
  inline().querySelector('[data-select-node-proto="1"]').click();
  await open('second');
  app.evaluate('patchRunLive(state.activeRun)');
  await open('second');
  app.document.querySelector('[data-run-node="draft-b"]').click();await settle();
  await open('third');
  assert.equal(app.evaluate('state.runNodeProtoIndex'),0);
  app.router.get('/api/runs/inline-preview/artifacts/third',{error:'Access withdrawn'},403);
  inline().querySelector('[data-artifact]').click();await settle();
  assert.match(app.document.querySelector('#artifactPreview').textContent,/Access withdrawn/);
  assert.equal(app.document.querySelector('#artifactPreview iframe'),null);
  assert.equal(app.router.calls.some(c=>c.method!=='GET'),false);
});
