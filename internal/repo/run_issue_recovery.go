package repo

import (
	"errors"

	"agentflow/internal/domain"
	"gorm.io/gorm"
)

var ErrIssueRecoveryStale = errors.New("失败派发已变化、已有运行或正在恢复，请刷新需求页；同一失败代次只能明确重试一次")

// ReserveUnstartedIssueRecovery checks run evidence inside the issue-locked
// reservation transaction. Runs owns run queries; Issues owns task admission.
func (r *RunsRepo) ReserveUnstartedIssueRecovery(task domain.Task) (domain.Task, bool, error) {
	if task.RetryOfTaskID == "" {
		return domain.Task{}, false, ErrIssueRecoveryStale
	}
	return r.issues.reserveIssueDispatch(task, func(tx *gorm.DB) error {
		var count int64
		taskExpr := r.sqlExecutionContextJSONText("taskId")
		issueExpr := r.sqlExecutionContextJSONText("issueId")
		parentExpr := r.sqlExecutionContextJSONText("parentRunId")
		err := tx.Model(&runRow{}).Where(taskExpr+" IN ? OR ("+issueExpr+" = ? AND workflow_id = ? AND COALESCE("+parentExpr+", '') = '' AND status IN ?)",
			[]string{task.RetryOfTaskID, task.ID}, task.IssueID, task.WorkflowID, []string{"queued", "running", "waiting"}).Count(&count).Error
		if err != nil {
			return err
		}
		if count != 0 {
			return ErrIssueRecoveryStale
		}
		return nil
	})
}
