import React from 'react';
import {cleanup, render, screen} from '@testing-library/react';
import {afterEach, expect, test, vi} from 'vitest';
import {readFileSync} from 'node:fs';
import {dirname, resolve} from 'node:path';
import {fileURLToPath} from 'node:url';
import {JSDOM} from 'jsdom';
import RunAlerts from '../src/RunAlerts';
import {api} from '../src/api';

vi.mock('../src/api', async original => ({...(await original()), api:vi.fn()}));
afterEach(()=>{cleanup();vi.clearAllMocks();});
const source = {status:'available',kind:'issue',id:'i',projectId:'p',title:'字典管理'};
function run(sourceTarget=source) {
  return {id:'r',status:'waiting',sourceTarget,executionContext:{issueId:'i',projectId:'p'},
    workflowSnapshot:{id:'wf',name:'测试流程',nodes:[
      {id:'formal',name:'测试用例审核',type:'approval'},
      {id:'temporary',name:'独立编写测试用例',type:'agent'},
    ]},nodes:{formal:{status:'waiting_approval',attempt:1},temporary:{status:'waiting_approval',attempt:1,gateResult:{decision:'human',actionRequired:'请确认业务范围'}}}};
}
test('formal and temporary confirmations use their own frozen node and preserve status/questions',()=>{
  const item=run(); const before=JSON.stringify(item);
  render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getByTitle('字典管理.测试用例审核')).toBeTruthy();
  expect(screen.getByTitle('字典管理.独立编写测试用例')).toBeTruthy();
  expect(screen.getByText('人工门禁')).toBeTruthy();
  expect(screen.getByText('待确认')).toBeTruthy();
  expect(screen.getByText('请确认业务范围')).toBeTruthy();
  expect(JSON.stringify(item)).toBe(before);
  expect(api).not.toHaveBeenCalled();
});
test.each([{...source,status:'unavailable'},{...source,kind:'conversation'},{...source,id:'wrong'},{...source,projectId:'wrong'},undefined])('unavailable or unrelated sources never supply an issue title: %j',target=>{
  const item=run(target); if(target===undefined)delete item.sourceTarget;
  render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getByTitle('测试用例审核')).toBeTruthy();
  expect(screen.queryByTitle('字典管理.测试用例审核')).toBeNull();
  expect(api).not.toHaveBeenCalled();
});
test('missing names fall back without IDs or empty separators',()=>{
  const item=run(); delete item.sourceTarget;
  item.workflowSnapshot.nodes[0].name='formal';
  item.workflowSnapshot.nodes[1].name='';
  item.workflowSnapshot.name='wf';
  render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getAllByTitle('待确认')).toHaveLength(2);
});

test.each([
  ['字典管理','run-alpha','issue-alpha','chat-alpha'],
  ['仓库管理','run-beta','issue-beta','chat-beta'],
])('conversation-origin approval uses the visible linked requirement without a list: %s', (title,id,issueId,chatId)=>{
  const item=run({status:'available',kind:'conversation',id:chatId,projectId:'title-project',title:title+' · 新需求'});
  item.id=id;
  item.executionContext={issueId,projectId:'title-project'};
  item.issueTarget={status:'available',kind:'issue',id:issueId,projectId:'title-project',title};
  const before=JSON.stringify(item);
  render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getByTitle(title+'.测试用例审核')).toBeTruthy();
  expect(screen.getByTitle(title+'.独立编写测试用例')).toBeTruthy();
  expect(screen.queryByTitle(title+' · 新需求.测试用例审核')).toBeNull();
  expect(JSON.stringify(item)).toBe(before);
  expect(api).not.toHaveBeenCalled();
});

test.each([
  {approvalOnly:true},
  {executionContext:{issueId:'i'}},
  {executionContext:{issueId:'i',projectId:'foreign'}},
])('legacy source cannot bypass approval-only or project boundaries: %j', patch=>{
  render(<RunAlerts runs={[{...run(),...patch}]} user={{id:1}} readOnly />);
  expect(screen.getByTitle('测试用例审核')).toBeTruthy();
  expect(screen.queryByTitle('字典管理.测试用例审核')).toBeNull();
  expect(api).not.toHaveBeenCalled();
});

