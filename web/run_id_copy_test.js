const assert = require('node:assert/strict');
const fs = require('node:fs');
const vm = require('node:vm');
const code = fs.readFileSync(require('node:path').join(__dirname, 'app/runs.js'), 'utf8');
const copies = [];
const scope = {
  escapeHTML: value => String(value).replaceAll('&', '&amp;').replaceAll('"', '&quot;'),
  runIconSlot: () => '<svg></svg>',
  copyText: (...args) => copies.push(args),
  lfT: zh => zh,
  openChatSessionInWorkbench: (...args) => copies.push(['conversation', ...args]),
  openIssueDetail: (...args) => copies.push(['issue', ...args]),
};
vm.createContext(scope);
vm.runInContext(code.slice(code.indexOf('function runIDHTML('), code.indexOf('function runRowHTML(')), scope);
for (const id of ['root-run', 'child-run', 'run-' + 'x'.repeat(220)]) {
  const html = scope.runIDHTML({ id, executionContext: { parentRunId: 'different-parent' } });
  assert.ok(html.includes('data-copy-run="' + id + '"'));
  assert.ok(html.includes('>' + id + '</code>'));
  assert.ok(!html.includes('different-parent'));
}
const button = { dataset: { copyRun: 'clicked-child' } };
scope.bindRunIDCopies({ querySelectorAll: () => [button] });
let stopped = false, prevented = false;
button.onclick({ stopPropagation: () => stopped = true, preventDefault: () => prevented = true });
assert.deepEqual(copies, [['clicked-child', 'Run ID 已复制']]);
assert.ok(stopped && prevented, 'copy must not open the run row');
for (const status of ['unrecorded', 'unavailable']) {
  const html = scope.runSourceTargetHTML({sourceTarget:{status,id:'secret-id',title:'secret-title'}});
  assert.ok(!html.includes('secret'), 'unavailable sources must not render identity');
}
const source = {status:'available',kind:'conversation',id:'not-current-chat',title:'库存讨论',projectId:'p'};
assert.ok(scope.runSourceTargetHTML({sourceTarget:source}).includes('由「库存讨论」会话创建'));
const link = {dataset:{runSource:source.kind,sourceId:source.id,sourceProject:source.projectId}};
scope.bindRunSourceTargets({querySelectorAll:()=>[link]});
stopped=false;prevented=false;
link.onclick({stopPropagation:()=>stopped=true,preventDefault:()=>prevented=true});
assert.deepEqual(copies.at(-1), ['conversation','not-current-chat','p']);
assert.ok(stopped && prevented);
link.dataset={runSource:'issue',sourceId:'issue-id'};
link.onclick({stopPropagation(){},preventDefault(){}});
assert.deepEqual(copies.at(-1),['issue','issue-id']);
console.log('run ID copies: current root/child, long IDs and event isolation passed');
