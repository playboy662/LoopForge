package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func deliveryScope(run domain.Run, runnerID string) (domain.DeliveryVerification, error) {
	ec := run.ExecutionContext
	v := domain.DeliveryVerification{Project: ec.ProjectID, Issue: ec.IssueID, Workspace: workspaceRunID(run), Runner: runnerID, Run: run.ID}
	if n := run.Nodes["test"]; n != nil {
		v.Attempt = n.Attempt
	}
	inputs := map[string]string{}

	for _, a := range currentNodeArtifacts(run) {
		if !reviewInputPath(a.Path) || a.Path == "delivery/results.json" || a.Path == "delivery/routing.json" {
			continue
		}
		if a.NodeID != deliveryInputNode || inputs[a.Path] != "" || a.SHA256 != sha256Hex([]byte(a.Content)) {
			return v, errors.New("实测输入不完整或已更改")
		}
		inputs[a.Path] = a.SHA256
		if a.Path == "delivery/development.json" {
			var proof struct {
				Ready    bool
				Versions map[string]string
			}
			if json.Unmarshal([]byte(a.Content), &proof) != nil || !proof.Ready || len(proof.Versions) != 1 {
				return v, errors.New("当前受限实测仅支持一个已构建服务仓库")
			}
			for id, sha := range proof.Versions {
				v.Repository, v.Commit = id, sha
			}
		}
	}
	if err := bindReviewedCriteria(&v, currentNodeArtifacts(run)); err != nil {
		return v, err
	}
	raw, _ := json.Marshal(inputs)
	v.Inputs = sha256Hex(raw)
	if len(v.Cases) == 0 || len(v.Cases) > 30 || v.Repository == "" || len(v.Commit) != 40 || strings.Trim(v.Commit, "0123456789abcdef") != "" || inputs["delivery/build.md"] == "" || inputs["delivery/commits.md"] == "" {
		return v, errors.New("实测缺少审批编号、构建凭据或受测提交")
	}
	return v, nil
}

func readDeliveryEvidence(run domain.Run, runner string, extra []domain.Artifact) (domain.DeliveryEvidence, error) {
	var r domain.DeliveryEvidence
	v, err := deliveryScope(run, runner)
	if err != nil {
		return r, err
	}
	final := run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID
	found := false
	for _, a := range append(currentNodeArtifacts(run), extra...) {
		if a.Path != "delivery/results.json" {
			continue
		}
		if found || a.RepositoryDir != "" || a.SHA256 != sha256Hex([]byte(a.Content)) || len(a.Content) > domain.MaxInlineRunnerArtifactBytes || json.Unmarshal([]byte(a.Content), &r) != nil {
			return r, errors.New("测试回执不完整或不唯一")
		}
		exact, _ := json.Marshal(r)
		if string(exact) != a.Content {
			return r, errors.New("非正式测试回执")
		}
		if final {
			if a.NodeID != deliveryInputNode {
				return r, errors.New("验收仅允许原实测回执")
			}
			v.Run, v.Attempt = r.Verification.Run, r.Verification.Attempt
		} else if a.NodeID != "test" || a.Attempt != v.Attempt {
			return r, errors.New("测试回执轮次错误")
		}
		if runner == "" {
			v.Runner = r.Verification.Runner
		}
		found = true
	}
	if !found {
		return r, errors.New("缺少实测回执")
	}
	return r, r.Validate(v)
}

func (e *Engine) deliveryReceipt(run domain.Run, runner string, extra []domain.Artifact) (domain.DeliveryVerification, error) {
	r, err := readDeliveryEvidence(run, runner, extra)
	v := r.Verification
	if err != nil {
		return v, err
	}
	if run.WorkflowSnapshot.ID == repo.DeliveryAcceptanceID {
		if err := e.currentDeliverySource(run, r); err != nil {
			return v, err
		}
	}
	raw, _ := json.Marshal(r)
	task, ok := e.repo.RunnerTask(r.Task)
	if !ok || task.Provider != "codex" || task.RunID != v.Run || task.NodeID != "test" || task.RunnerID != runner || task.Attempt != 1 || task.Status != domain.RunnerTaskSuccess || task.Invocation == nil || task.Invocation.DeliveryVerification == nil || !v.Matches(*task.Invocation.DeliveryVerification) || task.Outputs == nil || task.Outputs.VerifiedDeliverySHA != sha256Hex(raw) {
		return v, errors.New("缺少同一执行端、同一任务的实测回执")
	}
	v.Receipt = task.Outputs.VerifiedDeliverySHA
	v.TestTask = r.Task
	return v, nil
}

