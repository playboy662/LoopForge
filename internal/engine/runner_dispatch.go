package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/preview"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

// CLI Runner dispatch (cli-connect.md). A role (AgentDefinition) bound to a
// runner machine executes its Agent nodes there: the fully compiled task book
// and asset bundle are queued as a durable RunnerTask, the runner machine
// runs its local Agent CLI in the Run's shared workspace, and declared artifact
// files are uploaded back so verification and handoff keep working on the
// control plane. Verification gates execute on the same machine and
// workspace (terminal tasks), which is also the path for future sandbox-side
// operations (docker/seatbelt/bwrap on the runner).

// SetRunnerDispatchNotify wires the long-poll wakeup so a freshly queued task
// reaches an idle runner immediately instead of on the next claim retry.
func (e *Engine) SetRunnerDispatchNotify(fn func(provider string)) {
	e.mu.Lock()
	e.runnerDispatchNotify = fn
	e.mu.Unlock()
}

func (e *Engine) notifyRunnerDispatch(provider string) {
	e.mu.Lock()
	fn := e.runnerDispatchNotify
	e.mu.Unlock()
	if fn != nil {
		fn(provider)
	}
}

// SetRunnerControlNotify wires the low-latency runner WebSocket control path.
// A missing/disconnected listener is harmless because desired_state is durable
// and is also returned by lease renewal.
func (e *Engine) SetRunnerControlNotify(fn func(runnerID, taskID, desiredState string)) {
	e.mu.Lock()
	e.runnerControlNotify = fn
	e.mu.Unlock()
}

func (e *Engine) notifyRunnerControl(runnerID, taskID, desiredState string) {
	e.mu.Lock()
	fn := e.runnerControlNotify
	e.mu.Unlock()
	if fn != nil && strings.TrimSpace(runnerID) != "" {
		fn(runnerID, taskID, desiredState)
	}
}

func (e *Engine) cancelRunnerTasksForRun(runID string) error {
	ids, err := e.repo.CancelRunnerTasksForRun(runID, time.Now().UTC())
	if err != nil {
		return err
	}
	for _, id := range ids {
		e.NotifyRunnerTaskChanged(id)
		if task, ok := e.repo.RunnerTask(id); ok {
			e.notifyRunnerControl(task.LeaseOwner, id, task.DesiredState)
		}
	}
	return nil
}

// runnerWorkspaceRel is the runner-side workspace frozen for a Run. New Runs
// share one checkout across scripts, Agents, and gates. Runs created before
// that layout was introduced keep their per-node path so an in-place retry
// continues from the directory where it originally failed.
func runnerWorkspaceRel(run domain.Run, nodeID string) string {
	if run.ExecutionContext.RunnerWorkspaceLayout == domain.RunnerWorkspaceLayoutShared {
		// A child LOOP shares the checkout of the run owning its workspace.
		return filepath.ToSlash(filepath.Join("runs", safeRunnerPath(workspaceRunID(run)), "workspace"))
	}
	return filepath.ToSlash(filepath.Join("runs", safeRunnerPath(run.ID), safeRunnerPath(nodeID)))
}

// runnerPreviewWorkspaceRel is the directory a preview SourcePath is
// relative to: the shared checkout, or the run root for legacy layouts.
func runnerPreviewWorkspaceRel(run domain.Run) string {
	if run.ExecutionContext.RunnerWorkspaceLayout == domain.RunnerWorkspaceLayoutShared {
		return runnerWorkspaceRel(run, "")
	}
	return runnerRunWorkspaceRel(run.ID)
}

func runnerRunWorkspaceRel(runID string) string {
	return filepath.ToSlash(filepath.Join("runs", safeRunnerPath(runID)))
}

func safeRunnerPath(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return "node"
	}
	var b strings.Builder
	for _, r := range v {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	return b.String()
}

func allowRepositoryPreparationFallback(run domain.Run, node domain.WorkflowNode) bool {
	for _, repository := range run.RepositoryContexts() {
		if repository.ExplicitBaseBranch {
			return false
		}
	}
	return firstRepositoryAgent(run.WorkflowSnapshot, node)
}

// requireRunnerRepositoryCapabilities checks repository transport and branch
// requirements before work is sent to the selected runner.
func (e *Engine) requireRunnerRepositoryCapabilities(runnerID string, repositories []domain.RepositoryContext) error {
	if runnerID == "" || len(repositories) == 0 {
		return nil
	}
	runner, _ := e.repo.Runner(runnerID)
	return runnerRepositoryCapabilityError(runner, repositories)
}

func runnerRepositoryCapabilityError(runner domain.Runner, repositories []domain.RepositoryContext) error {
	for _, repository := range repositories {
		if repository.Provider == domain.RepositoryProviderSSH && !runner.SupportsGitSSH() {
			return fmt.Errorf("Git SSH 仓库需要执行机器升级至 %s 或更新版本，请先更新 Runner", domain.RunnerVersionGitSSH)
		}
		if repository.Provider == domain.RepositoryProviderHTTP && !runner.SupportsGitPlainHTTP() {
			return errors.New(domain.RunnerGitPlainHTTPUpgradeMessage)
		}
		if repository.ExplicitBaseBranch && !runner.SupportsExplicitBaseBranch() {
			return fmt.Errorf("指定仓库基线分支需要执行机器升级至 %s 或更新版本，请先更新 Runner", domain.RunnerVersionExplicitBaseBranch)
		}
		if repository.CreateNewWorkBranch {
			if !runner.SupportsCreateNewWorkBranch() {
				return fmt.Errorf("按指定名字新建分支需要执行机器升级至 %s 或更新版本，请先更新 Runner", domain.RunnerVersionCreateNewWorkBranch)
			}
			continue
		}
		if !repository.RequireExistingWorkBranch {
			continue
		}
		if !runner.SupportsExistingWorkBranch() {
			return fmt.Errorf("继续已有分支需要执行机器升级至 %s 或更新版本，请先更新 Runner", domain.RunnerVersionExistingWorkBranch)
		}
	}
	return nil
}

func (e *Engine) requireRunnerSandboxVersion(runnerID string, profile domain.SandboxProfile) error {
	if runnerID == "" || !profile.Privileged && !profile.HasCPUMemoryLimits() {
		return nil
	}
	runner, _ := e.repo.Runner(runnerID)
	if profile.HasCPUMemoryLimits() && !runner.SupportsDockerSandboxLimits() {
		return errors.New(domain.RunnerDockerSandboxLimitsUpgradeMessage)
	}
	return runner.ValidatePrivilegedSandboxVersion(profile)
}

