import test from 'node:test';
import assert from 'node:assert/strict';
import { loadApp, settle } from '../lib/load-app.mjs';

test('product acceptance rejection requires a typed reason', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  app.evaluate(`
    state.data.runs=[{id:'acceptance-run',status:'waiting',
      workflowSnapshot:{nodes:[{id:'acceptance',type:'approval',requireRejectReason:true}]}}];
    globalThis.rejection=null;globalThis.promptOptions=null;
    afPrompt=async options=>{globalThis.promptOptions=options;return '  ';};
  `);
  const invoke = `rejectRun('acceptance-run','acceptance',
    {closest:()=>null,hasAttribute:()=>false,dataset:{target:'development',targetName:'开发'}},
    body=>{globalThis.rejection=body})`;
  await app.evaluate(invoke);
  assert.equal(app.evaluate('rejection'), null);
  assert.equal(app.evaluate('promptOptions.defaultValue'), '');
  assert.equal(app.evaluate('promptOptions.multiline'), true);
  app.evaluate(`afPrompt=async()=> '保存后列表没有刷新';`);
  await app.evaluate(invoke);
  assert.equal(app.evaluate('rejection.targetId'), 'development');
  assert.match(app.evaluate('rejection.reason'), /保存后列表没有刷新/);
});

test('manual approvals show configured review items without workflow boilerplate', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const run = {executionContext:{clarificationInput:{status:'missing'}}, workflowSnapshot:{name:'交付 LOOP'}};
  for (const [prompt, expected] of [
    ['- 功能范围与业务规则\n- 原型的关键操作与反馈', ['功能范围与业务规则', '原型的关键操作与反馈']],
    ['1. 字段语义与默认值\r\n2. 索引和约束', ['字段语义与默认值', '索引和约束']],
    ['正常、边界和异常覆盖\n\n前置条件、步骤和预期', ['正常、边界和异常覆盖', '前置条件、步骤和预期']],
    ['核对旧流程的交付物', ['核对旧流程的交付物']],
    ['- <img src=x onerror=alert(1)>', ['<img src=x onerror=alert(1)>']],
  ]) {
    const root = app.document.createElement('div');
    root.innerHTML = app.evaluate(`approvalQuestionHTML({},${JSON.stringify(run)},${JSON.stringify({type:'approval',taskPrompt:prompt})})`);
    assert.deepEqual([...root.querySelectorAll('li')].map(item=>item.textContent), expected);
    assert.doesNotMatch(root.textContent, /为什么需要人工确认|交付 LOOP|澄清结论/);
    assert.equal(root.querySelector('img'), null);
  }
  const gate = {gateResult:{actionRequired:'确认本次范围变更',summary:'存在待决问题',findings:[{title:'是否包含历史数据？'}]}};
  const html = app.evaluate(`approvalQuestionHTML(${JSON.stringify(gate)},${JSON.stringify(run)},{type:'approval',taskPrompt:'常规清单'})`);
  assert.match(html, /确认本次范围变更/);
  assert.match(html, /存在待决问题/);
  assert.match(html, /是否包含历史数据？/);
  assert.doesNotMatch(html, /常规清单|澄清结论/);
  assert.match(app.evaluate(`approvalQuestionHTML({},null,{type:'approval'})`), /请核对交付物和依据/);
});

