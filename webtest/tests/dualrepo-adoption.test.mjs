import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp,sampleBootstrap} from '../lib/load-app.mjs';

// Deliberately use a two-flow package with unrelated IDs and an opaque origin.
// Copy eligibility comes from the declaration, not a release hash or root name.
const templates=[
 {id:'inspection-entry',name:'检查入口',generic:true,disabled:true,status:'draft',requirePrivateProjectDependencies:true,nodes:[{id:'inspect',type:'sop',sopWorkflowId:'measurement-child'}],edges:[],builtinOrigin:{bundle:'fixture-release',source:'inspection-entry'}},
 {id:'measurement-child',name:'测量子流程',generic:true,disabled:true,status:'draft',requirePrivateProjectDependencies:true,nodes:[],edges:[],builtinOrigin:{bundle:'fixture-release',source:'measurement-child'}},
];

test('administrator can repeat explicit installation and refresh preserved template edits',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.sopScope='generic';state.data.workflows=[];renderSOPCatalog()`);
 const button=app.document.querySelector('#installDualRepo');assert.equal(button.hidden,false);
 let finishInstall;
 app.router.post('/api/builtin-dualrepo/install',()=>new Promise(resolve=>{finishInstall=resolve}));
 app.router.get('/api/workflows',templates);
 const pending=button.onclick();
 assert.equal(button.disabled,true);
 finishInstall({installed:templates.length});await pending;
 assert.equal(button.hidden,false);
 assert.equal(button.disabled,false);
 assert.deepEqual(JSON.parse(app.evaluate('JSON.stringify(state.data.workflows)')),templates);

 // The server owns non-overwrite semantics; the page must display its response
 // and must never send client copies of definitions while reinstalling.
 const edited=templates.map(w=>({...w,description:'管理员保留的编辑',revision:3}));
 app.router.post('/api/builtin-dualrepo/install',{installed:templates.length});
 app.router.get('/api/workflows',edited);
 await button.onclick();
 assert.equal(button.hidden,false);
 assert.deepEqual(JSON.parse(app.evaluate('JSON.stringify(state.data.workflows)')),edited);
 const installs=app.router.calls.filter(c=>c.method==='POST'&&c.path==='/api/builtin-dualrepo/install');
 assert.equal(installs.length,2);
 assert.ok(installs.every(c=>Object.keys(c.body).length===0));
 assert.equal(app.router.calls.filter(c=>c.method==='GET'&&c.path==='/api/workflows').length,2);
 assert.equal(app.router.calls.filter(c=>c.method==='PUT').length,0);
 app.evaluate(`state.sopScope='project';renderSOPCatalog()`);assert.equal(button.hidden,true);
 app.evaluate(`state.sopScope='generic';state.currentUser.isPlatformAdmin=false;renderSOPCatalog()`);assert.equal(button.hidden,true);
});

test('declared private dependencies allow root and child copying without enabling direct runs',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.projectFilter='project-1';state.data.workflows=${JSON.stringify(templates)}`);
 for(const template of templates){
  assert.equal(app.evaluate(`genericCopyAvailable(state.data.workflows.find(w=>w.id==='${template.id}'))`),true);
  await app.evaluate(`openGenericTemplateModal('${template.id}')`);
  assert.equal(app.document.querySelector('#confirmGenericTemplate').hidden,false);
  assert.equal(app.document.querySelector('#runGenericTemplateDirect').hidden,true);
 }
 const disabled={...templates[1],id:'ordinary-disabled',requirePrivateProjectDependencies:false};
 const enabled={...disabled,id:'ordinary-enabled',disabled:false};
 app.evaluate(`state.data.workflows.push(...${JSON.stringify([disabled,enabled])})`);
 assert.equal(app.evaluate(`genericCopyAvailable(state.data.workflows.find(w=>w.id==='ordinary-disabled'))`),false);
 await app.evaluate(`openGenericTemplateModal('ordinary-disabled')`);
 assert.equal(app.document.querySelector('#confirmGenericTemplate').hidden,true);
 assert.equal(app.document.querySelector('#runGenericTemplateDirect').hidden,true);
 assert.equal(app.evaluate(`genericCopyAvailable(state.data.workflows.find(w=>w.id==='ordinary-enabled'))`),true);
});

test('one catalog copy refreshes the declared graph and assets while keeping copies disabled',async t=>{
 const app=await loadApp();t.after(app.close);
 let copies=[];
 app.evaluate(`state.projectFilter='project-1';state.data.workflows=${JSON.stringify(templates)};state.genericTemplateId='inspection-entry'`);
 app.router.post('/api/workflows/inspection-entry/clone',({body})=>{
   copies=templates.map((template,index)=>({...template,id:index===0?body.id:`${body.id}-child`,generic:false,projectId:body.projectId,revision:1,sandboxProfileId:'private-box',tags:[`generic-source:${template.id}`],nodes:index===0?[{id:'inspect',type:'sop',sopWorkflowId:`${body.id}-child`}]:[]}));
   return copies[0];
 });
 app.router.get('/api/bootstrap',()=>({...sampleBootstrap(),workflows:[...templates,...copies],sandboxes:[{id:'private-box',projectId:'project-1',driver:'docker'}],agents:[{id:'copied-role',projectId:'project-1'}],skills:[{id:'copied-skill',projectId:'project-1'}],rules:[{id:'copied-rule',projectId:'project-1'}]}));
 await app.evaluate('adoptGenericTemplate()');
 assert.equal(app.router.calls.filter(c=>c.method==='POST'&&c.path.endsWith('/clone')).length,1);
 assert.equal(app.evaluate(`state.data.workflows.filter(w=>w.projectId==='project-1').length`),templates.length);
 assert.equal(app.evaluate('state.workflow.disabled'),true);
 assert.equal(app.evaluate(`state.data.workflows.filter(w=>w.projectId==='project-1').every(w=>w.disabled&&!w.generic)`),true);
 assert.equal(app.evaluate(`state.workflow.nodes[0].sopWorkflowId`),copies[1].id);
 assert.equal(app.evaluate(`state.data.sandboxes.some(s=>s.id==='private-box')`),true);
 assert.equal(app.evaluate(`state.data.skills[0].id`),'copied-skill');
 assert.equal(app.evaluate(`state.data.agents[0].id`),'copied-role');
 assert.equal(app.evaluate(`state.data.rules[0].id`),'copied-rule');
});

