import React from "react";
import { render, screen, fireEvent } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import RunAlerts from "../src/RunAlerts";

test("product alert opens only this round's prototype and requirement, including child runs", () => {
  const onPreview = vi.fn();
  const run = { id:"child",status:"waiting",executionContext:{parentRunId:"parent"},
    workflowSnapshot:{id:"generic-full-delivery-product",nodes:[{id:"review",type:"approval"}]},
    nodes:{review:{attempt:2,status:"waiting_approval"},design:{attempt:2,status:"succeeded",gateResult:{summary:"编号不能修改。"}},prototype:{attempt:2,status:"succeeded"}},
    artifacts:[{id:"old",nodeId:"prototype",attempt:1,path:"prototype.html"},{id:"new",nodeId:"prototype",attempt:2,path:"delivery/prototype.html"},{id:"doc",nodeId:"design",attempt:2,path:"delivery/prd.md"}]};
  const {rerender}=render(<RunAlerts runs={[run]} onPreview={onPreview} readOnly />);
  expect(screen.getByText("编号不能修改。")).toBeTruthy();
  fireEvent.click(screen.getByText("查看交互原型"));
  expect(onPreview).toHaveBeenCalledWith(expect.objectContaining({kind:"html",url:"/api/runs/child/artifacts/new"}));
  fireEvent.click(screen.getByText("查看需求说明"));
  expect(onPreview).toHaveBeenCalledWith(expect.objectContaining({url:"/api/runs/child/artifacts/doc"}));
  run.artifacts[1].stale=true;
  rerender(<RunAlerts runs={[run]} onPreview={onPreview} readOnly />);
  expect(screen.queryByText("查看交互原型")).toBeNull();
});

test("a frozen batch offers all current files and no direct approval",()=>{
  const onPreview=vi.fn();
  const artifacts=["prototypes/A/index.html","prototypes/B/index.html","requirements/仓库.md"].map((p,i)=>({id:"doc"+i,nodeId:"pack",path:"delivery/confirmed/"+p,attempt:2,sha256:"sha"+i}));
  const run={id:"r",status:"waiting",workflowSnapshot:{id:"generic-full-delivery-product",nodes:[{id:"review",type:"approval",reviewSource:"pack"}]},nodes:{review:{status:"waiting_approval",attempt:2},pack:{status:"succeeded",attempt:2,reviewBatch:{kind:"product",files:artifacts.map(({id,sha256})=>({id,sha256}))}},design:{gateResult:{summary:"编号不能重复。"}}},artifacts};
  render(<RunAlerts runs={[run]} onPreview={onPreview} readOnly/>);
  expect(screen.getAllByText(/体验原型/)).toHaveLength(2);
  fireEvent.click(screen.getByText(/B\/index/));
  expect(onPreview).toHaveBeenCalledWith(expect.objectContaining({url:"/api/runs/r/artifacts/doc1"}));
  expect(screen.queryByText("确认清单并通过")).toBeNull();
});