test('approval helpers explain gates, failures, pauses, and contextual payloads', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const result = app.evaluate(`
    (() => {
      const run={id:'approval-run',status:'waiting',workflowId:'flow-1',pauseRequested:false,
        workflowSnapshot:{id:'flow-1',name:'交付 LOOP',version:1,revision:1,nodes:[
          {id:'build',name:'构建',type:'script'},
          {id:'review',name:'人工验收',type:'approval',rejectTo:'build',taskPrompt:'检查测试结果'},
          {id:'ship',name:'发布',type:'agent'}],
          edges:[{source:'build',target:'review'},{source:'review',target:'ship'}]},
        nodes:{build:{status:'succeeded'},review:{status:'waiting_approval',gateResult:{decision:'human',actionRequired:'检查截图',
          reason:'视觉差异',summary:'需要确认',findings:[{title:'按钮颜色',evidence:'截图 1'}]}}}};
      state.data.runs=[run];state.activeRun=run;
      return {
        waiting:waitingNodeId(run),
        reason:approvalWaitReason(run,'review'),
        sections:humanGateSectionsHTML(run.nodes.review,run,run.workflowSnapshot.nodes[1]),
        buttons:waitingActionButtons(run.id,'review',run.nodes.review,run.workflowSnapshot.nodes[1],run.workflowSnapshot.nodes),
        context:withHumanContext({nodeId:'review',reason:'人工确认',context:'请保留日志'}),
        paused:pausedRunPanelHTML({...run,pauseRequested:true,nodes:{review:{status:'waiting_approval',activity:'用户暂停'}}}),
        recovery:failedNodeRecoveryCalloutHTML(run.id,{id:'build',name:'构建',type:'script'},{error:'exit 1'}),
        agentRecovery:failedNodeRecoveryCalloutHTML(run.id,{id:'ship',name:'发布',type:'agent'},
          {error:'CodeBuddy API Key invalid',gateResult:{decision:'pass',summary:'已实现',findings:[{title:'校验',evidence:'失败'}]}}),
        callout:approvalCalloutHTML(run.workflowSnapshot.nodes[1],run.nodes.review,run.workflowSnapshot.nodes),
        retryPanel:failedResumePanelHTML({...run,status:'failed',nodes:{build:{status:'failed'}},
          workflowSnapshot:{...run.workflowSnapshot,nodes:[{id:'build',name:'构建',type:'script'}]}}),
        pausedNodes:pausedWorkflowNodes({...run,pauseRequested:true,nodes:{review:{status:'waiting_approval',activity:'用户暂停'}}}).map(n=>n.id),
        refresh:refreshRunSOPButtonHTML({...run,status:'waiting'})
      };
    })()
  `);
  assert.equal(result.waiting, 'review');
  assert.match(result.reason, /「构建」已完成/);
  assert.match(result.reason, /确认后继续「发布」/);
  assert.match(result.sections, /检查截图|视觉差异|按钮颜色|截图 1/);
  assert.match(result.buttons, /退回上游「构建」/);
  assert.match(result.context.reason, /人工补充上下文/);
  assert.match(result.paused, /运行已暂停/);
  assert.doesNotMatch(result.recovery, /data-pass-node|data-approve/);
  assert.match(result.recovery, /重试当前节点/);
  assert.match(result.agentRecovery, /重试当前节点/);
  assert.match(result.agentRecovery, /去配置 CodeBuddy API Key/);
  assert.match(result.callout, /等待人工确认/);
  assert.match(result.retryPanel, /重试失败节点/);
  assert.equal(JSON.stringify(result.pausedNodes), JSON.stringify(['review']));
});

test('paused scripts can only be skipped from advanced recovery and still require a usable route', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const run = {
    id: 'paused-script', status: 'waiting', pauseRequested: true,
    workflowSnapshot: {
      nodes: [{id:'route', name:'Route', type:'script'}, {id:'next', name:'Next', type:'script'}],
      edges: [{source:'route', target:'next', condition:{type:'route', values:['next']}}],
    },
    nodes: {route:{status:'waiting_approval', activity:'用户暂停'}},
  };
  for (const [edges, canPass] of [[run.workflowSnapshot.edges, false], [[], true]]) {
    const paused = {...run, workflowSnapshot:{...run.workflowSnapshot, edges}};
    const panel = app.document.createElement('div');
    panel.innerHTML = app.evaluate(`pausedRunPanelHTML(${JSON.stringify(paused)})`);
    assert.ok(panel.querySelector('[data-resume-paused]'));
    assert.equal(panel.querySelector('[data-pass-node]'), null);
    panel.innerHTML = app.evaluate(`pausedRunPanelHTML(${JSON.stringify(paused)},{advanced:true})`);
    const advanced = panel.querySelector('.run-advanced-recovery');
    assert.equal(Boolean(advanced?.querySelector('[data-pass-node]')), canPass);
    if (advanced) assert.equal(advanced.open, false);
  }
});

