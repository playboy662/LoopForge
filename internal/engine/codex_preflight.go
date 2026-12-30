package engine

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// Plan against the runner chosen for this checkout. The parent's own nodes
// may all be SOPs. Never start a child or run the model-based sandbox picker.
func (e *Engine) preflightCodex(ctx context.Context, wf domain.WorkflowDefinition, root *domain.RunnerSandboxSpec, ec domain.TelemetryContext, repos []domain.RepositoryContext, prepare ...bool) error {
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
		if len(prepare) > 0 && prepare[0] {
			return e.prepareSandboxCodex(ctx, ec, probe, spec)
		}
		return e.checkSandboxCodex(ctx, ec, probe)
	})
}

// Only the authorized start path can prepare a cold image. Preview endpoints
// keep using the version-only probe. The resolved spec comes from the same
// project/workflow selection as the subsequent execution, never client input.
func (e *Engine) prepareSandboxCodex(ctx context.Context, ec domain.TelemetryContext, probe domain.CodexSandboxProbe, spec *domain.RunnerSandboxSpec) error {
	err := e.checkSandboxCodex(ctx, ec, probe)
	if failure, ok := apperr.As(err); !ok || failure.Fields["code"] != "sandbox_image_missing" {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, runtime.CodexPreparationTimeout)
	defer cancel()
	var result domain.CodexSandboxResult
	if id := ec.ExecutionRunnerID; id != "" {
		runner, ok := e.repo.Runner(id)
		if !ok || runner.Status != domain.RunnerStatusOnline || runner.OwnerUserID > 0 && !e.repo.CanUseRunner(runner, ec.ProjectID, ec.ResponsibleUserID) {
			return repo.ErrRunnerProjectDenied
		}
		if !runner.SupportsCodexPrepare() {
			return apperr.New(apperr.Conflict, "执行机器不支持自动准备沙箱，请升级 Runner 至 "+domain.RunnerVersionCodexPrepare).With("code", "sandbox_prepare_upgrade")
		}
		if e.repo.ExecutionScoped() && !e.repo.AllowsExecution(domain.Run{ID: cmp.Or(ec.RunID, "codex-preparation"), ExecutionContext: ec}) {
			return repo.ErrRunnerProjectDenied
		}
		probe.OwnerID = runner.OwnerUserID
		// Only PATH is needed for the version check. Do not transport unrelated
		// environment values, workspace data, mounts or credentials to a build.
		prepared := &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: spec.Profile.ID, Driver: domain.SandboxDriverDocker}, Dockerfile: spec.Dockerfile}
		if probe.Path != nil {
			prepared.Profile.Environment = map[string]string{"PATH": *probe.Path}
		}
		request := domain.RunnerWorkspaceRequest{Operation: domain.RunnerWorkspaceOperationCodexPrepare, Sandbox: prepared, CodexProbe: &probe}
		if e.WorkspaceCheckpointTransport == nil {
			// A detached worker cannot nominate recipes before a run exists.
			// Its API resolves the recipe from the stored run when available.
			request.RunID = cmp.Or(ec.RunID, ec.ParentRunID)
		}
		response, callErr := e.requestWorkspaceCheckpoint(ctx, domain.Run{ExecutionContext: ec}, request)
		if callErr != nil || response.Status != 200 || response.Error != "" || json.Unmarshal(response.Payload, &result) != nil {
			result.Failure = "sandbox_prepare_failed"
		}
	} else if e.sandboxes != nil {
		result = e.sandboxes.PrepareDockerCodex(ctx, spec)
	}
	if ctx.Err() != nil || result.Failure == "sandbox_prepare_timeout" {
		return apperr.New(apperr.Conflict, "沙箱镜像准备超时，未创建运行；请检查目标执行机器后从需求页明确重试").With("code", "sandbox_prepare_timeout")
	}
	if result.Failure == "sandbox_cli_missing" || result.Failure == "sandbox_cli_unavailable" {
		return codexSandboxAvailabilityError(result, "所选执行环境的 Docker 沙箱", "")
	}
	if result.Failure != "" || result.MissingImage {
		return apperr.New(apperr.Conflict, "沙箱镜像准备失败，未创建运行；请检查所选镜像的配方、附带文件和目标执行机器构建日志后明确重试").With("code", "sandbox_prepare_failed")
	}
	// Preparation may take minutes. Revalidate the selected machine and its
	// project grant after that wait, before admitting any Run.
	if id := ec.ExecutionRunnerID; id != "" {
		runner, ok := e.repo.Runner(id)
		if !ok || runner.Status != domain.RunnerStatusOnline || runner.OwnerUserID > 0 && !e.repo.CanUseRunner(runner, ec.ProjectID, ec.ResponsibleUserID) {
			return repo.ErrRunnerProjectDenied
		}
	}
	return codexSandboxAvailabilityError(result, "所选执行环境的 Docker 沙箱", "")
}