test.each([
  {issueTarget:{...source,status:'unavailable'}},
  {issueTarget:{...source,id:'other'}},
  {issueTarget:{...source,projectId:'other'}},
  {issueTarget:{...source,title:''}},
  {issueTarget:source,sourceTarget:{...source,status:'unavailable'}},
  {issueTarget:source,approvalOnly:true},
])('linked requirement cannot bypass visibility or identity: %j', patch=>{
  const item={...run({...source,kind:'conversation',id:'chat',title:'会话标题'}),...patch};
  render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getByTitle('测试用例审核')).toBeTruthy();
  expect(screen.queryByTitle('字典管理.测试用例审核')).toBeNull();
  expect(api).not.toHaveBeenCalled();
});
test('long untrusted titles are text, retain full content and do not duplicate prefixes',()=>{
  const title='<img onerror="bad()">'+'很长的需求'.repeat(80);
  const item=run({...source,title});
  item.workflowSnapshot.nodes[0].name=title+'.测试用例审核';
  const {container}=render(<RunAlerts runs={[item]} user={{id:1}} readOnly />);
  expect(screen.getByTitle(title+'.测试用例审核').textContent).toBe('「'+title+'.测试用例审核」');
  expect(container.querySelector('img')).toBeNull();
});

test.each(['zh','en'])('history preserves authored titles and localizes only UI copy (%s)',async lang=>{
  const dom=new JSDOM(`<html data-lang="${lang}"><body><div id="approvalHistory"></div></body></html>`,{url:'https://example.test/',runScripts:'outside-only'});
  try {
    const w=dom.window;
    const read=name=>readFileSync(resolve(dirname(fileURLToPath(import.meta.url)),'../../web',name),'utf8');
    for (const file of ['i18n-en.js','i18n.js','app/approval-title.js']) w.eval(read(file));
    w.escapeHTML=value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
    const entries=[
      {issueTitle:'需求管理',issueId:'i',result:'gate.approved'},
      {issueTitle:'字典管理',node:'旧版用例审核',nodeId:'old',result:'gate.approved'},
      {workflow:'需求管理',result:'gate.approved'},
      {issueTitle:'<img onerror="bad()">',node:'<script>bad()</script>',result:'gate.approved'},
      {issueTitle:'i',issueId:'i',node:'n',nodeId:'n',result:'gate.rejected'},
    ].map(entry=>({timestamp:'2026-01-01',...entry}));
    w.$=selector=>w.document.querySelector(selector);
    w.api=vi.fn(async ()=>entries);
    w.bindHistoryDetail=()=>{};
    const code=read('app/approvals.js');
    w.eval('let approvalHistoryRequest=0;'+code.slice(code.indexOf('async function renderApprovalHistory('),code.indexOf('\nfunction ',code.indexOf('async function renderApprovalHistory('))));
    await w.renderApprovalHistory();
    const host=w.document.querySelector('#approvalHistory');
    w.lfTranslateRoot?.(host);
    const titles=[...host.querySelectorAll('.ap-history-row b')].map(el=>el.textContent);
    expect(titles).toEqual(['需求管理','字典管理.旧版用例审核','需求管理','<img onerror="bad()">.<script>bad()</script>',lang==='en'?'Awaiting confirmation':'待确认']);
    expect(host.querySelector('img, script')).toBeNull();
    expect(host.querySelector('strong').textContent).toBe(lang==='en'?'Approved':'已通过');
    expect(w.api).toHaveBeenCalledTimes(1);
    expect(w.api.mock.calls[0][0]).toBe('/api/approvals/history');
  } finally {dom.window.close();}
});