func (e *Engine) runnerSandboxSpec(run domain.Run) (*domain.RunnerSandboxSpec, error) {
	runnerID := e.defaultExecutionRunner(run)
	if runnerID != "" && run.UsesConversationWorkspace() && len(run.RepositoryContexts()) > 0 {
		runner, ok := e.repo.Runner(runnerID)
		if !ok || !runner.SupportsConversationSOPWorkspace() {
			return nil, fmt.Errorf("复用对话中的仓库检出需要执行机器升级至 %s", domain.RunnerVersionConversationSOPWorkspace)
		}
	}
	if err := e.requireRunnerRepositoryCapabilities(runnerID, run.RepositoryContexts()); err != nil {
		return nil, err
	}
	profile, resources, err := e.workspaceSandboxProfile(run)
	if err != nil {
		return nil, err
	}
	if err := e.requireRunnerSandboxVersion(runnerID, profile); err != nil {
		return nil, err
	}
	spec := resolvedSandboxSnapshot(profile, resources)
	var codexLoginRelay, gitRelay bool
	if profile.Driver == domain.SandboxDriverDocker && runnerID != "" {
		runner, ok := e.repo.Runner(runnerID)
		codexLoginRelay = ok && sopRunnerAuthMode(run.ExecutionContext, runner, "codex") == domain.RuntimeAuthLocal
		gitRelay = slices.ContainsFunc(run.RepositoryContexts(), func(repository domain.RepositoryContext) bool {
			remote, err := url.Parse(strings.TrimSpace(repository.CloneURL))
			return err == nil && remote.Host != "" && (remote.Scheme == "http" || remote.Scheme == "https")
		})
	}
	requirements, err := workspaceConversationRequirements(e.repo, run.WorkflowSnapshot, codexLoginRelay)
	if err != nil {
		return nil, err
	}
	spec.Requirements = &domain.RunnerSandboxRequirements{
		PrivateHome: requirements.PrivateHome,
		BunFS:       requirements.BunFS,
		// Existing runners use this field to wire Docker access to host relays.
		RunnerLoginRelay: requirements.RunnerLoginRelay || gitRelay,
	}
	for _, state := range requirements.CLIStates {
		spec.Requirements.CLIStates = append(spec.Requirements.CLIStates, domain.RunnerCLIStateRequirement{Directory: state.Directory, Files: append([]string(nil), state.Files...)})
	}
	return spec, nil
}

