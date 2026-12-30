import { sha256 } from "@noble/hashes/sha2.js";
import { bytesToHex } from "@noble/hashes/utils.js";

export function verifyArchiveDigest(bytes, expected) {
  if (
    expected &&
    (!/^[a-f0-9]{64}$/i.test(expected) ||
      bytesToHex(sha256(bytes)) !== expected.toLowerCase())
  )
    throw new Error("原件摘要不匹配，请返回会话重新打开");
}

// Accept immutable archives only, never an external URL or workspace file.
export function artifactSourceURL(value) {
  if (
    typeof value !== "string" ||
    !value.startsWith("/") ||
    value.startsWith("//")
  )
    return "";
  const url = new URL(value, "https://archive.invalid");
  if (url.origin !== "https://archive.invalid" || url.hash) return "";
  if (/^\/api\/runs\/[\w-]+\/artifacts\/[\w-]+$/.test(url.pathname)) {
    if (
      [...url.searchParams.keys()].some(
        (key) => !["current", "resultNode"].includes(key),
      ) ||
      url.searchParams.getAll("current").length > 1 ||
      url.searchParams.getAll("resultNode").length > 1
    )
      return "";
    if (
      (url.searchParams.has("current") &&
        url.searchParams.get("current") !== "1") ||
      (url.searchParams.has("resultNode") &&
        (!url.searchParams.get("resultNode") ||
          url.searchParams.get("resultNode").length > 256 ||
          /[\u0000-\u001f\u007f]/.test(url.searchParams.get("resultNode"))))
    )
      return "";
  } else if (/^\/api\/assistant\/attachments\/[\w-]+$/.test(url.pathname)) {
    if (
      [...url.searchParams.keys()].some((key) => key !== "sessionId") ||
      url.searchParams.getAll("sessionId").length > 1
    )
      return "";
  } else return "";
  return url.pathname + url.search;
}

export function artifactBrowserURL(artifact) {
  let source = artifactSourceURL(artifact?.url);
  if (source.startsWith("/api/runs/")) {
    const url = new URL(source, "https://archive.invalid");
    url.searchParams.set("current", "1");
    source = url.pathname + url.search;
  }
  const html =
    artifact?.kind === "html" ||
    /^text\/html\b/i.test(artifact?.mimeType || artifact?.mediaType || "") ||
    /\.html?$/i.test(artifact?.name || "");
  return source &&
    html &&
    !artifact?.stale &&
    !(artifact?.size > 2 * 1024 * 1024)
    ? `/chatbot/artifact.html?source=${encodeURIComponent(source)}`
    : "";
}

export function blankBrowserPage(page) {
  return page?.available === true && page.url === "about:blank";
}

export function conversationPrototypes(session, runs = [], attachments = []) {
  const candidates = [...attachments];
  for (const root of runs)
    for (const run of [root, ...(root.conversationChildren || [])]) {
      const source = run.sourceTarget;
      if (
        source?.status !== "available" ||
        source.kind !== "conversation" ||
        source.id !== session?.id ||
        (source.projectId || "") !== (session?.projectId || "")
      )
        continue;
      for (const file of run.artifacts || []) {
        const node = run.nodes?.[file.nodeId];
        if (
          !node ||
          node.status !== "succeeded" ||
          file.attempt !== node.attempt ||
          file.runId !== run.id ||
          file.stale
        )
          continue;
        candidates.push({
          ...file,
          mimeType: file.mediaType,
          url: `/api/runs/${encodeURIComponent(run.id)}/artifacts/${encodeURIComponent(file.id)}`,
        });
      }
    }
  return [
    ...new Map(
      candidates.filter((a) => artifactBrowserURL(a)).map((a) => [a.url, a]),
    ).values(),
  ];
}
