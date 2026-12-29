package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// Plan against the runner chosen for this checkout. The parent's own nodes
// may all be SOPs. Never start a child or run the model-based sandbox picker.
func (e *Engine) preflightCodex(ctx context.Context, wf domain.WorkflowDefinition, root *domain.RunnerSandboxSpec, ec domain.TelemetryContext, repos []domain.RepositoryContext) error {
	if ec.IsEvolutionReplay() || ec.ExecutionMode == domain.ExecutionModeRunner && ec.ExecutionRunnerID == "" {
		return nil
	}
	view := e.storedGraph()
	plans := map[string]map[string]domain.AssistantDefaults{wf.ID: wf.ExecutorDefaults}
	checked := map[string]bool{}
	return e.walkWorkflowGraph(wf, ec.ProjectID, view, func(current domain.WorkflowDefinition, node domain.WorkflowNode) error {
		if node.Type != "agent" {
			return nil
		}
		role, ok := view.roles(current, node.AgentID)
		if !ok {
			return nil
		}
		defaults, planned := plans[current.ID]
		if !planned && ec.ResponsibleUserID > 0 {
			var err error
			defaults, _, err = e.planSOPExecutors(current, ec, false)
			if err != nil {
				return err
			}
			plans[current.ID] = defaults
		}
		current.ExecutorDefaults = defaults
		ex, err := workflowNodeExecutor(e.repo, current, node, role)
		if err != nil || ex.Kind != "codex" {
			return nil
		}
		// executeNode supplies a GateResultPath to each agent invocation.
		// Even without project/browser MCPs the injected submit_gate_result
		// uses tool-level approval. Conversations never enter this path.
		spec := root
		if current.ID != wf.ID {
			var profile domain.SandboxProfile
			if current.AutoSelectSandbox {
				target := ec
				profile, _, err = e.selectSOPSandbox(ctx, current, &target, repos, "", root.Profile.ID, true)
				if err != nil {
					return err
				}
			} else {
				profile, ok = e.repo.WorkflowSandbox(defaultWorkflowSandboxProfile(current).SandboxProfileID)
				if !ok {
					return fmt.Errorf("子流程沙箱不可用，请检查流程设置")
				}
			}
			spec = domain.RunnerSandbox(profile)
		}
		if spec.Profile.Driver != domain.SandboxDriverDocker {
			return nil
		}
		probe := runtime.CodexProbeFor(spec)
		path, set := spec.Profile.Environment["PATH"]
		key := fmt.Sprintf("%s/%s/%t/%s", probe.Digest, probe.Builtin, set, path)
		if checked[key] {
			return nil
		}
		checked[key] = true
		return e.checkSandboxCodex(ctx, ec, probe)
	})
}

func (e *Engine) checkSandboxCodex(ctx context.Context, ec domain.TelemetryContext, probe domain.CodexSandboxProbe) error {
	if checks, ok := ctx.Value(queuedCodexChecksKey{}).(queuedCodexChecks); ok {
		key := queuedCodexCheck{
			runnerID: ec.ExecutionRunnerID, projectID: ec.ProjectID, userID: ec.ResponsibleUserID,
			digest: probe.Digest, builtin: probe.Builtin, hasPath: probe.Path != nil,
		}
		if probe.Path != nil {
			key.path = *probe.Path
		}
		if err, checked := checks[key]; checked {
			return err
		}
		err := e.probeSandboxCodex(ctx, ec, probe)
		checks[key] = err
		return err
	}
	return e.probeSandboxCodex(ctx, ec, probe)
}

