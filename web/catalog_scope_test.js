const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const path = require('node:path');
const root = process.argv[2] || '.';
const source = file => fs.readFileSync(path.join(root, file), 'utf8');
function fn(src, name) {
  const start = new RegExp('^(?:async )?function ' + name + '\\(', 'm').exec(src);
  assert.ok(start, name);
  const tail = src.slice(start.index);
  const end = /\n(?:async )?function |\n(?:const|let) [A-Za-z]/.exec(tail);
  return end ? tail.slice(0, end.index) : tail;
}
const ctx = {state: {projectFilter: 'p1', currentUser: {}, data: {}}, issueProjectWritable: () => true};
vm.createContext(ctx);
const load = (file, names) => names.forEach(name => vm.runInContext(fn(source(file), name), ctx));
load('app.js', ['catalogOwned', 'catalogForeign', 'catalogShared', 'catalogVisible', 'isPlatformAdmin',
  'catalogGeneric', 'catalogSharedAdmin', 'agentPlatformLocked', 'agentWizardForeign',
  'scopedAgents', 'scopedWorkflows', 'canManageAgentStatus', 'canManageWorkflowStatus',
  'projectWorkflowAgent', 'workflowAgents', 'runnableWorkflowOptions']);
load('app/assets.js', ['assetScopeItems', 'assetIsBuiltin', 'assetIsBuiltinProtected', 'canManageAssetStatus', 'ruleSOPChoices']);
load('app/flows.js', ['flowReadOnly', 'sopWorkflowChoices']);
const originals = ['p1', 'p2', ''].map((projectId, i) => ({id: 'shared-' + i, projectId, shared: true}));
const own = {id: 'private', projectId: 'p1', shared: false};
const foreign = {id: 'foreign', projectId: 'p2', shared: false};
const builtin = {id: 'generic-test', generic: true, shared: true};
ctx.state.data = {agents: [...originals, own, foreign], workflows: [...originals, own, foreign, builtin]};
for (const [scope, expected] of [['project', ['private']], ['shared', originals.map(x => x.id)]]) {
  ctx.state.agentScope = ctx.state.sopScope = scope;
  assert.deepEqual(Array.from(ctx.scopedAgents(), x => x.id), expected);
  assert.deepEqual(Array.from(ctx.scopedWorkflows(), x => x.id), expected);
  for (const type of ['rules', 'skills', 'sandboxes']) {
    ctx.state.assetType = type;
    ctx.state.data[type] = [...originals, own, foreign];
    assert.deepEqual(Array.from(ctx.assetScopeItems(scope), x => x.id), expected);
  }
}
for (const admin of [false, true]) {
  ctx.state.currentUser = {isPlatformAdmin: admin};
  for (const item of originals) {
    assert.equal(ctx.agentWizardForeign(item), !admin);
    assert.equal(ctx.flowReadOnly(item), !admin);
    assert.equal(ctx.canManageAgentStatus(item), admin);
    assert.equal(ctx.canManageWorkflowStatus(item), admin);
    for (const type of ['rules', 'skills', 'sandboxes']) assert.equal(ctx.canManageAssetStatus(item, type), admin);
  }
}
assert.equal(ctx.canManageAssetStatus({id: 'local'}, 'sandboxes'), true); // Existing admin sandbox status policy.
assert.equal(ctx.canManageWorkflowStatus({...builtin, status: 'archived'}), false);
ctx.state.workflow = {...originals[0], nodes: [{type: 'agent', agentId: 'private'}, {type: 'sop', sopWorkflowId: 'private'}]};
assert.deepEqual(Array.from(ctx.workflowAgents(), x => x.id), ['shared-0', 'shared-1', 'shared-2', 'private']);
assert.deepEqual(Array.from(ctx.sopWorkflowChoices('shared-0'), x => x.id), ['shared-1', 'shared-2', 'private']);
ctx.state.workflow = {...own, nodes: []};
assert.deepEqual(Array.from(ctx.workflowAgents(), x => x.id), ['private']);
assert.deepEqual(Array.from(ctx.sopWorkflowChoices('another'), x => x.id), ['private']);
ctx.assetCurrent=()=>({shared:true});
ctx.state.data.workflows.push({...originals[0],id:'disabled',disabled:true},{...originals[0],id:'archived',status:'archived'});
assert.deepEqual(Array.from(ctx.ruleSOPChoices(),x=>x.id),['shared-0','shared-1','shared-2']);
ctx.assetCurrent=()=>({shared:false});
assert.deepEqual(Array.from(ctx.ruleSOPChoices(),x=>x.id),['private']);
console.log('catalog shared classification and permission matrix ok');
load('app/agents.js',['roleSharingImpact']);
load('app/sops.js',['toggleShare','catalogItemFull','replaceCatalogItem']);
ctx.lfT=zh=>zh;
ctx.state.data.skills=[{id:'private-skill',name:'私有技能',projectId:'p1'}];
ctx.state.data.rules=[{id:'private-rule',projectId:'p1'}];
const role={id:'test-role',projectId:'p1',rules:['private-rule'],skills:['private-skill']};
ctx.state.data.agents=[role];
const impact=ctx.roleSharingImpact(role);
assert.match(impact.description,/不会自动公开规则或技能/);
assert.match(impact.description,/需要先明确共享的技能：私有技能/);
assert.doesNotMatch(impact.description,/所有用户|所有对话|将同时共享/);
ctx.afConfirm=async()=>true;
ctx.confirmRoleSharing=async()=>true;
ctx.renderAgents=ctx.renderSOPCatalog=ctx.toast=()=>{};
ctx.state.workflow=null;
ctx.api=async(url,options)=>url==='/api/skills'?ctx.state.data.skills:options?{...role,shared:true}:role;
(async()=>{
  await ctx.toggleShare('agent',role.id,true);
  assert.equal(ctx.state.data.agents[0].shared,true);
  assert.equal(ctx.state.data.rules[0].shared,undefined);
  assert.equal(ctx.state.data.skills[0].shared,undefined);
  const flow={id:'test-flow',projectId:'p1',nodes:[{type:'agent',agentId:role.id}]};
  ctx.state.data.workflows=[flow];ctx.state.data.agents=[role];
  ctx.api=async(url,options)=>options?{...flow,shared:true}:flow;
  await ctx.toggleShare('workflow',flow.id,true);
  assert.equal(ctx.state.data.workflows[0].shared,true);
  assert.equal(ctx.state.data.agents[0].shared,undefined);
  console.log('sharing responses do not forecast dependency mutations');
})().catch(err=>{console.error(err);process.exitCode=1});
