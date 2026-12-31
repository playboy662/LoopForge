import React from "react";
import {
  act,
  render,
  renderHook,
  screen,
  waitFor,
} from "@testing-library/react";
import { afterEach, expect, test, vi } from "vitest";
import ConversationResults, {
  conversationResultCards,
} from "../src/ConversationResults.jsx";
import { ArtifactPreview } from "../src/RichContent.jsx";
import {
  artifactBrowserURL,
  artifactSourceURL,
  blankBrowserPage,
  verifyArchiveDigest,
} from "../src/artifact-browser.js";
import { mountArtifactViewer } from "../src/artifact-viewer.js";
import { api } from "../src/api.js";
import { useConversationRuns } from "../src/runs.js";
import RunAlerts from "../src/RunAlerts.jsx";

vi.mock("../src/api.js", async (original) => ({
  ...(await original()),
  api: vi.fn(),
}));
afterEach(() => {
  vi.unstubAllGlobals();
  vi.useRealTimers();
  vi.clearAllMocks();
});
const session = {
  id: "original-chat",
  projectId: "project",
  messages: [{ runIds: ["run-one"] }],
};
function run(id = "run-one") {
  return {
    id,
    input: "为门店创建可交互的排班页面",
    status: "running",
    sourceTarget: {
      status: "available",
      kind: "conversation",
      id: session.id,
      projectId: session.projectId,
    },
    executionContext: { projectId: session.projectId },
    workflowSnapshot: {
      name: "自定义四步骤",
      nodes: [{ id: "confirm-layout", name: "确认排班" }],
    },
    nodes: {},
    conversationResults: [
      {
        nodeId: "confirm-layout",
        when: "approved",
        artifacts: [
          {
            id: "file-one",
            runId: id,
            name: "排班说明",
            path: "team/view.html",
            mediaType: "text/html",
            attempt: 1,
          },
        ],
      },
    ],
  };
}

test.each([
  ["approved", "running", "本阶段已批准", "运行中"],
  ["succeeded", "failed", "本阶段已完成", "失败"],
  ["run_succeeded", "succeeded", "整轮已完成", "已完成"],
])(
  "successful result %s keeps its label and whole-run status",
  (when, status, label, wholeRun) => {
    const fixture = run();
    fixture.status = status;
    fixture.conversationResults[0].when = when;
    render(
      <ConversationResults
        session={session}
        runs={[fixture]}
        onPreview={vi.fn()}
      />,
    );
    expect(
      screen.getByText(label).classList.contains("run-alert-tag-success"),
    ).toBe(true);
    expect(screen.getByText(new RegExp(`整轮状态：${wholeRun}`))).toBeTruthy();
    expect(!!screen.queryByText(/本阶段结果不代表整轮成功/)).toBe(
      status !== "succeeded",
    );
    expect(api).not.toHaveBeenCalled();
  },
);

test("failed, formal approval and temporary confirmation keep their own alert tone", () => {
  const alerts = ["failed", "approval", "agent"].map((kind) => {
    const fixture = run(`alert-${kind}`);
    fixture.status = kind === "failed" ? "failed" : "waiting";
    fixture.workflowSnapshot.nodes[0].type =
      kind === "approval" ? "approval" : "agent";
    fixture.nodes = {
      "confirm-layout": {
        status: kind === "failed" ? "failed" : "waiting_approval",
        attempt: 1,
      },
    };
    return fixture;
  });
  render(<RunAlerts runs={alerts} readOnly />);
  for (const label of ["执行失败", "人工门禁", "待确认"]) {
    expect(
      screen.getByText(label).classList.contains("run-alert-tag-success"),
    ).toBe(false);
  }
  expect(api).not.toHaveBeenCalled();
});