// dispatchRunnerTask queues one Agent invocation as a RunnerTask targeted at
// the responsible user's default execution machine, and waits for its
// terminal state. Each runtime selects local CLI login or the responsible
// user's saved provider credential; only the latter is placed in the
// task-scoped invocation. The run's repository travels with the task so the
// sandbox/workspace is created on that machine.
func (e *Engine) dispatchRunnerTask(ctx context.Context, runnerID string, run domain.Run, generation int, node domain.WorkflowNode, sb *runEnvironment, workspace string, ex domain.ExecutorDefinition, agent domain.AgentDefinition, assets domain.AgentAssetBundle, prompt, invocationID string, options runtime.InvocationOptions, sink runtime.EventSink) (string, error) {
	if err := e.requireRunnerRepositoryCapabilities(runnerID, run.RepositoryContexts()); err != nil {
		return "", err
	}
	if err := e.requireRunnerProvider(runnerID, ex.Kind); err != nil {
		return "", err
	}
	runner, _ := e.repo.Runner(runnerID)
	authMode := sopRunnerAuthMode(run.ExecutionContext, runner, ex.Kind)
	projectShare := runner.OwnerUserID > 0 && runner.OwnerUserID != run.ExecutionContext.ResponsibleUserID
	if run.ExecutionContext.IsEvolutionReplay() && authMode != domain.RuntimeAuthPersonal {
		return "", errors.New("进化回放只允许个人模型 Key，不能使用执行机器的本机登录凭据")
	}
	if run.ExecutionContext.IsEvolutionReplay() && !runner.SupportsEvolutionReplayDisableBrowser() {
		return "", fmt.Errorf("进化回放需要执行机器升级至 %s 或更新版本以禁用浏览器 MCP", domain.RunnerVersionEvolutionReplay)
	}
	if policy := options.CodexMCPPolicy; policy != nil && (policy.BrowserVerification || len(assets.MCPServers) > 0 || len(policy.Tools) > 0) && !runner.SupportsLoopPreflight() {
		return "", fmt.Errorf("Codex LOOP 的工具审批和凭据隔离需要执行机器升级至 %s 或更新版本", domain.RunnerVersionLoopPreflight)
	}
	resumeSessionID := resolveRunnerResumeSessionID(run, node.ID, options)
	invocation := &domain.RunnerInvocation{
		RunID:                         run.ID,
		NodeID:                        node.ID,
		InvocationID:                  invocationID,
		CodexMCPPolicy:                options.CodexMCPPolicy,
		Language:                      run.ExecutionContext.Language,
		ResumeSessionID:               resumeSessionID,
		Executor:                      ex,
		Agent:                         agent,
		Assets:                        assets,
		Artifacts:                     node.ArtifactOutputs,
		HumanContext:                  run.HumanContext,
		CredentialSource:              authMode,
		GateResultPath:                options.GateResultPath,
		ReviewDraftKind:               options.ReviewDraftKind,
		DisableBrowser:                options.DisableBrowser || run.ExecutionContext.IsEvolutionReplay(),
		RepositoryPreparationFallback: allowRepositoryPreparationFallback(run, node),
	}
	if strings.TrimSpace(options.GateResultPath) != "" {
		invocation.Artifacts = append(invocation.Artifacts, gateResultContract(options.GateResultPath))
	}
	if authMode == domain.RuntimeAuthPersonal {
		switch ex.Kind {
		case "codex":
			if strings.TrimSpace(sb.credentialSnapshot().Codex.APIKey) == "" {
				if projectShare {
					return "", errors.New("项目共享执行机器需要当前责任人的 Codex API Key，请在个人配置中填写")
				}
				return "", errors.New("当前责任人未配置 Codex API Key：请先在个人配置中配置，或将执行机器认证方式切回本机登录")
			}
			invocation.CodexAPIKey = sb.credentialSnapshot().Codex.APIKey
			invocation.CodexBaseURL = sb.credentialSnapshot().Codex.BaseURL
			invocation.CodexContextWindow = options.CodexContextWindow
		case "claude-code":
			if strings.TrimSpace(sb.credentialSnapshot().ClaudeCode.APIKey) == "" {
				if projectShare {
					return "", errors.New("项目共享执行机器需要当前责任人的 Claude Code API Key，请在个人配置中填写")
				}
				return "", errors.New("当前责任人未配置 Claude Code API Key：请先在个人配置中配置，或将执行机器认证方式切回本机登录")
			}
			invocation.ClaudeCodeAPIKey = sb.credentialSnapshot().ClaudeCode.APIKey
			invocation.ClaudeCodeBaseURL = sb.credentialSnapshot().ClaudeCode.BaseURL
		case "codebuddy":
			credential := sb.credentialSnapshot().CodeBuddy
			if strings.TrimSpace(credential.APIKey) == "" {
				return "", errors.New("当前责任人未配置 CodeBuddy API Key：请先在个人配置中配置")
			}
			if err := runner.CheckCodeBuddyEndpoint(credential.InternetEnvironment, credential.BaseURL); err != nil {
				return "", err
			}
			invocation.CodeBuddyAPIKey = credential.APIKey
			invocation.CodeBuddyBaseURL = credential.BaseURL
			invocation.CodeBuddyInternetEnvironment = credential.InternetEnvironment
		default:
			if runtime.IsAgentCLI(ex.Kind) {
				cred := sb.credentialSnapshot().AgentCLI[ex.Kind]
				if strings.TrimSpace(cred.APIKey) == "" {
					return "", fmt.Errorf("当前责任人未配置 %s API Key：请先在个人配置中配置", runtime.AgentCLILabel(ex.Kind))
				}
				invocation.AgentCLIAPIKey = cred.APIKey
				invocation.AgentCLIBaseURL = cred.BaseURL
				invocation.AgentCLIProtocol = cred.Protocol
				invocation.AgentCLIModels = cred.Models
			}
		}
	}
	bindRunnerRepositories(invocation, run, sb.credentialSnapshot().GitUserName, sb.credentialSnapshot().GitUserEmail)
	e.markHTTPDelivery(invocation, run)
	if nr := run.Nodes[node.ID]; domain.IsPreviewBuildNode(node.ID) && nr != nil {
		invocation.RepositoryPreview = run.RepositoryPreviewBuild(nr.Attempt)
	}
	reported := sb.reportedOutputs(node.ID)
	e.setRunnerArtifactInputs(run, node.ID, invocation, reported)
	if reported != nil {
		invocation.Artifacts = nil
		invocation.ReportOutputs = true
		invocation.OutputFiles = artifactOutputFiles(run, node)
		if path := strings.TrimSpace(options.GateResultPath); path != "" {
			invocation.OutputFiles = append(invocation.OutputFiles, path)
		}
		reported.requireFreshOutputs(invocation)
		invocation.RecoverOutputs = invocation.RepositoryPreview == nil && normalizeExecutionScope(node.ExecutionScope) != domain.ExecutionScopeRepositories
	}
	if err := e.bindDeliveryVerification(run, runnerID, invocation); err != nil {
		return "", err
	}
	if options.CodexMCPPolicy == nil {
		invocation.MCPCallServers = e.resolveRunScriptMCPAssets(run).MCPServers
	}
	task := domain.RunnerTask{
		ID:          fmt.Sprintf("rt-%d-%s", time.Now().UnixNano(), safeRunnerPath(node.ID)),
		RunnerID:    runnerID,
		Provider:    ex.Kind,
		Prompt:      prompt,
		Workspace:   workspace,
		Status:      domain.RunnerTaskQueued,
		MaxAttempts: 1, // engine-level retry/loop owns re-invocation policy
		RunID:       run.ID,
		NodeID:      node.ID,
		Invocation:  invocation,
	}
	sandboxSpec, err := e.runnerSandboxSpec(run)
	if err != nil {
		return "", err
	}
	task.ProjectCredentialIDs = run.WorkflowSnapshot.ProjectCredentialIDs
	task.Sandbox = sandboxSpec
	if err := validateRunnerArtifactPayload(run, task); err != nil {
		return "", err
	}
	var resumeDiagnostic string
	final, recovered, err := recoveredRunnerReceipt(ctx, task)
	if err != nil {
		return "", err
	}
	if recovered {
		task.ID = final.ID
	} else {
		if err := e.repo.QueueRunnerTaskAtLease(task, e.instanceID, generation); err != nil {
			return "", err
		}
		e.notifyRunnerDispatch(ex.Kind)
		if sink != nil {
			sink(domain.TelemetryEvent{
				Category: "sandbox", Name: "runner.dispatch", Phase: "start",
				Message:    fmt.Sprintf("任务下发到执行机器 %s（provider=%s task=%s）", runnerID, ex.Kind, task.ID),
				Attributes: map[string]any{"provider": ex.Kind, "runnerId": runnerID, "taskId": task.ID},
			})
		}
		final, err = e.awaitDispatchedRunnerTask(ctx, task, runnerResumeSink(invocation, sink, &resumeDiagnostic))
	}
	if err != nil {
		return "", err
	}
	if invocation.DeliveryVerification != nil && final.Status == domain.RunnerTaskSuccess {
		if final.Outputs == nil || final.Outputs.VerifiedDeliverySHA == "" || final.Outputs.FileBlobs["delivery/results.json"].SHA256 != final.Outputs.VerifiedDeliverySHA {
			return "", errors.New("Runner 未返回本次实测报告或摘要已改变")
		}
	}
	if reported != nil {
		reported.absorb(final.Outputs)
		e.recordWorkspaceFacts(run.ID, final.Outputs)
	}
	switch final.Status {
	case domain.RunnerTaskSuccess:
		if invocation.RepositoryPreview != nil {
			switch {
			case final.Outputs != nil && final.Outputs.RepositoryPreview == domain.PreviewSkipped:
				return final.Result, preview.ErrNoFrontendRepositories
			case final.Outputs == nil || final.Outputs.RepositoryPreview != domain.PreviewReady:
				return final.Result, errors.New("执行机器未返回多仓库预览结果，请更新 Runner 后重试")
			}
		}
		if reported == nil {
			if err := restoreRunnerArtifacts(sb.Workspace(), task.Invocation.Artifacts, final.Artifacts); err != nil {
				return final.Result, fmt.Errorf("restore runner artifacts: %w", err)
			}
		}
		if sink != nil {
			sink(domain.TelemetryEvent{
				Category: "sandbox", Name: "runner.completed", Phase: "finish",
				Message:    fmt.Sprintf("执行机器任务完成（task=%s attempt=%d 产物 %d 个）", final.ID, final.Attempt, len(final.Artifacts)),
				Attributes: map[string]any{"taskId": final.ID, "attempt": final.Attempt, "artifacts": len(final.Artifacts)},
			})
		}
		return final.Result, nil
	case domain.RunnerTaskFailed:
		msg := strings.TrimSpace(final.Error)
		if strings.HasPrefix(msg, domain.RunnerResultReportError+"：") {
			return final.Result, fmt.Errorf("%w：%s", errArtifactTransfer, msg)
		}
		if msg == "" {
			msg = "runner task failed"
		}
		if final.ExitCode != nil {
			msg = fmt.Sprintf("%s (exit %d)", msg, *final.ExitCode)
		}
		return resumeDiagnostic, explainGitAuthFailure(runnerNodeError(final.Outputs, msg), strings.TrimSpace(sb.credentialSnapshot().GitHTTPCredentials["github.com"].Token) != "")
	case domain.RunnerTaskCanceled:
		return "", errors.New("runner task canceled")
	default:
		return "", fmt.Errorf("runner task ended in unexpected state %q", final.Status)
	}
}

// Failed runner tasks can report just an exit status. Their stderr travels
// separately as observations. Retain only the diagnostic for this resume.
func runnerResumeSink(inv *domain.RunnerInvocation, next runtime.EventSink, diagnostic *string) runtime.EventSink {
	if inv.Executor.Kind != runtime.AgentCLIDeepSeek {
		return next
	}
	return dshResumeSink(inv.ResumeSessionID, next, diagnostic)
}

func dshResumeSink(sessionID string, next runtime.EventSink, diagnostic *string) runtime.EventSink {
	if sessionID == "" {
		return next
	}
	return func(event domain.TelemetryEvent) {
		if event.Name == "process.stderr" {
			line := strings.TrimSpace(event.Message)
			if m := missingDSHSession.FindStringSubmatch(line); m != nil && m[0] == line && m[1] == sessionID {
				*diagnostic = line
			}
		}
		if next != nil {
			next(event)
		}
	}
}

func runnerNodeError(outputs *domain.RunnerTaskOutputs, message string) error {
	err := errors.New(message)
	if outputs != nil && outputs.RecoveryState != "" {
		return domain.WithRunRecovery(err, outputs.RecoveryState)
	}
	// Old runners only reported an error string. Classify it before the
	// workflow persists the node outcome.
	legacy := domain.NodeRun{Status: "waiting_approval", Error: message}
	return domain.WithRunRecovery(err, legacy.EffectiveRecoveryState())
}

