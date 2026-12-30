// ================= 待办验收 =================
function waitingNodeId(run){return run.status==='queued'?undefined:Object.keys(run.nodes||{}).find(id=>run.nodes[id]?.status==='waiting_approval')}
function turnsExhausted(nr){
  if(nr?.recoveryState)return nr.recoveryState==='retry_decision_required';
  return /max turns|轮次用尽|是否重试/i.test(`${nr?.error||''} ${nr?.activity||''}`);
}
function retryDecisionTitle(nr){
  if(/缺少调用标识/.test(nr?.activity||''))return lfT('历史回执缺少调用标识，无法确认上次执行结果','The receipt lacks a call ID. Previous result unconfirmed');
  if(/轮次已?用尽|turn limit|max turns/i.test(nr?.activity||'')||/max turns/i.test(nr?.error||''))return lfT('对话轮次已用尽','Conversation turn limit reached');
  return lfT('无法确认上次执行结果','Previous result unconfirmed');
}
function humanContextFieldHTML(question=false){
  const label=question?lfT('你的答复（可选）','Your answer (optional)'):lfT('给后续步骤的说明（可选）','Notes for the next steps (optional)');
  const placeholder=question?lfT('逐项回答上面的问题，可附约束或验收标准','Answer the items above and include any constraints or acceptance criteria'):lfT('例如：补齐性能数据后再继续','Example: add the performance data before continuing');
  return `<label class="human-context-field"><span class="human-context-label" data-i18n-data>${escapeHTML(label)}</span><textarea data-human-context rows="3" data-i18n-data-attrs="placeholder" placeholder="${escapeHTML(placeholder)}"></textarea></label>`;
}
function readHumanContext(fromEl){
  const root=fromEl?.closest?.('[data-human-context-root], .approval-callout, .ap-card, .issue-outcome, .node-inspector, .human-decision');
  return String(root?.querySelector?.('[data-human-context]')?.value||'').trim();
}
function withHumanContext(payload){
  const context=String(payload?.context||'').trim();
  if(!context)return payload;
  const reason=String(payload.reason||'').trim();
  return {...payload, context, reason:reason?`${reason}\n\n人工补充上下文：\n${context}`:context};
}
function reworkTarget(node,nodes,workflow){
  const id=String(node?.rejectTo||'').trim();
  if(!id)return null;
  return {id,name:workflowStepDisplayName(workflow,(nodes||[]).find(n=>n.id===id))||id};
}
function queuedRunActionBlocked(runId){if(cachedRun(runId)?.status!=='queued')return false;toast(lfT('运行正在排队，请先取消排队','This run is queued — cancel the queue first'),'err');return true}
function waitingActionButtons(runId,nodeId,nr,node,nodes,run=cachedRun(runId),small=true){
  if(!runAcceptsApproval(run)||nr?.status!=='waiting_approval'||runRecoveryKind(nr))return '';
  const size=small?' small':'';
  if(turnsExhausted(nr)){
    const attrs=`data-node="${escapeHTML(nodeId)}" data-retry-expected="${escapeHTML(JSON.stringify({status:nr.status,attempt:nr.attempt||0,reworkCount:nr.reworkCount||0,retryDecision:true}))}"`;
    return `<button class="button primary${size}" data-retry-node="${escapeHTML(runId)}" ${attrs}>重试本节点</button><button class="button danger-outline${size}" data-decline-retry="${escapeHTML(runId)}" ${attrs}>不重试</button>`;
  }
  const target=reworkTarget(node,nodes,run?.workflowSnapshot);
  const short=!!node?.reviewSource||['delivery','testing'].includes(deliveryReviewStage(run));
  const rework=target?`<button class="button ghost${size}" data-reject="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}" data-target="${escapeHTML(target.id)}" data-target-name="${escapeHTML(target.name)}" data-i18n-data>${short?'退回'+(nodeId==='accept'&&target.id==='receive'?'验收准备':escapeHTML(target.name)):lfT('退回上游「'+escapeHTML(target.name)+'」并重跑后续','Send back to “'+escapeHTML(target.name)+'” and rerun downstream')}</button>`:'';
  const product=node?.id==='review'&&node.type==='approval'&&deliveryReviewStage(run)==='product';
  const retryLabel=isScriptWorkflowNode(node)?'重试当前节点':'补充信息，重跑当前节点';
  const retry=`<button class="button ghost${size}" data-retry-node="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">${retryLabel}</button>`;
  if(deliveryReviewStage(run)==='testing'&&nodeId==='test')return retry.replace(retryLabel,'补充信息并重新测试')+rework+`<details><summary>其他处理方式</summary><button class="button ghost" data-approve="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">放行当前步骤，继续核验测试结果</button></details>`;
  if(deliveryReviewStage(run)==='delivery'&&nodeId==='accept')return `<button class="button primary" data-approve="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">验收通过，进入合并流程</button>`+rework;
  if(node?.reviewSource){
    const technical=originalStageGate(node)&&node.reviewSource==='technical'&&target?.id!=='technical'&&(nodes||[]).some(n=>n.id==='technical');
    const revise=technical?`<button type="button" class="button ghost${size}" data-reject="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}" data-target="technical" data-target-name="技术方案">退回技术方案</button>`:'';
    return `<button type="button" class="button primary${size}" data-approve="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">确认清单并通过</button>`+revise+rework;
  }
  if(product)return rework+`<details><summary>重新执行审核步骤</summary>${retry}</details>`;
  return `<button class="button primary${size}" data-approve="${escapeHTML(runId)}" data-node="${escapeHTML(nodeId)}">确认通过，继续下游</button>${retry}${rework}`;
}
// approvalWaitReason 说明人工门禁为什么停下：哪些上一步已完成待检查、确认后继续哪一步、
// 不通过打回到哪一步，以及节点配置的「确认要求」。中文与 internal/domain/approval_reason.go、
// chatbot/src/runs.js 同规则同文案；英文界面直接生成英文句子。句子里嵌着 LOOP 名、步骤名
// 和确认要求这些用户数据，渲染时要标 data-i18n-data，不能交给片段翻译拼成中英混排。
function approvalWaitReason(run,nodeId){
  const wf=run?.workflowSnapshot||{},nodes=wf.nodes||[],edges=wf.edges||[];
  const index=nodes.findIndex(n=>n.id===nodeId);
  if(index<0)return '';
  const node=nodes[index],label=id=>workflowStepDisplayName(wf,nodes.find(n=>n.id===id))||id;
  let up=edges.filter(e=>e.target===nodeId&&e.source).map(e=>e.source);
  let down=edges.filter(e=>e.source===nodeId&&e.target).map(e=>e.target);
  if(!edges.length){up=index>0?[nodes[index-1].id]:[];down=index+1<nodes.length?[nodes[index+1].id]:[]}
  up=up.filter(id=>run?.nodes?.[id]?.status==='succeeded');
  const wfName=String(wf.name?workflowDisplayName(wf):'').trim(),instructions=String(node.taskPrompt||'').trim();
  const zhName=id=>`「${label(id)}」`,enName=id=>`“${label(id)}”`;
  let zh=`${wfName?`LOOP「${wfName}」`:'该 LOOP'}在这一步设置了人工门禁`;
  zh+=up.length?`：${up.map(zhName).join('、')}已完成，需要有权限的成员检查结果后确认`:'，需要有权限的成员确认';
  zh+=down.length?`，确认后继续${down.map(zhName).join('、')}`:'，确认后运行结束';
  if(node.rejectTo)zh+=`；不通过可打回到${zhName(node.rejectTo)}重做`;
  zh+='。';
  if(instructions)zh+=`确认要求：${instructions}`;
  let en=`${wfName?`The LOOP “${wfName}”`:'This LOOP'} has a human approval gate at this step`;
  en+=up.length?`: ${up.map(enName).join(', ')} ${up.length>1?'are':'is'} done, and a member with access needs to check the results and approve`:', and a member with access needs to approve';
  en+=down.length?`. Approving continues to ${down.map(enName).join(', ')}`:'. Approving ends the run';
  if(node.rejectTo)en+=`; if it does not pass, send it back to ${enName(node.rejectTo)} to redo`;
  en+='.';
  if(instructions)en+=` Approval requirements: ${instructions}`;
  return lfT(zh,en);
}
// Only delivery templates and their project copies share these artifact contracts.
function deliveryReviewStage(run){
  const wf=run?.workflowSnapshot;
  const ids=[wf?.id||run?.workflowId,...(wf?.tags||[]).filter(t=>t.startsWith('generic-source:')).map(t=>t.slice(15))];
  for(const id of ids){
    const stage=/^generic-full-delivery-(product|architecture|development|testing|delivery)$/.exec(id)?.[1];
    if(stage)return stage;
  }
  return '';
}
function deliveryReviewTitle(stage,a){
  const titles={
    product:{'prototype.html':'查看交互原型','prd.md':'查看需求说明'},
    architecture:{'architecture.md':'实现方案','schema.md':'数据设计','cases.md':'测试用例'},
    development:{'implementation.md':'开发完成情况','build.md':'构建结果'},
    testing:{'tests.md':'测试报告','defects.md':'发现的问题'},
    delivery:{'prd.md':'功能清单','cases.md':'验收用例','acceptance.md':'验收报告','tests.md':'测试报告'},
  };
  const name=String(a.path||a.name||'').split('/').pop();
  return Object.hasOwn(titles[stage]||{},name)?titles[stage][name]:'';
}
function deliveryReviewSummary(run,id){
  const step=run.nodes?.[id];
  if(!['succeeded','waiting_approval'].includes(step?.status))return '';
  return String(step.gateResult?.summary||'').trim();
}
// 产品、技术和用例审核必须整批交接。用同轮原件核对清单，不能从预览按钮推断保留项。
function fullReviewManifest(run,node){
  const source=run.nodes[node.reviewSource],batch=source?.reviewBatch;
  if(source?.status!=='succeeded'||!['product','technical','cases'].includes(batch?.kind)||batch.accepted||
     !batch.digest||!Array.isArray(batch.files))return '';
  const originals=(run.artifacts||[]).filter(a=>a.nodeId===node.reviewSource&&a.attempt===source.attempt&&!a.stale);
  const refs=new Map(batch.files.map(f=>[f?.id,f?.sha256]));
  if(refs.size!==batch.files.length||originals.length!==refs.size)return '';
  if(batch.kind==='product'){
    if(!originals.some(a=>a.path?.startsWith('delivery/confirmed/prototypes/'))||
       !originals.some(a=>a.path?.startsWith('delivery/confirmed/requirements/')))return '';
  }else if(batch.kind==='cases'){
    if(!originals.length||originals.some(a=>a.runId!==run.id||!/^delivery\/confirmed\/cases\/(?!\.)(?!.*\/[.\/])[^\\:\r\n]+\.md$/.test(a.path)))return '';
  }else{
    // 只有明确声明无数据库变更时才允许没有 SQL，技术说明仍须完整交接。
    if(originals.some(a=>a.runId!==run.id||!/^delivery\/confirmed\/(technical\/.+\.md|sql\/.+\.sql)$/.test(a.path)))return '';
    if(originals.some(a=>a.path.startsWith('delivery/confirmed/sql/'))===(batch.noDatabaseChange===true))return '';
  }
  for(const a of originals){
    if(!a.id||!a.sha256||refs.get(a.id)!==a.sha256)return '';
    refs.delete(a.id);
  }
  return JSON.stringify([run.id,node.id,approvalExpectation(run,node.id),source.attempt,batch.kind,!!batch.noDatabaseChange,batch.digest,batch.files]);
}
function reviewBatchHTML(run,node,actions){
  const source=run.nodes[node.reviewSource],batch=source?.reviewBatch;
  const full=['product','technical','cases'].includes(batch?.kind),manifest=full?fullReviewManifest(run,node):'';
  const files=full&&!manifest?null:batch?.files?.map(ref=>(run.artifacts||[]).find(a=>a.id===ref.id&&a.nodeId===node.reviewSource&&a.attempt===source.attempt&&a.sha256===ref.sha256&&!a.stale));
  if(failedReviewPreviews.has(run)||source?.status!=='succeeded'||!files||batch.accepted||files.some(a=>!a)||(!files.length&&!batch.noDatabaseChange)){
    return '<p role="alert">无法核对本轮原件，请检查查看权限和文件版本。</p>'+actions.replace(/<button[^>]*data-approve=[^>]*>.*?<\/button>/g,'');
  }
  const roles={product:['design','prototype'],technical:['database','architecture'],cases:['cases']};
  const notes=[...new Set((roles[batch.kind]||[]).map(id=>deliveryReviewSummary(run,id)).filter(Boolean))];
  const template=document.createElement('template');
  const markdown=notes.join('\n\n').replace(/!?\[([^\]\n]+)\]\(([^)\n]+)\)/g,(_,label,path)=>{
    const file=files.find(a=>a.path===path);
    return file?label+'（'+file.path.slice('delivery/confirmed/'.length)+'）':label;
  });
  template.innerHTML=renderMarkdown(markdown,{copyCode:false});
  template.content.querySelectorAll('a,button,img,iframe,script,input').forEach(el=>el.replaceWith(el.textContent));
  const rows=files.sort((a,b)=>Number(isHTMLArtifact(b))-Number(isHTMLArtifact(a))).map(a=>{
    const [role,...parts]=a.path.split('/').slice(2);
    const label={prototypes:'体验原型',requirements:'需求说明',sql:'SQL 原件',technical:'技术说明',cases:'测试用例'}[role];
    const path=escapeHTML((label||role)+' · '+parts.join('/'));
    return `<div class="review-file">${full?'':`<label><input type="checkbox" checked data-keep="${escapeHTML(a.id)}" data-sha="${escapeHTML(a.sha256)}"> 保留</label>`}<button type="button" class="button ${isHTMLArtifact(a)?'primary':'ghost'} small" data-review-run="${escapeHTML(run.id)}" data-review-artifact="${escapeHTML(a.id)}">${path}</button></div>`;
  }).join('');
  const question=run.nodes[node.id]?.gateResult?.actionRequired;
  const scope=batch.kind==='product'?(run.executionContext?.parentRunId?'审核通过后交回完整交付流程。':'本次仅确认产品设计，审核通过后不会自动开始开发。'):'';
  const manifestData=full?` data-full-manifest="${escapeHTML(manifest)}"`:'';
  return `<section class="delivery-review"${manifestData} data-batch="${escapeHTML(batch.digest)}" data-expected="${escapeHTML(JSON.stringify(approvalExpectation(run,node.id)))}">
    ${batch.kind==='technical'&&batch.noDatabaseChange?'<p>无数据库变更。</p>':''}
    ${batch.kind==='cases'?'<p>请核对业务场景和预期结果。用例尚未执行。</p>':''}
    ${rows}<div class="markdown-body">${template.innerHTML}</div>
    ${question?'<p>'+escapeHTML(question)+'</p>':''}
    ${scope?`<p>${scope}</p>`:full?'':'<p>仅保留勾选的原件，未选文件将删除。</p>'}
    ${actions}<details><summary>审核要求与记录</summary>${approvalQuestionHTML(run.nodes[node.id],run,node,node.id)}${humanGateSectionsHTML(run.nodes[node.id])}</details></section>`;
}
function reviewSelection(button){
  const product=button?.closest('[data-product-package]');
  if(product){
    const run=cachedRun(button.dataset.approve);
    const node=run?.workflowSnapshot?.nodes?.find(n=>n.id===button.dataset.node);
    const version=configuredOriginalGate(run,node)?configuredReviewVersion(run,node):originalStageGate(node)?stageReviewVersion(run,node):productReviewVersion(run);
    if(!button.isConnected||button.disabled||!run||!product.dataset.version||product.dataset.version!==version){
      throw new Error(lfT('送审原件已变化，请刷新后重新核对。','Review files changed. Refresh and check again.'));
    }
  }
  const panel=button?.closest('[data-batch]');
  if(button?.closest('.ap-card')&&(!button.isConnected||!approvalListReady||
     (panel&&!approvalCardAllowed(button.dataset.approve,button.dataset.node)))){
    throw new Error(lfT('审核清单或权限已变化，请刷新后重新核对。','The review or your permissions changed. Refresh and check again.'));
  }
  if(product){
    const run=cachedRun(button.dataset.approve),node=run.workflowSnapshot?.nodes?.find(n=>n.id===button.dataset.node);
    if(configuredOriginalGate(run,node)||originalProductGate(node)||originalStageGate(node)){
      if(nodeDecisionBlock(run,node.id)||
         (button.closest('.ap-card')&&!approvalCardAllowed(run.id,node.id)))throw new Error(lfT('审核清单或权限已变化，请刷新后重新核对。','The review or your permissions changed. Refresh and check again.'));
      const batch=run.nodes[node.reviewSource].reviewBatch;
      return {expected:approvalExpectation(run,node.id),review:{digest:batch.digest,files:batch.files.map(({id,sha256})=>({id,sha256}))}};
    }
  }
  if(!panel)return {};
  if(panel.hasAttribute('data-full-manifest')){
    const run=cachedRun(button.dataset.approve),node=run?.workflowSnapshot?.nodes?.find(n=>n.id===button.dataset.node);
    const manifest=node&&fullReviewManifest(run,node);
    if(!manifest||panel.dataset.fullManifest!==manifest)throw new Error('审核清单已变化，请刷新后重新核对。');
    const batch=run.nodes[node.reviewSource].reviewBatch;
    if(batch.kind==='cases'&&nodeDecisionBlock(run,node.id))throw new Error(lfT('当前无权审核这批用例。','You cannot approve these test cases.'));
    return {expected:approvalExpectation(run,node.id),review:{digest:batch.digest,files:batch.files.map(({id,sha256})=>({id,sha256}))}};
  }
  return {expected:JSON.parse(panel.dataset.expected),review:{digest:panel.dataset.batch,files:Array.from(panel.querySelectorAll('[data-keep]:checked'),el=>({id:el.dataset.keep,sha256:el.dataset.sha}))}};
}
// The legacy product gate freezes the package, not the set of ancestor files.
// Native reviewSource batches keep their own manifest and approval protocol.
function packagedProductGate(run,node){
  const wf=run?.workflowSnapshot;
  return node?.id==='product-approval'&&node.type==='approval'&&!node.reviewSource&&
    wf?.edges?.some(e=>e.target===node.id&&e.source==='product-check')&&
    wf.nodes?.some(n=>n.id==='product-check'&&n.artifactOutputs?.some(a=>a.name==='product-package'));
}
function productReviewInputs(run){
  return [['product-check','product-package'],['product-draft','product-package'],['ui','ui-evidence'],['start','flow']].map(([id,name])=>{
    const step=run.nodes?.[id];
    const files=(run.artifacts||[]).filter(a=>a.nodeId===id&&a.name===name&&!a.stale&&a.attempt===step?.attempt);
    const a=files[0];
    if(step?.status!=='succeeded'||!step.attempt||files.length!==1||a.runId!==run.id||!a.id||!a.sha256||a.size>ARTIFACT_PREVIEW_MAX_BYTES)return null;
    return [a.id,a.sha256,a.attempt];
  });
}
// The check owns the manifest, but each original belongs to its own producer.
// Deleted workflow steps and earlier attempts remain in run history.
function originalProductGate(node){
  return node?.type==='approval'&&node.id==='product-approval'&&node.reviewSource==='product-check';
}
function originalStageGate(node){
  return node?.type==='approval'&&((node.id==='technical-approval'&&node.reviewSource==='technical')||
    (node.id==='test-plan-approval'&&node.reviewSource==='testplan'));
}
function reviewDocumentType(path='',media=''){
  return path.endsWith('.md')&&media==='text/markdown'||(path.endsWith('.sql')||path.endsWith('.txt'))&&media==='text/plain'||path.endsWith('.html')&&media==='text/html'||path.endsWith('.json')&&media==='application/json';
}
function configuredOriginalGate(run,node){
  return node?.type==='approval'&&run?.nodes?.[node.reviewSource]?.reviewBatch?.kind==='workflow-originals';
}
function configuredReviewFiles(run,node,accepted=false){
  if(!configuredOriginalGate(run,node))return null;
  const source=run.nodes[node.reviewSource],batch=source.reviewBatch;
  const specs=declaredReviewDocuments(run,node);
  if(!specs||source.status!=='succeeded'||!source.attempt||!!batch.accepted!==accepted||!batch.digest||!Array.isArray(batch.files)||new Set(batch.files.map(f=>f.id)).size!==batch.files.length)return null;
  const result=[];
  for(const [producer,name,path,type,required] of specs){
    const state=run.nodes[producer];
    if(state?.status!=='succeeded'||!Number.isSafeInteger(state.attempt)||state.attempt<1)return null;
    const matches=(run.artifacts||[]).filter(a=>a.nodeId===producer&&a.name===name&&a.attempt===state.attempt);
    if(!matches.length&&!required)continue;
    const a=matches[0],ref=batch.files[result.length];
    if(matches.length!==1||a.stale||!a.id||a.runId!==run.id||a.path!==path||a.mediaType!==type||a.repositoryDir||!Number.isSafeInteger(a.size)||a.size<1||a.size>ARTIFACT_PREVIEW_MAX_BYTES||a.id!==ref?.id||a.sha256!==ref.sha256||(run.artifacts||[]).filter(f=>f.id===a.id).length!==1)return null;
    result.push(a);
  }
  return result.length&&result.length===batch.files.length?result:null;
}
function configuredReviewVersion(run,node){
  const files=configuredReviewFiles(run,node);
  if(!files||!runAcceptsApproval(run)||run.nodes[node.id]?.status!=='waiting_approval')return '';
  return JSON.stringify([approvalIdentity(),run.id,node.id,approvalExpectation(run,node.id),run.nodes[node.reviewSource].reviewBatch,node.reviewDocuments,files]);
}
async function configuredReviewDocuments(run,node){
  const files=configuredReviewFiles(run,node);
  if(!files)throw new Error('Invalid workflow originals');
  return Promise.all(files.map(async a=>{
    const response=await fetch(runArtifactURL(run.id,a.id),{cache:'no-store',redirect:'error'});
    if(!response.ok)throw new Error('Missing workflow original');
    const bytes=await response.arrayBuffer();
    const hash=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),n=>n.toString(16).padStart(2,'0')).join('');
    if(bytes.byteLength!==a.size||hash!==a.sha256)throw new Error('Changed workflow original');
    return {title:a.path.split('/').pop(),source:new TextDecoder('utf-8',{fatal:true}).decode(bytes),markdown:a.mediaType==='text/markdown',html:a.mediaType==='text/html',sql:a.path.endsWith('.sql')};
  }));
}
// Resolve only named outputs from the frozen graph. A display selector never
// accepts a path, nor grants access beyond the authoritative receipt below.
function declaredReviewDocuments(run,node){
  if(!Array.isArray(node.reviewDocuments)||node.reviewDocuments.length>32)return null;
  const nodes=run.workflowSnapshot?.nodes||[],edges=run.workflowSnapshot?.edges||[];
  const upstream=new Set([node.id]);
  for(const id of upstream)for(const edge of edges)if(edge.target===id)upstream.add(edge.source);
  if(!upstream.has(node.reviewSource))return null;
  const selected=[],seen=new Set(),paths=new Set();
  for(const ref of node.reviewDocuments){
    const sources=nodes.filter(n=>n.id===ref?.nodeId),key=JSON.stringify([ref?.nodeId,ref?.name]);
    if(sources.length!==1||!upstream.has(ref.nodeId)||ref.nodeId===node.id||!ref.name||seen.has(key)||sources[0].executionScope==='repositories')return null;
    seen.add(key);
    const outputs=sources[0].artifactOutputs||[],matches=outputs.filter(a=>a.name===ref.name),a=matches[0];
    if(matches.length!==1||typeof a.path!=='string'||a.path.length>450||/^\//.test(a.path)||/[\\:\x00\r\n*?\[]/.test(a.path)||a.path.split('/').some(p=>!p||p==='.'||p==='..')||
       !reviewDocumentType(a.path,a.mediaType)||paths.has(a.path)||outputs.some(o=>o.name!==ref.name&&o.path===a.path))return null;
    paths.add(a.path);
    if(run.nodes?.[node.reviewSource]?.reviewBatch?.noDatabaseChange===true&&node.id==='technical-approval'&&ref.nodeId==='database'&&ref.name==='database-ddl')continue;
    selected.push([ref.nodeId,ref.name,a.path,a.mediaType,!!a.required]);
  }
  return selected.length?selected:null;
}
function originalStageFiles(run,node,accepted=false){
  const source=run.nodes?.[node?.reviewSource],batch=source?.reviewBatch;
  const technical=node?.id==='technical-approval';
  if(!originalStageGate(node)||source?.status!=='succeeded'||!source.attempt||
     batch?.kind!==(technical?'technical-originals':'case-originals-v2')||!!batch.accepted!==accepted||
     !batch.digest||!Array.isArray(batch.files))return null;
  const specs=technical?[
    ['database','database-design','dba/表设计.md','text/markdown'],
    ...(batch.noDatabaseChange===true?[]:[['database','database-ddl','dba/建表.sql','text/plain']]),
    ['database','database-evidence','dba/evidence.json','application/json'],
    ['technical','technical-evidence','tech/evidence.json','application/json'],
  ]:[['testplan','test-plan','testplan/测试用例.md','text/markdown'],['testplan','test-plan-evidence','testplan/evidence.json','application/json']];
  if(node.reviewDocuments?.length){
    const selected=declaredReviewDocuments(run,node);
    if(!selected)return null;
    for(const [producer,name,path,type] of selected){
      const existing=specs.find(s=>s[0]===producer&&s[1]===name);
      if(existing){if('.loopforge-delivery/draft/'+existing[2]!==path||existing[3]!==type)return null}
      else specs.push([producer,name,path,type,path]);
    }
  }
  if(batch.files.length!==specs.length||new Set(batch.files.map(f=>f.id)).size!==specs.length)return null;
  if(technical&&batch.noDatabaseChange===true&&(run.artifacts||[]).some(a=>a.nodeId==='database'&&a.name==='database-ddl'&&a.attempt===run.nodes.database?.attempt&&!a.stale))return null;
  const files=[];
  for(const [i,[producer,name,path,type,declaredPath]] of specs.entries()){
    const state=run.nodes[producer],ref=batch.files[i];
    if(!run.workflowSnapshot?.nodes?.some(n=>n.id===producer)||state?.status!=='succeeded'||!Number.isSafeInteger(state.attempt)||state.attempt<1)return null;
    const candidates=(run.artifacts||[]).filter(a=>a.nodeId===producer&&a.name===name&&a.attempt===state.attempt&&!a.stale);
    const a=candidates[0];
    if(candidates.length!==1||!a.id||!a.sha256||a.id!==ref?.id||a.sha256!==ref.sha256||a.runId!==run.id||a.path!==(declaredPath||'.loopforge-delivery/draft/'+path)||a.mediaType!==type||a.repositoryDir||!Number.isSafeInteger(a.size)||a.size<1||a.size>ARTIFACT_PREVIEW_MAX_BYTES||(run.artifacts||[]).filter(f=>f.id===a.id).length!==1)return null;
    files.push(a);
  }
  return files;
}
function stageReviewVersion(run,node){
  if(!run||!node||!runAcceptsApproval(run)||run.nodes?.[node.id]?.status!=='waiting_approval')return '';
  const files=originalStageFiles(run,node),batch=run.nodes?.[node.reviewSource]?.reviewBatch;
  return files?JSON.stringify([approvalIdentity(),run.id,node.id,approvalExpectation(run,node.id),batch.kind,batch.digest,!!batch.noDatabaseChange,node.reviewDocuments,files.map(a=>[a.id,a.sha256,a.attempt,a.size,a.nodeId,a.name,a.path,a.mediaType])]):'';
}
async function stageReviewDocuments(run,node){
  const files=originalStageFiles(run,node);
  if(!files)throw new Error('Invalid stage originals');
  const texts=await Promise.all(files.map(async a=>{
    const res=await fetch(runArtifactURL(run.id,a.id),{cache:'no-store',redirect:'error'});
    if(!res.ok)throw new Error('Missing stage original');
    const bytes=await res.arrayBuffer();
    const hash=Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),n=>n.toString(16).padStart(2,'0')).join('');
    if(bytes.byteLength!==a.size||hash!==a.sha256)throw new Error('Changed stage original');
    return new TextDecoder('utf-8',{fatal:true}).decode(bytes);
  }));
  if(node.reviewDocuments?.length){
    const selected=declaredReviewDocuments(run,node);
    if(!selected)throw new Error('Invalid display originals');
    return selected.map(([producer,name,path,type])=>{
      const index=files.findIndex(a=>a.nodeId===producer&&a.name===name&&a.path===path&&a.mediaType===type);
      if(index<0||!texts[index].trim())throw new Error('Missing display original');
      return {title:path.split('/').pop(),source:texts[index],markdown:type==='text/markdown',sql:path.endsWith('.sql')};
    });
  }
  const labels={'database-design':'表设计','database-ddl':'SQL 原件','technical-evidence':'技术方案','test-plan':'测试用例'};
  return files.flatMap((a,i)=>labels[a.name]?[{title:labels[a.name],source:a.mediaType==='application/json'?JSON.stringify(JSON.parse(texts[i]),null,2):texts[i]}]:[]);
}
function originalProductInputs(run){
  const source=run.nodes?.['product-check'],batch=source?.reviewBatch;
  const current=id=>run.workflowSnapshot?.nodes?.some(n=>n.id===id)&&
    run.nodes[id]?.status==='succeeded'&&Number.isSafeInteger(run.nodes[id].attempt)&&run.nodes[id].attempt>0;
  if(!current('product-check')||batch?.kind!=='product-originals'||batch.accepted||
     !batch.digest||!Array.isArray(batch.files)||batch.files.length!==(batch.noUI===true?1:2))return null;
  const gate=run.nodes['product-approval'];
  if(!runAcceptsApproval(run)||gate?.status!=='waiting_approval'||!Number.isSafeInteger(gate.attempt)||gate.attempt<=0)return null;
  if(batch.noUI&&(run.artifacts||[]).some(a=>a.nodeId==='ui'&&a.name==='prototype'&&a.attempt===run.nodes.ui?.attempt&&!a.stale))return null;
  const inputs=[];
  for(const [i,ref] of batch.files.entries()){
    const [id,name,path,type]=i===0?['product-stage','product','product/PRD.md','text/markdown']:['ui','prototype','prototype/index.html','text/html'];
    if(!current(id)||!ref?.id||!ref.sha256)return null;
    const files=(run.artifacts||[]).filter(a=>a.nodeId===id&&a.attempt===run.nodes[id].attempt&&!a.stale&&a.name===name);
    const a=files[0];
    if(files.length!==1||a.runId!==run.id||a.id!==ref.id||a.sha256!==ref.sha256||
       a.path!=='.loopforge-delivery/draft/'+path||a.mediaType!==type||a.repositoryDir||
       !Number.isSafeInteger(a.size)||a.size<=0||a.size>ARTIFACT_PREVIEW_MAX_BYTES||
       run.artifacts.filter(f=>f.id===a.id).length!==1)return null;
    inputs.push([a.id,a.sha256,a.attempt,a.size]);
  }
  return inputs;
}
function productReviewVersion(run){
  if(!run)return '';
  if(originalProductGate(run.workflowSnapshot?.nodes?.find(n=>n.id==='product-approval'))){
    const files=originalProductInputs(run),source=run.nodes['product-check'];
    return files?JSON.stringify([approvalIdentity(),run.id,approvalExpectation(run,'product-approval'),source.attempt,source.reviewBatch.digest,files]):'';
  }
  return JSON.stringify([approvalIdentity(),run.id,approvalExpectation(run,'product-approval'),productReviewInputs(run)]);
}
async function productReviewDocuments(run){
  const check=ok=>{if(!ok)throw new Error('Invalid product review')};
  const sha=async bytes=>Array.from(new Uint8Array(await crypto.subtle.digest('SHA-256',bytes)),n=>n.toString(16).padStart(2,'0')).join('');
  const utf8=new TextEncoder();
  const originals=originalProductGate(run.workflowSnapshot?.nodes?.find(n=>n.id==='product-approval'));
  const inputs=originals?originalProductInputs(run):productReviewInputs(run);
  check(inputs?.every(Boolean));
  const texts=await Promise.all(inputs.map(async ([id,digest,,size])=>{
    const res=await fetch(runArtifactURL(run.id,id),{cache:'no-store',redirect:'error'});
    check(res.ok);
    const bytes=await res.arrayBuffer();
    check(bytes.byteLength<=ARTIFACT_PREVIEW_MAX_BYTES&&await sha(bytes)===digest);
    check(!originals||bytes.byteLength===size);
    return new TextDecoder('utf-8',{fatal:true}).decode(bytes);
  }));
  if(originals){
    const [prd,html]=texts;
    check(prd.trim());
    const docs=[{title:lfT('需求说明','Requirements'),source:prd}];
    if(html!==undefined){
      check(/<html\b/i.test(html)&&/<body\b/i.test(html));
      docs.push({title:lfT('体验原型','Interactive prototype'),source:html,html:true});
    }
    return docs;
  }
  const [pack,draft,ui,flow]=texts.map(text=>JSON.parse(text));
  // Match the compact sorted JSON used by product-freeze. Reject mismatches
  // rather than substituting an older standalone HTML attachment.
  const canonical=v=>Array.isArray(v)?'['+v.map(canonical).join(',')+']':
    v&&typeof v==='object'?'{'+Object.keys(v).sort().map(k=>JSON.stringify(k)+':'+canonical(v[k])).join(',')+'}':JSON.stringify(v);
  const {productUIDigest,uiDocuments,...body}=pack;
  check(await sha(utf8.encode(canonical({ ...body,uiDocuments })))===productUIDigest);
  const {productDigest,...original}=draft;
  check(await sha(utf8.encode(canonical(original)))===productDigest&&canonical(body)===canonical({...draft,ui})&&
    ui.productDigest===productDigest&&ui.flowId===draft.flowId);
  const prd=pack.documents?.product;
  check(typeof prd==='string'&&prd.trim()&&Object.keys(draft.documents).length===1&&ui.status==='ready');
  const owner=run.executionContext?.workspaceRunId||run.id;
  check(flow.flowId&&flow.flowId===draft.flowId&&flow.workspaceRunId===owner&&
    ui.identity?.sourceRunId===run.id&&ui.identity.workspaceRunId===owner&&ui.identity.issueKey===flow.issueKey);
  const docs=[{title:lfT('需求说明','Requirements'),source:prd}];
  const ids=ui.acceptanceIds,items=ui.interactionEvidence;
  check(Array.isArray(ids)&&Array.isArray(items)&&flow.issueKey);
  if(ui.uiRequired===false){
    check(ui.reason?.trim()&&uiDocuments&&!Array.isArray(uiDocuments)&&typeof uiDocuments==='object'&&Object.keys(uiDocuments).length===0&&!ids.length&&!items.length);
    return docs;
  }
  const html=uiDocuments.prototype;
  check(ui.uiRequired===true&&Object.keys(uiDocuments).length===1&&typeof html==='string'&&utf8.encode(html).length<250000&&/<html\b/i.test(html)&&/<body\b/i.test(html));
  const digest=await sha(utf8.encode(html)),generation=ui.prototype?.generation;
  const matches=v=>v?.prototypeSha256===digest&&v.generation===generation;
  const receipts=ui.verification?.browser?.receipts;
  check(Array.isArray(receipts)&&receipts.every((r,i)=>Number.isSafeInteger(r.sequence)&&
    r.sequence>(i?receipts[i-1].sequence:0)&&r.sha256===digest&&r.generation===generation&&r.action?.trim()&&
    (r.visibleText?.trim()||r.controls?.length))&&[1280,1600].every(w=>receipts.some(r=>r.viewport?.width===w)));
  const sequences=new Set(receipts.map(r=>r.sequence));
  check(Number.isInteger(generation)&&generation>0&&ui.prototype.sha256===digest&&matches(ui.verification?.browser)&&
    ids.length&&new Set(ids).size===ids.length&&ids.every(id=>draft.product.acceptance.some(a=>a.id===id)&&items.some(i=>i.acceptanceId===id))&&
    items.every(i=>ids.includes(i.acceptanceId)&&matches(i)&&i.action?.trim()&&i.result?.trim()&&i.verificationStatus?.trim()&&
      Array.isArray(i.evidenceSequences)&&i.evidenceSequences.length&&i.evidenceSequences.every(n=>sequences.has(n))));
  docs.push({title:lfT('体验原型','Interactive prototype'),source:html,html:true});
  return docs;
}
function bindProductPackage(panel){
  if(panel.dataset.bound)return;
  panel.dataset.bound='1';
  const run=cachedRun(panel.dataset.productPackage),list=panel.querySelector('[data-product-documents]');
  const accept=panel.querySelector('[data-approve]');
  const nodeId=panel.dataset.originalGate||'product-approval';
  const definition=value=>value?.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  const configured=configuredOriginalGate(run,definition(run)),stage=originalStageGate(definition(run));
  const version=value=>configured?configuredReviewVersion(value,definition(value)):stage?stageReviewVersion(value,definition(value)):productReviewVersion(value);
  const current=()=>panel.isConnected&&panel.dataset.version&&panel.dataset.version===version(cachedRun(panel.dataset.productPackage));
  const fail=()=>{
    if(accept)accept.disabled=true;
    list.textContent=lfT('无法核对本轮送审原件，请刷新或退回补齐。','Cannot verify the current originals. Refresh or request revisions.');
  };
  if(!run||!current())return fail();
  (configured?configuredReviewDocuments(run,definition(run)):stage?stageReviewDocuments(run,definition(run)):productReviewDocuments(run)).then(docs=>{
    if(!current())return fail();
    list.replaceChildren();
    for(const doc of docs){
      const button=document.createElement('button');
      button.type='button';
      button.className='button ghost small';
      button.textContent=doc.title;
      button.onclick=()=>{
        if(!current())return fail();
        openArtifactPreview({title:doc.title,icon:doc.html?'HTML':doc.sql?'SQL':'MD',details:[],loading:'',opener:button});
        const host=$('#artifactPreview');
        const view=document.createElement(doc.html?'iframe':'pre');
        view.className=doc.html?'issue-proto-frame':'artifact-content';
        view.title=doc.title;
        if(doc.html){
          host.replaceChildren(view);
          mountSandboxedHtmlFrame(view,{source:doc.source});
        }else{
          const body=document.createElement('div');
          body.className='artifact-body';
          if(doc.markdown){
            body.classList.add('markdown-body');
            body.innerHTML=renderMarkdown(doc.source,{copyCode:false});
            body.querySelectorAll('a,img,iframe,script,object,embed,form,input,button,style,link,meta').forEach(el=>el.replaceWith(el.textContent||''));
          }else{
            view.setAttribute('data-i18n-data','');
            if(doc.sql)view.setAttribute('data-language','sql');
            view.textContent=doc.source;
            body.append(view);
          }
          host.replaceChildren(body);
        }
      };
      list.append(button);
    }
    if(!configured&&!stage&&docs.length===1)list.append(lfT('本轮不涉及界面。','No UI is required for this review.'));
    if(accept){
      // The run detail normally posts directly. Use the same expected attempt
      // and stale-card check as the approval inbox for this package.
      accept.onclick=()=>approveRun(run.id,accept.dataset.node,accept);
      accept.disabled=false;
    }
  }).catch(fail);
}