test("results only appear in their true source, preserve IDs and update without duplicate messages", () => {
  const first = run(),
    second = run("run-two");
  const { rerender } = render(
    <ConversationResults
      session={session}
      runs={[first, second, first]}
      onPreview={vi.fn()}
    />,
  );
  expect(screen.getAllByText("本阶段已批准")).toHaveLength(2);
  expect(screen.getAllByText(/本阶段结果不代表整轮成功/)).toHaveLength(2);
  first.status = "failed";
  first.conversationResults[0].artifacts[0].id = "reapproved-file";
  rerender(
    <ConversationResults
      session={session}
      runs={[first]}
      onPreview={vi.fn()}
    />,
  );
  expect(screen.getAllByText("本阶段已批准")).toHaveLength(1);
  expect(screen.getByText(/整轮状态：失败/)).toBeTruthy();
  expect(screen.getByRole("link", { name: "在浏览器中打开" }).href).toContain(
    "reapproved-file",
  );
  rerender(
    <ConversationResults
      session={session}
      runs={[{ ...first, conversationResults: [] }]}
      onPreview={vi.fn()}
    />,
  );
  expect(screen.queryByText("本阶段已批准")).toBeNull();
  for (const target of [
    { ...first.sourceTarget, id: "other-chat" },
    { ...first.sourceTarget, projectId: "other-project" },
    { status: "unavailable" },
    { kind: "issue", status: "available", id: session.id },
  ]) {
    expect(
      conversationResultCards(session, [{ ...first, sourceTarget: target }]),
    ).toEqual([]);
  }
});

test("reconnect follows reciprocal nested runs and removes results on revocation without a conversation GET", async () => {
  const root = run(),
    child = {
      ...run("run-child"),
      executionContext: {
        projectId: "project",
        parentRunId: root.id,
        parentNodeId: "branch",
      },
    };
  root.nodes = { branch: { childRunId: child.id } };
  let revoked = false;
  api.mockImplementation(async (path) => {
    if (revoked) throw Object.assign(new Error("revoked"), { status: 403 });
    return path.endsWith(child.id) ? child : root;
  });
  const { result, unmount } = renderHook(() =>
    useConversationRuns(session, 0, "user-one"),
  );
  await waitFor(() =>
    expect(result.current[0]?.conversationChildren).toHaveLength(1),
  );
  expect(conversationResultCards(session, result.current)).toHaveLength(2);
  expect(api.mock.calls.every(([path]) => path.startsWith("/api/runs/"))).toBe(
    true,
  );
  revoked = true;
  await act(async () => window.dispatchEvent(new Event("focus")));
  await waitFor(() => expect(result.current).toEqual([]));
  unmount();
});

test("HTML attachment and node archive previews offer the same isolated browser entry", async () => {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () =>
        new Response("<!doctype html><button>排班</button>", {
          headers: { "content-type": "text/html" },
        }),
    ),
  );
  for (const url of [
    "/api/assistant/attachments/file123?sessionId=original-chat",
    "/api/runs/run-one/artifacts/file-one",
  ]) {
    const { unmount } = render(
      <ArtifactPreview
        artifact={{
          id: url,
          name: "排班.html",
          kind: "html",
          mimeType: "text/html",
          url,
        }}
      />,
    );
    const link = await screen.findByRole("link", { name: "在浏览器中打开" });
    expect(link.getAttribute("href")).toBe(
      artifactBrowserURL({ name: "排班.html", url }),
    );
    expect(link).toHaveAttribute("rel", "noopener noreferrer");
    unmount();
  }
  for (const url of [
    "https://evil.test/a",
    "//evil.test/a",
    "/api/auth/current",
    "/api/runs/r/artifacts/a?download=1",
    "/api/assistant/sessions/make-shared",
  ])
    expect(artifactSourceURL(url)).toBe("");
  expect(artifactBrowserURL({ kind: "html", content: "<html>" })).toBe("");
  expect(blankBrowserPage({ available: true, url: "about:blank" })).toBe(true);
  expect(
    blankBrowserPage({ available: true, url: "https://existing.test/" }),
  ).toBe(false);
});

