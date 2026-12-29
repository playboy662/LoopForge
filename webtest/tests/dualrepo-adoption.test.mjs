import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp,sampleBootstrap} from '../lib/load-app.mjs';

const bundle='8ba523eb86a11542a65976077e0e7dac850d15ea753af5ae5614b199e92af35c';
const stages=['product','cases','architecture','development','testing','delivery','full'];
const templates=stages.map(stage=>({id:`generic-dualrepo-${stage}`,name:stage,generic:true,disabled:true,status:'draft',nodes:[],edges:[],builtinOrigin:{bundle,source:`generic-dualrepo-${stage}`}}));

test('built-in page installs explicitly and only offers group copying from 00',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.sopScope='generic';state.data.workflows=[];renderSOPCatalog()`);
 const button=app.document.querySelector('#installDualRepo');assert.equal(button.hidden,false);
 app.router.post('/api/builtin-dualrepo/install',{installed:7});app.router.get('/api/workflows',templates);
 await button.onclick();assert.equal(button.hidden,true);
 assert.equal(app.evaluate(`genericCopyAvailable(state.data.workflows.find(w=>w.id==='generic-dualrepo-full'))`),true);
 assert.equal(app.evaluate(`genericCopyAvailable(state.data.workflows.find(w=>w.id==='generic-dualrepo-testing'))`),false);
 await app.evaluate(`openGenericTemplateModal('generic-dualrepo-full')`);
 assert.equal(app.document.querySelector('#confirmGenericTemplate').hidden,false);
 assert.equal(app.document.querySelector('#runGenericTemplateDirect').hidden,true);
 app.evaluate(`state.currentUser.isPlatformAdmin=false;state.data.workflows=[];renderSOPCatalog()`);
 assert.equal(button.hidden,true);
});

test('one catalog copy refreshes all seven project graphs and their assets, preserving disabled state',async t=>{
 const app=await loadApp();t.after(app.close);
 let copies=[];
 app.evaluate(`state.projectFilter='project-1';state.data.workflows=${JSON.stringify(templates)};state.genericTemplateId='generic-dualrepo-full'`);
 app.router.post('/api/workflows/generic-dualrepo-full/clone',({body})=>{
   copies=stages.map(stage=>({id:stage==='full'?body.id:`${body.id}-${stage}`,name:stage,projectId:body.projectId,disabled:true,status:'draft',revision:1,nodes:[],edges:[],sandboxProfileId:'private-box',tags:[`generic-source:generic-dualrepo-${stage}`],builtinOrigin:{bundle,source:`generic-dualrepo-${stage}`,group:body.id}}));
   return copies.find(w=>w.builtinOrigin.source==='generic-dualrepo-full');
 });
 app.router.get('/api/bootstrap',()=>({...sampleBootstrap(),workflows:[...templates,...copies],sandboxes:[{id:'private-box',projectId:'project-1',driver:'docker'}],agents:[{id:'copied-role',projectId:'project-1'}],skills:[{id:'copied-skill',projectId:'project-1'}],rules:[{id:'copied-rule',projectId:'project-1'}]}));
 await app.evaluate('adoptGenericTemplate()');
 assert.equal(app.router.calls.filter(c=>c.method==='POST'&&c.path.endsWith('/clone')).length,1);
 assert.equal(app.evaluate('state.data.workflows.filter(w=>w.builtinOrigin?.group).length'),7);
 assert.equal(app.evaluate('state.workflow.disabled'),true);
 assert.equal(app.evaluate(`state.data.sandboxes.some(s=>s.id==='private-box')`),true);
 assert.equal(app.evaluate(`state.data.skills[0].id`),'copied-skill');
 assert.equal(app.evaluate(`state.data.agents[0].id`),'copied-role');
 assert.equal(app.evaluate(`state.data.rules[0].id`),'copied-rule');
});
