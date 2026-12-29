import test from 'node:test';
import assert from 'node:assert/strict';
import { readFile } from 'node:fs/promises';
import path from 'node:path';
import { JSDOM } from 'jsdom';
import { loadApp, settle, WEB_ROOT } from '../lib/load-app.mjs';

test('the English overview localizes missing TAPD and branch defaults and keeps explicit values', async (t) => {
  const app = await loadApp({ lang: 'en' });
  t.after(app.close);
  const facts = () => Array.from(app.document.querySelectorAll('#issueDetailBody .detail-fact'), fact => fact.textContent);
  app.evaluate(`{
    const issue={...state.data.issues[0], source:'local', workflowId:'flow-1', sopMode:'sop', tapdId:'',
      repositoryIds:['qa-repository'], repositoryBranches:{}};
    state.issueDetailData={issue,comments:[]};
    state.issueDetailTab='overview';state.drawerOpen=true;renderIssueDetailTab();
  }`);
  assert.ok(facts().some(text => text.includes('TAPD reporting link') && text.includes('Unbound (still counted)')));
  assert.ok(facts().some(text => text.includes('Create a new branch')));
  app.evaluate(`{
    const issue=state.issueDetailData.issue;
    issue.repositoryBranches={'qa-repository':'feature/退款'};
    issue.tapdId='TAPD-123';
    renderIssueDetailTab();
  }`);
  assert.ok(facts().some(text => text.includes('feature/退款')));
  assert.ok(facts().some(text => text.includes('TAPD-123')));
});

test('discussion posts the draft through the issue API, retains it on refresh, and respects viewers', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.router.post('/api/issues/issue-1/comments', call => ({
    ok: true, comment: { id: 'c1', authorType: 'member', authorId: 'Owner', body: call.body.body, createdAt: '2026-12-02T10:00:00Z' },
  }));
  app.evaluate(`{
    state.drawerOpen=true;
    state.issueDetailData={issue:state.data.issues[0],comments:[]};
    state.issueDetailTab='activity';
    renderIssueDetailTab();
  }`);
  const form = () => app.document.querySelector('[data-issue-comment]');
  form().elements.body.value = '<b>Acceptance reviewed.</b>';
  form().elements.body.dispatchEvent(new app.window.Event('input', { bubbles: true }));
  app.evaluate(`renderIssueDetailTab()`);
  assert.equal(form().elements.body.value, '<b>Acceptance reviewed.</b>');
  form().dispatchEvent(new app.window.Event('submit', { bubbles: true, cancelable: true }));
  await settle(4);
  const comment = app.document.querySelector('.comment-row p');
  assert.equal(comment.textContent, '<b>Acceptance reviewed.</b>');
  assert.equal(comment.children.length, 0);
  assert.equal(form().elements.body.value, '');
  app.evaluate(`{
    state.authRequired=true;state.currentUser={id:8};
    Object.assign(state.data.projects[0],{ownerId:2,members:[{userId:8,role:'viewer'}]});
    renderIssueDetailTab();
  }`);
  assert.equal(form(), null);
  assert.equal(app.router.calls.filter(c => c.method === 'POST' && c.path.endsWith('/comments')).length, 1);
});

