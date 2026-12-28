"use strict";
const assert = require("node:assert/strict");
const fs = require("node:fs");
const vm = require("node:vm");
const source = fs.readFileSync(process.argv[2], "utf8");
const requests = [];
const notices = [];
const project = {id:"pay",key:"PAY",name:"Payments",workflowId:"deleted-sop",members:[],ownerId:1};
const ctx = {
  projectCacheRevisions:new Map(),
  isPlatformAdmin:()=>false,
  state:{currentUser:{id:1},projectFilter:"pay",projectDraft:null,data:{projects:[project],repositories:[],workflows:[
    {id:"new-sop",name:"New LOOP",projectId:"pay"},
    {id:"foreign",name:"Foreign",projectId:"other"},
    {id:"generic-backend-delivery",name:"Backend",generic:true},
  ]}},
  escapeHTML:s=>String(s).replace(/[&<>"]/g,c=>({"&":"&amp;","<":"&lt;",">":"&gt;",'"':"&quot;"}[c])),
  lfT:zh=>zh, // boot.js fallback: the page always defines it
  clone:v=>JSON.parse(JSON.stringify(v)),captureRepoRows:()=>{},invalidateProjectJoinMembers:()=>{},
  toast:s=>notices.push(s),renderAll:()=>{},localStorage:{setItem:()=>{}},
  api:async(url,init)=>{const body=JSON.parse(init.body);requests.push({url,body});return body;},
};
vm.createContext(ctx);
for(const name of ["retainedTemplate","catalogGeneric","workflowTemplateSource","hydrateWorkflowStages","boundWorkflowStage","canManageProjectSettings","workflowDisplayName","defaultNewProjectWorkflowId","projectDefaultSOPField","applyProjectDefaultSOP","buildProjectPayload","validateProjectPayload","storeSavedProject","persistProject","saveProjectAdmin"]){
  const start=source.search(new RegExp("^(?:async )?function "+name+"\\(","m"));
  assert.ok(start>=0,name);
  const rest=source.slice(start),next=/\n(?:async )?function \w+\(/.exec(rest);
  vm.runInContext(next?rest.slice(0,next.index):rest,ctx);
}
const html=ctx.projectDefaultSOPField(project);
assert.match(html,/select name="workflowId"/);
assert.match(html,/已失效：deleted-sop/);
assert.match(html,/value="new-sop"/);
assert.match(html,/value="generic-backend-delivery"/);
assert.ok(!html.includes('value="foreign"'));
assert.match(ctx.projectDefaultSOPField({}),/value="generic-backend-delivery" selected/);

const previous = ctx.state.data.workflows;
const full = {id:"generic-full-delivery",name:"00 完整交付",generic:true,status:"published"};
ctx.state.data.workflows = [{id:"shared",shared:true}, {...full,id:"disabled",disabled:true}, {...full,id:"old",status:"archived"},full];
assert.equal(ctx.defaultNewProjectWorkflowId(),full.id);
assert.doesNotMatch(ctx.projectDefaultSOPField({}),/generic-backend-delivery|value="disabled"|value="old"/);
const saved = {...project,workflowId:"generic-backend-delivery"};
assert.match(ctx.projectDefaultSOPField(saved),/value="generic-backend-delivery" selected data-i18n-skip/);
assert.equal(ctx.validateProjectPayload(saved,{workflows:ctx.state.data.workflows,saved}),null);
assert.equal(ctx.validateProjectPayload(saved,{workflows:ctx.state.data.workflows,saved:project}).field,"workflowId");
ctx.state.data.workflows.pop();
ctx.state.data.workflows.push({...full,id:full.id+"-product"});
assert.equal(ctx.defaultNewProjectWorkflowId(),"");
ctx.state.data.workflows = previous;

for(const p of [
  {sopBindings:[{workflowId:"old",order:1},{workflowId:"next",order:2}]},
  {sopPlaybooks:[{default:true,bindings:[{workflowId:"old",order:1},{workflowId:"next",order:2}]}]},
]){
  ctx.applyProjectDefaultSOP(p,"new-sop");
  const bindings=p.sopBindings||p.sopPlaybooks[0].bindings;
  assert.equal(p.workflowId,"new-sop");
  assert.equal(bindings[0].workflowId,"new-sop");
  assert.equal(bindings[1].workflowId,"next");
}

(async()=>{
  const fields={id:"pay",key:"PAY",name:"Payments",description:"",color:"#536dfe",ownerId:"1",defaultRepositoryId:"",workflowId:"new-sop"};
  const form={elements:Object.fromEntries(Object.entries(fields).map(([k,value])=>[k,{value}]))};
  await ctx.saveProjectAdmin({preventDefault(){},currentTarget:form});
  assert.equal(requests.length,1,notices.join("; "));
  assert.equal(requests[0].body.workflowId,"new-sop","saving must replace the old project default");
  assert.equal(ctx.state.data.projects[0].workflowId,"new-sop");
  const wf = {...full,nodes:[{type:"sop",sopWorkflowId:"stage"}]};
  ctx.state.workflow = wf;
  ctx.state.data.workflows = [wf];
  ctx.api = async url => {assert.equal(url,"/api/workflows/stage");return {id:"stage",generic:true,name:"01 产品"}};
  await ctx.hydrateWorkflowStages();
  assert.equal(ctx.boundWorkflowStage("stage").name,"01 产品");
  assert.doesNotMatch(ctx.projectDefaultSOPField({}),/value="stage"/);
  ctx.state.workflow = {id:"copy",projectId:"pay",tags:["generic-source:"+full.id],nodes:[{type:"sop",sopWorkflowId:"qa"}]};
  ctx.api = async () => ({id:"qa",projectId:"pay",tags:["generic-source:internal-qa"],name:"04 测试"});
  await ctx.hydrateWorkflowStages();
  assert.equal(ctx.boundWorkflowStage("qa").name,"04 测试");
  assert.doesNotMatch(ctx.projectDefaultSOPField(project),/value="qa"/);
  ctx.state.workflow = {id:"other"};
  assert.ok(!ctx.boundWorkflowStage("qa"));
  console.log("project default LOOP passed");
})().catch(err=>{console.error(err);process.exitCode=1;});
