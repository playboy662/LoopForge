import React, {
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import Markdown from "react-markdown";
import remarkGfm from "remark-gfm";
import { api } from "./api";
import HarnessIcon from "./HarnessIcon";
import {
  credentialGuide,
  credentialHint,
  credentialFieldConfigured,
  openCredentialSettings,
} from "./credentials";
import { openLoopRun, runProblems, runArtifact } from "./runs.js";
import { displayCopy, uiText } from "./display-copy.js";
import { IconButton } from "./ui";
import "./run-alerts.css";

const DISMISSED_KEY = "agentflow.native-chat.run-alerts.dismissed";
// Fade-out (180ms) followed by the height collapse (260ms); see run-alerts.css.
const LEAVE_MS = 440;
function readDismissed() {
  try {
    const value = JSON.parse(localStorage.getItem(DISMISSED_KEY) || "[]");
    return Array.isArray(value) ? value : [];
  } catch {
    return [];
  }
}
const prefersReducedMotion = () =>
  !!window.matchMedia?.("(prefers-reduced-motion: reduce)").matches;

// RunAlerts surfaces failed and waiting LOOP nodes of this conversation in the
// message stream, so nobody has to open the node panel to learn that a run is
// stuck, why, and what fixes it.
export default function RunAlerts({
  sessionId,
  runs,
  user,
  users = [],
  readOnly,
  onPreview,
  onOpenNode,
  onAsk,
  onChanged,
}) {
  const [legacy] = useState(readDismissed);
  const [dismissed, setDismissed] = useState([]);
  const [problem, setProblem] = useState("");
  const endpoint = user?.id && sessionId && runs.length
    ? `/api/assistant/sessions/${encodeURIComponent(sessionId)}/run-alerts` : "";
  const [loaded, setLoaded] = useState("");
  useEffect(() => {
    if (!endpoint) return;
    let current = true;
    let pending = false;
    const refresh = async () => {
      if (pending || document.hidden) return;
      pending = true;
      try {
        const result = await api(endpoint, { cache: "no-store" });
        if (!current || result?.userId !== user.id) return;
        setDismissed(old => [...new Set([...old, ...result.keys])]);
        setLoaded(endpoint);
      } catch (err) {
        if (!current) return;
        if ([401, 403, 404].includes(err.status)) setLoaded("");
        else { setProblem("提醒同步失败，请刷新后重试"); setLoaded(endpoint); }
      } finally { pending = false; }
    };
    void refresh();
    const timer = setInterval(refresh, 60000);
    window.addEventListener("focus", refresh);
    return () => { current = false; clearInterval(timer); window.removeEventListener("focus", refresh); };
  }, [endpoint, user?.id]);
  const [leaving, setLeaving] = useState(() => new Set());
  // Keys whose entrance already played; polling re-renders and remounts must
  // not replay it.
  const settled = useRef(new Set());
  // Stagger slot fixed when a key is first seen, so re-renders mid-entrance
  // do not shift the delay.
  const slots = useRef(new Map());
  const timers = useRef(new Map());
  useEffect(() => {
    const pending = timers.current;
    return () => pending.forEach((timer) => clearTimeout(timer));
  }, []);
  const finish = useCallback((key) => {
    clearTimeout(timers.current.get(key));
    timers.current.delete(key);
    // Only this key: others still leaving are already persisted and must
    // finish their own exit before being filtered out.
    setDismissed((old) => (old.includes(key) ? old : [...old, key]));
    setLeaving((old) => {
      if (!old.has(key)) return old;
      const rest = new Set(old);
      rest.delete(key);
      return rest;
    });
  }, []);
  const dismiss = async ({ key, runId, nodeId }) => {
    if (timers.current.has(key)) return;
    if (endpoint) {
      try {
        await api(endpoint, { method: "POST", body: JSON.stringify({ userId: user.id, key, runId, nodeId }) });
        setProblem("");
      } catch (err) {
        if (err.status === 409) onChanged?.();
        setProblem("提醒未能保存，请刷新后重试");
        return;
      }
    }
    if (prefersReducedMotion()) return finish(key);
    setLeaving((old) => new Set(old).add(key));
    timers.current.set(
      key,
      setTimeout(() => finish(key), LEAVE_MS + 60),
    );
  };
  const items = runs
    .flatMap((run) => runProblems(run).map((problem) => ({ ...problem, run })))
    .filter((item) => !dismissed.includes(item.key));
  if (!items.length || (endpoint && loaded !== endpoint)) return null;
  let entering = 0;
  for (const item of items)
    if (!settled.current.has(item.key) && !slots.current.has(item.key))
      slots.current.set(item.key, entering++);
  return (
    <div className="run-alerts" aria-label="运行提醒">
      {problem && <p role="alert">{problem}</p>}
      {items.map((item) => {
        const isSettled = settled.current.has(item.key);
        const order = isSettled ? 0 : (slots.current.get(item.key) ?? 0);
        const isLeaving = leaving.has(item.key);
        return (
          <div
            key={item.key}
            className={`run-alert-shell${isLeaving ? " is-leaving" : ""}`}
            onTransitionEnd={(e) => {
              if (
                isLeaving &&
                e.target === e.currentTarget &&
                e.propertyName === "grid-template-rows"
              )
                finish(item.key);
            }}
          >
            <div className="run-alert-clip">
              {endpoint && legacy.includes(item.key) && (
                <button type="button" className="run-alert-btn" onClick={() => dismiss(item)}>
                  此设备曾关闭该提醒，沿用到当前账号和会话
                </button>
              )}
              <RunAlert
                item={item}
                user={user}
                users={users}
                readOnly={readOnly}
                settled={isSettled}
                order={order}
                onEntered={() => settled.current.add(item.key)}
                onDismiss={() => dismiss(item)}
                onPreview={onPreview}
                onOpenNode={onOpenNode}
                onAsk={onAsk}
                onChanged={onChanged}
              />
            </div>
          </div>
        );
      })}
    </div>
  );
}

function BatchReview({run,node,onPreview}){
  const source=run.nodes[node.reviewSource];
  const batch=source?.reviewBatch;
  const files=batch?.files?.map(ref=>run.artifacts?.find(a=>a.id===ref.id&&!a.stale&&a.nodeId===node.reviewSource&&a.attempt===source.attempt&&a.sha256===ref.sha256));
  if(!files||files.some(a=>!a)||batch.accepted||source.status!=="succeeded"||run.approvalOnly)return <p>请在审核页核对本轮文件和权限。</p>;
  const roles={product:["design","prototype"],technical:["database","architecture"],cases:["cases"]};
  const notes=[...new Set((roles[batch.kind]||[]).map(id=>run.nodes[id]?.gateResult?.summary).filter(Boolean))];
  return <>
    {batch.noDatabaseChange&&<p>无数据库变更。</p>}
    <div className="run-alert-actions">{files.sort((a,b)=>Number(b.path.endsWith(".html"))-Number(a.path.endsWith(".html"))).map(a=>
      <button type="button" key={a.id} className="run-alert-btn" onClick={()=>onPreview(runArtifact(run,a))}>{a.path.endsWith(".html")?"体验原型 · ":""}{a.path.slice("delivery/confirmed/".length)}</button>)}</div>
    <Markdown remarkPlugins={[remarkGfm]} skipHtml components={{a:({children})=><span>{children}</span>,img:()=>null,input:()=>null}}>{notes.join("\n\n")}</Markdown>
    {run.nodes[node.id]?.gateResult?.actionRequired&&<p>{run.nodes[node.id].gateResult.actionRequired}</p>}
  </>;
}
function ProductReview({ run, onPreview }) {
  function latest(id, file) {
    const step = run.nodes[id];
    if (step?.status !== "succeeded" || !step.attempt) return null;
    return (run.artifacts || []).filter(a =>
      a.nodeId === id && !a.stale && a.attempt === step.attempt &&
      (a.path === file || a.path === "delivery/" + file)
    ).sort((a,b) => Date.parse(b.createdAt) - Date.parse(a.createdAt))[0];
  }
  const prototype = latest("prototype", "prototype.html");
  const prd = latest("design", "prd.md");
  const summaries = [...new Set([prd, prototype].map(a =>
    a && run.nodes[a.nodeId].gateResult?.summary?.trim()).filter(Boolean))];
  return <>
    <p>{prototype ? "交互原型已做好，尚不代表功能上线。" : "本轮原型不可用，请核对交付物。"}</p>
    {summaries.length ? <><strong>本次设计包含</strong><ul>
      {summaries.flatMap(s => s.split(/\r?\n/)).filter(Boolean).map((line,i) =>
        <li key={i} data-i18n-skip="">{line.replace(/^[-*•] +/, "")}</li>)}
    </ul></> : <p>本轮没有提供业务摘要。</p>}
    <p>请重点确认页面布局、操作是否顺手，以及业务规则是否正确。</p>
    {run.nodes.review.gateResult?.actionRequired && <p>{run.nodes.review.gateResult.actionRequired}</p>}
    <div className="run-alert-actions">
      {prototype && <button type="button" className="run-alert-btn primary" onClick={() => onPreview(runArtifact(run, prototype))}>查看交互原型</button>}
      {prd ? <button type="button" className="run-alert-btn" onClick={() => onPreview(runArtifact(run, prd))}>查看需求说明</button> : <span>本轮需求说明不可用。</span>}
    </div>
    <p>{run.executionContext?.parentRunId ? "通过后交回上级流程。" : "通过后归档本阶段成果，不会自动开始开发。"}</p>
  </>;
}

function RunAlert({
  item,
  user,
  users,
  readOnly,
  settled,
  order,
  onEntered,
  onDismiss,
  onPreview,
  onOpenNode,
  onAsk,
  onChanged,
}) {
  const [busy, setBusy] = useState(false),
    [error, setError] = useState("");
  const { run } = item;
  const wf = run.workflowSnapshot;
  const batchNode=onPreview&&item.gate==="approval"&&wf?.nodes?.find(n=>n.id===item.nodeId&&n.reviewSource);
  const product = onPreview && item.gate === "approval" && item.nodeId === "review" &&
    ((wf?.id || run.workflowId) === "generic-full-delivery-product" ||
      wf?.tags?.includes("generic-source:generic-full-delivery-product"));
  const failed = item.kind === "failed";
  const newRun = item.recovery?.kind === "repository_snapshot_mismatch";
  const admin = user?.isPlatformAdmin === true;
  const safeReasons = ["此步骤未能完成，请检查输入或联系项目负责人。", "交付内容未通过验收，请补齐后再重试。", "执行超时，请稍后重试。"];
  const reason = failed && !admin && !safeReasons.includes(item.reason)
    ? safeReasons[0] : item.reason;
  const hint = credentialHint(reason);
  const ownerId = run.executionContext?.responsibleUserId;
  const mine = !ownerId || ownerId === user?.id;
  const owner = users.find((u) => u.id === ownerId);
  const guide = hint
    ? credentialGuide(
        hint.field,
        mine ? users.find((u) => u.id === user?.id) || user : owner,
      )
    : null;
  const ownerName =
    owner?.chineseName || owner?.name || owner?.loginName || uiText("运行责任人", "run owner");
  const configured = mine && hint && credentialFieldConfigured(users.find((u) => u.id === user?.id) || user, hint.field);
  // The engine says 未配置 when the token was absent at failure time; a token
  // present now was then added afterwards and a retry is all that is left.
  const fixedSince = configured && /未配置/.test(item.reason);
  const showFix = !!(hint && guide);
  // At most one filled button per card: fixing the credential comes first.
  const retryPrimary = !showFix || fixedSince;
  const tag = busy
    ? "重试中"
    : failed
      ? "执行失败"
      : item.gate === "approval"
        ? "人工门禁"
        : "待确认";
  async function retry() {
    setBusy(true);
    setError("");
    try {
      await api(`/api/runs/${encodeURIComponent(run.id)}/retry`, {
        method: "POST",
        body: JSON.stringify({ nodeId: item.nodeId, expected: item.expected }),
      });
      onChanged?.();
    } catch (e) {
      setError(admin ? e.message : "重试失败，请检查权限和步骤状态。");
    } finally {
      setBusy(false);
    }
  }
  return (
    <section
      className={[
        "run-alert",
        `run-alert-${failed ? "failed" : "waiting"}`,
        busy ? "is-busy" : "",
        settled ? "is-settled" : "",
      ]
        .filter(Boolean)
        .join(" ")}
      style={{ "--ra-i": order }}
      role="status"
      onAnimationEnd={(e) => {
        if (e.target === e.currentTarget) onEntered();
      }}
    >
      <header className="run-alert-head">
        <span className="run-alert-lamp" aria-hidden="true" />
        <div className="run-alert-title">
          <div className="run-alert-title-row">
            <strong>「<span data-i18n-skip="">{item.nodeName}</span>」</strong>
            <span className="run-alert-tag">{tag}</span>
          </div>
          <span className="run-alert-meta">
            <span data-i18n-skip={run.workflowSnapshot?.name ? "" : undefined}>{run.workflowSnapshot?.name || "LOOP 运行"}</span> · <code>{run.id}</code>
          </span>
        </div>
        <IconButton
          label={uiText("不再提醒", "Dismiss")}
          className="run-alert-close"
          onClick={onDismiss}
        >
          <HarnessIcon name="close" size={15} />
        </IconButton>
      </header>
      <div className="run-alert-body">
        {batchNode?<BatchReview run={run} node={batchNode} onPreview={onPreview}/>:product ? <ProductReview run={run} onPreview={onPreview} /> : <RunAlertReason text={reason} />}
        {admin && item.recovery ? <p className="muted">{item.recovery.next}</p> : null}
        {admin && item.technicalDetail ? <details><summary>技术诊断</summary><pre data-i18n-skip="">{item.technicalDetail}</pre></details> : null}
        {showFix ? (
          <div className={`run-alert-fix${fixedSince ? " is-ok" : ""}`}>
            <div className="run-alert-fix-title">
              <HarnessIcon
                name={fixedSince ? "check" : "warning"}
                size={13}
                interactive={false}
                aria-hidden="true"
              />
              <span>
                {fixedSince
                  ? uiText(`已检测到你配置了${hint.label}，点「重试节点」继续`, `Detected your ${displayCopy(hint.label)} configuration. Click “Retry step” to continue.`)
                  : configured
                    ? uiText(`你的${hint.label}已配置。如果是失败之后才配的，直接点「重试节点」；否则它可能无效、已过期或权限不足，请按下面步骤重新生成`, `Your ${displayCopy(hint.label)} is configured. If you added it after this failure, click “Retry step”; otherwise it may be invalid, expired, or missing permissions — regenerate it using the steps below.`)
                    : mine
                      ? uiText(`原因：你的${hint.label}未配置或无效`, `Cause: your ${displayCopy(hint.label)} is missing or invalid`)
                      : uiText(`原因：${ownerName}的${hint.label}未配置或无效`, `Cause: ${ownerName}’s ${displayCopy(hint.label)} is missing or invalid`)}
              </span>
            </div>
            {!fixedSince ? (
              <ol>
                {guide.steps.map((step) => (
                  <li key={step}>{step}</li>
                ))}
              </ol>
            ) : null}
            {!mine ? (
              <small>
                {uiText(
                  `这个运行使用责任人 ${ownerName} 的个人凭证，你配置自己的不会生效；请把上面的步骤发给 TA。`,
                  `This run uses ${ownerName}’s personal credentials, so configuring your own will not take effect. Please share the steps above with them.`,
                )}
              </small>
            ) : null}
            {!fixedSince && (mine || guide.url) ? (
              <div className="run-alert-actions">
                {mine ? (
                  <button
                    type="button"
                    className="run-alert-btn primary"
                    onClick={() => openCredentialSettings(hint.field)}
                  >
                    <HarnessIcon name="key" size={14} aria-hidden="true" />
                    {uiText(`去配置 ${hint.label}`, `Configure ${displayCopy(hint.label)}`)}
                  </button>
                ) : null}
                {guide.url ? (
                  <a
                    className="run-alert-btn link"
                    href={guide.url}
                    target="_blank"
                    rel="noopener noreferrer"
                  >
                    {guide.link}
                    <HarnessIcon
                      name="arrow-right"
                      size={13}
                      aria-hidden="true"
                    />
                  </a>
                ) : null}
              </div>
            ) : null}
          </div>
        ) : null}
        <div className="run-alert-actions">
          {failed && !readOnly && !newRun ? (
            <button
              type="button"
              className={`run-alert-btn${retryPrimary ? " primary" : ""}${busy ? " is-spinning" : ""}`}
              disabled={busy}
              onClick={retry}
            >
              <HarnessIcon name="refresh" size={14} aria-hidden="true" />
              {busy ? "正在重试…" : "重试节点"}
            </button>
          ) : null}
          {!failed || newRun ? (
            <button
              type="button"
              className={`run-alert-btn${readOnly || product ? "" : " primary"}`}
              onClick={() => openLoopRun(run.id)}
            >
              <HarnessIcon name="arrow-right" size={14} aria-hidden="true" />
              {newRun ? "查看恢复方式" : product ? "查看产品审核" : "去确认"}
            </button>
          ) : null}
          <button
            type="button"
            className="run-alert-btn"
            onClick={() => onOpenNode(run, item.nodeId)}
          >
            <HarnessIcon name="chat-artifacts" size={14} aria-hidden="true" />
            查看节点
          </button>
          {!readOnly ? (
            <button
              type="button"
              className="run-alert-btn"
              onClick={() => onAsk(item)}
            >
              <HarnessIcon name="chat" size={14} aria-hidden="true" />让 AI 分析
            </button>
          ) : null}
        </div>
        {error ? (
          <div className="run-alert-error" role="alert">
            <HarnessIcon
              name="warning"
              size={13}
              interactive={false}
              aria-hidden="true"
            />
            <span>{error}</span>
          </div>
        ) : null}
      </div>
    </section>
  );
}

// The reason shows three lines; the toggle appears only when the text is
// really clipped at the current width.
function RunAlertReason({ text }) {
  const [open, setOpen] = useState(false);
  const [clipped, setClipped] = useState(false);
  const clamp = useRef(null);
  const id = useId();
  useLayoutEffect(() => {
    const node = clamp.current;
    if (!node) return;
    const measure = () => {
      // Hidden while open; keep the last answer.
      if (!node.clientHeight) return;
      setClipped(node.scrollHeight > node.clientHeight + 1);
    };
    measure();
    if (typeof ResizeObserver === "undefined") return;
    const observer = new ResizeObserver(measure);
    observer.observe(node);
    return () => observer.disconnect();
  }, [text]);
  const expandable = clipped || open;
  return (
    <div className={`run-alert-reason${open ? " is-open" : ""}`}>
      <div className="run-alert-reason-text" ref={clamp}>
        {text}
      </div>
      {expandable ? (
        <>
          <div
            className="run-alert-reason-full"
            id={id}
            aria-hidden={!open}
            inert={!open ? true : undefined}
          >
            <div>
              <p>{text}</p>
            </div>
          </div>
          <button
            type="button"
            className="run-alert-toggle"
            aria-expanded={open}
            aria-controls={id}
            onClick={() => setOpen((v) => !v)}
          >
            <span>{open ? "收起" : "展开完整原因"}</span>
            <HarnessIcon
              name="chevron-down"
              size={12}
              interactive={false}
              aria-hidden="true"
            />
          </button>
        </>
      ) : null}
    </div>
  );
}
