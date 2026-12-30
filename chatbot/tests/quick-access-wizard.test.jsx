import React from "react";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { readFileSync } from "node:fs";
import path from "node:path";
import { describe, expect, test, vi } from "vitest";

const { project, user, apiMock, writeMock, mockState } = vi.hoisted(() => {
  const project = {
    id: "p1", key: "P1", name: "项目一", ownerId: 1, members: [1],
    workflowId: "generic-backend-delivery",
  };
  const user = {
    id: 1, loginName: "tester", chineseName: "测试",
    gitHubCredentialConfigured: true, codeBuddyApiKeyConfigured: true,
  };
  const apiMock = vi.fn(async (path) => {
  if (path === "/api/users")
    return [mockState.unconfigured ? {
      id: 1, loginName: "tester", chineseName: "测试",
      gitHubCredentialConfigured: false, codeBuddyApiKeyConfigured: false,
      ...mockState.savedCredentials,
    } : { ...user, ...mockState.actor, gitHttpCredentialsConfigured: Boolean(mockState.httpCredentials.length) }];
  if (path === "/api/projects") return mockState.projects || [project];
  if (path === "/api/repositories") return [];
  if (path === "/api/users/1/git-http-credentials") return mockState.httpCredentials;
  if (path === "/api/git-http-hosts") return mockState.httpAuthorizations;
  if (path === "/api/workflows" && mockState.catalog) return mockState.catalog;
  if (path === "/api/workflows/" + project.workflowId && mockState.retired) return mockState.retired;
  if (path === "/api/workflows" && !mockState.emptyCatalog)
    return [
      {
        id: "generic-backend-delivery",
        name: "通用后端交付 LOOP",
        generic: true,
        nodes: [{ id: "build", name: "实现", type: "agent" }],
      },
    ];
  if (path === "/api/agents") return [];
  if (path.includes("/agents")) return [];
  return [];
  });
  const mockState = { failClone: false, unconfigured: false, httpCredentials: [], httpAuthorizations: [], savedCredentials: {}, emptyCatalog: false };
  const writeMock = vi.fn(async (path, body) => {
    if (path === "/api/projects") return mockState.projectResponse || { ...project, ...body };
    if (path.includes("/clone")) {
      if (mockState.failClone) throw new Error("clone unavailable");
      return { id: "generic-backend-delivery-p1", name: "后端交付 LOOP" };
    }
    if (path.includes("/publish") && !mockState.emptyCatalog)
      return { id: "generic-backend-delivery-p1", name: "后端交付 LOOP", status: "published" };
    if (path.includes("/publish")) {
      const id = path.split("/").at(-2);
      return { ...writeMock.mock.calls.find(([url, row]) => url === "/api/workflows" && row.id === id)?.[1], status: "published" };
    }
    return { id: body?.id || "saved", ...body };
  });
  return { project, user, apiMock, writeMock, mockState };
});

vi.mock("../src/api.js", async (original) => ({
  ...(await original()),
  api: apiMock,
  write: writeMock,
}));

import QuickAccessWizard, {
  HarnessSelect,
  HarnessSwitch,
  parseGongfengRepo,
  sharedModelNames,
} from "../src/QuickAccessWizard.jsx";