// resolveRunnerResumeSessionID picks the CLI session a runner-side invocation
// should resume. The engine-level option wins: on the missing-submit recovery
// path it carries the session the engine just observed (nr.SessionID), while
// nr.ResumeSessionID may already have been cleared by telemetry. The node field
// remains the fallback for operator-requested resumes that did not go through
// the engine loop.
func resolveRunnerResumeSessionID(run domain.Run, nodeID string, options runtime.InvocationOptions) string {
	if id := strings.TrimSpace(options.ResumeSessionID); id != "" {
		return id
	}
	if nr := run.Nodes[nodeID]; nr != nil {
		return strings.TrimSpace(nr.ResumeSessionID)
	}
	return ""
}

func bindRunnerRepositories(invocation *domain.RunnerInvocation, run domain.Run, gitUserName, gitUserEmail string) {
	if run.ExecutionContext.IsEvolutionReplay() {
		return
	}
	if invocation == nil {
		return
	}
	if !run.IsWorkspace() {
		invocation.LoopProjectID = run.ExecutionContext.ProjectID
	}
	invocation.GitUserName = strings.TrimSpace(gitUserName)
	invocation.GitUserEmail = strings.TrimSpace(gitUserEmail)
	invocation.GitHTTPUserID = run.ExecutionContext.ResponsibleUserID
	if strings.TrimSpace(run.Repository.CloneURL) != "" && len(run.Repositories) == 0 {
		invocation.Repository = &domain.RunnerRepository{
			RepositoryID:              run.Repository.RepositoryID,
			Name:                      run.Repository.Name,
			CloneURL:                  run.Repository.CloneURL,
			Ref:                       repositoryBaseBranch(run.Repository),
			ExplicitBaseBranch:        run.Repository.ExplicitBaseBranch,
			IntegrateBranch:           strings.TrimSpace(run.Repository.IntegrateBranch),
			WorkBranch:                run.Repository.WorkBranch,
			RequireExistingWorkBranch: run.Repository.RequireExistingWorkBranch,
			CreateNewWorkBranch:       run.Repository.CreateNewWorkBranch,
			ShallowClone:              shouldShallowClone(run.Repository),
			PreserveCheckout:          run.UsesConversationWorkspace(),
			UseSSH:                    run.Repository.Provider == domain.RepositoryProviderSSH || gitwork.IsSSHReference(run.Repository.CloneURL),
		}
	}
	for _, rc := range run.RepositoryContexts() {
		if strings.TrimSpace(rc.CloneURL) == "" {
			continue
		}
		invocation.Repositories = append(invocation.Repositories, domain.RunnerRepository{
			RepositoryID:              rc.RepositoryID,
			Name:                      rc.Name,
			CloneURL:                  rc.CloneURL,
			Ref:                       repositoryBaseBranch(rc),
			ExplicitBaseBranch:        rc.ExplicitBaseBranch,
			IntegrateBranch:           strings.TrimSpace(rc.IntegrateBranch),
			WorkBranch:                rc.WorkBranch,
			RequireExistingWorkBranch: rc.RequireExistingWorkBranch,
			CreateNewWorkBranch:       rc.CreateNewWorkBranch,
			ShallowClone:              shouldShallowClone(rc),
			PreserveCheckout:          run.UsesConversationWorkspace(),
			UseSSH:                    rc.Provider == domain.RepositoryProviderSSH || gitwork.IsSSHReference(rc.CloneURL),
			Dir:                       rc.WorkspaceDir,
		})
	}
	if len(invocation.GitSSHRemotes()) > 0 {
		invocation.GitSSHUserID = run.ExecutionContext.ResponsibleUserID
		if invocation.Repository != nil && invocation.Repository.UseSSH {
			invocation.Repository.GitToken = ""
		}
		for i := range invocation.Repositories {
			if invocation.Repositories[i].UseSSH {
				invocation.Repositories[i].GitToken = ""
			}
		}
	}
}

func shellSingleQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

// dispatchRunnerScript executes a workflow script on the Run's frozen
// execution machine. Repository metadata is included so a script can also be
// the first node; subsequent shared-layout nodes reuse the same checkout and
// its workspace-local Git index flags.
func (e *Engine) dispatchRunnerScript(ctx context.Context, runnerID string, run domain.Run, generation int, nodeID, invocationID, workspace, language, script, artifactDirectory string, artifacts []domain.ArtifactContract, sb *runEnvironment, gitToken, gitUserName, gitUserEmail string, assets domain.AgentAssetBundle, sink runtime.EventSink) (string, error) {
	if err := e.requireRunnerRepositoryCapabilities(runnerID, run.RepositoryContexts()); err != nil {
		return "", err
	}
	if err := e.requireRunnerProvider(runnerID, "terminal"); err != nil {
		return "", err
	}
	command := script
	if strings.EqualFold(strings.TrimSpace(language), "python") {
		command = "python3 -c " + shellSingleQuote(script)
	}
	invocation := &domain.RunnerInvocation{
		RunID: run.ID, NodeID: nodeID, InvocationID: invocationID, Artifacts: artifacts, ArtifactDirectory: artifactDirectory, Assets: assets, MCPCallServers: assets.MCPServers, HumanContext: run.HumanContext}
	bindRunnerRepositories(invocation, run, gitUserName, gitUserEmail)
	e.markHTTPDelivery(invocation, run)
	reported := sb.reportedOutputs(nodeID)
	if reviewNode(run.WorkflowSnapshot, nodeID).ReviewKind != "" && (reported == nil || !reported.transfer) {
		return "", fmt.Errorf("请升级 Runner 后重新收取原件")
	}
	e.setRunnerArtifactInputs(run, nodeID, invocation, reported)
	if reported != nil {
		invocation.Artifacts = nil
		invocation.ArtifactDirectory = ""
		invocation.ReportOutputs = true
		for _, contract := range artifacts {
			if rel, ok := artifactRelPath(artifactDirectory, contract.Path); ok {
				invocation.OutputFiles = append(invocation.OutputFiles, rel)
			}
		}
		reported.requireFreshOutputs(invocation)
		if reviewNode(run.WorkflowSnapshot, nodeID).ReviewKind != "" {
			if err := e.bindReviewRetry(run, nodeID, runnerID, workspace, invocation); err != nil {
				return "", err
			}
		}
		invocation.RecoverOutputs = !managedDelivery(run.WorkflowSnapshot) && strings.TrimSpace(artifactDirectory) == ""
	}
	if err := e.bindDeliveryVerification(run, runnerID, invocation); err != nil {
		return "", err
	}
	task := domain.RunnerTask{
		ID:          fmt.Sprintf("rt-%d-%s-script", time.Now().UnixNano(), safeRunnerPath(nodeID)),
		RunnerID:    runnerID,
		Provider:    "terminal",
		Command:     command,
		Workspace:   workspace,
		Status:      domain.RunnerTaskQueued,
		MaxAttempts: 1,
		RunID:       run.ID,
		NodeID:      nodeID,
		Invocation:  invocation,
	}
	var err error
	task.Sandbox, err = e.runnerSandboxSpec(run)
	if err != nil {
		return "", err
	}
	task.ProjectCredentialIDs = run.WorkflowSnapshot.ProjectCredentialIDs
	if err := validateRunnerArtifactPayload(run, task); err != nil {
		return "", err
	}
	final, recovered, err := recoveredRunnerReceipt(ctx, task)
	if err != nil {
		return "", err
	}
	if recovered {
		task.ID = final.ID
	} else {
		if err := e.repo.QueueRunnerTaskAtLease(task, e.instanceID, generation); err != nil {
			return "", err
		}
		e.notifyRunnerDispatch("terminal")
		if sink != nil {
			sink(domain.TelemetryEvent{
				Category: "sandbox", Name: "runner.dispatch", Phase: "start",
				Message:    fmt.Sprintf("脚本下发到执行机器 %s（task=%s）", runnerID, task.ID),
				Attributes: map[string]any{"provider": "terminal", "runnerId": runnerID, "taskId": task.ID},
			})
		}
		final, err = e.awaitDispatchedRunnerTask(ctx, task, sink)
	}
	if err != nil {
		return "", err
	}
	if reported != nil {
		if v := invocation.DeliveryVerification; v != nil && final.Status == domain.RunnerTaskSuccess && (v.Receipt == "" || final.Outputs == nil || final.Outputs.VerifiedDeliverySHA != v.Receipt) {
			return "", errors.New("验收环境回执不匹配")
		}
		if invocation.ReviewAttempt > 0 && final.Status == domain.RunnerTaskSuccess {
			if err := e.verifyReviewUpload(ctx, task, final, generation); err != nil {
				return "", err
			}
		}
		reported.absorb(final.Outputs)
		e.recordWorkspaceFacts(run.ID, final.Outputs)
	}
	switch final.Status {
	case domain.RunnerTaskSuccess:
		if reported == nil {
			if err := restoreRunnerArtifacts(filepath.Join(sb.Workspace(), filepath.FromSlash(artifactDirectory)), artifacts, final.Artifacts); err != nil {
				return final.Result, fmt.Errorf("restore runner script artifacts: %w", err)
			}
		}
		return final.Result, nil
	case domain.RunnerTaskCanceled:
		return final.Result, errors.New("runner script canceled")
	default:
		message := strings.TrimSpace(final.Error)
		if strings.HasPrefix(message, domain.RunnerResultReportError+"：") {
			return final.Result, fmt.Errorf("%w：%s", errArtifactTransfer, message)
		}
		if message == "" {
			message = strings.TrimSpace(final.Result)
		}
		if message == "" {
			message = "script failed on runner"
		}
		return final.Result, runnerNodeError(final.Outputs, message)
	}
}

