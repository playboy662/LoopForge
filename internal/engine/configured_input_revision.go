package engine

import (
	"context"
	"encoding/json"
	"slices"

	"agentflow/internal/apperr"
	"agentflow/internal/domain"
)

// inputRevision is a compare-and-set value, not an authorization token. The
// server resolves all IDs and permissions again; clients never supply bindings.
func inputRevision(w domain.WorkflowDefinition, ec domain.TelemetryContext, bindings []domain.WorkflowInputBinding) string {
	clean := slices.Clone(bindings)
	for i := range clean {
		// Storage-only updates (such as workspace cleanup) do not change the
		// frozen originals. Keep the live revision for the final write CAS.
		clean[i].Revision = 0
		clean[i].Files = slices.Clone(clean[i].Files)
		for j := range clean[i].Files {
			clean[i].Files[j].TargetID = "" // assigned only after the consumer exists
		}
	}
	raw, _ := json.Marshal([]any{w.ID, w.Version, w.Revision, w.Inputs, ec.ProjectID, ec.IssueID, ec.ResponsibleUserID, clean})
	return sha256Hex(raw)
}

func changedWorkflowInputs() error {
	return apperr.New(apperr.Conflict, "预检确认的来源原件或审批版本已变化，请重新选择来源并确认；原选择和归档未修改").With("code", "workflow_input_changed")
}

// FreezeWorkflowInputs records the actual source versions before a task can
// be reserved. Repeated admission and final persistence must see this same set.
func (e *Engine) FreezeWorkflowInputs(ctx context.Context, w domain.WorkflowDefinition, ec *domain.TelemetryContext) error {
	if len(w.Inputs) == 0 && len(ec.WorkflowInputs) == 0 && ec.InputRevision == "" {
		return nil
	}
	bindings, err := e.resolveWorkflowInputs(ctx, w, *ec)
	if err != nil {
		if len(ec.WorkflowInputs) > 0 || ec.InputRevision != "" {
			return changedWorkflowInputs()
		}
		return apperr.New(apperr.Conflict, err.Error()).With("code", "workflow_input_invalid")
	}
	revision := inputRevision(w, *ec, bindings)
	if ec.InputRevision != "" && ec.InputRevision != revision || len(ec.WorkflowInputs) > 0 && inputRevision(w, *ec, ec.WorkflowInputs) != revision {
		return changedWorkflowInputs()
	}
	ec.WorkflowInputs, ec.InputRevision = bindings, revision
	return nil
}
