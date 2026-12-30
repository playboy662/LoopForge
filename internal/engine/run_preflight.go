package engine

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/gitwork"
	"agentflow/internal/locale"
	"agentflow/internal/repo"
	"agentflow/internal/runtime"
)

type SOPRunPreflight struct {
	WorkflowID         string                         `json:"workflowId"`
	ResponsibleUser    string                         `json:"responsibleUser,omitempty"`
	Steps              []SOPPreflightStep             `json:"steps,omitempty"`
	Edges              []SOPPreflightEdge             `json:"edges,omitempty"`
	Target             string                         `json:"target,omitempty"`
	Machine            string                         `json:"machine,omitempty"`
	Sandbox            string                         `json:"sandbox,omitempty"`
	AutoSandbox        bool                           `json:"autoSandbox,omitempty"`
	Executors          []SOPExecutorRequirement       `json:"executors,omitempty"`
	RepositoryBranches []SOPPreflightRepositoryBranch `json:"repositoryBranches,omitempty"`
	Repositories       []string                       `json:"repositories"`
	RequirementChecks  []SOPRequirementCheck          `json:"requirementChecks,omitempty"`
	Warnings           []string                       `json:"warnings,omitempty"`
	Blocker            string                         `json:"blocker,omitempty"`
}

type SOPPreflightRepositoryBranch struct {
	Name          string `json:"name"`
	StartBranch   string `json:"startBranch"`
	TargetBranch  string `json:"targetBranch"`
	Continue      bool   `json:"continue,omitempty"`
	ReuseCheckout bool   `json:"reuseCheckout,omitempty"`
}

// DescribeSOPRepositoryBranch reports the checkout starting point and the
// independent MR target. A shared checkout can appear after preflight.
func DescribeSOPRepositoryBranch(repository domain.RepositoryContext, reuseWorkspace bool, lang locale.Language) SOPPreflightRepositoryBranch {
	base := repositoryBaseBranch(repository)
	return SOPPreflightRepositoryBranch{
		Name:          cmp.Or(repository.Name, repository.RepositoryID, lang.Text("代码仓库", "Repository")),
		StartBranch:   cmp.Or(repository.WorkBranch, base),
		TargetBranch:  base,
		Continue:      repository.RequireExistingWorkBranch,
		ReuseCheckout: reuseWorkspace && !repository.RequireExistingWorkBranch && !repository.ExplicitBaseBranch,
	}
}

type SOPPreflightStep struct {
	ID       string                  `json:"id"`
	Name     string                  `json:"name"`
	Type     string                  `json:"type"`
	Role     string                  `json:"role,omitempty"`
	Executor *SOPExecutorRequirement `json:"executor,omitempty"`
}

type SOPPreflightEdge struct {
	Source string `json:"source"`
	Target string `json:"target"`
}

type SOPRequirementCheck struct {
	Key    string `json:"key"`
	NodeID string `json:"nodeId,omitempty"`
	Status string `json:"status"` // configured, missing, pending
}

func (e *Engine) checkSOPBaseBranch(ctx context.Context, userID int64, repository domain.RepositoryContext) error {
	remote := repositoryCheckoutRemote(repository)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ctx, allowed := e.sopRepositoryProbeContext(ctx, userID, repository, remote)
	if !allowed {
		return errors.New("repository host is not authorized")
	}
	return gitwork.CheckRemoteBaseBranch(ctx, remote, repository.BaseBranch)
}

// ValidateSOPBaseBranch distinguishes a confirmed missing branch from a
// repository the platform cannot verify. Only the former blocks dispatch.
func (e *Engine) ValidateSOPBaseBranch(ctx context.Context, userID int64, repository domain.RepositoryContext, lang locale.Language) (string, error) {
	if !repository.ExplicitBaseBranch {
		return "", nil
	}
	branch := DescribeSOPRepositoryBranch(repository, false, lang)
	err := e.checkSOPBaseBranch(ctx, userID, repository)
	if errors.Is(err, gitwork.ErrBaseBranchMissing) {
		message := fmt.Sprintf(lang.Text("仓库 %s 不存在基线分支 %q", "Repository %s has no base branch %q."), branch.Name, branch.StartBranch)
		return "", apperr.New(apperr.Conflict, message).With("code", domain.IssueDispatchBaseBranchMissingCode)
	}
	if err != nil {
		return fmt.Sprintf(lang.Text("平台无法核验仓库 %s 的基线分支 %q，执行机器将检出该分支。", "The platform could not verify the %s base branch %q. The runner will check it out."), branch.Name, branch.StartBranch), nil
	}
	return "", nil
}

