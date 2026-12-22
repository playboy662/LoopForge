import React, { useId } from "react";
import { localId } from "./local-id";
import HarnessIcon from "./HarnessIcon";
import HomeLogo from "./HomeLogo";
import "./home-welcome.css";

const subtitle = "从需求到分步交付。";
const lead = "描述需求，得到拆解步骤、配置草稿或 LOOP 与角色建议；绑定仓库后可改代码并发起 MR。";

function TitleSweep() {
  const identity = useId().replaceAll(":", "");
  return (
    <span className="home-welcome-sweep" aria-hidden="true">
      {[3, 2, 1, 0].map((trail) => {
        const gradient = `home-title-ring-${identity}-${trail}`;
        const light = `home-title-light-${identity}-${trail}`;
        return (
          <span
            key={trail}
            className={`home-welcome-orbit${trail ? " home-welcome-orbit-trail" : ""}`}
            style={{ "--sweep-lag": `${trail * 65}ms` }}
          >
            <svg viewBox="0 0 48 48" fill="none" focusable="false">
              <defs>
                <linearGradient id={gradient} x1="7" y1="5" x2="38" y2="45" gradientUnits="userSpaceOnUse">
                  <stop stopColor="var(--home-logo-cyan)" />
                  <stop offset=".5" stopColor="var(--home-logo-blue)" />
                  <stop offset="1" stopColor="var(--home-logo-violet)" />
                </linearGradient>
                {!trail ? <radialGradient id={light}>
                  <stop stopColor="var(--home-logo-highlight)" stopOpacity=".04" />
                  <stop offset=".56" stopColor="var(--home-logo-cyan)" stopOpacity=".14" />
                  <stop offset="1" stopColor="var(--home-logo-cyan)" stopOpacity=".025" />
                </radialGradient> : null}
              </defs>
              <circle cx="24" cy="24" r="21.5" stroke={`url(#${gradient})`}
                strokeWidth={trail ? ".7" : "1.5"} fill={trail ? "none" : `url(#${light})`} />
              {!trail ? <g className="home-welcome-orbit-satellite">
                <circle cx="40" cy="10" r="2.1" fill="var(--surface)" stroke="var(--home-logo-violet)" strokeWidth="1.2" />
              </g> : null}
            </svg>
          </span>
        );
      })}
    </span>
  );
}

export default function HomeWelcome() {
  return (
    <div className="welcome home-welcome">
      <div className="home-welcome-lockup">
        <HomeLogo />
        <div className="home-welcome-copy">
          <h1 className="home-welcome-title">
            <span className="home-welcome-title-ink">数字员工</span>
            <span className="home-welcome-title-light" aria-hidden="true">数字员工</span>
            <TitleSweep />
          </h1>
          <p className="home-welcome-subtitle">
            <span className="sr-only">{subtitle}</span>
            <span className="home-welcome-typewriter" aria-hidden="true">
              <span className="home-welcome-subtitle-text">{subtitle}</span>
              <span className="home-welcome-caret" />
            </span>
          </p>
        </div>
      </div>
      <p className="home-welcome-lead">{lead}</p>
    </div>
  );
}

const overviewLabels = [
  ["mine", "我的需求", "doc"],
  ["running", "执行中", "metric-running"],
  ["pending", "待我确认", "gate"],
  ["failed", "执行失败", "alert"],
];

export function PersonalOverview({ projectId }) {
  const [overview, setOverview] = React.useState(null);
  React.useEffect(() => {
    if (window.parent === window) return;
    const requestId = localId("overview");
    function receive(event) {
      if (event.source !== window.parent || event.origin !== location.origin) return;
      if (event.data?.type !== "agentflow-overview" || event.data.requestId !== requestId) return;
      setOverview(event.data.counts ? event.data : null);
    }
    window.addEventListener("message", receive);
    window.parent.postMessage({ type: "agentflow-overview-request", projectId, requestId }, location.origin);
    return () => window.removeEventListener("message", receive);
  }, [projectId]);

  if (!overview) return null;
  const { counts, scope, requestId } = overview;
  return (
    <nav className="personal-overview" aria-label="个人概览">
      {overviewLabels.map(([key, label, icon]) => (
        <button type="button" key={key} data-overview={key}
          onClick={() => window.parent.postMessage({ type: "agentflow-overview-open", scope, requestId, key }, location.origin)}>
          <span className="overview-icon"><HarnessIcon name={icon} size={17} /></span>
          <span className="overview-label">{key === "mine" && document.documentElement.dataset.lang === "en" ? "My work" : label}</span>
          <strong>{counts[key]}</strong>
        </button>
      ))}
    </nav>
  );
}