describe("QuickAccessWizard", () => {
  test("names the shared models an administrator allowed", () => {
    expect(sharedModelNames(["glm-5.1", "deepseek-v4.1-flash"])).toBe("glm-5.1、Deepseek-V4.1-Flash");
    expect(sharedModelNames([], "deepseek-v4.1-flash")).toBe("Deepseek-V4.1-Flash");
    expect(sharedModelNames(undefined)).toBe("");
  });

  test("preserves the official Git provider parsers without granting access", () => {
    expect(parseGongfengRepo("git@gitlab.com:g/r.git")).toMatchObject({provider:"ssh",host:"gitlab.com:22"});
    expect(parseGongfengRepo("ssh://git@gitlab.com:2222/g/r.git")).toMatchObject({provider:"ssh",host:"gitlab.com:2222"});
    expect(parseGongfengRepo("github:acme/app")).toMatchObject({provider:"github",cloneUrl:"https://github.com/acme/app.git"});
    expect(parseGongfengRepo("git clone http://10.0.0.1:8080/g/sub/app.git"))
      .toMatchObject({provider:"http",host:"http://10.0.0.1:8080",name:"app"});
    expect(parseGongfengRepo("https://git.company.test:8443/g/r.git"))
      .toMatchObject({provider:"https",host:"git.company.test:8443"});
    for(const value of ["invalid", "ssh://git:secret@gitlab.com/g/r", "https://user:secret@host.test/g/r", "https://host.test/g/r?token=x"])
      expect(parseGongfengRepo(value)).toBeNull();
  });

  test("select and switch controls respond to keyboard and pointer input", async () => {
    const userAction = userEvent.setup();
    const changed = vi.fn();
    render(
      <>
        <HarnessSelect
          value=""
          options={[{ value: "one", label: "选项一" }, { value: "two", label: "选项二" }]}
          onChange={changed}
          ariaLabel="测试选择"
          searchable
          allowCustom
        />
        <HarnessSwitch checked={false} onChange={changed} label="测试开关" />
      </>,
    );
    await userAction.click(screen.getByLabelText("测试选择"));
    await userAction.click(screen.getByText("选项二"));
    await userAction.click(screen.getByRole("switch"));
    expect(changed).toHaveBeenCalled();
  });

  test("walks through existing-project setup to success", async () => {
    const userAction = userEvent.setup();
    const completed = vi.fn();
    render(
      <QuickAccessWizard
        open
        user={user}
        projects={[project]}
        projectId="p1"
        sponsoredModel="m1"
        onClose={vi.fn()}
        onCompleted={completed}
        onOpenView={vi.fn()}
      />,
    );
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    await waitFor(() => expect(apiMock).toHaveBeenCalledWith("/api/projects"));

    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("项目与仓库", { selector: "h3" });
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("默认角色与 LOOP", { selector: "h3" });
    await userAction.click(screen.getByRole("button", { name: "完成接入" }));

    expect(await screen.findByText("快速接入已完成")).toBeInTheDocument();
    const roles = screen.getByText("默认角色与流程").closest("section");
    expect(within(roles).queryAllByText("默认角色")).toHaveLength(0);
    expect(within(roles).getByText("通用后端交付 LOOP")).toBeInTheDocument();
    expect(completed).toHaveBeenCalledWith("p1");
  });

  test.each(["retained", "manual", "new", "stage", "clear"])("uses private defaults and respects %s bindings", async (mode) => {
    const action = userEvent.setup();
    const full = { id: "private-full", projectId: "p1", name: "本项目完整交付", status: "published",
      nodes: [{ id: "one", name: "本项目阶段", type: "sop" }] };
    const testing = { ...full, id: "private-testing", name: "本项目测试", nodes: [{id: "test", type: "agent", name: "仅测试"}] };
    mockState.catalog = [
      testing, full,
      { ...full, id: "builtin", generic: true, name: "内置原件" },
      { ...full, id: "shared", shared: true, name: "共享原件" },
      { ...full, id: "foreign", projectId: "p2", name: "外项目私有" },
      { ...full, id: "inactive", name: "已停用", disabled: true },
      { ...full, id: "draft", name: "未发布草稿", status: "draft" },
      { ...full, id: "archive", name: "已归档", status: "archived" },
    ];
    mockState.retired = { id: project.workflowId, generic: true, disabled: true, status: "archived", name: "原项目绑定" };
    writeMock.mockClear();
    try {
      render(<QuickAccessWizard open user={user} projects={[project]} projectId="p1" />);
      await screen.findByRole("dialog");
      await action.click(screen.getByRole("button", { name: "下一步" }));
      if (mode === "new") {
        await action.click(screen.getByRole("tab", { name: /新建项目/ }));
        await action.type(screen.getByPlaceholderText("例如：智能网关"), "demo");
      }
      await action.click(screen.getByRole("button", { name: "下一步" }));
      const select = await screen.findByRole("combobox", { name: "默认交付 LOOP" });
      await waitFor(() => expect(select).toHaveTextContent(mode === "new" ? "暂不绑定" : "原项目绑定"));
      await action.click(select);
      const list = within(screen.getByRole("listbox"));
      expect(list.getByText("内置原件")).toBeVisible();
      expect(list.getByText("共享原件")).toBeVisible();
      expect(list.queryByText(/外项目私有|未发布草稿|已停用|已归档/)).toBeNull();
      if (mode === "new") {
        expect(list.queryByText(full.name)).toBeNull();
        await action.keyboard("{Escape}");
      } else if (mode === "stage") await action.click(list.getByText(testing.name));
      else if (mode === "manual") await action.click(list.getByText(full.name));
      else if (mode === "clear") await action.click(list.getByText("暂不绑定"));
      else await action.keyboard("{Escape}");
      await action.click(screen.getByRole("button", { name: "完成接入" }));
      expect(await screen.findByText("快速接入已完成")).toBeVisible();
      if (mode !== "new" && mode !== "clear") {
        expect(screen.getByText(/当前流程「/)).toBeVisible();
        const summary = screen.getByText("默认角色与流程").closest("section");
        expect(within(summary).getByText("默认流程")).toBeVisible();
        expect(within(summary).queryByText("原配置")).not.toBeInTheDocument();
      }
      if (mode === "retained") expect(writeMock).not.toHaveBeenCalled();
      else {
        const id = mode === "stage" ? testing.id : mode === "manual" ? full.id : "";
        expect(writeMock.mock.calls.map(([path, body]) => [path, body.workflowId])).toEqual([["/api/projects", id]]);
      }
      expect(writeMock.mock.calls.some(([path]) => /clone|publish|agents|sandboxes|workflows/.test(path))).toBe(false);
    } finally {
      delete mockState.catalog;
      delete mockState.retired;
      writeMock.mockClear();
    }
  });

  test.each(["shared", "generic", "copy-failure"])("explicitly copies a selected %s definition through the normal API", async mode => {
    const action=userEvent.setup();
    mockState.catalog=[{id:"visible-source",name:"公开选择",status:"published",[mode==="generic"?"generic":"shared"]:true,projectId:"another"}];
    mockState.failClone=mode==="copy-failure";
    writeMock.mockClear();
    try {
      render(<QuickAccessWizard open user={user} projects={[project]} projectId="p1"/>);
      await action.click(await screen.findByRole("button",{name:"下一步"}));
      await action.click(screen.getByRole("button",{name:"下一步"}));
      await action.click(screen.getByRole("combobox",{name:"默认交付 LOOP"}));
      await action.click(within(screen.getByRole("listbox")).getByText("公开选择"));
      await action.click(screen.getByRole("button",{name:"完成接入"}));
      expect(writeMock).toHaveBeenCalledWith("/api/workflows/visible-source/clone",expect.objectContaining({projectId:"p1",name:"公开选择"}));
      if(mode==="copy-failure"){
        expect(await screen.findByRole("alert")).toHaveTextContent("clone unavailable");
        expect(writeMock.mock.calls.some(([url])=>url==="/api/projects")).toBe(false);
        expect(writeMock.mock.calls.some(([url])=>url==="/api/workflows"||url==="/api/agents")).toBe(false);
      }else{
        expect(await screen.findByText("快速接入已完成")).toBeVisible();
        expect(writeMock).toHaveBeenCalledWith("/api/workflows/generic-backend-delivery-p1/publish",{});
        expect(writeMock).toHaveBeenCalledWith("/api/projects",expect.objectContaining({workflowId:"generic-backend-delivery-p1"}),"PUT");
      }
    } finally { delete mockState.catalog;mockState.failClone=false;writeMock.mockClear(); }
  });

  test.each(["member", "complex"])("keeps %s defaults read-only before a write", async (mode) => {
    const action = userEvent.setup();
    const selected = { id: "private-live", projectId: "p1", name: "私有流程", status: "published" };
    mockState.catalog = [selected];
    mockState.projects = [{ ...project, workflowId: selected.id,
      ...(mode === "member" ? { ownerId: 2, members: [{ userId: 1 }] } : {
        sopBindings: [{ workflowId: selected.id, order: 1 }, { workflowId: "other", order: 2 }],
      }),
    }];
    const openView = vi.fn();
    writeMock.mockClear();
    try {
      render(<QuickAccessWizard open user={user} projects={mockState.projects} projectId="p1" onOpenView={openView} />);
      await screen.findByRole("dialog");
      await action.click(screen.getByRole("button", { name: "下一步" }));
      await action.click(screen.getByRole("button", { name: "下一步" }));
      expect(await screen.findByRole("combobox", { name: "默认交付 LOOP" })).toBeDisabled();
      if (mode === "complex") {
        await action.click(screen.getByRole("button", { name: "在项目配置中调整" }));
        expect(openView).toHaveBeenCalledWith("projects");
      } else {
        await action.click(screen.getByRole("button", { name: "完成接入" }));
        expect(await screen.findByText(/当前流程「/)).toBeVisible();
        expect(screen.queryByText(/已保存流程/)).not.toBeInTheDocument();
      }
      expect(writeMock).not.toHaveBeenCalled();
    } finally {
      delete mockState.projects; delete mockState.catalog;
    }
  });

  test.each(["legacy-clear", "book-clear", "book-change", "admin-change"])("saves the authoritative default and preserves other chains: %s", async (mode) => {
    const action = userEvent.setup();
    const old = { workflowId: project.workflowId, id: "old", order: 1, assigneeUserId: 1 };
    const other = { id: "other-book", name: "其他链", bindings: [{ workflowId: "other", order: 1 }] };
    mockState.projects = [{ ...project,
      ...(mode.startsWith("legacy") ? { sopBindings: [old] } : { sopPlaybooks: [{ id: "default", default: true, bindings: [old] }, other] }),
      ...(mode === "admin-change" ? { ownerId: 2, members: [{ userId: 1 }] } : {}),
    }];
    mockState.catalog = [{ id: "private-live", projectId: "p1", name: "私有流程", status: "published" }];
    const before = JSON.stringify(mockState.projects);
    if (mode === "admin-change") mockState.actor = { isPlatformAdmin: true };
    writeMock.mockClear();
    try {
      render(<QuickAccessWizard open user={mode === "admin-change" ? { ...user, isPlatformAdmin: true } : user} projects={mockState.projects} projectId="p1" />);
      await screen.findByRole("dialog");
      await action.click(screen.getByRole("button", { name: "下一步" }));
      await action.click(screen.getByRole("button", { name: "下一步" }));
      await action.click(await screen.findByRole("combobox", { name: "默认交付 LOOP" }));
      const id = mode.endsWith("clear") ? "" : "private-live";
      await action.click(within(screen.getByRole("listbox")).getByText(id ? "私有流程" : "暂不绑定"));
      await action.click(screen.getByRole("button", { name: "完成接入" }));
      expect(await screen.findByText("快速接入已完成")).toBeVisible();
      const body = writeMock.mock.calls.find(([url]) => url === "/api/projects")[1];
      expect(body.workflowId).toBe(id);
      expect(mode.startsWith("legacy") ? body.sopBindings[0].workflowId : body.sopPlaybooks[0].bindings[0].workflowId).toBe(id);
      if (!mode.startsWith("legacy")) expect(body.sopPlaybooks[1]).toEqual(other);
      expect(JSON.stringify(mockState.projects)).toBe(before);
    } finally {
      delete mockState.projects; delete mockState.catalog; delete mockState.actor;
    }
  });

  test("does not claim a default was saved when the response keeps another value", async () => {
    const action = userEvent.setup();
    mockState.catalog = [{ id: "private-live", projectId: "p1", name: "私有流程", status: "published" }];
    mockState.projectResponse = project;
    try {
      render(<QuickAccessWizard open user={user} projects={[project]} projectId="p1" />);
      await screen.findByRole("dialog");
      await action.click(screen.getByRole("button", { name: "下一步" }));
      await action.click(screen.getByRole("button", { name: "下一步" }));
      await action.click(await screen.findByRole("combobox", { name: "默认交付 LOOP" }));
      await action.click(within(screen.getByRole("listbox")).getByText("私有流程"));
      await action.click(screen.getByRole("button", { name: "完成接入" }));
      expect(await screen.findByText(/默认流程未更新/)).toBeVisible();
      expect(screen.queryByText("快速接入已完成")).not.toBeInTheDocument();
    } finally { delete mockState.catalog; delete mockState.projectResponse; }
  });

  test("renders English steps without inventing a workflow when the catalog is empty", async () => {
    const lang = document.documentElement.dataset.lang;
    document.documentElement.dataset.lang = "en";
    mockState.emptyCatalog = true;
    writeMock.mockClear();
    try {
      const action = userEvent.setup();
      render(<QuickAccessWizard open user={user} projects={[project]} projectId={project.id} />);
      const dialog = await screen.findByRole("dialog", { name: "Quick setup" });
      const expectEnglishCopy = () => {
        const copy = dialog.cloneNode(true);
        copy.querySelectorAll("[data-i18n-skip]").forEach((el) => el.remove());
        expect(copy.textContent).not.toMatch(/\p{Script=Han}/u);
        for (const el of copy.querySelectorAll("[aria-label], [placeholder]")) {
          expect(el.getAttribute("aria-label") || el.getAttribute("placeholder")).not.toMatch(/\p{Script=Han}/u);
        }
      };

      expect(screen.getByText("Step 1 of 3")).toBeInTheDocument();
      expect(screen.getByText("Git repository access")).toBeVisible();
      expectEnglishCopy();

      await action.click(screen.getByRole("button", { name: "Next" }));
      expect(screen.getByText("Step 2 of 3")).toBeInTheDocument();
      expect(screen.getByText(project.name)).toBeVisible();
      await action.type(screen.getByPlaceholderText("https://gitlab.com/group/repo.git"), "invalid");
      await action.click(screen.getByRole("button", { name: "Next" }));
      expect(screen.getByRole("alert")).toHaveTextContent("Enter a valid Git repository URL.");
      await action.click(screen.getByRole("switch", { name: "Add or link a repository" }));
      expectEnglishCopy();

      await action.click(screen.getByRole("button", { name: "Next" }));
      expect(screen.getByText("Step 3 of 3")).toBeInTheDocument();
      expect(screen.getByRole("combobox", { name: "Default delivery LOOP" })).toHaveTextContent("Existing binding");
      expect(screen.queryByText("Requirements clarification")).toBeNull();
      await action.click(screen.getByRole("button", { name: "Finish setup" }));
      expect(await screen.findByText("Quick setup complete")).toBeVisible();
      expectEnglishCopy();
      expect(writeMock).not.toHaveBeenCalled();
    } finally {
      if (lang) document.documentElement.dataset.lang = lang;
      else delete document.documentElement.dataset.lang;
      mockState.emptyCatalog = false;
      writeMock.mockClear();
    }
  });

  test("binds a GitLab HTTP repository using only an authorized instance", async () => {
    const host = "http://10.0.0.1:8080";
    mockState.httpAuthorizations = [{ host, platform:"other" }];
    const action = userEvent.setup();
    try {
      render(<QuickAccessWizard open user={user} projects={[project]} projectId="p1" />);
      await action.click(screen.getByRole("button", {name:"下一步"}));
      const address = screen.getByPlaceholderText("https://gitlab.com/group/repo.git");
      await action.type(address, "not-a-repository");
      await action.click(screen.getByRole("button", {name:"下一步"}));
      expect(screen.getByRole("alert")).toHaveTextContent("请输入有效的 Git");
      await action.clear(address);
      await action.type(address, host + "/team/repo.git");
      await action.click(screen.getByRole("button", {name:"下一步"}));
      await action.click(screen.getByRole("button", {name:"完成接入"}));
      expect(writeMock).toHaveBeenCalledWith("/api/repositories", expect.objectContaining({provider:"http", cloneUrl:host + "/team/repo.git"}));
    } finally { mockState.httpAuthorizations = []; }
  });

  test("shows the HTTP token as unavailable when the instance authorization is revoked", async () => {
    const host = "http://git.review.test:8080";
    mockState.httpCredentials = [{ id: "token", host, platform:"other" }];
    mockState.httpAuthorizations = [{ host, platform: "other" }];
    const userAction = userEvent.setup();
    try {
      render(<QuickAccessWizard open user={user} projects={[project]} projectId="p1" sponsoredModel="m1" />);
      await waitFor(() => expect(apiMock).toHaveBeenCalledWith("/api/git-http-hosts"));
      await userAction.click(screen.getByRole("button", { name: "下一步" }));
      const address = await screen.findByPlaceholderText("https://gitlab.com/group/repo.git");
      await userAction.type(address, `${host}/team/repo.git`);
      await userAction.click(screen.getByRole("button", { name: "下一步" }));
      expect(await screen.findByText(/Git HTTP 已配置/)).toBeVisible();

      mockState.httpAuthorizations = [];
      await act(async () => {
        window.dispatchEvent(new MessageEvent("message", {
          origin: location.origin,
          source: window.parent,
          data: { type: "agentflow-credentials-changed" },
        }));
      });
      expect(await screen.findByText(/Git HTTP 未配置/)).toBeVisible();
    } finally {
      mockState.httpCredentials = [];
      mockState.httpAuthorizations = [];
    }
  });

  test("keeps the wizard open when configuring an executor and refreshes it on return", async () => {
    mockState.unconfigured = true;
    const userAction = userEvent.setup();
    const onClose = vi.fn();
    const parentFrame = document.createElement("iframe");
    document.body.append(parentFrame);
    const parent = parentFrame.contentWindow;
    const post = vi.spyOn(parent, "postMessage").mockImplementation(() => {});
    const parentWindow = vi.spyOn(window, "parent", "get").mockReturnValue(parent);
    try {
      render(
        <QuickAccessWizard
          open
          user={{ id: 1, loginName: "tester" }}
          projects={[project]}
          projectId="p1"
          onClose={onClose}
        />,
      );
      expect(screen.getByRole("heading", { name: "凭据与授权", level: 3 })).toBeVisible();
      expect(screen.getByText("第 1 步，共 3 步")).toBeVisible();
      expect(screen.getByText("配置任意一项即可继续。下一步选择项目和仓库。")).toBeVisible();
      const next = screen.getByRole("button", { name: "下一步" });
      await waitFor(() => expect(next).toBeEnabled());
      await userAction.click(next);
      expect(screen.getByRole("alert")).toHaveTextContent("请先添加一个 Git 凭据或执行器。");

      await userAction.click(screen.getByRole("button", { name: "执行器配置", exact: true }));
      expect(post).toHaveBeenCalledWith(
        { type: "agentflow-chat-open-view", view: "settings", credential: "executors", returnToQuickAccess: true },
        location.origin,
      );
      expect(onClose).not.toHaveBeenCalled();
      mockState.savedCredentials = { codeBuddyApiKeyConfigured: true };
      const data = { type: "agentflow-credentials-changed" };
      await act(async () => {
        window.dispatchEvent(new MessageEvent("message", { data, origin: location.origin, source: window }));
        window.dispatchEvent(new MessageEvent("message", { data, origin: "https://other.example.org", source: parent }));
      });
      expect(screen.getByText("尚未配置执行器")).toBeVisible();

      await act(async () => {
        window.dispatchEvent(new MessageEvent("message", { data, origin: location.origin, source: parent }));
        window.dispatchEvent(new MessageEvent("message", { data: { type: "agentflow-chat-resume-quick-access" }, origin: location.origin, source: parent }));
      });
      expect(screen.getByRole("heading", { name: "凭据与授权", level: 3 })).toHaveFocus();
      expect(screen.getByText(/可以继续选择项目和仓库/)).toBeVisible();
      await userAction.click(next);
      expect(await screen.findByRole("heading", { name: "项目与仓库", level: 3 })).toBeInTheDocument();
      expect(onClose).not.toHaveBeenCalled();
    } finally {
      parentWindow.mockRestore();
      post.mockRestore();
      parentFrame.remove();
      mockState.unconfigured = false;
      mockState.savedCredentials = {};
    }
  });

  test("refreshes the official credential providers when returning to quick setup", async () => {
    mockState.unconfigured = true;
    mockState.savedCredentials = {gitHubCredentialConfigured:true, gitSshKeyConfigured:true, gitTokenOAuth:true};
    mockState.httpCredentials = [{host:"github.com",platform:"github"}, {host:"git.test",platform:"other"},
      {host:"internal.test",platform:"gitlab",managed:true}, {host:"http://git.test",platform:"other"}];
    const action = userEvent.setup();
    const frame = document.createElement("iframe");
    document.body.append(frame);
    const parent = frame.contentWindow;
    const post = vi.spyOn(parent,"postMessage").mockImplementation(() => {});
    const parentWindow = vi.spyOn(window,"parent","get").mockReturnValue(parent);
    apiMock.mockClear();
    try {
      render(<QuickAccessWizard open user={{id:1}} projects={[project]} projectId="p1" />);
      expect(document.querySelector(".qa-body")).toHaveTextContent(/GitHub/);
      await action.click(await screen.findByText("管理 Git 访问凭据"));
      expect(post).toHaveBeenCalledWith({type:"agentflow-chat-open-view",view:"settings",credential:"gitHttpCredentials",returnToQuickAccess:true},location.origin);
      mockState.httpCredentials = [{host:"git.corp.test:8443",platform:"gitlab"}];
      await act(async () => window.dispatchEvent(new MessageEvent("message",{origin:location.origin,source:parent,data:{type:"agentflow-chat-resume-quick-access"}})));
      expect(await screen.findByText("管理 Git 访问凭据")).toBeVisible();
      expect(apiMock.mock.calls.some(([url])=>url==="/api/auth/gongfeng")).toBe(true);
      expect(apiMock.mock.calls.some(([url])=>url==="/api/users/1/git-ssh-keys")).toBe(true);
    } finally {
      parentWindow.mockRestore();post.mockRestore();frame.remove();
      mockState.unconfigured=false;mockState.savedCredentials={};mockState.httpCredentials=[];
    }
  });

  test("a sponsored model lets new users skip credentials", async () => {
    mockState.unconfigured = true;
    const userAction = userEvent.setup();
    render(
      <QuickAccessWizard
        open
        user={{ id: 1, loginName: "tester", chineseName: "测试" }}
        projects={[project]}
        projectId="p1"
        sponsoredModel="m1"
        onClose={vi.fn()}
        onCompleted={vi.fn()}
        onOpenView={vi.fn()}
      />,
    );
    await screen.findByRole("dialog");
    expect(screen.getByText(/平台共享模型可用，可直接继续/)).toBeVisible();
    expect(screen.getByText("可使用平台共享模型")).toBeVisible();
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    expect(await screen.findByText("项目与仓库", { selector: "h3" })).toBeInTheDocument();
    mockState.unconfigured = false;
  });

  test("creates an unbound project and binds only the requested repository", async () => {
    mockState.failClone = true;
    const userAction = userEvent.setup();
    render(
      <QuickAccessWizard
        open
        user={user}
        projects={[project]}
        projectId="p1"
        onClose={vi.fn()}
        onCompleted={vi.fn()}
        onOpenView={vi.fn()}
      />,
    );
    await screen.findByRole("dialog");
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("项目与仓库", { selector: "h3" });
    await userAction.click(screen.getByRole("tab", { name: /新建项目/ }));
    const name = screen.getByPlaceholderText("例如：智能网关");
    await userAction.clear(name);
    await userAction.type(name, "新项目");
    await userAction.type(
      screen.getByPlaceholderText("https://gitlab.com/group/repo.git"),
      "https://gitlab.com/team/repo",
    );
    expect(screen.getByText(/已识别仓库/)).toBeInTheDocument();
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("默认角色与 LOOP", { selector: "h3" });
    await userAction.click(screen.getByRole("tab", { name: /默认角色/ }));
    expect(screen.queryByText("需求定型")).toBeNull();
    await userAction.click(screen.getByRole("button", { name: "完成接入" }));
    expect(await screen.findByText("快速接入已完成")).toBeInTheDocument();
    expect(writeMock.mock.calls.some(([url]) => /sandboxes|agents|workflows|clone|publish/.test(url))).toBe(false);
    expect(writeMock).toHaveBeenCalledWith(
      "/api/repositories",
      expect.objectContaining({
        provider: "https",
        cloneUrl: "https://gitlab.com/team/repo",
        defaultBranch: "main",
      }),
    );
    const roleWrites = writeMock.mock.calls.filter(([path]) => path === "/api/agents");
    expect(roleWrites).toHaveLength(0);
    mockState.failClone = false;
  });
});