test('technical waits are not approvable and show diagnostics with the correct recovery path', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const run = {
    id: 'run-technical', status:'waiting', workflowId:'flow-1',
    workflowSnapshot:{ id:'flow-1', nodes:[{id:'review',type:'agent',name:'评审节点'}] },
    nodes:{review:{nodeId:'review',status:'waiting_approval',error:'未收到 submit_gate_result，恢复 CLI session 后仍未提交'}},
  };
  app.evaluate(`state.data.runs=[${JSON.stringify(run)}];state.activeRun=state.data.runs[0]`);
  const output = app.document.createElement('div');
  output.innerHTML = app.evaluate(`humanDecisionPanelHTML('run-technical','review',state.activeRun.nodes.review,
    state.activeRun.workflowSnapshot.nodes[0],state.activeRun.workflowSnapshot.nodes,state.activeRun)`);
  assert.match(output.querySelector('.callout-content').textContent, /退出前没有提交可验证的节点结果/);
  assert.doesNotMatch(output.querySelector('.callout-content').textContent, /submit_gate_result/);
  assert.match(output.querySelector('details pre').textContent, /submit_gate_result/);
  assert.equal(output.querySelector('[data-approve]'), null);
  assert.ok(output.querySelector('[data-retry-node="run-technical"]'));
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'), false);
  await app.evaluate(`approveRun('run-technical','review')`);
  assert.equal(app.router.calls.some(c=>c.path==='/api/runs/run-technical/approve'), false);

  app.evaluate(`Object.assign(state.activeRun.nodes.review,{recoveryState:'retry_decision_required',error:'Worker stopped'});`);
  output.innerHTML = app.evaluate(`humanDecisionPanelHTML('run-technical','review',state.activeRun.nodes.review,
    state.activeRun.workflowSnapshot.nodes[0],state.activeRun.workflowSnapshot.nodes,state.activeRun)`);
  assert.ok(output.querySelector('[data-decline-retry]'));
  assert.equal(output.querySelector('[data-approve]'), null);
  await app.evaluate(`approveRun('run-technical','review')`);
  assert.equal(app.router.calls.some(c=>c.path==='/api/runs/run-technical/approve'), false);

  app.evaluate(`Object.assign(state.activeRun.nodes.review,{recoveryState:'none',error:'Please confirm even if the notes mention max turns'});`);
  assert.equal(app.evaluate('approvalSelectable(state.activeRun)'), true);

  app.evaluate(`state.activeRun.status='failed';state.activeRun.nodes.review={
    nodeId:'review',status:'failed',error:'repository example: origin differs from the frozen clone URL'}`);
  output.innerHTML = app.evaluate('failedResumePanelHTML(state.activeRun)');
  assert.match(output.querySelector('.callout-content').textContent,/原运行重试.*沿用发起时保存的仓库/);
  assert.ok(output.querySelector('[data-run-recovery-new].primary'));
  assert.ok(output.querySelector('[data-retry-node].ghost'));
  assert.match(output.querySelector('details pre').textContent,/origin differs from the frozen clone URL/);
});

