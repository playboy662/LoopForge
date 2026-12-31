import React from "react";
import { runArtifact, openLoopRun, loopRunStatusLabel } from "./runs.js";
import { artifactBrowserURL } from "./artifact-browser.js";
import "./run-alerts.css";

export function conversationResultCards(session, runs) {
  const cards = new Map();
  for (const root of runs || [])
    for (const run of [root, ...(root.conversationChildren || [])]) {
      const source = run.sourceTarget;
      if (
        !session?.id ||
        source?.status !== "available" ||
        source.kind !== "conversation" ||
        source.id !== session.id ||
        (source.projectId || "") !== (session.projectId || "")
      )
        continue;
      for (const result of run.conversationResults || []) {
        const node = run.workflowSnapshot?.nodes?.find(
          (n) => n.id === result.nodeId,
        );
        if (!node || !result.artifacts?.length) continue;
        cards.set(`${run.id}:${node.id}`, { run, node, result });
      }
    }
  return [...cards.values()];
}

export default function ConversationResults({ session, runs, onPreview }) {
  const cards = conversationResultCards(session, runs);
  if (!cards.length) return null;
  return (
    <section aria-label="LOOP 回传结果">
      {cards.map(({ run, node, result }) => (
        <article className="run-alert" key={`${run.id}:${node.id}`}>
          <header className="run-alert-head">
            <div className="run-alert-title">
              <div className="run-alert-title-row">
                <strong>{node.name || node.id}</strong>
                <span className="run-alert-tag run-alert-tag-success">
                  {result.when === "run_succeeded"
                    ? "整轮已完成"
                    : result.when === "approved"
                      ? "本阶段已批准"
                      : "本阶段已完成"}
                </span>
              </div>
              <span className="run-alert-meta">
                {run.workflowSnapshot.name} · <code>{run.id}</code>
                {run.executionContext?.parentRunId
                  ? ` · 子运行（父运行 ${run.executionContext.parentRunId}）`
                  : ""}
              </span>
            </div>
          </header>
          <div className="run-alert-body">
            <details>
              <summary>本轮需求</summary>
              <p className="conversation-result-input">
                {run.input || "本轮未记录需求正文"}
              </p>
            </details>
            <p>
              整轮状态：{loopRunStatusLabel(run)}
              {run.status !== "succeeded"
                ? "。本阶段结果不代表整轮成功。"
                : "。"}
            </p>
            <div className="run-alert-actions">
              {result.artifacts.map((file) => {
                const artifact = runArtifact(run, file);
                artifact.url += `?resultNode=${encodeURIComponent(node.id)}`;
                const browser = artifactBrowserURL(artifact);
                return (
                  <React.Fragment key={file.id}>
                    <button
                      type="button"
                      className="run-alert-btn"
                      onClick={() => onPreview(artifact)}
                    >
                      {artifact.name}
                    </button>
                    {browser ? (
                      <a
                        className="run-alert-btn"
                        href={browser}
                        target="_blank"
                        rel="noopener noreferrer"
                      >
                        在浏览器中打开
                      </a>
                    ) : null}
                  </React.Fragment>
                );
              })}
              <button
                type="button"
                className="run-alert-btn"
                onClick={() => openLoopRun(run.id)}
              >
                查看运行
              </button>
            </div>
          </div>
        </article>
      ))}
    </section>
  );
}