func (e *Engine) checkSandboxCodex(ctx context.Context, ec domain.TelemetryContext, probe domain.CodexSandboxProbe) error {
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
			if err != nil || response.Status != 200 || response.Error != "" || json.Unmarshal(response.Payload, &result) != nil {
				result = domain.CodexSandboxResult{}
			}
		}
	} else if e.sandboxes != nil {
		result = e.sandboxes.ProbeDockerCodex(ctx, &probe)
	}
	if ctx.Err() == context.Canceled {
		return ctx.Err()
	}
	return codexSandboxAvailabilityError(result, source, reason)
}

func codexSandboxAvailabilityError(result domain.CodexSandboxResult, source, reason string) error {
	code := "sandbox_cli_unavailable"
	switch {
	case reason != "":
	case result.MissingImage:
		code = "sandbox_image_missing"
		reason = "沙箱镜像未就绪，请先在目标机器准备所选镜像"
	case result.Failure == "sandbox_cli_missing":
		code = result.Failure
		reason = "沙箱内未找到可执行的 Codex CLI，请检查程序和 PATH"
	case result.Failure != "":
		reason = "Codex CLI 无法执行，请检查沙箱内程序、PATH 与执行权限"
	case result.Executable || result.Version != "": // older probes returned only a successful version
		return nil
	default:
		reason = "无法确认 Codex CLI 可执行，请检查执行机器连接、程序与 PATH"
	}
	return apperr.Newf(apperr.Conflict, "Codex 执行环境预检失败：%s。来源为%s；版本号不作为启动条件，实际运行仍校验工具授权与审批协议", reason, source).With("code", code)
}

func (e *Engine) codexPreparationSpec(ctx context.Context, run domain.Run, wanted domain.CodexSandboxProbe) (*domain.RunnerSandboxSpec, error) {
	wanted.OwnerID = 0
	var selected *domain.RunnerSandboxSpec
	root := run.WorkflowSnapshot.SandboxSnapshot
	if root == nil {
		return nil, nil
	}
	err := e.walkWorkflowGraph(run.WorkflowSnapshot, run.ExecutionContext.ProjectID, e.storedGraph(), func(wf domain.WorkflowDefinition, node domain.WorkflowNode) error {
		if node.Type != "agent" {
			return nil
		}
		spec := root
		if wf.ID != run.WorkflowID {
			var profile domain.SandboxProfile
			var err error
			if wf.AutoSelectSandbox {
				ec := run.ExecutionContext
				profile, _, err = e.selectSOPSandbox(ctx, wf, &ec, run.RepositoryContexts(), "", root.Profile.ID, true)
				if err != nil {
					return err
				}
			} else {
				var ok bool
				profile, ok = e.repo.WorkflowSandbox(defaultWorkflowSandboxProfile(wf).SandboxProfileID)
				if !ok {
					return fmt.Errorf("sandbox unavailable")
				}
			}
			spec = domain.RunnerSandbox(profile)
		}
		if spec.Profile.Driver == domain.SandboxDriverDocker && reflect.DeepEqual(runtime.CodexProbeFor(spec), wanted) {
			selected = &domain.RunnerSandboxSpec{Profile: domain.SandboxProfile{ID: spec.Profile.ID, Driver: domain.SandboxDriverDocker}, Dockerfile: spec.Dockerfile}
			if wanted.Path != nil {
				selected.Profile.Environment = map[string]string{"PATH": *wanted.Path}
			}
		}
		return nil
	})
	return selected, err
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