test('catalog refresh follows declared inputs and subflows without importing unrelated or older definitions',async t=>{
 const app=await loadApp();t.after(app.close);
 const root={id:'local-entry',projectId:'project-1',revision:2,inputs:[{name:'measurements',workflowId:'input-flow'}],nodes:[{id:'check',type:'sop',sopWorkflowId:'child-flow'}]};
 const child={id:'child-flow',projectId:'project-1',revision:1,sandboxProfileId:'copied-box',nodes:[]};
 const input={id:'input-flow',projectId:'project-1',revision:1,nodes:[]};
 const newerInput={...input,revision:4,description:'保留较新定义'};
 const unrelated={id:'unrelated',projectId:'project-1',revision:1,nodes:[]};
 app.evaluate(`state.data.workflows=${JSON.stringify([root,newerInput])}`);
 app.router.get('/api/bootstrap',{...sampleBootstrap(),workflows:[root,child,input,unrelated],sandboxes:[{id:'copied-box',projectId:'project-1',driver:'native'},{id:'unrelated-box',projectId:'project-1',driver:'native'}]});
 assert.equal(await app.evaluate(`reloadCatalogAfterAdoption(${JSON.stringify(root)})`),true);
 assert.equal(app.evaluate(`state.data.workflows.some(w=>w.id==='child-flow')`),true);
 assert.equal(app.evaluate(`state.data.workflows.find(w=>w.id==='input-flow').revision`),4);
 assert.equal(app.evaluate(`state.data.workflows.some(w=>w.id==='unrelated')`),false);
 assert.equal(app.evaluate(`state.data.sandboxes.some(s=>s.id==='copied-box')`),true);
 assert.equal(app.evaluate(`state.data.sandboxes.some(s=>s.id==='unrelated-box')`),false);
});

test('missing or foreign declared dependency retains the copy and reports an incomplete refresh',async t=>{
 const app=await loadApp();t.after(app.close);
 const root={id:'local-entry',projectId:'project-1',revision:1,nodes:[{id:'check',type:'sop',sopWorkflowId:'missing-child'}]};
 app.evaluate(`state.data.workflows=[]`);
 app.router.get('/api/bootstrap',{...sampleBootstrap(),workflows:[root,{id:'missing-child',projectId:'foreign-project',nodes:[]}],sandboxes:[]});
 assert.equal(await app.evaluate(`reloadCatalogAfterAdoption(${JSON.stringify(root)})`),false);
 assert.equal(app.evaluate(`state.data.workflows.some(w=>w.id==='local-entry')`),true);
 assert.equal(app.evaluate(`state.data.workflows.some(w=>w.id==='missing-child')`),false);
});

test('private dependency refresh requires its declared sandbox without changing ordinary or automatic choices',async t=>{
 const app=await loadApp();t.after(app.close);
 const root={id:'local-entry',projectId:'project-1',requirePrivateProjectDependencies:true,nodes:[{id:'load',type:'sop',sopWorkflowId:'load-flow'}]};
 const loader={id:'load-flow',projectId:'project-1',inputs:[{name:'raw',workflowId:'raw-flow'}],nodes:[]};
 const raw={id:'raw-flow',projectId:'project-1',sandboxProfileId:'local-box',nodes:[]};
 const box={id:'local-box',projectId:'project-1',driver:'native'};
 const cases=[
  {name:'missing',boxes:[],want:false},
  {name:'foreign',boxes:[{...box,projectId:'foreign-project'}],want:false},
  {name:'shared',boxes:[{...box,shared:true}],want:false},
  {name:'private',boxes:[box],want:true},
  {name:'automatic',boxes:[],raw:{...raw,autoSelectSandbox:true},want:true},
  {name:'not selected',boxes:[],raw:{...raw,sandboxProfileId:''},want:true},
  {name:'ordinary',boxes:[],root:{...root,requirePrivateProjectDependencies:false},want:true},
 ];
 for(const scenario of cases){
  const entry=scenario.root||root,workflows=[entry,loader,scenario.raw||raw];
  app.evaluate(`state.data.workflows=[];state.data.sandboxes=[]`);
  app.router.get('/api/bootstrap',{...sampleBootstrap(),workflows,sandboxes:scenario.boxes});
  assert.equal(await app.evaluate(`reloadCatalogAfterAdoption(${JSON.stringify(entry)})`),scenario.want,scenario.name);
  assert.equal(app.evaluate(`state.data.workflows.some(w=>w.id==='local-entry')`),true);
  assert.equal(app.evaluate(`state.data.sandboxes.some(s=>s.projectId==='foreign-project'||s.shared)`),false);
 }
});