func (e *Engine) bindDeliveryVerification(run domain.Run, runnerID string, inv *domain.RunnerInvocation) error {
	wf := run.WorkflowSnapshot
	if !managedDelivery(wf) {
		return nil
	}
	test := repo.IsProjectTestingStage(wf) && inv.NodeID == "test"
	environment := wf.ID == repo.DeliveryAcceptanceID && (inv.NodeID == "environment" || inv.NodeID == "mr" && inv.Executor.Kind == "")
	if !test && !environment {
		return nil
	}
	runner, ok := e.repo.Runner(runnerID)
	ec := run.ExecutionContext
	if !ok || !runner.SupportsDeliveryEvidence() || runner.OwnerUserID <= 0 || runner.OwnerUserID != ec.ResponsibleUserID || ec.IsEvolutionReplay() || !e.repo.CanUseRunner(runner, ec.ProjectID, ec.ResponsibleUserID) || !inv.ArtifactTransfer {
		return errors.New("实测需要本人有权限的个人执行端 0.13.12 或更新版本")
	}
	if test {
		v, err := deliveryScope(run, runnerID)
		if err != nil {
			return err
		}
		if !v.Matches(v) || inv.Executor.Kind != "codex" || inv.CredentialSource != sopRunnerAuthMode(ec, runner, "codex") || !inv.ValidDeliveryCodexAuth() || inv.CodexMCPPolicy == nil || !inv.CodexMCPPolicy.BrowserVerification || inv.CodexMCPPolicy.ProjectID != v.Project || inv.DisableBrowser {
			return errors.New("请在项目 04 开启浏览器验证并核对本人执行端的 Codex 认证配置")
		}
		inv.DeliveryVerification = &v
	} else {
		v, err := e.deliveryReceipt(run, runnerID, nil)
		if err != nil {
			return err
		}
		inv.DeliveryVerification = &v
	}
	return nil
}

func (e *Engine) mergeDeliveryProject(ctx context.Context, run domain.Run, runner string) (string, error) {
	if len(run.RepositoryContexts()) != 1 {
		return "", errors.New("当前验证要求单仓交付")
	}
	if run.RepositoryContexts()[0].Provider != domain.RepositoryProviderHTTPS {
		return "", nil
	}
	v, err := e.deliveryReceipt(run, runner, nil)
	if err != nil {
		return "", err
	}
	rc := run.RepositoryContexts()[0]
	project, found := e.repo.Project(v.Project)
	gate := run.Nodes["accept"]
	issue, ok := e.repo.Issue(v.Issue)
	actor := int64(0)
	if gate != nil && gate.Status == "succeeded" {
		for _, event := range run.Events {
			if event.NodeID == "accept" && event.Type == "gate.approved" && event.Decision != nil && event.Decision.Attempt == gate.Attempt {
				actor = event.Decision.ActorID
			}
		}
	}
	auth, err := json.Marshal([]string{v.Project, rc.CloneURL, repositoryBaseBranch(rc)})
	if err != nil || os.Getenv("LOOPFORGE_APPROVED_GITLAB_TARGET") != string(auth) || !found || !ok || issue.ProjectID != v.Project || actor <= 0 || actor != project.OwnerID || !project.HasWritableMember(run.ExecutionContext.ResponsibleUserID) || rc.RepositoryID != v.Repository || e.MergeTestedGitLab == nil {
		return "", errors.New("缺少项目 Owner 本轮批准或 GitLab 精确目标授权")
	}
	stored, ok := e.repo.Repository(v.Repository)
	if !ok || stored.ProjectID != v.Project || stored.CloneURL != rc.CloneURL {
		return "", errors.New("GitLab 受测仓库已变化")
	}
	q := domain.BranchMRQuery{ProjectID: v.Project, SourceBranch: writableWorkBranch(rc), TargetBranch: repositoryBaseBranch(rc), RemoteProject: deliveryRemoteProject(rc), ResponsibleUserID: run.ExecutionContext.ResponsibleUserID}
	// Persist the intent before the first external write. Never replay an
	// ambiguous merge after a disconnect, lease takeover or process restart.
	claimed, err := e.updateRunAfterCheck(run.ID, runUpdateOptions{}, func(r domain.Run) (bool, bool, error) {
		n := r.Nodes["mr"]
		if r.Status != "running" || n == nil || n.Status != "running" || n.Attempt != 1 || r.Generation != run.Generation || r.OwnerInstanceID != e.instanceID || !r.LeaseUntil.After(time.Now()) || ctx.Err() != nil {
			return true, false, repo.ErrRunDecisionStale
		}
		for _, ev := range r.Events {
			if ev.NodeID == "mr" && ev.Type == "delivery.merge.requested" {
				return true, false, errors.New("本轮已申请合并，先核对远端回执")
			}
		}
		return false, false, nil
	}, func(r *domain.Run) {
		e.event(r, "mr", "delivery.merge.requested", "已申请合并受测版本 "+v.Commit)
	})
	if err != nil || !claimed {
		return "", errors.New("合并授权不可用或已有记录，禁止重复发送")
	}
	link, err := e.MergeTestedGitLab(ctx, q, v.Commit)
	if err != nil {
		return "", fmt.Errorf("GitLab 合并结果未确认，停止，不补发: %w", err)
	}
	return fmt.Sprintf("平台已核验 GitLab 合并。仅在 delivery/mr-body.md 单独一行记录链接 %s，另列源分支 %s、目标 %s、受测提交 %s。不再创建、合并或推送。", link, q.SourceBranch, q.TargetBranch, v.Commit), nil
}