func (e *Engine) setRunnerArtifactInputs(run domain.Run, nodeID string, inv *domain.RunnerInvocation, reported *reportedOutputs) {
	if reported != nil {
		inv.ArtifactTransfer = reported.transfer
		inv.Inputs = reported.inputs
		inv.StaleInputs = reported.staleInputs
	}
	if inv.ArtifactTransfer {
		inv.Inputs = append(e.runnerArchivedInputs(run, nodeID), inv.Inputs...)
	} else {
		inv.ArchivedFiles = e.legacyArchivedWorkspaceFiles(run, nodeID)
	}
}

// defaultExecutionRunner resolves the responsible user's default execution
// machine (执行机器). Empty means the cloud mode.
func (e *Engine) defaultExecutionRunner(run domain.Run) string {
	switch run.ExecutionContext.ExecutionMode {
	case domain.ExecutionModeCloud:
		return ""
	case domain.ExecutionModeRunner:
		return strings.TrimSpace(run.ExecutionContext.ExecutionRunnerID)
	}
	if run.ExecutionContext.ExecutionPool == domain.ExecutionPoolProjectAuto {
		return ""
	}
	// Legacy runs predate target snapshots; retain their historical behavior.
	return e.repo.DefaultRunner(run.ExecutionContext.ResponsibleUserID)
}

// validateExecutionReconnect fails a retry before mutating run state when the
// frozen execution target cannot be reached. The actual dispatch repeats the
// same validation to cover a disconnect between this check and execution.
func (e *Engine) validateExecutionReconnect(run domain.Run, nodeID string) error {
	runnerID := e.defaultExecutionRunner(run)
	if runnerID == "" || isPoolRun(run) {
		// A pool run is rebound to another pool runner when its node starts.
		return nil
	}
	if run.ExecutionContext.ExecutionPool == domain.ExecutionPoolProjectAuto {
		if err := e.validateAutoAssignBinding(run); err != nil {
			return err
		}
	}
	runner, ok := e.repo.Runner(runnerID)
	if !ok {
		return fmt.Errorf("无法重连原执行环境：执行机器 %s 不存在", runnerID)
	}
	if runner.Status != domain.RunnerStatusOnline {
		return fmt.Errorf("无法重连原执行环境：执行机器 %s（%s）当前离线", runnerID, runner.Name)
	}
	for _, node := range run.WorkflowSnapshot.Nodes {
		if node.ID != nodeID {
			continue
		}
		if node.Type == "sop" || node.Type == domain.WorkflowNodeDefectIssue {
			// Child LOOP orchestration and defect filing run on the platform.
			return nil
		}
		provider := "terminal"
		if node.Type != "script" && node.Type != "command" && node.Type != "approval" {
			agent, found := workflowAgent(e.repo, run.WorkflowSnapshot, node.AgentID)
			if !found {
				return fmt.Errorf("无法重连原执行环境：agent %s 不存在", node.AgentID)
			}
			executor, err := workflowNodeExecutor(e.repo, run.WorkflowSnapshot, node, agent)
			if errors.Is(err, errSOPExecutorUnconfigured) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("无法重连原执行环境：%w", err)
			}
			provider = executor.Kind
		}
		if !runner.SupportsProvider(provider) {
			return fmt.Errorf("无法重连原执行环境：执行机器 %s 不再提供 %s", runnerID, provider)
		}
		return nil
	}
	return fmt.Errorf("无法重连原执行环境：快照中不存在节点 %s", nodeID)
}

// queueRunnerRunCleanup durably schedules cleanup on the machine that owns
// the frozen runner workspace. Successful runs call it during normal finish;
// explicit deletion also calls it for failed/cancelled runs. The deterministic
// task ID makes those paths idempotent without resetting active/completed work.
func (e *Engine) queueRunnerRunCleanup(run domain.Run) error {
	runnerID := e.defaultExecutionRunner(run)
	if runnerID == "" {
		return nil
	}
	taskID := "rt-cleanup-" + safeRunnerPath(run.ID)
	if existing, ok := e.repo.RunnerTask(taskID); ok {
		switch existing.Status {
		case domain.RunnerTaskQueued, domain.RunnerTaskLeased, domain.RunnerTaskRunning:
			return nil
		}
	}
	if _, ok := e.repo.Runner(runnerID); !ok {
		// Explicit runner uninstall removes every runner workspace before it
		// deregisters the machine. There is no endpoint left to claim a cleanup
		// task afterwards, so consider that lifecycle already settled.
		return nil
	}
	task := domain.RunnerTask{
		ID:          taskID,
		RunnerID:    runnerID,
		Provider:    "terminal",
		Action:      domain.RunnerTaskActionCleanupRun,
		Workspace:   runnerRunWorkspaceRel(run.ID),
		Status:      domain.RunnerTaskQueued,
		MaxAttempts: 3,
		RunID:       run.ID,
		Sandbox:     run.WorkflowSnapshot.SandboxSnapshot,
	}
	if err := e.repo.PutRunnerTask(task); err != nil {
		return err
	}
	e.notifyRunnerDispatch("terminal")
	return nil
}