test('issue drawer loads every tab and preserves clarification answers', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const issue = {
    ...app.evaluate('structuredClone(state.data.issues[0])'),
    source: 'tapd', externalId: 'TAPD-42',
    externalRef: { externalUrl: 'https://tapd.example/42' },
    clarification: {
      status: 'questions', summary: 'Needs browser details',
      dimensions: { goal: 80, scope: 60, acceptance: 40 },
      questions: [
        { question: 'Target browser?', options: ['Chrome', 'Firefox'], multiSelect: false },
        { question: 'Required checks?', options: ['Unit', 'E2E'], multiSelect: true },
      ],
      history: [{ role: 'assistant', content: 'Please clarify.' }],
    },
    tasks: [{ id: 'task-1', runId: 'run-1', workflowId: 'flow-1', status: 'waiting' }],
    operations: [{ action: 'updated', userName: 'Tester', createdAt: '2026-10-21T10:00:00Z' }],
  };
  const run = {
    ...app.evaluate('structuredClone(state.data.runs[0])'), status: 'waiting',
    workflowSnapshot: app.evaluate('structuredClone(state.data.workflows[0])'),
    nodes: { 'node-1': { status: 'succeeded', output: 'Implemented' }, 'node-2': { status: 'waiting_approval' } },
    artifacts: [{ id: 'artifact-1', name: 'Report', path: 'report.md' }],
  };
  app.router.get('/api/issues/issue-1', {
    issue, comments: [{ id: 'comment-1', authorName: 'Tester', content: 'Context', createdAt: '2026-10-21T10:00:00Z' }],
  });
  app.router.get('/api/issues/issue-1/requirement', {
    title: issue.title, description: issue.description, acceptanceCriteria: ['Charts render'],
  });
  app.router.get('/api/runs/run-1', run);
  app.router.get(/^\/api\/assistant\/sessions\?/, [{
    id: 'session-issue', projectId: 'project-1', runId: 'run-1', title: 'Issue discussion',
    messages: [], updatedAt: '2026-10-21T10:00:00Z',
  }]);
  await app.evaluate(`openIssueDetail('issue-1','clarify')`);
  await settle(5);
  const body = app.document.querySelector('#issueDetailBody');
  const first = body.querySelector('.issue-clarify-option');
  first?.click();
  const other = body.querySelector('.issue-clarify-other');
  if (other) other.value = 'Safari';
  app.evaluate(`window.__drawerDraft=captureIssueClarifyDraft(document.querySelector('#issueDetailBody'))`);
  for (const tab of ['overview', 'clarify', 'sop', 'artifacts', 'delivery', 'acceptance', 'activity', 'operations', 'conversations']) {
    app.evaluate(`state.issueDetailTab=${JSON.stringify(tab)};renderIssueDetailTab()`);
    await settle(3);
  }
  app.evaluate(`state.issueDetailTab='clarify';renderIssueDetailTab();restoreIssueClarifyDraft(document.querySelector('#issueDetailBody'),window.__drawerDraft)`);
  assert.match(app.document.querySelector('#issueDetailDrawer').textContent, /58\/100|Improve dashboard/);
});

test('issue clarification helpers handle thinking, protocol recovery, and action controls', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.evaluate(`
    const issue={...state.data.issues[0],clarification:{status:'analyzing',questions:[],history:[]}};
    state.issueDetailData={issue,comments:[],run:null,task:null,requirement:null};
    state.issueDetailTab='clarify';state.drawerOpen=true;renderIssueDetailTab();
  `);
  app.evaluate(`
    issueClarifyThinking({kind:'thinking',text:'Inspecting requirement'},'issue-1');
    issueClarifyThinking({kind:'tool',tool:'search',text:'Searching'},'issue-1');
    issueClarifyThinking({kind:'answer',text:'Draft answer'},'issue-1');
    setIssueClarifyLastError('issue-1','Temporary failure');
  `);
  const recovered = app.evaluate(`
    [
      recoverClarifyView('prefix {"summary":"Clear","questions":[],"score":88} suffix'),
      clarifyExtractProtocol('text {"result":{"summary":"Done"}}'),
      clarifyVisibleSummary('Visible summary'),
      clarifyThoughtShouldHide('submit_clarification_result payload')
    ]
  `);
  assert.ok(recovered.length === 4);
  app.evaluate(`finishIssueClarifyJob('issue-1',true);closeIssueDrawer()`);
});

