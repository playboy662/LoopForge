import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp, settle} from '../lib/load-app.mjs';

async function setup(t, count=4) {
  const app=await loadApp();t.after(app.close);
  app.evaluate(`state.projectFilter='project-1';state.selectedAsset=null;state.assetQuery='';
    for(const kind of ['sandboxes','rules','skills'])state.data[kind]=Array.from({length:${count}},(_,i)=>({id:kind+'-'+i,name:'Source '+i,shared:true,projectId:'other',driver:'native'}));
    state.ruleScope=state.skillScope=state.sandboxScope='shared';`);
  return app;
}
test('asset type switches keep exactly one current copy toolbar',async t=>{
  const app=await setup(t);
  for(const kind of ['sandboxes','rules','skills','rules','skills']){
    app.evaluate(`state.assetType='${kind}';renderAssets()`);
    const bars=[...app.document.querySelectorAll('#assetListPane [data-catalog-copy-bar]')];
    assert.equal(bars.length,1);assert.equal(bars[0].dataset.catalogCopyBar,kind);
  }
});
test('selection follows successful deletion, refresh, filtering and submitted rows',async t=>{
  const app=await setup(t,110);
  app.evaluate(`state.assetType='skills';renderAssets()`);
  app.document.querySelector('#assetListPane [data-copy-all]').click();
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),110);
  app.evaluate(`state.data.skills.splice(0,3);renderAssets()`);
  assert.equal(app.document.querySelectorAll('[data-catalog-copy-id]:checked').length,107);
  assert.match(app.document.querySelector('#assetListPane [data-catalog-copy-bar]').textContent,/107/);
  app.evaluate(`state.assetQuery='Source 10';renderAssets()`);
  const visible=[...app.document.querySelectorAll('[data-catalog-copy-id]:checked')].map(x=>x.dataset.catalogCopyId);
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),visible.length);
  let body;
  app.router.post('/api/catalog/copy',call=>{body=call.body;return {count:visible.length,dependencies:0};});
  await app.evaluate(`copySelectedCatalog('skills',catalogCopyState('skills','shared'),'project-1',()=>{})`);
  assert.deepEqual(body.items.map(x=>x.id).sort(),visible.sort());
});
test('private assets cannot be selected for copying into their own project',async t=>{
  const app=await setup(t);
  app.evaluate(`state.assetType='skills';state.skillScope='project';state.data.skills=[{id:'mine',name:'Mine',projectId:'project-1'}];renderAssets()`);
  assert.equal(app.document.querySelectorAll('[data-catalog-copy-id]').length,0);
  assert.equal(app.document.querySelector('#assetListPane [data-catalog-copy-bar]').hidden,true);
});
test('workflow copy choices follow ownership and generic visibility without a fixed package root',async t=>{
  const app=await setup(t);
  const ids=app.evaluate(`catalogCopyAvailable('workflows',[
    {id:'custom-root',generic:true,builtinOrigin:{bundle:'arbitrary'}},
    {id:'custom-review',generic:true,builtinOrigin:{bundle:'arbitrary'}},
    {id:'shared-source',projectId:'other',shared:true,builtinOrigin:{bundle:'arbitrary'}},
    {id:'own-private',projectId:'project-1',shared:false},
  ]).map(x=>x.id)`);
  assert.deepEqual(Array.from(ids),['custom-root','custom-review','shared-source']);
});
test('switching types clears the old selection and failed deletion keeps current selection',async t=>{
  const app=await setup(t);
  app.evaluate(`state.assetType='skills';renderAssets()`);app.document.querySelector('#assetListPane [data-copy-all]').click();
  app.evaluate(`state.assetType='rules';renderAssets();state.assetType='skills';renderAssets()`);
  assert.equal(app.document.querySelectorAll('[data-catalog-copy-id]:checked').length,0);
  app.document.querySelector('#assetListPane [data-copy-all]').click();
  app.evaluate(`renderAssets()`);
  assert.equal(app.document.querySelectorAll('[data-catalog-copy-id]:checked').length,4);
  await settle();
});

test('100-item limit never truncates or splits a selection and deselecting restores submission',async t=>{
  const app=await setup(t,110);
  app.evaluate(`state.assetType='skills';renderAssets()`);
  app.document.querySelector('#assetListPane [data-copy-all]').click();
  const writes=()=>app.router.calls.filter(c=>c.path==='/api/catalog/copy'&&c.method==='POST');
  app.document.querySelector('#assetListPane [data-copy-selected]').click();await settle();
  assert.equal(writes().length,0);
  assert.match(app.document.querySelector('#toastContainer').textContent,/每次最多复制100项/);
  app.evaluate(`state.data.skills.splice(0,3);renderAssets()`);
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),107);
  app.document.querySelector('#assetListPane [data-copy-selected]').click();await settle();
  assert.equal(writes().length,0);
  let boxes=[...app.document.querySelectorAll('#assetListPane [data-catalog-copy-id]')];
  boxes.slice(0,6).forEach(x=>x.click());
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),101);
  app.document.querySelector('#assetListPane [data-copy-selected]').click();await settle();
  assert.equal(writes().length,0);
  boxes[6].click();
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),100);
  app.router.post('/api/catalog/copy',{count:100,dependencies:0,reused:100});
  app.document.querySelector('#assetListPane [data-copy-selected]').click();await settle(4);
  assert.equal(writes().length,1);assert.equal(writes()[0].body.items.length,100);
  assert.equal(new Set(writes()[0].body.items.map(x=>x.id)).size,100);
});