func (e *Engine) probeSandboxCodex(ctx context.Context, ec domain.TelemetryContext, probe domain.CodexSandboxProbe) error {
	ctx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()

	source := "平台 Docker 沙箱"
	var result domain.CodexSandboxResult
	var reason string
	if id := ec.ExecutionRunnerID; id != "" {
		source = "所选执行机器的 Docker 沙箱"
		if e.repo.ExecutionScoped() && !e.repo.AllowsExecution(domain.Run{ID: cmp.Or(ec.RunID, "codex-preflight"), ExecutionContext: ec}) {
			return repo.ErrRunnerProjectDenied
		}
		runner, ok := e.repo.Runner(id)
		if !ok || runner.Status != domain.RunnerStatusOnline {
			return apperr.New(apperr.Conflict, "所选执行机器当前离线，请上线后重试或切换执行机器")
		}
		if runner.OwnerUserID > 0 && !e.repo.CanUseRunner(runner, ec.ProjectID, ec.ResponsibleUserID) {
			return apperr.New(apperr.Forbidden, "执行机器在当前项目不可用，请检查共享设置")
		}
		if !runner.SupportsCodexProbe() {
			reason = "执行机器不支持沙箱版本预检，请先升级 Runner 至 " + domain.RunnerVersionCodexProbe + " 或更新版本"
		} else {
			probe.OwnerID = runner.OwnerUserID
			request := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCodexProbe, CodexProbe: &probe}
			if e.WorkspaceCheckpointTransport == nil {
				// A separate worker has no control socket. The API resolves the
				// target again from the existing parent/retry instead of trusting
				// an arbitrary Runner ID.
				request.RunID = cmp.Or(ec.RunID, ec.ParentRunID)
			}
			response, err := e.requestWorkspaceCheckpoint(ctx, domain.Run{ExecutionContext: ec}, request)
			if err == nil && response.Status == 200 && response.Error == "" {
				result = decodeCodexProbeResult(response.Payload)
			}
		}
	} else if !e.executes() {
		// A non-executing API's Docker daemon is not the worker's daemon.
		// The platform worker is chosen when it claims the run; its gate-bearing
		// invocation checks the prepared binary in that actual container.
		return ctx.Err()
	} else if e.sandboxes != nil {
		result = e.sandboxes.ProbeDockerCodex(ctx, &probe)
	}
	if ctx.Err() == context.Canceled {
		return ctx.Err()
	}
	version := runtime.NormalizeCLIVersion(result.Version)
	switch {
	case reason != "":
	case result.MissingImage:
		reason = "沙箱镜像未就绪，请先在目标机器准备所选镜像"
	case (result.BuildNeeded || result.InstallNeeded) && result.Version == "" && ctx.Err() == nil && (probe.Digest != "" || probe.Builtin != ""):
		// Defer to normal sandbox startup, not to an unverified agent launch.
		// Injected tool approvals require a real version check in Exec after
		// image acquisition and CLI preparation, before the command can run.
		return nil
	case result.BuildNeeded || result.InstallNeeded || !strings.HasPrefix(version, "0.") || strings.ContainsAny(version, "+-"):
		reason = "沙箱 CLI 版本未知，请检查执行机器连接及镜像内执行用户的 PATH"
	case runtime.SupportsCodexToolVersion(version):
		return nil
	default:
		reason = fmt.Sprintf("沙箱 CLI 版本过低（实测 %s）", version)
	}
	return apperr.Newf(apperr.Conflict, "Codex 工具级审批预检失败：%s。来源为%s，要求 Codex CLI %s 或更新的受支持版本，请更新或切换沙箱后重试", reason, source, runtime.CodexToolMinimum)
}

// A preparation exception must be a single affirmative field. RawMessage
// preserves even explicit false/null: a duplicate must not mask an earlier
// preparation flag and turn a contradictory payload into a verified version.
func decodeCodexProbeResult(payload []byte) domain.CodexSandboxResult {
	var wire struct {
		Version       string          `json:"version"`
		MissingImage  bool            `json:"missingImage"`
		BuildNeeded   json.RawMessage `json:"buildNeeded"`
		InstallNeeded json.RawMessage `json:"installNeeded"`
	}
	if json.Unmarshal(payload, &wire) != nil {
		return domain.CodexSandboxResult{}
	}
	if wire.BuildNeeded == nil && wire.InstallNeeded == nil {
		return domain.CodexSandboxResult{Version: wire.Version, MissingImage: wire.MissingImage}
	}
	if !standaloneCodexPreparation(payload) {
		return domain.CodexSandboxResult{}
	}
	return domain.CodexSandboxResult{BuildNeeded: wire.BuildNeeded != nil, InstallNeeded: wire.InstallNeeded != nil}
}

func standaloneCodexPreparation(payload []byte) bool {
	d := json.NewDecoder(bytes.NewReader(payload))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return false
	}
	key, err := d.Token()
	if err != nil || (key != "buildNeeded" && key != "installNeeded") {
		return false
	}
	value, err := d.Token()
	return err == nil && value == true && !d.More()
}

// Probe outside the global state lock. retryLocked still rechecks the target
// and lease. Completed unrelated branches need no new tool grants.
func (e *Engine) preflightRetryCodex(ctx context.Context, r domain.Run, nodeID string) error {
	if r.IsWorkspace() || r.HasActiveNode() || r.Status == "running" {
		return nil
	}
	wf := r.WorkflowSnapshot
	nodeID = cmp.Or(nodeID, resumeNodeID(r))
	if nodeID == "" || r.Nodes[nodeID] == nil {
		return nil
	}
	next := descendants(wf, nodeID)
	wf.Nodes = slices.DeleteFunc(slices.Clone(wf.Nodes), func(n domain.WorkflowNode) bool { return n.ID != nodeID && !next[n.ID] })
	spec := wf.SandboxSnapshot
	if spec == nil {
		profile, ok := e.repo.WorkflowSandbox(defaultWorkflowSandboxProfile(wf).SandboxProfileID)
		if !ok {
			return nil
		}
		spec = domain.RunnerSandbox(profile)
	}
	ec := r.ExecutionContext
	ec.RunID = r.ID
	ec.ExecutionRunnerID = e.defaultExecutionRunner(r)
	if ec.ExecutionRunnerID != "" {
		ec.ExecutionMode = domain.ExecutionModeRunner
	}
	return e.preflightCodex(ctx, wf, spec, ec, r.RepositoryContexts())
}