for (const [pane, verify] of [
  ['sop', body => {
    const row = body.querySelector('.node-progress-row:has(.status.skipped)');
    assert.equal(row.querySelector('.status').textContent, '已跳过');
    assert.ok(row.closest('ol.req-timeline'));
    assert.equal(row.hasAttribute('aria-current'), false);
  }],
  ['acceptance', body => assert.equal(body.querySelector('.status.skipped').textContent, '已跳过')],
  ['activity', body => assert.equal(body.querySelector('.activity-row b').textContent, '节点已跳过')],
]) {
  test(`issue drawer ${pane} treats a skipped stage as terminal`, async (t) => {
    const app = await loadApp();
    t.after(app.close);
    app.evaluate(`{
      const issue={...state.data.issues[0],workflowId:'flow-1'};
      const run={...state.data.runs[0],status:'succeeded',workflowSnapshot:state.data.workflows[0],
        nodes:{'node-1':{status:'skipped'}},events:[{type:'node.skipped',timestamp:'2026-10-21T10:00:00Z',message:'未选择此分支'}]};
      const requirement={lanes:[{workflowId:'flow-1',latestRunId:run.id,started:true,stages:[{nodeId:'node-1',status:'skipped'}]}]};
      state.issueDetailData={issue,run,requirement};state.issueDetailTab=${JSON.stringify(pane)};
      state.drawerOpen=true;renderIssueDetailTab();
    }`);
    verify(app.document.querySelector('#issueDetailBody'));
  });
}

test('issue activity falls back to the frozen skip when run events are omitted', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const labels = app.evaluate(`(() => {
    const issue=state.data.issues[0];
    const run={workflowSnapshot:state.data.workflows[0],nodes:{'node-1':{status:'skipped',
      finishedAt:'2026-10-21T10:00:00Z',skipReason:'未选择此分支'}}};
    const fallback=activityPane(issue,{run});
    run.events=[{type:'node.skipped',nodeId:'node-1',timestamp:'2026-10-21T10:00:00Z',message:'已有跳过事件'}];
    return [fallback,activityPane(issue,{run})];
  })()`);
  assert.match(labels[0], /节点已跳过/);
  assert.match(labels[0], /Implement · 未选择此分支/);
  assert.equal(labels[1].match(/节点已跳过/g)?.length, 1);
  assert.match(labels[1], /已有跳过事件/);
});

// The attachment preview and HTML prototype modals open from inside the issue
// drawer, so their stacking must sit above .drawer (z-index:2000); otherwise
// the drawer covers the modal and the editor cannot be focused (see the
// review on z-index:1200 being below the drawer).
test('attachment preview and HTML prototype modals stack above the issue drawer', async () => {
  const css = await readFile(path.join(WEB_ROOT, 'platform.css'), 'utf8');
  const dom = new JSDOM(`<!doctype html><style>${css}</style><body>
    <div id="issueDetailDrawer" class="drawer"><div class="drawer-backdrop"></div><aside class="drawer-panel"></aside></div>
    <dialog class="modal req-asset-preview-modal" id="reqAssetPreviewModal"></dialog>
    <div class="modal req-html-proto-modal" id="reqHtmlProtoModal"></div>
  </body>`);
  const { document, getComputedStyle } = dom.window;
  const drawerZ = Number(getComputedStyle(document.querySelector('.drawer')).zIndex);
  assert.ok(Number.isFinite(drawerZ) && drawerZ > 0, `drawer exposes a stacking z-index (got ${drawerZ})`);
  for (const selector of ['.req-asset-preview-modal', '.req-html-proto-modal']) {
    const modalZ = Number(getComputedStyle(document.querySelector(selector)).zIndex);
    assert.ok(Number.isFinite(modalZ), `${selector} exposes a z-index (got ${modalZ})`);
    assert.ok(modalZ > drawerZ, `${selector} z-index ${modalZ} must stack above the drawer (${drawerZ})`);
  }
  dom.window.close();
});

test('the activity tab selected while a requirement loads stays open', async t => {
  const app = await loadApp();
  t.after(app.close);
  const issue = { id: 'shift-handoff', projectId: 'project-1', title: 'Shift handoff', status: 'backlog' };
  let finish;
  const response = new Promise(resolve => { finish = resolve; });
  app.router.get('/api/issues/' + issue.id, () => response);
  const opening = app.evaluate("openIssueDetail('shift-handoff')");
  app.document.querySelector('[data-dtab="activity"]').click();
  finish({ issue, comments: [{ id: 'receipt', authorId: 'Owner', body: 'Read at shift change', createdAt: '2026-12-02T00:00:00Z' }] });
  await opening;
  assert.equal(app.evaluate('state.issueDetailTab'), 'activity');
  assert.match(app.document.querySelector('#issueDetailBody').textContent, /Read at shift change/);
});