test('refresh after source deletion prunes selection, failed deletion retains it and unselect-all clears it',async t=>{
  const app=await setup(t,110);
  // Deletion belongs to the source project; the receiving project's legal
  // source list learns about it through its ordinary catalog refresh.
  app.evaluate(`state.assetType='skills';renderAssets()`);
  app.document.querySelector('#assetListPane [data-copy-all]').click();
  for(let i=0;i<3;i++){
    app.router.delete('/api/skills?id=skills-'+i,{ok:true});
    await app.evaluate(`api('/api/skills?id=skills-${i}',{method:'DELETE'});state.data.skills=state.data.skills.filter(x=>x.id!=='skills-${i}');renderAssets()`);
  }
  app.router.delete('/api/skills?id=skills-3',{status:400,body:{error:'Deletion denied'}});
  await assert.rejects(app.evaluate(`api('/api/skills?id=skills-3',{method:'DELETE'})`),/Deletion denied/);
  app.evaluate(`renderAssets()`);
  assert.equal(app.document.querySelectorAll('#assetListPane [data-catalog-copy-id]:checked').length,107);
  assert.match(app.document.querySelector('#assetListPane [data-catalog-copy-bar]').textContent,/107/);
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.has('skills-3')`),true);
  app.document.querySelector('#assetListPane [data-copy-all]').click();
  assert.equal(app.evaluate(`catalogCopyState('skills','shared').ids.size`),0);
});

for(const outcome of ['success','failure'])for(const change of ['type','scope','project','return']){
  test(`late ${outcome} after changing ${change} preserves the current visible selection`,async t=>{
    const app=await setup(t);
    app.evaluate(`state.data.projects.push({...state.data.projects[0],id:'project-2',name:'Second'});state.assetType='skills';renderAssets()`);
    for(const kind of ['agents','rules','skills','sandboxes','workflows'])app.router.get('/api/'+kind,()=>JSON.parse(app.evaluate(`JSON.stringify(state.data.${kind})`)));
    let release;
    app.router.post('/api/catalog/copy',()=>new Promise(resolve=>{release=resolve}));
    app.document.querySelector('#assetListPane [data-catalog-copy-id]').click();
    const pending=app.evaluate(`copySelectedCatalog('skills',catalogCopyState('skills','shared'),'project-1',()=>{})`);
    await settle();assert.ok(release);
    if(change==='type')app.evaluate(`state.assetType='rules';renderAssets()`);
    if(change==='scope')app.evaluate(`state.skillScope='project';renderAssets()`);
    if(change==='project')app.evaluate(`state.projectFilter='project-2';renderAssets()`);
    if(change==='return')app.evaluate(`state.assetType='rules';renderAssets();state.assetType='skills';renderAssets()`);
    const before=app.document.querySelector('#assetListPane [data-catalog-copy-id]:not(:disabled)');
    if(before)before.click();
    const visible=()=>[...app.document.querySelectorAll('#assetListPane [data-catalog-copy-id]:checked')].map(x=>x.dataset.catalogCopyId);
    const expected=visible();
    release(outcome==='success'?{count:1,dependencies:0,reused:1}:{status:403,body:{error:'Denied'}});
    await pending;await settle();
    assert.deepEqual(visible(),expected);
    assert.equal(app.evaluate('state.skillScope'),change==='scope'?'project':'shared');
    const kind=change==='type'?'rules':'skills';
    const scope=change==='scope'?'project':'shared';
    assert.equal(app.evaluate(`catalogCopyState('${kind}','${scope}').ids.size`),expected.length);
    const bar=app.document.querySelector('#assetListPane [data-catalog-copy-bar]');
    assert.match(bar.textContent,new RegExp('已选 '+expected.length+' 项'));
    if(change==='return'){
      const box=app.document.querySelector('#assetListPane [data-catalog-copy-id]');assert.equal(box.disabled,false);box.click();
    }
    const submitted=visible();
    app.router.post('/api/catalog/copy',{status:403,body:{error:'Fixture stops after observing request'}});
    if(submitted.length){
      app.document.querySelector('#assetListPane [data-copy-selected]').click();await settle();
      const last=app.router.calls.filter(c=>c.path==='/api/catalog/copy'&&c.method==='POST').at(-1);
      assert.deepEqual(last.body.items.map(x=>x.id),submitted);
      assert.equal(last.body.projectId,change==='project'?'project-2':'project-1');
    }
  });
}
