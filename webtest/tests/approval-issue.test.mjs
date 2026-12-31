import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, sampleBootstrap } from '../lib/load-app.mjs';

function rerunPair(issueId, approvers = []) {
  const runs = ['old', 'new'].map((id, i) => ({
    id, status: 'waiting', workflowId: 'dev', updatedAt: '2026-12-03T00:00:00Z', executionContext: { projectId: 'project-1', responsibleUserId: 1 },
    workflowSnapshot: { id: 'dev', nodes: [{ id: 'gate', type: 'approval' }] },
    nodes: { gate: { status: 'waiting_approval', approvers: approvers[i] } },
  }));
  const tasks = runs.map(({ id }, i) => ({
    runId: id, workflowId: 'dev', issueId, dispatchMode: i ? 'rerun' : 'primary',
    createdAt: '2026-12-0' + (i + 1) + 'T00:00:00Z',
  }));
  return { runs, tasks };
}

function serveApprovalDetails(app, runs) {
  const seen = new Set();
  for (const run of runs) {
    if (seen.has(run.id)) continue;
    seen.add(run.id);
    app.router.get('/api/runs/' + encodeURIComponent(run.id), run);
  }
}

test('waiting for a parent never creates an approval before or after reconnection', async t => {
  let run = {
    id: 'child-reconnecting', status: 'waiting', admissionState: 'awaiting_parent',
    workflowId: 'child-flow', updatedAt: '2026-12-30T10:00:00Z',
    executionContext: { projectId: 'project-1', parentRunId: 'parent' },
    workflowSnapshot: { id: 'child-flow', nodes: [{ id: 'work', type: 'agent' }, { id: 'review', type: 'approval' }] },
    nodes: { work: { status: 'pending' }, review: { status: 'pending' } },
  };
  const app = await loadApp({ hash: '/agents', routes: [
    { path: '/api/runs', body: () => [run] },
    { path: '/api/runs/child-reconnecting', body: () => run },
    { path: '/api/tasks', body: [] },
  ] });
  t.after(app.close);
  const badge = app.document.getElementById('approvalNavBadge');
  assert.equal(badge.hidden, true, 'boot must not count admission waiting as human approval');
  assert.equal(badge.textContent, '');

  for (const [status, admissionState, nodeStatus, expected] of [
    ['waiting', 'awaiting_parent', 'pending', 0],
    ['running', 'held', 'running', 0],
    ['waiting', 'released', 'waiting_approval', 1],
    ['running', 'held', 'succeeded', 0],
  ]) {
    run = { ...run, status, admissionState,
      nodes: { work: { status: 'succeeded' }, review: { status: nodeStatus } } };
    await app.evaluate('renderApprovals()');
    assert.equal(app.document.querySelectorAll('#approvalList .ap-card').length, expected, `${status}/${nodeStatus} cards`);
    assert.match(app.document.getElementById('approvalStats').textContent, new RegExp(`^${expected} 条待确认`));
    assert.equal(badge.hidden, expected === 0);
    assert.equal(badge.textContent, expected ? '1' : '');
    if (expected) assert.equal(app.document.querySelector('#approvalList [data-approve]').dataset.approve, run.id);
    else assert.equal(app.document.querySelector('#approvalList [data-approve]'), null);
  }
  assert.equal(app.router.calls.filter(call => call.method !== 'GET').length, 0, 'rendering must not resume or approve a run');
});

