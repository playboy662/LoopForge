const assert = require('assert');
const fs = require('fs');
const vm = require('vm');

const src = fs.readFileSync(process.argv[2], 'utf8');
function slice(from, to) {
  const start = src.indexOf(from);
  assert.ok(start >= 0, `${from} not found`);
  const end = src.indexOf(to, start);
  assert.ok(end > start, `${to} not found after ${from}`);
  return src.slice(start, end);
}

const ctx = {
  escapeHTML: v => String(v ?? '').replace(/[&<>'"]/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[c])),
  issuePriorityLabel: v => ({ urgent: '紧急', high: '高', medium: '中', low: '低' }[v] || v),
  issueAssigneeName: i => i.name || '',
  issueKeyLabel: i => i.key,
};
vm.createContext(ctx);
vm.runInContext(slice('function issueStatusIcon(', 'function issueStatusText('), ctx);
vm.runInContext(slice('function issueKeyColumnWidth(', 'function issueTagTone('), ctx);

const tones = [
  [{ key: 'active', label: '编码实现' }, 'info', 'lamp'],
  [{ key: 'active', label: '排队中' }, 'info', 'clock'],
  [{ key: 'waiting', label: '方案设计' }, 'warn', 'user-hold'],
  [{ key: 'confirm', label: '待确认结论 · 82 分' }, 'warn', 'pending-review'],
  [{ key: 'clarifying', label: '待澄清' }, 'warn', 'user-hold'],
  [{ key: 'attention', label: '失败 · 编码实现' }, 'error', 'alert'],
  [{ key: 'attention', label: '已取消 · 方案设计' }, 'error', 'alert'],
  [{ key: 'closed', label: 'MR 已合入' }, 'success', 'check'],
  [{ key: 'closed', label: '交付闭环' }, 'success', 'check'],
  [{ key: 'closed', label: '已完成' }, 'success', 'check'],
  [{ key: 'closed', label: '已合入基线' }, 'success', 'check'],
  [{ key: 'closed', label: '已关闭' }, 'neutral', 'close'],
  [{ key: 'closed', label: 'MR 已关闭' }, 'neutral', 'close'],
  [{ key: 'closed', label: '工蜂已关闭' }, 'neutral', 'close'],
  [{ key: 'not_started', label: '等待执行' }, 'neutral', 'circle'],
  [undefined, 'neutral', 'circle'],
];
for (const [stage, tone, icon] of tones) {
  assert.deepStrictEqual({ ...ctx.issueStageTone(stage) }, { tone, icon }, `stage ${JSON.stringify(stage)}`);
}

const running = ctx.issueStageBadge({ key: 'active', label: '编码实现' });
assert.match(running, /^<span class="hui-badge" data-tone="info" data-stage-icon="lamp"><span class="hui-lamp"/);
assert.ok(!running.includes('data-icon='), 'running badge uses the breathing lamp instead of an icon');
const failed = ctx.issueStageBadge({ key: 'attention', label: '失败 · <b>x</b>' });
assert.ok(failed.includes('class="hui-badge" data-tone="error"'));
assert.ok(failed.includes('data-icon="alert"'));
assert.ok(failed.includes('<span class="hui-badge-label">失败 · &lt;b&gt;x&lt;/b&gt;</span>'), failed);

assert.ok(ctx.huiIcon('search').startsWith('<svg class="agent-icon harness-icon" data-icon="search" width="14" height="14"'));
assert.ok(ctx.huiIcon('edit', 'popover-icon').startsWith('<svg class="agent-icon harness-icon popover-icon" data-icon="edit"'));
assert.ok(ctx.huiIcon('x"><img>').includes('data-icon="x&quot;&gt;&lt;img&gt;"'));

for (const [pri, icon] of [['urgent', 'priority-bolt'], ['high', 'priority-high'], ['medium', 'priority-medium'], ['low', 'priority-low'], ['', 'priority-medium']]) {
  const html = ctx.issuePriorityMarkup(pri);
  assert.ok(html.includes(`class="issue-priority ${pri || 'medium'}"`), html);
  assert.ok(html.includes(`data-icon="${icon}"`), html);
}

// 责任人头像统一走平台头像组件（真实头像 + 首字回退），不再自绘姓氏。
ctx.userById = id => (Number(id) === 7 ? { id: 7, loginName: 'example-maintainer', chineseName: '示例用户' } : null);
ctx.userAvatarHTML = (user, spec = 100) => {
  const loginName = user && typeof user === 'object' ? user.loginName : String(user ?? '');
  const initial = ((user && user.chineseName) || loginName || '用')[0] || '访';
  return `<img class="user-avatar-img" src="/api/auth/photo/${Number(spec) || 100}/${encodeURIComponent(loginName)}.png" alt=""><span class="user-avatar-text">${ctx.escapeHTML(initial)}</span>`;
};
const ownerAvatar = ctx.issueOwnerAvatar({ assigneeUserId: 7, name: 'example-maintainer(示例用户)' });
assert.ok(ownerAvatar.includes('class="issue-assignee-avatar"'), ownerAvatar);
assert.ok(ownerAvatar.includes('user-avatar-img'), ownerAvatar);
assert.ok(ownerAvatar.includes('/api/auth/photo/48/example-maintainer.png'), ownerAvatar);
assert.ok(ownerAvatar.includes('>示</span>'), ownerAvatar);
assert.ok(ctx.issueOwnerAvatar({ assigneeUserId: 404 }).includes('hui-avatar is-empty'));
assert.ok(ctx.issueOwnerAvatar({ assigneeId: 'a1', assigneeType: 'agent' }).includes('hui-avatar is-agent'));
assert.ok(ctx.issueOwnerAvatar({ assigneeId: 'a1', assigneeType: 'agent' }).includes('data-icon="robot"'));
// 未指定责任人：只给文字，不画占位头像框。
assert.strictEqual(ctx.issueOwnerAvatar({}), '');

// 来源标记：区分工蜂 / TAPD / 平台新建，取值与来源筛选器一致。
ctx.metricsIssueSource = issue => String(issue?.source || issue?.externalRef?.source || '').toLowerCase();
for (const [issue, label, tone] of [
  [{ source: 'gongfeng' }, '工蜂', 'gongfeng'],
  [{ source: 'tapd' }, 'TAPD', 'tapd'],
  [{ source: 'local' }, '平台新建', 'local'],
  [{}, '平台新建', 'local'],
  [{ externalRef: { source: 'tapd' } }, 'TAPD', 'tapd'],
]) {
  assert.strictEqual(ctx.issueSourceLabel(issue), label, JSON.stringify(issue));
  const chip = ctx.issueSourceMarkup(issue);
  assert.ok(chip.includes(`class="issue-source-chip tone-${tone}"`), chip);
  assert.ok(chip.includes(`>${label}</span>`), chip);
}

assert.strictEqual(ctx.issueKeyColumnWidth([{ key: 'AF-36' }]), '76px');
assert.strictEqual(ctx.issueKeyColumnWidth([{ key: 'AF-1036' }]), '96px');
assert.strictEqual(ctx.issueKeyColumnWidth([{ key: '1010000000100012345' }]), '120px');
assert.strictEqual(ctx.issueKeyColumnWidth([{ key: '10100000001000123456789012' }]), '120px');

vm.runInContext(slice('function latestIssueTask(', 'function latestIssueRun('), ctx);
vm.runInContext(slice('async function dispatchIssue()', 'function defaultSOPForIssue('), ctx);
vm.runInContext(slice('function issueWorkflowOptions(', 'function openIssue('), ctx);

ctx.state = {data: {projects: [{id: 'p', workflowId: 'main'}]}};
ctx.defaultSOPForIssue = () => 'project-repair';
ctx.workflowDisplayName = workflow => workflow.name;
ctx.issueWithoutSOP = () => false;
ctx.lfT = zh => zh;
ctx.runnableWorkflowOptions = () => [
  {id: 'main', name: '主流程'}, {id: 'qa', name: '独立测试'},
  {id: 'project-repair', name: '项目修复'}, {id: 'issue-fix-production', name: '通用缺陷修复'},
  {id: 'old-review', name: '旧审核', tags: ['审核']},
];
const workflowOptions = ctx.issueWorkflowOptions({projectId: 'p', kind: 'issue', workflowId: 'qa'});
for (const id of ['main', 'qa', 'project-repair', 'issue-fix-production']) {
  assert.match(workflowOptions, new RegExp(`<option value="${id}" data-search="${id}" data-i18n-skip>`));
}
assert.match(workflowOptions, /<option value="old-review" data-search="old-review 审核" data-search-only="true" data-i18n-skip>旧审核<\/option>/);

{
  const full = {id:"generic-full-delivery",generic:true,name:"00 完整交付"};
  const project = {id:"p",workflowId:full.id};
  const env = vm.createContext({
    state:{data:{projects:[project],workflows:[full]}},projectPlaybook:()=>null,
    runnableWorkflowOptions:()=>env.state.data.workflows,escapeHTML: String,lfT:zh=>zh,workflowDisplayName:w=>w.name
  });
  for(const [from,to] of [
    ["function requiresDeliveryIssue(","function sopCardMenuItems("],["function issueWithoutSOP(","function openIssueInChatById("],
    ["function missingIssueWorkflows(","function issueSOPLabel("],["function isRequirementWorkItem(","function projectSOPBindings("],
    ["function defaultSOPForIssue(","function bindIssueTriggers("],["function issueWorkflowOptions(","function openIssue("],
  ]) vm.runInContext(slice(from,to),env);
  const issue={projectId:"p",kind:"issue"};
  assert.equal(env.defaultSOPForIssue(issue),full.id);
  assert.equal(env.defaultSOPForIssue({...issue,kind:"requirement"}),full.id);
  assert.equal(env.defaultSOPForIssue({...issue,kind:"requirement",sopMode:"none"}),"");
  const old={...issue,id:"old",workflowId:"issue-fix-production"};
  assert.equal(env.missingIssueWorkflows(old).length,1);
  assert.equal(env.defaultSOPForIssue(old),"");
  assert.equal(env.defaultSOPForIssue({...issue,workflowId:full.id}),full.id);
  assert.match(env.issueWorkflowOptions(old),/value="issue-fix-production" selected disabled data-i18n-skip/);
  assert.doesNotMatch(env.issueWorkflowOptions(issue),/issue-fix-production/);
  assert.equal(env.missingIssueWorkflows({...old,workflowId:"deleted"}).length,1);
  const testing={...full,id:full.id+"-testing",name:"04 测试与缺陷"};
  env.state.data.workflows.unshift(testing);
  assert.match(env.issueWorkflowOptions({...issue,kind:"requirement"}),/value="generic-full-delivery-testing" data-search="generic-full-delivery-testing" data-search-only="true" data-i18n-skip/);
  assert.equal(env.defaultSOPForIssue(issue),full.id);
  assert.equal(env.defaultSOPForIssue({...issue,kind:"requirement"}),full.id);
  const select={value:""};
  Object.assign(env,{$:selector=>selector==="#reqWorkflow"?select:null,currentProject:()=>project,window:{}});
  vm.runInContext(slice("function fillReqWorkflow(","function renderReqWorkflowPreview("),env);
  env.fillReqWorkflow(testing.id);
  assert.equal(select.value,testing.id);
  env.state.data.workflows=[full];
  env.fillReqWorkflow(testing.id);
  assert.equal(select.value,"","a removed stage must never switch to 00");
  env.state.data.workflows.push({id:"p-issue-fix"});
  assert.equal(env.defaultSOPForIssue(issue),"p-issue-fix");
  env.state.data.workflows=[{id:"issue-fix-production",generic:true}];
  assert.equal(env.defaultSOPForIssue(issue),"issue-fix-production");
  // An unrelated disabled template must not hide a missing binding or
  // change the normal source-default choice.
  project.workflowId="generic-backend-delivery";
  const fallback={id:"requirement-development-production",status:"published"};
  env.state.data.workflows=[fallback];
  const missing={id:"missing",projectId:"p",kind:"requirement",workflowId:project.workflowId};
  assert.equal(env.defaultSOPForIssue({...missing,id:"",workflowId:""}),fallback.id);
  assert.equal(env.missingIssueWorkflows(missing).length,1);
  env.state.data.workflows.push({...full,disabled:true});
  assert.equal(env.defaultSOPForIssue({...missing,id:"",workflowId:""}),fallback.id);
  assert.equal(env.missingIssueWorkflows(missing).length,1);
}

async function testDispatchUsesSelectedWorkflow() {
  const issue = {id: 'issue-1', workflowId: 'repair', latestTaskId: 'qa-task'};
  const qa = {id: 'qa-task', issueId: issue.id, workflowId: 'qa', status: 'failed', createdAt: '2026-01-02T00:00:00Z'};
  const repair = {id: 'repair-task', issueId: issue.id, workflowId: 'repair', status: 'completed', createdAt: '2026-01-01T00:00:00Z'};
  const button = {};
  const requests = [];
  const confirmations = [];
  Object.assign(ctx, {
    lfT: zh => zh,
    $: selector => selector === '#dispatchIssue' ? button : {elements: {id: {value: ''}}, classList: {remove() {}}},
    issueFromForm: () => ({...issue}),
    issueEditAttachmentsState: {issueId: ''},
    issueAttachmentUploadFailures: () => 0,
    settleIssueAttachmentUploads: async () => true,
    issueAttachmentUploadState: () => ({pending: new Set(), failed: 0}),
    issueExecutionBlocked: () => '',
    issueWithoutSOP: () => false,
    clarificationNeedsConfirm: () => false,
    setTimeout() {},
    persistIssue: async draft => draft,
    sopSandboxPendingText: () => '',
    confirmIssueDispatch: async (issue, options) => {confirmations.push(options); return true},
    api: async (url, init) => {
      requests.push({url, body: JSON.parse(init.body)});
      return {id: 'new-task'};
    },
    renderIssues() {}, openIssueDetail: async () => {}, toast() {},
    refreshIssues: async () => {}, refreshRuns: async () => {},
  });

  for (const [history, rerun] of [
    [[qa], false],
    [[qa, repair], true],
    [[{...qa, workflowId: undefined}], true],
  ]) {
    ctx.state = {data: {issues: [{...issue}], tasks: [...history]}};
    requests.length = 0;
    confirmations.length = 0;
    await ctx.dispatchIssue();
    assert.equal(confirmations.length, 1);
    assert.equal(confirmations[0].rerun, rerun);
    assert.equal(confirmations[0].workflowId, 'repair');
    assert.deepEqual(requests, [{url: '/api/issues/issue-1/dispatch', body: {rerun, workflowId: 'repair'}}]);
  }
}

testDispatchUsesSelectedWorkflow().then(() => console.log('issues list and dispatch ok')).catch(error => {
  console.error(error);
  process.exitCode = 1;
});
