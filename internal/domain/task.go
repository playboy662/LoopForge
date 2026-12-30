package domain

import "time"

type Task struct {
	StartFailure  *TaskStartFailure   `json:"startFailure,omitempty"`
	DispatchInput *IssueDispatchInput `json:"dispatchInput,omitempty"` // private; removed from public task responses
	RetryOfTaskID string              `json:"retryOfTaskId,omitempty"`
	ID            string              `json:"id"`
	IssueID       string              `json:"issueId"`
	AgentID       string              `json:"agentId"`
	WorkflowID    string              `json:"workflowId"`
	RunID         string              `json:"runId"`
	Status        string              `json:"status"`                 // queued, dispatched, running, completed, failed, cancelled
	DispatchMode  string              `json:"dispatchMode,omitempty"` // primary, scheduled, rerun
	ScheduleJobID string              `json:"scheduleJobId,omitempty"`
	TriggerOrigin string              `json:"triggerOrigin,omitempty"` // manual, timer, manual_run
	Repository    RepositoryContext   `json:"repository,omitempty"`
	CreatedAt     time.Time           `json:"createdAt"`
	UpdatedAt     time.Time           `json:"updatedAt"`
}

// TaskStartFailure exists even when no Run could be created. It contains
// safe, bounded user-facing copy, never subprocess output or credentials.
type TaskStartFailure struct {
	Retryable bool      `json:"retryable,omitempty"`
	Stage     string    `json:"stage"`
	Code      string    `json:"code"`
	Reason    string    `json:"reason"`
	Remedy    string    `json:"remedy"`
	FailedAt  time.Time `json:"failedAt"`
}

// IssueDispatchInput preserves start parameters for an explicitly authorized
// retry of an unstarted task. Source run permissions are checked again.
type IssueDispatchInput struct {
	InputRunIDs            map[string]string      `json:"inputRunIds,omitempty"`
	InputRevision          string                 `json:"inputRevision,omitempty"`
	WorkflowInputs         []WorkflowInputBinding `json:"workflowInputs,omitempty"`
	WorkflowID             string                 `json:"workflowId"`
	Clarification          string                 `json:"clarification,omitempty"`
	ProductRunID           string                 `json:"productRunId,omitempty"`
	ProductReviewDigest    string                 `json:"productReviewDigest,omitempty"`
	TechnicalRunID         string                 `json:"technicalRunId,omitempty"`
	TechnicalReviewDigest  string                 `json:"technicalReviewDigest,omitempty"`
	CasesRunID             string                 `json:"casesRunId,omitempty"`
	CasesReviewDigest      string                 `json:"casesReviewDigest,omitempty"`
	DevelopmentRunID       string                 `json:"developmentRunId,omitempty"`
	TestPackagesArtifactID string                 `json:"testPackagesArtifactId,omitempty"`
}