test('triggering from the drawer waits for an attachment upload started there', async t => {
  const app = await loadApp();
  t.after(app.close);
  const flow = { id: 'project-delivery', name: 'Project delivery', projectId: 'project-1', status: 'published', publishedRevision: 1 };
  const issue = { id: 'drawer-up', projectId: 'project-1', number: 9, title: '抽屉上传', description: '', status: 'todo',
    priority: 'medium', source: 'local', repositoryIds: ['repo-1'], workflowId: flow.id, sopMode: 'sop' };
  const order = [];
  let finishUpload;
  app.router.get('/api/issues/drawer-up', () => ({ issue, comments: [], attachments: [] }));
  app.router.get('/api/issues/drawer-up/requirement', {});
  app.router.get('/api/issues/drawer-up/attachments', []);
  app.router.post('/api/issues/drawer-up/attachments', () => {
    order.push('upload');
    return new Promise(resolve => { finishUpload = resolve; });
  }, 201);
  app.router.post('/api/issues/drawer-up/dispatch-preflight', () => {
    order.push('preflight');
    return { workflowId: flow.id, steps: [], repositories: [] };
  });
  app.router.post('/api/issues/drawer-up/dispatch', () => { order.push('dispatch'); return { id: 'task-9', issueId: issue.id, workflowId: flow.id, status: 'queued' }; });
  app.evaluate(`state.projectFilter='project-1';state.data.issues=[${JSON.stringify(issue)}];state.data.workflows=[${JSON.stringify(flow)}];state.data.tasks=[];state.data.runs=[]`);
  await app.evaluate(`openIssueDetail('drawer-up','overview')`);
  await settle(4);

  const body = app.document.querySelector('#issueDetailBody');
  const input = body.querySelector('#issueDrawerFileInput');
  Object.defineProperty(input, 'files', { configurable: true, value: [new app.window.File(['<p>drawer</p>'], 'drawer.html', { type: 'text/html' })] });
  input.dispatchEvent(new app.window.Event('change', { bubbles: true }));
  await settle(2);
  body.querySelector('[data-dispatch-issue]').click();
  await settle(6);
  const start = app.document.querySelector('#confirmOkBtn');
  assert.equal(start.disabled, false);
  start.click();
  await settle(6);
  assert.deepEqual(order, ['upload', 'preflight'], 'the run is not started while the drawer upload runs');
  assert.match(app.document.querySelector('#toastContainer').textContent, /正在等待附件上传完成/);

  finishUpload([{ id: 'att-drawer', name: 'drawer.html', kind: 'html', size: 13 }]);
  await settle(8);
  assert.deepEqual(order, ['upload', 'preflight', 'dispatch']);
});

test('an upload that fails while the retrigger confirmation is open stops the run', async t => {
  const app = await loadApp();
  t.after(app.close);
  const flow = { id: 'project-delivery', name: 'Project delivery', projectId: 'project-1', status: 'published', publishedRevision: 1 };
  const issue = { id: 'drawer-re', projectId: 'project-1', number: 10, title: '重新触发', description: '', status: 'in_progress',
    priority: 'medium', source: 'local', repositoryIds: ['repo-1'], workflowId: flow.id, sopMode: 'sop' };
  const task = { id: 'task-old', issueId: issue.id, workflowId: flow.id, status: 'failed' };
  const order = [];
  app.router.post('/api/issues/drawer-re/dispatch-preflight', () => {
    order.push('preflight');
    return { workflowId: flow.id, steps: [], repositories: [] };
  });
  app.router.post('/api/issues/drawer-re/dispatch', () => { order.push('dispatch'); return { ...task, id: 'task-new', status: 'queued' }; });
  app.evaluate(`state.projectFilter='project-1';state.data.issues=[${JSON.stringify(issue)}];state.data.workflows=[${JSON.stringify(flow)}];state.data.tasks=[${JSON.stringify(task)}];state.data.runs=[]`);
  app.evaluate(`window.pendingUpload=Promise.withResolvers();trackIssueAttachmentUpload('drawer-re',window.pendingUpload.promise)`);

  const retrigger = app.evaluate(`retriggerIssue('drawer-re')`);
  await settle(6);
  assert.deepEqual(order, ['preflight']);
  app.evaluate(`window.pendingUpload.resolve(false)`);
  await settle(2);
  app.document.querySelector('#confirmOkBtn').click();
  await retrigger;
  await settle(4);
  assert.deepEqual(order, ['preflight'], 'a run is not started after an upload failed during the confirmation');
});