test('approval list sends context and removes the approved run after refreshing', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const run = {
    id: 'approval-run', updatedAt:'2026-10-20T10:00:00Z', projectId: 'project-1', status: 'waiting', workflowId: 'flow-approval', createdAt: '2026-10-20T10:00:00Z',
    executionContext: { responsibleUserId: 7, projectId: 'project-1' },
    workflowSnapshot: {
      id: 'flow-approval', name: '交付 LOOP', version: 1, revision: 1,
      nodes: [{ id: 'review', name: '验收', type: 'approval', taskPrompt: '确认结果' }], edges: [],
    },
    nodes: { review: { status: 'waiting_approval' } },
    artifacts: [
      { id: 'prd', nodeId: 'review', name: 'product', path: 'product/PRD.md' },
      { id: 'ui', nodeId: 'review', name: 'prototype', path: 'prototype/index.html' },
    ],
    artifactCount: 2,
  };
  app.router.get('/api/runs/approval-run', run);
  app.router.post('/api/runs/approval-run/approve', { ok: true });
  app.router.get('/api/runs', [{ ...run, status: 'running', nodes:{review:{status:'succeeded'}} }]);
  app.router.get('/api/tasks', []);
  app.router.get('/api/issues', []);
  app.router.post('/api/runs/approval-run/retry', { ...run, status: 'running' });
  app.router.post('/api/runs/approval-run/resume', { ...run, status: 'running' });
  app.router.post('/api/runs/approval-run/pause', { ok: true });
  app.evaluate(`
    state.currentUser={id:7,loginName:'reviewer'};
    state.data.runs=${JSON.stringify([run])};
    state.data.tasks=[];state.data.issues=[];
  `);
  await app.evaluate(`renderApprovals(true)`);
  const card = app.document.querySelector('#approvalList .ap-card');
  assert.equal(card.querySelector('.ap-head b').textContent, '验收');
  assert.match(card.textContent, /待确认事项/);
  assert.equal(card.querySelector('.approval-question li').textContent, '确认结果');
  assert.equal(card.querySelector('[data-review-artifact="prd"] span').textContent, 'product');
  assert.equal(card.querySelector('[data-review-artifact="ui"] span').textContent, 'prototype');

  const draft = card.querySelector('[data-human-context]');
  draft.value = '验收通过，保留截图';
  draft.focus();
  draft.setSelectionRange(2, 4, 'forward');

  await app.evaluate('renderApprovals(true)');
  const refreshed = app.document.querySelector('#approvalList .ap-card');
  const refreshedDraft = refreshed.querySelector('[data-human-context]');
  assert.equal(refreshedDraft.value, '验收通过，保留截图');
  assert.equal(app.document.activeElement, refreshedDraft);
  assert.equal(refreshedDraft.selectionStart, 2);
  assert.equal(refreshedDraft.selectionEnd, 4);
  refreshed.querySelector('[data-approve]').click();
  await settle(6);
  const call = app.router.calls.find(c => c.path === '/api/runs/approval-run/approve');
  assert.equal(call.method, 'POST');
  assert.equal(call.body.context, '验收通过，保留截图');
  assert.equal(app.document.querySelector('#approvalList .ap-card'), null);
  assert.match(app.document.querySelector('#approvalList').textContent, /没有需要你拍板的需求/);

  app.evaluate(`
    state.data.runs=[${JSON.stringify(run)}];
    state.activeRun=state.data.runs[0];
    const root=document.createElement('div');root.className='human-decision';
    root.innerHTML='<textarea data-human-context>补充测试日志</textarea><button id="retry-source"></button>';
    document.body.append(root);
  `);
  await app.evaluate(`retryWaitingNode('approval-run','review',document.querySelector('#retry-source'))`);
  assert.equal(app.router.calls.find(c => c.path === '/api/runs/approval-run/retry').body.context, '补充测试日志');
  await app.evaluate(`resumePausedRun('approval-run',document.querySelector('#retry-source'))`);
  assert.equal(app.router.calls.find(c => c.path === '/api/runs/approval-run/resume').body.context, '补充测试日志');
  const patched = app.evaluate(`patchCachedRun('approval-run',{pauseRequested:true});state.activeRun.pauseRequested`);
  assert.equal(patched, true);
  app.evaluate(`window.__pauseRun=pauseRun('approval-run')`);
  await settle(2);
  app.document.querySelector('#confirmOkBtn').click();
  await app.evaluate(`window.__pauseRun`);
  assert.ok(app.router.calls.some(c => c.method === 'POST' && c.path === '/api/runs/approval-run/pause'));
});