describe("QuickAccessWizard repository permission (#122)", () => {
  const welcome = {
    id: "welcome", key: "WELCOME", name: "LoopForge 体验项目", ownerId: 99,
    members: [{ userId: 1, role: "member" }], workflowId: "generic-backend-delivery",
  };
  const member = { ...user, isPlatformAdmin: false };
  const renderWizard = () =>
    render(
      <QuickAccessWizard
        open
        user={member}
        projects={[welcome]}
        projectId="welcome"
        sponsoredModel="m1"
        onClose={vi.fn()}
        onCompleted={vi.fn()}
        onOpenView={vi.fn()}
      />,
    );
  const openProjectStep = async (userAction) => {
    await screen.findByRole("dialog");
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("项目与仓库", { selector: "h3" });
  };

  test("explains on the project step that a member cannot bind the shared project", async () => {
    apiMock.mockImplementation(async (path) => {
      if (path === "/api/projects") return [welcome];
      if (path === "/api/users") return [member];
      if (path === "/api/workflows") return [{ id: "generic-backend-delivery", name: "通用后端交付 LOOP", generic: true, nodes: [] }];
      return [];
    });
    writeMock.mockClear();
    const userAction = userEvent.setup();
    renderWizard();
    await openProjectStep(userAction);
    expect(screen.getByRole("note")).toHaveTextContent("只有它的 Owner 或平台管理员可以绑定仓库");
    const input = screen.getByPlaceholderText("https://gitlab.com/group/repo.git");
    await userAction.type(input, "https://gitlab.com/team/repo");
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    // Blocked here, not on the last step, and nothing was written.
    expect(await screen.findByText(/不能为它绑定仓库/)).toBeInTheDocument();
    expect(screen.queryByText("默认角色与 LOOP", { selector: "h3" })).toBeNull();
    expect(writeMock).not.toHaveBeenCalledWith("/api/repositories", expect.anything());
    expect(writeMock).not.toHaveBeenCalledWith("/api/repositories", expect.anything(), expect.anything());

    // "Create my own project" keeps the typed repository.
    await userAction.click(screen.getByRole("button", { name: "新建自己的项目并绑定" }));
    expect(screen.getByRole("tab", { name: /新建项目/ })).toHaveAttribute("aria-selected", "true");
    expect(screen.getByPlaceholderText("https://gitlab.com/group/repo.git")).toHaveValue("https://gitlab.com/team/repo");
    expect(screen.queryByRole("note")).toBeNull();
    apiMock.mockReset();
  });

  test("creating a project without binding a repository leaves the previous project's default behind", async () => {
    apiMock.mockImplementation(async (path) => {
      if (path === "/api/projects") return [welcome];
      if (path === "/api/users") return [member];
      if (path === "/api/repositories") return [{id: "previous-repo", projectId: welcome.id, name: "previous"}];
      if (path === "/api/workflows") return [{id:"generic-backend-delivery", name:"通用后端交付 LOOP", generic:true, nodes:[]}];
      return [];
    });
    writeMock.mockClear();
    const action = userEvent.setup();
    renderWizard();
    await openProjectStep(action);
    await action.click(screen.getByRole("tab", {name:/新建项目/}));
    await action.type(screen.getByPlaceholderText("例如：智能网关"), "new-workspace");
    await action.click(screen.getByRole("switch", {name:"添加或绑定代码仓库"}));
    await action.click(screen.getByRole("button", {name:"下一步"}));
    await action.click(screen.getByRole("button", {name:"完成接入"}));
    expect(await screen.findByText("快速接入已完成")).toBeInTheDocument();
    expect(writeMock).toHaveBeenCalledWith("/api/projects", expect.objectContaining({id:"new-workspace", workflowId:"", defaultRepositoryId:""}), "POST");
    apiMock.mockReset();
  });

  test("skipping the binding continues with the shared project and writes no repository", async () => {
    apiMock.mockImplementation(async (path) => {
      if (path === "/api/projects") return [welcome];
      if (path === "/api/users") return [member];
      if (path === "/api/workflows") return [{ id: "generic-backend-delivery", name: "通用后端交付 LOOP", generic: true, nodes: [] }];
      return [];
    });
    writeMock.mockClear();
    const userAction = userEvent.setup();
    renderWizard();
    await openProjectStep(userAction);
    await userAction.type(screen.getByPlaceholderText("https://gitlab.com/group/repo.git"), "https://gitlab.com/team/repo");
    await userAction.click(screen.getByRole("button", { name: "跳过绑定，继续体验" }));
    await userAction.click(screen.getByRole("button", { name: "下一步" }));
    await screen.findByText("默认角色与 LOOP", { selector: "h3" });
    expect(screen.getByText("项目与仓库", { selector: "dt" }).parentElement)
      .toHaveTextContent("使用已有项目「数字员工体验项目」");
    expect(screen.queryByText(/绑定 repo/)).toBeNull();
    await userAction.click(screen.getByRole("button", { name: "完成接入" }));
    expect(await screen.findByText("快速接入已完成")).toBeInTheDocument();
    expect(writeMock.mock.calls.some(([path]) => path === "/api/repositories")).toBe(false);
    apiMock.mockReset();
  });
});