test.each(['zh','en'])('classic card and both detail titles preserve names while UI copy translates (%s)',lang=>{
  const dom=new JSDOM(`<html data-lang="${lang}"><body><main></main></body></html>`,{url:'https://example.test/',runScripts:'outside-only'});
  try {
    const w=dom.window;
    const read=name=>readFileSync(resolve(dirname(fileURLToPath(import.meta.url)),'../../web',name),'utf8');
    for (const file of ['i18n-en.js','i18n.js','app/approval-title.js']) w.eval(read(file));
    Object.assign(w,{
      state:{data:{issues:[],projects:[]}},api:vi.fn(),
      escapeHTML:value=>String(value??'').replace(/[&<>"']/g,c=>({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c])),
      issueIdForRun:(_id,item)=>item?.executionContext?.issueId,
      runRecoveryKind:()=>'',humanContextFieldHTML:()=>'',isScriptWorkflowNode:()=>false,
      waitingActionButtons:()=>'<button>打开需求</button>',nodeDecisionBlock:()=>'',
      approvalActionScopeHTML:()=>'',runReadOnlyHTML:()=>'',turnsExhausted:()=>false,
      configuredReviewHTML:()=>w.review?'<button>打开需求</button>':'',
      approvalQuestionHTML:()=>'',approvalReviewLinksHTML:()=>'',humanGateSectionsHTML:()=>'',
      waitingNodeId:()=> 'n',issueKeyFor:()=> 'TESTA-3',canDecideRun:()=>false,
      approvalSelectBoxHTML:()=>'',humanDecisionPanelHTML:()=>'',approvalOverdue:()=>false,
      approvalKey:()=>'',approvalSelectable:()=>false,approvalStatusBadgeHTML:()=>'<span>待确认</span>',
      approvalStepMetaHTML:()=>'',waitingForText:()=>'',refreshRunSOPButtonHTML:()=>'',
      workflowStepDisplayName:(_workflow,node)=>node?.name,
    });
    const code=read('app/approvals.js');
    for (const name of ['approvalDisplayTitle','approvalCalloutHTML','approvalCardHTML']) {
      const tail=code.slice(code.indexOf(`function ${name}(`));
      const next=/\n(?:async )?function |\n(?:let|const) [A-Za-z]/.exec(tail);
      w.eval(next?tail.slice(0,next.index):tail);
    }
    const host=w.document.querySelector('main');
    for (const review of [false,true]) for (const [name,issueTitle,expected] of [
      ['打开需求','','打开需求'],['待确认','','待确认'],
      ['<img src=x onerror="bad()">','','<img src=x onerror="bad()">'],
      ['n','打开需求','打开需求'],['n','','待确认'],
    ]) {
      w.review=review;
      w.state.data.issues=issueTitle?[{id:'i',projectId:'p',title:issueTitle}]:[];
      const node={id:'n',name,type:review?'approval':'agent'};
      const item={id:'r',executionContext:{issueId:'i',projectId:'p'},nodes:{n:{}},workflowSnapshot:{id:'wf',name:'wf',nodes:[node]}};
      host.innerHTML=w.approvalCardHTML(item)+w.approvalCalloutHTML(node,{gateResult:{decision:'human'}},[node],item);
      w.lfTranslateRoot?.(host);
      const title=name==='n'&&!issueTitle?w.lfT('待确认','Awaiting confirmation'):expected;
      expect(host.querySelector('.ap-head b').textContent).toBe(title);
      expect(host.querySelector('.callout-title').textContent).toBe(title);
      expect(host.querySelector('.callout-title').title).toBe(title);
      expect(host.querySelector('.approval-callout button').textContent).toBe(lang==='en'?w.lfTranslate('打开需求'):'打开需求');
      expect(host.querySelector('.ap-head span').textContent).toBe(lang==='en'?w.lfTranslate('待确认'):'待确认');
      expect(host.querySelector('img')).toBeNull();
    }
    expect(w.api).not.toHaveBeenCalled();
  } finally {dom.window.close();}
});

test.each(['zh','en'])('linked requirement stays current across classic titles, empty lists and lost access (%s)',lang=>{
  const dom=new JSDOM(`<html data-lang="${lang}"><body><main></main></body></html>`,{url:'https://example.test/',runScripts:'outside-only'});
  try {
    const w=dom.window;
    const read=name=>readFileSync(resolve(dirname(fileURLToPath(import.meta.url)),'../../web',name),'utf8');
    for (const file of ['i18n-en.js','i18n.js','app/approval-title.js']) w.eval(read(file));
    w.state={data:{issues:[{id:'i',projectId:'p',title:'旧缓存'}]}};
    w.issueIdForRun=(_id,r)=>r.executionContext.issueId;
    const code=read('app/approvals.js'),tail=code.slice(code.indexOf('function approvalDisplayTitle('));
    w.eval(tail.slice(0,/\nfunction /.exec(tail).index));
    const item={executionContext:{issueId:'i',projectId:'p'},sourceTarget:{status:'available',kind:'conversation',id:'chat',projectId:'p',title:'会话 · 新需求'},issueTarget:{...source,title:'需求管理'}};
    const node={id:'technical-approval',name:'技术负责人 · 确认表结构与技术设计'};
    for(const issues of [w.state.data.issues,[]]) {
      w.state.data.issues=issues;
      const host=w.document.querySelector('main');
      host.innerHTML='<b data-i18n-skip>'+w.approvalDisplayTitle(item,node)+'</b>';
      w.lfTranslateRoot?.(host);
      expect(host.textContent).toBe('需求管理.'+node.name);
    }
    item.issueTarget.title='<img src=x onerror="bad()">'+'名称'.repeat(100);
    expect(w.approvalDisplayTitle(item,node)).toBe(item.issueTarget.title+'.'+node.name);
    item.issueTarget={status:'unavailable'};
    expect(w.approvalDisplayTitle(item,node)).toBe(node.name);
  } finally {dom.window.close();}
});