function deliveryReviewHTML(run,node,nr,actions){
  if(configuredOriginalGate(run,node)&&nr?.status==='waiting_approval'&&!run.pauseRequested&&!turnsExhausted(nr)){
    return `<section data-product-package="${escapeHTML(run.id)}" data-original-gate="${escapeHTML(node.id)}" data-version="${escapeHTML(configuredReviewVersion(run,node))}">${approvalQuestionHTML(nr,run,node,node.id)}<div class="approval-artifacts" data-product-documents role="status">${lfT('正在核对送审原件…','Verifying originals…')}</div>${actions.replace('data-approve=', 'disabled data-approve=')}${humanGateSectionsHTML(nr)}</section>`;
  }
  if(originalStageGate(node)&&nr?.status==='waiting_approval'&&!run.pauseRequested&&!turnsExhausted(nr)){
    return `<section data-product-package="${escapeHTML(run.id)}" data-original-gate="${escapeHTML(node.id)}" data-version="${escapeHTML(stageReviewVersion(run,node))}">
      <div class="approval-artifacts" data-product-documents role="status">${lfT('正在核对送审原件…','Verifying originals…')}</div>
      ${actions.replace('data-approve=', 'disabled data-approve=')}${humanGateSectionsHTML(nr)}</section>`;
  }
  if((originalProductGate(node)||packagedProductGate(run,node))&&nr?.status==='waiting_approval'&&!run.pauseRequested&&!turnsExhausted(nr)){
    return `<section data-product-package="${escapeHTML(run.id)}" data-version="${escapeHTML(productReviewVersion(run))}">
      ${approvalQuestionHTML(nr,run,node,node.id)}
      <div class="approval-artifacts" data-product-documents role="status">${lfT('正在核对送审原件…','Verifying originals…')}</div>
      ${actions.replace('data-approve=', 'disabled data-approve=')}${humanGateSectionsHTML(nr)}</section>`;
  }
  if(node?.reviewSource&&!run.pauseRequested&&nr?.status==='waiting_approval')return reviewBatchHTML(run,node,actions);
  const stage=deliveryReviewStage(run);
  if(!stage||!node||run.pauseRequested||turnsExhausted(nr)||nr?.status!=='waiting_approval')return '';
  if(stage==='testing'&&node.id==='test'){
    const ask=nr.gateResult?.actionRequired||nr.gateResult?.reason;
    const pending=run.executionContext?.parentRunId?'测试结果通过核验后，由完整交付流程继续。':'本次只执行测试，结束后不会自动进入 05 验收。';
    return `<section class="delivery-review"><b>04 功能测试 · 测试未完成，等待处理</b>
      ${ask?`<p>${escapeHTML(ask)}</p>`:'<p>尚无具体补测说明，请核对本轮执行记录。</p>'}
      <p>${nodeDecisionBlock(run,node.id)?'请有权限的处理人核对测试阻塞。':'请核对阻塞原因，补充信息后重新测试。'}${pending}</p>
      ${actions}<details><summary>原始说明与测试记录</summary>${approvalQuestionHTML(nr,run,node,node.id)}${approvalReviewLinksHTML(run,node)}${humanGateSectionsHTML(nr)}</details></section>`;
  }
  if(stage==='delivery'&&node.id==='accept'){
    const labels={'delivery/development.json':'受测提交','delivery/results.json':'实测结果','delivery/routing.json':'测试结论'};
    const evidence=run.approvalOnly?[]:(run.artifacts||[]).filter(a=>!a.stale&&(labels[a.path]||a.path?.startsWith('delivery/confirmed/')));
    const links=evidence.map(a=>`<button class="button ghost small" data-review-run="${escapeHTML(run.id)}" data-review-artifact="${escapeHTML(a.id)}">${escapeHTML(labels[a.path]||a.path.slice(19))}</button>`).join('');
    const ready=run.nodes.environment?.status==='succeeded';
    return `<section class="delivery-review"><b>05 最终验收 · 等待授权人核对受测版本</b>
      <p>${ready?'验收环境检查已完成。':'当前页面没有可核实的环境检查记录。'}${links?'请核对以下交接材料和实际功能。':'本页暂无可查看的受测文件，请先核实测试运行和实际环境。'}</p>
      <div class="approval-artifacts">${links}</div>
      ${!run.approvalOnly&&runPreviewDeclared(run)?`<button type="button" class="button ghost small" data-delivery-preview="${escapeHTML(run.id)}" hidden>打开验收系统</button>`:''}
      ${actions}<details><summary>验收要求与记录</summary>${approvalQuestionHTML(nr,run,node,node.id)}${humanGateSectionsHTML(nr)}</details></section>`;
  }
  const product=stage==='product'&&node.id==='review'&&node.type==='approval';
  const steps=run.workflowSnapshot?.nodes||[];
  const upstream=new Set([node.id]);
  const edges=run.workflowSnapshot?.edges||[];
  for(const id of upstream)for(const edge of edges)if(edge.target===id)upstream.add(edge.source);
  if(!edges.length)for(const step of steps.slice(0,steps.findIndex(n=>n.id===node.id)))upstream.add(step.id);
  const current=[],records=[],history=[],other=[];
  for(const step of steps){
    if(!upstream.has(step.id))continue;
    const state=run.nodes?.[step.id];
    const files=(run.artifacts||[]).filter(a=>a.nodeId===step.id);
    const groups=nodeArtifactGroups(files,state||{});
    history.push(...groups.history,...groups.retrospectives);
    for(const a of groups.current){
      if(!state||!(step.id===node.id||state.status==='succeeded'))history.push(a);
      else if(/(^|\/)decision\.md$/.test(a.path))records.push(a);
      else if(deliveryReviewTitle(stage,a)&&(!product||['design','prototype'].includes(a.nodeId)))current.push(a);
      else other.push(a);
    }
  }
  const button=(a,label,primary=false)=>`<button type="button" class="button ${primary?'primary':'ghost'} small" data-review-run="${escapeHTML(run.id)}" data-review-artifact="${escapeHTML(a.id)}" ${product&&a===proto?'data-product-review':''} title="${escapeHTML(a.path||a.name)}">${escapeHTML(label)}</button>`;
  const group=(title,items)=>items.length?`<details class="approval-evidence"><summary>${title} · ${items.length}</summary><div class="approval-artifacts">${items.map(a=>button(a,[steps.find(n=>n.id===a.nodeId)?.name||a.nodeId,a.attempt?'第 '+a.attempt+' 次':'轮次未知',a.path||a.name].join(' · '))).join('')}</div></details>`:'';
  const proto=product&&current.find(a=>a.nodeId==='prototype'&&deliveryReviewTitle(stage,a)==='查看交互原型'&&isHTMLArtifact(a));
  const prd=product&&current.find(a=>a.nodeId==='design'&&deliveryReviewTitle(stage,a)==='查看需求说明');
  if(product)other.push(...current.filter(a=>a!==proto&&a!==prd));
  const cases=stage==='architecture'&&node.id==='cases-review';
  if(cases){
    const support=current.filter(a=>a.nodeId!=='cases'||deliveryReviewTitle(stage,a)!=='测试用例');
    other.push(...support);
    for(const a of support)current.splice(current.indexOf(a),1);
  }
  const summaryIds=product?[proto&&'prototype',prd&&'design']:[node.id,...new Set(current.map(a=>a.nodeId))];
  const summaries=[...new Set(summaryIds.filter(Boolean).map(id=>deliveryReviewSummary(run,id)).filter(Boolean))];
  const lines=summaries.flatMap(s=>s.split(/\r?\n/)).filter(s=>s.trim());
  const summary=lines.length?`<b>${product?'本次设计包含':cases?'计划检查的场景与预期':'本次成果'}</b><ul class="callout-findings">${lines.map(s=>`<li>${escapeHTML(s.replace(/^[-*•] +/,''))}</li>`).join('')}</ul>`:'<p>本轮没有提供业务摘要，请查看原件。</p>';
  const request=String(nr.gateResult?.actionRequired||'').trim();
  const tech=stage==='architecture'&&['architecture','database','schema-review'].includes(node.id);
  const preview=['development','delivery'].includes(stage)&&!run.approvalOnly&&runPreviewDeclared(run)
    ?`<button type="button" class="button ghost small" data-delivery-preview="${escapeHTML(run.id)}" hidden>${stage==='development'?'查看运行预览':'打开验收系统'}</button>`:'';
  const diff=stage==='development'&&!run.approvalOnly&&run.nodes?.commit?.status==='succeeded'
    ?`<span data-delivery-diff="${escapeHTML(run.id)}"></span>`:'';
  const instructions=cases?'这里审核的是测试计划，尚无实测结论。请核对场景和预期，遗漏时退回补充。通过后归档本阶段方案和用例。':tech&&node.id==='architecture'?'请技术审核人核对实现方案和工程规范。通过后继续准备测试用例。':node.taskPrompt||'请核对本轮成果。';
  const links=product?[proto,prd].filter(Boolean):current;
  const missing=product?(!proto?'<p role="alert">没有可核对的本轮原型，请检查交付物或退回修改。</p>':'')+(!prd?'<p>本轮需求说明不可用。</p>':''):!links.length?'<p>本轮暂无可预览的成果。</p>':'';
  const status=product?(proto?'交互原型已做好，可体验页面操作。原型不代表功能已上线。':'产品设计正在等待审核。')+(run.executionContext?.parentRunId?'通过后将交回上级流程。':'通过后归档本阶段成果，不会自动开始开发。'):'';
  const references=group('技术资料与上下文',other)+group('此前的处理记录',records)+group('历史版本与复盘',history);
  const original=approvalQuestionHTML(nr,run,node,node.id)+humanGateSectionsHTML(nr);
  const files=links.map((a,i)=>button(a,cases?'查看测试用例':deliveryReviewTitle(stage,a),!tech&&i===0)).join('');
  const controls=product&&proto&&!nodeDecisionBlock(run,node.id)?'':actions;
  return `<div class="delivery-review">
    ${stage==='delivery'&&node.id==='accept'?'<b>05 最终验收 · 等待授权人核对受测版本</b>':''}
    ${status?`<p>${status}</p>`:''}${summary}

    ${product?'<p><b>请重点确认</b>　页面布局是否符合预期、操作是否顺手、业务规则是否正确。</p>':`<p>${escapeHTML(instructions)}</p>`}
    ${request&&!tech?`<p><b>需要决定的问题</b> ${escapeHTML(request)}</p>`:''}
    ${missing}<div class="approval-artifacts">${tech?'':files}${preview}</div>
    <details class="approval-evidence"><summary>${tech?'其他审核资料':'查看审核要求与技术资料'}</summary>
      ${tech?`<div class="approval-artifacts">${files}</div>`:''}${references}${original}${diff}
      ${!controls&&product?actions:''}
    </details>
    ${tech&&controls?`<details><summary>核对要求并处理</summary>${request?`<p>${escapeHTML(request)}</p>`:''}${controls}</details>`:controls}
  </div>`;
}
// The preview is read-only until the reviewer opens the separate decision controls.
// Bind the expected attempt to what they actually saw, never a newer cached round.
function bindProductDecision(host,run,artifact,opener){
  if(!opener?.hasAttribute('data-product-review')||deliveryReviewStage(run)!=='product')return;
  const node=run.workflowSnapshot.nodes.find(n=>n.id==='review'&&n.type==='approval');
  const expected=approvalExpectation(run,'review');
  if(!node||!runAcceptsApproval(run)||expected?.status!=='waiting_approval'||nodeDecisionBlock(run,'review'))return;
  const target=reworkTarget(node,run.workflowSnapshot.nodes,run.workflowSnapshot);
  const bar=document.createElement('details');
  bar.className='product-decision';
  bar.setAttribute('data-human-context-root','');
  bar.innerHTML=`<summary>审核本版原型</summary>
    <div class="approval-artifacts">${target?`<button type="button" class="button ghost small" data-product-return data-target="${escapeHTML(target.id)}" data-target-name="${escapeHTML(target.name)}">需要修改</button>`:''}
    <button type="button" class="button primary small" data-product-pass>通过产品审核</button></div>`;
  host.append(bar);
  bar.onclick=async event=>{
    const button=event.target.closest('button');
    if(!button||button.disabled)return;
    const latest=cachedRun(run.id);
    if(!latest||!runAcceptsApproval(latest)||nodeDecisionBlock(latest,'review')||
       JSON.stringify(approvalExpectation(latest,'review'))!==JSON.stringify(expected)||
       !latest.artifacts?.some(a=>a.id===artifact.id&&!a.stale)){
      toast('审核内容已变化，请刷新后查看本轮原型。','err');return;
    }
    $('#artifactModal').close();
    if(button.hasAttribute('data-product-return'))await rejectRun(run.id,'review',button);
    else await approveRun(run.id,'review',button);
  };
}
function approvalArtifactLinksHTML(run,node) {
  if (!node?.id || !run?.artifacts?.length) return '';
  const snapshot = run.workflowSnapshot || {};
  const incoming = new Map();
  for (const edge of snapshot.edges || []) {
    if (!incoming.has(edge.target)) incoming.set(edge.target, []);
    incoming.get(edge.target).push(edge.source);
  }
  const upstream = new Set([node.id]);
  for (const id of upstream) {
    for (const source of incoming.get(id) || []) upstream.add(source);
  }
  // Old linear snapshots may omit edges. The immediately preceding step is
  // also used by the approval explanation for those snapshots.
  if (!incoming.size) {
    const steps = snapshot.nodes || [];
    const index = steps.findIndex(step => step.id === node.id);
    if (index > 0) upstream.add(steps[index-1].id);
  }
  // A request for UI input precedes packaging. Only show current design files.
  const uiQuestion=node.id==='ui'&&snapshot.nodes?.some(n=>originalProductGate(n)||packagedProductGate(run,n));
  const links = run.artifacts.filter(artifact => {
    if(uiQuestion&&!((artifact.nodeId==='ui'&&artifact.name==='prototype'&&isHTMLArtifact(artifact))||
      (artifact.nodeId==='product-stage'&&artifact.name==='product'&&isMarkdownArtifact(artifact))))return false;
    if(uiQuestion&&(!artifact.attempt||artifact.attempt!==run.nodes?.[artifact.nodeId]?.attempt||artifact.runId!==run.id))return false;
    if (!upstream.has(artifact.nodeId)||artifact.stale||isRunRetrospectiveArtifact(artifact)) return false;
    const step = run.nodes?.[artifact.nodeId];
    return (artifact.nodeId === node.id || step?.status === 'succeeded') &&
      (!step?.attempt || !artifact.attempt || step.attempt === artifact.attempt);
  });
  if (!links.length) return '';
  const isHtml = artifact => typeof isHTMLArtifact === 'function' && isHTMLArtifact(artifact);
  const htmlLinks = links.filter(isHtml);
  const inlineProtos = htmlLinks.slice(0, 3).map(artifact => {
    const previewUrl = `/api/runs/${encodeURIComponent(run.id)}/artifacts/${encodeURIComponent(artifact.id)}`;
    return `<details class="approval-proto-details" data-approval-proto-url="${escapeHTML(previewUrl)}" data-approval-proto-title="${escapeHTML(artifactDeliveryName(artifact)||artifact.path||'HTML 原型预览')}">
      <summary>
        <span class="req-asset-kind-pill" data-kind="html">HTML 原型</span>
        <span>${escapeHTML(artifactDeliveryName(artifact))}</span>
        <span class="approval-proto-hint">展开交互预览</span>
      </summary>
      <div class="approval-proto-body"></div>
    </details>`;
  }).join('');
  return `<div class="callout-section"><strong class="callout-label">待审交付物</strong><div class="approval-artifacts">
    ${links.map(artifact => `<button type="button" class="button ghost small" data-review-run="${escapeHTML(run.id)}" data-review-artifact="${escapeHTML(artifact.id)}" title="${escapeHTML(artifact.path||artifact.name)}">${huiIcon(isHtml(artifact)?'globe':'doc')}<span data-i18n-data>${escapeHTML(artifactDownloadName(artifact))}</span>${isHtml(artifact)?'<span class="req-asset-kind-pill" data-kind="html">HTML 原型</span>':''}</button>`).join('')}
  </div>${inlineProtos}</div>`;
}
function approvalReviewLinksHTML(run,node){
  const artifacts=approvalArtifactLinksHTML(run,node);
  const hasRepositories=(run?.repositories||[]).length||run?.repository?.repositoryId||run?.repository?.name;
  const diff=hasRepositories?`<button type="button" class="button ghost small" data-review-diff="${escapeHTML(run.id)}" data-i18n-data>${huiIcon('doc')}${lfT('查看已提交的代码变更','Review committed code changes')}</button>`:'';
  return artifacts||diff?`<div class="approval-review-links">${artifacts}${diff}</div>`:'';
}
function bindReviewArtifactActions(root,run) {
  root.querySelectorAll('[data-product-package]').forEach(bindProductPackage);

  root.querySelectorAll('[data-delivery-preview]').forEach(async button=>{
    if(button.onclick)return;
    const id=button.dataset.deliveryPreview;
    button.onclick=()=>{state.runDetailTab='preview';switchView('runs');showRunDetail(id)};
    try{
      const info=await api(`/api/runs/${encodeURIComponent(id)}/preview`,{silent:true});
      if(info?.status==='ready')button.hidden=false;
    }catch{/* No accessible preview. */}
  });
  root.querySelectorAll('[data-delivery-diff]').forEach(el=>{
    const details=el.closest('details');
    details.ontoggle=async()=>{
      if(!details.open||el.childElementCount)return;
      const id=el.dataset.deliveryDiff;
      try{
        const sections=await api(`/api/runs/${encodeURIComponent(id)}/workspace/diff?base=recorded`,{silent:true});
        if(!Array.isArray(sections)||!sections.some(s=>!s.problem&&s.diff?.trim()))return;
        el.innerHTML='<button type="button" class="button ghost small">查看已提交的代码变更</button>';
        el.firstElementChild.onclick=()=>previewReviewDiff(id,el.firstElementChild);
      }catch{/* No accessible committed changes. */}
    };
  });
  root.querySelectorAll('[data-review-diff]').forEach(button=>{
    button.onclick=()=>previewReviewDiff(button.dataset.reviewDiff,button);
  });
  root.querySelectorAll('[data-review-artifact]').forEach(button => {
    button.onclick = async () => {
      const {reviewRun,reviewArtifact} = button.dataset;
      let current = [run,cachedRun(reviewRun),...(state.approvalItems || [])].find(item =>
        item?.id === reviewRun && item.artifacts?.some(artifact => artifact.id === reviewArtifact));
      try {
        if (!current) current = await api(`/api/runs/${encodeURIComponent(reviewRun)}`,{silent:true});
        if (!current?.artifacts?.some(artifact => artifact.id === reviewArtifact)) throw new Error('待审交付物已更新，请刷新后重试');
        await previewArtifact(current,reviewArtifact,button);
        // 预览组件自行处理读取失败并提供重试。旧清单须刷新核对后才能通过。
        const panel=button.closest('.ap-card [data-batch]');
        if(panel&&$('#artifactPreview [data-retry-artifact]')){
          failedReviewPreviews.add(current);
          panel.querySelector('[data-approve]')?.setAttribute('disabled','');
          toast(lfT('原件加载失败，请刷新后重新核对。','Could not load the original. Refresh and check again.'),'err');
        }
      } catch(error) { toast(error.message,'err'); }
    };
  });
  root.querySelectorAll('.approval-proto-details').forEach(details => {
    details.addEventListener('toggle', () => {
      const hint = details.querySelector('.approval-proto-hint');
      if (hint) hint.textContent = details.open ? '收起预览' : '展开交互预览';
      if (!details.open) return;
      const body = details.querySelector('.approval-proto-body');
      if (!body || body.querySelector('iframe')) return;
      const frame = document.createElement('iframe');
      frame.title = details.dataset.approvalProtoTitle || 'HTML 原型预览';
      frame.setAttribute('sandbox', 'allow-scripts allow-forms');
      frame.setAttribute('referrerpolicy', 'no-referrer');
      frame.src = details.dataset.approvalProtoUrl || '';
      body.appendChild(frame);
    });
  });
}
function humanGateSectionsHTML(nr){
  const gate=nr?.gateResult;
  const sections=[];
  const reason=String(gate?.reason||nr?.error||nr?.feedback||'').trim();
  if(reason&&reason!==String(gate?.summary||'').trim()){
    const label=gate?.reason?lfT('Agent 判断依据','Agent assessment'):lfT('执行信息','Execution details');
    sections.push(`<div class="callout-section"><strong class="callout-label" data-i18n-data>${label}</strong><p class="callout-text" data-i18n-data>${escapeHTML(reason)}</p></div>`);
  }
  const findings=(gate?.findings||[]).filter(f=>String(f.evidence||'').trim());
  if(findings.length){
    const items=findings.map(f=>`<li><b>${escapeHTML(f.title||lfT('待确认项','Item to review'))}</b><p>${escapeHTML(f.evidence)}</p></li>`).join('');
    sections.push(`<div class="callout-section"><strong class="callout-label" data-i18n-data>${lfT('逐项证据','Evidence by item')}</strong><ul class="callout-findings" data-i18n-data>${items}</ul></div>`);
  }
  return sections.length?`<details class="approval-evidence"><summary data-i18n-data>${lfT('查看判断依据','Review the evidence')}</summary><div class="approval-evidence-content">${sections.join('')}</div></details>`:'';
}
function clarificationEvidenceHTML(run,kind='approval'){
  const clarification=run?.executionContext?.clarificationInput;
  const label=clarification?.status==='included'&&clarification.source==='conversation'
    ?lfT('本次运行已携带对话中确认的澄清结论与答复','This run included the clarification agreed in the conversation')
    :{
    included:lfT('本次运行已携带澄清结论','This run included the clarification summary'),
    not_ready:lfT('派发时澄清还未完成','Clarification was unfinished when dispatched'),
    missing:lfT('本次运行无可用的澄清结论','No clarification summary was available for this run')
  }[clarification?.status];
  if(!label)return '';
  const cls=kind==='run'?'run-meta-chip run-clarification-evidence':'approval-clarification';
  return `<span class="${cls}" data-i18n-data>${label}${clarification.revision?` · <code>${escapeHTML(clarification.revision)}</code>`:''}</span>`;
}
function approvalQuestionHTML(nr,run,node,nodeId=node?.id){
  const gate=nr?.gateResult;
  const requested=String(gate?.actionRequired||'').trim();
  const exhausted=turnsExhausted(nr);
  const question=exhausted?retryDecisionTitle(nr)+lfT('。请先核对回执、工作区和外部写入。重试可能重复执行，是否继续？','. Check receipts, workspace and external writes first. Retrying may duplicate work. Continue?'):requested;
  const summary=String(gate?.summary||'').trim();
  const items=(gate?.findings||[]).map(f=>String(f.title||'').trim()).filter(Boolean);
  const checklist=!question&&!summary&&!items.length&&node?.type==='approval'
    ? String(node.taskPrompt||'').split(/\r?\n/).map(line=>line.trim().replace(/^(?:[-*•]\s+|\d+[.)、]\s*)/,'')).filter(Boolean)
    : [];
  return `<div class="approval-question">
    ${question?`<b data-i18n-data>${lfT('需要你确认','Your decision is needed')}</b><p data-i18n-data>${escapeHTML(question)}</p>`:''}
    ${summary&&summary!==question?`<div class="approval-summary"><b data-i18n-data>${lfT('结果摘要','Result summary')}</b><p data-i18n-data>${escapeHTML(summary)}</p></div>`:''}
    ${items.length?`<div><b data-i18n-data>${lfT('待答事项','Items to answer')}</b><ul class="callout-findings" data-i18n-data>${items.map(item=>`<li>${escapeHTML(item)}</li>`).join('')}</ul></div>`:''}
    ${checklist.length?`<div class="callout-section"><strong class="callout-label" data-i18n-data>${lfT('待确认事项','Review checklist')}</strong><ul class="callout-findings" data-i18n-data>${checklist.map(item=>`<li>${escapeHTML(item)}</li>`).join('')}</ul></div>`:''}
    ${!question&&!summary&&!items.length&&!checklist.length?`<p data-i18n-data>${lfT('请核对交付物和依据，再决定下一步。','Review the deliverables and evidence before deciding how to continue.')}</p>`:''}
    ${nodeApproversHTML(run,nodeId)}
  </div>`;
}
function approvalActionScopeHTML(nr,node){
  if(node?.reviewSource)return '';
  const note=turnsExhausted(nr)
    ? lfT('重试会重新执行此步骤。选择不重试会将其标记为失败。','Retry runs this step again. Declining marks it as failed.')
    : isScriptWorkflowNode(node)
      ? lfT('通过后继续后续步骤。重试会重新执行当前脚本。','Approving continues the workflow. Retrying runs the current script again.')
      : lfT('通过后继续后续步骤。重试会把答复附到当前步骤并重新执行。','Approving continues the workflow. Retrying includes your answer and runs the current step again.');
  return `<p class="approval-action-scope" data-i18n-data>${note}</p>`;
}
// The server rejects write actions from readers; hide the controls so a
// viewer does not have to click through a 403 to find out. Mirrors
// runWriteGuard/projectMemberWrites: the run's project is its execution
// context project, else its requirement's project; runs without a project,
// projects this client cannot see, and projects with neither an owner nor
// members are writable by any signed-in user.
function runWriteProjectId(run){
  const ctx=run?.executionContext||{};
  const own=String(ctx.projectId||'').trim();
  if(own)return own;
  const issue=ctx.issueId?(state.data?.issues||[]).find(i=>i.id===ctx.issueId):null;
  return String(issue?.projectId||'').trim();
}
function runDecisionBlock(run){
  if(!state.authRequired)return '';
  const user=state.currentUser;
  if(!user)return '';
  if(user.isGuest)return 'guest';
  if(user.isPlatformAdmin)return '';
  const projectId=runWriteProjectId(run);
  if(!projectId)return '';
  const project=(state.data?.projects||[]).find(p=>p.id===projectId);
  if(!project)return 'outsider';
  const uid=Number(user.id);
  if(uid>0&&Number(project.ownerId)===uid)return '';
  const member=(project.members||[]).find(m=>Number(m.userId)===uid);
  if(!member)return 'outsider';
  return String(member.role||'').trim().toLowerCase()==='viewer'?'viewer':'';
}
function canDecideRun(run){return !runDecisionBlock(run)}
// An approval node may name its approvers, by user or by role (node.approvers
// in a LOOP, nodes[id].approvers in run views); the server
// (requireNodeApprover) then refuses everyone else except platform admins.
function approverRoleOptions(){
  return [
    {id:'owner',label:lfT('项目 Owner','Project owner')},
    {id:'maintainer',label:lfT('项目维护者','Project maintainers')},
    {id:'member',label:lfT('项目成员','Project members')},
    {id:'responsible',label:lfT('运行负责人','Run owner')},
  ];
}
function approverUserIds(approvers){return (approvers?.userIds||[]).map(Number).filter(id=>id>0)}
function approverRoles(approvers){const known=approverRoleOptions().map(r=>r.id);return (approvers?.roles||[]).filter(role=>known.includes(role))}
function approversDesignated(approvers){return approverUserIds(approvers).length>0||approverRoles(approvers).length>0}
// With a run, the run owner role also names who that is for this run.
function approversText(approvers,run){
  const responsible=userDisplay(userById(Number(run?.executionContext?.responsibleUserId)));
  const roles=approverRoles(approvers).map(role=>{
    const label=approverRoleOptions().find(r=>r.id===role).label;
    return role==='responsible'&&responsible?lfT(`${label}（${responsible}）`,`${label} (${responsible})`):label;
  });
  const users=approverUserIds(approvers).map(id=>userDisplay(userById(id))||`用户 ${id}`);
  return [...roles,...users].join(lfT('、',', '));
}
// Mirrors domain.NodeApprovers.Allows: roles resolve against the run's project
// and its responsible user.
function approversAllow(approvers,run,uid){
  if(!(uid>0))return false;
  if(approverUserIds(approvers).includes(uid))return true;
  const project=(state.data?.projects||[]).find(p=>p.id===runWriteProjectId(run));
  const memberRole=(project?.members||[]).filter(m=>Number(m.userId)===uid).map(m=>String(m.role||'').trim().toLowerCase()||'member')[0]||'';
  return approverRoles(approvers).some(role=>role==='owner'?Number(project?.ownerId)===uid
    :role==='responsible'?Number(run?.executionContext?.responsibleUserId)===uid
    :memberRole===role);
}
function nodeApprovers(run,nodeId){
  const node=(run?.workflowSnapshot?.nodes||[]).find(n=>n.id===nodeId);
  return run?.nodes?.[nodeId]?.approvers||(node?.type==='approval'?node.approvers:null)||null;
}
function nodeDecisionBlock(run,nodeId){
  const block=runDecisionBlock(run);
  if(block||!state.authRequired||state.currentUser?.isPlatformAdmin)return block;
  const approvers=nodeApprovers(run,nodeId);
  return approversDesignated(approvers)&&!approversAllow(approvers,run,Number(state.currentUser?.id))?'approver':'';
}
function nodeApproversHTML(run,nodeId){
  const approvers=nodeApprovers(run,nodeId);
  if(!approversDesignated(approvers))return '';
  return `<div class="callout-section approval-assignees"><strong class="callout-label" data-i18n-data>${lfT('指定确认人','Designated approvers')}</strong><p class="callout-text" data-i18n-data>${escapeHTML(approversText(approvers,run))}</p></div>`;
}
function runReadOnlyHTML(run,nodeId){
  const block=nodeId?nodeDecisionBlock(run,nodeId):runDecisionBlock(run);
  const shown=nodeApprovers(run,nodeId);
  const names=block==='approver'&&approversDesignated(shown)?approversText(shown,run):'';
  const text={
    guest:lfT('登录后才能审批或取消这次运行。','Sign in to approve or cancel this run.'),
    outsider:lfT('你不是该项目的成员，不能审批或取消这次运行。','You are not a member of this project, so you cannot approve or cancel this run.'),
    viewer:lfT('你是该项目的只读成员，不能审批或取消这次运行。','You are a read-only member of this project, so you cannot approve or cancel this run.'),
    approver:lfT(`这一步只能由指定确认人处理：${names}。`,`Only the designated approvers can decide this step: ${names}.`),
  }[block]||'';
  return `<div class="human-decision"><div class="human-gate-brief"><div class="callout-section"><strong class="callout-label">只读</strong><p class="callout-text" data-i18n-data>${text}</p></div></div></div>`;
}
// Waiting starts when the gate asked a human, not when the run started.
function waitingSince(run,nodeId){
  const event=(run?.events||[]).findLast(e=>['gate.waiting','approval.waiting','agent.turns.exhausted','agent.loop.exhausted','node.paused'].includes(e.type)&&(!nodeId||e.nodeId===nodeId)&&Date.parse(e.timestamp)>0);
  if(event)return event.timestamp;
  const node=run?.nodes?.[nodeId];
  return [node?.finishedAt,run?.updatedAt,node?.startedAt,run?.createdAt].find(at=>Date.parse(at)>0)||'';
}
function waitingForText(run,nodeId){
  const since=Date.parse(waitingSince(run,nodeId));
  if(!(since>0))return lfT('未记录等待开始时间','Waiting start time unavailable');
  const seconds=Math.max(0,Math.floor((Date.now()-since)/1000));
  if(seconds<60)return lfT('刚刚进入等待','Just started waiting');
  const plural=(n,one,many)=>`${n} ${n===1?one:many}`;
  if(seconds<3600){const n=Math.floor(seconds/60);return lfT(`已等待 ${n} 分钟`,`Waiting ${n} min`)}
  if(seconds<86400){const n=Math.floor(seconds/3600);return lfT(`已等待 ${n} 小时`,`Waiting ${plural(n,'hour','hours')}`)}
  const n=Math.floor(seconds/86400);
  return lfT(`已等待 ${n} 天`,`Waiting ${plural(n,'day','days')}`);
}
// 卡在 / 暂停于 后面是 LOOP 里用户起的步骤名：整句按语言生成，标 data-i18n-data 防止步骤名被片段翻译。
function approvalStepMetaHTML(paused,stepName){
  const name=escapeHTML(stepName||lfT('确认','Approval'));
  return `<span data-i18n-data>${paused?lfT(`暂停于「${name}」`,`Paused at “${name}”`):lfT(`卡在「${name}」`,`Stuck at “${name}”`)}</span>`;
}
const APPROVAL_REMINDER_DELAY_MS=60*60*1000;
function approvalOverdue(run,nodeId=waitingNodeId(run)){
  const start=Date.parse(waitingSince(run,nodeId));
  return Boolean(nodeId)&&!run.pauseRequested&&start>0&&Date.now()-start>=APPROVAL_REMINDER_DELAY_MS;
}