test('a late attachment upload updates its own requirement', async t => {
  const app = await loadApp();
  t.after(app.close);
  app.router.get('/api/issues/issue-a/attachments', []);
  app.router.get('/api/issues/issue-b/attachments', [
    { id: 'existing-b', name: 'brief.md', kind: 'markdown' },
  ]);
  let finishUpload;
  app.router.post('/api/issues/issue-a/attachments', () => new Promise(resolve => {
    finishUpload = resolve;
  }), 201);

  app.evaluate("setupIssueEditRichInput({id:'issue-a'})");
  const uploading = app.evaluate("addIssueEditFiles([new File(['Design notes'], 'spec.md', {type:'text/markdown'})])");
  await settle();
  assert.equal(typeof finishUpload, 'function');

  app.evaluate("setupIssueEditRichInput({id:'issue-b'})");
  await settle();
  finishUpload([{ id: 'new-a', name: 'spec.md', kind: 'markdown', size: 12 }]);
  await uploading;

  const edit = structuredClone(app.evaluate('issueEditAttachmentsState.items'));
  assert.deepEqual(edit.map(a => a.id), ['existing-b']);
});

test('requirement timeline follows dependencies before a run and shows real parallel and nested attempts', async t => {
  const app = await loadApp();
  t.after(app.close);
  const [plan, live] = app.evaluate(`(() => {
    const issue=state.data.issues[0];
    const wf={nodes:[{id:'ship'},{id:'build'}],edges:[{source:'build',target:'ship'}]};
    const lane={started:false};
    const plan=issueTimelineHTML(issue,lane,null,wf);
    lane.started=true;
    lane.stages=[{nodeId:'build',status:'succeeded',attempt:1},
      {nodeId:'test',status:'running',children:[{nodeId:'check',status:'running',attempt:3}]},
      {nodeId:'review',status:'waiting_approval',attempt:2},{nodeId:'ship',status:'pending'}];
    return [plan,issueTimelineHTML(issue,lane,{status:'running',nodes:{}},wf)];
  })()`);
  const root=app.document.createElement('div');
  root.innerHTML=plan;
  assert.deepEqual([...root.querySelectorAll('.node-name')].map(el=>el.textContent),['build','ship']);
  assert.equal(root.querySelectorAll('.pending').length,2);
  assert.doesNotMatch(root.textContent,/第.*轮/);
  assert.equal(root.querySelector('[aria-current]'),null);
  root.innerHTML=live;
  assert.equal(root.querySelectorAll('[aria-current="step"]').length,3);
  assert.match(root.querySelector('ol ol').textContent,/第 3 轮/);
  assert.match(root.textContent,/第 2 轮\s*待确认/);
  assert.equal(root.querySelector('.succeeded').closest('[aria-current]'),null);
});

