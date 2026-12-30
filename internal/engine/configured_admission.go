package engine

import (
	"context"
	"strings"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// validateConfiguredAdmission is shared by preflight, start and snapshot refresh.
// Only explicitly configured constraints augment the ordinary admission rules.
func (e *Engine) validateConfiguredAdmission(wf domain.WorkflowDefinition, ec domain.TelemetryContext) error {
	if err := e.repo.ValidateConfiguredWorkflowReady(wf); err != nil {
		return apperr.New(apperr.Conflict, err.Error())
	}
	if _, err := e.resolveWorkflowInputs(context.Background(), wf, ec); err != nil {
		return apperr.New(apperr.Conflict, err.Error())
	}
	if !wf.RequiresIssue {
		return nil
	}
	projectID := strings.TrimSpace(ec.ProjectID)
	if projectID == "" {
		projectID = strings.TrimSpace(wf.ProjectID)
	}
	issue, ok := e.repo.Issue(ec.IssueID)
	if !ok || projectID == "" || issue.ProjectID != projectID {
		return apperr.New(apperr.Conflict, "此流程要求关联本项目已保存的需求，请选择有效需求后重试")
	}
	return nil
}
