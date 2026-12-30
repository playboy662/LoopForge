package engine

import (
	"slices"

	"agentflow/internal/domain"
	"agentflow/internal/repo"
)

// Keep catalog choices and historical runs untouched. A newly admitted private
// seven-stage run with no designated reviewer uses its responsible user, not
// the ordinary open-to-all-project-writers approval default. Explicit choices
// retain the ordinary approval policy and its existing authorization checks.
func dualRepoRunDefaults(w domain.WorkflowDefinition) domain.WorkflowDefinition {
	if !repo.IsDualRepo(w) || w.Generic || w.BuiltinOrigin.Group == "" {
		return w
	}
	w.Nodes = slices.Clone(w.Nodes)
	for i := range w.Nodes {
		if w.Nodes[i].Type == "approval" && w.Nodes[i].Approvers.Empty() {
			w.Nodes[i].Approvers = &domain.NodeApprovers{Roles: []string{domain.ApproverRoleResponsible}}
		}
	}
	return w
}