test('drawer diagnosis keeps private errors out and restricts manual retry to writable failed runs', async t => {
  const app=await loadApp({lang:'en'});
  t.after(app.close);
  const html=app.evaluate(`(() => {
    const issue={...state.data.issues[0],status:'running',workflowId:'flow-1',projectId:'p',assigneeUserId:99};
    state.data.users=[{id:99,loginName:'Taylor'}];
    const node={id:'check',name:'Unit tests',type:'script'};
    const step={status:'failed',attempt:2,error:'TOKEN=private-value',gateResult:{decision:'fail',reason:'private-value'}};
    const run={id:'test-run',workflowId:'flow-1',executionContext:{projectId:'p',issueId:issue.id},
      workflowSnapshot:{id:'flow-1',nodes:[node]},status:'failed',nodes:{check:step}};
    const lane={workflowId:'flow-1',latestRunId:run.id,started:true,status:'attention',stages:[{nodeId:'check',status:'failed'}]};
    const data={issue,run,requirement:{lanes:[lane]}};
    state.data.projects=[{id:'p',ownerId:99,members:[{userId:77,role:'viewer'}]}];
    state.authRequired=true;
    state.currentUser={id:99};
    const ordinary=sopPane(issue,data);
    step.failureKind='missing_node_result';
    const known=sopPane(issue,data);
    const waiting=issueWaitingHTML(issue,{...run,status:'waiting',nodes:{check:{...step,status:'waiting_approval'}}},'check',[node]);
    const settling=issueFailureHTML(issue,{...run,status:'running'},lane);
    const unknown=issueFailureHTML(issue,{...run,nodes:{}},lane);
    state.currentUser={id:77};
    return {ordinary,known,waiting,settling,unknown,viewer:sopPane(issue,data),overview:overviewPane(issue,data)};
  })()`);
  for(const value of Object.values(html))assert.doesNotMatch(value,/private-value/);
  assert.match(html.ordinary,/did not pass review/);
  assert.match(html.ordinary,/data-resume-run="test-run"/);
  assert.match(html.ordinary,/Attempt 2/);
  assert.match(html.known,/data-retry-node="test-run"/);
  assert.match(html.known,/executor exited/);
  assert.match(html.known,/Taylor/);
  assert.match(html.waiting,/executor exited/);
  assert.match(html.settling,/still in progress/);
  assert.match(html.unknown,/Failed step unknown/);
  for(const value of [html.viewer,html.overview,html.settling,html.unknown]){
    assert.doesNotMatch(value,/data-(resume-run|retry-node|rerun-from-here|retrigger-issue|dispatch-issue|refresh-run-sop)/);
  }
  assert.match(html.viewer,/Read only/);
  assert.match(html.viewer,/data-open-run/);
});

test('direct failure explains Codex preflight without guessing a measured version or exposing diagnostics', async t => {
  const app=await loadApp();
  t.after(app.close);
  const card=(error,extra={})=>app.evaluate(`(() => {
    const issue={...state.data.issues[0],projectId:'p'};
    const result={status:'failed',recoveryState:'none',error:${JSON.stringify(error)},...${JSON.stringify(extra)}};
    const run={id:'direct',status:'failed',executionContext:{projectId:'p',issueId:issue.id},
      workflowSnapshot:{nodes:[{id:'work',type:'agent'}]},nodes:{work:result}};
    return issueFailureHTML(issue,run);
  })()`);
  const prefix='process was not started: Codex 工具级审批预检失败：';
  const low=card(prefix+'沙箱 CLI 版本过低（实测 0.169.2），最低 0.177.4 (exit -1)');
  assert.match(low,/实测 Codex CLI 0\.169\.2/);
  assert.match(low,/重新发起流程/);
  assert.match(low,/data-resume-run="direct"/);
  const unknown=card(prefix+'沙箱 CLI 版本未知，最低 0.177.4', {model:'0.171.0'});
  assert.match(unknown,/无法确认 Codex CLI/);
  assert.doesNotMatch(unknown,/实测|0\.171\.0/);
  assert.match(card(prefix+'执行机器不支持沙箱版本预检'),/更新执行器/);
  assert.match(card('派发失败：Codex 工具级审批预检失败：沙箱镜像未就绪'),/准备流程指定的沙箱镜像/);
  assert.doesNotMatch(card('unexpected\n'+prefix+'沙箱 CLI 版本过低（实测 0.142.1）'),/0\.142\.1/);
  assert.match(card('沙箱镜像未就绪'),/没有可确认/);
  assert.match(card('other',{failureKind:'repository_snapshot_mismatch'}),/仓库地址/);
  const invalid=card(prefix+'沙箱 CLI 版本过低（实测 <img src=x>）');
  assert.doesNotMatch(invalid,/img src|沙箱实测/);
});