function approvalReminderPreferenceKey(){
  const user=state.currentUser;
  return user?.id&&!user.isGuest?`agentflow.approvalReminders.v1.${user.id}`:'';
}
function approvalRemindersEnabled(key=approvalReminderPreferenceKey()){
  try{return Boolean(key&&localStorage.getItem(key)==='on'&&window.Notification?.permission==='granted')}
  catch{return false}
}
let approvalReminderInFlight=false;
async function checkApprovalReminders(){
  const key=approvalReminderPreferenceKey();
  if(!approvalRemindersEnabled(key)||approvalReminderInFlight)return;
  approvalReminderInFlight=true;
  try{
    const runs=await api('/api/runs?responsible=me',{silent:true});
    if(key!==approvalReminderPreferenceKey()||!approvalRemindersEnabled(key))return;
    const seen=new Map(JSON.parse(localStorage.getItem(key+'.seen')||'[]'));
    const waiting=new Map();
    let newlyPending=0,overdue=0;
    for(const run of runs||[]){
      const nodeId=waitingNodeId(run);
      if(!runAcceptsApproval(run)||run.kind==='workspace'||run.workflowSnapshot?.collaborationMode==='group'||
        run.workflowId==='scheduled-baseline-align'||Number(run.executionContext?.responsibleUserId)!==Number(state.currentUser.id)||
        !nodeId||run.pauseRequested||nodeDecisionBlock(run,nodeId))continue;
      const node=run.nodes[nodeId];
      const marker=JSON.stringify([run.id,nodeId,node.attempt,node.reworkCount]);
      const late=approvalOverdue(run,nodeId);
      if(late&&seen.get(marker)!=='overdue')overdue++;
      if(!late&&!seen.has(marker))newlyPending++;
      waiting.set(marker,late||seen.get(marker)==='overdue'?'overdue':'pending');
    }
    if(newlyPending||overdue){
      const lines=[
        newlyPending?lfT(`${newlyPending} 条运行需要你确认。`,`${newlyPending} runs need your decision.`):'',
        overdue?lfT(`${overdue} 条运行已等待至少 1 小时。`,`${overdue} runs have been waiting for at least an hour.`):'',
      ];
      const notification=new window.Notification(lfT('LOOP 等待确认','LOOP awaiting approval'),{body:lines.filter(Boolean).join(' '),tag:key});
      notification.onclick=()=>{
        window.focus();
        switchView('approvals');
        notification.close();
      };
    }
    localStorage.setItem(key+'.seen',JSON.stringify([...waiting]));
  }catch{}finally{approvalReminderInFlight=false}
}
function paintApprovalReminderButton(){
  const button=$('#approvalReminderToggle');
  if(!button)return;
  button.hidden=typeof window.Notification?.requestPermission!=='function'||!approvalReminderPreferenceKey();
  if(button.hidden)return;
  const enabled=approvalRemindersEnabled();
  button.textContent=enabled?lfT('关闭浏览器提醒','Turn off browser reminders'):lfT('开启浏览器提醒','Enable browser reminders');
  button.title=lfT('页面开启时，提醒分派给我的待确认运行，并在等待 1 小时后再次提醒。','While this page is open, get notified of assigned approvals and reminded after one hour.');
  button.setAttribute('aria-pressed',String(enabled));
}
function bindApprovalReminders(){
  const button=$('#approvalReminderToggle');
  if(!button||typeof window.Notification?.requestPermission!=='function'||button.dataset.bound)return;
  button.dataset.bound='true';
  button.onclick=async()=>{
    const key=approvalReminderPreferenceKey();
    if(!key)return;
    try{
      if(approvalRemindersEnabled(key)){
        localStorage.removeItem(key);
        paintApprovalReminderButton();
        return;
      }
      if(await window.Notification.requestPermission()!=='granted'){
        toast(lfT('请在浏览器的网站权限中允许通知。','Allow notifications in your browser’s site permissions.'));
        return;
      }
      if(key!==approvalReminderPreferenceKey())return;
      localStorage.setItem(key,'on');
      paintApprovalReminderButton();
      void checkApprovalReminders();
    }catch{
      toast(lfT('浏览器无法保存提醒设置。','Could not save the browser reminder preference.'),'err');
    }
  };
  window.addEventListener('focus',()=>void checkApprovalReminders());
  setInterval(()=>void checkApprovalReminders(),60000);
}
function humanDecisionPanelHTML(runId,nodeId,nr,node,nodes,run=cachedRun(runId)){
  if(run?.status==='queued')return '';
  if(run&&!run.pauseRequested&&runRecoveryKind(nr))return failedNodeRecoveryCalloutHTML(runId,node||{id:nodeId},nr,{run});
  const input=humanContextFieldHTML(nr?.gateResult?.actionRequired||nr?.gateResult?.findings?.length||node?.taskPrompt);
  const field=isScriptWorkflowNode(node)?'':deliveryReviewStage(run)?`<details><summary>补充说明</summary>${input}</details>`:input;
  const buttons=waitingActionButtons(runId,nodeId,nr,node,nodes,run);
  const actions=!nodeDecisionBlock(run,nodeId)?(buttons?`${field}<div class="ap-buttons">${buttons}</div>${(deliveryReviewStage(run)==='testing'&&node?.id==='test'||deliveryReviewStage(run)==='delivery'&&node?.id==='accept')?'':approvalActionScopeHTML(nr,node)}`:''):runReadOnlyHTML(run,nodeId);
  const delivery=deliveryReviewHTML(run,node,nr,actions);
  if(delivery)return `<div class="human-decision" data-human-context-root>${delivery}</div>`;
  return `<div class="human-decision" data-human-context-root>${approvalQuestionHTML(nr,run,node,nodeId)}${approvalReviewLinksHTML(run,node)}${actions}${humanGateSectionsHTML(nr)}</div>`;
}
function failedNodeId(run){
  const nodes=run?.workflowSnapshot?.nodes||[];
  for(const n of nodes){if(run?.nodes?.[n.id]?.status==='failed')return n.id}
  for(const [id,nr] of Object.entries(run?.nodes||{})){if(nr?.status==='failed')return id}
  return '';
}
function isScriptWorkflowNode(node){return node?.type==='script'||node?.type==='command'}
function cachedRun(runId){
  const id=String(runId||'');
  if(activeViewName()==='approvals'){
    const item=state.approvalItems?.find(r=>r.id===id);
    if(item?.workflowSnapshot?.nodes?.some(n=>n.reviewSource&&n.id===waitingNodeId(item))&&approvalDetails.has(item)){
      const current=state.data.runs?.find(r=>r.id===id);
      return current===item&&approvalDetails.get(item)===approvalVersion(item,true)?item:null;
    }
  }
  const candidates=[state.activeRun,state.issueDetailData?.run,(state.data.runs||[]).find(r=>r.id===id),state.assignedApprovals?.find(r=>r.id===id)].filter(r=>r?.id===id);
  return candidates.find(r=>r?.workflowSnapshot?.nodes?.length)||candidates[0]||null;
}
function failedNodeDef(run){
  const id=failedNodeId(run);
  if(!id)return null;
  return (run?.workflowSnapshot?.nodes||[]).find(n=>n.id===id)||(state.data.workflows||[]).find(w=>w.id===run?.workflowId)?.nodes?.find(n=>n.id===id)||null;
}
function runRetryNeedsContext(run){
  if(!run||run.status==='cancelled')return false;
  const node=failedNodeDef(run);
  if(node)return !isScriptWorkflowNode(node);
  const nodes=(run?.workflowSnapshot?.nodes||[]).length?(run.workflowSnapshot.nodes):((state.data.workflows||[]).find(w=>w.id===run?.workflowId)?.nodes||[]);
  if(nodes.length&&nodes.every(isScriptWorkflowNode))return false;
  return true;
}
function nodeHasRoutingEdges(run,node){
  const edges=run?.workflowSnapshot?.edges||[];
  return edges.some(edge=>edge.source===node?.id&&edge.condition);
}
function nodeNeedsRoutingDecision(run,node){
  return nodeHasRoutingEdges(run,node)&&!run?.nodes?.[node?.id]?.routeDecision;
}
function canRecoverScript(run,node){
  const result=run?.nodes?.[node?.id];
  const failed=run?.status==='failed'&&result?.status==='failed';
  const paused=run?.status==='waiting'&&run.pauseRequested&&result?.status==='waiting_approval';
  return (failed||paused)&&!run.cancelRequested&&isScriptWorkflowNode(node)&&!node.requireExecution&&!nodeNeedsRoutingDecision(run,node)&&canDecideRun(run);
}
function advancedScriptRecoveryHTML(run,node){
  if(!canRecoverScript(run,node))return '';
  const label=run.pauseRequested?lfT('跳过已暂停的脚本','Skip paused script'):lfT('跳过失败脚本','Skip failed script');
  return `<details class="run-advanced-recovery"><summary data-i18n-data>${lfT('高级恢复','Advanced recovery')}</summary><p data-i18n-data>${lfT('仅在你已独立核对脚本要求的结果时使用。此操作会记录一次人工跳过，并立即继续下游步骤。','Use this only after independently verifying the script’s required results. The override is recorded and downstream steps continue immediately.')}</p><button type="button" class="button danger-outline small" data-pass-node="${escapeHTML(run.id)}" data-node="${escapeHTML(node.id)}" data-i18n-data>${label}</button></details>`;
}
function runAcceptsApproval(run){
  return !run||(['running','waiting'].includes(run.status)&&!run.pauseRequested&&!run.cancelRequested);
}
function runRecoveryKind(result){
  if(!['waiting_approval','failed'].includes(result?.status))return '';
  if(result.recoveryState)return ['missing_node_result','repository_snapshot_mismatch'].includes(result.recoveryState)?result.recoveryState:'';
  if(result.failureKind)return result.failureKind;
  const detail=String(result.error||'');
  if(/origin differs from the frozen clone url/i.test(detail))return 'repository_snapshot_mismatch';
  if(!result.gateResult&&/(未收到 |未调用 |clear |^)submit_gate_result|without a terminal result/i.test(detail))return 'missing_node_result';
  return '';
}
function runRecoveryGuidance(result){
  switch(runRecoveryKind(result)){
    case 'missing_node_result':
      return {
        reason:lfT('执行器退出前没有提交可验证的节点结果，流程停在这里。','The executor exited before submitting a result that this step could verify.'),
        next:lfT('先核对本次产物和 Worker 日志，再重试当前节点。反复发生时请检查角色与门禁配置。','Check this attempt’s deliverables and Worker logs, then retry the step. If it happens again, check the role and gate configuration.')
      };
    case 'repository_snapshot_mismatch':
      return {
        reason:lfT('工作区连接的仓库地址与本次运行发起时保存的地址不同。','The repository in the workspace points to a different remote than the address saved when this run started.'),
        next:lfT('如果项目已更换仓库或地址，请按当前绑定新发起一次运行。原运行重试或更新 LOOP 定义仍沿用发起时保存的仓库。若绑定没变，请修复工作区后再重试原运行。','If the project changed repositories or remotes, start a new run with the current binding. Retrying or updating the LOOP definition keeps the repository saved with this run. If the binding is still correct, repair the workspace before retrying this run.'),
        newRun:true
      };
    default:
      return null;
  }
}
function failureDiagnosticsHTML(reason){
  return reason?`<details class="run-failure-diagnostics"><summary data-i18n-data>${lfT('技术诊断','Technical diagnostics')}</summary><pre class="callout-error-pre" data-i18n-data>${escapeHTML(reason)}</pre></details>`:'';
}
function restartWithCurrentConfigButtonHTML(run){
  const issueId=run.executionContext?.issueId||issueIdForRun(run.id);
  const inIssue=issueId&&state.drawerOpen&&state.issueDetailData?.issue?.id===issueId;
  const text=issueId?(inIssue?lfT('按当前配置重新派发','Dispatch again with current settings'):lfT('打开需求并重新派发','Open requirement and dispatch again')):lfT('按当前配置发起新运行','Start a new run with current settings');
  return `<button type="button" class="button primary small" data-run-recovery-new="${escapeHTML(run.id)}" data-i18n-data>${text}</button>`;
}
function restartWithCurrentConfig(runId){
  const run=cachedRun(runId);
  if(!run)return toast(lfT('请刷新运行详情后重试','Refresh the run details and try again'),'err');
  const issueId=run.executionContext?.issueId||issueIdForRun(run.id);
  if(issueId){
    if(state.drawerOpen&&state.issueDetailData?.issue?.id===issueId)return triggerIssue(issueId);
    return openIssueDetail(issueId,'sop');
  }
  const projectId=run.executionContext?.projectId||state.projectFilter||'';
  if(!runnableWorkflowOptions().some(workflow=>workflow.id===run.workflowId))return toast(lfT('当前项目无法运行原 LOOP。请先在流程列表选择可用流程。','The original LOOP is unavailable in this project. Choose an available workflow first.'),'err');
  return openRunModal(run.workflowId,{projectId});
}
function failedResumePanelHTML(run){
  const runId=run?.id||run;
  const node=run&&typeof run==='object'?failedNodeDef(run):null;
  const result=run?.nodes?.[node?.id];
  if(runRecoveryKind(result))return failedNodeRecoveryCalloutHTML(runId,node,result,{run});
  // Keep the label one whole string: English mode translates whole text nodes,
  // and concatenating 补充信息并重试 + 失败节点 leaves "retryFailed step".
  const retry=isScriptWorkflowNode(node)?'重试失败节点':'补充信息并重试失败节点';
  const field=isScriptWorkflowNode(node)?'':humanContextFieldHTML();
  return `<div class="human-decision" data-human-context-root>${field}<div class="ap-buttons"><button type="button" class="button primary small" data-resume-run="${escapeHTML(runId)}">${retry}</button></div></div>`;
}
function failedNodeRecoveryCalloutHTML(runId,node,nr,{run=cachedRun(runId),advanced=false}={}){
  const nodeTitle=escapeHTML(workflowStepDisplayName(run?.workflowSnapshot,node)||lfT('当前节点','Current step'));
  const gate=nr?.gateResult;
  const recovery=runRecoveryGuidance(nr);
  const sections=[];
  if(recovery){
    sections.push(`<div class="callout-section"><strong class="callout-label" data-i18n-data>${lfT('失败原因','Failure cause')}</strong><p class="callout-text" data-i18n-data>${recovery.reason}</p></div><p class="callout-hint" data-i18n-data>${recovery.next}</p>`);
  }else if(gate){
    const agentOwnsFailure=gate.decision==='fail'||gate.decision==='rework';
    const reason=agentOwnsFailure?(gate.reason||nr?.error||'未提供'):(nr?.error||'未提供');
    sections.push(`<div class="callout-section"><strong class="callout-label">失败原因</strong><p class="callout-text">${escapeHTML(reason)}</p>${credentialActionHTML(reason)}</div>`);
    if(!agentOwnsFailure){
      const terminalNote=gate.decision==='pass'?'pass：Agent 认为任务已完成，但节点客观校验未通过':('Agent 提交了 '+escapeHTML(gate.decision||'未知终态')+'，节点随后失败');
      sections.push(`<div class="callout-section"><strong class="callout-label">Agent 终态</strong><p class="callout-text">${terminalNote}</p></div>`);
    }
    if(gate.summary){
      sections.push(`<div class="callout-section"><strong class="callout-label">摘要</strong><p class="callout-text">${escapeHTML(gate.summary)}</p></div>`);
    }
    if(gate.findings&&gate.findings.length){
      const items=gate.findings.map(f=>`<li><b>${escapeHTML(f.title||'失败项')}</b>${f.evidence?`<p>${escapeHTML(f.evidence)}</p>`:''}</li>`).join('');
      sections.push(`<div class="callout-section"><strong class="callout-label">失败证据</strong><ul class="callout-findings">${items}</ul></div>`);
    }
  }else if(nr?.error){
    sections.push(`<div class="callout-section"><strong class="callout-label">失败原因</strong><p class="callout-text" data-i18n-data>${escapeHTML(String(nr.error).split(/\r?\n/)[0])}</p>${credentialActionHTML(nr.error)}</div>`);
  }
  const isScript=isScriptWorkflowNode(node),waiting=nr?.status==='waiting_approval';
  if(!recovery){
    const hint=nodeNeedsRoutingDecision(run,node)?lfT('该步骤负责选择下游分支，重试后才能生成有效路由。','This step selects a downstream branch. Retry it to generate a valid route.')
      :lfT('重试从当前节点开始，已完成的上游步骤会保留。','Retry starts with this step and keeps completed upstream steps.');
    sections.push(`<p class="callout-hint" data-i18n-data>${hint}</p>`);
  }
  const field=isScript?'':humanContextFieldHTML();
  const retryAction=`data-retry-node="${escapeHTML(runId)}" data-node="${escapeHTML(node?.id||'')}"`;
  const retryLabel=recovery?.newRun?lfT('修复后重试原运行','Retry this run after repair'):lfT('重试当前节点','Retry this step');
  const retry=`<button type="button" class="button ${recovery?.newRun?'ghost':'primary'} small" ${retryAction} data-i18n-data>${retryLabel}</button>`;
  const issue=(state.data.issues||[]).find(item=>item.id===(run?.executionContext?.issueId||issueIdForRun(runId)));
  const allowed=canDecideRun(run)&&!run?.cancelRequested&&!issueExecutionBlocked(issue);
  const actions=allowed?`${field}<div class="ap-buttons">${recovery?.newRun&&run?restartWithCurrentConfigButtonHTML(run):''}${retry}</div>${advanced?advancedScriptRecoveryHTML(run,node):''}`:'';
  return `<div class="approval-callout failed" data-human-context-root><div class="callout-head"><div class="callout-title-row"><span class="callout-badge failed">${lfT('执行异常','Execution problem')}</span><b class="callout-title" data-i18n-data>${waiting?lfT('需要恢复执行','Execution recovery needed'):lfT('节点已失败','Step failed')}</b><span class="callout-node-name">${lfT('步骤：','Step: ')}<b data-i18n-data>${nodeTitle}</b></span></div></div><div class="callout-content">${sections.join('')}</div>${actions}${failureDiagnosticsHTML(nr?.error)}</div>`;
}
async function passFailedNode(runId,nodeId,fromEl){
  if(!runId||!nodeId||fromEl?.disabled)return;
  if(queuedRunActionBlocked(runId))return;
  const issue=(state.data.issues||[]).find(i=>i.id===issueIdForRun(runId))||state.issueDetailData?.issue;
  const blocked=issueExecutionBlocked(issue);if(blocked)return toast(blocked,'err');
  // /api/runs (list) responses are summaries with an empty workflowSnapshot
  // (see publicRun(run, summary=true) server-side), and failed runs never
  // start the live SSE stream that would otherwise backfill state.data.runs
  // with the full snapshot. So prefer whichever cached copy of this run
  // actually carries workflowSnapshot.nodes instead of trusting list order.
  const run=cachedRun(runId);
  const node=run?.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  if(!canRecoverScript(run,node))return toast(lfT('此节点当前无法跳过，请刷新后检查恢复选项。','This step cannot be skipped in its current state. Refresh to check recovery options.'),'err');
  const result=run.nodes[nodeId];
  const expected={status:result.status,attempt:result.attempt||0,reworkCount:result.reworkCount||0};
  const name=node.name||nodeId;
  if(fromEl)fromEl.disabled=true;
  try{
    if(!await afConfirm({title:lfT('确认跳过脚本','Confirm script override'),
      message:lfT(`请先确认「${name}」要求的结果已独立核对。继续会把脚本记为人工跳过，并立即执行下游步骤。`,`Verify the required results for “${name}” before proceeding. This records an override and immediately continues downstream.`),
      messageData:true,confirmText:lfT('跳过脚本并继续','Skip script and continue'),isDanger:true}))return;
    await api(`/api/runs/${encodeURIComponent(runId)}/pass`,{method:'POST',body:JSON.stringify(withHumanContext({nodeId,expected,context:readHumanContext(fromEl)}))});
    toast(lfT('已记录人工跳过，流程继续','Override recorded. The run continues.'),'ok');
    startLiveRun(runId);
    Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    renderApprovals(true);
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  }catch(e){toast(e.message,'err')}
  finally{if(fromEl)fromEl.disabled=false}
}
function restoredSOPResumeNode(run){
  if(!run?.pauseRequested||run.workflowSnapshot?.collaborationMode==='group')return null;
  const event=[...(run.events||[])].reverse().find(e=>e.type==='group.sop_restored');
  const nr=run.nodes?.[event?.nodeId];
  if(nr?.status!=='pending'||nr.activity!=='切回 SOP，等待继续')return null;
  return run.workflowSnapshot?.nodes?.find(n=>n.id===event.nodeId)||null;
}
function pausedWorkflowNodes(run){
  const current=run?.workflowSnapshot?.nodes?.length?run.workflowSnapshot:((state.data.workflows||[]).find(w=>w.id===run?.workflowId)||state.workflow||run?.workflowSnapshot||{});
  const nodes=current.nodes||[];
  let paused=nodes.filter(node=>{const nr=run?.nodes?.[node.id];return nr?.status==='waiting_approval'&&String(nr.activity||'').includes('用户暂停')});
  const restored=restoredSOPResumeNode(run);
  if(!paused.length&&restored)paused=[restored];
  if(!paused.length&&run?.pauseRequested){
    paused=nodes.filter(node=>run?.nodes?.[node.id]?.status==='waiting_approval');
  }
  return paused;
}
function isRunPausedForAgent(run){
  return pausedWorkflowNodes(run).some(node=>!isScriptWorkflowNode(node));
}
function refreshRunSOPButtonHTML(run){
  if(!run||!['waiting','failed','cancelled','succeeded'].includes(run.status)||
    Object.values(run.nodes||{}).some(n=>['running','pending_input'].includes(n?.status)))return '';
  const latest=(state.data.workflows||[]).find(w=>w.id===run.workflowId);
  if(!latest)return '';
  const snapshot=run.workflowSnapshot?.id?run.workflowSnapshot:cachedRun(run.id)?.workflowSnapshot;
  const current=snapshot?.id?snapshot:null;
  if(!current)return '';
  const same=
    (Number(latest.version||0)===Number(current.version||0)&&Number(latest.revision||0)===Number(current.revision||0));
  if(same)return '';
  const version=`v${latest.version||1} #${latest.revision||0}`;
  return `<button class="button ghost small" data-refresh-run-sop="${escapeHTML(run.id)}">更新为最新 LOOP（${escapeHTML(version)}）</button>`;
}
function pausedRunPanelHTML(run,{advanced=false}={}){
  const paused=pausedWorkflowNodes(run);
  const agentPaused=paused.some(node=>!isScriptWorkflowNode(node));
  const scriptPaused=paused.some(node=>isScriptWorkflowNode(node));
  const pausedScriptNode=paused.find(node=>isScriptWorkflowNode(node));
  const restored=restoredSOPResumeNode(run);
  const idlePause=!paused.length&&!restored;
  const detail=restored
    ? lfT(`将从「${escapeHTML(restored.name||restored.id)}」重新启动 LOOP，保留已完成的上游结果。已有文件和平台变更不会回退，后续节点将重新检查当前工作区。`,
        `The LOOP restarts from “${escapeHTML(restored.name||restored.id)}” and keeps the finished upstream results. Existing files and platform changes are not rolled back; later steps re-check the current workspace.`)
    : idlePause
    ? lfT('当前没有被打断的步骤。继续后会接着执行尚未完成的节点；如果流程已经走完，运行会正常结束。',
        'No step was interrupted. Resuming continues with the steps that have not finished; if the LOOP already ran to the end, the run just completes.')
    : agentPaused
    ? lfT(`Agent 将优先接续原有 CLI 对话；若暂停前尚未建立会话，则在原工作区重新启动${scriptPaused?'；脚本会保留工作区并从头重新执行':''}。补充信息只会提供给 Agent。`,
        `The agent resumes its existing CLI conversation when possible; if there was none before the pause, it starts again in the same workspace${scriptPaused?', while scripts keep the workspace and rerun from the start':''}. Extra context is only given to the agent.`)
    : lfT('继续时会在当前工作区从头执行已暂停的脚本。','Resuming runs the paused script from the beginning in the current workspace.');
  const recovery=advanced&&pausedScriptNode&&!restored?advancedScriptRecoveryHTML(run,pausedScriptNode):'';
  const resumeLabel='直接继续';
  return `<div class="approval-callout paused-run-callout" data-human-context-root><div class="callout-head"><div class="callout-title-row"><span class="callout-badge human">运行已暂停</span><b class="callout-title">流程已暂停执行</b></div></div><div class="callout-content"><p class="callout-text" data-i18n-data>${detail}</p></div>${agentPaused?humanContextFieldHTML():''}<div class="ap-buttons"><button class="button primary" data-resume-paused="${escapeHTML(run.id)}">${resumeLabel}</button>${refreshRunSOPButtonHTML(run)}</div>${recovery}</div>`;
}
function approvalCalloutHTML(node,nr,nodes,run=state.activeRun){
  nodes=nodes||state.activeRun?.workflowSnapshot?.nodes||[];
  if(run&&!run.pauseRequested&&runRecoveryKind(nr))return failedNodeRecoveryCalloutHTML(run.id,node,nr,{run});
  const input=humanContextFieldHTML(nr?.gateResult?.actionRequired||nr?.gateResult?.findings?.length||node?.taskPrompt);
  const field=isScriptWorkflowNode(node)?'':deliveryReviewStage(run)?`<details><summary>补充说明</summary>${input}</details>`:input;
  const nodeTitle=escapeHTML(node?.name||node?.id||'当前节点');
  const gate=nr?.gateResult;
  const buttons=waitingActionButtons(run?.id||'',node?.id||'',nr,node,nodes,run,false);
  const title=turnsExhausted(nr)?retryDecisionTitle(nr):(gate?.decision==='human'?'等待人工确认':'需要人工判断');
  const actions=!nodeDecisionBlock(run,node?.id)?(buttons?`${field}<div class="ap-buttons">${buttons}</div>${(deliveryReviewStage(run)==='testing'&&node?.id==='test'||deliveryReviewStage(run)==='delivery'&&node?.id==='accept')?'':approvalActionScopeHTML(nr,node)}`:''):runReadOnlyHTML(run,node?.id);
  const approvalKey=JSON.stringify([node?.id,nr?.attempt||0,nr?.reworkCount||0,gate?.decision||'']);
  const delivery=deliveryReviewHTML(run,node,nr,actions);
  if(delivery)return `<div class="approval-callout human" data-human-context-root data-run-approval="${escapeHTML(approvalKey)}"><b>${nodeTitle}</b>${delivery}</div>`;
  return `<div class="approval-callout human" data-human-context-root data-run-approval="${escapeHTML(approvalKey)}"><div class="callout-head"><div class="callout-title-row"><span class="callout-badge human">待确认</span><b class="callout-title">${title}</b><span class="callout-node-name">${lfT('步骤：','Step: ')}<b data-i18n-data>${nodeTitle}</b></span></div></div>${approvalQuestionHTML(nr,run,node,node?.id)}${approvalReviewLinksHTML(run,node)}${actions}${humanGateSectionsHTML(nr)}</div>`;
}
async function retryWaitingNode(runId,nodeId,fromEl){
  if(queuedRunActionBlocked(runId))return;
  const issue=(state.data.issues||[]).find(i=>i.id===issueIdForRun(runId))||state.issueDetailData?.issue;
  const blocked=issueExecutionBlocked(issue);if(blocked)return toast(blocked,'err');
  const nr=cachedRun(runId)?.nodes?.[nodeId];
  const expected=fromEl?.dataset?.retryExpected?JSON.parse(fromEl.dataset.retryExpected):undefined;
  if(!expected&&turnsExhausted(nr))return toast('请刷新后重新确认','err');
  const reason=expected?'人工确认重试当前节点':(nr?.status==='failed'||runRecoveryKind(nr)?'恢复执行，重试当前节点':'人工确认重试本节点');
  const context=readHumanContext(fromEl);
  try{await requestRunActivation(runId,'retry',withHumanContext({nodeId,reason,context,expected}));const run=await syncRunControlState(runId);toast(runControlToast(run,'已确认重试本节点'),'ok');renderApprovals(true);if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}
}
async function declineRetry(runId,nodeId,fromEl){
  if(queuedRunActionBlocked(runId))return;
  if(!fromEl?.dataset?.retryExpected)return toast('请刷新后重新确认','err');
  const expected=JSON.parse(fromEl.dataset.retryExpected);
  if(!await afConfirm({title:'放弃重试确认',message:'确定不重试？本节点将失败，整条 LOOP 停止。',confirmText:'确认不重试',isDanger:true}))return;
  try{await api(`/api/runs/${encodeURIComponent(runId)}/decline-retry`,{method:'POST',body:JSON.stringify({nodeId,expected})});toast('已选择不重试，节点失败','ok');renderApprovals(true);if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}}
