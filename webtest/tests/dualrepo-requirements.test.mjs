import test from 'node:test';
import assert from 'node:assert/strict';
import {loadApp} from '../lib/load-app.mjs';

test('seven-graph repository copy describes step requirements without changing custom or legacy text',async t=>{
  const app=await loadApp();t.after(app.close);
  const definition={id:'existing-copy',builtinOrigin:{bundle:'8ba523eb86a11542a65976077e0e7dac850d15ea753af5ae5614b199e92af35c'},requirements:[{key:'actual-repositories',label:'本需求前后端仓库',hint:'按当前checkout核验产品根、独立工作分支和基线。'}]};
  const rows=w=>JSON.parse(app.evaluate(`JSON.stringify(genericRequirementRows(${JSON.stringify(w)}))`));
  assert.equal(rows(definition)[0].label,'按步骤绑定代码仓库');
  assert.match(rows(definition)[0].hint,/逐仓核对提交和写权限/);
  const custom=structuredClone(definition);custom.requirements[0].label='本项目特定要求';
  assert.equal(rows(custom)[0].label,'本项目特定要求');
  const legacy=structuredClone(definition);delete legacy.builtinOrigin;
  assert.equal(rows(legacy)[0].label,'本需求前后端仓库');
  assert.equal(definition.requirements[0].label,'本需求前后端仓库');
});
