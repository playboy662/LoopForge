import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp} from '../lib/load-app.mjs';

test('missing defaults stay empty and never pick the first defect or private LOOP',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.projectFilter='project-1';state.data.projects=[{id:'project-1',workflowId:'deleted'}];state.data.workflows=[{id:'a-issue-fix',projectId:'project-1',status:'published'},{id:'foreign',projectId:'other',status:'published'},{id:'stage01',projectId:'project-1',status:'published'}]`);
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'requirement'})`),'');
 assert.equal(app.evaluate(`defaultNewProjectWorkflowId()`),'');
 app.evaluate(`state.data.projects[0].workflowId='stage01'`);
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'requirement'})`),'stage01');
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'issue'})`),'');
 app.evaluate(`fillReqWorkflow('a-issue-fix');fillReqWorkflow()`);
 assert.equal(app.document.querySelector('#reqWorkflow').value,'a-issue-fix');
 app.evaluate(`state.data.workflows=[];fillReqWorkflow()`);
 assert.equal(app.document.querySelector('#reqWorkflow').value,'');
 assert.match(app.evaluate(`projectDefaultSOPField({})`),/<option value="">/);
 assert.equal(app.evaluate(`validateProjectPayload({id:'new-one',key:'NEW',name:'new',ownerId:1,workflowId:'',members:[]},{creating:true})`),null);
});

test('configured defaults retain their priority while new projects require an explicit selection',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.projectFilter='project-1';state.data.projects=[{id:'project-1',workflowId:''}];state.data.workflows=['generic-backend-delivery','generic-full-delivery','requirement-development-production','issue-fix-production'].map(id=>({id,projectId:'project-1',status:'published'}))`);
 assert.equal(app.evaluate('defaultNewProjectWorkflowId()'),'');
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'requirement'})`),'requirement-development-production');
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'issue'})`),'issue-fix-production');
 app.evaluate(`fillReqWorkflow('generic-backend-delivery');fillReqWorkflow()`);
 assert.equal(app.document.querySelector('#reqWorkflow').value,'generic-backend-delivery');
});

test('an unrelated delivery template does not become an unbound requirement default',async t=>{
 const app=await loadApp();t.after(app.close);
 app.evaluate(`state.projectFilter='project-1';state.data.projects=[{id:'project-1',workflowId:''}];state.data.workflows=[{id:'generic-full-delivery',projectId:'project-1',status:'published'}]`);
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'requirement'})`),'');
 app.evaluate(`state.data.projects[0].workflowId='generic-full-delivery'`);
 assert.equal(app.evaluate(`defaultSOPForIssue({projectId:'project-1',kind:'requirement'})`),'generic-full-delivery');
});
