import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp} from '../lib/load-app.mjs';

test('renamed custom child stages and measured nodes use definition labels',async t=>{
  const app=await loadApp();t.after(app.close);
  const child={id:'child',workflowId:'free-layout',status:'running',executionContext:{projectId:'project-1'},
    workflowSnapshot:{nodes:[{id:'test',name:'资料整理',type:'agent'},{id:'check-any',name:'尺寸抽检',type:'agent'},{id:'wait',name:'等待签收',type:'approval'}],edges:[{source:'test',target:'check-any'},{source:'check-any',target:'wait'}]},
    nodes:{test:{status:'succeeded',attempt:1},'check-any':{status:'succeeded',attempt:1,testedCases:3,totalCases:4},wait:{status:'waiting_approval',attempt:1}}};
  const parent={id:'parent',workflowId:'arbitrary-pipeline',status:'running',executionContext:{projectId:'project-1'},
    workflowSnapshot:{nodes:[{id:'first',name:'客户设计',type:'sop'},{id:'second',name:'装箱发货',type:'sop'}],edges:[{source:'first',target:'second'}]},
    nodes:{first:{status:'running',attempt:1,childRunId:'child'},second:{status:'pending'}}};
  app.evaluate(`state.data.runs=[${JSON.stringify(child)},${JSON.stringify(parent)}]`);
  const html=app.evaluate(`runRowSteps(state.data.runs[1])`);
  assert.match(html,/客户设计/);assert.match(html,/装箱发货/);assert.match(html,/尺寸抽检 · 已测 3 \/ 4 项/);
  assert.doesNotMatch(html,/测试工具与用例核验/);
});

test('a node named test and the workflow title are not rewritten as a testing stage',async t=>{
  const app=await loadApp();t.after(app.close);
  const run={id:'custom',workflowId:'generic-full-delivery-testing',status:'running',executionContext:{projectId:'project-1'},
    workflowSnapshot:{name:'客户自由流程',nodes:[{id:'test',name:'整理清单',type:'agent'}]},nodes:{test:{status:'running',attempt:1}}};
  app.evaluate(`state.data.projects=[{id:'project-1',name:'项目'}];state.data.runs=[${JSON.stringify(run)}]`);
  const html=app.evaluate(`runRowHTML(state.data.runs[0],[])`);
  assert.match(html,/客户自由流程/);assert.match(html,/整理清单/);assert.doesNotMatch(html,/测试工具与用例核验|功能测试/);
});
