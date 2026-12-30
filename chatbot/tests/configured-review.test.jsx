import React from "react";
import { render, screen, fireEvent } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import RunAlerts from "../src/RunAlerts";

function reviewRun() {
  const paths=["drafts/first.html","drafts/second.html","notes/decision.md"];
  const outputs=paths.map((path,i)=>({name:"file-"+i,path,mediaType:i<2?"text/html":"text/markdown",required:true}));
  const artifacts=outputs.map((output,i)=>({...output,id:"original-"+i,runId:"nested",nodeId:"author",attempt:2,sha256:"sha-"+i}));
  return {id:"nested",status:"waiting",executionContext:{parentRunId:"root"},
    workflowSnapshot:{id:"custom-review",nodes:[{id:"author",type:"agent",artifactOutputs:outputs},{id:"validate",type:"script"},{id:"signoff",type:"approval",reviewSource:"validate",reviewDocuments:outputs.map(a=>({nodeId:"author",name:a.name}))}]},
    nodes:{author:{status:"succeeded",attempt:2},validate:{status:"succeeded",attempt:2,reviewBatch:{kind:"workflow-originals",files:artifacts.map(({id,sha256})=>({id,sha256}))}},signoff:{status:"waiting_approval",attempt:2}},artifacts};
}

test("configured review opens the exact declared originals of a nested custom workflow",()=>{
  const run=reviewRun(),onPreview=vi.fn();
  render(<RunAlerts runs={[run]} onPreview={onPreview} readOnly/>);
  for(let i=0;i<run.artifacts.length;i++){
    fireEvent.click(screen.getByText(run.artifacts[i].path));
    expect(onPreview).toHaveBeenLastCalledWith(expect.objectContaining({url:`/api/runs/nested/artifacts/original-${i}`}));
  }
  expect(screen.queryByText("确认清单并通过")).toBeNull();
});

test.each(["stale","attempt","digest","declaration","accepted"])("configured review with %s mismatch exposes no original shortcut",scenario=>{
  const run=reviewRun();
  if(scenario==="stale")run.artifacts[0].stale=true;
  if(scenario==="attempt")run.artifacts[0].attempt=1;
  if(scenario==="digest")run.nodes.validate.reviewBatch.files[0].sha256="changed";
  if(scenario==="declaration")run.workflowSnapshot.nodes[0].artifactOutputs[0].path="other.html";
  if(scenario==="accepted")run.nodes.validate.reviewBatch.accepted=true;
  render(<RunAlerts runs={[run]} onPreview={vi.fn()} readOnly/>);
  expect(screen.getByText("请在审核页核对本轮文件和权限。")).toBeTruthy();
  expect(screen.queryByText(run.artifacts[0].path)).toBeNull();
});
