import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp } from '../lib/load-app.mjs';

test('no-run failure renders escaped original evidence and history after refresh', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const result = structuredClone(app.evaluate(`(() => {
    const issue={...state.data.issues[0], status:'blocked'};
    const task={id:'failed-original',issueId:issue.id,workflowId:issue.workflowId,status:'failed',runId:'',
      startFailure:{retryable:true,stage:'sandbox',code:'sandbox_prepare_failed',reason:'真实首因 <img src=x onerror=alert(1)>',remedy:'核对镜像后明确重试',failedAt:'2026-12-29T03:35:52Z'}};
    state.data.tasks=[task];
    return {
      html:issueDispatchFailureHTML(issue,task),
      refreshed:issueDispatchFailureHTML(issue,JSON.parse(JSON.stringify(task))),
      history:activityPane(issue,{issue,task,comments:[],run:null}),
      wrong:issueDispatchFailureHTML({...issue,id:'other'},task),
      withRun:issueDispatchFailureHTML(issue,{...task,runId:'real-run'})
    };
  })()`));
  assert.match(result.html,/未创建运行/);
  assert.match(result.html,/真实首因 &lt;img/);
  assert.doesNotMatch(result.html,/<img src=x/);
  assert.match(result.html,/failed-original/);
  assert.match(result.html,/data-retry-task="failed-original"/);
  assert.equal(result.refreshed,result.html);
  assert.match(result.history,/派发启动失败/);
  assert.equal(result.wrong,'');
  assert.equal(result.withRun,'');
});

const settle = async () => { for(let i=0;i<8;i++)await new Promise(resolve=>setTimeout(resolve,0)); };

for (const change of ['before-click-next-failure','before-click-legacy','during-confirmation']) {
  test(`displayed failure cannot change generation: ${change}`, async t => {
    const app=await loadApp();t.after(app.close);
    app.evaluate(`(() => {
      const flow={id:'failure-loop',name:'Failure loop',projectId:'project-1',status:'published',publishedRevision:1};
      const issue={id:'bound-failure',projectId:'project-1',number:11,title:'Failure',status:'blocked',source:'local',repositoryIds:['repo-1'],workflowId:flow.id,sopMode:'sop'};
      const task={id:'displayed-failure',issueId:issue.id,workflowId:flow.id,status:'failed',startFailure:{retryable:true,reason:'缺镜像'}};
      state.projectFilter='project-1';state.data.issues=[issue];state.data.workflows=[flow];state.data.tasks=[task];state.data.runs=[];
    })()`);
    app.router.post('/api/issues/bound-failure/dispatch-preflight',{workflowId:'failure-loop',steps:[],repositories:[]});
    if(change.startsWith('before-click')){
      app.evaluate(`state.data.tasks=[{...state.data.tasks[0],id:'next-failure',${change.endsWith('legacy')?'startFailure:null,':''}createdAt:'2026-12-30T01:00:00Z'}]`);
      await app.evaluate(`retriggerIssue('bound-failure','failure-loop','displayed-failure')`);
    }else{
      const pending=app.evaluate(`retriggerIssue('bound-failure','failure-loop','displayed-failure')`);
      await settle();
      assert.equal(app.document.querySelector('#confirmOkBtn').disabled,false);
      const preflight=app.router.calls.find(c=>c.path.endsWith('/dispatch-preflight'));
      assert.equal(preflight.body.retryTaskId,'displayed-failure');
      app.evaluate(`state.data.tasks=[{...state.data.tasks[0],id:'next-failure',createdAt:'2026-12-30T01:00:00Z'}]`);
      app.document.querySelector('#confirmOkBtn').click();
      await pending;
    }
    await settle();
    assert.equal(app.router.calls.filter(c=>c.path.endsWith('/dispatch')).length,0);
    assert.ok(app.router.calls.some(c=>c.path==='/api/tasks'&&c.method==='GET'),'stale page refreshes');
  });
}

test('cold-cache warning in detail confirmation permits an explicit start',async t=>{
  const app=await loadApp();t.after(app.close);
  app.evaluate(`(() => {
    const flow={id:'cold-loop',name:'Cold loop',projectId:'project-1',status:'published',publishedRevision:1};
    const issue={id:'cold-detail',projectId:'project-1',number:12,title:'Cold',status:'todo',source:'local',repositoryIds:['repo-1'],workflowId:flow.id,sopMode:'sop'};
    state.projectFilter='project-1';state.data.issues=[issue];state.data.workflows=[flow];state.data.tasks=[];state.data.runs=[];
  })()`);
  app.router.post('/api/issues/cold-detail/dispatch-preflight',{workflowId:'cold-loop',steps:[],repositories:[],warnings:['沙箱镜像尚未缓存，确认启动后准备再校验']});
  const pending=app.evaluate(`confirmIssueDispatch(state.data.issues[0],{workflowId:'cold-loop'})`);
  await settle();
  assert.equal(app.document.querySelector('#confirmOkBtn').disabled,false);
  assert.match(app.document.querySelector('#confirmModal [data-workflow-readiness]').textContent,/确认启动后/);
  assert.equal(app.router.calls.filter(c=>c.path.endsWith('/dispatch')).length,0);
  app.document.querySelector('#confirmOkBtn').click();
  assert.equal(await pending,true);
});