test('pending cards and badge keep actionable pauses, retries and parallel gates only', async t => {
  const gate = id => ({
    id, status: 'waiting', workflowId: 'flow', updatedAt: '2026-12-30T10:00:00Z',
    executionContext: { projectId: 'project-1' },
    workflowSnapshot: { id: 'flow', nodes: [{ id: 'review', type: 'approval' }, { id: 'work', type: 'agent' }] },
    nodes: { review: { status: 'waiting_approval' } },
  });
  const runs = [
    gate('approval'),
    { ...gate('parallel'), status: 'running', nodes: { review: { status: 'waiting_approval' }, work: { status: 'running' } } },
    { ...gate('retry'), nodes: { review: { status: 'waiting_approval', recoveryState: 'retry_decision_required' } } },
    { ...gate('pause'), pauseRequested: true, nodes: {} },
    { ...gate('empty'), nodes: {} },
    { ...gate('pending-input'), nodes: { work: { status: 'pending_input' } } },
    { ...gate('cancelling'), cancelRequested: true },
    { ...gate('cancelled-pause'), pauseRequested: true, cancelRequested: true, nodes: {} },
    { ...gate('queued'), status: 'queued' },
    { ...gate('finished'), status: 'succeeded' },
    { ...gate('workspace'), kind: 'workspace' },
  ];
  const app = await loadApp({ hash: '/approvals', routes: [
    { path: '/api/runs', body: runs },
    { path: /^\/api\/runs\/[^/]+$/, body: call => runs.find(run => call.path.endsWith('/' + run.id)) },
    { path: '/api/tasks', body: [] },
  ] });
  t.after(app.close);
  await app.evaluate('renderApprovals()');
  assert.deepEqual(Array.from(app.evaluate('approvalItems().map(run=>run.id)')), ['approval', 'parallel', 'retry', 'pause']);
  assert.equal(app.document.querySelectorAll('#approvalList .ap-card').length, 4);
  assert.match(app.document.getElementById('approvalStats').textContent, /^4 条待确认/);
  assert.equal(app.document.getElementById('approvalNavBadge').textContent, '4');
  assert.deepEqual([...app.document.querySelectorAll('#approvalList [data-approve]')].map(button => button.dataset.approve), ['approval', 'parallel']);
  assert.equal(app.document.querySelector('#approvalList [data-resume-paused]').dataset.resumePaused, 'pause');
  assert.equal(app.document.querySelector('#approvalList [data-decline-retry]').dataset.declineRetry, 'retry');
  assert.equal(app.document.querySelector('#approvalList [data-retry-node="retry"]').dataset.node, 'review');
});

test('the badge excludes superseded gates before opening approvals on any entry path', async t => {
  const { runs: _runs, tasks: _tasks, issues, ...shell } = sampleBootstrap();
  const { runs, tasks } = rerunPair(issues[0].id);
  const app = await loadApp({ hash: '/agents', routes: [
    { path: '/api/bootstrap', body: shell },
    { path: '/api/issues', body: issues },
    { path: '/api/runs', body: runs },
    { path: '/api/tasks', body: tasks },
  ] });
  t.after(app.close);
  serveApprovalDetails(app, runs);
  const badge = app.document.getElementById('approvalNavBadge');
  const counts = { boot: badge.textContent };
  for (const action of ['refreshRuns(false,true)', 'refreshRuns(true)', 'refreshWorkflowMetrics()']) {
    app.evaluate('state.data.tasks=[]');
    badge.textContent = '';
    await app.evaluate(action);
    counts[action] = badge.textContent;
  }
  await app.evaluate('renderApprovals()');
  assert.equal(badge.textContent, '1');
  assert.equal(app.document.querySelector('#approvalList [data-approve]').dataset.approve, 'new');
  assert.deepEqual(counts, {
    boot: '1', 'refreshRuns(false,true)': '1', 'refreshRuns(true)': '1', 'refreshWorkflowMetrics()': '1',
  });
});

test('a slow issue list still loads its issues without restoring an older approval', async t => {
  const { runs, tasks, issues, ...shell } = sampleBootstrap();
  let finish;
  const delayed = new Promise(resolve => { finish = resolve; });
  const app = await loadApp({ hash: '/issues', routes: [
    { path: '/api/bootstrap', body: shell },
    { path: '/api/issues', body: () => delayed },
    { path: '/api/tasks', body: tasks },
    { path: '/api/runs', body: runs },
  ] });
  t.after(app.close);
  const loading = app.evaluate('refreshIssuesPending');
  app.router.get('/api/runs', []).get('/api/tasks', []);
  await app.evaluate('preloadApprovalBadge()');
  assert.equal(app.evaluate('!!state.issueSnapshotReady'), false);
  finish(issues);
  await loading;
  assert.equal(app.evaluate('state.data.issues[0].id'), issues[0].id);
  assert.equal(app.evaluate('state.data.runs.length'), 0);
  assert.equal(app.evaluate('state.data.tasks.length'), 0);
});

test('a pending note survives a refresh but never transfers to a rerun', async t => {
  const { runs, tasks } = rerunPair('i');
  const app = await loadApp({ hash: '/approvals', routes: [
    { path: '/api/runs', body: [runs[0]] },
    { path: '/api/tasks', body: [tasks[0]] },
  ] });
  t.after(app.close);
  serveApprovalDetails(app, runs);
  await app.evaluate('renderApprovals()');
  const field = () => app.document.querySelector('#approvalList [data-human-context]');
  field().value = 'review only the first delivery';
  field().focus();
  field().setSelectionRange(7, 11);
  await app.evaluate('renderApprovals()');
  assert.equal(field().value, 'review only the first delivery');
  assert.equal(app.document.activeElement, field());
  assert.deepEqual([field().selectionStart, field().selectionEnd], [7, 11]);
  app.router.get('/api/runs', runs).get('/api/tasks', tasks);
  await app.evaluate('renderApprovals()');
  assert.equal(field().value, '');
  assert.equal(app.document.querySelector('#approvalList [data-approve]').dataset.approve, 'new');
});