async function pauseRun(runId){
  if(queuedRunActionBlocked(runId))return;
  if(!await afConfirm({title:lfT('暂停运行确认','Pause run'),message:lfT('确定暂停当前运行？正在执行的节点会安全中断，工作区会保留，稍后可补充信息后继续。','Pause this run? Running steps will be safely interrupted and the workspace will be preserved so you can add context and resume later.'),confirmText:lfT('确认暂停','Pause')}))return;
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/pause`,{method:'POST'});
    patchCachedRun(runId,{pauseRequested:true});
    toast('已暂停','ok');
    startLiveRun(runId);
    paintRunControl(runId);
    Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
  }catch(e){toast(e.message,'err')}
}
async function resumePausedRun(runId,fromEl){
  if(queuedRunActionBlocked(runId))return;
  const context=readHumanContext(fromEl);
  try{
    await requestRunActivation(runId,'resume',{context});
    const run=await syncRunControlState(runId);
    toast(runControlToast(run,'已继续运行'),'ok');
    Promise.all([refreshIssues(),refreshRuns(true)]).catch(()=>{});
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  }catch(e){toast(e.message,'err')}
}
function patchCachedRun(runId,patch){
  if(!runId||!patch)return;
  if(state.activeRun?.id===runId)state.activeRun={...state.activeRun,...patch};
  if(state.issueDetailData?.run?.id===runId)state.issueDetailData.run={...state.issueDetailData.run,...patch};
  const i=(state.data.runs||[]).findIndex(r=>r.id===runId);
  if(i>=0)state.data.runs[i]={...state.data.runs[i],...patch};
}
function paintRunControl(runId){
  const run=state.activeRun?.id===runId?state.activeRun:(state.data.runs||[]).find(r=>r.id===runId);
  if(run&&state.selectedRun===runId)renderRunDetail(run);
  renderRuns();
  if(state.drawerOpen&&state.issueDetailData?.run?.id===runId)renderIssueDetailTab();
}
function bindPausedResumeActions(root){
  root.querySelectorAll('[data-resume-paused]').forEach(button=>{
    const field=button.closest('[data-human-context-root]')?.querySelector('[data-human-context]');
    const update=()=>{button.textContent=String(field?.value||'').trim()?'补充信息并继续':'直接继续'};
    field?.addEventListener('input',update);update();
    button.onclick=()=>resumePausedRun(button.dataset.resumePaused,button);
  });
}
async function refreshRunSOP(runId){
  let current;
  try{current=await api(`/api/runs/${encodeURIComponent(runId)}`,{silent:true})}catch(e){return toast(e.message,'err')}
  const latest=(state.data.workflows||[]).find(w=>w.id===current?.workflowId);
  if(!latest)return toast('未找到最新 LOOP','err');
  if(Number(latest.version||0)===Number(current.workflowSnapshot?.version||0)&&Number(latest.revision||0)===Number(current.workflowSnapshot?.revision||0))return toast('当前运行已使用最新 LOOP');
  if(!await afConfirm({title:'更新 LOOP 确认',message:'确定把当前运行更新为最新 LOOP？已完成的同名节点和产物会保留，新节点会加入待执行；当前运行环境保持不变。',confirmText:'确认更新'}))return;
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/refresh-sop`,{method:'POST'});
    const [run]=await Promise.all([api(`/api/runs/${encodeURIComponent(runId)}`),refreshIssues(),refreshRuns(true)]);
    if(run?.id){
      const index=(state.data.runs||[]).findIndex(r=>r.id===run.id);
      if(index>=0)state.data.runs[index]=run;
      if(state.selectedRun===runId){state.activeRun=run;renderRunDetail(run)}
    }
    if($('#approvalsView')?.classList.contains('active'))await renderApprovals(true);
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
    toast('已更新为最新 LOOP','ok');
  }catch(e){toast(e.message,'err')}
}
function bindWaitingActions(root){
  if(!root)return;
  bindReviewArtifactActions(root);
  root.querySelectorAll('[data-approve]').forEach(b=>b.onclick=()=>approveRun(b.dataset.approve,b.dataset.node,b));
  root.querySelectorAll('[data-reject]').forEach(b=>b.onclick=()=>rejectRun(b.dataset.reject,b.dataset.node,b));
  root.querySelectorAll('[data-retry-node]').forEach(b=>b.onclick=()=>retryWaitingNode(b.dataset.retryNode,b.dataset.node,b));
  root.querySelectorAll('[data-pass-node]').forEach(b=>b.onclick=()=>passFailedNode(b.dataset.passNode,b.dataset.node,b));
  root.querySelectorAll('[data-run-recovery-new]').forEach(b=>b.onclick=()=>restartWithCurrentConfig(b.dataset.runRecoveryNew));
  root.querySelectorAll('[data-decline-retry]').forEach(b=>b.onclick=()=>declineRetry(b.dataset.declineRetry,b.dataset.node,b));
  bindPausedResumeActions(root);
  root.querySelectorAll('[data-refresh-run-sop]').forEach(b=>b.onclick=()=>refreshRunSOP(b.dataset.refreshRunSop));
}
function approvalItems(){
  const runs=state.data.runs||[];
  // 只有同一需求的同一阶段被后续成功轮替代，且最新任务确已交付，才移出待办。
  function superseded(run){
    const ctx=run.executionContext;
    if(!ctx?.issueId||!ctx.projectId||ctx.parentRunId||run.approvalOnly||!run.workflowId)return false;
    const issue=state.data.issues?.find(i=>i.id===ctx.issueId&&i.projectId===ctx.projectId);
    if(issue?.status!=='done'||!deliveryLocked(issue)||!issue.latestTaskId)return false;
    // 项目测试流程的列表摘要没有 generic-source 标签。
    if(!deliveryReviewStage(run)&&!/^delivery-qa-[a-f0-9]{24}$/.test(run.workflowId))return false;
    const task=state.data.tasks?.find(t=>t.id===issue.latestTaskId&&t.issueId===issue.id);
    if(task?.status!=='completed'||!task.runId)return false;
    const sameIssue=r=>r.executionContext?.issueId===issue.id&&r.executionContext.projectId===issue.projectId&&!r.executionContext.parentRunId;
    const final=runs.find(r=>r.id===task.runId&&sameIssue(r));
    if(final?.status!=='succeeded'||deliveryReviewStage(final)!=='delivery'||
       final.nodes?.deliver?.status!=='succeeded'||final.nodes?.handoff?.status!=='succeeded')return false;
    return runs.some(r=>sameIssue(r)&&r.workflowId===run.workflowId&&r.status==='succeeded'&&
      r.nodes?.handoff?.status==='succeeded'&&
      Date.parse(run.updatedAt)<Date.parse(r.createdAt)&&Date.parse(r.createdAt)<=Date.parse(final.createdAt));
  }
  const assigned=(state.assignedApprovals||[]).filter(item=>!runs.some(run=>run.id===item.id));
  const waiting=scopedRuns(runs.concat(assigned).filter(r=>{
    if(!(r.status==='waiting'||(r.status==='running'&&runAcceptsApproval(r)&&waitingNodeId(r)))||superseded(r))return false;
    // Workspaces and retired groups never request LOOP approval.
    if(r.kind==='workspace'||r.workflowSnapshot?.collaborationMode==='group')return false;
    // 基线对齐不再等人确认：不进「待我确认」，由引擎自动合入。
    return r.workflowId!=='scheduled-baseline-align'&&r.workflowSnapshot?.id!=='scheduled-baseline-align';
  }));
  const uid=state.currentUser&&!state.currentUser.isGuest?Number(state.currentUser.id):0;
  // 服务端已限定可读运行和指定审批，前端只筛选当前用户的待办。
  if(state.authRequired&&!uid)return [];
  if(!uid)return waiting;
  // 指定了确认人的人工门禁只进被指定人的「待我确认」，不再按运行责任人分派。
  return waiting.filter(r=>{
    if(state.authRequired&&!canDecideRun(r))return false;
    const gate=Object.keys(r.nodes||{}).find(id=>r.nodes[id]?.status==='waiting_approval');
    const approvers=gate&&nodeApprovers(r,gate);
    if(approvers?.userIds?.length||approvers?.roles?.length)return approversAllow(approvers,r,uid);
    const rid=Number(r.executionContext?.responsibleUserId||0);return rid===0||rid===uid;
  });
}
async function refreshAssignedApprovals(){
  const user=state.currentUser?.id,project=state.projectFilter;
  if(!state.authRequired||!user||state.currentUser.isPlatformAdmin){state.assignedApprovals=[];return}
  const ticket=state.assignmentRequest=(state.assignmentRequest||0)+1;
  const items=await api('/api/approvals/pending',{silent:true}).catch(()=>[]);
  if(ticket!==state.assignmentRequest||user!==state.currentUser?.id||project!==state.projectFilter)return;
  state.assignedApprovals=items.map(run=>({...run,approvalOnly:true}));
  updateApprovalBadge();
}
// /api/bootstrap 不带 runs，首屏单独拉一次，否则徽标要等进了「待我确认」才出现。
async function preloadApprovalBadge(){try{const runs=await api('/api/runs',{silent:true});if(Array.isArray(runs)&&!state.homeOverview){state.data.runs=runs;updateApprovalBadge()}}catch{}}
async function cancelRunFlow(runId){
  if(!await afConfirm({title:'取消流程确认',message:'确定取消该流程？取消后将不再出现在待我确认列表，对应需求可重新派发。',confirmText:'确认取消',isDanger:true}))return;
  try{await api(`/api/runs/${encodeURIComponent(runId)}/cancel`,{method:'POST'});toast('流程已取消','ok');await renderApprovals()}catch(e){toast(e.message,'err')}
}
function approvalExpectation(run,nodeId){
  const node=run?.nodes?.[nodeId];
  return node?.status?{status:node.status,attempt:node.attempt||0,reworkCount:node.reworkCount||0}:undefined;
}
async function approveRun(runId,nodeId,fromEl){if(queuedRunActionBlocked(runId))return;const run=cachedRun(runId),node=run?.nodes?.[nodeId];if(!runAcceptsApproval(run)||(node&&(node.status!=='waiting_approval'||runRecoveryKind(node)||turnsExhausted(node))))return toast(lfT('当前节点需要恢复或已经处理。请刷新运行。','This step needs recovery or has already been handled. Refresh the run.'),'err');try{await api(`/api/runs/${encodeURIComponent(runId)}/approve`,{method:'POST',body:JSON.stringify(withHumanContext({nodeId,expected:approvalExpectation(run,nodeId),...reviewSelection(fromEl),context:readHumanContext(fromEl)}))});toast('已批准，流程继续','ok');await renderApprovals();if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop')}catch(e){toast(e.message,'err')}}
async function rejectRun(runId,nodeId,fromEl,submit){
  if(queuedRunActionBlocked(runId))return;
  const run=cachedRun(runId),definition=run?.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  const required=!!definition?.requireRejectReason;
  const target=String(fromEl?.dataset?.target||'').trim(),targetName=String(fromEl?.dataset?.targetName||target).trim();
  if(!target)return toast(lfT('当前节点没有配置上游返工目标','This step has no upstream step to send work back to'),'err');
  const reason=await afPrompt({
    title:lfT(`退回上游「${targetName}」重做`,`Send work back to “${targetName}”`),
    titleData:true,
    message:lfT(`将重置「${targetName}」及其全部下游节点。请输入返工原因：`,`This resets “${targetName}” and everything after it. Enter the reason:`),
    messageData:true,
    defaultValue:required?'':lfT('验证未通过，请上游修复后重新提交','Verification failed — fix it upstream and resubmit'),
    multiline:required,
    label:required?lfT('不通过原因（必填）','Rejection reason (required)'):undefined,
  });
  if(reason===null||reason===undefined)return;
  if(fromEl?.closest('.ap-card [data-batch]')&&(!fromEl.isConnected||!approvalListReady||!approvalCardAllowed(runId,nodeId,true))){
    return toast(lfT('审核清单或权限已变化，请刷新后重新核对。','The review or your permissions changed. Refresh and check again.'),'err');
  }
  if(required&&!String(reason).trim())return toast(lfT('请填写不通过原因，供开发修改','Enter a rejection reason so development can fix it'),'err');
  const body=withHumanContext({nodeId,expected:approvalExpectation(run,nodeId),targetId:target,reason,context:readHumanContext(fromEl)});
  if(submit)return submit(body);
  try{
    await api(`/api/runs/${encodeURIComponent(runId)}/reject`,{method:'POST',body:JSON.stringify(body)});
    toast(lfT(`已退回「${targetName}」，开始重跑后续流程`,`Sent back to “${targetName}”. Rerunning downstream`),'ok',undefined,{data:true});
    await renderApprovals();
    if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  }catch(e){toast(e.message,'err')}
}
function approvalStatusBadgeHTML(paused){
  const [tone,icon,label]=paused?['neutral','pause','已暂停']:['warn','pending-review','待确认'];
  return `<span class="hui-badge" data-tone="${tone}" data-stage-icon="${icon}">${huiIcon(icon)}<span class="hui-badge-label">${label}</span></span>`;
}
// ---------- 批量处理 ----------
// 审批动作仍然是「每次运行 × 节点」一次判定；批量只是在页面上把同一组
// /approve、/reject 接口串行调用一遍，逐条收集结果，不合并、不跳过校验。
function approvalKey(runId,nodeId){return `${runId}::${nodeId||''}`}
function approvalSelection(){
  if(!(state.approvalSelection instanceof Set))state.approvalSelection=new Set();
  return state.approvalSelection;
}
function approvalNodeDef(r){
  const nodeId=waitingNodeId(r);
  if(!nodeId)return null;
  return (r?.workflowSnapshot?.nodes||[]).find(n=>n.id===nodeId)||null;
}
function approvalSelectable(r){
  if(r?.approvalUnavailable)return false;
  if(!r||r.status!=='waiting'||!runAcceptsApproval(r))return false;
  const nodeId=waitingNodeId(r),nr=r.nodes?.[nodeId];
  if(configuredOriginalGate(r,approvalNodeDef(r))||originalStageGate(approvalNodeDef(r))||originalProductGate(approvalNodeDef(r))||packagedProductGate(r,approvalNodeDef(r))||deliveryReviewStage(r)==='testing'||r.workflowSnapshot?.tags?.includes('delivery-review-v1')||nodeDecisionBlock(r,nodeId)||deliveryReviewStage(r)==='product')return false;
  return !!nodeId&&nr?.status==='waiting_approval'&&!turnsExhausted(nr)&&!runRecoveryKind(nr);
}
function approvalSelectedRuns(items){
  const selection=approvalSelection();
  return (items||[]).filter(r=>approvalSelectable(r)&&selection.has(approvalKey(r.id,waitingNodeId(r))));
}
function pruneApprovalSelection(items){
  const selection=approvalSelection(),valid=new Set((items||[]).filter(approvalSelectable).map(r=>approvalKey(r.id,waitingNodeId(r))));
  for(const key of [...selection])if(!valid.has(key))selection.delete(key);
  if(valid.size<2)selection.clear();
  return selection;
}
function approvalBatchEnabled(){return (state.approvalItems||[]).filter(approvalSelectable).length>=2}
function approvalSelectBoxHTML(r){
  if(!approvalSelectable(r)||!approvalBatchEnabled())return '';
  const key=approvalKey(r.id,waitingNodeId(r)),checked=approvalSelection().has(key)?' checked':'';
  return `<label class="ap-batch-check" title="选中后可批量处理"><input type="checkbox" data-ap-select="${escapeHTML(r.id)}" data-ap-node="${escapeHTML(waitingNodeId(r))}"${checked} aria-label="选中这条待确认"></label>`;
}
function approvalBatchBarHTML(items){
  const selectable=(items||[]).filter(approvalSelectable);
  if(selectable.length<2)return '';
  const chosen=approvalSelectedRuns(items),all=chosen.length===selectable.length,disabled=chosen.length?'':' disabled';
  return `<label class="ap-batch-check ap-batch-all"><input type="checkbox" data-ap-select-all${all?' checked':''}>${lfT(`全选可审批的 ${selectable.length} 条`,`Select all ${selectable.length} approvable`)}</label><span class="ap-batch-count" data-ap-batch-count>${approvalBatchCountText(chosen.length)}</span><span class="ap-batch-tip">${lfT('逐条执行原有审批，结果会汇总','Each run is approved in turn; results are summed up')}</span><span class="ap-batch-actions"><button type="button" class="button ghost small" data-ap-batch-reject${disabled}>${lfT('批量退回上游','Send back upstream')}</button><button type="button" class="button primary small" data-ap-batch-approve${disabled}>${lfT('批量通过','Approve selected')}</button></span>`;
}
function approvalBatchCountText(n){return lfT(`已选 ${n} 条`,`${n} selected`)}
// A bulk failure line pairs the LOOP name (user data, kept as typed) with the server error. The
// summary toast is marked as user data, so in English the error is translated here on its own.
function approvalFailureLine(run,err){
  const name=run?.workflowSnapshot?.name||run?.id||'',msg=String(err?.message||err||'');
  return lfT(`${name}：${msg}`,`${name}: ${typeof window.lfTranslate==='function'?window.lfTranslate(msg):msg}`);
}
function refreshApprovalBatchUI(){
  const items=state.approvalItems||[],chosen=approvalSelectedRuns(items),selectable=items.filter(approvalSelectable);
  document.querySelectorAll('#approvalList [data-ap-select]').forEach(box=>{
    const on=approvalSelection().has(approvalKey(box.dataset.apSelect,box.dataset.apNode));
    box.checked=on;box.closest('.ap-card')?.classList.toggle('is-selected',on);
  });
  const all=document.querySelector('#approvalBatch [data-ap-select-all]');
  if(all)all.checked=selectable.length>0&&chosen.length===selectable.length;
  const count=document.querySelector('#approvalBatch [data-ap-batch-count]');
  if(count)count.textContent=approvalBatchCountText(chosen.length);
  document.querySelectorAll('#approvalBatch [data-ap-batch-approve],#approvalBatch [data-ap-batch-reject]').forEach(b=>{b.disabled=!chosen.length});
}
async function batchApproveApprovals(){
  const items=approvalSelectedRuns(state.approvalItems||[]);
  if(!items.length)return toast(lfT('请先勾选要批量通过的条目','Select the runs to approve first'),'err');
  if(!await afConfirm({title:lfT(`批量通过 ${items.length} 条`,`Approve ${items.length} ${items.length===1?'run':'runs'}`),message:lfT(`将逐条批准这 ${items.length} 条运行当前的人工确认节点，批准后各自继续下游。批量通过不会携带卡片里填写的补充上下文。`,`This approves the current human gate of ${items.length} ${items.length===1?'run':'runs'} one by one, and each continues downstream. Bulk approve does not carry any extra context typed on the cards.`),messageData:true,confirmText:lfT(`确认通过 ${items.length} 条`,`Approve ${items.length}`)}))return;
  const passed=[],failed=[];
  for(const r of items){
    const nodeId=waitingNodeId(r);
    try{await api(`/api/runs/${encodeURIComponent(r.id)}/approve`,{method:'POST',body:JSON.stringify({nodeId,expected:approvalExpectation(r,nodeId)})});passed.push(approvalKey(r.id,nodeId))}
    catch(e){failed.push(approvalFailureLine(r,e))}
  }
  passed.forEach(key=>approvalSelection().delete(key));
  await renderApprovals(false);
  if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  if(!failed.length)return toast(lfT(`已批量通过 ${passed.length} 条`,`Approved ${passed.length} ${passed.length===1?'run':'runs'}`),'ok',undefined,{data:true});
  toast(lfT(`已通过 ${passed.length} 条，${failed.length} 条失败：${failed.slice(0,3).join('；')}${failed.length>3?'…':''}`,
    `Approved ${passed.length}, ${failed.length} failed: ${failed.slice(0,3).join('; ')}${failed.length>3?'…':''}`),'err',undefined,{data:true});
}
async function batchRejectApprovals(){
  const items=approvalSelectedRuns(state.approvalItems||[]);
  if(!items.length)return toast(lfT('请先勾选要批量退回的条目','Select the runs to send back first'),'err');
  const nodesOf=r=>r.workflowSnapshot?.nodes||[];
  const withTarget=items.map(r=>({run:r,target:reworkTarget(approvalNodeDef(r),nodesOf(r),r.workflowSnapshot)})).filter(x=>x.target);
  if(!withTarget.length)return toast(lfT('选中的运行都没有配置上游返工目标，只能逐条处理','None of the selected runs has an upstream step to send work back to — handle them one by one'),'err');
  const reason=await afPrompt({title:lfT(`批量退回 ${withTarget.length} 条`,`Send back ${withTarget.length} ${withTarget.length===1?'run':'runs'}`),message:lfT(`将把这些运行分别退回到各自配置的上游节点重做，并重置其下游；未配置返工目标的 ${items.length-withTarget.length} 条会跳过。请输入统一的返工原因：`,`Each run goes back to its own upstream step and has its downstream reset; ${items.length-withTarget.length} without a rework target will be skipped. Enter one reason for all of them:`),messageData:true,defaultValue:withTarget.some(x=>approvalNodeDef(x.run)?.requireRejectReason)?'':lfT('验证未通过，请上游修复后重新提交','Verification failed — fix it upstream and resubmit'),multiline:true,confirmText:lfT('批量退回','Send back')});
  if(reason===null||reason===undefined||!String(reason).trim())return;
  const rejected=[],failed=[];
  for(const {run,target} of withTarget){
    const nodeId=waitingNodeId(run);
    try{await api(`/api/runs/${encodeURIComponent(run.id)}/reject`,{method:'POST',body:JSON.stringify({nodeId,expected:approvalExpectation(run,nodeId),targetId:target.id,reason:String(reason).trim()})});rejected.push(approvalKey(run.id,nodeId))}
    catch(e){failed.push(approvalFailureLine(run,e))}
  }
  rejected.forEach(key=>approvalSelection().delete(key));
  await renderApprovals(false);
  if(state.drawerOpen&&state.issueDetailData?.issue)openIssueDetail(state.issueDetailData.issue.id,'sop');
  const skipped=items.length-withTarget.length;
  toast(lfT(`已退回 ${rejected.length} 条${skipped?`，跳过 ${skipped} 条（无返工目标）`:''}${failed.length?`，${failed.length} 条失败：${failed.slice(0,3).join('；')}`:''}`,
    `Sent back ${rejected.length} ${rejected.length===1?'run':'runs'}${skipped?`, skipped ${skipped} (no rework target)`:''}${failed.length?`, ${failed.length} failed: ${failed.slice(0,3).join('; ')}`:''}`),failed.length?'err':'ok',undefined,{data:true});
}
function bindApprovalBatch(){
  const host=$('#approvalBatch');if(!host)return;
  const selectAll=host.querySelector('[data-ap-select-all]');
  if(selectAll)selectAll.onchange=()=>{
    const selection=approvalSelection();
    (state.approvalItems||[]).filter(approvalSelectable).forEach(r=>{
      const key=approvalKey(r.id,waitingNodeId(r));
      if(selectAll.checked)selection.add(key);else selection.delete(key);
    });
    refreshApprovalBatchUI();
  };
  const approve=host.querySelector('[data-ap-batch-approve]');if(approve)approve.onclick=()=>batchApproveApprovals();
  const reject=host.querySelector('[data-ap-batch-reject]');if(reject)reject.onclick=()=>batchRejectApprovals();
}

// The decision / paused panels are shared with the issue drawer and run detail, so
// only the card shell changes here; #approvalsView CSS reorders their buttons.
function approvalCardHTML(r){
  if(r.approvalUnavailable)return `<div class="ap-card" role="alert">${escapeHTML(r.id)} · ${lfT('无法核对本轮详情，请刷新后重试。','Unable to verify this round. Refresh and try again.')}</div>`;
  const nodeId=waitingNodeId(r),node=r.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  const task=(state.data.tasks||[]).find(t=>t.runId===r.id),issue=(state.data.issues||[]).find(i=>i.id===(task?.issueId||r.executionContext?.issueId));
  const alignRun=r.workflowId==='scheduled-baseline-align'||r.workflowSnapshot?.id==='scheduled-baseline-align';
  const repoName=r.repository?.name;
  const title=alignRun
    ?`${repoName||lfT('定时任务','Scheduled task')} · ${lfT('确认对齐基线','Confirm baseline alignment')}`
    :issue?.title||workflowDisplayName(r.workflowSnapshot||{})||r.workflowId;
  const titleAttribute=issue?.title&&!alignRun?'data-i18n-data':'data-i18n-skip';
  const key=alignRun?'定时任务基线':issue?issueKeyFor(issue,(state.data.projects||[]).find(p=>p.id===issue.projectId)):'未关联需求';
  const keyHTML=issue&&!alignRun?`<code class="ap-key">${escapeHTML(key)}</code>`:`<span class="ap-key">${escapeHTML(key)}</span>`;
  const sep='<span class="ap-sep" aria-hidden="true">·</span>';
  const sideButton=r.approvalOnly&&!issue?'':issue?`<button class="button ghost small" data-open-issue="${escapeHTML(issue.id)}">打开需求</button>`:`<button class="button ghost small" data-open-logs="${escapeHTML(r.id)}">${alignRun?'查看对齐详情':'排查日志'}</button>`;
  const more=!r.approvalOnly&&canDecideRun(r)?`<div class="ap-more"><button type="button" class="ap-more-toggle" data-ap-more title="更多操作" aria-label="更多操作" aria-haspopup="menu" aria-expanded="false">${huiIcon('more-horizontal')}</button><div class="ap-more-menu" role="menu" hidden><button type="button" class="ap-menu-item danger" role="menuitem" data-cancel-run="${escapeHTML(r.id)}">${huiIcon('close')}<span>取消流程</span></button></div></div>`:'';
  const decision=r.pauseRequested?(canDecideRun(r)?pausedRunPanelHTML(r):humanDecisionPanelHTML(r.id,nodeId,r.nodes?.[nodeId],node,r.workflowSnapshot?.nodes||[],r)):humanDecisionPanelHTML(r.id,nodeId,r.nodes?.[nodeId],node,r.workflowSnapshot?.nodes||[],r);
  const overdue=approvalOverdue(r,nodeId);
  const noteKey=`${approvalKey(r.id,nodeId)}:${r.nodes?.[nodeId]?.attempt??0}:${r.pauseRequested?'paused':'waiting'}`;
  const stepName=workflowStepDisplayName(r.workflowSnapshot,node);
  const testing=deliveryReviewStage(r)==='testing'&&nodeId==='test'&&!r.pauseRequested&&!runRecoveryKind(r.nodes?.[nodeId]);
  if(nodeId==='review'&&node?.type==='approval'&&deliveryReviewStage(r)==='product'&&!r.pauseRequested&&!runRecoveryKind(r.nodes?.[nodeId])){
    return `<div class="ap-card" data-ap-note-key="${escapeHTML(noteKey)}"><div class="ap-card-head"><div class="ap-main"><div class="ap-head"><b data-i18n-data>${escapeHTML(title)} · 等待产品确认</b></div></div>${more}</div><div class="ap-body">${decision}<details><summary>运行信息</summary>${keyHTML} · ${waitingForText(r,nodeId)} ${sideButton}${!r.approvalOnly?refreshRunSOPButtonHTML(r):''}</details></div></div>`;
  }
  return `<div class="ap-card${approvalSelectable(r)&&approvalSelection().has(approvalKey(r.id,waitingNodeId(r)))?' is-selected':''}" data-ap-note-key="${escapeHTML(noteKey)}"><div class="ap-card-head">${approvalSelectBoxHTML(r)}<div class="ap-main"><div class="ap-head"><b ${titleAttribute}>${escapeHTML(title)}${testing?' · 功能测试':''}</b>${approvalStatusBadgeHTML(r.pauseRequested)}</div><div class="ap-meta">${keyHTML}${sep}${approvalStepMetaHTML(r.pauseRequested,stepName)}${sep}<span${overdue?' class="approval-overdue"':''} data-i18n-data>${waitingForText(r,nodeId)}</span></div></div><div class="ap-side">${sideButton}${!testing&&!r.approvalOnly&&!r.pauseRequested?refreshRunSOPButtonHTML(r):''}${more}</div></div>${decision?`<div class="ap-body">${decision}</div>`:''}</div>`;
}
function closeApprovalMoreMenus(except){
  document.querySelectorAll('#approvalsView .ap-more.is-open').forEach(more=>{
    if(more===except)return;
    more.classList.remove('is-open');
    more.querySelector('.ap-more-menu')?.setAttribute('hidden','');
    more.querySelector('[data-ap-more]')?.setAttribute('aria-expanded','false');
  });
}
let approvalMoreMenusBound=false;
function bindApprovalMoreMenus(host){
  host.querySelectorAll('[data-ap-more]').forEach(toggle=>toggle.onclick=()=>{
    const more=toggle.closest('.ap-more'),open=!more.classList.contains('is-open');
    closeApprovalMoreMenus(more);
    more.classList.toggle('is-open',open);
    more.querySelector('.ap-more-menu').hidden=!open;
    toggle.setAttribute('aria-expanded',String(open));
  });
  if(approvalMoreMenusBound)return;
  approvalMoreMenusBound=true;
  document.addEventListener('pointerdown',e=>{if(!(e.target instanceof Element)||!e.target.closest('#approvalsView .ap-more'))closeApprovalMoreMenus()});
  document.addEventListener('keydown',e=>{
    if(e.key!=='Escape')return;
    const open=document.querySelector('#approvalsView .ap-more.is-open');
    if(!open)return;
    const hadFocus=open.contains(document.activeElement);
    closeApprovalMoreMenus();
    if(hadFocus)open.querySelector('[data-ap-more]')?.focus();
  });
  document.addEventListener('scroll',e=>{if(!(e.target instanceof Element&&e.target.closest('.ap-more-menu')))closeApprovalMoreMenus()},true);
}
// Only the decision event identifies the gate. Never match a display name or reuse a newer attempt.
function approvalHistoryEvidence(entry,run){
  const {nodeId,attempt}=entry,at=Date.parse(entry.timestamp);
  const step=run.nodes?.[nodeId];
  const definition=run.workflowSnapshot?.nodes?.find(n=>n.id===nodeId);
  const before=value=>Date.parse(value)>0&&Date.parse(value)<=at;
  const same=entry.result==='gate.approved'&&step?.attempt===attempt&&step.status==='succeeded'&&before(step.finishedAt);
  const gate=same&&step.gateResult;
  const content=[gate?.actionRequired,gate?.summary,gate?.reason,...(gate?.findings||[]).map(f=>f.title)].filter(Boolean);
  if(!content.length&&same&&definition?.type==='approval')content.push(definition.taskPrompt);
  const files=(run.artifacts||[]).filter(a=>a.id&&a.runId===entry.runId&&before(a.createdAt));
  const originals=files.filter(a=>a.nodeId===nodeId&&a.attempt===attempt&&a.path!=='decision.md');
  const sourceId=definition?.reviewSource,source=run.nodes?.[sourceId],batch=source?.reviewBatch;
  if(same&&configuredOriginalGate(run,definition)){
    const accepted=configuredReviewFiles(run,definition,true);
    if(accepted?.every(a=>before(a.createdAt)))originals.push(...accepted);
  }
  if(same&&originalStageGate(definition)){
    const accepted=originalStageFiles(run,definition,true);
    if(accepted?.every(a=>before(a.createdAt)))originals.push(...accepted.filter(a=>!['database-evidence','test-plan-evidence'].includes(a.name)));
  }
  // Source and gate attempts advance independently. Only the accepted manifest binds them.
  if(same&&sourceId&&source?.status==='succeeded'&&source.attempt>0&&batch?.accepted&&batch.digest&&batch.files?.length){
    const refs=new Map(batch.files.map(f=>[f.id,f.sha256]));
    const matched=files.filter(a=>a.nodeId===sourceId&&a.attempt===source.attempt&&!a.stale&&a.sha256&&refs.get(a.id)===a.sha256);
    if(refs.size===batch.files.length&&matched.length===refs.size&&new Set(matched.map(a=>a.id)).size===refs.size)originals.push(...matched);
  }
  // Unbatched deliveries expose only upstream evidence already completed when the gate opened.
  const stage=deliveryReviewStage(run);
  if(same&&stage&&definition&&!sourceId&&before(step.startedAt)){
    const upstream=new Set([nodeId]);
    for(const id of upstream)for(const edge of run.workflowSnapshot.edges||[])if(edge.target===id)upstream.add(edge.source);
    for(const a of files){
      const owner=run.nodes[a.nodeId];
      if(a.nodeId===nodeId||!upstream.has(a.nodeId)||a.stale||owner?.status!=='succeeded'||!a.attempt||owner.attempt!==a.attempt)continue;
      if(!before(owner.finishedAt)||Date.parse(owner.finishedAt)>Date.parse(step.startedAt)||Date.parse(a.createdAt)>Date.parse(step.startedAt))continue;
      const evidence=stage==='delivery'&&nodeId==='accept'&&(/^delivery\/(development|results|routing)\.json$/.test(a.path)||a.path?.startsWith('delivery/confirmed/'));
      if(evidence||deliveryReviewTitle(stage,a))originals.push(a);
    }
  }
  return {content:[...new Set(content.filter(Boolean))].join('\n'),originals};
}

function bindHistoryDetail(row,entry){
  const button=row.querySelector('button'),panel=row.querySelector('section');
  button.onclick=async()=>{
    const opening=panel.hidden;
    panel.hidden=!opening;
    button.setAttribute('aria-expanded',String(opening));
    button.textContent=opening?lfT('收起','Collapse'):lfT('查看','View');
    panel.replaceChildren();
    if(!opening)return;
    if(!entry.runId||!entry.nodeId||!(entry.attempt>0)){
      panel.textContent=lfT('旧记录未保存完整轮次信息，仅显示审批记录。','Only the decision is available for this older record.');
      return;
    }
    const body=document.createElement('p');
    panel.append(body);
    body.textContent=lfT('正在读取本轮内容…','Loading this review…');
    try{
      const run=await api('/api/runs/'+encodeURIComponent(entry.runId),{silent:true});
      if(!body.isConnected||run?.id!==entry.runId||run.approvalOnly)throw new Error();
      const {content,originals}=approvalHistoryEvidence(entry,run);
      body.textContent=content||lfT('未留存可核对的本轮审核正文。','No verified review text for this attempt.');
      const list=document.createElement('div');
      list.className='approval-artifacts';
      if(!originals.length)list.textContent=lfT('本轮材料已清理或无法核对。','Files were cleared or could not be verified.');
      for(const a of originals){
        const open=document.createElement('button');
        open.type='button';
        open.className='button ghost small';
        const path=(a.path||a.name||a.id).replace(/^delivery\/confirmed\//,'');
        open.textContent=path.replace(/^prototypes\//,lfT('体验原型 · ','Prototype · ')).replace(/^requirements\//,lfT('需求说明 · ','Requirements · '));
        open.onclick=()=>previewArtifact({id:run.id,artifacts:originals},a.id,open);
        list.append(open);
      }
      panel.append(list);
    }catch{
      body.textContent=lfT('无法读取本轮内容，可能已清理或没有查看权限。','This review is unavailable or you no longer have access.');
    }
  };
}
let approvalHistoryRequest=0;
async function renderApprovalHistory(){
  const host=$('#approvalHistory'),ticket=++approvalHistoryRequest;
  host.textContent=lfT('正在加载历史记录…','Loading history…');
  try{
    const entries=await api('/api/approvals/history',{silent:true});
    if(ticket!==approvalHistoryRequest)return;
    const hint=lfT('仅展示能确认由你处理、且你仍有权查看的审批。','Only decisions attributed to you and still accessible to you are shown.');
    host.innerHTML=`<p class="ap-history-hint">${hint}</p>`+(entries.map(entry=>{
      const approved=entry.result==='gate.approved';
      const round=entry.attempt?lfT('第 '+entry.attempt+' 轮','Attempt '+entry.attempt):'';
      const title=entry.issueTitle||entry.issueId||entry.workflow||entry.runId;
      const detail=[entry.workflow!==title&&entry.workflow,entry.node,round,entry.runId].filter(Boolean).join(' · ');
      return `<article class="ap-history-row">
        <div><strong class="hui-badge" data-tone="${approved?'success':'warning'}">${approved?lfT('已通过','Approved'):lfT('已退回','Sent back')}</strong>
        <b>${escapeHTML(title)}</b><time>${escapeHTML(new Date(entry.timestamp).toLocaleString())}</time>
        <button type="button" class="button ghost small" aria-expanded="false">${lfT('查看','View')}</button></div>
        <small>${escapeHTML(detail)}</small>
        <p>${escapeHTML(entry.note||lfT('未填写意见','No comment'))}</p><section hidden></section></article>`;
    }).join('')||`<div class="approval-empty">${lfT('暂无审批历史','No approval history yet')}</div>`);
    host.querySelectorAll('.ap-history-row').forEach((row,i)=>bindHistoryDetail(row,entries[i]));
  }catch(error){
    if(ticket===approvalHistoryRequest)host.textContent=lfT('历史记录加载失败，请点击刷新重试。','Could not load history. Select Refresh to try again.');
  }
}
function selectApprovalView(view,refresh=true){
  const history=view==='history';
  ++approvalHistoryRequest;
  $('#approvalHistory').hidden=!history;
  $('#approvalsView').classList.toggle('ap-show-history',history);
  document.querySelectorAll('[data-ap-view]').forEach(b=>b.setAttribute('aria-pressed',String(b.dataset.apView===view)));
  if(refresh)return renderApprovals(false);
}
// 只复用本页取回的完整详情。列表摘要没有 reviewBatch，不能用摘要 nodes 覆盖详情。
const approvalDetails=new WeakMap();
const failedReviewPreviews=new WeakSet();
let approvalListRequest=0,approvalListReady=true;
function approvalIdentity(){
  const user=state.currentUser;
  return JSON.stringify([state.projectFilter,state.authRequired,user?.id,!!user?.isGuest,user?.isPlatformAdmin]);
}
function approvalCardAllowed(runId,nodeId,reject=false){
  const run=state.approvalItems?.find(r=>r.id===runId);
  return !!run&&(reject||!failedReviewPreviews.has(run))&&run===cachedRun(runId)&&waitingNodeId(run)===nodeId&&
    !nodeDecisionBlock(run,nodeId)&&approvalItems().includes(run);
}
// 只核当前门禁的声明和直接上游清理步骤。普通审批可以与其他清单共存。
function missingApprovalSource(wf,gate,summary,previous){
  if(!gate)return false;
  if([summary,previous].some(r=>r?.workflowSnapshot?.nodes?.some(n=>n.id===gate&&n.reviewSource)))return true;
  return !!wf.edges?.some(e=>e.target===gate&&wf.nodes.some(n=>n.id===e.source&&n.reviewCleanup));
}
function approvalVersion(run,detail=false){
  const id=waitingNodeId(run);
  const source=detail&&run.workflowSnapshot?.nodes?.find(n=>n.id===id)?.reviewSource;
  const lock=source&&run.nodes?.[source];
  return JSON.stringify([approvalIdentity(),
    run.id,run.workflowId,run.executionContext?.projectId,run.updatedAt,run.status,run.artifactCount||0,id,approvalExpectation(run,id),lock?.attempt,lock?.reviewBatch?.digest]);
}
async function renderApprovals(background=false){
  document.querySelectorAll('[data-ap-view]').forEach(b=>b.onclick=()=>selectApprovalView(b.dataset.apView));
  if(!background && $('#approvalHistory')?.hidden===false)return renderApprovalHistory();
  // 刷新期间和失败后，后台重绘不得用上次成功的列表恢复审批。
  if(background&&!approvalListReady)return;
  if(!background)approvalListReady=false;
  const request=++approvalListRequest,userId=state.currentUser?.id;
  const owner=approvalIdentity();
  const current=()=>request===approvalListRequest&&owner===approvalIdentity();
  if(state.authRequired&&activeViewName()==='approvals')await refreshAssignedApprovals();
  if(!current())return;
  if(!background){
    try{
      const ticket=issueSnapshotTicket(),[runs,tasks,issues]=await Promise.all([api('/api/runs'),api('/api/tasks'),api('/api/issues')]);
      if(!current())return;
      if(!Array.isArray(runs)||!applyIssueSnapshot(ticket,{runs,tasks,issues}))throw new Error('审批列表已变化');
    }catch{
      if(!current())return;
      state.approvalItems=[];
      $('#approvalList').innerHTML=`<div class="ap-card" role="alert">${lfT('无法核对待办，请刷新后重试。','Unable to verify approvals. Refresh and try again.')}</div>`;
      $('#approvalBatch').hidden=true;
      $('#approvalStats').textContent='';
      return;
    }
  }
  const summaries=approvalItems();
  const loaded=await Promise.all(summaries.map(async summary=>{
    if(summary.approvalOnly)return summary;
    const version=approvalVersion(summary);
    const matches=full=>{
      if(!full||full.approvalOnly||!full.updatedAt||approvalVersion(full)!==version||
         !full.workflowSnapshot?.nodes?.length||(full.artifacts?.length||0)!==(summary.artifactCount||0))return false;
      const gate=waitingNodeId(full),source=full.workflowSnapshot.nodes.find(n=>n.id===gate)?.reviewSource;
      if(!source){
        const previous=state.approvalItems?.find(r=>r.id===full.id&&approvalDetails.get(r)===approvalVersion(r,true)&&approvalVersion(r)===version);
        return !missingApprovalSource(full.workflowSnapshot,gate,summary,previous);
      }
      const lock=full.nodes[source],listed=summary.nodes[source];
      return !!listed&&!!lock?.reviewBatch?.digest&&Array.isArray(lock.reviewBatch.files)&&
        lock.attempt===listed.attempt&&lock.status===listed.status&&
        (!listed.reviewBatch||listed.reviewBatch.digest===lock.reviewBatch.digest);
    };
    if(userId&&approvalDetails.get(summary)===approvalVersion(summary,true)&&matches(summary))return summary;
    try{
      const full=await api(`/api/runs/${encodeURIComponent(summary.id)}`,{silent:true});
      if(matches(full))return full;
    }catch(e){}
    return {...summary,approvalUnavailable:true};
  }));
  if(!current()||summaries.some(r=>!r.approvalOnly&&!state.data.runs.includes(r)))return;
  loaded.forEach((run,i)=>{
    if(run.approvalOnly||run.approvalUnavailable)return;
    approvalDetails.set(run,approvalVersion(run,true));
    state.data.runs[state.data.runs.indexOf(summaries[i])]=run;
  });
  const available=new Set(approvalItems().map(run=>run.id));
  const items=loaded.filter(run=>available.has(run.id));
  $('#approvalLiveState').classList.toggle('active',items.length>0);
  const updated=$('#approvalLiveState [data-updated]');if(updated)updated.textContent=`更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`;
  updateApprovalBadge();
  paintApprovalReminderButton();
  const overdue=items.filter(run=>approvalOverdue(run)).length;
  $('#approvalStats').innerHTML=`<span class="issue-stat"><b>${items.length}</b> 条待确认</span>${overdue?`<span class="issue-stat approval-overdue" data-i18n-data>${lfT(`${overdue} 条等待超过 1 小时`,`${overdue} waiting at least an hour`)}</span>`:''}`;
  approvalListReady=true;
  state.approvalItems=items;pruneApprovalSelection(items);
  const batch=$('#approvalBatch');
  if(batch){batch.innerHTML=approvalBatchBarHTML(items);batch.hidden=!batch.innerHTML;bindApprovalBatch()}
  const host=$('#approvalList');
  const drafts=new Map();
  host.querySelectorAll('[data-ap-note-key]').forEach(card=>{
    const field=card.querySelector('[data-human-context]');
    if(field)drafts.set(card.dataset.apNoteKey,{
      value:field.value,focused:document.activeElement===field,
      start:field.selectionStart,end:field.selectionEnd,direction:field.selectionDirection
    });
  });
  host.innerHTML=items.map(approvalCardHTML).join('')||`<div class="approval-empty"><div class="empty-box"><span class="ap-empty-icon">${huiIcon('check')}</span><b>没有需要你拍板的需求</b><p>流程停在人工确认节点时会出现在这里。</p></div></div>`;
  host.querySelectorAll('[data-ap-note-key]').forEach(card=>{
    const draft=drafts.get(card.dataset.apNoteKey);
    const field=card.querySelector('[data-human-context]');
    if(!draft||!field)return;
    field.value=draft.value;
    if(draft.focused){
      field.focus({preventScroll:true});
      field.setSelectionRange(draft.start,draft.end,draft.direction);
    }
  });
  host.querySelectorAll('[data-open-issue]').forEach(b=>b.onclick=()=>openIssueDetail(b.dataset.openIssue,'sop'));
  host.querySelectorAll('[data-open-logs]').forEach(b=>b.onclick=()=>openRunFromId(b.dataset.openLogs,{forceRuns:true}));
  host.querySelectorAll('[data-cancel-run]').forEach(b=>b.onclick=()=>{closeApprovalMoreMenus();cancelRunFlow(b.dataset.cancelRun)});
  bindApprovalMoreMenus(host);
  host.querySelectorAll('[data-ap-select]').forEach(box=>{box.onchange=()=>{const key=approvalKey(box.dataset.apSelect,box.dataset.apNode);if(box.checked)approvalSelection().add(key);else approvalSelection().delete(key);refreshApprovalBatchUI()}});
  bindWaitingActions(host);
}