func (e *Engine) queueRunnerPreviewArchive(run domain.Run, spec domain.RunnerPreviewArchiveSpec) error {
	runnerID := e.defaultExecutionRunner(run)
	if runnerID == "" {
		return fmt.Errorf("preview archive requires the original runner")
	}
	taskID := "rt-preview-archive-" + safeRunnerPath(run.ID)
	if existing, ok := e.repo.RunnerTask(taskID); ok {
		switch existing.Status {
		case domain.RunnerTaskQueued, domain.RunnerTaskLeased, domain.RunnerTaskRunning:
			return nil
		}
		// A finished archive is replaced when the build node succeeds again.
		// The new task carries a fresh upload token for the new bundle.
	}
	if _, ok := e.repo.Runner(runnerID); !ok {
		return fmt.Errorf("preview archive runner %s is unavailable", runnerID)
	}
	if sharesWorkspace(run) && run.ExecutionContext.RunnerWorkspaceLayout == domain.RunnerWorkspaceLayoutShared {
		spec.WorkspaceRunID = safeRunnerPath(workspaceRunID(run))
	}
	task := domain.RunnerTask{
		ID:             taskID,
		RunnerID:       runnerID,
		Provider:       "terminal",
		Action:         domain.RunnerTaskActionArchivePreview,
		Workspace:      runnerPreviewWorkspaceRel(run),
		Status:         domain.RunnerTaskQueued,
		MaxAttempts:    3,
		RunID:          run.ID,
		PreviewArchive: &spec,
	}
	if err := e.repo.PutRunnerTask(task); err != nil {
		return err
	}
	e.notifyRunnerDispatch("terminal")
	return nil
}

// dispatchRunnerCommand runs a terminal command (verification gate) on the
// bound runner machine inside the node's task workspace. The invocation
// carries the same repository git token as a script task: a gate such as
// `git push` otherwise starts with prompts disabled and no credentials.
func (e *Engine) dispatchRunnerCommand(ctx context.Context, runnerID, runID string, generation int, nodeID, workspace, command string, gateSink runtime.EventSink) (string, error) {
	return e.dispatchWorkspaceCommand(ctx, runnerID, runID, generation, nodeID, workspace, command, gateSink, true)
}

// A post-test inspection must observe the checkout as the executor left it.
// Supplying a regular invocation would prepare repositories before the probe.
func (e *Engine) dispatchWorkspaceCommand(ctx context.Context, runnerID, runID string, generation int, nodeID, workspace, command string, gateSink runtime.EventSink, prepare bool) (string, error) {
	task := domain.RunnerTask{
		ID:          fmt.Sprintf("rt-%d-gate", time.Now().UnixNano()),
		RunnerID:    runnerID,
		Provider:    "terminal",
		Command:     command,
		Workspace:   workspace,
		Status:      domain.RunnerTaskQueued,
		MaxAttempts: 1,
		RunID:       runID,
		NodeID:      nodeID,
	}
	if run, ok := e.repo.RunState(runID); ok {
		var err error
		task.Sandbox, err = e.runnerSandboxSpec(run)
		if err != nil {
			return "", err
		}
		if prepare {
			task.Invocation = e.gateCommandInvocation(run, nodeID)
			task.ProjectCredentialIDs = run.WorkflowSnapshot.ProjectCredentialIDs
		} else if managedDelivery(run.WorkflowSnapshot) && nodeID == "mr" && run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID && os.Getenv("LOOPFORGE_APPROVED_GITLAB_TARGET") != "" {
			task.Invocation = &domain.RunnerInvocation{RunID: runID, NodeID: nodeID, LoopProjectID: run.ExecutionContext.ProjectID, ReportOutputs: true, ArtifactTransfer: true}
			if err := e.bindDeliveryVerification(run, runnerID, task.Invocation); err != nil {
				return "", err
			}
		}
	} else if !prepare {
		return "", fmt.Errorf("无法核验运行工作区")
	}
	if ctx.Value(runnerReceiptKey{}) != nil {
		return "", errors.New("unknown outcome: 无法确认门禁命令是否执行，请人工核对")
	}
	if err := e.repo.QueueRunnerTaskAtLease(task, e.instanceID, generation); err != nil {
		return "", err
	}
	e.notifyRunnerDispatch("terminal")
	if gateSink != nil {
		gateSink(domain.TelemetryEvent{Category: "process", Name: "process.started", Phase: "start", Message: "门禁命令下发到执行器：" + command})
	}
	final, err := e.awaitDispatchedRunnerTask(ctx, task, gateSink)
	if err != nil {
		return "", err
	}
	switch final.Status {
	case domain.RunnerTaskSuccess:
		if task.Invocation != nil && task.Invocation.DeliveryVerification != nil && (final.Outputs == nil || final.Outputs.VerifiedDeliverySHA != task.Invocation.DeliveryVerification.Receipt) {
			return "", errors.New("验收服务已失效")
		}
		if gateSink != nil {
			gateSink(domain.TelemetryEvent{Category: "process", Name: "process.finished", Phase: "finish", Message: "门禁在执行器上执行完成"})
		}
		return final.Result, nil
	case domain.RunnerTaskCanceled:
		return "", errors.New("runner task canceled")
	default:
		msg := strings.TrimSpace(final.Error)
		if msg == "" {
			msg = strings.TrimSpace(final.Result)
		}
		if msg == "" {
			msg = "command failed on runner"
		}
		return final.Result, runnerNodeError(final.Outputs, msg)
	}
}

func (e *Engine) markHTTPDelivery(inv *domain.RunnerInvocation, run domain.Run) {
	if run.IsWorkspace() || run.ExecutionContext.IsEvolutionReplay() || len(inv.Repositories) == 0 || !e.requiresGitDelivery(run.WorkflowSnapshot) {
		return
	}
	for i, r := range inv.Repositories {
		if _, ok := gitwork.GitHTTPRemoteEndpoint(r.CloneURL); !ok {
			continue
		}
		for _, rc := range run.RepositoryContexts() {
			if rc.RepositoryID == r.RepositoryID && rc.WorkspaceDir == r.Dir && !rc.ReadOnly && !rc.AlignOnly {
				inv.Repositories[i].RequireHTTPDelivery = true
				break
			}
		}
	}
}

// gateCommandInvocation is the payload a verification command needs on the
// runner. Repository entries supply the responsible user's git token; an
// existing checkout is left in place, and the runner only uses the token to
// authenticate that command.
func (e *Engine) gateCommandInvocation(run domain.Run, nodeID string) *domain.RunnerInvocation {
	assets := e.resolveRunScriptMCPAssets(run)
	invocation := &domain.RunnerInvocation{
		RunID: run.ID, NodeID: nodeID, Assets: assets, MCPCallServers: assets.MCPServers}
	var creds map[string]domain.GitHTTPExecutionCredential
	if e.repo != nil && run.ExecutionContext.ResponsibleUserID > 0 {
		creds = e.repo.GitHTTPCredentialSecrets(context.Background(), run.ExecutionContext.ResponsibleUserID)
	}
	identity := e.resolveGitIdentityForRun(run, creds)
	bindRunnerRepositories(invocation, run, identity.name, identity.email)
	e.markHTTPDelivery(invocation, run)
	return invocation
}