test("viewer executes only in an opaque frame and removes loaded bytes after permission loss", async () => {
  const host = document.createElement("main"),
    status = document.createElement("p");
  document.body.append(host, status);
  const request = vi.fn(
    async () =>
      new Response("<button onclick='this.textContent=42'>click</button>"),
  );
  const stop = mountArtifactViewer(
    host,
    status,
    "/api/runs/run-one/artifacts/file-one?current=1",
    request,
  );
  await waitFor(() => expect(host.querySelector("iframe")).toBeTruthy());
  expect(host.querySelector("iframe")).toHaveAttribute(
    "sandbox",
    "allow-scripts allow-forms",
  );
  expect(host.querySelector("iframe")).toHaveAttribute(
    "src",
    "/chatbot/preview.html",
  );
  expect(request.mock.calls[0][1]).toMatchObject({
    credentials: "same-origin",
    cache: "no-store",
    redirect: "error",
  });
  request.mockImplementation(
    async () => new Response("denied", { status: 403 }),
  );
  window.dispatchEvent(new Event("focus"));
  await waitFor(() => expect(host.querySelector("iframe")).toBeNull());
  expect(status.textContent).toContain("访问被撤回");
  stop();
  host.remove();
  status.remove();
});

test("viewer keeps verified bytes until reload and rejects a changed archive", async () => {
  const host = document.createElement("main"),
    status = document.createElement("p");
  document.body.append(host, status);
  const original = "<form><button>local submit</button></form>";
  const request = vi.fn(async () => new Response(original));
  const stop = mountArtifactViewer(
    host,
    status,
    "/api/runs/r/artifacts/a?current=1&resultNode=review",
    request,
  );
  await waitFor(() => expect(host.querySelector("iframe")).toBeTruthy());
  const frame = host.querySelector("iframe");
  const send = vi.spyOn(frame.contentWindow, "postMessage");
  frame.onload();
  expect(send).toHaveBeenCalledWith(
    { type: "agentflow-html-preview", source: original },
    "*",
  );
  await act(async () => window.dispatchEvent(new Event("focus")));
  expect(request).toHaveBeenCalledTimes(2);
  expect(host.querySelector("iframe")).toBe(frame);
  request.mockImplementation(
    async () => new Response("<p>different version</p>"),
  );
  await act(async () => window.dispatchEvent(new Event("focus")));
  await waitFor(() => expect(host.querySelector("iframe")).toBeNull());
  expect(status.textContent).toContain("原件已失效");
  stop();
  host.remove();
  status.remove();
});

test("an opened in-chat reviewed original is removed when its receipt expires", async () => {
  const request = vi.fn(
    async () => new Response("<html><button>current</button></html>"),
  );
  vi.stubGlobal("fetch", request);
  const { container } = render(
    <ArtifactPreview
      artifact={{
        id: "a",
        kind: "html",
        name: "view.html",
        url: "/api/runs/run-one/artifacts/a?resultNode=approval",
      }}
    />,
  );
  await waitFor(() => expect(container.querySelector("iframe")).toBeTruthy());
  request.mockImplementation(async () => new Response("gone", { status: 410 }));
  await act(async () => window.dispatchEvent(new Event("focus")));
  await waitFor(() => expect(container.querySelector("iframe")).toBeNull());
  expect(screen.getByText(/文件已失效或无权访问/)).toBeTruthy();
});

test("archive digest mismatches fail closed on HTTP as well as HTTPS", async () => {
  const bytes = new TextEncoder().encode("abc");
  expect(() =>
    verifyArchiveDigest(
      bytes,
      "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad",
    ),
  ).not.toThrow();
  expect(() => verifyArchiveDigest(bytes, "0".repeat(64))).toThrow(
    /摘要不匹配/,
  );
  const host = document.createElement("main"),
    status = document.createElement("p");
  const stop = mountArtifactViewer(
    host,
    status,
    "/api/runs/r/artifacts/a",
    async () =>
      new Response("abc", { headers: { etag: '"' + "0".repeat(64) + '"' } }),
  );
  await waitFor(() => expect(status.textContent).toContain("原件已失效"));
  expect(host.querySelector("iframe")).toBeNull();
  stop();
  expect(
    artifactSourceURL(
      "/api/runs/r/artifacts/a?resultNode=" + encodeURIComponent("确认原型"),
    ),
  ).toContain("resultNode=");
});