test('approval titles require visible matching projects even with legacy cached names', async (t) => {
  for (const lang of ['zh', 'en']) {
    const app = await loadApp({lang});
    t.after(app.close);
    const node = {id:'title-node',name:'打开需求',type:'approval'};
    const context = {projectId:'title-project',issueId:'title-issue'};
    const source = {status:'available',kind:'issue',id:'title-issue',projectId:'title-project',title:'需求管理'};
    const base = {id:'title-run',status:'waiting',executionContext:context,
      workflowSnapshot:{id:'title-flow',name:'合成流程',nodes:[node]},nodes:{'title-node':{status:'waiting_approval'}}};
    const cached = [{id:'title-issue',projectId:'title-project',title:'旧缓存'}];
    const cases = [
      [{sourceTarget:{...source,kind:'conversation',id:'title-chat',title:'会话原名'},issueTarget:source}, [], '需求管理.打开需求'],
      [{sourceTarget:source}, cached, '需求管理.打开需求'],
      [{sourceTarget:source,approvalOnly:true}, cached, '打开需求'],
      [{sourceTarget:source,issueTarget:source,approvalOnly:true}, cached, '打开需求'],
      [{sourceTarget:{status:'unavailable'}}, cached, '打开需求'],
      [{sourceTarget:source,issueTarget:{status:'unavailable'}}, cached, '打开需求'],
      [{sourceTarget:source,executionContext:{issueId:'title-issue'}}, cached, '打开需求'],
      [{executionContext:{issueId:'title-issue'}}, cached, '打开需求'],
      [{sourceTarget:source,executionContext:{...context,projectId:'foreign'}}, cached, '打开需求'],
      [{}, [{...cached[0],projectId:'foreign'}], '打开需求'],
      [{}, cached, '旧缓存.打开需求'],
    ];
    const requests = app.router.calls.length;
    for (const [patch,issues,expected] of cases) {
      app.evaluate(`state.data.issues=${JSON.stringify(issues)};state.activeRun=${JSON.stringify({...base,...patch})};state.data.runs=[state.activeRun];
        document.querySelector('#approvalList').innerHTML=approvalCardHTML(state.activeRun)+approvalCalloutHTML(state.activeRun.workflowSnapshot.nodes[0],state.activeRun.nodes['title-node'],state.activeRun.workflowSnapshot.nodes,state.activeRun);`);
      const card = app.document.querySelector('#approvalList');
      assert.equal(card.querySelector('.ap-head b').textContent, expected, JSON.stringify({lang,patch}));
      assert.equal(card.querySelector('.callout-title').textContent, expected);
      assert.ok(card.querySelector('.callout-title').hasAttribute('data-i18n-skip'));
    }
    assert.equal(app.router.calls.length, requests, 'formatting must not request more data');
  }
});