describe("QuickAccessWizard demo project name in English (#1851)", () => {
  test("the built-in demo project shows its English display name", async () => {
    const previousLang = document.documentElement.dataset.lang;
    document.documentElement.dataset.lang = "en";
    window.eval(readFileSync(path.resolve(process.cwd(), "../web/i18n-en.js"), "utf8"));
    window.eval(readFileSync(path.resolve(process.cwd(), "../web/i18n.js"), "utf8"));
    const welcome = {
      id: "welcome", key: "WELCOME", name: "LoopForge 体验项目", ownerId: 99,
      members: [{ userId: 1, role: "member" }], workflowId: "generic-backend-delivery",
    };
    const member = { ...user, isPlatformAdmin: false };
    const userAction = userEvent.setup();
    let view;
    try {
      apiMock.mockImplementation(async (path) => {
        if (path === "/api/projects") return [welcome];
        if (path === "/api/users") return [member];
        return [];
      });
      view = render(
        <QuickAccessWizard
          open
          user={member}
          projects={[welcome]}
          projectId="welcome"
          sponsoredModel="m1"
          onClose={vi.fn()}
          onCompleted={vi.fn()}
          onOpenView={vi.fn()}
        />,
      );
      await screen.findByRole("dialog");
      await userAction.click(screen.getByRole("button", { name: /下一步|Next/ }));
      await screen.findByText(/项目与仓库|Projects & repositories/, { selector: "h3" });
      // The preselected welcome project shows its English display name.
      expect(await screen.findAllByText("数字员工 demo project")).toHaveLength(2);
      expect(screen.queryByText("LoopForge 体验项目")).not.toBeInTheDocument();
    } finally {
      view?.unmount();
      document.documentElement.dataset.lang = previousLang || "";
      apiMock.mockReset();
    }
  });
});
