import React, { createRef } from "react";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import MentionPicker from "../src/MentionPicker.jsx";
import ReferenceInput from "../src/ReferenceInput.jsx";

const originalLanguage = document.documentElement.dataset.lang;
afterEach(() => {
  vi.unstubAllGlobals();
  if (originalLanguage === undefined) delete document.documentElement.dataset.lang;
  else document.documentElement.dataset.lang = originalLanguage;
});

const unavailable = [
  { type: "sop", id: "sop-my2l4bkv-wct1", name: "同名交付", status: "archived", disabled: false, projectName: "YongAn" },
  { type: "sop", id: "sop-my2l54be-p84e", name: "旧交付", status: "archived", disabled: false, projectName: "YongAn" },
  { type: "sop", id: "generic-frontend-delivery", name: "前端交付", generic: true, disabled: true },
  { type: "sop", id: "issue-fix-production", name: "缺陷修复", generic: true, disabled: true },
  ...["full", "product", "cases", "architecture", "development", "testing", "delivery"].map(stage => ({
    type: "sop", id: `generic-dualrepo-${stage}`, name: `双仓${stage}`, generic: true, disabled: true,
  })),
];
const available = [
  { type: "sop", id: "project-active", name: "同名交付", projectId: "yongan", projectName: "YongAn", status: "draft" },
  { type: "sop", id: "generic-backend-delivery", name: "后端交付", generic: true, status: "published" },
  { type: "sop", id: "generic-product-design", name: "产品设计", generic: true, status: "published" },
  { type: "sop", id: "real-shared", name: "真正共享", shared: true, projectName: "来源项目", status: "published" },
];

function mockList(items) {
  const fetch = vi.fn(async () => ({ ok: true, status: 200, json: async () => ({ items, nextOffset: 0 }) }));
  vi.stubGlobal("fetch", fetch);
  return fetch;
}
function picker(props = {}) {
  return <MentionPicker projectId="yongan" trigger={{ query: "", start: 0, end: 1 }}
    editor={{ current: document.createElement("textarea") }} onSelect={vi.fn()} onClose={vi.fn()} {...props} />;
}

test("LOOP list filters archived and disabled before pointer or keyboard selection and labels origins", async () => {
  mockList([...unavailable, ...available]);
  const ref = createRef(), selected = vi.fn();
  render(picker({ ref, onSelect: selected }));
  fireEvent.click(screen.getByRole("option", { name: /LOOP/ }));
  await screen.findByText("同名交付");
  const options = screen.getAllByRole("option");
  expect(options).toHaveLength(1);
  expect(options.map(row => row.textContent)).toEqual([
    "同名交付LOOP · YongAn · project-active",
  ]);
  options.forEach(row => { row.scrollIntoView = vi.fn(); });
  for (let i = 0; i < 1; i++) {
    act(() => ref.current.keyDown({ key: "Enter", target: { tagName: "INPUT" }, preventDefault() {} }));
    act(() => ref.current.keyDown({ key: "ArrowDown", preventDefault() {} }));
  }
  expect(selected.mock.calls.map(([row]) => row.id)).toEqual([available[0].id]);
});

test("name and exact ID searches cannot resurrect unavailable LOOPs, including after reopening", async () => {
  const fetch = mockList([...unavailable, ...available]);
  const view = render(picker());
  fireEvent.click(screen.getByRole("option", { name: /LOOP/ }));
  await screen.findByText("同名交付");
  const search = screen.getByRole("textbox", { name: "搜索引用对象" });
  for (const query of ["同名交付", "sop-my2l4bkv-wct1", "sop-my2l54be-p84e", "issue-fix-production"]) {
    fetch.mockImplementationOnce(async () => ({ ok: true, json: async () => unavailable.filter(row => row.name === query || row.id === query) }));
    fireEvent.change(search, { target: { value: query } });
    await waitFor(() => expect(new URL(fetch.mock.lastCall[0], "http://localhost").searchParams.get("q")).toBe(query));
    await screen.findByText("没有匹配的对象");
    expect(screen.queryAllByRole("option")).toHaveLength(0);
  }
  view.unmount();
  fetch.mockImplementation(async () => ({ ok: true, json: async () => [...unavailable, { ...available[0], disabled: true }, available[1]] }));
  render(picker());
  fireEvent.click(screen.getByRole("option", { name: /LOOP/ }));
  await screen.findByText("没有匹配的对象");
  expect(screen.queryAllByRole("option")).toHaveLength(0);
});

test("English mode preserves real project names and excludes originals", async () => {
  document.documentElement.dataset.lang = "en";
  mockList(available);
  render(picker({ trigger: { query: "LOOP", start: 0, end: 5 } }));
  await screen.findByText("同名交付");
  expect(screen.queryByRole("option", { name: /generic-backend-delivery/ })).not.toBeInTheDocument();
  expect(screen.queryByRole("option", { name: /real-shared/ })).not.toBeInTheDocument();
  expect(screen.getByText("YongAn")).toHaveAttribute("data-i18n-skip");
});

test("a stored archived reference remains displayed without reselecting or requesting it", () => {
  const fetch = mockList([]);
  render(<ReferenceInput projectId="yongan" text="讨论 @同名交付 " references={[unavailable[0]]}
    mention={null} onMentionChange={vi.fn()} onChange={vi.fn()} editorRef={{ current: null }} />);
  expect(screen.getByRole("button", { name: "移除引用 同名交付" })).toBeInTheDocument();
  expect(fetch).not.toHaveBeenCalled();
});