func bindReviewedCriteria(v *domain.DeliveryVerification, files []domain.Artifact) error {
	return domain.BindReviewedCriteria(v, files)
}

// A valid historic receipt does not authorize a newer failed or replaced test.
// Re-read the actual 04 run and the owning SOP link at each 05 boundary.
func (e *Engine) currentDeliverySource(run domain.Run, receipt domain.DeliveryEvidence) error {
	v := receipt.Verification
	stale := errors.New("实测上游轮次、父流程关联或归档已变化")
	upstream, ok := e.repo.RunState(v.Run)
	ec := upstream.ExecutionContext
	node := upstream.Nodes["test"]
	if !ok || upstream.ID == run.ID || upstream.Status != "succeeded" || !repo.IsProjectTestingStage(upstream.WorkflowSnapshot) || upstream.WorkflowID != repo.DeliveryTestingID(v.Project) || !managedDelivery(upstream.WorkflowSnapshot) || ec.IsEvolutionReplay() || ec.ProjectID != v.Project || ec.IssueID != v.Issue || ec.ParentRunID != run.ExecutionContext.ParentRunID || workspaceRunID(upstream) != v.Workspace || e.defaultExecutionRunner(upstream) != v.Runner || node == nil || node.Status != "succeeded" || node.Attempt != v.Attempt {
		return stale
	}
	if ec.ParentRunID != "" {
		parent, ok := e.repo.RunProgress(ec.ParentRunID)
		step := parent.Nodes[ec.ParentNodeID]
		if !ok || parent.ExecutionContext.ProjectID != v.Project || parent.ExecutionContext.IssueID != v.Issue || workspaceRunID(parent) != v.Workspace || step == nil || step.Status != "succeeded" || step.ChildRunID != upstream.ID || !ancestors(parent.WorkflowSnapshot, run.ExecutionContext.ParentNodeID)[ec.ParentNodeID] {
			return stale
		}
	} else {
		latest, err := e.repo.LatestIssueStage(v.Project, v.Issue, upstream.WorkflowID)
		if err != nil || latest.ID != upstream.ID {
			return stale
		}
	}
	original, err := readDeliveryEvidence(upstream, v.Runner, nil)
	if err != nil || original.Task != receipt.Task || !original.Verification.Matches(v) {
		return stale
	}
	raw, _ := json.Marshal(original)
	received, _ := json.Marshal(receipt)
	if !bytes.Equal(raw, received) {
		return stale
	}
	return nil
}
