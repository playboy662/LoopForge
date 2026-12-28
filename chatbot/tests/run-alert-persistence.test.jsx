import React from "react";
import { act, render, renderHook, screen } from "@testing-library/react";
import { expect, test, vi } from "vitest";
import { api } from "../src/api";
import RunAlerts from "../src/RunAlerts";
import { useConversationRuns } from "../src/runs";

vi.mock("../src/api", async original => ({ ...(await original()), api: vi.fn() }));
const failed = { id: "run-end", status: "failed", nodes: {
  n: { status: "failed", attempt: 1, reworkCount: 0, error: "technical trace" },
} };

test("only the admin sees details and a reader cannot retry", () => {
  const { rerender } = render(<RunAlerts runs={[failed]} user={{id:1}} readOnly />);
  expect(screen.queryByText(/technical trace|重试节点/)).toBeNull();
  expect(screen.getByText(/此步骤未能完成/)).toBeTruthy();
  rerender(<RunAlerts runs={[failed]} user={{id:2,isPlatformAdmin:true}} />);
  expect(screen.getByText(/technical trace/)).toBeTruthy();
});

test("terminal runs refresh independently, on retry and on revocation", async () => {
  vi.useFakeTimers();
  try {
    const session = { id:"a", runId:"run-end", messages:[{runIds:["run-live"]}] };
    let denied = false;
    api.mockImplementation(async path => {
      if (path.endsWith("live")) return {id:"run-live",status:"running"};
      if (denied) throw Object.assign(new Error(), {status:403});
      return failed;
    });
    const {result,rerender,unmount} = renderHook(refresh => useConversationRuns(session,refresh,"one"), {initialProps:0});
    const advance = ms => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
    await advance(10000);
    const calls = id => api.mock.calls.filter(([path])=>path.endsWith(id)).length;
    expect(calls("live")).toBe(5);
    expect(calls("end")).toBe(1);
    await advance(50000);
    expect(calls("end")).toBe(2);
    rerender(1);
    await advance(0);
    expect(calls("end")).toBe(3);
    denied = true;
    await act(async()=> { window.dispatchEvent(new Event("focus")); });
    expect(result.current.map(run=>run.id)).toEqual(["run-live"]);
    unmount();
  } finally { vi.useRealTimers(); }
});