// NotifyRunnerTaskChanged wakes workflow goroutines waiting for a runner task
// transition. The DB remains authoritative; notifications only avoid a query
// per running task per second.
func (e *Engine) NotifyRunnerTaskChanged(taskID string) {
	e.runnerTaskMu.Lock()
	defer e.runnerTaskMu.Unlock()
	for ch := range e.runnerTaskSubs[taskID] {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

func (e *Engine) subscribeRunnerTask(taskID string) (<-chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	e.runnerTaskMu.Lock()
	if e.runnerTaskSubs[taskID] == nil {
		e.runnerTaskSubs[taskID] = map[chan struct{}]struct{}{}
	}
	e.runnerTaskSubs[taskID][ch] = struct{}{}
	e.runnerTaskMu.Unlock()
	return ch, func() {
		e.runnerTaskMu.Lock()
		delete(e.runnerTaskSubs[taskID], ch)
		if len(e.runnerTaskSubs[taskID]) == 0 {
			delete(e.runnerTaskSubs, taskID)
		}
		e.runnerTaskMu.Unlock()
	}
}

var errRunnerExitUnconfirmed = runtime.ErrAgentExitUnconfirmed

func runnerExitError(task domain.RunnerTask) error {
	if !task.ExitUnconfirmed() {
		return nil
	}
	return fmt.Errorf("%w (runner=%s, task=%s)", errRunnerExitUnconfirmed, task.RunnerID, task.ID)
}

// awaitRunnerTask waits on in-process task notifications and polls the durable
// task/event stream when API and worker run in separate processes. Run
// cancellation also flags the remote task.
func (e *Engine) awaitRunnerTask(ctx context.Context, taskID string, sink runtime.EventSink) (domain.RunnerTask, error) {
	// Callers without a sink do not consume events or need protocol details.
	task := domain.RunnerTask{ID: taskID}
	if sink != nil {
		var ok bool
		task, ok = e.repo.RunnerTask(taskID)
		if !ok {
			return domain.RunnerTask{}, fmt.Errorf("runner task %s disappeared", taskID)
		}
	}
	return e.awaitDispatchedRunnerTask(ctx, task, sink)
}

// The provider and invocation protocol are frozen at dispatch. Only keep these
// fields while waiting. Read the full payload once when the task is terminal.
func (e *Engine) awaitDispatchedRunnerTask(ctx context.Context, task domain.RunnerTask, sink runtime.EventSink) (domain.RunnerTask, error) {
	taskID := task.ID
	eventTask := domain.RunnerTask{ID: taskID, Provider: task.Provider}
	if task.Invocation != nil {
		eventTask.Invocation = &domain.RunnerInvocation{Executor: domain.ExecutorDefinition{Protocol: task.Invocation.Executor.Protocol}}
	}
	// Register before the first read and retain the same buffered subscription.
	// Notifications arriving between a DB read and select stay queued.
	changed, unsubscribe := e.subscribeRunnerTask(taskID)
	defer unsubscribe()
	var lastEventSeq int64
	lastStatus := ""
	reportStatus := func(task domain.RunnerTask) {
		if sink == nil || task.Status == lastStatus {
			return
		}
		lastStatus = task.Status
		switch task.Status {
		case domain.RunnerTaskLeased:
			sink(domain.TelemetryEvent{
				Category: "sandbox", Name: "runner.claimed", Phase: "progress",
				Message:  "执行机器已领取任务，正在准备工作区和沙箱",
				Provider: task.Provider,
				Source:   domain.TelemetrySource{Layer: "executor", Adapter: "runner-v1", Provider: task.Provider},
			})
		case domain.RunnerTaskRunning:
			sink(domain.TelemetryEvent{
				Category: "process", Name: "runner.started", Phase: "start",
				Message:  "执行机器已启动任务",
				Provider: task.Provider,
				Source:   domain.TelemetrySource{Layer: "executor", Adapter: "runner-v1", Provider: task.Provider},
			})
		}
	}
	for {
		current, ok := e.repo.RunnerTaskControl(taskID)
		if !ok {
			return domain.RunnerTask{}, fmt.Errorf("runner task %s disappeared", taskID)
		}
		current.Provider = eventTask.Provider
		if sink != nil {
			lastEventSeq = bridgeRunnerEventsToSink(eventTask, e.repo.RunnerTaskEventsAfter(taskID, lastEventSeq), lastEventSeq, sink)
		}
		reportStatus(current)
		switch current.Status {
		case domain.RunnerTaskSuccess, domain.RunnerTaskFailed, domain.RunnerTaskCanceled:
			final, ok := e.repo.RunnerTask(taskID)
			if !ok {
				return domain.RunnerTask{}, fmt.Errorf("runner task %s disappeared", taskID)
			}
			if final.Status != current.Status {
				continue
			}
			e.flushAllObservations()
			return final, runnerExitError(final)
		}
		// Runner events and completion are written through the API process in
		// production, while this await loop belongs to the worker process. Poll
		// the shared durable queue frequently enough to preserve live telemetry;
		// the in-process subscription still provides an immediate fast path.
		fallback := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			fallback.Stop()
			_ = e.repo.CancelRunnerTask(taskID, time.Now().UTC())
			return domain.RunnerTask{}, ctx.Err()
		case <-changed:
		case <-fallback.C:
		}
		fallback.Stop()
	}
}

// bridgeRunnerEventsToSink normalizes durable runner events in the process
// that owns the Run lease. The API process must not mutate a worker-owned Run:
// doing so is rejected by updateRun and previously made remote observability
// silently disappear even though runner_task_events contained the full stream.
func bridgeRunnerEventsToSink(task domain.RunnerTask, events []domain.RunnerTaskEvent, after int64, sink runtime.EventSink) int64 {
	if sink == nil {
		for _, event := range events {
			if event.Seq > after {
				after = event.Seq
			}
		}
		return after
	}
	for _, event := range events {
		if event.Seq <= after {
			continue
		}
		after = event.Seq
		if event.Type == "observation" {
			var observation domain.TelemetryEvent
			if json.Unmarshal([]byte(event.Data), &observation) != nil {
				continue
			}
			observation.Timestamp = event.Ts
			if observation.Source.Layer == "" {
				observation.Source.Layer = "executor"
			}
			if observation.Source.Adapter == "" {
				observation.Source.Adapter = "runner-v1"
			}
			if observation.Source.Provider == "" {
				observation.Source.Provider = task.Provider
			}
			if observation.Provider == "" {
				observation.Provider = task.Provider
			}
			sink(observation)
			continue
		}
		if event.Type != "stdout" && event.Type != "stderr" {
			continue
		}
		// Invocation adapters already normalize stderr. Valid stream-json/jsonl
		// stdout frames are retained only in runner_task_events to avoid a second,
		// noisy copy beside their normalized observations.
		if task.Invocation != nil {
			if event.Type == "stderr" {
				continue
			}
			protocol := strings.ToLower(strings.TrimSpace(task.Invocation.Executor.Protocol))
			if (protocol == "jsonl" || protocol == "stream-json") && json.Valid([]byte(event.Data)) {
				continue
			}
		}
		level := "info"
		if event.Type == "stderr" {
			level = "error"
		}
		sink(domain.TelemetryEvent{
			Timestamp: event.Ts,
			Category:  "process",
			Name:      "process." + event.Type,
			Phase:     "progress",
			Level:     level,
			Message:   event.Data,
			Provider:  task.Provider,
			Source:    domain.TelemetrySource{Layer: "executor", Adapter: "runner-v1", Provider: task.Provider},
		})
	}
	return after
}

// requireRunnerProvider validates that the bound runner is online and has the
// executor's CLI enabled, so a misbound role fails fast with a clear message
// instead of queueing a task nobody can claim.
func (e *Engine) requireRunnerProvider(runnerID, provider string) error {
	runner, ok := e.repo.Runner(strings.TrimSpace(runnerID))
	if !ok {
		return fmt.Errorf("执行器 %s 不存在：请到「个人 → 执行器」页面重新绑定", runnerID)
	}
	if runner.Status != domain.RunnerStatusOnline {
		return fmt.Errorf("执行器 %s（%s）当前离线，无法路由 %s 任务", runnerID, runner.Name, provider)
	}
	if !runner.SupportsProvider(provider) {
		return fmt.Errorf("执行器 %s（%s）未启用 %s CLI：请在执行器页面开启或改用云端 API Key 模式", runnerID, runner.Name, provider)
	}
	return nil
}

// restoreRunnerArtifacts writes artifact content uploaded by the runner into
// the control-plane run sandbox workspace so collectArtifacts, verification
// gates, and downstream handoff keep working unchanged.
func restoreRunnerArtifacts(sandboxWorkspace string, contracts []domain.ArtifactContract, uploaded map[string]string) error {
	if len(contracts) == 0 || len(uploaded) == 0 {
		return nil
	}
	byName := make(map[string]domain.ArtifactContract, len(contracts))
	for _, contract := range contracts {
		byName[contract.Name] = contract
	}
	for name, content := range uploaded {
		contract, ok := byName[name]
		if !ok || strings.TrimSpace(contract.Path) == "" {
			continue
		}
		target := filepath.Join(sandboxWorkspace, filepath.FromSlash(contract.Path))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// A retained package is allowed only for a direct retry of the failed transfer.
// The pack script still reconstructs the envelope from the working originals.
func (e *Engine) bindReviewRetry(run domain.Run, nodeID, runnerID, workspace string, inv *domain.RunnerInvocation) error {
	n := run.Nodes[nodeID]
	rel := reviewPackagePath(run.ID, reviewNode(run.WorkflowSnapshot, nodeID).ReviewKind)
	if n == nil || n.Attempt <= 0 || len(inv.OutputFiles) != 1 || inv.OutputFiles[0] != rel {
		return errors.New("无法确认送审轮次")
	}
	inv.ReviewAttempt, inv.ReviewRework = n.Attempt, n.ReworkCount
	if n.ReviewRetryTask == "" {
		return nil
	}
	prior, ok := e.repo.RunnerTask(n.ReviewRetryTask)
	p := prior.Invocation
	if !ok || prior.ID != n.ReviewRetryTask ||
		prior.RunID != run.ID || prior.NodeID != nodeID || prior.Workspace != workspace || prior.RunnerID != runnerID || prior.Status != domain.RunnerTaskSuccess || prior.Provider != "terminal" ||
		p == nil || !p.ArtifactTransfer || p.RunID != run.ID || p.NodeID != nodeID ||
		p.ReviewAttempt <= 0 || p.ReviewAttempt >= n.Attempt || p.ReviewRework != n.ReworkCount ||
		len(p.OutputFiles) != 1 || p.OutputFiles[0] != rel || prior.Outputs == nil || prior.Outputs.FileErrors[rel] == "" {
		return errors.New("无法核实上一次回传的任务和轮次")
	}
	b := prior.Outputs.ReviewUpload
	if b == nil || b.ID != domain.RunnerOutputBlobID(prior.ID, rel) || len(b.SHA256) != 64 || b.Size <= 0 || b.Size > domain.MaxSOPArtifactBytes {
		return errors.New("缺少上一次回传的完整凭据")
	}
	inv.RetainedOutputSHA256 = map[string]string{rel: b.SHA256}
	return nil
}

// The PUT may have committed even if the runner did not receive the response.
// readReviewBatch checks the stored bytes again before the revision-fenced commit.
func (e *Engine) verifyReviewUpload(ctx context.Context, task, final domain.RunnerTask, generation int) error {
	inv := task.Invocation
	rel := inv.OutputFiles[0]
	out := final.Outputs
	if task.ID != final.ID || task.RunID != final.RunID || task.NodeID != final.NodeID || task.RunnerID != final.RunnerID || final.Workspace != task.Workspace ||
		final.Invocation == nil || final.Invocation.ReviewAttempt != inv.ReviewAttempt || final.Invocation.ReviewRework != inv.ReviewRework || out == nil {
		return errors.New("无法确认送审任务来源")
	}
	if out.ReviewUpload == nil {
		if inv.RetainedOutputSHA256[rel] != "" {
			return errors.New("无法核实送审重试原件")
		}
		return nil
	}
	want := *out.ReviewUpload
	if want.ID != domain.RunnerOutputBlobID(task.ID, rel) || want.Size <= 0 || want.Size > domain.MaxSOPArtifactBytes || len(want.SHA256) != 64 ||
		(inv.RetainedOutputSHA256[rel] != "" && inv.RetainedOutputSHA256[rel] != want.SHA256) {
		return errors.New("送审回包与当前任务不匹配")
	}
	if b, ok := out.FileBlobs[rel]; ok {
		if b != want {
			return errors.New("送审内容与已归档版本冲突")
		}
		return nil
	}
	if out.FileErrors[rel] == "" {
		return errors.New("缺少送审回传结果")
	}
	stored, err := e.repo.ArtifactBlob(ctx, task.RunID, want.ID)
	if err == nil {
		if stored != want {
			return errors.New("送审回执与原件不一致")
		}
		out.FileBlobs = map[string]domain.ArtifactBlob{rel: stored}
		delete(out.FileErrors, rel)
		return nil
	}
	return e.updateRunErr(task.RunID, func(r *domain.Run) {
		n := r.Nodes[task.NodeID]
		if shouldCommitNodeOutcome(*r, n, generation, inv.ReviewAttempt, false) && n.ReworkCount == inv.ReviewRework {
			n.ReviewRetryTask = task.ID
		}
	})
}

// A receipt is scoped to a single interrupted node. Feed it through the
// normal output, artifact and gate checks, never mark the node passed here.
type runnerReceiptKey struct{}
type runnerReceipt struct {
	task     domain.RunnerTask
	consumed atomic.Bool
}

func recoveredRunnerReceipt(ctx context.Context, next domain.RunnerTask) (domain.RunnerTask, bool, error) {
	r, _ := ctx.Value(runnerReceiptKey{}).(*runnerReceipt)
	if r == nil {
		return domain.RunnerTask{}, false, nil
	}
	old := r.task
	a, b := old.Invocation, next.Invocation
	matches := old.RunID == next.RunID && old.NodeID == next.NodeID && old.RunnerID == next.RunnerID && old.Provider == next.Provider && old.Workspace == next.Workspace && old.Command == next.Command && a != nil && b != nil && a.RunID == next.RunID && a.NodeID == next.NodeID
	matches = matches && a.InvocationID != "" && a.InvocationID == b.InvocationID && b.RunID == next.RunID && b.NodeID == next.NodeID
	if !matches || !r.consumed.CompareAndSwap(false, true) {
		return domain.RunnerTask{}, false, errors.New("unknown outcome: 回执与当前调用不一致，停止重派，请人工核对")
	}

	return old, true, nil
}