test('reassigning a rerun retires the previous gate without granting write access', async t => {
  const app = await loadApp();
  t.after(app.close);
  const { runs, tasks } = rerunPair('i', [{ userIds: [1] }, { roles: ['maintainer'], userIds: [3] }]);
  app.router.get('/api/runs', runs).get('/api/tasks', tasks);
  serveApprovalDetails(app, runs);
  app.evaluate(`
    state.authRequired=true;
    state.currentUser={id:1};
    state.projectFilter='project-1';
    state.data.projects=[{id:'project-1',ownerId:1,members:[{userId:2,role:'maintainer'},{userId:3,role:'viewer'}]}];
    state.data.users=[{id:3,loginName:'reader'}];
  `);
  const badge = app.document.getElementById('approvalNavBadge');
  const list = app.document.getElementById('approvalList');
  await app.evaluate('preloadApprovalBadge()');
  assert.equal(badge.hidden, true, 'the previous approver has no current gate');
  app.evaluate('state.currentUser={id:2}');
  await app.evaluate('renderApprovals(true)');
  assert.equal(badge.textContent, '1');
  assert.equal(list.querySelector('[data-approve]').dataset.approve, 'new');
  assert.match(list.textContent, /项目维护者、reader/);
  app.evaluate('state.currentUser={id:3}');
  await app.evaluate('renderApprovals(true)');
  assert.equal(badge.hidden, true, 'being named as an approver does not grant project write permission');
  assert.equal(badge.textContent, '');
  assert.equal(list.querySelector('[data-approve],[data-reject],[data-ap-select]'), null);
});

test('a child gate uses the nearest linked issue, even before its parent details arrive', async t => {
  const app = await loadApp();
  t.after(app.close);
  const result = app.evaluate(`(() => {
    state.data.projects[0].key='QA';
    state.data.issues=[{id:'i',projectId:'project-1',number:64,title:'联动 <验收>'}];
    state.data.tasks=[{runId:'root',issueId:'i'}];
    const child={id:'child',status:'waiting',executionContext:{projectId:'project-1',parentRunId:'middle'},nodes:{gate:{status:'waiting_approval'}}};
    const middle={id:'middle',executionContext:{projectId:'project-1',parentRunId:'root'}};
    state.data.runs=[child,middle];
    state.projectFilter='project-1';
    const visible=approvalItems().some(run=>run.id==='child');
    const html=approvalCardHTML(child), linked=issueIdForRun('child');
    middle.executionContext.parentRunId='child';
    const cycle=issueIdForRun('child');
    child.executionContext.issueId='direct';
    return {html,visible,linked,cycle,direct:issueIdForRun('child'),taskOnly:issueIdForRun('root')};
  })()`);
  assert.equal(result.linked, 'i');
  assert.equal(result.visible, true, 'project scope must include a child linked to an issue in the same project');
  assert.match(result.html, /data-open-issue="i"/);
  assert.match(result.html, /QA-64/);
  assert.match(result.html, /联动 &lt;验收&gt;/);
  const card = app.document.createElement('div');
  card.innerHTML = result.html;
  assert.equal(card.querySelector('.ap-head b').textContent, '联动 <验收>');
  assert.equal(card.querySelector('验收'), null);
  assert.equal(result.cycle, null);
  assert.equal(result.direct, 'direct');
  assert.equal(result.taskOnly, 'i');
});

test('a child without a project keeps its issue link but never borrows the list title', async t => {
  for (const [lang, expected] of [['zh', '待确认'], ['en', 'Awaiting confirmation']]) {
    const app = await loadApp({lang});
    t.after(app.close);
    const result = app.evaluate(`(() => {
      state.data.projects[0].key='QA';
      state.data.issues=[{id:'title-issue',projectId:'project-1',number:64,title:'联动 <验收>'}];
      state.data.tasks=[{runId:'title-root',issueId:'title-issue'}];
      const child={id:'title-child',status:'waiting',executionContext:{parentRunId:'title-middle'},nodes:{gate:{status:'waiting_approval'}}};
      const middle={id:'title-middle',executionContext:{parentRunId:'title-root'}};
      state.data.runs=[child,middle];
      state.projectFilter='project-1';
      return {html:approvalCardHTML(child),linked:issueIdForRun(child.id)};
    })()`);
    const card = app.document.createElement('div');
    card.innerHTML = result.html;
    assert.equal(result.linked, 'title-issue');
    assert.equal(card.querySelector('[data-open-issue]').dataset.openIssue, 'title-issue');
    assert.match(result.html, /QA-64/);
    assert.equal(card.querySelector('.ap-head b').textContent, expected);
    assert.doesNotMatch(result.html, /联动|&lt;验收&gt;/);
  }
});

