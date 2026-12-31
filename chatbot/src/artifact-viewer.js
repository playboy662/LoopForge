import { artifactSourceURL, verifyArchiveDigest } from "./artifact-browser.js";

// The outer document authenticates. Scripts only run inside preview.html's
// opaque sandbox, never in this platform-origin page.
export function mountArtifactViewer(host, status, source, request = fetch) {
  source = artifactSourceURL(source);
  let frame,
    previous,
    stopped = false,
    pending = false,
    controller;
  const clear = (message) => {
    frame?.remove();
    frame = null;
    previous = undefined;
    status.textContent = message;
  };
  const check = async () => {
    if (stopped || pending) return;
    if (!source) {
      clear("此链接不是可访问的归档 HTML 原件。");
      return;
    }
    pending = true;
    controller = new AbortController();
    const timeout = setTimeout(() => controller.abort(), 10000);
    try {
      const response = await request(source, {
        credentials: "same-origin",
        cache: "no-store",
        redirect: "error",
        signal: controller.signal,
      });
      if (!response.ok) throw new Error("access");
      if (Number(response.headers.get("content-length")) > 2 * 1024 * 1024)
        throw new Error("size");
      const reader = response.body.getReader();
      const chunks = [];
      let size = 0;
      for (;;) {
        const { done, value } = await reader.read();
        if (done) break;
        size += value.byteLength;
        if (size > 2 * 1024 * 1024) {
          await reader.cancel();
          throw new Error("size");
        }
        chunks.push(value);
      }
      if (stopped) return;
      const bytes = new Uint8Array(size);
      let offset = 0;
      for (const chunk of chunks) {
        bytes.set(chunk, offset);
        offset += chunk.byteLength;
      }
      const etag = response.headers.get("etag")?.replace(/^"|"$/g, "");
      verifyArchiveDigest(bytes, etag);
      const text = new TextDecoder().decode(bytes);
      if (previous !== undefined && previous !== text)
        throw new Error("changed");
      if (!frame) {
        frame = document.createElement("iframe");
        frame.title = "归档 HTML 交互预览";
        // Match the archived HTML preview: submit handlers may run locally,
        // while the shared response CSP still forbids form/network delivery.
        frame.setAttribute("sandbox", "allow-scripts allow-forms");
        frame.referrerPolicy = "no-referrer";
        frame.src = "/chatbot/preview.html";
        frame.onload = () =>
          frame?.contentWindow?.postMessage(
            { type: "agentflow-html-preview", source: text },
            "*",
          );
        host.append(frame);
        previous = text;
      }
      status.textContent = "归档原件 · 隔离交互预览（脚本无平台权限）";
    } catch (error) {
      if (!stopped) {
        clear(
          error.message === "size"
            ? "原件超过 2 MB，请下载查看。"
            : "原件已失效、访问被撤回或暂时无法核验。请返回会话重新打开。",
        );
        // An invalidated view is never silently reopened with new bytes.
        stopped = true;
        clearInterval(timer);
      }
    } finally {
      clearTimeout(timeout);
      pending = false;
    }
  };
  const resume = () => {
    if (!document.hidden) void check();
  };
  const visibility = () => {
    if (!document.hidden && !stopped) {
      clear("正在重新核验访问权限…");
      resume();
    }
  };
  window.addEventListener("focus", resume);
  document.addEventListener("visibilitychange", visibility);
  const timer = setInterval(resume, 15000);
  void check();
  return () => {
    stopped = true;
    controller?.abort();
    clearInterval(timer);
    frame?.remove();
    window.removeEventListener("focus", resume);
    document.removeEventListener("visibilitychange", visibility);
  };
}

const host = document.getElementById("artifact-viewer");
if (host)
  mountArtifactViewer(
    host,
    document.getElementById("artifact-status"),
    new URLSearchParams(location.search).get("source"),
  );