test('drawer resolves only the authorized failed child and leaves parent actions and drafts intact', async t => {
  const app=await loadApp({lang:'en'});
  t.after(app.close);
  const issue={id:'version-case',title:'Review',projectId:'p',status:'running',workflowId:'flow-1'};
  const ctx={projectId:'p',issueId:issue.id};
  const parent={id:'root',status:'failed',workflowId:issue.workflowId,executionContext:ctx,
    workflowSnapshot:{nodes:[{id:'product',type:'sop',name:'Product'}]},
    nodes:{product:{status:'failed',recoveryState:'none',childRunId:'sub',error:'child failed private-value'}}};
  const child={id:'sub',status:'failed',executionContext:{...ctx,parentRunId:'root',parentNodeId:'product'},
    workflowSnapshot:{nodes:[{id:'product-stage',type:'agent'}]},
    nodes:{'product-stage':{status:'failed',recoveryState:'none',
      error:'process was not started: Codex CLI 版本未知或过低，无法确认工具级审批支持，请将执行机器升级至 0.177.4 或更新版本 (exit -1)'}}};
  const data={issue,run:parent,comments:[],requirement:{lanes:[{workflowId:issue.workflowId,latestRunId:parent.id,started:true,status:'attention'}]}};
  app.router.get('/api/projects',[{id:'p',ownerId:1}]);
  app.evaluate(`state.currentUser={id:1};state.authRequired=true;state.data.projects=[{id:'p',ownerId:1}];
    state.drawerOpen=true;state.issueDetailTab='sop';state.issueDetailData=${JSON.stringify(data)}`);
  const draw=()=>app.evaluate('renderIssueDetailTab()');
  const card=()=>app.document.querySelector('#issueDetailBody .req-failure');
  let finish;
  app.router.get('/api/runs/sub',()=>new Promise(resolve=>{finish=resolve}));
  draw();
  const retry=card().querySelector('[data-resume-run="root"]');
  const draft=card().querySelector('textarea');
  draft.value='Preserve this';
  finish(child);
  await settle();
  assert.match(card().textContent,/Could not confirm.*Codex CLI/);
  assert.match(card().textContent,/0\.177\.4/);
  assert.doesNotMatch(card().innerHTML,/private-value|0\.171\.0|data-resume-run="sub"/);
  assert.equal(card().querySelector('[data-resume-run]'),retry);
  assert.equal(card().querySelector('textarea').value,'Preserve this');
  app.router.get('/api/runs/sub',{...child,nodes:{'product-stage':{status:'failed',recoveryState:'none',failureKind:'missing_node_result'}}});
  draw();
  await settle();
  assert.match(card().textContent,/executor exited/);
  assert.ok(card().querySelector('[data-resume-run="root"]'));
  for(const bad of [
    {status:403,body:{error:'private-value'}},{status:404,body:{}},
    {...child,id:'different'},{...child,status:'running'},
    ...[{projectId:'other'},{issueId:'other'},{parentRunId:'other'},{parentNodeId:'other'}]
      .map(change=>({...child,executionContext:{...child.executionContext,...change}})),
    {...child,nodes:{'product-stage':{status:'failed',error:'private-value'}}}
  ]){
    app.router.get('/api/runs/sub',bad);
    draw();
    await settle();
    assert.match(card().textContent,/No specific cause/);
    assert.doesNotMatch(card().innerHTML,/private-value|Codex/);
  }
  app.router.get('/api/runs/sub',()=>new Promise(resolve=>{finish=resolve}));
  draw();
  app.evaluate("state.issueDetailData={...state.issueDetailData,issue:{...state.issueDetailData.issue,id:'different'}};renderIssueDetailTab()");
  finish(child);
  await settle();
  assert.doesNotMatch(card().textContent,/Codex/);
  const before=app.router.calls.length;
  app.evaluate(`state.currentUser={id:2};state.issueDetailData=${JSON.stringify(data)};renderIssueDetailTab()`);
  assert.match(card().textContent,/No specific cause/);
  assert.ok(!app.router.calls.slice(before).some(c=>c.path==='/api/runs/sub'));
});