test('only a later dispatch of the same LOOP retires earlier gates, including child gates', async t => {
  const app = await loadApp();
  t.after(app.close);
  app.evaluate(`
    state.projectFilter='project-1';
    state.data.issues=[{id:'i',projectId:'project-1',number:64,title:'同一需求'}];
    const task=(runId,workflowId,day,dispatchMode='primary')=>({runId,issueId:'i',workflowId,dispatchMode,createdAt:'2026-12-0'+day+'T00:00:00Z'});
    state.data.tasks=[task('old','dev',1),task('new','dev',2,'rerun'),task('ui','ui',3)];
    const gate=(id,parentRunId='')=>({id,status:'waiting',updatedAt:'2026-12-04T00:00:00Z',executionContext:{projectId:'project-1',parentRunId},
      workflowSnapshot:{id:'wf',nodes:[{id:'gate',type:'approval',name:'人工验收'}]},
      nodes:{gate:{status:'waiting_approval',attempt:1}}});
    state.data.runs=[{...gate('old'),status:'running'}, {...gate('child','old'),updatedAt:'2026-12-04T00:00:00Z'},
      gate('ui'),gate('new'),gate('sibling','new'),{...gate('paused'),pauseRequested:true,nodes:{}}];
    state.data.runs.push({...gate('ui'), nodes:{gate:{status:'waiting_approval',attempt:0}}});
    approvalSelection().add(approvalKey('child','gate'));
  `);
  serveApprovalDetails(app, app.evaluate('state.data.runs'));
  await app.evaluate('renderApprovals(true)');
  const list = app.document.getElementById('approvalList');
  const count = app.document.getElementById('approvalNavBadge');
  assert.equal(count.textContent, '4', 'history and superseded attempts are not pending decisions');
  const history = list.querySelector('details.ap-history');
  assert.ok(history && !history.open);
  assert.ok(history.querySelector('[data-open-logs="child"]'));
  assert.equal(history.querySelector('[data-ap-select],[data-approve],[data-reject],[data-retry-node]'), null);
  assert.deepEqual([...list.querySelectorAll('[data-approve]')].map(b => b.dataset.approve).sort(), ['new','sibling','ui']);
  assert.match(list.textContent, /已暂停/);
  assert.equal(app.evaluate('approvalSelection().size'), 0);
  list.querySelector('[data-ap-select="ui"]').click();
  app.evaluate(`state.data.runs.find(r=>r.id==='ui').nodes.gate={status:'waiting_approval',attempt:2};
    state.data.runs.find(r=>r.id==='new').status='succeeded'`);
  serveApprovalDetails(app, app.evaluate('state.data.runs'));
  await app.evaluate('renderApprovals(true)');
  assert.equal(count.textContent, '3');
  assert.ok(list.querySelector('details.ap-history [data-open-logs="child"]'), 'a completed rerun still supersedes the old gate');
  assert.equal(list.querySelector('[data-ap-select="ui"]').checked, false, 'selection does not transfer to a new attempt');
});

test('the gate trace shows who acted even when the operator differs from the owner', async t => {
  const app = await loadApp();
  t.after(app.close);
  const render = (name, id) => app.evaluate(`(() => {
    state.data.users=[{id:7,loginName:'owner'},{id:8,loginName:'reviewer',chineseName:'验收 <A>'}];
    return telemetryItemHTML({category:'verification',name:${JSON.stringify(name)},actorUserId:${id},
      nodeId:'gate',timestamp:'2026-10-01T00:00:00Z',message:'decision'});
  })()`);
  for (const name of ['gate.approved','gate.rejected']) {
    assert.match(render(name, 8), /reviewer\(验收 &lt;A&gt;\)/);
    assert.match(render(name, 9), /#9/);
    assert.doesNotMatch(render(name, undefined), /reviewer|owner|操作人/);
  }
});
