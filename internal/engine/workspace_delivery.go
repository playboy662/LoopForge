package engine

import (
	"agentflow/internal/domain"
	"errors"
	"fmt"
	"slices"
	"strings"
)

const workspaceDeliveryMode = "workspace_v1"
const gitDeliveryMode = "git_v1"

func (e *Engine) requireWorkspaceDeliveryRunner(mode, runnerID string) error {
	if mode != workspaceDeliveryMode || runnerID == "" {
		return nil
	}
	runner, ok := e.repo.Runner(runnerID)
	if !ok {
		return errors.New("工作区交付执行机器不存在")
	}
	return workspaceRunnerCapabilityError(mode, runner)
}

func workspaceRunnerCapabilityError(mode string, runner domain.Runner) error {
	if mode == workspaceDeliveryMode && runner.ID != "" && !runner.SupportsArtifactTransfer() {
		return fmt.Errorf("工作区正式交付需要执行机器支持产物传输，请升级至 %s 或更新版本", domain.RunnerVersionArtifactTransfer)
	}
	return nil
}

// BindWorkflowRepositoryMode freezes a server-owned choice. Missing credentials,
// invalid bindings and checkout failures never select workspace delivery.
func (e *Engine) BindWorkflowRepositoryMode(w domain.WorkflowDefinition, repositories []domain.RepositoryContext, ec *domain.TelemetryContext) error {
	if err := domain.ValidateWorkflowRepository(w); err != nil {
		return err
	}
	// A child uses the admitted parent's checkout, including its original
	// branches. Later project/issue edits cannot select a different mode.
	if ec.ParentRunID != "" {
		parent, ok := e.repo.RunProgress(ec.ParentRunID)
		if !ok {
			return errors.New("无法核实父流程交付模式")
		}
		inherited := parent.ExecutionContext.DeliveryMode
		if inherited == "" && w.RepositoryPolicy == "" {
			return nil // Ordinary workflows retain their original admission.
		}
		invocation := reviewNode(parent.WorkflowSnapshot, ec.ParentNodeID)
		state := parent.Nodes[ec.ParentNodeID]
		if parent.ExecutionContext.ProjectID != ec.ProjectID || parent.ExecutionContext.IssueID != ec.IssueID ||
			parent.ExecutionContext.ResponsibleUserID != ec.ResponsibleUserID ||
			ec.WorkspaceRunID != workspaceRunID(parent) || invocation.Type != "sop" || invocation.SOPWorkflowID != w.ID ||
			state == nil || state.Status != "running" || state.Attempt < 1 ||
			!slices.Equal(parent.RepositoryContexts(), repositories) || ec.DeliveryMode != inherited ||
			inherited != gitDeliveryMode && inherited != workspaceDeliveryMode {
			return errors.New("父流程模式、原仓库或分支上下文缺失或发生变化")
		}
		if inherited == workspaceDeliveryMode && (len(repositories) != 0 || w.RepositoryPolicy == "required") ||
			inherited == gitDeliveryMode && (len(repositories) == 0 || w.RepositoryPolicy == "none") {
			return errors.New("子流程仓库策略与父流程已冻结模式冲突")
		}
		ec.DeliveryMode = inherited
		return nil
	}
	if w.RepositoryPolicy == "" {
		return nil
	}
	if ec.ParentNodeID != "" {
		return errors.New("子流程缺少父运行上下文")
	}
	mode := gitDeliveryMode
	if len(normalizeRepositories(repositories)) == 0 {
		p, ok := e.repo.Project(ec.ProjectID)
		if !ok {
			return errors.New("无法核实交付项目")
		}
		bound := strings.TrimSpace(p.DefaultRepositoryID) != ""
		if issue, ok := e.repo.Issue(ec.IssueID); ok {
			if issue.ProjectID != ec.ProjectID {
				return errors.New("交付需求不属于本项目")
			}
			bound = bound || len(issue.EffectiveRepositoryIDs()) != 0
		}
		if bound {
			return errors.New("项目或需求已有仓库绑定，不能降级为无仓工作区交付")
		}
		if w.RepositoryPolicy == "required" {
			return errors.New("此流程要求绑定有效代码仓库")
		}
		mode = workspaceDeliveryMode
	} else if w.RepositoryPolicy == "none" {
		return errors.New("此流程配置为无仓执行，请先明确解除项目和需求的仓库绑定")
	}
	ec.DeliveryMode = mode
	// Report nested policy conflicts before admitting a task or running the
	// parent's preparation step. The normal catalog checks still authorize it.
	return e.walkWorkflowGraph(w, ec.ProjectID, e.storedGraph(), func(child domain.WorkflowDefinition, _ domain.WorkflowNode) error {
		if mode == workspaceDeliveryMode && child.RepositoryPolicy == "required" || mode == gitDeliveryMode && child.RepositoryPolicy == "none" {
			return fmt.Errorf("流程 %s 的仓库策略与主流程选定模式冲突", child.Name)
		}
		return nil
	})
}

func isWorkspaceDelivery(r domain.Run) bool {
	return r.ExecutionContext.DeliveryMode == workspaceDeliveryMode && len(r.RepositoryContexts()) == 0
}

// Select the published node payload. Never rewrite scripts or derive execution
// behavior from template provenance.
func adaptWorkspaceDelivery(w domain.WorkflowDefinition, ec domain.TelemetryContext) (domain.WorkflowDefinition, error) {
	if err := domain.ValidateWorkflowRepository(w); err != nil {
		return w, err
	}
	if ec.DeliveryMode == workspaceDeliveryMode {
		w = domain.WorkspaceWorkflow(w)
	}
	return w, nil
}