test('skip reasons keep route labels verbatim while naming upstream nodes', async (t) => {
  const app = await loadApp();
  t.after(app.close);
  const texts = app.evaluate(`
    (() => {
      const wf={nodes:[{id:'classify',name:'Classify'},{id:'small',name:'Small branch'},{id:'large',name:'Large branch'},
        {id:'classification',name:'Another node'},{id:'size',name:'Size node'}]};
      const numeric={nodes:[{id:'0',name:'零点节点'},{id:'small',name:'Small branch'}]};
      const punctuation={nodes:[...numeric.nodes,{id:'build；check',name:'Build Check'}]};
      const nestedGraph={nodes:[{id:'a',name:'First'},{id:'b',name:'Second'},{id:'a 已跳过（b',name:'Unrelated'}],
        edges:[{source:'a',target:'join'},{source:'b',target:'a'}]};
      const joinedReason='a 已跳过；b 已跳过';
      const ambiguousRoute='a 路由 [small] 未选择此分支；b 路由 [large] 未选择此分支';
      const joinedGraph={nodes:[...nestedGraph.nodes,{id:'a 已跳过；b',name:'Combined'}],
        edges:[{source:'a',target:'join'},{source:'b',target:'join'},{source:'a 已跳过；b',target:'join'}]};
      const quotedArtifact='a 的产物 p 字段 /x 未匹配条件 "x 未匹配条件 true；b 路由 [y"；c 路由 [z] 未选择此分支';
      const quotedGraph={nodes:[...joinedGraph.nodes,{id:'c',name:'Third'}],
        edges:['a','b','c'].map(source=>({source,target:'join'}))};
      const join={id:'join',name:'Join'};
      return {
        route: skipReasonText({skipReason:'classify 路由 [small] 未选择此分支'},wf,{name:'Large branch'}),
        artifact: skipReasonText({skipReason:'classify 的产物 classification 字段 /size 未匹配条件 "small"'},wf,{name:'Large branch'}),
        plain: skipReasonText({skipReason:'classify 已跳过'},wf,{name:'Large branch'}),
        nested: skipReasonText({skipReason:'small 已跳过（classify 的产物 classification 字段 /size 未匹配条件 "small；large"）；large 已命中其他条件，未选择默认分支'},wf,{name:'Join'}),
        numeric: skipReasonText({skipReason:'0 路由 [small] 未选择此分支'},numeric,{name:'Small branch'}),
        graphNested: skipReasonText({skipReason:'a 已跳过（b 路由 [small] 未选择此分支）'},nestedGraph,join),
        ambiguousJoin: skipReasonText({skipReason:joinedReason},joinedGraph,join),
        ambiguousRoute: skipReasonText({skipReason:ambiguousRoute},joinedGraph,join),
        ambiguousQuotedArtifact: skipReasonText({skipReason:quotedArtifact},quotedGraph,join),
        overlappingMarkers: skipReasonText({skipReason:quotedArtifact.replace('x 未匹配条件 true','x 未匹配条件 未匹配条件 true')},quotedGraph,join),
        uniqueJoin: skipReasonText({skipReason:joinedReason},{...joinedGraph,edges:joinedGraph.edges.slice(0,2)},join),
        uniqueNested: skipReasonText({skipReason:'a 已跳过（b 路由 [small] 未选择此分支）'},
          {...nestedGraph,edges:[...nestedGraph.edges,{source:'a 已跳过（b',target:'join'}]},join),
        punctuationId: skipReasonText({skipReason:'build；check 已跳过'},punctuation,{name:'Join'}),
        punctuationPointer: skipReasonText({skipReason:'build；check 的产物 classification 字段 /field；0 已跳过 未匹配条件 true；0 已跳过'},punctuation,{name:'Join'}),
      };
    })()
  `);
  // The upstream node keeps its display name; the reported route label does not.
  assert.equal(texts.route, '上游Classify 路由 [small] 未选择此分支，因此跳过 Large branch');
  assert.equal(texts.artifact, '上游Classify 的产物 classification 字段 /size 未匹配条件 "small"，因此跳过 Large branch');
  assert.equal(texts.plain, '上游Classify 已跳过，因此跳过 Large branch');
  assert.equal(texts.nested, '上游Small branch 已跳过（Classify 的产物 classification 字段 /size 未匹配条件 "small；large"）；Large branch 已命中其他条件，未选择默认分支，因此跳过 Join');
  // A numeric node id must not corrupt the protected route label.
  assert.equal(texts.numeric, '上游零点节点 路由 [small] 未选择此分支，因此跳过 Small branch');
  assert.equal(texts.graphNested, '上游First 已跳过（Second 路由 [small] 未选择此分支），因此跳过 Join');
  assert.equal(texts.ambiguousJoin, 'a 已跳过；b 已跳过');
  assert.equal(texts.ambiguousRoute, 'a 路由 [small] 未选择此分支；b 路由 [large] 未选择此分支');
  assert.equal(texts.ambiguousQuotedArtifact, 'a 的产物 p 字段 /x 未匹配条件 "x 未匹配条件 true；b 路由 [y"；c 路由 [z] 未选择此分支');
  assert.equal(texts.overlappingMarkers, 'a 的产物 p 字段 /x 未匹配条件 "x 未匹配条件 未匹配条件 true；b 路由 [y"；c 路由 [z] 未选择此分支');
  assert.equal(texts.uniqueJoin, '上游First 已跳过；Second 已跳过，因此跳过 Join');
  assert.equal(texts.uniqueNested, texts.graphNested);
  assert.equal(texts.punctuationId, '上游Build Check 已跳过，因此跳过 Join');
  assert.equal(texts.punctuationPointer, '上游Build Check 的产物 classification 字段 /field；0 已跳过 未匹配条件 true；零点节点 已跳过，因此跳过 Join');
});

