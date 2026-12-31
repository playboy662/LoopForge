const fs = require('node:fs');
const vm = require('node:vm');
const assert = require('node:assert/strict');
const bundle = fs.readFileSync(process.argv[2], 'utf8');
function source(name) {
  const match = new RegExp('^(?:async )?function ' + name + '\\(', 'm').exec(bundle);
  assert(match, name);
  const tail = bundle.slice(match.index);
  const next = /\n(?:async )?function |\n(?:let|const) [A-Za-z]/.exec(tail);
  return next ? tail.slice(0, next.index) : tail;
}
const escapeHTML = value => String(value ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const context = vm.createContext({
  state: {data: {issues: [{id:'i', projectId:'p', title:'字典管理'}]}},
  issueSnapshotIssued: 0, issueSnapshotApplied: 0, approvalSnapshotApplied: 0,
  issueDetailRequest: 0, issueClarifyJobs: new Map(), URL,
  location: {href:'https://example.test/?issueId=i'}, history: {replaceState(){}},
  $: () => ({classList:{remove(){}},setAttribute(){}}), toast: () => {},
  lfT: zh => zh, escapeHTML,
  runRecoveryKind: () => '', humanContextFieldHTML: () => '', isScriptWorkflowNode: () => false,
  waitingActionButtons: () => '<button data-approve>批准</button>', nodeDecisionBlock: () => '',
  approvalActionScopeHTML: () => '<p>操作风险说明</p>', runReadOnlyHTML: () => '',
  turnsExhausted: () => false, configuredReviewHTML: () => '',
  approvalQuestionHTML: () => '<p>业务确认问题</p>', approvalReviewLinksHTML: () => '', humanGateSectionsHTML: () => '',
});
vm.runInContext(fs.readFileSync('app/approval-title.js', 'utf8'), context);
for (const name of ['runIssueLink','issueIdForRun','issueClarifying','closeIssueDrawer',
  'issueSnapshotTicket','applyApprovalSnapshot','applyIssueSnapshot',
  'approvalDisplayTitle','approvalCalloutHTML']) vm.runInContext(source(name), context);
const format = context.LoopForgeApprovalTitles.format;
for (const [issue, node, fallback, expected] of [
  ['字典管理','测试用例审核','流程','字典管理.测试用例审核'],
  [' 字典管理 ',' 独立编写测试用例 ','流程','字典管理.独立编写测试用例'],
  ['','测试用例审核','流程','测试用例审核'], ['字典管理','','流程','字典管理'],
  ['','','流程','流程'], [null,undefined,'待确认','待确认'],
  ['字典管理','字典管理.测试用例审核','','字典管理.测试用例审核'],
  ['字典管理.测试用例审核','测试用例审核','','字典管理.测试用例审核'],
  ['同名','同名','','同名'],
]) assert.equal(format(issue,node,fallback), expected);
const run = {id:'r', executionContext:{issueId:'i', projectId:'p'}, workflowSnapshot:{id:'wf', name:'测试流程'}};
const formal = {id:'approval', name:'测试用例审核', type:'approval'};
const temporary = {id:'testplan', name:'独立编写测试用例', type:'agent'};
assert.equal(context.approvalDisplayTitle(run, formal), '字典管理.测试用例审核');
assert.equal(context.approvalDisplayTitle(run, temporary), '字典管理.独立编写测试用例');
const before = JSON.stringify(run);
for (const node of [formal, temporary]) {
  const html = context.approvalCalloutHTML(node,{gateResult:{decision:'human'}},[formal,temporary],run);
  assert.ok(html.includes('>'+context.approvalDisplayTitle(run,node)+'</b>'));
  assert.match(html,/待确认/);
  assert.match(html,/等待人工确认/);
  assert.match(html,/操作风险说明/);
}
assert.equal(JSON.stringify(run),before,'formatting must not mutate run records');
context.configuredReviewHTML=()=>'<section data-workflow-review>原件核对</section>';
assert.match(context.approvalCalloutHTML(formal,{},[formal],run),/>字典管理\.测试用例审核<\/b><section data-workflow-review>/);
context.configuredReviewHTML=()=>'';
Object.assign(context, {
  waitingNodeId: r => Object.keys(r.nodes||{})[0],
  issueKeyFor: () => 'TESTA-2', canDecideRun: () => false,
  approvalSelectBoxHTML: () => '', humanDecisionPanelHTML: () => '',
  approvalOverdue: () => false, approvalKey: () => '', approvalSelectable: () => false,
  approvalStatusBadgeHTML: () => '<span>待确认</span>', approvalStepMetaHTML: () => '',
  waitingForText: () => '', refreshRunSOPButtonHTML: () => '', huiIcon: () => '',
  workflowStepDisplayName: (_workflow,node) => node?.name,
});
vm.runInContext(source('approvalCardHTML'), context);
for (const node of [formal,temporary]) {
  const card = context.approvalCardHTML({...run,nodes:{[node.id]:{}},workflowSnapshot:{...run.workflowSnapshot,nodes:[node]}});
  assert.ok(card.includes('>字典管理.'+node.name+'</b>'));
  assert.match(card,/待确认/);
}
assert.equal(context.approvalDisplayTitle({...run,executionContext:{projectId:'other',issueId:'i'}},formal),'测试用例审核');
assert.equal(context.approvalDisplayTitle({id:'r',workflowSnapshot:{id:'wf'}},{id:'internal',name:'internal'}),'待确认');
const fromSource = {...run,executionContext:{issueId:'hidden',projectId:'p'},sourceTarget:{status:'available',kind:'issue',id:'hidden',projectId:'p',title:'可见需求'}};
assert.equal(context.approvalDisplayTitle(fromSource,formal),'可见需求.测试用例审核');
for (const patch of [{status:'unavailable'},{kind:'conversation'},{id:'other'},{projectId:'other'}]) {
  assert.equal(context.approvalDisplayTitle({...fromSource,sourceTarget:{...fromSource.sourceTarget,...patch}},formal),'测试用例审核');
}

for (const title of ['字典管理','仓库管理']) {
  const linked={...run,sourceTarget:{status:'available',kind:'conversation',id:'chat',projectId:'p',title:title+' · 新需求'},issueTarget:{status:'available',kind:'issue',id:'i',projectId:'p',title}};
  context.state.data.issues=[];
  assert.equal(context.approvalDisplayTitle(linked,formal),title+'.测试用例审核','cold open must use the authorized linked requirement');
  context.state.data.issues=[{id:'i',projectId:'p',title:'失效缓存'}];
  assert.equal(context.approvalDisplayTitle(linked,temporary),title+'.独立编写测试用例');
  for (const patch of [{status:'unavailable'},{id:'other'},{projectId:'other'},{title:''}]) {
    assert.equal(context.approvalDisplayTitle({...linked,issueTarget:{...linked.issueTarget,...patch}},formal),'测试用例审核');
  }
}
context.state.data.issues=[{id:'i',projectId:'p',title:'字典管理'}];

// Exercise the real drawer close and snapshot application, not a cleared-cache mock.
context.state.drawerOpen=true;
context.state.selectedIssue='i';
context.state.issueDetailData={issue:{id:'i',projectId:'p',title:'旧抽屉名称'}};
context.closeIssueDrawer();
assert.equal(context.state.drawerOpen,false);
assert.equal(context.state.issueDetailData.issue.title,'旧抽屉名称','close intentionally retains detail state');
context.applyIssueSnapshot(context.issueSnapshotTicket(),{issues:[],runs:[],tasks:[]});
function expectTitles(item, expected) {
  assert.equal(context.approvalDisplayTitle(item,formal),expected);
  const card=context.approvalCardHTML({...item,nodes:{[formal.id]:{}},workflowSnapshot:{...item.workflowSnapshot,nodes:[formal]}});
  assert.ok(card.includes('>'+expected+'</b>'),card);
  assert.ok(context.approvalCalloutHTML(formal,{gateResult:{decision:'human'}},[formal],item).includes('>'+expected+'</b>'));
}
expectTitles({...run,sourceTarget:{status:'unavailable'}},'测试用例审核');
expectTitles({...run,approvalOnly:true},'测试用例审核');
expectTitles(run,'测试用例审核');
const visible={...run,sourceTarget:{status:'available',kind:'issue',id:'i',projectId:'p',title:'当前可见名称'}};
expectTitles(visible,'当前可见名称.测试用例审核');
context.applyIssueSnapshot(context.issueSnapshotTicket(),{issues:[{id:'i',projectId:'p',title:'刷新后的名称'}]});
expectTitles(run,'刷新后的名称.测试用例审核');
expectTitles(visible,'当前可见名称.测试用例审核');
expectTitles({...run,approvalOnly:true},'测试用例审核');
expectTitles({...run,sourceTarget:{status:'unavailable'}},'测试用例审核');
for (const patch of [{kind:'conversation'},{id:'other'},{projectId:'other'},{title:''}]) {
  expectTitles({...visible,sourceTarget:{...visible.sourceTarget,...patch}},'测试用例审核');
}
context.applyIssueSnapshot(context.issueSnapshotTicket(),{issues:[{id:'i',projectId:'other',title:'其他项目名称'}]});
expectTitles(run,'测试用例审核');
context.applyIssueSnapshot(context.issueSnapshotTicket(),{issues:[]});
expectTitles(run,'测试用例审核');
expectTitles({...visible,approvalOnly:true},'测试用例审核');
expectTitles({...visible,executionContext:{issueId:'i'}},'测试用例审核');
expectTitles({...visible,sourceTarget:{...visible.sourceTarget,title:'需求已改名'}},'需求已改名.测试用例审核');
context.applyIssueSnapshot(context.issueSnapshotTicket(),{issues:[{id:'i',projectId:'p',title:'字典管理'}]});
expectTitles({...run,executionContext:{issueId:'i'}},'测试用例审核');
context.state.data.issues[0].title = '<img src=x onerror="bad()">';
const longNode = {...temporary,name:'很长的名称'.repeat(80)+'<script>bad()</script>'};
const html = context.approvalCalloutHTML(longNode,{gateResult:{decision:'human'}},[],run);
assert.match(html,/&lt;img/); assert.match(html,/&lt;script&gt;/);
assert.ok(!html.includes('<img')); assert.ok(!html.includes('<script>'));
assert.ok(html.includes('很长的名称'.repeat(80)), 'retain the full title');

// History keeps the node recorded with the decision, never today's node map.
const host = {textContent:'', innerHTML:'', querySelectorAll:()=>[]};
context.$ = () => host;
context.approvalHistoryRequest = 0;
context.api = async () => [{issueTitle:'字典管理',node:'旧版用例审核',nodeId:'old',workflow:'历史流程',attempt:2,result:'gate.approved',timestamp:'2026-01-01',note:'原审批意见'}];
vm.runInContext(source('renderApprovalHistory'), context);
context.renderApprovalHistory().then(() => {
  assert.match(host.innerHTML,/字典管理.旧版用例审核/);
  assert.match(host.innerHTML,/原审批意见/);
  assert.match(host.innerHTML,/已通过/);
  console.log('approval titles: identity, parallel nodes, missing fields, escaping, long titles and history passed');
}).catch(error=>{console.error(error);process.exitCode=1});
