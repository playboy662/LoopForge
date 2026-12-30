package httpapi

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

func dispatchInput(req dispatchRequest, workflowID string) *domain.IssueDispatchInput {
	// This recovery protocol preserves ordinary manual issue starts only.
	// A schedule, workspace or IM origin has extra execution semantics.
	if req.ScheduleJobID != "" || req.WorkspaceRunID != "" || req.ChatOrigin != nil ||
		(req.TriggerOrigin != "" && req.TriggerOrigin != "manual" && req.TriggerOrigin != "manual_run") {
		return nil
	}
	return &domain.IssueDispatchInput{WorkflowID: workflowID, Clarification: req.Clarification,
		InputRunIDs:   req.InputRunIDs,
		InputRevision: req.InputRevision, WorkflowInputs: req.WorkflowInputs,
		ProductRunID: req.ProductRunID, ProductReviewDigest: req.ProductReviewDigest,
		TechnicalRunID: req.TechnicalRunID, TechnicalReviewDigest: req.TechnicalReviewDigest,
		CasesRunID: req.CasesRunID, CasesReviewDigest: req.CasesReviewDigest,
		DevelopmentRunID: req.DevelopmentRunID, TestPackagesArtifactID: req.TestPackagesArtifactID}
}

func restoreDispatchInput(d *deps, req dispatchRequest) (dispatchRequest, error) {
	if req.RetryTaskID == "" {
		return req, nil
	}
	task, ok := d.repo.Task(req.RetryTaskID)
	if !ok || task.IssueID != req.IssueID || task.WorkflowID == "" ||
		task.Status != "failed" || task.RunID != "" || task.DispatchInput == nil ||
		task.StartFailure == nil || req.ScheduleJobID != "" ||
		task.ScheduleJobID != "" || task.DispatchMode == "scheduled" ||
		(task.TriggerOrigin != "" && task.TriggerOrigin != "manual" && task.TriggerOrigin != "manual_run") ||
		(req.WorkflowID != "" && req.WorkflowID != task.WorkflowID) || task.DispatchInput.WorkflowID != task.WorkflowID {
		return req, HTTPError{http.StatusConflict, "该派发不能按未启动失败恢复；请刷新需求页核对原任务和运行记录"}
	}
	p := task.DispatchInput
	if !req.ReselectInputs {
		req.InputRunIDs, req.InputRevision, req.WorkflowInputs = p.InputRunIDs, p.InputRevision, p.WorkflowInputs
	}
	req.WorkflowID, req.Clarification = p.WorkflowID, p.Clarification
	req.ProductRunID, req.ProductReviewDigest = p.ProductRunID, p.ProductReviewDigest
	req.TechnicalRunID, req.TechnicalReviewDigest = p.TechnicalRunID, p.TechnicalReviewDigest
	req.CasesRunID, req.CasesReviewDigest = p.CasesRunID, p.CasesReviewDigest
	req.DevelopmentRunID, req.TestPackagesArtifactID = p.DevelopmentRunID, p.TestPackagesArtifactID
	req.Rerun = true
	// A detail-page recovery must not accidentally borrow the page's current
	// chat workspace. The original supported start had no workspace or IM origin.
	req.WorkspaceRunID, req.ChatOrigin = "", nil
	return req, nil
}

// Only classified errors created by the Codex preflight contain durable
// detail. Unknown infrastructure errors must not persist arbitrary command
// output, URLs, paths, environment values or credentials in an issue history.
func startFailure(err error) *domain.TaskStartFailure {
	f := &domain.TaskStartFailure{Stage: "start", Code: "run_start_failed",
		Reason: "派发启动失败，未创建运行。",
		Remedy: "请管理员按任务编号核查启动依赖；修复后在需求页明确重试，原失败记录会保留。", FailedAt: time.Now().UTC()}
	if e, ok := apperr.As(err); ok {
		code, _ := e.Fields["code"].(string)
		switch code {
		case "sandbox_image_missing", "sandbox_prepare_upgrade", "sandbox_prepare_timeout", "sandbox_prepare_failed", "sandbox_cli_missing", "sandbox_cli_unavailable":
			f.Stage, f.Code, f.Reason = "sandbox", code, e.Message
			f.Remedy = "请核对所选执行机器、沙箱配方与附带文件，确认镜像内 Codex 可执行并能处理实际工具授权与审批协议后，在需求页明确重试；不要重复确认旧卡。"
		}
	}
	if errors.Is(err, repo.ErrRunnerProjectDenied) {
		f.Code, f.Reason = "runner_project_denied", "执行机器在当前项目不可用，未创建运行。"
		f.Remedy = "请核对当前用户和项目的执行机器权限，再在需求页明确重试。"
	}
	return f
}

func recordDispatchStartFailure(d *deps, task domain.Task, cause error) error {
	task.Status, task.StartFailure = "failed", startFailure(cause)
	task.StartFailure.Retryable = task.DispatchInput != nil && task.ScheduleJobID == "" && task.DispatchMode != "scheduled"
	if !task.StartFailure.Retryable {
		task.StartFailure.Remedy = "请管理员核对原派发来源及其专用恢复入口，保留原任务记录；不要重复确认旧卡。"
	}
	// Do not persist unbounded or caller-created error messages, even when a
	// downstream provider happens to attach a known code.
	if len(task.StartFailure.Reason) > 1024 || strings.ContainsAny(task.StartFailure.Reason, "\r\n") {
		task.StartFailure.Reason = "派发启动失败，未创建运行。"
	}
	if err := d.repo.PutTask(task); err != nil {
		return fmt.Errorf("派发启动失败且失败记录保存失败，请按任务 %s 联系管理员", task.ID)
	}
	_, patchErr := d.repo.PatchIssue(task.IssueID, func(current *domain.Issue) error {
		if current.LatestTaskID == task.ID {
			current.Status = "blocked"
		}
		return nil
	})
	if patchErr != nil {
		return HTTPError{http.StatusConflict, "派发启动失败，原因已保存到任务 " + task.ID + "；需求状态刷新失败，请刷新后核对"}
	}
	return apperr.New(apperr.Conflict, task.StartFailure.Reason+" "+task.StartFailure.Remedy).
		With("taskId", task.ID).With("startFailure", task.StartFailure)
}