func (e *Engine) prepareWorkflowForRun(wf domain.WorkflowDefinition) (domain.WorkflowDefinition, error) {
	if err := domain.ValidateWorkflowRunnerBindings(wf); err != nil {
		return wf, err
	}
	wf = defaultWorkflowSandboxProfile(wf)
	wf, err := configureBaselineAlignCLI(wf)
	if err != nil {
		return wf, err
	}
	wf, err = domain.AttachPreviewBuild(wf)
	if err != nil {
		return wf, err
	}
	return wf, validateWithStore(e.repo, wf)
}

func (e *Engine) bindSOPConversationWorkspace(lang locale.Language, ec *domain.TelemetryContext, repositories []domain.RepositoryContext) (string, error) {
	owner, err := e.sopConversationWorkspace(*ec)
	if err != nil {
		return "", err
	}
	if domain.TerminalRunStatus(owner.Status) || owner.CancelRequested {
		return "", errors.New(lang.Text("对话工作区已结束", "The conversation workspace has already ended."))
	}
	ec.ExecutionRunnerID = e.defaultExecutionRunner(owner)
	if ec.ExecutionRunnerID != "" {
		runner, ok := e.repo.Runner(ec.ExecutionRunnerID)
		if !ok || !runner.SupportsWorkspaceOwnerPreparation() || owner.ExecutionContext.RunnerWorkspaceLayout != domain.RunnerWorkspaceLayoutShared {
			return "", errors.New(lang.Text("原执行机器或工作区不支持共享检出目录，请更新执行机器并重新打开工作区", "The original runner or workspace does not support a shared checkout directory. Update the runner and reopen the workspace."))
		}
		if runner.OwnerUserID > 0 && !e.repo.CanUseRunner(runner, ec.ProjectID, ec.ResponsibleUserID) {
			return "", apperr.New(apperr.Forbidden, repo.ErrRunnerProjectDenied.Error())
		}
		if len(repositories) > 0 && !runner.SupportsConversationSOPWorkspace() {
			return "", fmt.Errorf(lang.Text("复用对话中的仓库检出需要执行机器升级至 %s", "Reusing the conversation repository checkout requires upgrading the runner to %s."), domain.RunnerVersionConversationSOPWorkspace)
		}
	}
	ec.ExecutionPinned = true
	ec.ExecutionPool = ""
	return owner.WorkflowSnapshot.SandboxProfileID, nil
}

// PreflightSOPRun uses a read-only plan to inspect locally verifiable run
// requirements for manual starts and issue dispatches.
func (e *Engine) PreflightSOPRun(ctx context.Context, workflowID string, repositories []domain.RepositoryContext, ec domain.TelemetryContext) (SOPRunPreflight, error) {
	wf, ok := e.repo.Workflow(workflowID)
	if !ok {
		return SOPRunPreflight{WorkflowID: workflowID}, errors.New(locale.FromContext(ctx).Text("LOOP 不存在", "LOOP not found."))
	}
	return e.PreflightSOPDefinition(ctx, wf, repositories, ec)
}

// ValidateWorkflowEnabled rejects starting new runs when the target LOOP or any
// role or nested child LOOP it references is disabled. In-flight runs continue
// from their frozen WorkflowSnapshot and do not call this check on node steps.
func ValidateWorkflowEnabled(st *repo.Store, wf domain.WorkflowDefinition, lang locale.Language) error {
	return ValidateWorkflowEnabledForProject(st, wf, wf.ProjectID, lang)
}

// ValidateWorkflowEnabledForProject resolves shared and template dependencies
// in the consuming project, just as the runtime resolver does.
func ValidateWorkflowEnabledForProject(st *repo.Store, wf domain.WorkflowDefinition, projectID string, lang locale.Language) error {
	if repo.IsProjectTestingStage(wf) && (wf.ProjectID != projectID || wf.Generic || wf.Shared) {
		return apperr.New(apperr.Forbidden, "测试阶段必须使用本项目私有定义")
	}
	if wf.ID == domain.BaselineAlignWorkflowID {
		return nil
	}
	if wf.Disabled {
		return apperr.New(apperr.Conflict, fmt.Sprintf(
			lang.Text("LOOP「%s」已禁用，请先启用或选择其他流程", "LOOP %q is disabled. Enable it or select another LOOP."),
			cmp.Or(strings.TrimSpace(wf.Name), wf.ID),
		))
	}
	return validateWorkflowReferencesEnabled(st, wf, cmp.Or(projectID, wf.ProjectID), lang, map[string]bool{wf.ID: true})
}