test('history refreshes independently and never offers a second decision', async t=>{
  const app=await loadApp();t.after(app.close);
  const rows=[{node:'审核',workflow:'交付',attempt:2,note:'<img src=x>',result:'gate.approved',timestamp:'2026-12-01T01:00:00Z'},
    {node:'审核',workflow:'交付',attempt:1,note:'需修改',result:'gate.rejected',timestamp:'2026-11-30T01:00:00Z'}];
  app.router.get('/api/approvals/history',rows);
  await app.evaluate("selectApprovalView('history')");
  const host=app.document.querySelector('#approvalHistory');
  assert.match(host.textContent,/已通过.*第 2 轮.*已退回.*第 1 轮/s);
  assert.deepEqual([...host.querySelectorAll('button')].map(b=>b.textContent),['查看','查看']);
  assert.equal(host.querySelector('[data-approve],[data-reject],input,img'),null);
  app.router.get('/api/approvals/history',[]);
  await app.evaluate('renderApprovals(false)');
  assert.match(host.textContent,/暂无审批历史/);
  app.evaluate('api=async()=>{throw Error("offline")}');
  await app.evaluate('renderApprovals(false)');
  assert.match(host.textContent,/加载失败/);
});

test('a waiting agent with only a failure reason explains it before the decision buttons', async t => {
  const app = await loadApp();
  t.after(app.close);
  const html = app.evaluate(`(() => {
    const node={id:'check',type:'agent'}, nr={status:'waiting_approval',recoveryState:'none',error:'步骤 <校验> 未通过'};
    return humanDecisionPanelHTML('r','check',nr,node,[node],{id:'r',status:'waiting',nodes:{check:nr}});
  })()`);
  assert.match(html.slice(0, html.indexOf('data-approve')), /步骤 &lt;校验&gt; 未通过/);
  assert.equal(html.split('步骤 &lt;校验&gt; 未通过').length, 2);
  assert.doesNotMatch(html, /请核对交付物和依据/);
  const cause = app.evaluate(`(() => {
    const node={id:'check',type:'agent'}, nr={status:'waiting_approval',error:'exit status 1'};
    const bare=approvalFailureReason(nr,node);
    const long={...nr,error:'🔍'.repeat(241)};
    return {bare,excerpt:approvalFailureReason(long,node),detail:humanGateSectionsHTML(long,node)};
  })()`);
  assert.match(cause.bare, /exit status 1.*Worker/);
  assert.equal(cause.excerpt, '🔍'.repeat(240)+'…');
  assert.ok(cause.detail.includes('🔍'.repeat(241)));
});