func validateWorkflowReferencesEnabled(st *repo.Store, wf domain.WorkflowDefinition, projectID string, lang locale.Language, seen map[string]bool) error {
	if st == nil {
		return nil
	}
	if !wf.AutoSelectSandbox && wf.SandboxProfileID != "" {
		if profile, ok := st.WorkflowSandbox(wf.SandboxProfileID); ok && profile.Disabled {
			return apperr.New(apperr.Conflict, fmt.Sprintf("沙箱 %q 已禁用，请先启用或更换沙箱", profile.ID))
		}
	}
	for _, node := range wf.Nodes {
		if node.ID == domain.PreviewBuildNodeID || node.AgentID == domain.PreviewBuildAgentID {
			continue
		}
		stepName := cmp.Or(strings.TrimSpace(node.Name), node.ID)
		switch node.Type {
		case "agent":
			agentID := strings.TrimSpace(node.AgentID)
			if agentID == "" {
				continue
			}
			role, ok := workflowAgent(st, wf, agentID)
			if !ok {
				if wf.Generic && repo.IsDeliveryStage(wf.ID) || repo.IsProjectTestingStage(wf) {
					return apperr.New(apperr.Conflict, fmt.Sprintf("步骤「%s」缺少阶段内置角色，请检查模板安装", stepName))
				}
				continue
			}
			if role.Disabled {
				return apperr.New(apperr.Conflict, fmt.Sprintf(
					lang.Text("步骤「%s」引用的角色「%s」已禁用，请先启用该角色或更换角色", "Step %q references disabled role %q. Enable or replace the role first."),
					stepName,
					cmp.Or(strings.TrimSpace(role.Name), role.ID),
				))
			}
			if _, err := deliveryStandards(st, wf, &role); err != nil {
				return apperr.New(apperr.Conflict, fmt.Sprintf("步骤「%s」：%v", stepName, err))
			}
			if err := st.ValidateAgentAssetsEnabled(role, domain.AgentDefinition{}, projectID); err != nil {
				return apperr.New(apperr.Conflict, fmt.Sprintf("步骤「%s」引用的%s", stepName, err))
			}
		case "sop":
			childID := strings.TrimSpace(node.SOPWorkflowID)
			if childID == "" {
				continue
			}
			child, ok := st.Workflow(childID)
			if !ok {
				continue
			}
			if child.Disabled {
				return apperr.New(apperr.Conflict, fmt.Sprintf(
					lang.Text("步骤「%s」引用的子 LOOP「%s」已禁用，请先启用该流程或更换子流程", "Step %q references disabled child LOOP %q. Enable or replace it first."),
					stepName,
					cmp.Or(strings.TrimSpace(child.Name), child.ID),
				))
			}
			if !seen[child.ID] {
				seen[child.ID] = true
				if err := validateWorkflowReferencesEnabled(st, child, projectID, lang, seen); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

// PreflightSOPDefinition evaluates a caller-authorized in-memory draft without saving it.
func (e *Engine) PreflightSOPDefinition(ctx context.Context, wf domain.WorkflowDefinition, repositories []domain.RepositoryContext, ec domain.TelemetryContext) (SOPRunPreflight, error) {
	lang := locale.FromContext(ctx)
	out := SOPRunPreflight{WorkflowID: wf.ID}
	if user, ok := e.repo.User(ec.ResponsibleUserID); ok {
		out.ResponsibleUser = cmp.Or(user.ChineseName, user.LoginName)
	}
	e.mu.Lock()
	draining := e.draining
	e.mu.Unlock()
	if draining {
		return out, ErrExecutionDisabled
	}
	if wf.Status == "archived" {
		return out, errors.New(lang.Text("该 LOOP 已归档，请先恢复或选择其他流程", "This LOOP is archived. Restore it or select another LOOP."))
	}
	repositories = slices.Clone(repositories)
	if _, err := e.deliveryInputs(&wf, repositories, ec); err != nil {
		return out, err
	}
	if err := e.resolveDelivery(&wf, repositories, ec); err != nil {
		return out, err
	}
	if err := ValidateWorkflowEnabledForProject(e.repo, wf, ec.ProjectID, lang); err != nil {
		return out, err
	}
	if len(wf.Nodes) == 0 {
		return out, errors.New(lang.Text("LOOP 还没有步骤，请先在画布上添加步骤", "This LOOP has no steps. Add a step in the designer first."))
	}
	if wf.Generic && strings.TrimSpace(ec.ProjectID) == "" {
		return out, errors.New(lang.Text("直接运行通用模板需要先选择项目", "Select a project to run a built-in template."))
	}
	if wf.AutoSelectSandbox && !wf.Shared && !wf.Generic && wf.ProjectID != "" {
		if ec.ProjectID == "" {
			ec.ProjectID = wf.ProjectID
		}
		if ec.ProjectID != wf.ProjectID {
			return out, errors.New(lang.Text("只能在当前项目运行其私有 LOOP", "Run this private LOOP in its own project."))
		}
	}
	wf, err := e.prepareWorkflowForRun(wf)
	if err != nil {
		return out, err
	}
	nestedProject := strings.TrimSpace(ec.ProjectID)
	if nestedProject == "" {
		nestedProject = strings.TrimSpace(wf.ProjectID)
	}
	if ec.SharedScheduleID == "" {
		if err := e.validateNestedLOOPVisibility(wf, nestedProject); err != nil {
			return out, err
		}
	}
	wf = wf.LocalizedTemplate(lang)
	for _, node := range wf.Nodes {
		out.Steps = append(out.Steps, SOPPreflightStep{ID: node.ID, Name: node.Name, Type: node.Type})
	}
	for _, edge := range wf.Edges {
		out.Edges = append(out.Edges, SOPPreflightEdge{Source: edge.Source, Target: edge.Target})
	}
	repositories = normalizeRepositories(repositories)
	out.Repositories = make([]string, 0, len(repositories))
	for _, repository := range repositories {
		branch := DescribeSOPRepositoryBranch(repository, ec.WorkspaceRunID != "", lang)
		out.Repositories = append(out.Repositories, branch.Name)
		if ec.IssueID == "" {
			continue
		}
		out.RepositoryBranches = append(out.RepositoryBranches, branch)
		warning, err := e.ValidateSOPBaseBranch(ctx, ec.ResponsibleUserID, repository, lang)
		if err != nil {
			return out, err
		}
		if warning != "" {
			out.Warnings = append(out.Warnings, warning)
		}
	}
	if len(repositories) == 0 {
		unconditional := unconditionalSOPSteps(wf)
		for _, node := range wf.Nodes {
			if node.Type != "approval" && normalizeExecutionScope(node.ExecutionScope) == domain.ExecutionScopeRepositories {
				name := cmp.Or(node.Name, node.ID)
				if unconditional[node.ID] {
					return out, fmt.Errorf(lang.Text("步骤「%s」按仓库执行，请先绑定代码仓库", "Step %q runs per repository. Link a repository first."), name)
				}
				out.Warnings = append(out.Warnings, fmt.Sprintf(lang.Text("如运行到步骤「%s」，需要绑定代码仓库。", "Step %q requires a linked repository if it runs."), name))
			}
		}
	}
	var workspaceSandboxID string
	if ec.WorkspaceRunID != "" {
		workspaceSandboxID, err = e.bindSOPConversationWorkspace(lang, &ec, repositories)
		if err != nil {
			return out, err
		}
	}
	if err := e.applyWorkflowRunnerBinding(wf, &ec); err != nil {
		return out, err
	}
	autoAssign := e.selectSOPExecutionTarget(&ec, true)
	if _, err := e.ResolveRunProjectCredentialEnv(ctx, domain.Run{WorkflowSnapshot: wf, ExecutionContext: ec}); err != nil {
		return out, err
	}
	var profile domain.SandboxProfile
	var candidates []autoAssignCandidate
	switch {
	case autoAssign:
		out.Target = "automatic"
		candidates, profile, _, err = e.prepareAutoAssign(ctx, wf, ec, repositories, "", true)
	case wf.AutoSelectSandbox:
		profile, _, err = e.selectSOPSandbox(ctx, wf, &ec, repositories, "", workspaceSandboxID, true)
	default:
		var found bool
		if profile, found = e.repo.WorkflowSandbox(wf.SandboxProfileID); !found {
			err = fmt.Errorf(lang.Text("沙箱 %q 已不可用，请在流程设置中选择可用沙箱", "Sandbox %q is unavailable. Select an available sandbox in the LOOP settings."), wf.SandboxProfileID)
		}
	}
	if err != nil {
		return out, err
	}
	out.AutoSandbox = wf.AutoSelectSandbox
	out.Sandbox = cmp.Or(profile.Name, profile.ID)
	if profile.ID == repo.GenericDockerSandboxID {
		out.Sandbox = lang.Message(out.Sandbox)
	}
	if _, err := resolveSandbox(profile); err != nil {
		return out, err
	}
	if autoAssign {
		out.Machine = cmp.Or(candidates[0].runner.Name, candidates[0].runner.ID, lang.Text("平台服务端", "Platform server"))
		ec = candidates[0].bind(ec)
	} else if ec.ExecutionPool == domain.ExecutionModeCloud {
		out.Target = "cloud_pool"
		if ec.ExecutionRunnerID == "" {
			out.Warnings = append(out.Warnings, lang.Text("平台执行机器池暂无在线机器，运行可能需要等待机器上线。", "The platform runner pool has no online machines. Runs may wait for a machine to come online."))
		} else if machine, found := e.repo.Runner(ec.ExecutionRunnerID); found {
			out.Machine = cmp.Or(machine.Name, machine.ID)
		}
	} else if ec.ExecutionRunnerID != "" {
		runner, found := e.repo.Runner(ec.ExecutionRunnerID)
		if found {
			out.Target, out.Machine = "runner", cmp.Or(runner.Name, runner.ID)
		}
		if !found || runner.Status != domain.RunnerStatusOnline {
			return out, errors.New(lang.Text("所选执行机器当前离线，请上线后重试或切换执行机器", "The selected runner is offline. Start it before retrying or select another runner."))
		}
		if profile.Driver != domain.SandboxDriverDocker && !runner.SupportsNativeSandbox(profile.Driver) {
			return out, fmt.Errorf(lang.Text("所选执行机器不支持沙箱「%s」", "The selected runner does not support sandbox %q."), out.Sandbox)
		}
	} else {
		out.Target = "cloud"
		if e.executes() && profile.Driver == domain.SandboxDriverDocker && !runtime.DockerReady() {
			return out, errors.New(lang.Text("平台当前无法连接 Docker，请修复执行环境或选择其他沙箱", "The platform cannot connect to Docker. Repair the execution environment or select another sandbox."))
		}
		if e.executes() && profile.Driver != domain.SandboxDriverDocker && !runtime.NativeSandboxAvailable(profile.Driver) {
			return out, fmt.Errorf(lang.Text("平台当前不支持沙箱「%s」", "The platform does not support sandbox %q."), out.Sandbox)
		}
	}
	if err := e.requireRunnerSandboxVersion(ec.ExecutionRunnerID, profile); err != nil {
		return out, err
	}
	if err := e.requireProjectCredentialRunner(wf, ec.ExecutionRunnerID); err != nil {
		return out, err
	}
	if err := e.requireRunnerRepositoryCapabilities(ec.ExecutionRunnerID, repositories); err != nil {
		return out, err
	}
	if err := e.requireRunnerExecutors(wf, ec); err != nil {
		return out, err
	}
	wf.ExecutorDefaults, out.Executors, err = e.planSOPExecutorSteps(wf, ec, true, out.Steps, lang)
	if err != nil {
		return out, err
	}
	for _, executor := range out.Executors {
		if !executor.Configured {
			if repo.IsFullDelivery(wf) || repo.IsDeliveryStage(wf.ID) || repo.IsProjectTestingStage(wf) {
				return out, errSOPExecutorUnconfigured
			}
			name := cmp.Or(executor.Name, executor.Kind, lang.Text("责任人的默认执行器", "the responsible user's default executor"))
			out.Warnings = append(out.Warnings, fmt.Sprintf(lang.Text("执行器「%s」在当前环境不可用。运行到对应步骤时会失败，可配置后重试。", "Executor %q is unavailable in this environment. Configure it before running the affected step."), name))
		}
	}
	if err := e.preflightGitDelivery(ctx, wf, ec, repositories); err != nil {
		return out, err
	}
	gitTokenStatus := "pending"
	checkedHTTPS, missingHTTPS := 0, false
	var configuredHTTP map[string]string
	if len(repositories) > 0 {
		configuredHTTP = e.repo.GitHTTPWorkspaceHosts(ec.ResponsibleUserID)
	}
	for _, repository := range repositories {
		name := cmp.Or(repository.Name, repository.RepositoryID, lang.Text("代码仓库", "Repository"))
		remote := repositoryCheckoutRemote(repository)
		if (repo.IsFullDelivery(wf) || wf.ID == repo.DeliveryAcceptanceID) && !repository.ReadOnly && !repository.AlignOnly && managedDelivery(wf) && (deliveryRemoteProject(repository) == "" || e.FindBranchMRsInto == nil) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("仓库「%s」没有可核验的合并请求服务，交付将被阻止。", name))
		} else if !managedDelivery(wf) && repo.IsFullDelivery(wf) && !repository.ReadOnly && !repository.AlignOnly && (repository.GongfengProjectID == "" || e.FindBranchMRsInto == nil) {
			out.Warnings = append(out.Warnings, fmt.Sprintf("仓库「%s」无法自动核验合并请求，验收后需要人工确认；无法验证目标分支包含受测提交时将阻塞交付。", name))
		}
		if remote == "" {
			continue
		}
		if gitwork.UsesSSH(withRepositoryGit(ctx, repository)) {
			if key := e.repo.GitSSHKeysForRemotes(ec.ResponsibleUserID, []string{remote})[remote]; strings.TrimSpace(key) == "" {
				out.Warnings = append(out.Warnings, fmt.Sprintf(lang.Text("仓库「%s」未找到匹配的个人 SSH 密钥，请核对检出权限。", "Repository %q has no matching personal SSH key. Check the checkout credentials."), name))
			}
		} else if endpoint, ok := gitwork.GitHTTPRemoteEndpoint(remote); ok {
			checkedHTTPS++
			if _, configured := configuredHTTP[endpoint.Scope()]; !configured {
				missingHTTPS = true
				out.Warnings = append(out.Warnings, fmt.Sprintf(lang.Text("仓库「%s」未配置匹配主机的 Git 令牌。公开仓库可能可以读取，私有仓库检出和推送需要凭据。", "Repository %q has no Git token for its host. Public repositories may allow reads. Checking out or pushing to a private repository requires credentials."), name))
			}
		}
	}
	if missingHTTPS {
		gitTokenStatus = "missing"
	} else if checkedHTTPS > 0 && checkedHTTPS == len(repositories) {
		gitTokenStatus = "configured"
	}
	if !autoAssign {
		if err := e.preflightCodex(ctx, wf, domain.RunnerSandbox(profile), ec, repositories); err != nil {
			return out, err
		}
	}
	out.RequirementChecks = e.preflightSOPRequirements(wf, ec, gitTokenStatus)
	return out, nil
}

func (e *Engine) preflightSOPRequirements(wf domain.WorkflowDefinition, ec domain.TelemetryContext, gitTokenStatus string) []SOPRequirementCheck {
	nodes := nodesByID(wf)
	checks := make([]SOPRequirementCheck, 0, len(wf.Requirements))
	for _, requirement := range wf.Requirements {
		check := SOPRequirementCheck{Key: requirement.Key, NodeID: requirement.NodeID, Status: "pending"}
		switch check.Key {
		case repo.RequirementGongfengGitToken:
			check.Status = gitTokenStatus
		case repo.RequirementGongfengMCP, repo.RequirementTAPDMCP:
			agent, ok := workflowAgent(e.repo, wf, nodes[check.NodeID].AgentID)
			if ok {
				check.Status = "missing"
				for _, id := range agent.MCPServers {
					server, found := e.repo.MCPServer(id)
					if found {
						found = roleMCPServerVisible(server, ec.ProjectID, ec.ResponsibleUserID)
					} else {
						server, found = e.repo.ProjectMarketMCP(id, ec.ProjectID)
					}
					identity := strings.ToLower(strings.Join([]string{id, server.Name, server.MarketID, server.URL}, " "))
					alias := strings.TrimSuffix(check.Key, "-mcp")
					if found && !server.Disabled && (strings.Contains(identity, alias) || (alias == "gongfeng" && strings.Contains(identity, "工蜂"))) {
						check.Status = "configured"
						break
					}
				}
			}
		}
		checks = append(checks, check)
	}
	return checks
}

// A step is unconditional when successful upstream steps always select the
// inputs its join rule needs. Runtime failures and approvals are checked separately.
func unconditionalSOPSteps(wf domain.WorkflowDefinition) map[string]bool {
	nodes := nodesByID(wf)
	incoming := make(map[string][]domain.WorkflowEdge, len(nodes))
	for _, edge := range wf.Edges {
		incoming[edge.Target] = append(incoming[edge.Target], edge)
	}
	cache := make(map[string]bool, len(nodes))
	var reaches func(string) bool
	reaches = func(id string) bool {
		if result, checked := cache[id]; checked {
			return result
		}
		edges := incoming[id]
		matched := 0
		for _, edge := range edges {
			if edge.Condition == nil && nodes[edge.Source].DefaultTarget != id && reaches(edge.Source) {
				matched++
			}
		}
		result := matched == len(edges) || (matched > 0 && nodes[id].JoinRule == "none_failed_min_one_success")
		cache[id] = result
		return result
	}
	for _, node := range wf.Nodes {
		reaches(node.ID)
	}
	return cache
}

// Resolve the same private QA definition for preflight and admission. Never
// create project assets from a read, or mark a generic run as project-owned.
func (e *Engine) resolveDelivery(wf *domain.WorkflowDefinition, repos []domain.RepositoryContext, ec domain.TelemetryContext) error {
	if !repo.IsFullDelivery(*wf) {
		return nil
	}
	pid := cmp.Or(ec.ProjectID, wf.ProjectID)
	project, ok := e.repo.Project(pid)
	if !ok || wf.ProjectID != "" && wf.ProjectID != pid {
		return errors.New("完整交付需要当前项目的流程")
	}
	issue, ok := e.repo.Issue(ec.IssueID)
	if !ok || issue.ProjectID != pid || ec.Purpose != "" || ec.SharedScheduleID != "" {
		return errors.New("完整交付包含缺陷登记，请从本项目的实际需求发起")
	}
	if owner, ok := e.repo.User(project.OwnerID); !ok || owner.Disabled() {
		return errors.New("完整交付需要可用的项目 Owner 进行最终验收")
	}
	writable := false
	for _, rc := range repos {
		r, ok := e.repo.Repository(rc.RepositoryID)
		if !ok || r.ProjectID != pid {
			return errors.New("完整交付只能使用本项目已绑定的仓库")
		}
		if !rc.ReadOnly && !rc.AlignOnly {
			if strings.TrimSpace(r.CloneURL) == "" && strings.TrimSpace(r.LocalPath) == "" {
				return errors.New("完整交付需要可检出的 Git 仓库地址")
			}
			writable = true
		}
	}
	if !writable {
		return errors.New("完整交付至少需要一个本项目可写仓库")
	}
	wf.Nodes = slices.Clone(wf.Nodes)
	for i, n := range wf.Nodes {
		if n.Type != "sop" {
			continue
		}
		id := n.SOPWorkflowID
		if id == repo.DeliveryTestingTemplateID && wf.Generic {
			if qa, ok := e.repo.GenericWorkflowByID(id); !ok || qa.Disabled || qa.Status != "published" {
				return errors.New("04 测试与缺陷未安装、未发布或已禁用")
			}
			id = repo.DeliveryTestingID(pid)
			wf.Nodes[i].SOPWorkflowID = id
		}
		stage, found := e.repo.Workflow(id)
		if !found || stage.Disabled || stage.Status != "published" {
			return fmt.Errorf("阶段「%s」不可用，请先在项目中绑定或复制 00 完整交付，并检查阶段是否已发布并启用", n.Name)
		}
		if managedDelivery(*wf) && !managedDelivery(stage) {
			return fmt.Errorf("阶段「%s」尚未升级到已确认文件交接版本", n.Name)
		}
		if id == repo.DeliveryTestingID(pid) {
			if !repo.IsProjectTestingStage(stage) || stage.ProjectID != pid || stage.Generic || stage.Shared {
				return errors.New("缺陷登记需要当前项目的私有测试阶段")
			}
		} else if repo.IsDeliveryStage(id) && (!stage.Generic || stage.ID != id) {
			return errors.New("内置阶段缺失，请检查完整交付模板")
		}
		if _, err := e.prepareWorkflowForRun(stage); err != nil {
			return fmt.Errorf("阶段「%s」：%w", n.Name, err)
		}
	}
	return nil
}
